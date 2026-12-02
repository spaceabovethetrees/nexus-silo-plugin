package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// automateSonarrExecutionEnabled gates Sonarr TV-series ordering while movies automation runs live/dry-run.
const automateSonarrExecutionEnabled = false

const (
	automateQuotaWindow    = 24 * time.Hour
	automateHistoryMaxAge  = 48 * time.Hour
)

var errSonarrPausedInBeta = errors.New("Sonarr series automation paused in beta — movies-only focus")

var arrUISubpathSegments = map[string]bool{
	"series":   true,
	"movies":   true,
	"settings": true,
	"system":   true,
	"activity": true,
}

func (a *App) effectivePluginVersion() string {
	if strings.TrimSpace(a.pluginVersionOverride) != "" {
		return strings.TrimSpace(a.pluginVersionOverride)
	}
	return pluginVersion
}

func (a *App) isPrereleaseBuild() bool {
	return isPrereleaseVersion(a.effectivePluginVersion())
}

func (a *App) isAutomateDryRunLocked() bool {
	if !a.isPrereleaseBuild() {
		return false
	}
	if a.state.AutomateDryRun == nil {
		return true
	}
	return *a.state.AutomateDryRun
}

func (a *App) isAutomateDryRun() bool {
	if !a.isPrereleaseBuild() {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.state.AutomateDryRun == nil {
		return true
	}
	return *a.state.AutomateDryRun
}

func (a *App) isDisableGlobalQuotaLocked() bool {
	if !a.isPrereleaseBuild() {
		return false
	}
	return a.state.DisableGlobalQuota
}

func (a *App) isDisableGlobalQuota() bool {
	if !a.isPrereleaseBuild() {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.state.DisableGlobalQuota
}

func normalizeGlobalDailyLimit(v int) int {
	if v <= 0 {
		return DefaultGlobalDailyLimit
	}
	if v < MinGlobalDailyLimit {
		return MinGlobalDailyLimit
	}
	if v > MaxGlobalDailyLimit {
		return MaxGlobalDailyLimit
	}
	return v
}

// DefaultAutomateMediaForMeta selects the default AutomateMedia filter from MDBList metadata.
func DefaultAutomateMediaForMeta(meta MDBListMeta, hasMeta bool) string {
	if !hasMeta {
		return AutomateMediaBoth
	}
	if meta.MediaType != nil {
		mt := strings.ToLower(strings.TrimSpace(*meta.MediaType))
		switch mt {
		case "movie", "movies":
			return AutomateMediaMovies
		case "show", "shows", "series":
			return AutomateMediaShows
		}
	}
	if meta.Movies > 0 && meta.Shows == 0 {
		return AutomateMediaMovies
	}
	if meta.Shows > 0 && meta.Movies == 0 {
		return AutomateMediaShows
	}
	return AutomateMediaBoth
}

// NormalizeAutomateMedia normalizes an AutomateMedia value ("movies", "shows", "both").
func NormalizeAutomateMedia(raw, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case AutomateMediaMovies, "movie":
		return AutomateMediaMovies
	case AutomateMediaShows, "show", "series":
		return AutomateMediaShows
	case AutomateMediaBoth, "all":
		return AutomateMediaBoth
	}
	switch strings.ToLower(strings.TrimSpace(fallback)) {
	case AutomateMediaMovies, "movie":
		return AutomateMediaMovies
	case AutomateMediaShows, "show", "series":
		return AutomateMediaShows
	default:
		return AutomateMediaBoth
	}
}

// NormalizeAutomateGetMode normalizes an AutomateGetMode value, defaulting to "list_order".
func NormalizeAutomateGetMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case AutomateGetListOrder:
		return AutomateGetListOrder
	case AutomateGetRandom:
		return AutomateGetRandom
	case AutomateGetIMDBDesc:
		return AutomateGetIMDBDesc
	case AutomateGetTMDBDesc:
		return AutomateGetTMDBDesc
	case AutomateGetReleaseDesc:
		return AutomateGetReleaseDesc
	case AutomateGetReleaseAsc:
		return AutomateGetReleaseAsc
	default:
		return AutomateGetListOrder
	}
}

func resolveAutomateSortOrder(rule *ListSyncRule) string {
	mode := AutomateGetListOrder
	baseSort := SortOrderMDBListDefault
	if rule != nil {
		mode = NormalizeAutomateGetMode(rule.AutomateGetMode)
		baseSort = NormalizeSortOrder(rule.SortOrder)
	}
	switch mode {
	case AutomateGetRandom:
		return SortOrderRandom
	case AutomateGetIMDBDesc:
		return SortOrderIMDBDesc
	case AutomateGetTMDBDesc:
		return SortOrderTMDBDesc
	case AutomateGetReleaseDesc:
		return SortOrderReleaseDesc
	case AutomateGetReleaseAsc:
		return SortOrderReleaseAsc
	default:
		return baseSort
	}
}

// NormalizeArrURL trims trailing slashes and strips accidental Radarr/Sonarr browser UI subpaths
// while preserving genuine reverse-proxy base paths (e.g. /radarr, /sonarr).
func NormalizeArrURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if !strings.Contains(trimmed, "://") {
		trimmed = "http://" + trimmed
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return strings.TrimRight(trimmed, "/")
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""

	cleanPath := strings.Trim(parsed.Path, "/")
	if cleanPath != "" {
		segs := strings.Split(cleanPath, "/")
		cut := len(segs)
		for i, seg := range segs {
			if arrUISubpathSegments[strings.ToLower(strings.TrimSpace(seg))] {
				cut = i
				break
			}
		}
		segs = segs[:cut]
		if len(segs) == 0 {
			parsed.Path = ""
		} else {
			parsed.Path = "/" + strings.Join(segs, "/")
		}
	} else {
		parsed.Path = ""
	}
	return strings.TrimRight(parsed.String(), "/")
}

func (a *App) buildArrHTTPClient(allowInsecureSSL bool) *http.Client {
	if a.httpCli != nil && a.httpCli.Transport != nil {
		return a.httpCli
	}
	timeout := 25 * time.Second
	if a.httpCli != nil && a.httpCli.Timeout > timeout {
		timeout = a.httpCli.Timeout
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	if allowInsecureSSL {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // #nosec G402 -- explicit opt-in checkbox per Arr server
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
	}
}

func (a *App) arrRequestJSON(ctx context.Context, trace *RunTrace, method, serviceName, baseURL, apiKey string, allowInsecureSSL bool, endpoint string, reqBody any, out any) ([]byte, error) {
	cleanBase := NormalizeArrURL(baseURL)
	if cleanBase == "" {
		return nil, fmt.Errorf("%s URL is required", serviceName)
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, fmt.Errorf("%s API key is required", serviceName)
	}

	var rdr io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return nil, fmt.Errorf("request encode failed: %v", err)
		}
		rdr = bytes.NewReader(b)
	}

	target := cleanBase + endpoint
	req, err := http.NewRequestWithContext(ctx, method, target, rdr)
	if err != nil {
		return nil, fmt.Errorf("request build failed: %s", sanitizeCredentialError(err.Error(), apiKey))
	}
	req.Header.Set("X-Api-Key", strings.TrimSpace(apiKey))
	req.Header.Set("Accept", "application/json")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", "nexus-silo-plugin/"+a.effectivePluginVersion())

	cli := a.buildArrHTTPClient(allowInsecureSSL)
	start := time.Now()
	resp, err := cli.Do(req)
	durMs := time.Since(start).Milliseconds()
	if err != nil {
		cleanErr := fmt.Errorf("%s", sanitizeCredentialError(err.Error(), apiKey))
		if trace != nil {
			trace.APICall(strings.ToUpper(serviceName), method, endpoint, 0, durMs, cleanErr)
		}
		return nil, cleanErr
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 32*1024*1024))
	if readErr != nil {
		cleanErr := fmt.Errorf("%s", sanitizeCredentialError(readErr.Error(), apiKey))
		if trace != nil {
			trace.APICall(strings.ToUpper(serviceName), method, endpoint, resp.StatusCode, durMs, cleanErr)
		}
		return nil, cleanErr
	}

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		apiErr := fmt.Errorf("HTTP %d: Invalid %s API key", resp.StatusCode, serviceName)
		if trace != nil {
			trace.APICall(strings.ToUpper(serviceName), method, endpoint, resp.StatusCode, durMs, apiErr)
		}
		return body, apiErr
	}
	if resp.StatusCode >= 400 {
		apiErr := fmt.Errorf("HTTP %d from %s %s", resp.StatusCode, serviceName, endpoint)
		if trace != nil {
			trace.APICall(strings.ToUpper(serviceName), method, endpoint, resp.StatusCode, durMs, apiErr)
		}
		return body, apiErr
	}
	if trace != nil {
		trace.APICall(strings.ToUpper(serviceName), method, endpoint, resp.StatusCode, durMs, nil)
	}
	if out != nil && len(body) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			return body, fmt.Errorf("invalid JSON from %s %s: %v", serviceName, endpoint, err)
		}
	}
	return body, nil
}

// arrGetJSON executes a strictly read-only GET request against Radarr or Sonarr.
func (a *App) arrGetJSON(ctx context.Context, trace *RunTrace, serviceName, baseURL, apiKey string, allowInsecureSSL bool, endpoint string, out any) error {
	_, err := a.arrRequestJSON(ctx, trace, http.MethodGet, serviceName, baseURL, apiKey, allowInsecureSSL, endpoint, nil, out)
	return err
}

// arrPostJSON executes a POST request against Radarr or Sonarr. Never invoked in Dry Run mode.
func (a *App) arrPostJSON(ctx context.Context, trace *RunTrace, serviceName, baseURL, apiKey string, allowInsecureSSL bool, endpoint string, reqBody any, out any) error {
	_, err := a.arrRequestJSON(ctx, trace, http.MethodPost, serviceName, baseURL, apiKey, allowInsecureSSL, endpoint, reqBody, out)
	return err
}

// arrDelete executes a DELETE request against Radarr or Sonarr. Never invoked in Dry Run mode.
func (a *App) arrDelete(ctx context.Context, trace *RunTrace, serviceName, baseURL, apiKey string, allowInsecureSSL bool, endpoint string) error {
	_, err := a.arrRequestJSON(ctx, trace, http.MethodDelete, serviceName, baseURL, apiKey, allowInsecureSSL, endpoint, nil, nil)
	return err
}

