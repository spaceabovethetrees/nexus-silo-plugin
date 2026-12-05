package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestSQLiteMigrationV2ToV3WithPreMigrationSnapshot(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "nexus.db")

	// Seed a legacy v2 SQLite database preserving pre-existing orders & runs.
	legacyDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy sqlite db: %v", err)
	}
	nowMs := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC).UnixMilli()
	legacyDDL := fmt.Sprintf(`
	PRAGMA user_version = 2;
	CREATE TABLE runs (
		run_id TEXT PRIMARY KEY,
		module TEXT NOT NULL,
		provider TEXT NOT NULL DEFAULT '',
		media_type TEXT NOT NULL DEFAULT 'mixed',
		trigger TEXT NOT NULL DEFAULT 'manual',
		status TEXT NOT NULL DEFAULT 'running',
		list_id INTEGER NOT NULL DEFAULT 0,
		list_name TEXT NOT NULL DEFAULT '',
		total_lists INTEGER NOT NULL DEFAULT 0,
		matched_count INTEGER NOT NULL DEFAULT 0,
		ordered_count INTEGER NOT NULL DEFAULT 0,
		delivered_count INTEGER NOT NULL DEFAULT 0,
		skipped_count INTEGER NOT NULL DEFAULT 0,
		failed_count INTEGER NOT NULL DEFAULT 0,
		warning_count INTEGER NOT NULL DEFAULT 0,
		deleted_count INTEGER NOT NULL DEFAULT 0,
		summary TEXT NOT NULL DEFAULT '',
		error_detail TEXT NOT NULL DEFAULT '',
		meta_json TEXT NOT NULL DEFAULT '{}',
		started_at INTEGER NOT NULL,
		finished_at INTEGER NOT NULL DEFAULT 0,
		duration_ms INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE orders (
		order_id TEXT PRIMARY KEY,
		run_id TEXT REFERENCES runs(run_id) ON DELETE SET NULL,
		owner_tag TEXT NOT NULL CHECK (owner_tag IN ('nexus-automate','nexus-talk')),
		module TEXT NOT NULL CHECK (module IN ('nexus_automate','nexus_talk')),
		provider TEXT NOT NULL DEFAULT 'radarr',
		list_provider TEXT NOT NULL DEFAULT 'mdblist',
		media_type TEXT NOT NULL DEFAULT 'movie',
		list_id INTEGER NOT NULL DEFAULT 0,
		automate_id INTEGER NOT NULL DEFAULT 0,
		tmdb_id INTEGER NOT NULL DEFAULT 0,
		tvdb_id INTEGER NOT NULL DEFAULT 0,
		imdb_id TEXT NOT NULL DEFAULT '',
		season_number INTEGER NOT NULL DEFAULT 0,
		episode_number INTEGER NOT NULL DEFAULT 0,
		title TEXT NOT NULL,
		year INTEGER NOT NULL DEFAULT 0,
		arr_id INTEGER NOT NULL DEFAULT 0,
		silo_item_id TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL,
		keep_state TEXT NOT NULL DEFAULT 'none',
		status_detail TEXT NOT NULL DEFAULT '',
		failure_reason TEXT NOT NULL DEFAULT '',
		quality_name TEXT NOT NULL DEFAULT '',
		quality_tier TEXT NOT NULL DEFAULT '',
		size_bytes INTEGER NOT NULL DEFAULT 0,
		progress_pct REAL NOT NULL DEFAULT 0,
		time_left TEXT NOT NULL DEFAULT '',
		delivery_minutes REAL NOT NULL DEFAULT 0,
		attempt INTEGER NOT NULL DEFAULT 1,
		search_retry_count INTEGER NOT NULL DEFAULT 0,
		preset_id TEXT NOT NULL DEFAULT '',
		preset_name TEXT NOT NULL DEFAULT '',
		tg_chat_id INTEGER NOT NULL DEFAULT 0,
		tg_message_id INTEGER NOT NULL DEFAULT 0,
		ordered_at INTEGER NOT NULL,
		download_started_at INTEGER NOT NULL DEFAULT 0,
		delivered_at INTEGER NOT NULL DEFAULT 0,
		watched_at INTEGER NOT NULL DEFAULT 0,
		grace_until INTEGER NOT NULL DEFAULT 0,
		deleted_at INTEGER NOT NULL DEFAULT 0,
		updated_at INTEGER NOT NULL
	);
	INSERT INTO orders (order_id, owner_tag, module, provider, media_type, list_id, automate_id, tmdb_id, title, year, status, ordered_at, updated_at)
	VALUES ('ord-legacy-603', 'nexus-automate', 'nexus_automate', 'radarr', 'movie', 5, 1, 603, 'The Matrix', 1999, 'downloading', %d, %d);
	`, nowMs, nowMs)
	if _, err := legacyDB.Exec(legacyDDL); err != nil {
		_ = legacyDB.Close()
		t.Fatalf("seed v2 db: %v", err)
	}
	_ = legacyDB.Close()

	store, err := NewSQLiteEventStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteEventStore v2->v3 failed: %v", err)
	}
	defer store.Close()

	// 1. PRAGMA user_version must be upgraded to 3.
	var userVer int
	if err := store.writeDB.QueryRow(`PRAGMA user_version;`).Scan(&userVer); err != nil {
		t.Fatalf("query user_version: %v", err)
	}
	if userVer != 3 {
		t.Fatalf("expected user_version=3, got %d", userVer)
	}

	// 2. Pre-migration VACUUM INTO snapshot archive must exist under backups/.
	backupDir := filepath.Join(tmpDir, "backups")
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatalf("expected backups directory %s to exist: %v", backupDir, err)
	}
	foundSnap := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "nexus-backup-") && strings.HasSuffix(e.Name(), ".zip") {
			foundSnap = true
			break
		}
	}
	if !foundSnap {
		t.Fatalf("expected pre-migration VACUUM INTO backup archive under %s, got %+v", backupDir, entries)
	}

	// 3. Existing order preserved 100%, and v3 columns work on UpsertOrderSync / ListActiveOrdersForState.
	orders, err := store.ListNonTerminalOrders(context.Background())
	if err != nil {
		t.Fatalf("ListNonTerminalOrders after migration: %v", err)
	}
	if len(orders) != 1 || orders[0].TMDBID != 603 || orders[0].Title != "The Matrix" {
		t.Fatalf("expected preserved legacy order, got %+v", orders)
	}

	ord := orders[0]
	ord.DownloadID = "SABnzbd_nzo_legacy1"
	ord.DownloadClient = "SABnzbd [Nexus Automate]"
	ord.SABnzbdStatus = "Queued"
	ord.SABnzbdPriority = "Low"
	ord.SABnzbdStage = "Queued #3"
	ord.StallTimerPaused = true
	ord.PausedByFailSafe = true
	if err := store.UpsertOrderSync(context.Background(), ord); err != nil {
		t.Fatalf("UpsertOrderSync v3 fields: %v", err)
	}
	reloaded, err := store.ListActiveOrdersForState(context.Background(), 20)
	if err != nil {
		t.Fatalf("ListActiveOrdersForState reload v3: %v", err)
	}
	if len(reloaded) != 1 || !reloaded[0].StallTimerPaused || !reloaded[0].PausedByFailSafe || reloaded[0].SABnzbdPriority != "Low" || reloaded[0].DownloadClient != "SABnzbd [Nexus Automate]" || reloaded[0].DownloadID != "SABnzbd_nzo_legacy1" {
		t.Fatalf("expected persisted v3 columns, got %+v", reloaded)
	}
}

