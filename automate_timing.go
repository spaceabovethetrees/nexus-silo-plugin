package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	timingQuality2160pRemux   = "2160p_remux"
	timingQuality2160pWeb     = "2160p_web"
	timingQuality1080pRemux   = "1080p_remux"
	timingQuality1080pWeb     = "1080p_web"
	timingQuality720pOrLower  = "720p_or_lower"
	maxRecordedDeliverySec    = 12 * 3600.0
	minRecordedDeliverySec    = 1.0
	globalTimingEMAAlpha      = 0.25
	perListTimingEMAAlpha     = 0.30
	qualityTierTimingEMAAlpha = 0.25
)

// classifyQualityTier normalizes Radarr quality names / release titles into 5 canonical tiers.
func classifyQualityTier(qualityName, releaseTitle string, sizeBytes int64) string {
	combined := strings.ToLower(strings.TrimSpace(qualityName + " " + releaseTitle))
	if combined != "" {
		isRemux := strings.Contains(combined, "remux")
		if strings.Contains(combined, "2160") || strings.Contains(combined, "4k") || strings.Contains(combined, "uhd") {
			if isRemux {
				return timingQuality2160pRemux
			}
			return timingQuality2160pWeb
		}
		if strings.Contains(combined, "1080") {
			if isRemux {
				return timingQuality1080pRemux
			}
			return timingQuality1080pWeb
		}
		if strings.Contains(combined, "720") ||
			strings.Contains(combined, "480") ||
			strings.Contains(combined, "576") ||
			strings.Contains(combined, "dvd") ||
			strings.Contains(combined, "sdtv") ||
			strings.Contains(combined, "cam") ||
			strings.Contains(combined, "telesync") ||
			strings.Contains(combined, "telecine") ||
			strings.Contains(combined, "workprint") {
			return timingQuality720pOrLower
		}
	}
	if sizeBytes > 0 {
		const gb = 1024 * 1024 * 1024
		switch {
		case sizeBytes >= 35*gb:
			return timingQuality2160pRemux
		case sizeBytes >= 12*gb:
			return timingQuality2160pWeb
		case sizeBytes >= 3*gb:
			return timingQuality1080pWeb
		default:
			return timingQuality720pOrLower
		}
	}
	return ""
}

func updateEMADuration(prev float64, samples int, observation, alpha float64) float64 {
	if samples <= 0 || prev <= 0 {
		return observation
	}
	if samples < 4 {
		n := float64(samples)
		return (prev*n + observation) / (n + 1.0)
	}
	return alpha*observation + (1.0-alpha)*prev
}

func (a *App) ensureTimingArchiveMapsLocked() {
	if a.state.AutomateTimingArchive.Lists == nil {
		a.state.AutomateTimingArchive.Lists = make(map[int]*AutomateListTimingRollup)
	}
	if a.state.AutomateTimingArchive.QualityTiers == nil {
		a.state.AutomateTimingArchive.QualityTiers = make(map[string]*AutomateQualityTierTiming)
	}
}

