package main

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// --- Incoming Update Routing & Interactive 2-Way Chat ---

const nexusTalkPendingRequestTTL = 15 * time.Minute

var (
	pairingCommandRe  = regexp.MustCompile(`(?i)^(?:/start(?:@[A-Za-z0-9_]+)?|/pair(?:@[A-Za-z0-9_]+)?)\s+(\d{6})\b`)
	bareSixDigitsRe   = regexp.MustCompile(`^\s*(\d{6})\s*$`)
	runListCommandRe  = regexp.MustCompile(`(?i)^(?:/run(?:@[A-Za-z0-9_]+)?\s+#?(\d+)|run\s+list\s+#?(\d+))$`)
	iosShareExpressRe = regexp.MustCompile(`(?i)(?:^|\s)/?express(?:\s|$|[!.,?])`)
)

func (a *App) checkTelegramFailSafeAndNotify(ctx context.Context, chatID int64) bool {
	fs := a.EvaluateAndApplyFailSafe(ctx, "telegram_command")
	if !fs.Active {
		return false
	}
	var needs []string
	needs = append(needs, fs.MissingProviders...)
	needs = append(needs, fs.UnhealthyProviders...)
	if len(needs) == 0 {
		needs = []string{"SABnzbd", "Radarr", "Sonarr"}
	}
	msg := fmt.Sprintf(
		"⚠️ <b>Nexus Talk is currently inactive</b>\n\nRequired provider(s) need attention under <b>Settings → Providers</b>:\n• <b>%s</b>\n\n%s",
		escapeTelegramHTML(strings.Join(needs, ", ")),
		escapeTelegramHTML(fs.Reason),
	)
	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, msg, false, false, nil)
	return true
}

func (a *App) pruneExpiredPendingRequestsLocked(now time.Time) bool {
	if len(a.state.NexusTalk.PendingRequests) == 0 {
		return false
	}
	cutoff := now.UTC().Add(-nexusTalkPendingRequestTTL)
	kept := make([]NexusTalkPendingRequest, 0, len(a.state.NexusTalk.PendingRequests))
	changed := false
	for _, req := range a.state.NexusTalk.PendingRequests {
		ts, ok := parseFlexTime(req.CreatedAt)
		if !ok || ts.UTC().Before(cutoff) {
			changed = true
			continue
		}
		kept = append(kept, req)
	}
	if changed {
		a.state.NexusTalk.PendingRequests = kept
	}
	return changed
}

func (a *App) processTelegramUpdate(ctx context.Context, upd TelegramUpdate) {
	if upd.MyChatMember != nil {
		mcm := upd.MyChatMember
		a.mu.Lock()
		if a.isTelegramChatAuthorizedLocked(mcm.Chat.ID) {
			isAdmin := strings.EqualFold(mcm.NewChatMember.Status, "administrator")
			a.authorizeTelegramChatLocked(mcm.Chat, isAdmin)
			a.markStateDirtyLocked()
		}
		a.mu.Unlock()
	}

	if upd.CallbackQuery != nil {
		a.handleTelegramCallbackQuery(ctx, upd.CallbackQuery)
		return
	}
	if upd.Message != nil {
		a.handleIncomingTelegramMessage(ctx, upd.Message)
	}
}

func (a *App) handleTelegramCallbackQuery(ctx context.Context, cq *TelegramCallbackQuery) {
	if cq == nil || cq.Message == nil {
		return
	}
	chatID := cq.Message.Chat.ID
	msgID := cq.Message.MessageID

	a.mu.RLock()
	token := strings.TrimSpace(a.state.Telegram.BotToken)
	authorized := a.isTelegramChatAuthorizedLocked(chatID)
	a.mu.RUnlock()

	if !authorized {
		return
	}
	data := strings.TrimSpace(cq.Data)
	if data == "nt:test_ok" {
		a.mu.Lock()
		a.state.Telegram.TwoWayVerified = true
		a.state.Telegram.TwoWayVerifiedAt = time.Now().UTC().Format(time.RFC3339)
		a.cacheEpoch++
		_ = a.saveStateLocked()
		a.mu.Unlock()
		_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, nexusTalkText("en", "test_verified_toast"), false)
		_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "test_verified_reply"), false, false, nil)
		a.writeLog("INFO", "TELEGRAM", "2-way Telegram verification confirmed via [OK] button", fmt.Sprintf("chat_id=%d", chatID))
		return
	}

	parts := strings.Split(data, ":")
	if len(parts) < 3 || parts[0] != "nt" {
		_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "", false)
		return
	}
	action := parts[1]
	target := parts[2]

	switch action {
	case "prompt_cancel":
		_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Cancelled", false)
		_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
		a.mu.Lock()
		if a.state.NexusTalk.ChatPromptModes != nil {
			delete(a.state.NexusTalk.ChatPromptModes, strconv.FormatInt(chatID, 10))
			_ = a.saveStateLocked()
		}
		a.mu.Unlock()
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "prompt_cancelled"), false, false, nil)
	case "run":
		if a.checkTelegramFailSafeAndNotify(ctx, chatID) {
			_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Nexus Talk is currently inactive", false)
			return
		}
		_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Starting Automate pass…", false)
		_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
		if target == "all" {
			a.handleTelegramRunAllCommand(ctx, chatID)
		} else {
			lid, _ := strconv.Atoi(target)
			a.handleTelegramRunListCommand(ctx, chatID, lid)
		}
	case "force":
		if a.checkTelegramFailSafeAndNotify(ctx, chatID) {
			_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Nexus Talk is currently inactive", false)
			return
		}
		nzoID := strings.TrimSpace(strings.TrimPrefix(data, "nt:force:"))
		a.mu.RLock()
		sabCfg := a.state.SABnzbd
		var matchedOrd *AutomateOrderRecord
		for i := range a.state.AutomateOrders {
			ord := a.state.AutomateOrders[i]
			if isAutomateOrderActiveStatus(ord.Status) && strings.EqualFold(strings.TrimSpace(ord.DownloadID), nzoID) {
				cp := ord
				matchedOrd = &cp
				break
			}
		}
		a.mu.RUnlock()
		if matchedOrd == nil || nzoID == "" {
			_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "No matching active Nexus download", true)
			return
		}
		if err := a.SetSABnzbdQueuePriority(ctx, sabCfg, nzoID, "force"); err != nil {
			_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Failed updating SABnzbd priority", true)
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, "⚠️ Could not set Force priority: "+escapeTelegramHTML(err.Error()), false, false, nil)
			return
		}
		a.mu.Lock()
		for i := range a.state.AutomateOrders {
			if strings.EqualFold(strings.TrimSpace(a.state.AutomateOrders[i].DownloadID), nzoID) {
				a.state.AutomateOrders[i].SABnzbdPriority = "Force"
			}
		}
		a.cacheEpoch++
		a.mu.Unlock()
		_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
		_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "⚡ Priority set to Force", false)
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, fmt.Sprintf("⚡ Set <b>%s</b> to <b>Force</b> priority in SABnzbd.", escapeTelegramHTML(formatMovieTitleYear(matchedOrd.Title, matchedOrd.Year))), true, false, nil)
	case "pick":
		if len(parts) < 4 {
			_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
			return
		}
		if a.checkTelegramFailSafeAndNotify(ctx, chatID) {
			_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Nexus Talk is currently inactive", false)
			return
		}
		idxNum, _ := strconv.Atoi(parts[3])
		_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
		a.handlePickSearchCandidate(ctx, chatID, msgID, target, idxNum, cq.ID, token)
	case "wl":
		if a.checkTelegramFailSafeAndNotify(ctx, chatID) {
			_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Nexus Talk is currently inactive", false)
			return
		}
		_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
		_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Adding to Watchlist…", false)
		a.executePendingAction(ctx, chatID, target, "watchlist", "")
	case "jdl", "exp":
		if a.checkTelegramFailSafeAndNotify(ctx, chatID) {
			_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Nexus Talk is currently inactive", false)
			return
		}
		_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
		_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Starting express download…", false)
		a.executePendingAction(ctx, chatID, target, "express", "")
	case "dl":
		if a.checkTelegramFailSafeAndNotify(ctx, chatID) {
			_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Nexus Talk is currently inactive", false)
			return
		}
		_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
		_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "", false)
		a.executePendingAction(ctx, chatID, target, "download", "")
	case "preset":
		if len(parts) < 4 {
			_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
			return
		}
		if a.checkTelegramFailSafeAndNotify(ctx, chatID) {
			_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Nexus Talk is currently inactive", false)
			return
		}
		presetID := parts[3]
		_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
		_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Starting download…", false)
		a.executePendingAction(ctx, chatID, target, "preset", presetID)
	case "cancel":
		_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
		_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Cancelled", false)
		a.cancelPendingRequest(ctx, chatID, target)
	case "keep":
		tmdbID, _ := strconv.Atoi(target)
		_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
		_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Protected (Keep)", false)
		a.handleNexusTalkKeepAction(ctx, chatID, tmdbID)
	case "del":
		tmdbID, _ := strconv.Atoi(target)
		_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
		_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Deleting…", false)
		a.handleNexusTalkDeleteAction(ctx, chatID, tmdbID)
	}
}

