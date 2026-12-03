package main

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/events"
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
					if qi.MovieID > 0 {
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

// --- Catalog Event Integration & Household Watched Cleanup Engine ---

// NotifyAutomateCatalogEvent wakes active order monitoring and watched deletion checks when Silo
// emits catalog.library.changed, catalog.item.changed, or scan.completed.
func (a *App) NotifyAutomateCatalogEvent(eventType string) {
	a.mu.RLock()
	hasOrders := len(a.state.AutomateOrders) > 0
	a.mu.RUnlock()
	if !hasOrders {
		return
	}
	a.writeLog("INFO", "AUTOMATE", fmt.Sprintf("Received Silo %s event; waking order monitor", strings.TrimSpace(eventType)), "")
	a.wakeOrderMonitor()
	a.wakeWatchedMonitor()
}

// HandleSiloSessionStopped reacts immediately to Silo session.stopped events.
func (a *App) HandleSiloSessionStopped(hist *events.PlaybackHistoryEntry) {
	a.mu.RLock()
	anyDeleteWatched := false
	for _, r := range a.state.Rules {
		if r != nil && r.AutomateEnabled && r.AutomateDeleteWatched {
			anyDeleteWatched = true
			break
		}
	}
	hasOrders := len(a.state.AutomateOrders) > 0
	a.mu.RUnlock()
	if !anyDeleteWatched || !hasOrders {
		return
	}
	completed := hist != nil && hist.Completed
	a.writeLog("INFO", "AUTOMATE", "Received Silo session.stopped event; scheduling watched sweep", fmt.Sprintf("completed=%v", completed))
	a.wakeWatchedMonitor()
}

func (a *App) StartAutomateWatchedMonitor() {
	a.watchedStartOnce.Do(func() {
		if a.watchedWakeCh == nil {
			a.watchedWakeCh = make(chan struct{}, 1)
		}
		if a.watchedStopCh == nil {
			a.watchedStopCh = make(chan struct{})
		}
		go a.runWatchedMonitorLoop(a.watchedStopCh)
	})
}

func (a *App) runWatchedMonitorLoop(stopCh <-chan struct{}) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-stopCh:
			return
		case <-a.watchedWakeCh:
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			_ = a.RunAutomateWatchedSweep(ctx, "event")
			cancel()
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			_ = a.RunAutomateWatchedSweep(ctx, "sweep")
			cancel()
		}
	}
}

func selectTargetProfilesForMode(mode, selectedProfileID string, profiles []SiloProfileRef) (targetSameAccount []SiloProfileRef, targetExternal []SiloProfileRef) {
	switch mode {
	case AutomateWatchedModeSingleProfile:
		for _, p := range profiles {
			if p.ProfileID == selectedProfileID {
				if p.SameAccount {
					targetSameAccount = append(targetSameAccount, p)
				} else {
					targetExternal = append(targetExternal, p)
				}
				return
			}
		}
		return nil, nil
	case AutomateWatchedModeAllProfiles:
		for _, p := range profiles {
			if p.SameAccount {
				targetSameAccount = append(targetSameAccount, p)
			} else {
				targetExternal = append(targetExternal, p)
			}
		}
		return
	default: // admin_only: use primary SameAccount profile
		for _, p := range profiles {
			if p.SameAccount && p.IsPrimary {
				targetSameAccount = append(targetSameAccount, p)
				return
			}
		}
		for _, p := range profiles {
			if p.SameAccount {
				targetSameAccount = append(targetSameAccount, p)
				return
			}
		}
		return nil, nil
	}
}

func (a *App) evaluateContentWatchedAcrossProfiles(ctx context.Context, trace *RunTrace, mode, selectedProfileID, contentID string, profiles []SiloProfileRef) (bool, error) {
	sameProfs, extProfs := selectTargetProfilesForMode(mode, selectedProfileID, profiles)
	if len(sameProfs)+len(extProfs) == 0 {
		return false, nil
	}

	var extPlayback map[string]time.Time
	if len(extProfs) > 0 {
		pb, err := a.FetchAdminCompletedPlaybackForItem(ctx, trace, contentID)
		if err != nil {
			return false, err
		}
		extPlayback = pb
	}

	if mode == AutomateWatchedModeAllProfiles {
		for _, p := range sameProfs {
			w, _, err := a.FetchProfileCatalogItemWatched(ctx, trace, p.ProfileID, contentID)
			if err != nil {
				return false, err
			}
			if !w {
				return false, nil
			}
		}
		for _, p := range extProfs {
			if _, ok := extPlayback[p.ProfileID]; !ok {
				return false, nil
			}
		}
		return true, nil
	}

	for _, p := range sameProfs {
		w, _, err := a.FetchProfileCatalogItemWatched(ctx, trace, p.ProfileID, contentID)
		if err != nil {
			return false, err
		}
		if w {
			return true, nil
		}
	}
	for _, p := range extProfs {
		if _, ok := extPlayback[p.ProfileID]; ok {
			return true, nil
		}
	}
	return false, nil
}

