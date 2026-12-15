package topology

import (
	"slices"
	"testing"

	"github.com/Ari-03-inc/shokolo/internal/identity"
	"github.com/Ari-03-inc/shokolo/internal/shoko"
)

func TestTMDBCrossGroupAndFallback(t *testing.T) {
	s := shoko.Snapshot{Series: map[int]shoko.Series{}, Episodes: map[int]shoko.Episode{}, Groups: map[int]shoko.Group{1: {Name: "One"}, 2: {Name: "Two"}}, GroupSeries: map[int][]int{1: {7, 9}, 2: {8, 10}}}
	for id, shows := range map[int][]int{7: {12}, 8: {12}, 9: {12, 13}, 10: nil, 11: {0}} {
		series := member(id, "TV")
		series.IDs.TMDB.Show = shows
		s.Series[id] = series
		addBinding(&s, id, id, 100+id, "Normal", 1)
	}
	p, err := Build(s, Policy{StructureMode: "tmdb", VFSRoot: "/vfs", ManagedFolderMap: map[int]string{1: "/media"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Layouts) != 4 || len(p.Layouts["tmdb:12"].Seasons) != 2 || len(p.Entries) != 5 {
		t.Fatal(p.Layouts)
	}
	for _, e := range p.Entries {
		want := map[int]string{7: "tmdb:12", 8: "tmdb:12", 9: "group:1", 10: "group:2", 11: "series:11"}[e.ShokoSeriesID]
		if Scope(identity.Parse(e.LogicalPath)) != want || Scope(e.ItemToken()) != want {
			t.Fatal(e)
		}
	}
}

func TestOrderTieChainCycleAndPreferredMergeGuard(t *testing.T) {
	members := []shoko.Series{member(3, "TV"), member(2, "TV"), member(1, "TV")}
	for i := range members {
		members[i].AniDB.AirDate = "2020-01-01"
	}
	orderMembers(members, "release_date")
	for i, m := range members {
		if m.IDs.ID != i+1 {
			t.Fatal(members)
		}
	}
	for i := range 2 {
		rel := shoko.SeriesRelation{Type: "Prequel"}
		rel.RelatedIDs.Shoko = i + 2
		members[i].Relations = []shoko.SeriesRelation{rel}
	}
	orderMembers(members, "chronological")
	if members[0].IDs.ID != 3 || members[2].IDs.ID != 1 {
		t.Fatal(members)
	}
	rel := shoko.SeriesRelation{Type: "Prequel"}
	rel.RelatedIDs.Shoko = 1
	members[0].Relations = []shoko.SeriesRelation{rel}
	orderMembers(members, "chronological")
	if members[0].IDs.ID != 1 {
		t.Fatal("cycle did not fall back to date", members)
	}
	policy := Policy{MergeSeasons: true}
	orders := map[int]shoko.SeriesOrdering{1: {Groups: []shoko.OrderingGroup{{SeasonNumber: 1}, {SeasonNumber: 2}}}}
	layout, err := policy.CompileLayout("group:3", members, nil, orders)
	if err != nil || len(layout.Seasons) != 4 {
		t.Fatal(layout, err)
	}
}

func TestReviewQueue(t *testing.T) {
	s := shoko.Snapshot{Series: map[int]shoko.Series{7: member(7, "Unknown"), 8: member(8, "Movie")}, Episodes: map[int]shoko.Episode{}}
	addBinding(&s, 1, 7, 42, "Normal", 1)
	addBinding(&s, 2, 8, 43, "Trailer", 1)
	s.Files[0].IsVariation = true
	s.Files[0].SeriesIDs[0].EpisodeIDs[0].Percentage.Size = 50
	s.Files[0].Locations[0].IsAccessible = false
	issues := Review(s, buildFilms(t, s))
	for _, code := range []string{"undated_show", "orphan_movie_extra", "ambiguous_type", "variation", "split_file", "inaccessible_location"} {
		if !slices.ContainsFunc(issues, func(d Diagnostic) bool { return d.Code == code }) {
			t.Fatal(code, issues)
		}
	}
}

func TestTMDBPinnedPreferredOrdersByAirDate(t *testing.T) {
	// Sequel (2026) sits in a LOWER Shoko group ID (group 1) than Season 1 (2023, group 5).
	// Under tmdb + pinned_preferred, Season 1 (2023) must still seed as Season 01.
	s2 := member(20, "TV")
	s2.Name = "Frieren 2"
	s2.AniDB.AirDate = "2026-01-16"
	s2.IDs.TMDB.Show = []int{209867}
	s1 := member(10, "TV")
	s1.Name = "Frieren"
	s1.AniDB.AirDate = "2023-09-29"
	s1.IDs.TMDB.Show = []int{209867}

	snap := shoko.Snapshot{
		Series:      map[int]shoko.Series{10: s1, 20: s2},
		Episodes:    map[int]shoko.Episode{},
		Groups:      map[int]shoko.Group{1: {Name: "Frieren 2"}, 5: {Name: "Frieren"}},
		GroupSeries: map[int][]int{1: {20}, 5: {10}},
	}
	addBinding(&snap, 1, 20, 201, "Normal", 1)
	addBinding(&snap, 2, 10, 101, "Normal", 1)

	plan, err := Build(snap, Policy{
		StructureMode:    "tmdb",
		SeasonOrdering:   "pinned_preferred",
		VFSRoot:          "/vfs",
		ManagedFolderMap: map[int]string{1: "/media"},
	})
	if err != nil {
		t.Fatal(err)
	}
	layout := plan.Layouts["tmdb:209867"]
	if layout.SeasonNumber(10) != 1 || layout.SeasonNumber(20) != 2 {
		t.Fatalf("expected 2023 series=S01 and 2026 series=S02, got S%d and S%d", layout.SeasonNumber(10), layout.SeasonNumber(20))
	}
}
