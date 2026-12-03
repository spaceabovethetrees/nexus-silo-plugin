package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/go-hclog"
)

func newTestAppForTracer(t *testing.T) *App {
	t.Helper()
	tmpDir := t.TempDir()
	return &App{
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
		jobQueue:              make(chan JobRequest, 8),
		metaSyncing:           true,
		tmdbTextlessCache:     make(map[string]tmdbTextlessEntry),
		tmdbGenreCache:        make(map[string]tmdbGenreCacheEntry),
		tmdbTitlePostersCache: make(map[string]tmdbTitlePostersEntry),
		discoverPosterCache:   make(map[int][]string),
		state: PluginState{
			SiloBaseURL:     "https://mock.silo.local",
			AutoSyncOnEvent: boolPtr(true),
			Rules:           make(map[int]*ListSyncRule),
		},
	}
}

func TestRunTracerStructuredEntriesAndDebugGating(t *testing.T) {
	app := newTestAppForTracer(t)

	// 1. With DebugLogging=false: DebugVar, non-match EvalRule, and 2xx APICall are suppressed,
	// while TRIGGER, Step, MATCH EvalRule, 5xx APICall, DryRunAction, Warn, Error, and Finish emit.
	trOff := app.StartRunTrace("AUTOMATE", "library_event", false)
	trOff.DebugVar("hidden_var", 42, "should not log when debug is off")
	trOff.EvalRule("unmatched_rule", false, "genre did not match", map[string]any{"genre": "Horror"})
	trOff.APICall("SONARR", http.MethodGet, "/api/v3/series", 200, 14, nil)
	trOff.EvalRule("matched_rule", true, "year >= 2020", map[string]any{"year": 2024})
	trOff.APICall("RADARR", http.MethodPost, "/api/v3/movie", 500, 35, errors.New("boom"))
	trOff.Step("Processed action", "details here")
	trOff.DryRunAction("TAG_MEDIA", "Dune (2021)", "simulated tag")
	trOff.Warn("Minor warning", "rate approaching limit")
	trOff.Error("Step error", "timeout")
	trOff.Finish("Completed automate test", nil)

	entries := app.readLogs()
	for _, e := range entries {
		if e.Level == "DEBUG" {
			t.Fatalf("unexpected DEBUG entry when DebugLogging=false: %+v", e)
		}
		if e.RunID != trOff.RunID() {
			t.Fatalf("expected run_id %q, got %q", trOff.RunID(), e.RunID)
		}
		if e.Module != "AUTOMATE" {
			t.Fatalf("expected module AUTOMATE, got %q", e.Module)
		}
	}
	if len(entries) != 8 {
		t.Fatalf("expected 8 non-debug entries, got %d: %+v", len(entries), entries)
	}
	if entries[0].Step != "TRIGGER" {
		t.Fatalf("expected first step TRIGGER, got %q", entries[0].Step)
	}
	if entries[1].Step != "EVAL_RULE" || entries[1].Level != "INFO" {
		t.Fatalf("expected matched rule to emit INFO EVAL_RULE, got %+v", entries[1])
	}
	if entries[2].Step != "API_CALL" || entries[2].Level != "ERROR" || entries[2].DurationMs != 35 {
		t.Fatalf("expected failed APICall to emit ERROR with duration 35ms, got %+v", entries[2])
	}
	if entries[4].Step != "DRY_RUN" || !entries[4].DryRun {
		t.Fatalf("expected DryRunAction with dry_run=true, got %+v", entries[4])
	}
	if entries[7].Step != "COMPLETE" {
		t.Fatalf("expected terminal COMPLETE step, got %+v", entries[7])
	}

	// 2. Enable DebugLogging=true: DebugVar, unmatched EvalRule, and 2xx APICall now emit as DEBUG.
	if err := app.clearLogs(); err != nil {
		t.Fatalf("clearLogs failed: %v", err)
	}
	app.mu.Lock()
	app.state.DebugLogging = true
	app.mu.Unlock()

	trOn := app.StartRunTrace("SYNC", "manual", true)
	trOn.DebugVar("batch_size", 200, "pagination limit")
	trOn.EvalRule("skip_rule", false, "0 items matched", map[string]any{"list_id": 99})
	trOn.APICall("MDBLIST", http.MethodGet, "/lists/99/items", 200, 18, nil)
	trOn.Finish("Done", nil)

	debugEntries := app.readLogs()
	if len(debugEntries) != 5 {
		t.Fatalf("expected 5 entries with DebugLogging=true, got %d: %+v", len(debugEntries), debugEntries)
	}
	if debugEntries[1].Level != "DEBUG" || debugEntries[1].Step != "VAR" {
		t.Fatalf("expected DEBUG VAR entry, got %+v", debugEntries[1])
	}
	if debugEntries[2].Level != "DEBUG" || debugEntries[2].Step != "EVAL_RULE" {
		t.Fatalf("expected DEBUG EVAL_RULE entry, got %+v", debugEntries[2])
	}
	if debugEntries[3].Level != "DEBUG" || debugEntries[3].Step != "API_CALL" || debugEntries[3].DurationMs != 18 {
		t.Fatalf("expected DEBUG API_CALL entry with 18ms, got %+v", debugEntries[3])
	}
}

