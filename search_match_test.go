package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/go-hclog"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestPhoneticKeyAndCreatorScoring(t *testing.T) {
	peterKey := phoneticKey("Peter")
	for _, variant := range []string{"Pieter", "Peder", "Petar"} {
		if got := phoneticKey(variant); got != peterKey {
			t.Fatalf("expected phoneticKey(%q) == %q, got %q", variant, peterKey, got)
		}
	}

	candidates := []string{"Pieter", "Peder", "Petar", "peter_dk", "MoviesByPeter"}
	for _, cand := range candidates {
		if sc := scoreQueryMatch("Peter", cand); sc < 50 {
			t.Fatalf("expected Peter to match %q with score >= 50, got %d", cand, sc)
		}
	}

	if sc := scoreQueryMatch("José", "jose_curated"); sc < 80 {
		t.Fatalf("expected diacritic-folded prefix match >= 80, got %d", sc)
	}

	if scExact, scSub := scoreQueryMatch("peter", "peter"), scoreQueryMatch("peter", "MoviesByPeter"); scExact <= scSub {
		t.Fatalf("expected exact match (%d) > substring/token match (%d)", scExact, scSub)
	}
}

func TestDecodeListLikesFallback(t *testing.T) {
	raw := []byte(`{"lists":[{"id":1,"name":"Test","likes":421},{"id":2,"name":"Legacy","likes_count":99}]}`)
	lists, err := decodeListArrayOrWrapper(raw)
	if err != nil {
		t.Fatalf("unexpected decode error: %v", err)
	}
	if len(lists) != 2 || lists[0].Likes != 421 || lists[1].Likes != 99 {
		t.Fatalf("unexpected decoded likes: %+v", lists)
	}
}

func TestBackgroundPosterBackfillAndDiscover(t *testing.T) {
	var topCalls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/lists/101/items/":
			_, _ = w.Write([]byte(`{"movies":[{"id":1,"rank":1,"poster":"/p1.jpg"},{"id":2,"rank":2,"poster":"/p2.jpg"}],"shows":[],"pagination":{"total":2,"has_more":false}}`))
		case "/lists/102/items/":
			_, _ = w.Write([]byte(`{"movies":[],"shows":[],"pagination":{"total":0,"has_more":false}}`))
		case "/external/lists/201/items/":
			_, _ = w.Write([]byte(`{"movies":[{"id":9,"rank":1,"poster":"https://cdn.example.com/e1.jpg"}],"shows":[],"pagination":{"total":1,"has_more":false}}`))
		case "/lists/user/Peder":
			http.NotFound(w, r)
		case "/lists/search":
			_, _ = w.Write([]byte(`[{"id":501,"name":"Noir Picks","user_name":"peter_dk","likes":88,"items":12}]`))
		case "/lists/top":
			topCalls.Add(1)
			_, _ = w.Write([]byte(`[{"id":502,"name":"Nordic Thrillers","user_name":"MoviesByPieter","likes":421,"items":40}]`))
		case "/lists/curated":
			_, _ = w.Write([]byte(`[{"id":503,"name":"Cult Classics","user_name":"giladg2","likes":1321,"items":80}]`))
		case "/lists/501/items/":
			_, _ = w.Write([]byte(`{"movies":[{"id":11,"rank":1,"poster":"/s1.jpg"}],"shows":[],"pagination":{"total":1,"has_more":false}}`))
		case "/lists/502/items/":
			_, _ = w.Write([]byte(`{"movies":[{"id":12,"rank":1,"poster":"/s2.jpg"}],"shows":[],"pagination":{"total":1,"has_more":false}}`))
		default:
			_, _ = w.Write([]byte(`{"movies":[],"shows":[],"pagination":{"total":0,"has_more":false}}`))
		}
	})

	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}

	tmpDir := t.TempDir()
	app := &App{
		statePath:           filepath.Join(tmpDir, "state.json"),
		logPath:             filepath.Join(tmpDir, "sync.log"),
		mdblistBaseURL:      "https://mock.mdblist.local",
		httpCli:             cli,
		siloCli:             cli,
		logger:              hclog.NewNullLogger(),
		seenEvents:          make(map[string]time.Time),
		jobQueue:            make(chan JobRequest, 4),
		discoverPosterCache: make(map[int][]string),
		state: PluginState{
			MDBListAPIKey: "test-key",
			Rules:         make(map[int]*ListSyncRule),
			CachedLists: []MDBListMeta{
				{ID: WatchlistListID, Name: "Watchlist", Category: "watchlist", Type: "watchlist"},
				{ID: 101, Name: "Own", Category: "own", Type: "static", Items: 2},
				{ID: 102, Name: "Empty", Category: "own", Type: "static", Items: 0},
				{ID: 201, Name: "Ext", Category: "external", Type: "external", Items: 1},
			},
		},
	}

	app.StartBackgroundPosterBackfill()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && app.isPosterBackfillRunning() {
		time.Sleep(50 * time.Millisecond)
	}
	if app.isPosterBackfillRunning() {
		t.Fatal("background backfill did not finish in time")
	}

	app.mu.RLock()
	cl := append([]MDBListMeta(nil), app.state.CachedLists...)
	app.mu.RUnlock()
	if len(cl[1].PreviewPosters) != 2 || !strings.HasPrefix(cl[1].PreviewPosters[0], "https://image.tmdb.org/t/p/w342/") {
		t.Fatalf("expected backfilled normalized posters for list 101, got %+v", cl[1].PreviewPosters)
	}
	if len(cl[3].PreviewPosters) != 1 || cl[3].PreviewPosters[0] != "https://cdn.example.com/e1.jpg" {
		t.Fatalf("expected backfilled external poster for list 201, got %+v", cl[3].PreviewPosters)
	}

	// Phonetic creator search "Peder" should match both peter_dk and MoviesByPieter and enrich posters.
	results, err := app.DiscoverMDBList(context.Background(), "user", "Peder")
	if err != nil {
		t.Fatalf("DiscoverMDBList failed: %v", err)
	}
	if len(results) < 2 {
		t.Fatalf("expected >= 2 phonetic/creator matches, got %d: %+v", len(results), results)
	}
	var saw501, saw502 bool
	for _, r := range results {
		if r.ID == 501 && r.Likes == 88 && len(r.PreviewPosters) == 1 {
			saw501 = true
		}
		if r.ID == 502 && r.Likes == 421 && len(r.PreviewPosters) == 1 {
			saw502 = true
		}
	}
	if !saw501 || !saw502 {
		raw, _ := json.Marshal(results)
		t.Fatalf("missing expected creator matches or enriched posters/likes: %s", string(raw))
	}
	if topCalls.Load() != 1 {
		t.Fatalf("expected 1 pooled /lists/top fetch, got %d", topCalls.Load())
	}
}
