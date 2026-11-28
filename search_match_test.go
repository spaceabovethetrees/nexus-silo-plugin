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

	publicmanifest "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"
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

func TestZeroQueryDiscoverBrowse(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/lists/top":
			_, _ = w.Write([]byte(`[
				{"id":701,"name":"Top A1","user_name":"alice","likes":100,"items":10},
				{"id":702,"name":"Top A2","user_name":"alice","likes":90,"items":10},
				{"id":703,"name":"Top A3","user_name":"alice","likes":80,"items":10},
				{"id":704,"name":"Top B1","user_name":"bob","likes":300,"items":10}
			]`))
		case "/lists/curated":
			_, _ = w.Write([]byte(`[{"id":705,"name":"Curated C1","user_name":"carol","likes":50,"items":15}]`))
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
		},
	}

	searchZero, err := app.DiscoverMDBList(context.Background(), "search", "")
	if err != nil || len(searchZero) != 4 || searchZero[0].ID != 704 {
		t.Fatalf("expected search zero-query sorted by likes (704 first), got err=%v results=%+v", err, searchZero)
	}

	userZero, err := app.DiscoverMDBList(context.Background(), "user", "")
	if err != nil {
		t.Fatalf("user zero-query error: %v", err)
	}
	aliceCount := 0
	for _, r := range userZero {
		if r.UserName == "alice" {
			aliceCount++
		}
	}
	if aliceCount != 2 || len(userZero) != 4 || userZero[0].ID != 704 {
		t.Fatalf("expected <=2 lists per creator and sorted by likes desc, got aliceCount=%d results=%+v", aliceCount, userZero)
	}

	curatedZero, err := app.DiscoverMDBList(context.Background(), "curated", "")
	if err != nil || len(curatedZero) != 1 || curatedZero[0].ID != 705 {
		t.Fatalf("expected curated results, got err=%v results=%+v", err, curatedZero)
	}
}

func TestTierDetectionBackfillThrottleAndDiscoverCap(t *testing.T) {
	var posterCalls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/lists/top":
			var entries []map[string]any
			for i := 1; i <= 25; i++ {
				entries = append(entries, map[string]any{
					"id":        800 + i,
					"name":      "Popular",
					"user_name": "creator",
					"likes":     100 - i,
					"items":     10,
				})
			}
			_ = json.NewEncoder(w).Encode(entries)
		case strings.HasPrefix(r.URL.Path, "/lists/") && strings.HasSuffix(r.URL.Path, "/items/"):
			posterCalls.Add(1)
			_, _ = w.Write([]byte(`{"movies":[{"id":1,"rank":1,"poster":"/p.jpg"}],"shows":[],"pagination":{"total":1,"has_more":false}}`))
		default:
			_, _ = w.Write([]byte(`{}`))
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
	freeApp := &App{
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
			MDBListAPIKey: "free-key",
			Profile:       &MDBListProfile{Username: "freeuser", Plan: "Free", IsSupporter: false},
			RateLimit:     RateLimitInfo{Plan: "Free", Limit: 1000, Remaining: 300, Used: 700},
			Rules:         make(map[int]*ListSyncRule),
			CachedLists: []MDBListMeta{
				{ID: 901, Name: "List 1", Category: "own", Type: "static", Items: 5},
			},
		},
	}

	if freeApp.isSupporterTierLocked() {
		t.Fatal("expected free user not to be treated as supporter")
	}

	// Free tier with <350 remaining should skip background backfill without calling item API.
	freeApp.StartBackgroundPosterBackfill()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && freeApp.isPosterBackfillRunning() {
		time.Sleep(20 * time.Millisecond)
	}
	if posterCalls.Load() != 0 {
		t.Fatalf("expected 0 backfill item calls when free quota < 350, got %d", posterCalls.Load())
	}

	// Free tier caps uncached discover poster fetch at 5.
	freeRes, err := freeApp.DiscoverMDBList(context.Background(), "top", "")
	if err != nil {
		t.Fatalf("free discover failed: %v", err)
	}
	if len(freeRes) != 25 || posterCalls.Load() != 5 {
		t.Fatalf("expected free discover to return 25 items with 5 poster fetches, got %d items and %d fetches", len(freeRes), posterCalls.Load())
	}

	// Supporter tier enriches up to 20 uncached discover items.
	posterCalls.Store(0)
	supApp := &App{
		statePath:           filepath.Join(tmpDir, "sup_state.json"),
		logPath:             filepath.Join(tmpDir, "sup_sync.log"),
		mdblistBaseURL:      "https://mock.mdblist.local",
		httpCli:             cli,
		siloCli:             cli,
		logger:              hclog.NewNullLogger(),
		seenEvents:          make(map[string]time.Time),
		jobQueue:            make(chan JobRequest, 4),
		discoverPosterCache: make(map[int][]string),
		state: PluginState{
			MDBListAPIKey: "sup-key",
			Profile:       &MDBListProfile{Username: "supuser", Plan: "Supporter", IsSupporter: true},
			RateLimit:     RateLimitInfo{Plan: "Supporter", Limit: 10000, Remaining: 9900},
			Rules:         make(map[int]*ListSyncRule),
		},
	}
	if !supApp.isSupporterTierLocked() {
		t.Fatal("expected supporter user to be detected")
	}
	if _, err := supApp.DiscoverMDBList(context.Background(), "top", ""); err != nil {
		t.Fatalf("supporter discover failed: %v", err)
	}
	if posterCalls.Load() != 20 {
		t.Fatalf("expected supporter discover to fetch 20 uncached posters, got %d", posterCalls.Load())
	}
}

func TestEmbeddedManifestLoadsCleanly(t *testing.T) {
	m, err := publicmanifest.Load(manifestJSON)
	if err != nil {
		t.Fatalf("embedded manifest.json failed SDK validation: %v", err)
	}
	if m.GetPluginId() != pluginID {
		t.Fatalf("unexpected plugin ID: %s", m.GetPluginId())
	}
}
