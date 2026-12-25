package importer

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

var xmlInjectedTagRe = regexp.MustCompile(`^<[a-zA-Z][a-zA-Z0-9_:-]*(\s|>|/)`)

type SourceRoots struct {
	CodexDir    string
	DSHDir      string
	ClaudeDir   string
	PiDir       string
	GeminiDir   string
	AgyDir      string
	ImportedDir string
}

func DefaultSourceRoots() SourceRoots {
	home, _ := os.UserHomeDir()
	return SourceRoots{
		CodexDir:    filepath.Join(home, ".codex", "sessions"),
		DSHDir:      filepath.Join(home, ".dsh", "sessions"),
		ClaudeDir:   filepath.Join(home, ".claude", "projects"),
		PiDir:       filepath.Join(home, ".pi", "agent", "sessions"),
		GeminiDir:   filepath.Join(home, ".gemini", "tmp"),
		AgyDir:      filepath.Join(home, ".gemini", "antigravity", "brain"),
		ImportedDir: filepath.Join(home, ".axon", "imported"),
	}
}

type Registry struct {
	roots SourceRoots
}

func NewRegistry(roots SourceRoots) *Registry {
	return &Registry{roots: roots}
}

// DiscoverAll scans local Codex, DeepSeek Harness, Claude Code, Pi, Gemini CLI, Antigravity, and imported session files sorted newest-first.
func (r *Registry) DiscoverAll(_ context.Context, limit int) ([]worker.ExternalSessionMeta, error) {
	var all []worker.ExternalSessionMeta

	isCodexExternalFile := func(p string) bool {
		if !strings.HasSuffix(p, ".jsonl.zst") && !strings.HasSuffix(p, ".jsonl") {
			return false
		}
		return !IsNonExternalCodexSession(p)
	}
	all = append(all, scanDirWithHost(r.roots.CodexDir, "codex", "cloud", isCodexExternalFile, extractCodexID)...)
	if r.roots.CodexDir != "" {
		archivedCodex := filepath.Join(filepath.Dir(r.roots.CodexDir), "archived_sessions")
		all = append(all, scanDirWithHost(archivedCodex, "codex", "cloud", isCodexExternalFile, extractCodexID)...)
	}

	all = append(all, scanDirWithHost(r.roots.DSHDir, "deepseek", "cloud", func(p string) bool {
		base := filepath.Base(p)
		if !strings.HasSuffix(base, ".jsonl.zstd") && !strings.HasSuffix(base, ".jsonl") {
			return false
		}
		return !IsNonExternalSession("deepseek", p)
	}, func(p string) string {
		return filepath.Base(filepath.Dir(p))
	})...)

	all = append(all, scanDirWithHost(r.roots.ClaudeDir, "claude", "cloud", func(p string) bool {
		norm := filepath.ToSlash(p)
		if !strings.HasSuffix(norm, ".jsonl") {
			return false
		}
		return !IsNonExternalSession("claude", p)
	}, func(p string) string {
		return strings.TrimSuffix(filepath.Base(p), ".jsonl")
	})...)

	all = append(all, scanDirWithHost(r.roots.PiDir, "pi", "cloud", func(p string) bool {
		if !strings.HasSuffix(p, ".jsonl") {
			return false
		}
		return !IsNonExternalSession("pi", p)
	}, extractPiID)...)

	all = append(all, scanGeminiChatsDir(r.roots.GeminiDir, "cloud")...)
	all = append(all, scanAgyBrainDir(r.roots.AgyDir, "cloud")...)

	all = append(all, scanImportedRoot(r.roots.ImportedDir)...)

	all = deduplicateExternalSessions(all)

	sort.Slice(all, func(i, j int) bool {
		return all[i].UpdatedAt.After(all[j].UpdatedAt)
	})
	if limit > 0 && len(all) > limit {
		all = all[:limit]
	}
	return all, nil
}

// ParseFile decodes a plain or zstd-compressed external session log (Codex, Pi, Claude, Gemini CLI)
// into clean CanonicalEvents (filtering injected system/plugin boilerplate) and a summary.
func ParseFile(adapterName, sourcePath string, maxEvents int) (events []core.CanonicalEvent, title string, summary string, workdir string, err error) {
	events, title, summary, workdir, _, _, err = parseFileInternal(adapterName, sourcePath, maxEvents, false)
	return events, title, summary, workdir, err
}

// ParseFileWithTimes decodes an external session JSONL file and also returns the true
// earliest/latest activity timestamps extracted from the log (falling back to file mtime
// only when the log contains no explicit timestamps).
func ParseFileWithTimes(adapterName, sourcePath string, maxEvents int) (events []core.CanonicalEvent, title string, summary string, workdir string, firstTS time.Time, lastTS time.Time, err error) {
	return parseFileInternal(adapterName, sourcePath, maxEvents, false)
}

// ExtractLastTimestamp returns the latest explicit timestamp found inside an external session JSONL file
// (fast tail scan for uncompressed files; streaming scan for zstd-compressed files). Returns zero time
// if no explicit timestamp is present.
func ExtractLastTimestamp(sourcePath string) time.Time {
	_, lastTS := ExtractTimeRange(sourcePath)
	return lastTS
}