func (a *App) handleIncomingTelegramMessage(ctx context.Context, msg *TelegramMessage) {
	if msg == nil {
		return
	}
	if msg.From != nil && msg.From.IsBot {
		return
	}
	chatID := msg.Chat.ID
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		text = strings.TrimSpace(msg.Caption)
	}

	// 1. Check pairing codes before authorization check.
	var pairCode string
	if m := pairingCommandRe.FindStringSubmatch(text); len(m) >= 2 {
		pairCode = m[1]
	} else if m := bareSixDigitsRe.FindStringSubmatch(text); len(m) >= 2 {
		pairCode = m[1]
	}
	if pairCode != "" {
		a.mu.Lock()
		valid := a.validateAndConsumePairingCodeLocked(pairCode)
		if valid {
			isGroup := msg.Chat.Type == "group" || msg.Chat.Type == "supergroup"
			a.authorizeTelegramChatLocked(msg.Chat, false)
			a.ensureNexusTalkRuleLocked()
			_ = a.saveStateLocked()
			a.mu.Unlock()
			a.writeLog("INFO", "TELEGRAM", fmt.Sprintf("Paired Telegram chat %d (%s)", chatID, msg.Chat.Type), msg.Chat.Title)
			if isGroup {
				_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "pair_group_welcome"), false, false, nil)
			} else {
				_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "pair_welcome"), false, false, nil)
			}
			return
		}
		alreadyAuth := a.isTelegramChatAuthorizedLocked(chatID)
		a.mu.Unlock()
		if alreadyAuth {
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "pair_invalid_code"), false, false, nil)
		}
		return
	}

	// 2. Enforce strict security lock: ignore all unauthorized chats.
	a.mu.RLock()
	token := strings.TrimSpace(a.state.Telegram.BotToken)
	authorized := a.isTelegramChatAuthorizedLocked(chatID)
	awaitingTestOK := a.state.Telegram.LastTestSentAt != "" && !a.state.Telegram.TwoWayVerified
	a.mu.RUnlock()
	if !authorized || token == "" {
		return
	}

	lower := strings.ToLower(strings.TrimSpace(text))
	// Strip @botusername suffix on commands (common in groups)
	cmdHead := lower
	cmdArg := ""
	if sp := strings.IndexAny(text, " \t\n"); sp > 0 {
		cmdHead = strings.ToLower(strings.TrimSpace(text[:sp]))
		cmdArg = strings.TrimSpace(text[sp+1:])
	}
	if atIdx := strings.Index(cmdHead, "@"); atIdx > 0 && strings.HasPrefix(cmdHead, "/") {
		cmdHead = cmdHead[:atIdx]
	}

	// 3. Handle "ok" text confirmation for 2-way test verification.
	if lower == "ok" || lower == "ok!" || lower == "yes" {
		if awaitingTestOK || (msg.ReplyToMessage != nil && strings.Contains(msg.ReplyToMessage.Text, "2-Way Test")) {
			a.mu.Lock()
			a.state.Telegram.TwoWayVerified = true
			a.state.Telegram.TwoWayVerifiedAt = time.Now().UTC().Format(time.RFC3339)
			a.cacheEpoch++
			_ = a.saveStateLocked()
			a.mu.Unlock()
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "test_verified_reply"), false, false, nil)
			a.writeLog("INFO", "TELEGRAM", "2-way Telegram verification confirmed via 'ok' reply", fmt.Sprintf("chat_id=%d", chatID))
			return
		}
	}

	// 4. Handle swipe-reply "keep" or "delete" on a delivered poster card.
	if msg.ReplyToMessage != nil && (lower == "keep" || lower == "/keep" || lower == "delete" || lower == "/delete") {
		mapKey := fmt.Sprintf("%d:%d", chatID, msg.ReplyToMessage.MessageID)
		a.mu.RLock()
		tmdbID := a.state.NexusTalk.MessageTMDBMap[mapKey]
		a.mu.RUnlock()
		if tmdbID > 0 {
			if strings.Contains(lower, "keep") {
				a.handleNexusTalkKeepAction(ctx, chatID, tmdbID)
			} else {
				a.handleNexusTalkDeleteAction(ctx, chatID, tmdbID)
			}
			return
		}
	}

	// 5. Handle reply to an active preset chooser (numbered "1", "2" or preset name or "cancel").
	if pending := a.findPendingRequestForChat(chatID, msg.ReplyToMessage); pending != nil && pending.Step == "choose_preset" {
		if lower == "cancel" || cmdHead == "/cancel" {
			a.cancelPendingRequest(ctx, chatID, pending.ID)
			return
		}
		if matchedPreset := a.matchPresetByText(text); matchedPreset != nil {
			a.executePendingAction(ctx, chatID, pending.ID, "preset", matchedPreset.ID)
			return
		}
	}

	// 6. Fail-Safe check before executing any command or shared link.
	urlsInMsg := extractURLsFromMessage(msg)
	if (strings.HasPrefix(cmdHead, "/") || len(urlsInMsg) > 0 || runListCommandRe.MatchString(text)) && a.checkTelegramFailSafeAndNotify(ctx, chatID) {
		return
	}

	// Deterministic bot commands & natural shortcuts.
	if m := runListCommandRe.FindStringSubmatch(text); len(m) >= 2 {
		idStr := m[1]
		if idStr == "" && len(m) >= 3 {
			idStr = m[2]
		}
		targetID, _ := strconv.Atoi(idStr)
		a.handleTelegramRunListCommand(ctx, chatID, targetID)
		return
	}

	// Clear any pending interactive chat prompt when issuing a slash command.
	chatKey := strconv.FormatInt(chatID, 10)
	if strings.HasPrefix(cmdHead, "/") {
		a.mu.Lock()
		if a.state.NexusTalk.ChatPromptModes != nil && a.state.NexusTalk.ChatPromptModes[chatKey] != "" {
			delete(a.state.NexusTalk.ChatPromptModes, chatKey)
			_ = a.saveStateLocked()
		}
		a.mu.Unlock()
	}

	switch cmdHead {
	case "/start", "/help":
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "help_text"), false, false, nil)
		return
	case "/status":
		a.handleTelegramStatusCommand(ctx, chatID)
		return
	case "/lists":
		a.handleTelegramListsCommand(ctx, chatID)
		return
	case "/jobs":
		a.handleTelegramJobsCommand(ctx, chatID)
		return
	case "/recent":
		a.handleTelegramRecentCommand(ctx, chatID)
		return
	case "/queue":
		a.handleTelegramQueueCommand(ctx, chatID)
		return
	case "/presets":
		a.handleTelegramPresetsCommand(ctx, chatID)
		return
	case "/run":
		if strings.EqualFold(strings.TrimSpace(cmdArg), "all") {
			a.handleTelegramRunAllCommand(ctx, chatID)
			return
		}
		if cmdArg != "" {
			idArg, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(cmdArg), "#"))
			if err == nil && idArg != 0 {
				a.handleTelegramRunListCommand(ctx, chatID, idArg)
				return
			}
		}
		a.handleTelegramInteractiveRunMenu(ctx, chatID)
		return
	case "/search":
		if cmdArg == "" {
			a.mu.Lock()
			if a.state.NexusTalk.ChatPromptModes == nil {
				a.state.NexusTalk.ChatPromptModes = make(map[string]string)
			}
			a.state.NexusTalk.ChatPromptModes[chatKey] = "search"
			_ = a.saveStateLocked()
			a.mu.Unlock()
			markup := &TelegramInlineKeyboardMarkup{
				InlineKeyboard: [][]TelegramInlineButton{
					{{Text: nexusTalkText("en", "btn_cancel"), CallbackData: "nt:prompt_cancel:search"}},
				},
			}
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "prompt_search_title"), false, false, markup)
			return
		}
		a.handleSearchTitleRequest(ctx, chatID, msg.MessageID, cmdArg, "")
		return
	case "/download", "/express", "/justdownload", "/watchlist":
		act := strings.TrimPrefix(cmdHead, "/")
		if act == "justdownload" {
			act = "express"
		}
		urls := extractURLsFromMessage(msg)
		if len(urls) > 0 {
			a.handleIncomingShareURL(ctx, chatID, msg.MessageID, urls[0], text, act)
			return
		}
		if cmdArg != "" {
			a.handleSearchTitleRequest(ctx, chatID, msg.MessageID, cmdArg, act)
			return
		}
		if act != "express" || msg.ReplyToMessage != nil {
			if pending := a.findPendingRequestForChat(chatID, msg.ReplyToMessage); pending != nil {
				a.executePendingAction(ctx, chatID, pending.ID, act, "")
				return
			}
		}
		if act == "express" {
			a.mu.Lock()
			if a.state.NexusTalk.ChatPromptModes == nil {
				a.state.NexusTalk.ChatPromptModes = make(map[string]string)
			}
			a.state.NexusTalk.ChatPromptModes[chatKey] = "express"
			_ = a.saveStateLocked()
			a.mu.Unlock()
			markup := &TelegramInlineKeyboardMarkup{
				InlineKeyboard: [][]TelegramInlineButton{
					{{Text: nexusTalkText("en", "btn_cancel"), CallbackData: "nt:prompt_cancel:express"}},
				},
			}
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "prompt_express"), false, false, markup)
			return
		}
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_no_pending"), false, false, nil)
		return
	case "/cancel":
		if pending := a.findPendingRequestForChat(chatID, msg.ReplyToMessage); pending != nil {
			a.cancelPendingRequest(ctx, chatID, pending.ID)
			return
		}
	}

	// Check interactive follow-up mode from bare /search or /express.
	a.mu.Lock()
	promptMode := ""
	if a.state.NexusTalk.ChatPromptModes != nil {
		promptMode = a.state.NexusTalk.ChatPromptModes[chatKey]
		if promptMode != "" {
			delete(a.state.NexusTalk.ChatPromptModes, chatKey)
			_ = a.saveStateLocked()
		}
	}
	a.mu.Unlock()
	if promptMode == "search" {
		if urls := extractURLsFromMessage(msg); len(urls) > 0 {
			a.handleIncomingShareURL(ctx, chatID, msg.MessageID, urls[0], text, "")
			return
		}
		a.handleSearchTitleRequest(ctx, chatID, msg.MessageID, strings.TrimSpace(text), "")
		return
	}
	if promptMode == "express" || promptMode == "justdownload" {
		if urls := extractURLsFromMessage(msg); len(urls) > 0 {
			a.handleIncomingShareURL(ctx, chatID, msg.MessageID, urls[0], text, "express")
			return
		}
		a.handleSearchTitleRequest(ctx, chatID, msg.MessageID, strings.TrimSpace(text), "express")
		return
	}

	// 7. Check for shared URLs anywhere in the message / entities.
	if urls := extractURLsFromMessage(msg); len(urls) > 0 {
		a.handleIncomingShareURL(ctx, chatID, msg.MessageID, urls[0], text, "")
		return
	}
}

