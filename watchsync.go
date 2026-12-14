package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Ari-03-inc/shokolo/internal/identity"
	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/silocatalog"
	"github.com/Ari-03-inc/shokolo/internal/topology"
	"github.com/Ari-03-inc/shokolo/internal/vfs"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// watchSyncCapability is the id of the manifest's watch_sync_provider.v1
// capability.
const watchSyncCapability = "shokolo"

// Keys of the Silo settings collected when a profile connects. The host sends
// them only with the API-key exchange, so they are kept in the connection's
// encrypted credential.
const (
	siloBaseURLKey   = "silo.base_url"
	siloAPIKeyKey    = "silo.api_key"
	siloProfileIDKey = "silo.profile_id"
)

// watchSyncServer marks episodes watched in Shoko when a profile finishes
// playing them in Silo or when Silo exports the profile's watch history, and,
// when the connection turns it on, lists the
// episodes the Shoko user watched for Silo to import. Each profile connects
// its own Shoko API key, so both act for that profile's Shoko user. Silo's
// watch events name only the Silo item, so the plugin asks Silo, as that
// profile, for the item's files and resolves their episodes using the VFS
// markers and the committed plan.
type watchSyncServer struct {
	pluginv1.UnimplementedWatchSyncProviderServer

	runtime *runtimeServer
	// httpClient sends the Shoko and Silo requests. Nil uses each client's
	// default.
	httpClient *http.Client
}

func (s *watchSyncServer) ExchangeAPIKey(ctx context.Context, req *pluginv1.WatchSyncExchangeAPIKeyRequest) (*pluginv1.WatchSyncCredentialResponse, error) {
	if req.GetCapabilityId() != watchSyncCapability {
		return &pluginv1.WatchSyncCredentialResponse{Fault: invalidRequestFault("unknown watch sync capability")}, nil
	}
	apiKey := strings.TrimSpace(req.GetApiKey())
	if apiKey == "" {
		return &pluginv1.WatchSyncCredentialResponse{Fault: invalidRequestFault("a Shoko API key is required")}, nil
	}
	config := req.GetProviderConfig()
	silo := silocatalog.Config{
		BaseURL:   strings.TrimSpace(config.GetValues()[siloBaseURLKey]),
		APIKey:    strings.TrimSpace(config.GetSecretValues()[siloAPIKeyKey]),
		ProfileID: strings.TrimSpace(config.GetValues()[siloProfileIDKey]),
	}
	// The form takes the profile's name or ID; the connection keeps the ID.
	profileID, err := silocatalog.NewClient(silo, s.httpClient).ResolveProfile(ctx)
	if err != nil {
		return &pluginv1.WatchSyncCredentialResponse{Fault: siloFault(err)}, nil
	}
	silo.ProfileID = profileID
	client, fault := s.shokoClient(apiKey)
	if fault != nil {
		return &pluginv1.WatchSyncCredentialResponse{Fault: fault}, nil
	}
	user, err := client.CurrentUser(ctx)
	if err != nil {
		return &pluginv1.WatchSyncCredentialResponse{Fault: shokoFault(err)}, nil
	}
	return &pluginv1.WatchSyncCredentialResponse{
		Credentials: &pluginv1.WatchSyncCredentials{
			AccessToken: apiKey,
			TokenType:   "apikey",
			SecretAttributes: map[string]string{
				siloBaseURLKey:   silo.BaseURL,
				siloAPIKeyKey:    silo.APIKey,
				siloProfileIDKey: silo.ProfileID,
			},
		},
		Account: shokoAccount(user),
	}, nil
}

// RefreshCredentials always asks for a reconnect: a Shoko API key has nothing
// to refresh, and the plugin never sets an expiry that would make Silo call it.
func (s *watchSyncServer) RefreshCredentials(context.Context, *pluginv1.WatchSyncRefreshCredentialsRequest) (*pluginv1.WatchSyncCredentialResponse, error) {
	return &pluginv1.WatchSyncCredentialResponse{Fault: &pluginv1.WatchSyncFault{
		Code:        pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_INVALID_CREDENTIAL,
		SafeMessage: "Shoko API keys cannot be refreshed; reconnect with a new key",
	}}, nil
}

