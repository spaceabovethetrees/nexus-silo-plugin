package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-hclog"
)

func buildPooledHTTPClient(timeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
	}
}

// App coordinates plugin state, background jobs, event debouncing, and Silo/MDBList syncing.
type App struct {
	mu                    sync.RWMutex
	stateWriteMu          sync.Mutex
	dirtyMu               sync.Mutex
	stateDirty            bool
	rootMu                sync.Mutex
	rootCtx               context.Context
	rootCancel            context.CancelFunc
	bgWG                  sync.WaitGroup
	jobStopCh             chan struct{}
	configuredOnce        sync.Once
	configuredCh          chan struct{}
	startupProbeOnce      sync.Once
	dirtyFlushTimer       *time.Timer
	shutdownOnce          sync.Once
	logMu                 sync.Mutex
	logFileDay            string
	logFile               *os.File
	logFileBytes          int64
	eventMu               sync.Mutex
	jobMu                 sync.RWMutex
	syncRunMu             sync.Mutex
	automateRunMu         sync.Mutex
	backfillMu            sync.Mutex
	discoverMu            sync.RWMutex
	discoverPosterMu      sync.RWMutex
	artworkImgMu          sync.Mutex
	artworkImgCache       map[string][]byte
	artworkImgOrder       []string
	tmdbTextlessMu        sync.RWMutex
	tmdbTextlessCache     map[string]tmdbTextlessEntry
	tmdbTextlessOrder     []string
	tmdbGenreMu           sync.RWMutex
	tmdbGenreCache        map[string]tmdbGenreCacheEntry
	tmdbGenreLoaded       bool
	tmdbTitlePostersMu    sync.RWMutex
	tmdbTitlePostersCache map[string]tmdbTitlePostersEntry
	tmdbTitlePostersOrder []string
	tmdbTVAirMu           sync.RWMutex
	tmdbTVAirCache        map[int]tmdbTVAirEntry
	arrClientOnce         sync.Once
	arrStdCli             *http.Client
	arrInsecureCli        *http.Client
	siloMovieLookupMu     sync.Mutex
	siloMovieLookupCached *siloMovieCatalogLookup
	siloMovieLookupAt     time.Time
	cachedUIBaseOnce      sync.Once
	cachedUIBaseHTML      string
	cachedUIBaseErr       error
	startupPosterOnce     sync.Once
	statePath             string
	dbPath                string
	logPath               string
	logDir                string
	eventStore            EventStore
	logLoaded             bool
	lastPurgeDay          string
	logRing               []LogEntry
	mdblistBaseURL        string
	tmdbBaseURL           string
	tmdbImgBase           string
	state                 PluginState
	httpCli               *http.Client
	siloCli               *http.Client
	logger                hclog.Logger
	seenEvents            map[string]time.Time
	debounceStop          chan struct{}
	jobQueue              chan JobRequest
	jobStatus             JobStatus
	cachedHost            string
	cachedPublic          string
	cachedLang            string
	cachedLibs            []SiloLibrary
	metaSyncing           bool
	schedStartOnce        sync.Once
	schedWakeCh           chan struct{}
	schedStopCh           chan struct{}
	orderMonStartOnce     sync.Once
	orderMonWakeCh        chan struct{}
	orderMonStopCh        chan struct{}
	orderPollMu           sync.Mutex
	orderPollInterval     time.Duration
	pacerStartOnce         sync.Once
	pacerWakeCh            chan struct{}
	pacerStopCh            chan struct{}
	watchedDebounceMu     sync.Mutex
	watchedDebounceTimer  *time.Timer
	catalogEventMu        sync.Mutex
	catalogEventTimer     *time.Timer
	catalogEventLastWake  time.Time
	catalogEventPending   string
	lastSyncMu            sync.Mutex
	lastSyncCompletedAt   time.Time
	lastSyncTrigger       string
	serviceCooldownMu      sync.Mutex
	serviceCooldownUntil   map[string]time.Time
	serviceCooldownStrikes map[string]int
	listTMDBMu             sync.RWMutex
	listTMDBCache          map[int]map[int]bool
	pacerRunMu             sync.Mutex
	watchdogStartOnce     sync.Once
	watchdogWakeCh        chan struct{}
	watchdogStopCh        chan struct{}
	watchdogRunMu         sync.Mutex
	tagReconcileMu        sync.Mutex
	tagReconcileLastAt    time.Time
	watchedStartOnce      sync.Once
	watchedWakeCh         chan struct{}
	watchedStopCh         chan struct{}
	watchedRunMu          sync.Mutex
	fillUpMu              sync.Mutex
	siloProfilesMu        sync.RWMutex
	cachedSiloProfiles    []SiloProfileRef
	cachedSiloProfilesAt  time.Time
	siloScanWaitTimeout   time.Duration
	deleteCleanupWG       sync.WaitGroup
	arrProbeMu            sync.RWMutex
	arrProbeRunMu         sync.Mutex
	radarrProbe           *ArrServerProbeResult
	sonarrProbe           *ArrServerProbeResult
	sabnzbdProbe          *SABnzbdProbeResult
	radarrProbeAttempted  bool
	sonarrProbeAttempted  bool
	sabnzbdProbeAttempted bool
	failSafeMu            sync.Mutex
	pluginVersionOverride string
	posterBackfillRunning bool
	discoverIndex         *DiscoverIndex
	discoverPosterCache   map[int][]string
	discoverPosterOrder   []int
	discoverPosterEmptyAt map[int]time.Time
	heroBackdrops         []HeroBackdrop
	heroBackdropsAt       time.Time
	heroWarming           bool
	probedEmptyCount      map[string]int
	rateLimitedUntil      time.Time
	cacheEpoch            uint64
	credRunMu             sync.Mutex
	credFlightMu          sync.Mutex
	credInFlight          chan struct{}
	credStatuses          []CredentialStatus
	credCheckedAt         string
	telegramAPIBase       string
	telegramCliOnce       sync.Once
	telegramCli           *http.Client
	telegramPollMu        sync.Mutex
	telegramPollStop      chan struct{}
	telegramPollRunning   bool
	shareRegistryMu       sync.RWMutex
	shareRegistry         *ShareProviderRegistry
	backupMu              sync.Mutex
	backupStartOnce       sync.Once
	backupWakeCh          chan struct{}
	backupStopCh          chan struct{}
	nowFn                 func() time.Time
}

func (a *App) ensureLifecycleInit() {
	a.rootMu.Lock()
	if a.rootCtx == nil {
		a.rootCtx, a.rootCancel = context.WithCancel(context.Background())
	}
	if a.jobStopCh == nil {
		a.jobStopCh = make(chan struct{})
	}
	if a.configuredCh == nil {
		a.configuredCh = make(chan struct{})
	}
	if a.orderMonWakeCh == nil {
		a.orderMonWakeCh = make(chan struct{}, 1)
	}
	if a.watchedWakeCh == nil {
		a.watchedWakeCh = make(chan struct{}, 1)
	}
	if a.backupWakeCh == nil {
		a.backupWakeCh = make(chan struct{}, 1)
	}
	a.rootMu.Unlock()
}

func (a *App) rootContext() context.Context {
	a.rootMu.Lock()
	ctx := a.rootCtx
	a.rootMu.Unlock()
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

func (a *App) markHostConfigured() {
	a.ensureLifecycleInit()
	a.configuredOnce.Do(func() {
		close(a.configuredCh)
	})
}

func (a *App) runStartupProbesOnce() {
	a.startupProbeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(a.rootContext(), 6*time.Second)
		a.refreshHostCache()
		a.ValidateAllCredentials(ctx)
		a.autoProbeConfiguredArrServers(ctx)
		cancel()
		if a.rootContext().Err() != nil {
			return
		}
		if _, cd := a.serviceCooldownRemaining("radarr"); !cd {
			rCtx, rCancel := context.WithTimeout(a.rootContext(), 10*time.Second)
			_, _ = a.ReconcileManagedArrTags(rCtx, nil)
			rCancel()
		}
		if !a.areRequiredCredentialsValid() {
			a.writeLog("WARN", "CREDENTIALS", "Background sync paused until required MDBList and Silo credentials are valid", "")
			return
		}
		a.mu.RLock()
		shouldBackfill := a.state.MDBListAPIKey != "" && a.hasMissingPostersLocked()
		hasSilo := a.state.SiloAPIKey != ""
		a.mu.RUnlock()
		if shouldBackfill {
			a.StartBackgroundPosterBackfill()
		}
		if hasSilo {
			a.scheduleStartupPosterReconcile()
		}
	})
}

