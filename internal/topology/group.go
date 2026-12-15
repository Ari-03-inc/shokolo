package topology

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/Ari-03-inc/shokolo/internal/identity"
	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/state"
)

// A layout is the published numbering for one show. A series may own
// several seasons, and gaps may belong to retired seasons.
type GroupLayout struct {
	TMDB           *TMDBLayout
	MergedSeries   map[int]bool
	OrderedMembers []shoko.Series
	Seasons        []Season
	Positions      map[EpisodeKey]Position
}

type Season struct {
	SeriesID, Number int
	Name             string
}

// A file can bind an episode to a different series than its reported parent.
type EpisodeKey struct{ SeriesID, EpisodeID int }

type Position struct{ Season, Number int }

// NewGroupLayout seeds an unpublished show in Shoko order.
func NewGroupLayout(members []shoko.Series) GroupLayout {
	l, _, _ := reserve(nil).compile("new", members, nil, nil, nil, Policy{})
	return l
}

func (l GroupLayout) SeasonNumber(seriesID int) int {
	if l.MergedSeries[seriesID] {
		return 1
	}
	for _, season := range l.Seasons {
		if season.SeriesID == seriesID || (l.TMDB != nil && slices.Contains(l.TMDB.Seasons[season.Number].SeriesIDs, seriesID)) {
			return season.Number
		}
	}
	return 0
}

func groupKey(group shoko.OrderingGroup) string {
	return cmp.Or(group.ID, "season:"+strconv.Itoa(group.SeasonNumber))
}

func (r reservations) compile(scope string, members []shoko.Series, episodes map[int][]shoko.Episode, orders map[int]shoko.SeriesOrdering, local map[EpisodeKey]bool, policy Policy) (GroupLayout, []Diagnostic, error) {
	layout := GroupLayout{OrderedMembers: SeasonSeries(members), Positions: make(map[EpisodeKey]Position)}
	orderMembers(layout.OrderedMembers, policy.SeasonOrdering)
	var diagnostics []Diagnostic
	var extras []special
	first := make(map[int]int)
	for _, series := range layout.OrderedMembers {
		id := series.IDs.ID
		groups := slices.Clone(orders[id].Groups)
		slices.SortStableFunc(groups, func(a, b shoko.OrderingGroup) int { return cmp.Compare(a.SeasonNumber, b.SeasonNumber) })
		seasons := r.seasons(scope, id, groups)
		for _, season := range seasons {
			layout.Seasons = append(layout.Seasons, season)
			if first[id] == 0 || season.Number < first[id] {
				first[id] = season.Number
			}
		}
		ordered := make(map[int]Position)
		unresolved := 0
		for _, group := range groups {
			season := 0
			if !group.IsSpecial {
				season = seasons[groupKey(group)].Number
			}
			for _, ep := range group.Episodes {
				if ep.ShokoEpisodeID == nil || *ep.ShokoEpisodeID <= 0 {
					unresolved++
					continue
				}
				eid := *ep.ShokoEpisodeID
				if ep.EpisodeNumber <= 0 {
					continue
				}
				// A canonical special wins regardless of the order of the groups.
				if group.IsSpecial {
					ordered[eid] = Position{Number: ep.EpisodeNumber}
					continue
				}
				if prev, ok := ordered[eid]; ok && prev.Season == 0 {
					continue
				}
				if ep.IsSpecial {
					ordered[eid] = Position{Number: ep.EpisodeNumber}
					continue
				}
				ordered[eid] = Position{season, ep.EpisodeNumber}
			}
		}
		if unresolved > 0 {
			diagnostics = append(diagnostics, Diagnostic{
				Code: "null_episode_id", SeriesID: id, Severity: "warning",
				Message: fmt.Sprintf("series %d: skipped %d preferred ordering entries with null ShokoEpisodeID", id, unresolved),
			})
		}
		var fallback []fallbackEpisode
		for _, ep := range episodes[id] {
			eid := ep.IDs.ID
			key := EpisodeKey{id, eid}
			pos, ok := ordered[eid]
			if !ok {
				if len(groups) > 0 && local[key] {
					diagnostics = append(diagnostics, Diagnostic{
						Code: "missing_preferred_episode", SeriesID: id, EpisodeID: eid, Severity: "warning",
						Message: fmt.Sprintf("series %d episode %d missing from preferred ordering, using AniDB numbering", id, eid),
					})
				}
				pos.Number = naturalNumber(ep)
				if IsRegularEpisode(ep) {
					fallback = append(fallback, fallbackEpisode{eid, pos.Number})
					continue
				}
			}
			if pos.Season > 0 {
				layout.Positions[key] = pos
				continue
			}
			rank := specialRank(ep)
			if ok {
				rank = 0
			}
			extras = append(extras, special{first[id], rank, pos.Number, key})
		}
		layout.placeFallback(id, first[id], ordered, fallback)
	}
	slices.SortFunc(layout.Seasons, func(a, b Season) int { return cmp.Compare(a.Number, b.Number) })
	slices.SortFunc(layout.OrderedMembers, func(a, b shoko.Series) int { return cmp.Compare(first[a.IDs.ID], first[b.IDs.ID]) })
	if policy.MergeSeasons {
		layout.mergeTV()
	}
	err := r.specials(scope, extras, layout.Positions)
	return layout, diagnostics, err
}

