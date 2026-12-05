package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

const telegramPairingTTL = 20 * time.Minute

func (a *App) hasTelegramBotToken() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return strings.TrimSpace(a.state.Telegram.BotToken) != ""
}

func (a *App) isTelegramConfiguredLocked() bool {
	return strings.TrimSpace(a.state.Telegram.BotToken) != ""
}

func (a *App) isTelegramPollerRunning() bool {
	a.telegramPollMu.Lock()
	defer a.telegramPollMu.Unlock()
	return a.telegramPollRunning
}

func (a *App) ensureShareRegistry() *ShareProviderRegistry {
	a.shareRegistryMu.RLock()
	reg := a.shareRegistry
	a.shareRegistryMu.RUnlock()
	if reg != nil {
		return reg
	}
	a.shareRegistryMu.Lock()
	defer a.shareRegistryMu.Unlock()
	if a.shareRegistry == nil {
		a.shareRegistry = NewDefaultShareProviderRegistry(nil)
	}
	return a.shareRegistry
}

func normalizeNexusTalkNotificationsLocked(p *TelegramNotificationPrefs) {
	if p.NotifyNewDownload == nil {
		p.NotifyNewDownload = boolPtr(true)
	}
	if p.NotifyFailed == nil {
		p.NotifyFailed = boolPtr(true)
	}
	if p.NotifyDeletionWarning == nil {
		p.NotifyDeletionWarning = boolPtr(true)
	}
	if p.NotifyDailySummary == nil {
		p.NotifyDailySummary = boolPtr(false)
	}
	if p.RespectQuietHours == nil {
		p.RespectQuietHours = boolPtr(true)
	}
	if p.SilentStatusUpdates == nil {
		p.SilentStatusUpdates = boolPtr(true)
	}
	if p.SilentAllMessages == nil {
		p.SilentAllMessages = boolPtr(false)
	}
}

func toNotificationsView(p TelegramNotificationPrefs) NexusTalkNotificationsView {
	return NexusTalkNotificationsView{
		NotifyNewDownload:     p.NotifyNewDownload == nil || *p.NotifyNewDownload,
		NotifyFailed:          p.NotifyFailed == nil || *p.NotifyFailed,
		NotifyDeletionWarning: p.NotifyDeletionWarning == nil || *p.NotifyDeletionWarning,
		NotifyDailySummary:    p.NotifyDailySummary != nil && *p.NotifyDailySummary,
		RespectQuietHours:     p.RespectQuietHours == nil || *p.RespectQuietHours,
		SilentStatusUpdates:   p.SilentStatusUpdates == nil || *p.SilentStatusUpdates,
		SilentAllMessages:     p.SilentAllMessages != nil && *p.SilentAllMessages,
	}
}

func (a *App) normalizeNexusTalkStateLocked() bool {
	changed := false
	normalizeNexusTalkNotificationsLocked(&a.state.NexusTalk.Notifications)
	if a.state.NexusTalk.MessageTMDBMap == nil {
		a.state.NexusTalk.MessageTMDBMap = make(map[string]int)
	}
	if a.state.NexusTalk.ChatPromptModes == nil {
		a.state.NexusTalk.ChatPromptModes = make(map[string]string)
	}
	if isNormalTelegramPollTimeoutMsg(a.state.Telegram.LastError) {
		a.state.Telegram.LastError = ""
		changed = true
	}
	if len(a.state.NexusTalk.Presets) > MaxNexusTalkPresets {
		a.state.NexusTalk.Presets = append([]NexusTalkPreset(nil), a.state.NexusTalk.Presets[:MaxNexusTalkPresets]...)
		changed = true
	}
	for i := range a.state.NexusTalk.Presets {
		p := &a.state.NexusTalk.Presets[i]
		p.Order = i + 1
		if strings.TrimSpace(p.ProfileMode) == "" {
			p.ProfileMode = "existing"
			changed = true
		}
	}
	// Ensure pinned Nexus Talk collection rule exists when Telegram is configured or has items.
	if a.isTelegramConfiguredLocked() || len(a.state.NexusTalk.Items) > 0 {
		if a.ensureNexusTalkRuleLocked() {
			changed = true
		}
	}
	// Never allow NexusTalkListID to occupy an Automate slot.
	if r := a.state.Rules[NexusTalkListID]; r != nil && (r.AutomateEnabled || r.AutomateID != 0) {
		r.AutomateEnabled = false
		r.AutomateID = 0
		changed = true
	}
	if a.pruneExpiredPendingRequestsLocked(a.nowUTCLocked()) {
		changed = true
	}
	return changed
}

