package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

const (
	defaultAgyTailerPollInterval = 400 * time.Millisecond
	defaultAgyTailerTTL          = 30 * time.Minute
	defaultAgyTailerThrottle     = 1500 * time.Millisecond
	defaultAgyRetryGraceWindow   = 3 * time.Minute
	agyTailerMaxLineBytes        = 4 * 1024 * 1024
	agyTailerMaxReadBytesPerTick = 8 * 1024 * 1024
	agyTailerMaxNestedDepth      = 4
)

var agyTaskStepPattern = regexp.MustCompile(`(?i)(?:/|\b)task-(\d+)\b`)

// agyTailerConfig customizes agySubagentTailer timings and allowed brain roots (mainly for tests).
type agyTailerConfig struct {
	AllowedRoots     []string
	PollInterval     time.Duration
	ObservationTTL   time.Duration
	ThrottleInterval time.Duration
	RetryGraceWindow time.Duration
	Now              func() time.Time
}

// agySubagentTailer incrementally tails Antigravity (agy) parent and child transcript.jsonl
// files using per-file byte offsets + partial-line buffers. It never re-reads full files on poll,
// strictly enforces brain-root path containment via EvalSymlinks, strips raw thinking text,
// survives parent turn completion until child terminal / handle Close / observation TTL, and
// auto-retires immediately if native ACP subagent_update arrives.
type agySubagentTailer struct {
	parentSessionID  string
	emit             func(core.CanonicalEvent)
	allowedRoots     []string
	pollInterval     time.Duration
	observationTTL   time.Duration
	throttleInterval time.Duration
	retryGraceWindow time.Duration
	now              func() time.Time

	activeChildren  atomic.Int32
	mu              sync.Mutex
	closed          bool
	retiredAll      bool
	retiredChildren map[string]struct{}
	parentNativeID  string
	parentTailer    *incrementalFileTailer
	parentSpawnMeta map[int]agyPendingSpawnMeta
	knownCallSteps  map[int]string // exact step_index -> callID (only when callID == "step_<N>")
	children        map[string]*agyChildWatcher
	startedLoop     bool
	stopCh          chan struct{}
	wakeCh          chan struct{}
	wg              sync.WaitGroup
}

type agyPendingSpawnMeta struct {
	Title string
	Task  string
	Model string
}

type agyChildStepMeta struct {
	ToolName      string
	Command       string
	Path          string
	Summary       string
	IsSendMessage bool
}

type agyChildWatcher struct {
	runID             string
	nativeID          string
	parentRunID       string
	parentCallID      string
	depth             int
	path              string
	tailer            *incrementalFileTailer
	model             string
	title             string
	task              string
	status            string
	latestStep        string
	stepCount         int
	summary           string
	sendMsgSummary    string
	errMsg            string
	revision          uint64
	startedAt         time.Time
	lastLifecycleAt   time.Time
	lastEmittedStatus string
	stepMeta          map[int]agyChildStepMeta
	runningSteps      map[int]struct{}
	sentParentMessage bool
	retryErrAt        time.Time
	retryErrMsg       string
	terminal          bool
}

func newAgySubagentTailer(parentSessionID string, emit func(core.CanonicalEvent), cfg agyTailerConfig) *agySubagentTailer {
	roots := cfg.AllowedRoots
	if len(roots) == 0 {
		roots = defaultAgyBrainRoots()
	}
	pollInterval := cfg.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultAgyTailerPollInterval
	}
	obsTTL := cfg.ObservationTTL
	if obsTTL <= 0 {
		obsTTL = defaultAgyTailerTTL
	}
	throttle := cfg.ThrottleInterval
	if throttle < 0 {
		throttle = 0
	} else if throttle == 0 {
		throttle = defaultAgyTailerThrottle
	}
	retryGrace := cfg.RetryGraceWindow
	if retryGrace <= 0 {
		retryGrace = defaultAgyRetryGraceWindow
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &agySubagentTailer{
		parentSessionID:  strings.TrimSpace(parentSessionID),
		emit:             emit,
		allowedRoots:     roots,
		pollInterval:     pollInterval,
		observationTTL:   obsTTL,
		throttleInterval: throttle,
		retryGraceWindow: retryGrace,
		now:              nowFn,
		retiredChildren:  make(map[string]struct{}),
		parentSpawnMeta:  make(map[int]agyPendingSpawnMeta),
		knownCallSteps:   make(map[int]string),
		children:         make(map[string]*agyChildWatcher),
		stopCh:           make(chan struct{}),
		wakeCh:           make(chan struct{}, 1),
	}
}

func defaultAgyBrainRoots() []string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return nil
	}
	return []string{
		filepath.Join(home, ".gemini", "antigravity-cli", "brain"),
		filepath.Join(home, ".gemini", "antigravity", "brain"),
	}
}