func (a *App) matchPresetByText(raw string) *NexusTalkPreset {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	presets := a.state.NexusTalk.Presets
	if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= len(presets) {
		cp := presets[n-1]
		return &cp
	}
	for _, p := range presets {
		if strings.EqualFold(strings.TrimSpace(p.Name), s) {
			cp := p
			return &cp
		}
	}
	return nil
}

func (a *App) findPendingRequestForChat(chatID int64, replyTo *TelegramMessage) *NexusTalkPendingRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pruneExpiredPendingRequestsLocked(a.nowUTCLocked()) {
		_ = a.saveStateLocked()
	}
	reqs := a.state.NexusTalk.PendingRequests
	if replyTo != nil {
		for i := len(reqs) - 1; i >= 0; i-- {
			if reqs[i].ChatID == chatID && (reqs[i].CardMessageID == replyTo.MessageID || reqs[i].PromptMessageID == replyTo.MessageID) {
				cp := reqs[i]
				return &cp
			}
		}
	}
	for i := len(reqs) - 1; i >= 0; i-- {
		if reqs[i].ChatID == chatID {
			cp := reqs[i]
			return &cp
		}
	}
	return nil
}

func (a *App) savePendingRequestLocked(req NexusTalkPendingRequest) {
	now := a.nowUTCLocked()
	if strings.TrimSpace(req.CreatedAt) == "" {
		req.CreatedAt = now.Format(time.RFC3339)
	}
	a.pruneExpiredPendingRequestsLocked(now)
	kept := make([]NexusTalkPendingRequest, 0, len(a.state.NexusTalk.PendingRequests)+1)
	for _, existing := range a.state.NexusTalk.PendingRequests {
		if existing.ID == req.ID {
			continue
		}
		kept = append(kept, existing)
	}
	kept = append(kept, req)
	if len(kept) > 40 {
		kept = kept[len(kept)-40:]
	}
	a.state.NexusTalk.PendingRequests = kept
}

func (a *App) removePendingRequestLocked(reqID string) *NexusTalkPendingRequest {
	var found *NexusTalkPendingRequest
	kept := make([]NexusTalkPendingRequest, 0, len(a.state.NexusTalk.PendingRequests))
	for _, req := range a.state.NexusTalk.PendingRequests {
		if req.ID == reqID {
			cp := req
			found = &cp
			continue
		}
		kept = append(kept, req)
	}
	a.state.NexusTalk.PendingRequests = kept
	return found
}

// handleIncomingShareURL resolves a shared URL, enriches metadata via Radarr/TMDb, and shows the preview card (or executes immediateAction).
func (a *App) handleIncomingShareURL(ctx context.Context, chatID, replyMsgID int64, rawURL, rawText, immediateAction string) {
	if immediateAction == "" && iosShareExpressRe.MatchString(rawText) {
		immediateAction = "express"
	}
	reg := a.ensureShareRegistry()
	ref, matched, err := reg.ResolveURL(ctx, rawURL, rawText)
	if !matched {
		return
	}
	if err != nil || ref == nil {
		errMsg := "unknown error"
		if err != nil {
			errMsg = err.Error()
		}
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_lookup_failed", escapeTelegramHTML(errMsg)), false, false, nil)
		return
	}

	req := a.enrichResolvedMediaRef(ctx, ref)
	req.ID = newNexusTalkShortID("req")
	req.ChatID = chatID
	req.CreatedAt = time.Now().UTC().Format(time.RFC3339)

	if immediateAction != "" {
		a.mu.Lock()
		a.savePendingRequestLocked(req)
		_ = a.saveStateLocked()
		a.mu.Unlock()
		a.executePendingAction(ctx, chatID, req.ID, immediateAction, "")
		return
	}

	a.sendMediaPreviewCard(ctx, chatID, replyMsgID, req)
}

func (a *App) handleSearchTitleRequest(ctx context.Context, chatID, replyMsgID int64, query, immediateAction string) {
	rawQ := strings.TrimSpace(query)
	explicitList := false
	lowQ := strings.ToLower(rawQ)
	if strings.HasPrefix(lowQ, "list ") {
		explicitList = true
		rawQ = strings.TrimSpace(rawQ[5:])
	}
	parsedTitle, parsedYear := parseTitleAndYearFromText(rawQ)
	cleanTitle := parsedTitle
	if cleanTitle == "" {
		cleanTitle = rawQ
	}

	candidates := a.searchMoviesForTelegram(ctx, rawQ)
	if len(candidates) == 0 {
		ref := &ResolvedMediaRef{
			ProviderID:   "search",
			ProviderName: "Nexus Search",
			MediaType:    "movie",
			Title:        cleanTitle,
			Year:         parsedYear,
		}
		req := a.enrichResolvedMediaRef(ctx, ref)
		if req.TMDBID == 0 && req.IMDBID == "" && req.Title == "" {
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_lookup_failed", escapeTelegramHTML(rawQ)), false, false, nil)
			return
		}
		req.ID = newNexusTalkShortID("req")
		req.ChatID = chatID
		req.CreatedAt = a.nowUTC().Format(time.RFC3339)
		if immediateAction != "" {
			a.mu.Lock()
			a.savePendingRequestLocked(req)
			_ = a.saveStateLocked()
			a.mu.Unlock()
			a.executePendingAction(ctx, chatID, req.ID, immediateAction, "")
			return
		}
		a.sendMediaPreviewCard(ctx, chatID, replyMsgID, req)
		return
	}

	if !explicitList {
		if immediateAction == "express" && (parsedYear > 0 || len(candidates) == 1) {
			chosen := candidates[0]
			if parsedYear > 0 {
				for _, c := range candidates {
					if c.Year == parsedYear {
						chosen = c
						break
					}
				}
			}
			a.dispatchChosenSearchCandidate(ctx, chatID, replyMsgID, chosen, "express")
			return
		}
		if len(candidates) == 1 {
			a.dispatchChosenSearchCandidate(ctx, chatID, replyMsgID, candidates[0], immediateAction)
			return
		}
	}

	if len(candidates) > 10 {
		candidates = candidates[:10]
	}
	mode := "search"
	header := fmt.Sprintf("🔍 <b>Search results for \"%s\"</b>\nTap a number to open its card:", escapeTelegramHTML(rawQ))
	if immediateAction == "express" {
		mode = "express"
		header = fmt.Sprintf("⚡ <b>Express results for \"%s\"</b>\nTap a number to download immediately:", escapeTelegramHTML(rawQ))
	}

	var lines []string
	for i, c := range candidates {
		ratingTxt := ""
		if c.Rating > 0 {
			ratingTxt = fmt.Sprintf(" · ★ %.1f", c.Rating)
		}
		libBadge := ""
		if c.InSilo {
			libBadge = " ✅ In Silo"
		} else if c.InRadarr {
			libBadge = " ⏳ In Radarr"
		}
		lines = append(lines, fmt.Sprintf("%d. <b>%s</b>%s%s", i+1, escapeTelegramHTML(formatMovieTitleYear(c.Title, c.Year)), ratingTxt, libBadge))
	}

	req := NexusTalkPendingRequest{
		ID:         newNexusTalkShortID("req"),
		ChatID:     chatID,
		Step:       "choose_candidate",
		ChoiceMode: mode,
		Candidates: candidates,
		MediaType:  "movie",
		Title:      rawQ,
		CreatedAt:  a.nowUTC().Format(time.RFC3339),
	}
	a.mu.Lock()
	a.savePendingRequestLocked(req)
	_ = a.saveStateLocked()
	a.mu.Unlock()

	var rows [][]TelegramInlineButton
	var curRow []TelegramInlineButton
	for i := range candidates {
		curRow = append(curRow, TelegramInlineButton{
			Text:         strconv.Itoa(i + 1),
			CallbackData: fmt.Sprintf("nt:pick:%s:%d", req.ID, i+1),
		})
		if len(curRow) == 5 {
			rows = append(rows, curRow)
			curRow = nil
		}
	}
	if len(curRow) > 0 {
		rows = append(rows, curRow)
	}
	rows = append(rows, []TelegramInlineButton{
		{Text: nexusTalkText("en", "btn_cancel"), CallbackData: "nt:cancel:" + req.ID},
	})

	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, header+"\n\n"+strings.Join(lines, "\n"), false, false, &TelegramInlineKeyboardMarkup{InlineKeyboard: rows})
}

func (a *App) searchMoviesForTelegram(ctx context.Context, rawQuery string) []NexusTalkSearchCandidate {
	a.mu.RLock()
	radarrCfg := a.state.Radarr
	hasSilo := strings.TrimSpace(a.state.SiloAPIKey) != ""
	a.mu.RUnlock()

	if NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" {
		return nil
	}
	trace := a.StartRunTrace("NEXUS_TALK", "telegram_search_list")
	list, err := a.lookupRadarrMoviesByTerm(ctx, trace, radarrCfg, strings.TrimSpace(rawQuery))
	trace.Finish("Fetched Radarr search candidates", err)
	if err != nil || len(list) == 0 {
		return nil
	}
	if len(list) > 10 {
		list = list[:10]
	}
	radIdx, _ := a.fetchRadarrMovieIndex(ctx, nil, radarrCfg)
	var siloLk siloMovieCatalogLookup
	if hasSilo {
		siloLk, _ = a.buildSiloMovieCatalogLookup(ctx, nil)
	}
	out := make([]NexusTalkSearchCandidate, 0, len(list))
	seenTMDB := make(map[int]bool, len(list))
	for _, m := range list {
		if m.TMDBID > 0 {
			if seenTMDB[m.TMDBID] {
				continue
			}
			seenTMDB[m.TMDBID] = true
		}
		cand := NexusTalkSearchCandidate{
			TMDBID:    m.TMDBID,
			IMDBID:    strings.TrimSpace(m.IMDBID),
			Title:     strings.TrimSpace(m.Title),
			Year:      m.Year,
			Runtime:   m.Runtime,
			Rating:    extractRatingFromRadarrLookup(&m),
			PosterURL: extractPosterFromRadarrLookup(&m),
		}
		if existing, ok := radIdx[m.TMDBID]; ok {
			cand.InRadarr = true
			if existing.HasFile {
				cand.InSilo = true
			}
		}
		if hasSilo && !cand.InSilo {
			if _, found := findMovieInSiloLookup(siloLk, cand.TMDBID, cand.IMDBID, cand.Title, cand.Year); found {
				cand.InSilo = true
			}
		}
		out = append(out, cand)
	}
	return out
}

