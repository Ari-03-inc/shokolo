package reconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"sort"
	"sync"
	"time"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/topology"
	"github.com/Ari-03-inc/shokolo/internal/vfs"
)

// ErrNoSnapshot means there is no committed crawl for the current settings to
// apply changes to, so only a full crawl can bring the VFS up to date.
var ErrNoSnapshot = errors.New("reconcile: no snapshot of the last crawl")

// ErrCrawlPending means a full crawl has started but not committed. Changes
// are applied after it commits, since it may already have read the old data.
var ErrCrawlPending = errors.New("reconcile: a full crawl is in progress")

// Changes names what Shoko reported changed since the last commit.
type Changes struct {
	// Files are re-read with their episode links. A file Shoko no longer has,
	// or that is no longer in a mapped managed folder, is dropped.
	Files []int
	// Series are re-read with their episodes and their group.
	Series []int
	// Groups are re-read with their member series, for a renamed group or
	// one whose members changed.
	Groups []int
}

// Empty reports whether there is nothing to apply.
func (c Changes) Empty() bool {
	return len(c.Files) == 0 && len(c.Series) == 0 && len(c.Groups) == 0
}

// Merge adds other's IDs to c, without duplicates.
func (c *Changes) Merge(other Changes) {
	for _, id := range other.Files {
		c.Files = appendUnique(c.Files, id)
	}
	for _, id := range other.Series {
		c.Series = appendUnique(c.Series, id)
	}
	for _, id := range other.Groups {
		c.Groups = appendUnique(c.Groups, id)
	}
}

// SnapshotInfo describes the snapshot of the last committed crawl.
type SnapshotInfo struct {
	Exists bool
	// CommittedAt is when the snapshot was last committed to the VFS.
	CommittedAt time.Time
}

// View is the snapshot of the last commit with the plan built from it. It is
// shared between callers and must not be changed.
type View struct {
	remoteOnce sync.Once
	remoteURLs map[string]string
	Snapshot   shoko.Snapshot
	Plan       topology.Plan
	// CommittedAt is when the snapshot was last committed to the VFS.
	CommittedAt time.Time
}

// View caches a committed snapshot by revision. WAL readers do not have
// to wait for the VFS lock or a pending crawl.
func (e *Engine) View() (*View, error) {
	if e == nil || e.reconciler == nil {
		return nil, errors.New("reconcile: engine is not configured")
	}
	e.viewMu.Lock()
	defer e.viewMu.Unlock()
	revision, err := e.reconciler.Store().Revision()
	if err != nil {
		return nil, err
	}
	if revision == "" {
		return nil, ErrNoSnapshot
	}
	if e.view != nil && e.viewRevision == revision {
		return e.view, nil
	}
	// The snapshot and ledger are separate WAL reads. A concurrent
	// publisher can land between them, so validate the revision before use.
	for range 3 {
		c, err := e.loadSnapshot(false)
		if err != nil {
			return nil, err
		}
		slots, err := e.reconciler.Store().PublishedSlots()
		if err != nil {
			return nil, err
		}
		current, err := e.reconciler.Store().Revision()
		if err != nil {
			return nil, err
		}
		if c.revision != current {
			continue
		}
		snapshot := stateSnapshot(c)
		plan, err := e.plan(snapshot, slots)
		if err != nil {
			return nil, err
		}
		e.view = &View{Snapshot: snapshot, Plan: plan, CommittedAt: c.UpdatedAt}
		e.viewRevision = c.revision
		return e.view, nil
	}
	return nil, errors.New("reconcile: snapshot changed repeatedly while reading season assignments")
}

// rememberView keeps the view of a snapshot that was just written, so it is
// not read back from disk. The caller holds the VFS lock.
func (e *Engine) rememberView(state *crawlState, plan topology.Plan) {
	e.applyState = state
	view := &View{Snapshot: stateSnapshot(state), Plan: plan, CommittedAt: state.UpdatedAt}
	e.viewMu.Lock()
	e.view, e.viewRevision = view, state.revision
	e.viewMu.Unlock()
}