// RunAutomateWatchedSweep checks completed Automate titles for lists with AutomateDeleteWatched enabled
// against global AutomateWatched settings, manages grace-period countdowns and unwatch reverts,
// and safely deletes grace-expired nexus-automate titles.
func (a *App) RunAutomateWatchedSweep(ctx context.Context, trigger string) error {
	now := a.nowUTC()
	trig := strings.TrimSpace(trigger)
	if trig == "" {
		trig = "sweep"
	}

	a.mu.RLock()
	watchedCfg := normalizeAutomateWatchedSettings(a.state.AutomateWatched)
	radarrCfg := a.state.Radarr
	tzLoc := resolveDateTimeLocation(a.effectiveTimezoneLocked())
	hasSilo := strings.TrimSpace(a.state.SiloAPIKey) != ""
	profiles := append([]SiloProfileRef(nil), a.cachedSiloProfiles...)
	ordersSnap := append([]AutomateOrderRecord(nil), a.state.AutomateOrders...)
	metaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		metaMap[cl.ID] = cl
	}
	listNames := make(map[int]string, len(a.state.Rules))
	deleteWatchedLists := make(map[int]bool, len(a.state.Rules))
	for lid, r := range a.state.Rules {
		if r != nil {
			n, _, _ := resolveAutomateRuleTitle(r, metaMap)
			listNames[lid] = n
			if r.AutomateEnabled && r.AutomateDeleteWatched {
				deleteWatchedLists[lid] = true
			}
		}
	}
	a.mu.RUnlock()

	if !hasSilo {
		return nil
	}

	var hasWatchCandidates bool
	for _, ord := range ordersSnap {
		if (isAutomateOrderCompleteStatus(ord.Status) && deleteWatchedLists[ord.ListID]) ||
			strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete) {
			hasWatchCandidates = true
			break
		}
	}
	if !hasWatchCandidates {
		return nil
	}

	trace := a.StartRunTrace("AUTOMATE", "watched_sweep_"+trig, false)

	if len(profiles) == 0 {
		fetched, pErr := a.FetchAllSiloProfiles(ctx, trace)
		if pErr != nil {
			trace.Warn("Watched sweep failed loading Silo profiles", pErr.Error())
			trace.Finish("Watched sweep skipped (profiles unavailable)", nil)
			return pErr
		}
		profiles = fetched
		a.mu.Lock()
		a.cachedSiloProfiles = append([]SiloProfileRef(nil), profiles...)
		a.mu.Unlock()
	}

	var siloLookup siloMovieCatalogLookup
	siloLookupLoaded := false
	ensureLookup := func() {
		if siloLookupLoaded {
			return
		}
		if lk, err := a.buildSiloMovieCatalogLookup(ctx, trace); err == nil {
			siloLookup = lk
		}
		siloLookupLoaded = true
	}

	changed := false
	var historyEvents []automateHistoryPending
	deletedLists := make(map[int]bool)
	nowStr := now.UTC().Format(time.RFC3339)

	radarrLoaded := false
	var nexusTagID int
	var radarrTagErr error
	var radarrByID map[int]radarrMovieRecord
	var radarrByTMDB map[int]radarrMovieRecord

	loadRadarr := func() bool {
		if radarrLoaded {
			return true
		}
		radarrLoaded = true
		if !radarrCfg.Enabled || NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" {
			return false
		}
		_, nexusTagID, radarrTagErr = a.fetchRadarrTagsMap(ctx, trace, radarrCfg)
		if radarrTagErr != nil {
			trace.Warn("Watched cleanup aborted Radarr deletion due to tag lookup error", radarrTagErr.Error())
			return false
		}
		movies, movErr := a.fetchRadarrMoviesAll(ctx, trace, radarrCfg)
		if movErr != nil {
			trace.Warn("Watched cleanup failed listing Radarr movies", movErr.Error())
			return false
		}
		radarrByID = make(map[int]radarrMovieRecord, len(movies))
		radarrByTMDB = make(map[int]radarrMovieRecord, len(movies))
		for _, m := range movies {
			radarrByID[m.ID] = m
			if m.TMDBID > 0 {
				radarrByTMDB[m.TMDBID] = m
			}
		}
		return true
	}

	debugSim := a.isDebugSimulateEnabled()
	for i := range ordersSnap {
		ord := &ordersSnap[i]
		if !debugSim && isSimulatedOrderRecord(*ord) {
			continue
		}
		isComp := isAutomateOrderCompleteStatus(ord.Status)
		isPendingDel := strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete)
		if !isComp && !isPendingDel {
			continue
		}
		if isComp && !deleteWatchedLists[ord.ListID] {
			continue
		}

		label := formatMovieTitleYear(ord.Title, ord.Year)
		isLabSim := ord.FailureReason == "lab_sim_watched"

		if strings.TrimSpace(ord.SiloContentID) == "" && !isLabSim {
			ensureLookup()
			if ci, found := findMovieInSiloLookup(siloLookup, ord.TMDBID, ord.IMDBID, ord.Title, ord.Year); found {
				ord.SiloContentID = ci.ContentID
				changed = true
			}
		}

		watched := isLabSim
		if !isLabSim && strings.TrimSpace(ord.SiloContentID) != "" {
			w, wErr := a.evaluateContentWatchedAcrossProfiles(ctx, trace, watchedCfg.Mode, watchedCfg.SelectedProfileID, ord.SiloContentID, profiles)
			if wErr != nil {
				trace.Warn(fmt.Sprintf("Watched evaluation failed for %s", label), wErr.Error())
				continue
			}
			watched = w
		}

		if watched {
			if isComp {
				ord.WatchedSatisfiedAt = nowStr
				delAt := now.UTC().Add(time.Duration(watchedCfg.GracePeriodMinutes) * time.Minute)
				ord.DeleteEligibleAt = delAt.Format(time.RFC3339)
				ord.Status = AutomateOrderStatusPendingDelete
				if watchedCfg.GracePeriodMinutes == 0 {
					ord.StatusDetail = fmt.Sprintf("Watched — queued for immediate cleanup: %s", label)
				} else {
					ord.StatusDetail = fmt.Sprintf("Watched — scheduled for deletion at %s: %s", delAt.In(tzLoc).Format("15:04"), label)
				}
				ord.UpdatedAt = nowStr
				changed = true
				historyEvents = append(historyEvents, automateHistoryPending{"watched_cleanup", ord.ListID, ord.Title, ord.Year, ord.TMDBID, ord.StatusDetail})
			}

			delAt, hasDelAt := parseFlexTime(ord.DeleteEligibleAt)
			if ord.Status == AutomateOrderStatusPendingDelete && hasDelAt && !now.UTC().Before(delAt.UTC()) {
				if !strings.HasPrefix(trig, "lab_") && a.isInQuietHours(now) {
					continue
				}
				if isLabSim && ord.RadarrMovieID == 0 {
					ord.Status = AutomateOrderStatusDeleted
					ord.StatusDetail = fmt.Sprintf("Simulated watched cleanup completed for %s", label)
					ord.CompletedAt = nowStr
					ord.UpdatedAt = nowStr
					changed = true
					historyEvents = append(historyEvents, automateHistoryPending{"watched_cleanup", ord.ListID, ord.Title, ord.Year, ord.TMDBID, ord.StatusDetail})
					continue
				}
				if !loadRadarr() || radarrTagErr != nil {
					continue
				}
				radMov, inRadarr := radarrByID[ord.RadarrMovieID]
				if !inRadarr && ord.TMDBID > 0 {
					radMov, inRadarr = radarrByTMDB[ord.TMDBID]
				}
				if !inRadarr {
					ord.Status = AutomateOrderStatusDeleted
					ord.StatusDetail = fmt.Sprintf("Cleaned up %s (already absent from Radarr)", label)
					ord.CompletedAt = nowStr
					ord.UpdatedAt = nowStr
					changed = true
					deletedLists[ord.ListID] = true
					historyEvents = append(historyEvents, automateHistoryPending{"watched_cleanup", ord.ListID, ord.Title, ord.Year, ord.TMDBID, ord.StatusDetail})
					continue
				}
				if nexusTagID <= 0 || !hasArrTag(radMov.Tags, nexusTagID) {
					trace.Warn(fmt.Sprintf("Skipped watched cleanup for %s: missing %s tag", label, AutomateTagLabel), fmt.Sprintf("radarrMovieId=%d", radMov.ID))
					continue
				}
				delEndpoint := fmt.Sprintf("/api/v3/movie/%d?deleteFiles=true", radMov.ID)
				if delErr := a.arrDelete(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, delEndpoint); delErr != nil {
					trace.Error(fmt.Sprintf("Failed watched cleanup Radarr delete for %s", label), delErr.Error())
					continue
				}
				ord.Status = AutomateOrderStatusDeleted
				ord.FailureReason = ""
				ord.StatusDetail = fmt.Sprintf("Deleted %s after watched grace period", label)
				ord.CompletedAt = nowStr
				ord.UpdatedAt = nowStr
				changed = true
				deletedLists[ord.ListID] = true
				historyEvents = append(historyEvents, automateHistoryPending{"watched_cleanup", ord.ListID, ord.Title, ord.Year, ord.TMDBID, ord.StatusDetail})
				trace.Step(fmt.Sprintf("Watched cleanup deleted %s from Radarr", label), fmt.Sprintf("list=#%d radarrMovieId=%d", ord.ListID, radMov.ID))
			}
		} else if isPendingDel && !isLabSim {
			if strings.HasPrefix(ord.SiloContentID, "local-") {
				ord.Status = AutomateOrderStatusCompleteUnmatched
				ord.StatusDetail = fmt.Sprintf("%s indexed in Silo (unmatched local file)", label)
			} else {
				ord.Status = AutomateOrderStatusComplete
				ord.StatusDetail = fmt.Sprintf("%s is ready in Silo", label)
			}
			ord.WatchedSatisfiedAt = ""
			ord.DeleteEligibleAt = ""
			ord.UpdatedAt = nowStr
			changed = true
			historyEvents = append(historyEvents, automateHistoryPending{"watched_cleanup", ord.ListID, ord.Title, ord.Year, ord.TMDBID, "Unmarked as watched — cancelled deletion"})
			trace.Step(fmt.Sprintf("Reverted pending deletion for %s (no longer watched)", label), fmt.Sprintf("list=#%d", ord.ListID))
		}
	}

	if changed {
		a.mu.Lock()
		a.state.AutomateOrders = ordersSnap
		for _, he := range historyEvents {
			a.appendAutomateHistoryLocked(now, he.Kind, he.ListID, listNames[he.ListID], he.Title, he.Year, he.TMDBID, he.Detail, false)
		}
		a.refreshRecentAutomateRunStatsLocked(now)
		a.pruneAutomateLifecycleLocked(now)
		a.cacheEpoch++
		_ = a.saveStateLocked()
		a.mu.Unlock()
	}

	if len(deletedLists) > 0 && hasSilo {
		_ = a.triggerSiloLibraryScan(ctx, trace)
		for listID := range deletedLists {
			go a.syncSingleList(context.Background(), listID, "watched_cleanup")
		}
	}

	trace.Finish("Watched sweep complete", nil)
	return nil
}

