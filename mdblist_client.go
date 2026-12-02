package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"math/rand"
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
	a.backfillMu.Lock()
	if a.posterBackfillRunning {
		a.backfillMu.Unlock()
		return
	}
	a.posterBackfillRunning = true
	a.backfillMu.Unlock()

	go func() {
		defer func() {
			a.backfillMu.Lock()
			a.posterBackfillRunning = false
			a.backfillMu.Unlock()
		}()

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
						reqCtx, cancel := context.WithTimeout(context.Background(), posterServiceTimeout)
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
					_ = a.saveStateLocked()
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

			time.Sleep(350 * time.Millisecond)
		}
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
	a.state.LastRefreshAt = time.Now().UTC().Format(time.RFC3339)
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

const (
	discoverIndexTTL       = 30 * time.Minute
	posterCacheMaxEntries  = 2000
	posterNegativeCacheTTL = 30 * time.Minute
	posterServiceWorkers   = 8
	posterServiceTimeout   = 9 * time.Second
	discoverZeroCap        = 300
	discoverScopedZeroCap  = 150
	discoverQueryCap       = 150
)

var discoverSeedQueries = []string{
	"movies", "tv shows", "series", "anime", "franchise",
	"saga", "universe", "trilogy", "chronological", "marvel",
	"star wars", "dc", "horror", "sci-fi", "comedy",
	"thriller", "documentary", "oscars", "imdb", "netflix",
}

var franchiseKeywords = []string{
	"franchise", "saga", "universe", "collection", "trilogy", "chronological",
	"star wars", "star trek", "arrowverse", "marvel", "mcu", "dc",
	"james bond", "007", "harry potter", "lord of the rings", "middle-earth", "middle earth",
	"batman", "alien", "john wick", "jurassic", "fast & furious", "fast and furious",
	"mission impossible", "x-men", "spider-man", "avengers", "indiana jones",
	"back to the future", "planet of the apes", "godzilla", "pixar", "ghibli",
	"doctor who", "game of thrones", "walking dead", "stargate",
}

func matchesFranchiseKeyword(item MDBListMeta) bool {
	hay := strings.ToLower(item.Name + " " + item.Slug)
	if item.Description != nil && *item.Description != "" {
		hay += " " + strings.ToLower(*item.Description)
	}
	for _, kw := range franchiseKeywords {
		if strings.Contains(hay, kw) {
			return true
		}
	}
	return false
}

func detectCatalogMediaScope(item MDBListMeta) string {
	if item.MediaType != nil {
		if mt := normalizeMediaScope(*item.MediaType); mt != "" {
			return mt
		}
	}
	hay := strings.ToLower(item.Name + " " + item.Slug)
	tokens := tokenizeSearchText(item.Name + " " + item.Slug)
	hasMovie, hasShow := false, false
	for _, tok := range tokens {
		switch tok {
		case "movie", "movies", "film", "films", "cinema":
			hasMovie = true
		case "show", "shows", "series", "tv", "television", "anime",
			"kdrama", "kdramas", "cdrama", "miniseries", "sitcom", "sitcoms",
			"season", "seasons", "episode", "episodes", "arrowverse",
			"telenovela", "docuseries":
			hasShow = true
		}
	}
	for _, showPhrase := range []string{"star trek", "star-trek", "tv show", "tv-show", "mini series", "mini-series"} {
		if strings.Contains(hay, showPhrase) {
			hasShow = true
		}
	}
	if hasMovie && !hasShow {
		return "movie"
	}
	if hasShow && !hasMovie {
		return "show"
	}
	return ""
}

func matchesMediaScope(item MDBListMeta, mediaScope string) bool {
	scope := normalizeMediaScope(mediaScope)
	if scope == "" {
		return true
	}
	return detectCatalogMediaScope(item) == scope
}

func cloneMDBListMeta(m MDBListMeta) MDBListMeta {
	cp := m
	if m.Description != nil {
		d := *m.Description
		cp.Description = &d
	}
	if m.MediaType != nil {
		mt := *m.MediaType
		cp.MediaType = &mt
	}
	if len(m.PreviewPosters) > 0 {
		cp.PreviewPosters = append([]string(nil), m.PreviewPosters...)
	}
	return cp
}

func cloneCatalogEntry(e CatalogEntry) CatalogEntry {
	e.MDBListMeta = cloneMDBListMeta(e.MDBListMeta)
	if len(e.Tags) > 0 {
		tags := make(map[string]bool, len(e.Tags))
		for k, v := range e.Tags {
			tags[k] = v
		}
		e.Tags = tags
	}
	return e
}

func cloneCatalogEntries(src []CatalogEntry) []CatalogEntry {
	if len(src) == 0 {
		return nil
	}
	out := make([]CatalogEntry, len(src))
	for i := range src {
		out[i] = cloneCatalogEntry(src[i])
	}
	return out
}

func cloneDiscoverIndex(src *DiscoverIndex) *DiscoverIndex {
	if src == nil {
		return nil
	}
	cp := &DiscoverIndex{
		BuiltAt:        src.BuiltAt,
		Entries:        cloneCatalogEntries(src.Entries),
		TopPool:        cloneCatalogEntries(src.TopPool),
		CuratedPool:    cloneCatalogEntries(src.CuratedPool),
		ByID:           make(map[int]*CatalogEntry, len(src.Entries)),
		ByOfficialSlug: make(map[string]*CatalogEntry, len(src.ByOfficialSlug)),
	}
	for i := range cp.Entries {
		e := &cp.Entries[i]
		if e.Tags["official"] {
			if slug := strings.ToLower(strings.TrimSpace(e.Slug)); slug != "" {
				cp.ByOfficialSlug[slug] = e
			}
		} else if e.ID > 0 {
			cp.ByID[e.ID] = e
		}
	}
	return cp
}