// NewApp initializes plugin state, background job worker, and startup log entry.
func NewApp(logger hclog.Logger) *App {
	dir := resolveStateDir()
	rootCtx, rootCancel := context.WithCancel(context.Background())
	app := &App{
		rootCtx:               rootCtx,
		rootCancel:            rootCancel,
		jobStopCh:             make(chan struct{}),
		configuredCh:          make(chan struct{}),
		statePath:             filepath.Join(dir, "state.json"),
		dbPath:                filepath.Join(dir, "nexus.db"),
		logPath:               filepath.Join(dir, "sync.log"),
		logDir:                filepath.Join(dir, "logs"),
		httpCli:               buildPooledHTTPClient(12 * time.Second),
		siloCli:               buildPooledHTTPClient(10 * time.Second),
		logger:                logger,
		seenEvents:            make(map[string]time.Time),
		jobQueue:              make(chan JobRequest, 32),
		schedWakeCh:           make(chan struct{}, 1),
		schedStopCh:           make(chan struct{}),
		orderMonWakeCh:        make(chan struct{}, 1),
		orderMonStopCh:        make(chan struct{}),
		orderPollInterval:     12 * time.Second,
		pacerWakeCh:           make(chan struct{}, 1),
		pacerStopCh:           make(chan struct{}),
		watchdogWakeCh:        make(chan struct{}, 1),
		watchdogStopCh:        make(chan struct{}),
		watchedWakeCh:         make(chan struct{}, 1),
		watchedStopCh:         make(chan struct{}),
		backupWakeCh:          make(chan struct{}, 1),
		backupStopCh:          make(chan struct{}),
		siloScanWaitTimeout:   30 * time.Second,
		discoverPosterCache:   make(map[int][]string),
		discoverPosterEmptyAt: make(map[int]time.Time),
		artworkImgCache:       make(map[string][]byte),
		tmdbTextlessCache:     make(map[string]tmdbTextlessEntry),
		tmdbGenreCache:        make(map[string]tmdbGenreCacheEntry),
		tmdbTitlePostersCache: make(map[string]tmdbTitlePostersEntry),
		tmdbTVAirCache:        make(map[int]tmdbTVAirEntry),
		probedEmptyCount:      make(map[string]int),
		cacheEpoch:            1,
		shareRegistry:         NewDefaultShareProviderRegistry(nil),
		state: PluginState{
			SiloBaseURL:             "http://127.0.0.1:8091",
			AutoSyncOnEvent:         boolPtr(true),
			ScheduleIntervalMinutes: intPtr(DefaultScheduleIntervalMinutes),
			NextAutomateID:          1,
			AutomateOrderHistory:    make(map[int][]AutomateOrderEntry),
			Rules:                   make(map[int]*ListSyncRule),
		},
	}
	app.loadState()
	if err := app.initEventStore(); err != nil {
		app.writeLog("WARN", "SYSTEM", "Failed initializing SQLite event ledger", err.Error())
	}
	app.bgWG.Add(1)
	go app.runJobWorker()
	app.StartInternalScheduler()
	app.StartAutomateOrderMonitor()
	app.StartAutomatePacer()
	app.StartAutomateWatchdog()
	app.StartAutomateWatchedMonitor()
	app.StartBackupScheduler()
	if app.hasActiveAutomateOrders() {
		app.wakeOrderMonitor()
	}
	if app.hasTelegramBotToken() {
		app.StartTelegramPoller()
	}

	// Defer host/credential probes until Configure() completes (with a 2s fallback for standalone mode).
	app.bgWG.Add(1)
	go func() {
		defer app.bgWG.Done()
		select {
		case <-app.rootContext().Done():
			return
		case <-app.configuredCh:
			return
		case <-time.After(2 * time.Second):
		}
		if app.rootContext().Err() != nil {
			return
		}
		app.runStartupProbesOnce()
	}()

	app.writeLog("INFO", "SYSTEM", "Nexus plugin initialized", "version="+pluginVersion)
	return app
}

// Shutdown stops background loops gracefully within Silo's exit budget, flushes dirty state.json, and closes open log handles.
func (a *App) Shutdown() {
	a.shutdownOnce.Do(func() {
		a.ensureLifecycleInit()
		a.rootMu.Lock()
		cancelFn := a.rootCancel
		a.rootMu.Unlock()
		if cancelFn != nil {
			cancelFn()
		}
		for _, ch := range []chan struct{}{a.jobStopCh, a.schedStopCh, a.orderMonStopCh, a.pacerStopCh, a.watchdogStopCh, a.watchedStopCh, a.backupStopCh} {
			if ch != nil {
				select {
				case <-ch:
				default:
					close(ch)
				}
			}
		}
		a.eventMu.Lock()
		if a.debounceStop != nil {
			select {
			case <-a.debounceStop:
			default:
				close(a.debounceStop)
			}
			a.debounceStop = nil
		}
		a.eventMu.Unlock()

		a.catalogEventMu.Lock()
		if a.catalogEventTimer != nil {
			a.catalogEventTimer.Stop()
			a.catalogEventTimer = nil
		}
		a.catalogEventMu.Unlock()

		a.StopTelegramPoller()

		waitDone := make(chan struct{})
		go func() {
			a.bgWG.Wait()
			a.deleteCleanupWG.Wait()
			close(waitDone)
		}()
		select {
		case <-waitDone:
		case <-time.After(1500 * time.Millisecond):
		}

		flushDone := make(chan struct{})
		go func() {
			_ = a.flushStateIfDirty()
			close(flushDone)
		}()
		select {
		case <-flushDone:
		case <-time.After(1 * time.Second):
		}

		if a.eventStore != nil {
			_ = a.eventStore.Close()
		}
		a.closeLogFile()
	})
}

// --- Background Serial Worker ---

func (a *App) setJobStatus(running bool, kind, detail, lastErr string) {
	a.jobMu.Lock()
	defer a.jobMu.Unlock()
	a.jobStatus = JobStatus{
		Running:   running,
		Kind:      kind,
		Detail:    detail,
		LastError: lastErr,
	}
}

func (a *App) getJobStatus() JobStatus {
	a.jobMu.RLock()
	defer a.jobMu.RUnlock()
	return a.jobStatus
}

func (a *App) enqueueJob(req JobRequest) {
	a.ensureLifecycleInit()
	select {
	case <-a.jobStopCh:
		return
	case <-a.rootContext().Done():
		return
	default:
	}
	a.setJobStatus(true, req.Kind, "", "")
	select {
	case a.jobQueue <- req:
	case <-a.jobStopCh:
	case <-a.rootContext().Done():
	default:
	}
}

