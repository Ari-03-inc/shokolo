package topology

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
)

func member(id int, kind string) shoko.Series {
	return shoko.Series{IDs: shoko.IDs{ID: id}, AniDB: &shoko.AnimeMetadata{Type: kind}}
}

func regular(number int) shoko.Episode {
	return shoko.Episode{AniDB: &shoko.AnimeMetadata{Type: "Episode", EpisodeNumber: number}}
}

func TestNonMovieSeasonsKeepShokoOrder(t *testing.T) {
	members := []shoko.Series{
		member(50, "Movie"),
		member(10, "TV"),
		member(40, "OVA"), member(40, "OVA"),
		member(20, "Web"),
		member(30, "Movie"),
		member(60, "TVSpecial"),
		member(70, "Unknown"),
	}
	layout := NewGroupLayout(members)
	if len(layout.OrderedMembers) != 5 {
		t.Fatal(layout.OrderedMembers)
	}
	for index, series := range layout.OrderedMembers {
		want := index + 1
		if got := layout.SeasonNumber(series.IDs.ID); got != want {
			t.Errorf("%s series %d season = %d, want %d", series.AniDB.Type, series.IDs.ID, got, want)
		}
	}
}

func TestSeriesWithoutMetadataStillGetsASeason(t *testing.T) {
	series := shoko.Series{IDs: shoko.IDs{ID: 1}}
	layout := NewGroupLayout([]shoko.Series{series})
	if layout.SeasonNumber(1) != 1 {
		t.Fatal(layout)
	}
}

func TestMovieGroupHasNoSeasons(t *testing.T) {
	layout := NewGroupLayout([]shoko.Series{member(1, "Movie"), member(2, "MOVIE")})
	if len(layout.OrderedMembers) != 0 || len(layout.Seasons) != 0 {
		t.Fatal(layout)
	}
}

func TestSeasonZeroAcrossLargeGroups(t *testing.T) {
	s := shoko.Snapshot{
		Series: make(map[int]shoko.Series), Episodes: make(map[int]shoko.Episode),
		Groups: map[int]shoko.Group{1: {Name: "Show"}}, GroupSeries: map[int][]int{1: {}},
	}
	for i := 1; i <= 150; i++ {
		s.Series[i] = member(i, "TV")
		s.GroupSeries[1] = append(s.GroupSeries[1], i)
		addBinding(&s, i, i, i, "Special", 1)
	}
	addBinding(&s, 401, 1, 401, "Special", 401)
	for i := 1; i <= 250; i++ {
		addBinding(&s, 500+i, 1, 500+i, "Credits", i)
	}
	for i, k := range []string{"Trailer", "Parody", "Other", "", ""} {
		addBinding(&s, 800+i, 1, 800+i, k, 1)
		if k == "" {
			ep := s.Episodes[800+i]
			ep.AniDB = nil
			s.Episodes[800+i] = ep
		}
	}
	p := buildFilms(t, s)
	if len(p.Entries) != len(s.Files) {
		t.Fatal(len(p.Entries))
	}
	seen := map[int]bool{}
	for _, e := range p.Entries {
		n := e.EpisodeNumber
		if e.SeasonNumber != 0 || n < 1 || n > 99999 || seen[n] {
			t.Fatal(e)
		}
		seen[n] = true
	}
	positions := p.Layouts["group:1"].Positions
	if positions[EpisodeKey{1, 401}].Number != 401 || positions[EpisodeKey{1, 1}].Number != 1 || positions[EpisodeKey{1, 501}].Number != 2 {
		t.Fatal(positions)
	}
	slices.Reverse(s.Files)
	slices.Reverse(s.GroupSeries[1])
	next, err := Build(s, Policy{VFSRoot: "/vfs", ManagedFolderMap: map[int]string{1: "/media"}, PriorSlots: p.Slots})
	if err != nil {
		t.Fatal(err)
	}
	for id, position := range positions {
		if next.Layouts["group:1"].Positions[id] != position {
			t.Fatal(id, position)
		}
	}
}

