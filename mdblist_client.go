package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

func (a *App) mdblistRequest(ctx context.Context, method, endpoint string, query url.Values) ([]byte, error) {
	a.mu.RLock()
	apiKey := a.state.MDBListAPIKey
	a.mu.RUnlock()

	if apiKey == "" {
		return nil, fmt.Errorf("MDBList API key is not configured in plugin settings")
	}
	if query == nil {
		query = url.Values{}
	}
	query.Set("apikey", apiKey)

	base := a.mdblistBaseURL
	if base == "" {
		base = mdblistBase
	}
	reqURL := fmt.Sprintf("%s%s?%s", base, endpoint, query.Encode())
	req, err := http.NewRequestWithContext(ctx, method, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "nexus-silo-plugin/"+pluginVersion)

	resp, err := a.httpCli.Do(req)
	if err != nil {
		a.writeLog("ERROR", "API", fmt.Sprintf("MDBList %s failed: %s", method, endpoint), err.Error())
		return nil, err
	}
	defer resp.Body.Close()

	a.updateRateLimitFromHeaders(resp.Header)

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		retryAfter := parseRetryAfterDuration(resp.Header.Get("Retry-After"))
		a.setRateLimitBackoff(retryAfter)
		a.writeLog("WARN", "API", fmt.Sprintf("MDBList HTTP 429 rate limited on %s; pausing workers for %s", endpoint, retryAfter.Round(time.Second)), string(body))
		return nil, fmt.Errorf("MDBList HTTP 429: %s", string(body))
	}
	if resp.StatusCode >= 400 {
		a.writeLog("ERROR", "API", fmt.Sprintf("MDBList %s HTTP %d on %s", method, resp.StatusCode, endpoint), string(body))
		return nil, fmt.Errorf("MDBList HTTP %d: %s", resp.StatusCode, string(body))
	}
	a.clearRateLimitBackoff()
	return body, nil
}

func parseRetryAfterDuration(raw string) time.Duration {
	s := strings.TrimSpace(raw)
	if s != "" {
		if secs, err := strconv.Atoi(s); err == nil && secs > 0 {
			return time.Duration(secs) * time.Second
		}
		if ts, err := http.ParseTime(s); err == nil {
			if d := time.Until(ts); d > 0 {
				return d
			}
		}
	}
	return 60 * time.Second
}

func (a *App) isRateLimited() bool {
	a.mu.RLock()
	until := a.rateLimitedUntil
	a.mu.RUnlock()
	return !until.IsZero() && time.Now().Before(until)
}

func (a *App) setRateLimitBackoff(d time.Duration) {
	if d <= 0 {
		d = 60 * time.Second
	}
	until := time.Now().Add(d)
	a.mu.Lock()
	if until.After(a.rateLimitedUntil) {
		a.rateLimitedUntil = until
	}
	a.mu.Unlock()
}

func (a *App) clearRateLimitBackoff() {
	a.mu.Lock()
	a.rateLimitedUntil = time.Time{}
	a.mu.Unlock()
}

func (a *App) mdblistGET(ctx context.Context, endpoint string, query url.Values) ([]byte, error) {
	return a.mdblistRequest(ctx, http.MethodGet, endpoint, query)
}

func (a *App) mdblistPOSTJSON(ctx context.Context, endpoint string, payload any) ([]byte, error) {
	a.mu.RLock()
	apiKey := a.state.MDBListAPIKey
	a.mu.RUnlock()
	if apiKey == "" {
		return nil, fmt.Errorf("MDBList API key is not configured in plugin settings")
	}
	base := a.mdblistBaseURL
	if base == "" {
		base = mdblistBase
	}
	q := url.Values{}
	q.Set("apikey", apiKey)
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	reqURL := fmt.Sprintf("%s%s?%s", base, endpoint, q.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "nexus-silo-plugin/"+pluginVersion)

	resp, err := a.httpCli.Do(req)
	if err != nil {
		a.writeLog("ERROR", "API", fmt.Sprintf("MDBList POST failed: %s", endpoint), err.Error())
		return nil, err
	}
	defer resp.Body.Close()

	a.updateRateLimitFromHeaders(resp.Header)
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		retryAfter := parseRetryAfterDuration(resp.Header.Get("Retry-After"))
		a.setRateLimitBackoff(retryAfter)
		return nil, fmt.Errorf("MDBList HTTP 429: %s", string(body))
	}
	if resp.StatusCode >= 400 {
		a.writeLog("ERROR", "API", fmt.Sprintf("MDBList POST HTTP %d on %s", resp.StatusCode, endpoint), string(body))
		return nil, fmt.Errorf("MDBList HTTP %d: %s", resp.StatusCode, string(body))
	}
	a.clearRateLimitBackoff()
	return body, nil
}