func (a *App) ensureNexusTalkRuleLocked() bool {
	if a.state.Rules == nil {
		a.state.Rules = make(map[int]*ListSyncRule)
	}
	if existing := a.state.Rules[NexusTalkListID]; existing != nil {
		changed := false
		if !existing.Enabled {
			existing.Enabled = true
			changed = true
		}
		if existing.AutomateEnabled || existing.AutomateID != 0 {
			existing.AutomateEnabled = false
			existing.AutomateID = 0
			changed = true
		}
		if strings.TrimSpace(existing.CustomTitle) == "" {
			existing.CustomTitle = "Nexus Talk"
			changed = true
		}
		if strings.TrimSpace(existing.PosterText) == "" {
			existing.PosterText = "Nexus Talk"
			changed = true
		}
		return changed
	}
	var movieLibs []string
	for _, lb := range a.cachedLibs {
		if lb.Type == "movies" {
			movieLibs = append(movieLibs, lb.ID)
		}
	}
	if len(movieLibs) == 0 {
		for _, lb := range a.cachedLibs {
			movieLibs = append(movieLibs, lb.ID)
		}
	}
	a.state.Rules[NexusTalkListID] = &ListSyncRule{
		ListID:           NexusTalkListID,
		Enabled:          true,
		CustomTitle:      "Nexus Talk",
		PosterText:       "Nexus Talk",
		PosterAutoTitle:  boolPtr(false),
		LibraryIDs:       movieLibs,
		SortOrder:        SortOrderAddedDesc,
		HideWhenEmpty:    false,
		AutomateEnabled:  false,
	}
	return true
}

func (a *App) buildTelegramPublicStateLocked() TelegramPublicState {
	tg := a.state.Telegram
	configured := strings.TrimSpace(tg.BotToken) != ""
	deepLink := ""
	if configured && strings.TrimSpace(tg.BotUsername) != "" && strings.TrimSpace(tg.PairingCode) != "" {
		deepLink = fmt.Sprintf("https://t.me/%s?start=%s", strings.TrimPrefix(tg.BotUsername, "@"), tg.PairingCode)
	}
	chats := append([]TelegramAuthorizedChat(nil), tg.AuthorizedChats...)
	if chats == nil {
		chats = []TelegramAuthorizedChat{}
	}
	return TelegramPublicState{
		Configured:       configured,
		HasBotToken:      configured,
		BotID:            tg.BotID,
		BotUsername:      tg.BotUsername,
		BotName:          tg.BotName,
		ConnectedAt:      tg.ConnectedAt,
		PairingCode:      tg.PairingCode,
		PairingExpiresAt: tg.PairingExpiresAt,
		DeepLink:         deepLink,
		AuthorizedChats:  chats,
		TwoWayVerified:   tg.TwoWayVerified,
		TwoWayVerifiedAt: tg.TwoWayVerifiedAt,
		LastTestSentAt:   tg.LastTestSentAt,
		LastError:        tg.LastError,
		PollerRunning:    a.isTelegramPollerRunning(),
	}
}