func (s *watchSyncServer) GetAccount(ctx context.Context, req *pluginv1.WatchSyncGetAccountRequest) (*pluginv1.WatchSyncGetAccountResponse, error) {
	client, fault := s.shokoClient(req.GetContext().GetCredentials().GetAccessToken())
	if fault != nil {
		return &pluginv1.WatchSyncGetAccountResponse{Fault: fault}, nil
	}
	user, err := client.CurrentUser(ctx)
	if err != nil {
		return &pluginv1.WatchSyncGetAccountResponse{Fault: shokoFault(err)}, nil
	}
	return &pluginv1.WatchSyncGetAccountResponse{Account: shokoAccount(user)}, nil
}

func (s *watchSyncServer) ApplyEvents(ctx context.Context, req *pluginv1.WatchSyncApplyEventsRequest) (*pluginv1.WatchSyncApplyEventsResponse, error) {
	credentials := req.GetContext().GetCredentials()
	attributes := credentials.GetSecretAttributes()
	silo := silocatalog.NewClient(silocatalog.Config{
		BaseURL:   attributes[siloBaseURLKey],
		APIKey:    attributes[siloAPIKeyKey],
		ProfileID: attributes[siloProfileIDKey],
	}, s.httpClient)
	// The Shoko client is built on first use, so a batch with nothing to
	// mark works even while the plugin's Shoko settings are broken.
	var client *shoko.Client
	shokoClient := func() (*shoko.Client, *pluginv1.WatchSyncFault) {
		if client != nil {
			return client, nil
		}
		var fault *pluginv1.WatchSyncFault
		client, fault = s.shokoClient(credentials.GetAccessToken())
		return client, fault
	}
	results := make([]*pluginv1.WatchSyncApplyResult, 0, len(req.GetEvents()))
	// An exported history often holds several plays of one episode.
	batch := watchBatch{settings: req.GetContext().GetConnectionSettings(), runtime: s.runtime, watched: make(map[int]bool)}
	for _, event := range req.GetEvents() {
		result := batch.applyWatchEvent(ctx, silo, shokoClient, event)
		if fault := result.GetFault(); fault.GetCode() == pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_INVALID_CREDENTIAL {
			// A rejected key fails every event. Reporting it for the whole
			// batch makes Silo keep the events and ask for a reconnect.
			return &pluginv1.WatchSyncApplyEventsResponse{Fault: fault}, nil
		}
		results = append(results, result)
	}
	return &pluginv1.WatchSyncApplyEventsResponse{Results: results}, nil
}

// importWatchedSetting is the connection setting that turns on importing
// Shoko's watched episodes. Silo's own import switch is on for every new
// connection, so this one, off by default, keeps the import opt-in.
const importWatchedSetting = "import_watched"

