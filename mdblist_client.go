package main

import (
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
	req.Header.Set("User-Agent", "silo-plugin-mdblist-sync/"+pluginVersion)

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
	if resp.StatusCode >= 400 {
		a.writeLog("ERROR", "API", fmt.Sprintf("MDBList %s HTTP %d on %s", method, resp.StatusCode, endpoint), string(body))
		return nil, fmt.Errorf("MDBList HTTP %d: %s", resp.StatusCode, string(body))
	}
	return body, nil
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
	src := strings.ToLower(strings.TrimSpace(meta.Source))
	uname := strings.ToLower(strings.TrimSpace(meta.UserName))
	return (cat == "official" || src == "official" || uname == "official") && strings.TrimSpace(meta.Slug) != ""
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

func resolveItemsEndpoint(listID int, category string) string {
	return resolveListItemsEndpoint(MDBListMeta{ID: listID, Category: category})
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

func achievementTierRank(tier string) int {
	switch strings.ToLower(strings.TrimSpace(tier)) {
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

func parseUserStats(raw []byte) (*MDBListStats, error) {
	var resp struct {
		Stats MDBListStats `json:"stats"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	return &resp.Stats, nil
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

	var earned []MDBListAchievement
	var upNext []MDBListAchievement
	for _, ach := range byCode {
		if ach.Unlocked {
			earned = append(earned, ach)
		} else if ach.Progress > 0 && ach.Threshold > 0 {
			upNext = append(upNext, ach)
		}
	}

	sort.SliceStable(earned, func(i, j int) bool {
		pi, pj := earned[i].PinnedOrder != nil, earned[j].PinnedOrder != nil
		if pi != pj {
			return pi
		}
		if pi && pj && *earned[i].PinnedOrder != *earned[j].PinnedOrder {
			return *earned[i].PinnedOrder < *earned[j].PinnedOrder
		}
		ti, tj := achievementTierRank(earned[i].Tier), achievementTierRank(earned[j].Tier)
		if ti != tj {
			return ti > tj
		}
		if earned[i].UnlockedAt != earned[j].UnlockedAt {
			return earned[i].UnlockedAt > earned[j].UnlockedAt
		}
		return earned[i].Title < earned[j].Title
	})
	if len(earned) > 6 {
		earned = earned[:6]
	}

	sort.SliceStable(upNext, func(i, j int) bool {
		ri := upNext[i].Progress / upNext[i].Threshold
		rj := upNext[j].Progress / upNext[j].Threshold
		if ri != rj {
			return ri > rj
		}
		ti, tj := achievementTierRank(upNext[i].Tier), achievementTierRank(upNext[j].Tier)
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
	q.Set("append_to_response", "poster")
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
	var entries []mdblistEntry
	if scope != "show" {
		entries = append(entries, page.Movies...)
	}
	if scope != "movie" {
		entries = append(entries, page.Shows...)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Rank == entries[j].Rank {
			return i < j
		}
		return entries[i].Rank < entries[j].Rank
	})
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

		const batchSize = 6
		const maxWorkers = 4
		// Skip transient fetch errors for the remainder of this run without persisting into probedEmptyCount.
		runSkipped := make(map[string]bool)

		for {
			a.mu.RLock()
			hasKey := a.state.MDBListAPIKey != ""
			quotaLowForFree := !a.isSupporterTierLocked() &&
				a.state.RateLimit.Limit <= 1000 &&
				a.state.RateLimit.Remaining > 0 &&
				a.state.RateLimit.Remaining < 350
			var batch []MDBListMeta
			if hasKey && !quotaLowForFree {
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

			if quotaLowForFree {
				a.writeLog("INFO", "REFRESH", "Paused background cover backfill to preserve remaining free-tier MDBList API quota", "")
				break
			}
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
						key := fmt.Sprintf("%s:%d", item.Category, item.ID)
						reqCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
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
					a.discoverPosterMu.Lock()
					if a.discoverPosterCache == nil {
						a.discoverPosterCache = make(map[int][]string)
					}
					for id, posters := range nonExt {
						a.discoverPosterCache[id] = posters
					}
					a.discoverPosterMu.Unlock()
				}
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
	} else if parsed, err := parseUserStats(statsRaw); err != nil {
		a.writeLog("WARN", "REFRESH", "Failed parsing MDBList watch stats", err.Error())
		statsPtr = prevStats
	} else {
		statsPtr = parsed
	}

	var achPtr *MDBListAchievementsSummary
	if achErr != nil {
		a.writeLog("WARN", "REFRESH", "Failed fetching MDBList achievements", achErr.Error())
		achPtr = prevAch
	} else if parsed, err := parseUserAchievements(achRaw); err != nil {
		a.writeLog("WARN", "REFRESH", "Failed parsing MDBList achievements", err.Error())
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

	a.discoverPosterMu.Lock()
	for _, l := range allLists {
		if l.Category != "external" && l.Category != "watchlist" && l.ID != 0 && len(l.PreviewPosters) > 0 {
			a.discoverPosterCache[l.ID] = l.PreviewPosters
		}
	}
	a.discoverPosterMu.Unlock()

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
				PreserveOrder:  true,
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
	var collected []mdblistEntry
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
		q.Set("append_to_response", "poster")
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
			for _, m := range page.Movies {
				m.MediaType = "movie"
				collected = append(collected, m)
			}
		}
		if scope != "movie" {
			for _, s := range page.Shows {
				s.MediaType = "series"
				collected = append(collected, s)
			}
		}

		if (maxItems > 0 && len(collected) >= maxItems) || !page.Pagination.HasMore || (len(page.Movies)+len(page.Shows) == 0) {
			break
		}
		offset += pageSize
	}

	sort.SliceStable(collected, func(i, j int) bool {
		if collected[i].Rank == collected[j].Rank {
			return i < j
		}
		return collected[i].Rank < collected[j].Rank
	})

	if maxItems > 0 && len(collected) > maxItems {
		collected = collected[:maxItems]
	}
	return collected, extractPreviewPosters(collected, 5), nil
}

func (a *App) fetchMDBListItems(ctx context.Context, listID int, category string, maxItems int) ([]mdblistEntry, []string, error) {
	return a.fetchMDBListItemsForMeta(ctx, MDBListMeta{ID: listID, Category: category}, maxItems)
}

func filterNonEmptyDiscoverLists(items []MDBListMeta) []MDBListMeta {
	out := make([]MDBListMeta, 0, len(items))
	for _, item := range items {
		if item.ID <= 0 || item.Category == "external" || item.Category == "watchlist" {
			continue
		}
		out = append(out, item)
	}
	return out
}

func (a *App) getDiscoverPools(ctx context.Context) (topPool, curatedPool, mergedPool []MDBListMeta) {
	a.discoverMu.RLock()
	if !a.discoverPoolAt.IsZero() &&
		time.Since(a.discoverPoolAt) < 15*time.Minute &&
		(len(a.discoverPool) > 0 || len(a.discoverTopPool) > 0 || len(a.discoverCuratedPool) > 0) {
		topCp := make([]MDBListMeta, len(a.discoverTopPool))
		copy(topCp, a.discoverTopPool)
		curCp := make([]MDBListMeta, len(a.discoverCuratedPool))
		copy(curCp, a.discoverCuratedPool)
		poolCp := make([]MDBListMeta, len(a.discoverPool))
		copy(poolCp, a.discoverPool)
		a.discoverMu.RUnlock()
		return topCp, curCp, poolCp
	}
	a.discoverMu.RUnlock()

	var (
		wg         sync.WaitGroup
		topRaw     []byte
		topErr     error
		curatedRaw []byte
		curatedErr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		q := url.Values{}
		q.Set("limit", "200")
		topRaw, topErr = a.mdblistGET(ctx, "/lists/top", q)
	}()
	go func() {
		defer wg.Done()
		q := url.Values{}
		q.Set("limit", "200")
		curatedRaw, curatedErr = a.mdblistGET(ctx, "/lists/curated", q)
	}()
	wg.Wait()

	var topLists []MDBListMeta
	var topDecodeErr error
	if topErr == nil {
		if decoded, err := decodeListArrayOrWrapper(topRaw); err == nil {
			topLists = filterNonEmptyDiscoverLists(decoded)
		} else {
			topDecodeErr = err
		}
	}

	var curLists []MDBListMeta
	var curDecodeErr error
	if curatedErr == nil {
		if decoded, err := decodeListArrayOrWrapper(curatedRaw); err == nil {
			curLists = filterNonEmptyDiscoverLists(decoded)
		} else {
			curDecodeErr = err
		}
	}

	byID := make(map[int]MDBListMeta)
	mergeList := func(items []MDBListMeta) {
		for _, item := range items {
			if item.ID <= 0 || item.Category == "external" || item.Category == "watchlist" {
				continue
			}
			if prev, exists := byID[item.ID]; exists {
				if item.Likes == 0 && prev.Likes > 0 {
					item.Likes = prev.Likes
				}
				if len(item.PreviewPosters) == 0 && len(prev.PreviewPosters) > 0 {
					item.PreviewPosters = prev.PreviewPosters
				}
				if item.Description == nil && prev.Description != nil {
					item.Description = prev.Description
				}
			}
			byID[item.ID] = item
		}
	}

	mergeList(topLists)
	mergeList(curLists)

	a.mu.RLock()
	var cachedPublic []MDBListMeta
	for _, cl := range a.state.CachedLists {
		if cl.ID > 0 && cl.Category != "external" && cl.Category != "watchlist" && !cl.Private {
			cachedPublic = append(cachedPublic, cl)
		}
	}
	a.mu.RUnlock()
	mergeList(cachedPublic)

	pool := make([]MDBListMeta, 0, len(byID))
	for _, m := range byID {
		pool = append(pool, m)
	}

	a.discoverMu.Lock()
	a.discoverTopPool = topLists
	a.discoverCuratedPool = curLists
	a.discoverPool = pool
	if (topErr == nil && topDecodeErr == nil) || (curatedErr == nil && curDecodeErr == nil) || len(pool) > 0 {
		a.discoverPoolAt = time.Now()
	}
	a.discoverMu.Unlock()

	topCp := make([]MDBListMeta, len(topLists))
	copy(topCp, topLists)
	curCp := make([]MDBListMeta, len(curLists))
	copy(curCp, curLists)
	poolCp := make([]MDBListMeta, len(pool))
	copy(poolCp, pool)
	return topCp, curCp, poolCp
}

func (a *App) getDiscoverPool(ctx context.Context) []MDBListMeta {
	_, _, merged := a.getDiscoverPools(ctx)
	return merged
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

func (a *App) getOfficialDiscoverPool(ctx context.Context) ([]MDBListMeta, error) {
	a.discoverMu.RLock()
	if !a.discoverOfficialAt.IsZero() && time.Since(a.discoverOfficialAt) < 15*time.Minute && len(a.discoverOfficialPool) > 0 {
		cp := make([]MDBListMeta, len(a.discoverOfficialPool))
		copy(cp, a.discoverOfficialPool)
		a.discoverMu.RUnlock()
		return cp, nil
	}
	a.discoverMu.RUnlock()

	raw, err := a.mdblistGET(ctx, "/lists/official", nil)
	if err != nil {
		return nil, err
	}
	decoded, err := decodeListArrayOrWrapper(raw)
	if err != nil {
		return nil, err
	}
	officials := make([]MDBListMeta, 0, len(decoded))
	for _, item := range decoded {
		if strings.TrimSpace(item.Slug) == "" {
			continue
		}
		item.Category = "official"
		item.Type = "official"
		item.Source = "official"
		if item.UserName == "" {
			item.UserName = "official"
		}
		officials = append(officials, item)
	}

	a.discoverMu.Lock()
	a.discoverOfficialPool = officials
	if len(officials) > 0 {
		a.discoverOfficialAt = time.Now()
	}
	a.discoverMu.Unlock()

	cp := make([]MDBListMeta, len(officials))
	copy(cp, officials)
	return cp, nil
}

var franchiseKeywords = []string{
	"universe", "collection", "trilogy", "saga", "star wars", "marvel", "mcu",
	"james bond", "007", "harry potter", "lord of the rings", "batman", "alien",
	"john wick", "jurassic", "fast & furious", "fast and furious", "mission impossible",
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

func (a *App) getFranchiseDiscoverPool(ctx context.Context) []MDBListMeta {
	a.discoverMu.RLock()
	if !a.discoverFranchiseAt.IsZero() && time.Since(a.discoverFranchiseAt) < 15*time.Minute && len(a.discoverFranchisePool) > 0 {
		cp := make([]MDBListMeta, len(a.discoverFranchisePool))
		copy(cp, a.discoverFranchisePool)
		a.discoverMu.RUnlock()
		return cp
	}
	a.discoverMu.RUnlock()

	queries := []string{"universe", "collection", "trilogy"}
	var (
		wg       sync.WaitGroup
		pool     []MDBListMeta
		queryRes = make([][]MDBListMeta, len(queries))
		anyOK    bool
		okMu     sync.Mutex
	)
	wg.Add(1 + len(queries))
	go func() {
		defer wg.Done()
		pool = a.getDiscoverPool(ctx)
	}()
	for i, qStr := range queries {
		go func(idx int, qTerm string) {
			defer wg.Done()
			qv := url.Values{}
			qv.Set("query", qTerm)
			qv.Set("limit", "30")
			raw, err := a.mdblistGET(ctx, "/lists/search", qv)
			if err != nil {
				return
			}
			if decoded, decErr := decodeListArrayOrWrapper(raw); decErr == nil {
				queryRes[idx] = decoded
				okMu.Lock()
				anyOK = true
				okMu.Unlock()
			}
		}(i, qStr)
	}
	wg.Wait()

	byID := make(map[int]MDBListMeta)
	consider := func(items []MDBListMeta, requireKeyword bool) {
		for _, item := range items {
			if item.ID <= 0 || item.Category == "external" || item.Category == "watchlist" {
				continue
			}
			if requireKeyword && !matchesFranchiseKeyword(item) {
				continue
			}
			if prev, exists := byID[item.ID]; exists {
				if item.Likes == 0 && prev.Likes > 0 {
					item.Likes = prev.Likes
				}
				if len(item.PreviewPosters) == 0 && len(prev.PreviewPosters) > 0 {
					item.PreviewPosters = prev.PreviewPosters
				}
				if item.Description == nil && prev.Description != nil {
					item.Description = prev.Description
				}
			}
			byID[item.ID] = item
		}
	}

	consider(pool, true)
	for _, res := range queryRes {
		consider(res, true)
	}
	// If keyword filtering left fewer than expected from targeted search results, also retain direct hits.
	if len(byID) < 20 {
		for _, res := range queryRes {
			consider(res, false)
		}
	}

	franchises := make([]MDBListMeta, 0, len(byID))
	for _, m := range byID {
		franchises = append(franchises, m)
	}
	sort.SliceStable(franchises, func(i, j int) bool {
		if franchises[i].Likes != franchises[j].Likes {
			return franchises[i].Likes > franchises[j].Likes
		}
		return franchises[i].Items > franchises[j].Items
	})

	a.discoverMu.Lock()
	a.discoverFranchisePool = franchises
	if anyOK || len(franchises) > 0 {
		a.discoverFranchiseAt = time.Now()
	}
	a.discoverMu.Unlock()

	cp := make([]MDBListMeta, len(franchises))
	copy(cp, franchises)
	return cp
}

func (a *App) enrichDiscoverPosters(results []DiscoverListResult, maxFetch int) {
	const emptyNegativeTTL = 30 * time.Minute

	a.mu.RLock()
	isSupporter := a.isSupporterTierLocked()
	cachedPosters := make(map[int][]string)
	for _, cl := range a.state.CachedLists {
		if cl.Category != "external" && cl.ID != 0 && len(cl.PreviewPosters) > 0 {
			cachedPosters[cl.ID] = cl.PreviewPosters
		}
	}
	a.mu.RUnlock()

	if maxFetch <= 0 {
		if isSupporter {
			maxFetch = 30
		} else {
			maxFetch = 6
		}
	}

	a.discoverPosterMu.RLock()
	for i := range results {
		if len(results[i].PreviewPosters) > 0 {
			continue
		}
		key := discoverResultPosterKey(results[i])
		if posters, ok := cachedPosters[key]; ok {
			results[i].PreviewPosters = posters
		} else if posters, ok := a.discoverPosterCache[key]; ok {
			results[i].PreviewPosters = posters
		}
	}
	a.discoverPosterMu.RUnlock()

	now := time.Now()
	var missingIdx []int
	a.discoverMu.RLock()
	for i := range results {
		key := discoverResultPosterKey(results[i])
		if len(results[i].PreviewPosters) > 0 || key == 0 {
			continue
		}
		if a.discoverPosterEmptyAt != nil {
			if ts, empty := a.discoverPosterEmptyAt[key]; empty && now.Sub(ts) < emptyNegativeTTL {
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
	workers := 4
	if isSupporter {
		workers = 8
	}
	if len(missingIdx) < workers {
		workers = len(missingIdx)
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				key := discoverResultPosterKey(results[idx])
				reqCtx, cancel := context.WithTimeout(context.Background(), 9*time.Second)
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
		a.discoverPosterMu.Lock()
		if a.discoverPosterCache == nil {
			a.discoverPosterCache = make(map[int][]string)
		}
		for id, posters := range newMap {
			a.discoverPosterCache[id] = posters
		}
		a.discoverPosterMu.Unlock()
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
			if cachedAt.Sub(ts) >= emptyNegativeTTL {
				delete(a.discoverPosterEmptyAt, id)
			}
		}
		a.discoverMu.Unlock()
	}
}

func scoreDiscoverPoolItems(pool []MDBListMeta, qStr string) []MDBListMeta {
	type scoredMeta struct {
		meta  MDBListMeta
		score int
	}
	qNorm := normalizeSearchText(qStr)
	ranked := make([]scoredMeta, 0)
	for _, item := range pool {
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
		if sc <= 0 {
			continue
		}
		ranked = append(ranked, scoredMeta{meta: item, score: sc})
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
	out := make([]MDBListMeta, 0, len(ranked))
	for _, sm := range ranked {
		out = append(out, sm.meta)
	}
	return out
}

func parsePosterIDList(raw string, maxIDs int) []int {
	if maxIDs <= 0 {
		return nil
	}
	seen := make(map[int]bool)
	ids := make([]int, 0)
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		id, err := strconv.Atoi(p)
		if err != nil || id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
		if len(ids) >= maxIDs {
			break
		}
	}
	return ids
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
	isSupporter := a.isSupporterTierLocked()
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
		maxIDs := 6
		if isSupporter {
			maxIDs = 25
		}
		ids := parsePosterIDList(qStr, maxIDs)
		results := make([]DiscoverListResult, 0, len(ids))
		for _, id := range ids {
			results = append(results, DiscoverListResult{
				MDBListMeta:  MDBListMeta{ID: id},
				AlreadyLiked: likedIDs[id],
			})
		}
		if len(results) > 0 {
			a.enrichDiscoverPosters(results, maxIDs)
		}
		return results, nil
	}

	var candidateLists []MDBListMeta

	switch m {
	case "", "search":
		if qStr == "" {
			topPool, _, mergedPool := a.getDiscoverPools(ctx)
			src := topPool
			if len(src) == 0 {
				src = mergedPool
			}
			lists := make([]MDBListMeta, len(src))
			copy(lists, src)
			sort.SliceStable(lists, func(i, j int) bool {
				if lists[i].Likes != lists[j].Likes {
					return lists[i].Likes > lists[j].Likes
				}
				return lists[i].Items > lists[j].Items
			})
			maxSearchZero := 25
			if isSupporter {
				maxSearchZero = 50
			}
			if len(lists) > maxSearchZero {
				lists = lists[:maxSearchZero]
			}
			candidateLists = lists
			break
		}
		var (
			wg        sync.WaitGroup
			searchRes []MDBListMeta
			searchErr error
			pool      []MDBListMeta
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			qv := url.Values{}
			qv.Set("query", qStr)
			qv.Set("limit", "40")
			raw, err := a.mdblistGET(ctx, "/lists/search", qv)
			if err != nil {
				searchErr = err
				return
			}
			searchRes, searchErr = decodeListArrayOrWrapper(raw)
		}()
		go func() {
			defer wg.Done()
			pool = a.getDiscoverPool(ctx)
		}()
		wg.Wait()

		type scoredMeta struct {
			meta  MDBListMeta
			score int
		}
		byID := make(map[int]scoredMeta)
		for _, item := range searchRes {
			sc := scoreQueryMatch(qStr, item.Name)
			if cu := scoreQueryMatch(qStr, item.UserName); cu > sc {
				sc = cu
			}
			if sc < 70 {
				sc = 70
			}
			byID[item.ID] = scoredMeta{meta: item, score: sc}
		}
		for _, item := range pool {
			sc := scoreQueryMatch(qStr, item.Name)
			if cu := scoreQueryMatch(qStr, item.UserName); cu > sc {
				sc = cu
			}
			if item.Description != nil && *item.Description != "" {
				if descNorm := normalizeSearchText(*item.Description); descNorm != "" && strings.Contains(descNorm, normalizeSearchText(qStr)) && sc < 60 {
					sc = 60
				}
			}
			if sc == 0 {
				continue
			}
			if prev, exists := byID[item.ID]; exists {
				if sc > prev.score {
					prev.score = sc
					byID[item.ID] = prev
				}
			} else {
				byID[item.ID] = scoredMeta{meta: item, score: sc}
			}
		}
		if searchErr != nil && len(byID) == 0 {
			return nil, searchErr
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
		if len(ranked) > 40 {
			ranked = ranked[:40]
		}
		for _, sm := range ranked {
			candidateLists = append(candidateLists, sm.meta)
		}

	case "user":
		if qStr == "" {
			pool := a.getDiscoverPool(ctx)
			sort.SliceStable(pool, func(i, j int) bool {
				if pool[i].Likes != pool[j].Likes {
					return pool[i].Likes > pool[j].Likes
				}
				return pool[i].Items > pool[j].Items
			})
			maxCreators := 20
			if isSupporter {
				maxCreators = 40
			}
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
				if len(candidateLists) >= maxCreators {
					break
				}
			}
			break
		}
		var (
			wg        sync.WaitGroup
			exactRes  []MDBListMeta
			searchRes []MDBListMeta
			pool      []MDBListMeta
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
			qv := url.Values{}
			qv.Set("query", qStr)
			qv.Set("limit", "50")
			raw, err := a.mdblistGET(ctx, "/lists/search", qv)
			if err == nil {
				searchRes, _ = decodeListArrayOrWrapper(raw)
			}
		}()
		go func() {
			defer wg.Done()
			pool = a.getDiscoverPool(ctx)
		}()
		wg.Wait()

		type scoredMeta struct {
			meta  MDBListMeta
			score int
		}
		byID := make(map[int]scoredMeta)
		consider := func(item MDBListMeta, minScore int) {
			if item.ID <= 0 {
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
		for _, item := range pool {
			consider(item, 0)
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
		if len(ranked) > 40 {
			ranked = ranked[:40]
		}
		for _, sm := range ranked {
			candidateLists = append(candidateLists, sm.meta)
		}

	case "top":
		topPool, _, _ := a.getDiscoverPools(ctx)
		if len([]rune(qStr)) >= 2 {
			candidateLists = scoreDiscoverPoolItems(topPool, qStr)
		} else {
			candidateLists = topPool
		}

	case "curated":
		_, curatedPool, _ := a.getDiscoverPools(ctx)
		if len([]rune(qStr)) >= 2 {
			candidateLists = scoreDiscoverPoolItems(curatedPool, qStr)
		} else {
			candidateLists = curatedPool
		}

	case "official":
		officialPool, err := a.getOfficialDiscoverPool(ctx)
		if err != nil {
			return nil, err
		}
		scoped := make([]MDBListMeta, 0, len(officialPool))
		for _, item := range officialPool {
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
			scoped = append(scoped, item)
		}
		if len([]rune(qStr)) >= 2 {
			candidateLists = scoreDiscoverPoolItems(scoped, qStr)
		} else {
			candidateLists = scoped
		}

	case "franchises":
		if qStr == "" {
			fPool := a.getFranchiseDiscoverPool(ctx)
			maxFranchises := 20
			if isSupporter {
				maxFranchises = 40
			}
			if len(fPool) > maxFranchises {
				fPool = fPool[:maxFranchises]
			}
			candidateLists = fPool
			break
		}
		var (
			wg        sync.WaitGroup
			searchRes []MDBListMeta
			searchErr error
			pool      []MDBListMeta
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			qv := url.Values{}
			qv.Set("query", qStr)
			qv.Set("limit", "40")
			raw, err := a.mdblistGET(ctx, "/lists/search", qv)
			if err != nil {
				searchErr = err
				return
			}
			searchRes, searchErr = decodeListArrayOrWrapper(raw)
		}()
		go func() {
			defer wg.Done()
			pool = a.getDiscoverPool(ctx)
		}()
		wg.Wait()

		type scoredMeta struct {
			meta  MDBListMeta
			score int
		}
		byID := make(map[int]scoredMeta)
		for _, item := range searchRes {
			sc := scoreQueryMatch(qStr, item.Name)
			if cu := scoreQueryMatch(qStr, item.UserName); cu > sc {
				sc = cu
			}
			if sc < 70 {
				sc = 70
			}
			byID[item.ID] = scoredMeta{meta: item, score: sc}
		}
		for _, item := range pool {
			sc := scoreQueryMatch(qStr, item.Name)
			if cu := scoreQueryMatch(qStr, item.UserName); cu > sc {
				sc = cu
			}
			if item.Description != nil && *item.Description != "" {
				if descNorm := normalizeSearchText(*item.Description); descNorm != "" && strings.Contains(descNorm, normalizeSearchText(qStr)) && sc < 60 {
					sc = 60
				}
			}
			if sc == 0 {
				continue
			}
			if prev, exists := byID[item.ID]; exists {
				if sc > prev.score {
					prev.score = sc
					byID[item.ID] = prev
				}
			} else {
				byID[item.ID] = scoredMeta{meta: item, score: sc}
			}
		}
		if searchErr != nil && len(byID) == 0 {
			return nil, searchErr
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
		if len(ranked) > 40 {
			ranked = ranked[:40]
		}
		for _, sm := range ranked {
			candidateLists = append(candidateLists, sm.meta)
		}

	default:
		return nil, fmt.Errorf("unsupported discover mode: %s", mode)
	}

	maxPosterFetch := 6
	if isSupporter {
		maxPosterFetch = 30
	}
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

// AddOfficialList adds an official MDBList playlist (All, Movies, or Shows scoped) directly
// into CachedLists and Rules with a deterministic non-colliding ID for direct Silo syncing.
func (a *App) AddOfficialList(ctx context.Context, reqMeta MDBListMeta, mediaScope string) (int, error) {
	scope := normalizeMediaScope(mediaScope)
	slug := strings.TrimSpace(reqMeta.Slug)
	if slug == "" {
		return 0, fmt.Errorf("official list slug is required")
	}

	canonical := reqMeta
	if officialPool, err := a.getOfficialDiscoverPool(ctx); err == nil {
		for _, o := range officialPool {
			if strings.EqualFold(strings.TrimSpace(o.Slug), slug) {
				canonical = o
				break
			}
		}
	}

	synthID := officialSyntheticListID(canonical.ID, slug, scope)
	title := strings.TrimSpace(canonical.Name)
	if title == "" {
		title = slug
	}
	mtVal := "mixed"
	itemCount := canonical.Items
	switch scope {
	case "movie":
		mtVal = "movie"
		title += " (Movies)"
		if canonical.Movies > 0 {
			itemCount = canonical.Movies
		}
	case "show":
		mtVal = "show"
		title += " (TV Shows)"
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
		Source:      "official",
		Type:        "official",
		Category:    "official",
		Private:     false,
	}

	a.discoverPosterMu.RLock()
	if cached, ok := a.discoverPosterCache[synthID]; ok && len(cached) > 0 {
		entry.PreviewPosters = cached
	}
	a.discoverPosterMu.RUnlock()

	if len(entry.PreviewPosters) == 0 {
		if fetched, total, fErr := a.fetchListPreviewPostersForMeta(ctx, entry, 5, scope); fErr == nil {
			if len(fetched) > 0 {
				entry.PreviewPosters = fetched
				a.discoverPosterMu.Lock()
				if a.discoverPosterCache == nil {
					a.discoverPosterCache = make(map[int][]string)
				}
				a.discoverPosterCache[synthID] = fetched
				a.discoverPosterMu.Unlock()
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
			PreserveOrder:  true,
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

// LikeMDBList likes a list on MDBList and immediately refreshes the cached liked lists.
func (a *App) LikeMDBList(ctx context.Context, listID int) error {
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
				if fetched, _, fErr := a.fetchListPreviewPosters(ctx, l.ID, "liked", 5); fErr == nil && len(fetched) > 0 {
					l.PreviewPosters = fetched
				}
			}
		}
		likedEntries = append(likedEntries, l)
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
				PreserveOrder:  true,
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

// UnlikeMDBList unlikes a list on MDBList (or removes a local Official list), clears cached entries, and disables its rule if unused elsewhere.
func (a *App) UnlikeMDBList(ctx context.Context, listID int) error {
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
