package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	sdkruntime "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime"
)

func resolveStateDir() string {
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(exe)))), "plugin-state", pluginID)
		if err := os.MkdirAll(candidate, 0o755); err == nil {
			return candidate
		}
	}
	fallback := filepath.Join("/config/silo/plugin-state", pluginID)
	if err := os.MkdirAll(fallback, 0o755); err == nil {
		return fallback
	}
	tmp := filepath.Join(os.TempDir(), pluginID)
	_ = os.MkdirAll(tmp, 0o755)
	return tmp
}

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

func defaultDateTimeSettings() DateTimeSettings {
	return DateTimeSettings{
		Timezone:          "auto",
		FirstDayOfWeek:    "monday",
		TimeFormat:        "24h",
		ShortDateFormat:   "DD/MM/YYYY",
		LongDateFormat:    "dddd, D MMMM, YYYY",
		ShowRelativeDates: true,
	}
}

func normalizeDateTimeSettings(src *DateTimeSettings) DateTimeSettings {
	def := defaultDateTimeSettings()
	if src == nil {
		return def
	}
	out := *src
	tz := strings.TrimSpace(out.Timezone)
	if tz == "" || strings.EqualFold(tz, "auto") {
		out.Timezone = "auto"
	} else if loc, loadErr := time.LoadLocation(tz); loadErr == nil && loc != nil {
		out.Timezone = tz
	} else {
		out.Timezone = "auto"
	}
	switch strings.ToLower(strings.TrimSpace(out.FirstDayOfWeek)) {
	case "sunday":
		out.FirstDayOfWeek = "sunday"
	default:
		out.FirstDayOfWeek = "monday"
	}
	switch strings.ToLower(strings.TrimSpace(out.TimeFormat)) {
	case "12h":
		out.TimeFormat = "12h"
	default:
		out.TimeFormat = "24h"
	}
	switch strings.TrimSpace(out.ShortDateFormat) {
	case "DD/MM/YYYY", "DD.MM.YYYY", "YYYY-MM-DD", "MM/DD/YYYY", "DD MMM YYYY", "MMM D YYYY":
		out.ShortDateFormat = strings.TrimSpace(out.ShortDateFormat)
	default:
		out.ShortDateFormat = def.ShortDateFormat
	}
	switch strings.TrimSpace(out.LongDateFormat) {
	case "dddd, D MMMM, YYYY", "dddd, MMMM D, YYYY":
		out.LongDateFormat = strings.TrimSpace(out.LongDateFormat)
	default:
		out.LongDateFormat = def.LongDateFormat
	}
	return out
}

func resolveDateTimeLocation(tzName string) *time.Location {
	tz := strings.TrimSpace(tzName)
	if tz == "" || strings.EqualFold(tz, "auto") {
		return time.Local
	}
	if loc, err := time.LoadLocation(tz); err == nil && loc != nil {
		return loc
	}
	return time.Local
}

func (a *App) effectiveTimezoneLocked() string {
	if a.state.DateTimeSettings == nil {
		return "auto"
	}
	return normalizeDateTimeSettings(a.state.DateTimeSettings).Timezone
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	m := make(map[string]bool, len(a))
	for _, v := range a {
		m[v] = true
	}
	for _, v := range b {
		if !m[v] {
			return false
		}
	}
	return true
}

