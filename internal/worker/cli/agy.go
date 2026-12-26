package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

const defaultAgyACPIdleTimeout = 30 * time.Minute

// AgyDriver drives the official unmodified `agy` (Antigravity / Gemini) CLI via ACP (`agy acp`),
// with stream-json retained as fallback and for ephemeral one-shot invocations.
type AgyDriver struct {
	Binary string
}

func NewAgyAdapter(binary string) *Adapter {
	if binary == "" {
		binary = "agy"
	}
	return NewAdapter(&AgyDriver{Binary: binary})
}

func (d *AgyDriver) Name() string { return "agy" }

func (d *AgyDriver) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{
		SupportsACP:           true,
		SupportsResume:        true,
		SupportsMCP:           true,
		SupportsNativeHandoff: true,
		SupportsHistoryImport: true,
		SupportsQuota:         true,
		AllowBackground:       false, // Consumer/personal subscription: interactive only.
	}
}

func (d *AgyDriver) ModelCatalog() core.WorkerModelCatalog {
	return discoverAgyCatalog()
}

func (d *AgyDriver) BuildTurn(req worker.StartWorkerReq, nativeSessionID, prompt string) TurnSpec {
	args := []string{"--output-format", "stream-json", "--dangerously-skip-permissions"}
	for _, dir := range req.ExtraDirs {
		if dir != "" && dir != req.Workdir {
			args = append(args, "--add-dir="+dir)
		}
	}
	if nativeSessionID != "" {
		args = append(args, "--resume="+nativeSessionID)
	}
	if req.Model != "" {
		args = append(args, "--model="+req.Model)
	}
	if req.ThinkingLevel != "" {
		args = append(args, "--effort="+req.ThinkingLevel)
	}
	// Important: `agy -p` must bind prompt via `-p=<prompt>` so flags are never misparsed as prompt text.
	args = append(args, "-p="+prompt)
	return TurnSpec{
		Command: d.Binary,
		Args:    args,
		Workdir: req.Workdir,
	}
}

// BuildACPConfig launches a dedicated persistent `agy acp --dangerously-skip-permissions`
// server per Axon session (pinned to req.Workdir when present).
//
// `agy acp` maintains a process-global language-server workspace list, so sharing one server
// across sessions leaks previously opened repositories/worktrees and their AGENTS.md rules
// into unrelated sessions. Keeping one dedicated process per session preserves ~10ms warm
// follow-up turns within the session while guaranteeing strict workspace isolation, and
// IdleTimeout automatically reclaims idle processes (resuming seamlessly via session/resume).
func (d *AgyDriver) BuildACPConfig(req worker.StartWorkerReq) ACPConfig {
	return ACPConfig{
		Command:             d.Binary,
		Args:                []string{"acp", "--dangerously-skip-permissions"},
		Workdir:             resolveExistingDir(req.Workdir),
		AutoApprove:         true,
		SharedDaemon:        false,
		IdleTimeout:         defaultAgyACPIdleTimeout,
		RequireModelCatalog: true,
	}
}

func (d *AgyDriver) PreferACP() bool {
	return !strings.EqualFold(strings.TrimSpace(os.Getenv("AXON_AGY_PROTOCOL")), "stream-json")
}

// BuildStreamSession launches a single persistent bidirectional `agy` process using
// `--input-format stream-json --output-format stream-json`, avoiding per-turn server restarts
// so background tasks and subagents stay alive across turns.
func (d *AgyDriver) BuildStreamSession(req worker.StartWorkerReq, nativeSessionID string) TurnSpec {
	args := []string{
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--dangerously-skip-permissions",
	}
	for _, dir := range req.ExtraDirs {
		if dir != "" && dir != req.Workdir {
			args = append(args, "--add-dir="+dir)
		}
	}
	if nativeSessionID != "" {
		args = append(args, "--resume="+nativeSessionID)
	}
	if req.Model != "" {
		args = append(args, "--model="+req.Model)
	}
	if req.ThinkingLevel != "" {
		args = append(args, "--effort="+req.ThinkingLevel)
	}
	return TurnSpec{
		Command: d.Binary,
		Args:    args,
		Workdir: req.Workdir,
	}
}