func buildZeroDiscoverPool(entries []CatalogEntry, byID map[int]*CatalogEntry, primaryRaw []MDBListMeta, mode string) []CatalogEntry {
	seen := make(map[string]bool, len(entries))
	pool := make([]CatalogEntry, 0, len(entries))

	// Keep the direct /lists/top or /lists/curated slice at the front in exact upstream order.
	for _, raw := range primaryRaw {
		if raw.ID <= 0 {
			continue
		}
		key := "id:" + strconv.Itoa(raw.ID)
		if seen[key] {
			continue
		}
		if e, ok := byID[raw.ID]; ok && e != nil {
			seen[key] = true
			pool = append(pool, *e)
		}
	}

	// Supplement remaining slots from the unified DiscoverIndex pool (community + official lists), strictly deduplicated.
	supp := make([]CatalogEntry, 0, len(entries))
	for _, e := range entries {
		var key string
		if e.Tags["official"] {
			slug := strings.ToLower(strings.TrimSpace(e.Slug))
			if slug == "" {
				continue
			}
			key = "official:" + slug
		} else {
			if e.ID <= 0 {
				continue
			}
			key = "id:" + strconv.Itoa(e.ID)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		supp = append(supp, e)
	}

	hasDesc := func(m MDBListMeta) bool {
		return m.Description != nil && strings.TrimSpace(*m.Description) != ""
	}
	sort.SliceStable(supp, func(i, j int) bool {
		if mode == "curated" {
			di, dj := hasDesc(supp[i].MDBListMeta), hasDesc(supp[j].MDBListMeta)
			if di != dj {
				return di
			}
		}
		if supp[i].Likes != supp[j].Likes {
			return supp[i].Likes > supp[j].Likes
		}
		if supp[i].Items != supp[j].Items {
			return supp[i].Items > supp[j].Items
		}
		if supp[i].Name != supp[j].Name {
			return supp[i].Name < supp[j].Name
		}
		return supp[i].ID < supp[j].ID
	})

	return append(pool, supp...)
}

func (a *App) getDiscoverIndex(ctx context.Context) *DiscoverIndex {
	a.discoverMu.RLock()
	var staleCopy *DiscoverIndex
	if a.discoverIndex != nil {
		if time.Since(a.discoverIndex.BuiltAt) < discoverIndexTTL && len(a.discoverIndex.Entries) > 0 {
			cp := cloneDiscoverIndex(a.discoverIndex)
			a.discoverMu.RUnlock()
			return cp
		}
		staleCopy = cloneDiscoverIndex(a.discoverIndex)
	}
	a.discoverMu.RUnlock()

	if a.isRateLimited() {
		if staleCopy != nil {
			return staleCopy
		}
		return &DiscoverIndex{
			ByID:           make(map[int]*CatalogEntry),
			ByOfficialSlug: make(map[string]*CatalogEntry),
		}
	}

	var (
		wg          sync.WaitGroup
		officialRaw []byte
		officialErr error
		topRaw      []byte
		topErr      error
		curatedRaw  []byte
		curatedErr  error
		seedRes     = make([][]MDBListMeta, len(discoverSeedQueries))
	)

	wg.Add(3 + len(discoverSeedQueries))
	go func() {
		defer wg.Done()
		if a.isRateLimited() {
			return
		}
		officialRaw, officialErr = a.mdblistGET(ctx, "/lists/official", nil)
	}()
	go func() {
		defer wg.Done()
		if a.isRateLimited() {
			return
		}
		q := url.Values{}
		q.Set("limit", "50")
		topRaw, topErr = a.mdblistGET(ctx, "/lists/top", q)
	}()
	go func() {
		defer wg.Done()
		if a.isRateLimited() {
			return
		}
		q := url.Values{}
		q.Set("limit", "50")
		curatedRaw, curatedErr = a.mdblistGET(ctx, "/lists/curated", q)
	}()
	for i, term := range discoverSeedQueries {
		go func(idx int, qTerm string) {
			defer wg.Done()
			if a.isRateLimited() {
				return
			}
			qv := url.Values{}
			qv.Set("query", qTerm)
			qv.Set("limit", "50")
			raw, err := a.mdblistGET(ctx, "/lists/search", qv)
			if err != nil {
				return
			}
			if decoded, decErr := decodeListArrayOrWrapper(raw); decErr == nil {
				seedRes[idx] = decoded
			}
		}(i, term)
	}
	wg.Wait()

	var (
		officialLists []MDBListMeta
		topLists      []MDBListMeta
		curLists      []MDBListMeta
		decodeOK      bool
	)
	if officialErr == nil {
		if decoded, err := decodeListArrayOrWrapper(officialRaw); err == nil {
			officialLists = decoded
			decodeOK = true
		}
	}
	if topErr == nil {
		if decoded, err := decodeListArrayOrWrapper(topRaw); err == nil {
			topLists = decoded
			decodeOK = true
		}
	}
	if curatedErr == nil {
		if decoded, err := decodeListArrayOrWrapper(curatedRaw); err == nil {
			curLists = decoded
			decodeOK = true
		}
	}

	a.mu.RLock()
	var cachedPublic []MDBListMeta
	for _, cl := range a.state.CachedLists {
		if cl.ID > 0 && cl.Category != "external" && cl.Category != "watchlist" && !cl.Private {
			cachedPublic = append(cachedPublic, cl)
		}
	}
	a.mu.RUnlock()

	idx := &DiscoverIndex{
		BuiltAt:        time.Now(),
		ByID:           make(map[int]*CatalogEntry),
		ByOfficialSlug: make(map[string]*CatalogEntry),
	}

	// Preserve official list order first inside Entries, indexed by slug in ByOfficialSlug.
	seenOfficial := make(map[string]bool)
	var entries []CatalogEntry
	for _, item := range officialLists {
		slug := strings.ToLower(strings.TrimSpace(item.Slug))
		if slug == "" || seenOfficial[slug] {
			continue
		}
		seenOfficial[slug] = true
		item.Category = "official"
		item.Type = "official"
		if item.UserName == "" {
			item.UserName = "official"
		}
		entries = append(entries, CatalogEntry{
			MDBListMeta: item,
			Tags:        map[string]bool{"official": true},
			MediaScope:  "",
		})
	}

	// Merge and deduplicate non-official catalog lists while preserving /lists/top then /lists/curated ordering.
	posByID := make(map[int]int)
	addCatalogList := func(item MDBListMeta, tags ...string) {
		if item.ID <= 0 || item.Category == "external" || item.Category == "watchlist" || isOfficialMeta(item) {
			return
		}
		if existingPos, ok := posByID[item.ID]; ok {
			existing := &entries[existingPos]
			if item.Likes > existing.Likes {
				existing.Likes = item.Likes
			}
			if item.Items > existing.Items {
				existing.Items = item.Items
			}
			if len(existing.PreviewPosters) == 0 && len(item.PreviewPosters) > 0 {
				existing.PreviewPosters = append([]string(nil), item.PreviewPosters...)
			}
			if existing.Description == nil && item.Description != nil {
				existing.Description = item.Description
			}
			if existing.MediaType == nil && item.MediaType != nil {
				existing.MediaType = item.MediaType
			}
			for _, t := range tags {
				existing.Tags[t] = true
			}
			if matchesFranchiseKeyword(existing.MDBListMeta) {
				existing.Tags["franchise"] = true
			}
			if existing.MediaScope == "" {
				existing.MediaScope = detectCatalogMediaScope(existing.MDBListMeta)
			}
			return
		}

		tagSet := make(map[string]bool, len(tags)+1)
		for _, t := range tags {
			tagSet[t] = true
		}
		if matchesFranchiseKeyword(item) {
			tagSet["franchise"] = true
		}
		posByID[item.ID] = len(entries)
		entries = append(entries, CatalogEntry{
			MDBListMeta: item,
			Tags:        tagSet,
			MediaScope:  detectCatalogMediaScope(item),
		})
	}

	for _, item := range topLists {
		addCatalogList(item, "top", "popular")
	}
	for _, item := range curLists {
		addCatalogList(item, "curated")
	}
	for _, res := range seedRes {
		if len(res) > 0 {
			decodeOK = true
		}
		for _, item := range res {
			addCatalogList(item, "popular")
		}
	}
	for _, item := range cachedPublic {
		addCatalogList(item, "popular")
	}

	idx.Entries = entries
	for i := range idx.Entries {
		if idx.Entries[i].Tags["official"] {
			slug := strings.ToLower(strings.TrimSpace(idx.Entries[i].Slug))
			idx.ByOfficialSlug[slug] = &idx.Entries[i]
		} else if idx.Entries[i].ID > 0 {
			idx.ByID[idx.Entries[i].ID] = &idx.Entries[i]
		}
	}
	idx.TopPool = buildZeroDiscoverPool(idx.Entries, idx.ByID, topLists, "top")
	idx.CuratedPool = buildZeroDiscoverPool(idx.Entries, idx.ByID, curLists, "curated")

	if decodeOK || len(idx.Entries) > 0 {
		a.discoverMu.Lock()
		a.discoverIndex = cloneDiscoverIndex(idx)
		a.discoverMu.Unlock()
	}

	return idx
}

func discoverResultPosterKey(r DiscoverListResult) int {
	if isOfficialMeta(r.MDBListMeta) {
		scope := ""
		if r.MediaType != nil {
			scope = normalizeMediaScope(*r.MediaType)
		}
		return officialSyntheticListID(r.ID, r.Slug, scope)
	}
	return r.ID
}

// cacheDiscoverPosters stores preview posters in discoverPosterCache with a FIFO cap of posterCacheMaxEntries.
func (a *App) cacheDiscoverPosters(entries map[int][]string) {
	if len(entries) == 0 {
		return
	}
	a.discoverPosterMu.Lock()
	defer a.discoverPosterMu.Unlock()

	if a.discoverPosterCache == nil {
		a.discoverPosterCache = make(map[int][]string)
	}
	for id, posters := range entries {
		if id == 0 || len(posters) == 0 {
			continue
		}
		if _, exists := a.discoverPosterCache[id]; !exists {
			for len(a.discoverPosterCache) >= posterCacheMaxEntries {
				if len(a.discoverPosterOrder) > 0 {
					evictID := a.discoverPosterOrder[0]
					a.discoverPosterOrder = a.discoverPosterOrder[1:]
					delete(a.discoverPosterCache, evictID)
				} else {
					for k := range a.discoverPosterCache {
						delete(a.discoverPosterCache, k)
						break
					}
				}
			}
			a.discoverPosterOrder = append(a.discoverPosterOrder, id)
		}
		a.discoverPosterCache[id] = append([]string(nil), posters...)
	}
}

// enrichDiscoverPosters is the unified PosterService for initial discover results and lazy scroll batches.
func (a *App) enrichDiscoverPosters(results []DiscoverListResult, maxFetch int) {
	if maxFetch <= 0 {
		maxFetch = 30
	}

	a.mu.RLock()
	cachedPosters := make(map[int][]string)
	for _, cl := range a.state.CachedLists {
		if cl.Category != "external" && cl.ID != 0 && len(cl.PreviewPosters) > 0 {
			cachedPosters[cl.ID] = cl.PreviewPosters
		}
	}
	a.mu.RUnlock()

	a.discoverPosterMu.RLock()
	for i := range results {
		if len(results[i].PreviewPosters) > 0 {
			continue
		}
		key := discoverResultPosterKey(results[i])
		if posters, ok := cachedPosters[key]; ok {
			results[i].PreviewPosters = append([]string(nil), posters...)
		} else if posters, ok := a.discoverPosterCache[key]; ok {
			results[i].PreviewPosters = append([]string(nil), posters...)
		}
	}
	a.discoverPosterMu.RUnlock()

	if a.isRateLimited() {
		return
	}

	now := time.Now()
	var missingIdx []int
	a.discoverMu.RLock()
	for i := range results {
		key := discoverResultPosterKey(results[i])
		if len(results[i].PreviewPosters) > 0 || key == 0 {
			continue
		}
		if a.discoverPosterEmptyAt != nil {
			if ts, empty := a.discoverPosterEmptyAt[key]; empty && now.Sub(ts) < posterNegativeCacheTTL {
				continue
			}
		}
		missingIdx = append(missingIdx, i)
		if len(missingIdx) >= maxFetch {
			break
		}
	}
	a.discoverMu.RUnlock()

	if len(missingIdx) == 0 {
		return
	}

	jobs := make(chan int, len(missingIdx))
	for _, idx := range missingIdx {
		jobs <- idx
	}
	close(jobs)

	var (
		wg       sync.WaitGroup
		resMu    sync.Mutex
		newMap   = make(map[int][]string, len(missingIdx))
		emptyIDs = make([]int, 0)
	)
	workers := posterServiceWorkers
	if len(missingIdx) < workers {
		workers = len(missingIdx)
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if a.isRateLimited() {
					return
				}
				key := discoverResultPosterKey(results[idx])
				reqCtx, cancel := context.WithTimeout(context.Background(), posterServiceTimeout)
				posters, _, err := a.fetchListPreviewPostersForMeta(reqCtx, results[idx].MDBListMeta, 5, "")
				cancel()
				resMu.Lock()
				if err == nil {
					if len(posters) > 0 {
						results[idx].PreviewPosters = posters
						newMap[key] = posters
					} else {
						// Only negative-cache verified empty responses; leave errors/timeouts eligible to retry.
						emptyIDs = append(emptyIDs, key)
					}
				}
				resMu.Unlock()
			}
		}()
	}
	wg.Wait()

	if len(newMap) > 0 {
		a.cacheDiscoverPosters(newMap)
	}

	if len(emptyIDs) > 0 || len(newMap) > 0 {
		cachedAt := time.Now()
		a.discoverMu.Lock()
		if a.discoverPosterEmptyAt == nil {
			a.discoverPosterEmptyAt = make(map[int]time.Time)
		}
		for id := range newMap {
			delete(a.discoverPosterEmptyAt, id)
		}
		for _, id := range emptyIDs {
			a.discoverPosterEmptyAt[id] = cachedAt
		}
		for id, ts := range a.discoverPosterEmptyAt {
			if cachedAt.Sub(ts) >= posterNegativeCacheTTL {
				delete(a.discoverPosterEmptyAt, id)
			}
		}
		a.discoverMu.Unlock()
	}
}

