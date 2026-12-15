package reconcile

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/state"
	"github.com/google/uuid"
)

const (
	stateVersion  = 5
	maxStateBytes = 256 << 20
)

var errInvalidCheckpoint = errors.New("reconcile: invalid crawl checkpoint")
var errStaleState = errors.New("reconcile: stale crawl state")

type phase string

const (
	phaseFolders  phase = "folders"
	phaseFiles    phase = "files"
	phaseConfirm  phase = "confirm"
	phaseSeries   phase = "series"
	phaseGroups   phase = "groups"
	phaseEpisodes phase = "episodes"
	phaseTMDB     phase = "tmdb"
	phaseLayout   phase = "layout"
	phaseReady    phase = "ready"
)

// crawlState is deliberately self-contained. If the plugin process is
// stopped between any two API calls, the next invocation can resume without
// asking Shoko to repeat pages that were already committed here.
type crawlState struct {
	ReseedScope      *string
	TMDBPending      []int
	TMDBShows        map[int]shoko.TMDBShow
	TMDBSeasons      map[int][]shoko.TMDBSeason
	TMDBEpisodes     map[int][]shoko.TMDBEpisode
	TMDBEpisodeXRefs map[int][]shoko.TMDBEpisodeXRef

	revision          string
	canRestoreTMDB    *bool
	ConsecutiveErrors int
	Unlisted          []int
	fileIndex         map[int]int
	SeriesOrderings   map[int]shoko.SeriesOrdering `json:"series_orderings"`
	SeriesTags        map[int][]shoko.Tag          `json:"series_tags"`
	LayoutIndex       int                          `json:"layout_index"`
	LayoutIDs         []int                        `json:"layout_ids"`
	hashes            map[state.Record][32]byte
	Version           int                         `json:"version"`
	Fingerprint       string                      `json:"fingerprint"`
	Phase             phase                       `json:"phase"`
	FolderIDs         []int                       `json:"folder_ids"`
	FolderIndex       int                         `json:"folder_index"`
	ManagedFolders    map[int]shoko.ManagedFolder `json:"managed_folders"`
	NextFilePage      map[int]int                 `json:"next_file_page"`
	// FolderFiles counts the files read from each folder so far.
	FolderFiles map[int]int           `json:"folder_files,omitempty"`
	Files       []shoko.File          `json:"files"`
	SeriesIDs   []int                 `json:"series_ids"`
	SeriesDone  map[int]bool          `json:"series_done"`
	Series      map[int]shoko.Series  `json:"series"`
	GroupIDs    []int                 `json:"group_ids"`
	GroupDone   map[int]bool          `json:"group_done"`
	Groups      map[int]shoko.Group   `json:"groups"`
	GroupSeries map[int][]int         `json:"group_series"`
	EpisodeIDs  []int                 `json:"episode_ids"`
	EpisodeDone map[int]bool          `json:"episode_done"`
	Episodes    map[int]shoko.Episode `json:"episodes"`
	UpdatedAt   time.Time             `json:"updated_at"`
}

// Checkpoints are self-contained and used only while a full crawl is pending.
func loadState(store *state.Store) (*crawlState, error) {
	data, err := store.Crawl()
	if err != nil || data == nil {
		return nil, err
	}
	var c crawlState
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("%w: %v", errInvalidCheckpoint, err)
	}
	if c.Version != stateVersion {
		return nil, errStaleState
	}
	if c.FolderIndex < 0 || c.FolderIndex > len(c.FolderIDs) || c.ManagedFolders == nil || c.NextFilePage == nil ||
		c.SeriesDone == nil || c.Series == nil || c.GroupDone == nil || c.Groups == nil || c.GroupSeries == nil ||
		c.EpisodeDone == nil || c.Episodes == nil || c.SeriesOrderings == nil || c.SeriesTags == nil ||
		c.TMDBShows == nil || c.TMDBSeasons == nil || c.TMDBEpisodes == nil || c.TMDBEpisodeXRefs == nil || c.LayoutIndex < 0 || c.LayoutIndex > len(c.LayoutIDs) {
		return nil, errInvalidCheckpoint
	}
	return &c, nil
}

func saveState(store *state.Store, c *crawlState) error {
	c.Version = stateVersion
	c.UpdatedAt = time.Now().UTC()
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if len(data) > maxStateBytes {
		return errors.New("reconcile: checkpoint exceeds 256 MiB")
	}
	return store.SaveCrawl(data)
}

// Committed snapshots use one record per entity. A live edit only writes
// records whose contents changed. File order is independent of the row keys.
type snapshotHeader struct {
	Version     int
	Fingerprint string
	CommittedAt time.Time
	Folders     map[int]shoko.ManagedFolder
	FileOrder   []int
}

func (h snapshotHeader) compatible(revision, fingerprint string, preview bool) bool {
	return revision != "" && h.Version == stateVersion && (preview || h.Fingerprint == fingerprint)
}