// Snapshot reports whether a snapshot of a committed crawl exists for the
// current settings, and when it was last written.
func (e *Engine) Snapshot(context.Context) (SnapshotInfo, error) {
	view, err := e.View()
	if errors.Is(err, ErrNoSnapshot) {
		return SnapshotInfo{}, nil
	}
	if err != nil {
		return SnapshotInfo{}, err
	}
	return SnapshotInfo{Exists: true, CommittedAt: view.CommittedAt}, nil
}

// SnapshotData returns the Shoko data behind the last commit, which must not
// be changed. It fails with ErrNoSnapshot when there is none for the current
// settings.
func (e *Engine) SnapshotData(context.Context) (shoko.Snapshot, error) {
	view, err := e.View()
	if err != nil {
		return shoko.Snapshot{}, err
	}
	return view.Snapshot, nil
}

// Apply re-reads only what changed from Shoko, updates the snapshot of the
// last crawl, and reconciles the VFS from it. The reconcile compares the whole
// plan with the links on disk, so only links whose path or target changed are
// written and journaled. It fails with ErrNoSnapshot or ErrCrawlPending when a
// full crawl has to run first.
//
// File, series and group lookups run outside the VFS lock. If another
// commit lands meanwhile, the changes are read again on top of it.
func (e *Engine) Apply(ctx context.Context, changes Changes) (Outcome, error) {
	return e.update(ctx, func(state *crawlState) error {
		return e.refresh(ctx, state, changes)
	})
}

// Sweep brings the snapshot up to date without being told what changed, for
// changes Shoko sent no event for or sent while nobody was listening. It
// reads the file list of every mapped folder and re-reads the files that
// differ, then re-reads every group with its series, which covers renamed
// groups and series and seasons that were added, removed or reordered. Like
// Apply, it only touches the links that change. When metadata or artwork is
// enabled, it also checks episode listings for edits that do not affect files.
func (e *Engine) Sweep(ctx context.Context) (Outcome, error) {
	return e.update(ctx, func(state *crawlState) error {
		return e.sweep(ctx, state)
	})
}

// update changes the snapshot with read, which reads Shoko without the VFS
// lock held, and reconciles the VFS from it.
func (e *Engine) update(ctx context.Context, read func(*crawlState) error) (Outcome, error) {
	if e == nil || e.client == nil || e.reconciler == nil {
		return Outcome{}, errors.New("reconcile: engine is not configured")
	}
	if err := e.reconciler.EnsureRoot(); err != nil {
		return Outcome{}, err
	}
	for attempt := 0; attempt < 3; attempt++ {
		var state *crawlState

		err := e.reconciler.WithExclusive(ctx, func(locked *vfs.Reconciler) error {
			var err error
			state, err = e.takeApplicable(ctx, locked)
			return err
		})
		if err != nil {
			return Outcome{}, err
		}
		if err := read(state); err != nil {
			return Outcome{}, err
		}
		var outcome Outcome
		stale := false
		err = e.reconciler.WithExclusive(ctx, func(locked *vfs.Reconciler) error {
			if err := e.checkApplicable(ctx, locked); err != nil {
				return err
			}
			current, err := locked.Store().Revision()
			if err != nil {
				return err
			}
			if current != state.revision {
				stale = true
				return nil
			}
			plan, result, err := e.commit(ctx, locked, state, vfs.ReconcileOptions{TrustUnchanged: true})
			if err != nil {
				return err
			}
			e.rememberView(state, plan)
			outcome = e.progress(state)
			outcome.Complete = true
			outcome.Plan = plan
			outcome.Result = result
			return nil
		})
		if err != nil || !stale {
			return outcome, err
		}
	}
	return Outcome{}, errors.New("reconcile: the snapshot kept changing while changes were applied")
}

// checkApplicable fails when a full crawl has to commit before changes can be
// applied.
func (e *Engine) checkApplicable(ctx context.Context, locked *vfs.Reconciler) error {
	pending, err := locked.Store().Pending(ctx)
	if err != nil {
		return err
	}
	if pending {
		return ErrCrawlPending
	}
	return nil
}

// Hand over the mutable copy under the VFS lock. Another update may commit
// while we fetch from Shoko, so update rechecks the revision before writing.
func (e *Engine) takeApplicable(ctx context.Context, locked *vfs.Reconciler) (*crawlState, error) {
	if err := e.checkApplicable(ctx, locked); err != nil {
		return nil, err
	}
	if state := e.applyState; state != nil {
		e.applyState = nil
		revision, err := locked.Store().Revision()
		if err != nil {
			return nil, err
		}
		if revision == state.revision {
			return state, nil
		}
	}
	return e.loadSnapshot(false)
}

