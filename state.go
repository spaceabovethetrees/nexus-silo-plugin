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
	if err == nil {
		_ = json.Unmarshal(raw, &a.state)
	}
	if a.state.Rules == nil {
		a.state.Rules = make(map[int]*ListSyncRule)
	}
	if a.state.SiloBaseURL == "" {
		a.state.SiloBaseURL = "http://127.0.0.1:8091"
	}
	if a.state.AutoSyncOnEvent == nil {
		a.state.AutoSyncOnEvent = boolPtr(true)
	}
	a.state.PosterSettings = normalizePosterMasterSettings(a.state.PosterSettings)
	a.state.TMDBSettings = normalizeTMDBBackdropSettings(a.state.TMDBSettings)
	if len(a.state.HeroBackdropCache) > 0 && strings.TrimSpace(a.state.HeroBackdropCachedAt) != "" {
		if ts, parseErr := time.Parse(time.RFC3339, a.state.HeroBackdropCachedAt); parseErr == nil {
			a.discoverMu.Lock()
			a.heroBackdrops = cloneHeroBackdrops(a.state.HeroBackdropCache)
			a.heroBackdropsAt = ts
			a.discoverMu.Unlock()
		}
	}
}

func (a *App) saveStateLocked() error {
	raw, err := json.MarshalIndent(a.state, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(a.statePath, raw, 0o600)
}

func (a *App) isAutoSyncOnEventEnabled() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.state.AutoSyncOnEvent == nil {
		return true
	}
	return *a.state.AutoSyncOnEvent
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
	oldTMDBKey := a.state.TMDBAPIKey
	for _, entry := range entries {
		if entry.GetKey() != "settings" || entry.GetValue() == nil {
			continue
		}
		m := entry.GetValue().AsMap()
		if k, ok := m["mdblist_api_key"].(string); ok && strings.TrimSpace(k) != "" {
			a.state.MDBListAPIKey = strings.TrimSpace(k)
		}
		if k, ok := m["silo_api_key"].(string); ok && strings.TrimSpace(k) != "" {
			a.state.SiloAPIKey = strings.TrimSpace(k)
		}
		if rawTMDB, exists := m["tmdb_api_key"]; exists {
			if k, ok := rawTMDB.(string); ok {
				a.state.TMDBAPIKey = strings.TrimSpace(k)
			} else if rawTMDB == nil {
				a.state.TMDBAPIKey = ""
			}
		}
	}
	keyChanged := a.state.MDBListAPIKey != oldKey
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
	if tmdbKeyChanged {
		a.state.HeroBackdropCache = nil
		a.state.HeroBackdropCachedAt = ""
		a.cacheEpoch++
	}
	_ = a.saveStateLocked()
	shouldFetch := a.state.MDBListAPIKey != "" && (len(a.state.CachedLists) == 0 || keyChanged)
	shouldBackfill := !keyChanged && a.state.MDBListAPIKey != "" && len(a.state.CachedLists) > 0 && a.hasMissingPostersLocked()
	a.mu.Unlock()

	if keyChanged || tmdbKeyChanged {
		a.discoverMu.Lock()
		if keyChanged {
			a.discoverIndex = nil
			a.discoverPosterEmptyAt = make(map[int]time.Time)
		}
		a.heroBackdrops = nil
		a.heroBackdropsAt = time.Time{}
		a.heroWarming = false
		a.discoverMu.Unlock()
	}
	if keyChanged {
		a.discoverPosterMu.Lock()
		a.discoverPosterCache = make(map[int][]string)
		a.discoverPosterOrder = nil
		a.discoverPosterMu.Unlock()
	}
	if tmdbKeyChanged {
		a.tmdbTextlessMu.Lock()
		a.tmdbTextlessCache = make(map[string]tmdbTextlessEntry)
		a.tmdbTextlessMu.Unlock()

		a.tmdbGenreMu.Lock()
		a.tmdbGenreCache = make(map[string]tmdbGenreCacheEntry)
		a.tmdbGenreMu.Unlock()

		a.tmdbTitlePostersMu.Lock()
		a.tmdbTitlePostersCache = make(map[string]tmdbTitlePostersEntry)
		a.tmdbTitlePostersMu.Unlock()
	}

	go a.refreshHostCache()
	a.writeLog("INFO", "CONFIG", "Plugin credentials updated via Silo settings", "")

	if shouldFetch {
		a.enqueueJob(JobRequest{Kind: "refresh"})
	} else if shouldBackfill {
		go a.StartBackgroundPosterBackfill()
	}
	a.mu.RLock()
	hasSiloKey := a.state.SiloAPIKey != ""
	a.mu.RUnlock()
	if hasSiloKey {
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
