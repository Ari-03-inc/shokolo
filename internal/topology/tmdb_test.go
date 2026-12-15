package topology

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/state"
)

func tmdbFixture() shoko.Snapshot {
	return shoko.Snapshot{
		Series:           map[int]shoko.Series{},
		Episodes:         map[int]shoko.Episode{},
		TMDBShows:        map[int]shoko.TMDBShow{},
		TMDBSeasons:      map[int][]shoko.TMDBSeason{},
		TMDBEpisodes:     map[int][]shoko.TMDBEpisode{},
		TMDBEpisodeXRefs: map[int][]shoko.TMDBEpisodeXRef{},
	}
}

func buildTMDB(t *testing.T, s shoko.Snapshot, prior SlotLedger) Plan {
	t.Helper()
	plan, err := Build(s, Policy{StructureMode: "tmdb", VFSRoot: "/vfs", ManagedFolderMap: map[int]string{1: "/media"}, PriorSlots: prior, TitleLanguage: "en"})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestBookwormTMDB(t *testing.T) {
	const name = "Ascendance of a Bookworm"
	s := tmdbFixture()
	s.TMDBShows[91768] = shoko.TMDBShow{ID: 91768, Title: "本好きの下剋上", Titles: []shoko.Title{{Name: name, Language: "en"}}, FirstAiredAt: "2019-10-03"}
	want := map[int]Position{}
	for _, part := range []struct {
		id, season, first, count int
		date, kind               string
	}{
		{12, 0, 1, 2, "2020-03", "OVA"}, {13, 1, 27, 10, "2022", "TV"}, {14, 2, 1, 12, "2026", "TV"}, {15, 1, 15, 12, "2020-04-05", "TV"}, {16, 1, 1, 14, "2019", "TV"},
	} {
		series := member(part.id, part.kind)
		series.Name = fmt.Sprintf("Member %d", part.id)
		series.IDs.TMDB.Show = []int{91768}
		series.AniDB.AirDate = part.date
		s.Series[part.id] = series
		for i := range part.count {
			eid := 100*part.id + i
			addBinding(&s, eid, part.id, eid, "Normal", i+1)
			s.Episodes[eid].AniDB.ID = eid + 10000
			s.TMDBEpisodes[91768] = append(s.TMDBEpisodes[91768], shoko.TMDBEpisode{ID: eid + 20000, SeasonNumber: part.season, EpisodeNumber: part.first + i})
			s.TMDBEpisodeXRefs[91768] = append(s.TMDBEpisodeXRefs[91768], shoko.TMDBEpisodeXRef{AnidbEpisodeID: eid + 10000, TmdbEpisodeID: eid + 20000})
			want[eid] = Position{part.season, part.first + i}
		}
	}
	p := buildTMDB(t, s, nil)
	l := p.Layouts["tmdb:91768"]
	if len(p.Entries) != len(want) || len(p.Slots) != 1 || len(l.TMDB.Seasons) != 3 || !slices.Equal(l.TMDB.Seasons[1].SeriesIDs, []int{16, 15, 13}) {
		t.Fatal(len(p.Entries), p.Slots, l.Seasons)
	}
	for _, e := range p.Entries {
		pos := want[e.ShokoEpisodeID]
		if pos != (Position{e.SeasonNumber, e.EpisodeNumber}) ||
			!strings.HasPrefix(e.LogicalPath, fmt.Sprintf("Series/%s (2019)/Season %02d/%s - S%02dE%02d ", name, pos.Season, name, pos.Season, pos.Number)) {
			t.Fatal(e)
		}
	}
	// No TMDB show text, and an earlier special, must still choose Part 1.
	delete(s.TMDBShows, 91768)
	s.Series[12].AniDB.AirDate = "2018"
	if got := buildTMDB(t, s, nil).Entries[0].ItemDir; got != "Series/Member 16 (2019)" {
		t.Fatal(got)
	}
}

func TestTMDBSpansCollisionsAndFallbacks(t *testing.T) {
	s := tmdbFixture()
	for id, kind := range map[int]string{1: "TV", 2: "OVA", 3: "Web", 4: "TVSpecial", 5: "Other", 6: "MusicVideo"} {
		series := member(id, kind)
		series.IDs.TMDB.Show = []int{10}
		s.Series[id] = series
		addBinding(&s, id, id, id, "Normal", 1)
		s.Episodes[id].AniDB.ID = id
	}
	for i, kind := range []string{"Normal", "Normal", "Credits", "Trailer", "Special", "Parody", "Other", "Normal"} {
		id := i + 7
		addBinding(&s, id, 1, id, kind, i+2)
		s.Episodes[id].AniDB.ID = id
	}
	s.TMDBEpisodes[10] = []shoko.TMDBEpisode{
		{ID: 100, SeasonNumber: 1, EpisodeNumber: 2},
		{ID: 101, SeasonNumber: 1, EpisodeNumber: 3},
		{ID: 102, SeasonNumber: 0, EpisodeNumber: 1},
		{ID: 103, SeasonNumber: 2, EpisodeNumber: 2, IsHidden: true},
		{ID: 104, SeasonNumber: 1, EpisodeNumber: 1},
		{ID: 105, SeasonNumber: 1, EpisodeNumber: 24},
	}
	s.TMDBSeasons[10] = []shoko.TMDBSeason{{SeasonNumber: 2}}
	s.TMDBEpisodeXRefs[10] = []shoko.TMDBEpisodeXRef{
		{AnidbEpisodeID: 1, TmdbEpisodeID: 101, Index: 2},
		{AnidbEpisodeID: 1, TmdbEpisodeID: 100, Index: 1},
		{AnidbEpisodeID: 7, TmdbEpisodeID: 100},
		{AnidbEpisodeID: 8, TmdbEpisodeID: 103},
		{AnidbEpisodeID: 2, TmdbEpisodeID: 0},
	}
	ep := s.Episodes[14]
	ep.IDs.TMDB.Episode = []int{104}
	s.Episodes[14] = ep
	prior := SlotLedger{}
	for _, key := range []state.SlotKey{{Scope: "tmdb:10", Kind: state.Special, ShokoID: 2}, {Scope: "tmdb:10", Kind: state.Season, ShokoID: 3, OrderingGroup: "default"}} {
		prior[key] = state.Slot{SlotKey: key, Number: 1}
	}
	p := buildTMDB(t, s, prior)
	if len(p.Entries) != 15 || len(p.Diagnostics) != 1 || p.Diagnostics[0].Code != "tmdb_episode_collision" {
		t.Fatal(p.Entries, p.Diagnostics)
	}
	seen := map[Position]bool{}
	for _, e := range p.Entries {
		pos := Position{e.SeasonNumber, e.EpisodeNumber}
		if seen[pos] {
			t.Fatal("duplicate", e)
		}
		seen[pos] = true
		switch e.StableKey {
		case "file:1/episode:1":
			if pos != (Position{1, 2}) {
				t.Fatal(e)
			}
		case "file:1/episode:1/tmdb:101":
			if pos != (Position{1, 3}) {
				t.Fatal(e)
			}
		case "file:8/episode:8":
			if pos != (Position{1, 4}) {
				t.Fatal(e)
			}
		case "file:14/episode:14":
			if pos != (Position{1, 1}) {
				t.Fatal(e)
			}
		case "file:3/episode:3":
			if pos != (Position{3, 1}) {
				t.Fatal(e)
			}
		default:
			if pos.Season != 0 || pos.Number <= 1 {
				t.Fatal(e)
			}
		}
	}
	slices.Reverse(s.Files)
	if !slices.EqualFunc(buildTMDB(t, s, p.Slots).Entries, p.Entries, func(a, b Entry) bool { return a.StableKey == b.StableKey && a.LogicalPath == b.LogicalPath }) {
		t.Fatal("import order changed placement")
	}
}
