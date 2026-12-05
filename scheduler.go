package main

import (
	"context"
	"fmt"
	"time"
)

var validScheduleIntervals = map[int]bool{
	0:    true, // Manual only
	30:   true, // Every 30 min
	60:   true, // Every hour (default)
	120:  true, // Every 2 hours
	180:  true, // Every 3 hours
	240:  true, // Every 4 hours
	300:  true, // Every 5 hours
	360:  true, // Every 6 hours
	720:  true, // Every 12 hours
	1440: true, // Every 24 hours
}

func isValidScheduleInterval(mins int) bool {
	return validScheduleIntervals[mins]
}

func normalizeScheduleInterval(mins int) int {
	if mins <= 0 {
		return 0
	}
	if validScheduleIntervals[mins] {
		return mins
	}
	return DefaultScheduleIntervalMinutes
}

func (a *App) scheduleIntervalLocked() int {
	if a.state.ScheduleIntervalMinutes == nil {
		return DefaultScheduleIntervalMinutes
	}
	return normalizeScheduleInterval(*a.state.ScheduleIntervalMinutes)
}

func (a *App) hasActiveAutomateTakeoverLocked() bool {
	// Track 1 (Collection Sync) and Track 2 (Automate Pacer) are strictly decoupled.
	return false
}

// isAutomateTakeoverActive reports whether at least one list is active and configured in Nexus Automate.
func (a *App) isAutomateTakeoverActive() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.hasActiveAutomateTakeoverLocked()
}

// SnapshotSchedulerInfo returns the current internal Go scheduler configuration and next run timestamp.
func (a *App) SnapshotSchedulerInfo() SchedulerInfo {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.schedulerInfoLocked()
}

func (a *App) schedulerInfoLocked() SchedulerInfo {
	mins := a.scheduleIntervalLocked()
	takeover := a.hasActiveAutomateTakeoverLocked()
	nextRun := stringsTrim(a.state.NextScheduledSyncAt)
	if !takeover && mins == 0 {
		nextRun = ""
	}
	return SchedulerInfo{
		Enabled:          takeover || mins > 0,
		IntervalMinutes:  mins,
		NextRunAt:        nextRun,
		LastRunAt:        a.state.LastFullSync,
		LastTrigger:      a.state.LastSyncTrigger,
		AutomateTakeover: takeover,
	}
}

func stringsTrim(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t' || s[0] == '\n' || s[0] == '\r') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t' || s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}

func computeNextRunAt(now time.Time, intervalMinutes int) string {
	if intervalMinutes <= 0 {
		return ""
	}
	return now.UTC().Add(time.Duration(intervalMinutes) * time.Minute).Format(time.RFC3339)
}

// UpdateInternalSchedule updates the internal Go scheduler interval (minutes) and persists the next due run.
func (a *App) UpdateInternalSchedule(intervalMinutes int) (SchedulerInfo, error) {
	if !isValidScheduleInterval(intervalMinutes) {
		return SchedulerInfo{}, fmt.Errorf("unsupported schedule interval: %d minutes", intervalMinutes)
	}
	now := time.Now().UTC()
	a.mu.Lock()
	a.state.ScheduleIntervalMinutes = intPtr(intervalMinutes)
	if intervalMinutes == 0 {
		a.state.NextScheduledSyncAt = ""
	} else {
		a.state.NextScheduledSyncAt = computeNextRunAt(now, intervalMinutes)
	}
	nextSyncVal := a.state.NextScheduledSyncAt
	a.cacheEpoch++
	err := a.saveStateLocked()
	a.mu.Unlock()
	if err != nil {
		return SchedulerInfo{}, err
	}
	a.setRuntimeKVAsync("next_scheduled_sync_at", nextSyncVal)

	a.wakeScheduler()
	if intervalMinutes == 0 {
		a.writeLog("INFO", "CONFIG", "Updated internal scheduler to manual only", "")
	} else {
		a.writeLog("INFO", "CONFIG", fmt.Sprintf("Updated internal scheduler interval to %d min", intervalMinutes), "")
	}
	return a.SnapshotSchedulerInfo(), nil
}

// refreshNextScheduledSyncForTakeover ensures next_scheduled_sync_at is populated when Automate takeover begins.
func (a *App) refreshNextScheduledSyncLocked(now time.Time) {
	takeover := a.hasActiveAutomateTakeoverLocked()
	mins := a.scheduleIntervalLocked()
	if takeover {
		if _, err := time.Parse(time.RFC3339, stringsTrim(a.state.NextScheduledSyncAt)); err != nil {
			eff := mins
			if eff <= 0 {
				eff = DefaultScheduleIntervalMinutes
			}
			a.state.NextScheduledSyncAt = computeNextRunAt(now, eff)
		}
		return
	}
	if mins == 0 {
		a.state.NextScheduledSyncAt = ""
		return
	}
	if _, err := time.Parse(time.RFC3339, stringsTrim(a.state.NextScheduledSyncAt)); err != nil {
		a.state.NextScheduledSyncAt = computeNextRunAt(now, mins)
	}
}

