package topology

import (
	"strings"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
)

const (
	SeriesRoot          = "Series"
	MoviesRoot          = "Movies"
	KindEpisode    Kind = "episode"
	KindMovie      Kind = "movie"
	KindMovieExtra Kind = "movie_extra"
)

// Unknown series types stay in Series so missing metadata never promotes a
// one-episode OVA or special to a movie.
func classify(series shoko.Series) (kind Kind, known bool) {
	if series.AniDB != nil {
		switch strings.ToLower(strings.TrimSpace(series.AniDB.Type)) {
		case "movie":
			return KindMovie, true
		case "tv", "ova", "web", "tvspecial", "musicvideo", "other", "tvshort", "tvseries":
			return KindEpisode, true
		}
	}
	return KindEpisode, false
}

func IsMovie(series shoko.Series) bool {
	kind, _ := classify(series)
	return kind == KindMovie
}

// SeasonSeries keeps Shoko's order while removing films from the TV layout.
func SeasonSeries(members []shoko.Series) []shoko.Series {
	seasons := make([]shoko.Series, 0, len(members))
	seen := make(map[int]bool)
	for _, series := range members {
		if !IsMovie(series) && (!seen[series.IDs.ID] || series.IDs.ID == 0) {
			seen[series.IDs.ID] = true
			seasons = append(seasons, series)
		}
	}
	return seasons
}

func movieExtra(episode shoko.Episode) string {
	if episode.AniDB != nil {
		switch strings.ToLower(episode.AniDB.Type) {
		case "trailer":
			return "trailer"
		case "special":
			return "featurette"
		}
	}
	return "extra"
}
