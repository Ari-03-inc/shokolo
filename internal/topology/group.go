package topology

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/state"
)

// A layout is the published numbering for one show. A series may own
// several seasons, and gaps may belong to retired seasons.
type GroupLayout struct {
	OrderedMembers []shoko.Series
	Seasons        []Season
	Positions      map[int]Position
}

type Season struct {
	SeriesID, Number int
	Name             string
}

type Position struct{ Season, Number int }

// NewGroupLayout seeds an unpublished show in Shoko order.
func NewGroupLayout(members []shoko.Series) GroupLayout {
	l, _, _ := reserve(nil).compile("new", members, nil, nil, nil)
	return l
}

func (l GroupLayout) SeasonNumber(seriesID int) int {
	for _, season := range l.Seasons {
		if season.SeriesID == seriesID {
			return season.Number
		}
	}
	return 0
}

func groupKey(group shoko.OrderingGroup) string {
	return cmp.Or(group.ID, "season:"+strconv.Itoa(group.SeasonNumber))
}

func (r reservations) compile(scope string, members []shoko.Series, episodes map[int][]shoko.Episode, orders map[int]shoko.SeriesOrdering, local map[int]int) (GroupLayout, []Diagnostic, error) {
	layout := GroupLayout{OrderedMembers: SeasonSeries(members), Positions: make(map[int]Position)}
	var diagnostics []Diagnostic
	var extras []special
	first := make(map[int]int)
	for _, series := range layout.OrderedMembers {
		id := series.IDs.ID
		groups := slices.Clone(orders[id].Groups)
		slices.SortStableFunc(groups, func(a, b shoko.OrderingGroup) int { return cmp.Compare(a.SeasonNumber, b.SeasonNumber) })
		seasons := make(map[string]int)
		start := len(layout.Seasons)
		add := func(key, name string) int {
			if n := seasons[key]; n != 0 {
				return n
			}
			n := r.claim(state.SlotKey{Scope: scope, Kind: state.Season, ShokoID: id, OrderingGroup: key}, 0)
			seasons[key] = n
			layout.Seasons = append(layout.Seasons, Season{id, n, name})
			if first[id] == 0 || n < first[id] {
				first[id] = n
			}
			return n
		}
		ordered := make(map[int]Position)
		unresolved := 0
		for _, group := range groups {
			season := 0
			if !group.IsSpecial {
				season = add(groupKey(group), strings.TrimSpace(group.Name))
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
				Severity: "warning",
				Message:  fmt.Sprintf("series %d: skipped %d preferred ordering entries with null ShokoEpisodeID", id, unresolved),
			})
		}
		if len(seasons) == 0 {
			add("default", "")
		}
		if len(seasons) == 1 {
			layout.Seasons[start].Name = ""
		}
		for _, ep := range episodes[id] {
			eid := ep.IDs.ID
			pos, ok := ordered[eid]
			if !ok {
				if len(groups) > 0 && local[eid] == id {
					diagnostics = append(diagnostics, Diagnostic{
						Severity: "warning",
						Message:  fmt.Sprintf("series %d episode %d missing from preferred ordering, using AniDB numbering", id, eid),
					})
				}
				pos.Number = naturalNumber(ep)
				if IsRegularEpisode(ep) {
					pos.Season = first[id]
				}
			}
			if pos.Season > 0 {
				layout.Positions[eid] = pos
				continue
			}
			rank := specialRank(ep)
			if ok {
				rank = 0
			}
			extras = append(extras, special{first[id], rank, pos.Number, eid})
		}
	}
	slices.SortFunc(layout.Seasons, func(a, b Season) int { return cmp.Compare(a.Number, b.Number) })
	slices.SortFunc(layout.OrderedMembers, func(a, b shoko.Series) int { return cmp.Compare(first[a.IDs.ID], first[b.IDs.ID]) })
	err := r.specials(scope, extras, layout.Positions)
	return layout, diagnostics, err
}

// CompileLayout serves metadata before a show has a committed snapshot.
func CompileLayout(scope string, members []shoko.Series, episodes map[int][]shoko.Episode, orders map[int]shoko.SeriesOrdering, prior SlotLedger) (GroupLayout, error) {
	layout, _, err := reserve(prior).compile(scope, members, episodes, orders, nil)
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
	// Some episode responses omit ParentSeries. Use the file binding then.
	parents := make(map[int]int)
	for _, e := range plan.Entries {
		parents[e.ShokoEpisodeID] = e.ShokoSeriesID
	}
	for _, id := range slices.Sorted(maps.Keys(snapshot.Episodes)) {
		ep := snapshot.Episodes[id]
		ep.IDs.ID = id
		sid := cmp.Or(parents[id], ep.IDs.ParentSeries)
		episodes[sid] = append(episodes[sid], ep)
	}
	shows := make(map[string][]shoko.Series)
	for _, gid := range slices.Sorted(maps.Keys(snapshot.GroupSeries)) {
		scope := ShowScope(gid, 0)
		for _, id := range snapshot.GroupSeries[gid] {
			if series, ok := snapshot.Series[id]; ok && plan.seriesGroups[id] == gid && !plan.filtered[id] && !IsMovie(series) {
				shows[scope] = append(shows[scope], series)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(snapshot.Series)) {
		series := snapshot.Series[id]
		if plan.filtered[id] || IsMovie(series) || plan.seriesGroups[id] != 0 {
			continue
		}
		shows[ShowScope(0, id)] = []shoko.Series{series}
	}
	for _, scope := range slices.Sorted(maps.Keys(shows)) {
		members := shows[scope]
		layout, diagnostics, err := r.compile(scope, members, episodes, snapshot.SeriesOrderings, parents)
		if err != nil {
			return err
		}
		plan.Layouts[scope] = layout
		plan.Diagnostics = append(plan.Diagnostics, diagnostics...)
		gid := plan.seriesGroups[members[0].IDs.ID]
		title, year := ShowTitleYear(snapshot.Groups[gid], layout.OrderedMembers)
		segment := rootSegment(title, year)
		r.folder(scope, cleanSegment(segment))
	}
	for i := range plan.Entries {
		e := &plan.Entries[i]
		if e.Kind != KindEpisode {
			continue
		}
		scope := ShowScope(e.ShokoGroupID, e.ShokoSeriesID)
		pos, ok := plan.Layouts[scope].Positions[e.ShokoEpisodeID]
		if !ok {
			return fmt.Errorf("topology: no position for %s episode %d", scope, e.ShokoEpisodeID)
		}
		e.SeasonNumber, e.EpisodeNumber = pos.Season, pos.Number
		e.ItemDir = SeriesRoot + "/" + r.slots[state.SlotKey{Scope: scope, Kind: state.Folder}].Slug
	}
	return nil
}
