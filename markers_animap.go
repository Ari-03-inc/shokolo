package main

import (
	"cmp"
	"strconv"
	"strings"
	"time"

	"github.com/Ari-03-inc/shokolo/internal/animap"
	"github.com/Ari-03-inc/shokolo/internal/introdb"
	"github.com/Ari-03-inc/shokolo/internal/reconcile"
	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/topology"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

// animapMarkerAlgorithm names the markers looked up where animap places the
// episode, so they can be told from those found through Shoko's TMDB link or
// Silo's numbering.
const animapMarkerAlgorithm = "introdb:v4:shokolo-animap"

// anidbEpisode is one AniDB episode, numbered as AniDB numbers its kind.
type anidbEpisode struct {
	anime  int
	kind   animap.Kind
	number int
}

// animapIndex returns animap's mapping when it is turned on and held.
func (s *runtimeServer) animapIndex() *animap.Index {
	if s == nil || s.animap == nil {
		return nil
	}
	return s.animap.Index()
}

// animapReport describes how animap's mapping is kept, for the task output.
func (s *runtimeServer) animapReport() map[string]any {
	if s == nil || s.animap == nil {
		return map[string]any{"enabled": false}
	}
	return s.animap.Status().Report(time.Now())
}

// findAniDBEpisodes finds the AniDB episodes of the file a request is for, in
// the last committed VFS plan and the Shoko data behind it. The file is the
// one whose size Silo sends, or a movie path when supplied in metadata.
// Each part identifies its whole stack. A TV episode also matches the season and
// number the VFS gives it, which is how Silo numbers a Shokolo VFS episode, and
// a movie on its series being an AniDB movie. Without a size, an episode is
// matched on its number and the TMDB or TVDB episode Shoko links it to, which
// is where Silo got that ID. It returns nothing when any matching episode
// cannot be named, so the caller never decides on part of the answer.
func (s *markerServer) findAniDBEpisodes(req *pluginv1.FetchMarkersRequest, movie bool) []anidbEpisode {
	view, err := s.currentView()
	if err != nil || view == nil {
		return nil
	}
	return aniDBEpisodesIn(view, req, movie)
}

func (s *markerServer) currentView() (*reconcile.View, error) {
	if s.view != nil {
		return s.view()
	}
	engine, err := s.runtime.engineState()
	if err != nil {
		return nil, err
	}
	return engine.View()
}

func aniDBEpisodesIn(view *reconcile.View, req *pluginv1.FetchMarkersRequest, movie bool) []anidbEpisode {
	size := req.GetFileSize()
	season, number := int(req.GetSeasonNumber()), int(req.GetEpisodeNumber())
	tmdbEpisode := positiveID(numericID(req.GetEpisodeExternalIds().GetTmdbId()))
	tvdbEpisode := positiveID(numericID(req.GetEpisodeExternalIds().GetTvdbId()))
	var path string
	if movie {
		metadata := stringMap(req.GetMetadata())
		path = cmp.Or(metadata["_filepath"], metadata["file_path"])
	}
	if path == "" && size <= 0 && (movie || (tmdbEpisode == 0 && tvdbEpisode == 0)) {
		return nil
	}
	var sized map[int]bool
	if path == "" && size > 0 {
		sized = make(map[int]bool)
		for _, file := range view.Snapshot.Files {
			if file.Size == size {
				sized[file.ID] = true
			}
		}
		if len(sized) == 0 {
			return nil
		}
	}
	kind := topology.KindEpisode
	if movie {
		kind = topology.KindMovie
	}
	var found []anidbEpisode
	for _, entry := range view.Plan.Entries {
		if entry.Kind != kind {
			continue
		}
		if !movie && (entry.SeasonNumber != season || entry.EpisodeNumber != number) {
			continue
		}
		if sized != nil && !sized[entry.ShokoFileID] {
			continue
		}
		if path != "" && !matchesVFSPath(path, entry.LogicalPath) {
			continue
		}
		series, seriesKnown := view.Snapshot.Series[entry.ShokoSeriesID]
		for _, id := range entry.EpisodeIDs() {
			episode, episodeKnown := view.Snapshot.Episodes[id]
			if !movie && sized == nil && (!episodeKnown || !linksEpisode(episode, tmdbEpisode, tvdbEpisode)) {
				continue
			}
			if !seriesKnown || !episodeKnown {
				return nil
			}
			ref, ok := anidbEpisodeOf(series, episode)
			if !ok {
				return nil
			}
			if !containsEpisode(found, ref) {
				found = append(found, ref)
			}
		}
	}
	return found
}

func containsEpisode(values []anidbEpisode, value anidbEpisode) bool {
	for _, existing := range values {
		if existing == value {
			return true
		}
	}
	return false
}

// linksEpisode reports whether Shoko links the episode to the TMDB or TVDB
// episode.
func linksEpisode(episode shoko.Episode, tmdbEpisode, tvdbEpisode int) bool {
	for _, id := range episode.IDs.TMDB.Episode {
		if tmdbEpisode > 0 && id == tmdbEpisode {
			return true
		}
	}
	for _, id := range episode.IDs.TvDB {
		if tvdbEpisode > 0 && id == tvdbEpisode {
			return true
		}
	}
	return false
}

// anidbEpisodeOf names a Shoko episode as AniDB does: the series' AniDB
// anime, which the VFS link names also carry, and the episode's kind and
// number in it.
func anidbEpisodeOf(series shoko.Series, episode shoko.Episode) (anidbEpisode, bool) {
	if episode.AniDB == nil || episode.AniDB.EpisodeNumber < 1 {
		return anidbEpisode{}, false
	}
	anime := series.AnimeID()
	if anime < 1 {
		anime = episode.AniDB.AnimeID
	}
	kind, ok := animapKind(episode.AniDB.Type)
	if anime < 1 || !ok {
		return anidbEpisode{}, false
	}
	return anidbEpisode{anime: anime, kind: kind, number: episode.AniDB.EpisodeNumber}, true
}

// animapKind reads Shoko's name for an AniDB episode type.
func animapKind(value string) (animap.Kind, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "episode", "normal", "regular":
		return animap.Regular, true
	case "special":
		return animap.Special, true
	case "credits", "themesong", "opening", "ending":
		return animap.Credit, true
	case "trailer":
		return animap.Promotion, true
	case "parody":
		return animap.Parody, true
	case "other":
		return animap.Other, true
	}
	return 0, false
}