// ListRemoteState imports watched movies and episodes when the profile opts in.
// Silo matches external movie or episode IDs, skipping items without a link.
// Every sync reads the whole list: Shoko cannot list only recent watches.
func (s *watchSyncServer) ListRemoteState(ctx context.Context, req *pluginv1.WatchSyncListRemoteStateRequest) (*pluginv1.WatchSyncListRemoteStateResponse, error) {
	auth := req.GetContext()
	if auth.GetConnectionSettings()[importWatchedSetting] != "true" || !requestsWatchedState(req.GetStateKinds()) {
		return &pluginv1.WatchSyncListRemoteStateResponse{}, nil
	}
	page := 1
	if token := strings.TrimSpace(req.GetPageToken()); token != "" {
		parsed, err := strconv.Atoi(token)
		if err != nil || parsed < 2 {
			return &pluginv1.WatchSyncListRemoteStateResponse{Fault: invalidRequestFault("invalid page token")}, nil
		}
		page = parsed
	}
	size := int(req.GetPageSize())
	if size < 1 || size > shoko.MaxPageSize {
		size = shoko.MaxPageSize
	}
	client, fault := s.shokoClient(auth.GetCredentials().GetAccessToken())
	if fault != nil {
		return &pluginv1.WatchSyncListRemoteStateResponse{Fault: fault}, nil
	}
	episodes, total, err := client.WatchedEpisodesPage(ctx, page, size)
	if err != nil {
		return &pluginv1.WatchSyncListRemoteStateResponse{Fault: shokoFault(err)}, nil
	}
	response := &pluginv1.WatchSyncListRemoteStateResponse{}
	var snapshot shoko.Snapshot
	if engine, err := s.runtime.engineState(); err == nil {
		snapshot, _ = engine.SnapshotData(ctx)
	}
	// Snapshot maps are shared. Keep profile lookups (including misses)
	// local so an unavailable series defaults to an episode for this page.
	fetched := make(map[int]shoko.Series)
	movies := make(map[string]*watchedMovie)
	unlinked, undated := 0, 0
	for _, episode := range episodes {
		id := episode.IDs.ParentSeries
		series, ok := snapshot.Series[id]
		if !ok && id > 0 {
			if series, ok = fetched[id]; !ok {
				if current, err := client.Series(ctx, id); err == nil {
					series = current
				}
				fetched[id] = series
			}
		}
		state, reason := remoteWatchedState(episode, series)
		switch reason {
		case skipUnlinked:
			unlinked++
		case skipUndated:
			undated++
		}
		if reason != notSkipped {
			continue
		}
		if topology.IsMovie(series) {
			movie := movies[state.ProviderItemKey]
			if movie == nil {
				movie = &watchedMovie{}
				movies[state.ProviderItemKey] = movie
				if total > size {
					if err := movie.loadParts(ctx, client, series); err != nil {
						return &pluginv1.WatchSyncListRemoteStateResponse{Fault: shokoFault(err)}, nil
					}
				}
			}
			movie.merge(episode.IDs.ID, state.Watched)
			if movie.emitted || episode.IDs.ID != movie.firstID {
				continue
			}
			movie.emitted = true
			state.Watched = movie.watched
		}
		response.Items = append(response.Items, state)
	}
	if unlinked > 0 {
		response.Warnings = append(response.Warnings, fmt.Sprintf("skipped %d watched Shoko items with no matching external ID", unlinked))
	}
	if undated > 0 {
		response.Warnings = append(response.Warnings, fmt.Sprintf("skipped %d watched Shoko items with no watched date", undated))
	}
	if len(episodes) > 0 && page*size < total {
		response.NextPageToken = strconv.Itoa(page + 1)
	}
	return response, nil
}

// Only the page containing the lowest watched regular episode ID emits
// the film. Its most recent play and highest count can come from different parts.
type watchedMovie struct {
	firstID int
	watched *pluginv1.WatchSyncRemoteWatchedState
	emitted bool
}

// Shoko can paginate a film's parts separately. Read all parts with the
// connected profile's key because the crawl account has its own watch history.
func (m *watchedMovie) loadParts(ctx context.Context, client *shoko.Client, series shoko.Series) error {
	parts, err := client.Episodes(ctx, series.IDs.ID)
	if err != nil {
		return err
	}
	for _, part := range parts {
		if row, reason := remoteWatchedState(part, series); reason == notSkipped {
			m.merge(part.IDs.ID, row.Watched)
		}
	}
	return nil
}

func (m *watchedMovie) merge(id int, next *pluginv1.WatchSyncRemoteWatchedState) {
	if m.watched == nil {
		m.firstID, m.watched = id, next
		return
	}
	m.firstID = min(m.firstID, id)
	m.watched.PlayCount = max(m.watched.PlayCount, next.PlayCount)
	if next.LastWatchedAt.AsTime().After(m.watched.LastWatchedAt.AsTime()) {
		m.watched.LastWatchedAt = next.LastWatchedAt
	}
}

func requestsWatchedState(kinds []pluginv1.WatchSyncRemoteStateKind) bool {
	if len(kinds) == 0 {
		return true
	}
	for _, kind := range kinds {
		if kind == pluginv1.WatchSyncRemoteStateKind_WATCH_SYNC_REMOTE_STATE_KIND_WATCHED {
			return true
		}
	}
	return false
}

type skipReason int

const (
	notSkipped skipReason = iota
	skipUnlinked
	skipUndated
	skipMovieExtra
)

