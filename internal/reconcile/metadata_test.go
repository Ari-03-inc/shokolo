package reconcile

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/state"
)

func TestLocalArtworkAndMetadataDrift(t *testing.T) {
	ctx := t.Context()
	f := &fakeShoko{
		files:       map[int]fakeFile{9: {"a.mkv", 7, 42}, 10: {"b.mkv", 7, 43}, 11: {"movie.mkv", 8, 44}},
		episodes:    map[int][2]int{42: {7, 1}, 43: {7, 1}, 44: {8, 1}},
		seriesGroup: map[int]int{7: 3, 8: 3}, movies: map[int]bool{8: true},
	}
	e, root := newSweepEngine(t, f)
	var requests, version atomic.Int32
	var removed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v3")
		write := func(v any) {
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Error(err)
			}
		}
		image := func(id string) []shoko.Image {
			return []shoko.Image{{UID: id, Available: true, RemoteURL: "https://images.example.org/" + id}}
		}
		series := func(id int) any {
			s := f.seriesJSON(id, 3).(map[string]any)
			s["images"] = shoko.Images{Posters: image(fmt.Sprintf("poster%d", id)), Backdrops: image("background"), Logos: image("logo")}
			if id == 8 && version.Load() >= 3 {
				s["description"] = "Updated movie synopsis"
			}
			return s
		}
		switch {
		case removed.Load() && path == "/ManagedFolder/1/File":
			fmt.Fprint(w, "[]")
		case removed.Load() && strings.HasPrefix(path, "/File/"):
			http.NotFound(w, r)
		case path == "/api/plugin/season-posters/show-posters":
			poster := "show"
			if version.Load() >= 2 {
				poster = "updated"
			}
			if version.Load() >= 4 {
				poster = "broken"
			}
			fmt.Fprintf(w, `{"shows":[{"groupId":3,"imageId":%q,"specialsImageId":"specials"}]}`, poster)
		case path == "/Group/3/Series":
			write([]any{series(7), series(8)})
		case path == "/Series/7":
			write(series(7))
		case path == "/Series/8":
			write(series(8))
		case path == "/Series/7/Episode":
			name := "Episode"
			if version.Load() >= 1 {
				name = "New episode title"
			}
			fmt.Fprintf(w, `[{"ids":{"id":42,"parentSeries":7},"name":%q,"aniDB":{"type":"Normal","episodeNumber":1},"images":{"thumbnails":[{"uid":"thumb","available":true}]}},{"ids":{"id":43,"parentSeries":7},"aniDB":{"type":"Special","episodeNumber":1}}]`, name)
		case strings.HasPrefix(path, "/Image/"):
			requests.Add(1)
			id := strings.TrimPrefix(path, "/Image/")
			if id == "broken" {
				w.WriteHeader(503)
				return
			}
			if id == "logo" {
				w.Header().Set("Content-Type", "image/png")
			} else {
				w.Header().Set("Content-Type", "image/jpeg")
			}
			fmt.Fprint(w, id)
		default:
			f.handler(w, r)
		}
	}))
	defer server.Close()
	e.client, _ = shoko.NewClient(shoko.Config{BaseURL: server.URL, APIKey: "key"})
	e.localArtwork = true
	e.refreshMetadata = true
	run := func(full bool) Outcome {
		t.Helper()
		var out Outcome
		var err error
		if full {
			out, err = e.Step(ctx, 0)
		} else {
			out, err = e.Sweep(ctx)
		}
		if err != nil || !out.Complete {
			t.Fatal(out, err)
		}
		return out
	}
	out := run(true)
	if len(out.Result.Failures) != 0 || len(out.Plan.Entries) != 3 {
		t.Fatal(out)
	}
	show := filepath.Join(root, "Series/Group 3 (2020)")
	movie := filepath.Join(root, "Movies/Series 8 (2020)")
	poster := filepath.Join(show, "poster.jpg")
	paths := map[string]string{poster: "show", filepath.Join(show, "Season 00/poster.jpg"): "specials", filepath.Join(show, "Season 01/poster.jpg"): "poster7", filepath.Join(movie, "poster.jpg"): "poster8"}
	for _, dir := range []string{show, movie} {
		paths[filepath.Join(dir, "fanart.jpg")] = "background"
		paths[filepath.Join(dir, "clearlogo.png")] = "logo"
	}
	for _, dir := range []string{"Season 00", "Season 01"} {
		paths[filepath.Join(show, dir, "fanart.jpg")] = "background"
	}
	for _, entry := range out.Plan.Entries {
		if entry.ShokoEpisodeID == 42 {
			paths[filepath.Join(root, strings.TrimSuffix(entry.LogicalPath, ".mkv")+"-thumb.jpg")] = "thumb"
		}
	}
	check := func(path, want string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Fatal(path, string(data), want, err)
		}
	}
	for path, want := range paths {
		check(path, want)
	}
	view, err := e.View()
	if err != nil || view.RemoteImageURL("logo") != "https://images.example.org/logo" {
		t.Fatal(err)
	}
	calls := requests.Load()
	info, _ := os.Stat(poster)
	marker, err := e.reconciler.CurrentMarker(ctx)
	if err != nil {
		t.Fatal(err)
	}
	queued := func(want string) {
		t.Helper()
		db := e.reconciler.Store()
		rows, err := db.DueRefreshes(ctx, time.Now().Add(time.Hour), 10)
		if err != nil {
			t.Fatal(err)
		}
		if want == "" && len(rows) == 0 {
			return
		}
		if len(rows) != 1 || rows[0].Key != want {
			t.Fatalf("want %q, got %v", want, rows)
		}
		if err := db.Update(ctx, func(tx *state.Tx) error { return tx.DeleteRefresh(want) }); err != nil {
			t.Fatal(err)
		}
	}
	run(true)
	queued("")
	if after, _ := os.Stat(poster); !os.SameFile(info, after) || requests.Load() != calls {
		t.Fatal("unchanged artwork rewritten")
	}
	version.Store(1)
	if out := run(false); changedLinks(out) != 0 {
		t.Fatal(out)
	}
	queued("[Shoko Group=3]")
	version.Store(2)
	run(false)
	queued("[Shoko Group=3]")
	check(poster, "updated")
	if after, _ := os.Stat(poster); os.SameFile(info, after) || requests.Load() != calls+1 {
		t.Fatal("replacement was not atomic")
	}
	changed, _, err := e.reconciler.PollChanges(ctx, marker)
	if err != nil || !slices.Equal(changed, []string{poster}) {
		t.Fatal(changed, err)
	}
	version.Store(3)
	run(true)
	queued("[Shoko Movie=8]")
	version.Store(4)
	if out := run(false); len(out.Result.Failures) != 1 || changedLinks(out) != 0 {
		t.Fatal(out)
	}
	check(poster, "updated")
	custom := filepath.Join(movie, "fanart.jpg")
	if err := os.WriteFile(custom, []byte("user"), 0644); err != nil {
		t.Fatal(err)
	}
	removed.Store(true)
	run(true)
	check(custom, "user")
	delete(paths, custom)
	for path := range paths {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal(path, err)
		}
	}
}
