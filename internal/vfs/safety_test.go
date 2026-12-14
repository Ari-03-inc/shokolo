package vfs

import (
	"errors"
	"fmt"
	"github.com/Ari-03-inc/shokolo/internal/state"
	"github.com/Ari-03-inc/shokolo/internal/topology"
	"os"
	"path/filepath"
	"testing"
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
