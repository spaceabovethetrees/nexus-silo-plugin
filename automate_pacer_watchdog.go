package main

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// --- Quiet Hours Helpers ---

func computeQuietHoursBounds(nowUTC time.Time, cfg AutomateGlobalConfig) (active bool, startUTC, endUTC time.Time) {
	return computeQuietHoursBoundsInTZ(nowUTC, cfg, "")
}

func computeQuietHoursBoundsInTZ(nowUTC time.Time, cfg AutomateGlobalConfig, tzName string) (active bool, startUTC, endUTC time.Time) {
	norm := normalizeAutomateGlobalConfig(cfg)
	if !norm.PauseEnabled {
		return false, time.Time{}, time.Time{}
	}
	sMin, okS := parseHHMMMinutes(norm.PauseStartLocal)
	eMin, okE := parseHHMMMinutes(norm.PauseEndLocal)
	if !okS || !okE {
		return false, time.Time{}, time.Time{}
	}
	loc := resolveDateTimeLocation(tzName)
	locNow := nowUTC.In(loc)
	y, m, d := locNow.Date()

	makeLocal := func(dayOffset, mins int) time.Time {
		base := time.Date(y, m, d+dayOffset, 0, 0, 0, 0, loc)
		return base.Add(time.Duration(mins) * time.Minute)
	}

	overnight := eMin <= sMin
	for _, dayOff := range []int{-1, 0} {
		if dayOff == -1 && !overnight {
			continue
		}
		wStart := makeLocal(dayOff, sMin)
		endOff := dayOff
		if overnight {
			endOff = dayOff + 1
		}
		wEnd := makeLocal(endOff, eMin)
		if !locNow.Before(wStart) && locNow.Before(wEnd) {
			return true, wStart.UTC(), wEnd.UTC()
		}
	}

	nextStart := makeLocal(0, sMin)
	if !locNow.Before(nextStart) {
		nextStart = makeLocal(1, sMin)
	}
	nextEnd := makeLocal(0, eMin)
	if nextStart.Day() != locNow.Day() {
		if overnight {
			nextEnd = makeLocal(2, eMin)
		} else {
			nextEnd = makeLocal(1, eMin)
		}
	} else if overnight {
		nextEnd = makeLocal(1, eMin)
	}
	return false, nextStart.UTC(), nextEnd.UTC()
}

func (a *App) isInQuietHoursLocked(nowUTC time.Time) bool {
	active, _, _ := computeQuietHoursBoundsInTZ(nowUTC, a.state.AutomateConfig, a.effectiveTimezoneLocked())
	return active
}

func (a *App) isInQuietHours(nowUTC time.Time) bool {
	a.mu.RLock()
	cfg := a.state.AutomateConfig
	tz := a.effectiveTimezoneLocked()
	a.mu.RUnlock()
	active, _, _ := computeQuietHoursBoundsInTZ(nowUTC, cfg, tz)
	return active
}

func (a *App) getQuietHoursStatusLocked(nowUTC time.Time) (bool, string) {
	active, _, endUTC := computeQuietHoursBoundsInTZ(nowUTC, a.state.AutomateConfig, a.effectiveTimezoneLocked())
	if !active || endUTC.IsZero() {
		return false, ""
	}
	return true, endUTC.Format(time.RFC3339)
}

// --- Track 2 Background Smart Pacer ---

func (a *App) wakeAutomatePacer() {
	if a.pacerWakeCh == nil {
		return
	}
	select {
	case a.pacerWakeCh <- struct{}{}:
	default:
	}
}

func (a *App) wakeWatchedMonitor() {
	if a.watchedWakeCh == nil {
		return
	}
	select {
	case a.watchedWakeCh <- struct{}{}:
	default:
	}
}

// StartAutomatePacer runs Track 2 (MDBList → Arr ordering) independently from Collection Sync.
// It processes one Automate list at a time, waits for SettleMinutes (15–40m) for downloads/indexing
// to progress, and spaces passes evenly across remaining active hours while respecting Quiet Hours.
func (a *App) StartAutomatePacer() {
	a.pacerStartOnce.Do(func() {
		if a.pacerWakeCh == nil {
			a.pacerWakeCh = make(chan struct{}, 1)
		}
		if a.pacerStopCh == nil {
			a.pacerStopCh = make(chan struct{})
		}
		go a.runPacerLoop(a.pacerStopCh)
	})
}

func (a *App) runPacerLoop(stopCh <-chan struct{}) {
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	select {
	case <-stopCh:
		return
	case <-a.pacerWakeCh:
	case <-time.After(25 * time.Second):
	}

	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		a.runPacerTick(ctx, a.nowUTC())
		cancel()

		select {
		case <-stopCh:
			return
		case <-a.pacerWakeCh:
		case <-ticker.C:
		}
	}
}