// refresh re-reads the changed files and series, then what they depend on.
func (e *Engine) refresh(ctx context.Context, state *crawlState, changes Changes) error {
	seriesToFetch := make(map[int]struct{})
	for _, id := range changes.Series {
		if id > 0 {
			seriesToFetch[id] = struct{}{}
		}
	}

	files, err := fetchAll(ctx, e.concurrency, positiveIDs(changes.Files), e.client.File)
	if err != nil {
		return err
	}
	if len(files) > 0 {
		byID := make(map[int]shoko.File, len(files))
		for id, file := range files {
			byID[id] = file.value
		}
		kept := state.Files[:0]
		for _, file := range state.Files {
			if _, changed := byID[file.ID]; changed {
				// The old links tell which series lose an episode.
				for id := range fileSeriesIDs(file) {
					seriesToFetch[id] = struct{}{}
				}
				continue
			}
			kept = append(kept, file)
		}
		state.Files = kept
		for _, id := range sortedKeys(files) {
			item := files[id]
			if item.missing || !e.inMappedFolder(item.value) {
				continue
			}
			state.Files = append(state.Files, item.value)
			for seriesID := range fileSeriesIDs(item.value) {
				seriesToFetch[seriesID] = struct{}{}
			}
		}
	}

	return e.refreshGraph(ctx, state, seriesToFetch, changes.Groups)
}

// sweep is the reading half of Sweep.
func (e *Engine) sweep(ctx context.Context, state *crawlState) error {
	listed := make(map[int]shoko.File)
	order := make([]int, 0, len(state.Files))
	for _, folderID := range e.folderIDs {
		files, err := e.client.FilesForManagedFolder(ctx, folderID)
		if err != nil {
			return err
		}
		for _, file := range files {
			if _, seen := listed[file.ID]; !seen {
				order = append(order, file.ID)
			}
			listed[file.ID] = file
		}
	}
	seriesToFetch := make(map[int]struct{})
	touch := func(file shoko.File) {
		for id := range fileSeriesIDs(file) {
			seriesToFetch[id] = struct{}{}
		}
	}
	known := make(map[int]struct{}, len(state.Files))
	var unlisted []int
	for _, file := range state.Files {
		known[file.ID] = struct{}{}
		current, still := listed[file.ID]
		switch {
		case !still:
			unlisted = append(unlisted, file.ID)
			touch(file)
		case !sameFile(file, current):
			touch(file)
			touch(current)
		}
	}
	for _, id := range order {
		if _, old := known[id]; !old || e.localArtwork || e.refreshMetadata {
			touch(listed[id])
		}
	}
	// A list read while Shoko imports can skip a file, as files move between
	// its pages. So a file that is no longer listed is only dropped once Shoko
	// confirms it is gone.
	sort.Ints(unlisted)
	confirmed, err := fetchAll(ctx, e.concurrency, unlisted, e.client.File)
	if err != nil {
		return err
	}
	for _, id := range unlisted {
		if item := confirmed[id]; !item.missing && e.inMappedFolder(item.value) {
			listed[id] = item.value
			order = append(order, id)
			touch(item.value)
		}
	}
	state.Files = make([]shoko.File, 0, len(order))
	for _, id := range order {
		state.Files = append(state.Files, listed[id])
	}
	if err := e.refreshGraph(ctx, state, seriesToFetch, sortedSet(groupSetOf(state))); err != nil {
		return err
	}
	if e.localArtwork || e.refreshMetadata {
		// Every series was already read individually with its episodes.
		return nil
	}
	// A series that no group lists any more has moved to a group the snapshot
	// does not have. Reading the series names that group.
	listedIn := make(map[int]struct{})
	for _, members := range state.GroupSeries {
		for _, id := range members {
			listedIn[id] = struct{}{}
		}
	}
	moved := make(map[int]struct{})
	for _, file := range state.Files {
		for id := range fileSeriesIDs(file) {
			if _, grouped := listedIn[id]; !grouped {
				moved[id] = struct{}{}
			}
		}
	}
	if len(moved) == 0 {
		return nil
	}
	return e.refreshGraph(ctx, state, moved, nil)
}

