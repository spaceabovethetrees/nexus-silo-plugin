package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

var arrUISubpathSegments = map[string]bool{
	"series":   true,
	"movies":   true,
	"settings": true,
	"system":   true,
	"activity": true,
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

// arrGetJSON executes a strictly read-only GET request against Radarr or Sonarr.
// In v1.4.0-beta.3, POST/PUT/DELETE requests to Radarr and Sonarr are strictly forbidden.
func (a *App) arrGetJSON(ctx context.Context, trace *RunTrace, serviceName, baseURL, apiKey string, allowInsecureSSL bool, endpoint string, out any) error {
	cleanBase := NormalizeArrURL(baseURL)
	if cleanBase == "" {
		return fmt.Errorf("%s URL is required", serviceName)
	}
	if strings.TrimSpace(apiKey) == "" {
		return fmt.Errorf("%s API key is required", serviceName)
	}
	target := cleanBase + endpoint
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("request build failed: %s", sanitizeCredentialError(err.Error(), apiKey))
	}
	req.Header.Set("X-Api-Key", strings.TrimSpace(apiKey))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "nexus-silo-plugin/"+pluginVersion)

	cli := a.buildArrHTTPClient(allowInsecureSSL)
	start := time.Now()
	resp, err := cli.Do(req)
	durMs := time.Since(start).Milliseconds()
	if err != nil {
		cleanErr := fmt.Errorf("%s", sanitizeCredentialError(err.Error(), apiKey))
		if trace != nil {
			trace.APICall(strings.ToUpper(serviceName), http.MethodGet, endpoint, 0, durMs, cleanErr)
		}
		return cleanErr
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 32*1024*1024))
	if readErr != nil {
		cleanErr := fmt.Errorf("%s", sanitizeCredentialError(readErr.Error(), apiKey))
		if trace != nil {
			trace.APICall(strings.ToUpper(serviceName), http.MethodGet, endpoint, resp.StatusCode, durMs, cleanErr)
		}
		return cleanErr
	}

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		apiErr := fmt.Errorf("HTTP %d: Invalid %s API key", resp.StatusCode, serviceName)
		if trace != nil {
			trace.APICall(strings.ToUpper(serviceName), http.MethodGet, endpoint, resp.StatusCode, durMs, apiErr)
		}
		return apiErr
	}
	if resp.StatusCode >= 400 {
		apiErr := fmt.Errorf("HTTP %d from %s %s", resp.StatusCode, serviceName, endpoint)
		if trace != nil {
			trace.APICall(strings.ToUpper(serviceName), http.MethodGet, endpoint, resp.StatusCode, durMs, apiErr)
		}
		return apiErr
	}
	if trace != nil {
		trace.APICall(strings.ToUpper(serviceName), http.MethodGet, endpoint, resp.StatusCode, durMs, nil)
	}
	if out != nil && len(body) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("invalid JSON from %s %s: %v", serviceName, endpoint, err)
		}
	}
	return nil
}

// ProbeArrServer performs a strictly read-only (GET-only) discovery probe of Radarr or Sonarr.
func (a *App) ProbeArrServer(ctx context.Context, kind string, cfg ArrServerConfig) (*ArrServerProbeResult, error) {
	serviceName := "Radarr"
	itemsEndpoint := "/api/v3/movie"
	if strings.EqualFold(kind, "sonarr") {
		serviceName = "Sonarr"
		itemsEndpoint = "/api/v3/series"
	}

	trace := a.StartRunTrace("AUTOMATE", "probe_"+strings.ToLower(serviceName), a.isDryRunMode())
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

	var tags []struct {
		ID    int    `json:"id"`
		Label string `json:"label"`
	}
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

// RunAutomateCycleStub executes the safe, read-only Automate cycle stub for v1.4.0-beta.3.
// It strictly processes rules with AutomateEnabled && AutomateConfigured and performs zero write calls to Radarr/Sonarr.
func (a *App) RunAutomateCycleStub(ctx context.Context, trigger string) {
	trace := a.StartRunTrace("AUTOMATE", trigger, a.isDryRunMode())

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
	radarrCfg := a.state.Radarr
	sonarrCfg := a.state.Sonarr
	a.mu.RUnlock()

	sort.Slice(activeConfigured, func(i, j int) bool {
		return activeConfigured[i].AutomateID < activeConfigured[j].AutomateID
	})
	sort.Slice(pendingSetup, func(i, j int) bool {
		return pendingSetup[i].AutomateID < pendingSetup[j].AutomateID
	})

	for _, r := range pendingSetup {
		trace.EvalRule(
			fmt.Sprintf("automate:%d:list:%d", r.AutomateID, r.ListID),
			false,
			"skipped: Automate rule is still Pending setup (automate_configured=false)",
			map[string]any{"automate_id": r.AutomateID, "list_id": r.ListID, "configured": false},
		)
	}

	for _, r := range activeConfigured {
		trace.EvalRule(
			fmt.Sprintf("automate:%d:list:%d", r.AutomateID, r.ListID),
			true,
			fmt.Sprintf("active configured Automate rule (daily_limit=%d, delete_watched=%v)", r.AutomateDailyLimit, r.AutomateDeleteWatched),
			map[string]any{
				"automate_id":        r.AutomateID,
				"list_id":            r.ListID,
				"quality_profile_id": r.AutomateQualityProfileID,
				"root_folder":        r.AutomateRootFolder,
				"daily_limit":        r.AutomateDailyLimit,
				"delete_watched":     r.AutomateDeleteWatched,
			},
		)
	}

	if len(activeConfigured) == 0 {
		trace.Step("No active configured Automate rules to process", "")
		trace.Finish("Automate cycle stub completed (0 active rules)", nil)
		return
	}

	checkServer := func(serviceName, endpoint string, cfg ArrServerConfig) {
		if !cfg.Enabled || strings.TrimSpace(cfg.URL) == "" || strings.TrimSpace(cfg.APIKey) == "" {
			trace.DebugVar(strings.ToLower(serviceName)+"_enabled", false, "server not enabled or missing URL/key")
			return
		}
		var status struct {
			Version string `json:"version"`
		}
		if err := a.arrGetJSON(ctx, trace, serviceName, cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/system/status", &status); err != nil {
			trace.Warn(fmt.Sprintf("%s read-only check failed", serviceName), err.Error())
			return
		}
		var items []json.RawMessage
		if err := a.arrGetJSON(ctx, trace, serviceName, cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, endpoint, &items); err != nil {
			trace.Warn(fmt.Sprintf("%s library read-only check failed", serviceName), err.Error())
			return
		}
		trace.Step(
			fmt.Sprintf("Verified %s v%s read-only reachability (%d indexed)", serviceName, strings.TrimSpace(status.Version), len(items)),
			"mode=read_only_stub",
		)
	}

	checkServer("Radarr", "/api/v3/movie", radarrCfg)
	checkServer("Sonarr", "/api/v3/series", sonarrCfg)

	trace.Step(
		fmt.Sprintf("Automate read-only stub evaluated %d configured list(s)", len(activeConfigured)),
		"writes_disabled=true (v1.4.0-beta.3)",
	)
	trace.Finish(fmt.Sprintf("Automate stub completed (%d active list(s), read-only)", len(activeConfigured)), nil)
}
