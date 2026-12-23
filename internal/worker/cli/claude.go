package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

var claudeCapProbeTimeout = 3 * time.Second

type claudeCapEntry struct {
	once                sync.Once
	forwardSubagentText bool
}

var claudeCapCache sync.Map // map[string]*claudeCapEntry

func probeClaudeForwardSubagentText(binary string) bool {
	if v, ok := parseEnvBool("AXON_CLAUDE_FORWARD_SUBAGENT_TEXT"); ok {
		return v
	}
	bin := strings.TrimSpace(binary)
	if bin == "" {
		bin = "claude"
	}
	val, _ := claudeCapCache.LoadOrStore(bin, &claudeCapEntry{})
	entry := val.(*claudeCapEntry)
	entry.once.Do(func() {
		timeout := claudeCapProbeTimeout
		if timeout <= 0 {
			timeout = 3 * time.Second
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "--help")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			if cmd.Process != nil {
				return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
			return nil
		}
		cmd.WaitDelay = 500 * time.Millisecond
		out, err := cmd.CombinedOutput()
		if err == nil || len(out) > 0 {
			entry.forwardSubagentText = strings.Contains(string(out), "--forward-subagent-text")
		}
	})
	return entry.forwardSubagentText
}

// ClaudeDriver drives the official Claude Code CLI (`claude`) via stream-json + --resume.
// It is strictly stateless; per-turn subagent tracking lives inside claudeTurnParser.
type ClaudeDriver struct {
	Binary string
}

func NewClaudeAdapter(binary string) *Adapter {
	if binary == "" {
		binary = "claude"
	}
	return NewAdapter(&ClaudeDriver{Binary: binary})
}

func (d *ClaudeDriver) Name() string { return "claude" }

func (d *ClaudeDriver) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{
		SupportsResume:        true,
		SupportsMCP:           true,
		SupportsNativeHandoff: true,
		SupportsHistoryImport: true,
		AllowBackground:       false,
	}
}

func (d *ClaudeDriver) ModelCatalog() core.WorkerModelCatalog {
	return discoverClaudeCatalog()
}

func (d *ClaudeDriver) BuildTurn(req worker.StartWorkerReq, nativeSessionID, prompt string) TurnSpec {
	args := []string{"-p", "--output-format", "stream-json", "--verbose", "--dangerously-skip-permissions"}
	if probeClaudeForwardSubagentText(d.Binary) {
		args = append(args, "--forward-subagent-text")
	}
	for _, dir := range req.ExtraDirs {
		if dir != "" && dir != req.Workdir {
			args = append(args, "--add-dir", dir)
		}
	}
	if nativeSessionID != "" {
		args = append(args, "--resume", nativeSessionID)
	}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	args = append(args, prompt)
	return TurnSpec{
		Command: d.Binary,
		Args:    args,
		Workdir: req.Workdir,
	}
}

// NewTurnParser allocates an isolated per-turn stateful parser for concurrent-safe
// parent/child subagent correlation without mutating ClaudeDriver.
func (d *ClaudeDriver) NewTurnParser() TurnParser {
	return newClaudeTurnParser()
}

func (d *ClaudeDriver) ParseLine(line []byte) ([]core.CanonicalEvent, string) {
	return newClaudeTurnParser().ParseLine(line)
}

func (d *ClaudeDriver) NativeResumeCommand(workdir, nativeSessionID string) (worker.NativeCommand, error) {
	if nativeSessionID == "" {
		return worker.NativeCommand{}, fmt.Errorf("claude session has no native session_id yet")
	}
	return worker.NativeCommand{
		Workdir:         workdir,
		Adapter:         d.Name(),
		NativeSessionID: nativeSessionID,
		Command:         d.Binary,
		Args:            []string{"--resume", nativeSessionID},
	}, nil
}

type claudeToolInfo struct {
	name        string
	isSubagent  bool
	runID       string
	parentRunID string
	task        string
	startedAt   time.Time
	revision    uint64
}

type claudeSubagentState struct {
	runID          string
	parentRunID    string
	parentCallID   string
	nativeID       string
	title          string
	task           string
	model          string
	depth          int
	status         string
	latestStep     string
	stepCount      int
	summary        string
	errMsg         string
	revision       uint64
	startedAt      time.Time
	lastEmitAt     time.Time
	lastEmitStatus string
	lastEmitStep   string
	lastEmitCount  int
}

