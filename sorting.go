package main

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Supported per-list sort_order values.
const (
	SortOrderMDBListDefault = "mdblist_default"
	SortOrderMDBListReverse = "mdblist_reverse"
	SortOrderAddedDesc      = "added_desc"
	SortOrderAddedAsc       = "added_asc"
	SortOrderReleaseDesc    = "release_desc"
	SortOrderReleaseAsc     = "release_asc"
	SortOrderTVLastAirDesc  = "tv_last_air_desc"
	SortOrderTVNextAirAsc   = "tv_next_air_asc"
	SortOrderScoreDesc      = "score_desc"
	SortOrderScoreAsc       = "score_asc"
	SortOrderIMDBDesc       = "imdb_desc"
	SortOrderIMDBAsc        = "imdb_asc"
	SortOrderTMDBDesc       = "tmdb_desc"
	SortOrderTMDBAsc        = "tmdb_asc"
	SortOrderPopularityDesc = "popularity_desc"
	SortOrderRuntimeDesc    = "runtime_desc"
	SortOrderRuntimeAsc     = "runtime_asc"
	SortOrderTitleAsc       = "title_asc"
	SortOrderTitleDesc      = "title_desc"
	SortOrderRandom         = "random"
	SortOrderSiloKeep       = "silo_keep"
)

var validSortOrders = map[string]bool{
	SortOrderMDBListDefault: true,
	SortOrderMDBListReverse: true,
	SortOrderAddedDesc:      true,
	SortOrderAddedAsc:       true,
	SortOrderReleaseDesc:    true,
	SortOrderReleaseAsc:     true,
	SortOrderTVLastAirDesc:  true,
	SortOrderTVNextAirAsc:   true,
	SortOrderScoreDesc:      true,
	SortOrderScoreAsc:       true,
	SortOrderIMDBDesc:       true,
	SortOrderIMDBAsc:        true,
	SortOrderTMDBDesc:       true,
	SortOrderTMDBAsc:        true,
	SortOrderPopularityDesc: true,
	SortOrderRuntimeDesc:    true,
	SortOrderRuntimeAsc:     true,
	SortOrderTitleAsc:       true,
	SortOrderTitleDesc:      true,
	SortOrderRandom:         true,
	SortOrderSiloKeep:       true,
}

// NormalizeSortOrder normalizes raw sort_order strings and defaults invalid/empty values to mdblist_default.
func NormalizeSortOrder(raw string) string {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if validSortOrders[norm] {
		return norm
	}
	return SortOrderMDBListDefault
}

// detectRankDescending inspects raw MDBList item slices to detect whether rank runs descending (static lists) or ascending (dynamic lists).
func detectRankDescending(rawMovies, rawShows, merged []mdblistEntry) bool {
	if len(rawMovies) >= 2 && rawMovies[0].Rank != rawMovies[len(rawMovies)-1].Rank {
		return rawMovies[0].Rank > rawMovies[len(rawMovies)-1].Rank
	}
	if len(rawShows) >= 2 && rawShows[0].Rank != rawShows[len(rawShows)-1].Rank {
		return rawShows[0].Rank > rawShows[len(rawShows)-1].Rank
	}
	if len(merged) >= 2 {
		return merged[0].Rank > merged[len(merged)-1].Rank
	}
	return false
}

func reverseEntries(entries []mdblistEntry) {
	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
		entries[i], entries[j] = entries[j], entries[i]
	}
}

func sortByDetectedRank(entries []mdblistEntry, rankDesc bool) {
	sort.SliceStable(entries, func(i, j int) bool {
		ri, rj := entries[i].Rank, entries[j].Rank
		if ri == rj {
			return false
		}
		if ri <= 0 {
			return false
		}
		if rj <= 0 {
			return true
		}
		if rankDesc {
			return ri > rj
		}
		return ri < rj
	})
}

func parseFlexTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts.UTC(), true
		}
	}
	return time.Time{}, false
}

func dateStrToKey(raw string) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
		y, errY := strconv.Atoi(s[0:4])
		m, errM := strconv.Atoi(s[5:7])
		d, errD := strconv.Atoi(s[8:10])
		if errY == nil && errM == nil && errD == nil && y > 0 {
			return y*10000 + m*100 + d
		}
	}
	if len(s) >= 7 && s[4] == '-' {
		y, errY := strconv.Atoi(s[0:4])
		m, errM := strconv.Atoi(s[5:7])
		if errY == nil && errM == nil && y > 0 {
			return y*10000 + m*100
		}
	}
	if len(s) >= 4 {
		if y, err := strconv.Atoi(s[0:4]); err == nil && y > 0 {
			return y * 10000
		}
	}
	return 0
}

func entryReleaseDateKey(e mdblistEntry) int {
	if k := dateStrToKey(e.ReleaseDate); k > 0 {
		return k
	}
	if e.ReleaseYear > 0 {
		return e.ReleaseYear * 10000
	}
	return 0
}

func entryRatingValue(e mdblistEntry, source string) (float64, bool) {
	for _, r := range e.Ratings {
		if !strings.EqualFold(strings.TrimSpace(r.Source), source) {
			continue
		}
		switch strings.ToLower(source) {
		case "mdblist":
			if r.Score != nil && *r.Score >= 0 {
				return *r.Score, true
			}
			if r.Value != nil && *r.Value >= 0 {
				return *r.Value, true
			}
		case "imdb":
			if r.Value != nil && *r.Value >= 0 {
				return *r.Value, true
			}
			if r.Score != nil && *r.Score >= 0 {
				return *r.Score / 10.0, true
			}
		default:
			if r.Value != nil && *r.Value >= 0 {
				return *r.Value, true
			}
			if r.Score != nil && *r.Score >= 0 {
				return *r.Score, true
			}
		}
	}
	return 0, false
}

func entryPopularityVotes(e mdblistEntry) int64 {
	var best int64
	for _, r := range e.Ratings {
		src := strings.ToLower(strings.TrimSpace(r.Source))
		if src != "imdb" && src != "tmdb" {
			continue
		}
		if r.Votes != nil && *r.Votes > best {
			best = *r.Votes
		}
	}
	if best > 0 {
		return best
	}
	for _, r := range e.Ratings {
		if r.Votes != nil && *r.Votes > best {
			best = *r.Votes
		}
	}
	return best
}

// SortMDBListEntries sorts merged MDBList items in place according to sortOrder.
func (a *App) SortMDBListEntries(ctx context.Context, entries []mdblistEntry, sortOrder string) {
	a.sortMDBListEntriesWithHint(ctx, entries, sortOrder, nil)
}