// ProbeArrServer performs a strictly read-only (GET-only) discovery probe of Radarr or Sonarr.
func (a *App) ProbeArrServer(ctx context.Context, kind string, cfg ArrServerConfig) (*ArrServerProbeResult, error) {
	serviceName := "Radarr"
	itemsEndpoint := "/api/v3/movie"
	if strings.EqualFold(kind, "sonarr") {
		serviceName = "Sonarr"
		itemsEndpoint = "/api/v3/series"
	}

	trace := a.StartRunTrace("AUTOMATE", "probe_"+strings.ToLower(serviceName), a.isAutomateDryRun())
	nowStr := time.Now().UTC().Format(time.RFC3339)

	cleanURL := NormalizeArrURL(cfg.URL)
	apiKey := strings.TrimSpace(cfg.APIKey)
	trace.DebugVar("arr_service", serviceName, "target Automate media manager")
	trace.DebugVar("arr_url", cleanURL, "normalized base URL")

	var status struct {
		Version string `json:"version"`
		AppName string `json:"appName"`
	}
	if err := a.arrGetJSON(ctx, trace, serviceName, cleanURL, apiKey, cfg.AllowInsecureSSL, "/api/v3/system/status", &status); err != nil {
		res := &ArrServerProbeResult{
			Connected: false,
			CheckedAt: nowStr,
			Error:     sanitizeCredentialError(err.Error(), apiKey),
		}
		a.setArrProbeResult(kind, res)
		trace.Finish(fmt.Sprintf("%s probe failed", serviceName), err)
		return res, err
	}

	var rootFolders []ArrRootFolder
	if err := a.arrGetJSON(ctx, trace, serviceName, cleanURL, apiKey, cfg.AllowInsecureSSL, "/api/v3/rootfolder", &rootFolders); err != nil {
		res := &ArrServerProbeResult{
			Connected: false,
			Version:   strings.TrimSpace(status.Version),
			AppName:   strings.TrimSpace(status.AppName),
			CheckedAt: nowStr,
			Error:     sanitizeCredentialError(err.Error(), apiKey),
		}
		a.setArrProbeResult(kind, res)
		trace.Finish(fmt.Sprintf("%s root folder probe failed", serviceName), err)
		return res, err
	}

	var qualityProfiles []ArrQualityProfile
	if err := a.arrGetJSON(ctx, trace, serviceName, cleanURL, apiKey, cfg.AllowInsecureSSL, "/api/v3/qualityprofile", &qualityProfiles); err != nil {
		res := &ArrServerProbeResult{
			Connected: false,
			Version:   strings.TrimSpace(status.Version),
			AppName:   strings.TrimSpace(status.AppName),
			CheckedAt: nowStr,
			Error:     sanitizeCredentialError(err.Error(), apiKey),
		}
		a.setArrProbeResult(kind, res)
		trace.Finish(fmt.Sprintf("%s quality profile probe failed", serviceName), err)
		return res, err
	}

	var tags []arrTagRecord
	hasNexusTag := false
	if err := a.arrGetJSON(ctx, trace, serviceName, cleanURL, apiKey, cfg.AllowInsecureSSL, "/api/v3/tag", &tags); err == nil {
		for _, tg := range tags {
			if strings.EqualFold(strings.TrimSpace(tg.Label), AutomateTagLabel) {
				hasNexusTag = true
				break
			}
		}
	}

	var rawItems []json.RawMessage
	if err := a.arrGetJSON(ctx, trace, serviceName, cleanURL, apiKey, cfg.AllowInsecureSSL, itemsEndpoint, &rawItems); err != nil {
		res := &ArrServerProbeResult{
			Connected:       false,
			Version:         strings.TrimSpace(status.Version),
			AppName:         strings.TrimSpace(status.AppName),
			HasNexusTag:     hasNexusTag,
			RootFolders:     rootFolders,
			QualityProfiles: qualityProfiles,
			CheckedAt:       nowStr,
			Error:           sanitizeCredentialError(err.Error(), apiKey),
		}
		a.setArrProbeResult(kind, res)
		trace.Finish(fmt.Sprintf("%s item index probe failed", serviceName), err)
		return res, err
	}

	res := &ArrServerProbeResult{
		Connected:       true,
		Version:         strings.TrimSpace(status.Version),
		AppName:         strings.TrimSpace(status.AppName),
		IndexedCount:    len(rawItems),
		HasNexusTag:     hasNexusTag,
		RootFolders:     rootFolders,
		QualityProfiles: qualityProfiles,
		CheckedAt:       nowStr,
	}
	a.setArrProbeResult(kind, res)
	trace.Step(
		fmt.Sprintf("Connected to %s v%s (%d items indexed, %d profiles, %d root folders)", serviceName, res.Version, res.IndexedCount, len(res.QualityProfiles), len(res.RootFolders)),
		fmt.Sprintf("has_nexus_tag=%v", res.HasNexusTag),
	)
	trace.Finish(fmt.Sprintf("%s read-only probe succeeded", serviceName), nil)
	return res, nil
}

func (a *App) setArrProbeResult(kind string, res *ArrServerProbeResult) {
	a.arrProbeMu.Lock()
	defer a.arrProbeMu.Unlock()
	if strings.EqualFold(kind, "sonarr") {
		a.sonarrProbe = res
		a.sonarrProbeAttempted = true
	} else {
		a.radarrProbe = res
		a.radarrProbeAttempted = true
	}
}

func (a *App) resetArrProbeState(kind string) {
	a.arrProbeMu.Lock()
	defer a.arrProbeMu.Unlock()
	if strings.EqualFold(kind, "sonarr") {
		a.sonarrProbe = nil
		a.sonarrProbeAttempted = false
	} else {
		a.radarrProbe = nil
		a.radarrProbeAttempted = false
	}
}

func (a *App) wasArrProbeAttempted(kind string) bool {
	a.arrProbeMu.RLock()
	defer a.arrProbeMu.RUnlock()
	if strings.EqualFold(kind, "sonarr") {
		return a.sonarrProbeAttempted
	}
	return a.radarrProbeAttempted
}

// ensureArrProbed automatically resolves Radarr/Sonarr Quality Profiles and Root Folders once
// for configured servers when no probe result is cached yet.
func (a *App) ensureArrProbed(ctx context.Context, kind string) {
	if a.httpCli == nil {
		return
	}
	if a.getArrProbeResult(kind) != nil || a.wasArrProbeAttempted(kind) {
		return
	}
	a.mu.RLock()
	var cfg ArrServerConfig
	if strings.EqualFold(kind, "sonarr") {
		cfg = a.state.Sonarr
	} else {
		cfg = a.state.Radarr
	}
	a.mu.RUnlock()
	if NormalizeArrURL(cfg.URL) == "" || strings.TrimSpace(cfg.APIKey) == "" {
		return
	}

	a.arrProbeRunMu.Lock()
	defer a.arrProbeRunMu.Unlock()
	if a.getArrProbeResult(kind) != nil || a.wasArrProbeAttempted(kind) {
		return
	}
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, _ = a.ProbeArrServer(probeCtx, kind, cfg)
}

func (a *App) autoProbeConfiguredArrServers(ctx context.Context) {
	a.ensureArrProbed(ctx, "radarr")
	a.ensureArrProbed(ctx, "sonarr")
}

func (a *App) getArrProbeResult(kind string) *ArrServerProbeResult {
	a.arrProbeMu.RLock()
	defer a.arrProbeMu.RUnlock()
	var src *ArrServerProbeResult
	if strings.EqualFold(kind, "sonarr") {
		src = a.sonarrProbe
	} else {
		src = a.radarrProbe
	}
	if src == nil {
		return nil
	}
	cp := *src
	if len(src.RootFolders) > 0 {
		cp.RootFolders = append([]ArrRootFolder(nil), src.RootFolders...)
	}
	if len(src.QualityProfiles) > 0 {
		cp.QualityProfiles = append([]ArrQualityProfile(nil), src.QualityProfiles...)
	}
	return &cp
}

func toPublicArrConfigForKind(kind string, cfg ArrServerConfig, probe *ArrServerProbeResult) ArrServerPublicConfig {
	pub := ArrServerPublicConfig{
		Enabled:                 cfg.Enabled,
		URL:                     cfg.URL,
		AllowInsecureSSL:        cfg.AllowInsecureSSL,
		HasAPIKey:               strings.TrimSpace(cfg.APIKey) != "",
		DefaultQualityProfileID: cfg.DefaultQualityProfileID,
		DefaultRootFolder:       cfg.DefaultRootFolder,
		Probe:                   probe,
	}
	if strings.EqualFold(kind, "sonarr") {
		pub.GlobalDailyShowLimit = normalizeGlobalDailyLimit(cfg.GlobalDailyShowLimit)
	} else {
		pub.GlobalDailyMovieLimit = normalizeGlobalDailyLimit(cfg.GlobalDailyMovieLimit)
	}
	return pub
}

func toPublicArrConfig(cfg ArrServerConfig, probe *ArrServerProbeResult) ArrServerPublicConfig {
	return ArrServerPublicConfig{
		Enabled:                 cfg.Enabled,
		URL:                     cfg.URL,
		AllowInsecureSSL:        cfg.AllowInsecureSSL,
		HasAPIKey:               strings.TrimSpace(cfg.APIKey) != "",
		DefaultQualityProfileID: cfg.DefaultQualityProfileID,
		DefaultRootFolder:       cfg.DefaultRootFolder,
		GlobalDailyMovieLimit:   cfg.GlobalDailyMovieLimit,
		GlobalDailyShowLimit:    cfg.GlobalDailyShowLimit,
		Probe:                   probe,
	}
}

func (a *App) countAutomateEnabledLocked(excludeListID int) int {
	count := 0
	for _, r := range a.state.Rules {
		if r != nil && r.AutomateEnabled && r.ListID != excludeListID {
			count++
		}
	}
	return count
}

func (a *App) applyAutomateRuleFieldsLocked(existing *ListSyncRule, incoming *ListSyncRule) error {
	// Permanent AutomateID is immutable once assigned, even if Automate is later turned off.
	if existing != nil && existing.AutomateID > 0 {
		incoming.AutomateID = existing.AutomateID
	}

	if incoming.AutomateEnabled {
		activeOther := a.countAutomateEnabledLocked(incoming.ListID)
		if activeOther >= MaxAutomateLists {
			return fmt.Errorf("maximum %d lists can have Automate enabled", MaxAutomateLists)
		}
		if incoming.AutomateID == 0 {
			if a.state.NextAutomateID < 1 {
				a.state.NextAutomateID = 1
			}
			incoming.AutomateID = a.state.NextAutomateID
			a.state.NextAutomateID++
		}
	}

	if (incoming.AutomateEnabled || incoming.AutomateConfigured) && incoming.AutomateDailyLimit <= 0 {
		incoming.AutomateDailyLimit = DefaultAutomateDailyLimit
	}
	return nil
}

// --- Rolling 24h Quota History (48h Retention) ---

func (a *App) pruneAutomateOrderHistoryLocked(now time.Time) bool {
	if len(a.state.AutomateOrderHistory) == 0 {
		return false
	}
	cutoff := now.UTC().Add(-automateHistoryMaxAge)
	changed := false
	for listID, entries := range a.state.AutomateOrderHistory {
		kept := entries[:0]
		for _, ent := range entries {
			ts, err := time.Parse(time.RFC3339, strings.TrimSpace(ent.OrderedAt))
			if err != nil || ts.UTC().Before(cutoff) {
				changed = true
				continue
			}
			kept = append(kept, ent)
		}
		if len(kept) == 0 {
			delete(a.state.AutomateOrderHistory, listID)
			changed = true
		} else if len(kept) != len(entries) {
			a.state.AutomateOrderHistory[listID] = append([]AutomateOrderEntry(nil), kept...)
			changed = true
		}
	}
	return changed
}

func (a *App) countRecentAutomateOrdersLocked(listID int, now time.Time) int {
	entries := a.state.AutomateOrderHistory[listID]
	if len(entries) == 0 {
		return 0
	}
	cutoff := now.UTC().Add(-automateQuotaWindow)
	count := 0
	for _, ent := range entries {
		ts, err := time.Parse(time.RFC3339, strings.TrimSpace(ent.OrderedAt))
		if err != nil {
			continue
		}
		if !ts.UTC().Before(cutoff) {
			count++
		}
	}
	return count
}

func (a *App) countGlobalRecentAutomateOrdersLocked(mediaType string, now time.Time) int {
	if len(a.state.AutomateOrderHistory) == 0 {
		return 0
	}
	cutoff := now.UTC().Add(-automateQuotaWindow)
	wantMovie := mediaType == "" || strings.EqualFold(mediaType, "movie")
	count := 0
	for _, entries := range a.state.AutomateOrderHistory {
		for _, ent := range entries {
			mt := strings.ToLower(strings.TrimSpace(ent.MediaType))
			isMovie := mt == "" || mt == "movie"
			if wantMovie != isMovie {
				continue
			}
			ts, err := time.Parse(time.RFC3339, strings.TrimSpace(ent.OrderedAt))
			if err != nil {
				continue
			}
			if !ts.UTC().Before(cutoff) {
				count++
			}
		}
	}
	return count
}