type posterRequestToken struct {
	listID       int
	officialSlug string
	mediaScope   string
}

func parsePosterTokens(raw string, maxTokens int) []posterRequestToken {
	if maxTokens <= 0 {
		return nil
	}
	seen := make(map[string]bool)
	tokens := make([]posterRequestToken, 0)
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		lower := strings.ToLower(p)
		if strings.HasPrefix(lower, "official:") {
			rest := strings.TrimSpace(p[len("official:"):])
			if rest == "" {
				continue
			}
			slug := rest
			scope := ""
			if colonIdx := strings.LastIndex(rest, ":"); colonIdx >= 0 {
				maybeScope := strings.TrimSpace(rest[colonIdx+1:])
				normScope := normalizeMediaScope(maybeScope)
				if normScope != "" || strings.EqualFold(maybeScope, "all") || strings.EqualFold(maybeScope, "mixed") || maybeScope == "" {
					slug = strings.TrimSpace(rest[:colonIdx])
					scope = normScope
				}
			}
			if slug == "" {
				continue
			}
			dedupKey := "official:" + strings.ToLower(slug) + ":" + scope
			if seen[dedupKey] {
				continue
			}
			seen[dedupKey] = true
			tokens = append(tokens, posterRequestToken{
				officialSlug: slug,
				mediaScope:   scope,
			})
		} else {
			id, err := strconv.Atoi(p)
			if err != nil || id <= 0 {
				continue
			}
			dedupKey := "id:" + strconv.Itoa(id)
			if seen[dedupKey] {
				continue
			}
			seen[dedupKey] = true
			tokens = append(tokens, posterRequestToken{listID: id})
		}
		if len(tokens) >= maxTokens {
			break
		}
	}
	return tokens
}

func sortByLikesAndItems(lists []MDBListMeta) {
	sort.SliceStable(lists, func(i, j int) bool {
		if lists[i].Likes != lists[j].Likes {
			return lists[i].Likes > lists[j].Likes
		}
		return lists[i].Items > lists[j].Items
	})
}

func scoreDiscoverEntryMatch(qStr, qNorm string, item MDBListMeta, preferTag string, hasPreferTag bool) int {
	sc := scoreQueryMatch(qStr, item.Name)
	if cu := scoreQueryMatch(qStr, item.UserName); cu > sc {
		sc = cu
	}
	if item.Description != nil && *item.Description != "" {
		cd := scoreQueryMatch(qStr, *item.Description)
		if cd == 0 && qNorm != "" {
			if descNorm := normalizeSearchText(*item.Description); descNorm != "" && strings.Contains(descNorm, qNorm) {
				cd = 60
			}
		}
		// Keep name/creator exact/prefix hits ahead of incidental description hits.
		if cd > 75 {
			cd = 75
		}
		if cd > sc {
			sc = cd
		}
	}
	if sc > 0 && preferTag != "" && hasPreferTag {
		sc += 10
	}
	return sc
}

func (a *App) fetchPaginatedSearchResults(ctx context.Context, qStr, mediaScope string) ([]MDBListMeta, error) {
	offsets := []int{0, 50}
	var (
		wg    sync.WaitGroup
		pages = make([][]MDBListMeta, len(offsets))
		errs  = make([]error, len(offsets))
	)
	wg.Add(len(offsets))
	for i, off := range offsets {
		go func(idx, offset int) {
			defer wg.Done()
			qv := url.Values{}
			qv.Set("query", qStr)
			qv.Set("limit", "50")
			if offset > 0 {
				qv.Set("offset", strconv.Itoa(offset))
			}
			if mediaScope != "" {
				qv.Set("mediatype", mediaScope)
			}
			raw, err := a.mdblistGET(ctx, "/lists/search", qv)
			if err != nil {
				errs[idx] = err
				return
			}
			pages[idx], errs[idx] = decodeListArrayOrWrapper(raw)
		}(i, off)
	}
	wg.Wait()

	merged := make([]MDBListMeta, 0, len(pages[0])+len(pages[1]))
	seen := make(map[int]bool)
	for _, page := range pages {
		for _, item := range page {
			if item.ID <= 0 || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			merged = append(merged, item)
		}
	}
	if len(merged) == 0 && errs[0] != nil {
		return nil, errs[0]
	}
	return merged, nil
}

