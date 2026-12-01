package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-hclog"
)

// App coordinates plugin state, background jobs, event debouncing, and Silo/MDBList syncing.
type App struct {
	mu                    sync.RWMutex
	logMu                 sync.Mutex
	eventMu               sync.Mutex
	jobMu                 sync.RWMutex
	syncRunMu             sync.Mutex
	backfillMu            sync.Mutex
	discoverMu            sync.RWMutex
	discoverPosterMu      sync.RWMutex
	artworkImgMu          sync.Mutex
	artworkImgCache       map[string][]byte
	tmdbTextlessMu        sync.RWMutex
	tmdbTextlessCache     map[string]tmdbTextlessEntry
	tmdbGenreMu           sync.RWMutex
	tmdbGenreCache        map[string]tmdbGenreCacheEntry
	tmdbGenreLoaded       bool
	tmdbTitlePostersMu    sync.RWMutex
	tmdbTitlePostersCache map[string]tmdbTitlePostersEntry
	startupPosterOnce     sync.Once
	statePath             string
	logPath               string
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
	cachedSched           SchedulerInfo
	metaSyncing           bool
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
}

// NewApp initializes plugin state, background job worker, and startup log entry.
func NewApp(logger hclog.Logger) *App {
	dir := resolveStateDir()
	app := &App{
		statePath:             filepath.Join(dir, "state.json"),
		logPath:               filepath.Join(dir, "sync.log"),
		httpCli:               &http.Client{Timeout: 12 * time.Second},
		siloCli:               &http.Client{Timeout: 10 * time.Second},
		logger:                logger,
		seenEvents:            make(map[string]time.Time),
		jobQueue:              make(chan JobRequest, 32),
		discoverPosterCache:   make(map[int][]string),
		discoverPosterEmptyAt: make(map[int]time.Time),
		artworkImgCache:       make(map[string][]byte),
		tmdbTextlessCache:     make(map[string]tmdbTextlessEntry),
		tmdbGenreCache:        make(map[string]tmdbGenreCacheEntry),
		tmdbTitlePostersCache: make(map[string]tmdbTitlePostersEntry),
		probedEmptyCount:      make(map[string]int),
		cacheEpoch:            1,
		state: PluginState{
			SiloBaseURL:     "http://127.0.0.1:8091",
			AutoSyncOnEvent: boolPtr(true),
			Rules:           make(map[int]*ListSyncRule),
		},
	}
	app.loadState()
	go app.runJobWorker()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		app.ValidateAllCredentials(ctx)
		cancel()
		if !app.areRequiredCredentialsValid() {
			app.writeLog("WARN", "CREDENTIALS", "Background sync paused until required MDBList and Silo credentials are valid", "")
			return
		}
		app.mu.RLock()
		shouldBackfill := app.state.MDBListAPIKey != "" && app.hasMissingPostersLocked()
		hasSilo := app.state.SiloAPIKey != ""
		app.mu.RUnlock()
		if shouldBackfill {
			go app.StartBackgroundPosterBackfill()
		}
		if hasSilo {
			app.scheduleStartupPosterReconcile()
		}
	}()

	app.writeLog("INFO", "SYSTEM", "Nexus plugin initialized", "version="+pluginVersion)
	return app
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
	a.setJobStatus(true, req.Kind, "", "")
	select {
	case a.jobQueue <- req:
	default:
	}
}

func (a *App) runJobWorker() {
	for req := range a.jobQueue {
	drainLoop:
		for {
			select {
			case next := <-a.jobQueue:
				if next.Kind == "sync" && next.SingleListID == 0 {
					req = next
				} else if next.Kind == "posters" && req.Kind == "posters" {
					if next.SingleListID != 0 {
						req.SingleListID = next.SingleListID
					}
				}
			default:
				break drainLoop
			}
		}

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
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
			if !a.areRequiredCredentialsValid() {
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
	if !a.isAutoSyncOnEventEnabled() {
		return
	}

	a.eventMu.Lock()
	defer a.eventMu.Unlock()

	now := time.Now()
	for id, ts := range a.seenEvents {
		if now.Sub(ts) > 10*time.Minute {
			delete(a.seenEvents, id)
		}
	}
	if eventID != "" {
		if _, dup := a.seenEvents[eventID]; dup {
			return
		}
		a.seenEvents[eventID] = now
	}

	if a.debounceStop != nil {
		close(a.debounceStop)
	}
	stopCh := make(chan struct{})
	a.debounceStop = stopCh

	go func() {
		select {
		case <-stopCh:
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
				a.writeLog("WARN", "EVENT", fmt.Sprintf("Paused event sync (%s): required credentials are not valid", eventName), "")
			}
			return
		}

		a.writeLog("INFO", "EVENT", fmt.Sprintf("Auto-sync triggered by Silo event (%s)", eventName), "debounce=15s")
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

		respRaw, _, err := a.siloRequest(ctx, method, path, payload, headers)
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
				_ = a.saveStateLocked()
			}
		}
		a.mu.Unlock()

		if fallbackUsed {
			action := "updated"
			if isCreate {
				action = "created"
			}
			a.writeLog("WARN", "COLLECTION", fmt.Sprintf("Collection title '%s' already existed in Silo; %s as '%s' (list #%d)", desiredTitle, action, candidateTitle, rule.ListID), "")
		} else if isCreate {
			a.writeLog("INFO", "COLLECTION", fmt.Sprintf("Created Silo collection '%s' (id=%s)", candidateTitle, colID), "")
		}

		return colID, candidateTitle, nil
	}

	return colID, desiredTitle, lastErr
}