// ExtractTimeRange returns the earliest and latest explicit timestamps found inside an external session
// JSONL file (fast head+tail scan for large uncompressed files; streaming scan for zstd-compressed files).
// Returns zero times if no explicit timestamps are present.
func ExtractTimeRange(sourcePath string) (firstTS time.Time, lastTS time.Time) {
	if strings.HasSuffix(strings.ToLower(sourcePath), ".json") {
		_, _, _, _, firstTS, lastTS, err := parseGeminiSessionFile(sourcePath, 1, true)
		if err == nil {
			return firstTS, lastTS
		}
		return time.Time{}, time.Time{}
	}
	f, err := os.Open(sourcePath)
	if err != nil {
		return time.Time{}, time.Time{}
	}
	defer f.Close()

	scanRange := func(r io.Reader, skipFirstPartial bool, stopAfterFirst bool) (first time.Time, last time.Time) {
		br := bufio.NewReaderSize(r, 256*1024)
		if skipFirstPartial {
			_, _ = br.ReadBytes('\n')
		}
		for {
			rawLine, readErr := br.ReadBytes('\n')
			if len(rawLine) == 0 && readErr != nil {
				break
			}
			line := strings.TrimSpace(string(rawLine))
			if line != "" {
				var m map[string]any
				if json.Unmarshal([]byte(line), &m) == nil {
					if ts, ok := extractExplicitTimestamp(m); ok {
						if first.IsZero() || ts.Before(first) {
							first = ts
						}
						if last.IsZero() || ts.After(last) {
							last = ts
						}
						if stopAfterFirst {
							break
						}
					}
				}
			}
			if readErr != nil {
				break
			}
		}
		return first, last
	}

	isZstd := strings.HasSuffix(sourcePath, ".zst") || strings.HasSuffix(sourcePath, ".zstd")
	if !isZstd {
		if fi, statErr := f.Stat(); statErr == nil && fi.Size() > 256*1024 {
			headFirst, _ := scanRange(f, false, true)
			if _, seekErr := f.Seek(fi.Size()-256*1024, io.SeekStart); seekErr == nil {
				tailFirst, tailLast := scanRange(f, true, false)
				if !tailLast.IsZero() {
					if headFirst.IsZero() || (!tailFirst.IsZero() && tailFirst.Before(headFirst)) {
						headFirst = tailFirst
					}
					return headFirst, tailLast
				}
			}
			_, _ = f.Seek(0, io.SeekStart)
		}
		return scanRange(f, false, false)
	}

	dec, err := zstd.NewReader(f)
	if err != nil {
		return time.Time{}, time.Time{}
	}
	defer dec.Close()
	return scanRange(dec, false, false)
}

// ParseSummaryFast extracts title, summary excerpt, and workdir by stopping as soon as enough header
// turns are read, making indexing of 1,000+ large session logs ~50x faster.
func ParseSummaryFast(adapterName, sourcePath string) (title string, summary string, workdir string, err error) {
	_, title, summary, workdir, _, _, err = parseFileInternal(adapterName, sourcePath, 16, true)
	return title, summary, workdir, err
}

func parseFileInternal(adapterName, sourcePath string, maxEvents int, summaryOnly bool) (events []core.CanonicalEvent, title string, summary string, workdir string, firstTS time.Time, lastTS time.Time, err error) {
	if maxEvents <= 0 {
		maxEvents = 2000
	}
	if strings.ToLower(strings.TrimSpace(adapterName)) == "gemini" || strings.HasSuffix(strings.ToLower(sourcePath), ".json") {
		return parseGeminiSessionFile(sourcePath, maxEvents, summaryOnly)
	}
	f, err := os.Open(sourcePath)
	if err != nil {
		return nil, "", "", "", time.Time{}, time.Time{}, fmt.Errorf("open session file %q: %w", sourcePath, err)
	}
	defer f.Close()

	var fileModTime time.Time
	if fi, statErr := f.Stat(); statErr == nil && !fi.ModTime().IsZero() {
		fileModTime = fi.ModTime().UTC()
	}

	var reader io.Reader = f
	if strings.HasSuffix(sourcePath, ".zst") || strings.HasSuffix(sourcePath, ".zstd") {
		dec, err := zstd.NewReader(f)
		if err != nil {
			return nil, "", "", "", time.Time{}, time.Time{}, fmt.Errorf("init zstd reader: %w", err)
		}
		defer dec.Close()
		reader = dec
	}

	// Use bufio.Reader.ReadBytes instead of bufio.Scanner so arbitrarily long JSONL lines
	// (e.g. full tool results or large transcript_full.jsonl turns) never abort scanning early.
	br := bufio.NewReaderSize(reader, 256*1024)

	var (
		allEvents      []core.CanonicalEvent
		summaryParts   []string
		assistantTitle string
		lastSeenTS     time.Time
		linesScanned   int
		bytesScanned   int64
	)
	const (
		summaryMaxLines = 50000
		summaryMaxBytes = 64 << 20 // 64 MiB safety ceiling so summary extraction never misses long preambles
	)
	for {
		rawLine, readErr := br.ReadBytes('\n')
		if len(rawLine) == 0 && readErr != nil {
			break
		}
		linesScanned++
		bytesScanned += int64(len(rawLine))
		line := strings.TrimSpace(string(rawLine))
		if line == "" {
			if readErr != nil || (summaryOnly && (linesScanned >= summaryMaxLines || bytesScanned >= summaryMaxBytes)) {
				break
			}
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			if readErr != nil || (summaryOnly && (linesScanned >= summaryMaxLines || bytesScanned >= summaryMaxBytes)) {
				break
			}
			continue
		}

		evTS, hasExplicitTS := extractExplicitTimestamp(m)
		if hasExplicitTS {
			if firstTS.IsZero() || evTS.Before(firstTS) {
				firstTS = evTS
			}
			if lastTS.IsZero() || evTS.After(lastTS) {
				lastTS = evTS
			}
			lastSeenTS = evTS
		} else if !lastSeenTS.IsZero() {
			evTS = lastSeenTS
		} else if !fileModTime.IsZero() {
			evTS = fileModTime
		} else {
			evTS = time.Now().UTC()
		}

		if workdir == "" {
			workdir = extractWorkdir(m)
		}

		// DSH v4 explicit session/title record.
		if t, _ := m["type"].(string); t == "session/title" {
			if data, ok := m["data"].(map[string]any); ok {
				if dt, ok := data["title"].(string); ok && strings.TrimSpace(dt) != "" && !isInjectedBoilerplate("user", dt) {
					title = shorten(dt, 72)
				}
			}
			if readErr != nil || (summaryOnly && (linesScanned >= summaryMaxLines || bytesScanned >= summaryMaxBytes)) {
				break
			}
			continue
		}

		// DSH v4 tool/call record -> collapsed tool call.
		if t, _ := m["type"].(string); t == "tool/call" {
			if !summaryOnly {
				if data, ok := m["data"].(map[string]any); ok {
					toolName, _ := data["name"].(string)
					argsStr, _ := data["arguments"].(string)
					if toolName != "" {
						rawPayload, _ := json.Marshal(map[string]string{
							"tool":    toolName,
							"command": shorten(argsStr, 300),
						})
						allEvents = append(allEvents, core.CanonicalEvent{
							Type:          core.EventWorkerToolCall,
							SourceSurface: "imported:" + adapterName,
							Worker:        adapterName,
							Timestamp:     evTS,
							Payload:       rawPayload,
						})
					}
				}
			}
			if readErr != nil || (summaryOnly && (linesScanned >= summaryMaxLines || bytesScanned >= summaryMaxBytes)) {
				break
			}
			continue
		}

		role, text := extractRoleAndText(m)
		if text == "" || isInjectedBoilerplate(role, text) {
			if readErr != nil || (summaryOnly && (linesScanned >= summaryMaxLines || bytesScanned >= summaryMaxBytes)) {
				break
			}
			continue
		}
		if title == "" && role == "user" {
			title = cleanTitle(text, 72)
		}
		if assistantTitle == "" && role == "assistant" {
			assistantTitle = cleanTitle(text, 72)
		}
		if len(summaryParts) < 12 {
			summaryParts = append(summaryParts, fmt.Sprintf("[%s] %s", role, shorten(text, 220)))
		}
		if summaryOnly && ((title != "" && len(summaryParts) >= 4 && (workdir != "" || len(summaryParts) >= 8)) || linesScanned >= summaryMaxLines || bytesScanned >= summaryMaxBytes) {
			break
		}

		if summaryOnly {
			if readErr != nil {
				break
			}
			continue
		}

		evType := core.EventWorkerDelta
		payloadKey := "delta"
		if role == "user" {
			evType = core.EventUserMessage
			payloadKey = "text"
		}
		rawPayload, _ := json.Marshal(map[string]string{payloadKey: shorten(text, 120000)})
		allEvents = append(allEvents, core.CanonicalEvent{
			Type:          evType,
			SourceSurface: "imported:" + adapterName,
			Worker:        adapterName,
			Timestamp:     evTS,
			Payload:       rawPayload,
		})
		if readErr != nil {
			break
		}
	}

	// Keep the most recent maxEvents so long historical sessions show the latest turns cleanly.
	if len(allEvents) > maxEvents {
		allEvents = allEvents[len(allEvents)-maxEvents:]
	}
	for i := range allEvents {
		allEvents[i].Seq = uint64(i + 1)
	}

	if title == "" && assistantTitle != "" {
		title = assistantTitle
	}
	if title == "" {
		title = fmt.Sprintf("%s 会话 %s", adapterName, shorten(filepath.Base(sourcePath), 32))
	}
	if workdir == "" {
		workdir = InferWorkdirFromPath(adapterName, sourcePath)
	}
	if firstTS.IsZero() && lastTS.IsZero() && !fileModTime.IsZero() {
		firstTS = fileModTime
		lastTS = fileModTime
	}
	summary = strings.Join(summaryParts, "\n")
	return allEvents, title, summary, workdir, firstTS, lastTS, nil
}

