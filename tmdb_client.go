package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultTMDBBaseURL       = "https://api.themoviedb.org/3"
	defaultTMDBImgBaseURL    = "https://image.tmdb.org/t/p"
	tmdbTextlessTTL          = 24 * time.Hour
	tmdbTextlessMaxCache     = 500
	tmdbGenreCacheTTL        = 24 * time.Hour
	tmdbTitlePostersTTL      = 24 * time.Hour
	tmdbTitlePostersMaxCache = 500
	tmdbTVAirTTL             = 6 * time.Hour
	tmdbTVAirMaxCache        = 2000
	tmdbBackdropMinCount     = 30
	tmdbBackdropMaxCount     = 50
	tmdbTextlessWorkers      = 8
	tmdbRequestTimeout       = 6 * time.Second
)

type tmdbTextlessEntry struct {
	URL      string
	CachedAt time.Time
}

type tmdbTVAirEntry struct {
	LastAirDate string
	NextAirDate string
	CachedAt    time.Time
}

type tmdbGenreCacheEntry struct {
	URLs     []string  `json:"urls"`
	CachedAt time.Time `json:"cached_at"`
}

type tmdbTitlePostersEntry struct {
	URLs     []string
	CachedAt time.Time
}

type tmdbGenreDef struct {
	Slug    string
	Name    string
	MovieID int
	TVID    int
}

var tmdbGenreCatalog = []tmdbGenreDef{
	{Slug: "action", Name: "Action", MovieID: 28, TVID: 10759},
	{Slug: "adventure", Name: "Adventure", MovieID: 12, TVID: 10759},
	{Slug: "animation", Name: "Animation", MovieID: 16, TVID: 16},
	{Slug: "comedy", Name: "Comedy", MovieID: 35, TVID: 35},
	{Slug: "crime", Name: "Crime", MovieID: 80, TVID: 80},
	{Slug: "documentary", Name: "Documentary", MovieID: 99, TVID: 99},
	{Slug: "drama", Name: "Drama", MovieID: 18, TVID: 18},
	{Slug: "family", Name: "Family", MovieID: 10751, TVID: 10751},
	{Slug: "fantasy", Name: "Fantasy", MovieID: 14, TVID: 10765},
	{Slug: "history", Name: "History", MovieID: 36, TVID: 36},
	{Slug: "horror", Name: "Horror", MovieID: 27, TVID: 9648},
	{Slug: "music", Name: "Music", MovieID: 10402, TVID: 10402},
	{Slug: "mystery", Name: "Mystery", MovieID: 9648, TVID: 9648},
	{Slug: "romance", Name: "Romance", MovieID: 10749, TVID: 10749},
	{Slug: "science_fiction", Name: "Science Fiction", MovieID: 878, TVID: 10765},
	{Slug: "thriller", Name: "Thriller", MovieID: 53, TVID: 9648},
	{Slug: "tv_movie", Name: "TV Movie", MovieID: 10770, TVID: 0},
	{Slug: "war", Name: "War", MovieID: 10752, TVID: 10768},
	{Slug: "western", Name: "Western", MovieID: 37, TVID: 37},
}

func findTMDBGenre(raw string) (tmdbGenreDef, bool) {
	key := strings.ToLower(strings.TrimSpace(raw))
	key = strings.TrimPrefix(key, "genre:")
	key = strings.ReplaceAll(key, "-", "_")
	for _, g := range tmdbGenreCatalog {
		if g.Slug == key {
			return g, true
		}
	}
	return tmdbGenreDef{}, false
}

func normalizeTMDBMediaType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tv", "show", "shows", "series":
		return "tv"
	default:
		return "movie"
	}
}

type tmdbImagesResp struct {
	ID      int `json:"id"`
	Posters []struct {
		AspectRatio float64 `json:"aspect_ratio"`
		Height      int     `json:"height"`
		Iso639_1    *string `json:"iso_639_1"`
		FilePath    string  `json:"file_path"`
		VoteAverage float64 `json:"vote_average"`
		VoteCount   int     `json:"vote_count"`
		Width       int     `json:"width"`
	} `json:"posters"`
}

type tmdbListPageResp struct {
	Page         int `json:"page"`
	TotalPages   int `json:"total_pages"`
	TotalResults int `json:"total_results"`
	Results      []struct {
		ID            int     `json:"id"`
		Title         string  `json:"title"`
		OriginalTitle string  `json:"original_title"`
		Name          string  `json:"name"`
		OriginalName  string  `json:"original_name"`
		BackdropPath  string  `json:"backdrop_path"`
		PosterPath    string  `json:"poster_path"`
		ReleaseDate   string  `json:"release_date"`
		FirstAirDate  string  `json:"first_air_date"`
		VoteAverage   float64 `json:"vote_average"`
		VoteCount     int     `json:"vote_count"`
		Adult         bool    `json:"adult"`
	} `json:"results"`
}