func (a *App) runJobWorker() {
	defer a.bgWG.Done()
	a.ensureLifecycleInit()
	for {
		var req JobRequest
		select {
		case <-a.jobStopCh:
			return
		case <-a.rootContext().Done():
			return
		case item, ok := <-a.jobQueue:
			if !ok {
				return
			}
			req = item
		}
	drainLoop:
		for {
			select {
			case next := <-a.jobQueue:
				if (next.Kind == "sync" || next.Kind == "event_sync") && (req.Kind == "sync" || req.Kind == "event_sync") {
					if next.SingleListID == 0 || (next.SingleListID != req.SingleListID && req.SingleListID != 0) {
						req.SingleListID = 0
						req.Trigger = next.Trigger
					}
					if next.Kind == "sync" {
						req.Kind = "sync"
					}
				} else if next.Kind == "posters" && req.Kind == "posters" {
					if next.SingleListID != 0 {
						req.SingleListID = next.SingleListID
					}
				}
			default:
				break drainLoop
			}
		}

		ctx, cancel := context.WithTimeout(a.rootContext(), 3*time.Minute)
		var err error
		switch req.Kind {
		case "refresh":
			if !a.isMDBListValid() {
				err = fmt.Errorf("MDBList credential is missing or invalid")
			} else {
				a.setJobStatus(true, "refresh", "Fetching lists from MDBList...", "")
				err = a.RefreshUserAndLists(ctx)
			}
		case "event_sync":
			a.lastSyncMu.Lock()
			recentlySynced := !a.lastSyncCompletedAt.IsZero() && time.Since(a.lastSyncCompletedAt) < 30*time.Second
			a.lastSyncMu.Unlock()
			if recentlySynced {
				a.writeLog("DEBUG", "SYNC", "Skipped redundant event_sync within 30s post-sync cooldown", "trigger="+req.Trigger)
			} else if !a.areRequiredCredentialsValid() {
				a.writeLog("WARN", "SYNC", "Paused event sync: required credentials are not valid", "")
			} else {
				a.mu.RLock()
				lastRef, parseErr := time.Parse(time.RFC3339, a.state.LastRefreshAt)
				hasLists := len(a.state.CachedLists) > 0
				a.mu.RUnlock()
				if !hasLists || parseErr != nil || time.Since(lastRef) > 6*time.Hour {
					a.setJobStatus(true, "sync", "Refreshing & syncing active lists...", "")
					_ = a.RefreshUserAndLists(ctx)
				} else {
					a.setJobStatus(true, "sync", "Matching new media against lists...", "")
				}
				err = a.SyncAllEnabled(ctx, 0, "event")
			}
		case "sync":
			if !a.areRequiredCredentialsValid() {
				if req.Trigger == "scheduled" || req.Trigger == "event" {
					a.writeLog("WARN", "SYNC", fmt.Sprintf("Paused %s sync: required credentials are not valid", req.Trigger), "")
				} else {
					err = fmt.Errorf("required credentials (MDBList and Silo) must be valid before syncing")
				}
			} else {
				a.setJobStatus(true, "sync", "Syncing collections...", "")
				err = a.SyncAllEnabled(ctx, req.SingleListID, req.Trigger)
			}
		case "posters":
			if !a.areRequiredCredentialsValid() {
				a.writeLog("WARN", "SYNC", "Paused poster update: required credentials are not valid", "")
			} else {
				a.setJobStatus(true, "posters", "Updating collection posters...", "")
				err = a.RegenerateAllActivePosters(ctx, req.SingleListID != 0)
			}
		}
		cancel()

		if err != nil {
			a.setJobStatus(false, req.Kind, "", err.Error())
		} else {
			a.setJobStatus(false, req.Kind, "", "")
		}
	}
}

// --- Realtime Event Debouncer (event_consumer.v1) ---

// ScheduleDebouncedEventSync deduplicates Silo library events and triggers a debounced sync.
func (a *App) ScheduleDebouncedEventSync(eventID, eventName string) {
	a.invalidateSiloMovieLookupCache()
	if !a.isAutoSyncOnEventEnabled() {
		return
	}

	now := time.Now()
	a.lastSyncMu.Lock()
	recentlySynced := !a.lastSyncCompletedAt.IsZero() && now.Sub(a.lastSyncCompletedAt) < 30*time.Second
	a.lastSyncMu.Unlock()
	if strings.EqualFold(strings.TrimSpace(eventName), "scan.completed") && recentlySynced {
		return
	}

	a.eventMu.Lock()
	defer a.eventMu.Unlock()

	for id, ts := range a.seenEvents {
		if now.Sub(ts) > 10*time.Minute {
			delete(a.seenEvents, id)
		}
	}
	if eventID != "" {
		if _, dup := a.seenEvents[eventID]; dup {
			return
		}
		if len(a.seenEvents) >= 2048 {
			a.seenEvents = make(map[string]time.Time, 256)
		}
		a.seenEvents[eventID] = now
	}

	if a.debounceStop != nil {
		close(a.debounceStop)
	}
	stopCh := make(chan struct{})
	a.debounceStop = stopCh
	rootCtx := a.rootContext()

	a.bgWG.Add(1)
	go func() {
		defer a.bgWG.Done()
		select {
		case <-stopCh:
			return
		case <-rootCtx.Done():
			return
		case <-time.After(eventDebounce):
		}

		a.mu.RLock()
		hasActive := false
		for _, r := range a.state.Rules {
			if r != nil && r.Enabled {
				hasActive = true
				break
			}
		}
		a.mu.RUnlock()

		if !hasActive || !a.areRequiredCredentialsValid() {
			if hasActive && !a.areRequiredCredentialsValid() {
				trace := a.StartRunTrace("EVENT", eventName)
				trace.DebugVar("event_id", eventID, "incoming Silo event")
				trace.EvalRule("required_credentials", false, "required credentials are not valid", nil)
				trace.Warn(fmt.Sprintf("Paused event sync (%s): required credentials are not valid", eventName), "")
				trace.Finish("Paused event sync: invalid required credentials", nil)
			}
			return
		}

		trace := a.StartRunTrace("EVENT", eventName)
		trace.DebugVar("event_id", eventID, "incoming Silo event")
		trace.DebugVar("auto_sync_on_event", true, "debounced 15s library event trigger")
		trace.EvalRule("auto_sync_event", true, "library event triggered debounced sync", map[string]any{"event_name": eventName, "debounce_sec": int(eventDebounce.Seconds())})
		trace.Step(fmt.Sprintf("Auto-sync triggered by Silo event (%s)", eventName), "debounce=15s")
		trace.Finish("Queued debounced event_sync job", nil)
		a.enqueueJob(JobRequest{Kind: "event_sync", Trigger: "event"})
	}()
}

// --- Sync Engine ---

func sameOrderedIDs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func positionsContiguous(positions []int) bool {
	for idx, pos := range positions {
		if pos != idx {
			return false
		}
	}
	return true
}

func (a *App) siloPutOrderWithRetry(ctx context.Context, trace *RunTrace, colID string, ids []string) error {
	path := fmt.Sprintf("/api/v2/admin/collections/%s/items/order", colID)
	payload := map[string]any{"ordered_ids": ids}
	headers := map[string]string{"If-Match": "*"}
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		_, code, err := a.siloRequestWithTrace(ctx, trace, http.MethodPut, path, payload, headers)
		if err == nil {
			return nil
		}
		lastErr = err
		if code == http.StatusTooManyRequests {
			time.Sleep(1100 * time.Millisecond)
			continue
		}
		if code >= 400 && code < 500 {
			return err
		}
		time.Sleep(time.Duration(attempt+1) * 150 * time.Millisecond)
	}
	return lastErr
}

func (a *App) applyCollectionOrder(ctx context.Context, trace *RunTrace, colID, title string, listID int, sortOrder string, orderedContentIDs []string, memberPos map[string]int) {
	if len(orderedContentIDs) <= 1 || sortOrder == SortOrderSiloKeep {
		return
	}
	if len(orderedContentIDs) <= 200 {
		if err := a.siloPutOrderWithRetry(ctx, trace, colID, orderedContentIDs); err != nil {
			trace.Warn(fmt.Sprintf("Failed applying %s order for '%s' (#%d)", sortOrder, title, listID), err.Error())
			return
		}
		trace.Step(
			fmt.Sprintf("Applied %s ordering for '%s' (#%d, %d items)", sortOrder, title, listID, len(orderedContentIDs)),
			fmt.Sprintf("sort_order=%s count=%d", sortOrder, len(orderedContentIDs)),
		)
		return
	}

	// Attempt full batch order first (Silo v2 requires ordered_ids to include every member).
	if err := a.siloPutOrderWithRetry(ctx, trace, colID, orderedContentIDs); err == nil {
		trace.Step(
			fmt.Sprintf("Applied %s ordering for '%s' (#%d, %d items including %d at 200+)", sortOrder, title, listID, len(orderedContentIDs), len(orderedContentIDs)-200),
			fmt.Sprintf("sort_order=%s total=%d over_200=%d mode=full_batch", sortOrder, len(orderedContentIDs), len(orderedContentIDs)-200),
		)
		return
	}

	// Fallback for servers that cap /items/order at 200 items: batch first 200 + position >= 200 individually.
	if err := a.siloPutOrderWithRetry(ctx, trace, colID, orderedContentIDs[:200]); err != nil {
		trace.Warn(fmt.Sprintf("Failed batch ordering first 200 items for '%s' (#%d)", title, listID), err.Error())
	}
	updatedTail := 0
	skippedTail := 0
	for idx := 200; idx < len(orderedContentIDs); idx++ {
		cid := orderedContentIDs[idx]
		if curPos, ok := memberPos[cid]; ok && curPos == idx {
			skippedTail++
			continue
		}
		for attempt := 0; attempt < 5; attempt++ {
			_, code, putErr := a.siloRequestWithTrace(ctx, trace, http.MethodPut, fmt.Sprintf("/api/v2/admin/collections/%s/items/%s", colID, cid), map[string]any{
				"position": idx,
			}, map[string]string{
				"If-Match": "*",
			})
			if putErr == nil {
				updatedTail++
				break
			}
			if code == http.StatusTooManyRequests {
				time.Sleep(1100 * time.Millisecond)
				continue
			}
			time.Sleep(time.Duration(attempt+1) * 120 * time.Millisecond)
		}
	}
	trace.Step(
		fmt.Sprintf("Applied %s ordering for '%s' (#%d, first 200 batch + %d/%d items at 200+)", sortOrder, title, listID, updatedTail, len(orderedContentIDs)-200),
		fmt.Sprintf("sort_order=%s total=%d updated_200_plus=%d skipped_200_plus=%d mode=split_200_plus", sortOrder, len(orderedContentIDs), updatedTail, skippedTail),
	)
}