// InferWorkdirFromPath extracts a best-effort working directory or project path from Pi/DSH/Claude folder conventions.
func InferWorkdirFromPath(adapterName, sourcePath string) string {
	dir := filepath.Base(filepath.Dir(sourcePath))
	if adapterName == "deepseek" {
		// ~/.dsh/sessions/<encoded-cwd>/<session-id>/session.v4.jsonl.zstd
		dir = filepath.Base(filepath.Dir(filepath.Dir(sourcePath)))
	}
	if strings.HasPrefix(dir, "--") && strings.HasSuffix(dir, "--") {
		inner := strings.Trim(dir, "-")
		if inner != "" {
			return "/" + strings.ReplaceAll(inner, "-", "/")
		}
	}
	if adapterName == "claude" && strings.HasPrefix(dir, "-") {
		inner := strings.TrimPrefix(dir, "-")
		if inner != "" {
			return "/" + strings.ReplaceAll(inner, "-", "/")
		}
	}
	return ""
}

// ProjectHintFromWorkdir derives a concise human-readable directory/project label (e.g. "axon", "my-repo", "~").
func ProjectHintFromWorkdir(workdir string) string {
	w := strings.TrimSpace(filepath.Clean(workdir))
	if w == "" || w == "." || w == "/" {
		return ""
	}
	home, _ := os.UserHomeDir()
	if home != "" {
		homeClean := filepath.Clean(home)
		if w == homeClean || strings.HasSuffix(w, "/"+filepath.Base(homeClean)) {
			return "~"
		}
	}
	base := filepath.Base(w)
	if base == "" || base == "." || base == "/" {
		return ""
	}
	return base
}

func scanDirWithHost(root, adapter, sourceHost string, match func(string) bool, idFn func(string) string) []worker.ExternalSessionMeta {
	if root == "" {
		return nil
	}
	if _, err := os.Stat(root); err != nil {
		return nil
	}
	var out []worker.ExternalSessionMeta
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !match(path) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		extID := idFn(path)
		out = append(out, worker.ExternalSessionMeta{
			AdapterName: adapter,
			ExternalID:  extID,
			Title:       fmt.Sprintf("%s · %s", adapter, shorten(extID, 36)),
			SourceHost:  sourceHost,
			SourcePath:  path,
			UpdatedAt:   info.ModTime().UTC(),
		})
		return nil
	})
	return out
}