func TestSABnzbd3TierDownloadClientCloningAndToggleOff(t *testing.T) {
	app := newTestAppForAutomate(t)

	var mu sync.Mutex
	radarrClients := []map[string]any{
		{
			"id":             1,
			"name":           "SABnzbd",
			"implementation": "Sabnzbd",
			"configContract": "SabnzbdSettings",
			"enable":         true,
			"protocol":       "usenet",
			"priority":       1,
			"tags":           []int{},
			"fields": []map[string]any{
				{"name": "host", "value": "sabnzbd"},
				{"name": "port", "value": 8080},
				{"name": "recentMoviePriority", "value": 0},
				{"name": "olderMoviePriority", "value": 0},
			},
		},
	}
	sonarrClients := []map[string]any{
		{
			"id":             10,
			"name":           "SABnzbd",
			"implementation": "Sabnzbd",
			"configContract": "SabnzbdSettings",
			"enable":         true,
			"protocol":       "usenet",
			"priority":       1,
			"tags":           []int{},
			"fields": []map[string]any{
				{"name": "host", "value": "sabnzbd"},
				{"name": "port", "value": 8080},
				{"name": "recentTvPriority", "value": 0},
				{"name": "olderTvPriority", "value": 0},
			},
		},
	}
	nextRadarrClientID := 2
	nextSonarrClientID := 11
	sabPriorityCalls := make(map[string]string)

	app.httpCli = &http.Client{
		Timeout: 5 * time.Second,
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()

			switch r.URL.Host {
			case "radarr.mock.local":
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/tag":
					return jsonResp(200, []arrTagRecord{
						{ID: 101, Label: NexusTalkTagLabel},
						{ID: 102, Label: AutomateTagLabel},
					}), nil
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/downloadclient":
					return jsonResp(200, radarrClients), nil
				case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v3/downloadclient/"):
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					cid := jsonNumberToInt(body["id"])
					for i := range radarrClients {
						if jsonNumberToInt(radarrClients[i]["id"]) == cid {
							radarrClients[i] = body
						}
					}
					return jsonResp(202, body), nil
				case r.Method == http.MethodPost && r.URL.Path == "/api/v3/downloadclient":
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					body["id"] = nextRadarrClientID
					nextRadarrClientID++
					radarrClients = append(radarrClients, body)
					return jsonResp(201, body), nil
				case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v3/downloadclient/"):
					var id int
					_, _ = fmt.Sscanf(strings.TrimPrefix(r.URL.Path, "/api/v3/downloadclient/"), "%d", &id)
					kept := make([]map[string]any, 0, len(radarrClients))
					for _, dc := range radarrClients {
						if jsonNumberToInt(dc["id"]) != id {
							kept = append(kept, dc)
						}
					}
					radarrClients = kept
					return jsonResp(200, map[string]any{}), nil
				}
			case "sonarr.mock.local":
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/tag":
					return jsonResp(200, []arrTagRecord{
						{ID: 201, Label: NexusTalkTagLabel},
						{ID: 202, Label: AutomateTagLabel},
					}), nil
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/downloadclient":
					return jsonResp(200, sonarrClients), nil
				case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v3/downloadclient/"):
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					cid := jsonNumberToInt(body["id"])
					for i := range sonarrClients {
						if jsonNumberToInt(sonarrClients[i]["id"]) == cid {
							sonarrClients[i] = body
						}
					}
					return jsonResp(202, body), nil
				case r.Method == http.MethodPost && r.URL.Path == "/api/v3/downloadclient":
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					body["id"] = nextSonarrClientID
					nextSonarrClientID++
					sonarrClients = append(sonarrClients, body)
					return jsonResp(201, body), nil
				case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v3/downloadclient/"):
					var id int
					_, _ = fmt.Sscanf(strings.TrimPrefix(r.URL.Path, "/api/v3/downloadclient/"), "%d", &id)
					kept := make([]map[string]any, 0, len(sonarrClients))
					for _, dc := range sonarrClients {
						if jsonNumberToInt(dc["id"]) != id {
							kept = append(kept, dc)
						}
					}
					sonarrClients = kept
					return jsonResp(200, map[string]any{}), nil
				}
			case "www.imdb.com":
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{"text/html"}},
					Body:       io.NopCloser(strings.NewReader("<html><head><title>The Matrix (1999) - IMDb</title></head></html>")),
				}, nil
			case "sabnzbd.mock.local":
				q := r.URL.Query()
				mode := q.Get("mode")
				name := q.Get("name")
				if mode == "queue" && name == "priority" {
					sabPriorityCalls[q.Get("value")] = q.Get("value2")
					return jsonResp(200, map[string]any{"status": true}), nil
				}
				if mode == "queue" {
					return jsonResp(200, map[string]any{
						"queue": map[string]any{
							"slots": []map[string]any{
								{"nzo_id": "nzo_talk", "index": 0, "status": "Downloading", "priority": "Low", "filename": "Talk.Movie.2025"},
								{"nzo_id": "nzo_auto", "index": 1, "status": "Queued", "priority": "High", "filename": "Auto.Movie.2025"},
								{"nzo_id": "nzo_force", "index": 2, "status": "Downloading", "priority": "Force", "filename": "Talk.Forced.2025"},
								{"nzo_id": "nzo_personal", "index": 3, "status": "Queued", "priority": "Normal", "filename": "Personal.Show.S01E01"},
							},
						},
					}), nil
				}
				if mode == "history" {
					return jsonResp(200, map[string]any{"history": map[string]any{"slots": []any{}}}), nil
				}
			}
			return nil, fmt.Errorf("unexpected HTTP request %s %s", r.Method, r.URL.String())
		}),
	}

	app.mu.Lock()
	app.state.SABnzbd = SABnzbdServerConfig{Enabled: true, URL: "http://sabnzbd.mock.local", APIKey: "sab-key", ThreeTierPriority: boolPtr(true)}
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key"}
	app.state.Sonarr = ArrServerConfig{Enabled: true, URL: "http://sonarr.mock.local", APIKey: "son-key"}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{TMDBID: 1, OwnerTag: NexusTalkTagLabel, Status: AutomateOrderStatusDownloading, DownloadID: "nzo_talk"},
		{TMDBID: 2, OwnerTag: AutomateTagLabel, Status: AutomateOrderStatusDownloading, DownloadID: "nzo_auto"},
		{TMDBID: 3, OwnerTag: NexusTalkTagLabel, Status: AutomateOrderStatusDownloading, DownloadID: "nzo_force"},
	}
	app.mu.Unlock()

	if err := app.Reconcile3TierPriority(context.Background()); err != nil {
		t.Fatalf("Reconcile3TierPriority ON failed: %v", err)
	}

	mu.Lock()
	if len(radarrClients) != 3 {
		t.Fatalf("expected 3 Radarr SABnzbd clients (primary + Talk + Automate), got %d: %+v", len(radarrClients), radarrClients)
	}
	if len(sonarrClients) != 3 {
		t.Fatalf("expected 3 Sonarr SABnzbd clients (primary + Talk + Automate), got %d: %+v", len(sonarrClients), sonarrClients)
	}
	findField := func(dc map[string]any, fname string) any {
		fields, _ := dc["fields"].([]map[string]any)
		if fields == nil {
			if raw, ok := dc["fields"].([]any); ok {
				for _, rf := range raw {
					if m, ok := rf.(map[string]any); ok && m["name"] == fname {
						return m["value"]
					}
				}
			}
			return nil
		}
		for _, f := range fields {
			if f["name"] == fname {
				return f["value"]
			}
		}
		return nil
	}
	for _, dc := range radarrClients {
		name, _ := dc["name"].(string)
		prio := jsonNumberToInt(dc["priority"])
		rec := jsonNumberToInt(findField(dc, "recentMoviePriority"))
		switch {
		case strings.HasSuffix(name, sabnzbdClientSuffixTalk):
			if prio != 2 || rec != 0 { // normal=0
				t.Fatalf("Radarr [Nexus Talk] client expected clientPriority=2, normal(0), got prio=%d rec=%d", prio, rec)
			}
		case strings.HasSuffix(name, sabnzbdClientSuffixAutomate):
			if prio != 1 || rec != -1 { // low=-1
				t.Fatalf("Radarr [Nexus Automate] client expected clientPriority=1, low(-1), got prio=%d rec=%d", prio, rec)
			}
		default:
			if prio != 3 || rec != 1 { // high=1
				t.Fatalf("Radarr primary client expected clientPriority=3, high(1), got prio=%d rec=%d", prio, rec)
			}
		}
	}
	// Verify SABnzbd live queue reconciliation: Talk->normal(0), Automate->low(-1), Force untouched, Personal untouched.
	if sabPriorityCalls["nzo_talk"] != "0" || sabPriorityCalls["nzo_auto"] != "-1" {
		t.Fatalf("expected SABnzbd queue reconciliation talk=0 auto=-1, got %+v", sabPriorityCalls)
	}
	if _, touchedForce := sabPriorityCalls["nzo_force"]; touchedForce {
		t.Fatalf("expected Force priority item to remain untouched, calls=%+v", sabPriorityCalls)
	}
	if _, touchedPersonal := sabPriorityCalls["nzo_personal"]; touchedPersonal {
		t.Fatalf("expected personal non-Nexus item to remain untouched, calls=%+v", sabPriorityCalls)
	}
	mu.Unlock()

	// Toggle 3-Tier OFF -> cleanly remove clones & restore primary client to Normal(0).
	app.mu.Lock()
	app.state.SABnzbd.ThreeTierPriority = boolPtr(false)
	app.mu.Unlock()
	if err := app.Reconcile3TierPriority(context.Background()); err != nil {
		t.Fatalf("Reconcile3TierPriority OFF failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(radarrClients) != 1 || len(sonarrClients) != 1 {
		t.Fatalf("expected managed clones removed cleanly when toggled OFF; radarr=%d sonarr=%d", len(radarrClients), len(sonarrClients))
	}
	if rec := jsonNumberToInt(findField(radarrClients[0], "recentMoviePriority")); rec != 0 {
		t.Fatalf("expected primary Radarr SABnzbd recentMoviePriority restored to Normal(0), got %d", rec)
	}
	if rec := jsonNumberToInt(findField(sonarrClients[0], "recentTvPriority")); rec != 0 {
		t.Fatalf("expected primary Sonarr SABnzbd recentTvPriority restored to Normal(0), got %d", rec)
	}
}

