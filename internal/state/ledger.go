package state

import (
	"context"
	"time"
)

type SlotKind string

const (
	Season  SlotKind = "season"
	Special SlotKind = "special"
	Folder  SlotKind = "folder"
)

// ShokoID is a series ID for a season, an episode ID for specials and zero
// for the canonical show folder. Tombstones reserve numbers, but release folder names.
type SlotKey struct {
	Scope         string
	Kind          SlotKind
	ShokoID       int
	OrderingGroup string
}

type Slot struct {
	SlotKey
	Number    int
	Slug      string
	Tombstone bool
}

// SlotLedger includes tombstones, which reserve their numbers indefinitely.
type SlotLedger map[SlotKey]Slot

func (s *Store) Slots() (SlotLedger, error) {
	rows, err := s.db.Query("SELECT scope,kind,shoko_id,ordering_group,number,slug,tombstone FROM slot_ledger")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	slots := make(SlotLedger)
	for rows.Next() {
		var slot Slot
		if err := rows.Scan(&slot.Scope, &slot.Kind, &slot.ShokoID, &slot.OrderingGroup, &slot.Number, &slot.Slug, &slot.Tombstone); err != nil {
			return nil, err
		}
		slots[slot.SlotKey] = slot
	}
	return slots, rows.Err()
}

func (tx *Tx) Slots(scope string) ([]Slot, error) {
	rows, err := tx.sql.Query("SELECT scope,kind,shoko_id,ordering_group,number,slug,tombstone FROM slot_ledger WHERE scope=? ORDER BY kind,number", scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var slots []Slot
	for rows.Next() {
		var s Slot
		if err := rows.Scan(&s.Scope, &s.Kind, &s.ShokoID, &s.OrderingGroup, &s.Number, &s.Slug, &s.Tombstone); err != nil {
			return nil, err
		}
		slots = append(slots, s)
	}
	return slots, rows.Err()
}

// UpdateSlots releases replaced ordering keys before writing their successors.
// The ledger requires a unique number per scope and kind, even within a transaction.
func (tx *Tx) UpdateSlots(prior, next SlotLedger) error {
	for key := range prior {
		if _, keep := next[key]; !keep {
			if err := tx.DeleteSlot(key); err != nil {
				return err
			}
		}
	}
	for key, slot := range next {
		if prior[key] != slot {
			if err := tx.PutSlot(slot); err != nil {
				return err
			}
		}
	}
	return nil
}

func (tx *Tx) PutSlot(s Slot) error {
	_, err := tx.sql.Exec(`INSERT INTO slot_ledger(scope,kind,shoko_id,ordering_group,number,slug,tombstone)
 VALUES(?,?,?,?,?,?,?) ON CONFLICT(scope,kind,shoko_id,ordering_group) DO UPDATE
 SET number=excluded.number,slug=excluded.slug,tombstone=excluded.tombstone`, s.Scope, s.Kind, s.ShokoID, s.OrderingGroup, s.Number, s.Slug, s.Tombstone)
	return err
}

// DeleteSlot releases a reservation. Use PutSlot with Tombstone for hidden items.
func (tx *Tx) DeleteSlot(k SlotKey) error {
	_, err := tx.sql.Exec("DELETE FROM slot_ledger WHERE scope=? AND kind=? AND shoko_id=? AND ordering_group=?", k.Scope, k.Kind, k.ShokoID, k.OrderingGroup)
	return err
}

type Refresh struct {
	Key         string
	Payload     []byte
	Attempts    int
	NextAttempt time.Time
	LastError   string
}

func (tx *Tx) PutRefresh(r Refresh) error {
	due := int64(0)
	if !r.NextAttempt.IsZero() {
		due = r.NextAttempt.UnixNano()
	}
	_, err := tx.sql.Exec("INSERT OR REPLACE INTO refresh_queue(key,payload,attempts,next_attempt,last_error) VALUES(?,coalesce(?,X''),?,?,?)", r.Key, r.Payload, r.Attempts, due, r.LastError)
	return err
}

func (s *Store) DueRefreshes(ctx context.Context, now time.Time, limit int) ([]Refresh, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT key,payload,attempts,next_attempt,last_error FROM refresh_queue WHERE next_attempt<=? ORDER BY next_attempt,key LIMIT ?", now.UnixNano(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []Refresh
	for rows.Next() {
		var r Refresh
		var due int64
		if err := rows.Scan(&r.Key, &r.Payload, &r.Attempts, &due, &r.LastError); err != nil {
			return nil, err
		}
		if due != 0 {
			r.NextAttempt = time.Unix(0, due).UTC()
		}
		items = append(items, r)
	}
	return items, rows.Err()
}

func (tx *Tx) DeleteRefresh(key string) error {
	_, err := tx.sql.Exec("DELETE FROM refresh_queue WHERE key=?", key)
	return err
}
