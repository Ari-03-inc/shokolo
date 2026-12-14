package reconcile

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
)

func TestStepBudgetExpiryPreservesCheckpoint(t *testing.T) {
	f := &fakeShoko{
		files:       map[int]fakeFile{9: {"a.mkv", 7, 42}, 10: {"b.mkv", 7, 43}},
		episodes:    map[int][2]int{42: {7, 1}, 43: {7, 2}},
		seriesGroup: map[int]int{7: 3},
		pageCap:     1,
	}
	e, _ := newSweepEngine(t, f)
	var slow atomic.Bool
	slow.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slow.Load() && r.URL.Query().Get("page") == "2" {
			<-r.Context().Done()
			return
		}
		f.handler(w, r)
	}))
	defer server.Close()
	e.client, _ = shoko.NewClient(shoko.Config{BaseURL: server.URL, APIKey: "key"})
	for i := range 6 {
		out, err := e.Step(t.Context(), 50*time.Millisecond)
		if err != nil || out.Complete || out.FilesFetched != 1 {
			t.Fatalf("step %d: %+v, %v", i+1, out, err)
		}
		state, err := loadState(e.reconciler.Store())
		if err != nil || state == nil || state.NextFilePage[1] != 2 || state.ConsecutiveErrors != 0 {
			t.Fatalf("checkpoint after step %d: %+v, %v", i+1, state, err)
		}
	}
	slow.Store(false)
	out, err := e.Step(t.Context(), 0)
	if err != nil || !out.Complete || out.FilesFetched != 2 || f.count("/ManagedFolder") != 1 {
		t.Fatal(out, err)
	}
}

func TestFullCrawlConfirmsOmissionsAndDeduplicates(t *testing.T) {
	f := &fakeShoko{files: map[int]fakeFile{9: {"a.mkv", 7, 42}, 10: {"b.mkv", 7, 43}}, episodes: map[int][2]int{42: {7, 1}, 43: {7, 2}}, seriesGroup: map[int]int{7: 3}}
	e, root := newSweepEngine(t, f)
	if _, err := e.Step(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/ManagedFolder/1/File" {
			fmt.Fprint(w, `{"total":2,"list":[{"id":9,"locations":[{"managedFolderId":1,"relativePath":"a.mkv","isAccessible":true}],"seriesIds":[{"seriesId":{"id":7},"episodeIds":[{"id":42}]}]}]}`)
			return
		}
		f.handler(w, r)
	}))
	defer server.Close()
	e.client, _ = shoko.NewClient(shoko.Config{BaseURL: server.URL, APIKey: "key"})
	out, err := e.Step(t.Context(), 0)
	if err != nil || out.FilesFetched != 2 || changedLinks(out) != 0 || len(vfsLinks(t, root)) != 2 || f.count("/File/10") != 1 {
		t.Fatal(out, err)
	}
}

func TestStalledCheckpointClearsAfterRepeatedEmptyPages(t *testing.T) {
	e, _ := newSweepEngine(t, &fakeShoko{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/ManagedFolder" {
			fmt.Fprint(w, `[{"id":1}]`)
			return
		}
		fmt.Fprint(w, `{"total":2,"list":[]}`)
	}))
	defer server.Close()
	e.client, _ = shoko.NewClient(shoko.Config{BaseURL: server.URL, APIKey: "key"})
	for i := 1; i <= maxCrawlErrors; i++ {
		if _, err := e.Step(t.Context(), 0); err == nil {
			t.Fatal("accepted truncated page")
		}
		if pending, err := e.Pending(t.Context()); err != nil || pending != (i < maxCrawlErrors) {
			t.Fatal(i, pending, err)
		}
	}
}

func TestCrawlSkipsMissingOrHiddenEntities(t *testing.T) {
	e, _ := newSweepEngine(t, &fakeShoko{})
	for _, status := range []int{403, 404} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "restricted item", status) }))
		e.client, _ = shoko.NewClient(shoko.Config{BaseURL: server.URL, APIKey: "key"})
		c := e.newState()
		c.SeriesIDs = []int{7}
		c.GroupIDs = []int{3}
		c.EpisodeIDs = []int{42}
		c.Phase = phaseSeries
		for range 10 {
			if c.Phase == phaseReady {
				break
			}
			if err := e.fetch(t.Context(), c); err != nil {
				t.Fatal(err)
			}
		}
		if !c.SeriesDone[7] || !c.GroupDone[3] || !c.EpisodeDone[42] || c.Phase != phaseReady {
			t.Fatal(c)
		}
		server.Close()
	}
}

func TestInvalidCheckpointClearsOnRead(t *testing.T) {
	e, _ := newSweepEngine(t, &fakeShoko{})
	if err := e.reconciler.Store().SaveCrawl([]byte("{")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Step(t.Context(), 0); err == nil {
		t.Fatal("malformed checkpoint ignored")
	}
	if pending, err := e.Pending(t.Context()); pending || err != nil {
		t.Fatal(pending, err)
	}
}

func TestFullCrawlDetachesRecordedHardlinksWithThemeSyncOff(t *testing.T) {
	e, root := newSweepEngine(t, &fakeShoko{
		files:       map[int]fakeFile{9: {"Show/episode.mkv", 7, 42}},
		episodes:    map[int][2]int{42: {7, 1}},
		seriesGroup: map[int]int{7: 3},
	})
	out, err := e.Step(t.Context(), 0)
	if err != nil || len(out.Plan.ThemePairs) != 1 {
		t.Fatal(out, err)
	}
	pair := out.Plan.ThemePairs[0]
	if err := os.MkdirAll(pair.SourceDir, 0755); err != nil {
		t.Fatal(err)
	}
	raw := filepath.Join(pair.SourceDir, "theme.mp3")
	key := pair.VFSDir + "/theme.mp3"
	dst := filepath.Join(root, key)
	if err := os.WriteFile(raw, []byte("original"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(raw, dst); err != nil {
		t.Fatal(err)
	}
	// Simulate the SQLite record left by a version that published hardlinks.
	legacy := map[string]any{
		"version": 1,
		"pairs":   out.Plan.ThemePairs,
		"files":   map[string]map[string]string{key: {"vfs_dir": pair.VFSDir, "source_path": raw, "origin": "source"}},
	}
	if err := e.reconciler.Store().Put(t.Context(), "themes", legacy); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pair.SourceDir, "theme.ogg"), []byte("new"), 0644); err != nil {
		t.Fatal(err)
	}
	out, err = e.Step(t.Context(), 0)
	themes := out.Result.Themes
	if err != nil || themes == nil || themes.Linked != 1 || len(themes.Failures) != 0 {
		t.Fatal(themes, err)
	}
	if data, err := os.ReadFile(dst); err != nil || string(data) != "original" {
		t.Fatal("detached theme lost content", err)
	}
	if err := os.WriteFile(dst, []byte("retagged"), 0644); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(raw); err != nil || string(data) != "original" {
		t.Fatal("VFS edit changed the source", err)
	}
	if _, err := os.Stat(filepath.Join(root, pair.VFSDir, "theme.ogg")); !os.IsNotExist(err) {
		t.Fatal("disabled sync imported a new theme", err)
	}
}