// AddToMDBListWatchlist adds a movie or show to the user's MDBList Watchlist via POST /watchlist/items/add.
func (a *App) AddToMDBListWatchlist(ctx context.Context, mediaType string, tmdbID int, imdbID string) error {
	item := make(map[string]any)
	if tmdbID > 0 {
		item["tmdb"] = tmdbID
	}
	if cleanIMDB := strings.TrimSpace(imdbID); cleanIMDB != "" {
		item["imdb"] = cleanIMDB
	}
	if len(item) == 0 {
		return fmt.Errorf("missing TMDB or IMDb ID for MDBList watchlist")
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	key := "movies"
	if mt == "tv" || mt == "show" || mt == "series" {
		key = "shows"
	}
	payload := map[string]any{
		key: []map[string]any{item},
	}
	_, err := a.mdblistPOSTJSON(ctx, "/watchlist/items/add", payload)
	return err
}

func (a *App) updateRateLimitFromHeaders(h http.Header) {
	limStr := h.Get("X-RateLimit-Limit")
	remStr := h.Get("X-RateLimit-Remaining")
	rstStr := h.Get("X-RateLimit-Reset")
	if limStr == "" && remStr == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if v, err := strconv.Atoi(limStr); err == nil && v > 0 {
		a.state.RateLimit.Limit = v
	}
	if v, err := strconv.Atoi(remStr); err == nil {
		a.state.RateLimit.Remaining = v
		if a.state.RateLimit.Limit > 0 {
			a.state.RateLimit.Used = a.state.RateLimit.Limit - v
		}
	}
	if v, err := strconv.ParseInt(rstStr, 10, 64); err == nil {
		a.state.RateLimit.ResetUnix = v
	}
	a.state.RateLimit.LastChecked = time.Now().Format(time.RFC3339)
}

func normalizePosterURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "/") {
		return "https://image.tmdb.org/t/p/w342" + trimmed
	}
	return trimmed
}

func extractPreviewPosters(entries []mdblistEntry, maxCount int) []string {
	if maxCount <= 0 {
		return nil
	}
	var posters []string
	seen := make(map[string]bool, maxCount)
	for _, entry := range entries {
		u := normalizePosterURL(entry.Poster)
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		posters = append(posters, u)
		if len(posters) >= maxCount {
			break
		}
	}
	return posters
}

func normalizeMediaScope(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "movie", "movies":
		return "movie"
	case "show", "shows", "tv", "series":
		return "show"
	default:
		return ""
	}
}

func isOfficialMeta(meta MDBListMeta) bool {
	cat := strings.ToLower(strings.TrimSpace(meta.Category))
	uname := strings.ToLower(strings.TrimSpace(meta.UserName))
	return (cat == "official" || uname == "official") && strings.TrimSpace(meta.Slug) != ""
}

func officialSyntheticListID(officialID int, slug, mediaScope string) int {
	scopeOffset := 0
	switch normalizeMediaScope(mediaScope) {
	case "movie":
		scopeOffset = 1
	case "show":
		scopeOffset = 2
	}
	if officialID > 0 {
		return -(100000 + officialID*10 + scopeOffset)
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(slug))))
	return -(1000000 + int(h.Sum32()%1000000)*10 + scopeOffset)
}

// BuildMDBListWebURL constructs the external mdblist.com page URL for a list or Watchlist.
func BuildMDBListWebURL(meta MDBListMeta, profileUsername string) string {
	cat := strings.ToLower(strings.TrimSpace(meta.Category))
	if meta.ID == WatchlistListID || cat == "watchlist" {
		uname := strings.TrimPrefix(strings.TrimSpace(profileUsername), "@")
		if uname == "" {
			uname = strings.TrimPrefix(strings.TrimSpace(meta.UserName), "@")
		}
		if uname != "" {
			return fmt.Sprintf("https://mdblist.com/@%s/watchlist", url.PathEscape(uname))
		}
		return "https://mdblist.com"
	}
	if strings.TrimSpace(meta.UserName) != "" && strings.TrimSpace(meta.Slug) != "" {
		return fmt.Sprintf("https://mdblist.com/lists/%s/%s", url.PathEscape(strings.TrimSpace(meta.UserName)), url.PathEscape(strings.TrimSpace(meta.Slug)))
	}
	return fmt.Sprintf("https://mdblist.com/lists/%d", meta.ID)
}

func resolveListItemsEndpoint(meta MDBListMeta) string {
	cat := strings.ToLower(strings.TrimSpace(meta.Category))
	if meta.ID == WatchlistListID || cat == "watchlist" {
		return "/watchlist/items"
	}
	if cat == "external" {
		return fmt.Sprintf("/external/lists/%d/items/", meta.ID)
	}
	if isOfficialMeta(meta) {
		return fmt.Sprintf("/lists/official/%s/items", url.PathEscape(strings.TrimSpace(meta.Slug)))
	}
	return fmt.Sprintf("/lists/%d/items/", meta.ID)
}

type rawListMeta struct {
	MDBListMeta
	LikesCount int `json:"likes_count"`
}

func normalizeDecodedLists(raw []rawListMeta) []MDBListMeta {
	out := make([]MDBListMeta, 0, len(raw))
	for _, r := range raw {
		m := r.MDBListMeta
		if m.Likes == 0 && r.LikesCount > 0 {
			m.Likes = r.LikesCount
		}
		out = append(out, m)
	}
	return out
}

