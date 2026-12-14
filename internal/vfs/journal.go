package vfs

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Ari-03-inc/shokolo/internal/state"
)

var (
	ErrUnusableMarker = state.ErrUnusableMarker
	journalTrimAbove  = 10000
	journalKeep       = 72 * time.Hour
)

func (r *Reconciler) PollChanges(ctx context.Context, marker string) ([]string, string, error) {
	paths, tail, err := r.store.Changes(ctx, strings.TrimSpace(marker))
	if err != nil {
		return nil, "", err
	}
	for _, path := range paths {
		if !strictUnder(path, r.Root()) {
			return nil, "", ErrOutsideRoot
		}
	}
	// Only the incoming cursor acknowledges a previously delivered batch.
	ack := tail.Sequence
	if marker = strings.TrimSpace(marker); marker != "" {
		_, seq, _ := strings.Cut(marker, ":")
		ack, _ = strconv.ParseInt(seq, 10, 64) // validated by Changes
	}
	if err := r.store.ObserveCursor(ctx, ack); err != nil {
		return nil, "", err
	}
	return uniquePaths(paths), tail.String(), nil
}

func (r *Reconciler) CurrentMarker(ctx context.Context) (string, error) {
	_, marker, err := r.store.Changes(ctx, "")
	return marker.String(), err
}

func appendJournal(tx *state.Tx, paths []string) error {
	return tx.AppendChanges(uniquePaths(paths), time.Now(), journalTrimAbove, journalKeep)
}

func uniquePaths(paths []string) []string {
	var result []string
	seen := make(map[string]bool, len(paths))
	for _, path := range paths {
		if strings.TrimSpace(path) == "" {
			continue
		}
		path = filepath.Clean(path)
		if !seen[path] {
			seen[path] = true
			result = append(result, path)
		}
	}
	return result
}
