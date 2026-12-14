package topology

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Ari-03-inc/shokolo/internal/identity"
	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/state"
)

type SlotLedger = state.SlotLedger

func ShowScope(groupID, seriesID int) string {
	if groupID > 0 {
		return "group:" + strconv.Itoa(groupID)
	}
	return "series:" + strconv.Itoa(seriesID)
}

type reservations struct {
	slots        SlotLedger
	used         map[string]map[state.SlotKind]*numbers
	priorSeasons map[state.SlotKey][]state.Slot
}

type numbers struct {
	taken map[int]bool
	next  int
}

// Start with every prior key retired. Claiming a key revives it, even after
// multiple absent generations. Never mutate the last committed view.
func reserve(prior SlotLedger) reservations {
	r := reservations{
		slots:        make(SlotLedger, len(prior)),
		used:         make(map[string]map[state.SlotKind]*numbers),
		priorSeasons: make(map[state.SlotKey][]state.Slot),
	}
	for key, slot := range prior {
		wasTombstone := slot.Tombstone
		slot.Tombstone = true
		r.slots[key] = slot
		if key.Kind == state.Folder {
			continue
		}
		pool := r.pool(key)
		pool.taken[slot.Number] = true
		if key.Kind == state.Season {
			pool.next = max(pool.next, slot.Number+1)
			key.OrderingGroup = ""
			priorSlot := slot
			priorSlot.Tombstone = wasTombstone
			r.priorSeasons[key] = append(r.priorSeasons[key], priorSlot)
		}
	}
	return r
}

func (r reservations) pool(key state.SlotKey) *numbers {
	if r.used[key.Scope] == nil {
		r.used[key.Scope] = make(map[state.SlotKind]*numbers)
	}
	pool := r.used[key.Scope][key.Kind]
	if pool == nil {
		pool = &numbers{make(map[int]bool), 1}
		r.used[key.Scope][key.Kind] = pool
	}
	return pool
}

const maxSpecial = 99999

func (pool *numbers) take(natural int) int {
	if natural < 1 || pool.taken[natural] {
		for pool.taken[pool.next] {
			pool.next++
		}
		natural = pool.next
	}
	pool.taken[natural] = true
	return natural
}

func (r reservations) claim(key state.SlotKey, natural int) int {
	slot, exists := r.slots[key]
	if !exists {
		slot = state.Slot{SlotKey: key, Number: r.pool(key).take(natural)}
	}
	slot.Tombstone = false
	r.slots[key] = slot
	return slot.Number
}

// Groups arrive in preferred season order. Keep that order when assigning
// numbers, even when Shoko repeats a group or lists only specials.
func (r reservations) seasons(scope string, id int, groups []shoko.OrderingGroup) map[string]Season {
	series := state.SlotKey{Scope: scope, Kind: state.Season, ShokoID: id}
	seasons := make(map[string]Season)
	var keys []state.SlotKey
	add := func(name, title string) {
		if _, exists := seasons[name]; exists {
			return
		}
		key := series
		key.OrderingGroup = name
		keys = append(keys, key)
		seasons[name] = Season{SeriesID: id, Name: strings.TrimSpace(title)}
	}
	for _, group := range groups {
		if !group.IsSpecial {
			add(groupKey(group), group.Name)
		}
	}
	if len(keys) == 0 {
		add("default", "")
	}
	r.inheritSeasons(r.priorSeasons[series], keys)
	for _, key := range keys {
		season := seasons[key.OrderingGroup]
		season.Number = r.claim(key, 0)
		if len(keys) == 1 {
			season.Name = ""
		}
		seasons[key.OrderingGroup] = season
	}
	return seasons
}

