// Package identity owns Shokolo's filename markers and typed Silo provider IDs.
package identity

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type Token struct {
	TMDBShowID, GroupID, MovieID, SeriesID, AniDBAnimeID, EpisodeID, FileID int
}

func (t Token) IsMovie() bool { return t.MovieID > 0 }

func (t Token) Valid() bool {
	return t.TMDBShowID > 0 || t.GroupID > 0 || t.IsMovie() || t.SeriesID > 0 || t.EpisodeID > 0 || t.FileID > 0
}

var markerPattern = regexp.MustCompile(`\[(?:Shoko\s+(TMDB|Group|Movie|Series|Episode|File)|AniDB\s+Anime)\s*=\s*([0-9]+)\]`)

// A marked filename owns its identity. Only unmarked names inherit parent markers.
func Parse(path string) Token {
	base := filepath.Base(path)
	matches := markerPattern.FindAllStringSubmatch(base, -1)
	if base != path {
		hasShoko := false
		for _, m := range matches {
			if m[1] != "" {
				hasShoko = true
				break
			}
		}
		if !hasShoko {
			matches = markerPattern.FindAllStringSubmatch(path, -1)
		}
	}
	var t Token
	for _, m := range matches {
		id, err := strconv.Atoi(m[2])
		if err != nil || id < 1 {
			continue
		}
		switch m[1] {
		case "TMDB":
			t.TMDBShowID = id
		case "Group":
			t.GroupID = id
		case "Movie":
			t.MovieID = id
		case "Series":
			t.SeriesID = id
		case "Episode":
			t.EpisodeID = id
		case "File":
			t.FileID = id
		case "":
			t.AniDBAnimeID = id
		}
	}
	return t
}

// FormatMarkers preserves the v0.9.0 TV order, including the AniDB marker
// used by companion plugins to identify a season.
func FormatMarkers(t Token) string {
	var parts []string
	add := func(name string, id int) {
		if id > 0 {
			parts = append(parts, "["+name+"="+strconv.Itoa(id)+"]")
		}
	}
	add("Shoko TMDB", t.TMDBShowID)
	add("Shoko Group", t.GroupID)
	add("Shoko Movie", t.MovieID)
	add("Shoko Series", t.SeriesID)
	add("AniDB Anime", t.AniDBAnimeID)
	add("Shoko Episode", t.EpisodeID)
	add("Shoko File", t.FileID)
	return strings.Join(parts, " ")
}

func (t Token) ProviderIDs() map[string]string {
	ids := make(map[string]string)
	for name, id := range map[string]int{
		"shoko_tmdb":    t.TMDBShowID,
		"shoko_group":   t.GroupID,
		"shoko_movie":   t.MovieID,
		"shoko_series":  t.SeriesID,
		"anidb":         t.AniDBAnimeID,
		"shoko_episode": t.EpisodeID,
		"shoko_file":    t.FileID,
	} {
		if id > 0 {
			ids[name] = strconv.Itoa(id)
		}
	}
	return ids
}

// FormatProviderID accepts an optional season number, including zero.
func FormatProviderID(kind string, id int, season ...int) string {
	if id <= 0 || len(season) > 1 {
		return ""
	}
	switch kind {
	case "movie", "episode":
		if len(season) != 0 {
			return ""
		}
	case "group", "series", "tmdb":
	default:
		return ""
	}
	value := kind + ":" + strconv.Itoa(id)
	if len(season) == 1 {
		if season[0] < 0 {
			return ""
		}
		value += ":season:" + strconv.Itoa(season[0])
	}
	return value
}

// ParseProviderID returns the owner token and an optional season. A nil
// season distinguishes a show from its specials (season zero).
func ParseProviderID(value string) (Token, *int, bool) {
	value = strings.TrimSpace(value)
	parts := strings.Split(value, ":")
	if len(parts) != 2 && len(parts) != 4 {
		return Token{}, nil, false
	}
	id, err := strconv.Atoi(parts[1])
	if err != nil {
		return Token{}, nil, false
	}
	var season []int
	if len(parts) == 4 {
		n, err := strconv.Atoi(parts[3])
		if err != nil {
			return Token{}, nil, false
		}
		season = []int{n}
	}
	if FormatProviderID(parts[0], id, season...) != value {
		return Token{}, nil, false
	}
	var t Token
	switch parts[0] {
	case "movie":
		t.MovieID = id
	case "tmdb":
		t.TMDBShowID = id
	case "group":
		t.GroupID = id
	case "series":
		t.SeriesID = id
	case "episode":
		t.EpisodeID = id
	}
	if len(season) > 0 {
		return t, &season[0], true
	}
	return t, nil, true
}