func scanAgyBrainDir(brainRoot, sourceHost string) []worker.ExternalSessionMeta {
	if brainRoot == "" {
		return nil
	}
	if resolved, err := filepath.EvalSymlinks(brainRoot); err == nil && resolved != "" {
		brainRoot = resolved
	}
	entries, err := os.ReadDir(brainRoot)
	if err != nil {
		return nil
	}
	var out []worker.ExternalSessionMeta
	for _, ent := range entries {
		name := ent.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		convDir := filepath.Join(brainRoot, name)
		if !ent.IsDir() {
			if fi, sErr := os.Stat(convDir); sErr != nil || !fi.IsDir() {
				continue
			}
		}
		logsDir := filepath.Join(convDir, ".system_generated", "logs")
		fullPath := filepath.Join(logsDir, "transcript_full.jsonl")
		compactPath := filepath.Join(logsDir, "transcript.jsonl")
		chosenPath := ""
		var chosenInfo os.FileInfo
		if fi, sErr := os.Stat(fullPath); sErr == nil && !fi.IsDir() && fi.Size() > 0 {
			chosenPath = fullPath
			chosenInfo = fi
		} else if fi, sErr := os.Stat(compactPath); sErr == nil && !fi.IsDir() && fi.Size() > 0 {
			chosenPath = compactPath
			chosenInfo = fi
		}
		if chosenPath == "" || IsNonExternalSession("agy", chosenPath) {
			continue
		}
		out = append(out, worker.ExternalSessionMeta{
			AdapterName: "agy",
			ExternalID:  name,
			Title:       fmt.Sprintf("agy · %s", shorten(name, 36)),
			SourceHost:  sourceHost,
			SourcePath:  chosenPath,
			UpdatedAt:   chosenInfo.ModTime().UTC(),
		})
	}
	return out
}

func scanGeminiChatsDir(geminiTmpRoot, sourceHost string) []worker.ExternalSessionMeta {
	if geminiTmpRoot == "" {
		return nil
	}
	if resolved, err := filepath.EvalSymlinks(geminiTmpRoot); err == nil && resolved != "" {
		geminiTmpRoot = resolved
	}
	if _, err := os.Stat(geminiTmpRoot); err != nil {
		return nil
	}
	var out []worker.ExternalSessionMeta
	_ = filepath.WalkDir(geminiTmpRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		norm := filepath.ToSlash(path)
		base := d.Name()
		if !strings.Contains(norm, "/chats/") || !strings.HasPrefix(base, "session-") || !strings.HasSuffix(base, ".json") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() == 0 {
			return nil
		}
		if IsNonExternalSession("gemini", path) {
			return nil
		}
		extID := extractGeminiID(path)
		out = append(out, worker.ExternalSessionMeta{
			AdapterName: "gemini",
			ExternalID:  extID,
			Title:       fmt.Sprintf("gemini · %s", shorten(extID, 36)),
			SourceHost:  sourceHost,
			SourcePath:  path,
			UpdatedAt:   info.ModTime().UTC(),
		})
		return nil
	})
	return out
}

