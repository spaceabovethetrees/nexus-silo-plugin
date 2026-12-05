package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	publicmanifest "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"
	"github.com/hashicorp/go-hclog"
	"google.golang.org/protobuf/types/known/structpb"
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
	if err != nil || len(searchZero) != 5 || searchZero[0].ID != 704 || searchZero[4].ID != 705 {
		t.Fatalf("expected search zero-query across unified index sorted by likes (704 first, 705 last), got err=%v results=%+v", err, searchZero)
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
	if err != nil || len(curatedZero) != 5 || curatedZero[0].ID != 705 {
		t.Fatalf("expected curated list 705 first with deduplicated supplement up to 5 items, got err=%v results=%+v", err, curatedZero)
	}
}

func TestTierDetectionStillMarksFreeAndUnlocksFullEngine(t *testing.T) {
	var posterCalls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/lists/top":
			var entries []map[string]any
			for i := 1; i <= 35; i++ {
				entries = append(entries, map[string]any{
					"id":        800 + i,
					"name":      "Popular",
					"user_name": "creator",
					"likes":     100 - i,
					"items":     10,
				})
			}
			_ = json.NewEncoder(w).Encode(entries)
		case r.URL.Path == "/lists/curated", r.URL.Path == "/lists/official", r.URL.Path == "/lists/search":
			_, _ = w.Write([]byte(`[]`))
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

	// Tier detection remains accurate for the Free-tier UI banner.
	if freeApp.isSupporterTierLocked() {
		t.Fatal("expected free user not to be treated as supporter")
	}

	// Free key runs the full unthrottled background backfill (no <350 quota pause).
	freeApp.StartBackgroundPosterBackfill()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && freeApp.isPosterBackfillRunning() {
		time.Sleep(20 * time.Millisecond)
	}
	if posterCalls.Load() != 1 {
		t.Fatalf("expected 1 backfill call without free-tier throttling, got %d", posterCalls.Load())
	}

	// Both Free and Supporter enrich up to 30 uncached discover items initially.
	posterCalls.Store(0)
	freeRes, err := freeApp.DiscoverMDBList(context.Background(), "top", "")
	if err != nil {
		t.Fatalf("discover failed: %v", err)
	}
	if len(freeRes) != 36 || posterCalls.Load() != 30 {
		t.Fatalf("expected unthrottled discover to return 36 items (35 top + 1 cached public list) with 30 poster fetches, got %d items and %d fetches", len(freeRes), posterCalls.Load())
	}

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
	if posterCalls.Load() != 30 {
		t.Fatalf("expected supporter discover to fetch 30 uncached posters, got %d", posterCalls.Load())
	}
}

func TestUnifiedDiscoverPoolInModeSearchPostersAndNegativeCache(t *testing.T) {
	var topCalls, curatedCalls, emptyListCalls, errListCalls, poster901Calls atomic.Int32
	errAttempts := atomic.Int32{}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/lists/top":
			topCalls.Add(1)
			if r.URL.Query().Get("limit") != "50" {
				t.Errorf("expected limit=50 on /lists/top, got %q", r.URL.Query().Get("limit"))
			}
			_, _ = w.Write([]byte(`[
				{"id":901,"name":"Top Classics","user_name":"curator1","description":"All time 250 greats","likes":500,"items":250},
				{"id":902,"name":"Empty Top","user_name":"curator2","description":"Nothing here yet","likes":10,"items":5},
				{"id":903,"name":"Flaky Top","user_name":"curator3","description":"Transient failure list","likes":5,"items":5}
			]`))
		case "/lists/curated":
			curatedCalls.Add(1)
			if r.URL.Query().Get("limit") != "50" {
				t.Errorf("expected limit=50 on /lists/curated, got %q", r.URL.Query().Get("limit"))
			}
			_, _ = w.Write([]byte(`[
				{"id":904,"name":"Curated Gems","user_name":"staff","description":"Best cinema picks","likes":800,"items":50}
			]`))
		case "/lists/official", "/lists/search":
			_, _ = w.Write([]byte(`[]`))
		case "/lists/901/items/":
			poster901Calls.Add(1)
			_, _ = w.Write([]byte(`{"movies":[{"id":1,"rank":1,"poster":"/901.jpg"}],"shows":[],"pagination":{"total":1,"has_more":false}}`))
		case "/lists/902/items/":
			emptyListCalls.Add(1)
			_, _ = w.Write([]byte(`{"movies":[],"shows":[],"pagination":{"total":0,"has_more":false}}`))
		case "/lists/903/items/":
			errListCalls.Add(1)
			if errAttempts.Add(1) == 1 {
				http.Error(w, "upstream blip", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"movies":[{"id":2,"rank":1,"poster":"/903.jpg"}],"shows":[],"pagination":{"total":1,"has_more":false}}`))
		default:
			_, _ = w.Write([]byte(`{"movies":[{"id":3,"rank":1,"poster":"/904.jpg"}],"shows":[],"pagination":{"total":1,"has_more":false}}`))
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
		statePath:             filepath.Join(tmpDir, "state.json"),
		logPath:               filepath.Join(tmpDir, "sync.log"),
		mdblistBaseURL:        "https://mock.mdblist.local",
		httpCli:               cli,
		siloCli:               cli,
		logger:                hclog.NewNullLogger(),
		seenEvents:            make(map[string]time.Time),
		jobQueue:              make(chan JobRequest, 4),
		discoverPosterCache:   make(map[int][]string),
		discoverPosterEmptyAt: make(map[int]time.Time),
		state: PluginState{
			MDBListAPIKey: "sup-key",
			Profile:       &MDBListProfile{Username: "sup", Plan: "Supporter", IsSupporter: true},
			RateLimit:     RateLimitInfo{Limit: 10000, Remaining: 9900},
			Rules:         make(map[int]*ListSyncRule),
		},
	}

	// All 4 zero-query browse modes + in-mode searches reuse a single pooled fetch.
	topAll, err := app.DiscoverMDBList(context.Background(), "top", "")
	if err != nil || len(topAll) != 4 || topAll[0].ID != 901 || topAll[1].ID != 902 || topAll[2].ID != 903 {
		t.Fatalf("expected 3 primary top items + 1 curated supplement (4 total), got err=%v len=%d", err, len(topAll))
	}
	if _, err := app.DiscoverMDBList(context.Background(), "curated", ""); err != nil {
		t.Fatalf("curated failed: %v", err)
	}
	if _, err := app.DiscoverMDBList(context.Background(), "search", ""); err != nil {
		t.Fatalf("search zero failed: %v", err)
	}
	if _, err := app.DiscoverMDBList(context.Background(), "user", ""); err != nil {
		t.Fatalf("user zero failed: %v", err)
	}
	if topCalls.Load() != 1 || curatedCalls.Load() != 1 {
		t.Fatalf("expected unified 15m pool (1 top, 1 curated), got top=%d curated=%d", topCalls.Load(), curatedCalls.Load())
	}

	// In-mode query matches against description on top & curated pools.
	top250, err := app.DiscoverMDBList(context.Background(), "top", "250")
	if err != nil || len(top250) != 1 || top250[0].ID != 901 {
		t.Fatalf("expected top in-mode search '250' to match 901, got err=%v res=%+v", err, top250)
	}
	curBest, err := app.DiscoverMDBList(context.Background(), "curated", "best")
	if err != nil || len(curBest) != 1 || curBest[0].ID != 904 {
		t.Fatalf("expected curated in-mode search 'best' to match 904, got err=%v res=%+v", err, curBest)
	}

	// Empty list 902 is negative-cached (1 call total), whereas failed list 903 retries cleanly and succeeds.
	if emptyListCalls.Load() != 1 {
		t.Fatalf("expected empty list 902 to be probed once and negative-cached, got %d", emptyListCalls.Load())
	}
	if errListCalls.Load() != 2 {
		t.Fatalf("expected errored list 903 not to be negative-cached and retry on 2nd call, got %d calls", errListCalls.Load())
	}

	// Lazy mode="posters" parses IDs cleanly and uses discoverPosterCache with 0 redundant fetches for 901.
	poster901CallsBefore := poster901Calls.Load()
	lazyRes, err := app.DiscoverMDBList(context.Background(), "posters", "901, -5, bad, 901, 903")
	if err != nil {
		t.Fatalf("mode=posters failed: %v", err)
	}
	if len(lazyRes) != 2 || len(lazyRes[0].PreviewPosters) != 1 || len(lazyRes[1].PreviewPosters) != 1 {
		t.Fatalf("expected 2 enriched poster entries for 901 & 903, got %+v", lazyRes)
	}
	if poster901Calls.Load() != poster901CallsBefore {
		t.Fatalf("expected cached poster 901 not to be re-fetched, got before=%d after=%d", poster901CallsBefore, poster901Calls.Load())
	}
}

func TestBackfillProbedEmptyCountRetriesOnItemChange(t *testing.T) {
	var emptyCalls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/lists/102/items/" {
			if emptyCalls.Add(1) == 1 {
				_, _ = w.Write([]byte(`{"movies":[],"shows":[],"pagination":{"total":0,"has_more":false}}`))
				return
			}
			_, _ = w.Write([]byte(`{"movies":[{"id":1,"rank":1,"poster":"/new1.jpg"},{"id":2,"rank":2,"poster":"/new2.jpg"}],"shows":[],"pagination":{"total":2,"has_more":false}}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})

	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}

	waitBackfill := func(a *App) {
		a.StartBackgroundPosterBackfill()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && a.isPosterBackfillRunning() {
			time.Sleep(20 * time.Millisecond)
		}
	}

	tmpDir := t.TempDir()
	app := &App{
		statePath:        filepath.Join(tmpDir, "state.json"),
		logPath:          filepath.Join(tmpDir, "sync.log"),
		mdblistBaseURL:   "https://mock.mdblist.local",
		httpCli:          cli,
		siloCli:          cli,
		logger:           hclog.NewNullLogger(),
		seenEvents:       make(map[string]time.Time),
		jobQueue:         make(chan JobRequest, 4),
		probedEmptyCount: make(map[string]int),
		state: PluginState{
			MDBListAPIKey: "test-key",
			Rules:         make(map[int]*ListSyncRule),
			CachedLists: []MDBListMeta{
				{ID: 102, Name: "Empty", Category: "own", Type: "static", Items: 0},
			},
		},
	}

	// First run probes once and records probedEmptyCount["own:102"] = 0.
	waitBackfill(app)
	// Second run with unchanged Items == 0 must skip probing.
	waitBackfill(app)
	if emptyCalls.Load() != 1 {
		t.Fatalf("expected second backfill with unchanged Items=0 to skip probing, got %d calls", emptyCalls.Load())
	}

	// Simulate refresh where list Items changed from 0 to 2.
	app.mu.Lock()
	app.state.CachedLists[0].Items = 2
	app.mu.Unlock()

	waitBackfill(app)
	if emptyCalls.Load() != 2 {
		t.Fatalf("expected backfill to retry after Items changed from 0 to 2, got %d calls", emptyCalls.Load())
	}
	app.mu.RLock()
	gotPosters := len(app.state.CachedLists[0].PreviewPosters)
	app.mu.RUnlock()
	if gotPosters != 2 {
		t.Fatalf("expected 2 backfilled posters after retry, got %d", gotPosters)
	}
}

func TestOfficialListsAndFranchisesDiscoverAndSync(t *testing.T) {
	var officialCalls, officialSlugItemCalls, dislikeCalls atomic.Int32

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/lists/official":
			officialCalls.Add(1)
			_, _ = w.Write([]byte(`[
				{"id":80,"user_id":0,"user_name":"official","name":"JustWatch Streaming Charts Movies & Shows","slug":"justwatch-streaming-charts","description":"JustWatch charts","items":297,"movies":149,"shows":148,"source":"official","private":false},
				{"id":63,"user_id":0,"user_name":"official","name":"Popular Movies & Shows","slug":"popular","description":"Popular titles","items":200,"movies":100,"shows":100,"source":"official","private":false}
			]`))
		case r.URL.Path == "/lists/80/items/":
			http.NotFound(w, r)
		case r.URL.Path == "/lists/official/justwatch-streaming-charts/items":
			officialSlugItemCalls.Add(1)
			_, _ = w.Write([]byte(`{
				"movies":[{"id":2609,"mediatype":"movie","title":"Planes, Trains and Automobiles","rank":1,"poster":"/m1.jpg"}],
				"shows":[{"id":291507,"mediatype":"show","title":"The Body","rank":1,"poster":"/s1.jpg"}],
				"pagination":{"offset":0,"limit":10,"total":297,"has_more":false}
			}`))
		case r.URL.Path == "/lists/official/popular/items":
			officialSlugItemCalls.Add(1)
			_, _ = w.Write([]byte(`{
				"movies":[{"id":100,"mediatype":"movie","title":"Popular Movie","rank":1,"poster":"/pm1.jpg"}],
				"shows":[{"id":200,"mediatype":"show","title":"Popular Show","rank":2,"poster":"/ps1.jpg"}],
				"pagination":{"offset":0,"limit":10,"total":200,"has_more":false}
			}`))
		case r.URL.Path == "/lists/top":
			_, _ = w.Write([]byte(`[{"id":601,"name":"MCU Chronological Universe","slug":"mcu","user_name":"fan1","likes":400,"items":45,"mediatype":"movie"}]`))
		case r.URL.Path == "/lists/curated":
			_, _ = w.Write([]byte(`[{"id":602,"name":"Indie Gems","slug":"indie-gems","user_name":"fan2","likes":90,"items":20,"mediatype":"movie"}]`))
		case r.URL.Path == "/lists/search":
			q := r.URL.Query().Get("query")
			switch q {
			case "universe":
				_, _ = w.Write([]byte(`[{"id":603,"name":"Star Wars Universe","slug":"star-wars-universe","user_name":"lucasfan","likes":350,"items":25,"mediatype":"movie"}]`))
			case "saga":
				_, _ = w.Write([]byte(`[{"id":604,"name":"James Bond 007 Collection","slug":"james-bond-007","user_name":"bond","likes":220,"items":26,"mediatype":"movie"}]`))
			case "trilogy":
				_, _ = w.Write([]byte(`[{"id":605,"name":"Lord of the Rings Trilogy","slug":"lotr-trilogy","user_name":"tolkien","likes":180,"items":3,"mediatype":"movie"}]`))
			case "star wars":
				_, _ = w.Write([]byte(`[{"id":603,"name":"Star Wars Universe","slug":"star-wars-universe","user_name":"lucasfan","likes":350,"items":25,"mediatype":"movie"}]`))
			default:
				_, _ = w.Write([]byte(`[]`))
			}
		case r.URL.Path == "/api/v2/libraries":
			_, _ = w.Write([]byte(`{"items":[{"id":"lib-mov","name":"Movies","type":"movies","enabled":true},{"id":"lib-tv","name":"TV","type":"series","enabled":true}]}`))
		case strings.HasPrefix(r.URL.Path, "/lists/") && strings.HasSuffix(r.URL.Path, "/like"):
			dislikeCalls.Add(1)
			http.NotFound(w, r)
		default:
			_, _ = w.Write([]byte(`{"movies":[{"id":1,"rank":1,"poster":"/p.jpg"}],"shows":[],"pagination":{"total":1,"has_more":false}}`))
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
		statePath:             filepath.Join(tmpDir, "state.json"),
		logPath:               filepath.Join(tmpDir, "sync.log"),
		mdblistBaseURL:        "https://mock.mdblist.local",
		httpCli:               cli,
		siloCli:               cli,
		logger:                hclog.NewNullLogger(),
		seenEvents:            make(map[string]time.Time),
		jobQueue:              make(chan JobRequest, 4),
		discoverPosterCache:   make(map[int][]string),
		discoverPosterEmptyAt: make(map[int]time.Time),
		probedEmptyCount:      make(map[string]int),
		state: PluginState{
			MDBListAPIKey: "sup-key",
			SiloAPIKey:    "silo-key",
			SiloBaseURL:   "https://mock.mdblist.local",
			Profile:       &MDBListProfile{Username: "sup", Plan: "Supporter", IsSupporter: true},
			RateLimit:     RateLimitInfo{Plan: "Supporter", Limit: 10000, Remaining: 9900},
			Rules:         make(map[int]*ListSyncRule),
		},
	}

	// Official Discover fetches /lists/official once and resolves items via /lists/official/{slug}/items.
	offMovies, err := app.DiscoverMDBListWithMedia(context.Background(), "official", "", "movie")
	if err != nil || len(offMovies) != 2 {
		t.Fatalf("expected 2 official lists (movie scope), got err=%v len=%d", err, len(offMovies))
	}
	if offMovies[0].Items != 149 || len(offMovies[0].PreviewPosters) != 1 || !strings.HasSuffix(offMovies[0].PreviewPosters[0], "/m1.jpg") {
		t.Fatalf("expected movie-scoped official count 149 & movie poster /m1.jpg, got items=%d posters=%+v", offMovies[0].Items, offMovies[0].PreviewPosters)
	}

	offShows, err := app.DiscoverMDBListWithMedia(context.Background(), "official", "", "show")
	if err != nil || len(offShows) != 2 {
		t.Fatalf("expected 2 official lists (show scope), got err=%v len=%d", err, len(offShows))
	}
	if offShows[0].Items != 148 || len(offShows[0].PreviewPosters) != 1 || !strings.HasSuffix(offShows[0].PreviewPosters[0], "/s1.jpg") {
		t.Fatalf("expected show-scoped official count 148 & show poster /s1.jpg, got items=%d posters=%+v", offShows[0].Items, offShows[0].PreviewPosters)
	}
	if officialCalls.Load() != 1 {
		t.Fatalf("expected /lists/official cached in discoverOfficialPool (1 call), got %d", officialCalls.Load())
	}

	// Adding single-media Official List via SaveDiscoverList assigns deterministic negative ID, movie-scoped libs, and splits items in fetchMDBListItemsForMeta.
	addedID, err := app.SaveDiscoverList(context.Background(), offMovies[0].MDBListMeta, "movie")
	if err != nil || addedID >= -1 {
		t.Fatalf("expected valid deterministic negative official ID, got %d err=%v", addedID, err)
	}
	app.mu.RLock()
	rule := app.state.Rules[addedID]
	var addedMeta MDBListMeta
	for _, cl := range app.state.CachedLists {
		if cl.ID == addedID {
			addedMeta = cl
			break
		}
	}
	app.mu.RUnlock()
	if addedMeta.Category != "official" || addedMeta.Slug != "justwatch-streaming-charts" || addedMeta.Items != 149 {
		t.Fatalf("unexpected saved official metadata: %+v", addedMeta)
	}
	if addedMeta.Name != "JustWatch Streaming Charts (Movies)" {
		t.Fatalf("expected stripped scoped official title 'JustWatch Streaming Charts (Movies)', got %q", addedMeta.Name)
	}
	if got := formatOfficialScopedTitle("Most Watched Movies & Shows (Past Week)", "show"); got != "Most Watched (Past Week) (TV Shows)" {
		t.Fatalf("unexpected formatted show title: %q", got)
	}
	if got := formatOfficialScopedTitle("JustWatch Streaming Charts Movies & Shows", ""); got != "JustWatch Streaming Charts Movies & Shows" {
		t.Fatalf("unexpected un-scoped all title: %q", got)
	}
	if rule == nil || len(rule.LibraryIDs) != 1 || rule.LibraryIDs[0] != "lib-mov" {
		t.Fatalf("expected movie-scoped official list to select lib-mov library, got rule=%+v", rule)
	}

	items, _, err := app.fetchMDBListItemsForMeta(context.Background(), addedMeta, 0)
	if err != nil || len(items) != 1 || items[0].MediaType != "movie" {
		t.Fatalf("expected only movie items when fetching movie-scoped official list, got err=%v items=%+v", err, items)
	}

	// Removing official list via RemoveDiscoverList succeeds locally with 0 HTTP DELETE /like calls.
	if err := app.RemoveDiscoverList(context.Background(), addedID); err != nil {
		t.Fatalf("RemoveDiscoverList for official list failed: %v", err)
	}
	if dislikeCalls.Load() != 0 {
		t.Fatalf("expected 0 HTTP /like calls when removing official list, got %d", dislikeCalls.Load())
	}

	// Franchises zero-query aggregates MCU (pool), Star Wars, Bond, LOTR while excluding Indie Gems.
	franchZero, err := app.DiscoverMDBListWithMedia(context.Background(), "franchises", "", "")
	if err != nil {
		t.Fatalf("franchises zero-query failed: %v", err)
	}
	seenIDs := map[int]bool{}
	for _, f := range franchZero {
		seenIDs[f.ID] = true
	}
	if !seenIDs[601] || !seenIDs[603] || !seenIDs[604] || !seenIDs[605] || seenIDs[602] {
		t.Fatalf("unexpected franchise zero-query set: %+v", seenIDs)
	}

	// Franchises live query matches Star Wars cleanly.
	franchQ, err := app.DiscoverMDBListWithMedia(context.Background(), "franchises", "star wars", "")
	if err != nil || len(franchQ) == 0 || franchQ[0].ID != 603 {
		t.Fatalf("expected star wars franchise query match 603, got err=%v res=%+v", err, franchQ)
	}
	if officialSlugItemCalls.Load() == 0 {
		t.Fatal("expected official slug items endpoint to be called")
	}
}