// NotifySubagentSpawn signals that the parent agy session invoked invoke_subagent or swarm.
// It starts incremental tailing on the parent's transcript.jsonl to discover child conversation IDs.
func (t *agySubagentTailer) NotifySubagentSpawn(parentNativeID, callID string) {
	parentNativeID = strings.TrimSpace(parentNativeID)
	callID = strings.TrimSpace(callID)
	if parentNativeID == "" || !isSafeAgyConversationID(parentNativeID) {
		return
	}

	t.mu.Lock()
	if t.closed || t.retiredAll {
		t.mu.Unlock()
		return
	}
	if stepIdx, ok := parseStepCallID(callID); ok {
		t.knownCallSteps[stepIdx] = callID
	}
	if t.parentTailer == nil || t.parentNativeID != parentNativeID {
		if path := resolveAgyTranscriptCandidate(parentNativeID, t.allowedRoots); path != "" {
			if validPath, _, err := validateAgyTranscriptPath(path, t.allowedRoots); err == nil {
				t.parentNativeID = parentNativeID
				t.parentTailer = newIncrementalFileTailer(validPath, t.allowedRoots)
			}
		}
	}
	t.ensureLoopLocked()
	t.mu.Unlock()

	t.nudge()
}

// WatchChildTranscript directly registers a child transcript path (or file:// URI) for incremental tailing.
// Returns an error if the path fails brain-root security validation.
func (t *agySubagentTailer) WatchChildTranscript(childNativeID, pathOrURI, parentRunID, parentCallID, title, task, model string, depth int) error {
	validPath, parsedID, err := validateAgyTranscriptPath(pathOrURI, t.allowedRoots)
	if err != nil {
		return err
	}
	childNativeID = strings.TrimSpace(childNativeID)
	if childNativeID == "" {
		childNativeID = parsedID
	} else if parsedID != "" && childNativeID != parsedID {
		return fmt.Errorf("%w: child conversation id %q does not match path id %q", errAgyPathRejected, childNativeID, parsedID)
	}
	if !isSafeAgyConversationID(childNativeID) {
		return fmt.Errorf("invalid agy child conversation id %q", childNativeID)
	}
	if depth <= 0 {
		depth = 1
	}

	t.mu.Lock()
	if t.closed || t.retiredAll {
		t.mu.Unlock()
		return nil
	}
	if _, retired := t.retiredChildren[childNativeID]; retired {
		t.mu.Unlock()
		return nil
	}
	ev := t.watchChildLocked(childNativeID, validPath, parentRunID, parentCallID, title, task, model, depth)
	t.ensureLoopLocked()
	t.mu.Unlock()

	if ev != nil && t.emit != nil {
		t.emit(*ev)
	}
	t.nudge()
	return nil
}

// HasActiveChildren reports lock-free whether any non-terminal agy child subagents are being tracked.
func (t *agySubagentTailer) HasActiveChildren() bool {
	return t != nil && t.activeChildren.Load() > 0
}

// RetireNative immediately stops tailing a specific child session once native ACP subagent_update
// takes over for that child, preventing duplicate cards and events.
func (t *agySubagentTailer) RetireNative(childSessionID string) {
	childSessionID = strings.TrimSpace(childSessionID)
	if childSessionID == "" {
		return
	}
	t.mu.Lock()
	t.retiredChildren[childSessionID] = struct{}{}
	delete(t.children, childSessionID)
	t.activeChildren.Store(int32(len(t.children)))
	t.mu.Unlock()
}

// RetireAllForParent stops the entire tailer immediately once native ACP subagent_update is observed
// on the parent handle, preventing duplicate cards across all subagents.
func (t *agySubagentTailer) RetireAllForParent() {
	t.mu.Lock()
	t.retiredAll = true
	t.children = make(map[string]*agyChildWatcher)
	t.activeChildren.Store(0)
	t.parentTailer = nil
	t.mu.Unlock()
	t.Close()
}

// Close stops the background polling loop and waits for it to exit cleanly. Safe to call multiple times.
func (t *agySubagentTailer) Close() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		t.wg.Wait()
		return
	}
	t.closed = true
	t.activeChildren.Store(0)
	close(t.stopCh)
	t.mu.Unlock()
	t.wg.Wait()
}

func (t *agySubagentTailer) ensureLoopLocked() {
	if t.startedLoop || t.closed || t.retiredAll {
		return
	}
	t.startedLoop = true
	t.wg.Add(1)
	go t.runLoop()
}

func (t *agySubagentTailer) nudge() {
	select {
	case t.wakeCh <- struct{}{}:
	default:
	}
}

func (t *agySubagentTailer) runLoop() {
	defer t.wg.Done()
	ticker := time.NewTicker(t.pollInterval)
	defer ticker.Stop()

	// Run one immediate pass on start so newly-notified spawns are discovered without waiting a full tick.
	t.pollOnce()

	for {
		select {
		case <-t.stopCh:
			return
		case <-t.wakeCh:
			t.pollOnce()
		case <-ticker.C:
			t.pollOnce()
		}
	}
}

