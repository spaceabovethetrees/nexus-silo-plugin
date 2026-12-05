package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

const (
	sqliteSchemaVersion       = 3
	eventBatchFlushInterval   = 350 * time.Millisecond
	eventBatchMaxOps          = 64
	eventBatchChannelCap      = 2048
	eventRetentionDays        = 90
	walPassiveCheckpointBatch = 500
)

// LedgerRun models a single execution record stored in nexus.db `runs`.
type LedgerRun struct {
	RunID          string
	Module         string // 'nexus_sync'|'nexus_automate'|'nexus_talk'|'nexus_poster'|'system'
	Provider       string
	MediaType      string
	Trigger        string
	Status         string // 'running'|'success'|'warnings'|'failed'|'quiet_deferred'|'skipped'|'interrupted'
	StatusTone     string // 'ok'|'warn'|'err'|'active'
	ListID         int
	ListName       string
	TotalLists     int
	MatchedCount   int
	OrderedCount   int
	DeliveredCount int
	SkippedCount   int
	FailedCount    int
	WarningCount   int
	DeletedCount   int
	Summary        string
	ErrorDetail    string
	MetaJSON       string
	StartedAt      int64 // Unix ms UTC
	FinishedAt     int64 // Unix ms UTC
	DurationMs     int64
}

// LedgerOrder models a unified Nexus-managed order stored in nexus.db `orders`.
// Only titles ordered via Nexus Automate ('nexus-automate') or Nexus Talk ('nexus-talk') reside here.
type LedgerOrder struct {
	OrderID           string
	RunID             string
	OwnerTag          string // 'nexus-automate' | 'nexus-talk'
	Module            string // 'nexus_automate' | 'nexus_talk'
	Provider          string // 'radarr' | 'sonarr'
	ListProvider      string // 'mdblist' | 'telegram' | 'trakt'
	MediaType         string // 'movie' | 'series'
	ListID            int
	AutomateID        int
	TMDBID            int
	TVDBID            int
	IMDBID            string
	SeasonNumber      int
	EpisodeNumber     int
	Title             string
	Year              int
	ArrID             int
	SiloItemID        string
	Status            string
	KeepState         string // 'none'|'keep'|'watched'|'pending_delete'|'deleted'
	StatusDetail      string
	FailureReason     string
	QualityName       string
	QualityTier       string
	SizeBytes         int64
	ProgressPct       float64
	TimeLeft          string
	DeliveryMinutes   float64
	Attempt                 int
	SearchRetryCount        int
	BlocklistRetryCount     int
	DownloadID              string
	DownloadClient          string
	SABnzbdStatus           string
	SABnzbdPriority         string
	SABnzbdStage            string
	StallTimerPaused        bool
	PausedByFailSafe        bool
	DownloadStartedNotified bool
	ETASent                 bool
	PresetID                string
	PresetName        string
	TGChatID          int64
	TGMessageID       int64
	OrderedAt         int64
	DownloadStartedAt int64
	DeliveredAt       int64
	WatchedAt         int64
	GraceUntil        int64
	DeletedAt         int64
	UpdatedAt         int64
}

// LedgerStatsDelta represents additive counters folded atomically into `stats_daily`
// inside the same batch transaction when an event is inserted.
type LedgerStatsDelta struct {
	RunsCount          int
	WarningsCount      int
	ErrorsCount        int
	OrderedCount       int
	DeliveredCount     int
	WatchedCount       int
	DeletedCount       int
	ProtectedKeepCount int
	RevertedCount      int
	FreedBytes         int64
	FillUpCount        int
	SkippedCount       int
	PacerPauseCount    int
	QuotaStopCount     int
	WatchdogCount      int
	DeliverySecSum     float64
	DeliverySecCount   int
}

func (d *LedgerStatsDelta) isZero() bool {
	return d == nil || (d.RunsCount == 0 &&
		d.WarningsCount == 0 &&
		d.ErrorsCount == 0 &&
		d.OrderedCount == 0 &&
		d.DeliveredCount == 0 &&
		d.WatchedCount == 0 &&
		d.DeletedCount == 0 &&
		d.ProtectedKeepCount == 0 &&
		d.RevertedCount == 0 &&
		d.FreedBytes == 0 &&
		d.FillUpCount == 0 &&
		d.SkippedCount == 0 &&
		d.PacerPauseCount == 0 &&
		d.QuotaStopCount == 0 &&
		d.WatchdogCount == 0 &&
		d.DeliverySecSum == 0 &&
		d.DeliverySecCount == 0)
}

// LedgerEvent models an append-only structured operational event stored in nexus.db `events`.
type LedgerEvent struct {
	EventID       int64
	DedupeKey     string
	RunID         string
	OrderID       string
	Module        string // 'nexus_sync'|'nexus_automate'|'nexus_talk'|'nexus_poster'|'system'
	Provider      string
	MediaType     string
	Category      string
	Severity      string // 'info'|'warn'|'error'
	ListID        int
	ListName      string
	TMDBID        int
	TVDBID        int
	SeasonNumber  int
	EpisodeNumber int
	Title         string
	Year          int
	Summary       string
	DetailsJSON   string
	TimestampMs   int64
	StatsDelta    *LedgerStatsDelta
}

// BootRecoveryReport describes actions performed by ReconcileAfterBoot.
type BootRecoveryReport struct {
	InterruptedRuns    int
	RecoveredOrders    int
	CorruptDBRecovered bool
	QuarantinedPath    string
}

// EventQuery specifies filter and pagination parameters for ReadDB event queries.
type EventQuery struct {
	Module     string
	Categories []string
	ListID     *int
	SinceMs    int64
	Search     string
	Limit      int
	Offset     int
}

// StatsRow represents aggregated counters from `stats_daily`.
type StatsRow struct {
	Module             string
	ListID             int
	Provider           string
	MediaType          string
	RunsCount          int64
	WarningsCount      int64
	ErrorsCount        int64
	OrderedCount       int64
	DeliveredCount     int64
	WatchedCount       int64
	DeletedCount       int64
	ProtectedKeepCount int64
	RevertedCount      int64
	FreedBytes         int64
	FillUpCount        int64
	SkippedCount       int64
	PacerPauseCount    int64
	QuotaStopCount     int64
	WatchdogCount      int64
	DeliverySecSum     float64
	DeliverySecCount   int64
}

// NexusTalkStatusSummary exposes Nexus Talk connectivity and SQLite order counters.
type NexusTalkStatusSummary struct {
	Connected         bool   `json:"connected"`
	BotUsername       string `json:"bot_username,omitempty"`
	TwoWayVerified    bool   `json:"two_way_verified"`
	ActiveOrders      int    `json:"active_orders"`
	LastDeliveryTitle string `json:"last_delivery_title,omitempty"`
	LastDeliveryAt    string `json:"last_delivery_at,omitempty"`
	TotalOrdered      int64  `json:"total_ordered"`
	TotalDelivered    int64  `json:"total_delivered"`
}

// StatsBreakdownRow aggregates stats_daily counters across all windows for one (module, list_id).
type StatsBreakdownRow struct {
	Module       string
	ListID       int
	Provider     string
	MediaType    string
	LastActiveMs int64
	Windows      map[string]StatsRow
}

// EventStore abstracts operational ledger persistence for nexus.db.
type EventStore interface {
	EnqueueRunStart(run LedgerRun)
	StartRunSync(ctx context.Context, run LedgerRun) error
	EnqueueRunFinish(run LedgerRun)
	FinishRunSync(ctx context.Context, run LedgerRun) error
	EnqueueOrderUpsert(ord LedgerOrder)
	UpsertOrderSync(ctx context.Context, ord LedgerOrder) error
	RecordEvent(ev LedgerEvent)
	RecordCriticalEventSync(ctx context.Context, ev LedgerEvent) error
	SetRuntimeKV(key, val string)
	SetRuntimeKVSync(ctx context.Context, key, val string) error
	GetRuntimeKV(ctx context.Context, key string) (string, bool, error)
	ListNonTerminalOrders(ctx context.Context) ([]LedgerOrder, error)
	ListManagedOrdersByProvider(ctx context.Context, provider string) ([]LedgerOrder, error)
	ListAutomateWatchedEligibleOrders(ctx context.Context) ([]LedgerOrder, error)
	ListActiveOrdersForState(ctx context.Context, limit int) ([]AutomateOrderRecord, error)
	CountActiveOrdersByOwner(ctx context.Context) (automateActive int, talkActive int, err error)
	SetOrderKeepState(ctx context.Context, tmdbID int, ownerTags []string, keepState string) (int64, error)
	ReleaseOrderOwnership(ctx context.Context, orderID string) error
	QueryEvents(ctx context.Context, q EventQuery) ([]LedgerEvent, int, error)
	QueryRuns(ctx context.Context, module string, sinceMs int64, limit int) ([]LedgerRun, error)
	AggregateStats(ctx context.Context, module string, sinceDayUTC string) (StatsRow, []StatsRow, error)
	AggregateStatsWindows(ctx context.Context, module string, now time.Time) (map[string]StatsRow, []StatsBreakdownRow, int64, error)
	AggregateQualityTiers(ctx context.Context) (map[string]*AutomateQualityTierTiming, float64, int, error)
	GetNexusTalkStatus(ctx context.Context, connected bool, botUsername string, twoWayVerified bool) (NexusTalkStatusSummary, error)
	ReconcileAfterBoot(ctx context.Context) (BootRecoveryReport, error)
	GetActiveOrderByMedia(ctx context.Context, mediaType string, tmdbID, tvdbID, seasonNum, episodeNum int) (*LedgerOrder, error)
	CountOrdersSince(ctx context.Context, sinceMs int64) (perList map[int]int, moviesTotal int, seriesTotal int, err error)
	AggregateListTiming(ctx context.Context) (map[int]AutomateListTimingRollup, error)
	VacuumInto(ctx context.Context, destPath string) error
	Flush(ctx context.Context) error
	PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error)
	RunCheckpointPassive(ctx context.Context) error
	Close() error
}

type ledgerOp struct {
	kind string // "run_start" | "run_finish" | "order_upsert" | "event" | "kv_set" | "flush" | "prune" | "checkpoint"
	run  LedgerRun
	ord  LedgerOrder
	ev   LedgerEvent
	kvK  string
	kvV  string
	kvTS int64
	cut  int64
	done chan error
	outN *int64
}

// SQLiteEventStore implements EventStore on top of pure-Go modernc.org/sqlite in WAL mode.
type SQLiteEventStore struct {
	dbPath           string
	writeDB          *sql.DB
	readDB           *sql.DB
	opCh             chan ledgerOp
	stopCh           chan struct{}
	maintStopCh      chan struct{}
	wg               sync.WaitGroup
	closeOnce        sync.Once
	closed           atomic.Bool
	corruptRecovered bool
	quarantinedPath  string
	batchesSinceCkpt atomic.Int64
}

func buildSQLiteDSN(dbPath string, readOnly bool) string {
	vals := url.Values{}
	vals.Add("_pragma", "busy_timeout(5000)")
	vals.Add("_pragma", "foreign_keys(1)")
	vals.Add("_pragma", "cache_size(-8000)")
	vals.Add("_pragma", "temp_store(MEMORY)")
	vals.Add("_pragma", "synchronous(NORMAL)")
	if !readOnly {
		vals.Add("_pragma", "journal_mode(WAL)")
	}
	return "file:" + filepath.ToSlash(dbPath) + "?" + vals.Encode()
}

func applySQLitePragmas(ctx context.Context, db *sql.DB, readOnly bool) error {
	pragmas := []string{
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA synchronous = NORMAL;",
		"PRAGMA cache_size = -8000;",
		"PRAGMA temp_store = MEMORY;",
		"PRAGMA foreign_keys = ON;",
	}
	if !readOnly {
		pragmas = append([]string{"PRAGMA journal_mode = WAL;"}, pragmas...)
	}
	for _, p := range pragmas {
		if _, err := db.ExecContext(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

func isSQLiteCorruptionError(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "database disk image is malformed") ||
		strings.Contains(low, "file is not a database") ||
		strings.Contains(low, "sqlite_corrupt") ||
		strings.Contains(low, "sqlite_notadb") ||
		strings.Contains(low, "malformed")
}

func runSQLiteQuickCheck(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "PRAGMA quick_check;")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var result string
		if scanErr := rows.Scan(&result); scanErr != nil {
			return scanErr
		}
		if !strings.EqualFold(strings.TrimSpace(result), "ok") {
			return fmt.Errorf("quick_check failed: %s", result)
		}
	}
	return rows.Err()
}

