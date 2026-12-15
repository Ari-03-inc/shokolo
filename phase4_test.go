package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Ari-03-inc/shokolo/internal/config"
	"github.com/Ari-03-inc/shokolo/internal/identity"
	"github.com/Ari-03-inc/shokolo/internal/reconcile"
	"github.com/Ari-03-inc/shokolo/internal/state"
	"github.com/Ari-03-inc/shokolo/internal/topology"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

type libraryFixture struct {
	cfg         config.Connection
	relations   atomic.Int32
	watchProbes atomic.Int32
	writes      chan string
}

func newLibraryFixture(t *testing.T) *libraryFixture {
	t.Helper()
	return newLibraryFixtureWithWatchVersion(t, "6.0")
}

func newLibraryFixtureWithWatchVersion(t *testing.T, version string) *libraryFixture {
	t.Helper()
	f := &libraryFixture{writes: make(chan string, 20)}
	series := func(id int) string {
		kind := "TV"
		if id == 9 {
			kind = "Movie"
		}
		return fmt.Sprintf(`{"IDs":{"ID":%d,"ParentGroup":5,"TMDB":{"Show":[100]}},"Name":"Title %d","AniDB":{"Type":%q,"AirDate":"201%d-01-01"},"Images":{"Posters":[{"ID":%d,"Type":"Poster","Source":"AniDB","Preferred":true,"Available":true}]}}`, id, id, kind, id, id)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v3")
		if r.Method != "GET" {
			if r.Header.Get("apikey") != testShokoUserKey {
				t.Error("write used metadata key")
			}
			body, _ := io.ReadAll(r.Body)
			f.writes <- strings.TrimSpace(r.Method + " " + r.URL.RequestURI() + " " + string(body))
			w.WriteHeader(204)
			return
		}
		switch path {
		case "/Init/Version":
			if r.Header.Get("apikey") == testShokoUserKey {
				f.watchProbes.Add(1)
				if version == "" {
					http.NotFound(w, r)
					return
				}
				fmt.Fprintf(w, `{"Server":{"Version":%q}}`, version)
				return
			}
			fmt.Fprint(w, `{"Server":{"Version":"6.0"}}`)
		case "/User/Current":
			fmt.Fprint(w, `{"Username":"indexer","IsAdmin":true}`)
		case "/ManagedFolder":
			fmt.Fprint(w, `[{"ID":1}]`)
		case "/ManagedFolder/1/File":
			fmt.Fprint(w, `{"Total":3,"List":[
 {"ID":17,"Locations":[{"ManagedFolderID":1,"RelativePath":"7.mkv","IsAccessible":true}],"SeriesIDs":[{"SeriesID":{"ID":7},"EpisodeIDs":[{"ID":47}]}]},
 {"ID":18,"Locations":[{"ManagedFolderID":1,"RelativePath":"8.mkv","IsAccessible":true}],"SeriesIDs":[{"SeriesID":{"ID":8},"EpisodeIDs":[{"ID":48}]}]},
 {"ID":19,"Locations":[{"ManagedFolderID":1,"RelativePath":"9.mkv","IsAccessible":true}],"SeriesIDs":[{"SeriesID":{"ID":9},"EpisodeIDs":[{"ID":49}]}]}]}`)
		case "/Group/5":
			fmt.Fprint(w, `{"IDs":{"ID":5,"MainSeries":7},"Name":"Group"}`)
		case "/Group/5/Series":
			fmt.Fprintf(w, "[%s,%s,%s]", series(8), series(9), series(7))
		case "/Series/7/Relations":
			f.relations.Add(1)
			fmt.Fprint(w, `[{"Type":"Prequel","RelatedIDs":{"Shoko":8}}]`)
		case "/Series/8/Relations":
			f.relations.Add(1)
			fmt.Fprint(w, `[{"Type":"Sequel","RelatedIDs":{"Shoko":7}}]`)
		case "/Series/7", "/Series/8", "/Series/9":
			fmt.Fprint(w, series(int(path[8]-'0')))
		case "/Series/7/Episode", "/Series/8/Episode", "/Series/9/Episode":
			id := int(path[8] - '0')
			fmt.Fprintf(w, `[{"IDs":{"ID":%d,"ParentSeries":%d},"Name":"Episode","AniDB":{"Type":"Normal","EpisodeNumber":1}}]`, 40+id, id)
		case "/Series/7/Ordering/preferred":
			fmt.Fprint(w, `{"Groups":[{"ID":"one","SeasonNumber":1,"Episodes":[{"ShokoEpisodeID":null,"EpisodeNumber":1}]}]}`)
		default:
			if strings.HasSuffix(path, "/Ordering/preferred") {
				fmt.Fprint(w, "{}")
			} else {
				fmt.Fprint(w, "[]")
			}
		}
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	source := t.TempDir()
	for _, name := range []string{"7.mkv", "7.en.ass", "8.mkv", "9.mkv"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	f.cfg = config.Connection{BaseURL: server.URL, APIKey: "index-key", ManagedFolderMap: map[int]string{1: source}, VFSRoot: filepath.Join(dir, "vfs"), StateDir: filepath.Join(dir, "db"), SyncSidecars: true}
	return f
}

func (f *libraryFixture) runtime(t *testing.T) *runtimeServer {
	t.Helper()
	inst, err := openConfiguredState(f.cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inst.reconciler.Close() })
	if _, err := inst.engine.Step(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	return &runtimeServer{engine: inst.engine, cfg: f.cfg, client: inst.client, reconciler: inst.reconciler}
}

func TestAllStructurePoliciesAgreeWithMetadata(t *testing.T) {
	for _, mode := range []string{"shoko_groups", "anidb_anime", "tmdb"} {
		for _, order := range []string{"pinned_preferred", "release_date", "chronological"} {
			for _, merge := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/merge=%t", mode, order, merge), func(t *testing.T) {
					f := newLibraryFixture(t)
					f.cfg.StructureMode, f.cfg.SeasonOrdering, f.cfg.MergeSeasons = mode, order, merge
					rt := f.runtime(t)
					ctx := t.Context()
					view, err := rt.engine.View()
					if err != nil || len(view.Plan.Entries) != 3 {
						t.Fatal(view, err)
					}
					shows := describeShows(rt.cfg.VFSRoot, view.Snapshot, view.Plan)
					metadata := metadataServer{runtime: rt}
					for _, entry := range view.Plan.Entries {
						id := entry.ShokoSeriesID
						if id == 9 {
							if entry.Kind != topology.KindMovie || !strings.HasPrefix(entry.LogicalPath, "Movies/") {
								t.Fatal(entry)
							}
							continue
						}
						scope := "group:5"
						if mode == "tmdb" {
							scope = "tmdb:100"
						}
						first := 8
						if order == "release_date" || mode == "tmdb" {
							first = 7
						}
						season, number := 1, 1
						if mode == "anidb_anime" {
							scope = fmt.Sprintf("series:%d", id)
						} else if id != first {
							if merge && mode != "tmdb" {
								number = 2
							} else {
								season = 2
							}
						}
						if entry.SeasonNumber != season || entry.EpisodeNumber != number || !strings.Contains(entry.LogicalPath, fmt.Sprintf("S%02dE%02d", season, number)) {
							t.Fatal(entry)
						}
						if topology.Scope(identity.Parse(shows.bySeries[id])) != scope {
							t.Fatal(shows)
						}
						hits, err := metadata.Search(ctx, &pluginv1.SearchMetadataRequest{ItemType: "series", ProviderIds: stringStruct(map[string]string{"_filepath": entry.LogicalPath})})
						if err != nil || len(hits.GetResults()) != 1 || hits.Results[0].ProviderId != scope {
							t.Fatal(hits, err)
						}
						item, err := metadata.GetMetadata(ctx, &pluginv1.GetMetadataRequest{ProviderId: scope, ItemType: "series"})
						if err != nil || item.GetItem().GetProviderId() != scope || item.Item.Title != hits.Results[0].Title {
							t.Fatal(item, err)
						}
						seasons, err := metadata.GetSeasons(ctx, &pluginv1.GetSeasonsRequest{SeriesProviderId: scope})
						count := 2
						if mode == "anidb_anime" || (merge && mode != "tmdb") {
							count = 1
						}
						if err != nil || len(seasons.GetSeasons()) != count || int(seasons.Seasons[season-1].SeasonNumber) != season {
							t.Fatal(seasons, err)
						}
						n := int32(season)
						images, err := metadata.GetImages(ctx, &pluginv1.GetImagesRequest{ProviderId: scope, SeasonNumber: &n})
						if err != nil || len(images.GetImages()) == 0 || images.Images[0].GetSeasonNumber() != n {
							t.Fatal(images, err)
						}
						episodes, err := metadata.GetEpisodes(ctx, &pluginv1.GetEpisodesRequest{SeriesProviderId: scope, SeasonNumber: n})
						if err != nil || len(episodes.GetEpisodes()) < number || episodes.Episodes[number-1].GetEpisodeNumber() != int32(number) || episodes.Episodes[number-1].ProviderId != fmt.Sprintf("episode:%d", id+40) {
							t.Fatal(episodes, err)
						}
					}
					want := int32(0)
					if order == "chronological" && mode != "tmdb" {
						want = 2
					}
					if got := f.relations.Load(); got != want {
						t.Fatalf("relation requests %d want %d", got, want)
					}
				})
			}
		}
	}
}

