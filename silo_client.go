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
	"strings"
	"time"
)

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

	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		rdr = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, rdr)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	if body != nil {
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
		return nil, 0, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		if trace != nil {
			trace.APICall("SILO", method, path, resp.StatusCode, durMs, err)
		}
		return nil, resp.StatusCode, err
	}
	if resp.StatusCode >= 400 {
		apiErr := fmt.Errorf("Silo %s %s -> HTTP %d: %s", method, path, resp.StatusCode, string(respBytes))
		if trace != nil {
			trace.APICall("SILO", method, path, resp.StatusCode, durMs, apiErr)
		}
		return respBytes, resp.StatusCode, apiErr
	}
	if trace != nil {
		trace.APICall("SILO", method, path, resp.StatusCode, durMs, nil)
	}
	return respBytes, resp.StatusCode, nil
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

// FetchSiloSchedulerInfo reads the scheduled task state for this plugin from Silo Server.
func (a *App) FetchSiloSchedulerInfo(ctx context.Context) SchedulerInfo {
	var info SchedulerInfo
	raw, _, err := a.siloRequest(ctx, http.MethodGet, "/api/v2/admin/tasks", nil, nil)
	if err != nil {
		return info
	}
	var out struct {
		Items []struct {
			Key        string `json:"key"`
			Name       string `json:"name"`
			State      string `json:"state"`
			ManualOnly bool   `json:"manual_only"`
			NextRunAt  string `json:"next_run_at"`
			Triggers   []struct {
				Type       string `json:"type"`
				TimeOfDay  string `json:"time_of_day"`
				IntervalMs int64  `json:"interval_ms"`
			} `json:"triggers"`
			LastExecution *struct {
				CompletedAt string `json:"completed_at"`
				Status      string `json:"status"`
			} `json:"last_execution"`
		} `json:"items"`
	}
	if json.Unmarshal(raw, &out) != nil {
		return info
	}
	for _, t := range out.Items {
		if strings.Contains(t.Key, pluginID) || strings.Contains(t.Name, pluginID) {
			info.Found = true
			info.TaskKey = t.Key
			info.State = t.State
			info.NextRunAt = t.NextRunAt
			if t.LastExecution != nil {
				info.LastRunAt = t.LastExecution.CompletedAt
				info.LastStatus = t.LastExecution.Status
			}
			if t.ManualOnly || len(t.Triggers) == 0 {
				info.Enabled = false
				info.TriggerType = "manual"
			} else {
				info.Enabled = true
				tr := t.Triggers[0]
				info.TriggerType = tr.Type
				info.TimeOfDay = tr.TimeOfDay
				info.IntervalMs = tr.IntervalMs
			}
			break
		}
	}
	return info
}

// UpdateSiloTaskSchedule updates the Silo scheduled task trigger interval (0 = manual only).
func (a *App) UpdateSiloTaskSchedule(ctx context.Context, intervalMinutes int) error {
	sched := a.FetchSiloSchedulerInfo(ctx)
	taskKey := sched.TaskKey
	if taskKey == "" {
		taskKey = "plugin:" + pluginID + ":sync"
	}

	var triggers []map[string]any
	if intervalMinutes > 0 {
		triggers = []map[string]any{
			{
				"type":        "interval",
				"interval_ms": int64(intervalMinutes) * 60 * 1000,
			},
		}
	} else {
		triggers = []map[string]any{}
	}

	payload := map[string]any{
		"triggers": triggers,
	}

	encodedKey := url.PathEscape(taskKey)
	_, _, err := a.siloRequest(ctx, http.MethodPut, "/api/v2/admin/tasks/"+encodedKey+"/triggers", payload, map[string]string{
		"If-Match": "*",
	})
	if err != nil {
		a.writeLog("ERROR", "CONFIG", fmt.Sprintf("Failed updating task schedule (%d min)", intervalMinutes), err.Error())
		return err
	}

	updated := a.FetchSiloSchedulerInfo(ctx)
	a.mu.Lock()
	a.cachedSched = updated
	a.mu.Unlock()

	a.writeLog("INFO", "CONFIG", fmt.Sprintf("Updated scheduled sync interval to %d min", intervalMinutes), "")
	return nil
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

func (a *App) buildSiloCatalogIndexWithTrace(ctx context.Context, trace *RunTrace) ([]siloCatalogItem, error) {
	var all []siloCatalogItem
	for _, mediaType := range []string{"movie", "series"} {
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
