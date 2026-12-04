package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (a *App) registerTelegramRoutes(mux *http.ServeMux) {
	serveLogo := func(w http.ResponseWriter, r *http.Request) {
		pngBytes, err := RenderNexusLogoPNG()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		if r.URL.Query().Get("inline") != "1" {
			w.Header().Set("Content-Disposition", `attachment; filename="nexus-logo-512.png"`)
		}
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write(pngBytes)
	}
	mux.HandleFunc("GET /api/telegram/logo", serveLogo)
	mux.HandleFunc("GET /api/telegram/logo.png", serveLogo)

	mux.HandleFunc("POST /api/telegram/connect", func(w http.ResponseWriter, r *http.Request) {
		if a.isConfirmedFreeTier() {
			http.Error(w, freeTierMutationErrMsg, http.StatusForbidden)
			return
		}
		var body struct {
			BotToken string `json:"bot_token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		pub, err := a.ConnectTelegramBot(ctx, body.BotToken)
		if err != nil {
			code := http.StatusBadRequest
			if strings.Contains(err.Error(), "409") {
				code = http.StatusConflict
			}
			http.Error(w, err.Error(), code)
			return
		}
		a.mu.RLock()
		ntPub := a.buildNexusTalkPublicConfigLocked()
		a.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":         true,
			"telegram":   pub,
			"nexus_talk": ntPub,
		})
	})

	mux.HandleFunc("POST /api/telegram/disconnect", func(w http.ResponseWriter, r *http.Request) {
		pub := a.DisconnectTelegramBot()
		a.mu.RLock()
		ntPub := a.buildNexusTalkPublicConfigLocked()
		a.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":         true,
			"telegram":   pub,
			"nexus_talk": ntPub,
		})
	})

	mux.HandleFunc("POST /api/telegram/pairing/start", func(w http.ResponseWriter, r *http.Request) {
		pub, err := a.StartTelegramPairing()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":       true,
			"telegram": pub,
		})
	})

	mux.HandleFunc("GET /api/telegram/qr", func(w http.ResponseWriter, r *http.Request) {
		a.mu.RLock()
		pub := a.buildTelegramPublicStateLocked()
		a.mu.RUnlock()
		target := pub.DeepLink
		if target == "" {
			http.Error(w, "No active pairing deep link", http.StatusNotFound)
			return
		}
		if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("format")), "svg") {
			svg, err := GenerateQRCodeSVG(target)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(svg))
			return
		}
		pngBytes, err := GenerateQRCodePNG(target)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(pngBytes)
	})

	mux.HandleFunc("GET /api/telegram/pairing/qr.svg", func(w http.ResponseWriter, r *http.Request) {
		a.mu.RLock()
		pub := a.buildTelegramPublicStateLocked()
		a.mu.RUnlock()
		target := pub.DeepLink
		if target == "" {
			http.Error(w, "No active pairing deep link", http.StatusNotFound)
			return
		}
		svg, err := GenerateQRCodeSVG(target)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_, _ = w.Write([]byte(svg))
	})

	mux.HandleFunc("DELETE /api/telegram/chats", func(w http.ResponseWriter, r *http.Request) {
		rawID := strings.TrimSpace(r.URL.Query().Get("chat_id"))
		chatID, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil || chatID == 0 {
			http.Error(w, "invalid chat_id", http.StatusBadRequest)
			return
		}
		pub := a.RemoveTelegramAuthorizedChat(chatID)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":       true,
			"telegram": pub,
		})
	})

	mux.HandleFunc("POST /api/telegram/test", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		pub, err := a.SendTelegramTestMessage(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":       true,
			"telegram": pub,
		})
	})

	mux.HandleFunc("PUT /api/nexus-talk/config", func(w http.ResponseWriter, r *http.Request) {
		if a.isConfirmedFreeTier() {
			http.Error(w, freeTierMutationErrMsg, http.StatusForbidden)
			return
		}
		var body struct {
			DefaultPresetID *string `json:"default_preset_id"`
			Notifications   *struct {
				NotifyNewDownload     *bool `json:"notify_new_download"`
				NotifyFailed          *bool `json:"notify_failed"`
				NotifyDeletionWarning *bool `json:"notify_deletion_warning"`
				NotifyDailySummary    *bool `json:"notify_daily_summary"`
				RespectQuietHours     *bool `json:"respect_quiet_hours"`
				SilentStatusUpdates   *bool `json:"silent_status_updates"`
				SilentAllMessages     *bool `json:"silent_all_messages"`
			} `json:"notifications"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		a.mu.Lock()
		if body.DefaultPresetID != nil {
			a.state.NexusTalk.DefaultPresetID = strings.TrimSpace(*body.DefaultPresetID)
		}
		if body.Notifications != nil {
			n := &a.state.NexusTalk.Notifications
			normalizeNexusTalkNotificationsLocked(n)
			if body.Notifications.NotifyNewDownload != nil {
				n.NotifyNewDownload = boolPtr(*body.Notifications.NotifyNewDownload)
			}
			if body.Notifications.NotifyFailed != nil {
				n.NotifyFailed = boolPtr(*body.Notifications.NotifyFailed)
			}
			if body.Notifications.NotifyDeletionWarning != nil {
				n.NotifyDeletionWarning = boolPtr(*body.Notifications.NotifyDeletionWarning)
			}
			if body.Notifications.NotifyDailySummary != nil {
				n.NotifyDailySummary = boolPtr(*body.Notifications.NotifyDailySummary)
			}
			if body.Notifications.RespectQuietHours != nil {
				n.RespectQuietHours = boolPtr(*body.Notifications.RespectQuietHours)
			}
			if body.Notifications.SilentStatusUpdates != nil {
				n.SilentStatusUpdates = boolPtr(*body.Notifications.SilentStatusUpdates)
			}
			if body.Notifications.SilentAllMessages != nil {
				n.SilentAllMessages = boolPtr(*body.Notifications.SilentAllMessages)
			}
		}
		a.cacheEpoch++
		rawState, err := a.serializeStateLocked()
		ntPub := a.buildNexusTalkPublicConfigLocked()
		a.mu.Unlock()
		if err == nil {
			err = a.writeSerializedState(rawState)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":         true,
			"nexus_talk": ntPub,
		})
	})

	handlePresetSave := func(w http.ResponseWriter, r *http.Request) {
		if a.isConfirmedFreeTier() {
			http.Error(w, freeTierMutationErrMsg, http.StatusForbidden)
			return
		}
		var req NexusTalkPreset
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		saved, err := a.SaveNexusTalkPreset(ctx, req)
		if err != nil {
			code := http.StatusBadRequest
			if strings.Contains(err.Error(), "Radarr HTTP") || strings.Contains(err.Error(), "dial") {
				code = http.StatusBadGateway
			}
			http.Error(w, err.Error(), code)
			return
		}
		a.mu.RLock()
		ntPub := a.buildNexusTalkPublicConfigLocked()
		radCfg := a.state.Radarr
		a.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":         true,
			"preset":     saved,
			"nexus_talk": ntPub,
			"radarr":     toPublicArrConfigForKind("radarr", radCfg, a.getArrProbeResult("radarr")),
		})
	}
	mux.HandleFunc("POST /api/nexus-talk/presets", handlePresetSave)
	mux.HandleFunc("PUT /api/nexus-talk/presets", handlePresetSave)

	mux.HandleFunc("DELETE /api/nexus-talk/presets", func(w http.ResponseWriter, r *http.Request) {
		if a.isConfirmedFreeTier() {
			http.Error(w, freeTierMutationErrMsg, http.StatusForbidden)
			return
		}
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		profDel, reason, err := a.DeleteNexusTalkPreset(ctx, id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		a.mu.RLock()
		ntPub := a.buildNexusTalkPublicConfigLocked()
		radCfg := a.state.Radarr
		a.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":              true,
			"profile_deleted": profDel,
			"skip_reason":     reason,
			"nexus_talk":      ntPub,
			"radarr":          toPublicArrConfigForKind("radarr", radCfg, a.getArrProbeResult("radarr")),
		})
	})

	mux.HandleFunc("POST /api/nexus-talk/presets/reorder", func(w http.ResponseWriter, r *http.Request) {
		if a.isConfirmedFreeTier() {
			http.Error(w, freeTierMutationErrMsg, http.StatusForbidden)
			return
		}
		var body struct {
			IDs []string `json:"ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := a.ReorderNexusTalkPresets(body.IDs); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		a.mu.RLock()
		ntPub := a.buildNexusTalkPublicConfigLocked()
		a.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":         true,
			"nexus_talk": ntPub,
		})
	})

	mux.HandleFunc("GET /api/nexus-talk/providers", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"providers": a.ensureShareRegistry().ListProviderInfo(),
		})
	})

	mux.HandleFunc("POST /api/nexus-talk/sync", func(w http.ResponseWriter, r *http.Request) {
		if a.isConfirmedFreeTier() {
			http.Error(w, freeTierMutationErrMsg, http.StatusForbidden)
			return
		}
		a.enqueueJob(JobRequest{Kind: "sync", SingleListID: NexusTalkListID, Trigger: "manual"})
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"ok":true}`)
	})
}
