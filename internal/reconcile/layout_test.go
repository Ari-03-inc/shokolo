package reconcile

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
)

func TestRefreshLayoutsPreservesOrderingOnProbeFailure(t *testing.T) {
	var probes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/Init/Version" {
			t.Error(r.URL)
		}
		if probes.Add(1) == 1 {
			http.Error(w, "offline", http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, `{"Server":{"Version":"5.2"}}`)
	}))
	defer server.Close()
	client, err := shoko.NewClient(shoko.Config{BaseURL: server.URL, APIKey: "key"})
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{client: client}
	c := e.newState()
	c.Series[7] = shoko.Series{IDs: shoko.IDs{ID: 7}}
	c.SeriesOrderings[7] = shoko.SeriesOrdering{ID: "published", Groups: []shoko.OrderingGroup{{ID: "first"}}}
	if err := e.refreshLayouts(t.Context(), c, []int{7}); err == nil || c.SeriesOrderings[7].ID != "published" {
		t.Fatal(c.SeriesOrderings, err)
	}
	if err := e.refreshLayouts(t.Context(), c, []int{7}); err != nil || len(c.SeriesOrderings) != 0 {
		t.Fatal("expected immediate retry and confirmed Shoko 5 fallback", c.SeriesOrderings, err)
	}
}

func TestCrawlCompletesWhenSeriesTagsDisappear(t *testing.T) {
	f := &fakeShoko{
		files:       map[int]fakeFile{1: {"one.mkv", 7, 42}},
		seriesGroup: map[int]int{7: 0},
		episodes:    map[int][2]int{42: {7, 1}},
		orderings:   map[int]shoko.SeriesOrdering{7: {Groups: []shoko.OrderingGroup{{ID: "first", SeasonNumber: 1}}}},
	}
	e, _ := newSweepEngine(t, f)
	e.excludeTags = "Hide"
	out, err := e.Step(t.Context(), 0)
	if err != nil || !out.Complete || f.count("/Series/7/Tags") != 1 || len(out.Plan.Entries) != 1 {
		t.Fatal(out, err)
	}
	if pending, err := e.Pending(t.Context()); err != nil || pending {
		t.Fatal("layout checkpoint left behind", err)
	}
	view, err := e.View()
	if err != nil || len(view.Snapshot.SeriesTags[7]) != 0 || len(view.Snapshot.SeriesOrderings[7].Groups) != 1 {
		t.Fatal(view, err)
	}
}
