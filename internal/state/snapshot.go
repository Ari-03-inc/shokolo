package state

import (
	"context"
	"database/sql"
	"errors"
)

func (s *Store) Pending(ctx context.Context) (bool, error) {
	var pending bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM crawl_state)").Scan(&pending)
	return pending, err
}

func (s *Store) Crawl() ([]byte, error) {
	var data []byte
	err := s.db.QueryRow("SELECT data FROM crawl_state WHERE id=1").Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return data, err
}

func (s *Store) SaveCrawl(data []byte) error {
	_, err := s.db.Exec("INSERT OR REPLACE INTO crawl_state(id,data) VALUES(1,?)", data)
	return err
}

func (s *Store) ClearCrawl() error {
	_, err := s.db.Exec("DELETE FROM crawl_state")
	return err
}

type Record struct {
	Kind string
	ID   int
}

func (s *Store) Revision() (string, error) {
	var revision string
	err := s.db.QueryRow("SELECT data FROM snapshot WHERE kind='revision' AND id=0").Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return revision, err
}

// SnapshotRecord reads one committed JSON entity without loading the entire library.
func (s *Store) SnapshotRecord(key Record, dest any) (bool, error) {
	return decodeValue(s.db.QueryRow("SELECT data FROM snapshot WHERE kind=? AND id=?", key.Kind, key.ID), dest)
}

// ReadSnapshot uses one SELECT so the version and all records are consistent
// even when a writer publishes another snapshot concurrently.
func (s *Store) ReadSnapshot(visit func(Record, []byte) error) (string, error) {
	rows, err := s.db.Query("SELECT kind,id,data FROM snapshot")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var revision string
	for rows.Next() {
		var key Record
		var data []byte
		if err := rows.Scan(&key.Kind, &key.ID, &data); err != nil {
			return "", err
		}
		if key.Kind == "revision" {
			revision = string(data)
			continue
		}
		if err := visit(key, data); err != nil {
			return "", err
		}
	}
	return revision, rows.Err()
}

// SaveSnapshot publishes the changed records and retires the checkpoint.
// A full crawl replaces the previous snapshot, including any stale rows.
func (tx *Tx) SaveSnapshot(revision string, full bool, changed map[Record][]byte, removed []Record) error {
	if _, err := tx.sql.Exec("DELETE FROM kv_state WHERE key=?", pendingSlots); err != nil {
		return err
	}
	if full {
		if _, err := tx.sql.Exec("DELETE FROM snapshot"); err != nil {
			return err
		}
	}
	for _, k := range removed {
		if _, err := tx.sql.Exec("DELETE FROM snapshot WHERE kind=? AND id=?", k.Kind, k.ID); err != nil {
			return err
		}
	}
	put, err := tx.sql.Prepare("INSERT OR REPLACE INTO snapshot(kind,id,data) VALUES(?,?,?)")
	if err != nil {
		return err
	}
	defer put.Close()
	for k, data := range changed {
		if _, err := put.Exec(k.Kind, k.ID, data); err != nil {
			return err
		}
	}
	if _, err := put.Exec("revision", 0, revision); err != nil {
		return err
	}
	_, err = tx.sql.Exec("DELETE FROM crawl_state")
	return err
}

// SnapshotIDs reads only positive entity keys, excluding legacy duplicate rows.
func (s *Store) SnapshotIDs(kind string) ([]int, error) {
	rows, err := s.db.Query("SELECT id FROM snapshot WHERE kind=? AND id>0 ORDER BY id", kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
