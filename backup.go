package main

import (
	"archive/zip"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	backupRetentionDays = 14
	backupRetention     = 14 * 24 * time.Hour
)

var (
	backupFilenameSafeRe = regexp.MustCompile(`^nexus-backup-\d{4}-\d{2}-\d{2}-\d{6}(?:-\d+)?\.zip$`)
	backupStampRe        = regexp.MustCompile(`^nexus-backup-(\d{4}-\d{2}-\d{2}-\d{6})(?:-(\d+))?\.zip$`)
)

// BackupArchiveMetadata is embedded as backup_meta.json inside each backup zip archive.
type BackupArchiveMetadata struct {
	Trigger     string `json:"trigger"` // "scheduled" | "manual" | "pre_migration"
	CreatedAt   string `json:"created_at"`
	PluginID    string `json:"plugin_id"`
	Version     string `json:"version"`
	FromVersion int    `json:"from_version,omitempty"`
	ToVersion   int    `json:"to_version,omitempty"`
}

// BackupArchiveInfo describes a single retained .zip backup archive for UI display and download.
type BackupArchiveInfo struct {
	File         string `json:"file"`
	CreatedAt    string `json:"created_at"`
	Trigger      string `json:"trigger"`
	TriggerLabel string `json:"trigger_label"`
	SizeBytes    int64  `json:"size_bytes"`
}

func normalizeBackupTrigger(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "scheduled", "scheduled_0600", "auto":
		return "scheduled"
	case "pre_migration", "premigration", "migration":
		return "pre_migration"
	default:
		return "manual"
	}
}

func backupTriggerLabel(trig string) string {
	switch normalizeBackupTrigger(trig) {
	case "scheduled":
		return "Scheduled 06:00"
	case "pre_migration":
		return "Pre-Migration"
	default:
		return "Manual"
	}
}

// vacuumDBPoolInto executes SQLite VACUUM INTO to create a crash-consistent standalone snapshot file.
func vacuumDBPoolInto(ctx context.Context, db *sql.DB, destPath string) error {
	if db == nil {
		return fmt.Errorf("sqlite db handle is nil")
	}
	absDest, err := filepath.Abs(destPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(absDest), 0o755); err != nil {
		return err
	}
	_ = os.Remove(absDest)
	escaped := strings.ReplaceAll(filepath.ToSlash(absDest), "'", "''")
	_, err = db.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s';", escaped))
	return err
}

func allocateUniqueBackupZipPath(backupsDir string, nowLocal time.Time) (zipPath string, fileName string, err error) {
	if err := os.MkdirAll(backupsDir, 0o755); err != nil {
		return "", "", err
	}
	baseStamp := nowLocal.Format("2006-01-02-150405")
	for suffix := 0; suffix < 100; suffix++ {
		if suffix == 0 {
			fileName = fmt.Sprintf("nexus-backup-%s.zip", baseStamp)
		} else {
			fileName = fmt.Sprintf("nexus-backup-%s-%d.zip", baseStamp, suffix)
		}
		zipPath = filepath.Join(backupsDir, fileName)
		if _, stErr := os.Stat(zipPath); os.IsNotExist(stErr) {
			return zipPath, fileName, nil
		}
	}
	return "", "", fmt.Errorf("failed allocating unique backup archive name")
}

func writeZipArchiveAtomically(zipPath string, dbSnapshotPath string, stateBytes []byte, meta BackupArchiveMetadata) error {
	tmpZip := zipPath + ".tmp"
	_ = os.Remove(tmpZip)

	f, err := os.OpenFile(tmpZip, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(f)

	addFileBytes := func(name string, data []byte, modTime time.Time) error {
		hdr := &zip.FileHeader{
			Name:   name,
			Method: zip.Deflate,
		}
		hdr.Modified = modTime
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}

	nowUTC := time.Now().UTC()
	if strings.TrimSpace(dbSnapshotPath) != "" {
		if sf, openErr := os.Open(dbSnapshotPath); openErr == nil {
			info, _ := sf.Stat()
			hdr := &zip.FileHeader{
				Name:   "nexus.db",
				Method: zip.Deflate,
			}
			if info != nil {
				hdr.Modified = info.ModTime().UTC()
			} else {
				hdr.Modified = nowUTC
			}
			w, crErr := zw.CreateHeader(hdr)
			if crErr != nil {
				_ = sf.Close()
				_ = zw.Close()
				_ = f.Close()
				_ = os.Remove(tmpZip)
				return crErr
			}
			if _, cpErr := io.Copy(w, sf); cpErr != nil {
				_ = sf.Close()
				_ = zw.Close()
				_ = f.Close()
				_ = os.Remove(tmpZip)
				return cpErr
			}
			_ = sf.Close()
		}
	}

	if len(stateBytes) > 0 {
		if err := addFileBytes("state.json", stateBytes, nowUTC); err != nil {
			_ = zw.Close()
			_ = f.Close()
			_ = os.Remove(tmpZip)
			return err
		}
	}

	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err == nil {
		if err := addFileBytes("backup_meta.json", append(metaBytes, '\n'), nowUTC); err != nil {
			_ = zw.Close()
			_ = f.Close()
			_ = os.Remove(tmpZip)
			return err
		}
	}

	if err := zw.Close(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpZip)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpZip)
		return err
	}
	if err := os.Rename(tmpZip, zipPath); err != nil {
		_ = os.Remove(tmpZip)
		return err
	}
	return nil
}

