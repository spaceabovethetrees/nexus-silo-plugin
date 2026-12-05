package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func isAutomateOrderActiveStatus(st string) bool {
	switch strings.ToLower(strings.TrimSpace(st)) {
	case AutomateOrderStatusOrdered, AutomateOrderStatusSearching, AutomateOrderStatusDownloading, AutomateOrderStatusImporting, AutomateOrderStatusIndexing:
		return true
	default:
		return false
	}
}

func isAutomateOrderCompleteStatus(st string) bool {
	switch strings.ToLower(strings.TrimSpace(st)) {
	case AutomateOrderStatusComplete, AutomateOrderStatusCompleteUnmatched:
		return true
	default:
		return false
	}
}

func automateOrderBannerPriority(status string) int {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case AutomateOrderStatusDownloading:
		return 6
	case AutomateOrderStatusImporting:
		return 5
	case AutomateOrderStatusIndexing:
		return 4
	case AutomateOrderStatusSearching, AutomateOrderStatusOrdered:
		return 3
	case AutomateOrderStatusPendingDelete:
		return 2
	case AutomateOrderStatusComplete, AutomateOrderStatusCompleteUnmatched:
		return 1
	default:
		return 0
	}
}

func selectPriorityBannerOrder(orders []AutomateOrderRecord) *AutomateOrderRecord {
	if len(orders) == 0 {
		return nil
	}
	bestIdx := -1
	bestPrio := -1
	for i := range orders {
		ord := &orders[i]
		prio := automateOrderBannerPriority(ord.Status)
		if prio > bestPrio {
			bestPrio = prio
			bestIdx = i
			continue
		}
		if prio == bestPrio && bestIdx >= 0 {
			best := &orders[bestIdx]
			if prio == 6 { // downloading: pick highest progress_pct
				if ord.ProgressPct > best.ProgressPct {
					bestIdx = i
				}
			} else if prio == 2 { // pending_delete: pick soonest delete_eligible_at
				tA, okA := parseFlexTime(ord.DeleteEligibleAt)
				tB, okB := parseFlexTime(best.DeleteEligibleAt)
				if okA && (!okB || tA.Before(tB)) {
					bestIdx = i
				}
			} else { // prefer newer updated_at
				if ord.UpdatedAt > best.UpdatedAt {
					bestIdx = i
				}
			}
		}
	}
	if bestIdx < 0 {
		return nil
	}
	cp := orders[bestIdx]
	return &cp
}


// triggerAutomateFillUp immediately searches and orders replacement titles when active orders
// become unavailable or fail, until the list reaches its daily target or exhausts eligible candidates.
func (a *App) triggerAutomateFillUp(ctx context.Context, listID int, cycleID string, failedTMDBID int) {
	a.fillUpMu.Lock()
	defer a.fillUpMu.Unlock()

	now := a.nowUTC()
	if a.isInQuietHours(now) {
		return
	}
	if fs := a.EvaluateAndApplyFailSafe(ctx, "fillup"); fs.Active {
		a.writeLog("WARN", "AUTOMATE", fmt.Sprintf("Fill-up skipped for list #%d — %s", listID, fs.Reason), "")
		return
	}
	a.mu.Lock()
	rule := a.state.Rules[listID]
	if rule == nil || !rule.AutomateEnabled || !rule.AutomateConfigured {
		a.mu.Unlock()
		return
	}
	listTitle := fmt.Sprintf("List #%d", listID)
	metaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		metaMap[cl.ID] = cl
	}
	if resolvedName, _, _ := resolveAutomateRuleTitle(rule, metaMap); strings.TrimSpace(resolvedName) != "" {
		listTitle = resolvedName
	}
	dailyLimit := normalizeListDailyLimit(rule.AutomateDailyLimit)
	usedCount := a.CountEffectiveOrdersLocked(listID, now)
	needed := dailyLimit - usedCount
	if needed <= 0 {
		a.mu.Unlock()
		return
	}
	maxRep := dailyLimit * 3
	if maxRep < MaxAutomateReplacementsPerCycle {
		maxRep = MaxAutomateReplacementsPerCycle
	}
	if a.state.AutomatePacer.ActiveCycleReplacements == nil {
		a.state.AutomatePacer.ActiveCycleReplacements = make(map[string]int)
	}
	repKey := strconv.Itoa(listID)
	usedRep := a.state.AutomatePacer.ActiveCycleReplacements[repKey]
	if usedRep >= maxRep {
		a.mu.Unlock()
		a.writeLog("WARN", "AUTOMATE", fmt.Sprintf("Replacement fill-up cap reached for list #%d (%d/%d)", listID, usedRep, maxRep), "")
		return
	}
	a.state.AutomatePacer.ActiveCycleReplacements[repKey] = usedRep + needed
	a.mu.Unlock()
	if a.eventStore != nil {
		a.eventStore.RecordEvent(LedgerEvent{
			DedupeKey:   fmt.Sprintf("fillup:%s:%d:%d", cycleID, listID, failedTMDBID),
			RunID:       cycleID,
			Module:      "nexus_automate",
			Provider:    "radarr",
			MediaType:   "movie",
			Category:    "fillup",
			Severity:    "info",
			ListID:      listID,
			ListName:    listTitle,
			TMDBID:      failedTMDBID,
			Summary:     fmt.Sprintf("Triggered replacement fill-up for %s (slot count=%d)", listTitle, needed),
			TimestampMs: now.UTC().UnixMilli(),
		})
	}

	_, _ = a.runAutomateSingleList(ctx, listID, "fillup", cycleID, needed, usedRep+2, failedTMDBID)
}

// --- Lightweight Active-Order Lifecycle Monitor & Beta Tagged Cleanup ---

func (a *App) hasActiveAutomateOrdersLocked() bool {
	for _, ord := range a.state.AutomateOrders {
		if isAutomateOrderActiveStatus(ord.Status) {
			return true
		}
	}
	return false
}

func (a *App) hasActiveAutomateOrders() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.hasActiveAutomateOrdersLocked()
}

func (a *App) wakeOrderMonitor() {
	if a.orderMonWakeCh == nil {
		return
	}
	select {
	case a.orderMonWakeCh <- struct{}{}:
	default:
	}
}

// StartAutomateOrderMonitor starts the background active-order poller once.
// It polls every 12 seconds ONLY while at least one order is active (zero overhead when idle).
func (a *App) StartAutomateOrderMonitor() {
	a.ensureLifecycleInit()
	a.orderMonStartOnce.Do(func() {
		if a.orderMonWakeCh == nil {
			a.orderMonWakeCh = make(chan struct{}, 1)
		}
		if a.orderMonStopCh == nil {
			a.orderMonStopCh = make(chan struct{})
		}
		if a.orderPollInterval <= 0 {
			a.orderPollInterval = 12 * time.Second
		}
		a.bgWG.Add(1)
		go a.runOrderMonitorLoop(a.orderMonStopCh)
	})
}

func (a *App) runOrderMonitorLoop(stopCh <-chan struct{}) {
	defer a.bgWG.Done()
	rootCtx := a.rootContext()
	for {
		if !a.hasActiveAutomateOrders() {
			select {
			case <-stopCh:
				return
			case <-rootCtx.Done():
				return
			case <-a.orderMonWakeCh:
			}
		}

		interval := a.orderPollInterval
		if interval <= 0 {
			interval = 12 * time.Second
		}
		ticker := time.NewTicker(interval)
	activeLoop:
		for a.hasActiveAutomateOrders() {
			select {
			case <-stopCh:
				ticker.Stop()
				return
			case <-rootCtx.Done():
				ticker.Stop()
				return
			case <-a.orderMonWakeCh:
				ctx, cancel := context.WithTimeout(rootCtx, 30*time.Second)
				_ = a.pollActiveAutomateOrders(ctx, a.nowUTC())
				cancel()
				if !a.hasActiveAutomateOrders() {
					break activeLoop
				}
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(rootCtx, 30*time.Second)
				_ = a.pollActiveAutomateOrders(ctx, a.nowUTC())
				cancel()
				if !a.hasActiveAutomateOrders() {
					break activeLoop
				}
			}
		}
		ticker.Stop()
	}
}

// NexusArrTags maps resolved Radarr/Sonarr tag IDs for Nexus ownership isolation.
type NexusArrTags struct {
	ByID       map[int]string
	AutomateID int // nexus-automate
	TalkID     int // nexus-talk
}

func (t NexusArrTags) TagIDForOwner(ownerTag string) int {
	if strings.EqualFold(strings.TrimSpace(ownerTag), NexusTalkTagLabel) {
		return t.TalkID
	}
	return t.AutomateID
}

func (t NexusArrTags) AllowedTagIDs() []int {
	var out []int
	if t.AutomateID > 0 {
		out = append(out, t.AutomateID)
	}
	if t.TalkID > 0 {
		out = append(out, t.TalkID)
	}
	return out
}

func (t NexusArrTags) MatchesOwner(tags []int, ownerTag string) bool {
	want := t.TagIDForOwner(ownerTag)
	return want > 0 && hasArrTag(tags, want)
}

