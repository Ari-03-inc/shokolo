package state

import (
	"context"
	"errors"
	"fmt"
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
	Scope         string   `json:"scope"`
	Kind          SlotKind `json:"kind"`
	ShokoID       int      `json:"shoko_id"`
	OrderingGroup string   `json:"ordering_group"`
}

type Slot struct {
	SlotKey
	Number    int    `json:"number"`
	Slug      string `json:"slug"`
	Tombstone bool   `json:"tombstone"`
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
	for key, old := range prior {
		if updated, keep := next[key]; !keep || old.Number != updated.Number {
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

// One edit targets an existing reservation. Only tombstones can be released.
type SlotEdit struct {
	SlotKey
	Number int  `json:"number,omitempty"`
	Delete bool `json:"delete,omitempty"`
}

var ErrInvalidSlot = errors.New("invalid slot edit")

const pendingSlots = "slot_edits_before_publish"

func (tx *Tx) EditSlot(edit SlotEdit) error {
	slots, err := tx.Slots(edit.Scope)
	if err != nil {
		return err
	}
	var before Slot
	for _, slot := range slots {
		if slot.SlotKey == edit.SlotKey {
			before = slot
		}
		if !edit.Delete && slot.Kind == edit.Kind && slot.Number == edit.Number && slot.SlotKey != edit.SlotKey {
			return fmt.Errorf("%w: number is already reserved", ErrInvalidSlot)
		}
	}
	if before.Scope == "" {
		return fmt.Errorf("%w: unknown key", ErrInvalidSlot)
	}
	if edit.Delete {
		if !before.Tombstone || edit.Number != 0 {
			return fmt.Errorf("%w: only tombstones can be deleted", ErrInvalidSlot)
		}
		err = tx.DeleteSlot(edit.SlotKey)
	} else {
		if before.Tombstone || (edit.Kind != Season && edit.Kind != Special) || edit.Number < 1 || edit.Number > 99999 {
			return fmt.Errorf("%w: expected a live season or special and a positive number up to 99999", ErrInvalidSlot)
		}
		next := before
		next.Number = edit.Number
		err = tx.PutSlot(next)
	}
	if err != nil {
		return err
	}
	// On restart metadata must still match the VFS until a reconcile commits.
	var originals []Slot
	if _, err = tx.Get(pendingSlots, &originals); err != nil {
		return err
	}
	for _, old := range originals {
		if old.SlotKey == before.SlotKey {
			return nil
		}
	}
	return tx.Put(pendingSlots, append(originals, before))
}

func (s *Store) PublishedSlots() (SlotLedger, error) {
	slots, err := s.Slots()
	if err != nil {
		return nil, err
	}
	var originals []Slot
	if _, err = s.Get(pendingSlots, &originals); err != nil {
		return nil, err
	}
	for _, slot := range originals {
		slots[slot.SlotKey] = slot
	}
	return slots, nil
}