// createPreMigrationSnapshot creates a VACUUM INTO safety snapshot inside <stateDir>/backups/
// before any schema ALTER TABLE migrations are executed.
func createPreMigrationSnapshot(ctx context.Context, dbPath string, wdb *sql.DB, fromVer, toVer int) (string, error) {
	if strings.TrimSpace(dbPath) == "" || wdb == nil {
		return "", nil
	}
	stateDir := filepath.Dir(dbPath)
	backupsDir := filepath.Join(stateDir, "backups")
	if err := os.MkdirAll(backupsDir, 0o755); err != nil {
		return "", err
	}
	nowUTC := time.Now().UTC()
	tmpDB := filepath.Join(backupsDir, fmt.Sprintf(".pre-migration-v%d-to-v%d-%d.db", fromVer, toVer, nowUTC.UnixNano()))
	defer func() { _ = os.Remove(tmpDB) }()

	if err := vacuumDBPoolInto(ctx, wdb, tmpDB); err != nil {
		return "", fmt.Errorf("pre-migration VACUUM INTO: %w", err)
	}

	var stateBytes []byte
	stateFile := filepath.Join(stateDir, "state.json")
	if b, rErr := os.ReadFile(stateFile); rErr == nil && len(b) > 0 {
		stateBytes = b
	}

	zipPath, _, err := allocateUniqueBackupZipPath(backupsDir, nowUTC)
	if err != nil {
		return "", err
	}
	meta := BackupArchiveMetadata{
		Trigger:     "pre_migration",
		CreatedAt:   nowUTC.Format(time.RFC3339),
		PluginID:    pluginID,
		Version:     pluginVersion,
		FromVersion: fromVer,
		ToVersion:   toVer,
	}
	if err := writeZipArchiveAtomically(zipPath, tmpDB, stateBytes, meta); err != nil {
		return "", err
	}
	return zipPath, nil
}

func (a *App) resolveBackupsDir() string {
	if strings.TrimSpace(a.dbPath) != "" {
		return filepath.Join(filepath.Dir(a.dbPath), "backups")
	}
	if strings.TrimSpace(a.statePath) != "" {
		return filepath.Join(filepath.Dir(a.statePath), "backups")
	}
	return filepath.Join(resolveStateDir(), "backups")
}

func pruneExpiredBackupsInDir(backupsDir string, nowUTC time.Time) int {
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		return 0
	}
	cutoff := nowUTC.UTC().Add(-backupRetention)
	pruned := 0
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !backupFilenameSafeRe.MatchString(name) {
			continue
		}
		fullPath := filepath.Join(backupsDir, name)
		var archiveTime time.Time
		if meta, ok := readBackupArchiveMeta(fullPath); ok {
			if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(meta.CreatedAt)); err == nil {
				archiveTime = parsed.UTC()
			}
		}
		if archiveTime.IsZero() {
			if m := backupStampRe.FindStringSubmatch(name); len(m) >= 2 {
				if parsed, err := time.Parse("2006-01-02-150405", m[1]); err == nil {
					archiveTime = parsed.UTC()
				}
			}
		}
		if archiveTime.IsZero() {
			if info, statErr := de.Info(); statErr == nil {
				archiveTime = info.ModTime().UTC()
			}
		}
		if !archiveTime.IsZero() && archiveTime.Before(cutoff) {
			if os.Remove(fullPath) == nil {
				pruned++
			}
		}
	}
	return pruned
}

func readBackupArchiveMeta(zipPath string) (BackupArchiveMetadata, bool) {
	var meta BackupArchiveMetadata
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return meta, false
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == "backup_meta.json" {
			rc, err := f.Open()
			if err != nil {
				return meta, false
			}
			raw, _ := io.ReadAll(io.LimitReader(rc, 64*1024))
			_ = rc.Close()
			if json.Unmarshal(raw, &meta) == nil {
				return meta, true
			}
		}
	}
	return meta, false
}

