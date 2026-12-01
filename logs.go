package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	goruntime "runtime"
	"strconv"
	"strings"
	"time"
)

var (
	secretMaskRe = regexp.MustCompile(`(?i)(api_key=|apikey=|Bearer\s+)[A-Za-z0-9._-]+`)
	hostMaskRe   = regexp.MustCompile(`https?://[A-Za-z0-9._-]+(?::\d+)?`)
	ipv4MaskRe   = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?\b`)
)

func maskSecrets(s string) string {
	return secretMaskRe.ReplaceAllString(s, "${1}[REDACTED]")
}

func (a *App) writeLog(level, category, message, details string) {
	a.logMu.Lock()
	defer a.logMu.Unlock()

	entry := LogEntry{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Level:     level,
		Category:  category,
		Message:   maskSecrets(message),
		Details:   maskSecrets(details),
	}

	cutoff := time.Now().UTC().Add(-logRetention)
	var kept []string

	if raw, err := os.ReadFile(a.logPath); err == nil {
		scanner := bufio.NewScanner(bytes.NewReader(raw))
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var existing LogEntry
			if json.Unmarshal([]byte(line), &existing) == nil {
				if ts, err := time.Parse(time.RFC3339, existing.Timestamp); err == nil && ts.Before(cutoff) {
					continue
				}
			}
			kept = append(kept, line)
		}
	}

	if encoded, err := json.Marshal(entry); err == nil {
		kept = append(kept, string(encoded))
	}

	joined := strings.Join(kept, "\n") + "\n"
	for len(joined) > maxLogFileBytes && len(kept) > 1 {
		kept = kept[1:]
		joined = strings.Join(kept, "\n") + "\n"
	}

	_ = os.WriteFile(a.logPath, []byte(joined), 0o600)
}

func (a *App) readLogs() []LogEntry {
	a.logMu.Lock()
	defer a.logMu.Unlock()

	cutoff := time.Now().UTC().Add(-logRetention)
	var out []LogEntry
	raw, err := os.ReadFile(a.logPath)
	if err != nil {
		return out
	}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var item LogEntry
		if json.Unmarshal([]byte(line), &item) == nil {
			if ts, err := time.Parse(time.RFC3339, item.Timestamp); err == nil && ts.Before(cutoff) {
				continue
			}
			out = append(out, item)
		}
	}
	return out
}

func (a *App) clearLogs() error {
	a.logMu.Lock()
	defer a.logMu.Unlock()
	return os.WriteFile(a.logPath, []byte(""), 0o600)
}

// BuildAnonymizedReportLog formats the last 24 hours of logs with credentials, list titles,
// collection IDs, and local network addresses redacted for safe GitHub issue reporting.
func (a *App) BuildAnonymizedReportLog() string {
	entries := a.readLogs()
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
	sched := a.cachedSched
	a.mu.RUnlock()

	schedSummary := "manual"
	if sched.Found && sched.Enabled {
		if sched.TriggerType == "interval" && sched.IntervalMs > 0 {
			schedSummary = fmt.Sprintf("interval_%dm", sched.IntervalMs/60000)
		} else {
			schedSummary = sched.TriggerType
		}
	}

	var sb strings.Builder
	sb.WriteString("=== Nexus Diagnostic Log (Anonymized 24h) ===\n")
	sb.WriteString(fmt.Sprintf("Plugin: %s v%s (%s/%s)\n", pluginID, pluginVersion, goruntime.GOOS, goruntime.GOARCH))
	sb.WriteString(fmt.Sprintf("Active Rules: %d/%d | MDBList Plan: %s | Schedule: %s | AutoSyncOnEvent: %v\n", activeCount, totalLists, plan, schedSummary, autoEvent))
	sb.WriteString("====================================================\n\n")

	var recent []LogEntry
	for _, e := range entries {
		if ts, err := time.Parse(time.RFC3339, e.Timestamp); err == nil && ts.Before(cutoff) {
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
		out := maskSecrets(s)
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
		msg := cleanLine(e.Message)
		det := cleanLine(e.Details)
		if det != "" {
			sb.WriteString(fmt.Sprintf("%s [%s] [%s] %s | %s\n", e.Timestamp, e.Level, e.Category, msg, det))
		} else {
			sb.WriteString(fmt.Sprintf("%s [%s] [%s] %s\n", e.Timestamp, e.Level, e.Category, msg))
		}
	}
	return sb.String()
}