// sameFile reports whether two reads of a file say the same. They are compared
// as stored, since a file from the snapshot has been through JSON, which does
// not tell an empty list from a missing one.
func sameFile(a, b shoko.File) bool {
	left, leftErr := json.Marshal(a)
	right, rightErr := json.Marshal(b)
	return leftErr == nil && rightErr == nil && bytes.Equal(left, right)
}

// refreshGraph re-reads the given series and groups, then everything they
// depend on that the snapshot does not have or that may have moved: the
// groups the series left and joined, and episodes a file links to that are
// not known yet.
func (e *Engine) refreshGraph(ctx context.Context, state *crawlState, seriesToFetch map[int]struct{}, groups []int) error {
	// Episodes a file links to that the snapshot lacks are fetched one by one,
	// and can name a series that is new to the snapshot.
	layoutIDs := make(map[int]struct{})
	fetchedSeries := make(map[int]bool)
	for round := 0; round < 3; round++ {
		groupsToFetch, err := e.refreshSeries(ctx, state, seriesToFetch, fetchedSeries)
		if err != nil {
			return err
		}
		if round == 0 {
			for _, id := range positiveIDs(groups) {
				groupsToFetch[id] = struct{}{}
			}
		}
		previous := make(map[int][]int)
		for gid := range groupsToFetch {
			previous[gid] = state.GroupSeries[gid]
		}
		if err := e.refreshGroups(ctx, state, groupsToFetch); err != nil {
			return err
		}
		seriesToFetch = make(map[int]struct{})
		for gid := range groupsToFetch {
			// A group-only event may mean a series moved or became restricted.
			// Recheck its parent before treating the old record as ungrouped.
			for _, id := range previous[gid] {
				if !fetchedSeries[id] && !containsID(state.GroupSeries[gid], id) {
					seriesToFetch[id] = struct{}{}
				}
			}
			for _, id := range state.GroupSeries[gid] {
				layoutIDs[id] = struct{}{}
			}
		}
		missing := missingEpisodes(state)
		episodes, err := fetchAll(ctx, e.concurrency, missing, e.client.Episode)
		if err != nil {
			return err
		}
		for _, id := range sortedKeys(episodes) {
			item := episodes[id]
			if item.missing {
				continue
			}
			state.Episodes[id] = item.value
			state.EpisodeDone[id] = true
			parent := item.value.IDs.ParentSeries
			if _, known := state.Series[parent]; parent > 0 && !known && !fetchedSeries[parent] {
				seriesToFetch[parent] = struct{}{}
			}
		}
		if len(seriesToFetch) == 0 {
			break
		}
	}
	state.SeriesIDs = sortedSet(seriesSetOf(state))
	state.GroupIDs = sortedSet(groupSetOf(state))
	for id := range fetchedSeries {
		layoutIDs[id] = struct{}{}
	}
	ids := sortedSet(layoutIDs)
	if err := e.refreshLayouts(ctx, state, ids); err != nil {
		return err
	}
	if e.structureMode == "tmdb" {
		// Retire data for shows that lost their last series link.
		active := make(map[int]bool)
		for _, series := range state.Series {
			if !topology.IsMovie(series) {
				active[series.SingleTMDBShow()] = true
			}
		}
		for id := range state.TMDBShows {
			if !active[id] {
				delete(state.TMDBShows, id)
				delete(state.TMDBSeasons, id)
				delete(state.TMDBEpisodes, id)
				delete(state.TMDBEpisodeXRefs, id)
			}
		}
		return e.refreshTMDB(ctx, state, linkedShows(state, ids))
	}
	return nil
}