func isDuplicateCollectionTitleError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "http 422") &&
		(strings.Contains(msg, "already has this name") || strings.Contains(msg, "already exists"))
}

func fallbackCollectionTitle(desiredTitle string, listID int, attempt int) string {
	suffix := fmt.Sprintf(" (#%d)", listID)
	hasSuffix := strings.HasSuffix(desiredTitle, suffix)
	base := strings.TrimSuffix(desiredTitle, suffix)
	if attempt == 1 && !hasSuffix {
		return base + suffix
	}
	n := attempt
	if hasSuffix {
		n = attempt + 1
	}
	return fmt.Sprintf("%s (#%d-%d)", base, listID, n)
}

func (a *App) saveCollectionWithFallback(
	ctx context.Context,
	trace *RunTrace,
	colID string,
	rule *ListSyncRule,
	desiredTitle string,
	desiredDesc string,
	visibility string,
	mgmtKey string,
	primaryLib string,
) (string, string, error) {
	isCreate := colID == ""
	method := http.MethodPatch
	path := "/api/v2/admin/collections/" + colID
	headers := map[string]string{"If-Match": "*"}
	payload := map[string]any{
		"title":       desiredTitle,
		"description": desiredDesc,
		"library_ids": rule.LibraryIDs,
		"visibility":  visibility,
	}
	if isCreate {
		method = http.MethodPost
		path = "/api/v2/admin/collections"
		headers = nil
		payload["library_id"] = primaryLib
		payload["collection_type"] = "manual"
		payload["management_mode"] = "manual"
		payload["management_source"] = "mdblist-sync"
		payload["management_key"] = mgmtKey
	}

	const maxFallbackAttempts = 5
	var lastErr error
	for attempt := 0; attempt <= maxFallbackAttempts; attempt++ {
		candidateTitle := desiredTitle
		if attempt > 0 {
			candidateTitle = fallbackCollectionTitle(desiredTitle, rule.ListID, attempt)
		}
		payload["title"] = candidateTitle

		respRaw, _, err := a.siloRequestWithTrace(ctx, trace, method, path, payload, headers)
		if err != nil {
			lastErr = err
			if !isDuplicateCollectionTitleError(err) {
				return colID, desiredTitle, err
			}
			continue
		}

		if isCreate {
			var created struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(respRaw, &created)
			colID = created.ID
		}

		fallbackUsed := candidateTitle != desiredTitle
		a.mu.Lock()
		if saved, ok := a.state.Rules[rule.ListID]; ok {
			descNeedsSave := saved.LastSyncedDescription != desiredDesc || sanitizeRuleDescription(saved.Description) != normalizeDescription(saved.Description)
			saved.PendingLibraryPush = false
			saved.PendingTitlePush = false
			saved.PendingDescriptionPush = false
			saved.LastSyncedDescription = desiredDesc
			if sanitizeRuleDescription(saved.Description) != normalizeDescription(saved.Description) {
				saved.Description = ""
			}
			if fallbackUsed {
				saved.CustomTitle = candidateTitle
			}
			if fallbackUsed || descNeedsSave {
				a.markStateDirtyLocked()
			}
		}
		a.mu.Unlock()

		if fallbackUsed {
			action := "updated"
			if isCreate {
				action = "created"
			}
			msg := fmt.Sprintf("Collection title '%s' already existed in Silo; %s as '%s' (list #%d)", desiredTitle, action, candidateTitle, rule.ListID)
			if trace != nil {
				trace.Warn(msg, "")
			} else {
				a.writeLog("WARN", "COLLECTION", msg, "")
			}
		} else if isCreate {
			msg := fmt.Sprintf("Created Silo collection '%s' (id=%s)", candidateTitle, colID)
			if trace != nil {
				trace.Step(msg, "")
			} else {
				a.writeLog("INFO", "COLLECTION", msg, "")
			}
		}

		return colID, candidateTitle, nil
	}

	return colID, desiredTitle, lastErr
}