func (a *App) wakeScheduler() {
	if a.schedWakeCh == nil {
		return
	}
	select {
	case a.schedWakeCh <- struct{}{}:
	default:
	}
}

// StartInternalScheduler starts the persistent background scheduler goroutine once.
func (a *App) StartInternalScheduler() {
	a.ensureLifecycleInit()
	a.schedStartOnce.Do(func() {
		if a.schedWakeCh == nil {
			a.schedWakeCh = make(chan struct{}, 1)
		}
		if a.schedStopCh == nil {
			a.schedStopCh = make(chan struct{})
		}
		a.bgWG.Add(1)
		go a.runSchedulerLoop(a.schedStopCh)
	})
}

func (a *App) runSchedulerLoop(stopCh <-chan struct{}) {
	defer a.bgWG.Done()
	rootCtx := a.rootContext()
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()

	for {
		select {
		case <-stopCh:
			return
		case <-rootCtx.Done():
			return
		case <-a.schedWakeCh:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(a.nextSchedulerSleepDuration(time.Now().UTC()))
		case <-timer.C:
			ctx, cancel := context.WithTimeout(rootCtx, 5*time.Minute)
			_ = a.runScheduledTickIfDue(ctx, time.Now().UTC())
			cancel()
			timer.Reset(a.nextSchedulerSleepDuration(time.Now().UTC()))
		}
	}
}

const schedMaxIdleSleep = 5 * time.Minute

func (a *App) nextSchedulerSleepDuration(now time.Time) time.Duration {
	a.mu.RLock()
	mins := a.scheduleIntervalLocked()
	takeover := a.hasActiveAutomateTakeoverLocked()
	nextRaw := stringsTrim(a.state.NextScheduledSyncAt)
	a.mu.RUnlock()

	if !takeover && mins == 0 {
		return schedMaxIdleSleep
	}
	if nextRaw == "" {
		eff := mins
		if eff <= 0 {
			eff = DefaultScheduleIntervalMinutes
		}
		wait := time.Duration(eff) * time.Minute
		if wait > schedMaxIdleSleep {
			return schedMaxIdleSleep
		}
		return wait
	}
	due, err := time.Parse(time.RFC3339, nextRaw)
	if err != nil {
		return schedMaxIdleSleep
	}
	wait := due.Sub(now)
	if wait <= 0 {
		return 1 * time.Second
	}
	if wait > schedMaxIdleSleep {
		return schedMaxIdleSleep
	}
	return wait
}

func (a *App) runScheduledTickIfDue(ctx context.Context, now time.Time) error {
	a.mu.Lock()
	mins := a.scheduleIntervalLocked()
	takeover := a.hasActiveAutomateTakeoverLocked()
	if !takeover && mins == 0 {
		a.mu.Unlock()
		return nil
	}
	effInterval := mins
	if effInterval <= 0 {
		effInterval = DefaultScheduleIntervalMinutes
	}
	nextRaw := stringsTrim(a.state.NextScheduledSyncAt)
	due, err := time.Parse(time.RFC3339, nextRaw)
	if err != nil {
		nextVal := computeNextRunAt(now, effInterval)
		a.state.NextScheduledSyncAt = nextVal
		a.mu.Unlock()
		a.setRuntimeKVAsync("next_scheduled_sync_at", nextVal)
		return nil
	}
	if now.Before(due) {
		a.mu.Unlock()
		return nil
	}
	nextVal := computeNextRunAt(now, effInterval)
	a.state.NextScheduledSyncAt = nextVal
	a.mu.Unlock()
	a.setRuntimeKVAsync("next_scheduled_sync_at", nextVal)

	if !a.areRequiredCredentialsValid() {
		a.writeLog("WARN", "SYNC", "Paused scheduled sync: required credentials are not valid", "")
		return nil
	}

	a.mu.RLock()
	lastRef, parseErr := time.Parse(time.RFC3339, a.state.LastRefreshAt)
	hasLists := len(a.state.CachedLists) > 0
	a.mu.RUnlock()
	if !hasLists || parseErr != nil || now.Sub(lastRef) > 6*time.Hour {
		_ = a.RefreshUserAndLists(ctx)
	}

	if err := a.SyncAllEnabled(ctx, 0, "scheduled"); err != nil {
		return err
	}
	return nil
}