func (a *App) loadState() {
	a.mu.Lock()
	defer a.mu.Unlock()
	raw, err := os.ReadFile(a.statePath)
	loadedFromFile := false
	var legacyRules map[int]struct {
		PreserveOrder *bool  `json:"preserve_order"`
		SortOrder     string `json:"sort_order"`
	}
	if err == nil && len(raw) > 0 {
		if uErr := json.Unmarshal(raw, &a.state); uErr == nil {
			loadedFromFile = true
		}
	}
	if !loadedFromFile {
		if bakRaw, bakErr := os.ReadFile(a.statePath + ".bak"); bakErr == nil && len(bakRaw) > 0 {
			if uErr := json.Unmarshal(bakRaw, &a.state); uErr == nil {
				raw = bakRaw
				loadedFromFile = true
			}
		}
	}
	if loadedFromFile {
		var probe struct {
			Rules map[int]struct {
				PreserveOrder *bool  `json:"preserve_order"`
				SortOrder     string `json:"sort_order"`
			} `json:"rules"`
		}
		_ = json.Unmarshal(raw, &probe)
		legacyRules = probe.Rules
	}
	if a.state.Rules == nil {
		a.state.Rules = make(map[int]*ListSyncRule)
	}
	migrated := false
	for id, r := range a.state.Rules {
		if r == nil {
			continue
		}
		if strings.TrimSpace(r.SortOrder) == "" {
			if leg, ok := legacyRules[id]; ok && leg.PreserveOrder != nil && !*leg.PreserveOrder {
				r.SortOrder = SortOrderSiloKeep
			} else {
				r.SortOrder = SortOrderMDBListDefault
			}
			migrated = true
		} else {
			norm := NormalizeSortOrder(r.SortOrder)
			if norm != r.SortOrder {
				r.SortOrder = norm
				migrated = true
			}
		}
	}
	if a.state.SiloBaseURL == "" {
		a.state.SiloBaseURL = "http://127.0.0.1:8091"
	}
	if a.state.AutoSyncOnEvent == nil {
		a.state.AutoSyncOnEvent = boolPtr(true)
	}
	if a.state.OpenMDBListInBrowser == nil {
		a.state.OpenMDBListInBrowser = boolPtr(true)
	}
	if a.state.AutomatePacer.ActiveCycleReplacements == nil {
		a.state.AutomatePacer.ActiveCycleReplacements = make(map[string]int)
	}
	if a.state.PendingCarryOver == nil {
		a.state.PendingCarryOver = make(map[int]bool)
	}
	a.ensureTimingArchiveMapsLocked()
	normCfg := normalizeAutomateGlobalConfig(a.state.AutomateConfig)
	if normCfg.SettleMinutes != a.state.AutomateConfig.SettleMinutes ||
		normCfg.PauseEnabled != a.state.AutomateConfig.PauseEnabled ||
		normCfg.PauseStartLocal != a.state.AutomateConfig.PauseStartLocal ||
		normCfg.PauseEndLocal != a.state.AutomateConfig.PauseEndLocal ||
		normCfg.StartHour != a.state.AutomateConfig.StartHour ||
		normCfg.DurationHours != a.state.AutomateConfig.DurationHours ||
		normCfg.MinKeepDays != a.state.AutomateConfig.MinKeepDays ||
		normCfg.UnwatchedExpireDays != a.state.AutomateConfig.UnwatchedExpireDays ||
		a.state.AutomateConfig.MinFreeDiskGB == nil {
		a.state.AutomateConfig = normCfg
		migrated = true
	}
	if a.state.AutomateWatched.Mode == "" && a.state.AutomateWatched.GracePeriodHours == 0 && a.state.AutomateWatched.GracePeriodMinutes == 0 {
		a.state.AutomateWatched.GracePeriodMinutes = 1440
		a.state.AutomateWatched.GracePeriodHours = 24
		migrated = true
	}
	normWatched := normalizeAutomateWatchedSettings(a.state.AutomateWatched)
	if normWatched != a.state.AutomateWatched {
		a.state.AutomateWatched = normWatched
		migrated = true
	}
	if a.state.DateTimeSettings == nil {
		dt := defaultDateTimeSettings()
		a.state.DateTimeSettings = &dt
		migrated = true
	} else {
		normDT := normalizeDateTimeSettings(a.state.DateTimeSettings)
		if normDT != *a.state.DateTimeSettings {
			a.state.DateTimeSettings = &normDT
			migrated = true
		}
	}
	if a.state.AutomateOrderHistory == nil {
		a.state.AutomateOrderHistory = make(map[int][]AutomateOrderEntry)
	}
	if a.state.AutomateUnavailableCooldowns == nil {
		a.state.AutomateUnavailableCooldowns = make(map[int]string)
	}
	if a.state.AutomateQuarantine == nil {
		a.state.AutomateQuarantine = make(map[string]AutomateQuarantineEntry)
	}
	for tmdbID, cdUntil := range a.state.AutomateUnavailableCooldowns {
		if tmdbID <= 0 || strings.TrimSpace(cdUntil) == "" {
			continue
		}
		qKey := automateQuarantineKey("movie", tmdbID)
		if _, exists := a.state.AutomateQuarantine[qKey]; !exists {
			a.state.AutomateQuarantine[qKey] = AutomateQuarantineEntry{
				Key:           qKey,
				MediaType:     "movie",
				TMDBID:        tmdbID,
				Reason:        AutomateQuarantineReasonNotFound,
				Strikes:       1,
				LastAttemptAt: nowStrOrDefault(a.nowUTCLocked()),
				CooldownUntil: cdUntil,
			}
			migrated = true
		}
	}
	if a.state.AutomateListExhausted == nil {
		a.state.AutomateListExhausted = make(map[int]bool)
	}
	nowUTC := a.nowUTCLocked()
	a.pruneAutomateOrderHistoryLocked(nowUTC)
	a.pruneAutomateLifecycleLocked(nowUTC)
	a.pruneAutomateStatsLocked(nowUTC)
	if a.state.ScheduleIntervalMinutes == nil {
		a.state.ScheduleIntervalMinutes = intPtr(DefaultScheduleIntervalMinutes)
		migrated = true
	} else {
		normInt := normalizeScheduleInterval(*a.state.ScheduleIntervalMinutes)
		if normInt != *a.state.ScheduleIntervalMinutes {
			a.state.ScheduleIntervalMinutes = intPtr(normInt)
			migrated = true
		}
	}
	if *a.state.ScheduleIntervalMinutes == 0 {
		a.state.NextScheduledSyncAt = ""
	} else if _, parseErr := time.Parse(time.RFC3339, strings.TrimSpace(a.state.NextScheduledSyncAt)); parseErr != nil {
		// Initialized in memory; authoritative cursor persists in nexus.db kv_runtime.
		a.state.NextScheduledSyncAt = time.Now().UTC().Add(time.Duration(*a.state.ScheduleIntervalMinutes) * time.Minute).Format(time.RFC3339)
	}

	if a.state.NextAutomateID < 1 {
		a.state.NextAutomateID = 1
		migrated = true
	}
	maxAutoID := 0
	for _, r := range a.state.Rules {
		if r != nil && r.AutomateID > maxAutoID {
			maxAutoID = r.AutomateID
		}
	}
	if a.state.NextAutomateID <= maxAutoID {
		a.state.NextAutomateID = maxAutoID + 1
		migrated = true
	}
	listMetaByID := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		listMetaByID[cl.ID] = cl
	}
	for _, r := range a.state.Rules {
		if r == nil {
			continue
		}
		if r.AutomateEnabled && r.AutomateID == 0 {
			r.AutomateID = a.state.NextAutomateID
			a.state.NextAutomateID++
			migrated = true
		}
		if r.AutomateEnabled || r.AutomateConfigured {
			normLim := normalizeListDailyLimit(r.AutomateDailyLimit)
			if r.AutomateDailyLimit != normLim {
				r.AutomateDailyLimit = normLim
				migrated = true
			}
			normPrio := normalizeAutomatePriority(r.AutomatePriority)
			if r.AutomatePriority != normPrio {
				r.AutomatePriority = normPrio
				migrated = true
			}
			if r.AutomateUnmonitorCompleted == nil {
				r.AutomateUnmonitorCompleted = boolPtr(true)
				migrated = true
			}
		}
		meta, hasMeta := listMetaByID[r.ListID]
		defMedia := DefaultAutomateMediaForMeta(meta, hasMeta)
		normMedia := NormalizeAutomateMedia(r.AutomateMedia, defMedia)
		if r.AutomateMedia == "" && (r.AutomateEnabled || r.AutomateConfigured) {
			r.AutomateMedia = normMedia
			migrated = true
		} else if r.AutomateMedia != "" && r.AutomateMedia != normMedia {
			r.AutomateMedia = normMedia
			migrated = true
		}
		normGet := NormalizeAutomateGetMode(r.AutomateGetMode)
		if r.AutomateGetMode == "" && (r.AutomateEnabled || r.AutomateConfigured) {
			r.AutomateGetMode = normGet
			migrated = true
		} else if r.AutomateGetMode != "" && r.AutomateGetMode != normGet {
			r.AutomateGetMode = normGet
			migrated = true
		}
	}
	if normMovieLim := normalizeGlobalDailyLimit(a.state.Radarr.GlobalDailyMovieLimit); normMovieLim != a.state.Radarr.GlobalDailyMovieLimit {
		a.state.Radarr.GlobalDailyMovieLimit = normMovieLim
		migrated = true
	}
	if normShowLim := normalizeGlobalDailyLimit(a.state.Sonarr.GlobalDailyShowLimit); normShowLim != a.state.Sonarr.GlobalDailyShowLimit {
		a.state.Sonarr.GlobalDailyShowLimit = normShowLim
		migrated = true
	}
	if u := NormalizeSABnzbdURL(a.state.SABnzbd.URL); u != a.state.SABnzbd.URL {
		a.state.SABnzbd.URL = u
		migrated = true
	}
	if a.state.SABnzbd.ThreeTierPriority == nil {
		a.state.SABnzbd.ThreeTierPriority = boolPtr(true)
		migrated = true
	}
	if u := NormalizeArrURL(a.state.Radarr.URL); u != a.state.Radarr.URL {
		a.state.Radarr.URL = u
		migrated = true
	}
	if u := NormalizeArrURL(a.state.Sonarr.URL); u != a.state.Sonarr.URL {
		a.state.Sonarr.URL = u
		migrated = true
	}
	if a.normalizeNexusTalkStateLocked() {
		migrated = true
	}
	if migrated && err == nil {
		_ = a.saveStateLocked()
	}
	a.state.PosterSettings = normalizePosterMasterSettings(a.state.PosterSettings)
	a.state.TMDBSettings = normalizeTMDBBackdropSettings(a.state.TMDBSettings)
	if strings.TrimSpace(a.state.TMDBAPIKey) == "" {
		a.state.HeroBackdropCache = nil
		a.state.HeroBackdropCachedAt = ""
	} else if len(a.state.HeroBackdropCache) > 0 && strings.TrimSpace(a.state.HeroBackdropCachedAt) != "" {
		if ts, parseErr := time.Parse(time.RFC3339, a.state.HeroBackdropCachedAt); parseErr == nil {
			a.discoverMu.Lock()
			a.heroBackdrops = cloneHeroBackdrops(a.state.HeroBackdropCache)
			a.heroBackdropsAt = ts
			a.discoverMu.Unlock()
		}
	}
}