func (a *App) buildNexusTalkPublicConfigLocked() NexusTalkPublicConfig {
	presets := make([]NexusTalkPreset, len(a.state.NexusTalk.Presets))
	copy(presets, a.state.NexusTalk.Presets)
	return NexusTalkPublicConfig{
		Presets:         presets,
		MaxPresets:      MaxNexusTalkPresets,
		DefaultPresetID: a.state.NexusTalk.DefaultPresetID,
		Notifications:   toNotificationsView(a.state.NexusTalk.Notifications),
		ItemCount:       len(a.state.NexusTalk.Items),
	}
}

func generateRandomPairingCode() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%06d", time.Now().UnixNano()%900000+100000)
	}
	n := binary.BigEndian.Uint32(b[:]) % 900000
	return fmt.Sprintf("%06d", n+100000)
}

// ConnectTelegramBot validates a dedicated Nexus bot token, configures bot identity/commands,
// generates a 6-digit pairing code, and starts the long-polling loop.
func (a *App) ConnectTelegramBot(ctx context.Context, rawToken string) (TelegramPublicState, error) {
	token := strings.TrimSpace(rawToken)
	if token == "" {
		return TelegramPublicState{}, fmt.Errorf("Telegram bot token is required")
	}

	me, err := a.telegramGetMe(ctx, token)
	if err != nil {
		return TelegramPublicState{}, err
	}
	if !me.IsBot || strings.TrimSpace(me.Username) == "" {
		return TelegramPublicState{}, fmt.Errorf("token did not return a valid Telegram bot account")
	}
	if !strings.Contains(strings.ToLower(me.Username), "nexus") {
		return TelegramPublicState{}, fmt.Errorf("dedicated bot guard: @%s must contain 'nexus' in its username so existing general-purpose bots are not accidentally reused", me.Username)
	}

	whInfo, err := a.telegramGetWebhookInfo(ctx, token)
	if err != nil {
		return TelegramPublicState{}, fmt.Errorf("failed checking Telegram webhook status: %w", err)
	}
	if strings.TrimSpace(whInfo.URL) != "" {
		return TelegramPublicState{}, fmt.Errorf("bot @%s already has an active external webhook (%s); create a dedicated Nexus bot in @BotFather instead", me.Username, whInfo.URL)
	}

	_, code, upErr := a.telegramGetUpdates(ctx, token, 0, 1, 0)
	if upErr != nil {
		if code == 409 {
			return TelegramPublicState{}, fmt.Errorf("bot @%s returned HTTP 409 Conflict (another poller is already running elsewhere); use a dedicated Nexus bot", me.Username)
		}
		return TelegramPublicState{}, upErr
	}

	a.mu.RLock()
	mdbUser := ""
	if a.state.Profile != nil {
		mdbUser = a.state.Profile.Username
	}
	a.mu.RUnlock()

	a.telegramSetupBotIdentity(ctx, token, mdbUser)

	now := time.Now().UTC()
	pairCode := generateRandomPairingCode()
	pairExp := now.Add(telegramPairingTTL).Format(time.RFC3339)

	a.mu.Lock()
	a.state.Telegram.BotToken = token
	a.state.Telegram.BotID = me.ID
	a.state.Telegram.BotUsername = me.Username
	a.state.Telegram.BotName = "Nexus"
	a.state.Telegram.ConnectedAt = now.Format(time.RFC3339)
	a.state.Telegram.MenuConfiguredAt = now.Format(time.RFC3339)
	a.state.Telegram.PairingCode = pairCode
	a.state.Telegram.PairingExpiresAt = pairExp
	a.state.Telegram.LastError = ""
	a.state.Telegram.TwoWayVerified = false
	a.state.Telegram.TwoWayVerifiedAt = ""
	a.ensureNexusTalkRuleLocked()
	a.cacheEpoch++
	_ = a.saveStateLocked()
	pub := a.buildTelegramPublicStateLocked()
	a.mu.Unlock()

	a.StartTelegramPoller()
	a.writeLog("INFO", "TELEGRAM", fmt.Sprintf("Connected dedicated Telegram bot @%s (id=%d)", me.Username, me.ID), "")
	return pub, nil
}

