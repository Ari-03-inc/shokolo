package main

import (
	"context"
	"embed"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"
)

// The fixture payloads are intentionally redacted and small. Keeping them as
// files makes API-shape changes visible in review instead of hiding a large
// JSON literal in the test.
//
//go:embed testdata/shoko/*.json
var shokoFixtures embed.FS

func TestEndToEndFixtureReconcileAndScanJournal(t *testing.T) {
	const apiKey = "fixture-api-key"
	sourceRoot := filepath.Join(t.TempDir(), "source")
	outputRoot := filepath.Join(t.TempDir(), "vfs")
	for _, relative := range []string{
		"redacted-release/fixture-pack.mkv",
		"redacted-release/fixture-episode-03.mkv",
	} {
		path := filepath.Join(sourceRoot, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("redacted media fixture"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("apikey") != apiKey {
			http.Error(w, "bad api key", http.StatusUnauthorized)
			return
		}
		var fixture string
		switch r.URL.Path {
		case "/api/v3/Init/Version":
			fmt.Fprint(w, `{"Server":{"Version":"5.2"}}`)
			return
		case "/api/v3/ManagedFolder":
			fixture = "managed_folders.json"
		case "/api/v3/ManagedFolder/1/File":
			fixture = "managed_folder_1_files.json"
		case "/api/v3/Series/7":
			fixture = "series_7.json"
		case "/api/v3/Series/7/Episode":
			fixture = "series_7_episodes.json"
		case "/api/v3/Episode/42":
			fixture = "episode_42.json"
		default:
			http.NotFound(w, r)
			return
		}
		data, err := shokoFixtures.ReadFile("testdata/shoko/" + fixture)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	}))
	defer server.Close()

	configValue, err := structpb.NewStruct(map[string]any{
		"base_url":           server.URL,
		"api_key":            apiKey,
		"state_dir":          t.TempDir(),
		"vfs_root":           outputRoot,
		"managed_folder_map": fmt.Sprintf(`{"1":%q}`, sourceRoot),
	})
	if err != nil {
		t.Fatal(err)
	}

	runtime := &runtimeServer{}
	if _, err := runtime.Configure(context.Background(), &pluginv1.ConfigureRequest{
		Config: []*pluginv1.ConfigEntry{{Key: "connection", Value: configValue}},
	}); err != nil {
		t.Fatalf("configure runtime: %v", err)
	}
	t.Cleanup(func() { waitForThemeSync(t, runtime); runtime.reconciler.Close() })
	scheduled := &scheduledTaskServer{runtime: runtime}
	scanner := &scanSourceServer{runtime: runtime}

	dryRunInput, err := structpb.NewStruct(map[string]any{"dry_run": true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scheduled.Run(context.Background(), &pluginv1.RunScheduledTaskRequest{
		TaskKey: "reconcile",
		Input:   dryRunInput,
	}); err != nil {
		t.Fatalf("dry-run reconcile: %v", err)
	}
	initial, err := scanner.PollChanges(context.Background(), &pluginv1.PollChangesRequest{CapabilityId: "shokolo"})
	if err != nil {
		t.Fatalf("initial PollChanges: %v", err)
	}
	if len(initial.GetSourcePaths()) != 0 || !strings.HasSuffix(initial.GetNextMarker(), ":0") {
		t.Fatalf("dry-run journal state = paths %v, marker %q", initial.GetSourcePaths(), initial.GetNextMarker())
	}

	realRun, err := scheduled.Run(context.Background(), &pluginv1.RunScheduledTaskRequest{TaskKey: "reconcile"})
	if err != nil {
		t.Fatalf("real reconcile: %v", err)
	}
	if got := realRun.GetOutput().AsMap()["action_count"]; got != float64(3) {
		t.Fatalf("real reconcile action_count = %#v, want 3", got)
	}

	linkOne := filepath.Join(outputRoot, "Series", "Fixture Show", "Season 01", "Fixture Show - S01E01 [Shoko TMDB=70007] [Shoko Series=7] [AniDB Anime=7007] [Shoko Episode=42] [Shoko File=100].mkv")
	linkTwo := filepath.Join(outputRoot, "Series", "Fixture Show", "Season 01", "Fixture Show - S01E02 [Shoko TMDB=70007] [Shoko Series=7] [AniDB Anime=7007] [Shoko Episode=43] [Shoko File=100].mkv")
	linkThree := filepath.Join(outputRoot, "Series", "Fixture Show", "Season 01", "Fixture Show - S01E03 [Shoko TMDB=70007] [Shoko Series=7] [AniDB Anime=7007] [Shoko Episode=44] [Shoko File=101].mkv")
	for _, link := range []string{linkOne, linkTwo, linkThree} {
		info, err := os.Lstat(link)
		if err != nil {
			t.Fatalf("lstat %q: %v", link, err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%q is %s, want symlink", link, info.Mode())
		}
	}
	packTarget := filepath.Join(sourceRoot, "redacted-release", "fixture-pack.mkv")
	for _, link := range []string{linkOne, linkTwo} {
		resolved, err := filepath.EvalSymlinks(link)
		if err != nil {
			t.Fatalf("resolve %q: %v", link, err)
		}
		if resolved != packTarget {
			t.Fatalf("%q resolves to %q, want %q", link, resolved, packTarget)
		}
	}

	metadata, err := (&metadataServer{runtime: runtime}).GetMetadata(context.Background(), &pluginv1.GetMetadataRequest{
		ItemType: "episode",
		FilePath: linkOne,
	})
	if err != nil {
		t.Fatalf("metadata from generated path: %v", err)
	}
	if metadata.GetItem().GetTitle() != "Fixture episode one / Fixture episode two" || metadata.GetItem().GetProviderIds().AsMap()["shoko_episode"] != "42" {
		t.Fatalf("metadata from generated path = %#v", metadata.GetItem())
	}

	changeResponse, err := scanner.PollChanges(context.Background(), &pluginv1.PollChangesRequest{
		CapabilityId: "shokolo",
		Marker:       initial.GetNextMarker(),
	})
	if err != nil {
		t.Fatalf("PollChanges after reconcile: %v", err)
	}
	marker := changeResponse.GetNextMarker()
	changes := changeResponse.GetSourcePaths()
	sort.Strings(changes)
	wantPaths := []string{linkOne, linkTwo, linkThree}
	sort.Strings(wantPaths)
	if len(changes) != len(wantPaths) {
		t.Fatalf("changed paths = %v, want %v", changes, wantPaths)
	}
	for i := range wantPaths {
		if changes[i] != wantPaths[i] {
			t.Fatalf("changed paths = %v, want %v", changes, wantPaths)
		}
	}
	if marker == "" || marker == initial.GetNextMarker() {
		t.Fatalf("marker after reconcile = %q, initial = %q", marker, initial.GetNextMarker())
	}

	// A fresh runtime/reconciler instance replays the same committed journal
	// window, proving that the marker is backed by SQLite rather than process
	// memory.
	restarted := &runtimeServer{}
	if _, err := restarted.Configure(context.Background(), &pluginv1.ConfigureRequest{
		Config: []*pluginv1.ConfigEntry{{Key: "connection", Value: configValue}},
	}); err != nil {
		t.Fatalf("configure restarted runtime: %v", err)
	}
	t.Cleanup(func() { waitForThemeSync(t, restarted); restarted.reconciler.Close() })
	replayedResponse, err := (&scanSourceServer{runtime: restarted}).PollChanges(context.Background(), &pluginv1.PollChangesRequest{
		CapabilityId: "shokolo",
		Marker:       initial.GetNextMarker(),
	})
	if err != nil {
		t.Fatalf("replay PollChanges: %v", err)
	}
	if replayedResponse.GetNextMarker() != marker || len(replayedResponse.GetSourcePaths()) != len(wantPaths) {
		t.Fatalf("replay = paths %v, marker %q; want paths %v, marker %q", replayedResponse.GetSourcePaths(), replayedResponse.GetNextMarker(), wantPaths, marker)
	}
}

func TestMovieScanMetadataAndImages(t *testing.T) {
	const poster = "11111111-1111-4111-8111-111111111111"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/Init/Version":
			fmt.Fprint(w, `{"Server":{"Version":"6.0"}}`)
		case "/api/v3/ManagedFolder":
			fmt.Fprint(w, `[{"ID":1}]`)
		case "/api/v3/ManagedFolder/1/File":
			fmt.Fprint(w, `{"Total":1,"List":[{"ID":9,"Locations":[{"ManagedFolderID":1,"RelativePath":"Show/ep1.mkv","IsAccessible":true}],"SeriesIDs":[{"SeriesID":{"ID":7},"EpisodeIDs":[{"ID":42}]}]}]}`)
		case "/api/v3/Series/7":
			fmt.Fprintf(w, `{"IDs":{"ID":7,"AniDB":11863,"TvDB":[101],"TMDB":{"Show":[202],"Movie":[372058]}},
 "Name":"Your Name.","Description":"[b]Shoko synopsis[/b]","AniDB":{"Type":"Movie","Titles":[{"Name":"君の名は。","Language":"ja","Type":"Main"}],"AirDate":"2016-08-26","Rating":{"Value":850,"MaxValue":1000}},
 "Images":{"Posters":[{"UID":%q,"Available":true}],"Backdrops":[{"UID":"22222222-2222-4222-8222-222222222222","Available":true}],"Logos":[{"UID":"33333333-3333-4333-8333-333333333333","Available":true}]}}`, poster)
		case "/api/v3/Series/7/Episode":
			fmt.Fprint(w, `[{"IDs":{"ID":42,"ParentSeries":7},"AniDB":{"Type":"Normal","EpisodeNumber":1}}]`)
		case "/api/v3/Series/7/Tags":
			fmt.Fprint(w, `[{"Name":"drama"}]`)
		case "/api/v3/Series/7/Cast":
			fmt.Fprint(w, `[{"Staff":{"Name":"CoMix Wave Films","Type":"Company"},"RoleName":"Studio","RoleDetails":"Animation Work"},{"Staff":{"Name":"Makoto Shinkai"},"RoleName":"Director"}]`)
		case "/api/v3/Series/7/TMDB/Movie":
			fmt.Fprint(w, `[{"ID":372058,"Title":"Your Name.","Overview":"TMDB overview","ReleasedAt":"2016-08-26","Runtime":"01:46:00","ContentRatings":[{"Country":"US","Rating":"PG"},{"Country":"US","Rating":"PG-13"},{"Country":"CA","Rating":"R"}],"UserRating":{"Value":8.4,"MaxValue":10,"Votes":123}}]`)
		case "/api/v3/Episode":
			fmt.Fprint(w, `{"Total":1,"List":[{"IDs":{"ID":42,"ParentSeries":7,"TvDB":[101]},"AniDB":{"Type":"Normal"},"Watched":"2026-11-01T20:15:00Z"}]}`)
		default:
			t.Errorf("unexpected movie request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	source, target := mediaFixture(t)
	root := filepath.Join(t.TempDir(), "vfs")
	rt := configuredRuntime(t, server.URL, compatAPIKey, fmt.Sprintf(`{"1":%q}`, source), root)
	ctx := t.Context()
	if _, err := rt.engine.Step(ctx, 0); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "Movies/Your Name. (2016)/Your Name. (2016) [Shoko Movie=7] [AniDB Anime=11863] [Shoko Episode=42] [Shoko File=9].mkv")
	if got, err := filepath.EvalSymlinks(link); err != nil || got != target {
		t.Fatal(got, err)
	}
	metadata := metadataServer{runtime: rt}
	search, err := metadata.Search(ctx, &pluginv1.SearchMetadataRequest{ProviderIds: stringStruct(map[string]string{"_filepath": link, "shoko_group": "5"})})
	if err != nil || len(search.GetResults()) != 1 {
		t.Fatal(search, err)
	}
	hit := search.Results[0]
	if hit.ProviderId != "movie:7" || hit.Title != "Your Name." || hit.ItemType != "movie" || hit.ImageUrl != shokoImageScheme+poster || hit.Year != 2016 {
		t.Fatal(hit)
	}
	ids := stringMap(hit.ProviderIds)
	if ids["shoko_series"] != "7" || ids["shoko_movie"] != "7" || ids["anidb"] != "11863" || ids["tmdb"] != "372058" || ids["tvdb"] != "" || ids["shoko_group"] != "" {
		t.Fatal(ids)
	}
	legacy := stringStruct(map[string]string{"shoko_group": "5", "shoko_series": "7"})
	for _, req := range []*pluginv1.GetMetadataRequest{
		{ProviderId: hit.ProviderId, ProviderIds: legacy},
		{ProviderId: "group:5", ItemType: "movie", ProviderIds: legacy},
		{ProviderId: "group:5", FilePath: link},
	} {
		response, err := metadata.GetMetadata(ctx, req)
		item := response.GetItem()
		if err != nil || item.GetProviderId() != "movie:7" || item.ItemType != "movie" || item.Title != "Your Name." || item.OriginalTitle != "君の名は。" || item.Year != 2016 || item.ReleaseDate != "2016-08-26" || item.Runtime != 106 || item.OriginalLanguage != "ja" || item.Tagline != "" || item.ContentRating != "PG-13" || item.Overview != "Shoko synopsis" {
			t.Fatal(item, err)
		}
		if item.PosterPath != hit.ImageUrl || item.BackdropPath == "" || item.LogoPath == "" || strings.Join(item.Genres, ",") != "Drama" || strings.Join(item.Studios, ",") != "CoMix Wave Films" || len(item.People) != 1 || item.People[0].Name != "Makoto Shinkai" {
			t.Fatal(item)
		}
		if got := stringMap(item.ProviderIds); got["tmdb"] != "372058" || got["tvdb"] != "" || got["shoko_movie"] != "7" {
			t.Fatal(got)
		}
		sources := item.Ratings.GetFields()["sources"].GetStructValue().GetFields()
		if sources["anidb"].GetStructValue().GetFields()["score"].GetNumberValue() != 85 || sources["tmdb"].GetStructValue().GetFields()["score"].GetNumberValue() != 84 {
			t.Fatal(item.Ratings)
		}
	}
	for _, req := range []*pluginv1.GetImagesRequest{{ProviderId: hit.ProviderId, ProviderIds: legacy}, {ItemType: "movie", ProviderId: "group:5", ProviderIds: legacy}} {
		gallery, err := metadata.GetImages(ctx, req)
		if err != nil || len(gallery.GetImages()) != 3 || gallery.Images[0].Url != hit.ImageUrl {
			t.Fatal(gallery, err)
		}
	}
	seasons, err := metadata.GetSeasons(ctx, &pluginv1.GetSeasonsRequest{SeriesProviderId: hit.ProviderId, ProviderIds: legacy})
	if err != nil || len(seasons.GetSeasons()) > 0 {
		t.Fatal(seasons, err)
	}
	// Watched episodes may have no direct movie link. Recover it from the committed series.
	sync := watchSyncServer{runtime: rt}
	state, err := sync.ListRemoteState(ctx, &pluginv1.WatchSyncListRemoteStateRequest{Context: listContext(server.URL, true)})
	if err != nil || len(state.GetItems()) != 1 || state.Items[0].Media.MediaType != pluginv1.WatchSyncMediaType_WATCH_SYNC_MEDIA_TYPE_MOVIE || state.Items[0].Media.ExternalIds["tmdb"] != "372058" {
		t.Fatal(state, err)
	}
}

func TestStackedMoviePlaybackAndMarkers(t *testing.T) {
	backends, silo := newFakeBackends(t)
	unwatched := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/Episode/42/Watched/false", "/api/v3/Episode/43/Watched/false":
			if r.Method != "POST" || r.Header.Get("apikey") != testShokoUserKey {
				t.Error("invalid unwatch request")
			}
			unwatched <- r.URL.Path
			w.WriteHeader(204)
		case "/api/v3/Init/Version":
			fmt.Fprint(w, `{"Server":{"Version":"6.0"}}`)
		case "/api/v3/ManagedFolder":
			fmt.Fprint(w, `[{"ID":1}]`)
		case "/api/v3/ManagedFolder/1/File":
			fmt.Fprint(w, `{"Total":3,"List":[
				{"ID":9,"Size":5,"Locations":[{"ManagedFolderID":1,"RelativePath":"Show/ep1.mkv","IsAccessible":true}],"SeriesIDs":[{"SeriesID":{"ID":7},"EpisodeIDs":[{"ID":42}]}]},
				{"ID":10,"Size":6,"Locations":[{"ManagedFolderID":1,"RelativePath":"Show/ep2.mkv","IsAccessible":true}],"SeriesIDs":[{"SeriesID":{"ID":7},"EpisodeIDs":[{"ID":43}]}]},
				{"ID":11,"Size":11,"Locations":[{"ManagedFolderID":1,"RelativePath":"Show/full.mkv","IsAccessible":true}],"SeriesIDs":[{"SeriesID":{"ID":7},"EpisodeIDs":[{"ID":42},{"ID":43}]}]}
			]}`)
		case "/api/v3/Series/7":
			fmt.Fprint(w, `{"IDs":{"ID":7,"AniDB":11863},"Name":"Film","AniDB":{"Type":"Movie"}}`)
		case "/api/v3/Series/7/Episode":
			fmt.Fprint(w, `[{"IDs":{"ID":42,"ParentSeries":7},"AniDB":{"Type":"Normal","EpisodeNumber":1}},{"IDs":{"ID":43,"ParentSeries":7},"AniDB":{"Type":"Normal","EpisodeNumber":2}}]`)
		default:
			backends.serve(w, r)
		}
	}))
	defer server.Close()
	source, target := mediaFixture(t)
	for name, data := range map[string]string{"ep2.mkv": "video2", "full.mkv": "videovideo2"} {
		if err := os.WriteFile(filepath.Join(filepath.Dir(target), name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rt := configuredRuntime(t, server.URL, compatAPIKey, fmt.Sprintf(`{"1":%q}`, source), filepath.Join(t.TempDir(), "vfs"))
	if _, err := rt.engine.Step(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	view, err := rt.engine.View()
	if err != nil || len(view.Plan.Entries) != 3 {
		t.Fatal(view, err)
	}
	paths := make(map[int]string)
	for _, e := range view.Plan.Entries {
		paths[e.PartNumber] = filepath.Join("/silo", e.LogicalPath)
	}
	if !strings.Contains(paths[1], " - pt1 ") || strings.Contains(paths[1], "Shoko Episode") {
		t.Fatal(paths)
	}
	srv := &watchSyncServer{runtime: rt}
	for i, event := range []*pluginv1.WatchSyncEvent{stopEvent("play", true, 99, 100), exportEvent("history", "export"), stopEvent("full", true, 99, 100)} {
		event.Media.MediaType = pluginv1.WatchSyncMediaType_WATCH_SYNC_MEDIA_TYPE_MOVIE
		id := event.Media.MediaItemId
		path := []string{paths[1], filepath.Base(paths[2]), paths[0]}[i]
		backends.items[id] = strings.Replace(itemJSON(id, true, path), `"type":"episode"`, `"type":"movie"`, 1)
		if got := applyOne(t, srv, silo.URL, event); got.Status != pluginv1.WatchSyncApplyStatus_WATCH_SYNC_APPLY_STATUS_APPLIED {
			t.Fatal(got)
		}
	}
	if got := strings.Join(backends.markedEpisodes(), ","); got != "42,43,42,43,42,43" {
		t.Fatal(got)
	}
	// Even the first part sent on its own does not identify one resume timeline.
	auth := watchContext(silo.URL)
	auth.ConnectionSettings = map[string]string{"sync_progress": "true", "sync_unwatch": "true"}
	for _, id := range []string{"play", "full"} {
		pause := stopEvent(id, false, 90, 200)
		pause.Operation = pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_SCROBBLE_PAUSE
		pause.Media.MediaType = pluginv1.WatchSyncMediaType_WATCH_SYNC_MEDIA_TYPE_MOVIE
		response, err := srv.ApplyEvents(t.Context(), &pluginv1.WatchSyncApplyEventsRequest{Context: auth, Events: []*pluginv1.WatchSyncEvent{pause}})
		if err != nil || len(response.GetResults()) != 1 || response.Results[0].Status != pluginv1.WatchSyncApplyStatus_WATCH_SYNC_APPLY_STATUS_NO_CHANGE {
			t.Fatal(response, err)
		}
	}
	clearEvent := stopEvent("play", false, 0, 200)
	clearEvent.Operation = pluginv1.WatchSyncOperation_WATCH_SYNC_OPERATION_MARK_UNWATCHED
	clearEvent.Media.MediaType = pluginv1.WatchSyncMediaType_WATCH_SYNC_MEDIA_TYPE_MOVIE
	response, err := srv.ApplyEvents(t.Context(), &pluginv1.WatchSyncApplyEventsRequest{Context: auth, Events: []*pluginv1.WatchSyncEvent{clearEvent}})
	if err != nil || len(response.GetResults()) != 1 || response.Results[0].Status != pluginv1.WatchSyncApplyStatus_WATCH_SYNC_APPLY_STATUS_APPLIED {
		t.Fatal(response, err)
	}
	if len(unwatched) != 2 || <-unwatched != "/api/v3/Episode/42/Watched/false" || <-unwatched != "/api/v3/Episode/43/Watched/false" {
		t.Fatal("expected both episodes to be marked unwatched")
	}
	markers := markerServer{runtime: rt}
	for _, req := range []*pluginv1.FetchMarkersRequest{
		{ItemType: "movie", Metadata: stringStruct(map[string]string{"_filepath": paths[2]})},
		{ItemType: "movie", FileSize: 5},
		{ItemType: "movie", FileSize: 11},
	} {
		got := markers.findAniDBEpisodes(req, true)
		if len(got) != 2 || got[0].anime != 11863 || got[0].number != 1 || got[1].number != 2 {
			t.Fatal(got)
		}
	}
}
