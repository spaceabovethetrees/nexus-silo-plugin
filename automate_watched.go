package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/events"
)

// --- Catalog Event Integration & Household Watched Cleanup Engine ---

// NotifyAutomateCatalogEvent wakes active order monitoring and watched deletion checks when Silo
// emits catalog.library.changed, catalog.item.changed, or scan.completed.
func (a *App) NotifyAutomateCatalogEvent(eventType string) {
	a.invalidateSiloMovieLookupCache()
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
				if !ord.Simulated && !isLabSim {
					a.mu.Lock()
					a.recordAutomateStatEventLocked(now, ord.ListID, AutomateStatCounters{WatchedCount: 1})
					a.mu.Unlock()
				}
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
				if !ord.Simulated && !isLabSim {
					freed := radMov.SizeOnDisk
					if freed <= 0 {
						freed = ord.SizeBytes
					}
					a.mu.Lock()
					a.recordAutomateStatEventLocked(now, ord.ListID, AutomateStatCounters{
						DeletedWatchedCount: 1,
						FreedBytes:          freed,
					})
					a.mu.Unlock()
				}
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
		rawState, serErr := a.serializeStateLocked()
		a.mu.Unlock()
		if serErr == nil {
			_ = a.writeSerializedState(rawState)
		}
	}

	if len(deletedLists) > 0 && hasSilo {
		a.invalidateSiloMovieLookupCache()
		_ = a.triggerSiloLibraryScan(ctx, trace)
		for listID := range deletedLists {
			go a.syncSingleList(context.Background(), listID, "watched_cleanup")
		}
	}

	trace.Finish("Watched sweep complete", nil)
	return nil
}

