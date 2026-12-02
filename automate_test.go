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

func TestAutomatePendingSetupSkippedAndReadOnlyStub(t *testing.T) {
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
		switch r.URL.Path {
		case "/api/v3/system/status":
			_, _ = w.Write([]byte(`{"appName":"Radarr","version":"5.14.0.9383"}`))
		case "/api/v3/movie":
			_, _ = w.Write([]byte(`[{"id":1},{"id":2}]`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	})

	app := newTestAppForAutomate(t)
	app.httpCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}
	app.mu.Lock()
	app.state.DebugLogging = true
	app.state.Radarr = ArrServerConfig{
		Enabled: true,
		URL:     "http://radarr.mock.local",
		APIKey:  "radarr-secret-xyz",
	}
	app.state.Rules[201] = &ListSyncRule{
		ListID:             201,
		AutomateID:         1,
		AutomateEnabled:    true,
		AutomateConfigured: false, // Pending setup!
	}
	app.mu.Unlock()

	// Unconfigured list MUST NOT trigger Arr calls or execute Automate processing.
	app.RunAutomateCycleStub(context.Background(), "test_pending")
	mu.Lock()
	callsAfterPending := len(getCalls)
	mu.Unlock()
	if callsAfterPending != 0 {
		t.Fatalf("expected 0 Arr calls when only Pending setup list exists, got %d", callsAfterPending)
	}

	// Activate list 201 via PUT /api/automate/rule -> stub executes strictly GET-only reachability check.
	mux := app.buildHTTPMux()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/automate/rule", strings.NewReader(`{"list_id":201,"automate_enabled":true,"automate_daily_limit":4}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/automate/rule failed: %d", rec.Code)
	}

	app.RunAutomateCycleStub(context.Background(), "test_active")
	mu.Lock()
	defer mu.Unlock()
	if len(nonGetCalls) != 0 {
		t.Fatalf("forbidden non-GET requests sent to Arr server: %v", nonGetCalls)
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
	for _, route := range []string{"/api/automate/config", "/api/automate/radarr/test", "/api/automate/sonarr/test", "/api/automate/rule"} {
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

func jsonMustMarshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(b)
}
