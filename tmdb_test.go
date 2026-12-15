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
	"time"

	"github.com/Ari-03-inc/shokolo/internal/config"
	"github.com/Ari-03-inc/shokolo/internal/reconcile"
	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/state"
	"github.com/Ari-03-inc/shokolo/internal/topology"
	"github.com/Ari-03-inc/shokolo/internal/vfs"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"
)

const apothecary = "The Apothecary Diaries"

func apothecaryFixture(t *testing.T) (config.Connection, *atomic.Int32, *atomic.Bool) {
	t.Helper()
	source := t.TempDir()
	var calls atomic.Int32
	var updated atomic.Bool
	var files []shoko.File
	series := map[int]shoko.Series{}
	episodes := map[int][]shoko.Episode{}
	var refs []shoko.TMDBEpisodeXRef
	var mapped []shoko.TMDBEpisode
	poster := func(id int) shoko.Images {
		return shoko.Images{Posters: []shoko.Image{{Available: true, Type: "Poster", Source: "TMDB", ID: id}}}
	}
	en := func(name string) []shoko.Title { return []shoko.Title{{Name: name, Language: "en"}} }
	overview := func(name string) []shoko.Overview { return []shoko.Overview{{Value: name, Language: "en"}} }
	for i := range 48 {
		sid, eid := 47-i/24, i+1
		year := 2023 + 2*(i/24)
		series[sid] = shoko.Series{
			IDs:   shoko.IDs{ID: sid, ParentGroup: 5, TMDB: shoko.TMDBIDs{Show: []int{123}}},
			Name:  fmt.Sprintf("Part %d", year),
			AniDB: &shoko.AnimeMetadata{Type: "TV", AirDate: strconv.Itoa(year), Rating: &shoko.Rating{Value: 800, MaxValue: 1000}},
		}
		name := fmt.Sprintf("%d.mkv", eid)
		if err := os.WriteFile(filepath.Join(source, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		files = append(files, shoko.File{
			ID:        eid,
			Locations: []shoko.Location{{ManagedFolderID: 1, IsAccessible: true, RelativePath: name}},
			SeriesIDs: []shoko.FileCrossReference{{SeriesID: shoko.SeriesCrossReferenceIDs{ID: &sid}, EpisodeIDs: []shoko.EpisodeCrossReferenceIDs{{ID: &eid}}}},
		})
		episodes[sid] = append(episodes[sid], shoko.Episode{
			IDs:   shoko.IDs{ID: eid, ParentSeries: sid, AniDB: eid + 100},
			Name:  "source",
			AniDB: &shoko.AnimeMetadata{Type: "Normal", EpisodeNumber: i%24 + 1},
		})
		refs = append(refs, shoko.TMDBEpisodeXRef{AnidbEpisodeID: eid + 100, TmdbShowID: 123, TmdbEpisodeID: eid + 200})
		tvdb := eid + 300
		mapped = append(mapped, shoko.TMDBEpisode{
			ID:            eid + 200,
			ShowID:        123,
			SeasonNumber:  1 + i/24,
			EpisodeNumber: i%24 + 1,
			TvdbEpisodeID: &tvdb,
			Title:         "default",
			Titles:        en(fmt.Sprintf("Chapter %d", eid)),
			Overviews:     overview("Story"),
			Runtime:       24,
			AiredAt:       fmt.Sprintf("%d-01-%02d", year, i%24+1),
			UserRating:    &shoko.Rating{Value: 9, MaxValue: 10},
			Images:        shoko.Images{Backdrops: []shoko.Image{{Available: true, Type: "Backdrop", Source: "TMDB", ID: eid}}},
		})
	}
	// The last release contains two consecutive mapped episodes.
	files[46].SeriesIDs[0].EpisodeIDs = append(files[46].SeriesIDs[0].EpisodeIDs, files[47].SeriesIDs[0].EpisodeIDs...)
	files = files[:47]
	episodes[46][22].Name = "Episode 23"
	episodes[46][22].AniDB.Titles = en("Episode 23")
	episodes[46][23].AniDB.Titles = en("Finale")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v3")
		seriesID, _ := strconv.Atoi(strings.SplitN(strings.TrimPrefix(path, "/Series/"), "/", 2)[0])
		aired := r.URL.Query().Get("alternateOrderingID") == "default"
		write := func(data any) {
			if err := json.NewEncoder(w).Encode(data); err != nil {
				t.Error(err)
			}
		}
		switch path {
		case "/Init/Version":
			fmt.Fprint(w, `{"Server":{"Version":"6.0"}}`)
		case "/ManagedFolder":
			fmt.Fprint(w, `[{"ID":1}]`)
		case "/ManagedFolder/1/File":
			write(files)
		case "/Group/5":
			fmt.Fprint(w, `{"IDs":{"ID":5},"Name":"Old group"}`)
		case "/Group/5/Series", "/TMDB/Show/123/Shoko/Series":
			write([]shoko.Series{series[46], series[47]})
		case "/Series/46", "/Series/47":
			write(series[seriesID])
		case "/Series/46/Episode", "/Series/47/Episode":
			write(episodes[seriesID])
		case "/Series/46/Tags", "/Series/47/Tags":
			fmt.Fprint(w, `[{"Name":"drama"}]`)
		case "/Series/46/Cast", "/Series/47/Cast":
			fmt.Fprint(w, `[{"RoleName":"Studio","Staff":{"Name":"Studio A"}}]`)
		case "/Series/46/TMDB/Show":
			fmt.Fprint(w, `[{"ContentRatings":[{"Country":"US","Rating":"TV-MA"}]}]`)
		case "/Series/47/TMDB/Show":
			fmt.Fprint(w, `[{"ContentRatings":[{"Country":"US","Rating":"TV-PG"}]}]`)
		case "/TMDB/Show/123":
			calls.Add(1)
			tvdb := 789
			name := apothecary
			posterID := 123
			if updated.Load() {
				name += " Revised"
				posterID = 124
			}
			write(shoko.TMDBShow{
				ID:               123,
				TvdbID:           &tvdb,
				Title:            "薬屋のひとりごと",
				Titles:           en(name),
				OriginalLanguage: "ja",
				FirstAiredAt:     "2023-01-01",
				LastAiredAt:      "2025-01-24",
				Overviews:        overview("Synopsis"),
				Genres:           []string{"Mystery"},
				Studios:          []shoko.Studio{{Name: "Studio B"}},
				Images:           poster(posterID),
				ContentRatings:   []shoko.ContentRating{{Country: "US", Rating: "TV-14"}},
				UserRating:       &shoko.Rating{Value: 8, MaxValue: 10},
			})
		case "/TMDB/Show/123/Season":
			seasons := []shoko.TMDBSeason{{SeasonNumber: 1, Title: "default", Titles: en("Arc 1"), Overviews: overview("First"), Images: poster(1)}}
			if !aired {
				seasons = append(seasons, shoko.TMDBSeason{SeasonNumber: 2, Titles: en("Arc 2"), Overviews: overview("Second"), Images: poster(2)})
			}
			write(seasons)
		case "/TMDB/Show/123/Episode":
			list := slices.Clone(mapped)
			if aired {
				for i := range list {
					list[i].SeasonNumber = 1
					list[i].EpisodeNumber = i + 1
				}
			}
			slices.Reverse(list)
			write(list)
		case "/TMDB/Show/123/Episode/CrossReferences":
			write(refs)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return config.Connection{
		BaseURL:                server.URL,
		APIKey:                 "test",
		VFSRoot:                filepath.Join(t.TempDir(), "vfs"),
		StateDir:               t.TempDir(),
		ManagedFolderMap:       map[int]string{1: source},
		StructureMode:          "tmdb",
		TMDBOrdering:           "shoko_preferred",
		TitleLanguage:          "en",
		OverviewLanguage:       "en",
		EmitExternalEpisodeIDs: true,
		SiloAPIKey:             "test",
	}, &calls, &updated
}

func TestApothecaryTMDBAndLegacyMetadata(t *testing.T) {
	cfg, calls, updated := apothecaryFixture(t)
	ctx := t.Context()
	for i, order := range []string{"shoko_preferred", "aired"} {
		cfg.TMDBOrdering = order
		inst, err := openConfiguredState(cfg, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := inst.engine.View(); !errors.Is(err, reconcile.ErrNoSnapshot) {
			t.Fatalf("stale ordering accepted: %v", err)
		}
		out, err := inst.engine.Step(ctx, 0)
		if err != nil || !out.Complete || len(out.Plan.Entries) != 48 || calls.Load() != int32(i+1) {
			t.Fatal(err, len(out.Plan.Entries), calls.Load())
		}
		if err := inst.reconciler.Close(); err != nil {
			t.Fatal(err)
		}
		// Reopen to exercise the four SQLite record types, including episode runtimes.
		inst, err = openConfiguredState(cfg, false)
		if err != nil {
			t.Fatal(err)
		}
		rt := &runtimeServer{engine: inst.engine, client: inst.client, reconciler: inst.reconciler, cfg: cfg}
		server := metadataServer{runtime: rt}
		view, err := rt.engine.View()
		if err != nil {
			t.Fatal(err)
		}
		art := vfs.PlanArtwork(rt.client, view.Snapshot, view.Plan, nil)
		for j, e := range view.Plan.Entries {
			season, number := j/24+1, j%24+1
			if order == "aired" {
				season, number = 1, j+1
			}
			if e.ShokoEpisodeID != j+1 || e.SeasonNumber != season || e.EpisodeNumber != number ||
				e.ItemDir != "Series/"+apothecary+" (2023)" || art.Images[e.ItemDir+"/poster"] != "TMDB/Poster/123" ||
				art.Images[e.SeasonDir+"/poster"] != fmt.Sprintf("TMDB/Poster/%d", season) {
				t.Fatal(e, art.Images)
			}
		}
		count := 2 - i
		for _, scope := range []string{"tmdb:123", "group:5", "series:46"} {
			meta, err := server.GetMetadata(ctx, &pluginv1.GetMetadataRequest{ProviderId: scope, ItemType: "series"})
			item := meta.GetItem()
			if err != nil || item.GetProviderId() != "tmdb:123" || item.Title != apothecary || item.Year != 2023 ||
				item.FirstAirDate != "2023-01-01" || item.LastAirDate != "2025-01-24" || item.Overview != "Synopsis" ||
				item.ContentRating != "TV-MA" || item.PosterPath != "shokolo://image/TMDB/Poster/123" ||
				stringMap(item.ProviderIds)["tvdb"] != "789" || item.Ratings.AsMap()["tmdb"] != float64(8) ||
				len(item.Studios) != 2 || len(item.Genres) != 2 {
				t.Fatal(item, err)
			}
			seasons, err := server.GetSeasons(ctx, &pluginv1.GetSeasonsRequest{SeriesProviderId: scope})
			if err != nil || len(seasons.GetSeasons()) != count {
				t.Fatal(seasons, err)
			}
			for j, s := range seasons.Seasons {
				if s.Title != fmt.Sprintf("Arc %d", j+1) || s.AirDate != fmt.Sprintf("%d-01-01", 2023+2*j) ||
					s.Overview != []string{"First", "Second"}[j] ||
					s.PosterPath != fmt.Sprintf("shokolo://image/TMDB/Poster/%d", j+1) {
					t.Fatal(s)
				}
				eps, err := server.GetEpisodes(ctx, &pluginv1.GetEpisodesRequest{SeriesProviderId: scope, SeasonNumber: s.SeasonNumber})
				if err != nil || len(eps.GetEpisodes()) != 48/count {
					t.Fatal(eps, err)
				}
				for k, ep := range eps.Episodes {
					id := j*24 + k + 1
					ids := stringMap(ep.ProviderIds)
					if int(ep.SeasonNumber) != j+1 || int(ep.EpisodeNumber) != k+1 ||
						ep.Title != fmt.Sprintf("Chapter %d", id) || ep.Overview != "Story" || ep.Runtime != 24 || ep.StillPath == "" ||
						ep.AirDate == "" || ep.Ratings.AsMap()["tmdb"] != float64(9) || ids["tmdb"] != strconv.Itoa(200+id) ||
						ids["tvdb"] != strconv.Itoa(300+id) {
						t.Fatal(ep)
					}
				}
			}
		}
		path := view.Plan.Entries[0].LogicalPath
		if token := requestToken(nil, "group:999", path); token.EpisodeID != 1 || token.TMDBShowID != 123 {
			t.Fatal(token)
		}
		meta, err := server.GetMetadata(ctx, &pluginv1.GetMetadataRequest{ProviderId: "group:999", FilePath: path, ItemType: "series"})
		if err != nil || meta.GetItem().GetTitle() != apothecary {
			t.Fatal(meta, err)
		}
		episode, err := server.GetMetadata(ctx, &pluginv1.GetMetadataRequest{ProviderId: "series:47", FilePath: path, ItemType: "episode"})
		if err != nil || episode.GetItem().GetTitle() != "Chapter 1" {
			t.Fatal(episode, err)
		}
		for _, entry := range view.Plan.Entries[46:] {
			combined, err := server.GetMetadata(ctx, &pluginv1.GetMetadataRequest{FilePath: entry.LogicalPath, ItemType: "episode"})
			if err != nil || combined.GetItem().GetTitle() != "Chapter 47 / Chapter 48" {
				t.Errorf("mapped file title for %s: %v, %v", entry.LogicalPath, combined, err)
			}
		}
		if order == "aired" {
			// Discard the refresh caused by the ordering change so that
			// the following assertion only covers the rename.
			if err := rt.reconciler.Store().Update(ctx, func(tx *state.Tx) error { return tx.DeleteRefresh("[Shoko TMDB=123]") }); err != nil {
				t.Fatal(err)
			}
			updated.Store(true)
			next, err := rt.engine.Apply(ctx, reconcile.Changes{Series: []int{46, 47}})
			if err != nil || calls.Load() != 3 || !strings.Contains(next.Plan.Entries[0].LogicalPath, "Revised") ||
				next.Plan.Entries[0].ItemDir != view.Plan.Entries[0].ItemDir {
				t.Fatal(err, calls.Load())
			}
			if n, err := rt.reconciler.Store().RefreshCount(ctx); err != nil || n != 1 {
				t.Fatal(n, err)
			}
		}
		inst.reconciler.Close()
	}
}

func TestTMDBRestrictedShowOrMemberWins(t *testing.T) {
	cfg, _, _ := apothecaryFixture(t)
	client, err := shoko.NewClient(shoko.Config{BaseURL: cfg.BaseURL, APIKey: cfg.APIKey})
	if err != nil {
		t.Fatal(err)
	}
	srv := metadataServer{}
	for _, restricted := range []bool{true, false} {
		member := shoko.Series{IDs: shoko.IDs{ID: 46}, AniDB: &shoko.AnimeMetadata{Restricted: !restricted}}
		show := shoko.TMDBShow{ID: 123, IsRestricted: restricted, ContentRatings: []shoko.ContentRating{{Country: "US", Rating: "TV-14"}}}
		v := tmdbView{id: 123, layout: topology.GroupLayout{
			OrderedMembers: []shoko.Series{member},
			TMDB:           &topology.TMDBLayout{Show: show},
		}}
		item, err := srv.tmdbMetadata(t.Context(), client, cfg, &v, "", true)
		if err != nil || item.GetContentRating() != "18+" {
			t.Errorf("show restricted=%t, member restricted=%t: %v, %v", restricted, !restricted, item, err)
		}
	}
}

func TestTMDBSpecialsArtwork(t *testing.T) {
	images := func(id int) shoko.Images {
		return shoko.Images{
			Posters:   []shoko.Image{{ID: id, Type: "Poster", Source: "TMDB", Available: true}},
			Backdrops: []shoko.Image{{ID: id, Type: "Backdrop", Source: "TMDB", Available: true}},
		}
	}
	main := shoko.Series{IDs: shoko.IDs{ID: 1}, Images: images(1)}
	ova := shoko.Series{IDs: shoko.IDs{ID: 2}, AniDB: &shoko.AnimeMetadata{Type: "OVA"}}
	season := &topology.TMDBSeason{SeriesIDs: []int{2}}
	layout := topology.GroupLayout{
		OrderedMembers: []shoko.Series{main, ova},
		TMDB:           &topology.TMDBLayout{Seasons: map[int]*topology.TMDBSeason{0: season}},
	}
	plan := topology.Plan{
		Entries: []topology.Entry{{TMDBShowID: 55, ShokoSeriesID: 2, SeasonDir: "Season 00"}},
		Layouts: map[string]topology.GroupLayout{"tmdb:55": layout},
	}
	check := func(poster, fanart string) {
		t.Helper()
		snapshot := shoko.Snapshot{Series: map[int]shoko.Series{1: main, 2: layout.OrderedMembers[1]}}
		art := vfs.PlanArtwork(nil, snapshot, plan, nil)
		v := tmdbView{layout: layout}
		images := v.seasons(config.Connection{}).Seasons[0]
		if art.Images["Season 00/poster"] != poster || art.Images["Season 00/fanart"] != fanart ||
			images.PosterPath != "shokolo://image/"+poster || images.BackdropPath != "shokolo://image/"+fanart {
			t.Fatalf("unexpected Specials artwork: %v, %v", art.Images, images)
		}
	}
	check("TMDB/Poster/1", "TMDB/Backdrop/1")
	layout.OrderedMembers[1].Images = images(2)
	check("TMDB/Poster/2", "TMDB/Backdrop/2")
	season.Images.Posters = images(3).Posters
	check("TMDB/Poster/3", "TMDB/Backdrop/2")
}

func TestTMDBSeasonMetadata(t *testing.T) {
	cfg, _, _ := apothecaryFixture(t)
	inst, err := openConfiguredState(cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.reconciler.Close()
	ctx := t.Context()
	if _, err := inst.engine.Step(ctx, 0); err != nil {
		t.Fatal(err)
	}
	srv := metadataServer{runtime: &runtimeServer{engine: inst.engine, client: inst.client, reconciler: inst.reconciler, cfg: cfg}}
	seasons, err := srv.GetSeasons(ctx, &pluginv1.GetSeasonsRequest{SeriesProviderId: "tmdb:123"})
	if err != nil || len(seasons.GetSeasons()) != 2 {
		t.Fatal(seasons, err)
	}
	first, second := seasons.Seasons[0], seasons.Seasons[1]
	for _, tc := range []struct {
		req  *pluginv1.GetImagesRequest
		want *pluginv1.SeasonRecord
	}{
		{&pluginv1.GetImagesRequest{ItemType: "season", ProviderIds: second.ProviderIds}, second},
		{&pluginv1.GetImagesRequest{ProviderIds: second.ProviderIds}, second},
		{&pluginv1.GetImagesRequest{ProviderId: first.ProviderId, ProviderIds: second.ProviderIds}, first},
		{&pluginv1.GetImagesRequest{SeasonNumber: &first.SeasonNumber, ProviderId: second.ProviderId, ProviderIds: second.ProviderIds}, first},
		{&pluginv1.GetImagesRequest{ItemType: "season", ProviderId: "tmdb:123"}, nil},
		{&pluginv1.GetImagesRequest{ItemType: "season", ProviderId: "tmdb:123", ProviderIds: idsStruct(map[string]string{"shoko_season": "invalid"})}, nil},
	} {
		resp, err := srv.GetImages(ctx, tc.req)
		if err != nil {
			t.Fatal(err)
		}
		images := resp.GetImages()
		if tc.want == nil {
			if len(images) != 0 {
				t.Errorf("unexpected season images for %v: %v", tc.req, images)
			}
		} else if len(images) != 1 || images[0].Url != tc.want.PosterPath || images[0].GetSeasonNumber() != tc.want.SeasonNumber {
			t.Errorf("images for %v: got %v, want season %d poster", tc.req, images, tc.want.SeasonNumber)
		}
	}
	for _, tc := range []struct{ id, number, want string }{
		{"tmdb:123:season:2", "", "Arc 2"},
		{"series:46", "2", "Arc 2"},
		{"tmdb:123", "", ""},
		{"tmdb:123", "invalid", ""},
		{"tmdb:123:season:3", "", ""},
	} {
		ids := idsStruct(map[string]string{"shoko_season": tc.number})
		search, err := srv.Search(ctx, &pluginv1.SearchMetadataRequest{ItemType: "season", Query: tc.id, ProviderIds: ids})
		if err != nil {
			t.Fatal(err)
		}
		meta, err := srv.GetMetadata(ctx, &pluginv1.GetMetadataRequest{ItemType: "season", ProviderId: tc.id, ProviderIds: ids})
		if err != nil {
			t.Fatal(err)
		}
		item := meta.GetItem()
		if tc.want == "" {
			if len(search.Results) != 0 || item != nil {
				t.Errorf("unexpected match for %+v: %v %v", tc, search, item)
			}
			continue
		}
		if len(search.Results) != 1 || search.Results[0].ItemType != "season" || search.Results[0].Title != tc.want ||
			item.GetItemType() != "season" || item.Title != tc.want || item.Overview != "Second" || item.Year != 2025 ||
			item.ProviderId != "tmdb:123:season:2" || search.Results[0].ProviderId != item.ProviderId ||
			item.PosterPath != "shokolo://image/TMDB/Poster/2" || search.Results[0].ImageUrl != item.PosterPath {
			t.Errorf("season %+v: %v %v", tc, search, item)
		}
	}
}

func TestTMDBMigrationAndReseed(t *testing.T) {
	ctx := t.Context()
	cfg, _, _ := apothecaryFixture(t)
	inst, err := openConfiguredState(cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.reconciler.Close()
	rt := &runtimeServer{engine: inst.engine, client: inst.client, reconciler: inst.reconciler, cfg: cfg}
	store := rt.reconciler.Store()
	oldFolder := state.SlotKey{Scope: "tmdb:123", Kind: state.Folder}
	group := state.SlotKey{Scope: "group:8", Kind: state.Season, ShokoID: 8}
	series := state.SlotKey{Scope: "series:9", Kind: state.Special, ShokoID: 9}
	old := state.SlotLedger{
		oldFolder: {SlotKey: oldFolder, Slug: "Stale"},
		group:     {SlotKey: group, Number: 7, Tombstone: true},
		series:    {SlotKey: series, Number: 8, Tombstone: true},
	}
	for _, kind := range []state.SlotKind{state.Season, state.Special} {
		key := state.SlotKey{Scope: "tmdb:123", Kind: kind, ShokoID: 46}
		old[key] = state.Slot{SlotKey: key, Number: 7}
	}
	if err := store.Update(ctx, func(tx *state.Tx) error { return tx.UpdateSlots(nil, old) }); err != nil {
		t.Fatal(err)
	}
	plan, err := rt.engine.Preview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range plan.Entries {
		e := &plan.Entries[i]
		e.LogicalPath = fmt.Sprintf("Series/Stale/Season 07/Old - S07E%02d.mkv", i+1)
	}
	if _, err := rt.reconciler.Reconcile(ctx, plan, false); err != nil {
		t.Fatal(err)
	}
	before, err := store.Manifest(ctx)
	if err != nil || len(before) != 48 {
		t.Fatal(len(before), err)
	}
	if slots, _ := store.Slots(); !maps.Equal(old, slots) {
		t.Fatal(slots)
	}
	if out, err := rt.engine.Step(ctx, 0); err != nil || !out.Complete || len(out.Result.Failures) > 0 {
		t.Fatal(out.Result.Failures, err)
	}
	after, err := store.Manifest(ctx)
	if err != nil || len(after) != len(before) {
		t.Fatal(len(after), err)
	}
	for k, link := range before {
		if link.TargetPath != after[k].TargetPath || link.LogicalPath == after[k].LogicalPath {
			t.Fatal(k, link, after[k])
		}
	}
	var version string
	if _, err := store.Get("tmdb_layout_version", &version); err != nil || version != "2" {
		t.Fatal(version, err)
	}
	slots, err := store.Slots()
	if err != nil || len(slots) != 3 || slots[group] != old[group] || slots[series] != old[series] || slots[oldFolder].Slug != apothecary+" (2023)" {
		t.Fatal(slots, err)
	}
	other := state.SlotKey{Scope: "tmdb:1234", Kind: state.Special, ShokoID: 42}
	if err := store.Update(ctx, func(tx *state.Tx) error {
		if err := tx.PutSlot(state.Slot{SlotKey: other, Number: 44, Tombstone: true}); err != nil {
			return err
		}
		return tx.PutSlot(old[oldFolder])
	}); err != nil {
		t.Fatal(err)
	}
	task := scheduledTaskServer{runtime: rt}
	run := func(reseed, dry bool) {
		t.Helper()
		input, _ := structpb.NewStruct(map[string]any{"reseed_slots": reseed, "dry_run": dry, "scope": "tmdb:123"})
		res, err := task.Run(ctx, &pluginv1.RunScheduledTaskRequest{TaskKey: "reconcile", Input: input})
		if err != nil || !res.GetOutput().GetFields()["complete"].GetBoolValue() {
			t.Fatal(err, res)
		}
	}
	// The version marker prevents another automatic reset. Reconcile
	// normally, then compare a reseed preview against the saved ledger.
	run(false, false)
	run(true, true)
	if slots, _ = store.Slots(); slots[oldFolder].Slug != "Stale" {
		t.Fatal(slots)
	}
	run(true, false)
	if slots, _ = store.Slots(); slots[oldFolder].Slug == "Stale" || slots[other].Number != 44 {
		t.Fatal(slots)
	}
	admin := adminServer{runtime: rt}
	post := func(body string, status int32) map[string]any {
		t.Helper()
		res, err := admin.Handle(ctx, &pluginv1.HandleHTTPRequest{Method: "POST", Path: "/slots/reseed", Body: []byte(body)})
		if err != nil || res.GetStatusCode() != status {
			t.Fatal(res, err)
		}
		var reply map[string]any
		if err := json.Unmarshal(res.Body, &reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}
	post(`{"scope":"bad"}`, 400)
	post(`{"scope":null}`, 400)
	post(`{"scpoe":"tmdb:"}`, 400)
	post(`{"scope":null,"scope":"bad"}`, 400)
	reply := post(`{"scope":null,"scope":"tmdb:123"}`, 200)
	if slots, _ = store.Slots(); reply["scope"] != "tmdb:123" || reply["failures"] != float64(0) || slots[other].Number != 44 || slots[group] != old[group] {
		t.Fatal(reply, slots)
	}
	post(`{"scope":"tmdb:"}`, 200)
	if slots, _ = store.Slots(); slots[other].Number != 0 || slots[group] != old[group] || slots[series] != old[series] {
		t.Fatal(slots)
	}
	// A file blocking one link must be visible even though the rest can commit.
	blocked := filepath.Join(cfg.VFSRoot, after["file:1/episode:1"].LogicalPath)
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blocked, []byte("unmanaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if reply := post("", 200); reply["failures"] != float64(1) || reply["complete"] != true {
		t.Fatal(reply)
	}
	if slots, _ = store.Slots(); len(slots) != 1 || slots[oldFolder].Slug == "" {
		t.Fatal(slots)
	}
}

func TestTMDBLiveResolutionAndResume(t *testing.T) {
	cfg, calls, _ := apothecaryFixture(t)
	ctx := t.Context()
	inst, err := openConfiguredState(cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	rt := &runtimeServer{engine: inst.engine, client: inst.client, reconciler: inst.reconciler, cfg: cfg}
	server := metadataServer{runtime: rt}
	live, err := server.GetEpisodes(ctx, &pluginv1.GetEpisodesRequest{SeriesProviderId: "series:46", SeasonNumber: 1})
	if err != nil || len(live.GetEpisodes()) != 24 || live.Episodes[0].Title != "Chapter 1" {
		t.Fatal(err, live)
	}
	if _, err := inst.engine.Step(ctx, 0); err != nil {
		t.Fatal(err)
	}
	key := state.SlotKey{Scope: "tmdb:123", Kind: state.Folder}
	store := inst.reconciler.Store()
	if err := store.Update(ctx, func(tx *state.Tx) error { return tx.PutSlot(state.Slot{SlotKey: key, Slug: "Pinned"}) }); err != nil {
		t.Fatal(err)
	}
	scope := key.Scope
	var out reconcile.Outcome
	for range 10 {
		out, err = inst.engine.StepWithReseed(ctx, time.Second, false, &scope)
		if err != nil || out.Complete {
			t.Fatal(out.Phase, err)
		}
		if out.Phase == "ready" {
			break
		}
	}
	if out.Phase != "ready" {
		t.Fatalf("reseed did not reach the ready checkpoint, last phase %q", out.Phase)
	}
	if pins, err := store.Slots(); err != nil || pins[key].Slug != "Pinned" {
		t.Fatal(pins, err)
	}
	beforeClose := calls.Load()
	if beforeClose != 3 {
		t.Fatalf("expected live, initial and checkpointed show reads, got %d", beforeClose)
	}
	if err := inst.reconciler.Close(); err != nil {
		t.Fatal(err)
	}
	// The continuation has no new task input. It must honor the original
	// scope and use the checkpointed show rather than reading it again.
	inst, err = openConfiguredState(cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.reconciler.Close()
	out, err = inst.engine.Step(ctx, 0)
	if err != nil || !out.Complete || out.Plan.Slots[key].Slug != apothecary+" (2023)" || calls.Load() != beforeClose {
		t.Fatal(out.Phase, err, out.Plan.Slots, calls.Load())
	}
}

func TestTMDBEpisodeTranslations(t *testing.T) {
	pos := topology.Position{Season: 1, Number: 1}
	target := &shoko.TMDBEpisode{
		Title:     "Maomao",
		Overview:  "Story",
		Titles:    []shoko.Title{{Name: "猫猫の物語", Language: "ja"}},
		Overviews: []shoko.Overview{{Value: "猫猫は薬師。", Language: "ja"}},
	}
	v := tmdbView{
		layout: topology.GroupLayout{TMDB: &topology.TMDBLayout{
			Episodes: map[topology.Position]topology.TMDBPlacement{
				pos: {Key: topology.EpisodeKey{EpisodeID: 1}, Episode: target},
			},
		}},
		episodes: map[int]shoko.Episode{1: {
			AniDB: &shoko.AnimeMetadata{Titles: []shoko.Title{
				{Name: "猫猫", Language: "ja"},
				{Name: "Neko", Language: "x-jat"},
			}},
			Overviews: []shoko.Overview{{Value: "あらすじ", Language: "ja"}},
		}},
	}
	cfg := config.Connection{TitleLanguage: "ja-JP", OverviewLanguage: "ja-JP"}
	if r := v.episode(pos, cfg); r.Title != "猫猫の物語" || r.TitleLanguage != "ja" || r.Overview != "猫猫は薬師。" || r.OverviewLanguage != "ja" {
		t.Fatalf("missing TMDB translations: %v", r)
	}
	target.Titles, target.Overviews = nil, nil
	if r := v.episode(pos, cfg); r.Title != "猫猫" || r.TitleLanguage != "ja" || r.Overview != "あらすじ" || r.OverviewLanguage != "ja" {
		t.Fatalf("lost matching translations: %v", r)
	}
	cfg.TitleLanguage = "x-jat"
	if r := v.episode(pos, cfg); r.Title != "Neko" || r.TitleLanguage != "ja" {
		t.Fatalf("lost romanized title: %v", r)
	}
	for _, language := range []string{"", "fr"} {
		cfg.TitleLanguage, cfg.OverviewLanguage = language, language
		if r := v.episode(pos, cfg); r.Title != "Maomao" || r.TitleLanguage != "" || r.Overview != "Story" || r.OverviewLanguage != "" {
			t.Fatalf("incorrect fallback for %q: %v", language, r)
		}
	}
	for _, tc := range []struct{ name, language, want string }{
		{"My title", "", "My title"},
		{"Episode 1", "", "Maomao"},
		{"My title", "ja", "猫猫"},
	} {
		ep := v.episodes[1]
		ep.HasCustomName, ep.Name = true, tc.name
		v.episodes[1] = ep
		if r := v.episode(pos, config.Connection{TitleLanguage: tc.language}); r.Title != tc.want {
			t.Errorf("custom name %q, language %q: got %q, want %q", tc.name, tc.language, r.Title, tc.want)
		}
	}
}

func TestTMDBReviewRegressions(t *testing.T) {
	ctx := t.Context()
	source := t.TempDir()
	for _, name := range []string{"a.mkv", "b.mkv", "c.mkv"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s1 := shoko.Series{
		IDs:       shoko.IDs{ID: 1, ParentGroup: 9, TMDB: shoko.TMDBIDs{Show: []int{55}}},
		Name:      "Show S1",
		Overviews: []shoko.Overview{{Language: "ja", Value: "あらすじ"}},
		AniDB: &shoko.AnimeMetadata{
			Type:    "TV",
			AirDate: "2023-10-22",
			Titles:  []shoko.Title{{Name: "Kusuriya no Hitorigoto", Language: "x-jat", Type: "Main"}},
		},
	}
	// Unlinked sibling in the same Shoko group 9 so group:9 remains an active layout.
	s2 := shoko.Series{
		IDs:   shoko.IDs{ID: 2, ParentGroup: 9},
		Name:  "Unlinked Bonus",
		AniDB: &shoko.AnimeMetadata{Type: "TV", AirDate: "2024-01-01"},
	}
	ep1 := shoko.Episode{
		IDs:   shoko.IDs{ID: 101, ParentSeries: 1, AniDB: 1001, TvDB: []int{9001}, TMDB: shoko.TMDBIDs{Episode: []int{5001}}},
		AniDB: &shoko.AnimeMetadata{Type: "Normal", EpisodeNumber: 1, Titles: []shoko.Title{{Name: "Real AniDB Title", Language: "en", Type: "Official"}}},
	}
	// Collides N:1 with ep1 on TMDB episode 5001.
	ep2 := shoko.Episode{
		IDs:   shoko.IDs{ID: 102, ParentSeries: 1, AniDB: 1002, TvDB: []int{9001}, TMDB: shoko.TMDBIDs{Episode: []int{5001}}},
		Name:  "Colliding Part",
		AniDB: &shoko.AnimeMetadata{Type: "Normal", EpisodeNumber: 2, Titles: []shoko.Title{{Name: "Colliding Part", Language: "en", Type: "Official"}}},
	}
	ep3 := shoko.Episode{
		IDs:   shoko.IDs{ID: 201, ParentSeries: 2, AniDB: 2001},
		Name:  "Bonus Ep",
		AniDB: &shoko.AnimeMetadata{Type: "Normal", EpisodeNumber: 1},
	}
	s1ID, s2ID, e1ID, e2ID, e3ID := 1, 2, 101, 102, 201
	files := []shoko.File{
		{ID: 1, Locations: []shoko.Location{{ManagedFolderID: 1, IsAccessible: true, RelativePath: "a.mkv"}}, SeriesIDs: []shoko.FileCrossReference{{SeriesID: shoko.SeriesCrossReferenceIDs{ID: &s1ID}, EpisodeIDs: []shoko.EpisodeCrossReferenceIDs{{ID: &e1ID}}}}},
		{ID: 2, Locations: []shoko.Location{{ManagedFolderID: 1, IsAccessible: true, RelativePath: "b.mkv"}}, SeriesIDs: []shoko.FileCrossReference{{SeriesID: shoko.SeriesCrossReferenceIDs{ID: &s1ID}, EpisodeIDs: []shoko.EpisodeCrossReferenceIDs{{ID: &e2ID}}}}},
		{ID: 3, Locations: []shoko.Location{{ManagedFolderID: 1, IsAccessible: true, RelativePath: "c.mkv"}}, SeriesIDs: []shoko.FileCrossReference{{SeriesID: shoko.SeriesCrossReferenceIDs{ID: &s2ID}, EpisodeIDs: []shoko.EpisodeCrossReferenceIDs{{ID: &e3ID}}}}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v3")
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch path {
		case "/Init/Version":
			fmt.Fprint(w, `{"Server":{"Version":"6.0"}}`)
		case "/ManagedFolder":
			fmt.Fprint(w, `[{"ID":1}]`)
		case "/ManagedFolder/1/File":
			write(files)
		case "/Group/9":
			fmt.Fprint(w, `{"IDs":{"ID":9},"Name":"Mixed Group"}`)
		case "/Group/9/Series":
			write([]shoko.Series{s1, s2})
		case "/Series/1":
			write(s1)
		case "/Series/2":
			write(s2)
		case "/Series/1/Episode":
			write([]shoko.Episode{ep1, ep2})
		case "/Series/2/Episode":
			write([]shoko.Episode{ep3})
		case "/Series/1/Tags", "/Series/2/Tags", "/Series/1/Cast", "/Series/2/Cast":
			fmt.Fprint(w, `[]`)
		case "/Series/1/TMDB/Show":
			fmt.Fprint(w, `[{"ContentRatings":[{"Country":"US","Rating":"TV-PG"}]}]`)
		case "/TMDB/Show/55":
			// English Title, OriginalLanguage "ja", NO "ja" entry in Titles.
			write(shoko.TMDBShow{
				ID:               55,
				Title:            "The Apothecary Diaries",
				Overview:         "Show overview",
				OriginalLanguage: "ja",
				FirstAiredAt:     "2023-10-22",
				ContentRatings:   []shoko.ContentRating{{Country: "US", Rating: "TV-14"}},
			})
		case "/TMDB/Show/55/Season":
			write([]shoko.TMDBSeason{{SeasonNumber: 1, Title: "Season 1", Overview: "Season overview"}})
		case "/TMDB/Show/55/Episode":
			// Placeholder title "Episode 1" must NOT overwrite real AniDB title.
			write([]shoko.TMDBEpisode{{ID: 5001, ShowID: 55, SeasonNumber: 1, EpisodeNumber: 1, Title: "Episode 1"}})
		case "/TMDB/Show/55/Episode/CrossReferences":
			write([]shoko.TMDBEpisodeXRef{
				{AnidbEpisodeID: 1001, TmdbShowID: 55, TmdbEpisodeID: 5001},
				{AnidbEpisodeID: 1002, TmdbShowID: 55, TmdbEpisodeID: 5001},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	cfg := config.Connection{
		BaseURL:                server.URL,
		APIKey:                 "test",
		VFSRoot:                filepath.Join(t.TempDir(), "vfs"),
		StateDir:               t.TempDir(),
		ManagedFolderMap:       map[int]string{1: source},
		StructureMode:          "tmdb",
		TMDBOrdering:           "shoko_preferred",
		OverviewLanguage:       "ja",
		EmitExternalEpisodeIDs: true,
	}
	inst, err := openConfiguredState(cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.reconciler.Close()
	if out, err := inst.engine.Step(ctx, 0); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	rt := &runtimeServer{engine: inst.engine, client: inst.client, reconciler: inst.reconciler, cfg: cfg}
	srv := metadataServer{runtime: rt}

	// Finding #5: OriginalTitle must stay AniDB main title when show.Titles lacks OriginalLanguage.
	meta, err := srv.GetMetadata(ctx, &pluginv1.GetMetadataRequest{ProviderId: "tmdb:55", ItemType: "series", Language: "ja"})
	if err != nil || meta.GetItem().GetOriginalTitle() != "Kusuriya no Hitorigoto" {
		t.Fatalf("OriginalTitle clobbered: got %q err=%v", meta.GetItem().GetOriginalTitle(), err)
	}
	if item := meta.GetItem(); item.Title != apothecary || item.TitleLanguage != "" || item.Overview != "あらすじ" || item.OverviewLanguage != "ja" || item.ContentRating != "TV-14" {
		t.Errorf("unexpected show metadata: %v", item)
	}
	seasons, err := srv.GetSeasons(ctx, &pluginv1.GetSeasonsRequest{SeriesProviderId: "tmdb:55"})
	if err != nil || len(seasons.GetSeasons()) != 2 || seasons.Seasons[1].SeasonNumber != 1 ||
		seasons.Seasons[1].Overview != "あらすじ" || seasons.Seasons[1].OverviewLanguage != "ja" {
		t.Fatalf("unexpected season translations: %v, %v", seasons, err)
	}
	specials, err := srv.GetMetadata(ctx, &pluginv1.GetMetadataRequest{ItemType: "season", ProviderIds: seasons.Seasons[0].ProviderIds})
	if err != nil || specials.GetItem().GetTitle() != "Specials" || specials.Item.ProviderId != "tmdb:55:season:0" {
		t.Fatalf("season zero: %v, %v", specials, err)
	}

	// Finding #6: TMDB placeholder "Episode 1" must not overwrite real AniDB title or wipe TitleLanguage.
	eps, err := srv.GetEpisodes(ctx, &pluginv1.GetEpisodesRequest{SeriesProviderId: "tmdb:55", SeasonNumber: 1})
	if err != nil || len(eps.GetEpisodes()) != 1 || eps.Episodes[0].Title != "Real AniDB Title" || eps.Episodes[0].TitleLanguage != "en" {
		t.Fatalf("placeholder overwrote title/lang: %+v err=%v", eps.GetEpisodes(), err)
	}

	// Finding #4: Search/GetMetadata on colliding episode (binding.Episode == nil) must NOT leak tmdb/tvdb IDs.
	searchRes, err := srv.Search(ctx, &pluginv1.SearchMetadataRequest{
		ItemType:    "episode",
		ProviderIds: idsStruct(map[string]string{"shoko_episode": "102", "shoko_series": "1"}),
	})
	if err != nil || len(searchRes.GetResults()) != 1 {
		t.Fatalf("search colliding episode: %v %v", searchRes, err)
	}
	if ids := stringMap(searchRes.Results[0].ProviderIds); ids["tmdb"] != "" || ids["tvdb"] != "" || searchRes.Results[0].Title != "Colliding Part" {
		t.Fatalf("search leaked external IDs or lost title: title=%q ids=%v", searchRes.Results[0].Title, ids)
	}
	getRes, err := srv.GetMetadata(ctx, &pluginv1.GetMetadataRequest{
		ItemType:    "episode",
		ProviderIds: idsStruct(map[string]string{"shoko_episode": "102", "shoko_series": "1"}),
	})
	if err != nil || getRes.GetItem() == nil {
		t.Fatalf("get colliding episode: %v %v", getRes, err)
	}
	if ids := stringMap(getRes.GetItem().ProviderIds); ids["tmdb"] != "" || ids["tvdb"] != "" || getRes.GetItem().Title != "Colliding Part" {
		t.Fatalf("get leaked external IDs or lost title: title=%q ids=%v", getRes.GetItem().Title, ids)
	}

	// Finding #9: Legacy request with active mixed group:9 AND linked series:1 must still redirect to tmdb:55.
	redir, err := srv.GetMetadata(ctx, &pluginv1.GetMetadataRequest{
		ItemType:    "series",
		ProviderIds: idsStruct(map[string]string{"shoko_group": "9", "shoko_series": "1"}),
	})
	if err != nil || redir.GetItem().GetProviderId() != "tmdb:55" {
		t.Fatalf("mixed group + series did not redirect to tmdb:55: got %+v err=%v", redir.GetItem(), err)
	}
}