func decodeListArrayOrWrapper(raw []byte) ([]MDBListMeta, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var wrapper struct {
		Lists []rawListMeta `json:"lists"`
	}
	if err := json.Unmarshal(raw, &wrapper); err == nil && wrapper.Lists != nil {
		return normalizeDecodedLists(wrapper.Lists), nil
	}
	var direct []rawListMeta
	if err := json.Unmarshal(raw, &direct); err == nil {
		return normalizeDecodedLists(direct), nil
	} else {
		return nil, err
	}
}

func achievementTierRank(ach MDBListAchievement) int {
	if ach.Tier > 0 {
		return ach.Tier
	}
	switch strings.ToLower(strings.TrimSpace(ach.TierName)) {
	case "diamond":
		return 5
	case "platinum":
		return 4
	case "gold":
		return 3
	case "silver":
		return 2
	case "bronze":
		return 1
	default:
		return 0
	}
}

func truncateDiagnosticString(raw []byte, maxLen int) string {
	s := strings.TrimSpace(string(raw))
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

func parseUserStats(raw []byte) (*MDBListStats, error) {
	var resp struct {
		Stats *MDBListStats `json:"stats"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	return resp.Stats, nil
}

func parseUserAchievements(raw []byte) (*MDBListAchievementsSummary, error) {
	var resp struct {
		Summary struct {
			Unlocked int `json:"unlocked"`
			Total    int `json:"total"`
		} `json:"summary"`
		Pinned       []MDBListAchievement `json:"pinned"`
		Achievements []MDBListAchievement `json:"achievements"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}

	byCode := make(map[string]MDBListAchievement, len(resp.Achievements)+len(resp.Pinned))
	for _, item := range resp.Achievements {
		byCode[item.Code] = item
	}
	for idx, p := range resp.Pinned {
		existing, ok := byCode[p.Code]
		if !ok {
			existing = p
		}
		if existing.PinnedOrder == nil {
			ord := idx
			existing.PinnedOrder = &ord
		}
		byCode[p.Code] = existing
	}

	// Keep highest unlocked tier per achievement family (preferring pinned status when present).
	bestEarnedByFamily := make(map[string]MDBListAchievement)
	bestUpNextByFamily := make(map[string]MDBListAchievement)
	for _, ach := range byCode {
		fam := strings.ToLower(strings.TrimSpace(ach.Family))
		if fam == "" {
			fam = strings.ToLower(strings.TrimSpace(ach.Code))
		}
		if ach.Unlocked {
			if prev, exists := bestEarnedByFamily[fam]; !exists {
				bestEarnedByFamily[fam] = ach
			} else {
				trNew, trPrev := achievementTierRank(ach), achievementTierRank(prev)
				if trNew > trPrev || (trNew == trPrev && ach.PinnedOrder != nil && prev.PinnedOrder == nil) {
					if ach.PinnedOrder == nil && prev.PinnedOrder != nil {
						ach.PinnedOrder = prev.PinnedOrder
					}
					bestEarnedByFamily[fam] = ach
				} else if ach.PinnedOrder != nil && prev.PinnedOrder == nil {
					prev.PinnedOrder = ach.PinnedOrder
					bestEarnedByFamily[fam] = prev
				}
			}
		} else if ach.Progress > 0 && ach.Threshold > 0 {
			if prev, exists := bestUpNextByFamily[fam]; !exists {
				bestUpNextByFamily[fam] = ach
			} else {
				// Pick closest upcoming tier (lowest threshold / tier above current progress) in the family.
				if achievementTierRank(ach) < achievementTierRank(prev) {
					bestUpNextByFamily[fam] = ach
				}
			}
		}
	}

	earned := make([]MDBListAchievement, 0, len(bestEarnedByFamily))
	for _, ach := range bestEarnedByFamily {
		earned = append(earned, ach)
	}
	upNext := make([]MDBListAchievement, 0, len(bestUpNextByFamily))
	for _, ach := range bestUpNextByFamily {
		upNext = append(upNext, ach)
	}

	sort.SliceStable(earned, func(i, j int) bool {
		pi, pj := earned[i].PinnedOrder != nil, earned[j].PinnedOrder != nil
		if pi != pj {
			return pi
		}
		if pi && pj && *earned[i].PinnedOrder != *earned[j].PinnedOrder {
			return *earned[i].PinnedOrder < *earned[j].PinnedOrder
		}
		ti, tj := achievementTierRank(earned[i]), achievementTierRank(earned[j])
		if ti != tj {
			return ti > tj
		}
		if earned[i].RarityPct != earned[j].RarityPct {
			if earned[i].RarityPct == 0 {
				return false
			}
			if earned[j].RarityPct == 0 {
				return true
			}
			return earned[i].RarityPct < earned[j].RarityPct
		}
		return earned[i].Title < earned[j].Title
	})
	if len(earned) > 16 {
		earned = earned[:16]
	}

	sort.SliceStable(upNext, func(i, j int) bool {
		ri := upNext[i].Progress / upNext[i].Threshold
		rj := upNext[j].Progress / upNext[j].Threshold
		if ri != rj {
			return ri > rj
		}
		ti, tj := achievementTierRank(upNext[i]), achievementTierRank(upNext[j])
		if ti != tj {
			return ti > tj
		}
		return upNext[i].Title < upNext[j].Title
	})
	if len(upNext) > 4 {
		upNext = upNext[:4]
	}

	return &MDBListAchievementsSummary{
		Unlocked: resp.Summary.Unlocked,
		Total:    resp.Summary.Total,
		Badges:   earned,
		UpNext:   upNext,
	}, nil
}

type mdblistItemsPage struct {
	Movies     []mdblistEntry `json:"movies"`
	Shows      []mdblistEntry `json:"shows"`
	Pagination struct {
		Offset  int  `json:"offset"`
		Limit   int  `json:"limit"`
		Total   int  `json:"total"`
		HasMore bool `json:"has_more"`
	} `json:"pagination"`
}

func (a *App) fetchListPreviewPostersForMeta(ctx context.Context, meta MDBListMeta, limit int, mediaScope string) ([]string, int, error) {
	if limit <= 0 {
		limit = 5
	}
	scope := normalizeMediaScope(mediaScope)
	if scope == "" && isOfficialMeta(meta) && meta.MediaType != nil {
		scope = normalizeMediaScope(*meta.MediaType)
	}
	reqLimit := limit
	if scope != "" && reqLimit < 10 {
		// Fetch slightly more items before filtering movies/shows so combined feeds still yield 5 posters.
		reqLimit = 10
	}
	q := url.Values{}
	q.Set("offset", "0")
	q.Set("limit", strconv.Itoa(reqLimit))
	q.Set("append_to_response", "ratings,poster")
	q.Set("custom_artwork", "true")
	if scope != "" && isOfficialMeta(meta) {
		q.Set("mediatype", scope)
	}

	raw, err := a.mdblistGET(ctx, resolveListItemsEndpoint(meta), q)
	if err != nil {
		return nil, 0, err
	}
	var page mdblistItemsPage
	if err := json.Unmarshal(raw, &page); err != nil {
		return nil, 0, err
	}
	var rawMovies, rawShows, entries []mdblistEntry
	if scope != "show" {
		rawMovies = page.Movies
		entries = append(entries, page.Movies...)
	}
	if scope != "movie" {
		rawShows = page.Shows
		entries = append(entries, page.Shows...)
	}
	rankDesc := detectRankDescending(rawMovies, rawShows, entries)
	sortByDetectedRank(entries, rankDesc)
	total := page.Pagination.Total
	if total == 0 || scope != "" {
		total = len(entries)
	}
	return extractPreviewPosters(entries, limit), total, nil
}

func (a *App) fetchListPreviewPosters(ctx context.Context, listID int, category string, limit int) ([]string, int, error) {
	return a.fetchListPreviewPostersForMeta(ctx, MDBListMeta{ID: listID, Category: category}, limit, "")
}

func (a *App) isSupporterTierLocked() bool {
	if a.state.Profile != nil {
		if a.state.Profile.IsSupporter {
			return true
		}
		plan := strings.ToLower(strings.TrimSpace(a.state.Profile.Plan))
		if plan != "" && plan != "free" {
			return true
		}
	}
	return a.state.RateLimit.Limit > 1000
}

func (a *App) isConfirmedFreeTierLocked() bool {
	if a.state.Profile != nil {
		return !a.isSupporterTierLocked()
	}
	if a.state.RateLimit.Limit > 0 && a.state.RateLimit.Limit <= 1000 {
		return true
	}
	return false
}

func (a *App) isConfirmedFreeTier() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.isConfirmedFreeTierLocked()
}

