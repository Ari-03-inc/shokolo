package reconcile

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/state"
	"github.com/Ari-03-inc/shokolo/internal/topology"
	"github.com/Ari-03-inc/shokolo/internal/vfs"
)

var ErrPreviewChanged = errors.New("reconcile: library changed during preview, retry the preview")

type Change struct {
	Key  string      `json:"stable_key"`
	From *state.Link `json:"from,omitempty"`
	To   *state.Link `json:"to,omitempty"`
}
type Diff struct {
	Added   []Change `json:"added"`
	Moved   []Change `json:"moved"`
	Removed []Change `json:"removed"`
}
type Report struct {
	Source      string                `json:"source"`
	CommittedAt *time.Time            `json:"committed_at,omitempty"`
	Movies      int                   `json:"movies"`
	Series      int                   `json:"series"`
	Diff        *Diff                 `json:"diff,omitempty"`
	Diagnostics []topology.Diagnostic `json:"diagnostics"`
}

// Inspect recompiles with current policy and pending slot edits. Snapshot
// diffs never contact Shoko or walk media shares. Ownership of auxiliary
// tracks is independent of the media counts and the topology diff.
func (e *Engine) Inspect(ctx context.Context, live, diff, review bool) (Report, error) {
	report := Report{Diagnostics: []topology.Diagnostic{}}
	var snapshot shoko.Snapshot
	var err error
	store := e.reconciler.Store()
	revision, err := store.Revision()
	if err != nil {
		return report, err
	}
	if live {
		report.Source = "live"
		snapshot, err = e.previewSnapshot(ctx)
	} else {
		report.Source = "snapshot"
		view, readErr := e.View()
		if errors.Is(readErr, ErrNoSnapshot) {
			// A policy change invalidates the published view but its inputs still
			// provide a useful comparison before the next full crawl.
			c, loadErr := e.loadSnapshot(true)
			if loadErr != nil {
				return report, loadErr
			}
			snapshot, report.CommittedAt = stateSnapshot(c), &c.UpdatedAt
		} else if readErr != nil {
			return report, readErr
		} else {
			snapshot, report.CommittedAt = view.Snapshot, &view.CommittedAt
		}
	}
	if err != nil {
		return report, err
	}
	plan, err := e.Plan(snapshot)
	if err != nil {
		return report, err
	}
	manifest, err := store.Manifest(ctx)
	if err != nil {
		return report, err
	}
	// A competing reconcile may publish a different manifest and ledger during
	// a long live preview. Never compare data from two generations.
	current, err := store.Revision()
	if err != nil {
		return report, err
	}
	if current != revision {
		return report, ErrPreviewChanged
	}
	for key := range manifest {
		if vfs.IsSidecarKey(key) {
			delete(manifest, key)
		}
	}
	if review {
		report.Diagnostics = topology.Review(snapshot, plan)
	}
	changes := Diff{Added: []Change{}, Removed: []Change{}, Moved: []Change{}}
	for _, entry := range plan.Entries {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if entry.MediaRoot == topology.MoviesRoot {
			report.Movies++
		} else {
			report.Series++
		}
		old, exists := manifest[entry.StableKey]
		next := state.Link{LogicalPath: entry.LogicalPath, TargetPath: entry.TargetPath}
		if diff && !exists {
			changes.Added = append(changes.Added, Change{Key: entry.StableKey, To: &next})
		} else if diff && old != next {
			changes.Moved = append(changes.Moved, Change{Key: entry.StableKey, From: &old, To: &next})
		}
		delete(manifest, entry.StableKey)
		if review {
			code := e.reconciler.InspectLink(next, exists && old == next)
			if code != "" {
				message := fmt.Sprintf("Check the source mount, mapped root and permissions for %s", entry.TargetPath)
				if code == "broken_link" {
					message = "Inspect the VFS link and reconcile: " + old.LogicalPath
				}
				report.Diagnostics = append(report.Diagnostics, topology.Diagnostic{
					Code: code, FileID: entry.ShokoFileID, Severity: "error", Message: message,
				})
			}
		}
	}
	if diff {
		for _, key := range slices.Sorted(maps.Keys(manifest)) {
			old := manifest[key]
			changes.Removed = append(changes.Removed, Change{Key: key, From: &old})
		}
		report.Diff = &changes
	}
	return report, nil
}
