package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	CredentialTierRequired = "required"
	CredentialTierOptional = "optional"

	CredentialStatusValid         = "valid"
	CredentialStatusInvalid       = "invalid"
	CredentialStatusNotConfigured = "not_configured"
)

// credentialProviderDef defines a single credential provider in the ordered validation registry.
// Upcoming Nexus Automate providers (e.g., Sonarr, Radarr) register directly in credentialRegistry.
type credentialProviderDef struct {
	ID       string
	Name     string
	Tier     string
	GetKey   func(a *App) string
	Validate func(ctx context.Context, a *App, secret string) error
}

var credentialRegistry = []credentialProviderDef{
	{
		ID:       "mdblist",
		Name:     "MDBList API Key",
		Tier:     CredentialTierRequired,
		GetKey:   func(a *App) string { return strings.TrimSpace(a.state.MDBListAPIKey) },
		Validate: validateMDBListCredential,
	},
	{
		ID:       "silo",
		Name:     "Silo Server API Key",
		Tier:     CredentialTierRequired,
		GetKey:   func(a *App) string { return strings.TrimSpace(a.state.SiloAPIKey) },
		Validate: validateSiloCredential,
	},
	{
		ID:   "sabnzbd",
		Name: "SABnzbd",
		Tier: CredentialTierRequired,
		GetKey: func(a *App) string {
			if !a.state.SABnzbd.Enabled || NormalizeSABnzbdURL(a.state.SABnzbd.URL) == "" {
				return ""
			}
			return strings.TrimSpace(a.state.SABnzbd.APIKey)
		},
		Validate: validateSABnzbdCredential,
	},
	{
		ID:       "tmdb",
		Name:     "The Movie Database (TMDb)",
		Tier:     CredentialTierOptional,
		GetKey:   func(a *App) string { return strings.TrimSpace(a.state.TMDBAPIKey) },
		Validate: validateTMDBCredential,
	},
	{
		ID:       "telegram",
		Name:     "Telegram",
		Tier:     CredentialTierOptional,
		GetKey:   func(a *App) string { return strings.TrimSpace(a.state.Telegram.BotToken) },
		Validate: validateTelegramCredential,
	},
	{
		ID:   "radarr",
		Name: "Radarr",
		Tier: CredentialTierOptional,
		GetKey: func(a *App) string {
			if !a.state.Radarr.Enabled || NormalizeArrURL(a.state.Radarr.URL) == "" {
				return ""
			}
			return strings.TrimSpace(a.state.Radarr.APIKey)
		},
		Validate: func(ctx context.Context, a *App, secret string) error {
			return validateArrCredential(ctx, a, "radarr", secret)
		},
	},
	{
		ID:   "sonarr",
		Name: "Sonarr",
		Tier: CredentialTierOptional,
		GetKey: func(a *App) string {
			if !a.state.Sonarr.Enabled || NormalizeArrURL(a.state.Sonarr.URL) == "" {
				return ""
			}
			return strings.TrimSpace(a.state.Sonarr.APIKey)
		},
		Validate: func(ctx context.Context, a *App, secret string) error {
			return validateArrCredential(ctx, a, "sonarr", secret)
		},
	},
}

func sanitizeCredentialError(raw, secret string) string {
	out := strings.TrimSpace(raw)
	if out == "" {
		return ""
	}
	if secret != "" {
		out = strings.ReplaceAll(out, secret, "[REDACTED]")
		if esc := url.QueryEscape(secret); esc != "" && esc != secret {
			out = strings.ReplaceAll(out, esc, "[REDACTED]")
		}
	}
	out = maskSecrets(out)
	if len(out) > 200 {
		out = strings.TrimSpace(out[:197]) + "..."
	}
	return out
}