type slimPersistedPluginState struct {
	PluginState
	NextScheduledSyncAt string              `json:"next_scheduled_sync_at,omitempty"`
	LastFullSync        string              `json:"last_full_sync,omitempty"`
	LastSyncTrigger     string              `json:"last_sync_trigger,omitempty"`
	LastRefreshAt       string              `json:"last_refresh_at,omitempty"`
	AutomateStats       *AutomateStatsState `json:"automate_stats,omitempty"`
}

func (a *App) serializeStateLocked() ([]byte, error) {
	// Persist configuration only to state.json; operational ledgers & volatile cursors live in nexus.db.
	slim := a.state
	slim.NextScheduledSyncAt = ""
	slim.LastFullSync = ""
	slim.LastSyncTrigger = ""
	slim.LastRefreshAt = ""
	slim.SABnzbdPausedNZOs = nil
	slim.FailSafe = AutomateFailSafeStatus{}
	slim.AutomateHistory = nil
	slim.AutomateOrderHistory = nil
	slim.AutomateOrders = nil
	slim.RecentAutomateRuns = nil
	slim.LastAutomateRun = nil
	slim.AutomateStats = AutomateStatsState{}
	slim.AutomateTimingArchive = AutomateTimingArchive{}
	slim.LastWatchdogReport = nil
	slim.Telegram.LastUpdateID = 0
	return json.Marshal(slimPersistedPluginState{
		PluginState: slim,
	})
}