func (a *App) hasMissingPostersLocked() bool {
	for _, cl := range a.state.CachedLists {
		if cl.Category == "watchlist" || cl.ID == WatchlistListID {
			continue
		}
		key := fmt.Sprintf("%s:%d", cl.Category, cl.ID)
		if a.probedEmptyCount != nil {
			if emptyItems, probed := a.probedEmptyCount[key]; probed && emptyItems == cl.Items {
				continue
			}
		}
		if len(cl.PreviewPosters) < 5 && (cl.Items == 0 || len(cl.PreviewPosters) < cl.Items) {
			return true
		}
	}
	return false
}

func (a *App) isPosterBackfillRunning() bool {
	a.backfillMu.Lock()
	defer a.backfillMu.Unlock()
	return a.posterBackfillRunning
}

// StartBackgroundPosterBackfill launches a deduplicated background worker that populates
// missing 5-poster coverflow thumbnails across all cached lists in polite batches.
func (a *App) StartBackgroundPosterBackfill() {
	a.ensureLifecycleInit()
	a.backfillMu.Lock()
	if a.posterBackfillRunning || a.rootContext().Err() != nil {
		a.backfillMu.Unlock()
		return
	}
	a.posterBackfillRunning = true
	a.backfillMu.Unlock()

	a.bgWG.Add(1)
	go func() {
		defer a.bgWG.Done()
		defer func() {
			a.backfillMu.Lock()
			a.posterBackfillRunning = false
			a.backfillMu.Unlock()
		}()
		rootCtx := a.rootContext()

		const batchSize = 8
		const maxWorkers = posterServiceWorkers
		// Skip transient fetch errors for the remainder of this run without persisting into probedEmptyCount.
		runSkipped := make(map[string]bool)

		for {
			if a.isRateLimited() {
				a.writeLog("WARN", "REFRESH", "Paused background cover backfill due to MDBList HTTP 429 rate limit", "")
				break
			}

			a.mu.RLock()
			hasKey := a.isProviderValidLocked("mdblist")
			var batch []MDBListMeta
			if hasKey {
				for _, cl := range a.state.CachedLists {
					if cl.Category == "watchlist" || cl.ID == WatchlistListID {
						continue
					}
					key := fmt.Sprintf("%s:%d", cl.Category, cl.ID)
					if runSkipped[key] {
						continue
					}
					if a.probedEmptyCount != nil {
						if emptyItems, probed := a.probedEmptyCount[key]; probed && emptyItems == cl.Items {
							continue
						}
					}
					if len(cl.PreviewPosters) < 5 && (cl.Items == 0 || len(cl.PreviewPosters) < cl.Items) {
						batch = append(batch, cl)
						if len(batch) >= batchSize {
							break
						}
					}
				}
			}
			a.mu.RUnlock()

			if !hasKey || len(batch) == 0 {
				break
			}

			jobs := make(chan MDBListMeta, len(batch))
			for _, item := range batch {
				jobs <- item
			}
			close(jobs)

			var (
				wg           sync.WaitGroup
				resMu        sync.Mutex
				fetched      = make(map[string][]string, len(batch))
				nonExt       = make(map[int][]string, len(batch))
				emptyUpdates = make(map[string]int)
				clearEmpty   = make([]string, 0, len(batch))
			)

			workers := maxWorkers
			if len(batch) < workers {
				workers = len(batch)
			}
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for item := range jobs {
						if a.isRateLimited() {
							return
						}
						key := fmt.Sprintf("%s:%d", item.Category, item.ID)
						reqCtx, cancel := context.WithTimeout(rootCtx, posterServiceTimeout)
						posters, _, err := a.fetchListPreviewPostersForMeta(reqCtx, item, 5, "")
						cancel()

						resMu.Lock()
						if err != nil {
							runSkipped[key] = true
						} else if len(posters) == 0 {
							emptyUpdates[key] = item.Items
						} else {
							fetched[key] = posters
							if item.Category != "external" {
								nonExt[item.ID] = posters
							}
							if len(posters) < 5 && (item.Items == 0 || len(posters) < item.Items) {
								emptyUpdates[key] = item.Items
							} else {
								clearEmpty = append(clearEmpty, key)
							}
						}
						resMu.Unlock()
					}
				}()
			}
			wg.Wait()

			if len(fetched) > 0 || len(emptyUpdates) > 0 || len(clearEmpty) > 0 {
				a.mu.Lock()
				if a.probedEmptyCount == nil {
					a.probedEmptyCount = make(map[string]int)
				}
				for key, cnt := range emptyUpdates {
					a.probedEmptyCount[key] = cnt
				}
				for _, key := range clearEmpty {
					delete(a.probedEmptyCount, key)
				}
				changed := false
				if len(fetched) > 0 {
					for i := range a.state.CachedLists {
						cl := &a.state.CachedLists[i]
						key := fmt.Sprintf("%s:%d", cl.Category, cl.ID)
						if posters, ok := fetched[key]; ok && len(posters) > len(cl.PreviewPosters) {
							cl.PreviewPosters = posters
							changed = true
						}
					}
				}
				if changed {
					a.markStateDirtyLocked()
				}
				a.mu.Unlock()

				if len(nonExt) > 0 {
					a.cacheDiscoverPosters(nonExt)
				}
			}

			if a.isRateLimited() {
				a.writeLog("WARN", "REFRESH", "Stopped background cover backfill after MDBList HTTP 429 rate limit", "")
				break
			}

			select {
			case <-rootCtx.Done():
				break
			case <-time.After(350 * time.Millisecond):
			}
			if rootCtx.Err() != nil {
				break
			}
		}
		_ = a.flushStateIfDirty()
	}()
}

