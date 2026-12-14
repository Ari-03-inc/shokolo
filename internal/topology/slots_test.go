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
	if len(p.Entries) != 3 || len(layout.Seasons) != 2 || layout.Seasons[1].Name != "Return" || layout.Positions[EpisodeKey{7, 42}] != (Position{2, 1}) || layout.Positions[EpisodeKey{7, 43}] != (Position{0, 2}) || layout.Positions[EpisodeKey{7, 44}] != (Position{1, 5}) {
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
	if p.Slots[key].Tombstone || p.Slots[key].Number != 2 || p.Layouts["series:7"].Positions[EpisodeKey{7, 42}] != (Position{2, 1}) {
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
	if next.Layouts["series:7"].Positions[EpisodeKey{7, 44}].Number != 2 {
		t.Fatal(next)
	}
	addBinding(&s, 10, 7, 43, "Special", 1)
	restored := build()
	if restored.Slots[key] != original.Slots[key] || restored.Layouts["series:7"].Positions[EpisodeKey{7, 44}].Number != 2 {
		t.Fatal(restored)
	}
}

func TestSeasonSlotsFollowReplacementOrderings(t *testing.T) {
	s := singleFileSnapshot("show.mkv", "Show")
	s.SeriesOrderings = make(map[int]shoko.SeriesOrdering)
	policy := Policy{VFSRoot: "/vfs", ManagedFolderMap: map[int]string{1: "/media"}}
	build := func(scope string, want ...int) {
		t.Helper()
		p, err := Build(s, policy)
		if err != nil {
			t.Fatal(err)
		}
		seasons := p.Layouts[scope].Seasons
		if len(seasons) != len(want) {
			t.Fatal(seasons)
		}
		for i, id := range want {
			if seasons[i].Number != i+1 || seasons[i].SeriesID != id {
				t.Fatalf("want series %v in season order, got %v", want, seasons)
			}
		}
		if len(p.Entries) != 1 || p.Entries[0].SeasonNumber != 1 {
			t.Fatal(p.Entries)
		}
		policy.PriorSlots = p.Slots
	}
	first := shoko.OrderingGroup{ID: "anidb-1", SeasonNumber: 1}
	second := shoko.OrderingGroup{ID: "anidb-2", SeasonNumber: 2}
	build("series:7", 7)
	s.SeriesOrderings[7] = shoko.SeriesOrdering{Groups: []shoko.OrderingGroup{first}}
	build("series:7", 7)
	delete(s.SeriesOrderings, 7)
	build("series:7", 7)
	s.Series[8], s.Series[9] = member(8, "TV"), member(9, "TV")
	s.Groups = map[int]shoko.Group{3: {Name: "Show"}}
	s.GroupSeries = map[int][]int{3: {7, 8, 9}}
	build("group:3", 7, 8, 9)
	for id := range s.Series {
		s.SeriesOrderings[id] = shoko.SeriesOrdering{Groups: []shoko.OrderingGroup{first}}
	}
	build("group:3", 7, 8, 9)
	s.SeriesOrderings[7] = shoko.SeriesOrdering{Groups: []shoko.OrderingGroup{second, first}}
	build("group:3", 7, 8, 9, 7)
	delete(s.SeriesOrderings, 7)
	build("group:3", 7, 8, 9)
	s.SeriesOrderings[7] = shoko.SeriesOrdering{Groups: []shoko.OrderingGroup{second, first}}
	build("group:3", 7, 8, 9, 7)
	// A whole ordering can be replaced while the show is absent.
	retired, err := Build(shoko.Snapshot{}, policy)
	if err != nil {
		t.Fatal(err)
	}
	policy.PriorSlots = retired.Slots
	first.ID, second.ID = "custom-1", "custom-2"
	s.SeriesOrderings[7] = shoko.SeriesOrdering{Groups: []shoko.OrderingGroup{second, first}}
	build("group:3", 7, 8, 9, 7)
	for group, want := range map[string]int{first.ID: 1, second.ID: 4} {
		key := state.SlotKey{Scope: "group:3", Kind: state.Season, ShokoID: 7, OrderingGroup: group}
		if policy.PriorSlots[key].Number != want {
			t.Fatal(policy.PriorSlots)
		}
	}
}

func TestSeasonSlotToggleAndLivePreference(t *testing.T) {
	// Toggle between two named orderings of different sizes inside a group:
	// anidb-1 -> tmdb-1..3 -> anidb-1 -> tmdb-1..3 keeps tmdb-1=1, tmdb-2=3, tmdb-3=4.
	s := singleFileSnapshot("show.mkv", "Show")
	s.Series[8] = member(8, "TV")
	s.Groups = map[int]shoko.Group{3: {Name: "Show"}}
	s.GroupSeries = map[int][]int{3: {7, 8}}
	s.SeriesOrderings = make(map[int]shoko.SeriesOrdering)
	policy := Policy{VFSRoot: "/vfs", ManagedFolderMap: map[int]string{1: "/media"}}
	step := func(groups ...shoko.OrderingGroup) Plan {
		t.Helper()
		s.SeriesOrderings[7] = shoko.SeriesOrdering{Groups: groups}
		p, err := Build(s, policy)
		if err != nil {
			t.Fatal(err)
		}
		policy.PriorSlots = p.Slots
		return p
	}
	anidb1 := shoko.OrderingGroup{ID: "anidb-1", SeasonNumber: 1}
	tmdb1 := shoko.OrderingGroup{ID: "tmdb-1", SeasonNumber: 1}
	tmdb2 := shoko.OrderingGroup{ID: "tmdb-2", SeasonNumber: 2}
	tmdb3 := shoko.OrderingGroup{ID: "tmdb-3", SeasonNumber: 3}

	step(anidb1)
	step(tmdb1, tmdb2, tmdb3)
	step(anidb1)
	final := step(tmdb1, tmdb2, tmdb3)
	for id, want := range map[string]int{"tmdb-1": 1, "tmdb-2": 3, "tmdb-3": 4} {
		key := state.SlotKey{Scope: "group:3", Kind: state.Season, ShokoID: 7, OrderingGroup: id}
		if got := final.Slots[key]; got.Number != want || got.Tombstone {
			t.Fatalf("group %s: got %+v, want live season %d", id, got, want)
		}
	}
	if len(final.Entries) != 1 || final.Entries[0].SeasonNumber != 1 {
		t.Fatalf("expected file to stay in Season 01, got %+v", final.Entries)
	}

	// Replacement ordering must inherit the live season rather than a retired tombstone:
	// [a-1, a-2] -> [a-2] -> [c-1] keeps c-1 at Season 02.
	s2 := singleFileSnapshot("show.mkv", "Show")
	s2.SeriesOrderings = make(map[int]shoko.SeriesOrdering)
	p2 := Policy{VFSRoot: "/vfs", ManagedFolderMap: map[int]string{1: "/media"}}
	step2 := func(groups ...shoko.OrderingGroup) Plan {
		t.Helper()
		s2.SeriesOrderings[7] = shoko.SeriesOrdering{Groups: groups}
		p, err := Build(s2, p2)
		if err != nil {
			t.Fatal(err)
		}
		p2.PriorSlots = p.Slots
		return p
	}
	a1 := shoko.OrderingGroup{ID: "a-1", SeasonNumber: 1}
	a2 := shoko.OrderingGroup{ID: "a-2", SeasonNumber: 2}
	c1 := shoko.OrderingGroup{ID: "c-1", SeasonNumber: 1}
	step2(a1, a2)
	step2(a2)
	replaced := step2(c1)
	cKey := state.SlotKey{Scope: "series:7", Kind: state.Season, ShokoID: 7, OrderingGroup: "c-1"}
	if got := replaced.Slots[cKey]; got.Number != 2 || got.Tombstone {
		t.Fatalf("expected c-1 to inherit live season 2, got %+v", got)
	}
	if len(replaced.Entries) != 1 || replaced.Entries[0].SeasonNumber != 2 {
		t.Fatalf("expected file to stay in Season 02, got %+v", replaced.Entries)
	}
}

func TestRecreatedGroupReleasesFolderAndRevivalKeepsNewOwner(t *testing.T) {
	s := singleFileSnapshot("show.mkv", "Show")
	s.Groups = map[int]shoko.Group{3: {Name: "Show"}}
	s.GroupSeries = map[int][]int{3: {7}}
	initial := buildFilms(t, s)
	s.Groups = map[int]shoko.Group{9: {Name: "Show"}}
	s.GroupSeries = map[int][]int{9: {7}}
	policy := Policy{VFSRoot: "/vfs", ManagedFolderMap: map[int]string{1: "/media"}, PriorSlots: initial.Slots}
	next, err := Build(s, policy)
	old := state.SlotKey{Scope: "group:3", Kind: state.Folder}
	if err != nil || len(next.Entries) != 1 || !next.Slots[old].Tombstone || next.Entries[0].ItemDir != "Series/Show" {
		t.Fatal(next, err)
	}
	s.Groups[3] = shoko.Group{Name: "Show"}
	s.GroupSeries[3] = []int{8}
	s.Series[8] = member(8, "TV")
	addBinding(&s, 10, 8, 43, "Episode", 1)
	policy.PriorSlots = next.Slots
	revived, err := Build(s, policy)
	if err != nil || len(revived.Entries) != 2 || revived.Slots[old].Tombstone || revived.Slots[old].Slug != "Show [Shoko Group=3]" {
		t.Fatal(revived, err)
	}
	for _, e := range revived.Entries {
		if e.ItemDir != map[int]string{3: "Series/Show [Shoko Group=3]", 9: "Series/Show"}[e.ShokoGroupID] {
			t.Fatal(e)
		}
	}
}

func TestLiveFolderReservedBeforeFirstFile(t *testing.T) {
	s := singleFileSnapshot("show.mkv", "Show")
	s.Series[8] = shoko.Series{IDs: shoko.IDs{ID: 8}, Name: "Show", AniDB: &shoko.AnimeMetadata{Type: "TV"}}
	first := buildFilms(t, s)
	seven := state.SlotKey{Scope: "series:7", Kind: state.Folder}
	eight := state.SlotKey{Scope: "series:8", Kind: state.Folder}
	if first.Slots[seven].Slug == first.Slots[eight].Slug || first.Slots[eight].Tombstone {
		t.Fatal(first.Slots)
	}
	addBinding(&s, 10, 8, 43, "Episode", 1)
	next, err := Build(s, Policy{VFSRoot: "/vfs", ManagedFolderMap: map[int]string{1: "/media"}, PriorSlots: first.Slots})
	if err != nil || len(next.Entries) != 2 || next.Entries[0].ItemDir == next.Entries[1].ItemDir {
		t.Fatal(next, err)
	}
	for _, e := range next.Entries {
		key := state.SlotKey{Scope: ShowScope(0, e.ShokoSeriesID), Kind: state.Folder}
		if e.ItemDir != "Series/"+first.Slots[key].Slug {
			t.Fatal(e)
		}
	}
}