func (a *App) oldestRecentAutomateOrderLocked(listID int, now time.Time) (time.Time, bool) {
	entries := a.state.AutomateOrderHistory[listID]
	if len(entries) == 0 {
		return time.Time{}, false
	}
	cutoff := now.UTC().Add(-automateQuotaWindow)
	var oldest time.Time
	found := false
	for _, ent := range entries {
		ts, err := time.Parse(time.RFC3339, strings.TrimSpace(ent.OrderedAt))
		if err != nil || ts.UTC().Before(cutoff) {
			continue
		}
		if !found || ts.UTC().Before(oldest) {
			oldest = ts.UTC()
			found = true
		}
	}
	return oldest, found
}

func (a *App) pruneAutomateLifecycleLocked(now time.Time) bool {
	changed := false
	for tmdbID, expRaw := range a.state.AutomateUnavailableCooldowns {
		exp, err := time.Parse(time.RFC3339, strings.TrimSpace(expRaw))
		if err != nil || !exp.UTC().After(now.UTC()) {
			delete(a.state.AutomateUnavailableCooldowns, tmdbID)
			changed = true
		}
	}
	if len(a.state.AutomateOrders) > 0 {
		cutoff := now.UTC().Add(-automateHistoryMaxAge)
		kept := a.state.AutomateOrders[:0]
		for _, ord := range a.state.AutomateOrders {
			if isAutomateOrderActiveStatus(ord.Status) {
				kept = append(kept, ord)
				continue
			}
			refTS := ord.CompletedAt
			if strings.TrimSpace(refTS) == "" {
				refTS = ord.OrderedAt
			}
			ts, err := time.Parse(time.RFC3339, strings.TrimSpace(refTS))
			if err != nil || ts.UTC().Before(cutoff) {
				changed = true
				continue
			}
			kept = append(kept, ord)
		}
		if len(kept) != len(a.state.AutomateOrders) {
			a.state.AutomateOrders = append([]AutomateOrderRecord(nil), kept...)
			changed = true
		}
	}
	return changed
}

func isAutomateOrderActiveStatus(st string) bool {
	switch strings.ToLower(strings.TrimSpace(st)) {
	case AutomateOrderStatusSearching, AutomateOrderStatusDownloading, AutomateOrderStatusImporting, AutomateOrderStatusIndexing:
		return true
	default:
		return false
	}
}

func (a *App) isTMDBOnUnavailableCooldownLocked(tmdbID int, now time.Time) bool {
	if tmdbID <= 0 || len(a.state.AutomateUnavailableCooldowns) == 0 {
		return false
	}
	raw, ok := a.state.AutomateUnavailableCooldowns[tmdbID]
	if !ok {
		return false
	}
	exp, err := time.Parse(time.RFC3339, strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return exp.UTC().After(now.UTC())
}

func (a *App) setTMDBUnavailableCooldownLocked(tmdbID int, now time.Time) {
	if tmdbID <= 0 {
		return
	}
	if a.state.AutomateUnavailableCooldowns == nil {
		a.state.AutomateUnavailableCooldowns = make(map[int]string)
	}
	a.state.AutomateUnavailableCooldowns[tmdbID] = now.UTC().Add(7 * 24 * time.Hour).Format(time.RFC3339)
}

func (a *App) buildAutomateListRuntimeLocked(now time.Time) map[int]AutomateListRuntimeInfo {
	out := make(map[int]AutomateListRuntimeInfo)
	cutoff := now.UTC().Add(-automateQuotaWindow)
	for _, r := range a.state.Rules {
		if r == nil || !r.AutomateEnabled {
			continue
		}
		dailyLimit := r.AutomateDailyLimit
		if dailyLimit <= 0 {
			dailyLimit = DefaultAutomateDailyLimit
		}
		used24h := a.countRecentAutomateOrdersLocked(r.ListID, now)
		info := AutomateListRuntimeInfo{
			QuotaUsed24h:        used24h,
			DailyLimit:          dailyLimit,
			ExhaustedCandidates: a.state.AutomateListExhausted[r.ListID],
		}
		if oldest, ok := a.oldestRecentAutomateOrderLocked(r.ListID, now); ok {
			info.NextQuotaResetAt = oldest.Add(automateQuotaWindow).UTC().Format(time.RFC3339)
		}

		var latestActiveMsg string
		var latestAnyMsg string
		for _, ord := range a.state.AutomateOrders {
			if ord.ListID != r.ListID {
				continue
			}
			ts, err := time.Parse(time.RFC3339, strings.TrimSpace(ord.OrderedAt))
			inWindow := err == nil && !ts.UTC().Before(cutoff)
			if isAutomateOrderActiveStatus(ord.Status) {
				info.ActiveCount++
				if strings.TrimSpace(ord.StatusDetail) != "" {
					latestActiveMsg = ord.StatusDetail
				}
			} else if inWindow && strings.EqualFold(ord.Status, AutomateOrderStatusComplete) {
				info.CompleteTodayCount++
			}
			if inWindow && strings.TrimSpace(ord.StatusDetail) != "" {
				latestAnyMsg = ord.StatusDetail
			}
		}
		if latestActiveMsg != "" {
			info.LatestStatusMessage = latestActiveMsg
		} else if latestAnyMsg != "" {
			info.LatestStatusMessage = latestAnyMsg
		}
		out[r.ListID] = info
	}
	return out
}

func (a *App) recordAutomateOrderLocked(listID int, entry AutomateOrderEntry, now time.Time) {
	if a.state.AutomateOrderHistory == nil {
		a.state.AutomateOrderHistory = make(map[int][]AutomateOrderEntry)
	}
	if strings.TrimSpace(entry.OrderedAt) == "" {
		entry.OrderedAt = now.UTC().Format(time.RFC3339)
	}
	a.state.AutomateOrderHistory[listID] = append(a.state.AutomateOrderHistory[listID], entry)
	a.pruneAutomateOrderHistoryLocked(now)
}

func (a *App) recordAutomateOrderLifecycleLocked(rec AutomateOrderRecord, now time.Time) {
	if strings.TrimSpace(rec.OrderedAt) == "" {
		rec.OrderedAt = now.UTC().Format(time.RFC3339)
	}
	if strings.TrimSpace(rec.UpdatedAt) == "" {
		rec.UpdatedAt = now.UTC().Format(time.RFC3339)
	}
	if strings.TrimSpace(rec.ID) == "" {
		rec.ID = fmt.Sprintf("ord-%d-%d-%d", rec.ListID, rec.TMDBID, now.UnixNano())
	}
	a.state.AutomateOrders = append(a.state.AutomateOrders, rec)
	a.pruneAutomateLifecycleLocked(now)
}

func cloneAutomateRunSummary(src *AutomateRunSummary) *AutomateRunSummary {
	if src == nil {
		return nil
	}
	cp := *src
	if len(src.ListResults) > 0 {
		cp.ListResults = make([]AutomateListRunResult, len(src.ListResults))
		for i, lr := range src.ListResults {
			cp.ListResults[i] = lr
			if len(lr.OrderedTitles) > 0 {
				cp.ListResults[i].OrderedTitles = append([]string(nil), lr.OrderedTitles...)
			}
		}
	}
	return &cp
}

// --- Radarr & Sonarr Parallel Engine Types & Helpers ---

type arrTagRecord struct {
	ID    int    `json:"id"`
	Label string `json:"label"`
}

type radarrMovieRecord struct {
	ID        int    `json:"id"`
	Title     string `json:"title"`
	Year      int    `json:"year"`
	TMDBID    int    `json:"tmdbId"`
	Monitored bool   `json:"monitored"`
	HasFile   bool   `json:"hasFile"`
	Tags      []int  `json:"tags,omitempty"`
}

type radarrLookupMovie struct {
	Title           string          `json:"title"`
	OriginalTitle   string          `json:"originalTitle,omitempty"`
	SortTitle       string          `json:"sortTitle,omitempty"`
	Year            int             `json:"year"`
	TMDBID          int             `json:"tmdbId"`
	IMDBID          string          `json:"imdbId,omitempty"`
	TitleSlug       string          `json:"titleSlug,omitempty"`
	Status          string          `json:"status,omitempty"`
	InCinemas       string          `json:"inCinemas,omitempty"`
	PhysicalRelease string          `json:"physicalRelease,omitempty"`
	DigitalRelease  string          `json:"digitalRelease,omitempty"`
	Overview        string          `json:"overview,omitempty"`
	Images          json.RawMessage `json:"images,omitempty"`
	RemotePoster    string          `json:"remotePoster,omitempty"`
}

type radarrQueueRecord struct {
	ID                    int     `json:"id"`
	MovieID               int     `json:"movieId"`
	Title                 string  `json:"title"`
	Size                  float64 `json:"size"`
	SizeLeft              float64 `json:"sizeleft"`
	Status                string  `json:"status"`
	TrackedDownloadStatus string  `json:"trackedDownloadStatus"`
	TrackedDownloadState  string  `json:"trackedDownloadState"`
	TimeLeft              string  `json:"timeleft"`
	ErrorMessage          string  `json:"errorMessage"`
}

type radarrCommandRecord struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Body   struct {
		MovieID  int   `json:"movieId"`
		MovieIDs []int `json:"movieIds"`
	} `json:"body"`
}

type radarrHistoryRecord struct {
	ID        int    `json:"id"`
	MovieID   int    `json:"movieId"`
	EventType string `json:"eventType"`
	Date      string `json:"date"`
}

type radarrAddOptions struct {
	SearchForMovie bool `json:"searchForMovie"`
}

type radarrAddMoviePayload struct {
	Title               string           `json:"title"`
	Year                int              `json:"year,omitempty"`
	TMDBID              int              `json:"tmdbId"`
	TitleSlug           string           `json:"titleSlug,omitempty"`
	Images              json.RawMessage  `json:"images,omitempty"`
	QualityProfileID    int              `json:"qualityProfileId"`
	RootFolderPath      string           `json:"rootFolderPath"`
	Monitored           bool             `json:"monitored"`
	MinimumAvailability string           `json:"minimumAvailability"`
	Tags                []int            `json:"tags"`
	AddOptions          radarrAddOptions `json:"addOptions"`
}

type sonarrSeriesRecord struct {
	ID        int    `json:"id"`
	Title     string `json:"title"`
	Year      int    `json:"year"`
	TVDBID    int    `json:"tvdbId"`
	TMDBID    int    `json:"tmdbId"`
	Monitored bool   `json:"monitored"`
}

type sonarrLookupSeries struct {
	Title     string          `json:"title"`
	Year      int             `json:"year"`
	TVDBID    int             `json:"tvdbId"`
	TMDBID    int             `json:"tmdbId,omitempty"`
	TitleSlug string          `json:"titleSlug,omitempty"`
	Images    json.RawMessage `json:"images,omitempty"`
}

type sonarrAddOptions struct {
	SearchForMissingEpisodes bool `json:"searchForMissingEpisodes"`
}

type sonarrAddSeriesPayload struct {
	Title            string           `json:"title"`
	Year             int              `json:"year,omitempty"`
	TVDBID           int              `json:"tvdbId"`
	TitleSlug        string           `json:"titleSlug,omitempty"`
	Images           json.RawMessage  `json:"images,omitempty"`
	QualityProfileID int              `json:"qualityProfileId"`
	RootFolderPath   string           `json:"rootFolderPath"`
	Monitored        bool             `json:"monitored"`
	SeasonFolder     bool             `json:"seasonFolder"`
	Tags             []int            `json:"tags"`
	AddOptions       sonarrAddOptions `json:"addOptions"`
}

func extractEntryTMDBID(e mdblistEntry) int {
	if e.IDs.TMDB > 0 {
		return e.IDs.TMDB
	}
	if e.TMDBID > 0 {
		return e.TMDBID
	}
	if e.ID > 0 {
		return e.ID
	}
	return 0
}

func formatMovieTitleYear(title string, year int) string {
	t := strings.TrimSpace(title)
	if t == "" {
		return "Unknown Movie"
	}
	if year > 0 {
		return fmt.Sprintf("%s (%d)", t, year)
	}
	return t
}

