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

const freeTierMutationErrMsg = "MDBList Free tier is not supported in Nexus. Please upgrade to a Supporter tier (Basic, Standard, Plus, or VIP)."

func (a *App) registerAutomateRoutes(mux *http.ServeMux) {
	type arrConfigPatch struct {
		Enabled                 *bool   `json:"enabled"`
		URL                     *string `json:"url"`
		AllowInsecureSSL        *bool   `json:"allow_insecure_ssl"`
		APIKey                  *string `json:"api_key"`
		ClearAPIKey             bool    `json:"clear_api_key"`
		DefaultQualityProfileID *int    `json:"default_quality_profile_id"`
		DefaultRootFolder       *string `json:"default_root_folder"`
		GlobalDailyMovieLimit   *int    `json:"global_daily_movie_limit"`
		GlobalDailyShowLimit    *int    `json:"global_daily_show_limit"`
	}
	type sabnzbdConfigPatch struct {
		Enabled           *bool   `json:"enabled"`
		URL               *string `json:"url"`
		AllowInsecureSSL  *bool   `json:"allow_insecure_ssl"`
		APIKey            *string `json:"api_key"`
		ClearAPIKey       bool    `json:"clear_api_key"`
		ThreeTierPriority *bool   `json:"three_tier_priority"`
	}
	applyArrPatch := func(kind string, dst *ArrServerConfig, patch *arrConfigPatch) bool {
		if patch == nil {
			return false
		}
		connChanged := false
		if patch.Enabled != nil {
			dst.Enabled = *patch.Enabled
		}
		if patch.URL != nil {
			norm := NormalizeArrURL(*patch.URL)
			if norm != dst.URL {
				connChanged = true
			}
			dst.URL = norm
		}
		if patch.AllowInsecureSSL != nil {
			if *patch.AllowInsecureSSL != dst.AllowInsecureSSL {
				connChanged = true
			}
			dst.AllowInsecureSSL = *patch.AllowInsecureSSL
		}
		if patch.ClearAPIKey {
			if dst.APIKey != "" {
				connChanged = true
			}
			dst.APIKey = ""
		} else if patch.APIKey != nil && strings.TrimSpace(*patch.APIKey) != "" {
			nextKey := strings.TrimSpace(*patch.APIKey)
			if nextKey != dst.APIKey {
				connChanged = true
			}
			dst.APIKey = nextKey
		}
		if patch.DefaultQualityProfileID != nil {
			dst.DefaultQualityProfileID = *patch.DefaultQualityProfileID
		}
		if patch.DefaultRootFolder != nil {
			dst.DefaultRootFolder = strings.TrimSpace(*patch.DefaultRootFolder)
		}
		if kind == "radarr" && patch.GlobalDailyMovieLimit != nil {
			dst.GlobalDailyMovieLimit = normalizeGlobalDailyLimit(*patch.GlobalDailyMovieLimit)
		}
		if kind == "sonarr" && patch.GlobalDailyShowLimit != nil {
			dst.GlobalDailyShowLimit = normalizeGlobalDailyLimit(*patch.GlobalDailyShowLimit)
		}
		return connChanged
	}

	mux.HandleFunc("PUT /api/automate/config", func(w http.ResponseWriter, r *http.Request) {
		if a.isConfirmedFreeTier() {
			http.Error(w, freeTierMutationErrMsg, http.StatusForbidden)
			return
		}
		type globalConfigPatch struct {
			PauseEnabled          *bool   `json:"pause_enabled"`
			PauseStartLocal       *string `json:"pause_start_local"`
			PauseEndLocal         *string `json:"pause_end_local"`
			Start                 *string `json:"start"`
			End                   *string `json:"end"`
			StartHour             *int    `json:"start_hour"`
			DurationHours         *int    `json:"duration_hours"`
			PauseStartHour        *int    `json:"pause_start_hour"`
			PauseDurationHours    *int    `json:"pause_duration_hours"`
			SettleMinutes         *int    `json:"settle_minutes"`
			MinFreeDiskGB         *int    `json:"min_free_disk_gb"`
			MinKeepDays           *int    `json:"min_keep_days"`
			UnwatchedExpireDays   *int    `json:"unwatched_expire_days"`
			GlobalDailyMovieLimit *int    `json:"global_daily_movie_limit"`
		}
		type watchedConfigPatch struct {
			Mode               *string `json:"mode"`
			SelectedProfileID  *string `json:"selected_profile_id"`
			GracePeriodHours   *int    `json:"grace_period_hours"`
			GracePeriodMinutes *int    `json:"grace_period_minutes"`
		}
		var body struct {
			SABnzbd         *sabnzbdConfigPatch `json:"sabnzbd"`
			Radarr          *arrConfigPatch     `json:"radarr"`
			Sonarr          *arrConfigPatch     `json:"sonarr"`
			AutomateConfig  *globalConfigPatch  `json:"automate_config"`
			AutomateWatched *watchedConfigPatch `json:"automate_watched"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		a.mu.Lock()
		sabConnChanged := false
		threeTierChanged := false
		if body.SABnzbd != nil {
			if body.SABnzbd.Enabled != nil {
				if *body.SABnzbd.Enabled != a.state.SABnzbd.Enabled {
					sabConnChanged = true
				}
				a.state.SABnzbd.Enabled = *body.SABnzbd.Enabled
			}
			if body.SABnzbd.URL != nil {
				norm := NormalizeSABnzbdURL(*body.SABnzbd.URL)
				if norm != a.state.SABnzbd.URL {
					sabConnChanged = true
				}
				a.state.SABnzbd.URL = norm
			}
			if body.SABnzbd.AllowInsecureSSL != nil {
				if *body.SABnzbd.AllowInsecureSSL != a.state.SABnzbd.AllowInsecureSSL {
					sabConnChanged = true
				}
				a.state.SABnzbd.AllowInsecureSSL = *body.SABnzbd.AllowInsecureSSL
			}
			if body.SABnzbd.ClearAPIKey {
				if a.state.SABnzbd.APIKey != "" {
					sabConnChanged = true
				}
				a.state.SABnzbd.APIKey = ""
			} else if body.SABnzbd.APIKey != nil && strings.TrimSpace(*body.SABnzbd.APIKey) != "" {
				nextKey := strings.TrimSpace(*body.SABnzbd.APIKey)
				if nextKey != a.state.SABnzbd.APIKey {
					sabConnChanged = true
				}
				a.state.SABnzbd.APIKey = nextKey
			}
			if body.SABnzbd.ThreeTierPriority != nil {
				prev := a.state.SABnzbd.IsThreeTierPriorityEnabled()
				a.state.SABnzbd.ThreeTierPriority = boolPtr(*body.SABnzbd.ThreeTierPriority)
				if prev != *body.SABnzbd.ThreeTierPriority {
					threeTierChanged = true
				}
			}
		}
		radConnChanged := applyArrPatch("radarr", &a.state.Radarr, body.Radarr)
		sonConnChanged := applyArrPatch("sonarr", &a.state.Sonarr, body.Sonarr)
		if body.AutomateConfig != nil {
			cfg := normalizeAutomateGlobalConfig(a.state.AutomateConfig)
			if body.AutomateConfig.PauseEnabled != nil {
				cfg.PauseEnabled = *body.AutomateConfig.PauseEnabled
			}
			shPtr := body.AutomateConfig.StartHour
			if shPtr == nil {
				shPtr = body.AutomateConfig.PauseStartHour
			}
			dhPtr := body.AutomateConfig.DurationHours
			if dhPtr == nil {
				dhPtr = body.AutomateConfig.PauseDurationHours
			}
			if shPtr != nil || dhPtr != nil {
				sh := cfg.StartHour
				if shPtr != nil {
					sh = *shPtr
				}
				dh := cfg.DurationHours
				if dhPtr != nil {
					dh = *dhPtr
				}
				if sh < 0 || sh > 23 {
					a.mu.Unlock()
					http.Error(w, "quiet hours start_hour must be between 0 and 23", http.StatusBadRequest)
					return
				}
				if dh < 3 || dh > 9 {
					a.mu.Unlock()
					http.Error(w, "quiet hours duration_hours must be between 3 and 9", http.StatusBadRequest)
					return
				}
				cfg.StartHour = sh
				cfg.DurationHours = dh
				cfg.PauseStartLocal = fmt.Sprintf("%02d:00", sh)
				cfg.PauseEndLocal = fmt.Sprintf("%02d:00", (sh+dh)%24)
			} else {
				if body.AutomateConfig.PauseStartLocal != nil {
					cfg.PauseStartLocal = strings.TrimSpace(*body.AutomateConfig.PauseStartLocal)
				} else if body.AutomateConfig.Start != nil {
					cfg.PauseStartLocal = strings.TrimSpace(*body.AutomateConfig.Start)
				}
				if body.AutomateConfig.PauseEndLocal != nil {
					cfg.PauseEndLocal = strings.TrimSpace(*body.AutomateConfig.PauseEndLocal)
				} else if body.AutomateConfig.End != nil {
					cfg.PauseEndLocal = strings.TrimSpace(*body.AutomateConfig.End)
				}
			}
			sNorm, eNorm, _, wErr := validatePauseWindow(cfg.PauseStartLocal, cfg.PauseEndLocal)
			if wErr != nil {
				a.mu.Unlock()
				http.Error(w, wErr.Error(), http.StatusBadRequest)
				return
			}
			cfg.PauseStartLocal = sNorm
			cfg.PauseEndLocal = eNorm
			if body.AutomateConfig.SettleMinutes != nil {
				cfg.SettleMinutes = *body.AutomateConfig.SettleMinutes
			}
			if body.AutomateConfig.MinFreeDiskGB != nil {
				val := *body.AutomateConfig.MinFreeDiskGB
				if val < 0 {
					val = 0
				}
				cfg.MinFreeDiskGB = intPtr(val)
			}
			if body.AutomateConfig.MinKeepDays != nil {
				cfg.MinKeepDays = *body.AutomateConfig.MinKeepDays
			}
			if body.AutomateConfig.UnwatchedExpireDays != nil {
				cfg.UnwatchedExpireDays = *body.AutomateConfig.UnwatchedExpireDays
			}
			if body.AutomateConfig.GlobalDailyMovieLimit != nil {
				a.state.Radarr.GlobalDailyMovieLimit = normalizeGlobalDailyLimit(*body.AutomateConfig.GlobalDailyMovieLimit)
			}
			a.state.AutomateConfig = normalizeAutomateGlobalConfig(cfg)
		}
		if body.AutomateWatched != nil {
			ws := normalizeAutomateWatchedSettings(a.state.AutomateWatched)
			if body.AutomateWatched.Mode != nil {
				ws.Mode = *body.AutomateWatched.Mode
			}
			if body.AutomateWatched.SelectedProfileID != nil {
				ws.SelectedProfileID = *body.AutomateWatched.SelectedProfileID
			}
			if body.AutomateWatched.GracePeriodMinutes != nil {
				ws.GracePeriodMinutes = *body.AutomateWatched.GracePeriodMinutes
				ws.GracePeriodHours = ws.GracePeriodMinutes / 60
			} else if body.AutomateWatched.GracePeriodHours != nil {
				ws.GracePeriodHours = *body.AutomateWatched.GracePeriodHours
				ws.GracePeriodMinutes = ws.GracePeriodHours * 60
			}
			a.state.AutomateWatched = normalizeAutomateWatchedSettings(ws)
		}
		a.cacheEpoch++
		rawState, err := a.serializeStateLocked()
		radCfg := a.state.Radarr
		sonCfg := a.state.Sonarr
		savedAutoCfg := a.state.AutomateConfig
		savedWatched := a.state.AutomateWatched
		forecast := a.buildAutomate48hForecastLocked(a.nowUTCLocked())
		a.mu.Unlock()
		if err == nil {
			err = a.writeSerializedState(rawState)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if sabConnChanged {
			a.setSABnzbdProbeResult(nil)
		}
		if radConnChanged {
			a.resetArrProbeState("radarr")
		}
		if sonConnChanged {
			a.resetArrProbeState("sonarr")
		}
		if threeTierChanged {
			go func() {
				bgCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				_ = a.Reconcile3TierPriority(bgCtx)
			}()
		}
		if body.SABnzbd != nil && body.SABnzbd.Enabled != nil {
			a.wakeOrderMonitor()
		}
		failSafe := a.EvaluateAndApplyFailSafe(r.Context(), "state_poll")
		a.wakeAutomatePacer()
		if body.AutomateWatched != nil || (body.AutomateConfig != nil && (body.AutomateConfig.MinKeepDays != nil || body.AutomateConfig.UnwatchedExpireDays != nil)) {
			a.wakeWatchedMonitor()
		}
		if body.SABnzbd != nil || body.Radarr != nil || body.Sonarr != nil || body.AutomateConfig != nil || body.AutomateWatched != nil {
			a.writeLog("INFO", "CONFIG", fmt.Sprintf("Updated Nexus Automate config (sabnzbd_enabled=%v, 3tier=%v, radarr_enabled=%v, sonarr_enabled=%v, pause=%v, settle=%dm, watched=%s/%dm)", a.state.SABnzbd.Enabled, a.state.SABnzbd.IsThreeTierPriorityEnabled(), radCfg.Enabled, sonCfg.Enabled, savedAutoCfg.PauseEnabled, savedAutoCfg.SettleMinutes, savedWatched.Mode, savedWatched.GracePeriodMinutes), "")
		}
		w.Header().Set("Content-Type", "application/json")
		a.mu.RLock()
		sabPub := a.publicSABnzbdConfigLocked()
		a.mu.RUnlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                    true,
			"sabnzbd":               sabPub,
			"sabnzbd_status":        a.getSABnzbdProbeResult(),
			"fail_safe":             failSafe,
			"radarr":                toPublicArrConfigForKind("radarr", radCfg, a.getArrProbeResult("radarr")),
			"sonarr":                toPublicArrConfigForKind("sonarr", sonCfg, a.getArrProbeResult("sonarr")),
			"automate_config":       savedAutoCfg,
			"automate_watched":      savedWatched,
			"automate_job_forecast": forecast,
		})
	})

	handleArrTest := func(kind string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				URL              *string `json:"url"`
				APIKey           *string `json:"api_key"`
				ClearAPIKey      bool    `json:"clear_api_key"`
				AllowInsecureSSL *bool   `json:"allow_insecure_ssl"`
			}
			if r.Body != nil {
				_ = json.NewDecoder(r.Body).Decode(&body)
			}
			a.mu.RLock()
			var cfg ArrServerConfig
			if kind == "sonarr" {
				cfg = a.state.Sonarr
			} else {
				cfg = a.state.Radarr
			}
			a.mu.RUnlock()

			if body.URL != nil {
				cfg.URL = NormalizeArrURL(*body.URL)
			} else {
				cfg.URL = NormalizeArrURL(cfg.URL)
			}
			if body.AllowInsecureSSL != nil {
				cfg.AllowInsecureSSL = *body.AllowInsecureSSL
			}
			if body.ClearAPIKey {
				cfg.APIKey = ""
			} else if body.APIKey != nil && strings.TrimSpace(*body.APIKey) != "" {
				cfg.APIKey = strings.TrimSpace(*body.APIKey)
			}

			if strings.TrimSpace(cfg.URL) == "" || strings.TrimSpace(cfg.APIKey) == "" {
				http.Error(w, "Server URL and API key are required", http.StatusBadRequest)
				return
			}

			probe, err := a.ProbeArrServer(r.Context(), kind, cfg)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
			if err != nil {
				w.WriteHeader(http.StatusBadGateway)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":             err == nil && probe != nil && probe.Connected,
				"normalized_url": cfg.URL,
				"probe":          probe,
			})
		}
	}
	mux.HandleFunc("POST /api/automate/radarr/test", handleArrTest("radarr"))
	mux.HandleFunc("POST /api/automate/sonarr/test", handleArrTest("sonarr"))

	mux.HandleFunc("POST /api/automate/sabnzbd/test", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			URL              *string `json:"url"`
			APIKey           *string `json:"api_key"`
			ClearAPIKey      bool    `json:"clear_api_key"`
			AllowInsecureSSL *bool   `json:"allow_insecure_ssl"`
		}
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		a.mu.RLock()
		cfg := a.state.SABnzbd
		a.mu.RUnlock()
		if body.URL != nil {
			cfg.URL = NormalizeSABnzbdURL(*body.URL)
		} else {
			cfg.URL = NormalizeSABnzbdURL(cfg.URL)
		}
		if body.AllowInsecureSSL != nil {
			cfg.AllowInsecureSSL = *body.AllowInsecureSSL
		}
		if body.ClearAPIKey {
			cfg.APIKey = ""
		} else if body.APIKey != nil && strings.TrimSpace(*body.APIKey) != "" {
			cfg.APIKey = strings.TrimSpace(*body.APIKey)
		}
		if strings.TrimSpace(cfg.URL) == "" || strings.TrimSpace(cfg.APIKey) == "" {
			http.Error(w, "SABnzbd URL and API key are required", http.StatusBadRequest)
			return
		}
		probe, err := a.TestSABnzbdConnection(r.Context(), cfg)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":             err == nil && probe != nil && probe.Connected,
			"normalized_url": cfg.URL,
			"probe":          probe,
		})
	})

	mux.HandleFunc("POST /api/automate/radarr/profile", func(w http.ResponseWriter, r *http.Request) {
		if a.isConfirmedFreeTier() {
			http.Error(w, freeTierMutationErrMsg, http.StatusForbidden)
			return
		}
		var req RadarrProfileBuildRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if strings.TrimSpace(req.MinQuality) == "" || strings.TrimSpace(req.MaxQuality) == "" {
			http.Error(w, "min_quality and max_quality are required", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		built, err := a.BuildOrUpdateNexusRadarrProfile(ctx, req)
		if err != nil {
			code := http.StatusBadGateway
			if strings.Contains(err.Error(), "must be configured") || strings.Contains(err.Error(), "could not find") || strings.Contains(err.Error(), "not found") {
				code = http.StatusBadRequest
			}
			http.Error(w, err.Error(), code)
			return
		}
		a.mu.RLock()
		radCfg := a.state.Radarr
		a.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":      true,
			"profile": built,
			"radarr":  toPublicArrConfigForKind("radarr", radCfg, a.getArrProbeResult("radarr")),
		})
	})

	mux.HandleFunc("GET /api/automate/jobs/forecast", func(w http.ResponseWriter, r *http.Request) {
		a.mu.RLock()
		forecast := a.buildAutomate48hForecastLocked(a.nowUTCLocked())
		a.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(forecast)
	})

	mux.HandleFunc("POST /api/automate/jobs/reorder", func(w http.ResponseWriter, r *http.Request) {
		if a.isConfirmedFreeTier() {
			http.Error(w, freeTierMutationErrMsg, http.StatusForbidden)
			return
		}
		var body struct {
			OrderedListIDs []int `json:"ordered_list_ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(body.OrderedListIDs) == 0 {
			http.Error(w, "ordered_list_ids is required", http.StatusBadRequest)
			return
		}

		a.mu.Lock()
		// Deduplicate preserving drag-and-drop sequence and assign highest positive priority ranks to top items.
		seen := make(map[int]bool, len(body.OrderedListIDs))
		cleanOrder := make([]int, 0, len(body.OrderedListIDs))
		for _, lid := range body.OrderedListIDs {
			if lid == 0 || seen[lid] {
				continue
			}
			if rule := a.state.Rules[lid]; rule != nil && rule.AutomateEnabled && rule.AutomateConfigured {
				seen[lid] = true
				cleanOrder = append(cleanOrder, lid)
			}
		}
		topScore := len(cleanOrder) * 10
		ranksMap := make(map[int]int)
		for idx, lid := range cleanOrder {
			rank := topScore - idx*10
			if rule := a.state.Rules[lid]; rule != nil {
				rule.AutomateUserPriorityRank = rank
				ranksMap[lid] = rank
			}
		}
		for lid, rule := range a.state.Rules {
			if rule != nil && rule.AutomateEnabled && rule.AutomateConfigured && !seen[lid] {
				rule.AutomateUserPriorityRank = 0
			} else if rule != nil && seen[lid] {
				ranksMap[lid] = rule.AutomateUserPriorityRank
			}
		}
		now := a.nowUTCLocked()
		forecast := a.buildAutomate48hForecastLocked(now)
		if forecast.NextJob != nil {
			a.state.AutomatePacer.NextListEligibleAt = forecast.NextJob.ScheduledAt
		}
		a.cacheEpoch++
		rawState, serErr := a.serializeStateLocked()
		a.mu.Unlock()
		if serErr == nil {
			_ = a.writeSerializedState(rawState)
		}
		if rawRanks, mErr := json.Marshal(ranksMap); mErr == nil {
			a.setRuntimeKVAsync("automate_job_priority_ranks", string(rawRanks))
		}
		a.writeLog("INFO", "AUTOMATE", fmt.Sprintf("Reordered 48h schedule queue (%v)", cleanOrder), "")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                    true,
			"automate_job_forecast": forecast,
			"next_run_at":           a.state.AutomatePacer.NextListEligibleAt,
		})
	})

	mux.HandleFunc("POST /api/automate/jobs/run", func(w http.ResponseWriter, r *http.Request) {
		if a.isConfirmedFreeTier() {
			http.Error(w, freeTierMutationErrMsg, http.StatusForbidden)
			return
		}
		var body struct {
			ListID int `json:"list_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if body.ListID == 0 {
			http.Error(w, "list_id is required", http.StatusBadRequest)
			return
		}
		now := a.nowUTC()
		if a.isInQuietHours(now) {
			http.Error(w, "Quiet Hours are currently active", http.StatusConflict)
			return
		}
		if fs := a.EvaluateAndApplyFailSafe(r.Context(), "jobs_run_now"); fs.Active {
			http.Error(w, fs.Reason, http.StatusPreconditionFailed)
			return
		}
		a.setJobStatus(true, "automate", fmt.Sprintf("Running Automate list #%d...", body.ListID), "")
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		cycleID := fmt.Sprintf("manual-list-%d-%d", body.ListID, now.Unix())
		res, err := a.runAutomateSingleList(ctx, body.ListID, "manual", cycleID, 0, 1, 0)
		if err != nil {
			a.setJobStatus(false, "automate", "", err.Error())
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"error": err.Error(),
			})
			return
		}
		a.setJobStatus(false, "automate", "", "")
		a.mu.RLock()
		forecast := a.buildAutomate48hForecastLocked(a.nowUTCLocked())
		a.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                    true,
			"result":                res,
			"automate_job_forecast": forecast,
		})
	})

	mux.HandleFunc("POST /api/automate/quarantine/clear", func(w http.ResponseWriter, r *http.Request) {
		if a.isConfirmedFreeTier() {
			http.Error(w, freeTierMutationErrMsg, http.StatusForbidden)
			return
		}
		var body struct {
			TMDBID    int    `json:"tmdb_id"`
			MediaType string `json:"media_type"`
			All       bool   `json:"all"`
		}
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		released := 0
		a.mu.Lock()
		if body.All {
			released = len(a.state.AutomateQuarantine) + len(a.state.AutomateUnavailableCooldowns)
			a.state.AutomateQuarantine = make(map[string]AutomateQuarantineEntry)
			a.state.AutomateUnavailableCooldowns = make(map[int]string)
		} else if body.TMDBID > 0 {
			mt := strings.TrimSpace(body.MediaType)
			if mt == "" {
				mt = "movie"
			}
			key := automateQuarantineKey(mt, body.TMDBID)
			if _, ok := a.state.AutomateQuarantine[key]; ok {
				released++
			}
			a.clearAutomateQuarantineLocked(mt, body.TMDBID)
		}
		forecast := a.buildAutomate48hForecastLocked(a.nowUTCLocked())
		a.cacheEpoch++
		rawState, serErr := a.serializeStateLocked()
		a.mu.Unlock()
		if serErr == nil {
			_ = a.writeSerializedState(rawState)
		}
		a.writeLog("INFO", "AUTOMATE", fmt.Sprintf("Released %d item(s) from Quarantine & Cooldowns", released), "")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                    true,
			"released":              released,
			"automate_job_forecast": forecast,
		})
	})

	mux.HandleFunc("POST /api/automate/run", func(w http.ResponseWriter, r *http.Request) {
		if a.isConfirmedFreeTier() {
			http.Error(w, freeTierMutationErrMsg, http.StatusForbidden)
			return
		}
		a.setJobStatus(true, "automate", "Running Nexus Automate...", "")
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()

		summary, err := a.RunAutomateCycle(ctx, "manual")
		if err != nil {
			a.setJobStatus(false, "automate", "", err.Error())
		} else {
			a.setJobStatus(false, "automate", "", "")
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		if err != nil {
			code := http.StatusBadGateway
			if strings.Contains(err.Error(), "already running") {
				code = http.StatusConflict
			} else if strings.Contains(err.Error(), "must be enabled") {
				code = http.StatusBadRequest
			}
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":                false,
				"error":             err.Error(),
				"summary":           summary,
				"last_automate_run": summary,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                true,
			"summary":           summary,
			"last_automate_run": summary,
			"notice":            summary.Notice,
		})
	})

	mux.HandleFunc("PUT /api/automate/rule", func(w http.ResponseWriter, r *http.Request) {
		if a.isConfirmedFreeTier() {
			http.Error(w, freeTierMutationErrMsg, http.StatusForbidden)
			return
		}
		var body struct {
			ListID                   int      `json:"list_id"`
			AutomateEnabled          *bool    `json:"automate_enabled"`
			AutomateQualityProfileID int      `json:"automate_quality_profile_id"`
			AutomateRootFolder       string   `json:"automate_root_folder"`
			AutomateDailyLimit         int      `json:"automate_daily_limit"`
			AutomateDeleteWatched      bool     `json:"automate_delete_watched"`
			AutomateUnmonitorCompleted *bool    `json:"automate_unmonitor_completed"`
			AutomateMedia              *string  `json:"automate_media"`
			AutomateGetMode          *string  `json:"automate_get_mode"`
			AutomateMinVotes         *int     `json:"automate_min_votes"`
			AutomateMinIMDb          *float64 `json:"automate_min_imdb"`
			AutomateYearMin          *int     `json:"automate_year_min"`
			AutomateYearMax          *int     `json:"automate_year_max"`
			AutomatePriority         *int     `json:"automate_priority"`
			Configure                *bool    `json:"configure"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ListID == 0 {
			http.Error(w, "invalid list_id or body", http.StatusBadRequest)
			return
		}

		a.mu.Lock()
		var meta MDBListMeta
		var hasMeta bool
		for _, cl := range a.state.CachedLists {
			if cl.ID == body.ListID {
				meta = cl
				hasMeta = true
				break
			}
		}
		defMedia := DefaultAutomateMediaForMeta(meta, hasMeta)

		rule, exists := a.state.Rules[body.ListID]
		if !exists || rule == nil {
			rule = &ListSyncRule{
				ListID:           body.ListID,
				SortOrder:        SortOrderMDBListDefault,
				AutomateMedia:    defMedia,
				AutomateGetMode:  AutomateGetListOrder,
				AutomatePriority: normalizeAutomatePriority(0),
			}
		} else {
			cp := *rule
			rule = &cp
		}

		if body.AutomateEnabled != nil {
			rule.AutomateEnabled = *body.AutomateEnabled
		} else {
			rule.AutomateEnabled = true
		}
		rule.AutomateQualityProfileID = body.AutomateQualityProfileID
		rule.AutomateRootFolder = strings.TrimSpace(body.AutomateRootFolder)
		if body.AutomateDailyLimit > 0 {
			rule.AutomateDailyLimit = normalizeListDailyLimit(body.AutomateDailyLimit)
		} else {
			rule.AutomateDailyLimit = normalizeListDailyLimit(rule.AutomateDailyLimit)
		}
		rule.AutomateDeleteWatched = body.AutomateDeleteWatched
		if body.AutomateUnmonitorCompleted != nil {
			rule.AutomateUnmonitorCompleted = boolPtr(*body.AutomateUnmonitorCompleted)
		} else if rule.AutomateUnmonitorCompleted == nil {
			rule.AutomateUnmonitorCompleted = boolPtr(true)
		}
		if body.AutomateMedia != nil {
			rule.AutomateMedia = NormalizeAutomateMedia(*body.AutomateMedia, defMedia)
		} else {
			rule.AutomateMedia = NormalizeAutomateMedia(rule.AutomateMedia, defMedia)
		}
		if body.AutomateGetMode != nil {
			rule.AutomateGetMode = NormalizeAutomateGetMode(*body.AutomateGetMode)
		} else {
			rule.AutomateGetMode = NormalizeAutomateGetMode(rule.AutomateGetMode)
		}
		if body.AutomateMinVotes != nil {
			if *body.AutomateMinVotes < 0 {
				rule.AutomateMinVotes = 0
			} else {
				rule.AutomateMinVotes = *body.AutomateMinVotes
			}
		}
		if body.AutomateMinIMDb != nil {
			if *body.AutomateMinIMDb < 0 {
				rule.AutomateMinIMDb = 0
			} else if *body.AutomateMinIMDb > 10 {
				rule.AutomateMinIMDb = 10
			} else {
				rule.AutomateMinIMDb = *body.AutomateMinIMDb
			}
		}
		if body.AutomateYearMin != nil {
			if *body.AutomateYearMin < 0 {
				rule.AutomateYearMin = 0
			} else {
				rule.AutomateYearMin = *body.AutomateYearMin
			}
		}
		if body.AutomateYearMax != nil {
			if *body.AutomateYearMax < 0 {
				rule.AutomateYearMax = 0
			} else {
				rule.AutomateYearMax = *body.AutomateYearMax
			}
		}
		if body.AutomatePriority != nil {
			rule.AutomatePriority = normalizeAutomatePriority(*body.AutomatePriority)
		} else {
			rule.AutomatePriority = normalizeAutomatePriority(rule.AutomatePriority)
		}
		if body.Configure == nil || *body.Configure {
			rule.AutomateConfigured = true
		}

		if err := a.applyAutomateRuleFieldsLocked(a.state.Rules[body.ListID], rule); err != nil {
			a.mu.Unlock()
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		a.state.Rules[body.ListID] = rule
		a.cacheEpoch++
		rawState, err := a.serializeStateLocked()
		schedInfo := a.schedulerInfoLocked()
		activeCount := a.countAutomateEnabledLocked(0)
		savedRule := *rule
		a.mu.Unlock()
		if err == nil {
			err = a.writeSerializedState(rawState)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		a.wakeAutomatePacer()

		a.writeLog("INFO", "AUTOMATE", fmt.Sprintf("Saved Automate rule #%d for list #%d (enabled=%v, configured=%v, media=%s, get=%s, daily_limit=%d, priority=%d)", savedRule.AutomateID, savedRule.ListID, savedRule.AutomateEnabled, savedRule.AutomateConfigured, savedRule.AutomateMedia, savedRule.AutomateGetMode, savedRule.AutomateDailyLimit, savedRule.AutomatePriority), "")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                    true,
			"rule":                  savedRule,
			"scheduler":             schedInfo,
			"automate_active_count": activeCount,
		})
	})

	mux.HandleFunc("GET /api/automate/silo-profiles", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		profiles, err := a.FetchAllSiloProfiles(ctx, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if profiles == nil {
			profiles = []SiloProfileRef{}
		}
		a.mu.Lock()
		a.cachedSiloProfiles = append([]SiloProfileRef(nil), profiles...)
		a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":       true,
			"profiles": profiles,
		})
	})

	mux.HandleFunc("GET /api/automate/lists/{list_id}/preview", func(w http.ResponseWriter, r *http.Request) {
		listID, err := strconv.Atoi(strings.TrimSpace(r.PathValue("list_id")))
		if err != nil || listID == 0 {
			http.Error(w, "invalid list_id", http.StatusBadRequest)
			return
		}
		q := r.URL.Query()
		override := &ListSyncRule{
			AutomateMinVotes: -1,
			AutomateMinIMDb:  -1,
			AutomateYearMin:  -1,
			AutomateYearMax:  -1,
		}
		if gm := strings.TrimSpace(q.Get("get_mode")); gm != "" {
			override.AutomateGetMode = gm
		}
		if am := strings.TrimSpace(q.Get("media")); am != "" {
			override.AutomateMedia = am
		}
		if v := strings.TrimSpace(q.Get("min_votes")); v != "" {
			if n, convErr := strconv.Atoi(v); convErr == nil {
				override.AutomateMinVotes = n
			}
		}
		if v := strings.TrimSpace(q.Get("min_imdb")); v != "" {
			if f, convErr := strconv.ParseFloat(v, 64); convErr == nil {
				override.AutomateMinIMDb = f
			}
		}
		if v := strings.TrimSpace(q.Get("year_min")); v != "" {
			if n, convErr := strconv.Atoi(v); convErr == nil {
				override.AutomateYearMin = n
			}
		}
		if v := strings.TrimSpace(q.Get("year_max")); v != "" {
			if n, convErr := strconv.Atoi(v); convErr == nil {
				override.AutomateYearMax = n
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		candidates, err := a.PreviewAutomateCandidates(ctx, listID, override)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if candidates == nil {
			candidates = []AutomateCandidatePreview{}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":         true,
			"list_id":    listID,
			"candidates": candidates,
		})
	})

	mux.HandleFunc("POST /api/automate/watchdog/run", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		report, err := a.RunAutomateWatchdog(ctx, "manual")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":     true,
			"report": report,
		})
	})
}
