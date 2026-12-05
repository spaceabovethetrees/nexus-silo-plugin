package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// --- Deterministic Telegram Commands (30% Creative Autonomy) ---

func (a *App) handleTelegramStatusCommand(ctx context.Context, chatID int64) {
	a.mu.RLock()
	now := a.nowUTCLocked()
	radarrOn := a.state.Radarr.Enabled && NormalizeArrURL(a.state.Radarr.URL) != ""
	activeLists := 0
	for id, r := range a.state.Rules {
		if id != NexusTalkListID && r != nil && r.Enabled {
			activeLists++
		}
	}
	activeOrders := 0
	for _, o := range a.state.AutomateOrders {
		if isAutomateOrderActiveStatus(o.Status) {
			activeOrders++
		}
	}
	qUsed := a.countGlobalRecentAutomateOrdersLocked("movie", now)
	qCap := normalizeGlobalDailyLimit(a.state.Radarr.GlobalDailyMovieLimit)
	quietOn, quietUntil := a.getQuietHoursStatusLocked(now)
	tzLoc := resolveDateTimeLocation(a.effectiveTimezoneLocked())
	ntItems := len(a.state.NexusTalk.Items)
	presets := len(a.state.NexusTalk.Presets)
	a.mu.RUnlock()

	radarrState := "Disabled"
	if radarrOn {
		radarrState = "Connected"
	}
	quietStr := "Off"
	if quietOn {
		quietLabel := quietUntil
		if parsedQ, ok := parseFlexTime(quietUntil); ok {
			quietLabel = parsedQ.In(tzLoc).Format("15:04")
		}
		quietStr = "Active until " + quietLabel
	}
	msg := fmt.Sprintf(
		"⚡ <b>Nexus Status (v%s)</b>\n• Synced lists: <b>%d</b>\n• Radarr: <b>%s</b>\n• Active downloads: <b>%d</b>\n• 24h Automate quota: <b>%d / %d</b>\n• Quiet Hours: <b>%s</b>\n• Nexus Talk titles: <b>%d</b> (%d presets)",
		escapeTelegramHTML(a.effectivePluginVersion()),
		activeLists, radarrState, activeOrders, qUsed, qCap, escapeTelegramHTML(quietStr), ntItems, presets,
	)
	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, msg, false, false, nil)
}

func (a *App) handleTelegramListsCommand(ctx context.Context, chatID int64) {
	a.mu.RLock()
	metaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		metaMap[cl.ID] = cl
	}
	var lines []string
	for id, r := range a.state.Rules {
		if r == nil || !r.Enabled || id == NexusTalkListID {
			continue
		}
		name, _, _ := resolveAutomateRuleTitle(r, metaMap)
		autoTag := ""
		if r.AutomateEnabled {
			autoTag = fmt.Sprintf(" · ⚡ #%d", r.AutomateID)
		}
		lines = append(lines, fmt.Sprintf("• <b>%s</b> — %d/%d in Silo%s", escapeTelegramHTML(name), r.LastMatchedCount, r.LastTotalCount, autoTag))
	}
	a.mu.RUnlock()
	sort.Strings(lines)
	if len(lines) == 0 {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, "No active synced MDBList collections yet.", false, false, nil)
		return
	}
	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, "📚 <b>Active Collections</b>\n"+strings.Join(lines, "\n"), false, false, nil)
}

