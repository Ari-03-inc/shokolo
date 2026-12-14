// Package vfs renders topology plans as plugin-owned leaf symlinks. It never
// follows a manifest path blindly: every delete is preceded by an ownership
// and symlink-target check, and every target is confined to an allowlisted
// source root.
package vfs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/Ari-03-inc/shokolo/internal/state"
	"github.com/Ari-03-inc/shokolo/internal/topology"
)

var (
	ErrMassDeletionBlocked = errors.New("vfs: mass deletion blocked")
	ErrUnsafeRoot          = errors.New("vfs: unsafe output root")
	ErrOutsideRoot         = errors.New("vfs: path outside configured root")
	ErrNotOwned            = errors.New("vfs: path is not owned by this manifest")
	ErrPathConflict        = errors.New("vfs: logical path conflicts with an existing entry")
)

// ReasonMoved is the reason on both actions of a link whose path changed: the
// removal of the old path and the update that writes the new one.
const ReasonMoved = "logical path changed in Shoko snapshot"

// staleKeyPrefix starts the manifest key of a link that should be gone but
// could not be removed, so a later reconcile tries again.
const staleKeyPrefix = "stale:"

type Config struct {
	Preview                   bool
	Root                      string
	StateDir                  string
	AllowedSourceRoots        []string
	ThemeSync, ThemeWriteBack bool
	SyncSidecars              bool
}

type ManifestItem = state.Link