type claudeTurnParser struct {
	toolCalls         map[string]*claudeToolInfo
	activeRuns        map[string]*claudeSubagentState
	lifecycleThrottle time.Duration
	nowFn             func() time.Time
}

func newClaudeTurnParser() *claudeTurnParser {
	return &claudeTurnParser{
		toolCalls:         make(map[string]*claudeToolInfo),
		activeRuns:        make(map[string]*claudeSubagentState),
		lifecycleThrottle: subagentLifecycleThrottle,
		nowFn:             func() time.Time { return time.Now().UTC() },
	}
}

func isClaudeSubagentTool(name string) bool {
	return name == "Agent" || name == "Task"
}

func describeClaudeToolStep(name string, input map[string]any) string {
	var cmd, path, summary string
	if input != nil {
		cmd = firstStringArg(input, "command", "cmd", "script")
		path = firstStringArg(input, "file_path", "filePath", "path", "Path")
		summary = firstStringArg(input, "description", "pattern", "query", "prompt", "url")
	}
	switch {
	case cmd != "":
		return truncateMsg(name+": "+cleanCommandSummary(cmd), 160)
	case path != "":
		return truncateMsg(name+": "+compactPathSummary(path, input), 160)
	case summary != "":
		return truncateMsg(name+": "+summary, 160)
	default:
		return truncateMsg(name, 160)
	}
}

func (p *claudeTurnParser) now() time.Time {
	if p.nowFn != nil {
		return p.nowFn()
	}
	return time.Now().UTC()
}

func (p *claudeTurnParser) startSubagentRun(callID, toolName string, input map[string]any, parentRunID string, depth int, now time.Time) (*claudeSubagentState, core.CanonicalEvent) {
	runID := newNativeSubagentRunID("claude")
	title := ""
	task := ""
	model := ""
	if input != nil {
		title = truncateMsg(firstStringArg(input, "description", "name", "subagent_type"), 120)
		task = truncateMsg(firstStringArg(input, "prompt", "task", "description"), 300)
		model = firstStringArg(input, "model")
	}
	if title == "" {
		title = toolName
	}
	if depth <= 0 {
		depth = 1
	}

	st := &claudeSubagentState{
		runID:        runID,
		parentRunID:  parentRunID,
		parentCallID: callID,
		nativeID:     callID,
		title:        title,
		task:         task,
		model:        model,
		depth:        depth,
		status:       "starting",
		startedAt:    now,
	}
	if callID != "" {
		p.activeRuns[callID] = st
		p.toolCalls[callID] = &claudeToolInfo{
			name:        toolName,
			isSubagent:  true,
			runID:       runID,
			parentRunID: parentRunID,
			task:        task,
			startedAt:   now,
			revision:    1,
		}
	}
	ev, _ := p.maybeBuildLifecycleEvent(st, now, true)
	return st, ev
}

func (p *claudeTurnParser) ensureSubagentState(parentToolUseID string, now time.Time) *claudeSubagentState {
	if st, ok := p.activeRuns[parentToolUseID]; ok {
		return st
	}
	st := &claudeSubagentState{
		runID:        newNativeSubagentRunID("claude"),
		parentCallID: parentToolUseID,
		nativeID:     parentToolUseID,
		title:        "Agent",
		depth:        1,
		status:       "running",
		startedAt:    now,
	}
	p.activeRuns[parentToolUseID] = st
	if _, exists := p.toolCalls[parentToolUseID]; !exists {
		p.toolCalls[parentToolUseID] = &claudeToolInfo{
			name:       "Agent",
			isSubagent: true,
			runID:      st.runID,
			startedAt:  now,
		}
	}
	return st
}