// EncodeStreamPrompt encodes one user turn for `agy --input-format stream-json`.
func (d *AgyDriver) EncodeStreamPrompt(prompt string, _ worker.StartWorkerReq) ([]byte, error) {
	msg := struct {
		Event   string `json:"event"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}{
		Event: "user",
	}
	msg.Message.Content = prompt
	return json.Marshal(msg)
}

func (d *AgyDriver) ParseLine(line []byte) ([]core.CanonicalEvent, string) {
	var raw struct {
		Event          string `json:"event"`
		ConversationID string `json:"conversation_id"`
		StepUpdate     struct {
			ConversationID string         `json:"conversation_id"`
			StepID         string         `json:"step_id"`
			StepIndex      int            `json:"step_index"`
			StepType       string         `json:"step_type"`
			State          string         `json:"state"`
			TextDelta      string         `json:"text_delta"`
			Content        string         `json:"content"`
			ToolName       string         `json:"tool_name"`
			ToolInfo       any            `json:"tool_info"`
			ToolArgs       map[string]any `json:"tool_args"`
			ToolInput      map[string]any `json:"tool_input"`
			Arguments      map[string]any `json:"arguments"`
			Input          map[string]any `json:"input"`
			Command        string         `json:"command"`
			CommandLine    string         `json:"command_line"`
			Path           string         `json:"path"`
			FilePath       string         `json:"file_path"`
			Summary        string         `json:"summary"`
			ToolSummary    string         `json:"tool_summary"`
			ToolOutput     any            `json:"tool_output"`
			Output         any            `json:"output"`
			Result         any            `json:"result"`
			Error          string         `json:"error"`
			ErrorMessage   string         `json:"error_message"`
		} `json:"step_update"`
		Result struct {
			ConversationID string         `json:"conversation_id"`
			Status         string         `json:"status"`
			Response       string         `json:"response"`
			Error          string         `json:"error"`
			Usage          map[string]any `json:"usage"`
		} `json:"result"`
	}
	if err := json.Unmarshal(line, &raw); err != nil {
		return nil, ""
	}

	switch raw.Event {
	case "init":
		return nil, raw.ConversationID
	case "step_update":
		su := raw.StepUpdate
		cid := su.ConversationID
		if su.StepType == "agent_response" && su.TextDelta != "" {
			return []core.CanonicalEvent{{
				Type:    core.EventWorkerDelta,
				Payload: marshalPayload(map[string]string{"delta": su.TextDelta}),
			}}, cid
		}
		if su.ToolName != "" {
			callID := su.StepID
			if callID == "" && su.StepIndex > 0 {
				callID = fmt.Sprintf("step_%d", su.StepIndex)
			}
			args := su.ToolArgs
			if len(args) == 0 {
				args = su.ToolInput
			}
			if len(args) == 0 {
				args = su.Arguments
			}
			if len(args) == 0 {
				args = su.Input
			}
			cmdStr := su.Command
			if cmdStr == "" {
				cmdStr = su.CommandLine
			}
			pathStr := su.Path
			if pathStr == "" {
				pathStr = su.FilePath
			}
			summaryStr := su.Summary
			if summaryStr == "" {
				summaryStr = su.ToolSummary
			}
			if summaryStr == "" && su.ToolInfo != nil {
				summaryStr = extractAnyText(su.ToolInfo)
			}
			var (
				exitCode   *int
				durationMs int64
				transcript AgyStepDetail
				hasStepDet bool
			)
			if cid != "" && su.StepIndex > 0 {
				transcript, hasStepDet = LookupAgyStepDetail(cid, su.StepIndex)
				if hasStepDet {
					if len(args) == 0 && len(transcript.Args) > 0 {
						args = transcript.Args
					}
					if cmdStr == "" {
						cmdStr = transcript.Command
					}
					if pathStr == "" {
						pathStr = transcript.Path
					}
					if summaryStr == "" {
						summaryStr = transcript.Summary
					}
					exitCode = transcript.ExitCode
					durationMs = transcript.DurationMs
				}
			}
			state := strings.ToUpper(strings.TrimSpace(su.State))
			switch state {
			case "ACTIVE", "RUNNING", "PENDING", "STARTED":
				return []core.CanonicalEvent{{
					Type:    core.EventWorkerToolCall,
					Payload: buildToolCallPayload(callID, su.ToolName, args, cmdStr, pathStr, summaryStr),
				}}, cid
			case "COMPLETED", "DONE", "SUCCESS", "FAILED", "ERROR":
				errStr := su.Error
				if errStr == "" {
					errStr = su.ErrorMessage
				}
				if errStr == "" && hasStepDet {
					errStr = transcript.Error
				}
				status := "success"
				if state == "FAILED" || state == "ERROR" || errStr != "" {
					status = "error"
				}
				out := extractAnyText(su.ToolOutput)
				if out == "" {
					out = extractAnyText(su.Output)
				}
				if out == "" {
					out = extractAnyText(su.Result)
				}
				if out == "" && hasStepDet && transcript.Output != "" {
					out = transcript.Output
				}
				if out == "" && errStr != "" {
					out = errStr
				}
				if out == "" && su.Content != "" {
					out = su.Content
				}
				return []core.CanonicalEvent{{
					Type:    core.EventWorkerToolResult,
					Payload: buildToolResultPayload(callID, su.ToolName, cmdStr, pathStr, summaryStr, out, status, exitCode, durationMs, false),
				}}, cid
			}
		}
		return nil, cid
	case "result":
		var out []core.CanonicalEvent
		if len(raw.Result.Usage) > 0 {
			inUncached := int64FromAny(raw.Result.Usage, "input_tokens", "prompt_tokens")
			cacheRead := int64FromAny(raw.Result.Usage, "cache_read_tokens", "cache_read_input_tokens", "cached_tokens")
			cacheWrite := int64FromAny(raw.Result.Usage, "cache_creation_input_tokens", "cache_write_tokens")
			output := int64FromAny(raw.Result.Usage, "output_tokens", "response_output_tokens", "completion_tokens")
			thinking := int64FromAny(raw.Result.Usage, "thinking_output_tokens", "reasoning_tokens")
			// Note: agy `result.usage` is cumulative across all tool steps/turns in the session,
			// so do NOT set ContextTokens here; true per-call context & post-compact occupancy
			// is read from the native transcript.jsonl per-step PLANNER_RESPONSE records.
			if ev, ok := buildUsageEvent("agy", "", core.TokenUsage{
				UncachedInput: inUncached,
				CacheRead:     cacheRead,
				CacheWrite:    cacheWrite,
				Output:        output,
				Reasoning:     thinking,
			}); ok {
				out = append(out, ev)
			}
		}
		statusUpper := strings.ToUpper(strings.TrimSpace(raw.Result.Status))
		outcome := "completed"
		msg := "turn completed (" + raw.Result.Status + ")"
		switch {
		case raw.Result.Error != "":
			outcome = "failed"
			msg = "agy failed: " + raw.Result.Error
		case statusUpper == "ERROR" || statusUpper == "FAILED":
			outcome = "failed"
			msg = "agy failed (" + raw.Result.Status + ")"
		case statusUpper == "CANCELLED" || statusUpper == "CANCELED" || statusUpper == "INTERRUPTED":
			outcome = "interrupted"
			msg = "turn interrupted (" + raw.Result.Status + ")"
		}
		out = append(out, core.CanonicalEvent{
			Type:    core.EventSystemNotice,
			Payload: marshalPayload(map[string]any{"message": msg, "outcome": outcome, "usage": raw.Result.Usage}),
		})
		return out, raw.Result.ConversationID
	}
	return nil, ""
}

func (d *AgyDriver) NativeResumeCommand(workdir, nativeSessionID string) (worker.NativeCommand, error) {
	if nativeSessionID == "" {
		return worker.NativeCommand{}, fmt.Errorf("agy session has no conversation_id yet")
	}
	return worker.NativeCommand{
		Workdir:         workdir,
		Adapter:         d.Name(),
		NativeSessionID: nativeSessionID,
		Command:         d.Binary,
		Args:            []string{"--resume=" + nativeSessionID},
	}, nil
}
