package cli

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

// PiDriver drives `pi` (coding agent harness) via persistent `--mode rpc` (with `--mode json -p`
// retained for ephemeral runs and fallback).
type PiDriver struct {
	Binary string
}

func NewPiAdapter(binary string) *Adapter {
	if binary == "" {
		binary = "pi"
	}
	return NewAdapter(&PiDriver{Binary: binary})
}

func (d *PiDriver) Name() string { return "pi" }

func (d *PiDriver) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{
		SupportsResume:        true,
		SupportsMCP:           true,
		SupportsNativeHandoff: true,
		SupportsHistoryImport: true,
		AllowBackground:       true, // Uses configured API provider (e.g. Anthropic / DeepSeek / OpenAI).
	}
}

func (d *PiDriver) ModelCatalog() core.WorkerModelCatalog {
	return discoverPiCatalog()
}

func (d *PiDriver) PreferStream() bool {
	return !strings.EqualFold(strings.TrimSpace(os.Getenv("AXON_PI_PROTOCOL")), "json")
}

// BuildStreamSession launches a persistent `pi --mode rpc` subprocess per session, avoiding
// per-turn Node.js, extension, skill, and MCP reload overhead.
func (d *PiDriver) BuildStreamSession(req worker.StartWorkerReq, nativeSessionID string) TurnSpec {
	args := []string{"--mode", "rpc"}
	if nativeSessionID != "" {
		args = append(args, "--session", normalizePiSessionID(nativeSessionID))
	}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.ThinkingLevel != "" {
		args = append(args, "--thinking", req.ThinkingLevel)
	}
	return TurnSpec{
		Command: d.Binary,
		Args:    args,
		Workdir: req.Workdir,
	}
}

// EncodeStreamPrompt writes `get_state` (so Pi RPC reports its sessionId) followed by `prompt`.
func (d *PiDriver) EncodeStreamPrompt(prompt string, req worker.StartWorkerReq) ([]byte, error) {
	cmd := map[string]any{
		"type":    "prompt",
		"message": prompt,
	}
	var images []map[string]any
	for _, imgPath := range req.TurnImagePaths {
		imgPath = strings.TrimSpace(imgPath)
		if imgPath == "" {
			continue
		}
		fi, err := os.Stat(imgPath)
		if err != nil || fi.IsDir() || fi.Size() <= 0 || fi.Size() > maxACPImageBytes {
			continue
		}
		raw, err := os.ReadFile(imgPath)
		if err != nil || len(raw) == 0 {
			continue
		}
		images = append(images, map[string]any{
			"type":     "image",
			"data":     base64.StdEncoding.EncodeToString(raw),
			"mimeType": detectImageMimeType(raw, "", imgPath),
		})
	}
	if len(images) > 0 {
		cmd["images"] = images
	}
	promptLine, err := json.Marshal(cmd)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(promptLine)+32)
	out = append(out, `{"type":"get_state"}`...)
	out = append(out, '\n')
	out = append(out, promptLine...)
	out = append(out, '\n')
	return out, nil
}

// BuildStreamControlReply immediately cancels interactive extension UI dialogs in headless RPC
// mode so Pi extensions can never block a background turn waiting on user dialog input.
func (d *PiDriver) BuildStreamControlReply(line []byte) []byte {
	var req struct {
		Type   string `json:"type"`
		ID     string `json:"id"`
		Method string `json:"method"`
	}
	if json.Unmarshal(line, &req) != nil || req.Type != "extension_ui_request" || req.ID == "" {
		return nil
	}
	switch req.Method {
	case "select", "confirm", "input", "editor":
		b, _ := json.Marshal(map[string]any{
			"type":      "extension_ui_response",
			"id":        req.ID,
			"cancelled": true,
		})
		return b
	default:
		return nil
	}
}

func (d *PiDriver) BuildTurn(req worker.StartWorkerReq, nativeSessionID, prompt string) TurnSpec {
	args := []string{"--mode", "json", "-p"}
	if nativeSessionID != "" {
		args = append(args, "--session", normalizePiSessionID(nativeSessionID))
	}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.ThinkingLevel != "" {
		args = append(args, "--thinking", req.ThinkingLevel)
	}
	args = append(args, "--", prompt)
	return TurnSpec{
		Command: d.Binary,
		Args:    args,
		Workdir: req.Workdir,
	}
}

