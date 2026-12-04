package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

func isTransientContainerRestartErr(statusCode int, err error) bool {
	if statusCode == http.StatusBadGateway || statusCode == http.StatusServiceUnavailable || statusCode == http.StatusGatewayTimeout {
		return true
	}
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "connection refused") ||
		strings.Contains(low, "unexpected eof") ||
		strings.Contains(low, "eof") ||
		strings.Contains(low, "broken pipe") ||
		strings.Contains(low, "connection reset") ||
		strings.Contains(low, "timeout") ||
		strings.Contains(low, "502") ||
		strings.Contains(low, "503") ||
		strings.Contains(low, "504")
}

func (a *App) enterServiceCooldown(service, reason string) time.Duration {
	key := strings.ToLower(strings.TrimSpace(service))
	if key == "" {
		return 0
	}
	now := time.Now().UTC()
	a.serviceCooldownMu.Lock()
	if a.serviceCooldownUntil == nil {
		a.serviceCooldownUntil = make(map[string]time.Time)
	}
	if a.serviceCooldownStrikes == nil {
		a.serviceCooldownStrikes = make(map[string]int)
	}
	prevUntil := a.serviceCooldownUntil[key]
	strikes := a.serviceCooldownStrikes[key] + 1
	a.serviceCooldownStrikes[key] = strikes
	dur := 45 * time.Second
	if strikes == 2 {
		dur = 90 * time.Second
	} else if strikes >= 3 {
		dur = 2 * time.Minute
	}
	until := now.Add(dur)
	a.serviceCooldownUntil[key] = until
	enteredFresh := prevUntil.IsZero() || !prevUntil.After(now)
	a.serviceCooldownMu.Unlock()

	if enteredFresh {
		svcLabel := strings.ToUpper(key[:1]) + key[1:]
		msg := fmt.Sprintf("Server cooldown — %s unreachable/restarting, pausing %ds", svcLabel, int(dur.Seconds()))
		a.writeLog("WARN", "AUTOMATE", msg, strings.TrimSpace(reason))
		a.mu.Lock()
		a.appendAutomateHistoryLocked(a.nowUTCLocked(), "cooldown", 0, svcLabel, "", 0, 0, msg, false)
		a.mu.Unlock()
	}
	return dur
}

func (a *App) clearServiceCooldown(service string) {
	key := strings.ToLower(strings.TrimSpace(service))
	if key == "" {
		return
	}
	a.serviceCooldownMu.Lock()
	defer a.serviceCooldownMu.Unlock()
	delete(a.serviceCooldownUntil, key)
	delete(a.serviceCooldownStrikes, key)
}

func (a *App) serviceCooldownRemaining(service string) (time.Duration, bool) {
	key := strings.ToLower(strings.TrimSpace(service))
	if key == "" {
		return 0, false
	}
	now := time.Now().UTC()
	a.serviceCooldownMu.Lock()
	defer a.serviceCooldownMu.Unlock()
	if until, ok := a.serviceCooldownUntil[key]; ok && until.After(now) {
		return until.Sub(now), true
	}
	return 0, false
}

func parseSiloRetryAfter(hdr string, attempt int) time.Duration {
	if s := strings.TrimSpace(hdr); s != "" {
		if secs, err := strconv.Atoi(s); err == nil {
			if secs <= 0 {
				return 0
			}
			d := time.Duration(secs) * time.Second
			if d > 15*time.Second {
				d = 15 * time.Second
			}
			return d
		}
		if t, err := http.ParseTime(s); err == nil {
			d := time.Until(t)
			if d <= 0 {
				return 0
			}
			if d > 15*time.Second {
				return 15 * time.Second
			}
			return d
		}
	}
	backoffs := []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second}
	if attempt >= 0 && attempt < len(backoffs) {
		return backoffs[attempt]
	}
	return 4 * time.Second
}

func (a *App) siloRequest(ctx context.Context, method, path string, body any, headers map[string]string) ([]byte, int, error) {
	return a.siloRequestWithTrace(ctx, nil, method, path, body, headers)
}