func resolveAutomateMovieTarget(rule *ListSyncRule, radarrCfg ArrServerConfig) (int, string, error) {
	profileID := 0
	if rule != nil && rule.AutomateQualityProfileID > 0 {
		profileID = rule.AutomateQualityProfileID
	} else {
		profileID = radarrCfg.DefaultQualityProfileID
	}
	rootFolder := ""
	if rule != nil && strings.TrimSpace(rule.AutomateRootFolder) != "" {
		rootFolder = strings.TrimSpace(rule.AutomateRootFolder)
	} else {
		rootFolder = strings.TrimSpace(radarrCfg.DefaultRootFolder)
	}
	if profileID <= 0 {
		return 0, "", fmt.Errorf("missing Radarr Quality Profile (set per-list override or Radarr default)")
	}
	if rootFolder == "" {
		return 0, "", fmt.Errorf("missing Radarr Root Folder (set per-list override or Radarr default)")
	}
	return profileID, rootFolder, nil
}

func resolveAutomateSeriesTarget(rule *ListSyncRule, sonarrCfg ArrServerConfig) (int, string, error) {
	profileID := 0
	if rule != nil && rule.AutomateQualityProfileID > 0 {
		profileID = rule.AutomateQualityProfileID
	} else {
		profileID = sonarrCfg.DefaultQualityProfileID
	}
	rootFolder := ""
	if rule != nil && strings.TrimSpace(rule.AutomateRootFolder) != "" {
		rootFolder = strings.TrimSpace(rule.AutomateRootFolder)
	} else {
		rootFolder = strings.TrimSpace(sonarrCfg.DefaultRootFolder)
	}
	if profileID <= 0 {
		return 0, "", fmt.Errorf("missing Sonarr Quality Profile (set per-list override or Sonarr default)")
	}
	if rootFolder == "" {
		return 0, "", fmt.Errorf("missing Sonarr Root Folder (set per-list override or Sonarr default)")
	}
	return profileID, rootFolder, nil
}

func (a *App) fetchRadarrMovieIndex(ctx context.Context, trace *RunTrace, cfg ArrServerConfig) (map[int]radarrMovieRecord, error) {
	var records []radarrMovieRecord
	if err := a.arrGetJSON(ctx, trace, "Radarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/movie", &records); err != nil {
		return nil, err
	}
	out := make(map[int]radarrMovieRecord, len(records))
	for _, m := range records {
		if m.TMDBID > 0 {
			out[m.TMDBID] = m
		}
	}
	return out, nil
}

func (a *App) lookupRadarrMovieByTMDB(ctx context.Context, trace *RunTrace, cfg ArrServerConfig, tmdbID int) (*radarrLookupMovie, error) {
	endpoint := fmt.Sprintf("/api/v3/movie/lookup/tmdb?tmdbId=%d", tmdbID)
	raw, err := a.arrRequestJSON(ctx, trace, http.MethodGet, "Radarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, endpoint, nil, nil)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("empty Radarr lookup response for tmdbId=%d", tmdbID)
	}
	if trimmed[0] == '[' {
		var list []radarrLookupMovie
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, fmt.Errorf("invalid Radarr lookup array JSON: %v", err)
		}
		for i := range list {
			if list[i].TMDBID == tmdbID || list[i].TMDBID == 0 {
				if list[i].TMDBID == 0 {
					list[i].TMDBID = tmdbID
				}
				return &list[i], nil
			}
		}
		if len(list) > 0 {
			return &list[0], nil
		}
		return nil, fmt.Errorf("Radarr lookup returned no results for tmdbId=%d", tmdbID)
	}
	var item radarrLookupMovie
	if err := json.Unmarshal(trimmed, &item); err != nil {
		return nil, fmt.Errorf("invalid Radarr lookup JSON: %v", err)
	}
	if item.TMDBID == 0 {
		item.TMDBID = tmdbID
	}
	return &item, nil
}

func (a *App) ensureArrTag(ctx context.Context, trace *RunTrace, serviceName string, cfg ArrServerConfig, label string) (int, error) {
	var tags []arrTagRecord
	if err := a.arrGetJSON(ctx, trace, serviceName, cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/tag", &tags); err != nil {
		return 0, fmt.Errorf("list %s tags: %w", serviceName, err)
	}
	for _, tg := range tags {
		if strings.EqualFold(strings.TrimSpace(tg.Label), label) {
			return tg.ID, nil
		}
	}
	var created arrTagRecord
	if err := a.arrPostJSON(ctx, trace, serviceName, cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/tag", map[string]string{"label": label}, &created); err != nil {
		return 0, fmt.Errorf("create %s tag %q: %w", serviceName, label, err)
	}
	if created.ID <= 0 {
		return 0, fmt.Errorf("%s tag creation returned invalid id=%d", serviceName, created.ID)
	}
	return created.ID, nil
}

func (a *App) fetchSonarrSeriesIndex(ctx context.Context, trace *RunTrace, cfg ArrServerConfig) (map[int]sonarrSeriesRecord, error) {
	var records []sonarrSeriesRecord
	if err := a.arrGetJSON(ctx, trace, "Sonarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/series", &records); err != nil {
		return nil, err
	}
	out := make(map[int]sonarrSeriesRecord, len(records))
	for _, s := range records {
		if s.TVDBID > 0 {
			out[s.TVDBID] = s
		}
	}
	return out, nil
}

func (a *App) lookupSonarrSeriesByTVDB(ctx context.Context, trace *RunTrace, cfg ArrServerConfig, tvdbID int) (*sonarrLookupSeries, error) {
	endpoint := fmt.Sprintf("/api/v3/series/lookup?term=tvdb:%d", tvdbID)
	var list []sonarrLookupSeries
	if err := a.arrGetJSON(ctx, trace, "Sonarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, endpoint, &list); err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("Sonarr lookup returned no results for tvdbId=%d", tvdbID)
	}
	return &list[0], nil
}

func (a *App) buildSiloMovieTMDBIndex(ctx context.Context, trace *RunTrace) (map[int]bool, error) {
	a.mu.RLock()
	hasSiloKey := strings.TrimSpace(a.state.SiloAPIKey) != ""
	a.mu.RUnlock()
	if !hasSiloKey {
		if trace != nil {
			trace.Warn("Silo API key is not configured; skipping Silo catalog duplicate check", "")
		}
		return map[int]bool{}, nil
	}
	catalog, err := a.buildSiloCatalogIndexWithTrace(ctx, trace)
	if err != nil {
		return nil, err
	}
	out := make(map[int]bool, len(catalog))
	for _, ci := range catalog {
		if strings.EqualFold(ci.Type, "movie") && strings.TrimSpace(ci.TMDBID) != "" {
			if id, convErr := strconv.Atoi(strings.TrimSpace(ci.TMDBID)); convErr == nil && id > 0 {
				out[id] = true
			}
		}
		if strings.HasPrefix(ci.ContentID, "movie-tmdb-") {
			if id, convErr := strconv.Atoi(strings.TrimPrefix(ci.ContentID, "movie-tmdb-")); convErr == nil && id > 0 {
				out[id] = true
			}
		}
	}
	return out, nil
}

func hasArrTag(tags []int, targetID int) bool {
	if targetID <= 0 {
		return false
	}
	for _, id := range tags {
		if id == targetID {
			return true
		}
	}
	return false
}

func isRadarrLookupReleased(lookup *radarrLookupMovie, entry mdblistEntry, now time.Time) bool {
	if lookup == nil {
		return false
	}
	if strings.ToLower(strings.TrimSpace(lookup.Status)) != "released" {
		return false
	}
	if strings.TrimSpace(entry.ReleaseDate) != "" {
		if ts, ok := parseFlexTime(entry.ReleaseDate); ok && ts.After(now.UTC().Add(24*time.Hour)) {
			return false
		}
	}
	return true
}

func (a *App) processAutomateMovieCandidate(
	ctx context.Context,
	trace *RunTrace,
	dryRun bool,
	now time.Time,
	rule *ListSyncRule,
	entry mdblistEntry,
	effProfileID int,
	effRootFolder string,
	radarrCfg ArrServerConfig,
	siloMovieTMDB map[int]bool,
	radarrByTMDB map[int]radarrMovieRecord,
	orderedThisCycle map[int]bool,
	nexusTagID *int,
	res *AutomateListRunResult,
	effectiveRemaining int,
) (handled bool, abortList bool) {
	if res.OrderedCount >= effectiveRemaining {
		return false, true
	}
	tmdbID := extractEntryTMDBID(entry)
	if tmdbID <= 0 {
		res.SkippedInvalid++
		return false, false
	}
	if siloMovieTMDB[tmdbID] {
		res.SkippedInSilo++
		trace.DebugVar("automate_skip_silo", map[string]any{
			"list_id": rule.ListID,
			"tmdb_id": tmdbID,
			"title":   entry.Title,
		}, "movie already exists in Silo catalog")
		return false, false
	}
	if existing, ok := radarrByTMDB[tmdbID]; ok {
		res.SkippedInArr++
		trace.DebugVar("automate_skip_radarr", map[string]any{
			"list_id":   rule.ListID,
			"tmdb_id":   tmdbID,
			"title":     existing.Title,
			"monitored": existing.Monitored,
		}, "movie already exists in Radarr library")
		return false, false
	}
	if orderedThisCycle[tmdbID] {
		res.SkippedInArr++
		return false, false
	}
	a.mu.RLock()
	onCooldown := a.isTMDBOnUnavailableCooldownLocked(tmdbID, now)
	a.mu.RUnlock()
	if onCooldown {
		res.SkippedInvalid++
		trace.Skip("Skipped movie on 7-day unavailable cooldown", fmt.Sprintf("list=#%d tmdb=%d (%s)", rule.ListID, tmdbID, strings.TrimSpace(entry.Title)), map[string]any{
			"list_id": rule.ListID,
			"tmdb_id": tmdbID,
		})
		return false, false
	}

	lookup, err := a.lookupRadarrMovieByTMDB(ctx, trace, radarrCfg, tmdbID)
	if err != nil {
		res.SkippedInvalid++
		trace.Warn(fmt.Sprintf("Radarr lookup failed for '%s' (tmdb=%d)", strings.TrimSpace(entry.Title), tmdbID), err.Error())
		return false, false
	}

	canonTitle := strings.TrimSpace(lookup.Title)
	if canonTitle == "" {
		canonTitle = strings.TrimSpace(entry.Title)
	}
	canonYear := lookup.Year
	if canonYear <= 0 {
		canonYear = entry.ReleaseYear
	}

	if !isRadarrLookupReleased(lookup, entry, now) {
		res.SkippedUnreleased++
		trace.Skip(
			"Skipped unreleased movie",
			fmt.Sprintf("%s [tmdb=%d, status=%q, release_date=%q]", formatMovieTitleYear(canonTitle, canonYear), tmdbID, lookup.Status, entry.ReleaseDate),
			map[string]any{
				"list_id":      rule.ListID,
				"tmdb_id":      tmdbID,
				"status":       lookup.Status,
				"release_date": entry.ReleaseDate,
			},
		)
		return false, false
	}

	if dryRun {
		simPayload := map[string]any{
			"title":               canonTitle,
			"year":                canonYear,
			"tmdbId":              tmdbID,
			"qualityProfileId":    effProfileID,
			"rootFolderPath":      effRootFolder,
			"monitored":           true,
			"minimumAvailability": "released",
			"tag":                 AutomateTagLabel,
			"searchForMovie":      true,
			"simulated_status":    http.StatusCreated,
		}
		trace.DebugVar("automate_dry_run_movie_payload", simPayload, fmt.Sprintf("simulated HTTP 201 Created POST /api/v3/movie for %s", formatMovieTitleYear(canonTitle, canonYear)))
		trace.DryRunAction(
			"RADARR_ADD_MOVIE",
			fmt.Sprintf("%s [tmdb=%d]", formatMovieTitleYear(canonTitle, canonYear), tmdbID),
			fmt.Sprintf("HTTP 201 Created (simulated) | qualityProfileId=%d rootFolderPath=%s minimumAvailability=released tag=%s searchForMovie=true", effProfileID, effRootFolder, AutomateTagLabel),
		)
		orderedThisCycle[tmdbID] = true
		res.OrderedCount++
		res.OrderedTitles = append(res.OrderedTitles, formatMovieTitleYear(canonTitle, canonYear))
		return true, res.OrderedCount >= effectiveRemaining
	}

	if !radarrCfg.Enabled {
		res.Error = "Radarr is disabled"
		return false, true
	}

	if *nexusTagID == 0 {
		tagID, tagErr := a.ensureArrTag(ctx, trace, "Radarr", radarrCfg, AutomateTagLabel)
		if tagErr != nil {
			res.Error = tagErr.Error()
			trace.Error(fmt.Sprintf("Failed ensuring Radarr tag %q for list #%d", AutomateTagLabel, rule.ListID), tagErr.Error())
			return false, true
		}
		*nexusTagID = tagID
	}

	payload := radarrAddMoviePayload{
		Title:               canonTitle,
		Year:                canonYear,
		TMDBID:              tmdbID,
		TitleSlug:           strings.TrimSpace(lookup.TitleSlug),
		Images:              lookup.Images,
		QualityProfileID:    effProfileID,
		RootFolderPath:      effRootFolder,
		Monitored:           true,
		MinimumAvailability: "released",
		Tags:                []int{*nexusTagID},
		AddOptions: radarrAddOptions{
			SearchForMovie: true,
		},
	}
	trace.DebugVar("automate_live_movie_payload", map[string]any{
		"list_id":             rule.ListID,
		"title":               payload.Title,
		"year":                payload.Year,
		"tmdbId":              payload.TMDBID,
		"qualityProfileId":    payload.QualityProfileID,
		"rootFolderPath":      payload.RootFolderPath,
		"minimumAvailability": payload.MinimumAvailability,
		"tags":                payload.Tags,
		"searchForMovie":      payload.AddOptions.SearchForMovie,
	}, "submitting POST /api/v3/movie")

	var created radarrMovieRecord
	if postErr := a.arrPostJSON(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, "/api/v3/movie", payload, &created); postErr != nil {
		res.Error = postErr.Error()
		trace.Error(fmt.Sprintf("Radarr add movie failed for '%s' (tmdb=%d)", formatMovieTitleYear(canonTitle, canonYear), tmdbID), postErr.Error())
		return false, false
	}

	a.mu.Lock()
	a.recordAutomateOrderLocked(rule.ListID, AutomateOrderEntry{
		TMDBID:    tmdbID,
		MediaType: "movie",
		Title:     canonTitle,
		Year:      canonYear,
		OrderedAt: now.UTC().Format(time.RFC3339),
	}, now)
	a.recordAutomateOrderLifecycleLocked(AutomateOrderRecord{
		ListID:        rule.ListID,
		AutomateID:    rule.AutomateID,
		Title:         canonTitle,
		Year:          canonYear,
		TMDBID:        tmdbID,
		RadarrMovieID: created.ID,
		Status:        AutomateOrderStatusSearching,
		StatusDetail:  fmt.Sprintf("Searching indexers for %s...", formatMovieTitleYear(canonTitle, canonYear)),
		ProgressPct:   0,
		OrderedAt:     now.UTC().Format(time.RFC3339),
		UpdatedAt:     now.UTC().Format(time.RFC3339),
	}, now)
	_ = a.saveStateLocked()
	a.mu.Unlock()
	a.wakeOrderMonitor()

	radarrByTMDB[tmdbID] = radarrMovieRecord{
		ID:        created.ID,
		Title:     canonTitle,
		Year:      canonYear,
		TMDBID:    tmdbID,
		Monitored: true,
		Tags:      []int{*nexusTagID},
	}
	orderedThisCycle[tmdbID] = true
	res.OrderedCount++
	res.QuotaUsed24h++
	res.OrderedTitles = append(res.OrderedTitles, formatMovieTitleYear(canonTitle, canonYear))
	trace.Step(
		fmt.Sprintf("Ordered '%s' via Radarr (list #%d, tmdb=%d)", formatMovieTitleYear(canonTitle, canonYear), rule.ListID, tmdbID),
		fmt.Sprintf("qualityProfileId=%d rootFolderPath=%s tag=%s searchForMovie=true", effProfileID, effRootFolder, AutomateTagLabel),
	)
	return true, res.OrderedCount >= effectiveRemaining
}