type fallbackEpisode struct{ id, number int }

// Omitted regular episodes belong to the series' first season. Reserve the
// preferred coordinates there even when the ordered episode has no file.
func (l GroupLayout) placeFallback(series, season int, ordered map[int]Position, fallback []fallbackEpisode) {
	if len(fallback) == 0 {
		return
	}
	pool := numbers{taken: make(map[int]bool), next: 1}
	for _, pos := range ordered {
		if pos.Season == season {
			pool.taken[pos.Number] = true
		}
	}
	slices.SortFunc(fallback, func(a, b fallbackEpisode) int {
		return cmp.Or(cmp.Compare(a.number, b.number), cmp.Compare(a.id, b.id))
	})
	for _, ep := range fallback {
		key := EpisodeKey{series, ep.id}
		if _, placed := l.Positions[key]; placed {
			continue
		}
		l.Positions[key] = Position{season, pool.take(ep.number)}
	}
}

// CompileLayout serves metadata before a show has a committed snapshot.
func CompileLayout(scope string, members []shoko.Series, episodes map[int][]shoko.Episode, orders map[int]shoko.SeriesOrdering, prior SlotLedger) (GroupLayout, error) {
	return (Policy{PriorSlots: prior}).CompileLayout(scope, members, episodes, orders)
}

func (p Policy) CompileLayout(scope string, members []shoko.Series, episodes map[int][]shoko.Episode, orders map[int]shoko.SeriesOrdering) (GroupLayout, error) {
	layout, _, err := reserve(p.PriorSlots).compile(scope, members, episodes, orders, nil, p)
	return layout, err
}

func naturalNumber(episode shoko.Episode) int {
	if episode.AniDB != nil && episode.AniDB.EpisodeNumber > 0 {
		return episode.AniDB.EpisodeNumber
	}
	return 1
}

// IsRegularEpisode distinguishes main episodes and film parts from extras.
func IsRegularEpisode(episode shoko.Episode) bool {
	if episode.AniDB != nil {
		switch strings.ToLower(episode.AniDB.Type) {
		case "episode", "normal", "regular":
			return true
		}
	}
	return false
}