// --- Beta / Dev Prerelease Test Lab Helpers ---

func (a *App) LabShiftClock(action string, deltaSeconds int64) (int64, string, error) {
	if !a.isDebugSimulateEnabled() {
		return 0, "", fmt.Errorf("Debug and Simulate mode is disabled")
	}
	a.mu.Lock()
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "reset":
		a.state.LabClockOffsetSec = 0
	case "set":
		a.state.LabClockOffsetSec = deltaSeconds
	default:
		a.state.LabClockOffsetSec += deltaSeconds
	}
	now := a.nowUTCLocked()
	a.pruneAutomateOrderHistoryLocked(now)
	a.pruneAutomateLifecycleLocked(now)
	offset := a.state.LabClockOffsetSec
	a.appendAutomateHistoryLocked(now, "simulated", 0, "Test Lab", "", 0, 0, fmt.Sprintf("Virtual clock adjusted (offset=%ds, virtual_now=%s)", offset, now.Format(time.RFC3339)), true)
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()
	return offset, now.Format(time.RFC3339), nil
}

func (a *App) LabSimulateScenario(ctx context.Context, action string, listID int, tmdbID int) (string, error) {
	if !a.isDebugSimulateEnabled() {
		return "", fmt.Errorf("Debug and Simulate mode is disabled")
	}
	act := strings.ToLower(strings.TrimSpace(action))
	now := a.nowUTC()
	nowStr := now.Format(time.RFC3339)

	a.mu.Lock()
	if listID == 0 {
		for _, r := range a.state.Rules {
			if r != nil && r.AutomateEnabled && r.AutomateConfigured {
				listID = r.ListID
				break
			}
		}
	}
	if listID == 0 && len(a.state.Rules) > 0 {
		for lid := range a.state.Rules {
			listID = lid
			break
		}
	}
	metaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		metaMap[cl.ID] = cl
	}
	listName := fmt.Sprintf("List #%d", listID)
	automateID := 1
	if r := a.state.Rules[listID]; r != nil {
		listName, _, _ = resolveAutomateRuleTitle(r, metaMap)
		if r.AutomateID > 0 {
			automateID = r.AutomateID
		}
	}
	watchedCfg := normalizeAutomateWatchedSettings(a.state.AutomateWatched)
	tzLoc := resolveDateTimeLocation(a.effectiveTimezoneLocked())

	findOrder := func(matchStatus func(string) bool) *AutomateOrderRecord {
		for i := len(a.state.AutomateOrders) - 1; i >= 0; i-- {
			ord := &a.state.AutomateOrders[i]
			if listID != 0 && ord.ListID != listID {
				continue
			}
			if tmdbID != 0 && ord.TMDBID != tmdbID {
				continue
			}
			if matchStatus(ord.Status) {
				return ord
			}
		}
		return nil
	}

	var resultMsg string
	switch act {
	case "zero_releases":
		ord := findOrder(func(s string) bool { return isAutomateOrderActiveStatus(s) })
		if ord == nil {
			simID := tmdbID
			if simID == 0 {
				simID = 990001
			}
			newOrd := AutomateOrderRecord{
				ID:            fmt.Sprintf("sim-%d-%d", listID, simID),
				ListID:        listID,
				AutomateID:    automateID,
				CycleID:       "lab-sim",
				Title:         "Simulated Unavailable Noir",
				Year:          1949,
				TMDBID:        simID,
				Status:        AutomateOrderStatusUnavailable,
				StatusDetail:  "Title Simulated Unavailable Noir (1949) was not available (simulated 0 releases)",
				FailureReason: "0 releases found (simulated)",
				Simulated:     true,
				OrderedAt:     nowStr,
				CompletedAt:   nowStr,
				UpdatedAt:     nowStr,
			}
			a.recordAutomateOrderLifecycleLocked(newOrd, now)
			a.setTMDBCooldownLocked(simID, now, automateUnavailableCooldownDur)
			a.appendAutomateHistoryLocked(now, "unavailable", listID, listName, newOrd.Title, newOrd.Year, simID, newOrd.StatusDetail, true)
			resultMsg = "Simulated 0-release unavailable outcome + 7d cooldown"
		} else {
			label := formatMovieTitleYear(ord.Title, ord.Year)
			ord.Status = AutomateOrderStatusUnavailable
			ord.StatusDetail = fmt.Sprintf("Title %s was not available (simulated 0 releases)", label)
			ord.FailureReason = "0 releases found (simulated)"
			ord.Simulated = true
			ord.CompletedAt = nowStr
			ord.UpdatedAt = nowStr
			a.markOrderHistoryOutcomeLocked(ord.ListID, ord.TMDBID, ord.CycleID, AutomateOrderStatusUnavailable)
			a.setTMDBCooldownLocked(ord.TMDBID, now, automateUnavailableCooldownDur)
			a.appendAutomateHistoryLocked(now, "unavailable", ord.ListID, listName, ord.Title, ord.Year, ord.TMDBID, ord.StatusDetail, true)
			resultMsg = fmt.Sprintf("Simulated 0 releases for %s (quota slot freed)", label)
		}
	case "sabnzbd_fail":
		ord := findOrder(func(s string) bool { return isAutomateOrderActiveStatus(s) })
		if ord == nil {
			simID := 990002
			newOrd := AutomateOrderRecord{
				ID:            fmt.Sprintf("sim-%d-%d", listID, simID),
				ListID:        listID,
				AutomateID:    automateID,
				CycleID:       "lab-sim",
				Attempt:       3,
				Title:         "Simulated Failed Unpack",
				Year:          1955,
				TMDBID:        simID,
				Status:        AutomateOrderStatusFailed,
				StatusDetail:  "Simulated Failed Unpack (1955) failed (SABnzbd unpack failed)",
				FailureReason: "SABnzbd unpack failed (simulated)",
				Simulated:     true,
				OrderedAt:     nowStr,
				CompletedAt:   nowStr,
				UpdatedAt:     nowStr,
			}
			a.recordAutomateOrderLifecycleLocked(newOrd, now)
			a.appendAutomateHistoryLocked(now, "failed", listID, listName, newOrd.Title, newOrd.Year, simID, newOrd.StatusDetail, true)
			resultMsg = "Simulated SABnzbd unpack failure"
		} else {
			label := formatMovieTitleYear(ord.Title, ord.Year)
			ord.Attempt = 3
			ord.Status = AutomateOrderStatusFailed
			ord.StatusDetail = fmt.Sprintf("%s failed (SABnzbd unpack failed - simulated)", label)
			ord.FailureReason = "SABnzbd unpack failed (simulated)"
			ord.Simulated = true
			ord.CompletedAt = nowStr
			ord.UpdatedAt = nowStr
			a.markOrderHistoryOutcomeLocked(ord.ListID, ord.TMDBID, ord.CycleID, AutomateOrderStatusFailed)
			a.appendAutomateHistoryLocked(now, "failed", ord.ListID, listName, ord.Title, ord.Year, ord.TMDBID, ord.StatusDetail, true)
			resultMsg = fmt.Sprintf("Simulated SABnzbd failure for %s", label)
		}
	case "complete_unmatched":
		ord := findOrder(func(s string) bool { return isAutomateOrderActiveStatus(s) })
		if ord == nil {
			simID := 990003
			newOrd := AutomateOrderRecord{
				ID:            fmt.Sprintf("sim-%d-%d", listID, simID),
				ListID:        listID,
				AutomateID:    automateID,
				CycleID:       "lab-sim",
				Title:         "Simulated Local Noir",
				Year:          1957,
				TMDBID:        simID,
				SiloContentID: fmt.Sprintf("local-sim-%d", simID),
				Status:        AutomateOrderStatusCompleteUnmatched,
				StatusDetail:  "Simulated Local Noir (1957) indexed in Silo (unmatched local file)",
				ProgressPct:   100,
				Simulated:     true,
				OrderedAt:     nowStr,
				CompletedAt:   nowStr,
				UpdatedAt:     nowStr,
			}
			a.recordAutomateOrderLifecycleLocked(newOrd, now)
			a.appendAutomateHistoryLocked(now, "simulated", listID, listName, newOrd.Title, newOrd.Year, simID, newOrd.StatusDetail, true)
			resultMsg = "Simulated unmatched local-* completion"
		} else {
			label := formatMovieTitleYear(ord.Title, ord.Year)
			ord.Status = AutomateOrderStatusCompleteUnmatched
			ord.SiloContentID = fmt.Sprintf("local-sim-%d", ord.TMDBID)
			ord.ProgressPct = 100
			ord.StatusDetail = fmt.Sprintf("%s indexed in Silo (unmatched local file - simulated)", label)
			ord.Simulated = true
			ord.CompletedAt = nowStr
			ord.UpdatedAt = nowStr
			a.markOrderHistoryOutcomeLocked(ord.ListID, ord.TMDBID, ord.CycleID, AutomateOrderStatusCompleteUnmatched)
			a.appendAutomateHistoryLocked(now, "simulated", ord.ListID, listName, ord.Title, ord.Year, ord.TMDBID, ord.StatusDetail, true)
			resultMsg = fmt.Sprintf("Simulated unmatched completion for %s", label)
		}
	case "mark_watched":
		graceLabel := formatGraceDurationLabel(watchedCfg.GracePeriodMinutes)
		ord := findOrder(func(s string) bool { return isAutomateOrderCompleteStatus(s) })
		if ord == nil {
			simID := 990004
			delAt := now.UTC().Add(time.Duration(watchedCfg.GracePeriodMinutes) * time.Minute)
			newOrd := AutomateOrderRecord{
				ID:                 fmt.Sprintf("sim-%d-%d", listID, simID),
				ListID:             listID,
				AutomateID:         automateID,
				CycleID:            "lab-sim",
				Title:              "Simulated Watched Film",
				Year:               1954,
				TMDBID:             simID,
				SiloContentID:      fmt.Sprintf("movie-tmdb-%d", simID),
				Status:             AutomateOrderStatusPendingDelete,
				StatusDetail:       fmt.Sprintf("Watched (simulated) — scheduled for deletion at %s", delAt.In(tzLoc).Format("15:04")),
				FailureReason:      "lab_sim_watched",
				ProgressPct:        100,
				Simulated:          true,
				OrderedAt:          nowStr,
				CompletedAt:        nowStr,
				WatchedSatisfiedAt: nowStr,
				DeleteEligibleAt:   delAt.Format(time.RFC3339),
				UpdatedAt:          nowStr,
			}
			a.recordAutomateOrderLifecycleLocked(newOrd, now)
			a.appendAutomateHistoryLocked(now, "simulated", listID, listName, newOrd.Title, newOrd.Year, simID, newOrd.StatusDetail, true)
			resultMsg = fmt.Sprintf("Simulated watched mark on %s (%s grace)", newOrd.Title, graceLabel)
		} else {
			label := formatMovieTitleYear(ord.Title, ord.Year)
			delAt := now.UTC().Add(time.Duration(watchedCfg.GracePeriodMinutes) * time.Minute)
			ord.Status = AutomateOrderStatusPendingDelete
			ord.FailureReason = "lab_sim_watched"
			ord.Simulated = true
			ord.WatchedSatisfiedAt = nowStr
			ord.DeleteEligibleAt = delAt.Format(time.RFC3339)
			ord.StatusDetail = fmt.Sprintf("Watched (simulated) — scheduled for deletion at %s: %s", delAt.In(tzLoc).Format("15:04"), label)
			ord.UpdatedAt = nowStr
			a.appendAutomateHistoryLocked(now, "simulated", ord.ListID, listName, ord.Title, ord.Year, ord.TMDBID, ord.StatusDetail, true)
			resultMsg = fmt.Sprintf("Marked %s as watched (%s grace)", label, graceLabel)
		}
	case "fast_forward_grace":
		var earliest time.Time
		for _, ord := range a.state.AutomateOrders {
			if strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete) {
				if ts, ok := parseFlexTime(ord.DeleteEligibleAt); ok {
					if earliest.IsZero() || ts.Before(earliest) {
						earliest = ts
					}
				}
			}
		}
		if earliest.IsZero() {
			resultMsg = "No pending_delete titles in queue; advancing virtual clock +24h"
			a.state.LabClockOffsetSec += 24 * 3600
		} else {
			delta := earliest.Sub(now) + 60*time.Second
			if delta < 60*time.Second {
				delta = 60 * time.Second
			}
			a.state.LabClockOffsetSec += int64(delta.Seconds())
			resultMsg = fmt.Sprintf("Fast-forwarded virtual clock +%dm past grace deadline", int(delta.Minutes()))
		}
		a.appendAutomateHistoryLocked(a.nowUTCLocked(), "simulated", listID, listName, "", 0, 0, resultMsg, true)
	default:
		a.mu.Unlock()
		if act == "run_watchdog" {
			rep, err := a.RunAutomateWatchdog(ctx, "lab_watchdog")
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Watchdog completed (reconciled=%d, orphans_deleted=%d, locks_cleared=%d)", rep.ReconciledCount, rep.OrphansDeleted, rep.LocksCleared), nil
		}
		return "", fmt.Errorf("unknown simulation action %q", action)
	}

	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()

	if act == "fast_forward_grace" || act == "mark_watched" {
		_ = a.RunAutomateWatchedSweep(ctx, "lab_"+act)
	}
	return resultMsg, nil
}