func (a *App) siloRequestWithTrace(ctx context.Context, trace *RunTrace, method, path string, body any, headers map[string]string) ([]byte, int, error) {
	if a.isDryRunMode() && method != http.MethodGet && method != http.MethodHead && strings.Contains(path, "/collections") {
		if trace != nil {
			trace.DryRunAction(method, path, "blocked mutating Silo collection write in Dry-Run mode")
		}
		return nil, http.StatusPreconditionFailed, fmt.Errorf("dry-run mode active: blocked %s %s", method, path)
	}

	baseURL := a.resolveSiloBaseURL()
	a.mu.RLock()
	apiKey := a.state.SiloAPIKey
	a.mu.RUnlock()

	if apiKey == "" {
		return nil, 0, fmt.Errorf("Silo Admin API key is missing in plugin settings")
	}

	var bodyBytes []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		bodyBytes = b
	}

	const max429Retries = 3
	for attempt := 0; attempt <= max429Retries; attempt++ {
		var rdr io.Reader
		if bodyBytes != nil {
			rdr = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequestWithContext(ctx, method, baseURL+path, rdr)
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("Authorization", "Bearer "+apiKey)
		if bodyBytes != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}

		callStart := time.Now()
		resp, err := a.siloCli.Do(req)
		durMs := time.Since(callStart).Milliseconds()
		if err != nil {
			if trace != nil {
				trace.APICall("SILO", method, path, 0, durMs, err)
			}
			if isTransientContainerRestartErr(0, err) {
				a.enterServiceCooldown("silo", err.Error())
			}
			return nil, 0, err
		}

		respBytes, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			if trace != nil {
				trace.APICall("SILO", method, path, resp.StatusCode, durMs, readErr)
			}
			if isTransientContainerRestartErr(resp.StatusCode, readErr) {
				a.enterServiceCooldown("silo", readErr.Error())
			}
			return nil, resp.StatusCode, readErr
		}

		if resp.StatusCode == http.StatusTooManyRequests && attempt < max429Retries {
			waitDur := parseSiloRetryAfter(resp.Header.Get("Retry-After"), attempt)
			a.writeLog("WARN", "SILO", fmt.Sprintf("Silo HTTP 429 on %s %s; backing off %s (%d/%d)", method, path, waitDur, attempt+1, max429Retries), "")
			if waitDur > 0 {
				timer := time.NewTimer(waitDur)
				select {
				case <-ctx.Done():
					timer.Stop()
					return respBytes, resp.StatusCode, ctx.Err()
				case <-timer.C:
				}
			}
			continue
		}

		if resp.StatusCode >= 400 {
			apiErr := fmt.Errorf("Silo %s %s -> HTTP %d: %s", method, path, resp.StatusCode, string(respBytes))
			if trace != nil && !(resp.StatusCode == http.StatusNotFound && strings.HasPrefix(path, "/api/v2/catalog/items/local-")) {
				trace.APICall("SILO", method, path, resp.StatusCode, durMs, apiErr)
			}
			if isTransientContainerRestartErr(resp.StatusCode, apiErr) {
				a.enterServiceCooldown("silo", apiErr.Error())
			}
			return respBytes, resp.StatusCode, apiErr
		}

		a.clearServiceCooldown("silo")
		a.markSiloCredentialValidFromTraffic()
		if trace != nil {
			trace.APICall("SILO", method, path, resp.StatusCode, durMs, nil)
		}
		return respBytes, resp.StatusCode, nil
	}
	return nil, http.StatusTooManyRequests, fmt.Errorf("Silo %s %s -> HTTP 429 after retries", method, path)
}

