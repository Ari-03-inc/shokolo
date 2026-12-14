package vfs

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Ari-03-inc/shokolo/internal/state"
	"github.com/Ari-03-inc/shokolo/internal/topology"
)

func TestSidecarsFollowMediaAndJournal(t *testing.T) {
	r, root, media := newMaintenanceReconciler(t)
	r.config.SyncSidecars = true
	suffixes := []string{".ass", ".ssa", ".srt", ".en.forced.srt", ".ja.default.mka", ".flac", ".en.SDH.VTT", ".sup", ".sub", ".idx", ".mks", ".ac3", ".eac3", ".dts", ".aac", ".opus", ".ogg", ".wav"}
	for _, suffix := range append(slices.Clone(suffixes), ".nfo", ".txt", "2.ass") {
		if err := os.WriteFile(stem(media)+suffix, []byte(suffix), 0444); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	_, marker, err := r.PollChanges(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	plan := topology.Plan{}
	for _, kind := range []topology.Kind{topology.KindEpisode, topology.KindMovie, topology.KindMovieExtra} {
		plan.Entries = append(plan.Entries, topology.Entry{Kind: kind, StableKey: string(kind), LogicalPath: string(kind) + "/Show [Shoko File=1].mkv", TargetPath: media})
	}
	apply := func(p topology.Plan) {
		t.Helper()
		result, err := r.Reconcile(ctx, p, false)
		if err != nil || len(result.Failures) > 0 {
			t.Fatal(result, err)
		}
	}
	apply(plan)
	paths, marker, err := r.PollChanges(ctx, marker)
	if err != nil || len(paths) != 3*(1+len(suffixes)) {
		t.Fatal(paths, err)
	}
	for _, entry := range plan.Entries {
		for _, suffix := range suffixes {
			logical := stem(entry.LogicalPath) + suffix
			if !r.linkMatches(logical, stem(media)+suffix) || !slices.Contains(paths, filepath.Join(root, logical)) {
				t.Fatal(logical)
			}
		}
	}
	old := plan.Entries[0].LogicalPath
	plan.Entries[0].LogicalPath = "Series/New/S01E01.mkv"
	apply(plan)
	if !r.linkMatches("Series/New/S01E01.en.forced.srt", stem(media)+".en.forced.srt") {
		t.Fatal("missing renamed subtitle")
	}
	if _, err := os.Lstat(filepath.Join(root, stem(old)+".ass")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	// 54 removed tracks must not trip the 50-link or five-per-root limit.
	apply(topology.Plan{})
	if len(manifestEntries(t, r)) != 0 {
		t.Fatal("stale ownership")
	}
	paths, _, err = r.PollChanges(ctx, marker)
	if err != nil || !slices.Contains(paths, filepath.Join(root, "Series/New/S01E01.en.forced.srt")) {
		t.Fatal(paths, err)
	}
	for _, suffix := range suffixes {
		data, err := os.ReadFile(stem(media) + suffix)
		if err != nil || string(data) != suffix {
			t.Fatal(suffix, err)
		}
	}
}

func TestSidecarConfinementLengthAndOwnership(t *testing.T) {
	r, root, media := newMaintenanceReconciler(t)
	r.config.SyncSidecars = true
	for _, suffix := range []string{".srt", ".mka", ".ass", "." + strings.Repeat("a", 235) + ".vtt"} {
		if err := os.WriteFile(stem(media)+suffix, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	other := filepath.Join(t.TempDir(), "foreign")
	if err := os.WriteFile(other, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, stem(media)+".fr.srt"); err != nil {
		t.Fatal(err)
	}
	base := "Show - S01E01 [Shoko File=12]"
	if err := os.WriteFile(filepath.Join(root, base+".srt"), []byte("mine"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(root, base+".mka")); err != nil {
		t.Fatal(err)
	}
	plan := entryAt("video", base+".mkv", media)
	plan.Entries[0].Kind = topology.KindEpisode
	result, err := r.Reconcile(t.Context(), plan, false)
	if err != nil || len(result.Failures) != 4 || len(manifestEntries(t, r)) != 2 {
		t.Fatal(result, err)
	}
	for _, path := range []string{base + ".srt", base + ".mka"} {
		if !slices.ContainsFunc(result.Failures, func(f Failure) bool {
			return f.LogicalPath == path && strings.Contains(f.Reason, ErrNotOwned.Error())
		}) {
			t.Fatalf("missing ownership failure for %s: %v", path, result.Failures)
		}
	}
	r.config.SyncSidecars = false
	if _, err := r.Reconcile(t.Context(), plan, false); err != nil {
		t.Fatal(err)
	}
	if len(manifestEntries(t, r)) != 1 || !r.linkMatches(base+".mka", other) {
		t.Fatal("adopted an unowned symlink")
	}
	if data, err := os.ReadFile(filepath.Join(root, base+".srt")); err != nil || string(data) != "mine" {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, base+".ass")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestSidecarAdoptedAfterFailedCommit(t *testing.T) {
	r, root, media := newMaintenanceReconciler(t)
	r.config.SyncSidecars = true
	track := stem(media) + ".en.srt"
	write(t, track, "subtitle")
	plan := topology.Plan{Entries: []topology.Entry{link("video", "Show/E.mkv", media)}}
	ctx := t.Context()
	rollback := errors.New("commit failed")
	err := r.WithExclusive(ctx, func(r *Reconciler) error {
		_, err := r.ReconcileLockedWith(ctx, plan, false, ReconcileOptions{
			Commit: func(*state.Tx) error { return rollback },
		})
		return err
	})
	if !errors.Is(err, rollback) || len(manifestEntries(t, r)) != 0 || !r.linkMatches("Show/E.en.srt", track) {
		t.Fatalf("expected uncommitted track on disk: %v", err)
	}
	if result, err := r.Reconcile(ctx, plan, false); err != nil || len(result.Failures) != 0 || len(manifestEntries(t, r)) != 2 {
		t.Fatal(result, err)
	}
	if result, err := r.Reconcile(ctx, topology.Plan{}, false); err != nil || len(result.Failures) != 0 || len(manifestEntries(t, r)) != 0 {
		t.Fatal(result, err)
	}
	if _, err := os.Lstat(filepath.Join(root, "Show/E.en.srt")); !os.IsNotExist(err) || read(t, track) != "subtitle" {
		t.Fatalf("expected only the source subtitle to remain: %v", err)
	}
}

func TestSidecarsPreferLongestVideoStem(t *testing.T) {
	for _, tc := range []struct{ short, long, suffix string }{
		{"Show - 13", "Show - 13.5", ".ass"},
		{"Movie", "Movie.Extended", ".en.srt"},
	} {
		t.Run(tc.long, func(t *testing.T) {
			r, _, media := newMaintenanceReconciler(t)
			r.config.SyncSidecars = true
			short := filepath.Join(filepath.Dir(media), tc.short)
			long := filepath.Join(filepath.Dir(media), tc.long)
			touch(t, short+".mkv")
			touch(t, long+".mkv")
			touch(t, long+tc.suffix)
			plan := topology.Plan{Entries: []topology.Entry{link("short", "A.mkv", short+".mkv")}}
			// The other video might not have reached the Shoko snapshot yet.
			if result, err := r.Reconcile(t.Context(), plan, false); err != nil || len(result.Failures) != 0 || len(manifestEntries(t, r)) != 1 {
				t.Fatal(result, err)
			}
			plan.Entries = append(plan.Entries, link("long", "B.mkv", long+".mkv"))
			result, err := r.Reconcile(t.Context(), plan, false)
			if err != nil || len(result.Failures) != 0 || len(manifestEntries(t, r)) != 3 || !r.linkMatches("B"+tc.suffix, long+tc.suffix) {
				t.Fatal(result, err)
			}
		})
	}
}

func TestSidecarsSurviveEmptySourceDirectory(t *testing.T) {
	r, _, media := newMaintenanceReconciler(t)
	r.config.SyncSidecars = true
	track := stem(media) + ".en.srt"
	touch(t, track)
	plan := topology.Plan{Entries: []topology.Entry{link("video", "E.mkv", media)}}
	apply := func() {
		t.Helper()
		result, err := r.Reconcile(t.Context(), plan, false)
		if err != nil || len(result.Failures) != 0 {
			t.Fatal(result, err)
		}
	}
	apply()
	before := manifestEntries(t, r)
	for _, path := range []string{media, track} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	apply()
	if !maps.Equal(before, manifestEntries(t, r)) || !r.linkMatches("E.mkv", media) || !r.linkMatches("E.en.srt", track) {
		t.Fatal("lost links or ownership while the source was unavailable")
	}
	// Once the video is visible again, a missing subtitle is a real removal.
	touch(t, media)
	apply()
	if len(manifestEntries(t, r)) != 1 || r.linkMatches("E.en.srt", track) {
		t.Fatal("stale track after the source returned")
	}
}

func TestSidecarFailuresAllowArtworkCleanup(t *testing.T) {
	r, root, media := newMaintenanceReconciler(t)
	r.config.SyncSidecars = true
	plan := topology.Plan{Entries: []topology.Entry{link("video", "Show/Episode.mkv", media)}}
	touch(t, stem(media)+".srt")
	write(t, filepath.Join(root, "Show/Episode.srt"), "mine")
	art := &Artwork{
		Images: map[string]string{"Show/poster": "jpeg"},
		Download: func(_ context.Context, id string) ([]byte, string, error) {
			return []byte(id), "image/" + id, nil
		},
	}
	apply := func() {
		t.Helper()
		err := r.WithExclusive(t.Context(), func(r *Reconciler) error {
			result, err := r.ReconcileLockedWith(t.Context(), plan, false, ReconcileOptions{Artwork: art})
			if len(result.Failures) != 1 || result.Failures[0].LogicalPath != "Show/Episode.srt" {
				t.Fatalf("unexpected failures: %v", result.Failures)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	poster := filepath.Join(root, "Show/poster")
	apply()
	if read(t, poster+".jpg") != "jpeg" {
		t.Fatal("missing original poster")
	}
	art.Images["Show/poster"] = "png"
	apply()
	if _, err := os.Lstat(poster + ".jpg"); !os.IsNotExist(err) || read(t, poster+".png") != "png" {
		t.Fatalf("poster replacement failed: %v", err)
	}
	clear(art.Images)
	apply()
	if _, err := os.Lstat(poster + ".png"); !os.IsNotExist(err) || read(t, filepath.Join(root, "Show/Episode.srt")) != "mine" {
		t.Fatalf("poster cleanup failed: %v", err)
	}
}