func (p *claudeTurnParser) maybeBuildLifecycleEvent(st *claudeSubagentState, now time.Time, force bool) (core.CanonicalEvent, bool) {
	statusChanged := st.status != st.lastEmitStatus
	contentChanged := st.latestStep != st.lastEmitStep || st.stepCount != st.lastEmitCount
	shouldEmit := force || st.revision == 0 || statusChanged || (contentChanged && now.Sub(st.lastEmitAt) >= p.lifecycleThrottle)
	if !shouldEmit {
		return core.CanonicalEvent{}, false
	}
	st.revision++
	st.lastEmitAt = now
	st.lastEmitStatus = st.status
	st.lastEmitStep = st.latestStep
	st.lastEmitCount = st.stepCount
	if info := p.toolCalls[st.nativeID]; info != nil {
		info.revision = st.revision
	}

	dur := now.Sub(st.startedAt).Milliseconds()
	if dur < 0 {
		dur = 0
	}
	snap := core.SubagentLifecyclePayload{
		SubagentRunRef: core.SubagentRunRef{
			RunID:        st.runID,
			ParentRunID:  st.parentRunID,
			ParentCallID: st.parentCallID,
			Kind:         core.SubagentKindNative,
			Engine:       "claude",
			NativeID:     st.nativeID,
		},
		Revision:   st.revision,
		Model:      st.model,
		Title:      st.title,
		Task:       st.task,
		Status:     st.status,
		LatestStep: truncateMsg(st.latestStep, 160),
		StepCount:  st.stepCount,
		DurationMs: dur,
		Summary:    truncateMsg(st.summary, 1000),
		Error:      truncateMsg(st.errMsg, 400),
		Depth:      st.depth,
		ReadOnly:   true,
		ObservedAt: now,
	}
	return core.CanonicalEvent{
		Type:      core.EventSubagentLifecycle,
		Timestamp: now,
		Payload:   marshalPayload(snap),
	}, true
}

func wrapClaudeSubagentEvent(st *claudeSubagentState, innerType core.EventType, payload json.RawMessage, now time.Time) core.CanonicalEvent {
	return core.CanonicalEvent{
		Type:      core.EventSubagentEvent,
		Timestamp: now,
		Payload: marshalPayload(core.SubagentInnerEventPayload{
			RunID:     st.runID,
			NativeID:  st.nativeID,
			Engine:    "claude",
			InnerType: innerType,
			Payload:   payload,
		}),
	}
}

func (p *claudeTurnParser) finalizeSubagent(st *claudeSubagentState, isError bool, output string, now time.Time) (core.CanonicalEvent, bool) {
	prevStatus := st.status
	prevSummary := st.summary
	prevErr := st.errMsg

	if isError {
		st.status = "failed"
		if trimmed := strings.TrimSpace(output); trimmed != "" {
			st.errMsg = truncateMsg(trimmed, 400)
		}
	} else {
		if st.status != "failed" {
			st.status = "completed"
		}
		if trimmed := strings.TrimSpace(output); trimmed != "" {
			st.summary = truncateMsg(trimmed, 1000)
		}
	}

	changed := st.status != prevStatus || st.summary != prevSummary || st.errMsg != prevErr
	if !changed && isTerminalSubagentStatus(prevStatus) {
		return core.CanonicalEvent{}, false
	}
	return p.maybeBuildLifecycleEvent(st, now, true)
}

type claudeModelUsageEntry struct {
	InputTokens     int64  `json:"inputTokens"`
	OutputTokens    int64  `json:"outputTokens"`
	ContextWindow   int64  `json:"contextWindow"`
	MaxOutputTokens int64  `json:"maxOutputTokens"`
	CanonicalModel  string `json:"canonicalModel"`
}

type claudeStreamLine struct {
	Type            string                           `json:"type"`
	Subtype         string                           `json:"subtype"`
	SessionID       string                           `json:"session_id"`
	ParentToolUseID string                           `json:"parent_tool_use_id"`
	Result          string                           `json:"result"`
	IsError         bool                             `json:"is_error"`
	TotalCostUSD    float64                          `json:"total_cost_usd"`
	Usage           map[string]any                   `json:"usage"`
	ModelUsage      map[string]claudeModelUsageEntry `json:"modelUsage"`
	Message         struct {
		Model   string         `json:"model"`
		Usage   map[string]any `json:"usage"`
		Content []struct {
			Type      string         `json:"type"`
			Text      string         `json:"text"`
			ID        string         `json:"id"`
			Name      string         `json:"name"`
			Input     map[string]any `json:"input"`
			ToolUseID string         `json:"tool_use_id"`
			Content   any            `json:"content"`
			IsError   bool           `json:"is_error"`
		} `json:"content"`
	} `json:"message"`
}