func quarantineCorruptDBFiles(dbPath string) string {
	stamp := time.Now().UTC().Format("20060102-150405")
	quarantineBase := fmt.Sprintf("%s.corrupt.%s", dbPath, stamp)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		src := dbPath + suffix
		if _, err := os.Stat(src); err == nil {
			_ = os.Rename(src, quarantineBase+suffix)
		}
	}
	return quarantineBase
}

const sqliteSchemaDDL = `
CREATE TABLE IF NOT EXISTS runs (
    run_id              TEXT PRIMARY KEY,
    module              TEXT NOT NULL CHECK (module IN ('nexus_sync','nexus_automate','nexus_talk','nexus_poster','system')),
    provider            TEXT NOT NULL DEFAULT '',
    media_type          TEXT NOT NULL DEFAULT 'mixed',
    trigger             TEXT NOT NULL DEFAULT '',
    status              TEXT NOT NULL DEFAULT 'running',
    status_tone         TEXT NOT NULL DEFAULT 'ok',
    list_id             INTEGER NOT NULL DEFAULT 0,
    list_name           TEXT NOT NULL DEFAULT '',
    total_lists         INTEGER NOT NULL DEFAULT 0,
    matched_count       INTEGER NOT NULL DEFAULT 0,
    ordered_count       INTEGER NOT NULL DEFAULT 0,
    delivered_count     INTEGER NOT NULL DEFAULT 0,
    skipped_count       INTEGER NOT NULL DEFAULT 0,
    failed_count        INTEGER NOT NULL DEFAULT 0,
    warning_count       INTEGER NOT NULL DEFAULT 0,
    deleted_count       INTEGER NOT NULL DEFAULT 0,
    summary             TEXT NOT NULL DEFAULT '',
    error_detail        TEXT NOT NULL DEFAULT '',
    meta_json           TEXT NOT NULL DEFAULT '{}',
    started_at          INTEGER NOT NULL,
    finished_at         INTEGER NOT NULL DEFAULT 0,
    duration_ms         INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_runs_module_started ON runs (module, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_runs_list_started   ON runs (list_id, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_runs_started        ON runs (started_at DESC);

CREATE TABLE IF NOT EXISTS orders (
    order_id            TEXT PRIMARY KEY,
    run_id              TEXT REFERENCES runs(run_id) ON DELETE SET NULL,
    owner_tag           TEXT NOT NULL CHECK (owner_tag IN ('nexus-automate','nexus-talk')),
    module              TEXT NOT NULL CHECK (module IN ('nexus_automate','nexus_talk')),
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
    keep_state          TEXT NOT NULL DEFAULT 'none' CHECK (keep_state IN ('none','keep','watched','pending_delete','deleted')),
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
    blocklist_retry_count INTEGER NOT NULL DEFAULT 0,
    download_id         TEXT NOT NULL DEFAULT '',
    download_client     TEXT NOT NULL DEFAULT '',
    sab_status          TEXT NOT NULL DEFAULT '',
    sab_priority        TEXT NOT NULL DEFAULT '',
    sab_stage           TEXT NOT NULL DEFAULT '',
    stall_timer_paused  INTEGER NOT NULL DEFAULT 0,
    paused_by_failsafe  INTEGER NOT NULL DEFAULT 0,
    download_started_notified INTEGER NOT NULL DEFAULT 0,
    eta_sent            INTEGER NOT NULL DEFAULT 0,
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
CREATE INDEX IF NOT EXISTS idx_orders_active         ON orders (status, updated_at DESC) WHERE status IN ('ordered','searching','downloading','importing','indexing','pending_delete');
CREATE INDEX IF NOT EXISTS idx_orders_owner_status   ON orders (owner_tag, status, keep_state);
CREATE INDEX IF NOT EXISTS idx_orders_tmdb           ON orders (tmdb_id, season_number, episode_number);
CREATE INDEX IF NOT EXISTS idx_orders_tvdb           ON orders (tvdb_id, season_number, episode_number) WHERE tvdb_id > 0;
CREATE INDEX IF NOT EXISTS idx_orders_arr            ON orders (provider, arr_id) WHERE arr_id > 0;
CREATE INDEX IF NOT EXISTS idx_orders_list_ordered   ON orders (list_id, ordered_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS uq_orders_active_media
    ON orders (media_type, tmdb_id, tvdb_id, season_number, episode_number)
    WHERE status IN ('ordered','searching','downloading','importing','indexing') AND (tmdb_id > 0 OR tvdb_id > 0);

CREATE TABLE IF NOT EXISTS events (
    event_id            INTEGER PRIMARY KEY AUTOINCREMENT,
    dedupe_key          TEXT NOT NULL DEFAULT '',
    run_id              TEXT REFERENCES runs(run_id) ON DELETE SET NULL,
    order_id            TEXT REFERENCES orders(order_id) ON DELETE SET NULL,
    module              TEXT NOT NULL CHECK (module IN ('nexus_sync','nexus_automate','nexus_talk','nexus_poster','system')),
    provider            TEXT NOT NULL DEFAULT '',
    media_type          TEXT NOT NULL DEFAULT 'mixed',
    category            TEXT NOT NULL,
    severity            TEXT NOT NULL DEFAULT 'info' CHECK (severity IN ('info','warn','error')),
    list_id             INTEGER NOT NULL DEFAULT 0,
    list_name           TEXT NOT NULL DEFAULT '',
    tmdb_id             INTEGER NOT NULL DEFAULT 0,
    tvdb_id             INTEGER NOT NULL DEFAULT 0,
    season_number       INTEGER NOT NULL DEFAULT 0,
    episode_number      INTEGER NOT NULL DEFAULT 0,
    title               TEXT NOT NULL DEFAULT '',
    year                INTEGER NOT NULL DEFAULT 0,
    summary             TEXT NOT NULL,
    details_json        TEXT NOT NULL DEFAULT '{}',
    ts                  INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_events_dedupe     ON events (dedupe_key) WHERE dedupe_key <> '';
CREATE INDEX IF NOT EXISTS idx_events_ts             ON events (ts DESC);
CREATE INDEX IF NOT EXISTS idx_events_module_ts      ON events (module, ts DESC);
CREATE INDEX IF NOT EXISTS idx_events_mod_cat_ts     ON events (module, category, ts DESC);
CREATE INDEX IF NOT EXISTS idx_events_list_ts        ON events (list_id, ts DESC);
CREATE INDEX IF NOT EXISTS idx_events_order          ON events (order_id) WHERE order_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_events_run            ON events (run_id) WHERE run_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS stats_daily (
    day                  TEXT NOT NULL,
    module               TEXT NOT NULL CHECK (module IN ('nexus_sync','nexus_automate','nexus_talk','nexus_poster','system')),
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
CREATE INDEX IF NOT EXISTS idx_stats_daily_mod_day  ON stats_daily (module, day DESC);
CREATE INDEX IF NOT EXISTS idx_stats_daily_list_day ON stats_daily (list_id, day DESC);

CREATE TABLE IF NOT EXISTS kv_runtime (
    k                   TEXT PRIMARY KEY,
    v                   TEXT NOT NULL,
    updated_at          INTEGER NOT NULL
);
`

func openAndVerifySQLitePools(dbPath string) (writeDB, readDB *sql.DB, recovered bool, qPath string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	tryOpen := func() (*sql.DB, *sql.DB, error) {
		wdb, err := sql.Open("sqlite", buildSQLiteDSN(dbPath, false))
		if err != nil {
			return nil, nil, err
		}
		wdb.SetMaxOpenConns(1)
		wdb.SetMaxIdleConns(1)
		wdb.SetConnMaxLifetime(0)

		if err := applySQLitePragmas(ctx, wdb, false); err != nil {
			_ = wdb.Close()
			return nil, nil, err
		}
		if err := runSQLiteQuickCheck(ctx, wdb); err != nil {
			_ = wdb.Close()
			return nil, nil, err
		}
		if err := migrateAndPrepareSQLiteSchema(ctx, dbPath, wdb); err != nil {
			_ = wdb.Close()
			return nil, nil, err
		}

		rdb, err := sql.Open("sqlite", buildSQLiteDSN(dbPath, true))
		if err != nil {
			_ = wdb.Close()
			return nil, nil, err
		}
		rdb.SetMaxOpenConns(4)
		rdb.SetMaxIdleConns(4)
		rdb.SetConnMaxLifetime(0)
		if err := applySQLitePragmas(ctx, rdb, true); err != nil {
			_ = rdb.Close()
			_ = wdb.Close()
			return nil, nil, err
		}
		return wdb, rdb, nil
	}

	wdb, rdb, openErr := tryOpen()
	if openErr != nil {
		// Any corruption/header/WAL failure triggers automatic quarantine + clean reinit so boot never fails.
		if isSQLiteCorruptionError(openErr) || strings.Contains(strings.ToLower(openErr.Error()), "quick_check") {
			qPath = quarantineCorruptDBFiles(dbPath)
			recovered = true
			wdb2, rdb2, retryErr := tryOpen()
			if retryErr != nil {
				return nil, nil, recovered, qPath, retryErr
			}
			return wdb2, rdb2, recovered, qPath, nil
		}
		return nil, nil, false, "", openErr
	}
	return wdb, rdb, false, "", nil
}

// NewSQLiteEventStore opens nexus.db, runs integrity verification & crash recovery quarantine if needed,
// and starts the async batch writer and hourly maintenance loops.
func NewSQLiteEventStore(dbPath string) (*SQLiteEventStore, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, fmt.Errorf("sqlite db path is required")
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("create sqlite directory: %w", err)
	}
	wdb, rdb, recovered, qPath, err := openAndVerifySQLitePools(dbPath)
	if err != nil {
		return nil, err
	}

	s := &SQLiteEventStore{
		dbPath:           dbPath,
		writeDB:          wdb,
		readDB:           rdb,
		opCh:             make(chan ledgerOp, eventBatchChannelCap),
		stopCh:           make(chan struct{}),
		maintStopCh:      make(chan struct{}),
		corruptRecovered: recovered,
		quarantinedPath:  qPath,
	}
	s.wg.Add(2)
	go s.runBatchWriter()
	go s.runMaintenanceLoop()
	return s, nil
}

func (s *SQLiteEventStore) enqueue(op ledgerOp) {
	if s == nil || s.closed.Load() {
		if op.done != nil {
			op.done <- fmt.Errorf("event store closed")
		}
		return
	}
	if op.done == nil {
		select {
		case s.opCh <- op:
		default:
			// Backpressure guard for best-effort async telemetry: never block callers if queue is saturated.
		}
		return
	}
	select {
	case s.opCh <- op:
	case <-s.stopCh:
		op.done <- fmt.Errorf("event store stopping")
	}
}

func (s *SQLiteEventStore) sendSync(ctx context.Context, op ledgerOp) error {
	if s == nil || s.closed.Load() {
		return fmt.Errorf("event store unavailable")
	}
	op.done = make(chan error, 1)
	select {
	case s.opCh <- op:
	case <-s.stopCh:
		return fmt.Errorf("event store shutting down")
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-op.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *SQLiteEventStore) runBatchWriter() {
	defer s.wg.Done()
	ticker := time.NewTicker(eventBatchFlushInterval)
	defer ticker.Stop()

	batch := make([]ledgerOp, 0, eventBatchMaxOps)
	flushBatch := func() {
		if len(batch) == 0 {
			return
		}
		s.commitBatch(batch)
		batch = batch[:0]
	}

	for {
		select {
		case op, ok := <-s.opCh:
			if !ok {
				flushBatch()
				return
			}
			batch = append(batch, op)
			if len(batch) >= eventBatchMaxOps || op.done != nil {
				flushBatch()
			}
		case <-ticker.C:
			flushBatch()
		case <-s.stopCh:
			for {
				select {
				case op, ok := <-s.opCh:
					if !ok {
						flushBatch()
						return
					}
					batch = append(batch, op)
					if len(batch) >= eventBatchMaxOps {
						flushBatch()
					}
				default:
					flushBatch()
					return
				}
			}
		}
	}
}

func (s *SQLiteEventStore) runMaintenanceLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()
	ckptTicker := time.NewTicker(15 * time.Minute)
	defer ckptTicker.Stop()

	for {
		select {
		case <-s.maintStopCh:
			return
		case <-ckptTicker.C:
			if s.batchesSinceCkpt.Load() >= walPassiveCheckpointBatch {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				_ = s.RunCheckpointPassive(ctx)
				cancel()
			}
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			_, _ = s.PruneOlderThan(ctx, time.Now().UTC().Add(-time.Duration(eventRetentionDays)*24*time.Hour))
			if s.batchesSinceCkpt.Load() > 0 {
				_ = s.RunCheckpointPassive(ctx)
			}
			cancel()
		}
	}
}