func (a *App) handlePickSearchCandidate(ctx context.Context, chatID, msgID int64, reqID string, indexOneBased int, callbackID, token string) {
	a.mu.Lock()
	a.pruneExpiredPendingRequestsLocked(a.nowUTCLocked())
	removed := a.removePendingRequestLocked(reqID)
	_ = a.saveStateLocked()
	a.mu.Unlock()

	if removed == nil || indexOneBased < 1 || indexOneBased > len(removed.Candidates) {
		_ = a.telegramAnswerCallbackQuery(ctx, token, callbackID, "Result expired — search again", true)
		return
	}
	cand := removed.Candidates[indexOneBased-1]
	if removed.ChoiceMode == "express" {
		_ = a.telegramAnswerCallbackQuery(ctx, token, callbackID, "Starting express download…", false)
		a.dispatchChosenSearchCandidate(ctx, chatID, msgID, cand, "express")
		return
	}
	_ = a.telegramAnswerCallbackQuery(ctx, token, callbackID, cand.Title, false)
	a.dispatchChosenSearchCandidate(ctx, chatID, msgID, cand, "")
}

func (a *App) dispatchChosenSearchCandidate(ctx context.Context, chatID, replyMsgID int64, cand NexusTalkSearchCandidate, immediateAction string) {
	ref := &ResolvedMediaRef{
		ProviderID:   "search",
		ProviderName: "Nexus Search",
		MediaType:    "movie",
		TMDBID:       cand.TMDBID,
		IMDBID:       cand.IMDBID,
		Title:        cand.Title,
		Year:         cand.Year,
	}
	req := a.enrichResolvedMediaRef(ctx, ref)
	if req.PosterURL == "" && cand.PosterURL != "" {
		req.PosterURL = cand.PosterURL
	}
	if req.Rating == 0 && cand.Rating > 0 {
		req.Rating = cand.Rating
	}
	if cand.InSilo {
		req.InSilo = true
	}
	if cand.InRadarr {
		req.InRadarr = true
	}
	req.ID = newNexusTalkShortID("req")
	req.ChatID = chatID
	req.CreatedAt = a.nowUTC().Format(time.RFC3339)

	if immediateAction != "" {
		a.mu.Lock()
		a.savePendingRequestLocked(req)
		_ = a.saveStateLocked()
		a.mu.Unlock()
		a.executePendingAction(ctx, chatID, req.ID, immediateAction, "")
		return
	}
	a.sendMediaPreviewCard(ctx, chatID, replyMsgID, req)
}

func (a *App) enrichResolvedMediaRef(ctx context.Context, ref *ResolvedMediaRef) NexusTalkPendingRequest {
	req := NexusTalkPendingRequest{
		ProviderID:   ref.ProviderID,
		ProviderName: ref.ProviderName,
		CanonicalURL: ref.CanonicalURL,
		MediaType:    ref.MediaType,
		TMDBID:       ref.TMDBID,
		IMDBID:       ref.IMDBID,
		Title:        ref.Title,
		Year:         ref.Year,
		Step:         "choose_action",
	}
	if req.MediaType == "" {
		req.MediaType = "movie"
	}

	a.mu.RLock()
	radarrCfg := a.state.Radarr
	hasSilo := strings.TrimSpace(a.state.SiloAPIKey) != ""
	a.mu.RUnlock()

	if req.MediaType == "movie" && NormalizeArrURL(radarrCfg.URL) != "" && strings.TrimSpace(radarrCfg.APIKey) != "" {
		trace := a.StartRunTrace("NEXUS_TALK", "radarr_lookup")
		var lm *radarrLookupMovie
		if req.TMDBID > 0 {
			if res, err := a.lookupRadarrMovieByTMDB(ctx, trace, radarrCfg, req.TMDBID); err == nil && res != nil {
				lm = res
			}
		}
		if lm == nil && req.IMDBID != "" {
			if list, err := a.lookupRadarrMoviesByTerm(ctx, trace, radarrCfg, "imdb:"+req.IMDBID); err == nil && len(list) > 0 {
				lm = &list[0]
			}
		}
		if lm == nil && req.Title != "" {
			term := req.Title
			if req.Year > 0 {
				term = fmt.Sprintf("%s %d", req.Title, req.Year)
			}
			if list, err := a.lookupRadarrMoviesByTerm(ctx, trace, radarrCfg, term); err == nil && len(list) > 0 {
				best := list[0]
				if req.Year > 0 {
					for _, cand := range list {
						if cand.Year == req.Year {
							best = cand
							break
						}
					}
				}
				lm = &best
			}
		}
		if lm != nil {
			if strings.TrimSpace(lm.Title) != "" {
				req.Title = strings.TrimSpace(lm.Title)
			}
			if lm.Year > 0 {
				req.Year = lm.Year
			}
			if lm.TMDBID > 0 {
				req.TMDBID = lm.TMDBID
			}
			if strings.TrimSpace(lm.IMDBID) != "" {
				req.IMDBID = strings.TrimSpace(lm.IMDBID)
			}
			if lm.Runtime > 0 {
				req.Runtime = lm.Runtime
			}
			if r := extractRatingFromRadarrLookup(lm); r > 0 {
				req.Rating = r
			}
			if p := extractPosterFromRadarrLookup(lm); p != "" {
				req.PosterURL = p
			}
		}
		if req.TMDBID > 0 {
			if idx, err := a.fetchRadarrMovieIndex(ctx, trace, radarrCfg); err == nil {
				if existing, ok := idx[req.TMDBID]; ok {
					req.InRadarr = true
					if existing.HasFile {
						req.InSilo = true
						req.ExistingQuality = formatExistingRadarrQuality(existing)
					}
				}
			}
		}
		trace.Finish("Radarr lookup complete", nil)
	}

	if hasSilo && req.MediaType == "movie" && (req.TMDBID > 0 || req.IMDBID != "" || req.Title != "") {
		if lk, err := a.buildSiloMovieCatalogLookup(ctx, nil); err == nil {
			if _, found := findMovieInSiloLookup(lk, req.TMDBID, req.IMDBID, req.Title, req.Year); found {
				req.InSilo = true
			}
		}
	}
	if req.PosterURL == "" && req.TMDBID > 0 && a.tmdbAPIKey() != "" {
		if pu := a.resolveTMDBTextlessPosterURL(ctx, req.MediaType, req.TMDBID); pu != "" {
			req.PosterURL = pu
		}
	}
	return req
}

func (a *App) sendMediaPreviewCard(ctx context.Context, chatID, replyMsgID int64, req NexusTalkPendingRequest) {
	titleLine := formatMovieTitleYear(req.Title, req.Year)
	var metaParts []string
	if req.Rating > 0 {
		metaParts = append(metaParts, fmt.Sprintf("★ %.1f", req.Rating))
	}
	if req.Runtime > 0 {
		metaParts = append(metaParts, fmt.Sprintf("%dm", req.Runtime))
	}
	if req.ProviderName != "" {
		metaParts = append(metaParts, nexusTalkText("en", "preview_via_provider", escapeTelegramHTML(req.ProviderName)))
	}

	var lines []string
	lines = append(lines, fmt.Sprintf("🎬 <b>%s</b>", escapeTelegramHTML(titleLine)))
	if len(metaParts) > 0 {
		lines = append(lines, strings.Join(metaParts, " · "))
	}
	if req.InSilo {
		if strings.TrimSpace(req.ExistingQuality) != "" {
			lines = append(lines, nexusTalkText("en", "preview_in_silo_quality", escapeTelegramHTML(req.ExistingQuality)))
		} else {
			lines = append(lines, nexusTalkText("en", "preview_in_silo"))
		}
	} else if req.InRadarr {
		lines = append(lines, nexusTalkText("en", "preview_in_radarr"))
	}
	if req.MediaType == "tv" && !automateSonarrExecutionEnabled {
		lines = append(lines, "", nexusTalkText("en", "preview_tv_paused"))
	}
	caption := strings.Join(lines, "\n")

	var row []TelegramInlineButton
	if req.MediaType != "tv" || automateSonarrExecutionEnabled {
		row = append(row,
			TelegramInlineButton{Text: nexusTalkText("en", "btn_download"), CallbackData: "nt:dl:" + req.ID},
			TelegramInlineButton{Text: nexusTalkText("en", "btn_express"), CallbackData: "nt:exp:" + req.ID},
		)
	}
	row = append(row, TelegramInlineButton{Text: nexusTalkText("en", "btn_watchlist"), CallbackData: "nt:wl:" + req.ID})
	markup := &TelegramInlineKeyboardMarkup{InlineKeyboard: [][]TelegramInlineButton{row}}

	_, msgID, err := a.sendTelegramPhotoToChat(ctx, chatID, req.PosterURL, caption, false, false, replyMsgID, markup)
	if err != nil {
		a.writeLog("WARN", "TELEGRAM", "Failed sending Nexus Talk preview card", err.Error())
		return
	}
	req.CardMessageID = msgID
	a.mu.Lock()
	a.savePendingRequestLocked(req)
	_ = a.saveStateLocked()
	a.mu.Unlock()
}