// RefreshUserAndLists fetches profile, watch stats, achievements, watchlist, and own/liked/external lists from MDBList.
func (a *App) RefreshUserAndLists(ctx context.Context) error {
	a.writeLog("INFO", "REFRESH", "Refreshing MDBList profile, stats, achievements, and lists", "")

	var (
		wg        sync.WaitGroup
		userRaw   []byte
		userErr   error
		ownRaw    []byte
		ownErr    error
		likedRaw  []byte
		likedErr  error
		extRaw    []byte
		extErr    error
		statsRaw  []byte
		statsErr  error
		achRaw    []byte
		achErr    error
		wlPosters []string
		wlTotal   int
		wlErr     error
	)

	wg.Add(7)
	go func() {
		defer wg.Done()
		userRaw, userErr = a.mdblistGET(ctx, "/user", nil)
	}()
	go func() {
		defer wg.Done()
		ownRaw, ownErr = a.mdblistGET(ctx, "/lists/user/", nil)
	}()
	go func() {
		defer wg.Done()
		likedRaw, likedErr = a.mdblistGET(ctx, "/lists/liked", nil)
	}()
	go func() {
		defer wg.Done()
		extRaw, extErr = a.mdblistGET(ctx, "/external/lists/user", nil)
	}()
	go func() {
		defer wg.Done()
		statsRaw, statsErr = a.mdblistGET(ctx, "/user/stats", nil)
	}()
	go func() {
		defer wg.Done()
		achRaw, achErr = a.mdblistGET(ctx, "/user/achievements", nil)
	}()
	go func() {
		defer wg.Done()
		wlPosters, wlTotal, wlErr = a.fetchListPreviewPosters(ctx, WatchlistListID, "watchlist", 5)
	}()
	wg.Wait()

	if userErr != nil {
		return userErr
	}

	var userResp struct {
		UserID             int               `json:"user_id"`
		Username           string            `json:"username"`
		Name               string            `json:"name"`
		AvatarURL          string            `json:"avatar_url"`
		DateJoined         string            `json:"date_joined"`
		IsSupporter        bool              `json:"is_supporter"`
		PatronStatus       string            `json:"patron_status"`
		Plan               string            `json:"plan"`
		RewardTier         int               `json:"reward_tier"`
		AvatarFrame        string            `json:"avatar_frame"`
		NameStyle          string            `json:"name_style"`
		APIRequestsCount   int               `json:"api_requests_count"`
		RateLimit          int               `json:"rate_limit"`
		RateLimitRemaining int               `json:"rate_limit_remaining"`
		RateLimitReset     int64             `json:"rate_limit_reset"`
		Limits             MDBListUserLimits `json:"limits"`
	}
	if err := json.Unmarshal(userRaw, &userResp); err == nil {
		a.mu.Lock()
		a.state.RateLimit = RateLimitInfo{
			Plan:        userResp.Plan,
			Limit:       userResp.RateLimit,
			Used:        userResp.APIRequestsCount,
			Remaining:   userResp.RateLimitRemaining,
			ResetUnix:   userResp.RateLimitReset,
			LastChecked: time.Now().Format(time.RFC3339),
		}
		a.mu.Unlock()
	}

	a.mu.RLock()
	existingPosters := make(map[string][]string, len(a.state.CachedLists))
	var existingOfficials []MDBListMeta
	var prevWatchlist *MDBListMeta
	for _, cl := range a.state.CachedLists {
		if len(cl.PreviewPosters) > 0 {
			existingPosters[fmt.Sprintf("%s:%d", cl.Category, cl.ID)] = cl.PreviewPosters
		}
		if cl.Category == "official" {
			existingOfficials = append(existingOfficials, cl)
		}
		if cl.ID == WatchlistListID || cl.Category == "watchlist" {
			cp := cl
			prevWatchlist = &cp
		}
	}
	prevStats := a.state.Stats
	prevAch := a.state.Achievements
	a.mu.RUnlock()

	var statsPtr *MDBListStats
	if statsErr != nil {
		a.writeLog("WARN", "REFRESH", "Failed fetching MDBList watch stats", statsErr.Error())
		statsPtr = prevStats
	} else if len(bytes.TrimSpace(statsRaw)) == 0 {
		a.writeLog("WARN", "REFRESH", "Empty MDBList watch stats response", "GET /user/stats returned 200 with empty body")
		statsPtr = prevStats
	} else if parsed, err := parseUserStats(statsRaw); err != nil {
		a.writeLog("WARN", "REFRESH", "Failed parsing MDBList watch stats", fmt.Sprintf("%s (body=%s)", err.Error(), truncateDiagnosticString(statsRaw, 180)))
		statsPtr = prevStats
	} else if parsed == nil {
		a.writeLog("WARN", "REFRESH", "MDBList watch stats returned null stats object", truncateDiagnosticString(statsRaw, 180))
		statsPtr = prevStats
	} else {
		statsPtr = parsed
	}

	var achPtr *MDBListAchievementsSummary
	if achErr != nil {
		a.writeLog("WARN", "REFRESH", "Failed fetching MDBList achievements", achErr.Error())
		achPtr = prevAch
	} else if len(bytes.TrimSpace(achRaw)) == 0 {
		a.writeLog("WARN", "REFRESH", "Empty MDBList achievements response", "GET /user/achievements returned 200 with empty body")
		achPtr = prevAch
	} else if parsed, err := parseUserAchievements(achRaw); err != nil {
		a.writeLog("WARN", "REFRESH", "Failed parsing MDBList achievements", fmt.Sprintf("%s (body=%s)", err.Error(), truncateDiagnosticString(achRaw, 180)))
		achPtr = prevAch
	} else {
		achPtr = parsed
	}

	if wlErr != nil {
		a.writeLog("WARN", "REFRESH", "Failed fetching MDBList watchlist", wlErr.Error())
		if prevWatchlist != nil {
			wlPosters = prevWatchlist.PreviewPosters
			wlTotal = prevWatchlist.Items
		}
	}

	mixedMedia := "mixed"
	watchlistMeta := MDBListMeta{
		ID:             WatchlistListID,
		Name:           "Watchlist",
		UserName:       userResp.Username,
		MediaType:      &mixedMedia,
		Items:          wlTotal,
		Type:           "watchlist",
		Category:       "watchlist",
		Private:        true,
		PreviewPosters: wlPosters,
	}

	allLists := []MDBListMeta{watchlistMeta}
	seen := map[string]bool{
		fmt.Sprintf("watchlist:%d", WatchlistListID): true,
	}

	ownCount, extCount, aiCount := 0, 0, 0
	appendLists := func(category string, lists []MDBListMeta) {
		for _, l := range lists {
			l.Category = category
			if category == "own" && l.UserName == "" {
				l.UserName = userResp.Username
			} else if category != "own" && l.Type == "" {
				l.Type = category
			}
			key := fmt.Sprintf("%s:%d", category, l.ID)
			if !seen[key] {
				seen[key] = true
				if len(l.PreviewPosters) == 0 {
					if prev, ok := existingPosters[key]; ok {
						l.PreviewPosters = prev
					}
				}
				allLists = append(allLists, l)
				switch category {
				case "own":
					ownCount++
					if l.Type == "ai" {
						aiCount++
					}
				case "external":
					extCount++
				}
			}
		}
	}

	if ownErr != nil {
		a.writeLog("WARN", "REFRESH", "Failed fetching user MDBList lists", ownErr.Error())
	} else if len(ownRaw) > 0 {
		if own, err := decodeListArrayOrWrapper(ownRaw); err != nil {
			a.writeLog("WARN", "REFRESH", "Failed parsing user MDBList lists", err.Error())
		} else {
			appendLists("own", own)
		}
	}

	if likedErr != nil {
		a.writeLog("WARN", "REFRESH", "Failed fetching liked MDBList lists", likedErr.Error())
	} else if len(likedRaw) > 0 {
		if liked, err := decodeListArrayOrWrapper(likedRaw); err != nil {
			a.writeLog("WARN", "REFRESH", "Failed parsing liked MDBList lists", err.Error())
		} else {
			appendLists("liked", liked)
		}
	}

	if extErr != nil {
		a.writeLog("WARN", "REFRESH", "Failed fetching external MDBList lists", extErr.Error())
	} else if len(extRaw) > 0 {
		if ext, err := decodeListArrayOrWrapper(extRaw); err != nil {
			a.writeLog("WARN", "REFRESH", "Failed parsing external MDBList lists", err.Error())
		} else {
			appendLists("external", ext)
		}
	}
	if len(existingOfficials) > 0 {
		appendLists("official", existingOfficials)
	}

	seedPosters := make(map[int][]string)
	for _, l := range allLists {
		if l.Category != "external" && l.Category != "watchlist" && l.ID != 0 && len(l.PreviewPosters) > 0 {
			seedPosters[l.ID] = l.PreviewPosters
		}
	}
	if len(seedPosters) > 0 {
		a.cacheDiscoverPosters(seedPosters)
	}

	libs, _ := a.FetchSiloLibraries(ctx)
	var defaultLibIDs []string
	for _, lib := range libs {
		if lib.Enabled {
			defaultLibIDs = append(defaultLibIDs, lib.ID)
		}
	}

	profile := &MDBListProfile{
		UserID:            userResp.UserID,
		Username:          userResp.Username,
		Name:              userResp.Name,
		AvatarURL:         userResp.AvatarURL,
		DateJoined:        userResp.DateJoined,
		IsSupporter:       userResp.IsSupporter,
		PatronStatus:      userResp.PatronStatus,
		Plan:              userResp.Plan,
		RewardTier:        userResp.RewardTier,
		AvatarFrame:       userResp.AvatarFrame,
		NameStyle:         userResp.NameStyle,
		Limits:            userResp.Limits,
		ListsUsed:         ownCount,
		ExternalListsUsed: extCount,
		AIListsUsed:       aiCount,
	}

	a.mu.Lock()
	a.state.Profile = profile
	a.state.Stats = statsPtr
	a.state.Achievements = achPtr
	a.state.CachedLists = allLists
	refAt := time.Now().UTC().Format(time.RFC3339)
	a.state.LastRefreshAt = refAt
	a.state.AutomateListExhausted = make(map[int]bool)
	for _, l := range allLists {
		if _, exists := a.state.Rules[l.ID]; !exists {
			a.state.Rules[l.ID] = &ListSyncRule{
				ListID:         l.ID,
				Enabled:        false,
				LibraryIDs:     defaultLibIDs,
				SortOrder:      SortOrderMDBListDefault,
				HideWhenEmpty:  false,
				MaxItems:       0,
				LastTotalCount: l.Items,
			}
		} else {
			a.state.Rules[l.ID].LastTotalCount = l.Items
		}
	}
	err := a.saveStateLocked()
	a.mu.Unlock()
	a.setRuntimeKVAsync("last_refresh_at", refAt)

	a.writeLog("INFO", "REFRESH", fmt.Sprintf("Loaded %d lists from MDBList (plan=%s, used=%d/%d)", len(allLists), userResp.Plan, userResp.APIRequestsCount, userResp.RateLimit), "")
	go a.StartBackgroundPosterBackfill()
	return err
}

