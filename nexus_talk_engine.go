package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

func newNexusTalkShortID(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

func parseRadarrTimeLeft(raw string) (time.Duration, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	// Format from Radarr queue is typically "HH:MM:SS" or "D.HH:MM:SS" or "MM:SS"
	days := 0
	if dotIdx := strings.Index(s, "."); dotIdx > 0 {
		if d, err := strconv.Atoi(s[:dotIdx]); err == nil && d >= 0 {
			days = d
			s = s[dotIdx+1:]
		}
	}
	parts := strings.Split(s, ":")
	if len(parts) == 3 {
		h, eh := strconv.Atoi(parts[0])
		m, em := strconv.Atoi(parts[1])
		sec, es := strconv.Atoi(parts[2])
		if eh == nil && em == nil && es == nil {
			return time.Duration(days)*24*time.Hour + time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(sec)*time.Second, true
		}
	} else if len(parts) == 2 {
		m, em := strconv.Atoi(parts[0])
		sec, es := strconv.Atoi(parts[1])
		if em == nil && es == nil {
			return time.Duration(m)*time.Minute + time.Duration(sec)*time.Second, true
		}
	}
	return 0, false
}

// ComputeOrderDeliveryETALocal calculates the estimated local wall-clock delivery time (HH:MM)
// from live Radarr queue timeleft or measured download rate after ~1 minute of downloading.
func ComputeOrderDeliveryETALocal(now time.Time, dlStartedAt time.Time, progressPct float64, timeLeft string, loc *time.Location) (string, bool) {
	if loc == nil {
		loc = time.Local
	}
	if d, ok := parseRadarrTimeLeft(timeLeft); ok && d > 0 {
		return now.Add(d).In(loc).Format("15:04"), true
	}
	if !dlStartedAt.IsZero() && progressPct > 0.5 && progressPct < 100.0 {
		elapsed := now.Sub(dlStartedAt)
		if elapsed > 0 {
			remSec := elapsed.Seconds() * (100.0 - progressPct) / progressPct
			if remSec > 0 && remSec < 7*24*3600 {
				return now.Add(time.Duration(remSec * float64(time.Second))).In(loc).Format("15:04"), true
			}
		}
	}
	return "", false
}

func formatBytesCompactGB(b int64) string {
	if b <= 0 {
		return ""
	}
	gb := float64(b) / (1024 * 1024 * 1024)
	if gb >= 1.0 {
		return fmt.Sprintf("%.1f GB", gb)
	}
	mb := float64(b) / (1024 * 1024)
	return fmt.Sprintf("%.0f MB", mb)
}

func formatMinutesOrDuration(d time.Duration) string {
	if d < time.Minute {
		s := int(d.Seconds())
		if s < 1 {
			s = 1
		}
		return fmt.Sprintf("%ds", s)
	}
	m := int(d.Minutes() + 0.5)
	if m < 60 {
		return fmt.Sprintf("%dm", m)
	}
	h := m / 60
	rem := m % 60
	if rem == 0 {
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh %dm", h, rem)
}

func extractPosterFromRadarrLookup(lm *radarrLookupMovie) string {
	if lm == nil {
		return ""
	}
	if strings.TrimSpace(lm.RemotePoster) != "" {
		return strings.TrimSpace(lm.RemotePoster)
	}
	if len(lm.Images) > 0 {
		var imgs []struct {
			CoverType string `json:"coverType"`
			RemoteURL string `json:"remoteUrl"`
			URL       string `json:"url"`
		}
		if json.Unmarshal(lm.Images, &imgs) == nil {
			for _, im := range imgs {
				if strings.EqualFold(im.CoverType, "poster") {
					if strings.HasPrefix(im.RemoteURL, "http") {
						return im.RemoteURL
					}
					if strings.HasPrefix(im.URL, "http") {
						return im.URL
					}
				}
			}
		}
	}
	return ""
}

func extractRatingFromRadarrLookup(lm *radarrLookupMovie) float64 {
	if lm == nil || len(lm.Ratings) == 0 {
		return 0
	}
	var ratings map[string]struct {
		Value float64 `json:"value"`
	}
	if json.Unmarshal(lm.Ratings, &ratings) == nil {
		if r, ok := ratings["imdb"]; ok && r.Value > 0 {
			return r.Value
		}
		if r, ok := ratings["tmdb"]; ok && r.Value > 0 {
			return r.Value
		}
	}
	return 0
}

// --- Preset Management (up to 10 Presets) ---

// SaveNexusTalkPreset creates or updates one of up to 10 Nexus Talk presets.
// In "custom" mode, creates or updates the dedicated "Nexus Talk - <Name>" Quality Profile in Radarr.
func (a *App) SaveNexusTalkPreset(ctx context.Context, incoming NexusTalkPreset) (NexusTalkPreset, error) {
	name := strings.TrimSpace(incoming.Name)
	if name == "" {
		return NexusTalkPreset{}, fmt.Errorf("preset name is required")
	}
	if len([]rune(name)) > 40 {
		name = string([]rune(name)[:40])
	}
	mode := strings.ToLower(strings.TrimSpace(incoming.ProfileMode))
	if mode != "custom" {
		mode = "existing"
	}

	a.mu.RLock()
	radarrCfg := a.state.Radarr
	existingCount := len(a.state.NexusTalk.Presets)
	var prevPreset *NexusTalkPreset
	for i := range a.state.NexusTalk.Presets {
		if incoming.ID != "" && a.state.NexusTalk.Presets[i].ID == incoming.ID {
			cp := a.state.NexusTalk.Presets[i]
			prevPreset = &cp
			break
		}
	}
	a.mu.RUnlock()

	if prevPreset == nil && existingCount >= MaxNexusTalkPresets {
		return NexusTalkPreset{}, fmt.Errorf("maximum of %d Nexus Talk presets reached", MaxNexusTalkPresets)
	}

	rootFolder := strings.TrimSpace(incoming.RootFolder)
	if rootFolder == "" {
		rootFolder = strings.TrimSpace(radarrCfg.DefaultRootFolder)
	}

	out := NexusTalkPreset{
		ID:                strings.TrimSpace(incoming.ID),
		Name:              name,
		RootFolder:        rootFolder,
		ProfileMode:       mode,
		RadarrProfileID:   incoming.RadarrProfileID,
		RadarrProfileName: strings.TrimSpace(incoming.RadarrProfileName),
		MinQuality:        strings.TrimSpace(incoming.MinQuality),
		MaxQuality:        strings.TrimSpace(incoming.MaxQuality),
		AllowUpgrades:     incoming.AllowUpgrades,
		CopyFromProfileID: incoming.CopyFromProfileID,
		SonarrProfileID:   incoming.SonarrProfileID,
		SonarrRootFolder:  strings.TrimSpace(incoming.SonarrRootFolder),
	}
	if out.ID == "" {
		out.ID = newNexusTalkShortID("preset")
	}

	if mode == "custom" {
		if out.MinQuality == "" || out.MaxQuality == "" {
			return NexusTalkPreset{}, fmt.Errorf("min_quality and max_quality are required for custom presets")
		}
		existingProfileID := 0
		if prevPreset != nil && prevPreset.ProfileMode == "custom" {
			existingProfileID = prevPreset.RadarrProfileID
		}
		trace := a.StartRunTrace("NEXUS_TALK", "preset_profile_build", false)
		built, err := a.buildOrUpdateNamedRadarrProfile(ctx, trace, "Nexus Talk - "+out.Name, existingProfileID, RadarrProfileBuildRequest{
			MinQuality:        out.MinQuality,
			MaxQuality:        out.MaxQuality,
			AllowUpgrades:     out.AllowUpgrades,
			CopyFromProfileID: out.CopyFromProfileID,
		})
		if err != nil {
			trace.Finish("Failed building custom Nexus Talk Radarr profile", err)
			return NexusTalkPreset{}, err
		}
		trace.Finish(fmt.Sprintf("Saved Radarr quality profile %q (id=%d)", built.Name, built.ID), nil)
		out.RadarrProfileID = built.ID
		out.RadarrProfileName = built.Name
	} else {
		if out.RadarrProfileID <= 0 {
			out.RadarrProfileID = radarrCfg.DefaultQualityProfileID
		}
		if out.RadarrProfileID <= 0 {
			return NexusTalkPreset{}, fmt.Errorf("select a Radarr Quality Profile")
		}
		if probe := a.getArrProbeResult("radarr"); probe != nil {
			for _, qp := range probe.QualityProfiles {
				if qp.ID == out.RadarrProfileID {
					out.RadarrProfileName = qp.Name
					break
				}
			}
		}
	}

	a.mu.Lock()
	replaced := false
	for i := range a.state.NexusTalk.Presets {
		if a.state.NexusTalk.Presets[i].ID == out.ID {
			out.Order = i + 1
			a.state.NexusTalk.Presets[i] = out
			replaced = true
			break
		}
	}
	if !replaced {
		out.Order = len(a.state.NexusTalk.Presets) + 1
		a.state.NexusTalk.Presets = append(a.state.NexusTalk.Presets, out)
	}
	if a.state.NexusTalk.DefaultPresetID == "" {
		a.state.NexusTalk.DefaultPresetID = out.ID
	}
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()

	a.writeLog("INFO", "NEXUS_TALK", fmt.Sprintf("Saved Nexus Talk preset %q (mode=%s, profile_id=%d, root=%s)", out.Name, out.ProfileMode, out.RadarrProfileID, out.RootFolder), "")
	return out, nil
}

// DeleteNexusTalkPreset removes a preset and cleans up its "Nexus Talk - <Name>" Radarr profile if unused.
func (a *App) DeleteNexusTalkPreset(ctx context.Context, presetID string) (bool, string, error) {
	id := strings.TrimSpace(presetID)
	if id == "" {
		return false, "", fmt.Errorf("preset id is required")
	}
	a.mu.Lock()
	var removed *NexusTalkPreset
	kept := make([]NexusTalkPreset, 0, len(a.state.NexusTalk.Presets))
	for _, p := range a.state.NexusTalk.Presets {
		if p.ID == id {
			cp := p
			removed = &cp
			continue
		}
		p.Order = len(kept) + 1
		kept = append(kept, p)
	}
	if removed == nil {
		a.mu.Unlock()
		return false, "", fmt.Errorf("preset %q not found", id)
	}
	a.state.NexusTalk.Presets = kept
	if a.state.NexusTalk.DefaultPresetID == id {
		if len(kept) > 0 {
			a.state.NexusTalk.DefaultPresetID = kept[0].ID
		} else {
			a.state.NexusTalk.DefaultPresetID = ""
		}
	}
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()

	var profileDeleted bool
	var skipReason string
	if removed.ProfileMode == "custom" && removed.RadarrProfileID > 0 {
		trace := a.StartRunTrace("NEXUS_TALK", "preset_profile_cleanup", false)
		delOK, reason, err := a.DeleteRadarrQualityProfileIfUnused(ctx, trace, removed.RadarrProfileID, id)
		profileDeleted = delOK
		skipReason = reason
		if err != nil {
			trace.Warn("Failed deleting unused Nexus Talk Radarr profile", err.Error())
		}
		trace.Finish("Preset deletion cleanup complete", nil)
	}
	a.writeLog("INFO", "NEXUS_TALK", fmt.Sprintf("Deleted Nexus Talk preset %q (radarr_profile_deleted=%v, note=%s)", removed.Name, profileDeleted, skipReason), "")
	return profileDeleted, skipReason, nil
}

// ReorderNexusTalkPresets reorders presets according to the ordered ID list.
func (a *App) ReorderNexusTalkPresets(ids []string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	byID := make(map[string]NexusTalkPreset, len(a.state.NexusTalk.Presets))
	for _, p := range a.state.NexusTalk.Presets {
		byID[p.ID] = p
	}
	var reordered []NexusTalkPreset
	seen := make(map[string]bool)
	for _, id := range ids {
		if p, ok := byID[id]; ok && !seen[id] {
			seen[id] = true
			p.Order = len(reordered) + 1
			reordered = append(reordered, p)
		}
	}
	for _, p := range a.state.NexusTalk.Presets {
		if !seen[p.ID] {
			p.Order = len(reordered) + 1
			reordered = append(reordered, p)
		}
	}
	a.state.NexusTalk.Presets = reordered
	a.cacheEpoch++
	return a.saveStateLocked()
}

func (a *App) resolveJustDownloadTargetLocked() (profileID int, rootFolder string, preset *NexusTalkPreset, err error) {
	radarrCfg := a.state.Radarr
	presets := a.state.NexusTalk.Presets
	var chosen *NexusTalkPreset
	if a.state.NexusTalk.DefaultPresetID != "" {
		for i := range presets {
			if presets[i].ID == a.state.NexusTalk.DefaultPresetID {
				cp := presets[i]
				chosen = &cp
				break
			}
		}
	}
	if chosen == nil && len(presets) > 0 {
		cp := presets[0]
		chosen = &cp
	}
	if chosen != nil {
		pid := chosen.RadarrProfileID
		if pid <= 0 {
			pid = radarrCfg.DefaultQualityProfileID
		}
		rf := strings.TrimSpace(chosen.RootFolder)
		if rf == "" {
			rf = strings.TrimSpace(radarrCfg.DefaultRootFolder)
		}
		if pid > 0 && rf != "" {
			return pid, rf, chosen, nil
		}
	}
	if radarrCfg.DefaultQualityProfileID <= 0 || strings.TrimSpace(radarrCfg.DefaultRootFolder) == "" {
		return 0, "", chosen, fmt.Errorf("missing Radarr Quality Profile or Root Folder")
	}
	return radarrCfg.DefaultQualityProfileID, strings.TrimSpace(radarrCfg.DefaultRootFolder), chosen, nil
}

// --- Incoming Update Routing & Interactive 2-Way Chat ---

var (
	pairingCommandRe  = regexp.MustCompile(`(?i)^(?:/start(?:@[A-Za-z0-9_]+)?|/pair(?:@[A-Za-z0-9_]+)?)\s+(\d{6})\b`)
	bareSixDigitsRe   = regexp.MustCompile(`^\s*(\d{6})\s*$`)
	runListCommandRe  = regexp.MustCompile(`(?i)^(?:/run(?:@[A-Za-z0-9_]+)?\s+#?(\d+)|run\s+list\s+#?(\d+))$`)
)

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
		_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Starting Automate pass…", false)
		_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
		if target == "all" {
			a.handleTelegramRunAllCommand(ctx, chatID)
		} else {
			lid, _ := strconv.Atoi(target)
			a.handleTelegramRunListCommand(ctx, chatID, lid)
		}
	case "wl":
		_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
		_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Adding to Watchlist…", false)
		a.executePendingAction(ctx, chatID, target, "watchlist", "")
	case "jdl":
		_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
		_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "Starting quick download…", false)
		a.executePendingAction(ctx, chatID, target, "justdownload", "")
	case "dl":
		_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
		_ = a.telegramAnswerCallbackQuery(ctx, token, cq.ID, "", false)
		a.executePendingAction(ctx, chatID, target, "download", "")
	case "preset":
		if len(parts) < 4 {
			_ = a.telegramEditMessageReplyMarkup(ctx, token, chatID, msgID, nil)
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

	// 6. Deterministic bot commands & natural shortcuts.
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
	case "/download", "/justdownload", "/watchlist":
		act := strings.TrimPrefix(cmdHead, "/")
		urls := extractURLsFromMessage(msg)
		if len(urls) > 0 {
			a.handleIncomingShareURL(ctx, chatID, msg.MessageID, urls[0], text, act)
			return
		}
		if cmdArg != "" {
			a.handleSearchTitleRequest(ctx, chatID, msg.MessageID, cmdArg, act)
			return
		}
		if pending := a.findPendingRequestForChat(chatID, msg.ReplyToMessage); pending != nil {
			a.executePendingAction(ctx, chatID, pending.ID, act, "")
			return
		}
		if act == "justdownload" {
			a.mu.Lock()
			if a.state.NexusTalk.ChatPromptModes == nil {
				a.state.NexusTalk.ChatPromptModes = make(map[string]string)
			}
			a.state.NexusTalk.ChatPromptModes[chatKey] = "justdownload"
			_ = a.saveStateLocked()
			a.mu.Unlock()
			markup := &TelegramInlineKeyboardMarkup{
				InlineKeyboard: [][]TelegramInlineButton{
					{{Text: nexusTalkText("en", "btn_cancel"), CallbackData: "nt:prompt_cancel:justdownload"}},
				},
			}
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "prompt_justdownload"), false, false, markup)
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

	// Check interactive follow-up mode from bare /search or /justdownload.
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
	if promptMode == "justdownload" {
		if urls := extractURLsFromMessage(msg); len(urls) > 0 {
			a.handleIncomingShareURL(ctx, chatID, msg.MessageID, urls[0], text, "justdownload")
			return
		}
		a.handleSearchTitleRequest(ctx, chatID, msg.MessageID, strings.TrimSpace(text), "justdownload")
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
	a.mu.RLock()
	defer a.mu.RUnlock()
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
	ref := &ResolvedMediaRef{
		ProviderID:   "search",
		ProviderName: "Nexus Search",
		MediaType:    "movie",
		Title:        strings.TrimSpace(query),
	}
	if t, y := parseTitleAndYearFromText(query); t != "" {
		ref.Title = t
		ref.Year = y
	}
	req := a.enrichResolvedMediaRef(ctx, ref)
	if req.TMDBID == 0 && req.IMDBID == "" && req.Title == "" {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_lookup_failed", escapeTelegramHTML(query)), false, false, nil)
		return
	}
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
		trace := a.StartRunTrace("NEXUS_TALK", "radarr_lookup", false)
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
		lines = append(lines, nexusTalkText("en", "preview_in_silo"))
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
			TelegramInlineButton{Text: nexusTalkText("en", "btn_justdownload"), CallbackData: "nt:jdl:" + req.ID},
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

	case "justdownload":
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
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "status_already_silo", escapeTelegramHTML(label)), false, false, nil)
		a.upsertNexusTalkItem(req, preset, AutomateOrderStatusComplete, 0)
		return
	}

	trace := a.StartRunTrace("NEXUS_TALK", "order_movie", false)
	if req.TMDBID <= 0 {
		trace.Finish("Missing TMDB ID for Nexus Talk order", fmt.Errorf("missing tmdb_id"))
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_lookup_failed", escapeTelegramHTML(label)), false, false, nil)
		return
	}

	radarrIdx, _ := a.fetchRadarrMovieIndex(ctx, trace, radarrCfg)
	if existing, ok := radarrIdx[req.TMDBID]; ok {
		if existing.HasFile {
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "status_already_silo", escapeTelegramHTML(label)), false, false, nil)
			a.upsertNexusTalkItem(req, preset, AutomateOrderStatusComplete, existing.ID)
			trace.Finish("Movie already has file in Radarr", nil)
			return
		}
		_ = a.triggerRadarrMoviesSearch(ctx, trace, radarrCfg, existing.ID)
		a.recordNexusTalkOrderLifecycle(chatID, req, preset, existing.ID)
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "status_searching", escapeTelegramHTML(label)), true, false, nil)
		a.wakeOrderMonitor()
		trace.Finish("Triggered MoviesSearch for existing Radarr movie", nil)
		return
	}

	lookup, err := a.lookupRadarrMovieByTMDB(ctx, trace, radarrCfg, req.TMDBID)
	if err != nil {
		trace.Finish("Radarr TMDB lookup failed", err)
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_lookup_failed", escapeTelegramHTML(err.Error())), false, false, nil)
		return
	}

	tagID, tagErr := a.ensureArrTag(ctx, trace, "Radarr", radarrCfg, AutomateTagLabel)
	if tagErr != nil {
		trace.Finish("Failed ensuring nexus-automate tag", tagErr)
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

	a.recordNexusTalkOrderLifecycle(chatID, req, preset, created.ID)
	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "status_searching", escapeTelegramHTML(label)), true, false, nil)
	a.wakeOrderMonitor()
	trace.Finish(fmt.Sprintf("Ordered %s via Nexus Talk", label), nil)
}