// pollOnce performs a single incremental read pass over the parent transcript and all active child
// transcripts, emitting normalized events outside the lock.
func (t *agySubagentTailer) pollOnce() {
	var toEmit []core.CanonicalEvent

	t.mu.Lock()
	if t.closed || t.retiredAll {
		t.mu.Unlock()
		return
	}
	now := t.now()

	// 1. Incrementally scan parent transcript for newly completed invoke_subagent / swarm spawns.
	if t.parentTailer != nil {
		if !t.parentTailer.hasStat && t.parentNativeID != "" {
			if cand := resolveAgyTranscriptCandidate(t.parentNativeID, t.allowedRoots); cand != "" && cand != t.parentTailer.path {
				if validPath, _, err := validateAgyTranscriptPath(cand, t.allowedRoots); err == nil {
					t.parentTailer = newIncrementalFileTailer(validPath, t.allowedRoots)
				}
			}
		}
		if lines, reset, err := t.parentTailer.ReadNewLines(); err == nil {
			if reset {
				t.parentSpawnMeta = make(map[int]agyPendingSpawnMeta)
			}
			for _, line := range lines {
				toEmit = append(toEmit, t.processParentLineLocked(line)...)
			}
		}
	}

	// 2. Incrementally scan each active child transcript and enforce retry grace & observation TTL.
	for cid, child := range t.children {
		if _, retired := t.retiredChildren[cid]; retired || child.terminal {
			delete(t.children, cid)
			continue
		}

		lines, reset, err := child.tailer.ReadNewLines()
		if err != nil {
			// Path security error or unreadable file: stop watching cleanly without fabricating completion.
			if errors.Is(err, errAgyPathRejected) {
				delete(t.children, cid)
				continue
			}
		} else {
			if reset {
				child.stepMeta = make(map[int]agyChildStepMeta)
				child.runningSteps = make(map[int]struct{})
				child.retryErrAt = time.Time{}
				child.retryErrMsg = ""
			}
			for _, line := range lines {
				toEmit = append(toEmit, t.processChildLineLocked(child, line, now)...)
				if child.terminal {
					break
				}
			}
		}

		if child.terminal {
			delete(t.children, cid)
			continue
		}

		if !child.retryErrAt.IsZero() && t.retryGraceWindow > 0 && now.Sub(child.retryErrAt) >= t.retryGraceWindow {
			child.status = "failed"
			child.errMsg = firstNonEmpty(child.retryErrMsg, "subagent retry exhausted")
			child.terminal = true
			toEmit = append(toEmit, buildSubagentInnerEvent(child.runID, child.nativeID, "agy", core.EventSystemNotice, marshalPayload(map[string]string{"message": child.errMsg, "outcome": "failed"}), now))
			toEmit = append(toEmit, t.buildChildLifecycleLocked(child, now, true)...)
			delete(t.children, cid)
			continue
		}

		if t.observationTTL > 0 && now.Sub(child.startedAt) >= t.observationTTL {
			child.status = "unknown"
			child.errMsg = "observation TTL expired"
			child.terminal = true
			toEmit = append(toEmit, t.buildChildLifecycleLocked(child, now, true)...)
			delete(t.children, cid)
		}
	}
	t.activeChildren.Store(int32(len(t.children)))
	t.mu.Unlock()

	if t.emit != nil {
		for _, ev := range toEmit {
			t.mu.Lock()
			dropped := t.closed || t.retiredAll
			t.mu.Unlock()
			if dropped {
				return
			}
			t.emit(ev)
		}
	}
}

func (t *agySubagentTailer) watchChildLocked(childNativeID, validPath, parentRunID, parentCallID, title, task, model string, depth int) *core.CanonicalEvent {
	if existing, ok := t.children[childNativeID]; ok {
		if existing.parentCallID == "" && parentCallID != "" {
			existing.parentCallID = parentCallID
		}
		if existing.title == "" && title != "" {
			existing.title = truncateMsg(title, 140)
		}
		if existing.task == "" && task != "" {
			existing.task = truncateMsg(task, 300)
		}
		if existing.model == "" && model != "" {
			existing.model = model
		}
		return nil
	}
	now := t.now()
	child := &agyChildWatcher{
		runID:        stableNativeSubagentRunID("agy", childNativeID),
		nativeID:     childNativeID,
		parentRunID:  parentRunID,
		parentCallID: parentCallID,
		depth:        depth,
		path:         validPath,
		tailer:       newIncrementalFileTailer(validPath, t.allowedRoots),
		model:        strings.TrimSpace(model),
		title:        truncateMsg(strings.TrimSpace(title), 140),
		task:         truncateMsg(strings.TrimSpace(task), 300),
		status:       "running",
		startedAt:    now,
		stepMeta:     make(map[int]agyChildStepMeta),
		runningSteps: make(map[int]struct{}),
	}
	t.children[childNativeID] = child
	t.activeChildren.Store(int32(len(t.children)))
	evs := t.buildChildLifecycleLocked(child, now, true)
	if len(evs) > 0 {
		return &evs[0]
	}
	return nil
}