// Watch imports can match the first linked episode even when metadata
// cannot advertise a unique ID for the entire Shoko episode.
func watchEpisodeIDs(source shoko.IDs) map[string]string {
	ids := make(map[string]string)
	if len(source.TvDB) > 0 && source.TvDB[0] > 0 {
		ids["tvdb"] = strconv.Itoa(source.TvDB[0])
	}
	if episodes := source.TMDB.Episode; len(episodes) > 0 && episodes[0] > 0 {
		ids["tmdb"] = strconv.Itoa(episodes[0])
	}
	if len(source.IMDB) > 0 {
		ids["imdb"] = strings.TrimSpace(source.IMDB[0])
	}
	return ids
}

// Match only on external IDs. VFS episode numbers are local to Shoko groups.
func remoteWatchedState(episode shoko.Episode, series shoko.Series) (*pluginv1.WatchSyncRemoteState, skipReason) {
	mediaType := pluginv1.WatchSyncMediaType_WATCH_SYNC_MEDIA_TYPE_EPISODE
	title := episodeTitle(episode)
	key := identity.FormatProviderID("episode", episode.IDs.ID)
	var ids map[string]string
	if topology.IsMovie(series) {
		// Watching an extra must never mark the feature watched.
		if !topology.IsRegularEpisode(episode) {
			return nil, skipMovieExtra
		}
		mediaType = pluginv1.WatchSyncMediaType_WATCH_SYNC_MEDIA_TYPE_MOVIE
		key = identity.FormatProviderID("movie", cmp.Or(series.IDs.ID, episode.IDs.ParentSeries))
		title = cmp.Or(series.Name, title)
		ids = movieIDs(series)
	} else {
		ids = watchEpisodeIDs(episode.IDs)
	}
	external := map[string]string{}
	for _, ns := range []string{"tvdb", "tmdb", "imdb"} {
		if ids[ns] != "" {
			external[ns] = ids[ns]
		}
	}
	if len(external) == 0 || episode.IDs.ID < 1 {
		return nil, skipUnlinked
	}
	watchedAt, ok := episode.WatchedAt()
	if !ok {
		return nil, skipUndated
	}
	return &pluginv1.WatchSyncRemoteState{
		ProviderItemKey: key,
		Media: &pluginv1.WatchSyncMedia{
			MediaType:   mediaType,
			Title:       title,
			ExternalIds: external,
		},
		Watched: &pluginv1.WatchSyncRemoteWatchedState{
			PlayCount:     int32(max(episode.WatchCount, 1)),
			LastWatchedAt: timestamppb.New(watchedAt),
		},
	}, notSkipped
}

type watchBatch struct {
	settings    map[string]string
	resumePaths map[string]*topology.Entry
	runtime     *runtimeServer
	watched     map[int]bool
	movies      map[string]*topology.Entry
}