func (a *App) handleTelegramJobsCommand(ctx context.Context, chatID int64) {
	a.mu.RLock()
	now := a.nowUTCLocked()
	tzLoc := resolveDateTimeLocation(a.effectiveTimezoneLocked())
	var activeLines []string
	for _, o := range a.state.AutomateOrders {
		if !isAutomateOrderActiveStatus(o.Status) {
			continue
		}
		activeLines = append(activeLines, fmt.Sprintf("• <b>%s</b> — %s (%.0f%%)", escapeTelegramHTML(formatMovieTitleYear(o.Title, o.Year)), escapeTelegramHTML(o.Status), o.ProgressPct))
	}
	forecast := a.buildAutomate48hForecastLocked(now)
	a.mu.RUnlock()

	var parts []string
	if len(activeLines) > 0 {
		parts = append(parts, "⏳ <b>Active Orders</b>\n"+strings.Join(activeLines, "\n"))
	} else {
		parts = append(parts, "⏳ <b>Active Orders</b>\nNone running right now.")
	}
	if forecast.NextJob != nil {
		when := forecast.NextJob.ScheduledAt
		if ts, ok := parseFlexTime(forecast.NextJob.ScheduledAt); ok {
			localTS := ts.In(tzLoc)
			nowLocal := now.In(tzLoc)
			todayDay := nowLocal.Format("2006-01-02")
			tomorrowDay := nowLocal.AddDate(0, 0, 1).Format("2006-01-02")
			tsDay := localTS.Format("2006-01-02")
			switch tsDay {
			case todayDay:
				when = "Today " + localTS.Format("15:04")
			case tomorrowDay:
				when = "Tomorrow " + localTS.Format("15:04")
			default:
				when = localTS.Format("Mon 15:04")
			}
		}
		parts = append(parts, fmt.Sprintf("\n🗓 <b>Next Scheduled Job</b>\n• #%d <b>%s</b> (%s, ~%d orders)", forecast.NextJob.AutomateID, escapeTelegramHTML(forecast.NextJob.ListName), escapeTelegramHTML(when), forecast.NextJob.EstimatedDownloads))
	}
	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, strings.Join(parts, "\n"), false, false, nil)
}

func (a *App) handleTelegramRecentCommand(ctx context.Context, chatID int64) {
	a.mu.RLock()
	var completed []AutomateOrderRecord
	for _, o := range a.state.AutomateOrders {
		if isAutomateOrderCompleteStatus(o.Status) {
			completed = append(completed, o)
		}
	}
	a.mu.RUnlock()

	sort.Slice(completed, func(i, j int) bool {
		return completed[i].DeliveredAt > completed[j].DeliveredAt
	})
	if len(completed) > 8 {
		completed = completed[:8]
	}
	if len(completed) == 0 {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, "No completed deliveries recorded yet.", false, false, nil)
		return
	}
	var lines []string
	for _, o := range completed {
		src := "Automate"
		if o.NexusTalkRequest {
			src = "Nexus Talk"
		}
		q := o.QualityName
		if q != "" {
			q = " · " + escapeTelegramHTML(q)
		}
		lines = append(lines, fmt.Sprintf("• ✅ <b>%s</b> (%s%s)", escapeTelegramHTML(formatMovieTitleYear(o.Title, o.Year)), src, q))
	}
	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, "🍿 <b>Recent Deliveries</b>\n"+strings.Join(lines, "\n"), false, false, nil)
}

