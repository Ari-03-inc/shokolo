package vfs

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
	if err := os.Symlink(stem(media)+".mka", filepath.Join(root, base+".mka")); err != nil {
		t.Fatal(err)
	}
	plan := entryAt("video", base+".mkv", media)
	plan.Entries[0].Kind = topology.KindEpisode
	result, err := r.Reconcile(t.Context(), plan, false)
	if err != nil || len(result.Failures) != 4 || len(manifestEntries(t, r)) != 2 {
		t.Fatal(result, err)
	}
	r.config.SyncSidecars = false
	if _, err := r.Reconcile(t.Context(), plan, false); err != nil {
		t.Fatal(err)
	}
	if len(manifestEntries(t, r)) != 1 || !r.linkMatches(base+".mka", stem(media)+".mka") {
		t.Fatal("adopted an unowned symlink")
	}
	if data, err := os.ReadFile(filepath.Join(root, base+".srt")); err != nil || string(data) != "mine" {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, base+".ass")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