// Additional writes are opt-in for each connection, including history exports.
func (b *watchBatch) applyWatchEvent(
	ctx context.Context,
	silo *silocatalog.Client,
	shokoClient func() (*shoko.Client, *pluginv1.WatchSyncFault),
	event *pluginv1.WatchSyncEvent,
) *pluginv1.WatchSyncApplyResult {
	result := &pluginv1.WatchSyncApplyResult{
		EventId: event.GetEventId(),
		Status:  pluginv1.WatchSyncApplyStatus_WATCH_SYNC_APPLY_STATUS_NO_CHANGE,
	}
	switch event.GetMedia().GetMediaType() {
	case pluginv1.WatchSyncMediaType_WATCH_SYNC_MEDIA_TYPE_EPISODE, pluginv1.WatchSyncMediaType_WATCH_SYNC_MEDIA_TYPE_MOVIE:
	default:
		return result
	}
	switch event.GetOperation() {
	case pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_MARK_WATCHED:
		return b.applyExportedPlay(ctx, silo, shokoClient, event, result)
	case pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_SCROBBLE_STOP:
		if event.GetCompleted() || event.GetPositionSeconds() == 0 {
			return b.applyFinishedPlay(ctx, silo, shokoClient, event, result)
		}
		fallthrough
	case pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_SCROBBLE_PAUSE, pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_SCROBBLE_START:
		if b.settings["sync_progress"] != "true" || event.GetCompleted() || !(event.GetPositionSeconds() > 0) || event.GetPositionSeconds() >= float64(math.MaxInt64)/1e7 {
			return result
		}
	case pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_MARK_UNWATCHED:
		if b.settings["sync_unwatch"] != "true" {
			return result
		}
	case pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_SET_RATING, pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_REMOVE_RATING:
		if b.settings["sync_ratings"] != "true" {
			return result
		}
	default:
		return result
	}
	item, found, err := silo.Item(ctx, event.GetMedia().GetMediaItemId())
	if err != nil {
		return faultResult(result, siloFault(err))
	}
	if !found {
		return result
	}
	client, fault := shokoClient()
	if fault != nil {
		return faultResult(result, fault)
	}
	movie := event.GetMedia().GetMediaType() == pluginv1.WatchSyncMediaType_WATCH_SYNC_MEDIA_TYPE_MOVIE
	switch event.GetOperation() {
	case pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_MARK_UNWATCHED:
		ids := b.shokoEpisodeIDs(item.Files)
		if len(ids) == 0 {
			return result
		}
		for _, id := range ids {
			if err := client.SetEpisodeWatched(ctx, id, false); err != nil {
				return faultResult(result, episodeFault(id, err, "unwatch"))
			}
			b.watched[id] = false
		}
	case pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_SET_RATING, pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_REMOVE_RATING:
		rating := event.GetRating()
		if event.GetOperation() == pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_REMOVE_RATING {
			rating = -1
		} else if rating < 1 || rating > 10 {
			return faultResult(result, invalidRequestFault("rating must be from 1 to 10"))
		}
		var ids []int
		if movie {
			if b.movies == nil {
				b.movies = moviePaths(b.runtime)
			}
			for _, file := range item.Files {
				if vfs.IsSidecar(file) {
					continue
				}
				entry := b.movies[file[strings.LastIndexAny(file, "/\\")+1:]]
				if entry == nil || !matchesVFSPath(file, entry.LogicalPath) {
					return result
				}
				if !slices.Contains(ids, entry.ShokoSeriesID) {
					ids = append(ids, entry.ShokoSeriesID)
				}
			}
		} else {
			ids = b.shokoEpisodeIDs(item.Files)
		}
		if len(ids) != 1 {
			return result
		}
		if rating == -1 {
			supported, err := client.SupportsVoteRemoval(ctx)
			if err != nil {
				return faultResult(result, versionFault(err))
			}
			if !supported {
				return result
			}
		}
		err = client.Vote(ctx, ids[0], movie, rating)
	default:
		if item.MissingVersionPath {
			return result
		}
		fileID := b.resumeFile(item.Files, movie)
		if fileID == 0 {
			return result
		}
		supported, probeErr := client.SupportsTickResume(ctx)
		if probeErr != nil {
			return faultResult(result, versionFault(probeErr))
		}
		if !supported {
			return result
		}
		ticks := int64(math.Round(event.GetPositionSeconds() * 1e7))
		err = client.Resume(ctx, fileID, ticks, event.GetOperation() == pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_SCROBBLE_PAUSE)
	}
	if err != nil {
		return faultResult(result, shokoFault(err))
	}
	result.Status = pluginv1.WatchSyncApplyStatus_WATCH_SYNC_APPLY_STATUS_APPLIED
	return result
}

// applyFinishedPlay marks the item's Shoko episodes watched when a play in
// Silo finishes. Each finished play counts, so a rewatch is recorded too.
func (b *watchBatch) applyFinishedPlay(
	ctx context.Context,
	silo *silocatalog.Client,
	shokoClient func() (*shoko.Client, *pluginv1.WatchSyncFault),
	event *pluginv1.WatchSyncEvent,
	result *pluginv1.WatchSyncApplyResult,
) *pluginv1.WatchSyncApplyResult {
	// Some players report a finished play as a stop at position zero. Silo
	// still marks the item played, so such a stop counts when the profile's
	// saved state says the item is played.
	zeroStop := event.GetPositionSeconds() == 0 && event.GetCompletionPercent() == 0 && event.GetDurationSeconds() > 0
	if !event.GetCompleted() && !zeroStop {
		return result
	}
	item, found, err := silo.Item(ctx, event.GetMedia().GetMediaItemId())
	if err != nil {
		return faultResult(result, siloFault(err))
	}
	if !found || (!event.GetCompleted() && !item.Played) {
		return result
	}
	episodes := b.shokoEpisodeIDs(item.Files)
	if len(episodes) == 0 {
		// Not a Shokolo VFS item, such as a play from another library.
		return result
	}
	return markEpisodes(ctx, shokoClient, b.watched, episodes, false, result)
}