func (a *App) fetchMDBListItemsForMeta(ctx context.Context, meta MDBListMeta, maxItems int) ([]mdblistEntry, []string, error) {
	return a.fetchMDBListItemsInternal(ctx, meta, maxItems, SortOrderMDBListDefault, "manual", maxItems > 0)
}

func (a *App) fetchMDBListItemsForMetaSorted(ctx context.Context, meta MDBListMeta, maxItems int, sortOrder string, trigger string) ([]mdblistEntry, []string, error) {
	return a.fetchMDBListItemsInternal(ctx, meta, maxItems, sortOrder, trigger, false)
}

func (a *App) fetchMDBListItemsInternal(ctx context.Context, meta MDBListMeta, maxItems int, sortOrder string, trigger string, stopEarlyOnCap bool) ([]mdblistEntry, []string, error) {
	var collected []mdblistEntry
	var rawMoviesEdges []mdblistEntry
	var rawShowsEdges []mdblistEntry
	offset := 0
	pageSize := 1000
	endpoint := resolveListItemsEndpoint(meta)
	scope := ""
	if isOfficialMeta(meta) && meta.MediaType != nil {
		scope = normalizeMediaScope(*meta.MediaType)
	}

	for {
		q := url.Values{}
		q.Set("offset", strconv.Itoa(offset))
		q.Set("limit", strconv.Itoa(pageSize))
		q.Set("append_to_response", "ratings,poster")
		q.Set("custom_artwork", "true")
		if scope != "" {
			q.Set("mediatype", scope)
		}

		raw, err := a.mdblistGET(ctx, endpoint, q)
		if err != nil {
			return nil, nil, err
		}

		var page mdblistItemsPage
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, nil, err
		}

		if scope != "show" {
			for idx, m := range page.Movies {
				m.MediaType = "movie"
				collected = append(collected, m)
				if len(rawMoviesEdges) == 0 && idx == 0 {
					rawMoviesEdges = append(rawMoviesEdges, m)
				}
			}
			if len(page.Movies) > 0 {
				last := page.Movies[len(page.Movies)-1]
				last.MediaType = "movie"
				if len(rawMoviesEdges) == 1 {
					if len(page.Movies) > 1 {
						rawMoviesEdges = append(rawMoviesEdges, last)
					}
				} else if len(rawMoviesEdges) >= 2 {
					rawMoviesEdges[1] = last
				}
			}
		}
		if scope != "movie" {
			for idx, s := range page.Shows {
				s.MediaType = "series"
				collected = append(collected, s)
				if len(rawShowsEdges) == 0 && idx == 0 {
					rawShowsEdges = append(rawShowsEdges, s)
				}
			}
			if len(page.Shows) > 0 {
				last := page.Shows[len(page.Shows)-1]
				last.MediaType = "series"
				if len(rawShowsEdges) == 1 {
					if len(page.Shows) > 1 {
						rawShowsEdges = append(rawShowsEdges, last)
					}
				} else if len(rawShowsEdges) >= 2 {
					rawShowsEdges[1] = last
				}
			}
		}

		if (stopEarlyOnCap && maxItems > 0 && len(collected) >= maxItems) || !page.Pagination.HasMore || (len(page.Movies)+len(page.Shows) == 0) {
			break
		}
		offset += pageSize
	}

	rankDesc := detectRankDescending(rawMoviesEdges, rawShowsEdges, collected)
	effectiveSort := NormalizeSortOrder(sortOrder)
	if effectiveSort == SortOrderRandom && strings.EqualFold(strings.TrimSpace(trigger), "event") {
		effectiveSort = SortOrderMDBListDefault
	}
	a.sortMDBListEntriesWithHint(ctx, collected, effectiveSort, &rankDesc)

	if maxItems > 0 && len(collected) > maxItems {
		collected = collected[:maxItems]
	}
	if !stopEarlyOnCap && meta.ID != 0 {
		a.recordListTMDBEntries(meta.ID, collected)
	}
	return collected, extractPreviewPosters(collected, 5), nil
}