func (a *App) cancelPendingRequest(ctx context.Context, chatID int64, reqID string) {
	a.mu.Lock()
	req := a.removePendingRequestLocked(reqID)
	_ = a.saveStateLocked()
	a.mu.Unlock()
	title := "request"
	if req != nil {
		title = formatMovieTitleYear(req.Title, req.Year)
	}
	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "cancelled", escapeTelegramHTML(title)), true, false, nil)
}

func (a *App) executePendingAction(ctx context.Context, chatID int64, reqID, action, presetID string) {
	a.mu.RLock()
	var req *NexusTalkPendingRequest
	for i := range a.state.NexusTalk.PendingRequests {
		if a.state.NexusTalk.PendingRequests[i].ID == reqID {
			cp := a.state.NexusTalk.PendingRequests[i]
			req = &cp
			break
		}
	}
	presets := append([]NexusTalkPreset(nil), a.state.NexusTalk.Presets...)
	a.mu.RUnlock()

	if req == nil {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_no_pending"), false, false, nil)
		return
	}
	label := formatMovieTitleYear(req.Title, req.Year)

	switch action {
	case "watchlist":
		a.mu.Lock()
		a.removePendingRequestLocked(req.ID)
		_ = a.saveStateLocked()
		a.mu.Unlock()
		if err := a.AddToMDBListWatchlist(ctx, req.MediaType, req.TMDBID, req.IMDBID); err != nil {
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "watchlist_failed", escapeTelegramHTML(label), escapeTelegramHTML(err.Error())), false, false, nil)
			return
		}
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "watchlist_added", escapeTelegramHTML(label)), false, false, nil)
		a.writeLog("INFO", "NEXUS_TALK", fmt.Sprintf("Added %s to MDBList Watchlist via Telegram", label), "")
		return

	case "express", "justdownload":
		a.mu.Lock()
		a.removePendingRequestLocked(req.ID)
		profileID, rootFolder, chosenPreset, err := a.resolveJustDownloadTargetLocked()
		a.mu.Unlock()
		if err != nil {
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_radarr_disabled"), false, false, nil)
			if a.eventStore != nil {
				a.eventStore.RecordEvent(LedgerEvent{
					Module:      "nexus_talk",
					Provider:    "telegram",
					MediaType:   "movie",
					Category:    "rejected",
					Severity:    "warn",
					ListID:      NexusTalkListID,
					ListName:    "Nexus Talk",
					TMDBID:      req.TMDBID,
					Title:       req.Title,
					Year:        req.Year,
					Summary:     "Rejected /express: Radarr disabled or unconfigured",
					TimestampMs: time.Now().UTC().UnixMilli(),
					StatsDelta:  &LedgerStatsDelta{WarningsCount: 1},
				})
			}
			return
		}
		a.executeNexusTalkMovieOrder(ctx, chatID, *req, profileID, rootFolder, chosenPreset)
		return

	case "download":
		if len(presets) >= 2 {
			req.Step = "choose_preset"
			var rows [][]TelegramInlineButton
			var curRow []TelegramInlineButton
			var textLines []string
			textLines = append(textLines, nexusTalkText("en", "choose_preset_prompt", escapeTelegramHTML(label)))
			for i, p := range presets {
				textLines = append(textLines, fmt.Sprintf("%d. %s", i+1, escapeTelegramHTML(p.Name)))
				curRow = append(curRow, TelegramInlineButton{
					Text:         p.Name,
					CallbackData: fmt.Sprintf("nt:preset:%s:%s", req.ID, p.ID),
				})
				if len(curRow) == 2 {
					rows = append(rows, curRow)
					curRow = nil
				}
			}
			if len(curRow) > 0 {
				rows = append(rows, curRow)
			}
			rows = append(rows, []TelegramInlineButton{
				{Text: nexusTalkText("en", "btn_cancel"), CallbackData: "nt:cancel:" + req.ID},
			})
			promptMsgID, err := a.sendTelegramToChatOrAll(ctx, chatID, strings.Join(textLines, "\n"), false, false, &TelegramInlineKeyboardMarkup{InlineKeyboard: rows})
			if err == nil {
				req.PromptMessageID = promptMsgID
				a.mu.Lock()
				a.savePendingRequestLocked(*req)
				_ = a.saveStateLocked()
				a.mu.Unlock()
			}
			return
		}
		// 0 or 1 preset: start immediately.
		a.mu.Lock()
		a.removePendingRequestLocked(req.ID)
		profileID, rootFolder, chosenPreset, err := a.resolveJustDownloadTargetLocked()
		_ = a.saveStateLocked()
		a.mu.Unlock()
		if err != nil {
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_radarr_disabled"), false, false, nil)
			return
		}
		a.executeNexusTalkMovieOrder(ctx, chatID, *req, profileID, rootFolder, chosenPreset)
		return

	case "preset":
		var chosen *NexusTalkPreset
		for i := range presets {
			if presets[i].ID == presetID {
				cp := presets[i]
				chosen = &cp
				break
			}
		}
		a.mu.Lock()
		a.removePendingRequestLocked(req.ID)
		radarrCfg := a.state.Radarr
		_ = a.saveStateLocked()
		a.mu.Unlock()
		if chosen == nil {
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_radarr_disabled"), false, false, nil)
			return
		}
		pid := chosen.RadarrProfileID
		if pid <= 0 {
			pid = radarrCfg.DefaultQualityProfileID
		}
		rf := strings.TrimSpace(chosen.RootFolder)
		if rf == "" {
			rf = strings.TrimSpace(radarrCfg.DefaultRootFolder)
		}
		a.executeNexusTalkMovieOrder(ctx, chatID, *req, pid, rf, chosen)
	}
}

func (a *App) executeNexusTalkMovieOrder(ctx context.Context, chatID int64, req NexusTalkPendingRequest, profileID int, rootFolder string, preset *NexusTalkPreset) {
	if req.MediaType == "tv" && !automateSonarrExecutionEnabled {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "preview_tv_paused"), false, false, nil)
		return
	}

	a.mu.RLock()
	radarrCfg := a.state.Radarr
	a.mu.RUnlock()

	if !radarrCfg.Enabled || NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" || profileID <= 0 || rootFolder == "" {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_radarr_disabled"), false, false, nil)
		return
	}

	label := formatMovieTitleYear(req.Title, req.Year)
	if req.InSilo {
		if strings.TrimSpace(req.ExistingQuality) != "" {
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "status_already_silo_quality", escapeTelegramHTML(label), escapeTelegramHTML(req.ExistingQuality)), false, false, nil)
		} else {
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "status_already_silo", escapeTelegramHTML(label)), false, false, nil)
		}
		return
	}

	trace := a.StartRunTrace("NEXUS_TALK", "order_movie")
	if req.TMDBID <= 0 {
		trace.Finish("Missing TMDB ID for Nexus Talk order", fmt.Errorf("missing tmdb_id"))
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_lookup_failed", escapeTelegramHTML(label)), false, false, nil)
		return
	}

	if a.eventStore != nil {
		if existingActive, err := a.eventStore.GetActiveOrderByMedia(ctx, "movie", req.TMDBID, 0, 0, 0); err == nil && existingActive != nil {
			a.mu.Lock()
			a.upsertNexusTalkItemLocked(req, preset, existingActive.Status, existingActive.ArrID, a.nowUTCLocked().Format(time.RFC3339))
			_ = a.saveStateLocked()
			a.mu.Unlock()
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "status_already_radarr", escapeTelegramHTML(label)), true, false, nil)
			a.wakeOrderMonitor()
			trace.Finish("Attached to existing active order in nexus.db", nil)
			return
		}
	}
	a.mu.RLock()
	for _, cur := range a.state.AutomateOrders {
		if isAutomateOrderActiveStatus(cur.Status) && cur.TMDBID == req.TMDBID {
			arrID := cur.RadarrMovieID
			st := cur.Status
			a.mu.RUnlock()
			a.mu.Lock()
			a.upsertNexusTalkItemLocked(req, preset, st, arrID, a.nowUTCLocked().Format(time.RFC3339))
			_ = a.saveStateLocked()
			a.mu.Unlock()
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "status_already_radarr", escapeTelegramHTML(label)), true, false, nil)
			a.wakeOrderMonitor()
			trace.Finish("Attached to existing active order in memory", nil)
			return
		}
	}
	a.mu.RUnlock()

	radarrIdx, _ := a.fetchRadarrMovieIndex(ctx, trace, radarrCfg)
	if existing, ok := radarrIdx[req.TMDBID]; ok {
		if existing.HasFile {
			qStr := formatExistingRadarrQuality(existing)
			if qStr != "" {
				_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "status_already_silo_quality", escapeTelegramHTML(label), escapeTelegramHTML(qStr)), false, false, nil)
			} else {
				_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "status_already_silo", escapeTelegramHTML(label)), false, false, nil)
			}
			trace.Finish("Movie already has file in Radarr (read-only owned library item)", nil)
			return
		}
		_, createdNew, ordErr := a.recordNexusTalkOrderLifecycle(ctx, chatID, req, preset, existing.ID)
		if ordErr != nil {
			trace.Finish("Failed recording Nexus Talk order", ordErr)
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "status_failed", escapeTelegramHTML(label), escapeTelegramHTML(ordErr.Error())), false, false, nil)
			return
		}
		if createdNew {
			_ = a.triggerRadarrMoviesSearch(ctx, trace, radarrCfg, existing.ID)
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "status_searching", escapeTelegramHTML(label)), true, false, nil)
			trace.Finish("Triggered MoviesSearch for existing Radarr movie", nil)
		} else {
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "status_already_radarr", escapeTelegramHTML(label)), true, false, nil)
			trace.Finish("Attached to existing active Radarr order", nil)
		}
		a.wakeOrderMonitor()
		return
	}

	lookup, err := a.lookupRadarrMovieByTMDB(ctx, trace, radarrCfg, req.TMDBID)
	if err != nil {
		trace.Finish("Radarr TMDB lookup failed", err)
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_lookup_failed", escapeTelegramHTML(err.Error())), false, false, nil)
		return
	}

	tagID, tagErr := a.ensureArrTag(ctx, trace, "Radarr", radarrCfg, NexusTalkTagLabel)
	if tagErr != nil {
		trace.Finish("Failed ensuring nexus-talk tag", tagErr)
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_lookup_failed", escapeTelegramHTML(tagErr.Error())), false, false, nil)
		return
	}

	canonTitle := strings.TrimSpace(lookup.Title)
	if canonTitle == "" {
		canonTitle = req.Title
	}
	canonYear := lookup.Year
	if canonYear == 0 {
		canonYear = req.Year
	}
	req.Title = canonTitle
	req.Year = canonYear
	if strings.TrimSpace(lookup.IMDBID) != "" {
		req.IMDBID = strings.TrimSpace(lookup.IMDBID)
	}
	if req.PosterURL == "" {
		req.PosterURL = extractPosterFromRadarrLookup(lookup)
	}
	label = formatMovieTitleYear(canonTitle, canonYear)

	payload := radarrAddMoviePayload{
		Title:               canonTitle,
		Year:                canonYear,
		TMDBID:              req.TMDBID,
		TitleSlug:           strings.TrimSpace(lookup.TitleSlug),
		Images:              lookup.Images,
		QualityProfileID:    profileID,
		RootFolderPath:      rootFolder,
		Monitored:           true,
		MinimumAvailability: "released",
		Tags:                []int{tagID},
		AddOptions:          radarrAddOptions{SearchForMovie: true},
	}

	var created radarrMovieRecord
	if postErr := a.arrPostJSON(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, "/api/v3/movie", payload, &created); postErr != nil {
		trace.Finish("Radarr add movie failed", postErr)
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "status_failed", escapeTelegramHTML(label), escapeTelegramHTML(postErr.Error())), false, false, nil)
		return
	}

	// Ensure search kicks off right away if Radarr created it without triggering immediately.
	if created.ID > 0 {
		_ = a.triggerRadarrMoviesSearch(ctx, trace, radarrCfg, created.ID)
	}

	if _, _, ordErr := a.recordNexusTalkOrderLifecycle(ctx, chatID, req, preset, created.ID); ordErr != nil {
		trace.Finish("Failed recording Nexus Talk order", ordErr)
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "status_failed", escapeTelegramHTML(label), escapeTelegramHTML(ordErr.Error())), false, false, nil)
		return
	}
	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "status_searching", escapeTelegramHTML(label)), true, false, nil)
	a.wakeOrderMonitor()
	trace.Finish(fmt.Sprintf("Ordered %s via Nexus Talk", label), nil)
}