func (t NexusArrTags) HasAnyManagedTag(tags []int) (bool, string) {
	// Nexus Talk always takes precedence when a title carries both nexus-talk and nexus-automate tags
	// so user-requested titles are never subject to autonomous Watched Cleanup or Auto-expire deletions.
	if t.TalkID > 0 && hasArrTag(tags, t.TalkID) {
		return true, NexusTalkTagLabel
	}
	if t.AutomateID > 0 && hasArrTag(tags, t.AutomateID) {
		return true, AutomateTagLabel
	}
	return false, ""
}

func (a *App) fetchRadarrTagsMap(ctx context.Context, trace *RunTrace, cfg ArrServerConfig) (NexusArrTags, error) {
	var tags []arrTagRecord
	res := NexusArrTags{}
	if err := a.arrGetJSON(ctx, trace, "Radarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/tag", &tags); err != nil {
		return res, err
	}
	res.ByID = make(map[int]string, len(tags))
	for _, tg := range tags {
		res.ByID[tg.ID] = tg.Label
		lbl := strings.TrimSpace(tg.Label)
		if strings.EqualFold(lbl, AutomateTagLabel) {
			res.AutomateID = tg.ID
		} else if strings.EqualFold(lbl, NexusTalkTagLabel) {
			res.TalkID = tg.ID
		}
	}
	return res, nil
}

func (a *App) fetchRadarrMoviesAll(ctx context.Context, trace *RunTrace, cfg ArrServerConfig) ([]radarrMovieRecord, error) {
	var records []radarrMovieRecord
	if err := a.arrGetJSON(ctx, trace, "Radarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/movie", &records); err != nil {
		return nil, err
	}
	return records, nil
}

func (a *App) fetchRadarrQueue(ctx context.Context, trace *RunTrace, cfg ArrServerConfig) ([]radarrQueueRecord, error) {
	raw, err := a.arrRequestJSON(ctx, trace, http.MethodGet, "Radarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/queue?includeUnknownMovieItems=true&pageSize=200", nil, nil)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []radarrQueueRecord
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var page struct {
		Records []radarrQueueRecord `json:"records"`
	}
	if err := json.Unmarshal(trimmed, &page); err != nil {
		return nil, err
	}
	return page.Records, nil
}

func (a *App) fetchRadarrCommands(ctx context.Context, trace *RunTrace, cfg ArrServerConfig) ([]radarrCommandRecord, error) {
	var cmds []radarrCommandRecord
	if err := a.arrGetJSON(ctx, trace, "Radarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/command", &cmds); err != nil {
		return nil, err
	}
	return cmds, nil
}

func (a *App) fetchRadarrMovieHistory(ctx context.Context, trace *RunTrace, cfg ArrServerConfig, radarrMovieID int) ([]radarrHistoryRecord, error) {
	endpoint := fmt.Sprintf("/api/v3/history/movie?movieId=%d", radarrMovieID)
	var hist []radarrHistoryRecord
	if err := a.arrGetJSON(ctx, trace, "Radarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, endpoint, &hist); err != nil {
		return nil, err
	}
	return hist, nil
}

func commandTargetsRadarrMovie(cmd radarrCommandRecord, radarrMovieID int) bool {
	if cmd.Body.MovieID == radarrMovieID {
		return true
	}
	for _, id := range cmd.Body.MovieIDs {
		if id == radarrMovieID {
			return true
		}
	}
	return false
}

func radarrSearchCommandState(cmds []radarrCommandRecord, radarrMovieID int) (active bool, completed bool) {
	if radarrMovieID <= 0 {
		return false, false
	}
	for _, cmd := range cmds {
		name := strings.TrimSpace(cmd.Name)
		if name != "" && !strings.EqualFold(name, "MoviesSearch") {
			continue
		}
		if !commandTargetsRadarrMovie(cmd, radarrMovieID) {
			continue
		}
		st := strings.ToLower(strings.TrimSpace(cmd.Status))
		if st == "queued" || st == "started" {
			active = true
		} else if st == "completed" || st == "failed" {
			completed = true
		}
	}
	return active, completed
}

func isRadarrMovieCommandActive(cmds []radarrCommandRecord, radarrMovieID int) bool {
	active, _ := radarrSearchCommandState(cmds, radarrMovieID)
	return active
}

func inspectRadarrHistory(hist []radarrHistoryRecord) (hasGrabbed bool, hasFailed bool, latestEventType string) {
	var latestTS time.Time
	for _, h := range hist {
		ev := strings.ToLower(strings.TrimSpace(h.EventType))
		if ev == "grabbed" {
			hasGrabbed = true
		}
		if ev == "downloadfailed" || ev == "downloadignored" {
			hasFailed = true
		}
		if ts, ok := parseFlexTime(h.Date); ok {
			if latestTS.IsZero() || ts.After(latestTS) {
				latestTS = ts
				latestEventType = ev
			}
		} else if latestEventType == "" {
			latestEventType = ev
		}
	}
	return hasGrabbed, hasFailed, latestEventType
}

func (a *App) syncSingleList(ctx context.Context, listID int, trigger string) {
	if listID == 0 {
		return
	}
	a.mu.RLock()
	rule := a.state.Rules[listID]
	shouldSync := (rule != nil && (rule.Enabled || rule.SiloCollectionID != "")) ||
		(listID == NexusTalkListID && (a.isTelegramConfiguredLocked() || len(a.state.NexusTalk.Items) > 0))
	a.mu.RUnlock()
	if !shouldSync {
		return
	}
	_ = a.SyncAllEnabled(ctx, listID, trigger)
}

func (a *App) setTMDBCooldownLocked(tmdbID int, now time.Time, dur time.Duration) {
	if tmdbID <= 0 || dur <= 0 {
		return
	}
	if a.state.AutomateUnavailableCooldowns == nil {
		a.state.AutomateUnavailableCooldowns = make(map[int]string)
	}
	a.state.AutomateUnavailableCooldowns[tmdbID] = now.UTC().Add(dur).Format(time.RFC3339)
}

type automateFillUpRequest struct {
	ListID       int
	CycleID      string
	FailedTMDBID int
}

type automateHistoryPending struct {
	Kind   string
	ListID int
	Title  string
	Year   int
	TMDBID int
	Detail string
}

