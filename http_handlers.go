package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	localeTagRe  = regexp.MustCompile(`^[A-Za-z0-9]{1,8}(?:-[A-Za-z0-9]{1,8})*$`)
	stylesLinkRe = regexp.MustCompile(`<link\s+rel="stylesheet"\s+href="\./styles\.css"\s*/?>`)
	appScriptRe  = regexp.MustCompile(`<script\s+src="\./app\.js"\s*></script>`)
)

func extractHostLocale(r *http.Request) string {
	for _, hdr := range []string{r.Header.Get("X-Silo-Locale"), r.Header.Get("Accept-Language")} {
		for _, part := range strings.Split(hdr, ",") {
			tag := strings.TrimSpace(strings.SplitN(part, ";", 2)[0])
			tag = strings.ReplaceAll(tag, "_", "-")
			if tag != "" && localeTagRe.MatchString(tag) {
				return tag
			}
		}
	}
	return "en"
}

func (a *App) buildHTTPMux() *http.ServeMux {
	mux := http.NewServeMux()
	uiSub, _ := fs.Sub(embeddedUI, "ui")
	fileServer := http.FileServer(http.FS(uiSub))

	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			fileServer.ServeHTTP(w, r)
			return
		}
		data, err := embeddedUI.ReadFile("ui/index.html")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		cssData, err := embeddedUI.ReadFile("ui/styles.css")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		jsData, err := embeddedUI.ReadFile("ui/app.js")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		html := string(data)
		html = stylesLinkRe.ReplaceAllLiteralString(html, "<style>\n"+string(cssData)+"\n</style>")
		html = appScriptRe.ReplaceAllLiteralString(html, "<script>\n"+string(jsData)+"\n</script>")
		lang := extractHostLocale(r)
		html = strings.Replace(html, `data-host-lang="en"`, `data-host-lang="`+lang+`"`, 1)
		if strings.EqualFold(r.Header.Get("X-Silo-Theme"), "light") {
			html = strings.Replace(html, `data-theme="midnight-cinema"`, `data-theme="midnight-cinema" class="light"`, 1)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
	})

	mux.HandleFunc("GET /api/ping", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		a.EnsureCredentialsValidated(r.Context())
		creds, checkedAt := a.SnapshotCredentials()
		reqValid := a.areRequiredCredentialsValid()
		siloValid := a.isSiloValid()

		a.mu.RLock()
		needInitial := reqValid && (len(a.state.CachedLists) == 0 || a.state.Profile == nil)
		shouldBgSyncMeta := siloValid && !a.metaSyncing && !a.getJobStatus().Running
		a.mu.RUnlock()

		if needInitial && !a.getJobStatus().Running {
			a.enqueueJob(JobRequest{Kind: "refresh"})
		}

		if shouldBgSyncMeta {
			a.mu.Lock()
			if !a.metaSyncing {
				a.metaSyncing = true
				go func() {
					defer func() {
						a.mu.Lock()
						a.metaSyncing = false
						a.mu.Unlock()
					}()
					bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_ = a.ReconcileSiloCollections(bgCtx)
					if libs, err := a.FetchSiloLibraries(bgCtx); err == nil {
						a.mu.Lock()
						a.cachedLibs = libs
						a.mu.Unlock()
					}
					_ = a.FetchSiloPrimaryLanguage(bgCtx)
					if profs, pErr := a.FetchAllSiloProfiles(bgCtx, nil); pErr == nil {
						a.mu.Lock()
						a.cachedSiloProfiles = profs
						a.mu.Unlock()
					}
				}()
			}
			a.mu.Unlock()
		}

		pubURL := a.resolveSiloPublicURL(r)
		heroBackdrops := a.GetOrWarmHeroBackdrops()
		a.autoProbeConfiguredArrServers(r.Context())
		radarrProbe := a.getArrProbeResult("radarr")
		sonarrProbe := a.getArrProbeResult("sonarr")

		a.mu.RLock()
		epoch := a.cacheEpoch
		if epoch == 0 {
			epoch = 1
		}
		schedInfo := a.schedulerInfoLocked()
		isPrerelease := a.isPrereleaseBuild()
		debugSim := a.isDebugSimulateEnabledLocked()
		dryRunEff := a.effectiveDryRunLocked()
		autoDryRun := a.effectiveAutomateDryRunLocked()
		disableGlobalQuota := a.effectiveDisableGlobalQuotaLocked()
		nowUTC := a.nowUTCLocked()
		quotaUsed := make(map[int]int)
		for _, r := range a.state.Rules {
			if r != nil && r.AutomateEnabled {
				quotaUsed[r.ListID] = a.countRecentAutomateOrdersLocked(r.ListID, nowUTC)
			}
		}
		var ordersCopy []AutomateOrderRecord
		if debugSim {
			ordersCopy = append([]AutomateOrderRecord(nil), a.state.AutomateOrders...)
		} else {
			for _, ord := range a.state.AutomateOrders {
				if !isSimulatedOrderRecord(ord) {
					ordersCopy = append(ordersCopy, ord)
				}
			}
		}
		hasActiveOrders := a.hasActiveAutomateOrdersLocked()
		listRuntime := a.buildAutomateListRuntimeLocked(nowUTC)
		globalMovieUsed := a.countGlobalRecentAutomateOrdersLocked("movie", nowUTC)
		globalShowUsed := a.countGlobalRecentAutomateOrdersLocked("series", nowUTC)
		globalMovieCap := normalizeGlobalDailyLimit(a.state.Radarr.GlobalDailyMovieLimit)
		globalShowCap := normalizeGlobalDailyLimit(a.state.Sonarr.GlobalDailyShowLimit)
		autoCfg := normalizeAutomateGlobalConfig(a.state.AutomateConfig)
		watchedCfg := normalizeAutomateWatchedSettings(a.state.AutomateWatched)
		quietActive, quietUntil := a.getQuietHoursStatusLocked(nowUTC)
		pacerCopy := a.state.AutomatePacer
		if pacerCopy.ActiveCycleReplacements != nil {
			rep := make(map[string]int, len(pacerCopy.ActiveCycleReplacements))
			for k, v := range pacerCopy.ActiveCycleReplacements {
				rep[k] = v
			}
			pacerCopy.ActiveCycleReplacements = rep
		}
		var historyCopy []AutomateHistoryEntry
		if debugSim {
			historyCopy = append([]AutomateHistoryEntry(nil), a.state.AutomateHistory...)
		} else {
			for _, ent := range a.state.AutomateHistory {
				if !isSimulatedHistoryEntry(ent) {
					historyCopy = append(historyCopy, ent)
				}
			}
		}
		var recentRunsCopy []AutomateRunSummary
		for _, run := range a.state.RecentAutomateRuns {
			if !debugSim && isSimulatedRunSummary(run) {
				continue
			}
			recentRunsCopy = append(recentRunsCopy, *cloneAutomateRunSummary(&run))
			if len(recentRunsCopy) >= 5 {
				break
			}
		}
		var lastRunCopy *AutomateRunSummary
		if a.state.LastAutomateRun != nil && (debugSim || !isSimulatedRunSummary(*a.state.LastAutomateRun)) {
			lastRunCopy = cloneAutomateRunSummary(a.state.LastAutomateRun)
		} else if len(recentRunsCopy) > 0 {
			lastRunCopy = cloneAutomateRunSummary(&recentRunsCopy[0])
		}
		profilesCopy := append([]SiloProfileRef(nil), a.cachedSiloProfiles...)
		var watchdogCopy *WatchdogReport
		if a.state.LastWatchdogReport != nil {
			cp := *a.state.LastWatchdogReport
			watchdogCopy = &cp
		}
		labOffset := a.effectiveLabClockOffsetSecLocked()
		var labVirtualNow string
		if debugSim {
			labVirtualNow = nowUTC.Format(time.RFC3339)
		}

		resp := StateResponse{
			PluginVersion:                a.effectivePluginVersion(),
			HasMDBListKey:                a.state.MDBListAPIKey != "",
			HasSiloKey:                   a.state.SiloAPIKey != "",
			HasTMDBKey:                   strings.TrimSpace(a.state.TMDBAPIKey) != "",
			IsSupporter:                  a.isSupporterTierLocked(),
			CacheEpoch:                   epoch,
			Credentials:                  creds,
			CredentialsCheckedAt:         checkedAt,
			AutoSyncOnEvent:              a.isAutoSyncOnEventEnabled(),
			DebugLogging:                 a.state.DebugLogging,
			DebugAndSimulate:             debugSim,
			DryRunMode:                   dryRunEff,
			IsPrerelease:                 isPrerelease,
			AutomateDryRun:               autoDryRun,
			DisableGlobalQuota:           disableGlobalQuota,
			SonarrPaused:                 !automateSonarrExecutionEnabled,
			LastAutomateRun:              lastRunCopy,
			RecentAutomateRuns:           recentRunsCopy,
			PosterSettings:               normalizePosterMasterSettings(a.state.PosterSettings),
			TMDBSettings:                 normalizeTMDBBackdropSettings(a.state.TMDBSettings),
			BuiltinPosterTemplates:       BuiltinPosterTemplates(),
			PosterFonts:                  GetPosterFontCatalog(),
			PosterEmojis:                 GetPosterEmojiCatalog(),
			RateLimit:                    a.state.RateLimit,
			Profile:                      a.state.Profile,
			Stats:                        a.state.Stats,
			Achievements:                 a.state.Achievements,
			HeroBackdrops:                heroBackdrops,
			WatchlistID:                  WatchlistListID,
			PosterBackfillRunning:        a.isPosterBackfillRunning(),
			Lists:                        a.state.CachedLists,
			Rules:                        a.state.Rules,
			Libraries:                    a.cachedLibs,
			Scheduler:                    schedInfo,
			NextScheduledSyncAt:          schedInfo.NextRunAt,
			Radarr:                       toPublicArrConfigForKind("radarr", a.state.Radarr, radarrProbe),
			Sonarr:                       toPublicArrConfigForKind("sonarr", a.state.Sonarr, sonarrProbe),
			AutomateActiveCount:          a.countAutomateEnabledLocked(0),
			AutomateMaxLists:             MaxAutomateLists,
			NextAutomateID:               a.state.NextAutomateID,
			AutomateQuotaUsed:            quotaUsed,
			AutomateGlobalMovieQuotaUsed: globalMovieUsed,
			AutomateGlobalMovieQuotaCap:  globalMovieCap,
			AutomateGlobalShowQuotaUsed:  globalShowUsed,
			AutomateGlobalShowQuotaCap:   globalShowCap,
			AutomateOrders:               ordersCopy,
			AutomateHasActiveOrders:      hasActiveOrders,
			AutomateListRuntime:          listRuntime,
			AutomateConfig:               autoCfg,
			AutomatePacer:                pacerCopy,
			AutomateWatched:              watchedCfg,
			DateTimeSettings:             normalizeDateTimeSettings(a.state.DateTimeSettings),
			AutomateHistory:              historyCopy,
			AutomateSiloProfiles:         profilesCopy,
			AutomateQuietHoursActive:     quietActive,
			AutomateQuietHoursUntil:      quietUntil,
			LastWatchdogReport:           watchdogCopy,
			LabClockOffsetSec:            labOffset,
			LabVirtualNow:                labVirtualNow,
			Job:                          a.getJobStatus(),
			LastFullSync:                 a.state.LastFullSync,
			LastSyncTrigger:              a.state.LastSyncTrigger,
			LastRefreshAt:                a.state.LastRefreshAt,
			SiloPublicURL:                pubURL,
			HostLanguage:                 a.cachedLang,
		}
		a.mu.RUnlock()

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(resp)
	})

	handleGeneralSettingsPut := func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			AutoSyncOnEvent    *bool `json:"auto_sync_on_event"`
			DebugLogging       *bool `json:"debug_logging"`
			DebugAndSimulate   *bool `json:"debug_and_simulate"`
			DryRunMode         *bool `json:"dry_run_mode"`
			AutomateDryRun     *bool `json:"automate_dry_run"`
			DisableGlobalQuota *bool `json:"disable_global_quota"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		isPrerelease := a.isPrereleaseBuild()
		a.mu.Lock()
		prevAuto := a.state.AutoSyncOnEvent == nil || *a.state.AutoSyncOnEvent
		prevDebug := a.state.DebugLogging
		prevDebugSim := a.state.DebugAndSimulate
		prevDryRun := a.effectiveDryRunLocked()
		prevAutoDryRun := a.effectiveAutomateDryRunLocked()
		prevDisableGlobal := a.effectiveDisableGlobalQuotaLocked()

		if body.AutoSyncOnEvent != nil {
			a.state.AutoSyncOnEvent = body.AutoSyncOnEvent
		}
		if body.DebugLogging != nil {
			a.state.DebugLogging = *body.DebugLogging
		}
		if body.DebugAndSimulate != nil {
			a.state.DebugAndSimulate = *body.DebugAndSimulate
		}
		if body.DryRunMode != nil {
			a.state.DryRunMode = *body.DryRunMode
		}
		if body.AutomateDryRun != nil {
			a.state.AutomateDryRun = boolPtr(*body.AutomateDryRun)
		}
		if body.DisableGlobalQuota != nil {
			a.state.DisableGlobalQuota = *body.DisableGlobalQuota
		}

		autoVal := a.state.AutoSyncOnEvent == nil || *a.state.AutoSyncOnEvent
		debugVal := a.state.DebugLogging
		debugSimVal := a.state.DebugAndSimulate
		dryRunVal := a.effectiveDryRunLocked()
		autoDryRunVal := a.effectiveAutomateDryRunLocked()
		disableGlobalVal := a.effectiveDisableGlobalQuotaLocked()

		autoChanged := prevAuto != autoVal
		debugChanged := prevDebug != debugVal
		debugSimChanged := prevDebugSim != debugSimVal
		dryRunChanged := prevDryRun != dryRunVal
		autoDryRunChanged := prevAutoDryRun != autoDryRunVal
		disableGlobalChanged := prevDisableGlobal != disableGlobalVal
		if autoChanged || debugSimChanged || dryRunChanged || autoDryRunChanged || disableGlobalChanged {
			a.cacheEpoch++
		}
		err := a.saveStateLocked()
		a.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if autoChanged {
			a.enqueueJob(JobRequest{Kind: "posters", SingleListID: 0})
			a.writeLog("INFO", "CONFIG", fmt.Sprintf("Auto-sync on Silo library event set to %v", autoVal), "")
		}
		if debugChanged {
			a.writeLog("INFO", "CONFIG", fmt.Sprintf("Debug logging set to %v", debugVal), "")
		}
		if debugSimChanged {
			a.writeLog("INFO", "CONFIG", fmt.Sprintf("Debug and Simulate mode set to %v", debugSimVal), "")
		}
		if dryRunChanged {
			a.writeLog("INFO", "CONFIG", fmt.Sprintf("Dry-Run simulation mode set to %v", dryRunVal), "")
		}
		if autoDryRunChanged {
			a.writeLog("INFO", "AUTOMATE", fmt.Sprintf("Automate Dry Run set to %v", autoDryRunVal), "")
		}
		if disableGlobalChanged {
			a.writeLog("INFO", "AUTOMATE", fmt.Sprintf("Automate Disable Global Quota set to %v", disableGlobalVal), "")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                   true,
			"auto_sync_on_event":   autoVal,
			"debug_logging":        debugVal,
			"debug_and_simulate":   debugSimVal,
			"dry_run_mode":         dryRunVal,
			"is_prerelease":        isPrerelease,
			"automate_dry_run":     autoDryRunVal,
			"disable_global_quota": disableGlobalVal,
		})
	}
	mux.HandleFunc("PUT /api/settings", handleGeneralSettingsPut)
	mux.HandleFunc("PUT /api/settings/general", handleGeneralSettingsPut)

	mux.HandleFunc("POST /api/schedule", func(w http.ResponseWriter, r *http.Request) {
		if a.isAutomateTakeoverActive() {
			http.Error(w, "Nexus Automate has taken over scheduling", http.StatusConflict)
			return
		}
		var body struct {
			IntervalMinutes int `json:"interval_minutes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		sched, err := a.UpdateInternalSchedule(body.IntervalMinutes)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":        true,
			"scheduler": sched,
		})
	})

	mux.HandleFunc("POST /api/refresh", func(w http.ResponseWriter, r *http.Request) {
		a.enqueueJob(JobRequest{Kind: "refresh"})
		w.WriteHeader(http.StatusAccepted)
	})

	mux.HandleFunc("PUT /api/settings/datetime", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Timezone          *string `json:"timezone"`
			FirstDayOfWeek    *string `json:"first_day_of_week"`
			TimeFormat        *string `json:"time_format"`
			ShortDateFormat   *string `json:"short_date_format"`
			LongDateFormat    *string `json:"long_date_format"`
			ShowRelativeDates *bool   `json:"show_relative_dates"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if body.Timezone != nil {
			tz := strings.TrimSpace(*body.Timezone)
			if tz != "" && !strings.EqualFold(tz, "auto") {
				if _, loadErr := time.LoadLocation(tz); loadErr != nil {
					http.Error(w, fmt.Sprintf("invalid IANA timezone %q", tz), http.StatusBadRequest)
					return
				}
			}
		}

		a.mu.Lock()
		cur := normalizeDateTimeSettings(a.state.DateTimeSettings)
		if body.Timezone != nil {
			cur.Timezone = strings.TrimSpace(*body.Timezone)
		}
		if body.FirstDayOfWeek != nil {
			cur.FirstDayOfWeek = strings.TrimSpace(*body.FirstDayOfWeek)
		}
		if body.TimeFormat != nil {
			cur.TimeFormat = strings.TrimSpace(*body.TimeFormat)
		}
		if body.ShortDateFormat != nil {
			cur.ShortDateFormat = strings.TrimSpace(*body.ShortDateFormat)
		}
		if body.LongDateFormat != nil {
			cur.LongDateFormat = strings.TrimSpace(*body.LongDateFormat)
		}
		if body.ShowRelativeDates != nil {
			cur.ShowRelativeDates = *body.ShowRelativeDates
		}
		saved := normalizeDateTimeSettings(&cur)
		a.state.DateTimeSettings = &saved
		a.cacheEpoch++
		err := a.saveStateLocked()
		a.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		a.wakeAutomatePacer()
		a.writeLog("INFO", "CONFIG", fmt.Sprintf("Updated Date & Time settings (tz=%s, week=%s, time=%s, short=%s, relative=%v)", saved.Timezone, saved.FirstDayOfWeek, saved.TimeFormat, saved.ShortDateFormat, saved.ShowRelativeDates), "")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                 true,
			"date_time_settings": saved,
		})
	})

	mux.HandleFunc("PUT /api/rules", func(w http.ResponseWriter, r *http.Request) {
		var incoming ListSyncRule
		if err := json.NewDecoder(r.Body).Decode(&incoming); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		incoming.SortOrder = NormalizeSortOrder(incoming.SortOrder)
		incomingDesc := sanitizeRuleDescription(incoming.Description)
		incoming.PosterText = strings.TrimSpace(incoming.PosterText)
		if incoming.PosterCustom != nil {
			norm := normalizePosterConfig(*incoming.PosterCustom)
			incoming.PosterCustom = &norm
		}

		a.mu.Lock()
		master := normalizePosterMasterSettings(a.state.PosterSettings)
		autoSyncLib := a.state.AutoSyncOnEvent == nil || *a.state.AutoSyncOnEvent
		var meta MDBListMeta
		var hasMeta bool
		for _, cl := range a.state.CachedLists {
			if cl.ID == incoming.ListID {
				meta = cl
				hasMeta = true
				break
			}
		}

		var existing *ListSyncRule
		if ex, ok := a.state.Rules[incoming.ListID]; ok {
			existing = ex
			incoming.SiloCollectionID = existing.SiloCollectionID
			incoming.LastSyncAt = existing.LastSyncAt
			incoming.LastMatchedCount = existing.LastMatchedCount
			incoming.LastTotalCount = existing.LastTotalCount
			incoming.LastStatus = existing.LastStatus
			incoming.LastSyncedDescription = existing.LastSyncedDescription
			incoming.LastPosterHash = existing.LastPosterHash
			incoming.SiloPosterIsCollage = existing.SiloPosterIsCollage
			incoming.AutomateConfigured = existing.AutomateConfigured
			incoming.AutomateQualityProfileID = existing.AutomateQualityProfileID
			incoming.AutomateRootFolder = existing.AutomateRootFolder
			incoming.AutomateDailyLimit = existing.AutomateDailyLimit
			incoming.AutomateDeleteWatched = existing.AutomateDeleteWatched
			if incoming.AutomateUnmonitorCompleted == nil {
				incoming.AutomateUnmonitorCompleted = existing.AutomateUnmonitorCompleted
			}
			if strings.TrimSpace(incoming.AutomateMedia) == "" {
				incoming.AutomateMedia = NormalizeAutomateMedia(existing.AutomateMedia, DefaultAutomateMediaForMeta(meta, hasMeta))
			} else {
				incoming.AutomateMedia = NormalizeAutomateMedia(incoming.AutomateMedia, DefaultAutomateMediaForMeta(meta, hasMeta))
			}
			if strings.TrimSpace(incoming.AutomateGetMode) == "" {
				incoming.AutomateGetMode = NormalizeAutomateGetMode(existing.AutomateGetMode)
			} else {
				incoming.AutomateGetMode = NormalizeAutomateGetMode(incoming.AutomateGetMode)
			}
			if incoming.PosterAutoArtworkURL == "" {
				incoming.PosterAutoArtworkURL = existing.PosterAutoArtworkURL
			}
			incoming.PendingLibraryPush = existing.PendingLibraryPush || !sameStringSet(existing.LibraryIDs, incoming.LibraryIDs)
			incoming.PendingTitlePush = existing.PendingTitlePush || (strings.TrimSpace(existing.CustomTitle) != strings.TrimSpace(incoming.CustomTitle))
			incoming.PendingDescriptionPush = existing.PendingDescriptionPush || (sanitizeRuleDescription(existing.Description) != incomingDesc)
			incoming.Description = incomingDesc

			oldHash := ComputePosterSpecHash(resolvePosterSpec(existing, meta, hasMeta, master, autoSyncLib))
			newHash := ComputePosterSpecHash(resolvePosterSpec(&incoming, meta, hasMeta, master, autoSyncLib))
			posterChanged := oldHash != newHash ||
				isPosterEnabledForRule(existing, master) != isPosterEnabledForRule(&incoming, master) ||
				isPosterAutoTitleForRule(existing) != isPosterAutoTitleForRule(&incoming) ||
				isPosterUseDefaultForRule(existing) != isPosterUseDefaultForRule(&incoming)
			incoming.PendingPosterPush = existing.PendingPosterPush || posterChanged
			if posterChanged {
				a.cacheEpoch++
			}

			if incoming.Enabled {
				incoming.DeletedInSilo = false
			}
		} else {
			incoming.Description = incomingDesc
			incoming.AutomateConfigured = false
			incoming.AutomateMedia = NormalizeAutomateMedia(incoming.AutomateMedia, DefaultAutomateMediaForMeta(meta, hasMeta))
			incoming.AutomateGetMode = NormalizeAutomateGetMode(incoming.AutomateGetMode)
			incoming.PendingPosterPush = isPosterEnabledForRule(&incoming, master)
		}

		prevTakeover := a.hasActiveAutomateTakeoverLocked()
		if err := a.applyAutomateRuleFieldsLocked(existing, &incoming); err != nil {
			a.mu.Unlock()
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		a.state.Rules[incoming.ListID] = &incoming
		newTakeover := a.hasActiveAutomateTakeoverLocked()
		if prevTakeover != newTakeover {
			a.refreshNextScheduledSyncLocked(time.Now().UTC())
		}
		err := a.saveStateLocked()
		a.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if prevTakeover != newTakeover {
			a.wakeScheduler()
		}

		a.writeLog("INFO", "CONFIG", fmt.Sprintf("Updated rule for list #%d (enabled=%v, automate=%v, automate_id=%d, sort_order=%s, libs=%v)", incoming.ListID, incoming.Enabled, incoming.AutomateEnabled, incoming.AutomateID, incoming.SortOrder, incoming.LibraryIDs), "")
		w.WriteHeader(http.StatusNoContent)
	})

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
		type globalConfigPatch struct {
			PauseEnabled    *bool   `json:"pause_enabled"`
			PauseStartLocal *string `json:"pause_start_local"`
			PauseEndLocal   *string `json:"pause_end_local"`
			SettleMinutes   *int    `json:"settle_minutes"`
			MinFreeDiskGB   *int    `json:"min_free_disk_gb"`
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
			if body.AutomateConfig.PauseStartLocal != nil {
				cfg.PauseStartLocal = strings.TrimSpace(*body.AutomateConfig.PauseStartLocal)
			}
			if body.AutomateConfig.PauseEndLocal != nil {
				cfg.PauseEndLocal = strings.TrimSpace(*body.AutomateConfig.PauseEndLocal)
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
		err := a.saveStateLocked()
		radCfg := a.state.Radarr
		sonCfg := a.state.Sonarr
		savedAutoCfg := a.state.AutomateConfig
		savedWatched := a.state.AutomateWatched
		a.mu.Unlock()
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
			"automate_dry_run":     autoDryRunVal,
			"disable_global_quota": disableGlobalVal,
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

	mux.HandleFunc("POST /api/automate/run", func(w http.ResponseWriter, r *http.Request) {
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
		err := a.saveStateLocked()
		schedInfo := a.schedulerInfoLocked()
		activeCount := a.countAutomateEnabledLocked(0)
		savedRule := *rule
		a.mu.Unlock()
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

	mux.HandleFunc("POST /api/lists/preview-posters", func(w http.ResponseWriter, r *http.Request) {
		listID, err := strconv.Atoi(r.URL.Query().Get("list_id"))
		if err != nil || listID == 0 {
			http.Error(w, "invalid list_id", http.StatusBadRequest)
			return
		}
		sortOrder := strings.TrimSpace(r.URL.Query().Get("sort_order"))
		posters, err := a.RefreshPreviewPostersForList(r.Context(), listID, sortOrder)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if posters == nil {
			posters = []string{}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":              true,
			"list_id":         listID,
			"preview_posters": posters,
		})
	})

	mux.HandleFunc("POST /api/sync", func(w http.ResponseWriter, r *http.Request) {
		listID, _ := strconv.Atoi(r.URL.Query().Get("list_id"))
		a.enqueueJob(JobRequest{Kind: "sync", SingleListID: listID, Trigger: "manual"})
		w.WriteHeader(http.StatusAccepted)
	})

	mux.HandleFunc("POST /api/delete-collection", func(w http.ResponseWriter, r *http.Request) {
		listID, err := strconv.Atoi(r.URL.Query().Get("list_id"))
		if err != nil || listID == 0 {
			http.Error(w, "invalid list_id", http.StatusBadRequest)
			return
		}
		if err := a.DeleteSiloCollection(r.Context(), listID); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("GET /api/mdblist/discover", func(w http.ResponseWriter, r *http.Request) {
		mode := strings.TrimSpace(r.URL.Query().Get("mode"))
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if q == "" {
			q = strings.TrimSpace(r.URL.Query().Get("query"))
		}
		media := strings.TrimSpace(r.URL.Query().Get("media"))
		if media == "" {
			media = strings.TrimSpace(r.URL.Query().Get("mediatype"))
		}
		results, err := a.DiscoverMDBListWithMedia(r.Context(), mode, q, media)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	})

	mux.HandleFunc("POST /api/mdblist/like", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ListID      int    `json:"list_id"`
			Category    string `json:"category"`
			Slug        string `json:"slug"`
			Name        string `json:"name"`
			Description string `json:"description"`
			MediaType   string `json:"mediatype"`
			Items       int    `json:"items"`
			Movies      int    `json:"movies"`
			Shows       int    `json:"shows"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		var reqMeta MDBListMeta
		if strings.EqualFold(strings.TrimSpace(body.Category), "official") {
			slug := strings.TrimSpace(body.Slug)
			if slug == "" {
				http.Error(w, "invalid official list slug", http.StatusBadRequest)
				return
			}
			desc := body.Description
			reqMeta = MDBListMeta{
				ID:          body.ListID,
				Name:        strings.TrimSpace(body.Name),
				Slug:        slug,
				UserName:    "official",
				Category:    "official",
				Description: &desc,
				Items:       body.Items,
				Movies:      body.Movies,
				Shows:       body.Shows,
			}
		} else {
			if body.ListID <= 0 {
				http.Error(w, "invalid list_id", http.StatusBadRequest)
				return
			}
			reqMeta = MDBListMeta{ID: body.ListID}
		}
		addedID, err := a.SaveDiscoverList(r.Context(), reqMeta, body.MediaType)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		a.mu.RLock()
		resp := map[string]any{
			"ok":            true,
			"added_list_id": addedID,
			"lists":         a.state.CachedLists,
			"rules":         a.state.Rules,
		}
		a.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})

	mux.HandleFunc("POST /api/mdblist/unlike", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ListID int `json:"list_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ListID == 0 || body.ListID == WatchlistListID {
			http.Error(w, "invalid list_id", http.StatusBadRequest)
			return
		}
		if err := a.RemoveDiscoverList(r.Context(), body.ListID); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		a.mu.RLock()
		resp := map[string]any{
			"ok":    true,
			"lists": a.state.CachedLists,
			"rules": a.state.Rules,
		}
		a.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})

	mux.HandleFunc("GET /api/logs", func(w http.ResponseWriter, r *http.Request) {
		entries := a.readLogs()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"entries": entries})
	})

	mux.HandleFunc("GET /api/logs/anonymized", func(w http.ResponseWriter, r *http.Request) {
		report := a.BuildAnonymizedReportLog()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"report": report})
	})

	mux.HandleFunc("GET /api/logs/debug-download", func(w http.ResponseWriter, r *http.Request) {
		content := a.BuildDebugDownloadLog()
		filename := fmt.Sprintf("nexus-debug-log-%s.log", time.Now().UTC().Format("2006-01-02"))
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_, _ = w.Write([]byte(content))
	})

	mux.HandleFunc("GET /api/changelog", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"markdown": embeddedChangelog,
			"version":  pluginVersion,
		})
	})

	mux.HandleFunc("DELETE /api/logs", func(w http.ResponseWriter, r *http.Request) {
		if err := a.clearLogs(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		a.writeLog("INFO", "SYSTEM", "Log cleared by administrator", "")
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("GET /api/poster/preview", func(w http.ResponseWriter, r *http.Request) {
		listID, _ := strconv.Atoi(r.URL.Query().Get("list_id"))

		a.mu.RLock()
		rule := a.state.Rules[listID]
		var meta MDBListMeta
		var hasMeta bool
		for _, cl := range a.state.CachedLists {
			if cl.ID == listID {
				meta = cl
				hasMeta = true
				break
			}
		}
		master := normalizePosterMasterSettings(a.state.PosterSettings)
		autoSyncLib := a.state.AutoSyncOnEvent == nil || *a.state.AutoSyncOnEvent
		a.mu.RUnlock()

		var spec CollectionPosterSpec
		if listID == 0 {
			masterRule := ListSyncRule{Enabled: true, PosterUseDefault: boolPtr(true)}
			spec = a.preparePosterSpec(r.Context(), 0, &masterRule, MDBListMeta{Name: "Nexus Collection"}, true, master, autoSyncLib, false)
		} else {
			spec = a.preparePosterSpec(r.Context(), listID, rule, meta, hasMeta, master, autoSyncLib, true)
		}

		jpgBytes, err := RenderPosterJPEG(spec)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_, _ = w.Write(jpgBytes)
	})

	mux.HandleFunc("POST /api/poster/preview", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ListID           int           `json:"list_id"`
			Text             string        `json:"text"`
			PosterText       string        `json:"poster_text"`
			PosterAutoTitle  *bool         `json:"poster_auto_title"`
			PosterUseDefault *bool         `json:"poster_use_default"`
			PosterTemplateID string        `json:"poster_template_id"`
			PosterCustom     *PosterConfig `json:"poster_custom"`
			Config           *PosterConfig `json:"config"`
			SyncEnabled      *bool         `json:"sync_enabled"`
			AutoSyncLibrary  *bool         `json:"auto_sync_library"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		a.mu.RLock()
		master := normalizePosterMasterSettings(a.state.PosterSettings)
		autoSyncLib := a.state.AutoSyncOnEvent == nil || *a.state.AutoSyncOnEvent
		existingRule := a.state.Rules[body.ListID]
		var meta MDBListMeta
		var hasMeta bool
		for _, cl := range a.state.CachedLists {
			if cl.ID == body.ListID {
				meta = cl
				hasMeta = true
				break
			}
		}
		a.mu.RUnlock()

		if body.AutoSyncLibrary != nil {
			autoSyncLib = *body.AutoSyncLibrary
		}

		var tempRule ListSyncRule
		if body.ListID != 0 && existingRule != nil {
			tempRule = *existingRule
		} else {
			tempRule.ListID = body.ListID
			tempRule.Enabled = true
		}
		if body.PosterAutoTitle != nil {
			tempRule.PosterAutoTitle = body.PosterAutoTitle
		}
		if body.PosterText != "" || body.Text != "" {
			txt := body.PosterText
			if txt == "" {
				txt = body.Text
			}
			tempRule.PosterText = txt
			if tempRule.PosterAutoTitle == nil && body.PosterText != "" {
				tempRule.PosterAutoTitle = boolPtr(false)
			}
		} else if body.ListID != 0 {
			tempRule.PosterText = ""
		}
		if body.PosterUseDefault != nil {
			tempRule.PosterUseDefault = body.PosterUseDefault
		}
		if body.PosterTemplateID != "" {
			tempRule.PosterTemplateID = body.PosterTemplateID
		}
		if body.Config != nil {
			cfg := normalizePosterConfig(*body.Config)
			tempRule.PosterCustom = &cfg
			tempRule.PosterUseDefault = boolPtr(false)
		} else if body.PosterCustom != nil {
			cfg := normalizePosterConfig(*body.PosterCustom)
			tempRule.PosterCustom = &cfg
		}
		if body.SyncEnabled != nil {
			tempRule.Enabled = *body.SyncEnabled
		}

		if body.ListID == 0 {
			txt := strings.TrimSpace(body.Text)
			if txt == "" {
				txt = strings.TrimSpace(body.PosterText)
			}
			if txt == "" {
				txt = "Nexus Collection"
			}
			meta = MDBListMeta{Name: txt}
			hasMeta = true
			tempRule.PosterText = txt
			tempRule.PosterAutoTitle = boolPtr(false)
		}

		spec := a.preparePosterSpec(r.Context(), body.ListID, &tempRule, meta, hasMeta, master, autoSyncLib, false)

		jpgBytes, err := RenderPosterJPEG(spec)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_, _ = w.Write(jpgBytes)
	})

	mux.HandleFunc("PUT /api/poster/settings", func(w http.ResponseWriter, r *http.Request) {
		var incoming PosterMasterSettings
		if err := json.NewDecoder(r.Body).Decode(&incoming); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		userTplCount := 0
		seenUserTpl := make(map[string]bool)
		for _, tpl := range incoming.Templates {
			id := strings.TrimSpace(tpl.ID)
			name := strings.TrimSpace(tpl.Name)
			if id == "" || name == "" || tpl.BuiltIn || seenUserTpl[id] {
				continue
			}
			seenUserTpl[id] = true
			userTplCount++
		}
		if userTplCount > posterMaxUserTemplates {
			http.Error(w, fmt.Sprintf("maximum %d saved user templates allowed", posterMaxUserTemplates), http.StatusBadRequest)
			return
		}

		normalized := normalizePosterMasterSettings(incoming)

		a.mu.Lock()
		a.state.PosterSettings = normalized
		a.cacheEpoch++
		hasSiloKey := a.state.SiloAPIKey != ""
		err := a.saveStateLocked()
		a.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		skipJob := r.URL.Query().Get("skip_job") == "1" || r.URL.Query().Get("skip_job") == "true"
		if hasSiloKey && !skipJob {
			a.enqueueJob(JobRequest{Kind: "posters", SingleListID: 0})
		}
		a.writeLog("INFO", "CONFIG", fmt.Sprintf("Updated Poster Designer Master Settings (default_enabled=%v, template=%s)", *normalized.EnabledByDefault, normalized.DefaultTemplateID), "")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":              true,
			"poster_settings": normalized,
		})
	})

	mux.HandleFunc("POST /api/poster/regenerate", func(w http.ResponseWriter, r *http.Request) {
		a.enqueueJob(JobRequest{Kind: "posters", SingleListID: 1})
		w.WriteHeader(http.StatusAccepted)
	})

	mux.HandleFunc("GET /api/poster/artwork", func(w http.ResponseWriter, r *http.Request) {
		listID, _ := strconv.Atoi(r.URL.Query().Get("list_id"))
		shuffle := r.URL.Query().Get("shuffle") == "1" || r.URL.Query().Get("shuffle") == "true"
		source := strings.TrimSpace(r.URL.Query().Get("source"))
		genre := strings.TrimSpace(r.URL.Query().Get("genre"))
		if genre == "" && strings.HasPrefix(strings.ToLower(source), "genre:") {
			genre = strings.TrimSpace(source[len("genre:"):])
		}

		var allURLs []string
		if genre != "" {
			if a.tmdbAPIKey() == "" {
				http.Error(w, "TMDB API key is not configured", http.StatusBadRequest)
				return
			}
			var err error
			allURLs, err = a.collectTMDBGenreTextlessArtworkURLs(r.Context(), genre, shuffle)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
		} else {
			a.mu.RLock()
			var meta MDBListMeta
			var hasMeta bool
			for _, cl := range a.state.CachedLists {
				if cl.ID == listID {
					meta = cl
					hasMeta = true
					break
				}
			}
			rule := a.state.Rules[listID]
			colID := ""
			if rule != nil {
				colID = rule.SiloCollectionID
			}
			a.mu.RUnlock()

			allURLs = a.collectListArtworkURLs(r.Context(), listID, meta, hasMeta, colID, shuffle)
		}

		total := len(allURLs)
		urls := allURLs
		if len(urls) > 18 {
			urls = urls[:18]
		}
		if urls == nil {
			urls = []string{}
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"urls":  urls,
			"total": total,
		})
	})

	mux.HandleFunc("POST /api/poster/extract-colors", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		primary, secondary, err := a.ExtractColorsFromImageURL(r.Context(), body.URL)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"primary_color":   primary,
			"secondary_color": secondary,
		})
	})

	mux.HandleFunc("DELETE /api/poster", func(w http.ResponseWriter, r *http.Request) {
		listID, err := strconv.Atoi(r.URL.Query().Get("list_id"))
		if err != nil || listID == 0 {
			http.Error(w, "invalid list_id", http.StatusBadRequest)
			return
		}
		a.mu.RLock()
		rule := a.state.Rules[listID]
		colID := ""
		if rule != nil {
			colID = rule.SiloCollectionID
		}
		a.mu.RUnlock()

		if colID != "" {
			if err := a.DeleteCollectionPoster(r.Context(), colID); err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
		}

		if a.isDryRunMode() {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		a.mu.Lock()
		if r := a.state.Rules[listID]; r != nil {
			r.LastPosterHash = ""
			r.PendingPosterPush = false
			r.SiloPosterIsCollage = true
			_ = a.saveStateLocked()
		}
		a.cacheEpoch++
		a.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("PUT /api/tmdb/settings", func(w http.ResponseWriter, r *http.Request) {
		var incoming TMDBBackdropSettings
		if err := json.NewDecoder(r.Body).Decode(&incoming); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		normalized := normalizeTMDBBackdropSettings(incoming)
		a.mu.Lock()
		a.state.TMDBSettings = normalized
		err := a.saveStateLocked()
		a.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		a.writeLog("INFO", "CONFIG", fmt.Sprintf("Updated TMDB backdrop settings (interval=%ds, fade=%ds, ken_burns=%s)", normalized.SlideIntervalSec, normalized.FadeDurationSec, normalized.KenBurnsMode), "")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":            true,
			"tmdb_settings": normalized,
		})
	})

	mux.HandleFunc("POST /api/credentials/validate", func(w http.ResponseWriter, r *http.Request) {
		creds, checkedAt := a.ValidateAllCredentials(r.Context())
		reqValid := a.areRequiredCredentialsValid()
		tmdbValid := a.isTMDBValid()
		if reqValid {
			a.mu.RLock()
			needInitial := len(a.state.CachedLists) == 0 || a.state.Profile == nil
			a.mu.RUnlock()
			if needInitial && !a.getJobStatus().Running {
				a.enqueueJob(JobRequest{Kind: "refresh"})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                     true,
			"credentials":            creds,
			"credentials_checked_at": checkedAt,
			"required_valid":         reqValid,
			"tmdb_valid":             tmdbValid,
		})
	})

	mux.HandleFunc("POST /api/tmdb/backdrops/refresh", func(w http.ResponseWriter, r *http.Request) {
		if !a.isTMDBValid() {
			http.Error(w, "TMDB API key is not configured or invalid", http.StatusBadRequest)
			return
		}
		backdrops, err := a.ForceRefreshHeroBackdrops(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":             true,
			"hero_backdrops": backdrops,
			"count":          len(backdrops),
		})
	})

	mux.HandleFunc("GET /api/tmdb/search", func(w http.ResponseWriter, r *http.Request) {
		if a.tmdbAPIKey() == "" {
			http.Error(w, "TMDB API key is not configured", http.StatusBadRequest)
			return
		}
		mediaType := strings.TrimSpace(r.URL.Query().Get("type"))
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		results, err := a.SearchTMDBTitles(r.Context(), mediaType, q)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if results == nil {
			results = []TMDBSearchResult{}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": results,
		})
	})

	mux.HandleFunc("GET /api/tmdb/title-posters", func(w http.ResponseWriter, r *http.Request) {
		if a.tmdbAPIKey() == "" {
			http.Error(w, "TMDB API key is not configured", http.StatusBadRequest)
			return
		}
		mediaType := strings.TrimSpace(r.URL.Query().Get("type"))
		tmdbID, err := strconv.Atoi(r.URL.Query().Get("tmdb_id"))
		if err != nil || tmdbID <= 0 {
			http.Error(w, "invalid tmdb_id", http.StatusBadRequest)
			return
		}
		shuffle := r.URL.Query().Get("shuffle") == "1" || r.URL.Query().Get("shuffle") == "true"

		allURLs, err := a.GetTMDBTitlePosters(r.Context(), mediaType, tmdbID, shuffle)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		total := len(allURLs)
		urls := allURLs
		if len(urls) > 18 {
			urls = urls[:18]
		}
		if urls == nil {
			urls = []string{}
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"urls":  urls,
			"total": total,
		})
	})

	mux.HandleFunc("GET /api/poster/emojis", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"emojis": GetPosterEmojiCatalog(),
		})
	})

	mux.HandleFunc("GET /api/poster/emoji", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("code")
		if q == "" {
			q = r.URL.Query().Get("emoji")
		}
		pngBytes, ok := getEmojiPNGBytes(q)
		if !ok {
			http.Error(w, "emoji not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		_, _ = w.Write(pngBytes)
	})

	return mux
}
