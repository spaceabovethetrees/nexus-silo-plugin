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
					_ = a.ReconcileSiloCollections(bgCtx)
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
		heroBackdrops := a.GetOrWarmHeroBackdrops()

		a.mu.RLock()
		epoch := a.cacheEpoch
		if epoch == 0 {
			epoch = 1
		}
		resp := StateResponse{
			PluginVersion:          pluginVersion,
			HasMDBListKey:          a.state.MDBListAPIKey != "",
			HasSiloKey:             a.state.SiloAPIKey != "",
			IsSupporter:            a.isSupporterTierLocked(),
			CacheEpoch:             epoch,
			AutoSyncOnEvent:        a.isAutoSyncOnEventEnabled(),
			PosterSettings:         normalizePosterMasterSettings(a.state.PosterSettings),
			BuiltinPosterTemplates: BuiltinPosterTemplates(),
			PosterFonts:            GetPosterFontCatalog(),
			RateLimit:              a.state.RateLimit,
			Profile:                a.state.Profile,
			Stats:                  a.state.Stats,
			Achievements:           a.state.Achievements,
			HeroBackdrops:          heroBackdrops,
			WatchlistID:            WatchlistListID,
			PosterBackfillRunning:  a.isPosterBackfillRunning(),
			Lists:                  a.state.CachedLists,
			Rules:                  a.state.Rules,
			Libraries:              a.cachedLibs,
			Scheduler:              a.cachedSched,
			Job:                    a.getJobStatus(),
			LastFullSync:           a.state.LastFullSync,
			LastSyncTrigger:        a.state.LastSyncTrigger,
			LastRefreshAt:          a.state.LastRefreshAt,
			SiloPublicURL:          pubURL,
			HostLanguage:           a.cachedLang,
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
		prev := a.state.AutoSyncOnEvent == nil || *a.state.AutoSyncOnEvent
		if body.AutoSyncOnEvent != nil {
			a.state.AutoSyncOnEvent = body.AutoSyncOnEvent
		}
		val := a.state.AutoSyncOnEvent == nil || *a.state.AutoSyncOnEvent
		changed := prev != val
		if changed {
			a.cacheEpoch++
		}
		_ = a.saveStateLocked()
		a.mu.Unlock()
		if changed {
			a.enqueueJob(JobRequest{Kind: "posters", SingleListID: 0})
		}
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
		incomingDesc := sanitizeRuleDescription(incoming.Description)
		incoming.PosterText = strings.TrimSpace(incoming.PosterText)
		if incoming.PosterCustom != nil {
			norm := normalizePosterConfig(*incoming.PosterCustom)
			incoming.PosterCustom = &norm
		}

		a.mu.Lock()
		master := normalizePosterMasterSettings(a.state.PosterSettings)
		autoSyncLib := a.state.AutoSyncOnEvent == nil || *a.state.AutoSyncOnEvent
		var meta MDBListMeta
		var hasMeta bool
		for _, cl := range a.state.CachedLists {
			if cl.ID == incoming.ListID {
				meta = cl
				hasMeta = true
				break
			}
		}

		if existing, ok := a.state.Rules[incoming.ListID]; ok {
			incoming.SiloCollectionID = existing.SiloCollectionID
			incoming.LastSyncAt = existing.LastSyncAt
			incoming.LastMatchedCount = existing.LastMatchedCount
			incoming.LastTotalCount = existing.LastTotalCount
			incoming.LastStatus = existing.LastStatus
			incoming.LastSyncedDescription = existing.LastSyncedDescription
			incoming.LastPosterHash = existing.LastPosterHash
			incoming.SiloPosterIsCollage = existing.SiloPosterIsCollage
			incoming.PendingLibraryPush = existing.PendingLibraryPush || !sameStringSet(existing.LibraryIDs, incoming.LibraryIDs)
			incoming.PendingTitlePush = existing.PendingTitlePush || (strings.TrimSpace(existing.CustomTitle) != strings.TrimSpace(incoming.CustomTitle))
			incoming.PendingDescriptionPush = existing.PendingDescriptionPush || (sanitizeRuleDescription(existing.Description) != incomingDesc)
			incoming.Description = incomingDesc

			oldHash := ComputePosterSpecHash(resolvePosterSpec(existing, meta, hasMeta, master, autoSyncLib))
			newHash := ComputePosterSpecHash(resolvePosterSpec(&incoming, meta, hasMeta, master, autoSyncLib))
			posterChanged := oldHash != newHash ||
				isPosterEnabledForRule(existing, master) != isPosterEnabledForRule(&incoming, master) ||
				isPosterAutoTitleForRule(existing) != isPosterAutoTitleForRule(&incoming) ||
				isPosterUseDefaultForRule(existing) != isPosterUseDefaultForRule(&incoming)
			incoming.PendingPosterPush = existing.PendingPosterPush || posterChanged
			if posterChanged {
				a.cacheEpoch++
			}

			if incoming.Enabled {
				incoming.DeletedInSilo = false
			}
		} else {
			incoming.Description = incomingDesc
			incoming.PendingPosterPush = isPosterEnabledForRule(&incoming, master)
		}
		a.state.Rules[incoming.ListID] = &incoming
		err := a.saveStateLocked()
		a.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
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
		var reqMeta MDBListMeta
		if strings.EqualFold(strings.TrimSpace(body.Category), "official") {
			slug := strings.TrimSpace(body.Slug)
			if slug == "" {
				http.Error(w, "invalid official list slug", http.StatusBadRequest)
				return
			}
			desc := body.Description
			reqMeta = MDBListMeta{
				ID:          body.ListID,
				Name:        strings.TrimSpace(body.Name),
				Slug:        slug,
				UserName:    "official",
				Category:    "official",
				Description: &desc,
				Items:       body.Items,
				Movies:      body.Movies,
				Shows:       body.Shows,
			}
		} else {
			if body.ListID <= 0 {
				http.Error(w, "invalid list_id", http.StatusBadRequest)
				return
			}
			reqMeta = MDBListMeta{ID: body.ListID}
		}
		addedID, err := a.SaveDiscoverList(r.Context(), reqMeta, body.MediaType)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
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
		if err := a.RemoveDiscoverList(r.Context(), body.ListID); err != nil {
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

	mux.HandleFunc("GET /api/poster/preview", func(w http.ResponseWriter, r *http.Request) {
		listID, _ := strconv.Atoi(r.URL.Query().Get("list_id"))

		a.mu.RLock()
		rule := a.state.Rules[listID]
		var meta MDBListMeta
		var hasMeta bool
		for _, cl := range a.state.CachedLists {
			if cl.ID == listID {
				meta = cl
				hasMeta = true
				break
			}
		}
		master := normalizePosterMasterSettings(a.state.PosterSettings)
		autoSyncLib := a.state.AutoSyncOnEvent == nil || *a.state.AutoSyncOnEvent
		a.mu.RUnlock()

		var spec CollectionPosterSpec
		if listID == 0 {
			spec = CollectionPosterSpec{
				Text:            "Nexus Collection",
				Config:          master.DefaultConfig,
				SyncEnabled:     true,
				AutoSyncLibrary: autoSyncLib,
			}
		} else {
			spec = resolvePosterSpec(rule, meta, hasMeta, master, autoSyncLib)
		}

		jpgBytes, err := RenderPosterJPEG(spec)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_, _ = w.Write(jpgBytes)
	})

	mux.HandleFunc("POST /api/poster/preview", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ListID           int           `json:"list_id"`
			Text             string        `json:"text"`
			PosterText       string        `json:"poster_text"`
			PosterUseDefault *bool         `json:"poster_use_default"`
			PosterTemplateID string        `json:"poster_template_id"`
			PosterCustom     *PosterConfig `json:"poster_custom"`
			Config           *PosterConfig `json:"config"`
			SyncEnabled      *bool         `json:"sync_enabled"`
			AutoSyncLibrary  *bool         `json:"auto_sync_library"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		a.mu.RLock()
		master := normalizePosterMasterSettings(a.state.PosterSettings)
		autoSyncLib := a.state.AutoSyncOnEvent == nil || *a.state.AutoSyncOnEvent
		existingRule := a.state.Rules[body.ListID]
		var meta MDBListMeta
		var hasMeta bool
		for _, cl := range a.state.CachedLists {
			if cl.ID == body.ListID {
				meta = cl
				hasMeta = true
				break
			}
		}
		a.mu.RUnlock()

		if body.AutoSyncLibrary != nil {
			autoSyncLib = *body.AutoSyncLibrary
		}

		var spec CollectionPosterSpec
		if body.ListID != 0 {
			var tempRule ListSyncRule
			if existingRule != nil {
				tempRule = *existingRule
			} else {
				tempRule.ListID = body.ListID
			}
			if body.PosterText != "" || body.Text != "" {
				txt := body.PosterText
				if txt == "" {
					txt = body.Text
				}
				tempRule.PosterText = txt
			} else {
				tempRule.PosterText = ""
			}
			if body.PosterUseDefault != nil {
				tempRule.PosterUseDefault = body.PosterUseDefault
			}
			if body.PosterTemplateID != "" {
				tempRule.PosterTemplateID = body.PosterTemplateID
			}
			if body.Config != nil {
				cfg := normalizePosterConfig(*body.Config)
				tempRule.PosterCustom = &cfg
				tempRule.PosterUseDefault = boolPtr(false)
			} else if body.PosterCustom != nil {
				cfg := normalizePosterConfig(*body.PosterCustom)
				tempRule.PosterCustom = &cfg
			}
			if body.SyncEnabled != nil {
				tempRule.Enabled = *body.SyncEnabled
			}
			spec = resolvePosterSpec(&tempRule, meta, hasMeta, master, autoSyncLib)
		} else {
			cfg := master.DefaultConfig
			if body.Config != nil {
				cfg = normalizePosterConfig(*body.Config)
			} else if body.PosterCustom != nil {
				cfg = normalizePosterConfig(*body.PosterCustom)
			}
			txt := strings.TrimSpace(body.Text)
			if txt == "" {
				txt = strings.TrimSpace(body.PosterText)
			}
			if txt == "" {
				txt = "Nexus Collection"
			}
			syncEnabled := true
			if body.SyncEnabled != nil {
				syncEnabled = *body.SyncEnabled
			}
			spec = CollectionPosterSpec{
				Text:            truncatePosterTitle(txt, posterMaxTitleRunes),
				Config:          cfg,
				SyncEnabled:     syncEnabled,
				AutoSyncLibrary: autoSyncLib,
			}
		}

		jpgBytes, err := RenderPosterJPEG(spec)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_, _ = w.Write(jpgBytes)
	})

	mux.HandleFunc("PUT /api/poster/settings", func(w http.ResponseWriter, r *http.Request) {
		var incoming PosterMasterSettings
		if err := json.NewDecoder(r.Body).Decode(&incoming); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		normalized := normalizePosterMasterSettings(incoming)

		a.mu.Lock()
		a.state.PosterSettings = normalized
		a.cacheEpoch++
		err := a.saveStateLocked()
		a.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		a.writeLog("INFO", "CONFIG", fmt.Sprintf("Updated Poster Designer Master Settings (default_enabled=%v, template=%s)", *normalized.EnabledByDefault, normalized.DefaultTemplateID), "")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":              true,
			"poster_settings": normalized,
		})
	})

	mux.HandleFunc("POST /api/poster/regenerate", func(w http.ResponseWriter, r *http.Request) {
		a.enqueueJob(JobRequest{Kind: "posters", SingleListID: 1})
		w.WriteHeader(http.StatusAccepted)
	})

	mux.HandleFunc("GET /api/poster/artwork", func(w http.ResponseWriter, r *http.Request) {
		listID, err := strconv.Atoi(r.URL.Query().Get("list_id"))
		if err != nil || listID == 0 {
			http.Error(w, "invalid list_id", http.StatusBadRequest)
			return
		}

		a.mu.RLock()
		var meta MDBListMeta
		var hasMeta bool
		for _, cl := range a.state.CachedLists {
			if cl.ID == listID {
				meta = cl
				hasMeta = true
				break
			}
		}
		rule := a.state.Rules[listID]
		colID := ""
		if rule != nil {
			colID = rule.SiloCollectionID
		}
		a.mu.RUnlock()

		if !hasMeta {
			meta = MDBListMeta{ID: listID}
		}

		entries, cachedPosters, fetchErr := a.fetchMDBListItemsForMeta(r.Context(), meta, 60)
		if fetchErr != nil && len(cachedPosters) == 0 {
			http.Error(w, fetchErr.Error(), http.StatusBadGateway)
			return
		}

		var urls []string
		seenURL := make(map[string]bool)
		addURL := func(raw string) {
			u := normalizePosterURL(raw)
			if u == "" || seenURL[u] {
				return
			}
			seenURL[u] = true
			urls = append(urls, u)
		}

		// Prioritize matched Silo collection items first when available.
		if colID != "" && len(entries) > 0 {
			membersRaw, _, mErr := a.siloRequest(r.Context(), http.MethodGet, "/api/v2/admin/collections/"+colID+"/items?limit=100", nil, nil)
			if mErr == nil {
				var members struct {
					Items []struct {
						MediaItemID string `json:"media_item_id"`
					} `json:"items"`
				}
				if json.Unmarshal(membersRaw, &members) == nil && len(members.Items) > 0 {
					memberSet := make(map[string]bool, len(members.Items))
					for _, m := range members.Items {
						memberSet[m.MediaItemID] = true
					}
					if catalog, cErr := a.buildSiloCatalogIndex(r.Context()); cErr == nil {
						tmdbMatched := make(map[string]bool)
						tvdbMatched := make(map[string]bool)
						imdbMatched := make(map[string]bool)
						for _, ci := range catalog {
							if !memberSet[ci.ContentID] {
								continue
							}
							if ci.TMDBID != "" {
								tmdbMatched[ci.TMDBID] = true
							}
							if ci.TVDBID != "" {
								tvdbMatched[ci.TVDBID] = true
							}
							if ci.IMDBID != "" {
								imdbMatched[ci.IMDBID] = true
							}
						}
						for _, entry := range entries {
							if len(urls) >= 10 {
								break
							}
							tmdbVal := entry.IDs.TMDB
							if tmdbVal == 0 {
								tmdbVal = entry.ID
							}
							tvdbVal := entry.IDs.TVDB
							if tvdbVal == 0 {
								tvdbVal = entry.TVDBID
							}
							imdbVal := entry.IDs.IMDB
							if imdbVal == "" {
								imdbVal = entry.IMDBID
							}
							if (tmdbVal > 0 && tmdbMatched[strconv.Itoa(tmdbVal)]) ||
								(tvdbVal > 0 && tvdbMatched[strconv.Itoa(tvdbVal)]) ||
								(imdbVal != "" && imdbMatched[imdbVal]) {
								addURL(entry.Poster)
							}
						}
					}
				}
			}
		}

		for _, entry := range entries {
			if len(urls) >= 10 {
				break
			}
			addURL(entry.Poster)
		}
		for _, p := range cachedPosters {
			if len(urls) >= 10 {
				break
			}
			addURL(p)
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{"urls": urls})
	})

	mux.HandleFunc("POST /api/poster/extract-colors", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		primary, secondary, err := a.ExtractColorsFromImageURL(r.Context(), body.URL)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"primary_color":   primary,
			"secondary_color": secondary,
		})
	})

	mux.HandleFunc("DELETE /api/poster", func(w http.ResponseWriter, r *http.Request) {
		listID, err := strconv.Atoi(r.URL.Query().Get("list_id"))
		if err != nil || listID == 0 {
			http.Error(w, "invalid list_id", http.StatusBadRequest)
			return
		}
		a.mu.RLock()
		rule := a.state.Rules[listID]
		colID := ""
		if rule != nil {
			colID = rule.SiloCollectionID
		}
		a.mu.RUnlock()

		if colID != "" {
			if err := a.DeleteCollectionPoster(r.Context(), colID); err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
		}

		a.mu.Lock()
		if r := a.state.Rules[listID]; r != nil {
			r.LastPosterHash = ""
			r.PendingPosterPush = false
			r.SiloPosterIsCollage = true
			_ = a.saveStateLocked()
		}
		a.cacheEpoch++
		a.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})

	return mux
}
