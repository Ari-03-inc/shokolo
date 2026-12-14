package topology

import (
	"strings"
	"testing"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/state"
)

func TestPinnedFolderAndSeasonSeeds(t *testing.T) {
	s := singleFileSnapshot("show.mkv", "Show")
	s.Series[7].AniDB.AirDate = "2011-02-01"
	s.Series[8] = member(8, "OVA")
	s.Series[8].AniDB.AirDate = "2015-01-01"
	s.Groups = map[int]shoko.Group{3: {Name: "Franchise", IDs: shoko.GroupIDs{ID: 3, PreferredSeries: intPtr(8), MainSeries: 7}}}
	s.GroupSeries = map[int][]int{3: {7, 7, 8}}
	addBinding(&s, 10, 8, 43, "Episode", 1)
	p := buildFilms(t, s)
	if p.Entries[1].ItemDir != "Series/Franchise (2015)" || p.Entries[1].SeasonNumber != 2 {
		t.Fatal(p.Entries)
	}
	s.Series[6] = member(6, "TV")
	s.Series[6].AniDB.AirDate = "1998-01-01"
	s.GroupSeries[3] = []int{6, 8, 7}
	s.Groups[3] = shoko.Group{Name: "Renamed"}
	s.Series[8].AniDB.AirDate = "2017-01-01"
	next, err := Build(s, Policy{VFSRoot: "/vfs", ManagedFolderMap: map[int]string{1: "/media"}, PriorSlots: p.Slots})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range next.Entries {
		if entry.ItemDir != "Series/Franchise (2015)" || entry.SeasonNumber != entry.ShokoSeriesID-6 {
			t.Fatal(entry)
		}
	}
	if next.Layouts["group:3"].SeasonNumber(6) != 3 {
		t.Fatal(next.Layouts)
	}
}

func TestPreferredGroupsRetireAndRestore(t *testing.T) {
	s := singleFileSnapshot("Show/S01E13.mkv", "Show")
	addBinding(&s, 10, 7, 43, "Special", 401)
	addBinding(&s, 11, 7, 44, "Normal", 5)
	s.Episodes[42].AniDB.EpisodeNumber = 13
	a := shoko.OrderingGroup{ID: "custom:1", SeasonNumber: 1, Name: "Origin", Episodes: []shoko.OrderingEpisode{{ID: "44", EpisodeNumber: 3}, {ID: "44", EpisodeNumber: 4}, {ShokoEpisodeID: intPtr(43), EpisodeNumber: 99, IsSpecial: true}}}
	b := shoko.OrderingGroup{SeasonNumber: 2, Name: "Return", Episodes: []shoko.OrderingEpisode{{ShokoEpisodeID: intPtr(42), EpisodeNumber: 1}}}
	sp := shoko.OrderingGroup{IsSpecial: true, Episodes: []shoko.OrderingEpisode{{ShokoEpisodeID: intPtr(43), EpisodeNumber: 2}}}
	s.SeriesOrderings = map[int]shoko.SeriesOrdering{7: {Groups: []shoko.OrderingGroup{b, a, sp}}}
	p := buildFilms(t, s)
	layout := p.Layouts["series:7"]
	if len(p.Entries) != 3 || len(layout.Seasons) != 2 || layout.Seasons[1].Name != "Return" || layout.Positions[42] != (Position{2, 1}) || layout.Positions[43] != (Position{0, 2}) || layout.Positions[44] != (Position{1, 5}) {
		t.Fatal(p)
	}
	if len(p.Diagnostics) != 2 || !strings.Contains(p.Diagnostics[0].Message, "null ShokoEpisodeID") || !strings.Contains(p.Diagnostics[1].Message, "AniDB") {
		t.Fatal(p.Diagnostics)
	}
	key := state.SlotKey{Scope: "series:7", Kind: state.Season, ShokoID: 7, OrderingGroup: "season:2"}
	rebuild := func(groups ...shoko.OrderingGroup) {
		t.Helper()
		s.SeriesOrderings[7] = shoko.SeriesOrdering{Groups: groups}
		var err error
		p, err = Build(s, Policy{VFSRoot: "/vfs", ManagedFolderMap: map[int]string{1: "/media"}, PriorSlots: p.Slots})
		if err != nil {
			t.Fatal(err)
		}
	}
	rebuild(a, sp)
	if !p.Slots[key].Tombstone || p.Slots[key].Number != 2 {
		t.Fatal(p.Slots)
	}
	rebuild(a, sp, shoko.OrderingGroup{ID: "new", SeasonNumber: 3}, b)
	if p.Slots[key].Tombstone || p.Slots[key].Number != 2 || p.Layouts["series:7"].Positions[42] != (Position{2, 1}) {
		t.Fatal(p)
	}
}

func TestUnscopedFileCrossReferencesAndExtension(t *testing.T) {
	s := singleFileSnapshot("Show/ep.m?k:v...", "Show")
	s.Series[8] = member(8, "Web")
	s.Episodes[43] = shoko.Episode{IDs: shoko.IDs{ID: 43, ParentSeries: 8}, AniDB: &shoko.AnimeMetadata{Type: "Normal", EpisodeNumber: 3}}
	s.Files[0].SeriesIDs = []shoko.FileCrossReference{{EpisodeIDs: []shoko.EpisodeCrossReferenceIDs{{ID: intPtr(42)}, {ID: intPtr(43)}}}}
	p := buildFilms(t, s)
	if len(p.Entries) != 2 {
		t.Fatal(p)
	}
	for _, e := range p.Entries {
		if e.ShokoSeriesID != e.ShokoEpisodeID-35 || e.SeasonNumber != 1 || !strings.HasSuffix(e.LogicalPath, ".m_k_v") {
			t.Fatal(e)
		}
	}
}

func TestSpecialReservationSurvivesTagFilterAndReappearance(t *testing.T) {
	s := singleFileSnapshot("show.mkv", "Show")
	addBinding(&s, 10, 7, 43, "Special", 1)
	policy := Policy{VFSRoot: "/vfs", ManagedFolderMap: map[int]string{1: "/media"}}
	build := func() Plan {
		t.Helper()
		p, err := Build(s, policy)
		if err != nil {
			t.Fatal(err)
		}
		policy.PriorSlots = p.Slots
		return p
	}
	key := state.SlotKey{Scope: "series:7", Kind: state.Special, ShokoID: 43}
	original := build()
	policy.IncludeTags = "Comedy, Sci-Fi"
	filtered := build()
	if len(filtered.Entries) > 0 || len(filtered.Diagnostics) != 1 || !strings.Contains(filtered.Diagnostics[0].Message, "include_tags") || !filtered.Slots[key].Tombstone || original.Slots[key].Tombstone {
		t.Fatal(filtered)
	}
	s.SeriesTags = map[int][]shoko.Tag{7: {{Name: "sci-fi"}}}
	delete(s.Episodes, 43)
	s.Files = s.Files[:1]
	addBinding(&s, 11, 7, 44, "Special", 1)
	next := build()
	if next.Layouts["series:7"].Positions[44].Number != 2 {
		t.Fatal(next)
	}
	addBinding(&s, 10, 7, 43, "Special", 1)
	restored := build()
	if restored.Slots[key] != original.Slots[key] || restored.Layouts["series:7"].Positions[44].Number != 2 {
		t.Fatal(restored)
	}
}