func (p *claudeTurnParser) ParseLine(line []byte) ([]core.CanonicalEvent, string) {
	var raw claudeStreamLine
	if err := json.Unmarshal(line, &raw); err != nil {
		return nil, ""
	}
	now := p.now()

	// ALWAYS check parent_tool_use_id FIRST so child subagent events never overwrite
	// parent nativeID, never emit parent terminal notices, and never pollute parent usage.
	if parentToolUseID := strings.TrimSpace(raw.ParentToolUseID); parentToolUseID != "" {
		return p.parseSubagentLine(&raw, parentToolUseID, now), ""
	}

	discoveredID := strings.TrimSpace(raw.SessionID)
	switch raw.Type {
	case "system":
		return nil, discoveredID
	case "assistant":
		var out []core.CanonicalEvent
		for _, block := range raw.Message.Content {
			switch block.Type {
			case "text":
				if block.Text != "" {
					out = append(out, core.CanonicalEvent{
						Type:    core.EventWorkerDelta,
						Payload: marshalPayload(map[string]string{"delta": block.Text}),
					})
				}
			case "tool_use":
				out = append(out, core.CanonicalEvent{
					Type:    core.EventWorkerToolCall,
					Payload: buildToolCallPayload(block.ID, block.Name, block.Input, "", "", ""),
				})
				if isClaudeSubagentTool(block.Name) {
					_, lifeEv := p.startSubagentRun(block.ID, block.Name, block.Input, "", 1, now)
					out = append(out, lifeEv)
				} else if block.ID != "" {
					p.toolCalls[block.ID] = &claudeToolInfo{
						name:      block.Name,
						startedAt: now,
					}
				}
			}
		}
		return out, discoveredID
	case "user":
		var out []core.CanonicalEvent
		for _, block := range raw.Message.Content {
			if block.Type == "tool_result" {
				status := "success"
				if block.IsError {
					status = "error"
				}
				toolName := "tool"
				if info := p.toolCalls[block.ToolUseID]; info != nil && info.name != "" {
					toolName = info.name
				}
				output := extractAnyText(block.Content)
				out = append(out, core.CanonicalEvent{
					Type:    core.EventWorkerToolResult,
					Payload: buildToolResultPayload(block.ToolUseID, toolName, "", "", "", output, status, nil, 0, false),
				})
				if st := p.activeRuns[block.ToolUseID]; st != nil {
					if lifeEv, ok := p.finalizeSubagent(st, block.IsError, output, now); ok {
						out = append(out, lifeEv)
					}
				}
			}
		}
		return out, discoveredID
	case "result":
		var out []core.CanonicalEvent
		if len(raw.Usage) > 0 {
			inUncached := int64FromAny(raw.Usage, "input_tokens")
			cacheRead := int64FromAny(raw.Usage, "cache_read_input_tokens")
			cacheWrite := int64FromAny(raw.Usage, "cache_creation_input_tokens")
			output := int64FromAny(raw.Usage, "output_tokens")
			resolvedModel := ""
			var resolvedCtxWin int64
			var bestTokens int64 = -1
			for mKey, entry := range raw.ModelUsage {
				score := entry.InputTokens + entry.OutputTokens
				if score > bestTokens || (score == bestTokens && entry.ContextWindow > resolvedCtxWin) {
					bestTokens = score
					resolvedModel = strings.TrimSpace(entry.CanonicalModel)
					if resolvedModel == "" {
						resolvedModel = strings.TrimSpace(mKey)
					}
					if entry.ContextWindow > 0 {
						resolvedCtxWin = entry.ContextWindow
					}
				}
			}
			// Note: claude `result` usage is turn-cumulative across tool calls; per-call context
			// occupancy is extracted from native assistant messages in ~/.claude/projects/*.jsonl.
			if ev, ok := buildUsageEvent("claude", resolvedModel, core.TokenUsage{
				UncachedInput: inUncached,
				CacheRead:     cacheRead,
				CacheWrite:    cacheWrite,
				Output:        output,
				ContextWindow: resolvedCtxWin,
				CostUSD:       raw.TotalCostUSD,
			}); ok {
				out = append(out, ev)
			}
		}
		if raw.IsError && raw.Result != "" {
			out = append(out, core.CanonicalEvent{
				Type:    core.EventSystemNotice,
				Payload: marshalPayload(map[string]string{"message": "claude error: " + raw.Result}),
			})
		} else {
			out = append(out, core.CanonicalEvent{
				Type:    core.EventSystemNotice,
				Payload: marshalPayload(map[string]string{"message": "turn completed"}),
			})
		}
		return out, discoveredID
	}
	return nil, discoveredID
}