func (s *SQLiteEventStore) commitBatch(ops []ledgerOp) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Check if there are only flush/checkpoint/prune ops mixed or SQL writes.
	hasSQLWrite := false
	for _, op := range ops {
		if op.kind == "run_start" || op.kind == "run_finish" || op.kind == "order_upsert" || op.kind == "event" || op.kind == "kv_set" {
			hasSQLWrite = true
			break
		}
	}

	var txErr error
	if hasSQLWrite {
		tx, err := s.writeDB.BeginTx(ctx, nil)
		if err != nil {
			txErr = err
		} else {
			for i := range ops {
				op := &ops[i]
				switch op.kind {
				case "run_start":
					txErr = execUpsertRunStart(ctx, tx, normalizeLedgerRun(op.run))
				case "run_finish":
					txErr = execUpsertRunFinish(ctx, tx, normalizeLedgerRun(op.run))
				case "order_upsert":
					txErr = execUpsertOrder(ctx, tx, normalizeLedgerOrder(op.ord))
				case "event":
					txErr = execInsertEventAndStats(ctx, tx, normalizeLedgerEvent(op.ev))
				case "kv_set":
					ts := op.kvTS
					if ts <= 0 {
						ts = time.Now().UTC().UnixMilli()
					}
					_, txErr = tx.ExecContext(ctx,
						`INSERT INTO kv_runtime (k, v, updated_at) VALUES (?, ?, ?)
						 ON CONFLICT(k) DO UPDATE SET v = excluded.v, updated_at = excluded.updated_at`,
						op.kvK, op.kvV, ts,
					)
				}
				if txErr != nil {
					break
				}
			}
			if txErr != nil {
				_ = tx.Rollback()
			} else if err := tx.Commit(); err != nil {
				txErr = err
			} else {
				s.batchesSinceCkpt.Add(1)
			}
		}
	}

	// Handle non-transactional control ops (prune / checkpoint / flush notifications).
	for i := range ops {
		op := &ops[i]
		opErr := txErr
		switch op.kind {
		case "prune":
			if opErr == nil {
				var deleted int64
				deleted, opErr = execPruneOlderThan(ctx, s.writeDB, op.cut)
				if op.outN != nil {
					*op.outN = deleted
				}
			}
		case "checkpoint":
			if opErr == nil {
				_, opErr = s.writeDB.ExecContext(ctx, "PRAGMA wal_checkpoint(PASSIVE);")
				if opErr == nil {
					s.batchesSinceCkpt.Store(0)
				}
			}
		}
		if op.done != nil {
			op.done <- opErr
		}
	}
}

func normalizeLedgerModule(m string) string {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(m)), " ", "_")
	switch norm {
	case "sync", "nexus_sync", "list", "nexus_list":
		return "nexus_sync"
	case "automate", "nexus_automate":
		return "nexus_automate"
	case "nexus_talk", "telegram":
		return "nexus_talk"
	case "poster", "nexus_poster":
		return "nexus_poster"
	default:
		return "system"
	}
}

func normalizeLedgerMediaType(mt string) string {
	switch strings.ToLower(strings.TrimSpace(mt)) {
	case "movie", "movies":
		return "movie"
	case "series", "tv", "show", "shows":
		return "series"
	default:
		return "mixed"
	}
}

func normalizeLedgerOwnerTag(ownerTag, module string) string {
	switch strings.ToLower(strings.TrimSpace(ownerTag)) {
	case NexusTalkTagLabel:
		return NexusTalkTagLabel
	case AutomateTagLabel:
		return AutomateTagLabel
	default:
		if normalizeLedgerModule(module) == "nexus_talk" {
			return NexusTalkTagLabel
		}
		return AutomateTagLabel
	}
}

func normalizeKeepState(ks, status string, protectedKeep bool) string {
	if protectedKeep {
		return "keep"
	}
	switch strings.ToLower(strings.TrimSpace(ks)) {
	case "keep", "watched", "pending_delete", "deleted", "none":
		return strings.ToLower(strings.TrimSpace(ks))
	}
	if strings.EqualFold(strings.TrimSpace(status), AutomateOrderStatusPendingDelete) {
		return "pending_delete"
	}
	if strings.EqualFold(strings.TrimSpace(status), AutomateOrderStatusDeleted) {
		return "deleted"
	}
	return "none"
}

func normalizeLedgerRun(r LedgerRun) LedgerRun {
	r.Module = normalizeLedgerModule(r.Module)
	r.MediaType = normalizeLedgerMediaType(r.MediaType)
	if strings.TrimSpace(r.Status) == "" {
		r.Status = "running"
	}
	if strings.TrimSpace(r.StatusTone) == "" {
		r.StatusTone = "ok"
	}
	if strings.TrimSpace(r.MetaJSON) == "" {
		r.MetaJSON = "{}"
	}
	if r.StartedAt <= 0 {
		r.StartedAt = time.Now().UTC().UnixMilli()
	}
	return r
}

func normalizeLedgerOrder(o LedgerOrder) LedgerOrder {
	o.Module = normalizeLedgerModule(o.Module)
	if o.Module != "nexus_talk" {
		o.Module = "nexus_automate"
	}
	o.OwnerTag = normalizeLedgerOwnerTag(o.OwnerTag, o.Module)
	if o.OwnerTag == NexusTalkTagLabel {
		o.Module = "nexus_talk"
	} else {
		o.Module = "nexus_automate"
	}
	if strings.TrimSpace(o.Provider) == "" {
		if strings.EqualFold(o.MediaType, "series") || strings.EqualFold(o.MediaType, "tv") {
			o.Provider = "sonarr"
		} else {
			o.Provider = "radarr"
		}
	}
	if strings.TrimSpace(o.ListProvider) == "" {
		if o.OwnerTag == NexusTalkTagLabel {
			o.ListProvider = "telegram"
		} else {
			o.ListProvider = "mdblist"
		}
	}
	if strings.EqualFold(o.MediaType, "series") || strings.EqualFold(o.MediaType, "tv") {
		o.MediaType = "series"
	} else {
		o.MediaType = "movie"
	}
	o.KeepState = normalizeKeepState(o.KeepState, o.Status, false)
	nowMs := time.Now().UTC().UnixMilli()
	if o.OrderedAt <= 0 {
		o.OrderedAt = nowMs
	}
	if o.UpdatedAt <= 0 {
		o.UpdatedAt = nowMs
	}
	if o.Attempt <= 0 {
		o.Attempt = 1
	}
	if strings.TrimSpace(o.OrderID) == "" {
		o.OrderID = fmt.Sprintf("ord_%s_%d_%d", o.MediaType, o.TMDBID, o.OrderedAt)
	}
	return o
}

func normalizeLedgerEvent(ev LedgerEvent) LedgerEvent {
	ev.Module = normalizeLedgerModule(ev.Module)
	ev.MediaType = normalizeLedgerMediaType(ev.MediaType)
	switch strings.ToLower(strings.TrimSpace(ev.Severity)) {
	case "warn", "warning":
		ev.Severity = "warn"
	case "error", "err":
		ev.Severity = "error"
	default:
		ev.Severity = "info"
	}
	if strings.TrimSpace(ev.DetailsJSON) == "" {
		ev.DetailsJSON = "{}"
	}
	if ev.TimestampMs <= 0 {
		ev.TimestampMs = time.Now().UTC().UnixMilli()
	}
	if strings.TrimSpace(ev.Category) == "" {
		ev.Category = "system"
	}
	if strings.TrimSpace(ev.Summary) == "" {
		ev.Summary = ev.Category
	}
	return ev
}

func nullableForeignKey(v string) any {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return v
}

func execUpsertRunStart(ctx context.Context, tx *sql.Tx, r LedgerRun) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO runs (
			run_id, module, provider, media_type, trigger, status, status_tone,
			list_id, list_name, total_lists, matched_count, ordered_count, delivered_count,
			skipped_count, failed_count, warning_count, deleted_count,
			summary, error_detail, meta_json, started_at, finished_at, duration_ms
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(run_id) DO UPDATE SET
			status = excluded.status,
			status_tone = excluded.status_tone,
			summary = excluded.summary,
			meta_json = excluded.meta_json
	`, r.RunID, r.Module, r.Provider, r.MediaType, r.Trigger, r.Status, r.StatusTone,
		r.ListID, r.ListName, r.TotalLists, r.MatchedCount, r.OrderedCount, r.DeliveredCount,
		r.SkippedCount, r.FailedCount, r.WarningCount, r.DeletedCount,
		r.Summary, r.ErrorDetail, r.MetaJSON, r.StartedAt, r.FinishedAt, r.DurationMs)
	return err
}

func execUpsertRunFinish(ctx context.Context, tx *sql.Tx, r LedgerRun) error {
	if r.FinishedAt <= 0 {
		r.FinishedAt = time.Now().UTC().UnixMilli()
	}
	if r.DurationMs <= 0 && r.FinishedAt >= r.StartedAt {
		r.DurationMs = r.FinishedAt - r.StartedAt
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO runs (
			run_id, module, provider, media_type, trigger, status, status_tone,
			list_id, list_name, total_lists, matched_count, ordered_count, delivered_count,
			skipped_count, failed_count, warning_count, deleted_count,
			summary, error_detail, meta_json, started_at, finished_at, duration_ms
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(run_id) DO UPDATE SET
			status = excluded.status,
			status_tone = excluded.status_tone,
			total_lists = excluded.total_lists,
			matched_count = excluded.matched_count,
			ordered_count = excluded.ordered_count,
			delivered_count = excluded.delivered_count,
			skipped_count = excluded.skipped_count,
			failed_count = excluded.failed_count,
			warning_count = excluded.warning_count,
			deleted_count = excluded.deleted_count,
			summary = excluded.summary,
			error_detail = excluded.error_detail,
			meta_json = excluded.meta_json,
			finished_at = excluded.finished_at,
			duration_ms = excluded.duration_ms
	`, r.RunID, r.Module, r.Provider, r.MediaType, r.Trigger, r.Status, r.StatusTone,
		r.ListID, r.ListName, r.TotalLists, r.MatchedCount, r.OrderedCount, r.DeliveredCount,
		r.SkippedCount, r.FailedCount, r.WarningCount, r.DeletedCount,
		r.Summary, r.ErrorDetail, r.MetaJSON, r.StartedAt, r.FinishedAt, r.DurationMs)
	return err
}

