package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/go-hclog"
)

func newTestAppForAutomate(t *testing.T) *App {
	t.Helper()
	tmpDir := t.TempDir()
	app := &App{
		statePath:             filepath.Join(tmpDir, "state.json"),
		logPath:               filepath.Join(tmpDir, "sync.log"),
		logDir:                filepath.Join(tmpDir, "logs"),
		mdblistBaseURL:        "https://mock.mdblist.local",
		tmdbBaseURL:           "https://mock.tmdb.local/3",
		tmdbImgBase:           "https://image.tmdb.org/t/p",
		httpCli:               &http.Client{Timeout: 5 * time.Second},
		siloCli:               &http.Client{Timeout: 5 * time.Second},
		logger:                hclog.NewNullLogger(),
		seenEvents:            make(map[string]time.Time),
		jobQueue:              make(chan JobRequest, 16),
		schedWakeCh:           make(chan struct{}, 1),
		schedStopCh:           make(chan struct{}),
		metaSyncing:           true,
		tmdbTextlessCache:     make(map[string]tmdbTextlessEntry),
		tmdbGenreCache:        make(map[string]tmdbGenreCacheEntry),
		tmdbTitlePostersCache: make(map[string]tmdbTitlePostersEntry),
		tmdbTVAirCache:        make(map[int]tmdbTVAirEntry),
		artworkImgCache:       make(map[string][]byte),
		discoverPosterCache:   make(map[int][]string),
		discoverPosterEmptyAt: make(map[int]time.Time),
		probedEmptyCount:      make(map[string]int),
		cacheEpoch:            1,
		state: PluginState{
			SiloBaseURL:                  "https://mock.silo.local",
			AutoSyncOnEvent:              boolPtr(true),
			ScheduleIntervalMinutes:      intPtr(DefaultScheduleIntervalMinutes),
			NextAutomateID:               1,
			AutomateOrderHistory:         make(map[int][]AutomateOrderEntry),
			AutomateUnavailableCooldowns: make(map[int]string),
			AutomateListExhausted:        make(map[int]bool),
			Rules:                        make(map[int]*ListSyncRule),
		},
	}
	return app
}

func TestInternalSchedulerPersistenceNextRunAndTakeoverLock(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.loadState()

	// Default interval is 60 minutes with a valid next_scheduled_sync_at.
	sc := app.SnapshotSchedulerInfo()
	if sc.IntervalMinutes != 60 || !sc.Enabled || sc.AutomateTakeover {
		t.Fatalf("unexpected default scheduler info: %+v", sc)
	}
	if _, err := time.Parse(time.RFC3339, sc.NextRunAt); err != nil {
		t.Fatalf("expected valid RFC3339 next_run_at, got %q: %v", sc.NextRunAt, err)
	}

	// Deterministic next-run math.
	baseNow := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if got := computeNextRunAt(baseNow, 120); got != "2026-12-02T12:00:00Z" {
		t.Fatalf("expected 2026-12-02T12:00:00Z, got %q", got)
	}
	if got := computeNextRunAt(baseNow, 0); got != "" {
		t.Fatalf("expected empty next_run_at for manual interval, got %q", got)
	}

	mux := app.buildHTTPMux()

	// Unsupported interval returns 400.
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, httptest.NewRequest(http.MethodPost, "/api/schedule", strings.NewReader(`{"interval_minutes":15}`)))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported interval 15, got %d", badRec.Code)
	}

	// Supported interval 180 updates state & persists across reload.
	okRec := httptest.NewRecorder()
	mux.ServeHTTP(okRec, httptest.NewRequest(http.MethodPost, "/api/schedule", strings.NewReader(`{"interval_minutes":180}`)))
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for interval 180, got %d body=%s", okRec.Code, okRec.Body.String())
	}

	// Set to 0 (Manual only) and verify it persists as 0 instead of reverting to 60.
	manRec := httptest.NewRecorder()
	mux.ServeHTTP(manRec, httptest.NewRequest(http.MethodPost, "/api/schedule", strings.NewReader(`{"interval_minutes":0}`)))
	if manRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for interval 0, got %d", manRec.Code)
	}

	appReloaded := newTestAppForAutomate(t)
	appReloaded.statePath = app.statePath
	appReloaded.loadState()
	scReloaded := appReloaded.SnapshotSchedulerInfo()
	if scReloaded.IntervalMinutes != 0 || scReloaded.Enabled || scReloaded.NextRunAt != "" {
		t.Fatalf("expected manual interval=0 persisted after reload, got %+v", scReloaded)
	}

	// Enable Automate on list 100 (Pending setup -> NO takeover lock yet).
	pendRec := httptest.NewRecorder()
	mux.ServeHTTP(pendRec, httptest.NewRequest(http.MethodPut, "/api/rules", strings.NewReader(`{"list_id":100,"automate_enabled":true}`)))
	if pendRec.Code != http.StatusNoContent {
		t.Fatalf("PUT /api/rules failed: %d %s", pendRec.Code, pendRec.Body.String())
	}
	if app.isAutomateTakeoverActive() {
		t.Fatal("expected AutomateTakeover=false while list is still Pending setup")
	}

	// Configure list 100 via PUT /api/automate/rule -> Scheduler remains decoupled (AutomateTakeover stays false).
	confRec := httptest.NewRecorder()
	mux.ServeHTTP(confRec, httptest.NewRequest(http.MethodPut, "/api/automate/rule", strings.NewReader(`{"list_id":100,"automate_enabled":true,"automate_daily_limit":5}`)))
	if confRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/automate/rule failed: %d %s", confRec.Code, confRec.Body.String())
	}
	if app.isAutomateTakeoverActive() {
		t.Fatal("expected AutomateTakeover=false because Collection Sync and Automate Pacer are decoupled")
	}

	// Scheduler remains adjustable (200 OK) even while Automate lists are active.
	lockRec := httptest.NewRecorder()
	mux.ServeHTTP(lockRec, httptest.NewRequest(http.MethodPost, "/api/schedule", strings.NewReader(`{"interval_minutes":60}`)))
	if lockRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on POST /api/schedule when decoupled from Automate, got %d", lockRec.Code)
	}

	// Turn Automate off.
	offRec := httptest.NewRecorder()
	mux.ServeHTTP(offRec, httptest.NewRequest(http.MethodPut, "/api/rules", strings.NewReader(`{"list_id":100,"automate_enabled":false}`)))
	if offRec.Code != http.StatusNoContent {
		t.Fatalf("PUT /api/rules off failed: %d", offRec.Code)
	}
	if app.isAutomateTakeoverActive() {
		t.Fatal("expected AutomateTakeover=false after disabling all Automate lists")
	}
}

func TestAutomateTenListCapAndPermanentMonotonicID(t *testing.T) {
	app := newTestAppForAutomate(t)
	mux := app.buildHTTPMux()

	// Enable 15 lists: IDs 1..15 assigned monotonically.
	for i := 1; i <= 15; i++ {
		payload := jsonMustMarshal(t, map[string]any{
			"list_id":          1000 + i,
			"automate_enabled": true,
		})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/rules", strings.NewReader(payload)))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("enable list %d failed: status=%d body=%s", 1000+i, rec.Code, rec.Body.String())
		}
		app.mu.RLock()
		gotID := app.state.Rules[1000+i].AutomateID
		app.mu.RUnlock()
		if gotID != i {
			t.Fatalf("expected AutomateID %d for list %d, got %d", i, 1000+i, gotID)
		}
	}

	// 16th list must be rejected by hard 15-list cap.
	rec16 := httptest.NewRecorder()
	mux.ServeHTTP(rec16, httptest.NewRequest(http.MethodPut, "/api/rules", strings.NewReader(`{"list_id":1016,"automate_enabled":true}`)))
	if rec16.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when exceeding 15 Automate lists, got %d", rec16.Code)
	}

	// Configure list 1002 with custom Automate settings (daily limit 12 clamps to 10).
	cfgRec := httptest.NewRecorder()
	mux.ServeHTTP(cfgRec, httptest.NewRequest(http.MethodPut, "/api/automate/rule", strings.NewReader(`{"list_id":1002,"automate_enabled":true,"automate_quality_profile_id":7,"automate_root_folder":"/movies","automate_daily_limit":12,"automate_delete_watched":true}`)))
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("configure list 1002 failed: %d", cfgRec.Code)
	}

	// Disable Automate on list 1002 -> frees 1 slot; permanent ID #2 and settings remain preserved.
	offRec := httptest.NewRecorder()
	mux.ServeHTTP(offRec, httptest.NewRequest(http.MethodPut, "/api/rules", strings.NewReader(`{"list_id":1002,"automate_enabled":false,"custom_title":"My Sci-Fi"}`)))
	if offRec.Code != http.StatusNoContent {
		t.Fatalf("disable list 1002 failed: %d", offRec.Code)
	}

	// Now 16th list succeeds and receives monotonic AutomateID #16 (never reusing #2).
	rec16OK := httptest.NewRecorder()
	mux.ServeHTTP(rec16OK, httptest.NewRequest(http.MethodPut, "/api/rules", strings.NewReader(`{"list_id":1016,"automate_enabled":true}`)))
	if rec16OK.Code != http.StatusNoContent {
		t.Fatalf("expected 16th list to succeed after freeing slot, got %d %s", rec16OK.Code, rec16OK.Body.String())
	}

	app.mu.RLock()
	id1016 := app.state.Rules[1016].AutomateID
	r1002 := *app.state.Rules[1002]
	nextID := app.state.NextAutomateID
	app.mu.RUnlock()

	if id1016 != 16 || nextID != 17 {
		t.Fatalf("expected monotonic AutomateID=16 and NextAutomateID=17, got id=%d next=%d", id1016, nextID)
	}
	if r1002.AutomateID != 2 || !r1002.AutomateConfigured || r1002.AutomateQualityProfileID != 7 || r1002.AutomateRootFolder != "/movies" || r1002.AutomateDailyLimit != 10 || !r1002.AutomateDeleteWatched {
		t.Fatalf("expected list 1002 permanent ID and rules preserved when disabled, got %+v", r1002)
	}

	// Free slot on 1001 and re-enable 1002 -> keeps AutomateID=2 and AutomateConfigured=true immediately.
	mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPut, "/api/rules", strings.NewReader(`{"list_id":1001,"automate_enabled":false}`)))
	reOnRec := httptest.NewRecorder()
	mux.ServeHTTP(reOnRec, httptest.NewRequest(http.MethodPut, "/api/rules", strings.NewReader(`{"list_id":1002,"automate_enabled":true}`)))
	if reOnRec.Code != http.StatusNoContent {
		t.Fatalf("re-enable 1002 failed: %d", reOnRec.Code)
	}
	app.mu.RLock()
	r1002Re := *app.state.Rules[1002]
	app.mu.RUnlock()
	if r1002Re.AutomateID != 2 || !r1002Re.AutomateConfigured || r1002Re.AutomateQualityProfileID != 7 {
		t.Fatalf("expected list 1002 to retain AutomateID=2 and configured settings on re-enable, got %+v", r1002Re)
	}
}

func TestAutomatePendingSetupSkippedAndDryRunCycle(t *testing.T) {
	var mu sync.Mutex
	var nonGetCalls []string
	var getCalls []string

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if r.Method != http.MethodGet {
			nonGetCalls = append(nonGetCalls, r.Method+" "+r.URL.Path)
		} else {
			getCalls = append(getCalls, r.URL.Path)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v3/movie":
			_, _ = w.Write([]byte(`[{"id":1,"tmdbId":999,"monitored":true}]`))
		case r.URL.Path == "/api/v3/movie/lookup/tmdb":
			_, _ = w.Write([]byte(`{"title":"Lookup Movie","year":2024,"tmdbId":550,"status":"released","titleSlug":"lookup-movie-550","images":[]}`))
		case strings.HasPrefix(r.URL.Path, "/lists/201/items"):
			_, _ = w.Write([]byte(`{"movies":[{"id":550,"title":"Fight Club","release_year":1999,"ids":{"tmdb":550}}],"shows":[],"pagination":{"has_more":false}}`))
		case r.URL.Path == "/api/v2/admin/catalog/items":
			_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	})

	app := newTestAppForAutomate(t)
	app.pluginVersionOverride = "1.4.0-beta.4"
	app.httpCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}
	app.siloCli = app.httpCli
	app.mu.Lock()
	app.state.DebugLogging = true
	app.state.DebugAndSimulate = true
	app.state.MDBListAPIKey = "mdb-key-test"
	app.state.SiloAPIKey = "silo-key-test"
	app.state.AutomateDryRun = boolPtr(true)
	app.state.CachedLists = []MDBListMeta{{ID: 201, Name: "Pending List", Category: "own"}}
	app.state.Radarr = ArrServerConfig{
		Enabled:                 true,
		URL:                     "http://radarr.mock.local",
		APIKey:                  "radarr-secret-xyz",
		DefaultQualityProfileID: 4,
		DefaultRootFolder:       "/movies",
	}
	app.state.Rules[201] = &ListSyncRule{
		ListID:             201,
		AutomateID:         1,
		AutomateEnabled:    true,
		AutomateConfigured: false, // Pending setup!
	}
	app.mu.Unlock()

	// Unconfigured list MUST NOT trigger Arr calls or execute Automate processing.
	sumPend, err := app.RunAutomateCycle(context.Background(), "test_pending")
	if err != nil {
		t.Fatalf("unexpected error on pending-only cycle: %v", err)
	}
	if sumPend.TotalOrdered != 0 || len(sumPend.ListResults) != 0 {
		t.Fatalf("expected 0 processed lists while Pending setup, got %+v", sumPend)
	}
	mu.Lock()
	callsAfterPending := len(getCalls)
	mu.Unlock()
	if callsAfterPending != 0 {
		t.Fatalf("expected 0 Arr calls when only Pending setup list exists, got %d", callsAfterPending)
	}

	// Activate list 201 via PUT /api/automate/rule -> Dry Run executes strictly GET-only calls.
	mux := app.buildHTTPMux()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/automate/rule", strings.NewReader(`{"list_id":201,"automate_enabled":true,"automate_daily_limit":4}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/automate/rule failed: %d", rec.Code)
	}

	sumDry, err := app.RunAutomateCycle(context.Background(), "test_active")
	if err != nil {
		t.Fatalf("RunAutomateCycle failed: %v", err)
	}
	if !sumDry.DryRun || sumDry.TotalOrdered != 1 {
		t.Fatalf("expected DryRun=true and TotalOrdered=1, got %+v", sumDry)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(nonGetCalls) != 0 {
		t.Fatalf("forbidden non-GET requests sent during Dry Run: %v", nonGetCalls)
	}
	if len(getCalls) == 0 {
		t.Fatal("expected read-only GET calls when active configured list runs")
	}
}

func TestNormalizeArrURLAndReadOnlyProbeAndSecretRedaction(t *testing.T) {
	urlCases := []struct {
		in   string
		want string
	}{
		{"http://localhost:7878/", "http://localhost:7878"},
		{"http://localhost:7878/movies", "http://localhost:7878"},
		{"http://localhost:7878/movies/", "http://localhost:7878"},
		{"http://localhost:8989/series", "http://localhost:8989"},
		{"http://localhost:8989/series/breaking-bad", "http://localhost:8989"},
		{"https://media.example.com/radarr/movies", "https://media.example.com/radarr"},
		{"https://media.example.com/sonarr/settings/general", "https://media.example.com/sonarr"},
		{"https://media.example.com/radarr/system/status", "https://media.example.com/radarr"},
		{"https://media.example.com/sonarr/activity/queue", "https://media.example.com/sonarr"},
		{"https://media.example.com/radarr/", "https://media.example.com/radarr"},
		{"https://media.example.com/sonarr", "https://media.example.com/sonarr"},
	}
	for _, tc := range urlCases {
		if got := NormalizeArrURL(tc.in); got != tc.want {
			t.Errorf("NormalizeArrURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	var mu sync.Mutex
	var radarrMethods []string
	var sonarrMethods []string

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		radarrMethods = append(radarrMethods, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.Header.Get("X-Api-Key") != "radarr-test-key-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/radarr/api/v3/system/status":
			_, _ = w.Write([]byte(`{"appName":"Radarr","version":"5.14.0.9383"}`))
		case "/radarr/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"id":1,"path":"/movies","freeSpace":100000}]`))
		case "/radarr/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":4,"name":"HD-1080p"},{"id":5,"name":"Ultra-HD"}]`))
		case "/radarr/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":1,"label":"nexus-automate"}]`))
		case "/radarr/api/v3/movie":
			_, _ = w.Write([]byte(`[{"id":10},{"id":11},{"id":12}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	sonarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sonarrMethods = append(sonarrMethods, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.Header.Get("X-Api-Key") != "sonarr-test-key-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/system/status":
			_, _ = w.Write([]byte(`{"appName":"Sonarr","version":"4.0.11.2680"}`))
		case "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"id":2,"path":"/tv","freeSpace":200000}]`))
		case "/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":6,"name":"WEB-1080p"}]`))
		case "/api/v3/tag":
			_, _ = w.Write([]byte(`[]`))
		case "/api/v3/series":
			_, _ = w.Write([]byte(`[{"id":20},{"id":21}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	const radarrBase = "https://radarr.mock.local"
	const sonarrBase = "https://sonarr.mock.local"
	app := newTestAppForAutomate(t)
	app.httpCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if r.URL.Host == "radarr.mock.local" {
				radarrHandler.ServeHTTP(rec, r)
			} else {
				sonarrHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.mu.Lock()
	app.state.DebugLogging = true
	app.mu.Unlock()
	mux := app.buildHTTPMux()

	// Save config with browser UI subpath URLs; verify normalization & masked key preservation.
	cfgPayload := jsonMustMarshal(t, map[string]any{
		"radarr": map[string]any{
			"enabled": true,
			"url":     radarrBase + "/radarr/movies/",
			"api_key": "radarr-test-key-secret",
		},
		"sonarr": map[string]any{
			"enabled": true,
			"url":     sonarrBase + "/series/",
			"api_key": "sonarr-test-key-secret",
		},
	})
	cfgRec := httptest.NewRecorder()
	mux.ServeHTTP(cfgRec, httptest.NewRequest(http.MethodPut, "/api/automate/config", strings.NewReader(cfgPayload)))
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/automate/config failed: %d %s", cfgRec.Code, cfgRec.Body.String())
	}
	if strings.Contains(cfgRec.Body.String(), "radarr-test-key-secret") || strings.Contains(cfgRec.Body.String(), "sonarr-test-key-secret") {
		t.Fatal("API response leaked raw Radarr/Sonarr API key")
	}

	// Test Radarr connection using saved key (empty api_key in request body).
	rTestRec := httptest.NewRecorder()
	mux.ServeHTTP(rTestRec, httptest.NewRequest(http.MethodPost, "/api/automate/radarr/test", strings.NewReader(`{}`)))
	if rTestRec.Code != http.StatusOK {
		t.Fatalf("POST /api/automate/radarr/test failed: %d %s", rTestRec.Code, rTestRec.Body.String())
	}
	var rResp struct {
		OK            bool                  `json:"ok"`
		NormalizedURL string                `json:"normalized_url"`
		Probe         *ArrServerProbeResult `json:"probe"`
	}
	if err := json.Unmarshal(rTestRec.Body.Bytes(), &rResp); err != nil {
		t.Fatalf("decode radarr test response: %v", err)
	}
	if !rResp.OK || rResp.Probe == nil || !rResp.Probe.Connected || rResp.Probe.IndexedCount != 3 || !rResp.Probe.HasNexusTag || len(rResp.Probe.QualityProfiles) != 2 || len(rResp.Probe.RootFolders) != 1 {
		t.Fatalf("unexpected radarr probe: %+v", rResp)
	}
	if rResp.NormalizedURL != radarrBase+"/radarr" {
		t.Fatalf("expected normalized URL preserving /radarr, got %q", rResp.NormalizedURL)
	}

	// Test Sonarr connection.
	sTestRec := httptest.NewRecorder()
	mux.ServeHTTP(sTestRec, httptest.NewRequest(http.MethodPost, "/api/automate/sonarr/test", strings.NewReader(`{}`)))
	if sTestRec.Code != http.StatusOK {
		t.Fatalf("POST /api/automate/sonarr/test failed: %d %s", sTestRec.Code, sTestRec.Body.String())
	}
	var sResp struct {
		OK    bool                  `json:"ok"`
		Probe *ArrServerProbeResult `json:"probe"`
	}
	if err := json.Unmarshal(sTestRec.Body.Bytes(), &sResp); err != nil {
		t.Fatalf("decode sonarr test response: %v", err)
	}
	if !sResp.OK || sResp.Probe == nil || !sResp.Probe.Connected || sResp.Probe.IndexedCount != 2 || sResp.Probe.HasNexusTag {
		t.Fatalf("unexpected sonarr probe: %+v", sResp)
	}

	// Verify strictly GET-only requests to both servers.
	mu.Lock()
	allCalls := append(append([]string(nil), radarrMethods...), sonarrMethods...)
	mu.Unlock()
	if len(allCalls) != 13 {
		t.Fatalf("expected 7 Radarr GETs + 6 Sonarr GETs (13 total), got %d: %v", len(allCalls), allCalls)
	}
	for _, call := range allCalls {
		if !strings.HasPrefix(call, "GET ") {
			t.Fatalf("non-GET request issued to Arr server: %s", call)
		}
	}

	// Verify GET /api/state never leaks secrets and debug log redacts secrets while keeping versions/counts.
	stRec := httptest.NewRecorder()
	mux.ServeHTTP(stRec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if strings.Contains(stRec.Body.String(), "radarr-test-key-secret") || strings.Contains(stRec.Body.String(), "sonarr-test-key-secret") {
		t.Fatal("GET /api/state leaked Radarr/Sonarr API key")
	}

	app.writeLog("INFO", "AUTOMATE", "Diagnostic test radarr_api_key=radarr-test-key-secret", "key=sonarr-test-key-secret")
	dbg := app.BuildDebugDownloadLog()
	if strings.Contains(dbg, "radarr-test-key-secret") || strings.Contains(dbg, "sonarr-test-key-secret") {
		t.Fatal("BuildDebugDownloadLog leaked Radarr/Sonarr API key")
	}
	if !strings.Contains(dbg, "5.14.0.9383") || !strings.Contains(dbg, "4.0.11.2680") {
		t.Fatal("expected server versions preserved in debug download log")
	}
}

func TestManifestAndUIRemovedSiloScheduledTask(t *testing.T) {
	rawManifest, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	if strings.Contains(string(rawManifest), "scheduled_task.v1") {
		t.Fatal("manifest.json must not declare scheduled_task.v1")
	}
	for _, route := range []string{"/api/automate/config", "/api/automate/radarr/test", "/api/automate/sonarr/test", "/api/automate/rule", "/api/automate/run"} {
		if !strings.Contains(string(rawManifest), route) {
			t.Fatalf("manifest.json missing route %s", route)
		}
	}

	rawHTML, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("read ui/index.html: %v", err)
	}
	if strings.Contains(string(rawHTML), "lblKpiScheduler") || strings.Contains(string(rawHTML), "valKpiScheduler") {
		t.Fatal("ui/index.html still contains removed SCHEDULER KPI card")
	}
}