func (a *App) searchAndRankDiscoverLists(ctx context.Context, qStr, mediaScope, preferTag string) ([]MDBListMeta, error) {
	var (
		wg        sync.WaitGroup
		searchRes []MDBListMeta
		searchErr error
		idx       *DiscoverIndex
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		searchRes, searchErr = a.fetchPaginatedSearchResults(ctx, qStr, mediaScope)
	}()
	go func() {
		defer wg.Done()
		idx = a.getDiscoverIndex(ctx)
	}()
	wg.Wait()

	type scoredMeta struct {
		meta  MDBListMeta
		score int
	}
	qNorm := normalizeSearchText(qStr)
	byID := make(map[int]scoredMeta)
	for _, item := range searchRes {
		if item.ID <= 0 || item.Category == "external" || item.Category == "watchlist" || isOfficialMeta(item) {
			continue
		}
		sc := scoreQueryMatch(qStr, item.Name)
		if cu := scoreQueryMatch(qStr, item.UserName); cu > sc {
			sc = cu
		}
		if sc < 70 {
			sc = 70
		}
		byID[item.ID] = scoredMeta{meta: item, score: sc}
	}
	if idx != nil {
		for _, entry := range idx.Entries {
			if entry.Tags["official"] || entry.ID <= 0 {
				continue
			}
			sc := scoreDiscoverEntryMatch(qStr, qNorm, entry.MDBListMeta, preferTag, entry.Tags[preferTag])
			if sc == 0 {
				continue
			}
			if prev, exists := byID[entry.ID]; exists {
				merged := prev.meta
				if merged.Likes == 0 && entry.Likes > 0 {
					merged.Likes = entry.Likes
				}
				if len(merged.PreviewPosters) == 0 && len(entry.PreviewPosters) > 0 {
					merged.PreviewPosters = append([]string(nil), entry.PreviewPosters...)
				}
				if merged.Description == nil && entry.Description != nil {
					merged.Description = entry.Description
				}
				if merged.MediaType == nil && entry.MediaType != nil {
					merged.MediaType = entry.MediaType
				}
				if entry.Tags[preferTag] && sc > prev.score {
					prev.score = sc
				} else if sc > prev.score {
					prev.score = sc
				}
				prev.meta = merged
				byID[entry.ID] = prev
			} else {
				byID[entry.ID] = scoredMeta{meta: entry.MDBListMeta, score: sc}
			}
		}
	}
	if searchErr != nil && len(byID) == 0 {
		return nil, searchErr
	}

	ranked := make([]scoredMeta, 0, len(byID))
	for _, sm := range byID {
		if !matchesMediaScope(sm.meta, mediaScope) {
			continue
		}
		ranked = append(ranked, sm)
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		if ranked[i].meta.Likes != ranked[j].meta.Likes {
			return ranked[i].meta.Likes > ranked[j].meta.Likes
		}
		return ranked[i].meta.Items > ranked[j].meta.Items
	})
	if len(ranked) > discoverQueryCap {
		ranked = ranked[:discoverQueryCap]
	}
	out := make([]MDBListMeta, 0, len(ranked))
	for _, sm := range ranked {
		out = append(out, sm.meta)
	}
	return out, nil
}

// DiscoverMDBList queries MDBList search, creator (with phonetic/fuzzy matching), top, curated,
// official, franchises, or lazy poster-enrichment lists, annotates liked/added status, and enriches posters.
func (a *App) DiscoverMDBList(ctx context.Context, mode, query string) ([]DiscoverListResult, error) {
	return a.DiscoverMDBListWithMedia(ctx, mode, query, "")
}

