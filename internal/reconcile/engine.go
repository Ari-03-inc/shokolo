// Package reconcile provides the durable, bounded crawl used by both the
// short scheduled-task lane and Silo's longer scan-source polling lane.
package reconcile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/state"
	"github.com/Ari-03-inc/shokolo/internal/topology"
	"github.com/Ari-03-inc/shokolo/internal/vfs"
)

const (
	shokoPageSize      = 1000
	maxCrawlErrors     = 5
	defaultConcurrency = 8
)

// stateSaveInterval is how often a crawl in progress is written to disk. The
// state holds every file read so far, so writing it after each small batch of
// series made a large library's crawl mostly disk writes. A crawl that is
// stopped loses at most this much work.
var stateSaveInterval = 5 * time.Second

type Engine struct {
	structureMode, seasonOrdering string
	tmdbOrdering, titleLanguage   string
	mergeSeasons                  bool
	client                        *shoko.Client
	reconciler                    *vfs.Reconciler
	managedFolderMap              map[int]string
	folderIDs                     []int
	fingerprint                   string
	concurrency                   int
	includeTags, excludeTags      string
	localArtwork, refreshMetadata bool

	// Views are immutable. The next Apply can take exclusive ownership of
	// the mutable state from the last commit when its revision still matches.
	viewMu       sync.Mutex
	view         *View
	viewRevision string
	applyState   *crawlState
}

// Config contains the already validated runtime objects. The engine never
// writes to Shoko. It updates the configured VFS and local state database.
type Config struct {
	StructureMode, SeasonOrdering string
	TMDBOrdering, TitleLanguage   string
	MergeSeasons                  bool
	Client                        *shoko.Client
	Reconciler                    *vfs.Reconciler
	ManagedFolderMap              map[int]string
	Concurrency                   int
	IncludeTags, ExcludeTags      string
	LocalArtwork, RefreshMetadata bool
}

type Outcome struct {
	Complete        bool
	Phase           string
	FilesFetched    int
	SeriesFetched   int
	EpisodesFetched int
	Plan            topology.Plan
	Result          vfs.Result
}

func New(cfg Config) (*Engine, error) {
	if cfg.Client == nil || cfg.Reconciler == nil {
		return nil, errors.New("reconcile: client and reconciler are required")
	}
	if len(cfg.ManagedFolderMap) == 0 {
		return nil, errors.New("reconcile: managed-folder map is required")
	}
	folderIDs := make([]int, 0, len(cfg.ManagedFolderMap))
	for id := range cfg.ManagedFolderMap {
		if id < 1 {
			return nil, fmt.Errorf("reconcile: invalid managed-folder ID %d", id)
		}
		folderIDs = append(folderIDs, id)
	}
	sort.Ints(folderIDs)
	concurrency := cfg.Concurrency
	if concurrency < 1 {
		concurrency = defaultConcurrency
	}
	if err := topology.ValidateStructure(cfg.StructureMode, cfg.SeasonOrdering); err != nil {
		return nil, err
	}
	fingerprintData, err := json.Marshal(struct {
		StructureMode, SeasonOrdering string
		TMDBOrdering, TitleLanguage   string
		MergeSeasons                  bool
		IncludeTags, ExcludeTags      string
		Root                          string         `json:"root"`
		Mapping                       map[int]string `json:"mapping"`
	}{
		StructureMode: cfg.StructureMode, TMDBOrdering: cfg.TMDBOrdering, TitleLanguage: cfg.TitleLanguage,
		SeasonOrdering: cfg.SeasonOrdering, MergeSeasons: cfg.MergeSeasons,
		IncludeTags: cfg.IncludeTags, ExcludeTags: cfg.ExcludeTags,
		Root: cfg.Reconciler.Root(), Mapping: cfg.ManagedFolderMap,
	})
	if err != nil {
		return nil, fmt.Errorf("reconcile: fingerprint config: %w", err)
	}
	digest := sha256.Sum256(fingerprintData)
	return &Engine{
		structureMode: cfg.StructureMode, tmdbOrdering: cfg.TMDBOrdering, titleLanguage: cfg.TitleLanguage,
		seasonOrdering: cfg.SeasonOrdering, mergeSeasons: cfg.MergeSeasons,
		client:           cfg.Client,
		localArtwork:     cfg.LocalArtwork,
		refreshMetadata:  cfg.RefreshMetadata,
		includeTags:      cfg.IncludeTags,
		excludeTags:      cfg.ExcludeTags,
		reconciler:       cfg.Reconciler,
		managedFolderMap: cloneMap(cfg.ManagedFolderMap),
		folderIDs:        folderIDs,
		fingerprint:      hex.EncodeToString(digest[:]),
		concurrency:      concurrency,
	}, nil
}