func normalizePiSessionID(id string) string {
	id = strings.TrimSpace(id)
	// Preserve explicit file paths; strip filename timestamp prefix `YYYY-MM-DDTHH-MM-SS-mmmZ_<uuid>` if present.
	if strings.Contains(id, "/") {
		return id
	}
	id = strings.TrimSuffix(id, ".jsonl")
	if idx := strings.LastIndex(id, "_"); idx >= 0 && idx+1 < len(id) {
		return id[idx+1:]
	}
	return id
}

func (d *PiDriver) ParseLine(line []byte) ([]core.CanonicalEvent, string) {
	var raw struct {
		Type          string         `json:"type"`
		Command       string         `json:"command"`
		Success       bool           `json:"success"`
		Error         string         `json:"error"`
		Aborted       bool           `json:"aborted"`
		WillRetry     bool           `json:"willRetry"`
		ID            string         `json:"id"`
		ToolCallID    string         `json:"toolCallId"`
		ToolName      string         `json:"toolName"`
		Args          map[string]any `json:"args"`
		PartialResult any            `json:"partialResult"`
		Result        any            `json:"result"`
		IsError       bool           `json:"isError"`
		DurationMs    int64          `json:"durationMs"`
		Data          struct {
			SessionID   string `json:"sessionId"`
			Disposition string `json:"disposition"`
		} `json:"data"`
		Messages []struct {
			Role         string `json:"role"`
			StopReason   string `json:"stopReason"`
			ErrorMessage string `json:"errorMessage"`
		} `json:"messages"`
		Message struct {
			Role     string `json:"role"`
			Provider string `json:"provider"`
			Model    string `json:"model"`
			Usage    struct {
				Input       int64 `json:"input"`
				Output      int64 `json:"output"`
				CacheRead   int64 `json:"cacheRead"`
				CacheWrite  int64 `json:"cacheWrite"`
				TotalTokens int64 `json:"totalTokens"`
				Cost        struct {
					Total float64 `json:"total"`
				} `json:"cost"`
			} `json:"usage"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(line, &raw); err != nil {
		return nil, ""
	}

	switch raw.Type {
	case "session":
		return nil, raw.ID
	case "response":
		if raw.Command == "get_state" && raw.Success && raw.Data.SessionID != "" {
			return nil, raw.Data.SessionID
		}
		if raw.Command == "prompt" {
			if !raw.Success {
				msg := strings.TrimSpace(raw.Error)
				if msg == "" {
					msg = "pi prompt rejected"
				}
				return []core.CanonicalEvent{{
					Type:    core.EventSystemNotice,
					Payload: marshalPayload(map[string]string{"message": "pi failed: " + msg, "outcome": "failed"}),
				}}, ""
			}
			if raw.Data.Disposition == "handled" {
				return []core.CanonicalEvent{{
					Type:    core.EventSystemNotice,
					Payload: marshalPayload(map[string]string{"message": "turn completed", "outcome": "completed"}),
				}}, ""
			}
		}
	case "tool_execution_start":
		if raw.ToolName != "" {
			return []core.CanonicalEvent{{
				Type:    core.EventWorkerToolCall,
				Payload: buildToolCallPayload(raw.ToolCallID, raw.ToolName, raw.Args, "", "", ""),
			}}, ""
		}
	case "tool_execution_update":
		if raw.ToolName != "" {
			out := extractAnyText(raw.PartialResult)
			if out != "" {
				return []core.CanonicalEvent{{
					Type:    core.EventWorkerToolResult,
					Payload: buildToolResultPayload(raw.ToolCallID, raw.ToolName, firstStringArg(raw.Args, "command", "cmd"), firstStringArg(raw.Args, "path"), "", out, "running", nil, 0, true),
				}}, ""
			}
		}
	case "tool_execution_end":
		if raw.ToolName != "" {
			status := "success"
			if raw.IsError {
				status = "error"
			}
			out := extractAnyText(raw.Result)
			var exitCode *int
			if resMap, ok := raw.Result.(map[string]any); ok {
				if details, ok := resMap["details"].(map[string]any); ok {
					if code, ok := numberArg(details, "exitCode", "exit_code"); ok {
						exitCode = &code
					}
				}
			}
			return []core.CanonicalEvent{{
				Type:    core.EventWorkerToolResult,
				Payload: buildToolResultPayload(raw.ToolCallID, raw.ToolName, firstStringArg(raw.Args, "command", "cmd"), firstStringArg(raw.Args, "path"), "", out, status, exitCode, raw.DurationMs, false),
			}}, ""
		}
	case "turn_end":
		if raw.Message.Role == "assistant" {
			var out []core.CanonicalEvent
			text := joinPiText(raw.Message.Content)
			if text != "" {
				out = append(out, core.CanonicalEvent{
					Type:    core.EventWorkerDelta,
					Payload: marshalPayload(map[string]string{"delta": text + "\n\n"}),
				})
			}
			u := raw.Message.Usage
			if u.Input > 0 || u.Output > 0 || u.CacheRead > 0 || u.CacheWrite > 0 || u.TotalTokens > 0 {
				model := raw.Message.Model
				if raw.Message.Provider != "" && model != "" && !strings.Contains(model, "/") {
					model = raw.Message.Provider + "/" + model
				}
				ctxTok := u.Input + u.CacheRead + u.CacheWrite
				if ev, ok := buildUsageEvent("pi", model, core.TokenUsage{
					UncachedInput: u.Input,
					CacheRead:     u.CacheRead,
					CacheWrite:    u.CacheWrite,
					Output:        u.Output,
					TotalTokens:   u.TotalTokens,
					ContextTokens: ctxTok,
					CostUSD:       u.Cost.Total,
				}); ok {
					out = append(out, ev)
				}
			}
			if len(out) > 0 {
				return out, ""
			}
		}
	case "agent_end":
		if !raw.WillRetry {
			for i := len(raw.Messages) - 1; i >= 0; i-- {
				m := raw.Messages[i]
				if m.Role != "assistant" {
					continue
				}
				if strings.EqualFold(strings.TrimSpace(m.StopReason), "error") || strings.TrimSpace(m.ErrorMessage) != "" {
					errMsg := strings.TrimSpace(m.ErrorMessage)
					if errMsg == "" {
						errMsg = "provider error"
					}
					// Emit a non-terminal pending_error notice so streamHandle/turnHandle wait
					// for final `agent_settled` before concluding the turn as failed (preserving
					// overflow recovery and preventing stale agent_settled on the next turn).
					return []core.CanonicalEvent{{
						Type: core.EventSystemNotice,
						Payload: marshalPayload(map[string]string{
							"pending_error": "pi failed: " + errMsg,
						}),
					}}, ""
				}
				break
			}
		}
	case "agent_settled":
		if raw.Aborted {
			return []core.CanonicalEvent{{
				Type:    core.EventSystemNotice,
				Payload: marshalPayload(map[string]string{"message": "turn interrupted", "outcome": "interrupted"}),
			}}, ""
		}
		return []core.CanonicalEvent{{
			Type:    core.EventSystemNotice,
			Payload: marshalPayload(map[string]string{"message": "turn completed", "outcome": "completed"}),
		}}, ""
	}
	return nil, ""
}

func joinPiText(blocks []struct {
	Type string `json:"type"`
	Text string `json:"text"`
}) string {
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "")
}

func (d *PiDriver) NativeResumeCommand(workdir, nativeSessionID string) (worker.NativeCommand, error) {
	if nativeSessionID == "" {
		return worker.NativeCommand{}, fmt.Errorf("pi session has no session id yet")
	}
	return worker.NativeCommand{
		Workdir:         workdir,
		Adapter:         d.Name(),
		NativeSessionID: normalizePiSessionID(nativeSessionID),
		Command:         d.Binary,
		Args:            []string{"--session", normalizePiSessionID(nativeSessionID)},
	}, nil
}
