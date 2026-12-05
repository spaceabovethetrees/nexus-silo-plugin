package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// automateSonarrExecutionEnabled gates Sonarr TV-series ordering while movies automation runs live/dry-run.
const automateSonarrExecutionEnabled = false

const (
	automateQuotaWindow            = 24 * time.Hour
	automateHistoryMaxAge          = 48 * time.Hour
	automateUnavailableCooldownDur = 7 * 24 * time.Hour
	automateQuarantineStrike2Dur   = 30 * 24 * time.Hour
	automateNewReleaseCooldownDur  = 24 * time.Hour
	automateNewReleaseWindow       = 45 * 24 * time.Hour
)

var errSonarrPausedInBeta = errors.New("Sonarr series automation paused in beta — movies-only focus")


func (a *App) effectivePluginVersion() string {
	if strings.TrimSpace(a.pluginVersionOverride) != "" {
		return strings.TrimSpace(a.pluginVersionOverride)
	}
	return pluginVersion
}

func normalizeGlobalDailyLimit(v int) int {
	if v <= 0 {
		return DefaultGlobalDailyLimit
	}
	if v < MinGlobalDailyLimit {
		return MinGlobalDailyLimit
	}
	if v > MaxGlobalDailyLimit {
		return MaxGlobalDailyLimit
	}
	return v
}

// DefaultAutomateMediaForMeta selects the default AutomateMedia filter from MDBList metadata.
func DefaultAutomateMediaForMeta(meta MDBListMeta, hasMeta bool) string {
	if !hasMeta {
		return AutomateMediaBoth
	}
	if meta.MediaType != nil {
		mt := strings.ToLower(strings.TrimSpace(*meta.MediaType))
		switch mt {
		case "movie", "movies":
			return AutomateMediaMovies
		case "show", "shows", "series":
			return AutomateMediaShows
		}
	}
	if meta.Movies > 0 && meta.Shows == 0 {
		return AutomateMediaMovies
	}
	if meta.Shows > 0 && meta.Movies == 0 {
		return AutomateMediaShows
	}
	return AutomateMediaBoth
}

// NormalizeAutomateMedia normalizes an AutomateMedia value ("movies", "shows", "both").
func NormalizeAutomateMedia(raw, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case AutomateMediaMovies, "movie":
		return AutomateMediaMovies
	case AutomateMediaShows, "show", "series":
		return AutomateMediaShows
	case AutomateMediaBoth, "all":
		return AutomateMediaBoth
	}
	switch strings.ToLower(strings.TrimSpace(fallback)) {
	case AutomateMediaMovies, "movie":
		return AutomateMediaMovies
	case AutomateMediaShows, "show", "series":
		return AutomateMediaShows
	default:
		return AutomateMediaBoth
	}
}

func (a *App) nowUTCLocked() time.Time {
	if a != nil && a.nowFn != nil {
		return a.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (a *App) nowUTC() time.Time {
	if a != nil && a.nowFn != nil {
		return a.nowFn().UTC()
	}
	return time.Now().UTC()
}

func normalizeListDailyLimit(v int) int {
	if v <= 0 {
		return DefaultAutomateDailyLimit
	}
	if v < MinAutomateDailyLimit {
		return MinAutomateDailyLimit
	}
	if v > MaxAutomateDailyLimit {
		return MaxAutomateDailyLimit
	}
	return v
}

func normalizeAutomatePriority(v int) int {
	if v <= 0 {
		return 3
	}
	if v < 1 {
		return 1
	}
	if v > 5 {
		return 5
	}
	return v
}

func parseHHMMMinutes(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, false
	}
	hh, errH := strconv.Atoi(parts[0])
	mm, errM := strconv.Atoi(parts[1])
	if errH != nil || errM != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, false
	}
	return hh*60 + mm, true
}

func validatePauseWindow(startRaw, endRaw string) (string, string, int, error) {
	sMin, okS := parseHHMMMinutes(startRaw)
	eMin, okE := parseHHMMMinutes(endRaw)
	if !okS || !okE {
		return "", "", 0, fmt.Errorf("invalid quiet hours format; use HH:MM (24-hour)")
	}
	dur := (eMin - sMin + 1440) % 1440
	if dur < MinPauseWindowMinutes || dur > MaxPauseWindowMinutes {
		return "", "", 0, fmt.Errorf("quiet hours duration must be between 3 hours and 9 hours")
	}
	return fmt.Sprintf("%02d:%02d", sMin/60, sMin%60), fmt.Sprintf("%02d:%02d", eMin/60, eMin%60), dur, nil
}

func normalizeMinKeepDays(v int) int {
	if v <= 0 {
		return 0
	}
	if v > 7 {
		return 7
	}
	return v
}

func normalizeUnwatchedExpireDays(v int) int {
	switch v {
	case 7, 14, 21, 30:
		return v
	default:
		return 0
	}
}

func normalizeAutomateGlobalConfig(cfg AutomateGlobalConfig) AutomateGlobalConfig {
	out := cfg
	if out.SettleMinutes <= 0 {
		out.SettleMinutes = DefaultSettleMinutes
	} else if out.SettleMinutes < MinSettleMinutes {
		out.SettleMinutes = MinSettleMinutes
	} else if out.SettleMinutes > MaxSettleMinutes {
		out.SettleMinutes = MaxSettleMinutes
	}
	if out.MinFreeDiskGB == nil {
		out.MinFreeDiskGB = intPtr(DefaultMinFreeDiskGB)
	} else if *out.MinFreeDiskGB < 0 {
		out.MinFreeDiskGB = intPtr(0)
	}
	out.MinKeepDays = normalizeMinKeepDays(out.MinKeepDays)
	out.UnwatchedExpireDays = normalizeUnwatchedExpireDays(out.UnwatchedExpireDays)

	if strings.TrimSpace(out.PauseStartLocal) == "" && strings.TrimSpace(out.PauseEndLocal) == "" && out.DurationHours >= 3 && out.DurationHours <= 9 {
		sh := ((out.StartHour % 24) + 24) % 24
		eh := (sh + out.DurationHours) % 24
		out.PauseStartLocal = fmt.Sprintf("%02d:00", sh)
		out.PauseEndLocal = fmt.Sprintf("%02d:00", eh)
	}
	if strings.TrimSpace(out.PauseStartLocal) == "" {
		out.PauseStartLocal = "17:00"
	}
	if strings.TrimSpace(out.PauseEndLocal) == "" {
		out.PauseEndLocal = "01:00"
	}
	if sNorm, eNorm, durMin, err := validatePauseWindow(out.PauseStartLocal, out.PauseEndLocal); err == nil {
		out.PauseStartLocal = sNorm
		out.PauseEndLocal = eNorm
		if sMin, okS := parseHHMMMinutes(sNorm); okS {
			out.StartHour = sMin / 60
		}
		out.DurationHours = durMin / 60
		if out.DurationHours < 3 {
			out.DurationHours = 3
		} else if out.DurationHours > 9 {
			out.DurationHours = 9
		}
	} else {
		out.PauseStartLocal = "17:00"
		out.PauseEndLocal = "01:00"
		out.StartHour = 17
		out.DurationHours = 8
		out.PauseEnabled = false
	}
	return out
}

func normalizeAutomateWatchedSettings(ws AutomateWatchedSettings) AutomateWatchedSettings {
	out := ws
	switch strings.ToLower(strings.TrimSpace(out.Mode)) {
	case AutomateWatchedModeSingleProfile:
		out.Mode = AutomateWatchedModeSingleProfile
	case AutomateWatchedModeAllProfiles:
		out.Mode = AutomateWatchedModeAllProfiles
	default:
		out.Mode = AutomateWatchedModeAdminOnly
	}
	out.SelectedProfileID = strings.TrimSpace(out.SelectedProfileID)
	if out.GracePeriodMinutes == 0 && out.GracePeriodHours > 0 {
		out.GracePeriodMinutes = out.GracePeriodHours * 60
	}
	switch out.GracePeriodMinutes {
	case 0, 5, 10, 15, 20, 30, 45, 60, 120, 180, 360, 720, 1440, 2880, 4320:
	default:
		out.GracePeriodMinutes = 1440
	}
	out.GracePeriodHours = out.GracePeriodMinutes / 60
	return out
}

// NormalizeAutomateGetMode normalizes an AutomateGetMode value, defaulting to "list_order".
func NormalizeAutomateGetMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case AutomateGetListOrder:
		return AutomateGetListOrder
	case AutomateGetRandom:
		return AutomateGetRandom
	case AutomateGetIMDBDesc:
		return AutomateGetIMDBDesc
	case AutomateGetTMDBDesc:
		return AutomateGetTMDBDesc
	case AutomateGetReleaseDesc:
		return AutomateGetReleaseDesc
	case AutomateGetReleaseAsc:
		return AutomateGetReleaseAsc
	case AutomateGetPopularityDesc:
		return AutomateGetPopularityDesc
	case AutomateGetScoreDesc:
		return AutomateGetScoreDesc
	case AutomateGetAddedDesc:
		return AutomateGetAddedDesc
	case AutomateGetAddedAsc:
		return AutomateGetAddedAsc
	default:
		return AutomateGetListOrder
	}
}

func resolveAutomateSortOrder(rule *ListSyncRule) string {
	mode := AutomateGetListOrder
	baseSort := SortOrderMDBListDefault
	if rule != nil {
		mode = NormalizeAutomateGetMode(rule.AutomateGetMode)
		baseSort = NormalizeSortOrder(rule.SortOrder)
	}
	switch mode {
	case AutomateGetRandom:
		return SortOrderRandom
	case AutomateGetIMDBDesc:
		return SortOrderIMDBDesc
	case AutomateGetTMDBDesc:
		return SortOrderTMDBDesc
	case AutomateGetReleaseDesc:
		return SortOrderReleaseDesc
	case AutomateGetReleaseAsc:
		return SortOrderReleaseAsc
	case AutomateGetPopularityDesc:
		return SortOrderPopularityDesc
	case AutomateGetScoreDesc:
		return SortOrderScoreDesc
	case AutomateGetAddedDesc:
		return SortOrderAddedDesc
	case AutomateGetAddedAsc:
		return SortOrderAddedAsc
	default:
		return baseSort
	}
}

// isAutomateUnmonitorCompleted returns true unless explicitly disabled on the list rule.
func isAutomateUnmonitorCompleted(r *ListSyncRule) bool {
	if r == nil || r.AutomateUnmonitorCompleted == nil {
		return true
	}
	return *r.AutomateUnmonitorCompleted
}


func (a *App) countAutomateEnabledLocked(excludeListID int) int {
	count := 0
	for _, r := range a.state.Rules {
		if r != nil && r.ListID != NexusTalkListID && r.AutomateEnabled && r.ListID != excludeListID {
			count++
		}
	}
	return count
}

func (a *App) applyAutomateRuleFieldsLocked(existing *ListSyncRule, incoming *ListSyncRule) error {
	if incoming != nil && incoming.ListID == NexusTalkListID {
		incoming.AutomateEnabled = false
		incoming.AutomateID = 0
		return nil
	}
	// Permanent AutomateID is immutable once assigned, even if Automate is later turned off.
	if existing != nil && existing.AutomateID > 0 {
		incoming.AutomateID = existing.AutomateID
	}

	if incoming.AutomateEnabled {
		activeOther := a.countAutomateEnabledLocked(incoming.ListID)
		if activeOther >= MaxAutomateLists {
			return fmt.Errorf("maximum %d lists can have Automate enabled", MaxAutomateLists)
		}
		if incoming.AutomateID == 0 {
			if a.state.NextAutomateID < 1 {
				a.state.NextAutomateID = 1
			}
			incoming.AutomateID = a.state.NextAutomateID
			a.state.NextAutomateID++
		}
	}

	if incoming.AutomateEnabled || incoming.AutomateConfigured {
		incoming.AutomateDailyLimit = normalizeListDailyLimit(incoming.AutomateDailyLimit)
		incoming.AutomatePriority = normalizeAutomatePriority(incoming.AutomatePriority)
		if incoming.AutomateUnmonitorCompleted == nil {
			incoming.AutomateUnmonitorCompleted = boolPtr(true)
		}
	}
	return nil
}

func (a *App) appendAutomateHistoryLocked(now time.Time, kind string, listID int, listName, title string, year, tmdbID int, detail string) {
	entry := AutomateHistoryEntry{
		ID:        fmt.Sprintf("hist-%d-%d", now.UnixNano(), len(a.state.AutomateHistory)),
		Timestamp: now.UTC().Format(time.RFC3339),
		Kind:      strings.TrimSpace(kind),
		ListID:    listID,
		ListName:  strings.TrimSpace(listName),
		Title:     strings.TrimSpace(title),
		Year:      year,
		TMDBID:    tmdbID,
		Detail:    strings.TrimSpace(detail),
	}
	a.state.AutomateHistory = append(a.state.AutomateHistory, entry)
	if len(a.state.AutomateHistory) > MaxAutomateHistoryEntries {
		a.state.AutomateHistory = append([]AutomateHistoryEntry(nil), a.state.AutomateHistory[len(a.state.AutomateHistory)-MaxAutomateHistoryEntries:]...)
	}
}