func TestLiveRadarrSonarrReadOnlyFromEnvOptional(t *testing.T) {
	if os.Getenv("NEXUS_LIVE_ARR_TEST") != "1" {
		t.Skip("set NEXUS_LIVE_ARR_TEST=1 to run strictly read-only Radarr/Sonarr verification")
	}
	radURL := strings.TrimSpace(os.Getenv("RADARR_URL"))
	radKey := strings.TrimSpace(os.Getenv("RADARR_API_KEY"))
	sonURL := strings.TrimSpace(os.Getenv("SONARR_URL"))
	sonKey := strings.TrimSpace(os.Getenv("SONARR_API_KEY"))
	if radURL == "" || radKey == "" || sonURL == "" || sonKey == "" {
		t.Fatal("RADARR_URL, RADARR_API_KEY, SONARR_URL, and SONARR_API_KEY must be set")
	}

	app := newTestAppForAutomate(t)
	app.httpCli = &http.Client{Timeout: 25 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	radProbe, err := app.ProbeArrServer(ctx, "radarr", ArrServerConfig{
		Enabled:          true,
		URL:              radURL,
		AllowInsecureSSL: true,
		APIKey:           radKey,
	})
	if err != nil || radProbe == nil || !radProbe.Connected {
		t.Fatalf("live Radarr read-only probe failed: err=%v probe=%+v", err, radProbe)
	}
	t.Logf("Radarr: version=%s movies=%d profiles=%d root_folders=%d has_nexus_tag=%v",
		radProbe.Version, radProbe.IndexedCount, len(radProbe.QualityProfiles), len(radProbe.RootFolders), radProbe.HasNexusTag)

	sonProbe, err := app.ProbeArrServer(ctx, "sonarr", ArrServerConfig{
		Enabled:          true,
		URL:              sonURL,
		AllowInsecureSSL: true,
		APIKey:           sonKey,
	})
	if err != nil || sonProbe == nil || !sonProbe.Connected {
		t.Fatalf("live Sonarr read-only probe failed: err=%v probe=%+v", err, sonProbe)
	}
	t.Logf("Sonarr: version=%s series=%d profiles=%d root_folders=%d has_nexus_tag=%v",
		sonProbe.Version, sonProbe.IndexedCount, len(sonProbe.QualityProfiles), len(sonProbe.RootFolders), sonProbe.HasNexusTag)
}

func TestAutomateBuildChannelDetectionAndDryRunDefault(t *testing.T) {
	if !isPrereleaseVersion("1.4.0-beta.4") || !isPrereleaseVersion("1.4.0-dev") {
		t.Fatal("expected -beta and -dev versions to detect as prerelease")
	}
	if isPrereleaseVersion("1.4.0") || isPrereleaseVersion("2.0.1") {
		t.Fatal("expected stable versions not to detect as prerelease")
	}

	// 1. Pre-release (-beta.4): DebugAndSimulate defaults to false, so effective AutomateDryRun=false until enabled.
	betaApp := newTestAppForAutomate(t)
	betaApp.pluginVersionOverride = "1.4.0-beta.4"
	betaApp.loadState()
	if !betaApp.isPrereleaseBuild() || betaApp.isDebugSimulateEnabled() || betaApp.isAutomateDryRun() {
		t.Fatalf("expected beta build prerelease=true, debug_and_simulate=false, effective dry=false by default, got pre=%v sim=%v dry=%v", betaApp.isPrereleaseBuild(), betaApp.isDebugSimulateEnabled(), betaApp.isAutomateDryRun())
	}

	betaMux := betaApp.buildHTTPMux()
	// Enable DebugAndSimulate -> stored beta AutomateDryRun=true immediately becomes effective.
	enSimRec := httptest.NewRecorder()
	betaMux.ServeHTTP(enSimRec, httptest.NewRequest(http.MethodPut, "/api/settings/general", strings.NewReader(`{"debug_and_simulate":true}`)))
	if enSimRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings/general failed: %d %s", enSimRec.Code, enSimRec.Body.String())
	}
	stRec := httptest.NewRecorder()
	betaMux.ServeHTTP(stRec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if stRec.Code != http.StatusOK {
		t.Fatalf("GET /api/state status=%d", stRec.Code)
	}
	var st StateResponse
	if err := json.Unmarshal(stRec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode /api/state: %v", err)
	}
	if !st.IsPrerelease || !st.DebugAndSimulate || !st.AutomateDryRun || !st.SonarrPaused {
		t.Fatalf("expected is_prerelease=true, debug_and_simulate=true, automate_dry_run=true, sonarr_paused=true, got %+v", st)
	}

	// Toggle AutomateDryRun OFF via PUT /api/automate/config.
	offRec := httptest.NewRecorder()
	betaMux.ServeHTTP(offRec, httptest.NewRequest(http.MethodPut, "/api/automate/config", strings.NewReader(`{"automate_dry_run":false}`)))
	if offRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/automate/config failed: %d %s", offRec.Code, offRec.Body.String())
	}
	if betaApp.isAutomateDryRun() {
		t.Fatal("expected automate_dry_run=false after toggling OFF on beta")
	}

	// Toggle back ON via PUT /api/settings.
	onRec := httptest.NewRecorder()
	betaMux.ServeHTTP(onRec, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"automate_dry_run":true}`)))
	if onRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings failed: %d", onRec.Code)
	}
	if !betaApp.isAutomateDryRun() {
		t.Fatal("expected automate_dry_run=true after toggling ON")
	}

	// 2. When DebugAndSimulate is toggled OFF (even on any build): effective automate_dry_run=false while raw state is preserved.
	mainApp := newTestAppForAutomate(t)
	mainApp.statePath = betaApp.statePath
	mainApp.pluginVersionOverride = "1.5.0"
	mainApp.loadState()
	mainMux := mainApp.buildHTTPMux()
	disRec := httptest.NewRecorder()
	mainMux.ServeHTTP(disRec, httptest.NewRequest(http.MethodPut, "/api/settings/general", strings.NewReader(`{"debug_and_simulate":false}`)))
	if disRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings/general failed: %d", disRec.Code)
	}
	if mainApp.isPrereleaseBuild() || mainApp.isAutomateDryRun() {
		t.Fatalf("expected main build prerelease=false and effective automate_dry_run=false when DebugAndSimulate=false, got pre=%v dry=%v", mainApp.isPrereleaseBuild(), mainApp.isAutomateDryRun())
	}
	mainStRec := httptest.NewRecorder()
	mainMux.ServeHTTP(mainStRec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	var mainSt StateResponse
	_ = json.Unmarshal(mainStRec.Body.Bytes(), &mainSt)
	if mainSt.IsPrerelease || mainSt.DebugAndSimulate || mainSt.AutomateDryRun {
		t.Fatalf("expected /api/state is_prerelease=false, debug_and_simulate=false, automate_dry_run=false, got %+v", mainSt)
	}
}

func TestAutomateCandidateFilteringSortingQuotaAndSonarrGate(t *testing.T) {
	var mu sync.Mutex
	var radarrRequests []string
	var sonarrRequests []string

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		radarrRequests = append(radarrRequests, r.Method+" "+r.URL.RequestURI())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/movie":
			// 102 is monitored=true, 103 is monitored=false (Unmonitored - MUST still be skipped!).
			_, _ = w.Write([]byte(`[
				{"id":1,"tmdbId":102,"title":"In Radarr Monitored","monitored":true},
				{"id":2,"tmdbId":103,"title":"In Radarr Unmonitored","monitored":false}
			]`))
		case "/api/v3/movie/lookup/tmdb":
			switch r.URL.Query().Get("tmdbId") {
			case "104":
				_, _ = w.Write([]byte(`{"title":"Candidate Alpha","year":2022,"tmdbId":104,"status":"released","titleSlug":"candidate-alpha-104","images":[]}`))
			case "105":
				_, _ = w.Write([]byte(`{"title":"Candidate Beta","year":2025,"tmdbId":105,"status":"released","titleSlug":"candidate-beta-105","images":[]}`))
			case "106":
				_, _ = w.Write([]byte(`{"title":"Candidate Gamma","year":2021,"tmdbId":106,"status":"released","titleSlug":"candidate-gamma-106","images":[]}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	sonarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sonarrRequests = append(sonarrRequests, r.Method+" "+r.URL.RequestURI())
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[]`))
	})

	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v2/admin/catalog/items" {
			if r.URL.Query().Get("type") == "movie" {
				// 101 is already in Silo catalog.
				_, _ = w.Write([]byte(`{"items":[{"content_id":"movie-tmdb-101","type":"movie","tmdb_id":"101"}],"page":{"has_more":false}}`))
				return
			}
			_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})

	mdbHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// List 301 has SortOrder=release_desc, mixed movies & TV shows:
		// - 101 (2026) -> in Silo (skip)
		// - 102 (2026) -> in Radarr monitored=true (skip)
		// - 103 (2026) -> in Radarr monitored=false (skip)
		// - 105 (2025) -> valid candidate #1 by release_desc!
		// - 104 (2022) -> valid candidate #2, should be skipped by quota (daily_limit=2, 1 already ordered <24h -> remaining=1)
		// - 106 (2021) -> valid candidate #3, skipped by quota
		// - Show 901   -> skipped by Sonarr beta pause gate!
		_, _ = w.Write([]byte(`{
			"movies": [
				{"id":104,"title":"Candidate Alpha","release_year":2022,"release_date":"2022-05-01","rank":1,"ids":{"tmdb":104}},
				{"id":101,"title":"Already In Silo","release_year":2026,"release_date":"2026-01-10","rank":2,"ids":{"tmdb":101}},
				{"id":106,"title":"Candidate Gamma","release_year":2021,"release_date":"2021-03-01","rank":3,"ids":{"tmdb":106}},
				{"id":102,"title":"In Radarr Monitored","release_year":2026,"release_date":"2026-01-12","rank":4,"ids":{"tmdb":102}},
				{"id":105,"title":"Candidate Beta","release_year":2025,"release_date":"2025-11-15","rank":5,"ids":{"tmdb":105}},
				{"id":103,"title":"In Radarr Unmonitored","release_year":2026,"release_date":"2026-01-15","rank":6,"ids":{"tmdb":103}}
			],
			"shows": [
				{"id":901,"title":"Paused TV Show","release_year":2025,"release_date":"2025-12-01","tvdb_id":9901,"ids":{"tmdb":901,"tvdb":9901}}
			],
			"pagination": {"has_more": false}
		}`))
	})

	app := newTestAppForAutomate(t)
	app.pluginVersionOverride = "1.4.0-beta.4"
	app.mdblistBaseURL = "https://mock.mdblist.local"
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Host {
			case "radarr.mock.local":
				radarrHandler.ServeHTTP(rec, r)
			case "sonarr.mock.local":
				sonarrHandler.ServeHTTP(rec, r)
			case "mock.silo.local":
				siloHandler.ServeHTTP(rec, r)
			default:
				mdbHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	app.mu.Lock()
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-secret-key"
	app.state.MDBListAPIKey = "mdb-secret-key"
	app.state.DebugLogging = true
	app.state.DebugAndSimulate = true
	app.state.AutomateDryRun = boolPtr(true)
	app.state.CachedLists = []MDBListMeta{{ID: 301, Name: "Top Mixed List", Category: "own"}}
	app.state.Radarr = ArrServerConfig{
		Enabled:                 true,
		URL:                     "http://radarr.mock.local",
		APIKey:                  "radarr-secret-key",
		DefaultQualityProfileID: 4,
		DefaultRootFolder:       "/movies",
	}
	app.state.Sonarr = ArrServerConfig{
		Enabled:                 true,
		URL:                     "http://sonarr.mock.local",
		APIKey:                  "sonarr-secret-key",
		DefaultQualityProfileID: 6,
		DefaultRootFolder:       "/tv",
	}
	app.state.Rules[301] = &ListSyncRule{
		ListID:             301,
		SortOrder:          SortOrderReleaseDesc,
		AutomateID:         1,
		AutomateEnabled:    true,
		AutomateConfigured: true,
		AutomateDailyLimit: 2,
	}
	now := time.Now().UTC()
	// 1 recent (<24h) order consumes 1 of 2 quota; 1 old (30h) order does NOT consume quota; 1 expired (50h) order gets pruned!
	app.state.AutomateOrderHistory = map[int][]AutomateOrderEntry{
		301: {
			{TMDBID: 777, Title: "Recent Order", OrderedAt: now.Add(-4 * time.Hour).Format(time.RFC3339)},
			{TMDBID: 778, Title: "Yesterday Order", OrderedAt: now.Add(-30 * time.Hour).Format(time.RFC3339)},
			{TMDBID: 779, Title: "Expired Order", OrderedAt: now.Add(-50 * time.Hour).Format(time.RFC3339)},
		},
	}
	app.mu.Unlock()

	mux := app.buildHTTPMux()
	runRec := httptest.NewRecorder()
	mux.ServeHTTP(runRec, httptest.NewRequest(http.MethodPost, "/api/automate/run", nil))
	if runRec.Code != http.StatusOK {
		t.Fatalf("POST /api/automate/run failed: %d %s", runRec.Code, runRec.Body.String())
	}

	var runResp struct {
		OK      bool               `json:"ok"`
		Summary AutomateRunSummary `json:"summary"`
	}
	if err := json.Unmarshal(runRec.Body.Bytes(), &runResp); err != nil {
		t.Fatalf("decode run response: %v", err)
	}
	sum := runResp.Summary
	if !runResp.OK || sum.Error != "" {
		t.Fatalf("expected ok=true without error, got %+v", runResp)
	}
	if !sum.DryRun || sum.Mode != "DRY RUN" || sum.TotalOrdered != 1 || len(sum.ListResults) != 1 {
		t.Fatalf("unexpected Dry Run summary: %+v", sum)
	}
	lr := sum.ListResults[0]
	if lr.OrderedCount != 1 || len(lr.OrderedTitles) != 1 || lr.OrderedTitles[0] != "Candidate Beta (2025)" {
		t.Fatalf("expected Candidate Beta (2025) selected first by release_desc, got %+v", lr)
	}
	if lr.SkippedInSilo != 1 || lr.SkippedInArr != 2 || lr.SkippedQuota != 0 || lr.SkippedSonarr != 1 {
		t.Fatalf("unexpected skip counts (expected immediate quota break with SkippedQuota=0): %+v", lr)
	}

	// Verify Dry Run made zero POSTs to Radarr, zero calls to Sonarr, and did NOT add to AutomateOrderHistory.
	mu.Lock()
	radReqs := append([]string(nil), radarrRequests...)
	sonReqs := append([]string(nil), sonarrRequests...)
	mu.Unlock()
	if len(sonReqs) != 0 {
		t.Fatalf("expected 0 Sonarr calls while automateSonarrExecutionEnabled=false, got %v", sonReqs)
	}
	foundLookup := false
	for _, rq := range radReqs {
		if !strings.HasPrefix(rq, "GET ") {
			t.Fatalf("Dry Run issued non-GET request to Radarr: %s", rq)
		}
		if rq == "GET /api/v3/movie/lookup/tmdb?tmdbId=105" {
			foundLookup = true
		}
	}
	if !foundLookup {
		t.Fatalf("expected GET /api/v3/movie/lookup/tmdb?tmdbId=105, got %v", radReqs)
	}

	app.mu.RLock()
	hist := append([]AutomateOrderEntry(nil), app.state.AutomateOrderHistory[301]...)
	app.mu.RUnlock()
	if len(hist) != 2 {
		t.Fatalf("expected Dry Run not to add quota entries and >48h entry pruned (2 remaining), got %+v", hist)
	}

	// Verify RunTracer logs contain SKIP for Sonarr and DRY_RUN + DebugVar payload with required fields.
	logs := app.readLogs()
	var sawSonarrSkip, sawDryRunAction, sawDebugPayload bool
	for _, entry := range logs {
		if entry.Step == "SKIP" && strings.Contains(entry.Message, "Sonarr series automation paused in beta") {
			sawSonarrSkip = true
		}
		if entry.Step == "DRY_RUN" && strings.Contains(entry.Message, "Candidate Beta (2025)") &&
			strings.Contains(entry.Details, "qualityProfileId=4") &&
			strings.Contains(entry.Details, "rootFolderPath=/movies") &&
			strings.Contains(entry.Details, "minimumAvailability=released") &&
			strings.Contains(entry.Details, "tag=nexus-automate") &&
			strings.Contains(entry.Details, "searchForMovie=true") {
			sawDryRunAction = true
		}
		if entry.Step == "VAR" && entry.Meta["var"] == "automate_dry_run_movie_payload" {
			sawDebugPayload = true
		}
	}
	if !sawSonarrSkip || !sawDryRunAction || !sawDebugPayload {
		t.Fatalf("missing expected RunTracer logs: skip=%v dryRun=%v debugPayload=%v", sawSonarrSkip, sawDryRunAction, sawDebugPayload)
	}
}

func TestAutomateLiveExecutionAndSchedulerIntegration(t *testing.T) {
	var mu sync.Mutex
	var createdTagLabel string
	var addedMovies []radarrAddMoviePayload
	var siloCollectionsChecked bool

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie/lookup/tmdb":
			id := r.URL.Query().Get("tmdbId")
			_, _ = w.Write([]byte(`{"title":"Movie ` + id + `","year":2024,"tmdbId":` + id + `,"status":"released","titleSlug":"movie-` + id + `","images":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":1,"label":"other"}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/tag":
			var body struct {
				Label string `json:"label"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			createdTagLabel = body.Label
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":42,"label":"` + body.Label + `"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/movie":
			var payload radarrAddMoviePayload
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			addedMovies = append(addedMovies, payload)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":99,"tmdbId":` + jsonMustMarshal(t, payload.TMDBID) + `,"title":"` + payload.Title + `","monitored":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/admin/tasks":
			_, _ = w.Write([]byte(`{"items":[]}`))
		case "/api/v2/admin/collections":
			mu.Lock()
			siloCollectionsChecked = true
			mu.Unlock()
			_, _ = w.Write([]byte(`{"items":[]}`))
		case "/api/v2/admin/catalog/items":
			_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	mdbHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/user" {
			_, _ = w.Write([]byte(`{"user_id":1,"username":"tester","patron_status":"active_patron","plan":"Standard"}`))
			return
		}
		_, _ = w.Write([]byte(`{
			"movies": [
				{"id":501,"title":"Live Movie One","release_year":2024,"ids":{"tmdb":501}},
				{"id":502,"title":"Live Movie Two","release_year":2024,"ids":{"tmdb":502}}
			],
			"shows": [],
			"pagination": {"has_more": false}
		}`))
	})

	app := newTestAppForAutomate(t)
	app.pluginVersionOverride = "1.4.0-beta.4"
	app.mdblistBaseURL = "https://mock.mdblist.local"
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Host {
			case "radarr.mock.local":
				radarrHandler.ServeHTTP(rec, r)
			case "mock.silo.local":
				siloHandler.ServeHTTP(rec, r)
			default:
				mdbHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	app.mu.Lock()
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-live-key"
	app.state.MDBListAPIKey = "mdb-live-key"
	app.state.DebugLogging = true
	app.state.AutomateDryRun = boolPtr(false) // LIVE execution!
	app.state.NextScheduledSyncAt = time.Now().UTC().Add(-1 * time.Minute).Format(time.RFC3339)
	app.state.CachedLists = []MDBListMeta{{ID: 401, Name: "Live Queue", Category: "own"}}
	app.state.LastRefreshAt = time.Now().UTC().Format(time.RFC3339)
	app.state.Radarr = ArrServerConfig{
		Enabled:                 true,
		URL:                     "http://radarr.mock.local",
		APIKey:                  "radarr-live-key",
		DefaultQualityProfileID: 4,
		DefaultRootFolder:       "/movies",
	}
	app.state.Rules[401] = &ListSyncRule{
		ListID:                   401,
		Enabled:                  false, // Collection sync off, Automate on -> scheduler still executes Automate!
		AutomateID:               1,
		AutomateEnabled:          true,
		AutomateConfigured:       true,
		AutomateQualityProfileID: 9,
		AutomateRootFolder:       "/movies-4k",
		AutomateDailyLimit:       1, // Cap at 1 per 24h!
	}
	app.mu.Unlock()

	_, _ = app.ValidateAllCredentials(context.Background())

	// Trigger scheduled Collection Sync + decoupled Automate cycle independently.
	if err := app.runScheduledTickIfDue(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("runScheduledTickIfDue failed: %v", err)
	}
	if _, err := app.RunAutomateCycle(context.Background(), "scheduled"); err != nil {
		t.Fatalf("RunAutomateCycle failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !siloCollectionsChecked {
		t.Fatal("expected SyncAllEnabled to run during scheduled tick")
	}
	if createdTagLabel != AutomateTagLabel {
		t.Fatalf("expected POST /api/v3/tag with label %q, got %q", AutomateTagLabel, createdTagLabel)
	}
	if len(addedMovies) != 1 {
		t.Fatalf("expected exactly 1 movie ordered due to daily limit=1, got %d: %+v", len(addedMovies), addedMovies)
	}
	m := addedMovies[0]
	if m.TMDBID != 501 || m.QualityProfileID != 9 || m.RootFolderPath != "/movies-4k" || !m.Monitored || m.MinimumAvailability != "released" || !m.AddOptions.SearchForMovie || len(m.Tags) != 1 || m.Tags[0] != 42 {
		t.Fatalf("unexpected POST /api/v3/movie payload: %+v", m)
	}

	app.mu.RLock()
	hist := app.state.AutomateOrderHistory[401]
	lastRun := app.state.LastAutomateRun
	app.mu.RUnlock()
	if len(hist) != 1 || hist[0].TMDBID != 501 {
		t.Fatalf("expected AutomateOrderHistory recorded for tmdb 501, got %+v", hist)
	}
	if lastRun == nil || lastRun.DryRun || lastRun.Mode != "LIVE" || lastRun.Trigger != "scheduled" || lastRun.TotalOrdered != 1 {
		t.Fatalf("unexpected LastAutomateRun: %+v", lastRun)
	}
}

func TestLiveAutomateReadOnlyFromEnvOptional(t *testing.T) {
	if os.Getenv("NEXUS_LIVE_ARR_TEST") != "1" {
		t.Skip("set NEXUS_LIVE_ARR_TEST=1 to run strictly read-only live Automate verification")
	}
	radURL := strings.TrimSpace(os.Getenv("RADARR_URL"))
	radKey := strings.TrimSpace(os.Getenv("RADARR_API_KEY"))
	siloURL := strings.TrimSpace(os.Getenv("SILO_URL"))
	siloKey := strings.TrimSpace(os.Getenv("SILO_KEY"))
	if radURL == "" || radKey == "" || siloURL == "" || siloKey == "" {
		t.Fatal("RADARR_URL, RADARR_API_KEY, SILO_URL, and SILO_KEY must be set")
	}

	// Enforce strictly GET-only transport at the HTTP layer so writes are impossible.
	baseTr := http.DefaultTransport
	getOnlyCli := &http.Client{
		Timeout: 25 * time.Second,
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodGet {
				t.Fatalf("SAFETY VIOLATION: non-GET method %s attempted on %s", r.Method, r.URL.Path)
			}
			return baseTr.RoundTrip(r)
		}),
	}

	app := newTestAppForAutomate(t)
	app.httpCli = getOnlyCli
	app.siloCli = getOnlyCli
	app.mu.Lock()
	app.state.SiloBaseURL = strings.TrimRight(siloURL, "/")
	app.state.SiloAPIKey = siloKey
	app.state.Radarr = ArrServerConfig{
		Enabled:          true,
		URL:              radURL,
		AllowInsecureSSL: true,
		APIKey:           radKey,
	}
	app.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	radIdx, err := app.fetchRadarrMovieIndex(ctx, nil, app.state.Radarr)
	if err != nil {
		t.Fatalf("fetchRadarrMovieIndex failed: %v", err)
	}
	siloIdx, err := app.buildSiloMovieTMDBIndex(ctx, nil)
	if err != nil {
		t.Fatalf("buildSiloMovieTMDBIndex failed: %v", err)
	}
	lookup, err := app.lookupRadarrMovieByTMDB(ctx, nil, app.state.Radarr, 550)
	if err != nil {
		t.Fatalf("lookupRadarrMovieByTMDB(550) failed: %v", err)
	}
	t.Logf("Live GET-only Automate check OK: radarr_movies=%d silo_movies=%d lookup_tmdb_550=%q (%d)",
		len(radIdx), len(siloIdx), lookup.Title, lookup.Year)

	if mdbKey := strings.TrimSpace(os.Getenv("MDBLIST_API_KEY")); mdbKey != "" {
		app.mdblistBaseURL = mdblistBase
		app.mu.Lock()
		app.state.MDBListAPIKey = mdbKey
		app.state.DebugAndSimulate = true
		app.state.AutomateDryRun = boolPtr(true)
		app.mu.Unlock()
		if err := app.RefreshUserAndLists(ctx); err != nil {
			t.Fatalf("live RefreshUserAndLists failed: %s", sanitizeCredentialError(err.Error(), mdbKey))
		}
		var targetList MDBListMeta
		for _, cl := range app.state.CachedLists {
			if cl.Items > 0 {
				targetList = cl
				break
			}
		}
		if targetList.ID == 0 && len(app.state.CachedLists) > 0 {
			targetList = app.state.CachedLists[0]
		}
		if targetList.ID != 0 {
			probe, pErr := app.ProbeArrServer(ctx, "radarr", app.state.Radarr)
			if pErr != nil {
				t.Fatalf("live ProbeArrServer failed: %v", pErr)
			}
			if probe != nil && len(probe.QualityProfiles) > 0 && len(probe.RootFolders) > 0 {
				app.mu.Lock()
				app.state.Radarr.DefaultQualityProfileID = probe.QualityProfiles[0].ID
				app.state.Radarr.DefaultRootFolder = probe.RootFolders[0].Path
				app.state.Rules[targetList.ID] = &ListSyncRule{
					ListID:             targetList.ID,
					SortOrder:          SortOrderMDBListDefault,
					AutomateID:         1,
					AutomateEnabled:    true,
					AutomateConfigured: true,
					AutomateDailyLimit: 2,
				}
				app.mu.Unlock()
				sum, runErr := app.RunAutomateCycle(ctx, "live_readonly_verify")
				if runErr != nil {
					t.Fatalf("live GET-only RunAutomateCycle dry run failed: %v", runErr)
				}
				t.Logf("Live GET-only Dry Run candidate evaluation OK: list_id=%d mode=%s ordered=%d skipped=%d lists=%d",
					targetList.ID, sum.Mode, sum.TotalOrdered, sum.TotalSkipped, len(sum.ListResults))
			}
		}
	}
}

func TestAutomateAutoProbeOnGetStateWithoutTestConnection(t *testing.T) {
	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/system/status":
			_, _ = w.Write([]byte(`{"appName":"Radarr","version":"5.15.0"}`))
		case "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"id":1,"path":"/media/movies","freeSpace":500000}]`))
		case "/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":7,"name":"[DOWNLOAD] +"},{"id":4,"name":"HD-1080p"}]`))
		case "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":1,"label":"nexus-automate"}]`))
		case "/api/v3/movie":
			_, _ = w.Write([]byte(`[{"id":1}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	sonarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/system/status":
			_, _ = w.Write([]byte(`{"appName":"Sonarr","version":"4.0.12"}`))
		case "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"id":2,"path":"/media/tv","freeSpace":400000}]`))
		case "/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":9,"name":"TV-1080p"}]`))
		case "/api/v3/tag":
			_, _ = w.Write([]byte(`[]`))
		case "/api/v3/series":
			_, _ = w.Write([]byte(`[{"id":1}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	app := newTestAppForAutomate(t)
	app.httpCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if r.URL.Host == "radarr.mock.local" {
				radarrHandler.ServeHTTP(rec, r)
			} else {
				sonarrHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.mu.Lock()
	app.state.Radarr = ArrServerConfig{
		Enabled:                 true,
		URL:                     "http://radarr.mock.local",
		APIKey:                  "rad-auto-key",
		DefaultQualityProfileID: 7,
		DefaultRootFolder:       "/media/movies",
	}
	app.state.Sonarr = ArrServerConfig{
		Enabled:                 true,
		URL:                     "http://sonarr.mock.local",
		APIKey:                  "son-auto-key",
		DefaultQualityProfileID: 9,
		DefaultRootFolder:       "/media/tv",
	}
	app.mu.Unlock()
	app.loadState()

	mux := app.buildHTTPMux()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state failed: %d", rec.Code)
	}
	var st StateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode /api/state: %v", err)
	}
	if st.Radarr.Probe == nil || !st.Radarr.Probe.Connected || len(st.Radarr.Probe.QualityProfiles) != 2 || st.Radarr.Probe.QualityProfiles[0].Name != "[DOWNLOAD] +" {
		t.Fatalf("expected Radarr probe auto-resolved on /api/state without clicking Test Connection, got %+v", st.Radarr.Probe)
	}
	if len(st.Radarr.Probe.RootFolders) != 1 || st.Radarr.Probe.RootFolders[0].Path != "/media/movies" {
		t.Fatalf("expected Radarr root folder /media/movies, got %+v", st.Radarr.Probe.RootFolders)
	}
	if st.Sonarr.Probe == nil || !st.Sonarr.Probe.Connected || len(st.Sonarr.Probe.QualityProfiles) != 1 || st.Sonarr.Probe.QualityProfiles[0].Name != "TV-1080p" {
		t.Fatalf("expected Sonarr probe auto-resolved on /api/state without clicking Test Connection, got %+v", st.Sonarr.Probe)
	}
	if st.Radarr.GlobalDailyMovieLimit != 10 || st.Sonarr.GlobalDailyShowLimit != 10 {
		t.Fatalf("expected default global daily limits=10, got radarr=%d sonarr=%d", st.Radarr.GlobalDailyMovieLimit, st.Sonarr.GlobalDailyShowLimit)
	}
}

func TestAutomateEarlyLoopBreakOnQuotaCap(t *testing.T) {
	var mu sync.Mutex
	lookupCalls := 0
	var moviesJSON []string
	for i := 1; i <= 50; i++ {
		moviesJSON = append(moviesJSON, fmt.Sprintf(`{"id":%d,"title":"Movie %d","release_year":2024,"rank":%d,"ids":{"tmdb":%d}}`, 1000+i, i, i, 1000+i))
	}

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/movie":
			_, _ = w.Write([]byte(`[]`))
		case "/api/v3/movie/lookup/tmdb":
			mu.Lock()
			lookupCalls++
			mu.Unlock()
			id := r.URL.Query().Get("tmdbId")
			_, _ = w.Write([]byte(`{"title":"Movie ` + id + `","year":2024,"tmdbId":` + id + `,"status":"released","titleSlug":"m-` + id + `","images":[]}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	})
	mdbHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"movies":[` + strings.Join(moviesJSON, ",") + `],"shows":[],"pagination":{"has_more":false}}`))
	})
	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
	})

	app := newTestAppForAutomate(t)
	app.pluginVersionOverride = "1.4.0-beta.5"
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Host {
			case "radarr.mock.local":
				radarrHandler.ServeHTTP(rec, r)
			case "mock.silo.local":
				siloHandler.ServeHTTP(rec, r)
			default:
				mdbHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	app.mu.Lock()
	app.state.MDBListAPIKey = "mdb"
	app.state.SiloAPIKey = "silo"
	app.state.DebugAndSimulate = true
	app.state.AutomateDryRun = boolPtr(true)
	app.state.CachedLists = []MDBListMeta{{ID: 501, Name: "Big List", Category: "own"}}
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad", DefaultQualityProfileID: 4, DefaultRootFolder: "/movies", GlobalDailyMovieLimit: 10}
	app.state.Rules[501] = &ListSyncRule{ListID: 501, AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true, AutomateDailyLimit: 2}
	app.mu.Unlock()

	sum, err := app.RunAutomateCycle(context.Background(), "manual")
	if err != nil {
		t.Fatalf("RunAutomateCycle failed: %v", err)
	}
	if sum.TotalOrdered != 2 || len(sum.ListResults) != 1 || sum.ListResults[0].SkippedQuota != 0 {
		t.Fatalf("expected immediate break with TotalOrdered=2 and SkippedQuota=0, got %+v", sum)
	}
	mu.Lock()
	gotLookups := lookupCalls
	mu.Unlock()
	if gotLookups != 2 {
		t.Fatalf("expected exactly 2 Radarr lookups before immediate loop break, got %d", gotLookups)
	}
}