func validateMDBListCredential(ctx context.Context, a *App, secret string) error {
	base := strings.TrimRight(a.mdblistBaseURL, "/")
	if base == "" {
		base = mdblistBase
	}
	q := url.Values{}
	q.Set("apikey", secret)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/user?"+q.Encode(), nil)
	if err != nil {
		return fmt.Errorf("request build failed")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "nexus-silo-plugin/"+pluginVersion)

	cli := a.httpCli
	if cli == nil {
		cli = http.DefaultClient
	}
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	a.updateRateLimitFromHeaders(resp.Header)
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("HTTP %d: Invalid MDBList API key", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Error string `json:"error"`
	}
	if len(body) > 0 && json.Unmarshal(body, &parsed) == nil && strings.TrimSpace(parsed.Error) != "" {
		return fmt.Errorf("%s", strings.TrimSpace(parsed.Error))
	}
	return nil
}

func (a *App) probeSiloEndpoint(ctx context.Context, baseURL, path, secret string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
	if err != nil {
		return 0, fmt.Errorf("request build failed")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)

	cli := a.siloCli
	if cli == nil {
		cli = http.DefaultClient
	}
	resp, err := cli.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	return resp.StatusCode, nil
}

func validateSiloCredential(ctx context.Context, a *App, secret string) error {
	baseURL := strings.TrimRight(a.resolveSiloBaseURL(), "/")
	if baseURL == "" {
		a.refreshHostCache()
		baseURL = strings.TrimRight(a.resolveSiloBaseURL(), "/")
	}
	if baseURL == "" {
		return fmt.Errorf("Silo server URL is unavailable")
	}
	code, err := a.probeSiloEndpoint(ctx, baseURL, "/api/v2/admin/tasks", secret)
	if err == nil && code >= 200 && code < 300 {
		return nil
	}
	// Fallback to libraries/collections endpoints (used by actual Silo sync) when /tasks fails or is restricted,
	// while still failing when an HTTP 401 test mock only checks /api/v2/admin/tasks.
	if err != nil || (code != http.StatusUnauthorized && code >= 400) {
		if libCode, libErr := a.probeSiloEndpoint(ctx, baseURL, "/api/v2/admin/libraries", secret); libErr == nil && libCode >= 200 && libCode < 300 {
			return nil
		}
	}
	if err != nil {
		return err
	}
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return fmt.Errorf("HTTP %d: Invalid Silo API key", code)
	}
	if code >= 400 {
		return fmt.Errorf("HTTP %d", code)
	}
	return nil
}

func validateTMDBCredential(ctx context.Context, a *App, secret string) error {
	q := url.Values{}
	q.Set("api_key", secret)
	target := a.tmdbBase() + "/configuration?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("request build failed")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "nexus-silo-plugin/"+pluginVersion)

	cli := a.httpCli
	if cli == nil {
		cli = http.DefaultClient
	}
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("HTTP %d: Invalid TMDB v3 API key", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Success       *bool  `json:"success"`
		StatusCode    int    `json:"status_code"`
		StatusMessage string `json:"status_message"`
	}
	if len(body) > 0 && json.Unmarshal(body, &parsed) == nil {
		if (parsed.Success != nil && !*parsed.Success) || parsed.StatusCode == 7 {
			msg := strings.TrimSpace(parsed.StatusMessage)
			if msg == "" {
				msg = "Invalid TMDB v3 API key"
			}
			return fmt.Errorf("%s", msg)
		}
	}
	return nil
}

func validateTelegramCredential(ctx context.Context, a *App, secret string) error {
	me, err := a.telegramGetMe(ctx, secret)
	if err != nil {
		return err
	}
	a.mu.RLock()
	chatCount := len(a.state.Telegram.AuthorizedChats)
	twoWay := a.state.Telegram.TwoWayVerified
	a.mu.RUnlock()
	if strings.TrimSpace(me.Username) == "" {
		return fmt.Errorf("Telegram getMe returned empty bot username")
	}
	if !twoWay && chatCount == 0 {
		a.writeLog("DEBUG", "CREDENTIALS", fmt.Sprintf("Telegram bot @%s reachable via getMe (0 chats paired yet)", me.Username), "")
	}
	return nil
}