func (a *App) pollActiveAutomateOrders(ctx context.Context, now time.Time) error {
	a.orderPollMu.Lock()
	defer a.orderPollMu.Unlock()

	a.mu.RLock()
	hasActive := a.hasActiveAutomateOrdersLocked()
	radarrCfg := a.state.Radarr
	sabCfg := a.state.SABnzbd
	threeTierOn := sabCfg.IsThreeTierPriorityEnabled()
	hasSiloKey := strings.TrimSpace(a.state.SiloAPIKey) != ""
	a.mu.RUnlock()
	if !hasActive {
		return nil
	}
	failSafe := a.EvaluateAndApplyFailSafe(ctx, "order_monitor")
	if !radarrCfg.Enabled || NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" {
		return nil
	}
	if rem, cd := a.serviceCooldownRemaining("radarr"); cd {
		a.writeLog("DEBUG", "AUTOMATE", fmt.Sprintf("Order monitor deferred — Radarr cooldown active (%ds remaining)", int(rem.Seconds())), "")
		return nil
	}

	trace := a.StartBufferedRunTrace("AUTOMATE", "order_monitor")

	tagsInfo, tagErr := a.fetchRadarrTagsMap(ctx, trace, radarrCfg)
	if tagErr != nil {
		trace.Warn("Order monitor failed fetching Radarr tags (aborting delete/unavailable checks this poll)", tagErr.Error())
	}
	movies, movErr := a.fetchRadarrMoviesAll(ctx, trace, radarrCfg)
	if movErr != nil {
		trace.Finish("Order monitor failed fetching Radarr movies", movErr)
		return movErr
	}
	byRadarrID := make(map[int]radarrMovieRecord, len(movies))
	byTMDBID := make(map[int]radarrMovieRecord, len(movies))
	for _, m := range movies {
		byRadarrID[m.ID] = m
		if m.TMDBID > 0 {
			byTMDBID[m.TMDBID] = m
		}
	}

	queueItems, qErr := a.fetchRadarrQueue(ctx, trace, radarrCfg)
	if qErr != nil {
		trace.Warn("Order monitor failed fetching Radarr queue", qErr.Error())
	}
	queueByMovieID := make(map[int]radarrQueueRecord, len(queueItems))
	for _, qi := range queueItems {
		if qi.MovieID > 0 {
			queueByMovieID[qi.MovieID] = qi
		}
	}

	cmds, cmdErr := a.fetchRadarrCommands(ctx, trace, radarrCfg)
	if cmdErr != nil {
		trace.Warn("Order monitor failed fetching Radarr commands", cmdErr.Error())
	}

	sabQueueByNzo := make(map[string]SABnzbdQueueSlot)
	sabHistByNzo := make(map[string]SABnzbdHistorySlot)
	if sabCfg.Enabled && NormalizeSABnzbdURL(sabCfg.URL) != "" && strings.TrimSpace(sabCfg.APIKey) != "" {
		if sQueue, sHist, sabErr := a.FetchSABnzbdQueueAndHistory(ctx, sabCfg); sabErr == nil {
			for _, slot := range sQueue {
				if key := strings.ToLower(strings.TrimSpace(slot.NzoID)); key != "" {
					sabQueueByNzo[key] = slot
				}
			}
			for _, hslot := range sHist {
				if key := strings.ToLower(strings.TrimSpace(hslot.NzoID)); key != "" {
					sabHistByNzo[key] = hslot
				}
			}
		} else {
			trace.Warn("Order monitor failed fetching SABnzbd queue/history", sabErr.Error())
		}
	}

	a.mu.RLock()
	ordersSnapshot := append([]AutomateOrderRecord(nil), a.state.AutomateOrders...)
	watchedCfg := normalizeAutomateWatchedSettings(a.state.AutomateWatched)
	profiles := append([]SiloProfileRef(nil), a.cachedSiloProfiles...)
	currentPacerListID := a.state.AutomatePacer.CurrentListID
	prevActiveEstRemaining := a.state.AutomatePacer.ActiveEstimatedRemainingSec
	pacerFallbackPerTitle := a.blendedSecondsPerTitleLocked(currentPacerListID)
	timingArchSnap := a.state.AutomateTimingArchive
	listNames := make(map[int]string, len(a.state.Rules))
	unmonitorLists := make(map[int]bool, len(a.state.Rules))
	metaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		metaMap[cl.ID] = cl
	}
	for lid, r := range a.state.Rules {
		if r != nil {
			n, _, _ := resolveAutomateRuleTitle(r, metaMap)
			listNames[lid] = n
			unmonitorLists[lid] = isAutomateUnmonitorCompleted(r)
		}
	}
	a.mu.RUnlock()

	needsSiloLookup := false
	for _, ord := range ordersSnapshot {
		if !isAutomateOrderActiveStatus(ord.Status) {
			continue
		}
		if hasSiloKey {
			needsSiloLookup = true
			break
		}
	}

	siloLookup := siloMovieCatalogLookup{
		ByTMDB:      map[int]string{},
		ByIMDB:      map[string]string{},
		ByTitleYear: map[string]siloCatalogItem{},
	}
	if needsSiloLookup {
		loadedLookup, siloErr := a.buildSiloMovieCatalogLookupFresh(ctx, trace)
		if siloErr != nil {
			trace.Warn("Order monitor failed indexing Silo catalog", siloErr.Error())
		} else {
			siloLookup = loadedLookup
		}
	}

	changed := false
	completedListsMap := make(map[int]bool)
	fillUpRequests := make(map[int]automateFillUpRequest)
	var historyEvents []automateHistoryPending
	var ledgerEvents []LedgerEvent
	var outcomeUpdates []struct {
		listID  int
		tmdbID  int
		cycleID string
		outcome string
	}
	var quarantineUpdates []struct {
		listID      int
		title       string
		year        int
		tmdbID      int
		reason      string
		releaseDate string
	}
	var quarantineClears []int

	const (
		searchHardTimeout      = 90 * time.Second
		postSearchSettleWait   = 10 * time.Second
		regrabGraceWait        = 60 * time.Second
		stallTimeout           = 45 * time.Minute
		importTimeout          = 20 * time.Minute
		siloUnmatchedGraceWait = 15 * time.Second
		siloScanFallbackWait   = 45 * time.Second
		siloIndexingTimeout    = 5 * time.Minute
		maxSearchRetries       = 2
		maxBlocklistRetries    = 2
	)

	nowStr := now.UTC().Format(time.RFC3339)
	profilesLoaded := len(profiles) > 0
	var deliveredOrders []AutomateOrderRecord
	var tgNotifyQueue []struct {
		ord  AutomateOrderRecord
		kind string
		arg  string
	}

	finalizeDeliveredOrder := func(ord *AutomateOrderRecord, ci siloCatalogItem, isUnmatched bool, radMov *radarrMovieRecord, note string) {
		label := formatMovieTitleYear(ord.Title, ord.Year)
		ord.SiloContentID = ci.ContentID
		ord.ProgressPct = 100
		ord.TimeLeft = ""
		ord.DeliveredAt = nowStr
		ord.CompletedAt = nowStr
		ord.UpdatedAt = nowStr
		if radMov != nil {
			if radMov.SizeOnDisk > 0 && ord.SizeBytes == 0 {
				ord.SizeBytes = radMov.SizeOnDisk
			}
			if radMov.MovieFile != nil {
				if radMov.MovieFile.Size > 0 && ord.SizeBytes == 0 {
					ord.SizeBytes = radMov.MovieFile.Size
				}
				if radMov.MovieFile.Quality != nil && strings.TrimSpace(radMov.MovieFile.Quality.Quality.Name) != "" {
					ord.QualityName = strings.TrimSpace(radMov.MovieFile.Quality.Quality.Name)
				}
				if tier := classifyQualityTier(ord.QualityName, radMov.MovieFile.RelativePath, ord.SizeBytes); tier != "" {
					ord.QualityTier = tier
				}
			} else if ord.QualityTier == "" && ord.SizeBytes > 0 {
				if tier := classifyQualityTier(ord.QualityName, "", ord.SizeBytes); tier != "" {
					ord.QualityTier = tier
				}
			}
		}
		if hasSiloKey {
			if !profilesLoaded {
				profilesLoaded = true
				if fetched, pErr := a.FetchAllSiloProfiles(ctx, trace); pErr == nil {
					profiles = fetched
				}
			}
			a.snapshotOrderDeliveryBaseline(ctx, trace, ord, watchedCfg, profiles)
		}
		changed = true
		completedListsMap[ord.ListID] = true
		if ord.TMDBID > 0 {
			quarantineClears = append(quarantineClears, ord.TMDBID)
		}
		a.mu.Lock()
		a.recordAutomateStatEventLocked(now, ord.ListID, AutomateStatCounters{DeliveredCount: 1})
		a.mu.Unlock()
		deliveredOrders = append(deliveredOrders, *ord)
		durText := ""
		if ordAt, okOrd := parseFlexTime(ord.OrderedAt); okOrd {
			if sec := now.UTC().Sub(ordAt.UTC()).Seconds(); sec > 0 {
				durText = formatCompactDurationSeconds(sec)
			}
		}
		if isUnmatched {
			ord.Status = AutomateOrderStatusCompleteUnmatched
			ord.StatusDetail = fmt.Sprintf("%s indexed in Silo (unmatched local file)", label)
			outcomeUpdates = append(outcomeUpdates, struct {
				listID  int
				tmdbID  int
				cycleID string
				outcome string
			}{ord.ListID, ord.TMDBID, ord.CycleID, AutomateOrderStatusCompleteUnmatched})
			unmatchedHist := "Indexed in Silo (unmatched local file)"
			if durText != "" {
				unmatchedHist += " · completed in " + durText
			}
			historyEvents = append(historyEvents, automateHistoryPending{"completed_unmatched", ord.ListID, ord.Title, ord.Year, ord.TMDBID, unmatchedHist})
			trace.Warn(fmt.Sprintf("Order complete (unmatched in Silo): %s (list #%d, content_id=%s)", label, ord.ListID, ci.ContentID), note)
		} else {
			ord.Status = AutomateOrderStatusComplete
			ord.StatusDetail = fmt.Sprintf("%s is ready in Silo", label)
			outcomeUpdates = append(outcomeUpdates, struct {
				listID  int
				tmdbID  int
				cycleID string
				outcome string
			}{ord.ListID, ord.TMDBID, ord.CycleID, AutomateOrderStatusComplete})
			compHist := note
			if durText != "" {
				compHist = fmt.Sprintf("%s (completed in %s)", note, durText)
			}
			historyEvents = append(historyEvents, automateHistoryPending{"completed", ord.ListID, ord.Title, ord.Year, ord.TMDBID, compHist})
			trace.Step(fmt.Sprintf("Order complete: %s (list #%d, tmdb=%d)", label, ord.ListID, ord.TMDBID), note)
		}
		tgNotifyQueue = append(tgNotifyQueue, struct {
			ord  AutomateOrderRecord
			kind string
			arg  string
		}{*ord, "delivered", "skip_sync"})
	}

	markRemovedFromRadarr := func(ord *AutomateOrderRecord, radMov radarrMovieRecord, isUnavailable bool, reason string) bool {
		if tagErr != nil {
			return false
		}
		expectedOwner := ownerTagForOrder(*ord)
		targetStatus := AutomateOrderStatusFailed
		histKind := "failed"
		qReason := AutomateQuarantineReasonImportFailed
		msg := fmt.Sprintf("%s failed (%s) — removed from Radarr", formatMovieTitleYear(ord.Title, ord.Year), reason)
		if isUnavailable {
			targetStatus = AutomateOrderStatusUnavailable
			histKind = "unavailable"
			qReason = AutomateQuarantineReasonNotFound
			msg = fmt.Sprintf("Title %s was not available — removed from Radarr", formatMovieTitleYear(ord.Title, ord.Year))
		}
		if !tagsInfo.MatchesOwner(radMov.Tags, expectedOwner) {
			ord.Status = targetStatus
			ord.StatusDetail = fmt.Sprintf("Title %s (%s; kept in Radarr: missing %s tag)", formatMovieTitleYear(ord.Title, ord.Year), reason, expectedOwner)
			ord.FailureReason = reason
			ord.CompletedAt = nowStr
			ord.UpdatedAt = nowStr
			changed = true
			outcomeUpdates = append(outcomeUpdates, struct {
				listID  int
				tmdbID  int
				cycleID string
				outcome string
			}{ord.ListID, ord.TMDBID, ord.CycleID, targetStatus})
			historyEvents = append(historyEvents, automateHistoryPending{histKind, ord.ListID, ord.Title, ord.Year, ord.TMDBID, ord.StatusDetail})
			trace.Warn(ord.StatusDetail, fmt.Sprintf("radarrMovieId=%d", radMov.ID))
			return true
		}

		delQueueCount := a.removeRadarrQueueItemsForMovie(ctx, trace, radarrCfg, queueItems, radMov.ID, true)
		delEndpoint := fmt.Sprintf("/api/v3/movie/%d?deleteFiles=true", radMov.ID)
		if delErr := a.arrDelete(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, delEndpoint); delErr != nil {
			trace.Error(fmt.Sprintf("Failed removing %s from Radarr", formatMovieTitleYear(ord.Title, ord.Year)), delErr.Error())
			return false
		}
		histMsg := fmt.Sprintf("Failed (%s) — removed from Radarr", reason)
		if delQueueCount > 0 {
			histMsg = fmt.Sprintf("Failed (%s) — purged from queue & Radarr", reason)
		}
		if isUnavailable {
			histMsg = "Not available — removed from Radarr"
		}

		ord.Status = targetStatus
		ord.StatusDetail = msg
		ord.FailureReason = reason
		ord.ProgressPct = 0
		ord.TimeLeft = ""
		ord.CompletedAt = nowStr
		ord.UpdatedAt = nowStr
		changed = true
		quarantineUpdates = append(quarantineUpdates, struct {
			listID      int
			title       string
			year        int
			tmdbID      int
			reason      string
			releaseDate string
		}{ord.ListID, ord.Title, ord.Year, ord.TMDBID, qReason, ord.ReleaseDate})
		outcomeUpdates = append(outcomeUpdates, struct {
			listID  int
			tmdbID  int
			cycleID string
			outcome string
		}{ord.ListID, ord.TMDBID, ord.CycleID, targetStatus})
		historyEvents = append(historyEvents, automateHistoryPending{histKind, ord.ListID, ord.Title, ord.Year, ord.TMDBID, histMsg})
		if a.eventStore != nil {
			cat := targetStatus
			if cat != AutomateOrderStatusUnavailable {
				cat = AutomateOrderStatusFailed
			}
			mod := "nexus_automate"
			ln := listNames[ord.ListID]
			if expectedOwner == NexusTalkTagLabel {
				mod = "nexus_talk"
				ln = "Nexus Talk"
			}
			ledgerEvents = append(ledgerEvents, LedgerEvent{
				DedupeKey:   fmt.Sprintf("terminal:%s:%s", ord.ID, cat),
				RunID:       ord.CycleID,
				OrderID:     ord.ID,
				Module:      mod,
				Provider:    "radarr",
				MediaType:   "movie",
				Category:    cat,
				Severity:    "warn",
				ListID:      ord.ListID,
				ListName:    ln,
				TMDBID:      ord.TMDBID,
				Title:       ord.Title,
				Year:        ord.Year,
				Summary:     msg,
				TimestampMs: now.UTC().UnixMilli(),
			})
		}
		if _, exists := fillUpRequests[ord.ListID]; !exists && expectedOwner == AutomateTagLabel {
			fillUpRequests[ord.ListID] = automateFillUpRequest{ListID: ord.ListID, CycleID: ord.CycleID, FailedTMDBID: ord.TMDBID}
		}
		trace.Warn(msg, fmt.Sprintf("list=#%d tmdb=%d radarrMovieId=%d owner=%s", ord.ListID, ord.TMDBID, radMov.ID, expectedOwner))
		tgKind := "failed"
		if isUnavailable {
			tgKind = "unavailable"
		}
		tgNotifyQueue = append(tgNotifyQueue, struct {
			ord  AutomateOrderRecord
			kind string
			arg  string
		}{*ord, tgKind, reason})
		return true
	}

	seenActiveMedia := make(map[string]bool, len(ordersSnapshot))
	for i := range ordersSnapshot {
		ord := &ordersSnapshot[i]
		if !isAutomateOrderActiveStatus(ord.Status) {
			continue
		}
		// Keep a single active record per media identity in case of legacy duplicate records.
		mediaKey := ""
		if ord.TMDBID > 0 {
			mediaKey = fmt.Sprintf("movie:%d", ord.TMDBID)
		} else if ord.TVDBID > 0 {
			mediaKey = fmt.Sprintf("series:%d:%d:%d", ord.TVDBID, ord.SeasonNumber, ord.EpisodeNumber)
		}
		if mediaKey != "" {
			if seenActiveMedia[mediaKey] {
				ord.Status = AutomateOrderStatusReplaced
				ord.StatusDetail = "Deduplicated duplicate active order"
				ord.UpdatedAt = nowStr
				ord.CompletedAt = nowStr
				changed = true
				continue
			}
			seenActiveMedia[mediaKey] = true
		}
		if strings.EqualFold(ord.MediaType, "series") {
			// Sonarr execution/monitoring stays paused while automateSonarrExecutionEnabled == false.
			continue
		}
		label := formatMovieTitleYear(ord.Title, ord.Year)
		orderedAt, _ := parseFlexTime(ord.OrderedAt)
		if orderedAt.IsZero() {
			orderedAt = now.UTC()
		}

		radMov, inRadarr := byRadarrID[ord.RadarrMovieID]
		if !inRadarr && ord.TMDBID > 0 {
			radMov, inRadarr = byTMDBID[ord.TMDBID]
			if inRadarr && ord.RadarrMovieID == 0 {
				ord.RadarrMovieID = radMov.ID
				changed = true
			}
		}

		if inRadarr && radMov.HasFile {
			if ci, inSilo := findMovieInSiloLookup(siloLookup, ord.TMDBID, ord.IMDBID, ord.Title, ord.Year); inSilo {
				isUnmatched := strings.EqualFold(strings.TrimSpace(ci.Status), "unmatched") || strings.HasPrefix(ci.ContentID, "local-")
				if isUnmatched {
					if strings.TrimSpace(ord.IndexingSince) == "" {
						ord.IndexingSince = nowStr
						changed = true
					}
					if idxSince, okIdx := parseFlexTime(ord.IndexingSince); okIdx && now.UTC().Sub(idxSince) < siloUnmatchedGraceWait {
						newDetail := fmt.Sprintf("Indexing %s in Silo...", label)
						if ord.Status != AutomateOrderStatusIndexing || ord.StatusDetail != newDetail {
							ord.Status = AutomateOrderStatusIndexing
							ord.ProgressPct = 100
							ord.TimeLeft = ""
							ord.StatusDetail = newDetail
							ord.UpdatedAt = nowStr
							changed = true
						}
						continue
					}
				}
				finalizeDeliveredOrder(ord, ci, isUnmatched, &radMov, func() string {
					if isUnmatched {
						return "matched via title+year fallback"
					}
					return "Downloaded and indexed in Silo"
				}())
				ownerTag := ownerTagForOrder(*ord)
				ownerTagID := tagsInfo.TagIDForOwner(ownerTag)
				if unmonitorLists[ord.ListID] && radMov.Monitored && tagErr == nil && ownerTagID > 0 && hasArrTag(radMov.Tags, ownerTagID) {
					if uErr := a.unmonitorRadarrMovie(ctx, trace, radarrCfg, radMov.ID, []int{ownerTagID}); uErr != nil {
						trace.Warn(fmt.Sprintf("Failed unmonitoring completed movie %s in Radarr", label), uErr.Error())
					} else {
						trace.Step(fmt.Sprintf("Unmonitored completed movie in Radarr: %s", label), fmt.Sprintf("radarrMovieId=%d", radMov.ID))
					}
				}
				continue
			}

			// Downloaded in Radarr, awaiting Silo index (event-first with single 45s fallback scan & 5m hard timeout).
			newDetail := fmt.Sprintf("Indexing %s in Silo...", label)
			if ord.Status != AutomateOrderStatusIndexing || ord.StatusDetail != newDetail {
				ord.Status = AutomateOrderStatusIndexing
				ord.ProgressPct = 100
				ord.TimeLeft = ""
				ord.StatusDetail = newDetail
				ord.UpdatedAt = nowStr
				changed = true
			}
			if strings.TrimSpace(ord.IndexingSince) == "" {
				ord.IndexingSince = nowStr
				changed = true
			}
			idxSince, ok := parseFlexTime(ord.IndexingSince)
			if !ord.SiloScanSent && ok && now.UTC().Sub(idxSince) >= siloScanFallbackWait {
				if scanErr := a.triggerSiloLibraryScan(ctx, trace); scanErr == nil {
					ord.SiloScanSent = true
					changed = true
					trace.Step(fmt.Sprintf("Triggered fallback Silo library scan for %s", label), "awaiting Silo catalog indexing >45s")
					if a.eventStore != nil {
						mod := "nexus_automate"
						if ownerTagForOrder(*ord) == NexusTalkTagLabel {
							mod = "nexus_talk"
						}
						ledgerEvents = append(ledgerEvents, LedgerEvent{
							DedupeKey:   fmt.Sprintf("fallback_scan:%s", ord.ID),
							RunID:       ord.CycleID,
							OrderID:     ord.ID,
							Module:      mod,
							Provider:    "silo",
							MediaType:   "movie",
							Category:    "fallback_scan",
							Severity:    "warn",
							ListID:      ord.ListID,
							ListName:    listNames[ord.ListID],
							TMDBID:      ord.TMDBID,
							Title:       ord.Title,
							Year:        ord.Year,
							Summary:     fmt.Sprintf("Triggered fallback Silo scan for %s (>45s indexing wait)", label),
							TimestampMs: now.UTC().UnixMilli(),
							StatsDelta:  &LedgerStatsDelta{WarningsCount: 1},
						})
					}
				}
			}
			if ok && now.UTC().Sub(idxSince) >= siloIndexingTimeout {
				ord.Status = AutomateOrderStatusFailed
				ord.FailureReason = "Silo indexing timeout (5m)"
				ord.StatusDetail = fmt.Sprintf("Indexing timed out for %s after 5m", label)
				ord.CompletedAt = nowStr
				ord.UpdatedAt = nowStr
				changed = true
				quarantineUpdates = append(quarantineUpdates, struct {
					listID      int
					title       string
					year        int
					tmdbID      int
					reason      string
					releaseDate string
				}{ord.ListID, ord.Title, ord.Year, ord.TMDBID, AutomateQuarantineReasonImportFailed, ord.ReleaseDate})
				outcomeUpdates = append(outcomeUpdates, struct {
					listID  int
					tmdbID  int
					cycleID string
					outcome string
				}{ord.ListID, ord.TMDBID, ord.CycleID, AutomateOrderStatusFailed})
				historyEvents = append(historyEvents, automateHistoryPending{"failed", ord.ListID, ord.Title, ord.Year, ord.TMDBID, ord.FailureReason})
				if a.eventStore != nil {
					mod := "nexus_automate"
					if ownerTagForOrder(*ord) == NexusTalkTagLabel {
						mod = "nexus_talk"
					}
					ledgerEvents = append(ledgerEvents, LedgerEvent{
						DedupeKey:   fmt.Sprintf("terminal:%s:indexing_timeout", ord.ID),
						RunID:       ord.CycleID,
						OrderID:     ord.ID,
						Module:      mod,
						Provider:    "silo",
						MediaType:   "movie",
						Category:    "failed",
						Severity:    "error",
						ListID:      ord.ListID,
						ListName:    listNames[ord.ListID],
						TMDBID:      ord.TMDBID,
						Title:       ord.Title,
						Year:        ord.Year,
						Summary:     ord.StatusDetail,
						TimestampMs: now.UTC().UnixMilli(),
						StatsDelta:  &LedgerStatsDelta{ErrorsCount: 1},
					})
				}
				if _, exists := fillUpRequests[ord.ListID]; !exists {
					fillUpRequests[ord.ListID] = automateFillUpRequest{ListID: ord.ListID, CycleID: ord.CycleID, FailedTMDBID: ord.TMDBID}
				}
				trace.Error(ord.StatusDetail, fmt.Sprintf("list=#%d tmdb=%d", ord.ListID, ord.TMDBID))
			}
			continue
		}

		if inRadarr && !radMov.HasFile {
			// Already in Silo catalog (e.g. completed during downtime or Radarr metadata lagged): close cleanly!
			if ci, inSilo := findMovieInSiloLookup(siloLookup, ord.TMDBID, ord.IMDBID, ord.Title, ord.Year); inSilo {
				isUnmatched := strings.EqualFold(strings.TrimSpace(ci.Status), "unmatched") || strings.HasPrefix(ci.ContentID, "local-")
				if !isUnmatched {
					finalizeDeliveredOrder(ord, ci, false, &radMov, "Ready in Silo")
					continue
				}
			}

			if qi, inQueue := queueByMovieID[radMov.ID]; inQueue {
				stLower := strings.ToLower(strings.TrimSpace(qi.Status))
				tdState := strings.ToLower(strings.TrimSpace(qi.TrackedDownloadState))
				tdStatus := strings.ToLower(strings.TrimSpace(qi.TrackedDownloadStatus))
				if dlID := strings.TrimSpace(qi.DownloadID); dlID != "" && ord.DownloadID != dlID {
					ord.DownloadID = dlID
					changed = true
				}
				if dlCli := strings.TrimSpace(qi.DownloadClient); dlCli != "" && ord.DownloadClient != dlCli {
					ord.DownloadClient = dlCli
					changed = true
				}

				nzoKey := strings.ToLower(strings.TrimSpace(ord.DownloadID))
				sabSlot, hasSabSlot := sabQueueByNzo[nzoKey]
				sabHistSlot, hasSabHist := sabHistByNzo[nzoKey]

				if hasSabHist {
					if histFailed, failMsg := isSABnzbdHistoryExplicitFailure(sabHistSlot); histFailed {
						if ord.BlocklistRetryCount < maxBlocklistRetries && !failSafe.Active {
							if rmErr := a.removeRadarrQueueItemBlocklist(ctx, trace, radarrCfg, qi.ID); rmErr == nil {
								ord.BlocklistRetryCount++
								ord.Attempt++
								ord.Status = AutomateOrderStatusSearching
								ord.ProgressPct = 0
								ord.TimeLeft = ""
								ord.SABnzbdStatus = "Failed"
								ord.SABnzbdStage = "Failed — Re-searching"
								ord.StallTimerPaused = false
								ord.FailureReason = ""
								ord.ImportingSince = ""
								ord.SearchDoneAt = ""
								ord.StatusDetail = fmt.Sprintf("SABnzbd failure for %s (%s) — blocklisted & searching replacement (%d/%d)", label, failMsg, ord.BlocklistRetryCount, maxBlocklistRetries)
								ord.UpdatedAt = nowStr
								changed = true
								historyEvents = append(historyEvents, automateHistoryPending{"import_blocked_retry", ord.ListID, ord.Title, ord.Year, ord.TMDBID, ord.StatusDetail})
								if !isRadarrMovieCommandActive(cmds, radMov.ID) {
									if sErr := a.triggerRadarrMoviesSearch(ctx, trace, radarrCfg, radMov.ID); sErr == nil {
										ord.LastSearchRetryAt = nowStr
									}
								}
								continue
							}
						}
						markRemovedFromRadarr(ord, radMov, false, fmt.Sprintf("SABnzbd failed: %s", failMsg))
						continue
					}
				}

				if blocked, blockReason := isRadarrQueueImportBlocked(qi); blocked {
					relTitle := strings.TrimSpace(qi.Title)
					if ord.BlocklistRetryCount < maxBlocklistRetries {
						if rmErr := a.removeRadarrQueueItemBlocklist(ctx, trace, radarrCfg, qi.ID); rmErr != nil {
							trace.Warn(fmt.Sprintf("Failed blocklist removal for import-blocked queue item %d (%s)", qi.ID, label), rmErr.Error())
							continue
						}
						ord.BlocklistRetryCount++
						ord.Attempt++
						ord.Status = AutomateOrderStatusSearching
						ord.ProgressPct = 0
						ord.TimeLeft = ""
						ord.FailureReason = ""
						ord.ImportingSince = ""
						ord.SearchDoneAt = ""
						ord.StatusDetail = fmt.Sprintf("Import blocked for %s — blocklisted & searching for replacement (%d/%d)", label, ord.BlocklistRetryCount, maxBlocklistRetries)
						ord.UpdatedAt = nowStr
						changed = true
						var histDetail string
						if relTitle != "" && relTitle != label && !strings.Contains(blockReason, relTitle) {
							histDetail = fmt.Sprintf("Rejected release %q (%s) — blocklisted & re-searching (%d/%d)", relTitle, blockReason, ord.BlocklistRetryCount, maxBlocklistRetries)
						} else {
							histDetail = fmt.Sprintf("Rejected release (%s) — blocklisted & re-searching (%d/%d)", blockReason, ord.BlocklistRetryCount, maxBlocklistRetries)
						}
						historyEvents = append(historyEvents, automateHistoryPending{"import_blocked_retry", ord.ListID, ord.Title, ord.Year, ord.TMDBID, histDetail})
						if a.eventStore != nil {
							mod := "nexus_automate"
							if ownerTagForOrder(*ord) == NexusTalkTagLabel {
								mod = "nexus_talk"
							}
							ledgerEvents = append(ledgerEvents, LedgerEvent{
								DedupeKey:   fmt.Sprintf("import_retry:%s:%d", ord.ID, ord.BlocklistRetryCount),
								RunID:       ord.CycleID,
								OrderID:     ord.ID,
								Module:      mod,
								Provider:    "radarr",
								MediaType:   "movie",
								Category:    "replaced",
								Severity:    "warn",
								ListID:      ord.ListID,
								ListName:    listNames[ord.ListID],
								TMDBID:      ord.TMDBID,
								Title:       ord.Title,
								Year:        ord.Year,
								Summary:     histDetail,
								TimestampMs: now.UTC().UnixMilli(),
								StatsDelta:  &LedgerStatsDelta{WarningsCount: 1},
							})
						}
						trace.Warn(histDetail, fmt.Sprintf("queueId=%d radarrMovieId=%d", qi.ID, radMov.ID))
						if ord.NexusTalkRequest && !ord.NexusTalkFallbackNotified {
							ord.NexusTalkFallbackNotified = true
							tgNotifyQueue = append(tgNotifyQueue, struct {
								ord  AutomateOrderRecord
								kind string
								arg  string
							}{*ord, "fallback", "alternative release"})
						}
						if !isRadarrMovieCommandActive(cmds, radMov.ID) && !failSafe.Active {
							if sErr := a.triggerRadarrMoviesSearch(ctx, trace, radarrCfg, radMov.ID); sErr != nil {
								trace.Warn(fmt.Sprintf("Failed follow-up MoviesSearch after blocklist for %s", label), sErr.Error())
							} else {
								ord.LastSearchRetryAt = nowStr
							}
						}
						continue
					}
					markRemovedFromRadarr(ord, radMov, false, fmt.Sprintf("import blocked (%s) after %d blocklist retries", blockReason, ord.BlocklistRetryCount))
					continue
				}

				if tdStatus == "error" {
					if ord.FailureReason != "queue_error_grace" {
						ord.FailureReason = "queue_error_grace"
						ord.Status = AutomateOrderStatusSearching
						ord.ProgressPct = 0
						ord.TimeLeft = ""
						ord.StatusDetail = fmt.Sprintf("Download issue for %s — waiting for Radarr re-grab...", label)
						ord.UpdatedAt = nowStr
						changed = true
						continue
					}
					errSince, okErr := parseFlexTime(ord.UpdatedAt)
					if ord.Attempt >= 3 || (okErr && now.UTC().Sub(errSince) >= regrabGraceWait) {
						reason := strings.TrimSpace(qi.ErrorMessage)
						if reason == "" {
							reason = "download failed in queue"
						}
						markRemovedFromRadarr(ord, radMov, false, reason)
					}
					continue
				}

				if tdState == "importing" || tdState == "importpending" || tdState == "imported" ||
					(stLower == "completed" && qi.SizeLeft <= 0 && tdStatus != "warning") {
					stageLabel := "Importing"
					stallPausedNow := false
					if hasSabSlot {
						sp, cs, _ := classifySABnzbdSlotState(sabSlot.Status, ord.PausedByFailSafe)
						if sp && (cs == "Verifying" || cs == "Repairing" || cs == "Extracting" || cs == "Moving") {
							stallPausedNow = true
							stageLabel = cs
						}
						ord.SABnzbdStatus = cs
						ord.SABnzbdPriority = sabSlot.Priority
						ord.SABnzbdQueuePos = sabSlot.QueuePos
					}
					newDetail := fmt.Sprintf("Importing %s...", label)
					if stallPausedNow {
						newDetail = fmt.Sprintf("%s %s...", stageLabel, label)
					}
					if ord.Status != AutomateOrderStatusImporting || ord.StatusDetail != newDetail || ord.SABnzbdStage != stageLabel || ord.StallTimerPaused != stallPausedNow {
						ord.Status = AutomateOrderStatusImporting
						ord.ProgressPct = 100
						ord.TimeLeft = ""
						ord.SABnzbdStage = stageLabel
						ord.StallTimerPaused = stallPausedNow
						if stallPausedNow {
							ord.LastQueueProgressAt = nowStr
						}
						ord.StatusDetail = newDetail
						ord.FailureReason = ""
						ord.UpdatedAt = nowStr
						changed = true
					}
					if !stallPausedNow {
						if strings.TrimSpace(ord.ImportingSince) == "" {
							ord.ImportingSince = nowStr
							changed = true
						}
						impSince, okImp := parseFlexTime(ord.ImportingSince)
						if okImp && now.UTC().Sub(impSince) >= importTimeout {
							markRemovedFromRadarr(ord, radMov, false, "import timed out after 20m")
						}
					}
					continue
				}

				if !isRadarrQueueActiveDownload(qi) {
					newDetail := fmt.Sprintf("Download warning for %s — waiting on queue...", label)
					if ord.Status != AutomateOrderStatusSearching || ord.ProgressPct != 0 || ord.TimeLeft != "" || ord.StatusDetail != newDetail {
						ord.Status = AutomateOrderStatusSearching
						ord.ProgressPct = 0
						ord.TimeLeft = ""
						ord.StatusDetail = newDetail
						ord.UpdatedAt = nowStr
						changed = true
					}
					continue
				}

				pct := 0.0
				if qi.Size > 0 {
					pct = 100.0 * (qi.Size - qi.SizeLeft) / qi.Size
					if pct < 0 {
						pct = 0
					}
					if pct > 100 {
						pct = 100
					}
				}
				sizeBytes := int64(qi.Size)
				sizeLeftBytes := qi.SizeLeft
				timeLeft := strings.TrimSpace(qi.TimeLeft)

				prevStallPaused := ord.StallTimerPaused
				stallPausedNow := false
				sabStage := fmt.Sprintf("Downloading %.0f%%", pct)
				sabCanonical := "Downloading"
				sabQueuePos := 0
				sabPriority := ord.SABnzbdPriority

				if hasSabSlot {
					// Enforce 3-tier priority on tracked Nexus SABnzbd queue slots (Force untouched).
					if threeTierOn && !strings.EqualFold(sabSlot.Priority, "Force") {
						expectedPrio := "Low"
						if ord.OwnerTag == NexusTalkTagLabel || ord.NexusTalkRequest {
							expectedPrio = "Normal"
						}
						if !strings.EqualFold(sabSlot.Priority, expectedPrio) {
							if pErr := a.SetSABnzbdQueuePriority(ctx, sabCfg, sabSlot.NzoID, expectedPrio); pErr == nil {
								sabSlot.Priority = expectedPrio
							}
						}
					}
					sp, cs, _ := classifySABnzbdSlotState(sabSlot.Status, ord.PausedByFailSafe)
					stallPausedNow = sp
					sabCanonical = cs
					sabQueuePos = sabSlot.QueuePos
					if sabSlot.Priority != "" {
						sabPriority = sabSlot.Priority
					}
					if strings.TrimSpace(sabSlot.TimeLeft) != "" && timeLeft == "" {
						timeLeft = strings.TrimSpace(sabSlot.TimeLeft)
					}
					if pct == 0 && sabSlot.Percentage > 0 {
						pct = sabSlot.Percentage
					}
					switch cs {
					case "Queued":
						sabStage = fmt.Sprintf("Queued #%d", sabSlot.QueuePos)
					case "Paused", "Paused (Fail-Safe)", "Verifying", "Repairing", "Extracting", "Moving":
						sabStage = cs
					default:
						sabStage = fmt.Sprintf("Downloading %.0f%%", pct)
					}
				}

				if ord.SABnzbdStatus != sabCanonical || ord.SABnzbdQueuePos != sabQueuePos || ord.SABnzbdPriority != sabPriority || ord.SABnzbdETA != sabSlot.TimeLeft || ord.SABnzbdStage != sabStage || ord.StallTimerPaused != stallPausedNow {
					ord.SABnzbdStatus = sabCanonical
					ord.SABnzbdQueuePos = sabQueuePos
					ord.SABnzbdPriority = sabPriority
					ord.SABnzbdETA = sabSlot.TimeLeft
					ord.SABnzbdStage = sabStage
					ord.StallTimerPaused = stallPausedNow
					changed = true
				}

				if ord.FailureReason == "queue_error_grace" || ord.FailureReason == "regrab_grace" {
					ord.Attempt++
					ord.FailureReason = ""
					ord.LastQueueProgressAt = nowStr
					ord.LastQueueBytesLeft = sizeLeftBytes
					changed = true
				}

				if stallPausedNow {
					// Stall clock is paused while Queued/Paused/Verifying/Repairing/Extracting/Moving.
					ord.LastQueueProgressAt = nowStr
					if sizeLeftBytes > 0 {
						ord.LastQueueBytesLeft = sizeLeftBytes
					}
				} else if (prevStallPaused && !stallPausedNow) || ord.LastQueueProgressAt == "" || ord.SizeBytes != sizeBytes || sizeLeftBytes < ord.LastQueueBytesLeft {
					// Reset timer on transition back into Downloading or on forward byte progress.
					ord.SizeBytes = sizeBytes
					ord.LastQueueBytesLeft = sizeLeftBytes
					ord.LastQueueProgressAt = nowStr
					changed = true
				} else if !failSafe.Active {
					lastProg, okProg := parseFlexTime(ord.LastQueueProgressAt)
					if okProg && pct < 100 && now.UTC().Sub(lastProg) >= stallTimeout {
						markRemovedFromRadarr(ord, radMov, false, "download stalled for 45m")
						continue
					}
				}

				qName := ""
				if qi.Quality != nil {
					qName = strings.TrimSpace(qi.Quality.Quality.Name)
				}
				qTier := classifyQualityTier(qName, qi.Title, sizeBytes)
				if qName != "" && ord.QualityName != qName {
					ord.QualityName = qName
					changed = true
				}
				if qTier != "" && ord.QualityTier != qTier {
					ord.QualityTier = qTier
					changed = true
				}
				newDetail := fmt.Sprintf("Currently downloading %s (%.0f%%)", label, pct)
				if sabStage != "" && !strings.HasPrefix(sabStage, "Downloading") {
					newDetail = fmt.Sprintf("%s: %s", sabStage, label)
				}
				prevStatus := ord.Status
				prevPct := int(ord.ProgressPct)
				if ord.Status != AutomateOrderStatusDownloading || ord.StatusDetail != newDetail || prevPct != int(pct) || ord.TimeLeft != timeLeft {
					ord.Status = AutomateOrderStatusDownloading
					ord.ProgressPct = pct
					ord.TimeLeft = timeLeft
					ord.StatusDetail = newDetail
					ord.UpdatedAt = nowStr
					changed = true
					if a.eventStore != nil {
						mod := "nexus_automate"
						if ownerTagForOrder(*ord) == NexusTalkTagLabel {
							mod = "nexus_talk"
						}
						var milestoneTag string
						switch {
						case prevStatus != AutomateOrderStatusDownloading:
							milestoneTag = "start"
						case prevPct < 75 && int(pct) >= 75:
							milestoneTag = "m75"
						case prevPct < 25 && int(pct) >= 25:
							milestoneTag = "m25"
						}
						if milestoneTag != "" {
							ledgerEvents = append(ledgerEvents, LedgerEvent{
								DedupeKey:   fmt.Sprintf("dl:%s:%s", ord.ID, milestoneTag),
								RunID:       ord.CycleID,
								OrderID:     ord.ID,
								Module:      mod,
								Provider:    "radarr",
								MediaType:   "movie",
								Category:    "downloading",
								Severity:    "info",
								ListID:      ord.ListID,
								ListName:    listNames[ord.ListID],
								TMDBID:      ord.TMDBID,
								Title:       ord.Title,
								Year:        ord.Year,
								Summary:     newDetail,
								TimestampMs: now.UTC().UnixMilli(),
							})
						}
					}
				}
				if ord.NexusTalkRequest {
					if strings.TrimSpace(ord.NexusTalkDownloadStartedAt) == "" {
						ord.NexusTalkDownloadStartedAt = nowStr
						changed = true
					}
					if !ord.NexusTalkDownloadNotified {
						ordCopy := *ord
						a.notifyNexusTalkOrderProgress(ctx, &ordCopy, now, "downloading_started", "")
						if ordCopy.NexusTalkDownloadNotified {
							ord.NexusTalkDownloadNotified = true
							ord.NexusTalkLastStage = ordCopy.NexusTalkLastStage
							changed = true
						}
					}
					if !ord.NexusTalkETASent {
						if dlStart, ok := parseFlexTime(ord.NexusTalkDownloadStartedAt); ok && now.UTC().Sub(dlStart) >= 25*time.Second {
							ordCopy := *ord
							a.notifyNexusTalkOrderProgress(ctx, &ordCopy, now, "downloading", "")
							if ordCopy.NexusTalkETASent {
								ord.NexusTalkETASent = true
								ord.NexusTalkLastStage = ordCopy.NexusTalkLastStage
								changed = true
							}
						}
					}
				}
				continue
			}

			// Not in queue: check if MoviesSearch command is actively running.
			cmdActive, cmdCompleted := radarrSearchCommandState(cmds, radMov.ID)
			if cmdActive {
				newDetail := fmt.Sprintf("Searching indexers for %s...", label)
				if ord.Status != AutomateOrderStatusSearching || ord.StatusDetail != newDetail {
					ord.Status = AutomateOrderStatusSearching
					ord.ProgressPct = 0
					ord.TimeLeft = ""
					ord.StatusDetail = newDetail
					ord.UpdatedAt = nowStr
					changed = true
				}
				continue
			}
			if cmdCompleted && strings.TrimSpace(ord.SearchDoneAt) == "" {
				ord.SearchDoneAt = nowStr
				changed = true
			}

			hist, histErr := a.fetchRadarrMovieHistory(ctx, trace, radarrCfg, radMov.ID)
			if histErr != nil {
				trace.Warn(fmt.Sprintf("Order monitor failed reading Radarr history for %s", label), histErr.Error())
				continue
			}
			hasGrabbed, hasFailed, latestEv := inspectRadarrHistory(hist)

			if hasGrabbed && (hasFailed || latestEv == "downloadfailed" || latestEv == "downloadignored" || ord.Status == AutomateOrderStatusDownloading || ord.Status == AutomateOrderStatusImporting) {
				if ord.Attempt < 3 && ord.FailureReason != "regrab_grace" {
					ord.FailureReason = "regrab_grace"
					ord.Status = AutomateOrderStatusSearching
					ord.ProgressPct = 0
					ord.TimeLeft = ""
					ord.StatusDetail = fmt.Sprintf("Waiting for Radarr re-grab on %s...", label)
					ord.UpdatedAt = nowStr
					changed = true
					continue
				}
				graceSince, okGrace := parseFlexTime(ord.UpdatedAt)
				if ord.Attempt >= 3 || (okGrace && now.UTC().Sub(graceSince) >= regrabGraceWait) {
					markRemovedFromRadarr(ord, radMov, false, "download failed with no replacement grab")
				}
				continue
			}

			lastSearchRef := orderedAt
			if ls, okLS := parseFlexTime(ord.LastSearchRetryAt); okLS && !ls.IsZero() {
				lastSearchRef = ls
			}
			searchElapsed := now.UTC().Sub(lastSearchRef)
			searchDoneTS, hasSearchDone := parseFlexTime(ord.SearchDoneAt)
			settledAfterDone := hasSearchDone && !searchDoneTS.Before(lastSearchRef) && now.UTC().Sub(searchDoneTS) >= postSearchSettleWait
			noGrabExpired := (!hasGrabbed && searchElapsed >= searchHardTimeout) || (!hasGrabbed && settledAfterDone)

			if noGrabExpired && !failSafe.Active {
				if ord.SearchRetryCount < maxSearchRetries {
					if sErr := a.triggerRadarrMoviesSearch(ctx, trace, radarrCfg, radMov.ID); sErr != nil {
						trace.Warn(fmt.Sprintf("Failed follow-up MoviesSearch (%d/%d) for %s", ord.SearchRetryCount+1, maxSearchRetries, label), sErr.Error())
					} else {
						trace.Step(fmt.Sprintf("Triggered follow-up MoviesSearch (%d/%d) for %s", ord.SearchRetryCount+1, maxSearchRetries, label), fmt.Sprintf("radarrMovieId=%d", radMov.ID))
					}
					ord.SearchRetryCount++
					ord.LastSearchRetryAt = nowStr
					ord.SearchDoneAt = ""
					ord.Status = AutomateOrderStatusSearching
					ord.ProgressPct = 0
					ord.TimeLeft = ""
					ord.StatusDetail = fmt.Sprintf("Re-searching indexers for %s (retry %d/%d)...", label, ord.SearchRetryCount, maxSearchRetries)
					ord.UpdatedAt = nowStr
					changed = true
					continue
				}
				markRemovedFromRadarr(ord, radMov, true, "0 releases found by Radarr")
				continue
			}

			newDetail := fmt.Sprintf("Searching indexers for %s...", label)
			if ord.Status != AutomateOrderStatusSearching || ord.StatusDetail != newDetail {
				ord.Status = AutomateOrderStatusSearching
				ord.ProgressPct = 0
				ord.TimeLeft = ""
				ord.StatusDetail = newDetail
				ord.UpdatedAt = nowStr
				changed = true
			}
			continue
		}

		// Not found in Radarr at all.
		if ci, inSilo := findMovieInSiloLookup(siloLookup, ord.TMDBID, ord.IMDBID, ord.Title, ord.Year); inSilo {
			isUnmatched := strings.EqualFold(strings.TrimSpace(ci.Status), "unmatched") || strings.HasPrefix(ci.ContentID, "local-")
			if isUnmatched {
				if strings.TrimSpace(ord.IndexingSince) == "" {
					ord.IndexingSince = nowStr
					changed = true
				}
				if idxSince, okIdx := parseFlexTime(ord.IndexingSince); okIdx && now.UTC().Sub(idxSince) < siloUnmatchedGraceWait {
					newDetail := fmt.Sprintf("Indexing %s in Silo...", label)
					if ord.Status != AutomateOrderStatusIndexing || ord.StatusDetail != newDetail {
						ord.Status = AutomateOrderStatusIndexing
						ord.ProgressPct = 100
						ord.TimeLeft = ""
						ord.StatusDetail = newDetail
						ord.UpdatedAt = nowStr
						changed = true
					}
					continue
				}
			}
			finalizeDeliveredOrder(ord, ci, isUnmatched, nil, func() string {
				if isUnmatched {
					return "matched via title+year fallback"
				}
				return "Ready in Silo"
			}())
		} else if now.UTC().Sub(orderedAt) >= 15*time.Second {
			ord.Status = AutomateOrderStatusUnavailable
			ord.StatusDetail = fmt.Sprintf("Title %s was not available — removed from Radarr", label)
			ord.CompletedAt = nowStr
			ord.UpdatedAt = nowStr
			changed = true
			quarantineUpdates = append(quarantineUpdates, struct {
				listID      int
				title       string
				year        int
				tmdbID      int
				reason      string
				releaseDate string
			}{ord.ListID, ord.Title, ord.Year, ord.TMDBID, AutomateQuarantineReasonNotFound, ord.ReleaseDate})
			outcomeUpdates = append(outcomeUpdates, struct {
				listID  int
				tmdbID  int
				cycleID string
				outcome string
			}{ord.ListID, ord.TMDBID, ord.CycleID, AutomateOrderStatusUnavailable})
			historyEvents = append(historyEvents, automateHistoryPending{"unavailable", ord.ListID, ord.Title, ord.Year, ord.TMDBID, ord.StatusDetail})
			if a.eventStore != nil {
				mod := "nexus_automate"
				if ownerTagForOrder(*ord) == NexusTalkTagLabel {
					mod = "nexus_talk"
				}
				ledgerEvents = append(ledgerEvents, LedgerEvent{
					DedupeKey:   fmt.Sprintf("terminal:%s:unavailable", ord.ID),
					RunID:       ord.CycleID,
					OrderID:     ord.ID,
					Module:      mod,
					Provider:    "radarr",
					MediaType:   "movie",
					Category:    "unavailable",
					Severity:    "warn",
					ListID:      ord.ListID,
					ListName:    listNames[ord.ListID],
					TMDBID:      ord.TMDBID,
					Title:       ord.Title,
					Year:        ord.Year,
					Summary:     ord.StatusDetail,
					TimestampMs: now.UTC().UnixMilli(),
					StatsDelta:  &LedgerStatsDelta{WarningsCount: 1},
				})
			}
			if _, exists := fillUpRequests[ord.ListID]; !exists {
				fillUpRequests[ord.ListID] = automateFillUpRequest{ListID: ord.ListID, CycleID: ord.CycleID, FailedTMDBID: ord.TMDBID}
			}
		}
	}

	// Stage 2: In-flight live queue refinement for active Automate jobs.
	refinedRemSec, refinedActiveCnt := refineInFlightJobRemainingSeconds(ordersSnapshot, queueByMovieID, timingArchSnap, currentPacerListID, pacerFallbackPerTitle)
	estChanged := (refinedActiveCnt == 0 && prevActiveEstRemaining > 0) ||
		(refinedActiveCnt > 0 && math.Abs(refinedRemSec-prevActiveEstRemaining) >= 30)
	if refinedActiveCnt > 0 && estChanged && (changed || len(deliveredOrders) > 0) {
		trace.DebugVar("automate_stage2_inflight_refinement", map[string]any{
			"current_list_id":       currentPacerListID,
			"active_orders":         refinedActiveCnt,
			"estimated_remaining_s": int(refinedRemSec),
			"estimated_compact":     formatCompactDurationSeconds(refinedRemSec),
		}, "refined in-flight job duration from live Radarr queue")
	}

	if changed || len(deliveredOrders) > 0 || estChanged {
		if changed || len(deliveredOrders) > 0 {
			trace.Promote()
		}
		a.mu.Lock()
		a.state.AutomateOrders = ordersSnapshot
		// Sync terminal Automate order outcomes back to state.NexusTalk.Items
		for _, ord := range ordersSnapshot {
			if isAutomateOrderActiveStatus(ord.Status) || (!ord.NexusTalkRequest && ord.OwnerTag != NexusTalkTagLabel && ord.ListID != NexusTalkListID) {
				continue
			}
			syncTerminalOrderToNexusTalkItemsLocked(&a.state.NexusTalk, ord, nowStr)
		}
		for _, delOrd := range deliveredOrders {
			a.recordOrderDeliveryTimingLocked(delOrd, ordersSnapshot, now)
		}
		if refinedActiveCnt > 0 {
			a.state.AutomatePacer.ActiveEstimatedRemainingSec = refinedRemSec
			// Adapt settle deadline dynamically from live queue remaining time (clamped 15m..120m).
			if a.state.AutomatePacer.CurrentListID > 0 {
				dynDur := time.Duration(refinedRemSec+180) * time.Second
				if dynDur < 15*time.Minute {
					dynDur = 15 * time.Minute
				} else if dynDur > 120*time.Minute {
					dynDur = 120 * time.Minute
				}
				a.state.AutomatePacer.SettleDeadlineAt = now.UTC().Add(dynDur).Format(time.RFC3339)
			}
		} else {
			a.state.AutomatePacer.ActiveEstimatedRemainingSec = 0
		}
		for _, tid := range quarantineClears {
			a.clearAutomateQuarantineLocked("movie", tid)
		}
		for _, qu := range quarantineUpdates {
			a.recordAutomateQuarantineLocked("movie", qu.tmdbID, qu.title, qu.year, qu.listID, listNames[qu.listID], qu.reason, qu.releaseDate, now)
		}
		for _, upd := range outcomeUpdates {
			a.markOrderHistoryOutcomeLocked(upd.listID, upd.tmdbID, upd.cycleID, upd.outcome)
		}
		for _, he := range historyEvents {
			a.appendAutomateHistoryLocked(now, he.Kind, he.ListID, listNames[he.ListID], he.Title, he.Year, he.TMDBID, he.Detail)
		}
		for listID := range completedListsMap {
			if r := a.state.Rules[listID]; r != nil && a.CountEffectiveOrdersLocked(listID, now) >= normalizeListDailyLimit(r.AutomateDailyLimit) {
				delete(a.state.PendingCarryOver, listID)
			}
		}
		a.refreshRecentAutomateRunStatsLocked(now)
		a.pruneAutomateLifecycleLocked(now)
		a.cacheEpoch++
		if len(quarantineClears) > 0 || len(quarantineUpdates) > 0 {
			a.markStateDirtyLocked()
		}
		a.mu.Unlock()
		if a.eventStore != nil {
			for _, ord := range ordersSnapshot {
				lo := orderToLedgerOrder(ord, ord.CycleID)
				a.eventStore.EnqueueOrderUpsert(lo)
			}
			for _, lev := range ledgerEvents {
				a.eventStore.RecordEvent(lev)
			}
			for _, delOrd := range deliveredOrders {
				lo := orderToLedgerOrder(delOrd, delOrd.CycleID)
				_ = a.eventStore.UpsertOrderSync(ctx, lo)
				var delSec float64
				var delCnt int
				if ordAt, okO := parseFlexTime(delOrd.OrderedAt); okO && !now.Before(ordAt) {
					delSec = now.UTC().Sub(ordAt.UTC()).Seconds()
					delCnt = 1
				}
				_ = a.eventStore.RecordCriticalEventSync(ctx, LedgerEvent{
					DedupeKey:   fmt.Sprintf("delivered:%s", lo.OrderID),
					RunID:       delOrd.CycleID,
					OrderID:     lo.OrderID,
					Module:      lo.Module,
					Provider:    lo.Provider,
					MediaType:   lo.MediaType,
					Category:    "delivered",
					Severity:    "info",
					ListID:      delOrd.ListID,
					ListName:    listNames[delOrd.ListID],
					TMDBID:      delOrd.TMDBID,
					Title:       delOrd.Title,
					Year:        delOrd.Year,
					Summary:     fmt.Sprintf("Delivered %s (%s)", formatMovieTitleYear(delOrd.Title, delOrd.Year), strings.TrimSpace(delOrd.QualityName)),
					TimestampMs: now.UTC().UnixMilli(),
					StatsDelta: &LedgerStatsDelta{
						DeliveredCount:   1,
						DeliverySecSum:   delSec,
						DeliverySecCount: delCnt,
					},
				})
			}
		}
	}

	if len(completedListsMap) > 0 {
		a.invalidateSiloMovieLookupCache()
		completedIDs := make([]int, 0, len(completedListsMap))
		for listID := range completedListsMap {
			completedIDs = append(completedIDs, listID)
		}
		go func(ids []int) {
			for _, lid := range ids {
				trig := "automate_complete"
				if lid == NexusTalkListID {
					trig = "nexus_talk_delivered"
				}
				a.syncSingleList(context.Background(), lid, trig)
			}
		}(completedIDs)
	}
	if !failSafe.Active {
		for _, req := range fillUpRequests {
			go a.triggerAutomateFillUp(context.Background(), req.ListID, req.CycleID, req.FailedTMDBID)
		}
	}
	for _, n := range tgNotifyQueue {
		item := n
		go a.notifyNexusTalkOrderProgress(context.Background(), &item.ord, now, item.kind, item.arg)
	}

	trace.Finish("Order monitor poll complete", nil)
	return nil
}