// normalizeTMDBBackdropSettings clamps and applies defaults to TMDB GUI backdrop controls.
func normalizeTMDBBackdropSettings(s TMDBBackdropSettings) TMDBBackdropSettings {
	out := s
	if out.SlideIntervalSec <= 0 {
		out.SlideIntervalSec = 15
	} else if out.SlideIntervalSec < 5 {
		out.SlideIntervalSec = 5
	} else if out.SlideIntervalSec > 30 {
		out.SlideIntervalSec = 30
	}

	if out.FadeDurationSec <= 0 {
		out.FadeDurationSec = 5
	} else if out.FadeDurationSec < 1 {
		out.FadeDurationSec = 1
	} else if out.FadeDurationSec > 10 {
		out.FadeDurationSec = 10
	}

	switch strings.ToLower(strings.TrimSpace(out.KenBurnsMode)) {
	case "zoom_in":
		out.KenBurnsMode = "zoom_in"
	case "off":
		out.KenBurnsMode = "off"
	default:
		out.KenBurnsMode = "zoom_out"
	}
	return out
}

func (a *App) tmdbBase() string {
	if strings.TrimSpace(a.tmdbBaseURL) != "" {
		return strings.TrimRight(a.tmdbBaseURL, "/")
	}
	return defaultTMDBBaseURL
}

func (a *App) tmdbImageBase() string {
	if strings.TrimSpace(a.tmdbImgBase) != "" {
		return strings.TrimRight(a.tmdbImgBase, "/")
	}
	return defaultTMDBImgBaseURL
}

func (a *App) tmdbAPIKey() string {
	if !a.isTMDBValid() {
		return ""
	}
	a.mu.RLock()
	k := strings.TrimSpace(a.state.TMDBAPIKey)
	a.mu.RUnlock()
	return k
}

// tmdbGET executes a TMDB v3 GET request authenticated strictly via the ?api_key= query parameter.
func (a *App) tmdbGET(ctx context.Context, endpointPath string, query url.Values) ([]byte, error) {
	apiKey := a.tmdbAPIKey()
	if apiKey == "" {
		return nil, fmt.Errorf("TMDB API key is not configured")
	}

	q := url.Values{}
	for k, vals := range query {
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	q.Set("api_key", apiKey)

	target := a.tmdbBase() + "/" + strings.TrimLeft(endpointPath, "/") + "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("tmdb request build failed")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "nexus-silo-plugin/"+pluginVersion)

	resp, err := a.httpCli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tmdb request %s failed: %s", endpointPath, maskSecrets(err.Error()))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("tmdb read %s failed: %w", endpointPath, err)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("TMDB %s -> HTTP %d", endpointPath, resp.StatusCode)
	}
	return body, nil
}

func parseYearPrefix(dateStr string) int {
	s := strings.TrimSpace(dateStr)
	if len(s) < 4 {
		return 0
	}
	y, err := strconv.Atoi(s[:4])
	if err != nil || y < 1880 || y > 2100 {
		return 0
	}
	return y
}