func parseGeminiSessionFile(sourcePath string, maxEvents int, summaryOnly bool) (events []core.CanonicalEvent, title string, summary string, workdir string, firstTS time.Time, lastTS time.Time, err error) {
	if maxEvents <= 0 {
		maxEvents = 2000
	}
	raw, err := os.ReadFile(sourcePath)
	if err != nil {
		return nil, "", "", "", time.Time{}, time.Time{}, fmt.Errorf("read gemini session file %q: %w", sourcePath, err)
	}
	var fileModTime time.Time
	if fi, statErr := os.Stat(sourcePath); statErr == nil && !fi.ModTime().IsZero() {
		fileModTime = fi.ModTime().UTC()
	}

	var doc struct {
		SessionID   string `json:"sessionId"`
		ProjectHash string `json:"projectHash"`
		StartTime   string `json:"startTime"`
		LastUpdated string `json:"lastUpdated"`
		Messages    []struct {
			ID        string `json:"id"`
			Timestamp string `json:"timestamp"`
			Type      string `json:"type"`
			Content   any    `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, "", "", "", time.Time{}, time.Time{}, fmt.Errorf("decode gemini session %q: %w", sourcePath, err)
	}

	parseTime := func(s string) (time.Time, bool) {
		s = strings.TrimSpace(s)
		if s == "" {
			return time.Time{}, false
		}
		if ts, e := time.Parse(time.RFC3339Nano, s); e == nil {
			return ts.UTC(), true
		}
		if ts, e := time.Parse(time.RFC3339, s); e == nil {
			return ts.UTC(), true
		}
		return time.Time{}, false
	}

	recordTS := func(ts time.Time) {
		if firstTS.IsZero() || ts.Before(firstTS) {
			firstTS = ts
		}
		if lastTS.IsZero() || ts.After(lastTS) {
			lastTS = ts
		}
	}
	if ts, ok := parseTime(doc.StartTime); ok {
		recordTS(ts)
	}
	if ts, ok := parseTime(doc.LastUpdated); ok {
		recordTS(ts)
	}

	var (
		allEvents      []core.CanonicalEvent
		summaryParts   []string
		assistantTitle string
		lastSeenTS     time.Time
	)
	for _, msg := range doc.Messages {
		evTS, ok := parseTime(msg.Timestamp)
		if ok {
			recordTS(evTS)
			lastSeenTS = evTS
		} else if !lastSeenTS.IsZero() {
			evTS = lastSeenTS
		} else if !fileModTime.IsZero() {
			evTS = fileModTime
		} else {
			evTS = time.Now().UTC()
		}

		var role string
		switch strings.ToLower(strings.TrimSpace(msg.Type)) {
		case "user":
			role = "user"
		case "gemini", "model", "assistant":
			role = "assistant"
		default:
			continue
		}
		text := extractContentField(msg.Content)
		if text == "" || isInjectedBoilerplate(role, text) {
			continue
		}
		if title == "" && role == "user" {
			title = cleanTitle(text, 72)
		}
		if assistantTitle == "" && role == "assistant" {
			assistantTitle = cleanTitle(text, 72)
		}
		if len(summaryParts) < 12 {
			summaryParts = append(summaryParts, fmt.Sprintf("[%s] %s", role, shorten(text, 220)))
		}
		if summaryOnly {
			continue
		}
		evType := core.EventWorkerDelta
		payloadKey := "delta"
		if role == "user" {
			evType = core.EventUserMessage
			payloadKey = "text"
		}
		rawPayload, _ := json.Marshal(map[string]string{payloadKey: shorten(text, 120000)})
		allEvents = append(allEvents, core.CanonicalEvent{
			Type:          evType,
			SourceSurface: "imported:gemini",
			Worker:        "gemini",
			Timestamp:     evTS,
			Payload:       rawPayload,
		})
	}

	if len(allEvents) > maxEvents {
		allEvents = allEvents[len(allEvents)-maxEvents:]
	}
	for i := range allEvents {
		allEvents[i].Seq = uint64(i + 1)
	}
	if title == "" && assistantTitle != "" {
		title = assistantTitle
	}
	if title == "" {
		title = fmt.Sprintf("gemini 会话 %s", shorten(filepath.Base(sourcePath), 32))
	}
	if firstTS.IsZero() && lastTS.IsZero() && !fileModTime.IsZero() {
		firstTS = fileModTime
		lastTS = fileModTime
	}
	summary = strings.Join(summaryParts, "\n")
	return allEvents, title, summary, workdir, firstTS, lastTS, nil
}

// scanImportedRoot scans `<ImportedDir>/<host>/<adapter>/...` uploaded from local Mac / other machines.
func scanImportedRoot(importedRoot string) []worker.ExternalSessionMeta {
	if importedRoot == "" {
		return nil
	}
	hosts, err := os.ReadDir(importedRoot)
	if err != nil {
		return nil
	}
	var out []worker.ExternalSessionMeta
	for _, h := range hosts {
		if !h.IsDir() || strings.HasPrefix(h.Name(), ".") {
			continue
		}
		hostName := h.Name()
		hostDir := filepath.Join(importedRoot, hostName)
		adapters, err := os.ReadDir(hostDir)
		if err != nil {
			continue
		}
		for _, ad := range adapters {
			if !ad.IsDir() || strings.HasPrefix(ad.Name(), ".") {
				continue
			}
			adapterName := ad.Name()
			adDir := filepath.Join(hostDir, adapterName)
			idFn := func(p string) string {
				return CanonicalExternalID(adapterName, p)
			}
			out = append(out, scanDirWithHost(adDir, adapterName, hostName, func(p string) bool {
				if !strings.HasSuffix(p, ".jsonl") && !strings.HasSuffix(p, ".jsonl.zst") && !strings.HasSuffix(p, ".jsonl.zstd") && !strings.HasSuffix(p, ".json") {
					return false
				}
				return !IsNonExternalSession(adapterName, p)
			}, idFn)...)
		}
	}
	return out
}

// CanonicalExternalID extracts the stable, deduplicated external session ID for any adapter
// regardless of whether the file lives in its native directory or was flat-uploaded under imported/.
func CanonicalExternalID(adapterName, filePath string) string {
	switch strings.ToLower(strings.TrimSpace(adapterName)) {
	case "codex":
		return extractCodexID(filePath)
	case "pi":
		return extractPiID(filePath)
	case "gemini":
		return extractGeminiID(filePath)
	case "agy":
		return extractAgyID(filePath)
	case "deepseek":
		return extractDeepSeekID(filePath)
	default:
		base := filepath.Base(filePath)
		base = strings.TrimSuffix(base, ".jsonl.zstd")
		base = strings.TrimSuffix(base, ".jsonl.zst")
		base = strings.TrimSuffix(base, ".jsonl")
		base = strings.TrimSuffix(base, ".json")
		return base
	}
}

func extractDeepSeekID(p string) string {
	base := filepath.Base(p)
	if strings.HasPrefix(base, "session.") {
		parent := filepath.Base(filepath.Dir(p))
		if parent != "deepseek" && parent != "." && parent != "/" && parent != "" {
			return parent
		}
	}
	base = strings.TrimSuffix(base, ".jsonl.zstd")
	base = strings.TrimSuffix(base, ".jsonl.zst")
	base = strings.TrimSuffix(base, ".jsonl")
	if idx := strings.Index(base, "__session."); idx > 0 {
		return base[:idx]
	}
	return base
}

func extractAgyID(p string) string {
	base := filepath.Base(p)
	if base == "transcript_full.jsonl" || base == "transcript.jsonl" {
		dir := filepath.Dir(p)
		for i := 0; i < 3; i++ {
			name := filepath.Base(dir)
			// Stop before walking out of the agy/brain root into host directories like "mac" or "imported".
			if name == "agy" || name == "brain" || name == "imported" || name == "." || name == "/" {
				break
			}
			if name != "logs" && name != ".system_generated" {
				return name
			}
			dir = filepath.Dir(dir)
		}
		return strings.TrimSuffix(base, ".jsonl")
	}
	base = strings.TrimSuffix(base, ".jsonl")
	base = strings.TrimSuffix(base, "__transcript_full")
	base = strings.TrimSuffix(base, "__transcript")
	return base
}

func isFullAgyTranscript(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	return base == "transcript_full.jsonl" || strings.HasSuffix(base, "__transcript_full.jsonl")
}

func extractGeminiID(p string) string {
	base := filepath.Base(p)
	base = strings.TrimSuffix(base, ".json")
	if idx := strings.Index(base, "__"); idx > 0 {
		base = base[idx+2:]
	}
	base = strings.TrimPrefix(base, "session-")
	return base
}

// DetectAdapter infers which CLI agent produced an uploaded session log from its filename or content.
func DetectAdapter(filename string, sample []byte) string {
	lowerName := strings.ToLower(filename)
	switch {
	case strings.Contains(lowerName, "rollout-") || strings.HasSuffix(lowerName, ".jsonl.zst") || strings.Contains(lowerName, "/.codex/"):
		return "codex"
	case strings.Contains(lowerName, "session.v4.") || strings.HasSuffix(lowerName, ".jsonl.zstd") || strings.Contains(lowerName, "/.dsh/"):
		return "deepseek"
	case strings.Contains(lowerName, "/.pi/") || (strings.HasSuffix(lowerName, ".jsonl") && strings.Contains(filepath.Base(lowerName), "t") && strings.Contains(filepath.Base(lowerName), "z_")):
		return "pi"
	case strings.HasSuffix(lowerName, "transcript_full.jsonl") || strings.HasSuffix(lowerName, "transcript.jsonl") || strings.Contains(lowerName, "/antigravity/") || strings.Contains(lowerName, "/antigravity-cli/"):
		return "agy"
	case strings.Contains(lowerName, "/.gemini/tmp/") || (strings.HasPrefix(filepath.Base(lowerName), "session-") && strings.HasSuffix(lowerName, ".json")):
		return "gemini"
	case strings.Contains(lowerName, "/.claude/"):
		return "claude"
	}
	text := string(sample)
	switch {
	case strings.Contains(text, `"USER_EXPLICIT"`) || strings.Contains(text, `"PLANNER_RESPONSE"`):
		return "agy"
	case strings.Contains(text, `"sessionId"`) && strings.Contains(text, `"messages"`):
		return "gemini"
	case strings.Contains(text, `"response_item"`) || strings.Contains(text, `"session_meta"`):
		return "codex"
	case strings.Contains(text, `"user/message"`) || strings.Contains(text, `"assistant/message"`):
		return "deepseek"
	case strings.Contains(text, `"parentId"`) && strings.Contains(text, `"type":"session"`):
		return "pi"
	default:
		return "claude"
	}
}

func deduplicateExternalSessions(items []worker.ExternalSessionMeta) []worker.ExternalSessionMeta {
	byKey := make(map[string]worker.ExternalSessionMeta, len(items))
	for _, it := range items {
		key := it.AdapterName + ":" + it.ExternalID
		prev, exists := byKey[key]
		if !exists {
			byKey[key] = it
			continue
		}
		if shouldReplaceDuplicate(prev, it) {
			byKey[key] = it
		}
	}
	out := make([]worker.ExternalSessionMeta, 0, len(byKey))
	for _, it := range byKey {
		out = append(out, it)
	}
	return out
}

func shouldReplaceDuplicate(prev, cand worker.ExternalSessionMeta) bool {
	// For Antigravity transcripts, always prefer untruncated transcript_full.jsonl over compact
	// transcript.jsonl unless the compact file is dramatically newer (> 10 minutes).
	candFull := isFullAgyTranscript(cand.SourcePath)
	prevFull := isFullAgyTranscript(prev.SourcePath)
	diff := cand.UpdatedAt.Sub(prev.UpdatedAt)
	if candFull != prevFull {
		if candFull {
			return diff > -10*time.Minute
		}
		return diff > 10*time.Minute
	}
	// Prefer clearly newer timestamp (> 2s difference).
	if diff > 2*time.Second {
		return true
	}
	if diff < -2*time.Second {
		return false
	}
	// Tie-break by larger file size.
	var prevSize, candSize int64
	if st, err := os.Stat(prev.SourcePath); err == nil {
		prevSize = st.Size()
	}
	if st, err := os.Stat(cand.SourcePath); err == nil {
		candSize = st.Size()
	}
	return candSize > prevSize
}

func extractExplicitTimestamp(m map[string]any) (time.Time, bool) {
	for _, key := range []string{"timestamp", "created_at", "createdAt", "time", "updated_at", "updatedAt"} {
		v, ok := m[key]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case string:
			raw := strings.TrimSpace(x)
			if raw == "" {
				continue
			}
			if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
				return ts.UTC(), true
			}
			if ts, err := time.Parse(time.RFC3339, raw); err == nil {
				return ts.UTC(), true
			}
		case float64:
			// Guard against small integer durations (e.g. elapsed ms/sec) by requiring >= 2000-01-01 UTC.
			const minUnixSec = 946684800 // 2000-01-01T00:00:00Z
			switch {
			case x >= minUnixSec*1e9:
				return time.Unix(0, int64(x)).UTC(), true
			case x >= minUnixSec*1e6 && x < 1e17:
				return time.UnixMicro(int64(x)).UTC(), true
			case x >= minUnixSec*1e3 && x < 1e14:
				return time.UnixMilli(int64(x)).UTC(), true
			case x >= minUnixSec && x < 1e11:
				return time.Unix(int64(x), 0).UTC(), true
			}
		}
	}
	return time.Time{}, false
}

func extractPiID(path string) string {
	base := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	// Format: 2026-12-07T09-38-02-630Z_<uuid>
	if idx := strings.LastIndex(base, "_"); idx >= 0 && idx+1 < len(base) {
		return base[idx+1:]
	}
	return base
}

func extractCodexID(path string) string {
	base := filepath.Base(path)
	base = strings.TrimSuffix(base, ".jsonl.zst")
	base = strings.TrimSuffix(base, ".jsonl")
	if idx := strings.Index(base, "T"); idx > 0 && len(base) > idx+10 {
		rest := base[idx+1:]
		if len(rest) > 9 && rest[8] == '-' {
			return rest[9:]
		}
	}
	return base
}

var axonInjectedPreambleMarkers = []string{
	"# OneMemory 长期记忆索引（Progressive Disclosure",
	"[Axon 专家角色预设：",
	core.HandoffHeading,
}

type nonExternalCacheEntry struct {
	size        int64
	modTimeNano int64
	result      bool
}

var (
	nonExternalCacheMu sync.RWMutex
	nonExternalCache   = make(map[string]nonExternalCacheEntry)
)

const nonExternalCacheMaxEntries = 8192

func hasAxonInjectedPreamble(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	for _, marker := range axonInjectedPreambleMarkers {
		if strings.HasPrefix(trimmed, marker) || strings.Contains(trimmed, "\n"+marker) {
			return true
		}
	}
	return false
}

func readHeadLines(sourcePath string, maxLines int, maxBytes int64) (lines []string, reachedEOF bool) {
	f, err := os.Open(sourcePath)
	if err != nil {
		return nil, false
	}
	defer f.Close()

	var reader io.Reader = f
	if strings.HasSuffix(sourcePath, ".zst") || strings.HasSuffix(sourcePath, ".zstd") {
		dec, err := zstd.NewReader(f)
		if err != nil {
			return nil, false
		}
		defer dec.Close()
		reader = dec
	}

	limited := &io.LimitedReader{R: reader, N: maxBytes}
	br := bufio.NewReaderSize(limited, 64*1024)
	lines = make([]string, 0, maxLines)
	for len(lines) < maxLines {
		rawLine, err := br.ReadBytes('\n')
		if len(rawLine) > 0 {
			if trimmed := strings.TrimSpace(string(rawLine)); trimmed != "" {
				lines = append(lines, trimmed)
			}
		}
		if err != nil {
			if err == io.EOF && limited.N > 0 {
				reachedEOF = true
			}
			break
		}
	}
	return lines, reachedEOF
}

func firstUserTurnHasAxonPreamble(lines []string) bool {
	for _, line := range lines {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		if t, _ := m["type"].(string); t == "queue-operation" {
			if op, _ := m["operation"].(string); op == "enqueue" {
				if c, _ := m["content"].(string); c != "" {
					return hasAxonInjectedPreamble(c)
				}
			}
			continue
		}
		role, text := extractRoleAndText(m)
		if role != "user" || text == "" || isInjectedBoilerplate(role, text) {
			continue
		}
		return hasAxonInjectedPreamble(text)
	}
	return false
}

func isNonExternalGeminiSession(sourcePath string) bool {
	f, err := os.Open(sourcePath)
	if err != nil {
		return false
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 512*1024))
	if err != nil || len(raw) == 0 {
		return false
	}
	var doc struct {
		Messages []struct {
			Type    string `json:"type"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return false
	}
	for _, msg := range doc.Messages {
		if strings.EqualFold(strings.TrimSpace(msg.Type), "user") {
			txt := extractContentField(msg.Content)
			if txt == "" {
				continue
			}
			return hasAxonInjectedPreamble(txt)
		}
	}
	return false
}

// IsNonExternalSession reports whether a local/uploaded CLI session file for any supported
// engine is NOT an independent external interactive conversation (e.g., Axon-managed native
// sessions, internal subagent threads, or non-interactive one-shot exec runs) and should be
// excluded from external discovery and background auto-adoption.
func IsNonExternalSession(adapterName, sourcePath string) bool {
	adapter := strings.ToLower(strings.TrimSpace(adapterName))
	if adapter == "claude" {
		norm := filepath.ToSlash(sourcePath)
		if strings.Contains(norm, "/subagents/") {
			return true
		}
		base := filepath.Base(norm)
		if strings.HasPrefix(base, "agent-") && strings.HasSuffix(base, ".jsonl") {
			return true
		}
	}

	fi, statErr := os.Stat(sourcePath)
	cacheKey := adapter + "\x00" + sourcePath
	if statErr == nil {
		nonExternalCacheMu.RLock()
		ent, ok := nonExternalCache[cacheKey]
		nonExternalCacheMu.RUnlock()
		if ok && ent.size == fi.Size() && ent.modTimeNano == fi.ModTime().UnixNano() {
			return ent.result
		}
	}

	var res bool
	switch adapter {
	case "codex":
		res = IsNonExternalCodexSession(sourcePath)
	case "agy":
		res = IsNonExternalAgySession(sourcePath)
	case "claude":
		res = IsNonExternalClaudeSession(sourcePath)
	case "gemini":
		res = isNonExternalGeminiSession(sourcePath)
	default:
		lines, _ := readHeadLines(sourcePath, 16, 512*1024)
		res = firstUserTurnHasAxonPreamble(lines)
	}

	if statErr == nil {
		nonExternalCacheMu.Lock()
		if len(nonExternalCache) >= nonExternalCacheMaxEntries {
			nonExternalCache = make(map[string]nonExternalCacheEntry)
		}
		nonExternalCache[cacheKey] = nonExternalCacheEntry{
			size:        fi.Size(),
			modTimeNano: fi.ModTime().UnixNano(),
			result:      res,
		}
		nonExternalCacheMu.Unlock()
	}
	return res
}

// IsNonExternalAgySession filters out Antigravity (agy) internal subagent transcripts
// (which start with source="SYSTEM" and proceed to MODEL response or EOF with zero
// USER_EXPLICIT turns) as well as Axon-originated agy sessions whose first USER_EXPLICIT
// turn carries Axon's injected context preamble.
func IsNonExternalAgySession(sourcePath string) bool {
	lines, reachedEOF := readHeadLines(sourcePath, 32, 2<<20)
	if len(lines) == 0 {
		return false
	}
	firstIsSystem := false
	hasUserExplicit := false
	sawModelAfterSystem := false
	for i, line := range lines {
		var rec struct {
			Source  string `json:"source"`
			Type    string `json:"type"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		if i == 0 && strings.EqualFold(strings.TrimSpace(rec.Source), "SYSTEM") {
			firstIsSystem = true
		}
		if rec.Source == "USER_EXPLICIT" && rec.Type == "USER_INPUT" {
			hasUserExplicit = true
			if hasAxonInjectedPreamble(extractUserRequestTag(rec.Content)) {
				return true
			}
			break
		}
		if firstIsSystem && rec.Source == "MODEL" && rec.Type == "PLANNER_RESPONSE" {
			sawModelAfterSystem = true
		}
	}
	if firstIsSystem && !hasUserExplicit && (sawModelAfterSystem || reachedEOF) {
		return true
	}
	return false
}

// IsNonExternalClaudeSession filters out Claude Code subagent logs (both nested `/subagents/`
// and flat-uploaded `agent-*.jsonl` files, plus records marked `"isSidechain": true`) and
// Axon-originated Claude sessions whose first user/enqueued prompt carries Axon's preamble.
func IsNonExternalClaudeSession(sourcePath string) bool {
	norm := filepath.ToSlash(sourcePath)
	if strings.Contains(norm, "/subagents/") {
		return true
	}
	base := filepath.Base(norm)
	if strings.HasPrefix(base, "agent-") && strings.HasSuffix(base, ".jsonl") {
		return true
	}
	lines, _ := readHeadLines(sourcePath, 20, 512*1024)
	for _, line := range lines {
		var rec struct {
			IsSidechain bool `json:"isSidechain"`
		}
		if json.Unmarshal([]byte(line), &rec) == nil && rec.IsSidechain {
			return true
		}
	}
	return firstUserTurnHasAxonPreamble(lines)
}

// IsNonExternalCodexSession inspects the leading records of a Codex rollout log (.jsonl or
// .jsonl.zst) and returns true when the rollout is NOT an independent interactive external
// Codex conversation.
func IsNonExternalCodexSession(sourcePath string) bool {
	lines, _ := readHeadLines(sourcePath, 8, 2<<20)
	if len(lines) == 0 {
		return false
	}
	var head struct {
		Type    string `json:"type"`
		Payload struct {
			Originator string          `json:"originator"`
			Source     json.RawMessage `json:"source"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &head); err == nil && head.Type == "session_meta" {
		orig := strings.TrimSpace(head.Payload.Originator)
		if strings.EqualFold(orig, "axon") || strings.EqualFold(orig, "codex_exec") {
			return true
		}
		rawSrc := strings.TrimSpace(string(head.Payload.Source))
		if rawSrc != "" && rawSrc != "null" {
			var srcStr string
			if json.Unmarshal(head.Payload.Source, &srcStr) == nil {
				if strings.EqualFold(strings.TrimSpace(srcStr), "exec") {
					return true
				}
			} else {
				var srcObj map[string]any
				if json.Unmarshal(head.Payload.Source, &srcObj) == nil {
					if _, isSubagent := srcObj["subagent"]; isSubagent {
						return true
					}
				}
			}
		}
	}
	return firstUserTurnHasAxonPreamble(lines)
}

func extractWorkdir(m map[string]any) string {
	for _, k := range []string{"cwd", "workdir", "directory"} {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	if p, ok := m["payload"].(map[string]any); ok {
		if v, ok := p["cwd"].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func extractRoleAndText(m map[string]any) (string, string) {
	topType, _ := m["type"].(string)

	// Case 0: Antigravity (agy) transcript.jsonl (`source: "USER_EXPLICIT"` / `source: "MODEL"`).
	if src, _ := m["source"].(string); src == "USER_EXPLICIT" && topType == "USER_INPUT" {
		if raw, ok := m["content"].(string); ok {
			if txt := extractUserRequestTag(raw); txt != "" {
				return "user", txt
			}
		}
		return "", ""
	}
	if src, _ := m["source"].(string); src == "MODEL" && topType == "PLANNER_RESPONSE" {
		if raw, ok := m["content"].(string); ok && strings.TrimSpace(raw) != "" {
			return "assistant", strings.TrimSpace(raw)
		}
		return "", ""
	}

	// Case 1: DeepSeek Harness v4 (`type: "user/message"` / `type: "assistant/message"` under `data`).
	if topType == "user/message" {
		if data, ok := m["data"].(map[string]any); ok {
			if txt := extractContentField(data["content"]); txt != "" {
				return "user", txt
			}
		}
		return "", ""
	}
	if topType == "assistant/message" {
		if data, ok := m["data"].(map[string]any); ok {
			if msg, ok := data["message"].(map[string]any); ok {
				if txt := extractContentField(msg["content"]); txt != "" {
					return "assistant", txt
				}
			}
		}
		return "", ""
	}

	// Case 2: Codex rollout envelope (`type: "response_item"`, `payload: {type: "message", role: "user|assistant"}`).
	if topType == "response_item" {
		if p, ok := m["payload"].(map[string]any); ok {
			if role, ok := p["role"].(string); ok && (role == "user" || role == "assistant") {
				if txt := extractContentField(p["content"]); txt != "" {
					return role, txt
				}
			}
		}
		return "", ""
	}

	// Case 2: Pi / Claude Code (`type: "message"` or `type: "user|assistant"`, `message: {role, content}`).
	if msg, ok := m["message"].(map[string]any); ok {
		if role, ok := msg["role"].(string); ok && (role == "user" || role == "assistant") {
			if txt := extractContentField(msg["content"]); txt != "" {
				return role, txt
			}
		}
	}

	// Case 3: Generic direct `{role: "user|assistant", content: ...}`.
	if role, ok := m["role"].(string); ok && (role == "user" || role == "assistant") {
		if txt := extractContentField(m["content"]); txt != "" {
			return role, txt
		}
	}
	return "", ""
}

func extractContentField(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case []any:
		var parts []string
		for _, item := range x {
			obj, ok := item.(map[string]any)
			if !ok {
				continue
			}
			// Skip internal reasoning/thinking blocks (e.g. Pi `type: "thinking"`).
			if blockType, _ := obj["type"].(string); blockType == "reasoning" || blockType == "thinking" {
				continue
			}
			for _, key := range []string{"text", "input_text", "output_text"} {
				if s, ok := obj[key].(string); ok {
					trimmed := strings.TrimSpace(s)
					if trimmed != "" && !isInjectedBlock(trimmed) {
						parts = append(parts, trimmed)
					}
					break
				}
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// isInjectedBoilerplate filters harness-injected system/plugin/environment blocks stored under role=user.
func isInjectedBoilerplate(role, text string) bool {
	if role != "user" {
		return false
	}
	return isInjectedBlock(strings.TrimSpace(text))
}

func isInjectedBlock(trimmed string) bool {
	if strings.HasPrefix(trimmed, "# AGENTS.md instructions") ||
		strings.HasPrefix(trimmed, "Current runtime context.") ||
		strings.HasPrefix(trimmed, "## Lark Channel Identity") {
		return true
	}
	// Codex and CLI harnesses wrap injected metadata blocks in leading XML tags:
	// <recommended_plugins>, <system-reminder>, <environment_context>, <INSTRUCTIONS>, <app-context>, <skill>, etc.
	if xmlInjectedTagRe.MatchString(trimmed) {
		return true
	}
	return false
}

func cleanTitle(text string, max int) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimLeft(line, "#*- >")
		line = strings.TrimSpace(line)
		if line != "" {
			return shorten(line, max)
		}
	}
	return shorten(strings.ReplaceAll(text, "\n", " "), max)
}

func extractUserRequestTag(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "<USER_REQUEST>"); idx >= 0 {
		s = s[idx+len("<USER_REQUEST>"):]
		if end := strings.Index(s, "</USER_REQUEST>"); end >= 0 {
			s = s[:end]
		}
	}
	return strings.TrimSpace(s)
}

func shorten(s string, max int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}
