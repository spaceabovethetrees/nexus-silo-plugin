package main

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const automateStatsDailyRetentionDays = 400

func (c *AutomateStatCounters) add(delta AutomateStatCounters) {
	c.OrderedCount += delta.OrderedCount
	c.DeliveredCount += delta.DeliveredCount
	c.WatchedCount += delta.WatchedCount
	c.DeletedWatchedCount += delta.DeletedWatchedCount
	c.FreedBytes += delta.FreedBytes
	c.FillUpCount += delta.FillUpCount
	c.SkippedCount += delta.SkippedCount
}

func (c AutomateStatCounters) hasPositiveActivity() bool {
	return c.OrderedCount > 0 ||
		c.DeliveredCount > 0 ||
		c.WatchedCount > 0 ||
		c.DeletedWatchedCount > 0 ||
		c.FillUpCount > 0
}

func toWindowSummary(c AutomateStatCounters) AutomateStatsWindowSummary {
	var pct float64
	if c.DeliveredCount > 0 {
		pct = float64(c.WatchedCount) * 100.0 / float64(c.DeliveredCount)
		if pct > 100 {
			pct = 100
		}
		pct = float64(int(pct*10+0.5)) / 10.0
	}
	return AutomateStatsWindowSummary{
		AutomateStatCounters: c,
		WatchThroughPct:      pct,
	}
}

func (a *App) ensureAutomateStatsMapsLocked() {
	if a.state.AutomateStats.Daily == nil {
		a.state.AutomateStats.Daily = make(map[string]AutomateStatCounters)
	}
	if a.state.AutomateStats.DailyByList == nil {
		a.state.AutomateStats.DailyByList = make(map[string]map[int]AutomateStatCounters)
	}
	if a.state.AutomateStats.ArchiveListAllTime == nil {
		a.state.AutomateStats.ArchiveListAllTime = make(map[int]AutomateStatCounters)
	}
}

// recordAutomateStatEventLocked increments real (non-simulated, non-dryRun) Automate activity counters.
func (a *App) recordAutomateStatEventLocked(now time.Time, listID int, delta AutomateStatCounters) {
	if delta == (AutomateStatCounters{}) {
		return
	}
	a.ensureAutomateStatsMapsLocked()
	dayKey := now.UTC().Format("2006-01-02")

	tot := a.state.AutomateStats.Daily[dayKey]
	tot.add(delta)
	a.state.AutomateStats.Daily[dayKey] = tot

	if listID != 0 {
		dayLists := a.state.AutomateStats.DailyByList[dayKey]
		if dayLists == nil {
			dayLists = make(map[int]AutomateStatCounters)
			a.state.AutomateStats.DailyByList[dayKey] = dayLists
		}
		lt := dayLists[listID]
		lt.add(delta)
		dayLists[listID] = lt
	}

	if delta.hasPositiveActivity() {
		nowISO := now.UTC().Format(time.RFC3339)
		if curLast, ok := parseFlexTime(a.state.AutomateStats.LastActiveAt); !ok || now.UTC().After(curLast.UTC()) {
			a.state.AutomateStats.LastActiveAt = nowISO
		}
	}
}

// pruneAutomateStatsLocked rolls daily buckets older than automateStatsDailyRetentionDays into ArchiveAllTime/ArchiveListAllTime.
func (a *App) pruneAutomateStatsLocked(now time.Time) bool {
	if len(a.state.AutomateStats.Daily) == 0 && len(a.state.AutomateStats.DailyByList) == 0 {
		return false
	}
	a.ensureAutomateStatsMapsLocked()
	cutoff := now.UTC().Truncate(24*time.Hour).AddDate(0, 0, -automateStatsDailyRetentionDays)
	changed := false
	for dayKey, cnt := range a.state.AutomateStats.Daily {
		t, err := time.Parse("2006-01-02", dayKey)
		if err != nil {
			delete(a.state.AutomateStats.Daily, dayKey)
			delete(a.state.AutomateStats.DailyByList, dayKey)
			changed = true
			continue
		}
		if t.Before(cutoff) {
			a.state.AutomateStats.ArchiveAllTime.add(cnt)
			if byList, ok := a.state.AutomateStats.DailyByList[dayKey]; ok {
				for lid, lc := range byList {
					arch := a.state.AutomateStats.ArchiveListAllTime[lid]
					arch.add(lc)
					a.state.AutomateStats.ArchiveListAllTime[lid] = arch
				}
			}
			delete(a.state.AutomateStats.Daily, dayKey)
			delete(a.state.AutomateStats.DailyByList, dayKey)
			changed = true
		}
	}
	return changed
}