// DiscoverMDBListWithMedia extends DiscoverMDBList with an optional media scope ("", "all", "movie", "show").
func (a *App) DiscoverMDBListWithMedia(ctx context.Context, mode, query, media string) ([]DiscoverListResult, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	qStr := strings.TrimSpace(query)
	mediaScope := normalizeMediaScope(media)

	a.mu.RLock()
	likedIDs := make(map[int]bool)
	addedOfficialKeys := make(map[string]bool)
	for _, cl := range a.state.CachedLists {
		if cl.Category == "liked" {
			likedIDs[cl.ID] = true
		} else if cl.Category == "official" && strings.TrimSpace(cl.Slug) != "" {
			mt := ""
			if cl.MediaType != nil {
				mt = normalizeMediaScope(*cl.MediaType)
			}
			addedOfficialKeys[strings.ToLower(strings.TrimSpace(cl.Slug))+":"+mt] = true
		}
	}
	a.mu.RUnlock()

	if m == "posters" {
		const maxLazyPosters = 25
		tokens := parsePosterTokens(qStr, maxLazyPosters)
		if len(tokens) == 0 {
			return []DiscoverListResult{}, nil
		}

		needOfficialIndex := false
		a.discoverMu.RLock()
		idxSnapshot := cloneDiscoverIndex(a.discoverIndex)
		a.discoverMu.RUnlock()
		for _, tok := range tokens {
			if tok.officialSlug != "" {
				if idxSnapshot == nil || idxSnapshot.ByOfficialSlug[strings.ToLower(tok.officialSlug)] == nil {
					needOfficialIndex = true
					break
				}
			}
		}
		if needOfficialIndex {
			idxSnapshot = a.getDiscoverIndex(ctx)
		}

		results := make([]DiscoverListResult, 0, len(tokens))
		for _, tok := range tokens {
			if tok.officialSlug != "" {
				slugLower := strings.ToLower(tok.officialSlug)
				meta := MDBListMeta{
					Slug:     tok.officialSlug,
					UserName: "official",
					Category: "official",
					Type:     "official",
				}
				if idxSnapshot != nil {
					if entry := idxSnapshot.ByOfficialSlug[slugLower]; entry != nil {
						meta = cloneMDBListMeta(entry.MDBListMeta)
					}
				}
				mtVal := "mixed"
				if tok.mediaScope == "movie" {
					mtVal = "movie"
					if meta.Movies > 0 {
						meta.Items = meta.Movies
					}
				} else if tok.mediaScope == "show" {
					mtVal = "show"
					if meta.Shows > 0 {
						meta.Items = meta.Shows
					}
				}
				meta.MediaType = &mtVal
				results = append(results, DiscoverListResult{
					MDBListMeta:  meta,
					AlreadyLiked: addedOfficialKeys[slugLower+":"+tok.mediaScope],
				})
				continue
			}

			meta := MDBListMeta{ID: tok.listID}
			if idxSnapshot != nil {
				if entry := idxSnapshot.ByID[tok.listID]; entry != nil {
					meta = cloneMDBListMeta(entry.MDBListMeta)
				}
			}
			results = append(results, DiscoverListResult{
				MDBListMeta:  meta,
				AlreadyLiked: likedIDs[tok.listID],
			})
		}
		a.enrichDiscoverPosters(results, maxLazyPosters)
		return results, nil
	}

	var candidateLists []MDBListMeta

	switch m {
	case "", "search":
		if qStr == "" {
			idx := a.getDiscoverIndex(ctx)
			lists := make([]MDBListMeta, 0, len(idx.Entries))
			for _, entry := range idx.Entries {
				if entry.Tags["official"] {
					continue
				}
				if matchesMediaScope(entry.MDBListMeta, mediaScope) {
					lists = append(lists, entry.MDBListMeta)
				}
			}
			sortByLikesAndItems(lists)
			if len(lists) > discoverZeroCap {
				lists = lists[:discoverZeroCap]
			}
			candidateLists = lists
			break
		}
		var err error
		candidateLists, err = a.searchAndRankDiscoverLists(ctx, qStr, mediaScope, "")
		if err != nil {
			return nil, err
		}

	case "user":
		if qStr == "" {
			idx := a.getDiscoverIndex(ctx)
			pool := make([]MDBListMeta, 0, len(idx.Entries))
			for _, entry := range idx.Entries {
				if entry.Tags["official"] {
					continue
				}
				if matchesMediaScope(entry.MDBListMeta, mediaScope) {
					pool = append(pool, entry.MDBListMeta)
				}
			}
			sortByLikesAndItems(pool)
			creatorCount := make(map[string]int)
			for _, item := range pool {
				uname := strings.ToLower(strings.TrimSpace(item.UserName))
				if uname == "" {
					continue
				}
				if creatorCount[uname] >= 2 {
					continue
				}
				creatorCount[uname]++
				candidateLists = append(candidateLists, item)
				if len(candidateLists) >= discoverZeroCap {
					break
				}
			}
			break
		}

		var (
			wg        sync.WaitGroup
			exactRes  []MDBListMeta
			searchRes []MDBListMeta
			idx       *DiscoverIndex
		)
		wg.Add(3)
		go func() {
			defer wg.Done()
			if strings.ContainsAny(qStr, " \t\r\n") {
				return
			}
			raw, err := a.mdblistGET(ctx, "/lists/user/"+url.PathEscape(qStr), nil)
			if err == nil {
				exactRes, _ = decodeListArrayOrWrapper(raw)
			}
		}()
		go func() {
			defer wg.Done()
			searchRes, _ = a.fetchPaginatedSearchResults(ctx, qStr, mediaScope)
		}()
		go func() {
			defer wg.Done()
			idx = a.getDiscoverIndex(ctx)
		}()
		wg.Wait()

		type scoredMeta struct {
			meta  MDBListMeta
			score int
		}
		byID := make(map[int]scoredMeta)
		consider := func(item MDBListMeta, minScore int) {
			if item.ID <= 0 || item.Category == "external" || item.Category == "watchlist" || isOfficialMeta(item) || !matchesMediaScope(item, mediaScope) {
				return
			}
			sc := scoreQueryMatch(qStr, item.UserName)
			if sc < minScore {
				sc = minScore
			}
			if sc <= 0 {
				return
			}
			if prev, exists := byID[item.ID]; exists {
				if item.Likes == 0 && prev.meta.Likes > 0 {
					item.Likes = prev.meta.Likes
				}
				if len(item.PreviewPosters) == 0 && len(prev.meta.PreviewPosters) > 0 {
					item.PreviewPosters = prev.meta.PreviewPosters
				}
				if item.Description == nil && prev.meta.Description != nil {
					item.Description = prev.meta.Description
				}
				if item.MediaType == nil && prev.meta.MediaType != nil {
					item.MediaType = prev.meta.MediaType
				}
				if prev.score > sc {
					sc = prev.score
				}
				byID[item.ID] = scoredMeta{meta: item, score: sc}
			} else {
				byID[item.ID] = scoredMeta{meta: item, score: sc}
			}
		}

		for _, item := range exactRes {
			consider(item, 100)
		}
		for _, item := range searchRes {
			consider(item, 0)
		}
		if idx != nil {
			for _, entry := range idx.Entries {
				if entry.Tags["official"] {
					continue
				}
				consider(entry.MDBListMeta, 0)
			}
		}

		ranked := make([]scoredMeta, 0, len(byID))
		for _, sm := range byID {
			ranked = append(ranked, sm)
		}
		sort.SliceStable(ranked, func(i, j int) bool {
			if ranked[i].score != ranked[j].score {
				return ranked[i].score > ranked[j].score
			}
			if ranked[i].meta.Likes != ranked[j].meta.Likes {
				return ranked[i].meta.Likes > ranked[j].meta.Likes
			}
			return ranked[i].meta.Items > ranked[j].meta.Items
		})
		if len(ranked) > discoverQueryCap {
			ranked = ranked[:discoverQueryCap]
		}
		for _, sm := range ranked {
			candidateLists = append(candidateLists, sm.meta)
		}

	case "top", "curated":
		if len([]rune(qStr)) >= 2 {
			var err error
			candidateLists, err = a.searchAndRankDiscoverLists(ctx, qStr, mediaScope, m)
			if err != nil {
				return nil, err
			}
			break
		}
		idx := a.getDiscoverIndex(ctx)
		pool := idx.TopPool
		if m == "curated" {
			pool = idx.CuratedPool
		}
		capLimit := discoverZeroCap
		if mediaScope == "movie" || mediaScope == "show" {
			capLimit = discoverScopedZeroCap
		}
		lists := make([]MDBListMeta, 0, min(capLimit, len(pool)))
		for _, entry := range pool {
			if matchesMediaScope(entry.MDBListMeta, mediaScope) {
				lists = append(lists, entry.MDBListMeta)
				if len(lists) >= capLimit {
					break
				}
			}
		}
		candidateLists = lists

	case "official":
		idx := a.getDiscoverIndex(ctx)
		scoped := make([]MDBListMeta, 0)
		qNorm := normalizeSearchText(qStr)
		type scoredOfficial struct {
			meta  MDBListMeta
			score int
		}
		var ranked []scoredOfficial
		for _, entry := range idx.Entries {
			if !entry.Tags["official"] {
				continue
			}
			item := cloneMDBListMeta(entry.MDBListMeta)
			mtVal := "mixed"
			if mediaScope == "movie" {
				mtVal = "movie"
				if item.Movies > 0 {
					item.Items = item.Movies
				}
			} else if mediaScope == "show" {
				mtVal = "show"
				if item.Shows > 0 {
					item.Items = item.Shows
				}
			}
			item.MediaType = &mtVal
			if len([]rune(qStr)) >= 2 {
				sc := scoreDiscoverEntryMatch(qStr, qNorm, item, "", false)
				if sc > 0 {
					ranked = append(ranked, scoredOfficial{meta: item, score: sc})
				}
			} else {
				scoped = append(scoped, item)
			}
		}
		if len([]rune(qStr)) >= 2 {
			sort.SliceStable(ranked, func(i, j int) bool {
				if ranked[i].score != ranked[j].score {
					return ranked[i].score > ranked[j].score
				}
				return ranked[i].meta.Items > ranked[j].meta.Items
			})
			for _, sm := range ranked {
				candidateLists = append(candidateLists, sm.meta)
			}
		} else {
			candidateLists = scoped
		}

	case "franchises":
		if qStr == "" {
			idx := a.getDiscoverIndex(ctx)
			lists := make([]MDBListMeta, 0)
			for _, entry := range idx.Entries {
				if entry.Tags["official"] {
					continue
				}
				if !(entry.Tags["franchise"] || matchesFranchiseKeyword(entry.MDBListMeta)) {
					continue
				}
				if matchesMediaScope(entry.MDBListMeta, mediaScope) {
					lists = append(lists, entry.MDBListMeta)
				}
			}
			sortByLikesAndItems(lists)
			if len(lists) > discoverZeroCap {
				lists = lists[:discoverZeroCap]
			}
			candidateLists = lists
			break
		}
		var err error
		candidateLists, err = a.searchAndRankDiscoverLists(ctx, qStr, mediaScope, "franchise")
		if err != nil {
			return nil, err
		}

	default:
		return nil, fmt.Errorf("unsupported discover mode: %s", mode)
	}

	maxPosterFetch := 30
	if m == "official" && maxPosterFetch < len(candidateLists) {
		maxPosterFetch = len(candidateLists)
	}

	results := make([]DiscoverListResult, 0, len(candidateLists))
	for _, l := range candidateLists {
		isAdded := likedIDs[l.ID]
		if m == "official" || isOfficialMeta(l) {
			isAdded = addedOfficialKeys[strings.ToLower(strings.TrimSpace(l.Slug))+":"+mediaScope]
		}
		results = append(results, DiscoverListResult{
			MDBListMeta:  l,
			AlreadyLiked: isAdded,
		})
	}
	a.enrichDiscoverPosters(results, maxPosterFetch)
	return results, nil
}

func formatOfficialScopedTitle(baseTitle, mediaScope string) string {
	title := strings.TrimSpace(baseTitle)
	scope := normalizeMediaScope(mediaScope)
	if title == "" || (scope != "movie" && scope != "show") {
		return title
	}
	lower := strings.ToLower(title)
	for _, phrase := range []string{" movies & shows", " movies and shows"} {
		if idx := strings.Index(lower, phrase); idx >= 0 {
			cleaned := strings.TrimSpace(title[:idx] + title[idx+len(phrase):])
			cleaned = strings.Join(strings.Fields(cleaned), " ")
			if cleaned != "" {
				title = cleaned
			}
			break
		}
	}
	if scope == "movie" {
		return title + " (Movies)"
	}
	return title + " (TV Shows)"
}