func (a *App) hasActiveOrdersForListLocked(listID int) bool {
	for _, ord := range a.state.AutomateOrders {
		if ord.ListID == listID && isAutomateOrderActiveStatus(ord.Status) {
			return true
		}
	}
	return false
}

func computePacerGap(nowUTC time.Time, cfg AutomateGlobalConfig, remainingReadyLists int) time.Duration {
	return computePacerGapInTZ(nowUTC, cfg, remainingReadyLists, "")
}

func computePacerGapInTZ(nowUTC time.Time, cfg AutomateGlobalConfig, remainingReadyLists int, tzName string) time.Duration {
	if remainingReadyLists <= 0 {
		remainingReadyLists = 1
	}
	active, nextStartUTC, _ := computeQuietHoursBoundsInTZ(nowUTC, cfg, tzName)
	if active {
		return 60 * time.Minute
	}
	var avail time.Duration
	if !nextStartUTC.IsZero() && nextStartUTC.After(nowUTC) {
		avail = nextStartUTC.Sub(nowUTC)
	} else {
		avail = 16 * time.Hour
	}
	gap := avail / time.Duration(remainingReadyLists)
	if gap < 15*time.Minute {
		gap = 15 * time.Minute
	}
	if gap > 120*time.Minute {
		gap = 120 * time.Minute
	}
	return gap
}

func (a *App) runPacerTick(ctx context.Context, now time.Time) {
	a.mu.Lock()
	cfg := normalizeAutomateGlobalConfig(a.state.AutomateConfig)
	radarrCfg := a.state.Radarr
	disableGlobalQuota := a.isDisableGlobalQuotaLocked()
	dryRun := a.isAutomateDryRunLocked()

	if dryRun || !radarrCfg.Enabled || NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" {
		a.mu.Unlock()
		return
	}

	if a.isInQuietHoursLocked(now) {
		a.mu.Unlock()
		return
	}

	pacer := &a.state.AutomatePacer
	if pacer.CurrentListID > 0 {
		settleUntil, hasSettle := parseFlexTime(pacer.SettleDeadlineAt)
		if a.hasActiveOrdersForListLocked(pacer.CurrentListID) && hasSettle && now.Before(settleUntil) {
			a.mu.Unlock()
			return
		}
		pacer.CurrentListID = 0
		pacer.CurrentCycleID = ""
		pacer.ListStartedAt = ""
		pacer.SettleDeadlineAt = ""
		_ = a.saveStateLocked()
	}

	if nextPass, okNext := parseFlexTime(pacer.NextListEligibleAt); okNext && now.Before(nextPass) {
		a.mu.Unlock()
		return
	}

	a.pruneAutomateOrderHistoryLocked(now)
	a.pruneAutomateLifecycleLocked(now)

	globalLimit := normalizeGlobalDailyLimit(radarrCfg.GlobalDailyMovieLimit)
	globalUsed := a.countGlobalRecentAutomateOrdersLocked("movie", now)
	if !disableGlobalQuota && globalUsed >= globalLimit {
		a.mu.Unlock()
		return
	}

	type readyCandidate struct {
		rule    ListSyncRule
		lastRun time.Time
		title   string
	}
	metaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		metaMap[cl.ID] = cl
	}
	lastRunByList := make(map[int]time.Time)
	if a.state.LastAutomateRun != nil && strings.TrimSpace(a.state.LastAutomateRun.Timestamp) != "" {
		if ts, ok := parseFlexTime(a.state.LastAutomateRun.Timestamp); ok {
			for _, lr := range a.state.LastAutomateRun.ListResults {
				lastRunByList[lr.ListID] = ts
			}
		}
	}

	var ready []readyCandidate
	for _, r := range a.state.Rules {
		if r == nil || !r.AutomateEnabled || !r.AutomateConfigured {
			continue
		}
		if a.state.AutomateListExhausted[r.ListID] {
			continue
		}
		dailyLimit := normalizeListDailyLimit(r.AutomateDailyLimit)
		if a.CountEffectiveOrdersLocked(r.ListID, now) >= dailyLimit {
			continue
		}
		if a.hasActiveOrdersForListLocked(r.ListID) {
			continue
		}
		title, _, _ := resolveAutomateRuleTitle(r, metaMap)
		ready = append(ready, readyCandidate{
			rule:    *r,
			lastRun: lastRunByList[r.ListID],
			title:   title,
		})
	}
	if len(ready) == 0 {
		a.mu.Unlock()
		return
	}

	sort.Slice(ready, func(i, j int) bool {
		pi := normalizeAutomatePriority(ready[i].rule.AutomatePriority)
		pj := normalizeAutomatePriority(ready[j].rule.AutomatePriority)
		if pi != pj {
			return pi > pj
		}
		if !ready[i].lastRun.Equal(ready[j].lastRun) {
			if ready[i].lastRun.IsZero() {
				return true
			}
			if ready[j].lastRun.IsZero() {
				return false
			}
			return ready[i].lastRun.Before(ready[j].lastRun)
		}
		return ready[i].rule.AutomateID < ready[j].rule.AutomateID
	})

	chosen := ready[0]
	cycleID := fmt.Sprintf("pacer-%d-%d", chosen.rule.ListID, now.Unix())
	settleDur := time.Duration(cfg.SettleMinutes) * time.Minute
	pacer.CurrentListID = chosen.rule.ListID
	pacer.CurrentCycleID = cycleID
	pacer.ListStartedAt = now.UTC().Format(time.RFC3339)
	pacer.SettleDeadlineAt = now.UTC().Add(settleDur).Format(time.RFC3339)
	pacer.LastRunListID = chosen.rule.ListID
	pacer.DiskGuardBlocked = false
	pacer.DiskGuardDetail = ""
	if pacer.ActiveCycleReplacements == nil {
		pacer.ActiveCycleReplacements = make(map[string]int)
	}
	pacer.ActiveCycleReplacements[strconv.Itoa(chosen.rule.ListID)] = 0
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()

	res, runErr := a.runAutomateSingleList(ctx, chosen.rule.ListID, "pacer", cycleID, 0, 1, 0)

	afterNow := a.nowUTC()
	a.mu.RLock()
	tzName := a.effectiveTimezoneLocked()
	a.mu.RUnlock()
	gap := computePacerGapInTZ(afterNow, cfg, len(ready), tzName)
	a.mu.Lock()
	a.state.AutomatePacer.NextListEligibleAt = afterNow.UTC().Add(gap).Format(time.RFC3339)
	if strings.Contains(strings.ToLower(res.Error), "disk space below minimum") {
		a.state.AutomatePacer.DiskGuardBlocked = true
		a.state.AutomatePacer.DiskGuardDetail = res.Error
	}
	if runErr != nil || !a.hasActiveOrdersForListLocked(chosen.rule.ListID) {
		a.state.AutomatePacer.CurrentListID = 0
		a.state.AutomatePacer.CurrentCycleID = ""
		a.state.AutomatePacer.SettleDeadlineAt = ""
	}
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()
}