// UploadCollectionPoster uploads a JPEG poster image to Silo via PUT /api/v2/admin/collections/{id}/poster
// using multipart/form-data field "image" as defined in Silo's OpenAPI specification.
func (a *App) UploadCollectionPoster(ctx context.Context, colID string, jpegBytes []byte) (bool, string, error) {
	if a.isDryRunMode() {
		return false, "", fmt.Errorf("dry-run mode active: blocked poster upload to collection %s", colID)
	}
	if strings.TrimSpace(colID) == "" {
		return false, "", fmt.Errorf("collection id is required")
	}
	if len(jpegBytes) == 0 {
		return false, "", fmt.Errorf("poster image bytes are empty")
	}
	baseURL := a.resolveSiloBaseURL()
	a.mu.RLock()
	apiKey := a.state.SiloAPIKey
	a.mu.RUnlock()
	if apiKey == "" {
		return false, "", fmt.Errorf("Silo Admin API key is missing in plugin settings")
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	hdr := make(textproto.MIMEHeader)
	hdr.Set("Content-Disposition", `form-data; name="image"; filename="poster.jpg"`)
	hdr.Set("Content-Type", "image/jpeg")
	part, err := mw.CreatePart(hdr)
	if err != nil {
		return false, "", err
	}
	if _, err := part.Write(jpegBytes); err != nil {
		return false, "", err
	}
	if err := mw.Close(); err != nil {
		return false, "", err
	}

	path := "/api/v2/admin/collections/" + url.PathEscape(colID) + "/poster"
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, baseURL+path, &body)
	if err != nil {
		return false, "", err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := a.siloCli.Do(req)
	if err != nil {
		return false, "", err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return false, "", err
	}
	if resp.StatusCode >= 400 {
		return false, "", fmt.Errorf("Silo PUT %s -> HTTP %d: %s", path, resp.StatusCode, string(respBytes))
	}

	var out struct {
		PosterIsCollage bool   `json:"poster_is_collage"`
		PosterURL       string `json:"poster_url"`
	}
	_ = json.Unmarshal(respBytes, &out)
	return out.PosterIsCollage, out.PosterURL, nil
}

// DeleteCollectionPoster removes a custom poster on a Silo collection via DELETE /api/v2/admin/collections/{id}/image?type=poster.
func (a *App) DeleteCollectionPoster(ctx context.Context, colID string) error {
	if strings.TrimSpace(colID) == "" {
		return nil
	}
	if a.isDryRunMode() {
		trace := a.StartRunTrace("POSTER", "delete_poster", true)
		trace.DryRunAction("DELETE_POSTER", colID, "blocked poster deletion in Dry-Run simulation mode")
		trace.Finish("Simulated poster deletion (Dry-Run)", nil)
		return nil
	}
	path := "/api/v2/admin/collections/" + url.PathEscape(colID) + "/image?type=poster"
	_, code, err := a.siloRequest(ctx, http.MethodDelete, path, nil, nil)
	if err != nil && code != http.StatusNotFound {
		return err
	}
	return nil
}

// FetchSiloPrimaryLanguage reads and caches the primary user profile language from Silo.
func (a *App) FetchSiloPrimaryLanguage(ctx context.Context) string {
	a.mu.RLock()
	cached := a.cachedLang
	a.mu.RUnlock()
	if cached != "" {
		return cached
	}

	raw, _, err := a.siloRequest(ctx, http.MethodGet, "/api/v2/profiles", nil, nil)
	if err != nil {
		return ""
	}
	var out struct {
		Items []struct {
			IsPrimary bool   `json:"is_primary"`
			Language  string `json:"language"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return ""
	}
	lang := ""
	for _, p := range out.Items {
		if p.IsPrimary && strings.TrimSpace(p.Language) != "" {
			lang = strings.TrimSpace(p.Language)
			break
		}
	}
	if lang == "" && len(out.Items) > 0 {
		lang = strings.TrimSpace(out.Items[0].Language)
	}
	if lang != "" {
		a.mu.Lock()
		a.cachedLang = lang
		a.mu.Unlock()
	}
	return lang
}

// FetchSiloLibraries retrieves all libraries configured in Silo Server.
func (a *App) FetchSiloLibraries(ctx context.Context) ([]SiloLibrary, error) {
	raw, _, err := a.siloRequest(ctx, http.MethodGet, "/api/v2/libraries", nil, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Items []SiloLibrary `json:"items"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

func normalizeDescription(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.TrimSpace(s)
}

func isLegacyBoilerplateDescription(desc string) bool {
	trimmed := normalizeDescription(desc)
	if trimmed == "" {
		return false
	}
	return strings.HasPrefix(trimmed, "Default description") &&
		(strings.Contains(trimmed, "from Nexus") || strings.Contains(trimmed, "from MDBList"))
}

func sanitizeRuleDescription(s string) string {
	trimmed := normalizeDescription(s)
	if isLegacyBoilerplateDescription(trimmed) {
		return ""
	}
	return trimmed
}

func listUpstreamDescription(meta MDBListMeta, hasMeta bool) string {
	if !hasMeta || meta.Description == nil {
		return ""
	}
	return normalizeDescription(*meta.Description)
}

// ReconcileSiloCollections detects collections deleted in Silo and adopts library, title, and description changes made in Silo.
func (a *App) ReconcileSiloCollections(ctx context.Context) map[string]string {
	byMgmtKey := make(map[string]string)
	colRaw, _, err := a.siloRequest(ctx, http.MethodGet, "/api/v2/admin/collections", nil, nil)
	if err != nil {
		return byMgmtKey
	}
	var existingCols struct {
		Items []struct {
			ID              string   `json:"id"`
			Title           string   `json:"title"`
			Description     string   `json:"description"`
			ManagementKey   string   `json:"management_key"`
			LibraryIDs      []string `json:"library_ids"`
			PosterIsCollage bool     `json:"poster_is_collage"`
		} `json:"items"`
	}
	if json.Unmarshal(colRaw, &existingCols) != nil {
		return byMgmtKey
	}

	type colMeta struct {
		Title           string
		Description     string
		LibraryIDs      []string
		PosterIsCollage bool
	}
	existingByID := make(map[string]colMeta)
	hasID := make(map[string]bool)
	for _, c := range existingCols.Items {
		hasID[c.ID] = true
		normDesc := normalizeDescription(c.Description)
		existingByID[c.ID] = colMeta{
			Title:           strings.TrimSpace(c.Title),
			Description:     normDesc,
			LibraryIDs:      c.LibraryIDs,
			PosterIsCollage: c.PosterIsCollage,
		}
		if c.ManagementKey != "" {
			byMgmtKey[c.ManagementKey] = c.ID
		}
	}

	a.mu.Lock()
	origNames := make(map[int]string, len(a.state.CachedLists))
	origDescs := make(map[int]string, len(a.state.CachedLists))
	for _, l := range a.state.CachedLists {
		origNames[l.ID] = strings.TrimSpace(l.Name)
		origDescs[l.ID] = listUpstreamDescription(l, true)
	}

	type pendingLog struct {
		level, category, msg string
	}
	var pendingLogs []pendingLog

	changed := false
	for _, r := range a.state.Rules {
		if r == nil || r.SiloCollectionID == "" {
			continue
		}
		if !hasID[r.SiloCollectionID] {
			oldID := r.SiloCollectionID
			wasEnabled := r.Enabled
			r.SiloCollectionID = ""
			r.LastMatchedCount = 0
			r.LastStatus = ""
			if wasEnabled {
				r.Enabled = false
				r.DeletedInSilo = true
			}
			changed = true
			pendingLogs = append(pendingLogs, pendingLog{"WARN", "COLLECTION", fmt.Sprintf("Collection %s for list #%d was deleted in Silo; sync disabled", oldID, r.ListID)})
			continue
		}

		cm := existingByID[r.SiloCollectionID]
		if r.SiloPosterIsCollage != cm.PosterIsCollage {
			r.SiloPosterIsCollage = cm.PosterIsCollage
			changed = true
		}
		if !r.PendingLibraryPush && len(cm.LibraryIDs) > 0 && !sameStringSet(r.LibraryIDs, cm.LibraryIDs) {
			r.LibraryIDs = append([]string(nil), cm.LibraryIDs...)
			changed = true
			pendingLogs = append(pendingLogs, pendingLog{"INFO", "COLLECTION", fmt.Sprintf("Adopted library selection %v from Silo for list #%d", cm.LibraryIDs, r.ListID)})
		}

		if !r.PendingTitlePush && cm.Title != "" {
			currentEffective := strings.TrimSpace(r.CustomTitle)
			if currentEffective == "" {
				currentEffective = origNames[r.ListID]
			}
			if currentEffective != "" && cm.Title != currentEffective {
				if r.PosterAutoTitle != nil && !*r.PosterAutoTitle && strings.TrimSpace(r.PosterText) == "" {
					r.PosterText = currentEffective
				}
				if cm.Title == origNames[r.ListID] {
					r.CustomTitle = ""
				} else {
					r.CustomTitle = cm.Title
				}
				if r.PosterAutoTitle == nil || *r.PosterAutoTitle {
					r.LastPosterHash = ""
					r.PendingPosterPush = true
				}
				changed = true
				pendingLogs = append(pendingLogs, pendingLog{"INFO", "COLLECTION", fmt.Sprintf("Adopted collection title '%s' from Silo for list #%d", cm.Title, r.ListID)})
			}
		}

		if isLegacyBoilerplateDescription(r.Description) {
			r.Description = ""
			changed = true
		}

		if !r.PendingDescriptionPush {
			if isLegacyBoilerplateDescription(cm.Description) {
				if r.Description != "" || r.LastSyncedDescription != "" {
					r.Description = ""
					r.LastSyncedDescription = ""
					changed = true
				}
			} else {
				prevSynced := normalizeDescription(r.LastSyncedDescription)
				if prevSynced == "" {
					prevSynced = sanitizeRuleDescription(r.Description)
					if prevSynced == "" {
						prevSynced = origDescs[r.ListID]
					}
				}
				if cm.Description != prevSynced {
					if cm.Description == origDescs[r.ListID] {
						r.Description = ""
					} else {
						r.Description = cm.Description
					}
					r.LastSyncedDescription = cm.Description
					changed = true
					pendingLogs = append(pendingLogs, pendingLog{"INFO", "COLLECTION", fmt.Sprintf("Adopted collection description update from Silo for list #%d", r.ListID)})
				}
			}
		}
	}
	if changed {
		_ = a.saveStateLocked()
	}
	a.mu.Unlock()
	for _, pl := range pendingLogs {
		a.writeLog(pl.level, pl.category, pl.msg, "")
	}
	return byMgmtKey
}

// DeleteSiloCollection removes the linked collection from Silo and clears its local reference.
func (a *App) DeleteSiloCollection(ctx context.Context, listID int) error {
	a.mu.RLock()
	rule, ok := a.state.Rules[listID]
	colID := ""
	if ok {
		colID = rule.SiloCollectionID
	}
	a.mu.RUnlock()

	if a.isDryRunMode() {
		trace := a.StartRunTrace("SYNC", "delete_collection", true)
		trace.DryRunAction("DELETE_COLLECTION", fmt.Sprintf("list #%d (collection=%s)", listID, colID), "blocked collection deletion in Dry-Run simulation mode")
		trace.Finish("Simulated collection deletion (Dry-Run)", nil)
		return nil
	}

	if colID == "" {
		byKey := a.ReconcileSiloCollections(ctx)
		colID = byKey[fmt.Sprintf("mdblist:%d", listID)]
	}

	if colID != "" {
		_, code, delErr := a.siloRequest(ctx, http.MethodDelete, "/api/v2/admin/collections/"+colID, nil, map[string]string{
			"If-Match": "*",
		})
		if delErr != nil && code != http.StatusNotFound {
			a.writeLog("ERROR", "COLLECTION", fmt.Sprintf("Failed to delete Silo collection %s for list #%d", colID, listID), delErr.Error())
			return delErr
		}
		a.writeLog("INFO", "COLLECTION", fmt.Sprintf("Deleted Silo collection %s for list #%d", colID, listID), "")
	}

	a.mu.Lock()
	if r, exists := a.state.Rules[listID]; exists {
		r.SiloCollectionID = ""
		r.DeletedInSilo = false
		r.PendingLibraryPush = false
		r.PendingTitlePush = false
		r.PendingDescriptionPush = false
		r.PendingPosterPush = false
		r.LastPosterHash = ""
		r.SiloPosterIsCollage = false
		r.LastSyncedDescription = ""
		r.LastMatchedCount = 0
		r.LastStatus = ""
	}
	_ = a.saveStateLocked()
	a.mu.Unlock()
	return nil
}

func (a *App) buildSiloCatalogIndex(ctx context.Context) ([]siloCatalogItem, error) {
	return a.buildSiloCatalogIndexWithTrace(ctx, nil)
}

func (a *App) buildSiloCatalogIndexWithTrace(ctx context.Context, trace *RunTrace, mediaTypes ...string) ([]siloCatalogItem, error) {
	typesToFetch := mediaTypes
	if len(typesToFetch) == 0 {
		typesToFetch = []string{"movie", "series"}
	}
	var all []siloCatalogItem
	for _, mediaType := range typesToFetch {
		cursor := ""
		for {
			q := url.Values{}
			q.Set("type", mediaType)
			q.Set("limit", "200")
			if cursor != "" {
				q.Set("cursor", cursor)
			}
			raw, _, err := a.siloRequestWithTrace(ctx, trace, http.MethodGet, "/api/v2/admin/catalog/items?"+q.Encode(), nil, nil)
			if err != nil {
				return nil, err
			}
			var page struct {
				Items []siloCatalogItem `json:"items"`
				Page  struct {
					NextCursor string `json:"next_cursor"`
					HasMore    bool   `json:"has_more"`
				} `json:"page"`
			}
			if err := json.Unmarshal(raw, &page); err != nil {
				return nil, err
			}
			all = append(all, page.Items...)
			if !page.Page.HasMore || page.Page.NextCursor == "" {
				break
			}
			cursor = page.Page.NextCursor
		}
	}
	return all, nil
}

// normalizeCatalogTitle normalizes titles for deterministic fallback matching against unmatched Silo items.
func normalizeCatalogTitle(s string) string {
	var b strings.Builder
	prevSpace := true
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			prevSpace = false
		} else if !prevSpace {
			b.WriteByte(' ')
			prevSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func catalogTitleYearKey(title string, year int) string {
	norm := normalizeCatalogTitle(title)
	if norm == "" {
		return ""
	}
	if year > 0 {
		return norm + "|" + strconv.Itoa(year)
	}
	return norm
}

type siloMovieCatalogLookup struct {
	ByTMDB      map[int]string
	ByIMDB      map[string]string
	ByTitleYear map[string]siloCatalogItem
}

const siloMovieLookupTTL = 25 * time.Second

func (a *App) invalidateSiloMovieLookupCache() {
	a.siloMovieLookupMu.Lock()
	a.siloMovieLookupCached = nil
	a.siloMovieLookupAt = time.Time{}
	a.siloMovieLookupMu.Unlock()
}

func cloneSiloMovieCatalogLookup(src siloMovieCatalogLookup) siloMovieCatalogLookup {
	out := siloMovieCatalogLookup{
		ByTMDB:      make(map[int]string, len(src.ByTMDB)),
		ByIMDB:      make(map[string]string, len(src.ByIMDB)),
		ByTitleYear: make(map[string]siloCatalogItem, len(src.ByTitleYear)),
	}
	for k, v := range src.ByTMDB {
		out.ByTMDB[k] = v
	}
	for k, v := range src.ByIMDB {
		out.ByIMDB[k] = v
	}
	for k, v := range src.ByTitleYear {
		out.ByTitleYear[k] = v
	}
	return out
}

func (a *App) buildSiloMovieCatalogLookup(ctx context.Context, trace *RunTrace) (siloMovieCatalogLookup, error) {
	return a.buildSiloMovieCatalogLookupWithOpts(ctx, trace, false)
}

func (a *App) buildSiloMovieCatalogLookupFresh(ctx context.Context, trace *RunTrace) (siloMovieCatalogLookup, error) {
	return a.buildSiloMovieCatalogLookupWithOpts(ctx, trace, true)
}

func (a *App) buildSiloMovieCatalogLookupWithOpts(ctx context.Context, trace *RunTrace, forceFresh bool) (siloMovieCatalogLookup, error) {
	out := siloMovieCatalogLookup{
		ByTMDB:      make(map[int]string),
		ByIMDB:      make(map[string]string),
		ByTitleYear: make(map[string]siloCatalogItem),
	}
	a.mu.RLock()
	hasSiloKey := strings.TrimSpace(a.state.SiloAPIKey) != ""
	a.mu.RUnlock()
	if !hasSiloKey {
		return out, nil
	}
	if !forceFresh {
		a.siloMovieLookupMu.Lock()
		if a.siloMovieLookupCached != nil && time.Since(a.siloMovieLookupAt) < siloMovieLookupTTL {
			cached := cloneSiloMovieCatalogLookup(*a.siloMovieLookupCached)
			a.siloMovieLookupMu.Unlock()
			return cached, nil
		}
		a.siloMovieLookupMu.Unlock()
	}
	catalog, err := a.buildSiloCatalogIndexWithTrace(ctx, trace, "movie")
	if err != nil {
		return out, err
	}
	for _, ci := range catalog {
		if !strings.EqualFold(ci.Type, "movie") {
			continue
		}
		if tidStr := strings.TrimSpace(ci.TMDBID); tidStr != "" {
			if id, convErr := strconv.Atoi(tidStr); convErr == nil && id > 0 {
				out.ByTMDB[id] = ci.ContentID
			}
		}
		if strings.HasPrefix(ci.ContentID, "movie-tmdb-") {
			if id, convErr := strconv.Atoi(strings.TrimPrefix(ci.ContentID, "movie-tmdb-")); convErr == nil && id > 0 {
				out.ByTMDB[id] = ci.ContentID
			}
		}
		if imdb := strings.ToLower(strings.TrimSpace(ci.IMDBID)); imdb != "" {
			out.ByIMDB[imdb] = ci.ContentID
		}
		if k := catalogTitleYearKey(ci.Title, ci.Year); k != "" {
			if _, exists := out.ByTitleYear[k]; !exists {
				out.ByTitleYear[k] = ci
			}
		}
		if kNoYear := normalizeCatalogTitle(ci.Title); kNoYear != "" {
			if _, exists := out.ByTitleYear[kNoYear]; !exists {
				out.ByTitleYear[kNoYear] = ci
			}
		}
	}
	a.siloMovieLookupMu.Lock()
	cp := cloneSiloMovieCatalogLookup(out)
	a.siloMovieLookupCached = &cp
	a.siloMovieLookupAt = time.Now()
	a.siloMovieLookupMu.Unlock()
	return out, nil
}

// FetchAllSiloProfiles discovers every user account and household profile configured on Silo Server.
func (a *App) FetchAllSiloProfiles(ctx context.Context, trace *RunTrace) ([]SiloProfileRef, error) {
	a.mu.RLock()
	hasKey := strings.TrimSpace(a.state.SiloAPIKey) != ""
	a.mu.RUnlock()
	if !hasKey {
		return []SiloProfileRef{}, nil
	}

	ownProfileIDs := make(map[string]bool)
	if profRaw, _, err := a.siloRequestWithTrace(ctx, trace, http.MethodGet, "/api/v2/profiles", nil, nil); err == nil {
		var ownProfs struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if json.Unmarshal(profRaw, &ownProfs) == nil {
			for _, p := range ownProfs.Items {
				if strings.TrimSpace(p.ID) != "" {
					ownProfileIDs[strings.TrimSpace(p.ID)] = true
				}
			}
		}
	}

	ownerUserID := ""
	if meRaw, _, err := a.siloRequestWithTrace(ctx, trace, http.MethodGet, "/api/v2/account/me", nil, nil); err == nil {
		var me struct {
			ID     string `json:"id"`
			UserID string `json:"user_id"`
		}
		if json.Unmarshal(meRaw, &me) == nil {
			ownerUserID = strings.TrimSpace(me.ID)
			if ownerUserID == "" {
				ownerUserID = strings.TrimSpace(me.UserID)
			}
		}
	}

	usersRaw, _, err := a.siloRequestWithTrace(ctx, trace, http.MethodGet, "/api/v2/admin/users?limit=200", nil, nil)
	if err != nil {
		return nil, err
	}
	var usersResp struct {
		Items []struct {
			ID       string `json:"id"`
			Username string `json:"username"`
			Enabled  bool   `json:"enabled"`
			IsOwner  bool   `json:"is_owner"`
		} `json:"items"`
	}
	if err := json.Unmarshal(usersRaw, &usersResp); err != nil {
		return nil, err
	}

	var out []SiloProfileRef
	for _, u := range usersResp.Items {
		if !u.Enabled {
			continue
		}
		pRaw, _, pErr := a.siloRequestWithTrace(ctx, trace, http.MethodGet, "/api/v2/admin/users/"+url.PathEscape(u.ID)+"/profiles", nil, nil)
		if pErr != nil {
			continue
		}
		var pResp struct {
			Items []struct {
				ID        string `json:"id"`
				Name      string `json:"name"`
				IsPrimary bool   `json:"is_primary"`
				IsChild   bool   `json:"is_child"`
			} `json:"items"`
		}
		if json.Unmarshal(pRaw, &pResp) != nil {
			continue
		}
		for _, p := range pResp.Items {
			sameAcc := ownProfileIDs[p.ID] || (ownerUserID != "" && u.ID == ownerUserID)
			out = append(out, SiloProfileRef{
				UserID:      u.ID,
				Username:    strings.TrimSpace(u.Username),
				ProfileID:   strings.TrimSpace(p.ID),
				ProfileName: strings.TrimSpace(p.Name),
				IsPrimary:   p.IsPrimary,
				IsChild:     p.IsChild,
				SameAccount: sameAcc,
			})
		}
	}

	a.siloProfilesMu.Lock()
	a.cachedSiloProfiles = append([]SiloProfileRef(nil), out...)
	a.cachedSiloProfilesAt = a.nowUTC()
	a.siloProfilesMu.Unlock()
	return out, nil
}

type siloPlaybackAttempt struct {
	UserID      string `json:"user_id"`
	ProfileID   string `json:"profile_id"`
	MediaItemID string `json:"media_item_id"`
	ContentID   string `json:"content_id"`
	Completed   bool   `json:"completed"`
	EndedAt     string `json:"ended_at"`
	StoppedAt   string `json:"stopped_at"`
}

// FetchAdminCompletedPlaybackBulk fetches recent completed playback across all users/profiles in minimal calls
// to prevent N+1 per-item rate-limit bursts during Watched Cleanup sweeps.
func (a *App) FetchAdminCompletedPlaybackBulk(ctx context.Context, trace *RunTrace) (map[string]map[string]time.Time, error) {
	out := make(map[string]map[string]time.Time)
	cursor := ""
	for pageIdx := 0; pageIdx < 5; pageIdx++ {
		q := url.Values{}
		q.Set("completed", "true")
		q.Set("limit", "200")
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		raw, _, err := a.siloRequestWithTrace(ctx, trace, http.MethodGet, "/api/v2/admin/playback-history?"+q.Encode(), nil, nil)
		if err != nil {
			return out, err
		}
		var page struct {
			Items []siloPlaybackAttempt `json:"items"`
			Page  struct {
				NextCursor string `json:"next_cursor"`
				HasMore    bool   `json:"has_more"`
			} `json:"page"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return out, err
		}
		for _, it := range page.Items {
			cid := strings.TrimSpace(it.MediaItemID)
			if cid == "" {
				cid = strings.TrimSpace(it.ContentID)
			}
			pid := strings.TrimSpace(it.ProfileID)
			if !it.Completed || cid == "" || pid == "" {
				continue
			}
			ts, ok := parseFlexTime(it.EndedAt)
			if !ok {
				ts, ok = parseFlexTime(it.StoppedAt)
			}
			if !ok {
				ts = time.Time{}
			}
			if out[cid] == nil {
				out[cid] = make(map[string]time.Time)
			}
			if prev, exists := out[cid][pid]; !exists || (!ts.IsZero() && (prev.IsZero() || ts.After(prev))) {
				out[cid][pid] = ts
			}
		}
		if !page.Page.HasMore || page.Page.NextCursor == "" {
			break
		}
		cursor = page.Page.NextCursor
	}
	return out, nil
}

// FetchAdminCompletedPlaybackForItem queries Silo's admin playback history for a specific catalog item across all users.
func (a *App) FetchAdminCompletedPlaybackForItem(ctx context.Context, trace *RunTrace, contentID string) (map[string]time.Time, error) {
	out := make(map[string]time.Time)
	if strings.TrimSpace(contentID) == "" {
		return out, nil
	}
	cursor := ""
	for pageIdx := 0; pageIdx < 3; pageIdx++ {
		q := url.Values{}
		q.Set("media_item_id", contentID)
		q.Set("completed", "true")
		q.Set("limit", "200")
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		raw, statusCode, err := a.siloRequestWithTrace(ctx, trace, http.MethodGet, "/api/v2/admin/playback-history?"+q.Encode(), nil, nil)
		if err != nil {
			if statusCode == http.StatusNotFound && strings.HasPrefix(strings.TrimSpace(contentID), "local-") {
				return out, nil
			}
			return out, err
		}
		var page struct {
			Items []siloPlaybackAttempt `json:"items"`
			Page  struct {
				NextCursor string `json:"next_cursor"`
				HasMore    bool   `json:"has_more"`
			} `json:"page"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return out, err
		}
		for _, it := range page.Items {
			if !it.Completed || strings.TrimSpace(it.ProfileID) == "" {
				continue
			}
			ts, ok := parseFlexTime(it.EndedAt)
			if !ok {
				ts, ok = parseFlexTime(it.StoppedAt)
			}
			if !ok {
				ts = time.Time{}
			}
			if prev, exists := out[it.ProfileID]; !exists || (!ts.IsZero() && (prev.IsZero() || ts.After(prev))) {
				out[it.ProfileID] = ts
			}
		}
		if !page.Page.HasMore || page.Page.NextCursor == "" {
			break
		}
		cursor = page.Page.NextCursor
	}
	return out, nil
}

// FetchProfileCatalogItemWatched queries GET /api/v2/catalog/items/{id} with X-Profile-Id (works for same-account profiles, including manual watches).
func (a *App) FetchProfileCatalogItemWatched(ctx context.Context, trace *RunTrace, profileID, contentID string) (watched bool, watchedAt time.Time, err error) {
	if strings.TrimSpace(profileID) == "" || strings.TrimSpace(contentID) == "" {
		return false, time.Time{}, nil
	}
	path := "/api/v2/catalog/items/" + url.PathEscape(contentID)
	raw, statusCode, reqErr := a.siloRequestWithTrace(ctx, trace, http.MethodGet, path, nil, map[string]string{
		"X-Profile-Id": strings.TrimSpace(profileID),
	})
	if reqErr != nil {
		if statusCode == http.StatusNotFound && strings.HasPrefix(strings.TrimSpace(contentID), "local-") {
			return false, time.Time{}, nil
		}
		return false, time.Time{}, reqErr
	}
	var detail struct {
		UserState *struct {
			Played bool `json:"played"`
		} `json:"user_state"`
		Watch *struct {
			WatchedAt string `json:"watched_at"`
			Completed bool   `json:"completed"`
		} `json:"watch"`
	}
	if err := json.Unmarshal(raw, &detail); err != nil {
		return false, time.Time{}, err
	}
	isPlayed := (detail.UserState != nil && detail.UserState.Played) || (detail.Watch != nil && detail.Watch.Completed)
	if !isPlayed {
		return false, time.Time{}, nil
	}
	if detail.Watch != nil {
		if ts, ok := parseFlexTime(detail.Watch.WatchedAt); ok {
			return true, ts, nil
		}
	}
	return true, time.Time{}, nil
}

// triggerSiloLibraryScan asks Silo Server to scan movie libraries (or runs the scan_libraries task as fallback).
func (a *App) triggerSiloLibraryScan(ctx context.Context, trace *RunTrace) error {
	if a.isDryRunMode() {
		if trace != nil {
			trace.DryRunAction("SILO_SCAN", "/api/v2/scan", "blocked library scan in Dry-Run mode")
		}
		return nil
	}
	libs, err := a.FetchSiloLibraries(ctx)
	var targetLibIDs []string
	if err == nil && len(libs) > 0 {
		for _, lib := range libs {
			if lib.Enabled && strings.EqualFold(strings.TrimSpace(lib.Type), "movies") && strings.TrimSpace(lib.ID) != "" {
				targetLibIDs = append(targetLibIDs, lib.ID)
			}
		}
		if len(targetLibIDs) == 0 {
			for _, lib := range libs {
				if lib.Enabled && strings.TrimSpace(lib.ID) != "" {
					targetLibIDs = append(targetLibIDs, lib.ID)
				}
			}
		}
	}
	scannedAny := false
	var lastErr error
	for _, libID := range targetLibIDs {
		_, code, scanErr := a.siloRequestWithTrace(ctx, trace, http.MethodPost, "/api/v2/scan", map[string]string{
			"library_id": libID,
		}, nil)
		if scanErr == nil && code >= 200 && code < 300 {
			scannedAny = true
		} else if scanErr != nil {
			lastErr = scanErr
		}
	}
	if scannedAny {
		return nil
	}
	_, code, taskErr := a.siloRequestWithTrace(ctx, trace, http.MethodPost, "/api/v2/admin/tasks/scan_libraries/run", nil, nil)
	if taskErr == nil && code >= 200 && code < 300 {
		return nil
	}
	if taskErr != nil {
		return taskErr
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("failed to trigger Silo library scan")
}