func (a *App) processAutomateSeriesCandidate(
	ctx context.Context,
	trace *RunTrace,
	dryRun bool,
	now time.Time,
	rule *ListSyncRule,
	entry mdblistEntry,
	sonarrCfg ArrServerConfig,
	sonarrByTVDB map[int]sonarrSeriesRecord,
	nexusTagID *int,
) (bool, error) {
	if !automateSonarrExecutionEnabled {
		return false, errSonarrPausedInBeta
	}
	tvdbID := entry.IDs.TVDB
	if tvdbID <= 0 {
		tvdbID = entry.TVDBID
	}
	if tvdbID <= 0 {
		return false, fmt.Errorf("missing TVDB ID for series %q", entry.Title)
	}
	if _, exists := sonarrByTVDB[tvdbID]; exists {
		return false, nil
	}
	effProfileID, effRootFolder, err := resolveAutomateSeriesTarget(rule, sonarrCfg)
	if err != nil {
		return false, err
	}
	lookup, err := a.lookupSonarrSeriesByTVDB(ctx, trace, sonarrCfg, tvdbID)
	if err != nil {
		return false, err
	}
	if dryRun {
		trace.DryRunAction("SONARR_ADD_SERIES", fmt.Sprintf("%s (%d) [tvdb=%d]", lookup.Title, lookup.Year, tvdbID), fmt.Sprintf("qualityProfileId=%d rootFolderPath=%s tag=%s", effProfileID, effRootFolder, AutomateTagLabel))
		return true, nil
	}
	if *nexusTagID == 0 {
		tagID, tagErr := a.ensureArrTag(ctx, trace, "Sonarr", sonarrCfg, AutomateTagLabel)
		if tagErr != nil {
			return false, tagErr
		}
		*nexusTagID = tagID
	}
	payload := sonarrAddSeriesPayload{
		Title:            lookup.Title,
		Year:             lookup.Year,
		TVDBID:           tvdbID,
		TitleSlug:        lookup.TitleSlug,
		Images:           lookup.Images,
		QualityProfileID: effProfileID,
		RootFolderPath:   effRootFolder,
		Monitored:        true,
		SeasonFolder:     true,
		Tags:             []int{*nexusTagID},
		AddOptions:       sonarrAddOptions{SearchForMissingEpisodes: true},
	}
	if err := a.arrPostJSON(ctx, trace, "Sonarr", sonarrCfg.URL, sonarrCfg.APIKey, sonarrCfg.AllowInsecureSSL, "/api/v3/series", payload, nil); err != nil {
		return false, err
	}
	a.mu.Lock()
	a.recordAutomateOrderLocked(rule.ListID, AutomateOrderEntry{
		TMDBID:    extractEntryTMDBID(entry),
		MediaType: "series",
		Title:     lookup.Title,
		Year:      lookup.Year,
		OrderedAt: now.UTC().Format(time.RFC3339),
	}, now)
	_ = a.saveStateLocked()
	a.mu.Unlock()
	return true, nil
}

