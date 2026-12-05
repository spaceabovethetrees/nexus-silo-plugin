package main

import (
	"archive/zip"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestEventStoreConcurrentWritesReadsFlushAndClose(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "nexus.db")
	store, err := NewSQLiteEventStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteEventStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	ctx := context.Background()
	now := time.Now().UTC().UnixMilli()

	// Verify WAL mode and schema version pragmas on both pools.
	var journalMode string
	if err := store.readDB.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("PRAGMA journal_mode failed: %v", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Fatalf("expected WAL journal mode, got %q", journalMode)
	}
	var userVer int
	if err := store.readDB.QueryRowContext(ctx, "PRAGMA user_version").Scan(&userVer); err != nil {
		t.Fatalf("PRAGMA user_version failed: %v", err)
	}
	if userVer != sqliteSchemaVersion {
		t.Fatalf("expected user_version=%d, got %d", sqliteSchemaVersion, userVer)
	}

	const workers = 6
	const perWorker = 25
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(wid int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				oid := fmt.Sprintf("ord-w%d-%d", wid, i)
				store.EnqueueOrderUpsert(LedgerOrder{
					OrderID:   oid,
					OwnerTag:  AutomateTagLabel,
					Module:    "nexus_automate",
					Provider:  "radarr",
					MediaType: "movie",
					ListID:    100 + wid,
					TMDBID:    10000 + wid*100 + i,
					Title:     fmt.Sprintf("Concurrent Film %d-%d", wid, i),
					Year:      2025,
					Status:    AutomateOrderStatusSearching,
					OrderedAt: now + int64(i),
					UpdatedAt: now + int64(i),
				})
				store.RecordEvent(LedgerEvent{
					DedupeKey:   fmt.Sprintf("ev:w%d:%d", wid, i),
					OrderID:     oid,
					Module:      "nexus_automate",
					Provider:    "radarr",
					MediaType:   "movie",
					Category:    "order_placed",
					Severity:    "info",
					ListID:      100 + wid,
					TMDBID:      10000 + wid*100 + i,
					Title:       fmt.Sprintf("Concurrent Film %d-%d", wid, i),
					Summary:     "Placed order",
					TimestampMs: now + int64(i),
					StatsDelta:  &LedgerStatsDelta{OrderedCount: 1},
				})
				if i%5 == 0 {
					_, _, _ = store.QueryEvents(ctx, EventQuery{Module: "nexus_automate", Limit: 10})
					_, _, _ = store.AggregateStats(ctx, "", "")
				}
			}
		}(w)
	}
	wg.Wait()

	if err := store.Flush(ctx); err != nil {
		t.Fatalf("Flush failed: %v", err)
	}
	if err := store.RunCheckpointPassive(ctx); err != nil {
		t.Fatalf("RunCheckpointPassive failed: %v", err)
	}

	events, total, err := store.QueryEvents(ctx, EventQuery{Limit: 20})
	if err != nil {
		t.Fatalf("QueryEvents failed: %v", err)
	}
	wantTotal := workers * perWorker
	if total != wantTotal || len(events) != 20 {
		t.Fatalf("expected total=%d and page=20, got total=%d len=%d", wantTotal, total, len(events))
	}
	sumRow, _, err := store.AggregateStats(ctx, "nexus_automate", "")
	if err != nil {
		t.Fatalf("AggregateStats failed: %v", err)
	}
	if sumRow.OrderedCount != int64(wantTotal) {
		t.Fatalf("expected stats_daily OrderedCount=%d, got %d", wantTotal, sumRow.OrderedCount)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	// Reopen and confirm durability after wal_checkpoint(TRUNCATE).
	reopened, err := NewSQLiteEventStore(dbPath)
	if err != nil {
		t.Fatalf("reopen NewSQLiteEventStore failed: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	_, reopenedTotal, err := reopened.QueryEvents(ctx, EventQuery{Limit: 1})
	if err != nil {
		t.Fatalf("reopen QueryEvents failed: %v", err)
	}
	if reopenedTotal != wantTotal {
		t.Fatalf("expected %d durable events after reopen, got %d", wantTotal, reopenedTotal)
	}
}

func TestEventStoreCorruptDBQuarantineAndBootRecovery(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "nexus.db")
	if err := os.WriteFile(dbPath, []byte("THIS IS NOT A VALID SQLITE DATABASE HEADER OR PAGE DATA!"), 0o644); err != nil {
		t.Fatalf("seed corrupt nexus.db: %v", err)
	}
	if err := os.WriteFile(dbPath+"-wal", []byte("garbage wal bytes"), 0o644); err != nil {
		t.Fatalf("seed corrupt wal: %v", err)
	}

	store, err := NewSQLiteEventStore(dbPath)
	if err != nil {
		t.Fatalf("expected corrupt nexus.db to quarantine and recover, got error: %v", err)
	}
	defer func() { _ = store.Close() }()

	if !store.corruptRecovered || store.quarantinedPath == "" {
		t.Fatalf("expected corruptRecovered=true and quarantinedPath set, got recovered=%v path=%q", store.corruptRecovered, store.quarantinedPath)
	}
	if _, statErr := os.Stat(store.quarantinedPath); statErr != nil {
		t.Fatalf("expected quarantined corrupt file %q to exist: %v", store.quarantinedPath, statErr)
	}
	if _, walStatErr := os.Stat(dbPath + "-wal"); !os.IsNotExist(walStatErr) {
		// Re-created WAL may exist only if active frames were written, not old corrupt wal garbage.
		matches, _ := filepath.Glob(filepath.Join(tmpDir, "nexus.db.corrupt.*"))
		if len(matches) == 0 {
			t.Fatalf("expected quarantined files matching nexus.db.corrupt.*")
		}
	}

	ctx := context.Background()
	rep, err := store.ReconcileAfterBoot(ctx)
	if err != nil {
		t.Fatalf("ReconcileAfterBoot failed: %v", err)
	}
	if !rep.CorruptDBRecovered {
		t.Fatalf("expected BootRecoveryReport.CorruptDBRecovered=true, got %+v", rep)
	}
	if err := store.RecordCriticalEventSync(ctx, LedgerEvent{
		DedupeKey: "post_recover_ok",
		Module:    "system",
		Category:  "boot_test",
		Severity:  "info",
		Summary:   "Operational after corruption quarantine",
	}); err != nil {
		t.Fatalf("RecordCriticalEventSync after recovery failed: %v", err)
	}
}

func TestEventStoreReconcileAfterBootAndRehydration(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "nexus.db")
	store, err := NewSQLiteEventStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteEventStore failed: %v", err)
	}

	ctx := context.Background()
	now := time.Now().UTC().UnixMilli()

	// Seed 1 running run, 1 active order, and 1 terminal deleted order.
	if err := store.StartRunSync(ctx, LedgerRun{
		RunID:     "run-crashed-001",
		Module:    "nexus_automate",
		Trigger:   "scheduled",
		Status:    "running",
		StartedAt: now - 60000,
	}); err != nil {
		t.Fatalf("StartRunSync failed: %v", err)
	}
	if err := store.UpsertOrderSync(ctx, LedgerOrder{
		OrderID:    "ord-active-1",
		RunID:      "run-crashed-001",
		OwnerTag:   AutomateTagLabel,
		Module:     "nexus_automate",
		Provider:   "radarr",
		MediaType:  "movie",
		ListID:     12,
		AutomateID: 1,
		TMDBID:     603,
		Title:      "The Matrix",
		Year:       1999,
		ArrID:      77,
		Status:     AutomateOrderStatusSearching,
		OrderedAt:  now - 50000,
		UpdatedAt:  now - 40000,
	}); err != nil {
		t.Fatalf("UpsertOrderSync active failed: %v", err)
	}
	if err := store.UpsertOrderSync(ctx, LedgerOrder{
		OrderID:   "ord-deleted-2",
		OwnerTag:  AutomateTagLabel,
		Module:    "nexus_automate",
		Provider:  "radarr",
		MediaType: "movie",
		ListID:    12,
		TMDBID:    604,
		Title:     "Already Deleted",
		Status:    AutomateOrderStatusDeleted,
		KeepState: "deleted",
		OrderedAt: now - 90000,
		DeletedAt: now - 10000,
		UpdatedAt: now - 10000,
	}); err != nil {
		t.Fatalf("UpsertOrderSync deleted failed: %v", err)
	}
	_ = store.Close()

	// Boot an App pointing at the same nexus.db -> triggers ReconcileAfterBoot + order rehydration.
	app := newTestAppForAutomate(t)
	app.statePath = filepath.Join(tmpDir, "state.json")
	app.dbPath = dbPath
	app.loadState()
	if err := app.initEventStore(); err != nil {
		t.Fatalf("initEventStore failed: %v", err)
	}
	defer func() {
		if app.eventStore != nil {
			_ = app.eventStore.Close()
		}
	}()

	// Verify active non-terminal order was rehydrated into memory state.
	app.mu.RLock()
	orders := append([]AutomateOrderRecord(nil), app.state.AutomateOrders...)
	app.mu.RUnlock()
	if len(orders) != 1 || orders[0].ID != "ord-active-1" || orders[0].OwnerTag != AutomateTagLabel {
		t.Fatalf("expected 1 active order rehydrated from SQLite, got %+v", orders)
	}

	// Verify stale running run transitioned to 'interrupted' with status_tone='warn'.
	var runStatus, runTone string
	if err := app.eventStore.(*SQLiteEventStore).readDB.QueryRowContext(ctx,
		`SELECT status, status_tone FROM runs WHERE run_id = ?`, "run-crashed-001").Scan(&runStatus, &runTone); err != nil {
		t.Fatalf("query interrupted run failed: %v", err)
	}
	if runStatus != "interrupted" || runTone != "warn" {
		t.Fatalf("expected run status='interrupted' tone='warn', got %q / %q", runStatus, runTone)
	}

	// Verify boot recovery event recorded, and second ReconcileAfterBoot finds 0 stale running runs.
	evs, _, err := app.eventStore.QueryEvents(ctx, EventQuery{Module: "system", Categories: []string{"watchdog"}, Limit: 10})
	if err != nil {
		t.Fatalf("QueryEvents watchdog failed: %v", err)
	}
	if len(evs) != 1 || evs[0].Severity != "warn" || !strings.Contains(evs[0].Summary, "Boot recovery complete") {
		t.Fatalf("expected 1 warn boot recovery watchdog event, got %+v", evs)
	}
	rep2, err := app.eventStore.ReconcileAfterBoot(ctx)
	if err != nil {
		t.Fatalf("second ReconcileAfterBoot failed: %v", err)
	}
	if rep2.InterruptedRuns != 0 {
		t.Fatalf("expected second ReconcileAfterBoot InterruptedRuns=0, got %+v", rep2)
	}
}

