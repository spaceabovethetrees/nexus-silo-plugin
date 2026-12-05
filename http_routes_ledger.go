package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

type apiEventItem struct {
	EventID       int64          `json:"event_id"`
	RunID         string         `json:"run_id,omitempty"`
	OrderID       string         `json:"order_id,omitempty"`
	Module        string         `json:"module"`
	Provider      string         `json:"provider"`
	MediaType     string         `json:"media_type"`
	Category      string         `json:"category"`
	Severity      string         `json:"severity"`
	ListID        int            `json:"list_id,omitempty"`
	ListName      string         `json:"list_name,omitempty"`
	TMDBID        int            `json:"tmdb_id,omitempty"`
	TVDBID        int            `json:"tvdb_id,omitempty"`
	SeasonNumber  int            `json:"season_number,omitempty"`
	EpisodeNumber int            `json:"episode_number,omitempty"`
	Title         string         `json:"title,omitempty"`
	Year          int            `json:"year,omitempty"`
	Summary       string         `json:"summary"`
	Details       map[string]any `json:"details,omitempty"`
	TimestampMs   int64          `json:"timestamp_ms"`
	Timestamp     string         `json:"timestamp"`
}

func ledgerEventsToAPIItems(evs []LedgerEvent) []apiEventItem {
	items := make([]apiEventItem, 0, len(evs))
	for _, ev := range evs {
		var detailsMap map[string]any
		if strings.TrimSpace(ev.DetailsJSON) != "" && ev.DetailsJSON != "{}" {
			_ = json.Unmarshal([]byte(ev.DetailsJSON), &detailsMap)
		}
		items = append(items, apiEventItem{
			EventID:       ev.EventID,
			RunID:         ev.RunID,
			OrderID:       ev.OrderID,
			Module:        ev.Module,
			Provider:      ev.Provider,
			MediaType:     ev.MediaType,
			Category:      ev.Category,
			Severity:      ev.Severity,
			ListID:        ev.ListID,
			ListName:      ev.ListName,
			TMDBID:        ev.TMDBID,
			TVDBID:        ev.TVDBID,
			SeasonNumber:  ev.SeasonNumber,
			EpisodeNumber: ev.EpisodeNumber,
			Title:         ev.Title,
			Year:          ev.Year,
			Summary:       ev.Summary,
			Details:       detailsMap,
			TimestampMs:   ev.TimestampMs,
			Timestamp:     time.UnixMilli(ev.TimestampMs).UTC().Format(time.RFC3339),
		})
	}
	return items
}

func resolveWindowStart(now time.Time, win string) (time.Time, string) {
	switch strings.ToLower(strings.TrimSpace(win)) {
	case "24h":
		return now.UTC().Add(-24 * time.Hour), "24h"
	case "48h":
		return now.UTC().Add(-48 * time.Hour), "48h"
	case "7d":
		return now.UTC().Add(-7 * 24 * time.Hour), "7d"
	case "30d":
		return now.UTC().Add(-30 * 24 * time.Hour), "30d"
	case "365d":
		return now.UTC().Add(-365 * 24 * time.Hour), "365d"
	default:
		return time.Time{}, "all"
	}
}

func statsRowToWindowSummary(r StatsRow) AutomateStatsWindowSummary {
	counters := AutomateStatCounters{
		OrderedCount:        int(r.OrderedCount),
		DeliveredCount:      int(r.DeliveredCount),
		WatchedCount:        int(r.WatchedCount),
		DeletedWatchedCount: int(r.DeletedCount),
		FreedBytes:          r.FreedBytes,
		FillUpCount:         int(r.FillUpCount),
		SkippedCount:        int(r.SkippedCount),
	}
	w := toWindowSummary(counters)
	w.RunsCount = int(r.RunsCount)
	w.WarningsCount = int(r.WarningsCount)
	w.ErrorsCount = int(r.ErrorsCount)
	w.ProtectedKeepCount = int(r.ProtectedKeepCount)
	w.RevertedCount = int(r.RevertedCount)
	w.PacerPauseCount = int(r.PacerPauseCount)
	w.QuotaStopCount = int(r.QuotaStopCount)
	w.WatchdogCount = int(r.WatchdogCount)
	if r.DeliverySecCount > 0 {
		w.AvgSecondsPerTitle = r.DeliverySecSum / float64(r.DeliverySecCount)
	}
	return w
}