// backfillAutomateStatsFromHistoryLocked seeds AutomateStats from existing non-simulated order/run history once.
func (a *App) backfillAutomateStatsFromHistoryLocked(now time.Time) bool {
	if a.state.AutomateStats.Backfilled {
		return false
	}
	if len(a.state.AutomateStats.Daily) > 0 || len(a.state.AutomateStats.ArchiveListAllTime) > 0 || a.state.AutomateStats.ArchiveAllTime != (AutomateStatCounters{}) {
		a.state.AutomateStats.Backfilled = true
		return true
	}

	a.ensureAutomateStatsMapsLocked()
	// Track already-counted (listID, tmdbID, cycleID) tuples so active AutomateOrders don't double-count AutomateOrderHistory.
	seenOrderKeys := make(map[string]bool)
	for listID, entries := range a.state.AutomateOrderHistory {
		for _, ent := range entries {
			ts := now
			if parsed, ok := parseFlexTime(ent.OrderedAt); ok {
				ts = parsed
			}
			key := fmt.Sprintf("%d:%d:%s", listID, ent.TMDBID, ent.CycleID)
			seenOrderKeys[key] = true
			delta := AutomateStatCounters{OrderedCount: 1}
			if ent.Outcome == AutomateOrderStatusComplete || ent.Outcome == AutomateOrderStatusCompleteUnmatched {
				delta.DeliveredCount = 1
			}
			a.recordAutomateStatEventLocked(ts, listID, delta)
		}
	}

	for _, ord := range a.state.AutomateOrders {
		ts := now
		if parsed, ok := parseFlexTime(ord.OrderedAt); ok {
			ts = parsed
		}
		key := fmt.Sprintf("%d:%d:%s", ord.ListID, ord.TMDBID, ord.CycleID)
		var delta AutomateStatCounters
		if !seenOrderKeys[key] {
			delta.OrderedCount = 1
			if isAutomateOrderCompleteStatus(ord.Status) || strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete) || strings.EqualFold(ord.Status, AutomateOrderStatusDeleted) {
				delta.DeliveredCount = 1
			}
		} else if strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete) || strings.EqualFold(ord.Status, AutomateOrderStatusDeleted) {
			// Ensure delivered_count was counted even if AutomateOrderHistory wasn't updated before deletion.
			delta.DeliveredCount = 1
		}
		if ord.ReplacedFromTMDBID > 0 {
			delta.FillUpCount = 1
		}
		if strings.TrimSpace(ord.WatchedSatisfiedAt) != "" || strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete) || strings.EqualFold(ord.Status, AutomateOrderStatusDeleted) {
			delta.WatchedCount = 1
		}
		if strings.EqualFold(ord.Status, AutomateOrderStatusDeleted) {
			delta.DeletedWatchedCount = 1
			if ord.SizeBytes > 0 {
				delta.FreedBytes = ord.SizeBytes
			}
		}
		a.recordAutomateStatEventLocked(ts, ord.ListID, delta)
	}

	for _, run := range a.state.RecentAutomateRuns {
		ts := now
		if parsed, ok := parseFlexTime(run.Timestamp); ok {
			ts = parsed
		}
		for _, lr := range run.ListResults {
			skipped := lr.SkippedInSilo + lr.SkippedInArr + lr.SkippedQuota + lr.SkippedSonarr + lr.SkippedInvalid + lr.SkippedUnreleased
			if skipped > 0 {
				a.recordAutomateStatEventLocked(ts, lr.ListID, AutomateStatCounters{SkippedCount: skipped})
			}
		}
	}

	a.state.AutomateStats.Backfilled = true
	return true
}