// --- Rolling 24h Quota History (48h Retention) ---

func (a *App) pruneAutomateOrderHistoryLocked(now time.Time) bool {
	if len(a.state.AutomateOrderHistory) == 0 {
		return false
	}
	cutoff := now.UTC().Add(-automateHistoryMaxAge)
	changed := false
	for listID, entries := range a.state.AutomateOrderHistory {
		kept := entries[:0]
		for _, ent := range entries {
			ts, err := time.Parse(time.RFC3339, strings.TrimSpace(ent.OrderedAt))
			if err != nil || ts.UTC().Before(cutoff) {
				changed = true
				continue
			}
			kept = append(kept, ent)
		}
		if len(kept) == 0 {
			delete(a.state.AutomateOrderHistory, listID)
			changed = true
		} else if len(kept) != len(entries) {
			a.state.AutomateOrderHistory[listID] = append([]AutomateOrderEntry(nil), kept...)
			changed = true
		}
	}
	return changed
}

func isEffectiveOrderOutcome(outcome string) bool {
	switch strings.ToLower(strings.TrimSpace(outcome)) {
	case AutomateOrderStatusUnavailable, AutomateOrderStatusFailed, AutomateOrderStatusDeleted:
		return false
	default:
		return true
	}
}

func (a *App) CountEffectiveOrdersLocked(listID int, now time.Time) int {
	entries := a.state.AutomateOrderHistory[listID]
	if len(entries) == 0 {
		return 0
	}
	cutoff := now.UTC().Add(-automateQuotaWindow)
	count := 0
	for _, ent := range entries {
		if !isEffectiveOrderOutcome(ent.Outcome) {
			continue
		}
		ts, err := time.Parse(time.RFC3339, strings.TrimSpace(ent.OrderedAt))
		if err != nil {
			continue
		}
		if !ts.UTC().Before(cutoff) {
			count++
		}
	}
	return count
}

func (a *App) countRecentAutomateOrdersLocked(listID int, now time.Time) int {
	return a.CountEffectiveOrdersLocked(listID, now)
}

func (a *App) countGlobalRecentAutomateOrdersLocked(mediaType string, now time.Time) int {
	if len(a.state.AutomateOrderHistory) == 0 {
		return 0
	}
	cutoff := now.UTC().Add(-automateQuotaWindow)
	wantMovie := mediaType == "" || strings.EqualFold(mediaType, "movie")
	count := 0
	for _, entries := range a.state.AutomateOrderHistory {
		for _, ent := range entries {
			if !isEffectiveOrderOutcome(ent.Outcome) {
				continue
			}
			mt := strings.ToLower(strings.TrimSpace(ent.MediaType))
			isMovie := mt == "" || mt == "movie"
			if wantMovie != isMovie {
				continue
			}
			ts, err := time.Parse(time.RFC3339, strings.TrimSpace(ent.OrderedAt))
			if err != nil {
				continue
			}
			if !ts.UTC().Before(cutoff) {
				count++
			}
		}
	}
	return count
}

func (a *App) markOrderHistoryOutcomeLocked(listID, tmdbID int, cycleID, outcome string) {
	entries := a.state.AutomateOrderHistory[listID]
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].TMDBID == tmdbID && (cycleID == "" || entries[i].CycleID == "" || entries[i].CycleID == cycleID) {
			entries[i].Outcome = outcome
			a.state.AutomateOrderHistory[listID] = entries
			return
		}
	}
}

func (a *App) oldestGlobalRecentAutomateOrderLocked(mediaType string, now time.Time) (time.Time, bool) {
	if len(a.state.AutomateOrderHistory) == 0 {
		return time.Time{}, false
	}
	cutoff := now.UTC().Add(-automateQuotaWindow)
	wantMovie := mediaType == "" || strings.EqualFold(mediaType, "movie")
	var oldest time.Time
	found := false
	for _, entries := range a.state.AutomateOrderHistory {
		for _, ent := range entries {
			if !isEffectiveOrderOutcome(ent.Outcome) {
				continue
			}
			mt := strings.ToLower(strings.TrimSpace(ent.MediaType))
			isMovie := mt == "" || mt == "movie"
			if wantMovie != isMovie {
				continue
			}
			ts, err := time.Parse(time.RFC3339, strings.TrimSpace(ent.OrderedAt))
			if err != nil || ts.UTC().Before(cutoff) {
				continue
			}
			if !found || ts.UTC().Before(oldest) {
				oldest = ts.UTC()
				found = true
			}
		}
	}
	return oldest, found
}

