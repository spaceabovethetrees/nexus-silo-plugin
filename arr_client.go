package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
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
		// Detect unit test mocks (non-*http.Transport or custom non-default mock transports) while
		// still using dedicated pooled Arr clients in production where httpCli also uses *http.Transport.
		if _, isStdTransport := a.httpCli.Transport.(*http.Transport); !isStdTransport {
			return a.httpCli
		}
	}
	timeout := 25 * time.Second
	if a.httpCli != nil && a.httpCli.Timeout > timeout {
		timeout = a.httpCli.Timeout
	}
	a.arrClientOnce.Do(func() {
		makeCli := func(insecure bool) *http.Client {
			tr := &http.Transport{
				Proxy: http.ProxyFromEnvironment,
				DialContext: (&net.Dialer{
					Timeout:   10 * time.Second,
					KeepAlive: 30 * time.Second,
				}).DialContext,
				ForceAttemptHTTP2:     true,
				MaxIdleConns:          16,
				MaxIdleConnsPerHost:   8,
				IdleConnTimeout:       60 * time.Second,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: 25 * time.Second,
				ExpectContinueTimeout: 1 * time.Second,
			}
			if insecure {
				tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // #nosec G402 -- explicit opt-in checkbox per Arr server
			}
			return &http.Client{
				Timeout:   timeout,
				Transport: tr,
			}
		}
		a.arrStdCli = makeCli(false)
		a.arrInsecureCli = makeCli(true)
	})
	if allowInsecureSSL {
		return a.arrInsecureCli
	}
	return a.arrStdCli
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
		if isTransientContainerRestartErr(0, cleanErr) {
			a.enterServiceCooldown(serviceName, cleanErr.Error())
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
		if isTransientContainerRestartErr(resp.StatusCode, cleanErr) {
			a.enterServiceCooldown(serviceName, cleanErr.Error())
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
		if isTransientContainerRestartErr(resp.StatusCode, apiErr) {
			a.enterServiceCooldown(serviceName, apiErr.Error())
		}
		return body, apiErr
	}
	a.clearServiceCooldown(serviceName)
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


// unmonitorRadarrMovie updates a Radarr movie to monitored=false strictly if it carries at least one allowed Nexus tag ID.
func (a *App) unmonitorRadarrMovie(ctx context.Context, trace *RunTrace, radarrCfg ArrServerConfig, radarrMovieID int, allowedTagIDs []int) error {
	var validAllowed []int
	for _, id := range allowedTagIDs {
		if id > 0 {
			validAllowed = append(validAllowed, id)
		}
	}
	if radarrMovieID <= 0 || len(validAllowed) == 0 {
		return fmt.Errorf("invalid radarrMovieID=%d or empty Nexus tag IDs", radarrMovieID)
	}
	endpoint := fmt.Sprintf("/api/v3/movie/%d", radarrMovieID)
	var movieObj map[string]any
	if err := a.arrGetJSON(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, endpoint, &movieObj); err != nil {
		return err
	}
	hasTag := false
	if rawTags, ok := movieObj["tags"].([]any); ok {
		for _, tv := range rawTags {
			if n, okNum := tv.(float64); okNum {
				tid := int(n)
				for _, allowedID := range validAllowed {
					if tid == allowedID {
						hasTag = true
						break
					}
				}
			}
			if hasTag {
				break
			}
		}
	}
	if !hasTag {
		return fmt.Errorf("refusing to modify Radarr movie %d without %s or %s tag", radarrMovieID, AutomateTagLabel, NexusTalkTagLabel)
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

	trace := a.StartRunTrace("AUTOMATE", "probe_"+strings.ToLower(serviceName))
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

	var rawQualityProfiles []map[string]any
	if err := a.arrGetJSON(ctx, trace, serviceName, cleanURL, apiKey, cfg.AllowInsecureSSL, "/api/v3/qualityprofile", &rawQualityProfiles); err != nil {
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
	qualityProfiles := make([]ArrQualityProfile, 0, len(rawQualityProfiles))
	for _, qp := range rawQualityProfiles {
		id := jsonNumberToInt(qp["id"])
		name, _ := qp["name"].(string)
		if id > 0 && strings.TrimSpace(name) != "" {
			qualityProfiles = append(qualityProfiles, ArrQualityProfile{ID: id, Name: strings.TrimSpace(name)})
		}
	}

	var tags []arrTagRecord
	hasNexusTag := false
	if err := a.arrGetJSON(ctx, trace, serviceName, cleanURL, apiKey, cfg.AllowInsecureSSL, "/api/v3/tag", &tags); err == nil {
		for _, tg := range tags {
			lbl := strings.TrimSpace(tg.Label)
			if strings.EqualFold(lbl, AutomateTagLabel) || strings.EqualFold(lbl, NexusTalkTagLabel) {
				hasNexusTag = true
				break
			}
		}
	}

	var updateAvailable bool
	var latestVersion string
	var updates []struct {
		Version     string `json:"version"`
		Installed   bool   `json:"installed"`
		Installable bool   `json:"installable"`
		Latest      bool   `json:"latest"`
	}
	if err := a.arrGetJSON(ctx, trace, serviceName, cleanURL, apiKey, cfg.AllowInsecureSSL, "/api/v3/update", &updates); err == nil {
		for _, upd := range updates {
			v := strings.TrimSpace(upd.Version)
			if v == "" {
				continue
			}
			if !upd.Installed && (upd.Installable || upd.Latest) {
				updateAvailable = true
				latestVersion = v
				break
			}
		}
	}

	var qualityOptions []ArrQualityOption
	if !strings.EqualFold(kind, "sonarr") {
		var schemaObj map[string]any
		if err := a.arrGetJSON(ctx, trace, serviceName, cleanURL, apiKey, cfg.AllowInsecureSSL, "/api/v3/qualityprofile/schema", &schemaObj); err == nil {
			qualityOptions = extractRadarrQualityOptions(schemaObj)
		}
		for _, qp := range rawQualityProfiles {
			qName, _ := qp["name"].(string)
			if strings.EqualFold(strings.TrimSpace(qName), "Nexus Automate") {
				qpID := jsonNumberToInt(qp["id"])
				if inferred := inferRadarrProfileBuilderFromProfile(qp, qpID > 0 && qpID == cfg.DefaultQualityProfileID); inferred != nil {
					a.mu.Lock()
					if a.state.Radarr.ProfileBuilder == nil {
						a.state.Radarr.ProfileBuilder = inferred
					}
					a.mu.Unlock()
				}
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
			UpdateAvailable: updateAvailable,
			LatestVersion:   latestVersion,
			HasNexusTag:     hasNexusTag,
			RootFolders:     rootFolders,
			QualityProfiles: qualityProfiles,
			QualityOptions:  qualityOptions,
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
		UpdateAvailable: updateAvailable,
		LatestVersion:   latestVersion,
		IndexedCount:    len(rawItems),
		HasNexusTag:     hasNexusTag,
		RootFolders:     rootFolders,
		QualityProfiles: qualityProfiles,
		QualityOptions:  qualityOptions,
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
	if len(src.QualityOptions) > 0 {
		cp.QualityOptions = append([]ArrQualityOption(nil), src.QualityOptions...)
	}
	return &cp
}

func cloneProfileBuilder(src *RadarrProfileBuildRequest) *RadarrProfileBuildRequest {
	if src == nil {
		return nil
	}
	cp := *src
	return &cp
}

func inferRadarrProfileBuilderFromProfile(qp map[string]any, isDefault bool) *RadarrProfileBuildRequest {
	items, ok := qp["items"].([]any)
	if !ok || len(items) == 0 {
		return nil
	}
	var allowed []string
	for _, el := range items {
		m, ok := el.(map[string]any)
		if !ok {
			continue
		}
		al, _ := m["allowed"].(bool)
		if !al {
			continue
		}
		if gName, _ := m["name"].(string); strings.TrimSpace(gName) != "" {
			allowed = append(allowed, strings.TrimSpace(gName))
			continue
		}
		if qObj, ok := m["quality"].(map[string]any); ok {
			if qName, _ := qObj["name"].(string); strings.TrimSpace(qName) != "" {
				allowed = append(allowed, strings.TrimSpace(qName))
			}
		}
	}
	if len(allowed) == 0 {
		return nil
	}
	upAllowed, _ := qp["upgradeAllowed"].(bool)
	return &RadarrProfileBuildRequest{
		MinQuality:    allowed[0],
		MaxQuality:    allowed[len(allowed)-1],
		AllowUpgrades: upAllowed,
		SetAsDefault:  isDefault,
	}
}

func toPublicArrConfigForKind(kind string, cfg ArrServerConfig, probe *ArrServerProbeResult) ArrServerPublicConfig {
	pub := ArrServerPublicConfig{
		Enabled:                 cfg.Enabled,
		URL:                     cfg.URL,
		AllowInsecureSSL:        cfg.AllowInsecureSSL,
		HasAPIKey:               strings.TrimSpace(cfg.APIKey) != "",
		DefaultQualityProfileID: cfg.DefaultQualityProfileID,
		DefaultRootFolder:       cfg.DefaultRootFolder,
		ProfileBuilder:          cloneProfileBuilder(cfg.ProfileBuilder),
		Probe:                   probe,
	}
	if strings.EqualFold(kind, "sonarr") {
		pub.GlobalDailyShowLimit = normalizeGlobalDailyLimit(cfg.GlobalDailyShowLimit)
	} else {
		pub.GlobalDailyMovieLimit = normalizeGlobalDailyLimit(cfg.GlobalDailyMovieLimit)
	}
	return pub
}


// --- Radarr & Sonarr Parallel Engine Types & Helpers ---

type arrTagRecord struct {
	ID    int    `json:"id"`
	Label string `json:"label"`
}

type radarrQualityWrapper struct {
	Quality struct {
		ID         int    `json:"id"`
		Name       string `json:"name"`
		Resolution int    `json:"resolution,omitempty"`
	} `json:"quality"`
}

type radarrMovieFileRecord struct {
	ID           int                   `json:"id"`
	Size         int64                 `json:"size,omitempty"`
	RelativePath string                `json:"relativePath,omitempty"`
	Quality      *radarrQualityWrapper `json:"quality,omitempty"`
}

type radarrMovieRecord struct {
	ID               int                    `json:"id"`
	Title            string                 `json:"title"`
	Year             int                    `json:"year"`
	TMDBID           int                    `json:"tmdbId"`
	QualityProfileID int                    `json:"qualityProfileId,omitempty"`
	Monitored        bool                   `json:"monitored"`
	HasFile          bool                   `json:"hasFile"`
	SizeOnDisk       int64                  `json:"sizeOnDisk,omitempty"`
	MovieFile        *radarrMovieFileRecord `json:"movieFile,omitempty"`
	Tags             []int                  `json:"tags,omitempty"`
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
	Runtime         int             `json:"runtime,omitempty"`
	Ratings         json.RawMessage `json:"ratings,omitempty"`
	Images          json.RawMessage `json:"images,omitempty"`
	RemotePoster    string          `json:"remotePoster,omitempty"`
}

type radarrQueueStatusMessage struct {
	Title    string   `json:"title,omitempty"`
	Messages []string `json:"messages,omitempty"`
}

type radarrQueueRecord struct {
	ID                    int                        `json:"id"`
	MovieID               int                        `json:"movieId"`
	Title                 string                     `json:"title"`
	DownloadID            string                     `json:"downloadId"`
	DownloadClient        string                     `json:"downloadClient"`
	Protocol              string                     `json:"protocol"`
	Size                  float64                    `json:"size"`
	SizeLeft              float64                    `json:"sizeleft"`
	Status                string                     `json:"status"`
	TrackedDownloadStatus string                     `json:"trackedDownloadStatus"`
	TrackedDownloadState  string                     `json:"trackedDownloadState"`
	TimeLeft              string                     `json:"timeleft"`
	ErrorMessage          string                     `json:"errorMessage"`
	Quality               *radarrQualityWrapper      `json:"quality,omitempty"`
	StatusMessages        []radarrQueueStatusMessage `json:"statusMessages,omitempty"`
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

func (a *App) lookupRadarrMoviesByTerm(ctx context.Context, trace *RunTrace, cfg ArrServerConfig, term string) ([]radarrLookupMovie, error) {
	q := strings.TrimSpace(term)
	if q == "" {
		return nil, fmt.Errorf("empty Radarr lookup term")
	}
	endpoint := "/api/v3/movie/lookup?term=" + url.QueryEscape(q)
	raw, err := a.arrRequestJSON(ctx, trace, http.MethodGet, "Radarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, endpoint, nil, nil)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []radarrLookupMovie
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, fmt.Errorf("invalid Radarr lookup array JSON: %v", err)
		}
		return list, nil
	}
	var item radarrLookupMovie
	if err := json.Unmarshal(trimmed, &item); err != nil {
		return nil, fmt.Errorf("invalid Radarr lookup JSON: %v", err)
	}
	return []radarrLookupMovie{item}, nil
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

func (a *App) triggerRadarrMoviesSearch(ctx context.Context, trace *RunTrace, cfg ArrServerConfig, radarrMovieID int) error {
	if radarrMovieID <= 0 {
		return fmt.Errorf("invalid radarrMovieID=%d", radarrMovieID)
	}
	payload := map[string]any{
		"name":     "MoviesSearch",
		"movieIds": []int{radarrMovieID},
	}
	return a.arrPostJSON(ctx, trace, "Radarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/command", payload, nil)
}

func (a *App) removeRadarrQueueItemBlocklist(ctx context.Context, trace *RunTrace, cfg ArrServerConfig, queueID int) error {
	return a.removeRadarrQueueItemWithOpts(ctx, trace, cfg, queueID, true, true, false)
}

func (a *App) removeRadarrQueueItemWithOpts(ctx context.Context, trace *RunTrace, cfg ArrServerConfig, queueID int, removeFromClient, blocklist, skipRedownload bool) error {
	if queueID <= 0 {
		return fmt.Errorf("invalid queueID=%d", queueID)
	}
	endpoint := fmt.Sprintf("/api/v3/queue/%d?removeFromClient=%t&blocklist=%t&skipRedownload=%t", queueID, removeFromClient, blocklist, skipRedownload)
	return a.arrDelete(ctx, trace, "Radarr", cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, endpoint)
}

func (a *App) removeRadarrQueueItemsForMovie(ctx context.Context, trace *RunTrace, cfg ArrServerConfig, queueItems []radarrQueueRecord, radarrMovieID int, skipRedownload bool) int {
	if radarrMovieID <= 0 || len(queueItems) == 0 {
		return 0
	}
	removed := 0
	for _, qi := range queueItems {
		if qi.MovieID != radarrMovieID || qi.ID <= 0 {
			continue
		}
		if err := a.removeRadarrQueueItemWithOpts(ctx, trace, cfg, qi.ID, true, true, skipRedownload); err == nil {
			removed++
		} else if trace != nil {
			trace.Warn(fmt.Sprintf("Failed queue/SABnzbd cleanup for movie #%d queueId=%d", radarrMovieID, qi.ID), err.Error())
		}
	}
	return removed
}

func collectRadarrQueueMessages(qi radarrQueueRecord) []string {
	var out []string
	if msg := strings.TrimSpace(qi.ErrorMessage); msg != "" {
		out = append(out, msg)
	}
	for _, sm := range qi.StatusMessages {
		if t := strings.TrimSpace(sm.Title); t != "" {
			out = append(out, t)
		}
		for _, m := range sm.Messages {
			if mt := strings.TrimSpace(m); mt != "" {
				out = append(out, mt)
			}
		}
	}
	return out
}

func isRadarrQueueImportBlocked(qi radarrQueueRecord) (bool, string) {
	tdState := strings.ToLower(strings.TrimSpace(qi.TrackedDownloadState))
	tdStatus := strings.ToLower(strings.TrimSpace(qi.TrackedDownloadStatus))
	stLower := strings.ToLower(strings.TrimSpace(qi.Status))
	msgs := collectRadarrQueueMessages(qi)
	joined := strings.ToLower(strings.Join(msgs, " | "))

	hasImportFailMsg := strings.Contains(joined, "unable to import automatically") ||
		strings.Contains(joined, "manual import required") ||
		strings.Contains(joined, "import failed") ||
		strings.Contains(joined, "no files found") ||
		strings.Contains(joined, "not an upgrade") ||
		strings.Contains(joined, "sample")

	blocked := tdState == "importblocked" ||
		(tdState == "importpending" && (tdStatus == "warning" || tdStatus == "error" || hasImportFailMsg)) ||
		(tdStatus == "warning" && (stLower == "completed" || qi.SizeLeft <= 0 || hasImportFailMsg)) ||
		(tdStatus == "error" && hasImportFailMsg)

	if !blocked {
		return false, ""
	}
	reason := "Downloaded - Unable to Import Automatically"
	if len(msgs) > 0 {
		reason = msgs[0]
	}
	return true, reason
}

func isRadarrQueueActiveDownload(qi radarrQueueRecord) bool {
	tdState := strings.ToLower(strings.TrimSpace(qi.TrackedDownloadState))
	tdStatus := strings.ToLower(strings.TrimSpace(qi.TrackedDownloadStatus))
	stLower := strings.ToLower(strings.TrimSpace(qi.Status))
	if tdState == "importblocked" || tdStatus == "warning" || tdStatus == "error" || stLower == "warning" || stLower == "failed" {
		return false
	}
	if blocked, _ := isRadarrQueueImportBlocked(qi); blocked {
		return false
	}
	return true
}

func jsonNumberToInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	case string:
		i, _ := strconv.Atoi(strings.TrimSpace(n))
		return i
	default:
		return 0
	}
}

func extractRadarrQualityOptions(schemaObj map[string]any) []ArrQualityOption {
	rawItems, ok := schemaObj["items"].([]any)
	if !ok || len(rawItems) == 0 {
		return nil
	}
	out := make([]ArrQualityOption, 0, len(rawItems))
	for _, el := range rawItems {
		m, ok := el.(map[string]any)
		if !ok {
			continue
		}
		grpName, _ := m["name"].(string)
		grpID := jsonNumberToInt(m["id"])
		if strings.TrimSpace(grpName) != "" && grpID > 0 {
			out = append(out, ArrQualityOption{
				ID:      grpID,
				Name:    strings.TrimSpace(grpName),
				IsGroup: true,
			})
			continue
		}
		if qObj, ok := m["quality"].(map[string]any); ok {
			qName, _ := qObj["name"].(string)
			qID := jsonNumberToInt(qObj["id"])
			if strings.TrimSpace(qName) != "" && qID > 0 {
				out = append(out, ArrQualityOption{
					ID:      qID,
					Name:    strings.TrimSpace(qName),
					IsGroup: false,
				})
			}
		}
	}
	return out
}

func matchRadarrQualityItemIndex(items []any, target string) int {
	needle := strings.TrimSpace(target)
	if needle == "" {
		return -1
	}
	needleID, errID := strconv.Atoi(needle)
	for i, el := range items {
		m, ok := el.(map[string]any)
		if !ok {
			continue
		}
		grpName, _ := m["name"].(string)
		grpID := jsonNumberToInt(m["id"])
		if strings.EqualFold(strings.TrimSpace(grpName), needle) || (errID == nil && grpID > 0 && grpID == needleID) {
			return i
		}
		if qObj, ok := m["quality"].(map[string]any); ok {
			qName, _ := qObj["name"].(string)
			qID := jsonNumberToInt(qObj["id"])
			if strings.EqualFold(strings.TrimSpace(qName), needle) || (errID == nil && qID > 0 && qID == needleID) {
				return i
			}
		}
		if subItems, ok := m["items"].([]any); ok {
			for _, sub := range subItems {
				sm, ok := sub.(map[string]any)
				if !ok {
					continue
				}
				if sq, ok := sm["quality"].(map[string]any); ok {
					sqName, _ := sq["name"].(string)
					sqID := jsonNumberToInt(sq["id"])
					if strings.EqualFold(strings.TrimSpace(sqName), needle) || (errID == nil && sqID > 0 && sqID == needleID) {
						return i
					}
				}
			}
		}
	}
	return -1
}

func radarrQualityItemCutoffID(el any) int {
	m, ok := el.(map[string]any)
	if !ok {
		return 0
	}
	if id := jsonNumberToInt(m["id"]); id > 0 {
		return id
	}
	if qObj, ok := m["quality"].(map[string]any); ok {
		return jsonNumberToInt(qObj["id"])
	}
	return 0
}

func setRadarrQualityItemAllowed(el any, allowed bool) {
	m, ok := el.(map[string]any)
	if !ok {
		return
	}
	m["allowed"] = allowed
	if subItems, ok := m["items"].([]any); ok {
		for _, sub := range subItems {
			if sm, ok := sub.(map[string]any); ok {
				sm["allowed"] = allowed
			}
		}
	}
}

// RadarrProfileBuildRequest defines parameters to create or update the "Nexus Automate" Radarr quality profile.
type RadarrProfileBuildRequest struct {
	MinQuality        string `json:"min_quality"`
	MaxQuality        string `json:"max_quality"`
	AllowUpgrades     bool   `json:"allow_upgrades"`
	CopyFromProfileID int    `json:"copy_from_profile_id"`
	SetAsDefault      bool   `json:"set_as_default"`
}

// BuildOrUpdateNexusRadarrProfile constructs or updates the "Nexus Automate" Quality Profile in Radarr.
func (a *App) BuildOrUpdateNexusRadarrProfile(ctx context.Context, req RadarrProfileBuildRequest) (ArrQualityProfile, error) {
	trace := a.StartRunTrace("AUTOMATE", "radarr_profile_builder")
	built, err := a.buildOrUpdateNamedRadarrProfile(ctx, trace, "Nexus Automate", 0, req)
	if err != nil {
		trace.Finish("Failed building Nexus Automate Radarr profile", err)
		return ArrQualityProfile{}, err
	}

	savedCopy := req
	a.mu.Lock()
	a.state.Radarr.ProfileBuilder = &savedCopy
	if req.SetAsDefault && built.ID > 0 {
		a.state.Radarr.DefaultQualityProfileID = built.ID
	}
	a.cacheEpoch++
	rawState, serErr := a.serializeStateLocked()
	a.mu.Unlock()
	if serErr == nil {
		_ = a.writeSerializedState(rawState)
	}

	a.writeLog("INFO", "AUTOMATE", fmt.Sprintf("Built Radarr quality profile %q (id=%d, min=%s, max=%s, upgrades=%v, copy_from=%d, default=%v)", built.Name, built.ID, req.MinQuality, req.MaxQuality, req.AllowUpgrades, req.CopyFromProfileID, req.SetAsDefault), "")
	trace.Finish(fmt.Sprintf("Saved Radarr quality profile %q (id=%d)", built.Name, built.ID), nil)
	return built, nil
}

// buildOrUpdateNamedRadarrProfile creates or updates a named Radarr Quality Profile using Radarr's schema.
func (a *App) buildOrUpdateNamedRadarrProfile(ctx context.Context, trace *RunTrace, profileName string, existingProfileID int, req RadarrProfileBuildRequest) (ArrQualityProfile, error) {
	a.mu.RLock()
	radarrCfg := a.state.Radarr
	a.mu.RUnlock()

	targetName := strings.TrimSpace(profileName)
	if targetName == "" {
		return ArrQualityProfile{}, fmt.Errorf("profile name is required")
	}
	if NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" {
		return ArrQualityProfile{}, fmt.Errorf("Radarr URL and API key must be configured")
	}

	var schema map[string]any
	if err := a.arrGetJSON(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, "/api/v3/qualityprofile/schema", &schema); err != nil {
		return ArrQualityProfile{}, err
	}
	var existingProfiles []map[string]any
	if err := a.arrGetJSON(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, "/api/v3/qualityprofile", &existingProfiles); err != nil {
		return ArrQualityProfile{}, err
	}
	var customFormats []map[string]any
	_ = a.arrGetJSON(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, "/api/v3/customformat", &customFormats)

	items, ok := schema["items"].([]any)
	if !ok || len(items) == 0 {
		return ArrQualityProfile{}, fmt.Errorf("Radarr quality profile schema contains no quality items")
	}

	minIdx := matchRadarrQualityItemIndex(items, req.MinQuality)
	maxIdx := matchRadarrQualityItemIndex(items, req.MaxQuality)
	if minIdx < 0 || maxIdx < 0 {
		return ArrQualityProfile{}, fmt.Errorf("could not find quality min=%q max=%q in Radarr schema", req.MinQuality, req.MaxQuality)
	}
	loIdx, hiIdx := minIdx, maxIdx
	if loIdx > hiIdx {
		loIdx, hiIdx = hiIdx, loIdx
	}
	for i := range items {
		setRadarrQualityItemAllowed(items[i], i >= loIdx && i <= hiIdx)
	}

	cutoffIdx := minIdx
	if req.AllowUpgrades {
		cutoffIdx = maxIdx
	}
	cutoffID := radarrQualityItemCutoffID(items[cutoffIdx])

	payload := make(map[string]any, len(schema)+4)
	for k, v := range schema {
		if k == "id" {
			continue
		}
		payload[k] = v
	}
	payload["name"] = targetName
	payload["upgradeAllowed"] = req.AllowUpgrades
	payload["cutoff"] = cutoffID
	payload["items"] = items

	if req.CopyFromProfileID > 0 {
		var src map[string]any
		for _, ep := range existingProfiles {
			if jsonNumberToInt(ep["id"]) == req.CopyFromProfileID {
				src = ep
				break
			}
		}
		if src == nil {
			return ArrQualityProfile{}, fmt.Errorf("source Radarr quality profile #%d not found", req.CopyFromProfileID)
		}
		for _, field := range []string{"formatItems", "minFormatScore", "cutoffFormatScore", "minUpgradeFormatScore", "language"} {
			if val, exists := src[field]; exists && val != nil {
				rawVal, _ := json.Marshal(val)
				var cloned any
				if json.Unmarshal(rawVal, &cloned) == nil {
					payload[field] = cloned
				}
			}
		}
	} else if len(customFormats) > 0 {
		var existingCFItems []any
		if rawList, ok := payload["formatItems"].([]any); ok {
			existingCFItems = rawList
		}
		presentCF := make(map[int]bool, len(existingCFItems))
		for _, item := range existingCFItems {
			if m, ok := item.(map[string]any); ok {
				if fid := jsonNumberToInt(m["format"]); fid > 0 {
					presentCF[fid] = true
				}
			}
		}
		for _, cf := range customFormats {
			fid := jsonNumberToInt(cf["id"])
			fname, _ := cf["name"].(string)
			if fid > 0 && !presentCF[fid] {
				existingCFItems = append(existingCFItems, map[string]any{
					"format": fid,
					"name":   fname,
					"score":  0,
				})
				presentCF[fid] = true
			}
		}
		payload["formatItems"] = existingCFItems
	}

	existingID := 0
	if existingProfileID > 0 {
		for _, ep := range existingProfiles {
			if jsonNumberToInt(ep["id"]) == existingProfileID {
				existingID = existingProfileID
				break
			}
		}
	}
	if existingID == 0 {
		for _, ep := range existingProfiles {
			name, _ := ep["name"].(string)
			if strings.EqualFold(strings.TrimSpace(name), targetName) {
				existingID = jsonNumberToInt(ep["id"])
				break
			}
		}
	}

	var savedObj map[string]any
	if existingID > 0 {
		payload["id"] = existingID
		ep := fmt.Sprintf("/api/v3/qualityprofile/%d", existingID)
		if err := a.arrPutJSON(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, ep, payload, &savedObj); err != nil {
			return ArrQualityProfile{}, err
		}
	} else {
		if err := a.arrPostJSON(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, "/api/v3/qualityprofile", payload, &savedObj); err != nil {
			return ArrQualityProfile{}, err
		}
	}

	savedID := jsonNumberToInt(savedObj["id"])
	if savedID <= 0 {
		savedID = existingID
	}
	savedName, _ := savedObj["name"].(string)
	if strings.TrimSpace(savedName) == "" {
		savedName = targetName
	}
	built := ArrQualityProfile{ID: savedID, Name: savedName}

	var refreshedProfiles []ArrQualityProfile
	if err := a.arrGetJSON(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, "/api/v3/qualityprofile", &refreshedProfiles); err == nil {
		a.arrProbeMu.Lock()
		if a.radarrProbe != nil {
			a.radarrProbe.QualityProfiles = refreshedProfiles
		}
		a.arrProbeMu.Unlock()
	}

	return built, nil
}

// DeleteRadarrQualityProfileIfUnused deletes a custom Radarr quality profile if no movies, rules, or other presets reference it.
func (a *App) DeleteRadarrQualityProfileIfUnused(ctx context.Context, trace *RunTrace, profileID int, excludePresetID string) (bool, string, error) {
	if profileID <= 0 {
		return false, "", nil
	}
	a.mu.RLock()
	radarrCfg := a.state.Radarr
	if radarrCfg.DefaultQualityProfileID == profileID {
		a.mu.RUnlock()
		return false, "used as default Radarr profile", nil
	}
	for _, r := range a.state.Rules {
		if r != nil && r.AutomateQualityProfileID == profileID {
			a.mu.RUnlock()
			return false, fmt.Sprintf("used by Automate list #%d", r.ListID), nil
		}
	}
	for _, p := range a.state.NexusTalk.Presets {
		if p.ID != excludePresetID && p.RadarrProfileID == profileID {
			a.mu.RUnlock()
			return false, fmt.Sprintf("used by preset %q", p.Name), nil
		}
	}
	a.mu.RUnlock()

	if NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" {
		return false, "Radarr is not configured", nil
	}
	movies, err := a.fetchRadarrMoviesAll(ctx, trace, radarrCfg)
	if err != nil {
		return false, "", err
	}
	for _, m := range movies {
		if m.QualityProfileID == profileID {
			return false, fmt.Sprintf("used by movie %q in Radarr", m.Title), nil
		}
	}
	ep := fmt.Sprintf("/api/v3/qualityprofile/%d", profileID)
	if err := a.arrDelete(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, ep); err != nil {
		return false, "", err
	}
	var refreshedProfiles []ArrQualityProfile
	if err := a.arrGetJSON(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, "/api/v3/qualityprofile", &refreshedProfiles); err == nil {
		a.arrProbeMu.Lock()
		if a.radarrProbe != nil {
			a.radarrProbe.QualityProfiles = refreshedProfiles
		}
		a.arrProbeMu.Unlock()
	}
	return true, "", nil
}

