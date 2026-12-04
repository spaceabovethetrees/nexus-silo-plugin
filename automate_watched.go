package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/events"
)

// --- Catalog Event Integration & Household Watched Cleanup Engine ---

func (a *App) scheduleDebouncedWatchedSweep(delay time.Duration) {
	a.watchedDebounceMu.Lock()
	defer a.watchedDebounceMu.Unlock()
	if a.watchedDebounceTimer != nil {
		a.watchedDebounceTimer.Stop()
	}
	a.watchedDebounceTimer = time.AfterFunc(delay, func() {
		a.wakeWatchedMonitor()
	})
}

// NotifyAutomateCatalogEvent wakes active order monitoring and schedules a debounced watched check when Silo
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
	a.scheduleDebouncedWatchedSweep(15 * time.Second)
}

// HandleSiloSessionStopped reacts to Silo session.stopped events (3s debounce to coalesce bursts).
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
	a.scheduleDebouncedWatchedSweep(3 * time.Second)
}

func (a *App) StartAutomateWatchedMonitor() {
	a.ensureLifecycleInit()
	a.watchedStartOnce.Do(func() {
		if a.watchedWakeCh == nil {
			a.watchedWakeCh = make(chan struct{}, 1)
		}
		if a.watchedStopCh == nil {
			a.watchedStopCh = make(chan struct{})
		}
		a.bgWG.Add(1)
		go a.runWatchedMonitorLoop(a.watchedStopCh)
	})
}

