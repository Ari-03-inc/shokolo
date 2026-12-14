package vfs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Ari-03-inc/shokolo/internal/state"
	"github.com/Ari-03-inc/shokolo/internal/topology"
)

func TestMassDeletionBlockedBeforeMutation(t *testing.T) {
	for _, count := range []int{5, 51} {
		r, root, media := newMaintenanceReconciler(t)
		other := t.TempDir()
		r.config.AllowedSourceRoots = append(r.config.AllowedSourceRoots, other)
		var initial, next topology.Plan
		for i := range 100 {
			target := media
			if i < 5 && count == 5 {
				target = filepath.Join(other, "media.mkv")
			}
			key := fmt.Sprint(i)
			entry := link(key, "Series/A/"+key+".mkv", target)
			initial.Entries = append(initial.Entries, entry)
			if i >= count {
				next.Entries = append(next.Entries, entry)
			}
		}
		if _, err := r.Reconcile(t.Context(), initial, false); err != nil {
			t.Fatal(err)
		}
		marker := tailMarker(t, r)
		// The removed folder may no longer appear in the current mapping.
		r.config.AllowedSourceRoots = r.config.AllowedSourceRoots[:1]
		committed := false
		apply := func(force bool) error {
			return r.WithExclusive(t.Context(), func(r *Reconciler) error {
				_, err := r.ReconcileLockedWith(t.Context(), next, false, ReconcileOptions{ForceMassDelete: force, Commit: func(*state.Tx) error { committed = true; return nil }})
				return err
			})
		}
		if err := apply(false); !errors.Is(err, ErrMassDeletionBlocked) || committed {
			t.Fatal(err)
		}
		if len(manifestEntries(t, r)) != 100 || tailMarker(t, r) != marker {
			t.Fatal("state changed")
		}
		for _, entry := range initial.Entries {
			if _, err := os.Readlink(filepath.Join(root, entry.LogicalPath)); err != nil {
				t.Fatal(err)
			}
		}
		if err := apply(true); err != nil || !committed || len(manifestEntries(t, r)) != 100-count {
			t.Fatal(err)
		}
	}
}

func TestInvalidTargetPreservesPriorLink(t *testing.T) {
	r, _, media := newMaintenanceReconciler(t)
	if _, err := r.Reconcile(t.Context(), entryAt("1", "old.mkv", media), false); err != nil {
		t.Fatal(err)
	}
	marker := tailMarker(t, r)
	result, err := r.Reconcile(t.Context(), entryAt("1", "new.mkv", filepath.Join(t.TempDir(), "outside")), false)
	if err != nil || len(result.Failures) != 1 || !r.linkMatches("old.mkv", media) || manifestEntries(t, r)["1"].TargetPath != media || tailMarker(t, r) != marker {
		t.Fatal(result, err)
	}
}