func TestMediaScopePreSliceFilteringAndCreatorPool(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/lists/top":
			// 30 high-like shows first + 35 lower-like movies + empty-mediatype curated/movie titles.
			var entries []map[string]any
			for i := 1; i <= 30; i++ {
				entries = append(entries, map[string]any{
					"id":        1000 + i,
					"name":      "Popular Show",
					"user_name": "showcreator" + strconv.Itoa(i),
					"mediatype": "show",
					"likes":     1000 - i,
					"items":     20,
				})
			}
			for i := 1; i <= 35; i++ {
				entries = append(entries, map[string]any{
					"id":        2000 + i,
					"name":      "Great Cinema",
					"user_name": "moviecreator" + strconv.Itoa(i),
					"mediatype": "movie",
					"likes":     500 - i,
					"items":     25,
				})
			}
			_ = json.NewEncoder(w).Encode(entries)
		case "/lists/curated":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 3001, "name": "Best Thriller Films", "user_name": "cur1", "mediatype": "", "likes": 450, "items": 50},
				{"id": 3002, "name": "Top TV Series", "user_name": "cur2", "mediatype": "", "likes": 440, "items": 30},
				{"id": 3003, "name": "Best Movies & Shows Mix", "user_name": "cur3", "mediatype": "", "likes": 430, "items": 80},
			})
		default:
			_, _ = w.Write([]byte(`{"movies":[{"id":1,"rank":1,"poster":"/p.jpg"}],"shows":[],"pagination":{"total":1,"has_more":false}}`))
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
		statePath:             filepath.Join(tmpDir, "state.json"),
		logPath:               filepath.Join(tmpDir, "sync.log"),
		mdblistBaseURL:        "https://mock.mdblist.local",
		httpCli:               cli,
		siloCli:               cli,
		logger:                hclog.NewNullLogger(),
		seenEvents:            make(map[string]time.Time),
		jobQueue:              make(chan JobRequest, 4),
		discoverPosterCache:   make(map[int][]string),
		discoverPosterEmptyAt: make(map[int]time.Time),
		state: PluginState{
			MDBListAPIKey: "sup-key",
			Profile:       &MDBListProfile{Username: "sup", Plan: "Supporter", IsSupporter: true},
			RateLimit:     RateLimitInfo{Plan: "Supporter", Limit: 10000, Remaining: 9900},
			Rules:         make(map[int]*ListSyncRule),
		},
	}

	// Movie filter in By Creator must pre-filter before capping, yielding > 30 movie lists (up to 40)
	// even though 30 high-like show lists sit above them in discoverPool.
	userMovies, err := app.DiscoverMDBListWithMedia(context.Background(), "user", "", "movie")
	if err != nil {
		t.Fatalf("user movie discover failed: %v", err)
	}
	if len(userMovies) != 36 {
		t.Fatalf("expected 36 movie-scoped creator lists (35 typed + 1 curated 'Films'), got %d", len(userMovies))
	}
	for _, r := range userMovies {
		if r.ID == 3002 || r.ID == 3003 || (r.MediaType != nil && *r.MediaType == "show") {
			t.Fatalf("unexpected non-movie entry in movie-scoped By Creator results: %+v", r)
		}
	}

	// Curated with Show filter places curated "Top TV Series" (3002) first, supplements with show lists, and excludes movie & mixed lists.
	curShows, err := app.DiscoverMDBListWithMedia(context.Background(), "curated", "", "show")
	if err != nil {
		t.Fatalf("curated show discover failed: %v", err)
	}
	if len(curShows) != 31 || curShows[0].ID != 3002 {
		t.Fatalf("expected curated list 3002 first + 30 show supplements (31 total) for curated+show, got len=%d first=%+v", len(curShows), curShows)
	}
	for _, r := range curShows {
		if r.ID == 3001 || r.ID == 3003 || (r.MediaType != nil && *r.MediaType == "movie") {
			t.Fatalf("unexpected non-show entry in curated+show results: %+v", r)
		}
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

func TestRateLimit429CircuitBreakerStopsWorkers(t *testing.T) {
	var itemCalls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		itemCalls.Add(1)
		w.Header().Set("Retry-After", "45")
		http.Error(w, `{"error":"rate limit exceeded"}`, http.StatusTooManyRequests)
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
			MDBListAPIKey: "key-1",
			Rules:         make(map[int]*ListSyncRule),
			CachedLists: []MDBListMeta{
				{ID: 101, Name: "List 1", Category: "own", Type: "static", Items: 5},
			},
		},
	}

	if _, err := app.mdblistGET(context.Background(), "/lists/101/items/", nil); err == nil {
		t.Fatal("expected HTTP 429 error")
	}
	if !app.isRateLimited() {
		t.Fatal("expected app.isRateLimited() to be true after HTTP 429")
	}

	beforeCalls := itemCalls.Load()
	results := []DiscoverListResult{{MDBListMeta: MDBListMeta{ID: 101, Items: 5}}}
	app.enrichDiscoverPosters(results, 30)
	_ = app.getDiscoverIndex(context.Background())
	app.StartBackgroundPosterBackfill()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && app.isPosterBackfillRunning() {
		time.Sleep(15 * time.Millisecond)
	}
	if itemCalls.Load() != beforeCalls {
		t.Fatalf("expected 0 worker/discoverIndex HTTP calls while rate-limited, got +%d", itemCalls.Load()-beforeCalls)
	}
}

func TestAPIKeyChangeWipesAllCachesAndBumpsEpoch(t *testing.T) {
	tmpDir := t.TempDir()
	app := &App{
		statePath:             filepath.Join(tmpDir, "state.json"),
		logPath:               filepath.Join(tmpDir, "sync.log"),
		logger:                hclog.NewNullLogger(),
		seenEvents:            make(map[string]time.Time),
		jobQueue:              make(chan JobRequest, 4),
		cacheEpoch:            1,
		discoverPosterCache:   map[int][]string{101: {"/p.jpg"}},
		discoverPosterOrder:   []int{101},
		discoverPosterEmptyAt: map[int]time.Time{102: time.Now()},
		probedEmptyCount:      map[string]int{"own:102": 0},
		rateLimitedUntil:      time.Now().Add(time.Minute),
		discoverIndex: &DiscoverIndex{
			BuiltAt: time.Now(),
			Entries: []CatalogEntry{{MDBListMeta: MDBListMeta{ID: 101, Name: "Cached"}}},
		},
		state: PluginState{
			MDBListAPIKey: "old-key",
			Profile:       &MDBListProfile{Username: "alice", IsSupporter: true},
			RateLimit:     RateLimitInfo{Limit: 10000, Remaining: 9999},
			Stats:         &MDBListStats{Summary: MDBListStatsSummary{YearMovies: 10}},
			Achievements:  &MDBListAchievementsSummary{Unlocked: 1},
			CachedLists:   []MDBListMeta{{ID: 101, Category: "own"}},
			Rules:         make(map[int]*ListSyncRule),
		},
	}

	val, err := structpb.NewStruct(map[string]any{"mdblist_api_key": "new-key"})
	if err != nil {
		t.Fatalf("structpb.NewStruct failed: %v", err)
	}
	app.ApplyConfigEntries([]*pluginv1.ConfigEntry{{Key: "settings", Value: val}})

	app.mu.RLock()
	epoch := app.cacheEpoch
	prof := app.state.Profile
	rl := app.state.RateLimit
	stats := app.state.Stats
	ach := app.state.Achievements
	cachedListsLen := len(app.state.CachedLists)
	probedLen := len(app.probedEmptyCount)
	rateLimited := !app.rateLimitedUntil.IsZero()
	app.mu.RUnlock()

	app.discoverMu.RLock()
	idx := app.discoverIndex
	emptyLen := len(app.discoverPosterEmptyAt)
	app.discoverMu.RUnlock()

	app.discoverPosterMu.RLock()
	posterCacheLen := len(app.discoverPosterCache)
	posterOrderLen := len(app.discoverPosterOrder)
	app.discoverPosterMu.RUnlock()

	if epoch != 2 || prof != nil || rl.Limit != 0 || stats != nil || ach != nil || cachedListsLen != 0 || probedLen != 0 || rateLimited {
		t.Fatalf("expected full state/rate-limit reset & epoch=2, got epoch=%d prof=%v rl=%+v stats=%v cachedLists=%d probed=%d rateLimited=%v", epoch, prof, rl, stats, cachedListsLen, probedLen, rateLimited)
	}
	if idx != nil || emptyLen != 0 || posterCacheLen != 0 || posterOrderLen != 0 {
		t.Fatalf("expected all discover caches cleared, got idx=%v empty=%d poster=%d order=%d", idx, emptyLen, posterCacheLen, posterOrderLen)
	}
	if len(app.jobQueue) != 1 {
		t.Fatalf("expected refresh job queued on non-empty key change, got %d jobs", len(app.jobQueue))
	}
}

func TestPosterCacheFIFOEvictionCap2000(t *testing.T) {
	app := &App{
		discoverPosterCache: make(map[int][]string),
	}
	for i := 1; i <= 2005; i++ {
		app.cacheDiscoverPosters(map[int][]string{i: {"/p" + strconv.Itoa(i) + ".jpg"}})
	}

	app.discoverPosterMu.RLock()
	cacheLen := len(app.discoverPosterCache)
	orderLen := len(app.discoverPosterOrder)
	_, hasOne := app.discoverPosterCache[1]
	_, hasFive := app.discoverPosterCache[5]
	_, hasSix := app.discoverPosterCache[6]
	_, hasLast := app.discoverPosterCache[2005]
	app.discoverPosterMu.RUnlock()

	if cacheLen != posterCacheMaxEntries || orderLen != posterCacheMaxEntries {
		t.Fatalf("expected poster cache capped at %d, got cache=%d order=%d", posterCacheMaxEntries, cacheLen, orderLen)
	}
	if hasOne || hasFive || !hasSix || !hasLast {
		t.Fatalf("unexpected FIFO eviction state: has1=%v has5=%v has6=%v has2005=%v", hasOne, hasFive, hasSix, hasLast)
	}
}

func TestLazyOfficialPostersMediaScopeAndPaginatedSearch(t *testing.T) {
	var offset0Seen, offset50Seen atomic.Bool
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/lists/official":
			_, _ = w.Write([]byte(`[
				{"id":63,"user_name":"official","name":"Popular Movies & Shows","slug":"popular","items":200,"movies":100,"shows":100},
				{"id":80,"user_name":"official","name":"JustWatch Streaming Charts Movies & Shows","slug":"justwatch-streaming-charts","items":297,"movies":149,"shows":148}
			]`))
		case "/lists/official/popular/items":
			if r.URL.Query().Get("mediatype") != "movie" {
				t.Errorf("expected mediatype=movie for official:popular:movie, got %q", r.URL.Query().Get("mediatype"))
			}
			_, _ = w.Write([]byte(`{"movies":[{"id":1,"rank":1,"poster":"/pop-m.jpg"}],"shows":[],"pagination":{"total":100,"has_more":false}}`))
		case "/lists/official/justwatch-streaming-charts/items":
			if r.URL.Query().Get("mediatype") != "show" {
				t.Errorf("expected mediatype=show for official:justwatch-streaming-charts:show, got %q", r.URL.Query().Get("mediatype"))
			}
			_, _ = w.Write([]byte(`{"movies":[],"shows":[{"id":2,"rank":1,"poster":"/jw-s.jpg"}],"pagination":{"total":148,"has_more":false}}`))
		case "/lists/top":
			_, _ = w.Write([]byte(`[
				{"id":4001,"name":"Star Trek Episodes & Seasons Chronology","slug":"star-trek-chronology","user_name":"trekkie","likes":300,"items":900},
				{"id":4002,"name":"Arrowverse Watch Order Seasons","slug":"arrowverse","user_name":"dc_tv","likes":280,"items":700},
				{"id":4003,"name":"Star Wars Movies Saga","slug":"star-wars-movies","user_name":"jedi","likes":500,"items":12},
				{"id":4004,"name":"Marvel Universe Movies & Shows","slug":"marvel-all","user_name":"stan","likes":600,"items":80}
			]`))
		case "/lists/curated":
			_, _ = w.Write([]byte(`[]`))
		case "/lists/search":
			q := r.URL.Query().Get("query")
			if q != "thriller" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			off := r.URL.Query().Get("offset")
			startID := 5000
			if off == "50" {
				offset50Seen.Store(true)
				startID = 5050
			} else {
				offset0Seen.Store(true)
			}
			var items []map[string]any
			for i := 0; i < 50; i++ {
				items = append(items, map[string]any{
					"id":        startID + i,
					"name":      "Thriller Pick " + strconv.Itoa(startID+i),
					"user_name": "curator",
					"likes":     100 - i,
					"items":     20,
				})
			}
			_ = json.NewEncoder(w).Encode(items)
		default:
			_, _ = w.Write([]byte(`{"movies":[{"id":1,"rank":1,"poster":"/p.jpg"}],"shows":[],"pagination":{"total":1,"has_more":false}}`))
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
		statePath:             filepath.Join(tmpDir, "state.json"),
		logPath:               filepath.Join(tmpDir, "sync.log"),
		mdblistBaseURL:        "https://mock.mdblist.local",
		httpCli:               cli,
		siloCli:               cli,
		logger:                hclog.NewNullLogger(),
		seenEvents:            make(map[string]time.Time),
		jobQueue:              make(chan JobRequest, 4),
		discoverPosterCache:   make(map[int][]string),
		discoverPosterEmptyAt: make(map[int]time.Time),
		state: PluginState{
			MDBListAPIKey: "sup-key",
			Rules:         make(map[int]*ListSyncRule),
		},
	}

	// Lazy mode="posters" supports official:<slug>:<media> cleanly.
	lazyOff, err := app.DiscoverMDBList(context.Background(), "posters", "official:popular:movie, official:justwatch-streaming-charts:show")
	if err != nil || len(lazyOff) != 2 {
		t.Fatalf("expected 2 official lazy poster results, got err=%v len=%d", err, len(lazyOff))
	}
	if len(lazyOff[0].PreviewPosters) != 1 || !strings.HasSuffix(lazyOff[0].PreviewPosters[0], "/pop-m.jpg") {
		t.Fatalf("expected /pop-m.jpg for official:popular:movie, got %+v", lazyOff[0])
	}
	if len(lazyOff[1].PreviewPosters) != 1 || !strings.HasSuffix(lazyOff[1].PreviewPosters[0], "/jw-s.jpg") {
		t.Fatalf("expected /jw-s.jpg for official:justwatch-streaming-charts:show, got %+v", lazyOff[1])
	}

	// Franchises + TV Shows matches Star Trek & Arrowverse while excluding movie-only & mixed lists.
	franchShows, err := app.DiscoverMDBListWithMedia(context.Background(), "franchises", "", "show")
	if err != nil {
		t.Fatalf("franchises show failed: %v", err)
	}
	if len(franchShows) != 2 || franchShows[0].ID != 4001 || franchShows[1].ID != 4002 {
		t.Fatalf("expected Star Trek (4001) and Arrowverse (4002) for franchises+show, got %+v", franchShows)
	}

	// Live query fetches 2 paginated pages (offset=0 & offset=50) cleanly (>50 results).
	searchRes, err := app.DiscoverMDBListWithMedia(context.Background(), "search", "thriller", "")
	if err != nil {
		t.Fatalf("paginated search failed: %v", err)
	}
	if !offset0Seen.Load() || !offset50Seen.Load() || len(searchRes) != 100 {
		t.Fatalf("expected offset=0 & offset=50 with 100 merged results, got off0=%v off50=%v len=%d", offset0Seen.Load(), offset50Seen.Load(), len(searchRes))
	}
}

