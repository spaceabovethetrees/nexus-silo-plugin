package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	secretMaskRe       = regexp.MustCompile(`(?i)(api_key=|apikey=|access_token=|token=|secret=|password=|x-api-key\s*[:=]\s*|authorization\s*[:=]\s*bearer\s+|bearer\s+)([^\s&;"'<>\]}]+)`)
	secretJSONField    = regexp.MustCompile(`(?i)("(?:[a-z0-9_]*api_?key|access_token|bot_token|token|secret|password|auth_token)"\s*:\s*")([^"]*)(")`)
	telegramTokenRe    = regexp.MustCompile(`(?:bot)?\b\d{6,14}:[A-Za-z0-9_-]{25,}\b`)
	hostMaskRe         = regexp.MustCompile(`https?://[A-Za-z0-9._-]+(?::\d+)?`)
	ipv4MaskRe         = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?\b`)
	dailyLogNameRe     = regexp.MustCompile(`^nexus-(\d{4}-\d{2}-\d{2})\.jsonl$`)
)

func maskSecrets(s string) string {
	if s == "" {
		return ""
	}
	out := secretJSONField.ReplaceAllString(s, "${1}[REDACTED]${3}")
	out = secretMaskRe.ReplaceAllString(out, "${1}[REDACTED]")
	out = telegramTokenRe.ReplaceAllString(out, "[REDACTED_BOT_TOKEN]")
	return out
}

func maskSecretsWithKnown(s string, knownSecrets []string) string {
	if s == "" {
		return ""
	}
	out := s
	for _, sec := range knownSecrets {
		if sec != "" {
			out = strings.ReplaceAll(out, sec, "[REDACTED]")
		}
	}
	return maskSecrets(out)
}

func sanitizeMetaValue(v any, knownSecrets []string) any {
	switch typed := v.(type) {
	case string:
		return maskSecretsWithKnown(typed, knownSecrets)
	case []string:
		cp := make([]string, len(typed))
		for i, item := range typed {
			cp[i] = maskSecretsWithKnown(item, knownSecrets)
		}
		return cp
	case []any:
		cp := make([]any, len(typed))
		for i, item := range typed {
			cp[i] = sanitizeMetaValue(item, knownSecrets)
		}
		return cp
	case map[string]any:
		return sanitizeMetaMap(typed, knownSecrets)
	default:
		return v
	}
}

func sanitizeMetaMap(meta map[string]any, knownSecrets []string) map[string]any {
	if len(meta) == 0 {
		return nil
	}
	out := make(map[string]any, len(meta))
	for k, v := range meta {
		lower := strings.ToLower(strings.TrimSpace(k))
		if lower == "api_key" || lower == "apikey" || lower == "password" || lower == "secret" || lower == "token" || lower == "access_token" || strings.HasSuffix(lower, "_api_key") {
			out[k] = "[REDACTED]"
			continue
		}
		out[k] = sanitizeMetaValue(v, knownSecrets)
	}
	return out
}

func (a *App) activeSecrets() []string {
	a.mu.RLock()
	candidates := []string{
		strings.TrimSpace(a.state.MDBListAPIKey),
		strings.TrimSpace(a.state.SiloAPIKey),
		strings.TrimSpace(a.state.TMDBAPIKey),
		strings.TrimSpace(a.state.SABnzbd.APIKey),
		strings.TrimSpace(a.state.Radarr.APIKey),
		strings.TrimSpace(a.state.Sonarr.APIKey),
		strings.TrimSpace(a.state.Telegram.BotToken),
	}
	a.mu.RUnlock()

	seen := make(map[string]bool, len(candidates)*2)
	var out []string
	add := func(s string) {
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	for _, raw := range candidates {
		if raw == "" {
			continue
		}
		add(raw)
		if esc := url.QueryEscape(raw); esc != "" && esc != raw {
			add(esc)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return len(out[i]) > len(out[j])
	})
	return out
}

func (a *App) isDebugLogging() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.state.DebugLogging
}

func (a *App) resolveLogDir() string {
	if strings.TrimSpace(a.logDir) != "" {
		return a.logDir
	}
	if strings.TrimSpace(a.statePath) != "" {
		return filepath.Join(filepath.Dir(a.statePath), "logs")
	}
	if strings.TrimSpace(a.logPath) != "" {
		return filepath.Join(filepath.Dir(a.logPath), "logs")
	}
	return filepath.Join(resolveStateDir(), "logs")
}

func parseEntryDate(ts string, fallback time.Time) string {
	if parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(ts)); err == nil {
		return parsed.UTC().Format("2006-01-02")
	}
	if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(ts)); err == nil {
		return parsed.UTC().Format("2006-01-02")
	}
	return fallback.UTC().Format("2006-01-02")
}

func parseEntryTime(ts string) (time.Time, bool) {
	if parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(ts)); err == nil {
		return parsed.UTC(), true
	}
	if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(ts)); err == nil {
		return parsed.UTC(), true
	}
	return time.Time{}, false
}

func normalizeLogEntry(entry LogEntry, secrets []string) LogEntry {
	if strings.TrimSpace(entry.Timestamp) == "" {
		entry.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	lvl := strings.ToUpper(strings.TrimSpace(entry.Level))
	if lvl == "" {
		lvl = "INFO"
	}
	entry.Level = lvl

	mod := strings.ToUpper(strings.TrimSpace(entry.Module))
	cat := strings.ToUpper(strings.TrimSpace(entry.Category))
	if mod == "" {
		mod = cat
	}
	if cat == "" {
		cat = mod
	}
	if mod == "" {
		mod = "SYSTEM"
		cat = "SYSTEM"
	}
	entry.Module = mod
	entry.Category = cat
	entry.Step = strings.ToUpper(strings.TrimSpace(entry.Step))
	entry.RunID = strings.TrimSpace(entry.RunID)
	entry.Message = maskSecretsWithKnown(entry.Message, secrets)
	entry.Details = maskSecretsWithKnown(entry.Details, secrets)
	entry.Meta = sanitizeMetaMap(entry.Meta, secrets)
	return entry
}

func readJSONLFile(path string, cutoff time.Time) []LogEntry {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var out []LogEntry
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var item LogEntry
		if json.Unmarshal([]byte(line), &item) != nil {
			continue
		}
		if !cutoff.IsZero() {
			if ts, ok := parseEntryTime(item.Timestamp); ok && ts.Before(cutoff) {
				continue
			}
		}
		if item.Module == "" && item.Category != "" {
			item.Module = item.Category
		}
		if item.Category == "" && item.Module != "" {
			item.Category = item.Module
		}
		out = append(out, item)
	}
	return out
}

func (a *App) closeLogFileLocked() {
	if a.logFile != nil {
		_ = a.logFile.Close()
		a.logFile = nil
	}
	a.logFileDay = ""
	a.logFileBytes = 0
}

func (a *App) closeLogFile() {
	a.logMu.Lock()
	defer a.logMu.Unlock()
	a.closeLogFileLocked()
}

func (a *App) appendDailyFileLocked(day string, line []byte) {
	if a.logFile == nil || a.logFileDay != day {
		a.closeLogFileLocked()
		dir := a.resolveLogDir()
		_ = os.MkdirAll(dir, 0o755)
		p := filepath.Join(dir, "nexus-"+day+".jsonl")
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		a.logFile = f
		a.logFileDay = day
	}
	if info, statErr := a.logFile.Stat(); statErr == nil {
		a.logFileBytes = info.Size()
	}
	if a.logFileBytes+int64(len(line)) > maxDailyLogBytes {
		return
	}
	if n, err := a.logFile.Write(line); err == nil {
		a.logFileBytes += int64(n)
	}
}

func (a *App) purgeExpiredLogFilesLocked(now time.Time) {
	dir := a.resolveLogDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoffDate := now.UTC().Truncate(24*time.Hour).AddDate(0, 0, -logRetentionDays)
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		m := dailyLogNameRe.FindStringSubmatch(de.Name())
		if len(m) != 2 {
			continue
		}
		fileDate, parseErr := time.Parse("2006-01-02", m[1])
		if parseErr != nil {
			continue
		}
		if fileDate.UTC().Before(cutoffDate) {
			_ = os.Remove(filepath.Join(dir, de.Name()))
		}
	}
}

func (a *App) listDailyLogFilesLocked() []string {
	dir := a.resolveLogDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var files []string
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		if dailyLogNameRe.MatchString(de.Name()) {
			files = append(files, filepath.Join(dir, de.Name()))
		}
	}
	sort.Strings(files)
	return files
}

func (a *App) ensureLogsLoadedLocked(secrets []string) {
	if a.logLoaded {
		return
	}
	now := time.Now().UTC()
	dir := a.resolveLogDir()
	_ = os.MkdirAll(dir, 0o755)

	// One-time migration from legacy single-file sync.log to daily JSONL files.
	if strings.TrimSpace(a.logPath) != "" {
		if legacyEntries := readJSONLFile(a.logPath, now.Add(-logRetention)); len(legacyEntries) > 0 {
			for _, item := range legacyEntries {
				norm := normalizeLogEntry(item, secrets)
				encoded, err := json.Marshal(norm)
				if err != nil {
					continue
				}
				day := parseEntryDate(norm.Timestamp, now)
				a.appendDailyFileLocked(day, append(encoded, '\n'))
			}
			_ = os.Remove(a.logPath)
		} else if _, statErr := os.Stat(a.logPath); statErr == nil {
			_ = os.Remove(a.logPath)
		}
	}

	a.purgeExpiredLogFilesLocked(now)
	a.lastPurgeDay = now.Format("2006-01-02")

	cutoff := now.Add(-logRetention)
	var ring []LogEntry
	for _, fp := range a.listDailyLogFilesLocked() {
		ring = append(ring, readJSONLFile(fp, cutoff)...)
	}
	if len(ring) > logRingCapacity {
		ring = append([]LogEntry(nil), ring[len(ring)-logRingCapacity:]...)
	}
	a.logRing = ring
	a.logLoaded = true
}

func (a *App) appendLogEntry(entry LogEntry) {
	secrets := a.activeSecrets()
	norm := normalizeLogEntry(entry, secrets)
	encoded, err := json.Marshal(norm)
	if err != nil {
		return
	}
	line := append(encoded, '\n')
	now := time.Now().UTC()
	day := parseEntryDate(norm.Timestamp, now)
	today := now.Format("2006-01-02")

	a.logMu.Lock()
	defer a.logMu.Unlock()

	a.ensureLogsLoadedLocked(secrets)
	if a.lastPurgeDay != today {
		a.purgeExpiredLogFilesLocked(now)
		a.lastPurgeDay = today
	}

	a.logRing = append(a.logRing, norm)
	if len(a.logRing) > logRingCapacity {
		a.logRing = append([]LogEntry(nil), a.logRing[len(a.logRing)-logRingCapacity:]...)
	}

	a.appendDailyFileLocked(day, line)
}

func (a *App) writeLog(level, category, message, details string) {
	a.appendLogEntry(LogEntry{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Level:     level,
		Category:  category,
		Module:    category,
		Message:   message,
		Details:   details,
	})
}

func (a *App) readLogs() []LogEntry {
	secrets := a.activeSecrets()
	a.logMu.Lock()
	defer a.logMu.Unlock()

	a.ensureLogsLoadedLocked(secrets)
	out := make([]LogEntry, len(a.logRing))
	copy(out, a.logRing)
	return out
}

func (a *App) readAllRetainedLogs() []LogEntry {
	secrets := a.activeSecrets()
	a.logMu.Lock()
	defer a.logMu.Unlock()

	a.ensureLogsLoadedLocked(secrets)
	cutoff := time.Now().UTC().Add(-logRetention)
	var out []LogEntry
	for _, fp := range a.listDailyLogFilesLocked() {
		out = append(out, readJSONLFile(fp, cutoff)...)
	}
	return out
}

func (a *App) clearLogs() error {
	a.logMu.Lock()
	defer a.logMu.Unlock()

	a.closeLogFileLocked()
	a.logRing = nil
	a.logLoaded = true
	dir := a.resolveLogDir()
	if entries, err := os.ReadDir(dir); err == nil {
		for _, de := range entries {
			if !de.IsDir() && dailyLogNameRe.MatchString(de.Name()) {
				_ = os.Remove(filepath.Join(dir, de.Name()))
			}
		}
	}
	if strings.TrimSpace(a.logPath) != "" {
		_ = os.Remove(a.logPath)
	}
	return nil
}

// --- RunTracer Structured Decision-Trace Engine ---

// RunTrace captures correlated, multi-step operational and debug events under a shared run_id.
type RunTrace struct {
	app       *App
	runID     string
	module    string
	trigger   string
	startedAt time.Time
	buffered  bool
	mu        sync.Mutex
	promoted  bool
	buffer    []LogEntry
}

func runIDPrefixForModule(module string) string {
	switch strings.ToUpper(strings.TrimSpace(module)) {
	case "SYNC":
		return "sync"
	case "EVENT":
		return "event"
	case "CREDENTIALS":
		return "cred"
	case "AUTOMATE":
		return "auto"
	case "BACKUP":
		return "backup"
	case "LIST":
		return "sync"
	default:
		clean := strings.ToLower(strings.TrimSpace(module))
		var b strings.Builder
		for _, r := range clean {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				b.WriteRune(r)
			}
			if b.Len() >= 8 {
				break
			}
		}
		if b.Len() == 0 {
			return "run"
		}
		return b.String()
	}
}

func generateRunID(module string, now time.Time) string {
	var buf [2]byte
	_, _ = rand.Read(buf[:])
	return fmt.Sprintf("%s-%s-%s", runIDPrefixForModule(module), now.UTC().Format("20060102-150405"), hex.EncodeToString(buf[:]))
}

// StartRunTrace initializes a correlated RunTrace and emits its TRIGGER log entry.
func (a *App) StartRunTrace(module, trigger string) *RunTrace {
	return a.startRunTrace(module, trigger, false)
}

// StartBufferedRunTrace buffers trace entries in memory and emits them only if Promote() is called
// (or a warning/error/failed API call occurs), preventing idle polling loops from flooding logRing.
func (a *App) StartBufferedRunTrace(module, trigger string) *RunTrace {
	return a.startRunTrace(module, trigger, true)
}

func (a *App) startRunTrace(module, trigger string, buffered bool) *RunTrace {
	now := time.Now().UTC()
	mod := strings.ToUpper(strings.TrimSpace(module))
	if mod == "" {
		mod = "SYSTEM"
	}
	trig := strings.TrimSpace(trigger)
	if trig == "" {
		trig = "manual"
	}
	tr := &RunTrace{
		app:       a,
		runID:     generateRunID(mod, now),
		module:    mod,
		trigger:   trig,
		startedAt: now,
		buffered:  buffered,
	}
	tr.emit(LogEntry{
		Timestamp: now.Format(time.RFC3339),
		Level:     "INFO",
		Category:  mod,
		Module:    mod,
		RunID:     tr.runID,
		Step:      "TRIGGER",
		Message:   fmt.Sprintf("Started %s run (trigger=%s)", mod, trig),
		Meta: map[string]any{
			"trigger": trig,
		},
	}, false)
	return tr
}

func (t *RunTrace) emit(e LogEntry, promoteNow bool) {
	if t == nil || t.app == nil {
		return
	}
	if !t.buffered {
		t.app.appendLogEntry(e)
		return
	}
	t.mu.Lock()
	if promoteNow && !t.promoted {
		t.promoted = true
		pending := t.buffer
		t.buffer = nil
		t.mu.Unlock()
		for _, pe := range pending {
			t.app.appendLogEntry(pe)
		}
		t.app.appendLogEntry(e)
		return
	}
	if !t.promoted {
		if len(t.buffer) < 256 {
			t.buffer = append(t.buffer, e)
		}
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()
	t.app.appendLogEntry(e)
}

// Promote flushes any buffered trace entries into logRing so all correlated API calls are retained.
func (t *RunTrace) Promote() {
	if t == nil || t.app == nil || !t.buffered {
		return
	}
	t.mu.Lock()
	if t.promoted {
		t.mu.Unlock()
		return
	}
	t.promoted = true
	pending := t.buffer
	t.buffer = nil
	t.mu.Unlock()
	for _, pe := range pending {
		t.app.appendLogEntry(pe)
	}
}

// RunID returns the unique correlation ID for this trace.
func (t *RunTrace) RunID() string {
	if t == nil {
		return ""
	}
	return t.runID
}

// Step emits an INFO-level step entry in the run trace.
func (t *RunTrace) Step(message, details string) {
	if t == nil || t.app == nil {
		return
	}
	t.emit(LogEntry{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Level:     "INFO",
		Category:  t.module,
		Module:    t.module,
		RunID:     t.runID,
		Step:      "STEP",
		Message:   message,
		Details:   details,
	}, true)
}

// DebugVar emits a DEBUG-level variable inspection entry when DebugLogging is enabled.
func (t *RunTrace) DebugVar(name string, value any, reason string) {
	if t == nil || t.app == nil || !t.app.isDebugLogging() {
		return
	}
	meta := map[string]any{
		"var":   name,
		"value": value,
	}
	if strings.TrimSpace(reason) != "" {
		meta["reason"] = reason
	}
	t.emit(LogEntry{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Level:     "DEBUG",
		Category:  t.module,
		Module:    t.module,
		RunID:     t.runID,
		Step:      "VAR",
		Message:   fmt.Sprintf("%s = %v", name, value),
		Details:   reason,
		Meta:      meta,
	}, false)
}

// EvalRule logs rule evaluation outcome: INFO on MATCH, or DEBUG on non-match when DebugLogging is enabled.
func (t *RunTrace) EvalRule(ruleName string, matched bool, reason string, meta map[string]any) {
	if t == nil || t.app == nil {
		return
	}
	if !matched && !t.app.isDebugLogging() {
		return
	}
	level := "DEBUG"
	outcome := "SKIP"
	if matched {
		level = "INFO"
		outcome = "MATCH"
	}
	merged := make(map[string]any, len(meta)+2)
	for k, v := range meta {
		merged[k] = v
	}
	merged["rule"] = ruleName
	merged["matched"] = matched

	t.emit(LogEntry{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Level:     level,
		Category:  t.module,
		Module:    t.module,
		RunID:     t.runID,
		Step:      "EVAL_RULE",
		Message:   fmt.Sprintf("Rule %s: %s", ruleName, outcome),
		Details:   reason,
		Meta:      merged,
	}, false)
}

// APICall logs an external/internal HTTP call with timing. 2xx calls are DEBUG (only when DebugLogging is on); failures are WARN/ERROR.
func (t *RunTrace) APICall(service, method, endpoint string, statusCode int, durationMs int64, err error) {
	if t == nil || t.app == nil {
		return
	}
	isSuccess := err == nil && statusCode >= 200 && statusCode < 300
	if isSuccess && !t.app.isDebugLogging() {
		return
	}

	level := "DEBUG"
	if !isSuccess {
		if err == nil && statusCode >= 400 && statusCode < 500 {
			level = "WARN"
		} else if statusCode == 429 {
			level = "WARN"
		} else {
			level = "ERROR"
		}
	}

	details := ""
	if err != nil {
		details = err.Error()
	}

	msg := fmt.Sprintf("%s %s %s -> HTTP %d (%dms)", service, method, endpoint, statusCode, durationMs)
	if statusCode == 0 && err != nil {
		msg = fmt.Sprintf("%s %s %s -> failed (%dms)", service, method, endpoint, durationMs)
	}

	t.emit(LogEntry{
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
		Level:      level,
		Category:   t.module,
		Module:     t.module,
		RunID:      t.runID,
		Step:       "API_CALL",
		DurationMs: durationMs,
		Message:    msg,
		Details:    details,
		Meta: map[string]any{
			"service":     service,
			"method":      method,
			"endpoint":    endpoint,
			"status_code": statusCode,
		},
	}, !isSuccess)
}

// Warn emits a WARN-level entry in the run trace.
func (t *RunTrace) Warn(message, details string) {
	if t == nil || t.app == nil {
		return
	}
	t.emit(LogEntry{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Level:     "WARN",
		Category:  t.module,
		Module:    t.module,
		RunID:     t.runID,
		Step:      "WARN",
		Message:   message,
		Details:   details,
	}, true)
}

// Skip emits an INFO-level SKIP step entry in the run trace.
func (t *RunTrace) Skip(message, details string, meta map[string]any) {
	if t == nil || t.app == nil {
		return
	}
	t.emit(LogEntry{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Level:     "INFO",
		Category:  t.module,
		Module:    t.module,
		RunID:     t.runID,
		Step:      "SKIP",
		Message:   message,
		Details:   details,
		Meta:      meta,
	}, false)
}

// Error emits an ERROR-level entry in the run trace.
func (t *RunTrace) Error(message, details string) {
	if t == nil || t.app == nil {
		return
	}
	t.emit(LogEntry{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Level:     "ERROR",
		Category:  t.module,
		Module:    t.module,
		RunID:     t.runID,
		Step:      "ERROR",
		Message:   message,
		Details:   details,
	}, true)
}

// Finish emits the terminal COMPLETE entry with total elapsed duration_ms.
func (t *RunTrace) Finish(summary string, err error) {
	if t == nil || t.app == nil {
		return
	}
	if t.buffered && err == nil {
		t.mu.Lock()
		promoted := t.promoted
		t.buffer = nil
		t.mu.Unlock()
		if !promoted {
			return
		}
	}
	durMs := time.Since(t.startedAt).Milliseconds()
	if durMs < 0 {
		durMs = 0
	}
	level := "INFO"
	details := ""
	if err != nil {
		level = "ERROR"
		details = err.Error()
	}
	t.emit(LogEntry{
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
		Level:      level,
		Category:   t.module,
		Module:     t.module,
		RunID:      t.runID,
		Step:       "COMPLETE",
		DurationMs: durMs,
		Message:    summary,
		Details:    details,
	}, err != nil)
}

// BuildDebugDownloadLog formats all retained diagnostic logs with full operational context
// (titles, list names, collection IDs, variables, rule evaluations) and credential-only redaction.
func (a *App) BuildDebugDownloadLog() string {
	entries := a.readAllRetainedLogs()
	secrets := a.activeSecrets()
	creds, checkedAt := a.SnapshotCredentials()

	a.mu.RLock()
	debugOn := a.state.DebugLogging
	autoEvent := a.state.AutoSyncOnEvent == nil || *a.state.AutoSyncOnEvent
	totalLists := len(a.state.CachedLists)
	activeCount := 0
	for _, r := range a.state.Rules {
		if r != nil && r.Enabled {
			activeCount++
		}
	}
	plan := a.state.RateLimit.Plan
	if plan == "" {
		plan = "unknown"
	}
	a.mu.RUnlock()
	sched := a.SnapshotSchedulerInfo()

	credParts := make([]string, 0, len(creds))
	for _, c := range creds {
		credParts = append(credParts, fmt.Sprintf("%s=%s", c.ID, c.Status))
	}
	if checkedAt == "" {
		checkedAt = "never"
	}

	schedSummary := "manual"
	if sched.AutomateTakeover {
		schedSummary = "automate_takeover"
	} else if sched.Enabled && sched.IntervalMinutes > 0 {
		schedSummary = fmt.Sprintf("interval_%dm (enabled=true)", sched.IntervalMinutes)
	}

	var sb strings.Builder
	sb.WriteString("=== Nexus Raw Debug Log ===\n")
	sb.WriteString(fmt.Sprintf("Generated: %s\n", time.Now().UTC().Format(time.RFC3339)))
	sb.WriteString(fmt.Sprintf("Plugin: %s v%s (%s/%s)\n", pluginID, a.effectivePluginVersion(), goruntime.GOOS, goruntime.GOARCH))
	sb.WriteString(fmt.Sprintf("Flags: debug_logging=%v | auto_sync_on_event=%v\n", debugOn, autoEvent))
	sb.WriteString(fmt.Sprintf("Credentials (%s): %s\n", checkedAt, strings.Join(credParts, ", ")))
	sb.WriteString(fmt.Sprintf("Schedule: %s | Active Rules: %d/%d | MDBList Plan: %s\n", schedSummary, activeCount, totalLists, plan))
	sb.WriteString(fmt.Sprintf("Entries: %d (30-day daily JSONL retention, credential-only redaction)\n", len(entries)))
	sb.WriteString("====================================================\n\n")

	if len(entries) == 0 {
		sb.WriteString("(No retained log entries recorded)\n")
		return sb.String()
	}

	for _, e := range entries {
		mod := e.Module
		if mod == "" {
			mod = e.Category
		}
		if mod == "" {
			mod = "SYSTEM"
		}
		var line strings.Builder
		line.WriteString(fmt.Sprintf("%s [%s] [%s]", e.Timestamp, e.Level, mod))
		if e.RunID != "" {
			line.WriteString(fmt.Sprintf(" [run=%s]", e.RunID))
		}
		if e.Step != "" {
			line.WriteString(fmt.Sprintf(" [step=%s]", e.Step))
		}
		if e.DurationMs > 0 {
			line.WriteString(fmt.Sprintf(" [%dms]", e.DurationMs))
		}
		line.WriteString(" ")
		line.WriteString(maskSecretsWithKnown(e.Message, secrets))
		if det := maskSecretsWithKnown(e.Details, secrets); det != "" {
			line.WriteString(" | ")
			line.WriteString(det)
		}
		if len(e.Meta) > 0 {
			cleanMeta := sanitizeMetaMap(e.Meta, secrets)
			if rawMeta, err := json.Marshal(cleanMeta); err == nil {
				line.WriteString(" | meta=")
				line.WriteString(maskSecretsWithKnown(string(rawMeta), secrets))
			}
		}
		line.WriteString("\n")
		sb.WriteString(line.String())
	}

	return sb.String()
}

// BuildAnonymizedReportLog formats the last 24 hours of logs with credentials, list titles,
// collection IDs, and local network addresses redacted for safe GitHub issue reporting.
func (a *App) BuildAnonymizedReportLog() string {
	entries := a.readAllRetainedLogs()
	secrets := a.activeSecrets()
	cutoff := time.Now().UTC().Add(-24 * time.Hour)

	a.mu.RLock()
	activeCount := 0
	listAlias := make(map[int]string)
	aliasSeq := 0
	getAlias := func(id int) string {
		if id <= 0 {
			return "List #0 [redacted]"
		}
		if v, ok := listAlias[id]; ok {
			return v
		}
		aliasSeq++
		v := fmt.Sprintf("List #%d [redacted]", aliasSeq)
		listAlias[id] = v
		return v
	}

	type subPair struct {
		old string
		rep string
	}
	var subs []subPair
	seenOld := make(map[string]bool)
	addSub := func(old, rep string) {
		old = strings.TrimSpace(old)
		if old == "" || seenOld[old] {
			return
		}
		seenOld[old] = true
		subs = append(subs, subPair{old: old, rep: rep})
	}
	for _, l := range a.state.CachedLists {
		addSub(l.Name, getAlias(l.ID))
	}
	for _, r := range a.state.Rules {
		if r != nil {
			if r.Enabled {
				activeCount++
			}
			addSub(r.CustomTitle, getAlias(r.ListID))
		}
	}
	for i := 0; i < len(subs); i++ {
		for j := i + 1; j < len(subs); j++ {
			if len(subs[j].old) > len(subs[i].old) {
				subs[i], subs[j] = subs[j], subs[i]
			}
		}
	}
	var replacerArgs []string
	for _, p := range subs {
		replacerArgs = append(replacerArgs, p.old, p.rep)
	}
	nameReplacer := strings.NewReplacer(replacerArgs...)

	totalLists := len(a.state.CachedLists)
	plan := a.state.RateLimit.Plan
	if plan == "" {
		plan = "unknown"
	}
	autoEvent := a.isAutoSyncOnEventEnabled()
	a.mu.RUnlock()
	sched := a.SnapshotSchedulerInfo()

	schedSummary := "manual"
	if sched.AutomateTakeover {
		schedSummary = "automate_takeover"
	} else if sched.Enabled && sched.IntervalMinutes > 0 {
		schedSummary = fmt.Sprintf("interval_%dm", sched.IntervalMinutes)
	}

	var sb strings.Builder
	sb.WriteString("=== Nexus Diagnostic Log (Anonymized 24h) ===\n")
	sb.WriteString(fmt.Sprintf("Plugin: %s v%s (%s/%s)\n", pluginID, a.effectivePluginVersion(), goruntime.GOOS, goruntime.GOARCH))
	sb.WriteString(fmt.Sprintf("Active Rules: %d/%d | MDBList Plan: %s | Schedule: %s | AutoSyncOnEvent: %v\n", activeCount, totalLists, plan, schedSummary, autoEvent))
	sb.WriteString("====================================================\n\n")

	var recent []LogEntry
	for _, e := range entries {
		if ts, ok := parseEntryTime(e.Timestamp); ok && ts.Before(cutoff) {
			continue
		}
		recent = append(recent, e)
	}
	if len(recent) > 150 {
		recent = recent[len(recent)-150:]
	}
	if len(recent) == 0 {
		sb.WriteString("(No log entries recorded in the last 24 hours)\n")
		return sb.String()
	}

	colMap := make(map[string]string)
	colSeq := 0
	getCol := func(id string) string {
		if v, ok := colMap[id]; ok {
			return v
		}
		colSeq++
		v := fmt.Sprintf("col#%d [redacted]", colSeq)
		colMap[id] = v
		return v
	}

	reQuoted := regexp.MustCompile(`'([^']+)'`)
	reParenID := regexp.MustCompile(`\(#(\d+)\)`)
	reListRef := regexp.MustCompile(`(?i)\b(list\s*#|single_list=)(\d+)`)
	reColRef := regexp.MustCompile(`(?i)(collection |collections/|id=)(\d{10,})`)

	cleanLine := func(s string) string {
		out := maskSecretsWithKnown(s, secrets)
		out = reParenID.ReplaceAllStringFunc(out, func(m string) string {
			parts := reParenID.FindStringSubmatch(m)
			idNum, _ := strconv.Atoi(parts[1])
			if idNum <= 0 {
				return m
			}
			return "(#" + strings.TrimPrefix(getAlias(idNum), "List #") + ")"
		})
		out = reListRef.ReplaceAllStringFunc(out, func(m string) string {
			parts := reListRef.FindStringSubmatch(m)
			idNum, _ := strconv.Atoi(parts[2])
			if idNum <= 0 {
				return m
			}
			return parts[1] + strings.TrimPrefix(getAlias(idNum), "List #")
		})
		if len(replacerArgs) > 0 {
			out = nameReplacer.Replace(out)
		}
		out = reQuoted.ReplaceAllStringFunc(out, func(m string) string {
			inner := strings.Trim(m, "'")
			if strings.Contains(inner, "[redacted]") {
				return m
			}
			return "'[redacted]'"
		})
		out = reColRef.ReplaceAllStringFunc(out, func(m string) string {
			parts := reColRef.FindStringSubmatch(m)
			return parts[1] + getCol(parts[2])
		})
		out = hostMaskRe.ReplaceAllString(out, "[redacted]")
		out = ipv4MaskRe.ReplaceAllString(out, "[redacted]")
		return out
	}

	for _, e := range recent {
		mod := e.Module
		if mod == "" {
			mod = e.Category
		}
		msg := cleanLine(e.Message)
		det := cleanLine(e.Details)
		if det != "" {
			sb.WriteString(fmt.Sprintf("%s [%s] [%s] %s | %s\n", e.Timestamp, e.Level, mod, msg, det))
		} else {
			sb.WriteString(fmt.Sprintf("%s [%s] [%s] %s\n", e.Timestamp, e.Level, mod, msg))
		}
	}
	return sb.String()
}