// Pending reports whether a crawl has been started but not yet committed.
func (e *Engine) Pending(ctx context.Context) (bool, error) {
	if e == nil || e.reconciler == nil {
		return false, errors.New("reconcile: engine is not configured")
	}
	return e.reconciler.Store().Pending(ctx)
}

// Step advances a crawl until it commits a reconciliation or the supplied
// budget expires. A budget expiry is a successful incomplete outcome: state
// remains on disk for the next scheduled task or PollChanges call. A zero
// budget means run until completion (the bootstrap command uses this mode).
func (e *Engine) Step(ctx context.Context, budget time.Duration) (Outcome, error) {
	return e.StepWith(ctx, budget, false)
}

// StepWith scopes the deletion override to this invocation and its explicit continuations.
func (e *Engine) StepWith(ctx context.Context, budget time.Duration, forceMassDelete bool) (Outcome, error) {
	return e.StepWithReseed(ctx, budget, forceMassDelete, nil)
}

// A non-nil scope survives budget boundaries in the checkpoint. An empty
// scope explicitly requests all pins. The ledger stays intact until commit.
func (e *Engine) StepWithReseed(ctx context.Context, budget time.Duration, forceMassDelete bool, scope *string) (Outcome, error) {
	if e == nil || e.client == nil || e.reconciler == nil {
		return Outcome{}, errors.New("reconcile: engine is not configured")
	}
	if err := ctx.Err(); err != nil {
		return Outcome{}, err
	}
	stepCtx := ctx
	var cancel context.CancelFunc
	if budget > 0 {
		stepCtx, cancel = context.WithTimeout(ctx, budget)
		defer cancel()
	}
	var outcome Outcome
	err := e.reconciler.WithExclusive(stepCtx, func(locked *vfs.Reconciler) error {
		if err := locked.EnsureRoot(); err != nil {
			return err
		}
		state, err := loadState(locked.Store())
		if errors.Is(err, errInvalidCheckpoint) {
			return errors.Join(err, locked.Store().ClearCrawl())
		}
		if errors.Is(err, errStaleState) {
			state = nil
			err = nil
		}
		if err != nil {
			return err
		}
		fresh := state == nil || state.Fingerprint != e.fingerprint
		if fresh {
			state = e.newState()
		}
		if scope != nil {
			if state.ReseedScope != nil && *scope != *state.ReseedScope {
				return ErrCrawlPending
			}
			state.ReseedScope = scope
		}
		if fresh || scope != nil {
			if err := saveState(locked.Store(), state); err != nil {
				return err
			}
		}

		lastSave, dirty := time.Now(), false
		persist := func() error {
			if !dirty {
				return nil
			}
			if err := saveState(locked.Store(), state); err != nil {
				return err
			}
			lastSave, dirty = time.Now(), false
			return nil
		}
		for {
			if stepCtx.Err() != nil {
				outcome = e.progress(state)
				return persist()
			}
			if state.Phase == phaseReady {
				// Do not begin a large filesystem commit or local artwork sync
				// inside Silo's ~10s scheduled-task RPC budget. The background
				// crawl worker uses a longer step budget with no host RPC
				// deadline and completes the commit cleanly.
				if deadline, ok := stepCtx.Deadline(); ok {
					heavy := budget > 0 && budget <= 10*time.Second && (len(state.Files) > 100 || (e.localArtwork && len(state.Series) > 5))
					if heavy || time.Until(deadline) < 1500*time.Millisecond {
						outcome = e.progress(state)
						return persist()
					}
				}
				// The commit runs to the end on the caller's context, not the
				// step's: it can take minutes on a slow share, and work
				// after the links, such as the theme sync, stops at a
				// deadline, which would leave it undone every time.
				plan, result, err := e.commit(ctx, locked, state, vfs.ReconcileOptions{ForceMassDelete: forceMassDelete})
				if err != nil {
					if isBudgetExpiry(stepCtx, ctx, err) {
						outcome = e.progress(state)
						return nil
					}
					// Drop the checkpoint so the next run re-crawls current data
					// instead of re-committing the same failed plan on every poll.
					if clearErr := locked.Store().ClearCrawl(); clearErr != nil {
						return errors.Join(err, clearErr)
					}
					return err
				}
				e.rememberView(state, plan)
				outcome = e.progress(state)
				outcome.Complete = true
				outcome.Plan = plan
				outcome.Result = result
				return nil
			}
			before := state.Phase
			err := e.fetch(stepCtx, state)
			// A failed batch still records the lookups in it that succeeded.
			dirty = true
			if err != nil {
				if isBudgetExpiry(stepCtx, ctx, err) {
					outcome = e.progress(state)
					return persist()
				}
				if ctx.Err() == nil {
					state.ConsecutiveErrors++
					if state.ConsecutiveErrors >= maxCrawlErrors {
						return errors.Join(fmt.Errorf("reconcile: discarded stalled %s checkpoint after %d failures: %v", state.Phase, maxCrawlErrors, err), locked.Store().ClearCrawl())
					}
				}
				return errors.Join(err, persist())
			}
			state.ConsecutiveErrors = 0
			// Checkpoint each phase transition, including a deferred commit.
			if state.Phase != before || time.Since(lastSave) >= stateSaveInterval {
				if err := persist(); err != nil {
					return err
				}
			}
		}
	})
	if err != nil {
		if scope == nil && isBudgetExpiry(stepCtx, ctx, err) {
			return outcome, nil
		}
		return outcome, err
	}
	return outcome, nil
}