// fetchTMDBTopAndPopularBackdrops pulls curated widescreen backdrops from TMDB's 4 top endpoints
// (/movie/top_rated, /tv/top_rated, /movie/popular, /tv/popular) using v3 ?api_key= authentication.
func (a *App) fetchTMDBTopAndPopularBackdrops(ctx context.Context, forceShuffle bool) ([]HeroBackdrop, error) {
	if a.tmdbAPIKey() == "" {
		return nil, fmt.Errorf("TMDB API key is not configured")
	}

	type endpointDef struct {
		path      string
		mediaType string
	}
	endpoints := []endpointDef{
		{path: "/movie/top_rated", mediaType: "movie"},
		{path: "/tv/top_rated", mediaType: "show"},
		{path: "/movie/popular", mediaType: "movie"},
		{path: "/tv/popular", mediaType: "show"},
	}

	pages := []int{1}
	if forceShuffle {
		p := 1 + cryptoRandIntn(3)
		pages = []int{p}
		if p != 1 {
			pages = append(pages, 1)
		}
	} else {
		pages = []int{1, 2}
	}

	type scoredBackdrop struct {
		hero   HeroBackdrop
		score  float64
		source int
	}

	imgBase := a.tmdbImageBase()
	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		buckets = make([][]scoredBackdrop, len(endpoints))
		lastErr error
	)

	for idx, ep := range endpoints {
		wg.Add(1)
		go func(i int, def endpointDef) {
			defer wg.Done()
			var local []scoredBackdrop
			for _, pg := range pages {
				if len(local) >= 20 {
					break
				}
				q := url.Values{}
				q.Set("language", "en-US")
				q.Set("page", strconv.Itoa(pg))
				reqCtx, cancel := context.WithTimeout(ctx, tmdbRequestTimeout)
				raw, err := a.tmdbGET(reqCtx, def.path, q)
				cancel()
				if err != nil {
					mu.Lock()
					lastErr = err
					mu.Unlock()
					continue
				}
				var parsed tmdbListPageResp
				if err := json.Unmarshal(raw, &parsed); err != nil {
					continue
				}
				for _, item := range parsed.Results {
					bp := strings.TrimSpace(item.BackdropPath)
					if bp == "" || item.Adult {
						continue
					}
					title := strings.TrimSpace(item.Title)
					if title == "" {
						title = strings.TrimSpace(item.Name)
					}
					if title == "" {
						continue
					}
					year := parseYearPrefix(item.ReleaseDate)
					if year == 0 {
						year = parseYearPrefix(item.FirstAirDate)
					}
					score := item.VoteAverage + math.Log10(float64(item.VoteCount+1))*0.8
					local = append(local, scoredBackdrop{
						hero: HeroBackdrop{
							Title:       title,
							Year:        year,
							MediaType:   def.mediaType,
							BackdropURL: imgBase + "/w1280" + bp,
						},
						score:  score,
						source: i,
					})
				}
			}
			buckets[i] = local
		}(idx, ep)
	}
	wg.Wait()

	for i := range buckets {
		sort.SliceStable(buckets[i], func(aIdx, bIdx int) bool {
			return buckets[i][aIdx].score > buckets[i][bIdx].score
		})
	}

	seenPath := make(map[string]bool)
	out := make([]HeroBackdrop, 0, tmdbBackdropMaxCount)
	// Interleave round-robin across all 4 top/popular endpoints so movies & shows stay balanced.
	maxBucket := 0
	for _, b := range buckets {
		if len(b) > maxBucket {
			maxBucket = len(b)
		}
	}
	for pos := 0; pos < maxBucket && len(out) < tmdbBackdropMaxCount; pos++ {
		for sIdx := range buckets {
			if pos >= len(buckets[sIdx]) {
				continue
			}
			cand := buckets[sIdx][pos].hero
			if seenPath[cand.BackdropURL] {
				continue
			}
			seenPath[cand.BackdropURL] = true
			out = append(out, cand)
			if len(out) >= tmdbBackdropMaxCount {
				break
			}
		}
	}

	if len(out) == 0 {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("no backdrops returned from TMDB")
	}

	if forceShuffle && len(out) > 1 {
		rand.Shuffle(len(out), func(i, j int) {
			out[i], out[j] = out[j], out[i]
		})
	}
	return out, nil
}

func entryTMDBKey(entry mdblistEntry) (tmdbType string, tmdbID int) {
	tmdbID = entry.IDs.TMDB
	if tmdbID <= 0 {
		tmdbID = entry.TMDBID
	}
	if tmdbID <= 0 {
		tmdbID = entry.ID
	}
	switch strings.ToLower(strings.TrimSpace(entry.MediaType)) {
	case "series", "show", "shows", "tv":
		tmdbType = "tv"
	default:
		tmdbType = "movie"
	}
	return tmdbType, tmdbID
}