// SyncAllEnabled reconciles collections, matches Silo catalog items, and writes collection diffs sequentially.
func (a *App) SyncAllEnabled(ctx context.Context, singleListID int, trigger string) error {
	if !a.areRequiredCredentialsValid() {
		// Auto-recover transient startup Silo credential errors before aborting a sync.
		a.mu.RLock()
		hasMDB := strings.TrimSpace(a.state.MDBListAPIKey) != ""
		hasSilo := strings.TrimSpace(a.state.SiloAPIKey) != ""
		a.mu.RUnlock()
		if hasMDB && hasSilo {
			if _, _, err := a.siloRequest(ctx, http.MethodGet, "/api/v2/admin/collections?limit=1", nil, nil); err == nil {
				a.markSiloCredentialValidFromTraffic()
			}
		}
	}
	if !a.areRequiredCredentialsValid() {
		if trigger == "scheduled" || trigger == "event" {
			a.writeLog("WARN", "SYNC", fmt.Sprintf("Paused %s sync: required credentials are not valid", trigger), "")
			return nil
		}
		return fmt.Errorf("required credentials (MDBList and Silo) are not valid")
	}
	if !a.syncRunMu.TryLock() {
		waitForSync := trigger == "automate_complete" || trigger == "nexus_talk_delivered" || trigger == "nexus_talk_delete" || trigger == "manual"
		if !waitForSync {
			a.writeLog("INFO", "SYNC", fmt.Sprintf("Skipped %s sync because another sync is already running", trigger), "")
			return nil
		}
		acquired := false
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(250 * time.Millisecond):
			}
			if a.syncRunMu.TryLock() {
				acquired = true
				break
			}
		}
		if !acquired {
			a.writeLog("INFO", "SYNC", fmt.Sprintf("Skipped %s sync after 30s wait for active sync", trigger), "")
			return nil
		}
	}
	defer a.syncRunMu.Unlock()

	if trigger == "scheduled" {
		a.setJobStatus(true, "sync", "Running scheduled sync...", "")
		defer a.setJobStatus(false, "sync", "", "")
	}

	start := time.Now()
	trace := a.StartRunTrace("SYNC", trigger)
	trace.DebugVar("single_list_id", singleListID, "sync scope (0 = all enabled)")
	trace.DebugVar("auto_sync_on_event", a.isAutoSyncOnEventEnabled(), "library event auto-sync")

	byMgmtKey := a.ReconcileSiloCollections(ctx)

	a.mu.RLock()
	listMetaMap := make(map[int]MDBListMeta)
	for _, l := range a.state.CachedLists {
		listMetaMap[l.ID] = l
	}
	seenListIDs := make(map[int]bool, len(a.state.Rules))
	var rulesToRun []*ListSyncRule
	for _, r := range a.state.Rules {
		if r == nil || r.ListID == NexusTalkListID {
			continue
		}
		if singleListID != 0 && r.ListID != singleListID {
			continue
		}
		if singleListID == 0 && !r.Enabled {
			continue
		}
		if seenListIDs[r.ListID] {
			continue
		}
		seenListIDs[r.ListID] = true
		cp := *r
		rulesToRun = append(rulesToRun, &cp)
	}
	shouldSyncNexusTalk := (singleListID == NexusTalkListID) || (singleListID == 0 && (a.isTelegramConfiguredLocked() || len(a.state.NexusTalk.Items) > 0))
	sort.Slice(rulesToRun, func(i, j int) bool {
		pi := normalizeAutomatePriority(rulesToRun[i].AutomatePriority)
		pj := normalizeAutomatePriority(rulesToRun[j].AutomatePriority)
		if pi != pj {
			return pi > pj
		}
		return rulesToRun[i].ListID < rulesToRun[j].ListID
	})
	a.mu.RUnlock()
	trace.DebugVar("rules_to_run", len(rulesToRun), "enabled rules selected")

	if singleListID == 0 && len(rulesToRun) == 0 && !shouldSyncNexusTalk {
		nowStr := time.Now().UTC().Format(time.RFC3339)
		a.mu.Lock()
		a.state.LastFullSync = nowStr
		a.state.LastSyncTrigger = trigger
		a.mu.Unlock()
		a.setRuntimeKVAsync("last_full_sync_at", nowStr)
		a.setRuntimeKVAsync("last_sync_trigger", trigger)
		trace.Finish(fmt.Sprintf("Completed sync of 0 list(s) in %s (no enabled rules)", time.Since(start).Round(time.Millisecond)), nil)
		return nil
	}

	if a.eventStore != nil {
		_ = a.eventStore.StartRunSync(ctx, LedgerRun{
			RunID:      trace.RunID(),
			Module:     "nexus_sync",
			Provider:   "mdblist",
			MediaType:  "mixed",
			Trigger:    trigger,
			Status:     "running",
			StatusTone: "active",
			TotalLists: len(rulesToRun),
			StartedAt:  start.UTC().UnixMilli(),
		})
	}

	catalog, err := a.buildSiloCatalogIndexWithTrace(ctx, trace)
	if err != nil {
		trace.Error("Failed to read Silo catalog", err.Error())
		trace.Finish("Sync failed while reading Silo catalog", err)
		if a.eventStore != nil {
			finMs := time.Now().UTC().UnixMilli()
			a.eventStore.EnqueueRunFinish(LedgerRun{
				RunID:       trace.RunID(),
				Module:      "nexus_sync",
				Provider:    "mdblist",
				MediaType:   "mixed",
				Trigger:     trigger,
				Status:      "failed",
				StatusTone:  "err",
				TotalLists:  len(rulesToRun),
				FailedCount: 1,
				Summary:     "Sync failed reading Silo catalog",
				ErrorDetail: err.Error(),
				StartedAt:   start.UTC().UnixMilli(),
				FinishedAt:  finMs,
				DurationMs:  time.Since(start).Milliseconds(),
			})
			a.eventStore.RecordEvent(LedgerEvent{
				DedupeKey:   fmt.Sprintf("sync_summary:%s", trace.RunID()),
				RunID:       trace.RunID(),
				Module:      "nexus_sync",
				Provider:    "mdblist",
				MediaType:   "mixed",
				Category:    "sync_summary",
				Severity:    "error",
				Summary:     fmt.Sprintf("Sync aborted (%s): %s", trigger, err.Error()),
				TimestampMs: finMs,
				StatsDelta:  &LedgerStatsDelta{RunsCount: 1, ErrorsCount: 1},
			})
		}
		return fmt.Errorf("failed to read Silo catalog: %w", err)
	}
	trace.DebugVar("silo_catalog_items", len(catalog), "indexed Silo media items")

	var syncMatchedTotal, syncAddedTotal, syncRemovedTotal, syncWarnCount, syncErrCount, changedListsCount int
	effectiveTotalLists := len(rulesToRun)
	if shouldSyncNexusTalk {
		ntMatched, ntAdded, ntRemoved, ntChanged := a.syncNexusTalkCollection(ctx, trace, catalog, byMgmtKey)
		if singleListID == NexusTalkListID {
			effectiveTotalLists = 1
			syncMatchedTotal += ntMatched
			syncAddedTotal += ntAdded
			syncRemovedTotal += ntRemoved
			if ntChanged {
				changedListsCount++
			}
		}
	}
	for idxRule, rule := range rulesToRun {
		meta, hasMeta := listMetaMap[rule.ListID]
		title := strings.TrimSpace(rule.CustomTitle)
		if title == "" && hasMeta {
			title = meta.Name
		}
		if title == "" {
			title = fmt.Sprintf("MDBList #%d", rule.ListID)
		}

		a.setJobStatus(true, "sync", fmt.Sprintf("%s (%d/%d)", title, idxRule+1, len(rulesToRun)), "")
		trace.DebugVar("sync_rule_target", fmt.Sprintf("#%d:%s", rule.ListID, title), fmt.Sprintf("rule %d/%d", idxRule+1, len(rulesToRun)))

		category := "own"
		if hasMeta && meta.Category != "" {
			category = meta.Category
		} else {
			meta = MDBListMeta{ID: rule.ListID, Category: category}
		}

		sortOrder := NormalizeSortOrder(rule.SortOrder)

		fetchStart := time.Now()
		items, posters, err := a.fetchMDBListItemsForMetaSorted(ctx, meta, rule.MaxItems, sortOrder, trigger)
		fetchDur := time.Since(fetchStart).Milliseconds()
		if err != nil {
			trace.APICall("MDBLIST", http.MethodGet, fmt.Sprintf("/lists/%d/items", rule.ListID), 0, fetchDur, err)
			trace.Error(fmt.Sprintf("Failed fetching items for list '%s' (#%d)", title, rule.ListID), err.Error())
			a.recordRuleStatus(rule.ListID, category, "", 0, 0, nil, "Error: "+err.Error())
			syncErrCount++
			if a.eventStore != nil {
				a.eventStore.RecordEvent(LedgerEvent{
					DedupeKey:   fmt.Sprintf("sync_err:%s:%d", trace.RunID(), rule.ListID),
					RunID:       trace.RunID(),
					Module:      "nexus_sync",
					Provider:    "mdblist",
					MediaType:   "mixed",
					Category:    "sync",
					Severity:    "error",
					ListID:      rule.ListID,
					ListName:    title,
					Summary:     fmt.Sprintf("Sync error: %s", err.Error()),
					TimestampMs: time.Now().UTC().UnixMilli(),
					StatsDelta:  &LedgerStatsDelta{ErrorsCount: 1},
				})
			}
			continue
		}
		trace.APICall("MDBLIST", http.MethodGet, fmt.Sprintf("/lists/%d/items", rule.ListID), http.StatusOK, fetchDur, nil)

		allowedLibs := make(map[string]bool)
		for _, lid := range rule.LibraryIDs {
			allowedLibs[lid] = true
		}

		tmdbMovie := make(map[string]string)
		tmdbSeries := make(map[string]string)
		tvdbSeries := make(map[string]string)
		imdbAny := make(map[string]string)
		titleYearMovie := make(map[string]string)

		for _, ci := range catalog {
			if len(allowedLibs) > 0 {
				inSelected := false
				for _, lid := range ci.LibraryIDs {
					if allowedLibs[lid] {
						inSelected = true
						break
					}
				}
				if !inSelected {
					continue
				}
			}
			if ci.Type == "movie" {
				if ci.TMDBID != "" {
					tmdbMovie[ci.TMDBID] = ci.ContentID
				}
				if k := catalogTitleYearKey(ci.Title, ci.Year); k != "" {
					if _, exists := titleYearMovie[k]; !exists {
						titleYearMovie[k] = ci.ContentID
					}
				}
			}
			if ci.Type == "series" {
				if ci.TMDBID != "" {
					tmdbSeries[ci.TMDBID] = ci.ContentID
				}
				if ci.TVDBID != "" {
					tvdbSeries[ci.TVDBID] = ci.ContentID
				}
			}
			if ci.IMDBID != "" {
				imdbAny[ci.IMDBID] = ci.ContentID
			}
		}

		var orderedContentIDs []string
		seenContent := make(map[string]bool)
		for _, entry := range items {
			tmdbVal := entry.IDs.TMDB
			if tmdbVal == 0 && entry.ID > 0 {
				tmdbVal = entry.ID
			}
			tmdbStr := strconv.Itoa(tmdbVal)

			var matchedID string
			if entry.MediaType == "movie" {
				matchedID = tmdbMovie[tmdbStr]
			} else {
				matchedID = tmdbSeries[tmdbStr]
				tvdbVal := entry.IDs.TVDB
				if tvdbVal == 0 {
					tvdbVal = entry.TVDBID
				}
				if matchedID == "" && tvdbVal > 0 {
					matchedID = tvdbSeries[strconv.Itoa(tvdbVal)]
				}
			}
			imdbVal := entry.IDs.IMDB
			if imdbVal == "" {
				imdbVal = entry.IMDBID
			}
			if matchedID == "" && imdbVal != "" {
				matchedID = imdbAny[imdbVal]
			}
			if matchedID == "" && entry.MediaType == "movie" {
				if k := catalogTitleYearKey(entry.Title, entry.ReleaseYear); k != "" {
					matchedID = titleYearMovie[k]
				}
			}
			if matchedID != "" && !seenContent[matchedID] {
				seenContent[matchedID] = true
				orderedContentIDs = append(orderedContentIDs, matchedID)
			}
		}

		trace.EvalRule(
			fmt.Sprintf("list:%d:%s", rule.ListID, title),
			len(orderedContentIDs) > 0,
			fmt.Sprintf("matched %d/%d items against Silo libraries %v (sort_order=%s)", len(orderedContentIDs), len(items), rule.LibraryIDs, sortOrder),
			map[string]any{
				"list_id":         rule.ListID,
				"title":           title,
				"matched":         len(orderedContentIDs),
				"total":           len(items),
				"sort_order":      sortOrder,
				"hide_when_empty": rule.HideWhenEmpty,
			},
		)

		visibility := "visible"
		if rule.HideWhenEmpty && len(orderedContentIDs) == 0 {
			visibility = "hidden"
		}

		mgmtKey := fmt.Sprintf("mdblist:%d", rule.ListID)
		colID := rule.SiloCollectionID
		if colID == "" {
			colID = byMgmtKey[mgmtKey]
		}
		isNewCollection := colID == ""

		primaryLib := ""
		if len(rule.LibraryIDs) > 0 {
			primaryLib = rule.LibraryIDs[0]
		}

		customDesc := sanitizeRuleDescription(rule.Description)
		if customDesc != normalizeDescription(rule.Description) {
			a.mu.Lock()
			if saved, ok := a.state.Rules[rule.ListID]; ok {
				saved.Description = ""
				a.markStateDirtyLocked()
			}
			a.mu.Unlock()
		}
		desiredDesc := customDesc
		if desiredDesc == "" {
			desiredDesc = listUpstreamDescription(meta, hasMeta)
		}

		if colID == "" {
			var createErr error
			colID, title, createErr = a.saveCollectionWithFallback(ctx, trace, "", rule, title, desiredDesc, visibility, mgmtKey, primaryLib)
			if createErr != nil {
				trace.Error(fmt.Sprintf("Failed creating Silo collection '%s'", title), createErr.Error())
				a.recordRuleStatus(rule.ListID, category, "", len(orderedContentIDs), len(items), posters, "Create failed: "+createErr.Error())
				continue
			}
		} else {
			var patchErr error
			_, title, patchErr = a.saveCollectionWithFallback(ctx, trace, colID, rule, title, desiredDesc, visibility, mgmtKey, primaryLib)
			if patchErr != nil {
				trace.Warn(fmt.Sprintf("Failed updating Silo collection %s (%s)", colID, title), patchErr.Error())
			}
		}

		addedCount, removedCount := 0, 0
		var allMemberIDs []string
		var allMemberPositions []int
		memberPos := make(map[string]int)
		hasAllPositions := true
		memberCursor := ""
		membersOK := true
		for {
			mq := url.Values{}
			mq.Set("limit", "200")
			if memberCursor != "" {
				mq.Set("cursor", memberCursor)
			}
			membersRaw, _, mErr := a.siloRequestWithTrace(ctx, trace, http.MethodGet, "/api/v2/admin/collections/"+colID+"/items?"+mq.Encode(), nil, nil)
			if mErr != nil {
				membersOK = false
				break
			}
			var members struct {
				Items []struct {
					MediaItemID string `json:"media_item_id"`
					Position    *int   `json:"position"`
				} `json:"items"`
				Page struct {
					NextCursor string `json:"next_cursor"`
					HasMore    bool   `json:"has_more"`
				} `json:"page"`
			}
			_ = json.Unmarshal(membersRaw, &members)
			for _, m := range members.Items {
				allMemberIDs = append(allMemberIDs, m.MediaItemID)
				if m.Position != nil {
					memberPos[m.MediaItemID] = *m.Position
					allMemberPositions = append(allMemberPositions, *m.Position)
				} else {
					hasAllPositions = false
				}
			}
			if !members.Page.HasMore || members.Page.NextCursor == "" {
				break
			}
			memberCursor = members.Page.NextCursor
		}

		if sortOrder == SortOrderRandom && trigger == "event" && membersOK && len(allMemberIDs) > 0 {
			orderedContentIDs = mergeRandomEventSyncOrder(allMemberIDs, orderedContentIDs)
		}

		// Diff-check: skip item writes if membership and order already match.
		posOK := !hasAllPositions || positionsContiguous(allMemberPositions)
		if membersOK && (sortOrder == SortOrderSiloKeep || (sameOrderedIDs(allMemberIDs, orderedContentIDs) && posOK)) && len(allMemberIDs) == len(orderedContentIDs) {
			currentSet := make(map[string]bool, len(allMemberIDs))
			for _, id := range allMemberIDs {
				currentSet[id] = true
			}
			allPresent := true
			for _, cid := range orderedContentIDs {
				if !currentSet[cid] {
					allPresent = false
					break
				}
			}
			if allPresent {
				posterStatus := "OK"
				hasWarn := false
				if pErr := a.syncCollectionPosterIfNeededWithTrace(ctx, trace, rule.ListID, meta, hasMeta, colID, isNewCollection, false); pErr != nil {
					posterStatus = "OK (poster warning: " + pErr.Error() + ")"
					syncWarnCount++
					hasWarn = true
				}
				syncMatchedTotal += len(orderedContentIDs)
				a.recordRuleStatus(rule.ListID, category, colID, len(orderedContentIDs), len(items), posters, posterStatus)
				trace.Step(fmt.Sprintf("Synced '%s' (#%d): %d/%d matched in Silo (+0, -0)", title, rule.ListID, len(orderedContentIDs), len(items)), "")
				if hasWarn && a.eventStore != nil {
					a.eventStore.RecordEvent(LedgerEvent{
						DedupeKey:   fmt.Sprintf("sync_warn:%s:%d", trace.RunID(), rule.ListID),
						RunID:       trace.RunID(),
						Module:      "nexus_sync",
						Provider:    "mdblist",
						MediaType:   "mixed",
						Category:    "sync",
						Severity:    "warn",
						ListID:      rule.ListID,
						ListName:    title,
						Summary:     fmt.Sprintf("Synced '%s' (%d/%d) — %s", title, len(orderedContentIDs), len(items), posterStatus),
						TimestampMs: time.Now().UTC().UnixMilli(),
						StatsDelta:  &LedgerStatsDelta{WarningsCount: 1},
					})
				}
				continue
			}
		}

		if membersOK {
			currentSet := make(map[string]bool, len(allMemberIDs))
			for _, mediaID := range allMemberIDs {
				currentSet[mediaID] = true
				if !seenContent[mediaID] {
					for attempt := 0; attempt < 5; attempt++ {
						_, code, delErr := a.siloRequestWithTrace(ctx, trace, http.MethodDelete, fmt.Sprintf("/api/v2/admin/collections/%s/items/%s", colID, mediaID), nil, map[string]string{
							"If-Match": "*",
						})
						if delErr == nil || code == http.StatusNotFound {
							removedCount++
							delete(memberPos, mediaID)
							break
						}
						if code == http.StatusTooManyRequests {
							time.Sleep(1100 * time.Millisecond)
							continue
						}
						time.Sleep(time.Duration(attempt+1) * 120 * time.Millisecond)
					}
				}
			}

			for idx, cid := range orderedContentIDs {
				if !currentSet[cid] {
					pos := idx
					if sortOrder == SortOrderSiloKeep {
						pos = len(allMemberIDs) + addedCount
					}
					for attempt := 0; attempt < 5; attempt++ {
						_, code, putErr := a.siloRequestWithTrace(ctx, trace, http.MethodPut, fmt.Sprintf("/api/v2/admin/collections/%s/items/%s", colID, cid), map[string]any{
							"position": pos,
						}, map[string]string{
							"If-Match": "*",
						})
						if putErr == nil {
							addedCount++
							memberPos[cid] = pos
							break
						}
						if code == http.StatusTooManyRequests {
							time.Sleep(1100 * time.Millisecond)
							continue
						}
						time.Sleep(time.Duration(attempt+1) * 120 * time.Millisecond)
					}
				}
			}

			if sortOrder != SortOrderSiloKeep && len(orderedContentIDs) > 1 {
				a.applyCollectionOrder(ctx, trace, colID, title, rule.ListID, sortOrder, orderedContentIDs, memberPos)
			}
		}

		ruleSyncStatus := "OK"
		hasWarn := false
		if pErr := a.syncCollectionPosterIfNeededWithTrace(ctx, trace, rule.ListID, meta, hasMeta, colID, isNewCollection, false); pErr != nil {
			ruleSyncStatus = "OK (poster warning: " + pErr.Error() + ")"
			syncWarnCount++
			hasWarn = true
		}
		syncMatchedTotal += len(orderedContentIDs)
		syncAddedTotal += addedCount
		syncRemovedTotal += removedCount
		if addedCount > 0 || removedCount > 0 || isNewCollection {
			changedListsCount++
		}
		a.recordRuleStatus(rule.ListID, category, colID, len(orderedContentIDs), len(items), posters, ruleSyncStatus)
		trace.Step(fmt.Sprintf("Synced '%s' (#%d): %d/%d matched in Silo (+%d, -%d)", title, rule.ListID, len(orderedContentIDs), len(items), addedCount, removedCount), "")
		if a.eventStore != nil && (addedCount > 0 || removedCount > 0 || isNewCollection || hasWarn) {
			sev := "info"
			var warnInc int
			if hasWarn {
				sev = "warn"
				warnInc = 1
			}
			detBytes, _ := json.Marshal(map[string]any{
				"collection_id":  colID,
				"matched":        len(orderedContentIDs),
				"total":          len(items),
				"added":          addedCount,
				"removed":        removedCount,
				"new_collection": isNewCollection,
			})
			a.eventStore.RecordEvent(LedgerEvent{
				DedupeKey:   fmt.Sprintf("sync_list:%s:%d", trace.RunID(), rule.ListID),
				RunID:       trace.RunID(),
				Module:      "nexus_sync",
				Provider:    "mdblist",
				MediaType:   "mixed",
				Category:    "sync",
				Severity:    sev,
				ListID:      rule.ListID,
				ListName:    title,
				Summary:     fmt.Sprintf("Synced '%s': %d/%d matched (+%d, -%d)", title, len(orderedContentIDs), len(items), addedCount, removedCount),
				DetailsJSON: string(detBytes),
				TimestampMs: time.Now().UTC().UnixMilli(),
				StatsDelta:  &LedgerStatsDelta{WarningsCount: warnInc},
			})
		}
	}

	nowUTC := time.Now().UTC()
	nowStr := nowUTC.Format(time.RFC3339)
	a.mu.Lock()
	a.state.LastFullSync = nowStr
	a.state.LastSyncTrigger = trigger
	a.mu.Unlock()
	a.setRuntimeKVAsync("last_full_sync_at", nowStr)
	a.setRuntimeKVAsync("last_sync_trigger", trigger)
	_ = a.flushStateIfDirty()
	a.lastSyncMu.Lock()
	a.lastSyncCompletedAt = nowUTC
	a.lastSyncTrigger = trigger
	a.lastSyncMu.Unlock()

	if a.eventStore != nil {
		st := "success"
		tone := "ok"
		sev := "info"
		if syncErrCount > 0 {
			st = "failed"
			tone = "err"
			sev = "error"
		} else if syncWarnCount > 0 {
			st = "warnings"
			tone = "warn"
			sev = "warn"
		}
		summaryText := fmt.Sprintf("Synced %d list(s): %d matched across Silo (%d list(s) updated, +%d, -%d)", effectiveTotalLists, syncMatchedTotal, changedListsCount, syncAddedTotal, syncRemovedTotal)
		if singleListID == NexusTalkListID {
			summaryText = fmt.Sprintf("Synced Nexus Talk collection: %d matched across Silo (+%d, -%d)", syncMatchedTotal, syncAddedTotal, syncRemovedTotal)
		}
		detBytes, _ := json.Marshal(map[string]any{
			"trigger":       trigger,
			"total_lists":   effectiveTotalLists,
			"changed_lists": changedListsCount,
			"matched":       syncMatchedTotal,
			"added":         syncAddedTotal,
			"removed":       syncRemovedTotal,
			"warnings":      syncWarnCount,
			"errors":        syncErrCount,
		})
		a.eventStore.EnqueueRunFinish(LedgerRun{
			RunID:        trace.RunID(),
			Module:       "nexus_sync",
			Provider:     "mdblist",
			MediaType:    "mixed",
			Trigger:      trigger,
			Status:       st,
			StatusTone:   tone,
			TotalLists:   effectiveTotalLists,
			MatchedCount: syncMatchedTotal,
			WarningCount: syncWarnCount,
			FailedCount:  syncErrCount,
			Summary:      summaryText,
			StartedAt:    start.UTC().UnixMilli(),
			FinishedAt:   nowUTC.UnixMilli(),
			DurationMs:   time.Since(start).Milliseconds(),
		})
		a.eventStore.RecordEvent(LedgerEvent{
			DedupeKey:   fmt.Sprintf("sync_summary:%s", trace.RunID()),
			RunID:       trace.RunID(),
			Module:      "nexus_sync",
			Provider:    "mdblist",
			MediaType:   "mixed",
			Category:    "sync_summary",
			Severity:    sev,
			Summary:     summaryText,
			DetailsJSON: string(detBytes),
			TimestampMs: nowUTC.UnixMilli(),
			StatsDelta:  &LedgerStatsDelta{RunsCount: 1},
		})
	}
	trace.Finish(fmt.Sprintf("Completed sync of %d list(s) in %s", len(rulesToRun), time.Since(start).Round(time.Millisecond)), nil)
	return nil
}