// DeleteAllTaggedMovies deletes all nexus-automate tagged titles across every tracked list and Radarr,
// then clears all Automate orders, quotas, cooldowns, pacer state, and last run summaries.
func (a *App) DeleteAllTaggedMovies(ctx context.Context) ([]AutomateTaggedMovie, error) {
	if !a.isDebugSimulateEnabled() {
		return nil, fmt.Errorf("Debug and Simulate mode is disabled")
	}
	trace := a.StartRunTrace("AUTOMATE", "beta_delete_all_tagged", false)

	a.mu.RLock()
	radarrCfg := a.state.Radarr
	listSet := make(map[int]bool)
	for lid := range a.state.Rules {
		if a.state.Rules[lid] != nil && (a.state.Rules[lid].AutomateEnabled || a.state.Rules[lid].AutomateConfigured) {
			listSet[lid] = true
		}
	}
	for lid := range a.state.AutomateOrderHistory {
		listSet[lid] = true
	}
	for _, ord := range a.state.AutomateOrders {
		listSet[ord.ListID] = true
	}
	a.mu.RUnlock()

	var allDeleted []AutomateTaggedMovie
	seenRadarr := make(map[int]bool)
	for lid := range listSet {
		res, err := a.DeleteListTaggedMovies(ctx, lid)
		if err != nil {
			trace.Finish("Failed deleting tagged movies for all lists", err)
			return allDeleted, err
		}
		for _, m := range res {
			if !seenRadarr[m.RadarrMovieID] {
				seenRadarr[m.RadarrMovieID] = true
				allDeleted = append(allDeleted, m)
			}
		}
	}

	if radarrCfg.Enabled && NormalizeArrURL(radarrCfg.URL) != "" && strings.TrimSpace(radarrCfg.APIKey) != "" {
		if _, tagID, err := a.fetchRadarrTagsMap(ctx, trace, radarrCfg); err == nil && tagID > 0 {
			if movies, mErr := a.fetchRadarrMoviesAll(ctx, trace, radarrCfg); mErr == nil {
				for _, m := range movies {
					if !hasArrTag(m.Tags, tagID) || seenRadarr[m.ID] {
						continue
					}
					delEndpoint := fmt.Sprintf("/api/v3/movie/%d?deleteFiles=true", m.ID)
					if dErr := a.arrDelete(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, delEndpoint); dErr == nil {
						seenRadarr[m.ID] = true
						allDeleted = append(allDeleted, AutomateTaggedMovie{
							RadarrMovieID: m.ID,
							TMDBID:        m.TMDBID,
							Title:         strings.TrimSpace(m.Title),
							Year:          m.Year,
						})
					}
				}
			}
		}
	}

	now := a.nowUTC()
	a.mu.Lock()
	a.state.AutomateOrders = nil
	a.state.AutomateOrderHistory = make(map[int][]AutomateOrderEntry)
	a.state.AutomateUnavailableCooldowns = make(map[int]string)
	a.state.AutomateListExhausted = make(map[int]bool)
	a.state.AutomatePacer = AutomatePacerState{
		ActiveCycleReplacements: make(map[string]int),
	}
	a.state.LastAutomateRun = nil
	a.state.RecentAutomateRuns = nil
	a.appendAutomateHistoryLocked(now, "deleted", 0, "All Automate Lists", "", 0, 0, fmt.Sprintf("Cleared all (%d) %s movie(s) and reset all Automate state", len(allDeleted), AutomateTagLabel), false)
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()

	trace.Finish(fmt.Sprintf("Deleted %d %s movie(s) across all Automate lists", len(allDeleted), AutomateTagLabel), nil)
	return allDeleted, nil
}