// applyExportedPlay marks the item's Shoko episodes watched for a play in the
// profile's Silo history, which Silo sends once per play when it exports the
// history. Shoko cannot take the play's date and would record it as watched
// now, so an episode Shoko already has watched keeps its own date.
func (b *watchBatch) applyExportedPlay(
	ctx context.Context,
	silo *silocatalog.Client,
	shokoClient func() (*shoko.Client, *pluginv1.WatchSyncFault),
	event *pluginv1.WatchSyncEvent,
	result *pluginv1.WatchSyncApplyResult,
) *pluginv1.WatchSyncApplyResult {
	item, found, err := silo.Item(ctx, event.GetMedia().GetMediaItemId())
	if err != nil {
		return faultResult(result, siloFault(err))
	}
	if !found {
		return faultResult(result, &pluginv1.WatchSyncFault{
			Code:        pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_PERMANENT,
			SafeMessage: "the item is no longer in Silo",
		})
	}
	episodes := b.shokoEpisodeIDs(item.Files)
	if len(episodes) == 0 {
		// Reported as not found rather than sent, so the sync's count of
		// sent plays covers only the plays Shoko knows.
		return faultResult(result, &pluginv1.WatchSyncFault{
			Code:        pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_PERMANENT,
			SafeMessage: "the item is not from the Shokolo VFS",
		})
	}
	return markEpisodes(ctx, shokoClient, b.watched, episodes, true, result)
}

// markEpisodes marks episodes watched in Shoko. watched remembers, for one
// batch, the episodes known to be watched; with skipWatched, those and any
// Shoko already has watched are left alone.
func markEpisodes(
	ctx context.Context,
	shokoClient func() (*shoko.Client, *pluginv1.WatchSyncFault),
	watched map[int]bool,
	episodes []int,
	skipWatched bool,
	result *pluginv1.WatchSyncApplyResult,
) *pluginv1.WatchSyncApplyResult {
	client, fault := shokoClient()
	if fault != nil {
		return faultResult(result, fault)
	}
	marked := false
	for _, episodeID := range episodes {
		if skipWatched {
			known, ok := watched[episodeID]
			if !ok {
				var err error
				known, err = client.EpisodeWatched(ctx, episodeID)
				if err != nil {
					return faultResult(result, episodeFault(episodeID, err, "read"))
				}
				watched[episodeID] = known
			}
			if known {
				continue
			}
		}
		if err := client.MarkEpisodeWatched(ctx, episodeID); err != nil {
			return faultResult(result, episodeFault(episodeID, err, "mark"))
		}
		watched[episodeID] = true
		marked = true
		fmt.Fprintf(os.Stderr, "shokolo: marked Shoko episode %d watched\n", episodeID)
	}
	if marked {
		result.Status = pluginv1.WatchSyncApplyStatus_WATCH_SYNC_APPLY_STATUS_APPLIED
	}
	return result
}

// episodeFault maps a failed read or write of one Shoko episode to a fault.
func episodeFault(episodeID int, err error, action string) *pluginv1.WatchSyncFault {
	fault := shokoFault(err)
	switch {
	case shoko.IsNotFound(err):
		fault.SafeMessage = fmt.Sprintf("Shoko has no episode %d; reconcile the Shokolo VFS", episodeID)
	case shoko.IsRouteMissing(err):
		// Retried, as the sync works again once APIv3 is back on.
		fault.Code = pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_TEMPORARY
		fault.SafeMessage = "Shoko does not serve its APIv3 at the configured URL; check the URL and that APIv3 is turned on in Shoko's settings"
	}
	if shoko.IsHidden(err) {
		// Retrying cannot help until the user's restricted tags change.
		fault.Code = pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_PERMANENT
		fault.SafeMessage = fmt.Sprintf("the profile's Shoko user may not see episode %d because of its restricted tags", episodeID)
	}
	fmt.Fprintf(os.Stderr, "shokolo: could not %s Shoko episode %d: %s\n", action, episodeID, fault.GetSafeMessage())
	return fault
}