// DisconnectTelegramBot stops the poller and clears local bot credentials without altering @BotFather.
func (a *App) DisconnectTelegramBot() TelegramPublicState {
	a.StopTelegramPoller()
	a.mu.Lock()
	oldUser := a.state.Telegram.BotUsername
	a.state.Telegram = TelegramConfig{}
	a.state.NexusTalk.PendingRequests = nil
	a.cacheEpoch++
	_ = a.saveStateLocked()
	pub := a.buildTelegramPublicStateLocked()
	a.mu.Unlock()
	a.writeLog("INFO", "TELEGRAM", fmt.Sprintf("Disconnected Telegram bot @%s cleanly", oldUser), "")
	return pub
}

// StartTelegramPairing generates a fresh 6-digit one-time pairing code and deep link.
func (a *App) StartTelegramPairing() (TelegramPublicState, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if strings.TrimSpace(a.state.Telegram.BotToken) == "" {
		return TelegramPublicState{}, fmt.Errorf("connect a Telegram bot token first")
	}
	now := time.Now().UTC()
	a.state.Telegram.PairingCode = generateRandomPairingCode()
	a.state.Telegram.PairingExpiresAt = now.Add(telegramPairingTTL).Format(time.RFC3339)
	a.cacheEpoch++
	_ = a.saveStateLocked()
	return a.buildTelegramPublicStateLocked(), nil
}

// RemoveTelegramAuthorizedChat removes a paired private or group chat ID.
func (a *App) RemoveTelegramAuthorizedChat(chatID int64) TelegramPublicState {
	a.mu.Lock()
	defer a.mu.Unlock()
	kept := make([]TelegramAuthorizedChat, 0, len(a.state.Telegram.AuthorizedChats))
	for _, c := range a.state.Telegram.AuthorizedChats {
		if c.ChatID != chatID {
			kept = append(kept, c)
		}
	}
	a.state.Telegram.AuthorizedChats = kept
	if len(kept) == 0 {
		a.state.Telegram.TwoWayVerified = false
		a.state.Telegram.TwoWayVerifiedAt = ""
	}
	a.cacheEpoch++
	_ = a.saveStateLocked()
	return a.buildTelegramPublicStateLocked()
}

// SendTelegramTestMessage dispatches a Nexus test card with [OK] button; only user confirmation marks two_way_verified=true.
func (a *App) SendTelegramTestMessage(ctx context.Context) (TelegramPublicState, error) {
	a.mu.RLock()
	token := strings.TrimSpace(a.state.Telegram.BotToken)
	chats := append([]TelegramAuthorizedChat(nil), a.state.Telegram.AuthorizedChats...)
	silentAll := a.state.NexusTalk.Notifications.SilentAllMessages != nil && *a.state.NexusTalk.Notifications.SilentAllMessages
	a.mu.RUnlock()

	if token == "" {
		return TelegramPublicState{}, fmt.Errorf("Telegram bot is not connected")
	}
	if len(chats) == 0 {
		return TelegramPublicState{}, fmt.Errorf("no paired Telegram chat yet — pair a private chat or household group first")
	}

	markup := &TelegramInlineKeyboardMarkup{
		InlineKeyboard: [][]TelegramInlineButton{
			{{Text: nexusTalkText("en", "test_btn_ok"), CallbackData: "nt:test_ok"}},
		},
	}
	text := nexusTalkText("en", "test_card")
	var lastErr error
	sentAny := false
	for _, ch := range chats {
		if _, err := a.telegramSendMessage(ctx, token, ch.ChatID, text, silentAll, 0, markup); err != nil {
			lastErr = err
		} else {
			sentAny = true
		}
	}
	if !sentAny && lastErr != nil {
		return TelegramPublicState{}, lastErr
	}

	a.mu.Lock()
	a.state.Telegram.LastTestSentAt = time.Now().UTC().Format(time.RFC3339)
	a.state.Telegram.TwoWayVerified = false
	a.state.Telegram.TwoWayVerifiedAt = ""
	a.state.Telegram.LastError = ""
	a.cacheEpoch++
	_ = a.saveStateLocked()
	pub := a.buildTelegramPublicStateLocked()
	a.mu.Unlock()

	a.writeLog("INFO", "TELEGRAM", "Sent Nexus Talk 2-way verification test message", "")
	return pub, nil
}