func syncTerminalOrderToNexusTalkItemsLocked(nt *NexusTalkConfig, ord AutomateOrderRecord, nowStr string) {
	if nt == nil || len(nt.Items) == 0 || ord.TMDBID <= 0 {
		return
	}
	targetStatus := ord.Status
	if targetStatus == AutomateOrderStatusCompleteUnmatched {
		targetStatus = AutomateOrderStatusComplete
	}
	switch targetStatus {
	case AutomateOrderStatusComplete, AutomateOrderStatusFailed, AutomateOrderStatusUnavailable:
	default:
		return
	}
	for i := range nt.Items {
		if nt.Items[i].TMDBID != ord.TMDBID {
			continue
		}
		if nt.Items[i].Status == targetStatus &&
			(ord.SiloContentID == "" || nt.Items[i].SiloContentID != "") &&
			(ord.DeliveredAt == "" || nt.Items[i].DeliveredAt != "") {
			continue
		}
		nt.Items[i].Status = targetStatus
		if strings.TrimSpace(ord.SiloContentID) != "" {
			nt.Items[i].SiloContentID = strings.TrimSpace(ord.SiloContentID)
		}
		if targetStatus == AutomateOrderStatusComplete {
			deliv := strings.TrimSpace(ord.DeliveredAt)
			if deliv == "" {
				deliv = nowStr
			}
			if strings.TrimSpace(nt.Items[i].DeliveredAt) == "" {
				nt.Items[i].DeliveredAt = deliv
			}
		}
	}
}