func (a *App) handleTelegramQueueCommand(ctx context.Context, chatID int64) {
	a.mu.RLock()
	radarrCfg := a.state.Radarr
	sabCfg := a.state.SABnzbd
	now := a.nowUTCLocked()
	tzLoc := resolveDateTimeLocation(a.effectiveTimezoneLocked())
	nexusOrdersByMovieID := make(map[int]AutomateOrderRecord)
	for _, o := range a.state.AutomateOrders {
		if o.RadarrMovieID > 0 && isAutomateOrderActiveStatus(o.Status) {
			nexusOrdersByMovieID[o.RadarrMovieID] = o
		}
	}
	a.mu.RUnlock()

	if !radarrCfg.Enabled || NormalizeArrURL(radarrCfg.URL) == "" {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_radarr_disabled"), false, false, nil)
		return
	}
	trace := a.StartRunTrace("NEXUS_TALK", "telegram_queue")
	qItems, err := a.fetchRadarrQueue(ctx, trace, radarrCfg)
	trace.Finish("Fetched Radarr queue", err)
	if err != nil {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, "⚠️ Could not read Radarr queue: "+escapeTelegramHTML(err.Error()), false, false, nil)
		return
	}

	sabByNzo := make(map[string]SABnzbdQueueSlot)
	if sabCfg.Enabled && NormalizeSABnzbdURL(sabCfg.URL) != "" && strings.TrimSpace(sabCfg.APIKey) != "" {
		if sabSlots, _, sabErr := a.FetchSABnzbdQueueAndHistory(ctx, sabCfg); sabErr == nil {
			for _, slot := range sabSlots {
				if key := strings.ToLower(strings.TrimSpace(slot.NzoID)); key != "" {
					sabByNzo[key] = slot
				}
			}
		}
	}

	// 100% Nexus-exclusive: only show queue items belonging to Nexus-managed orders.
	var lines []string
	var forceRows [][]TelegramInlineButton
	for _, qi := range qItems {
		ord, ok := nexusOrdersByMovieID[qi.MovieID]
		if !ok {
			continue
		}
		displayTitle := formatMovieTitleYear(ord.Title, ord.Year)
		if displayTitle == "" {
			displayTitle = strings.TrimSpace(qi.Title)
		}
		qBadge := ""
		if qi.Quality != nil && strings.TrimSpace(qi.Quality.Quality.Name) != "" {
			qBadge = " [" + escapeTelegramHTML(strings.TrimSpace(qi.Quality.Quality.Name)) + "]"
		} else if strings.TrimSpace(ord.QualityName) != "" {
			qBadge = " [" + escapeTelegramHTML(strings.TrimSpace(ord.QualityName)) + "]"
		}
		pct := 0.0
		if qi.Size > 0 {
			pct = 100.0 * (qi.Size - qi.SizeLeft) / qi.Size
		}

		nzoID := strings.TrimSpace(qi.DownloadID)
		if nzoID == "" {
			nzoID = strings.TrimSpace(ord.DownloadID)
		}
		slot, hasSlot := sabByNzo[strings.ToLower(nzoID)]

		posTag := ""
		prioTag := ""
		stageIcon := "⬇️"
		prioName := strings.TrimSpace(ord.SABnzbdPriority)
		if hasSlot {
			if slot.QueuePos > 0 {
				posTag = fmt.Sprintf("#%d ", slot.QueuePos)
			}
			if strings.TrimSpace(slot.Priority) != "" {
				prioName = strings.TrimSpace(slot.Priority)
			}
			if pct == 0 && slot.Percentage > 0 {
				pct = slot.Percentage
			}
			stLow := strings.ToLower(strings.TrimSpace(slot.Status))
			if stLow == "queued" {
				stageIcon = "🕒"
			} else if stLow == "paused" {
				stageIcon = "⏸️"
			} else if stLow == "extracting" || stLow == "repairing" || stLow == "verifying" || stLow == "moving" {
				stageIcon = "⚙️"
			}
		}
		if prioName == "" {
			if ord.OwnerTag == NexusTalkTagLabel || ord.NexusTalkRequest {
				prioName = "Normal"
			} else {
				prioName = "Low"
			}
		}
		if strings.EqualFold(prioName, "Force") {
			prioTag = " · ⚡ <b>Force</b>"
		} else {
			prioTag = fmt.Sprintf(" · <i>%s</i>", escapeTelegramHTML(prioName))
		}

		tl := ""
		etaRaw := strings.TrimSpace(qi.TimeLeft)
		if etaRaw == "" && hasSlot {
			etaRaw = strings.TrimSpace(slot.TimeLeft)
		}
		if dlStart, okDL := parseFlexTime(ord.NexusTalkDownloadStartedAt); okDL {
			if etaClock, okETA := ComputeOrderDeliveryETALocal(now, dlStart, pct, etaRaw, tzLoc); okETA {
				tl = " · ETA " + escapeTelegramHTML(etaClock)
			}
		} else if etaRaw != "" {
			tl = " · ETA " + escapeTelegramHTML(etaRaw)
		}

		lines = append(lines, fmt.Sprintf("• %s %s<b>%s</b>%s%s — %.0f%%%s", stageIcon, posTag, escapeTelegramHTML(displayTitle), qBadge, prioTag, pct, tl))
		if nzoID != "" && !strings.EqualFold(prioName, "Force") {
			shortTitle := ord.Title
			if len([]rune(shortTitle)) > 22 {
				shortTitle = string([]rune(shortTitle)[:21]) + "…"
			}
			if shortTitle == "" {
				shortTitle = "Download"
			}
			forceRows = append(forceRows, []TelegramInlineButton{
				{Text: "⚡ Force " + shortTitle, CallbackData: "nt:force:" + nzoID},
			})
		}
	}
	if len(lines) == 0 {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, "📥 No active Nexus downloads in queue.", false, false, nil)
		return
	}
	var markup *TelegramInlineKeyboardMarkup
	if len(forceRows) > 0 {
		markup = &TelegramInlineKeyboardMarkup{InlineKeyboard: forceRows}
	}
	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, "📥 <b>Nexus Download Queue</b>\n"+strings.Join(lines, "\n"), false, false, markup)
}