func formatExistingRadarrQuality(m radarrMovieRecord) string {
	if m.MovieFile == nil || m.MovieFile.Quality == nil {
		return ""
	}
	raw := strings.TrimSpace(m.MovieFile.Quality.Quality.Name)
	if raw == "" {
		return ""
	}
	low := strings.ToLower(raw)
	res := ""
	switch {
	case strings.Contains(low, "2160"):
		res = "2160p"
	case strings.Contains(low, "1080"):
		res = "1080p"
	case strings.Contains(low, "720"):
		res = "720p"
	case strings.Contains(low, "480"):
		res = "480p"
	}
	switch {
	case strings.Contains(low, "remux") && res != "":
		return res + " REMUX"
	case (strings.Contains(low, "webdl") || strings.Contains(low, "webrip") || strings.Contains(low, "web-dl") || strings.Contains(low, "web")) && res != "":
		return res + " WEB"
	default:
		return raw
	}
}

func (a *App) recordNexusTalkOrderLifecycle(ctx context.Context, chatID int64, req NexusTalkPendingRequest, preset *NexusTalkPreset, radarrMovieID int) (AutomateOrderRecord, bool, error) {
	now := a.nowUTC()
	nowStr := now.Format(time.RFC3339)
	presetID, presetName, reqQual := "", "", ""
	if preset != nil {
		presetID = preset.ID
		presetName = preset.Name
		reqQual = preset.RadarrProfileName
		if reqQual == "" {
			reqQual = preset.MaxQuality
		}
	}

	cycleID := "nexustalk-" + newNexusTalkShortID("ord")
	rec := AutomateOrderRecord{
		ListID:                    NexusTalkListID,
		AutomateID:                0,
		CycleID:                   cycleID,
		OwnerTag:                  NexusTalkTagLabel,
		MediaType:                 "movie",
		Title:                     req.Title,
		Year:                      req.Year,
		TMDBID:                    req.TMDBID,
		IMDBID:                    req.IMDBID,
		RadarrMovieID:             radarrMovieID,
		Status:                    AutomateOrderStatusSearching,
		StatusDetail:              fmt.Sprintf("Searching indexers for %s...", formatMovieTitleYear(req.Title, req.Year)),
		OrderedAt:                 nowStr,
		LastQueueProgressAt:       nowStr,
		UpdatedAt:                 nowStr,
		NexusTalkRequest:          true,
		NexusTalkChatID:           chatID,
		NexusTalkPresetID:         presetID,
		NexusTalkPresetName:       presetName,
		NexusTalkRequestedQuality: reqQual,
		NexusTalkLastStage:        AutomateOrderStatusSearching,
	}

	detail := "Requested via Nexus Talk"
	if strings.TrimSpace(presetName) != "" {
		detail = fmt.Sprintf("Requested via Nexus Talk (Preset: %s)", strings.TrimSpace(presetName))
	}

	a.mu.Lock()
	a.ensureNexusTalkRuleLocked()
	a.mu.Unlock()

	if a.eventStore != nil {
		_ = a.eventStore.StartRunSync(ctx, LedgerRun{
			RunID:        cycleID,
			Module:       "nexus_talk",
			Provider:     "radarr",
			MediaType:    "movie",
			Trigger:      "telegram",
			Status:       "success",
			StatusTone:   "ok",
			ListID:       NexusTalkListID,
			ListName:     "Nexus Talk",
			TotalLists:   1,
			OrderedCount: 1,
			Summary:      detail,
			StartedAt:    now.UTC().UnixMilli(),
			FinishedAt:   now.UTC().UnixMilli(),
		})
	}

	savedRec, createdNew, err := a.CreateOrAttachActiveOrder(ctx, cycleID, rec, "Nexus Talk", AutomateStatCounters{OrderedCount: 1}, "ordered", detail, true)
	if err != nil {
		return AutomateOrderRecord{}, false, err
	}

	a.mu.Lock()
	a.upsertNexusTalkItemLocked(req, preset, savedRec.Status, radarrMovieID, nowStr)
	_ = a.saveStateLocked()
	a.mu.Unlock()
	return savedRec, createdNew, nil
}

func (a *App) upsertNexusTalkItem(req NexusTalkPendingRequest, preset *NexusTalkPreset, status string, radarrMovieID int) {
	nowStr := a.nowUTC().Format(time.RFC3339)
	a.mu.Lock()
	a.ensureNexusTalkRuleLocked()
	a.upsertNexusTalkItemLocked(req, preset, status, radarrMovieID, nowStr)
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()
}

func (a *App) upsertNexusTalkItemLocked(req NexusTalkPendingRequest, preset *NexusTalkPreset, status string, radarrMovieID int, nowStr string) {
	presetID, presetName := "", ""
	if preset != nil {
		presetID = preset.ID
		presetName = preset.Name
	}
	for i := range a.state.NexusTalk.Items {
		it := &a.state.NexusTalk.Items[i]
		if it.TMDBID == req.TMDBID && it.TMDBID > 0 {
			if status != "" {
				it.Status = status
			}
			if radarrMovieID > 0 {
				it.RadarrMovieID = radarrMovieID
			}
			if req.PosterURL != "" && it.PosterURL == "" {
				it.PosterURL = req.PosterURL
			}
			if req.IMDBID != "" && it.IMDBID == "" {
				it.IMDBID = req.IMDBID
			}
			if req.ChatID != 0 {
				it.TelegramChatID = req.ChatID
			}
			return
		}
	}
	item := NexusTalkItem{
		TMDBID:         req.TMDBID,
		IMDBID:         req.IMDBID,
		MediaType:      "movie",
		Title:          req.Title,
		Year:           req.Year,
		PosterURL:      req.PosterURL,
		ProviderID:     req.ProviderID,
		ProviderName:   req.ProviderName,
		PresetID:       presetID,
		PresetName:     presetName,
		Status:         status,
		RequestedAt:    nowStr,
		TelegramChatID: req.ChatID,
		RadarrMovieID:  radarrMovieID,
	}
	// Prepend newest-first!
	a.state.NexusTalk.Items = append([]NexusTalkItem{item}, a.state.NexusTalk.Items...)
}