func execUpsertOrder(ctx context.Context, tx *sql.Tx, o LedgerOrder) error {
	dlNotifInt := 0
	if o.DownloadStartedNotified {
		dlNotifInt = 1
	}
	etaSentInt := 0
	if o.ETASent {
		etaSentInt = 1
	}
	stallPausedInt := 0
	if o.StallTimerPaused {
		stallPausedInt = 1
	}
	pausedFSInt := 0
	if o.PausedByFailSafe {
		pausedFSInt = 1
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO orders (
			order_id, run_id, owner_tag, module, provider, list_provider, media_type,
			list_id, automate_id, tmdb_id, tvdb_id, imdb_id, season_number, episode_number,
			title, year, arr_id, silo_item_id, status, keep_state, status_detail, failure_reason,
			quality_name, quality_tier, size_bytes, progress_pct, time_left, delivery_minutes,
			attempt, search_retry_count, blocklist_retry_count, download_id, download_client, sab_status, sab_priority, sab_stage, stall_timer_paused, paused_by_failsafe, download_started_notified, eta_sent,
			preset_id, preset_name, tg_chat_id, tg_message_id,
			ordered_at, download_started_at, delivered_at, watched_at, grace_until, deleted_at, updated_at
		) VALUES (?, (SELECT run_id FROM runs WHERE run_id = ? LIMIT 1), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(order_id) DO UPDATE SET
			run_id = COALESCE(excluded.run_id, orders.run_id),
			owner_tag = excluded.owner_tag,
			module = excluded.module,
			arr_id = CASE WHEN excluded.arr_id > 0 THEN excluded.arr_id ELSE orders.arr_id END,
			silo_item_id = CASE WHEN excluded.silo_item_id <> '' THEN excluded.silo_item_id ELSE orders.silo_item_id END,
			status = excluded.status,
			keep_state = CASE WHEN orders.keep_state = 'keep' AND excluded.keep_state <> 'deleted' THEN 'keep' ELSE excluded.keep_state END,
			status_detail = excluded.status_detail,
			failure_reason = excluded.failure_reason,
			quality_name = CASE WHEN excluded.quality_name <> '' THEN excluded.quality_name ELSE orders.quality_name END,
			quality_tier = CASE WHEN excluded.quality_tier <> '' THEN excluded.quality_tier ELSE orders.quality_tier END,
			size_bytes = CASE WHEN excluded.size_bytes > 0 THEN excluded.size_bytes ELSE orders.size_bytes END,
			progress_pct = excluded.progress_pct,
			time_left = excluded.time_left,
			delivery_minutes = CASE WHEN excluded.delivery_minutes > 0 THEN excluded.delivery_minutes ELSE orders.delivery_minutes END,
			attempt = excluded.attempt,
			search_retry_count = excluded.search_retry_count,
			blocklist_retry_count = CASE WHEN excluded.blocklist_retry_count > orders.blocklist_retry_count THEN excluded.blocklist_retry_count ELSE orders.blocklist_retry_count END,
			download_id = CASE WHEN excluded.download_id <> '' THEN excluded.download_id ELSE orders.download_id END,
			download_client = CASE WHEN excluded.download_client <> '' THEN excluded.download_client ELSE orders.download_client END,
			sab_status = excluded.sab_status,
			sab_priority = CASE WHEN excluded.sab_priority <> '' THEN excluded.sab_priority ELSE orders.sab_priority END,
			sab_stage = excluded.sab_stage,
			stall_timer_paused = excluded.stall_timer_paused,
			paused_by_failsafe = excluded.paused_by_failsafe,
			download_started_notified = CASE WHEN excluded.download_started_notified > 0 OR orders.download_started_notified > 0 THEN 1 ELSE 0 END,
			eta_sent = CASE WHEN excluded.eta_sent > 0 OR orders.eta_sent > 0 THEN 1 ELSE 0 END,
			tg_message_id = CASE WHEN excluded.tg_message_id > 0 THEN excluded.tg_message_id ELSE orders.tg_message_id END,
			download_started_at = CASE WHEN excluded.download_started_at > 0 THEN excluded.download_started_at ELSE orders.download_started_at END,
			delivered_at = CASE WHEN excluded.delivered_at > 0 THEN excluded.delivered_at ELSE orders.delivered_at END,
			watched_at = CASE WHEN excluded.watched_at > 0 THEN excluded.watched_at ELSE orders.watched_at END,
			grace_until = excluded.grace_until,
			deleted_at = CASE WHEN excluded.deleted_at > 0 THEN excluded.deleted_at ELSE orders.deleted_at END,
			updated_at = excluded.updated_at
	`, o.OrderID, nullableForeignKey(o.RunID), o.OwnerTag, o.Module, o.Provider, o.ListProvider, o.MediaType,
		o.ListID, o.AutomateID, o.TMDBID, o.TVDBID, o.IMDBID, o.SeasonNumber, o.EpisodeNumber,
		o.Title, o.Year, o.ArrID, o.SiloItemID, o.Status, o.KeepState, o.StatusDetail, o.FailureReason,
		o.QualityName, o.QualityTier, o.SizeBytes, o.ProgressPct, o.TimeLeft, o.DeliveryMinutes,
		o.Attempt, o.SearchRetryCount, o.BlocklistRetryCount, o.DownloadID, o.DownloadClient, o.SABnzbdStatus, o.SABnzbdPriority, o.SABnzbdStage, stallPausedInt, pausedFSInt, dlNotifInt, etaSentInt,
		o.PresetID, o.PresetName, o.TGChatID, o.TGMessageID,
		o.OrderedAt, o.DownloadStartedAt, o.DeliveredAt, o.WatchedAt, o.GraceUntil, o.DeletedAt, o.UpdatedAt)
	return err
}

func execInsertEventAndStats(ctx context.Context, tx *sql.Tx, ev LedgerEvent) error {
	query := `
		INSERT INTO events (
			dedupe_key, run_id, order_id, module, provider, media_type, category, severity,
			list_id, list_name, tmdb_id, tvdb_id, season_number, episode_number,
			title, year, summary, details_json, ts
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`
	if ev.DedupeKey != "" {
		query = `
			INSERT OR IGNORE INTO events (
				dedupe_key, run_id, order_id, module, provider, media_type, category, severity,
				list_id, list_name, tmdb_id, tvdb_id, season_number, episode_number,
				title, year, summary, details_json, ts
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`
	}
	var runFK, ordFK any
	if rk := strings.TrimSpace(ev.RunID); rk != "" {
		var existingRun string
		if qErr := tx.QueryRowContext(ctx, `SELECT run_id FROM runs WHERE run_id = ? LIMIT 1`, rk).Scan(&existingRun); qErr == nil && existingRun != "" {
			runFK = existingRun
		}
	}
	if ok := strings.TrimSpace(ev.OrderID); ok != "" {
		var existingOrd string
		if qErr := tx.QueryRowContext(ctx, `SELECT order_id FROM orders WHERE order_id = ? LIMIT 1`, ok).Scan(&existingOrd); qErr == nil && existingOrd != "" {
			ordFK = existingOrd
		}
	}
	res, err := tx.ExecContext(ctx, query,
		ev.DedupeKey, runFK, ordFK,
		ev.Module, ev.Provider, ev.MediaType, ev.Category, ev.Severity,
		ev.ListID, ev.ListName, ev.TMDBID, ev.TVDBID, ev.SeasonNumber, ev.EpisodeNumber,
		ev.Title, ev.Year, ev.Summary, ev.DetailsJSON, ev.TimestampMs)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 || ev.StatsDelta == nil || ev.StatsDelta.isZero() {
		return nil
	}

	day := time.UnixMilli(ev.TimestampMs).UTC().Format("2006-01-02")
	mt := ev.MediaType
	if mt != "series" && mt != "mixed" {
		mt = "movie"
	}
	d := ev.StatsDelta
	_, err = tx.ExecContext(ctx, `
		INSERT INTO stats_daily (
			day, module, list_id, provider, media_type,
			runs_count, warnings_count, errors_count, ordered_count, delivered_count,
			watched_count, deleted_count, protected_keep_count, reverted_count, freed_bytes,
			fillup_count, skipped_count, pacer_pause_count, quota_stop_count, watchdog_count,
			delivery_sec_sum, delivery_sec_count
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(day, module, list_id, provider, media_type) DO UPDATE SET
			runs_count = stats_daily.runs_count + excluded.runs_count,
			warnings_count = stats_daily.warnings_count + excluded.warnings_count,
			errors_count = stats_daily.errors_count + excluded.errors_count,
			ordered_count = stats_daily.ordered_count + excluded.ordered_count,
			delivered_count = stats_daily.delivered_count + excluded.delivered_count,
			watched_count = stats_daily.watched_count + excluded.watched_count,
			deleted_count = stats_daily.deleted_count + excluded.deleted_count,
			protected_keep_count = stats_daily.protected_keep_count + excluded.protected_keep_count,
			reverted_count = stats_daily.reverted_count + excluded.reverted_count,
			freed_bytes = stats_daily.freed_bytes + excluded.freed_bytes,
			fillup_count = stats_daily.fillup_count + excluded.fillup_count,
			skipped_count = stats_daily.skipped_count + excluded.skipped_count,
			pacer_pause_count = stats_daily.pacer_pause_count + excluded.pacer_pause_count,
			quota_stop_count = stats_daily.quota_stop_count + excluded.quota_stop_count,
			watchdog_count = stats_daily.watchdog_count + excluded.watchdog_count,
			delivery_sec_sum = stats_daily.delivery_sec_sum + excluded.delivery_sec_sum,
			delivery_sec_count = stats_daily.delivery_sec_count + excluded.delivery_sec_count
	`, day, ev.Module, ev.ListID, ev.Provider, mt,
		d.RunsCount, d.WarningsCount, d.ErrorsCount, d.OrderedCount, d.DeliveredCount,
		d.WatchedCount, d.DeletedCount, d.ProtectedKeepCount, d.RevertedCount, d.FreedBytes,
		d.FillUpCount, d.SkippedCount, d.PacerPauseCount, d.QuotaStopCount, d.WatchdogCount,
		d.DeliverySecSum, d.DeliverySecCount)
	return err
}

func execPruneOlderThan(ctx context.Context, db *sql.DB, cutoffMs int64) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	var totalDeleted int64

	if res, err := tx.ExecContext(ctx, `DELETE FROM events WHERE ts < ?`, cutoffMs); err != nil {
		_ = tx.Rollback()
		return 0, err
	} else if n, _ := res.RowsAffected(); n > 0 {
		totalDeleted += n
	}

	if res, err := tx.ExecContext(ctx, `DELETE FROM runs WHERE started_at < ? AND status <> 'running'`, cutoffMs); err != nil {
		_ = tx.Rollback()
		return 0, err
	} else if n, _ := res.RowsAffected(); n > 0 {
		totalDeleted += n
	}

	if res, err := tx.ExecContext(ctx, `
		DELETE FROM orders
		WHERE status IN ('deleted','failed','unavailable','replaced')
		  AND keep_state NOT IN ('keep','watched')
		  AND updated_at < ?`, cutoffMs); err != nil {
		_ = tx.Rollback()
		return 0, err
	} else if n, _ := res.RowsAffected(); n > 0 {
		totalDeleted += n
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return totalDeleted, nil
}

func (s *SQLiteEventStore) EnqueueRunStart(run LedgerRun) {
	s.enqueue(ledgerOp{kind: "run_start", run: run})
}

func (s *SQLiteEventStore) StartRunSync(ctx context.Context, run LedgerRun) error {
	return s.sendSync(ctx, ledgerOp{kind: "run_start", run: run})
}

func (s *SQLiteEventStore) EnqueueRunFinish(run LedgerRun) {
	s.enqueue(ledgerOp{kind: "run_finish", run: run})
}

func (s *SQLiteEventStore) FinishRunSync(ctx context.Context, run LedgerRun) error {
	return s.sendSync(ctx, ledgerOp{kind: "run_finish", run: run})
}

func (s *SQLiteEventStore) EnqueueOrderUpsert(ord LedgerOrder) {
	s.enqueue(ledgerOp{kind: "order_upsert", ord: ord})
}

func (s *SQLiteEventStore) UpsertOrderSync(ctx context.Context, ord LedgerOrder) error {
	return s.sendSync(ctx, ledgerOp{kind: "order_upsert", ord: ord})
}

func (s *SQLiteEventStore) RecordEvent(ev LedgerEvent) {
	s.enqueue(ledgerOp{kind: "event", ev: ev})
}

func (s *SQLiteEventStore) RecordCriticalEventSync(ctx context.Context, ev LedgerEvent) error {
	return s.sendSync(ctx, ledgerOp{kind: "event", ev: ev})
}

func (s *SQLiteEventStore) SetRuntimeKV(key, val string) {
	s.enqueue(ledgerOp{kind: "kv_set", kvK: key, kvV: val, kvTS: time.Now().UTC().UnixMilli()})
}

func (s *SQLiteEventStore) SetRuntimeKVSync(ctx context.Context, key, val string) error {
	return s.sendSync(ctx, ledgerOp{kind: "kv_set", kvK: key, kvV: val, kvTS: time.Now().UTC().UnixMilli()})
}

func (s *SQLiteEventStore) GetRuntimeKV(ctx context.Context, key string) (string, bool, error) {
	if s == nil || s.readDB == nil {
		return "", false, nil
	}
	var val string
	err := s.readDB.QueryRowContext(ctx, `SELECT v FROM kv_runtime WHERE k = ?`, key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

func scanLedgerOrders(rows *sql.Rows) ([]LedgerOrder, error) {
	var out []LedgerOrder
	for rows.Next() {
		var o LedgerOrder
		var runID sql.NullString
		var dlNotifInt, etaSentInt, stallPausedInt, pausedFSInt int
		err := rows.Scan(
			&o.OrderID, &runID, &o.OwnerTag, &o.Module, &o.Provider, &o.ListProvider, &o.MediaType,
			&o.ListID, &o.AutomateID, &o.TMDBID, &o.TVDBID, &o.IMDBID, &o.SeasonNumber, &o.EpisodeNumber,
			&o.Title, &o.Year, &o.ArrID, &o.SiloItemID, &o.Status, &o.KeepState, &o.StatusDetail, &o.FailureReason,
			&o.QualityName, &o.QualityTier, &o.SizeBytes, &o.ProgressPct, &o.TimeLeft, &o.DeliveryMinutes,
			&o.Attempt, &o.SearchRetryCount, &o.BlocklistRetryCount, &o.DownloadID, &o.DownloadClient, &o.SABnzbdStatus, &o.SABnzbdPriority, &o.SABnzbdStage, &stallPausedInt, &pausedFSInt, &dlNotifInt, &etaSentInt,
			&o.PresetID, &o.PresetName, &o.TGChatID, &o.TGMessageID,
			&o.OrderedAt, &o.DownloadStartedAt, &o.DeliveredAt, &o.WatchedAt, &o.GraceUntil, &o.DeletedAt, &o.UpdatedAt,
		)
		if err != nil {
			return nil, err
		}
		o.RunID = runID.String
		o.StallTimerPaused = stallPausedInt > 0
		o.PausedByFailSafe = pausedFSInt > 0
		o.DownloadStartedNotified = dlNotifInt > 0
		o.ETASent = etaSentInt > 0
		out = append(out, o)
	}
	return out, rows.Err()
}

const selectOrdersColumns = `
	order_id, run_id, owner_tag, module, provider, list_provider, media_type,
	list_id, automate_id, tmdb_id, tvdb_id, imdb_id, season_number, episode_number,
	title, year, arr_id, silo_item_id, status, keep_state, status_detail, failure_reason,
	quality_name, quality_tier, size_bytes, progress_pct, time_left, delivery_minutes,
	attempt, search_retry_count, blocklist_retry_count, download_id, download_client, sab_status, sab_priority, sab_stage, stall_timer_paused, paused_by_failsafe, download_started_notified, eta_sent,
	preset_id, preset_name, tg_chat_id, tg_message_id,
	ordered_at, download_started_at, delivered_at, watched_at, grace_until, deleted_at, updated_at
`

func (s *SQLiteEventStore) ListNonTerminalOrders(ctx context.Context) ([]LedgerOrder, error) {
	if s == nil || s.readDB == nil {
		return nil, nil
	}
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT `+selectOrdersColumns+`
		FROM orders
		WHERE status IN ('ordered','searching','downloading','importing','indexing','pending_delete')
		ORDER BY ordered_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanLedgerOrders(rows)
}

func (s *SQLiteEventStore) ListManagedOrdersByProvider(ctx context.Context, provider string) ([]LedgerOrder, error) {
	if s == nil || s.readDB == nil {
		return nil, nil
	}
	if err := s.Flush(ctx); err != nil {
		return nil, err
	}
	prov := strings.ToLower(strings.TrimSpace(provider))
	if prov == "" {
		prov = "radarr"
	}
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT `+selectOrdersColumns+`
		FROM orders
		WHERE provider = ?
		  AND status NOT IN ('deleted','failed','unavailable','replaced')
		  AND keep_state <> 'deleted'
		ORDER BY ordered_at ASC
	`, prov)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanLedgerOrders(rows)
}

func (s *SQLiteEventStore) ReleaseOrderOwnership(ctx context.Context, orderID string) error {
	if s == nil || strings.TrimSpace(orderID) == "" {
		return nil
	}
	if err := s.Flush(ctx); err != nil {
		return err
	}
	_, err := s.writeDB.ExecContext(ctx, `DELETE FROM orders WHERE order_id = ?`, orderID)
	return err
}

func (s *SQLiteEventStore) ListAutomateWatchedEligibleOrders(ctx context.Context) ([]LedgerOrder, error) {
	if s == nil || s.readDB == nil {
		return nil, nil
	}
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT `+selectOrdersColumns+`
		FROM orders
		WHERE owner_tag = 'nexus-automate'
		  AND status IN ('complete','complete_unmatched','pending_delete')
		  AND keep_state IN ('none','watched','pending_delete')
		ORDER BY ordered_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanLedgerOrders(rows)
}

func (s *SQLiteEventStore) SetOrderKeepState(ctx context.Context, tmdbID int, ownerTags []string, keepState string) (int64, error) {
	if s == nil || tmdbID <= 0 {
		return 0, nil
	}
	if err := s.Flush(ctx); err != nil {
		return 0, err
	}
	normKeep := normalizeKeepState(keepState, "", keepState == "keep")
	if len(ownerTags) == 0 {
		ownerTags = []string{NexusTalkTagLabel}
	}
	placeholders := make([]string, len(ownerTags))
	args := make([]any, 0, len(ownerTags)+3)
	args = append(args, normKeep, time.Now().UTC().UnixMilli(), tmdbID)
	for i, tag := range ownerTags {
		placeholders[i] = "?"
		args = append(args, tag)
	}
	q := fmt.Sprintf(`
		UPDATE orders
		SET keep_state = ?, updated_at = ?
		WHERE tmdb_id = ? AND owner_tag IN (%s)
	`, strings.Join(placeholders, ","))
	// Serialize via writeDB through single-connection pool cleanly.
	res, err := s.writeDB.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *SQLiteEventStore) QueryEvents(ctx context.Context, q EventQuery) ([]LedgerEvent, int, error) {
	if s == nil || s.readDB == nil {
		return nil, 0, nil
	}
	limit := q.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}

	var conds []string
	var args []any
	if m := strings.TrimSpace(q.Module); m != "" && !strings.EqualFold(m, "all") {
		conds = append(conds, "module = ?")
		args = append(args, normalizeLedgerModule(m))
	}
	if len(q.Categories) > 0 {
		ph := make([]string, len(q.Categories))
		for i, c := range q.Categories {
			ph[i] = "?"
			args = append(args, strings.ToLower(strings.TrimSpace(c)))
		}
		conds = append(conds, "category IN ("+strings.Join(ph, ",")+")")
	}
	if q.ListID != nil {
		conds = append(conds, "list_id = ?")
		args = append(args, *q.ListID)
	}
	if q.SinceMs > 0 {
		conds = append(conds, "ts >= ?")
		args = append(args, q.SinceMs)
	}
	if search := strings.TrimSpace(q.Search); search != "" {
		like := "%" + strings.ToLower(search) + "%"
		conds = append(conds, "(LOWER(title) LIKE ? OR LOWER(list_name) LIKE ? OR LOWER(summary) LIKE ?)")
		args = append(args, like, like, like)
	}

	whereSQL := ""
	if len(conds) > 0 {
		whereSQL = " WHERE " + strings.Join(conds, " AND ")
	}

	var total int
	if err := s.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM events`+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	queryArgs := append(append([]any(nil), args...), limit, offset)
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT event_id, dedupe_key, run_id, order_id, module, provider, media_type, category, severity,
		       list_id, list_name, tmdb_id, tvdb_id, season_number, episode_number,
		       title, year, summary, details_json, ts
		FROM events`+whereSQL+` ORDER BY ts DESC, event_id DESC LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var items []LedgerEvent
	for rows.Next() {
		var ev LedgerEvent
		var runID, orderID sql.NullString
		if err := rows.Scan(
			&ev.EventID, &ev.DedupeKey, &runID, &orderID, &ev.Module, &ev.Provider, &ev.MediaType,
			&ev.Category, &ev.Severity, &ev.ListID, &ev.ListName, &ev.TMDBID, &ev.TVDBID,
			&ev.SeasonNumber, &ev.EpisodeNumber, &ev.Title, &ev.Year, &ev.Summary, &ev.DetailsJSON, &ev.TimestampMs,
		); err != nil {
			return nil, 0, err
		}
		ev.RunID = runID.String
		ev.OrderID = orderID.String
		items = append(items, ev)
	}
	return items, total, rows.Err()
}

func (s *SQLiteEventStore) AggregateStats(ctx context.Context, module string, sinceDayUTC string) (StatsRow, []StatsRow, error) {
	var total StatsRow
	if s == nil || s.readDB == nil {
		return total, nil, nil
	}
	var conds []string
	var args []any
	if m := strings.TrimSpace(module); m != "" && !strings.EqualFold(m, "all") {
		conds = append(conds, "module = ?")
		args = append(args, normalizeLedgerModule(m))
	}
	if strings.TrimSpace(sinceDayUTC) != "" {
		conds = append(conds, "day >= ?")
		args = append(args, sinceDayUTC)
	}
	whereSQL := ""
	if len(conds) > 0 {
		whereSQL = " WHERE " + strings.Join(conds, " AND ")
	}
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT module, list_id, provider, media_type,
		       SUM(runs_count), SUM(warnings_count), SUM(errors_count),
		       SUM(ordered_count), SUM(delivered_count), SUM(watched_count),
		       SUM(deleted_count), SUM(protected_keep_count), SUM(reverted_count),
		       SUM(freed_bytes), SUM(fillup_count), SUM(skipped_count),
		       SUM(pacer_pause_count), SUM(quota_stop_count), SUM(watchdog_count),
		       SUM(delivery_sec_sum), SUM(delivery_sec_count)
		FROM stats_daily`+whereSQL+`
		GROUP BY module, list_id, provider, media_type
		ORDER BY SUM(ordered_count) DESC, list_id ASC`, args...)
	if err != nil {
		return total, nil, err
	}
	defer rows.Close()

	var byGroup []StatsRow
	for rows.Next() {
		var r StatsRow
		if err := rows.Scan(
			&r.Module, &r.ListID, &r.Provider, &r.MediaType,
			&r.RunsCount, &r.WarningsCount, &r.ErrorsCount,
			&r.OrderedCount, &r.DeliveredCount, &r.WatchedCount,
			&r.DeletedCount, &r.ProtectedKeepCount, &r.RevertedCount,
			&r.FreedBytes, &r.FillUpCount, &r.SkippedCount,
			&r.PacerPauseCount, &r.QuotaStopCount, &r.WatchdogCount,
			&r.DeliverySecSum, &r.DeliverySecCount,
		); err != nil {
			return total, nil, err
		}
		byGroup = append(byGroup, r)
		addStatsRow(&total, r)
	}
	return total, byGroup, rows.Err()
}

func addStatsRow(dst *StatsRow, src StatsRow) {
	dst.RunsCount += src.RunsCount
	dst.WarningsCount += src.WarningsCount
	dst.ErrorsCount += src.ErrorsCount
	dst.OrderedCount += src.OrderedCount
	dst.DeliveredCount += src.DeliveredCount
	dst.WatchedCount += src.WatchedCount
	dst.DeletedCount += src.DeletedCount
	dst.ProtectedKeepCount += src.ProtectedKeepCount
	dst.RevertedCount += src.RevertedCount
	dst.FreedBytes += src.FreedBytes
	dst.FillUpCount += src.FillUpCount
	dst.SkippedCount += src.SkippedCount
	dst.PacerPauseCount += src.PacerPauseCount
	dst.QuotaStopCount += src.QuotaStopCount
	dst.WatchdogCount += src.WatchdogCount
	dst.DeliverySecSum += src.DeliverySecSum
	dst.DeliverySecCount += src.DeliverySecCount
}

func expandEventCategoryBuckets(raw string) []string {
	parts := strings.Split(strings.TrimSpace(raw), ",")
	var out []string
	seen := make(map[string]bool)
	add := func(vals ...string) {
		for _, v := range vals {
			c := strings.ToLower(strings.TrimSpace(v))
			if c != "" && !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
	}
	for _, p := range parts {
		tok := strings.ToLower(strings.TrimSpace(p))
		if tok == "" || tok == "all" {
			continue
		}
		switch tok {
		case "jobs":
			add("sync", "sync_summary", "run", "pacer", "quota", "quiet_hours", "watchdog", "boot_recovery")
		case "downloads":
			add("ordered", "downloading", "importing", "indexing", "delivered", "fallback_scan", "fillup", "failed", "unavailable", "replaced")
		case "cleanup":
			add("watched_marked", "watched_reverted", "deleted", "expired", "keep_protected", "keep")
		case "system":
			add("watchdog", "cooldown", "poster", "command", "rejected")
		case "orders":
			add("ordered", "downloading", "importing", "indexing", "fillup", "failed", "unavailable", "replaced")
		case "deliveries":
			add("delivered")
		case "keep_delete":
			add("keep", "keep_protected", "watched_marked", "watched_reverted", "deleted", "expired")
		case "commands":
			add("command", "rejected", "keep", "deleted")
		default:
			add(tok)
		}
	}
	return out
}

func (s *SQLiteEventStore) ListActiveOrdersForState(ctx context.Context, limit int) ([]AutomateOrderRecord, error) {
	if s == nil || s.readDB == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT `+selectOrdersColumns+`
		FROM orders
		WHERE status IN ('ordered','searching','downloading','importing','indexing','pending_delete')
		ORDER BY updated_at DESC, ordered_at DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ledgerOrders, err := scanLedgerOrders(rows)
	if err != nil {
		return nil, err
	}
	out := make([]AutomateOrderRecord, 0, len(ledgerOrders))
	for _, lo := range ledgerOrders {
		out = append(out, ledgerOrderToAutomateRecord(lo))
	}
	return out, nil
}

func (s *SQLiteEventStore) CountActiveOrdersByOwner(ctx context.Context) (automateActive int, talkActive int, err error) {
	if s == nil || s.readDB == nil {
		return 0, 0, nil
	}
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT owner_tag, COUNT(*)
		FROM orders
		WHERE status IN ('ordered','searching','downloading','importing','indexing','pending_delete')
		GROUP BY owner_tag`)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var tag string
		var cnt int
		if err := rows.Scan(&tag, &cnt); err != nil {
			return 0, 0, err
		}
		if tag == NexusTalkTagLabel {
			talkActive += cnt
		} else {
			automateActive += cnt
		}
	}
	return automateActive, talkActive, rows.Err()
}

func (s *SQLiteEventStore) QueryRuns(ctx context.Context, module string, sinceMs int64, limit int) ([]LedgerRun, error) {
	if s == nil || s.readDB == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var conds []string
	var args []any
	if m := strings.TrimSpace(module); m != "" && !strings.EqualFold(m, "all") {
		conds = append(conds, "module = ?")
		args = append(args, normalizeLedgerModule(m))
	}
	if sinceMs > 0 {
		conds = append(conds, "started_at >= ?")
		args = append(args, sinceMs)
	}
	whereSQL := ""
	if len(conds) > 0 {
		whereSQL = " WHERE " + strings.Join(conds, " AND ")
	}
	args = append(args, limit)
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT run_id, module, provider, media_type, "trigger", status, status_tone,
		       list_id, list_name, total_lists, matched_count, ordered_count, delivered_count,
		       skipped_count, failed_count, warning_count, deleted_count,
		       summary, error_detail, meta_json, started_at, finished_at, duration_ms
		FROM runs`+whereSQL+` ORDER BY started_at DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LedgerRun
	for rows.Next() {
		var r LedgerRun
		if err := rows.Scan(
			&r.RunID, &r.Module, &r.Provider, &r.MediaType, &r.Trigger, &r.Status, &r.StatusTone,
			&r.ListID, &r.ListName, &r.TotalLists, &r.MatchedCount, &r.OrderedCount, &r.DeliveredCount,
			&r.SkippedCount, &r.FailedCount, &r.WarningCount, &r.DeletedCount,
			&r.Summary, &r.ErrorDetail, &r.MetaJSON, &r.StartedAt, &r.FinishedAt, &r.DurationMs,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLiteEventStore) AggregateStatsWindows(ctx context.Context, module string, now time.Time) (map[string]StatsRow, []StatsBreakdownRow, int64, error) {
	windows := []string{"24h", "48h", "7d", "30d", "365d", "all_time"}
	totals := make(map[string]StatsRow, len(windows))
	if s == nil || s.readDB == nil {
		return totals, nil, 0, nil
	}
	var conds []string
	var args []any
	if m := strings.TrimSpace(module); m != "" && !strings.EqualFold(m, "all") {
		conds = append(conds, "module = ?")
		args = append(args, normalizeLedgerModule(m))
	}
	whereSQL := ""
	if len(conds) > 0 {
		whereSQL = " WHERE " + strings.Join(conds, " AND ")
	}
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT day, module, list_id, provider, media_type,
		       SUM(runs_count), SUM(warnings_count), SUM(errors_count),
		       SUM(ordered_count), SUM(delivered_count), SUM(watched_count),
		       SUM(deleted_count), SUM(protected_keep_count), SUM(reverted_count),
		       SUM(freed_bytes), SUM(fillup_count), SUM(skipped_count),
		       SUM(pacer_pause_count), SUM(quota_stop_count), SUM(watchdog_count),
		       SUM(delivery_sec_sum), SUM(delivery_sec_count)
		FROM stats_daily`+whereSQL+`
		GROUP BY day, module, list_id, provider, media_type`, args...)
	if err != nil {
		return totals, nil, 0, err
	}
	defer rows.Close()

	type listKey struct {
		module string
		listID int
	}
	byList := make(map[listKey]*StatsBreakdownRow)
	todayUTC := now.UTC().Truncate(24 * time.Hour)
	var latestDayMs int64

	for rows.Next() {
		var dayStr string
		var r StatsRow
		if err := rows.Scan(
			&dayStr, &r.Module, &r.ListID, &r.Provider, &r.MediaType,
			&r.RunsCount, &r.WarningsCount, &r.ErrorsCount,
			&r.OrderedCount, &r.DeliveredCount, &r.WatchedCount,
			&r.DeletedCount, &r.ProtectedKeepCount, &r.RevertedCount,
			&r.FreedBytes, &r.FillUpCount, &r.SkippedCount,
			&r.PacerPauseCount, &r.QuotaStopCount, &r.WatchdogCount,
			&r.DeliverySecSum, &r.DeliverySecCount,
		); err != nil {
			return totals, nil, 0, err
		}
		t, pErr := time.Parse("2006-01-02", dayStr)
		if pErr != nil {
			continue
		}
		daysDiff := int(todayUTC.Sub(t.UTC()).Hours() / 24)
		matched := []string{"all_time"}
		if daysDiff >= 0 && daysDiff < 365 {
			matched = append(matched, "365d")
		}
		if daysDiff >= 0 && daysDiff < 30 {
			matched = append(matched, "30d")
		}
		if daysDiff >= 0 && daysDiff < 7 {
			matched = append(matched, "7d")
		}
		if daysDiff >= 0 && daysDiff <= 1 {
			matched = append(matched, "48h")
		}
		if daysDiff == 0 {
			matched = append(matched, "24h")
		}
		for _, w := range matched {
			cur := totals[w]
			addStatsRow(&cur, r)
			totals[w] = cur
		}
		hasPos := r.OrderedCount > 0 || r.DeliveredCount > 0 || r.WatchedCount > 0 || r.DeletedCount > 0 || r.FillUpCount > 0 || r.RunsCount > 0
		dayMs := t.UTC().UnixMilli()
		if hasPos && dayMs > latestDayMs {
			latestDayMs = dayMs
		}
		if r.ListID != 0 {
			k := listKey{module: r.Module, listID: r.ListID}
			br := byList[k]
			if br == nil {
				br = &StatsBreakdownRow{
					Module:    r.Module,
					ListID:    r.ListID,
					Provider:  r.Provider,
					MediaType: r.MediaType,
					Windows:   make(map[string]StatsRow, len(windows)),
				}
				byList[k] = br
			}
			for _, w := range matched {
				lc := br.Windows[w]
				addStatsRow(&lc, r)
				br.Windows[w] = lc
			}
			if hasPos && dayMs > br.LastActiveMs {
				br.LastActiveMs = dayMs
			}
		}
	}
	if err := rows.Err(); err != nil {
		return totals, nil, 0, err
	}

	// Refine latest active timestamp from events table if present.
	var maxEvMs sql.NullInt64
	evWhere := "WHERE category IN ('ordered','delivered','watched_marked','deleted','expired','fillup','sync')"
	var evArgs []any
	if m := strings.TrimSpace(module); m != "" && !strings.EqualFold(m, "all") {
		evWhere += " AND module = ?"
		evArgs = append(evArgs, normalizeLedgerModule(m))
	}
	if err := s.readDB.QueryRowContext(ctx, `SELECT MAX(ts) FROM events `+evWhere, evArgs...).Scan(&maxEvMs); err == nil && maxEvMs.Valid && maxEvMs.Int64 > latestDayMs {
		latestDayMs = maxEvMs.Int64
	}

	breakdown := make([]StatsBreakdownRow, 0, len(byList))
	for _, br := range byList {
		breakdown = append(breakdown, *br)
	}
	return totals, breakdown, latestDayMs, nil
}

func (s *SQLiteEventStore) AggregateQualityTiers(ctx context.Context) (map[string]*AutomateQualityTierTiming, float64, int, error) {
	tiers := make(map[string]*AutomateQualityTierTiming)
	if s == nil || s.readDB == nil {
		return tiers, 0, 0, nil
	}
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT quality_tier, COUNT(*), AVG(delivery_minutes * 60.0), COALESCE(AVG(NULLIF(size_bytes, 0)), 0)
		FROM orders
		WHERE delivered_at > 0 AND delivery_minutes > 0 AND quality_tier != ''
		GROUP BY quality_tier`)
	if err != nil {
		return tiers, 0, 0, err
	}
	defer rows.Close()

	var totalSec float64
	var totalSamples int
	for rows.Next() {
		var tier string
		var cnt int
		var avgSec float64
		var avgSize float64
		if err := rows.Scan(&tier, &cnt, &avgSec, &avgSize); err != nil {
			return tiers, 0, 0, err
		}
		if cnt <= 0 || strings.TrimSpace(tier) == "" {
			continue
		}
		tiers[tier] = &AutomateQualityTierTiming{
			SampleCount:        cnt,
			EMASecondsPerTitle: avgSec,
			AvgSizeBytes:       int64(avgSize),
		}
		totalSec += avgSec * float64(cnt)
		totalSamples += cnt
	}
	var globalAvg float64
	if totalSamples > 0 {
		globalAvg = totalSec / float64(totalSamples)
	}
	return tiers, globalAvg, totalSamples, rows.Err()
}

func (s *SQLiteEventStore) GetNexusTalkStatus(ctx context.Context, connected bool, botUsername string, twoWayVerified bool) (NexusTalkStatusSummary, error) {
	st := NexusTalkStatusSummary{
		Connected:      connected,
		BotUsername:    strings.TrimSpace(botUsername),
		TwoWayVerified: twoWayVerified,
	}
	if s == nil || s.readDB == nil {
		return st, nil
	}
	_ = s.readDB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM orders
		WHERE owner_tag = 'nexus-talk' AND status IN ('ordered','searching','downloading','importing','indexing','pending_delete')`).Scan(&st.ActiveOrders)

	var lastTitle sql.NullString
	var lastDelMs sql.NullInt64
	if err := s.readDB.QueryRowContext(ctx, `
		SELECT title, delivered_at FROM orders
		WHERE owner_tag = 'nexus-talk' AND delivered_at > 0
		ORDER BY delivered_at DESC LIMIT 1`).Scan(&lastTitle, &lastDelMs); err == nil {
		st.LastDeliveryTitle = lastTitle.String
		if lastDelMs.Int64 > 0 {
			st.LastDeliveryAt = time.UnixMilli(lastDelMs.Int64).UTC().Format(time.RFC3339)
		}
	}
	_ = s.readDB.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(ordered_count), 0), COALESCE(SUM(delivered_count), 0)
		FROM stats_daily
		WHERE module = 'nexus_talk' OR list_id = ?`, NexusTalkListID).Scan(&st.TotalOrdered, &st.TotalDelivered)
	return st, nil
}

// ReconcileAfterBoot recovers stale 'running' runs left behind by crashes/Watchtower updates,
// counts active non-terminal orders for resumption, and writes a boot self-healing audit event.
func (s *SQLiteEventStore) ReconcileAfterBoot(ctx context.Context) (BootRecoveryReport, error) {
	rep := BootRecoveryReport{
		CorruptDBRecovered: s.corruptRecovered,
		QuarantinedPath:    s.quarantinedPath,
	}
	if s == nil {
		return rep, nil
	}
	if err := s.Flush(ctx); err != nil {
		return rep, err
	}

	nowMs := time.Now().UTC().UnixMilli()
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return rep, err
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE runs
		SET status = 'interrupted',
		    status_tone = 'warn',
		    finished_at = ?,
		    duration_ms = CASE WHEN ? >= started_at THEN ? - started_at ELSE 0 END,
		    summary = 'Interrupted by plugin restart / container update'
		WHERE status = 'running'`, nowMs, nowMs, nowMs)
	if err != nil {
		_ = tx.Rollback()
		return rep, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		rep.InterruptedRuns = int(n)
	}

	var activeOrders int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM orders
		WHERE status IN ('ordered','searching','downloading','importing','indexing','pending_delete')`).Scan(&activeOrders); err != nil {
		_ = tx.Rollback()
		return rep, err
	}
	rep.RecoveredOrders = activeOrders

	if rep.InterruptedRuns > 0 || rep.RecoveredOrders > 0 || rep.CorruptDBRecovered {
		detailsBytes, _ := json.Marshal(map[string]any{
			"interrupted_runs":     rep.InterruptedRuns,
			"recovered_orders":     rep.RecoveredOrders,
			"corrupt_db_recovered": rep.CorruptDBRecovered,
			"quarantined_path":     rep.QuarantinedPath,
		})
		sev := "info"
		var wdCount int
		if rep.InterruptedRuns > 0 || rep.CorruptDBRecovered {
			sev = "warn"
			wdCount = 1
		}
		summary := fmt.Sprintf("Boot recovery complete (interrupted_runs=%d, active_orders=%d, corrupt_recovered=%v)", rep.InterruptedRuns, rep.RecoveredOrders, rep.CorruptDBRecovered)
		ev := normalizeLedgerEvent(LedgerEvent{
			Module:      "system",
			Provider:    "sqlite",
			MediaType:   "mixed",
			Category:    "watchdog",
			Severity:    sev,
			Summary:     summary,
			DetailsJSON: string(detailsBytes),
			TimestampMs: nowMs,
			StatsDelta:  &LedgerStatsDelta{WatchdogCount: wdCount},
		})
		if err := execInsertEventAndStats(ctx, tx, ev); err != nil {
			_ = tx.Rollback()
			return rep, err
		}
	}

	if err := tx.Commit(); err != nil {
		return rep, err
	}
	return rep, nil
}

func migrateAndPrepareSQLiteSchema(ctx context.Context, dbPath string, wdb *sql.DB) error {
	if wdb == nil {
		return fmt.Errorf("sqlite write handle is nil")
	}
	var currentVer int
	_ = wdb.QueryRowContext(ctx, `PRAGMA user_version;`).Scan(&currentVer)

	var hasExistingOrders int
	_ = wdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='orders'`).Scan(&hasExistingOrders)
	if currentVer == 0 && hasExistingOrders > 0 {
		currentVer = 1
	}

	if currentVer > 0 && currentVer < sqliteSchemaVersion && strings.TrimSpace(dbPath) != "" {
		if _, stErr := os.Stat(dbPath); stErr == nil {
			if _, snapErr := createPreMigrationSnapshot(ctx, dbPath, wdb, currentVer, sqliteSchemaVersion); snapErr != nil {
				return snapErr
			}
		}
	}

	if _, err := wdb.ExecContext(ctx, sqliteSchemaDDL); err != nil {
		return err
	}

	if currentVer < sqliteSchemaVersion {
		colAdds := []struct {
			table string
			col   string
			def   string
		}{
			{"orders", "download_id", "TEXT NOT NULL DEFAULT ''"},
			{"orders", "download_client", "TEXT NOT NULL DEFAULT ''"},
			{"orders", "sab_status", "TEXT NOT NULL DEFAULT ''"},
			{"orders", "sab_priority", "TEXT NOT NULL DEFAULT ''"},
			{"orders", "sab_stage", "TEXT NOT NULL DEFAULT ''"},
			{"orders", "stall_timer_paused", "INTEGER NOT NULL DEFAULT 0"},
			{"orders", "paused_by_failsafe", "INTEGER NOT NULL DEFAULT 0"},
			{"orders", "blocklist_retry_count", "INTEGER NOT NULL DEFAULT 0"},
			{"orders", "download_started_notified", "INTEGER NOT NULL DEFAULT 0"},
			{"orders", "eta_sent", "INTEGER NOT NULL DEFAULT 0"},
		}
		for _, ca := range colAdds {
			if err := addSQLiteColumnIfMissing(ctx, wdb, ca.table, ca.col, ca.def); err != nil {
				return err
			}
		}
	}

	_, err := wdb.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d;", sqliteSchemaVersion))
	return err
}

