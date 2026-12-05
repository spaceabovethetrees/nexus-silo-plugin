package main

import (
	"context"
	"encoding/json"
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
	a.ensureLifecycleInit()
	a.pacerStartOnce.Do(func() {
		if a.pacerWakeCh == nil {
			a.pacerWakeCh = make(chan struct{}, 1)
		}
		if a.pacerStopCh == nil {
			a.pacerStopCh = make(chan struct{})
		}
		a.bgWG.Add(1)
		go a.runPacerLoop(a.pacerStopCh)
	})
}

func (a *App) runPacerLoop(stopCh <-chan struct{}) {
	defer a.bgWG.Done()
	rootCtx := a.rootContext()
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	select {
	case <-stopCh:
		return
	case <-rootCtx.Done():
		return
	case <-a.pacerWakeCh:
	case <-time.After(25 * time.Second):
	}

	for {
		ctx, cancel := context.WithTimeout(rootCtx, 5*time.Minute)
		a.runPacerTick(ctx, a.nowUTC())
		cancel()

		select {
		case <-stopCh:
			return
		case <-rootCtx.Done():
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

func computeAdaptivePacerGapInTZ(nowUTC time.Time, cfg AutomateGlobalConfig, remainingReadyLists int, totalRemainingEstSec float64, tzName string) time.Duration {
	if remainingReadyLists <= 0 {
		remainingReadyLists = 1
	}
	active, nextStartUTC, endUTC := computeQuietHoursBoundsInTZ(nowUTC, cfg, tzName)
	if active {
		if !endUTC.IsZero() && endUTC.After(nowUTC) {
			return endUTC.Sub(nowUTC)
		}
		return 60 * time.Minute
	}
	var avail time.Duration
	if cfg.PauseEnabled && !nextStartUTC.IsZero() && nextStartUTC.After(nowUTC) {
		avail = nextStartUTC.Sub(nowUTC)
	} else {
		// Quiet Hours OFF -> full 24h active window.
		avail = 24 * time.Hour
	}
	idle := avail - time.Duration(totalRemainingEstSec)*time.Second
	if idle < 0 {
		idle = 0
	}
	gap := idle / time.Duration(remainingReadyLists)
	if gap < 5*time.Minute {
		gap = 5 * time.Minute
	}
	if gap > 360*time.Minute {
		gap = 360 * time.Minute
	}
	return gap
}

func computePacerGap(nowUTC time.Time, cfg AutomateGlobalConfig, remainingReadyLists int) time.Duration {
	return computeAdaptivePacerGapInTZ(nowUTC, cfg, remainingReadyLists, 0, "")
}

func computePacerGapInTZ(nowUTC time.Time, cfg AutomateGlobalConfig, remainingReadyLists int, tzName string) time.Duration {
	return computeAdaptivePacerGapInTZ(nowUTC, cfg, remainingReadyLists, 0, tzName)
}

func (a *App) computeListEngagementScoreLocked(rule *ListSyncRule, now time.Time) (score int, pendingCleanupCount int) {
	if rule == nil {
		return 0, 0
	}
	listID := rule.ListID
	for _, ord := range a.state.AutomateOrders {
		if ord.ListID != listID {
			continue
		}
		if strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete) {
			pendingCleanupCount++
		}
	}

	todayUTC := now.UTC().Truncate(24 * time.Hour)
	var watched24h, watched7d, watched30d, watchedAll, delivRecent int
	watchedAll += a.state.AutomateStats.ArchiveListAllTime[listID].WatchedCount
	for dayKey, byList := range a.state.AutomateStats.DailyByList {
		cnt, ok := byList[listID]
		if !ok {
			continue
		}
		t, err := time.Parse("2006-01-02", dayKey)
		if err != nil {
			continue
		}
		daysDiff := int(todayUTC.Sub(t.UTC()).Hours() / 24)
		if daysDiff >= 0 && daysDiff < 14 {
			delivRecent += cnt.DeliveredCount
		}
		if cnt.WatchedCount <= 0 {
			continue
		}
		watchedAll += cnt.WatchedCount
		if daysDiff >= 0 && daysDiff < 30 {
			watched30d += cnt.WatchedCount
		}
		if daysDiff >= 0 && daysDiff < 7 {
			watched7d += cnt.WatchedCount
		}
		if daysDiff == 0 {
			watched24h += cnt.WatchedCount
		}
	}
	score = watched24h*100 + watched7d*25 + watched30d*5 + watchedAll + pendingCleanupCount*40
	if rule.AutomateDeleteWatched {
		score += 10
	}
	// Lists with >=3 delivered titles and zero watched titles over 30d drift lower in daily priority.
	if watched30d == 0 && delivRecent >= 3 {
		score -= 30
	}
	return score, pendingCleanupCount
}

func (a *App) findSoonestPendingWatchedCleanupLocked(now time.Time) (time.Time, bool) {
	var soonest time.Time
	found := false
	for _, ord := range a.state.AutomateOrders {
		if !strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete) {
			continue
		}
		delAt, ok := parseFlexTime(ord.DeleteEligibleAt)
		if !ok || !delAt.UTC().After(now.UTC()) {
			continue
		}
		if !found || delAt.UTC().Before(soonest) {
			soonest = delAt.UTC()
			found = true
		}
	}
	return soonest, found
}

func (a *App) promoteYesterdayCarryOverLocked(now time.Time, loc *time.Location) []int {
	if a.state.PendingCarryOver == nil {
		a.state.PendingCarryOver = make(map[int]bool)
	}
	todayLocal := now.In(loc).Format("2006-01-02")
	prevDay := strings.TrimSpace(a.state.AutomatePacer.LastActiveWindowDay)
	a.state.AutomatePacer.LastActiveWindowDay = todayLocal
	if prevDay == "" || prevDay == todayLocal {
		return nil
	}
	var promoted []int
	for _, r := range a.state.Rules {
		if r == nil || !r.AutomateEnabled || !r.AutomateConfigured {
			continue
		}
		if a.state.AutomateListExhausted[r.ListID] {
			continue
		}
		dailyLimit := normalizeListDailyLimit(r.AutomateDailyLimit)
		if a.CountEffectiveOrdersLocked(r.ListID, now) >= dailyLimit {
			delete(a.state.PendingCarryOver, r.ListID)
			continue
		}
		if !a.state.PendingCarryOver[r.ListID] {
			a.state.PendingCarryOver[r.ListID] = true
			promoted = append(promoted, r.ListID)
		}
	}
	sort.Ints(promoted)
	return promoted
}

func advancePastQuietHoursInTZ(targetUTC time.Time, cfg AutomateGlobalConfig, tzName string) time.Time {
	if !cfg.PauseEnabled {
		return targetUTC
	}
	active, _, endUTC := computeQuietHoursBoundsInTZ(targetUTC, cfg, tzName)
	if active && !endUTC.IsZero() && endUTC.After(targetUTC) {
		return endUTC
	}
	return targetUTC
}

func (a *App) runPacerTick(ctx context.Context, now time.Time) {
	a.mu.Lock()
	cfg := normalizeAutomateGlobalConfig(a.state.AutomateConfig)
	radarrCfg := a.state.Radarr

	if !radarrCfg.Enabled || NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" {
		a.mu.Unlock()
		return
	}

	tzName := a.effectiveTimezoneLocked()
	loc := resolveDateTimeLocation(tzName)
	promotedCarry := a.promoteYesterdayCarryOverLocked(now, loc)

	qhActive := a.isInQuietHoursLocked(now)
	pacer := &a.state.AutomatePacer
	if pacer.QuietHoursActiveTracked == nil || *pacer.QuietHoursActiveTracked != qhActive {
		prevTracked := pacer.QuietHoursActiveTracked != nil && *pacer.QuietHoursActiveTracked
		pacer.QuietHoursActiveTracked = boolPtr(qhActive)
		if qhActive {
			_, _, endUTC := computeQuietHoursBoundsInTZ(now, cfg, tzName)
			endTxt := endUTC.In(loc).Format("15:04")
			qhMsg := fmt.Sprintf("Quiet Hours active — Automate paused until %s", endTxt)
			a.appendAutomateHistoryLocked(now, "quiet_hours", 0, "Quiet Hours", "", 0, 0, qhMsg)
			if a.eventStore != nil {
				a.eventStore.RecordEvent(LedgerEvent{
					DedupeKey:   fmt.Sprintf("quiet_hours:enter:%s", now.UTC().Format("2006-01-02T15")),
					Module:      "nexus_automate",
					Provider:    "radarr",
					MediaType:   "movie",
					Category:    "quiet_hours",
					Severity:    "info",
					Summary:     qhMsg,
					TimestampMs: now.UTC().UnixMilli(),
				})
			}
		} else if prevTracked {
			resMsg := "Quiet Hours ended — Automate resumed"
			a.appendAutomateHistoryLocked(now, "quiet_hours", 0, "Quiet Hours", "", 0, 0, resMsg)
			if a.eventStore != nil {
				a.eventStore.RecordEvent(LedgerEvent{
					DedupeKey:   fmt.Sprintf("quiet_hours:exit:%s", now.UTC().Format("2006-01-02T15")),
					Module:      "nexus_automate",
					Provider:    "radarr",
					MediaType:   "movie",
					Category:    "quiet_hours",
					Severity:    "info",
					Summary:     resMsg,
					TimestampMs: now.UTC().UnixMilli(),
				})
			}
		}
	}

	if qhActive {
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()

	// Gate pacer execution on all 3 required Automate providers (SABnzbd, Radarr, Sonarr).
	if fs := a.EvaluateAndApplyFailSafe(ctx, "pacer_tick"); fs.Active {
		return
	}

	a.mu.Lock()
	cfg = normalizeAutomateGlobalConfig(a.state.AutomateConfig)
	radarrCfg = a.state.Radarr
	tzName = a.effectiveTimezoneLocked()
	loc = resolveDateTimeLocation(tzName)
	pacer = &a.state.AutomatePacer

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
		pacer.ActiveEstimatedRemainingSec = 0
	}

	if nextPass, okNext := parseFlexTime(pacer.NextListEligibleAt); okNext && now.Before(nextPass) {
		a.mu.Unlock()
		return
	}

	if rem, cd := a.serviceCooldownRemaining("radarr"); cd {
		pacer.NextListEligibleAt = now.UTC().Add(rem).Format(time.RFC3339)
		a.mu.Unlock()
		return
	}
	if rem, cd := a.serviceCooldownRemaining("silo"); cd {
		pacer.NextListEligibleAt = now.UTC().Add(rem).Format(time.RFC3339)
		a.mu.Unlock()
		return
	}

	a.pruneAutomateOrderHistoryLocked(now)
	a.pruneAutomateLifecycleLocked(now)

	globalLimit := normalizeGlobalDailyLimit(radarrCfg.GlobalDailyMovieLimit)
	globalUsed := a.countGlobalRecentAutomateOrdersLocked("movie", now)
	globalRemaining := globalLimit - globalUsed
	if globalRemaining < 0 {
		globalRemaining = 0
	}
	if globalRemaining <= 0 {
		// Mark unserved active lists with remaining list quota as PendingCarryOver for priority on unlock.
		for _, r := range a.state.Rules {
			if r != nil && r.AutomateEnabled && r.AutomateConfigured && !a.state.AutomateListExhausted[r.ListID] {
				if a.CountEffectiveOrdersLocked(r.ListID, now) < normalizeListDailyLimit(r.AutomateDailyLimit) {
					if a.state.PendingCarryOver == nil {
						a.state.PendingCarryOver = make(map[int]bool)
					}
					a.state.PendingCarryOver[r.ListID] = true
				}
			}
		}
		nextUnlock := now.UTC().Add(60 * time.Minute)
		if oldestGlobal, okOld := a.oldestGlobalRecentAutomateOrderLocked("movie", now); okOld {
			candUnlock := oldestGlobal.Add(automateQuotaWindow)
			if candUnlock.After(now.UTC()) {
				nextUnlock = candUnlock
			} else {
				nextUnlock = now.UTC().Add(1 * time.Minute)
			}
		}
		nextUnlock = advancePastQuietHoursInTZ(nextUnlock, cfg, tzName)
		pacer.NextListEligibleAt = nextUnlock.UTC().Format(time.RFC3339)
		a.mu.Unlock()
		if a.eventStore != nil {
			a.eventStore.RecordEvent(LedgerEvent{
				DedupeKey:   fmt.Sprintf("quota_stop:global:%s", now.UTC().Format("2006-01-02T15")),
				Module:      "nexus_automate",
				Provider:    "radarr",
				MediaType:   "movie",
				Category:    "quota",
				Severity:    "info",
				Summary:     fmt.Sprintf("Global daily quota exhausted (%d/%d); next unlock %s", globalUsed, globalLimit, nextUnlock.In(loc).Format("15:04")),
				TimestampMs: now.UTC().UnixMilli(),
				StatsDelta:  &LedgerStatsDelta{QuotaStopCount: 1},
			})
		}
		return
	}

	type readyCandidate struct {
		rule        ListSyncRule
		lastRun     time.Time
		title       string
		needed      int
		estJobSec   float64
		perTitleSec float64
		carryOver   bool
		engagement  int
		hasCleanup  bool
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
	var soonestListUnlock time.Time
	hasSoonestListUnlock := false
	totalDemand := 0
	for _, r := range a.state.Rules {
		if r == nil || !r.AutomateEnabled || !r.AutomateConfigured {
			continue
		}
		if a.state.AutomateListExhausted[r.ListID] {
			delete(a.state.PendingCarryOver, r.ListID)
			continue
		}
		dailyLimit := normalizeListDailyLimit(r.AutomateDailyLimit)
		used := a.CountEffectiveOrdersLocked(r.ListID, now)
		needed := dailyLimit - used
		if needed <= 0 {
			delete(a.state.PendingCarryOver, r.ListID)
			if oldestL, okL := a.oldestRecentAutomateOrderLocked(r.ListID, now); okL {
				u := oldestL.Add(automateQuotaWindow)
				if u.After(now.UTC()) && (!hasSoonestListUnlock || u.Before(soonestListUnlock)) {
					soonestListUnlock = u
					hasSoonestListUnlock = true
				}
			}
			continue
		}
		totalDemand += needed
		if globalRemaining < needed {
			needed = globalRemaining
		}
		if needed <= 0 || a.hasActiveOrdersForListLocked(r.ListID) {
			continue
		}
		title, _, _ := resolveAutomateRuleTitle(r, metaMap)
		estSec, perTitleSec := a.estimateListJobSecondsLocked(r.ListID, needed)
		engScore, pendingDelCnt := a.computeListEngagementScoreLocked(r, now)
		ready = append(ready, readyCandidate{
			rule:        *r,
			lastRun:     lastRunByList[r.ListID],
			title:       title,
			needed:      needed,
			estJobSec:   estSec,
			perTitleSec: perTitleSec,
			carryOver:   a.state.PendingCarryOver[r.ListID],
			engagement:  engScore,
			hasCleanup:  pendingDelCnt > 0,
		})
	}
	if len(ready) == 0 {
		if hasSoonestListUnlock {
			nextUnlock := advancePastQuietHoursInTZ(soonestListUnlock, cfg, tzName)
			pacer.NextListEligibleAt = nextUnlock.UTC().Format(time.RFC3339)
		} else if nextExisting, okEx := parseFlexTime(pacer.NextListEligibleAt); !okEx || !nextExisting.After(now.UTC()) {
			nextUnlock := advancePastQuietHoursInTZ(now.UTC().Add(30*time.Minute), cfg, tzName)
			pacer.NextListEligibleAt = nextUnlock.UTC().Format(time.RFC3339)
		}
		a.mu.Unlock()
		return
	}

	sort.Slice(ready, func(i, j int) bool {
		ui := ready[i].rule.AutomateUserPriorityRank
		uj := ready[j].rule.AutomateUserPriorityRank
		if ui != uj {
			return ui > uj
		}
		if ready[i].carryOver != ready[j].carryOver {
			return ready[i].carryOver
		}
		pi := normalizeAutomatePriority(ready[i].rule.AutomatePriority)
		pj := normalizeAutomatePriority(ready[j].rule.AutomatePriority)
		if pi != pj {
			return pi > pj
		}
		if ready[i].hasCleanup != ready[j].hasCleanup {
			return ready[i].hasCleanup
		}
		if ready[i].engagement != ready[j].engagement {
			return ready[i].engagement > ready[j].engagement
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

	// Quiet Hours Cut-Off Guard: ensure the selected list fits in remaining time before Quiet Hours.
	chosenIdx := 0
	var heldForQuiet []string
	if cfg.PauseEnabled {
		qhActive, nextQuietStart, _ := computeQuietHoursBoundsInTZ(now, cfg, tzName)
		if !qhActive && !nextQuietStart.IsZero() && nextQuietStart.After(now) {
			remBeforeQuietSec := nextQuietStart.Sub(now).Seconds()
			foundFit := false
			for idx, cand := range ready {
				if cand.estJobSec <= remBeforeQuietSec {
					chosenIdx = idx
					foundFit = true
					break
				}
				if a.state.PendingCarryOver == nil {
					a.state.PendingCarryOver = make(map[int]bool)
				}
				a.state.PendingCarryOver[cand.rule.ListID] = true
				heldForQuiet = append(heldForQuiet, fmt.Sprintf("#%d (%s, est=%s > rem=%s)", cand.rule.ListID, cand.title, formatCompactDurationSeconds(cand.estJobSec), formatCompactDurationSeconds(remBeforeQuietSec)))
			}
			if !foundFit {
				nextOpen := nextQuietStart.Add(time.Duration(cfg.DurationHours) * time.Hour)
				pacer.NextListEligibleAt = nextOpen.UTC().Format(time.RFC3339)
				a.mu.Unlock()
				a.writeLog("DEBUG", "AUTOMATE", fmt.Sprintf("Quiet Hours cut-off guard deferred %d list(s) as carry-over until %s", len(heldForQuiet), nextOpen.In(loc).Format("15:04")), strings.Join(heldForQuiet, "; "))
				if a.eventStore != nil {
					a.eventStore.RecordEvent(LedgerEvent{
						DedupeKey:   fmt.Sprintf("pacer_pause:quiet_cutoff:%s", now.UTC().Format("2006-01-02T15")),
						Module:      "nexus_automate",
						Provider:    "radarr",
						MediaType:   "movie",
						Category:    "pacer",
						Severity:    "info",
						Summary:     fmt.Sprintf("Pacer held %d heavy list(s) for post-Quiet Hours carry-over until %s", len(heldForQuiet), nextOpen.In(loc).Format("15:04")),
						TimestampMs: now.UTC().UnixMilli(),
						StatsDelta:  &LedgerStatsDelta{PacerPauseCount: 1},
					})
				}
				return
			}
		}
	}

	chosen := ready[chosenIdx]

	// Fair-share quota guard: when active demand across multiple ready lists exceeds globalRemaining,
	// allocate a weighted per-pass slice so lower-priority lists also receive turns cleanly.
	passMaxOrders := 0
	if len(ready) > 1 && totalDemand > globalRemaining && globalRemaining > 0 {
		totalWeight := 0
		for _, cand := range ready {
			totalWeight += normalizeAutomatePriority(cand.rule.AutomatePriority)
		}
		if totalWeight <= 0 {
			totalWeight = len(ready)
		}
		chosenW := normalizeAutomatePriority(chosen.rule.AutomatePriority)
		fairShare := (globalRemaining*chosenW + totalWeight - 1) / totalWeight
		maxRoomLeavingOthers := globalRemaining - (len(ready) - 1)
		if maxRoomLeavingOthers < 1 {
			maxRoomLeavingOthers = 1
		}
		if fairShare > maxRoomLeavingOthers {
			fairShare = maxRoomLeavingOthers
		}
		if fairShare < 1 {
			fairShare = 1
		}
		if fairShare < chosen.needed {
			passMaxOrders = fairShare
		}
	}

	// Cleanup pause guard: if a watched cleanup grace period expires soon and we can't finish this list before it, pause cleanly until cleanup opens.
	if soonestCleanupAt, hasCleanupSoon := a.findSoonestPendingWatchedCleanupLocked(now); hasCleanupSoon {
		untilCleanup := soonestCleanupAt.Sub(now)
		if untilCleanup > 0 && untilCleanup < 60*time.Minute && untilCleanup.Seconds() < chosen.estJobSec {
			pacer.NextListEligibleAt = soonestCleanupAt.UTC().Format(time.RFC3339)
			a.mu.Unlock()
			a.writeLog("DEBUG", "AUTOMATE", fmt.Sprintf("Pausing list #%d (%s, est=%s) until watched cleanup opens in %s", chosen.rule.ListID, chosen.title, formatCompactDurationSeconds(chosen.estJobSec), formatCompactDurationSeconds(untilCleanup.Seconds())), "")
			if a.eventStore != nil {
				a.eventStore.RecordEvent(LedgerEvent{
					DedupeKey:   fmt.Sprintf("pacer_pause:cleanup:%d:%s", chosen.rule.ListID, now.UTC().Format("2006-01-02T15")),
					Module:      "nexus_automate",
					Provider:    "radarr",
					MediaType:   "movie",
					Category:    "pacer",
					Severity:    "info",
					ListID:      chosen.rule.ListID,
					ListName:    chosen.title,
					Summary:     fmt.Sprintf("Paused list #%d until watched cleanup opens", chosen.rule.ListID),
					TimestampMs: now.UTC().UnixMilli(),
					StatsDelta:  &LedgerStatsDelta{PacerPauseCount: 1},
				})
			}
			return
		}
	}

	effTitlesPlanned := chosen.needed
	if passMaxOrders > 0 && passMaxOrders < effTitlesPlanned {
		effTitlesPlanned = passMaxOrders
	}
	effEstJobSec := float64(effTitlesPlanned) * chosen.perTitleSec

	cycleID := fmt.Sprintf("pacer-%d-%d", chosen.rule.ListID, now.Unix())
	adaptiveSettleDur := time.Duration(effEstJobSec+180) * time.Second
	if adaptiveSettleDur < 20*time.Minute {
		adaptiveSettleDur = 20 * time.Minute
	} else if adaptiveSettleDur > 90*time.Minute {
		adaptiveSettleDur = 90 * time.Minute
	}
	pacer.CurrentListID = chosen.rule.ListID
	pacer.CurrentCycleID = cycleID
	pacer.ListStartedAt = now.UTC().Format(time.RFC3339)
	pacer.SettleDeadlineAt = now.UTC().Add(adaptiveSettleDur).Format(time.RFC3339)
	pacer.LastRunListID = chosen.rule.ListID
	pacer.LastAdaptiveEstimateSec = effEstJobSec
	pacer.ActiveEstimatedRemainingSec = effEstJobSec
	pacer.DiskGuardBlocked = false
	pacer.DiskGuardDetail = ""
	if pacer.ActiveCycleReplacements == nil {
		pacer.ActiveCycleReplacements = make(map[string]int)
	}
	pacer.ActiveCycleReplacements[strconv.Itoa(chosen.rule.ListID)] = 0
	a.cacheEpoch++
	a.mu.Unlock()

	if len(promotedCarry) > 0 {
		a.writeLog("DEBUG", "AUTOMATE", fmt.Sprintf("Promoted %d yesterday carry-over list(s) to top priority", len(promotedCarry)), fmt.Sprintf("list_ids=%v", promotedCarry))
	}
	if len(heldForQuiet) > 0 {
		a.writeLog("DEBUG", "AUTOMATE", fmt.Sprintf("Quiet Hours cut-off guard held %d heavy list(s) for carry-over; running shorter list #%d", len(heldForQuiet), chosen.rule.ListID), strings.Join(heldForQuiet, "; "))
	}
	a.writeLog("DEBUG", "AUTOMATE", fmt.Sprintf("Adaptive estimate for list #%d (%s): %d title(s) × ~%s/title = ~%s (fair_share_cap=%d, carry_over=%v, engagement=%d)", chosen.rule.ListID, chosen.title, effTitlesPlanned, formatCompactDurationSeconds(chosen.perTitleSec), formatCompactDurationSeconds(effEstJobSec), passMaxOrders, chosen.carryOver, chosen.engagement), "")

	res, runErr := a.runAutomateSingleList(ctx, chosen.rule.ListID, "pacer", cycleID, passMaxOrders, 1, 0)

	afterNow := a.nowUTC()
	a.mu.Lock()
	var totalRemEst float64
	remCount := 0
	for idx, cand := range ready {
		if idx == chosenIdx {
			continue
		}
		totalRemEst += cand.estJobSec
		remCount++
	}
	if remCount == 0 {
		remCount = 1
	}
	tzNameAfter := a.effectiveTimezoneLocked()
	gap := computeAdaptivePacerGapInTZ(afterNow, cfg, len(ready), totalRemEst, tzNameAfter)
	nextEligible := advancePastQuietHoursInTZ(afterNow.UTC().Add(gap), cfg, tzNameAfter)

	// If global quota is now completely exhausted, surface the exact oldest-order 24h unlock timestamp instead of a short gap.
	postGlobalCap := normalizeGlobalDailyLimit(a.state.Radarr.GlobalDailyMovieLimit)
	postGlobalUsed := a.countGlobalRecentAutomateOrdersLocked("movie", afterNow)
	if postGlobalUsed >= postGlobalCap {
		if oldestGlobal, okOld := a.oldestGlobalRecentAutomateOrderLocked("movie", afterNow); okOld {
			candUnlock := advancePastQuietHoursInTZ(oldestGlobal.Add(automateQuotaWindow), cfg, tzNameAfter)
			if candUnlock.After(afterNow.UTC()) {
				nextEligible = candUnlock
			}
		}
	}
	a.state.AutomatePacer.NextListEligibleAt = nextEligible.UTC().Format(time.RFC3339)

	if strings.Contains(strings.ToLower(res.Error), "disk space below minimum") {
		a.state.AutomatePacer.DiskGuardBlocked = true
		a.state.AutomatePacer.DiskGuardDetail = res.Error
	}
	if runErr == nil && res.Error == "" {
		if res.OrderedCount > 0 {
			a.appendAutomateHistoryLocked(afterNow, "job", chosen.rule.ListID, chosen.title, "", 0, 0, fmt.Sprintf("Scheduled job placed %d order(s)", res.OrderedCount))
		}
		if r := a.state.Rules[chosen.rule.ListID]; r != nil && (a.CountEffectiveOrdersLocked(r.ListID, afterNow) >= normalizeListDailyLimit(r.AutomateDailyLimit) || a.state.AutomateListExhausted[r.ListID]) {
			delete(a.state.PendingCarryOver, chosen.rule.ListID)
		}
	}
	if runErr != nil || !a.hasActiveOrdersForListLocked(chosen.rule.ListID) {
		a.state.AutomatePacer.CurrentListID = 0
		a.state.AutomatePacer.CurrentCycleID = ""
		a.state.AutomatePacer.SettleDeadlineAt = ""
		a.state.AutomatePacer.ActiveEstimatedRemainingSec = 0
	}
	a.cacheEpoch++
	a.mu.Unlock()
}

// --- 15-Minute Background Watchdog ---

// StartAutomateWatchdog runs self-healing reconciliation 15s after startup and every 5 minutes 24/7
// (including during Quiet Hours so in-flight downloads, locks, tag discovery, and Radarr orphans never stall).
func (a *App) StartAutomateWatchdog() {
	a.ensureLifecycleInit()
	a.watchdogStartOnce.Do(func() {
		if a.watchdogWakeCh == nil {
			a.watchdogWakeCh = make(chan struct{}, 1)
		}
		if a.watchdogStopCh == nil {
			a.watchdogStopCh = make(chan struct{})
		}
		a.bgWG.Add(1)
		go a.runWatchdogLoop(a.watchdogStopCh)
	})
}

func (a *App) runWatchdogLoop(stopCh <-chan struct{}) {
	defer a.bgWG.Done()
	rootCtx := a.rootContext()
	select {
	case <-stopCh:
		return
	case <-rootCtx.Done():
		return
	case <-a.watchdogWakeCh:
	case <-time.After(15 * time.Second):
	}

	ctx, cancel := context.WithTimeout(rootCtx, 2*time.Minute)
	_, _ = a.RunAutomateWatchdog(ctx, "startup")
	cancel()

	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-stopCh:
			return
		case <-rootCtx.Done():
			return
		case <-a.watchdogWakeCh:
			tickCtx, tickCancel := context.WithTimeout(rootCtx, 2*time.Minute)
			_, _ = a.RunAutomateWatchdog(tickCtx, "manual")
			tickCancel()
		case <-ticker.C:
			tickCtx, tickCancel := context.WithTimeout(rootCtx, 2*time.Minute)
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

	trace := a.StartBufferedRunTrace("WATCHDOG", trig)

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

	// 3. Reconcile Radarr: delete strictly Nexus-tagged ('nexus-automate' or 'nexus-talk') movies with !hasFile and no active queue/search/order.
	if _, cd := a.serviceCooldownRemaining("radarr"); !cd && radarrCfg.Enabled && NormalizeArrURL(radarrCfg.URL) != "" && strings.TrimSpace(radarrCfg.APIKey) != "" {
		tagsInfo, tagErr := a.fetchRadarrTagsMap(ctx, trace, radarrCfg)
		if tagErr == nil && (tagsInfo.AutomateID > 0 || tagsInfo.TalkID > 0) {
			movies, movErr := a.fetchRadarrMoviesAll(ctx, trace, radarrCfg)
			queueItems, qErr := a.fetchRadarrQueue(ctx, trace, radarrCfg)
			cmds, cmdErr := a.fetchRadarrCommands(ctx, trace, radarrCfg)
			if movErr == nil && qErr == nil && cmdErr == nil {
				tagRep := a.reconcileManagedArrTagsWithSnapshot(ctx, trace, tagsInfo, movies, queueItems)
				report.AdoptedCount += tagRep.AdoptedCount
				report.ReleasedCount += tagRep.ReleasedCount
				report.ReassignedCount += tagRep.ReassignedCount
				for _, act := range tagRep.Actions {
					report.Actions = append(report.Actions, act)
					trace.Step(act, "")
				}

				// Truth reconciliation: transition any stuck non-terminal DB orders that already have a file in Radarr & Silo.
				if a.eventStore != nil {
					if activeDBOrders, actErr := a.eventStore.ListNonTerminalOrders(ctx); actErr == nil && len(activeDBOrders) > 0 {
						var stuckSiloLookup siloMovieCatalogLookup
						checkedSilo := false
						movByIDWd := make(map[int]radarrMovieRecord, len(movies))
						movByTMDBWd := make(map[int]radarrMovieRecord, len(movies))
						for _, m := range movies {
							movByIDWd[m.ID] = m
							if m.TMDBID > 0 {
								movByTMDBWd[m.TMDBID] = m
							}
						}
						for _, lo := range activeDBOrders {
							if strings.EqualFold(lo.Provider, "sonarr") {
								continue
							}
							m, found := movByIDWd[lo.ArrID]
							if !found && lo.TMDBID > 0 {
								m, found = movByTMDBWd[lo.TMDBID]
							}
							if !found || !m.HasFile {
								continue
							}
							if !checkedSilo {
								checkedSilo = true
								stuckSiloLookup, _ = a.buildSiloMovieCatalogLookup(ctx, trace)
							}
							if ci, inSilo := findMovieInSiloLookup(stuckSiloLookup, lo.TMDBID, lo.IMDBID, lo.Title, lo.Year); inSilo {
								lo.Status = AutomateOrderStatusComplete
								lo.SiloItemID = ci.ContentID
								lo.ProgressPct = 100
								lo.TimeLeft = ""
								lo.DeliveredAt = now.UTC().UnixMilli()
								lo.UpdatedAt = now.UTC().UnixMilli()
								lo.StatusDetail = fmt.Sprintf("%s is ready in Silo", formatMovieTitleYear(lo.Title, lo.Year))
								if a.eventStore.UpsertOrderSync(ctx, lo) == nil {
									report.ReconciledCount++
									msg := fmt.Sprintf("Watchdog reconciled stuck completed order %s -> complete", formatMovieTitleYear(lo.Title, lo.Year))
									report.Actions = append(report.Actions, msg)
									trace.Step(msg, "")
									a.mu.Lock()
									for i := range a.state.AutomateOrders {
										if a.state.AutomateOrders[i].ID == lo.OrderID || (lo.TMDBID > 0 && a.state.AutomateOrders[i].TMDBID == lo.TMDBID && isAutomateOrderActiveStatus(a.state.AutomateOrders[i].Status)) {
											a.state.AutomateOrders[i].Status = AutomateOrderStatusComplete
											a.state.AutomateOrders[i].SiloContentID = ci.ContentID
											a.state.AutomateOrders[i].ProgressPct = 100
											a.state.AutomateOrders[i].TimeLeft = ""
											a.state.AutomateOrders[i].DeliveredAt = now.UTC().Format(time.RFC3339)
											a.state.AutomateOrders[i].UpdatedAt = now.UTC().Format(time.RFC3339)
											a.state.AutomateOrders[i].StatusDetail = lo.StatusDetail
										}
									}
									a.mu.Unlock()
								}
							}
						}
					}
				}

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
					managed, ownerTag := tagsInfo.HasAnyManagedTag(m.Tags)
					if !managed || m.HasFile {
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
					msg := fmt.Sprintf("Deleted orphaned %s movie: %s", ownerTag, label)
					report.Actions = append(report.Actions, msg)
					trace.Step(msg, fmt.Sprintf("radarrMovieId=%d tmdb=%d owner=%s", m.ID, m.TMDBID, ownerTag))
					if a.eventStore != nil {
						mod := "nexus_automate"
						lid := 0
						if ownerTag == NexusTalkTagLabel {
							mod = "nexus_talk"
							lid = NexusTalkListID
						}
						a.eventStore.RecordEvent(LedgerEvent{
							Module:      mod,
							Provider:    "radarr",
							MediaType:   "movie",
							Category:    "watchdog",
							Severity:    "warn",
							ListID:      lid,
							ListName:    "Watchdog",
							TMDBID:      m.TMDBID,
							Title:       m.Title,
							Year:        m.Year,
							Summary:     fmt.Sprintf("Deleted orphaned %s Radarr movie (no file/queue/order)", ownerTag),
							TimestampMs: now.UTC().UnixMilli(),
							StatsDelta:  &LedgerStatsDelta{WatchdogCount: 1},
						})
					}
					a.mu.Lock()
					a.appendAutomateHistoryLocked(now, "watchdog", 0, "Watchdog", m.Title, m.Year, m.TMDBID, fmt.Sprintf("Deleted orphaned %s Radarr movie (no file/queue/order)", ownerTag))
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
	a.mu.Unlock()

	if wdRaw, err := json.Marshal(cp); err == nil {
		a.setRuntimeKVAsync("last_watchdog_report", string(wdRaw))
	}
	if a.eventStore != nil {
		finMs := time.Now().UTC().UnixMilli()
		status := "success"
		tone := "ok"
		hasAction := report.OrphansDeleted > 0 || report.LocksCleared > 0 || report.AdoptedCount > 0 || report.ReleasedCount > 0 || report.ReassignedCount > 0
		if hasAction {
			trace.Promote()
			a.eventStore.EnqueueRunFinish(LedgerRun{
				RunID:        trace.RunID(),
				Module:       "nexus_automate",
				Provider:     "radarr",
				MediaType:    "movie",
				Trigger:      "watchdog_" + trig,
				Status:       status,
				StatusTone:   tone,
				DeletedCount: report.OrphansDeleted,
				Summary:      fmt.Sprintf("Watchdog pass (reconciled=%d, adopted=%d, released=%d, reassigned=%d, orphans_deleted=%d, locks_cleared=%d)", report.ReconciledCount, report.AdoptedCount, report.ReleasedCount, report.ReassignedCount, report.OrphansDeleted, report.LocksCleared),
				StartedAt:    now.UTC().UnixMilli(),
				FinishedAt:   finMs,
				DurationMs:   finMs - now.UTC().UnixMilli(),
			})
		}
		if report.OrphansDeleted > 0 || report.LocksCleared > 0 {
			a.eventStore.RecordEvent(LedgerEvent{
				DedupeKey:   fmt.Sprintf("watchdog_summary:%s", trace.RunID()),
				RunID:       trace.RunID(),
				Module:      "system",
				Provider:    "radarr",
				MediaType:   "movie",
				Category:    "watchdog",
				Severity:    "info",
				Summary:     fmt.Sprintf("Watchdog repairs (reconciled=%d, orphans_deleted=%d, locks_cleared=%d)", report.ReconciledCount, report.OrphansDeleted, report.LocksCleared),
				TimestampMs: finMs,
				StatsDelta:  &LedgerStatsDelta{WatchdogCount: 1},
			})
		}
	}

	trace.Finish(fmt.Sprintf("Watchdog pass completed (reconciled=%d adopted=%d released=%d orphans_deleted=%d locks_cleared=%d)", report.ReconciledCount, report.AdoptedCount, report.ReleasedCount, report.OrphansDeleted, report.LocksCleared), nil)
	return report, nil
}

// ReconcileManagedArrTags discovers pre-existing or manually tagged Nexus movies in Radarr
// (and future Sonarr when enabled) and releases ownership when tags are manually removed.
func (a *App) ReconcileManagedArrTags(ctx context.Context, trace *RunTrace) (TagReconcileReport, error) {
	var out TagReconcileReport
	if a.eventStore == nil {
		return out, nil
	}
	a.mu.RLock()
	radarrCfg := a.state.Radarr
	sonarrCfg := a.state.Sonarr
	a.mu.RUnlock()

	if _, cd := a.serviceCooldownRemaining("radarr"); !cd && radarrCfg.Enabled && NormalizeArrURL(radarrCfg.URL) != "" && strings.TrimSpace(radarrCfg.APIKey) != "" {
		tagsInfo, tagErr := a.fetchRadarrTagsMap(ctx, trace, radarrCfg)
		if tagErr != nil {
			return out, tagErr
		}
		if tagsInfo.AutomateID > 0 || tagsInfo.TalkID > 0 {
			movies, movErr := a.fetchRadarrMoviesAll(ctx, trace, radarrCfg)
			if movErr != nil {
				return out, movErr
			}
			queueItems, _ := a.fetchRadarrQueue(ctx, trace, radarrCfg)
			out = a.reconcileManagedArrTagsWithSnapshot(ctx, trace, tagsInfo, movies, queueItems)
		} else {
			// Neither nexus tag exists in Radarr yet; release any lingering Radarr orders cleanly.
			out = a.reconcileManagedArrTagsWithSnapshot(ctx, trace, tagsInfo, nil, nil)
		}
	}
	// Reserved for Sonarr v1.7.0+ (const automateSonarrExecutionEnabled remains false in v1.6.0-beta.5).
	if automateSonarrExecutionEnabled && sonarrCfg.Enabled && NormalizeArrURL(sonarrCfg.URL) != "" && strings.TrimSpace(sonarrCfg.APIKey) != "" {
		_ = sonarrCfg
	}
	return out, nil
}

func (a *App) maybeReconcileManagedTagsOnDemand(ctx context.Context) {
	const cooldown = 15 * time.Second
	now := time.Now()
	a.tagReconcileMu.Lock()
	if !a.tagReconcileLastAt.IsZero() && now.Sub(a.tagReconcileLastAt) < cooldown {
		a.tagReconcileMu.Unlock()
		return
	}
	a.tagReconcileLastAt = now
	a.tagReconcileMu.Unlock()

	rCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	_, _ = a.ReconcileManagedArrTags(rCtx, nil)
	if a.eventStore != nil {
		_ = a.eventStore.Flush(rCtx)
	}
}

func (a *App) reconcileManagedArrTagsWithSnapshot(ctx context.Context, trace *RunTrace, tagsInfo NexusArrTags, movies []radarrMovieRecord, queueItems []radarrQueueRecord) TagReconcileReport {
	var report TagReconcileReport
	if a.eventStore == nil {
		return report
	}
	report.Checked = true
	now := a.nowUTC()
	nowMs := now.UnixMilli()
	nowStr := now.Format(time.RFC3339)

	existing, err := a.eventStore.ListManagedOrdersByProvider(ctx, "radarr")
	if err != nil {
		return report
	}

	movByID := make(map[int]radarrMovieRecord, len(movies))
	movByTMDB := make(map[int]radarrMovieRecord, len(movies))
	for _, m := range movies {
		movByID[m.ID] = m
		if m.TMDBID > 0 {
			movByTMDB[m.TMDBID] = m
		}
	}
	queueByMovieID := make(map[int]radarrQueueRecord, len(queueItems))
	for _, qi := range queueItems {
		if qi.MovieID > 0 {
			queueByMovieID[qi.MovieID] = qi
		}
	}

	existingByArr := make(map[int]LedgerOrder, len(existing))
	existingByTMDB := make(map[int]LedgerOrder, len(existing))
	releasedIDs := make(map[string]bool)
	releasedTMDB := make(map[int]bool)
	reassignedByID := make(map[string]LedgerOrder)
	reassignedByTMDB := make(map[int]LedgerOrder)

	for _, ord := range existing {
		if ord.ArrID > 0 {
			existingByArr[ord.ArrID] = ord
		}
		if ord.TMDBID > 0 {
			existingByTMDB[ord.TMDBID] = ord
		}
		m, found := movByID[ord.ArrID]
		if !found && ord.TMDBID > 0 {
			m, found = movByTMDB[ord.TMDBID]
		}
		if !found {
			// If movie is no longer in Radarr at all, only leave active pollers/delete transitions to pollActiveAutomateOrders;
			// if neither tag exists in Radarr at all, don't release unless movie is visibly untagged in Radarr.
			continue
		}
		managed, ownerTag := tagsInfo.HasAnyManagedTag(m.Tags)
		if !managed {
			if relErr := a.eventStore.ReleaseOrderOwnership(ctx, ord.OrderID); relErr == nil {
				report.ReleasedCount++
				releasedIDs[ord.OrderID] = true
				if ord.TMDBID > 0 {
					releasedTMDB[ord.TMDBID] = true
				}
				report.Actions = append(report.Actions, fmt.Sprintf("Released Nexus ownership for %s (tag removed in Radarr)", formatMovieTitleYear(ord.Title, ord.Year)))
			}
			continue
		}
		if ownerTag != ord.OwnerTag {
			ord.OwnerTag = ownerTag
			if ownerTag == NexusTalkTagLabel {
				ord.Module = "nexus_talk"
				ord.ListProvider = "telegram"
				if ord.ListID == 0 {
					ord.ListID = NexusTalkListID
				}
			} else {
				ord.Module = "nexus_automate"
				ord.ListProvider = "mdblist"
			}
			ord.UpdatedAt = nowMs
			if a.eventStore.UpsertOrderSync(ctx, ord) == nil {
				report.ReassignedCount++
				reassignedByID[ord.OrderID] = ord
				if ord.TMDBID > 0 {
					reassignedByTMDB[ord.TMDBID] = ord
				}
				report.Actions = append(report.Actions, fmt.Sprintf("Reassigned %s ownership to %s", formatMovieTitleYear(ord.Title, ord.Year), ownerTag))
			}
		}
	}

	if len(releasedIDs) > 0 || len(reassignedByID) > 0 {
		a.mu.Lock()
		if len(releasedIDs) > 0 {
			filtered := a.state.AutomateOrders[:0]
			for _, ao := range a.state.AutomateOrders {
				if releasedIDs[ao.ID] || (ao.TMDBID > 0 && releasedTMDB[ao.TMDBID]) {
					continue
				}
				filtered = append(filtered, ao)
			}
			a.state.AutomateOrders = filtered
		}
		if len(reassignedByID) > 0 {
			for i := range a.state.AutomateOrders {
				ao := &a.state.AutomateOrders[i]
				upd, ok := reassignedByID[ao.ID]
				if !ok && ao.TMDBID > 0 {
					upd, ok = reassignedByTMDB[ao.TMDBID]
				}
				if ok {
					ao.OwnerTag = upd.OwnerTag
					ao.NexusTalkRequest = upd.OwnerTag == NexusTalkTagLabel
					if upd.OwnerTag == NexusTalkTagLabel && ao.ListID == 0 {
						ao.ListID = NexusTalkListID
					}
					ao.UpdatedAt = nowStr
				}
			}
		}
		a.cacheEpoch++
		a.mu.Unlock()
	}

	a.mu.RLock()
	activeMemTMDB := make(map[int]bool, len(a.state.AutomateOrders))
	for _, ao := range a.state.AutomateOrders {
		if ao.TMDBID > 0 && isAutomateOrderActiveStatus(ao.Status) {
			activeMemTMDB[ao.TMDBID] = true
		}
	}
	a.mu.RUnlock()

	type adoptCandidate struct {
		movie    radarrMovieRecord
		ownerTag string
		inQueue  bool
		qi       radarrQueueRecord
	}
	var candidates []adoptCandidate
	for _, m := range movies {
		managed, ownerTag := tagsInfo.HasAnyManagedTag(m.Tags)
		if !managed {
			continue
		}
		if _, exists := existingByArr[m.ID]; exists {
			continue
		}
		if m.TMDBID > 0 {
			if _, exists := existingByTMDB[m.TMDBID]; exists {
				continue
			}
			if activeMemTMDB[m.TMDBID] {
				continue
			}
		}
		qi, hasQ := queueByMovieID[m.ID]
		tdState := strings.ToLower(strings.TrimSpace(qi.TrackedDownloadState))
		activeQ := hasQ && (isRadarrQueueActiveDownload(qi) || strings.Contains(tdState, "import"))
		if !m.HasFile && !activeQ {
			continue
		}
		candidates = append(candidates, adoptCandidate{
			movie:    m,
			ownerTag: ownerTag,
			inQueue:  activeQ,
			qi:       qi,
		})
	}

	var siloLookup siloMovieCatalogLookup
	if len(candidates) > 0 {
		siloLookup, _ = a.buildSiloMovieCatalogLookup(ctx, trace)
	}

	var newMemActive []AutomateOrderRecord
	for idx, c := range candidates {
		m := c.movie
		mod := "nexus_automate"
		listID := 0
		listProv := "mdblist"
		if c.ownerTag == NexusTalkTagLabel {
			mod = "nexus_talk"
			listID = NexusTalkListID
			listProv = "telegram"
		}
		var qName, qTier, status, timeLeft, siloID string
		var sizeBytes, deliveredMs int64
		var pct float64

		if m.HasFile {
			status = AutomateOrderStatusComplete
			pct = 100
			deliveredMs = nowMs
			sizeBytes = m.SizeOnDisk
			if m.MovieFile != nil {
				if m.MovieFile.Size > 0 {
					sizeBytes = m.MovieFile.Size
				}
				if m.MovieFile.Quality != nil {
					qName = strings.TrimSpace(m.MovieFile.Quality.Quality.Name)
				}
				qTier = classifyQualityTier(qName, m.MovieFile.RelativePath, sizeBytes)
			} else {
				qTier = classifyQualityTier("", "", sizeBytes)
			}
			if ci, inSilo := findMovieInSiloLookup(siloLookup, m.TMDBID, "", m.Title, m.Year); inSilo {
				siloID = ci.ContentID
			}
		} else if c.inQueue {
			qi := c.qi
			tdState := strings.ToLower(strings.TrimSpace(qi.TrackedDownloadState))
			if strings.Contains(tdState, "import") {
				status = AutomateOrderStatusImporting
			} else {
				status = AutomateOrderStatusDownloading
			}
			if qi.Size > 0 {
				pct = 100.0 * (qi.Size - qi.SizeLeft) / qi.Size
				if pct < 0 {
					pct = 0
				} else if pct > 100 {
					pct = 100
				}
			}
			sizeBytes = int64(qi.Size)
			timeLeft = strings.TrimSpace(qi.TimeLeft)
			if qi.Quality != nil {
				qName = strings.TrimSpace(qi.Quality.Quality.Name)
			}
			qTier = classifyQualityTier(qName, qi.Title, sizeBytes)
		}

		lo := LedgerOrder{
			OrderID:      fmt.Sprintf("adopted_radarr_%d_%d_%d", m.ID, nowMs, idx),
			OwnerTag:     c.ownerTag,
			Module:       mod,
			Provider:     "radarr",
			ListProvider: listProv,
			MediaType:    "movie",
			ListID:       listID,
			TMDBID:       m.TMDBID,
			Title:        m.Title,
			Year:         m.Year,
			ArrID:        m.ID,
			SiloItemID:   siloID,
			Status:       status,
			KeepState:    "none",
			StatusDetail: fmt.Sprintf("Adopted from Radarr tag (%s)", c.ownerTag),
			QualityName:  qName,
			QualityTier:  qTier,
			SizeBytes:    sizeBytes,
			ProgressPct:  pct,
			TimeLeft:     timeLeft,
			Attempt:      1,
			OrderedAt:    nowMs,
			DeliveredAt:  deliveredMs,
			UpdatedAt:    nowMs,
		}
		if err := a.eventStore.UpsertOrderSync(ctx, lo); err == nil {
			report.AdoptedCount++
			report.Actions = append(report.Actions, fmt.Sprintf("Adopted %s (%s)", formatMovieTitleYear(m.Title, m.Year), c.ownerTag))
			if isAutomateOrderActiveStatus(status) {
				ao := ledgerOrderToAutomateRecord(lo)
				ao.UpdatedAt = nowStr
				ao.OrderedAt = nowStr
				newMemActive = append(newMemActive, ao)
			}
		}
	}

	if len(newMemActive) > 0 {
		a.mu.Lock()
		a.state.AutomateOrders = append(a.state.AutomateOrders, newMemActive...)
		a.cacheEpoch++
		a.mu.Unlock()
		a.wakeOrderMonitor()
	}

	if report.AdoptedCount > 0 || report.ReleasedCount > 0 || report.ReassignedCount > 0 {
		summary := fmt.Sprintf("Radarr tag discovery reconciled ownership (adopted=%d, released=%d, reassigned=%d)",
			report.AdoptedCount, report.ReleasedCount, report.ReassignedCount)
		a.eventStore.RecordEvent(LedgerEvent{
			Module:      "system",
			Provider:    "radarr",
			MediaType:   "movie",
			Category:    "watchdog",
			Severity:    "info",
			Summary:     summary,
			TimestampMs: nowMs,
			StatsDelta:  &LedgerStatsDelta{WatchdogCount: 1},
		})
	}
	return report
}

// buildAutomate48hForecastLocked dynamically projects the upcoming 48 hours of Automate runs
// from current quotas, rolling 24h order expiry times, carry-over status, priority ranking,
// empirical timing archive estimates, Quiet Hours windows, and pending deletions.
func (a *App) buildAutomate48hForecastLocked(now time.Time) AutomateJobForecast {
	cfg := normalizeAutomateGlobalConfig(a.state.AutomateConfig)
	tzName := a.effectiveTimezoneLocked()
	loc := resolveDateTimeLocation(tzName)
	globalLimit := normalizeGlobalDailyLimit(a.state.Radarr.GlobalDailyMovieLimit)

	metaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		metaMap[cl.ID] = cl
	}

	pendingDeletesByList := make(map[int]int)
	autoCfg := normalizeAutomateGlobalConfig(a.state.AutomateConfig)
	horizonEnd := now.UTC().Add(48 * time.Hour)
	for _, ord := range a.state.AutomateOrders {
		if strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete) {
			pendingDeletesByList[ord.ListID]++
			continue
		}
		if autoCfg.UnwatchedExpireDays > 0 && isAutomateOrderCompleteStatus(ord.Status) {
			if deliv, okD := parseFlexTime(ord.DeliveredAt); okD {
				expAt := deliv.UTC().Add(time.Duration(autoCfg.UnwatchedExpireDays) * 24 * time.Hour)
				if !expAt.After(horizonEnd) {
					pendingDeletesByList[ord.ListID]++
				}
			}
		}
	}

	type simList struct {
		listID      int
		automateID  int
		title       string
		dailyLimit  int
		priority    int
		userRank    int
		carryOver   bool
		engagement  int
		perTitleSec float64
		usedTimes   []time.Time
		pendingDel  int
	}
	var simLists []simList
	totalDemand := 0
	for _, r := range a.state.Rules {
		if r == nil || !r.AutomateEnabled || !r.AutomateConfigured {
			continue
		}
		dl := normalizeListDailyLimit(r.AutomateDailyLimit)
		totalDemand += dl
		title, _, _ := resolveAutomateRuleTitle(r, metaMap)
		eng, pendCnt := a.computeListEngagementScoreLocked(r, now)
		if pendingDeletesByList[r.ListID] > pendCnt {
			pendCnt = pendingDeletesByList[r.ListID]
		}
		simLists = append(simLists, simList{
			listID:      r.ListID,
			automateID:  r.AutomateID,
			title:       title,
			dailyLimit:  dl,
			priority:    normalizeAutomatePriority(r.AutomatePriority),
			userRank:    r.AutomateUserPriorityRank,
			carryOver:   a.state.PendingCarryOver[r.ListID],
			engagement:  eng,
			perTitleSec: a.blendedSecondsPerTitleLocked(r.ListID),
			usedTimes:   a.recentListAutomateOrderTimesLocked(r.ListID, now),
			pendingDel:  pendCnt,
		})
	}

	cutoff24h := now.UTC().Add(-24 * time.Hour)
	var completed24h []AutomateJobCompletedItem
	seenRunIDs := make(map[string]bool)
	for _, rn := range a.state.RecentAutomateRuns {
		if isMaintenanceRunTrigger(rn.Trigger) || rn.RunID == "" || seenRunIDs[rn.RunID] {
			continue
		}
		if ts, okTS := parseFlexTime(rn.Timestamp); !okTS || ts.Before(cutoff24h) {
			continue
		}
		seenRunIDs[rn.RunID] = true
		ln := "Nexus Automate"
		lid := 0
		if len(rn.ListResults) == 1 {
			lid = rn.ListResults[0].ListID
			if strings.TrimSpace(rn.ListResults[0].ListName) != "" {
				ln = rn.ListResults[0].ListName
			}
		} else if len(rn.ListResults) > 1 {
			ln = fmt.Sprintf("%d lists", len(rn.ListResults))
		}
		st := "success"
		if rn.Error != "" {
			st = "failed"
		} else if rn.TotalOrdered == 0 {
			st = "skipped"
		}
		var durMs int64
		if sTS, okS := parseFlexTime(rn.StartedAt); okS {
			if eTS, okE := parseFlexTime(rn.EndedAt); okE && !eTS.Before(sTS) {
				durMs = eTS.Sub(sTS).Milliseconds()
			}
		}
		sum := strings.TrimSpace(rn.Notice)
		if sum == "" && rn.TotalOrdered > 0 {
			sum = fmt.Sprintf("Ordered %d movie(s)", rn.TotalOrdered)
		} else if sum == "" && rn.Error != "" {
			sum = rn.Error
		}
		completed24h = append(completed24h, AutomateJobCompletedItem{
			RunID:        rn.RunID,
			ListID:       lid,
			ListName:     ln,
			Trigger:      rn.Trigger,
			Status:       st,
			OrderedCount: rn.TotalOrdered,
			Summary:      sum,
			StartedAt:    rn.StartedAt,
			FinishedAt:   rn.EndedAt,
			DurationMs:   durMs,
		})
	}

	var quarantined []AutomateQuarantineEntry
	for _, qe := range a.state.AutomateQuarantine {
		if exp, ok := parseFlexTime(qe.CooldownUntil); ok && !exp.After(now.UTC()) {
			continue
		}
		quarantined = append(quarantined, qe)
	}
	sort.Slice(quarantined, func(i, j int) bool {
		return quarantined[i].LastAttemptAt > quarantined[j].LastAttemptAt
	})

	forecast := AutomateJobForecast{
		GeneratedAt:       now.UTC().Format(time.RFC3339),
		TotalDemandPerDay: totalDemand,
		GlobalDailyLimit:  globalLimit,
		FairShareActive:   totalDemand > globalLimit && len(simLists) > 1,
		Jobs:              []AutomateJobForecastItem{},
		Completed24h:      completed24h,
		Quarantined:       quarantined,
	}
	if len(simLists) == 0 {
		return forecast
	}

	sort.Slice(simLists, func(i, j int) bool {
		if simLists[i].userRank != simLists[j].userRank {
			return simLists[i].userRank > simLists[j].userRank
		}
		if simLists[i].carryOver != simLists[j].carryOver {
			return simLists[i].carryOver
		}
		if simLists[i].priority != simLists[j].priority {
			return simLists[i].priority > simLists[j].priority
		}
		if (simLists[i].pendingDel > 0) != (simLists[j].pendingDel > 0) {
			return simLists[i].pendingDel > 0
		}
		if simLists[i].engagement != simLists[j].engagement {
			return simLists[i].engagement > simLists[j].engagement
		}
		return simLists[i].automateID < simLists[j].automateID
	})

	globalTimes := a.recentGlobalAutomateOrderTimesLocked("movie", now)
	cursor := now.UTC()
	if nextElig, ok := parseFlexTime(a.state.AutomatePacer.NextListEligibleAt); ok && nextElig.After(cursor) {
		cursor = nextElig.UTC()
	}
	cursor = advancePastQuietHoursInTZ(cursor, cfg, tzName)

	countWindow := func(times []time.Time, at time.Time) (int, time.Time) {
		cutoff := at.Add(-automateQuotaWindow)
		cnt := 0
		var oldest time.Time
		for _, ts := range times {
			if !ts.Before(cutoff) {
				if cnt == 0 || ts.Before(oldest) {
					oldest = ts
				}
				cnt++
			}
		}
		return cnt, oldest
	}

	const maxForecastJobs = 24
	for len(forecast.Jobs) < maxForecastJobs && cursor.Before(horizonEnd) {
		cursor = advancePastQuietHoursInTZ(cursor, cfg, tzName)
		if !cursor.Before(horizonEnd) {
			break
		}

		globalUsedAt, oldestGlobal := countWindow(globalTimes, cursor)
		globalRem := globalLimit - globalUsedAt
		if globalRem <= 0 {
			if oldestGlobal.IsZero() {
				break
			}
			nextAt := advancePastQuietHoursInTZ(oldestGlobal.Add(automateQuotaWindow+1*time.Minute), cfg, tzName)
			if !nextAt.After(cursor) {
				nextAt = cursor.Add(15 * time.Minute)
			}
			cursor = nextAt
			continue
		}

		// Pick highest-ranked list with remaining list quota at `cursor`.
		pickedIdx := -1
		listRem := 0
		var soonestListUnlock time.Time
		readyCount := 0
		readyWeight := 0
		demandReady := 0
		for idx := range simLists {
			usedL, oldestL := countWindow(simLists[idx].usedTimes, cursor)
			remL := simLists[idx].dailyLimit - usedL
			if remL > 0 {
				readyCount++
				readyWeight += simLists[idx].priority
				demandReady += remL
				if pickedIdx < 0 {
					pickedIdx = idx
					listRem = remL
				}
			} else if !oldestL.IsZero() {
				u := oldestL.Add(automateQuotaWindow + 1*time.Minute)
				if soonestListUnlock.IsZero() || u.Before(soonestListUnlock) {
					soonestListUnlock = u
				}
			}
		}

		if pickedIdx < 0 {
			if soonestListUnlock.IsZero() {
				break
			}
			nextAt := advancePastQuietHoursInTZ(soonestListUnlock, cfg, tzName)
			if !nextAt.After(cursor) {
				nextAt = cursor.Add(15 * time.Minute)
			}
			cursor = nextAt
			continue
		}

		sl := &simLists[pickedIdx]
		estDl := listRem
		if globalRem < estDl {
			estDl = globalRem
		}
		// Spread large lists in spaced blocks (3..10 titles per pass) across active window.
		if estDl > 10 && readyCount > 1 {
			estDl = 10
		}
		if readyCount > 1 && demandReady > globalRem && globalRem > 0 {
			fair := (globalRem*sl.priority + readyWeight - 1) / readyWeight
			room := globalRem - (readyCount - 1)
			if room < 1 {
				room = 1
			}
			if fair > room {
				fair = room
			}
			if fair < 1 {
				fair = 1
			}
			if fair < estDl {
				estDl = fair
			}
		}

		prioReason := "base_priority"
		prioLabel := fmt.Sprintf("Base priority #%d", sl.priority)
		if sl.userRank > 0 {
			prioReason = "user_priority"
			prioLabel = "User priority"
		} else if sl.engagement > 10 {
			prioReason = "watched_boost"
			prioLabel = "Watched boost"
		} else if sl.userRank < 0 {
			prioReason = "user_priority"
			prioLabel = "Lowered"
		}
		prioScore := float64(sl.userRank)*500.0 + float64(sl.priority)*200.0 + float64(sl.engagement)

		estDurSec := float64(estDl) * sl.perTitleSec
		reason := ""
		if cfg.PauseEnabled {
			qhActive, nextQStart, _ := computeQuietHoursBoundsInTZ(cursor, cfg, tzName)
			if !qhActive && !nextQStart.IsZero() && nextQStart.After(cursor) {
				remBeforeQ := nextQStart.Sub(cursor).Seconds()
				if estDurSec > remBeforeQ {
					// Deferred past Quiet Hours unless smaller pass fits
					nextOpen := advancePastQuietHoursInTZ(nextQStart, cfg, tzName)
					cursor = nextOpen
					reason = fmt.Sprintf("Deferred until %s (Quiet Hours approaching)", nextOpen.In(loc).Format("15:04"))
					// Still continue projecting at nextOpen cleanly!
				} else if remBeforeQ < 3*3600 {
					reason = fmt.Sprintf("Scheduled before %s Quiet Hours", nextQStart.In(loc).Format("15:04"))
				}
			}
		}
		if reason == "" {
			if sl.carryOver && len(forecast.Jobs) == 0 {
				reason = "Prioritized carry-over"
			} else if globalUsedAt > 0 && len(globalTimes) > 0 && cursor.After(now.UTC().Add(15*time.Minute)) {
				reason = "Quota slot unlocks from previous 24h run"
			} else if forecast.FairShareActive {
				reason = fmt.Sprintf("Fair-share allocation (%d/%d/day cap)", estDl, sl.dailyLimit)
			} else if sl.pendingDel > 0 {
				reason = fmt.Sprintf("%d title(s) pending watched/expiry cleanup", sl.pendingDel)
			}
		}

		item := AutomateJobForecastItem{
			ListID:               sl.listID,
			AutomateID:           sl.automateID,
			ListName:             sl.title,
			ScheduledAt:          cursor.UTC().Format(time.RFC3339),
			Priority:             sl.priority,
			CarryOver:            sl.carryOver,
			EstimatedDownloads:   estDl,
			PendingDeletions:     sl.pendingDel,
			EstimatedDurationSec: estDurSec,
			Reason:               reason,
			DailyLimit:           sl.dailyLimit,
			UserPriorityRank:     sl.userRank,
			PriorityScore:        prioScore,
			PriorityReason:       prioReason,
			PriorityLabel:        prioLabel,
		}
		forecast.Jobs = append(forecast.Jobs, item)

		// Advance simulated quota usage and clock cleanly to project distinct future runs.
		for k := 0; k < estDl; k++ {
			sl.usedTimes = append(sl.usedTimes, cursor)
			globalTimes = append(globalTimes, cursor)
		}
		sl.carryOver = false
		gap := computeAdaptivePacerGapInTZ(cursor, cfg, readyCount, estDurSec, tzName)
		cursor = cursor.Add(gap)
	}

	if len(forecast.Jobs) > 0 {
		first := forecast.Jobs[0]
		forecast.NextJob = &first
	}
	return forecast
}

