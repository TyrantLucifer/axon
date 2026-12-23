package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

// CodexDriver drives the official unmodified `codex` CLI via a shared persistent `codex app-server`
// JSON-RPC process (with `codex exec --json` retained as fallback and for ephemeral invocations).
type CodexDriver struct {
	Binary string
}

func NewCodexAdapter(binary string) *Adapter {
	if binary == "" {
		binary = "codex"
	}
	return NewAdapter(&CodexDriver{Binary: binary})
}

func (d *CodexDriver) Name() string { return "codex" }

func (d *CodexDriver) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{
		SupportsResume:        true,
		SupportsMCP:           true,
		SupportsNativeHandoff: true,
		SupportsHistoryImport: true,
		SupportsQuota:         true,
		AllowBackground:       false, // Consumer subscription: interactive only.
	}
}

func (d *CodexDriver) ModelCatalog() core.WorkerModelCatalog {
	return discoverCodexCatalog()
}

// BuildAppServerConfig launches a single shared persistent `codex app-server --listen stdio://`
// daemon multiplexed across all Codex sessions (~30ms warm thread start, live token deltas,
// and protocol-level turn/interrupt without per-turn cold restarts).
func (d *CodexDriver) BuildAppServerConfig(_ worker.StartWorkerReq) CodexAppServerConfig {
	return CodexAppServerConfig{
		Command:      d.Binary,
		Args:         []string{"app-server", "--listen", "stdio://"},
		SharedDaemon: true,
	}
}

func (d *CodexDriver) PreferAppServer() bool {
	return !strings.EqualFold(strings.TrimSpace(os.Getenv("AXON_CODEX_PROTOCOL")), "exec")
}

func (d *CodexDriver) BuildTurn(req worker.StartWorkerReq, nativeSessionID, prompt string) TurnSpec {
	var args []string
	if nativeSessionID != "" {
		args = append(args, "exec", "resume", "--json", "--skip-git-repo-check", "--all")
		for _, img := range req.TurnImagePaths {
			if strings.TrimSpace(img) != "" {
				args = append(args, "-i", img)
			}
		}
		if req.Model != "" {
			args = append(args, "-m", req.Model)
		}
		if req.ThinkingLevel != "" {
			args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", req.ThinkingLevel))
		}
		args = append(args, nativeSessionID, "-")
	} else {
		args = append(args, "exec", "--json", "--skip-git-repo-check")
		if req.Workdir != "" {
			args = append(args, "-C", req.Workdir)
		}
		for _, dir := range req.ExtraDirs {
			if dir != "" && dir != req.Workdir {
				args = append(args, "--add-dir", dir)
			}
		}
		for _, img := range req.TurnImagePaths {
			if strings.TrimSpace(img) != "" {
				args = append(args, "-i", img)
			}
		}
		if req.Model != "" {
			args = append(args, "-m", req.Model)
		}
		if req.ThinkingLevel != "" {
			args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", req.ThinkingLevel))
		}
		args = append(args, "-")
	}
	return TurnSpec{
		Command: d.Binary,
		Args:    args,
		Stdin:   prompt,
		Workdir: req.Workdir,
	}
}

