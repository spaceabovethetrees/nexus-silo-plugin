package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

func (a *App) maybeSendTelegramDailySummary(ctx context.Context) {
	a.mu.RLock()
	token := strings.TrimSpace(a.state.Telegram.BotToken)
	enabled := a.state.NexusTalk.Notifications.NotifyDailySummary != nil && *a.state.NexusTalk.Notifications.NotifyDailySummary
	hasChats := len(a.state.Telegram.AuthorizedChats) > 0
	tzLoc := resolveDateTimeLocation(a.effectiveTimezoneLocked())
	now := a.nowUTCLocked()
	localNow := now.In(tzLoc)
	todayKey := localNow.Format("2006-01-02")
	lastSent := a.state.NexusTalk.LastDailySummaryDate
	quietBlocked := a.shouldSuppressProactiveTelegramLocked(now)
	a.mu.RUnlock()

	if token == "" || !enabled || !hasChats || quietBlocked || localNow.Hour() < 8 || lastSent == todayKey {
		return
	}

	a.mu.Lock()
	if a.state.NexusTalk.LastDailySummaryDate == todayKey {
		a.mu.Unlock()
		return
	}
	a.state.NexusTalk.LastDailySummaryDate = todayKey
	win := a.buildAutomateStatsOverviewLocked(now).Windows["24h"]
	ntCount := len(a.state.NexusTalk.Items)
	_ = a.saveStateLocked()
	a.mu.Unlock()

	summary := fmt.Sprintf("• Delivered (24h): <b>%d</b>\n• Watched cleaned (24h): <b>%d</b>\n• Nexus Talk collection: <b>%d</b> titles",
		win.DeliveredCount, win.DeletedWatchedCount, ntCount)
	_, _ = a.sendTelegramToChatOrAll(ctx, 0, nexusTalkText("en", "notify_daily_summary", summary), false, true, nil)
}

// --- Pinned "Nexus Talk" Silo Collection Sync ---

