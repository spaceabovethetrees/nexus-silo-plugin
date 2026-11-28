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

	reqURL := fmt.Sprintf("%s%s?%s", mdblistBase, endpoint, query.Encode())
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

func decodeListArrayOrWrapper(raw []byte) ([]MDBListMeta, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var wrapper struct {
		Lists []MDBListMeta `json:"lists"`
	}
	if err := json.Unmarshal(raw, &wrapper); err == nil && wrapper.Lists != nil {
		return wrapper.Lists, nil
	}
	var direct []MDBListMeta
	if err := json.Unmarshal(raw, &direct); err == nil {
		return direct, nil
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

func (a *App) backfillPreviewPosters(ctx context.Context, lists []MDBListMeta, maxLists int) {
	var targetIdx []int
	for i := range lists {
		if lists[i].Category == "watchlist" || lists[i].ID == WatchlistListID {
			continue
		}
		if len(lists[i].PreviewPosters) < 5 && (lists[i].Items == 0 || len(lists[i].PreviewPosters) < lists[i].Items) {
			targetIdx = append(targetIdx, i)
			if len(targetIdx) >= maxLists {
				break
			}
		}
	}
	if len(targetIdx) == 0 {
		return
	}

	jobs := make(chan int, len(targetIdx))
	for _, idx := range targetIdx {
		jobs <- idx
	}
	close(jobs)

	var wg sync.WaitGroup
	workers := 4
	if len(targetIdx) < workers {
		workers = len(targetIdx)
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				posters, _, err := a.fetchListPreviewPosters(ctx, lists[idx].ID, lists[idx].Category, 5)
				if err == nil && len(posters) > 0 {
					lists[idx].PreviewPosters = posters
				}
			}
		}()
	}
	wg.Wait()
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

	a.backfillPreviewPosters(ctx, allLists, 12)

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

// DiscoverMDBList queries MDBList search, user, top, or curated lists and annotates liked status.
func (a *App) DiscoverMDBList(ctx context.Context, mode, query string) ([]DiscoverListResult, error) {
	var endpoint string
	q := url.Values{}

	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "search":
		if strings.TrimSpace(query) == "" {
			return []DiscoverListResult{}, nil
		}
		endpoint = "/lists/search"
		q.Set("query", strings.TrimSpace(query))
		q.Set("limit", "20")
	case "user":
		if strings.TrimSpace(query) == "" {
			return []DiscoverListResult{}, nil
		}
		endpoint = "/lists/user/" + url.PathEscape(strings.TrimSpace(query))
	case "top":
		endpoint = "/lists/top"
		q.Set("limit", "20")
	case "curated":
		endpoint = "/lists/curated"
		q.Set("limit", "20")
	default:
		return nil, fmt.Errorf("unsupported discover mode: %s", mode)
	}

	raw, err := a.mdblistGET(ctx, endpoint, q)
	if err != nil {
		return nil, err
	}
	lists, err := decodeListArrayOrWrapper(raw)
	if err != nil {
		return nil, err
	}

	a.mu.RLock()
	likedIDs := make(map[int]bool)
	for _, cl := range a.state.CachedLists {
		if cl.Category == "liked" {
			likedIDs[cl.ID] = true
		}
	}
	a.mu.RUnlock()

	results := make([]DiscoverListResult, 0, len(lists))
	for _, l := range lists {
		results = append(results, DiscoverListResult{
			MDBListMeta:  l,
			AlreadyLiked: likedIDs[l.ID],
		})
	}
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
