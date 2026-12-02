package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
			SiloBaseURL:             "https://mock.silo.local",
			AutoSyncOnEvent:         boolPtr(true),
			ScheduleIntervalMinutes: intPtr(DefaultScheduleIntervalMinutes),
			NextAutomateID:          1,
			Rules:                   make(map[int]*ListSyncRule),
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

	// Configure list 100 via PUT /api/automate/rule -> AutomateTakeover becomes true!
	confRec := httptest.NewRecorder()
	mux.ServeHTTP(confRec, httptest.NewRequest(http.MethodPut, "/api/automate/rule", strings.NewReader(`{"list_id":100,"automate_enabled":true,"automate_daily_limit":5}`)))
	if confRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/automate/rule failed: %d %s", confRec.Code, confRec.Body.String())
	}
	if !app.isAutomateTakeoverActive() {
		t.Fatal("expected AutomateTakeover=true once >= 1 list is active and configured")
	}

	// While takeover is active, POST /api/schedule must be locked (409 Conflict).
	lockRec := httptest.NewRecorder()
	mux.ServeHTTP(lockRec, httptest.NewRequest(http.MethodPost, "/api/schedule", strings.NewReader(`{"interval_minutes":60}`)))
	if lockRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on POST /api/schedule during Automate takeover, got %d", lockRec.Code)
	}

	// Turn Automate off -> takeover lock releases.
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

	// Enable 10 lists: IDs 1..10 assigned monotonically.
	for i := 1; i <= 10; i++ {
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

	// 11th list must be rejected by hard 10-list cap.
	rec11 := httptest.NewRecorder()
	mux.ServeHTTP(rec11, httptest.NewRequest(http.MethodPut, "/api/rules", strings.NewReader(`{"list_id":1011,"automate_enabled":true}`)))
	if rec11.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when exceeding 10 Automate lists, got %d", rec11.Code)
	}

	// Configure list 1002 with custom Automate settings.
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

	// Now 11th list succeeds and receives monotonic AutomateID #11 (never reusing #2).
	rec11OK := httptest.NewRecorder()
	mux.ServeHTTP(rec11OK, httptest.NewRequest(http.MethodPut, "/api/rules", strings.NewReader(`{"list_id":1011,"automate_enabled":true}`)))
	if rec11OK.Code != http.StatusNoContent {
		t.Fatalf("expected 11th list to succeed after freeing slot, got %d %s", rec11OK.Code, rec11OK.Body.String())
	}

	app.mu.RLock()
	id1011 := app.state.Rules[1011].AutomateID
	r1002 := *app.state.Rules[1002]
	nextID := app.state.NextAutomateID
	app.mu.RUnlock()

	if id1011 != 11 || nextID != 12 {
		t.Fatalf("expected monotonic AutomateID=11 and NextAutomateID=12, got id=%d next=%d", id1011, nextID)
	}
	if r1002.AutomateID != 2 || !r1002.AutomateConfigured || r1002.AutomateQualityProfileID != 7 || r1002.AutomateRootFolder != "/movies" || r1002.AutomateDailyLimit != 12 || !r1002.AutomateDeleteWatched {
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
			_, _ = w.Write([]byte(`{"title":"Lookup Movie","year":2024,"tmdbId":550,"titleSlug":"lookup-movie-550","images":[]}`))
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
	if len(allCalls) != 10 {
		t.Fatalf("expected 5 GETs per server (10 total), got %d: %v", len(allCalls), allCalls)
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

	// 1. Pre-release (-beta.4): AutomateDryRun defaults to true, visible in /api/state, and can be toggled.
	betaApp := newTestAppForAutomate(t)
	betaApp.pluginVersionOverride = "1.4.0-beta.4"
	betaApp.loadState()
	if !betaApp.isPrereleaseBuild() || !betaApp.isAutomateDryRun() {
		t.Fatalf("expected beta build prerelease=true and automate_dry_run=true by default, got pre=%v dry=%v", betaApp.isPrereleaseBuild(), betaApp.isAutomateDryRun())
	}

	betaMux := betaApp.buildHTTPMux()
	stRec := httptest.NewRecorder()
	betaMux.ServeHTTP(stRec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if stRec.Code != http.StatusOK {
		t.Fatalf("GET /api/state status=%d", stRec.Code)
	}
	var st StateResponse
	if err := json.Unmarshal(stRec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode /api/state: %v", err)
	}
	if !st.IsPrerelease || !st.AutomateDryRun || !st.SonarrPaused {
		t.Fatalf("expected is_prerelease=true, automate_dry_run=true, sonarr_paused=true, got %+v", st)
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

	// 2. Main build (1.4.0): force effective automate_dry_run=false even if state had true.
	mainApp := newTestAppForAutomate(t)
	mainApp.statePath = betaApp.statePath
	mainApp.pluginVersionOverride = "1.4.0"
	mainApp.loadState()
	if mainApp.isPrereleaseBuild() || mainApp.isAutomateDryRun() {
		t.Fatalf("expected main build prerelease=false and automate_dry_run=false, got pre=%v dry=%v", mainApp.isPrereleaseBuild(), mainApp.isAutomateDryRun())
	}
	mainMux := mainApp.buildHTTPMux()
	attemptRec := httptest.NewRecorder()
	mainMux.ServeHTTP(attemptRec, httptest.NewRequest(http.MethodPut, "/api/automate/config", strings.NewReader(`{"automate_dry_run":true}`)))
	if attemptRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/automate/config on main failed: %d", attemptRec.Code)
	}
	if mainApp.isAutomateDryRun() {
		t.Fatal("main build must force effective automate_dry_run=false")
	}
	mainStRec := httptest.NewRecorder()
	mainMux.ServeHTTP(mainStRec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	var mainSt StateResponse
	_ = json.Unmarshal(mainStRec.Body.Bytes(), &mainSt)
	if mainSt.IsPrerelease || mainSt.AutomateDryRun {
		t.Fatalf("expected main /api/state is_prerelease=false & automate_dry_run=false, got %+v", mainSt)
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
				_, _ = w.Write([]byte(`{"title":"Candidate Alpha","year":2022,"tmdbId":104,"titleSlug":"candidate-alpha-104","images":[]}`))
			case "105":
				_, _ = w.Write([]byte(`{"title":"Candidate Beta","year":2025,"tmdbId":105,"titleSlug":"candidate-beta-105","images":[]}`))
			case "106":
				_, _ = w.Write([]byte(`{"title":"Candidate Gamma","year":2021,"tmdbId":106,"titleSlug":"candidate-gamma-106","images":[]}`))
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
				{"id":901,"title":"Paused TV Show","release_year":2025,"tvdb_id":9901,"ids":{"tmdb":901,"tvdb":9901}}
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
	if lr.SkippedInSilo != 1 || lr.SkippedInArr != 2 || lr.SkippedQuota != 2 || lr.SkippedSonarr != 1 {
		t.Fatalf("unexpected skip counts: %+v", lr)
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
			_, _ = w.Write([]byte(`{"title":"Movie ` + id + `","year":2024,"tmdbId":` + id + `,"titleSlug":"movie-` + id + `","images":[]}`))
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

	// Trigger scheduled tick (should run SyncAllEnabled + RunAutomateCycle).
	if err := app.runScheduledTickIfDue(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("runScheduledTickIfDue failed: %v", err)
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

func jsonMustMarshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(b)
}
