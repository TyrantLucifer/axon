package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

//go:embed plugins/axon-dsh-subagent-bridge.mjs
var embeddedDSHSubagentBridgePlugin []byte

const (
	dshBridgeEnvVar           = "AXON_DSH_BRIDGE_FD"
	dshPatchProbeTimeout      = 3 * time.Second
	dshBridgeMaxLineBytes     = 4 * 1024 * 1024
	dshBridgeLifecycleSpacing = 1500 * time.Millisecond
)

var (
	dshPatchCacheMu sync.Mutex
	dshPatchCache   = make(map[string]bool)
)

func resetDSHPatchCacheForTest() {
	dshPatchCacheMu.Lock()
	dshPatchCache = make(map[string]bool)
	dshPatchCacheMu.Unlock()
}

// supportsDSHPatch probes `<binary> --help` (3s timeout) once per binary and caches whether
// `--patch` is supported. Fail-open: any error returns false so plain `dsh --profile headless --json` runs.
func supportsDSHPatch(binary string) bool {
	if disable := strings.TrimSpace(os.Getenv("AXON_DSH_DISABLE_PATCH")); disable == "1" || strings.EqualFold(disable, "true") {
		return false
	}
	binary = strings.TrimSpace(binary)
	if binary == "" {
		return false
	}
	cacheKey := binary
	if resolved, err := exec.LookPath(binary); err == nil && resolved != "" {
		cacheKey = resolved
		if fi, statErr := os.Stat(resolved); statErr == nil {
			cacheKey = fmt.Sprintf("%s|%d|%d", resolved, fi.ModTime().UnixNano(), fi.Size())
		}
	}

	dshPatchCacheMu.Lock()
	if supported, ok := dshPatchCache[cacheKey]; ok {
		dshPatchCacheMu.Unlock()
		return supported
	}
	dshPatchCacheMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), dshPatchProbeTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, binary, "--help").CombinedOutput()
	supported := err == nil && bytes.Contains(out, []byte("--patch"))

	dshPatchCacheMu.Lock()
	dshPatchCache[cacheKey] = supported
	dshPatchCacheMu.Unlock()
	return supported
}

func defaultDSHBridgeDir() string {
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".axon", "plugins", "dsh-bridge")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("axon-dsh-bridge-%d", os.Getuid()))
}

// materializeDSHBridgeFiles atomically writes the embedded Cordis plugin and patch YAML into baseDir
// using content-hashed filenames + temp-file rename so parallel processes never corrupt them.
func materializeDSHBridgeFiles(baseDir string) (string, error) {
	if strings.TrimSpace(baseDir) == "" {
		baseDir = defaultDSHBridgeDir()
	}
	if err := ensurePrivateDir(baseDir); err != nil {
		return "", fmt.Errorf("create dsh bridge dir: %w", err)
	}

	pluginHash := shortSHA256(embeddedDSHSubagentBridgePlugin)
	pluginPath := filepath.Join(baseDir, fmt.Sprintf("axon-dsh-subagent-bridge-%s.mjs", pluginHash))
	if err := writeFileAtomicIfAbsent(pluginPath, embeddedDSHSubagentBridgePlugin, 0o600); err != nil {
		return "", fmt.Errorf("materialize dsh bridge plugin: %w", err)
	}

	absPluginPath, err := filepath.Abs(pluginPath)
	if err != nil {
		absPluginPath = pluginPath
	}
	patchContent := []byte(fmt.Sprintf("- insert:\n    - id: axon-subagent-bridge\n      name: %s\n", strconv.Quote(absPluginPath)))
	patchHash := shortSHA256(patchContent)
	patchPath := filepath.Join(baseDir, fmt.Sprintf("patch-%s.yml", patchHash))
	if err := writeFileAtomicIfAbsent(patchPath, patchContent, 0o600); err != nil {
		return "", fmt.Errorf("materialize dsh bridge patch: %w", err)
	}
	return patchPath, nil
}

func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("bridge dir %q is not a real directory", dir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st != nil && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("bridge dir %q owned by unexpected uid %d", dir, st.Uid)
	}
	return nil
}

func shortSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

