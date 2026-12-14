package topology

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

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
	slots SlotLedger
	used  map[string]map[state.SlotKind]*numbers
}

type numbers struct {
	taken map[int]bool
	next  int
}

// Start with every prior key retired. Claiming a key revives it, even after
// multiple absent generations. Never mutate the last committed view.
func reserve(prior SlotLedger) reservations {
	r := reservations{make(SlotLedger, len(prior)), make(map[string]map[state.SlotKind]*numbers)}
	for key, slot := range prior {
		slot.Tombstone = true
		r.slots[key] = slot
		if key.Kind != state.Folder {
			r.pool(key).taken[slot.Number] = true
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

func (r reservations) claim(key state.SlotKey, natural int) int {
	slot, exists := r.slots[key]
	if !exists {
		pool := r.pool(key)
		if natural < 1 || natural > maxSpecial || pool.taken[natural] {
			for pool.taken[pool.next] {
				pool.next++
			}
			natural = pool.next
		}
		pool.taken[natural] = true
		slot = state.Slot{SlotKey: key, Number: natural}
	}
	slot.Tombstone = false
	r.slots[key] = slot
	return slot.Number
}

func (r reservations) folder(scope, seed string) {
	key := state.SlotKey{Scope: scope, Kind: state.Folder}
	slug := cmp.Or(r.slots[key].Slug, seed)
	r.slots[key] = state.Slot{SlotKey: key, Slug: slug}
}

type special struct{ season, rank, number, id int }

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

func (r reservations) specials(scope string, extras []special, positions map[int]Position) error {
	slices.SortFunc(extras, func(a, b special) int {
		return cmp.Or(cmp.Compare(a.season, b.season), cmp.Compare(a.rank, b.rank), cmp.Compare(a.number, b.number), cmp.Compare(a.id, b.id))
	})
	// Reserve all natural numbers first, so duplicate or invalid specials
	// cannot take a later special's natural position.
	ungrouped := strings.HasPrefix(scope, "series:")
	for _, e := range extras {
		if (ungrouped || e.season == 1) && e.rank == 0 && e.number > 0 && e.number <= maxSpecial {
			key := state.SlotKey{Scope: scope, Kind: state.Special, ShokoID: e.id}
			if !r.pool(key).taken[e.number] {
				r.claim(key, e.number)
			}
		}
	}
	for _, e := range extras {
		n := r.claim(state.SlotKey{Scope: scope, Kind: state.Special, ShokoID: e.id}, 0)
		if n > maxSpecial {
			return fmt.Errorf("topology: %s exhausted all %d Season 0 numbers", scope, maxSpecial)
		}
		positions[e.id] = Position{Number: n}
	}
	return nil
}