func (a *App) runWatchedMonitorLoop(stopCh <-chan struct{}) {
	defer a.bgWG.Done()
	rootCtx := a.rootContext()
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-stopCh:
			return
		case <-rootCtx.Done():
			return
		case <-a.watchedWakeCh:
			ctx, cancel := context.WithTimeout(rootCtx, 90*time.Second)
			_ = a.RunAutomateWatchedSweep(ctx, "event")
			cancel()
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(rootCtx, 90*time.Second)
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

func (a *App) evaluateContentWatchedDetailed(ctx context.Context, trace *RunTrace, mode, selectedProfileID, contentID string, profiles []SiloProfileRef) (watched bool, watchedAt time.Time, err error) {
	return a.evaluateContentWatchedDetailedWithBulk(ctx, trace, mode, selectedProfileID, contentID, profiles, nil, time.Time{}, false)
}

func (a *App) evaluateContentWatchedDetailedWithBulk(
	ctx context.Context,
	trace *RunTrace,
	mode, selectedProfileID, contentID string,
	profiles []SiloProfileRef,
	bulkPlayback map[string]map[string]time.Time,
	refDelivAt time.Time,
	hasDelivAt bool,
) (watched bool, watchedAt time.Time, err error) {
	sameProfs, extProfs := selectTargetProfilesForMode(mode, selectedProfileID, profiles)
	if len(sameProfs)+len(extProfs) == 0 {
		return false, time.Time{}, nil
	}

	var extPlayback map[string]time.Time
	if len(extProfs) > 0 {
		if bulkPlayback != nil {
			extPlayback = bulkPlayback[contentID]
		} else {
			pb, pbErr := a.FetchAdminCompletedPlaybackForItem(ctx, trace, contentID)
			if pbErr != nil {
				return false, time.Time{}, pbErr
			}
			extPlayback = pb
		}
	}
	bulkForItem := map[string]time.Time(nil)
	if bulkPlayback != nil {
		bulkForItem = bulkPlayback[contentID]
	}

	checkSameProfile := func(pid string) (bool, time.Time, error) {
		if ts, ok := bulkForItem[pid]; ok {
			if !hasDelivAt || (!ts.IsZero() && ts.After(refDelivAt)) {
				return true, ts, nil
			}
		}
		return a.FetchProfileCatalogItemWatched(ctx, trace, pid, contentID)
	}

	if mode == AutomateWatchedModeAllProfiles {
		var maxTS time.Time
		for _, p := range sameProfs {
			w, ts, wErr := checkSameProfile(p.ProfileID)
			if wErr != nil {
				return false, time.Time{}, wErr
			}
			if !w {
				return false, time.Time{}, nil
			}
			if !ts.IsZero() && (maxTS.IsZero() || ts.After(maxTS)) {
				maxTS = ts
			}
		}
		for _, p := range extProfs {
			ts, ok := extPlayback[p.ProfileID]
			if !ok {
				return false, time.Time{}, nil
			}
			if !ts.IsZero() && (maxTS.IsZero() || ts.After(maxTS)) {
				maxTS = ts
			}
		}
		return true, maxTS, nil
	}

	anyWatched := false
	var latestTS time.Time
	for _, p := range sameProfs {
		w, ts, wErr := checkSameProfile(p.ProfileID)
		if wErr != nil {
			return false, time.Time{}, wErr
		}
		if w {
			anyWatched = true
			if !ts.IsZero() && (latestTS.IsZero() || ts.After(latestTS)) {
				latestTS = ts
			}
		}
	}
	for _, p := range extProfs {
		if ts, ok := extPlayback[p.ProfileID]; ok {
			anyWatched = true
			if !ts.IsZero() && (latestTS.IsZero() || ts.After(latestTS)) {
				latestTS = ts
			}
		}
	}
	return anyWatched, latestTS, nil
}

func (a *App) evaluateContentWatchedAcrossProfiles(ctx context.Context, trace *RunTrace, mode, selectedProfileID, contentID string, profiles []SiloProfileRef) (bool, error) {
	w, _, err := a.evaluateContentWatchedDetailed(ctx, trace, mode, selectedProfileID, contentID, profiles)
	return w, err
}

func resolveOrderDeliveredTime(ord AutomateOrderRecord) (time.Time, bool) {
	if ts, ok := parseFlexTime(ord.DeliveredAt); ok {
		return ts.UTC(), true
	}
	if ts, ok := parseFlexTime(ord.CompletedAt); ok {
		return ts.UTC(), true
	}
	return time.Time{}, false
}

// isNewPostDeliveryWatch returns true ONLY if Silo reports a watch strictly after delivered_at
// (or a post-delivery unwatched -> watched transition), protecting rewatches and 2-way sync history.
func isNewPostDeliveryWatch(ord *AutomateOrderRecord, watched bool, watchedAt time.Time) bool {
	if !watched {
		return false
	}
	delivAt, hasDeliv := resolveOrderDeliveredTime(*ord)
	if !watchedAt.IsZero() {
		if hasDeliv && !watchedAt.UTC().After(delivAt) {
			return false
		}
		if ord.BaselineSnapshotted && strings.TrimSpace(ord.BaselineWatchedAt) != "" {
			if baseTS, ok := parseFlexTime(ord.BaselineWatchedAt); ok && !watchedAt.UTC().After(baseTS.UTC()) {
				return false
			}
		}
		return true
	}
	if ord.BaselineSnapshotted && ord.BaselineWatched {
		return false
	}
	return true
}

func (a *App) snapshotOrderDeliveryBaseline(ctx context.Context, trace *RunTrace, ord *AutomateOrderRecord, watchedCfg AutomateWatchedSettings, profiles []SiloProfileRef) {
	if ord == nil || ord.Simulated || isSimulatedOrderRecord(*ord) {
		return
	}
	if strings.TrimSpace(ord.SiloContentID) == "" || len(profiles) == 0 {
		ord.BaselineSnapshotted = true
		return
	}
	w, wat, err := a.evaluateContentWatchedDetailed(ctx, trace, watchedCfg.Mode, watchedCfg.SelectedProfileID, ord.SiloContentID, profiles)
	if err != nil {
		return
	}
	ord.BaselineSnapshotted = true
	ord.BaselineWatched = w
	if !wat.IsZero() {
		ord.BaselineWatchedAt = wat.UTC().Format(time.RFC3339)
	} else {
		ord.BaselineWatchedAt = ""
	}
}

// RunAutomateWatchedSweep checks completed Automate titles for lists with AutomateDeleteWatched enabled
// against global AutomateWatched & Keep/Expire settings, manages baseline snapshot protection,
// grace-period countdowns, unwatch reverts, and safely deletes eligible nexus-automate titles.
func (a *App) RunAutomateWatchedSweep(ctx context.Context, trigger string) error {
	a.watchedRunMu.Lock()
	defer a.watchedRunMu.Unlock()

	now := a.nowUTC()
	trig := strings.TrimSpace(trigger)
	if trig == "" {
		trig = "sweep"
	}

	if rem, cd := a.serviceCooldownRemaining("silo"); cd {
		a.writeLog("DEBUG", "AUTOMATE", fmt.Sprintf("Watched sweep deferred — Silo cooldown active (%ds remaining)", int(rem.Seconds())), "")
		return nil
	}

	a.mu.RLock()
	watchedCfg := normalizeAutomateWatchedSettings(a.state.AutomateWatched)
	autoCfg := normalizeAutomateGlobalConfig(a.state.AutomateConfig)
	radarrCfg := a.state.Radarr
	tzLoc := resolveDateTimeLocation(a.effectiveTimezoneLocked())
	hasSilo := strings.TrimSpace(a.state.SiloAPIKey) != ""
	hasMDBList := strings.TrimSpace(a.state.MDBListAPIKey) != ""
	profiles := append([]SiloProfileRef(nil), a.cachedSiloProfiles...)
	ordersSnap := append([]AutomateOrderRecord(nil), a.state.AutomateOrders...)
	metaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		metaMap[cl.ID] = cl
	}
	listNames := make(map[int]string, len(a.state.Rules))
	deleteWatchedLists := make(map[int]bool, len(a.state.Rules))
	type protectRuleRef struct {
		listID int
		title  string
		meta   MDBListMeta
		rule   ListSyncRule
	}
	var protectRules []protectRuleRef
	for lid, r := range a.state.Rules {
		if r != nil {
			n, _, _ := resolveAutomateRuleTitle(r, metaMap)
			listNames[lid] = n
			if r.AutomateEnabled && r.AutomateDeleteWatched {
				deleteWatchedLists[lid] = true
			} else if r.AutomateEnabled && !r.AutomateDeleteWatched {
				protectRules = append(protectRules, protectRuleRef{
					listID: lid,
					title:  n,
					meta:   metaMap[lid],
					rule:   *r,
				})
			}
		}
	}
	a.mu.RUnlock()

	if !hasSilo {
		return nil
	}

	hasWatchCandidates := false
	for _, ord := range ordersSnap {
		if (isAutomateOrderCompleteStatus(ord.Status) && (deleteWatchedLists[ord.ListID] || autoCfg.UnwatchedExpireDays > 0)) ||
			strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete) {
			hasWatchCandidates = true
			break
		}
	}
	if !hasWatchCandidates {
		return nil
	}

	trace := a.StartRunTrace("AUTOMATE", "watched_sweep_"+trig, false)

	// Ensure multi-list Keep-Wins membership is populated for active Automate lists that forbid watched deletion.
	protectMembership := make(map[int]map[int]bool, len(protectRules))
	for _, pr := range protectRules {
		if set, ok := a.getListTMDBSet(pr.listID); ok {
			protectMembership[pr.listID] = set
			continue
		}
		if hasMDBList && pr.meta.ID != 0 {
			if entries, _, fErr := a.fetchMDBListItemsForMetaSorted(ctx, pr.meta, pr.rule.MaxItems, pr.rule.SortOrder, "watched_keep_check"); fErr == nil {
				a.recordListTMDBEntries(pr.listID, entries)
				if set, ok := a.getListTMDBSet(pr.listID); ok {
					protectMembership[pr.listID] = set
				}
			}
		}
	}
	findProtectingListName := func(tmdbID, ownerListID int) (string, bool) {
		if tmdbID <= 0 || len(protectRules) == 0 {
			return "", false
		}
		for _, pr := range protectRules {
			if pr.listID == ownerListID {
				continue
			}
			if set := protectMembership[pr.listID]; set != nil && set[tmdbID] {
				return pr.title, true
			}
		}
		return "", false
	}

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

	var bulkPlayback map[string]map[string]time.Time
	if pb, pbErr := a.FetchAdminCompletedPlaybackBulk(ctx, trace); pbErr == nil {
		bulkPlayback = pb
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
	var expiredTMDBs []int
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
		if rem, cd := a.serviceCooldownRemaining("radarr"); cd {
			trace.Warn("Watched cleanup deferred Radarr delete due to active server cooldown", fmt.Sprintf("%ds", int(rem.Seconds())))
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
	profileQueryCount := 0
	for i := range ordersSnap {
		ord := &ordersSnap[i]
		if !debugSim && isSimulatedOrderRecord(*ord) {
			continue
		}
		// Permanently exempt Nexus Talk requests and Keep-protected titles from Watched Cleanup and Auto-expire.
		if ord.NexusTalkRequest || ord.ListID == NexusTalkListID || ord.ProtectedKeep {
			continue
		}
		isComp := isAutomateOrderCompleteStatus(ord.Status)
		isPendingDel := strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete)
		if !isComp && !isPendingDel {
			continue
		}
		wantDeleteWatched := deleteWatchedLists[ord.ListID]
		wantUnwatchedExpire := autoCfg.UnwatchedExpireDays > 0
		if isComp && !wantDeleteWatched && !wantUnwatchedExpire {
			continue
		}

		label := formatMovieTitleYear(ord.Title, ord.Year)
		isLabSim := ord.FailureReason == "lab_sim_watched"

		refDelivAt, hasDelivAt := resolveOrderDeliveredTime(*ord)
		if !hasDelivAt {
			if ot, ok := parseFlexTime(ord.OrderedAt); ok {
				refDelivAt = ot.UTC()
				hasDelivAt = true
			}
		}

		// Multi-List Overlap Keep-Wins Protection: never delete if another active enabled Automate list containing
		// this movie has Remove Watched disabled.
		if protListName, protected := findProtectingListName(ord.TMDBID, ord.ListID); protected && !isLabSim {
			protDetail := fmt.Sprintf("Protected — active on %q with Remove watched disabled", protListName)
			if isPendingDel || ord.StatusDetail != protDetail {
				if isPendingDel {
					if strings.HasPrefix(ord.SiloContentID, "local-") {
						ord.Status = AutomateOrderStatusCompleteUnmatched
					} else {
						ord.Status = AutomateOrderStatusComplete
					}
					ord.WatchedSatisfiedAt = ""
					ord.DeleteEligibleAt = ""
				}
				ord.StatusDetail = protDetail
				ord.UpdatedAt = nowStr
				changed = true
				historyEvents = append(historyEvents, automateHistoryPending{"watched_cleanup", ord.ListID, ord.Title, ord.Year, ord.TMDBID, protDetail})
				trace.Step(fmt.Sprintf("Multi-list Keep-Wins protected %s", label), protDetail)
			}
			continue
		}

		// For Auto-expire-only orders (Remove watched OFF), skip Silo per-item lookups until unwatched_expire_days elapses.
		if isComp && !wantDeleteWatched && wantUnwatchedExpire && hasDelivAt && !isLabSim {
			expireAt := refDelivAt.Add(time.Duration(autoCfg.UnwatchedExpireDays) * 24 * time.Hour)
			if autoCfg.MinKeepDays > 0 {
				minKeepUntil := refDelivAt.Add(time.Duration(autoCfg.MinKeepDays) * 24 * time.Hour)
				if minKeepUntil.After(expireAt) {
					expireAt = minKeepUntil
				}
			}
			if now.UTC().Before(expireAt) {
				continue
			}
		}

		if strings.TrimSpace(ord.SiloContentID) == "" && !isLabSim {
			ensureLookup()
			if ci, found := findMovieInSiloLookup(siloLookup, ord.TMDBID, ord.IMDBID, ord.Title, ord.Year); found {
				ord.SiloContentID = ci.ContentID
				changed = true
			}
		}

		watched := isLabSim
		var watchedAt time.Time
		if !isLabSim && strings.TrimSpace(ord.SiloContentID) != "" {
			if profileQueryCount > 2 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(50 * time.Millisecond):
				}
			}
			w, wAt, wErr := a.evaluateContentWatchedDetailedWithBulk(ctx, trace, watchedCfg.Mode, watchedCfg.SelectedProfileID, ord.SiloContentID, profiles, bulkPlayback, refDelivAt, hasDelivAt)
			profileQueryCount++
			if wErr != nil {
				trace.Warn(fmt.Sprintf("Watched evaluation failed for %s", label), wErr.Error())
				continue
			}
			watched = w
			watchedAt = wAt
		}

		if !watched && ord.BaselineSnapshotted && ord.BaselineWatched {
			ord.BaselineWatched = false
			ord.BaselineWatchedAt = ""
			changed = true
		}

		if isComp && wantDeleteWatched && watched && !isNewPostDeliveryWatch(ord, watched, watchedAt) {
			trace.DebugVar("automate_watched_baseline_protected", map[string]any{
				"title":               label,
				"delivered_at":        ord.DeliveredAt,
				"watched_at":          watchedAt,
				"baseline_watched":    ord.BaselineWatched,
				"baseline_watched_at": ord.BaselineWatchedAt,
			}, "ignored pre-existing or older 2-way sync watched state")
			continue
		}

		if watched && (isPendingDel || wantDeleteWatched) {
			if isComp && wantDeleteWatched {
				ord.WatchedSatisfiedAt = nowStr
				delAt := now.UTC().Add(time.Duration(watchedCfg.GracePeriodMinutes) * time.Minute)
				if autoCfg.MinKeepDays > 0 && hasDelivAt {
					minKeepUntil := refDelivAt.Add(time.Duration(autoCfg.MinKeepDays) * 24 * time.Hour)
					if minKeepUntil.After(delAt) {
						delAt = minKeepUntil
					}
				}
				ord.DeleteEligibleAt = delAt.Format(time.RFC3339)
				ord.Status = AutomateOrderStatusPendingDelete
				if !delAt.After(now.UTC()) {
					ord.StatusDetail = fmt.Sprintf("Watched — queued for immediate cleanup: %s", label)
				} else if autoCfg.MinKeepDays > 0 && hasDelivAt && delAt.Equal(refDelivAt.Add(time.Duration(autoCfg.MinKeepDays)*24*time.Hour)) {
					ord.StatusDetail = fmt.Sprintf("Watched — protected by %dd min keep until %s: %s", autoCfg.MinKeepDays, delAt.In(tzLoc).Format("2006-01-02 15:04"), label)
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
				a.mu.RLock()
				notifyDelWarn := a.state.NexusTalk.Notifications.NotifyDeletionWarning == nil || *a.state.NexusTalk.Notifications.NotifyDeletionWarning
				hasTG := strings.TrimSpace(a.state.Telegram.BotToken) != ""
				a.mu.RUnlock()
				if notifyDelWarn && hasTG && !ord.Simulated && !isLabSim {
					go a.sendTelegramToChatOrAll(context.Background(), 0, nexusTalkText("en", "notify_deletion_warning", escapeTelegramHTML(label), escapeTelegramHTML(ord.StatusDetail)), false, true, nil)
				}
			}

			delAt, hasDelAt := parseFlexTime(ord.DeleteEligibleAt)
			if hasDelAt && autoCfg.MinKeepDays > 0 && hasDelivAt {
				minKeepUntil := refDelivAt.Add(time.Duration(autoCfg.MinKeepDays) * 24 * time.Hour)
				if minKeepUntil.After(delAt.UTC()) {
					delAt = minKeepUntil
					if ord.DeleteEligibleAt != minKeepUntil.Format(time.RFC3339) {
						ord.DeleteEligibleAt = minKeepUntil.Format(time.RFC3339)
						ord.StatusDetail = fmt.Sprintf("Watched — protected by %dd min keep until %s: %s", autoCfg.MinKeepDays, minKeepUntil.In(tzLoc).Format("2006-01-02 15:04"), label)
						ord.UpdatedAt = nowStr
						changed = true
					}
				}
			}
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
			continue
		}

		if isPendingDel && !watched && !isLabSim {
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
			continue
		}

		// Auto-expire unwatched Automate-fetched titles past unwatched_expire_days since delivered_at.
		if isComp && !watched && wantUnwatchedExpire && hasDelivAt && !isLabSim {
			expireAt := refDelivAt.Add(time.Duration(autoCfg.UnwatchedExpireDays) * 24 * time.Hour)
			if autoCfg.MinKeepDays > 0 {
				minKeepUntil := refDelivAt.Add(time.Duration(autoCfg.MinKeepDays) * 24 * time.Hour)
				if minKeepUntil.After(expireAt) {
					expireAt = minKeepUntil
				}
			}
			if now.UTC().Before(expireAt) {
				continue
			}
			if !strings.HasPrefix(trig, "lab_") && a.isInQuietHours(now) {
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
				ord.StatusDetail = fmt.Sprintf("Auto-expired unwatched %s (already absent from Radarr)", label)
				ord.CompletedAt = nowStr
				ord.UpdatedAt = nowStr
				changed = true
				deletedLists[ord.ListID] = true
				historyEvents = append(historyEvents, automateHistoryPending{"expired", ord.ListID, ord.Title, ord.Year, ord.TMDBID, ord.StatusDetail})
				continue
			}
			if nexusTagID <= 0 || !hasArrTag(radMov.Tags, nexusTagID) {
				trace.Warn(fmt.Sprintf("Skipped unwatched expiry for %s: missing %s tag", label, AutomateTagLabel), fmt.Sprintf("radarrMovieId=%d", radMov.ID))
				continue
			}
			delEndpoint := fmt.Sprintf("/api/v3/movie/%d?deleteFiles=true", radMov.ID)
			if delErr := a.arrDelete(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, delEndpoint); delErr != nil {
				trace.Error(fmt.Sprintf("Failed unwatched expiry Radarr delete for %s", label), delErr.Error())
				continue
			}
			ord.Status = AutomateOrderStatusDeleted
			ord.FailureReason = ""
			ord.StatusDetail = fmt.Sprintf("Auto-expired unwatched %s after %d days", label, autoCfg.UnwatchedExpireDays)
			ord.CompletedAt = nowStr
			ord.UpdatedAt = nowStr
			changed = true
			deletedLists[ord.ListID] = true
			if ord.TMDBID > 0 {
				expiredTMDBs = append(expiredTMDBs, ord.TMDBID)
			}
			if !ord.Simulated {
				freed := radMov.SizeOnDisk
				if freed <= 0 {
					freed = ord.SizeBytes
				}
				if freed > 0 {
					a.mu.Lock()
					a.recordAutomateStatEventLocked(now, ord.ListID, AutomateStatCounters{FreedBytes: freed})
					a.mu.Unlock()
				}
			}
			historyEvents = append(historyEvents, automateHistoryPending{"expired", ord.ListID, ord.Title, ord.Year, ord.TMDBID, fmt.Sprintf("Auto-expired — unwatched for %d days", autoCfg.UnwatchedExpireDays)})
			trace.Step(fmt.Sprintf("Keep & Expire deleted unwatched %s from Radarr (%dd)", label, autoCfg.UnwatchedExpireDays), fmt.Sprintf("list=#%d radarrMovieId=%d", ord.ListID, radMov.ID))
		}
	}

	if changed {
		a.mu.Lock()
		a.state.AutomateOrders = ordersSnap
		for _, tid := range expiredTMDBs {
			a.setTMDBUnavailableCooldownLocked(tid, now, automateUnavailableCooldownDur)
		}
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

