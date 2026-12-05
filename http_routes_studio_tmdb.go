package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (a *App) registerStudioTMDBRoutes(mux *http.ServeMux) {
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
			masterRule := ListSyncRule{Enabled: true, PosterUseDefault: boolPtr(true)}
			spec = a.preparePosterSpec(r.Context(), 0, &masterRule, MDBListMeta{Name: "Nexus Collection"}, true, master, autoSyncLib, false)
		} else {
			if listID == NexusTalkListID && !hasMeta {
				meta = MDBListMeta{ID: NexusTalkListID, Name: "Nexus Talk", Category: "nexus_talk"}
				hasMeta = true
			}
			spec = a.preparePosterSpec(r.Context(), listID, rule, meta, hasMeta, master, autoSyncLib, true)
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
			PosterAutoTitle  *bool         `json:"poster_auto_title"`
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

		var tempRule ListSyncRule
		if body.ListID != 0 && existingRule != nil {
			tempRule = *existingRule
		} else {
			tempRule.ListID = body.ListID
			tempRule.Enabled = true
		}
		if body.PosterAutoTitle != nil {
			tempRule.PosterAutoTitle = body.PosterAutoTitle
		}
		if body.PosterText != "" || body.Text != "" {
			txt := body.PosterText
			if txt == "" {
				txt = body.Text
			}
			tempRule.PosterText = txt
			if tempRule.PosterAutoTitle == nil && body.PosterText != "" {
				tempRule.PosterAutoTitle = boolPtr(false)
			}
		} else if body.ListID != 0 {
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

		if body.ListID == 0 {
			txt := strings.TrimSpace(body.Text)
			if txt == "" {
				txt = strings.TrimSpace(body.PosterText)
			}
			if txt == "" {
				txt = "Nexus Collection"
			}
			meta = MDBListMeta{Name: txt}
			hasMeta = true
			tempRule.PosterText = txt
			tempRule.PosterAutoTitle = boolPtr(false)
		} else if body.ListID == NexusTalkListID && !hasMeta {
			meta = MDBListMeta{ID: NexusTalkListID, Name: "Nexus Talk", Category: "nexus_talk"}
			hasMeta = true
		}

		spec := a.preparePosterSpec(r.Context(), body.ListID, &tempRule, meta, hasMeta, master, autoSyncLib, false)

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
		userTplCount := 0
		seenUserTpl := make(map[string]bool)
		for _, tpl := range incoming.Templates {
			id := strings.TrimSpace(tpl.ID)
			name := strings.TrimSpace(tpl.Name)
			if id == "" || name == "" || tpl.BuiltIn || seenUserTpl[id] {
				continue
			}
			seenUserTpl[id] = true
			userTplCount++
		}
		if userTplCount > posterMaxUserTemplates {
			http.Error(w, fmt.Sprintf("maximum %d saved user templates allowed", posterMaxUserTemplates), http.StatusBadRequest)
			return
		}

		normalized := normalizePosterMasterSettings(incoming)

		a.mu.Lock()
		a.state.PosterSettings = normalized
		a.cacheEpoch++
		hasSiloKey := a.state.SiloAPIKey != ""
		rawState, err := a.serializeStateLocked()
		a.mu.Unlock()
		if err == nil {
			err = a.writeSerializedState(rawState)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		skipJob := r.URL.Query().Get("skip_job") == "1" || r.URL.Query().Get("skip_job") == "true"
		if hasSiloKey && !skipJob {
			a.enqueueJob(JobRequest{Kind: "posters", SingleListID: 0})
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
		listID, _ := strconv.Atoi(r.URL.Query().Get("list_id"))
		shuffle := r.URL.Query().Get("shuffle") == "1" || r.URL.Query().Get("shuffle") == "true"
		source := strings.TrimSpace(r.URL.Query().Get("source"))
		genre := strings.TrimSpace(r.URL.Query().Get("genre"))
		if genre == "" && strings.HasPrefix(strings.ToLower(source), "genre:") {
			genre = strings.TrimSpace(source[len("genre:"):])
		}

		var allURLs []string
		if genre != "" {
			if a.tmdbAPIKey() == "" {
				http.Error(w, "TMDB API key is not configured", http.StatusBadRequest)
				return
			}
			var err error
			allURLs, err = a.collectTMDBGenreTextlessArtworkURLs(r.Context(), genre, shuffle)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
		} else {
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

			allURLs = a.collectListArtworkURLs(r.Context(), listID, meta, hasMeta, colID, shuffle)
		}

		total := len(allURLs)
		urls := allURLs
		if len(urls) > 18 {
			urls = urls[:18]
		}
		if urls == nil {
			urls = []string{}
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"urls":  urls,
			"total": total,
		})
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
		var listName string
		if r := a.state.Rules[listID]; r != nil {
			listName = strings.TrimSpace(r.CustomTitle)
			r.LastPosterHash = ""
			r.PendingPosterPush = false
			r.SiloPosterIsCollage = true
			_ = a.saveStateLocked()
		}
		for _, cl := range a.state.CachedLists {
			if cl.ID == listID && listName == "" {
				listName = cl.Name
				break
			}
		}
		a.cacheEpoch++
		a.mu.Unlock()
		if a.eventStore != nil {
			a.eventStore.RecordEvent(LedgerEvent{
				Module:      "nexus_poster",
				Provider:    "silo",
				MediaType:   "mixed",
				Category:    "poster",
				Severity:    "info",
				ListID:      listID,
				ListName:    listName,
				Summary:     fmt.Sprintf("Deleted custom collection poster for list #%d", listID),
				TimestampMs: time.Now().UTC().UnixMilli(),
			})
		}
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("PUT /api/tmdb/settings", func(w http.ResponseWriter, r *http.Request) {
		var incoming TMDBBackdropSettings
		if err := json.NewDecoder(r.Body).Decode(&incoming); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		normalized := normalizeTMDBBackdropSettings(incoming)
		a.mu.Lock()
		a.state.TMDBSettings = normalized
		rawState, err := a.serializeStateLocked()
		a.mu.Unlock()
		if err == nil {
			err = a.writeSerializedState(rawState)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		a.writeLog("INFO", "CONFIG", fmt.Sprintf("Updated TMDB backdrop settings (interval=%ds, fade=%ds, ken_burns=%s)", normalized.SlideIntervalSec, normalized.FadeDurationSec, normalized.KenBurnsMode), "")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":            true,
			"tmdb_settings": normalized,
		})
	})


	mux.HandleFunc("POST /api/tmdb/backdrops/refresh", func(w http.ResponseWriter, r *http.Request) {
		if !a.isTMDBValid() && !a.isMDBListValid() {
			http.Error(w, "TMDB or MDBList credentials are required to refresh backdrops", http.StatusBadRequest)
			return
		}
		backdrops, err := a.ForceRefreshHeroBackdrops(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		src := "mdblist"
		if a.isTMDBValid() {
			src = "tmdb"
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":             true,
			"source":         src,
			"hero_backdrops": backdrops,
			"count":          len(backdrops),
		})
	})

	mux.HandleFunc("GET /api/tmdb/search", func(w http.ResponseWriter, r *http.Request) {
		if a.tmdbAPIKey() == "" {
			http.Error(w, "TMDB API key is not configured", http.StatusBadRequest)
			return
		}
		mediaType := strings.TrimSpace(r.URL.Query().Get("type"))
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		results, err := a.SearchTMDBTitles(r.Context(), mediaType, q)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if results == nil {
			results = []TMDBSearchResult{}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": results,
		})
	})

	mux.HandleFunc("GET /api/tmdb/title-posters", func(w http.ResponseWriter, r *http.Request) {
		if a.tmdbAPIKey() == "" {
			http.Error(w, "TMDB API key is not configured", http.StatusBadRequest)
			return
		}
		mediaType := strings.TrimSpace(r.URL.Query().Get("type"))
		tmdbID, err := strconv.Atoi(r.URL.Query().Get("tmdb_id"))
		if err != nil || tmdbID <= 0 {
			http.Error(w, "invalid tmdb_id", http.StatusBadRequest)
			return
		}
		shuffle := r.URL.Query().Get("shuffle") == "1" || r.URL.Query().Get("shuffle") == "true"

		allURLs, err := a.GetTMDBTitlePosters(r.Context(), mediaType, tmdbID, shuffle)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		total := len(allURLs)
		urls := allURLs
		if len(urls) > 18 {
			urls = urls[:18]
		}
		if urls == nil {
			urls = []string{}
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"urls":  urls,
			"total": total,
		})
	})

	mux.HandleFunc("GET /api/poster/catalog", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		writeJSONWithGzip(w, r, PosterCatalogResponse{
			BuiltinPosterTemplates: BuiltinPosterTemplates(),
			PosterFonts:            GetPosterFontCatalog(),
			PosterEmojis:           GetPosterEmojiCatalog(),
		})
	})

	mux.HandleFunc("GET /api/poster/emojis", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"emojis": GetPosterEmojiCatalog(),
		})
	})

	mux.HandleFunc("GET /api/poster/emoji", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("code")
		if q == "" {
			q = r.URL.Query().Get("emoji")
		}
		pngBytes, ok := getEmojiPNGBytes(q)
		if !ok {
			http.Error(w, "emoji not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		_, _ = w.Write(pngBytes)
	})

}