type animapAnswer int

const (
	// animapUnknown leaves the episode to the other ways of placing it.
	animapUnknown animapAnswer = iota
	// animapNowhere means animap states the episode is on no TheTVDB episode
	// and no single TMDB movie, so it gets no markers.
	animapNowhere
	// animapLands means the episode is looked up at target.
	animapLands
)

// animapPlacement is what animap says about where to look an episode up.
type animapPlacement struct {
	answer animapAnswer
	target introdb.Target
	// fallback is a TheTVDB placement resting only on Anime-Lists' default,
	// for when nothing else places the episode.
	fallback    introdb.Target
	hasFallback bool
}

// animapPlace reads where the AniDB episodes of a file land. Every one must
// give the same answer, or the file is left to the other ways of placing it.
func animapPlace(index *animap.Index, episodes []anidbEpisode) animapPlacement {
	if index == nil || len(episodes) == 0 {
		return animapPlacement{}
	}
	first := placeEpisode(index, episodes[0])
	for _, episode := range episodes[1:] {
		if placeEpisode(index, episode) != first {
			return animapPlacement{}
		}
	}
	return first
}

// placeEpisode reads one AniDB episode. A TheTVDB placement is used only when
// the episode lands on exactly one TheTVDB episode that no other AniDB episode
// shares, since TheIntroDB's markers for a double episode, or for a TheTVDB
// episode made of several AniDB episodes, would not fit the file. A TMDB
// movie is used likewise only when no other AniDB episode is part of it.
func placeEpisode(index *animap.Index, ref anidbEpisode) animapPlacement {
	episode, ok := index.Episode(ref.anime, ref.kind, ref.number)
	if !ok {
		return animapPlacement{}
	}
	var out animapPlacement
	if episode.TVDB == animap.Lands && len(episode.Placements) == 1 && !episode.Placements[0].Shared {
		placement := episode.Placements[0]
		target, valid := tvdbOrTMDBEpisode("tvdb_id", strconv.Itoa(placement.Series), placement.Season, placement.Episode)
		if valid && !placement.Default {
			return animapPlacement{answer: animapLands, target: target}
		}
		out.fallback, out.hasFallback = target, valid
	}
	if len(episode.Movies) > 0 && !episode.MovieShared {
		out.answer = animapLands
		out.target = introdb.Target{Param: "tmdb_id", ID: strconv.Itoa(episode.Movies[0])}
		out.fallback, out.hasFallback = introdb.Target{}, false
		return out
	}
	if episode.TVDB == animap.Nowhere {
		return animapPlacement{answer: animapNowhere}
	}
	return out
}

// animapMovie returns the TMDB movie animap names for the AniDB episodes of a
// movie's file, when they all name the same one and are all of it.
func animapMovie(index *animap.Index, episodes []anidbEpisode) (int, bool) {
	if index == nil || len(episodes) == 0 {
		return 0, false
	}
	movie := 0
	for _, ref := range episodes {
		episode, ok := index.Episode(ref.anime, ref.kind, ref.number)
		if !ok || len(episode.Movies) == 0 || episode.MovieShared {
			return 0, false
		}
		if movie != 0 && episode.Movies[0] != movie {
			return 0, false
		}
		movie = episode.Movies[0]
	}
	return movie, true
}
