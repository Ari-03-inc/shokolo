package topology

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/Ari-03-inc/shokolo/internal/identity"
	"github.com/Ari-03-inc/shokolo/internal/shoko"
)

func ValidateStructure(mode, ordering string) error {
	switch mode {
	case "", "shoko_groups", "anidb_anime", "tmdb":
	default:
		return fmt.Errorf("unsupported structure_mode %q", mode)
	}
	switch ordering {
	case "", "pinned_preferred", "release_date", "chronological":
	default:
		return fmt.Errorf("unsupported season_ordering %q", ordering)
	}
	return nil
}

func Scope(t identity.Token) string {
	if t.TMDBShowID > 0 {
		return identity.FormatProviderID("tmdb", t.TMDBShowID)
	}
	return ShowScope(t.GroupID, t.SeriesID)
}

func (p Policy) owner(series shoko.Series, group int) identity.Token {
	if p.StructureMode == "tmdb" {
		if ids := series.IDs.TMDB.Show; len(ids) == 1 && ids[0] > 0 {
			return identity.Token{TMDBShowID: ids[0]}
		}
	}
	if p.StructureMode != "anidb_anime" && group > 0 {
		return identity.Token{GroupID: group}
	}
	return identity.Token{SeriesID: series.IDs.ID}
}

// Existing ledger slots take precedence. This order only seeds newly seen members.
func orderMembers(members []shoko.Series, ordering string) {
	if ordering != "release_date" && ordering != "chronological" {
		return
	}
	slices.SortFunc(members, func(a, b shoko.Series) int {
		if airedBefore(a, b) {
			return -1
		}
		if airedBefore(b, a) {
			return 1
		}
		return cmp.Compare(a.IDs.ID, b.IDs.ID)
	})
	if ordering != "chronological" {
		return
	}
	// Kahn's algorithm with air date as the tie-breaker. Break a cycle at
	// the earliest remaining release rather than discarding the entire chain.
	incoming := make(map[int]int, len(members))
	edges := make(map[int][]int)
	for _, m := range members {
		incoming[m.IDs.ID] = 0
	}
	for _, m := range members {
		for _, rel := range m.Relations {
			a, b := m.IDs.ID, rel.RelatedIDs.Shoko
			if _, ok := incoming[b]; !ok || a == b {
				continue
			}
			switch strings.ToLower(rel.Type) {
			case "prequel":
				a, b = b, a
			case "sequel":
			default:
				continue
			}
			edges[a] = append(edges[a], b)
			incoming[b]++
		}
	}
	for i := range members {
		j := i
		for k := i; k < len(members); k++ {
			if incoming[members[k].IDs.ID] == 0 {
				j = k
				break
			}
		}
		next := members[j]
		copy(members[i+1:j+1], members[i:j])
		members[i] = next
		for _, id := range edges[next.IDs.ID] {
			incoming[id]--
		}
	}
}

// Merge after pinning so switching back restores the individual seasons.
// Specials retain their independent ledger. A preferred multi-season order
// is an explicit structure and cannot safely be flattened.
func (l *GroupLayout) mergeTV() {
	if len(l.OrderedMembers) < 2 || len(l.Seasons) != len(l.OrderedMembers) {
		return
	}
	merged := make(map[int]bool)
	for _, s := range l.OrderedMembers {
		if s.AniDB == nil {
			break
		}
		switch strings.ToLower(strings.TrimSpace(s.AniDB.Type)) {
		case "tv", "tvseries", "tvshort":
			merged[s.IDs.ID] = true
			continue
		}
		break
	}
	if len(merged) < 2 {
		return
	}
	l.MergedSeries = merged
	var keys []EpisodeKey
	for key, pos := range l.Positions {
		if merged[key.SeriesID] && pos.Season > 0 {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b EpisodeKey) int {
		x, y := l.Positions[a], l.Positions[b]
		return cmp.Or(cmp.Compare(x.Season, y.Season), cmp.Compare(x.Number, y.Number), cmp.Compare(a.EpisodeID, b.EpisodeID))
	})
	for i, key := range keys {
		l.Positions[key] = Position{1, i + 1}
	}
	l.Seasons = append([]Season{{SeriesID: l.OrderedMembers[0].IDs.ID, Number: 1, Name: "Season 01"}}, l.Seasons[len(merged):]...)
}
