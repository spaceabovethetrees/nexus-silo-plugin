package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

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