func TestDailyJSONLRotationRetentionAndLegacyMigration(t *testing.T) {
	app := newTestAppForTracer(t)
	now := time.Now().UTC()
	todayStr := now.Format("2006-01-02")
	recentDayStr := now.AddDate(0, 0, -3).Format("2006-01-02")
	expiredDayStr := now.AddDate(0, 0, -16).Format("2006-01-02")

	if err := os.MkdirAll(app.logDir, 0o755); err != nil {
		t.Fatalf("mkdir logDir failed: %v", err)
	}

	// Seed an expired (16-day-old) file and a valid (3-day-old) file.
	expiredFile := filepath.Join(app.logDir, "nexus-"+expiredDayStr+".jsonl")
	recentFile := filepath.Join(app.logDir, "nexus-"+recentDayStr+".jsonl")
	expiredLine, _ := json.Marshal(LogEntry{Timestamp: now.AddDate(0, 0, -16).Format(time.RFC3339), Level: "INFO", Category: "SYNC", Message: "Old expired"})
	recentLine, _ := json.Marshal(LogEntry{Timestamp: now.AddDate(0, 0, -3).Format(time.RFC3339), Level: "INFO", Category: "SYNC", Message: "Recent retained"})
	_ = os.WriteFile(expiredFile, append(expiredLine, '\n'), 0o600)
	_ = os.WriteFile(recentFile, append(recentLine, '\n'), 0o600)

	// Seed legacy sync.log entry for today.
	legacyLine, _ := json.Marshal(LogEntry{Timestamp: now.Format(time.RFC3339), Level: "INFO", Category: "SYSTEM", Message: "Migrated legacy entry"})
	_ = os.WriteFile(app.logPath, append(legacyLine, '\n'), 0o600)

	// Append new entry via writeLog, triggering migration + 14-day purge.
	app.writeLog("INFO", "SYNC", "Fresh daily entry", "")

	if _, err := os.Stat(expiredFile); !os.IsNotExist(err) {
		t.Fatalf("expected 16-day-old log file %s to be purged, statErr=%v", expiredFile, err)
	}
	if _, err := os.Stat(recentFile); err != nil {
		t.Fatalf("expected 3-day-old log file %s to be retained: %v", recentFile, err)
	}
	if _, err := os.Stat(app.logPath); !os.IsNotExist(err) {
		t.Fatalf("expected legacy sync.log to be removed after migration, statErr=%v", err)
	}

	todayFile := filepath.Join(app.logDir, "nexus-"+todayStr+".jsonl")
	rawToday, err := os.ReadFile(todayFile)
	if err != nil {
		t.Fatalf("expected today's daily JSONL file %s: %v", todayFile, err)
	}
	if !strings.Contains(string(rawToday), "Migrated legacy entry") || !strings.Contains(string(rawToday), "Fresh daily entry") {
		t.Fatalf("unexpected today JSONL contents: %s", string(rawToday))
	}

	entries := app.readLogs()
	if len(entries) != 3 {
		t.Fatalf("expected 3 retained entries (recent + migrated + fresh), got %d", len(entries))
	}

	// Verify 25 MiB/day cap prevents unbounded file growth.
	f, err := os.OpenFile(todayFile, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open todayFile failed: %v", err)
	}
	if err := f.Truncate(maxDailyLogBytes); err != nil {
		_ = f.Close()
		t.Fatalf("truncate todayFile failed: %v", err)
	}
	_ = f.Close()

	app.writeLog("INFO", "SYNC", "Should not exceed daily disk cap", "")
	info, err := os.Stat(todayFile)
	if err != nil {
		t.Fatalf("stat todayFile failed: %v", err)
	}
	if info.Size() != maxDailyLogBytes {
		t.Fatalf("expected daily log file capped at %d bytes, got %d", maxDailyLogBytes, info.Size())
	}
}