func addSQLiteColumnIfMissing(ctx context.Context, db *sql.DB, table, col, colDef string) error {
	rows, err := db.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s);", table))
	if err != nil {
		return err
	}
	exists := false
	for rows.Next() {
		var cid, notNull, pk int
		var name, ctype string
		var dflt sql.NullString
		if scanErr := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); scanErr == nil {
			if strings.EqualFold(strings.TrimSpace(name), col) {
				exists = true
			}
		}
	}
	_ = rows.Close()
	if exists {
		return nil
	}
	_, err = db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s;", table, col, colDef))
	return err
}

func (s *SQLiteEventStore) VacuumInto(ctx context.Context, destPath string) error {
	if s == nil || s.writeDB == nil || s.closed.Load() {
		return fmt.Errorf("event store unavailable")
	}
	if err := s.Flush(ctx); err != nil {
		return err
	}
	return vacuumDBPoolInto(ctx, s.writeDB, destPath)
}

func (s *SQLiteEventStore) GetActiveOrderByMedia(ctx context.Context, mediaType string, tmdbID, tvdbID, seasonNum, episodeNum int) (*LedgerOrder, error) {
	if s == nil || s.readDB == nil {
		return nil, nil
	}
	if err := s.Flush(ctx); err != nil {
		return nil, err
	}
	mt := normalizeLedgerMediaType(mediaType)
	if mt != "series" {
		mt = "movie"
	}
	var cond string
	var args []any
	if tmdbID > 0 {
		cond = `media_type = ? AND tmdb_id = ? AND season_number = ? AND episode_number = ?`
		args = []any{mt, tmdbID, seasonNum, episodeNum}
	} else if tvdbID > 0 {
		cond = `media_type = ? AND tvdb_id = ? AND season_number = ? AND episode_number = ?`
		args = []any{mt, tvdbID, seasonNum, episodeNum}
	} else {
		return nil, nil
	}
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT `+selectOrdersColumns+`
		FROM orders
		WHERE status IN ('ordered','searching','downloading','importing','indexing')
		  AND `+cond+`
		ORDER BY ordered_at ASC LIMIT 1`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list, err := scanLedgerOrders(rows)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	cp := list[0]
	return &cp, nil
}

func (s *SQLiteEventStore) CountOrdersSince(ctx context.Context, sinceMs int64) (perList map[int]int, moviesTotal int, seriesTotal int, err error) {
	perList = make(map[int]int)
	if s == nil || s.readDB == nil {
		return perList, 0, 0, nil
	}
	rows, qErr := s.readDB.QueryContext(ctx, `
		SELECT list_id, owner_tag, media_type, COUNT(*)
		FROM orders
		WHERE ordered_at >= ?
		  AND status NOT IN ('replaced')
		GROUP BY list_id, owner_tag, media_type`, sinceMs)
	if qErr != nil {
		return perList, 0, 0, qErr
	}
	defer rows.Close()
	for rows.Next() {
		var listID int
		var ownerTag, mt string
		var cnt int
		if sErr := rows.Scan(&listID, &ownerTag, &mt, &cnt); sErr != nil {
			return perList, 0, 0, sErr
		}
		if listID != 0 {
			perList[listID] += cnt
		}
		if ownerTag == AutomateTagLabel {
			if strings.EqualFold(mt, "series") {
				seriesTotal += cnt
			} else {
				moviesTotal += cnt
			}
		}
	}
	return perList, moviesTotal, seriesTotal, rows.Err()
}

func (s *SQLiteEventStore) AggregateListTiming(ctx context.Context) (map[int]AutomateListTimingRollup, error) {
	out := make(map[int]AutomateListTimingRollup)
	if s == nil || s.readDB == nil {
		return out, nil
	}
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT list_id, COUNT(*), AVG(delivery_minutes * 60.0)
		FROM orders
		WHERE delivered_at > 0 AND delivery_minutes > 0 AND list_id != 0
		GROUP BY list_id`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var lid, cnt int
		var avgSec float64
		if sErr := rows.Scan(&lid, &cnt, &avgSec); sErr != nil {
			return out, sErr
		}
		if lid != 0 && avgSec > 0 {
			out[lid] = AutomateListTimingRollup{
				ListID:             lid,
				EMASecondsPerTitle: avgSec,
				SampleCount:        cnt,
			}
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}

	runRows, rErr := s.readDB.QueryContext(ctx, `
		SELECT list_id, duration_ms / 1000.0, ordered_count + delivered_count
		FROM runs
		WHERE module IN ('nexus_automate','nexus_talk')
		  AND finished_at > 0
		  AND list_id != 0
		  AND LOWER("trigger") NOT LIKE 'watched_sweep%'
		  AND LOWER("trigger") NOT LIKE 'watchdog%'
		ORDER BY finished_at DESC`)
	if rErr == nil {
		defer runRows.Close()
		seenLast := make(map[int]bool)
		for runRows.Next() {
			var lid, titles int
			var durSec float64
			if runRows.Scan(&lid, &durSec, &titles) == nil && lid != 0 && !seenLast[lid] {
				seenLast[lid] = true
				entry := out[lid]
				entry.ListID = lid
				if durSec > 0 {
					entry.LastJobDurationSeconds = durSec
				}
				if titles > 0 {
					entry.LastJobTitles = titles
				}
				out[lid] = entry
			}
		}
	}
	return out, nil
}