// Preview runs the same crawl in memory, without writing a checkpoint or slots.
func (e *Engine) Preview(ctx context.Context) (topology.Plan, error) {
	return e.PreviewWithReseed(ctx, nil)
}

func (e *Engine) PreviewWithReseed(ctx context.Context, scope *string) (topology.Plan, error) {
	snapshot, err := e.previewSnapshot(ctx)
	if err != nil {
		return topology.Plan{}, err
	}
	return e.planWithReseed(snapshot, scope)
}

func (e *Engine) previewSnapshot(ctx context.Context) (shoko.Snapshot, error) {
	c := e.newState()
	for c.Phase != phaseReady {
		if err := ctx.Err(); err != nil {
			return shoko.Snapshot{}, err
		}
		if err := e.fetch(ctx, c); err != nil {
			return shoko.Snapshot{}, err
		}
	}
	return stateSnapshot(c), nil
}

func (e *Engine) fetch(ctx context.Context, c *crawlState) error {
	switch c.Phase {
	case phaseFolders:
		return e.fetchFolders(ctx, c)
	case phaseFiles:
		return e.fetchFilePage(ctx, c)
	case phaseConfirm:
		return e.confirmFiles(ctx, c)
	case phaseSeries:
		return e.fetchSeries(ctx, c)
	case phaseGroups:
		return e.fetchGroups(ctx, c)
	case phaseEpisodes:
		return e.fetchEpisodes(ctx, c)
	case phaseTMDB:
		if len(c.TMDBPending) == 0 {
			c.Phase = phaseReady
			return nil
		}
		n := min(e.concurrency, len(c.TMDBPending))
		if err := e.refreshTMDB(ctx, c, c.TMDBPending[:n]); err != nil {
			// Retry only unfinished shows, even if the budget expired mid-batch.
			pending := c.TMDBPending[:0]
			for _, id := range c.TMDBPending {
				if _, done := c.TMDBShows[id]; !done {
					pending = append(pending, id)
				}
			}
			c.TMDBPending = pending
			return err
		}
		c.TMDBPending = c.TMDBPending[n:]
		return nil
	case phaseLayout:
		if c.LayoutIndex == len(c.LayoutIDs) {
			c.Phase = phaseReady
			if e.structureMode == "tmdb" {
				c.TMDBPending = linkedShows(c, c.LayoutIDs)
				c.Phase = phaseTMDB
			}
			return nil
		}
		end := min(c.LayoutIndex+e.concurrency, len(c.LayoutIDs))
		if err := e.refreshLayouts(ctx, c, c.LayoutIDs[c.LayoutIndex:end]); err != nil {
			return err
		}
		c.LayoutIndex = end
		return nil
	default:
		return fmt.Errorf("reconcile: unsupported crawl phase %q", c.Phase)
	}
}