func (p *claudeTurnParser) parseSubagentLine(raw *claudeStreamLine, parentToolUseID string, now time.Time) []core.CanonicalEvent {
	st := p.ensureSubagentState(parentToolUseID, now)

	switch raw.Type {
	case "system":
		return nil
	case "assistant":
		var out []core.CanonicalEvent
		if st.status == "" || st.status == "starting" {
			st.status = "running"
		}
		if st.model == "" && strings.TrimSpace(raw.Message.Model) != "" {
			st.model = strings.TrimSpace(raw.Message.Model)
		}
		for _, block := range raw.Message.Content {
			switch block.Type {
			case "text":
				if block.Text != "" {
					out = append(out, wrapClaudeSubagentEvent(st, core.EventWorkerDelta, marshalPayload(map[string]string{"delta": block.Text}), now))
					trimmed := strings.TrimSpace(block.Text)
					if trimmed != "" {
						if st.summary == "" {
							st.summary = truncateMsg(trimmed, 1000)
						} else if len([]rune(st.summary)) < 1000 {
							st.summary = truncateMsg(st.summary+"\n"+trimmed, 1000)
						}
						if st.latestStep == "" {
							st.latestStep = truncateMsg(trimmed, 160)
						}
					}
				}
			case "tool_use":
				out = append(out, wrapClaudeSubagentEvent(st, core.EventWorkerToolCall, buildToolCallPayload(block.ID, block.Name, block.Input, "", "", ""), now))
				st.stepCount++
				st.latestStep = describeClaudeToolStep(block.Name, block.Input)
				if isClaudeSubagentTool(block.Name) {
					_, nestedLifeEv := p.startSubagentRun(block.ID, block.Name, block.Input, st.runID, st.depth+1, now)
					out = append(out, nestedLifeEv)
				} else if block.ID != "" {
					p.toolCalls[block.ID] = &claudeToolInfo{
						name:        block.Name,
						parentRunID: st.runID,
						startedAt:   now,
					}
				}
			}
		}
		if lifeEv, ok := p.maybeBuildLifecycleEvent(st, now, false); ok {
			out = append(out, lifeEv)
		}
		return out

	case "user":
		var out []core.CanonicalEvent
		for _, block := range raw.Message.Content {
			if block.Type == "tool_result" {
				status := "success"
				if block.IsError {
					status = "error"
				}
				toolName := "tool"
				if info := p.toolCalls[block.ToolUseID]; info != nil && info.name != "" {
					toolName = info.name
				}
				output := extractAnyText(block.Content)
				out = append(out, wrapClaudeSubagentEvent(st, core.EventWorkerToolResult, buildToolResultPayload(block.ToolUseID, toolName, "", "", "", output, status, nil, 0, false), now))
				if nested := p.activeRuns[block.ToolUseID]; nested != nil {
					if nestedLifeEv, ok := p.finalizeSubagent(nested, block.IsError, output, now); ok {
						out = append(out, nestedLifeEv)
					}
				}
			}
		}
		if lifeEv, ok := p.maybeBuildLifecycleEvent(st, now, false); ok {
			out = append(out, lifeEv)
		}
		return out

	case "result":
		// Child result is strictly isolated inside EventSubagentEvent + EventSubagentLifecycle;
		// NEVER emit parent EventSystemNotice or parent EventWorkerUsage.
		var out []core.CanonicalEvent
		outcome := "completed"
		msg := "subagent turn completed"
		if raw.IsError {
			outcome = "failed"
			if strings.TrimSpace(raw.Result) != "" {
				msg = "claude subagent error: " + strings.TrimSpace(raw.Result)
			} else {
				msg = "claude subagent failed"
			}
		}
		out = append(out, wrapClaudeSubagentEvent(st, core.EventSystemNotice, marshalPayload(map[string]string{
			"message": msg,
			"outcome": outcome,
		}), now))
		if lifeEv, ok := p.finalizeSubagent(st, raw.IsError, raw.Result, now); ok {
			out = append(out, lifeEv)
		}
		return out
	}
	return nil
}
