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
	automateQuotaWindow            = 24 * time.Hour
	automateHistoryMaxAge          = 48 * time.Hour
	automateUnavailableCooldownDur = 7 * 24 * time.Hour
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

func (a *App) isDebugSimulateEnabledLocked() bool {
	return a.state.DebugAndSimulate
}

func (a *App) isDebugSimulateEnabled() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.isDebugSimulateEnabledLocked()
}

func (a *App) effectiveDryRunLocked() bool {
	if !a.isDebugSimulateEnabledLocked() {
		return false
	}
	return a.state.DryRunMode
}

func (a *App) effectiveDryRun() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.effectiveDryRunLocked()
}

func (a *App) effectiveAutomateDryRunLocked() bool {
	if !a.isDebugSimulateEnabledLocked() {
		return false
	}
	if a.state.AutomateDryRun == nil {
		return a.isPrereleaseBuild()
	}
	return *a.state.AutomateDryRun
}

func (a *App) effectiveAutomateDryRun() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.effectiveAutomateDryRunLocked()
}

func (a *App) effectiveDisableGlobalQuotaLocked() bool {
	if !a.isDebugSimulateEnabledLocked() {
		return false
	}
	return a.state.DisableGlobalQuota
}

func (a *App) effectiveDisableGlobalQuota() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.effectiveDisableGlobalQuotaLocked()
}

func (a *App) effectiveLabClockOffsetSecLocked() int64 {
	if !a.isDebugSimulateEnabledLocked() {
		return 0
	}
	return a.state.LabClockOffsetSec
}

func (a *App) effectiveLabClockOffsetSec() int64 {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.effectiveLabClockOffsetSecLocked()
}

func (a *App) isAutomateDryRunLocked() bool {
	return a.effectiveAutomateDryRunLocked()
}

func (a *App) isAutomateDryRun() bool {
	return a.effectiveAutomateDryRun()
}

func (a *App) isDisableGlobalQuotaLocked() bool {
	return a.effectiveDisableGlobalQuotaLocked()
}

func (a *App) isDisableGlobalQuota() bool {
	return a.effectiveDisableGlobalQuota()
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

func (a *App) nowUTCLocked() time.Time {
	now := time.Now().UTC()
	if offset := a.effectiveLabClockOffsetSecLocked(); offset != 0 {
		return now.Add(time.Duration(offset) * time.Second)
	}
	return now
}

func (a *App) nowUTC() time.Time {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.nowUTCLocked()
}

func normalizeListDailyLimit(v int) int {
	if v <= 0 {
		return DefaultAutomateDailyLimit
	}
	if v < MinAutomateDailyLimit {
		return MinAutomateDailyLimit
	}
	if v > MaxAutomateDailyLimit {
		return MaxAutomateDailyLimit
	}
	return v
}

func normalizeAutomatePriority(v int) int {
	if v <= 0 {
		return 3
	}
	if v < 1 {
		return 1
	}
	if v > 5 {
		return 5
	}
	return v
}

func parseHHMMMinutes(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, false
	}
	hh, errH := strconv.Atoi(parts[0])
	mm, errM := strconv.Atoi(parts[1])
	if errH != nil || errM != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, false
	}
	return hh*60 + mm, true
}

func validatePauseWindow(startRaw, endRaw string) (string, string, int, error) {
	sMin, okS := parseHHMMMinutes(startRaw)
	eMin, okE := parseHHMMMinutes(endRaw)
	if !okS || !okE {
		return "", "", 0, fmt.Errorf("invalid quiet hours format; use HH:MM (24-hour)")
	}
	dur := (eMin - sMin + 1440) % 1440
	if dur < MinPauseWindowMinutes || dur > MaxPauseWindowMinutes {
		return "", "", 0, fmt.Errorf("quiet hours duration must be between 3 hours and 9 hours")
	}
	return fmt.Sprintf("%02d:%02d", sMin/60, sMin%60), fmt.Sprintf("%02d:%02d", eMin/60, eMin%60), dur, nil
}

func normalizeAutomateGlobalConfig(cfg AutomateGlobalConfig) AutomateGlobalConfig {
	out := cfg
	if out.SettleMinutes <= 0 {
		out.SettleMinutes = DefaultSettleMinutes
	} else if out.SettleMinutes < MinSettleMinutes {
		out.SettleMinutes = MinSettleMinutes
	} else if out.SettleMinutes > MaxSettleMinutes {
		out.SettleMinutes = MaxSettleMinutes
	}
	if out.MinFreeDiskGB == nil {
		out.MinFreeDiskGB = intPtr(DefaultMinFreeDiskGB)
	} else if *out.MinFreeDiskGB < 0 {
		out.MinFreeDiskGB = intPtr(0)
	}
	if strings.TrimSpace(out.PauseStartLocal) == "" {
		out.PauseStartLocal = "15:00"
	}
	if strings.TrimSpace(out.PauseEndLocal) == "" {
		out.PauseEndLocal = "00:00"
	}
	if sNorm, eNorm, _, err := validatePauseWindow(out.PauseStartLocal, out.PauseEndLocal); err == nil {
		out.PauseStartLocal = sNorm
		out.PauseEndLocal = eNorm
	} else {
		out.PauseStartLocal = "15:00"
		out.PauseEndLocal = "00:00"
		out.PauseEnabled = false
	}
	return out
}

