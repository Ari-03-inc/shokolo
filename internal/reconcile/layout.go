package reconcile

import (
	"context"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/state"
	"github.com/Ari-03-inc/shokolo/internal/topology"
)

// Also fetch metadata for group members without local files. Their ordering
// can occupy several seasons before the next member with files.
func (e *Engine) refreshLayouts(ctx context.Context, c *crawlState, ids []int) error {
	if len(ids) == 0 {
		return nil
	}
	orders, err := e.client.SupportsOrderings(ctx)
	if err != nil {
		return err
	}
	tags := e.includeTags != "" || e.excludeTags != ""
	type details struct {
		relations []shoko.SeriesRelation
		order     shoko.SeriesOrdering
		tags      []shoko.Tag
	}
	results, err := fetchAll(ctx, e.concurrency, ids, func(ctx context.Context, id int) (details, error) {
		var d details
		series, exists := c.Series[id]
		if !exists {
			return d, nil
		}
		var err error
		native := e.structureMode == "tmdb" && series.SingleTMDBShow() > 0
		if orders && !native && !topology.IsMovie(series) {
			d.order, err = e.client.SeriesPreferredOrdering(ctx, id)
			if err != nil {
				return d, err
			}
		}
		if e.seasonOrdering == "chronological" && !native && !topology.IsMovie(series) {
			d.relations, err = e.client.SeriesRelations(ctx, id)
			if err != nil {
				return d, err
			}
		}
		if tags {
			d.tags, err = e.client.SeriesTags(ctx, id)
		}
		return d, err
	})
	if err != nil {
		return err
	}
	for id, item := range results {
		if series, ok := c.Series[id]; ok {
			series.Relations = item.value.relations
			c.Series[id] = series
		}
		delete(c.SeriesOrderings, id)
		delete(c.SeriesTags, id)
		if len(item.value.order.Groups) > 0 {
			c.SeriesOrderings[id] = item.value.order
		}
		if tags {
			if _, exists := c.Series[id]; exists {
				c.SeriesTags[id] = item.value.tags
			}
		}
	}
	return ctx.Err()
}

func linkedShows(c *crawlState, ids []int) []int {
	set := make(map[int]struct{})
	for _, id := range ids {
		s := c.Series[id]
		if show := s.SingleTMDBShow(); show > 0 && !topology.IsMovie(s) {
			set[show] = struct{}{}
		}
	}
	return sortedSet(set)
}

func (e *Engine) refreshTMDB(ctx context.Context, c *crawlState, ids []int) error {
	bundles, err := fetchAll(ctx, e.concurrency, ids, func(ctx context.Context, id int) (shoko.TMDBBundle, error) {
		return e.client.TMDBBundle(ctx, id, e.tmdbOrdering)
	})
	for id, item := range bundles {
		b := item.value
		// A missing optional show route doesn't unlink the series. Only full
		// crawls need to read the previous show from the committed snapshot.
		if b.Show.ID == 0 {
			previous, ok := c.TMDBShows[id]
			if !ok && c.revision == "" {
				if _, err := e.reconciler.Store().SnapshotRecord(state.Record{Kind: "tmdb_show", ID: id}, &previous); err != nil {
					return err
				}
			}
			if previous.ID == id {
				b.Show = previous
			}
		}
		c.TMDBShows[id] = b.Show
		c.TMDBSeasons[id] = b.Seasons
		c.TMDBEpisodes[id] = b.Episodes
		c.TMDBEpisodeXRefs[id] = b.XRefs
	}
	if err != nil {
		return err
	}
	return ctx.Err()
}