func (a *App) recordNexusTalkOrderLifecycle(chatID int64, req NexusTalkPendingRequest, preset *NexusTalkPreset, radarrMovieID int) {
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

	a.mu.Lock()
	a.ensureNexusTalkRuleLocked()
	a.recordAutomateOrderLifecycleLocked(AutomateOrderRecord{
		ListID:                    NexusTalkListID,
		AutomateID:                0,
		CycleID:                   "nexustalk-" + newNexusTalkShortID("ord"),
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
	}, now)
	a.upsertNexusTalkItemLocked(req, preset, AutomateOrderStatusSearching, radarrMovieID, nowStr)
	a.appendAutomateHistoryLocked(now, "ordered", NexusTalkListID, "Nexus Talk", req.Title, req.Year, req.TMDBID, fmt.Sprintf("Requested via Nexus Talk (%s)", presetName), false)
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()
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
		// Measure ~1 minute after download starts (50s threshold) so speed & ETA stabilize.
		if now.UTC().Sub(dlStart) < 50*time.Second {
			return
		}
		etaStr, hasETA := ComputeOrderDeliveryETALocal(now, dlStart, ord.ProgressPct, ord.TimeLeft, tzLoc)
		if !hasETA {
			return
		}
		ord.NexusTalkETASent = true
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
		_ = a.saveStateLocked()
		a.mu.Unlock()
		durStr := "1m"
		if ordAt, ok := parseFlexTime(ord.OrderedAt); ok {
			durStr = formatMinutesOrDuration(now.UTC().Sub(ordAt.UTC()))
		}
		_, _ = a.sendTelegramToChatOrAll(ctx, targetChat, nexusTalkText("en", "status_ready", escapeTelegramHTML(label), escapeTelegramHTML(durStr)), true, false, nil)

		a.sendNexusTalkDeliveredPosterCard(ctx, ord)
		a.invalidateSiloMovieLookupCache()
		a.enqueueJob(JobRequest{Kind: "sync", SingleListID: NexusTalkListID, Trigger: "nexus_talk_delivered"})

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
	a.mu.Lock()
	for i := range a.state.AutomateOrders {
		if a.state.AutomateOrders[i].TMDBID == tmdbID {
			a.state.AutomateOrders[i].ProtectedKeep = true
			title = formatMovieTitleYear(a.state.AutomateOrders[i].Title, a.state.AutomateOrders[i].Year)
		}
	}
	for i := range a.state.NexusTalk.Items {
		if a.state.NexusTalk.Items[i].TMDBID == tmdbID {
			a.state.NexusTalk.Items[i].ProtectedKeep = true
			title = formatMovieTitleYear(a.state.NexusTalk.Items[i].Title, a.state.NexusTalk.Items[i].Year)
		}
	}
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()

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
		if ord.TMDBID == tmdbID {
			title = formatMovieTitleYear(ord.Title, ord.Year)
			if ord.RadarrMovieID > 0 {
				radarrMovieID = ord.RadarrMovieID
			}
			break
		}
	}
	a.mu.RUnlock()

	trace := a.StartRunTrace("NEXUS_TALK", "telegram_delete", false)
	if !radarrCfg.Enabled || NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" {
		trace.Finish("Radarr not configured for delete", fmt.Errorf("radarr disabled"))
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "err_radarr_disabled"), false, false, nil)
		return
	}

	_, nexusTagID, tagErr := a.fetchRadarrTagsMap(ctx, trace, radarrCfg)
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

	if targetMov != nil {
		if nexusTagID <= 0 || !hasArrTag(targetMov.Tags, nexusTagID) {
			trace.Warn("Refused Telegram delete without nexus-automate tag", fmt.Sprintf("tmdb=%d radarrId=%d", tmdbID, targetMov.ID))
			trace.Finish("Refused untagged delete", nil)
			_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "delete_missing_tag", escapeTelegramHTML(title)), false, false, nil)
			return
		}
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
	for i := range a.state.AutomateOrders {
		if a.state.AutomateOrders[i].TMDBID == tmdbID {
			a.state.AutomateOrders[i].Status = AutomateOrderStatusDeleted
			a.state.AutomateOrders[i].StatusDetail = fmt.Sprintf("Deleted %s via Telegram", title)
			a.state.AutomateOrders[i].CompletedAt = nowStr
			a.state.AutomateOrders[i].UpdatedAt = nowStr
		}
	}
	a.appendAutomateHistoryLocked(now, "deleted", NexusTalkListID, "Nexus Talk", title, 0, tmdbID, "Deleted via Telegram sofa control", false)
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()

	if hasSilo {
		a.invalidateSiloMovieLookupCache()
		_ = a.triggerSiloLibraryScan(ctx, trace)
		a.enqueueJob(JobRequest{Kind: "sync", SingleListID: NexusTalkListID, Trigger: "nexus_talk_delete"})
	}

	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, nexusTalkText("en", "deleted_confirmed", escapeTelegramHTML(title)), false, false, nil)
	trace.Finish(fmt.Sprintf("Deleted %s via Telegram", title), nil)
}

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
		if !isAutomateOrderActiveStatus(o.Status) || isSimulatedOrderRecord(o) {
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
			when = ts.In(tzLoc).Format("15:04")
		}
		parts = append(parts, fmt.Sprintf("\n🗓 <b>Next Scheduled Job</b>\n• #%d <b>%s</b> at %s (~%d orders)", forecast.NextJob.AutomateID, escapeTelegramHTML(forecast.NextJob.ListName), escapeTelegramHTML(when), forecast.NextJob.EstimatedDownloads))
	}
	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, strings.Join(parts, "\n"), false, false, nil)
}