func formatGraceDurationLabel(mins int) string {
	if mins <= 0 {
		return "0m"
	}
	if mins >= 60 && mins%60 == 0 {
		return fmt.Sprintf("%dh", mins/60)
	}
	return fmt.Sprintf("%dm", mins)
}

func isSimulatedOrderRecord(ord AutomateOrderRecord) bool {
	return ord.Simulated ||
		strings.HasPrefix(ord.ID, "sim-") ||
		ord.CycleID == "lab-sim" ||
		strings.HasPrefix(ord.SiloContentID, "local-sim-") ||
		ord.FailureReason == "lab_sim_watched"
}

func isSimulatedOrderEntry(ent AutomateOrderEntry) bool {
	return ent.Simulated || ent.CycleID == "lab-sim"
}

func isSimulatedHistoryEntry(ent AutomateHistoryEntry) bool {
	return ent.Simulated || strings.EqualFold(ent.Kind, "simulated")
}

// purgeSimulatedAutomateDataLocked removes simulated records from AutomateOrders and AutomateOrderHistory
// (for targetListIDs if non-nil, or all lists when nil), and optionally from AutomateHistory.
func (a *App) purgeSimulatedAutomateDataLocked(targetListIDs map[int]bool, includeHistory bool) (int, int) {
	removedOrders := 0
	if len(a.state.AutomateOrders) > 0 {
		kept := a.state.AutomateOrders[:0]
		for _, ord := range a.state.AutomateOrders {
			inTarget := targetListIDs == nil || targetListIDs[ord.ListID]
			if inTarget && isSimulatedOrderRecord(ord) {
				removedOrders++
				continue
			}
			kept = append(kept, ord)
		}
		if removedOrders > 0 {
			a.state.AutomateOrders = append([]AutomateOrderRecord(nil), kept...)
		}
	}

	removedOrderEntries := 0
	for lid, entries := range a.state.AutomateOrderHistory {
		if targetListIDs != nil && !targetListIDs[lid] {
			continue
		}
		kept := entries[:0]
		dropped := 0
		for _, ent := range entries {
			if isSimulatedOrderEntry(ent) {
				dropped++
				continue
			}
			kept = append(kept, ent)
		}
		if dropped > 0 {
			removedOrderEntries += dropped
			if len(kept) == 0 {
				delete(a.state.AutomateOrderHistory, lid)
			} else {
				a.state.AutomateOrderHistory[lid] = append([]AutomateOrderEntry(nil), kept...)
			}
		}
	}

	removedHist := 0
	if includeHistory && len(a.state.AutomateHistory) > 0 {
		kept := a.state.AutomateHistory[:0]
		for _, ent := range a.state.AutomateHistory {
			inTarget := targetListIDs == nil || targetListIDs[ent.ListID]
			if inTarget && isSimulatedHistoryEntry(ent) {
				removedHist++
				continue
			}
			kept = append(kept, ent)
		}
		if removedHist > 0 {
			a.state.AutomateHistory = append([]AutomateHistoryEntry(nil), kept...)
		}
	}

	if includeHistory && targetListIDs == nil {
		if len(a.state.LabSimulatedWatches) > 0 {
			a.state.LabSimulatedWatches = make(map[string]map[string]string)
		}
		if len(a.state.RecentAutomateRuns) > 0 {
			keptRuns := a.state.RecentAutomateRuns[:0]
			for _, run := range a.state.RecentAutomateRuns {
				if isSimulatedRunSummary(run) {
					continue
				}
				keptRuns = append(keptRuns, run)
			}
			a.state.RecentAutomateRuns = append([]AutomateRunSummary(nil), keptRuns...)
		}
		if a.state.LastAutomateRun != nil && isSimulatedRunSummary(*a.state.LastAutomateRun) {
			if len(a.state.RecentAutomateRuns) > 0 {
				a.state.LastAutomateRun = cloneAutomateRunSummary(&a.state.RecentAutomateRuns[0])
			} else {
				a.state.LastAutomateRun = nil
			}
		}
	}
	return removedOrders + removedOrderEntries, removedHist
}

// ClearSimulatedAutomateData purges all simulated orders, quota history, and Test Lab history entries.
func (a *App) ClearSimulatedAutomateData() (int, int, error) {
	if !a.isDebugSimulateEnabled() {
		return 0, 0, fmt.Errorf("Debug and Simulate mode is disabled")
	}
	a.mu.Lock()
	ordersPurged, histPurged := a.purgeSimulatedAutomateDataLocked(nil, true)
	a.cacheEpoch++
	err := a.saveStateLocked()
	a.mu.Unlock()
	if err != nil {
		return ordersPurged, histPurged, err
	}
	a.writeLog("INFO", "AUTOMATE", fmt.Sprintf("Cleared simulated Automate data (orders=%d, history=%d)", ordersPurged, histPurged), "")
	return ordersPurged, histPurged, nil
}