func (a *App) writeSerializedState(raw []byte) error {
	if strings.TrimSpace(a.statePath) == "" {
		return nil
	}
	a.stateWriteMu.Lock()
	defer a.stateWriteMu.Unlock()

	dir := filepath.Dir(a.statePath)
	if dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0o755)
	}

	tmpPath := a.statePath + ".tmp"
	if err := os.WriteFile(tmpPath, raw, 0o600); err != nil {
		return err
	}

	if existing, rErr := os.ReadFile(a.statePath); rErr == nil && len(existing) > 0 && json.Valid(existing) {
		bakTmp := a.statePath + ".bak.tmp"
		if bErr := os.WriteFile(bakTmp, existing, 0o600); bErr == nil {
			_ = os.Rename(bakTmp, a.statePath+".bak")
		}
	}

	if err := os.Rename(tmpPath, a.statePath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func (a *App) markStateDirtyLocked() {
	a.dirtyMu.Lock()
	defer a.dirtyMu.Unlock()
	a.stateDirty = true
	if a.dirtyFlushTimer != nil {
		a.dirtyFlushTimer.Stop()
	}
	a.dirtyFlushTimer = time.AfterFunc(1500*time.Millisecond, func() {
		_ = a.flushStateIfDirty()
	})
}

func (a *App) flushStateIfDirty() error {
	a.dirtyMu.Lock()
	dirty := a.stateDirty
	if a.dirtyFlushTimer != nil {
		a.dirtyFlushTimer.Stop()
		a.dirtyFlushTimer = nil
	}
	if !dirty {
		a.dirtyMu.Unlock()
		return nil
	}
	a.stateDirty = false
	a.dirtyMu.Unlock()

	a.mu.RLock()
	raw, err := a.serializeStateLocked()
	a.mu.RUnlock()
	if err != nil {
		return err
	}
	return a.writeSerializedState(raw)
}

func (a *App) flushStateNow() error {
	a.dirtyMu.Lock()
	if a.dirtyFlushTimer != nil {
		a.dirtyFlushTimer.Stop()
		a.dirtyFlushTimer = nil
	}
	a.stateDirty = false
	a.dirtyMu.Unlock()

	a.mu.RLock()
	raw, err := a.serializeStateLocked()
	a.mu.RUnlock()
	if err != nil {
		return err
	}
	return a.writeSerializedState(raw)
}

func (a *App) saveStateLocked() error {
	a.dirtyMu.Lock()
	if a.dirtyFlushTimer != nil {
		a.dirtyFlushTimer.Stop()
		a.dirtyFlushTimer = nil
	}
	a.stateDirty = false
	a.dirtyMu.Unlock()

	raw, err := a.serializeStateLocked()
	if err != nil {
		return err
	}
	return a.writeSerializedState(raw)
}

func (a *App) isAutoSyncOnEventEnabledLocked() bool {
	if a.state.AutoSyncOnEvent == nil {
		return true
	}
	return *a.state.AutoSyncOnEvent
}

func (a *App) isAutoSyncOnEventEnabled() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.isAutoSyncOnEventEnabledLocked()
}