func (d *CodexDriver) ParseLine(line []byte) ([]core.CanonicalEvent, string) {
	var raw struct {
		Type     string `json:"type"`
		ThreadID string `json:"thread_id"`
		Item     struct {
			ID                 string `json:"id"`
			Type               string `json:"type"`
			Kind               string `json:"kind"`
			Text               string `json:"text"`
			Command            string `json:"command"`
			Message            string `json:"message"`
			Output             string `json:"aggregated_output"`
			ExitCode           *int   `json:"exit_code"`
			Status             string `json:"status"`
			Query              string `json:"query"`
			Server             string `json:"server"`
			Tool               string `json:"tool"`
			Args               any    `json:"arguments"`
			Result             any    `json:"result"`
			Error              any    `json:"error"`
			SavedPath          string `json:"savedPath"`
			SavedPathSnake     string `json:"saved_path"`
			RevisedPrompt      string `json:"revisedPrompt"`
			RevisedPromptSnake string `json:"revised_prompt"`
			Changes            []struct {
				Path string `json:"path"`
				Kind string `json:"kind"`
			} `json:"changes"`
		} `json:"item"`
		Usage map[string]any `json:"usage"`
	}
	if err := json.Unmarshal(line, &raw); err != nil {
		return nil, ""
	}

	switch raw.Type {
	case "thread.started":
		return nil, raw.ThreadID
	case "item.started":
		switch raw.Item.Type {
		case "command_execution":
			return []core.CanonicalEvent{{
				Type:    core.EventWorkerToolCall,
				Payload: buildToolCallPayload(raw.Item.ID, "shell", nil, raw.Item.Command, "", ""),
			}}, ""
		case "file_change":
			paths := formatCodexChanges(raw.Item.Changes)
			return []core.CanonicalEvent{{
				Type:    core.EventWorkerToolCall,
				Payload: buildToolCallPayload(raw.Item.ID, "file_change", nil, "", paths, paths),
			}}, ""
		case "mcp_tool_call":
			name := raw.Item.Tool
			if raw.Item.Server != "" {
				name = raw.Item.Server + "/" + raw.Item.Tool
			}
			argsMap, _ := raw.Item.Args.(map[string]any)
			return []core.CanonicalEvent{{
				Type:    core.EventWorkerToolCall,
				Payload: buildToolCallPayload(raw.Item.ID, "mcp:"+name, argsMap, "", "", ""),
			}}, ""
		case "web_search":
			return []core.CanonicalEvent{{
				Type:    core.EventWorkerToolCall,
				Payload: buildToolCallPayload(raw.Item.ID, "web_search", map[string]any{"query": raw.Item.Query}, "", "", raw.Item.Query),
			}}, ""
		}
	case "item.updated":
		if raw.Item.Type == "command_execution" && raw.Item.Output != "" {
			return []core.CanonicalEvent{{
				Type:    core.EventWorkerToolResult,
				Payload: buildToolResultPayload(raw.Item.ID, "shell", raw.Item.Command, "", "", raw.Item.Output, "running", nil, 0, true),
			}}, ""
		}
	case "item.completed":
		switch raw.Item.Type {
		case "agent_message":
			if raw.Item.Text != "" {
				return []core.CanonicalEvent{{
					Type:    core.EventWorkerDelta,
					Payload: marshalPayload(map[string]string{"delta": raw.Item.Text}),
				}}, ""
			}
		case "command_execution":
			status := "success"
			if raw.Item.Status == "failed" || (raw.Item.ExitCode != nil && *raw.Item.ExitCode != 0) {
				status = "error"
			}
			return []core.CanonicalEvent{{
				Type:    core.EventWorkerToolResult,
				Payload: buildToolResultPayload(raw.Item.ID, "shell", raw.Item.Command, "", "", raw.Item.Output, status, raw.Item.ExitCode, 0, false),
			}}, ""
		case "file_change":
			var lines []string
			for _, ch := range raw.Item.Changes {
				k := ch.Kind
				if k == "" {
					k = "update"
				}
				lines = append(lines, fmt.Sprintf("[%s] %s", k, ch.Path))
			}
			paths := formatCodexChanges(raw.Item.Changes)
			status := "success"
			if raw.Item.Status == "failed" {
				status = "error"
			}
			return []core.CanonicalEvent{{
				Type:    core.EventWorkerToolResult,
				Payload: buildToolResultPayload(raw.Item.ID, "file_change", "", paths, paths, strings.Join(lines, "\n"), status, nil, 0, false),
			}}, ""
		case "mcp_tool_call":
			name := raw.Item.Tool
			if raw.Item.Server != "" {
				name = raw.Item.Server + "/" + raw.Item.Tool
			}
			status := "success"
			out := extractAnyText(raw.Item.Result)
			if raw.Item.Error != nil || raw.Item.Status == "failed" {
				status = "error"
				if errTxt := extractAnyText(raw.Item.Error); errTxt != "" {
					out = errTxt
				}
			}
			return []core.CanonicalEvent{{
				Type:    core.EventWorkerToolResult,
				Payload: buildToolResultPayload(raw.Item.ID, "mcp:"+name, "", "", name, out, status, nil, 0, false),
			}}, ""
		case "web_search":
			return []core.CanonicalEvent{{
				Type:    core.EventWorkerToolResult,
				Payload: buildToolResultPayload(raw.Item.ID, "web_search", "", "", raw.Item.Query, raw.Item.Query, "success", nil, 0, false),
			}}, ""
		case "extension", "Extension", "image_generation", "video_generation":
			saved := firstNonEmpty(raw.Item.SavedPath, raw.Item.SavedPathSnake)
			if saved != "" {
				kind, _ := DetectMediaKind(saved)
				if kind == "" && strings.Contains(strings.ToLower(raw.Item.Kind+raw.Item.Type), "video") {
					kind = "video"
				}
				prompt := firstNonEmpty(raw.Item.RevisedPrompt, raw.Item.RevisedPromptSnake)
				return []core.CanonicalEvent{BuildMediaEvent(raw.Item.ID, kind, saved, "", prompt)}, ""
			}
		case "error":
			if raw.Item.Message != "" {
				return []core.CanonicalEvent{{
					Type:    core.EventSystemNotice,
					Payload: marshalPayload(map[string]string{"message": raw.Item.Message}),
				}}, ""
			}
		}
	case "turn.completed":
		var out []core.CanonicalEvent
		if len(raw.Usage) > 0 {
			inTotal := int64FromAny(raw.Usage, "input_tokens", "prompt_tokens")
			cacheRead := int64FromAny(raw.Usage, "cached_input_tokens", "cache_read_input_tokens")
			cacheWrite := int64FromAny(raw.Usage, "cache_write_input_tokens", "cache_creation_input_tokens")
			output := int64FromAny(raw.Usage, "output_tokens", "completion_tokens")
			reasoning := int64FromAny(raw.Usage, "reasoning_output_tokens")
			// OpenAI/Codex `input_tokens` includes cached_input_tokens.
			uncached := inTotal - cacheRead - cacheWrite
			if uncached < 0 {
				uncached = inTotal
			}
			if ev, ok := buildUsageEvent("codex", "", core.TokenUsage{
				UncachedInput: uncached,
				CacheRead:     cacheRead,
				CacheWrite:    cacheWrite,
				Output:        output,
				Reasoning:     reasoning,
			}); ok {
				out = append(out, ev)
			}
		}
		out = append(out, core.CanonicalEvent{
			Type:    core.EventSystemNotice,
			Payload: marshalPayload(map[string]any{"message": "turn completed", "usage": raw.Usage}),
		})
		return out, ""
	}
	return nil, ""
}

func formatCodexChanges(changes []struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}) string {
	var paths []string
	for _, ch := range changes {
		if ch.Path != "" {
			paths = append(paths, ch.Path)
		}
	}
	return strings.Join(paths, ", ")
}

func (d *CodexDriver) NativeResumeCommand(workdir, nativeSessionID string) (worker.NativeCommand, error) {
	if nativeSessionID == "" {
		return worker.NativeCommand{}, fmt.Errorf("codex session has no native thread_id yet")
	}
	return worker.NativeCommand{
		Workdir:         workdir,
		Adapter:         d.Name(),
		NativeSessionID: nativeSessionID,
		Command:         d.Binary,
		Args:            []string{"resume", nativeSessionID},
	}, nil
}
