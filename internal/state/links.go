package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type Link struct {
	LogicalPath string `json:"logical_path"`
	TargetPath  string `json:"target_path"`
}

func (s *Store) Manifest(ctx context.Context) (map[string]Link, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT stable_key,logical_path,target_path FROM manifest_entries")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	links := make(map[string]Link)
	for rows.Next() {
		var k string
		var link Link
		if err := rows.Scan(&k, &link.LogicalPath, &link.TargetPath); err != nil {
			return nil, err
		}
		links[k] = link
	}
	return links, rows.Err()
}

// UpdateManifest writes only the differences from the manifest read under
// the reconciler's cross-process lock.
func (tx *Tx) UpdateManifest(old, next map[string]Link) error {
	for key := range old {
		if _, ok := next[key]; !ok {
			if _, err := tx.sql.Exec("DELETE FROM manifest_entries WHERE stable_key=?", key); err != nil {
				return err
			}
		}
	}
	put, err := tx.sql.Prepare("INSERT OR REPLACE INTO manifest_entries(stable_key,logical_path,target_path) VALUES(?,?,?)")
	if err != nil {
		return err
	}
	defer put.Close()
	for key, item := range next {
		if old[key] == item {
			continue
		}
		if _, err := put.Exec(key, item.LogicalPath, item.TargetPath); err != nil {
			return err
		}
	}
	return nil
}

var ErrUnusableMarker = errors.New("state: unusable change marker")

type Cursor struct {
	Generation string
	Sequence   int64
}

func (c Cursor) String() string { return c.Generation + ":" + strconv.FormatInt(c.Sequence, 10) }

// Changes pins the tail and the replay to the same WAL read transaction.
// An empty marker starts at the tail. A gap requires a repair scan.
func (s *Store) Changes(ctx context.Context, marker string) ([]string, Cursor, error) {
	read, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, Cursor{}, err
	}
	defer read.Rollback()
	var tail Cursor
	if err := read.QueryRow("SELECT generation_id,last_sequence FROM journal_meta WHERE id=1").Scan(&tail.Generation, &tail.Sequence); err != nil {
		return nil, Cursor{}, err
	}
	if marker == "" || marker == tail.String() {
		return nil, tail, nil
	}
	gen, seq, _ := strings.Cut(marker, ":")
	n, err := strconv.ParseInt(seq, 10, 64)
	if err != nil || gen != tail.Generation || n < 0 || n > tail.Sequence || seq != strconv.FormatInt(n, 10) {
		return nil, Cursor{}, ErrUnusableMarker
	}
	rows, err := read.Query("SELECT sequence,path FROM journal_entries WHERE sequence>? ORDER BY sequence", n)
	if err != nil {
		return nil, Cursor{}, err
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var sequence int64
		var path string
		if err := rows.Scan(&sequence, &path); err != nil {
			return nil, Cursor{}, err
		}
		n++
		if sequence != n {
			return nil, Cursor{}, fmt.Errorf("%w: sequence %d missing", ErrUnusableMarker, n)
		}
		paths = append(paths, path)
	}
	if err := rows.Err(); err != nil {
		return nil, Cursor{}, err
	}
	if n != tail.Sequence {
		return nil, Cursor{}, ErrUnusableMarker
	}
	return paths, tail, nil
}

// AppendChanges compacts only a contiguous prefix. A clock adjustment can
// leave old timestamps among recent entries, but cannot create a replay gap.
func (tx *Tx) AppendChanges(paths []string, now time.Time, trimAbove int, keep time.Duration) error {
	if len(paths) == 0 {
		return nil
	}
	var last int64
	if err := tx.sql.QueryRow("UPDATE journal_meta SET last_sequence=last_sequence+? WHERE id=1 RETURNING last_sequence", len(paths)).Scan(&last); err != nil {
		return err
	}
	insert, err := tx.sql.Prepare("INSERT INTO journal_entries(sequence,path,reconciled_at) VALUES(?,?,?)")
	if err != nil {
		return err
	}
	defer insert.Close()
	for i, path := range paths {
		if _, err := insert.Exec(last-int64(len(paths))+int64(i)+1, path, now.UnixNano()); err != nil {
			return err
		}
	}
	if last > int64(trimAbove) {
		_, err = tx.sql.Exec(`DELETE FROM journal_entries WHERE sequence < (
			SELECT MIN(sequence) FROM journal_entries WHERE reconciled_at >= ?
		) AND (SELECT MIN(sequence) FROM journal_entries) <= ?`, now.Add(-keep).UnixNano(), last-int64(trimAbove))
	}
	return err
}

// ObserveCursor advances monotonically even when polls overlap.
func (s *Store) ObserveCursor(ctx context.Context, sequence int64) error {
	return s.Update(ctx, func(tx *Tx) error {
		var prior int64
		if found, err := tx.Get("autoscan_cursor", &prior); err != nil || found && prior >= sequence {
			return err
		}
		return tx.Put("autoscan_cursor", sequence)
	})
}

// DeferPruning records the tail of the removal batch in the same transaction
// as its links. On a full reconcile it adds unacknowledged folders to keep.
func (tx *Tx) DeferPruning(keep map[string]struct{}, full bool) error {
	if len(keep) == 0 && !full {
		return nil
	}
	var ack int64
	established, err := tx.Get("autoscan_cursor", &ack)
	if err != nil || !established {
		return err
	}
	pending := make(map[string]int64)
	if _, err := tx.Get("pending_prune", &pending); err != nil {
		return err
	}
	if len(keep) > 0 {
		var tail int64
		if err := tx.sql.QueryRow("SELECT last_sequence FROM journal_meta WHERE id=1").Scan(&tail); err != nil {
			return err
		}
		for dir := range keep {
			pending[dir] = tail
		}
	}
	if full {
		for dir, seq := range pending {
			if seq <= ack {
				delete(pending, dir)
			} else {
				keep[dir] = struct{}{}
			}
		}
	}
	return tx.Put("pending_prune", pending)
}