func ledgerRunToAutomateSummary(lr LedgerRun) AutomateRunSummary {
	if strings.TrimSpace(lr.MetaJSON) != "" {
		var parsed AutomateRunSummary
		if err := json.Unmarshal([]byte(lr.MetaJSON), &parsed); err == nil && parsed.RunID != "" {
			return parsed
		}
	}
	tone := "success"
	switch lr.StatusTone {
	case "warn":
		tone = "warning"
	case "err":
		tone = "error"
	}
	tsISO := ""
	if lr.FinishedAt > 0 {
		tsISO = time.UnixMilli(lr.FinishedAt).UTC().Format(time.RFC3339)
	} else if lr.StartedAt > 0 {
		tsISO = time.UnixMilli(lr.StartedAt).UTC().Format(time.RFC3339)
	}
	sumTxt := strings.TrimSpace(lr.Summary)
	if sumTxt == "" && lr.OrderedCount > 0 {
		sumTxt = fmt.Sprintf("Ordered %d movie(s)", lr.OrderedCount)
	}
	var listRes []AutomateListRunResult
	if lr.ListID > 0 || strings.TrimSpace(lr.ListName) != "" {
		listRes = []AutomateListRunResult{{
			ListID:       lr.ListID,
			ListName:     strings.TrimSpace(lr.ListName),
			OrderedCount: lr.OrderedCount,
			SkippedQuota: lr.SkippedCount,
		}}
	}
	return AutomateRunSummary{
		RunID:          lr.RunID,
		Timestamp:      tsISO,
		StartedAt:      time.UnixMilli(lr.StartedAt).UTC().Format(time.RFC3339),
		EndedAt:        tsISO,
		Trigger:        lr.Trigger,
		SonarrPaused:   !automateSonarrExecutionEnabled,
		StatusTone:     tone,
		TotalOrdered:   lr.OrderedCount,
		TotalSkipped:   lr.SkippedCount,
		DeliveredCount: lr.DeliveredCount,
		FailedCount:    lr.FailedCount,
		DeletedCount:   lr.DeletedCount,
		ListResults:    listRes,
		Notice:         sumTxt,
		Error:          lr.ErrorDetail,
	}
}

func isMaintenanceRunTrigger(trig string) bool {
	low := strings.ToLower(strings.TrimSpace(trig))
	return strings.HasPrefix(low, "watched_sweep") || strings.HasPrefix(low, "watchdog")
}