func (a *App) handleTelegramPresetsCommand(ctx context.Context, chatID int64) {
	a.mu.RLock()
	presets := append([]NexusTalkPreset(nil), a.state.NexusTalk.Presets...)
	defID := a.state.NexusTalk.DefaultPresetID
	a.mu.RUnlock()
	if len(presets) == 0 {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, "🎛 No custom presets configured yet — using Radarr defaults for <code>/express</code>.", false, false, nil)
		return
	}
	var lines []string
	for i, p := range presets {
		defBadge := ""
		if p.ID == defID {
			defBadge = " ⭐ <i>(/express default)</i>"
		}
		pName := strings.TrimSpace(p.Name)
		profName := strings.TrimSpace(p.RadarrProfileName)
		if profName == "" || strings.EqualFold(pName, profName) {
			lines = append(lines, fmt.Sprintf("%d. <b>%s</b>%s", i+1, escapeTelegramHTML(pName), defBadge))
		} else {
			lines = append(lines, fmt.Sprintf("%d. <b>%s</b> — %s%s", i+1, escapeTelegramHTML(pName), escapeTelegramHTML(profName), defBadge))
		}
	}
	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, "🎛 <b>Download Presets</b>\n"+strings.Join(lines, "\n"), false, false, nil)
}

func (a *App) handleTelegramInteractiveRunMenu(ctx context.Context, chatID int64) {
	a.mu.RLock()
	now := a.nowUTCLocked()
	tzLoc := resolveDateTimeLocation(a.effectiveTimezoneLocked())
	quietOn, quietUntil := a.getQuietHoursStatusLocked(now)
	metaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		metaMap[cl.ID] = cl
	}
	type runChoice struct {
		listID     int
		automateID int
		priority   int
		title      string
	}
	var choices []runChoice
	for lid, r := range a.state.Rules {
		if r == nil || !r.AutomateEnabled || lid == NexusTalkListID {
			continue
		}
		title, _, _ := resolveAutomateRuleTitle(r, metaMap)
		choices = append(choices, runChoice{
			listID:     lid,
			automateID: r.AutomateID,
			priority:   normalizeAutomatePriority(r.AutomatePriority),
			title:      title,
		})
	}
	a.mu.RUnlock()

	if len(choices) == 0 {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "run_no_lists"), false, false, nil)
		return
	}
	sort.Slice(choices, func(i, j int) bool {
		if choices[i].priority != choices[j].priority {
			return choices[i].priority > choices[j].priority
		}
		return choices[i].automateID < choices[j].automateID
	})

	rows := make([][]TelegramInlineButton, 0, len(choices)+1)
	for _, ch := range choices {
		idTag := ch.automateID
		if idTag <= 0 {
			idTag = ch.listID
		}
		label := fmt.Sprintf("#%d %s", idTag, ch.title)
		rows = append(rows, []TelegramInlineButton{
			{Text: label, CallbackData: fmt.Sprintf("nt:run:%d", ch.listID)},
		})
	}
	rows = append(rows, []TelegramInlineButton{
		{Text: "⚡ Run All Active Lists", CallbackData: "nt:run:all"},
	})
	rows = append(rows, []TelegramInlineButton{
		{Text: nexusTalkText("en", "btn_cancel"), CallbackData: "nt:prompt_cancel:run"},
	})

	header := nexusTalkText("en", "run_choose_list")
	if quietOn {
		untilStr := quietUntil
		if parsedQ, ok := parseFlexTime(quietUntil); ok {
			untilStr = parsedQ.In(tzLoc).Format("15:04")
		}
		header = nexusTalkText("en", "run_choose_list_quiet", escapeTelegramHTML(untilStr))
	}
	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, header, false, false, &TelegramInlineKeyboardMarkup{InlineKeyboard: rows})
}