// refreshSeries re-reads each series with its episodes and returns the groups
// to re-read: the series' old and new parent groups.
func (e *Engine) refreshSeries(ctx context.Context, state *crawlState, ids map[int]struct{}, fetched map[int]bool) (map[int]struct{}, error) {
	groups := make(map[int]struct{})
	pending := make([]int, 0, len(ids))
	for id := range ids {
		if !fetched[id] {
			pending = append(pending, id)
		}
	}
	sort.Ints(pending)
	type seriesData struct {
		series   shoko.Series
		episodes []shoko.Episode
	}
	results, err := fetchAll(ctx, e.concurrency, pending, func(ctx context.Context, id int) (seriesData, error) {
		series, err := e.client.Series(ctx, id)
		if err != nil {
			return seriesData{}, err
		}
		episodes, err := e.client.Episodes(ctx, id)
		return seriesData{series: series, episodes: episodes}, err
	})
	if err != nil {
		return nil, err
	}
	// Retire old episode data too, including specials that just disappeared.
	for eid, ep := range state.Episodes {
		if _, refreshed := results[ep.IDs.ParentSeries]; refreshed {
			delete(state.Episodes, eid)
			delete(state.EpisodeDone, eid)
		}
	}
	for _, id := range sortedKeys(results) {
		item := results[id]
		fetched[id] = true
		if old, ok := state.Series[id]; ok && old.IDs.ParentGroup > 0 {
			groups[old.IDs.ParentGroup] = struct{}{}
		}
		for groupID, members := range state.GroupSeries {
			if containsID(members, id) {
				groups[groupID] = struct{}{}
			}
		}
		if item.missing {
			delete(state.Series, id)
			delete(state.SeriesDone, id)
			continue
		}
		state.Series[id] = item.value.series
		state.SeriesDone[id] = true
		for _, episode := range item.value.episodes {
			if episode.IDs.ID > 0 {
				state.Episodes[episode.IDs.ID] = episode
				state.EpisodeDone[episode.IDs.ID] = true
			}
		}
		if parent := item.value.series.IDs.ParentGroup; parent > 0 {
			groups[parent] = struct{}{}
		}
	}
	return groups, nil
}

func (e *Engine) refreshGroups(ctx context.Context, state *crawlState, ids map[int]struct{}) error {
	pending := make([]int, 0, len(ids))
	for id := range ids {
		pending = append(pending, id)
	}
	sort.Ints(pending)
	type groupData struct {
		group  shoko.Group
		series []shoko.Series
	}
	results, err := fetchAll(ctx, e.concurrency, pending, func(ctx context.Context, id int) (groupData, error) {
		group, err := e.client.Group(ctx, id)
		if err != nil {
			return groupData{}, err
		}
		series, err := e.client.GroupSeries(ctx, id)
		return groupData{group: group, series: series}, err
	})
	if err != nil {
		return err
	}
	for _, id := range sortedKeys(results) {
		item := results[id]
		if item.missing {
			delete(state.Groups, id)
			delete(state.GroupSeries, id)
			delete(state.GroupDone, id)
			continue
		}
		state.Groups[id] = item.value.group
		state.GroupDone[id] = true
		// Keep Shoko's order for newly allocated seasons, so
		// appendUnique, which sorts, must not be used here.
		members := make([]int, 0, len(item.value.series))
		for _, series := range item.value.series {
			if series.IDs.ID <= 0 {
				continue
			}
			state.Series[series.IDs.ID] = series
			if !containsID(members, series.IDs.ID) {
				members = append(members, series.IDs.ID)
			}
		}
		state.GroupSeries[id] = members
	}
	return nil
}

func (e *Engine) inMappedFolder(file shoko.File) bool {
	for _, location := range file.Locations {
		if _, ok := e.managedFolderMap[location.ManagedFolderID]; ok {
			return true
		}
	}
	return false
}

func fileSeriesIDs(file shoko.File) map[int]struct{} {
	ids := make(map[int]struct{})
	for _, reference := range file.SeriesIDs {
		if reference.SeriesID.ID != nil && *reference.SeriesID.ID > 0 {
			ids[*reference.SeriesID.ID] = struct{}{}
		}
	}
	return ids
}

func missingEpisodes(state *crawlState) []int {
	missing := make(map[int]struct{})
	for _, file := range state.Files {
		for _, reference := range file.SeriesIDs {
			for _, episode := range reference.EpisodeIDs {
				if episode.ID == nil || *episode.ID <= 0 {
					continue
				}
				if _, ok := state.Episodes[*episode.ID]; !ok {
					missing[*episode.ID] = struct{}{}
				}
			}
		}
	}
	return sortedSet(missing)
}