// RunAutomateCycle executes the full Automate candidate evaluation and ordering pipeline.
// In v1.4.0-beta.5, movies (Radarr) are active (respecting AutomateDryRun) and Sonarr series execution is gated off.
func (a *App) RunAutomateCycle(ctx context.Context, trigger string) (AutomateRunSummary, error) {
	now := time.Now().UTC()
	dryRun := a.isAutomateDryRun()
	disableGlobalQuota := a.isDisableGlobalQuota()
	modeLabel := "LIVE"
	if dryRun {
		modeLabel = "DRY RUN"
	}
	trig := strings.TrimSpace(trigger)
	if trig == "" {
		trig = "manual"
	}

	if !a.automateRunMu.TryLock() {
		err := fmt.Errorf("Automate cycle is already running")
		a.writeLog("WARN", "AUTOMATE", "Skipped Automate cycle because another Automate run is in progress", "trigger="+trig)
		return AutomateRunSummary{
			Timestamp:    now.Format(time.RFC3339),
			Trigger:      trig,
			Mode:         modeLabel,
			DryRun:       dryRun,
			SonarrPaused: !automateSonarrExecutionEnabled,
			Error:        err.Error(),
		}, err
	}
	defer a.automateRunMu.Unlock()

	trace := a.StartRunTrace("AUTOMATE", trig, dryRun)
	trace.DebugVar("automate_dry_run", dryRun, "pre-release Automate Dry Run flag")
	trace.DebugVar("disable_global_quota", disableGlobalQuota, "pre-release Disable Global Quota flag")
	trace.DebugVar("automate_sonarr_execution_enabled", automateSonarrExecutionEnabled, "Sonarr series automation gate")

	a.mu.RLock()
	var activeConfigured []*ListSyncRule
	var pendingSetup []*ListSyncRule
	for _, r := range a.state.Rules {
		if r == nil || !r.AutomateEnabled {
			continue
		}
		cp := *r
		if r.AutomateConfigured {
			activeConfigured = append(activeConfigured, &cp)
		} else {
			pendingSetup = append(pendingSetup, &cp)
		}
	}
	listMetaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		listMetaMap[cl.ID] = cl
	}
	radarrCfg := a.state.Radarr
	sonarrCfg := a.state.Sonarr
	a.mu.RUnlock()

	globalMovieLimit := normalizeGlobalDailyLimit(radarrCfg.GlobalDailyMovieLimit)

	sort.Slice(activeConfigured, func(i, j int) bool {
		if activeConfigured[i].AutomateID != activeConfigured[j].AutomateID {
			return activeConfigured[i].AutomateID < activeConfigured[j].AutomateID
		}
		return activeConfigured[i].ListID < activeConfigured[j].ListID
	})
	sort.Slice(pendingSetup, func(i, j int) bool {
		if pendingSetup[i].AutomateID != pendingSetup[j].AutomateID {
			return pendingSetup[i].AutomateID < pendingSetup[j].AutomateID
		}
		return pendingSetup[i].ListID < pendingSetup[j].ListID
	})

	for _, r := range pendingSetup {
		trace.EvalRule(
			fmt.Sprintf("automate:%d:list:%d", r.AutomateID, r.ListID),
			false,
			"skipped: Automate rule is still Pending setup (automate_configured=false)",
			map[string]any{"automate_id": r.AutomateID, "list_id": r.ListID, "configured": false},
		)
	}

	summary := AutomateRunSummary{
		RunID:        trace.RunID(),
		Timestamp:    now.Format(time.RFC3339),
		Trigger:      trig,
		Mode:         modeLabel,
		DryRun:       dryRun,
		SonarrPaused: !automateSonarrExecutionEnabled,
	}

	saveSummary := func(s AutomateRunSummary) {
		a.mu.Lock()
		a.state.LastAutomateRun = cloneAutomateRunSummary(&s)
		a.cacheEpoch++
		_ = a.saveStateLocked()
		a.mu.Unlock()
	}

	if len(activeConfigured) == 0 {
		trace.Step("No active configured Automate rules to process", "")
		saveSummary(summary)
		trace.Finish("Automate cycle completed (0 active rules)", nil)
		return summary, nil
	}

	if !radarrCfg.Enabled || NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" {
		err := fmt.Errorf("Radarr must be enabled with a valid URL and API key in Automate → Config")
		summary.Error = err.Error()
		trace.Error("Radarr is not enabled or configured", err.Error())
		saveSummary(summary)
		trace.Finish("Automate cycle aborted: Radarr not configured", err)
		return summary, err
	}

	siloMovieTMDB, siloErr := a.buildSiloMovieTMDBIndex(ctx, trace)
	if siloErr != nil {
		summary.Error = siloErr.Error()
		trace.Error("Failed indexing Silo catalog for Automate duplicate protection", siloErr.Error())
		saveSummary(summary)
		trace.Finish("Automate cycle aborted: Silo catalog error", siloErr)
		return summary, siloErr
	}
	trace.DebugVar("automate_silo_movies_indexed", len(siloMovieTMDB), "movies already present in Silo catalog")

	radarrByTMDB, radErr := a.fetchRadarrMovieIndex(ctx, trace, radarrCfg)
	if radErr != nil {
		summary.Error = radErr.Error()
		trace.Error("Failed indexing Radarr movie library", radErr.Error())
		saveSummary(summary)
		trace.Finish("Automate cycle aborted: Radarr library error", radErr)
		return summary, radErr
	}
	trace.DebugVar("automate_radarr_movies_indexed", len(radarrByTMDB), "movies indexed from Radarr (monitored + unmonitored)")

	// Parallel Sonarr index (only executed when automateSonarrExecutionEnabled is true).
	var sonarrByTVDB map[int]sonarrSeriesRecord
	if automateSonarrExecutionEnabled && sonarrCfg.Enabled && NormalizeArrURL(sonarrCfg.URL) != "" && strings.TrimSpace(sonarrCfg.APIKey) != "" {
		if sIdx, sErr := a.fetchSonarrSeriesIndex(ctx, trace, sonarrCfg); sErr == nil {
			sonarrByTVDB = sIdx
		} else {
			trace.Warn("Failed indexing Sonarr series library", sErr.Error())
		}
	}

	orderedMoviesThisCycle := make(map[int]bool)
	radarrTagID := 0
	sonarrTagID := 0
	dryRunGlobalOrdered := 0

	for _, rule := range activeConfigured {
		meta, hasMeta := listMetaMap[rule.ListID]
		title := strings.TrimSpace(rule.CustomTitle)
		if title == "" && hasMeta {
			title = strings.TrimSpace(meta.Name)
		}
		if title == "" {
			if rule.ListID == WatchlistListID {
				title = "Watchlist"
			} else {
				title = fmt.Sprintf("MDBList #%d", rule.ListID)
			}
		}
		if !hasMeta {
			cat := "own"
			if rule.ListID == WatchlistListID {
				cat = "watchlist"
			}
			meta = MDBListMeta{ID: rule.ListID, Name: title, Category: cat}
		}

		dailyLimit := rule.AutomateDailyLimit
		if dailyLimit <= 0 {
			dailyLimit = DefaultAutomateDailyLimit
		}
		effMedia := NormalizeAutomateMedia(rule.AutomateMedia, DefaultAutomateMediaForMeta(meta, hasMeta))
		getMode := NormalizeAutomateGetMode(rule.AutomateGetMode)
		sortOrder := resolveAutomateSortOrder(rule)

		a.mu.Lock()
		a.pruneAutomateOrderHistoryLocked(now)
		a.pruneAutomateLifecycleLocked(now)
		used24h := a.countRecentAutomateOrdersLocked(rule.ListID, now)
		globalUsed24h := a.countGlobalRecentAutomateOrdersLocked("movie", now)
		a.mu.Unlock()

		if dryRun {
			globalUsed24h += dryRunGlobalOrdered
		}

		listRemaining := dailyLimit - used24h
		if listRemaining < 0 {
			listRemaining = 0
		}
		globalRemaining := globalMovieLimit - globalUsed24h
		if globalRemaining < 0 {
			globalRemaining = 0
		}
		effectiveRemaining := listRemaining
		if !disableGlobalQuota && globalRemaining < effectiveRemaining {
			effectiveRemaining = globalRemaining
		}

		res := AutomateListRunResult{
			ListID:       rule.ListID,
			AutomateID:   rule.AutomateID,
			ListName:     title,
			QuotaUsed24h: used24h,
			DailyLimit:   dailyLimit,
		}

		effProfileID, effRootFolder, targetErr := resolveAutomateMovieTarget(rule, radarrCfg)
		if targetErr != nil {
			res.Error = targetErr.Error()
			trace.Error(fmt.Sprintf("Skipped Automate list #%d (%s): %s", rule.AutomateID, title, targetErr.Error()), "")
			summary.ListResults = append(summary.ListResults, res)
			continue
		}

		trace.DebugVar("automate_list_eval", map[string]any{
			"automate_id":          rule.AutomateID,
			"list_id":              rule.ListID,
			"list_name":            title,
			"automate_media":       effMedia,
			"automate_get_mode":    getMode,
			"sort_order":           sortOrder,
			"profile_id":           effProfileID,
			"root_folder":          effRootFolder,
			"used_24h":             used24h,
			"daily_limit":          dailyLimit,
			"global_used_24h":      globalUsed24h,
			"global_daily_limit":   globalMovieLimit,
			"disable_global_quota": disableGlobalQuota,
			"effective_remaining":  effectiveRemaining,
		}, "evaluating Automate list")

		if effectiveRemaining <= 0 {
			reason := fmt.Sprintf("list quota reached (%d/%d)", used24h, dailyLimit)
			if !disableGlobalQuota && globalRemaining <= 0 && listRemaining > 0 {
				reason = fmt.Sprintf("global daily movie quota reached (%d/%d)", globalUsed24h, globalMovieLimit)
			}
			trace.Skip("Quota cap reached before candidate scan", fmt.Sprintf("automate=#%d list=#%d (%s): %s", rule.AutomateID, rule.ListID, title, reason), map[string]any{
				"automate_id": rule.AutomateID,
				"list_id":     rule.ListID,
				"used_24h":    used24h,
				"daily_limit": dailyLimit,
			})
			a.mu.Lock()
			if a.state.AutomateListExhausted == nil {
				a.state.AutomateListExhausted = make(map[int]bool)
			}
			a.state.AutomateListExhausted[rule.ListID] = false
			a.mu.Unlock()
			summary.ListResults = append(summary.ListResults, res)
			continue
		}

		items, _, fetchErr := a.fetchMDBListItemsForMetaSorted(ctx, meta, rule.MaxItems, sortOrder, trig)
		if fetchErr != nil {
			res.Error = fetchErr.Error()
			trace.Error(fmt.Sprintf("Failed fetching MDBList items for Automate #%d (%s)", rule.AutomateID, title), fetchErr.Error())
			summary.ListResults = append(summary.ListResults, res)
			continue
		}

		seenListTMDB := make(map[int]bool)
		for _, entry := range items {
			if res.OrderedCount >= effectiveRemaining {
				break
			}
			mt := strings.ToLower(strings.TrimSpace(entry.MediaType))
			if mt == "show" || mt == "series" {
				if effMedia == AutomateMediaMovies {
					continue
				}
				if !automateSonarrExecutionEnabled {
					res.SkippedSonarr++
					continue
				}
				if _, sErr := a.processAutomateSeriesCandidate(ctx, trace, dryRun, now, rule, entry, sonarrCfg, sonarrByTVDB, &sonarrTagID); sErr != nil {
					if errors.Is(sErr, errSonarrPausedInBeta) {
						res.SkippedSonarr++
					}
				}
				continue
			}
			if mt != "movie" || effMedia == AutomateMediaShows {
				continue
			}

			tmdbID := extractEntryTMDBID(entry)
			if tmdbID > 0 && seenListTMDB[tmdbID] {
				continue
			}
			if tmdbID > 0 {
				seenListTMDB[tmdbID] = true
			}

			_, abortList := a.processAutomateMovieCandidate(
				ctx,
				trace,
				dryRun,
				now,
				rule,
				entry,
				effProfileID,
				effRootFolder,
				radarrCfg,
				siloMovieTMDB,
				radarrByTMDB,
				orderedMoviesThisCycle,
				&radarrTagID,
				&res,
				effectiveRemaining,
			)
			if abortList || res.OrderedCount >= effectiveRemaining {
				break
			}
		}

		if dryRun {
			dryRunGlobalOrdered += res.OrderedCount
		} else {
			a.mu.Lock()
			if a.state.AutomateListExhausted == nil {
				a.state.AutomateListExhausted = make(map[int]bool)
			}
			if res.Error == "" && res.OrderedCount < effectiveRemaining {
				a.state.AutomateListExhausted[rule.ListID] = true
			} else {
				a.state.AutomateListExhausted[rule.ListID] = false
			}
			a.mu.Unlock()
		}

		if res.SkippedSonarr > 0 && !automateSonarrExecutionEnabled {
			trace.Skip(
				"Sonarr series automation paused in beta — movies-only focus",
				fmt.Sprintf("automate=#%d list=#%d (%s) skipped %d TV show item(s)", rule.AutomateID, rule.ListID, title, res.SkippedSonarr),
				map[string]any{
					"automate_id":      rule.AutomateID,
					"list_id":          rule.ListID,
					"skipped_tv_shows": res.SkippedSonarr,
				},
			)
		}

		listSkipped := res.SkippedInSilo + res.SkippedInArr + res.SkippedQuota + res.SkippedSonarr + res.SkippedInvalid + res.SkippedUnreleased
		trace.EvalRule(
			fmt.Sprintf("automate:%d:list:%d", rule.AutomateID, rule.ListID),
			res.OrderedCount > 0,
			fmt.Sprintf("%s: ordered=%d skipped=%d (silo=%d radarr=%d quota=%d unreleased=%d sonarr_paused=%d)", title, res.OrderedCount, listSkipped, res.SkippedInSilo, res.SkippedInArr, res.SkippedQuota, res.SkippedUnreleased, res.SkippedSonarr),
			map[string]any{
				"automate_id":        rule.AutomateID,
				"list_id":            rule.ListID,
				"ordered":            res.OrderedCount,
				"skipped_silo":       res.SkippedInSilo,
				"skipped_radarr":     res.SkippedInArr,
				"skipped_quota":      res.SkippedQuota,
				"skipped_unreleased": res.SkippedUnreleased,
				"skipped_sonarr":     res.SkippedSonarr,
				"quota_used_24h":     res.QuotaUsed24h,
				"daily_limit":        res.DailyLimit,
				"dry_run":            dryRun,
			},
		)

		summary.TotalOrdered += res.OrderedCount
		summary.TotalSkipped += listSkipped
		summary.ListResults = append(summary.ListResults, res)
	}

	saveSummary(summary)
	trace.Finish(
		fmt.Sprintf("Automate cycle completed (%s): %d movie(s) across %d list(s), %d skipped", modeLabel, summary.TotalOrdered, len(summary.ListResults), summary.TotalSkipped),
		nil,
	)
	return summary, nil
}

// --- Lightweight Active-Order Lifecycle Monitor & Beta Tagged Cleanup ---

func (a *App) hasActiveAutomateOrdersLocked() bool {
	for _, ord := range a.state.AutomateOrders {
		if isAutomateOrderActiveStatus(ord.Status) {
			return true
		}
	}
	return false
}

func (a *App) hasActiveAutomateOrders() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.hasActiveAutomateOrdersLocked()
}

func (a *App) wakeOrderMonitor() {
	if a.orderMonWakeCh == nil {
		return
	}
	select {
	case a.orderMonWakeCh <- struct{}{}:
	default:
	}
}

// StartAutomateOrderMonitor starts the background active-order poller once.
// It polls every 12 seconds ONLY while at least one order is active (zero overhead when idle).
func (a *App) StartAutomateOrderMonitor() {
	a.orderMonStartOnce.Do(func() {
		if a.orderMonWakeCh == nil {
			a.orderMonWakeCh = make(chan struct{}, 1)
		}
		if a.orderMonStopCh == nil {
			a.orderMonStopCh = make(chan struct{})
		}
		if a.orderPollInterval <= 0 {
			a.orderPollInterval = 12 * time.Second
		}
		go a.runOrderMonitorLoop(a.orderMonStopCh)
	})
}

