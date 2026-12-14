package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Ari-03-inc/shokolo/internal/config"
	"github.com/Ari-03-inc/shokolo/internal/reconcile"
	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/state"
	"github.com/Ari-03-inc/shokolo/internal/vfs"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestPreferredOrderingFromCrawlToMetadata(t *testing.T) {
	ctx := t.Context()
	const ep = `{"IDs":{"ID":42,"ParentSeries":7,"AniDB":91,"TMDB":{"Episode":[101]},"TvDB":[102]},"Name":"Episode 13","Duration":"00:24:30.5000000","AniDB":{"Type":"Normal","EpisodeNumber":13,"AirDate":"1992-10-10","Titles":[{"Name":"Return","Preferred":true,"Language":"en"},{"Name":"帰還","Language":"ja","Type":"Official"}]},"TMDB":{"Episodes":[{"Title":"TMDB title","Overviews":[{"Language":"de","Value":"Die Rückkehr"}],"UserRating":{"Value":8.5,"MaxValue":10}}]},"Images":{"Thumbnails":[{"ID":10,"Source":"TMDB","Type":"Thumbnail","Available":true}]}}`
	var edited, excluded atomic.Bool
	var versionReads, orderReads atomic.Int32
	var files []shoko.File
	episodes := []string{ep}
	root := t.TempDir()
	for i, kind := range []string{"Normal", "Special", "Credits", "", "Special"} {
		eid := 42 + i
		name := fmt.Sprintf("%d.mkv", eid)
		if i == 0 {
			name = "S01E13.mkv"
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte("media"), 0644); err != nil {
			t.Fatal(err)
		}
		files = append(files, shoko.File{ID: eid, Locations: []shoko.Location{{ManagedFolderID: 1, RelativePath: name, IsAccessible: true}}, SeriesIDs: []shoko.FileCrossReference{{SeriesID: shoko.SeriesCrossReferenceIDs{ID: id(7)}, EpisodeIDs: []shoko.EpisodeCrossReferenceIDs{{ID: id(eid)}}}}})
		if i == 0 {
			continue
		}
		e := shoko.Episode{IDs: shoko.IDs{ID: eid, ParentSeries: 7}}
		if kind != "" {
			e.AniDB = &shoko.AnimeMetadata{Type: kind, EpisodeNumber: 1}
		}
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		episodes = append(episodes, string(raw))
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/api/v3") {
		case "/Init/Version":
			versionReads.Add(1)
			fmt.Fprint(w, `{"Server":{"Version":"6.0.1"}}`)
		case "/ManagedFolder":
			fmt.Fprint(w, `[{"ID":1}]`)
		case "/ManagedFolder/1/File":
			_ = json.NewEncoder(w).Encode(files)
		case "/Series/7":
			fmt.Fprint(w, `{"IDs":{"ID":7,"MAL":[392]},"Name":"Yu Yu Hakusho","AniDB":{"Type":"TV","AirDate":"1992-10-10"}}`)
		case "/Series/7/Tags":
			if r.URL.Query().Get("filter") != "0" {
				t.Error("expected unfiltered tags")
			}
			if excluded.Load() {
				fmt.Fprint(w, `[{"Name":"Keep"},{"Name":"Hide"}]`)
			} else {
				fmt.Fprint(w, `[{"Name":"Keep","Source":"User"}]`)
			}
		case "/Series/7/Ordering/preferred":
			orderReads.Add(1)
			num := 1
			if edited.Load() {
				num = 3
			}
			fmt.Fprintf(w, `{"ID":"local:1","Groups":[{"ID":"first","SeasonNumber":1,"Name":"First arc","Episodes":[{"ID":"ani:42","ShokoEpisodeID":null,"EpisodeNumber":3},{"ShokoEpisodeID":43,"EpisodeNumber":5,"IsSpecial":true,"AirsBeforeEpisodeID":"shoko:42"}]},{"ID":"second","SeasonNumber":2,"Name":"Return arc","Episodes":[{"ShokoEpisodeID":42,"EpisodeNumber":%d}]},{"SeasonNumber":0,"IsSpecial":true,"Episodes":[{"ShokoEpisodeID":43,"EpisodeNumber":401,"IsSpecial":true}]}]}`, num)
		case "/Series/7/Episode":
			fmt.Fprintf(w, "[%s]", strings.Join(episodes, ","))
		case "/Episode/42":
			fmt.Fprint(w, ep)
		case "/User/Current":
			fmt.Fprint(w, "{}")
		default:
			t.Errorf("unexpected route %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	vfsRoot := filepath.Join(t.TempDir(), "vfs")
	raw, err := structpb.NewStruct(map[string]any{
		"base_url": server.URL, "api_key": "secret", "state_dir": t.TempDir(), "vfs_root": vfsRoot, "managed_folder_map": fmt.Sprintf(`{"1":%q}`, root),
		"include_tags": "Action, keep ", "exclude_tags": " HIDE, spoiler", "emit_external_episode_ids": false, "title_language": "ja", "overview_language": "de", "live_updates": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	rt := &runtimeServer{}
	configure := func() {
		t.Helper()
		_, err := rt.Configure(ctx, &pluginv1.ConfigureRequest{Config: []*pluginv1.ConfigEntry{{Key: "connection", Value: raw}}})
		if err != nil || rt.engine == nil {
			t.Fatal(err, rt.configErr)
		}
	}
	configure()
	defer func() { rt.reconciler.Close() }()
	out, err := rt.engine.Step(ctx, 0)
	if err != nil || len(out.Plan.Entries) != 5 || len(out.Result.Failures) > 0 {
		t.Fatal(out, err)
	}
	numbers := map[string]int32{}
	for _, entry := range out.Plan.Entries {
		if entry.ShokoEpisodeID == 42 {
			if !strings.Contains(entry.LogicalPath, "Season 02/Yu Yu Hakusho - S02E01") {
				t.Fatal(entry)
			}
			target, err := filepath.EvalSymlinks(filepath.Join(vfsRoot, entry.LogicalPath))
			if err != nil || target != filepath.Join(root, "S01E13.mkv") {
				t.Fatal(target, err)
			}
		} else {
			numbers["episode:"+strconv.Itoa(entry.ShokoEpisodeID)] = int32(entry.EpisodeNumber)
		}
	}
	if numbers["episode:43"] != 401 || numbers["episode:46"] != 1 || numbers["episode:44"] != 2 || numbers["episode:45"] != 3 {
		t.Fatal(numbers)
	}
	// Reopen the database after the upstream ordering has changed. No RPC
	// should pick up the new coordinates until Apply has published them.
	edited.Store(true)
	configure()
	view, err := rt.engine.View()
	if err != nil || len(view.Snapshot.SeriesOrderings[7].Groups) != 3 || len(view.Snapshot.SeriesTags[7]) != 1 {
		t.Fatal(view, err)
	}
	m := &metadataServer{runtime: rt}
	seasons, err := m.GetSeasons(ctx, &pluginv1.GetSeasonsRequest{SeriesProviderId: "series:7"})
	if err != nil || len(seasons.GetSeasons()) != 3 || seasons.Seasons[0].Title != "First arc" || seasons.Seasons[1].Title != "Return arc" || seasons.Seasons[2].Title != "Specials" {
		t.Fatal(seasons, err)
	}
	specials, err := m.GetEpisodes(ctx, &pluginv1.GetEpisodesRequest{SeriesProviderId: "series:7"})
	if err != nil || len(specials.GetEpisodes()) != len(numbers) {
		t.Fatal(specials, err)
	}
	for _, record := range specials.Episodes {
		if numbers[record.ProviderId] != record.EpisodeNumber {
			t.Fatal(record, numbers)
		}
		delete(numbers, record.ProviderId)
	}
	check := func(n int32) {
		t.Helper()
		list, err := m.GetEpisodes(ctx, &pluginv1.GetEpisodesRequest{SeriesProviderId: "series:7", SeasonNumber: 2})
		if err != nil || len(list.GetEpisodes()) != 1 {
			t.Fatal(list, err)
		}
		r := list.Episodes[0]
		if r.EpisodeNumber != n || r.Title != "帰還" || r.Overview != "Die Rückkehr" || r.Runtime != 24 || r.AirDate != "1992-10-10" || r.StillPath == "" || len(r.ProviderIds.Fields) != 2 {
			t.Fatal(r)
		}
	}
	check(1)
	item, err := m.GetMetadata(ctx, &pluginv1.GetMetadataRequest{ProviderId: "episode:42", ItemType: "episode"})
	if err != nil || item.Item.Runtime != 24 || item.Item.FirstAirDate != "1992-10-10" || item.Item.BackdropPath != "shokolo://image/TMDB/Thumbnail/10" || item.Item.Ratings.AsMap()["tmdb"] != 8.5 || !maps.Equal(stringMap(item.Item.ProviderIds), map[string]string{"shoko_series": "7", "shoko_episode": "42"}) {
		t.Fatal(item, err)
	}
	if orderReads.Load() != 1 {
		t.Fatal("RPC read unpublished ordering")
	}
	if _, err = rt.engine.Apply(ctx, reconcile.Changes{Series: []int{7}}); err != nil {
		t.Fatal(err)
	}
	check(3)
	if versionReads.Load() != 2 || orderReads.Load() != 2 {
		t.Fatal(versionReads.Load(), orderReads.Load())
	}
	excluded.Store(true)
	if _, err = rt.engine.Apply(ctx, reconcile.Changes{Series: []int{7}}); !errors.Is(err, vfs.ErrMassDeletionBlocked) {
		t.Fatal(err)
	}
	rt.crawlErr = fmt.Errorf("previous background crawl: %w", err)
	input, err := structpb.NewStruct(map[string]any{"force_mass_delete": true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = (&scheduledTaskServer{runtime: rt}).Run(ctx, &pluginv1.RunScheduledTaskRequest{TaskKey: "reconcile", Input: input}); err != nil {
		t.Fatal(err)
	}
	view, err = rt.engine.View()
	if err != nil || len(view.Plan.Entries) != 0 || len(view.Plan.Diagnostics) != 1 || !strings.Contains(view.Plan.Diagnostics[0].Message, "exclude_tags") {
		t.Fatal(view, err)
	}
	for k, slot := range view.Plan.Slots {
		if k.Kind == state.Season && !slot.Tombstone {
			t.Fatal(slot)
		}
	}
}

func TestEpisodeTitlesAndOneToOneIDs(t *testing.T) {
	ep := shoko.Episode{IDs: shoko.IDs{ID: 7, ParentSeries: 1, MAL: []int{1}, TvDB: []int{2, 3}, IMDB: []string{"tt1", "tt2"}, TMDB: shoko.TMDBIDs{Episode: []int{4, 5}, Show: []int{8, 9}}}, AniDB: &shoko.AnimeMetadata{Titles: []shoko.Title{
		{Name: "TBA", Preferred: true}, {Name: "Alias"}, {Name: "Main", Type: "Main"}, {Name: "Official", Language: "en", Type: "Official"}, {Name: "Preferred", Preferred: true},
	}}}
	for _, name := range []string{"Episode 1", "Special 1", "OVA 1", "Credits 1", "Trailer 1", "Episode S1", "第1話", "Folge 1", "TBA", "TBD", ""} {
		ep.Name = name
		if got := episodeTitle(ep); got != "Preferred" {
			t.Errorf("%q resolved to %q", name, got)
		}
	}
	ep.Name = "Shoko title"
	if episodeTitle(ep) != ep.Name {
		t.Fatal(ep)
	}
	if got, _ := resolveTitle(ep, nil, "en-US"); got != "Official" {
		t.Fatal(got)
	}
	if got, _ := resolveTitle(ep, []shoko.TMDBEpisode{{Titles: []shoko.Title{{Name: "Anfang", Language: "de"}}}}, "de"); got != "Anfang" {
		t.Fatal(got)
	}
	series := shoko.Series{IDs: ep.IDs, Name: " Series "}
	group := shoko.Group{IDs: shoko.GroupIDs{ID: 3}, SortName: "Group, The"}
	for _, ids := range []map[string]string{episodeIDs(ep), seriesIDs(series), groupIDs(group, series)} {
		if ids["mal"] != "1" || ids["tmdb"] != "" || ids["tvdb"] != "" || ids["imdb"] != "" {
			t.Fatal(ids)
		}
	}
	if len(groupIDs(group, series, shoko.Series{IDs: shoko.IDs{ID: 2}})) != 1 {
		t.Fatal("ambiguous group IDs")
	}
	if groupMetadata(group, "series", 0).SortTitle != "Group, The" || seriesMetadata(series, "series").SortTitle != "Series" {
		t.Fatal("sort titles")
	}
}

func TestMergeDespiteMemberFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v3/Series/2/") {
			w.WriteHeader(500)
			return
		}
		switch filepath.Base(r.URL.Path) {
		case "Tags":
			fmt.Fprint(w, `[{"Name":"adventure"}]`)
		case "Cast":
			fmt.Fprint(w, `[{"RoleName":"CharacterDesign","Staff":{"Name":"Designer"}}]`)
		case "Show":
			fmt.Fprint(w, `[{"ContentRatings":[{"Rating":"TV-14","Country":"US"}]}]`)
		}
	}))
	defer server.Close()
	c, err := shoko.NewClient(shoko.Config{BaseURL: server.URL, APIKey: "key"})
	if err != nil {
		t.Fatal(err)
	}
	var item pluginv1.MetadataItem
	err = addShowDetails(t.Context(), c, &item, []shoko.Series{{IDs: shoko.IDs{ID: 1}}, {IDs: shoko.IDs{ID: 2}}}, 1, metadataNow, config.Connection{})
	if err != nil || !slices.Equal(item.Genres, []string{"Adventure"}) || len(item.People) != 1 || item.People[0].Kind != "character_designer" || item.ContentRating != "TV-14" {
		t.Fatal(&item, err)
	}
}

func TestLinkedEpisodeTranslationFallback(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/api/v3/Episode/7/TMDB/Episode" || !slices.Equal(r.URL.Query()["include"], []string{"Titles", "Overviews"}) {
			t.Error(r.URL)
		}
		fmt.Fprint(w, `[{"Titles":[{"Name":"Anfang","Language":"de"}],"Overviews":[{"Language":"fr","Value":"Le début"}]}]`)
	}))
	defer server.Close()
	c, err := shoko.NewClient(shoko.Config{BaseURL: server.URL, APIKey: "key"})
	if err != nil {
		t.Fatal(err)
	}
	ep := shoko.Episode{IDs: shoko.IDs{ID: 7, TMDB: shoko.TMDBIDs{Episode: []int{9}}}, Name: "Episode 1", AniDB: &shoko.AnimeMetadata{Titles: []shoko.Title{{Name: "Beginning", Language: "en"}}}}
	cfg := config.Connection{TitleLanguage: "de-DE", OverviewLanguage: "fr"}
	record := episodeRecord(1, 1, ep, cfg)
	for range 2 {
		fillEpisodeTranslations(t.Context(), c, ep, record, cfg)
	}
	if record.Title != "Anfang" || record.TitleLanguage != "de" || record.Overview != "Le début" || record.OverviewLanguage != "fr" || requests.Load() != 1 {
		t.Fatal(record, requests.Load())
	}
}