func validateArrCredential(ctx context.Context, a *App, kind string, secret string) error {
	a.mu.RLock()
	cfg := a.state.Radarr
	svcName := "Radarr"
	if kind == "sonarr" {
		cfg = a.state.Sonarr
		svcName = "Sonarr"
	}
	a.mu.RUnlock()
	if !cfg.Enabled || NormalizeArrURL(cfg.URL) == "" || strings.TrimSpace(secret) == "" {
		return fmt.Errorf("%s is not enabled or configured", svcName)
	}
	var sysStatus struct {
		Version string `json:"version"`
		AppName string `json:"appName"`
	}
	if err := a.arrGetJSON(ctx, nil, svcName, cfg.URL, secret, cfg.AllowInsecureSSL, "/api/v3/system/status", &sysStatus); err != nil {
		return err
	}
	return nil
}

func cloneCredentialStatuses(src []CredentialStatus) []CredentialStatus {
	if len(src) == 0 {
		return nil
	}
	out := make([]CredentialStatus, len(src))
	copy(out, src)
	return out
}

func (a *App) buildDefaultCredentialStatusesLocked() []CredentialStatus {
	out := make([]CredentialStatus, 0, len(credentialRegistry))
	for _, def := range credentialRegistry {
		key := def.GetKey(a)
		configured := key != ""
		status := CredentialStatusNotConfigured
		if configured {
			status = CredentialStatusValid
		}
		out = append(out, CredentialStatus{
			ID:         def.ID,
			Name:       def.Name,
			Tier:       def.Tier,
			Configured: configured,
			Valid:      configured,
			Status:     status,
		})
	}
	return out
}

// SnapshotCredentials returns the current ordered credential status slice and last-checked timestamp.
func (a *App) SnapshotCredentials() ([]CredentialStatus, string) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if len(a.credStatuses) == len(credentialRegistry) && a.credCheckedAt != "" {
		return cloneCredentialStatuses(a.credStatuses), a.credCheckedAt
	}
	return a.buildDefaultCredentialStatusesLocked(), a.credCheckedAt
}

func (a *App) isProviderValidLocked(id string) bool {
	var def *credentialProviderDef
	for i := range credentialRegistry {
		if credentialRegistry[i].ID == id {
			def = &credentialRegistry[i]
			break
		}
	}
	if def == nil {
		return false
	}
	keyPresent := def.GetKey(a) != ""
	if !keyPresent {
		return false
	}
	if a.credCheckedAt == "" {
		return true
	}
	for _, st := range a.credStatuses {
		if st.ID == id {
			return st.Configured && st.Valid && st.Status == CredentialStatusValid
		}
	}
	return false
}

func (a *App) isMDBListValid() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.isProviderValidLocked("mdblist")
}

func (a *App) isSiloValid() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.isProviderValidLocked("silo")
}

func (a *App) isTMDBValid() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.isProviderValidLocked("tmdb")
}

func (a *App) areRequiredCredentialsValid() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	// Nexus List and Nexus Poster remain operational whenever MDBList + Silo are valid.
	return a.isProviderValidLocked("mdblist") && a.isProviderValidLocked("silo")
}

// purgeTMDBCaches clears all in-memory and disk-persisted TMDB backdrop, genre, textless, and title-poster caches.
func (a *App) purgeTMDBCaches() {
	a.discoverMu.Lock()
	a.heroBackdrops = nil
	a.heroBackdropsAt = time.Time{}
	a.heroWarming = false
	a.discoverMu.Unlock()

	a.tmdbTextlessMu.Lock()
	a.tmdbTextlessCache = make(map[string]tmdbTextlessEntry)
	a.tmdbTextlessOrder = nil
	a.tmdbTextlessMu.Unlock()

	a.tmdbGenreMu.Lock()
	a.tmdbGenreCache = make(map[string]tmdbGenreCacheEntry)
	a.tmdbGenreLoaded = false
	fp := a.tmdbGenreCacheFilePath()
	a.tmdbGenreMu.Unlock()
	if fp != "" {
		_ = os.Remove(fp)
	}

	a.tmdbTitlePostersMu.Lock()
	a.tmdbTitlePostersCache = make(map[string]tmdbTitlePostersEntry)
	a.tmdbTitlePostersOrder = nil
	a.tmdbTitlePostersMu.Unlock()

	a.tmdbTVAirMu.Lock()
	a.tmdbTVAirCache = make(map[int]tmdbTVAirEntry)
	a.tmdbTVAirMu.Unlock()

	a.artworkImgMu.Lock()
	a.artworkImgCache = make(map[string][]byte)
	a.artworkImgOrder = nil
	a.artworkImgMu.Unlock()
}

