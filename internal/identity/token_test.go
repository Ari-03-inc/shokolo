package identity

import "testing"

func TestParse(t *testing.T) {
	token := Parse("Show/S01E02 [Shoko Group=12] [Shoko Series=7] [Shoko Episode=42] [Shoko File=99].mkv")
	if token.GroupID != 12 || token.SeriesID != 7 || token.EpisodeID != 42 || token.FileID != 99 {
		t.Fatalf("Parse() = %#v", token)
	}
	if !token.Valid() {
		t.Fatal("token should be valid")
	}
	ids := token.ProviderIDs()
	if ids["shoko_group"] != "12" || ids["shoko_series"] != "7" || ids["shoko_episode"] != "42" || ids["shoko_file"] != "99" {
		t.Fatalf("ProviderIDs() = %#v", ids)
	}
}

func TestParseIgnoresInvalidIDs(t *testing.T) {
	token := Parse("[Shoko Series=0] [Shoko Episode=nope]")
	if token.Valid() {
		t.Fatalf("invalid token considered valid: %#v", token)
	}
}

func TestFilenameIdentity(t *testing.T) {
	legacy := "[Shoko Group=1] [Shoko Series=2] [AniDB Anime=3] [Shoko Episode=4] [Shoko File=5]"
	want := Token{GroupID: 1, SeriesID: 2, AniDBAnimeID: 3, EpisodeID: 4, FileID: 5}
	if got := Parse(legacy + "/episode.mkv"); got != want || FormatMarkers(got) != legacy {
		t.Fatal(got)
	}
	movie := "[Shoko Movie=7] [AniDB Anime=9] [Shoko Episode=11]"
	if got := Parse(legacy + "/Title " + movie + ".mkv"); !got.IsMovie() || !got.Valid() || FormatMarkers(got) != movie {
		t.Fatal(got)
	}
	if Parse(legacy + "/[Shoko File=0]").Valid() {
		t.Fatal("invalid file inherited parent IDs")
	}
}

func TestProviderIDs(t *testing.T) {
	for _, tt := range []struct {
		kind   string
		season []int
		token  Token
	}{
		{"tmdb", []int{1}, Token{TMDBShowID: 42}},
		{"movie", nil, Token{MovieID: 42}},
		{"series", nil, Token{SeriesID: 42}},
		{"group", nil, Token{GroupID: 42}},
		{"episode", nil, Token{EpisodeID: 42}},
		{"group", []int{0}, Token{GroupID: 42}},
		{"series", []int{2}, Token{SeriesID: 42}},
	} {
		id := FormatProviderID(tt.kind, 42, tt.season...)
		token, season, ok := ParseProviderID(id)
		if !ok || token != tt.token || (season == nil) != (tt.season == nil) || season != nil && *season != tt.season[0] {
			t.Fatal(id, token, season)
		}
	}
	for _, id := range []string{"group:0", "episode:1:season:0", "movie:2:season:1", "series:1:season:-1", "group:3:x:2", "group:3:season:0:x", "file:1", "series:+5", "episode:9223372036854775808"} {
		if _, _, ok := ParseProviderID(id); ok {
			t.Error(id)
		}
	}
}