func TestAutomateGlobalMasterQuotaAndBetaToggle(t *testing.T) {
	var radMu sync.Mutex
	var radMovies []radarrMovieRecord
	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie":
			radMu.Lock()
			cp := append([]radarrMovieRecord(nil), radMovies...)
			radMu.Unlock()
			_ = json.NewEncoder(w).Encode(cp)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie/lookup/tmdb":
			id := r.URL.Query().Get("tmdbId")
			_, _ = w.Write([]byte(`{"title":"Movie ` + id + `","year":2024,"tmdbId":` + id + `,"status":"released","titleSlug":"m-` + id + `","images":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":1,"label":"nexus-automate"}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/movie":
			var p radarrAddMoviePayload
			_ = json.NewDecoder(r.Body).Decode(&p)
			rec := radarrMovieRecord{ID: 100 + p.TMDBID, TMDBID: p.TMDBID, Title: p.Title, Monitored: true, Tags: []int{1}}
			radMu.Lock()
			radMovies = append(radMovies, rec)
			radMu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(rec)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	mdbHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/lists/601/") {
			_, _ = w.Write([]byte(`{"movies":[{"id":2001,"title":"A1","release_year":2024,"rank":1,"ids":{"tmdb":2001}},{"id":2002,"title":"A2","release_year":2024,"rank":2,"ids":{"tmdb":2002}},{"id":2003,"title":"A3","release_year":2024,"rank":3,"ids":{"tmdb":2003}},{"id":2004,"title":"A4","release_year":2024,"rank":4,"ids":{"tmdb":2004}}],"shows":[],"pagination":{"has_more":false}}`))
			return
		}
		_, _ = w.Write([]byte(`{"movies":[{"id":3001,"title":"B1","release_year":2024,"rank":1,"ids":{"tmdb":3001}},{"id":3002,"title":"B2","release_year":2024,"rank":2,"ids":{"tmdb":3002}},{"id":3003,"title":"B3","release_year":2024,"rank":3,"ids":{"tmdb":3003}}],"shows":[],"pagination":{"has_more":false}}`))
	})
	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
	})

	app := newTestAppForAutomate(t)
	app.pluginVersionOverride = "1.4.0-beta.5"
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Host {
			case "radarr.mock.local":
				radarrHandler.ServeHTTP(rec, r)
			case "mock.silo.local":
				siloHandler.ServeHTTP(rec, r)
			default:
				mdbHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	app.mu.Lock()
	app.state.MDBListAPIKey = "mdb"
	app.state.SiloAPIKey = "silo"
	app.state.AutomateDryRun = boolPtr(false)
	app.state.CachedLists = []MDBListMeta{{ID: 601, Name: "List One"}, {ID: 602, Name: "List Two"}}
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad", DefaultQualityProfileID: 4, DefaultRootFolder: "/movies", GlobalDailyMovieLimit: 3}
	app.state.Rules[601] = &ListSyncRule{ListID: 601, AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true, AutomateDailyLimit: 5}
	app.state.Rules[602] = &ListSyncRule{ListID: 602, AutomateID: 2, AutomateEnabled: true, AutomateConfigured: true, AutomateDailyLimit: 5}
	app.mu.Unlock()

	sum1, err := app.RunAutomateCycle(context.Background(), "manual")
	if err != nil {
		t.Fatalf("cycle 1 failed: %v", err)
	}
	if sum1.TotalOrdered != 3 || sum1.ListResults[0].OrderedCount != 3 || sum1.ListResults[1].OrderedCount != 0 {
		t.Fatalf("expected global quota=3 to cap List1=3 and List2=0, got %+v", sum1)
	}

	// Enable DebugAndSimulate + DisableGlobalQuota -> List2 can now order its 3 items despite global quota=3 already used!
	mux := app.buildHTTPMux()
	simOnRec := httptest.NewRecorder()
	mux.ServeHTTP(simOnRec, httptest.NewRequest(http.MethodPut, "/api/settings/general", strings.NewReader(`{"debug_and_simulate":true}`)))
	if simOnRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings/general failed: %d", simOnRec.Code)
	}
	togRec := httptest.NewRecorder()
	mux.ServeHTTP(togRec, httptest.NewRequest(http.MethodPut, "/api/automate/config", strings.NewReader(`{"disable_global_quota":true}`)))
	if togRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/automate/config failed: %d %s", togRec.Code, togRec.Body.String())
	}
	sum2, err := app.RunAutomateCycle(context.Background(), "manual")
	if err != nil {
		t.Fatalf("cycle 2 failed: %v", err)
	}
	if sum2.TotalOrdered != 4 || sum2.ListResults[0].OrderedCount != 1 || sum2.ListResults[1].OrderedCount != 3 {
		t.Fatalf("expected List1=1 (remaining 4th item) and List2=3 when DisableGlobalQuota=true, got %+v", sum2)
	}

	// Turning DebugAndSimulate OFF forces effective DisableGlobalQuota=false while preserving raw state!
	simOffRec := httptest.NewRecorder()
	mux.ServeHTTP(simOffRec, httptest.NewRequest(http.MethodPut, "/api/settings/general", strings.NewReader(`{"debug_and_simulate":false}`)))
	if simOffRec.Code != http.StatusOK || app.isDisableGlobalQuota() || !app.state.DisableGlobalQuota {
		t.Fatalf("expected effective DisableGlobalQuota=false and raw preserved=true when DebugAndSimulate=false, got eff=%v raw=%v", app.isDisableGlobalQuota(), app.state.DisableGlobalQuota)
	}
}

func TestAutomateGetModesMediaFilterAndSkipUnreleased(t *testing.T) {
	// Verify DefaultAutomateMediaForMeta defaults.
	mv := "movie"
	sh := "show"
	mx := "mixed"
	if got := DefaultAutomateMediaForMeta(MDBListMeta{MediaType: &mv}, true); got != AutomateMediaMovies {
		t.Fatalf("expected movies, got %s", got)
	}
	if got := DefaultAutomateMediaForMeta(MDBListMeta{MediaType: &sh}, true); got != AutomateMediaShows {
		t.Fatalf("expected shows, got %s", got)
	}
	if got := DefaultAutomateMediaForMeta(MDBListMeta{MediaType: &mx}, true); got != AutomateMediaBoth {
		t.Fatalf("expected both, got %s", got)
	}

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/movie":
			_, _ = w.Write([]byte(`[]`))
		case "/api/v3/movie/lookup/tmdb":
			id := r.URL.Query().Get("tmdbId")
			// 7001 is announced (unreleased) -> must be skipped without consuming quota!
			if id == "7001" {
				_, _ = w.Write([]byte(`{"title":"Future Film","year":2027,"tmdbId":7001,"status":"announced","images":[]}`))
				return
			}
			_, _ = w.Write([]byte(`{"title":"Movie ` + id + `","year":2024,"tmdbId":` + id + `,"status":"released","images":[]}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	})
	mdbHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"movies": [
				{"id":7001,"title":"Future Film","release_year":2027,"release_date":"2027-06-01","rank":1,"ratings":[{"source":"imdb","value":9.9},{"source":"tmdb","value":9.9}],"ids":{"tmdb":7001}},
				{"id":7002,"title":"High IMDb","release_year":2020,"release_date":"2020-01-01","rank":2,"ratings":[{"source":"imdb","value":9.1},{"source":"tmdb","value":6.5}],"ids":{"tmdb":7002}},
				{"id":7003,"title":"High TMDb","release_year":2022,"release_date":"2022-05-01","rank":3,"ratings":[{"source":"imdb","value":6.2},{"source":"tmdb","value":8.9}],"ids":{"tmdb":7003}},
				{"id":7004,"title":"Old Classic","release_year":1965,"release_date":"1965-03-01","rank":4,"ratings":[{"source":"imdb","value":7.0},{"source":"tmdb","value":7.0}],"ids":{"tmdb":7004}},
				{"id":7005,"title":"Newest Released","release_year":2025,"release_date":"2025-11-01","rank":5,"ratings":[{"source":"imdb","value":7.1},{"source":"tmdb","value":7.1}],"ids":{"tmdb":7005}}
			],
			"shows": [],
			"pagination": {"has_more": false}
		}`))
	})
	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
	})

	app := newTestAppForAutomate(t)
	app.pluginVersionOverride = "1.4.0-beta.5"
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Host {
			case "radarr.mock.local":
				radarrHandler.ServeHTTP(rec, r)
			case "mock.silo.local":
				siloHandler.ServeHTTP(rec, r)
			default:
				mdbHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	app.mu.Lock()
	app.state.MDBListAPIKey = "mdb"
	app.state.SiloAPIKey = "silo"
	app.state.DebugAndSimulate = true
	app.state.AutomateDryRun = boolPtr(true)
	app.state.CachedLists = []MDBListMeta{{ID: 701, Name: "Modes List"}}
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad", DefaultQualityProfileID: 4, DefaultRootFolder: "/movies", GlobalDailyMovieLimit: 10}
	app.state.Rules[701] = &ListSyncRule{ListID: 701, SortOrder: SortOrderMDBListDefault, AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true, AutomateDailyLimit: 1, AutomateMedia: AutomateMediaMovies}
	app.mu.Unlock()

	expected := map[string]string{
		AutomateGetListOrder:   "Movie 7002 (2024)", // 7001 skipped as unreleased!
		AutomateGetIMDBDesc:    "Movie 7002 (2024)",
		AutomateGetTMDBDesc:    "Movie 7003 (2024)",
		AutomateGetReleaseDesc: "Movie 7005 (2024)",
		AutomateGetReleaseAsc:  "Movie 7004 (2024)",
	}
	for mode, wantTitle := range expected {
		app.mu.Lock()
		app.state.Rules[701].AutomateGetMode = mode
		app.mu.Unlock()
		sum, err := app.RunAutomateCycle(context.Background(), "manual")
		if err != nil {
			t.Fatalf("mode %s failed: %v", mode, err)
		}
		if len(sum.ListResults) != 1 || len(sum.ListResults[0].OrderedTitles) != 1 || sum.ListResults[0].OrderedTitles[0] != wantTitle {
			t.Fatalf("mode %s expected %q, got %+v", mode, wantTitle, sum.ListResults)
		}
	}

	// Random mode should pick one of the released movies (never unreleased 7001).
	app.mu.Lock()
	app.state.Rules[701].AutomateGetMode = AutomateGetRandom
	app.mu.Unlock()
	sumRand, err := app.RunAutomateCycle(context.Background(), "manual")
	if err != nil || sumRand.TotalOrdered != 1 || sumRand.ListResults[0].OrderedTitles[0] == "Future Film (2027)" {
		t.Fatalf("random mode unexpected result: %+v err=%v", sumRand, err)
	}

	// AutomateMedia="shows" skips all movies.
	app.mu.Lock()
	app.state.Rules[701].AutomateMedia = AutomateMediaShows
	app.mu.Unlock()
	sumShows, err := app.RunAutomateCycle(context.Background(), "manual")
	if err != nil || sumShows.TotalOrdered != 0 {
		t.Fatalf("expected 0 movies ordered when AutomateMedia=shows, got %+v err=%v", sumShows, err)
	}
}

func TestAutomateOrderLifecycleMonitorAndUnavailableRemoval(t *testing.T) {
	var mu sync.Mutex
	var stage int // 1=downloading, 2=importing, 3=indexing, 4=complete
	var siloHas501 bool
	var scanTriggered bool
	var syncUpdated bool
	var deletedIDs []string
	var radarrMovies = []radarrMovieRecord{
		{ID: 11, Title: "Vertigo", Year: 1958, TMDBID: 501, Monitored: true, HasFile: false, Tags: []int{42}},
		{ID: 12, Title: "Unavailable Tagged", Year: 1952, TMDBID: 502, Monitored: true, HasFile: false, Tags: []int{42}},
		{ID: 13, Title: "Untagged Movie", Year: 1950, TMDBID: 503, Monitored: true, HasFile: false, Tags: []int{99}},
	}

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		st := stage
		movs := append([]radarrMovieRecord(nil), radarrMovies...)
		mu.Unlock()

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":42,"label":"nexus-automate"},{"id":99,"label":"other"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie":
			if st >= 3 {
				for i := range movs {
					if movs[i].ID == 11 {
						movs[i].HasFile = true
					}
				}
			}
			_ = json.NewEncoder(w).Encode(movs)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/queue":
			if st == 1 {
				_, _ = w.Write([]byte(`{"records":[{"id":1,"movieId":11,"size":1000,"sizeleft":530,"status":"downloading","trackedDownloadState":"downloading"}]}`))
			} else if st == 2 {
				_, _ = w.Write([]byte(`{"records":[{"id":1,"movieId":11,"size":1000,"sizeleft":0,"status":"completed","trackedDownloadState":"importing"}]}`))
			} else {
				_, _ = w.Write([]byte(`{"records":[]}`))
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/command":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/history/movie":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v3/movie/"):
			idStr := strings.TrimPrefix(r.URL.Path, "/api/v3/movie/")
			mu.Lock()
			deletedIDs = append(deletedIDs, idStr+"?"+r.URL.RawQuery)
			var kept []radarrMovieRecord
			idInt, _ := strconv.Atoi(idStr)
			for _, m := range radarrMovies {
				if m.ID != idInt {
					kept = append(kept, m)
				}
			}
			radarrMovies = kept
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		has501 := siloHas501
		mu.Unlock()
		switch {
		case r.URL.Path == "/api/v2/admin/catalog/items":
			if r.URL.Query().Get("type") == "movie" && has501 {
				_, _ = w.Write([]byte(`{"items":[{"content_id":"movie-tmdb-501","type":"movie","tmdb_id":"501"}],"page":{"has_more":false}}`))
			} else {
				_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
			}
		case r.URL.Path == "/api/v2/libraries":
			_, _ = w.Write([]byte(`{"items":[{"id":"lib-mov","name":"Movies","type":"movies","enabled":true}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/scan":
			mu.Lock()
			scanTriggered = true
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/api/v2/admin/collections":
			_, _ = w.Write([]byte(`{"items":[{"id":"col-801","title":"Hitchcock","management_key":"mdblist:801"}]}`))
		case r.URL.Path == "/api/v2/admin/collections/col-801" && r.Method == http.MethodPatch:
			_, _ = w.Write([]byte(`{"id":"col-801"}`))
		case r.URL.Path == "/api/v2/admin/collections/col-801/items" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
		case strings.HasPrefix(r.URL.Path, "/api/v2/admin/collections/col-801/items/") && r.Method == http.MethodPut:
			mu.Lock()
			syncUpdated = true
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/api/v2/admin/tasks":
			_, _ = w.Write([]byte(`{"items":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	mdbHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/user" {
			_, _ = w.Write([]byte(`{"user_id":1,"username":"tester","patron_status":"active_patron","plan":"Standard"}`))
			return
		}
		_, _ = w.Write([]byte(`{"movies":[{"id":501,"title":"Vertigo","release_year":1958,"ids":{"tmdb":501}}],"shows":[],"pagination":{"has_more":false}}`))
	})

	app := newTestAppForAutomate(t)
	app.pluginVersionOverride = "1.4.0-beta.5"
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Host {
			case "radarr.mock.local":
				radarrHandler.ServeHTTP(rec, r)
			case "mock.silo.local":
				siloHandler.ServeHTTP(rec, r)
			default:
				mdbHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	now := time.Now().UTC()
	app.mu.Lock()
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.MDBListAPIKey = "mdb-key"
	app.state.CachedLists = []MDBListMeta{{ID: 801, Name: "Hitchcock"}}
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key", DefaultQualityProfileID: 4, DefaultRootFolder: "/movies"}
	app.state.Rules[801] = &ListSyncRule{ListID: 801, Enabled: true, SiloCollectionID: "col-801", AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true, AutomateDailyLimit: 5}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{ID: "ord-1", ListID: 801, AutomateID: 1, Title: "Vertigo", Year: 1958, TMDBID: 501, RadarrMovieID: 11, Status: AutomateOrderStatusSearching, OrderedAt: now.Add(-20 * time.Second).Format(time.RFC3339)},
		{ID: "ord-2", ListID: 801, AutomateID: 1, Title: "Unavailable Tagged", Year: 1952, TMDBID: 502, RadarrMovieID: 12, Status: AutomateOrderStatusSearching, SearchRetryCount: 2, OrderedAt: now.Add(-90 * time.Second).Format(time.RFC3339)},
		{ID: "ord-3", ListID: 801, AutomateID: 1, Title: "Untagged Movie", Year: 1950, TMDBID: 503, RadarrMovieID: 13, Status: AutomateOrderStatusSearching, SearchRetryCount: 2, OrderedAt: now.Add(-90 * time.Second).Format(time.RFC3339)},
	}
	app.mu.Unlock()
	_, _ = app.ValidateAllCredentials(context.Background())

	// Poll 1: downloading (47%), ord-2 removed from Radarr, ord-3 NEVER deleted (no nexus-automate tag!).
	mu.Lock()
	stage = 1
	mu.Unlock()
	if err := app.pollActiveAutomateOrders(context.Background(), now); err != nil {
		t.Fatalf("poll 1 failed: %v", err)
	}
	app.mu.RLock()
	o1 := app.state.AutomateOrders[0]
	o2 := app.state.AutomateOrders[1]
	o3 := app.state.AutomateOrders[2]
	cd502 := app.state.AutomateUnavailableCooldowns[502]
	app.mu.RUnlock()
	if o1.Status != AutomateOrderStatusDownloading || int(o1.ProgressPct) != 47 || !strings.Contains(o1.StatusDetail, "(47%)") {
		t.Fatalf("expected downloading 47%%, got %+v", o1)
	}
	if o2.Status != AutomateOrderStatusUnavailable || !strings.Contains(o2.StatusDetail, "was not available — removed from Radarr") || cd502 == "" {
		t.Fatalf("expected ord-2 unavailable with 7d cooldown, got ord=%+v cd=%q", o2, cd502)
	}
	if o3.Status != AutomateOrderStatusUnavailable || !strings.Contains(o3.StatusDetail, "missing nexus-automate tag") {
		t.Fatalf("expected ord-3 kept in Radarr due to tag boundary, got %+v", o3)
	}
	mu.Lock()
	if len(deletedIDs) != 1 || deletedIDs[0] != "12?deleteFiles=true" {
		t.Fatalf("expected ONLY movie 12 deleted from Radarr, got %v", deletedIDs)
	}
	mu.Unlock()

	// Poll 2: importing.
	mu.Lock()
	stage = 2
	mu.Unlock()
	_ = app.pollActiveAutomateOrders(context.Background(), now.Add(10*time.Second))
	app.mu.RLock()
	if app.state.AutomateOrders[0].Status != AutomateOrderStatusImporting {
		t.Fatalf("expected importing, got %+v", app.state.AutomateOrders[0])
	}
	app.mu.RUnlock()

	// Poll 3: downloaded in Radarr, not in Silo -> indexing; after >45s triggers fallback Silo scan!
	mu.Lock()
	stage = 3
	mu.Unlock()
	_ = app.pollActiveAutomateOrders(context.Background(), now.Add(20*time.Second))
	_ = app.pollActiveAutomateOrders(context.Background(), now.Add(70*time.Second))
	app.mu.RLock()
	if app.state.AutomateOrders[0].Status != AutomateOrderStatusIndexing {
		t.Fatalf("expected indexing, got %+v", app.state.AutomateOrders[0])
	}
	app.mu.RUnlock()
	mu.Lock()
	if !scanTriggered {
		t.Fatal("expected Silo library scan triggered after >45s in indexing state")
	}
	mu.Unlock()

	// Poll 4: indexed in Silo -> complete + single-list sync triggered!
	mu.Lock()
	siloHas501 = true
	mu.Unlock()
	_ = app.pollActiveAutomateOrders(context.Background(), now.Add(65*time.Second))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := syncUpdated
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	app.mu.RLock()
	if app.state.AutomateOrders[0].Status != AutomateOrderStatusComplete {
		t.Fatalf("expected complete, got %+v", app.state.AutomateOrders[0])
	}
	app.mu.RUnlock()
	mu.Lock()
	if !syncUpdated {
		t.Fatal("expected single-list collection sync triggered on order completion")
	}
	mu.Unlock()
}

func TestBetaDeleteNexusAutomateTitlesFlow(t *testing.T) {
	var mu sync.Mutex
	var deletedCalls []string
	var scanCalls int
	var syncPutCount int
	var siloPolls int
	var radarrMovies = []radarrMovieRecord{
		{ID: 201, Title: "Vertigo", Year: 1958, TMDBID: 501, Monitored: true, HasFile: true, Tags: []int{42}},
		{ID: 202, Title: "Untagged Movie", Year: 1955, TMDBID: 502, Monitored: true, HasFile: true, Tags: []int{99}},
		{ID: 203, Title: "Other List Movie", Year: 1960, TMDBID: 503, Monitored: true, HasFile: true, Tags: []int{42}},
	}
	siloStillHas501 := true

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":42,"label":"nexus-automate"},{"id":99,"label":"manual"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie":
			mu.Lock()
			movs := append([]radarrMovieRecord(nil), radarrMovies...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(movs)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v3/movie/"):
			idStr := strings.TrimPrefix(r.URL.Path, "/api/v3/movie/")
			idInt, _ := strconv.Atoi(idStr)
			mu.Lock()
			deletedCalls = append(deletedCalls, idStr+"?"+r.URL.RawQuery)
			var kept []radarrMovieRecord
			for _, m := range radarrMovies {
				if m.ID != idInt {
					kept = append(kept, m)
				}
			}
			radarrMovies = kept
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v2/admin/catalog/items":
			mu.Lock()
			siloPolls++
			has501 := siloStillHas501
			mu.Unlock()
			if r.URL.Query().Get("type") == "movie" && has501 {
				_, _ = w.Write([]byte(`{"items":[{"content_id":"movie-tmdb-501","type":"movie","tmdb_id":"501"}],"page":{"has_more":false}}`))
			} else {
				_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
			}
		case r.URL.Path == "/api/v2/libraries":
			_, _ = w.Write([]byte(`{"items":[{"id":"lib-mov","name":"Movies","type":"movies","enabled":true}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/scan":
			mu.Lock()
			scanCalls++
			siloStillHas501 = false
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/api/v2/admin/collections":
			_, _ = w.Write([]byte(`{"items":[{"id":"col-901","title":"Test Col","management_key":"mdblist:901"}]}`))
		case r.URL.Path == "/api/v2/admin/collections/col-901" && r.Method == http.MethodPatch:
			_, _ = w.Write([]byte(`{"id":"col-901"}`))
		case r.URL.Path == "/api/v2/admin/collections/col-901/items" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"items":[{"media_item_id":"movie-tmdb-501","position":0}],"page":{"has_more":false}}`))
		case r.URL.Path == "/api/v2/admin/collections/col-901/items/movie-tmdb-501" && r.Method == http.MethodDelete:
			mu.Lock()
			syncPutCount++
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/api/v2/admin/tasks":
			_, _ = w.Write([]byte(`{"items":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	mdbHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/user" {
			_, _ = w.Write([]byte(`{"user_id":1,"username":"tester","patron_status":"active_patron","plan":"Standard"}`))
			return
		}
		_, _ = w.Write([]byte(`{"movies":[{"id":501,"title":"Vertigo","release_year":1958,"ids":{"tmdb":501}}],"shows":[],"pagination":{"has_more":false}}`))
	})

	app := newTestAppForAutomate(t)
	app.siloScanWaitTimeout = 120 * time.Millisecond
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Host {
			case "radarr.mock.local":
				radarrHandler.ServeHTTP(rec, r)
			case "mock.silo.local":
				siloHandler.ServeHTTP(rec, r)
			default:
				mdbHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	now := time.Now().UTC()
	app.mu.Lock()
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.MDBListAPIKey = "mdb-key"
	app.state.CachedLists = []MDBListMeta{{ID: 901, Name: "Test Col"}}
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key", DefaultQualityProfileID: 4, DefaultRootFolder: "/movies"}
	app.state.Rules[901] = &ListSyncRule{ListID: 901, Enabled: true, SiloCollectionID: "col-901", AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true, AutomateDailyLimit: 5}
	app.state.AutomateOrderHistory[901] = []AutomateOrderEntry{
		{TMDBID: 501, Title: "Vertigo", Year: 1958, OrderedAt: now.Add(-1 * time.Hour).Format(time.RFC3339)},
		{TMDBID: 502, Title: "Untagged Movie", Year: 1955, OrderedAt: now.Add(-1 * time.Hour).Format(time.RFC3339)},
	}
	app.state.AutomateOrderHistory[902] = []AutomateOrderEntry{
		{TMDBID: 503, Title: "Other List Movie", Year: 1960, OrderedAt: now.Add(-1 * time.Hour).Format(time.RFC3339)},
	}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{ID: "ord-501", ListID: 901, AutomateID: 1, Title: "Vertigo", Year: 1958, TMDBID: 501, RadarrMovieID: 201, Status: AutomateOrderStatusComplete, OrderedAt: now.Add(-1 * time.Hour).Format(time.RFC3339)},
	}
	app.state.AutomateUnavailableCooldowns = map[int]string{
		501: now.Add(24 * time.Hour).Format(time.RFC3339),
	}
	app.mu.Unlock()
	_, _ = app.ValidateAllCredentials(context.Background())

	mux := app.buildHTTPMux()

	// 1. DebugAndSimulate OFF must forbid tagged delete endpoints.
	forbRec := httptest.NewRecorder()
	mux.ServeHTTP(forbRec, httptest.NewRequest(http.MethodGet, "/api/automate/lists/901/tagged-movies", nil))
	if forbRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when DebugAndSimulate=false for tagged-movies, got %d", forbRec.Code)
	}

	// 2. Enable DebugAndSimulate: GET tagged-movies returns ONLY verified nexus-automate movie for list 901 (201).
	app.mu.Lock()
	app.state.DebugAndSimulate = true
	app.mu.Unlock()
	getRec := httptest.NewRecorder()
	mux.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/automate/lists/901/tagged-movies", nil))
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET tagged-movies failed: %d %s", getRec.Code, getRec.Body.String())
	}
	var getResp struct {
		OK     bool                  `json:"ok"`
		Movies []AutomateTaggedMovie `json:"movies"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &getResp); err != nil || len(getResp.Movies) != 1 || getResp.Movies[0].RadarrMovieID != 201 {
		t.Fatalf("expected only movie 201 (Vertigo) for list 901, got %+v err=%v", getResp, err)
	}

	// 3. POST delete-tagged deletes ONLY 201 and resets quota & cooldowns immediately, then runs Silo scan & collection cleanup in background!
	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, httptest.NewRequest(http.MethodPost, "/api/automate/lists/901/delete-tagged", nil))
	if delRec.Code != http.StatusOK {
		t.Fatalf("POST delete-tagged failed: %d %s", delRec.Code, delRec.Body.String())
	}
	mu.Lock()
	if len(deletedCalls) != 1 || deletedCalls[0] != "201?deleteFiles=true" {
		t.Fatalf("expected ONLY Radarr movie 201 deleted, got %v", deletedCalls)
	}
	mu.Unlock()

	app.mu.RLock()
	for _, ent := range app.state.AutomateOrderHistory[901] {
		if ent.TMDBID == 501 {
			t.Fatalf("expected TMDB 501 removed from list 901 rolling 24h quota history, got %+v", app.state.AutomateOrderHistory[901])
		}
	}
	if len(app.state.AutomateOrders) != 0 {
		t.Fatalf("expected ord-501 removed from AutomateOrders immediately, got %+v", app.state.AutomateOrders)
	}
	if _, stillCD := app.state.AutomateUnavailableCooldowns[501]; stillCD {
		t.Fatal("expected TMDB 501 removed from AutomateUnavailableCooldowns immediately")
	}
	app.mu.RUnlock()

	app.deleteCleanupWG.Wait()
	mu.Lock()
	if scanCalls == 0 || syncPutCount == 0 {
		t.Fatalf("expected background Silo scan (%d) and single-list collection cleanup (%d)", scanCalls, syncPutCount)
	}
	mu.Unlock()
}

func TestAutomateUnmatchedLocalIndexingAndTimeout(t *testing.T) {
	var mu sync.Mutex
	siloHasUnmatched := true
	syncUpdated := false

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":42,"label":"nexus-automate"}]`))
		case r.URL.Path == "/api/v3/movie":
			_, _ = w.Write([]byte(`[
				{"id":101,"title":"Speaking of Murder","year":1957,"tmdbId":32645,"monitored":true,"hasFile":true,"tags":[42]},
				{"id":102,"title":"Ghost File","year":1951,"tmdbId":99911,"monitored":true,"hasFile":true,"tags":[42]}
			]`))
		case strings.HasPrefix(r.URL.Path, "/api/v3/queue"):
			_, _ = w.Write([]byte(`{"records":[]}`))
		case r.URL.Path == "/api/v3/command":
			_, _ = w.Write([]byte(`[]`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v2/admin/catalog/items":
			mu.Lock()
			hasUnmatched := siloHasUnmatched
			mu.Unlock()
			if hasUnmatched {
				_, _ = w.Write([]byte(`{"items":[{"content_id":"local-5ae43556","type":"movie","status":"unmatched","title":"Speaking of Murder!","year":1957,"tmdb_id":"","imdb_id":""}],"page":{"has_more":false}}`))
			} else {
				_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
			}
		case r.URL.Path == "/api/v2/admin/collections/col-unm":
			if r.Method == http.MethodPut {
				mu.Lock()
				syncUpdated = true
				mu.Unlock()
			}
			_, _ = w.Write([]byte(`{"collection_id":"col-unm","title":"Noir"}`))
		case r.URL.Path == "/api/v2/admin/tasks":
			_, _ = w.Write([]byte(`{"items":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	mdbHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/user" {
			_, _ = w.Write([]byte(`{"user_id":1,"username":"tester","patron_status":"active_patron","plan":"Standard"}`))
			return
		}
		_, _ = w.Write([]byte(`{"movies":[{"id":32645,"title":"Speaking of Murder","release_year":1957,"ids":{"tmdb":32645}}],"shows":[],"pagination":{"has_more":false}}`))
	})

	app := newTestAppForAutomate(t)
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Host {
			case "radarr.mock.local":
				radarrHandler.ServeHTTP(rec, r)
			case "mock.silo.local":
				siloHandler.ServeHTTP(rec, r)
			default:
				mdbHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	now := time.Now().UTC()
	app.mu.Lock()
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.MDBListAPIKey = "mdb-key"
	app.state.CachedLists = []MDBListMeta{{ID: 850, Name: "Noir"}}
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key", DefaultQualityProfileID: 4, DefaultRootFolder: "/movies"}
	app.state.Rules[850] = &ListSyncRule{ListID: 850, Enabled: true, SiloCollectionID: "col-unm", AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true, AutomateDailyLimit: 5}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{ID: "ord-unm", ListID: 850, AutomateID: 1, Title: "Speaking of Murder", Year: 1957, TMDBID: 32645, RadarrMovieID: 101, Status: AutomateOrderStatusIndexing, IndexingSince: now.Add(-15 * time.Second).Format(time.RFC3339), OrderedAt: now.Add(-2 * time.Minute).Format(time.RFC3339)},
		{ID: "ord-timeout", ListID: 850, AutomateID: 1, Title: "Ghost File", Year: 1951, TMDBID: 99911, RadarrMovieID: 102, Status: AutomateOrderStatusIndexing, IndexingSince: now.Add(-6 * time.Minute).Format(time.RFC3339), SiloScanSent: true, OrderedAt: now.Add(-8 * time.Minute).Format(time.RFC3339)},
	}
	app.mu.Unlock()
	_, _ = app.ValidateAllCredentials(context.Background())

	if err := app.pollActiveAutomateOrders(context.Background(), now); err != nil {
		t.Fatalf("pollActiveAutomateOrders failed: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := syncUpdated
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	app.mu.RLock()
	o1 := app.state.AutomateOrders[0]
	o2 := app.state.AutomateOrders[1]
	app.mu.RUnlock()
	if o1.Status != AutomateOrderStatusCompleteUnmatched || o1.SiloContentID != "local-5ae43556" {
		t.Fatalf("expected unmatched local item to complete as complete_unmatched with local-5ae43556, got %+v", o1)
	}
	if o2.Status != AutomateOrderStatusFailed || !strings.Contains(o2.FailureReason, "timeout") {
		t.Fatalf("expected >5m missing Silo index to fail cleanly on hard timeout, got %+v", o2)
	}
}

func TestAutomateZeroReleaseFillUpAndBannerPriority(t *testing.T) {
	var mu sync.Mutex
	var deletedCalls []string
	var addedTMDBs []int
	var radarrMovies = []radarrMovieRecord{
		{ID: 11, Title: "The Last Turning", Year: 1939, TMDBID: 7001, Monitored: true, HasFile: false, Tags: []int{42}},
	}

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":42,"label":"nexus-automate"}]`))
		case r.URL.Path == "/api/v3/diskspace":
			_, _ = w.Write([]byte(`[{"path":"/movies","freeSpace":500000000000,"totalSpace":1000000000000}]`))
		case r.URL.Path == "/api/v3/movie" && r.Method == http.MethodGet:
			mu.Lock()
			b, _ := json.Marshal(radarrMovies)
			mu.Unlock()
			_, _ = w.Write(b)
		case r.URL.Path == "/api/v3/movie" && r.Method == http.MethodPost:
			var p radarrAddMoviePayload
			_ = json.NewDecoder(r.Body).Decode(&p)
			mu.Lock()
			addedTMDBs = append(addedTMDBs, p.TMDBID)
			newRec := radarrMovieRecord{ID: 99, Title: p.Title, Year: p.Year, TMDBID: p.TMDBID, Monitored: true, Tags: p.Tags}
			radarrMovies = append(radarrMovies, newRec)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(newRec)
		case strings.HasPrefix(r.URL.Path, "/api/v3/movie/lookup/tmdb"):
			q := r.URL.Query().Get("tmdbId")
			_, _ = w.Write([]byte(fmt.Sprintf(`{"title":"Replacement Noir","year":1948,"tmdbId":%s,"status":"released"}`, q)))
		case strings.HasPrefix(r.URL.Path, "/api/v3/movie/") && r.Method == http.MethodDelete:
			mu.Lock()
			deletedCalls = append(deletedCalls, r.URL.Path)
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/api/v3/command":
			_, _ = w.Write([]byte(`[{"id":1,"name":"MoviesSearch","status":"completed","body":{"movieId":11}}]`))
		case r.URL.Path == "/api/v3/history/movie":
			_, _ = w.Write([]byte(`[]`))
		case strings.HasPrefix(r.URL.Path, "/api/v3/queue"):
			_, _ = w.Write([]byte(`{"records":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	mdbHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/user" {
			_, _ = w.Write([]byte(`{"user_id":1,"username":"tester","patron_status":"active_patron","plan":"Standard"}`))
			return
		}
		_, _ = w.Write([]byte(`{"movies":[{"id":7002,"title":"Replacement Noir","release_year":1948,"ids":{"tmdb":7002}}],"shows":[],"pagination":{"has_more":false}}`))
	})

	app := newTestAppForAutomate(t)
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if r.URL.Host == "radarr.mock.local" {
				radarrHandler.ServeHTTP(rec, r)
			} else if r.URL.Host == "mock.silo.local" {
				_, _ = rec.WriteString(`{"items":[]}`)
			} else {
				mdbHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	now := time.Now().UTC()
	app.mu.Lock()
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.MDBListAPIKey = "mdb-key"
	app.state.AutomateDryRun = boolPtr(false)
	app.state.CachedLists = []MDBListMeta{{ID: 860, Name: "Noir"}}
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key", DefaultQualityProfileID: 4, DefaultRootFolder: "/movies", GlobalDailyMovieLimit: 10}
	app.state.Rules[860] = &ListSyncRule{ListID: 860, AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true, AutomateDailyLimit: 2}
	app.state.AutomateOrderHistory[860] = []AutomateOrderEntry{
		{TMDBID: 7001, Title: "The Last Turning", Year: 1939, OrderedAt: now.Add(-20 * time.Second).Format(time.RFC3339), CycleID: "c1", Outcome: AutomateOrderStatusSearching},
	}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{ID: "ord-7001", CycleID: "c1", ListID: 860, AutomateID: 1, Title: "The Last Turning", Year: 1939, TMDBID: 7001, RadarrMovieID: 11, Status: AutomateOrderStatusSearching, SearchRetryCount: 2, SearchDoneAt: now.Add(-12 * time.Second).Format(time.RFC3339), OrderedAt: now.Add(-25 * time.Second).Format(time.RFC3339)},
	}
	app.mu.Unlock()
	_, _ = app.ValidateAllCredentials(context.Background())

	if err := app.pollActiveAutomateOrders(context.Background(), now); err != nil {
		t.Fatalf("pollActiveAutomateOrders failed: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		nAdded := len(addedTMDBs)
		mu.Unlock()
		if nAdded >= 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	mu.Lock()
	if len(deletedCalls) != 1 || deletedCalls[0] != "/api/v3/movie/11" {
		t.Fatalf("expected 0-release movie 11 deleted from Radarr, got %v", deletedCalls)
	}
	if len(addedTMDBs) != 1 || addedTMDBs[0] != 7002 {
		t.Fatalf("expected immediate Fill-Up order for replacement TMDB 7002, got %v", addedTMDBs)
	}
	mu.Unlock()

	app.mu.RLock()
	eff := app.CountEffectiveOrdersLocked(860, now)
	app.mu.RUnlock()
	if eff != 1 {
		t.Fatalf("expected CountEffectiveOrdersLocked=1 (excluding unavailable 7001, counting replacement 7002), got %d", eff)
	}

	// Verify banner priority picks active downloading highest % over complete/unavailable records.
	best := selectPriorityBannerOrder([]AutomateOrderRecord{
		{TMDBID: 1, Status: AutomateOrderStatusComplete, ProgressPct: 100},
		{TMDBID: 2, Status: AutomateOrderStatusDownloading, ProgressPct: 22},
		{TMDBID: 3, Status: AutomateOrderStatusDownloading, ProgressPct: 68},
	})
	if best == nil || best.TMDBID != 3 {
		t.Fatalf("expected highest downloading progress order TMDB=3, got %+v", best)
	}
}

func TestAutomateQuietHoursValidationAndPacerSpacing(t *testing.T) {
	app := newTestAppForAutomate(t)
	mux := app.buildHTTPMux()

	// Reject <3h pause window.
	badShort := httptest.NewRecorder()
	mux.ServeHTTP(badShort, httptest.NewRequest(http.MethodPut, "/api/automate/config", strings.NewReader(`{"automate_config":{"pause_enabled":true,"pause_start_local":"02:00","pause_end_local":"04:00"}}`)))
	if badShort.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for 2h pause window, got %d", badShort.Code)
	}

	// Reject >9h pause window.
	badLong := httptest.NewRecorder()
	mux.ServeHTTP(badLong, httptest.NewRequest(http.MethodPut, "/api/automate/config", strings.NewReader(`{"automate_config":{"pause_enabled":true,"pause_start_local":"12:00","pause_end_local":"22:00"}}`)))
	if badLong.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for 10h pause window, got %d", badLong.Code)
	}

	// Accept valid 9h window crossing midnight (15:00 -> 00:00).
	goodRec := httptest.NewRecorder()
	mux.ServeHTTP(goodRec, httptest.NewRequest(http.MethodPut, "/api/automate/config", strings.NewReader(`{"automate_config":{"pause_enabled":true,"pause_start_local":"15:00","pause_end_local":"00:00","settle_minutes":25,"min_free_disk_gb":100}}`)))
	if goodRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for 9h midnight-spanning pause window, got %d %s", goodRec.Code, goodRec.Body.String())
	}

	cfg := AutomateGlobalConfig{PauseEnabled: true, PauseStartLocal: "15:00", PauseEndLocal: "00:00"}
	locMid := time.Date(2026, 6, 1, 22, 30, 0, 0, time.Local).UTC()
	active, _, _ := computeQuietHoursBounds(locMid, cfg)
	if !active {
		t.Fatal("expected 22:30 local to fall inside 15:00-00:00 Quiet Hours")
	}
	locDay := time.Date(2026, 6, 1, 10, 0, 0, 0, time.Local).UTC()
	activeDay, _, _ := computeQuietHoursBounds(locDay, cfg)
	if activeDay {
		t.Fatal("expected 10:00 local to be outside 15:00-00:00 Quiet Hours")
	}
}

func TestAutomateFiltersAndCandidatePreview(t *testing.T) {
	app := newTestAppForAutomate(t)
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			switch r.URL.Host {
			case "mock.silo.local":
				_, _ = rec.WriteString(`{"items":[]}`)
			case "radarr.mock.local":
				if strings.HasPrefix(r.URL.Path, "/api/v3/movie/lookup/tmdb") {
					_, _ = rec.WriteString(`{"title":"Qualified Classic","year":1974,"status":"released"}`)
				} else {
					_, _ = rec.WriteString(`[]`)
				}
			default:
				if r.URL.Path == "/user" {
					_, _ = rec.WriteString(`{"user_id":1,"username":"tester","patron_status":"active_patron","plan":"Standard"}`)
				} else {
					_, _ = rec.WriteString(`{"movies":[
						{"id":101,"title":"Too Few Votes","release_year":1974,"ids":{"tmdb":101},"ratings":[{"source":"imdb","value":8.2,"votes":120}]},
						{"id":102,"title":"Too Low Rating","release_year":1974,"ids":{"tmdb":102},"ratings":[{"source":"imdb","value":5.4,"votes":9000}]},
						{"id":103,"title":"Qualified Classic","release_year":1974,"ids":{"tmdb":103},"ratings":[{"source":"imdb","value":8.1,"votes":25000}]}
					],"shows":[],"pagination":{"has_more":false}}`)
				}
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	app.mu.Lock()
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.MDBListAPIKey = "mdb-key"
	app.state.CachedLists = []MDBListMeta{{ID: 870, Name: "Filtered List"}}
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key"}
	app.state.Rules[870] = &ListSyncRule{ListID: 870, AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true}
	app.mu.Unlock()
	_, _ = app.ValidateAllCredentials(context.Background())

	mux := app.buildHTTPMux()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/automate/lists/870/preview?min_votes=5000&min_imdb=7.5&year_min=1970&year_max=1980", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("preview HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Candidates []AutomateCandidatePreview `json:"candidates"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if len(resp.Candidates) != 1 || resp.Candidates[0].TMDBID != 103 {
		t.Fatalf("expected ONLY TMDB 103 passing filters, got %+v", resp.Candidates)
	}
}

func TestAutomateWatchdogSelfHealAndOrphanCleanup(t *testing.T) {
	var mu sync.Mutex
	var deleted []string

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":42,"label":"nexus-automate"}]`))
		case r.URL.Path == "/api/v3/movie" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`[
				{"id":301,"title":"Orphan Tagged NoFile","year":1960,"tmdbId":8801,"hasFile":false,"tags":[42]},
				{"id":302,"title":"Downloaded Tagged","year":1961,"tmdbId":8802,"hasFile":true,"tags":[42]},
				{"id":303,"title":"Untagged Movie","year":1962,"tmdbId":8803,"hasFile":false,"tags":[]}
			]`))
		case strings.HasPrefix(r.URL.Path, "/api/v3/movie/") && r.Method == http.MethodDelete:
			mu.Lock()
			deleted = append(deleted, r.URL.Path)
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case strings.HasPrefix(r.URL.Path, "/api/v3/queue"):
			_, _ = w.Write([]byte(`{"records":[]}`))
		case r.URL.Path == "/api/v3/command":
			_, _ = w.Write([]byte(`[]`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	app := newTestAppForAutomate(t)
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if r.URL.Host == "radarr.mock.local" {
				radarrHandler.ServeHTTP(rec, r)
			} else {
				_, _ = rec.WriteString(`{"items":[]}`)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	now := time.Now().UTC()
	app.mu.Lock()
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key"}
	app.state.AutomatePacer.CurrentListID = 555
	app.state.AutomatePacer.SettleDeadlineAt = now.Add(-30 * time.Minute).Format(time.RFC3339)
	app.state.AutomateUnavailableCooldowns[9999] = now.Add(-1 * time.Hour).Format(time.RFC3339)
	app.mu.Unlock()

	rep, err := app.RunAutomateWatchdog(context.Background(), "test")
	if err != nil {
		t.Fatalf("RunAutomateWatchdog failed: %v", err)
	}
	if rep.LocksCleared != 1 || rep.OrphansDeleted != 1 {
		t.Fatalf("expected 1 stale lock cleared and 1 orphan deleted, got %+v", rep)
	}
	mu.Lock()
	if len(deleted) != 1 || deleted[0] != "/api/v3/movie/301" {
		t.Fatalf("expected ONLY tagged !hasFile orphan 301 deleted, got %v", deleted)
	}
	mu.Unlock()
}

func TestAutomateHouseholdWatchedModesAndGraceCleanup(t *testing.T) {
	var mu sync.Mutex
	ownerWatched := true
	secondProfileWatched := false
	var deletedFromRadarr []string

	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v2/admin/users":
			_, _ = w.Write([]byte(`{"items":[{"id":"u1","username":"owner"},{"id":"u2","username":"kid"}]}`))
		case r.URL.Path == "/api/v2/admin/users/u1/profiles":
			_, _ = w.Write([]byte(`{"items":[{"id":"p-owner","name":"Admin","is_primary":true}]}`))
		case r.URL.Path == "/api/v2/admin/users/u2/profiles":
			_, _ = w.Write([]byte(`{"items":[{"id":"p-kid","name":"Kid","is_primary":false}]}`))
		case r.URL.Path == "/api/v2/catalog/items/movie-tmdb-777":
			mu.Lock()
			ow := ownerWatched
			mu.Unlock()
			_, _ = w.Write([]byte(fmt.Sprintf(`{"content_id":"movie-tmdb-777","user_state":{"played":%v},"watch":{"completed":%v}}`, ow, ow)))
		case r.URL.Path == "/api/v2/admin/playback-history":
			mu.Lock()
			sw := secondProfileWatched
			mu.Unlock()
			if sw {
				_, _ = w.Write([]byte(`{"items":[{"user_id":"u2","profile_id":"p-kid","content_id":"movie-tmdb-777","completed":true,"stopped_at":"2026-06-01T10:00:00Z"}]}`))
			} else {
				_, _ = w.Write([]byte(`{"items":[]}`))
			}
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":42,"label":"nexus-automate"}]`))
		case r.URL.Path == "/api/v3/movie" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`[{"id":77,"title":"Watched Test","year":1971,"tmdbId":777,"hasFile":true,"tags":[42]}]`))
		case strings.HasPrefix(r.URL.Path, "/api/v3/movie/77") && r.Method == http.MethodDelete:
			mu.Lock()
			deletedFromRadarr = append(deletedFromRadarr, r.URL.Path)
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	app := newTestAppForAutomate(t)
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if r.URL.Host == "radarr.mock.local" {
				radarrHandler.ServeHTTP(rec, r)
			} else if r.URL.Host == "mock.silo.local" {
				siloHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	now := time.Now().UTC()
	app.mu.Lock()
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key"}
	app.state.AutomateWatched = AutomateWatchedSettings{Mode: AutomateWatchedModeAllProfiles, GracePeriodHours: 3}
	app.state.Rules[880] = &ListSyncRule{ListID: 880, Enabled: true, SiloCollectionID: "col-880", AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true, AutomateDeleteWatched: true}
	app.cachedSiloProfiles = []SiloProfileRef{
		{UserID: "u1", Username: "owner", ProfileID: "p-owner", ProfileName: "Admin", IsPrimary: true, SameAccount: true},
		{UserID: "u2", Username: "kid", ProfileID: "p-kid", ProfileName: "Kid", IsPrimary: false, SameAccount: false},
	}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{ID: "ord-777", ListID: 880, AutomateID: 1, Title: "Watched Test", Year: 1971, TMDBID: 777, RadarrMovieID: 77, SiloContentID: "movie-tmdb-777", Status: AutomateOrderStatusComplete, OrderedAt: now.Add(-2 * time.Hour).Format(time.RFC3339)},
	}
	app.mu.Unlock()

	// Under all_profiles, owner watched + kid unwatched -> must NOT enter pending_delete yet.
	_ = app.RunAutomateWatchedSweep(context.Background(), "test1")
	app.mu.RLock()
	st1 := app.state.AutomateOrders[0].Status
	app.mu.RUnlock()
	if st1 != AutomateOrderStatusComplete {
		t.Fatalf("expected Complete while kid hasn't finished under all_profiles, got %s", st1)
	}

	// Kid finishes playback -> enters pending_delete with 3h grace.
	mu.Lock()
	secondProfileWatched = true
	mu.Unlock()
	_ = app.RunAutomateWatchedSweep(context.Background(), "test2")
	app.mu.RLock()
	st2 := app.state.AutomateOrders[0].Status
	app.mu.RUnlock()
	if st2 != AutomateOrderStatusPendingDelete {
		t.Fatalf("expected PendingDelete once all_profiles completed, got %s", st2)
	}

	// Owner unmarks as watched before grace expires -> reverts to Complete!
	mu.Lock()
	ownerWatched = false
	mu.Unlock()
	_ = app.RunAutomateWatchedSweep(context.Background(), "test3")
	app.mu.RLock()
	st3 := app.state.AutomateOrders[0].Status
	app.mu.RUnlock()
	if st3 != AutomateOrderStatusComplete {
		t.Fatalf("expected revert to Complete when unmarked as watched, got %s", st3)
	}

	// Mark watched again and advance Virtual Clock past 3h grace -> deletes tagged Radarr item!
	mu.Lock()
	ownerWatched = true
	mu.Unlock()
	_ = app.RunAutomateWatchedSweep(context.Background(), "test4")
	app.mu.Lock()
	app.state.DebugAndSimulate = true
	app.state.LabClockOffsetSec = int64((4 * time.Hour).Seconds())
	app.mu.Unlock()
	_ = app.RunAutomateWatchedSweep(context.Background(), "lab_grace_done")

	app.mu.RLock()
	st4 := app.state.AutomateOrders[0].Status
	app.mu.RUnlock()
	mu.Lock()
	nDel := len(deletedFromRadarr)
	mu.Unlock()
	if st4 != AutomateOrderStatusDeleted || nDel != 1 {
		t.Fatalf("expected Deleted status and 1 Radarr delete after grace expiry, got status=%s deleted=%d", st4, nDel)
	}
}

func TestAutomateBetaTestLabGatingAndVirtualClock(t *testing.T) {
	app := newTestAppForAutomate(t)
	mux := app.buildHTTPMux()

	// DebugAndSimulate OFF must forbid all Test Lab endpoints with 403.
	app.pluginVersionOverride = "1.5.0-beta.3"
	for _, ep := range []string{"/api/automate/lab/clock", "/api/automate/lab/simulate", "/api/automate/lab/delete-all-tagged", "/api/automate/lab/clear-simulated"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, ep, strings.NewReader(`{}`)))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 when DebugAndSimulate=false for %s, got %d", ep, rec.Code)
		}
	}

	// Enabling DebugAndSimulate allows shifting Virtual Clock & resetting it cleanly.
	enRec := httptest.NewRecorder()
	mux.ServeHTTP(enRec, httptest.NewRequest(http.MethodPut, "/api/settings/general", strings.NewReader(`{"debug_and_simulate":true}`)))
	if enRec.Code != http.StatusOK {
		t.Fatalf("expected 200 enabling DebugAndSimulate, got %d", enRec.Code)
	}
	shiftRec := httptest.NewRecorder()
	mux.ServeHTTP(shiftRec, httptest.NewRequest(http.MethodPost, "/api/automate/lab/clock", strings.NewReader(`{"action":"add","delta_seconds":3600}`)))
	if shiftRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on lab clock add, got %d %s", shiftRec.Code, shiftRec.Body.String())
	}
	if app.state.LabClockOffsetSec != 3600 {
		t.Fatalf("expected LabClockOffsetSec=3600, got %d", app.state.LabClockOffsetSec)
	}

	resetRec := httptest.NewRecorder()
	mux.ServeHTTP(resetRec, httptest.NewRequest(http.MethodPost, "/api/automate/lab/clock", strings.NewReader(`{"action":"reset"}`)))
	if resetRec.Code != http.StatusOK || app.state.LabClockOffsetSec != 0 {
		t.Fatalf("expected clock reset to 0, got code=%d offset=%d", resetRec.Code, app.state.LabClockOffsetSec)
	}
}

func jsonMustMarshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(b)
}

func TestDateTimeSettingsAndIANATimezoneQuietHours(t *testing.T) {
	app := newTestAppForAutomate(t)
	mux := app.buildHTTPMux()

	// Invalid IANA timezone must return 400 Bad Request.
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, httptest.NewRequest(http.MethodPut, "/api/settings/datetime", strings.NewReader(`{"timezone":"Mars/Olympus"}`)))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid IANA timezone, got %d", badRec.Code)
	}

	// Valid DateTimeSettings save & persistence across state reload.
	payload := `{"timezone":"America/New_York","first_day_of_week":"sunday","time_format":"12h","short_date_format":"MM/DD/YYYY","long_date_format":"dddd, MMMM D, YYYY","show_relative_dates":false}`
	saveRec := httptest.NewRecorder()
	mux.ServeHTTP(saveRec, httptest.NewRequest(http.MethodPut, "/api/settings/datetime", strings.NewReader(payload)))
	if saveRec.Code != http.StatusOK {
		t.Fatalf("expected 200 saving datetime settings, got %d %s", saveRec.Code, saveRec.Body.String())
	}

	// GET /api/state exposes saved DateTimeSettings.
	stRec := httptest.NewRecorder()
	mux.ServeHTTP(stRec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if stRec.Code != http.StatusOK {
		t.Fatalf("GET /api/state failed: %d", stRec.Code)
	}
	var stResp StateResponse
	if err := json.Unmarshal(stRec.Body.Bytes(), &stResp); err != nil {
		t.Fatalf("unmarshal state: %v", err)
	}
	if stResp.DateTimeSettings.Timezone != "America/New_York" || stResp.DateTimeSettings.FirstDayOfWeek != "sunday" ||
		stResp.DateTimeSettings.TimeFormat != "12h" || stResp.DateTimeSettings.ShortDateFormat != "MM/DD/YYYY" ||
		stResp.DateTimeSettings.LongDateFormat != "dddd, MMMM D, YYYY" || stResp.DateTimeSettings.ShowRelativeDates {
		t.Fatalf("unexpected persisted DateTimeSettings: %+v", stResp.DateTimeSettings)
	}

	// Verify Quiet Hours uses DateTimeSettings.Timezone (America/New_York = UTC-4 in June).
	app.mu.Lock()
	app.state.AutomateConfig = AutomateGlobalConfig{PauseEnabled: true, PauseStartLocal: "15:00", PauseEndLocal: "00:00", SettleMinutes: 25}
	app.mu.Unlock()

	// 20:00 UTC in June = 16:00 EDT (inside 15:00-00:00 America/New_York Quiet Hours).
	inNY := time.Date(2026, 6, 1, 20, 0, 0, 0, time.UTC)
	if !app.isInQuietHours(inNY) {
		t.Fatal("expected 20:00 UTC (16:00 EDT) to be inside America/New_York Quiet Hours 15:00-00:00")
	}
	// 16:00 UTC in June = 12:00 EDT (outside 15:00-00:00 America/New_York, even though 18:00 in Europe/Copenhagen).
	outNY := time.Date(2026, 6, 1, 16, 0, 0, 0, time.UTC)
	if app.isInQuietHours(outNY) {
		t.Fatal("expected 16:00 UTC (12:00 EDT) to be outside America/New_York Quiet Hours 15:00-00:00")
	}

	// Switch to Europe/Copenhagen (UTC+2 in June): 16:00 UTC = 18:00 CEST -> inside 15:00-00:00.
	cphRec := httptest.NewRecorder()
	mux.ServeHTTP(cphRec, httptest.NewRequest(http.MethodPut, "/api/settings/datetime", strings.NewReader(`{"timezone":"Europe/Copenhagen"}`)))
	if cphRec.Code != http.StatusOK {
		t.Fatalf("PUT datetime cph failed: %d", cphRec.Code)
	}
	if !app.isInQuietHours(outNY) {
		t.Fatal("expected 16:00 UTC (18:00 CEST) to be inside Europe/Copenhagen Quiet Hours 15:00-00:00")
	}
}