func (s *SQLiteEventStore) Flush(ctx context.Context) error {
	if s == nil || s.closed.Load() {
		return nil
	}
	return s.sendSync(ctx, ledgerOp{kind: "flush"})
}

func (s *SQLiteEventStore) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	if s == nil || s.closed.Load() {
		return 0, nil
	}
	var deleted int64
	err := s.sendSync(ctx, ledgerOp{kind: "prune", cut: cutoff.UTC().UnixMilli(), outN: &deleted})
	return deleted, err
}

func (s *SQLiteEventStore) RunCheckpointPassive(ctx context.Context) error {
	if s == nil || s.closed.Load() {
		return nil
	}
	return s.sendSync(ctx, ledgerOp{kind: "checkpoint"})
}

func (s *SQLiteEventStore) Close() error {
	if s == nil {
		return nil
	}
	var closeErr error
	s.closeOnce.Do(func() {
		flushCtx, flushCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.Flush(flushCtx)
		flushCancel()

		s.closed.Store(true)
		close(s.maintStopCh)
		close(s.stopCh)
		s.wg.Wait()

		ckptCtx, ckptCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = s.writeDB.ExecContext(ckptCtx, "PRAGMA wal_checkpoint(TRUNCATE);")
		ckptCancel()

		if s.readDB != nil {
			_ = s.readDB.Close()
		}
		if s.writeDB != nil {
			closeErr = s.writeDB.Close()
		}
	})
	return closeErr
}