func TestTwoTrackRedactionAndDebugDownloadEndpoint(t *testing.T) {
	app := newTestAppForTracer(t)
	app.mu.Lock()
	app.state.MDBListAPIKey = "mdb-live-secret-999"
	app.state.SiloAPIKey = "silo-live-secret-888"
	app.state.TMDBAPIKey = "tmdb-live-secret-777"
	app.state.DebugLogging = true
	app.state.CachedLists = []MDBListMeta{{ID: 42, Name: "Sci-Fi Masterpieces"}}
	app.state.Rules[42] = &ListSyncRule{
		ListID:           42,
		Enabled:          true,
		CustomTitle:      "Sci-Fi Masterpieces",
		SiloCollectionID: "12345678901234",
	}
	app.mu.Unlock()

	tr := app.StartRunTrace("SYNC", "manual", false)
	tr.DebugVar("collection_title", "Sci-Fi Masterpieces", "active movie 'Blade Runner 2049' on http://127.0.0.1:8091")
	tr.Step(
		"Synced 'Sci-Fi Masterpieces' (#42) to collection 12345678901234 with 'Blade Runner 2049'",
		"url=https://api.mdblist.com/lists/42/items?apikey=mdb-live-secret-999&api_key=tmdb-live-secret-777 header='X-Api-Key: sonarr-hdr-secret' auth='Authorization: Bearer silo-live-secret-888' raw=silo-live-secret-888 json={\"password\":\"my-pass-123\"}",
	)
	tr.Finish("Completed sync", nil)

	mux := app.buildHTTPMux()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/logs/debug-download", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/logs/debug-download status=%d body=%s", rec.Code, rec.Body.String())
	}
	disp := rec.Header().Get("Content-Disposition")
	if !strings.Contains(disp, "nexus-debug-log-") || !strings.Contains(disp, ".log") {
		t.Fatalf("unexpected Content-Disposition header: %q", disp)
	}
	rawBody := rec.Body.String()

	// Track 1: Secrets MUST be redacted.
	for _, secret := range []string{"mdb-live-secret-999", "silo-live-secret-888", "tmdb-live-secret-777", "sonarr-hdr-secret", "my-pass-123"} {
		if strings.Contains(rawBody, secret) {
			t.Fatalf("raw debug download leaked secret %q in:\n%s", secret, rawBody)
		}
	}
	if !strings.Contains(rawBody, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] markers in raw debug download:\n%s", rawBody)
	}

	// Track 1: Operational data MUST remain in cleartext.
	for _, cleartext := range []string{"Sci-Fi Masterpieces", "Blade Runner 2049", "12345678901234", "http://127.0.0.1:8091", tr.RunID(), "debug_logging=true"} {
		if !strings.Contains(rawBody, cleartext) {
			t.Fatalf("expected operational value %q preserved in raw debug download:\n%s", cleartext, rawBody)
		}
	}

	// Track 2: Anonymized report MUST continue full redaction of titles, lists, collections, and hosts.
	anon := app.BuildAnonymizedReportLog()
	for _, sensitive := range []string{"Sci-Fi Masterpieces", "Blade Runner 2049", "12345678901234", "127.0.0.1:8091", "mdb-live-secret-999", "silo-live-secret-888", "tmdb-live-secret-777"} {
		if strings.Contains(anon, sensitive) {
			t.Fatalf("anonymized report failed to redact %q in:\n%s", sensitive, anon)
		}
	}
	if !strings.Contains(anon, "[redacted]") {
		t.Fatalf("expected [redacted] placeholders in anonymized report:\n%s", anon)
	}
}