// While a move between groups is only half read, two groups can list the same
// series. The series' own parent group decides which show it is a season of.
func TestSeriesFollowsItsParentGroupWhenTwoGroupsListIt(t *testing.T) {
	series := member(7, "TV")
	series.Name = "Show"
	for _, parent := range []int{3, 4} {
		series.IDs.ParentGroup = parent
		id := 42
		seriesID := 7
		snapshot := shoko.Snapshot{
			Files: []shoko.File{{
				ID:        9,
				Locations: []shoko.Location{{ManagedFolderID: 1, RelativePath: "a.mkv", IsAccessible: true}},
				SeriesIDs: []shoko.FileCrossReference{{
					SeriesID:   shoko.SeriesCrossReferenceIDs{ID: &seriesID},
					EpisodeIDs: []shoko.EpisodeCrossReferenceIDs{{ID: &id}},
				}},
			}},
			Series:      map[int]shoko.Series{7: series},
			Groups:      map[int]shoko.Group{3: {Name: "Three"}, 4: {Name: "Four"}},
			GroupSeries: map[int][]int{3: {7}, 4: {7}},
			Episodes:    map[int]shoko.Episode{42: regular(1)},
		}
		plan, err := Build(snapshot, Policy{VFSRoot: "/vfs", ManagedFolderMap: map[int]string{1: "/media"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Entries) != 1 || plan.Entries[0].ShokoGroupID != parent {
			t.Fatalf("parent group %d: entries = %#v", parent, plan.Entries)
		}
	}
}

func TestFallbackEpisodesAvoidPreferredCoordinates(t *testing.T) {
	s := singleFileSnapshot("one.mkv", "Show")
	addBinding(&s, 10, 7, 43, "Episode", 2)
	s.SeriesOrderings = map[int]shoko.SeriesOrdering{7: {Groups: []shoko.OrderingGroup{{
		ID: "first", SeasonNumber: 1,
		Episodes: []shoko.OrderingEpisode{{ShokoEpisodeID: intPtr(43), EpisodeNumber: 1}},
	}}}}
	check := func(want map[int]int) {
		t.Helper()
		p := buildFilms(t, s)
		if len(p.Entries) != len(want) {
			t.Fatal(p.Entries)
		}
		for _, e := range p.Entries {
			n := want[e.ShokoEpisodeID]
			if e.SeasonNumber != 1 || e.EpisodeNumber != n || !strings.Contains(e.LogicalPath, fmt.Sprintf("S01E%02d ", n)) {
				t.Fatal(e)
			}
		}
	}
	check(map[int]int{43: 1, 42: 2})
	addBinding(&s, 11, 7, 44, "Episode", 1)
	addBinding(&s, 12, 7, 41, "Episode", 5)
	slices.Reverse(s.Files)
	check(map[int]int{43: 1, 42: 2, 44: 3, 41: 5})
}

func TestConflictingEpisodeParentsKeepPerSeriesPositions(t *testing.T) {
	s := singleFileSnapshot("one.mkv", "Show")
	s.Series[8] = member(8, "TV")
	addBinding(&s, 10, 8, 42, "Episode", 1)
	p := buildFilms(t, s)
	if len(p.Entries) != 2 || p.Entries[0].ItemDir == p.Entries[1].ItemDir {
		t.Fatal(p)
	}
	s.Groups = map[int]shoko.Group{3: {Name: "Group"}}
	s.GroupSeries = map[int][]int{3: {7, 8}}
	slices.Reverse(s.Files)
	p = buildFilms(t, s)
	if len(p.Entries) != 2 || p.Entries[0].SeasonNumber != 1 || p.Entries[1].SeasonNumber != 2 {
		t.Fatal(p)
	}
}

func TestMissingPositionSkipsOnlyInvalidBinding(t *testing.T) {
	s := singleFileSnapshot("one.mkv", "Show")
	s.Series[8] = member(88, "TV") // The series response has an inconsistent ID.
	addBinding(&s, 10, 8, 43, "Episode", 1)
	p := buildFilms(t, s)
	if len(p.Entries) != 1 || p.Entries[0].ShokoFileID != 9 || len(p.Diagnostics) != 1 {
		t.Fatal(p)
	}
	if d := p.Diagnostics[0]; d.FileID != 10 || d.Severity != "warning" || !strings.Contains(d.Message, "episode 43") {
		t.Fatal(d)
	}
}