func (a *App) hydrateStateResponseFromLedger(ctx context.Context, now time.Time, resp *StateResponse) {
	if a.eventStore == nil || resp == nil {
		return
	}
	qCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	if activeOrders, err := a.eventStore.ListActiveOrdersForState(qCtx, 25); err == nil {
		resp.AutomateOrders = activeOrders
		hasAct := false
		for _, ord := range activeOrders {
			if isAutomateOrderActiveStatus(ord.Status) {
				hasAct = true
				break
			}
		}
		resp.AutomateHasActiveOrders = hasAct
	}

	if perList, movTotal, showTotal, err := a.eventStore.CountOrdersSince(qCtx, now.UTC().Add(-24*time.Hour).UnixMilli()); err == nil {
		if resp.AutomateQuotaUsed == nil {
			resp.AutomateQuotaUsed = make(map[int]int)
		}
		for lid := range resp.AutomateQuotaUsed {
			resp.AutomateQuotaUsed[lid] = perList[lid]
		}
		for lid, cnt := range perList {
			if lid > 0 {
				resp.AutomateQuotaUsed[lid] = cnt
			}
		}
		resp.AutomateGlobalMovieQuotaUsed = movTotal
		resp.AutomateGlobalShowQuotaUsed = showTotal
	}

	// Strictly filter maintenance triggers (watched_sweep, watchdog) so idle front-page status stays calm.
	if runs, err := a.eventStore.QueryRuns(qCtx, "nexus_automate", 0, 20); err == nil {
		outRuns := make([]AutomateRunSummary, 0, 5)
		for _, r := range runs {
			if isMaintenanceRunTrigger(r.Trigger) {
				continue
			}
			outRuns = append(outRuns, ledgerRunToAutomateSummary(r))
			if len(outRuns) >= 5 {
				break
			}
		}
		resp.RecentAutomateRuns = outRuns
		if len(outRuns) > 0 {
			cp := outRuns[0]
			resp.LastAutomateRun = &cp
		} else {
			resp.LastAutomateRun = nil
		}
	}

	if ntSum, err := a.eventStore.GetNexusTalkStatus(qCtx, resp.Telegram.Configured, resp.Telegram.BotUsername, resp.Telegram.TwoWayVerified); err == nil {
		resp.NexusTalkStatus = &ntSum
	}

	tiers, globalAvg, sampleCnt, _ := a.eventStore.AggregateQualityTiers(qCtx)
	if tiers == nil {
		tiers = make(map[string]*AutomateQualityTierTiming)
	}
	if listTimings, ltErr := a.eventStore.AggregateListTiming(qCtx); ltErr == nil && resp.AutomateListRuntime != nil {
		for lid, rt := range resp.AutomateListRuntime {
			if lt, ok := listTimings[lid]; ok {
				if lt.EMASecondsPerTitle > 0 {
					rt.EstimatedSecondsPerTitle = lt.EMASecondsPerTitle
				}
				rt.LastJobDurationSeconds = lt.LastJobDurationSeconds
				rt.LastJobTitles = lt.LastJobTitles
				resp.AutomateListRuntime[lid] = rt
			} else {
				rt.LastJobDurationSeconds = 0
				rt.LastJobTitles = 0
				resp.AutomateListRuntime[lid] = rt
			}
		}
	}

	winTotals, _, lastActiveMs, err := a.eventStore.AggregateStatsWindows(qCtx, "nexus_automate", now)
	if err == nil {
		winNames := []string{"24h", "7d", "30d", "365d", "all_time"}
		wins := make(map[string]AutomateStatsWindowSummary, len(winNames))
		for _, wn := range winNames {
			wins[wn] = statsRowToWindowSummary(winTotals[wn])
		}
		lastISO := ""
		if lastActiveMs > 0 {
			lastISO = time.UnixMilli(lastActiveMs).UTC().Format(time.RFC3339)
		}
		w30 := winTotals["30d"]
		showFront := w30.OrderedCount > 0 || w30.DeliveredCount > 0 || w30.WatchedCount > 0 || w30.DeletedCount > 0 || w30.FillUpCount > 0
		resp.AutomateStats = AutomateStatsOverview{
			ShowFrontCard:            showFront,
			LastActiveAt:             lastISO,
			Windows:                  wins,
			GlobalAvgSecondsPerTitle: globalAvg,
			TimingSampleCount:        sampleCnt,
			QualityTiers:             tiers,
		}
	}
}

