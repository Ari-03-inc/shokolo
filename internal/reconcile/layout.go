package reconcile

import (
	"context"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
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
		if orders && !topology.IsMovie(series) {
			d.order, err = e.client.SeriesPreferredOrdering(ctx, id)
			if err != nil {
				return d, err
			}
		}
		if e.seasonOrdering == "chronological" && !topology.IsMovie(series) {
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