func (e *Engine) newState() *crawlState {
	nextPages := make(map[int]int, len(e.folderIDs))
	for _, id := range e.folderIDs {
		nextPages[id] = 1
	}
	return &crawlState{
		TMDBShows:        make(map[int]shoko.TMDBShow),
		TMDBSeasons:      make(map[int][]shoko.TMDBSeason),
		TMDBEpisodes:     make(map[int][]shoko.TMDBEpisode),
		TMDBEpisodeXRefs: make(map[int][]shoko.TMDBEpisodeXRef),
		Version:          stateVersion,
		Fingerprint:      e.fingerprint,
		Phase:            phaseFolders,
		FolderIDs:        append([]int(nil), e.folderIDs...),
		ManagedFolders:   make(map[int]shoko.ManagedFolder),
		NextFilePage:     nextPages,
		Files:            make([]shoko.File, 0),
		SeriesOrderings:  make(map[int]shoko.SeriesOrdering),
		SeriesTags:       make(map[int][]shoko.Tag),
		SeriesDone:       make(map[int]bool),
		Series:           make(map[int]shoko.Series),
		GroupDone:        make(map[int]bool),
		Groups:           make(map[int]shoko.Group),
		GroupSeries:      make(map[int][]int),
		EpisodeDone:      make(map[int]bool),
		Episodes:         make(map[int]shoko.Episode),
	}
}

func (e *Engine) fetchFolders(ctx context.Context, state *crawlState) error {
	folders, err := e.client.ManagedFolders(ctx)
	if err != nil {
		return err
	}
	byID := make(map[int]shoko.ManagedFolder, len(folders))
	for _, folder := range folders {
		byID[folder.ID] = folder
	}
	for _, id := range e.folderIDs {
		folder, ok := byID[id]
		if !ok {
			return fmt.Errorf("reconcile: configured managed folder %d was not returned by Shoko", id)
		}
		state.ManagedFolders[id] = folder
	}
	state.Phase = phaseFiles
	state.FolderIndex = 0
	return nil
}

func (e *Engine) fetchFilePage(ctx context.Context, state *crawlState) error {
	if state.fileIndex == nil {
		state.fileIndex = make(map[int]int, len(state.Files))
		for i, file := range state.Files {
			state.fileIndex[file.ID] = i
		}
	}
	if state.FolderIndex >= len(state.FolderIDs) {
		ids, err := e.reconciler.Store().SnapshotIDs("file")
		if err != nil {
			return err
		}
		for _, id := range ids {
			if _, ok := state.fileIndex[id]; !ok {
				state.Unlisted = append(state.Unlisted, id)
			}
		}
		state.fileIndex = nil
		state.Phase = phaseConfirm
		return nil
	}
	folderID := state.FolderIDs[state.FolderIndex]
	page := state.NextFilePage[folderID]
	if page < 1 {
		page = 1
	}
	files, total, err := e.client.FilesForManagedFolderPage(ctx, folderID, page)
	if err != nil {
		return err
	}
	if len(files) == 0 && state.FolderFiles[folderID] < total {
		return fmt.Errorf("reconcile: empty page %d in folder %d after %d of %d files", page, folderID, state.FolderFiles[folderID], total)
	}
	for _, file := range files {
		if i, seen := state.fileIndex[file.ID]; seen {
			state.Files[i] = file
			continue
		}
		state.fileIndex[file.ID] = len(state.Files)
		state.Files = append(state.Files, file)
	}
	if state.FolderFiles == nil {
		state.FolderFiles = make(map[int]int)
	}
	state.FolderFiles[folderID] += len(files)
	// Shoko's total decides when a folder is done. A short page only ends it
	// when there is no total, since a server may cap pages below the size
	// asked for.
	done := len(files) == 0
	if total > 0 {
		done = done || state.FolderFiles[folderID] >= total
	} else {
		done = done || len(files) < shokoPageSize
	}
	if done {
		state.FolderIndex++
		state.NextFilePage[folderID] = 0
	} else {
		state.NextFilePage[folderID] = page + 1
	}
	return nil
}