func (a *App) buildStatisticsPayload(ctx context.Context, now time.Time, moduleParam, windowParam string, includeLegacyTalk bool) map[string]any {
	mod := strings.ToLower(strings.TrimSpace(moduleParam))
	if mod == "" {
		mod = "all"
	} else if mod != "all" {
		mod = normalizeLedgerModule(mod)
	}
	win := strings.ToLower(strings.TrimSpace(windowParam))
	switch win {
	case "24h", "48h", "7d", "30d", "365d", "all_time":
	default:
		win = "30d"
	}

	winOrder := []string{"24h", "48h", "7d", "30d", "365d", "all_time"}
	windowsOut := make(map[string]AutomateStatsWindowSummary, len(winOrder))

	a.mu.RLock()
	var memOv AutomateStatsOverview
	if a.eventStore == nil {
		memOv = a.buildAutomateStatsOverviewLocked(now)
	}
	metaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		metaMap[cl.ID] = cl
	}
	rulesSnap := make(map[int]ListSyncRule, len(a.state.Rules))
	for lid, r := range a.state.Rules {
		if r != nil {
			rulesSnap[lid] = *r
		}
	}
	tgConfigured := a.isTelegramConfiguredLocked()
	listsEst := make(map[int]float64)
	listsLastDur := make(map[int]float64)
	listsLastTitles := make(map[int]int)
	if a.eventStore == nil {
		for _, ls := range memOv.Lists {
			listsEst[ls.ListID] = ls.EstimatedSecondsPerTitle
			listsLastDur[ls.ListID] = ls.LastJobDurationSeconds
			listsLastTitles[ls.ListID] = ls.LastJobTitles
		}
	}
	a.mu.RUnlock()

	qCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	var (
		totals       map[string]StatsRow
		breakdowns   []StatsBreakdownRow
		lastActiveMs int64
		tiers        map[string]*AutomateQualityTierTiming
		globalAvg    float64
		sampleCnt    int
		recentEvents []apiEventItem
	)
	if a.eventStore != nil {
		totals, breakdowns, lastActiveMs, _ = a.eventStore.AggregateStatsWindows(qCtx, mod, now)
		if includeLegacyTalk && mod == "nexus_automate" {
			_, talkBreakdowns, _, _ := a.eventStore.AggregateStatsWindows(qCtx, "nexus_talk", now)
			breakdowns = append(breakdowns, talkBreakdowns...)
		}
		tiers, globalAvg, sampleCnt, _ = a.eventStore.AggregateQualityTiers(qCtx)
		if ltMap, ltErr := a.eventStore.AggregateListTiming(qCtx); ltErr == nil {
			for lid, lt := range ltMap {
				listsEst[lid] = lt.EMASecondsPerTitle
				listsLastDur[lid] = lt.LastJobDurationSeconds
				listsLastTitles[lid] = lt.LastJobTitles
			}
		}
		var sinceMs int64
		if startT, normW := resolveWindowStart(now, win); !startT.IsZero() && normW != "all" {
			sinceMs = startT.UnixMilli()
		}
		if evs, _, qErr := a.eventStore.QueryEvents(qCtx, EventQuery{
			Module:  mod,
			SinceMs: sinceMs,
			Limit:   25,
		}); qErr == nil {
			recentEvents = ledgerEventsToAPIItems(evs)
		}
		for _, wn := range winOrder {
			windowsOut[wn] = statsRowToWindowSummary(totals[wn])
		}
	} else {
		for _, wn := range winOrder {
			if ws, ok := memOv.Windows[wn]; ok {
				windowsOut[wn] = ws
			} else if wn == "48h" {
				windowsOut[wn] = memOv.Windows["7d"]
			}
		}
	}

	resolveListName := func(lid int) string {
		if lid == NexusTalkListID {
			return "Nexus Talk"
		}
		if r, ok := rulesSnap[lid]; ok && strings.TrimSpace(r.CustomTitle) != "" {
			return strings.TrimSpace(r.CustomTitle)
		}
		if meta, ok := metaMap[lid]; ok && strings.TrimSpace(meta.Name) != "" {
			return strings.TrimSpace(meta.Name)
		}
		return fmt.Sprintf("List #%d", lid)
	}

	var listsOut []AutomateListStatsSummary
	if a.eventStore != nil {
		seenListKeys := make(map[string]bool)
		for _, br := range breakdowns {
			winMap := make(map[string]AutomateStatsWindowSummary, len(winOrder))
			for _, wn := range winOrder {
				winMap[wn] = statsRowToWindowSummary(br.Windows[wn])
			}
			lid := br.ListID
			r, hasRule := rulesSnap[lid]
			autoID := 0
			active := false
			badge := "Inactive"
			if lid == NexusTalkListID || br.Module == "nexus_talk" {
				lid = NexusTalkListID
				active = tgConfigured || br.Windows["all_time"].OrderedCount > 0
				if tgConfigured {
					badge = "Connected"
				} else if br.Windows["all_time"].OrderedCount > 0 {
					badge = "Configured"
				}
			} else if hasRule {
				autoID = r.AutomateID
				if br.Module == "nexus_sync" {
					active = r.Enabled
				} else {
					active = r.AutomateEnabled
				}
				if active {
					badge = "Active"
				}
			}
			lastISO := ""
			if br.LastActiveMs > 0 {
				lastISO = time.UnixMilli(br.LastActiveMs).UTC().Format(time.RFC3339)
			}
			est := listsEst[lid]
			if est <= 0 {
				est = float64(ColdStartSecondsPerTitle)
			}
			listsOut = append(listsOut, AutomateListStatsSummary{
				ListID:                   lid,
				ListName:                 resolveListName(lid),
				Module:                   br.Module,
				AutomateID:               autoID,
				Active:                   active,
				BadgeLabel:               badge,
				Windows:                  winMap,
				LastActiveAt:             lastISO,
				EstimatedSecondsPerTitle: est,
				LastJobDurationSeconds:   listsLastDur[lid],
				LastJobTitles:            listsLastTitles[lid],
			})
			seenListKeys[fmt.Sprintf("%s:%d", br.Module, lid)] = true
		}
		// Ensure configured Nexus Talk and active Automate lists appear even before their first event.
		if (mod == "all" || mod == "nexus_talk") && !seenListKeys[fmt.Sprintf("nexus_talk:%d", NexusTalkListID)] && tgConfigured {
			emptyWins := make(map[string]AutomateStatsWindowSummary, len(winOrder))
			for _, wn := range winOrder {
				emptyWins[wn] = AutomateStatsWindowSummary{}
			}
			listsOut = append(listsOut, AutomateListStatsSummary{
				ListID:     NexusTalkListID,
				ListName:   "Nexus Talk",
				Module:     "nexus_talk",
				Active:     true,
				BadgeLabel: "Connected",
				Windows:    emptyWins,
			})
		}
	} else {
		listsOut = make([]AutomateListStatsSummary, 0, len(memOv.Lists))
		for _, ls := range memOv.Lists {
			cp := ls
			if cp.ListID == NexusTalkListID {
				cp.Module = "nexus_talk"
				if tgConfigured {
					cp.Active = true
					cp.BadgeLabel = "Connected"
				}
			} else {
				cp.Module = "nexus_automate"
				if cp.Active {
					cp.BadgeLabel = "Active"
				} else {
					cp.BadgeLabel = "Inactive"
				}
			}
			if _, ok48 := cp.Windows["48h"]; !ok48 {
				cp.Windows["48h"] = cp.Windows["7d"]
			}
			listsOut = append(listsOut, cp)
		}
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

	if a.eventStore == nil {
		if len(tiers) == 0 {
			tiers = memOv.QualityTiers
		}
		if globalAvg <= 0 {
			globalAvg = memOv.GlobalAvgSecondsPerTitle
		}
		if sampleCnt == 0 {
			sampleCnt = memOv.TimingSampleCount
		}
	}
	if tiers == nil {
		tiers = make(map[string]*AutomateQualityTierTiming)
	}

	lastActiveISO := ""
	if a.eventStore == nil {
		lastActiveISO = memOv.LastActiveAt
	}
	if lastActiveMs > 0 {
		lastActiveISO = time.UnixMilli(lastActiveMs).UTC().Format(time.RFC3339)
	}
	w30 := windowsOut["30d"]
	showFront := w30.OrderedCount > 0 || w30.DeliveredCount > 0 || w30.RunsCount > 0 || (a.eventStore == nil && memOv.ShowFrontCard)

	if recentEvents == nil {
		recentEvents = []apiEventItem{}
	}

	return map[string]any{
		"ok":                           true,
		"module":                       mod,
		"window":                       win,
		"show_front_card":              showFront,
		"last_active_at":               lastActiveISO,
		"windows":                      windowsOut,
		"lists":                        listsOut,
		"global_avg_seconds_per_title": globalAvg,
		"timing_sample_count":          sampleCnt,
		"quality_tiers":                tiers,
		"recent_events":                recentEvents,
	}
}