func seriesSetOf(state *crawlState) map[int]struct{} {
	set := make(map[int]struct{}, len(state.Series))
	for id := range state.Series {
		set[id] = struct{}{}
	}
	return set
}

func groupSetOf(state *crawlState) map[int]struct{} {
	set := make(map[int]struct{}, len(state.Groups))
	for id := range state.Groups {
		set[id] = struct{}{}
	}
	return set
}

func stateSnapshot(state *crawlState) shoko.Snapshot {
	return shoko.Snapshot{
		TMDBShows:        maps.Clone(state.TMDBShows),
		TMDBSeasons:      maps.Clone(state.TMDBSeasons),
		TMDBEpisodes:     maps.Clone(state.TMDBEpisodes),
		TMDBEpisodeXRefs: maps.Clone(state.TMDBEpisodeXRefs),
		SeriesTags:       maps.Clone(state.SeriesTags),
		SeriesOrderings:  maps.Clone(state.SeriesOrderings),
		ManagedFolders:   cloneFolders(state.ManagedFolders),
		Files:            append([]shoko.File(nil), state.Files...),
		Series:           cloneSeries(state.Series),
		Groups:           cloneGroups(state.Groups),
		GroupSeries:      cloneGroupSeries(state.GroupSeries),
		Episodes:         cloneEpisodes(state.Episodes),
	}
}

func positiveIDs(ids []int) []int {
	set := make(map[int]struct{}, len(ids))
	for _, id := range ids {
		if id > 0 {
			set[id] = struct{}{}
		}
	}
	return sortedSet(set)
}

func sortedKeys[T any](values map[int]T) []int {
	keys := make([]int, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Ints(keys)
	return keys
}

// fetched is one ID lookup. missing means Shoko answered 404, or 403 for an
// entry the API key's user may not see.
type fetched[T any] struct {
	value   T
	missing bool
}

// fetchAll looks up ids with at most limit requests in flight. A 404 is a
// result, not an error, and so is a 403: Shoko leaves an entry the user may
// not see out of its lists, so the VFS leaves it out too. Any other error
// fails the call, returning completed lookups for checkpointing.
func fetchAll[T any](ctx context.Context, limit int, ids []int, get func(context.Context, int) (T, error)) (map[int]fetched[T], error) {
	results := make(map[int]fetched[T], len(ids))
	if len(ids) == 0 {
		return results, nil
	}
	if limit < 1 {
		limit = 1
	}
	var (
		mu       sync.Mutex
		firstErr error
		wg       sync.WaitGroup
	)
	slots := make(chan struct{}, limit)
	for _, id := range ids {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return results, ctx.Err()
		}
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			defer func() { <-slots }()
			value, err := get(ctx, id)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case shoko.IsNotFound(err) || shoko.IsHidden(err):
				results[id] = fetched[T]{missing: true}
			case err != nil:
				if firstErr == nil {
					firstErr = err
				}
			default:
				results[id] = fetched[T]{value: value}
			}
		}(id)
	}
	wg.Wait()
	return results, firstErr
}

// Plan returns the VFS plan for a snapshot, as a commit would build it.
func (e *Engine) Plan(snapshot shoko.Snapshot) (topology.Plan, error) {
	return e.planWithReseed(snapshot, nil)
}

func (e *Engine) planWithReseed(snapshot shoko.Snapshot, scope *string) (topology.Plan, error) {
	prior, err := e.reconciler.Store().Slots()
	if err != nil {
		return topology.Plan{}, err
	}
	prior, _, err = e.effectivePrior(prior, scope)
	if err != nil {
		return topology.Plan{}, err
	}
	return e.plan(snapshot, prior)
}

func (e *Engine) plan(snapshot shoko.Snapshot, prior topology.SlotLedger) (topology.Plan, error) {
	return topology.Build(snapshot, topology.Policy{
		StructureMode: e.structureMode, TitleLanguage: e.titleLanguage, SeasonOrdering: e.seasonOrdering, MergeSeasons: e.mergeSeasons,
		PriorSlots: prior, IncludeTags: e.includeTags, ExcludeTags: e.excludeTags,
		Mode:             topology.ModeAniDB,
		VFSRoot:          e.reconciler.Root(),
		ManagedFolderMap: e.managedFolderMap,
	})
}