func TestAutomateUnmonitorCompletedTagBoundary(t *testing.T) {
	var mu sync.Mutex
	var putMovies []map[string]any

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":42,"label":"nexus-automate"}]`))
		case r.URL.Path == "/api/v3/movie" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`[
				{"id":101,"title":"Tagged Auto","year":2020,"tmdbId":8101,"monitored":true,"hasFile":true,"tags":[42]},
				{"id":102,"title":"Untagged Movie","year":2020,"tmdbId":8102,"monitored":true,"hasFile":true,"tags":[99]},
				{"id":103,"title":"OptOut Unmonitor","year":2020,"tmdbId":8103,"monitored":true,"hasFile":true,"tags":[42]}
			]`))
		case strings.HasPrefix(r.URL.Path, "/api/v3/movie/") && r.Method == http.MethodGet:
			idStr := strings.TrimPrefix(r.URL.Path, "/api/v3/movie/")
			switch idStr {
			case "101":
				_, _ = w.Write([]byte(`{"id":101,"title":"Tagged Auto","year":2020,"tmdbId":8101,"monitored":true,"hasFile":true,"tags":[42]}`))
			case "102":
				_, _ = w.Write([]byte(`{"id":102,"title":"Untagged Movie","year":2020,"tmdbId":8102,"monitored":true,"hasFile":true,"tags":[99]}`))
			case "103":
				_, _ = w.Write([]byte(`{"id":103,"title":"OptOut Unmonitor","year":2020,"tmdbId":8103,"monitored":true,"hasFile":true,"tags":[42]}`))
			}
		case strings.HasPrefix(r.URL.Path, "/api/v3/movie/") && r.Method == http.MethodPut:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			putMovies = append(putMovies, body)
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/api/v3/queue":
			_, _ = w.Write([]byte(`{"records":[]}`))
		case r.URL.Path == "/api/v3/command":
			_, _ = w.Write([]byte(`[]`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/api/v2/admin/catalog/items") {
			_, _ = w.Write([]byte(`{"items":[
				{"content_id":"movie-tmdb-8101","type":"movie","title":"Tagged Auto","year":2020,"tmdb_id":"8101"},
				{"content_id":"movie-tmdb-8102","type":"movie","title":"Untagged Movie","year":2020,"tmdb_id":"8102"},
				{"content_id":"movie-tmdb-8103","type":"movie","title":"OptOut Unmonitor","year":2020,"tmdb_id":"8103"}
			],"page":{"has_more":false}}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})

	app := newTestAppForAutomate(t)
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if r.URL.Host == "radarr.mock.local" {
				radarrHandler.ServeHTTP(rec, r)
			} else if r.URL.Host == "mock.silo.local" {
				siloHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	now := time.Now().UTC()
	app.mu.Lock()
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key", DefaultQualityProfileID: 1, DefaultRootFolder: "/movies"}
	// List 910 defaults AutomateUnmonitorCompleted=true (nil pointer); list 911 explicitly disables it.
	app.state.Rules[910] = &ListSyncRule{ListID: 910, AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true}
	app.state.Rules[911] = &ListSyncRule{ListID: 911, AutomateID: 2, AutomateEnabled: true, AutomateConfigured: true, AutomateUnmonitorCompleted: boolPtr(false)}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{ID: "ord-8101", ListID: 910, AutomateID: 1, Title: "Tagged Auto", Year: 2020, TMDBID: 8101, RadarrMovieID: 101, Status: AutomateOrderStatusImporting, OrderedAt: now.Add(-2 * time.Minute).Format(time.RFC3339)},
		{ID: "ord-8102", ListID: 910, AutomateID: 1, Title: "Untagged Movie", Year: 2020, TMDBID: 8102, RadarrMovieID: 102, Status: AutomateOrderStatusImporting, OrderedAt: now.Add(-2 * time.Minute).Format(time.RFC3339)},
		{ID: "ord-8103", ListID: 911, AutomateID: 2, Title: "OptOut Unmonitor", Year: 2020, TMDBID: 8103, RadarrMovieID: 103, Status: AutomateOrderStatusImporting, OrderedAt: now.Add(-2 * time.Minute).Format(time.RFC3339)},
	}
	app.mu.Unlock()

	if err := app.pollActiveAutomateOrders(context.Background(), now); err != nil {
		t.Fatalf("pollActiveAutomateOrders failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(putMovies) != 1 {
		t.Fatalf("expected exactly 1 Radarr PUT (only tagged movie 101 on list 910), got %d: %+v", len(putMovies), putMovies)
	}
	if int(putMovies[0]["id"].(float64)) != 101 || putMovies[0]["monitored"] != false {
		t.Fatalf("expected movie 101 unmonitored (monitored=false), got %+v", putMovies[0])
	}
}

func TestAutomateMinuteGracePeriodsAndLocal404QuietSweep(t *testing.T) {
	var mu sync.Mutex
	var deletedFromRadarr []string

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":42,"label":"nexus-automate"}]`))
		case r.URL.Path == "/api/v3/movie" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`[{"id":301,"title":"Short Grace","year":2021,"tmdbId":9301,"monitored":false,"hasFile":true,"tags":[42]}]`))
		case strings.HasPrefix(r.URL.Path, "/api/v3/movie/") && r.Method == http.MethodDelete:
			mu.Lock()
			deletedFromRadarr = append(deletedFromRadarr, r.URL.Path)
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v2/catalog/items/movie-tmdb-9301" {
			_, _ = w.Write([]byte(`{"user_state":{"played":true}}`))
			return
		}
		if r.URL.Path == "/api/v2/catalog/items/local-deadbeef" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[]}`))
	})

	app := newTestAppForAutomate(t)
	mux := app.buildHTTPMux()
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if r.URL.Host == "radarr.mock.local" {
				radarrHandler.ServeHTTP(rec, r)
			} else if r.URL.Host == "mock.silo.local" {
				siloHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli

	// Test legacy GracePeriodHours -> GracePeriodMinutes migration.
	legacy := normalizeAutomateWatchedSettings(AutomateWatchedSettings{Mode: AutomateWatchedModeAdminOnly, GracePeriodHours: 2})
	if legacy.GracePeriodMinutes != 120 || legacy.GracePeriodHours != 2 {
		t.Fatalf("expected 2h -> 120m migration, got %+v", legacy)
	}

	// Set 5-minute grace period via PUT /api/automate/config.
	cfgRec := httptest.NewRecorder()
	mux.ServeHTTP(cfgRec, httptest.NewRequest(http.MethodPut, "/api/automate/config", strings.NewReader(`{"automate_watched":{"mode":"admin_only","grace_period_minutes":5}}`)))
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("PUT automate config 5m grace failed: %d %s", cfgRec.Code, cfgRec.Body.String())
	}

	now := time.Now().UTC()
	app.mu.Lock()
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key"}
	app.state.Rules[920] = &ListSyncRule{ListID: 920, Enabled: true, AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true, AutomateDeleteWatched: true}
	app.cachedSiloProfiles = []SiloProfileRef{{UserID: "u1", Username: "owner", ProfileID: "p-owner", IsPrimary: true, SameAccount: true}}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{ID: "ord-9301", ListID: 920, AutomateID: 1, Title: "Short Grace", Year: 2021, TMDBID: 9301, RadarrMovieID: 301, SiloContentID: "movie-tmdb-9301", Status: AutomateOrderStatusComplete, OrderedAt: now.Add(-30 * time.Minute).Format(time.RFC3339)},
		{ID: "ord-9302", ListID: 920, AutomateID: 1, Title: "Local Missing", Year: 2021, TMDBID: 9302, SiloContentID: "local-deadbeef", Status: AutomateOrderStatusCompleteUnmatched, OrderedAt: now.Add(-30 * time.Minute).Format(time.RFC3339)},
	}
	app.mu.Unlock()

	// Sweep 1: enters pending_delete with 5m grace; local-deadbeef 404 is quiet (no WARN/ERROR logs).
	if err := app.RunAutomateWatchedSweep(context.Background(), "sweep"); err != nil {
		t.Fatalf("RunAutomateWatchedSweep failed: %v", err)
	}
	app.mu.RLock()
	st1 := app.state.AutomateOrders[0].Status
	logs := append([]LogEntry(nil), app.logRing...)
	app.mu.RUnlock()
	if st1 != AutomateOrderStatusPendingDelete {
		t.Fatalf("expected PendingDelete after watched mark, got %s", st1)
	}
	for _, le := range logs {
		if (le.Level == "ERROR" || le.Level == "WARN") && strings.Contains(le.Message+le.Details, "local-deadbeef") {
			t.Fatalf("expected quiet 404 on local-deadbeef, got log: %+v", le)
		}
	}

	// Advance clock by 6 minutes -> 5m grace expires and Radarr movie is deleted!
	app.mu.Lock()
	app.state.DebugAndSimulate = true
	app.state.LabClockOffsetSec = 6 * 60
	app.mu.Unlock()
	if err := app.RunAutomateWatchedSweep(context.Background(), "sweep_6m"); err != nil {
		t.Fatalf("RunAutomateWatchedSweep 6m failed: %v", err)
	}
	app.mu.RLock()
	st2 := app.state.AutomateOrders[0].Status
	app.mu.RUnlock()
	mu.Lock()
	delCnt := len(deletedFromRadarr)
	mu.Unlock()
	if st2 != AutomateOrderStatusDeleted || delCnt != 1 {
		t.Fatalf("expected Deleted and 1 Radarr delete after 6m, got status=%s deleted=%d", st2, delCnt)
	}
}

func TestAutomateSimulatedPurgeAndClearEndpoint(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.pluginVersionOverride = "1.5.0-beta.1"
	mux := app.buildHTTPMux()

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":42,"label":"nexus-automate"}]`))
		case r.URL.Path == "/api/v3/movie" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"id":1,"path":"/movies","freeSpace":500000000000}]`))
		case strings.HasPrefix(r.URL.Path, "/api/v3/movie/lookup"):
			_, _ = w.Write([]byte(`[{"title":"Live Film","year":2022,"tmdbId":55501,"titleSlug":"live-film","status":"released"}]`))
		case r.URL.Path == "/api/v3/movie" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"id":901,"title":"Live Film","year":2022,"tmdbId":55501,"monitored":true,"tags":[42]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	mdbHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"movies":[{"id":55501,"mediatype":"movie","title":"Live Film","release_year":2022,"ids":{"tmdb":55501}}],"shows":[]}`))
	})
	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	})
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Host {
			case "radarr.mock.local":
				radarrHandler.ServeHTTP(rec, r)
			case "mock.silo.local":
				siloHandler.ServeHTTP(rec, r)
			default:
				mdbHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	app.mdblistBaseURL = "https://mock.mdblist.local"
	now := time.Now().UTC()

	app.mu.Lock()
	app.state.MDBListAPIKey = "mdb-key"
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.DebugAndSimulate = true
	app.state.AutomateDryRun = boolPtr(false)
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key", DefaultQualityProfileID: 1, DefaultRootFolder: "/movies", GlobalDailyMovieLimit: 10}
	app.state.CachedLists = []MDBListMeta{{ID: 930, Name: "Live List", Category: "own"}}
	app.state.Rules[930] = &ListSyncRule{ListID: 930, AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true, AutomateDailyLimit: 3}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{ID: "sim-930-990001", ListID: 930, AutomateID: 1, Title: "Simulated Noir", TMDBID: 990001, Status: AutomateOrderStatusUnavailable, Simulated: true, OrderedAt: now.Format(time.RFC3339)},
		{ID: "sim-931-990002", ListID: 931, AutomateID: 2, Title: "Other List Sim", TMDBID: 990002, Status: AutomateOrderStatusFailed, Simulated: true, OrderedAt: now.Format(time.RFC3339)},
	}
	app.state.AutomateOrderHistory[930] = []AutomateOrderEntry{
		{TMDBID: 990001, Title: "Simulated Noir", OrderedAt: now.Format(time.RFC3339), CycleID: "lab-sim", Simulated: true},
	}
	app.mu.Unlock()

	// Live RunAutomateCycle purges simulated records for target list 930 while keeping list 931 simulated record until Clear Simulated Data.
	sum, err := app.RunAutomateCycle(context.Background(), "manual")
	if err != nil {
		t.Fatalf("live RunAutomateCycle failed: %v", err)
	}
	if sum.TotalOrdered != 1 {
		t.Fatalf("expected 1 live order placed, got %+v", sum)
	}
	app.mu.RLock()
	for _, ord := range app.state.AutomateOrders {
		if ord.ListID == 930 && ord.Simulated {
			t.Fatalf("expected simulated order purged for target list 930, still present: %+v", ord)
		}
	}
	for _, ent := range app.state.AutomateOrderHistory[930] {
		if ent.Simulated {
			t.Fatalf("expected simulated order history purged for list 930, still present: %+v", ent)
		}
	}
	app.mu.RUnlock()

	// POST /api/automate/lab/clear-simulated clears remaining simulated data across all lists & history.
	clrRec := httptest.NewRecorder()
	mux.ServeHTTP(clrRec, httptest.NewRequest(http.MethodPost, "/api/automate/lab/clear-simulated", nil))
	if clrRec.Code != http.StatusOK {
		t.Fatalf("clear-simulated failed: %d %s", clrRec.Code, clrRec.Body.String())
	}
	app.mu.RLock()
	for _, ord := range app.state.AutomateOrders {
		if ord.Simulated {
			t.Fatalf("expected all simulated orders cleared, found %+v", ord)
		}
	}
	app.mu.RUnlock()
}

func TestAutomateCycleDeletedProgressAndQuotaQuietNotice(t *testing.T) {
	app := newTestAppForAutomate(t)
	now := time.Now().UTC()

	app.mu.Lock()
	app.state.AutomateDryRun = boolPtr(false)
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key", DefaultQualityProfileID: 1, DefaultRootFolder: "/movies", GlobalDailyMovieLimit: 10}
	app.state.Rules[940] = &ListSyncRule{ListID: 940, AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true, AutomateDailyLimit: 5}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{ID: "o1", ListID: 940, TMDBID: 1, Status: AutomateOrderStatusComplete, OrderedAt: now.Add(-2 * time.Hour).Format(time.RFC3339)},
		{ID: "o2", ListID: 940, TMDBID: 2, Status: AutomateOrderStatusCompleteUnmatched, OrderedAt: now.Add(-2 * time.Hour).Format(time.RFC3339)},
		{ID: "o3", ListID: 940, TMDBID: 3, Status: AutomateOrderStatusPendingDelete, OrderedAt: now.Add(-2 * time.Hour).Format(time.RFC3339)},
		{ID: "o4", ListID: 940, TMDBID: 4, Status: AutomateOrderStatusDeleted, OrderedAt: now.Add(-2 * time.Hour).Format(time.RFC3339)},
	}
	rt := app.buildAutomateListRuntimeLocked(now)
	app.mu.Unlock()

	if rt[940].CompleteTodayCount != 4 {
		t.Fatalf("expected CompleteTodayCount=4 (including watched-deleted), got %d", rt[940].CompleteTodayCount)
	}

	// Quiet Hours active during manual Run Automate now returns 0 orders with clear Quiet Hours notice.
	app.mu.Lock()
	app.state.DateTimeSettings = &DateTimeSettings{Timezone: "UTC"}
	startHHMM := now.Add(-1 * time.Hour).Format("15:04")
	endHHMM := now.Add(3 * time.Hour).Format("15:04")
	app.state.AutomateConfig = AutomateGlobalConfig{PauseEnabled: true, PauseStartLocal: startHHMM, PauseEndLocal: endHHMM, SettleMinutes: 25}
	app.mu.Unlock()

	qSum, qErr := app.RunAutomateCycle(context.Background(), "manual")
	if qErr != nil {
		t.Fatalf("unexpected err in Quiet Hours cycle: %v", qErr)
	}
	if qSum.TotalOrdered != 0 || !strings.Contains(qSum.Notice, "Quiet Hours") {
		t.Fatalf("expected 0 orders with Quiet Hours notice, got %+v", qSum)
	}
}

