package reconcile

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
)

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