// --- 15-Minute Background Watchdog ---

// StartAutomateWatchdog runs self-healing reconciliation 15s after startup and every 15 minutes 24/7
// (including during Quiet Hours so in-flight downloads, locks, and Radarr orphans never stall).
func (a *App) StartAutomateWatchdog() {
	a.watchdogStartOnce.Do(func() {
		if a.watchdogWakeCh == nil {
			a.watchdogWakeCh = make(chan struct{}, 1)
		}
		if a.watchdogStopCh == nil {
			a.watchdogStopCh = make(chan struct{})
		}
		go a.runWatchdogLoop(a.watchdogStopCh)
	})
}

func (a *App) runWatchdogLoop(stopCh <-chan struct{}) {
	select {
	case <-stopCh:
		return
	case <-a.watchdogWakeCh:
	case <-time.After(15 * time.Second):
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	_, _ = a.RunAutomateWatchdog(ctx, "startup")
	cancel()

	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-stopCh:
			return
		case <-a.watchdogWakeCh:
			tickCtx, tickCancel := context.WithTimeout(context.Background(), 2*time.Minute)
			_, _ = a.RunAutomateWatchdog(tickCtx, "manual")
			tickCancel()
		case <-ticker.C:
			tickCtx, tickCancel := context.WithTimeout(context.Background(), 2*time.Minute)
			_, _ = a.RunAutomateWatchdog(tickCtx, "interval")
			tickCancel()
		}
	}
}