// ownerTagForOrder maps an AutomateOrderRecord cleanly to 'nexus-automate' or 'nexus-talk'.
func ownerTagForOrder(ord AutomateOrderRecord) string {
	if strings.EqualFold(strings.TrimSpace(ord.OwnerTag), NexusTalkTagLabel) ||
		ord.NexusTalkRequest ||
		ord.ListID == NexusTalkListID {
		return NexusTalkTagLabel
	}
	return AutomateTagLabel
}

func orderToLedgerOrder(ord AutomateOrderRecord, runID string) LedgerOrder {
	ownerTag := ownerTagForOrder(ord)
	module := "nexus_automate"
	listProvider := "mdblist"
	if ownerTag == NexusTalkTagLabel {
		module = "nexus_talk"
		listProvider = "telegram"
	}
	provider := "radarr"
	arrID := ord.RadarrMovieID
	if strings.EqualFold(ord.MediaType, "series") || strings.EqualFold(ord.MediaType, "tv") {
		provider = "sonarr"
		if ord.SonarrSeriesID > 0 {
			arrID = ord.SonarrSeriesID
		}
	}
	orderedAtMs := time.Now().UTC().UnixMilli()
	if t, ok := parseFlexTime(ord.OrderedAt); ok {
		orderedAtMs = t.UTC().UnixMilli()
	}
	updatedAtMs := time.Now().UTC().UnixMilli()
	if t, ok := parseFlexTime(ord.UpdatedAt); ok {
		updatedAtMs = t.UTC().UnixMilli()
	}
	var dlStartMs, delivMs, watchMs, graceMs, delMs int64
	var deliveryMin float64
	if t, ok := parseFlexTime(ord.NexusTalkDownloadStartedAt); ok {
		dlStartMs = t.UTC().UnixMilli()
	}
	if t, ok := parseFlexTime(ord.DeliveredAt); ok {
		delivMs = t.UTC().UnixMilli()
		if ordAt, okOrd := parseFlexTime(ord.OrderedAt); okOrd && t.After(ordAt) {
			deliveryMin = t.UTC().Sub(ordAt.UTC()).Minutes()
		}
	}
	if t, ok := parseFlexTime(ord.WatchedSatisfiedAt); ok {
		watchMs = t.UTC().UnixMilli()
	}
	if t, ok := parseFlexTime(ord.DeleteEligibleAt); ok {
		graceMs = t.UTC().UnixMilli()
	}
	if strings.EqualFold(ord.Status, AutomateOrderStatusDeleted) {
		if t, ok := parseFlexTime(ord.CompletedAt); ok {
			delMs = t.UTC().UnixMilli()
		} else {
			delMs = updatedAtMs
		}
	}
	keepState := normalizeKeepState("", ord.Status, ord.ProtectedKeep)
	if watchMs > 0 && keepState == "none" {
		keepState = "watched"
	}
	return normalizeLedgerOrder(LedgerOrder{
		OrderID:           ord.ID,
		RunID:             runID,
		OwnerTag:          ownerTag,
		Module:            module,
		Provider:          provider,
		ListProvider:      listProvider,
		MediaType:         ord.MediaType,
		ListID:            ord.ListID,
		AutomateID:        ord.AutomateID,
		TMDBID:            ord.TMDBID,
		TVDBID:            ord.TVDBID,
		IMDBID:            ord.IMDBID,
		SeasonNumber:      ord.SeasonNumber,
		EpisodeNumber:     ord.EpisodeNumber,
		Title:             ord.Title,
		Year:              ord.Year,
		ArrID:             arrID,
		SiloItemID:        ord.SiloContentID,
		Status:            ord.Status,
		KeepState:         keepState,
		StatusDetail:      ord.StatusDetail,
		FailureReason:     ord.FailureReason,
		QualityName:       ord.QualityName,
		QualityTier:       ord.QualityTier,
		SizeBytes:         ord.SizeBytes,
		ProgressPct:       ord.ProgressPct,
		TimeLeft:          ord.TimeLeft,
		DeliveryMinutes:   deliveryMin,
		Attempt:                 ord.Attempt,
		SearchRetryCount:        ord.SearchRetryCount,
		BlocklistRetryCount:     ord.BlocklistRetryCount,
		DownloadID:              ord.DownloadID,
		DownloadClient:          ord.DownloadClient,
		SABnzbdStatus:           ord.SABnzbdStatus,
		SABnzbdPriority:         ord.SABnzbdPriority,
		SABnzbdStage:            ord.SABnzbdStage,
		StallTimerPaused:        ord.StallTimerPaused,
		PausedByFailSafe:        ord.PausedByFailSafe,
		DownloadStartedNotified: ord.NexusTalkDownloadNotified,
		ETASent:                 ord.NexusTalkETASent,
		PresetID:                ord.NexusTalkPresetID,
		PresetName:        ord.NexusTalkPresetName,
		TGChatID:          ord.NexusTalkChatID,
		TGMessageID:       ord.NexusTalkMessageID,
		OrderedAt:         orderedAtMs,
		DownloadStartedAt: dlStartMs,
		DeliveredAt:       delivMs,
		WatchedAt:         watchMs,
		GraceUntil:        graceMs,
		DeletedAt:         delMs,
		UpdatedAt:         updatedAtMs,
	})
}