// resolveTMDBTextlessPosterURL fetches and caches official textless posters (iso_639_1 == null) from TMDB v3.
func (a *App) resolveTMDBTextlessPosterURL(ctx context.Context, mediaType string, tmdbID int) string {
	if tmdbID <= 0 || a.tmdbAPIKey() == "" {
		return ""
	}
	tmdbType := "movie"
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "series", "show", "shows", "tv":
		tmdbType = "tv"
	}
	cacheKey := tmdbType + ":" + strconv.Itoa(tmdbID)

	a.tmdbTextlessMu.RLock()
	if a.tmdbTextlessCache != nil {
		if ent, ok := a.tmdbTextlessCache[cacheKey]; ok && time.Since(ent.CachedAt) < tmdbTextlessTTL {
			a.tmdbTextlessMu.RUnlock()
			return ent.URL
		}
	}
	a.tmdbTextlessMu.RUnlock()

	q := url.Values{}
	q.Set("include_image_language", "null")
	reqCtx, cancel := context.WithTimeout(ctx, tmdbRequestTimeout)
	raw, err := a.tmdbGET(reqCtx, fmt.Sprintf("/%s/%d/images", tmdbType, tmdbID), q)
	cancel()

	resolved := ""
	if err == nil {
		var imgs tmdbImagesResp
		if json.Unmarshal(raw, &imgs) == nil {
			type candidatePoster struct {
				filePath string
				score    float64
				width    int
			}
			var candidates []candidatePoster
			for _, p := range imgs.Posters {
				if strings.TrimSpace(p.FilePath) == "" {
					continue
				}
				if p.Iso639_1 != nil && strings.TrimSpace(*p.Iso639_1) != "" {
					continue
				}
				if p.Width > 0 && p.Height > 0 && p.Height <= p.Width {
					continue
				}
				score := p.VoteAverage + math.Log10(float64(p.VoteCount+1))*0.9
				if p.Width >= 500 {
					score += 0.5
				}
				candidates = append(candidates, candidatePoster{
					filePath: strings.TrimSpace(p.FilePath),
					score:    score,
					width:    p.Width,
				})
			}
			if len(candidates) > 0 {
				sort.SliceStable(candidates, func(i, j int) bool {
					if candidates[i].score != candidates[j].score {
						return candidates[i].score > candidates[j].score
					}
					return candidates[i].width > candidates[j].width
				})
				resolved = a.tmdbImageBase() + "/w780" + candidates[0].filePath
			}
		}
	}

	// Only cache successful lookups or genuine 0-textless responses; don't poison cache on transient network/auth cancel if context cancelled.
	if err == nil || ctx.Err() == nil {
		a.tmdbTextlessMu.Lock()
		if a.tmdbTextlessCache == nil {
			a.tmdbTextlessCache = make(map[string]tmdbTextlessEntry)
		}
		if _, exists := a.tmdbTextlessCache[cacheKey]; !exists {
			for len(a.tmdbTextlessCache) >= tmdbTextlessMaxCache && len(a.tmdbTextlessOrder) > 0 {
				oldest := a.tmdbTextlessOrder[0]
				a.tmdbTextlessOrder = a.tmdbTextlessOrder[1:]
				delete(a.tmdbTextlessCache, oldest)
			}
			for len(a.tmdbTextlessCache) >= tmdbTextlessMaxCache {
				for k := range a.tmdbTextlessCache {
					delete(a.tmdbTextlessCache, k)
					break
				}
			}
			a.tmdbTextlessOrder = append(a.tmdbTextlessOrder, cacheKey)
		}
		a.tmdbTextlessCache[cacheKey] = tmdbTextlessEntry{
			URL:      resolved,
			CachedAt: time.Now(),
		}
		a.tmdbTextlessMu.Unlock()
	}

	return resolved
}