func (a *App) RunAutomateWatchdog(ctx context.Context, trigger string) (WatchdogReport, error) {
	now := a.nowUTC()
	trig := strings.TrimSpace(trigger)
	if trig == "" {
		trig = "interval"
	}
	report := WatchdogReport{
		Timestamp: now.Format(time.RFC3339),
		Trigger:   trig,
	}

	trace := a.StartRunTrace("WATCHDOG", trig, false)

	// 1. Reconcile any active orders (resumes stalled/cold-rebooted downloads & indexing).
	a.mu.RLock()
	activeBefore := 0
	for _, ord := range a.state.AutomateOrders {
		if isAutomateOrderActiveStatus(ord.Status) {
			activeBefore++
		}
	}
	a.mu.RUnlock()
	if err := a.pollActiveAutomateOrders(ctx, now); err == nil && activeBefore > 0 {
		report.ReconciledCount = activeBefore
		report.Actions = append(report.Actions, fmt.Sprintf("Reconciled %d active order(s)", activeBefore))
	}

	// 2. Clear stale Pacer lock & expired cooldowns.
	var clearedLockMsg string
	a.mu.Lock()
	a.pruneAutomateOrderHistoryLocked(now)
	a.pruneAutomateLifecycleLocked(now)
	pacer := &a.state.AutomatePacer
	if pacer.CurrentListID > 0 {
		settleUntil, hasSettle := parseFlexTime(pacer.SettleDeadlineAt)
		if !a.hasActiveOrdersForListLocked(pacer.CurrentListID) || (hasSettle && now.After(settleUntil.Add(10*time.Minute))) {
			clearedID := pacer.CurrentListID
			pacer.CurrentListID = 0
			pacer.CurrentCycleID = ""
			pacer.SettleDeadlineAt = ""
			report.LocksCleared++
			clearedLockMsg = fmt.Sprintf("Cleared stale Pacer lock on list #%d", clearedID)
			report.Actions = append(report.Actions, clearedLockMsg)
		}
	}
	radarrCfg := a.state.Radarr
	ordersSnap := append([]AutomateOrderRecord(nil), a.state.AutomateOrders...)
	a.mu.Unlock()
	if clearedLockMsg != "" {
		trace.Step(clearedLockMsg, "")
	}

	// 3. Reconcile Radarr: delete strictly tagged nexus-automate movies with !hasFile and no active queue/search/order.
	if radarrCfg.Enabled && NormalizeArrURL(radarrCfg.URL) != "" && strings.TrimSpace(radarrCfg.APIKey) != "" {
		_, nexusTagID, tagErr := a.fetchRadarrTagsMap(ctx, trace, radarrCfg)
		if tagErr == nil && nexusTagID > 0 {
			movies, movErr := a.fetchRadarrMoviesAll(ctx, trace, radarrCfg)
			queueItems, qErr := a.fetchRadarrQueue(ctx, trace, radarrCfg)
			cmds, cmdErr := a.fetchRadarrCommands(ctx, trace, radarrCfg)
			if movErr == nil && qErr == nil && cmdErr == nil {
				queuedMovieIDs := make(map[int]bool, len(queueItems))
				for _, qi := range queueItems {
					if qi.MovieID > 0 && isRadarrQueueActiveDownload(qi) {
						queuedMovieIDs[qi.MovieID] = true
					}
				}
				activeRadarrIDs := make(map[int]bool)
				activeTMDBIDs := make(map[int]bool)
				for _, ord := range ordersSnap {
					if isAutomateOrderActiveStatus(ord.Status) {
						if ord.RadarrMovieID > 0 {
							activeRadarrIDs[ord.RadarrMovieID] = true
						}
						if ord.TMDBID > 0 {
							activeTMDBIDs[ord.TMDBID] = true
						}
					}
				}
				for _, m := range movies {
					if !hasArrTag(m.Tags, nexusTagID) || m.HasFile {
						continue
					}
					if queuedMovieIDs[m.ID] || isRadarrMovieCommandActive(cmds, m.ID) || activeRadarrIDs[m.ID] || activeTMDBIDs[m.TMDBID] {
						continue
					}
					delEndpoint := fmt.Sprintf("/api/v3/movie/%d?deleteFiles=true", m.ID)
					if delErr := a.arrDelete(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, delEndpoint); delErr != nil {
						trace.Warn(fmt.Sprintf("Watchdog failed removing orphaned Radarr movie %d", m.ID), delErr.Error())
						continue
					}
					report.OrphansDeleted++
					label := formatMovieTitleYear(m.Title, m.Year)
					msg := fmt.Sprintf("Deleted orphaned %s movie: %s", AutomateTagLabel, label)
					report.Actions = append(report.Actions, msg)
					trace.Step(msg, fmt.Sprintf("radarrMovieId=%d tmdb=%d", m.ID, m.TMDBID))
					a.mu.Lock()
					a.appendAutomateHistoryLocked(now, "watchdog", 0, "Watchdog", m.Title, m.Year, m.TMDBID, fmt.Sprintf("Deleted orphaned %s Radarr movie (no file/queue/order)", AutomateTagLabel), false)
					a.mu.Unlock()
				}
			}
		} else if tagErr != nil {
			trace.Warn("Watchdog skipped Radarr orphan check due to tag lookup error", tagErr.Error())
		}
	}

	a.mu.Lock()
	cp := report
	a.state.LastWatchdogReport = &cp
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()

	trace.Finish(fmt.Sprintf("Watchdog pass completed (reconciled=%d orphans_deleted=%d locks_cleared=%d)", report.ReconciledCount, report.OrphansDeleted, report.LocksCleared), nil)
	return report, nil
}