// A replacement ordering inherits the series' live published numbers in order.
// If no live slots are being replaced, all tombstones transfer when every key
// is new, or only a temporary "default" slot when some keys already match.
func (r reservations) inheritSeasons(prior []state.Slot, keys []state.SlotKey) {
	if len(prior) == 0 {
		return
	}
	var missing []state.SlotKey
	for _, key := range keys {
		if _, exists := r.slots[key]; !exists {
			missing = append(missing, key)
		}
	}
	if len(missing) == 0 {
		return
	}
	var live, retired []state.Slot
	for _, slot := range prior {
		if slices.Contains(keys, slot.SlotKey) {
			continue
		}
		if !slot.Tombstone {
			live = append(live, slot)
		} else {
			retired = append(retired, slot)
		}
	}
	var chosen []state.Slot
	switch {
	case len(live) > 0:
		chosen = live
	case len(missing) == len(keys):
		chosen = retired
	default:
		for _, slot := range retired {
			if slot.OrderingGroup == "default" {
				chosen = append(chosen, slot)
			}
		}
	}
	if len(chosen) == 0 {
		return
	}
	slices.SortFunc(chosen, func(a, b state.Slot) int { return cmp.Compare(a.Number, b.Number) })
	for i, slot := range chosen[:min(len(chosen), len(missing))] {
		delete(r.slots, slot.SlotKey)
		slot.SlotKey = missing[i]
		slot.Tombstone = true
		r.slots[slot.SlotKey] = slot
	}
}

// Resolve folders for all current shows, including those without links.
// A continuing owner takes precedence over a returning or newly added show.
// Give simultaneous new namesakes markers on both folders.
func (r reservations) folders(scopes []string, seeds map[string]string, prior SlotLedger) {
	owners := make(map[string]state.Slot)
	counts := make(map[string]int)
	for _, scope := range scopes {
		key := state.SlotKey{Scope: scope, Kind: state.Folder}
		old := prior[key]
		slug := cmp.Or(old.Slug, seeds[scope])
		r.slots[key] = state.Slot{SlotKey: key, Slug: slug}
		name := strings.ToLower(slug)
		counts[name]++
		if old.Slug == "" {
			continue
		}
		owner := owners[name]
		if owner.Slug == "" || (!old.Tombstone && owner.Tombstone) {
			owners[name] = old
		}
	}
	for _, scope := range scopes {
		key := state.SlotKey{Scope: scope, Kind: state.Folder}
		slot := r.slots[key]
		name := strings.ToLower(slot.Slug)
		if counts[name] == 1 || owners[name].Scope == scope {
			continue
		}
		token, _, _ := identity.ParseProviderID(scope)
		marker := " " + identity.FormatMarkers(token)
		suffix := marker
		for n := 2; ; n++ {
			slug := truncateBytes(slot.Slug, maxNameBytes-len(suffix)) + suffix
			if counts[strings.ToLower(slug)] == 0 {
				counts[strings.ToLower(slug)]++
				slot.Slug = slug
				r.slots[key] = slot
				break
			}
			suffix = " " + strconv.Itoa(n) + marker
		}
	}
}

type special struct {
	season, rank, number int
	key                  EpisodeKey
}

func specialRank(ep shoko.Episode) int {
	if ep.AniDB != nil {
		switch strings.ToLower(ep.AniDB.Type) {
		case "special":
			return 0
		case "credits":
			return 1
		case "trailer":
			return 2
		case "parody":
			return 3
		case "other":
			return 4
		}
	}
	return 5
}

func (r reservations) specials(scope string, extras []special, positions map[EpisodeKey]Position) error {
	slices.SortFunc(extras, func(a, b special) int {
		return cmp.Or(cmp.Compare(a.season, b.season), cmp.Compare(a.rank, b.rank), cmp.Compare(a.number, b.number), cmp.Compare(a.key.EpisodeID, b.key.EpisodeID))
	})
	// Reserve all natural numbers first, so duplicate or invalid specials
	// cannot take a later special's natural position.
	ungrouped := strings.HasPrefix(scope, "series:")
	for _, e := range extras {
		if (ungrouped || e.season == 1) && e.rank == 0 && e.number > 0 && e.number <= maxSpecial {
			key := state.SlotKey{Scope: scope, Kind: state.Special, ShokoID: e.key.EpisodeID}
			if !r.pool(key).taken[e.number] {
				r.claim(key, e.number)
			}
		}
	}
	for _, e := range extras {
		n := r.claim(state.SlotKey{Scope: scope, Kind: state.Special, ShokoID: e.key.EpisodeID}, 0)
		if n > maxSpecial {
			return fmt.Errorf("topology: %s exhausted all %d Season 0 numbers", scope, maxSpecial)
		}
		positions[e.key] = Position{Number: n}
	}
	return nil
}