// resolveBatchTMDBTextlessPosters concurrently resolves textless poster URLs for up to maxEntries MDBList items.
func (a *App) resolveBatchTMDBTextlessPosters(ctx context.Context, entries []mdblistEntry, maxEntries int) map[string]string {
	out := make(map[string]string)
	if a.tmdbAPIKey() == "" || len(entries) == 0 || maxEntries <= 0 {
		return out
	}

	type workItem struct {
		key       string
		mediaType string
		tmdbID    int
	}

	seen := make(map[string]bool)
	var queue []workItem
	for _, entry := range entries {
		mt, tid := entryTMDBKey(entry)
		if tid <= 0 {
			continue
		}
		k := mt + ":" + strconv.Itoa(tid)
		if seen[k] {
			continue
		}
		seen[k] = true
		queue = append(queue, workItem{key: k, mediaType: mt, tmdbID: tid})
		if len(queue) >= maxEntries {
			break
		}
	}
	if len(queue) == 0 {
		return out
	}

	jobs := make(chan workItem, len(queue))
	for _, it := range queue {
		jobs <- it
	}
	close(jobs)

	workers := tmdbTextlessWorkers
	if len(queue) < workers {
		workers = len(queue)
	}

	var (
		wg sync.WaitGroup
		mu sync.Mutex
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range jobs {
				u := a.resolveTMDBTextlessPosterURL(ctx, item.mediaType, item.tmdbID)
				if u != "" {
					mu.Lock()
					out[item.key] = u
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	return out
}

func (a *App) tmdbGenreCacheFilePath() string {
	if strings.TrimSpace(a.statePath) == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(a.statePath), "tmdb_genre_cache.json")
}

func (a *App) ensureTMDBGenreCacheLoadedLocked() {
	if a.tmdbGenreLoaded {
		return
	}
	a.tmdbGenreLoaded = true
	if a.tmdbGenreCache == nil {
		a.tmdbGenreCache = make(map[string]tmdbGenreCacheEntry)
	}
	fp := a.tmdbGenreCacheFilePath()
	if fp == "" {
		return
	}
	raw, err := os.ReadFile(fp)
	if err != nil {
		return
	}
	var loaded map[string]tmdbGenreCacheEntry
	if json.Unmarshal(raw, &loaded) == nil {
		for k, v := range loaded {
			if len(v.URLs) > 0 && time.Since(v.CachedAt) < tmdbGenreCacheTTL {
				a.tmdbGenreCache[k] = v
			}
		}
	}
}

func (a *App) saveTMDBGenreCacheLocked() {
	fp := a.tmdbGenreCacheFilePath()
	if fp == "" {
		return
	}
	for k, v := range a.tmdbGenreCache {
		if time.Since(v.CachedAt) >= tmdbGenreCacheTTL || len(v.URLs) == 0 {
			delete(a.tmdbGenreCache, k)
		}
	}
	raw, err := json.Marshal(a.tmdbGenreCache)
	if err != nil {
		return
	}
	_ = os.WriteFile(fp, raw, 0o600)
}

func shuffleStringSlice(items []string) {
	for i := len(items) - 1; i > 0; i-- {
		j := cryptoRandIntn(i + 1)
		items[i], items[j] = items[j], items[i]
	}
}

// fetchTMDBCuratedEntriesForMaster pulls curated popular/top movie & TV entries from TMDB for Master Settings textless cover discovery.
func (a *App) fetchTMDBCuratedEntriesForMaster(ctx context.Context, shuffle bool) []mdblistEntry {
	if a.tmdbAPIKey() == "" {
		return nil
	}
	type epDef struct {
		path      string
		mediaType string
	}
	eps := []epDef{
		{path: "/movie/popular", mediaType: "movie"},
		{path: "/tv/popular", mediaType: "series"},
		{path: "/movie/top_rated", mediaType: "movie"},
		{path: "/tv/top_rated", mediaType: "series"},
	}
	page := 1
	if shuffle {
		page = 1 + cryptoRandIntn(3)
	}

	var (
		wg      sync.WaitGroup
		buckets = make([][]mdblistEntry, len(eps))
	)
	for i, ep := range eps {
		wg.Add(1)
		go func(idx int, def epDef) {
			defer wg.Done()
			q := url.Values{}
			q.Set("language", "en-US")
			q.Set("page", strconv.Itoa(page))
			reqCtx, cancel := context.WithTimeout(ctx, tmdbRequestTimeout)
			raw, err := a.tmdbGET(reqCtx, def.path, q)
			cancel()
			if err != nil {
				return
			}
			var parsed tmdbListPageResp
			if json.Unmarshal(raw, &parsed) != nil {
				return
			}
			local := make([]mdblistEntry, 0, len(parsed.Results))
			for _, r := range parsed.Results {
				if r.ID <= 0 || r.Adult {
					continue
				}
				var e mdblistEntry
				e.ID = r.ID
				e.TMDBID = r.ID
				e.IDs.TMDB = r.ID
				e.MediaType = def.mediaType
				local = append(local, e)
			}
			buckets[idx] = local
		}(i, ep)
	}
	wg.Wait()

	var merged []mdblistEntry
	maxLen := 0
	for _, b := range buckets {
		if len(b) > maxLen {
			maxLen = len(b)
		}
	}
	for pos := 0; pos < maxLen; pos++ {
		for _, b := range buckets {
			if pos < len(b) {
				merged = append(merged, b[pos])
			}
		}
	}
	return merged
}

func (a *App) fetchTMDBDiscoverGenreEntries(ctx context.Context, def tmdbGenreDef, page int) []mdblistEntry {
	type querySpec struct {
		path      string
		genreID   int
		mediaType string
	}
	var specs []querySpec
	if def.MovieID > 0 {
		specs = append(specs, querySpec{path: "/discover/movie", genreID: def.MovieID, mediaType: "movie"})
	}
	if def.TVID > 0 {
		specs = append(specs, querySpec{path: "/discover/tv", genreID: def.TVID, mediaType: "series"})
	}
	if len(specs) == 0 {
		return nil
	}

	var (
		wg      sync.WaitGroup
		buckets = make([][]mdblistEntry, len(specs))
	)
	for idx, sp := range specs {
		wg.Add(1)
		go func(i int, qs querySpec) {
			defer wg.Done()
			q := url.Values{}
			q.Set("with_genres", strconv.Itoa(qs.genreID))
			q.Set("sort_by", "popularity.desc")
			q.Set("include_adult", "false")
			q.Set("language", "en-US")
			q.Set("page", strconv.Itoa(page))
			reqCtx, cancel := context.WithTimeout(ctx, tmdbRequestTimeout)
			raw, err := a.tmdbGET(reqCtx, qs.path, q)
			cancel()
			if err != nil {
				return
			}
			var parsed tmdbListPageResp
			if json.Unmarshal(raw, &parsed) != nil {
				return
			}
			local := make([]mdblistEntry, 0, len(parsed.Results))
			for _, item := range parsed.Results {
				if item.ID <= 0 || item.Adult {
					continue
				}
				var e mdblistEntry
				e.ID = item.ID
				e.TMDBID = item.ID
				e.IDs.TMDB = item.ID
				e.MediaType = qs.mediaType
				local = append(local, e)
			}
			buckets[i] = local
		}(idx, sp)
	}
	wg.Wait()

	var out []mdblistEntry
	maxLen := 0
	for _, b := range buckets {
		if len(b) > maxLen {
			maxLen = len(b)
		}
	}
	for pos := 0; pos < maxLen; pos++ {
		for _, b := range buckets {
			if pos < len(b) {
				out = append(out, b[pos])
			}
		}
	}
	return out
}

// collectTMDBGenreTextlessArtworkURLs returns 100% textless (iso_639_1 == null) portrait covers for an official TMDb genre.
func (a *App) collectTMDBGenreTextlessArtworkURLs(ctx context.Context, rawGenre string, shuffle bool) ([]string, error) {
	if a.tmdbAPIKey() == "" {
		return nil, fmt.Errorf("TMDB API key is not configured")
	}
	def, ok := findTMDBGenre(rawGenre)
	if !ok {
		return nil, fmt.Errorf("unknown TMDb genre %q", rawGenre)
	}

	page := 1
	if shuffle {
		page = 1 + cryptoRandIntn(5)
	}
	cacheKey := def.Slug + ":p" + strconv.Itoa(page)

	a.tmdbGenreMu.Lock()
	a.ensureTMDBGenreCacheLoadedLocked()
	if ent, hit := a.tmdbGenreCache[cacheKey]; hit && len(ent.URLs) > 0 && time.Since(ent.CachedAt) < tmdbGenreCacheTTL {
		out := append([]string(nil), ent.URLs...)
		a.tmdbGenreMu.Unlock()
		if shuffle && len(out) > 1 {
			shuffleStringSlice(out)
		}
		return out, nil
	}
	a.tmdbGenreMu.Unlock()

	var urls []string
	seen := make(map[string]bool)
	addFromEntries := func(entries []mdblistEntry) {
		if len(entries) == 0 {
			return
		}
		resolved := a.resolveBatchTMDBTextlessPosters(ctx, entries, len(entries))
		for _, e := range entries {
			mt, tid := entryTMDBKey(e)
			if tid <= 0 {
				continue
			}
			u := resolved[mt+":"+strconv.Itoa(tid)]
			if u != "" && !seen[u] {
				seen[u] = true
				urls = append(urls, u)
			}
		}
	}

	entries := a.fetchTMDBDiscoverGenreEntries(ctx, def, page)
	addFromEntries(entries)

	if len(urls) < 18 {
		nextPage := page + 1
		if page > 1 {
			nextPage = 1
		}
		extra := a.fetchTMDBDiscoverGenreEntries(ctx, def, nextPage)
		addFromEntries(extra)
	}

	if len(urls) > 0 {
		a.tmdbGenreMu.Lock()
		a.ensureTMDBGenreCacheLoadedLocked()
		a.tmdbGenreCache[cacheKey] = tmdbGenreCacheEntry{
			URLs:     append([]string(nil), urls...),
			CachedAt: time.Now(),
		}
		a.saveTMDBGenreCacheLocked()
		a.tmdbGenreMu.Unlock()
	}

	out := append([]string(nil), urls...)
	if shuffle && len(out) > 1 {
		shuffleStringSlice(out)
	}
	return out, nil
}

// SearchTMDBTitles performs a fuzzy movie/TV search via TMDB v3 and returns up to 10 matches.
func (a *App) SearchTMDBTitles(ctx context.Context, mediaType, query string) ([]TMDBSearchResult, error) {
	if a.tmdbAPIKey() == "" {
		return nil, fmt.Errorf("TMDB API key is not configured")
	}
	qStr := strings.TrimSpace(query)
	if qStr == "" {
		return []TMDBSearchResult{}, nil
	}
	mt := normalizeTMDBMediaType(mediaType)
	q := url.Values{}
	q.Set("query", qStr)
	q.Set("include_adult", "false")
	q.Set("language", "en-US")
	q.Set("page", "1")

	reqCtx, cancel := context.WithTimeout(ctx, tmdbRequestTimeout)
	raw, err := a.tmdbGET(reqCtx, "/search/"+mt, q)
	cancel()
	if err != nil {
		return nil, err
	}

	var parsed tmdbListPageResp
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("decode tmdb search response: %w", err)
	}

	imgBase := a.tmdbImageBase()
	out := make([]TMDBSearchResult, 0, 10)
	for _, item := range parsed.Results {
		if item.ID <= 0 || item.Adult {
			continue
		}
		var title string
		var year int
		if mt == "tv" {
			title = strings.TrimSpace(item.Name)
			if title == "" {
				title = strings.TrimSpace(item.OriginalName)
			}
			year = parseYearPrefix(item.FirstAirDate)
		} else {
			title = strings.TrimSpace(item.Title)
			if title == "" {
				title = strings.TrimSpace(item.OriginalTitle)
			}
			year = parseYearPrefix(item.ReleaseDate)
		}
		if title == "" {
			continue
		}
		posterURL := ""
		if pp := strings.TrimSpace(item.PosterPath); pp != "" {
			posterURL = imgBase + "/w185" + pp
		}
		out = append(out, TMDBSearchResult{
			ID:        item.ID,
			Type:      mt,
			Title:     title,
			Year:      year,
			PosterURL: posterURL,
		})
		if len(out) >= 10 {
			break
		}
	}
	return out, nil
}

// GetTMDBTitlePosters fetches all portrait posters for a movie/TV title from TMDB,
// ordered with textless (iso_639_1 == null) posters first followed by highest-voted posters.
func (a *App) GetTMDBTitlePosters(ctx context.Context, mediaType string, tmdbID int, shuffle bool) ([]string, error) {
	if a.tmdbAPIKey() == "" {
		return nil, fmt.Errorf("TMDB API key is not configured")
	}
	if tmdbID <= 0 {
		return nil, fmt.Errorf("invalid tmdb_id")
	}
	mt := normalizeTMDBMediaType(mediaType)
	cacheKey := mt + ":" + strconv.Itoa(tmdbID)

	a.tmdbTitlePostersMu.RLock()
	if a.tmdbTitlePostersCache != nil {
		if ent, ok := a.tmdbTitlePostersCache[cacheKey]; ok && time.Since(ent.CachedAt) < tmdbTitlePostersTTL {
			out := append([]string(nil), ent.URLs...)
			a.tmdbTitlePostersMu.RUnlock()
			if shuffle && len(out) > 1 {
				shuffleStringSlice(out)
			}
			return out, nil
		}
	}
	a.tmdbTitlePostersMu.RUnlock()

	reqCtx, cancel := context.WithTimeout(ctx, tmdbRequestTimeout)
	raw, err := a.tmdbGET(reqCtx, fmt.Sprintf("/%s/%d/images", mt, tmdbID), nil)
	cancel()
	if err != nil {
		return nil, err
	}

	var imgs tmdbImagesResp
	if err := json.Unmarshal(raw, &imgs); err != nil {
		return nil, fmt.Errorf("decode tmdb title images: %w", err)
	}

	type candidatePoster struct {
		filePath string
		textless bool
		score    float64
		votes    int
		width    int
	}
	seenPath := make(map[string]bool)
	candidates := make([]candidatePoster, 0, len(imgs.Posters))
	for _, p := range imgs.Posters {
		fp := strings.TrimSpace(p.FilePath)
		if fp == "" || seenPath[fp] {
			continue
		}
		if p.Width > 0 && p.Height > 0 && p.Height <= p.Width {
			continue
		}
		seenPath[fp] = true
		isTextless := p.Iso639_1 == nil || strings.TrimSpace(*p.Iso639_1) == ""
		score := p.VoteAverage + math.Log10(float64(p.VoteCount+1))*0.9
		candidates = append(candidates, candidatePoster{
			filePath: fp,
			textless: isTextless,
			score:    score,
			votes:    p.VoteCount,
			width:    p.Width,
		})
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].textless != candidates[j].textless {
			return candidates[i].textless
		}
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		if candidates[i].votes != candidates[j].votes {
			return candidates[i].votes > candidates[j].votes
		}
		return candidates[i].width > candidates[j].width
	})

	imgBase := a.tmdbImageBase()
	urls := make([]string, 0, len(candidates))
	for _, c := range candidates {
		urls = append(urls, imgBase+"/w780"+c.filePath)
	}

	a.tmdbTitlePostersMu.Lock()
	if a.tmdbTitlePostersCache == nil {
		a.tmdbTitlePostersCache = make(map[string]tmdbTitlePostersEntry)
	}
	if _, exists := a.tmdbTitlePostersCache[cacheKey]; !exists {
		for len(a.tmdbTitlePostersCache) >= tmdbTitlePostersMaxCache && len(a.tmdbTitlePostersOrder) > 0 {
			oldest := a.tmdbTitlePostersOrder[0]
			a.tmdbTitlePostersOrder = a.tmdbTitlePostersOrder[1:]
			delete(a.tmdbTitlePostersCache, oldest)
		}
		for len(a.tmdbTitlePostersCache) >= tmdbTitlePostersMaxCache {
			for k := range a.tmdbTitlePostersCache {
				delete(a.tmdbTitlePostersCache, k)
				break
			}
		}
		a.tmdbTitlePostersOrder = append(a.tmdbTitlePostersOrder, cacheKey)
	}
	a.tmdbTitlePostersCache[cacheKey] = tmdbTitlePostersEntry{
		URLs:     append([]string(nil), urls...),
		CachedAt: time.Now(),
	}
	a.tmdbTitlePostersMu.Unlock()

	out := append([]string(nil), urls...)
	if shuffle && len(out) > 1 {
		shuffleStringSlice(out)
	}
	return out, nil
}