func normalizeAutomateWatchedSettings(ws AutomateWatchedSettings) AutomateWatchedSettings {
	out := ws
	switch strings.ToLower(strings.TrimSpace(out.Mode)) {
	case AutomateWatchedModeSingleProfile:
		out.Mode = AutomateWatchedModeSingleProfile
	case AutomateWatchedModeAllProfiles:
		out.Mode = AutomateWatchedModeAllProfiles
	default:
		out.Mode = AutomateWatchedModeAdminOnly
	}
	out.SelectedProfileID = strings.TrimSpace(out.SelectedProfileID)
	if out.GracePeriodMinutes == 0 && out.GracePeriodHours > 0 {
		out.GracePeriodMinutes = out.GracePeriodHours * 60
	}
	switch out.GracePeriodMinutes {
	case 0, 5, 10, 15, 20, 30, 45, 60, 120, 180, 360, 720, 1440, 2880, 4320:
	default:
		out.GracePeriodMinutes = 1440
	}
	out.GracePeriodHours = out.GracePeriodMinutes / 60
	return out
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
	case AutomateGetPopularityDesc:
		return AutomateGetPopularityDesc
	case AutomateGetScoreDesc:
		return AutomateGetScoreDesc
	case AutomateGetAddedDesc:
		return AutomateGetAddedDesc
	case AutomateGetAddedAsc:
		return AutomateGetAddedAsc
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
	case AutomateGetPopularityDesc:
		return SortOrderPopularityDesc
	case AutomateGetScoreDesc:
		return SortOrderScoreDesc
	case AutomateGetAddedDesc:
		return SortOrderAddedDesc
	case AutomateGetAddedAsc:
		return SortOrderAddedAsc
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

// arrPutJSON executes a PUT request against Radarr or Sonarr. Never invoked in Dry Run mode.
func (a *App) arrPutJSON(ctx context.Context, trace *RunTrace, serviceName, baseURL, apiKey string, allowInsecureSSL bool, endpoint string, reqBody any, out any) error {
	_, err := a.arrRequestJSON(ctx, trace, http.MethodPut, serviceName, baseURL, apiKey, allowInsecureSSL, endpoint, reqBody, out)
	return err
}

// isAutomateUnmonitorCompleted returns true unless explicitly disabled on the list rule.
func isAutomateUnmonitorCompleted(r *ListSyncRule) bool {
	if r == nil || r.AutomateUnmonitorCompleted == nil {
		return true
	}
	return *r.AutomateUnmonitorCompleted
}

// unmonitorRadarrMovie updates a Radarr movie to monitored=false strictly if it carries nexusTagID.
func (a *App) unmonitorRadarrMovie(ctx context.Context, trace *RunTrace, radarrCfg ArrServerConfig, radarrMovieID int, nexusTagID int) error {
	if radarrMovieID <= 0 || nexusTagID <= 0 {
		return fmt.Errorf("invalid radarrMovieID=%d or nexusTagID=%d", radarrMovieID, nexusTagID)
	}
	endpoint := fmt.Sprintf("/api/v3/movie/%d", radarrMovieID)
	var movieObj map[string]any
	if err := a.arrGetJSON(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, endpoint, &movieObj); err != nil {
		return err
	}
	hasTag := false
	if rawTags, ok := movieObj["tags"].([]any); ok {
		for _, tv := range rawTags {
			if n, okNum := tv.(float64); okNum && int(n) == nexusTagID {
				hasTag = true
				break
			}
		}
	}
	if !hasTag {
		return fmt.Errorf("refusing to modify Radarr movie %d without %s tag", radarrMovieID, AutomateTagLabel)
	}
	if mon, ok := movieObj["monitored"].(bool); ok && !mon {
		return nil
	}
	movieObj["monitored"] = false
	return a.arrPutJSON(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, endpoint, movieObj, nil)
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

	if incoming.AutomateEnabled || incoming.AutomateConfigured {
		incoming.AutomateDailyLimit = normalizeListDailyLimit(incoming.AutomateDailyLimit)
		incoming.AutomatePriority = normalizeAutomatePriority(incoming.AutomatePriority)
		if incoming.AutomateUnmonitorCompleted == nil {
			incoming.AutomateUnmonitorCompleted = boolPtr(true)
		}
	}
	return nil
}

func (a *App) appendAutomateHistoryLocked(now time.Time, kind string, listID int, listName, title string, year, tmdbID int, detail string, simulated bool) {
	entry := AutomateHistoryEntry{
		ID:        fmt.Sprintf("hist-%d-%d", now.UnixNano(), len(a.state.AutomateHistory)),
		Timestamp: now.UTC().Format(time.RFC3339),
		Kind:      strings.TrimSpace(kind),
		ListID:    listID,
		ListName:  strings.TrimSpace(listName),
		Title:     strings.TrimSpace(title),
		Year:      year,
		TMDBID:    tmdbID,
		Detail:    strings.TrimSpace(detail),
		Simulated: simulated,
	}
	a.state.AutomateHistory = append(a.state.AutomateHistory, entry)
	if len(a.state.AutomateHistory) > MaxAutomateHistoryEntries {
		a.state.AutomateHistory = append([]AutomateHistoryEntry(nil), a.state.AutomateHistory[len(a.state.AutomateHistory)-MaxAutomateHistoryEntries:]...)
	}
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

func isEffectiveOrderOutcome(outcome string) bool {
	switch strings.ToLower(strings.TrimSpace(outcome)) {
	case AutomateOrderStatusUnavailable, AutomateOrderStatusFailed, AutomateOrderStatusDeleted:
		return false
	default:
		return true
	}
}

func (a *App) CountEffectiveOrdersLocked(listID int, now time.Time) int {
	entries := a.state.AutomateOrderHistory[listID]
	if len(entries) == 0 {
		return 0
	}
	debugSim := a.isDebugSimulateEnabledLocked()
	cutoff := now.UTC().Add(-automateQuotaWindow)
	count := 0
	for _, ent := range entries {
		if !debugSim && isSimulatedOrderEntry(ent) {
			continue
		}
		if !isEffectiveOrderOutcome(ent.Outcome) {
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
	return count
}

func (a *App) countRecentAutomateOrdersLocked(listID int, now time.Time) int {
	return a.CountEffectiveOrdersLocked(listID, now)
}

func (a *App) countGlobalRecentAutomateOrdersLocked(mediaType string, now time.Time) int {
	if len(a.state.AutomateOrderHistory) == 0 {
		return 0
	}
	debugSim := a.isDebugSimulateEnabledLocked()
	cutoff := now.UTC().Add(-automateQuotaWindow)
	wantMovie := mediaType == "" || strings.EqualFold(mediaType, "movie")
	count := 0
	for _, entries := range a.state.AutomateOrderHistory {
		for _, ent := range entries {
			if !debugSim && isSimulatedOrderEntry(ent) {
				continue
			}
			if !isEffectiveOrderOutcome(ent.Outcome) {
				continue
			}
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

func (a *App) markOrderHistoryOutcomeLocked(listID, tmdbID int, cycleID, outcome string) {
	entries := a.state.AutomateOrderHistory[listID]
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].TMDBID == tmdbID && (cycleID == "" || entries[i].CycleID == "" || entries[i].CycleID == cycleID) {
			entries[i].Outcome = outcome
			a.state.AutomateOrderHistory[listID] = entries
			return
		}
	}
}

func (a *App) oldestRecentAutomateOrderLocked(listID int, now time.Time) (time.Time, bool) {
	entries := a.state.AutomateOrderHistory[listID]
	if len(entries) == 0 {
		return time.Time{}, false
	}
	debugSim := a.isDebugSimulateEnabledLocked()
	cutoff := now.UTC().Add(-automateQuotaWindow)
	var oldest time.Time
	found := false
	for _, ent := range entries {
		if !debugSim && isSimulatedOrderEntry(ent) {
			continue
		}
		if !isEffectiveOrderOutcome(ent.Outcome) {
			continue
		}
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
			if isAutomateOrderActiveStatus(ord.Status) || strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete) || strings.EqualFold(ord.Status, AutomateOrderStatusComplete) || strings.EqualFold(ord.Status, AutomateOrderStatusCompleteUnmatched) {
				if isAutomateOrderActiveStatus(ord.Status) || strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete) {
					kept = append(kept, ord)
					continue
				}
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
	case AutomateOrderStatusOrdered, AutomateOrderStatusSearching, AutomateOrderStatusDownloading, AutomateOrderStatusImporting, AutomateOrderStatusIndexing:
		return true
	default:
		return false
	}
}

func isAutomateOrderCompleteStatus(st string) bool {
	switch strings.ToLower(strings.TrimSpace(st)) {
	case AutomateOrderStatusComplete, AutomateOrderStatusCompleteUnmatched:
		return true
	default:
		return false
	}
}

func automateOrderBannerPriority(status string) int {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case AutomateOrderStatusDownloading:
		return 6
	case AutomateOrderStatusImporting:
		return 5
	case AutomateOrderStatusIndexing:
		return 4
	case AutomateOrderStatusSearching, AutomateOrderStatusOrdered:
		return 3
	case AutomateOrderStatusPendingDelete:
		return 2
	case AutomateOrderStatusComplete, AutomateOrderStatusCompleteUnmatched:
		return 1
	default:
		return 0
	}
}

func selectPriorityBannerOrder(orders []AutomateOrderRecord) *AutomateOrderRecord {
	if len(orders) == 0 {
		return nil
	}
	bestIdx := -1
	bestPrio := -1
	for i := range orders {
		ord := &orders[i]
		prio := automateOrderBannerPriority(ord.Status)
		if prio > bestPrio {
			bestPrio = prio
			bestIdx = i
			continue
		}
		if prio == bestPrio && bestIdx >= 0 {
			best := &orders[bestIdx]
			if prio == 6 { // downloading: pick highest progress_pct
				if ord.ProgressPct > best.ProgressPct {
					bestIdx = i
				}
			} else if prio == 2 { // pending_delete: pick soonest delete_eligible_at
				tA, okA := parseFlexTime(ord.DeleteEligibleAt)
				tB, okB := parseFlexTime(best.DeleteEligibleAt)
				if okA && (!okB || tA.Before(tB)) {
					bestIdx = i
				}
			} else { // prefer newer updated_at
				if ord.UpdatedAt > best.UpdatedAt {
					bestIdx = i
				}
			}
		}
	}
	if bestIdx < 0 {
		return nil
	}
	cp := orders[bestIdx]
	return &cp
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

func (a *App) setTMDBUnavailableCooldownLocked(tmdbID int, now time.Time, dur time.Duration) {
	if tmdbID <= 0 {
		return
	}
	if dur <= 0 {
		dur = 7 * 24 * time.Hour
	}
	if a.state.AutomateUnavailableCooldowns == nil {
		a.state.AutomateUnavailableCooldowns = make(map[int]string)
	}
	a.state.AutomateUnavailableCooldowns[tmdbID] = now.UTC().Add(dur).Format(time.RFC3339)
}

func (a *App) buildAutomateListRuntimeLocked(now time.Time) map[int]AutomateListRuntimeInfo {
	out := make(map[int]AutomateListRuntimeInfo)
	debugSim := a.isDebugSimulateEnabledLocked()
	cutoff := now.UTC().Add(-automateQuotaWindow)
	for _, r := range a.state.Rules {
		if r == nil || !r.AutomateEnabled {
			continue
		}
		dailyLimit := normalizeListDailyLimit(r.AutomateDailyLimit)
		used24h := a.CountEffectiveOrdersLocked(r.ListID, now)
		info := AutomateListRuntimeInfo{
			QuotaUsed24h:        used24h,
			DailyLimit:          dailyLimit,
			ExhaustedCandidates: a.state.AutomateListExhausted[r.ListID],
			IsCurrentPacerList:  a.state.AutomatePacer.CurrentListID == r.ListID,
			NextPacerAt:         a.state.AutomatePacer.NextListEligibleAt,
		}
		if oldest, ok := a.oldestRecentAutomateOrderLocked(r.ListID, now); ok {
			info.NextQuotaResetAt = oldest.Add(automateQuotaWindow).UTC().Format(time.RFC3339)
		}

		var listOrders []AutomateOrderRecord
		for _, ord := range a.state.AutomateOrders {
			if ord.ListID != r.ListID {
				continue
			}
			if !debugSim && isSimulatedOrderRecord(ord) {
				continue
			}
			ts, err := time.Parse(time.RFC3339, strings.TrimSpace(ord.OrderedAt))
			inWindow := err == nil && !ts.UTC().Before(cutoff)
			if isAutomateOrderActiveStatus(ord.Status) {
				info.ActiveCount++
			} else if strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete) {
				info.PendingDeleteCount++
				if inWindow {
					info.CompleteTodayCount++
				}
			} else if inWindow && (isAutomateOrderCompleteStatus(ord.Status) || strings.EqualFold(ord.Status, AutomateOrderStatusDeleted)) {
				info.CompleteTodayCount++
			}
			if inWindow && ord.ReplacedFromTMDBID > 0 {
				info.ReplacementsCount++
			}
			if inWindow || isAutomateOrderActiveStatus(ord.Status) || strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete) {
				listOrders = append(listOrders, ord)
			}
		}
		info.Orders = listOrders
		if best := selectPriorityBannerOrder(listOrders); best != nil {
			info.BannerStatus = best.Status
			info.BannerProgressPct = best.ProgressPct
			info.LatestStatusMessage = best.StatusDetail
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

func isSimulatedRunSummary(s AutomateRunSummary) bool {
	return s.Simulated || s.DryRun || strings.HasPrefix(strings.ToLower(strings.TrimSpace(s.Trigger)), "lab_")
}

func computeStatusTone(hasErr bool, warnings int, delivered int, ordered int, dryRun bool, notice string) string {
	if hasErr {
		return "error"
	}
	if warnings > 0 || (strings.TrimSpace(notice) != "" && ordered == 0 && !dryRun) {
		return "warning"
	}
	return "success"
}

func (a *App) recomputeAutomateRunSummaryStatsLocked(s *AutomateRunSummary) {
	if s == nil {
		return
	}
	if strings.TrimSpace(s.StartedAt) == "" {
		s.StartedAt = s.Timestamp
	}
	if strings.TrimSpace(s.EndedAt) == "" {
		s.EndedAt = s.Timestamp
	}
	if s.DryRun || strings.HasPrefix(strings.ToLower(strings.TrimSpace(s.Trigger)), "lab_") {
		s.Simulated = true
	}

	type orderStats struct {
		delivered    int
		deleted      int
		replacements int
		unmatched    int
		failed       int
		latestAt     string
	}
	byList := make(map[int]orderStats)
	if strings.TrimSpace(s.RunID) != "" {
		for _, ord := range a.state.AutomateOrders {
			if ord.CycleID != s.RunID {
				continue
			}
			st := byList[ord.ListID]
			switch strings.ToLower(strings.TrimSpace(ord.Status)) {
			case AutomateOrderStatusComplete:
				st.delivered++
			case AutomateOrderStatusCompleteUnmatched:
				st.delivered++
				st.unmatched++
			case AutomateOrderStatusDeleted:
				st.deleted++
			case AutomateOrderStatusFailed, AutomateOrderStatusUnavailable:
				st.failed++
			}
			if ord.ReplacedFromTMDBID > 0 {
				st.replacements++
			}
			refTime := ord.CompletedAt
			if strings.TrimSpace(refTime) == "" {
				refTime = ord.UpdatedAt
			}
			if refTime > st.latestAt {
				st.latestAt = refTime
			}
			byList[ord.ListID] = st
		}
	}

	totalDelivered := 0
	totalDeleted := 0
	totalRep := 0
	totalUnmatched := 0
	totalFailed := 0
	totalOrdered := 0
	totalSkipped := 0
	anyListErr := false

	for i := range s.ListResults {
		lr := &s.ListResults[i]
		if lr.TargetCount == 0 {
			lr.TargetCount = lr.OrderedCount
		}
		if strings.TrimSpace(lr.StartedAt) == "" {
			lr.StartedAt = s.StartedAt
		}
		if strings.TrimSpace(lr.EndedAt) == "" {
			lr.EndedAt = s.EndedAt
		}
		if st, ok := byList[lr.ListID]; ok {
			if st.delivered > lr.DeliveredCount {
				lr.DeliveredCount = st.delivered
			}
			if st.deleted > lr.DeletedCount {
				lr.DeletedCount = st.deleted
			}
			if st.replacements > lr.ReplacementsCount {
				lr.ReplacementsCount = st.replacements
			}
			if st.unmatched > lr.UnmatchedCount {
				lr.UnmatchedCount = st.unmatched
			}
			if st.failed > lr.FailedCount {
				lr.FailedCount = st.failed
			}
			if st.latestAt != "" && st.latestAt > lr.EndedAt {
				lr.EndedAt = st.latestAt
			}
		}
		lrHasErr := strings.TrimSpace(lr.Error) != ""
		if lrHasErr {
			anyListErr = true
		}
		lr.StatusTone = computeStatusTone(lrHasErr, lr.ReplacementsCount+lr.UnmatchedCount+lr.FailedCount, lr.DeliveredCount, lr.OrderedCount, s.DryRun, "")
		totalOrdered += lr.OrderedCount
		totalSkipped += lr.SkippedInSilo + lr.SkippedInArr + lr.SkippedQuota + lr.SkippedSonarr + lr.SkippedInvalid + lr.SkippedUnreleased
		totalDelivered += lr.DeliveredCount
		totalDeleted += lr.DeletedCount
		totalRep += lr.ReplacementsCount
		totalUnmatched += lr.UnmatchedCount
		totalFailed += lr.FailedCount
		if lr.EndedAt > s.EndedAt {
			s.EndedAt = lr.EndedAt
		}
	}

	if len(s.ListResults) > 0 {
		s.TotalOrdered = totalOrdered
		s.TotalSkipped = totalSkipped
	}
	if totalDelivered > s.DeliveredCount {
		s.DeliveredCount = totalDelivered
	}
	if totalDeleted > s.DeletedCount {
		s.DeletedCount = totalDeleted
	}
	if totalRep > s.ReplacementsCount {
		s.ReplacementsCount = totalRep
	}
	if totalUnmatched > s.UnmatchedCount {
		s.UnmatchedCount = totalUnmatched
	}
	if totalFailed > s.FailedCount {
		s.FailedCount = totalFailed
	}

	hasErr := strings.TrimSpace(s.Error) != "" || anyListErr || (s.FailedCount > 0 && s.DeliveredCount == 0 && s.TotalOrdered == 0)
	s.StatusTone = computeStatusTone(hasErr, s.ReplacementsCount+s.UnmatchedCount+s.FailedCount, s.DeliveredCount, s.TotalOrdered, s.DryRun, s.Notice)
}

func (a *App) recordAutomateRunSummaryLocked(s AutomateRunSummary, addToRecent bool) {
	a.recomputeAutomateRunSummaryStatsLocked(&s)
	a.state.LastAutomateRun = cloneAutomateRunSummary(&s)
	if !addToRecent {
		return
	}
	cp := *cloneAutomateRunSummary(&s)
	if strings.TrimSpace(cp.RunID) != "" {
		for i := range a.state.RecentAutomateRuns {
			if a.state.RecentAutomateRuns[i].RunID == cp.RunID {
				a.state.RecentAutomateRuns[i] = cp
				return
			}
		}
	}
	updated := make([]AutomateRunSummary, 0, len(a.state.RecentAutomateRuns)+1)
	updated = append(updated, cp)
	updated = append(updated, a.state.RecentAutomateRuns...)
	if len(updated) > MaxRecentAutomateRuns {
		updated = updated[:MaxRecentAutomateRuns]
	}
	a.state.RecentAutomateRuns = updated
}

func (a *App) refreshRecentAutomateRunStatsLocked(now time.Time) {
	if a.state.LastAutomateRun != nil {
		a.recomputeAutomateRunSummaryStatsLocked(a.state.LastAutomateRun)
	}
	for i := range a.state.RecentAutomateRuns {
		a.recomputeAutomateRunSummaryStatsLocked(&a.state.RecentAutomateRuns[i])
	}
	_ = now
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
	lookup, err := a.buildSiloMovieCatalogLookup(ctx, trace)
	if err != nil {
		return nil, err
	}
	out := make(map[int]bool, len(lookup.ByTMDB))
	for id := range lookup.ByTMDB {
		out[id] = true
	}
	return out, nil
}

func findMovieInSiloLookup(lookup siloMovieCatalogLookup, tmdbID int, imdbID, title string, year int) (siloCatalogItem, bool) {
	if tmdbID > 0 {
		if cid, ok := lookup.ByTMDB[tmdbID]; ok {
			return siloCatalogItem{ContentID: cid, TMDBID: strconv.Itoa(tmdbID)}, true
		}
	}
	if key := strings.ToLower(strings.TrimSpace(imdbID)); key != "" {
		if cid, ok := lookup.ByIMDB[key]; ok {
			return siloCatalogItem{ContentID: cid, IMDBID: key}, true
		}
	}
	if tk := catalogTitleYearKey(title, year); tk != "" {
		if ci, ok := lookup.ByTitleYear[tk]; ok {
			return ci, true
		}
	}
	return siloCatalogItem{}, false
}

type radarrDiskSpaceRecord struct {
	Path       string `json:"path"`
	Label      string `json:"label"`
	FreeSpace  int64  `json:"freeSpace"`
	TotalSpace int64  `json:"totalSpace"`
}

func (a *App) checkRadarrDiskSpace(ctx context.Context, trace *RunTrace, cfg ArrServerConfig, rootFolder string, minFreeGB int) (bool, int64, string, error) {
	if minFreeGB <= 0 {
		return true, 0, "", nil
	}
	raw, err := a.arrRequestJSON(ctx, trace, http.MethodGet, "Radarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/diskspace", nil, nil)
	if err != nil {
		return true, 0, "", err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return true, 0, "", nil
	}
	var entries []radarrDiskSpaceRecord
	if err := json.Unmarshal(trimmed, &entries); err != nil {
		return true, 0, "", err
	}
	if len(entries) == 0 {
		return true, 0, "", nil
	}
	normTarget := strings.TrimRight(strings.TrimSpace(rootFolder), "/")
	bestIdx := -1
	bestLen := -1
	for i, ent := range entries {
		p := strings.TrimRight(strings.TrimSpace(ent.Path), "/")
		if p == "" {
			continue
		}
		if normTarget != "" && (normTarget == p || strings.HasPrefix(normTarget, p+"/")) {
			if len(p) > bestLen {
				bestLen = len(p)
				bestIdx = i
			}
		}
	}
	if bestIdx < 0 {
		bestIdx = 0
	}
	chosen := entries[bestIdx]
	minBytes := int64(minFreeGB) * 1024 * 1024 * 1024
	if chosen.FreeSpace < minBytes {
		return false, chosen.FreeSpace, chosen.Path, nil
	}
	return true, chosen.FreeSpace, chosen.Path, nil
}

func matchesAutomateEntryFilters(rule *ListSyncRule, entry mdblistEntry, resolvedYear int) (bool, string) {
	if rule == nil {
		return true, ""
	}
	if rule.AutomateMinVotes > 0 {
		votes := entryPopularityVotes(entry)
		if votes < int64(rule.AutomateMinVotes) {
			return false, fmt.Sprintf("votes %d < min %d", votes, rule.AutomateMinVotes)
		}
	}
	if rule.AutomateMinIMDb > 0 {
		imdbVal, ok := entryRatingValue(entry, "imdb")
		if !ok || imdbVal < rule.AutomateMinIMDb {
			return false, fmt.Sprintf("IMDb %.1f < min %.1f", imdbVal, rule.AutomateMinIMDb)
		}
	}
	y := resolvedYear
	if y <= 0 {
		y = entry.ReleaseYear
	}
	if y > 0 {
		if rule.AutomateYearMin > 0 && y < rule.AutomateYearMin {
			return false, fmt.Sprintf("year %d < min %d", y, rule.AutomateYearMin)
		}
		if rule.AutomateYearMax > 0 && y > rule.AutomateYearMax {
			return false, fmt.Sprintf("year %d > max %d", y, rule.AutomateYearMax)
		}
	}
	return true, ""
}

func resolveAutomateRuleTitle(rule *ListSyncRule, listMetaMap map[int]MDBListMeta) (string, MDBListMeta, bool) {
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
	return title, meta, hasMeta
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
	cycleID string,
	attempt int,
	replacedFromTMDBID int,
	rule *ListSyncRule,
	listName string,
	entry mdblistEntry,
	effProfileID int,
	effRootFolder string,
	radarrCfg ArrServerConfig,
	siloLookup siloMovieCatalogLookup,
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
	if _, inSilo := findMovieInSiloLookup(siloLookup, tmdbID, entry.IDs.IMDB, entry.Title, entry.ReleaseYear); inSilo {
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
	if okFilter, filterReason := matchesAutomateEntryFilters(rule, entry, entry.ReleaseYear); !okFilter {
		res.SkippedInvalid++
		trace.Skip("Skipped movie by Automate filter", fmt.Sprintf("list=#%d tmdb=%d (%s): %s", rule.ListID, tmdbID, strings.TrimSpace(entry.Title), filterReason), map[string]any{
			"list_id": rule.ListID,
			"tmdb_id": tmdbID,
			"reason":  filterReason,
		})
		return false, false
	}
	a.mu.RLock()
	onCooldown := a.isTMDBOnUnavailableCooldownLocked(tmdbID, now)
	a.mu.RUnlock()
	if onCooldown {
		res.SkippedInvalid++
		trace.Skip("Skipped movie on unavailable cooldown", fmt.Sprintf("list=#%d tmdb=%d (%s)", rule.ListID, tmdbID, strings.TrimSpace(entry.Title)), map[string]any{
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

	if okFilter, filterReason := matchesAutomateEntryFilters(rule, entry, canonYear); !okFilter {
		res.SkippedInvalid++
		trace.Skip("Skipped movie by Automate year/rating filter", fmt.Sprintf("list=#%d tmdb=%d (%s): %s", rule.ListID, tmdbID, canonTitle, filterReason), map[string]any{
			"list_id": rule.ListID,
			"tmdb_id": tmdbID,
			"reason":  filterReason,
		})
		return false, false
	}
	if _, inSiloCanon := findMovieInSiloLookup(siloLookup, tmdbID, entry.IDs.IMDB, canonTitle, canonYear); inSiloCanon {
		res.SkippedInSilo++
		return false, false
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
		a.mu.Lock()
		a.appendAutomateHistoryLocked(now, "ordered", rule.ListID, listName, canonTitle, canonYear, tmdbID, fmt.Sprintf("Dry-run simulated order (%s)", NormalizeAutomateGetMode(rule.AutomateGetMode)), true)
		_ = a.saveStateLocked()
		a.mu.Unlock()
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

	if attempt < 1 {
		attempt = 1
	}
	nowStr := now.UTC().Format(time.RFC3339)
	a.mu.Lock()
	a.recordAutomateOrderLocked(rule.ListID, AutomateOrderEntry{
		TMDBID:    tmdbID,
		MediaType: "movie",
		Title:     canonTitle,
		Year:      canonYear,
		OrderedAt: nowStr,
		CycleID:   cycleID,
		Outcome:   AutomateOrderStatusSearching,
	}, now)
	a.recordAutomateOrderLifecycleLocked(AutomateOrderRecord{
		ListID:              rule.ListID,
		AutomateID:          rule.AutomateID,
		CycleID:             cycleID,
		Attempt:             attempt,
		ReplacedFromTMDBID:  replacedFromTMDBID,
		Title:               canonTitle,
		Year:                canonYear,
		TMDBID:              tmdbID,
		IMDBID:              strings.TrimSpace(entry.IDs.IMDB),
		RadarrMovieID:       created.ID,
		Status:              AutomateOrderStatusSearching,
		StatusDetail:        fmt.Sprintf("Searching indexers for %s...", formatMovieTitleYear(canonTitle, canonYear)),
		ProgressPct:         0,
		OrderedAt:           nowStr,
		LastQueueProgressAt: nowStr,
		UpdatedAt:           nowStr,
	}, now)
	detailMsg := fmt.Sprintf("Ordered via %s", NormalizeAutomateGetMode(rule.AutomateGetMode))
	kindMsg := "ordered"
	if replacedFromTMDBID > 0 {
		kindMsg = "replaced"
		detailMsg = fmt.Sprintf("Replacement order (replaced tmdb=%d)", replacedFromTMDBID)
	}
	a.appendAutomateHistoryLocked(now, kindMsg, rule.ListID, listName, canonTitle, canonYear, tmdbID, detailMsg, false)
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

// PreviewAutomateCandidates returns up to 5 next eligible movie candidates for listID without executing orders.
func (a *App) PreviewAutomateCandidates(ctx context.Context, listID int, override *ListSyncRule) ([]AutomateCandidatePreview, error) {
	a.mu.RLock()
	baseRule := a.state.Rules[listID]
	var ruleCopy ListSyncRule
	if baseRule != nil {
		ruleCopy = *baseRule
	} else {
		ruleCopy = ListSyncRule{ListID: listID}
	}
	if override != nil {
		if strings.TrimSpace(override.AutomateGetMode) != "" {
			ruleCopy.AutomateGetMode = override.AutomateGetMode
		}
		if strings.TrimSpace(override.AutomateMedia) != "" {
			ruleCopy.AutomateMedia = override.AutomateMedia
		}
		if override.AutomateMinVotes >= 0 {
			ruleCopy.AutomateMinVotes = override.AutomateMinVotes
		}
		if override.AutomateMinIMDb >= 0 {
			ruleCopy.AutomateMinIMDb = override.AutomateMinIMDb
		}
		if override.AutomateYearMin >= 0 {
			ruleCopy.AutomateYearMin = override.AutomateYearMin
		}
		if override.AutomateYearMax >= 0 {
			ruleCopy.AutomateYearMax = override.AutomateYearMax
		}
	}
	listMetaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		listMetaMap[cl.ID] = cl
	}
	radarrCfg := a.state.Radarr
	now := a.nowUTCLocked()
	a.mu.RUnlock()

	_, meta, hasMeta := resolveAutomateRuleTitle(&ruleCopy, listMetaMap)
	effMedia := NormalizeAutomateMedia(ruleCopy.AutomateMedia, DefaultAutomateMediaForMeta(meta, hasMeta))
	sortOrder := resolveAutomateSortOrder(&ruleCopy)

	trace := a.StartRunTrace("AUTOMATE", "preview_candidates", false)
	items, _, err := a.fetchMDBListItemsForMetaSorted(ctx, meta, ruleCopy.MaxItems, sortOrder, "automate_preview")
	if err != nil {
		trace.Finish("Candidate preview failed fetching MDBList items", err)
		return nil, err
	}

	siloLookup, siloErr := a.buildSiloMovieCatalogLookup(ctx, trace)
	if siloErr != nil {
		siloLookup = siloMovieCatalogLookup{
			ByTMDB:      map[int]string{},
			ByIMDB:      map[string]string{},
			ByTitleYear: map[string]siloCatalogItem{},
		}
	}
	radarrByTMDB := map[int]radarrMovieRecord{}
	if radarrCfg.Enabled && NormalizeArrURL(radarrCfg.URL) != "" && strings.TrimSpace(radarrCfg.APIKey) != "" {
		if rIdx, rErr := a.fetchRadarrMovieIndex(ctx, trace, radarrCfg); rErr == nil {
			radarrByTMDB = rIdx
		}
	}

	out := make([]AutomateCandidatePreview, 0, 5)
	seen := make(map[int]bool)
	radarrLookups := 0
	for _, entry := range items {
		if len(out) >= 5 {
			break
		}
		mt := strings.ToLower(strings.TrimSpace(entry.MediaType))
		if mt != "movie" || effMedia == AutomateMediaShows {
			continue
		}
		tmdbID := extractEntryTMDBID(entry)
		if tmdbID <= 0 || seen[tmdbID] {
			continue
		}
		seen[tmdbID] = true
		if _, inSilo := findMovieInSiloLookup(siloLookup, tmdbID, entry.IDs.IMDB, entry.Title, entry.ReleaseYear); inSilo {
			continue
		}
		if _, inRadarr := radarrByTMDB[tmdbID]; inRadarr {
			continue
		}
		if okFilter, _ := matchesAutomateEntryFilters(&ruleCopy, entry, entry.ReleaseYear); !okFilter {
			continue
		}
		a.mu.RLock()
		onCooldown := a.isTMDBOnUnavailableCooldownLocked(tmdbID, now)
		a.mu.RUnlock()
		if onCooldown {
			continue
		}

		canonTitle := strings.TrimSpace(entry.Title)
		canonYear := entry.ReleaseYear
		if radarrCfg.Enabled && NormalizeArrURL(radarrCfg.URL) != "" && strings.TrimSpace(radarrCfg.APIKey) != "" && radarrLookups < 15 {
			radarrLookups++
			if lookup, lErr := a.lookupRadarrMovieByTMDB(ctx, trace, radarrCfg, tmdbID); lErr == nil && lookup != nil {
				if !isRadarrLookupReleased(lookup, entry, now) {
					continue
				}
				if strings.TrimSpace(lookup.Title) != "" {
					canonTitle = strings.TrimSpace(lookup.Title)
				}
				if lookup.Year > 0 {
					canonYear = lookup.Year
				}
			}
		}
		if okFilter, _ := matchesAutomateEntryFilters(&ruleCopy, entry, canonYear); !okFilter {
			continue
		}
		imdbVal, _ := entryRatingValue(entry, "imdb")
		out = append(out, AutomateCandidatePreview{
			TMDBID:      tmdbID,
			IMDBID:      strings.TrimSpace(entry.IDs.IMDB),
			Title:       canonTitle,
			Year:        canonYear,
			MediaType:   "movie",
			IMDbRating:  imdbVal,
			Votes:       entryPopularityVotes(entry),
			ReleaseDate: strings.TrimSpace(entry.ReleaseDate),
		})
	}
	trace.Finish(fmt.Sprintf("Previewed %d Automate candidates for list #%d", len(out), listID), nil)
	return out, nil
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

// executeAutomateListPass evaluates and orders movies (and gated Sonarr shows) for one list.
func (a *App) executeAutomateListPass(
	ctx context.Context,
	trace *RunTrace,
	now time.Time,
	trig string,
	cycleID string,
	rule *ListSyncRule,
	listMetaMap map[int]MDBListMeta,
	radarrCfg ArrServerConfig,
	sonarrCfg ArrServerConfig,
	siloLookup siloMovieCatalogLookup,
	radarrByTMDB map[int]radarrMovieRecord,
	sonarrByTVDB map[int]sonarrSeriesRecord,
	orderedThisCycle map[int]bool,
	radarrTagID *int,
	sonarrTagID *int,
	dryRun bool,
	disableGlobalQuota bool,
	globalMovieLimit int,
	minFreeDiskGB int,
	dryRunGlobalOrdered int,
	maxOrderOverride int,
	attempt int,
	replacedFromTMDBID int,
) AutomateListRunResult {
	title, meta, hasMeta := resolveAutomateRuleTitle(rule, listMetaMap)
	dailyLimit := normalizeListDailyLimit(rule.AutomateDailyLimit)
	effMedia := NormalizeAutomateMedia(rule.AutomateMedia, DefaultAutomateMediaForMeta(meta, hasMeta))
	getMode := NormalizeAutomateGetMode(rule.AutomateGetMode)
	sortOrder := resolveAutomateSortOrder(rule)

	a.mu.Lock()
	a.pruneAutomateOrderHistoryLocked(now)
	a.pruneAutomateLifecycleLocked(now)
	used24h := a.CountEffectiveOrdersLocked(rule.ListID, now)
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
	if maxOrderOverride > 0 && maxOrderOverride < effectiveRemaining {
		effectiveRemaining = maxOrderOverride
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
		return res
	}

	trace.DebugVar("automate_list_eval", map[string]any{
		"automate_id":          rule.AutomateID,
		"list_id":              rule.ListID,
		"list_name":            title,
		"priority":             normalizeAutomatePriority(rule.AutomatePriority),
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
		skipCode := "list_quota"
		reason := fmt.Sprintf("list quota reached (%d/%d)", used24h, dailyLimit)
		if !disableGlobalQuota && globalRemaining <= 0 && listRemaining > 0 {
			skipCode = "global_quota"
			reason = fmt.Sprintf("global daily movie quota reached (%d/%d)", globalUsed24h, globalMovieLimit)
		}
		res.SkipReason = skipCode
		res.SkipDetail = reason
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
		return res
	}

	if minFreeDiskGB > 0 && !dryRun {
		diskOK, freeBytes, matchedPath, diskErr := a.checkRadarrDiskSpace(ctx, trace, radarrCfg, effRootFolder, minFreeDiskGB)
		if diskErr != nil {
			trace.Warn("Radarr disk space check failed cleanly; continuing", diskErr.Error())
		} else if !diskOK {
			freeGB := freeBytes / (1024 * 1024 * 1024)
			msg := fmt.Sprintf("Skipped ordering for %s: free disk space (%d GB on %s) is below %d GB guard", title, freeGB, matchedPath, minFreeDiskGB)
			res.Error = msg
			trace.Warn(msg, fmt.Sprintf("list=#%d min_free_disk_gb=%d", rule.ListID, minFreeDiskGB))
			a.mu.Lock()
			a.appendAutomateHistoryLocked(now, "blocked", rule.ListID, title, "", 0, 0, msg, false)
			_ = a.saveStateLocked()
			a.mu.Unlock()
			return res
		}
	}

	items, _, fetchErr := a.fetchMDBListItemsForMetaSorted(ctx, meta, rule.MaxItems, sortOrder, trig)
	if fetchErr != nil {
		res.Error = fetchErr.Error()
		trace.Error(fmt.Sprintf("Failed fetching MDBList items for Automate #%d (%s)", rule.AutomateID, title), fetchErr.Error())
		return res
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
			if _, sErr := a.processAutomateSeriesCandidate(ctx, trace, dryRun, now, rule, entry, sonarrCfg, sonarrByTVDB, sonarrTagID); sErr != nil {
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
			cycleID,
			attempt,
			replacedFromTMDBID,
			rule,
			title,
			entry,
			effProfileID,
			effRootFolder,
			radarrCfg,
			siloLookup,
			radarrByTMDB,
			orderedThisCycle,
			radarrTagID,
			&res,
			effectiveRemaining,
		)
		if abortList || res.OrderedCount >= effectiveRemaining {
			break
		}
	}

	if !dryRun {
		a.mu.Lock()
		if a.state.AutomateListExhausted == nil {
			a.state.AutomateListExhausted = make(map[int]bool)
		}
		if maxOrderOverride == 0 {
			if res.Error == "" && res.OrderedCount < effectiveRemaining {
				a.state.AutomateListExhausted[rule.ListID] = true
			} else {
				a.state.AutomateListExhausted[rule.ListID] = false
			}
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
	return res
}

// RunAutomateCycle executes the full Automate candidate evaluation and ordering pipeline.
// Movies (Radarr) are active (respecting AutomateDryRun) and Sonarr series execution is gated off.
func (a *App) RunAutomateCycle(ctx context.Context, trigger string) (AutomateRunSummary, error) {
	now := a.nowUTC()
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

	if !dryRun && !strings.HasPrefix(trig, "lab_") && a.isInQuietHours(now) {
		a.mu.RLock()
		_, untilISO := a.getQuietHoursStatusLocked(now)
		tzLoc := resolveDateTimeLocation(a.effectiveTimezoneLocked())
		a.mu.RUnlock()
		untilStr := ""
		if untilT, ok := parseFlexTime(untilISO); ok {
			untilStr = untilT.In(tzLoc).Format("15:04")
		}
		notice := "Quiet Hours active — ordering paused"
		if untilStr != "" {
			notice = fmt.Sprintf("Quiet Hours active until %s — ordering paused", untilStr)
		}
		summary := AutomateRunSummary{
			Timestamp:    now.Format(time.RFC3339),
			Trigger:      trig,
			Mode:         modeLabel,
			DryRun:       dryRun,
			SonarrPaused: !automateSonarrExecutionEnabled,
			Notice:       notice,
		}
		a.writeLog("INFO", "AUTOMATE", "Automate ordering paused during Quiet Hours", "trigger="+trig)
		return summary, nil
	}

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
	automateCfg := normalizeAutomateGlobalConfig(a.state.AutomateConfig)
	a.mu.RUnlock()

	globalMovieLimit := normalizeGlobalDailyLimit(radarrCfg.GlobalDailyMovieLimit)
	minFreeDiskGB := DefaultMinFreeDiskGB
	if automateCfg.MinFreeDiskGB != nil {
		minFreeDiskGB = *automateCfg.MinFreeDiskGB
	}

	sort.Slice(activeConfigured, func(i, j int) bool {
		pi := normalizeAutomatePriority(activeConfigured[i].AutomatePriority)
		pj := normalizeAutomatePriority(activeConfigured[j].AutomatePriority)
		if pi != pj {
			return pi > pj
		}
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
		StartedAt:    now.Format(time.RFC3339),
		EndedAt:      now.Format(time.RFC3339),
		Trigger:      trig,
		Mode:         modeLabel,
		DryRun:       dryRun,
		Simulated:    dryRun || strings.HasPrefix(strings.ToLower(trig), "lab_"),
		SonarrPaused: !automateSonarrExecutionEnabled,
	}

	saveSummary := func(s AutomateRunSummary, addToRecent bool) {
		s.EndedAt = a.nowUTC().Format(time.RFC3339)
		a.mu.Lock()
		a.recordAutomateRunSummaryLocked(s, addToRecent)
		a.cacheEpoch++
		_ = a.saveStateLocked()
		a.mu.Unlock()
	}

	if len(activeConfigured) == 0 {
		trace.Step("No active configured Automate rules to process", "")
		saveSummary(summary, false)
		trace.Finish("Automate cycle completed (0 active rules)", nil)
		return summary, nil
	}

	if !radarrCfg.Enabled || NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" {
		err := fmt.Errorf("Radarr must be enabled with a valid URL and API key in Automate → Config")
		summary.Error = err.Error()
		trace.Error("Radarr is not enabled or configured", err.Error())
		saveSummary(summary, true)
		trace.Finish("Automate cycle aborted: Radarr not configured", err)
		return summary, err
	}

	siloLookup, siloErr := a.buildSiloMovieCatalogLookup(ctx, trace)
	if siloErr != nil {
		summary.Error = siloErr.Error()
		trace.Error("Failed indexing Silo catalog for Automate duplicate protection", siloErr.Error())
		saveSummary(summary, true)
		trace.Finish("Automate cycle aborted: Silo catalog error", siloErr)
		return summary, siloErr
	}
	trace.DebugVar("automate_silo_movies_indexed", len(siloLookup.ByTMDB), "movies already present in Silo catalog")

	radarrByTMDB, radErr := a.fetchRadarrMovieIndex(ctx, trace, radarrCfg)
	if radErr != nil {
		summary.Error = radErr.Error()
		trace.Error("Failed indexing Radarr movie library", radErr.Error())
		saveSummary(summary, true)
		trace.Finish("Automate cycle aborted: Radarr library error", radErr)
		return summary, radErr
	}
	trace.DebugVar("automate_radarr_movies_indexed", len(radarrByTMDB), "movies indexed from Radarr (monitored + unmonitored)")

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
		if !dryRun {
			a.mu.Lock()
			if !strings.HasPrefix(trig, "lab_") {
				a.purgeSimulatedAutomateDataLocked(map[int]bool{rule.ListID: true}, false)
			}
			if a.state.AutomatePacer.ActiveCycleReplacements == nil {
				a.state.AutomatePacer.ActiveCycleReplacements = make(map[string]int)
			}
			a.state.AutomatePacer.ActiveCycleReplacements[strconv.Itoa(rule.ListID)] = 0
			a.mu.Unlock()
		}
		listStartedAt := a.nowUTC()
		res := a.executeAutomateListPass(
			ctx, trace, now, trig, summary.RunID,
			rule, listMetaMap, radarrCfg, sonarrCfg,
			siloLookup, radarrByTMDB, sonarrByTVDB,
			orderedMoviesThisCycle, &radarrTagID, &sonarrTagID,
			dryRun, disableGlobalQuota, globalMovieLimit, minFreeDiskGB,
			dryRunGlobalOrdered, 0, 1, 0,
		)
		res.StartedAt = listStartedAt.UTC().Format(time.RFC3339)
		res.EndedAt = a.nowUTC().UTC().Format(time.RFC3339)
		res.TargetCount = res.OrderedCount
		if dryRun {
			dryRunGlobalOrdered += res.OrderedCount
		}
		listSkipped := res.SkippedInSilo + res.SkippedInArr + res.SkippedQuota + res.SkippedSonarr + res.SkippedInvalid + res.SkippedUnreleased
		summary.TotalOrdered += res.OrderedCount
		summary.TotalSkipped += listSkipped
		summary.ListResults = append(summary.ListResults, res)
	}

	if summary.TotalOrdered == 0 && len(summary.ListResults) > 0 {
		summary.Notice = summarizeZeroOrderedReason(summary.ListResults)
	}

	saveSummary(summary, true)
	trace.Finish(
		fmt.Sprintf("Automate cycle completed (%s): %d movie(s) across %d list(s), %d skipped", modeLabel, summary.TotalOrdered, len(summary.ListResults), summary.TotalSkipped),
		nil,
	)
	return summary, nil
}

func summarizeZeroOrderedReason(results []AutomateListRunResult) string {
	var hasGlobal, hasListQuota bool
	var quotaDetail, errDetail string
	for _, lr := range results {
		switch lr.SkipReason {
		case "global_quota":
			hasGlobal = true
			if quotaDetail == "" {
				quotaDetail = lr.SkipDetail
			}
		case "list_quota":
			hasListQuota = true
			if quotaDetail == "" {
				quotaDetail = lr.SkipDetail
			}
		}
		if errDetail == "" && strings.TrimSpace(lr.Error) != "" {
			errDetail = strings.TrimSpace(lr.Error)
		}
	}
	if hasGlobal && !hasListQuota {
		return fmt.Sprintf("0 orders placed: %s", quotaDetail)
	}
	if hasListQuota && !hasGlobal {
		if len(results) == 1 && quotaDetail != "" {
			return fmt.Sprintf("0 orders placed: %s", quotaDetail)
		}
		return "0 orders placed: all active lists have reached their 24h daily quota"
	}
	if hasGlobal && hasListQuota {
		return "0 orders placed: 24h global/list quotas reached"
	}
	if errDetail != "" {
		return fmt.Sprintf("0 orders placed: %s", errDetail)
	}
	return "0 orders placed: no eligible candidates (already in Silo/Radarr, unreleased, or on cooldown)"
}

// runAutomateSingleList executes an Automate pass for a single list (used by Track 2 Smart Pacer and Fill-Up engine).
func (a *App) runAutomateSingleList(ctx context.Context, listID int, trigger string, cycleID string, maxOrderOverride int, attempt int, replacedFromTMDBID int) (AutomateListRunResult, error) {
	now := a.nowUTC()
	dryRun := a.isAutomateDryRun()
	disableGlobalQuota := a.isDisableGlobalQuota()

	a.automateRunMu.Lock()
	defer a.automateRunMu.Unlock()

	if !dryRun && !strings.HasPrefix(trigger, "lab_") && a.isInQuietHours(now) {
		return AutomateListRunResult{ListID: listID, SkipReason: "quiet_hours", SkipDetail: "Quiet Hours active"}, nil
	}

	if !dryRun && !strings.HasPrefix(trigger, "lab_") {
		a.mu.Lock()
		a.purgeSimulatedAutomateDataLocked(map[int]bool{listID: true}, false)
		a.mu.Unlock()
	}

	a.mu.RLock()
	rulePtr := a.state.Rules[listID]
	if rulePtr == nil || !rulePtr.AutomateEnabled || !rulePtr.AutomateConfigured {
		a.mu.RUnlock()
		return AutomateListRunResult{ListID: listID}, fmt.Errorf("list #%d is not Automate-enabled and configured", listID)
	}
	ruleCopy := *rulePtr
	listMetaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		listMetaMap[cl.ID] = cl
	}
	radarrCfg := a.state.Radarr
	sonarrCfg := a.state.Sonarr
	automateCfg := normalizeAutomateGlobalConfig(a.state.AutomateConfig)
	a.mu.RUnlock()

	if !radarrCfg.Enabled || NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" {
		return AutomateListRunResult{ListID: listID}, fmt.Errorf("Radarr is not enabled or configured")
	}

	trace := a.StartRunTrace("AUTOMATE", trigger, dryRun)
	if strings.TrimSpace(cycleID) == "" {
		cycleID = trace.RunID()
	}

	siloLookup, siloErr := a.buildSiloMovieCatalogLookup(ctx, trace)
	if siloErr != nil {
		trace.Finish("Automate single-list failed indexing Silo catalog", siloErr)
		return AutomateListRunResult{ListID: listID, Error: siloErr.Error()}, siloErr
	}
	radarrByTMDB, radErr := a.fetchRadarrMovieIndex(ctx, trace, radarrCfg)
	if radErr != nil {
		trace.Finish("Automate single-list failed indexing Radarr library", radErr)
		return AutomateListRunResult{ListID: listID, Error: radErr.Error()}, radErr
	}
	var sonarrByTVDB map[int]sonarrSeriesRecord
	if automateSonarrExecutionEnabled && sonarrCfg.Enabled && NormalizeArrURL(sonarrCfg.URL) != "" && strings.TrimSpace(sonarrCfg.APIKey) != "" {
		if sIdx, sErr := a.fetchSonarrSeriesIndex(ctx, trace, sonarrCfg); sErr == nil {
			sonarrByTVDB = sIdx
		}
	}

	globalMovieLimit := normalizeGlobalDailyLimit(radarrCfg.GlobalDailyMovieLimit)
	minFreeDiskGB := DefaultMinFreeDiskGB
	if automateCfg.MinFreeDiskGB != nil {
		minFreeDiskGB = *automateCfg.MinFreeDiskGB
	}
	orderedMoviesThisCycle := make(map[int]bool)
	radarrTagID := 0
	sonarrTagID := 0

	res := a.executeAutomateListPass(
		ctx, trace, now, trigger, cycleID,
		&ruleCopy, listMetaMap, radarrCfg, sonarrCfg,
		siloLookup, radarrByTMDB, sonarrByTVDB,
		orderedMoviesThisCycle, &radarrTagID, &sonarrTagID,
		dryRun, disableGlobalQuota, globalMovieLimit, minFreeDiskGB,
		0, maxOrderOverride, attempt, replacedFromTMDBID,
	)
	endedAt := a.nowUTC()
	res.StartedAt = now.UTC().Format(time.RFC3339)
	res.EndedAt = endedAt.UTC().Format(time.RFC3339)
	res.TargetCount = res.OrderedCount

	a.mu.Lock()
	modeLabel := "LIVE"
	if dryRun {
		modeLabel = "DRY RUN"
	}
	isSimRun := dryRun || strings.HasPrefix(strings.ToLower(strings.TrimSpace(trigger)), "lab_")
	if trigger == "fillup" && a.state.LastAutomateRun != nil && a.state.LastAutomateRun.RunID == cycleID {
		s := cloneAutomateRunSummary(a.state.LastAutomateRun)
		s.Timestamp = endedAt.Format(time.RFC3339)
		s.EndedAt = endedAt.Format(time.RFC3339)
		s.Trigger = trigger
		s.Mode = modeLabel
		s.DryRun = dryRun
		s.Simulated = isSimRun
		replacedIdx := -1
		for i := range s.ListResults {
			if s.ListResults[i].ListID == listID {
				replacedIdx = i
				break
			}
		}
		if replacedIdx >= 0 {
			s.ListResults[replacedIdx] = res
		} else {
			s.ListResults = append(s.ListResults, res)
		}
		a.recordAutomateRunSummaryLocked(*s, true)
	} else {
		runSum := AutomateRunSummary{
			RunID:        cycleID,
			Timestamp:    endedAt.Format(time.RFC3339),
			StartedAt:    now.UTC().Format(time.RFC3339),
			EndedAt:      endedAt.UTC().Format(time.RFC3339),
			Trigger:      trigger,
			Mode:         modeLabel,
			DryRun:       dryRun,
			Simulated:    isSimRun,
			SonarrPaused: !automateSonarrExecutionEnabled,
			ListResults:  []AutomateListRunResult{res},
		}
		a.recordAutomateRunSummaryLocked(runSum, true)
	}
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()

	trace.Finish(fmt.Sprintf("Automate single-list pass (%s) completed for #%d: ordered=%d", trigger, listID, res.OrderedCount), nil)
	return res, nil
}

// triggerAutomateFillUp immediately searches and orders a replacement title when an active order
// becomes unavailable or fails, up to min(dailyTarget, MaxAutomateReplacementsPerCycle) per cycle.
func (a *App) triggerAutomateFillUp(ctx context.Context, listID int, cycleID string, failedTMDBID int) {
	now := a.nowUTC()
	if a.isAutomateDryRun() || a.isInQuietHours(now) {
		return
	}
	a.mu.Lock()
	rule := a.state.Rules[listID]
	if rule == nil || !rule.AutomateEnabled || !rule.AutomateConfigured {
		a.mu.Unlock()
		return
	}
	dailyLimit := normalizeListDailyLimit(rule.AutomateDailyLimit)
	maxRep := dailyLimit
	if maxRep > MaxAutomateReplacementsPerCycle {
		maxRep = MaxAutomateReplacementsPerCycle
	}
	if a.state.AutomatePacer.ActiveCycleReplacements == nil {
		a.state.AutomatePacer.ActiveCycleReplacements = make(map[string]int)
	}
	repKey := strconv.Itoa(listID)
	usedRep := a.state.AutomatePacer.ActiveCycleReplacements[repKey]
	if usedRep >= maxRep {
		a.mu.Unlock()
		a.writeLog("WARN", "AUTOMATE", fmt.Sprintf("Replacement fill-up cap reached for list #%d (%d/%d)", listID, usedRep, maxRep), "")
		return
	}
	if a.CountEffectiveOrdersLocked(listID, now) >= dailyLimit {
		a.mu.Unlock()
		return
	}
	a.state.AutomatePacer.ActiveCycleReplacements[repKey] = usedRep + 1
	_ = a.saveStateLocked()
	a.mu.Unlock()

	_, _ = a.runAutomateSingleList(ctx, listID, "fillup", cycleID, 1, usedRep+2, failedTMDBID)
}

// --- Lightweight Active-Order Lifecycle Monitor & Beta Tagged Cleanup ---

func (a *App) hasActiveAutomateOrdersLocked() bool {
	debugSim := a.isDebugSimulateEnabledLocked()
	for _, ord := range a.state.AutomateOrders {
		if !debugSim && isSimulatedOrderRecord(ord) {
			continue
		}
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
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				_ = a.pollActiveAutomateOrders(ctx, a.nowUTC())
				cancel()
				if !a.hasActiveAutomateOrders() {
					break activeLoop
				}
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				_ = a.pollActiveAutomateOrders(ctx, a.nowUTC())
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

func commandTargetsRadarrMovie(cmd radarrCommandRecord, radarrMovieID int) bool {
	if cmd.Body.MovieID == radarrMovieID {
		return true
	}
	for _, id := range cmd.Body.MovieIDs {
		if id == radarrMovieID {
			return true
		}
	}
	return false
}

func radarrSearchCommandState(cmds []radarrCommandRecord, radarrMovieID int) (active bool, completed bool) {
	if radarrMovieID <= 0 {
		return false, false
	}
	for _, cmd := range cmds {
		name := strings.TrimSpace(cmd.Name)
		if name != "" && !strings.EqualFold(name, "MoviesSearch") {
			continue
		}
		if !commandTargetsRadarrMovie(cmd, radarrMovieID) {
			continue
		}
		st := strings.ToLower(strings.TrimSpace(cmd.Status))
		if st == "queued" || st == "started" {
			active = true
		} else if st == "completed" || st == "failed" {
			completed = true
		}
	}
	return active, completed
}

func isRadarrMovieCommandActive(cmds []radarrCommandRecord, radarrMovieID int) bool {
	active, _ := radarrSearchCommandState(cmds, radarrMovieID)
	return active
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

func (a *App) setTMDBCooldownLocked(tmdbID int, now time.Time, dur time.Duration) {
	if tmdbID <= 0 || dur <= 0 {
		return
	}
	if a.state.AutomateUnavailableCooldowns == nil {
		a.state.AutomateUnavailableCooldowns = make(map[int]string)
	}
	a.state.AutomateUnavailableCooldowns[tmdbID] = now.UTC().Add(dur).Format(time.RFC3339)
}

type automateFillUpRequest struct {
	ListID       int
	CycleID      string
	FailedTMDBID int
}

type automateHistoryPending struct {
	Kind   string
	ListID int
	Title  string
	Year   int
	TMDBID int
	Detail string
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
		trace.Warn("Order monitor failed fetching Radarr tags (aborting delete/unavailable checks this poll)", tagErr.Error())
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

	siloLookup, siloErr := a.buildSiloMovieCatalogLookup(ctx, trace)
	if siloErr != nil {
		trace.Warn("Order monitor failed indexing Silo catalog", siloErr.Error())
		siloLookup = siloMovieCatalogLookup{
			ByTMDB:      map[int]string{},
			ByIMDB:      map[string]string{},
			ByTitleYear: map[string]siloCatalogItem{},
		}
	}

	a.mu.RLock()
	ordersSnapshot := append([]AutomateOrderRecord(nil), a.state.AutomateOrders...)
	listNames := make(map[int]string, len(a.state.Rules))
	unmonitorLists := make(map[int]bool, len(a.state.Rules))
	metaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		metaMap[cl.ID] = cl
	}
	for lid, r := range a.state.Rules {
		if r != nil {
			n, _, _ := resolveAutomateRuleTitle(r, metaMap)
			listNames[lid] = n
			unmonitorLists[lid] = isAutomateUnmonitorCompleted(r)
		}
	}
	a.mu.RUnlock()

	changed := false
	completedListsMap := make(map[int]bool)
	fillUpRequests := make(map[int]automateFillUpRequest)
	var historyEvents []automateHistoryPending
	var outcomeUpdates []struct {
		listID  int
		tmdbID  int
		cycleID string
		outcome string
	}
	var cooldownUpdates []struct {
		tmdbID int
		dur    time.Duration
	}

	const (
		searchHardTimeout    = 90 * time.Second
		postSearchSettleWait = 10 * time.Second
		regrabGraceWait      = 60 * time.Second
		stallTimeout         = 45 * time.Minute
		importTimeout        = 20 * time.Minute
		siloScanFallbackWait = 45 * time.Second
		siloIndexingTimeout  = 5 * time.Minute
	)

	nowStr := now.UTC().Format(time.RFC3339)

	markRemovedFromRadarr := func(ord *AutomateOrderRecord, radMov radarrMovieRecord, isUnavailable bool, reason string) bool {
		if tagErr != nil {
			return false
		}
		targetStatus := AutomateOrderStatusFailed
		histKind := "failed"
		cdDur := 24 * time.Hour
		msg := fmt.Sprintf("%s failed (%s) — removed from Radarr", formatMovieTitleYear(ord.Title, ord.Year), reason)
		if isUnavailable {
			targetStatus = AutomateOrderStatusUnavailable
			histKind = "unavailable"
			cdDur = automateUnavailableCooldownDur
			msg = fmt.Sprintf("Title %s was not available — removed from Radarr", formatMovieTitleYear(ord.Title, ord.Year))
		}
		if nexusTagID <= 0 || !hasArrTag(radMov.Tags, nexusTagID) {
			ord.Status = targetStatus
			ord.StatusDetail = fmt.Sprintf("Title %s (%s; kept in Radarr: missing %s tag)", formatMovieTitleYear(ord.Title, ord.Year), reason, AutomateTagLabel)
			ord.FailureReason = reason
			ord.CompletedAt = nowStr
			ord.UpdatedAt = nowStr
			changed = true
			outcomeUpdates = append(outcomeUpdates, struct {
				listID  int
				tmdbID  int
				cycleID string
				outcome string
			}{ord.ListID, ord.TMDBID, ord.CycleID, targetStatus})
			historyEvents = append(historyEvents, automateHistoryPending{histKind, ord.ListID, ord.Title, ord.Year, ord.TMDBID, ord.StatusDetail})
			trace.Warn(ord.StatusDetail, fmt.Sprintf("radarrMovieId=%d", radMov.ID))
			return true
		}

		delEndpoint := fmt.Sprintf("/api/v3/movie/%d?deleteFiles=true", radMov.ID)
		if delErr := a.arrDelete(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, delEndpoint); delErr != nil {
			trace.Error(fmt.Sprintf("Failed removing %s from Radarr", formatMovieTitleYear(ord.Title, ord.Year)), delErr.Error())
			return false
		}

		ord.Status = targetStatus
		ord.StatusDetail = msg
		ord.FailureReason = reason
		ord.ProgressPct = 0
		ord.CompletedAt = nowStr
		ord.UpdatedAt = nowStr
		changed = true
		cooldownUpdates = append(cooldownUpdates, struct {
			tmdbID int
			dur    time.Duration
		}{ord.TMDBID, cdDur})
		outcomeUpdates = append(outcomeUpdates, struct {
			listID  int
			tmdbID  int
			cycleID string
			outcome string
		}{ord.ListID, ord.TMDBID, ord.CycleID, targetStatus})
		historyEvents = append(historyEvents, automateHistoryPending{histKind, ord.ListID, ord.Title, ord.Year, ord.TMDBID, msg})
		if _, exists := fillUpRequests[ord.ListID]; !exists {
			fillUpRequests[ord.ListID] = automateFillUpRequest{ListID: ord.ListID, CycleID: ord.CycleID, FailedTMDBID: ord.TMDBID}
		}
		trace.Warn(msg, fmt.Sprintf("list=#%d tmdb=%d radarrMovieId=%d", ord.ListID, ord.TMDBID, radMov.ID))
		return true
	}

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
			if ci, inSilo := findMovieInSiloLookup(siloLookup, ord.TMDBID, ord.IMDBID, ord.Title, ord.Year); inSilo {
				isUnmatched := strings.EqualFold(strings.TrimSpace(ci.Status), "unmatched") || strings.HasPrefix(ci.ContentID, "local-")
				ord.SiloContentID = ci.ContentID
				ord.ProgressPct = 100
				ord.CompletedAt = nowStr
				ord.UpdatedAt = nowStr
				changed = true
				completedListsMap[ord.ListID] = true
				if isUnmatched {
					ord.Status = AutomateOrderStatusCompleteUnmatched
					ord.StatusDetail = fmt.Sprintf("%s indexed in Silo (unmatched local file)", label)
					outcomeUpdates = append(outcomeUpdates, struct {
						listID  int
						tmdbID  int
						cycleID string
						outcome string
					}{ord.ListID, ord.TMDBID, ord.CycleID, AutomateOrderStatusCompleteUnmatched})
					historyEvents = append(historyEvents, automateHistoryPending{"completed_unmatched", ord.ListID, ord.Title, ord.Year, ord.TMDBID, ord.StatusDetail})
					trace.Warn(fmt.Sprintf("Order complete (unmatched in Silo): %s (list #%d, content_id=%s)", label, ord.ListID, ci.ContentID), "matched via title+year fallback")
				} else {
					ord.Status = AutomateOrderStatusComplete
					ord.StatusDetail = fmt.Sprintf("%s is ready in Silo", label)
					outcomeUpdates = append(outcomeUpdates, struct {
						listID  int
						tmdbID  int
						cycleID string
						outcome string
					}{ord.ListID, ord.TMDBID, ord.CycleID, AutomateOrderStatusComplete})
					historyEvents = append(historyEvents, automateHistoryPending{"completed", ord.ListID, ord.Title, ord.Year, ord.TMDBID, "Downloaded and indexed in Silo"})
					trace.Step(fmt.Sprintf("Order complete: %s (list #%d, tmdb=%d)", label, ord.ListID, ord.TMDBID), "downloaded and indexed in Silo")
				}
				if unmonitorLists[ord.ListID] && radMov.Monitored && tagErr == nil && nexusTagID > 0 && hasArrTag(radMov.Tags, nexusTagID) {
					if uErr := a.unmonitorRadarrMovie(ctx, trace, radarrCfg, radMov.ID, nexusTagID); uErr != nil {
						trace.Warn(fmt.Sprintf("Failed unmonitoring completed movie %s in Radarr", label), uErr.Error())
					} else {
						trace.Step(fmt.Sprintf("Unmonitored completed movie in Radarr: %s", label), fmt.Sprintf("radarrMovieId=%d", radMov.ID))
					}
				}
				continue
			}

			// Downloaded in Radarr, awaiting Silo index (event-first with single 45s fallback scan & 5m hard timeout).
			newDetail := fmt.Sprintf("Indexing %s in Silo...", label)
			if ord.Status != AutomateOrderStatusIndexing || ord.StatusDetail != newDetail {
				ord.Status = AutomateOrderStatusIndexing
				ord.ProgressPct = 100
				ord.StatusDetail = newDetail
				ord.UpdatedAt = nowStr
				changed = true
			}
			if strings.TrimSpace(ord.IndexingSince) == "" {
				ord.IndexingSince = nowStr
				changed = true
			}
			idxSince, ok := parseFlexTime(ord.IndexingSince)
			if !ord.SiloScanSent && ok && now.UTC().Sub(idxSince) >= siloScanFallbackWait {
				if scanErr := a.triggerSiloLibraryScan(ctx, trace); scanErr == nil {
					ord.SiloScanSent = true
					changed = true
					trace.Step(fmt.Sprintf("Triggered fallback Silo library scan for %s", label), "awaiting Silo catalog indexing >45s")
				}
			}
			if ok && now.UTC().Sub(idxSince) >= siloIndexingTimeout {
				ord.Status = AutomateOrderStatusFailed
				ord.FailureReason = "Silo indexing timeout (5m)"
				ord.StatusDetail = fmt.Sprintf("Indexing timed out for %s after 5m", label)
				ord.CompletedAt = nowStr
				ord.UpdatedAt = nowStr
				changed = true
				cooldownUpdates = append(cooldownUpdates, struct {
					tmdbID int
					dur    time.Duration
				}{ord.TMDBID, 24 * time.Hour})
				outcomeUpdates = append(outcomeUpdates, struct {
					listID  int
					tmdbID  int
					cycleID string
					outcome string
				}{ord.ListID, ord.TMDBID, ord.CycleID, AutomateOrderStatusFailed})
				historyEvents = append(historyEvents, automateHistoryPending{"failed", ord.ListID, ord.Title, ord.Year, ord.TMDBID, ord.FailureReason})
				if _, exists := fillUpRequests[ord.ListID]; !exists {
					fillUpRequests[ord.ListID] = automateFillUpRequest{ListID: ord.ListID, CycleID: ord.CycleID, FailedTMDBID: ord.TMDBID}
				}
				trace.Error(ord.StatusDetail, fmt.Sprintf("list=#%d tmdb=%d", ord.ListID, ord.TMDBID))
			}
			continue
		}

		if inRadarr && !radMov.HasFile {
			if qi, inQueue := queueByMovieID[radMov.ID]; inQueue {
				stLower := strings.ToLower(strings.TrimSpace(qi.Status))
				tdState := strings.ToLower(strings.TrimSpace(qi.TrackedDownloadState))
				tdStatus := strings.ToLower(strings.TrimSpace(qi.TrackedDownloadStatus))

				if tdStatus == "error" {
					if ord.FailureReason != "queue_error_grace" {
						ord.FailureReason = "queue_error_grace"
						ord.Status = AutomateOrderStatusDownloading
						ord.StatusDetail = fmt.Sprintf("Download issue for %s — waiting for Radarr re-grab...", label)
						ord.UpdatedAt = nowStr
						changed = true
						continue
					}
					errSince, okErr := parseFlexTime(ord.UpdatedAt)
					if ord.Attempt >= 3 || (okErr && now.UTC().Sub(errSince) >= regrabGraceWait) {
						reason := strings.TrimSpace(qi.ErrorMessage)
						if reason == "" {
							reason = "download failed in queue"
						}
						markRemovedFromRadarr(ord, radMov, false, reason)
					}
					continue
				}

				if tdState == "importing" || tdState == "importpending" || tdState == "imported" ||
					(stLower == "completed" && qi.SizeLeft <= 0 && tdStatus != "warning") {
					newDetail := fmt.Sprintf("Importing %s...", label)
					if ord.Status != AutomateOrderStatusImporting || ord.StatusDetail != newDetail {
						ord.Status = AutomateOrderStatusImporting
						ord.ProgressPct = 100
						ord.StatusDetail = newDetail
						ord.FailureReason = ""
						ord.UpdatedAt = nowStr
						changed = true
					}
					if strings.TrimSpace(ord.ImportingSince) == "" {
						ord.ImportingSince = nowStr
						changed = true
					}
					impSince, okImp := parseFlexTime(ord.ImportingSince)
					if okImp && now.UTC().Sub(impSince) >= importTimeout {
						markRemovedFromRadarr(ord, radMov, false, "import timed out after 20m")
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
				sizeBytes := int64(qi.Size)
				sizeLeftBytes := qi.SizeLeft
				if ord.FailureReason == "queue_error_grace" || ord.FailureReason == "regrab_grace" {
					ord.Attempt++
					ord.FailureReason = ""
					ord.LastQueueProgressAt = nowStr
					ord.LastQueueBytesLeft = sizeLeftBytes
					changed = true
				}
				if ord.LastQueueProgressAt == "" || ord.SizeBytes != sizeBytes || sizeLeftBytes < ord.LastQueueBytesLeft {
					ord.SizeBytes = sizeBytes
					ord.LastQueueBytesLeft = sizeLeftBytes
					ord.LastQueueProgressAt = nowStr
					changed = true
				} else {
					lastProg, okProg := parseFlexTime(ord.LastQueueProgressAt)
					if okProg && pct < 100 && now.UTC().Sub(lastProg) >= stallTimeout {
						markRemovedFromRadarr(ord, radMov, false, "download stalled for 45m")
						continue
					}
				}

				timeLeft := strings.TrimSpace(qi.TimeLeft)
				newDetail := fmt.Sprintf("Currently downloading %s (%.0f%%)", label, pct)
				if ord.Status != AutomateOrderStatusDownloading || ord.StatusDetail != newDetail || int(ord.ProgressPct) != int(pct) || ord.TimeLeft != timeLeft {
					ord.Status = AutomateOrderStatusDownloading
					ord.ProgressPct = pct
					ord.TimeLeft = timeLeft
					ord.StatusDetail = newDetail
					ord.UpdatedAt = nowStr
					changed = true
				}
				continue
			}

			// Not in queue: check if MoviesSearch command is actively running.
			cmdActive, cmdCompleted := radarrSearchCommandState(cmds, radMov.ID)
			if cmdActive {
				newDetail := fmt.Sprintf("Searching indexers for %s...", label)
				if ord.Status != AutomateOrderStatusSearching || ord.StatusDetail != newDetail {
					ord.Status = AutomateOrderStatusSearching
					ord.StatusDetail = newDetail
					ord.UpdatedAt = nowStr
					changed = true
				}
				continue
			}
			if cmdCompleted && strings.TrimSpace(ord.SearchDoneAt) == "" {
				ord.SearchDoneAt = nowStr
				changed = true
			}

			hist, histErr := a.fetchRadarrMovieHistory(ctx, trace, radarrCfg, radMov.ID)
			if histErr != nil {
				trace.Warn(fmt.Sprintf("Order monitor failed reading Radarr history for %s", label), histErr.Error())
				continue
			}
			hasGrabbed, hasFailed, latestEv := inspectRadarrHistory(hist)
			elapsed := now.UTC().Sub(orderedAt)

			if hasGrabbed && (hasFailed || latestEv == "downloadfailed" || latestEv == "downloadignored" || ord.Status == AutomateOrderStatusDownloading || ord.Status == AutomateOrderStatusImporting) {
				if ord.Attempt < 3 && ord.FailureReason != "regrab_grace" {
					ord.FailureReason = "regrab_grace"
					ord.Status = AutomateOrderStatusSearching
					ord.StatusDetail = fmt.Sprintf("Waiting for Radarr re-grab on %s...", label)
					ord.UpdatedAt = nowStr
					changed = true
					continue
				}
				graceSince, okGrace := parseFlexTime(ord.UpdatedAt)
				if ord.Attempt >= 3 || (okGrace && now.UTC().Sub(graceSince) >= regrabGraceWait) {
					markRemovedFromRadarr(ord, radMov, false, "download failed with no replacement grab")
				}
				continue
			}

			searchDoneTS, hasSearchDone := parseFlexTime(ord.SearchDoneAt)
			noGrabExpired := (!hasGrabbed && elapsed >= searchHardTimeout) ||
				(!hasGrabbed && hasSearchDone && now.UTC().Sub(searchDoneTS) >= postSearchSettleWait)

			if noGrabExpired {
				markRemovedFromRadarr(ord, radMov, true, "0 releases found by Radarr")
				continue
			}

			newDetail := fmt.Sprintf("Searching indexers for %s...", label)
			if ord.Status != AutomateOrderStatusSearching || ord.StatusDetail != newDetail {
				ord.Status = AutomateOrderStatusSearching
				ord.StatusDetail = newDetail
				ord.UpdatedAt = nowStr
				changed = true
			}
			continue
		}

		// Not found in Radarr at all.
		if ci, inSilo := findMovieInSiloLookup(siloLookup, ord.TMDBID, ord.IMDBID, ord.Title, ord.Year); inSilo {
			isUnmatched := strings.EqualFold(strings.TrimSpace(ci.Status), "unmatched") || strings.HasPrefix(ci.ContentID, "local-")
			ord.SiloContentID = ci.ContentID
			ord.ProgressPct = 100
			ord.CompletedAt = nowStr
			ord.UpdatedAt = nowStr
			changed = true
			completedListsMap[ord.ListID] = true
			if isUnmatched {
				ord.Status = AutomateOrderStatusCompleteUnmatched
				ord.StatusDetail = fmt.Sprintf("%s indexed in Silo (unmatched local file)", label)
				outcomeUpdates = append(outcomeUpdates, struct {
					listID  int
					tmdbID  int
					cycleID string
					outcome string
				}{ord.ListID, ord.TMDBID, ord.CycleID, AutomateOrderStatusCompleteUnmatched})
				historyEvents = append(historyEvents, automateHistoryPending{"completed_unmatched", ord.ListID, ord.Title, ord.Year, ord.TMDBID, ord.StatusDetail})
			} else {
				ord.Status = AutomateOrderStatusComplete
				ord.StatusDetail = fmt.Sprintf("%s is ready in Silo", label)
				outcomeUpdates = append(outcomeUpdates, struct {
					listID  int
					tmdbID  int
					cycleID string
					outcome string
				}{ord.ListID, ord.TMDBID, ord.CycleID, AutomateOrderStatusComplete})
				historyEvents = append(historyEvents, automateHistoryPending{"completed", ord.ListID, ord.Title, ord.Year, ord.TMDBID, "Ready in Silo"})
			}
		} else if now.UTC().Sub(orderedAt) >= 15*time.Second {
			ord.Status = AutomateOrderStatusUnavailable
			ord.StatusDetail = fmt.Sprintf("Title %s was not available — removed from Radarr", label)
			ord.CompletedAt = nowStr
			ord.UpdatedAt = nowStr
			changed = true
			outcomeUpdates = append(outcomeUpdates, struct {
				listID  int
				tmdbID  int
				cycleID string
				outcome string
			}{ord.ListID, ord.TMDBID, ord.CycleID, AutomateOrderStatusUnavailable})
			historyEvents = append(historyEvents, automateHistoryPending{"unavailable", ord.ListID, ord.Title, ord.Year, ord.TMDBID, ord.StatusDetail})
			if _, exists := fillUpRequests[ord.ListID]; !exists {
				fillUpRequests[ord.ListID] = automateFillUpRequest{ListID: ord.ListID, CycleID: ord.CycleID, FailedTMDBID: ord.TMDBID}
			}
		}
	}

	if changed {
		a.mu.Lock()
		a.state.AutomateOrders = ordersSnapshot
		for _, cd := range cooldownUpdates {
			a.setTMDBCooldownLocked(cd.tmdbID, now, cd.dur)
		}
		for _, upd := range outcomeUpdates {
			a.markOrderHistoryOutcomeLocked(upd.listID, upd.tmdbID, upd.cycleID, upd.outcome)
		}
		for _, he := range historyEvents {
			a.appendAutomateHistoryLocked(now, he.Kind, he.ListID, listNames[he.ListID], he.Title, he.Year, he.TMDBID, he.Detail, false)
		}
		a.refreshRecentAutomateRunStatsLocked(now)
		a.pruneAutomateLifecycleLocked(now)
		a.cacheEpoch++
		_ = a.saveStateLocked()
		a.mu.Unlock()
	}

	for listID := range completedListsMap {
		go a.syncSingleList(context.Background(), listID, "automate_complete")
	}
	for _, req := range fillUpRequests {
		go a.triggerAutomateFillUp(context.Background(), req.ListID, req.CycleID, req.FailedTMDBID)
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

// DeleteListTaggedMovies deletes all verified nexus-automate movies for listID from Radarr disk
// and immediately resets list state/orders/quotas synchronously so the UI responds right away,
// while running Silo catalog removal polling, fallback scan, and single-list collection sync
// asynchronously in the background.
func (a *App) DeleteListTaggedMovies(ctx context.Context, listID int) ([]AutomateTaggedMovie, error) {
	trace := a.StartRunTrace("AUTOMATE", "beta_delete_tagged", false)
	tagged, err := a.GetListTaggedMovies(ctx, listID)
	if err != nil {
		trace.Finish("Failed listing tagged movies for deletion", err)
		return nil, err
	}

	a.mu.RLock()
	radarrCfg := a.state.Radarr
	hasSiloKey := strings.TrimSpace(a.state.SiloAPIKey) != ""
	rule := a.state.Rules[listID]
	listMetaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		listMetaMap[cl.ID] = cl
	}
	listName := fmt.Sprintf("List #%d", listID)
	if rule != nil {
		listName, _, _ = resolveAutomateRuleTitle(rule, listMetaMap)
	}
	a.mu.RUnlock()

	deletedTMDB := make(map[int]bool, len(tagged))
	type deletedTitleKey struct {
		tmdbID int
		title  string
		year   int
	}
	var deletedKeys []deletedTitleKey

	if len(tagged) > 0 {
		for _, m := range tagged {
			delEndpoint := fmt.Sprintf("/api/v3/movie/%d?deleteFiles=true", m.RadarrMovieID)
			if delErr := a.arrDelete(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, delEndpoint); delErr != nil {
				trace.Finish(fmt.Sprintf("Failed deleting Radarr movie %d (%s)", m.RadarrMovieID, m.Title), delErr)
				return nil, delErr
			}
			deletedTMDB[m.TMDBID] = true
			deletedKeys = append(deletedKeys, deletedTitleKey{tmdbID: m.TMDBID, title: m.Title, year: m.Year})
			trace.Step(fmt.Sprintf("Deleted %s from Radarr disk", formatMovieTitleYear(m.Title, m.Year)), fmt.Sprintf("radarrMovieId=%d tmdb=%d", m.RadarrMovieID, m.TMDBID))
		}
	}

	// Full state reset for listID immediately: clear ALL orders (including stale unavailable/failed),
	// rolling quota history, cooldowns, exhausted marker, pacer cycle counters, and LastAutomateRun slice.
	now := a.nowUTC()
	a.mu.Lock()
	for _, ent := range a.state.AutomateOrderHistory[listID] {
		if ent.TMDBID > 0 {
			deletedTMDB[ent.TMDBID] = true
		}
	}
	delete(a.state.AutomateOrderHistory, listID)

	if len(a.state.AutomateOrders) > 0 {
		keptOrders := a.state.AutomateOrders[:0]
		for _, ord := range a.state.AutomateOrders {
			if ord.ListID == listID {
				if ord.TMDBID > 0 {
					deletedTMDB[ord.TMDBID] = true
				}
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
	delete(a.state.AutomatePacer.ActiveCycleReplacements, strconv.Itoa(listID))
	if a.state.AutomatePacer.CurrentListID == listID {
		a.state.AutomatePacer.CurrentListID = 0
		a.state.AutomatePacer.CurrentCycleID = ""
		a.state.AutomatePacer.ListStartedAt = ""
		a.state.AutomatePacer.SettleDeadlineAt = ""
	}
	if a.state.LastAutomateRun != nil && len(a.state.LastAutomateRun.ListResults) > 0 {
		keptRes := a.state.LastAutomateRun.ListResults[:0]
		for _, lr := range a.state.LastAutomateRun.ListResults {
			if lr.ListID == listID {
				continue
			}
			keptRes = append(keptRes, lr)
		}
		a.state.LastAutomateRun.ListResults = append([]AutomateListRunResult(nil), keptRes...)
	}
	a.appendAutomateHistoryLocked(now, "deleted", listID, listName, "", 0, 0, fmt.Sprintf("Cleared %d tagged movie(s) and reset list state", len(tagged)), false)
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()

	waitWindow := a.siloScanWaitTimeout
	a.deleteCleanupWG.Add(1)
	go func() {
		defer a.deleteCleanupWG.Done()
		bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		bgTrace := a.StartRunTrace("AUTOMATE", "beta_delete_silo_cleanup", false)

		if len(deletedKeys) > 0 && hasSiloKey {
			w := waitWindow
			if w <= 0 {
				w = 30 * time.Second
			}
			pollInterval := 2 * time.Second
			if w < 2*time.Second {
				pollInterval = 50 * time.Millisecond
			}
			checkAllGoneFromSilo := func() (bool, error) {
				lookup, sErr := a.buildSiloMovieCatalogLookup(bgCtx, bgTrace)
				if sErr != nil {
					return false, sErr
				}
				for _, dk := range deletedKeys {
					if _, found := findMovieInSiloLookup(lookup, dk.tmdbID, "", dk.title, dk.year); found {
						return false, nil
					}
				}
				return true, nil
			}
			deadline := time.Now().Add(w)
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
				case <-bgCtx.Done():
					bgTrace.Finish("Background Silo cleanup cancelled", bgCtx.Err())
					return
				case <-time.After(pollInterval):
				}
			}
			if !allGone {
				bgTrace.Step("Deleted titles still present in Silo after wait window — triggering Silo library scan", fmt.Sprintf("list_id=%d", listID))
				_ = a.triggerSiloLibraryScan(bgCtx, bgTrace)
				postScanDeadline := time.Now().Add(w)
				for {
					gone, cErr := checkAllGoneFromSilo()
					if cErr == nil && gone {
						break
					}
					if time.Now().After(postScanDeadline) {
						break
					}
					select {
					case <-bgCtx.Done():
						bgTrace.Finish("Background Silo cleanup cancelled", bgCtx.Err())
						return
					case <-time.After(pollInterval):
					}
				}
			}
		}

		a.syncSingleList(bgCtx, listID, "automate_cleanup")
		bgTrace.Finish(fmt.Sprintf("Background Silo cleanup completed for list #%d", listID), nil)
	}()

	trace.Finish(fmt.Sprintf("Deleted %d %s movie(s) and reset Automate state for list #%d (Silo cleanup running in background)", len(tagged), AutomateTagLabel, listID), nil)
	return tagged, nil
}