func TestHeroBackdropsTasteMatchingAndCacheReset(t *testing.T) {
	var tmdbHits atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/lists/101/items/":
			_, _ = w.Write([]byte(`{
				"movies":[
					{"id":27205,"mediatype":"movie","title":"Inception","ids":{"tmdb":27205}},
					{"id":862,"mediatype":"movie","title":"Toy Story","ids":{"tmdb":862}},
					{"id":999,"mediatype":"movie","title":"No Backdrop","ids":{"tmdb":999}}
				],
				"shows":[
					{"id":1396,"mediatype":"show","title":"Breaking Bad","ids":{"tmdb":1396}}
				],
				"pagination":{"total":4,"has_more":false}
			}`))
		case "/sync/watched":
			_, _ = w.Write([]byte(`{
				"movies":[{"movie":{"ids":{"tmdb":603}}}],
				"shows":[{"ids":{"tmdb":1429}}]
			}`))
		case "/tmdb/movie/27205":
			tmdbHits.Add(1)
			_, _ = w.Write([]byte(`{"title":"Inception","year":2010,"backdrop":"https://image.tmdb.org/t/p/w1920_and_h800_multi_faces/inception.jpg","certification":"PG-13","genres":[{"id":1,"title":"Action"},{"id":16,"title":"Science Fiction"}]}`))
		case "/tmdb/movie/603":
			tmdbHits.Add(1)
			_, _ = w.Write([]byte(`{"title":"The Matrix","year":1999,"backdrop":"https://image.tmdb.org/t/p/w1920_and_h800_multi_faces/matrix.jpg","certification":"R","genres":[{"id":16,"title":"Science Fiction"}]}`))
		case "/tmdb/show/1396":
			tmdbHits.Add(1)
			_, _ = w.Write([]byte(`{"title":"Breaking Bad","year":2008,"backdrop":"https://image.tmdb.org/t/p/w1920_and_h800_multi_faces/bb.jpg","certification":"TV-MA","genres":[{"id":4,"title":"Crime"}]}`))
		case "/tmdb/movie/862":
			tmdbHits.Add(1)
			_, _ = w.Write([]byte(`{"title":"Toy Story","year":1995,"backdrop":"https://image.tmdb.org/t/p/w1920_and_h800_multi_faces/toystory.jpg","certification":"G","genres":[{"id":10,"title":"Animation"},{"id":11,"title":"Family"}]}`))
		case "/tmdb/show/1429":
			tmdbHits.Add(1)
			_, _ = w.Write([]byte(`{"title":"Attack on Titan","year":2013,"backdrop":"https://image.tmdb.org/t/p/w1920_and_h800_multi_faces/aot.jpg","certification":"TV-MA","genres":[{"id":12,"title":"Anime"}]}`))
		case "/tmdb/movie/999":
			tmdbHits.Add(1)
			_, _ = w.Write([]byte(`{"title":"Missing Backdrop","year":2020,"backdrop":"","certification":"PG","genres":[{"id":1,"title":"Drama"}]}`))
		default:
			_, _ = w.Write([]byte(`[]`))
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
		statePath:             filepath.Join(tmpDir, "state.json"),
		logPath:               filepath.Join(tmpDir, "sync.log"),
		mdblistBaseURL:        "https://mock.mdblist.local",
		httpCli:               cli,
		siloCli:               cli,
		logger:                hclog.NewNullLogger(),
		seenEvents:            make(map[string]time.Time),
		jobQueue:              make(chan JobRequest, 4),
		cacheEpoch:            1,
		discoverPosterCache:   make(map[int][]string),
		discoverPosterEmptyAt: make(map[int]time.Time),
		state: PluginState{
			MDBListAPIKey: "sup-key",
			Stats: &MDBListStats{
				Summary: MDBListStatsSummary{
					TopGenre: MDBListTopGenre{Name: "Sci-Fi", Count: 50, Pct: 40},
				},
			},
			CachedLists: []MDBListMeta{
				{ID: 101, Name: "Favorites", Category: "own", Type: "static", Items: 4},
			},
			Rules: make(map[int]*ListSyncRule),
		},
	}

	// Non-animation user excludes Animation/Anime/G-Family and prioritizes TopGenre ("Sci-Fi" == "Science Fiction").
	backdrops := app.refreshHeroBackdrops(context.Background())
	if len(backdrops) != 3 {
		t.Fatalf("expected 3 non-animation backdrops (Inception, Matrix, Breaking Bad), got %+v", backdrops)
	}
	if backdrops[2].Title != "Breaking Bad" {
		t.Fatalf("expected TopGenre Sci-Fi items before Breaking Bad, got order=%+v", backdrops)
	}
	for _, b := range backdrops {
		if b.Title == "Toy Story" || b.Title == "Attack on Titan" || b.Title == "Missing Backdrop" {
			t.Fatalf("unexpected filtered hero backdrop included: %+v", b)
		}
	}

	// Subsequent call to GetOrWarmHeroBackdrops serves cached slice with 0 extra TMDB calls.
	hitsBefore := tmdbHits.Load()
	cached := app.GetOrWarmHeroBackdrops()
	if len(cached) != 3 || tmdbHits.Load() != hitsBefore {
		t.Fatalf("expected cached hero backdrops without refetch, got len=%d hitsBefore=%d hitsAfter=%d", len(cached), hitsBefore, tmdbHits.Load())
	}

	// User explicitly liking Animation / Anime retains animation titles cleanly.
	app.mu.Lock()
	app.state.Stats.Summary.TopGenre.Name = "Animation"
	app.mu.Unlock()
	animBackdrops := app.refreshHeroBackdrops(context.Background())
	if len(animBackdrops) != 5 {
		t.Fatalf("expected 5 backdrops when TopGenre=Animation (including Toy Story & Attack on Titan), got %d: %+v", len(animBackdrops), animBackdrops)
	}

	// API-key switch via ApplyConfigEntries clears heroBackdrops & heroBackdropsAt.
	val, _ := structpb.NewStruct(map[string]any{"mdblist_api_key": "new-key"})
	app.ApplyConfigEntries([]*pluginv1.ConfigEntry{{Key: "settings", Value: val}})

	app.discoverMu.RLock()
	cleared := len(app.heroBackdrops) == 0 && app.heroBackdropsAt.IsZero()
	app.discoverMu.RUnlock()
	if !cleared {
		t.Fatal("expected heroBackdrops and heroBackdropsAt cleared on API key switch")
	}

	// Empty resolved backdrops (not rate-limited) stamp a 1-hour cooldown (23h ago under 24h TTL)
	// so GetOrWarmHeroBackdrops does not repeatedly re-warm on every /api/state poll.
	emptyHandlerApp := &App{
		mdblistBaseURL: "https://mock.mdblist.local",
		httpCli: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				tmdbHits.Add(1)
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", "application/json")
				_, _ = rec.Write([]byte(`{"movies":[],"shows":[]}`))
				return rec.Result(), nil
			}),
		},
		logger: hclog.NewNullLogger(),
		state:  PluginState{MDBListAPIKey: "empty-key", Rules: make(map[int]*ListSyncRule)},
	}
	emptyRes := emptyHandlerApp.refreshHeroBackdrops(context.Background())
	if len(emptyRes) != 0 {
		t.Fatalf("expected 0 backdrops for empty watched/lists, got %+v", emptyRes)
	}
	emptyHandlerApp.discoverMu.RLock()
	cooldownAt := emptyHandlerApp.heroBackdropsAt
	emptyHandlerApp.discoverMu.RUnlock()
	if cooldownAt.IsZero() || time.Since(cooldownAt) >= heroBackdropTTL {
		t.Fatalf("expected non-zero 1h cooldown heroBackdropsAt within 24h TTL, got %v", cooldownAt)
	}
	emptyHitsBefore := tmdbHits.Load()
	_ = emptyHandlerApp.GetOrWarmHeroBackdrops()
	time.Sleep(40 * time.Millisecond)
	if tmdbHits.Load() != emptyHitsBefore {
		t.Fatalf("expected GetOrWarmHeroBackdrops to skip background warm during 1h empty cooldown, got +%d calls", tmdbHits.Load()-emptyHitsBefore)
	}
}

func TestParseUserAchievementsNumericTierAndStatsNullSafety(t *testing.T) {
	// 1. Null stats payload must return nil (not zero-valued struct).
	nullStats, err := parseUserStats([]byte(`{"stats":null}`))
	if err != nil {
		t.Fatalf("parseUserStats(null) failed: %v", err)
	}
	if nullStats != nil {
		t.Fatalf("expected nil *MDBListStats when JSON stats is null, got %+v", nullStats)
	}

	// 2. Populated /user/stats payload decodes string years ("2026"/"2025"), pace, genres, and watch_activity cleanly.
	fullStatsRaw := []byte(`{
		"stats": {
			"current_year": "2026",
			"last_year": "2025",
			"summary": {"year_runtime_hours": 140, "year_movies": 42, "year_shows": 8, "year_episodes": 110, "top_genre": {"name": "Sci-Fi", "count": 64, "pct": 38.5}},
			"movies": {"year": 42, "last_year": 30, "all_time": 420, "runtime_hours": 840, "avg_rating": 8.2, "rated": 210, "pace": {"projection": 50, "direction": "up", "label": "+12% pace"}},
			"shows": {"year": 8, "last_year": 6, "all_time": 55, "watched": 55, "completed": 40, "in_progress": 15, "avg_rating": 8.6, "rated": 48},
			"episodes": {"year": 110, "last_year": 95, "all_time": 1820, "runtime_hours": 920},
			"runtime": {"year_hours": 140, "year_days": 5.8, "last_year_hours": 110, "all_time_hours": 1760, "all_time_days": 73.3, "movie_hours": 840, "episode_hours": 920},
			"genres": {"total": 12, "items": [{"name": "Sci-Fi", "count": 64, "pct": 38.5}, {"name": "Drama", "count": 40, "pct": 24.0}]},
			"watch_activity": {"summary": {"total": {"active_days": 95, "dark_days": 20, "avg_minutes": 48.2, "current_streak": 12, "longest_streak": 24}}}
		}
	}`)
	st, err := parseUserStats(fullStatsRaw)
	if err != nil || st == nil {
		t.Fatalf("parseUserStats(full) failed: err=%v st=%v", err, st)
	}
	if int(st.CurrentYear) != 2026 || int(st.LastYear) != 2025 || st.WatchActivity.Summary.Total.CurrentStreak != 12 || len(st.Genres.Items) != 2 || st.Movies.Pace == nil || st.Movies.Pace.Direction != "up" {
		t.Fatalf("unexpected decoded rich stats fields: %+v", st)
	}

	// 3. Achievements JSON with numeric tier (1..5), boolean earned_this_year, null starts_at/ends_at/unlocked_at, family deduplication & Up Next milestones.
	achRaw := []byte(`{
		"summary": {"unlocked": 3, "total": 135},
		"pinned": [
			{"code": "cinephile.silver", "family": "cinephile", "tier": 2, "tier_name": "silver", "title": "Cinephile", "description": "Watch 100 movies", "icon": "film", "threshold": 100, "rarity_pct": 7.26, "unlocked": true, "unlocked_at": "2026-01-10T00:00:00Z", "progress": 120, "times_earned": 1, "earned_this_year": true}
		],
		"achievements": [
			{"code": "cinephile.bronze", "family": "cinephile", "tier": 1, "tier_name": "bronze", "title": "Cinephile", "icon": "film", "threshold": 10, "rarity_pct": 18.43, "unlocked": true, "unlocked_at": "2025-11-01T00:00:00Z", "progress": 120, "times_earned": 1, "earned_this_year": false},
			{"code": "cinephile.silver", "family": "cinephile", "tier": 2, "tier_name": "silver", "title": "Cinephile", "icon": "film", "threshold": 100, "rarity_pct": 7.26, "unlocked": true, "unlocked_at": "2026-01-10T00:00:00Z", "progress": 120, "times_earned": 1, "earned_this_year": true},
			{"code": "cinephile.gold", "family": "cinephile", "tier": 3, "tier_name": "gold", "title": "Cinephile", "description": "Watch 500 movies", "icon": "film", "threshold": 500, "rarity_pct": 2.54, "unlocked": false, "unlocked_at": null, "progress": 250, "times_earned": 0, "earned_this_year": false},
			{"code": "binge.gold", "family": "binge", "tier": 3, "tier_name": "gold", "title": "Binge Master", "description": "Watch 1000 episodes", "icon": "tv", "threshold": 1000, "rarity_pct": 3.1, "unlocked": true, "unlocked_at": "2026-03-01T00:00:00Z", "progress": 1100, "times_earned": 1, "earned_this_year": true},
			{"code": "explorer.bronze", "family": "explorer", "tier": 1, "tier_name": "bronze", "title": "Globe Trotter", "description": "Watch 10 countries", "icon": "globe", "threshold": 10, "rarity_pct": 12.0, "unlocked": false, "unlocked_at": null, "progress": 9, "times_earned": 0, "earned_this_year": false},
			{"code": "explorer.silver", "family": "explorer", "tier": 2, "tier_name": "silver", "title": "Globe Trotter", "description": "Watch 25 countries", "icon": "globe", "threshold": 25, "rarity_pct": 4.0, "unlocked": false, "unlocked_at": null, "progress": 9, "times_earned": 0, "earned_this_year": false}
		]
	}`)
	ach, err := parseUserAchievements(achRaw)
	if err != nil {
		t.Fatalf("parseUserAchievements failed with numeric tier: %v", err)
	}
	if ach.Unlocked != 3 || ach.Total != 135 {
		t.Fatalf("unexpected achievement summary: %+v", ach)
	}
	// Deduplicated by family: 2 earned families (cinephile pinned silver first, binge gold second).
	if len(ach.Badges) != 2 || ach.Badges[0].Code != "cinephile.silver" || ach.Badges[1].Code != "binge.gold" {
		t.Fatalf("unexpected deduplicated Badges slice: %+v", ach.Badges)
	}
	// Up Next picks closest family percentage first (explorer.bronze at 9/10 = 90%, avoiding explorer.silver, then cinephile.gold at 250/500 = 50%).
	if len(ach.UpNext) != 2 || ach.UpNext[0].Code != "explorer.bronze" || ach.UpNext[1].Code != "cinephile.gold" {
		t.Fatalf("unexpected UpNext milestones slice: %+v", ach.UpNext)
	}
}

func TestRefreshUserAndListsPopulatesStatsAndAchievements(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/user":
			_, _ = w.Write([]byte(`{"user_id":42,"username":"supporter","name":"Supporter User","is_supporter":true,"patron_status":"active_patron","plan":"Standard","rate_limit":25000,"rate_limit_remaining":24900,"limits":{"lists":30,"external_lists":10,"ai_lists":5}}`))
		case "/lists/user/":
			_, _ = w.Write([]byte(`[{"id":201,"name":"Favorites","items":12,"type":"static"}]`))
		case "/lists/liked", "/external/lists/user":
			_, _ = w.Write([]byte(`[]`))
		case "/watchlist/items":
			_, _ = w.Write([]byte(`{"movies":[],"shows":[],"pagination":{"total":0,"has_more":false}}`))
		case "/user/stats":
			_, _ = w.Write([]byte(`{"stats":{"current_year":"2026","last_year":"2025","summary":{"year_runtime_hours":180,"year_movies":40,"year_shows":12,"year_episodes":220,"top_genre":{"name":"Crime","count":90,"pct":24.5}},"movies":{"year":40,"last_year":30,"all_time":400,"runtime_hours":780,"avg_rating":8.5},"shows":{"year":12,"last_year":10,"all_time":120,"completed":80,"in_progress":40,"avg_rating":8.9},"episodes":{"all_time":1500,"runtime_hours":1100},"runtime":{"year_hours":180,"year_days":7.5,"last_year_hours":150,"all_time_hours":1880,"all_time_days":78.3,"movie_hours":780,"episode_hours":1100},"genres":{"total":360,"items":[{"name":"Crime","count":90,"pct":24.5}]},"watch_activity":{"summary":{"total":{"active_days":65,"current_streak":6,"longest_streak":12}}}}}`))
		case "/user/achievements":
			_, _ = w.Write([]byte(`{"summary":{"unlocked":2,"total":135},"pinned":[],"achievements":[{"code":"cinephile.silver","family":"cinephile","tier":2,"tier_name":"silver","title":"Cinephile","description":"Watch 100 movies","icon":"film","threshold":100,"rarity_pct":7.26,"unlocked":true,"unlocked_at":"2026-01-10T00:00:00Z","pinned_order":null,"progress":100,"times_earned":1,"earned_this_year":false},{"code":"binge.bronze","family":"binge","tier":1,"tier_name":"bronze","title":"Binge Watcher","description":"Watch 100 episodes","icon":"tv","threshold":100,"rarity_pct":12.0,"unlocked":false,"unlocked_at":null,"pinned_order":null,"progress":80,"times_earned":0,"earned_this_year":true}]}`))
		default:
			_, _ = w.Write([]byte(`[]`))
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
		statePath:             filepath.Join(tmpDir, "state.json"),
		logPath:               filepath.Join(tmpDir, "sync.log"),
		mdblistBaseURL:        "https://mock.mdblist.local",
		httpCli:               cli,
		siloCli:               cli,
		logger:                hclog.NewNullLogger(),
		seenEvents:            make(map[string]time.Time),
		jobQueue:              make(chan JobRequest, 4),
		discoverPosterCache:   make(map[int][]string),
		discoverPosterEmptyAt: make(map[int]time.Time),
		probedEmptyCount:      make(map[string]int),
		state: PluginState{
			MDBListAPIKey: "sup-key",
			Rules:         make(map[int]*ListSyncRule),
		},
	}

	if err := app.RefreshUserAndLists(context.Background()); err != nil {
		t.Fatalf("RefreshUserAndLists failed: %v", err)
	}
	// Drain async poster backfill so TempDir cleanup succeeds cleanly.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && app.isPosterBackfillRunning() {
		time.Sleep(10 * time.Millisecond)
	}

	app.mu.RLock()
	prof := app.state.Profile
	st := app.state.Stats
	ach := app.state.Achievements
	listCount := len(app.state.CachedLists)
	app.mu.RUnlock()

	if prof == nil || !prof.IsSupporter || listCount != 2 {
		t.Fatalf("expected Supporter profile & 2 lists (Watchlist + own), got prof=%+v lists=%d", prof, listCount)
	}
	if st == nil || int(st.CurrentYear) != 2026 || int(st.LastYear) != 2025 || st.Runtime.AllTimeHours <= 0 || st.Summary.TopGenre.Name != "Crime" || st.Shows.Completed != 80 {
		t.Fatalf("expected populated Stats from string current_year/last_year payload, got %+v", st)
	}
	if ach == nil || ach.Unlocked != 2 || len(ach.Badges) != 1 || !bool(ach.UpNext[0].EarnedThisYear) {
		t.Fatalf("expected populated Achievements from boolean earned_this_year payload, got %+v", ach)
	}
}