func writeFileAtomicIfAbsent(dst string, data []byte, perm os.FileMode) error {
	if info, err := os.Lstat(dst); err == nil && info.Mode().IsRegular() && info.Size() == int64(len(data)) {
		if existing, readErr := os.ReadFile(dst); readErr == nil && bytes.Equal(existing, data) {
			return nil
		}
	}
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".axon-dsh-bridge-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	success := false
	defer func() {
		if !success {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	success = true
	return nil
}

// newDSHBridgeSetup returns a TurnSpec.SetupBridge closure backed by an anonymous OS pipe
// passed to the child as fd 3 (AXON_DSH_BRIDGE_FD=3). Fail-open if pipe creation fails.
func newDSHBridgeSetup(parentSessionID string) func() ([]string, *os.File, func(), func(func(core.CanonicalEvent))) {
	return func() ([]string, *os.File, func(), func(func(core.CanonicalEvent))) {
		r, w, err := os.Pipe()
		if err != nil {
			return nil, nil, nil, nil
		}
		var closeOnce sync.Once
		cleanup := func() {
			closeOnce.Do(func() {
				_ = r.Close()
				_ = w.Close()
			})
		}
		state := newDSHBridgeState(parentSessionID)
		reader := func(emit func(core.CanonicalEvent)) {
			defer func() {
				_ = r.Close()
			}()
			readBridgeNDJSON(r, func(line []byte) {
				for _, ev := range ParseDSHBridgeLine(line, state) {
					emit(ev)
				}
			})
			for _, ev := range state.finalizePending() {
				emit(ev)
			}
		}
		return []string{dshBridgeEnvVar + "=3"}, w, cleanup, reader
	}
}

// readBridgeNDJSON reads newline-delimited JSON lines from r while safely handling partial
// reads, missing trailing newlines, and oversized corrupt lines.
func readBridgeNDJSON(r io.Reader, handleLine func(line []byte)) {
	br := bufio.NewReaderSize(r, 32*1024)
	var buf []byte
	discarding := false
	for {
		chunk, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			if !discarding {
				if len(buf)+len(chunk) > dshBridgeMaxLineBytes {
					buf = buf[:0]
					discarding = true
				} else {
					buf = append(buf, chunk...)
				}
			}
			continue
		}
		if len(chunk) > 0 {
			if discarding {
				// Reached newline (or EOF) ending the oversized line.
				discarding = false
				buf = buf[:0]
			} else {
				var line []byte
				if len(buf) > 0 {
					if len(buf)+len(chunk) <= dshBridgeMaxLineBytes {
						buf = append(buf, chunk...)
						line = bytes.TrimSpace(buf)
					}
					buf = buf[:0]
				} else {
					line = bytes.TrimSpace(chunk)
				}
				if len(line) > 0 {
					handleLine(line)
				}
			}
		}
		if err != nil {
			break
		}
	}
}

type dshBridgeRecord struct {
	Event           string         `json:"event"`
	SessionID       string         `json:"session_id"`
	ParentSessionID string         `json:"parent_session_id"`
	Origin          string         `json:"origin"`
	Title           string         `json:"title"`
	Model           string         `json:"model"`
	Task            string         `json:"task"`
	ToolName        string         `json:"tool_name"`
	CallID          string         `json:"call_id"`
	Args            map[string]any `json:"args"`
	IsError         bool           `json:"is_error"`
	Output          string         `json:"output"`
	DurationMs      int64          `json:"duration_ms"`
	Text            string         `json:"text"`
	Summary         string         `json:"summary"`
	Error           string         `json:"error"`
	TimestampMs     int64          `json:"ts"`
}

type dshSubagentRun struct {
	runID           string
	nativeID        string
	parentRunID     string
	depth           int
	model           string
	title           string
	task            string
	status          string
	latestStep      string
	stepCount       int
	summary         string
	errMsg          string
	revision        uint64
	startedAt       time.Time
	lastLifecycleAt time.Time
	lastEmittedSt   string
}

type dshBridgeState struct {
	parentSessionID  string
	runs             map[string]*dshSubagentRun
	throttleInterval time.Duration
	now              func() time.Time
}

func newDSHBridgeState(parentSessionID string) *dshBridgeState {
	return &dshBridgeState{
		parentSessionID:  strings.TrimSpace(parentSessionID),
		runs:             make(map[string]*dshSubagentRun),
		throttleInterval: dshBridgeLifecycleSpacing,
		now:              func() time.Time { return time.Now().UTC() },
	}
}

// stableNativeSubagentRunID returns a deterministic, filesystem-safe RunID that always satisfies
// core.ValidateSubagentRunID (`[a-zA-Z0-9_-]{1,128}`).
func stableNativeSubagentRunID(prefix, nativeID string) string {
	var clean strings.Builder
	for i := 0; i < len(nativeID) && clean.Len() < 48; i++ {
		c := nativeID[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			clean.WriteByte(c)
		} else {
			clean.WriteByte('_')
		}
	}
	sum := sha256.Sum256([]byte(prefix + ":" + nativeID))
	hash12 := hex.EncodeToString(sum[:6])
	if clean.Len() == 0 {
		return prefix + "_" + hash12
	}
	return prefix + "_" + clean.String() + "_" + hash12
}

// ParseDSHBridgeLine converts one NDJSON record emitted by the embedded DeepSeek Cordis bridge
// plugin into normalized core.EventSubagentEvent and core.EventSubagentLifecycle events.
func ParseDSHBridgeLine(line []byte, state *dshBridgeState) []core.CanonicalEvent {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	if state == nil {
		state = newDSHBridgeState("")
	}

	var rec dshBridgeRecord
	if err := json.Unmarshal(trimmed, &rec); err != nil {
		return nil
	}
	childSID := strings.TrimSpace(rec.SessionID)
	if childSID == "" {
		return nil
	}
	// Defense in depth: only process subagent records.
	if rec.Origin != "" && rec.Origin != "subagent" && strings.TrimSpace(rec.ParentSessionID) == "" {
		return nil
	}

	ts := state.now()
	if rec.TimestampMs > 0 {
		ts = time.UnixMilli(rec.TimestampMs).UTC()
	}

	run := state.getOrCreateRun(childSID, strings.TrimSpace(rec.ParentSessionID), ts)
	if m := strings.TrimSpace(rec.Model); m != "" {
		run.model = m
	}
	if t := strings.TrimSpace(rec.Title); t != "" {
		run.title = truncateMsg(t, 140)
	}

	var out []core.CanonicalEvent

	switch strings.TrimSpace(rec.Event) {
	case "session_start":
		if run.status == "" || run.status == "starting" || run.status == "completed" {
			run.status = "running"
		}
		out = append(out, state.buildLifecycleEvent(run, ts, true)...)

	case "task":
		if task := strings.TrimSpace(rec.Task); task != "" && run.task == "" {
			run.task = truncateMsg(task, 300)
			if run.title == "" {
				run.title = truncateMsg(task, 80)
			}
			out = append(out, state.buildLifecycleEvent(run, ts, true)...)
		}

	case "tool_call":
		if run.status == "" || run.status == "starting" || run.status == "completed" {
			run.status = "running"
		}
		toolName := firstNonEmpty(strings.TrimSpace(rec.ToolName), "tool")
		payload := buildToolCallPayload(rec.CallID, toolName, rec.Args, "", "", "")
		out = append(out, buildSubagentInnerEvent(run.runID, run.nativeID, "deepseek", core.EventWorkerToolCall, payload, ts))

		run.stepCount++
		run.latestStep = describeDSHToolStep(toolName, payload)
		out = append(out, state.buildLifecycleEvent(run, ts, false)...)

	case "tool_result":
		toolName := firstNonEmpty(strings.TrimSpace(rec.ToolName), "tool")
		status := "success"
		if rec.IsError {
			status = "error"
		}
		payload := buildToolResultPayload(rec.CallID, toolName, "", "", "", rec.Output, status, nil, rec.DurationMs, false)
		out = append(out, buildSubagentInnerEvent(run.runID, run.nativeID, "deepseek", core.EventWorkerToolResult, payload, ts))
		if rec.IsError && strings.TrimSpace(rec.Output) != "" {
			run.latestStep = truncateMsg(fmt.Sprintf("%s failed: %s", toolName, strings.TrimSpace(rec.Output)), 160)
			out = append(out, state.buildLifecycleEvent(run, ts, false)...)
		}

	case "assistant_message":
		txt := strings.TrimSpace(rec.Text)
		if txt != "" {
			run.summary = truncateMsg(txt, 1000)
			if run.latestStep == "" {
				run.latestStep = truncateMsg(txt, 140)
			}
			out = append(out, buildSubagentInnerEvent(run.runID, run.nativeID, "deepseek", core.EventWorkerDelta, marshalPayload(map[string]string{"delta": txt}), ts))
		}

	case "turn_stopping":
		if sum := strings.TrimSpace(rec.Summary); sum != "" {
			run.summary = truncateMsg(sum, 1000)
		}
		if run.status != "failed" && run.status != "cancelled" {
			run.status = "completed"
		}
		out = append(out, state.buildLifecycleEvent(run, ts, true)...)

	case "error":
		errMsg := firstNonEmpty(strings.TrimSpace(rec.Error), "subagent error")
		run.status = "failed"
		run.errMsg = truncateMsg(errMsg, 400)
		noticePayload := marshalPayload(map[string]string{
			"message": run.errMsg,
			"outcome": "failed",
		})
		out = append(out, buildSubagentInnerEvent(run.runID, run.nativeID, "deepseek", core.EventSystemNotice, noticePayload, ts))
		out = append(out, state.buildLifecycleEvent(run, ts, true)...)

	case "disposed":
		if sum := strings.TrimSpace(rec.Summary); sum != "" {
			run.summary = truncateMsg(sum, 1000)
		}
		outcome := "completed"
		msg := "subagent completed"
		if run.status == "failed" {
			outcome = "failed"
			msg = firstNonEmpty(run.errMsg, "subagent failed")
		} else if run.status == "cancelled" {
			outcome = "interrupted"
			msg = "subagent cancelled"
		} else {
			run.status = "completed"
		}
		noticePayload := marshalPayload(map[string]string{
			"message": msg,
			"outcome": outcome,
		})
		out = append(out, buildSubagentInnerEvent(run.runID, run.nativeID, "deepseek", core.EventSystemNotice, noticePayload, ts))
		out = append(out, state.buildLifecycleEvent(run, ts, true)...)
	}

	return out
}

func (s *dshBridgeState) getOrCreateRun(childSID, parentSID string, ts time.Time) *dshSubagentRun {
	if run, ok := s.runs[childSID]; ok {
		if run.parentRunID == "" && parentSID != "" {
			if parentRun, exists := s.runs[parentSID]; exists {
				run.parentRunID = parentRun.runID
				run.depth = parentRun.depth + 1
			}
		}
		return run
	}

	parentRunID := ""
	depth := 1
	if parentSID != "" {
		if parentRun, exists := s.runs[parentSID]; exists {
			parentRunID = parentRun.runID
			depth = parentRun.depth + 1
		}
	}
	run := &dshSubagentRun{
		runID:       stableNativeSubagentRunID("dsh", childSID),
		nativeID:    childSID,
		parentRunID: parentRunID,
		depth:       depth,
		status:      "running",
		startedAt:   ts,
	}
	s.runs[childSID] = run
	return run
}

func (s *dshBridgeState) buildLifecycleEvent(run *dshSubagentRun, ts time.Time, force bool) []core.CanonicalEvent {
	statusChanged := run.status != run.lastEmittedSt
	if !force && run.revision > 0 && !statusChanged && s.throttleInterval > 0 && ts.Sub(run.lastLifecycleAt) < s.throttleInterval {
		return nil
	}
	run.revision++
	run.lastLifecycleAt = ts
	run.lastEmittedSt = run.status
	durMs := ts.Sub(run.startedAt).Milliseconds()
	if durMs < 0 {
		durMs = 0
	}
	snap := core.SubagentLifecyclePayload{
		SubagentRunRef: core.SubagentRunRef{
			RunID:           run.runID,
			ParentSessionID: s.parentSessionID,
			ParentRunID:     run.parentRunID,
			Kind:            core.SubagentKindNative,
			Engine:          "deepseek",
			NativeID:        run.nativeID,
		},
		Revision:   run.revision,
		Model:      run.model,
		Title:      run.title,
		Task:       run.task,
		Status:     run.status,
		LatestStep: truncateMsg(run.latestStep, 160),
		StepCount:  run.stepCount,
		DurationMs: durMs,
		Summary:    truncateMsg(run.summary, 1000),
		Error:      truncateMsg(run.errMsg, 400),
		Depth:      run.depth,
		ReadOnly:   true,
		ObservedAt: ts,
	}
	return []core.CanonicalEvent{{
		Type:      core.EventSubagentLifecycle,
		Timestamp: ts,
		Payload:   marshalPayload(snap),
	}}
}

// finalizePending transitions any subagents still in non-terminal state when the dsh process
// exits to "unknown" (never fabricating "completed").
func (s *dshBridgeState) finalizePending() []core.CanonicalEvent {
	ts := s.now()
	var out []core.CanonicalEvent
	for _, run := range s.runs {
		if run.status == "starting" || run.status == "running" {
			run.status = "unknown"
			out = append(out, s.buildLifecycleEvent(run, ts, true)...)
		}
	}
	return out
}

func buildSubagentInnerEvent(runID, nativeID, engine string, innerType core.EventType, payload json.RawMessage, ts time.Time) core.CanonicalEvent {
	inner := core.SubagentInnerEventPayload{
		RunID:     runID,
		NativeID:  nativeID,
		Engine:    engine,
		InnerType: innerType,
		Payload:   payload,
	}
	return core.CanonicalEvent{
		Type:      core.EventSubagentEvent,
		Timestamp: ts,
		Payload:   marshalPayload(inner),
	}
}

func describeDSHToolStep(toolName string, toolPayload json.RawMessage) string {
	var data ToolEventData
	if json.Unmarshal(toolPayload, &data) == nil {
		if data.Title != "" && data.Summary != "" {
			return truncateMsg(data.Title+" · "+data.Summary, 160)
		}
		if data.Summary != "" {
			return truncateMsg(data.Summary, 160)
		}
	}
	return truncateMsg(toolName, 160)
}