func (a *App) registerLedgerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if ref := strings.TrimSpace(q.Get("refresh")); ref == "1" || strings.EqualFold(ref, "true") {
			a.maybeReconcileManagedTagsOnDemand(r.Context())
		}
		mod := strings.TrimSpace(q.Get("module"))
		cats := expandEventCategoryBuckets(q.Get("category"))
		var listIDPtr *int
		if lidStr := strings.TrimSpace(q.Get("list_id")); lidStr != "" {
			if n, err := strconv.Atoi(lidStr); err == nil {
				listIDPtr = &n
			}
		}
		var sinceMs int64
		if startT, normW := resolveWindowStart(a.nowUTC(), q.Get("window")); !startT.IsZero() && normW != "all" {
			sinceMs = startT.UnixMilli()
		}
		limit := 50
		if lStr := strings.TrimSpace(q.Get("limit")); lStr != "" {
			if n, err := strconv.Atoi(lStr); err == nil && n > 0 {
				if n > 200 {
					n = 200
				}
				limit = n
			}
		}
		offset := 0
		if oStr := strings.TrimSpace(q.Get("offset")); oStr != "" {
			if n, err := strconv.Atoi(oStr); err == nil && n >= 0 {
				offset = n
			}
		}

		if a.eventStore == nil {
			writeJSONWithGzip(w, r, map[string]any{
				"ok":     true,
				"total":  0,
				"limit":  limit,
				"offset": offset,
				"items":  []apiEventItem{},
			})
			return
		}
		evs, total, err := a.eventStore.QueryEvents(r.Context(), EventQuery{
			Module:     mod,
			Categories: cats,
			ListID:     listIDPtr,
			SinceMs:    sinceMs,
			Search:     strings.TrimSpace(q.Get("q")),
			Limit:      limit,
			Offset:     offset,
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		writeJSONWithGzip(w, r, map[string]any{
			"ok":     true,
			"total":  total,
			"limit":  limit,
			"offset": offset,
			"items":  ledgerEventsToAPIItems(evs),
		})
	})

	mux.HandleFunc("GET /api/statistics", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if ref := strings.TrimSpace(q.Get("refresh")); ref == "1" || strings.EqualFold(ref, "true") {
			a.maybeReconcileManagedTagsOnDemand(r.Context())
		}
		mod := strings.TrimSpace(q.Get("module"))
		if mod == "" {
			mod = "all"
		}
		win := strings.TrimSpace(q.Get("window"))
		if win == "" {
			win = "30d"
		}
		payload := a.buildStatisticsPayload(r.Context(), a.nowUTC(), mod, win, false)
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		writeJSONWithGzip(w, r, payload)
	})
	mux.HandleFunc("GET /api/automate/statistics", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if ref := strings.TrimSpace(q.Get("refresh")); ref == "1" || strings.EqualFold(ref, "true") {
			a.maybeReconcileManagedTagsOnDemand(r.Context())
		}
		mod := strings.TrimSpace(q.Get("module"))
		includeTalk := mod == ""
		if mod == "" {
			mod = "nexus_automate"
		}
		win := strings.TrimSpace(q.Get("window"))
		if win == "" {
			win = "30d"
		}
		payload := a.buildStatisticsPayload(r.Context(), a.nowUTC(), mod, win, includeTalk)
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		writeJSONWithGzip(w, r, payload)
	})

	mux.HandleFunc("GET /api/audit-log", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		now := a.nowUTC()
		win := strings.ToLower(strings.TrimSpace(q.Get("window")))
		if win != "48h" {
			win = "24h"
		}
		winDur := 24 * time.Hour
		if win == "48h" {
			winDur = 48 * time.Hour
		}
		sinceMs := now.Add(-winDur).UnixMilli()

		mod := strings.ToLower(strings.TrimSpace(q.Get("module")))
		if mod == "" || mod == "all" {
			mod = "all"
		} else {
			mod = normalizeLedgerModule(mod)
		}
		format := strings.ToLower(strings.TrimSpace(q.Get("format")))
		if format != "json" {
			format = "txt"
		}

		var runs []LedgerRun
		var events []LedgerEvent
		var autoActive, talkActive int
		var tiers map[string]*AutomateQualityTierTiming
		var (
			kpiOrdered, kpiDelivered, kpiWatched, kpiDeleted, kpiKept, kpiWarnings, kpiErrors int
			kpiFreed                                                                          int64
			flaggedLines                                                                      []string
		)
		if a.eventStore != nil {
			runs, _ = a.eventStore.QueryRuns(r.Context(), mod, sinceMs, 200)
			events, _, _ = a.eventStore.QueryEvents(r.Context(), EventQuery{
				Module:  mod,
				SinceMs: sinceMs,
				Limit:   200,
			})
			autoActive, talkActive, _ = a.eventStore.CountActiveOrdersByOwner(r.Context())
			tiers, _, _, _ = a.eventStore.AggregateQualityTiers(r.Context())
			if winStats, _, _, sErr := a.eventStore.AggregateStatsWindows(r.Context(), mod, now); sErr == nil {
				kpiFreed = winStats[win].FreedBytes
			}
		}
		for _, ev := range events {
			if ev.Severity == "warn" {
				kpiWarnings++
				flaggedLines = append(flaggedLines, fmt.Sprintf("[WARN] [%s] %s: %s", ev.Module, ev.Category, ev.Summary))
			} else if ev.Severity == "error" {
				kpiErrors++
				flaggedLines = append(flaggedLines, fmt.Sprintf("[ERROR] [%s] %s: %s", ev.Module, ev.Category, ev.Summary))
			}
			switch ev.Category {
			case "ordered", "replaced":
				kpiOrdered++
			case "delivered":
				kpiDelivered++
			case "watched_marked":
				kpiWatched++
			case "deleted", "expired":
				kpiDeleted++
			case "keep", "keep_protected":
				kpiKept++
			}
		}
		for _, rn := range runs {
			if rn.Status == "interrupted" || rn.Status == "failed" {
				flaggedLines = append(flaggedLines, fmt.Sprintf("[RUN %s] [%s] %s", strings.ToUpper(rn.Status), rn.Module, rn.Summary))
			}
		}

		secrets := a.activeSecrets()
		filename := fmt.Sprintf("nexus-audit-%s-%s-%s.%s", mod, win, now.UTC().Format("20060102-1504"), format)
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))

		if format == "json" {
			apiItems := ledgerEventsToAPIItems(events)
			for i := range apiItems {
				apiItems[i].Summary = maskSecretsWithKnown(apiItems[i].Summary, secrets)
			}
			raw, err := json.MarshalIndent(map[string]any{
				"ok":           true,
				"version":      a.effectivePluginVersion(),
				"generated_at": now.UTC().Format(time.RFC3339),
				"window":       win,
				"module":       mod,
				"active_orders": map[string]int{
					AutomateTagLabel:  autoActive,
					NexusTalkTagLabel: talkActive,
				},
				"kpis": map[string]any{
					"runs":      len(runs),
					"ordered":   kpiOrdered,
					"delivered": kpiDelivered,
					"watched":   kpiWatched,
					"deleted":   kpiDeleted,
					"kept":      kpiKept,
					"warnings":  kpiWarnings,
					"errors":    kpiErrors,
					"freed":     kpiFreed,
				},
				"quality_tiers": tiers,
				"runs":          runs,
				"events":        apiItems,
			}, "", "  ")
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write([]byte(maskSecretsWithKnown(string(raw), secrets) + "\n"))
			return
		}

		// Plain-text operational audit report (chronological ascending after header).
		var b strings.Builder
		b.WriteString("================================================================================\n")
		b.WriteString("NEXUS OPERATIONAL AUDIT REPORT (SQLITE LEDGER)\n")
		b.WriteString("================================================================================\n")
		b.WriteString(fmt.Sprintf("Version      : %s\n", a.effectivePluginVersion()))
		b.WriteString(fmt.Sprintf("Window       : %s (since %s UTC)\n", win, time.UnixMilli(sinceMs).UTC().Format("2006-01-02 15:04:05")))
		b.WriteString(fmt.Sprintf("Module Scope : %s\n", mod))
		b.WriteString(fmt.Sprintf("Generated At : %s UTC\n", now.UTC().Format("2006-01-02 15:04:05")))
		b.WriteString(fmt.Sprintf("Active Orders: nexus-automate=%d, nexus-talk=%d\n", autoActive, talkActive))
		b.WriteString(fmt.Sprintf("Window KPIs  : runs=%d ordered=%d delivered=%d watched=%d deleted=%d kept=%d warnings=%d errors=%d\n",
			len(runs), kpiOrdered, kpiDelivered, kpiWatched, kpiDeleted, kpiKept, kpiWarnings, kpiErrors))
		if len(tiers) > 0 {
			var tierParts []string
			tierNames := make([]string, 0, len(tiers))
			for k := range tiers {
				tierNames = append(tierNames, k)
			}
			sort.Strings(tierNames)
			for _, tk := range tierNames {
				if tv := tiers[tk]; tv != nil && tv.SampleCount > 0 {
					tierParts = append(tierParts, fmt.Sprintf("%s=%s (n=%d)", tk, formatCompactDurationSeconds(tv.EMASecondsPerTitle), tv.SampleCount))
				}
			}
			if len(tierParts) > 0 {
				b.WriteString("Delivery Avg : " + strings.Join(tierParts, ", ") + "\n")
			}
		}
		if len(flaggedLines) > 0 {
			b.WriteString("Flagged      :\n")
			for i, fl := range flaggedLines {
				if i >= 10 {
					b.WriteString(fmt.Sprintf("  ... +%d more warning/error item(s)\n", len(flaggedLines)-10))
					break
				}
				b.WriteString("  - " + maskSecretsWithKnown(fl, secrets) + "\n")
			}
		} else {
			b.WriteString("Flagged      : None (0 warnings/errors in window)\n")
		}
		b.WriteString("================================================================================\n\n")

		if len(runs) > 0 {
			b.WriteString("--- EXECUTION RUNS ---\n")
			for i := len(runs) - 1; i >= 0; i-- {
				rn := runs[i]
				ts := time.UnixMilli(rn.StartedAt).UTC().Format("2006-01-02 15:04:05")
				b.WriteString(fmt.Sprintf("[%s] [%-14s] [%-10s] trigger=%-14s lists=%d ordered=%d del=%d dur=%dms | %s\n",
					ts, formatAuditLogModuleLabel(rn.Module), strings.ToUpper(rn.Status), rn.Trigger, rn.TotalLists, rn.OrderedCount, rn.DeletedCount, rn.DurationMs, maskSecretsWithKnown(rn.Summary, secrets)))
			}
			b.WriteString("\n")
		}

		b.WriteString("--- OPERATIONAL EVENTS (CHRONOLOGICAL) ---\n")
		if len(events) == 0 {
			b.WriteString("(no events recorded in this window)\n")
		} else {
			for i := len(events) - 1; i >= 0; i-- {
				ev := events[i]
				ts := time.UnixMilli(ev.TimestampMs).UTC().Format("2006-01-02 15:04:05")
				target := ev.Title
				if target != "" && ev.Year > 0 {
					target = fmt.Sprintf("%s (%d)", target, ev.Year)
				}
				listPart := ""
				if ev.ListName != "" {
					listPart = " [" + ev.ListName + "]"
				}
				titlePart := ""
				if target != "" {
					titlePart = " " + target + " -"
				}
				b.WriteString(fmt.Sprintf("[%s] [%-14s] [%-5s] [%-14s]%s%s %s\n",
					ts, formatAuditLogModuleLabel(ev.Module), strings.ToUpper(ev.Severity), strings.ToUpper(ev.Category),
					maskSecretsWithKnown(listPart, secrets), maskSecretsWithKnown(titlePart, secrets), maskSecretsWithKnown(ev.Summary, secrets)))
			}
		}

		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(b.String()))
	})
}

func formatAuditLogModuleLabel(mod string) string {
	upper := strings.ToUpper(strings.TrimSpace(mod))
	if upper == "NEXUS_SYNC" {
		return "NEXUS_LIST"
	}
	return upper
}
