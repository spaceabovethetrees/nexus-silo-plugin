package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	localeTagRe  = regexp.MustCompile(`^[A-Za-z0-9]{1,8}(?:-[A-Za-z0-9]{1,8})*$`)
	stylesLinkRe = regexp.MustCompile(`<link\s+rel="stylesheet"\s+href="\./styles\.css"\s*/?>`)
	appScriptRe  = regexp.MustCompile(`<script\s+src="\./app\.js"\s*></script>`)
)

func extractHostLocale(r *http.Request) string {
	for _, hdr := range []string{r.Header.Get("X-Silo-Locale"), r.Header.Get("Accept-Language")} {
		for _, part := range strings.Split(hdr, ",") {
			tag := strings.TrimSpace(strings.SplitN(part, ";", 2)[0])
			tag = strings.ReplaceAll(tag, "_", "-")
			if tag != "" && localeTagRe.MatchString(tag) {
				return tag
			}
		}
	}
	return "en"
}

func (a *App) buildHTTPMux() *http.ServeMux {
	mux := http.NewServeMux()
	uiSub, _ := fs.Sub(embeddedUI, "ui")
	fileServer := http.FileServer(http.FS(uiSub))

	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			fileServer.ServeHTTP(w, r)
			return
		}
		data, err := embeddedUI.ReadFile("ui/index.html")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		cssData, err := embeddedUI.ReadFile("ui/styles.css")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		jsData, err := embeddedUI.ReadFile("ui/app.js")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		html := string(data)
		html = stylesLinkRe.ReplaceAllLiteralString(html, "<style>\n"+string(cssData)+"\n</style>")
		html = appScriptRe.ReplaceAllLiteralString(html, "<script>\n"+string(jsData)+"\n</script>")
		lang := extractHostLocale(r)
		html = strings.Replace(html, `data-host-lang="en"`, `data-host-lang="`+lang+`"`, 1)
		if strings.EqualFold(r.Header.Get("X-Silo-Theme"), "light") {
			html = strings.Replace(html, `data-theme="midnight-cinema"`, `data-theme="midnight-cinema" class="light"`, 1)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
	})

	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		a.mu.RLock()
		needInitial := a.state.MDBListAPIKey != "" && len(a.state.CachedLists) == 0
		shouldBgSyncMeta := !a.metaSyncing && !a.getJobStatus().Running
		a.mu.RUnlock()

		if needInitial && !a.getJobStatus().Running {
			a.enqueueJob(JobRequest{Kind: "refresh"})
		}

		if shouldBgSyncMeta {
			a.mu.Lock()
			if !a.metaSyncing {
				a.metaSyncing = true
				go func() {
					defer func() {
						a.mu.Lock()
						a.metaSyncing = false
						a.mu.Unlock()
					}()
					bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_, _ = a.ReconcileSiloCollections(bgCtx)
					if libs, err := a.FetchSiloLibraries(bgCtx); err == nil {
						a.mu.Lock()
						a.cachedLibs = libs
						a.mu.Unlock()
					}
					sched := a.FetchSiloSchedulerInfo(bgCtx)
					a.mu.Lock()
					a.cachedSched = sched
					a.mu.Unlock()
					_ = a.FetchSiloPrimaryLanguage(bgCtx)
				}()
			}
			a.mu.Unlock()
		}

		pubURL := a.resolveSiloPublicURL(r)

		a.mu.RLock()
		resp := map[string]any{
			"plugin_version":          pluginVersion,
			"has_mdblist_key":         a.state.MDBListAPIKey != "",
			"has_silo_key":            a.state.SiloAPIKey != "",
			"auto_sync_on_event":      a.isAutoSyncOnEventEnabled(),
			"rate_limit":              a.state.RateLimit,
			"profile":                 a.state.Profile,
			"stats":                   a.state.Stats,
			"achievements":            a.state.Achievements,
			"watchlist_id":            WatchlistListID,
			"poster_backfill_running": a.isPosterBackfillRunning(),
			"lists":                   a.state.CachedLists,
			"rules":                   a.state.Rules,
			"libraries":               a.cachedLibs,
			"scheduler":               a.cachedSched,
			"job":                     a.getJobStatus(),
			"last_full_sync":          a.state.LastFullSync,
			"last_sync_trigger":       a.state.LastSyncTrigger,
			"last_refresh_at":         a.state.LastRefreshAt,
			"silo_public_url":         pubURL,
			"host_language":           a.cachedLang,
		}
		a.mu.RUnlock()

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(resp)
	})

	mux.HandleFunc("PUT /api/settings", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			AutoSyncOnEvent *bool `json:"auto_sync_on_event"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		a.mu.Lock()
		if body.AutoSyncOnEvent != nil {
			a.state.AutoSyncOnEvent = body.AutoSyncOnEvent
		}
		_ = a.saveStateLocked()
		val := a.isAutoSyncOnEventEnabled()
		a.mu.Unlock()
		a.writeLog("INFO", "CONFIG", fmt.Sprintf("Auto-sync on Silo library event set to %v", val), "")
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("POST /api/schedule", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			IntervalMinutes int `json:"interval_minutes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := a.UpdateSiloTaskSchedule(r.Context(), body.IntervalMinutes); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("POST /api/refresh", func(w http.ResponseWriter, r *http.Request) {
		a.enqueueJob(JobRequest{Kind: "refresh"})
		w.WriteHeader(http.StatusAccepted)
	})

	mux.HandleFunc("PUT /api/rules", func(w http.ResponseWriter, r *http.Request) {
		var incoming ListSyncRule
		if err := json.NewDecoder(r.Body).Decode(&incoming); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		incomingDesc := normalizeDescription(incoming.Description)

		a.mu.Lock()
		var colIDToPatch string
		var shouldPatchDesc bool
		if existing, ok := a.state.Rules[incoming.ListID]; ok {
			incoming.SiloCollectionID = existing.SiloCollectionID
			incoming.LastSyncAt = existing.LastSyncAt
			incoming.LastMatchedCount = existing.LastMatchedCount
			incoming.LastTotalCount = existing.LastTotalCount
			incoming.LastStatus = existing.LastStatus
			incoming.PendingLibraryPush = existing.PendingLibraryPush || !sameStringSet(existing.LibraryIDs, incoming.LibraryIDs)
			incoming.PendingTitlePush = existing.PendingTitlePush || (strings.TrimSpace(existing.CustomTitle) != strings.TrimSpace(incoming.CustomTitle))

			descChanged := incoming.DescriptionInitialized &&
				(!existing.DescriptionInitialized || incomingDesc != normalizeDescription(existing.Description))
			if descChanged {
				incoming.Description = incomingDesc
				incoming.LastSyncedDescription = incomingDesc
				incoming.DescriptionInitialized = true
				if incoming.SiloCollectionID != "" {
					colIDToPatch = incoming.SiloCollectionID
					shouldPatchDesc = true
				}
			} else {
				incoming.Description = existing.Description
				incoming.LastSyncedDescription = existing.LastSyncedDescription
				incoming.DescriptionInitialized = existing.DescriptionInitialized
			}

			if incoming.Enabled {
				incoming.DeletedInSilo = false
			}
		} else {
			incoming.Description = incomingDesc
			if incoming.DescriptionInitialized {
				incoming.LastSyncedDescription = incomingDesc
			}
		}
		a.state.Rules[incoming.ListID] = &incoming
		err := a.saveStateLocked()
		a.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		if shouldPatchDesc && colIDToPatch != "" {
			if _, _, patchErr := a.siloRequest(r.Context(), http.MethodPatch, "/api/v2/admin/collections/"+colIDToPatch, map[string]any{
				"description": incomingDesc,
			}, map[string]string{"If-Match": "*"}); patchErr != nil {
				a.writeLog("WARN", "COLLECTION", fmt.Sprintf("Failed updating description for Silo collection %s (list #%d)", colIDToPatch, incoming.ListID), patchErr.Error())
			} else {
				a.writeLog("INFO", "COLLECTION", fmt.Sprintf("Updated description for Silo collection %s (list #%d)", colIDToPatch, incoming.ListID), "")
			}
		}

		a.writeLog("INFO", "CONFIG", fmt.Sprintf("Updated rule for list #%d (enabled=%v, libs=%v)", incoming.ListID, incoming.Enabled, incoming.LibraryIDs), "")
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("POST /api/sync", func(w http.ResponseWriter, r *http.Request) {
		listID, _ := strconv.Atoi(r.URL.Query().Get("list_id"))
		a.enqueueJob(JobRequest{Kind: "sync", SingleListID: listID, Trigger: "manual"})
		w.WriteHeader(http.StatusAccepted)
	})

	mux.HandleFunc("POST /api/delete-collection", func(w http.ResponseWriter, r *http.Request) {
		listID, err := strconv.Atoi(r.URL.Query().Get("list_id"))
		if err != nil || listID == 0 {
			http.Error(w, "invalid list_id", http.StatusBadRequest)
			return
		}
		if err := a.DeleteSiloCollection(r.Context(), listID); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("GET /api/mdblist/discover", func(w http.ResponseWriter, r *http.Request) {
		mode := strings.TrimSpace(r.URL.Query().Get("mode"))
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if q == "" {
			q = strings.TrimSpace(r.URL.Query().Get("query"))
		}
		media := strings.TrimSpace(r.URL.Query().Get("media"))
		if media == "" {
			media = strings.TrimSpace(r.URL.Query().Get("mediatype"))
		}
		results, err := a.DiscoverMDBListWithMedia(r.Context(), mode, q, media)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	})

	mux.HandleFunc("POST /api/mdblist/like", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ListID      int    `json:"list_id"`
			Category    string `json:"category"`
			Slug        string `json:"slug"`
			Name        string `json:"name"`
			Description string `json:"description"`
			MediaType   string `json:"mediatype"`
			Items       int    `json:"items"`
			Movies      int    `json:"movies"`
			Shows       int    `json:"shows"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		var addedID int
		if strings.EqualFold(strings.TrimSpace(body.Category), "official") {
			slug := strings.TrimSpace(body.Slug)
			if slug == "" {
				http.Error(w, "invalid official list slug", http.StatusBadRequest)
				return
			}
			desc := body.Description
			reqMeta := MDBListMeta{
				ID:          body.ListID,
				Name:        strings.TrimSpace(body.Name),
				Slug:        slug,
				UserName:    "official",
				Source:      "official",
				Category:    "official",
				Description: &desc,
				Items:       body.Items,
				Movies:      body.Movies,
				Shows:       body.Shows,
			}
			var err error
			addedID, err = a.AddOfficialList(r.Context(), reqMeta, body.MediaType)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
		} else {
			if body.ListID <= 0 {
				http.Error(w, "invalid list_id", http.StatusBadRequest)
				return
			}
			if err := a.LikeMDBList(r.Context(), body.ListID); err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			addedID = body.ListID
		}
		a.mu.RLock()
		resp := map[string]any{
			"ok":            true,
			"added_list_id": addedID,
			"lists":         a.state.CachedLists,
			"rules":         a.state.Rules,
		}
		a.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})

	mux.HandleFunc("POST /api/mdblist/unlike", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ListID int `json:"list_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ListID == 0 || body.ListID == WatchlistListID {
			http.Error(w, "invalid list_id", http.StatusBadRequest)
			return
		}
		if err := a.UnlikeMDBList(r.Context(), body.ListID); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		a.mu.RLock()
		resp := map[string]any{
			"ok":    true,
			"lists": a.state.CachedLists,
			"rules": a.state.Rules,
		}
		a.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})

	mux.HandleFunc("GET /api/logs", func(w http.ResponseWriter, r *http.Request) {
		entries := a.readLogs()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"entries": entries})
	})

	mux.HandleFunc("GET /api/logs/anonymized", func(w http.ResponseWriter, r *http.Request) {
		report := a.BuildAnonymizedReportLog()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"report": report})
	})

	mux.HandleFunc("GET /api/changelog", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"markdown": embeddedChangelog,
			"version":  pluginVersion,
		})
	})

	mux.HandleFunc("DELETE /api/logs", func(w http.ResponseWriter, r *http.Request) {
		if err := a.clearLogs(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		a.writeLog("INFO", "SYSTEM", "Log cleared by administrator", "")
		w.WriteHeader(http.StatusNoContent)
	})

	return mux
}