// resolveTMDBTVAirDates fetches and caches last_air_date and next_episode_to_air.air_date for a TV show via TMDB v3.
func (a *App) resolveTMDBTVAirDates(ctx context.Context, tmdbID int) (lastAirDate string, nextAirDate string) {
	if tmdbID <= 0 || a.tmdbAPIKey() == "" {
		return "", ""
	}

	a.tmdbTVAirMu.RLock()
	if a.tmdbTVAirCache != nil {
		if ent, ok := a.tmdbTVAirCache[tmdbID]; ok && time.Since(ent.CachedAt) < tmdbTVAirTTL {
			a.tmdbTVAirMu.RUnlock()
			return ent.LastAirDate, ent.NextAirDate
		}
	}
	a.tmdbTVAirMu.RUnlock()

	reqCtx, cancel := context.WithTimeout(ctx, tmdbRequestTimeout)
	raw, err := a.tmdbGET(reqCtx, fmt.Sprintf("/tv/%d", tmdbID), nil)
	cancel()

	if err == nil {
		var details struct {
			LastAirDate      string `json:"last_air_date"`
			NextEpisodeToAir *struct {
				AirDate string `json:"air_date"`
			} `json:"next_episode_to_air"`
		}
		if json.Unmarshal(raw, &details) == nil {
			lastAirDate = strings.TrimSpace(details.LastAirDate)
			if details.NextEpisodeToAir != nil {
				nextAirDate = strings.TrimSpace(details.NextEpisodeToAir.AirDate)
			}
		}
	}

	if err == nil || ctx.Err() == nil {
		a.tmdbTVAirMu.Lock()
		if a.tmdbTVAirCache == nil {
			a.tmdbTVAirCache = make(map[int]tmdbTVAirEntry)
		}
		if len(a.tmdbTVAirCache) >= tmdbTVAirMaxCache {
			for k := range a.tmdbTVAirCache {
				delete(a.tmdbTVAirCache, k)
				break
			}
		}
		a.tmdbTVAirCache[tmdbID] = tmdbTVAirEntry{
			LastAirDate: lastAirDate,
			NextAirDate: nextAirDate,
			CachedAt:    time.Now(),
		}
		a.tmdbTVAirMu.Unlock()
	}

	return lastAirDate, nextAirDate
}