func TestFailSafeCrossPauseRecoveryAndTelegramNotice(t *testing.T) {
	app := newTestAppForAutomate(t)

	var mu sync.Mutex
	radarrHealthy := false
	pausedCalls := []string{}
	resumedCalls := []string{}
	tgSent := []string{}

	app.httpCli = &http.Client{
		Timeout: 5 * time.Second,
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			switch r.URL.Host {
			case "www.imdb.com":
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{"text/html"}},
					Body:       io.NopCloser(strings.NewReader("<html><head><title>The Matrix (1999) - IMDb</title></head></html>")),
				}, nil
			case "sabnzbd.mock.local":
				q := r.URL.Query()
				switch q.Get("mode") {
				case "version":
					return jsonResp(200, map[string]any{"version": "4.3.3"}), nil
				case "queue":
					switch q.Get("name") {
					case "pause":
						pausedCalls = append(pausedCalls, q.Get("value"))
						return jsonResp(200, map[string]any{"status": true}), nil
					case "resume":
						resumedCalls = append(resumedCalls, q.Get("value"))
						return jsonResp(200, map[string]any{"status": true}), nil
					default:
						return jsonResp(200, map[string]any{
							"queue": map[string]any{
								"slots": []map[string]any{
									{"nzo_id": "nzo_nexus_1", "status": "Downloading", "priority": "Low"},
									{"nzo_id": "nzo_personal_99", "status": "Downloading", "priority": "High"},
								},
							},
						}), nil
					}
				case "history":
					return jsonResp(200, map[string]any{"history": map[string]any{"slots": []any{}}}), nil
				}
			case "radarr.mock.local":
				if !radarrHealthy {
					return jsonResp(503, map[string]any{"error": "offline"}), nil
				}
				return jsonResp(200, map[string]any{"version": "5.15.0"}), nil
			case "sonarr.mock.local":
				return jsonResp(200, map[string]any{"version": "4.0.11"}), nil
			case "api.telegram.org":
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if txt, _ := body["text"].(string); txt != "" {
					tgSent = append(tgSent, txt)
				}
				return jsonResp(200, map[string]any{"ok": true, "result": map[string]any{"message_id": 1}}), nil
			}
			return nil, fmt.Errorf("unexpected host %s", r.URL.String())
		}),
	}

	app.mu.Lock()
	app.state.SABnzbd = SABnzbdServerConfig{Enabled: true, URL: "http://sabnzbd.mock.local", APIKey: "sab-k"}
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-k"}
	app.state.Sonarr = ArrServerConfig{Enabled: true, URL: "http://sonarr.mock.local", APIKey: "son-k"}
	app.state.Telegram = TelegramConfig{
		BotToken: "123:abc",
		AuthorizedChats: []TelegramAuthorizedChat{
			{ChatID: 2002, Type: "private"},
		},
	}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{TMDBID: 603, Title: "The Matrix", OwnerTag: AutomateTagLabel, Status: AutomateOrderStatusDownloading, DownloadID: "nzo_nexus_1"},
	}
	app.mu.Unlock()

	fs := app.EvaluateAndApplyFailSafe(context.Background(), "monitor_tick")
	if !fs.Active {
		t.Fatalf("expected Fail-Safe Active when Radarr is offline, got %+v", fs)
	}
	mu.Lock()
	if len(pausedCalls) != 1 || pausedCalls[0] != "nzo_nexus_1" {
		t.Fatalf("expected ONLY Nexus item nzo_nexus_1 paused (never nzo_personal_99), got %v", pausedCalls)
	}
	mu.Unlock()

	// Telegram command while Fail-Safe is active must immediately notify about inactive Nexus Talk & unhealthy Radarr.
	app.handleIncomingTelegramMessage(context.Background(), &TelegramMessage{
		MessageID: 10,
		Chat:      TelegramChat{ID: 2002, Type: "private"},
		Text:      "/status",
	})
	mu.Lock()
	if len(tgSent) == 0 || !strings.Contains(tgSent[len(tgSent)-1], "Nexus Talk is currently inactive") || !strings.Contains(tgSent[len(tgSent)-1], "Radarr") {
		t.Fatalf("expected Telegram Fail-Safe notice mentioning Radarr, got %+v", tgSent)
	}
	mu.Unlock()

	// Recover Radarr -> Fail-Safe clears and Nexus paused nzo_id automatically resumes!
	mu.Lock()
	radarrHealthy = true
	mu.Unlock()

	fs2 := app.EvaluateAndApplyFailSafe(context.Background(), "monitor_tick")
	if fs2.Active {
		t.Fatalf("expected Fail-Safe cleared once Radarr recovered, got %+v", fs2)
	}
	mu.Lock()
	if len(resumedCalls) != 1 || resumedCalls[0] != "nzo_nexus_1" {
		t.Fatalf("expected auto-resume of nzo_nexus_1 upon recovery, got %v", resumedCalls)
	}
	mu.Unlock()
}