// CreateBackup generates a zip backup containing a VACUUM INTO SQLite snapshot and consistent state.json snapshot.
func (a *App) CreateBackup(ctx context.Context, trigger string) (*BackupArchiveInfo, error) {
	normTrig := normalizeBackupTrigger(trigger)
	a.backupMu.Lock()
	defer a.backupMu.Unlock()

	nowUTC := a.nowUTC().UTC()
	a.mu.RLock()
	tzName := a.effectiveTimezoneLocked()
	ver := a.effectivePluginVersion()
	a.mu.RUnlock()
	loc := resolveDateTimeLocation(tzName)
	nowLocal := nowUTC.In(loc)

	backupsDir := a.resolveBackupsDir()
	if err := os.MkdirAll(backupsDir, 0o755); err != nil {
		return nil, err
	}

	var tmpDB string
	if a.eventStore != nil {
		tmpDB = filepath.Join(backupsDir, fmt.Sprintf(".snapshot-%d.db", nowUTC.UnixNano()))
		defer func() { _ = os.Remove(tmpDB) }()
		if err := a.eventStore.VacuumInto(ctx, tmpDB); err != nil {
			a.writeLog("ERROR", "BACKUP", fmt.Sprintf("Failed creating SQLite VACUUM INTO snapshot (%s)", normTrig), err.Error())
			return nil, fmt.Errorf("backup sqlite snapshot failed: %w", err)
		}
	}

	var stateBytes []byte
	if strings.TrimSpace(a.statePath) != "" {
		a.stateWriteMu.Lock()
		if b, err := os.ReadFile(a.statePath); err == nil && len(b) > 0 {
			stateBytes = b
		}
		a.stateWriteMu.Unlock()
	}
	if len(stateBytes) == 0 {
		a.mu.RLock()
		rawState, serErr := a.serializeStateLocked()
		a.mu.RUnlock()
		if serErr == nil && len(rawState) > 0 {
			stateBytes = rawState
		}
	}

	zipPath, fileName, err := allocateUniqueBackupZipPath(backupsDir, nowLocal)
	if err != nil {
		return nil, err
	}
	meta := BackupArchiveMetadata{
		Trigger:   normTrig,
		CreatedAt: nowUTC.Format(time.RFC3339),
		PluginID:  pluginID,
		Version:   ver,
	}
	if err := writeZipArchiveAtomically(zipPath, tmpDB, stateBytes, meta); err != nil {
		a.writeLog("ERROR", "BACKUP", fmt.Sprintf("Failed writing backup archive %s", fileName), err.Error())
		return nil, err
	}

	var sizeBytes int64
	if info, statErr := os.Stat(zipPath); statErr == nil {
		sizeBytes = info.Size()
	}
	pruned := pruneExpiredBackupsInDir(backupsDir, nowUTC)

	res := &BackupArchiveInfo{
		File:         fileName,
		CreatedAt:    meta.CreatedAt,
		Trigger:      normTrig,
		TriggerLabel: backupTriggerLabel(normTrig),
		SizeBytes:    sizeBytes,
	}
	a.writeLog("INFO", "BACKUP", fmt.Sprintf("Created %s backup %s (%d bytes, pruned=%d)", res.TriggerLabel, fileName, sizeBytes, pruned), "")
	if a.eventStore != nil {
		a.eventStore.RecordEvent(LedgerEvent{
			Module:      "system",
			Provider:    "backup",
			MediaType:   "mixed",
			Category:    "backup",
			Severity:    "info",
			Summary:     fmt.Sprintf("Backup created (%s): %s", res.TriggerLabel, fileName),
			TimestampMs: nowUTC.UnixMilli(),
		})
	}
	return res, nil
}

// ListBackups returns retained backup archives (pruning archives older than 14 days first), newest first.
func (a *App) ListBackups() ([]BackupArchiveInfo, error) {
	a.backupMu.Lock()
	defer a.backupMu.Unlock()

	backupsDir := a.resolveBackupsDir()
	nowUTC := a.nowUTC().UTC()
	pruneExpiredBackupsInDir(backupsDir, nowUTC)

	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []BackupArchiveInfo{}, nil
		}
		return nil, err
	}
	out := make([]BackupArchiveInfo, 0, len(entries))
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !backupFilenameSafeRe.MatchString(name) {
			continue
		}
		fullPath := filepath.Join(backupsDir, name)
		info, err := de.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		trig := "manual"
		createdAt := info.ModTime().UTC().Format(time.RFC3339)
		if meta, ok := readBackupArchiveMeta(fullPath); ok {
			if strings.TrimSpace(meta.Trigger) != "" {
				trig = normalizeBackupTrigger(meta.Trigger)
			}
			if _, pErr := time.Parse(time.RFC3339, strings.TrimSpace(meta.CreatedAt)); pErr == nil {
				createdAt = strings.TrimSpace(meta.CreatedAt)
			}
		}
		out = append(out, BackupArchiveInfo{
			File:         name,
			CreatedAt:    createdAt,
			Trigger:      trig,
			TriggerLabel: backupTriggerLabel(trig),
			SizeBytes:    info.Size(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt > out[j].CreatedAt
	})
	return out, nil
}