// notifyNexusTalkOrderProgress emits concise single-line emoji updates and final sofa-control poster cards.
// Called from automate_monitor.go as active orders advance.
func (a *App) notifyNexusTalkOrderProgress(ctx context.Context, ord *AutomateOrderRecord, now time.Time, eventKind string, extra string) {
	if ord == nil {
		return
	}
	a.mu.RLock()
	token := strings.TrimSpace(a.state.Telegram.BotToken)
	notifyNew := a.state.NexusTalk.Notifications.NotifyNewDownload == nil || *a.state.NexusTalk.Notifications.NotifyNewDownload
	notifyFail := a.state.NexusTalk.Notifications.NotifyFailed == nil || *a.state.NexusTalk.Notifications.NotifyFailed
	tzLoc := resolveDateTimeLocation(a.effectiveTimezoneLocked())
	a.mu.RUnlock()

	if token == "" {
		return
	}

	label := formatMovieTitleYear(ord.Title, ord.Year)
	targetChat := ord.NexusTalkChatID

	// Handle non-NexusTalk Automate failure/deletion notifications when enabled.
	if !ord.NexusTalkRequest {
		switch eventKind {
		case "delivered":
			if notifyNew {
				_, _ = a.sendTelegramToChatOrAll(ctx, 0, nexusTalkText("en", "notify_automate_delivered", escapeTelegramHTML(label), escapeTelegramHTML(ord.QualityName)), false, true, nil)
			}
		case "failed", "unavailable":
			if notifyFail {
				_, _ = a.sendTelegramToChatOrAll(ctx, 0, nexusTalkText("en", "notify_automate_failed", escapeTelegramHTML(label), escapeTelegramHTML(ord.Status), escapeTelegramHTML(extra)), false, true, nil)
			}
		}
		return
	}

	switch eventKind {
	case "fallback":
		if !ord.NexusTalkFallbackNotified {
			ord.NexusTalkFallbackNotified = true
			fallbackLabel := extra
			if fallbackLabel == "" {
				fallbackLabel = "best available release"
			}
			_, _ = a.sendTelegramToChatOrAll(ctx, targetChat, nexusTalkText("en", "status_fallback", escapeTelegramHTML(label), escapeTelegramHTML(fallbackLabel)), true, false, nil)
		}
	case "downloading_started":
		if strings.TrimSpace(ord.NexusTalkDownloadStartedAt) == "" {
			ord.NexusTalkDownloadStartedAt = now.UTC().Format(time.RFC3339)
		}
		if ord.NexusTalkDownloadNotified {
			return
		}
		ord.NexusTalkDownloadNotified = true
		ord.NexusTalkLastStage = AutomateOrderStatusDownloading
		qualPart := ""
		if q := strings.TrimSpace(ord.QualityName); q != "" {
			qualPart = fmt.Sprintf(" (%s)", escapeTelegramHTML(q))
		}
		_, _ = a.sendTelegramToChatOrAll(ctx, targetChat, nexusTalkText("en", "status_downloading_started", escapeTelegramHTML(label), qualPart), true, false, nil)

	case "downloading":
		if strings.TrimSpace(ord.NexusTalkDownloadStartedAt) == "" {
			ord.NexusTalkDownloadStartedAt = now.UTC().Format(time.RFC3339)
		}
		if ord.NexusTalkETASent {
			return
		}
		dlStart, ok := parseFlexTime(ord.NexusTalkDownloadStartedAt)
		if !ok {
			return
		}
		// Measure ~25s after download starts so speed & ETA stabilize accurately.
		if now.UTC().Sub(dlStart) < 25*time.Second {
			return
		}
		etaStr, hasETA := ComputeOrderDeliveryETALocal(now, dlStart, ord.ProgressPct, ord.TimeLeft, tzLoc)
		if !hasETA {
			return
		}
		ord.NexusTalkETASent = true
		ord.NexusTalkDownloadNotified = true
		ord.NexusTalkLastStage = AutomateOrderStatusDownloading
		_, _ = a.sendTelegramToChatOrAll(ctx, targetChat, nexusTalkText("en", "status_downloading", escapeTelegramHTML(label), escapeTelegramHTML(etaStr)), true, false, nil)

	case "delivered":
		if ord.NexusTalkLastStage == AutomateOrderStatusComplete {
			return
		}
		ord.NexusTalkLastStage = AutomateOrderStatusComplete
		a.mu.Lock()
		for i := range a.state.AutomateOrders {
			if a.state.AutomateOrders[i].ID == ord.ID {
				a.state.AutomateOrders[i].NexusTalkLastStage = AutomateOrderStatusComplete
				break
			}
		}
		a.mu.Unlock()
		durStr := "1m"
		if ordAt, ok := parseFlexTime(ord.OrderedAt); ok {
			durStr = formatMinutesOrDuration(now.UTC().Sub(ordAt.UTC()))
		}
		_, _ = a.sendTelegramToChatOrAll(ctx, targetChat, nexusTalkText("en", "status_ready", escapeTelegramHTML(label), escapeTelegramHTML(durStr)), true, false, nil)

		a.sendNexusTalkDeliveredPosterCard(ctx, ord)
		a.invalidateSiloMovieLookupCache()
		if extra != "skip_sync" {
			a.enqueueJob(JobRequest{Kind: "sync", SingleListID: NexusTalkListID, Trigger: "nexus_talk_delivered"})
		}

	case "unavailable":
		if ord.NexusTalkLastStage == AutomateOrderStatusUnavailable {
			return
		}
		ord.NexusTalkLastStage = AutomateOrderStatusUnavailable
		if notifyFail {
			_, _ = a.sendTelegramToChatOrAll(ctx, targetChat, nexusTalkText("en", "status_unavailable", escapeTelegramHTML(label)), false, false, nil)
		}
	case "failed":
		if ord.NexusTalkLastStage == AutomateOrderStatusFailed {
			return
		}
		ord.NexusTalkLastStage = AutomateOrderStatusFailed
		if notifyFail {
			_, _ = a.sendTelegramToChatOrAll(ctx, targetChat, nexusTalkText("en", "status_failed", escapeTelegramHTML(label), escapeTelegramHTML(extra)), false, false, nil)
		}
	}
}

func (a *App) sendNexusTalkDeliveredPosterCard(ctx context.Context, ord *AutomateOrderRecord) {
	label := formatMovieTitleYear(ord.Title, ord.Year)
	var metaLine []string
	if strings.TrimSpace(ord.QualityName) != "" {
		metaLine = append(metaLine, escapeTelegramHTML(ord.QualityName))
	}
	if sizeStr := formatBytesCompactGB(ord.SizeBytes); sizeStr != "" {
		metaLine = append(metaLine, sizeStr)
	}

	var posterURL string
	imdbID := strings.TrimSpace(ord.IMDBID)
	a.mu.RLock()
	for _, it := range a.state.NexusTalk.Items {
		if it.TMDBID == ord.TMDBID {
			if it.PosterURL != "" && posterURL == "" {
				posterURL = it.PosterURL
			}
			if imdbID == "" && strings.TrimSpace(it.IMDBID) != "" {
				imdbID = strings.TrimSpace(it.IMDBID)
			}
		}
	}
	a.mu.RUnlock()
	if posterURL == "" && ord.TMDBID > 0 && a.tmdbAPIKey() != "" {
		posterURL = a.resolveTMDBTextlessPosterURL(ctx, "movie", ord.TMDBID)
	}

	var lines []string
	lines = append(lines, fmt.Sprintf("🍿 <b>%s</b>", escapeTelegramHTML(label)))
	if len(metaLine) > 0 {
		lines = append(lines, strings.Join(metaLine, " · "))
	}
	if imdbID != "" {
		lines = append(lines, fmt.Sprintf("https://www.imdb.com/title/%s/", url.PathEscape(imdbID)))
	}
	caption := strings.Join(lines, "\n")

	markup := &TelegramInlineKeyboardMarkup{
		InlineKeyboard: [][]TelegramInlineButton{
			{
				{Text: nexusTalkText("en", "btn_keep"), CallbackData: fmt.Sprintf("nt:keep:%d", ord.TMDBID)},
				{Text: nexusTalkText("en", "btn_delete"), CallbackData: fmt.Sprintf("nt:del:%d", ord.TMDBID)},
			},
		},
	}

	destChat, msgID, err := a.sendTelegramPhotoToChat(ctx, ord.NexusTalkChatID, posterURL, caption, false, false, 0, markup)
	if err != nil {
		return
	}
	if msgID > 0 && ord.TMDBID > 0 {
		ord.NexusTalkMessageID = msgID
		a.mu.Lock()
		if a.state.NexusTalk.MessageTMDBMap == nil {
			a.state.NexusTalk.MessageTMDBMap = make(map[string]int)
		}
		a.state.NexusTalk.MessageTMDBMap[fmt.Sprintf("%d:%d", destChat, msgID)] = ord.TMDBID
		if len(a.state.NexusTalk.MessageTMDBMap) > 500 {
			activeItems := make(map[int]bool, len(a.state.NexusTalk.Items))
			for _, it := range a.state.NexusTalk.Items {
				if it.TMDBID > 0 {
					activeItems[it.TMDBID] = true
				}
			}
			for k, tid := range a.state.NexusTalk.MessageTMDBMap {
				if !activeItems[tid] && len(a.state.NexusTalk.MessageTMDBMap) > 400 {
					delete(a.state.NexusTalk.MessageTMDBMap, k)
				}
			}
			for k := range a.state.NexusTalk.MessageTMDBMap {
				if len(a.state.NexusTalk.MessageTMDBMap) <= 400 {
					break
				}
				delete(a.state.NexusTalk.MessageTMDBMap, k)
			}
		}
		for i := range a.state.AutomateOrders {
			if a.state.AutomateOrders[i].ID == ord.ID || (ord.TMDBID > 0 && a.state.AutomateOrders[i].TMDBID == ord.TMDBID && a.state.AutomateOrders[i].ListID == ord.ListID) {
				a.state.AutomateOrders[i].NexusTalkMessageID = msgID
				a.state.AutomateOrders[i].NexusTalkLastStage = AutomateOrderStatusComplete
			}
		}
		for i := range a.state.NexusTalk.Items {
			if a.state.NexusTalk.Items[i].TMDBID == ord.TMDBID {
				a.state.NexusTalk.Items[i].Status = AutomateOrderStatusComplete
				a.state.NexusTalk.Items[i].DeliveredAt = ord.DeliveredAt
				a.state.NexusTalk.Items[i].SiloContentID = ord.SiloContentID
				a.state.NexusTalk.Items[i].TelegramMessageID = msgID
				a.state.NexusTalk.Items[i].TelegramChatID = destChat
			}
		}
		a.markStateDirtyLocked()
		a.mu.Unlock()
	}
}