// SyncAllEnabled reconciles collections, matches Silo catalog items, and writes collection diffs sequentially.
func (a *App) SyncAllEnabled(ctx context.Context, singleListID int, trigger string) error {
	if !a.areRequiredCredentialsValid() {
		if trigger == "scheduled" || trigger == "event" {
			a.writeLog("WARN", "SYNC", fmt.Sprintf("Paused %s sync: required credentials are not valid", trigger), "")
			return nil
		}
		return fmt.Errorf("required credentials (MDBList and Silo) are not valid")
	}
	if !a.syncRunMu.TryLock() {
		a.writeLog("INFO", "SYNC", fmt.Sprintf("Skipped %s sync because another sync is already running", trigger), "")
		return nil
	}
	defer a.syncRunMu.Unlock()

	if trigger == "scheduled" {
		a.setJobStatus(true, "sync", "Running scheduled sync...", "")
		defer a.setJobStatus(false, "sync", "", "")
	}

	start := time.Now()
	a.writeLog("INFO", "SYNC", fmt.Sprintf("Starting sync (trigger=%s, single_list=%d)", trigger, singleListID), "")

	byMgmtKey := a.ReconcileSiloCollections(ctx)

	a.mu.RLock()
	listMetaMap := make(map[int]MDBListMeta)
	for _, l := range a.state.CachedLists {
		listMetaMap[l.ID] = l
	}
	var rulesToRun []*ListSyncRule
	for _, r := range a.state.Rules {
		if singleListID != 0 && r.ListID != singleListID {
			continue
		}
		if singleListID != 0 || r.Enabled {
			cp := *r
			rulesToRun = append(rulesToRun, &cp)
		}
	}
	a.mu.RUnlock()

	if singleListID == 0 && len(rulesToRun) == 0 {
		a.mu.Lock()
		a.state.LastFullSync = time.Now().UTC().Format(time.RFC3339)
		a.state.LastSyncTrigger = trigger
		_ = a.saveStateLocked()
		a.mu.Unlock()
		a.writeLog("INFO", "SYNC", fmt.Sprintf("Completed sync of 0 list(s) in %s (no enabled rules)", time.Since(start).Round(time.Millisecond)), "")
		return nil
	}

	catalog, err := a.buildSiloCatalogIndex(ctx)
	if err != nil {
		a.writeLog("ERROR", "SYNC", "Failed to read Silo catalog", err.Error())
		return fmt.Errorf("failed to read Silo catalog: %w", err)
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

		category := "own"
		if hasMeta && meta.Category != "" {
			category = meta.Category
		} else {
			meta = MDBListMeta{ID: rule.ListID, Category: category}
		}

		items, posters, err := a.fetchMDBListItemsForMeta(ctx, meta, rule.MaxItems)
		if err != nil {
			a.writeLog("ERROR", "SYNC", fmt.Sprintf("Failed fetching items for list '%s' (#%d)", title, rule.ListID), err.Error())
			a.recordRuleStatus(rule.ListID, category, "", 0, 0, nil, "Error: "+err.Error())
			continue
		}

		allowedLibs := make(map[string]bool)
		for _, lid := range rule.LibraryIDs {
			allowedLibs[lid] = true
		}

		tmdbMovie := make(map[string]string)
		tmdbSeries := make(map[string]string)
		tvdbSeries := make(map[string]string)
		imdbAny := make(map[string]string)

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
			if ci.Type == "movie" && ci.TMDBID != "" {
				tmdbMovie[ci.TMDBID] = ci.ContentID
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
			if matchedID != "" && !seenContent[matchedID] {
				seenContent[matchedID] = true
				orderedContentIDs = append(orderedContentIDs, matchedID)
			}
		}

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
				_ = a.saveStateLocked()
			}
			a.mu.Unlock()
		}
		desiredDesc := customDesc
		if desiredDesc == "" {
			desiredDesc = listUpstreamDescription(meta, hasMeta)
		}

		if colID == "" {
			var createErr error
			colID, title, createErr = a.saveCollectionWithFallback(ctx, "", rule, title, desiredDesc, visibility, mgmtKey, primaryLib)
			if createErr != nil {
				a.writeLog("ERROR", "COLLECTION", fmt.Sprintf("Failed creating Silo collection '%s'", title), createErr.Error())
				a.recordRuleStatus(rule.ListID, category, "", len(orderedContentIDs), len(items), posters, "Create failed: "+createErr.Error())
				continue
			}
		} else {
			var patchErr error
			_, title, patchErr = a.saveCollectionWithFallback(ctx, colID, rule, title, desiredDesc, visibility, mgmtKey, primaryLib)
			if patchErr != nil {
				a.writeLog("WARN", "COLLECTION", fmt.Sprintf("Failed updating Silo collection %s (%s)", colID, title), patchErr.Error())
			}
		}

		addedCount, removedCount := 0, 0
		var allMemberIDs []string
		memberCursor := ""
		membersOK := true
		for {
			mq := url.Values{}
			mq.Set("limit", "200")
			if memberCursor != "" {
				mq.Set("cursor", memberCursor)
			}
			membersRaw, _, mErr := a.siloRequest(ctx, http.MethodGet, "/api/v2/admin/collections/"+colID+"/items?"+mq.Encode(), nil, nil)
			if mErr != nil {
				membersOK = false
				break
			}
			var members struct {
				Items []struct {
					MediaItemID string `json:"media_item_id"`
				} `json:"items"`
				Page struct {
					NextCursor string `json:"next_cursor"`
					HasMore    bool   `json:"has_more"`
				} `json:"page"`
			}
			_ = json.Unmarshal(membersRaw, &members)
			for _, m := range members.Items {
				allMemberIDs = append(allMemberIDs, m.MediaItemID)
			}
			if !members.Page.HasMore || members.Page.NextCursor == "" {
				break
			}
			memberCursor = members.Page.NextCursor
		}

		// Diff-check: skip item writes if membership and order already match.
		if membersOK && (!rule.PreserveOrder || sameOrderedIDs(allMemberIDs, orderedContentIDs)) && len(allMemberIDs) == len(orderedContentIDs) {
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
				if pErr := a.syncCollectionPosterIfNeeded(ctx, rule.ListID, meta, hasMeta, colID, isNewCollection, false); pErr != nil {
					posterStatus = "OK (poster warning: " + pErr.Error() + ")"
				}
				a.recordRuleStatus(rule.ListID, category, colID, len(orderedContentIDs), len(items), posters, posterStatus)
				a.writeLog("INFO", "SYNC", fmt.Sprintf("Synced '%s' (#%d): %d/%d matched in Silo (+0, -0)", title, rule.ListID, len(orderedContentIDs), len(items)), "")
				continue
			}
		}

		if membersOK {
			currentSet := make(map[string]bool, len(allMemberIDs))
			for _, mediaID := range allMemberIDs {
				currentSet[mediaID] = true
				if !seenContent[mediaID] {
					for attempt := 0; attempt < 4; attempt++ {
						_, code, delErr := a.siloRequest(ctx, http.MethodDelete, fmt.Sprintf("/api/v2/admin/collections/%s/items/%s", colID, mediaID), nil, map[string]string{
							"If-Match": "*",
						})
						if delErr == nil || code == http.StatusNotFound {
							removedCount++
							break
						}
						time.Sleep(time.Duration(attempt+1) * 120 * time.Millisecond)
					}
				}
			}

			for idx, cid := range orderedContentIDs {
				if !currentSet[cid] {
					pos := idx + 1
					for attempt := 0; attempt < 4; attempt++ {
						_, _, putErr := a.siloRequest(ctx, http.MethodPut, fmt.Sprintf("/api/v2/admin/collections/%s/items/%s", colID, cid), map[string]any{
							"position": pos,
						}, map[string]string{
							"If-Match": "*",
						})
						if putErr == nil {
							addedCount++
							break
						}
						time.Sleep(time.Duration(attempt+1) * 120 * time.Millisecond)
					}
				}
			}

			if rule.PreserveOrder && len(orderedContentIDs) > 1 {
				if len(orderedContentIDs) <= 200 {
					_, _, _ = a.siloRequest(ctx, http.MethodPut, fmt.Sprintf("/api/v2/admin/collections/%s/items/order", colID), map[string]any{
						"ordered_ids": orderedContentIDs,
					}, map[string]string{"If-Match": "*"})
				} else {
					a.writeLog("INFO", "SYNC", fmt.Sprintf("Skipped rank ordering for '%s' (#%d): %d matched items exceed Silo 200-item order limit", title, rule.ListID, len(orderedContentIDs)), "")
				}
			}
		}

		ruleSyncStatus := "OK"
		if pErr := a.syncCollectionPosterIfNeeded(ctx, rule.ListID, meta, hasMeta, colID, isNewCollection, false); pErr != nil {
			ruleSyncStatus = "OK (poster warning: " + pErr.Error() + ")"
		}
		a.recordRuleStatus(rule.ListID, category, colID, len(orderedContentIDs), len(items), posters, ruleSyncStatus)
		a.writeLog("INFO", "SYNC", fmt.Sprintf("Synced '%s' (#%d): %d/%d matched in Silo (+%d, -%d)", title, rule.ListID, len(orderedContentIDs), len(items), addedCount, removedCount), "")
	}

	a.mu.Lock()
	a.state.LastFullSync = time.Now().UTC().Format(time.RFC3339)
	a.state.LastSyncTrigger = trigger
	_ = a.saveStateLocked()
	a.mu.Unlock()

	a.writeLog("INFO", "SYNC", fmt.Sprintf("Completed sync of %d list(s) in %s", len(rulesToRun), time.Since(start).Round(time.Millisecond)), "")
	return nil
}