func TestPreferredFallbackAndMultiLinkedWatchImport(t *testing.T) {
	const omitted = `{"IDs":{"ID":42,"ParentSeries":7,"TMDB":{"Episode":[7001,7002]}},"AniDB":{"Type":"Normal","EpisodeNumber":1},"Watched":"2026-11-01T20:15:00Z"}`
	const ordered = `{"IDs":{"ID":43,"ParentSeries":7,"TMDB":{"Episode":[7003]}},"AniDB":{"Type":"Normal","EpisodeNumber":2}}`
	var probes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/Init/Version":
			if probes.Add(1) == 1 {
				http.Error(w, "offline", http.StatusInternalServerError)
				return
			}
			fmt.Fprint(w, `{"Server":{"Version":"6.0"}}`)
		case "/api/v3/Series/7":
			fmt.Fprint(w, `{"IDs":{"ID":7},"AniDB":{"Type":"TV"}}`)
		case "/api/v3/Series/7/Ordering/preferred":
			fmt.Fprint(w, `{"Groups":[{"ID":"first","SeasonNumber":1,"Episodes":[{"ShokoEpisodeID":43,"EpisodeNumber":1}]}]}`)
		case "/api/v3/Series/7/Episode":
			fmt.Fprintf(w, "[%s,%s]", omitted, ordered)
		case "/api/v3/Episode":
			fmt.Fprintf(w, `{"Total":1,"List":[%s]}`, omitted)
		default:
			t.Error(r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	watch := configuredWatchSync(t, server.URL)
	watch.runtime.cfg.EmitExternalEpisodeIDs = true
	metadata := &metadataServer{runtime: watch.runtime}
	req := &pluginv1.GetEpisodesRequest{SeriesProviderId: "series:7", SeasonNumber: 1}
	if _, err := metadata.GetEpisodes(t.Context(), req); err == nil {
		t.Fatal("preview ignored a failed version probe")
	}
	list, err := metadata.GetEpisodes(t.Context(), req)
	if err != nil || len(list.GetEpisodes()) != 2 {
		t.Fatal(list, err)
	}
	first, second := list.Episodes[0], list.Episodes[1]
	if first.ProviderId != "episode:43" || first.EpisodeNumber != 1 || second.ProviderId != "episode:42" || second.EpisodeNumber != 2 {
		t.Fatal(list)
	}
	if stringMap(first.ProviderIds)["tmdb"] != "7003" || second.ProviderIds.GetFields()["tmdb"] != nil {
		t.Fatal(first.ProviderIds, second.ProviderIds)
	}
	remote, err := watch.ListRemoteState(t.Context(), &pluginv1.WatchSyncListRemoteStateRequest{Context: listContext(server.URL, true)})
	if err != nil || remote.GetFault() != nil || len(remote.GetItems()) != 1 || remote.Items[0].ProviderItemKey != "episode:42" ||
		!maps.Equal(remote.Items[0].Media.ExternalIds, map[string]string{"tmdb": "7001"}) {
		t.Fatal(remote, err)
	}
}