func TestQueueAware45MinuteStallTimerAndExplicitFailure(t *testing.T) {
	app := newTestAppForAutomate(t)
	enableTestMockSABAndSonarr(app)

	baseNow := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	app.nowFn = func() time.Time { return baseNow }

	var mu sync.Mutex
	sabQueueSlot := map[string]any{
		"nzo_id":     "nzo_stall_1",
		"index":      2,
		"status":     "Queued",
		"priority":   "Low",
		"filename":   "Movie.Test.2025",
		"mb":         4000.0,
		"mbleft":     4000.0,
		"percentage": 0.0,
		"timeleft":   "0:15:00",
	}
	sabHistorySlots := []map[string]any{}
	radarrQueueDeleteCalls := 0
	radarrSearchCalls := 0

	app.httpCli = &http.Client{
		Timeout: 5 * time.Second,
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			switch r.URL.Host {
			case "mock.silo.local":
				return jsonResp(200, []any{}), nil
			case "www.imdb.com":
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{"text/html"}},
					Body:       io.NopCloser(strings.NewReader("<html><head><title>The Matrix (1999) - IMDb</title></head></html>")),
				}, nil
			case "sabnzbd.mock.local":
				q := r.URL.Query()
				switch q.Get("mode") {
				case "version":
					return jsonResp(200, map[string]any{"version": "4.3.3"}), nil
				case "queue":
					if q.Get("name") == "priority" {
						return jsonResp(200, map[string]any{"status": true}), nil
					}
					if sabQueueSlot != nil {
						return jsonResp(200, map[string]any{"queue": map[string]any{"slots": []map[string]any{sabQueueSlot}}}), nil
					}
					return jsonResp(200, map[string]any{"queue": map[string]any{"slots": []any{}}}), nil
				case "history":
					return jsonResp(200, map[string]any{"history": map[string]any{"slots": sabHistorySlots}}), nil
				}
			case "sonarr.mock.local":
				return jsonResp(200, map[string]any{"version": "4.0.11"}), nil
			case "radarr.mock.local":
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/system/status":
					return jsonResp(200, map[string]any{"version": "5.15.0"}), nil
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/tag":
					return jsonResp(200, []arrTagRecord{{ID: 102, Label: AutomateTagLabel}}), nil
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie":
					return jsonResp(200, []radarrMovieRecord{
						{ID: 77, TMDBID: 777, Title: "Queued Movie", Year: 2025, HasFile: false, Monitored: true, Tags: []int{102}},
					}), nil
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/queue":
					return jsonResp(200, map[string]any{
						"records": []radarrQueueRecord{
							{
								ID:                    901,
								MovieID:               77,
								Title:                 "Movie.Test.2025.2160p",
								Status:                "downloading",
								TrackedDownloadState:  "downloading",
								TrackedDownloadStatus: "ok",
								DownloadID:            "nzo_stall_1",
								DownloadClient:        "SABnzbd [Nexus Automate]",
								Size:                  4000000000,
								SizeLeft:              4000000000,
								TimeLeft:              "00:15:00",
							},
						},
					}), nil
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/command":
					return jsonResp(200, []radarrCommandRecord{}), nil
				case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/api/v3/history/"):
					return jsonResp(200, []radarrHistoryRecord{}), nil
				case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v3/queue/"):
					radarrQueueDeleteCalls++
					return jsonResp(200, map[string]any{}), nil
				case r.Method == http.MethodPost && r.URL.Path == "/api/v3/command":
					radarrSearchCalls++
					return jsonResp(201, map[string]any{"id": 500}), nil
				}
			}
			return nil, fmt.Errorf("unexpected call %s %s", r.Method, r.URL.String())
		}),
	}

	app.mu.Lock()
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-k"}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{
			TMDBID:              777,
			ListID:              1,
			Title:               "Queued Movie",
			Year:                2025,
			OwnerTag:            AutomateTagLabel,
			Status:              AutomateOrderStatusDownloading,
			RadarrMovieID:       77,
			DownloadID:          "nzo_stall_1",
			LastQueueProgressAt: baseNow.Add(-60 * time.Minute).Format(time.RFC3339), // >45m old!
			LastQueueBytesLeft:  4000000000,
			OrderedAt:           baseNow.Add(-60 * time.Minute).Format(time.RFC3339),
			UpdatedAt:           baseNow.Add(-60 * time.Minute).Format(time.RFC3339),
		},
	}
	app.mu.Unlock()

	// 1. Queued behind Remux for >45m -> stall timer paused, must NOT blocklist!
	if err := app.pollActiveAutomateOrders(context.Background(), baseNow); err != nil {
		t.Fatalf("poll queued order: %v", err)
	}
	mu.Lock()
	if radarrQueueDeleteCalls != 0 {
		t.Fatalf("expected 0 blocklists while SABnzbd status is Queued, got %d", radarrQueueDeleteCalls)
	}
	mu.Unlock()
	app.mu.RLock()
	if !app.state.AutomateOrders[0].StallTimerPaused || app.state.AutomateOrders[0].SABnzbdQueuePos != 1 {
		t.Fatalf("expected StallTimerPaused=true and SABnzbdQueuePos=1, got %+v", app.state.AutomateOrders[0])
	}
	app.mu.RUnlock()

	// 2. Transition back into active Downloading -> resets LastQueueProgressAt instead of triggering immediate stall!
	mu.Lock()
	sabQueueSlot["status"] = "Downloading"
	sabQueueSlot["index"] = 0
	mu.Unlock()
	later := baseNow.Add(1 * time.Minute)
	app.nowFn = func() time.Time { return later }
	if err := app.pollActiveAutomateOrders(context.Background(), later); err != nil {
		t.Fatalf("poll transition back to Downloading: %v", err)
	}
	mu.Lock()
	if radarrQueueDeleteCalls != 0 {
		t.Fatalf("expected LastQueueProgressAt reset on resume from Queued -> Downloading (no immediate blocklist), got %d", radarrQueueDeleteCalls)
	}
	mu.Unlock()

	// 3. Explicit SABnzbd history failure -> immediate blocklist + replacement search!
	mu.Lock()
	sabHistorySlots = []map[string]any{
		{"nzo_id": "nzo_stall_1", "name": "Movie.Test.2025", "status": "Failed", "fail_message": "Missing articles"},
	}
	mu.Unlock()
	if err := app.pollActiveAutomateOrders(context.Background(), later.Add(30*time.Second)); err != nil {
		t.Fatalf("poll explicit SABnzbd failure: %v", err)
	}
	mu.Lock()
	if radarrQueueDeleteCalls != 1 || radarrSearchCalls != 1 {
		t.Fatalf("expected immediate blocklist(1) + search(1) on SABnzbd history failure, got delete=%d search=%d", radarrQueueDeleteCalls, radarrSearchCalls)
	}
	mu.Unlock()
}