// agyTranscriptRow parses agy transcript.jsonl records while intentionally omitting the `thinking`
// field so raw model reasoning/thinking text is never retained or emitted.
type agyTranscriptRow struct {
	StepIndex int    `json:"step_index"`
	Source    string `json:"source"`
	Type      string `json:"type"`
	Status    string `json:"status"`
	CreatedAt string `json:"created_at"`
	Model     string `json:"model"`
	Content   string `json:"content"`
	Error     string `json:"error"`
	ExitCode  *int   `json:"exit_code"`
	ToolCalls []struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"tool_calls"`
}

func (t *agySubagentTailer) processParentLineLocked(line []byte) []core.CanonicalEvent {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var row agyTranscriptRow
	if err := json.Unmarshal(trimmed, &row); err != nil {
		return nil
	}
	switch row.Type {
	case "PLANNER_RESPONSE":
		for i, tc := range row.ToolCalls {
			if !isAgySubagentToolName(tc.Name) {
				continue
			}
			targetStep := row.StepIndex + 1 + i
			normArgs := unquoteAgyArgs(tc.Args)
			t.parentSpawnMeta[targetStep] = agyPendingSpawnMeta{
				Title: firstStringArg(normArgs, "Role", "role", "name", "TypeName", "title"),
				Task:  firstStringArg(normArgs, "Prompt", "prompt", "brief", "task"),
				Model: firstStringArg(normArgs, "Model", "model"),
			}
		}
	case "GENERIC":
		meta, hasMeta := t.parentSpawnMeta[row.StepIndex]
		if !hasMeta {
			return nil
		}
		delete(t.parentSpawnMeta, row.StepIndex)
		cleaned, _ := parseAgyGenericContent(row.Content)
		spawns := extractAgySpawnRefs(cleaned)
		if len(spawns) == 0 {
			return nil
		}
		parentCallID := t.knownCallSteps[row.StepIndex]
		var out []core.CanonicalEvent
		for _, sp := range spawns {
			if _, retired := t.retiredChildren[sp.ConversationID]; retired {
				continue
			}
			candidate := sp.LogURI
			if candidate == "" {
				candidate = resolveAgyTranscriptCandidate(sp.ConversationID, t.allowedRoots)
			}
			validPath, parsedID, err := validateAgyTranscriptPath(candidate, t.allowedRoots)
			if err != nil {
				continue
			}
			if sp.ConversationID != "" && parsedID != "" && sp.ConversationID != parsedID {
				continue
			}
			cid := sp.ConversationID
			if cid == "" {
				cid = parsedID
			}
			if ev := t.watchChildLocked(cid, validPath, "", parentCallID, meta.Title, meta.Task, meta.Model, 1); ev != nil {
				out = append(out, *ev)
			}
		}
		return out
	}
	return nil
}

func (t *agySubagentTailer) processChildLineLocked(child *agyChildWatcher, line []byte, now time.Time) []core.CanonicalEvent {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var row agyTranscriptRow
	if err := json.Unmarshal(trimmed, &row); err != nil {
		return nil
	}
	if m := strings.TrimSpace(row.Model); m != "" {
		child.model = m
	}

	ts := now
	if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(row.CreatedAt)); err == nil {
		ts = parsed.UTC()
	}

	var out []core.CanonicalEvent

	switch row.Type {
	case "PLANNER_RESPONSE":
		if len(row.ToolCalls) > 0 {
			child.retryErrAt = time.Time{}
			child.retryErrMsg = ""
			child.errMsg = ""
			if child.status == "" || child.status == "starting" {
				child.status = "running"
			}
			for i, tc := range row.ToolCalls {
				targetStep := row.StepIndex + 1 + i
				callID := fmt.Sprintf("step_%d", targetStep)
				normArgs := unquoteAgyArgs(tc.Args)
				cmdStr := firstStringArg(normArgs, "CommandLine", "command_line", "command", "cmd")
				pathStr := firstStringArg(normArgs, "Path", "TargetFile", "AbsolutePath", "path", "file_path", "SearchPath", "DirectoryPath")
				sumStr := firstStringArg(normArgs, "toolSummary", "summary", "Query", "query", "focus", "Description", "Role")

				isSendMsg := strings.EqualFold(strings.TrimSpace(tc.Name), "send_message")
				if isSendMsg {
					if msg := firstStringArg(normArgs, "Message", "message"); msg != "" {
						child.sendMsgSummary = truncateMsg(msg, 1000)
					}
				}

				child.stepMeta[targetStep] = agyChildStepMeta{
					ToolName:      tc.Name,
					Command:       cmdStr,
					Path:          pathStr,
					Summary:       sumStr,
					IsSendMessage: isSendMsg,
				}
				payload := buildToolCallPayload(callID, tc.Name, normArgs, cmdStr, pathStr, sumStr)
				out = append(out, buildSubagentInnerEvent(child.runID, child.nativeID, "agy", core.EventWorkerToolCall, payload, ts))
				child.stepCount++
				child.latestStep = describeDSHToolStep(tc.Name, payload)
			}
			out = append(out, t.buildChildLifecycleLocked(child, now, false)...)
			return out
		}

		// PLANNER_RESPONSE without tool calls: clean assistant response (never thinking).
		txt := strings.TrimSpace(row.Content)
		if txt != "" {
			deltaTxt := truncateMsg(txt, 4000)
			out = append(out, buildSubagentInnerEvent(child.runID, child.nativeID, "agy", core.EventWorkerDelta, marshalPayload(map[string]string{"delta": deltaTxt}), ts))
			if child.sendMsgSummary != "" {
				child.summary = child.sendMsgSummary
			} else {
				child.summary = truncateMsg(txt, 1000)
			}
		}

		stUpper := strings.ToUpper(strings.TrimSpace(row.Status))
		switch stUpper {
		case "ERROR":
			errMsg := firstNonEmpty(strings.TrimSpace(row.Error), "subagent error")
			child.status = "failed"
			child.errMsg = truncateMsg(errMsg, 400)
			child.terminal = true
			out = append(out, buildSubagentInnerEvent(child.runID, child.nativeID, "agy", core.EventSystemNotice, marshalPayload(map[string]string{"message": child.errMsg, "outcome": "failed"}), ts))
			out = append(out, t.buildChildLifecycleLocked(child, now, true)...)
		case "CANCELED", "CANCELLED":
			child.status = "cancelled"
			child.terminal = true
			out = append(out, buildSubagentInnerEvent(child.runID, child.nativeID, "agy", core.EventSystemNotice, marshalPayload(map[string]string{"message": "subagent cancelled", "outcome": "interrupted"}), ts))
			out = append(out, t.buildChildLifecycleLocked(child, now, true)...)
		case "DONE":
			child.retryErrAt = time.Time{}
			child.retryErrMsg = ""
			child.errMsg = ""
			// Only transition to completed when no background GENERIC tool steps remain RUNNING.
			if len(child.runningSteps) == 0 {
				if child.sendMsgSummary != "" && child.summary == "" {
					child.summary = child.sendMsgSummary
				}
				child.status = "completed"
				child.terminal = true
				out = append(out, buildSubagentInnerEvent(child.runID, child.nativeID, "agy", core.EventSystemNotice, marshalPayload(map[string]string{"message": "subagent completed", "outcome": "completed"}), ts))
				out = append(out, t.buildChildLifecycleLocked(child, now, true)...)
			}
		default:
			child.retryErrAt = time.Time{}
			child.retryErrMsg = ""
			child.errMsg = ""
		}

	case "GENERIC":
		if row.StepIndex <= 0 {
			return nil
		}
		meta := child.stepMeta[row.StepIndex]
		toolName := firstNonEmpty(meta.ToolName, "tool")
		callID := fmt.Sprintf("step_%d", row.StepIndex)
		cleaned, durMs := parseAgyGenericContent(row.Content)
		stUpper := strings.ToUpper(strings.TrimSpace(row.Status))

		if stUpper == "RUNNING" {
			child.runningSteps[row.StepIndex] = struct{}{}
			if cleaned != "" {
				payload := buildToolResultPayload(callID, toolName, meta.Command, meta.Path, meta.Summary, cleaned, "running", row.ExitCode, durMs, true)
				out = append(out, buildSubagentInnerEvent(child.runID, child.nativeID, "agy", core.EventWorkerToolResult, payload, ts))
			}
			return out
		}

		delete(child.runningSteps, row.StepIndex)
		status := "success"
		if stUpper == "ERROR" || stUpper == "CANCELED" || stUpper == "CANCELLED" || strings.TrimSpace(row.Error) != "" || (row.ExitCode != nil && *row.ExitCode != 0) {
			status = "error"
		}
		outText := cleaned
		if outText == "" {
			outText = strings.TrimSpace(row.Error)
		}
		payload := buildToolResultPayload(callID, toolName, meta.Command, meta.Path, meta.Summary, outText, status, row.ExitCode, durMs, false)
		out = append(out, buildSubagentInnerEvent(child.runID, child.nativeID, "agy", core.EventWorkerToolResult, payload, ts))

		if meta.IsSendMessage && status == "success" {
			child.sentParentMessage = true
		}

		// Discover nested grandchildren if this child invoked invoke_subagent / swarm.
		if isAgySubagentToolName(meta.ToolName) && child.depth < agyTailerMaxNestedDepth {
			for _, sp := range extractAgySpawnRefs(cleaned) {
				if _, retired := t.retiredChildren[sp.ConversationID]; retired {
					continue
				}
				candidate := sp.LogURI
				if candidate == "" {
					candidate = resolveAgyTranscriptCandidate(sp.ConversationID, t.allowedRoots)
				}
				validPath, parsedID, err := validateAgyTranscriptPath(candidate, t.allowedRoots)
				if err != nil {
					continue
				}
				if sp.ConversationID != "" && parsedID != "" && sp.ConversationID != parsedID {
					continue
				}
				cid := firstNonEmpty(sp.ConversationID, parsedID)
				if ev := t.watchChildLocked(cid, validPath, child.runID, "", meta.Summary, "", "", child.depth+1); ev != nil {
					out = append(out, *ev)
				}
			}
		}

	case "ERROR_MESSAGE":
		errMsg := firstNonEmptyAny(row.Error, row.Content, "subagent error")
		if isRetryableAgySubagentError(errMsg) {
			// agy logs ERROR_MESSAGE for every retryable transient attempt (e.g. attempt 1 EOF)
			// and retries automatically within seconds. Keep tailing during the retry grace window
			// so transient network blips never freeze healthy children as permanently failed.
			child.status = "running"
			child.retryErrAt = now
			child.retryErrMsg = truncateMsg(errMsg, 400)
			child.latestStep = truncateMsg("上游瞬时波动，自动重试中："+errMsg, 160)
			out = append(out, buildSubagentInnerEvent(child.runID, child.nativeID, "agy", core.EventSystemNotice, marshalPayload(map[string]string{"message": "⚠️ 上游瞬时异常，等待子 Agent 自动重试：" + child.retryErrMsg}), ts))
			out = append(out, t.buildChildLifecycleLocked(child, now, true)...)
			return out
		}
		child.status = "failed"
		child.errMsg = truncateMsg(errMsg, 400)
		child.terminal = true
		out = append(out, buildSubagentInnerEvent(child.runID, child.nativeID, "agy", core.EventSystemNotice, marshalPayload(map[string]string{"message": child.errMsg, "outcome": "failed"}), ts))
		out = append(out, t.buildChildLifecycleLocked(child, now, true)...)

	case "SYSTEM_MESSAGE":
		stUpper := strings.ToUpper(strings.TrimSpace(row.Status))
		if stUpper == "CANCELED" || stUpper == "CANCELLED" {
			child.runningSteps = make(map[int]struct{})
			child.status = "cancelled"
			child.terminal = true
			out = append(out, buildSubagentInnerEvent(child.runID, child.nativeID, "agy", core.EventSystemNotice, marshalPayload(map[string]string{"message": "subagent cancelled", "outcome": "interrupted"}), ts))
			out = append(out, t.buildChildLifecycleLocked(child, now, true)...)
			return out
		}
		if isAgyForceCancelNotice(row.Content) {
			child.runningSteps = make(map[int]struct{})
		} else if taskSteps := extractAgyTaskStepIndices(row.Content); len(taskSteps) > 0 {
			for _, stepIdx := range taskSteps {
				delete(child.runningSteps, stepIdx)
			}
		}
	}

	return out
}

func (t *agySubagentTailer) buildChildLifecycleLocked(child *agyChildWatcher, now time.Time, force bool) []core.CanonicalEvent {
	statusChanged := child.status != child.lastEmittedStatus
	if !force && child.revision > 0 && !statusChanged && t.throttleInterval > 0 && now.Sub(child.lastLifecycleAt) < t.throttleInterval {
		return nil
	}
	child.revision++
	child.lastLifecycleAt = now
	child.lastEmittedStatus = child.status
	durMs := now.Sub(child.startedAt).Milliseconds()
	if durMs < 0 {
		durMs = 0
	}
	snap := core.SubagentLifecyclePayload{
		SubagentRunRef: core.SubagentRunRef{
			RunID:           child.runID,
			ParentSessionID: t.parentSessionID,
			ParentRunID:     child.parentRunID,
			ParentCallID:    child.parentCallID,
			Kind:            core.SubagentKindNative,
			Engine:          "agy",
			NativeID:        child.nativeID,
		},
		Revision:   child.revision,
		Model:      child.model,
		Title:      child.title,
		Task:       child.task,
		Status:     child.status,
		LatestStep: truncateMsg(child.latestStep, 160),
		StepCount:  child.stepCount,
		DurationMs: durMs,
		Summary:    truncateMsg(child.summary, 1000),
		Error:      truncateMsg(child.errMsg, 400),
		Depth:      child.depth,
		ReadOnly:   true,
		ObservedAt: now,
	}
	return []core.CanonicalEvent{{
		Type:      core.EventSubagentLifecycle,
		Timestamp: now,
		Payload:   marshalPayload(snap),
	}}
}

// --- Incremental byte-offset file tailer ---

type incrementalFileTailer struct {
	path         string
	allowedRoots []string
	offset       int64
	partial      []byte
	discardLine  bool
	inode        uint64
	dev          uint64
	hasStat      bool
}

func newIncrementalFileTailer(path string, allowedRoots []string) *incrementalFileTailer {
	return &incrementalFileTailer{
		path:         path,
		allowedRoots: allowedRoots,
	}
}

// ReadNewLines incrementally reads only newly appended bytes from the file, preserving partial
// lines across calls, handling delayed file creation, and resetting cleanly on truncation or
// inode replacement. Re-validates path containment on every read to block mid-run symlink swaps.
func (f *incrementalFileTailer) ReadNewLines() (lines [][]byte, reset bool, err error) {
	validPath, _, err := validateAgyTranscriptPath(f.path, f.allowedRoots)
	if err != nil {
		return nil, false, err
	}

	// Open non-blocking and without following a swapped leaf symlink so FIFOs cannot stall
	// Close() and TOCTOU symlink replacement is rejected at open time.
	fp, err := os.OpenFile(validPath, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		if errors.Is(err, syscall.ELOOP) {
			return nil, false, errAgyPathRejected
		}
		return nil, false, err
	}
	defer fp.Close()

	info, err := fp.Stat()
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, errAgyPathRejected
	}

	size := info.Size()
	var inode, dev uint64
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		inode = st.Ino
		dev = uint64(st.Dev)
	}

	if f.hasStat && (inode != f.inode || dev != f.dev || size < f.offset) {
		f.offset = 0
		f.partial = f.partial[:0]
		f.discardLine = false
		reset = true
	}
	f.inode = inode
	f.dev = dev
	f.hasStat = true

	if size == f.offset {
		return nil, reset, nil
	}
	if _, err := fp.Seek(f.offset, io.SeekStart); err != nil {
		return nil, reset, err
	}

	var buf [32 * 1024]byte
	var readTotal int64
	for readTotal < agyTailerMaxReadBytesPerTick {
		n, readErr := fp.Read(buf[:])
		if n > 0 {
			f.offset += int64(n)
			readTotal += int64(n)
			chunk := buf[:n]
			for len(chunk) > 0 {
				nl := bytes.IndexByte(chunk, '\n')
				if nl < 0 {
					if !f.discardLine {
						if len(f.partial)+len(chunk) > agyTailerMaxLineBytes {
							f.partial = f.partial[:0]
							f.discardLine = true
						} else {
							f.partial = append(f.partial, chunk...)
						}
					}
					break
				}
				seg := chunk[:nl]
				chunk = chunk[nl+1:]
				if f.discardLine {
					f.discardLine = false
					f.partial = f.partial[:0]
					continue
				}
				var complete []byte
				if len(f.partial) > 0 {
					if len(f.partial)+len(seg) <= agyTailerMaxLineBytes {
						complete = make([]byte, len(f.partial)+len(seg))
						copy(complete, f.partial)
						copy(complete[len(f.partial):], seg)
					}
					f.partial = f.partial[:0]
				} else {
					complete = make([]byte, len(seg))
					copy(complete, seg)
				}
				if trimmed := bytes.TrimSpace(complete); len(trimmed) > 0 {
					lines = append(lines, trimmed)
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return lines, reset, readErr
		}
	}
	return lines, reset, nil
}

// --- Path security & spawn extraction helpers ---

var errAgyPathRejected = errors.New("agy transcript path rejected by brain-root security policy")

func isSafeAgyConversationID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isAlpha && !isDigit && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func resolveAgyTranscriptCandidate(conversationID string, roots []string) string {
	if !isSafeAgyConversationID(conversationID) {
		return ""
	}
	var firstExisting string
	var bestMod int64
	var fallback string
	for _, root := range roots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		cand := filepath.Join(root, conversationID, ".system_generated", "logs", "transcript.jsonl")
		if fallback == "" {
			fallback = cand
		}
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			if firstExisting == "" || info.ModTime().UnixNano() > bestMod {
				firstExisting = cand
				bestMod = info.ModTime().UnixNano()
			}
		}
	}
	if firstExisting != "" {
		return firstExisting
	}
	return fallback
}

// validateAgyTranscriptPath resolves symlinks (including for not-yet-created files via their
// deepest existing ancestor while rejecting dangling symlinks) and enforces that the path stays
// strictly inside `<allowedRoot>/<uuid>/.system_generated/logs/transcript.jsonl`.
func validateAgyTranscriptPath(pathOrURI string, allowedRoots []string) (string, string, error) {
	raw := strings.TrimSpace(pathOrURI)
	if raw == "" || strings.ContainsRune(raw, '\x00') {
		return "", "", errAgyPathRejected
	}
	if strings.HasPrefix(raw, "file://") {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") {
			return "", "", errAgyPathRejected
		}
		raw = u.Path
	} else if strings.Contains(raw, "://") {
		return "", "", errAgyPathRejected
	}

	// Reject any raw `..` traversal component before cleaning.
	for _, seg := range strings.Split(filepath.ToSlash(raw), "/") {
		if seg == ".." {
			return "", "", errAgyPathRejected
		}
	}
	if !filepath.IsAbs(raw) {
		return "", "", errAgyPathRejected
	}
	cleanTarget := filepath.Clean(raw)

	resolvedTarget, err := resolvePathHandlingMissing(cleanTarget)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", errAgyPathRejected, err)
	}

	for _, root := range allowedRoots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		absRoot, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		resolvedRoot, err := resolvePathHandlingMissing(filepath.Clean(absRoot))
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(resolvedRoot, resolvedTarget)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			continue
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) == 4 &&
			isSafeAgyConversationID(parts[0]) &&
			parts[1] == ".system_generated" &&
			parts[2] == "logs" &&
			parts[3] == "transcript.jsonl" {
			return resolvedTarget, parts[0], nil
		}
	}
	return "", "", errAgyPathRejected
}

// resolvePathHandlingMissing resolves symlinks for existing paths, and for not-yet-created paths
// walks up to the deepest existing ancestor (rejecting any symlink that fails resolution / dangles)
// and re-appends the clean missing suffix.
func resolvePathHandlingMissing(cleanAbs string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(cleanAbs); err == nil {
		return filepath.Clean(resolved), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	// Check if cleanAbs itself is a dangling symlink before walking parents.
	if fi, err := os.Lstat(cleanAbs); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("dangling symlink rejected")
	}

	var missing []string
	cur := cleanAbs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", os.ErrNotExist
		}
		missing = append(missing, filepath.Base(cur))
		cur = parent
		if fi, err := os.Lstat(cur); err == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				// Reject dangling symlink ancestors; valid symlinks must resolve cleanly.
				if _, evalErr := filepath.EvalSymlinks(cur); evalErr != nil {
					return "", errors.New("dangling symlink ancestor rejected")
				}
			}
			resolvedBase, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", err
			}
			// Reverse missing suffix and join cleanly.
			parts := make([]string, 0, len(missing)+1)
			parts = append(parts, resolvedBase)
			for i := len(missing) - 1; i >= 0; i-- {
				parts = append(parts, missing[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
}

type agySpawnRef struct {
	ConversationID string
	LogURI         string
}

func extractAgySpawnRefs(text string) []agySpawnRef {
	if !strings.Contains(text, "conversationId") && !strings.Contains(text, "logAbsoluteUri") {
		return nil
	}
	var out []agySpawnRef
	seen := make(map[string]struct{})
	add := func(cid, uri string) {
		cid = strings.TrimSpace(cid)
		uri = strings.TrimSpace(uri)
		if cid == "" && uri == "" {
			return
		}
		key := cid + "|" + uri
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		out = append(out, agySpawnRef{ConversationID: cid, LogURI: uri})
	}

	// Scan for embedded JSON objects inside tool output (e.g. "Created the following subagent:\n{...}").
	for i := 0; i < len(text); i++ {
		if text[i] != '{' {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(text[i:]))
		var obj map[string]any
		if err := dec.Decode(&obj); err != nil {
			continue
		}
		cid, _ := obj["conversationId"].(string)
		uri, _ := obj["logAbsoluteUri"].(string)
		if cid != "" || uri != "" {
			add(cid, uri)
		}
		if offset := int(dec.InputOffset()); offset > 0 {
			i += offset - 1
		}
	}
	return out
}

func isAgySubagentToolName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return lower == "invoke_subagent" || lower == "swarm" || strings.HasSuffix(lower, ":invoke_subagent") || strings.HasSuffix(lower, ":swarm")
}

func isRetryableAgySubagentError(errMsg string) bool {
	lower := strings.ToLower(strings.TrimSpace(errMsg))
	if lower == "" {
		return false
	}
	for _, needle := range []string{
		"api error (attempt ",
		": eof",
		"unexpected eof",
		"timeout",
		"timed out",
		"deadline exceeded",
		"connection reset",
		"connection refused",
		"broken pipe",
		"tls handshake",
		"http2:",
		" 429",
		"status 429",
		"rate limit",
		"too many requests",
		"resource_exhausted",
		"resource exhausted",
		" 502",
		" 503",
		" 504",
		"bad gateway",
		"service unavailable",
		"temporarily unavailable",
		"overloaded",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return lower == "eof"
}

func isAgyForceCancelNotice(content string) bool {
	lower := strings.ToLower(content)
	return strings.Contains(lower, "force cancellation") ||
		strings.Contains(lower, "subagents and background tasks have been stopped")
}

func extractAgyTaskStepIndices(content string) []int {
	matches := agyTaskStepPattern.FindAllStringSubmatch(content, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[int]struct{}, len(matches))
	out := make([]int, 0, len(matches))
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || n <= 0 {
			continue
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	return out
}

// --- Isolated acpHandle hooks (keeps acp_handle.go diff minimal) ---

func (h *acpHandle) maybeNotifyAgySubagentSpawn(toolName, callID string) {
	if h == nil || h.driver == nil || h.driver.Name() != "agy" || !isAgySubagentToolName(toolName) {
		return
	}
	h.mu.Lock()
	if h.closed || h.agyTailerRetired {
		h.mu.Unlock()
		return
	}
	parentNativeID := h.nativeID
	if parentNativeID == "" {
		parentNativeID = h.acpSessionID
	}
	if h.agyTailer == nil {
		h.agyTailer = newAgySubagentTailer(h.req.SessionID, func(ev core.CanonicalEvent) {
			h.lastEventUnixNs.Store(time.Now().UnixNano())
			h.emit(ev)
		}, agyTailerConfig{})
	}
	tailer := h.agyTailer
	h.mu.Unlock()

	if tailer != nil && parentNativeID != "" {
		tailer.NotifySubagentSpawn(parentNativeID, callID)
	}
}

func (h *acpHandle) retireAgyTailer(childSessionID string) {
	if h == nil {
		return
	}
	childSessionID = strings.TrimSpace(childSessionID)
	h.mu.Lock()
	if childSessionID == "" {
		h.agyTailerRetired = true
	}
	tailer := h.agyTailer
	if childSessionID == "" {
		h.agyTailer = nil
	}
	h.mu.Unlock()
	if tailer == nil {
		return
	}
	if childSessionID != "" {
		tailer.RetireNative(childSessionID)
	} else {
		tailer.RetireAllForParent()
	}
}

func (h *acpHandle) closeAgyTailer() {
	if h == nil {
		return
	}
	h.mu.Lock()
	tailer := h.agyTailer
	h.agyTailer = nil
	h.mu.Unlock()
	if tailer != nil {
		tailer.Close()
	}
}