// ResolveBackupDownloadPath strictly validates a requested backup filename against path traversal.
func (a *App) ResolveBackupDownloadPath(rawName string) (string, error) {
	name := strings.TrimSpace(rawName)
	if name == "" || strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
		return "", fmt.Errorf("invalid backup filename")
	}
	if filepath.Base(name) != name || !backupFilenameSafeRe.MatchString(name) {
		return "", fmt.Errorf("invalid backup filename")
	}
	backupsDir, err := filepath.Abs(a.resolveBackupsDir())
	if err != nil {
		return "", err
	}
	target, err := filepath.Abs(filepath.Join(backupsDir, name))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(backupsDir, target)
	if err != nil || rel != name || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("invalid backup path")
	}
	info, err := os.Lstat(target)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", fmt.Errorf("invalid backup archive")
	}
	return target, nil
}

// nextDailyBackupTime computes the next 06:00:00 occurrence in the configured local timezone.
func nextDailyBackupTime(nowUTC time.Time, tzName string) time.Time {
	loc := resolveDateTimeLocation(tzName)
	localNow := nowUTC.UTC().In(loc)
	y, m, d := localNow.Date()
	target := time.Date(y, m, d, 6, 0, 0, 0, loc)
	if !target.After(localNow) {
		target = time.Date(y, m, d+1, 6, 0, 0, 0, loc)
	}
	return target.UTC()
}

func (a *App) wakeBackupScheduler() {
	if a.backupWakeCh == nil {
		return
	}
	select {
	case a.backupWakeCh <- struct{}{}:
	default:
	}
}

// StartBackupScheduler runs the daily 06:00 local-time automated backup loop.
func (a *App) StartBackupScheduler() {
	a.ensureLifecycleInit()
	a.backupStartOnce.Do(func() {
		if a.backupWakeCh == nil {
			a.backupWakeCh = make(chan struct{}, 1)
		}
		if a.backupStopCh == nil {
			a.backupStopCh = make(chan struct{})
		}
		a.bgWG.Add(1)
		go a.runBackupLoop(a.backupStopCh)
	})
}

func (a *App) runBackupLoop(stopCh <-chan struct{}) {
	defer a.bgWG.Done()
	rootCtx := a.rootContext()

	nextSleep := func() time.Duration {
		a.mu.RLock()
		tz := a.effectiveTimezoneLocked()
		a.mu.RUnlock()
		now := a.nowUTC()
		due := nextDailyBackupTime(now, tz)
		wait := due.Sub(now)
		if wait < 5*time.Second {
			wait = 5 * time.Second
		}
		return wait
	}

	timer := time.NewTimer(nextSleep())
	defer timer.Stop()

	for {
		select {
		case <-stopCh:
			return
		case <-rootCtx.Done():
			return
		case <-a.backupWakeCh:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(nextSleep())
		case <-timer.C:
			ctx, cancel := context.WithTimeout(rootCtx, 2*time.Minute)
			_, _ = a.CreateBackup(ctx, "scheduled")
			cancel()
			timer.Reset(nextSleep())
		}
	}
}

func (a *App) registerBackupRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/backups", func(w http.ResponseWriter, r *http.Request) {
		list, err := a.ListBackups()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"backups":        list,
			"retention_days": backupRetentionDays,
		})
	})

	mux.HandleFunc("POST /api/backups/now", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		created, err := a.CreateBackup(ctx, "manual")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		list, _ := a.ListBackups()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":             true,
			"backup":         created,
			"backups":        list,
			"retention_days": backupRetentionDays,
		})
	})

	mux.HandleFunc("GET /api/backups/download", func(w http.ResponseWriter, r *http.Request) {
		rawFile := strings.TrimSpace(r.URL.Query().Get("file"))
		targetPath, err := a.ResolveBackupDownloadPath(rawFile)
		if err != nil {
			http.Error(w, "backup archive not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filepath.Base(targetPath)))
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		http.ServeFile(w, r, targetPath)
	})
}