// ValidateAllCredentials runs live validation checks concurrently across all registered providers.
func (a *App) ValidateAllCredentials(ctx context.Context) ([]CredentialStatus, string) {
	a.credRunMu.Lock()
	defer a.credRunMu.Unlock()

	trace := a.StartRunTrace("CREDENTIALS", "validate")

	doneCh := make(chan struct{})
	a.credFlightMu.Lock()
	a.credInFlight = doneCh
	a.credFlightMu.Unlock()
	defer func() {
		a.credFlightMu.Lock()
		if a.credInFlight == doneCh {
			a.credInFlight = nil
		}
		a.credFlightMu.Unlock()
		close(doneCh)
	}()

	a.mu.RLock()
	hasHost := strings.TrimSpace(a.cachedHost) != ""
	a.mu.RUnlock()
	if !hasHost {
		a.refreshHostCache()
	}

	a.mu.RLock()
	secrets := make([]string, len(credentialRegistry))
	for i, def := range credentialRegistry {
		secrets[i] = def.GetKey(a)
	}
	a.mu.RUnlock()

	results := make([]CredentialStatus, len(credentialRegistry))
	var wg sync.WaitGroup
	for i, def := range credentialRegistry {
		secret := secrets[i]
		if secret == "" {
			results[i] = CredentialStatus{
				ID:          def.ID,
				Name:        def.Name,
				Tier:        def.Tier,
				Configured:  false,
				Valid:       false,
				Status:      CredentialStatusNotConfigured,
				LastChecked: time.Now().UTC().Format(time.RFC3339),
			}
			trace.EvalRule("credential:"+def.ID, false, "not configured", map[string]any{"tier": def.Tier, "configured": false})
			continue
		}
		wg.Add(1)
		go func(idx int, p credentialProviderDef, key string) {
			defer wg.Done()
			pCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			defer cancel()
			callStart := time.Now()
			err := p.Validate(pCtx, a, key)
			durMs := time.Since(callStart).Milliseconds()
			ts := time.Now().UTC().Format(time.RFC3339)
			statusCode := 200
			if err != nil {
				statusCode = 0
				if strings.Contains(err.Error(), "HTTP 401") {
					statusCode = 401
				} else if strings.Contains(err.Error(), "HTTP 403") {
					statusCode = 403
				}
				trace.APICall(strings.ToUpper(p.ID), http.MethodGet, "/validate", statusCode, durMs, err)
				trace.EvalRule("credential:"+p.ID, false, sanitizeCredentialError(err.Error(), key), map[string]any{"tier": p.Tier, "configured": true})
				results[idx] = CredentialStatus{
					ID:          p.ID,
					Name:        p.Name,
					Tier:        p.Tier,
					Configured:  true,
					Valid:       false,
					Status:      CredentialStatusInvalid,
					LastChecked: ts,
					ErrorDetail: sanitizeCredentialError(err.Error(), key),
				}
			} else {
				trace.APICall(strings.ToUpper(p.ID), http.MethodGet, "/validate", statusCode, durMs, nil)
				trace.EvalRule("credential:"+p.ID, true, "valid", map[string]any{"tier": p.Tier, "configured": true})
				results[idx] = CredentialStatus{
					ID:          p.ID,
					Name:        p.Name,
					Tier:        p.Tier,
					Configured:  true,
					Valid:       true,
					Status:      CredentialStatusValid,
					LastChecked: ts,
				}
			}
		}(i, def, secret)
	}
	wg.Wait()

	checkedAt := time.Now().UTC().Format(time.RFC3339)

	a.mu.Lock()
	prevMDBValid := a.isProviderValidLocked("mdblist")
	prevSiloValid := a.isProviderValidLocked("silo")
	prevTMDBValid := a.isProviderValidLocked("tmdb")

	a.credStatuses = cloneCredentialStatuses(results)
	a.credCheckedAt = checkedAt

	newMDBValid := a.isProviderValidLocked("mdblist")
	newSiloValid := a.isProviderValidLocked("silo")
	newTMDBValid := a.isProviderValidLocked("tmdb")

	stateDirty := false
	if !newTMDBValid && (len(a.state.HeroBackdropCache) > 0 || a.state.HeroBackdropCachedAt != "") {
		a.state.HeroBackdropCache = nil
		a.state.HeroBackdropCachedAt = ""
		stateDirty = true
	}
	if prevMDBValid != newMDBValid || prevSiloValid != newSiloValid || prevTMDBValid != newTMDBValid {
		a.cacheEpoch++
	}
	if stateDirty {
		_ = a.saveStateLocked()
	}
	a.mu.Unlock()

	if !newTMDBValid {
		a.purgeTMDBCaches()
	}

	parts := make([]string, 0, len(results))
	for _, st := range results {
		parts = append(parts, fmt.Sprintf("%s=%s", st.ID, st.Status))
	}
	trace.Finish("Validated plugin credentials ("+strings.Join(parts, ", ")+")", nil)
	a.EvaluateAndApplyFailSafe(ctx, "credential_validation")
	return cloneCredentialStatuses(results), checkedAt
}