// buildAutomateStatsOverviewLocked computes rolling 24h, 7d, 30d, 365d, and all_time summaries plus per-list rollups.
func (a *App) buildAutomateStatsOverviewLocked(now time.Time) AutomateStatsOverview {
	windowsList := []string{"24h", "7d", "30d", "365d", "all_time"}
	globalSums := make(map[string]AutomateStatCounters, len(windowsList))
	perListSums := make(map[int]map[string]AutomateStatCounters)
	perListLastActive := make(map[int]string)

	ensureListWin := func(lid int) map[string]AutomateStatCounters {
		m := perListSums[lid]
		if m == nil {
			m = make(map[string]AutomateStatCounters, len(windowsList))
			perListSums[lid] = m
		}
		return m
	}

	todayUTC := now.UTC().Truncate(24 * time.Hour)

	// Start all_time totals from archived rollups (>400 days old).
	allTimeG := globalSums["all_time"]
	allTimeG.add(a.state.AutomateStats.ArchiveAllTime)
	globalSums["all_time"] = allTimeG
	for lid, arch := range a.state.AutomateStats.ArchiveListAllTime {
		lw := ensureListWin(lid)
		cur := lw["all_time"]
		cur.add(arch)
		lw["all_time"] = cur
	}

	for dayKey, cnt := range a.state.AutomateStats.Daily {
		t, err := time.Parse("2006-01-02", dayKey)
		if err != nil {
			continue
		}
		daysDiff := int(todayUTC.Sub(t.UTC()).Hours() / 24)
		var matched []string
		matched = append(matched, "all_time")
		if daysDiff >= 0 && daysDiff < 365 {
			matched = append(matched, "365d")
		}
		if daysDiff >= 0 && daysDiff < 30 {
			matched = append(matched, "30d")
		}
		if daysDiff >= 0 && daysDiff < 7 {
			matched = append(matched, "7d")
		}
		if daysDiff == 0 {
			matched = append(matched, "24h")
		}
		for _, w := range matched {
			g := globalSums[w]
			g.add(cnt)
			globalSums[w] = g
		}
		if byList, ok := a.state.AutomateStats.DailyByList[dayKey]; ok {
			for lid, lc := range byList {
				lw := ensureListWin(lid)
				for _, w := range matched {
					c := lw[w]
					c.add(lc)
					lw[w] = c
				}
				if lc.hasPositiveActivity() {
					dayISO := t.UTC().Format(time.RFC3339)
					if prev, errOrEmpty := parseFlexTime(perListLastActive[lid]); !errOrEmpty || t.UTC().After(prev.UTC()) {
						perListLastActive[lid] = dayISO
					}
				}
			}
		}
	}

	// Build list metadata & active rule map.
	metaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		metaMap[cl.ID] = cl
	}
	listIDsSet := make(map[int]bool, len(perListSums)+len(a.state.Rules))
	for lid := range perListSums {
		listIDsSet[lid] = true
	}
	for lid, r := range a.state.Rules {
		if r != nil && (r.AutomateEnabled || r.AutomateID > 0) {
			listIDsSet[lid] = true
		}
	}

	listsOut := make([]AutomateListStatsSummary, 0, len(listIDsSet))
	for lid := range listIDsSet {
		rule := a.state.Rules[lid]
		name := fmt.Sprintf("List #%d", lid)
		if rule != nil {
			if custom := strings.TrimSpace(rule.CustomTitle); custom != "" {
				name = custom
			} else if meta, ok := metaMap[lid]; ok && strings.TrimSpace(meta.Name) != "" {
				name = strings.TrimSpace(meta.Name)
			}
		} else if meta, ok := metaMap[lid]; ok && strings.TrimSpace(meta.Name) != "" {
			name = strings.TrimSpace(meta.Name)
		}
		autoID := 0
		active := false
		if lid == NexusTalkListID {
			if strings.TrimSpace(name) == "" || strings.HasPrefix(name, "List #") {
				name = "Nexus Talk"
			}
			active = a.isTelegramConfiguredLocked()
		} else if rule != nil {
			autoID = rule.AutomateID
			active = rule.AutomateEnabled
		}
		lw := perListSums[lid]
		winMap := make(map[string]AutomateStatsWindowSummary, len(windowsList))
		hasAnyAllTime := false
		for _, w := range windowsList {
			c := lw[w]
			winMap[w] = toWindowSummary(c)
			if w == "all_time" && (c.hasPositiveActivity() || c.SkippedCount > 0) {
				hasAnyAllTime = true
			}
		}
		if !active && !hasAnyAllTime {
			continue
		}
		var lastJobDur float64
		var lastJobTitles int
		if lt := a.state.AutomateTimingArchive.Lists[lid]; lt != nil {
			lastJobDur = lt.LastJobDurationSeconds
			lastJobTitles = lt.LastJobTitles
		}
		listsOut = append(listsOut, AutomateListStatsSummary{
			ListID:                   lid,
			ListName:                 name,
			AutomateID:               autoID,
			Active:                   active,
			Windows:                  winMap,
			LastActiveAt:             perListLastActive[lid],
			EstimatedSecondsPerTitle: a.blendedSecondsPerTitleLocked(lid),
			LastJobDurationSeconds:   lastJobDur,
			LastJobTitles:            lastJobTitles,
		})
	}
	sort.Slice(listsOut, func(i, j int) bool {
		if listsOut[i].Active != listsOut[j].Active {
			return listsOut[i].Active
		}
		oi := listsOut[i].Windows["all_time"].OrderedCount
		oj := listsOut[j].Windows["all_time"].OrderedCount
		if oi != oj {
			return oi > oj
		}
		return listsOut[i].ListID < listsOut[j].ListID
	})

	winSummary := make(map[string]AutomateStatsWindowSummary, len(windowsList))
	for _, w := range windowsList {
		winSummary[w] = toWindowSummary(globalSums[w])
	}

	// Front card appears iff real positive Automate usage occurred within the last 30 days.
	showFront := globalSums["30d"].hasPositiveActivity()
	if !showFront && strings.TrimSpace(a.state.AutomateStats.LastActiveAt) != "" {
		if lastT, ok := parseFlexTime(a.state.AutomateStats.LastActiveAt); ok {
			diff := now.UTC().Sub(lastT.UTC())
			if diff >= 0 && diff <= 30*24*time.Hour {
				showFront = true
			}
		}
	}

	globalAvgSec := a.state.AutomateTimingArchive.GlobalAvgSecondsPerTitle
	if globalAvgSec <= 0 {
		globalAvgSec = float64(ColdStartSecondsPerTitle)
	}
	var tiersCopy map[string]*AutomateQualityTierTiming
	if len(a.state.AutomateTimingArchive.QualityTiers) > 0 {
		tiersCopy = make(map[string]*AutomateQualityTierTiming, len(a.state.AutomateTimingArchive.QualityTiers))
		for k, v := range a.state.AutomateTimingArchive.QualityTiers {
			if v != nil {
				cp := *v
				tiersCopy[k] = &cp
			}
		}
	}

	return AutomateStatsOverview{
		ShowFrontCard:            showFront,
		LastActiveAt:             a.state.AutomateStats.LastActiveAt,
		Windows:                  winSummary,
		Lists:                    listsOut,
		GlobalAvgSecondsPerTitle: globalAvgSec,
		TimingSampleCount:        a.state.AutomateTimingArchive.SampleCount,
		QualityTiers:             tiersCopy,
	}
}