func TestPruneWaitsForAcknowledgedCursor(t *testing.T) {
	r, root, media := newMaintenanceReconciler(t)
	ctx := t.Context()
	apply := func(p topology.Plan) {
		t.Helper()
		if _, err := r.Reconcile(ctx, p, false); err != nil {
			t.Fatal(err)
		}
	}
	apply(entryAt("1", "Series/A/Season 01/a.mkv", media))
	_, first, err := r.PollChanges(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	apply(topology.Plan{})
	apply(topology.Plan{})
	dir := filepath.Join(root, "Series/A/Season 01")
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	paths, next, err := r.PollChanges(ctx, first)
	if err != nil || len(paths) != 1 {
		t.Fatal(paths, err)
	}
	apply(topology.Plan{})
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("delivery alone is not acknowledgement", err)
	}
	if _, _, err := r.PollChanges(ctx, next); err != nil {
		t.Fatal(err)
	}
	apply(topology.Plan{})
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestThemesOptInAndFailClosed(t *testing.T) {
	f := newThemeFixture(t)
	r := f.reconciler
	r.config.ThemeSync = false
	raw := filepath.Join(f.show, "theme.mp3")
	copy := filepath.Join(f.vfsShow, "theme.mp3")
	write(t, raw, "original")
	write(t, filepath.Join(f.vfsShow, "theme.ogg"), "added")
	f.sync(f.pair())
	if _, err := os.Stat(copy); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	r.config.ThemeSync = true
	r.config.ThemeWriteBack = false
	f.sync(f.pair())
	if read(t, copy) != "original" {
		t.Fatal("missing copy")
	}
	write(t, copy, "retagged")
	if read(t, raw) != "original" {
		t.Fatal("raw file changed")
	}
	r.config.ThemeWriteBack = true
	if err := r.Store().Put(t.Context(), themeStateKey, "broken"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SyncChangedThemes(t.Context()); err == nil {
		t.Fatal("corrupt state ignored")
	}
	if _, err := os.Stat(filepath.Join(f.show, "theme.ogg")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestMassDeletionStrictThresholds(t *testing.T) {
	r, _, media := newMaintenanceReconciler(t)
	for _, tc := range []struct {
		total, removed int
		block          bool
	}{{99, 50, false}, {204, 51, false}, {203, 51, true}, {4, 4, false}, {5, 5, true}} {
		prev := make(map[string]ManifestItem)
		desired := make(map[string]ManifestItem)
		for i := range tc.total {
			key := fmt.Sprint(i)
			prev[key] = ManifestItem{LogicalPath: key, TargetPath: media}
			if i >= tc.removed {
				desired[key] = prev[key]
			}
		}
		err := r.checkDeletions(prev, desired)
		if errors.Is(err, ErrMassDeletionBlocked) != tc.block || err != nil && !tc.block {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
}

func TestBrokenTargetAndNoValidReplacement(t *testing.T) {
	r, _, media := newMaintenanceReconciler(t)
	if _, err := r.Reconcile(t.Context(), entryAt("1", "a.mkv", media), false); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(filepath.Dir(media), "broken")
	if err := os.Symlink("missing", broken); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"1", "2"} {
		result, err := r.Reconcile(t.Context(), entryAt(key, "b.mkv", broken), false)
		if (err != nil) != (key == "2") || len(result.Failures) != 1 || !r.linkMatches("a.mkv", media) {
			t.Fatal(result, err)
		}
	}
	both := entryAt("1", "a.mkv", media)
	both.Entries = append(both.Entries, link("2", "b.mkv", media))
	if _, err := r.Reconcile(t.Context(), both, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), entryAt("1", "a.mkv", broken), false); err == nil || !r.linkMatches("b.mkv", media) {
		t.Fatal("lost another link during a source outage", err)
	}
}

func TestPeriodicThemeSyncIndependentOfReconcileLock(t *testing.T) {
	f := newThemeFixture(t)
	f.sync(f.pair())
	name := filepath.Join(f.vfsShow, "theme.mp3")
	write(t, name, "new")
	// Make the change visible on filesystems with coarse timestamp resolution.
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(f.vfsShow, future, future); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err := f.reconciler.WithExclusive(ctx, func(r *Reconciler) error {
		result, err := r.SyncChangedThemes(ctx)
		if err != nil {
			return err
		}
		if result.WrittenBack != 1 {
			return fmt.Errorf("sync: %+v", result)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(f.show, "theme.mp3")
	if os.SameFile(regularFile(t, name), regularFile(t, source)) || read(t, source) != "new" {
		t.Fatal("write-back must make a separate copy")
	}
}

func TestArtworkSniffing(t *testing.T) {
	for _, tc := range []struct{ data, contentType, ext string }{
		{"RIFFxxxxWEBPVP8 ", "application/octet-stream", ".webp"},
		{"\x89PNG\r\n\x1a\n", "image/jpeg", ".png"},
		{"\xff\xd8\xff", "", ".jpg"},
		{"abc", "image/webp; charset=binary", ".webp"},
		{"<html>", "text/html", ""},
	} {
		if got := imageExtension([]byte(tc.data), tc.contentType); got != tc.ext {
			t.Fatalf("%q: got %q, want %q", tc.data, got, tc.ext)
		}
	}
}

func TestMassDeletionAllowsRenamedShows(t *testing.T) {
	for _, count := range []int{5, 60} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			r, root, media := newMaintenanceReconciler(t)
			var before, after topology.Plan
			for i := range count {
				key := fmt.Sprint(i)
				before.Entries = append(before.Entries, link(key, "Series/Old Name/"+key+".mkv", media))
				after.Entries = append(after.Entries, link(key, "Series/New Name/"+key+".mkv", media))
			}
			// Keep one other show so only the global threshold can fire at 60.
			var remaining topology.Plan
			if count == 60 {
				remaining = entryAt("other", "Series/Other/1.mkv", media)
				before.Entries = append(before.Entries, remaining.Entries...)
				after.Entries = append(after.Entries, remaining.Entries...)
			}
			for _, plan := range []topology.Plan{before, after} {
				if result, err := r.Reconcile(t.Context(), plan, false); err != nil || len(result.Failures) != 0 {
					t.Fatal(result.Failures, err)
				}
			}
			if _, err := r.Reconcile(t.Context(), remaining, false); !errors.Is(err, ErrMassDeletionBlocked) {
				t.Fatalf("deleting %d links: %v", count, err)
			}
			for i, entry := range after.Entries[:count] {
				if _, err := os.Lstat(filepath.Join(root, before.Entries[i].LogicalPath)); !os.IsNotExist(err) {
					t.Fatal("old path still present", err)
				}
				resolvesTo(t, filepath.Join(root, entry.LogicalPath), media)
			}
		})
	}
}

func TestArtworkRecoversAfterFailedCommitAndMissingFile(t *testing.T) {
	r, root, media := newMaintenanceReconciler(t)
	plan := entryAt("1", "Show/episode.mkv", media)
	poster := filepath.Join(root, "Show/poster.jpg")
	downloads := 0
	art := &Artwork{
		Images: map[string]string{"Show/poster": "image"},
		Download: func(context.Context, string) ([]byte, string, error) {
			downloads++
			return []byte("poster"), "image/jpeg", nil
		},
	}
	rollback := errors.New("commit failed")
	opts := ReconcileOptions{Artwork: art, Commit: func(*state.Tx) error { return rollback }}
	run := func(wantErr error, wantDownloads int) {
		t.Helper()
		err := r.WithExclusive(t.Context(), func(r *Reconciler) error {
			result, err := r.ReconcileLockedWith(t.Context(), plan, false, opts)
			if len(result.Failures) != 0 {
				t.Fatal(result.Failures)
			}
			return err
		})
		if !errors.Is(err, wantErr) || downloads != wantDownloads {
			t.Fatalf("downloads = %d, want %d, err = %v", downloads, wantDownloads, err)
		}
	}
	run(rollback, 1)
	before := regularFile(t, poster)
	opts.Commit = nil
	run(nil, 2)
	run(nil, 2)
	if !os.SameFile(before, regularFile(t, poster)) {
		t.Fatal("matching poster was rewritten instead of adopted")
	}
	if err := os.Remove(poster); err != nil {
		t.Fatal(err)
	}
	opts.TrustUnchanged = true
	run(nil, 2)
	opts.TrustUnchanged = false
	run(nil, 3)
	if read(t, poster) != "poster" {
		t.Fatal("missing poster was not restored")
	}
	run(nil, 3)
}

func TestArtworkRejectsUnmanagedConflicts(t *testing.T) {
	r, root, media := newMaintenanceReconciler(t)
	write(t, filepath.Join(root, "poster.jpg"), "user")
	fanart := filepath.Join(root, "fanart.jpg")
	if err := os.Symlink(media, fanart); err != nil {
		t.Fatal(err)
	}
	art := &Artwork{
		Images: map[string]string{"poster": "image", "fanart": "image"},
		Download: func(context.Context, string) ([]byte, string, error) {
			return []byte("fixture"), "image/jpeg", nil
		},
	}
	err := r.WithExclusive(t.Context(), func(r *Reconciler) error {
		result, err := r.ReconcileLockedWith(t.Context(), topology.Plan{}, false, ReconcileOptions{Artwork: art})
		if len(result.Failures) != 2 {
			t.Fatal(result.Failures)
		}
		for _, failure := range result.Failures {
			if failure.Reason != "artwork: "+ErrNotOwned.Error() {
				t.Fatal(failure)
			}
		}
		return err
	})
	if err != nil || read(t, filepath.Join(root, "poster.jpg")) != "user" || !r.linkMatches("fanart.jpg", media) {
		t.Fatal("unexpected change to unmanaged artwork", err)
	}
}
