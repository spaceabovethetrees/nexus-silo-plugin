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
	tmdbTextlessMaxCache     = 2000
	tmdbBackdropMinCount     = 30
	tmdbBackdropMaxCount     = 50
	tmdbTextlessWorkers      = 8
	tmdbRequestTimeout       = 6 * time.Second
)

type tmdbTextlessEntry struct {
	URL      string
	CachedAt time.Time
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
		ID           int     `json:"id"`
		Title        string  `json:"title"`
		Name         string  `json:"name"`
		BackdropPath string  `json:"backdrop_path"`
		ReleaseDate  string  `json:"release_date"`
		FirstAirDate string  `json:"first_air_date"`
		VoteAverage  float64 `json:"vote_average"`
		VoteCount    int     `json:"vote_count"`
		Adult        bool    `json:"adult"`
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
				if p.Width > 0 && p.Height > 0 && p.Width > p.Height {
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
		if len(a.tmdbTextlessCache) >= tmdbTextlessMaxCache {
			for k := range a.tmdbTextlessCache {
				delete(a.tmdbTextlessCache, k)
				break
			}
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