func (a *App) sortMDBListEntriesWithHint(ctx context.Context, entries []mdblistEntry, sortOrder string, rankDescHint *bool) {
	if len(entries) <= 1 {
		return
	}
	mode := NormalizeSortOrder(sortOrder)
	rankDesc := false
	if rankDescHint != nil {
		rankDesc = *rankDescHint
	} else {
		rankDesc = detectRankDescending(nil, nil, entries)
	}

	switch mode {
	case SortOrderMDBListDefault, SortOrderSiloKeep:
		sortByDetectedRank(entries, rankDesc)

	case SortOrderMDBListReverse:
		sortByDetectedRank(entries, rankDesc)
		reverseEntries(entries)

	case SortOrderAddedDesc, SortOrderAddedAsc:
		asc := mode == SortOrderAddedAsc
		hasAdded := false
		times := make([]time.Time, len(entries))
		hasTime := make([]bool, len(entries))
		// Pre-order by fallback rank order so missing added_at and ties follow mdblist_default/mdblist_reverse.
		sortByDetectedRank(entries, rankDesc)
		if asc {
			reverseEntries(entries)
		}
		for i, e := range entries {
			if ts, ok := parseFlexTime(e.AddedAt); ok {
				times[i] = ts
				hasTime[i] = true
				hasAdded = true
			}
		}
		if !hasAdded {
			return
		}
		type indexedEntry struct {
			entry mdblistEntry
			ts    time.Time
			valid bool
		}
		wrapped := make([]indexedEntry, len(entries))
		for i, e := range entries {
			wrapped[i] = indexedEntry{entry: e, ts: times[i], valid: hasTime[i]}
		}
		sort.SliceStable(wrapped, func(i, j int) bool {
			if wrapped[i].valid != wrapped[j].valid {
				return wrapped[i].valid
			}
			if !wrapped[i].valid {
				return false
			}
			if wrapped[i].ts.Equal(wrapped[j].ts) {
				return false
			}
			if asc {
				return wrapped[i].ts.Before(wrapped[j].ts)
			}
			return wrapped[i].ts.After(wrapped[j].ts)
		})
		for i, w := range wrapped {
			entries[i] = w.entry
		}

	case SortOrderReleaseDesc, SortOrderReleaseAsc:
		asc := mode == SortOrderReleaseAsc
		sort.SliceStable(entries, func(i, j int) bool {
			ki := entryReleaseDateKey(entries[i])
			kj := entryReleaseDateKey(entries[j])
			if ki == kj {
				return false
			}
			if ki <= 0 {
				return false
			}
			if kj <= 0 {
				return true
			}
			if asc {
				return ki < kj
			}
			return ki > kj
		})

	case SortOrderTVLastAirDesc:
		var airMap map[int]tmdbTVAirEntry
		if a != nil {
			airMap = a.resolveBatchTMDBTVAirDates(ctx, entries)
		}
		sort.SliceStable(entries, func(i, j int) bool {
			keyFor := func(e mdblistEntry) int {
				mt, tid := entryTMDBKey(e)
				if mt == "tv" && tid > 0 {
					if ent, ok := airMap[tid]; ok {
						if k := dateStrToKey(ent.LastAirDate); k > 0 {
							return k
						}
					}
				}
				return entryReleaseDateKey(e)
			}
			ki := keyFor(entries[i])
			kj := keyFor(entries[j])
			if ki == kj {
				return false
			}
			if ki <= 0 {
				return false
			}
			if kj <= 0 {
				return true
			}
			return ki > kj
		})

	case SortOrderTVNextAirAsc:
		var airMap map[int]tmdbTVAirEntry
		if a != nil {
			airMap = a.resolveBatchTMDBTVAirDates(ctx, entries)
		}
		type airScored struct {
			entry   mdblistEntry
			nextKey int
			relKey  int
		}
		wrapped := make([]airScored, len(entries))
		for i, e := range entries {
			nextKey := 0
			mt, tid := entryTMDBKey(e)
			if mt == "tv" && tid > 0 {
				if ent, ok := airMap[tid]; ok {
					nextKey = dateStrToKey(ent.NextAirDate)
				}
			}
			wrapped[i] = airScored{
				entry:   e,
				nextKey: nextKey,
				relKey:  entryReleaseDateKey(e),
			}
		}
		sort.SliceStable(wrapped, func(i, j int) bool {
			hi := wrapped[i].nextKey > 0
			hj := wrapped[j].nextKey > 0
			if hi != hj {
				return hi
			}
			if hi && hj {
				if wrapped[i].nextKey != wrapped[j].nextKey {
					return wrapped[i].nextKey < wrapped[j].nextKey
				}
				return false
			}
			ri, rj := wrapped[i].relKey, wrapped[j].relKey
			if ri == rj {
				return false
			}
			if ri <= 0 {
				return false
			}
			if rj <= 0 {
				return true
			}
			return ri > rj
		})
		for i, w := range wrapped {
			entries[i] = w.entry
		}

	case SortOrderScoreDesc, SortOrderScoreAsc, SortOrderIMDBDesc, SortOrderIMDBAsc, SortOrderTMDBDesc, SortOrderTMDBAsc:
		source := "mdblist"
		asc := false
		switch mode {
		case SortOrderScoreAsc:
			source, asc = "mdblist", true
		case SortOrderIMDBDesc:
			source, asc = "imdb", false
		case SortOrderIMDBAsc:
			source, asc = "imdb", true
		case SortOrderTMDBDesc:
			source, asc = "tmdb", false
		case SortOrderTMDBAsc:
			source, asc = "tmdb", true
		}
		sort.SliceStable(entries, func(i, j int) bool {
			vi, oki := entryRatingValue(entries[i], source)
			vj, okj := entryRatingValue(entries[j], source)
			if oki != okj {
				return oki
			}
			if !oki || vi == vj {
				return false
			}
			if asc {
				return vi < vj
			}
			return vi > vj
		})

	case SortOrderPopularityDesc:
		sort.SliceStable(entries, func(i, j int) bool {
			vi := entryPopularityVotes(entries[i])
			vj := entryPopularityVotes(entries[j])
			if vi == vj {
				return false
			}
			if vi <= 0 {
				return false
			}
			if vj <= 0 {
				return true
			}
			return vi > vj
		})

	case SortOrderRuntimeDesc, SortOrderRuntimeAsc:
		asc := mode == SortOrderRuntimeAsc
		sort.SliceStable(entries, func(i, j int) bool {
			ri, rj := entries[i].Runtime, entries[j].Runtime
			if ri == rj {
				return false
			}
			if ri <= 0 {
				return false
			}
			if rj <= 0 {
				return true
			}
			if asc {
				return ri < rj
			}
			return ri > rj
		})

	case SortOrderTitleAsc, SortOrderTitleDesc:
		asc := mode == SortOrderTitleAsc
		sort.SliceStable(entries, func(i, j int) bool {
			ti := strings.TrimSpace(entries[i].Title)
			tj := strings.TrimSpace(entries[j].Title)
			if ti == "" && tj == "" {
				return false
			}
			if ti == "" {
				return false
			}
			if tj == "" {
				return true
			}
			li := strings.ToLower(ti)
			lj := strings.ToLower(tj)
			if li != lj {
				if asc {
					return li < lj
				}
				return li > lj
			}
			if ti == tj {
				return false
			}
			if asc {
				return ti < tj
			}
			return ti > tj
		})

	case SortOrderRandom:
		for i := len(entries) - 1; i > 0; i-- {
			j := cryptoRandIntn(i + 1)
			entries[i], entries[j] = entries[j], entries[i]
		}
	}
}

// mergeRandomEventSyncOrder preserves existing Silo collection member order and inserts newly matched IDs at random positions.
func mergeRandomEventSyncOrder(existingMemberIDs, matchedIDs []string) []string {
	if len(existingMemberIDs) == 0 {
		out := append([]string(nil), matchedIDs...)
		for i := len(out) - 1; i > 0; i-- {
			j := cryptoRandIntn(i + 1)
			out[i], out[j] = out[j], out[i]
		}
		return out
	}

	matchedSet := make(map[string]bool, len(matchedIDs))
	for _, id := range matchedIDs {
		matchedSet[id] = true
	}

	existingSet := make(map[string]bool, len(existingMemberIDs))
	out := make([]string, 0, len(matchedIDs))
	for _, id := range existingMemberIDs {
		existingSet[id] = true
		if matchedSet[id] {
			out = append(out, id)
		}
	}

	for _, id := range matchedIDs {
		if existingSet[id] {
			continue
		}
		pos := cryptoRandIntn(len(out) + 1)
		out = append(out, "")
		copy(out[pos+1:], out[pos:])
		out[pos] = id
	}
	return out
}