func (a *App) syncNexusTalkCollection(ctx context.Context, trace *RunTrace, dryRun bool, catalog []siloCatalogItem, byMgmtKey map[string]string) {
	a.mu.RLock()
	rulePtr := a.state.Rules[NexusTalkListID]
	if rulePtr == nil {
		if !a.isTelegramConfiguredLocked() && len(a.state.NexusTalk.Items) == 0 {
			a.mu.RUnlock()
			return
		}
		a.mu.RUnlock()
		a.mu.Lock()
		a.ensureNexusTalkRuleLocked()
		rulePtr = a.state.Rules[NexusTalkListID]
		a.mu.Unlock()
		a.mu.RLock()
	}
	rule := *rulePtr
	items := append([]NexusTalkItem(nil), a.state.NexusTalk.Items...)
	a.mu.RUnlock()

	// Newest-first ordering by RequestedAt descending.
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].RequestedAt > items[j].RequestedAt
	})

	allowedLibs := make(map[string]bool)
	for _, lid := range rule.LibraryIDs {
		allowedLibs[lid] = true
	}
	tmdbMovie := make(map[int]string)
	imdbMovie := make(map[string]string)
	titleYearMovie := make(map[string]string)
	for _, ci := range catalog {
		if ci.Type != "movie" {
			continue
		}
		if len(allowedLibs) > 0 {
			inSel := false
			for _, lid := range ci.LibraryIDs {
				if allowedLibs[lid] {
					inSel = true
					break
				}
			}
			if !inSel {
				continue
			}
		}
		if tid, err := strconv.Atoi(strings.TrimSpace(ci.TMDBID)); err == nil && tid > 0 {
			tmdbMovie[tid] = ci.ContentID
		}
		if ci.IMDBID != "" {
			imdbMovie[strings.ToLower(strings.TrimSpace(ci.IMDBID))] = ci.ContentID
		}
		if k := catalogTitleYearKey(ci.Title, ci.Year); k != "" {
			titleYearMovie[k] = ci.ContentID
		}
	}

	var orderedContentIDs []string
	var previewPosters []string
	seenCID := make(map[string]bool)
	for _, it := range items {
		if it.PosterURL != "" && len(previewPosters) < 5 {
			previewPosters = append(previewPosters, it.PosterURL)
		}
		cid := ""
		if it.TMDBID > 0 {
			cid = tmdbMovie[it.TMDBID]
		}
		if cid == "" && it.IMDBID != "" {
			cid = imdbMovie[strings.ToLower(strings.TrimSpace(it.IMDBID))]
		}
		if cid == "" {
			if k := catalogTitleYearKey(it.Title, it.Year); k != "" {
				cid = titleYearMovie[k]
			}
		}
		if cid != "" && !seenCID[cid] {
			seenCID[cid] = true
			orderedContentIDs = append(orderedContentIDs, cid)
		}
	}

	visibility := "visible"
	if rule.HideWhenEmpty && len(orderedContentIDs) == 0 {
		visibility = "hidden"
	}
	title := strings.TrimSpace(rule.CustomTitle)
	if title == "" {
		title = "Nexus Talk"
	}
	mgmtKey := "nexus-talk"
	colID := rule.SiloCollectionID
	if colID == "" {
		colID = byMgmtKey[mgmtKey]
	}
	isNew := colID == ""
	primaryLib := ""
	if len(rule.LibraryIDs) > 0 {
		primaryLib = rule.LibraryIDs[0]
	}
	meta := MDBListMeta{
		ID:             NexusTalkListID,
		Name:           "Nexus Talk",
		Category:       "nexus_talk",
		Items:          len(items),
		PreviewPosters: previewPosters,
	}

	if dryRun {
		if trace != nil {
			trace.DryRunAction("SYNC_NEXUS_TALK", title, fmt.Sprintf("matched %d/%d items", len(orderedContentIDs), len(items)))
		}
		a.recordDryRunRuleStatus(NexusTalkListID, "nexus_talk", len(orderedContentIDs), len(items), previewPosters, fmt.Sprintf("Dry-Run (%d/%d)", len(orderedContentIDs), len(items)))
		return
	}

	var err error
	if colID == "" {
		colID, title, err = a.saveCollectionWithFallback(ctx, trace, "", &rule, title, sanitizeRuleDescription(rule.Description), visibility, mgmtKey, primaryLib)
		if err != nil {
			a.recordRuleStatus(NexusTalkListID, "nexus_talk", "", len(orderedContentIDs), len(items), previewPosters, "Create failed: "+err.Error())
			return
		}
	} else {
		_, title, _ = a.saveCollectionWithFallback(ctx, trace, colID, &rule, title, sanitizeRuleDescription(rule.Description), visibility, mgmtKey, primaryLib)
	}

	// Sync members & newest-first order.
	var currentIDs []string
	memberPos := make(map[string]int)
	if membersRaw, _, mErr := a.siloRequestWithTrace(ctx, trace, http.MethodGet, "/api/v2/admin/collections/"+colID+"/items?limit=200", nil, nil); mErr == nil {
		var members struct {
			Items []struct {
				MediaItemID string `json:"media_item_id"`
				Position    *int   `json:"position"`
			} `json:"items"`
		}
		if json.Unmarshal(membersRaw, &members) == nil {
			for _, m := range members.Items {
				currentIDs = append(currentIDs, m.MediaItemID)
				if m.Position != nil {
					memberPos[m.MediaItemID] = *m.Position
				}
			}
		}
	}
	desiredSet := make(map[string]bool, len(orderedContentIDs))
	for _, cid := range orderedContentIDs {
		desiredSet[cid] = true
	}
	currentSet := make(map[string]bool, len(currentIDs))
	for _, cid := range currentIDs {
		currentSet[cid] = true
		if !desiredSet[cid] {
			_, _, _ = a.siloRequestWithTrace(ctx, trace, http.MethodDelete, fmt.Sprintf("/api/v2/admin/collections/%s/items/%s", colID, cid), nil, map[string]string{"If-Match": "*"})
			delete(memberPos, cid)
		}
	}
	for idx, cid := range orderedContentIDs {
		if !currentSet[cid] {
			_, _, putErr := a.siloRequestWithTrace(ctx, trace, http.MethodPut, fmt.Sprintf("/api/v2/admin/collections/%s/items/%s", colID, cid), map[string]any{"position": idx}, map[string]string{"If-Match": "*"})
			if putErr == nil {
				memberPos[cid] = idx
			}
		}
	}
	if len(orderedContentIDs) > 1 {
		a.applyCollectionOrder(ctx, trace, colID, title, NexusTalkListID, SortOrderAddedDesc, orderedContentIDs, memberPos)
	}
	_ = a.syncCollectionPosterIfNeededWithTrace(ctx, trace, NexusTalkListID, meta, true, colID, isNew, false, false)
	a.recordRuleStatus(NexusTalkListID, "nexus_talk", colID, len(orderedContentIDs), len(items), previewPosters, "OK")
}

