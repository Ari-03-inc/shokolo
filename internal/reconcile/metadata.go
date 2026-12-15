package reconcile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	"github.com/Ari-03-inc/shokolo/internal/identity"
	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/state"
	"github.com/Ari-03-inc/shokolo/internal/topology"
	"github.com/Ari-03-inc/shokolo/internal/vfs"
)

// Public links are optional. Only Silo fetches these URLs, with its normal
// network policy and without the Shoko API key.
func (v *View) RemoteImageURL(id string) string {
	v.remoteOnce.Do(func() {
		v.remoteURLs = make(map[string]string)
		add := func(images shoko.Images) {
			for _, list := range [][]shoko.Image{images.Posters, images.Backdrops, images.Logos, images.Thumbnails} {
				for _, img := range list {
					if key := img.ImageID(); key != "" && img.RemoteURL != "" && !img.Disabled {
						v.remoteURLs[key] = img.RemoteURL
					}
				}
			}
		}
		for _, show := range v.Snapshot.TMDBShows {
			add(show.Images)
		}
		for _, seasons := range v.Snapshot.TMDBSeasons {
			for _, s := range seasons {
				add(s.Images)
			}
		}
		for _, episodes := range v.Snapshot.TMDBEpisodes {
			for _, ep := range episodes {
				add(ep.Images)
			}
		}
		for _, g := range v.Snapshot.Groups {
			add(g.Images)
		}
		for _, s := range v.Snapshot.Series {
			add(s.Images)
		}
		for _, e := range v.Snapshot.Episodes {
			add(e.Images)
		}
	})
	return v.remoteURLs[id]
}

type fingerprint struct{ Metadata, Paths string }

func digest(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// Group by stable Silo marker. JSON sorts integer map keys, so pagination
// order and concurrent fetch completion cannot produce false drift.
func fingerprints(snapshot shoko.Snapshot, plan topology.Plan, posters map[int]shoko.ShowPoster) (map[string]fingerprint, error) {
	type item struct {
		TMDB     *shoko.TMDBBundle `json:",omitempty"`
		Group    shoko.Group
		Poster   shoko.ShowPoster
		Seasons  map[int]string
		Series   map[int]shoko.Series
		Episodes map[int]map[int]shoko.Episode
		paths    []string
	}
	episodes := make(map[int]map[int]shoko.Episode)
	for id, ep := range snapshot.Episodes {
		parent := ep.IDs.ParentSeries
		if episodes[parent] == nil {
			episodes[parent] = make(map[int]shoko.Episode)
		}
		ep.Created, ep.Updated, ep.Watched, ep.WatchCount = time.Time{}, time.Time{}, "", 0
		episodes[parent][id] = ep
	}
	items := make(map[string]*item)
	for _, entry := range plan.Entries {
		token := entry.ItemToken()
		marker := identity.FormatMarkers(token)
		it := items[marker]
		if it == nil {
			group := snapshot.Groups[token.GroupID]
			group.Created, group.Updated = time.Time{}, time.Time{}
			it = &item{Group: group, Poster: posters[token.GroupID], Series: make(map[int]shoko.Series), Episodes: make(map[int]map[int]shoko.Episode)}
			if !token.IsMovie() {
				layout := plan.Layouts[topology.Scope(token)]
				it.Seasons = layout.SeasonTitles(group, false)
				if id := token.TMDBShowID; id > 0 {
					b := snapshot.TMDBBundle(id)
					it.TMDB = &b
				}
			}
			items[marker] = it
		}
		id := entry.ShokoSeriesID
		s := snapshot.Series[id]
		s.Created, s.Updated = time.Time{}, time.Time{}
		it.Series[id] = s
		it.Episodes[id] = episodes[id]
		it.paths = append(it.paths, entry.LogicalPath)
	}
	result := make(map[string]fingerprint, len(items))
	for marker, it := range items {
		slices.Sort(it.paths)
		paths, err := digest(it.paths)
		if err != nil {
			return nil, err
		}
		metadata, err := digest(it)
		if err != nil {
			return nil, err
		}
		result[marker] = fingerprint{metadata, paths}
	}
	return result, nil
}

func (e *Engine) prepareMetadata(ctx context.Context, snapshot shoko.Snapshot, plan *topology.Plan, opts *vfs.ReconcileOptions) error {
	const posterKey = "season_posters"
	const fingerprintKey = "metadata_fingerprints"
	var posters map[int]shoko.ShowPoster
	if len(snapshot.Groups) > 0 {
		var err error
		posters, err = e.client.ShowPosters(ctx)
		if err != nil {
			plan.Diagnostics = append(plan.Diagnostics, topology.Diagnostic{Severity: "warning", Message: "Season Posters: " + err.Error()})
			if _, err = e.reconciler.Store().Get(posterKey, &posters); err != nil {
				return err
			}
		}
	}
	if e.localArtwork {
		opts.Artwork = vfs.PlanArtwork(e.client, snapshot, *plan, posters)
	}
	next, err := fingerprints(snapshot, *plan, posters)
	if err != nil {
		return err
	}
	// Persist the baseline and its refreshes in the same transaction as the
	// snapshot. A blocked purge or failed commit cannot advance the baseline.
	publish := opts.Commit
	opts.Commit = func(tx *state.Tx) error {
		if err := publish(tx); err != nil {
			return err
		}
		if err := tx.Put(posterKey, posters); err != nil {
			return err
		}
		var prior map[string]fingerprint
		if _, err := tx.Get(fingerprintKey, &prior); err != nil {
			return err
		}
		if e.refreshMetadata {
			now := time.Now()
			for marker, current := range next {
				// TMDB ownership survives a rename or a season move. Silo
				// can retain the same show across both changes.
				if old, ok := prior[marker]; ok && old != current && (old.Paths == current.Paths || identity.Parse(marker).TMDBShowID > 0) {
					if err := tx.ScheduleRefresh(marker, now, time.Minute, 10*time.Minute, time.Time{}); err != nil {
						return err
					}
				}
			}
		}
		return tx.Put(fingerprintKey, next)
	}
	return ctx.Err()
}