func (plan *planBuilder) buildGroupLayouts(snapshot shoko.Snapshot, policy Policy) error {
	r := reserve(policy.PriorSlots)
	plan.Slots = r.slots
	plan.Layouts = make(map[string]GroupLayout)
	episodes := make(map[int][]shoko.Episode)
	// Keep each distinct file binding, even when two series cite the same episode.
	local := make(map[EpisodeKey]bool)
	for _, e := range plan.Entries {
		key := EpisodeKey{e.ShokoSeriesID, e.ShokoEpisodeID}
		if e.Kind != KindEpisode || local[key] {
			continue
		}
		if ep, ok := snapshot.Episodes[key.EpisodeID]; ok {
			local[key] = true
			ep.IDs.ID = key.EpisodeID
			episodes[key.SeriesID] = append(episodes[key.SeriesID], ep)
		}
	}
	for id, ep := range snapshot.Episodes {
		sid := ep.IDs.ParentSeries
		if sid > 0 && !local[EpisodeKey{sid, id}] {
			ep.IDs.ID = id
			episodes[sid] = append(episodes[sid], ep)
		}
	}
	shows := make(map[string][]shoko.Series)
	for _, gid := range slices.Sorted(maps.Keys(snapshot.GroupSeries)) {
		for _, id := range snapshot.GroupSeries[gid] {
			if series, ok := snapshot.Series[id]; ok && plan.seriesGroups[id] == gid && !plan.filtered[id] && !IsMovie(series) {
				scope := Scope(policy.owner(series, gid))
				shows[scope] = append(shows[scope], series)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(snapshot.Series)) {
		series := snapshot.Series[id]
		if plan.filtered[id] || IsMovie(series) || plan.seriesGroups[id] != 0 {
			continue
		}
		scope := Scope(policy.owner(series, 0))
		shows[scope] = append(shows[scope], series)
	}
	scopes := slices.Sorted(maps.Keys(shows))
	seeds := make(map[string]string, len(scopes))
	for _, scope := range scopes {
		members := shows[scope]
		owner, _, _ := identity.ParseProviderID(scope)
		var layout GroupLayout
		var diagnostics []Diagnostic
		var err error
		if id := owner.TMDBShowID; id > 0 {
			layout, diagnostics, err = r.compileTMDB(scope, members, episodes, snapshot.TMDBBundle(id), policy.TitleLanguage)
		} else {
			layout, diagnostics, err = r.compile(scope, members, episodes, snapshot.SeriesOrderings, local, policy)
		}
		if err != nil {
			return err
		}
		plan.Layouts[scope] = layout
		plan.Diagnostics = append(plan.Diagnostics, diagnostics...)
		title, year := layout.TitleYear(snapshot.Groups[owner.GroupID])
		seeds[scope] = cleanSegment(rootSegment(title, year))
	}
	r.folders(scopes, seeds, policy.PriorSlots)
	kept := make([]Entry, 0, len(plan.Entries))
	for _, e := range plan.Entries {
		if e.Kind == KindEpisode {
			owner := policy.owner(snapshot.Series[e.ShokoSeriesID], e.ShokoGroupID)
			e.ShokoGroupID, e.TMDBShowID = owner.GroupID, owner.TMDBShowID
			scope := Scope(owner)
			layout := plan.Layouts[scope]
			key := EpisodeKey{e.ShokoSeriesID, e.ShokoEpisodeID}
			pos, ok := layout.Positions[key]
			if !ok {
				plan.Diagnostics = append(plan.Diagnostics, Diagnostic{
					FileID: e.ShokoFileID, Severity: "warning",
					Message: fmt.Sprintf("no position for %s series %d episode %d", scope, e.ShokoSeriesID, e.ShokoEpisodeID),
				})
				continue
			}
			e.SeasonNumber, e.EpisodeNumber = pos.Season, pos.Number
			e.ItemDir = SeriesRoot + "/" + r.slots[state.SlotKey{Scope: scope, Kind: state.Folder}].Slug
			if layout.TMDB != nil {
				for _, extra := range layout.TMDB.Additional[key] {
					copy := e
					copy.SeasonNumber, copy.EpisodeNumber = extra.Season, extra.Number
					if target := layout.TMDB.Episodes[extra].Episode; target != nil {
						copy.StableKey += fmt.Sprintf("/tmdb:%d", target.ID)
					} else {
						copy.StableKey += fmt.Sprintf("/s%02de%02d", extra.Season, extra.Number)
					}
					kept = append(kept, copy)
				}
			}
		}
		kept = append(kept, e)
	}
	plan.Entries = kept
	return nil
}

func (l GroupLayout) TitleYear(group shoko.Group) (string, int) {
	if l.TMDB != nil {
		return l.TMDB.Title, l.TMDB.Year
	}
	return ShowTitleYear(group, l.OrderedMembers)
}

// MainSeries uses the same representative as a show without a Shoko group title.
func (l GroupLayout) MainSeries() shoko.Series {
	if l.TMDB != nil {
		for _, s := range l.OrderedMembers {
			if !specialSeries(s) {
				return s
			}
		}
	}
	var first shoko.Series
	for _, s := range l.OrderedMembers {
		if first.IDs.ID == 0 || (s.AniDB.AirYear() > 0 && (first.AniDB.AirYear() == 0 || airedBefore(s, first))) {
			first = s
		}
	}
	return first
}
