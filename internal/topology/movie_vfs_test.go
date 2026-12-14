package topology

import (
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
)

func filmSnapshot() shoko.Snapshot {
	s := singleFileSnapshot("Film/main.mkv", "Your Name.")
	s.Series[7] = shoko.Series{IDs: shoko.IDs{ID: 7, AniDB: 11863}, Name: "Your Name.", AniDB: &shoko.AnimeMetadata{Type: "mOvIe", AirDate: "2016-08-26"}}
	return s
}

func addBinding(s *shoko.Snapshot, file, series, episode int, kind string, number int) {
	s.Episodes[episode] = shoko.Episode{IDs: shoko.IDs{ID: episode, ParentSeries: series}, AniDB: &shoko.AnimeMetadata{Type: kind, EpisodeNumber: number}}
	s.Files = append(s.Files, shoko.File{ID: file,
		Locations: []shoko.Location{{ManagedFolderID: 1, IsAccessible: true, RelativePath: fmt.Sprintf("Film/%d.mkv", file)}},
		SeriesIDs: []shoko.FileCrossReference{{SeriesID: shoko.SeriesCrossReferenceIDs{ID: &series}, EpisodeIDs: []shoko.EpisodeCrossReferenceIDs{{ID: &episode}}}},
	})
}

func buildFilms(t *testing.T, s shoko.Snapshot) Plan {
	t.Helper()
	p, err := Build(s, Policy{VFSRoot: "/vfs", ManagedFolderMap: map[int]string{1: "/media"}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestStandaloneMovieAndFranchiseExtras(t *testing.T) {
	s := filmSnapshot()
	p := buildFilms(t, s)
	const folder = "Movies/Your Name. (2016)"
	const link = folder + "/Your Name. (2016) [Shoko Movie=7] [AniDB Anime=11863] [Shoko Episode=42] [Shoko File=9].mkv"
	if len(p.Entries) != 1 || p.Entries[0].LogicalPath != link || len(p.Diagnostics) != 0 {
		t.Fatal(p)
	}
	s.Groups = map[int]shoko.Group{5: {Name: "Franchise"}}
	s.GroupSeries = map[int][]int{5: {7}}
	kinds := []string{"Trailer", "Special", "Credits", "Parody", "Other"}
	for i, kind := range kinds {
		addBinding(&s, 10+i, 7, 50+i, kind, 1)
	}
	p = buildFilms(t, s)
	if len(p.Entries) != 6 || !slices.Equal(p.ThemePairs, []ThemePair{{VFSDir: folder, SourceDir: "/media/Film"}}) {
		t.Fatal(p)
	}
	for _, e := range p.Entries {
		if e.MediaRoot != "Movies" || e.ItemDir != folder || e.SeasonDir != "" || e.ShokoGroupID != 5 || e.AniDBAnimeID != 11863 || e.SeasonNumber != 0 || strings.Contains(e.LogicalPath, "Shoko Group") {
			t.Fatal(e)
		}
		if e.ShokoEpisodeID == 42 {
			if e.Kind != KindMovie || e.LogicalPath != link {
				t.Fatal(e)
			}
			continue
		}
		want := []string{"trailer", "featurette", "extra", "extra", "extra"}[e.ShokoEpisodeID-50]
		if e.Kind != KindMovieExtra || e.ExtraKind != want || filepath.Dir(e.LogicalPath) != folder+"/"+want+"s" || !strings.Contains(e.LogicalPath, fmt.Sprintf("[Shoko Movie=7] [AniDB Anime=11863] [Shoko Episode=%d] [Shoko File=%d]", e.ShokoEpisodeID, e.ShokoFileID)) {
			t.Fatal(e)
		}
	}
}

func TestMoviePartOrdering(t *testing.T) {
	for _, mode := range []string{"episodes", "split", "releases"} {
		t.Run(mode, func(t *testing.T) {
			s := filmSnapshot()
			if mode == "episodes" {
				addBinding(&s, 2, 7, 43, "Normal", 2)
			} else {
				addBinding(&s, 2, 7, 42, "Normal", 1)
			}
			if mode == "split" {
				for i := range s.Files {
					s.Files[i].SeriesIDs[0].EpisodeIDs[0].Percentage = shoko.CrossReferencePercentage{Start: i * 50, End: (i + 1) * 50, Size: 50, Group: 2}
				}
				s.Files[1].IsVariation = true
			}
			p := buildFilms(t, s)
			slices.Reverse(s.Files)
			if len(p.Entries) != 2 || !reflect.DeepEqual(p, buildFilms(t, s)) {
				t.Fatal(p)
			}
			for i, e := range p.Entries {
				if mode == "releases" {
					if e.PartNumber != 0 || strings.Contains(e.LogicalPath, " - pt") {
						t.Fatal(e)
					}
				} else if e.PartNumber != i+1 || e.ShokoFileID != []int{9, 2}[i] || !strings.Contains(e.LogicalPath, fmt.Sprintf("Your Name. (2016) - pt%d [Shoko Movie=7]", i+1)) {
					t.Fatal(e)
				}
			}
		})
	}
}

func TestSplitMovieAlongsideCompleteRelease(t *testing.T) {
	s := filmSnapshot()
	film := s.Series[7]
	film.Name = "Finale Part 2"
	s.Series[7] = film
	for i, id := range []int{3, 8} {
		addBinding(&s, id, 7, 42, "Normal", 1)
		s.Files[i+1].SeriesIDs[0].EpisodeIDs[0].Percentage = shoko.CrossReferencePercentage{Start: i * 50, End: (i + 1) * 50, Group: 2}
	}
	plan := buildFilms(t, s)
	if len(plan.Entries) != 3 {
		t.Fatal(plan)
	}
	for _, entry := range plan.Entries {
		want := map[int]int{9: 0, 3: 1, 8: 2}[entry.ShokoFileID]
		if entry.PartNumber != want || !strings.HasPrefix(filepath.Base(entry.LogicalPath), "Finale Part 2 (2016)") {
			t.Fatal(entry)
		}
	}
}

func TestDisambiguateOnlyCollidingItems(t *testing.T) {
	s := filmSnapshot()
	s.Groups = map[int]shoko.Group{5: {Name: "Same:Title"}}
	s.GroupSeries = map[int][]int{5: {10, 11}}
	for i, kind := range []string{"OVA", "TV", "Web", "Movie", "Movie", "MusicVideo"} {
		id := 10 + i
		name := "Same/Title"
		if kind == "MusicVideo" {
			name = "Unique"
		}
		s.Series[id] = shoko.Series{IDs: shoko.IDs{ID: id}, Name: name, AniDB: &shoko.AnimeMetadata{Type: kind, AirDate: "2020-01-01"}}
		addBinding(&s, id, id, 100+id, "Episode", 1)
	}
	p := buildFilms(t, s)
	want := map[int]string{7: "Movies/Your Name. (2016)", 10: "Series/Same_Title (2020) [Shoko Group=5]", 11: "Series/Same_Title (2020) [Shoko Group=5]", 12: "Series/Same_Title (2020) [Shoko Series=12]", 13: "Movies/Same_Title (2020) [Shoko Movie=13]", 14: "Movies/Same_Title (2020) [Shoko Movie=14]", 15: "Series/Unique (2020)"}
	if len(p.Entries) != len(want) || len(p.Diagnostics) > 0 {
		t.Fatal(p)
	}
	for _, e := range p.Entries {
		if e.ItemDir != want[e.ShokoSeriesID] || !strings.HasPrefix(e.LogicalPath, e.ItemDir+"/") {
			t.Fatal(e)
		}
		if e.ShokoSeriesID == 10 && (e.Kind != KindEpisode || e.SeasonDir != e.ItemDir+"/Season 01") {
			t.Fatal(e)
		}
	}
}

func TestAmbiguousTypeAndMixedFileWarnings(t *testing.T) {
	s := filmSnapshot()
	s.Series[8] = member(8, "TV")
	s.Series[10] = member(10, "Unknown")
	s.Series[11] = shoko.Series{IDs: shoko.IDs{ID: 11}}
	addBinding(&s, 10, 8, 43, "Normal", 1)
	s.Files[0].SeriesIDs = append(s.Files[0].SeriesIDs, s.Files[1].SeriesIDs...)
	s.Files = s.Files[:1]
	addBinding(&s, 11, 10, 44, "Normal", 1)
	addBinding(&s, 12, 11, 45, "Normal", 1)
	p := buildFilms(t, s)
	if len(p.Entries) != 4 || len(p.Diagnostics) != 3 {
		t.Fatal(p)
	}
	for _, d := range p.Diagnostics {
		if d.Severity != "warning" || d.FileID == 0 || d.Message == "" {
			t.Fatal(d)
		}
	}
}

func TestSeasonTitlesOmitMovie(t *testing.T) {
	members := []shoko.Series{member(1, "TV"), member(2, "Movie"), member(3, "TV")}
	members[0].Name, members[1].Name, members[2].Name = "Show", "Film", "Show: Sequel"
	if got := SeasonTitles("Show", 1, members); !slices.Equal(got, []string{"Show", "Sequel"}) {
		t.Fatal(got)
	}
}