func (a *App) recentGlobalAutomateOrderTimesLocked(mediaType string, now time.Time) []time.Time {
	if len(a.state.AutomateOrderHistory) == 0 {
		return nil
	}
	cutoff := now.UTC().Add(-automateQuotaWindow)
	wantMovie := mediaType == "" || strings.EqualFold(mediaType, "movie")
	var out []time.Time
	for _, entries := range a.state.AutomateOrderHistory {
		for _, ent := range entries {
			if !isEffectiveOrderOutcome(ent.Outcome) {
				continue
			}
			mt := strings.ToLower(strings.TrimSpace(ent.MediaType))
			isMovie := mt == "" || mt == "movie"
			if wantMovie != isMovie {
				continue
			}
			ts, err := time.Parse(time.RFC3339, strings.TrimSpace(ent.OrderedAt))
			if err == nil && !ts.UTC().Before(cutoff) {
				out = append(out, ts.UTC())
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

func (a *App) recentListAutomateOrderTimesLocked(listID int, now time.Time) []time.Time {
	entries := a.state.AutomateOrderHistory[listID]
	if len(entries) == 0 {
		return nil
	}
	cutoff := now.UTC().Add(-automateQuotaWindow)
	var out []time.Time
	for _, ent := range entries {
		if !isEffectiveOrderOutcome(ent.Outcome) {
			continue
		}
		ts, err := time.Parse(time.RFC3339, strings.TrimSpace(ent.OrderedAt))
		if err == nil && !ts.UTC().Before(cutoff) {
			out = append(out, ts.UTC())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

func (a *App) recordListTMDBEntries(listID int, entries []mdblistEntry) {
	if listID == 0 {
		return
	}
	set := make(map[int]bool, len(entries))
	for _, ent := range entries {
		if id := extractEntryTMDBID(ent); id > 0 {
			set[id] = true
		}
	}
	a.listTMDBMu.Lock()
	if a.listTMDBCache == nil {
		a.listTMDBCache = make(map[int]map[int]bool)
	}
	a.listTMDBCache[listID] = set
	a.listTMDBMu.Unlock()
}

func (a *App) getListTMDBSet(listID int) (map[int]bool, bool) {
	a.listTMDBMu.RLock()
	defer a.listTMDBMu.RUnlock()
	if a.listTMDBCache == nil {
		return nil, false
	}
	set, ok := a.listTMDBCache[listID]
	return set, ok
}

func (a *App) oldestRecentAutomateOrderLocked(listID int, now time.Time) (time.Time, bool) {
	entries := a.state.AutomateOrderHistory[listID]
	if len(entries) == 0 {
		return time.Time{}, false
	}
	cutoff := now.UTC().Add(-automateQuotaWindow)
	var oldest time.Time
	found := false
	for _, ent := range entries {
		if !isEffectiveOrderOutcome(ent.Outcome) {
			continue
		}
		ts, err := time.Parse(time.RFC3339, strings.TrimSpace(ent.OrderedAt))
		if err != nil || ts.UTC().Before(cutoff) {
			continue
		}
		if !found || ts.UTC().Before(oldest) {
			oldest = ts.UTC()
			found = true
		}
	}
	return oldest, found
}

func (a *App) pruneAutomateLifecycleLocked(now time.Time) bool {
	changed := false
	cooldownExpired := false
	for tmdbID, expRaw := range a.state.AutomateUnavailableCooldowns {
		exp, err := time.Parse(time.RFC3339, strings.TrimSpace(expRaw))
		if err != nil || !exp.UTC().After(now.UTC()) {
			delete(a.state.AutomateUnavailableCooldowns, tmdbID)
			changed = true
			cooldownExpired = true
		}
	}
	if cooldownExpired && len(a.state.AutomateListExhausted) > 0 {
		a.state.AutomateListExhausted = make(map[int]bool)
		changed = true
	}
	if len(a.state.AutomateOrders) > 0 {
		cutoff := now.UTC().Add(-automateHistoryMaxAge)
		retentionDays := 0
		if a.state.AutomateConfig.UnwatchedExpireDays > retentionDays {
			retentionDays = a.state.AutomateConfig.UnwatchedExpireDays
		}
		if a.state.AutomateConfig.MinKeepDays > retentionDays {
			retentionDays = a.state.AutomateConfig.MinKeepDays
		}
		longCutoff := now.UTC().Add(-time.Duration(retentionDays+14) * 24 * time.Hour)
		if retentionDays == 0 {
			longCutoff = now.UTC().Add(-90 * 24 * time.Hour)
		}
		kept := a.state.AutomateOrders[:0]
		for _, ord := range a.state.AutomateOrders {
			if isAutomateOrderActiveStatus(ord.Status) || strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete) {
				kept = append(kept, ord)
				continue
			}
			refTS := ord.DeliveredAt
			if !isAutomateOrderCompleteStatus(ord.Status) && strings.TrimSpace(ord.CompletedAt) != "" {
				refTS = ord.CompletedAt
			}
			if strings.TrimSpace(refTS) == "" {
				refTS = ord.CompletedAt
			}
			if strings.TrimSpace(refTS) == "" {
				refTS = ord.OrderedAt
			}
			ts, err := time.Parse(time.RFC3339, strings.TrimSpace(refTS))
			if err != nil {
				changed = true
				continue
			}
			if isAutomateOrderCompleteStatus(ord.Status) {
				rule := a.state.Rules[ord.ListID]
				needsLongRetention := a.state.AutomateConfig.UnwatchedExpireDays > 0 ||
					a.state.AutomateConfig.MinKeepDays > 0 ||
					(rule != nil && rule.AutomateEnabled && rule.AutomateDeleteWatched)
				if needsLongRetention {
					if !ts.UTC().Before(longCutoff) {
						kept = append(kept, ord)
						continue
					}
					changed = true
					continue
				}
			}
			if ts.UTC().Before(cutoff) {
				changed = true
				continue
			}
			kept = append(kept, ord)
		}
		if len(kept) != len(a.state.AutomateOrders) {
			a.state.AutomateOrders = append([]AutomateOrderRecord(nil), kept...)
			changed = true
		}
	}
	return changed
}


func automateQuarantineKey(mediaType string, tmdbID int) string {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt == "series" || mt == "show" || mt == "shows" {
		mt = "series"
	} else {
		mt = "movie"
	}
	return fmt.Sprintf("%s:%d", mt, tmdbID)
}

func isQuarantineReleaseProtected(releaseDate string, year int, now time.Time) (future bool, recent bool) {
	if ts, ok := parseFlexTime(releaseDate); ok {
		relUTC := ts.UTC()
		nowUTC := now.UTC()
		if relUTC.After(nowUTC) {
			return true, false
		}
		if nowUTC.Sub(relUTC) <= automateNewReleaseWindow {
			return false, true
		}
		return false, false
	}
	if year > now.UTC().Year() {
		return true, false
	}
	return false, false
}

func resolveCandidateReleaseDate(entry mdblistEntry, lookup *radarrLookupMovie) string {
	if s := strings.TrimSpace(entry.ReleaseDate); s != "" {
		return s
	}
	if lookup != nil {
		for _, cand := range []string{lookup.DigitalRelease, lookup.PhysicalRelease, lookup.InCinemas} {
			if s := strings.TrimSpace(cand); s != "" {
				return s
			}
		}
	}
	return ""
}

func (a *App) isTMDBOnUnavailableCooldownLocked(tmdbID int, now time.Time) bool {
	if tmdbID <= 0 {
		return false
	}
	if len(a.state.AutomateQuarantine) > 0 {
		if q, ok := a.state.AutomateQuarantine[automateQuarantineKey("movie", tmdbID)]; ok {
			if exp, err := parseFlexTime(q.CooldownUntil); err && exp.UTC().After(now.UTC()) {
				return true
			}
		}
	}
	if len(a.state.AutomateUnavailableCooldowns) > 0 {
		if raw, ok := a.state.AutomateUnavailableCooldowns[tmdbID]; ok {
			if exp, err := time.Parse(time.RFC3339, strings.TrimSpace(raw)); err == nil && exp.UTC().After(now.UTC()) {
				return true
			}
		}
	}
	return false
}

func (a *App) recordAutomateQuarantineLocked(
	mediaType string,
	tmdbID int,
	title string,
	year int,
	listID int,
	listName string,
	reason string,
	releaseDate string,
	now time.Time,
) {
	if tmdbID <= 0 {
		return
	}
	future, recent := isQuarantineReleaseProtected(releaseDate, year, now)
	if future {
		return
	}
	if a.state.AutomateQuarantine == nil {
		a.state.AutomateQuarantine = make(map[string]AutomateQuarantineEntry)
	}
	if a.state.AutomateUnavailableCooldowns == nil {
		a.state.AutomateUnavailableCooldowns = make(map[int]string)
	}
	key := automateQuarantineKey(mediaType, tmdbID)
	prev, exists := a.state.AutomateQuarantine[key]

	nowStr := now.UTC().Format(time.RFC3339)
	normReason := strings.TrimSpace(reason)
	if normReason == "" {
		normReason = AutomateQuarantineReasonNotFound
	}
	mt := strings.TrimSpace(mediaType)
	if mt == "" {
		mt = "movie"
	}

	var strikes int
	var dur time.Duration
	if recent {
		strikes = 1
		if exists && prev.Strikes > 0 {
			strikes = prev.Strikes
		}
		dur = automateNewReleaseCooldownDur
	} else {
		if exists {
			strikes = prev.Strikes + 1
		} else {
			strikes = 1
		}
		if strikes >= 2 {
			dur = automateQuarantineStrike2Dur
		} else {
			dur = automateUnavailableCooldownDur
		}
	}

	cdUntil := now.UTC().Add(dur).Format(time.RFC3339)
	if strings.TrimSpace(title) == "" && exists {
		title = prev.Title
	}
	if year == 0 && exists {
		year = prev.Year
	}
	if strings.TrimSpace(releaseDate) == "" && exists {
		releaseDate = prev.ReleaseDate
	}
	if strings.TrimSpace(listName) == "" && listID > 0 {
		listName = fmt.Sprintf("List #%d", listID)
	}

	a.state.AutomateQuarantine[key] = AutomateQuarantineEntry{
		Key:             key,
		MediaType:       mt,
		TMDBID:          tmdbID,
		Title:           strings.TrimSpace(title),
		Year:            year,
		SourceListID:    listID,
		SourceListTitle: strings.TrimSpace(listName),
		Reason:          normReason,
		Strikes:         strikes,
		LastAttemptAt:   nowStr,
		CooldownUntil:   cdUntil,
		ReleaseDate:     strings.TrimSpace(releaseDate),
	}
	a.state.AutomateUnavailableCooldowns[tmdbID] = cdUntil
}

func (a *App) clearAutomateQuarantineLocked(mediaType string, tmdbID int) {
	if tmdbID <= 0 {
		return
	}
	delete(a.state.AutomateQuarantine, automateQuarantineKey(mediaType, tmdbID))
	delete(a.state.AutomateUnavailableCooldowns, tmdbID)
}

func (a *App) setTMDBUnavailableCooldownLocked(tmdbID int, now time.Time, dur time.Duration) {
	if tmdbID <= 0 {
		return
	}
	if dur <= 0 {
		dur = automateUnavailableCooldownDur
	}
	if a.state.AutomateUnavailableCooldowns == nil {
		a.state.AutomateUnavailableCooldowns = make(map[int]string)
	}
	a.state.AutomateUnavailableCooldowns[tmdbID] = now.UTC().Add(dur).Format(time.RFC3339)
}

func (a *App) buildAutomateListRuntimeLocked(now time.Time) map[int]AutomateListRuntimeInfo {
	out := make(map[int]AutomateListRuntimeInfo)
	cutoff := now.UTC().Add(-automateQuotaWindow)
	for _, r := range a.state.Rules {
		if r == nil || !r.AutomateEnabled {
			continue
		}
		dailyLimit := normalizeListDailyLimit(r.AutomateDailyLimit)
		used24h := a.CountEffectiveOrdersLocked(r.ListID, now)
		estPerTitle := a.blendedSecondsPerTitleLocked(r.ListID)
		var lastJobDur float64
		var lastJobTitles int
		if lt := a.state.AutomateTimingArchive.Lists[r.ListID]; lt != nil {
			lastJobDur = lt.LastJobDurationSeconds
			lastJobTitles = lt.LastJobTitles
		}
		info := AutomateListRuntimeInfo{
			QuotaUsed24h:             used24h,
			DailyLimit:               dailyLimit,
			ExhaustedCandidates:      a.state.AutomateListExhausted[r.ListID],
			IsCurrentPacerList:       a.state.AutomatePacer.CurrentListID == r.ListID,
			NextPacerAt:              a.state.AutomatePacer.NextListEligibleAt,
			EstimatedSecondsPerTitle: estPerTitle,
			LastJobDurationSeconds:   lastJobDur,
			LastJobTitles:            lastJobTitles,
			PendingCarryOver:         a.state.PendingCarryOver[r.ListID],
		}
		if oldest, ok := a.oldestRecentAutomateOrderLocked(r.ListID, now); ok {
			info.NextQuotaResetAt = oldest.Add(automateQuotaWindow).UTC().Format(time.RFC3339)
		}

		var listOrders []AutomateOrderRecord
		for _, ord := range a.state.AutomateOrders {
			if ord.ListID != r.ListID {
				continue
			}
			ts, err := time.Parse(time.RFC3339, strings.TrimSpace(ord.OrderedAt))
			inWindow := err == nil && !ts.UTC().Before(cutoff)
			if isAutomateOrderActiveStatus(ord.Status) {
				info.ActiveCount++
			} else if strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete) {
				info.PendingDeleteCount++
				if inWindow {
					info.CompleteTodayCount++
				}
			} else if inWindow && (isAutomateOrderCompleteStatus(ord.Status) || strings.EqualFold(ord.Status, AutomateOrderStatusDeleted)) {
				info.CompleteTodayCount++
			}
			if inWindow && ord.ReplacedFromTMDBID > 0 {
				info.ReplacementsCount++
			}
			if inWindow || isAutomateOrderActiveStatus(ord.Status) || strings.EqualFold(ord.Status, AutomateOrderStatusPendingDelete) {
				listOrders = append(listOrders, ord)
			}
		}
		info.Orders = listOrders
		if best := selectPriorityBannerOrder(listOrders); best != nil {
			info.BannerStatus = best.Status
			info.BannerProgressPct = best.ProgressPct
			info.LatestStatusMessage = best.StatusDetail
		}
		out[r.ListID] = info
	}
	return out
}

func (a *App) recordAutomateOrderLocked(listID int, entry AutomateOrderEntry, now time.Time) {
	if a.state.AutomateOrderHistory == nil {
		a.state.AutomateOrderHistory = make(map[int][]AutomateOrderEntry)
	}
	if strings.TrimSpace(entry.OrderedAt) == "" {
		entry.OrderedAt = now.UTC().Format(time.RFC3339)
	}
	a.state.AutomateOrderHistory[listID] = append(a.state.AutomateOrderHistory[listID], entry)
	a.pruneAutomateOrderHistoryLocked(now)
}

func matchesSameOrderMedia(aOrd, bOrd AutomateOrderRecord) bool {
	mtA := normalizeLedgerMediaType(aOrd.MediaType)
	if mtA != "series" {
		mtA = "movie"
	}
	mtB := normalizeLedgerMediaType(bOrd.MediaType)
	if mtB != "series" {
		mtB = "movie"
	}
	if mtA != mtB || aOrd.SeasonNumber != bOrd.SeasonNumber || aOrd.EpisodeNumber != bOrd.EpisodeNumber {
		return false
	}
	if aOrd.TMDBID > 0 && bOrd.TMDBID > 0 {
		return aOrd.TMDBID == bOrd.TMDBID
	}
	if aOrd.TVDBID > 0 && bOrd.TVDBID > 0 {
		return aOrd.TVDBID == bOrd.TVDBID
	}
	return false
}

// CreateOrAttachActiveOrder atomically deduplicates against active nexus.db and in-memory orders.
// Returns (order, createdNew, err). Never appends duplicate active orders and never ignores SQLite errors.
func (a *App) CreateOrAttachActiveOrder(ctx context.Context, cycleID string, rec AutomateOrderRecord, listName string, statDelta AutomateStatCounters, histKind, histDetail string, emitEvent bool) (AutomateOrderRecord, bool, error) {
	now := a.nowUTC()
	nowStr := now.UTC().Format(time.RFC3339)
	if strings.TrimSpace(rec.MediaType) == "" {
		rec.MediaType = "movie"
	}
	if strings.TrimSpace(rec.OwnerTag) == "" {
		rec.OwnerTag = ownerTagForOrder(rec)
	}
	if strings.TrimSpace(rec.OrderedAt) == "" {
		rec.OrderedAt = nowStr
	}
	if strings.TrimSpace(rec.UpdatedAt) == "" {
		rec.UpdatedAt = nowStr
	}
	if strings.TrimSpace(rec.ID) == "" {
		prefix := "ord"
		if rec.OwnerTag == NexusTalkTagLabel {
			prefix = "nexustalk-ord"
		}
		rec.ID = fmt.Sprintf("%s-%d-%d-%d", prefix, rec.ListID, rec.TMDBID, now.UnixNano())
	}

	if a.eventStore != nil {
		if existingLO, err := a.eventStore.GetActiveOrderByMedia(ctx, rec.MediaType, rec.TMDBID, rec.TVDBID, rec.SeasonNumber, rec.EpisodeNumber); err != nil {
			return AutomateOrderRecord{}, false, err
		} else if existingLO != nil {
			attached := ledgerOrderToAutomateRecord(*existingLO)
			a.mu.Lock()
			foundMem := false
			for i := range a.state.AutomateOrders {
				if a.state.AutomateOrders[i].ID == attached.ID || (isAutomateOrderActiveStatus(a.state.AutomateOrders[i].Status) && matchesSameOrderMedia(a.state.AutomateOrders[i], rec)) {
					attached = a.state.AutomateOrders[i]
					foundMem = true
					break
				}
			}
			if !foundMem {
				a.state.AutomateOrders = append(a.state.AutomateOrders, attached)
				a.pruneAutomateLifecycleLocked(now)
				a.cacheEpoch++
			}
			a.mu.Unlock()
			return attached, false, nil
		}
	}

	a.mu.RLock()
	for _, cur := range a.state.AutomateOrders {
		if isAutomateOrderActiveStatus(cur.Status) && matchesSameOrderMedia(cur, rec) {
			cp := cur
			a.mu.RUnlock()
			return cp, false, nil
		}
	}
	a.mu.RUnlock()

	if a.eventStore != nil {
		lo := orderToLedgerOrder(rec, cycleID)
		if upErr := a.eventStore.UpsertOrderSync(ctx, lo); upErr != nil {
			if existingLO, qErr := a.eventStore.GetActiveOrderByMedia(ctx, rec.MediaType, rec.TMDBID, rec.TVDBID, rec.SeasonNumber, rec.EpisodeNumber); qErr == nil && existingLO != nil {
				attached := ledgerOrderToAutomateRecord(*existingLO)
				return attached, false, nil
			}
			return AutomateOrderRecord{}, false, upErr
		}
	}

	a.mu.Lock()
	for _, cur := range a.state.AutomateOrders {
		if isAutomateOrderActiveStatus(cur.Status) && matchesSameOrderMedia(cur, rec) {
			cp := cur
			a.mu.Unlock()
			return cp, false, nil
		}
	}
	a.recordAutomateOrderLifecycleLocked(rec, now)
	if len(a.state.AutomateOrders) > 0 {
		rec = a.state.AutomateOrders[len(a.state.AutomateOrders)-1]
	}
	if histKind != "" {
		a.appendAutomateHistoryLocked(now, histKind, rec.ListID, listName, rec.Title, rec.Year, rec.TMDBID, histDetail)
	}
	if statDelta.OrderedCount > 0 || statDelta.FillUpCount > 0 {
		a.recordAutomateStatEventLocked(now, rec.ListID, statDelta)
	}
	a.cacheEpoch++
	a.mu.Unlock()

	if emitEvent && a.eventStore != nil {
		lo := orderToLedgerOrder(rec, cycleID)
		cat := histKind
		if cat == "" {
			cat = "ordered"
		}
		var delta *LedgerStatsDelta
		if statDelta.OrderedCount > 0 || statDelta.FillUpCount > 0 {
			delta = &LedgerStatsDelta{OrderedCount: statDelta.OrderedCount, FillUpCount: statDelta.FillUpCount}
		}
		_ = a.eventStore.RecordCriticalEventSync(ctx, LedgerEvent{
			DedupeKey:   fmt.Sprintf("ordered:%s", lo.OrderID),
			RunID:       cycleID,
			OrderID:     lo.OrderID,
			Module:      lo.Module,
			Provider:    lo.Provider,
			MediaType:   lo.MediaType,
			Category:    cat,
			Severity:    "info",
			ListID:      rec.ListID,
			ListName:    listName,
			TMDBID:      rec.TMDBID,
			TVDBID:      rec.TVDBID,
			Title:       rec.Title,
			Year:        rec.Year,
			Summary:     histDetail,
			TimestampMs: now.UTC().UnixMilli(),
			StatsDelta:  delta,
		})
	}
	return rec, true, nil
}

func (a *App) recordAutomateOrderLifecycleLocked(rec AutomateOrderRecord, now time.Time) {
	if strings.TrimSpace(rec.OrderedAt) == "" {
		rec.OrderedAt = now.UTC().Format(time.RFC3339)
	}
	if strings.TrimSpace(rec.UpdatedAt) == "" {
		rec.UpdatedAt = now.UTC().Format(time.RFC3339)
	}
	if strings.TrimSpace(rec.ID) == "" {
		rec.ID = fmt.Sprintf("ord-%d-%d-%d", rec.ListID, rec.TMDBID, now.UnixNano())
	}
	a.state.AutomateOrders = append(a.state.AutomateOrders, rec)
	a.pruneAutomateLifecycleLocked(now)
}

func cloneAutomateRunSummary(src *AutomateRunSummary) *AutomateRunSummary {
	if src == nil {
		return nil
	}
	cp := *src
	if len(src.ListResults) > 0 {
		cp.ListResults = make([]AutomateListRunResult, len(src.ListResults))
		for i, lr := range src.ListResults {
			cp.ListResults[i] = lr
			if len(lr.OrderedTitles) > 0 {
				cp.ListResults[i].OrderedTitles = append([]string(nil), lr.OrderedTitles...)
			}
		}
	}
	return &cp
}

func computeStatusTone(hasErr bool, warnings int, delivered int, ordered int, inProgress int, notice string) string {
	if hasErr {
		return "error"
	}
	if inProgress > 0 {
		return "in_progress"
	}
	if warnings > 0 || (strings.TrimSpace(notice) != "" && ordered == 0) {
		return "warning"
	}
	return "success"
}

func (a *App) recomputeAutomateRunSummaryStatsLocked(s *AutomateRunSummary) {
	if s == nil {
		return
	}
	if strings.TrimSpace(s.StartedAt) == "" {
		s.StartedAt = s.Timestamp
	}
	if strings.TrimSpace(s.EndedAt) == "" {
		s.EndedAt = s.Timestamp
	}

	type orderStats struct {
		delivered    int
		inProgress   int
		deleted      int
		replacements int
		unmatched    int
		failed       int
		latestAt     string
	}
	byList := make(map[int]orderStats)
	if strings.TrimSpace(s.RunID) != "" {
		for _, ord := range a.state.AutomateOrders {
			if ord.CycleID != s.RunID {
				continue
			}
			st := byList[ord.ListID]
			if isAutomateOrderActiveStatus(ord.Status) {
				st.inProgress++
			}
			switch strings.ToLower(strings.TrimSpace(ord.Status)) {
			case AutomateOrderStatusComplete:
				st.delivered++
			case AutomateOrderStatusCompleteUnmatched:
				st.delivered++
				st.unmatched++
			case AutomateOrderStatusDeleted:
				st.deleted++
			case AutomateOrderStatusFailed, AutomateOrderStatusUnavailable:
				st.failed++
			}
			if ord.ReplacedFromTMDBID > 0 {
				st.replacements++
			}
			refTime := ord.CompletedAt
			if strings.TrimSpace(refTime) == "" {
				refTime = ord.UpdatedAt
			}
			if refTime > st.latestAt {
				st.latestAt = refTime
			}
			byList[ord.ListID] = st
		}
	}

	totalDelivered := 0
	totalInProgress := 0
	totalDeleted := 0
	totalRep := 0
	totalUnmatched := 0
	totalFailed := 0
	totalOrdered := 0
	totalSkipped := 0
	anyListErr := false

	for i := range s.ListResults {
		lr := &s.ListResults[i]
		if lr.TargetCount == 0 {
			lr.TargetCount = lr.OrderedCount
		}
		if strings.TrimSpace(lr.StartedAt) == "" {
			lr.StartedAt = s.StartedAt
		}
		if strings.TrimSpace(lr.EndedAt) == "" {
			lr.EndedAt = s.EndedAt
		}
		if st, ok := byList[lr.ListID]; ok {
			if st.delivered > lr.DeliveredCount {
				lr.DeliveredCount = st.delivered
			}
			lr.InProgressCount = st.inProgress
			if st.deleted > lr.DeletedCount {
				lr.DeletedCount = st.deleted
			}
			if st.replacements > lr.ReplacementsCount {
				lr.ReplacementsCount = st.replacements
			}
			if st.unmatched > lr.UnmatchedCount {
				lr.UnmatchedCount = st.unmatched
			}
			if st.failed > lr.FailedCount {
				lr.FailedCount = st.failed
			}
			if st.latestAt != "" && st.latestAt > lr.EndedAt {
				lr.EndedAt = st.latestAt
			}
		} else {
			lr.InProgressCount = 0
		}
		lrHasErr := strings.TrimSpace(lr.Error) != ""
		if lrHasErr {
			anyListErr = true
		}
		lr.StatusTone = computeStatusTone(lrHasErr, lr.ReplacementsCount+lr.UnmatchedCount+lr.FailedCount, lr.DeliveredCount, lr.OrderedCount, lr.InProgressCount, "")
		totalOrdered += lr.OrderedCount
		totalSkipped += lr.SkippedInSilo + lr.SkippedInArr + lr.SkippedQuota + lr.SkippedSonarr + lr.SkippedInvalid + lr.SkippedUnreleased
		totalDelivered += lr.DeliveredCount
		totalInProgress += lr.InProgressCount
		totalDeleted += lr.DeletedCount
		totalRep += lr.ReplacementsCount
		totalUnmatched += lr.UnmatchedCount
		totalFailed += lr.FailedCount
		if lr.EndedAt > s.EndedAt {
			s.EndedAt = lr.EndedAt
		}
	}

	if len(s.ListResults) > 0 {
		s.TotalOrdered = totalOrdered
		s.TotalSkipped = totalSkipped
	}
	if totalDelivered > s.DeliveredCount {
		s.DeliveredCount = totalDelivered
	}
	s.InProgressCount = totalInProgress
	if totalDeleted > s.DeletedCount {
		s.DeletedCount = totalDeleted
	}
	if totalRep > s.ReplacementsCount {
		s.ReplacementsCount = totalRep
	}
	if totalUnmatched > s.UnmatchedCount {
		s.UnmatchedCount = totalUnmatched
	}
	if totalFailed > s.FailedCount {
		s.FailedCount = totalFailed
	}

	hasErr := strings.TrimSpace(s.Error) != "" || anyListErr || (s.FailedCount > 0 && s.DeliveredCount == 0 && s.TotalOrdered == 0)
	s.StatusTone = computeStatusTone(hasErr, s.ReplacementsCount+s.UnmatchedCount+s.FailedCount, s.DeliveredCount, s.TotalOrdered, s.InProgressCount, s.Notice)
}

func (a *App) recordAutomateRunSummaryLocked(s AutomateRunSummary, addToRecent bool) {
	a.recomputeAutomateRunSummaryStatsLocked(&s)
	a.state.LastAutomateRun = cloneAutomateRunSummary(&s)
	if !addToRecent {
		return
	}
	cp := *cloneAutomateRunSummary(&s)
	if strings.TrimSpace(cp.RunID) != "" {
		for i := range a.state.RecentAutomateRuns {
			if a.state.RecentAutomateRuns[i].RunID == cp.RunID {
				a.state.RecentAutomateRuns[i] = cp
				return
			}
		}
	}
	updated := make([]AutomateRunSummary, 0, len(a.state.RecentAutomateRuns)+1)
	updated = append(updated, cp)
	updated = append(updated, a.state.RecentAutomateRuns...)
	if len(updated) > MaxRecentAutomateRuns {
		updated = updated[:MaxRecentAutomateRuns]
	}
	a.state.RecentAutomateRuns = updated
}

func (a *App) refreshRecentAutomateRunStatsLocked(now time.Time) {
	if a.state.LastAutomateRun != nil {
		a.recomputeAutomateRunSummaryStatsLocked(a.state.LastAutomateRun)
	}
	for i := range a.state.RecentAutomateRuns {
		a.recomputeAutomateRunSummaryStatsLocked(&a.state.RecentAutomateRuns[i])
	}
	_ = now
}


func matchesAutomateEntryFilters(rule *ListSyncRule, entry mdblistEntry, resolvedYear int) (bool, string) {
	if rule == nil {
		return true, ""
	}
	if rule.AutomateMinVotes > 0 {
		votes := entryPopularityVotes(entry)
		if votes < int64(rule.AutomateMinVotes) {
			return false, fmt.Sprintf("votes %d < min %d", votes, rule.AutomateMinVotes)
		}
	}
	if rule.AutomateMinIMDb > 0 {
		imdbVal, ok := entryRatingValue(entry, "imdb")
		if !ok || imdbVal < rule.AutomateMinIMDb {
			return false, fmt.Sprintf("IMDb %.1f < min %.1f", imdbVal, rule.AutomateMinIMDb)
		}
	}
	y := resolvedYear
	if y <= 0 {
		y = entry.ReleaseYear
	}
	if y > 0 {
		if rule.AutomateYearMin > 0 && y < rule.AutomateYearMin {
			return false, fmt.Sprintf("year %d < min %d", y, rule.AutomateYearMin)
		}
		if rule.AutomateYearMax > 0 && y > rule.AutomateYearMax {
			return false, fmt.Sprintf("year %d > max %d", y, rule.AutomateYearMax)
		}
	}
	return true, ""
}

func resolveAutomateRuleTitle(rule *ListSyncRule, listMetaMap map[int]MDBListMeta) (string, MDBListMeta, bool) {
	meta, hasMeta := listMetaMap[rule.ListID]
	title := strings.TrimSpace(rule.CustomTitle)
	if title == "" && hasMeta {
		title = strings.TrimSpace(meta.Name)
	}
	if title == "" {
		if rule.ListID == WatchlistListID {
			title = "Watchlist"
		} else {
			title = fmt.Sprintf("MDBList #%d", rule.ListID)
		}
	}
	if !hasMeta {
		cat := "own"
		if rule.ListID == WatchlistListID {
			cat = "watchlist"
		}
		meta = MDBListMeta{ID: rule.ListID, Name: title, Category: cat}
	}
	return title, meta, hasMeta
}

func hasArrTag(tags []int, targetID int) bool {
	if targetID <= 0 {
		return false
	}
	for _, id := range tags {
		if id == targetID {
			return true
		}
	}
	return false
}

func isRadarrLookupReleased(lookup *radarrLookupMovie, entry mdblistEntry, now time.Time) bool {
	if lookup == nil {
		return false
	}
	if strings.ToLower(strings.TrimSpace(lookup.Status)) != "released" {
		return false
	}
	if strings.TrimSpace(entry.ReleaseDate) != "" {
		if ts, ok := parseFlexTime(entry.ReleaseDate); ok && ts.After(now.UTC().Add(24*time.Hour)) {
			return false
		}
	}
	return true
}

func (a *App) processAutomateMovieCandidate(
	ctx context.Context,
	trace *RunTrace,
	now time.Time,
	cycleID string,
	attempt int,
	replacedFromTMDBID int,
	rule *ListSyncRule,
	listName string,
	entry mdblistEntry,
	effProfileID int,
	effRootFolder string,
	radarrCfg ArrServerConfig,
	siloLookup siloMovieCatalogLookup,
	radarrByTMDB map[int]radarrMovieRecord,
	orderedThisCycle map[int]bool,
	nexusTagID *int,
	res *AutomateListRunResult,
	effectiveRemaining int,
) (handled bool, abortList bool) {
	if res.OrderedCount >= effectiveRemaining {
		return false, true
	}
	tmdbID := extractEntryTMDBID(entry)
	if tmdbID <= 0 {
		res.SkippedInvalid++
		return false, false
	}
	if _, inSilo := findMovieInSiloLookup(siloLookup, tmdbID, entry.IDs.IMDB, entry.Title, entry.ReleaseYear); inSilo {
		res.SkippedInSilo++
		trace.DebugVar("automate_skip_silo", map[string]any{
			"list_id": rule.ListID,
			"tmdb_id": tmdbID,
			"title":   entry.Title,
		}, "movie already exists in Silo catalog")
		return false, false
	}
	if existing, ok := radarrByTMDB[tmdbID]; ok {
		res.SkippedInArr++
		trace.DebugVar("automate_skip_radarr", map[string]any{
			"list_id":   rule.ListID,
			"tmdb_id":   tmdbID,
			"title":     existing.Title,
			"monitored": existing.Monitored,
		}, "movie already exists in Radarr library")
		return false, false
	}
	if orderedThisCycle[tmdbID] {
		res.SkippedInArr++
		return false, false
	}
	if a.eventStore != nil {
		if actOrd, err := a.eventStore.GetActiveOrderByMedia(ctx, "movie", tmdbID, 0, 0, 0); err == nil && actOrd != nil {
			res.SkippedInArr++
			return false, false
		}
	}
	a.mu.RLock()
	for _, cur := range a.state.AutomateOrders {
		if isAutomateOrderActiveStatus(cur.Status) && cur.TMDBID == tmdbID {
			a.mu.RUnlock()
			res.SkippedInArr++
			return false, false
		}
	}
	a.mu.RUnlock()
	if okFilter, filterReason := matchesAutomateEntryFilters(rule, entry, entry.ReleaseYear); !okFilter {
		res.SkippedInvalid++
		trace.Skip("Skipped movie by Automate filter", fmt.Sprintf("list=#%d tmdb=%d (%s): %s", rule.ListID, tmdbID, strings.TrimSpace(entry.Title), filterReason), map[string]any{
			"list_id": rule.ListID,
			"tmdb_id": tmdbID,
			"reason":  filterReason,
		})
		return false, false
	}
	a.mu.RLock()
	onCooldown := a.isTMDBOnUnavailableCooldownLocked(tmdbID, now)
	a.mu.RUnlock()
	if onCooldown {
		res.SkippedInvalid++
		trace.Skip("Skipped movie on unavailable cooldown", fmt.Sprintf("list=#%d tmdb=%d (%s)", rule.ListID, tmdbID, strings.TrimSpace(entry.Title)), map[string]any{
			"list_id": rule.ListID,
			"tmdb_id": tmdbID,
		})
		return false, false
	}

	lookup, err := a.lookupRadarrMovieByTMDB(ctx, trace, radarrCfg, tmdbID)
	if err != nil {
		res.SkippedInvalid++
		trace.Warn(fmt.Sprintf("Radarr lookup failed for '%s' (tmdb=%d)", strings.TrimSpace(entry.Title), tmdbID), err.Error())
		return false, false
	}

	canonTitle := strings.TrimSpace(lookup.Title)
	if canonTitle == "" {
		canonTitle = strings.TrimSpace(entry.Title)
	}
	canonYear := lookup.Year
	if canonYear <= 0 {
		canonYear = entry.ReleaseYear
	}
	relDate := resolveCandidateReleaseDate(entry, lookup)

	if okFilter, filterReason := matchesAutomateEntryFilters(rule, entry, canonYear); !okFilter {
		res.SkippedInvalid++
		trace.Skip("Skipped movie by Automate year/rating filter", fmt.Sprintf("list=#%d tmdb=%d (%s): %s", rule.ListID, tmdbID, canonTitle, filterReason), map[string]any{
			"list_id": rule.ListID,
			"tmdb_id": tmdbID,
			"reason":  filterReason,
		})
		return false, false
	}
	if _, inSiloCanon := findMovieInSiloLookup(siloLookup, tmdbID, entry.IDs.IMDB, canonTitle, canonYear); inSiloCanon {
		res.SkippedInSilo++
		return false, false
	}

	if !isRadarrLookupReleased(lookup, entry, now) {
		res.SkippedUnreleased++
		trace.Skip(
			"Skipped unreleased movie",
			fmt.Sprintf("%s [tmdb=%d, status=%q, release_date=%q]", formatMovieTitleYear(canonTitle, canonYear), tmdbID, lookup.Status, entry.ReleaseDate),
			map[string]any{
				"list_id":      rule.ListID,
				"tmdb_id":      tmdbID,
				"status":       lookup.Status,
				"release_date": entry.ReleaseDate,
			},
		)
		return false, false
	}

	if !radarrCfg.Enabled {
		res.Error = "Radarr is disabled"
		return false, true
	}

	if *nexusTagID == 0 {
		tagID, tagErr := a.ensureArrTag(ctx, trace, "Radarr", radarrCfg, AutomateTagLabel)
		if tagErr != nil {
			res.Error = tagErr.Error()
			trace.Error(fmt.Sprintf("Failed ensuring Radarr tag %q for list #%d", AutomateTagLabel, rule.ListID), tagErr.Error())
			return false, true
		}
		*nexusTagID = tagID
	}

	payload := radarrAddMoviePayload{
		Title:               canonTitle,
		Year:                canonYear,
		TMDBID:              tmdbID,
		TitleSlug:           strings.TrimSpace(lookup.TitleSlug),
		Images:              lookup.Images,
		QualityProfileID:    effProfileID,
		RootFolderPath:      effRootFolder,
		Monitored:           true,
		MinimumAvailability: "released",
		Tags:                []int{*nexusTagID},
		AddOptions: radarrAddOptions{
			SearchForMovie: true,
		},
	}
	trace.DebugVar("automate_live_movie_payload", map[string]any{
		"list_id":             rule.ListID,
		"title":               payload.Title,
		"year":                payload.Year,
		"tmdbId":              payload.TMDBID,
		"qualityProfileId":    payload.QualityProfileID,
		"rootFolderPath":      payload.RootFolderPath,
		"minimumAvailability": payload.MinimumAvailability,
		"tags":                payload.Tags,
		"searchForMovie":      payload.AddOptions.SearchForMovie,
	}, "submitting POST /api/v3/movie")

	var created radarrMovieRecord
	if postErr := a.arrPostJSON(ctx, trace, "Radarr", radarrCfg.URL, radarrCfg.APIKey, radarrCfg.AllowInsecureSSL, "/api/v3/movie", payload, &created); postErr != nil {
		res.Error = postErr.Error()
		trace.Error(fmt.Sprintf("Radarr add movie failed for '%s' (tmdb=%d)", formatMovieTitleYear(canonTitle, canonYear), tmdbID), postErr.Error())
		return false, false
	}

	if attempt < 1 {
		attempt = 1
	}
	nowStr := now.UTC().Format(time.RFC3339)
	detailMsg := fmt.Sprintf("Ordered via %s", NormalizeAutomateGetMode(rule.AutomateGetMode))
	kindMsg := "ordered"
	fillUpDelta := 0
	if replacedFromTMDBID > 0 {
		kindMsg = "replaced"
		detailMsg = fmt.Sprintf("Replacement order (replaced tmdb=%d)", replacedFromTMDBID)
		fillUpDelta = 1
	}
	newRec := AutomateOrderRecord{
		ListID:              rule.ListID,
		AutomateID:          rule.AutomateID,
		CycleID:             cycleID,
		OwnerTag:            AutomateTagLabel,
		MediaType:           "movie",
		Attempt:             attempt,
		ReplacedFromTMDBID:  replacedFromTMDBID,
		ReleaseDate:         relDate,
		Title:               canonTitle,
		Year:                canonYear,
		TMDBID:              tmdbID,
		IMDBID:              strings.TrimSpace(entry.IDs.IMDB),
		RadarrMovieID:       created.ID,
		Status:              AutomateOrderStatusSearching,
		StatusDetail:        fmt.Sprintf("Searching indexers for %s...", formatMovieTitleYear(canonTitle, canonYear)),
		ProgressPct:         0,
		OrderedAt:           nowStr,
		LastQueueProgressAt: nowStr,
		UpdatedAt:           nowStr,
	}
	statDelta := AutomateStatCounters{OrderedCount: 1, FillUpCount: fillUpDelta}
	savedRec, createdNew, ordErr := a.CreateOrAttachActiveOrder(ctx, cycleID, newRec, listName, statDelta, kindMsg, detailMsg, true)
	if ordErr != nil {
		res.Error = ordErr.Error()
		trace.Warn(fmt.Sprintf("Failed persisting order for %s", canonTitle), ordErr.Error())
		return false, false
	}
	if !createdNew {
		res.SkippedInArr++
		return false, false
	}
	newRec = savedRec
	a.mu.Lock()
	a.recordAutomateOrderLocked(rule.ListID, AutomateOrderEntry{
		TMDBID:    tmdbID,
		MediaType: "movie",
		Title:     canonTitle,
		Year:      canonYear,
		OrderedAt: nowStr,
		CycleID:   cycleID,
		Outcome:   AutomateOrderStatusSearching,
	}, now)
	a.mu.Unlock()
	_ = kindMsg
	_ = newRec
	a.wakeOrderMonitor()

	radarrByTMDB[tmdbID] = radarrMovieRecord{
		ID:        created.ID,
		Title:     canonTitle,
		Year:      canonYear,
		TMDBID:    tmdbID,
		Monitored: true,
		Tags:      []int{*nexusTagID},
	}
	orderedThisCycle[tmdbID] = true
	res.OrderedCount++
	res.QuotaUsed24h++
	res.OrderedTitles = append(res.OrderedTitles, formatMovieTitleYear(canonTitle, canonYear))
	trace.Step(
		fmt.Sprintf("Ordered '%s' via Radarr (list #%d, tmdb=%d)", formatMovieTitleYear(canonTitle, canonYear), rule.ListID, tmdbID),
		fmt.Sprintf("qualityProfileId=%d rootFolderPath=%s tag=%s searchForMovie=true", effProfileID, effRootFolder, AutomateTagLabel),
	)
	return true, res.OrderedCount >= effectiveRemaining
}

// PreviewAutomateCandidates returns up to 5 next eligible movie candidates for listID without executing orders.
func (a *App) PreviewAutomateCandidates(ctx context.Context, listID int, override *ListSyncRule) ([]AutomateCandidatePreview, error) {
	a.mu.RLock()
	baseRule := a.state.Rules[listID]
	var ruleCopy ListSyncRule
	if baseRule != nil {
		ruleCopy = *baseRule
	} else {
		ruleCopy = ListSyncRule{ListID: listID}
	}
	if override != nil {
		if strings.TrimSpace(override.AutomateGetMode) != "" {
			ruleCopy.AutomateGetMode = override.AutomateGetMode
		}
		if strings.TrimSpace(override.AutomateMedia) != "" {
			ruleCopy.AutomateMedia = override.AutomateMedia
		}
		if override.AutomateMinVotes >= 0 {
			ruleCopy.AutomateMinVotes = override.AutomateMinVotes
		}
		if override.AutomateMinIMDb >= 0 {
			ruleCopy.AutomateMinIMDb = override.AutomateMinIMDb
		}
		if override.AutomateYearMin >= 0 {
			ruleCopy.AutomateYearMin = override.AutomateYearMin
		}
		if override.AutomateYearMax >= 0 {
			ruleCopy.AutomateYearMax = override.AutomateYearMax
		}
	}
	listMetaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		listMetaMap[cl.ID] = cl
	}
	radarrCfg := a.state.Radarr
	now := a.nowUTCLocked()
	a.mu.RUnlock()

	_, meta, hasMeta := resolveAutomateRuleTitle(&ruleCopy, listMetaMap)
	effMedia := NormalizeAutomateMedia(ruleCopy.AutomateMedia, DefaultAutomateMediaForMeta(meta, hasMeta))
	sortOrder := resolveAutomateSortOrder(&ruleCopy)

	trace := a.StartRunTrace("AUTOMATE", "preview_candidates")
	items, _, err := a.fetchMDBListItemsForMetaSorted(ctx, meta, ruleCopy.MaxItems, sortOrder, "automate_preview")
	if err != nil {
		trace.Finish("Candidate preview failed fetching MDBList items", err)
		return nil, err
	}

	siloLookup, siloErr := a.buildSiloMovieCatalogLookup(ctx, trace)
	if siloErr != nil {
		siloLookup = siloMovieCatalogLookup{
			ByTMDB:      map[int]string{},
			ByIMDB:      map[string]string{},
			ByTitleYear: map[string]siloCatalogItem{},
		}
	}
	radarrByTMDB := map[int]radarrMovieRecord{}
	if radarrCfg.Enabled && NormalizeArrURL(radarrCfg.URL) != "" && strings.TrimSpace(radarrCfg.APIKey) != "" {
		if rIdx, rErr := a.fetchRadarrMovieIndex(ctx, trace, radarrCfg); rErr == nil {
			radarrByTMDB = rIdx
		}
	}

	out := make([]AutomateCandidatePreview, 0, 5)
	seen := make(map[int]bool)
	radarrLookups := 0
	for _, entry := range items {
		if len(out) >= 5 {
			break
		}
		mt := strings.ToLower(strings.TrimSpace(entry.MediaType))
		if mt != "movie" || effMedia == AutomateMediaShows {
			continue
		}
		tmdbID := extractEntryTMDBID(entry)
		if tmdbID <= 0 || seen[tmdbID] {
			continue
		}
		seen[tmdbID] = true
		if _, inSilo := findMovieInSiloLookup(siloLookup, tmdbID, entry.IDs.IMDB, entry.Title, entry.ReleaseYear); inSilo {
			continue
		}
		if _, inRadarr := radarrByTMDB[tmdbID]; inRadarr {
			continue
		}
		if okFilter, _ := matchesAutomateEntryFilters(&ruleCopy, entry, entry.ReleaseYear); !okFilter {
			continue
		}
		a.mu.RLock()
		onCooldown := a.isTMDBOnUnavailableCooldownLocked(tmdbID, now)
		a.mu.RUnlock()
		if onCooldown {
			continue
		}

		canonTitle := strings.TrimSpace(entry.Title)
		canonYear := entry.ReleaseYear
		if radarrCfg.Enabled && NormalizeArrURL(radarrCfg.URL) != "" && strings.TrimSpace(radarrCfg.APIKey) != "" && radarrLookups < 15 {
			radarrLookups++
			if lookup, lErr := a.lookupRadarrMovieByTMDB(ctx, trace, radarrCfg, tmdbID); lErr == nil && lookup != nil {
				if !isRadarrLookupReleased(lookup, entry, now) {
					continue
				}
				if strings.TrimSpace(lookup.Title) != "" {
					canonTitle = strings.TrimSpace(lookup.Title)
				}
				if lookup.Year > 0 {
					canonYear = lookup.Year
				}
			}
		}
		if okFilter, _ := matchesAutomateEntryFilters(&ruleCopy, entry, canonYear); !okFilter {
			continue
		}
		imdbVal, _ := entryRatingValue(entry, "imdb")
		out = append(out, AutomateCandidatePreview{
			TMDBID:      tmdbID,
			IMDBID:      strings.TrimSpace(entry.IDs.IMDB),
			Title:       canonTitle,
			Year:        canonYear,
			MediaType:   "movie",
			IMDbRating:  imdbVal,
			Votes:       entryPopularityVotes(entry),
			ReleaseDate: strings.TrimSpace(entry.ReleaseDate),
		})
	}
	trace.Finish(fmt.Sprintf("Previewed %d Automate candidates for list #%d", len(out), listID), nil)
	return out, nil
}

func (a *App) processAutomateSeriesCandidate(
	ctx context.Context,
	trace *RunTrace,
	now time.Time,
	rule *ListSyncRule,
	entry mdblistEntry,
	sonarrCfg ArrServerConfig,
	sonarrByTVDB map[int]sonarrSeriesRecord,
	nexusTagID *int,
) (bool, error) {
	if !automateSonarrExecutionEnabled {
		return false, errSonarrPausedInBeta
	}
	tvdbID := entry.IDs.TVDB
	if tvdbID <= 0 {
		tvdbID = entry.TVDBID
	}
	if tvdbID <= 0 {
		return false, fmt.Errorf("missing TVDB ID for series %q", entry.Title)
	}
	if _, exists := sonarrByTVDB[tvdbID]; exists {
		return false, nil
	}
	effProfileID, effRootFolder, err := resolveAutomateSeriesTarget(rule, sonarrCfg)
	if err != nil {
		return false, err
	}
	lookup, err := a.lookupSonarrSeriesByTVDB(ctx, trace, sonarrCfg, tvdbID)
	if err != nil {
		return false, err
	}
	if *nexusTagID == 0 {
		tagID, tagErr := a.ensureArrTag(ctx, trace, "Sonarr", sonarrCfg, AutomateTagLabel)
		if tagErr != nil {
			return false, tagErr
		}
		*nexusTagID = tagID
	}
	payload := sonarrAddSeriesPayload{
		Title:            lookup.Title,
		Year:             lookup.Year,
		TVDBID:           tvdbID,
		TitleSlug:        lookup.TitleSlug,
		Images:           lookup.Images,
		QualityProfileID: effProfileID,
		RootFolderPath:   effRootFolder,
		Monitored:        true,
		SeasonFolder:     true,
		Tags:             []int{*nexusTagID},
		AddOptions:       sonarrAddOptions{SearchForMissingEpisodes: true},
	}
	if err := a.arrPostJSON(ctx, trace, "Sonarr", sonarrCfg.URL, sonarrCfg.APIKey, sonarrCfg.AllowInsecureSSL, "/api/v3/series", payload, nil); err != nil {
		return false, err
	}
	a.mu.Lock()
	a.recordAutomateOrderLocked(rule.ListID, AutomateOrderEntry{
		TMDBID:    extractEntryTMDBID(entry),
		MediaType: "series",
		Title:     lookup.Title,
		Year:      lookup.Year,
		OrderedAt: now.UTC().Format(time.RFC3339),
	}, now)
	a.mu.Unlock()
	return true, nil
}

// executeAutomateListPass evaluates and orders movies (and gated Sonarr shows) for one list.
func (a *App) executeAutomateListPass(
	ctx context.Context,
	trace *RunTrace,
	now time.Time,
	trig string,
	cycleID string,
	rule *ListSyncRule,
	listMetaMap map[int]MDBListMeta,
	radarrCfg ArrServerConfig,
	sonarrCfg ArrServerConfig,
	siloLookup siloMovieCatalogLookup,
	radarrByTMDB map[int]radarrMovieRecord,
	sonarrByTVDB map[int]sonarrSeriesRecord,
	orderedThisCycle map[int]bool,
	radarrTagID *int,
	sonarrTagID *int,
	globalMovieLimit int,
	minFreeDiskGB int,
	maxOrderOverride int,
	attempt int,
	replacedFromTMDBID int,
) AutomateListRunResult {
	title, meta, hasMeta := resolveAutomateRuleTitle(rule, listMetaMap)
	dailyLimit := normalizeListDailyLimit(rule.AutomateDailyLimit)
	effMedia := NormalizeAutomateMedia(rule.AutomateMedia, DefaultAutomateMediaForMeta(meta, hasMeta))
	getMode := NormalizeAutomateGetMode(rule.AutomateGetMode)
	sortOrder := resolveAutomateSortOrder(rule)

	a.mu.Lock()
	a.pruneAutomateOrderHistoryLocked(now)
	a.pruneAutomateLifecycleLocked(now)
	used24h := a.CountEffectiveOrdersLocked(rule.ListID, now)
	globalUsed24h := a.countGlobalRecentAutomateOrdersLocked("movie", now)
	a.mu.Unlock()

	listRemaining := dailyLimit - used24h
	if listRemaining < 0 {
		listRemaining = 0
	}
	globalRemaining := globalMovieLimit - globalUsed24h
	if globalRemaining < 0 {
		globalRemaining = 0
	}
	effectiveRemaining := listRemaining
	if globalRemaining < effectiveRemaining {
		effectiveRemaining = globalRemaining
	}
	if maxOrderOverride > 0 && maxOrderOverride < effectiveRemaining {
		effectiveRemaining = maxOrderOverride
	}

	res := AutomateListRunResult{
		ListID:       rule.ListID,
		AutomateID:   rule.AutomateID,
		ListName:     title,
		QuotaUsed24h: used24h,
		DailyLimit:   dailyLimit,
	}

	effProfileID, effRootFolder, targetErr := resolveAutomateMovieTarget(rule, radarrCfg)
	if targetErr != nil {
		res.Error = targetErr.Error()
		trace.Error(fmt.Sprintf("Skipped Automate list #%d (%s): %s", rule.AutomateID, title, targetErr.Error()), "")
		return res
	}

	trace.DebugVar("automate_list_eval", map[string]any{
		"automate_id":         rule.AutomateID,
		"list_id":             rule.ListID,
		"list_name":           title,
		"priority":            normalizeAutomatePriority(rule.AutomatePriority),
		"automate_media":      effMedia,
		"automate_get_mode":   getMode,
		"sort_order":          sortOrder,
		"profile_id":          effProfileID,
		"root_folder":         effRootFolder,
		"used_24h":            used24h,
		"daily_limit":         dailyLimit,
		"global_used_24h":     globalUsed24h,
		"global_daily_limit":  globalMovieLimit,
		"effective_remaining": effectiveRemaining,
	}, "evaluating Automate list")

	if effectiveRemaining <= 0 {
		skipCode := "list_quota"
		reason := fmt.Sprintf("list quota reached (%d/%d)", used24h, dailyLimit)
		if globalRemaining <= 0 && listRemaining > 0 {
			skipCode = "global_quota"
			reason = fmt.Sprintf("global daily movie quota reached (%d/%d)", globalUsed24h, globalMovieLimit)
		}
		res.SkipReason = skipCode
		res.SkipDetail = reason
		trace.Skip("Quota cap reached before candidate scan", fmt.Sprintf("automate=#%d list=#%d (%s): %s", rule.AutomateID, rule.ListID, title, reason), map[string]any{
			"automate_id": rule.AutomateID,
			"list_id":     rule.ListID,
			"used_24h":    used24h,
			"daily_limit": dailyLimit,
		})
		a.mu.Lock()
		if a.state.AutomateListExhausted == nil {
			a.state.AutomateListExhausted = make(map[int]bool)
		}
		a.state.AutomateListExhausted[rule.ListID] = false
		a.mu.Unlock()
		return res
	}

	if rem, cd := a.serviceCooldownRemaining("radarr"); cd {
		res.SkipReason = "cooldown"
		res.SkipDetail = fmt.Sprintf("Radarr cooldown active (%ds remaining)", int(rem.Seconds()))
		return res
	}
	if minFreeDiskGB > 0 {
		diskOK, freeBytes, matchedPath, diskErr := a.checkRadarrDiskSpace(ctx, trace, radarrCfg, effRootFolder, minFreeDiskGB)
		if diskErr != nil {
			if isTransientContainerRestartErr(0, diskErr) {
				res.SkipReason = "cooldown"
				res.SkipDetail = "Radarr temporarily unreachable/restarting; deferring pass"
				return res
			}
			trace.Warn("Radarr disk space check failed cleanly; continuing", diskErr.Error())
		} else if !diskOK {
			freeGB := freeBytes / (1024 * 1024 * 1024)
			msg := fmt.Sprintf("Skipped ordering for %s: free disk space (%d GB on %s) is below %d GB guard", title, freeGB, matchedPath, minFreeDiskGB)
			res.Error = msg
			trace.Warn(msg, fmt.Sprintf("list=#%d min_free_disk_gb=%d", rule.ListID, minFreeDiskGB))
			a.mu.Lock()
			a.appendAutomateHistoryLocked(now, "blocked", rule.ListID, title, "", 0, 0, msg)
			a.mu.Unlock()
			if a.eventStore != nil {
				a.eventStore.RecordEvent(LedgerEvent{
					DedupeKey:   fmt.Sprintf("disk_guard:%d:%s", rule.ListID, now.UTC().Format("2006-01-02T15")),
					RunID:       cycleID,
					Module:      "nexus_automate",
					Provider:    "radarr",
					MediaType:   "movie",
					Category:    "quota",
					Severity:    "warn",
					ListID:      rule.ListID,
					ListName:    title,
					Summary:     msg,
					TimestampMs: now.UTC().UnixMilli(),
					StatsDelta:  &LedgerStatsDelta{WarningsCount: 1, QuotaStopCount: 1},
				})
			}
			return res
		}
	}

	items, _, fetchErr := a.fetchMDBListItemsForMetaSorted(ctx, meta, rule.MaxItems, sortOrder, trig)
	if fetchErr != nil {
		res.Error = fetchErr.Error()
		trace.Error(fmt.Sprintf("Failed fetching MDBList items for Automate #%d (%s)", rule.AutomateID, title), fetchErr.Error())
		return res
	}

	seenListTMDB := make(map[int]bool)
	for _, entry := range items {
		if res.OrderedCount >= effectiveRemaining {
			break
		}
		mt := strings.ToLower(strings.TrimSpace(entry.MediaType))
		if mt == "show" || mt == "series" {
			if effMedia == AutomateMediaMovies {
				continue
			}
			if !automateSonarrExecutionEnabled {
				res.SkippedSonarr++
				continue
			}
			if _, sErr := a.processAutomateSeriesCandidate(ctx, trace, now, rule, entry, sonarrCfg, sonarrByTVDB, sonarrTagID); sErr != nil {
				if errors.Is(sErr, errSonarrPausedInBeta) {
					res.SkippedSonarr++
				}
			}
			continue
		}
		if mt != "movie" || effMedia == AutomateMediaShows {
			continue
		}

		tmdbID := extractEntryTMDBID(entry)
		if tmdbID > 0 && seenListTMDB[tmdbID] {
			continue
		}
		if tmdbID > 0 {
			seenListTMDB[tmdbID] = true
		}

		_, abortList := a.processAutomateMovieCandidate(
			ctx,
			trace,
			now,
			cycleID,
			attempt,
			replacedFromTMDBID,
			rule,
			title,
			entry,
			effProfileID,
			effRootFolder,
			radarrCfg,
			siloLookup,
			radarrByTMDB,
			orderedThisCycle,
			radarrTagID,
			&res,
			effectiveRemaining,
		)
		if abortList || res.OrderedCount >= effectiveRemaining {
			break
		}
	}

	a.mu.Lock()
	if a.state.AutomateListExhausted == nil {
		a.state.AutomateListExhausted = make(map[int]bool)
	}
	if maxOrderOverride == 0 {
		if res.Error == "" && res.OrderedCount < effectiveRemaining {
			a.state.AutomateListExhausted[rule.ListID] = true
		} else {
			a.state.AutomateListExhausted[rule.ListID] = false
		}
	}
	a.mu.Unlock()

	if res.SkippedSonarr > 0 && !automateSonarrExecutionEnabled {
		trace.Skip(
			"Sonarr series automation paused in beta — movies-only focus",
			fmt.Sprintf("automate=#%d list=#%d (%s) skipped %d TV show item(s)", rule.AutomateID, rule.ListID, title, res.SkippedSonarr),
			map[string]any{
				"automate_id":      rule.AutomateID,
				"list_id":          rule.ListID,
				"skipped_tv_shows": res.SkippedSonarr,
			},
		)
	}

	listSkipped := res.SkippedInSilo + res.SkippedInArr + res.SkippedQuota + res.SkippedSonarr + res.SkippedInvalid + res.SkippedUnreleased
	if listSkipped > 0 {
		a.mu.Lock()
		a.recordAutomateStatEventLocked(now, rule.ListID, AutomateStatCounters{SkippedCount: listSkipped})
		a.mu.Unlock()
	}
	trace.EvalRule(
		fmt.Sprintf("automate:%d:list:%d", rule.AutomateID, rule.ListID),
		res.OrderedCount > 0,
		fmt.Sprintf("%s: ordered=%d skipped=%d (silo=%d radarr=%d quota=%d unreleased=%d sonarr_paused=%d)", title, res.OrderedCount, listSkipped, res.SkippedInSilo, res.SkippedInArr, res.SkippedQuota, res.SkippedUnreleased, res.SkippedSonarr),
		map[string]any{
			"automate_id":        rule.AutomateID,
			"list_id":            rule.ListID,
			"ordered":            res.OrderedCount,
			"skipped_silo":       res.SkippedInSilo,
			"skipped_radarr":     res.SkippedInArr,
			"skipped_quota":      res.SkippedQuota,
			"skipped_unreleased": res.SkippedUnreleased,
			"skipped_sonarr":     res.SkippedSonarr,
			"quota_used_24h":     res.QuotaUsed24h,
			"daily_limit":        res.DailyLimit,
		},
	)
	return res
}

// RunAutomateCycle executes the full Automate candidate evaluation and ordering pipeline.
// Movies (Radarr) are active and Sonarr series execution is gated off while automateSonarrExecutionEnabled is false.
func (a *App) RunAutomateCycle(ctx context.Context, trigger string) (AutomateRunSummary, error) {
	now := a.nowUTC()
	trig := strings.TrimSpace(trigger)
	if trig == "" {
		trig = "manual"
	}

	if !a.automateRunMu.TryLock() {
		err := fmt.Errorf("Automate cycle is already running")
		a.writeLog("WARN", "AUTOMATE", "Skipped Automate cycle because another Automate run is in progress", "trigger="+trig)
		return AutomateRunSummary{
			Timestamp:    now.Format(time.RFC3339),
			Trigger:      trig,
			SonarrPaused: !automateSonarrExecutionEnabled,
			Error:        err.Error(),
		}, err
	}
	defer a.automateRunMu.Unlock()

	if a.isInQuietHours(now) {
		a.mu.RLock()
		_, untilISO := a.getQuietHoursStatusLocked(now)
		tzLoc := resolveDateTimeLocation(a.effectiveTimezoneLocked())
		a.mu.RUnlock()
		untilStr := ""
		if untilT, ok := parseFlexTime(untilISO); ok {
			untilStr = untilT.In(tzLoc).Format("15:04")
		}
		notice := "Quiet Hours active — ordering paused"
		if untilStr != "" {
			notice = fmt.Sprintf("Quiet Hours active until %s — ordering paused", untilStr)
		}
		summary := AutomateRunSummary{
			Timestamp:    now.Format(time.RFC3339),
			Trigger:      trig,
			SonarrPaused: !automateSonarrExecutionEnabled,
			Notice:       notice,
		}
		a.writeLog("INFO", "AUTOMATE", "Automate ordering paused during Quiet Hours", "trigger="+trig)
		if a.eventStore != nil {
			qRunID := generateRunID("AUTOMATE", now)
			_ = a.eventStore.StartRunSync(ctx, LedgerRun{
				RunID:      qRunID,
				Module:     "nexus_automate",
				Provider:   "radarr",
				MediaType:  "movie",
				Trigger:    trig,
				Status:     "quiet_deferred",
				StatusTone: "ok",
				Summary:    notice,
				StartedAt:  now.UTC().UnixMilli(),
				FinishedAt: now.UTC().UnixMilli(),
			})
			a.eventStore.RecordEvent(LedgerEvent{
				DedupeKey:   fmt.Sprintf("quiet_hours:defer:%s", now.UTC().Format("2006-01-02T15")),
				RunID:       qRunID,
				Module:      "nexus_automate",
				Provider:    "radarr",
				MediaType:   "movie",
				Category:    "quiet_hours",
				Severity:    "info",
				Summary:     notice,
				TimestampMs: now.UTC().UnixMilli(),
			})
		}
		return summary, nil
	}

	trace := a.StartRunTrace("AUTOMATE", trig)
	trace.DebugVar("automate_sonarr_execution_enabled", automateSonarrExecutionEnabled, "Sonarr series automation gate")

	a.mu.RLock()
	var activeConfigured []*ListSyncRule
	var pendingSetup []*ListSyncRule
	for _, r := range a.state.Rules {
		if r == nil || !r.AutomateEnabled {
			continue
		}
		cp := *r
		if r.AutomateConfigured {
			activeConfigured = append(activeConfigured, &cp)
		} else {
			pendingSetup = append(pendingSetup, &cp)
		}
	}
	listMetaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		listMetaMap[cl.ID] = cl
	}
	radarrCfg := a.state.Radarr
	sonarrCfg := a.state.Sonarr
	automateCfg := normalizeAutomateGlobalConfig(a.state.AutomateConfig)
	a.mu.RUnlock()

	globalMovieLimit := normalizeGlobalDailyLimit(radarrCfg.GlobalDailyMovieLimit)
	minFreeDiskGB := DefaultMinFreeDiskGB
	if automateCfg.MinFreeDiskGB != nil {
		minFreeDiskGB = *automateCfg.MinFreeDiskGB
	}

	sort.Slice(activeConfigured, func(i, j int) bool {
		pi := normalizeAutomatePriority(activeConfigured[i].AutomatePriority)
		pj := normalizeAutomatePriority(activeConfigured[j].AutomatePriority)
		if pi != pj {
			return pi > pj
		}
		if activeConfigured[i].AutomateID != activeConfigured[j].AutomateID {
			return activeConfigured[i].AutomateID < activeConfigured[j].AutomateID
		}
		return activeConfigured[i].ListID < activeConfigured[j].ListID
	})
	sort.Slice(pendingSetup, func(i, j int) bool {
		if pendingSetup[i].AutomateID != pendingSetup[j].AutomateID {
			return pendingSetup[i].AutomateID < pendingSetup[j].AutomateID
		}
		return pendingSetup[i].ListID < pendingSetup[j].ListID
	})

	for _, r := range pendingSetup {
		trace.EvalRule(
			fmt.Sprintf("automate:%d:list:%d", r.AutomateID, r.ListID),
			false,
			"skipped: Automate rule is still Pending setup (automate_configured=false)",
			map[string]any{"automate_id": r.AutomateID, "list_id": r.ListID, "configured": false},
		)
	}

	summary := AutomateRunSummary{
		RunID:        trace.RunID(),
		Timestamp:    now.Format(time.RFC3339),
		StartedAt:    now.Format(time.RFC3339),
		EndedAt:      now.Format(time.RFC3339),
		Trigger:      trig,
		SonarrPaused: !automateSonarrExecutionEnabled,
	}
	if a.eventStore != nil {
		_ = a.eventStore.StartRunSync(ctx, LedgerRun{
			RunID:      summary.RunID,
			Module:     "nexus_automate",
			Provider:   "radarr",
			MediaType:  "movie",
			Trigger:    trig,
			Status:     "running",
			StatusTone: "active",
			TotalLists: len(activeConfigured),
			StartedAt:  now.UTC().UnixMilli(),
		})
	}

	saveSummary := func(s AutomateRunSummary, addToRecent bool) {
		endUTC := a.nowUTC()
		s.EndedAt = endUTC.Format(time.RFC3339)
		a.mu.Lock()
		a.recomputeAutomateRunSummaryStatsLocked(&s)
		if strings.TrimSpace(s.Notice) == "" && strings.TrimSpace(s.Error) == "" && len(s.ListResults) > 0 {
			if s.TotalOrdered > 0 {
				s.Notice = fmt.Sprintf("Ordered %d movie(s) across %d list(s)", s.TotalOrdered, len(s.ListResults))
			} else {
				s.Notice = summarizeZeroOrderedReason(s.ListResults)
			}
		}
		a.recordAutomateRunSummaryLocked(s, addToRecent)
		a.cacheEpoch++
		a.mu.Unlock()
		if a.eventStore != nil && strings.TrimSpace(s.RunID) != "" {
			st := "success"
			tone := "ok"
			if strings.TrimSpace(s.Error) != "" {
				st = "failed"
				tone = "err"
			} else if s.FailedCount > 0 || s.ReplacementsCount > 0 || s.UnmatchedCount > 0 {
				st = "warnings"
				tone = "warn"
			}
			runSummaryText := strings.TrimSpace(s.Notice)
			if runSummaryText == "" && strings.TrimSpace(s.Error) != "" {
				runSummaryText = strings.TrimSpace(s.Error)
			}
			a.eventStore.EnqueueRunFinish(LedgerRun{
				RunID:          s.RunID,
				Module:         "nexus_automate",
				Provider:       "radarr",
				MediaType:      "movie",
				Trigger:        s.Trigger,
				Status:         st,
				StatusTone:     tone,
				TotalLists:     len(s.ListResults),
				OrderedCount:   s.TotalOrdered,
				DeliveredCount: s.DeliveredCount,
				SkippedCount:   s.TotalSkipped,
				FailedCount:    s.FailedCount,
				DeletedCount:   s.DeletedCount,
				Summary:        runSummaryText,
				ErrorDetail:    s.Error,
				StartedAt:      now.UTC().UnixMilli(),
				FinishedAt:     endUTC.UTC().UnixMilli(),
				DurationMs:     endUTC.UTC().Sub(now.UTC()).Milliseconds(),
			})
		}
	}

	if len(activeConfigured) == 0 {
		trace.Step("No active configured Automate rules to process", "")
		saveSummary(summary, false)
		trace.Finish("Automate cycle completed (0 active rules)", nil)
		return summary, nil
	}

	if failSafe := a.EvaluateAndApplyFailSafe(ctx, "automate_cycle_"+trig); failSafe.Active {
		err := fmt.Errorf("%s", failSafe.Reason)
		summary.Error = err.Error()
		summary.Notice = failSafe.Reason
		trace.Warn("Automate cycle paused by Fail-Safe Inactive Mode", failSafe.Reason)
		saveSummary(summary, true)
		trace.Finish("Automate cycle paused (Fail-Safe Inactive Mode)", err)
		return summary, err
	}

	if !radarrCfg.Enabled || NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" {
		err := fmt.Errorf("Radarr must be enabled with a valid URL and API key in Automate → Config")
		summary.Error = err.Error()
		trace.Error("Radarr is not enabled or configured", err.Error())
		saveSummary(summary, true)
		trace.Finish("Automate cycle aborted: Radarr not configured", err)
		return summary, err
	}

	siloLookup, siloErr := a.buildSiloMovieCatalogLookup(ctx, trace)
	if siloErr != nil {
		summary.Error = siloErr.Error()
		trace.Error("Failed indexing Silo catalog for Automate duplicate protection", siloErr.Error())
		saveSummary(summary, true)
		trace.Finish("Automate cycle aborted: Silo catalog error", siloErr)
		return summary, siloErr
	}
	trace.DebugVar("automate_silo_movies_indexed", len(siloLookup.ByTMDB), "movies already present in Silo catalog")

	radarrByTMDB, radErr := a.fetchRadarrMovieIndex(ctx, trace, radarrCfg)
	if radErr != nil {
		summary.Error = radErr.Error()
		trace.Error("Failed indexing Radarr movie library", radErr.Error())
		saveSummary(summary, true)
		trace.Finish("Automate cycle aborted: Radarr library error", radErr)
		return summary, radErr
	}
	trace.DebugVar("automate_radarr_movies_indexed", len(radarrByTMDB), "movies indexed from Radarr (monitored + unmonitored)")

	var sonarrByTVDB map[int]sonarrSeriesRecord
	if automateSonarrExecutionEnabled && sonarrCfg.Enabled && NormalizeArrURL(sonarrCfg.URL) != "" && strings.TrimSpace(sonarrCfg.APIKey) != "" {
		if sIdx, sErr := a.fetchSonarrSeriesIndex(ctx, trace, sonarrCfg); sErr == nil {
			sonarrByTVDB = sIdx
		} else {
			trace.Warn("Failed indexing Sonarr series library", sErr.Error())
		}
	}

	orderedMoviesThisCycle := make(map[int]bool)
	radarrTagID := 0
	sonarrTagID := 0

	for _, rule := range activeConfigured {
		a.mu.Lock()
		if a.state.AutomatePacer.ActiveCycleReplacements == nil {
			a.state.AutomatePacer.ActiveCycleReplacements = make(map[string]int)
		}
		a.state.AutomatePacer.ActiveCycleReplacements[strconv.Itoa(rule.ListID)] = 0
		a.mu.Unlock()
		listStartedAt := a.nowUTC()
		res := a.executeAutomateListPass(
			ctx, trace, now, trig, summary.RunID,
			rule, listMetaMap, radarrCfg, sonarrCfg,
			siloLookup, radarrByTMDB, sonarrByTVDB,
			orderedMoviesThisCycle, &radarrTagID, &sonarrTagID,
			globalMovieLimit, minFreeDiskGB,
			0, 1, 0,
		)
		res.StartedAt = listStartedAt.UTC().Format(time.RFC3339)
		res.EndedAt = a.nowUTC().UTC().Format(time.RFC3339)
		res.TargetCount = res.OrderedCount
		listSkipped := res.SkippedInSilo + res.SkippedInArr + res.SkippedQuota + res.SkippedSonarr + res.SkippedInvalid + res.SkippedUnreleased
		summary.TotalOrdered += res.OrderedCount
		summary.TotalSkipped += listSkipped
		summary.ListResults = append(summary.ListResults, res)
	}

	if summary.TotalOrdered == 0 && len(summary.ListResults) > 0 {
		summary.Notice = summarizeZeroOrderedReason(summary.ListResults)
	}

	if strings.EqualFold(trig, "manual") {
		detailMsg := fmt.Sprintf("Manual run completed — ordered %d title(s) across %d list(s)", summary.TotalOrdered, len(summary.ListResults))
		if summary.TotalOrdered == 0 {
			if strings.TrimSpace(summary.Notice) != "" {
				detailMsg = fmt.Sprintf("Manual run completed — %s", summary.Notice)
			} else {
				detailMsg = "Manual run completed — 0 new titles (all rules & quotas satisfied)"
			}
		}
		a.mu.Lock()
		a.appendAutomateHistoryLocked(now, "run", 0, "Manual Run", "", 0, 0, detailMsg)
		a.mu.Unlock()
	}

	saveSummary(summary, true)
	trace.Finish(
		fmt.Sprintf("Automate cycle completed: %d movie(s) across %d list(s), %d skipped", summary.TotalOrdered, len(summary.ListResults), summary.TotalSkipped),
		nil,
	)
	return summary, nil
}

func summarizeZeroOrderedReason(results []AutomateListRunResult) string {
	var hasGlobal, hasListQuota bool
	var quotaDetail, errDetail string
	for _, lr := range results {
		switch lr.SkipReason {
		case "global_quota":
			hasGlobal = true
			if quotaDetail == "" {
				quotaDetail = lr.SkipDetail
			}
		case "list_quota":
			hasListQuota = true
			if quotaDetail == "" {
				quotaDetail = lr.SkipDetail
			}
		}
		if errDetail == "" && strings.TrimSpace(lr.Error) != "" {
			errDetail = strings.TrimSpace(lr.Error)
		}
	}
	if hasGlobal && !hasListQuota {
		return fmt.Sprintf("0 orders placed: %s", quotaDetail)
	}
	if hasListQuota && !hasGlobal {
		if len(results) == 1 && quotaDetail != "" {
			return fmt.Sprintf("0 orders placed: %s", quotaDetail)
		}
		return "0 orders placed: all active lists have reached their 24h daily quota"
	}
	if hasGlobal && hasListQuota {
		return "0 orders placed: 24h global/list quotas reached"
	}
	if errDetail != "" {
		return fmt.Sprintf("0 orders placed: %s", errDetail)
	}
	return "0 orders placed: no eligible candidates (already in Silo/Radarr, unreleased, or on cooldown)"
}

// runAutomateSingleList executes an Automate pass for a single list (used by Track 2 Smart Pacer and Fill-Up engine).
func (a *App) runAutomateSingleList(ctx context.Context, listID int, trigger string, cycleID string, maxOrderOverride int, attempt int, replacedFromTMDBID int) (AutomateListRunResult, error) {
	now := a.nowUTC()

	a.automateRunMu.Lock()
	defer a.automateRunMu.Unlock()

	if a.isInQuietHours(now) {
		return AutomateListRunResult{ListID: listID, SkipReason: "quiet_hours", SkipDetail: "Quiet Hours active"}, nil
	}
	if failSafe := a.EvaluateAndApplyFailSafe(ctx, "automate_single_"+trigger); failSafe.Active {
		return AutomateListRunResult{ListID: listID, SkipReason: "fail_safe", SkipDetail: failSafe.Reason}, fmt.Errorf("%s", failSafe.Reason)
	}

	a.mu.RLock()
	rulePtr := a.state.Rules[listID]
	if rulePtr == nil || !rulePtr.AutomateEnabled || !rulePtr.AutomateConfigured {
		a.mu.RUnlock()
		return AutomateListRunResult{ListID: listID}, fmt.Errorf("list #%d is not Automate-enabled and configured", listID)
	}
	ruleCopy := *rulePtr
	listMetaMap := make(map[int]MDBListMeta, len(a.state.CachedLists))
	for _, cl := range a.state.CachedLists {
		listMetaMap[cl.ID] = cl
	}
	radarrCfg := a.state.Radarr
	sonarrCfg := a.state.Sonarr
	automateCfg := normalizeAutomateGlobalConfig(a.state.AutomateConfig)
	a.mu.RUnlock()

	if !radarrCfg.Enabled || NormalizeArrURL(radarrCfg.URL) == "" || strings.TrimSpace(radarrCfg.APIKey) == "" {
		return AutomateListRunResult{ListID: listID}, fmt.Errorf("Radarr is not enabled or configured")
	}

	trace := a.StartRunTrace("AUTOMATE", trigger)
	if strings.TrimSpace(cycleID) == "" {
		cycleID = trace.RunID()
	}
	if a.eventStore != nil {
		_ = a.eventStore.StartRunSync(ctx, LedgerRun{
			RunID:      cycleID,
			Module:     "nexus_automate",
			Provider:   "radarr",
			MediaType:  "movie",
			Trigger:    trigger,
			Status:     "running",
			StatusTone: "active",
			ListID:     listID,
			TotalLists: 1,
			StartedAt:  now.UTC().UnixMilli(),
		})
	}

	siloLookup, siloErr := a.buildSiloMovieCatalogLookup(ctx, trace)
	if siloErr != nil {
		trace.Finish("Automate single-list failed indexing Silo catalog", siloErr)
		return AutomateListRunResult{ListID: listID, Error: siloErr.Error()}, siloErr
	}
	radarrByTMDB, radErr := a.fetchRadarrMovieIndex(ctx, trace, radarrCfg)
	if radErr != nil {
		trace.Finish("Automate single-list failed indexing Radarr library", radErr)
		return AutomateListRunResult{ListID: listID, Error: radErr.Error()}, radErr
	}
	var sonarrByTVDB map[int]sonarrSeriesRecord
	if automateSonarrExecutionEnabled && sonarrCfg.Enabled && NormalizeArrURL(sonarrCfg.URL) != "" && strings.TrimSpace(sonarrCfg.APIKey) != "" {
		if sIdx, sErr := a.fetchSonarrSeriesIndex(ctx, trace, sonarrCfg); sErr == nil {
			sonarrByTVDB = sIdx
		}
	}

	globalMovieLimit := normalizeGlobalDailyLimit(radarrCfg.GlobalDailyMovieLimit)
	minFreeDiskGB := DefaultMinFreeDiskGB
	if automateCfg.MinFreeDiskGB != nil {
		minFreeDiskGB = *automateCfg.MinFreeDiskGB
	}
	orderedMoviesThisCycle := make(map[int]bool)
	radarrTagID := 0
	sonarrTagID := 0

	res := a.executeAutomateListPass(
		ctx, trace, now, trigger, cycleID,
		&ruleCopy, listMetaMap, radarrCfg, sonarrCfg,
		siloLookup, radarrByTMDB, sonarrByTVDB,
		orderedMoviesThisCycle, &radarrTagID, &sonarrTagID,
		globalMovieLimit, minFreeDiskGB,
		maxOrderOverride, attempt, replacedFromTMDBID,
	)
	endedAt := a.nowUTC()
	res.StartedAt = now.UTC().Format(time.RFC3339)
	res.EndedAt = endedAt.UTC().Format(time.RFC3339)
	res.TargetCount = res.OrderedCount

	a.mu.Lock()
	if trigger == "fillup" && a.state.LastAutomateRun != nil && a.state.LastAutomateRun.RunID == cycleID {
		s := cloneAutomateRunSummary(a.state.LastAutomateRun)
		s.Timestamp = endedAt.Format(time.RFC3339)
		s.EndedAt = endedAt.Format(time.RFC3339)
		s.Trigger = trigger
		replacedIdx := -1
		for i := range s.ListResults {
			if s.ListResults[i].ListID == listID {
				replacedIdx = i
				break
			}
		}
		if replacedIdx >= 0 {
			prev := s.ListResults[replacedIdx]
			merged := res
			merged.OrderedCount = prev.OrderedCount + res.OrderedCount
			if prev.TargetCount > merged.TargetCount {
				merged.TargetCount = prev.TargetCount
			}
			if len(prev.OrderedTitles) > 0 {
				combined := append([]string(nil), prev.OrderedTitles...)
				combined = append(combined, res.OrderedTitles...)
				merged.OrderedTitles = combined
			}
			merged.SkippedInSilo += prev.SkippedInSilo
			merged.SkippedInArr += prev.SkippedInArr
			merged.SkippedQuota += prev.SkippedQuota
			merged.SkippedSonarr += prev.SkippedSonarr
			merged.SkippedInvalid += prev.SkippedInvalid
			merged.SkippedUnreleased += prev.SkippedUnreleased
			if prev.StartedAt != "" {
				merged.StartedAt = prev.StartedAt
			}
			s.ListResults[replacedIdx] = merged
		} else {
			s.ListResults = append(s.ListResults, res)
		}
		a.recordAutomateRunSummaryLocked(*s, true)
	} else {
		runSum := AutomateRunSummary{
			RunID:        cycleID,
			Timestamp:    endedAt.Format(time.RFC3339),
			StartedAt:    now.UTC().Format(time.RFC3339),
			EndedAt:      endedAt.UTC().Format(time.RFC3339),
			Trigger:      trigger,
			SonarrPaused: !automateSonarrExecutionEnabled,
			ListResults:  []AutomateListRunResult{res},
		}
		a.recordAutomateRunSummaryLocked(runSum, true)
	}
	a.cacheEpoch++
	a.mu.Unlock()

	if a.eventStore != nil {
		st := "success"
		tone := "ok"
		if strings.TrimSpace(res.Error) != "" {
			st = "failed"
			tone = "err"
		}
		singleSummary := fmt.Sprintf("Ordered %d movie(s) for %s", res.OrderedCount, res.ListName)
		if res.OrderedCount == 0 {
			if strings.TrimSpace(res.SkipDetail) != "" {
				singleSummary = fmt.Sprintf("0 orders placed for %s: %s", res.ListName, res.SkipDetail)
			} else if strings.TrimSpace(res.Error) != "" {
				singleSummary = res.Error
			} else {
				singleSummary = fmt.Sprintf("Checked %s — no new eligible candidates", res.ListName)
			}
		}
		a.eventStore.EnqueueRunFinish(LedgerRun{
			RunID:        cycleID,
			Module:       "nexus_automate",
			Provider:     "radarr",
			MediaType:    "movie",
			Trigger:      trigger,
			Status:       st,
			StatusTone:   tone,
			ListID:       listID,
			ListName:     res.ListName,
			TotalLists:   1,
			OrderedCount: res.OrderedCount,
			SkippedCount: res.SkippedInSilo + res.SkippedInArr + res.SkippedQuota + res.SkippedSonarr + res.SkippedInvalid + res.SkippedUnreleased,
			Summary:      singleSummary,
			ErrorDetail:  res.Error,
			StartedAt:    now.UTC().UnixMilli(),
			FinishedAt:   endedAt.UTC().UnixMilli(),
			DurationMs:   endedAt.UTC().Sub(now.UTC()).Milliseconds(),
		})
	}

	trace.Finish(fmt.Sprintf("Automate single-list pass (%s) completed for #%d: ordered=%d", trigger, listID, res.OrderedCount), nil)
	return res, nil
}

