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
	} else {
		a.radarrProbe = res
	}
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

func toPublicArrConfig(cfg ArrServerConfig, probe *ArrServerProbeResult) ArrServerPublicConfig {
	return ArrServerPublicConfig{
		Enabled:                 cfg.Enabled,
		URL:                     cfg.URL,
		AllowInsecureSSL:        cfg.AllowInsecureSSL,
		HasAPIKey:               strings.TrimSpace(cfg.APIKey) != "",
		DefaultQualityProfileID: cfg.DefaultQualityProfileID,
		DefaultRootFolder:       cfg.DefaultRootFolder,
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
}

type radarrLookupMovie struct {
	Title         string          `json:"title"`
	OriginalTitle string          `json:"originalTitle,omitempty"`
	SortTitle     string          `json:"sortTitle,omitempty"`
	Year          int             `json:"year"`
	TMDBID        int             `json:"tmdbId"`
	IMDBID        string          `json:"imdbId,omitempty"`
	TitleSlug     string          `json:"titleSlug,omitempty"`
	Overview      string          `json:"overview,omitempty"`
	Images        json.RawMessage `json:"images,omitempty"`
	RemotePoster  string          `json:"remotePoster,omitempty"`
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
	remainingQuota int,
) (handled bool, abortList bool) {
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
	if res.OrderedCount >= remainingQuota {
		res.SkippedQuota++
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
		return true, false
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
	_ = a.saveStateLocked()
	a.mu.Unlock()

	radarrByTMDB[tmdbID] = radarrMovieRecord{
		ID:        created.ID,
		Title:     canonTitle,
		Year:      canonYear,
		TMDBID:    tmdbID,
		Monitored: true,
	}
	orderedThisCycle[tmdbID] = true
	res.OrderedCount++
	res.QuotaUsed24h++
	res.OrderedTitles = append(res.OrderedTitles, formatMovieTitleYear(canonTitle, canonYear))
	trace.Step(
		fmt.Sprintf("Ordered '%s' via Radarr (list #%d, tmdb=%d)", formatMovieTitleYear(canonTitle, canonYear), rule.ListID, tmdbID),
		fmt.Sprintf("qualityProfileId=%d rootFolderPath=%s tag=%s searchForMovie=true", effProfileID, effRootFolder, AutomateTagLabel),
	)
	return true, false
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
// In v1.4.0-beta.4, movies (Radarr) are active (respecting AutomateDryRun) and Sonarr series execution is gated off.
func (a *App) RunAutomateCycle(ctx context.Context, trigger string) (AutomateRunSummary, error) {
	now := time.Now().UTC()
	dryRun := a.isAutomateDryRun()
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
		sortOrder := NormalizeSortOrder(rule.SortOrder)

		a.mu.Lock()
		a.pruneAutomateOrderHistoryLocked(now)
		used24h := a.countRecentAutomateOrdersLocked(rule.ListID, now)
		a.mu.Unlock()
		remainingQuota := dailyLimit - used24h
		if remainingQuota < 0 {
			remainingQuota = 0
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
			"automate_id":     rule.AutomateID,
			"list_id":         rule.ListID,
			"list_name":       title,
			"sort_order":      sortOrder,
			"profile_id":      effProfileID,
			"root_folder":     effRootFolder,
			"used_24h":        used24h,
			"daily_limit":     dailyLimit,
			"remaining_quota": remainingQuota,
		}, "evaluating Automate list")

		items, _, fetchErr := a.fetchMDBListItemsForMetaSorted(ctx, meta, rule.MaxItems, sortOrder, trig)
		if fetchErr != nil {
			res.Error = fetchErr.Error()
			trace.Error(fmt.Sprintf("Failed fetching MDBList items for Automate #%d (%s)", rule.AutomateID, title), fetchErr.Error())
			summary.ListResults = append(summary.ListResults, res)
			continue
		}

		seenListTMDB := make(map[int]bool)
		for _, entry := range items {
			mt := strings.ToLower(strings.TrimSpace(entry.MediaType))
			if mt == "show" || mt == "series" {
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
			if mt != "movie" {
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
				remainingQuota,
			)
			if abortList {
				break
			}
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

		listSkipped := res.SkippedInSilo + res.SkippedInArr + res.SkippedQuota + res.SkippedSonarr + res.SkippedInvalid
		trace.EvalRule(
			fmt.Sprintf("automate:%d:list:%d", rule.AutomateID, rule.ListID),
			res.OrderedCount > 0,
			fmt.Sprintf("%s: ordered=%d skipped=%d (silo=%d radarr=%d quota=%d sonarr_paused=%d)", title, res.OrderedCount, listSkipped, res.SkippedInSilo, res.SkippedInArr, res.SkippedQuota, res.SkippedSonarr),
			map[string]any{
				"automate_id":    rule.AutomateID,
				"list_id":        rule.ListID,
				"ordered":        res.OrderedCount,
				"skipped_silo":   res.SkippedInSilo,
				"skipped_radarr": res.SkippedInArr,
				"skipped_quota":  res.SkippedQuota,
				"skipped_sonarr": res.SkippedSonarr,
				"quota_used_24h": res.QuotaUsed24h,
				"daily_limit":    res.DailyLimit,
				"dry_run":        dryRun,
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
