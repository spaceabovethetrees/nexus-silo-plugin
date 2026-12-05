package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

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

// ForceRefreshHeroBackdrops immediately fetches a fresh backdrop batch (up to 50 from TMDB when valid,
// falling back to MDBList artwork when TMDB is unconfigured/invalid) and updates the 24-hour disk-cached buffer.
func (a *App) ForceRefreshHeroBackdrops(ctx context.Context) ([]HeroBackdrop, error) {
	if a.isTMDBValid() {
		backdrops, err := a.fetchTMDBTopAndPopularBackdrops(ctx, true)
		if err == nil && len(backdrops) > 0 {
			a.persistHeroBackdrops(backdrops)
			a.mu.Lock()
			a.cacheEpoch++
			a.mu.Unlock()
			a.writeLog("INFO", "API", fmt.Sprintf("Refreshed %d TMDB HD widescreen backdrops", len(backdrops)), "")
			return backdrops, nil
		}
		if err != nil {
			a.writeLog("WARN", "API", "Failed refreshing TMDB top-rated/popular backdrops; falling back to MDBList", err.Error())
		}
	}

	backdrops := a.refreshHeroBackdrops(ctx)
	if len(backdrops) == 0 {
		return nil, fmt.Errorf("no backdrops available")
	}
	a.persistHeroBackdrops(backdrops)
	a.mu.Lock()
	a.cacheEpoch++
	a.mu.Unlock()
	a.writeLog("INFO", "API", fmt.Sprintf("Refreshed %d MDBList fallback backdrops", len(backdrops)), "")
	return backdrops, nil
}

func (a *App) refreshHeroBackdrops(ctx context.Context) []HeroBackdrop {
	if a.isTMDBValid() {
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