func (a *App) handleNexusTalkKeepAction(ctx context.Context, chatID int64, tmdbID int) {
	if tmdbID <= 0 {
		return
	}
	title := fmt.Sprintf("TMDB #%d", tmdbID)
	matchedManaged := false
	a.mu.Lock()
	for i := range a.state.AutomateOrders {
		if a.state.AutomateOrders[i].TMDBID == tmdbID && ownerTagForOrder(a.state.AutomateOrders[i]) == NexusTalkTagLabel {
			a.state.AutomateOrders[i].ProtectedKeep = true
			title = formatMovieTitleYear(a.state.AutomateOrders[i].Title, a.state.AutomateOrders[i].Year)
			matchedManaged = true
		}
	}
	for i := range a.state.NexusTalk.Items {
		if a.state.NexusTalk.Items[i].TMDBID == tmdbID {
			a.state.NexusTalk.Items[i].ProtectedKeep = true
			title = formatMovieTitleYear(a.state.NexusTalk.Items[i].Title, a.state.NexusTalk.Items[i].Year)
			matchedManaged = true
		}
	}
	if matchedManaged {
		a.cacheEpoch++
		_ = a.saveStateLocked()
	}
	a.mu.Unlock()

	if a.eventStore != nil {
		if n, _ := a.eventStore.SetOrderKeepState(ctx, tmdbID, []string{NexusTalkTagLabel}, "keep"); n > 0 {
			matchedManaged = true
		}
	}
	if !matchedManaged {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "keep_missing_tag", escapeTelegramHTML(title)), false, false, nil)
		if a.eventStore != nil {
			a.eventStore.RecordEvent(LedgerEvent{
				Module:      "nexus_talk",
				Provider:    "telegram",
				MediaType:   "movie",
				Category:    "rejected",
				Severity:    "warn",
				ListID:      NexusTalkListID,
				ListName:    "Nexus Talk",
				TMDBID:      tmdbID,
				Title:       title,
				Summary:     "Rejected /keep on non-nexus-talk title (read-only safety)",
				TimestampMs: time.Now().UTC().UnixMilli(),
				StatsDelta:  &LedgerStatsDelta{WarningsCount: 1},
			})
		}
		return
	}
	if a.eventStore != nil {
		_ = a.eventStore.RecordCriticalEventSync(ctx, LedgerEvent{
			Module:      "nexus_talk",
			Provider:    "telegram",
			MediaType:   "movie",
			Category:    "keep",
			Severity:    "info",
			ListID:      NexusTalkListID,
			ListName:    "Nexus Talk",
			TMDBID:      tmdbID,
			Title:       title,
			Summary:     "Protected via Keep command",
			TimestampMs: time.Now().UTC().UnixMilli(),
			StatsDelta:  &LedgerStatsDelta{ProtectedKeepCount: 1},
		})
	}

	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "kept_confirmed", escapeTelegramHTML(title)), false, false, nil)
	a.writeLog("INFO", "NEXUS_TALK", fmt.Sprintf("Marked %s (tmdb=%d) as permanently protected (Keep)", title, tmdbID), "")
}

func (a *App) handleNexusTalkDeleteAction(ctx context.Context, chatID int64, tmdbID int) {
	if tmdbID <= 0 {
		return
	}
	a.mu.RLock()
	radarrCfg := a.state.Radarr
	hasSilo := strings.TrimSpace(a.state.SiloAPIKey) != ""
	title := fmt.Sprintf("TMDB #%d", tmdbID)
	radarrMovieID := 0
	for _, it := range a.state.NexusTalk.Items {
		if it.TMDBID == tmdbID {
			title = formatMovieTitleYear(it.Title, it.Year)
			if it.RadarrMovieID > 0 {
				radarrMovieID = it.RadarrMovieID
			}
			break
		}
	}
	for _, ord := range a.state.AutomateOrders {
		if ord.TMDBID == tmdbID && ownerTagForOrder(ord) == NexusTalkTagLabel {
			title = formatMovieTitleYear(ord.Title, ord.Year)
			if ord.RadarrMovieID > 0 {
				radarrMovieID = ord.RadarrMovieID
			}
			break
		}
	}
	a.mu.RUnlock()

	trace := a.StartRunTrace("NEXUS_TALK", "telegram_delete")
	if !radarrCfg.Enabled || NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" {
		trace.Finish("Radarr not configured for delete", fmt.Errorf("radarr disabled"))
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_radarr_disabled"), false, false, nil)
		return
	}

	tagsInfo, tagErr := a.fetchRadarrTagsMap(ctx, trace, radarrCfg)
	if tagErr != nil {
		trace.Finish("Failed loading Radarr tags", tagErr)
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "delete_failed", escapeTelegramHTML(title), escapeTelegramHTML(tagErr.Error())), false, false, nil)
		return
	}
	movies, movErr := a.fetchRadarrMoviesAll(ctx, trace, radarrCfg)
	if movErr != nil {
		trace.Finish("Failed listing Radarr movies", movErr)
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "delete_failed", escapeTelegramHTML(title), escapeTelegramHTML(movErr.Error())), false, false, nil)
		return
	}

	var targetMov *radarrMovieRecord
	for i := range movies {
		if (radarrMovieID > 0 && movies[i].ID == radarrMovieID) || movies[i].TMDBID == tmdbID {
			cp := movies[i]
			targetMov = &cp
			break
		}
	}

	var freedBytes int64
	if targetMov != nil {
		// In v1.6.0-beta.5 Telegram interactive delete is scoped to Nexus Talk ('nexus-talk') titles.
		// Helper structure supports adding AutomateTagLabel cleanly in v1.7.0+.
		if tagsInfo.TalkID <= 0 || !hasArrTag(targetMov.Tags, tagsInfo.TalkID) {
			trace.Warn("Refused Telegram delete without nexus-talk tag", fmt.Sprintf("tmdb=%d radarrId=%d", tmdbID, targetMov.ID))
			trace.Finish("Refused untagged delete", nil)
			if a.eventStore != nil {
				a.eventStore.RecordEvent(LedgerEvent{
					Module:      "nexus_talk",
					Provider:    "telegram",
					MediaType:   "movie",
					Category:    "rejected",
					Severity:    "warn",
					ListID:      NexusTalkListID,
					ListName:    "Nexus Talk",
					TMDBID:      tmdbID,
					Title:       title,
					Summary:     "Rejected /delete: missing nexus-talk tag",
					TimestampMs: time.Now().UTC().UnixMilli(),
					StatsDelta:  &LedgerStatsDelta{WarningsCount: 1},
				})
			}
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "delete_missing_tag", escapeTelegramHTML(title)), false, false, nil)
			return
		}
		freedBytes = targetMov.SizeOnDisk
		queueItems, _ := a.fetchRadarrQueue(ctx, trace, radarrCfg)
		a.removeRadarrQueueItemsForMovie(ctx, trace, radarrCfg, queueItems, targetMov.ID, true)
		delEndpoint := fmt.Sprintf("/api/v3/movie/%d?deleteFiles=true", targetMov.ID)
		if delErr := a.arrDelete(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, delEndpoint); delErr != nil {
			trace.Finish("Failed deleting movie from Radarr", delErr)
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "delete_failed", escapeTelegramHTML(title), escapeTelegramHTML(delErr.Error())), false, false, nil)
			return
		}
	}

	// Remove from Nexus Talk items and update order records.
	now := a.nowUTC()
	nowStr := now.Format(time.RFC3339)
	a.mu.Lock()
	keptItems := make([]NexusTalkItem, 0, len(a.state.NexusTalk.Items))
	for _, it := range a.state.NexusTalk.Items {
		if it.TMDBID == tmdbID {
			continue
		}
		keptItems = append(keptItems, it)
	}
	a.state.NexusTalk.Items = keptItems
	var updatedLedgerOrders []AutomateOrderRecord
	for i := range a.state.AutomateOrders {
		if a.state.AutomateOrders[i].TMDBID == tmdbID && ownerTagForOrder(a.state.AutomateOrders[i]) == NexusTalkTagLabel {
			a.state.AutomateOrders[i].Status = AutomateOrderStatusDeleted
			a.state.AutomateOrders[i].StatusDetail = fmt.Sprintf("Deleted %s via Telegram", title)
			a.state.AutomateOrders[i].CompletedAt = nowStr
			a.state.AutomateOrders[i].UpdatedAt = nowStr
			updatedLedgerOrders = append(updatedLedgerOrders, a.state.AutomateOrders[i])
		}
	}
	a.appendAutomateHistoryLocked(now, "deleted", NexusTalkListID, "Nexus Talk", title, 0, tmdbID, "Deleted via Telegram sofa control")
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()

	if a.eventStore != nil {
		var orderID string
		for _, uo := range updatedLedgerOrders {
			lo := orderToLedgerOrder(uo, uo.CycleID)
			lo.KeepState = "deleted"
			_ = a.eventStore.UpsertOrderSync(ctx, lo)
			orderID = lo.OrderID
		}
		_ = a.eventStore.RecordCriticalEventSync(ctx, LedgerEvent{
			OrderID:     orderID,
			Module:      "nexus_talk",
			Provider:    "radarr",
			MediaType:   "movie",
			Category:    "deleted",
			Severity:    "info",
			ListID:      NexusTalkListID,
			ListName:    "Nexus Talk",
			TMDBID:      tmdbID,
			Title:       title,
			Summary:     "Deleted via Telegram sofa control",
			TimestampMs: now.UTC().UnixMilli(),
			StatsDelta:  &LedgerStatsDelta{DeletedCount: 1, FreedBytes: freedBytes},
		})
	}

	if hasSilo {
		a.invalidateSiloMovieLookupCache()
		_ = a.triggerSiloLibraryScan(ctx, trace)
		a.enqueueJob(JobRequest{Kind: "sync", SingleListID: NexusTalkListID, Trigger: "nexus_talk_delete"})
	}

	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "deleted_confirmed", escapeTelegramHTML(title)), false, false, nil)
	trace.Finish(fmt.Sprintf("Deleted %s via Telegram", title), nil)
}