// SaveDiscoverList adds either an Official MDBList (localized locally by media scope) or
// likes a public MDBList and updates CachedLists and Rules for direct Silo syncing.
func (a *App) SaveDiscoverList(ctx context.Context, reqMeta MDBListMeta, mediaScope string) (int, error) {
	if isOfficialMeta(reqMeta) {
		return a.saveOfficialDiscoverList(ctx, reqMeta, mediaScope)
	}
	if reqMeta.ID <= 0 {
		return 0, fmt.Errorf("invalid list_id")
	}
	if err := a.saveLikedDiscoverList(ctx, reqMeta.ID); err != nil {
		return 0, err
	}
	return reqMeta.ID, nil
}

func (a *App) saveOfficialDiscoverList(ctx context.Context, reqMeta MDBListMeta, mediaScope string) (int, error) {
	scope := normalizeMediaScope(mediaScope)
	slug := strings.TrimSpace(reqMeta.Slug)
	if slug == "" {
		return 0, fmt.Errorf("official list slug is required")
	}

	canonical := reqMeta
	idx := a.getDiscoverIndex(ctx)
	if idx != nil {
		if entry := idx.ByOfficialSlug[strings.ToLower(slug)]; entry != nil {
			canonical = cloneMDBListMeta(entry.MDBListMeta)
		}
	}

	synthID := officialSyntheticListID(canonical.ID, slug, scope)
	rawTitle := strings.TrimSpace(canonical.Name)
	if rawTitle == "" {
		rawTitle = slug
	}
	title := formatOfficialScopedTitle(rawTitle, scope)
	mtVal := "mixed"
	itemCount := canonical.Items
	switch scope {
	case "movie":
		mtVal = "movie"
		if canonical.Movies > 0 {
			itemCount = canonical.Movies
		}
	case "show":
		mtVal = "show"
		if canonical.Shows > 0 {
			itemCount = canonical.Shows
		}
	}

	entry := MDBListMeta{
		ID:          synthID,
		Name:        title,
		Slug:        slug,
		UserName:    "official",
		Description: canonical.Description,
		MediaType:   &mtVal,
		Items:       itemCount,
		Movies:      canonical.Movies,
		Shows:       canonical.Shows,
		Type:        "official",
		Category:    "official",
		Private:     false,
	}

	a.discoverPosterMu.RLock()
	if cached, ok := a.discoverPosterCache[synthID]; ok && len(cached) > 0 {
		entry.PreviewPosters = append([]string(nil), cached...)
	}
	a.discoverPosterMu.RUnlock()

	if len(entry.PreviewPosters) == 0 {
		if fetched, total, fErr := a.fetchListPreviewPostersForMeta(ctx, entry, 5, scope); fErr == nil {
			if len(fetched) > 0 {
				entry.PreviewPosters = fetched
				a.cacheDiscoverPosters(map[int][]string{synthID: fetched})
			}
			if entry.Items == 0 && total > 0 {
				entry.Items = total
			}
		}
	}

	libs, _ := a.FetchSiloLibraries(ctx)
	var defaultLibIDs []string
	var matchingLibIDs []string
	for _, lib := range libs {
		if !lib.Enabled {
			continue
		}
		defaultLibIDs = append(defaultLibIDs, lib.ID)
		if (scope == "movie" && lib.Type == "movies") || (scope == "show" && lib.Type == "series") {
			matchingLibIDs = append(matchingLibIDs, lib.ID)
		}
	}
	if len(matchingLibIDs) > 0 {
		defaultLibIDs = matchingLibIDs
	}

	a.mu.Lock()
	replaced := false
	for i := range a.state.CachedLists {
		if a.state.CachedLists[i].ID == synthID && a.state.CachedLists[i].Category == "official" {
			if len(entry.PreviewPosters) == 0 {
				entry.PreviewPosters = a.state.CachedLists[i].PreviewPosters
			}
			a.state.CachedLists[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		a.state.CachedLists = append(a.state.CachedLists, entry)
	}
	if _, exists := a.state.Rules[synthID]; !exists {
		a.state.Rules[synthID] = &ListSyncRule{
			ListID:         synthID,
			Enabled:        false,
			LibraryIDs:     defaultLibIDs,
			SortOrder:      SortOrderMDBListDefault,
			HideWhenEmpty:  false,
			MaxItems:       0,
			LastTotalCount: entry.Items,
		}
	} else {
		a.state.Rules[synthID].LastTotalCount = entry.Items
	}
	saveErr := a.saveStateLocked()
	a.mu.Unlock()

	if saveErr == nil {
		a.writeLog("INFO", "REFRESH", fmt.Sprintf("Added Official MDBList '%s' (%s) as #%d", title, slug, synthID), "")
	}
	return synthID, saveErr
}

func (a *App) saveLikedDiscoverList(ctx context.Context, listID int) error {
	if _, err := a.mdblistRequest(ctx, http.MethodPut, fmt.Sprintf("/lists/%d/like", listID), nil); err != nil {
		return err
	}
	likedRaw, err := a.mdblistGET(ctx, "/lists/liked", nil)
	if err != nil {
		return err
	}
	liked, err := decodeListArrayOrWrapper(likedRaw)
	if err != nil {
		return err
	}

	a.mu.RLock()
	prevPosters := make(map[int][]string)
	var baseLists []MDBListMeta
	for _, cl := range a.state.CachedLists {
		if cl.Category == "liked" {
			if len(cl.PreviewPosters) > 0 {
				prevPosters[cl.ID] = cl.PreviewPosters
			}
			continue
		}
		baseLists = append(baseLists, cl)
	}
	a.mu.RUnlock()

	var likedEntries []MDBListMeta
	seenLiked := make(map[int]bool, len(liked))
	seedPosters := make(map[int][]string)
	for _, l := range liked {
		if seenLiked[l.ID] {
			continue
		}
		seenLiked[l.ID] = true
		l.Category = "liked"
		if l.Type == "" {
			l.Type = "liked"
		}
		if len(l.PreviewPosters) == 0 {
			if posters, ok := prevPosters[l.ID]; ok {
				l.PreviewPosters = posters
			} else if l.ID == listID {
				a.discoverPosterMu.RLock()
				cached := a.discoverPosterCache[l.ID]
				a.discoverPosterMu.RUnlock()
				if len(cached) > 0 {
					l.PreviewPosters = append([]string(nil), cached...)
				} else if fetched, _, fErr := a.fetchListPreviewPosters(ctx, l.ID, "liked", 5); fErr == nil && len(fetched) > 0 {
					l.PreviewPosters = fetched
					seedPosters[l.ID] = fetched
				}
			}
		}
		likedEntries = append(likedEntries, l)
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

	a.mu.Lock()
	a.state.CachedLists = append(baseLists, likedEntries...)
	for _, l := range likedEntries {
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
	saveErr := a.saveStateLocked()
	a.mu.Unlock()

	a.writeLog("INFO", "REFRESH", fmt.Sprintf("Liked MDBList #%d and updated liked lists", listID), "")
	return saveErr
}

// RemoveDiscoverList unlikes a list on MDBList (or removes a local Official list), clears cached entries, and disables its rule if unused elsewhere.
func (a *App) RemoveDiscoverList(ctx context.Context, listID int) error {
	a.mu.RLock()
	isOfficial := false
	for _, cl := range a.state.CachedLists {
		if cl.ID == listID && cl.Category == "official" {
			isOfficial = true
			break
		}
	}
	a.mu.RUnlock()

	if !isOfficial {
		if _, err := a.mdblistRequest(ctx, http.MethodDelete, fmt.Sprintf("/lists/%d/like", listID), nil); err != nil {
			return err
		}
	}

	removeCategory := "liked"
	if isOfficial {
		removeCategory = "official"
	}

	a.mu.Lock()
	filtered := make([]MDBListMeta, 0, len(a.state.CachedLists))
	hasSameID := false
	for _, cl := range a.state.CachedLists {
		if cl.Category == removeCategory && cl.ID == listID {
			continue
		}
		if cl.ID == listID {
			hasSameID = true
		}
		filtered = append(filtered, cl)
	}
	a.state.CachedLists = filtered
	if !hasSameID {
		if r, exists := a.state.Rules[listID]; exists && r != nil {
			r.Enabled = false
		}
	}
	saveErr := a.saveStateLocked()
	a.mu.Unlock()

	if isOfficial {
		a.writeLog("INFO", "REFRESH", fmt.Sprintf("Removed Official MDBList #%d", listID), "")
	} else {
		a.writeLog("INFO", "REFRESH", fmt.Sprintf("Unliked MDBList #%d", listID), "")
	}
	return saveErr
}

// --- Taste-Matched Hero Backdrops (24h RAM Cache) ---

const (
	heroBackdropTTL   = 24 * time.Hour
	heroMaxCandidates = 10
	heroMaxBackdrops  = 8
	heroWorkers       = 4
	heroTimeout       = 6 * time.Second
)

type heroCandidate struct {
	TMDBID    int
	MediaType string // "movie" or "show"
}

type watchedMediaBlock struct {
	ID     int `json:"id"`
	TMDBID int `json:"tmdb_id"`
	IDs    struct {
		TMDB int `json:"tmdb"`
	} `json:"ids"`
}

type watchedEntry struct {
	watchedMediaBlock
	Movie *watchedMediaBlock `json:"movie"`
	Show  *watchedMediaBlock `json:"show"`
}

type tmdbDetailResp struct {
	Title         string `json:"title"`
	Year          int    `json:"year"`
	Backdrop      string `json:"backdrop"`
	Certification string `json:"certification"`
	Genres        []struct {
		ID    int    `json:"id"`
		Title string `json:"title"`
	} `json:"genres"`
}

func cloneHeroBackdrops(src []HeroBackdrop) []HeroBackdrop {
	if len(src) == 0 {
		return nil
	}
	out := make([]HeroBackdrop, len(src))
	copy(out, src)
	return out
}

func containsAnimationKeyword(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
	}
	for _, kw := range []string{"animation", "anime", "cartoon", "kids", "family"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func normalizeHeroMediaType(raw, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "show", "shows", "series", "tv":
		return "show"
	case "movie", "movies", "film", "films":
		return "movie"
	}
	if fallback == "show" || fallback == "series" {
		return "show"
	}
	return "movie"
}

func extractWatchedTMDBID(entry watchedEntry, mediaType string) int {
	if mediaType == "show" && entry.Show != nil {
		if entry.Show.IDs.TMDB > 0 {
			return entry.Show.IDs.TMDB
		}
		if entry.Show.TMDBID > 0 {
			return entry.Show.TMDBID
		}
		if entry.Show.ID > 0 {
			return entry.Show.ID
		}
	}
	if mediaType == "movie" && entry.Movie != nil {
		if entry.Movie.IDs.TMDB > 0 {
			return entry.Movie.IDs.TMDB
		}
		if entry.Movie.TMDBID > 0 {
			return entry.Movie.TMDBID
		}
		if entry.Movie.ID > 0 {
			return entry.Movie.ID
		}
	}
	if entry.IDs.TMDB > 0 {
		return entry.IDs.TMDB
	}
	if entry.TMDBID > 0 {
		return entry.TMDBID
	}
	return entry.ID
}

func matchesUserTopGenre(genreTitle, topGenre string) bool {
	if topGenre == "" {
		return false
	}
	g := strings.ToLower(strings.TrimSpace(genreTitle))
	t := strings.ToLower(strings.TrimSpace(topGenre))
	if g == t || strings.Contains(g, t) || strings.Contains(t, g) {
		return true
	}
	if (g == "science fiction" && t == "sci-fi") || (g == "sci-fi" && t == "science fiction") {
		return true
	}
	return false
}

func (a *App) sampleListHeroCandidates(ctx context.Context, meta MDBListMeta, limit int) []heroCandidate {
	if a.isRateLimited() {
		return nil
	}
	q := url.Values{}
	q.Set("offset", "0")
	q.Set("limit", strconv.Itoa(limit))
	raw, err := a.mdblistGET(ctx, resolveListItemsEndpoint(meta), q)
	if err != nil {
		return nil
	}
	var page mdblistItemsPage
	if err := json.Unmarshal(raw, &page); err != nil {
		return nil
	}
	out := make([]heroCandidate, 0, len(page.Movies)+len(page.Shows))
	for _, m := range page.Movies {
		id := m.IDs.TMDB
		if id <= 0 {
			id = m.ID
		}
		if id > 0 {
			out = append(out, heroCandidate{TMDBID: id, MediaType: "movie"})
		}
	}
	for _, s := range page.Shows {
		id := s.IDs.TMDB
		if id <= 0 {
			id = s.ID
		}
		if id > 0 {
			out = append(out, heroCandidate{TMDBID: id, MediaType: "show"})
		}
	}
	return out
}

// GetOrWarmHeroBackdrops returns cached 24h backdrops and warms them asynchronously if stale/empty.
func (a *App) GetOrWarmHeroBackdrops() []HeroBackdrop {
	a.discoverMu.RLock()
	cached := cloneHeroBackdrops(a.heroBackdrops)
	fresh := !a.heroBackdropsAt.IsZero() && time.Since(a.heroBackdropsAt) < heroBackdropTTL
	a.discoverMu.RUnlock()
	if fresh {
		return cached
	}

	a.mu.RLock()
	hasTMDBKey := a.isProviderValidLocked("tmdb")
	hasMDBListKey := a.isProviderValidLocked("mdblist")
	a.mu.RUnlock()
	if (!hasTMDBKey && !hasMDBListKey) || (!hasTMDBKey && a.isRateLimited()) {
		return cached
	}

	a.discoverMu.Lock()
	if !a.heroBackdropsAt.IsZero() && time.Since(a.heroBackdropsAt) < heroBackdropTTL {
		freshCopy := cloneHeroBackdrops(a.heroBackdrops)
		a.discoverMu.Unlock()
		return freshCopy
	}
	if !a.heroWarming {
		a.heroWarming = true
		go a.warmHeroBackdrops()
	}
	staleCopy := cloneHeroBackdrops(a.heroBackdrops)
	a.discoverMu.Unlock()
	return staleCopy
}

func (a *App) warmHeroBackdrops() {
	defer func() {
		a.discoverMu.Lock()
		a.heroWarming = false
		a.discoverMu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_ = a.refreshHeroBackdrops(ctx)
}

func (a *App) persistHeroBackdrops(out []HeroBackdrop) {
	now := time.Now()
	a.discoverMu.Lock()
	a.heroBackdrops = cloneHeroBackdrops(out)
	a.heroBackdropsAt = now
	a.discoverMu.Unlock()

	a.mu.Lock()
	a.state.HeroBackdropCache = cloneHeroBackdrops(out)
	a.state.HeroBackdropCachedAt = now.UTC().Format(time.RFC3339)
	_ = a.saveStateLocked()
	a.mu.Unlock()
}

// ForceRefreshHeroBackdrops immediately fetches a fresh backdrop batch (up to 50 from TMDB when configured)
// and updates the 24-hour disk-cached buffer.
func (a *App) ForceRefreshHeroBackdrops(ctx context.Context) ([]HeroBackdrop, error) {
	if a.tmdbAPIKey() != "" {
		backdrops, err := a.fetchTMDBTopAndPopularBackdrops(ctx, true)
		if err != nil {
			a.writeLog("WARN", "API", "Failed refreshing TMDB top-rated/popular backdrops", err.Error())
			return nil, err
		}
		a.persistHeroBackdrops(backdrops)
		a.mu.Lock()
		a.cacheEpoch++
		a.mu.Unlock()
		a.writeLog("INFO", "API", fmt.Sprintf("Refreshed %d TMDB HD widescreen backdrops", len(backdrops)), "")
		return backdrops, nil
	}

	backdrops := a.refreshHeroBackdrops(ctx)
	if len(backdrops) == 0 {
		return nil, fmt.Errorf("no backdrops available")
	}
	return backdrops, nil
}

func (a *App) refreshHeroBackdrops(ctx context.Context) []HeroBackdrop {
	if a.tmdbAPIKey() != "" {
		backdrops, err := a.fetchTMDBTopAndPopularBackdrops(ctx, false)
		if err == nil && len(backdrops) > 0 {
			a.persistHeroBackdrops(backdrops)
			a.writeLog("INFO", "API", fmt.Sprintf("Loaded %d TMDB HD widescreen backdrops (24h buffer)", len(backdrops)), "")
			return backdrops
		}
		if err != nil {
			a.writeLog("WARN", "API", "TMDB backdrop fetch failed; checking fallback pool", err.Error())
		}
	}

	a.mu.RLock()
	hasKey := a.state.MDBListAPIKey != ""
	cachedLists := make([]MDBListMeta, len(a.state.CachedLists))
	copy(cachedLists, a.state.CachedLists)
	topGenre := ""
	if a.state.Stats != nil {
		topGenre = strings.TrimSpace(a.state.Stats.Summary.TopGenre.Name)
	}
	a.mu.RUnlock()

	if !hasKey || a.isRateLimited() {
		return nil
	}

	allowAnimation := containsAnimationKeyword(topGenre)
	if !allowAnimation {
		for _, cl := range cachedLists {
			if cl.Category == "own" && containsAnimationKeyword(cl.Name) {
				allowAnimation = true
				break
			}
		}
	}

	seenCand := make(map[string]bool)
	candidates := make([]heroCandidate, 0, 32)
	addCandidate := func(c heroCandidate) {
		if c.TMDBID <= 0 {
			return
		}
		c.MediaType = normalizeHeroMediaType(c.MediaType, "movie")
		key := c.MediaType + ":" + strconv.Itoa(c.TMDBID)
		if seenCand[key] {
			return
		}
		seenCand[key] = true
		candidates = append(candidates, c)
	}

	// 1. Sample up to 2 non-empty own/watchlist lists first.
	var userLists []MDBListMeta
	for _, cl := range cachedLists {
		if cl.Category == "own" && (cl.Items > 0 || cl.ID > 0) {
			userLists = append(userLists, cl)
		}
	}
	for _, cl := range cachedLists {
		if (cl.Category == "watchlist" || cl.ID == WatchlistListID) && (cl.Items > 0 || cl.ID == WatchlistListID) {
			userLists = append(userLists, cl)
		}
	}
	sampledUserLists := 0
	for _, cl := range userLists {
		if sampledUserLists >= 2 || a.isRateLimited() {
			break
		}
		items := a.sampleListHeroCandidates(ctx, cl, 15)
		if len(items) > 0 {
			sampledUserLists++
			for _, it := range items {
				addCandidate(it)
			}
		}
	}

	// 2. Harvest recently watched items from /sync/watched?limit=15.
	if !a.isRateLimited() {
		wq := url.Values{}
		wq.Set("limit", "15")
		if raw, err := a.mdblistGET(ctx, "/sync/watched", wq); err == nil {
			var watched struct {
				Movies []watchedEntry `json:"movies"`
				Shows  []watchedEntry `json:"shows"`
			}
			if json.Unmarshal(raw, &watched) == nil {
				for _, m := range watched.Movies {
					if id := extractWatchedTMDBID(m, "movie"); id > 0 {
						addCandidate(heroCandidate{TMDBID: id, MediaType: "movie"})
					}
				}
				for _, s := range watched.Shows {
					if id := extractWatchedTMDBID(s, "show"); id > 0 {
						addCandidate(heroCandidate{TMDBID: id, MediaType: "show"})
					}
				}
			}
		}
	}

	// 3. Fallback to 1-2 top/curated DiscoverIndex lists only if <6 candidates gathered.
	if len(candidates) < 6 && !a.isRateLimited() {
		idx := a.getDiscoverIndex(ctx)
		if idx != nil {
			sampledFallback := 0
			for _, entry := range idx.Entries {
				if sampledFallback >= 2 || len(candidates) >= 12 || a.isRateLimited() {
					break
				}
				if entry.ID <= 0 || entry.Tags["official"] || (!entry.Tags["top"] && !entry.Tags["curated"]) {
					continue
				}
				items := a.sampleListHeroCandidates(ctx, entry.MDBListMeta, 15)
				if len(items) > 0 {
					sampledFallback++
					for _, it := range items {
						addCandidate(it)
					}
				}
			}
		}
	}

	if len(candidates) == 0 {
		a.stampEmptyHeroCooldown()
		return nil
	}

	rand.Shuffle(len(candidates), func(i, j int) {
		candidates[i], candidates[j] = candidates[j], candidates[i]
	})
	if len(candidates) > heroMaxCandidates {
		candidates = candidates[:heroMaxCandidates]
	}

	type resolvedHero struct {
		hero           HeroBackdrop
		matchesTop     bool
		originalOrder  int
	}

	jobs := make(chan int, len(candidates))
	for i := range candidates {
		jobs <- i
	}
	close(jobs)

	var (
		wg       sync.WaitGroup
		resMu    sync.Mutex
		resolved = make([]resolvedHero, 0, len(candidates))
	)
	workers := heroWorkers
	if len(candidates) < workers {
		workers = len(candidates)
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if a.isRateLimited() {
					return
				}
				cand := candidates[idx]
				endpoint := fmt.Sprintf("/tmdb/%s/%d", cand.MediaType, cand.TMDBID)
				reqCtx, cancel := context.WithTimeout(ctx, heroTimeout)
				raw, err := a.mdblistGET(reqCtx, endpoint, nil)
				cancel()
				if err != nil {
					continue
				}
				var detail tmdbDetailResp
				if json.Unmarshal(raw, &detail) != nil {
					continue
				}
				backdropURL := strings.TrimSpace(detail.Backdrop)
				title := strings.TrimSpace(detail.Title)
				if backdropURL == "" || title == "" {
					continue
				}

				hasAnimGenre := false
				hasFamilyGenre := false
				matchesTop := false
				for _, g := range detail.Genres {
					gt := strings.ToLower(strings.TrimSpace(g.Title))
					switch gt {
					case "animation", "anime", "kids":
						hasAnimGenre = true
					case "family":
						hasFamilyGenre = true
					}
					if matchesUserTopGenre(g.Title, topGenre) {
						matchesTop = true
					}
				}
				if !allowAnimation {
					cert := strings.ToUpper(strings.TrimSpace(detail.Certification))
					isKidsCert := cert == "G" || cert == "TV-Y" || cert == "TV-Y7" || cert == "TV-G"
					if hasAnimGenre || (hasFamilyGenre && isKidsCert) {
						continue
					}
				}

				resMu.Lock()
				resolved = append(resolved, resolvedHero{
					hero: HeroBackdrop{
						Title:       title,
						Year:        detail.Year,
						MediaType:   cand.MediaType,
						BackdropURL: backdropURL,
					},
					matchesTop:    matchesTop,
					originalOrder: idx,
				})
				resMu.Unlock()
			}
		}()
	}
	wg.Wait()

	if len(resolved) == 0 {
		a.stampEmptyHeroCooldown()
		return nil
	}

	sort.SliceStable(resolved, func(i, j int) bool {
		if resolved[i].matchesTop != resolved[j].matchesTop {
			return resolved[i].matchesTop
		}
		return resolved[i].originalOrder < resolved[j].originalOrder
	})
	if len(resolved) > heroMaxBackdrops {
		resolved = resolved[:heroMaxBackdrops]
	}

	out := make([]HeroBackdrop, 0, len(resolved))
	for _, r := range resolved {
		out = append(out, r.hero)
	}

	a.discoverMu.Lock()
	a.heroBackdrops = cloneHeroBackdrops(out)
	a.heroBackdropsAt = time.Now()
	a.discoverMu.Unlock()

	return out
}

func (a *App) stampEmptyHeroCooldown() {
	if a.isRateLimited() {
		return
	}
	a.discoverMu.Lock()
	a.heroBackdrops = nil
	a.heroBackdropsAt = time.Now().Add(-23 * time.Hour)
	a.discoverMu.Unlock()
}