func (a *App) runOrderMonitorLoop(stopCh <-chan struct{}) {
	for {
		if !a.hasActiveAutomateOrders() {
			select {
			case <-stopCh:
				return
			case <-a.orderMonWakeCh:
			}
		}

		interval := a.orderPollInterval
		if interval <= 0 {
			interval = 12 * time.Second
		}
		ticker := time.NewTicker(interval)
	activeLoop:
		for a.hasActiveAutomateOrders() {
			select {
			case <-stopCh:
				ticker.Stop()
				return
			case <-a.orderMonWakeCh:
				// Immediate wake requested; keep ticking on schedule.
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				_ = a.pollActiveAutomateOrders(ctx, time.Now().UTC())
				cancel()
				if !a.hasActiveAutomateOrders() {
					break activeLoop
				}
			}
		}
		ticker.Stop()
	}
}

func (a *App) fetchRadarrTagsMap(ctx context.Context, trace *RunTrace, cfg ArrServerConfig) (map[int]string, int, error) {
	var tags []arrTagRecord
	if err := a.arrGetJSON(ctx, trace, "Radarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/tag", &tags); err != nil {
		return nil, 0, err
	}
	byID := make(map[int]string, len(tags))
	nexusTagID := 0
	for _, tg := range tags {
		byID[tg.ID] = tg.Label
		if strings.EqualFold(strings.TrimSpace(tg.Label), AutomateTagLabel) {
			nexusTagID = tg.ID
		}
	}
	return byID, nexusTagID, nil
}

func (a *App) fetchRadarrMoviesAll(ctx context.Context, trace *RunTrace, cfg ArrServerConfig) ([]radarrMovieRecord, error) {
	var records []radarrMovieRecord
	if err := a.arrGetJSON(ctx, trace, "Radarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/movie", &records); err != nil {
		return nil, err
	}
	return records, nil
}

func (a *App) fetchRadarrQueue(ctx context.Context, trace *RunTrace, cfg ArrServerConfig) ([]radarrQueueRecord, error) {
	raw, err := a.arrRequestJSON(ctx, trace, http.MethodGet, "Radarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/queue?includeUnknownMovieItems=true&pageSize=200", nil, nil)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []radarrQueueRecord
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var page struct {
		Records []radarrQueueRecord `json:"records"`
	}
	if err := json.Unmarshal(trimmed, &page); err != nil {
		return nil, err
	}
	return page.Records, nil
}

func (a *App) fetchRadarrCommands(ctx context.Context, trace *RunTrace, cfg ArrServerConfig) ([]radarrCommandRecord, error) {
	var cmds []radarrCommandRecord
	if err := a.arrGetJSON(ctx, trace, "Radarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/command", &cmds); err != nil {
		return nil, err
	}
	return cmds, nil
}

func (a *App) fetchRadarrMovieHistory(ctx context.Context, trace *RunTrace, cfg ArrServerConfig, radarrMovieID int) ([]radarrHistoryRecord, error) {
	endpoint := fmt.Sprintf("/api/v3/history/movie?movieId=%d", radarrMovieID)
	var hist []radarrHistoryRecord
	if err := a.arrGetJSON(ctx, trace, "Radarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, endpoint, &hist); err != nil {
		return nil, err
	}
	return hist, nil
}

func isRadarrMovieCommandActive(cmds []radarrCommandRecord, radarrMovieID int) bool {
	if radarrMovieID <= 0 {
		return false
	}
	for _, cmd := range cmds {
		st := strings.ToLower(strings.TrimSpace(cmd.Status))
		if st != "queued" && st != "started" {
			continue
		}
		if cmd.Body.MovieID == radarrMovieID {
			return true
		}
		for _, id := range cmd.Body.MovieIDs {
			if id == radarrMovieID {
				return true
			}
		}
	}
	return false
}

func inspectRadarrHistory(hist []radarrHistoryRecord) (hasGrabbed bool, hasFailed bool, latestEventType string) {
	var latestTS time.Time
	for _, h := range hist {
		ev := strings.ToLower(strings.TrimSpace(h.EventType))
		if ev == "grabbed" {
			hasGrabbed = true
		}
		if ev == "downloadfailed" || ev == "downloadignored" {
			hasFailed = true
		}
		if ts, ok := parseFlexTime(h.Date); ok {
			if latestTS.IsZero() || ts.After(latestTS) {
				latestTS = ts
				latestEventType = ev
			}
		} else if latestEventType == "" {
			latestEventType = ev
		}
	}
	return hasGrabbed, hasFailed, latestEventType
}

func (a *App) syncSingleList(ctx context.Context, listID int, trigger string) {
	if listID == 0 {
		return
	}
	a.mu.RLock()
	rule := a.state.Rules[listID]
	shouldSync := rule != nil && (rule.Enabled || rule.SiloCollectionID != "")
	a.mu.RUnlock()
	if !shouldSync {
		return
	}
	_ = a.SyncAllEnabled(ctx, listID, trigger)
}

func (a *App) pollActiveAutomateOrders(ctx context.Context, now time.Time) error {
	a.orderPollMu.Lock()
	defer a.orderPollMu.Unlock()

	a.mu.RLock()
	hasActive := a.hasActiveAutomateOrdersLocked()
	radarrCfg := a.state.Radarr
	a.mu.RUnlock()
	if !hasActive || !radarrCfg.Enabled || NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" {
		return nil
	}

	trace := a.StartRunTrace("AUTOMATE", "order_monitor", false)

	_, nexusTagID, tagErr := a.fetchRadarrTagsMap(ctx, trace, radarrCfg)
	if tagErr != nil {
		trace.Warn("Order monitor failed fetching Radarr tags", tagErr.Error())
	}
	movies, movErr := a.fetchRadarrMoviesAll(ctx, trace, radarrCfg)
	if movErr != nil {
		trace.Finish("Order monitor failed fetching Radarr movies", movErr)
		return movErr
	}
	byRadarrID := make(map[int]radarrMovieRecord, len(movies))
	byTMDBID := make(map[int]radarrMovieRecord, len(movies))
	for _, m := range movies {
		byRadarrID[m.ID] = m
		if m.TMDBID > 0 {
			byTMDBID[m.TMDBID] = m
		}
	}

	queueItems, qErr := a.fetchRadarrQueue(ctx, trace, radarrCfg)
	if qErr != nil {
		trace.Warn("Order monitor failed fetching Radarr queue", qErr.Error())
	}
	queueByMovieID := make(map[int]radarrQueueRecord, len(queueItems))
	for _, qi := range queueItems {
		if qi.MovieID > 0 {
			queueByMovieID[qi.MovieID] = qi
		}
	}

	cmds, cmdErr := a.fetchRadarrCommands(ctx, trace, radarrCfg)
	if cmdErr != nil {
		trace.Warn("Order monitor failed fetching Radarr commands", cmdErr.Error())
	}

	siloMovieTMDB, siloErr := a.buildSiloMovieTMDBIndex(ctx, trace)
	if siloErr != nil {
		trace.Warn("Order monitor failed indexing Silo catalog", siloErr.Error())
		siloMovieTMDB = map[int]bool{}
	}

	a.mu.RLock()
	ordersSnapshot := append([]AutomateOrderRecord(nil), a.state.AutomateOrders...)
	a.mu.RUnlock()

	changed := false
	completedListsMap := make(map[int]bool)

	for i := range ordersSnapshot {
		ord := &ordersSnapshot[i]
		if !isAutomateOrderActiveStatus(ord.Status) {
			continue
		}
		label := formatMovieTitleYear(ord.Title, ord.Year)
		orderedAt, _ := parseFlexTime(ord.OrderedAt)
		if orderedAt.IsZero() {
			orderedAt = now.UTC()
		}

		radMov, inRadarr := byRadarrID[ord.RadarrMovieID]
		if !inRadarr && ord.TMDBID > 0 {
			radMov, inRadarr = byTMDBID[ord.TMDBID]
			if inRadarr && ord.RadarrMovieID == 0 {
				ord.RadarrMovieID = radMov.ID
				changed = true
			}
		}

		if inRadarr && radMov.HasFile {
			if siloMovieTMDB[ord.TMDBID] {
				ord.Status = AutomateOrderStatusComplete
				ord.ProgressPct = 100
				ord.StatusDetail = fmt.Sprintf("%s is ready in Silo", label)
				ord.CompletedAt = now.UTC().Format(time.RFC3339)
				ord.UpdatedAt = now.UTC().Format(time.RFC3339)
				changed = true
				completedListsMap[ord.ListID] = true
				trace.Step(fmt.Sprintf("Order complete: %s (list #%d, tmdb=%d)", label, ord.ListID, ord.TMDBID), "downloaded and indexed in Silo")
				continue
			}

			// Downloaded in Radarr, awaiting Silo index.
			newDetail := fmt.Sprintf("Indexing %s in Silo...", label)
			if ord.Status != AutomateOrderStatusIndexing || ord.StatusDetail != newDetail {
				ord.Status = AutomateOrderStatusIndexing
				ord.ProgressPct = 100
				ord.StatusDetail = newDetail
				ord.UpdatedAt = now.UTC().Format(time.RFC3339)
				changed = true
			}
			if strings.TrimSpace(ord.IndexingSince) == "" {
				ord.IndexingSince = now.UTC().Format(time.RFC3339)
				changed = true
			}
			idxSince, ok := parseFlexTime(ord.IndexingSince)
			if !ord.SiloScanSent && ok && now.UTC().Sub(idxSince) >= 30*time.Second {
				if scanErr := a.triggerSiloLibraryScan(ctx, trace); scanErr == nil {
					ord.SiloScanSent = true
					changed = true
					trace.Step(fmt.Sprintf("Triggered Silo library scan for %s", label), "awaiting Silo catalog indexing >30s")
				}
			}
			continue
		}

		if inRadarr && !radMov.HasFile {
			if qi, inQueue := queueByMovieID[radMov.ID]; inQueue {
				stLower := strings.ToLower(strings.TrimSpace(qi.Status))
				tdState := strings.ToLower(strings.TrimSpace(qi.TrackedDownloadState))
				tdStatus := strings.ToLower(strings.TrimSpace(qi.TrackedDownloadStatus))

				if tdState == "importing" || tdState == "importpending" || tdState == "imported" ||
					(stLower == "completed" && qi.SizeLeft <= 0 && tdStatus != "error" && tdStatus != "warning") {
					newDetail := fmt.Sprintf("Importing %s...", label)
					if ord.Status != AutomateOrderStatusImporting || ord.StatusDetail != newDetail {
						ord.Status = AutomateOrderStatusImporting
						ord.ProgressPct = 100
						ord.StatusDetail = newDetail
						ord.UpdatedAt = now.UTC().Format(time.RFC3339)
						changed = true
					}
					continue
				}

				pct := 0.0
				if qi.Size > 0 {
					pct = 100.0 * (qi.Size - qi.SizeLeft) / qi.Size
					if pct < 0 {
						pct = 0
					}
					if pct > 100 {
						pct = 100
					}
				}
				newDetail := fmt.Sprintf("Currently downloading %s (%.0f%%)", label, pct)
				if ord.Status != AutomateOrderStatusDownloading || ord.StatusDetail != newDetail || int(ord.ProgressPct) != int(pct) {
					ord.Status = AutomateOrderStatusDownloading
					ord.ProgressPct = pct
					ord.StatusDetail = newDetail
					ord.UpdatedAt = now.UTC().Format(time.RFC3339)
					changed = true
				}
				continue
			}

			// Not in queue: check if search command is actively running.
			if isRadarrMovieCommandActive(cmds, radMov.ID) {
				newDetail := fmt.Sprintf("Searching indexers for %s...", label)
				if ord.Status != AutomateOrderStatusSearching || ord.StatusDetail != newDetail {
					ord.Status = AutomateOrderStatusSearching
					ord.StatusDetail = newDetail
					ord.UpdatedAt = now.UTC().Format(time.RFC3339)
					changed = true
				}
				continue
			}

			// Not in queue and no active search command -> check Radarr history & grace periods.
			hist, histErr := a.fetchRadarrMovieHistory(ctx, trace, radarrCfg, radMov.ID)
			if histErr != nil {
				trace.Warn(fmt.Sprintf("Order monitor failed reading Radarr history for %s", label), histErr.Error())
				continue
			}
			hasGrabbed, hasFailed, latestEv := inspectRadarrHistory(hist)
			elapsed := now.UTC().Sub(orderedAt)

			shouldRemove := (!hasGrabbed && elapsed >= 60*time.Second) ||
				(hasFailed && (latestEv == "downloadfailed" || latestEv == "downloadignored" || !hasGrabbed)) ||
				(!hasGrabbed && elapsed > 15*time.Minute)

			if shouldRemove {
				if nexusTagID <= 0 || !hasArrTag(radMov.Tags, nexusTagID) {
					ord.Status = AutomateOrderStatusUnavailable
					ord.StatusDetail = fmt.Sprintf("Title %s was not available (kept in Radarr: missing %s tag)", label, AutomateTagLabel)
					ord.CompletedAt = now.UTC().Format(time.RFC3339)
					ord.UpdatedAt = now.UTC().Format(time.RFC3339)
					changed = true
					trace.Warn(ord.StatusDetail, fmt.Sprintf("radarrMovieId=%d", radMov.ID))
					continue
				}
				delEndpoint := fmt.Sprintf("/api/v3/movie/%d?deleteFiles=true", radMov.ID)
				if delErr := a.arrDelete(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, delEndpoint); delErr != nil {
					trace.Error(fmt.Sprintf("Failed removing unavailable title %s from Radarr", label), delErr.Error())
					continue
				}
				msg := fmt.Sprintf("Title %s was not available — removed from Radarr", label)
				ord.Status = AutomateOrderStatusUnavailable
				ord.StatusDetail = msg
				ord.ProgressPct = 0
				ord.CompletedAt = now.UTC().Format(time.RFC3339)
				ord.UpdatedAt = now.UTC().Format(time.RFC3339)
				changed = true
				a.mu.Lock()
				a.setTMDBUnavailableCooldownLocked(ord.TMDBID, now)
				a.mu.Unlock()
				trace.Warn(msg, fmt.Sprintf("list=#%d tmdb=%d radarrMovieId=%d cooldown=7d", ord.ListID, ord.TMDBID, radMov.ID))
				continue
			}

			// Within 60s search grace period.
			newDetail := fmt.Sprintf("Searching indexers for %s...", label)
			if ord.Status != AutomateOrderStatusSearching || ord.StatusDetail != newDetail {
				ord.Status = AutomateOrderStatusSearching
				ord.StatusDetail = newDetail
				ord.UpdatedAt = now.UTC().Format(time.RFC3339)
				changed = true
			}
			continue
		}

		// Not found in Radarr at all.
		if siloMovieTMDB[ord.TMDBID] {
			ord.Status = AutomateOrderStatusComplete
			ord.ProgressPct = 100
			ord.StatusDetail = fmt.Sprintf("%s is ready in Silo", label)
			ord.CompletedAt = now.UTC().Format(time.RFC3339)
			ord.UpdatedAt = now.UTC().Format(time.RFC3339)
			changed = true
			completedListsMap[ord.ListID] = true
		} else if now.UTC().Sub(orderedAt) >= 15*time.Second {
			ord.Status = AutomateOrderStatusUnavailable
			ord.StatusDetail = fmt.Sprintf("Title %s was not available — removed from Radarr", label)
			ord.CompletedAt = now.UTC().Format(time.RFC3339)
			ord.UpdatedAt = now.UTC().Format(time.RFC3339)
			changed = true
		}
	}

	if changed {
		a.mu.Lock()
		a.state.AutomateOrders = ordersSnapshot
		a.pruneAutomateLifecycleLocked(now)
		a.cacheEpoch++
		_ = a.saveStateLocked()
		a.mu.Unlock()
	}

	for listID := range completedListsMap {
		go a.syncSingleList(context.Background(), listID, "automate_complete")
	}

	trace.Finish("Order monitor poll complete", nil)
	return nil
}