func TestJobsDragAndDropReorderPersistenceAndQuarantineClear(t *testing.T) {
	app := newTestAppForAutomate(t)
	dbPath := filepath.Join(t.TempDir(), "nexus.db")
	store, err := NewSQLiteEventStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteEventStore: %v", err)
	}
	defer store.Close()
	app.eventStore = store

	app.mu.Lock()
	app.state.CachedLists = []MDBListMeta{
		{ID: 11, Name: "List Alpha"},
		{ID: 12, Name: "List Beta"},
	}
	app.state.Rules = map[int]*ListSyncRule{
		11: {ListID: 11, Enabled: true, AutomateEnabled: true, AutomateConfigured: true, AutomateID: 1, AutomatePriority: 1},
		12: {ListID: 12, Enabled: true, AutomateEnabled: true, AutomateConfigured: true, AutomateID: 2, AutomatePriority: 2},
	}
	app.recordAutomateQuarantineLocked("movie", 555, "Quarantined Flick", 2024, 11, "List Alpha", AutomateQuarantineReasonImportFailed, "2024-01-01", time.Now().UTC())
	app.mu.Unlock()

	mux := http.NewServeMux()
	app.registerAutomateRoutes(mux)

	// Reorder so List Beta (12) precedes List Alpha (11)
	req := httptest.NewRequest(http.MethodPost, "/api/automate/jobs/reorder", bytes.NewBufferString(`{"ordered_list_ids":[12,11]}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("jobs/reorder status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Reload persisted ranks from SQLite kv_runtime after flushing async ops
	_ = store.Flush(context.Background())
	ranks, ok, err := store.GetRuntimeKV(context.Background(), "automate_job_priority_ranks")
	if err != nil || !ok || !strings.Contains(ranks, `"12":20`) {
		t.Fatalf("expected list 12 user priority rank=20 persisted in kv_runtime, ok=%v err=%v val=%q", ok, err, ranks)
	}

	// Clear quarantine item via API
	qReq := httptest.NewRequest(http.MethodPost, "/api/automate/quarantine/clear", bytes.NewBufferString(`{"tmdb_id":555,"media_type":"movie"}`))
	qRec := httptest.NewRecorder()
	mux.ServeHTTP(qRec, qReq)
	if qRec.Code != http.StatusOK {
		t.Fatalf("quarantine/clear status=%d body=%s", qRec.Code, qRec.Body.String())
	}
	app.mu.RLock()
	_, stillQ := app.state.AutomateQuarantine["movie:555"]
	app.mu.RUnlock()
	if stillQ {
		t.Fatalf("expected quarantine item 555 cleared from state")
	}
}

func TestTelegramSearchExpressDisambiguationForceAnd15mExpiry(t *testing.T) {
	app := newTestAppForAutomate(t)
	enableTestMockSABAndSonarr(app)

	baseNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	app.nowFn = func() time.Time { return baseNow }

	var mu sync.Mutex
	sentMsgs := []string{}
	sabForced := ""
	radarrAddedTitle := ""

	app.httpCli = &http.Client{
		Timeout: 5 * time.Second,
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			switch r.URL.Host {
			case "www.imdb.com":
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{"text/html"}},
					Body:       io.NopCloser(strings.NewReader("<html><head><title>The Matrix (1999) - IMDb</title></head></html>")),
				}, nil
			case "sabnzbd.mock.local":
				q := r.URL.Query()
				if q.Get("mode") == "queue" && q.Get("name") == "priority" {
					sabForced = q.Get("value") + ":" + q.Get("value2")
					return jsonResp(200, map[string]any{"status": true}), nil
				}
				return jsonResp(200, map[string]any{"version": "4.3.3", "queue": map[string]any{"slots": []any{}}}), nil
			case "sonarr.mock.local":
				return jsonResp(200, map[string]any{"version": "4.0.11"}), nil
			case "radarr.mock.local":
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/system/status":
					return jsonResp(200, map[string]any{"version": "5.15.0"}), nil
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/qualityprofile":
					return jsonResp(200, []map[string]any{{"id": 1, "name": "4K Movie"}}), nil
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/rootfolder":
					return jsonResp(200, []map[string]any{{"id": 1, "path": "/movies", "freeSpace": 500 << 30}}), nil
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie/lookup/tmdb":
					return jsonResp(200, map[string]any{"tmdbId": 603, "imdbId": "tt0133093", "title": "The Matrix", "year": 1999}), nil
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie/lookup":
					term := strings.ToLower(r.URL.Query().Get("term"))
					if strings.Contains(term, "tt0133093") {
						return jsonResp(200, []map[string]any{{"tmdbId": 603, "imdbId": "tt0133093", "title": "The Matrix", "year": 1999}}), nil
					}
					return jsonResp(200, []map[string]any{
						{"tmdbId": 603, "imdbId": "tt0133093", "title": "The Matrix", "year": 1999, "ratings": map[string]any{"tmdb": map[string]any{"value": 8.7}}},
						{"tmdbId": 604, "imdbId": "tt0234215", "title": "The Matrix Reloaded", "year": 2003, "ratings": map[string]any{"tmdb": map[string]any{"value": 7.1}}},
					}), nil
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie":
					return jsonResp(200, []radarrMovieRecord{}), nil
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/tag":
					return jsonResp(200, []arrTagRecord{{ID: 101, Label: NexusTalkTagLabel}}), nil
				case r.Method == http.MethodPost && r.URL.Path == "/api/v3/tag":
					return jsonResp(201, arrTagRecord{ID: 101, Label: NexusTalkTagLabel}), nil
				case r.Method == http.MethodPost && r.URL.Path == "/api/v3/movie":
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					radarrAddedTitle, _ = body["title"].(string)
					return jsonResp(201, map[string]any{"id": 888, "tmdbId": 603, "title": radarrAddedTitle, "year": 1999}), nil
				case r.Method == http.MethodPost && r.URL.Path == "/api/v3/command":
					return jsonResp(201, map[string]any{"id": 999}), nil
				}
			case "mock.silo.local":
				return jsonResp(200, []any{}), nil
			case "api.telegram.org":
				if strings.HasSuffix(r.URL.Path, "/answerCallbackQuery") {
					return jsonResp(200, map[string]any{"ok": true, "result": true}), nil
				}
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if txt, _ := body["text"].(string); txt != "" {
					sentMsgs = append(sentMsgs, txt)
				}
				return jsonResp(200, map[string]any{"ok": true, "result": map[string]any{"message_id": len(sentMsgs) + 1}}), nil
			}
			return nil, fmt.Errorf("unexpected HTTP %s %s", r.Method, r.URL.String())
		}),
	}

	app.mu.Lock()
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-k", DefaultQualityProfileID: 1, DefaultRootFolder: "/movies"}
	app.state.Telegram = TelegramConfig{
		BotToken:        "123:abc",
		AuthorizedChats: []TelegramAuthorizedChat{{ChatID: 2002, Type: "private"}},
	}
	app.state.NexusTalk = NexusTalkConfig{
		Presets:         []NexusTalkPreset{{ID: "nt-4k", Name: "4K Movie", ProfileMode: "existing", RadarrProfileID: 1, RootFolder: "/movies"}},
		DefaultPresetID: "nt-4k",
		PendingRequests: []NexusTalkPendingRequest{
			{ID: "stale-old", ChatID: 2002, Title: "Old Stale Film", CreatedAt: baseNow.Add(-20 * time.Minute).Format(time.RFC3339)},
			{ID: "fresh-prev", ChatID: 2002, Title: "Recent Search Card", CreatedAt: baseNow.Add(-2 * time.Minute).Format(time.RFC3339)},
		},
	}
	app.mu.Unlock()

	// 1. Bare /express must prune >15m stale requests AND NOT grab "Recent Search Card" — it must prompt for a link or title.
	app.handleIncomingTelegramMessage(context.Background(), &TelegramMessage{
		MessageID: 1,
		Chat:      TelegramChat{ID: 2002, Type: "private"},
		Text:      "/express",
	})
	mu.Lock()
	if len(sentMsgs) == 0 || !strings.Contains(sentMsgs[len(sentMsgs)-1], "Send a movie link or title") {
		t.Fatalf("expected bare /express prompt, got %+v", sentMsgs)
	}
	mu.Unlock()
	app.mu.RLock()
	for _, pr := range app.state.NexusTalk.PendingRequests {
		if pr.ID == "stale-old" {
			t.Fatalf("expected 15m TTL expiry to remove stale-old pending request")
		}
	}
	app.mu.RUnlock()

	// 2. /search Matrix returns 1-10 numbered matches instead of auto-picking #1.
	app.handleIncomingTelegramMessage(context.Background(), &TelegramMessage{
		MessageID: 2,
		Chat:      TelegramChat{ID: 2002, Type: "private"},
		Text:      "/search Matrix",
	})
	mu.Lock()
	last := sentMsgs[len(sentMsgs)-1]
	if !strings.Contains(last, "1.") || !strings.Contains(last, "2.") || !strings.Contains(last, "The Matrix Reloaded") {
		t.Fatalf("expected numbered search disambiguation list, got %q", last)
	}
	mu.Unlock()

	// 3. iOS Share Sheet caption + link triggers immediate Express download.
	app.handleIncomingTelegramMessage(context.Background(), &TelegramMessage{
		MessageID: 3,
		Chat:      TelegramChat{ID: 2002, Type: "private"},
		Text:      "https://www.imdb.com/title/tt0133093/ express",
	})
	mu.Lock()
	if radarrAddedTitle != "The Matrix" {
		t.Fatalf("expected iOS share caption + link to trigger Express add of The Matrix, got %q (sentMsgs=%+v)", radarrAddedTitle, sentMsgs)
	}
	mu.Unlock()

	// 4. Queue Force callback forces nzo_id priority to force for active Nexus order (and ignores non-Nexus orders).
	app.mu.Lock()
	app.state.AutomateOrders = append(app.state.AutomateOrders, AutomateOrderRecord{
		TMDBID:     604,
		Title:      "The Matrix Reloaded",
		OwnerTag:   NexusTalkTagLabel,
		Status:     AutomateOrderStatusDownloading,
		DownloadID: "nzo_q_force",
	})
	app.mu.Unlock()
	app.handleTelegramCallbackQuery(context.Background(), &TelegramCallbackQuery{
		ID:      "cb-force-1",
		Data:    "nt:force:nzo_q_force",
		Message: &TelegramMessage{MessageID: 4, Chat: TelegramChat{ID: 2002, Type: "private"}},
	})
	mu.Lock()
	if sabForced != "nzo_q_force:2" {
		t.Fatalf("expected nt:force callback to set SABnzbd priority=force (value2=2) on nzo_q_force, got %q", sabForced)
	}
	mu.Unlock()
}

func TestBeta2LedgerAuditExportAndFillupSummaryFixes(t *testing.T) {
	app := newTestAppForAutomate(t)
	dbPath := filepath.Join(t.TempDir(), "nexus.db")
	store, err := NewSQLiteEventStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteEventStore: %v", err)
	}
	defer store.Close()
	app.eventStore = store

	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	_ = store.RecordCriticalEventSync(context.Background(), LedgerEvent{
		TimestampMs: nowMs,
		Module:      "nexus_sync",
		Category:    "sync",
		ListID:      10,
		ListName:    "Watchlist",
		Summary:     "Synced 5 items",
	})

	// Audit export must use [NEXUS_LIST] and never [NEXUS_SYNC]
	mux := http.NewServeMux()
	app.registerLedgerRoutes(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/audit-log?hours=24", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("audit export status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "[NEXUS_LIST") || strings.Contains(rec.Body.String(), "[NEXUS_SYNC") {
		t.Fatalf("expected [NEXUS_LIST] and zero [NEXUS_SYNC] in audit export:\n%s", rec.Body.String())
	}

	// Verify syncTerminalOrderToNexusTalkItemsLocked sets terminal delivered state
	nt := NexusTalkConfig{
		Items: []NexusTalkItem{
			{TMDBID: 603, Title: "The Matrix", Status: "downloading"},
		},
	}
	syncTerminalOrderToNexusTalkItemsLocked(&nt, AutomateOrderRecord{
		TMDBID: 603,
		Status: AutomateOrderStatusComplete,
	}, now.Format(time.RFC3339))
	if nt.Items[0].Status != AutomateOrderStatusComplete {
		t.Fatalf("expected terminal complete synced back to NexusTalk.Items, got %q", nt.Items[0].Status)
	}
}

func jsonResp(status int, payload any) *http.Response {
	b, _ := json.Marshal(payload)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(b)),
	}
}