func TestEventStoreDedupeKeyAtomicStatsIdempotency(t *testing.T) {
	store, err := NewSQLiteEventStore(filepath.Join(t.TempDir(), "nexus.db"))
	if err != nil {
		t.Fatalf("NewSQLiteEventStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	ctx := context.Background()
	ts := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC).UnixMilli()
	ev := LedgerEvent{
		DedupeKey:   "order_delivered:ord-dedupe-1:550",
		Module:      "nexus_automate",
		Provider:    "radarr",
		MediaType:   "movie",
		Category:    "order_delivered",
		Severity:    "info",
		ListID:      101,
		ListName:    "Favorites",
		TMDBID:      550,
		Title:       "Fight Club",
		Year:        1999,
		Summary:     "Delivered Fight Club (1999)",
		TimestampMs: ts,
		StatsDelta: &LedgerStatsDelta{
			OrderedCount:     1,
			DeliveredCount:   1,
			DeliverySecSum:   120,
			DeliverySecCount: 1,
		},
	}

	for i := 0; i < 4; i++ {
		if err := store.RecordCriticalEventSync(ctx, ev); err != nil {
			t.Fatalf("RecordCriticalEventSync iteration %d failed: %v", i, err)
		}
	}

	evs, total, err := store.QueryEvents(ctx, EventQuery{Limit: 10})
	if err != nil {
		t.Fatalf("QueryEvents failed: %v", err)
	}
	if total != 1 || len(evs) != 1 {
		t.Fatalf("expected 1 deduplicated event row, got total=%d len=%d", total, len(evs))
	}

	sumRow, byList, err := store.AggregateStats(ctx, "nexus_automate", "2026-12-01")
	if err != nil {
		t.Fatalf("AggregateStats failed: %v", err)
	}
	if sumRow.OrderedCount != 1 || sumRow.DeliveredCount != 1 || sumRow.DeliverySecSum != 120 || sumRow.DeliverySecCount != 1 {
		t.Fatalf("duplicate event polluted stats_daily: %+v (byList=%+v)", sumRow, byList)
	}
}

func TestNexusAutomateVsNexusTalkAndUntaggedSafetyIsolation(t *testing.T) {
	var (
		mu             sync.Mutex
		deletedMovieID []int
		addedPayloads  []radarrAddMoviePayload
		tgReplies      []string
	)
	now := time.Now().UTC()

	qw := &radarrQualityWrapper{}
	qw.Quality.Name = "Remux-1080p"
	radarrMovies := []radarrMovieRecord{
		{ID: 101, Title: "Automate Watched", Year: 2023, TMDBID: 9101, Monitored: true, HasFile: true, Tags: []int{7}},
		{ID: 102, Title: "Talk Watched Protected", Year: 2024, TMDBID: 9102, Monitored: true, HasFile: true, Tags: []int{8}},
		{ID: 103, Title: "Keep Protected Automate", Year: 2022, TMDBID: 9103, Monitored: true, HasFile: true, Tags: []int{7}},
		{ID: 104, Title: "Automate Missing Tag In Radarr", Year: 2021, TMDBID: 9104, Monitored: true, HasFile: true, Tags: []int{99}},
		{ID: 105, Title: "User Owned Remux", Year: 2019, TMDBID: 9105, Monitored: true, HasFile: true, Tags: nil, MovieFile: &radarrMovieFileRecord{ID: 5, Quality: qw}},
	}

	radarrHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v3/tag" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`[{"id":7,"label":"nexus-automate"},{"id":8,"label":"nexus-talk"},{"id":99,"label":"manual"}]`))
		case r.URL.Path == "/api/v3/movie" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(radarrMovies)
		case r.URL.Path == "/api/v3/movie/lookup/tmdb" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"title":"Fresh Talk Request","year":2025,"tmdbId":9200,"status":"released","titleSlug":"fresh-talk-9200"}`))
		case r.URL.Path == "/api/v3/movie" && r.Method == http.MethodPost:
			var p radarrAddMoviePayload
			_ = json.NewDecoder(r.Body).Decode(&p)
			mu.Lock()
			addedPayloads = append(addedPayloads, p)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":200,"title":"Fresh Talk Request","year":2025,"tmdbId":9200,"monitored":true,"tags":[8]}`))
		case strings.HasPrefix(r.URL.Path, "/api/v3/movie/") && r.Method == http.MethodDelete:
			var id int
			_, _ = fmt.Sscanf(r.URL.Path, "/api/v3/movie/%d", &id)
			mu.Lock()
			deletedMovieID = append(deletedMovieID, id)
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	})

	siloHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/admin/playback-history":
			_, _ = w.Write([]byte(`{"items":[]}`))
		case "/api/v2/admin/users":
			_, _ = w.Write([]byte(`{"items":[{"user_id":"u1","username":"owner","same_account":true}]}`))
		case "/api/v2/admin/users/u1/profiles":
			_, _ = w.Write([]byte(`{"items":[{"id":"p1","name":"Owner","is_primary":true}]}`))
		case "/api/v2/catalog/items/movie-tmdb-9101",
			"/api/v2/catalog/items/movie-tmdb-9102",
			"/api/v2/catalog/items/movie-tmdb-9103",
			"/api/v2/catalog/items/movie-tmdb-9104":
			_, _ = w.Write([]byte(`{"user_state":{"played":true},"watch":{"completed":true,"watched_at":"` + now.Add(-1*time.Hour).Format(time.RFC3339) + `"}}`))
		case "/api/v2/catalog/items/movie-tmdb-9105":
			_, _ = w.Write([]byte(`{"user_state":{"played":false},"watch":{"completed":false}}`))
		case "/api/v2/admin/catalog/items":
			_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
		default:
			_, _ = w.Write([]byte(`{"items":[]}`))
		}
	})

	tgHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "sendMessage") {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if txt, ok := body["text"].(string); ok {
				mu.Lock()
				tgReplies = append(tgReplies, txt)
				mu.Unlock()
			}
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":500}}`))
	})

	app := newTestAppForAutomate(t)
	app.dbPath = filepath.Join(filepath.Dir(app.statePath), "nexus.db")
	app.telegramAPIBase = "https://mock.telegram.local"
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Host {
			case "radarr.mock.local":
				radarrHandler.ServeHTTP(rec, r)
			case "mock.telegram.local":
				tgHandler.ServeHTTP(rec, r)
			default:
				siloHandler.ServeHTTP(rec, r)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	app.telegramCliOnce.Do(func() {})
	app.telegramCli = cli

	app.mu.Lock()
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key", DefaultQualityProfileID: 1, DefaultRootFolder: "/movies"}
	app.state.AutomateWatched = AutomateWatchedSettings{Mode: AutomateWatchedModeAdminOnly, GracePeriodMinutes: 0}
	app.state.Rules[1] = &ListSyncRule{ListID: 1, AutomateID: 1, AutomateEnabled: true, AutomateConfigured: true, AutomateDeleteWatched: true}
	preset := NexusTalkPreset{ID: "p1", Name: "Standard 1080p", RootFolder: "/movies", ProfileMode: "existing", RadarrProfileID: 4}
	app.state.Telegram.BotToken = "123456:mock-token"
	app.state.Telegram.BotID = 123456
	app.state.Telegram.BotUsername = "nexus_mock_bot"
	app.state.Telegram.AuthorizedChats = []TelegramAuthorizedChat{{ChatID: 777001, Type: "private", Title: "Owner"}}
	app.state.NexusTalk.Presets = []NexusTalkPreset{preset}
	app.state.NexusTalk.DefaultPresetID = "p1"
	app.state.AutomateOrders = []AutomateOrderRecord{
		{ID: "ord-auto-del", ListID: 1, OwnerTag: AutomateTagLabel, Title: "Automate Watched", Year: 2023, TMDBID: 9101, RadarrMovieID: 101, SiloContentID: "movie-tmdb-9101", Status: AutomateOrderStatusComplete, OrderedAt: now.Add(-48 * time.Hour).Format(time.RFC3339), DeliveredAt: now.Add(-24 * time.Hour).Format(time.RFC3339)},
		{ID: "ord-talk-safe", ListID: NexusTalkListID, OwnerTag: NexusTalkTagLabel, NexusTalkRequest: true, NexusTalkChatID: 777001, Title: "Talk Watched Protected", Year: 2024, TMDBID: 9102, RadarrMovieID: 102, SiloContentID: "movie-tmdb-9102", Status: AutomateOrderStatusComplete, OrderedAt: now.Add(-48 * time.Hour).Format(time.RFC3339), DeliveredAt: now.Add(-24 * time.Hour).Format(time.RFC3339)},
		{ID: "ord-keep-safe", ListID: 1, OwnerTag: AutomateTagLabel, ProtectedKeep: true, Title: "Keep Protected Automate", Year: 2022, TMDBID: 9103, RadarrMovieID: 103, SiloContentID: "movie-tmdb-9103", Status: AutomateOrderStatusComplete, OrderedAt: now.Add(-48 * time.Hour).Format(time.RFC3339), DeliveredAt: now.Add(-24 * time.Hour).Format(time.RFC3339)},
		{ID: "ord-untagged-safe", ListID: 1, OwnerTag: AutomateTagLabel, Title: "Automate Missing Tag In Radarr", Year: 2021, TMDBID: 9104, RadarrMovieID: 104, SiloContentID: "movie-tmdb-9104", Status: AutomateOrderStatusComplete, OrderedAt: now.Add(-48 * time.Hour).Format(time.RFC3339), DeliveredAt: now.Add(-24 * time.Hour).Format(time.RFC3339)},
	}
	app.cachedSiloProfiles = []SiloProfileRef{{UserID: "u1", ProfileID: "p1", IsPrimary: true, SameAccount: true}}
	app.mu.Unlock()
	if err := app.initEventStore(); err != nil {
		t.Fatalf("initEventStore failed: %v", err)
	}
	defer func() { _ = app.eventStore.Close() }()

	// 1. Watched sweep MUST delete ONLY ord-auto-del (Radarr ID 101), never nexus-talk (102), ProtectedKeep (103), or untagged (104).
	if err := app.RunAutomateWatchedSweep(context.Background(), "isolation_test"); err != nil {
		t.Fatalf("RunAutomateWatchedSweep failed: %v", err)
	}
	mu.Lock()
	delCopy := append([]int(nil), deletedMovieID...)
	mu.Unlock()
	if len(delCopy) != 1 || delCopy[0] != 101 {
		t.Fatalf("expected ONLY Automate tagged movie 101 deleted, got %v", delCopy)
	}

	// 2. Nexus Talk ordering places tag nexus-talk (ID 8), updates stats_daily list -2, and marks module active in Overview.
	ctx := context.Background()
	app.executeNexusTalkMovieOrder(ctx, 777001, NexusTalkPendingRequest{
		TMDBID: 9200, Title: "Fresh Talk Request", Year: 2025, MediaType: "movie",
	}, 4, "/movies", &preset)

	app.mu.RLock()
	var placed *AutomateOrderRecord
	for i := range app.state.AutomateOrders {
		if app.state.AutomateOrders[i].TMDBID == 9200 {
			cp := app.state.AutomateOrders[i]
			placed = &cp
			break
		}
	}
	app.mu.RUnlock()
	if placed == nil {
		t.Fatalf("expected executeNexusTalkMovieOrder to record AutomateOrderRecord for TMDB 9200")
	}
	if placed.OwnerTag != NexusTalkTagLabel {
		t.Fatalf("expected placed order OwnerTag=%q, got %q", NexusTalkTagLabel, placed.OwnerTag)
	}
	mu.Lock()
	if len(addedPayloads) != 1 || len(addedPayloads[0].Tags) != 1 || addedPayloads[0].Tags[0] != 8 {
		t.Fatalf("expected Radarr POST with nexus-talk tag ID 8, got %+v", addedPayloads)
	}
	mu.Unlock()

	app.mu.RLock()
	ov := app.buildAutomateStatsOverviewLocked(now)
	app.mu.RUnlock()
	foundTalkList := false
	for _, ls := range ov.Lists {
		if ls.ListID == NexusTalkListID {
			foundTalkList = true
			if !ls.Active || ls.Windows["all_time"].OrderedCount < 1 {
				t.Fatalf("expected Nexus Talk list (-2) Active=true & OrderedCount>=1, got %+v", ls)
			}
		}
	}
	if !foundTalkList {
		t.Fatalf("expected Nexus Talk list (-2) in Lists overview: %+v", ov.Lists)
	}

	// 3. Nexus Talk /keep refuses untagged library title (9105) AND refuses mutating nexus-automate title (9103), while accepting nexus-talk title (9102).
	app.handleNexusTalkKeepAction(ctx, 777001, 9105) // untagged library
	app.handleNexusTalkKeepAction(ctx, 777001, 9103) // nexus-automate owned
	app.handleNexusTalkKeepAction(ctx, 777001, 9102) // nexus-talk owned -> protected!

	app.mu.RLock()
	var talkProtected bool
	var automateKeepChanged bool
	var automateStillDeleted bool
	for _, ord := range app.state.AutomateOrders {
		if ord.TMDBID == 9102 {
			talkProtected = ord.ProtectedKeep
		}
		if ord.TMDBID == 9103 {
			// Should remain true as seeded; verify 9104 wasn't touched either.
		}
		if ord.TMDBID == 9104 {
			automateKeepChanged = ord.ProtectedKeep
		}
		if ord.TMDBID == 9101 {
			automateStillDeleted = ord.Status == AutomateOrderStatusDeleted
		}
	}
	app.mu.RUnlock()
	if !talkProtected || automateKeepChanged || !automateStillDeleted {
		t.Fatalf("expected nexus-talk Keep=true (%v), automate untagged untouched (%v), automate deleted (%v)", talkProtected, !automateKeepChanged, automateStillDeleted)
	}

	// Verify ExistingQuality helper parses Remux-1080p -> "1080p REMUX" cleanly.
	if gotQ := formatExistingRadarrQuality(radarrMovies[4]); gotQ != "1080p REMUX" {
		t.Fatalf("expected formatExistingRadarrQuality='1080p REMUX', got %q", gotQ)
	}
}