func TestTopAndCuratedExpandTo300WithPreSliceMediaFilter(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/lists/top":
			entries := make([]map[string]any, 0, 50)
			for i := 1; i <= 50; i++ {
				mt := "movie"
				if i%2 == 0 {
					mt = "show"
				}
				entries = append(entries, map[string]any{
					"id":        10000 + i,
					"name":      fmt.Sprintf("Official Top %d", i),
					"user_name": fmt.Sprintf("topuser%d", i),
					"mediatype": mt,
					"likes":     10000 - i,
					"items":     40,
				})
			}
			_ = json.NewEncoder(w).Encode(entries)
		case "/lists/curated":
			entries := make([]map[string]any, 0, 50)
			for i := 1; i <= 50; i++ {
				mt := "movie"
				if i%2 == 0 {
					mt = "show"
				}
				entries = append(entries, map[string]any{
					"id":          20000 + i,
					"name":        fmt.Sprintf("Official Curated %d", i),
					"user_name":   fmt.Sprintf("curuser%d", i),
					"description": "Staff selection",
					"mediatype":   mt,
					"likes":       9000 - i,
					"items":       35,
				})
			}
			_ = json.NewEncoder(w).Encode(entries)
		case "/lists/official":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 1, "slug": "latest-movies", "name": "Latest Movies", "user_name": "official", "category": "official", "type": "official", "description": "Latest releases", "mediatype": "mixed", "items": 100, "movies": 60, "shows": 40},
				{"id": 2, "slug": "trending-shows", "name": "Trending TV", "user_name": "official", "category": "official", "type": "official", "description": "Trending TV", "mediatype": "mixed", "items": 80, "movies": 40, "shows": 40},
			})
		case "/lists/search":
			q := r.URL.Query().Get("query")
			entries := make([]map[string]any, 0, 50)
			// Return deterministic pools across seed queries with intentional ID overlap to test strict deduplication.
			base := 30000
			switch q {
			case "movies":
				base = 30000
			case "tv shows":
				base = 30040 // overlaps 30041..30050 intentionally
			case "series":
				base = 30100
			case "anime":
				base = 30200
			case "franchise":
				base = 30300
			case "saga":
				base = 30400
			case "universe":
				base = 30500
			case "trilogy":
				base = 30600
			default:
				_ = json.NewEncoder(w).Encode([]any{})
				return
			}
			for i := 1; i <= 50; i++ {
				id := base + i
				mt := "movie"
				if id%2 == 0 {
					mt = "show"
				}
				entry := map[string]any{
					"id":        id,
					"name":      fmt.Sprintf("Pool List %d", id),
					"user_name": fmt.Sprintf("pooluser%d", id%40),
					"mediatype": mt,
					"likes":     1000 + (id % 500),
					"items":     25,
				}
				// Mark a subset of high-signal lists with rich descriptions for Curated ranking checks.
				if i <= 10 {
					entry["description"] = fmt.Sprintf("Editor pick notes for %d", id)
				}
				entries = append(entries, entry)
			}
			_ = json.NewEncoder(w).Encode(entries)
		default:
			_, _ = w.Write([]byte(`{"movies":[{"id":1,"rank":1,"poster":"/p.jpg"}],"shows":[],"pagination":{"total":1,"has_more":false}}`))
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
		statePath:             filepath.Join(tmpDir, "state.json"),
		logPath:               filepath.Join(tmpDir, "sync.log"),
		mdblistBaseURL:        "https://mock.mdblist.local",
		httpCli:               cli,
		siloCli:               cli,
		logger:                hclog.NewNullLogger(),
		seenEvents:            make(map[string]time.Time),
		jobQueue:              make(chan JobRequest, 4),
		discoverPosterCache:   make(map[int][]string),
		discoverPosterEmptyAt: make(map[int]time.Time),
		state: PluginState{
			MDBListAPIKey: "sup-key",
			Rules:         make(map[int]*ListSyncRule),
		},
	}

	// Zero-query Top Lists & Curated (All) both expand to 300 deduplicated results with primary 50 in front.
	for _, mode := range []string{"top", "curated"} {
		resAll, err := app.DiscoverMDBListWithMedia(context.Background(), mode, "", "all")
		if err != nil {
			t.Fatalf("%s(all) failed: %v", mode, err)
		}
		if len(resAll) != 300 {
			t.Fatalf("expected 300 deduplicated items for %s(all), got %d", mode, len(resAll))
		}
		seenIDs := make(map[string]bool, len(resAll))
		for _, item := range resAll {
			key := fmt.Sprintf("id:%d", item.ID)
			if isOfficialMeta(item.MDBListMeta) {
				key = "official:" + strings.ToLower(item.Slug)
			}
			if seenIDs[key] {
				t.Fatalf("duplicate entry %s in %s(all)", key, mode)
			}
			seenIDs[key] = true
		}

		wantPrefix := 10000
		if mode == "curated" {
			wantPrefix = 20000
		}
		for i := 0; i < 50; i++ {
			if resAll[i].ID != wantPrefix+i+1 {
				t.Fatalf("%s[%d] expected upstream order ID %d, got %d", mode, i, wantPrefix+i+1, resAll[i].ID)
			}
		}

		// Top Lists supplements sort by Likes desc; Curated supplements rank description-bearing lists ahead of blank ones.
		if mode == "top" {
			for i := 51; i < len(resAll); i++ {
				if resAll[i].Likes > resAll[i-1].Likes {
					t.Fatalf("expected top supplements sorted by Likes desc at [%d]=%d > [%d]=%d", i, resAll[i].Likes, i-1, resAll[i-1].Likes)
				}
			}
		} else {
			seenBlankDesc := false
			for i := 50; i < len(resAll); i++ {
				hasDesc := resAll[i].Description != nil && strings.TrimSpace(*resAll[i].Description) != ""
				if !hasDesc {
					seenBlankDesc = true
				} else if seenBlankDesc {
					t.Fatalf("expected curated high-signal (description) supplements grouped before blank-description entries at index %d", i)
				}
			}
		}

		// Movies and TV Shows pre-filter before slicing and each return 150 matching results.
		for _, scope := range []string{"movie", "show"} {
			scoped, err := app.DiscoverMDBListWithMedia(context.Background(), mode, "", scope)
			if err != nil {
				t.Fatalf("%s(%s) failed: %v", mode, scope, err)
			}
			if len(scoped) != 150 {
				t.Fatalf("expected 150 pre-filtered items for %s(%s), got %d", mode, scope, len(scoped))
			}
			for _, item := range scoped {
				if !matchesMediaScope(item.MDBListMeta, scope) {
					t.Fatalf("non-%s item leaked into %s(%s): %+v", scope, mode, scope, item.MDBListMeta)
				}
			}
		}
	}
}