// StartTelegramPoller launches the long-polling loop if not already running.
func (a *App) StartTelegramPoller() {
	a.ensureLifecycleInit()
	a.telegramPollMu.Lock()
	if a.telegramPollRunning || !a.hasTelegramBotToken() || a.rootContext().Err() != nil {
		a.telegramPollMu.Unlock()
		return
	}
	stopCh := make(chan struct{})
	a.telegramPollStop = stopCh
	a.telegramPollRunning = true
	a.telegramPollMu.Unlock()

	a.bgWG.Add(1)
	go a.runTelegramPollerLoop(stopCh)
}

// StopTelegramPoller stops any active Telegram long-polling loop cleanly.
func (a *App) StopTelegramPoller() {
	a.telegramPollMu.Lock()
	stopCh := a.telegramPollStop
	a.telegramPollStop = nil
	a.telegramPollRunning = false
	a.telegramPollMu.Unlock()

	if stopCh != nil {
		select {
		case <-stopCh:
		default:
			close(stopCh)
		}
	}
}

func (a *App) runTelegramPollerLoop(stopCh <-chan struct{}) {
	defer a.bgWG.Done()
	defer func() {
		a.telegramPollMu.Lock()
		if a.telegramPollStop == stopCh {
			a.telegramPollStop = nil
			a.telegramPollRunning = false
		}
		a.telegramPollMu.Unlock()
	}()

	rootCtx := a.rootContext()
	for {
		select {
		case <-stopCh:
			return
		case <-rootCtx.Done():
			return
		default:
		}
		if !a.hasTelegramBotToken() {
			return
		}
		ctx, cancel := context.WithTimeout(rootCtx, 35*time.Second)
		err := a.pollTelegramUpdatesOnce(ctx, 25)
		cancel()
		if rootCtx.Err() != nil {
			return
		}

		a.maybeSendTelegramDailySummary(rootCtx)

		if err != nil {
			select {
			case <-stopCh:
				return
			case <-rootCtx.Done():
				return
			case <-time.After(4 * time.Second):
			}
		} else {
			select {
			case <-stopCh:
				return
			case <-rootCtx.Done():
				return
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
}

func isNormalTelegramPollTimeoutMsg(msg string) bool {
	low := strings.ToLower(strings.TrimSpace(msg))
	if low == "" {
		return false
	}
	return strings.Contains(low, "context deadline exceeded") ||
		strings.Contains(low, "context canceled") ||
		strings.Contains(low, "timeout awaiting response headers") ||
		strings.Contains(low, "client.timeout exceeded")
}

func isNormalTelegramPollTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return isNormalTelegramPollTimeoutMsg(err.Error())
}

// pollTelegramUpdatesOnce runs a single getUpdates batch and dispatches updates deterministically.
func (a *App) pollTelegramUpdatesOnce(ctx context.Context, timeoutSec int) error {
	a.mu.RLock()
	token := strings.TrimSpace(a.state.Telegram.BotToken)
	offset := a.state.Telegram.LastUpdateID
	if offset > 0 {
		offset++
	}
	a.mu.RUnlock()
	if token == "" {
		return nil
	}

	updates, code, err := a.telegramGetUpdates(ctx, token, offset, 50, timeoutSec)
	if err != nil {
		if code == 0 && isNormalTelegramPollTimeout(err) {
			a.mu.Lock()
			if a.state.Telegram.LastError != "" && isNormalTelegramPollTimeoutMsg(a.state.Telegram.LastError) {
				a.state.Telegram.LastError = ""
			}
			a.mu.Unlock()
			return nil
		}
		a.mu.Lock()
		a.state.Telegram.LastError = sanitizeCredentialError(err.Error(), token)
		a.mu.Unlock()
		if code == 409 {
			a.writeLog("WARN", "TELEGRAM", "Telegram getUpdates conflict (409); backing off", "")
		} else {
			a.writeLog("WARN", "TELEGRAM", "Telegram getUpdates error", sanitizeCredentialError(err.Error(), token))
		}
		return err
	}

	var maxUpdateID int64
	for _, upd := range updates {
		if upd.UpdateID > maxUpdateID {
			maxUpdateID = upd.UpdateID
		}
		a.processTelegramUpdate(ctx, upd)
	}
	var advancedUpdateID int64
	a.mu.Lock()
	if maxUpdateID > a.state.Telegram.LastUpdateID {
		a.state.Telegram.LastUpdateID = maxUpdateID
		advancedUpdateID = maxUpdateID
	}
	if a.state.Telegram.LastError != "" {
		a.state.Telegram.LastError = ""
	}
	a.mu.Unlock()
	if advancedUpdateID > 0 {
		a.setRuntimeKVAsync("telegram_last_update_id", fmt.Sprintf("%d", advancedUpdateID))
	}
	return nil
}

func (a *App) isTelegramChatAuthorizedLocked(chatID int64) bool {
	for _, ch := range a.state.Telegram.AuthorizedChats {
		if ch.ChatID == chatID {
			return true
		}
	}
	return false
}

func (a *App) authorizeTelegramChatLocked(chat TelegramChat, isAdmin bool) {
	nowStr := time.Now().UTC().Format(time.RFC3339)
	for i := range a.state.Telegram.AuthorizedChats {
		if a.state.Telegram.AuthorizedChats[i].ChatID == chat.ID {
			a.state.Telegram.AuthorizedChats[i].Type = chat.Type
			if chat.Title != "" {
				a.state.Telegram.AuthorizedChats[i].Title = chat.Title
			}
			if chat.Username != "" {
				a.state.Telegram.AuthorizedChats[i].Username = chat.Username
			}
			if chat.FirstName != "" {
				a.state.Telegram.AuthorizedChats[i].FirstName = chat.FirstName
			}
			if isAdmin {
				a.state.Telegram.AuthorizedChats[i].BotIsAdmin = true
			}
			return
		}
	}
	a.state.Telegram.AuthorizedChats = append(a.state.Telegram.AuthorizedChats, TelegramAuthorizedChat{
		ChatID:     chat.ID,
		Type:       chat.Type,
		Title:      chat.Title,
		Username:   chat.Username,
		FirstName:  chat.FirstName,
		PairedAt:   nowStr,
		BotIsAdmin: isAdmin,
	})
}

func (a *App) validateAndConsumePairingCodeLocked(code string) bool {
	trimmed := strings.TrimSpace(code)
	if trimmed == "" || a.state.Telegram.PairingCode == "" {
		return false
	}
	if trimmed != a.state.Telegram.PairingCode {
		return false
	}
	if exp, ok := parseFlexTime(a.state.Telegram.PairingExpiresAt); ok && time.Now().UTC().After(exp) {
		return false
	}
	// Rotate pairing code after use? Keep one-time security: clear code once used.
	a.state.Telegram.PairingCode = ""
	a.state.Telegram.PairingExpiresAt = ""
	a.cacheEpoch++
	return true
}

// shouldSuppressProactiveTelegramLocked checks RespectQuietHours for outgoing background notifications.
func (a *App) shouldSuppressProactiveTelegramLocked(now time.Time) bool {
	if a.state.NexusTalk.Notifications.RespectQuietHours == nil || *a.state.NexusTalk.Notifications.RespectQuietHours {
		return a.isInQuietHoursLocked(now)
	}
	return false
}

func (a *App) shouldSendTelegramSilentlyLocked(isStatusUpdate bool) bool {
	if a.state.NexusTalk.Notifications.SilentAllMessages != nil && *a.state.NexusTalk.Notifications.SilentAllMessages {
		return true
	}
	if isStatusUpdate && (a.state.NexusTalk.Notifications.SilentStatusUpdates == nil || *a.state.NexusTalk.Notifications.SilentStatusUpdates) {
		return true
	}
	return false
}

// sendTelegramToChatOrAll sends a message to targetChatID (or all authorized chats when targetChatID == 0).
func (a *App) sendTelegramToChatOrAll(ctx context.Context, targetChatID int64, text string, isStatusUpdate, isProactive bool, markup *TelegramInlineKeyboardMarkup) (int64, error) {
	a.mu.RLock()
	token := strings.TrimSpace(a.state.Telegram.BotToken)
	if token == "" {
		a.mu.RUnlock()
		return 0, nil
	}
	if isProactive && a.shouldSuppressProactiveTelegramLocked(a.nowUTCLocked()) {
		a.mu.RUnlock()
		return 0, nil
	}
	silent := a.shouldSendTelegramSilentlyLocked(isStatusUpdate)
	var chatIDs []int64
	if targetChatID != 0 {
		if a.isTelegramChatAuthorizedLocked(targetChatID) {
			chatIDs = []int64{targetChatID}
		}
	} else {
		for _, ch := range a.state.Telegram.AuthorizedChats {
			chatIDs = append(chatIDs, ch.ChatID)
		}
	}
	a.mu.RUnlock()

	if len(chatIDs) == 0 {
		return 0, nil
	}
	var firstMsgID int64
	var lastErr error
	for _, cid := range chatIDs {
		msg, err := a.telegramSendMessage(ctx, token, cid, text, silent, 0, markup)
		if err != nil {
			lastErr = err
		} else if firstMsgID == 0 && msg != nil {
			firstMsgID = msg.MessageID
		}
	}
	return firstMsgID, lastErr
}

func (a *App) sendTelegramPhotoToChat(ctx context.Context, targetChatID int64, photoURL, caption string, isStatusUpdate, isProactive bool, replyTo int64, markup *TelegramInlineKeyboardMarkup) (int64, int64, error) {
	a.mu.RLock()
	token := strings.TrimSpace(a.state.Telegram.BotToken)
	if token == "" {
		a.mu.RUnlock()
		return 0, 0, nil
	}
	if isProactive && a.shouldSuppressProactiveTelegramLocked(a.nowUTCLocked()) {
		a.mu.RUnlock()
		return 0, 0, nil
	}
	silent := a.shouldSendTelegramSilentlyLocked(isStatusUpdate)
	var destChat int64
	if targetChatID != 0 && a.isTelegramChatAuthorizedLocked(targetChatID) {
		destChat = targetChatID
	} else if len(a.state.Telegram.AuthorizedChats) > 0 {
		destChat = a.state.Telegram.AuthorizedChats[0].ChatID
	}
	a.mu.RUnlock()

	if destChat == 0 {
		return 0, 0, nil
	}
	if strings.TrimSpace(photoURL) != "" {
		msg, err := a.telegramSendPhoto(ctx, token, destChat, photoURL, caption, silent, replyTo, markup)
		if err == nil && msg != nil {
			return destChat, msg.MessageID, nil
		}
	}
	msg, err := a.telegramSendMessage(ctx, token, destChat, caption, silent, replyTo, markup)
	if err != nil {
		return destChat, 0, err
	}
	if msg == nil {
		return destChat, 0, nil
	}
	return destChat, msg.MessageID, nil
}