// recordOrderDeliveryTimingLocked records a real completed Automate order duration into AutomateTimingArchive.
func (a *App) recordOrderDeliveryTimingLocked(ord AutomateOrderRecord, allOrders []AutomateOrderRecord, now time.Time) {
	if ord.Simulated || isSimulatedOrderRecord(ord) {
		return
	}
	orderedAt, okOrd := parseFlexTime(ord.OrderedAt)
	deliveredAt, okDeliv := parseFlexTime(ord.DeliveredAt)
	if !okDeliv {
		deliveredAt, okDeliv = parseFlexTime(ord.CompletedAt)
	}
	if !okOrd || !okDeliv {
		return
	}
	durSec := deliveredAt.UTC().Sub(orderedAt.UTC()).Seconds()
	if durSec < minRecordedDeliverySec {
		durSec = minRecordedDeliverySec
	} else if durSec > maxRecordedDeliverySec {
		durSec = maxRecordedDeliverySec
	}

	a.ensureTimingArchiveMapsLocked()
	arch := &a.state.AutomateTimingArchive
	arch.GlobalAvgSecondsPerTitle = updateEMADuration(arch.GlobalAvgSecondsPerTitle, arch.SampleCount, durSec, globalTimingEMAAlpha)
	arch.SampleCount++

	lr := arch.Lists[ord.ListID]
	if lr == nil {
		lr = &AutomateListTimingRollup{ListID: ord.ListID}
		arch.Lists[ord.ListID] = lr
	}
	lr.EMASecondsPerTitle = updateEMADuration(lr.EMASecondsPerTitle, lr.SampleCount, durSec, perListTimingEMAAlpha)
	lr.SampleCount++
	lr.UpdatedAt = now.UTC().Format(time.RFC3339)

	// Update per-list last job summary from the order's cycle batch.
	jobStart := orderedAt.UTC()
	jobEnd := deliveredAt.UTC()
	jobTitles := 0
	pendingInCycle := 0
	for _, sibling := range allOrders {
		if sibling.ListID != ord.ListID || isSimulatedOrderRecord(sibling) {
			continue
		}
		if ord.CycleID != "" && sibling.CycleID != ord.CycleID {
			continue
		}
		if ord.CycleID == "" && sibling.ID != ord.ID {
			continue
		}
		if isAutomateOrderActiveStatus(sibling.Status) {
			pendingInCycle++
			continue
		}
		if isAutomateOrderCompleteStatus(sibling.Status) || strings.EqualFold(sibling.Status, AutomateOrderStatusPendingDelete) || strings.EqualFold(sibling.Status, AutomateOrderStatusDeleted) {
			jobTitles++
			if st, ok := parseFlexTime(sibling.OrderedAt); ok && st.UTC().Before(jobStart) {
				jobStart = st.UTC()
			}
			refEnd := sibling.DeliveredAt
			if strings.TrimSpace(refEnd) == "" {
				refEnd = sibling.CompletedAt
			}
			if et, ok := parseFlexTime(refEnd); ok && et.UTC().After(jobEnd) {
				jobEnd = et.UTC()
			}
		}
	}
	if jobTitles > 0 {
		jobDur := jobEnd.Sub(jobStart).Seconds()
		if jobDur < minRecordedDeliverySec {
			jobDur = durSec
		}
		if jobDur > maxRecordedDeliverySec {
			jobDur = maxRecordedDeliverySec
		}
		lr.LastJobDurationSeconds = jobDur
		lr.LastJobTitles = jobTitles
		if pendingInCycle == 0 {
			lr.CompletedJobs++
		}
	}

	tier := strings.TrimSpace(ord.QualityTier)
	if tier == "" {
		tier = classifyQualityTier(ord.QualityName, "", ord.SizeBytes)
	}
	if tier != "" {
		qt := arch.QualityTiers[tier]
		if qt == nil {
			qt = &AutomateQualityTierTiming{}
			arch.QualityTiers[tier] = qt
		}
		qt.EMASecondsPerTitle = updateEMADuration(qt.EMASecondsPerTitle, qt.SampleCount, durSec, qualityTierTimingEMAAlpha)
		if ord.SizeBytes > 0 {
			if qt.SampleCount <= 0 || qt.AvgSizeBytes <= 0 {
				qt.AvgSizeBytes = ord.SizeBytes
			} else {
				avg := updateEMADuration(float64(qt.AvgSizeBytes), qt.SampleCount, float64(ord.SizeBytes), qualityTierTimingEMAAlpha)
				qt.AvgSizeBytes = int64(math.Round(avg))
			}
		}
		qt.SampleCount++
	}
}

// blendedSecondsPerTitleLocked computes Stage 1 empirical seconds/title for listID,
// blending cross-list empirical average with the list's own EMA as samples accumulate,
// starting from a conservative 12 min/title cold-start baseline until real deliveries exist.
func (a *App) blendedSecondsPerTitleLocked(listID int) float64 {
	arch := a.state.AutomateTimingArchive
	if arch.SampleCount <= 0 || arch.GlobalAvgSecondsPerTitle <= 0 {
		return float64(ColdStartSecondsPerTitle)
	}
	crossList := arch.GlobalAvgSecondsPerTitle
	lt := arch.Lists[listID]
	if lt == nil || lt.SampleCount <= 0 || lt.EMASecondsPerTitle <= 0 {
		return crossList
	}
	// Ramp list-specific weight up to 75% as per-list sample count grows from 1 -> 4+.
	wList := math.Min(0.75, float64(lt.SampleCount)/4.0)
	return wList*lt.EMASecondsPerTitle + (1.0-wList)*crossList
}

// estimateListJobSecondsLocked computes Stage 1 pre-order job duration = needed_titles * blended_seconds_per_title.
func (a *App) estimateListJobSecondsLocked(listID int, neededTitles int) (estSec float64, perTitleSec float64) {
	perTitleSec = a.blendedSecondsPerTitleLocked(listID)
	if neededTitles <= 0 {
		return 0, perTitleSec
	}
	return float64(neededTitles) * perTitleSec, perTitleSec
}

