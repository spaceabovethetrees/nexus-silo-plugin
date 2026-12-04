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
			Radarr             *arrConfigPatch     `json:"radarr"`
			Sonarr             *arrConfigPatch     `json:"sonarr"`
			AutomateDryRun     *bool               `json:"automate_dry_run"`
			DisableGlobalQuota *bool               `json:"disable_global_quota"`
			AutomateConfig     *globalConfigPatch  `json:"automate_config"`
			AutomateWatched    *watchedConfigPatch `json:"automate_watched"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		isPrerelease := a.isPrereleaseBuild()
		a.mu.Lock()
		prevAutoDryRun := a.isAutomateDryRunLocked()
		prevDisableGlobal := a.isDisableGlobalQuotaLocked()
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
		if body.AutomateDryRun != nil {
			a.state.AutomateDryRun = boolPtr(*body.AutomateDryRun)
		}
		if body.DisableGlobalQuota != nil {
			a.state.DisableGlobalQuota = *body.DisableGlobalQuota
		}
		autoDryRunVal := a.effectiveAutomateDryRunLocked()
		disableGlobalVal := a.effectiveDisableGlobalQuotaLocked()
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
		if radConnChanged {
			a.resetArrProbeState("radarr")
		}
		if sonConnChanged {
			a.resetArrProbeState("sonarr")
		}
		a.wakeAutomatePacer()
		if body.AutomateWatched != nil || (body.AutomateConfig != nil && (body.AutomateConfig.MinKeepDays != nil || body.AutomateConfig.UnwatchedExpireDays != nil)) {
			a.wakeWatchedMonitor()
		}
		if prevAutoDryRun != autoDryRunVal {
			a.writeLog("INFO", "AUTOMATE", fmt.Sprintf("Automate Dry Run set to %v", autoDryRunVal), "")
		}
		if prevDisableGlobal != disableGlobalVal {
			a.writeLog("INFO", "AUTOMATE", fmt.Sprintf("Automate Disable Global Quota set to %v", disableGlobalVal), "")
		}
		if body.Radarr != nil || body.Sonarr != nil || body.AutomateConfig != nil || body.AutomateWatched != nil {
			a.writeLog("INFO", "CONFIG", fmt.Sprintf("Updated Nexus Automate config (radarr_enabled=%v, sonarr_enabled=%v, pause=%v, settle=%dm, watched=%s/%dm)", radCfg.Enabled, sonCfg.Enabled, savedAutoCfg.PauseEnabled, savedAutoCfg.SettleMinutes, savedWatched.Mode, savedWatched.GracePeriodMinutes), "")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                   true,
			"radarr":               toPublicArrConfigForKind("radarr", radCfg, a.getArrProbeResult("radarr")),
			"sonarr":               toPublicArrConfigForKind("sonarr", sonCfg, a.getArrProbeResult("sonarr")),
			"automate_config":      savedAutoCfg,
			"automate_watched":     savedWatched,
			"is_prerelease":        isPrerelease,
			"automate_dry_run":      autoDryRunVal,
			"disable_global_quota":  disableGlobalVal,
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
			"automate_dry_run":  summary.DryRun,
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

	mux.HandleFunc("POST /api/automate/lab/clock", func(w http.ResponseWriter, r *http.Request) {
		if !a.isDebugSimulateEnabled() {
			http.Error(w, "Debug and Simulate mode is disabled", http.StatusForbidden)
			return
		}
		var body struct {
			Action       string `json:"action"`
			DeltaSeconds int64  `json:"delta_seconds"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		offset, vNow, err := a.LabShiftClock(body.Action, body.DeltaSeconds)
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                   true,
			"lab_clock_offset_sec": offset,
			"lab_virtual_now":      vNow,
		})
	})

	mux.HandleFunc("POST /api/automate/lab/simulate", func(w http.ResponseWriter, r *http.Request) {
		if !a.isDebugSimulateEnabled() {
			http.Error(w, "Debug and Simulate mode is disabled", http.StatusForbidden)
			return
		}
		var body struct {
			Action string `json:"action"`
			ListID int    `json:"list_id"`
			TMDBID int    `json:"tmdb_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		msg, err := a.LabSimulateScenario(ctx, body.Action, body.ListID, body.TMDBID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":      true,
			"message": msg,
		})
	})

	mux.HandleFunc("POST /api/automate/lab/delete-all-tagged", func(w http.ResponseWriter, r *http.Request) {
		if !a.isDebugSimulateEnabled() {
			http.Error(w, "Debug and Simulate mode is disabled", http.StatusForbidden)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		deleted, err := a.DeleteAllTaggedMovies(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if deleted == nil {
			deleted = []AutomateTaggedMovie{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":            true,
			"deleted_count": len(deleted),
			"deleted":       deleted,
		})
	})

	mux.HandleFunc("POST /api/automate/lab/clear-simulated", func(w http.ResponseWriter, r *http.Request) {
		if !a.isDebugSimulateEnabled() {
			http.Error(w, "Debug and Simulate mode is disabled", http.StatusForbidden)
			return
		}
		ordersPurged, histPurged, err := a.ClearSimulatedAutomateData()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":             true,
			"orders_purged":  ordersPurged,
			"history_purged": histPurged,
		})
	})

	mux.HandleFunc("GET /api/automate/lists/{list_id}/tagged-movies", func(w http.ResponseWriter, r *http.Request) {
		if !a.isDebugSimulateEnabled() {
			http.Error(w, "Debug and Simulate mode is disabled", http.StatusForbidden)
			return
		}
		listID, err := strconv.Atoi(strings.TrimSpace(r.PathValue("list_id")))
		if err != nil || listID == 0 {
			http.Error(w, "invalid list_id", http.StatusBadRequest)
			return
		}
		movies, err := a.GetListTaggedMovies(r.Context(), listID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if movies == nil {
			movies = []AutomateTaggedMovie{}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":      true,
			"list_id": listID,
			"movies":  movies,
		})
	})

	mux.HandleFunc("POST /api/automate/lists/{list_id}/delete-tagged", func(w http.ResponseWriter, r *http.Request) {
		if !a.isDebugSimulateEnabled() {
			http.Error(w, "Debug and Simulate mode is disabled", http.StatusForbidden)
			return
		}
		listID, err := strconv.Atoi(strings.TrimSpace(r.PathValue("list_id")))
		if err != nil || listID == 0 {
			http.Error(w, "invalid list_id", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		deleted, err := a.DeleteListTaggedMovies(ctx, listID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if deleted == nil {
			deleted = []AutomateTaggedMovie{}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":            true,
			"list_id":       listID,
			"deleted_count": len(deleted),
			"deleted":       deleted,
		})
	})

	mux.HandleFunc("GET /api/automate/statistics", func(w http.ResponseWriter, r *http.Request) {
		a.mu.RLock()
		nowUTC := a.nowUTCLocked()
		overview := a.buildAutomateStatsOverviewLocked(nowUTC)
		a.mu.RUnlock()
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		writeJSONWithGzip(w, r, overview)
	})
}
