package vfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Ari-03-inc/shokolo/internal/state"
	"github.com/Ari-03-inc/shokolo/internal/topology"
)

func newMaintenanceReconciler(t *testing.T) (*Reconciler, string, string) {
	t.Helper()
	root, source := t.TempDir(), t.TempDir()
	media := filepath.Join(source, "episode.mkv")
	if err := os.WriteFile(media, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	reconciler, err := NewReconciler(Config{Root: root, StateDir: t.TempDir(), AllowedSourceRoots: []string{source}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reconciler.Close() })
	return reconciler, root, media
}

func entryAt(key, logical, target string) topology.Plan {
	return topology.Plan{Entries: []topology.Entry{{StableKey: key, LogicalPath: logical, TargetPath: target}}}
}

// A renamed show leaves its old folders empty. They stay for the reconcile
// that emptied them, so Silo can scan them and drop what was there, and go
// with the next full reconcile.
func TestFullReconcileRemovesFoldersLeftEmpty(t *testing.T) {
	reconciler, root, media := newMaintenanceReconciler(t)
	ctx := context.Background()
	if _, err := reconciler.Reconcile(ctx, entryAt("file:1/episode:1", "Old/Season 01/E.mkv", media), false); err != nil {
		t.Fatal(err)
	}
	// A file the plugin did not put there keeps its folder.
	kept := filepath.Join(root, "Kept", "Season 01")
	if err := os.MkdirAll(kept, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kept, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	renamed := entryAt("file:1/episode:1", "New/Season 01/E.mkv", media)
	if _, err := reconciler.Reconcile(ctx, renamed, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "Old", "Season 01")); err != nil {
		t.Fatalf("the folder was removed by the reconcile that emptied it: %v", err)
	}
	if _, err := reconciler.Reconcile(ctx, renamed, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "Old")); !os.IsNotExist(err) {
		t.Fatalf("empty show folder left after a later full reconcile: %v", err)
	}
	for _, path := range []string{filepath.Join(root, "New", "Season 01", "E.mkv"), filepath.Join(kept, "notes.txt")} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("%s is gone: %v", path, err)
		}
	}
}

