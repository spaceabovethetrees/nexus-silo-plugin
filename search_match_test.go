package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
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
		case r.URL.Path == "/lists/curated":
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

	// Free tier caps uncached discover poster fetch at 6.
	freeRes, err := freeApp.DiscoverMDBList(context.Background(), "top", "")
	if err != nil {
		t.Fatalf("free discover failed: %v", err)
	}
	if len(freeRes) != 35 || posterCalls.Load() != 6 {
		t.Fatalf("expected free discover to return 35 items with 6 poster fetches, got %d items and %d fetches", len(freeRes), posterCalls.Load())
	}

	// Supporter tier enriches up to 30 uncached discover items.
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
			if r.URL.Query().Get("limit") != "200" {
				t.Errorf("expected limit=200 on /lists/top, got %q", r.URL.Query().Get("limit"))
			}
			_, _ = w.Write([]byte(`[
				{"id":901,"name":"Top Classics","user_name":"curator1","description":"All time 250 greats","likes":500,"items":250},
				{"id":902,"name":"Empty Top","user_name":"curator2","description":"Nothing here yet","likes":10,"items":5},
				{"id":903,"name":"Flaky Top","user_name":"curator3","description":"Transient failure list","likes":5,"items":5}
			]`))
		case "/lists/curated":
			curatedCalls.Add(1)
			if r.URL.Query().Get("limit") != "200" {
				t.Errorf("expected limit=200 on /lists/curated, got %q", r.URL.Query().Get("limit"))
			}
			_, _ = w.Write([]byte(`[
				{"id":904,"name":"Curated Gems","user_name":"staff","description":"Best cinema picks","likes":800,"items":50}
			]`))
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
	if err != nil || len(topAll) != 3 {
		t.Fatalf("expected 3 top items, got err=%v len=%d", err, len(topAll))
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
			case "collection":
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

	// Adding single-media Official List assigns deterministic negative ID, movie-scoped libs, and splits items in fetchMDBListItemsForMeta.
	addedID, err := app.AddOfficialList(context.Background(), offMovies[0].MDBListMeta, "movie")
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
	if rule == nil || len(rule.LibraryIDs) != 1 || rule.LibraryIDs[0] != "lib-mov" {
		t.Fatalf("expected movie-scoped official list to select lib-mov library, got rule=%+v", rule)
	}

	items, _, err := app.fetchMDBListItemsForMeta(context.Background(), addedMeta, 0)
	if err != nil || len(items) != 1 || items[0].MediaType != "movie" {
		t.Fatalf("expected only movie items when fetching movie-scoped official list, got err=%v items=%+v", err, items)
	}

	// Removing official list via UnlikeMDBList succeeds locally with 0 HTTP DELETE /like calls.
	if err := app.UnlikeMDBList(context.Background(), addedID); err != nil {
		t.Fatalf("UnlikeMDBList for official list failed: %v", err)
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

	// Curated with Show filter includes empty-mediatype "Top TV Series" and excludes "Best Thriller Films" & "Movies & Shows".
	curShows, err := app.DiscoverMDBListWithMedia(context.Background(), "curated", "", "show")
	if err != nil {
		t.Fatalf("curated show discover failed: %v", err)
	}
	if len(curShows) != 1 || curShows[0].ID != 3002 {
		t.Fatalf("expected only list 3002 ('Top TV Series') for curated+show, got %+v", curShows)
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
