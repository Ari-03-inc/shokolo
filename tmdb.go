package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/Ari-03-inc/shokolo/internal/config"
	"github.com/Ari-03-inc/shokolo/internal/identity"
	"github.com/Ari-03-inc/shokolo/internal/reconcile"
	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/topology"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"
)

type tmdbView struct {
	id       int
	layout   topology.GroupLayout
	episodes map[int]shoko.Episode
}

// A legacy group can split across shows. Only redirect an unambiguous
// owner, or use the more precise series/show marker from the file.
func linkedShow(members []shoko.Series) int {
	id := 0
	for _, s := range members {
		if topology.IsMovie(s) {
			continue
		}
		next := s.SingleTMDBShow()
		if next == 0 || (id != 0 && next != id) {
			return 0
		}
		id = next
	}
	return id
}

func (s *runtimeServer) resolveTMDB(ctx context.Context, client *shoko.Client, cfg config.Connection, token identity.Token) (*tmdbView, error) {
	if token.IsMovie() || (token.TMDBShowID == 0 && (cfg.StructureMode != "tmdb" || (token.SeriesID == 0 && token.GroupID == 0))) {
		return nil, nil
	}
	var view *reconcile.View
	if engine, err := s.engineState(); err == nil {
		view, err = engine.View()
		if err != nil && !errors.Is(err, reconcile.ErrNoSnapshot) {
			return nil, err
		}
	}
	id := token.TMDBShowID
	var members []shoko.Series
	if view != nil && id == 0 {
		if token.SeriesID > 0 {
			if m, ok := view.Snapshot.Series[token.SeriesID]; ok {
				members = []shoko.Series{m}
				id = linkedShow(members)
			}
		}
		if id == 0 {
			if _, active := view.Plan.Layouts[topology.Scope(token)]; active {
				return nil, nil
			}
			if token.SeriesID == 0 {
				for _, sid := range view.Snapshot.GroupSeries[token.GroupID] {
					members = append(members, view.Snapshot.Series[sid])
				}
				// A removed group may still be named by its member series.
				if len(members) == 0 {
					for _, m := range view.Snapshot.Series {
						if m.IDs.ParentGroup == token.GroupID {
							members = append(members, m)
						}
					}
				}
				id = linkedShow(members)
			}
		}
	}
	if id == 0 && len(members) == 0 {
		var err error
		if token.SeriesID > 0 {
			var series shoko.Series
			series, err = client.Series(ctx, token.SeriesID)
			members = []shoko.Series{series}
		} else {
			members, err = client.GroupSeries(ctx, token.GroupID)
		}
		if err != nil {
			return nil, err
		}
		id = linkedShow(members)
	}
	if id == 0 {
		return nil, nil
	}
	if view != nil {
		layout := view.Plan.Layouts[identity.FormatProviderID("tmdb", id)]
		if layout.TMDB == nil {
			return nil, nil
		}
		return &tmdbView{id, layout, view.Snapshot.Episodes}, nil
	}

	// A library can ask for metadata during its first crawl.
	// A legacy series or group may be only part of the linked show.
	linked, err := client.TMDBShowSeries(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(linked) > 0 {
		members = linked
	}
	members = slices.DeleteFunc(topology.SeasonSeries(members), func(m shoko.Series) bool { return m.SingleTMDBShow() != id })
	if len(members) == 0 {
		return nil, nil
	}
	b, err := client.TMDBBundle(ctx, id, cfg.TMDBOrdering)
	if err != nil {
		return nil, err
	}
	eps, err := groupEpisodes(ctx, client.Episodes, members)
	if err != nil {
		return nil, err
	}
	layout, err := (topology.Policy{TitleLanguage: cfg.TitleLanguage}).CompileTMDB(id, members, eps, b)
	if err != nil {
		return nil, err
	}
	byID := make(map[int]shoko.Episode)
	for _, list := range eps {
		for _, ep := range list {
			byID[ep.IDs.ID] = ep
		}
	}
	return &tmdbView{id, layout, byID}, nil
}

func (s *metadataServer) tmdbMetadata(ctx context.Context, client *shoko.Client, cfg config.Connection, v *tmdbView, language string, details bool) (*pluginv1.MetadataItem, error) {
	l := v.layout
	main := l.MainSeries()
	show := l.TMDB.Show
	item := seriesMetadata(main, "series")
	item.ProviderId = identity.FormatProviderID("tmdb", v.id)
	ids := map[string]string{"tmdb": strconv.Itoa(v.id), "shoko_tmdb": strconv.Itoa(v.id)}
	if show.TvdbID != nil && *show.TvdbID > 0 {
		ids["tvdb"] = strconv.Itoa(*show.TvdbID)
	}
	item.ProviderIds = idsStruct(ids)
	if details {
		if err := addShowDetails(ctx, client, item, l.OrderedMembers, main.IDs.ID, s.clock(), cfg); err != nil {
			return nil, err
		}
		setTitleLanguage(item, language, main)
	}
	item.Title, item.SortTitle, item.Year = l.TMDB.Title, l.TMDB.Title, int32(l.TMDB.Year)
	item.SeasonCount = int32(len(l.Seasons))
	// The library language applies only when the layout fell back to the
	// Shoko series name. A TMDB default title has no known language.
	if title, lang := topology.LocalizedTitle(show.Title, show.Titles, cfg.TitleLanguage); title != "" {
		item.TitleLanguage = lang
	}
	if original, lang := topology.LocalizedTitle("", show.Titles, show.OriginalLanguage); lang != "" {
		item.OriginalTitle = original
	}
	item.OriginalLanguage = cmp.Or(show.OriginalLanguage, item.OriginalLanguage)
	item.FirstAirDate = cmp.Or(startDate(show.FirstAiredAt), item.FirstAirDate)
	item.LastAirDate = cmp.Or(endDate(show.LastAiredAt), item.LastAirDate)
	text, lang := localizedOverview(show.Overview, show.Overviews, cfg.OverviewLanguage)
	item.Overview, item.OverviewLanguage = withSeriesOverview(text, lang, main, cfg.OverviewLanguage)
	applyArtwork(item, v.images(nil))
	if show.IsRestricted || item.ContentRating == "18+" {
		item.ContentRating = "18+"
	} else {
		item.ContentRating = strictestUSRating(item.ContentRating, show.ContentRatings)
	}
	item.Genres = mergeNames(item.Genres, show.Genres...)
	for _, studio := range show.Studios {
		item.Studios = mergeNames(item.Studios, studio.Name)
	}
	addTMDBRating(item, show.UserRating)
	return item, nil
}

func mergeNames(names []string, values ...string) []string {
	for _, name := range values {
		name = strings.TrimSpace(name)
		if name != "" && !slices.ContainsFunc(names, func(existing string) bool { return strings.EqualFold(name, existing) }) {
			names = append(names, name)
		}
	}
	return names
}

func (v *tmdbView) images(number *int) shoko.Images {
	var images shoko.Images
	fallback := func(src shoko.Images) {
		if selectedPosterPath(images) == "" {
			images.Posters = src.Posters
		}
		if selectedBackdropPath(images) == "" {
			images.Backdrops = src.Backdrops
		}
		if selectImage(images.Logos) == nil {
			images.Logos = src.Logos
		}
	}
	if number == nil {
		images = v.layout.TMDB.Show.Images
		fallback(v.layout.MainSeries().Images)
	} else if season := v.layout.TMDB.Seasons[*number]; season != nil {
		images = season.Images
		for _, m := range v.layout.OrderedMembers {
			if slices.Contains(season.SeriesIDs, m.IDs.ID) {
				fallback(m.Images)
			}
		}
		if *number == 0 {
			fallback(v.layout.MainSeries().Images)
		}
	}
	return images
}

// A member translation beats an untranslated overview. Otherwise keep the
// TMDB text or the first member description available for this season.
func withSeriesOverview(text, lang string, series shoko.Series, preferred string) (string, string) {
	if text == "" {
		return localizedOverview(series.Description, series.Overviews, preferred)
	}
	if lang == "" && preferred != "" {
		if translated, code := localizedOverview("", series.Overviews, preferred); translated != "" {
			return translated, code
		}
	}
	return text, lang
}

func (v *tmdbView) seasons(cfg config.Connection) *pluginv1.GetSeasonsResponse {
	out := &pluginv1.GetSeasonsResponse{}
	for _, n := range slices.Sorted(maps.Keys(v.layout.TMDB.Seasons)) {
		out.Seasons = append(out.Seasons, v.seasonRecord(n, cfg))
	}
	return out
}

// Both forms of season identity come from GetSeasons. A bare show ID
// cannot distinguish Specials from a request with no season number.
func tmdbSeasonNumber(season *int, ids map[string]string) *int {
	if season != nil {
		return season
	}
	n, err := strconv.Atoi(ids["shoko_season"])
	if err != nil || n < 0 {
		return nil
	}
	return &n
}

func (v *tmdbView) seasonMetadata(cfg config.Connection, providerID string, ids map[string]string) *pluginv1.MetadataItem {
	_, season, _ := identity.ParseProviderID(providerID)
	season = tmdbSeasonNumber(season, ids)
	if season == nil || v.layout.TMDB.Seasons[*season] == nil {
		return nil
	}
	r := v.seasonRecord(*season, cfg)
	return &pluginv1.MetadataItem{
		ItemType: "season", ProviderId: r.ProviderId, ProviderIds: r.ProviderIds,
		Title: r.Title, SortTitle: r.Title, TitleLanguage: r.TitleLanguage,
		Overview: r.Overview, OverviewLanguage: r.OverviewLanguage,
		FirstAirDate: r.AirDate, Year: int32(shoko.DateYear(r.AirDate)),
		PosterPath: r.PosterPath, BackdropPath: r.BackdropPath,
	}
}

func (v *tmdbView) seasonRecord(n int, cfg config.Connection) *pluginv1.SeasonRecord {
	season := v.layout.TMDB.Seasons[n]
	title, titleLanguage := topology.LocalizedTitle(season.Title, season.Titles, cfg.TitleLanguage)
	if title == "" {
		title = fmt.Sprintf("Season %02d", n)
		if n == 0 {
			title = "Specials"
		}
	}
	overview, overviewLanguage := localizedOverview(season.Overview, season.Overviews, cfg.OverviewLanguage)
	air := startDate(season.AirDate)
	for _, m := range v.layout.OrderedMembers {
		if !slices.Contains(season.SeriesIDs, m.IDs.ID) {
			continue
		}
		air = cmp.Or(air, seriesAirDate(m))
		overview, overviewLanguage = withSeriesOverview(overview, overviewLanguage, m, cfg.OverviewLanguage)
	}
	images := v.images(&n)
	return &pluginv1.SeasonRecord{
		SeasonNumber: int32(n), Title: title, TitleLanguage: titleLanguage,
		Overview: overview, OverviewLanguage: overviewLanguage, AirDate: air,
		PosterPath: selectedPosterPath(images), BackdropPath: selectedBackdropPath(images),
		ProviderId:  identity.FormatProviderID("tmdb", v.id, n),
		ProviderIds: idsStruct(map[string]string{"shoko_tmdb": strconv.Itoa(v.id), "shoko_season": strconv.Itoa(n)}),
	}
}

func (v *tmdbView) episode(pos topology.Position, cfg config.Connection) *pluginv1.EpisodeRecord {
	binding := v.layout.TMDB.Episodes[pos]
	ep := v.episodes[binding.Key.EpisodeID]
	r := episodeRecord(pos.Season, pos.Number, ep, cfg)
	target := binding.Episode
	if cfg.EmitExternalEpisodeIDs {
		ids := episodeIDs(ep)
		delete(ids, "tmdb")
		delete(ids, "tvdb")
		if target != nil && target.SeasonNumber == pos.Season && target.EpisodeNumber == pos.Number {
			ids["tmdb"] = strconv.Itoa(target.ID)
			if target.TvdbEpisodeID != nil && *target.TvdbEpisodeID > 0 {
				ids["tvdb"] = strconv.Itoa(*target.TvdbEpisodeID)
			}
		}
		r.ProviderIds = idsStruct(ids)
	}
	if target == nil {
		return r
	}
	title, lang := topology.LocalizedTitle(target.Title, target.Titles, cfg.TitleLanguage)
	// bestTitle reports AniDB's private codes (such as x-jat) as base languages.
	matched := r.TitleLanguage != "" && languageMatches(r.TitleLanguage, aliasLanguage(cfg.TitleLanguage))
	custom := ep.HasCustomName && cfg.TitleLanguage == "" && usableTitle(ep.Name)
	preferTMDB := !custom && usableTitle(title) && (lang != "" || !matched)
	if preferTMDB || (title != "" && !usableTitle(r.Title)) {
		r.Title, r.TitleLanguage = title, lang
	}
	if text, lang := localizedOverview(target.Overview, target.Overviews, cfg.OverviewLanguage); text != "" && (lang != "" || r.OverviewLanguage == "") {
		r.Overview, r.OverviewLanguage = text, lang
	}
	r.AirDate = cmp.Or(startDate(target.AiredAt), r.AirDate)
	r.Runtime = cmp.Or(target.Runtime, r.Runtime)
	r.StillPath = cmp.Or(episodeStill(target.Images), selectedBackdropPath(target.Images), r.StillPath)
	if rating := target.UserRating; rating != nil && rating.Value > 0 && rating.MaxValue > 0 {
		r.Ratings, _ = structpb.NewStruct(map[string]any{"tmdb": math.Min(rating.Value/rating.MaxValue, 1) * 10})
	}
	return r
}

// A single Shoko episode may have multiple links. Select the coordinate
// from the rendered filename only among that episode's published positions.
func (s *metadataServer) publishedEpisode(ctx context.Context, client *shoko.Client, token identity.Token, path string, cfg config.Connection) *pluginv1.MetadataItem {
	if cfg.StructureMode != "tmdb" || token.EpisodeID == 0 {
		return nil
	}
	engine, err := s.runtime.engineState()
	if err != nil {
		return nil
	}
	view, err := engine.View()
	if err != nil {
		return nil
	}
	ep := view.Snapshot.Episodes[token.EpisodeID]
	sid := cmp.Or(token.SeriesID, ep.IDs.ParentSeries)
	id := cmp.Or(token.TMDBShowID, view.Snapshot.Series[sid].SingleTMDBShow())
	layout := view.Plan.Layouts[identity.FormatProviderID("tmdb", id)]
	key := topology.EpisodeKey{SeriesID: sid, EpisodeID: token.EpisodeID}
	pos, ok := layout.Positions[key]
	if !ok || layout.TMDB == nil {
		return nil
	}
	for _, extra := range layout.TMDB.Additional[key] {
		if strings.Contains(path, fmt.Sprintf(" - S%02dE%02d [Shoko TMDB=", extra.Season, extra.Number)) {
			pos = extra
			break
		}
	}
	v := tmdbView{id, layout, view.Snapshot.Episodes}
	record := func(p topology.Position, cfg config.Connection) *pluginv1.EpisodeRecord {
		r := v.episode(p, cfg)
		if binding := layout.TMDB.Episodes[p]; binding.Episode == nil {
			fillEpisodeTranslations(ctx, client, v.episodes[binding.Key.EpisodeID], r, cfg)
		}
		return r
	}
	r := record(pos, cfg)
	if token.FileID > 0 {
		r.Title = combinedTitle(view.Plan.EpisodeSpans[token.FileID], ep.IDs.ID, r.Title, func(otherID int) string {
			if other, ok := layout.Positions[topology.EpisodeKey{SeriesID: sid, EpisodeID: otherID}]; ok {
				return record(other, config.Connection{TitleLanguage: cfg.TitleLanguage}).Title
			}
			sibling := v.episodes[otherID]
			title, _ := resolveTitle(sibling, sibling.TMDBEpisodes(), cfg.TitleLanguage)
			return title
		})
	}
	return episodeItem(r, ep.Name)
}