func ledgerOrderToAutomateRecord(lo LedgerOrder) AutomateOrderRecord {
	isNT := lo.OwnerTag == NexusTalkTagLabel || lo.Module == "nexus_talk"
	rec := AutomateOrderRecord{
		ID:                  lo.OrderID,
		CycleID:             lo.RunID,
		ListID:              lo.ListID,
		AutomateID:          lo.AutomateID,
		OwnerTag:            lo.OwnerTag,
		MediaType:           lo.MediaType,
		Title:               lo.Title,
		Year:                lo.Year,
		TMDBID:              lo.TMDBID,
		TVDBID:              lo.TVDBID,
		IMDBID:              lo.IMDBID,
		SeasonNumber:        lo.SeasonNumber,
		EpisodeNumber:       lo.EpisodeNumber,
		SiloContentID:       lo.SiloItemID,
		Status:              lo.Status,
		StatusDetail:        lo.StatusDetail,
		FailureReason:       lo.FailureReason,
		ProgressPct:         lo.ProgressPct,
		TimeLeft:            lo.TimeLeft,
		SizeBytes:           lo.SizeBytes,
		Attempt:                   lo.Attempt,
		SearchRetryCount:          lo.SearchRetryCount,
		BlocklistRetryCount:       lo.BlocklistRetryCount,
		DownloadID:                lo.DownloadID,
		DownloadClient:            lo.DownloadClient,
		SABnzbdStatus:             lo.SABnzbdStatus,
		SABnzbdPriority:           lo.SABnzbdPriority,
		SABnzbdStage:              lo.SABnzbdStage,
		StallTimerPaused:          lo.StallTimerPaused,
		PausedByFailSafe:          lo.PausedByFailSafe,
		QualityName:               lo.QualityName,
		QualityTier:               lo.QualityTier,
		NexusTalkRequest:          isNT,
		NexusTalkChatID:           lo.TGChatID,
		NexusTalkPresetID:         lo.PresetID,
		NexusTalkPresetName:       lo.PresetName,
		NexusTalkDownloadNotified: lo.DownloadStartedNotified,
		NexusTalkETASent:          lo.ETASent,
		NexusTalkMessageID:        lo.TGMessageID,
		ProtectedKeep:       lo.KeepState == "keep",
		OrderedAt:           time.UnixMilli(lo.OrderedAt).UTC().Format(time.RFC3339),
		UpdatedAt:           time.UnixMilli(lo.UpdatedAt).UTC().Format(time.RFC3339),
	}
	if lo.Provider == "sonarr" {
		rec.SonarrSeriesID = lo.ArrID
	} else {
		rec.RadarrMovieID = lo.ArrID
	}
	if lo.DownloadStartedAt > 0 {
		rec.NexusTalkDownloadStartedAt = time.UnixMilli(lo.DownloadStartedAt).UTC().Format(time.RFC3339)
	}
	if lo.DeliveredAt > 0 {
		rec.DeliveredAt = time.UnixMilli(lo.DeliveredAt).UTC().Format(time.RFC3339)
	}
	if lo.WatchedAt > 0 {
		rec.WatchedSatisfiedAt = time.UnixMilli(lo.WatchedAt).UTC().Format(time.RFC3339)
	}
	if lo.GraceUntil > 0 {
		rec.DeleteEligibleAt = time.UnixMilli(lo.GraceUntil).UTC().Format(time.RFC3339)
	}
	if lo.DeletedAt > 0 {
		rec.CompletedAt = time.UnixMilli(lo.DeletedAt).UTC().Format(time.RFC3339)
	}
	return rec
}

// initEventStore initializes nexus.db alongside state.json and runs ReconcileAfterBoot.
func (a *App) initEventStore() error {
	if a.eventStore != nil {
		return nil
	}
	dbPath := strings.TrimSpace(a.dbPath)
	if dbPath == "" && strings.TrimSpace(a.statePath) != "" {
		dbPath = filepath.Join(filepath.Dir(a.statePath), "nexus.db")
		a.dbPath = dbPath
	}
	if dbPath == "" {
		return fmt.Errorf("cannot resolve nexus.db path")
	}
	store, err := NewSQLiteEventStore(dbPath)
	if err != nil {
		return err
	}
	a.eventStore = store

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rep, err := store.ReconcileAfterBoot(ctx)
	if err == nil {
		if rep.CorruptDBRecovered {
			a.writeLog("WARN", "SYSTEM", "Recovered corrupt nexus.db into quarantine and reinitialized cleanly", rep.QuarantinedPath)
		}
		if rep.InterruptedRuns > 0 || rep.RecoveredOrders > 0 {
			a.writeLog("INFO", "SYSTEM", fmt.Sprintf("Boot recovery reconciled %d interrupted run(s) and %d active order(s)", rep.InterruptedRuns, rep.RecoveredOrders), "")
		}
		a.rehydrateRuntimeKVFromLedger(ctx)
		a.rehydrateOrdersFromLedger(ctx)
	}
	return nil
}

func (a *App) setRuntimeKVAsync(key, val string) {
	if a.eventStore == nil || strings.TrimSpace(key) == "" {
		return
	}
	a.eventStore.SetRuntimeKV(key, val)
}

func (a *App) rehydrateRuntimeKVFromLedger(ctx context.Context) {
	if a.eventStore == nil {
		return
	}
	getStr := func(k string) string {
		v, ok, _ := a.eventStore.GetRuntimeKV(ctx, k)
		if !ok {
			return ""
		}
		return strings.TrimSpace(v)
	}
	nextSync := getStr("next_scheduled_sync_at")
	lastFull := getStr("last_full_sync_at")
	lastTrig := getStr("last_sync_trigger")
	lastRef := getStr("last_refresh_at")
	updIDStr := getStr("telegram_last_update_id")
	wdRaw := getStr("last_watchdog_report")
	prioRanksRaw := getStr("automate_job_priority_ranks")
	pausedNZOsRaw := getStr("sabnzbd_paused_nzos")

	a.mu.Lock()
	defer a.mu.Unlock()
	if nextSync != "" {
		a.state.NextScheduledSyncAt = nextSync
	}
	if lastFull != "" {
		a.state.LastFullSync = lastFull
	}
	if lastTrig != "" {
		a.state.LastSyncTrigger = lastTrig
	}
	if lastRef != "" {
		a.state.LastRefreshAt = lastRef
	}
	if updIDStr != "" {
		var parsedID int64
		if _, err := fmt.Sscanf(updIDStr, "%d", &parsedID); err == nil && parsedID > a.state.Telegram.LastUpdateID {
			a.state.Telegram.LastUpdateID = parsedID
		}
	}
	if wdRaw != "" {
		var rep WatchdogReport
		if err := json.Unmarshal([]byte(wdRaw), &rep); err == nil {
			a.state.LastWatchdogReport = &rep
		}
	}
	if prioRanksRaw != "" {
		var ranks map[int]int
		if err := json.Unmarshal([]byte(prioRanksRaw), &ranks); err == nil {
			for listID, rank := range ranks {
				if r := a.state.Rules[listID]; r != nil && r.AutomateUserPriorityRank == 0 {
					r.AutomateUserPriorityRank = rank
				}
			}
		}
	}
	if pausedNZOsRaw != "" && len(a.state.SABnzbdPausedNZOs) == 0 {
		var nzos []string
		if err := json.Unmarshal([]byte(pausedNZOsRaw), &nzos); err == nil && len(nzos) > 0 {
			a.state.SABnzbdPausedNZOs = nzos
		}
	}
}

func (a *App) rehydrateOrdersFromLedger(ctx context.Context) {
	if a.eventStore == nil {
		return
	}
	active, err := a.eventStore.ListNonTerminalOrders(ctx)
	if err != nil || len(active) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	existingIDs := make(map[string]bool, len(a.state.AutomateOrders))
	existingTMDB := make(map[int]bool, len(a.state.AutomateOrders))
	for _, ord := range a.state.AutomateOrders {
		if ord.ID != "" {
			existingIDs[ord.ID] = true
		}
		if ord.TMDBID > 0 && isAutomateOrderActiveStatus(ord.Status) {
			existingTMDB[ord.TMDBID] = true
		}
	}
	for _, lo := range active {
		if existingIDs[lo.OrderID] || (lo.TMDBID > 0 && existingTMDB[lo.TMDBID]) {
			continue
		}
		rec := ledgerOrderToAutomateRecord(lo)
		a.state.AutomateOrders = append(a.state.AutomateOrders, rec)
		existingIDs[lo.OrderID] = true
		if rec.TMDBID > 0 {
			existingTMDB[rec.TMDBID] = true
		}
	}
}
