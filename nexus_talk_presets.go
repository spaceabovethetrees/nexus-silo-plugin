package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

func newNexusTalkShortID(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

func parseRadarrTimeLeft(raw string) (time.Duration, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	// Format from Radarr queue is typically "HH:MM:SS" or "D.HH:MM:SS" or "MM:SS"
	days := 0
	if dotIdx := strings.Index(s, "."); dotIdx > 0 {
		if d, err := strconv.Atoi(s[:dotIdx]); err == nil && d >= 0 {
			days = d
			s = s[dotIdx+1:]
		}
	}
	parts := strings.Split(s, ":")
	if len(parts) == 3 {
		h, eh := strconv.Atoi(parts[0])
		m, em := strconv.Atoi(parts[1])
		sec, es := strconv.Atoi(parts[2])
		if eh == nil && em == nil && es == nil {
			return time.Duration(days)*24*time.Hour + time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(sec)*time.Second, true
		}
	} else if len(parts) == 2 {
		m, em := strconv.Atoi(parts[0])
		sec, es := strconv.Atoi(parts[1])
		if em == nil && es == nil {
			return time.Duration(m)*time.Minute + time.Duration(sec)*time.Second, true
		}
	}
	return 0, false
}

// ComputeOrderDeliveryETALocal calculates the estimated local wall-clock delivery time (HH:MM)
// from live Radarr queue timeleft or measured download rate after ~1 minute of downloading.
func ComputeOrderDeliveryETALocal(now time.Time, dlStartedAt time.Time, progressPct float64, timeLeft string, loc *time.Location) (string, bool) {
	if loc == nil {
		loc = time.Local
	}
	if d, ok := parseRadarrTimeLeft(timeLeft); ok && d > 0 {
		return now.Add(d).In(loc).Format("15:04"), true
	}
	if !dlStartedAt.IsZero() && progressPct > 0.5 && progressPct < 100.0 {
		elapsed := now.Sub(dlStartedAt)
		if elapsed > 0 {
			remSec := elapsed.Seconds() * (100.0 - progressPct) / progressPct
			if remSec > 0 && remSec < 7*24*3600 {
				return now.Add(time.Duration(remSec * float64(time.Second))).In(loc).Format("15:04"), true
			}
		}
	}
	return "", false
}

func formatBytesCompactGB(b int64) string {
	if b <= 0 {
		return ""
	}
	gb := float64(b) / (1024 * 1024 * 1024)
	if gb >= 1.0 {
		return fmt.Sprintf("%.1f GB", gb)
	}
	mb := float64(b) / (1024 * 1024)
	return fmt.Sprintf("%.0f MB", mb)
}

func formatMinutesOrDuration(d time.Duration) string {
	if d < time.Minute {
		s := int(d.Seconds())
		if s < 1 {
			s = 1
		}
		return fmt.Sprintf("%ds", s)
	}
	m := int(d.Minutes() + 0.5)
	if m < 60 {
		return fmt.Sprintf("%dm", m)
	}
	h := m / 60
	rem := m % 60
	if rem == 0 {
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh %dm", h, rem)
}

func extractPosterFromRadarrLookup(lm *radarrLookupMovie) string {
	if lm == nil {
		return ""
	}
	if strings.TrimSpace(lm.RemotePoster) != "" {
		return strings.TrimSpace(lm.RemotePoster)
	}
	if len(lm.Images) > 0 {
		var imgs []struct {
			CoverType string `json:"coverType"`
			RemoteURL string `json:"remoteUrl"`
			URL       string `json:"url"`
		}
		if json.Unmarshal(lm.Images, &imgs) == nil {
			for _, im := range imgs {
				if strings.EqualFold(im.CoverType, "poster") {
					if strings.HasPrefix(im.RemoteURL, "http") {
						return im.RemoteURL
					}
					if strings.HasPrefix(im.URL, "http") {
						return im.URL
					}
				}
			}
		}
	}
	return ""
}

func extractRatingFromRadarrLookup(lm *radarrLookupMovie) float64 {
	if lm == nil || len(lm.Ratings) == 0 {
		return 0
	}
	var ratings map[string]struct {
		Value float64 `json:"value"`
	}
	if json.Unmarshal(lm.Ratings, &ratings) == nil {
		if r, ok := ratings["imdb"]; ok && r.Value > 0 {
			return r.Value
		}
		if r, ok := ratings["tmdb"]; ok && r.Value > 0 {
			return r.Value
		}
	}
	return 0
}

// --- Preset Management (up to 10 Presets) ---

// SaveNexusTalkPreset creates or updates one of up to 10 Nexus Talk presets.
// In "custom" mode, creates or updates the dedicated "Nexus Talk - <Name>" Quality Profile in Radarr.
func (a *App) SaveNexusTalkPreset(ctx context.Context, incoming NexusTalkPreset) (NexusTalkPreset, error) {
	name := strings.TrimSpace(incoming.Name)
	if name == "" {
		return NexusTalkPreset{}, fmt.Errorf("preset name is required")
	}
	if len([]rune(name)) > 40 {
		name = string([]rune(name)[:40])
	}
	mode := strings.ToLower(strings.TrimSpace(incoming.ProfileMode))
	if mode != "custom" {
		mode = "existing"
	}

	a.mu.RLock()
	radarrCfg := a.state.Radarr
	existingCount := len(a.state.NexusTalk.Presets)
	var prevPreset *NexusTalkPreset
	for i := range a.state.NexusTalk.Presets {
		if incoming.ID != "" && a.state.NexusTalk.Presets[i].ID == incoming.ID {
			cp := a.state.NexusTalk.Presets[i]
			prevPreset = &cp
			break
		}
	}
	a.mu.RUnlock()

	if prevPreset == nil && existingCount >= MaxNexusTalkPresets {
		return NexusTalkPreset{}, fmt.Errorf("maximum of %d Nexus Talk presets reached", MaxNexusTalkPresets)
	}

	rootFolder := strings.TrimSpace(incoming.RootFolder)
	if rootFolder == "" {
		rootFolder = strings.TrimSpace(radarrCfg.DefaultRootFolder)
	}

	out := NexusTalkPreset{
		ID:                strings.TrimSpace(incoming.ID),
		Name:              name,
		RootFolder:        rootFolder,
		ProfileMode:       mode,
		RadarrProfileID:   incoming.RadarrProfileID,
		RadarrProfileName: strings.TrimSpace(incoming.RadarrProfileName),
		MinQuality:        strings.TrimSpace(incoming.MinQuality),
		MaxQuality:        strings.TrimSpace(incoming.MaxQuality),
		AllowUpgrades:     incoming.AllowUpgrades,
		CopyFromProfileID: incoming.CopyFromProfileID,
		SonarrProfileID:   incoming.SonarrProfileID,
		SonarrRootFolder:  strings.TrimSpace(incoming.SonarrRootFolder),
	}
	if out.ID == "" {
		out.ID = newNexusTalkShortID("preset")
	}

	if mode == "custom" {
		if out.MinQuality == "" || out.MaxQuality == "" {
			return NexusTalkPreset{}, fmt.Errorf("min_quality and max_quality are required for custom presets")
		}
		existingProfileID := 0
		if prevPreset != nil && prevPreset.ProfileMode == "custom" {
			existingProfileID = prevPreset.RadarrProfileID
		}
		trace := a.StartRunTrace("NEXUS_TALK", "preset_profile_build", false)
		built, err := a.buildOrUpdateNamedRadarrProfile(ctx, trace, "Nexus Talk - "+out.Name, existingProfileID, RadarrProfileBuildRequest{
			MinQuality:        out.MinQuality,
			MaxQuality:        out.MaxQuality,
			AllowUpgrades:     out.AllowUpgrades,
			CopyFromProfileID: out.CopyFromProfileID,
		})
		if err != nil {
			trace.Finish("Failed building custom Nexus Talk Radarr profile", err)
			return NexusTalkPreset{}, err
		}
		trace.Finish(fmt.Sprintf("Saved Radarr quality profile %q (id=%d)", built.Name, built.ID), nil)
		out.RadarrProfileID = built.ID
		out.RadarrProfileName = built.Name
	} else {
		if out.RadarrProfileID <= 0 {
			out.RadarrProfileID = radarrCfg.DefaultQualityProfileID
		}
		if out.RadarrProfileID <= 0 {
			return NexusTalkPreset{}, fmt.Errorf("select a Radarr Quality Profile")
		}
		if probe := a.getArrProbeResult("radarr"); probe != nil {
			for _, qp := range probe.QualityProfiles {
				if qp.ID == out.RadarrProfileID {
					out.RadarrProfileName = qp.Name
					break
				}
			}
		}
	}

	a.mu.Lock()
	replaced := false
	for i := range a.state.NexusTalk.Presets {
		if a.state.NexusTalk.Presets[i].ID == out.ID {
			out.Order = i + 1
			a.state.NexusTalk.Presets[i] = out
			replaced = true
			break
		}
	}
	if !replaced {
		out.Order = len(a.state.NexusTalk.Presets) + 1
		a.state.NexusTalk.Presets = append(a.state.NexusTalk.Presets, out)
	}
	if a.state.NexusTalk.DefaultPresetID == "" {
		a.state.NexusTalk.DefaultPresetID = out.ID
	}
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()

	a.writeLog("INFO", "NEXUS_TALK", fmt.Sprintf("Saved Nexus Talk preset %q (mode=%s, profile_id=%d, root=%s)", out.Name, out.ProfileMode, out.RadarrProfileID, out.RootFolder), "")
	return out, nil
}

// DeleteNexusTalkPreset removes a preset and cleans up its "Nexus Talk - <Name>" Radarr profile if unused.
func (a *App) DeleteNexusTalkPreset(ctx context.Context, presetID string) (bool, string, error) {
	id := strings.TrimSpace(presetID)
	if id == "" {
		return false, "", fmt.Errorf("preset id is required")
	}
	a.mu.Lock()
	var removed *NexusTalkPreset
	kept := make([]NexusTalkPreset, 0, len(a.state.NexusTalk.Presets))
	for _, p := range a.state.NexusTalk.Presets {
		if p.ID == id {
			cp := p
			removed = &cp
			continue
		}
		p.Order = len(kept) + 1
		kept = append(kept, p)
	}
	if removed == nil {
		a.mu.Unlock()
		return false, "", fmt.Errorf("preset %q not found", id)
	}
	a.state.NexusTalk.Presets = kept
	if a.state.NexusTalk.DefaultPresetID == id {
		if len(kept) > 0 {
			a.state.NexusTalk.DefaultPresetID = kept[0].ID
		} else {
			a.state.NexusTalk.DefaultPresetID = ""
		}
	}
	a.cacheEpoch++
	_ = a.saveStateLocked()
	a.mu.Unlock()

	var profileDeleted bool
	var skipReason string
	if removed.ProfileMode == "custom" && removed.RadarrProfileID > 0 {
		trace := a.StartRunTrace("NEXUS_TALK", "preset_profile_cleanup", false)
		delOK, reason, err := a.DeleteRadarrQualityProfileIfUnused(ctx, trace, removed.RadarrProfileID, id)
		profileDeleted = delOK
		skipReason = reason
		if err != nil {
			trace.Warn("Failed deleting unused Nexus Talk Radarr profile", err.Error())
		}
		trace.Finish("Preset deletion cleanup complete", nil)
	}
	a.writeLog("INFO", "NEXUS_TALK", fmt.Sprintf("Deleted Nexus Talk preset %q (radarr_profile_deleted=%v, note=%s)", removed.Name, profileDeleted, skipReason), "")
	return profileDeleted, skipReason, nil
}

// ReorderNexusTalkPresets reorders presets according to the ordered ID list.
func (a *App) ReorderNexusTalkPresets(ids []string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	byID := make(map[string]NexusTalkPreset, len(a.state.NexusTalk.Presets))
	for _, p := range a.state.NexusTalk.Presets {
		byID[p.ID] = p
	}
	var reordered []NexusTalkPreset
	seen := make(map[string]bool)
	for _, id := range ids {
		if p, ok := byID[id]; ok && !seen[id] {
			seen[id] = true
			p.Order = len(reordered) + 1
			reordered = append(reordered, p)
		}
	}
	for _, p := range a.state.NexusTalk.Presets {
		if !seen[p.ID] {
			p.Order = len(reordered) + 1
			reordered = append(reordered, p)
		}
	}
	a.state.NexusTalk.Presets = reordered
	a.cacheEpoch++
	return a.saveStateLocked()
}

func (a *App) resolveJustDownloadTargetLocked() (profileID int, rootFolder string, preset *NexusTalkPreset, err error) {
	radarrCfg := a.state.Radarr
	presets := a.state.NexusTalk.Presets
	var chosen *NexusTalkPreset
	if a.state.NexusTalk.DefaultPresetID != "" {
		for i := range presets {
			if presets[i].ID == a.state.NexusTalk.DefaultPresetID {
				cp := presets[i]
				chosen = &cp
				break
			}
		}
	}
	if chosen == nil && len(presets) > 0 {
		cp := presets[0]
		chosen = &cp
	}
	if chosen != nil {
		pid := chosen.RadarrProfileID
		if pid <= 0 {
			pid = radarrCfg.DefaultQualityProfileID
		}
		rf := strings.TrimSpace(chosen.RootFolder)
		if rf == "" {
			rf = strings.TrimSpace(radarrCfg.DefaultRootFolder)
		}
		if pid > 0 && rf != "" {
			return pid, rf, chosen, nil
		}
	}
	if radarrCfg.DefaultQualityProfileID <= 0 || strings.TrimSpace(radarrCfg.DefaultRootFolder) == "" {
		return 0, "", chosen, fmt.Errorf("missing Radarr Quality Profile or Root Folder")
	}
	return radarrCfg.DefaultQualityProfileID, strings.TrimSpace(radarrCfg.DefaultRootFolder), chosen, nil
}