// RefreshPreviewPostersForList fetches, sorts, and persists the 5 mini-cover posters for a single list.
func (a *App) RefreshPreviewPostersForList(ctx context.Context, listID int, sortOrder string) ([]string, error) {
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
	maxItems := 0
	if rule, ok := a.state.Rules[listID]; ok && rule != nil {
		maxItems = rule.MaxItems
		if strings.TrimSpace(sortOrder) == "" {
			sortOrder = rule.SortOrder
		}
	}
	a.mu.RUnlock()

	if !hasMeta {
		meta = MDBListMeta{ID: listID, Category: "own"}
		if listID == WatchlistListID {
			meta.Category = "watchlist"
		}
	}

	entries, posters, err := a.fetchMDBListItemsForMetaSorted(ctx, meta, maxItems, sortOrder, "manual")
	if err != nil {
		return nil, err
	}

	a.mu.Lock()
	for i := range a.state.CachedLists {
		if a.state.CachedLists[i].ID == listID {
			a.state.CachedLists[i].PreviewPosters = posters
			if listID == WatchlistListID && len(entries) > 0 {
				a.state.CachedLists[i].Items = len(entries)
			}
			break
		}
	}
	if r, ok := a.state.Rules[listID]; ok && r != nil && len(entries) > 0 {
		r.LastTotalCount = len(entries)
	}
	_ = a.saveStateLocked()
	a.mu.Unlock()

	return posters, nil
}

