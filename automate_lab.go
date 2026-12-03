package main

import (
	"context"
	"fmt"
	"strings"
	"time"
)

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
	a.state.AutomateQuarantine = make(map[string]AutomateQuarantineEntry)
	a.state.AutomateListExhausted = make(map[int]bool)
	a.state.AutomatePacer = AutomatePacerState{
		ActiveCycleReplacements: make(map[string]int),
	}
	a.state.LastAutomateRun = nil
	a.state.RecentAutomateRuns = nil
	a.appendAutomateHistoryLocked(now, "deleted", 0, "All Automate Lists", "", 0, 0, fmt.Sprintf("Cleared all (%d) %s movie(s) and reset all Automate state", len(allDeleted), AutomateTagLabel), false)
	a.cacheEpoch++
	rawState, serErr := a.serializeStateLocked()
	a.mu.Unlock()
	if serErr == nil {
		_ = a.writeSerializedState(rawState)
	}
	a.invalidateSiloMovieLookupCache()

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