func (a *App) isOpenMDBListInBrowserEnabledLocked() bool {
	if a.state.OpenMDBListInBrowser == nil {
		return true
	}
	return *a.state.OpenMDBListInBrowser
}

func nowStrOrDefault(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

func (a *App) refreshHostCache() {
	host := sdkruntime.Host()
	if host == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	info, err := host.GetHostInfo(ctx)
	if err != nil || info == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if u := strings.TrimSpace(info.InternalBaseURL); u != "" {
		a.cachedHost = strings.TrimRight(u, "/")
	} else {
		for _, l := range info.Listeners {
			if l.Name == "api" && l.Address != "" {
				a.cachedHost = "http://" + l.Address
				break
			}
		}
	}
	if u := strings.TrimSpace(info.PublicBaseURL); u != "" {
		a.cachedPublic = strings.TrimRight(u, "/")
	}
}

// ApplyConfigEntries updates stored API credentials from Silo plugin configuration.
func (a *App) ApplyConfigEntries(entries []*pluginv1.ConfigEntry) {
	a.mu.Lock()
	oldKey := a.state.MDBListAPIKey
	oldSiloKey := a.state.SiloAPIKey
	oldTMDBKey := a.state.TMDBAPIKey

	nextMDB := ""
	nextSilo := ""
	nextTMDB := ""

	// Apply legacy "settings" group first for backwards compatibility, then per-credential groups.
	for _, entry := range entries {
		if entry == nil || entry.GetKey() != "settings" || entry.GetValue() == nil {
			continue
		}
		m := entry.GetValue().AsMap()
		if k, ok := m["mdblist_api_key"].(string); ok {
			nextMDB = strings.TrimSpace(k)
		}
		if k, ok := m["silo_api_key"].(string); ok {
			nextSilo = strings.TrimSpace(k)
		}
		if k, ok := m["tmdb_api_key"].(string); ok {
			nextTMDB = strings.TrimSpace(k)
		}
	}
	for _, entry := range entries {
		if entry == nil || entry.GetValue() == nil {
			continue
		}
		m := entry.GetValue().AsMap()
		switch entry.GetKey() {
		case "mdblist_settings":
			if k, ok := m["mdblist_api_key"].(string); ok {
				nextMDB = strings.TrimSpace(k)
			} else {
				nextMDB = ""
			}
		case "silo_settings":
			if k, ok := m["silo_api_key"].(string); ok {
				nextSilo = strings.TrimSpace(k)
			} else {
				nextSilo = ""
			}
		case "tmdb_settings":
			if k, ok := m["tmdb_api_key"].(string); ok {
				nextTMDB = strings.TrimSpace(k)
			} else {
				nextTMDB = ""
			}
		}
	}

	a.state.MDBListAPIKey = nextMDB
	a.state.SiloAPIKey = nextSilo
	a.state.TMDBAPIKey = nextTMDB

	keyChanged := a.state.MDBListAPIKey != oldKey
	siloKeyChanged := a.state.SiloAPIKey != oldSiloKey
	tmdbKeyChanged := a.state.TMDBAPIKey != oldTMDBKey

	if keyChanged {
		a.state.Profile = nil
		a.state.RateLimit = RateLimitInfo{}
		a.state.Stats = nil
		a.state.Achievements = nil
		a.state.CachedLists = nil
		a.probedEmptyCount = make(map[string]int)
		a.rateLimitedUntil = time.Time{}
		a.cacheEpoch++
	}
	if siloKeyChanged {
		a.cachedLibs = nil
		a.cachedLang = ""
		a.cacheEpoch++
	}
	if tmdbKeyChanged {
		a.state.HeroBackdropCache = nil
		a.state.HeroBackdropCachedAt = ""
		a.cacheEpoch++
	}
	a.credCheckedAt = ""
	a.credStatuses = nil

	_ = a.saveStateLocked()
	shouldFetch := a.state.MDBListAPIKey != "" && (len(a.state.CachedLists) == 0 || keyChanged)
	shouldBackfill := !keyChanged && a.state.MDBListAPIKey != "" && len(a.state.CachedLists) > 0 && a.hasMissingPostersLocked()
	hasSiloKey := a.state.SiloAPIKey != ""
	hasClients := a.httpCli != nil || a.siloCli != nil
	a.mu.Unlock()

	if keyChanged {
		a.discoverMu.Lock()
		a.discoverIndex = nil
		a.discoverPosterEmptyAt = make(map[int]time.Time)
		a.heroBackdrops = nil
		a.heroBackdropsAt = time.Time{}
		a.heroWarming = false
		a.discoverMu.Unlock()

		a.discoverPosterMu.Lock()
		a.discoverPosterCache = make(map[int][]string)
		a.discoverPosterOrder = nil
		a.discoverPosterMu.Unlock()
	}
	if tmdbKeyChanged {
		a.purgeTMDBCaches()
	}

	a.markHostConfigured()
	a.writeLog("INFO", "CONFIG", "Plugin credentials updated via Silo settings", "")

	if hasClients {
		a.ensureLifecycleInit()
		a.bgWG.Add(1)
		go func() {
			defer a.bgWG.Done()
			a.startupProbeOnce.Do(func() {})
			a.refreshHostCache()
			ctx, cancel := context.WithTimeout(a.rootContext(), 6*time.Second)
			a.ValidateAllCredentials(ctx)
			a.autoProbeConfiguredArrServers(ctx)
			cancel()
			if a.rootContext().Err() != nil {
				return
			}
			if a.areRequiredCredentialsValid() {
				if shouldBackfill {
					a.StartBackgroundPosterBackfill()
				}
				a.scheduleStartupPosterReconcile()
			}
		}()
	} else if shouldBackfill && hasSiloKey {
		a.StartBackgroundPosterBackfill()
	}

	if shouldFetch {
		a.enqueueJob(JobRequest{Kind: "refresh"})
	} else if !hasClients && hasSiloKey {
		a.scheduleStartupPosterReconcile()
	}
}

func (a *App) resolveSiloBaseURL() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.cachedHost != "" {
		return a.cachedHost
	}
	return a.state.SiloBaseURL
}

func (a *App) resolveSiloPublicURL(r *http.Request) string {
	a.mu.RLock()
	pub := a.cachedPublic
	a.mu.RUnlock()
	if pub != "" {
		return pub
	}
	if r != nil {
		if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
			if parsed, err := url.Parse(ref); err == nil && parsed.Scheme != "" && parsed.Host != "" {
				return parsed.Scheme + "://" + parsed.Host
			}
		}
		if orig := strings.TrimSpace(r.Header.Get("Origin")); orig != "" {
			return strings.TrimRight(orig, "/")
		}
	}
	return ""
}