// GetListTaggedMovies queries live Radarr and returns movies tracked for listID that exist in Radarr AND carry the nexus-automate tag.
func (a *App) GetListTaggedMovies(ctx context.Context, listID int) ([]AutomateTaggedMovie, error) {
	a.mu.RLock()
	radarrCfg := a.state.Radarr
	trackedTMDB := make(map[int]bool)
	trackedRadarrID := make(map[int]bool)
	for _, ent := range a.state.AutomateOrderHistory[listID] {
		if ent.TMDBID > 0 {
			trackedTMDB[ent.TMDBID] = true
		}
	}
	for _, ord := range a.state.AutomateOrders {
		if ord.ListID != listID {
			continue
		}
		if ord.TMDBID > 0 {
			trackedTMDB[ord.TMDBID] = true
		}
		if ord.RadarrMovieID > 0 {
			trackedRadarrID[ord.RadarrMovieID] = true
		}
	}
	a.mu.RUnlock()

	if NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" {
		return nil, fmt.Errorf("Radarr URL and API key must be configured")
	}
	if len(trackedTMDB) == 0 && len(trackedRadarrID) == 0 {
		return []AutomateTaggedMovie{}, nil
	}

	trace := a.StartRunTrace("AUTOMATE", "list_tagged_movies", false)
	_, nexusTagID, err := a.fetchRadarrTagsMap(ctx, trace, radarrCfg)
	if err != nil {
		trace.Finish("Failed fetching Radarr tags", err)
		return nil, err
	}
	if nexusTagID <= 0 {
		trace.Finish("No nexus-automate tag found in Radarr", nil)
		return []AutomateTaggedMovie{}, nil
	}

	movies, err := a.fetchRadarrMoviesAll(ctx, trace, radarrCfg)
	if err != nil {
		trace.Finish("Failed fetching Radarr movies", err)
		return nil, err
	}

	var matched []AutomateTaggedMovie
	for _, m := range movies {
		if !hasArrTag(m.Tags, nexusTagID) {
			continue
		}
		if !trackedTMDB[m.TMDBID] && !trackedRadarrID[m.ID] {
			continue
		}
		matched = append(matched, AutomateTaggedMovie{
			RadarrMovieID: m.ID,
			TMDBID:        m.TMDBID,
			Title:         m.Title,
			Year:          m.Year,
		})
	}
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].Title != matched[j].Title {
			return matched[i].Title < matched[j].Title
		}
		return matched[i].TMDBID < matched[j].TMDBID
	})
	trace.Finish(fmt.Sprintf("Found %d verified %s movies for list #%d", len(matched), AutomateTagLabel, listID), nil)
	return matched, nil
}

// DeleteListTaggedMovies deletes all verified nexus-automate movies for listID from Radarr disk,
// confirms removal from both Radarr and Silo (triggering a Silo scan if still present after 30s),
// resets rolling 24h quota and cooldowns for those titles, and runs a single-list collection sync.
func (a *App) DeleteListTaggedMovies(ctx context.Context, listID int) ([]AutomateTaggedMovie, error) {
	trace := a.StartRunTrace("AUTOMATE", "beta_delete_tagged", false)
	tagged, err := a.GetListTaggedMovies(ctx, listID)
	if err != nil {
		trace.Finish("Failed listing tagged movies for deletion", err)
		return nil, err
	}
	if len(tagged) == 0 {
		trace.Finish(fmt.Sprintf("No verified %s movies to delete for list #%d", AutomateTagLabel, listID), nil)
		return []AutomateTaggedMovie{}, nil
	}

	a.mu.RLock()
	radarrCfg := a.state.Radarr
	a.mu.RUnlock()

	deletedTMDB := make(map[int]bool, len(tagged))
	deletedRadarrIDs := make(map[int]bool, len(tagged))
	for _, m := range tagged {
		delEndpoint := fmt.Sprintf("/api/v3/movie/%d?deleteFiles=true", m.RadarrMovieID)
		if delErr := a.arrDelete(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, delEndpoint); delErr != nil {
			trace.Finish(fmt.Sprintf("Failed deleting Radarr movie %d (%s)", m.RadarrMovieID, m.Title), delErr)
			return nil, delErr
		}
		deletedTMDB[m.TMDBID] = true
		deletedRadarrIDs[m.RadarrMovieID] = true
		trace.Step(fmt.Sprintf("Deleted %s from Radarr disk", formatMovieTitleYear(m.Title, m.Year)), fmt.Sprintf("radarrMovieId=%d tmdb=%d", m.RadarrMovieID, m.TMDBID))
	}

	// Confirm deleted movies are gone from Radarr.
	for attempt := 0; attempt < 5; attempt++ {
		movies, mErr := a.fetchRadarrMoviesAll(ctx, trace, radarrCfg)
		if mErr == nil {
			stillInRadarr := false
			for _, m := range movies {
				if deletedRadarrIDs[m.ID] || deletedTMDB[m.TMDBID] {
					stillInRadarr = true
					break
				}
			}
			if !stillInRadarr {
				break
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}

	// Poll Silo catalog for up to 30s; if any deleted items remain, trigger Silo library scan and keep polling.
	waitWindow := a.siloScanWaitTimeout
	if waitWindow <= 0 {
		waitWindow = 30 * time.Second
	}
	pollInterval := 2 * time.Second
	if waitWindow < 2*time.Second {
		pollInterval = 50 * time.Millisecond
	}

	a.mu.RLock()
	hasSiloKey := strings.TrimSpace(a.state.SiloAPIKey) != ""
	a.mu.RUnlock()

	if hasSiloKey {
		checkAllGoneFromSilo := func() (bool, error) {
			idx, sErr := a.buildSiloMovieTMDBIndex(ctx, trace)
			if sErr != nil {
				return false, sErr
			}
			for tid := range deletedTMDB {
				if idx[tid] {
					return false, nil
				}
			}
			return true, nil
		}

		deadline := time.Now().Add(waitWindow)
		allGone := false
		for {
			gone, cErr := checkAllGoneFromSilo()
			if cErr == nil && gone {
				allGone = true
				break
			}
			if time.Now().After(deadline) {
				break
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(pollInterval):
			}
		}

		if !allGone {
			trace.Step("Deleted titles still present in Silo after 30s — triggering Silo library scan", fmt.Sprintf("list_id=%d", listID))
			_ = a.triggerSiloLibraryScan(ctx, trace)
			postScanDeadline := time.Now().Add(waitWindow)
			for {
				gone, cErr := checkAllGoneFromSilo()
				if cErr == nil && gone {
					break
				}
				if time.Now().After(postScanDeadline) {
					break
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(pollInterval):
				}
			}
		}
	}

	// Reset rolling 24h quota, active orders, and unavailable cooldowns for those deleted items.
	a.mu.Lock()
	if hist := a.state.AutomateOrderHistory[listID]; len(hist) > 0 {
		kept := hist[:0]
		for _, ent := range hist {
			if deletedTMDB[ent.TMDBID] {
				continue
			}
			kept = append(kept, ent)
		}
		if len(kept) == 0 {
			delete(a.state.AutomateOrderHistory, listID)
		} else {
			a.state.AutomateOrderHistory[listID] = append([]AutomateOrderEntry(nil), kept...)
		}
	}
	if len(a.state.AutomateOrders) > 0 {
		keptOrders := a.state.AutomateOrders[:0]
		for _, ord := range a.state.AutomateOrders {
			if ord.ListID == listID && (deletedTMDB[ord.TMDBID] || deletedRadarrIDs[ord.RadarrMovieID]) {
				continue
			}
			keptOrders = append(keptOrders, ord)
		}
		a.state.AutomateOrders = append([]AutomateOrderRecord(nil), keptOrders...)
	}
	for tid := range deletedTMDB {
		delete(a.state.AutomateUnavailableCooldowns, tid)
	}
	delete(a.state.AutomateListExhausted, listID)
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()

	// Immediately sync single list collection so no ghost titles remain in Silo.
	a.syncSingleList(ctx, listID, "automate_cleanup")

	trace.Finish(fmt.Sprintf("Deleted %d %s movie(s) from Radarr & Silo for list #%d", len(tagged), AutomateTagLabel, listID), nil)
	return tagged, nil
}