func (a *App) handleTelegramRecentCommand(ctx context.Context, chatID int64) {
	a.mu.RLock()
	var completed []AutomateOrderRecord
	for _, o := range a.state.AutomateOrders {
		if isAutomateOrderCompleteStatus(o.Status) && !isSimulatedOrderRecord(o) {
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
	trace := a.StartRunTrace("NEXUS_TALK", "telegram_queue", false)
	qItems, err := a.fetchRadarrQueue(ctx, trace, radarrCfg)
	trace.Finish("Fetched Radarr queue", err)
	if err != nil {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, "⚠️ Could not read Radarr queue: "+escapeTelegramHTML(err.Error()), false, false, nil)
		return
	}
	// 100% Nexus-exclusive: only show queue items belonging to Nexus-managed orders.
	var lines []string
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
		tl := ""
		if dlStart, okDL := parseFlexTime(ord.NexusTalkDownloadStartedAt); okDL {
			if etaClock, okETA := ComputeOrderDeliveryETALocal(now, dlStart, pct, qi.TimeLeft, tzLoc); okETA {
				tl = " · ETA " + escapeTelegramHTML(etaClock)
			}
		} else if rem := strings.TrimSpace(qi.TimeLeft); rem != "" {
			tl = " · ETA " + escapeTelegramHTML(rem)
		}
		lines = append(lines, fmt.Sprintf("• ⬇️ <b>%s</b>%s — %.0f%%%s", escapeTelegramHTML(displayTitle), qBadge, pct, tl))
	}
	if len(lines) == 0 {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, "📥 No active Nexus downloads in Radarr queue.", false, false, nil)
		return
	}
	_, _ = a.sendTelegramToChatOrAll(ctx, chatID, "📥 <b>Nexus Radarr Queue</b>\n"+strings.Join(lines, "\n"), false, false, nil)
}

func (a *App) handleTelegramPresetsCommand(ctx context.Context, chatID int64) {
	a.mu.RLock()
	presets := append([]NexusTalkPreset(nil), a.state.NexusTalk.Presets...)
	defID := a.state.NexusTalk.DefaultPresetID
	a.mu.RUnlock()
	if len(presets) == 0 {
		_, _ = a.sendTelegramToChatOrAll(ctx, chatID, "🎛 No custom presets configured yet — using Radarr defaults for <code>/justdownload</code>.", false, false, nil)
		return
	}
	var lines []string
	for i, p := range presets {
		defBadge := ""
		if p.ID == defID {
			defBadge = " ⭐ <i>(/justdownload default)</i>"
		}
		lines = append(lines, fmt.Sprintf("%d. <b>%s</b> — %s%s", i+1, escapeTelegramHTML(p.Name), escapeTelegramHTML(p.RadarrProfileName), defBadge))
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
