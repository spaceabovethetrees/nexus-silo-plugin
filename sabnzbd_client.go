package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	sabnzbdClientSuffixTalk     = " [Nexus Talk]"
	sabnzbdClientSuffixAutomate = " [Nexus Automate]"
)

// SABnzbdQueueSlot describes an active or queued item returned by SABnzbd mode=queue.
type SABnzbdQueueSlot struct {
	NzoID      string   `json:"nzo_id"`
	Index      int      `json:"index"`
	QueuePos   int      `json:"queue_pos"`
	Status     string   `json:"status"`
	Priority   string   `json:"priority"`
	Filename   string   `json:"filename"`
	Category   string   `json:"cat"`
	MB         float64  `json:"mb"`
	MBLeft     float64  `json:"mbleft"`
	Percentage float64  `json:"percentage"`
	TimeLeft   string   `json:"timeleft"`
	Labels     []string `json:"labels,omitempty"`
}

// SABnzbdHistorySlot describes a post-processing or completed/failed item returned by SABnzbd mode=history.
type SABnzbdHistorySlot struct {
	NzoID       string `json:"nzo_id"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	FailMessage string `json:"fail_message"`
	Category    string `json:"category"`
	Completed   int64  `json:"completed"`
}

// NormalizeSABnzbdURL normalizes a SABnzbd base URL and trims any trailing /api segment.
func NormalizeSABnzbdURL(raw string) string {
	clean := NormalizeArrURL(raw)
	if clean == "" {
		return ""
	}
	if strings.HasSuffix(strings.ToLower(clean), "/api") {
		clean = strings.TrimRight(clean[:len(clean)-4], "/")
	}
	return clean
}

func (a *App) setSABnzbdProbeResult(res *SABnzbdProbeResult) {
	a.arrProbeMu.Lock()
	defer a.arrProbeMu.Unlock()
	a.sabnzbdProbeAttempted = true
	a.sabnzbdProbe = res
}

func (a *App) getSABnzbdProbeResult() *SABnzbdProbeResult {
	a.arrProbeMu.RLock()
	defer a.arrProbeMu.RUnlock()
	if a.sabnzbdProbe == nil {
		return nil
	}
	cp := *a.sabnzbdProbe
	return &cp
}

func (a *App) publicSABnzbdConfigLocked() SABnzbdPublicConfig {
	cleanURL := NormalizeSABnzbdURL(a.state.SABnzbd.URL)
	var probe *SABnzbdProbeResult
	a.arrProbeMu.RLock()
	if a.sabnzbdProbe != nil {
		cp := *a.sabnzbdProbe
		probe = &cp
	}
	a.arrProbeMu.RUnlock()
	return SABnzbdPublicConfig{
		Enabled:           a.state.SABnzbd.Enabled,
		URL:               cleanURL,
		AllowInsecureSSL:  a.state.SABnzbd.AllowInsecureSSL,
		HasAPIKey:         strings.TrimSpace(a.state.SABnzbd.APIKey) != "",
		ThreeTierPriority: a.state.SABnzbd.IsThreeTierPriorityEnabled(),
		Probe:             probe,
	}
}

func sanitizeSABnzbdFloat(v any) float64 {
	switch tv := v.(type) {
	case float64:
		return tv
	case int:
		return float64(tv)
	case string:
		s := strings.TrimSpace(strings.TrimSuffix(tv, "%"))
		if s == "" {
			return 0
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f
		}
	}
	return 0
}

func sanitizeSABnzbdString(v any) string {
	switch tv := v.(type) {
	case string:
		return strings.TrimSpace(tv)
	case float64:
		return strconv.FormatFloat(tv, 'f', -1, 64)
	case int:
		return strconv.Itoa(tv)
	}
	return ""
}

func (a *App) sabnzbdRequestJSON(ctx context.Context, trace *RunTrace, cfg SABnzbdServerConfig, params url.Values) (map[string]any, error) {
	cleanBase := NormalizeSABnzbdURL(cfg.URL)
	if cleanBase == "" {
		return nil, fmt.Errorf("SABnzbd URL is required")
	}
	apiKey := strings.TrimSpace(cfg.APIKey)
	if apiKey == "" {
		return nil, fmt.Errorf("SABnzbd API key is required")
	}

	q := url.Values{}
	for k, vals := range params {
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	q.Set("apikey", apiKey)
	q.Set("output", "json")

	target := cleanBase + "/api?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("SABnzbd request build failed: %s", sanitizeCredentialError(err.Error(), apiKey))
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "nexus-silo-plugin/"+a.effectivePluginVersion())

	cli := a.buildArrHTTPClient(cfg.AllowInsecureSSL)
	modeName := strings.TrimSpace(q.Get("mode"))
	start := time.Now()
	resp, err := cli.Do(req)
	durMs := time.Since(start).Milliseconds()
	if err != nil {
		cleanErr := fmt.Errorf("%s", maskSecretsWithKnown(sanitizeCredentialError(err.Error(), apiKey), a.activeSecrets()))
		if trace != nil {
			trace.APICall("SABNZBD", http.MethodGet, "/api?mode="+modeName, 0, durMs, cleanErr)
		}
		return nil, cleanErr
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if readErr != nil {
		cleanErr := fmt.Errorf("%s", maskSecretsWithKnown(sanitizeCredentialError(readErr.Error(), apiKey), a.activeSecrets()))
		if trace != nil {
			trace.APICall("SABNZBD", http.MethodGet, "/api?mode="+modeName, resp.StatusCode, durMs, cleanErr)
		}
		return nil, cleanErr
	}

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		apiErr := fmt.Errorf("HTTP %d: Invalid SABnzbd API key", resp.StatusCode)
		if trace != nil {
			trace.APICall("SABNZBD", http.MethodGet, "/api?mode="+modeName, resp.StatusCode, durMs, apiErr)
		}
		return nil, apiErr
	}
	if resp.StatusCode >= 400 {
		apiErr := fmt.Errorf("HTTP %d from SABnzbd mode=%s", resp.StatusCode, modeName)
		if trace != nil {
			trace.APICall("SABNZBD", http.MethodGet, "/api?mode="+modeName, resp.StatusCode, durMs, apiErr)
		}
		return nil, apiErr
	}

	var parsed map[string]any
	if len(body) > 0 {
		if err := json.Unmarshal(body, &parsed); err != nil {
			parseErr := fmt.Errorf("invalid SABnzbd JSON response: %s", maskSecretsWithKnown(err.Error(), a.activeSecrets()))
			if trace != nil {
				trace.APICall("SABNZBD", http.MethodGet, "/api?mode="+modeName, resp.StatusCode, durMs, parseErr)
			}
			return nil, parseErr
		}
		if errText, ok := parsed["error"].(string); ok && strings.TrimSpace(errText) != "" {
			cleanErr := fmt.Errorf("SABnzbd error: %s", maskSecretsWithKnown(sanitizeCredentialError(errText, apiKey), a.activeSecrets()))
			if trace != nil {
				trace.APICall("SABNZBD", http.MethodGet, "/api?mode="+modeName, resp.StatusCode, durMs, cleanErr)
			}
			return nil, cleanErr
		}
	}
	if trace != nil {
		trace.APICall("SABNZBD", http.MethodGet, "/api?mode="+modeName, resp.StatusCode, durMs, nil)
	}
	return parsed, nil
}

// TestSABnzbdConnection probes SABnzbd version and live queue status.
func (a *App) TestSABnzbdConnection(ctx context.Context, cfg SABnzbdServerConfig) (*SABnzbdProbeResult, error) {
	trace := a.StartRunTrace("SABNZBD", "probe")
	cleanURL := NormalizeSABnzbdURL(cfg.URL)
	apiKey := strings.TrimSpace(cfg.APIKey)
	nowStr := a.nowUTC().Format(time.RFC3339)

	if cleanURL == "" || apiKey == "" {
		res := &SABnzbdProbeResult{
			Connected: false,
			URL:       cleanURL,
			CheckedAt: nowStr,
			Error:     "SABnzbd URL and API key are required",
		}
		a.setSABnzbdProbeResult(res)
		trace.Finish("SABnzbd probe skipped: missing credentials", fmt.Errorf("%s", res.Error))
		return res, fmt.Errorf("%s", res.Error)
	}

	verParams := url.Values{"mode": {"version"}}
	verObj, err := a.sabnzbdRequestJSON(ctx, trace, cfg, verParams)
	if err != nil {
		res := &SABnzbdProbeResult{
			Connected: false,
			URL:       cleanURL,
			CheckedAt: nowStr,
			Error:     sanitizeCredentialError(err.Error(), apiKey),
		}
		a.setSABnzbdProbeResult(res)
		trace.Finish("SABnzbd probe failed", err)
		return res, err
	}
	version := sanitizeSABnzbdString(verObj["version"])

	qParams := url.Values{"mode": {"queue"}, "limit": {"200"}}
	qObj, err := a.sabnzbdRequestJSON(ctx, trace, cfg, qParams)
	if err != nil {
		res := &SABnzbdProbeResult{
			Connected: false,
			URL:       cleanURL,
			Version:   version,
			CheckedAt: nowStr,
			Error:     sanitizeCredentialError(err.Error(), apiKey),
		}
		a.setSABnzbdProbeResult(res)
		trace.Finish("SABnzbd queue probe failed", err)
		return res, err
	}

	res := &SABnzbdProbeResult{
		Connected: true,
		URL:       cleanURL,
		Version:   version,
		CheckedAt: nowStr,
	}
	if qMap, ok := qObj["queue"].(map[string]any); ok {
		if paused, okBool := qMap["paused"].(bool); okBool {
			res.QueuePaused = paused
		}
		res.Speed = sanitizeSABnzbdString(qMap["speed"])
		res.SizeLeft = sanitizeSABnzbdString(qMap["sizeleft"])
		res.QueueCount = int(sanitizeSABnzbdFloat(qMap["noofslots_total"]))
		if slots, okSlots := qMap["slots"].([]any); okSlots {
			if res.QueueCount == 0 {
				res.QueueCount = len(slots)
			}
			for _, rawSlot := range slots {
				if sm, okS := rawSlot.(map[string]any); okS {
					st := strings.TrimSpace(sanitizeSABnzbdString(sm["status"]))
					if strings.EqualFold(st, "Paused") {
						res.PausedCount++
					}
				}
			}
		}
	}

	a.setSABnzbdProbeResult(res)
	trace.Finish(fmt.Sprintf("Connected to SABnzbd v%s (%d queue items)", res.Version, res.QueueCount), nil)
	return res, nil
}

func validateSABnzbdCredential(ctx context.Context, a *App, secret string) error {
	a.mu.RLock()
	cfg := a.state.SABnzbd
	a.mu.RUnlock()
	if !cfg.Enabled || NormalizeSABnzbdURL(cfg.URL) == "" || strings.TrimSpace(secret) == "" {
		return fmt.Errorf("SABnzbd is not enabled or configured")
	}
	cfg.APIKey = secret
	_, err := a.TestSABnzbdConnection(ctx, cfg)
	return err
}

// FetchSABnzbdQueueAndHistory fetches live queue slots and recent history items from SABnzbd.
func (a *App) FetchSABnzbdQueueAndHistory(ctx context.Context, cfg SABnzbdServerConfig) ([]SABnzbdQueueSlot, []SABnzbdHistorySlot, error) {
	if !cfg.Enabled || NormalizeSABnzbdURL(cfg.URL) == "" || strings.TrimSpace(cfg.APIKey) == "" {
		return nil, nil, fmt.Errorf("SABnzbd is not enabled or configured")
	}

	qObj, err := a.sabnzbdRequestJSON(ctx, nil, cfg, url.Values{"mode": {"queue"}, "limit": {"250"}})
	if err != nil {
		return nil, nil, err
	}

	var queueSlots []SABnzbdQueueSlot
	if qMap, ok := qObj["queue"].(map[string]any); ok {
		if rawSlots, okSlots := qMap["slots"].([]any); okSlots {
			queueSlots = make([]SABnzbdQueueSlot, 0, len(rawSlots))
			for idx, raw := range rawSlots {
				sm, okM := raw.(map[string]any)
				if !okM {
					continue
				}
				slotIdx := int(sanitizeSABnzbdFloat(sm["index"]))
				if slotIdx < 0 {
					slotIdx = idx
				}
				var labels []string
				if rawLabels, okL := sm["labels"].([]any); okL {
					for _, lb := range rawLabels {
						if ls := strings.TrimSpace(sanitizeSABnzbdString(lb)); ls != "" {
							labels = append(labels, ls)
						}
					}
				}
				queueSlots = append(queueSlots, SABnzbdQueueSlot{
					NzoID:      sanitizeSABnzbdString(sm["nzo_id"]),
					Index:      slotIdx,
					QueuePos:   idx + 1,
					Status:     sanitizeSABnzbdString(sm["status"]),
					Priority:   sanitizeSABnzbdString(sm["priority"]),
					Filename:   sanitizeSABnzbdString(sm["filename"]),
					Category:   sanitizeSABnzbdString(sm["cat"]),
					MB:         sanitizeSABnzbdFloat(sm["mb"]),
					MBLeft:     sanitizeSABnzbdFloat(sm["mbleft"]),
					Percentage: sanitizeSABnzbdFloat(sm["percentage"]),
					TimeLeft:   sanitizeSABnzbdString(sm["timeleft"]),
					Labels:     labels,
				})
			}
		}
	}

	hObj, err := a.sabnzbdRequestJSON(ctx, nil, cfg, url.Values{"mode": {"history"}, "limit": {"100"}})
	if err != nil {
		return queueSlots, nil, nil // non-fatal if history call blips while queue succeeded
	}

	var histSlots []SABnzbdHistorySlot
	if hMap, ok := hObj["history"].(map[string]any); ok {
		if rawSlots, okSlots := hMap["slots"].([]any); okSlots {
			histSlots = make([]SABnzbdHistorySlot, 0, len(rawSlots))
			for _, raw := range rawSlots {
				sm, okM := raw.(map[string]any)
				if !okM {
					continue
				}
				histSlots = append(histSlots, SABnzbdHistorySlot{
					NzoID:       sanitizeSABnzbdString(sm["nzo_id"]),
					Name:        sanitizeSABnzbdString(sm["name"]),
					Status:      sanitizeSABnzbdString(sm["status"]),
					FailMessage: sanitizeSABnzbdString(sm["fail_message"]),
					Category:    sanitizeSABnzbdString(sm["category"]),
					Completed:   int64(sanitizeSABnzbdFloat(sm["completed"])),
				})
			}
		}
	}

	return queueSlots, histSlots, nil
}

// SetSABnzbdQueuePriority sets priority on a specific SABnzbd queue nzo_id ("force", "high", "normal", "low").
func (a *App) SetSABnzbdQueuePriority(ctx context.Context, cfg SABnzbdServerConfig, nzoID string, priority string) error {
	cleanID := strings.TrimSpace(nzoID)
	if cleanID == "" {
		return fmt.Errorf("nzo_id is required")
	}
	prioCode := "0"
	switch strings.ToLower(strings.TrimSpace(priority)) {
	case "force", "2":
		prioCode = "2"
	case "high", "1":
		prioCode = "1"
	case "normal", "0":
		prioCode = "0"
	case "low", "-1":
		prioCode = "-1"
	default:
		return fmt.Errorf("unsupported SABnzbd priority %q", priority)
	}
	_, err := a.sabnzbdRequestJSON(ctx, nil, cfg, url.Values{
		"mode":   {"queue"},
		"name":   {"priority"},
		"value":  {cleanID},
		"value2": {prioCode},
	})
	return err
}

// PauseSABnzbdItems pauses ONLY the provided Nexus-owned SABnzbd nzo_ids. Never touches personal downloads.
func (a *App) PauseSABnzbdItems(ctx context.Context, cfg SABnzbdServerConfig, nzoIDs []string) (int, error) {
	if len(nzoIDs) == 0 {
		return 0, nil
	}
	paused := 0
	var lastErr error
	seen := make(map[string]bool, len(nzoIDs))
	for _, id := range nzoIDs {
		clean := strings.TrimSpace(id)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		if _, err := a.sabnzbdRequestJSON(ctx, nil, cfg, url.Values{
			"mode":  {"queue"},
			"name":  {"pause"},
			"value": {clean},
		}); err != nil {
			lastErr = err
		} else {
			paused++
		}
	}
	return paused, lastErr
}

// ResumeSABnzbdItems resumes ONLY the provided Nexus-paused SABnzbd nzo_ids.
func (a *App) ResumeSABnzbdItems(ctx context.Context, cfg SABnzbdServerConfig, nzoIDs []string) (int, error) {
	if len(nzoIDs) == 0 {
		return 0, nil
	}
	resumed := 0
	var lastErr error
	seen := make(map[string]bool, len(nzoIDs))
	for _, id := range nzoIDs {
		clean := strings.TrimSpace(id)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		if _, err := a.sabnzbdRequestJSON(ctx, nil, cfg, url.Values{
			"mode":  {"queue"},
			"name":  {"resume"},
			"value": {clean},
		}); err != nil {
			lastErr = err
		} else {
			resumed++
		}
	}
	return resumed, lastErr
}

// classifySABnzbdSlotState normalizes SABnzbd queue/history status and reports whether the 45m stall timer must pause.
func classifySABnzbdSlotState(status string, pausedByFailSafe bool) (stallTimerPaused bool, canonicalStatus string, isDownloading bool) {
	low := strings.ToLower(strings.TrimSpace(status))
	switch low {
	case "queued":
		return true, "Queued", false
	case "paused":
		if pausedByFailSafe {
			return true, "Paused (Fail-Safe)", false
		}
		return true, "Paused", false
	case "verifying", "checking":
		return true, "Verifying", false
	case "repairing":
		return true, "Repairing", false
	case "extracting", "unpacking":
		return true, "Extracting", false
	case "moving":
		return true, "Moving", false
	case "downloading", "fetching":
		return false, "Downloading", true
	default:
		if low == "" {
			return false, "", false
		}
		return false, strings.Title(low), true
	}
}

func isSABnzbdHistoryExplicitFailure(h SABnzbdHistorySlot) (bool, string) {
	st := strings.ToLower(strings.TrimSpace(h.Status))
	msg := strings.ToLower(strings.TrimSpace(h.FailMessage))
	if st == "failed" {
		if strings.TrimSpace(h.FailMessage) != "" {
			return true, strings.TrimSpace(h.FailMessage)
		}
		return true, "SABnzbd history reported download failure"
	}
	for _, kw := range []string{"missing articles", "encrypted", "unpack failed", "aborted", "verification failed", "par2 failed", "out of space"} {
		if strings.Contains(msg, kw) {
			return true, strings.TrimSpace(h.FailMessage)
		}
	}
	return false, ""
}

func isSABnzbdDownloadClient(dc map[string]any) bool {
	impl, _ := dc["implementation"].(string)
	implName, _ := dc["implementationName"].(string)
	contract, _ := dc["configContract"].(string)
	return strings.EqualFold(strings.TrimSpace(impl), "Sabnzbd") ||
		strings.EqualFold(strings.TrimSpace(implName), "SABnzbd") ||
		strings.Contains(strings.ToLower(contract), "sabnzbd")
}

func cloneDownloadClientResource(src map[string]any) map[string]any {
	raw, _ := json.Marshal(src)
	var cp map[string]any
	_ = json.Unmarshal(raw, &cp)
	return cp
}

func downloadClientTagIDs(dc map[string]any) []int {
	rawTags, ok := dc["tags"].([]any)
	if !ok {
		return nil
	}
	out := make([]int, 0, len(rawTags))
	for _, tv := range rawTags {
		if id := jsonNumberToInt(tv); id > 0 {
			out = append(out, id)
		}
	}
	return out
}

func containsIntID(list []int, target int) bool {
	if target <= 0 {
		return false
	}
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}

func sabnzbdArrPriorityCode(tier string) int {
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case "force":
		return 2
	case "high":
		return 1
	case "low":
		return -1
	default:
		return 0 // Normal
	}
}

func setArrDownloadClientPriorityFields(dc map[string]any, tier string) bool {
	changed := false
	fields, ok := dc["fields"].([]any)
	if !ok {
		return false
	}
	targetLower := strings.ToLower(strings.TrimSpace(tier)) // "high", "normal", "low"
	targetCode := sabnzbdArrPriorityCode(tier)
	for _, rawField := range fields {
		fm, okM := rawField.(map[string]any)
		if !okM {
			continue
		}
		fname, _ := fm["name"].(string)
		switch fname {
		case "recentMoviePriority", "olderMoviePriority", "recentTvPriority", "olderTvPriority", "recentPriority", "olderPriority":
			// Respect string vs integer schema option type if selectOptions present or existing value is string
			var desired any = targetCode
			if opts, okOpts := fm["selectOptions"].([]any); okOpts && len(opts) > 0 {
				for _, optRaw := range opts {
					om, okOM := optRaw.(map[string]any)
					if !okOM {
						continue
					}
					oname, _ := om["name"].(string)
					if strings.EqualFold(strings.TrimSpace(oname), targetLower) {
						desired = om["value"]
						break
					}
				}
			} else if strVal, okStr := fm["value"].(string); okStr {
				if _, parseErr := strconv.Atoi(strings.TrimSpace(strVal)); parseErr != nil {
					desired = targetLower
				}
			}
			curRaw, _ := json.Marshal(fm["value"])
			nextRaw, _ := json.Marshal(desired)
			if string(curRaw) != string(nextRaw) {
				fm["value"] = desired
				changed = true
			}
		}
	}
	return changed
}

func setArrDownloadClientPriorityValue(dc map[string]any, clientPriority int) bool {
	cur := jsonNumberToInt(dc["priority"])
	if cur != clientPriority {
		dc["priority"] = clientPriority
		return true
	}
	return false
}

// Reconcile3TierPriority synchronizes Radarr & Sonarr SABnzbd download clients and active Nexus SABnzbd queue priorities.
func (a *App) Reconcile3TierPriority(ctx context.Context) error {
	a.mu.RLock()
	sabCfg := a.state.SABnzbd
	radarrCfg := a.state.Radarr
	sonarrCfg := a.state.Sonarr
	enabled := sabCfg.IsThreeTierPriorityEnabled()
	ordersCopy := append([]AutomateOrderRecord(nil), a.state.AutomateOrders...)
	a.mu.RUnlock()

	trace := a.StartRunTrace("SABNZBD", "reconcile_3tier_priority")
	var firstErr error

	syncArrServer := func(serviceName string, cfg ArrServerConfig) {
		if !cfg.Enabled || NormalizeArrURL(cfg.URL) == "" || strings.TrimSpace(cfg.APIKey) == "" {
			return
		}
		var clients []map[string]any
		if err := a.arrGetJSON(ctx, trace, serviceName, cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/downloadclient", &clients); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return
		}

		// Collect SABnzbd clients
		var sabClients []map[string]any
		for _, dc := range clients {
			if isSABnzbdDownloadClient(dc) {
				sabClients = append(sabClients, dc)
			}
		}
		if len(sabClients) == 0 {
			return
		}

		var tags []arrTagRecord
		_ = a.arrGetJSON(ctx, trace, serviceName, cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/tag", &tags)
		tagByLabel := make(map[string]int, len(tags))
		for _, tg := range tags {
			tagByLabel[strings.ToLower(strings.TrimSpace(tg.Label))] = tg.ID
		}
		talkTagID := tagByLabel[strings.ToLower(NexusTalkTagLabel)]
		automateTagID := tagByLabel[strings.ToLower(AutomateTagLabel)]

		var primaryClient, talkClone, automateClone map[string]any
		for _, dc := range sabClients {
			name, _ := dc["name"].(string)
			dcTags := downloadClientTagIDs(dc)
			isTalk := strings.HasSuffix(name, sabnzbdClientSuffixTalk) || containsIntID(dcTags, talkTagID)
			isAutomate := strings.HasSuffix(name, sabnzbdClientSuffixAutomate) || containsIntID(dcTags, automateTagID)
			switch {
			case isTalk && talkClone == nil:
				talkClone = dc
			case isAutomate && automateClone == nil:
				automateClone = dc
			case !isTalk && !isAutomate && primaryClient == nil:
				primaryClient = dc
			}
		}
		if primaryClient == nil {
			primaryClient = sabClients[0]
		}
		primaryName, _ := primaryClient["name"].(string)
		if strings.TrimSpace(primaryName) == "" {
			primaryName = "SABnzbd"
		}

		if !enabled {
			// Delete managed clones and restore primary client recent/older priorities to Normal.
			for _, clone := range []map[string]any{talkClone, automateClone} {
				if clone == nil {
					continue
				}
				cid := jsonNumberToInt(clone["id"])
				if cid > 0 {
					ep := fmt.Sprintf("/api/v3/downloadclient/%d", cid)
					if err := a.arrDelete(ctx, trace, serviceName, cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, ep); err != nil && firstErr == nil {
						firstErr = err
					}
				}
			}
			updatedPrimary := cloneDownloadClientResource(primaryClient)
			changed := setArrDownloadClientPriorityFields(updatedPrimary, "normal")
			if changed {
				pid := jsonNumberToInt(updatedPrimary["id"])
				if pid > 0 {
					ep := fmt.Sprintf("/api/v3/downloadclient/%d", pid)
					if err := a.arrPutJSON(ctx, trace, serviceName, cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, ep, updatedPrimary, nil); err != nil && firstErr == nil {
						firstErr = err
					}
				}
			}
			return
		}

		// Ensure nexus-talk & nexus-automate tags exist.
		if talkTagID <= 0 {
			if id, err := a.ensureArrTag(ctx, trace, serviceName, cfg, NexusTalkTagLabel); err == nil {
				talkTagID = id
			} else if firstErr == nil {
				firstErr = err
				return
			}
		}
		if automateTagID <= 0 {
			if id, err := a.ensureArrTag(ctx, trace, serviceName, cfg, AutomateTagLabel); err == nil {
				automateTagID = id
			} else if firstErr == nil {
				firstErr = err
				return
			}
		}

		// 1) Update primary untagged client: clientPriority=3, recent/older=High
		updatedPrimary := cloneDownloadClientResource(primaryClient)
		primaryChanged := setArrDownloadClientPriorityValue(updatedPrimary, 3)
		if setArrDownloadClientPriorityFields(updatedPrimary, "high") {
			primaryChanged = true
		}
		if primaryChanged {
			if pid := jsonNumberToInt(updatedPrimary["id"]); pid > 0 {
				ep := fmt.Sprintf("/api/v3/downloadclient/%d", pid)
				if err := a.arrPutJSON(ctx, trace, serviceName, cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, ep, updatedPrimary, nil); err != nil && firstErr == nil {
					firstErr = err
				}
			}
		}

		// 2) Create or update tag-scoped clones inheriting host/port/apiKey/useSsl/category from primary
		upsertClone := func(existing map[string]any, suffix string, tagID, clientPrio int, tier string) {
			desiredName := strings.TrimSuffix(strings.TrimSuffix(primaryName, sabnzbdClientSuffixTalk), sabnzbdClientSuffixAutomate) + suffix
			if existing != nil {
				payload := cloneDownloadClientResource(primaryClient)
				payload["id"] = jsonNumberToInt(existing["id"])
				payload["name"] = desiredName
				payload["enable"] = true
				payload["tags"] = []int{tagID}
				setArrDownloadClientPriorityValue(payload, clientPrio)
				setArrDownloadClientPriorityFields(payload, tier)
				cid := jsonNumberToInt(existing["id"])
				if cid > 0 {
					ep := fmt.Sprintf("/api/v3/downloadclient/%d", cid)
					if err := a.arrPutJSON(ctx, trace, serviceName, cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, ep, payload, nil); err != nil && firstErr == nil {
						firstErr = err
					}
				}
				return
			}
			payload := cloneDownloadClientResource(primaryClient)
			delete(payload, "id")
			payload["name"] = desiredName
			payload["enable"] = true
			payload["tags"] = []int{tagID}
			setArrDownloadClientPriorityValue(payload, clientPrio)
			setArrDownloadClientPriorityFields(payload, tier)
			if err := a.arrPostJSON(ctx, trace, serviceName, cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/downloadclient", payload, nil); err != nil && firstErr == nil {
				firstErr = err
			}
		}

		upsertClone(talkClone, sabnzbdClientSuffixTalk, talkTagID, 2, "normal")
		upsertClone(automateClone, sabnzbdClientSuffixAutomate, automateTagID, 1, "low")
	}

	syncArrServer("Radarr", radarrCfg)
	syncArrServer("Sonarr", sonarrCfg)

	// Reconcile live SABnzbd queue items for tracked Nexus orders when 3-tier priority is ON
	if enabled && sabCfg.Enabled && NormalizeSABnzbdURL(sabCfg.URL) != "" && strings.TrimSpace(sabCfg.APIKey) != "" {
		if slots, _, qErr := a.FetchSABnzbdQueueAndHistory(ctx, sabCfg); qErr == nil && len(slots) > 0 {
			orderByNzo := make(map[string]AutomateOrderRecord, len(ordersCopy))
			for _, ord := range ordersCopy {
				if isAutomateOrderActiveStatus(ord.Status) && strings.TrimSpace(ord.DownloadID) != "" {
					orderByNzo[strings.ToLower(strings.TrimSpace(ord.DownloadID))] = ord
				}
			}
			for _, slot := range slots {
				nzoKey := strings.ToLower(strings.TrimSpace(slot.NzoID))
				ord, ok := orderByNzo[nzoKey]
				if !ok {
					continue // Never modify personal non-Nexus downloads
				}
				if strings.EqualFold(slot.Priority, "Force") {
					continue // Never downgrade user-forced urgent items
				}
				expected := "Low"
				if ord.OwnerTag == NexusTalkTagLabel || ord.NexusTalkRequest {
					expected = "Normal"
				}
				if !strings.EqualFold(slot.Priority, expected) {
					_ = a.SetSABnzbdQueuePriority(ctx, sabCfg, slot.NzoID, expected)
				}
			}
		}
	}

	if firstErr != nil {
		trace.Finish("3-tier SABnzbd priority sync finished with warnings", firstErr)
	} else {
		trace.Finish(fmt.Sprintf("Reconciled 3-tier SABnzbd priority (enabled=%v)", enabled), nil)
	}
	return firstErr
}

// EvaluateAndApplyFailSafe evaluates SABnzbd + Radarr + Sonarr health, engages/clears Fail-Safe Inactive Mode,
// and pauses/resumes ONLY Nexus-owned SABnzbd downloads during Radarr/Sonarr outages.
func (a *App) EvaluateAndApplyFailSafe(ctx context.Context, trigger string) AutomateFailSafeStatus {
	a.failSafeMu.Lock()
	defer a.failSafeMu.Unlock()

	now := a.nowUTC()
	nowStr := now.Format(time.RFC3339)

	a.mu.RLock()
	sabCfg := a.state.SABnzbd
	radCfg := a.state.Radarr
	sonCfg := a.state.Sonarr
	prevFS := a.state.FailSafe
	prevPausedNZOs := append([]string(nil), a.state.SABnzbdPausedNZOs...)
	ordersCopy := append([]AutomateOrderRecord(nil), a.state.AutomateOrders...)
	sabCredValid := a.isProviderValidLocked("sabnzbd")
	radCredValid := a.isProviderValidLocked("radarr")
	sonCredValid := a.isProviderValidLocked("sonarr")
	a.mu.RUnlock()

	checkSABHealth := func() (healthy bool, missing bool) {
		if !sabCfg.Enabled || NormalizeSABnzbdURL(sabCfg.URL) == "" || strings.TrimSpace(sabCfg.APIKey) == "" {
			return false, true
		}
		probe := a.getSABnzbdProbeResult()
		stale := probe == nil || !probe.Connected
		if !stale && probe.CheckedAt != "" {
			if ts, err := time.Parse(time.RFC3339, probe.CheckedAt); err == nil && now.Sub(ts) > 45*time.Second {
				stale = true
			}
		}
		if trigger == "state_poll" {
			return (probe != nil && probe.Connected) || sabCredValid, false
		}
		if stale || (!sabCredValid && a.credCheckedAt != "") {
			verObj, err := a.sabnzbdRequestJSON(ctx, nil, sabCfg, url.Values{"mode": {"version"}})
			if err != nil {
				a.setSABnzbdProbeResult(&SABnzbdProbeResult{
					Connected: false,
					URL:       NormalizeSABnzbdURL(sabCfg.URL),
					CheckedAt: nowStr,
					Error:     sanitizeCredentialError(err.Error(), sabCfg.APIKey),
				})
				return false, false
			}
			if probe == nil {
				probe = &SABnzbdProbeResult{URL: NormalizeSABnzbdURL(sabCfg.URL)}
			}
			probe.Connected = true
			probe.Version = sanitizeSABnzbdString(verObj["version"])
			probe.CheckedAt = nowStr
			probe.Error = ""
			a.setSABnzbdProbeResult(probe)
			return true, false
		}
		return true, false
	}

	checkArrHealth := func(kind, svcName string, cfg ArrServerConfig, credValid bool) (healthy bool, missing bool) {
		if !cfg.Enabled || NormalizeArrURL(cfg.URL) == "" || strings.TrimSpace(cfg.APIKey) == "" {
			return false, true
		}
		probe := a.getArrProbeResult(kind)
		if trigger == "state_poll" {
			return (probe != nil && probe.Connected) || credValid, false
		}
		if probe != nil && probe.Connected && probe.CheckedAt != "" {
			if ts, err := time.Parse(time.RFC3339, probe.CheckedAt); err == nil && now.Sub(ts) <= 45*time.Second {
				return true, false
			}
		}
		stale := probe == nil || !probe.Connected
		if !stale && probe.CheckedAt != "" {
			if ts, err := time.Parse(time.RFC3339, probe.CheckedAt); err == nil && now.Sub(ts) > 45*time.Second {
				stale = true
			}
		}
		if stale || (!credValid && a.credCheckedAt != "") {
			var sysStatus struct {
				Version string `json:"version"`
			}
			if err := a.arrGetJSON(ctx, nil, svcName, cfg.URL, cfg.APIKey, cfg.AllowInsecureSSL, "/api/v3/system/status", &sysStatus); err != nil {
				a.arrProbeMu.Lock()
				if (kind == "radarr" && a.radarrProbe != nil) || (kind == "sonarr" && a.sonarrProbe != nil) {
					target := a.radarrProbe
					if kind == "sonarr" {
						target = a.sonarrProbe
					}
					target.Connected = false
					target.CheckedAt = nowStr
					target.Error = sanitizeCredentialError(err.Error(), cfg.APIKey)
				}
				a.arrProbeMu.Unlock()
				return false, false
			}
			if probe != nil {
				probe.Connected = true
				if v := strings.TrimSpace(sysStatus.Version); v != "" {
					probe.Version = v
				}
				probe.CheckedAt = nowStr
				probe.Error = ""
				a.setArrProbeResult(kind, probe)
			}
			return true, false
		}
		return true, false
	}

	sabOK, sabMissing := checkSABHealth()
	radOK, radMissing := checkArrHealth("radarr", "Radarr", radCfg, radCredValid)
	sonOK, sonMissing := checkArrHealth("sonarr", "Sonarr", sonCfg, sonCredValid)

	var missingList, unhealthyList []string
	if sabMissing {
		missingList = append(missingList, "SABnzbd")
	} else if !sabOK {
		unhealthyList = append(unhealthyList, "SABnzbd")
	}
	if radMissing {
		missingList = append(missingList, "Radarr")
	} else if !radOK {
		unhealthyList = append(unhealthyList, "Radarr")
	}
	if sonMissing {
		missingList = append(missingList, "Sonarr")
	} else if !sonOK {
		unhealthyList = append(unhealthyList, "Sonarr")
	}

	allOK := sabOK && radOK && sonOK
	nextStatus := AutomateFailSafeStatus{
		Active:             !allOK,
		AutomateReady:      allOK,
		MissingProviders:   missingList,
		UnhealthyProviders: unhealthyList,
		LastChangedAt:      prevFS.LastChangedAt,
	}

	if !allOK {
		var problemNames []string
		problemNames = append(problemNames, missingList...)
		problemNames = append(problemNames, unhealthyList...)
		if len(missingList) > 0 && len(unhealthyList) == 0 {
			nextStatus.Reason = fmt.Sprintf("Enable and configure %s under Settings -> Providers to activate Nexus Automate & Nexus Talk.", strings.Join(problemNames, ", "))
		} else {
			nextStatus.Reason = fmt.Sprintf("Fail-Safe Inactive Mode: %s unavailable (%s trigger). Check Settings -> Providers.", strings.Join(problemNames, ", "), trigger)
		}

		// If Radarr or Sonarr is down/disabled while SABnzbd is reachable, pause ONLY Nexus-owned SABnzbd queue slots.
		pausedSet := make(map[string]bool, len(prevPausedNZOs))
		for _, id := range prevPausedNZOs {
			if clean := strings.TrimSpace(id); clean != "" {
				pausedSet[clean] = true
			}
		}
		if sabOK && (!radOK || !sonOK) {
			if slots, _, qErr := a.FetchSABnzbdQueueAndHistory(ctx, sabCfg); qErr == nil && len(slots) > 0 {
				nexusNZOs := make(map[string]bool)
				for _, ord := range ordersCopy {
					if isAutomateOrderActiveStatus(ord.Status) && strings.TrimSpace(ord.DownloadID) != "" {
						nexusNZOs[strings.ToLower(strings.TrimSpace(ord.DownloadID))] = true
					}
				}
				var toPause []string
				for _, slot := range slots {
					lowID := strings.ToLower(strings.TrimSpace(slot.NzoID))
					if lowID == "" || !nexusNZOs[lowID] {
						continue // Personal user download: NEVER touch
					}
					if !strings.EqualFold(slot.Status, "Paused") && !pausedSet[slot.NzoID] {
						toPause = append(toPause, slot.NzoID)
					}
				}
				if len(toPause) > 0 {
					n, _ := a.PauseSABnzbdItems(ctx, sabCfg, toPause)
					if n > 0 {
						for _, id := range toPause {
							pausedSet[id] = true
						}
						a.writeLog("WARN", "SABNZBD", fmt.Sprintf("Fail-Safe paused %d Nexus-owned SABnzbd download(s) while waiting for %s recovery", n, strings.Join(problemNames, ", ")), "")
					}
				}
			}
		}
		finalPaused := make([]string, 0, len(pausedSet))
		for id := range pausedSet {
			finalPaused = append(finalPaused, id)
		}
		sort.Strings(finalPaused)
		nextStatus.PausedNexusJobs = len(finalPaused)

		a.mu.Lock()
		changed := prevFS.Active != nextStatus.Active || prevFS.Reason != nextStatus.Reason || len(prevPausedNZOs) != len(finalPaused)
		if prevFS.Active != nextStatus.Active || nextStatus.LastChangedAt == "" {
			nextStatus.LastChangedAt = nowStr
		}
		a.state.FailSafe = nextStatus
		a.state.SABnzbdPausedNZOs = finalPaused
		for i := range a.state.AutomateOrders {
			if pausedSet[a.state.AutomateOrders[i].DownloadID] {
				a.state.AutomateOrders[i].PausedByFailSafe = true
				a.state.AutomateOrders[i].StallTimerPaused = true
			}
		}
		a.mu.Unlock()

		if changed {
			if raw, err := json.Marshal(finalPaused); err == nil {
				a.setRuntimeKVAsync("sabnzbd_paused_nzos", string(raw))
			}
			a.writeLog("WARN", "AUTOMATE", nextStatus.Reason, "")
			if a.eventStore != nil {
				a.eventStore.RecordEvent(LedgerEvent{
					DedupeKey:   fmt.Sprintf("failsafe:on:%s:%d", strings.Join(problemNames, ","), now.Unix()/60),
					Module:      "nexus_automate",
					Provider:    "sabnzbd",
					Category:    "failsafe",
					Severity:    "warn",
					Summary:     nextStatus.Reason,
					TimestampMs: now.UnixMilli(),
				})
			}
		}
		return nextStatus
	}

	// All 3 required providers are green/healthy -> clear Fail-Safe and resume any Nexus-paused SABnzbd items.
	resumedCount := 0
	if len(prevPausedNZOs) > 0 {
		resumedCount, _ = a.ResumeSABnzbdItems(ctx, sabCfg, prevPausedNZOs)
	}

	a.mu.Lock()
	wasActive := prevFS.Active || len(prevPausedNZOs) > 0
	if prevFS.Active || nextStatus.LastChangedAt == "" {
		nextStatus.LastChangedAt = nowStr
	}
	a.state.FailSafe = nextStatus
	a.state.SABnzbdPausedNZOs = nil
	for i := range a.state.AutomateOrders {
		if a.state.AutomateOrders[i].PausedByFailSafe {
			a.state.AutomateOrders[i].PausedByFailSafe = false
			a.state.AutomateOrders[i].LastQueueProgressAt = nowStr
		}
	}
	a.mu.Unlock()

	if wasActive {
		a.setRuntimeKVAsync("sabnzbd_paused_nzos", "[]")
		a.writeLog("INFO", "SABNZBD", fmt.Sprintf("Fail-Safe Inactive Mode cleared — all 3 required providers (SABnzbd, Radarr, Sonarr) healthy (resumed %d Nexus download(s))", resumedCount), "")
		if a.eventStore != nil {
			a.eventStore.RecordEvent(LedgerEvent{
				DedupeKey:   fmt.Sprintf("failsafe:off:%d", now.Unix()/60),
				Module:      "nexus_automate",
				Provider:    "sabnzbd",
				Category:    "failsafe",
				Severity:    "info",
				Summary:     fmt.Sprintf("Fail-Safe recovered — resumed %d Nexus SABnzbd download(s)", resumedCount),
				TimestampMs: now.UnixMilli(),
			})
		}
	}
	return nextStatus
}