func TestTwoWayCollectionDescriptionSyncAndBoilerplateCleanup(t *testing.T) {
	upstreamDesc := "Curated Neo-Noir picks"
	legacyBoilerplate := "Default description" + " from Nexus — feel free to edit or clear this text."

	var siloDesc = legacyBoilerplate
	var patchedDescs []string

	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/admin/collections":
			resp, _ := json.Marshal(map[string]any{
				"items": []map[string]any{
					{
						"id":             "col-1",
						"title":          "Neo-Noir",
						"description":    siloDesc,
						"management_key": "mdblist:101",
						"library_ids":    []string{"lib-1"},
					},
				},
			})
			_, _ = w.Write(resp)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/admin/catalog/items":
			_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/admin/collections/col-1/items":
			_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v2/admin/collections/col-1":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if d, ok := body["description"].(string); ok {
				siloDesc = d
				patchedDescs = append(patchedDescs, d)
			}
			_, _ = w.Write([]byte(`{"id":"col-1"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	mdbHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"movies":[],"shows":[],"pagination":{"total":0,"has_more":false}}`))
	})

	tmpDir := t.TempDir()
	app := &App{
		statePath:      filepath.Join(tmpDir, "state.json"),
		logPath:        filepath.Join(tmpDir, "sync.log"),
		mdblistBaseURL: "https://mock.mdblist.local",
		httpCli: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			mdbHandler.ServeHTTP(rec, r)
			return rec.Result(), nil
		})},
		siloCli: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			siloHandler.ServeHTTP(rec, r)
			return rec.Result(), nil
		})},
		logger:              hclog.NewNullLogger(),
		seenEvents:          make(map[string]time.Time),
		jobQueue:            make(chan JobRequest, 4),
		discoverPosterCache: make(map[int][]string),
		state: PluginState{
			MDBListAPIKey: "mdb-key",
			SiloAPIKey:    "silo-key",
			SiloBaseURL:   "https://mock.silo.local",
			CachedLists: []MDBListMeta{
				{ID: 101, Name: "Neo-Noir", Category: "own", Type: "static", Description: &upstreamDesc},
			},
			Rules: map[int]*ListSyncRule{
				101: {
					ListID:           101,
					Enabled:          true,
					Description:      legacyBoilerplate,
					LibraryIDs:       []string{"lib-1"},
					SiloCollectionID: "col-1",
				},
			},
		},
	}

	// 1. Legacy boilerplate in both rule and Silo is cleared and replaced with upstream list.Description.
	if err := app.SyncAllEnabled(context.Background(), 101, "manual"); err != nil {
		t.Fatalf("SyncAllEnabled failed: %v", err)
	}
	if app.state.Rules[101].Description != "" {
		t.Fatalf("expected legacy boilerplate to clear rule.Description, got %q", app.state.Rules[101].Description)
	}
	if siloDesc != upstreamDesc {
		t.Fatalf("expected Silo description %q, got %q", upstreamDesc, siloDesc)
	}

	// 2. Editing description in Silo adopts into rule.Description and persists across sync.
	siloDesc = "Edited inside Silo"
	app.ReconcileSiloCollections(context.Background())
	if app.state.Rules[101].Description != "Edited inside Silo" {
		t.Fatalf("expected Silo edit adopted into rule.Description, got %q", app.state.Rules[101].Description)
	}
	if err := app.SyncAllEnabled(context.Background(), 101, "manual"); err != nil {
		t.Fatalf("SyncAllEnabled after Silo edit failed: %v", err)
	}
	if siloDesc != "Edited inside Silo" {
		t.Fatalf("expected custom description preserved in Silo, got %q", siloDesc)
	}

	// 3. Clearing via PUT /api/rules sets PendingDescriptionPush and restores upstream description on sync.
	mux := app.buildHTTPMux()
	req := httptest.NewRequest(http.MethodPut, "/api/rules", strings.NewReader(`{"list_id":101,"enabled":true,"custom_title":"","description":"","library_ids":["lib-1"],"sort_order":"mdblist_default"}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("PUT /api/rules returned %d", rec.Code)
	}
	if !app.state.Rules[101].PendingDescriptionPush {
		t.Fatal("expected PendingDescriptionPush=true after clearing description via PUT /api/rules")
	}
	// Reconcile before sync must not overwrite the pending clear with Silo's old value.
	app.ReconcileSiloCollections(context.Background())
	if app.state.Rules[101].Description != "" {
		t.Fatalf("expected rule.Description to stay empty while PendingDescriptionPush=true, got %q", app.state.Rules[101].Description)
	}
	if err := app.SyncAllEnabled(context.Background(), 101, "manual"); err != nil {
		t.Fatalf("SyncAllEnabled after clear failed: %v", err)
	}
	if siloDesc != upstreamDesc {
		t.Fatalf("expected upstream description %q restored after clear, got %q", upstreamDesc, siloDesc)
	}

	// 4. Editing Silo back to upstream description keeps rule.Description == "" so upstream updates flow.
	siloDesc = "Another Silo edit"
	app.ReconcileSiloCollections(context.Background())
	if app.state.Rules[101].Description != "Another Silo edit" {
		t.Fatalf("expected adopted edit, got %q", app.state.Rules[101].Description)
	}
	siloDesc = upstreamDesc
	app.ReconcileSiloCollections(context.Background())
	if app.state.Rules[101].Description != "" {
		t.Fatalf("expected rule.Description cleared when Silo matches upstream description, got %q", app.state.Rules[101].Description)
	}
	newUpstream := "Updated upstream MDBList description"
	app.state.CachedLists[0].Description = &newUpstream
	if err := app.SyncAllEnabled(context.Background(), 101, "manual"); err != nil {
		t.Fatalf("SyncAllEnabled with updated upstream failed: %v", err)
	}
	if siloDesc != newUpstream {
		t.Fatalf("expected updated upstream %q synced to Silo, got %q (patches=%v)", newUpstream, siloDesc, patchedDescs)
	}
}

func TestPosterEngineFontsRenderAndHash(t *testing.T) {
	fonts, err := loadParsedFonts()
	if err != nil {
		t.Fatalf("loadParsedFonts failed: %v", err)
	}
	catalog := GetPosterFontCatalog()
	if len(catalog) < 25 || len(catalog) > 30 {
		t.Fatalf("expected 25-30 bundled fonts, got %d", len(catalog))
	}
	for _, info := range catalog {
		if fonts[info.ID] == nil {
			t.Fatalf("missing parsed font for catalog ID %q", info.ID)
		}
	}

	builtins := BuiltinPosterTemplates()
	if len(builtins) == 0 || builtins[0].ID != "nexus-standard" || builtins[0].Config.FontFamily != "bebas" || builtins[0].Config.BackgroundType != "artwork" {
		t.Fatalf("expected first built-in template to be Nexus Standard (bebas + blurred artwork), got %+v", builtins)
	}

	// Verify word-boundary dynamic per-line scaling: never splits words across lines.
	cfgStd := defaultPosterConfig()
	lines := layoutPosterLines(fonts["bebas"], "New International Films", cfgStd, 864.0, 1080.0)
	if len(lines) < 2 {
		closeRenderedLines(lines)
		t.Fatalf("expected multi-line dynamic fit for 'New International Films', got %d lines", len(lines))
	}
	joinedWords := make([]string, 0, len(lines))
	for _, ln := range lines {
		if strings.Contains(ln.Text, "-") {
			closeRenderedLines(lines)
			t.Fatalf("unexpected word hyphenation/splitting in %q", ln.Text)
		}
		if ln.Width > 865.0 {
			closeRenderedLines(lines)
			t.Fatalf("line %q exceeded maxWidth 864: %.1f", ln.Text, ln.Width)
		}
		joinedWords = append(joinedWords, strings.Fields(ln.Text)...)
	}
	closeRenderedLines(lines)
	if strings.Join(joinedWords, " ") != "NEW INTERNATIONAL FILMS" {
		t.Fatalf("expected unbroken words 'NEW INTERNATIONAL FILMS', got %q", strings.Join(joinedWords, " "))
	}

	// Render multiple built-in templates (including synthetic blurred artwork bytes) and check 1000x1500 JPEG.
	synArt := image.NewRGBA(image.Rect(0, 0, 120, 180))
	for y := 0; y < 180; y++ {
		for x := 0; x < 120; x++ {
			synArt.SetRGBA(x, y, color.RGBA{R: uint8((x * 2) % 255), G: uint8((y * 2) % 255), B: 140, A: 255})
		}
	}
	var artBuf bytes.Buffer
	if err := jpeg.Encode(&artBuf, synArt, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode synthetic art: %v", err)
	}

	for _, tpl := range builtins {
		spec := CollectionPosterSpec{
			Text:            "Best 4K Sci-Fi & Cyberpunk Cinema Picks",
			Config:          tpl.Config,
			SyncEnabled:     true,
			AutoSyncLibrary: true,
			BackgroundBytes: artBuf.Bytes(),
		}
		jpgBytes, err := RenderPosterJPEG(spec)
		if err != nil {
			t.Fatalf("RenderPosterJPEG(%s) failed: %v", tpl.ID, err)
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(jpgBytes))
		if err != nil {
			t.Fatalf("jpeg.DecodeConfig(%s) failed: %v", tpl.ID, err)
		}
		if cfg.Width != posterWidth || cfg.Height != posterHeight {
			t.Fatalf("expected %dx%d JPEG, got %dx%d", posterWidth, posterHeight, cfg.Width, cfg.Height)
		}
	}

	// Verify status indicator colors & hash determinism across state variants.
	base := CollectionPosterSpec{
		Text:            "Top Thrillers",
		Config:          defaultPosterConfig(),
		SyncEnabled:     true,
		AutoSyncLibrary: true,
	}
	h1 := ComputePosterSpecHash(base)
	h1Again := ComputePosterSpecHash(base)
	if h1 != h1Again || len(h1) != 64 {
		t.Fatalf("expected deterministic 64-char sha256 hash, got %q vs %q", h1, h1Again)
	}

	manual := base
	manual.AutoSyncLibrary = false
	paused := base
	paused.SyncEnabled = false
	autoHook := base
	autoHook.AutomateState = "queue_active"
	if ComputePosterSpecHash(manual) == h1 || ComputePosterSpecHash(paused) == h1 || ComputePosterSpecHash(autoHook) == h1 {
		t.Fatal("expected ComputePosterSpecHash to differentiate SyncEnabled, AutoSyncLibrary, and AutomateState")
	}

	if got := resolveStatusDotColor(base); got != (color.NRGBA{R: 34, G: 197, B: 94, A: 191}) {
		t.Fatalf("unexpected green dot color: %+v", got)
	}
	if got := resolveStatusDotColor(manual); got != (color.NRGBA{R: 59, G: 130, B: 246, A: 191}) {
		t.Fatalf("unexpected blue dot color: %+v", got)
	}
	if got := resolveStatusDotColor(paused); got != (color.NRGBA{R: 156, G: 163, B: 175, A: 191}) {
		t.Fatalf("unexpected grey dot color: %+v", got)
	}
}

func TestMaxUserTemplatesAndNexusStandardDefaults(t *testing.T) {
	// Untouched v1.3.0-beta.2 settings migrate cleanly to Nexus Standard.
	legacy := PosterMasterSettings{DefaultTemplateID: "midnight-cinema"}
	migrated := normalizePosterMasterSettings(legacy)
	if migrated.DefaultTemplateID != "nexus-standard" || migrated.DefaultConfig.FontFamily != "bebas" || migrated.SchemaVersion != posterMasterSchemaVersion {
		t.Fatalf("expected legacy default migration to nexus-standard, got %+v", migrated)
	}

	tmpDir := t.TempDir()
	app := &App{
		statePath:       filepath.Join(tmpDir, "state.json"),
		logPath:         filepath.Join(tmpDir, "sync.log"),
		logger:          hclog.NewNullLogger(),
		seenEvents:      make(map[string]time.Time),
		jobQueue:        make(chan JobRequest, 4),
		artworkImgCache: make(map[string][]byte),
		state: PluginState{
			PosterSettings: migrated,
			Rules:          make(map[int]*ListSyncRule),
		},
	}
	mux := app.buildHTTPMux()

	var eleven []PosterTemplate
	for i := 1; i <= 11; i++ {
		eleven = append(eleven, PosterTemplate{
			ID:     fmt.Sprintf("u-%d", i),
			Name:   fmt.Sprintf("User %d", i),
			Config: defaultPosterConfig(),
		})
	}
	payloadBytes, _ := json.Marshal(PosterMasterSettings{
		DefaultTemplateID: "nexus-standard",
		DefaultConfig:     defaultPosterConfig(),
		Templates:         eleven,
	})
	req := httptest.NewRequest(http.MethodPut, "/api/poster/settings", bytes.NewReader(payloadBytes))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 when exceeding 10 user templates, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestSyncAllEnabledUploadsPosterWhenItemsUnchanged(t *testing.T) {
	var posterPutCalls atomic.Int32
	var colPosterIsCollage atomic.Bool
	colPosterIsCollage.Store(true)
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch {
			case r.URL.Host == "mock.mdblist.local" && r.URL.Path == "/lists/77/items/":
				rec.Header().Set("Content-Type", "application/json")
				_, _ = rec.WriteString(`{"movies":[{"id":1,"title":"Heat","imdb_id":"tt0113277","tmdb_id":949,"rank":1}],"shows":[],"pagination":{"total":1,"has_more":false}}`)
			case r.URL.Path == "/api/v2/admin/libraries":
				rec.Header().Set("Content-Type", "application/json")
				_, _ = rec.WriteString(`{"items":[{"id":"lib-1","name":"Movies","type":"movies","enabled":true}]}`)
			case r.URL.Path == "/api/v2/admin/catalog/items":
				rec.Header().Set("Content-Type", "application/json")
				if r.URL.Query().Get("type") == "movie" {
					_, _ = rec.WriteString(`{"items":[{"content_id":"m-949","type":"movie","tmdb_id":"949","imdb_id":"tt0113277","library_ids":["lib-1"]}],"page":{"has_more":false}}`)
				} else {
					_, _ = rec.WriteString(`{"items":[],"page":{"has_more":false}}`)
				}
			case r.URL.Path == "/api/v2/admin/collections":
				rec.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(rec, `{"items":[{"id":"col-77","title":"Noir","management_key":"mdblist:77","library_ids":["lib-1"],"poster_is_collage":%v}]}`, colPosterIsCollage.Load())
			case r.URL.Path == "/api/v2/admin/collections/col-77" && r.Method == http.MethodPatch:
				rec.WriteHeader(http.StatusOK)
			case r.URL.Path == "/api/v2/admin/collections/col-77/items":
				rec.Header().Set("Content-Type", "application/json")
				_, _ = rec.WriteString(`{"items":[{"media_item_id":"m-949"}],"page":{"has_more":false}}`)
			case r.URL.Path == "/api/v2/admin/collections/col-77/poster" && r.Method == http.MethodPut:
				posterPutCalls.Add(1)
				colPosterIsCollage.Store(false)
				rec.Header().Set("Content-Type", "application/json")
				_, _ = rec.WriteString(`{"poster_is_collage":false,"poster_url":"/api/v2/collections/col-77/poster"}`)
			default:
				rec.WriteHeader(http.StatusNotFound)
			}
			return rec.Result(), nil
		}),
	}

	tmpDir := t.TempDir()
	gradCfg := defaultPosterConfig()
	gradCfg.BackgroundType = "gradient"
	app := &App{
		statePath:             filepath.Join(tmpDir, "state.json"),
		logPath:               filepath.Join(tmpDir, "sync.log"),
		mdblistBaseURL:        "https://mock.mdblist.local",
		httpCli:               cli,
		siloCli:               cli,
		logger:                hclog.NewNullLogger(),
		seenEvents:            make(map[string]time.Time),
		jobQueue:              make(chan JobRequest, 4),
		discoverPosterCache:   make(map[int][]string),
		discoverPosterEmptyAt: make(map[int]time.Time),
		artworkImgCache:       make(map[string][]byte),
		state: PluginState{
			MDBListAPIKey: "sup-key",
			SiloBaseURL:   "https://mock.silo.local",
			SiloAPIKey:    "silo-secret",
			PosterSettings: normalizePosterMasterSettings(PosterMasterSettings{
				DefaultTemplateID: "midnight-cinema",
				DefaultConfig:     gradCfg,
			}),
			CachedLists: []MDBListMeta{{ID: 77, Name: "Noir", Category: "user", Items: 1}},
			Rules: map[int]*ListSyncRule{
				77: {
					ListID:           77,
					Enabled:          true,
					LibraryIDs:       []string{"lib-1"},
					SiloCollectionID: "col-77",
				},
			},
		},
	}

	// Items already match 100% (+0, -0), yet poster MUST still upload because SiloPosterIsCollage=true / hash unset.
	if err := app.SyncAllEnabled(context.Background(), 77, "manual"); err != nil {
		t.Fatalf("SyncAllEnabled failed: %v", err)
	}
	if posterPutCalls.Load() != 1 {
		t.Fatalf("expected 1 poster upload even when +0,-0 items changed, got %d", posterPutCalls.Load())
	}

	// Second sync with matching hash skips redundant upload.
	if err := app.SyncAllEnabled(context.Background(), 77, "manual"); err != nil {
		t.Fatalf("second SyncAllEnabled failed: %v", err)
	}
	if posterPutCalls.Load() != 1 {
		t.Fatalf("expected deduplicated poster skip on second sync, got %d", posterPutCalls.Load())
	}

	// When PosterEnabled is unchecked (Use Nexus Poster = false), Nexus must NOT overwrite Silo.
	app.state.Rules[77].PosterEnabled = boolPtr(false)
	app.state.Rules[77].LastPosterHash = ""
	if err := app.SyncAllEnabled(context.Background(), 77, "manual"); err != nil {
		t.Fatalf("third SyncAllEnabled failed: %v", err)
	}
	if posterPutCalls.Load() != 1 {
		t.Fatalf("expected zero uploads when PosterEnabled=false, got %d", posterPutCalls.Load())
	}
}

func TestPosterPaletteExtraction(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 80, 120))
	for y := 0; y < 120; y++ {
		for x := 0; x < 80; x++ {
			if y < 60 {
				img.SetRGBA(x, y, color.RGBA{R: 180, G: 32, B: 64, A: 255})
			} else {
				img.SetRGBA(x, y, color.RGBA{R: 28, G: 76, B: 165, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode synthetic jpeg: %v", err)
	}
	pri, sec, err := extractPaletteFromImageBytes(buf.Bytes())
	if err != nil {
		t.Fatalf("extractPaletteFromImageBytes failed: %v", err)
	}
	if !strings.HasPrefix(pri, "#") || len(pri) != 7 || !strings.HasPrefix(sec, "#") || len(sec) != 7 {
		t.Fatalf("expected #RRGGBB colors, got primary=%q secondary=%q", pri, sec)
	}
}

func TestSiloPosterUploadDeleteAndHTTPRoutes(t *testing.T) {
	var uploadedMethod, uploadedPath, uploadedField, uploadedPartType string
	var uploadedBytes []byte
	var deletedMethod, deletedPath, deletedQuery string

	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/api/v2/admin/collections/col-42/poster" {
				uploadedMethod = r.Method
				uploadedPath = r.URL.Path
				_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if err != nil {
					t.Fatalf("parse multipart content-type: %v", err)
				}
				mr := multipart.NewReader(r.Body, params["boundary"])
				part, err := mr.NextPart()
				if err != nil {
					t.Fatalf("read multipart part: %v", err)
				}
				uploadedField = part.FormName()
				uploadedPartType = part.Header.Get("Content-Type")
				uploadedBytes, _ = io.ReadAll(part)
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", "application/json")
				_, _ = rec.WriteString(`{"poster_is_collage":false,"poster_url":"/api/v2/collections/col-42/poster"}`)
				return rec.Result(), nil
			}
			if r.URL.Path == "/api/v2/admin/collections/col-42/image" {
				deletedMethod = r.Method
				deletedPath = r.URL.Path
				deletedQuery = r.URL.RawQuery
				rec := httptest.NewRecorder()
				rec.WriteHeader(http.StatusNoContent)
				return rec.Result(), nil
			}
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusNotFound)
			return rec.Result(), nil
		}),
	}

	tmpDir := t.TempDir()
	app := &App{
		statePath:      filepath.Join(tmpDir, "state.json"),
		logPath:        filepath.Join(tmpDir, "sync.log"),
		siloCli:        cli,
		httpCli:        cli,
		logger:         hclog.NewNullLogger(),
		seenEvents:     make(map[string]time.Time),
		jobQueue:       make(chan JobRequest, 4),
		state: PluginState{
			SiloBaseURL: "https://mock.silo.local",
			SiloAPIKey:  "silo-secret",
			Rules:       make(map[int]*ListSyncRule),
		},
	}

	sampleJPG, err := RenderPosterJPEG(CollectionPosterSpec{
		Text:            "Criterion Favorites",
		Config:          defaultPosterConfig(),
		SyncEnabled:     true,
		AutoSyncLibrary: true,
	})
	if err != nil {
		t.Fatalf("RenderPosterJPEG failed: %v", err)
	}

	isCollage, posterURL, err := app.UploadCollectionPoster(context.Background(), "col-42", sampleJPG)
	if err != nil {
		t.Fatalf("UploadCollectionPoster failed: %v", err)
	}
	if uploadedMethod != http.MethodPut || uploadedPath != "/api/v2/admin/collections/col-42/poster" {
		t.Fatalf("unexpected upload target: %s %s", uploadedMethod, uploadedPath)
	}
	if uploadedField != "image" || uploadedPartType != "image/jpeg" || !bytes.Equal(uploadedBytes, sampleJPG) {
		t.Fatalf("unexpected multipart payload: field=%q type=%q bytes=%d", uploadedField, uploadedPartType, len(uploadedBytes))
	}
	if isCollage || posterURL == "" {
		t.Fatalf("expected custom poster metadata returned, got isCollage=%v url=%q", isCollage, posterURL)
	}

	if err := app.DeleteCollectionPoster(context.Background(), "col-42"); err != nil {
		t.Fatalf("DeleteCollectionPoster failed: %v", err)
	}
	if deletedMethod != http.MethodDelete || deletedPath != "/api/v2/admin/collections/col-42/image" || deletedQuery != "type=poster" {
		t.Fatalf("unexpected delete call: %s %s?%s", deletedMethod, deletedPath, deletedQuery)
	}

	// Verify POST /api/poster/preview and PUT /api/poster/settings HTTP handlers.
	mux := app.buildHTTPMux()
	prevReq := httptest.NewRequest(http.MethodPost, "/api/poster/preview", strings.NewReader(`{"text":"4K Sci-Fi Classics","sync_enabled":true,"auto_sync_library":true,"config":{"font_family":"oswald","align":"left"}}`))
	prevRec := httptest.NewRecorder()
	mux.ServeHTTP(prevRec, prevReq)
	if prevRec.Code != http.StatusOK || prevRec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("POST /api/poster/preview failed: status=%d type=%q", prevRec.Code, prevRec.Header().Get("Content-Type"))
	}
	cfg, err := jpeg.DecodeConfig(prevRec.Body)
	if err != nil || cfg.Width != posterWidth || cfg.Height != posterHeight {
		t.Fatalf("POST /api/poster/preview did not return %dx%d JPEG: %v (%+v)", posterWidth, posterHeight, err, cfg)
	}

	setReq := httptest.NewRequest(http.MethodPut, "/api/poster/settings", strings.NewReader(`{"enabled_by_default":false,"default_template_id":"crimson-noir","default_config":{"font_family":"bebas","primary_color":"#111111","secondary_color":"#661122","text_color":"#ffffff"}}`))
	setRec := httptest.NewRecorder()
	mux.ServeHTTP(setRec, setReq)
	if setRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/poster/settings failed: status=%d body=%s", setRec.Code, setRec.Body.String())
	}
	if app.state.PosterSettings.DefaultTemplateID != "crimson-noir" || app.state.PosterSettings.EnabledByDefault == nil || *app.state.PosterSettings.EnabledByDefault {
		t.Fatalf("expected updated Master Settings persisted, got %+v", app.state.PosterSettings)
	}
}

func TestPosterBlurAndEmblemOpacityBounds(t *testing.T) {
	cZero := normalizePosterConfig(PosterConfig{
		FontFamily: "bebas",
		BlurAmount: 0,
	})
	if cZero.BlurAmount != 0 {
		t.Fatalf("expected blur_amount=0 to be preserved, got %v", cZero.BlurAmount)
	}
	rawZero, err := json.Marshal(cZero)
	if err != nil {
		t.Fatalf("marshal zero blur config failed: %v", err)
	}
	if !strings.Contains(string(rawZero), `"blur_amount":0`) {
		t.Fatalf("expected JSON to explicitly serialize blur_amount:0, got %s", string(rawZero))
	}

	cLow := normalizePosterConfig(PosterConfig{
		BlurAmount:    -0.05,
		EmblemOpacity: floatPtr(0.01),
	})
	if cLow.BlurAmount != 0.0 {
		t.Fatalf("expected min blur_amount clamp 0.0, got %v", cLow.BlurAmount)
	}
	if cLow.EmblemOpacity == nil || *cLow.EmblemOpacity != 0.10 {
		t.Fatalf("expected min emblem_opacity clamp 0.10, got %+v", cLow.EmblemOpacity)
	}

	cHigh := normalizePosterConfig(PosterConfig{
		BlurAmount:    0.99,
		EmblemOpacity: floatPtr(1.50),
	})
	if cHigh.BlurAmount != 0.90 {
		t.Fatalf("expected max blur_amount clamp 0.90, got %v", cHigh.BlurAmount)
	}
	if cHigh.EmblemOpacity == nil || *cHigh.EmblemOpacity != 1.0 {
		t.Fatalf("expected max emblem_opacity clamp 1.0, got %+v", cHigh.EmblemOpacity)
	}

	// Render synthetic source artwork JPEG with sharp checkerboard contrast for 0% vs blurred comparison.
	art := image.NewRGBA(image.Rect(0, 0, 120, 180))
	for y := 0; y < 180; y++ {
		for x := 0; x < 120; x++ {
			if ((x / 10) + (y / 10))%2 == 0 {
				art.SetRGBA(x, y, color.RGBA{R: 250, G: 250, B: 250, A: 255})
			} else {
				art.SetRGBA(x, y, color.RGBA{R: 15, G: 15, B: 25, A: 255})
			}
		}
	}
	var artBuf bytes.Buffer
	if err := jpeg.Encode(&artBuf, art, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatalf("jpeg encode synthetic art failed: %v", err)
	}

	crispCanvas, ok := renderBlurredArtworkBase(artBuf.Bytes(), 0.0)
	if !ok || crispCanvas.Bounds().Dx() != posterWidth || crispCanvas.Bounds().Dy() != posterHeight {
		t.Fatalf("expected crisp 0%% blur base 1000x1500, got ok=%v bounds=%v", ok, crispCanvas.Bounds())
	}
	blurredCanvas, ok := renderBlurredArtworkBase(artBuf.Bytes(), 0.50)
	if !ok {
		t.Fatal("expected blurred 50% base to succeed")
	}
	// Verify 0% blur retains significantly higher local contrast than 50% blur.
	var crispDiff, blurDiff int64
	for x := 100; x < 900; x += 2 {
		r1, _, _, _ := crispCanvas.At(x, 750).RGBA()
		r2, _, _, _ := crispCanvas.At(x+2, 750).RGBA()
		d := int64(r1>>8) - int64(r2>>8)
		if d < 0 {
			d = -d
		}
		crispDiff += d

		br1, _, _, _ := blurredCanvas.At(x, 750).RGBA()
		br2, _, _, _ := blurredCanvas.At(x+2, 750).RGBA()
		bd := int64(br1>>8) - int64(br2>>8)
		if bd < 0 {
			bd = -bd
		}
		blurDiff += bd
	}
	if crispDiff <= blurDiff*3 {
		t.Fatalf("expected 0%% blur to preserve sharp edges vs 50%% blur: crispDiff=%d blurDiff=%d", crispDiff, blurDiff)
	}

	for _, b := range []float64{0.0, 0.10, 0.45, 0.90} {
		cfg := defaultPosterConfig()
		cfg.BackgroundType = "artwork"
		cfg.BlurAmount = b
		out, err := RenderPosterJPEG(CollectionPosterSpec{
			Text:            "Sci-Fi Thrillers",
			Config:          cfg,
			BackgroundBytes: artBuf.Bytes(),
			SyncEnabled:     true,
			AutoSyncLibrary: true,
		})
		if err != nil {
			t.Fatalf("RenderPosterJPEG blur=%.2f failed: %v", b, err)
		}
		meta, err := jpeg.DecodeConfig(bytes.NewReader(out))
		if err != nil || meta.Width != posterWidth || meta.Height != posterHeight {
			t.Fatalf("unexpected decoded poster dimensions for blur=%.2f: %+v (%v)", b, meta, err)
		}
	}

	// Verify pure-white Nexus emblem brightness increases with emblem_opacity on solid dark canvas.
	renderSolidWithEmblemOpacity := func(op float64) uint32 {
		cfg := defaultPosterConfig()
		cfg.BackgroundType = "gradient"
		cfg.GradientStyle = "solid"
		cfg.PrimaryColor = "#000000"
		cfg.SecondaryColor = "#000000"
		cfg.Vignette = 0
		cfg.ShowEmblem = boolPtr(true)
		cfg.ShowStatusDot = boolPtr(false)
		cfg.EmblemOpacity = floatPtr(op)
		jpg, err := RenderPosterJPEG(CollectionPosterSpec{
			Text:   "",
			Config: cfg,
		})
		if err != nil {
			t.Fatalf("render emblem opacity=%.2f failed: %v", op, err)
		}
		img, err := jpeg.Decode(bytes.NewReader(jpg))
		if err != nil {
			t.Fatalf("decode poster failed: %v", err)
		}
		var sum uint32
		cx, cy := posterWidth-124, posterHeight-124
		for y := cy - 90; y <= cy+90; y++ {
			for x := cx - 90; x <= cx+90; x++ {
				r, g, b, _ := img.At(x, y).RGBA()
				sum += (r >> 8) + (g >> 8) + (b >> 8)
			}
		}
		return sum
	}
	sumLow := renderSolidWithEmblemOpacity(0.10)
	sumFull := renderSolidWithEmblemOpacity(1.00)
	if sumFull <= sumLow*3 {
		t.Fatalf("expected 100%% white emblem opacity to be substantially brighter than 10%%: low=%d full=%d", sumLow, sumFull)
	}
}

func TestPosterColorEmojiRenderingAndZOrder(t *testing.T) {
	// Verify tokenizeTrackedString handles variation selectors & multi-rune flag emojis cleanly.
	toks := tokenizeTrackedString("Danish Flag 🇩🇰 Favoritter ⭐️ Knives 🔪")
	emojiCount := 0
	for _, tk := range toks {
		if tk.IsEmoji {
			emojiCount++
		}
	}
	if emojiCount != 3 {
		t.Fatalf("expected 3 color Twemoji tokens parsed (DK, star, knife), got %d (%+v)", emojiCount, toks)
	}

	fonts, err := loadParsedFonts()
	if err != nil || fonts["bebas"] == nil {
		t.Fatalf("failed to load parsed font bebas: %v", err)
	}
	face, err := newPosterFace(fonts["bebas"], 96)
	if err != nil {
		t.Fatalf("newPosterFace failed: %v", err)
	}
	defer face.Close()
	if w := measureTrackedWidth(face, "Favoritter ⭐️ 🇩🇰", 2); w <= 0 {
		t.Fatalf("expected positive tracked width with inline emojis, got %.2f", w)
	}

	// Verify layer normalization caps at 10 and clamps coords/scale/rotation cleanly.
	rawLayers := make([]PosterEmojiLayer, 0, 14)
	for i := 0; i < 14; i++ {
		rawLayers = append(rawLayers, PosterEmojiLayer{
			ID:        fmt.Sprintf("l-%d", i),
			Emoji:     "🔥",
			X:         -1.2,
			Y:         2.4,
			Scale:     9.0,
			Rotation:  320,
			AboveText: boolPtr(i%2 == 0),
		})
	}
	norm := normalizeEmojiLayers(rawLayers)
	if len(norm) != posterMaxEmojiLayers {
		t.Fatalf("expected %d normalized emoji layers max, got %d", posterMaxEmojiLayers, len(norm))
	}
	if norm[0].X != -0.45 || norm[0].Y != 1.45 || norm[0].Scale != 3.0 || norm[0].Rotation != 180 {
		t.Fatalf("unexpected clamped layer values: %+v", norm[0])
	}

	// Render with edge-clipped emojis and inline title emojis.
	cfg := defaultPosterConfig()
	cfg.BackgroundType = "gradient"
	cfg.GradientStyle = "solid"
	cfg.PrimaryColor = "#0A0A0A"
	cfg.SecondaryColor = "#0A0A0A"
	cfg.ShowEmblem = boolPtr(true)
	cfg.ShowStatusDot = boolPtr(true)
	cfg.EmojiLayers = []PosterEmojiLayer{
		{ID: "edge", Emoji: "🎬", X: -0.20, Y: 1.15, Scale: 2.0, Rotation: -35, AboveText: boolPtr(false)},
		// Deliberately place a huge red-ish emoji directly behind the bottom-left status dot
		// and right over the bottom-right Nexus emblem to assert both remain top-most.
		{ID: "over-dot", Emoji: "🔥", X: float64(96) / float64(posterWidth), Y: float64(posterHeight-96) / float64(posterHeight), Scale: 2.5, Rotation: 15, AboveText: boolPtr(true)},
		{ID: "over-emb", Emoji: "⭐", X: float64(posterWidth-124) / float64(posterWidth), Y: float64(posterHeight-124) / float64(posterHeight), Scale: 2.5, Rotation: -20, AboveText: boolPtr(true)},
	}
	jpg, err := RenderPosterJPEG(CollectionPosterSpec{
		Text:            "Thriller Movies 🔪 Danish 🇩🇰",
		Config:          cfg,
		SyncEnabled:     true,
		AutoSyncLibrary: true,
	})
	if err != nil {
		t.Fatalf("RenderPosterJPEG with emoji layers failed: %v", err)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(jpg))
	if err != nil {
		t.Fatalf("jpeg decode failed: %v", err)
	}
	// Pixel at bottom-left status dot center (96, posterHeight-96) must still be emerald green (#22c55e -> G > R).
	dotPx := decoded.At(96, posterHeight-96)
	dr, dg, db, _ := dotPx.RGBA()
	if (dg >> 8) <= (dr >> 8) || (dg >> 8) < 140 {
		t.Fatalf("expected green status dot on top of AboveText emoji at bottom-left, got RGB=(%d,%d,%d)", dr>>8, dg>>8, db>>8)
	}
}

func TestPosterEmojiAndSkipJobEndpoints(t *testing.T) {
	tmpDir := t.TempDir()
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.WriteString("[]")
			return rec.Result(), nil
		}),
	}
	app := &App{
		statePath:   filepath.Join(tmpDir, "state.json"),
		logPath:     filepath.Join(tmpDir, "sync.log"),
		siloCli:     cli,
		httpCli:     cli,
		logger:      hclog.NewNullLogger(),
		seenEvents:  make(map[string]time.Time),
		jobQueue:    make(chan JobRequest, 4),
		metaSyncing: true,
		state: PluginState{
			SiloBaseURL: "https://mock.silo.local",
			SiloAPIKey:  "silo-test-key",
			Rules:       make(map[int]*ListSyncRule),
		},
	}
	mux := app.buildHTTPMux()

	// 1. GET /api/poster/emoji by code and raw emoji character
	for _, q := range []string{"/api/poster/emoji?code=1f1e9-1f1f0", "/api/poster/emoji?emoji=%F0%9F%94%AA"} {
		req := httptest.NewRequest(http.MethodGet, q, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" {
			t.Fatalf("GET %s unexpected status=%d content-type=%q", q, rec.Code, rec.Header().Get("Content-Type"))
		}
		if !bytes.HasPrefix(rec.Body.Bytes(), []byte{0x89, 'P', 'N', 'G'}) {
			t.Fatalf("GET %s body is not a valid PNG", q)
		}
	}

	missReq := httptest.NewRequest(http.MethodGet, "/api/poster/emoji?code=nonexistent", nil)
	missRec := httptest.NewRecorder()
	mux.ServeHTTP(missRec, missReq)
	if missRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown emoji code, got %d", missRec.Code)
	}

	// 2. GET /api/state stays lean (omits static poster catalogs) and GET /api/poster/catalog serves them
	stReq := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	stRec := httptest.NewRecorder()
	mux.ServeHTTP(stRec, stReq)
	if stRec.Code != http.StatusOK {
		t.Fatalf("GET /api/state status=%d", stRec.Code)
	}
	var rawState map[string]any
	if err := json.Unmarshal(stRec.Body.Bytes(), &rawState); err != nil {
		t.Fatalf("decode raw state failed: %v", err)
	}
	if _, exists := rawState["poster_emojis"]; exists {
		t.Fatalf("expected GET /api/state to omit static poster_emojis catalog")
	}
	catReq := httptest.NewRequest(http.MethodGet, "/api/poster/catalog", nil)
	catRec := httptest.NewRecorder()
	mux.ServeHTTP(catRec, catReq)
	if catRec.Code != http.StatusOK {
		t.Fatalf("GET /api/poster/catalog status=%d", catRec.Code)
	}
	var catResp PosterCatalogResponse
	if err := json.Unmarshal(catRec.Body.Bytes(), &catResp); err != nil {
		t.Fatalf("decode poster catalog failed: %v", err)
	}
	if len(catResp.PosterEmojis) < 70 {
		t.Fatalf("expected >= 70 bundled Twemoji entries, got %d", len(catResp.PosterEmojis))
	}
	for _, f := range catResp.PosterFonts {
		if strings.TrimSpace(f.Category) == "" {
			t.Fatalf("expected font %q to have non-empty category", f.ID)
		}
	}

	// 3. PUT /api/poster/settings?skip_job=1 saves cleanly without enqueueing a job.
	skipReq := httptest.NewRequest(http.MethodPut, "/api/poster/settings?skip_job=1", strings.NewReader(`{"default_template_id":"nexus-standard","default_config":{"blur_amount":0.75,"emblem_opacity":0.5}}`))
	skipRec := httptest.NewRecorder()
	mux.ServeHTTP(skipRec, skipReq)
	if skipRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/poster/settings?skip_job=1 status=%d body=%s", skipRec.Code, skipRec.Body.String())
	}
	if got := len(app.jobQueue); got != 0 {
		t.Fatalf("expected skip_job=1 not to enqueue job, got queue len=%d", got)
	}

	normReq := httptest.NewRequest(http.MethodPut, "/api/poster/settings", strings.NewReader(`{"default_template_id":"nexus-standard","default_config":{"blur_amount":0.60,"emblem_opacity":0.8}}`))
	normRec := httptest.NewRecorder()
	mux.ServeHTTP(normRec, normReq)
	if normRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/poster/settings status=%d", normRec.Code)
	}
	if got := len(app.jobQueue); got != 1 {
		t.Fatalf("expected normal PUT /api/poster/settings to enqueue 1 job, got len=%d", got)
	}
}

func TestTMDBv3TextlessBackdropsSettingsAndEmojiDataURLs(t *testing.T) {
	var tmdbImageCalls atomic.Int32
	var tmdbListCalls atomic.Int32
	var sawBearerHeader atomic.Bool

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(strings.ToLower(r.Header.Get("Authorization")), "bearer") {
			sawBearerHeader.Store(true)
		}

		// Mock MDBList items endpoint (20 items so artwork strip returns 18).
		if r.URL.Path == "/lists/77/items/" {
			var movies []string
			for i := 1; i <= 20; i++ {
				movies = append(movies, fmt.Sprintf(`{"id":%d,"mediatype":"movie","title":"Movie %d","poster":"https://mdblist.local/p%d.jpg","ids":{"tmdb":%d}}`, 1000+i, i, i, 1000+i))
			}
			_, _ = w.Write([]byte(fmt.Sprintf(`{"movies":[%s],"shows":[],"pagination":{"total":20,"has_more":false}}`, strings.Join(movies, ","))))
			return
		}

		// TMDB v3 requests must always authenticate via ?api_key=
		if strings.HasPrefix(r.URL.Path, "/3/") {
			if r.URL.Query().Get("api_key") != "tmdb-v3-secret" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}

		switch r.URL.Path {
		case "/3/movie/1001/images":
			tmdbImageCalls.Add(1)
			_, _ = w.Write([]byte(`{"id":1001,"posters":[{"iso_639_1":"en","file_path":"/texted.jpg","vote_average":9.0,"vote_count":50,"width":1000,"height":1500},{"iso_639_1":null,"file_path":"/textless1001.jpg","vote_average":8.5,"vote_count":20,"width":1000,"height":1500}]}`))
		case "/3/tv/2002/images":
			tmdbImageCalls.Add(1)
			_, _ = w.Write([]byte(`{"id":2002,"posters":[{"iso_639_1":null,"file_path":"/textless2002.jpg","vote_average":7.2,"vote_count":15,"width":800,"height":1200}]}`))
		case "/3/movie/top_rated", "/3/tv/top_rated", "/3/movie/popular", "/3/tv/popular":
			tmdbListCalls.Add(1)
			pg := r.URL.Query().Get("page")
			if pg == "" {
				pg = "1"
			}
			isTV := strings.HasPrefix(r.URL.Path, "/3/tv/")
			kind := "m"
			if strings.Contains(r.URL.Path, "popular") {
				kind += "p"
			} else {
				kind += "t"
			}
			if isTV {
				kind = "s" + kind[1:]
			}
			var items []string
			for i := 1; i <= 15; i++ {
				bp := fmt.Sprintf("/%s-p%s-%d.jpg", kind, pg, i)
				if isTV {
					items = append(items, fmt.Sprintf(`{"id":%d,"name":"Show %s %d","backdrop_path":"%s","first_air_date":"2022-05-01","vote_average":8.1,"vote_count":150}`, i, kind, i, bp))
				} else {
					items = append(items, fmt.Sprintf(`{"id":%d,"title":"Film %s %d","backdrop_path":"%s","release_date":"2023-03-10","vote_average":8.4,"vote_count":220}`, i, kind, i, bp))
				}
			}
			_, _ = w.Write([]byte(fmt.Sprintf(`{"page":1,"results":[%s]}`, strings.Join(items, ","))))
		default:
			if strings.HasSuffix(r.URL.Path, "/images") {
				tmdbImageCalls.Add(1)
				_, _ = w.Write([]byte(`{"id":999,"posters":[]}`))
				return
			}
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
	app := &App{
		statePath:           filepath.Join(tmpDir, "state.json"),
		logPath:             filepath.Join(tmpDir, "sync.log"),
		mdblistBaseURL:      "https://mock.mdblist.local",
		tmdbBaseURL:         "https://mock.tmdb.local/3",
		tmdbImgBase:         "https://image.tmdb.org/t/p",
		httpCli:             cli,
		siloCli:             cli,
		logger:              hclog.NewNullLogger(),
		seenEvents:          make(map[string]time.Time),
		jobQueue:            make(chan JobRequest, 4),
		metaSyncing:         true,
		tmdbTextlessCache:   make(map[string]tmdbTextlessEntry),
		discoverPosterCache: make(map[int][]string),
		state: PluginState{
			MDBListAPIKey: "sup-key",
			SiloAPIKey:    "silo-key",
			TMDBAPIKey:    "tmdb-v3-secret",
			CachedLists:   []MDBListMeta{{ID: 77, Name: "Top 20", Category: "own", Type: "static", Items: 20}},
			Rules:         make(map[int]*ListSyncRule),
		},
	}

	// 1. Textless poster lookup picks iso_639_1 == null, uses ?api_key=, and caches locally.
	u1 := app.resolveTMDBTextlessPosterURL(context.Background(), "movie", 1001)
	if u1 != "https://image.tmdb.org/t/p/w780/textless1001.jpg" {
		t.Fatalf("unexpected textless movie poster URL: %q", u1)
	}
	u2 := app.resolveTMDBTextlessPosterURL(context.Background(), "series", 2002)
	if u2 != "https://image.tmdb.org/t/p/w780/textless2002.jpg" {
		t.Fatalf("unexpected textless tv poster URL: %q", u2)
	}
	hitsBeforeCache := tmdbImageCalls.Load()
	if u1Cached := app.resolveTMDBTextlessPosterURL(context.Background(), "movie", 1001); u1Cached != u1 || tmdbImageCalls.Load() != hitsBeforeCache {
		t.Fatalf("expected cached textless lookup with 0 extra HTTP hits, got %q (delta=%d)", u1Cached, tmdbImageCalls.Load()-hitsBeforeCache)
	}

	// 2. TMDB top_rated + popular backdrop fetch returns 30-50 w1280 backdrops and persists 24h cache to state.json.
	backdrops := app.refreshHeroBackdrops(context.Background())
	if len(backdrops) < 30 || len(backdrops) > 50 {
		t.Fatalf("expected 30..50 TMDB backdrops, got %d", len(backdrops))
	}
	if !strings.HasPrefix(backdrops[0].BackdropURL, "https://image.tmdb.org/t/p/w1280/") {
		t.Fatalf("expected w1280 TMDB backdrop URL, got %q", backdrops[0].BackdropURL)
	}
	if sawBearerHeader.Load() {
		t.Fatal("TMDB client must never send Authorization: Bearer header")
	}

	// Reloading App state from disk restores 24h HeroBackdropCache so GetOrWarmHeroBackdrops makes 0 HTTP requests.
	reloaded := &App{
		statePath:           app.statePath,
		logPath:             app.logPath,
		tmdbBaseURL:         app.tmdbBaseURL,
		tmdbImgBase:         app.tmdbImgBase,
		httpCli:             cli,
		siloCli:             cli,
		logger:              hclog.NewNullLogger(),
		tmdbTextlessCache:   make(map[string]tmdbTextlessEntry),
		discoverPosterCache: make(map[int][]string),
	}
	reloaded.loadState()
	listCallsBefore := tmdbListCalls.Load()
	warmed := reloaded.GetOrWarmHeroBackdrops()
	time.Sleep(30 * time.Millisecond)
	if len(warmed) != len(backdrops) || tmdbListCalls.Load() != listCallsBefore {
		t.Fatalf("expected disk-restored 24h backdrop cache with 0 extra TMDB calls, got len=%d delta=%d", len(warmed), tmdbListCalls.Load()-listCallsBefore)
	}

	// 3. HTTP endpoints: /api/poster/emojis, /api/poster/artwork (18 covers), /api/tmdb/settings, /api/tmdb/backdrops/refresh, /api/state.
	mux := app.buildHTTPMux()

	emojisRec := httptest.NewRecorder()
	mux.ServeHTTP(emojisRec, httptest.NewRequest(http.MethodGet, "/api/poster/emojis", nil))
	if emojisRec.Code != http.StatusOK {
		t.Fatalf("GET /api/poster/emojis status=%d", emojisRec.Code)
	}
	var emojisPayload struct {
		Emojis []PosterEmojiInfo `json:"emojis"`
	}
	if err := json.Unmarshal(emojisRec.Body.Bytes(), &emojisPayload); err != nil {
		t.Fatalf("decode /api/poster/emojis failed: %v", err)
	}
	if len(emojisPayload.Emojis) < 120 {
		t.Fatalf("expected >= 120 expanded Twemoji entries, got %d", len(emojisPayload.Emojis))
	}
	for _, em := range emojisPayload.Emojis {
		if !strings.HasPrefix(em.DataURL, "data:image/png;base64,") {
			t.Fatalf("expected base64 PNG data_url on emoji %q (%s), got %q", em.Label, em.Code, em.DataURL)
		}
	}

	artRec := httptest.NewRecorder()
	mux.ServeHTTP(artRec, httptest.NewRequest(http.MethodGet, "/api/poster/artwork?list_id=77&shuffle=0", nil))
	if artRec.Code != http.StatusOK {
		t.Fatalf("GET /api/poster/artwork status=%d", artRec.Code)
	}
	var artPayload struct {
		URLs  []string `json:"urls"`
		Total int      `json:"total"`
	}
	if err := json.Unmarshal(artRec.Body.Bytes(), &artPayload); err != nil {
		t.Fatalf("decode /api/poster/artwork failed: %v", err)
	}
	if len(artPayload.URLs) != 18 || artPayload.URLs[0] != "https://image.tmdb.org/t/p/w780/textless1001.jpg" {
		t.Fatalf("expected 18 artwork URLs starting with TMDB textless poster, got len=%d first=%q", len(artPayload.URLs), artPayload.URLs[0])
	}

	// Verify fallback to MDBList cover when TMDB key is cleared.
	app.mu.Lock()
	app.state.TMDBAPIKey = ""
	app.mu.Unlock()
	artFallbackRec := httptest.NewRecorder()
	mux.ServeHTTP(artFallbackRec, httptest.NewRequest(http.MethodGet, "/api/poster/artwork?list_id=77&shuffle=0", nil))
	var artFallback struct {
		URLs []string `json:"urls"`
	}
	_ = json.Unmarshal(artFallbackRec.Body.Bytes(), &artFallback)
	if len(artFallback.URLs) != 18 || artFallback.URLs[0] != "https://mdblist.local/p1.jpg" {
		t.Fatalf("expected MDBList fallback when TMDB key empty, got %+v", artFallback.URLs)
	}
	app.mu.Lock()
	app.state.TMDBAPIKey = "tmdb-v3-secret"
	app.mu.Unlock()

	// Verify /api/tmdb/settings clamps and normalizes Ken Burns settings.
	tmdbSetRec := httptest.NewRecorder()
	mux.ServeHTTP(tmdbSetRec, httptest.NewRequest(http.MethodPut, "/api/tmdb/settings", strings.NewReader(`{"slide_interval_sec":42,"fade_duration_sec":1,"ken_burns_mode":"zoom_in"}`)))
	if tmdbSetRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/tmdb/settings status=%d body=%s", tmdbSetRec.Code, tmdbSetRec.Body.String())
	}
	if app.state.TMDBSettings.SlideIntervalSec != 30 || app.state.TMDBSettings.FadeDurationSec != 1 || app.state.TMDBSettings.KenBurnsMode != "zoom_in" {
		t.Fatalf("unexpected clamped TMDBSettings: %+v", app.state.TMDBSettings)
	}

	// Verify defaults on zero-value TMDBBackdropSettings.
	defKB := normalizeTMDBBackdropSettings(TMDBBackdropSettings{})
	if defKB.SlideIntervalSec != 15 || defKB.FadeDurationSec != 5 || defKB.KenBurnsMode != "zoom_out" {
		t.Fatalf("unexpected default TMDBBackdropSettings: %+v", defKB)
	}

	// Verify POST /api/tmdb/backdrops/refresh returns fresh backdrops.
	refRec := httptest.NewRecorder()
	mux.ServeHTTP(refRec, httptest.NewRequest(http.MethodPost, "/api/tmdb/backdrops/refresh", nil))
	if refRec.Code != http.StatusOK {
		t.Fatalf("POST /api/tmdb/backdrops/refresh status=%d body=%s", refRec.Code, refRec.Body.String())
	}

	// Verify manifest.json 2-array route parity, separate credential groups, and new routes.
	var man struct {
		GlobalConfigSchema []struct {
			Key        string `json:"key"`
			Required   bool   `json:"required"`
			JSONSchema string `json:"json_schema"`
			AdminForm  struct {
				Fields []struct {
					Key      string `json:"key"`
					Label    string `json:"label"`
					Required bool   `json:"required"`
				} `json:"fields"`
			} `json:"admin_form"`
		} `json:"global_config_schema"`
		Capabilities []struct {
			HTTPRoutes *struct {
				Routes []struct {
					ID   string `json:"id"`
					Path string `json:"path"`
				} `json:"routes"`
			} `json:"http_routes"`
		} `json:"capabilities"`
		HTTPRoutes []struct {
			ID   string `json:"id"`
			Path string `json:"path"`
		} `json:"http_routes"`
	}
	if err := json.Unmarshal(manifestJSON, &man); err != nil {
		t.Fatalf("unmarshal manifest.json failed: %v", err)
	}
	var capRoutes []struct {
		ID   string `json:"id"`
		Path string `json:"path"`
	}
	for _, c := range man.Capabilities {
		if c.HTTPRoutes != nil {
			capRoutes = c.HTTPRoutes.Routes
		}
	}
	if len(capRoutes) == 0 || len(capRoutes) != len(man.HTTPRoutes) {
		t.Fatalf("manifest 2-array route count mismatch: cap=%d top=%d", len(capRoutes), len(man.HTTPRoutes))
	}
	capPaths := make(map[string]bool)
	topPaths := make(map[string]bool)
	for _, r := range capRoutes {
		capPaths[r.Path] = true
	}
	for _, r := range man.HTTPRoutes {
		topPaths[r.Path] = true
	}
	for _, reqPath := range []string{"/api/tmdb/search", "/api/tmdb/title-posters", "/api/credentials/validate"} {
		if !capPaths[reqPath] || !topPaths[reqPath] {
			t.Fatalf("expected route %s in both manifest.json arrays", reqPath)
		}
	}
	if len(man.GlobalConfigSchema) != 3 {
		t.Fatalf("expected 3 separate credential config groups in manifest.json, got %d", len(man.GlobalConfigSchema))
	}
	g0, g1, g2 := man.GlobalConfigSchema[0], man.GlobalConfigSchema[1], man.GlobalConfigSchema[2]
	if g0.Key != "mdblist_settings" || !g0.Required || len(g0.AdminForm.Fields) != 1 || g0.AdminForm.Fields[0].Key != "mdblist_api_key" || g0.AdminForm.Fields[0].Label != "MDBList API Key (Required)" || !g0.AdminForm.Fields[0].Required ||
		g1.Key != "silo_settings" || !g1.Required || len(g1.AdminForm.Fields) != 1 || g1.AdminForm.Fields[0].Key != "silo_api_key" || g1.AdminForm.Fields[0].Label != "Silo Admin API Key (Required)" || !g1.AdminForm.Fields[0].Required ||
		g2.Key != "tmdb_settings" || g2.Required || len(g2.AdminForm.Fields) != 1 || g2.AdminForm.Fields[0].Key != "tmdb_api_key" || g2.AdminForm.Fields[0].Label != "TMDB API Key (Optional)" || g2.AdminForm.Fields[0].Required {
		t.Fatalf("unexpected per-key credential groups in manifest global_config_schema: %+v", man.GlobalConfigSchema)
	}

	// Verify logs.go masks api_key=.
	masked := maskSecrets("GET https://api.themoviedb.org/3/movie/top_rated?api_key=supersecret123&page=1")
	if strings.Contains(masked, "supersecret123") {
		t.Fatalf("expected api_key secret masked, got %q", masked)
	}
}

func TestTMDBStrictTextlessPriorityGenreAndTitleSearch(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/lists/88/items/" {
			// Item 1 has NO textless poster; Items 2 & 3 DO have textless posters.
			_, _ = w.Write([]byte(`{"movies":[
				{"id":3001,"mediatype":"movie","title":"Fallback First","poster":"https://mdblist.local/fb1.jpg","ids":{"tmdb":3001}},
				{"id":3002,"mediatype":"movie","title":"Has Textless A","poster":"https://mdblist.local/fb2.jpg","ids":{"tmdb":3002}},
				{"id":3003,"mediatype":"movie","title":"Has Textless B","poster":"https://mdblist.local/fb3.jpg","ids":{"tmdb":3003}}
			],"shows":[],"pagination":{"total":3,"has_more":false}}`))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/3/") && r.URL.Query().Get("api_key") != "tmdb-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/3/movie/3001/images":
			// Only language-bearing and landscape posters -> must NOT qualify as textless portrait.
			_, _ = w.Write([]byte(`{"id":3001,"posters":[{"iso_639_1":"en","file_path":"/en3001.jpg","width":1000,"height":1500},{"iso_639_1":null,"file_path":"/land3001.jpg","width":1500,"height":1000}]}`))
		case "/3/movie/3002/images":
			_, _ = w.Write([]byte(`{"id":3002,"posters":[{"iso_639_1":null,"file_path":"/tl3002.jpg","vote_average":8.0,"vote_count":10,"width":1000,"height":1500}]}`))
		case "/3/movie/3003/images":
			_, _ = w.Write([]byte(`{"id":3003,"posters":[{"iso_639_1":null,"file_path":"/tl3003.jpg","vote_average":8.2,"vote_count":12,"width":1000,"height":1500}]}`))
		case "/3/discover/movie":
			if r.URL.Query().Get("with_genres") != "28" {
				t.Fatalf("expected movie action genre 28, got %q", r.URL.Query().Get("with_genres"))
			}
			_, _ = w.Write([]byte(`{"page":1,"results":[{"id":3002,"title":"Action Movie","poster_path":"/texted.jpg"}]}`))
		case "/3/discover/tv":
			if r.URL.Query().Get("with_genres") != "10759" {
				t.Fatalf("expected tv action genre 10759, got %q", r.URL.Query().Get("with_genres"))
			}
			_, _ = w.Write([]byte(`{"page":1,"results":[{"id":4001,"name":"Action Show","poster_path":"/texted_tv.jpg"}]}`))
		case "/3/tv/4001/images":
			_, _ = w.Write([]byte(`{"id":4001,"posters":[{"iso_639_1":null,"file_path":"/tl4001.jpg","vote_average":7.8,"vote_count":8,"width":800,"height":1200}]}`))
		case "/3/search/movie":
			var items []string
			for i := 1; i <= 12; i++ {
				items = append(items, fmt.Sprintf(`{"id":%d,"title":"Vertigo %d","release_date":"1958-05-09","poster_path":"/v%d.jpg"}`, 420+i, i, i))
			}
			_, _ = w.Write([]byte(fmt.Sprintf(`{"page":1,"results":[%s]}`, strings.Join(items, ","))))
		case "/3/movie/426/images":
			// Notice NO include_image_language=null filter should be passed here so all posters return!
			if r.URL.Query().Get("include_image_language") != "" {
				t.Fatalf("title-posters must not filter include_image_language, got %q", r.URL.Query().Get("include_image_language"))
			}
			_, _ = w.Write([]byte(`{"id":426,"posters":[
				{"iso_639_1":"en","file_path":"/v_en_top.jpg","vote_average":9.5,"vote_count":100,"width":1000,"height":1500},
				{"iso_639_1":"fr","file_path":"/v_fr_low.jpg","vote_average":5.0,"vote_count":2,"width":1000,"height":1500},
				{"iso_639_1":null,"file_path":"/v_textless.jpg","vote_average":7.0,"vote_count":5,"width":1000,"height":1500},
				{"iso_639_1":null,"file_path":"/v_landscape.jpg","vote_average":9.9,"vote_count":500,"width":1600,"height":900}
			]}`))
		default:
			_, _ = w.Write([]byte(`{"results":[],"posters":[]}`))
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
		statePath:             filepath.Join(tmpDir, "state.json"),
		logPath:               filepath.Join(tmpDir, "sync.log"),
		mdblistBaseURL:        "https://mock.mdblist.local",
		tmdbBaseURL:           "https://mock.tmdb.local/3",
		tmdbImgBase:           "https://image.tmdb.org/t/p",
		httpCli:               cli,
		siloCli:               cli,
		logger:                hclog.NewNullLogger(),
		seenEvents:            make(map[string]time.Time),
		jobQueue:              make(chan JobRequest, 4),
		metaSyncing:           true,
		tmdbTextlessCache:     make(map[string]tmdbTextlessEntry),
		tmdbGenreCache:        make(map[string]tmdbGenreCacheEntry),
		tmdbTitlePostersCache: make(map[string]tmdbTitlePostersEntry),
		discoverPosterCache:   make(map[int][]string),
		state: PluginState{
			MDBListAPIKey: "sup-key",
			SiloAPIKey:    "silo-key",
			TMDBAPIKey:    "tmdb-key",
			CachedLists: []MDBListMeta{{
				ID:             88,
				Name:           "Mixed Textless Test",
				Category:       "own",
				Type:           "static",
				PreviewPosters: []string{"https://mdblist.local/preview_fallback.jpg"},
			}},
			Rules: make(map[int]*ListSyncRule),
		},
	}
	mux := app.buildHTTPMux()

	// 1. Strict textless priority in collectListArtworkURLs: all textless URLs must precede fallback posters.
	artRec := httptest.NewRecorder()
	mux.ServeHTTP(artRec, httptest.NewRequest(http.MethodGet, "/api/poster/artwork?list_id=88&shuffle=0", nil))
	if artRec.Code != http.StatusOK {
		t.Fatalf("GET /api/poster/artwork list 88 status=%d body=%s", artRec.Code, artRec.Body.String())
	}
	var artList struct {
		URLs []string `json:"urls"`
	}
	_ = json.Unmarshal(artRec.Body.Bytes(), &artList)
	if len(artList.URLs) < 3 ||
		artList.URLs[0] != "https://image.tmdb.org/t/p/w780/tl3002.jpg" ||
		artList.URLs[1] != "https://image.tmdb.org/t/p/w780/tl3003.jpg" ||
		artList.URLs[2] != "https://mdblist.local/fb1.jpg" {
		t.Fatalf("expected textless URLs strictly before text-bearing fallback, got %+v", artList.URLs)
	}

	// 2. Genre discover returns 100% textless portrait covers only.
	genRec := httptest.NewRecorder()
	mux.ServeHTTP(genRec, httptest.NewRequest(http.MethodGet, "/api/poster/artwork?list_id=0&source=genre:action&shuffle=0", nil))
	if genRec.Code != http.StatusOK {
		t.Fatalf("GET /api/poster/artwork?source=genre:action status=%d body=%s", genRec.Code, genRec.Body.String())
	}
	var genPayload struct {
		URLs []string `json:"urls"`
	}
	_ = json.Unmarshal(genRec.Body.Bytes(), &genPayload)
	if len(genPayload.URLs) != 2 ||
		genPayload.URLs[0] != "https://image.tmdb.org/t/p/w780/tl3002.jpg" ||
		genPayload.URLs[1] != "https://image.tmdb.org/t/p/w780/tl4001.jpg" {
		t.Fatalf("expected 100%% textless portrait covers for action genre, got %+v", genPayload.URLs)
	}

	// 3. GET /api/tmdb/search caps at 10 results with year and thumbnail.
	srRec := httptest.NewRecorder()
	mux.ServeHTTP(srRec, httptest.NewRequest(http.MethodGet, "/api/tmdb/search?type=movie&q=Vertigo", nil))
	if srRec.Code != http.StatusOK {
		t.Fatalf("GET /api/tmdb/search status=%d body=%s", srRec.Code, srRec.Body.String())
	}
	var srPayload struct {
		Results []TMDBSearchResult `json:"results"`
	}
	_ = json.Unmarshal(srRec.Body.Bytes(), &srPayload)
	if len(srPayload.Results) != 10 || srPayload.Results[0].Year != 1958 {
		t.Fatalf("expected 10 search results with year=1958, got len=%d first=%+v", len(srPayload.Results), srPayload.Results)
	}

	// 4. GET /api/tmdb/title-posters returns all portrait posters (textless first, then highest-voted).
	tpRec := httptest.NewRecorder()
	mux.ServeHTTP(tpRec, httptest.NewRequest(http.MethodGet, "/api/tmdb/title-posters?type=movie&tmdb_id=426&shuffle=0", nil))
	if tpRec.Code != http.StatusOK {
		t.Fatalf("GET /api/tmdb/title-posters status=%d body=%s", tpRec.Code, tpRec.Body.String())
	}
	var tpPayload struct {
		URLs  []string `json:"urls"`
		Total int      `json:"total"`
	}
	_ = json.Unmarshal(tpRec.Body.Bytes(), &tpPayload)
	if tpPayload.Total != 3 || len(tpPayload.URLs) != 3 ||
		tpPayload.URLs[0] != "https://image.tmdb.org/t/p/w780/v_textless.jpg" ||
		tpPayload.URLs[1] != "https://image.tmdb.org/t/p/w780/v_en_top.jpg" ||
		tpPayload.URLs[2] != "https://image.tmdb.org/t/p/w780/v_fr_low.jpg" {
		t.Fatalf("unexpected title-posters ordering or portrait filter: %+v", tpPayload)
	}

	// 5. Strict TMDB gate: clearing tmdb_api_key rejects genre/search/title-posters endpoints.
	app.mu.Lock()
	app.state.TMDBAPIKey = ""
	app.mu.Unlock()
	for _, path := range []string{
		"/api/poster/artwork?list_id=0&source=genre:action",
		"/api/tmdb/search?type=movie&q=Vertigo",
		"/api/tmdb/title-posters?type=movie&tmdb_id=426",
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 when TMDB key missing for %s, got %d", path, rec.Code)
		}
	}
}

func TestPerKeyConfigClearingAndCredentialValidationRegistry(t *testing.T) {
	var validMDB atomic.Bool
	var validSilo atomic.Bool
	var validTMDB atomic.Bool
	validMDB.Store(true)
	validSilo.Store(true)
	validTMDB.Store(true)

	var siloSyncCalls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/user":
			if !validMDB.Load() || r.URL.Query().Get("apikey") != "mdb-secret-123" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"Invalid API key"}`))
				return
			}
			_, _ = w.Write([]byte(`{"user_id":1,"username":"tester","is_supporter":true,"plan":"Standard"}`))
		case "/api/v2/admin/tasks":
			if !validSilo.Load() || r.Header.Get("Authorization") != "Bearer silo-secret-456" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"title":"Invalid token"}`))
				return
			}
			_, _ = w.Write([]byte(`{"items":[]}`))
		case "/api/v2/admin/collections", "/api/v2/admin/catalog/items":
			siloSyncCalls.Add(1)
			_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
		case "/3/configuration":
			if !validTMDB.Load() || r.URL.Query().Get("api_key") != "tmdb-secret-789" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"status_code":7,"status_message":"Invalid API key","success":false}`))
				return
			}
			_, _ = w.Write([]byte(`{"images":{"base_url":"https://image.tmdb.org/t/p/"}}`))
		case "/lists/1/items":
			_, _ = w.Write([]byte(`{"movies":[{"id":101,"title":"Fallback Movie","release_year":2024,"ids":{"tmdb":101}}],"shows":[]}`))
		case "/sync/watched":
			_, _ = w.Write([]byte(`{"movies":[{"movie":{"title":"Fallback Movie","release_year":2024,"ids":{"tmdb":101}}}],"shows":[]}`))
		case "/tmdb/movie/101":
			_, _ = w.Write([]byte(`{"title":"Fallback Movie","backdrop":"https://image.tmdb.org/t/p/w1280/fallback.jpg","genres":[]}`))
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
	genreCachePath := filepath.Join(tmpDir, "tmdb_genre_cache.json")
	if err := os.WriteFile(genreCachePath, []byte(`{"action:p1":{"urls":["https://image.tmdb.org/t/p/w780/x.jpg"],"cached_at":"2026-12-01T00:00:00Z"}}`), 0o600); err != nil {
		t.Fatalf("write tmdb_genre_cache.json failed: %v", err)
	}

	app := &App{
		statePath:             filepath.Join(tmpDir, "state.json"),
		logPath:               filepath.Join(tmpDir, "sync.log"),
		mdblistBaseURL:        "https://mock.mdblist.local",
		tmdbBaseURL:           "https://mock.tmdb.local/3",
		tmdbImgBase:           "https://image.tmdb.org/t/p",
		httpCli:               cli,
		siloCli:               cli,
		logger:                hclog.NewNullLogger(),
		seenEvents:            make(map[string]time.Time),
		jobQueue:              make(chan JobRequest, 8),
		metaSyncing:           true,
		tmdbTextlessCache:     map[string]tmdbTextlessEntry{"movie:1": {URL: "https://image.tmdb.org/t/p/w780/1.jpg", CachedAt: time.Now()}},
		tmdbGenreCache:        map[string]tmdbGenreCacheEntry{"action:p1": {URLs: []string{"https://image.tmdb.org/t/p/w780/x.jpg"}, CachedAt: time.Now()}},
		tmdbTitlePostersCache: map[string]tmdbTitlePostersEntry{"movie:1": {URLs: []string{"https://image.tmdb.org/t/p/w780/1.jpg"}, CachedAt: time.Now()}},
		discoverPosterCache:   make(map[int][]string),
		heroBackdrops:         []HeroBackdrop{{Title: "Cached", BackdropURL: "https://image.tmdb.org/t/p/w1280/b.jpg"}},
		heroBackdropsAt:       time.Now(),
		state: PluginState{
			SiloBaseURL:          "https://mock.silo.local",
			HeroBackdropCache:    []HeroBackdrop{{Title: "Cached", BackdropURL: "https://image.tmdb.org/t/p/w1280/b.jpg"}},
			HeroBackdropCachedAt: time.Now().UTC().Format(time.RFC3339),
			Rules:                map[int]*ListSyncRule{1: {ListID: 1, Enabled: true}},
		},
	}

	// 1. Separate per-credential groups apply all 3 keys and validate all 3 as "valid".
	vMDB, _ := structpb.NewStruct(map[string]any{"mdblist_api_key": "mdb-secret-123"})
	vSilo, _ := structpb.NewStruct(map[string]any{"silo_api_key": "silo-secret-456"})
	vTMDB, _ := structpb.NewStruct(map[string]any{"tmdb_api_key": "tmdb-secret-789"})
	app.ApplyConfigEntries([]*pluginv1.ConfigEntry{
		{Key: "mdblist_settings", Value: vMDB},
		{Key: "silo_settings", Value: vSilo},
		{Key: "tmdb_settings", Value: vTMDB},
	})
	if app.state.MDBListAPIKey != "mdb-secret-123" || app.state.SiloAPIKey != "silo-secret-456" || app.state.TMDBAPIKey != "tmdb-secret-789" {
		t.Fatalf("expected all 3 credentials applied, got mdb=%q silo=%q tmdb=%q", app.state.MDBListAPIKey, app.state.SiloAPIKey, app.state.TMDBAPIKey)
	}

	mux := app.buildHTTPMux()
	valRec := httptest.NewRecorder()
	mux.ServeHTTP(valRec, httptest.NewRequest(http.MethodPost, "/api/credentials/validate", nil))
	if valRec.Code != http.StatusOK {
		t.Fatalf("POST /api/credentials/validate status=%d body=%s", valRec.Code, valRec.Body.String())
	}
	var valPayload struct {
		OK                   bool               `json:"ok"`
		Credentials          []CredentialStatus `json:"credentials"`
		CredentialsCheckedAt string             `json:"credentials_checked_at"`
		RequiredValid        bool               `json:"required_valid"`
		TMDBValid            bool               `json:"tmdb_valid"`
	}
	if err := json.Unmarshal(valRec.Body.Bytes(), &valPayload); err != nil {
		t.Fatalf("decode validate payload failed: %v", err)
	}
	if !valPayload.OK || !valPayload.RequiredValid || !valPayload.TMDBValid || len(valPayload.Credentials) != 7 || valPayload.CredentialsCheckedAt == "" {
		t.Fatalf("unexpected validate payload: %+v", valPayload)
	}
	if valPayload.Credentials[0].ID != "mdblist" || valPayload.Credentials[0].Tier != "required" || valPayload.Credentials[0].Status != "valid" ||
		valPayload.Credentials[1].ID != "silo" || valPayload.Credentials[1].Tier != "required" || valPayload.Credentials[1].Status != "valid" ||
		valPayload.Credentials[2].ID != "sabnzbd" || valPayload.Credentials[2].Tier != "required" || valPayload.Credentials[2].Status != "not_configured" ||
		valPayload.Credentials[3].ID != "tmdb" || valPayload.Credentials[3].Tier != "optional" || valPayload.Credentials[3].Status != "valid" {
		t.Fatalf("unexpected ordered credential registry statuses: %+v", valPayload.Credentials)
	}

	// 2. Invalid TMDB key disables TMDB-only endpoints & purges TMDB caches, while backdrop refresh falls back smoothly to MDBList and required credentials stay valid.
	validTMDB.Store(false)
	creds, _ := app.ValidateAllCredentials(context.Background())
	if creds[3].Status != "invalid" || creds[3].Valid || !creds[3].Configured {
		t.Fatalf("expected tmdb status=invalid, got %+v", creds[3])
	}
	if strings.Contains(creds[3].ErrorDetail, "tmdb-secret-789") {
		t.Fatalf("error_detail leaked secret key: %q", creds[3].ErrorDetail)
	}
	if app.isTMDBValid() {
		t.Fatal("expected isTMDBValid() false when tmdb validation failed")
	}
	for _, p := range []string{"/api/tmdb/search?type=movie&q=test", "/api/tmdb/title-posters?type=movie&tmdb_id=1", "/api/poster/artwork?source=genre:action"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 when TMDB invalid for %s, got %d", p, rec.Code)
		}
	}
	backdropRec := httptest.NewRecorder()
	mux.ServeHTTP(backdropRec, httptest.NewRequest(http.MethodPost, "/api/tmdb/backdrops/refresh", nil))
	if backdropRec.Code != http.StatusOK {
		t.Fatalf("expected 200 MDBList fallback on POST /api/tmdb/backdrops/refresh when TMDB invalid, got %d: %s", backdropRec.Code, backdropRec.Body.String())
	}

	// 3. Clearing TMDB key via omitted key in Silo ApplyConfigEntries immediately clears TMDB key + all TMDB memory & disk caches.
	validTMDB.Store(true)
	app.ApplyConfigEntries([]*pluginv1.ConfigEntry{
		{Key: "mdblist_settings", Value: vMDB},
		{Key: "silo_settings", Value: vSilo},
		{Key: "tmdb_settings", Value: vTMDB},
	})
	_ = os.WriteFile(genreCachePath, []byte(`{"action:p1":{"urls":["https://image.tmdb.org/t/p/w780/x.jpg"],"cached_at":"2026-12-01T00:00:00Z"}}`), 0o600)
	app.mu.Lock()
	app.state.HeroBackdropCache = []HeroBackdrop{{Title: "Cached", BackdropURL: "https://image.tmdb.org/t/p/w1280/b.jpg"}}
	app.state.HeroBackdropCachedAt = time.Now().UTC().Format(time.RFC3339)
	app.mu.Unlock()
	app.discoverMu.Lock()
	app.heroBackdrops = []HeroBackdrop{{Title: "Cached", BackdropURL: "https://image.tmdb.org/t/p/w1280/b.jpg"}}
	app.heroBackdropsAt = time.Now()
	app.discoverMu.Unlock()
	app.tmdbTextlessMu.Lock()
	app.tmdbTextlessCache["movie:1"] = tmdbTextlessEntry{URL: "https://image.tmdb.org/t/p/w780/1.jpg", CachedAt: time.Now()}
	app.tmdbTextlessMu.Unlock()
	app.tmdbTitlePostersMu.Lock()
	app.tmdbTitlePostersCache["movie:1"] = tmdbTitlePostersEntry{URLs: []string{"https://image.tmdb.org/t/p/w780/1.jpg"}, CachedAt: time.Now()}
	app.tmdbTitlePostersMu.Unlock()

	emptyStruct, _ := structpb.NewStruct(map[string]any{})
	app.ApplyConfigEntries([]*pluginv1.ConfigEntry{
		{Key: "mdblist_settings", Value: vMDB},
		{Key: "silo_settings", Value: vSilo},
		{Key: "tmdb_settings", Value: emptyStruct},
	})
	app.mu.RLock()
	clearedTMDBKey := app.state.TMDBAPIKey
	clearedHeroCache := len(app.state.HeroBackdropCache)
	clearedHeroAt := app.state.HeroBackdropCachedAt
	app.mu.RUnlock()
	app.discoverMu.RLock()
	clearedMemHero := len(app.heroBackdrops)
	app.discoverMu.RUnlock()
	app.tmdbTextlessMu.RLock()
	clearedTextless := len(app.tmdbTextlessCache)
	app.tmdbTextlessMu.RUnlock()
	app.tmdbGenreMu.RLock()
	clearedGenre := len(app.tmdbGenreCache)
	app.tmdbGenreMu.RUnlock()
	app.tmdbTitlePostersMu.RLock()
	clearedTitle := len(app.tmdbTitlePostersCache)
	app.tmdbTitlePostersMu.RUnlock()
	if clearedTMDBKey != "" || clearedHeroCache != 0 || clearedHeroAt != "" || clearedMemHero != 0 || clearedTextless != 0 || clearedGenre != 0 || clearedTitle != 0 {
		t.Fatalf("expected all TMDB caches cleared immediately on key removal, got key=%q heroCache=%d memHero=%d tl=%d genre=%d title=%d",
			clearedTMDBKey, clearedHeroCache, clearedMemHero, clearedTextless, clearedGenre, clearedTitle)
	}
	if _, statErr := os.Stat(genreCachePath); !os.IsNotExist(statErr) {
		t.Fatalf("expected tmdb_genre_cache.json deleted on TMDB key removal, statErr=%v", statErr)
	}

	// 4. Legacy "settings" group remains backwards-compatible and clears omitted keys;
	// invalid/missing required credentials pause scheduled & event sync cleanly.
	legacyStruct, _ := structpb.NewStruct(map[string]any{"mdblist_api_key": "mdb-secret-123"})
	app.ApplyConfigEntries([]*pluginv1.ConfigEntry{{Key: "settings", Value: legacyStruct}})
	if app.state.MDBListAPIKey != "mdb-secret-123" || app.state.SiloAPIKey != "" || app.state.TMDBAPIKey != "" {
		t.Fatalf("expected legacy settings to keep mdblist and clear omitted keys, got mdb=%q silo=%q tmdb=%q",
			app.state.MDBListAPIKey, app.state.SiloAPIKey, app.state.TMDBAPIKey)
	}
	app.ValidateAllCredentials(context.Background())
	if app.areRequiredCredentialsValid() {
		t.Fatal("expected areRequiredCredentialsValid() false when silo key is missing")
	}
	beforeSync := siloSyncCalls.Load()
	if err := app.SyncAllEnabled(context.Background(), 0, "scheduled"); err != nil {
		t.Fatalf("expected scheduled sync to pause cleanly with nil error, got %v", err)
	}
	if err := app.SyncAllEnabled(context.Background(), 0, "event"); err != nil {
		t.Fatalf("expected event sync to pause cleanly with nil error, got %v", err)
	}
	if siloSyncCalls.Load() != beforeSync {
		t.Fatalf("expected 0 Silo sync calls while required credentials invalid, got +%d", siloSyncCalls.Load()-beforeSync)
	}

	// 5. GET /api/state exposes credentials & credentials_checked_at.
	stRec := httptest.NewRecorder()
	mux.ServeHTTP(stRec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if stRec.Code != http.StatusOK {
		t.Fatalf("GET /api/state status=%d", stRec.Code)
	}
	var st StateResponse
	if err := json.Unmarshal(stRec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode /api/state failed: %v", err)
	}
	if len(st.Credentials) != 7 || st.CredentialsCheckedAt == "" || st.Credentials[1].Status != "not_configured" {
		t.Fatalf("unexpected /api/state credentials: checkedAt=%q creds=%+v", st.CredentialsCheckedAt, st.Credentials)
	}
}