// Silo can report just the first part, or only its basename. Index the
// committed movie paths once per batch, on the first movie encountered.
func (b *watchBatch) shokoEpisodeIDs(files []string) []int {
	var ids []int
	for _, file := range files {
		if vfs.IsSidecar(file) {
			continue
		}
		name := file[strings.LastIndexAny(file, `/\`)+1:]
		token := identity.Parse(name)
		if token.IsMovie() {
			if b.movies == nil {
				b.movies = moviePaths(b.runtime)
			}
			if entry, ok := b.movies[name]; ok && matchesVFSPath(file, entry.LogicalPath) {
				ids = append(ids, entry.EpisodeIDs()...)
				continue
			}
		}
		if token.EpisodeID > 0 {
			ids = append(ids, token.EpisodeID)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func moviePaths(runtime *runtimeServer) map[string]*topology.Entry {
	paths := make(map[string]*topology.Entry)
	engine, err := runtime.engineState()
	if err != nil {
		return paths
	}
	view, err := engine.View()
	if err != nil {
		return paths
	}
	for i := range view.Plan.Entries {
		entry := &view.Plan.Entries[i]
		if entry.Kind == topology.KindMovie {
			paths[filepath.Base(entry.LogicalPath)] = entry
		}
	}
	return paths
}

// Silo may mount the VFS at a different root from the plugin.
func matchesVFSPath(file, logical string) bool {
	file = strings.ReplaceAll(file, `\`, "/")
	logical = filepath.ToSlash(logical)
	return file == filepath.Base(logical) || file == logical || strings.HasSuffix(file, "/"+logical)
}

// shokoClient returns a client for the plugin's Shoko server that acts as the
// Shoko user apiKey belongs to.
func (s *watchSyncServer) shokoClient(apiKey string) (*shoko.Client, *pluginv1.WatchSyncFault) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, &pluginv1.WatchSyncFault{
			Code:        pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_INVALID_CREDENTIAL,
			SafeMessage: "the connection has no Shoko API key; reconnect",
		}
	}
	cfg, _, _, err := s.runtime.state()
	if err != nil {
		return nil, &pluginv1.WatchSyncFault{
			Code:        pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_TEMPORARY,
			SafeMessage: "Shokolo's Shoko connection is not set up; an administrator must configure it",
		}
	}
	client, err := shoko.NewClient(shoko.Config{BaseURL: cfg.BaseURL, APIKey: apiKey, HTTPClient: s.httpClient})
	if err != nil {
		return nil, &pluginv1.WatchSyncFault{
			Code:        pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_TEMPORARY,
			SafeMessage: "Shokolo's Shoko Server URL is invalid",
		}
	}
	return client, nil
}

func shokoAccount(user shoko.User) *pluginv1.WatchSyncAccount {
	return &pluginv1.WatchSyncAccount{
		ExternalSubject: strconv.Itoa(user.ID),
		Username:        user.Username,
		DisplayName:     user.Username,
	}
}

// A failed version probe says nothing about the validity of the pending write.
func versionFault(err error) *pluginv1.WatchSyncFault {
	fault := shokoFault(err)
	if fault.Code == pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_PERMANENT {
		fault.Code = pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_TEMPORARY
		fault.SafeMessage = "could not determine the Shoko version; try again"
	}
	return fault
}

// shokoFault maps a Shoko client error to a fault with a fixed message:
// Shoko's response text is never shown.
func shokoFault(err error) *pluginv1.WatchSyncFault {
	fault := &pluginv1.WatchSyncFault{Code: pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_TEMPORARY, SafeMessage: "could not reach Shoko; try again"}
	var httpErr *shoko.HTTPError
	if !errors.As(err, &httpErr) {
		return fault
	}
	switch status := httpErr.StatusCode; {
	case status == http.StatusUnauthorized:
		fault.Code, fault.SafeMessage = pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_INVALID_CREDENTIAL, "Shoko rejected the API key; reconnect with a valid key"
	case status == http.StatusForbidden:
		fault.Code, fault.SafeMessage = pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_PERMISSION_DENIED, "Shoko denied the request for this API key's user"
	case status == http.StatusTooManyRequests:
		fault.Code, fault.SafeMessage = pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_RATE_LIMITED, "Shoko's request limit was reached; try again"
	case status >= 500 || status == http.StatusRequestTimeout:
		fault.SafeMessage = fmt.Sprintf("Shoko is temporarily unavailable (HTTP %d)", status)
	default:
		fault.Code, fault.SafeMessage = pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_PERMANENT, fmt.Sprintf("Shoko rejected the request (HTTP %d)", status)
	}
	return fault
}

// siloFault maps a Silo catalog error to a fault. Its messages are fixed.
func siloFault(err error) *pluginv1.WatchSyncFault {
	fault := &pluginv1.WatchSyncFault{Code: pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_TEMPORARY, SafeMessage: "could not read the item from Silo; try again"}
	var siloErr *silocatalog.Error
	if !errors.As(err, &siloErr) {
		return fault
	}
	fault.SafeMessage = siloErr.Error()
	switch siloErr.Kind {
	case silocatalog.InvalidConfig:
		fault.Code = pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_INVALID_REQUEST
	case silocatalog.InvalidCredential:
		fault.Code = pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_INVALID_CREDENTIAL
	case silocatalog.PermissionDenied:
		fault.Code = pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_PERMISSION_DENIED
	case silocatalog.RateLimited:
		fault.Code = pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_RATE_LIMITED
	case silocatalog.Permanent:
		fault.Code = pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_PERMANENT
	}
	return fault
}

func invalidRequestFault(message string) *pluginv1.WatchSyncFault {
	return &pluginv1.WatchSyncFault{Code: pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_INVALID_REQUEST, SafeMessage: message}
}

// faultResult sets fault on result. A fault Silo can recover from asks for a
// retry; the rest reject the event.
func faultResult(result *pluginv1.WatchSyncApplyResult, fault *pluginv1.WatchSyncFault) *pluginv1.WatchSyncApplyResult {
	result.Fault = fault
	switch fault.GetCode() {
	case pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_INVALID_REQUEST, pluginv1.WatchSyncFaultCode_WATCH_SYNC_FAULT_CODE_PERMANENT:
		result.Status = pluginv1.WatchSyncApplyStatus_WATCH_SYNC_APPLY_STATUS_REJECTED
	default:
		result.Status = pluginv1.WatchSyncApplyStatus_WATCH_SYNC_APPLY_STATUS_RETRY
	}
	return result
}

// Silo supplies candidate versions, not a selected file ID. Reject partial
// matches, stacks and items with competing timelines in the published plan.
func (b *watchBatch) resumeFile(files []string, movie bool) int {
	if b.resumePaths == nil {
		b.resumePaths = make(map[string]*topology.Entry)
		engine, err := b.runtime.engineState()
		if err != nil {
			return 0
		}
		view, err := engine.View()
		if err != nil {
			return 0
		}
		type item struct {
			kind topology.Kind
			id   int
		}
		keyFor := func(entry *topology.Entry) item {
			if entry.Kind == topology.KindMovie {
				return item{entry.Kind, entry.ShokoSeriesID}
			}
			return item{entry.Kind, entry.ShokoEpisodeID}
		}
		unique := make(map[item]int)
		for i := range view.Plan.Entries {
			entry := &view.Plan.Entries[i]
			key := keyFor(entry)
			if id, ok := unique[key]; ok && id != entry.ShokoFileID {
				unique[key] = 0
			} else {
				unique[key] = entry.ShokoFileID
			}
		}
		for i := range view.Plan.Entries {
			entry := &view.Plan.Entries[i]
			key := keyFor(entry)
			if entry.PartNumber > 0 || entry.Kind == topology.KindMovieExtra || unique[key] <= 0 {
				continue
			}
			name := filepath.Base(entry.LogicalPath)
			if _, exists := b.resumePaths[name]; exists {
				b.resumePaths[name] = nil
			} else {
				b.resumePaths[name] = entry
			}
		}
	}
	id := 0
	for _, file := range files {
		if vfs.IsSidecar(file) {
			continue
		}
		name := file[strings.LastIndexAny(file, "/\\")+1:]
		e := b.resumePaths[name]
		if e == nil || (e.Kind == topology.KindMovie) != movie || !matchesVFSPath(file, e.LogicalPath) || (id != 0 && id != e.ShokoFileID) {
			return 0
		}
		id = e.ShokoFileID
	}
	return id
}
