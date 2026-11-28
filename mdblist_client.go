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
	"sync"
	"time"
)

func (a *App) mdblistGET(ctx context.Context, endpoint string, query url.Values) ([]byte, error) {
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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "silo-plugin-mdblist-sync/"+pluginVersion)

	resp, err := a.httpCli.Do(req)
	if err != nil {
		a.writeLog("ERROR", "API", "MDBList request failed: "+endpoint, err.Error())
		return nil, err
	}
	defer resp.Body.Close()

	a.updateRateLimitFromHeaders(resp.Header)

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		a.writeLog("ERROR", "API", fmt.Sprintf("MDBList HTTP %d on %s", resp.StatusCode, endpoint), string(body))
		return nil, fmt.Errorf("MDBList HTTP %d: %s", resp.StatusCode, string(body))
	}
	return body, nil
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

// RefreshUserAndLists fetches user quota and own, liked, and external lists from MDBList.
func (a *App) RefreshUserAndLists(ctx context.Context) error {
	a.writeLog("INFO", "REFRESH", "Refreshing user quota and lists from MDBList", "")

	var (
		wg       sync.WaitGroup
		userRaw  []byte
		userErr  error
		ownRaw   []byte
		likedRaw []byte
		extRaw   []byte
	)

	wg.Add(4)
	go func() {
		defer wg.Done()
		userRaw, userErr = a.mdblistGET(ctx, "/user", nil)
	}()
	go func() {
		defer wg.Done()
		ownRaw, _ = a.mdblistGET(ctx, "/lists/user/", nil)
	}()
	go func() {
		defer wg.Done()
		likedRaw, _ = a.mdblistGET(ctx, "/lists/user/liked", nil)
	}()
	go func() {
		defer wg.Done()
		extRaw, _ = a.mdblistGET(ctx, "/external/lists/user", nil)
	}()
	wg.Wait()

	if userErr != nil {
		return userErr
	}

	var userResp struct {
		Username           string `json:"username"`
		Plan               string `json:"plan"`
		APIRequestsCount   int    `json:"api_requests_count"`
		RateLimit          int    `json:"rate_limit"`
		RateLimitRemaining int    `json:"rate_limit_remaining"`
		RateLimitReset     int64  `json:"rate_limit_reset"`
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

	var allLists []MDBListMeta
	seen := make(map[int]bool)

	if len(ownRaw) > 0 {
		var own []MDBListMeta
		if json.Unmarshal(ownRaw, &own) == nil {
			for _, l := range own {
				l.Category = "own"
				if l.UserName == "" {
					l.UserName = userResp.Username
				}
				if !seen[l.ID] {
					seen[l.ID] = true
					allLists = append(allLists, l)
				}
			}
		}
	}

	if len(likedRaw) > 0 {
		var liked []MDBListMeta
		if json.Unmarshal(likedRaw, &liked) == nil {
			for _, l := range liked {
				l.Category = "liked"
				if l.Type == "" {
					l.Type = "liked"
				}
				if !seen[l.ID] {
					seen[l.ID] = true
					allLists = append(allLists, l)
				}
			}
		}
	}

	if len(extRaw) > 0 {
		var ext []MDBListMeta
		if json.Unmarshal(extRaw, &ext) == nil {
			for _, l := range ext {
				l.Category = "external"
				if l.Type == "" {
					l.Type = "external"
				}
				if !seen[l.ID] {
					seen[l.ID] = true
					allLists = append(allLists, l)
				}
			}
		}
	}

	libs, _ := a.FetchSiloLibraries(ctx)
	var defaultLibIDs []string
	for _, lib := range libs {
		if lib.Enabled {
			defaultLibIDs = append(defaultLibIDs, lib.ID)
		}
	}

	a.mu.Lock()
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

func (a *App) fetchMDBListItems(ctx context.Context, listID int, maxItems int) ([]mdblistEntry, error) {
	var collected []mdblistEntry
	offset := 0
	pageSize := 1000

	for {
		q := url.Values{}
		q.Set("offset", strconv.Itoa(offset))
		q.Set("limit", strconv.Itoa(pageSize))

		raw, err := a.mdblistGET(ctx, fmt.Sprintf("/lists/%d/items/", listID), q)
		if err != nil {
			return nil, err
		}

		var page struct {
			Movies     []mdblistEntry `json:"movies"`
			Shows      []mdblistEntry `json:"shows"`
			Pagination struct {
				HasMore bool `json:"has_more"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, err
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
	return collected, nil
}