func TestDryRunModeSuppressesSiloMutationsAndLiveSettingsToggle(t *testing.T) {
	var siloWriteCalls atomic.Int32
	var siloReadCalls atomic.Int32

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/lists/101/items/":
			_, _ = w.Write([]byte(`{"movies":[{"id":603,"mediatype":"movie","title":"The Matrix","rank":1,"ids":{"tmdb":603,"imdb":"tt0133093"}}],"shows":[],"pagination":{"has_more":false}}`))
		case r.URL.Path == "/lists/102/items/":
			_, _ = w.Write([]byte(`{"movies":[{"id":603,"mediatype":"movie","title":"The Matrix","rank":1,"ids":{"tmdb":603,"imdb":"tt0133093"}}],"shows":[],"pagination":{"has_more":false}}`))
		case r.URL.Path == "/api/v2/admin/collections" && r.Method == http.MethodGet:
			siloReadCalls.Add(1)
			_, _ = w.Write([]byte(`{"items":[{"id":"col-existing-101","title":"Existing List","management_key":"mdblist:101","library_ids":["lib1"],"poster_is_collage":true}]}`))
		case r.URL.Path == "/api/v2/admin/catalog/items" && r.Method == http.MethodGet:
			siloReadCalls.Add(1)
			if r.URL.Query().Get("type") == "movie" {
				_, _ = w.Write([]byte(`{"items":[{"content_id":"c-matrix","type":"movie","tmdb_id":"603","imdb_id":"tt0133093","library_ids":["lib1"]}],"page":{"has_more":false}}`))
			} else {
				_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
			}
		case r.URL.Path == "/api/v2/admin/collections/col-existing-101/items" && r.Method == http.MethodGet:
			siloReadCalls.Add(1)
			_, _ = w.Write([]byte(`{"items":[{"media_item_id":"c-old-item"}],"page":{"has_more":false}}`))
		case strings.Contains(r.URL.Path, "/collections") && r.Method != http.MethodGet:
			siloWriteCalls.Add(1)
			t.Errorf("mutating Silo call attempted in Dry-Run mode: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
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

	app := newTestAppForTracer(t)
	app.httpCli = cli
	app.siloCli = cli
	app.mu.Lock()
	app.state.MDBListAPIKey = "mdb-key"
	app.state.SiloAPIKey = "silo-key"
	app.state.CachedLists = []MDBListMeta{
		{ID: 101, Name: "Existing List", Category: "own"},
		{ID: 102, Name: "New Simulated List", Category: "own"},
	}
	app.state.Rules = map[int]*ListSyncRule{
		101: {ListID: 101, Enabled: true, LibraryIDs: []string{"lib1"}, SortOrder: SortOrderMDBListDefault, SiloCollectionID: "col-existing-101"},
		102: {ListID: 102, Enabled: true, LibraryIDs: []string{"lib1"}, SortOrder: SortOrderMDBListDefault},
	}
	app.mu.Unlock()

	// Toggle debug_logging, debug_and_simulate, and dry_run_mode live via PUT /api/settings/general.
	mux := app.buildHTTPMux()
	putReq := httptest.NewRequest(http.MethodPut, "/api/settings/general", strings.NewReader(`{"debug_logging":true,"debug_and_simulate":true,"dry_run_mode":true}`))
	putRec := httptest.NewRecorder()
	mux.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings/general status=%d body=%s", putRec.Code, putRec.Body.String())
	}

	// Verify GET /api/state exposes all three flags.
	stRec := httptest.NewRecorder()
	mux.ServeHTTP(stRec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if stRec.Code != http.StatusOK {
		t.Fatalf("GET /api/state status=%d", stRec.Code)
	}
	var st StateResponse
	if err := json.Unmarshal(stRec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode /api/state failed: %v", err)
	}
	if !st.DebugLogging || !st.DebugAndSimulate || !st.DryRunMode {
		t.Fatalf("expected debug_logging=true, debug_and_simulate=true, dry_run_mode=true in /api/state, got debug=%v sim=%v dryRun=%v", st.DebugLogging, st.DebugAndSimulate, st.DryRunMode)
	}

	// Run SyncAllEnabled in Dry-Run mode.
	if err := app.SyncAllEnabled(context.Background(), 0, "manual"); err != nil {
		t.Fatalf("SyncAllEnabled in dry-run failed: %v", err)
	}
	if err := app.DeleteSiloCollection(context.Background(), 101); err != nil {
		t.Fatalf("DeleteSiloCollection in dry-run failed: %v", err)
	}
	if err := app.DeleteCollectionPoster(context.Background(), "col-existing-101"); err != nil {
		t.Fatalf("DeleteCollectionPoster in dry-run failed: %v", err)
	}

	if siloWriteCalls.Load() != 0 {
		t.Fatalf("expected 0 mutating Silo HTTP calls in Dry-Run mode, got %d", siloWriteCalls.Load())
	}
	if siloReadCalls.Load() == 0 {
		t.Fatal("expected read-only Silo catalog/collection calls to run in Dry-Run mode")
	}

	app.mu.RLock()
	r101 := app.state.Rules[101]
	r102 := app.state.Rules[102]
	app.mu.RUnlock()

	if r101.SiloCollectionID != "col-existing-101" {
		t.Fatalf("expected col-existing-101 preserved in dry-run, got %q", r101.SiloCollectionID)
	}
	if r102.SiloCollectionID != "" {
		t.Fatalf("expected new rule 102 SiloCollectionID to remain empty in dry-run, got %q", r102.SiloCollectionID)
	}
	if r101.LastMatchedCount != 1 || !strings.Contains(r101.LastStatus, "Dry-Run") {
		t.Fatalf("expected simulated status & count on rule 101, got matched=%d status=%q", r101.LastMatchedCount, r101.LastStatus)
	}
	if r102.LastMatchedCount != 1 || !strings.Contains(r102.LastStatus, "Dry-Run") {
		t.Fatalf("expected simulated status & count on rule 102, got matched=%d status=%q", r102.LastMatchedCount, r102.LastStatus)
	}

	entries := app.readLogs()
	dryActions := 0
	for _, e := range entries {
		if e.Step == "DRY_RUN" && e.DryRun {
			dryActions++
		}
	}
	if dryActions < 4 {
		t.Fatalf("expected multiple dry_run=true DRY_RUN action entries, got %d", dryActions)
	}
}

func TestManifestRouteParitySettingsLinkAndReleaseWorkflow(t *testing.T) {
	rawManifest, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatalf("read manifest.json failed: %v", err)
	}
	var m struct {
		HTTPRoutes []struct {
			ID     string `json:"id"`
			Method string `json:"method"`
			Path   string `json:"path"`
		} `json:"http_routes"`
		Capabilities []struct {
			HTTPRoutes *struct {
				Routes []struct {
					ID     string `json:"id"`
					Method string `json:"method"`
					Path   string `json:"path"`
				} `json:"routes"`
			} `json:"http_routes"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(rawManifest, &m); err != nil {
		t.Fatalf("unmarshal manifest.json failed: %v", err)
	}
	var capRoutes []struct {
		ID     string `json:"id"`
		Method string `json:"method"`
		Path   string `json:"path"`
	}
	for _, cap := range m.Capabilities {
		if cap.HTTPRoutes != nil {
			capRoutes = cap.HTTPRoutes.Routes
			break
		}
	}
	if len(m.HTTPRoutes) == 0 || len(m.HTTPRoutes) != len(capRoutes) {
		t.Fatalf("manifest route array length mismatch: top=%d cap=%d", len(m.HTTPRoutes), len(capRoutes))
	}
	foundDebugDownload := false
	for i := range m.HTTPRoutes {
		if m.HTTPRoutes[i] != capRoutes[i] {
			t.Fatalf("manifest route mismatch at %d: top=%+v cap=%+v", i, m.HTTPRoutes[i], capRoutes[i])
		}
		if m.HTTPRoutes[i].Method == http.MethodGet && m.HTTPRoutes[i].Path == "/api/logs/debug-download" {
			foundDebugDownload = true
		}
	}
	if !foundDebugDownload {
		t.Fatal("GET /api/logs/debug-download missing from manifest.json route arrays")
	}

	htmlBytes, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("read ui/index.html failed: %v", err)
	}
	if !strings.Contains(string(htmlBytes), `href="/admin/plugins/community.nexus"`) {
		t.Fatal("expected /admin/plugins/community.nexus link in ui/index.html")
	}
	jsPaths, err := filepath.Glob("ui/js/*.js")
	if err != nil || len(jsPaths) == 0 {
		t.Fatalf("glob ui/js/*.js failed: %v", err)
	}
	foundSettingsPath := false
	for _, jp := range jsPaths {
		jsBytes, readErr := os.ReadFile(jp)
		if readErr != nil {
			t.Fatalf("read %s failed: %v", jp, readErr)
		}
		if strings.Contains(string(jsBytes), "/admin/plugins/community.nexus") {
			foundSettingsPath = true
			break
		}
	}
	if !foundSettingsPath {
		t.Fatal("expected /admin/plugins/community.nexus link in ui/js/*.js")
	}

	wfBytes, err := os.ReadFile(".github/workflows/release.yml")
	if err != nil {
		t.Fatalf("read .github/workflows/release.yml failed: %v", err)
	}
	wf := string(wfBytes)
	if !strings.Contains(wf, "softprops/action-gh-release@v3") {
		t.Fatal("expected softprops/action-gh-release@v3 in .github/workflows/release.yml")
	}
	if strings.Contains(wf, "FORCE_JAVASCRIPT_ACTIONS_TO_NODE24") {
		t.Fatal("expected obsolete FORCE_JAVASCRIPT_ACTIONS_TO_NODE24 removed from .github/workflows/release.yml")
	}
}

func TestV150Beta2UIArchitectureAndSessionPreflight(t *testing.T) {
	app := newTestAppForTracer(t)
	mux := app.buildHTTPMux()

	pingReq := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
	pingRec := httptest.NewRecorder()
	mux.ServeHTTP(pingRec, pingReq)
	if pingRec.Code != http.StatusOK || !strings.Contains(pingRec.Body.String(), `"ok":true`) {
		t.Fatalf("unexpected /api/ping response: status=%d body=%s", pingRec.Code, pingRec.Body.String())
	}

	uiReq := httptest.NewRequest(http.MethodGet, "/", nil)
	uiRec := httptest.NewRecorder()
	mux.ServeHTTP(uiRec, uiReq)
	if uiRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for GET /, got %d", uiRec.Code)
	}
	html := uiRec.Body.String()

	requiredFragments := []string{
		"window.__nexusSession",
		`prefix + "api/ping"`,
		`"/api/v2/auth/refresh"`,
		`"/api/v2/auth/plugin-launch"`,
		`id="swGeneralDebugSimulate"`,
		`id="generalDebugSimulateBanner"`,
		`id="frontStatusSection"`,
		`id="frontStatusSyncBox"`,
		`id="frontStatusAutomateBox"`,
		`id="btnSyncAll"`,
		`id="btnRefresh"`,
		`id="swAutoEvent"`,
		`id="masterTabLogs"`,
		`id="masterPanelLogs"`,
		`id="swLogDebugLogging"`,
		`id="btnLogRefresh"`,
		`id="btnLogExportLog"`,
		`id="btnLogExportJson"`,
		`id="btnLogClear"`,
		`id="logLevelFilter"`,
		`id="logModuleFilter"`,
		`id="logSearchInput"`,
		`id="logCountInfo"`,
		`id="logStream"`,
		`id="masterPanelGithub" class="master-panel master-github-panel hidden"`,
		`id="issueLogPreview"`,
		`id="uiBackdropModeGradient"`,
		`id="uiBackdropModeClean"`,
		`id="uiBackdropModeOff"`,
		`id="btnUiRefreshBackdrop"`,
		`id="uiBackdropActiveStatus"`,
		`id="masterTabProviders"`,
		`id="masterPanelProviders"`,
		`id="providersSubNav"`,
		`data-provider-tab="tmdb"`,
		`id="providerPaneTmdb"`,
		`id="automateListSetupModal"`,
		`id="masterTabStatistics"`,
		`id="masterPanelStatistics"`,
		`id="frontAutomateStatsSection"`,
	}
	for _, frag := range requiredFragments {
		if !strings.Contains(html, frag) {
			t.Errorf("expected GET / HTML to contain %q", frag)
		}
	}

	removedFragments := []string{
		`id="btnLogs"`,
		`id="logsModal"`,
		`id="heroCycleBtn"`,
		`id="heroToggleBtn"`,
		`id="masterTabTmdb"`,
		`id="masterPanelTmdb"`,
		`id="btnLogDownloadDebug"`,
		`id="setupNotice"`,
		`id="btnMasterSettingsSave"`,
		`id="btnMasterSettingsCancel"`,
		`id="btnPosterModalSave"`,
		`id="btnPosterModalCancel"`,
		`id="btnCandidatePreviewClose"`,
		`id="btnRadarrSave"`,
		`id="btnSonarrSave"`,
		`id="btnSavePacerConfig"`,
		`id="btnSaveWatchedConfig"`,
		`.modal-footer-bar {`,
		`./css/tokens-base.css`,
		`./js/core-state-session.js`,
	}
	for _, frag := range removedFragments {
		if strings.Contains(html, frag) {
			t.Errorf("expected GET / HTML NOT to contain removed element %q", frag)
		}
	}

	// Verify gzip encoding works cleanly for GET / and GET /api/poster/catalog
	for _, route := range []string{"/", "/api/poster/catalog"} {
		gzReq := httptest.NewRequest(http.MethodGet, route, nil)
		gzReq.Header.Set("Accept-Encoding", "gzip, deflate")
		gzRec := httptest.NewRecorder()
		mux.ServeHTTP(gzRec, gzReq)
		if gzRec.Code != http.StatusOK || gzRec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("expected gzip 200 on %s, got code=%d enc=%q", route, gzRec.Code, gzRec.Header().Get("Content-Encoding"))
		}
		gr, err := gzip.NewReader(gzRec.Body)
		if err != nil {
			t.Fatalf("gzip reader on %s failed: %v", route, err)
		}
		raw, err := io.ReadAll(gr)
		_ = gr.Close()
		if err != nil || len(raw) == 0 {
			t.Fatalf("decompress %s failed: err=%v len=%d", route, err, len(raw))
		}
	}
}
