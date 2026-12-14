package main

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Ari-03-inc/shokolo/internal/silocatalog"
	"github.com/Ari-03-inc/shokolo/internal/state"
)

const (
	refreshSettle      = time.Minute
	refreshMaxWait     = 10 * time.Minute
	refreshMinInterval = 5 * time.Minute
	refreshSpacing     = 2 * time.Second
	maxRefreshAttempts = 6
)

// SQLite owns all pending work, including the debounce window and retries.
// Only the cooldown for recently dispatched keys is process-local.
type refreshQueue struct {
	store                                             *state.Store
	refresh                                           func(context.Context, string) error
	settle, maxWait, minInterval, spacing, retryDelay time.Duration
	mu                                                sync.Mutex
	cooldown                                          map[string]time.Time
	wake                                              chan struct{}
}

func newRefreshQueue(store *state.Store, refresh func(context.Context, string) error) *refreshQueue {
	return &refreshQueue{store: store, refresh: refresh, settle: refreshSettle, maxWait: refreshMaxWait, minInterval: refreshMinInterval, spacing: refreshSpacing, retryDelay: 15 * time.Second, cooldown: make(map[string]time.Time), wake: make(chan struct{}, 1)}
}

func (q *refreshQueue) Add(key string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	err := q.store.Update(context.Background(), func(tx *state.Tx) error {
		return tx.ScheduleRefresh(key, time.Now(), q.settle, q.maxWait, q.cooldown[key])
	})
	if err != nil {
		return err
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return nil
}

func (q *refreshQueue) Run(ctx context.Context) {
	// Recheck periodically for work inserted by a crawl or another process.
	const poll = 2 * time.Second
	timer := time.NewTimer(poll)
	defer timer.Stop()
	for ctx.Err() == nil {
		now := time.Now()
		items, err := q.store.DueRefreshes(ctx, now.Add(poll), 1)
		wait := poll
		if err != nil {
			if ctx.Err() == nil {
				logf("shokolo: loading refresh queue: %v", err)
			}
		} else if len(items) > 0 {
			item := items[0]
			wait = time.Until(item.NextAttempt)
			if wait <= 0 {
				if err := q.dispatch(ctx, item); err != nil {
					if ctx.Err() == nil {
						logf("shokolo: recording refresh: %v", err)
					}
					wait = poll
				} else {
					wait = q.spacing
				}
				if !sleep(ctx, wait) {
					return
				}
				continue
			}
		}
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return
		case <-q.wake:
		case <-timer.C:
		}
	}
}

func (q *refreshQueue) dispatch(ctx context.Context, item state.Refresh) error {
	q.mu.Lock()
	now := time.Now()
	for key, until := range q.cooldown {
		if !until.After(now) {
			delete(q.cooldown, key)
		}
	}
	q.cooldown[item.Key] = now.Add(q.minInterval)
	q.mu.Unlock()
	err := q.refresh(ctx, item.Key)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	retry := false
	if err != nil {
		var api *silocatalog.Error
		transient := !errors.As(err, &api) || api.Kind == silocatalog.Temporary || api.Kind == silocatalog.RateLimited
		retry = transient && item.Attempts+1 < maxRefreshAttempts
		if retry {
			item.LastError = err.Error()
			item.NextAttempt = time.Now().Add(q.retryDelay << item.Attempts)
		} else {
			logf("shokolo: giving up refresh of %s after %d attempts: %v", item.Key, item.Attempts+1, err)
		}
	}
	return q.store.Update(ctx, func(tx *state.Tx) error { return tx.FinishRefresh(item, retry) })
}

func (q *refreshQueue) Pending() int {
	count, err := q.store.RefreshCount(context.Background())
	if err != nil {
		logf("shokolo: counting pending refreshes: %v", err)
	}
	return count
}

func sleep(ctx context.Context, duration time.Duration) bool {
	if duration <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
