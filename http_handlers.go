package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func acceptsGzip(r *http.Request) bool {
	if r == nil {
		return false
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip")
}

func writeBytesWithGzip(w http.ResponseWriter, r *http.Request, contentType string, raw []byte) {
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	if acceptsGzip(r) && len(raw) >= 512 {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		if _, err := gz.Write(raw); err == nil && gz.Close() == nil {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Add("Vary", "Accept-Encoding")
			_, _ = w.Write(buf.Bytes())
			return
		}
	}
	_, _ = w.Write(raw)
}

func writeJSONWithGzip(w http.ResponseWriter, r *http.Request, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeBytesWithGzip(w, r, "application/json", append(raw, '\n'))
}

var (
	localeTagRe    = regexp.MustCompile(`^[A-Za-z0-9]{1,8}(?:-[A-Za-z0-9]{1,8})*$`)
	uiLinkTagRe    = regexp.MustCompile(`<link\b[^>]*>`)
	uiHrefAttrRe   = regexp.MustCompile(`href="([^"]+)"`)
	uiRelAttrRe    = regexp.MustCompile(`rel="([^"]+)"`)
	uiScriptTagRe  = regexp.MustCompile(`<script\b[^>]*\bsrc="(\./[^"]+\.js)"[^>]*>\s*</script>`)
)

func extractUIAssetsFromHTML(indexHTML string) ([]string, []string) {
	cssAssets := make([]string, 0, 8)
	for _, m := range uiLinkTagRe.FindAllString(indexHTML, -1) {
		relM := uiRelAttrRe.FindStringSubmatch(m)
		if len(relM) < 2 || strings.TrimSpace(relM[1]) != "stylesheet" {
			continue
		}
		hrefM := uiHrefAttrRe.FindStringSubmatch(m)
		if len(hrefM) < 2 {
			continue
		}
		href := strings.TrimSpace(hrefM[1])
		if strings.HasPrefix(href, "./") && strings.HasSuffix(href, ".css") {
			cssAssets = append(cssAssets, "ui/"+strings.TrimPrefix(href, "./"))
		}
	}
	jsAssets := make([]string, 0, 12)
	for _, m := range uiScriptTagRe.FindAllStringSubmatch(indexHTML, -1) {
		if len(m) < 2 {
			continue
		}
		src := strings.TrimSpace(m[1])
		if strings.HasPrefix(src, "./") && strings.HasSuffix(src, ".js") {
			jsAssets = append(jsAssets, "ui/"+strings.TrimPrefix(src, "./"))
		}
	}
	return cssAssets, jsAssets
}

func readEmbeddedEnBaseJSON() (string, error) {
	raw, err := embeddedUI.ReadFile("ui/locales/en.json")
	if err != nil {
		return "", err
	}
	var parsed map[string]string
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("parse ui/locales/en.json: %w", err)
	}
	safeJSON, err := json.Marshal(parsed)
	if err != nil {
		return "", err
	}
	return string(safeJSON), nil
}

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

func readConcatEmbeddedAssets(paths []string) (string, error) {
	var b strings.Builder
	for i, p := range paths {
		raw, err := embeddedUI.ReadFile(p)
		if err != nil {
			return "", err
		}
		if i > 0 {
			b.WriteByte('\n')
		}
		b.Write(raw)
	}
	return b.String(), nil
}

