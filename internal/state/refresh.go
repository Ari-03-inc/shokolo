package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Last distinguishes a notification received while a request is in flight.
type refreshWindow struct{ First, Last time.Time }

func (tx *Tx) ScheduleRefresh(key string, now time.Time, settle, maxWait time.Duration, earliest time.Time) error {
	window := refreshWindow{First: now}
	var payload []byte
	var due int64
	r := Refresh{Key: key}
	err := tx.sql.QueryRow("SELECT payload,attempts,next_attempt,last_error FROM refresh_queue WHERE key=?", key).Scan(&payload, &r.Attempts, &due, &r.LastError)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &window); err != nil {
			return err
		}
	}
	window.Last = now
	r.Payload, err = json.Marshal(window)
	if err != nil {
		return err
	}
	r.NextAttempt = now.Add(settle)
	if limit := window.First.Add(maxWait); limit.Before(r.NextAttempt) {
		r.NextAttempt = limit
	}
	if earliest.After(r.NextAttempt) {
		r.NextAttempt = earliest
	}
	if r.Attempts > 0 && due > r.NextAttempt.UnixNano() {
		r.NextAttempt = time.Unix(0, due)
	}
	return tx.PutRefresh(r)
}

// FinishRefresh never removes a newer notification for this key.
func (tx *Tx) FinishRefresh(item Refresh, retry bool) error {
	result, err := tx.sql.Exec("DELETE FROM refresh_queue WHERE key=? AND payload=? AND attempts=?", item.Key, item.Payload, item.Attempts)
	if err != nil || !retry {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	item.Attempts++
	return tx.PutRefresh(item)
}

func (s *Store) RefreshCount(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM refresh_queue").Scan(&count)
	return count, err
}

func (s *Store) RefreshErrors(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT key,last_error FROM refresh_queue WHERE last_error<>''")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	failures := make(map[string]string)
	for rows.Next() {
		var key, message string
		if err := rows.Scan(&key, &message); err != nil {
			return nil, err
		}
		failures[key] = message
	}
	return failures, rows.Err()
}