func TestLiveCredentialValidationFromEnvOptional(t *testing.T) {
	if os.Getenv("NEXUS_LIVE_CRED_TEST") != "1" {
		t.Skip("set NEXUS_LIVE_CRED_TEST=1 to run live credential validation")
	}
	mdbKey := strings.TrimSpace(os.Getenv("MDBLIST_API_KEY"))
	siloURL := strings.TrimRight(strings.TrimSpace(os.Getenv("SILO_URL")), "/")
	siloKey := strings.TrimSpace(os.Getenv("SILO_KEY"))
	tmdbKey := strings.TrimSpace(os.Getenv("TMDB_API_KEY"))
	if mdbKey == "" || siloURL == "" || siloKey == "" || tmdbKey == "" {
		t.Fatalf("missing required env vars for live credential validation")
	}

	tmpDir := t.TempDir()
	app := &App{
		statePath:             filepath.Join(tmpDir, "state.json"),
		logPath:               filepath.Join(tmpDir, "sync.log"),
		httpCli:               &http.Client{Timeout: 10 * time.Second},
		siloCli:               &http.Client{Timeout: 10 * time.Second},
		logger:                hclog.NewNullLogger(),
		seenEvents:            make(map[string]time.Time),
		jobQueue:              make(chan JobRequest, 4),
		metaSyncing:           true,
		tmdbTextlessCache:     make(map[string]tmdbTextlessEntry),
		tmdbGenreCache:        make(map[string]tmdbGenreCacheEntry),
		tmdbTitlePostersCache: make(map[string]tmdbTitlePostersEntry),
		discoverPosterCache:   make(map[int][]string),
		state: PluginState{
			MDBListAPIKey: mdbKey,
			SiloAPIKey:    siloKey,
			TMDBAPIKey:    tmdbKey,
			SiloBaseURL:   siloURL,
			Rules:         make(map[int]*ListSyncRule),
		},
	}

	mux := app.buildHTTPMux()
	valRec := httptest.NewRecorder()
	mux.ServeHTTP(valRec, httptest.NewRequest(http.MethodPost, "/api/credentials/validate", nil))
	if valRec.Code != http.StatusOK {
		t.Fatalf("live POST /api/credentials/validate failed: status=%d", valRec.Code)
	}
	var payload struct {
		OK            bool               `json:"ok"`
		Credentials   []CredentialStatus `json:"credentials"`
		RequiredValid bool               `json:"required_valid"`
		TMDBValid     bool               `json:"tmdb_valid"`
	}
	if err := json.Unmarshal(valRec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode live payload failed: %v", err)
	}
	if !payload.OK || !payload.RequiredValid || !payload.TMDBValid {
		t.Fatalf("expected all live credentials valid, got %+v", payload)
	}
	for _, c := range payload.Credentials {
		if c.Status != CredentialStatusValid || !c.Valid || !c.Configured {
			t.Fatalf("expected %s valid, got %+v", c.ID, c)
		}
		t.Logf("live credential %s: status=%s tier=%s", c.ID, c.Status, c.Tier)
	}

	// Confirm invalid TMDB key reports invalid without leaking secret.
	app.mu.Lock()
	app.state.TMDBAPIKey = "invalid_dummy_tmdb_key"
	app.mu.Unlock()
	creds, _ := app.ValidateAllCredentials(context.Background())
	if creds[2].Status != CredentialStatusInvalid || creds[2].Valid {
		t.Fatalf("expected invalid TMDB key to report invalid, got %+v", creds[2])
	}
	if strings.Contains(creds[2].ErrorDetail, "invalid_dummy_tmdb_key") {
		t.Fatalf("error detail leaked secret")
	}
}