// A link that moves is reported as moved, and when its old path cannot be
// removed the manifest keeps that path, so a later reconcile removes it.
func TestMovedLinkKeepsAnOldPathItCouldNotRemove(t *testing.T) {
	reconciler, root, media := newMaintenanceReconciler(t)
	ctx := context.Background()
	if _, err := reconciler.Reconcile(ctx, entryAt("file:1/episode:1", "Show/Season 01/E.mkv", media), false); err != nil {
		t.Fatal(err)
	}
	// Something else replaces the link, so the plugin refuses to remove it.
	oldLink := filepath.Join(root, "Show", "Season 01", "E.mkv")
	if err := os.Remove(oldLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/elsewhere", oldLink); err != nil {
		t.Fatal(err)
	}
	moved := entryAt("file:1/episode:1", "Show/Season 02/E.mkv", media)
	result, err := reconciler.Reconcile(ctx, moved, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Failures) != 1 || !strings.Contains(result.Failures[0].Reason, ErrNotOwned.Error()) {
		t.Fatalf("failures = %#v", result.Failures)
	}
	sawMove := false
	for _, action := range result.Actions {
		if action.Kind == "update" && action.Reason == ReasonMoved && action.LogicalPath == "Show/Season 02/E.mkv" {
			sawMove = true
		}
	}
	if !sawMove {
		t.Fatalf("no moved update in %#v", result.Actions)
	}
	if entries := manifestEntries(t, reconciler); len(entries) != 2 {
		t.Fatalf("manifest forgot the old path: %#v", entries)
	}

	// Once the link is the plugin's again, the next reconcile removes it.
	if err := os.Remove(oldLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(media, oldLink); err != nil {
		t.Fatal(err)
	}
	if result, err := reconciler.Reconcile(ctx, moved, false); err != nil || len(result.Failures) != 0 {
		t.Fatalf("second reconcile = %#v, %v", result.Failures, err)
	}
	if _, err := os.Lstat(oldLink); !os.IsNotExist(err) {
		t.Fatalf("old link still there: %v", err)
	}
	if entries := manifestEntries(t, reconciler); len(entries) != 1 {
		t.Fatalf("manifest after cleanup: %#v", entries)
	}
}

func manifestEntries(t *testing.T, r *Reconciler) map[string]ManifestItem {
	t.Helper()
	entries, err := r.Store().Manifest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// Old journal entries are trimmed once the journal is large. A host whose
// marker is older than what is left is told so, and one that kept up is not.
func TestJournalTrimsOldEntries(t *testing.T) {
	trimAbove, keep := journalTrimAbove, journalKeep
	journalTrimAbove, journalKeep = 3, time.Millisecond
	t.Cleanup(func() { journalTrimAbove, journalKeep = trimAbove, keep })

	reconciler, root, media := newMaintenanceReconciler(t)
	ctx := context.Background()
	plan := topology.Plan{}
	add := func(names ...string) {
		for _, name := range names {
			plan.Entries = append(plan.Entries, topology.Entry{StableKey: "key:" + name, LogicalPath: "Show/Season 01/" + name, TargetPath: media})
		}
		if _, err := reconciler.Reconcile(ctx, plan, false); err != nil {
			t.Fatal(err)
		}
	}
	before := tailMarker(t, reconciler)
	add("a.mkv", "b.mkv")
	trimmed := tailMarker(t, reconciler)
	time.Sleep(20 * time.Millisecond)
	add("c.mkv", "d.mkv", "e.mkv")

	if _, _, err := reconciler.PollChanges(ctx, before); !errors.Is(err, ErrUnusableMarker) {
		t.Fatalf("poll from before the trimmed entries = %v, want ErrUnusableMarker", err)
	}
	paths, marker, err := reconciler.PollChanges(ctx, trimmed)
	if err != nil || len(paths) != 3 || marker != tailMarker(t, reconciler) {
		t.Fatalf("poll from the last trimmed entry = %v, %q, %v", paths, marker, err)
	}
	// Sequence numbers carry on after a trim, also for a reconciler that has
	// to read the journal from disk.
	restarted, err := NewReconciler(Config{Root: root, StateDir: reconciler.Store().Dir(), AllowedSourceRoots: []string{filepath.Dir(media)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restarted.Close() })
	if got, err := restarted.CurrentMarker(ctx); err != nil || got != marker {
		t.Fatalf("marker after restart = %q, %v", got, err)
	}
	before = marker
	reconciler = restarted
	add("f.mkv")
	if paths, marker, err := reconciler.PollChanges(ctx, before); err != nil || len(paths) != 1 || marker == before {
		t.Fatalf("poll after another change = %v, %q, %v", paths, marker, err)
	}
}

func TestStateCommitRollbackAndLinkRecovery(t *testing.T) {
	r, root, media := newMaintenanceReconciler(t)
	ctx := t.Context()
	initial := tailMarker(t, r)
	plan := entryAt("key", "Show/episode.mkv", media)
	if err := r.Store().SaveCrawl([]byte("checkpoint")); err != nil {
		t.Fatal(err)
	}
	stop := errors.New("abort after snapshot")
	err := r.WithExclusive(ctx, func(locked *Reconciler) error {
		_, err := locked.ReconcileLockedWith(ctx, plan, false, ReconcileOptions{Commit: func(tx *state.Tx) error {
			if err := tx.SaveSnapshot("revision", true, nil, nil); err != nil {
				return err
			}
			return stop
		}})
		return err
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if len(manifestEntries(t, r)) != 0 || tailMarker(t, r) != initial {
		t.Fatal("rollback published changes")
	}
	if revision, err := r.Store().Revision(); err != nil || revision != "" {
		t.Fatal(revision, err)
	}
	if data, err := r.Store().Crawl(); err != nil || string(data) != "checkpoint" {
		t.Fatal(string(data), err)
	}
	// The filesystem lies outside the transaction. A retry adopts the exact
	// matching link and publishes it once.
	if _, err := r.Reconcile(ctx, plan, false); err != nil {
		t.Fatal(err)
	}
	if paths, _, err := r.PollChanges(ctx, initial); err != nil || len(paths) != 1 || len(manifestEntries(t, r)) != 1 {
		t.Fatal(paths, err)
	}
	if files, err := os.ReadDir(root); err != nil || len(files) != 3 || files[0].Name() != "Movies" || files[1].Name() != "Series" || files[2].Name() != "Show" {
		t.Fatal(files, err)
	}
	for _, name := range []string{"state.db", "reconcile.lock"} {
		if _, err := os.Stat(filepath.Join(r.Store().Dir(), name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSeparateReconcilersLockBeforeCreatingVFS(t *testing.T) {
	base := t.TempDir()
	dir, root, source := filepath.Join(base, "state"), filepath.Join(base, "library"), filepath.Join(base, "media")
	a, b := testReconciler(t, dir, root, source), testReconciler(t, dir, root, source)
	err := a.WithExclusive(t.Context(), func(*Reconciler) error {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		return b.WithExclusive(ctx, func(*Reconciler) error { return errors.New("entered locked section") })
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestFullReconcileKeepsBothLibraryRootsAndPrunesNestedFolders(t *testing.T) {
	r, root, _ := newMaintenanceReconciler(t)
	if err := r.EnsureRoot(); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"Series/Old/Season 01/theme-music", "Movies/Old/trailers", "Movies/Old/featurettes", "Movies/Old/extras"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.Reconcile(t.Context(), topology.Plan{}, false); err != nil {
		t.Fatal(err)
	}
	for _, lib := range []string{"Series", "Movies"} {
		if entries, err := os.ReadDir(filepath.Join(root, lib)); err != nil || len(entries) != 0 {
			t.Fatal(lib, entries, err)
		}
	}
}