func (a *App) getCachedUIBaseHTML() (string, error) {
	a.cachedUIBaseOnce.Do(func() {
		data, err := embeddedUI.ReadFile("ui/index.html")
		if err != nil {
			a.cachedUIBaseErr = err
			return
		}
		htmlOut := string(data)
		cssModules, jsModules := extractUIAssetsFromHTML(htmlOut)
		if len(cssModules) == 0 || len(jsModules) == 0 {
			a.cachedUIBaseErr = fmt.Errorf("missing CSS or JS module references in ui/index.html (css=%d js=%d)", len(cssModules), len(jsModules))
			return
		}
		cssData, err := readConcatEmbeddedAssets(cssModules)
		if err != nil {
			a.cachedUIBaseErr = err
			return
		}
		jsData, err := readConcatEmbeddedAssets(jsModules)
		if err != nil {
			a.cachedUIBaseErr = err
			return
		}
		enBaseJSON, err := readEmbeddedEnBaseJSON()
		if err != nil {
			a.cachedUIBaseErr = err
			return
		}

		cssInserted := false
		htmlOut = uiLinkTagRe.ReplaceAllStringFunc(htmlOut, func(tag string) string {
			relM := uiRelAttrRe.FindStringSubmatch(tag)
			hrefM := uiHrefAttrRe.FindStringSubmatch(tag)
			if len(relM) >= 2 && strings.TrimSpace(relM[1]) == "stylesheet" &&
				len(hrefM) >= 2 && strings.HasPrefix(strings.TrimSpace(hrefM[1]), "./") && strings.HasSuffix(strings.TrimSpace(hrefM[1]), ".css") {
				if !cssInserted {
					cssInserted = true
					return "<style>\n" + cssData + "\n</style>"
				}
				return ""
			}
			return tag
		})

		jsInserted := false
		htmlOut = uiScriptTagRe.ReplaceAllStringFunc(htmlOut, func(_ string) string {
			if !jsInserted {
				jsInserted = true
				return "<script>window.__NEXUS_EN_BASE = " + enBaseJSON + ";</script>\n<script>\n" + jsData + "\n</script>"
			}
			return ""
		})
		a.cachedUIBaseHTML = htmlOut
	})
	return a.cachedUIBaseHTML, a.cachedUIBaseErr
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
		html, err := a.getCachedUIBaseHTML()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		lang := extractHostLocale(r)
		html = strings.Replace(html, `data-host-lang="en"`, `data-host-lang="`+lang+`"`, 1)
		if strings.EqualFold(r.Header.Get("X-Silo-Theme"), "light") {
			html = strings.Replace(html, `data-theme="midnight-cinema"`, `data-theme="midnight-cinema" class="light"`, 1)
		}
		writeBytesWithGzip(w, r, "text/html; charset=utf-8", []byte(html))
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

		forecast := a.buildAutomate48hForecastLocked(nowUTC)
		resp := StateResponse{
			PluginVersion:                a.effectivePluginVersion(),
			HasMDBListKey:                a.state.MDBListAPIKey != "",
			HasSiloKey:                   a.state.SiloAPIKey != "",
			HasTMDBKey:                   strings.TrimSpace(a.state.TMDBAPIKey) != "",
			IsSupporter:                  a.isSupporterTierLocked(),
			CacheEpoch:                   epoch,
			Credentials:                  creds,
			CredentialsCheckedAt:         checkedAt,
			AutoSyncOnEvent:              a.isAutoSyncOnEventEnabledLocked(),
			OpenMDBListInBrowser:         a.isOpenMDBListInBrowserEnabledLocked(),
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
			AutomateStats:                a.buildAutomateStatsOverviewLocked(nowUTC),
			AutomateJobForecast:          &forecast,
			LabClockOffsetSec:            labOffset,
			LabVirtualNow:                labVirtualNow,
			Job:                          a.getJobStatus(),
			LastFullSync:                 a.state.LastFullSync,
			LastSyncTrigger:              a.state.LastSyncTrigger,
			LastRefreshAt:                a.state.LastRefreshAt,
			SiloPublicURL:                pubURL,
			HostLanguage:                 a.cachedLang,
			Telegram:                     a.buildTelegramPublicStateLocked(),
			NexusTalk:                    a.buildNexusTalkPublicConfigLocked(),
			ShareProviders:               a.ensureShareRegistry().ListProviderInfo(),
			NexusTalkListID:              NexusTalkListID,
		}
		a.mu.RUnlock()

		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		writeJSONWithGzip(w, r, resp)
	})

	handleGeneralSettingsPut := func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			AutoSyncOnEvent      *bool `json:"auto_sync_on_event"`
			OpenMDBListInBrowser *bool `json:"open_mdblist_in_browser"`
			DebugLogging         *bool `json:"debug_logging"`
			DebugAndSimulate     *bool `json:"debug_and_simulate"`
			DryRunMode           *bool `json:"dry_run_mode"`
			AutomateDryRun       *bool `json:"automate_dry_run"`
			DisableGlobalQuota   *bool `json:"disable_global_quota"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		isPrerelease := a.isPrereleaseBuild()
		a.mu.Lock()
		prevAuto := a.state.AutoSyncOnEvent == nil || *a.state.AutoSyncOnEvent
		prevOpenBrowser := a.isOpenMDBListInBrowserEnabledLocked()
		prevDebug := a.state.DebugLogging
		prevDebugSim := a.state.DebugAndSimulate
		prevDryRun := a.effectiveDryRunLocked()
		prevAutoDryRun := a.effectiveAutomateDryRunLocked()
		prevDisableGlobal := a.effectiveDisableGlobalQuotaLocked()

		if body.AutoSyncOnEvent != nil {
			a.state.AutoSyncOnEvent = body.AutoSyncOnEvent
		}
		if body.OpenMDBListInBrowser != nil {
			a.state.OpenMDBListInBrowser = boolPtr(*body.OpenMDBListInBrowser)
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
		openBrowserVal := a.isOpenMDBListInBrowserEnabledLocked()
		debugVal := a.state.DebugLogging
		debugSimVal := a.state.DebugAndSimulate
		dryRunVal := a.effectiveDryRunLocked()
		autoDryRunVal := a.effectiveAutomateDryRunLocked()
		disableGlobalVal := a.effectiveDisableGlobalQuotaLocked()

		autoChanged := prevAuto != autoVal
		openBrowserChanged := prevOpenBrowser != openBrowserVal
		debugChanged := prevDebug != debugVal
		debugSimChanged := prevDebugSim != debugSimVal
		dryRunChanged := prevDryRun != dryRunVal
		autoDryRunChanged := prevAutoDryRun != autoDryRunVal
		disableGlobalChanged := prevDisableGlobal != disableGlobalVal
		if autoChanged || openBrowserChanged || debugSimChanged || dryRunChanged || autoDryRunChanged || disableGlobalChanged {
			a.cacheEpoch++
		}
		rawState, err := a.serializeStateLocked()
		a.mu.Unlock()
		if err == nil {
			err = a.writeSerializedState(rawState)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if autoChanged {
			a.enqueueJob(JobRequest{Kind: "posters", SingleListID: 0})
			a.writeLog("INFO", "CONFIG", fmt.Sprintf("Auto-sync on Silo library event set to %v", autoVal), "")
		}
		if openBrowserChanged {
			a.writeLog("INFO", "CONFIG", fmt.Sprintf("Open links to MDBList in browser set to %v", openBrowserVal), "")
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
			"ok":                      true,
			"auto_sync_on_event":      autoVal,
			"open_mdblist_in_browser": openBrowserVal,
			"debug_logging":           debugVal,
			"debug_and_simulate":      debugSimVal,
			"dry_run_mode":            dryRunVal,
			"is_prerelease":           isPrerelease,
			"automate_dry_run":        autoDryRunVal,
			"disable_global_quota":    disableGlobalVal,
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
		rawState, err := a.serializeStateLocked()
		a.mu.Unlock()
		if err == nil {
			err = a.writeSerializedState(rawState)
		}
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
		if a.isConfirmedFreeTier() {
			http.Error(w, freeTierMutationErrMsg, http.StatusForbidden)
			return
		}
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
		rawState, err := a.serializeStateLocked()
		a.mu.Unlock()
		if err == nil {
			err = a.writeSerializedState(rawState)
		}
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


	a.registerAutomateRoutes(mux)
	a.registerTelegramRoutes(mux)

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
		if a.isConfirmedFreeTier() {
			http.Error(w, freeTierMutationErrMsg, http.StatusForbidden)
			return
		}
		listID, _ := strconv.Atoi(r.URL.Query().Get("list_id"))
		a.enqueueJob(JobRequest{Kind: "sync", SingleListID: listID, Trigger: "manual"})
		w.WriteHeader(http.StatusAccepted)
	})

	mux.HandleFunc("GET /api/mdblist/open", func(w http.ResponseWriter, r *http.Request) {
		rawTarget := strings.TrimSpace(r.URL.Query().Get("url"))
		if rawTarget == "" {
			rawTarget = strings.TrimSpace(r.URL.Query().Get("path"))
		}
		target, err := validateMDBListOpenTarget(rawTarget)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		escTarget := html.EscapeString(target)
		jsTarget, _ := json.Marshal(target)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta http-equiv="refresh" content="0;url=%s" />
  <title>Opening MDBList…</title>
  <style>body{background:#0f1116;color:#e5e7eb;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;display:flex;min-height:100vh;align-items:center;justify-content:center;margin:0}a{color:#f5c518;text-decoration:none;font-weight:600}</style>
</head>
<body>
  <p>Opening MDBList… <a href="%s" rel="noopener noreferrer">Continue to MDBList</a></p>
  <script>try{window.location.replace(%s);}catch(_){}</script>
</body>
</html>`, escTarget, escTarget, string(jsTarget))
	})

	mux.HandleFunc("POST /api/delete-collection", func(w http.ResponseWriter, r *http.Request) {
		listID, err := strconv.Atoi(r.URL.Query().Get("list_id"))
		if err != nil || listID == 0 {
			http.Error(w, "invalid list_id", http.StatusBadRequest)
			return
		}
		if listID == NexusTalkListID {
			http.Error(w, "cannot delete pinned Nexus Talk collection", http.StatusBadRequest)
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


	a.registerStudioTMDBRoutes(mux)

	return mux
}

func validateMDBListOpenTarget(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "https://mdblist.com/", nil
	}
	if strings.HasPrefix(s, "//") {
		return "", fmt.Errorf("invalid mdblist target URL")
	}
	if strings.HasPrefix(s, "/") {
		s = "https://mdblist.com" + s
	}
	u, err := url.Parse(s)
	if err != nil || u == nil || u.User != nil || !strings.EqualFold(u.Scheme, "https") {
		return "", fmt.Errorf("only https://mdblist.com URLs are allowed")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host != "mdblist.com" && host != "www.mdblist.com" {
		return "", fmt.Errorf("rejected non-mdblist.com host %q", host)
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String(), nil
}