// Imports can move files between pages. Confirm omissions in resumable batches.
func (e *Engine) confirmFiles(ctx context.Context, c *crawlState) error {
	if len(c.Unlisted) == 0 {
		e.prepareGraph(c)
		return nil
	}
	ids := c.Unlisted[:min(e.concurrency, len(c.Unlisted))]
	files, err := fetchAll(ctx, e.concurrency, ids, e.client.File)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if f := files[id]; !f.missing && e.inMappedFolder(f.value) {
			c.Files = append(c.Files, f.value)
		}
	}
	c.Unlisted = c.Unlisted[len(ids):]
	return nil
}

func (e *Engine) prepareGraph(state *crawlState) {
	seriesSet := make(map[int]struct{})
	episodeSet := make(map[int]struct{})
	for _, file := range state.Files {
		for _, reference := range file.SeriesIDs {
			if reference.SeriesID.ID != nil && *reference.SeriesID.ID > 0 {
				seriesSet[*reference.SeriesID.ID] = struct{}{}
			}
			for _, episodeReference := range reference.EpisodeIDs {
				if episodeReference.ID != nil && *episodeReference.ID > 0 {
					episodeSet[*episodeReference.ID] = struct{}{}
				}
			}
		}
	}
	state.SeriesIDs = sortedSet(seriesSet)
	state.EpisodeIDs = sortedSet(episodeSet)
	state.SeriesDone = make(map[int]bool, len(state.SeriesIDs))
	state.EpisodeDone = make(map[int]bool, len(state.EpisodeIDs))
	state.Phase = phaseSeries
}

type seriesFetch struct {
	id       int
	series   shoko.Series
	episodes []shoko.Episode
	err      error
}