// resolveBatchTMDBTVAirDates concurrently resolves TMDB last_air_date and next_episode_to_air.air_date for TV entries.
func (a *App) resolveBatchTMDBTVAirDates(ctx context.Context, entries []mdblistEntry) map[int]tmdbTVAirEntry {
	out := make(map[int]tmdbTVAirEntry)
	if a.tmdbAPIKey() == "" || len(entries) == 0 {
		return out
	}

	seen := make(map[int]bool)
	var queue []int
	for _, entry := range entries {
		mt, tid := entryTMDBKey(entry)
		if mt != "tv" || tid <= 0 || seen[tid] {
			continue
		}
		seen[tid] = true
		queue = append(queue, tid)
	}
	if len(queue) == 0 {
		return out
	}

	jobs := make(chan int, len(queue))
	for _, id := range queue {
		jobs <- id
	}
	close(jobs)

	workers := tmdbTextlessWorkers
	if len(queue) < workers {
		workers = len(queue)
	}

	var (
		wg sync.WaitGroup
		mu sync.Mutex
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for tid := range jobs {
				lastAir, nextAir := a.resolveTMDBTVAirDates(ctx, tid)
				if lastAir != "" || nextAir != "" {
					mu.Lock()
					out[tid] = tmdbTVAirEntry{LastAirDate: lastAir, NextAirDate: nextAir}
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	return out
}
