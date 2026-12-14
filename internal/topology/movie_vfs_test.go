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
		if entry.PartNumber != want || entry.ItemDir != "Movies/Finale Part 2 (2016)" || !strings.HasPrefix(filepath.Base(entry.LogicalPath), "Finale (2016)") {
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

func TestMoviePresentationGroups(t *testing.T) {
	s := filmSnapshot()
	film := s.Series[7]
	film.Name = "Madoka Magica the Movie Part 2: Eternal"
	s.Series[7] = film
	addBinding(&s, 2, 7, 43, "Normal", 2)
	addBinding(&s, 3, 7, 42, "Normal", 1)
	addBinding(&s, 4, 7, 43, "Normal", 2)
	for i := range s.Files {
		s.Files[i].SeriesIDs[0].EpisodeIDs[0].ReleaseGroup = intPtr(1 + i/2)
	}
	p := buildFilms(t, s)
	keys := map[int]string{}
	for _, e := range p.Entries {
		name := filepath.Base(e.LogicalPath)
		if !strings.Contains(e.ItemDir, "Part 2") || strings.Contains(name, "Part 2") || strings.Contains(name, "Shoko File") || strings.Contains(name, "Shoko Episode") || !strings.Contains(name, "[Shoko Movie=7] [AniDB Anime=11863]") {
			t.Fatal(e)
		}
		part := fmt.Sprintf(" - pt%d", e.PartNumber)
		if e.PartNumber == 0 || !strings.Contains(name, part) || !slices.Equal(e.EpisodeIDs(), []int{42, 43}) {
			t.Fatal(e)
		}
		keys[e.ShokoFileID] = strings.Replace(name, part, "", 1)
	}
	if len(keys) != 4 || keys[9] != keys[2] || keys[3] != keys[4] || keys[9] == keys[3] {
		t.Fatal(keys)
	}
}

func TestMovieFileCoversMultipleEpisodes(t *testing.T) {
	s := filmSnapshot()
	addBinding(&s, 2, 7, 43, "Normal", 2)
	ref := &s.Files[0].SeriesIDs[0]
	ref.EpisodeIDs = append(ref.EpisodeIDs, s.Files[1].SeriesIDs[0].EpisodeIDs...)
	s.Files = s.Files[:1]
	p := buildFilms(t, s)
	slices.Reverse(ref.EpisodeIDs)
	if len(p.Entries) != 1 || p.Entries[0].PartNumber != 0 || !slices.Equal(p.Entries[0].ShokoEpisodeIDs, []int{42, 43}) || !reflect.DeepEqual(p, buildFilms(t, s)) {
		t.Fatal(p)
	}
}

func TestMovieCompleteAndPartEpisodes(t *testing.T) {
	s := filmSnapshot()
	addBinding(&s, 2, 7, 43, "Normal", 2)
	addBinding(&s, 3, 7, 44, "Normal", 3)
	s.Episodes[42].AniDB.Title = "Complete Movie"
	s.Episodes[43].AniDB.Titles = []shoko.Title{{Name: "Part 1 of 2"}}
	s.Episodes[44].AniDB.Title = "Part 2 of 2"
	p := buildFilms(t, s)
	if len(p.Entries) != 3 {
		t.Fatal(p)
	}
	for _, e := range p.Entries {
		if e.PartNumber != e.ShokoEpisodeID-42 || (e.PartNumber > 0 && !slices.Equal(e.EpisodeIDs(), []int{43, 44})) {
			t.Fatal(e)
		}
	}
}

func TestMovieExtrasRequirePrimary(t *testing.T) {
	s := filmSnapshot()
	s.Files[0].IsIgnored = true
	addBinding(&s, 2, 7, 43, "Trailer", 1)
	addBinding(&s, 3, 7, 44, "Special", 1)
	p := buildFilms(t, s)
	if len(p.Entries) != 0 || len(p.ThemePairs) != 0 || len(p.Diagnostics) != 1 || p.Diagnostics[0].Severity != "warning" || !strings.Contains(p.Diagnostics[0].Message, "no primary feature") {
		t.Fatal(p)
	}
}

func TestSeriesClassificationWarnsOnce(t *testing.T) {
	for _, kind := range []string{"Other", "TVShort", "tvSeries", "unknown", ""} {
		s := singleFileSnapshot("Show/ep1.mkv", "Show")
		s.Series[7].AniDB.Type = kind
		addBinding(&s, 2, 7, 43, "Normal", 2)
		p := buildFilms(t, s)
		want := 0
		if kind == "" || kind == "unknown" {
			want = 1
		}
		if len(p.Diagnostics) != want || len(p.Entries) != 2 || p.Entries[0].Kind != KindEpisode {
			t.Fatal(kind, p)
		}
	}
}

func TestMoviePercentageReleases(t *testing.T) {
	s := filmSnapshot()
	film := s.Series[7]
	film.Name = strings.Repeat("長", 100)
	s.Series[7] = film
	for i := 1; i < 6; i++ {
		addBinding(&s, 9+i, 7, 42, "Normal", 1)
	}
	for i := range s.Files {
		part := i % 2
		s.Files[i].SeriesIDs[0].EpisodeIDs[0].Percentage = shoko.CrossReferencePercentage{Group: i/2 + 1, Start: part * 50, End: (part + 1) * 50}
		if part == 1 {
			s.Files[i].Locations[0].RelativePath = fmt.Sprintf("Film/%d.webm", i)
		}
	}
	s.Files[4].SeriesIDs[0].EpisodeIDs[0].Percentage.End = 75
	p := buildFilms(t, s)
	slices.Reverse(s.Files)
	if len(p.Entries) != 6 || !reflect.DeepEqual(p, buildFilms(t, s)) {
		t.Fatal(p)
	}
	keys := map[int]string{}
	for _, e := range p.Entries {
		name := filepath.Base(e.LogicalPath)
		if len(name) > maxNameBytes {
			t.Fatal(name)
		}
		if e.ShokoFileID >= 13 {
			if e.PartNumber != 0 {
				t.Fatal("overlap", e)
			}
			continue
		}
		if e.PartNumber == 0 || !slices.Equal(e.EpisodeIDs(), []int{42}) {
			t.Fatal(e)
		}
		keys[e.ShokoFileID] = strings.Replace(strings.TrimSuffix(name, filepath.Ext(name)), fmt.Sprintf(" - pt%d", e.PartNumber), "", 1)
	}
	if keys[9] != keys[10] || keys[11] != keys[12] || keys[9] == keys[11] {
		t.Fatal(keys)
	}
}

func TestMovieVariationKeepsAllBindingsWhenOneIsNew(t *testing.T) {
	s := filmSnapshot()
	addBinding(&s, 2, 7, 43, "Normal", 2)
	s.Files[1].IsVariation = true
	ref := &s.Files[1].SeriesIDs[0]
	ref.EpisodeIDs = append(ref.EpisodeIDs, s.Files[0].SeriesIDs[0].EpisodeIDs...)
	p := buildFilms(t, s)
	if len(p.Entries) != 2 {
		t.Fatal(p)
	}
	for _, e := range p.Entries {
		if e.PartNumber != 0 || (e.ShokoFileID == 2 && !slices.Equal(e.EpisodeIDs(), []int{42, 43})) {
			t.Fatal(e)
		}
	}
	addBinding(&s, 3, 7, 43, "Normal", 2)
	p = buildFilms(t, s)
	if len(p.Entries) != 2 || p.Entries[0].ShokoFileID == 2 || p.Entries[1].ShokoFileID == 2 {
		t.Fatal(p)
	}
}
