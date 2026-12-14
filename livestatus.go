package main

import (
	"context"
	"sync"
	"time"
)

// liveStatus records what live updates have done, for the status record and the
// reconcile task's output: Silo keeps plugin logs out of its own log view, so
// these are where an administrator can see whether the plugin follows Shoko.
type liveStatus struct {
	mu sync.Mutex
	// dirty is set when something changed since the status record was written.
	dirty bool

	startedAt      time.Time
	connected      bool
	connectedAt    time.Time
	disconnectedAt time.Time
	lastError      string
	connections    int

	events      int
	lastEventAt time.Time
	lastEvent   string

	batches     int
	lastBatchAt time.Time

	applies        int
	lastApplyAt    time.Time
	lastApplyTook  time.Duration
	lastApplyLinks int
	lastApplyError string

	// A sweep checks the VFS against Shoko's file list and groups.
	sweeps         int
	lastSweepAt    time.Time
	lastSweepTook  time.Duration
	lastSweepLinks int
	lastSweepError string

	refreshes        int
	lastRefreshAt    time.Time
	lastRefreshShow  string
	lastRefreshError string

	// retiredShows counts Silo shows whose episode IDs were released after
	// their Shoko group left the VFS, and releasedIDs their episodes.
	retiredShows    int
	releasedIDs     int
	lastRetireAt    time.Time
	lastRetireShow  string
	lastRetireError string
}

func (s *liveStatus) update(fn func(*liveStatus)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s)
	s.dirty = true
}

// takeDirty reports whether the status changed since the last call.
func (s *liveStatus) takeDirty() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	dirty := s.dirty
	s.dirty = false
	return dirty
}

// report returns the status for the task output.
func (s *liveStatus) report(pending int) map[string]any {
	if s == nil {
		return map[string]any{"enabled": false}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	at := func(value time.Time) any {
		if value.IsZero() {
			return nil
		}
		return value.UTC().Format(time.RFC3339)
	}
	return map[string]any{
		"enabled":            true,
		"started_at":         at(s.startedAt),
		"connected":          s.connected,
		"connected_at":       at(s.connectedAt),
		"disconnected_at":    at(s.disconnectedAt),
		"connections":        s.connections,
		"last_error":         s.lastError,
		"events":             s.events,
		"last_event":         s.lastEvent,
		"last_event_at":      at(s.lastEventAt),
		"batches":            s.batches,
		"last_batch_at":      at(s.lastBatchAt),
		"applies":            s.applies,
		"last_apply_at":      at(s.lastApplyAt),
		"last_apply_seconds": s.lastApplyTook.Seconds(),
		"last_apply_links":   s.lastApplyLinks,
		"last_apply_error":   s.lastApplyError,
		"sweeps":             s.sweeps,
		"last_sweep_at":      at(s.lastSweepAt),
		"last_sweep_seconds": s.lastSweepTook.Seconds(),
		"last_sweep_links":   s.lastSweepLinks,
		"last_sweep_error":   s.lastSweepError,
		"refreshes":          s.refreshes,
		"refreshes_pending":  pending,
		"last_refresh_at":    at(s.lastRefreshAt),
		"last_refresh_show":  s.lastRefreshShow,
		"last_refresh_error": s.lastRefreshError,
		"retired_shows":      s.retiredShows,
		"released_episodes":  s.releasedIDs,
		"last_retire_at":     at(s.lastRetireAt),
		"last_retire_show":   s.lastRetireShow,
		"last_retire_error":  s.lastRetireError,
	}
}

// statusWriteInterval bounds how often the status record is rewritten.
const statusWriteInterval = 15 * time.Second

// writeStatus keeps the live status in the local database, where it can be read
// without running the reconcile task, which starts a full crawl.
func (l *liveUpdates) writeStatus(ctx context.Context) {
	ticker := time.NewTicker(statusWriteInterval)
	defer ticker.Stop()
	for {
		if l.status.takeDirty() {
			report := l.report()
			report["updated_at"] = time.Now().UTC().Format(time.RFC3339)
			if err := l.reconciler.Store().Put(ctx, "live_status", report); err != nil && ctx.Err() == nil {
				logf("shokolo: could not write the live status: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