func TestAdminRoutesAndReadOnlyPlan(t *testing.T) {
	f := newLibraryFixture(t)
	cfg := f.cfg
	path := filepath.Join(t.TempDir(), "plan.json")
	raw := fmt.Sprintf(`{"structure_mode":"shoko_groups","base_url":%q,"api_key":%q,"vfs_root":%q,"state_dir":%q,"managed_folder_map":{"1":%q}}`, cfg.BaseURL, cfg.APIKey, cfg.VFSRoot, cfg.StateDir, cfg.ManagedFolderMap[1])
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	cli := func() reconcile.Report {
		t.Helper()
		var b bytes.Buffer
		if err := runPlan([]string{"--config", path, "--dry-run", "--diff", "--json"}, &b); err != nil {
			t.Fatal(err)
		}
		var report reconcile.Report
		if err := json.Unmarshal(b.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	if got := cli(); got.Series != 2 || got.Movies != 1 || len(got.Diff.Added) != 3 {
		t.Fatal(got)
	}
	for _, dir := range []string{cfg.VFSRoot, cfg.StateDir} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal(dir, err)
		}
	}
	rt := f.runtime(t)
	ctx := t.Context()
	srv := adminServer{runtime: rt}
	call := func(method, path, body string, status int) string {
		t.Helper()
		response, err := srv.Handle(ctx, &pluginv1.HandleHTTPRequest{Method: method, Path: path, Body: []byte(body), Query: stringStruct(map[string]string{"scope": "group:5"})})
		if err != nil || int(response.GetStatusCode()) != status || !json.Valid(response.Body) {
			t.Fatal(response, err)
		}
		return string(response.Body)
	}
	store := rt.reconciler.Store()
	if err := store.Update(ctx, func(tx *state.Tx) error {
		if err := tx.PutRefresh(state.Refresh{Key: "show", LastError: "retry later"}); err != nil {
			return err
		}
		return tx.PutSlot(state.Slot{SlotKey: state.SlotKey{Scope: "group:5", Kind: state.Special, ShokoID: 200}, Number: 44, Tombstone: true})
	}); err != nil {
		t.Fatal(err)
	}
	status := call("GET", "/status", "", 200)
	for _, value := range []string{"indexer", "6.0", "signalr", "animap", "last_reconcile", "retry later", `"pending":1`} {
		if !strings.Contains(status, value) {
			t.Fatal(status)
		}
	}
	if strings.Contains(status, cfg.APIKey) {
		t.Fatal("credential in status")
	}
	if got := call("GET", "/slots", "", 200); !strings.Contains(got, "group:5") || strings.Contains(got, "series:9") {
		t.Fatal(got)
	}
	if got := call("GET", "/plan/diff", "", 200); !strings.Contains(got, `"moved":[]`) {
		t.Fatal(got)
	}
	edit := `{"scope":"group:5","kind":"season","shoko_id":8,"ordering_group":"default","number":%d}`
	for _, n := range []int{0, -1, 2, 100000} {
		call("PUT", "/slots", fmt.Sprintf(edit, n), 400)
	}
	call("PUT", "/slots", `{"scope":"group:5","kind":"folder","delete":true}`, 400)
	call("PUT", "/slots", `{"scope":"group:5","kind":"special","shoko_id":200,"delete":true}`, 200)
	call("PUT", "/slots", fmt.Sprintf(edit, 5), 200)
	before, _ := store.Slots()
	old, _ := store.Manifest(ctx)
	revision, _ := store.Revision()
	live, err := srv.Handle(ctx, &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/plan/diff", Query: stringStruct(map[string]string{"live": "true"})})
	if err != nil || live.GetStatusCode() != 200 || !bytes.Contains(live.Body, []byte("S05E01")) || !bytes.Contains(live.Body, []byte("\"source\":\"live\"")) {
		t.Fatal(live, err)
	}
	if got := call("GET", "/plan/diff", "", 200); !strings.Contains(got, "S05E01") {
		t.Fatal(got)
	}
	if got := cli(); len(got.Diff.Moved) != 1 || !strings.Contains(got.Diff.Moved[0].To.LogicalPath, "S05E01") {
		t.Fatal(got)
	}
	if err := os.Remove(filepath.Join(cfg.ManagedFolderMap[1], "7.mkv")); err != nil {
		t.Fatal(err)
	}
	for _, e := range old {
		if strings.HasPrefix(e.LogicalPath, "Movies/") {
			if err := os.Remove(filepath.Join(cfg.VFSRoot, e.LogicalPath)); err != nil {
				t.Fatal(err)
			}
		}
	}
	issues := call("GET", "/diagnostics", "", 200)
	for _, code := range []string{"null_episode_id", "missing_preferred_episode", "inaccessible_target", "broken_link"} {
		if !strings.Contains(issues, code) {
			t.Fatal(issues)
		}
	}
	after, _ := store.Slots()
	now, _ := store.Manifest(ctx)
	rev, _ := store.Revision()
	if !maps.Equal(before, after) || !maps.Equal(old, now) || revision != rev {
		t.Fatal("preview changed committed state")
	}
	published, err := store.PublishedSlots()
	key := state.SlotKey{Scope: "group:5", Kind: state.Season, ShokoID: 8, OrderingGroup: "default"}
	if err != nil || len(published) != 4 || published[key].Number != 1 || before[key].Number != 5 {
		t.Fatal(published, err)
	}
	// Re-open the committed state without the engine's in-memory cache.
	peek, err := openConfiguredState(cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	defer peek.reconciler.Close()
	view, err := peek.engine.View()
	if err != nil || view.Plan.Layouts["group:5"].SeasonNumber(8) != 1 {
		t.Fatal("pending edit leaked to published metadata", err)
	}
	if _, err := rt.engine.Step(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if got := call("GET", "/plan/diff", "", 200); !strings.Contains(got, `"moved":[]`) {
		t.Fatal(got)
	}
}

func TestPlanPreservesIdleDatabaseAndLinks(t *testing.T) {
	f := newLibraryFixture(t)
	rt := f.runtime(t)
	if err := rt.reconciler.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := f.cfg
	path := filepath.Join(t.TempDir(), "config.json")
	data := fmt.Sprintf(`{"structure_mode":"shoko_groups","base_url":%q,"api_key":%q,"vfs_root":%q,"state_dir":%q,"managed_folder_map":{"1":%q}}`, cfg.BaseURL, cfg.APIKey, cfg.VFSRoot, cfg.StateDir, cfg.ManagedFolderMap[1])
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot := func() map[string]string {
		t.Helper()
		files := map[string]string{}
		err := filepath.Walk(filepath.Dir(cfg.StateDir), func(name string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			var data []byte
			if info.Mode().IsRegular() {
				data, err = os.ReadFile(name)
			}
			if info.Mode()&os.ModeSymlink != 0 {
				var target string
				target, err = os.Readlink(name)
				data = []byte(target)
			}
			files[name] = fmt.Sprintf("%d %s", info.ModTime().UnixNano(), data)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
	before := snapshot()
	var output bytes.Buffer
	if err := runPlan([]string{"--config", path, "--dry-run", "--diff"}, &output); err != nil || !strings.Contains(output.String(), "Added 0 · Moved 0 · Removed 0") {
		t.Fatal(output.String(), err)
	}
	if !maps.Equal(before, snapshot()) {
		t.Fatal("plan modified idle SQLite database or VFS")
	}
}

func (f *libraryFixture) recordedWrites() []string {
	close(f.writes)
	var writes []string
	for write := range f.writes {
		writes = append(writes, write)
	}
	return writes
}

func TestWatchVersionGates(t *testing.T) {
	const (
		applied = pluginv1.WatchSyncApplyStatus_WATCH_SYNC_APPLY_STATUS_APPLIED
		skip    = pluginv1.WatchSyncApplyStatus_WATCH_SYNC_APPLY_STATUS_NO_CHANGE
		retry   = pluginv1.WatchSyncApplyStatus_WATCH_SYNC_APPLY_STATUS_RETRY
	)
	for _, tc := range []struct {
		version           string
		progress, removal pluginv1.WatchSyncApplyStatus
	}{
		{"5.1.0", skip, skip},
		{"5.2.0", applied, skip},
		{"5.3.0", applied, applied},
		{"6.0.1", applied, applied},
		{"v5.10.0", applied, applied},
		{"5.invalid", retry, retry},
		{"", retry, retry},
	} {
		t.Run("version-"+tc.version, func(t *testing.T) {
			f := newLibraryFixtureWithWatchVersion(t, tc.version)
			srv := watchSyncServer{runtime: f.runtime(t)}
			view, err := srv.runtime.engine.View()
			if err != nil {
				t.Fatal(err)
			}
			backend, silo := newFakeBackends(t)
			for _, entry := range view.Plan.Entries {
				if entry.ShokoFileID == 17 {
					backend.items["tv"] = itemJSON("tv", false, entry.LogicalPath)
				}
			}
			auth := watchContext(silo.URL)
			auth.ConnectionSettings = map[string]string{"sync_progress": "true", "sync_ratings": "true"}
			pause := stopEvent("tv", false, 90.125, 100)
			pause.Operation = pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_SCROBBLE_PAUSE
			remove := stopEvent("tv", false, 0, 0)
			remove.Operation = pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_REMOVE_RATING
			resp, err := srv.ApplyEvents(t.Context(), &pluginv1.WatchSyncApplyEventsRequest{
				Context: auth, Events: []*pluginv1.WatchSyncEvent{pause, remove},
			})
			if err != nil || len(resp.GetResults()) != 2 {
				t.Fatal(resp, err)
			}
			for i, want := range []pluginv1.WatchSyncApplyStatus{tc.progress, tc.removal} {
				got := resp.Results[i]
				if got.Status != want || (got.Fault != nil) != (want == retry) {
					t.Errorf("event %d = %v, want %v", i, got, want)
				}
			}
			var want []string
			if tc.progress == applied {
				want = append(want, "PATCH /api/v3/File/17/Scrobble?event=pause&resumePosition=901250000")
			}
			if tc.removal == applied {
				want = append(want, `POST /api/v3/Episode/47/Vote {"Value":-1,"MaxValue":10}`)
			}
			if got := f.recordedWrites(); !slices.Equal(got, want) {
				t.Errorf("writes = %v, want %v", got, want)
			}
			if tc.progress != retry && f.watchProbes.Load() != 1 {
				t.Errorf("expected one cached probe per batch, got %d", f.watchProbes.Load())
			}
		})
	}
}

func TestWatchOptions(t *testing.T) {
	f := newLibraryFixture(t)
	rt := f.runtime(t)
	view, err := rt.engine.View()
	if err != nil {
		t.Fatal(err)
	}
	backend, silo := newFakeBackends(t)
	paths := map[int]string{}
	for _, entry := range view.Plan.Entries {
		paths[entry.ShokoSeriesID] = entry.LogicalPath
	}
	backend.items["tv"] = itemJSON("tv", false, paths[7], strings.TrimSuffix(paths[7], ".mkv")+".en.ass")
	backend.items["movie"] = itemJSON("movie", false, paths[9])
	backend.items["ambiguous"] = itemJSON("ambiguous", false, paths[7], paths[8])
	backend.items["foreign"] = itemJSON("foreign", false, testVFSFile)
	srv := watchSyncServer{runtime: rt}
	auth := watchContext(silo.URL)
	pause := pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_SCROBBLE_PAUSE
	unwatch := pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_MARK_UNWATCHED
	rate := pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_SET_RATING
	remove := pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_REMOVE_RATING
	send := func(id string, op pluginv1.WatchSyncOperation, applied bool) {
		t.Helper()
		event := stopEvent(id, false, 90.125, 100)
		event.Operation = op
		event.Rating = 8
		if id == "movie" {
			event.Media.MediaType = pluginv1.WatchSyncMediaType_WATCH_SYNC_MEDIA_TYPE_MOVIE
		}
		resp, err := srv.ApplyEvents(t.Context(), &pluginv1.WatchSyncApplyEventsRequest{Context: auth, Events: []*pluginv1.WatchSyncEvent{event}})
		want := pluginv1.WatchSyncApplyStatus_WATCH_SYNC_APPLY_STATUS_NO_CHANGE
		if applied {
			want = pluginv1.WatchSyncApplyStatus_WATCH_SYNC_APPLY_STATUS_APPLIED
		}
		if err != nil || len(resp.GetResults()) != 1 || resp.Results[0].Status != want {
			t.Fatal(resp, err)
		}
	}
	for _, op := range []pluginv1.WatchSyncOperation{pause, unwatch, rate, remove} {
		send("tv", op, false)
	}
	auth.ConnectionSettings = map[string]string{"sync_progress": "true", "sync_unwatch": "true", "sync_ratings": "true"}
	send("ambiguous", pause, false)
	send("foreign", pause, false)
	for _, id := range []string{"tv", "movie"} {
		send(id, unwatch, true)
		send(id, pause, true)
		send(id, rate, true)
		send(id, remove, true)
	}
	send("tv", pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_SCROBBLE_STOP, true)
	want := []string{
		"POST /api/v3/Episode/47/Watched/false",
		"PATCH /api/v3/File/17/Scrobble?event=pause&resumePosition=901250000",
		`POST /api/v3/Episode/47/Vote {"Value":8,"MaxValue":10}`,
		`POST /api/v3/Episode/47/Vote {"Value":-1,"MaxValue":10}`,
		"POST /api/v3/Episode/49/Watched/false",
		"PATCH /api/v3/File/19/Scrobble?event=pause&resumePosition=901250000",
		`POST /api/v3/Series/9/Vote {"Value":8,"MaxValue":10}`,
		`POST /api/v3/Series/9/Vote {"Value":-1,"MaxValue":10}`,
		"PATCH /api/v3/File/17/Scrobble?event=scrobble&resumePosition=901250000",
	}
	if got := f.recordedWrites(); !slices.Equal(got, want) {
		t.Fatal(got)
	}
}