type Action struct {
	Kind        string `json:"kind"`
	LogicalPath string `json:"logical_path"`
	TargetPath  string `json:"target_path,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// Failure reports an individual link, artwork or theme operation to retry.
type Failure struct {
	LogicalPath string `json:"logical_path"`
	TargetPath  string `json:"target_path,omitempty"`
	Reason      string `json:"reason"`
}

type Result struct {
	DryRun   bool      `json:"dry_run"`
	Actions  []Action  `json:"actions"`
	Failures []Failure `json:"failures,omitempty"`
	// Themes is the theme-song sync that followed the reconcile, if any.
	Themes *ThemeResult `json:"themes,omitempty"`
}

type Reconciler struct {
	exclusive chan struct{}
	themes    chan struct{}
	config    Config
	store     *state.Store
	lockPath  string
}

func (r *Reconciler) Root() string        { return r.config.Root }
func (r *Reconciler) Store() *state.Store { return r.store }
func (r *Reconciler) Close() error {
	r.exclusive <- struct{}{}
	defer func() { <-r.exclusive }()
	r.themes <- struct{}{}
	defer func() { <-r.themes }()
	return r.store.Close()
}
func (r *Reconciler) EnsureRoot() error { return r.ensureRoot(true) }

func NewReconciler(cfg Config) (*Reconciler, error) {
	root, err := cleanRoot(cfg.Root)
	if err != nil {
		return nil, err
	}
	if len(cfg.AllowedSourceRoots) == 0 {
		return nil, errors.New("vfs: at least one source root is required")
	}
	roots := make([]string, 0, len(cfg.AllowedSourceRoots))
	for _, sourceRoot := range cfg.AllowedSourceRoots {
		cleaned, err := cleanRoot(sourceRoot)
		if err != nil {
			return nil, fmt.Errorf("vfs: source root %q: %w", sourceRoot, err)
		}
		if overlaps(root, cleaned) {
			return nil, fmt.Errorf("vfs: output root %q overlaps source root %q", root, cleaned)
		}
		roots = append(roots, cleaned)
	}
	dir := cfg.StateDir
	if dir == "" {
		var err error
		dir, err = state.DefaultDir(root)
		if err != nil {
			return nil, err
		}
	}
	dir = filepath.Clean(dir)
	resolvedDir, err := resolveExistingParents(dir)
	if err != nil {
		return nil, fmt.Errorf("vfs: resolve state_dir: %w", err)
	}
	resolvedRoot, err := resolveExistingParents(root)
	if err != nil {
		return nil, fmt.Errorf("vfs: resolve output root: %w", err)
	}
	if overlaps(dir, root) || overlaps(resolvedDir, resolvedRoot) {
		return nil, fmt.Errorf("vfs: state_dir overlaps media or VFS root %q", root)
	}
	for _, media := range roots {
		resolved, err := resolveExistingParents(media)
		if err != nil {
			return nil, fmt.Errorf("vfs: resolve root %q: %w", media, err)
		}
		if overlaps(resolvedRoot, resolved) {
			return nil, fmt.Errorf("vfs: output root %q resolves inside or overlaps source root %q", root, media)
		}
		if overlaps(dir, media) || overlaps(resolvedDir, resolved) {
			return nil, fmt.Errorf("vfs: state_dir overlaps media or VFS root %q", media)
		}
	}
	open := state.Open
	if cfg.Preview {
		open = state.OpenPreview
	}
	store, err := open(dir, root)
	if err != nil {
		return nil, err
	}
	cfg.Root, cfg.StateDir, cfg.AllowedSourceRoots = root, dir, roots
	return &Reconciler{
		exclusive: make(chan struct{}, 1),
		themes:    make(chan struct{}, 1),
		config:    cfg,
		store:     store,
		lockPath:  filepath.Join(dir, "reconcile.lock"),
	}, nil
}

func (r *Reconciler) Reconcile(ctx context.Context, plan topology.Plan, dryRun bool) (Result, error) {
	var result Result
	err := r.WithExclusive(ctx, func(locked *Reconciler) error {
		var err error
		result, err = locked.ReconcileLocked(ctx, plan, dryRun)
		return err
	})
	return result, err
}

// WithExclusive serializes VFS mutations and persistent crawl state across
// plugin processes. The callback must use the locked methods on the supplied
// reconciler; it must not call Reconcile or PollChanges recursively.
func (r *Reconciler) WithExclusive(ctx context.Context, fn func(*Reconciler) error) error {
	if r == nil || fn == nil {
		return errors.New("vfs: exclusive callback is required")
	}
	if r.config.Preview {
		return errors.New("vfs: preview is read-only")
	}
	select {
	case r.exclusive <- struct{}{}:
		defer func() { <-r.exclusive }()
	case <-ctx.Done():
		return ctx.Err()
	}
	unlock, err := acquireLock(ctx, r.lockPath)
	if err != nil {
		return err
	}
	defer unlock()
	return fn(r)
}

// ReconcileOptions tune a reconcile.
type ReconcileOptions struct {
	// TrustUnchanged skips checking links the manifest already has with the
	// same path and target: their targets are not validated again and the
	// links on disk are not read. On a media share where every file lookup
	// costs milliseconds, checking every link makes a small change take
	// minutes. A full reconcile, without this option, still checks them all.
	TrustUnchanged  bool
	ForceMassDelete bool
	Artwork         *Artwork
	// Commit persists the plan’s snapshot and related state in the same transaction as link ownership and Autoscan changes.
	Commit func(*state.Tx) error
}

func (r *Reconciler) ReconcileLocked(ctx context.Context, plan topology.Plan, dryRun bool) (Result, error) {
	return r.ReconcileLockedWith(ctx, plan, dryRun, ReconcileOptions{})
}

// ReconcileLockedWith is ReconcileLocked with options.
func (r *Reconciler) ReconcileLockedWith(ctx context.Context, plan topology.Plan, dryRun bool, options ReconcileOptions) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := r.ensureRoot(!dryRun); err != nil {
		return Result{}, err
	}
	previous, err := r.store.Manifest(ctx)
	if err != nil {
		return Result{}, err
	}
	var trusted map[string]ManifestItem
	if options.TrustUnchanged {
		trusted = previous
	}
	validator := newTargetValidator(r.config.AllowedSourceRoots)
	desired, failures, err := r.validatePlan(plan, trusted, validator)
	if err != nil {
		return Result{}, err
	}
	result := Result{DryRun: dryRun, Actions: make([]Action, 0), Failures: failures}
	// Retain failed bindings verbatim, without trying to recreate a link to an
	// unvalidated target or releasing its path to another stable key.
	retained := make(map[string]bool)
	if len(failures) > 0 {
		for _, entry := range plan.Entries {
			if _, valid := desired[entry.StableKey]; valid {
				continue
			}
			if old, ok := previous[entry.StableKey]; ok {
				desired[entry.StableKey] = old
				retained[entry.StableKey] = true
			}
		}
	}
	mediaCount := 0
	for key := range previous {
		if !IsSidecarKey(key) {
			mediaCount++
		}
	}
	noValidMedia := len(desired) == len(retained) && len(failures) > 0 && (len(retained) == 0 || len(retained) < mediaCount)
	if r.config.SyncSidecars {
		result.Failures = append(result.Failures, validator.sidecars(plan, desired, previous, retained)...)
	}
	if !dryRun && !options.ForceMassDelete {
		if err := r.checkDeletions(previous, desired); err != nil {
			return result, err
		}
	}
	for key, old := range previous {
		item, keep := desired[key]
		if keep && item.LogicalPath == old.LogicalPath {
			continue
		}
		reason := "no longer present in Shoko snapshot"
		if keep {
			reason = ReasonMoved
		}
		result.Actions = append(result.Actions, Action{
			Kind:        "remove",
			LogicalPath: old.LogicalPath,
			TargetPath:  old.TargetPath,
			Reason:      reason,
		})
	}
	for key, item := range desired {
		old, existed := previous[key]
		if retained[key] || existed && old.LogicalPath == item.LogicalPath && old.TargetPath == item.TargetPath && (options.TrustUnchanged || r.linkMatches(item.LogicalPath, item.TargetPath)) {
			result.Actions = append(result.Actions, Action{Kind: "unchanged", LogicalPath: item.LogicalPath, TargetPath: item.TargetPath})
			continue
		}
		action, reason := "create", ""
		if existed {
			action = "update"
			if old.LogicalPath != item.LogicalPath {
				reason = ReasonMoved
			}
		}
		result.Actions = append(result.Actions, Action{Kind: action, LogicalPath: item.LogicalPath, TargetPath: item.TargetPath, Reason: reason})
	}
	sort.Slice(result.Actions, func(i, j int) bool {
		if result.Actions[i].LogicalPath == result.Actions[j].LogicalPath {
			return result.Actions[i].TargetPath < result.Actions[j].TargetPath
		}
		return result.Actions[i].LogicalPath < result.Actions[j].LogicalPath
	})
	if dryRun {
		return result, nil
	}

	// Retained keys are not evidence of a healthy source. If every target
	// failed validation, do not remove the other links in the manifest.
	if noValidMedia {
		return result, fmt.Errorf("vfs: no links could be written, first error: %s", failures[0].Reason)
	}

	// A link that cannot be changed is reported and skipped so one bad path never
	// holds back the rest of the library. The manifest records what is actually
	// on disk, so the next reconcile retries exactly what is left.
	entries := make(map[string]ManifestItem, len(desired))
	failed := make(map[string]string)
	fail := func(item ManifestItem, err error) {
		failed[item.LogicalPath] = err.Error()
		result.Failures = append(result.Failures, Failure{LogicalPath: item.LogicalPath, TargetPath: item.TargetPath, Reason: err.Error()})
	}
	emptied := make(map[string]struct{})
	for key, old := range previous {
		item, keep := desired[key]
		if keep && item.LogicalPath == old.LogicalPath {
			continue
		}
		if err := r.removeOwned(old); err != nil {
			fail(old, err)
			if !keep {
				entries[key] = old
			} else {
				// The key goes on to record the link's new path, so the old
				// one is kept under a key of its own.
				stale := staleKeyPrefix + old.LogicalPath
				if IsSidecarKey(key) {
					stale = sidecarPrefix + stale
				}
				entries[stale] = old
			}
		} else if linkPath, err := r.logicalPath(old.LogicalPath); err == nil {
			emptied[filepath.Dir(linkPath)] = struct{}{}
		}
	}
	dirs := make(verifiedDirs)
	written := 0
	for _, tracks := range []bool{false, true} {
		for key, item := range desired {
			if IsSidecarKey(key) != tracks {
				continue
			}
			if tracks {
				parent, _, _ := strings.Cut(strings.TrimPrefix(key, sidecarPrefix), "|")
				if entries[parent] != desired[parent] {
					fail(item, errors.New("sidecar: media link failed"))
					if old, ok := previous[key]; ok && old.LogicalPath == item.LogicalPath {
						entries[key] = old
					}
					continue
				}
			}
			old, existed := previous[key]
			sameLogicalPath := existed && old.LogicalPath == item.LogicalPath
			if retained[key] || sameLogicalPath && old.TargetPath == item.TargetPath && (options.TrustUnchanged || r.linkMatches(item.LogicalPath, item.TargetPath)) {
				entries[key] = item
				written++
				continue
			}
			if err := r.writeLink(item, previousItem(old, sameLogicalPath), dirs, !tracks); err != nil {
				fail(item, err)
				if sameLogicalPath {
					entries[key] = old
				}
				continue
			}
			entries[key] = item
			written++
		}
	}
	changedPaths := make([]string, 0, len(result.Actions))
	for i, action := range result.Actions {
		if reason, isFailed := failed[action.LogicalPath]; isFailed {
			result.Actions[i].Kind = "failed"
			result.Actions[i].Reason = reason
			continue
		}
		if action.Kind == "unchanged" {
			continue
		}
		linkPath, err := r.logicalPath(action.LogicalPath)
		if err != nil {
			return Result{}, err
		}
		changedPaths = append(changedPaths, linkPath)
	}
	if written == 0 && len(result.Failures) > 0 && len(plan.Entries) > 0 {
		return result, fmt.Errorf("vfs: no links could be written, first error: %s", result.Failures[0].Reason)
	}
	var artwork map[string]artworkFile
	if options.Artwork != nil {
		var paths []string
		artwork, paths = r.syncArtwork(ctx, options.Artwork, options.TrustUnchanged, &result)
		changedPaths = append(changedPaths, paths...)
	}
	// Finish recording completed filesystem operations even if the caller's
	// budget expired during link creation.
	err = r.store.Update(context.WithoutCancel(ctx), func(tx *state.Tx) error {
		if artwork != nil {
			if err := tx.Put(artworkKey, artwork); err != nil {
				return err
			}
		}
		counts := make(map[string]int)
		for _, a := range result.Actions {
			counts[a.Kind]++
		}
		if err := tx.Put("last_reconcile", map[string]any{
			"at": time.Now().UTC(), "actions": counts, "failures": len(result.Failures),
			"media": len(plan.Entries), "diagnostics": len(plan.Diagnostics),
		}); err != nil {
			return err
		}
		if err := tx.Put("source_roots", r.config.AllowedSourceRoots); err != nil {
			return err
		}
		if err := tx.UpdateManifest(previous, entries); err != nil {
			return err
		}
		if err := appendJournal(tx, changedPaths); err != nil {
			return err
		}
		if err := tx.DeferPruning(emptied, !options.TrustUnchanged); err != nil {
			return err
		}
		if options.Commit != nil {
			return options.Commit(tx)
		}
		return nil
	})
	if err == nil && !options.TrustUnchanged {
		r.pruneEmptyFolders(emptied)
	}
	return result, err
}

// Attribute a link to its most specific mapped source root.
func (r *Reconciler) checkDeletions(previous, desired map[string]ManifestItem) error {
	// The previous roots also cover folders removed from the new settings.
	var roots []string
	if found, err := r.store.Get("source_roots", &roots); err != nil {
		return err
	} else if !found {
		roots = r.config.AllowedSourceRoots
	} else if len(roots) == 0 {
		return errors.New("vfs: missing prior source roots")
	}
	type counts struct{ total, removed int }
	folders := make(map[string]counts)
	removed, total := 0, 0
	for key, old := range previous {
		if IsSidecarKey(key) {
			continue
		}
		total++
		root := ""
		for _, candidate := range roots {
			if len(candidate) > len(root) && strictUnder(old.TargetPath, candidate) {
				root = candidate
			}
		}
		count := folders[root]
		count.total++
		if _, ok := desired[key]; !ok {
			count.removed++
			removed++
		}
		folders[root] = count
	}
	if removed > 50 && removed*4 > total {
		return fmt.Errorf("%w: would remove %d of %d owned links; verify Shoko and rerun with force_mass_delete=true for an intentional purge", ErrMassDeletionBlocked, removed, total)
	}
	for root, count := range folders {
		if root != "" && count.total >= 5 && count.removed == count.total {
			return fmt.Errorf("%w: would remove all %d links under %q; verify the folder and rerun with force_mass_delete=true for an intentional purge", ErrMassDeletionBlocked, count.total, root)
		}
	}
	return nil
}

// validatePlan returns the links to create. An entry whose target falls outside
// the allowed source roots is left out and reported as a failure. An entry
// that trusted has with the same path and target counts as validated.
func (r *Reconciler) validatePlan(plan topology.Plan, trusted map[string]ManifestItem, validator *targetValidator) (map[string]ManifestItem, []Failure, error) {
	desired := make(map[string]ManifestItem, len(plan.Entries))
	logicalPaths := make(map[string]string, len(plan.Entries))
	var failures []Failure
	for _, entry := range plan.Entries {
		if entry.StableKey == "" || entry.LogicalPath == "" {
			return nil, nil, errors.New("vfs: every plan entry requires a stable key and logical path")
		}
		_, err := r.logicalPath(entry.LogicalPath)
		if err != nil {
			return nil, nil, err
		}
		if previousKey, exists := logicalPaths[entry.LogicalPath]; exists && previousKey != entry.StableKey {
			return nil, nil, fmt.Errorf("%w: %q is used by %s and %s", ErrPathConflict, entry.LogicalPath, previousKey, entry.StableKey)
		}
		logicalPaths[entry.LogicalPath] = entry.StableKey
		var target string
		if known, ok := trusted[entry.StableKey]; ok && known.LogicalPath == entry.LogicalPath && known.TargetPath == filepath.Clean(entry.TargetPath) {
			target = known.TargetPath
		} else {
			target, err = validator.validate(entry.TargetPath)
		}
		if err != nil {
			failures = append(failures, Failure{
				LogicalPath: entry.LogicalPath,
				TargetPath:  entry.TargetPath,
				Reason:      fmt.Sprintf("target validation failed for the configured source roots: %v", err),
			})
			continue
		}
		item := ManifestItem{LogicalPath: entry.LogicalPath, TargetPath: target}
		if previous, exists := desired[entry.StableKey]; exists && previous != item {
			return nil, nil, fmt.Errorf("vfs: stable key %q appears with multiple bindings", entry.StableKey)
		}
		desired[entry.StableKey] = item
	}
	return desired, failures, nil
}

func (r *Reconciler) logicalPath(logical string) (string, error) {
	logical = filepath.FromSlash(strings.TrimSpace(logical))
	if logical == "" || filepath.IsAbs(logical) {
		return "", fmt.Errorf("vfs: logical path %q must be relative", logical)
	}
	cleaned := filepath.Clean(logical)
	relative, err := filepath.Rel(r.config.Root, filepath.Join(r.config.Root, cleaned))
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", fmt.Errorf("%w: logical path %q", ErrOutsideRoot, logical)
	}
	return filepath.Join(r.config.Root, relative), nil
}

// targetValidator is validateTarget with the folder resolutions remembered for
// one reconcile. A library's files share a few thousand folders, and on a
// network share each lookup of a path component costs milliseconds, so
// resolving every file's full path again made a full reconcile take minutes.
// Only each file itself is looked up, to catch one that is a symlink.
type targetValidator struct {
	roots    []string
	resolved map[string]resolution
	// listed holds each folder's entries by name with their type bits, or
	// nil for a folder that could not be read.
	listed map[string]map[string]fs.FileMode
	tracks map[string][]string
}

type resolution struct {
	path string
	ok   bool
}

func newTargetValidator(roots []string) *targetValidator {
	return &targetValidator{roots: roots, resolved: make(map[string]resolution), listed: make(map[string]map[string]fs.FileMode), tracks: make(map[string][]string)}
}

func (v *targetValidator) list(dir string) {
	entries, known := v.listed[dir]
	if !known {
		list, err := os.ReadDir(dir)
		if err == nil {
			entries = make(map[string]fs.FileMode, len(list))
			for _, entry := range list {
				entries[entry.Name()] = entry.Type()
				if (entry.Type().IsRegular() || entry.Type()&os.ModeSymlink != 0) && IsSidecar(entry.Name()) {
					v.tracks[dir] = append(v.tracks[dir], entry.Name())
				}
			}
		}
		v.listed[dir] = entries
	}
}

// fileType returns the type bits of path, and whether it exists. Listing a
// folder once answers for every file in it, where looking each file up costs
// a round trip on a network share.
func (v *targetValidator) fileType(path string) (fs.FileMode, bool) {
	dir, name := filepath.Split(path)
	dir = filepath.Clean(dir)
	v.list(dir)
	entries := v.listed[dir]
	if entries == nil {
		// The folder cannot be listed, but the file may still be reachable.
		info, err := os.Lstat(path)
		if err != nil {
			return 0, false
		}
		return info.Mode().Type(), true
	}
	mode, ok := entries[name]
	return mode, ok
}

func (v *targetValidator) evalSymlinks(path string) (string, bool) {
	if known, ok := v.resolved[path]; ok {
		return known.path, known.ok
	}
	resolved, err := filepath.EvalSymlinks(path)
	v.resolved[path] = resolution{path: resolved, ok: err == nil}
	return resolved, err == nil
}

// validate behaves as validateTarget.
func (v *targetValidator) validate(target string) (string, error) {
	if target == "" || !filepath.IsAbs(target) {
		return "", ErrOutsideRoot
	}
	target = filepath.Clean(target)
	for _, root := range v.roots {
		if !strictUnder(target, root) {
			continue
		}
		var resolved string
		mode, exists := v.fileType(target)
		switch {
		case !exists:
			// Missing media is still planned, but its existing parent must
			// resolve inside the root.
			parent, ok := v.evalSymlinks(filepath.Dir(target))
			if !ok {
				return target, nil
			}
			resolved = parent
		case mode&os.ModeSymlink != 0:
			path, err := filepath.EvalSymlinks(target)
			if err != nil {
				return "", err
			}
			resolved = path
		default:
			parent, ok := v.evalSymlinks(filepath.Dir(target))
			if !ok {
				return target, nil
			}
			resolved = filepath.Join(parent, filepath.Base(target))
		}
		resolvedRoot, ok := v.evalSymlinks(root)
		if !ok {
			resolvedRoot = root
		}
		if !strictUnder(resolved, resolvedRoot) && filepath.Clean(resolved) != filepath.Clean(resolvedRoot) {
			return "", ErrOutsideRoot
		}
		return target, nil
	}
	return "", ErrOutsideRoot
}

func validateTarget(target string, roots []string) (string, error) {
	if target == "" || !filepath.IsAbs(target) {
		return "", ErrOutsideRoot
	}
	target = filepath.Clean(target)
	for _, root := range roots {
		if !strictUnder(target, root) {
			continue
		}
		// Existing targets are checked after resolving symlinks. Missing media is
		// still planned, but its existing parent must resolve inside the root.
		check := target
		if info, err := os.Lstat(check); err != nil {
			check = filepath.Dir(check)
		} else if info.Mode()&fs.ModeSymlink != 0 {
			if _, err := filepath.EvalSymlinks(check); err != nil {
				return "", err
			}
		}
		resolved, err := filepath.EvalSymlinks(check)
		if err != nil {
			return target, nil
		}
		// The source root may itself be reached through a symlink, so compare
		// resolved paths on both sides.
		resolvedRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			resolvedRoot = root
		}
		if !strictUnder(resolved, resolvedRoot) && filepath.Clean(resolved) != filepath.Clean(resolvedRoot) {
			return "", ErrOutsideRoot
		}
		return target, nil
	}
	return "", ErrOutsideRoot
}

// InspectLink checks the same source and parent boundaries as reconcile.
// New or moving entries may not have a published link to inspect yet.
func (r *Reconciler) InspectLink(link ManifestItem, published bool) string {
	target, err := validateTarget(link.TargetPath, r.config.AllowedSourceRoots)
	if err != nil {
		return "inaccessible_target"
	}
	if info, err := os.Stat(target); err != nil || !info.Mode().IsRegular() {
		return "inaccessible_target"
	}
	if published {
		if _, err := r.existingParentPath(link.LogicalPath); err != nil || !r.linkMatches(link.LogicalPath, target) {
			return "broken_link"
		}
	}
	return ""
}

func (r *Reconciler) linkMatches(logical, target string) bool {
	linkPath, err := r.logicalPath(logical)
	if err != nil {
		return false
	}
	link, err := os.Readlink(linkPath)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(link) {
		link = filepath.Join(filepath.Dir(linkPath), link)
	}
	return filepath.Clean(link) == filepath.Clean(target)
}

func previousItem(item ManifestItem, owned bool) *ManifestItem {
	if !owned {
		return nil
	}
	return &item
}

// verifiedDirs remembers the folders one reconcile has already created and
// checked, so the links of a season do not each check the same folders again.
type verifiedDirs map[string]struct{}

func (r *Reconciler) writeLink(item ManifestItem, previous *ManifestItem, dirs verifiedDirs, allowAdopt bool) error {
	linkPath, err := r.logicalPath(item.LogicalPath)
	if err != nil {
		return err
	}
	parent := filepath.Dir(linkPath)
	if _, verified := dirs[parent]; !verified {
		if err := ensureParents(r.config.Root, parent); err != nil {
			return err
		}
		if dirs != nil {
			dirs[parent] = struct{}{}
		}
	}
	relativeTarget, err := filepath.Rel(parent, item.TargetPath)
	if err != nil {
		return fmt.Errorf("vfs: calculate link target: %w", err)
	}
	// A new link, the common case, needs no temporary name: creating a symlink
	// is atomic and fails if anything is already there.
	if err := os.Symlink(relativeTarget, linkPath); err == nil {
		return nil
	} else if !os.IsExist(err) {
		return fmt.Errorf("vfs: create link %q: %w", item.LogicalPath, err)
	}
	if info, err := os.Lstat(linkPath); err == nil {
		if info.Mode()&fs.ModeSymlink == 0 {
			return fmt.Errorf("%w: %s is not a symlink", ErrPathConflict, item.LogicalPath)
		}
		// An interrupted run can leave a correct link that the manifest does not
		// record yet. It already matches, so adopt it.
		if (allowAdopt || previous != nil) && r.linkMatches(item.LogicalPath, item.TargetPath) {
			return nil
		}
		if previous == nil {
			return fmt.Errorf("%w: %s is not in the previous manifest; remove it to let the plugin manage this path", ErrNotOwned, item.LogicalPath)
		}
		if !r.linkMatches(item.LogicalPath, previous.TargetPath) {
			return fmt.Errorf("%w: %s target changed outside the manifest; remove it to let the plugin manage this path", ErrNotOwned, item.LogicalPath)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("vfs: inspect %q: %w", item.LogicalPath, err)
	}

	digest := sha256.Sum256([]byte(item.LogicalPath + "\x00" + item.TargetPath))
	tmpFile, err := os.CreateTemp(filepath.Dir(linkPath), ".shokolo-link-"+hex.EncodeToString(digest[:8])+"-*")
	if err != nil {
		return fmt.Errorf("vfs: create temporary link: %w", err)
	}
	tmp := tmpFile.Name()
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("vfs: close temporary link: %w", err)
	}
	if err := os.Remove(tmp); err != nil {
		return fmt.Errorf("vfs: prepare temporary link: %w", err)
	}
	if err := os.Symlink(relativeTarget, tmp); err != nil {
		return fmt.Errorf("vfs: create temporary link: %w", err)
	}
	if err := os.Rename(tmp, linkPath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("vfs: install link %q: %w", item.LogicalPath, err)
	}
	return nil
}

// Never create missing item directories or follow a symlinked parent.
func (r *Reconciler) existingParentPath(logical string) (string, error) {
	path, err := r.logicalPath(logical)
	if err != nil {
		return "", err
	}
	if !strictUnder(path, r.Root()) {
		return "", ErrOutsideRoot
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if err := checkDirectory(dir); err != nil {
			return "", err
		}
		if dir == r.Root() {
			break
		}
	}
	return path, nil
}

func (r *Reconciler) removeOwned(item ManifestItem) error {
	linkPath, err := r.existingParentPath(item.LogicalPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	info, err := os.Lstat(linkPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("vfs: inspect obsolete link %q: %w", item.LogicalPath, err)
	}
	if info.Mode()&fs.ModeSymlink == 0 || !r.linkMatches(item.LogicalPath, item.TargetPath) {
		return fmt.Errorf("vfs: refusing to remove %q: %w", item.LogicalPath, ErrNotOwned)
	}
	if err := os.Remove(linkPath); err != nil {
		return fmt.Errorf("vfs: remove obsolete link %q: %w", item.LogicalPath, err)
	}
	return nil
}

// The deepest folder is Series/<show>/<season>/theme-music.
const pruneDepth = 4

// pruneEmptyFolders removes the item, season, extra and theme folders that no longer
// hold anything, such as those a renamed group leaves behind. Only a full
// reconcile does this. Keep folders with removals still awaiting Autoscan.
func (r *Reconciler) pruneEmptyFolders(keep map[string]struct{}) {
	pruneEmptyBelow(r.config.Root, pruneDepth, keep)
}

func pruneEmptyBelow(dir string, depth int, keep map[string]struct{}) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		// entry.IsDir is false for a symlink, so no link is ever followed.
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		child := filepath.Join(dir, entry.Name())
		if _, kept := keep[child]; kept {
			continue
		}
		if depth > 1 {
			pruneEmptyBelow(child, depth-1, keep)
		}
		if depth == pruneDepth && (entry.Name() == topology.SeriesRoot || entry.Name() == topology.MoviesRoot) {
			continue
		}
		// Removing a folder that still holds something fails, which is the check.
		_ = syscall.Rmdir(child)
	}
}

func (r *Reconciler) ensureRoot(create bool) error {
	info, err := os.Lstat(r.config.Root)
	if os.IsNotExist(err) && create {
		if err := os.Mkdir(r.config.Root, 0o755); err != nil && !os.IsExist(err) {
			return fmt.Errorf("vfs: create output root: %w", err)
		}
		info, err = os.Lstat(r.config.Root)
	}
	if os.IsNotExist(err) && !create {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return ErrUnsafeRoot
	}
	if create {
		for _, name := range []string{topology.SeriesRoot, topology.MoviesRoot} {
			if err := ensureParents(r.config.Root, filepath.Join(r.config.Root, name)); err != nil {
				return err
			}
		}
	}
	return nil
}

// Resolve aliases before creating the state directory. The VFS and state
// paths may both include directories that do not exist yet.
func resolveExistingParents(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if !os.IsNotExist(err) || filepath.Dir(path) == path {
		return resolved, err
	}
	parent, err := resolveExistingParents(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(path)), nil
}

func cleanRoot(value string) (string, error) {
	if strings.TrimSpace(value) == "" || !filepath.IsAbs(value) {
		return "", ErrUnsafeRoot
	}
	cleaned := filepath.Clean(value)
	if cleaned == string(filepath.Separator) {
		return "", ErrUnsafeRoot
	}
	return cleaned, nil
}

func strictUnder(path, root string) bool {
	path = filepath.Clean(path)
	root = filepath.Clean(root)
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

func overlaps(a, b string) bool {
	return a == b || strictUnder(a, b) || strictUnder(b, a)
}

func ensureParents(root, targetDir string) error {
	if !strictUnder(targetDir, root) && filepath.Clean(targetDir) != filepath.Clean(root) {
		return ErrOutsideRoot
	}
	relative, err := filepath.Rel(root, targetDir)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return ErrOutsideRoot
	}
	if relative == "." {
		return checkDirectory(root)
	}
	current := root
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			if err := os.Mkdir(current, 0o755); err != nil && !os.IsExist(err) {
				return fmt.Errorf("vfs: create parent directory %q: %w", current, err)
			}
			info, err = os.Lstat(current)
		}
		if err != nil {
			return fmt.Errorf("vfs: inspect parent %q: %w", current, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("vfs: unsafe parent directory %q", current)
		}
	}
	return nil
}

func checkDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("vfs: unsafe parent directory %q", path)
	}
	return nil
}