// parseRadarrTimeLeftSeconds parses Radarr queue `timeleft` strings ("HH:MM:SS" or "D.HH:MM:SS").
func parseRadarrTimeLeftSeconds(raw string) (float64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	days := 0
	if dotIdx := strings.IndexByte(s, '.'); dotIdx >= 0 {
		dPart := s[:dotIdx]
		rest := s[dotIdx+1:]
		if strings.Contains(rest, ":") {
			d, err := strconv.Atoi(dPart)
			if err != nil || d < 0 {
				return 0, false
			}
			days = d
			s = rest
		} else if dotIdx > 0 {
			// Fractional seconds at the end ("HH:MM:SS.fff")
			if lastColon := strings.LastIndexByte(s, ':'); lastColon >= 0 && dotIdx > lastColon {
				s = s[:dotIdx]
			}
		}
	}
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return 0, false
	}
	hh, errH := strconv.Atoi(parts[0])
	mm, errM := strconv.Atoi(parts[1])
	ss, errS := strconv.Atoi(parts[2])
	if errH != nil || errM != nil || errS != nil || hh < 0 || mm < 0 || mm >= 60 || ss < 0 || ss >= 60 {
		return 0, false
	}
	total := float64(days*86400 + hh*3600 + mm*60 + ss)
	return total, true
}

// refineInFlightJobRemainingSeconds computes Stage 2 remaining job duration using live Radarr queue data.
func refineInFlightJobRemainingSeconds(orders []AutomateOrderRecord, queueByMovieID map[int]radarrQueueRecord, arch AutomateTimingArchive, listID int, fallbackPerTitleSec float64) (remainingSec float64, activeCount int) {
	if fallbackPerTitleSec <= 0 {
		fallbackPerTitleSec = float64(ColdStartSecondsPerTitle)
	}
	const (
		unpackImportBufferSec = 90.0
		indexingBufferSec     = 45.0
	)
	for _, ord := range orders {
		if listID > 0 && ord.ListID != listID {
			continue
		}
		if !isAutomateOrderActiveStatus(ord.Status) || isSimulatedOrderRecord(ord) {
			continue
		}
		activeCount++
		st := strings.ToLower(strings.TrimSpace(ord.Status))
		switch st {
		case AutomateOrderStatusIndexing:
			remainingSec += indexingBufferSec
		case AutomateOrderStatusImporting:
			remainingSec += unpackImportBufferSec
		case AutomateOrderStatusDownloading:
			if qi, ok := queueByMovieID[ord.RadarrMovieID]; ok {
				if tlSec, okTL := parseRadarrTimeLeftSeconds(qi.TimeLeft); okTL && tlSec >= 0 {
					remainingSec += tlSec + unpackImportBufferSec
					continue
				}
				if qi.Size > 0 {
					fracLeft := qi.SizeLeft / qi.Size
					if fracLeft < 0 {
						fracLeft = 0
					} else if fracLeft > 1 {
						fracLeft = 1
					}
					tierBase := fallbackPerTitleSec
					qName := ""
					if qi.Quality != nil {
						qName = qi.Quality.Quality.Name
					}
					if tier := classifyQualityTier(qName, qi.Title, int64(qi.Size)); tier != "" {
						if qt := arch.QualityTiers[tier]; qt != nil && qt.SampleCount > 0 && qt.EMASecondsPerTitle > 0 {
							tierBase = qt.EMASecondsPerTitle
						}
					}
					remainingSec += fracLeft*tierBase + unpackImportBufferSec
					continue
				}
			}
			if tlSec, okTL := parseRadarrTimeLeftSeconds(ord.TimeLeft); okTL && tlSec >= 0 {
				remainingSec += tlSec + unpackImportBufferSec
			} else {
				pctDone := ord.ProgressPct / 100.0
				if pctDone < 0 {
					pctDone = 0
				} else if pctDone > 1 {
					pctDone = 1
				}
				remainingSec += (1.0-pctDone)*fallbackPerTitleSec + unpackImportBufferSec
			}
		default:
			remainingSec += fallbackPerTitleSec
		}
	}
	return remainingSec, activeCount
}

func formatCompactDurationSeconds(sec float64) string {
	if sec <= 0 {
		return "0m"
	}
	mins := int(math.Round(sec / 60.0))
	if mins < 1 {
		mins = 1
	}
	if mins < 60 {
		return fmt.Sprintf("%dm", mins)
	}
	h := mins / 60
	m := mins % 60
	if m == 0 {
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh %dm", h, m)
}