// markSiloCredentialValidFromTraffic promotes the cached Silo credential status to valid
// immediately whenever a live authenticated Silo API call succeeds, clearing stale boot-time errors.
func (a *App) markSiloCredentialValidFromTraffic() {
	nowStr := time.Now().UTC().Format(time.RFC3339)
	a.mu.Lock()
	defer a.mu.Unlock()
	if strings.TrimSpace(a.state.SiloAPIKey) == "" {
		return
	}
	for i := range a.credStatuses {
		if a.credStatuses[i].ID == "silo" {
			if a.credStatuses[i].Status != CredentialStatusValid || !a.credStatuses[i].Valid {
				a.credStatuses[i].Configured = true
				a.credStatuses[i].Valid = true
				a.credStatuses[i].Status = CredentialStatusValid
				a.credStatuses[i].LastChecked = nowStr
				a.credStatuses[i].ErrorDetail = ""
				if a.credCheckedAt == "" {
					a.credCheckedAt = nowStr
				}
				a.cacheEpoch++
			}
			return
		}
	}
}

// EnsureCredentialsValidated waits for any in-flight validation or triggers an initial check once.
func (a *App) EnsureCredentialsValidated(ctx context.Context) {
	a.credFlightMu.Lock()
	inFlight := a.credInFlight
	a.credFlightMu.Unlock()

	if inFlight != nil {
		select {
		case <-inFlight:
		case <-ctx.Done():
			return
		}
	}

	a.mu.RLock()
	alreadyChecked := a.credCheckedAt != ""
	siloStaleInvalid := strings.TrimSpace(a.state.SiloAPIKey) != "" && !a.isProviderValidLocked("silo")
	var lastCheckTS time.Time
	if a.credCheckedAt != "" {
		lastCheckTS, _ = time.Parse(time.RFC3339, a.credCheckedAt)
	}
	a.mu.RUnlock()
	if alreadyChecked && !(siloStaleInvalid && (lastCheckTS.IsZero() || time.Since(lastCheckTS) > 15*time.Second)) {
		return
	}

	a.ValidateAllCredentials(ctx)
}