func (e *Engine) fetchSeries(ctx context.Context, state *crawlState) error {
	pending := make([]int, 0)
	for _, id := range state.SeriesIDs {
		if !state.SeriesDone[id] {
			pending = append(pending, id)
		}
	}
	if len(pending) == 0 {
		e.prepareGroups(state)
		state.Phase = phaseGroups
		return nil
	}
	results := e.fetchSeriesBatch(ctx, pending)
	var firstErr error
	for _, item := range results {
		if shoko.IsNotFound(item.err) || shoko.IsHidden(item.err) {
			state.SeriesDone[item.id] = true
			continue
		}
		if item.err != nil {
			if firstErr == nil {
				firstErr = item.err
			}
			continue
		}
		state.Series[item.id] = item.series
		state.SeriesDone[item.id] = true
		for _, episode := range item.episodes {
			if episode.IDs.ID > 0 {
				state.Episodes[episode.IDs.ID] = episode
				state.EpisodeDone[episode.IDs.ID] = true
			}
		}
	}
	if firstErr != nil {
		return firstErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

type groupFetch struct {
	id     int
	group  shoko.Group
	series []shoko.Series
	err    error
}

func (e *Engine) prepareGroups(state *crawlState) {
	groupSet := make(map[int]struct{}, len(state.GroupIDs))
	for _, id := range state.GroupIDs {
		if id > 0 {
			groupSet[id] = struct{}{}
		}
	}
	for _, seriesID := range state.SeriesIDs {
		series, ok := state.Series[seriesID]
		if !ok || series.IDs.ParentGroup <= 0 {
			continue
		}
		groupSet[series.IDs.ParentGroup] = struct{}{}
	}
	state.GroupIDs = sortedSet(groupSet)
	if state.GroupDone == nil {
		state.GroupDone = make(map[int]bool, len(state.GroupIDs))
	}
	for _, id := range state.GroupIDs {
		if _, ok := state.GroupDone[id]; !ok {
			state.GroupDone[id] = false
		}
	}
}

func (e *Engine) fetchGroups(ctx context.Context, state *crawlState) error {
	pending := make([]int, 0)
	for _, id := range state.GroupIDs {
		if !state.GroupDone[id] {
			pending = append(pending, id)
		}
	}
	if len(pending) == 0 {
		for _, id := range state.EpisodeIDs {
			if _, ok := state.Episodes[id]; ok {
				state.EpisodeDone[id] = true
			}
		}
		state.Phase = phaseEpisodes
		return nil
	}
	results := e.fetchGroupBatch(ctx, pending)
	var firstErr error
	for _, item := range results {
		if shoko.IsNotFound(item.err) || shoko.IsHidden(item.err) {
			state.GroupDone[item.id] = true
			continue
		}
		if item.err != nil {
			if firstErr == nil {
				firstErr = item.err
			}
			continue
		}
		state.Groups[item.id] = item.group
		// Shoko order seeds new seasons. Existing assignments take precedence.
		memberIDs := make([]int, 0, len(item.series))
		for _, series := range item.series {
			if _, visible := state.Series[series.IDs.ID]; series.IDs.ID <= 0 || (state.SeriesDone[series.IDs.ID] && !visible) {
				continue
			}
			state.Series[series.IDs.ID] = series
			if !containsID(memberIDs, series.IDs.ID) {
				memberIDs = append(memberIDs, series.IDs.ID)
			}
		}
		state.GroupSeries[item.id] = memberIDs
		state.GroupDone[item.id] = true
	}
	if firstErr != nil {
		return firstErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func (e *Engine) fetchGroupBatch(ctx context.Context, ids []int) []groupFetch {
	if len(ids) > e.concurrency {
		ids = ids[:e.concurrency]
	}
	results := make(chan groupFetch, len(ids))
	for _, id := range ids {
		go func(id int) {
			group, err := e.client.Group(ctx, id)
			if err == nil {
				var series []shoko.Series
				series, err = e.client.GroupSeries(ctx, id)
				results <- groupFetch{id: id, group: group, series: series, err: err}
				return
			}
			results <- groupFetch{id: id, err: err}
		}(id)
	}
	resultList := make([]groupFetch, 0, len(ids))
	for range ids {
		resultList = append(resultList, <-results)
	}
	sort.Slice(resultList, func(i, j int) bool { return resultList[i].id < resultList[j].id })
	return resultList
}

func (e *Engine) fetchSeriesBatch(ctx context.Context, ids []int) []seriesFetch {
	if len(ids) > e.concurrency {
		ids = ids[:e.concurrency]
	}
	results := make(chan seriesFetch, len(ids))
	for _, id := range ids {
		go func(id int) {
			series, err := e.client.Series(ctx, id)
			if err == nil {
				var episodes []shoko.Episode
				episodes, err = e.client.Episodes(ctx, id)
				results <- seriesFetch{id: id, series: series, episodes: episodes, err: err}
				return
			}
			results <- seriesFetch{id: id, err: err}
		}(id)
	}
	resultList := make([]seriesFetch, 0, len(ids))
	for range ids {
		resultList = append(resultList, <-results)
	}
	sort.Slice(resultList, func(i, j int) bool { return resultList[i].id < resultList[j].id })
	return resultList
}

type episodeFetch struct {
	id      int
	episode shoko.Episode
	err     error
}

func (e *Engine) fetchEpisodes(ctx context.Context, state *crawlState) error {
	pending := make([]int, 0)
	for _, id := range state.EpisodeIDs {
		if !state.EpisodeDone[id] {
			pending = append(pending, id)
		}
	}
	if len(pending) == 0 {
		state.LayoutIDs = sortedKeys(state.Series)
		state.Phase = phaseLayout
		return nil
	}
	if len(pending) > e.concurrency {
		pending = pending[:e.concurrency]
	}
	results := make(chan episodeFetch, len(pending))
	for _, id := range pending {
		go func(id int) {
			episode, err := e.client.Episode(ctx, id)
			results <- episodeFetch{id: id, episode: episode, err: err}
		}(id)
	}
	resultList := make([]episodeFetch, 0, len(pending))
	for range pending {
		resultList = append(resultList, <-results)
	}
	sort.Slice(resultList, func(i, j int) bool { return resultList[i].id < resultList[j].id })
	var firstErr error
	for _, item := range resultList {
		if shoko.IsNotFound(item.err) || shoko.IsHidden(item.err) {
			state.EpisodeDone[item.id] = true
			continue
		}
		if item.err != nil {
			if firstErr == nil {
				firstErr = item.err
			}
			continue
		}
		state.Episodes[item.id] = item.episode
		state.EpisodeDone[item.id] = true
		parent := item.episode.IDs.ParentSeries
		if parent > 0 && !containsID(state.SeriesIDs, parent) {
			state.SeriesIDs = appendUnique(state.SeriesIDs, parent)
			state.SeriesDone[parent] = false
			state.Phase = phaseSeries
		}
	}
	if firstErr != nil {
		return firstErr
	}
	// Stay in this phase while episodes remain; the empty-pending check above
	// advances to phaseLayout once every batch has been fetched.
	return ctx.Err()
}

// commit plans the VFS from state and reconciles it. A full commit checks
// every link and syncs every theme folder; an incremental one, for changes
// Shoko reported, checks only links that change and syncs themes only in the
// show and season folders they are in.
func (e *Engine) commit(ctx context.Context, locked *vfs.Reconciler, state *crawlState, opts vfs.ReconcileOptions) (topology.Plan, vfs.Result, error) {
	incremental := opts.TrustUnchanged
	prior, err := locked.Store().Slots()
	if err != nil {
		return topology.Plan{}, vfs.Result{}, err
	}
	snapshot := stateSnapshot(state)
	effectivePrior, migrate, err := e.effectivePrior(prior, state.ReseedScope)
	if err != nil {
		return topology.Plan{}, vfs.Result{}, err
	}
	plan, err := e.plan(snapshot, effectivePrior)
	if err != nil {
		return topology.Plan{}, vfs.Result{}, err
	}
	// Migrating TMDB pins should leave unrelated, inactive libraries
	// exactly as they were, including their tombstone flags.
	if migrate || state.ReseedScope != nil {
		for k, slot := range effectivePrior {
			if _, active := plan.Layouts[k.Scope]; !active {
				plan.Slots[k] = slot
			}
		}
	}
	publish, err := state.snapshotCommit(!incremental, prior, plan.Slots)
	if err != nil {
		return plan, vfs.Result{}, err
	}
	opts.Commit = publish
	if migrate {
		opts.Commit = publishLayoutVersion(publish)
	}
	if e.localArtwork || e.refreshMetadata {
		if err := e.prepareMetadata(ctx, snapshot, &plan, &opts); err != nil {
			return plan, vfs.Result{}, err
		}
	}
	result, err := locked.ReconcileLockedWith(ctx, plan, false, opts)
	if err != nil {
		return plan, result, err
	}
	state.ReseedScope = nil
	if afterReconcileHook != nil {
		afterReconcileHook()
	}
	// Full crawls also detach recorded legacy hardlinks when sync is off.
	if incremental && !locked.ThemeSyncEnabled() {
		return plan, result, nil
	}
	var only map[string]bool
	if incremental {
		only = changedFolders(result)
	}
	// Theme songs follow the new links. A theme problem never fails the
	// reconcile itself; it is reported with the result.
	themes, err := locked.SyncThemesLockedIn(ctx, &plan.ThemePairs, only)
	if err != nil {
		themes.Failures = append(themes.Failures, vfs.Failure{Reason: "theme sync: " + err.Error()})
	}
	if locked.ThemeSyncEnabled() || themes.Linked > 0 || len(themes.Failures) > 0 {
		result.Themes = &themes
	}
	return plan, result, nil
}

// afterReconcileHook lets tests act between a commit's reconcile and its theme
// sync.
var afterReconcileHook func()

// changedFolders returns the show and season folders of the links a
// reconcile created, updated or removed, as theme pairs name them.
func changedFolders(result vfs.Result) map[string]bool {
	folders := make(map[string]bool)
	for _, action := range result.Actions {
		if action.Kind == "unchanged" {
			continue
		}
		dir := filepath.ToSlash(filepath.Dir(action.LogicalPath))
		for dir != "." && dir != "/" && dir != "" {
			folders[dir] = true
			dir = path.Dir(dir)
		}
	}
	return folders
}

func (e *Engine) progress(state *crawlState) Outcome {
	return Outcome{
		Complete:        false,
		Phase:           string(state.Phase),
		FilesFetched:    len(state.Files),
		SeriesFetched:   countDone(state.SeriesDone),
		EpisodesFetched: countDone(state.EpisodeDone),
	}
}

func isBudgetExpiry(stepCtx, parent context.Context, err error) bool {
	if err == nil || stepCtx.Err() == nil || parent.Err() != nil {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

func sortedSet(values map[int]struct{}) []int {
	result := make([]int, 0, len(values))
	for id := range values {
		result = append(result, id)
	}
	sort.Ints(result)
	return result
}

func appendUnique(values []int, value int) []int {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	values = append(values, value)
	sort.Ints(values)
	return values
}
func containsID(values []int, value int) bool {
	for _, existing := range values {
		if existing == value {
			return true
		}
	}
	return false
}

func countDone(values map[int]bool) int {
	count := 0
	for _, done := range values {
		if done {
			count++
		}
	}
	return count
}

func cloneMap(values map[int]string) map[int]string {
	result := make(map[int]string, len(values))
	for key, value := range values {
		result[key] = value
	}
	return result
}

func cloneFolders(values map[int]shoko.ManagedFolder) map[int]shoko.ManagedFolder {
	result := make(map[int]shoko.ManagedFolder, len(values))
	for key, value := range values {
		result[key] = value
	}
	return result
}

func cloneSeries(values map[int]shoko.Series) map[int]shoko.Series {
	result := make(map[int]shoko.Series, len(values))
	for key, value := range values {
		result[key] = value
	}
	return result
}
func cloneGroups(values map[int]shoko.Group) map[int]shoko.Group {
	result := make(map[int]shoko.Group, len(values))
	for key, value := range values {
		result[key] = value
	}
	return result
}

func cloneGroupSeries(values map[int][]int) map[int][]int {
	result := make(map[int][]int, len(values))
	for key, value := range values {
		result[key] = append([]int(nil), value...)
	}
	return result
}

func cloneEpisodes(values map[int]shoko.Episode) map[int]shoko.Episode {
	result := make(map[int]shoko.Episode, len(values))
	for key, value := range values {
		result[key] = value
	}
	return result
}

const layoutVersionKey = "tmdb_layout_version"

func ValidReseedScope(scope string) bool {
	if scope == "" {
		return true
	}
	kind, id, ok := strings.Cut(scope, ":")
	if !ok || (kind != "tmdb" && kind != "group" && kind != "series") {
		return false
	}
	n, err := strconv.Atoi(id)
	return id == "" || (err == nil && n > 0 && strconv.Itoa(n) == id)
}

// Compare against the full ledger at publication, even when planning from
// fewer pins. UpdateSlots then removes retired keys in the same transaction.
func (e *Engine) effectivePrior(prior state.SlotLedger, scope *string) (state.SlotLedger, bool, error) {
	migrate := false
	if e.structureMode == "tmdb" {
		var version string
		if _, err := e.reconciler.Store().Get(layoutVersionKey, &version); err != nil {
			return nil, false, err
		}
		n, _ := strconv.Atoi(version)
		migrate = n < 2
	}
	if !migrate && scope == nil {
		return prior, false, nil
	}
	filtered := maps.Clone(prior)
	maps.DeleteFunc(filtered, func(k state.SlotKey, _ state.Slot) bool {
		if migrate && strings.HasPrefix(k.Scope, "tmdb:") {
			return true
		}
		return scope != nil && (*scope == "" || k.Scope == *scope || (strings.HasSuffix(*scope, ":") && strings.HasPrefix(k.Scope, *scope)))
	})
	return filtered, migrate, nil
}

func publishLayoutVersion(publish func(*state.Tx) error) func(*state.Tx) error {
	return func(tx *state.Tx) error {
		if err := publish(tx); err != nil {
			return err
		}
		return tx.Put(layoutVersionKey, "2")
	}
}