func (a *App) recordRuleStatus(listID int, category, colID string, matched int, total int, posters []string, status string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	dirty := false
	if r, ok := a.state.Rules[listID]; ok {
		if colID != "" && (r.SiloCollectionID != colID || r.DeletedInSilo) {
			r.SiloCollectionID = colID
			r.DeletedInSilo = false
			dirty = true
		}
		if r.LastMatchedCount != matched {
			r.LastMatchedCount = matched
			dirty = true
		}
		if total > 0 && r.LastTotalCount != total {
			r.LastTotalCount = total
			dirty = true
		}
		if r.LastStatus != status {
			r.LastStatus = status
			dirty = true
		}
		r.LastSyncAt = time.Now().UTC().Format(time.RFC3339)
	}
	for i := range a.state.CachedLists {
		cl := &a.state.CachedLists[i]
		if cl.ID == listID && (category == "" || cl.Category == category) {
			if len(posters) > 0 && !stringSlicesEqual(cl.PreviewPosters, posters) {
				cl.PreviewPosters = posters
				dirty = true
			}
			if listID == WatchlistListID && total > 0 && cl.Items != total {
				cl.Items = total
				dirty = true
			}
		}
	}
	if dirty {
		a.markStateDirtyLocked()
	}
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (a *App) scheduleStartupPosterReconcile() {
	a.startupPosterOnce.Do(func() {
		a.ensureLifecycleInit()
		a.bgWG.Add(1)
		go func() {
			defer a.bgWG.Done()
			rootCtx := a.rootContext()
			select {
			case <-rootCtx.Done():
				return
			case <-time.After(1800 * time.Millisecond):
			}
			ctx, cancel := context.WithTimeout(rootCtx, 20*time.Second)
			a.refreshHostCache()
			a.ReconcileSiloCollections(ctx)
			cancel()
			if rootCtx.Err() != nil {
				return
			}

			a.mu.RLock()
			hasActivePoster := false
			master := normalizePosterMasterSettings(a.state.PosterSettings)
			autoSync := a.state.AutoSyncOnEvent == nil || *a.state.AutoSyncOnEvent
			hasSilo := a.state.SiloAPIKey != ""
			metaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
			for _, cl := range a.state.CachedLists {
				metaMap[cl.ID] = cl
			}
			for _, r := range a.state.Rules {
				if r == nil || !r.Enabled || r.SiloCollectionID == "" || !isPosterEnabledForRule(r, master) {
					continue
				}
				meta, hasMeta := metaMap[r.ListID]
				expectedHash := ComputePosterSpecHash(resolvePosterSpec(r, meta, hasMeta, master, autoSync))
				if r.PendingPosterPush || r.SiloPosterIsCollage || r.LastPosterHash != expectedHash {
					hasActivePoster = true
					break
				}
			}
			a.mu.RUnlock()

			if hasSilo && hasActivePoster {
				a.enqueueJob(JobRequest{Kind: "posters", SingleListID: 0})
			}
		}()
	})
}

func (a *App) syncCollectionPosterIfNeeded(ctx context.Context, listID int, meta MDBListMeta, hasMeta bool, colID string, isNewCollection, force bool) error {
	return a.syncCollectionPosterIfNeededWithTrace(ctx, nil, listID, meta, hasMeta, colID, isNewCollection, force)
}

func (a *App) syncCollectionPosterIfNeededWithTrace(ctx context.Context, trace *RunTrace, listID int, meta MDBListMeta, hasMeta bool, colID string, isNewCollection, force bool) error {
	if colID == "" {
		return nil
	}
	a.mu.RLock()
	rulePtr := a.state.Rules[listID]
	if rulePtr == nil {
		a.mu.RUnlock()
		return nil
	}
	ruleCopy := *rulePtr
	if rulePtr.PosterCustom != nil {
		cpCfg := *rulePtr.PosterCustom
		ruleCopy.PosterCustom = &cpCfg
	}
	master := normalizePosterMasterSettings(a.state.PosterSettings)
	autoSyncLibrary := a.state.AutoSyncOnEvent == nil || *a.state.AutoSyncOnEvent
	a.mu.RUnlock()

	if !isPosterEnabledForRule(&ruleCopy, master) {
		if ruleCopy.PendingPosterPush {
			a.mu.Lock()
			if r := a.state.Rules[listID]; r != nil {
				r.PendingPosterPush = false
				a.markStateDirtyLocked()
			}
			a.mu.Unlock()
		}
		return nil
	}

	spec := a.preparePosterSpec(ctx, listID, &ruleCopy, meta, hasMeta, master, autoSyncLibrary, true)
	specHash := ComputePosterSpecHash(spec)

	if !force && !isNewCollection && !ruleCopy.PendingPosterPush && !ruleCopy.SiloPosterIsCollage && ruleCopy.LastPosterHash == specHash {
		return nil
	}

	jpgBytes, err := RenderPosterJPEG(spec)
	if err != nil {
		a.mu.Lock()
		if r := a.state.Rules[listID]; r != nil {
			r.PendingPosterPush = true
			a.markStateDirtyLocked()
		}
		a.mu.Unlock()
		a.writeLog("ERROR", "POSTER", fmt.Sprintf("Failed rendering Nexus poster for list #%d", listID), err.Error())
		return err
	}

	isCollage, _, upErr := a.UploadCollectionPoster(ctx, colID, jpgBytes)
	if upErr != nil {
		a.mu.Lock()
		if r := a.state.Rules[listID]; r != nil {
			r.PendingPosterPush = true
			a.markStateDirtyLocked()
		}
		a.mu.Unlock()
		a.writeLog("ERROR", "POSTER", fmt.Sprintf("Failed uploading Nexus poster to Silo collection %s (list #%d)", colID, listID), upErr.Error())
		return upErr
	}

	a.mu.Lock()
	if r := a.state.Rules[listID]; r != nil {
		r.LastPosterHash = specHash
		r.PendingPosterPush = false
		r.SiloPosterIsCollage = isCollage
		if spec.ResolvedArtworkURL != "" && r.PosterAutoArtworkURL == "" {
			r.PosterAutoArtworkURL = spec.ResolvedArtworkURL
		}
		a.markStateDirtyLocked()
	}
	a.cacheEpoch++
	a.mu.Unlock()

	a.writeLog("INFO", "POSTER", fmt.Sprintf("Uploaded Nexus poster to Silo collection %s (list #%d, title=%q)", colID, listID, spec.Text), "")
	if a.eventStore != nil {
		listTitle := spec.Text
		if hasMeta && strings.TrimSpace(meta.Name) != "" {
			listTitle = meta.Name
		}
		detBytes, _ := json.Marshal(map[string]any{"collection_id": colID, "poster_text": spec.Text, "hash": specHash})
		a.eventStore.RecordEvent(LedgerEvent{
			RunID:       trace.RunID(),
			Module:      "nexus_poster",
			Provider:    "silo",
			MediaType:   "mixed",
			Category:    "poster",
			Severity:    "info",
			ListID:      listID,
			ListName:    listTitle,
			Summary:     fmt.Sprintf("Generated & uploaded collection poster (%q)", spec.Text),
			DetailsJSON: string(detBytes),
			TimestampMs: time.Now().UTC().UnixMilli(),
		})
	}
	return nil
}

// RegenerateAllActivePosters renders and uploads posters for all active rules with a linked Silo collection.
func (a *App) RegenerateAllActivePosters(ctx context.Context, forceAll bool) error {
	trace := a.StartRunTrace("POSTER", "regenerate")
	a.ReconcileSiloCollections(ctx)

	a.mu.RLock()
	listMetaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, l := range a.state.CachedLists {
		listMetaMap[l.ID] = l
	}
	var targets []int
	for _, r := range a.state.Rules {
		if r != nil && r.Enabled && r.SiloCollectionID != "" {
			targets = append(targets, r.ListID)
		}
	}
	a.mu.RUnlock()
	sort.Ints(targets)
	trace.DebugVar("poster_targets", len(targets), "active collections eligible for poster check")

	var firstErr error
	failCount := 0
	for idx, listID := range targets {
		a.mu.RLock()
		r := a.state.Rules[listID]
		colID := ""
		if r != nil {
			colID = r.SiloCollectionID
		}
		a.mu.RUnlock()
		if colID == "" {
			continue
		}
		meta, hasMeta := listMetaMap[listID]
		a.setJobStatus(true, "posters", fmt.Sprintf("%d/%d", idx+1, len(targets)), "")
		if err := a.syncCollectionPosterIfNeededWithTrace(ctx, trace, listID, meta, hasMeta, colID, false, forceAll); err != nil {
			failCount++
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if failCount == 0 && len(targets) > 0 {
		nowStr := time.Now().UTC().Format(time.RFC3339)
		a.mu.Lock()
		a.state.LastFullSync = nowStr
		a.mu.Unlock()
		a.setRuntimeKVAsync("last_full_sync_at", nowStr)
	}
	_ = a.flushStateIfDirty()
	if a.eventStore != nil {
		sev := "info"
		if failCount > 0 {
			sev = "warn"
		}
		a.eventStore.RecordEvent(LedgerEvent{
			DedupeKey:   fmt.Sprintf("poster_bulk:%s", trace.RunID()),
			RunID:       trace.RunID(),
			Module:      "nexus_poster",
			Provider:    "silo",
			MediaType:   "mixed",
			Category:    "poster",
			Severity:    sev,
			Summary:     fmt.Sprintf("Bulk poster regeneration for %d collection(s) (failures=%d)", len(targets), failCount),
			TimestampMs: time.Now().UTC().UnixMilli(),
		})
	}
	trace.Finish(fmt.Sprintf("Completed poster update pass for %d active collection(s) (failures=%d)", len(targets), failCount), firstErr)
	if firstErr != nil {
		return fmt.Errorf("%d poster upload(s) failed: %w", failCount, firstErr)
	}
	return nil
}