func (a *App) handleTelegramRunAllCommand(ctx context.Context, chatID int64) {
	a.mu.RLock()
	type listEntry struct {
		id       int
		priority int
	}
	var active []listEntry
	for lid, r := range a.state.Rules {
		if r != nil && r.AutomateEnabled && lid != NexusTalkListID {
			active = append(active, listEntry{id: lid, priority: normalizeAutomatePriority(r.AutomatePriority)})
		}
	}
	a.mu.RUnlock()
	if len(active) == 0 {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "run_no_lists"), false, false, nil)
		return
	}
	sort.Slice(active, func(i, j int) bool {
		if active[i].priority != active[j].priority {
			return active[i].priority > active[j].priority
		}
		return active[i].id < active[j].id
	})
	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, fmt.Sprintf("⚡ Triggering Automate pass across <b>%d</b> active list(s)…", len(active)), true, false, nil)
	if a.eventStore != nil {
		a.eventStore.RecordEvent(LedgerEvent{
			Module:      "nexus_talk",
			Provider:    "telegram",
			MediaType:   "mixed",
			Category:    "command",
			Severity:    "info",
			ListID:      NexusTalkListID,
			ListName:    "Nexus Talk",
			Summary:     fmt.Sprintf("Telegram /run all triggered (%d list(s))", len(active)),
			TimestampMs: time.Now().UTC().UnixMilli(),
		})
	}
	go func() {
		runCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		totalOrdered := 0
		ranCount := 0
		var lastErr error
		cycleID := "tg-" + newNexusTalkShortID("all")
		for _, entry := range active {
			res, err := a.runAutomateSingleList(runCtx, entry.id, "telegram", cycleID, 0, 1, 0)
			if err != nil {
				lastErr = err
				continue
			}
			ranCount++
			totalOrdered += res.OrderedCount
		}
		if ranCount == 0 && lastErr != nil {
			_, _ = a.sendTelegramToChatOrAll(context.Background(), chatID, fmt.Sprintf("⚠️ Automate pass failed: %s", escapeTelegramHTML(lastErr.Error())), false, false, nil)
			return
		}
		_, _ = a.sendTelegramToChatOrAll(context.Background(), chatID, fmt.Sprintf("✅ Finished Run All: ordered <b>%d</b> title(s) across <b>%d</b> list(s).", totalOrdered, ranCount), true, false, nil)
	}()
}

func (a *App) handleTelegramRunListCommand(ctx context.Context, chatID int64, targetID int) {
	if targetID == 0 {
		return
	}
	a.mu.RLock()
	var matchedListID int
	var matchedName string
	metaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		metaMap[cl.ID] = cl
	}
	for lid, r := range a.state.Rules {
		if r == nil || !r.AutomateEnabled {
			continue
		}
		if r.AutomateID == targetID || lid == targetID {
			matchedListID = lid
			matchedName, _, _ = resolveAutomateRuleTitle(r, metaMap)
			break
		}
	}
	a.mu.RUnlock()

	if matchedListID == 0 {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, fmt.Sprintf("⚠️ No active Automate list found matching #%d.", targetID), false, false, nil)
		return
	}
	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, fmt.Sprintf("⚡ Triggering Automate pass for <b>%s</b>…", escapeTelegramHTML(matchedName)), true, false, nil)
	if a.eventStore != nil {
		a.eventStore.RecordEvent(LedgerEvent{
			Module:      "nexus_talk",
			Provider:    "telegram",
			MediaType:   "mixed",
			Category:    "command",
			Severity:    "info",
			ListID:      matchedListID,
			ListName:    matchedName,
			Summary:     fmt.Sprintf("Telegram /run #%d (%s) triggered", matchedListID, matchedName),
			TimestampMs: time.Now().UTC().UnixMilli(),
		})
	}
	go func() {
		runCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		res, err := a.runAutomateSingleList(runCtx, matchedListID, "telegram", "tg-"+newNexusTalkShortID("run"), 0, 1, 0)
		if err != nil {
			_, _ = a.sendTelegramToChatOrAll(context.Background(), chatID, fmt.Sprintf("⚠️ Automate pass for <b>%s</b> failed: %s", escapeTelegramHTML(matchedName), escapeTelegramHTML(err.Error())), false, false, nil)
			return
		}
		_, _ = a.sendTelegramToChatOrAll(context.Background(), chatID, fmt.Sprintf("✅ Finished <b>%s</b>: ordered %d title(s).", escapeTelegramHTML(matchedName), res.OrderedCount), true, false, nil)
	}()
}

// maybeSendTelegramDailySummary sends a crisp morning summary once per local day when enabled.