func (a *App) recordRuleStatus(listID int, category, colID string, matched int, total int, posters []string, status string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r, ok := a.state.Rules[listID]; ok {
		if colID != "" {
			r.SiloCollectionID = colID
			r.DeletedInSilo = false
		}
		r.LastMatchedCount = matched
		if total > 0 {
			r.LastTotalCount = total
		}
		r.LastSyncAt = time.Now().UTC().Format(time.RFC3339)
		r.LastStatus = status
	}
	for i := range a.state.CachedLists {
		cl := &a.state.CachedLists[i]
		if cl.ID == listID && (category == "" || cl.Category == category) {
			if len(posters) > 0 {
				cl.PreviewPosters = posters
			}
			if listID == WatchlistListID && total > 0 {
				cl.Items = total
			}
		}
	}
	_ = a.saveStateLocked()
}

func (a *App) scheduleStartupPosterReconcile() {
	a.startupPosterOnce.Do(func() {
		go func() {
			time.Sleep(1800 * time.Millisecond)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			a.refreshHostCache()
			a.ReconcileSiloCollections(ctx)
			cancel()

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
				_ = a.saveStateLocked()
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
			_ = a.saveStateLocked()
		}
		a.mu.Unlock()
		a.writeLog("ERROR", "COLLECTION", fmt.Sprintf("Failed rendering Nexus poster for list #%d", listID), err.Error())
		return err
	}

	isCollage, _, upErr := a.UploadCollectionPoster(ctx, colID, jpgBytes)
	if upErr != nil {
		a.mu.Lock()
		if r := a.state.Rules[listID]; r != nil {
			r.PendingPosterPush = true
			_ = a.saveStateLocked()
		}
		a.mu.Unlock()
		a.writeLog("ERROR", "COLLECTION", fmt.Sprintf("Failed uploading Nexus poster to Silo collection %s (list #%d)", colID, listID), upErr.Error())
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
		_ = a.saveStateLocked()
	}
	a.cacheEpoch++
	a.mu.Unlock()

	a.writeLog("INFO", "COLLECTION", fmt.Sprintf("Uploaded Nexus poster to Silo collection %s (list #%d, title=%q)", colID, listID, spec.Text), "")
	return nil
}

// RegenerateAllActivePosters renders and uploads posters for all active rules with a linked Silo collection.
func (a *App) RegenerateAllActivePosters(ctx context.Context, forceAll bool) error {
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
		if err := a.syncCollectionPosterIfNeeded(ctx, listID, meta, hasMeta, colID, false, forceAll); err != nil {
			failCount++
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if failCount == 0 && len(targets) > 0 {
		a.mu.Lock()
		a.state.LastFullSync = time.Now().UTC().Format(time.RFC3339)
		_ = a.saveStateLocked()
		a.mu.Unlock()
	}
	a.writeLog("INFO", "COLLECTION", fmt.Sprintf("Completed poster update pass for %d active collection(s) (failures=%d)", len(targets), failCount), "")
	if firstErr != nil {
		return fmt.Errorf("%d poster upload(s) failed: %w", failCount, firstErr)
	}
	return nil
}