func TestDebugAndSimulateNonDestructiveToggleAndGating(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.loadState()
	mux := app.buildHTTPMux()

	// By default DebugAndSimulate is OFF and /api/automate/lab/* returns 403 Forbidden.
	if app.isDebugSimulateEnabled() {
		t.Fatalf("expected DebugAndSimulate default false")
	}
	labBlockedRec := httptest.NewRecorder()
	mux.ServeHTTP(labBlockedRec, httptest.NewRequest(http.MethodPost, "/api/automate/lab/clock", strings.NewReader(`{"offset_seconds":3600}`)))
	if labBlockedRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on lab endpoint while DebugAndSimulate is OFF, got %d", labBlockedRec.Code)
	}

	// Turn DebugAndSimulate ON and configure DryRunMode, AutomateDryRun, DisableGlobalQuota, DebugLogging, and LabClockOffsetSec.
	onReq := httptest.NewRequest(http.MethodPut, "/api/settings/general", strings.NewReader(`{
		"debug_and_simulate": true,
		"dry_run_mode": true,
		"automate_dry_run": true,
		"disable_global_quota": true,
		"debug_logging": true
	}`))
	onRec := httptest.NewRecorder()
	mux.ServeHTTP(onRec, onReq)
	if onRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings/general failed: %d %s", onRec.Code, onRec.Body.String())
	}

	clkRec := httptest.NewRecorder()
	mux.ServeHTTP(clkRec, httptest.NewRequest(http.MethodPost, "/api/automate/lab/clock", strings.NewReader(`{"action":"add","delta_seconds":7200}`)))
	if clkRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on lab clock while DebugAndSimulate is ON, got %d %s", clkRec.Code, clkRec.Body.String())
	}
	if !app.effectiveDryRun() || !app.effectiveAutomateDryRun() || !app.effectiveDisableGlobalQuota() || app.effectiveLabClockOffsetSec() != 7200 || !app.isDebugLogging() {
		t.Fatalf("expected all effective debug states active, got dry=%v autoDry=%v noQuota=%v clk=%d debugLog=%v",
			app.effectiveDryRun(), app.effectiveAutomateDryRun(), app.effectiveDisableGlobalQuota(), app.effectiveLabClockOffsetSec(), app.isDebugLogging())
	}

	// Toggle DebugAndSimulate OFF: effective helpers return normal production values, Lab returns 403,
	// DebugLogging stays independent (true), and raw fields remain preserved in state.json.
	offRec := httptest.NewRecorder()
	mux.ServeHTTP(offRec, httptest.NewRequest(http.MethodPut, "/api/settings/general", strings.NewReader(`{"debug_and_simulate": false}`)))
	if offRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings/general off failed: %d %s", offRec.Code, offRec.Body.String())
	}
	if app.effectiveDryRun() || app.effectiveAutomateDryRun() || app.effectiveDisableGlobalQuota() || app.effectiveLabClockOffsetSec() != 0 {
		t.Fatalf("expected effective debug helpers false/0 when DebugAndSimulate=false")
	}
	if !app.isDebugLogging() {
		t.Fatalf("expected DebugLogging to remain independent when DebugAndSimulate=false")
	}
	for _, ep := range []string{"/api/automate/lab/clock", "/api/automate/lab/simulate", "/api/automate/lab/clear-simulated"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, ep, strings.NewReader(`{}`)))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on %s while DebugAndSimulate=false, got %d", ep, rec.Code)
		}
	}

	// Verify GET /api/state exposes effective production values while DebugAndSimulate=false.
	stOffRec := httptest.NewRecorder()
	mux.ServeHTTP(stOffRec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if stOffRec.Code != http.StatusOK {
		t.Fatalf("GET /api/state failed: %d", stOffRec.Code)
	}
	var stOff StateResponse
	if err := json.Unmarshal(stOffRec.Body.Bytes(), &stOff); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	if stOff.DebugAndSimulate || stOff.DryRunMode || stOff.AutomateDryRun || stOff.DisableGlobalQuota || stOff.LabClockOffsetSec != 0 || !stOff.DebugLogging {
		t.Fatalf("unexpected effective state when DebugAndSimulate=false: %+v", stOff)
	}

	// Reload from state.json on disk to verify raw simulation states survived non-destructively.
	reloaded := newTestAppForAutomate(t)
	reloaded.statePath = app.statePath
	reloaded.logPath = app.logPath
	reloaded.logDir = app.logDir
	reloaded.loadState()
	if reloaded.state.DebugAndSimulate {
		t.Fatalf("expected DebugAndSimulate=false after reload")
	}
	if !reloaded.state.DryRunMode || reloaded.state.AutomateDryRun == nil || !*reloaded.state.AutomateDryRun || !reloaded.state.DisableGlobalQuota || reloaded.state.LabClockOffsetSec != 7200 || !reloaded.state.DebugLogging {
		t.Fatalf("expected raw debug fields preserved across state.json reload, got dry=%v autoDry=%v noQuota=%v clk=%d debug=%v",
			reloaded.state.DryRunMode, reloaded.state.AutomateDryRun, reloaded.state.DisableGlobalQuota, reloaded.state.LabClockOffsetSec, reloaded.state.DebugLogging)
	}

	// Re-enabling DebugAndSimulate immediately restores remembered settings without reconfiguring them.
	reloadedMux := reloaded.buildHTTPMux()
	reOnRec := httptest.NewRecorder()
	reloadedMux.ServeHTTP(reOnRec, httptest.NewRequest(http.MethodPut, "/api/settings/general", strings.NewReader(`{"debug_and_simulate": true}`)))
	if reOnRec.Code != http.StatusOK {
		t.Fatalf("re-enable DebugAndSimulate failed: %d %s", reOnRec.Code, reOnRec.Body.String())
	}
	stOnRec := httptest.NewRecorder()
	reloadedMux.ServeHTTP(stOnRec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	var stOn StateResponse
	if err := json.Unmarshal(stOnRec.Body.Bytes(), &stOn); err != nil {
		t.Fatalf("decode restored state: %v", err)
	}
	if !stOn.DebugAndSimulate || !stOn.DryRunMode || !stOn.AutomateDryRun || !stOn.DisableGlobalQuota || stOn.LabClockOffsetSec != 7200 {
		t.Fatalf("expected remembered debug settings restored immediately on re-enable, got %+v", stOn)
	}
}

func TestRecentAutomateRunsPersistenceAndFiltering(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.loadState()
	mux := app.buildHTTPMux()

	app.mu.Lock()
	app.state.DebugAndSimulate = false
	app.recordAutomateRunSummaryLocked(AutomateRunSummary{
		RunID:        "run-1-live-ok",
		Timestamp:    "2026-12-03T08:00:00Z",
		Trigger:      "schedule",
		Mode:         "LIVE",
		TotalOrdered: 2,
		ListResults: []AutomateListRunResult{
			{ListID: 1, ListName: "Noir", OrderedCount: 2, DeliveredCount: 2, DeletedCount: 1},
		},
	}, true)
	app.recordAutomateRunSummaryLocked(AutomateRunSummary{
		RunID:        "run-2-sim",
		Timestamp:    "2026-12-03T08:10:00Z",
		Trigger:      "lab_sim",
		Mode:         "DRY RUN",
		DryRun:       true,
		Simulated:    true,
		TotalOrdered: 3,
		ListResults: []AutomateListRunResult{
			{ListID: 1, ListName: "Noir", OrderedCount: 3},
		},
	}, true)
	app.recordAutomateRunSummaryLocked(AutomateRunSummary{
		RunID:        "run-3-warn",
		Timestamp:    "2026-12-03T08:20:00Z",
		Trigger:      "manual",
		Mode:         "LIVE",
		TotalOrdered: 4,
		ListResults: []AutomateListRunResult{
			{ListID: 2, ListName: "Sci-Fi", OrderedCount: 4, DeliveredCount: 3, ReplacementsCount: 1, DeletedCount: 2},
		},
	}, true)
	app.recordAutomateRunSummaryLocked(AutomateRunSummary{
		RunID:        "run-4-err",
		Timestamp:    "2026-12-03T08:30:00Z",
		Trigger:      "manual",
		Mode:         "LIVE",
		Error:        "radarr unreachable",
		ListResults: []AutomateListRunResult{
			{ListID: 3, ListName: "Horror", Error: "radarr unreachable"},
		},
	}, true)
	app.recordAutomateRunSummaryLocked(AutomateRunSummary{
		RunID:        "run-5-live",
		Timestamp:    "2026-12-03T08:40:00Z",
		Trigger:      "schedule",
		Mode:         "LIVE",
		TotalOrdered: 1,
		ListResults: []AutomateListRunResult{
			{ListID: 4, ListName: "Action", OrderedCount: 1, DeliveredCount: 1},
		},
	}, true)
	app.recordAutomateRunSummaryLocked(AutomateRunSummary{
		RunID:        "run-6-live",
		Timestamp:    "2026-12-03T08:50:00Z",
		Trigger:      "schedule",
		Mode:         "LIVE",
		TotalOrdered: 1,
		ListResults: []AutomateListRunResult{
			{ListID: 5, ListName: "Drama", OrderedCount: 1, DeliveredCount: 1},
		},
	}, true)
	app.recordAutomateRunSummaryLocked(AutomateRunSummary{
		RunID:        "run-7-live",
		Timestamp:    "2026-12-03T09:00:00Z",
		Trigger:      "schedule",
		Mode:         "LIVE",
		TotalOrdered: 2,
		ListResults: []AutomateListRunResult{
			{ListID: 6, ListName: "Comedy", OrderedCount: 2, DeliveredCount: 2},
		},
	}, true)
	app.mu.Unlock()

	// With DebugAndSimulate=false: simulated run-2-sim is filtered out, and newest 5 live runs remain.
	stOffRec := httptest.NewRecorder()
	mux.ServeHTTP(stOffRec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if stOffRec.Code != http.StatusOK {
		t.Fatalf("GET /api/state failed: %d", stOffRec.Code)
	}
	var stOff StateResponse
	if err := json.Unmarshal(stOffRec.Body.Bytes(), &stOff); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	if len(stOff.RecentAutomateRuns) != 5 {
		t.Fatalf("expected 5 recent runs (capped), got %d", len(stOff.RecentAutomateRuns))
	}
	if stOff.RecentAutomateRuns[0].RunID != "run-7-live" || stOff.RecentAutomateRuns[0].StatusTone != "success" {
		t.Fatalf("expected newest run-7-live success first, got %+v", stOff.RecentAutomateRuns[0])
	}
	for _, run := range stOff.RecentAutomateRuns {
		if run.Simulated || run.DryRun || run.RunID == "run-2-sim" {
			t.Fatalf("expected simulated/dry-run filtered when DebugAndSimulate=false, got %+v", run)
		}
		if run.RunID == "run-3-warn" && (run.StatusTone != "warning" || run.DeletedCount != 2 || run.ReplacementsCount != 1) {
			t.Fatalf("expected warning tone + counts on run-3-warn, got %+v", run)
		}
		if run.RunID == "run-4-err" && run.StatusTone != "error" {
			t.Fatalf("expected error tone on run-4-err, got %+v", run)
		}
	}

	// With DebugAndSimulate=true: simulated runs are visible in StateResponse (newest 5).
	app.mu.Lock()
	app.state.DebugAndSimulate = true
	app.recordAutomateRunSummaryLocked(AutomateRunSummary{
		RunID:        "run-8-sim-top",
		Timestamp:    "2026-12-03T09:10:00Z",
		Trigger:      "lab_sim",
		Mode:         "DRY RUN",
		DryRun:       true,
		Simulated:    true,
		TotalOrdered: 1,
	}, true)
	app.mu.Unlock()

	stOnRec := httptest.NewRecorder()
	mux.ServeHTTP(stOnRec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	var stOn StateResponse
	if err := json.Unmarshal(stOnRec.Body.Bytes(), &stOn); err != nil {
		t.Fatalf("decode state on: %v", err)
	}
	if len(stOn.RecentAutomateRuns) != 5 || stOn.RecentAutomateRuns[0].RunID != "run-8-sim-top" {
		t.Fatalf("expected run-8-sim-top visible first when DebugAndSimulate=true, got %+v", stOn.RecentAutomateRuns)
	}
}

func TestAtomicStatePersistenceBackupRecoveryAndCoalescedFlush(t *testing.T) {
	app := newTestAppForAutomate(t)

	app.mu.Lock()
	app.state.MDBListAPIKey = "mdb-key-v1"
	raw1, err := app.serializeStateLocked()
	app.mu.Unlock()
	if err != nil {
		t.Fatalf("serialize v1 failed: %v", err)
	}
	app.writeSerializedState(raw1)

	app.mu.Lock()
	app.state.MDBListAPIKey = "mdb-key-v2"
	raw2, err := app.serializeStateLocked()
	app.mu.Unlock()
	if err != nil {
		t.Fatalf("serialize v2 failed: %v", err)
	}
	app.writeSerializedState(raw2)

	bakBytes, err := os.ReadFile(app.statePath + ".bak")
	if err != nil {
		t.Fatalf("expected backup state file to exist: %v", err)
	}
	if !strings.Contains(string(bakBytes), "mdb-key-v1") {
		t.Fatalf("expected backup file to hold prior v1 state, got %s", string(bakBytes))
	}

	// Corrupt primary state.json and confirm loadState falls back cleanly to state.json.bak
	if err := os.WriteFile(app.statePath, []byte("{corrupt json"), 0o600); err != nil {
		t.Fatalf("corrupt primary failed: %v", err)
	}
	appRecovered := &App{
		statePath: app.statePath,
		logPath:   app.logPath,
		logger:    hclog.NewNullLogger(),
		state: PluginState{
			Rules: make(map[int]*ListSyncRule),
		},
	}
	appRecovered.loadState()
	if appRecovered.state.MDBListAPIKey != "mdb-key-v1" {
		t.Fatalf("expected recovery from .bak to restore mdb-key-v1, got %q", appRecovered.state.MDBListAPIKey)
	}

	// Verify markStateDirtyLocked + Shutdown flushes dirty state immediately
	app.mu.Lock()
	app.state.MDBListAPIKey = "mdb-key-v3"
	app.markStateDirtyLocked()
	app.mu.Unlock()

	app.Shutdown()
	finalBytes, err := os.ReadFile(app.statePath)
	if err != nil {
		t.Fatalf("read flushed state failed: %v", err)
	}
	if !strings.Contains(string(finalBytes), "mdb-key-v3") {
		t.Fatalf("expected Shutdown to flush mdb-key-v3, got %s", string(finalBytes))
	}
}

func TestPooledArrClientAndMockPreservation(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.httpCli = &http.Client{
		Transport: &http.Transport{MaxIdleConnsPerHost: 4},
		Timeout:   15 * time.Second,
	}

	std1 := app.buildArrHTTPClient(false)
	std2 := app.buildArrHTTPClient(false)
	insec := app.buildArrHTTPClient(true)
	if std1 != std2 {
		t.Fatalf("expected pooled standard Arr client reuse")
	}
	if std1 == insec {
		t.Fatalf("expected separate standard vs insecure Arr pooled clients")
	}
	tr, ok := std1.Transport.(*http.Transport)
	if !ok || tr.MaxIdleConnsPerHost <= 0 {
		t.Fatalf("expected pooled *http.Transport with KeepAlive connections")
	}

	// Non-*http.Transport mocks (e.g. httptest roundTripFunc) must still be honored
	mockTransport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, context.Canceled
	})
	app.httpCli = &http.Client{Transport: mockTransport}
	if got := app.buildArrHTTPClient(false); got != app.httpCli {
		t.Fatalf("expected custom mock httpCli transport to be preserved")
	}
}

func TestSiloMovieLookupCacheAndInvalidation(t *testing.T) {
	var hits int
	var lastMediaType string
	app := newTestAppForAutomate(t)
	app.state.SiloBaseURL = "http://silo.local"
	app.state.SiloAPIKey = "silo-test-key"
	app.siloCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/api/v2/admin/catalog/items" {
				hits++
				lastMediaType = r.URL.Query().Get("type")
				body := `{"items":[{"content_id":"mov-99","type":"movie","title":"The Matrix","year":1999,"tmdb_id":"603"}],"page":{"has_more":false,"next_cursor":""}}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		}),
	}

	lk1, err := app.buildSiloMovieCatalogLookup(context.Background(), nil)
	if err != nil {
		t.Fatalf("first lookup failed: %v", err)
	}
	if hits != 1 || lastMediaType != "movie" || lk1.ByTMDB[603] != "mov-99" {
		t.Fatalf("unexpected first lookup result: hits=%d type=%q lk=%+v", hits, lastMediaType, lk1.ByTMDB)
	}

	// Second call within 25s hits RAM cache
	lk2, err := app.buildSiloMovieCatalogLookup(context.Background(), nil)
	if err != nil || hits != 1 || lk2.ByTMDB[603] != "mov-99" {
		t.Fatalf("expected cached lookup with hits=1, got hits=%d err=%v", hits, err)
	}

	// Invalidation forces fresh query on next call
	app.invalidateSiloMovieLookupCache()
	if _, err := app.buildSiloMovieCatalogLookup(context.Background(), nil); err != nil || hits != 2 {
		t.Fatalf("expected cache miss after invalidation (hits=2), got hits=%d err=%v", hits, err)
	}

	// Fresh helper bypasses cache
	if _, err := app.buildSiloMovieCatalogLookupFresh(context.Background(), nil); err != nil || hits != 3 {
		t.Fatalf("expected fresh lookup bypass (hits=3), got hits=%d err=%v", hits, err)
	}
}

func TestWatchlistMDBListAtUsernameURL(t *testing.T) {
	wl := MDBListMeta{ID: WatchlistListID, Category: "watchlist", Name: "Watchlist"}
	if got := BuildMDBListWebURL(wl, "testuser"); got != "https://mdblist.com/@testuser/watchlist" {
		t.Fatalf("expected @testuser watchlist URL, got %q", got)
	}
	if got := BuildMDBListWebURL(wl, "@testuser"); got != "https://mdblist.com/@testuser/watchlist" {
		t.Fatalf("expected stripped single @ watchlist URL, got %q", got)
	}
	wlWithMeta := MDBListMeta{ID: WatchlistListID, Category: "watchlist", UserName: "metauser"}
	if got := BuildMDBListWebURL(wlWithMeta, ""); got != "https://mdblist.com/@metauser/watchlist" {
		t.Fatalf("expected fallback to meta.UserName, got %q", got)
	}
	if got := BuildMDBListWebURL(wl, ""); got != "https://mdblist.com" {
		t.Fatalf("expected root mdblist.com fallback when username empty, got %q", got)
	}
	reg := MDBListMeta{ID: 42, Category: "own", UserName: "creator", Slug: "sci-fi"}
	if got := BuildMDBListWebURL(reg, "testuser"); got != "https://mdblist.com/lists/creator/sci-fi" {
		t.Fatalf("expected normal list URL, got %q", got)
	}
}

func TestSyncAllEnabledDeduplicatesDuplicateListIDs(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.state.MDBListAPIKey = "mdb-key"
	app.state.SiloAPIKey = "silo-key"
	posterOff := false
	app.state.PosterSettings.EnabledByDefault = &posterOff
	app.state.CachedLists = []MDBListMeta{{ID: 42, Name: "Favorites", Category: "own"}}
	app.state.Rules = map[int]*ListSyncRule{
		42:  {ListID: 42, Enabled: true, LibraryIDs: []string{"lib-1"}},
		999: {ListID: 42, Enabled: true, LibraryIDs: []string{"lib-1"}},
	}

	var mdblistFetchCount int
	var siloCollectionCreateCount int
	app.httpCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/lists/42/items") {
				mdblistFetchCount++
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"movies":[],"shows":[]}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`[]`)),
			}, nil
		}),
	}
	app.siloCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/collections") && !strings.Contains(r.URL.Path, "/items"):
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"collections":[]}`)),
				}, nil
			case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/catalog/items"):
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"items":[],"page":{"has_more":false}}`)),
				}, nil
			case r.Method == http.MethodPost && r.URL.Path == "/api/v2/admin/collections":
				siloCollectionCreateCount++
				return &http.Response{
					StatusCode: http.StatusCreated,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"id":"col-42"}`)),
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"items":[],"page":{"has_more":false}}`)),
				}, nil
			}
		}),
	}

	if err := app.SyncAllEnabled(context.Background(), 0, "manual"); err != nil {
		t.Fatalf("SyncAllEnabled failed: %v", err)
	}
	if mdblistFetchCount != 1 {
		t.Fatalf("expected deduplicated SyncAllEnabled to fetch list 42 once, got %d", mdblistFetchCount)
	}
	if siloCollectionCreateCount != 1 {
		t.Fatalf("expected collection for list 42 created once, got %d", siloCollectionCreateCount)
	}
}

func TestAutomateStatsRollingWindowsFrontCardVisibilityAndSimExclusion(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.state.CachedLists = []MDBListMeta{
		{ID: 101, Name: "Action Picks", Category: "own"},
		{ID: 202, Name: "Sci-Fi Classics", Category: "own"},
	}
	app.state.Rules[101] = &ListSyncRule{ListID: 101, AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true}
	app.state.Rules[202] = &ListSyncRule{ListID: 202, AutomateID: 2, AutomateEnabled: false}

	now := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)

	// Record real activity across distinct rolling buckets.
	app.mu.Lock()
	// 0d (today -> 24h, 7d, 30d, 365d, all_time)
	app.recordAutomateStatEventLocked(now, 101, AutomateStatCounters{
		OrderedCount: 2, DeliveredCount: 2, WatchedCount: 1, DeletedWatchedCount: 1, FreedBytes: 5_000_000_000, FillUpCount: 1, SkippedCount: 4,
	})
	// 3d ago (-> 7d, 30d, 365d, all_time)
	app.recordAutomateStatEventLocked(now.Add(-3*24*time.Hour), 101, AutomateStatCounters{
		OrderedCount: 3, DeliveredCount: 2, WatchedCount: 1, SkippedCount: 2,
	})
	// 18d ago (-> 30d, 365d, all_time)
	app.recordAutomateStatEventLocked(now.Add(-18*24*time.Hour), 202, AutomateStatCounters{
		OrderedCount: 1, DeliveredCount: 1, DeletedWatchedCount: 1, FreedBytes: 2_500_000_000,
	})
	// 120d ago (-> 365d, all_time)
	app.recordAutomateStatEventLocked(now.Add(-120*24*time.Hour), 202, AutomateStatCounters{
		OrderedCount: 4, DeliveredCount: 4, WatchedCount: 4,
	})
	// 420d ago -> archived into ArchiveAllTime / ArchiveListAllTime when pruned
	app.recordAutomateStatEventLocked(now.Add(-420*24*time.Hour), 202, AutomateStatCounters{
		OrderedCount: 10, DeliveredCount: 9,
	})
	app.pruneAutomateStatsLocked(now)
	ov := app.buildAutomateStatsOverviewLocked(now)
	app.mu.Unlock()

	if !ov.ShowFrontCard {
		t.Fatalf("expected show_front_card=true with real activity inside 30d")
	}
	if got := ov.Windows["24h"].OrderedCount; got != 2 {
		t.Fatalf("24h ordered_count: want 2, got %d", got)
	}
	if got := ov.Windows["7d"].OrderedCount; got != 5 {
		t.Fatalf("7d ordered_count: want 5, got %d", got)
	}
	if got := ov.Windows["30d"].OrderedCount; got != 6 || ov.Windows["30d"].FreedBytes != 7_500_000_000 {
		t.Fatalf("30d totals mismatch: %+v", ov.Windows["30d"])
	}
	if got := ov.Windows["365d"].OrderedCount; got != 10 {
		t.Fatalf("365d ordered_count: want 10, got %d", got)
	}
	if got := ov.Windows["all_time"].OrderedCount; got != 20 || ov.Windows["all_time"].DeliveredCount != 18 {
		t.Fatalf("all_time archived rollup mismatch: %+v", ov.Windows["all_time"])
	}
	if ov.Windows["24h"].WatchThroughPct != 50.0 {
		t.Fatalf("expected 50%% watch_through_pct for 1/2 delivered, got %.1f", ov.Windows["24h"].WatchThroughPct)
	}

	// Simulated lab event must NEVER pollute real AutomateStats.
	app.mu.Lock()
	app.state.DebugAndSimulate = true
	app.mu.Unlock()
	if _, err := app.LabSimulateScenario(context.Background(), "mark_watched", 101, 0); err != nil {
		t.Fatalf("LabSimulateScenario failed: %v", err)
	}
	app.mu.RLock()
	ovAfterSim := app.buildAutomateStatsOverviewLocked(now)
	app.mu.RUnlock()
	if ovAfterSim.Windows["all_time"].OrderedCount != 20 || ovAfterSim.Windows["all_time"].WatchedCount != 6 {
		t.Fatalf("simulated lab event mutated real stats: %+v", ovAfterSim.Windows["all_time"])
	}

	// Verify 30d expiry: when advancing 45 days forward with no new activity, show_front_card becomes false.
	futureNow := now.Add(45 * 24 * time.Hour)
	app.mu.RLock()
	ovExpired := app.buildAutomateStatsOverviewLocked(futureNow)
	app.mu.RUnlock()
	if ovExpired.ShowFrontCard {
		t.Fatalf("expected show_front_card=false when last real activity was >30 days ago")
	}

	// Verify GET /api/automate/statistics endpoint responds 200 with gzip/JSON overview.
	mux := app.buildHTTPMux()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/automate/statistics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/automate/statistics status=%d", rec.Code)
	}
	var endpointOv AutomateStatsOverview
	if err := json.Unmarshal(rec.Body.Bytes(), &endpointOv); err != nil {
		t.Fatalf("decode statistics response failed: %v", err)
	}
	if endpointOv.Windows["all_time"].OrderedCount != 20 {
		t.Fatalf("expected statistics endpoint all_time ordered_count=20, got %+v", endpointOv.Windows["all_time"])
	}
}

func TestAutomateImportBlockedRecoveryAndQuarantineFillUp(t *testing.T) {
	var (
		mu              sync.Mutex
		queueDeletes    []string
		searchCommands  []int
		deletedMovies   []int
		addedTMDBs      []int
		stage           = 1
		radarrMovies    = []radarrMovieRecord{{ID: 101, Title: "Blocked Film", Year: 1998, TMDBID: 555, Monitored: true, HasFile: false, Tags: []int{42}}}
		nextRadarrMovID = 102
	)

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		st := stage
		movs := append([]radarrMovieRecord(nil), radarrMovies...)
		mu.Unlock()

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":42,"label":"nexus-automate"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/tag/detail":
			_, _ = w.Write([]byte(`[{"id":42,"label":"nexus-automate","movieIds":[101]}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":4,"name":"HD-1080p"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/qualityprofile/schema":
			_, _ = w.Write([]byte(`{"name":"","upgradeAllowed":true,"cutoff":7,"items":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"id":1,"path":"/movies","freeSpace":500000000000}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/diskspace":
			_, _ = w.Write([]byte(`[{"path":"/movies","freeSpace":500000000000}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/system/status":
			_, _ = w.Write([]byte(`{"version":"5.0.0"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie":
			_ = json.NewEncoder(w).Encode(movs)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/queue":
			if st <= 3 {
				qID := 900 + st
				_ = json.NewEncoder(w).Encode(map[string]any{
					"records": []map[string]any{{
						"id":                    qID,
						"movieId":               101,
						"title":                 fmt.Sprintf("Blocked.Film.1998.Release.%d", st),
						"size":                  2000000000,
						"sizeleft":              0,
						"status":                "completed",
						"trackedDownloadState":  "importBlocked",
						"trackedDownloadStatus": "warning",
						"statusMessages": []map[string]any{{
							"title":    "Downloaded - Unable to Import Automatically",
							"messages": []string{"Manual Import required"},
						}},
					}},
				})
			} else {
				_, _ = w.Write([]byte(`{"records":[]}`))
			}
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v3/queue/"):
			mu.Lock()
			queueDeletes = append(queueDeletes, r.URL.Path+"?"+r.URL.RawQuery)
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/command":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/command":
			var body struct {
				Name     string `json:"name"`
				MovieIDs []int  `json:"movieIds"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Name == "MoviesSearch" {
				mu.Lock()
				searchCommands = append(searchCommands, body.MovieIDs...)
				mu.Unlock()
			}
			_, _ = w.Write([]byte(`{"id":701,"status":"queued"}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v3/movie/"):
			idStr := strings.TrimPrefix(r.URL.Path, "/api/v3/movie/")
			idInt, _ := strconv.Atoi(idStr)
			mu.Lock()
			deletedMovies = append(deletedMovies, idInt)
			var kept []radarrMovieRecord
			for _, m := range radarrMovies {
				if m.ID != idInt {
					kept = append(kept, m)
				}
			}
			radarrMovies = kept
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie/lookup/tmdb":
			tmdbID, _ := strconv.Atoi(r.URL.Query().Get("tmdbId"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"title":  "FillUp Replacement",
				"year":   1985,
				"tmdbId": tmdbID,
				"imdbId": "tt0088001",
				"status": "released",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/movie":
			var payload struct {
				Title  string `json:"title"`
				Year   int    `json:"year"`
				TMDBID int    `json:"tmdbId"`
				Tags   []int  `json:"tags"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			mu.Lock()
			id := nextRadarrMovID
			nextRadarrMovID++
			addedTMDBs = append(addedTMDBs, payload.TMDBID)
			newRec := radarrMovieRecord{
				ID: id, Title: payload.Title, Year: payload.Year, TMDBID: payload.TMDBID, Monitored: true, Tags: payload.Tags,
			}
			radarrMovies = append(radarrMovies, newRec)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(newRec)
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v2/admin/catalog/items":
			_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
		case r.URL.Path == "/api/v2/libraries":
			_, _ = w.Write([]byte(`{"items":[{"id":"lib-mov","name":"Movies","type":"movies","enabled":true}]}`))
		case r.URL.Path == "/api/v2/admin/collections":
			_, _ = w.Write([]byte(`{"items":[{"id":"col-910","title":"Test Collection","management_key":"mdblist:910"}]}`))
		case r.URL.Path == "/api/v2/admin/collections/col-910/items":
			_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	mdbHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/user" {
			_, _ = w.Write([]byte(`{"user_id":1,"username":"tester","patron_status":"active_patron","plan":"Standard"}`))
			return
		}
		_, _ = w.Write([]byte(`{"movies":[{"id":555,"title":"Blocked Film","release_year":1998,"released":"1998-06-01","ids":{"tmdb":555,"imdb":"tt0555"}},{"id":556,"title":"FillUp Replacement","release_year":1985,"released":"1985-04-01","ids":{"tmdb":556,"imdb":"tt0556"}}],"shows":[],"pagination":{"has_more":false}}`))
	})

	app := newTestAppForAutomate(t)
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Host {
			case "radarr.mock.local":
				radarrHandler.ServeHTTP(rec, r)
			case "mock.silo.local":
				siloHandler.ServeHTTP(rec, r)
			default:
				mdbHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	now := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	app.mu.Lock()
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.MDBListAPIKey = "mdb-key"
	app.state.AutomateDryRun = boolPtr(false)
	app.state.CachedLists = []MDBListMeta{{ID: 910, Name: "Test Collection"}}
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key", DefaultQualityProfileID: 4, DefaultRootFolder: "/movies", GlobalDailyMovieLimit: 10}
	app.state.Rules[910] = &ListSyncRule{ListID: 910, Enabled: true, SiloCollectionID: "col-910", AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true, AutomateDailyLimit: 1}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{ID: "ord-555", CycleID: "c-imp", ListID: 910, AutomateID: 1, Title: "Blocked Film", Year: 1998, TMDBID: 555, RadarrMovieID: 101, ReleaseDate: "1998-06-01", Status: AutomateOrderStatusSearching, OrderedAt: now.Add(-1 * time.Minute).Format(time.RFC3339)},
	}
	app.mu.Unlock()
	_, _ = app.ValidateAllCredentials(context.Background())

	// Poll 1: first importBlocked detected -> blocklist removal + re-search, NOT active downloading.
	if err := app.pollActiveAutomateOrders(context.Background(), now); err != nil {
		t.Fatalf("poll 1 failed: %v", err)
	}
	app.mu.RLock()
	ord1 := app.state.AutomateOrders[0]
	hist1 := append([]AutomateHistoryEntry(nil), app.state.AutomateHistory...)
	app.mu.RUnlock()
	if ord1.Status != AutomateOrderStatusSearching || ord1.BlocklistRetryCount != 1 {
		t.Fatalf("expected searching with BlocklistRetryCount=1 after first importBlocked, got %+v", ord1)
	}
	hasBlockedHist := false
	for _, h := range hist1 {
		if h.Kind == "import_blocked_retry" && h.TMDBID == 555 {
			hasBlockedHist = true
		}
	}
	if !hasBlockedHist {
		t.Fatalf("expected import_blocked_retry history event, got %+v", hist1)
	}

	// Poll 2: second importBlocked retry -> BlocklistRetryCount=2.
	mu.Lock()
	stage = 2
	mu.Unlock()
	if err := app.pollActiveAutomateOrders(context.Background(), now.Add(20*time.Second)); err != nil {
		t.Fatalf("poll 2 failed: %v", err)
	}
	app.mu.RLock()
	ord2 := app.state.AutomateOrders[0]
	app.mu.RUnlock()
	if ord2.BlocklistRetryCount != 2 {
		t.Fatalf("expected BlocklistRetryCount=2 on poll 2, got %d", ord2.BlocklistRetryCount)
	}

	// Poll 3: still importBlocked after max 2 retries -> blocklisted, movie 101 deleted, quarantined (import_failed), Fill-Up orders 556!
	mu.Lock()
	stage = 3
	mu.Unlock()
	if err := app.pollActiveAutomateOrders(context.Background(), now.Add(40*time.Second)); err != nil {
		t.Fatalf("poll 3 failed: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		nAdded := len(addedTMDBs)
		mu.Unlock()
		if nAdded >= 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	app.fillUpMu.Lock()
	app.fillUpMu.Unlock()
	mu.Lock()
	qDels := append([]string(nil), queueDeletes...)
	dMovs := append([]int(nil), deletedMovies...)
	cmds := append([]int(nil), searchCommands...)
	adds := append([]int(nil), addedTMDBs...)
	mu.Unlock()

	if len(qDels) != 3 || !strings.Contains(qDels[0], "removeFromClient=true&blocklist=true&skipRedownload=false") {
		t.Fatalf("expected 3 blocklist queue deletes with required query flags, got %v", qDels)
	}
	if len(cmds) < 2 {
		t.Fatalf("expected follow-up MoviesSearch commands on retries, got %v", cmds)
	}
	if len(dMovs) != 1 || dMovs[0] != 101 {
		t.Fatalf("expected Radarr movie 101 deleted after retries exhausted, got %v", dMovs)
	}
	if len(adds) != 1 || adds[0] != 556 {
		t.Fatalf("expected immediate Fill-Up to add TMDB 556, got %v", adds)
	}

	app.mu.RLock()
	qEntry, okQ := app.state.AutomateQuarantine["movie:555"]
	app.mu.RUnlock()
	if !okQ || qEntry.Reason != AutomateQuarantineReasonImportFailed || qEntry.Strikes != 1 {
		t.Fatalf("expected 7d import_failed quarantine for movie:555, got %+v (exists=%v)", qEntry, okQ)
	}
}

func TestAutomateSilentOrderSearchRetriesAndSiloGraceWindow(t *testing.T) {
	var (
		mu             sync.Mutex
		searchCommands []int
		deletedMovies  []int
		siloHas602     = false
	)

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":42,"label":"nexus-automate"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie":
			_ = json.NewEncoder(w).Encode([]radarrMovieRecord{
				{ID: 201, Title: "Silent Search Movie", Year: 2001, TMDBID: 601, Monitored: true, HasFile: false, Tags: []int{42}},
				{ID: 202, Title: "Downtime Imported", Year: 2002, TMDBID: 602, Monitored: true, HasFile: true, SizeOnDisk: 1200000000, Tags: []int{42}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/queue":
			_, _ = w.Write([]byte(`{"records":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/command":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/history/movie":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/command":
			var body struct {
				Name     string `json:"name"`
				MovieIDs []int  `json:"movieIds"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Name == "MoviesSearch" {
				mu.Lock()
				searchCommands = append(searchCommands, body.MovieIDs...)
				mu.Unlock()
			}
			_, _ = w.Write([]byte(`{"id":801,"status":"queued"}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v3/movie/"):
			idStr := strings.TrimPrefix(r.URL.Path, "/api/v3/movie/")
			idInt, _ := strconv.Atoi(idStr)
			mu.Lock()
			deletedMovies = append(deletedMovies, idInt)
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		has602 := siloHas602
		mu.Unlock()
		switch r.URL.Path {
		case "/api/v2/admin/catalog/items":
			if r.URL.Query().Get("type") == "movie" {
				if has602 {
					_, _ = w.Write([]byte(`{"items":[{"content_id":"mov-602","type":"movie","tmdb_id":"602","status":"matched"}],"page":{"has_more":false}}`))
				} else {
					_, _ = w.Write([]byte(`{"items":[{"content_id":"local-602","type":"movie","title":"Downtime Imported","year":2002,"status":"unmatched"}],"page":{"has_more":false}}`))
				}
			} else {
				_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
			}
		case "/api/v2/libraries":
			_, _ = w.Write([]byte(`{"items":[{"id":"lib-mov","name":"Movies","type":"movies","enabled":true}]}`))
		default:
			_, _ = w.Write([]byte(`{"items":[]}`))
		}
	})

	app := newTestAppForAutomate(t)
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Host {
			case "radarr.mock.local":
				radarrHandler.ServeHTTP(rec, r)
			case "mock.silo.local":
				siloHandler.ServeHTTP(rec, r)
			default:
				rec.WriteHeader(http.StatusOK)
				_, _ = rec.Write([]byte(`{}`))
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	now := time.Date(2026, 12, 3, 19, 0, 0, 0, time.UTC)
	app.mu.Lock()
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.MDBListAPIKey = "mdb-key"
	app.state.Profile = &MDBListProfile{UserID: 1, Username: "tester", IsSupporter: true, Plan: "Standard"}
	app.state.CachedLists = []MDBListMeta{{ID: 920, Name: "Classics"}}
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key", DefaultQualityProfileID: 4, DefaultRootFolder: "/movies"}
	app.state.Rules[920] = &ListSyncRule{ListID: 920, Enabled: true, AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true, AutomateDailyLimit: 5}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{ID: "ord-601", ListID: 920, AutomateID: 1, Title: "Silent Search Movie", Year: 2001, TMDBID: 601, RadarrMovieID: 201, ReleaseDate: "2001-05-01", Status: AutomateOrderStatusSearching, OrderedAt: now.Add(-2 * time.Minute).Format(time.RFC3339)},
		{ID: "ord-602", ListID: 920, AutomateID: 1, Title: "Downtime Imported", Year: 2002, TMDBID: 602, RadarrMovieID: 202, Status: AutomateOrderStatusDownloading, OrderedAt: now.Add(-10 * time.Minute).Format(time.RFC3339)},
	}
	app.mu.Unlock()

	// Poll 1: silent movie 601 gets retry 1; unmatched movie 602 stays in indexing grace window (<15s).
	if err := app.pollActiveAutomateOrders(context.Background(), now); err != nil {
		t.Fatalf("poll 1 failed: %v", err)
	}
	app.mu.RLock()
	o601 := app.state.AutomateOrders[0]
	o602 := app.state.AutomateOrders[1]
	hist1 := append([]AutomateHistoryEntry(nil), app.state.AutomateHistory...)
	app.mu.RUnlock()
	if o601.SearchRetryCount != 1 || o601.Status != AutomateOrderStatusSearching {
		t.Fatalf("expected SearchRetryCount=1 on ord-601, got %+v", o601)
	}
	if o602.Status != AutomateOrderStatusIndexing {
		t.Fatalf("expected ord-602 in indexing grace window instead of immediate completed_unmatched, got %+v", o602)
	}
	for _, h := range hist1 {
		if h.Kind == "completed_unmatched" {
			t.Fatalf("did not expect completed_unmatched during 15s grace window, got %+v", hist1)
		}
	}

	// Poll 2 (+2m): silent movie 601 gets retry 2; Silo now resolves tmdb_id=602 cleanly.
	mu.Lock()
	siloHas602 = true
	mu.Unlock()
	if err := app.pollActiveAutomateOrders(context.Background(), now.Add(2*time.Minute)); err != nil {
		t.Fatalf("poll 2 failed: %v", err)
	}
	app.mu.RLock()
	o601 = app.state.AutomateOrders[0]
	o602 = app.state.AutomateOrders[1]
	app.mu.RUnlock()
	if o601.SearchRetryCount != 2 {
		t.Fatalf("expected SearchRetryCount=2 on ord-601, got %+v", o601)
	}
	if o602.Status != AutomateOrderStatusComplete || o602.SiloContentID != "mov-602" {
		t.Fatalf("expected ord-602 completed once Silo matched TMDB ID, got %+v", o602)
	}

	// Poll 3 (+4m): silent movie 601 exhausted 2 search retries -> deleted + quarantined (not_found).
	if err := app.pollActiveAutomateOrders(context.Background(), now.Add(4*time.Minute)); err != nil {
		t.Fatalf("poll 3 failed: %v", err)
	}
	time.Sleep(30 * time.Millisecond)
	app.fillUpMu.Lock()
	app.fillUpMu.Unlock()
	mu.Lock()
	dels := append([]int(nil), deletedMovies...)
	cmds := append([]int(nil), searchCommands...)
	mu.Unlock()
	if len(cmds) != 2 || cmds[0] != 201 || cmds[1] != 201 {
		t.Fatalf("expected 2 follow-up MoviesSearch commands for radarrMovieID 201, got %v", cmds)
	}
	if len(dels) != 1 || dels[0] != 201 {
		t.Fatalf("expected radarrMovieID 201 deleted after 2 search retries, got %v", dels)
	}
	app.mu.RLock()
	o601 = app.state.AutomateOrders[0]
	qEntry, okQ := app.state.AutomateQuarantine["movie:601"]
	app.mu.RUnlock()
	if o601.Status != AutomateOrderStatusUnavailable || !okQ || qEntry.Reason != AutomateQuarantineReasonNotFound || qEntry.Strikes != 1 {
		t.Fatalf("expected unavailable order + not_found quarantine strike 1, got ord=%+v q=%+v", o601, qEntry)
	}
}

func TestAutomateTwoTierQuarantineAndNewReleaseProtection(t *testing.T) {
	app := newTestAppForAutomate(t)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	app.mu.Lock()
	defer app.mu.Unlock()

	// 1. Unreleased future movie: NEVER placed into quarantine.
	app.recordAutomateQuarantineLocked("movie", 8001, "Future Movie", 2027, 10, "Upcoming", AutomateQuarantineReasonNotFound, "2027-02-01", now)
	if app.isTMDBOnUnavailableCooldownLocked(8001, now) {
		t.Fatalf("future unreleased movie must never enter quarantine")
	}

	// 2. Brand-new release (10 days old <= 45d): capped at 24h even on strike 2+.
	app.recordAutomateQuarantineLocked("movie", 8002, "Fresh Release", 2026, 10, "New Movies", AutomateQuarantineReasonNotFound, "2026-11-23", now)
	app.recordAutomateQuarantineLocked("movie", 8002, "Fresh Release", 2026, 10, "New Movies", AutomateQuarantineReasonNotFound, "2026-11-23", now.Add(25*time.Hour))
	qFresh := app.state.AutomateQuarantine["movie:8002"]
	if qFresh.Strikes != 1 {
		t.Fatalf("new release <=45d must stay at strike 1 / 24h cap without escalating to 7d/30d, got %+v", qFresh)
	}
	if !app.isTMDBOnUnavailableCooldownLocked(8002, now.Add(48*time.Hour)) {
		t.Fatalf("expected fresh release to be within 24h pause right after second attempt")
	}
	if app.isTMDBOnUnavailableCooldownLocked(8002, now.Add(50*time.Hour)) {
		t.Fatalf("expected fresh release 24h pause to expire cleanly after 24h")
	}

	// 3. Catalog movie (>45d old): Strike 1 = 7d, Strike 2 = 30d, cleared on delivery.
	app.recordAutomateQuarantineLocked("movie", 8003, "Catalog Movie", 2015, 10, "Top Movies", AutomateQuarantineReasonNotFound, "2015-05-01", now)
	if !app.isTMDBOnUnavailableCooldownLocked(8003, now.Add(6*24*time.Hour)) {
		t.Fatalf("strike 1 quarantine must still block at day 6")
	}
	if app.isTMDBOnUnavailableCooldownLocked(8003, now.Add(8*24*time.Hour)) {
		t.Fatalf("strike 1 7-day quarantine must expire by day 8")
	}
	app.recordAutomateQuarantineLocked("movie", 8003, "Catalog Movie", 2015, 10, "Top Movies", AutomateQuarantineReasonImportFailed, "2015-05-01", now.Add(8*24*time.Hour))
	if qCat := app.state.AutomateQuarantine["movie:8003"]; qCat.Strikes != 2 {
		t.Fatalf("expected strike 2 for catalog movie, got %+v", qCat)
	}
	if !app.isTMDBOnUnavailableCooldownLocked(8003, now.Add(28*24*time.Hour)) {
		t.Fatalf("strike 2 30-day quarantine must still block 20 days later")
	}
	app.clearAutomateQuarantineLocked("movie", 8003)
	if app.isTMDBOnUnavailableCooldownLocked(8003, now.Add(28*24*time.Hour)) {
		t.Fatalf("quarantine must clear immediately when title succeeds")
	}
}

func TestRadarrProfileBuilderCreateUpdateAndCopyFormats(t *testing.T) {
	var (
		mu              sync.Mutex
		existingProfile map[string]any
		lastMethod      string
		lastPayload     map[string]any
	)

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/qualityprofile/schema":
			_, _ = w.Write([]byte(`{
				"name": "",
				"upgradeAllowed": false,
				"cutoff": 1,
				"language": {"id": 1, "name": "English"},
				"items": [
					{"quality": {"id": 1, "name": "SDTV"}, "items": [], "allowed": false},
					{"quality": {"id": 4, "name": "WEBDL-720p"}, "items": [], "allowed": false},
					{"quality": {"id": 5, "name": "WEBDL-1080p"}, "items": [], "allowed": false},
					{"quality": {"id": 9, "name": "Bluray-2160p"}, "items": [], "allowed": false}
				]
			}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/qualityprofile":
			profiles := []map[string]any{
				{
					"id":                    4,
					"name":                  "TRaSH-1080p",
					"upgradeAllowed":        true,
					"cutoff":                5,
					"minFormatScore":        10,
					"cutoffFormatScore":     1000,
					"minUpgradeFormatScore": 50,
					"language":              map[string]any{"id": 1, "name": "Original"},
					"formatItems": []map[string]any{
						{"format": 77, "name": "x265 (no HDR)", "score": -10000},
					},
				},
			}
			mu.Lock()
			if existingProfile != nil {
				profiles = append(profiles, existingProfile)
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(profiles)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/customformat":
			_, _ = w.Write([]byte(`[{"id": 77, "name": "x265 (no HDR)"}]`))
		case (r.Method == http.MethodPost && r.URL.Path == "/api/v3/qualityprofile") || (r.Method == http.MethodPut && r.URL.Path == "/api/v3/qualityprofile/12"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["id"] = 12
			mu.Lock()
			lastMethod = r.Method + " " + r.URL.Path
			lastPayload = body
			existingProfile = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 12, "name": "Nexus Automate"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	app := newTestAppForAutomate(t)
	app.httpCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			radarrHandler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}
	app.mu.Lock()
	app.state.MDBListAPIKey = "mdb-key"
	app.state.Profile = &MDBListProfile{UserID: 1, Username: "tester", IsSupporter: true, Plan: "Standard"}
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key", DefaultQualityProfileID: 4, DefaultRootFolder: "/movies"}
	app.mu.Unlock()

	mux := app.buildHTTPMux()

	// 1. Create "Nexus Automate" copying Custom Formats from profile 4 and setting as default.
	reqBody := `{"min_quality":"WEBDL-720p","max_quality":"WEBDL-1080p","allow_upgrades":true,"copy_from_profile_id":4,"set_as_default":true}`
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/automate/radarr/profile", strings.NewReader(reqBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/automate/radarr/profile status=%d body=%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	m1 := lastMethod
	p1 := lastPayload
	mu.Unlock()
	if m1 != "POST /api/v3/qualityprofile" || p1["name"] != "Nexus Automate" {
		t.Fatalf("expected POST create Nexus Automate profile, got method=%s payload=%+v", m1, p1)
	}
	if jsonNumberToInt(p1["cutoff"]) != 5 || jsonNumberToInt(p1["minFormatScore"]) != 10 {
		t.Fatalf("expected cutoff=5 and copied minFormatScore=10, got %+v", p1)
	}
	items, _ := p1["items"].([]any)
	if len(items) != 4 || items[0].(map[string]any)["allowed"] != false || items[1].(map[string]any)["allowed"] != true || items[2].(map[string]any)["allowed"] != true || items[3].(map[string]any)["allowed"] != false {
		t.Fatalf("unexpected enabled quality range: %+v", items)
	}
	app.mu.RLock()
	defID := app.state.Radarr.DefaultQualityProfileID
	app.mu.RUnlock()
	if defID != 12 {
		t.Fatalf("expected default_quality_profile_id updated to 12, got %d", defID)
	}

	// 2. Update existing "Nexus Automate" profile via PUT.
	reqUpdate := `{"min_quality":"WEBDL-720p","max_quality":"WEBDL-720p","allow_upgrades":false,"copy_from_profile_id":0,"set_as_default":false}`
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/automate/radarr/profile", strings.NewReader(reqUpdate)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("second POST /api/automate/radarr/profile status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	mu.Lock()
	m2 := lastMethod
	mu.Unlock()
	if m2 != "PUT /api/v3/qualityprofile/12" {
		t.Fatalf("expected PUT update on existing profile 12, got %s", m2)
	}
}

func TestMDBListOpenRedirectAndFreeTierSoftLock(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.mu.Lock()
	app.state.MDBListAPIKey = "mdb-key"
	app.state.Profile = &MDBListProfile{
		UserID:      99,
		Username:    "free-user",
		IsSupporter: false,
		Plan:        "Free",
	}
	app.mu.Unlock()

	mux := app.buildHTTPMux()

	// 1. Safe /api/mdblist/open serves 200 OK HTML trampoline strictly for https://mdblist.com/...
	for _, tc := range []struct {
		target string
		code   int
		loc    string
	}{
		{"/lists/top", http.StatusOK, "https://mdblist.com/lists/top"},
		{"https://mdblist.com/lists/user/123", http.StatusOK, "https://mdblist.com/lists/user/123"},
		{"https://evil.com/phish", http.StatusBadRequest, ""},
		{"http://mdblist.com/lists/top", http.StatusBadRequest, ""},
		{"//evil.com/lists", http.StatusBadRequest, ""},
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/mdblist/open?url="+url.QueryEscape(tc.target), nil))
		if rec.Code != tc.code {
			t.Fatalf("GET /api/mdblist/open?url=%s status=%d want=%d body=%s", tc.target, rec.Code, tc.code, rec.Body.String())
		}
		if tc.loc != "" {
			ct := rec.Header().Get("Content-Type")
			if !strings.Contains(ct, "text/html") {
				t.Fatalf("GET /api/mdblist/open?url=%s content-type=%q want text/html", tc.target, ct)
			}
			bodyStr := rec.Body.String()
			if !strings.Contains(bodyStr, "window.location.replace") || !strings.Contains(bodyStr, tc.loc) {
				t.Fatalf("GET /api/mdblist/open?url=%s expected HTML trampoline to %q, got body=%s", tc.target, tc.loc, bodyStr)
			}
		}
	}

	// 2. Free-tier soft lock rejects all Sync and Automate mutations with 403 Forbidden.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPut, "/api/rules", `{"rules":[]}`},
		{http.MethodPost, "/api/sync", `{}`},
		{http.MethodPut, "/api/automate/config", `{"pause_enabled":false}`},
		{http.MethodPut, "/api/automate/rule", `{"list_id":1,"automate_enabled":true}`},
		{http.MethodPost, "/api/automate/run", `{}`},
		{http.MethodPost, "/api/automate/radarr/profile", `{"min_quality":"WEBDL-720p","max_quality":"WEBDL-1080p"}`},
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("Free-tier %s %s status=%d want=403 body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestAutomateTimingArchiveAndStage2Refinement(t *testing.T) {
	app := newTestAppForAutomate(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	app.mu.Lock()
	est0, per0 := app.estimateListJobSecondsLocked(101, 2)
	if per0 != float64(ColdStartSecondsPerTitle) || est0 != float64(2*ColdStartSecondsPerTitle) {
		app.mu.Unlock()
		t.Fatalf("expected cold-start baseline 720s/title (1440s for 2 titles), got per=%.1f est=%.1f", per0, est0)
	}

	// Record completed deliveries for List 101 (4K Remux, 30m each) and List 102 (1080p Web, 5m each).
	o1 := AutomateOrderRecord{
		ID: "ord-t1", ListID: 101, TMDBID: 1, RadarrMovieID: 11,
		Status: AutomateOrderStatusComplete, QualityTier: timingQuality2160pRemux,
		OrderedAt: now.Add(-30 * time.Minute).Format(time.RFC3339), DeliveredAt: now.Format(time.RFC3339),
	}
	o2 := AutomateOrderRecord{
		ID: "ord-t2", ListID: 101, TMDBID: 2, RadarrMovieID: 12,
		Status: AutomateOrderStatusComplete, QualityTier: timingQuality2160pRemux,
		OrderedAt: now.Add(-60 * time.Minute).Format(time.RFC3339), DeliveredAt: now.Add(-30 * time.Minute).Format(time.RFC3339),
	}
	app.recordOrderDeliveryTimingLocked(o1, []AutomateOrderRecord{o1, o2}, now)
	app.recordOrderDeliveryTimingLocked(AutomateOrderRecord{
		ID: "ord-t3", ListID: 102, TMDBID: 3, RadarrMovieID: 13,
		Status: AutomateOrderStatusComplete, QualityTier: timingQuality1080pWeb,
		OrderedAt: now.Add(-5 * time.Minute).Format(time.RFC3339), DeliveredAt: now.Format(time.RFC3339),
	}, nil, now)

	arch := app.state.AutomateTimingArchive
	if arch.SampleCount != 2 {
		app.mu.Unlock()
		t.Fatalf("expected 2 timing samples, got %d", arch.SampleCount)
	}
	if _, ok := arch.QualityTiers[timingQuality2160pRemux]; !ok {
		app.mu.Unlock()
		t.Fatalf("expected quality tier %s recorded", timingQuality2160pRemux)
	}
	if _, ok := arch.QualityTiers[timingQuality1080pWeb]; !ok {
		app.mu.Unlock()
		t.Fatalf("expected quality tier %s recorded", timingQuality1080pWeb)
	}
	blended101 := app.blendedSecondsPerTitleLocked(101)
	blended102 := app.blendedSecondsPerTitleLocked(102)
	if blended101 <= blended102 {
		app.mu.Unlock()
		t.Fatalf("expected 4K Remux list 101 blended duration (%.1fs) > 1080p Web list 102 (%.1fs)", blended101, blended102)
	}
	archCopy := app.state.AutomateTimingArchive
	app.mu.Unlock()

	// Stage 2: Queue timeleft refines active remaining seconds accurately.
	if sec, ok := parseRadarrTimeLeftSeconds("01:02:03"); !ok || sec != 3723 {
		t.Fatalf("parseRadarrTimeLeftSeconds failed: ok=%v sec=%.1f", ok, sec)
	}
	if got := classifyQualityTier("Bluray-2160p Remux", "", 0); got != timingQuality2160pRemux {
		t.Fatalf("classifyQualityTier 2160p Remux=%q", got)
	}
	if got := classifyQualityTier("WEBDL-1080p", "", 0); got != timingQuality1080pWeb {
		t.Fatalf("classifyQualityTier 1080p Web=%q", got)
	}
	remSec, activeCnt := refineInFlightJobRemainingSeconds(
		[]AutomateOrderRecord{{ID: "ord-q1", ListID: 101, RadarrMovieID: 11, Status: AutomateOrderStatusDownloading}},
		map[int]radarrQueueRecord{11: {MovieID: 11, TimeLeft: "00:15:00", SizeLeft: 1024}},
		archCopy,
		101,
		blended101,
	)
	// Expected: 900s download + ~90s unpack/import/index buffer = ~990s.
	if activeCnt != 1 || remSec < 950 || remSec > 1050 {
		t.Fatalf("expected refined remaining ~990s for 15m queue timeleft, got active=%d rem=%.1fs", activeCnt, remSec)
	}
}

func TestAdaptiveSchedulerWindowCarryOverAndCutoff(t *testing.T) {
	// 1. Adaptive spacing across Quiet Hours OFF (24h) vs Quiet Hours ON (16h active window).
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	cfg24h := AutomateGlobalConfig{PauseEnabled: false}
	gap24h := computeAdaptivePacerGapInTZ(now, cfg24h, 14, 0, "UTC")
	cfgQuiet := AutomateGlobalConfig{PauseEnabled: true, StartHour: 17, DurationHours: 8, PauseStartLocal: "17:00", PauseEndLocal: "01:00"}
	gapQuiet := computeAdaptivePacerGapInTZ(now, cfgQuiet, 14, 0, "UTC")
	if gapQuiet >= gap24h {
		t.Fatalf("expected tighter active-window gap with Quiet Hours ON (%s) vs 24h OFF (%s)", gapQuiet, gap24h)
	}

	// 2. Carry-over promotion + Quiet Hours cut-off guard (heavy carry-over deferred when < est, shorter list runs).
	app := newTestAppForAutomate(t)
	app.mu.Lock()
	app.state.DateTimeSettings = &DateTimeSettings{Timezone: "UTC"}
	app.state.AutomateConfig = cfgQuiet
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://mock.local", APIKey: "k", GlobalDailyMovieLimit: 10}
	app.state.Rules = map[int]*ListSyncRule{
		1: {ListID: 1, Enabled: true, AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true, AutomateDailyLimit: 3, AutomatePriority: 3},
		2: {ListID: 2, Enabled: true, AutomateID: 2, AutomateEnabled: true, AutomateConfigured: true, AutomateDailyLimit: 1, AutomatePriority: 3},
	}
	app.state.CachedLists = []MDBListMeta{
		{ID: 1, Name: "Heavy List", Category: "own"},
		{ID: 2, Name: "Fast List", Category: "own"},
	}
	app.state.AutomateTimingArchive = AutomateTimingArchive{
		GlobalAvgSecondsPerTitle: 1800,
		SampleCount:              10,
		Lists: map[int]*AutomateListTimingRollup{
			1: {ListID: 1, EMASecondsPerTitle: 1800, SampleCount: 10, CompletedJobs: 3}, // 3 * 1800s = 90m needed
			2: {ListID: 2, EMASecondsPerTitle: 300, SampleCount: 10, CompletedJobs: 3},  // 1 * 300s = 5m needed
		},
		QualityTiers: map[string]*AutomateQualityTierTiming{},
	}
	// Simulate day transition promoting incomplete active list #1 to carry-over.
	app.state.AutomatePacer.LastActiveWindowDay = "2026-12-03"
	promoted := app.promoteYesterdayCarryOverLocked(now, time.UTC)
	if len(promoted) == 0 || !app.state.PendingCarryOver[1] {
		app.mu.Unlock()
		t.Fatalf("expected yesterday uncompleted list #1 promoted to PendingCarryOver, promoted=%v", promoted)
	}
	app.mu.Unlock()

	// At 16:40 UTC (20m before 17:00 Quiet Hours), Heavy List #1 (90m) cannot fit -> Fast List #2 (5m) should fit/run OR be selected instead, and List #1 remains in PendingCarryOver.
	nearQuiet := time.Date(2026, 12, 4, 16, 40, 0, 0, time.UTC)
	// Use DryRun or observe pacer selection without external Arr calls by checking cutoff branch before ExecuteAutomateListRun.
	// Since ExecuteAutomateListRun will run asynchronously against unconfigured httpCli on List #2, stub app.httpCli cleanly.
	app.httpCli = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusOK)
		_, _ = rec.WriteString(`[]`)
		return rec.Result(), nil
	})}

	app.runPacerTick(context.Background(), nearQuiet)

	app.mu.RLock()
	carry1 := app.state.PendingCarryOver[1]
	lastRunID := app.state.AutomatePacer.LastRunListID
	app.mu.RUnlock()
	if !carry1 {
		t.Fatalf("expected Heavy List #1 to remain flagged in PendingCarryOver when too close to Quiet Hours")
	}
	if lastRunID != 2 {
		t.Fatalf("expected shorter Fast List #2 to be picked before Quiet Hours cut-off, got LastRunListID=%d", lastRunID)
	}
}

func TestFoolproofQuietHoursAndKeepExpireConfigAPI(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.loadState()
	mux := app.buildHTTPMux()

	// Update Quiet Hours using dropdown fields (start_hour=22, duration_hours=6 -> 22:00..04:00) + Keep & Expire.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/automate/config", strings.NewReader(`{
		"automate_config": {
			"pause_enabled": true,
			"start_hour": 22,
			"duration_hours": 6,
			"min_keep_days": 3,
			"unwatched_expire_days": 14
		}
	}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/automate/config failed: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		AutomateConfig AutomateGlobalConfig `json:"automate_config"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	cfg := resp.AutomateConfig
	if !cfg.PauseEnabled || cfg.StartHour != 22 || cfg.DurationHours != 6 ||
		cfg.PauseStartLocal != "22:00" || cfg.PauseEndLocal != "04:00" ||
		cfg.MinKeepDays != 3 || cfg.UnwatchedExpireDays != 14 {
		t.Fatalf("unexpected normalized config: %+v", cfg)
	}

	// Out-of-range duration (e.g. 2h or 10h) is rejected cleanly by API.
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, httptest.NewRequest(http.MethodPut, "/api/automate/config", strings.NewReader(`{
		"automate_config": { "start_hour": 10, "duration_hours": 2 }
	}`)))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on 2h duration, got %d %s", badRec.Code, badRec.Body.String())
	}
}

func TestWatchedBaselineProtectionAndKeepExpireSweep(t *testing.T) {
	var mu sync.Mutex
	var deletedMovieIDs []int
	now := time.Now().UTC()

	// Tags & movies in Radarr:
	// - Movie 401 (tagged nexus-automate): Rewatched movie (watched BEFORE delivery in Silo) -> MUST NOT trigger watched cleanup!
	// - Movie 402 (tagged nexus-automate): Watched AFTER delivery, min_keep_days=3 blocks deletion until >3d!
	// - Movie 403 (tagged nexus-automate): Unwatched > 7d -> deleted by unwatched_expire_days=7!
	// - Movie 404 (NO nexus-automate tag): Unwatched > 7d -> MUST NEVER be deleted!
	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":9,"label":"nexus-automate"}]`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v3/movie/"):
			idStr := strings.TrimPrefix(r.URL.Path, "/api/v3/movie/")
			switch idStr {
			case "401":
				_, _ = w.Write([]byte(`{"id":401,"title":"Old Rewatch","tmdbId":9401,"tags":[9],"hasFile":true,"sizeOnDisk":1000}`))
			case "402":
				_, _ = w.Write([]byte(`{"id":402,"title":"Fresh Watch","tmdbId":9402,"tags":[9],"hasFile":true,"sizeOnDisk":2000}`))
			case "403":
				_, _ = w.Write([]byte(`{"id":403,"title":"Stale Unwatched","tmdbId":9403,"tags":[9],"hasFile":true,"sizeOnDisk":3000}`))
			case "404":
				_, _ = w.Write([]byte(`{"id":404,"title":"Untagged Manual","tmdbId":9404,"tags":[],"hasFile":true,"sizeOnDisk":4000}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie":
			_, _ = w.Write([]byte(`[
				{"id":401,"title":"Old Rewatch","tmdbId":9401,"tags":[9],"hasFile":true,"sizeOnDisk":1000},
				{"id":402,"title":"Fresh Watch","tmdbId":9402,"tags":[9],"hasFile":true,"sizeOnDisk":2000},
				{"id":403,"title":"Stale Unwatched","tmdbId":9403,"tags":[9],"hasFile":true,"sizeOnDisk":3000},
				{"id":404,"title":"Untagged Manual","tmdbId":9404,"tags":[],"hasFile":true,"sizeOnDisk":4000}
			]`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v3/movie/"):
			idStr := strings.TrimPrefix(r.URL.Path, "/api/v3/movie/")
			mu.Lock()
			var id int
			for _, ch := range idStr {
				if ch >= '0' && ch <= '9' {
					id = id*10 + int(ch-'0')
				}
			}
			deletedMovieIDs = append(deletedMovieIDs, id)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/catalog/items/movie-tmdb-9401":
			// Trakt/MDBList synced historical watch BEFORE delivery!
			_, _ = w.Write([]byte(`{"user_state":{"played":true},"watch":{"completed":true,"watched_at":"` + now.Add(-720*time.Hour).Format(time.RFC3339) + `"}}`))
		case "/api/v2/catalog/items/movie-tmdb-9402":
			// Watched STRICTLY AFTER delivery (now - 6h when delivered at now - 24h)
			_, _ = w.Write([]byte(`{"user_state":{"played":true},"watch":{"completed":true,"watched_at":"` + now.Add(-6*time.Hour).Format(time.RFC3339) + `"}}`))
		case "/api/v2/catalog/items/movie-tmdb-9403":
			_, _ = w.Write([]byte(`{"user_state":{"played":false},"watch":{"completed":false}}`))
		case "/api/v2/catalog/items/movie-tmdb-9404":
			_, _ = w.Write([]byte(`{"user_state":{"played":false},"watch":{"completed":false}}`))
		case "/api/v2/playback/history":
			_, _ = w.Write([]byte(`{"items":[]}`))
		default:
			_, _ = w.Write([]byte(`{"items":[]}`))
		}
	})

	app := newTestAppForAutomate(t)
	cli := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		if r.URL.Host == "radarr.mock.local" {
			radarrHandler.ServeHTTP(rec, r)
		} else {
			siloHandler.ServeHTTP(rec, r)
		}
		return rec.Result(), nil
	})}
	app.httpCli = cli
	app.siloCli = cli

	app.mu.Lock()
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key"}
	app.state.AutomateConfig = AutomateGlobalConfig{
		MinKeepDays:         3,
		UnwatchedExpireDays: 7,
	}
	app.state.AutomateWatched = AutomateWatchedSettings{
		Mode:               AutomateWatchedModeAdminOnly,
		GracePeriodMinutes: 5, // 5m grace so fresh watch would delete right away unless MinKeepDays holds it!
	}
	app.state.Rules[950] = &ListSyncRule{ListID: 950, Enabled: true, AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true, AutomateDeleteWatched: true}
	app.cachedSiloProfiles = []SiloProfileRef{{UserID: "u1", Username: "owner", ProfileID: "p-owner", IsPrimary: true, SameAccount: true}}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{
			ID: "ord-401", ListID: 950, AutomateID: 1, Title: "Old Rewatch", TMDBID: 9401, RadarrMovieID: 401, SiloContentID: "movie-tmdb-9401",
			Status: AutomateOrderStatusComplete, OrderedAt: now.Add(-25 * time.Hour).Format(time.RFC3339), DeliveredAt: now.Add(-24 * time.Hour).Format(time.RFC3339),
			BaselineSnapshotted: true, BaselineWatched: true, BaselineWatchedAt: now.Add(-720 * time.Hour).Format(time.RFC3339),
		},
		{
			ID: "ord-402", ListID: 950, AutomateID: 1, Title: "Fresh Watch", TMDBID: 9402, RadarrMovieID: 402, SiloContentID: "movie-tmdb-9402",
			Status: AutomateOrderStatusComplete, OrderedAt: now.Add(-25 * time.Hour).Format(time.RFC3339), DeliveredAt: now.Add(-24 * time.Hour).Format(time.RFC3339),
			BaselineSnapshotted: true, BaselineWatched: false,
		},
		{
			ID: "ord-403", ListID: 950, AutomateID: 1, Title: "Stale Unwatched", TMDBID: 9403, RadarrMovieID: 403, SiloContentID: "movie-tmdb-9403",
			Status: AutomateOrderStatusComplete, OrderedAt: now.Add(-9 * 24 * time.Hour).Format(time.RFC3339), DeliveredAt: now.Add(-8 * 24 * time.Hour).Format(time.RFC3339),
			BaselineSnapshotted: true, BaselineWatched: false,
		},
		{
			ID: "ord-404", ListID: 950, AutomateID: 1, Title: "Untagged Manual", TMDBID: 9404, RadarrMovieID: 404, SiloContentID: "movie-tmdb-9404",
			Status: AutomateOrderStatusComplete, OrderedAt: now.Add(-9 * 24 * time.Hour).Format(time.RFC3339), DeliveredAt: now.Add(-8 * 24 * time.Hour).Format(time.RFC3339),
			BaselineSnapshotted: true, BaselineWatched: false,
		},
	}
	app.mu.Unlock()

	if err := app.RunAutomateWatchedSweep(context.Background(), "sweep1"); err != nil {
		t.Fatalf("RunAutomateWatchedSweep sweep1 failed: %v", err)
	}

	app.mu.RLock()
	o401 := app.state.AutomateOrders[0]
	o402 := app.state.AutomateOrders[1]
	o403 := app.state.AutomateOrders[2]
	o404 := app.state.AutomateOrders[3]
	app.mu.RUnlock()

	if o401.Status != AutomateOrderStatusComplete || o401.WatchedSatisfiedAt != "" {
		t.Fatalf("expected Old Rewatch 401 baseline-protected & NOT marked pending_delete, got status=%s watchedSatisfiedAt=%q", o401.Status, o401.WatchedSatisfiedAt)
	}
	if o402.Status != AutomateOrderStatusPendingDelete {
		t.Fatalf("expected Fresh Watch 402 in PendingDelete (waiting on grace & 3d min_keep), got %s", o402.Status)
	}
	if o403.Status != AutomateOrderStatusDeleted {
		t.Fatalf("expected Stale Unwatched tagged movie 403 Deleted after 8d > 7d expire, got %s", o403.Status)
	}
	if o404.Status == AutomateOrderStatusDeleted {
		t.Fatalf("expected Untagged Manual movie 404 NEVER to be deleted")
	}

	// Advance +10m: 5m watched grace has passed, but 402 is only 24h old vs MinKeepDays=3 -> MUST STILL BE KEPT!
	app.mu.Lock()
	app.state.DebugAndSimulate = true
	app.state.LabClockOffsetSec = 10 * 60
	app.mu.Unlock()
	if err := app.RunAutomateWatchedSweep(context.Background(), "sweep2"); err != nil {
		t.Fatalf("RunAutomateWatchedSweep sweep2 failed: %v", err)
	}
	app.mu.RLock()
	st402At24h := app.state.AutomateOrders[1].Status
	app.mu.RUnlock()
	if st402At24h == AutomateOrderStatusDeleted {
		t.Fatalf("expected Fresh Watch 402 protected by min_keep_days=3 at 24h")
	}

	// Advance +72h: past MinKeepDays=3 -> Fresh Watch 402 deletes cleanly!
	app.mu.Lock()
	app.state.LabClockOffsetSec = 72 * 3600
	app.mu.Unlock()
	if err := app.RunAutomateWatchedSweep(context.Background(), "sweep3"); err != nil {
		t.Fatalf("RunAutomateWatchedSweep sweep3 failed: %v", err)
	}
	app.mu.RLock()
	st402At96h := app.state.AutomateOrders[1].Status
	app.mu.RUnlock()
	if st402At96h != AutomateOrderStatusDeleted {
		t.Fatalf("expected Fresh Watch 402 Deleted once 3d min_keep_days elapsed, got %s", st402At96h)
	}

	mu.Lock()
	deletedCopy := append([]int(nil), deletedMovieIDs...)
	mu.Unlock()
	if len(deletedCopy) != 2 || deletedCopy[0] != 403 || deletedCopy[1] != 402 {
		t.Fatalf("expected exactly movies [403, 402] deleted in order, got %v", deletedCopy)
	}
}

func TestAutomateFairShareQuotaCarryOverAndOldestExpiry(t *testing.T) {
	app := newTestAppForAutomate(t)
	baseNow := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	app.mu.Lock()
	app.state.DateTimeSettings = &DateTimeSettings{Timezone: "UTC"}
	app.state.AutomateConfig = AutomateGlobalConfig{
		PauseEnabled:  true,
		StartHour:     12,
		DurationHours: 6, // Quiet 12:00..18:00 UTC
	}
	app.state.Radarr = ArrServerConfig{
		Enabled:               true,
		URL:                   "http://radarr.local",
		APIKey:                "rad-key",
		GlobalDailyMovieLimit: 25,
	}
	for i := 1; i <= 6; i++ {
		lid := 100 + i
		app.state.Rules[lid] = &ListSyncRule{
			ListID:                     lid,
			Enabled:                    true,
			AutomateEnabled:            true,
			AutomateConfigured:         true,
			AutomateID:                 i,
			AutomateQualityProfileID:   1,
			AutomateRootFolder:         "/movies",
			AutomateDailyLimit:         6,
			AutomatePriority:           6 - (i % 5),
			AutomateUnmonitorCompleted: boolPtr(true),
		}
	}
	// Seed 25 rolling global orders starting at baseNow - 22h (oldest unlocks in 2h -> 12:00 UTC, inside Quiet Hours -> shifts to 18:00 UTC!)
	oldestTime := baseNow.Add(-22 * time.Hour)
	app.state.AutomateOrderHistory = make(map[int][]AutomateOrderEntry)
	for i := 0; i < 25; i++ {
		lid := 101 + (i % 4) // Lists 101..104 consumed quota; 105..106 unserved
		ordAt := oldestTime.Add(time.Duration(i*10) * time.Minute).Format(time.RFC3339)
		app.state.AutomateOrders = append(app.state.AutomateOrders, AutomateOrderRecord{
			ID:         fmt.Sprintf("ord-%d", i),
			ListID:     lid,
			AutomateID: 1 + (i % 4),
			Title:      fmt.Sprintf("Movie %d", i),
			TMDBID:     5000 + i,
			Status:     AutomateOrderStatusComplete,
			OrderedAt:  ordAt,
		})
		app.state.AutomateOrderHistory[lid] = append(app.state.AutomateOrderHistory[lid], AutomateOrderEntry{
			TMDBID:    5000 + i,
			MediaType: "movie",
			Title:     fmt.Sprintf("Movie %d", i),
			OrderedAt: ordAt,
			Outcome:   "complete",
		})
	}
	app.mu.Unlock()

	app.runPacerTick(context.Background(), baseNow)

	app.mu.RLock()
	pacer := app.state.AutomatePacer
	co105 := app.state.PendingCarryOver[105]
	co106 := app.state.PendingCarryOver[106]
	forecast := app.buildAutomate48hForecastLocked(baseNow)
	app.mu.RUnlock()

	if pacer.NextListEligibleAt == "" {
		t.Fatalf("expected NextListEligibleAt to be populated when global quota full")
	}
	nextAt, err := time.Parse(time.RFC3339, pacer.NextListEligibleAt)
	if err != nil {
		t.Fatalf("parse NextListEligibleAt failed: %v", err)
	}
	wantUnlock := oldestTime.Add(24 * time.Hour) // 12:00 UTC -> falls inside Quiet Hours 12:00..18:00 -> shifts to 18:00 UTC
	if nextAt.Hour() != 18 || nextAt.Before(wantUnlock) {
		t.Fatalf("expected NextListEligibleAt shifted past Quiet Hours to 18:00 UTC, got %s (oldest unlock %s)", nextAt.Format(time.RFC3339), wantUnlock.Format(time.RFC3339))
	}
	if !co105 || !co106 {
		t.Fatalf("expected unserved lists 105 and 106 marked PendingCarryOver=true on global quota exhaustion, got 105=%v 106=%v", co105, co106)
	}
	if len(forecast.Jobs) == 0 {
		t.Fatalf("expected 48h forecast to include upcoming unlock jobs")
	}
}

func TestAutomateMultiListKeepWinsAndAutoExpireCooldown(t *testing.T) {
	app := newTestAppForAutomate(t)
	now := time.Now().UTC().Truncate(time.Second)

	var mu sync.Mutex
	var deletedIDs []int

	radSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":7,"label":"nexus-automate"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie":
			_, _ = w.Write([]byte(`[
				{"id":601,"tmdbId":9601,"title":"Shared Protected","year":2024,"hasFile":true,"monitored":true,"tags":[7]},
				{"id":602,"tmdbId":9602,"title":"Only DeleteList","year":2024,"hasFile":true,"monitored":true,"tags":[7]}
			]`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v3/movie/"):
			idStr := strings.TrimPrefix(r.URL.Path, "/api/v3/movie/")
			id, _ := strconv.Atoi(idStr)
			mu.Lock()
			deletedIDs = append(deletedIDs, id)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer radSrv.Close()

	siloSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer siloSrv.Close()

	app.mu.Lock()
	app.state.SiloBaseURL = siloSrv.URL
	app.state.SiloAPIKey = "silo-k"
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: radSrv.URL, APIKey: "rad-k"}
	app.state.AutomateConfig = AutomateGlobalConfig{UnwatchedExpireDays: 7, PauseEnabled: false}
	app.state.AutomateWatched = AutomateWatchedSettings{Mode: "admin_only", GracePeriodMinutes: 0}
	app.state.Rules[701] = &ListSyncRule{ListID: 701, Enabled: true, AutomateEnabled: true, AutomateConfigured: true, AutomateDeleteWatched: true}
	app.state.Rules[702] = &ListSyncRule{ListID: 702, Enabled: true, AutomateEnabled: true, AutomateConfigured: true, AutomateDeleteWatched: false}
	movieMedia := "movie"
	app.state.CachedLists = []MDBListMeta{
		{ID: 701, Name: "AutoClean", MediaType: &movieMedia},
		{ID: 702, Name: "KeepForever", MediaType: &movieMedia},
	}
	app.recordListTMDBEntries(702, []mdblistEntry{{TMDBID: 9601, Title: "Shared Protected"}})
	app.state.AutomateOrders = []AutomateOrderRecord{
		{
			ID: "ord-601", ListID: 701, AutomateID: 1, Title: "Shared Protected", TMDBID: 9601, RadarrMovieID: 601,
			Status: AutomateOrderStatusComplete, OrderedAt: now.Add(-10 * 24 * time.Hour).Format(time.RFC3339), DeliveredAt: now.Add(-9 * 24 * time.Hour).Format(time.RFC3339),
			BaselineSnapshotted: true,
		},
		{
			ID: "ord-602", ListID: 701, AutomateID: 1, Title: "Only DeleteList", TMDBID: 9602, RadarrMovieID: 602,
			Status: AutomateOrderStatusComplete, OrderedAt: now.Add(-10 * 24 * time.Hour).Format(time.RFC3339), DeliveredAt: now.Add(-9 * 24 * time.Hour).Format(time.RFC3339),
			BaselineSnapshotted: true,
		},
	}
	app.mu.Unlock()

	if err := app.RunAutomateWatchedSweep(context.Background(), "keepwins"); err != nil {
		t.Fatalf("RunAutomateWatchedSweep failed: %v", err)
	}

	app.mu.RLock()
	o601 := app.state.AutomateOrders[0]
	o602 := app.state.AutomateOrders[1]
	cdRaw, hasCD := app.state.AutomateUnavailableCooldowns[9602]
	app.mu.RUnlock()

	mu.Lock()
	gotDel := append([]int(nil), deletedIDs...)
	mu.Unlock()

	if o601.Status == AutomateOrderStatusDeleted {
		t.Fatalf("expected Keep-Wins protected movie 9601 NOT to be deleted while on active list 702 (deleteWatched=false)")
	}
	if o602.Status != AutomateOrderStatusDeleted {
		t.Fatalf("expected expired movie 9602 to be Deleted, got %s", o602.Status)
	}
	if len(gotDel) != 1 || gotDel[0] != 602 {
		t.Fatalf("expected only Radarr movie [602] deleted, got %v", gotDel)
	}
	cdUntil, cdErr := time.Parse(time.RFC3339, cdRaw)
	if !hasCD || cdErr != nil || cdUntil.Before(now.Add(6*24*time.Hour)) {
		t.Fatalf("expected 7d cooldown recorded on expired movie 9602, got has=%v raw=%q err=%v", hasCD, cdRaw, cdErr)
	}
}

func TestAutomateQueuePurgeSkipRedownloadOnRemoval(t *testing.T) {
	app := newTestAppForAutomate(t)
	now := time.Now().UTC()

	var mu sync.Mutex
	var actions []string

	radSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":7,"label":"nexus-automate"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie":
			_, _ = w.Write([]byte(`[{"id":777,"tmdbId":9777,"title":"Stalled Film","year":2025,"hasFile":false,"monitored":true,"tags":[7]}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/queue":
			_, _ = w.Write([]byte(`{"records":[{"id":8881,"movieId":777,"status":"downloading","title":"Stalled.Film.2025.1080p","size":2000000,"sizeleft":2000000}]}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v3/queue/8881":
			q := r.URL.Query()
			if q.Get("removeFromClient") != "true" || q.Get("blocklist") != "true" || q.Get("skipRedownload") != "true" {
				t.Fatalf("expected queue purge params removeFromClient=true&blocklist=true&skipRedownload=true, got %s", r.URL.RawQuery)
			}
			mu.Lock()
			actions = append(actions, "delete_queue:8881")
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v3/movie/777":
			mu.Lock()
			actions = append(actions, "delete_movie:777")
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer radSrv.Close()

	app.mu.Lock()
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: radSrv.URL, APIKey: "rad-k"}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{
			ID: "ord-stall", ListID: 101, AutomateID: 1, Title: "Stalled Film", TMDBID: 9777, RadarrMovieID: 777,
			Status: AutomateOrderStatusDownloading, OrderedAt: now.Add(-60 * time.Minute).Format(time.RFC3339),
			SizeBytes: 2000000, LastQueueProgressAt: now.Add(-50 * time.Minute).Format(time.RFC3339), LastQueueBytesLeft: 2000000,
		},
	}
	app.mu.Unlock()

	if err := app.pollActiveAutomateOrders(context.Background(), now); err != nil {
		t.Fatalf("pollActiveAutomateOrders failed: %v", err)
	}

	mu.Lock()
	gotActions := append([]string(nil), actions...)
	mu.Unlock()

	if len(gotActions) != 2 || gotActions[0] != "delete_queue:8881" || gotActions[1] != "delete_movie:777" {
		t.Fatalf("expected queue purge with skipRedownload BEFORE movie deletion, got %v", gotActions)
	}
}

func TestSilo429RetryAndWatchtower502Cooldown(t *testing.T) {
	app := newTestAppForAutomate(t)

	var siloHits int
	siloSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		siloHits++
		if siloHits <= 2 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"media_item_id":"movie-tmdb-12345","profile_id":"admin","completed":true,"ended_at":"2026-12-04T09:00:00Z"}]}`))
	}))
	defer siloSrv.Close()

	app.mu.Lock()
	app.state.SiloBaseURL = siloSrv.URL
	app.state.SiloAPIKey = "silo-k"
	app.mu.Unlock()

	bulk, err := app.FetchAdminCompletedPlaybackBulk(context.Background(), nil)
	if err != nil {
		t.Fatalf("expected FetchAdminCompletedPlaybackBulk to recover after 429 retries, got %v", err)
	}
	if siloHits != 3 {
		t.Fatalf("expected 3 attempts on 429 retry, got %d", siloHits)
	}
	if _, ok := bulk["movie-tmdb-12345"]["admin"]; !ok {
		t.Fatalf("expected movie-tmdb-12345 admin timestamp in bulk map, got %+v", bulk)
	}

	radSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("502 Bad Gateway"))
	}))
	defer radSrv.Close()

	_, err = app.ProbeArrServer(context.Background(), "radarr", ArrServerConfig{URL: radSrv.URL, APIKey: "rad-k"})
	if err == nil {
		t.Fatalf("expected error on 502 Radarr probe")
	}
	if rem, active := app.serviceCooldownRemaining("radarr"); !active || rem <= 0 {
		t.Fatalf("expected Watchtower 502 cooldown active on radarr, got active=%v rem=%v", active, rem)
	}
}

func TestAutomate48hForecastEndpointProfileBuilderAndFrontTone(t *testing.T) {
	app := newTestAppForAutomate(t)
	now := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)

	radSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/system/status":
			_, _ = w.Write([]byte(`{"version":"5.10.0.9100"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/update":
			_, _ = w.Write([]byte(`[{"version":"5.12.0.9200","installed":false,"installable":true}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":1,"name":"HD-1080p","items":[{"allowed":true,"quality":{"id":7,"name":"Bluray-1080p"}},{"allowed":true,"quality":{"id":3,"name":"WEBDL-1080p"}}]}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"path":"/movies","accessible":true,"freeSpace":536870912000}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/tag":
			_, _ = w.Write([]byte(`[{"id":7,"label":"nexus-automate"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/qualityprofile/schema":
			_, _ = w.Write([]byte(`{"id":0,"name":"","upgradeAllowed":true,"cutoff":7,"items":[{"allowed":false,"quality":{"id":3,"name":"WEBDL-1080p"}},{"allowed":false,"quality":{"id":7,"name":"Bluray-1080p"}}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/qualityprofile":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["id"] = 99
			_ = json.NewEncoder(w).Encode(body)
		default:
			http.NotFound(w, r)
		}
	}))
	defer radSrv.Close()

	radCfg := ArrServerConfig{Enabled: true, URL: radSrv.URL, APIKey: "rad-k"}
	probe, err := app.ProbeArrServer(context.Background(), "radarr", radCfg)
	if err != nil {
		t.Fatalf("ProbeArrServer failed: %v", err)
	}
	if !probe.UpdateAvailable || probe.LatestVersion != "5.12.0.9200" {
		t.Fatalf("expected UpdateAvailable=true LatestVersion=5.12.0.9200, got avail=%v latest=%q", probe.UpdateAvailable, probe.LatestVersion)
	}

	app.mu.Lock()
	app.state.Radarr = radCfg
	app.state.SiloBaseURL = "http://silo.local"
	app.state.SiloAPIKey = "silo-k"
	app.state.Profile = &MDBListProfile{UserID: 1, Plan: "supporter", IsSupporter: true}
	app.state.Rules[101] = &ListSyncRule{ListID: 101, Enabled: true, AutomateEnabled: true, AutomateConfigured: true, AutomateID: 1, AutomateDailyLimit: 3}
	movieMedia := "movie"
	app.state.CachedLists = []MDBListMeta{{ID: 101, Name: "Top Movies", MediaType: &movieMedia}}
	app.state.AutomateConfig = AutomateGlobalConfig{PauseEnabled: true, StartHour: 17, DurationHours: 8}
	app.state.DateTimeSettings = &DateTimeSettings{Timezone: "UTC"}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{ID: "ord-ip", CycleID: "run-ip", ListID: 101, Status: AutomateOrderStatusDownloading, OrderedAt: now.Format(time.RFC3339)},
		{ID: "ord-ok", CycleID: "run-ip", ListID: 101, Status: AutomateOrderStatusComplete, OrderedAt: now.Format(time.RFC3339)},
	}
	runSum := AutomateRunSummary{RunID: "run-ip", TotalOrdered: 2, ListResults: []AutomateListRunResult{{ListID: 101, OrderedCount: 2}}}
	app.recomputeAutomateRunSummaryStatsLocked(&runSum)
	if runSum.StatusTone != "in_progress" || runSum.InProgressCount != 1 {
		t.Fatalf("expected in_progress tone while active order remains, got tone=%q inProg=%d", runSum.StatusTone, runSum.InProgressCount)
	}
	app.mu.Unlock()

	built, err := app.BuildOrUpdateNexusRadarrProfile(context.Background(), RadarrProfileBuildRequest{
		MinQuality:    "WEBDL-1080p",
		MaxQuality:    "Bluray-1080p",
		AllowUpgrades: true,
		SetAsDefault:  true,
	})
	if err != nil {
		t.Fatalf("BuildOrUpdateNexusRadarrProfile failed: %v", err)
	}
	if built.ID != 99 {
		t.Fatalf("expected built profile id=99, got %d", built.ID)
	}
	app.mu.RLock()
	pub := toPublicArrConfigForKind("radarr", app.state.Radarr, probe)
	app.mu.RUnlock()
	if pub.ProfileBuilder == nil || pub.ProfileBuilder.MinQuality != "WEBDL-1080p" || pub.ProfileBuilder.MaxQuality != "Bluray-1080p" || !pub.ProfileBuilder.AllowUpgrades {
		t.Fatalf("expected ProfileBuilder persisted & exposed cleanly, got %+v", pub.ProfileBuilder)
	}

	// Trigger Quiet Hours transition event in history
	app.runPacerTick(context.Background(), time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC))
	app.mu.RLock()
	hasQH := false
	for _, h := range app.state.AutomateHistory {
		if h.Kind == "quiet_hours" {
			hasQH = true
			break
		}
	}
	app.mu.RUnlock()
	if !hasQH {
		t.Fatalf("expected quiet_hours transition event logged to AutomateHistory")
	}

	mux := app.buildHTTPMux()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/automate/jobs/forecast", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/automate/jobs/forecast status=%d body=%s", rec.Code, rec.Body.String())
	}
	var fc AutomateJobForecast
	if err := json.Unmarshal(rec.Body.Bytes(), &fc); err != nil {
		t.Fatalf("decode forecast JSON failed: %v", err)
	}
	if fc.GeneratedAt == "" || len(fc.Jobs) == 0 {
		t.Fatalf("expected 48h forecast with upcoming jobs, got %+v", fc)
	}
}

