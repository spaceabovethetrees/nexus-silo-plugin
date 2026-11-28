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

func resolveItemsEndpoint(listID int, category string) string {
	cat := strings.ToLower(strings.TrimSpace(category))
	if listID == WatchlistListID || cat == "watchlist" {
		return "/watchlist/items"
	}
	if cat == "external" {
		return fmt.Sprintf("/external/lists/%d/items/", listID)
	}
	return fmt.Sprintf("/lists/%d/items/", listID)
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

func (a *App) fetchListPreviewPosters(ctx context.Context, listID int, category string, limit int) ([]string, int, error) {
	if limit <= 0 {
		limit = 5
	}
	q := url.Values{}
	q.Set("offset", "0")
	q.Set("limit", strconv.Itoa(limit))
	q.Set("append_to_response", "poster")
	q.Set("custom_artwork", "true")

	raw, err := a.mdblistGET(ctx, resolveItemsEndpoint(listID, category), q)
	if err != nil {
		return nil, 0, err
	}
	var page mdblistItemsPage
	if err := json.Unmarshal(raw, &page); err != nil {
		return nil, 0, err
	}
	var entries []mdblistEntry
	entries = append(entries, page.Movies...)
	entries = append(entries, page.Shows...)
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Rank == entries[j].Rank {
			return i < j
		}
		return entries[i].Rank < entries[j].Rank
	})
	total := page.Pagination.Total
	if total == 0 {
		total = len(entries)
	}
	return extractPreviewPosters(entries, 5), total, nil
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
		probedEmpty := make(map[string]bool)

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
					if probedEmpty[key] {
						continue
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
				wg       sync.WaitGroup
				resMu    sync.Mutex
				fetched  = make(map[string][]string, len(batch))
				nonExt   = make(map[int][]string, len(batch))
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
						posters, _, err := a.fetchListPreviewPosters(reqCtx, item.ID, item.Category, 5)
						cancel()

						resMu.Lock()
						if err != nil || len(posters) == 0 {
							probedEmpty[key] = true
						} else {
							fetched[key] = posters
							if item.Category != "external" {
								nonExt[item.ID] = posters
							}
							if len(posters) < 5 && (item.Items == 0 || len(posters) < item.Items) {
								probedEmpty[key] = true
							}
						}
						resMu.Unlock()
					}
				}()
			}
			wg.Wait()

			if len(fetched) > 0 {
				a.mu.Lock()
				changed := false
				for i := range a.state.CachedLists {
					cl := &a.state.CachedLists[i]
					key := fmt.Sprintf("%s:%d", cl.Category, cl.ID)
					if posters, ok := fetched[key]; ok && len(posters) > len(cl.PreviewPosters) {
						cl.PreviewPosters = posters
						changed = true
					}
				}
				if changed {
					_ = a.saveStateLocked()
				}
				a.mu.Unlock()

				if len(nonExt) > 0 {
					a.discoverPosterMu.Lock()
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
	var prevWatchlist *MDBListMeta
	for _, cl := range a.state.CachedLists {
		if len(cl.PreviewPosters) > 0 {
			existingPosters[fmt.Sprintf("%s:%d", cl.Category, cl.ID)] = cl.PreviewPosters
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

	a.discoverPosterMu.Lock()
	for _, l := range allLists {
		if l.Category != "external" && l.Category != "watchlist" && l.ID > 0 && len(l.PreviewPosters) > 0 {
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

func (a *App) fetchMDBListItems(ctx context.Context, listID int, category string, maxItems int) ([]mdblistEntry, []string, error) {
	var collected []mdblistEntry
	offset := 0
	pageSize := 1000
	endpoint := resolveItemsEndpoint(listID, category)

	for {
		q := url.Values{}
		q.Set("offset", strconv.Itoa(offset))
		q.Set("limit", strconv.Itoa(pageSize))
		q.Set("append_to_response", "poster")
		q.Set("custom_artwork", "true")

		raw, err := a.mdblistGET(ctx, endpoint, q)
		if err != nil {
			return nil, nil, err
		}

		var page mdblistItemsPage
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, nil, err
		}

		for _, m := range page.Movies {
			m.MediaType = "movie"
			collected = append(collected, m)
		}
		for _, s := range page.Shows {
			s.MediaType = "series"
			collected = append(collected, s)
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

func (a *App) getDiscoverPool(ctx context.Context) []MDBListMeta {
	a.discoverMu.RLock()
	if len(a.discoverPool) > 0 && time.Since(a.discoverPoolAt) < 15*time.Minute {
		cp := make([]MDBListMeta, len(a.discoverPool))
		copy(cp, a.discoverPool)
		a.discoverMu.RUnlock()
		return cp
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
		q.Set("limit", "100")
		topRaw, topErr = a.mdblistGET(ctx, "/lists/top", q)
	}()
	go func() {
		defer wg.Done()
		q := url.Values{}
		q.Set("limit", "100")
		curatedRaw, curatedErr = a.mdblistGET(ctx, "/lists/curated", q)
	}()
	wg.Wait()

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

	if topErr == nil {
		if topLists, err := decodeListArrayOrWrapper(topRaw); err == nil {
			mergeList(topLists)
		}
	}
	if curatedErr == nil {
		if curLists, err := decodeListArrayOrWrapper(curatedRaw); err == nil {
			mergeList(curLists)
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
	mergeList(cachedPublic)

	pool := make([]MDBListMeta, 0, len(byID))
	for _, m := range byID {
		pool = append(pool, m)
	}

	a.discoverMu.Lock()
	a.discoverPool = pool
	a.discoverPoolAt = time.Now()
	a.discoverMu.Unlock()

	cp := make([]MDBListMeta, len(pool))
	copy(cp, pool)
	return cp
}

func (a *App) enrichDiscoverPosters(results []DiscoverListResult, maxFetch int) {
	if maxFetch <= 0 {
		maxFetch = 5
	}
	a.mu.RLock()
	cachedPosters := make(map[int][]string)
	for _, cl := range a.state.CachedLists {
		if cl.Category != "external" && cl.ID > 0 && len(cl.PreviewPosters) > 0 {
			cachedPosters[cl.ID] = cl.PreviewPosters
		}
	}
	a.mu.RUnlock()

	a.discoverPosterMu.RLock()
	for i := range results {
		id := results[i].ID
		if len(results[i].PreviewPosters) > 0 {
			continue
		}
		if posters, ok := cachedPosters[id]; ok {
			results[i].PreviewPosters = posters
		} else if posters, ok := a.discoverPosterCache[id]; ok {
			results[i].PreviewPosters = posters
		}
	}
	a.discoverPosterMu.RUnlock()

	var missingIdx []int
	for i := range results {
		if len(results[i].PreviewPosters) == 0 && results[i].ID > 0 {
			missingIdx = append(missingIdx, i)
			if len(missingIdx) >= maxFetch {
				break
			}
		}
	}
	if len(missingIdx) == 0 {
		return
	}

	jobs := make(chan int, len(missingIdx))
	for _, idx := range missingIdx {
		jobs <- idx
	}
	close(jobs)

	var (
		wg     sync.WaitGroup
		resMu  sync.Mutex
		newMap = make(map[int][]string, len(missingIdx))
	)
	workers := 4
	if len(missingIdx) < workers {
		workers = len(missingIdx)
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				reqCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				posters, _, err := a.fetchListPreviewPosters(reqCtx, results[idx].ID, "list", 5)
				cancel()
				if err == nil && len(posters) > 0 {
					resMu.Lock()
					results[idx].PreviewPosters = posters
					newMap[results[idx].ID] = posters
					resMu.Unlock()
				}
			}
		}()
	}
	wg.Wait()

	if len(newMap) > 0 {
		a.discoverPosterMu.Lock()
		for id, posters := range newMap {
			a.discoverPosterCache[id] = posters
		}
		a.discoverPosterMu.Unlock()
	}
}

// DiscoverMDBList queries MDBList search, creator (with phonetic/fuzzy matching), top, or curated lists,
// annotates liked status, and enriches up to 8 uncached results with 5-poster coverflow thumbnails.
func (a *App) DiscoverMDBList(ctx context.Context, mode, query string) ([]DiscoverListResult, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	qStr := strings.TrimSpace(query)

	var candidateLists []MDBListMeta

	switch m {
	case "", "search":
		if qStr == "" {
			qv := url.Values{}
			qv.Set("limit", "30")
			raw, err := a.mdblistGET(ctx, "/lists/top", qv)
			if err != nil {
				return nil, err
			}
			topLists, err := decodeListArrayOrWrapper(raw)
			if err != nil {
				return nil, err
			}
			sort.SliceStable(topLists, func(i, j int) bool {
				if topLists[i].Likes != topLists[j].Likes {
					return topLists[i].Likes > topLists[j].Likes
				}
				return topLists[i].Items > topLists[j].Items
			})
			if len(topLists) > 30 {
				topLists = topLists[:30]
			}
			candidateLists = topLists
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
				if len(candidateLists) >= 30 {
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
		qv := url.Values{}
		qv.Set("limit", "40")
		raw, err := a.mdblistGET(ctx, "/lists/top", qv)
		if err != nil {
			return nil, err
		}
		candidateLists, err = decodeListArrayOrWrapper(raw)
		if err != nil {
			return nil, err
		}

	case "curated":
		qv := url.Values{}
		qv.Set("limit", "40")
		raw, err := a.mdblistGET(ctx, "/lists/curated", qv)
		if err != nil {
			return nil, err
		}
		candidateLists, err = decodeListArrayOrWrapper(raw)
		if err != nil {
			return nil, err
		}

	default:
		return nil, fmt.Errorf("unsupported discover mode: %s", mode)
	}

	a.mu.RLock()
	likedIDs := make(map[int]bool)
	for _, cl := range a.state.CachedLists {
		if cl.Category == "liked" {
			likedIDs[cl.ID] = true
		}
	}
	maxPosterFetch := 5
	if a.isSupporterTierLocked() {
		maxPosterFetch = 20
	}
	a.mu.RUnlock()

	results := make([]DiscoverListResult, 0, len(candidateLists))
	for _, l := range candidateLists {
		results = append(results, DiscoverListResult{
			MDBListMeta:  l,
			AlreadyLiked: likedIDs[l.ID],
		})
	}
	a.enrichDiscoverPosters(results, maxPosterFetch)
	return results, nil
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

// UnlikeMDBList unlikes a list on MDBList, removes it from cached liked lists, and disables its rule if unused elsewhere.
func (a *App) UnlikeMDBList(ctx context.Context, listID int) error {
	if _, err := a.mdblistRequest(ctx, http.MethodDelete, fmt.Sprintf("/lists/%d/like", listID), nil); err != nil {
		return err
	}

	a.mu.Lock()
	filtered := make([]MDBListMeta, 0, len(a.state.CachedLists))
	hasNonLikedSameID := false
	for _, cl := range a.state.CachedLists {
		if cl.Category == "liked" && cl.ID == listID {
			continue
		}
		if cl.Category != "liked" && cl.ID == listID {
			hasNonLikedSameID = true
		}
		filtered = append(filtered, cl)
	}
	a.state.CachedLists = filtered
	if !hasNonLikedSameID {
		if r, exists := a.state.Rules[listID]; exists && r != nil {
			r.Enabled = false
		}
	}
	saveErr := a.saveStateLocked()
	a.mu.Unlock()

	a.writeLog("INFO", "REFRESH", fmt.Sprintf("Unliked MDBList #%d", listID), "")
	return saveErr
}