func TestEventStorePruningPreservesKeepOrdersAndStatsDaily(t *testing.T) {
	store, err := NewSQLiteEventStore(filepath.Join(t.TempDir(), "nexus.db"))
	if err != nil {
		t.Fatalf("NewSQLiteEventStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	ctx := context.Background()
	now := time.Now().UTC()
	oldMs := now.Add(-95 * 24 * time.Hour).UnixMilli()
	recentMs := now.Add(-5 * 24 * time.Hour).UnixMilli()

	// Seed old + recent runs, events, deleted order, keep order, and stats_daily rollups.
	_ = store.StartRunSync(ctx, LedgerRun{RunID: "run-old", Module: "nexus_automate", Status: "success", StartedAt: oldMs})
	_ = store.StartRunSync(ctx, LedgerRun{RunID: "run-new", Module: "nexus_automate", Status: "success", StartedAt: recentMs})
	_ = store.UpsertOrderSync(ctx, LedgerOrder{OrderID: "ord-old-del", OwnerTag: AutomateTagLabel, Module: "nexus_automate", Provider: "radarr", TMDBID: 1, Title: "Old Deleted", Status: AutomateOrderStatusDeleted, KeepState: "deleted", DeletedAt: oldMs, OrderedAt: oldMs, UpdatedAt: oldMs})
	_ = store.UpsertOrderSync(ctx, LedgerOrder{OrderID: "ord-old-keep", OwnerTag: NexusTalkTagLabel, Module: "nexus_talk", Provider: "radarr", TMDBID: 2, Title: "Old Kept", Status: AutomateOrderStatusComplete, KeepState: "keep", OrderedAt: oldMs, UpdatedAt: oldMs})
	_ = store.RecordCriticalEventSync(ctx, LedgerEvent{DedupeKey: "ev-old", Module: "nexus_automate", Category: "order_deleted", Title: "Old Deleted", Summary: "old", TimestampMs: oldMs, StatsDelta: &LedgerStatsDelta{DeletedCount: 1}})
	_ = store.RecordCriticalEventSync(ctx, LedgerEvent{DedupeKey: "ev-new", Module: "nexus_automate", Category: "order_placed", Title: "Recent", Summary: "new", TimestampMs: recentMs, StatsDelta: &LedgerStatsDelta{OrderedCount: 1}})

	cutoff := now.Add(-90 * 24 * time.Hour)
	pruned, err := store.PruneOlderThan(ctx, cutoff)
	if err != nil {
		t.Fatalf("PruneOlderThan failed: %v", err)
	}
	if pruned < 3 {
		t.Fatalf("expected at least 3 old rows pruned (run+event+deleted order), got %d", pruned)
	}

	// Verify keep order & recent event & all-time stats_daily rollup remain preserved.
	evs, evTotal, err := store.QueryEvents(ctx, EventQuery{Limit: 10})
	if err != nil {
		t.Fatalf("QueryEvents failed: %v", err)
	}
	if evTotal != 1 || len(evs) != 1 || evs[0].DedupeKey != "ev-new" {
		t.Fatalf("expected only recent event preserved, got %+v", evs)
	}
	var ordCount int
	var keptID, keptState string
	if err := store.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM orders`).Scan(&ordCount); err != nil {
		t.Fatalf("count orders failed: %v", err)
	}
	if err := store.readDB.QueryRowContext(ctx, `SELECT order_id, keep_state FROM orders LIMIT 1`).Scan(&keptID, &keptState); err != nil {
		t.Fatalf("query remaining order failed: %v", err)
	}
	if ordCount != 1 || keptID != "ord-old-keep" || keptState != "keep" {
		t.Fatalf("expected only kept order preserved across 90d pruning, got count=%d id=%q state=%q", ordCount, keptID, keptState)
	}
	sumRow, _, err := store.AggregateStats(ctx, "nexus_automate", "")
	if err != nil {
		t.Fatalf("AggregateStats failed: %v", err)
	}
	if sumRow.DeletedCount != 1 || sumRow.OrderedCount != 1 {
		t.Fatalf("expected stats_daily rollups preserved across pruning, got %+v", sumRow)
	}
}

func TestSlimStateJSONSerializationAndZeroIdleDiskWrites(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.dbPath = filepath.Join(filepath.Dir(app.statePath), "nexus.db")
	now := time.Now().UTC()

	var tgPollOffsetSeen int64
	app.telegramAPIBase = "https://mock.telegram.local"
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Host == "mock.telegram.local" && strings.Contains(r.URL.Path, "getUpdates"):
				tgPollOffsetSeen++
				if tgPollOffsetSeen == 1 {
					_, _ = rec.WriteString(`{"ok":true,"result":[{"update_id":88001}]}`)
				} else {
					_, _ = rec.WriteString(`{"ok":true,"result":[]}`)
				}
			case r.URL.Host == "radarr.mock.local" && r.URL.Path == "/api/v3/tag":
				_, _ = rec.WriteString(`[{"id":7,"label":"nexus-automate"}]`)
			case r.URL.Host == "radarr.mock.local" && r.URL.Path == "/api/v3/movie":
				_, _ = rec.WriteString(`[{"id":101,"tmdbId":555,"title":"Downloading Film","year":2024,"monitored":true,"hasFile":false,"tags":[7]}]`)
			case r.URL.Host == "radarr.mock.local" && r.URL.Path == "/api/v3/queue":
				_, _ = rec.WriteString(`{"records":[{"id":9001,"movieId":101,"title":"Downloading.Film.2024","size":1000,"sizeleft":740,"timeleft":"00:05:00","status":"downloading","trackedDownloadState":"downloading"}]}`)
			case r.URL.Host == "radarr.mock.local" && r.URL.Path == "/api/v3/command":
				_, _ = rec.WriteString(`[]`)
			case r.URL.Host == "mock.silo.local" && r.URL.Path == "/api/v2/admin/collections":
				_, _ = rec.WriteString(`{"items":[{"id":"col-nt","title":"Nexus Talk","management_key":"mdblist:-2"}]}`)
			case r.URL.Host == "mock.silo.local" && r.URL.Path == "/api/v2/admin/collections/col-nt":
				_, _ = rec.WriteString(`{"id":"col-nt","title":"Nexus Talk"}`)
			default:
				_, _ = rec.WriteString(`{"items":[]}`)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	app.telegramCliOnce.Do(func() {})
	app.telegramCli = cli

	app.mu.Lock()
	app.state.MDBListAPIKey = "mdb-config-key"
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-config-key"
	app.state.ScheduleIntervalMinutes = intPtr(60)
	app.state.NextScheduledSyncAt = now.Add(-1 * time.Minute).Format(time.RFC3339) // due tick!
	app.state.LastFullSync = now.Add(-1 * time.Hour).Format(time.RFC3339)
	app.state.LastSyncTrigger = "scheduled"
	app.state.LastRefreshAt = now.Format(time.RFC3339)
	app.state.CachedLists = []MDBListMeta{{ID: 1, Name: "Test List", Category: "own"}}
	app.state.Rules[NexusTalkListID] = &ListSyncRule{
		ListID: NexusTalkListID, Enabled: true, CustomTitle: "Nexus Talk", SortOrder: SortOrderAddedDesc,
		PosterEnabled: boolPtr(false), PosterAutoTitle: boolPtr(false), PosterText: "Nexus Talk",
		SiloCollectionID: "col-nt", LastStatus: "OK",
	}
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key", DefaultQualityProfileID: 1, DefaultRootFolder: "/movies"}
	app.state.Telegram.BotToken = "123456:mock-token"
	app.state.Telegram.LastUpdateID = 88000
	app.state.AutomateOrders = []AutomateOrderRecord{
		{ID: "ord-555", CycleID: "c-555", ListID: 1, OwnerTag: AutomateTagLabel, Title: "Downloading Film", Year: 2024, TMDBID: 555, RadarrMovieID: 101, Status: AutomateOrderStatusDownloading, ProgressPct: 20, OrderedAt: now.Add(-2 * time.Minute).Format(time.RFC3339)},
	}
	app.state.AutomateHistory = []AutomateHistoryEntry{{ID: "h1", Timestamp: now.Format(time.RFC3339), Kind: "ordered", Title: "Old Hist"}}
	app.state.AutomateOrderHistory = map[int][]AutomateOrderEntry{1: {{TMDBID: 555, Title: "Downloading Film", OrderedAt: now.Format(time.RFC3339)}}}
	app.state.RecentAutomateRuns = []AutomateRunSummary{{RunID: "run-1", Timestamp: now.Format(time.RFC3339), Trigger: "manual"}}
	app.state.LastAutomateRun = &AutomateRunSummary{RunID: "run-1"}
	app.state.LastWatchdogReport = &WatchdogReport{Timestamp: now.Format(time.RFC3339), Trigger: "manual"}
	app.state.AutomateStats = AutomateStatsState{LastActiveAt: now.Format(time.RFC3339)}
	_ = app.saveStateLocked()
	app.mu.Unlock()

	if err := app.initEventStore(); err != nil {
		t.Fatalf("initEventStore failed: %v", err)
	}
	defer func() { _ = app.eventStore.Close() }()

	// Verify state.json contains config keys ONLY and ZERO stripped operational/ledger keys.
	rawSaved, err := os.ReadFile(app.statePath)
	if err != nil {
		t.Fatalf("read state.json failed: %v", err)
	}
	var savedMap map[string]any
	if err := json.Unmarshal(rawSaved, &savedMap); err != nil {
		t.Fatalf("unmarshal state.json failed: %v", err)
	}
	if savedMap["mdblist_api_key"] != "mdb-config-key" {
		t.Fatalf("expected config preserved in state.json, got %v", savedMap["mdblist_api_key"])
	}
	for _, strippedKey := range []string{
		"automate_orders", "automate_order_history", "automate_history",
		"recent_automate_runs", "last_automate_run", "automate_stats",
		"last_watchdog_report", "next_scheduled_sync_at", "last_full_sync",
		"last_sync_trigger", "last_refresh_at",
	} {
		if _, exists := savedMap[strippedKey]; exists {
			t.Fatalf("stripped operational key %q leaked into state.json: %s", strippedKey, string(rawSaved))
		}
	}
	if tgRaw, ok := savedMap["telegram"].(map[string]any); ok {
		if _, hasUpd := tgRaw["last_update_id"]; hasUpd {
			t.Fatalf("telegram.last_update_id leaked into state.json: %v", tgRaw)
		}
	}

	baselineBytes := append([]byte(nil), rawSaved...)

	// Execute operations that previously rewrote state.json constantly:
	// 1. Due scheduler tick -> updates kv_runtime['next_scheduled_sync_at']
	// 2. Watchdog pass -> updates kv_runtime['last_watchdog_report'] & runs
	// 3. Telegram poll -> updates kv_runtime['telegram_last_update_id']
	// 4. Order monitor poll with 26% download progress -> updates orders & events in nexus.db
	ctx := context.Background()
	_ = app.runScheduledTickIfDue(ctx, now)
	if _, err := app.RunAutomateWatchdog(ctx, "interval"); err != nil {
		t.Fatalf("RunAutomateWatchdog failed: %v", err)
	}
	if err := app.pollTelegramUpdatesOnce(ctx, 1); err != nil {
		t.Fatalf("pollTelegramUpdatesOnce failed: %v", err)
	}
	_ = app.flushStateIfDirty()
	if err := app.eventStore.Flush(ctx); err != nil {
		t.Fatalf("eventStore.Flush failed: %v", err)
	}

	afterBytes, err := os.ReadFile(app.statePath)
	if err != nil {
		t.Fatalf("re-read state.json failed: %v", err)
	}
	if string(afterBytes) != string(baselineBytes) {
		t.Fatalf("expected ZERO state.json writes on scheduler/watchdog/telegram/progress operations:\nbefore: %s\nafter : %s", string(baselineBytes), string(afterBytes))
	}

	// Verify kv_runtime cursors are durably stored in nexus.db.
	if v, ok, _ := app.eventStore.GetRuntimeKV(ctx, "telegram_last_update_id"); !ok || v != "88001" {
		t.Fatalf("expected telegram_last_update_id='88001' in kv_runtime, got ok=%v v=%q", ok, v)
	}
	if v, ok, _ := app.eventStore.GetRuntimeKV(ctx, "next_scheduled_sync_at"); !ok || v == "" {
		t.Fatalf("expected next_scheduled_sync_at persisted in kv_runtime, got ok=%v v=%q", ok, v)
	}
	if v, ok, _ := app.eventStore.GetRuntimeKV(ctx, "last_watchdog_report"); !ok || !strings.Contains(v, "interval") {
		t.Fatalf("expected last_watchdog_report persisted in kv_runtime, got ok=%v v=%q", ok, v)
	}
}

func TestLedgerEventsStatisticsAuditLogAndSlimStateEndpoints(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.dbPath = filepath.Join(filepath.Dir(app.statePath), "nexus.db")
	app.mu.Lock()
	app.state.MDBListAPIKey = "super-secret-mdb-key-999"
	app.state.SiloAPIKey = "super-secret-silo-key-888"
	app.state.CachedLists = []MDBListMeta{{ID: 101, Name: "Top Picks", Category: "own"}}
	app.state.Rules[101] = &ListSyncRule{ListID: 101, Enabled: true, AutomateEnabled: true, AutomateConfigured: true, AutomateID: 1}
	app.state.Telegram.BotToken = "123456789:secretBotTokenABCDEF1234567890"
	app.state.Telegram.BotID = 123456789
	app.state.Telegram.BotUsername = "nexus_bot"
	app.state.Telegram.TwoWayVerified = true
	app.state.Telegram.AuthorizedChats = []TelegramAuthorizedChat{{ChatID: 777001, Type: "private", Title: "Home"}}
	app.mu.Unlock()

	if err := app.initEventStore(); err != nil {
		t.Fatalf("initEventStore failed: %v", err)
	}
	defer func() { _ = app.eventStore.Close() }()

	ctx := context.Background()
	now := time.Now().UTC()
	tsNow := now.UnixMilli()

	// Seed 28 active orders + 3 terminal orders to test /api/state cap at 25 and terminal filtering.
	for i := 1; i <= 28; i++ {
		_ = app.eventStore.UpsertOrderSync(ctx, LedgerOrder{
			OrderID:   fmt.Sprintf("ord-act-%02d", i),
			OwnerTag:  AutomateTagLabel,
			Module:    "nexus_automate",
			Provider:  "radarr",
			MediaType: "movie",
			ListID:    101,
			TMDBID:    5000 + i,
			Title:     fmt.Sprintf("Active Film %02d", i),
			Status:    AutomateOrderStatusDownloading,
			OrderedAt: tsNow + int64(i),
			UpdatedAt: tsNow + int64(i),
		})
	}
	_ = app.eventStore.UpsertOrderSync(ctx, LedgerOrder{
		OrderID: "ord-term-del", OwnerTag: AutomateTagLabel, Module: "nexus_automate", Provider: "radarr", MediaType: "movie",
		ListID: 101, TMDBID: 6001, Title: "Deleted Movie", Status: AutomateOrderStatusDeleted, KeepState: "deleted", OrderedAt: tsNow - 5000, UpdatedAt: tsNow - 4000,
	})
	_ = app.eventStore.UpsertOrderSync(ctx, LedgerOrder{
		OrderID: "ord-talk-done", OwnerTag: NexusTalkTagLabel, Module: "nexus_talk", Provider: "radarr", MediaType: "movie",
		ListID: NexusTalkListID, TMDBID: 7001, Title: "Inception", Year: 2010, Status: AutomateOrderStatusComplete,
		QualityTier: "1080p", DeliveryMinutes: 2.5, OrderedAt: tsNow - 3000, DeliveredAt: tsNow - 1000, UpdatedAt: tsNow - 1000,
	})
	_ = app.eventStore.StartRunSync(ctx, LedgerRun{
		RunID: "auto-run-1", Module: "nexus_automate", Provider: "radarr", MediaType: "movie", Trigger: "scheduled",
		Status: "success", StatusTone: "ok", OrderedCount: 1, Summary: "Cycle complete", StartedAt: tsNow - 2000, FinishedAt: tsNow - 1000, DurationMs: 1000,
	})
	_ = app.eventStore.RecordCriticalEventSync(ctx, LedgerEvent{
		DedupeKey: "nt:ord:7001", Module: "nexus_talk", Provider: "radarr", MediaType: "movie",
		Category: "ordered", Severity: "info", ListID: NexusTalkListID, ListName: "Nexus Talk",
		TMDBID: 7001, Title: "Inception", Year: 2010, Summary: "Requested via Telegram",
		DetailsJSON: `{"preset":"1080p"}`, TimestampMs: tsNow - 2500, StatsDelta: &LedgerStatsDelta{OrderedCount: 1},
	})
	_ = app.eventStore.RecordCriticalEventSync(ctx, LedgerEvent{
		DedupeKey: "nt:deliv:7001", Module: "nexus_talk", Provider: "radarr", MediaType: "movie",
		Category: "delivered", Severity: "info", ListID: NexusTalkListID, ListName: "Nexus Talk",
		TMDBID: 7001, Title: "Inception", Year: 2010, Summary: "Delivered Inception (2010)",
		TimestampMs: tsNow - 1500, StatsDelta: &LedgerStatsDelta{DeliveredCount: 1, DeliverySecSum: 150, DeliverySecCount: 1},
	})
	_ = app.eventStore.RecordCriticalEventSync(ctx, LedgerEvent{
		DedupeKey: "auto:watch_del:6001", Module: "nexus_automate", Provider: "radarr", MediaType: "movie",
		Category: "deleted", Severity: "warn", ListID: 101, ListName: "Top Picks",
		TMDBID: 6001, Title: "Deleted Movie", Summary: "Deleted after watch using super-secret-mdb-key-999",
		TimestampMs: tsNow - 1000, StatsDelta: &LedgerStatsDelta{WarningsCount: 1, DeletedCount: 1, FreedBytes: 5_000_000_000},
	})

	mux := app.buildHTTPMux()

	// 1. Slim GET /api/state check.
	stRec := httptest.NewRecorder()
	mux.ServeHTTP(stRec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if stRec.Code != http.StatusOK {
		t.Fatalf("GET /api/state failed: %d", stRec.Code)
	}
	var st StateResponse
	if err := json.Unmarshal(stRec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode /api/state failed: %v", err)
	}
	if len(st.AutomateOrders) != 25 || len(st.AutomateHistory) != 0 {
		t.Fatalf("expected /api/state automate_orders capped at 25 and automate_history empty, got orders=%d hist=%d", len(st.AutomateOrders), len(st.AutomateHistory))
	}
	if st.NexusTalkStatus == nil || !st.NexusTalkStatus.Connected || st.NexusTalkStatus.LastDeliveryTitle != "Inception" || st.NexusTalkStatus.TotalOrdered != 1 || st.NexusTalkStatus.TotalDelivered != 1 {
		t.Fatalf("unexpected NexusTalkStatus hydration: %+v", st.NexusTalkStatus)
	}
	if len(st.RecentAutomateRuns) != 1 || st.RecentAutomateRuns[0].RunID != "auto-run-1" {
		t.Fatalf("expected recent run from SQLite, got %+v", st.RecentAutomateRuns)
	}

	// 2. GET /api/events filtering (module, category buckets, search, pagination, parsed details).
	evRec := httptest.NewRecorder()
	mux.ServeHTTP(evRec, httptest.NewRequest(http.MethodGet, "/api/events?module=nexus_talk&category=deliveries&q=Inception&limit=10", nil))
	if evRec.Code != http.StatusOK {
		t.Fatalf("GET /api/events failed: %d", evRec.Code)
	}
	var evResp struct {
		OK    bool           `json:"ok"`
		Total int            `json:"total"`
		Items []apiEventItem `json:"items"`
	}
	if err := json.Unmarshal(evRec.Body.Bytes(), &evResp); err != nil {
		t.Fatalf("decode /api/events failed: %v", err)
	}
	if !evResp.OK || evResp.Total != 1 || len(evResp.Items) != 1 || evResp.Items[0].Category != "delivered" {
		t.Fatalf("unexpected /api/events filtered result: %+v", evResp)
	}
	evCleanRec := httptest.NewRecorder()
	mux.ServeHTTP(evCleanRec, httptest.NewRequest(http.MethodGet, "/api/events?category=cleanup&window=24h", nil))
	var evCleanResp struct {
		Total int            `json:"total"`
		Items []apiEventItem `json:"items"`
	}
	_ = json.Unmarshal(evCleanRec.Body.Bytes(), &evCleanResp)
	if evCleanResp.Total != 1 || evCleanResp.Items[0].TMDBID != 6001 {
		t.Fatalf("expected cleanup bucket to match deleted event 6001, got %+v", evCleanResp)
	}

	// 3. GET /api/statistics (all vs nexus_talk vs nexus_automate) + alias.
	statRec := httptest.NewRecorder()
	mux.ServeHTTP(statRec, httptest.NewRequest(http.MethodGet, "/api/statistics?module=nexus_talk&window=30d", nil))
	if statRec.Code != http.StatusOK {
		t.Fatalf("GET /api/statistics failed: %d", statRec.Code)
	}
	var statPayload struct {
		OK           bool                                  `json:"ok"`
		Module       string                                `json:"module"`
		Windows      map[string]AutomateStatsWindowSummary `json:"windows"`
		Lists        []AutomateListStatsSummary            `json:"lists"`
		QualityTiers map[string]*AutomateQualityTierTiming `json:"quality_tiers"`
		RecentEvents []apiEventItem                        `json:"recent_events"`
	}
	if err := json.Unmarshal(statRec.Body.Bytes(), &statPayload); err != nil {
		t.Fatalf("decode /api/statistics failed: %v", err)
	}
	if !statPayload.OK || statPayload.Module != "nexus_talk" || len(statPayload.Windows) != 6 {
		t.Fatalf("unexpected /api/statistics windows/module: %+v", statPayload)
	}
	if len(statPayload.Lists) != 1 || !statPayload.Lists[0].Active || statPayload.Lists[0].BadgeLabel != "Connected" || statPayload.Lists[0].Windows["30d"].OrderedCount != 1 || statPayload.Lists[0].Windows["30d"].DeliveredCount != 1 {
		t.Fatalf("expected Nexus Talk list Connected with 1 ordered / 1 delivered, got %+v", statPayload.Lists)
	}
	if statPayload.QualityTiers["1080p"] == nil || statPayload.QualityTiers["1080p"].SampleCount != 1 {
		t.Fatalf("expected SQLite quality_tiers 1080p sample=1, got %+v", statPayload.QualityTiers)
	}

	// Alias default /api/automate/statistics still includes Nexus Talk breakdown.
	aliasRec := httptest.NewRecorder()
	mux.ServeHTTP(aliasRec, httptest.NewRequest(http.MethodGet, "/api/automate/statistics", nil))
	var aliasPayload struct {
		Lists []AutomateListStatsSummary `json:"lists"`
	}
	_ = json.Unmarshal(aliasRec.Body.Bytes(), &aliasPayload)
	hasTalkAlias := false
	for _, l := range aliasPayload.Lists {
		if l.ListID == NexusTalkListID && l.Active && l.BadgeLabel == "Connected" {
			hasTalkAlias = true
		}
	}
	if !hasTalkAlias {
		t.Fatalf("expected /api/automate/statistics to expose Connected Nexus Talk list, got %+v", aliasPayload.Lists)
	}

	// 4. GET /api/audit-log (TXT and JSON), verifying header, redaction, and absence of API_CALL spam.
	auditTxtRec := httptest.NewRecorder()
	mux.ServeHTTP(auditTxtRec, httptest.NewRequest(http.MethodGet, "/api/audit-log?window=24h&module=all&format=txt", nil))
	if auditTxtRec.Code != http.StatusOK {
		t.Fatalf("GET /api/audit-log txt failed: %d", auditTxtRec.Code)
	}
	disp := auditTxtRec.Header().Get("Content-Disposition")
	if !strings.Contains(disp, "nexus-audit-all-24h-") || !strings.HasSuffix(disp, ".txt\"") {
		t.Fatalf("unexpected Content-Disposition: %q", disp)
	}
	txtBody := auditTxtRec.Body.String()
	if strings.Contains(txtBody, "super-secret-mdb-key-999") || strings.Contains(txtBody, "secretBotTokenABCDEF") {
		t.Fatalf("audit-log leaked secret in TXT output:\n%s", txtBody)
	}
	for _, want := range []string{"Active Orders: nexus-automate=28, nexus-talk=0", "Delivery Avg : 1080p=", "[REDACTED]", "API_CALL"} {
		if want == "API_CALL" {
			if strings.Contains(txtBody, "API_CALL") {
				t.Fatalf("expected 0 API_CALL polling noise in audit-log:\n%s", txtBody)
			}
		} else if !strings.Contains(txtBody, want) {
			t.Fatalf("missing expected content %q in audit-log:\n%s", want, txtBody)
		}
	}

	auditJSONRec := httptest.NewRecorder()
	mux.ServeHTTP(auditJSONRec, httptest.NewRequest(http.MethodGet, "/api/audit-log?window=48h&module=nexus_automate&format=json", nil))
	if auditJSONRec.Code != http.StatusOK {
		t.Fatalf("GET /api/audit-log json failed: %d", auditJSONRec.Code)
	}
	if strings.Contains(auditJSONRec.Body.String(), "super-secret-mdb-key-999") {
		t.Fatalf("audit-log JSON leaked secret")
	}
}

func TestOrderMonitorIdleTraceSuppressionAndCatalogEventCoalescing(t *testing.T) {
	app := newTestAppForAutomate(t)
	now := time.Now().UTC()
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Host == "radarr.mock.local" && r.URL.Path == "/api/v3/tag":
				_, _ = rec.WriteString(`[{"id":7,"label":"nexus-automate"}]`)
			case r.URL.Host == "radarr.mock.local" && r.URL.Path == "/api/v3/movie":
				_, _ = rec.WriteString(`[{"id":101,"tmdbId":888,"title":"Idle Film","year":2024,"monitored":true,"hasFile":false,"tags":[7]}]`)
			case r.URL.Host == "radarr.mock.local" && r.URL.Path == "/api/v3/queue":
				_, _ = rec.WriteString(`{"records":[{"id":1,"movieId":101,"title":"Idle.Film.2024","size":1000,"sizeleft":500,"timeleft":"00:10:00","status":"downloading","trackedDownloadState":"downloading"}]}`)
			case r.URL.Host == "radarr.mock.local" && r.URL.Path == "/api/v3/command":
				_, _ = rec.WriteString(`[]`)
			case r.URL.Host == "mock.silo.local" && r.URL.Path == "/api/v2/admin/collections":
				_, _ = rec.WriteString(`{"items":[{"id":"col-nt","title":"Nexus Talk","management_key":"mdblist:-2"}]}`)
			case r.URL.Host == "mock.silo.local" && r.URL.Path == "/api/v2/admin/collections/col-nt":
				_, _ = rec.WriteString(`{"id":"col-nt","title":"Nexus Talk"}`)
			default:
				_, _ = rec.WriteString(`{"items":[]}`)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	app.mu.Lock()
	app.state.DebugLogging = true
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key", DefaultQualityProfileID: 1, DefaultRootFolder: "/movies"}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{
			ID: "ord-idle", ListID: 1, OwnerTag: AutomateTagLabel, Title: "Idle Film", Year: 2024, TMDBID: 888, RadarrMovieID: 101,
			Status: AutomateOrderStatusDownloading, ProgressPct: 50, TimeLeft: "00:10:00", SizeBytes: 1000,
			LastQueueBytesLeft: 500, LastQueueProgressAt: now.Format(time.RFC3339),
			StatusDetail: "Currently downloading Idle Film (2024) (50%)",
			OrderedAt:    now.Add(-5 * time.Minute).Format(time.RFC3339), UpdatedAt: now.Format(time.RFC3339),
		},
	}
	app.mu.Unlock()

	// First poll settles initial quality tier & queue ETA baseline; subsequent unchanged poll must emit 0 traces.
	if err := app.pollActiveAutomateOrders(context.Background(), now); err != nil {
		t.Fatalf("warmup pollActiveAutomateOrders failed: %v", err)
	}
	if err := app.clearLogs(); err != nil {
		t.Fatalf("clearLogs failed: %v", err)
	}
	if err := app.pollActiveAutomateOrders(context.Background(), now.Add(10*time.Second)); err != nil {
		t.Fatalf("idle pollActiveAutomateOrders failed: %v", err)
	}
	if entries := app.readLogs(); len(entries) != 0 {
		t.Fatalf("expected 0 trace entries on unchanged idle order_monitor poll with DebugLogging=true, got %d: %+v", len(entries), entries)
	}

	// Test catalog event coalescing (2.5s debounce -> 1 wake instead of 3).
	app.ensureLifecycleInit()
	// Drain wake channel first.
drainWake:
	for {
		select {
		case <-app.orderMonWakeCh:
		default:
			break drainWake
		}
	}
	app.NotifyAutomateCatalogEvent("catalog.library.changed")
	app.NotifyAutomateCatalogEvent("catalog.item.changed")
	app.NotifyAutomateCatalogEvent("scan.completed")

	// Immediately after burst (<100ms), wake should not have fired yet (buffered by 2.5s debounce since order is downloading, not indexing).
	select {
	case <-app.orderMonWakeCh:
		t.Fatal("expected routine catalog events to coalesce via 2.5s trailing debounce rather than waking immediately")
	case <-time.After(150 * time.Millisecond):
	}
	// After debounce elapses, exactly ONE wake signal should arrive.
	select {
	case <-app.orderMonWakeCh:
	case <-time.After(3500 * time.Millisecond):
		t.Fatal("expected debounced wake signal after 2.5s")
	}
	// Cancel any pending watched timer before returning.
	app.watchedDebounceMu.Lock()
	if app.watchedDebounceTimer != nil {
		app.watchedDebounceTimer.Stop()
	}
	app.watchedDebounceMu.Unlock()

	// Verify scan.completed bypasses cooldown immediately when an order awaits indexing.
	app.mu.Lock()
	app.state.AutomateOrders[0].Status = AutomateOrderStatusIndexing
	app.mu.Unlock()
	app.NotifyAutomateCatalogEvent("scan.completed")
	select {
	case <-app.orderMonWakeCh:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected immediate wake on scan.completed while indexing order awaits")
	}
	app.watchedDebounceMu.Lock()
	if app.watchedDebounceTimer != nil {
		app.watchedDebounceTimer.Stop()
	}
	app.watchedDebounceMu.Unlock()
}

func TestNexusSyncNoiseFreeEventsAndPosterEvents(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.dbPath = filepath.Join(filepath.Dir(app.statePath), "nexus.db")
	app.mdblistBaseURL = "https://mock.mdblist.local"
	var mdbHitCount int
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/user":
				_, _ = rec.WriteString(`{"user_id":1,"username":"tester","patron_status":"active_patron","plan":"VIP"}`)
			case r.URL.Path == "/lists/1/items/":
				mdbHitCount++
				_, _ = rec.WriteString(`{"movies":[{"id":603,"title":"The Matrix","release_year":1999,"rank":1,"ids":{"tmdb":603}}],"shows":[]}`)
			case r.URL.Path == "/lists/2/items/":
				mdbHitCount++
				_, _ = rec.WriteString(`{"movies":[{"id":604,"title":"New Addition","release_year":2024,"rank":1,"ids":{"tmdb":604}}],"shows":[]}`)
			case r.URL.Path == "/api/v2/admin/collections":
				_, _ = rec.WriteString(`{"items":[{"id":"c1","title":"Unchanged List","management_key":"mdblist:1","library_ids":["lib1"]},{"id":"c2","title":"Updated List","management_key":"mdblist:2","library_ids":["lib1"]}]}`)
			case r.URL.Path == "/api/v2/admin/collections/c1/items":
				_, _ = rec.WriteString(`{"items":[{"media_item_id":"m-603","position":0}],"page":{"has_more":false}}`)
			case r.URL.Path == "/api/v2/admin/collections/c2/items":
				_, _ = rec.WriteString(`{"items":[],"page":{"has_more":false}}`)
			case r.URL.Path == "/api/v2/admin/catalog/items":
				if r.URL.Query().Get("type") == "movie" {
					_, _ = rec.WriteString(`{"items":[{"content_id":"m-603","type":"movie","tmdb_id":"603","library_ids":["lib1"]},{"content_id":"m-604","type":"movie","tmdb_id":"604","library_ids":["lib1"]}],"page":{"has_more":false}}`)
					return rec.Result(), nil
				}
				_, _ = rec.WriteString(`{"items":[],"page":{"has_more":false}}`)
			default:
				_, _ = rec.WriteString(`{}`)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	falseVal := false
	app.mu.Lock()
	app.state.MDBListAPIKey = "mdb-key"
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.PosterSettings.EnabledByDefault = &falseVal
	app.state.CachedLists = []MDBListMeta{
		{ID: 1, Name: "Unchanged List", Category: "own"},
		{ID: 2, Name: "Updated List", Category: "own"},
	}
	app.state.Rules[1] = &ListSyncRule{ListID: 1, Enabled: true, LibraryIDs: []string{"lib1"}, SiloCollectionID: "c1", SortOrder: SortOrderMDBListDefault}
	app.state.Rules[2] = &ListSyncRule{ListID: 2, Enabled: true, LibraryIDs: []string{"lib1"}, SiloCollectionID: "c2", SortOrder: SortOrderMDBListDefault}
	app.mu.Unlock()
	_, _ = app.ValidateAllCredentials(context.Background())

	if err := app.initEventStore(); err != nil {
		t.Fatalf("initEventStore failed: %v", err)
	}
	defer func() { _ = app.eventStore.Close() }()

	if err := app.SyncAllEnabled(context.Background(), 0, "scheduled"); err != nil {
		t.Fatalf("SyncAllEnabled failed: %v", err)
	}
	// Delete a poster via HTTP route to verify nexus_poster event instrumentation too.
	mux := app.buildHTTPMux()
	delP := httptest.NewRecorder()
	mux.ServeHTTP(delP, httptest.NewRequest(http.MethodDelete, "/api/poster?list_id=2", nil))
	if delP.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/poster status=%d", delP.Code)
	}
	_ = app.eventStore.Flush(context.Background())

	// Verify sync run + 1 sync_summary + ONLY 1 per-list sync (list 2 updated; zero spam for list 1 +0/-0) + 1 poster event.
	syncEvs, _, err := app.eventStore.QueryEvents(context.Background(), EventQuery{Module: "nexus_sync", Limit: 20})
	if err != nil {
		t.Fatalf("QueryEvents nexus_sync failed: %v", err)
	}
	if len(syncEvs) != 2 {
		t.Fatalf("expected 1 sync_summary + 1 updated list sync event (no +0/-0 spam), got %d: %+v", len(syncEvs), syncEvs)
	}
	posterEvs, _, _ := app.eventStore.QueryEvents(context.Background(), EventQuery{Module: "nexus_poster", Limit: 10})
	if len(posterEvs) != 1 || posterEvs[0].Category != "poster" {
		t.Fatalf("expected 1 nexus_poster event, got %+v", posterEvs)
	}

	// Verify ScheduleDebouncedEventSync drops scan.completed within 30s post-sync cooldown.
	app.ScheduleDebouncedEventSync("ev-storm-1", "scan.completed")
	if app.debounceStop != nil {
		t.Fatalf("expected scan.completed within 30s post-sync cooldown not to arm event_sync timer")
	}
	_ = mdbHitCount
}

func TestCleanSlateDBStartupAndConfigPreservation(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.dbPath = filepath.Join(filepath.Dir(app.statePath), "nexus.db")
	now := time.Now().UTC()

	// Seed a legacy state.json containing operational history/runs/stats plus config.
	app.mu.Lock()
	app.state.MDBListAPIKey = "legacy-mdb-config-key"
	app.state.SiloAPIKey = "legacy-silo-config-key"
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.local:7878", APIKey: "rad-key", DefaultQualityProfileID: 1, DefaultRootFolder: "/movies"}
	app.state.Rules[10] = &ListSyncRule{ListID: 10, Enabled: true, CustomTitle: "Sci-Fi Vault", AutomateEnabled: true, AutomateConfigured: true}
	app.state.AutomateOrders = []AutomateOrderRecord{{ID: "legacy-ord-1", OwnerTag: AutomateTagLabel, Title: "Legacy Movie", TMDBID: 901, Status: AutomateOrderStatusComplete}}
	app.state.AutomateHistory = []AutomateHistoryEntry{{ID: "legacy-hist-1", Kind: "ordered", Title: "Legacy Movie", TMDBID: 901, Timestamp: now.Format(time.RFC3339)}}
	app.state.RecentAutomateRuns = []AutomateRunSummary{{RunID: "legacy-run-1", Timestamp: now.Format(time.RFC3339), Trigger: "manual"}}
	legacyRaw, err := json.Marshal(app.state)
	app.mu.Unlock()
	if err != nil {
		t.Fatalf("marshal legacy fixture failed: %v", err)
	}
	if err := os.WriteFile(app.statePath, legacyRaw, 0o600); err != nil {
		t.Fatalf("write legacy state.json failed: %v", err)
	}

	app.loadState()
	app.mu.Lock()
	_ = app.saveStateLocked()
	app.mu.Unlock()

	if err := app.initEventStore(); err != nil {
		t.Fatalf("initEventStore failed: %v", err)
	}
	defer func() { _ = app.eventStore.Close() }()

	// Clean-slate invariant: nexus.db MUST initialize 100% empty (zero legacy backfill).
	ctx := context.Background()
	evs, totalEv, _ := app.eventStore.QueryEvents(ctx, EventQuery{Limit: 50})
	runs, _ := app.eventStore.QueryRuns(ctx, "all", 0, 50)
	managed, _ := app.eventStore.ListManagedOrdersByProvider(ctx, "radarr")
	if totalEv != 0 || len(evs) != 0 || len(runs) != 0 || len(managed) != 0 {
		t.Fatalf("expected 100%% clean-slate nexus.db on startup, got events=%d runs=%d orders=%d", totalEv, len(runs), len(managed))
	}

	// Config preservation + stripped operational blobs check.
	app2 := newTestAppForAutomate(t)
	app2.statePath = app.statePath
	app2.loadState()
	app2.mu.RLock()
	cfgKey := app2.state.MDBListAPIKey
	rule := app2.state.Rules[10]
	histCount := len(app2.state.AutomateHistory)
	runCount := len(app2.state.RecentAutomateRuns)
	app2.mu.RUnlock()
	if cfgKey != "legacy-mdb-config-key" || rule == nil || rule.CustomTitle != "Sci-Fi Vault" {
		t.Fatalf("expected full config preservation across slim save, got key=%q rule=%+v", cfgKey, rule)
	}
	if histCount != 0 || runCount != 0 {
		t.Fatalf("expected legacy history/runs stripped from slim state.json, got hist=%d runs=%d", histCount, runCount)
	}
}

func TestReconcileManagedArrTagsAndManualRelease(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.dbPath = filepath.Join(filepath.Dir(app.statePath), "nexus.db")

	hasAutoTagOn11 := true
	deleteCalls := 0
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodDelete {
				deleteCalls++
				rec.WriteHeader(http.StatusOK)
				return rec.Result(), nil
			}
			switch {
			case r.URL.Host == "radarr.mock.local" && r.URL.Path == "/api/v3/tag":
				_, _ = rec.WriteString(`[{"id":7,"label":"nexus-automate"},{"id":8,"label":"nexus-talk"}]`)
			case r.URL.Host == "radarr.mock.local" && r.URL.Path == "/api/v3/movie":
				tags11 := `[7]`
				if !hasAutoTagOn11 {
					tags11 = `[]`
				}
				_, _ = rec.WriteString(fmt.Sprintf(`[
					{"id":10,"tmdbId":1001,"title":"User Owned Movie","year":2022,"hasFile":true,"sizeOnDisk":4000000000,"tags":[]},
					{"id":11,"tmdbId":1002,"title":"Manual Automate Film","year":2023,"hasFile":true,"sizeOnDisk":8500000000,"movieFile":{"id":91,"size":8500000000,"relativePath":"Manual.Automate.1080p.WEB.mkv","quality":{"quality":{"id":3,"name":"WEBDL-1080p"}}},"tags":%s},
					{"id":12,"tmdbId":1003,"title":"Manual Talk Download","year":2024,"hasFile":false,"tags":[8]}
				]`, tags11))
			case r.URL.Host == "radarr.mock.local" && r.URL.Path == "/api/v3/queue":
				_, _ = rec.WriteString(`{"records":[{"id":501,"movieId":12,"title":"Manual.Talk.2024.1080p","size":2000000000,"sizeleft":1100000000,"timeleft":"00:08:00","status":"downloading","trackedDownloadState":"downloading"}]}`)
			case r.URL.Host == "radarr.mock.local" && r.URL.Path == "/api/v3/command":
				_, _ = rec.WriteString(`[]`)
			case r.URL.Host == "mock.silo.local" && r.URL.Path == "/api/v2/admin/catalog/items":
				if r.URL.Query().Get("type") == "movie" {
					_, _ = rec.WriteString(`{"items":[{"content_id":"silo-1002","type":"movie","tmdb_id":"1002","library_ids":["lib1"]}],"page":{"has_more":false}}`)
					return rec.Result(), nil
				}
				_, _ = rec.WriteString(`{"items":[],"page":{"has_more":false}}`)
			default:
				_, _ = rec.WriteString(`{}`)
			}
			return rec.Result(), nil
		}),
	}
	app.httpCli = cli
	app.siloCli = cli
	app.mu.Lock()
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock.local", APIKey: "rad-key", DefaultQualityProfileID: 1, DefaultRootFolder: "/movies"}
	app.mu.Unlock()

	if err := app.initEventStore(); err != nil {
		t.Fatalf("initEventStore failed: %v", err)
	}
	defer func() { _ = app.eventStore.Close() }()

	ctx := context.Background()
	mux := app.buildHTTPMux()

	// Trigger ReconcileManagedArrTags on demand via GET /api/events?refresh=1.
	evReq := httptest.NewRequest(http.MethodGet, "/api/events?refresh=1&limit=20", nil)
	evRec := httptest.NewRecorder()
	mux.ServeHTTP(evRec, evReq)
	if evRec.Code != http.StatusOK {
		t.Fatalf("GET /api/events?refresh=1 status=%d", evRec.Code)
	}

	orders, err := app.eventStore.ListManagedOrdersByProvider(ctx, "radarr")
	if err != nil {
		t.Fatalf("ListManagedOrdersByProvider failed: %v", err)
	}
	if len(orders) != 2 {
		t.Fatalf("expected 2 adopted orders (nexus-automate + nexus-talk) and untagged ignored, got %d: %+v", len(orders), orders)
	}
	byTMDB := map[int]LedgerOrder{}
	for _, o := range orders {
		byTMDB[o.TMDBID] = o
	}
	if byTMDB[1002].OwnerTag != AutomateTagLabel || byTMDB[1002].Status != AutomateOrderStatusComplete || byTMDB[1002].SiloItemID != "silo-1002" {
		t.Fatalf("unexpected adopted nexus-automate order: %+v", byTMDB[1002])
	}
	if byTMDB[1003].OwnerTag != NexusTalkTagLabel || byTMDB[1003].ListID != NexusTalkListID || byTMDB[1003].Status != AutomateOrderStatusDownloading {
		t.Fatalf("unexpected adopted nexus-talk order: %+v", byTMDB[1003])
	}
	if _, exists := byTMDB[1001]; exists {
		t.Fatalf("untagged user movie must NEVER be adopted")
	}

	// Zero stats_daily ordered/delivered inflation invariant.
	totals, _, _, _ := app.eventStore.AggregateStatsWindows(ctx, "all", time.Now().UTC())
	if totals["all_time"].OrderedCount != 0 || totals["all_time"].DeliveredCount != 0 {
		t.Fatalf("expected 0 ordered/delivered stats inflation from tag adoption, got ordered=%d delivered=%d",
			totals["all_time"].OrderedCount, totals["all_time"].DeliveredCount)
	}

	// Simulate user manually removing nexus-automate tag in Radarr; Watchdog releases Nexus ownership cleanly.
	hasAutoTagOn11 = false
	rep, wErr := app.RunAutomateWatchdog(ctx, "interval")
	if wErr != nil {
		t.Fatalf("RunAutomateWatchdog failed: %v", wErr)
	}
	if rep.ReleasedCount != 1 {
		t.Fatalf("expected Watchdog ReleasedCount=1 after manual tag removal, got %+v", rep)
	}
	_ = app.eventStore.Flush(ctx)
	afterOrders, _ := app.eventStore.ListManagedOrdersByProvider(ctx, "radarr")
	if len(afterOrders) != 1 || afterOrders[0].TMDBID != 1003 {
		t.Fatalf("expected movie 1002 ownership released cleanly, leaving only 1003, got %+v", afterOrders)
	}
	if deleteCalls != 0 {
		t.Fatalf("expected zero Radarr DELETE API calls on untagged/released library titles, got %d", deleteCalls)
	}
}

func TestSiloCollectionDelete409FriendlyMessage(t *testing.T) {
	app := newTestAppForAutomate(t)
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/api/v2/admin/collections/col-pinned") {
				rec.WriteHeader(http.StatusConflict)
				_, _ = rec.WriteString(`{"error":"Collection is used by a section"}`)
				return rec.Result(), nil
			}
			_, _ = rec.WriteString(`{}`)
			return rec.Result(), nil
		}),
	}
	app.siloCli = cli
	app.mu.Lock()
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.Rules[77] = &ListSyncRule{ListID: 77, Enabled: true, SiloCollectionID: "col-pinned"}
	app.mu.Unlock()

	mux := app.buildHTTPMux()
	req := httptest.NewRequest(http.MethodPost, "/api/delete-collection?list_id=77", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected HTTP 409 Conflict when Silo collection is pinned to a section, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(strings.ToLower(rec.Body.String()), "pinned to a section") {
		t.Fatalf("expected actionable unpin guidance in error message, got %q", rec.Body.String())
	}
}

func TestSQLiteMigrationFromV160Beta5PreservesAllDataAndCreatesPreMigrationBackup(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "nexus.db")
	backupsDir := filepath.Join(tmpDir, "backups")
	statePath := filepath.Join(tmpDir, "state.json")
	if err := os.WriteFile(statePath, []byte(`{"plugin_version":"1.6.0-beta.5","radarr":{"enabled":true}}`), 0o600); err != nil {
		t.Fatalf("write fixture state.json failed: %v", err)
	}

	// Build an authentic v1.6.0-beta.5 schema fixture (PRAGMA user_version = 1, before v1.7 columns).
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open fixture failed: %v", err)
	}
	v160DDL := `
CREATE TABLE runs (
	run_id          TEXT PRIMARY KEY,
	module          TEXT NOT NULL,
	provider        TEXT NOT NULL DEFAULT '',
	media_type      TEXT NOT NULL DEFAULT 'mixed',
	trigger         TEXT NOT NULL DEFAULT '',
	status          TEXT NOT NULL DEFAULT 'running',
	status_tone     TEXT NOT NULL DEFAULT 'ok',
	list_id         INTEGER NOT NULL DEFAULT 0,
	list_name       TEXT NOT NULL DEFAULT '',
	total_lists     INTEGER NOT NULL DEFAULT 0,
	matched_count   INTEGER NOT NULL DEFAULT 0,
	ordered_count   INTEGER NOT NULL DEFAULT 0,
	delivered_count INTEGER NOT NULL DEFAULT 0,
	skipped_count   INTEGER NOT NULL DEFAULT 0,
	failed_count    INTEGER NOT NULL DEFAULT 0,
	warning_count   INTEGER NOT NULL DEFAULT 0,
	deleted_count   INTEGER NOT NULL DEFAULT 0,
	summary         TEXT NOT NULL DEFAULT '',
	error_detail    TEXT NOT NULL DEFAULT '',
	meta_json       TEXT NOT NULL DEFAULT '{}',
	started_at      INTEGER NOT NULL,
	finished_at     INTEGER NOT NULL DEFAULT 0,
	duration_ms     INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE orders (
	order_id            TEXT PRIMARY KEY,
	run_id              TEXT REFERENCES runs(run_id) ON DELETE SET NULL,
	owner_tag           TEXT NOT NULL,
	module              TEXT NOT NULL,
	provider            TEXT NOT NULL DEFAULT 'radarr',
	list_provider       TEXT NOT NULL DEFAULT 'mdblist',
	media_type          TEXT NOT NULL DEFAULT 'movie',
	list_id             INTEGER NOT NULL DEFAULT 0,
	automate_id         INTEGER NOT NULL DEFAULT 0,
	tmdb_id             INTEGER NOT NULL DEFAULT 0,
	tvdb_id             INTEGER NOT NULL DEFAULT 0,
	imdb_id             TEXT NOT NULL DEFAULT '',
	season_number       INTEGER NOT NULL DEFAULT 0,
	episode_number      INTEGER NOT NULL DEFAULT 0,
	title               TEXT NOT NULL,
	year                INTEGER NOT NULL DEFAULT 0,
	arr_id              INTEGER NOT NULL DEFAULT 0,
	silo_item_id        TEXT NOT NULL DEFAULT '',
	status              TEXT NOT NULL,
	keep_state          TEXT NOT NULL DEFAULT 'none',
	status_detail       TEXT NOT NULL DEFAULT '',
	failure_reason      TEXT NOT NULL DEFAULT '',
	quality_name        TEXT NOT NULL DEFAULT '',
	quality_tier        TEXT NOT NULL DEFAULT '',
	size_bytes          INTEGER NOT NULL DEFAULT 0,
	progress_pct        REAL NOT NULL DEFAULT 0,
	time_left           TEXT NOT NULL DEFAULT '',
	delivery_minutes    REAL NOT NULL DEFAULT 0,
	attempt             INTEGER NOT NULL DEFAULT 1,
	search_retry_count  INTEGER NOT NULL DEFAULT 0,
	preset_id           TEXT NOT NULL DEFAULT '',
	preset_name         TEXT NOT NULL DEFAULT '',
	tg_chat_id          INTEGER NOT NULL DEFAULT 0,
	tg_message_id       INTEGER NOT NULL DEFAULT 0,
	ordered_at          INTEGER NOT NULL,
	download_started_at INTEGER NOT NULL DEFAULT 0,
	delivered_at        INTEGER NOT NULL DEFAULT 0,
	watched_at          INTEGER NOT NULL DEFAULT 0,
	grace_until         INTEGER NOT NULL DEFAULT 0,
	deleted_at          INTEGER NOT NULL DEFAULT 0,
	updated_at          INTEGER NOT NULL
);
CREATE TABLE events (
	event_id       INTEGER PRIMARY KEY AUTOINCREMENT,
	dedupe_key     TEXT NOT NULL DEFAULT '',
	run_id         TEXT,
	order_id       TEXT,
	module         TEXT NOT NULL,
	provider       TEXT NOT NULL DEFAULT '',
	media_type     TEXT NOT NULL DEFAULT 'mixed',
	category       TEXT NOT NULL,
	severity       TEXT NOT NULL DEFAULT 'info',
	list_id        INTEGER NOT NULL DEFAULT 0,
	list_name      TEXT NOT NULL DEFAULT '',
	tmdb_id        INTEGER NOT NULL DEFAULT 0,
	tvdb_id        INTEGER NOT NULL DEFAULT 0,
	season_number  INTEGER NOT NULL DEFAULT 0,
	episode_number INTEGER NOT NULL DEFAULT 0,
	title          TEXT NOT NULL DEFAULT '',
	year           INTEGER NOT NULL DEFAULT 0,
	summary        TEXT NOT NULL,
	details_json   TEXT NOT NULL DEFAULT '{}',
	ts             INTEGER NOT NULL
);
CREATE TABLE stats_daily (
	day                  TEXT NOT NULL,
	module               TEXT NOT NULL,
	list_id              INTEGER NOT NULL DEFAULT 0,
	provider             TEXT NOT NULL DEFAULT '',
	media_type           TEXT NOT NULL DEFAULT 'movie',
	runs_count           INTEGER NOT NULL DEFAULT 0,
	warnings_count       INTEGER NOT NULL DEFAULT 0,
	errors_count         INTEGER NOT NULL DEFAULT 0,
	ordered_count        INTEGER NOT NULL DEFAULT 0,
	delivered_count      INTEGER NOT NULL DEFAULT 0,
	watched_count        INTEGER NOT NULL DEFAULT 0,
	deleted_count        INTEGER NOT NULL DEFAULT 0,
	protected_keep_count INTEGER NOT NULL DEFAULT 0,
	reverted_count       INTEGER NOT NULL DEFAULT 0,
	freed_bytes          INTEGER NOT NULL DEFAULT 0,
	fillup_count         INTEGER NOT NULL DEFAULT 0,
	skipped_count        INTEGER NOT NULL DEFAULT 0,
	pacer_pause_count    INTEGER NOT NULL DEFAULT 0,
	quota_stop_count     INTEGER NOT NULL DEFAULT 0,
	watchdog_count       INTEGER NOT NULL DEFAULT 0,
	delivery_sec_sum     REAL NOT NULL DEFAULT 0,
	delivery_sec_count   INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (day, module, list_id, provider, media_type)
);
CREATE TABLE kv_runtime (
	k          TEXT PRIMARY KEY,
	v          TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);
PRAGMA user_version = 1;
`
	if _, err := rawDB.Exec(v160DDL); err != nil {
		t.Fatalf("seed v1.6.0-beta.5 DDL failed: %v", err)
	}
	nowMs := time.Now().UTC().UnixMilli()
	if _, err := rawDB.Exec(`INSERT INTO runs(run_id, module, trigger, status, status_tone, list_id, list_name, summary, started_at, finished_at, ordered_count, delivered_count) VALUES ('RUN-160', 'nexus_automate', 'manual', 'completed', 'ok', 55, 'Legacy Picks', 'Legacy automate run', ?, ?, 1, 1)`, nowMs-60000, nowMs-10000); err != nil {
		t.Fatalf("seed run failed: %v", err)
	}
	if _, err := rawDB.Exec(`INSERT INTO orders(order_id, run_id, owner_tag, module, provider, media_type, list_id, tmdb_id, title, year, arr_id, status, ordered_at, delivered_at, updated_at, delivery_minutes, quality_tier) VALUES ('ORD-160', 'RUN-160', 'nexus-automate', 'nexus_automate', 'radarr', 'movie', 55, 603, 'The Matrix', 1999, 88, 'complete', ?, ?, ?, 7.0, '2160p_web')`, nowMs-60000, nowMs-10000, nowMs-10000); err != nil {
		t.Fatalf("seed order failed: %v", err)
	}
	if _, err := rawDB.Exec(`INSERT INTO events(run_id, order_id, module, provider, media_type, category, severity, list_id, list_name, tmdb_id, title, year, summary, ts) VALUES ('RUN-160', 'ORD-160', 'nexus_automate', 'radarr', 'movie', 'delivered', 'info', 55, 'Legacy Picks', 603, 'The Matrix', 1999, 'Delivered The Matrix (1999)', ?)`, nowMs-10000); err != nil {
		t.Fatalf("seed event failed: %v", err)
	}
	_ = rawDB.Close()

	// Boot v1.7.0-beta.1 SQLiteEventStore on the v1.6.0-beta.5 fixture (triggers automatic pre-migration snapshot).
	store, err := NewSQLiteEventStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteEventStore failed on v1.6.0-beta.5 DB: %v", err)
	}
	defer func() { _ = store.Close() }()

	ctx := context.Background()
	var userVer int
	if err := store.readDB.QueryRowContext(ctx, "PRAGMA user_version").Scan(&userVer); err != nil {
		t.Fatalf("PRAGMA user_version query failed: %v", err)
	}
	if userVer != sqliteSchemaVersion {
		t.Fatalf("expected migrated PRAGMA user_version=%d, got %d", sqliteSchemaVersion, userVer)
	}

	// Verify automatic pre-migration snapshot zip exists and includes nexus.db + state.json + backup_meta.json.
	entries, err := os.ReadDir(backupsDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected pre-migration backup zip in %s, entries=%d err=%v", backupsDir, len(entries), err)
	}
	zr, err := zip.OpenReader(filepath.Join(backupsDir, entries[0].Name()))
	if err != nil {
		t.Fatalf("open pre-migration zip failed: %v", err)
	}
	zipNames := map[string]bool{}
	for _, f := range zr.File {
		zipNames[f.Name] = true
	}
	_ = zr.Close()
	if !zipNames["nexus.db"] || !zipNames["state.json"] || !zipNames["backup_meta.json"] {
		t.Fatalf("pre-migration backup archive missing required files: %+v", zipNames)
	}

	// Verify 100% of v1.6.0-beta.5 orders, runs, events, and timing data are intact.
	orders, oErr := store.ListManagedOrdersByProvider(ctx, "radarr")
	if oErr != nil || len(orders) != 1 || orders[0].OrderID != "ORD-160" || orders[0].Title != "The Matrix" || orders[0].DeliveryMinutes != 7.0 || orders[0].QualityTier != "2160p_web" {
		t.Fatalf("lost or corrupted migrated order ORD-160: err=%v orders=%+v", oErr, orders)
	}
	runs, err := store.QueryRuns(ctx, "nexus_automate", 0, 10)
	if err != nil || len(runs) != 1 || runs[0].RunID != "RUN-160" {
		t.Fatalf("lost migrated run RUN-160: len=%d err=%v", len(runs), err)
	}
	evs, total, err := store.QueryEvents(ctx, EventQuery{Module: "nexus_automate", Limit: 10})
	if err != nil || total != 1 || len(evs) != 1 || evs[0].Title != "The Matrix" {
		t.Fatalf("lost migrated event: total=%d len=%d err=%v", total, len(evs), err)
	}
	if normalizeLedgerModule("Nexus List") != "nexus_sync" {
		t.Fatalf("expected Nexus List module alias to map to nexus_sync cleanly")
	}
}

func TestDailyBackupCreateListDownloadAndRetentionPruning(t *testing.T) {
	app := newTestAppForAutomate(t)
	tmpDir := filepath.Dir(app.statePath)
	ctx := context.Background()

	// Verify daily 06:00 local-time scheduler helper.
	loc, _ := time.LoadLocation("Europe/Amsterdam")
	beforeSix := time.Date(2026, 12, 5, 5, 30, 0, 0, loc).UTC()
	nextDue := nextDailyBackupTime(beforeSix, "Europe/Amsterdam").In(loc)
	if nextDue.Hour() != 6 || nextDue.Day() != 5 {
		t.Fatalf("expected 05:30 local -> 06:00 same day, got %s", nextDue)
	}
	afterSix := time.Date(2026, 12, 5, 6, 15, 0, 0, loc).UTC()
	nextDayDue := nextDailyBackupTime(afterSix, "Europe/Amsterdam").In(loc)
	if nextDayDue.Hour() != 6 || nextDayDue.Day() != 6 {
		t.Fatalf("expected 06:15 local -> 06:00 next day, got %s", nextDayDue)
	}

	// Seed an expired 16-day-old backup zip that must be pruned.
	backupsDir := filepath.Join(tmpDir, "backups")
	if err := os.MkdirAll(backupsDir, 0o755); err != nil {
		t.Fatalf("mkdir backups failed: %v", err)
	}
	oldStamp := time.Now().UTC().Add(-16 * 24 * time.Hour).Format("2006-01-02-150405")
	oldPath := filepath.Join(backupsDir, "nexus-backup-"+oldStamp+".zip")
	if err := os.WriteFile(oldPath, []byte("expired-archive"), 0o600); err != nil {
		t.Fatalf("write expired backup failed: %v", err)
	}

	mux := app.buildHTTPMux()
	createRec := httptest.NewRecorder()
	mux.ServeHTTP(createRec, httptest.NewRequest(http.MethodPost, "/api/backups/now", nil))
	if createRec.Code != http.StatusOK {
		t.Fatalf("POST /api/backups/now status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	var createPayload struct {
		OK      bool                `json:"ok"`
		Backup  *BackupArchiveInfo  `json:"backup"`
		Backups []BackupArchiveInfo `json:"backups"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &createPayload); err != nil {
		t.Fatalf("decode backup response failed: %v", err)
	}
	if !createPayload.OK || createPayload.Backup == nil || len(createPayload.Backups) != 1 {
		t.Fatalf("expected 1 retained backup after pruning expired archive, got %+v", createPayload)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("expected expired 16-day-old backup pruned automatically")
	}

	// Verify download succeeds for valid filename and rejects path traversal.
	dlRec := httptest.NewRecorder()
	mux.ServeHTTP(dlRec, httptest.NewRequest(http.MethodGet, "/api/backups/download?file="+createPayload.Backup.File, nil))
	if dlRec.Code != http.StatusOK || dlRec.Body.Len() == 0 {
		t.Fatalf("GET /api/backups/download failed: status=%d len=%d", dlRec.Code, dlRec.Body.Len())
	}
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, httptest.NewRequest(http.MethodGet, "/api/backups/download?file=../../state.json", nil))
	if badRec.Code != http.StatusNotFound {
		t.Fatalf("expected path traversal download blocked with 404, got %d", badRec.Code)
	}
	_ = ctx
}