func (c *crawlState) snapshotCommit(full bool, prior, slots state.SlotLedger) (func(*state.Tx) error, error) {
	hashes := make(map[state.Record][32]byte)
	changed := make(map[state.Record][]byte)
	var encodeErr error
	add := func(kind string, id int, value any) {
		if encodeErr != nil {
			return
		}
		data, err := json.Marshal(value)
		if err != nil {
			encodeErr = err
			return
		}
		k := state.Record{Kind: kind, ID: id}
		hash := sha256.Sum256(data)
		if full || hash != c.hashes[k] {
			changed[k] = data
		}
		hashes[k] = hash
	}
	header := snapshotHeader{Version: stateVersion, Fingerprint: c.Fingerprint, Folders: c.ManagedFolders}
	for i, file := range c.Files {
		key := file.ID
		// Two managed folders can list the same file. Keep both occurrences.
		if _, exists := hashes[state.Record{Kind: "file", ID: key}]; exists || key < 1 {
			key = -i - 1
		}
		header.FileOrder = append(header.FileOrder, key)
		add("file", key, file)
	}
	for id, item := range c.TMDBShows {
		add("tmdb_show", id, item)
	}
	for id, item := range c.TMDBSeasons {
		add("tmdb_seasons", id, item)
	}
	for id, item := range c.TMDBEpisodes {
		add("tmdb_episodes", id, item)
	}
	for id, item := range c.TMDBEpisodeXRefs {
		add("tmdb_xrefs", id, item)
	}
	for id, item := range c.Series {
		add("series", id, item)
	}
	for id, item := range c.SeriesOrderings {
		add("ordering", id, item)
	}
	for id, item := range c.SeriesTags {
		add("tags", id, item)
	}
	for id, item := range c.Groups {
		add("group", id, item)
	}
	for id, item := range c.GroupSeries {
		add("members", id, item)
	}
	for id, item := range c.Episodes {
		add("episode", id, item)
	}
	if encodeErr != nil {
		return nil, encodeErr
	}
	var removed []state.Record
	for k := range c.hashes {
		if _, ok := hashes[k]; !ok {
			removed = append(removed, k)
		}
	}
	return func(tx *state.Tx) error {
		header.CommittedAt = time.Now().UTC()
		data, err := json.Marshal(header)
		if err != nil {
			return err
		}
		changed[state.Record{Kind: "header"}] = data
		c.UpdatedAt, c.revision, c.hashes = header.CommittedAt, uuid.NewString(), hashes
		if err := tx.UpdateSlots(prior, slots); err != nil {
			return err
		}
		return tx.SaveSnapshot(c.revision, full, changed, removed)
	}, nil
}

func decodeRecord[T any](dest map[int]T, id int, data []byte) error {
	var item T
	if err := json.Unmarshal(data, &item); err != nil {
		return err
	}
	dest[id] = item
	return nil
}

func (e *Engine) loadSnapshot(preview bool) (*crawlState, error) {
	c := e.newState()
	c.hashes = make(map[state.Record][32]byte)
	files := make(map[int]shoko.File)
	var header snapshotHeader
	revision, err := e.reconciler.Store().ReadSnapshot(func(k state.Record, data []byte) error {
		if k.Kind == "header" {
			return json.Unmarshal(data, &header)
		}
		c.hashes[k] = sha256.Sum256(data)
		switch k.Kind {
		case "tmdb_show":
			return decodeRecord(c.TMDBShows, k.ID, data)
		case "tmdb_seasons":
			return decodeRecord(c.TMDBSeasons, k.ID, data)
		case "tmdb_episodes":
			return decodeRecord(c.TMDBEpisodes, k.ID, data)
		case "tmdb_xrefs":
			return decodeRecord(c.TMDBEpisodeXRefs, k.ID, data)
		case "file":
			return decodeRecord(files, k.ID, data)
		case "series":
			return decodeRecord(c.Series, k.ID, data)
		case "ordering":
			return decodeRecord(c.SeriesOrderings, k.ID, data)
		case "tags":
			return decodeRecord(c.SeriesTags, k.ID, data)
		case "group":
			return decodeRecord(c.Groups, k.ID, data)
		case "members":
			return decodeRecord(c.GroupSeries, k.ID, data)
		case "episode":
			return decodeRecord(c.Episodes, k.ID, data)
		default:
			return fmt.Errorf("reconcile: unknown snapshot record %q", k.Kind)
		}
	})
	if err != nil {
		return nil, fmt.Errorf("reconcile: read snapshot: %w", err)
	}
	if !header.compatible(revision, e.fingerprint, preview) {
		return nil, ErrNoSnapshot
	}
	c.revision, c.UpdatedAt, c.ManagedFolders, c.Phase = revision, header.CommittedAt, header.Folders, phaseReady
	for _, id := range header.FileOrder {
		file, ok := files[id]
		if !ok {
			return nil, fmt.Errorf("reconcile: missing file record %d", id)
		}
		c.Files = append(c.Files, file)
	}
	for id := range c.Series {
		c.SeriesDone[id] = true
	}
	for id := range c.Groups {
		c.GroupDone[id] = true
	}
	for id := range c.Episodes {
		c.EpisodeDone[id] = true
	}
	return c, nil
}
