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

const defaultGeminiACPIdleTimeout = 30 * time.Minute

// GeminiDriver drives the official Google Gemini CLI (`@google/gemini-cli`, `gemini` binary)
// using `--output-format stream-json` by default, with opt-in ACP (`AXON_GEMINI_PROTOCOL=acp`).
type GeminiDriver struct {
	Binary string
}

func NewGeminiAdapter(binary string) *Adapter {
	if binary == "" {
		binary = "gemini"
	}
	return NewAdapter(&GeminiDriver{Binary: binary})
}

func (d *GeminiDriver) Name() string { return "gemini" }

func (d *GeminiDriver) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{
		SupportsACP:           true,
		SupportsResume:        true,
		SupportsMCP:           true,
		SupportsNativeHandoff: true,
		SupportsHistoryImport: true,
		AllowBackground:       false,
	}
}

func (d *GeminiDriver) ModelCatalog() core.WorkerModelCatalog {
	return discoverGeminiCatalog()
}

func (d *GeminiDriver) BuildTurn(req worker.StartWorkerReq, nativeSessionID, prompt string) TurnSpec {
	args := []string{"--output-format", "stream-json", "--yolo"}
	if nativeSessionID != "" {
		args = append(args, "--resume", nativeSessionID)
	}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	for _, dir := range req.ExtraDirs {
		if dir = strings.TrimSpace(dir); dir != "" {
			args = append(args, "--include-directories", dir)
		}
	}
	args = append(args, "-p", prompt)
	return TurnSpec{
		Command: d.Binary,
		Args:    args,
		Workdir: req.Workdir,
	}
}

// BuildACPConfig launches a dedicated `gemini --acp --yolo` process per Axon session when ACP mode
// is opted in via `AXON_GEMINI_PROTOCOL=acp`.
func (d *GeminiDriver) BuildACPConfig(req worker.StartWorkerReq) ACPConfig {
	return ACPConfig{
		Command:      d.Binary,
		Args:         []string{"--acp", "--yolo"},
		Workdir:      resolveExistingDir(req.Workdir),
		AutoApprove:  true,
		SharedDaemon: false,
		IdleTimeout:  defaultGeminiACPIdleTimeout,
	}
}

// PreferACP defaults to false so `stream-json` works reliably across all `@google/gemini-cli`
// versions, while allowing opt-in ACP via `AXON_GEMINI_PROTOCOL=acp`.
func (d *GeminiDriver) PreferACP() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("AXON_GEMINI_PROTOCOL")), "acp")
}

func (d *GeminiDriver) ParseLine(line []byte) ([]core.CanonicalEvent, string) {
	var raw struct {
		Type       string         `json:"type"`
		SessionID  string         `json:"session_id"`
		Model      string         `json:"model"`
		Role       string         `json:"role"`
		Content    any            `json:"content"`
		ToolID     string         `json:"tool_id"`
		ToolName   string         `json:"tool_name"`
		Parameters map[string]any `json:"parameters"`
		Status     string         `json:"status"`
		Output     any            `json:"output"`
		Severity   string         `json:"severity"`
		Message    string         `json:"message"`
		Error      *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
		Stats *struct {
			TotalTokens  int64 `json:"total_tokens"`
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
			Cached       int64 `json:"cached"`
			Input        int64 `json:"input"`
			DurationMs   int64 `json:"duration_ms"`
		} `json:"stats"`
	}
	if err := json.Unmarshal(line, &raw); err != nil {
		return nil, ""
	}

	switch raw.Type {
	case "init":
		return nil, strings.TrimSpace(raw.SessionID)

	case "message":
		if strings.EqualFold(strings.TrimSpace(raw.Role), "assistant") {
			text := extractGeminiContentText(raw.Content)
			if text != "" {
				return []core.CanonicalEvent{{
					Type:    core.EventWorkerDelta,
					Payload: marshalPayload(map[string]string{"delta": text}),
				}}, strings.TrimSpace(raw.SessionID)
			}
		}

	case "tool_use":
		toolName := firstNonEmpty(strings.TrimSpace(raw.ToolName), "tool")
		return []core.CanonicalEvent{{
			Type:    core.EventWorkerToolCall,
			Payload: buildToolCallPayload(strings.TrimSpace(raw.ToolID), toolName, raw.Parameters, "", "", ""),
		}}, strings.TrimSpace(raw.SessionID)

	case "tool_result":
		status := strings.ToLower(strings.TrimSpace(raw.Status))
		if status == "" || status == "ok" || status == "completed" {
			status = "success"
		} else if status != "success" && status != "running" {
			status = "error"
		}
		out := extractAnyText(raw.Output)
		if out == "" && raw.Error != nil {
			out = strings.TrimSpace(raw.Error.Message)
		}
		toolName := firstNonEmpty(strings.TrimSpace(raw.ToolName), "tool")
		return []core.CanonicalEvent{{
			Type:    core.EventWorkerToolResult,
			Payload: buildToolResultPayload(strings.TrimSpace(raw.ToolID), toolName, "", "", "", out, status, nil, 0, false),
		}}, strings.TrimSpace(raw.SessionID)

	case "error":
		msg := strings.TrimSpace(raw.Message)
		if msg == "" && raw.Error != nil {
			msg = strings.TrimSpace(raw.Error.Message)
		}
		if msg == "" {
			msg = "unknown gemini error"
		}
		if strings.EqualFold(strings.TrimSpace(raw.Severity), "warning") {
			return []core.CanonicalEvent{{
				Type:    core.EventSystemNotice,
				Payload: marshalPayload(map[string]string{"message": "gemini warning: " + msg}),
			}}, strings.TrimSpace(raw.SessionID)
		}
		return []core.CanonicalEvent{{
			Type: core.EventSystemNotice,
			Payload: marshalPayload(map[string]string{
				"message": "gemini failed: " + msg,
				"outcome": "failed",
			}),
		}}, strings.TrimSpace(raw.SessionID)

	case "result":
		var out []core.CanonicalEvent
		if raw.Stats != nil {
			s := raw.Stats
			uncached := s.Input
			if uncached <= 0 && s.InputTokens > 0 {
				uncached = s.InputTokens
				if s.Cached > 0 && s.InputTokens >= s.Cached {
					uncached = s.InputTokens - s.Cached
				}
			}
			ctxTok := uncached + s.Cached
			if ev, ok := buildUsageEvent("gemini", strings.TrimSpace(raw.Model), core.TokenUsage{
				UncachedInput: uncached,
				CacheRead:     s.Cached,
				Output:        s.OutputTokens,
				TotalTokens:   s.TotalTokens,
				ContextTokens: ctxTok,
			}); ok {
				out = append(out, ev)
			}
		}

		statusLower := strings.ToLower(strings.TrimSpace(raw.Status))
		if statusLower == "error" || statusLower == "failed" || raw.Error != nil {
			errMsg := ""
			if raw.Error != nil {
				errMsg = strings.TrimSpace(raw.Error.Message)
			}
			if errMsg == "" {
				errMsg = strings.TrimSpace(raw.Message)
			}
			if errMsg == "" {
				errMsg = firstNonEmpty(raw.Status, "error")
			}
			out = append(out, core.CanonicalEvent{
				Type: core.EventSystemNotice,
				Payload: marshalPayload(map[string]string{
					"message": "gemini failed: " + errMsg,
					"outcome": "failed",
				}),
			})
		} else {
			out = append(out, core.CanonicalEvent{
				Type: core.EventSystemNotice,
				Payload: marshalPayload(map[string]string{
					"message": "turn completed",
					"outcome": "completed",
				}),
			})
		}
		return out, strings.TrimSpace(raw.SessionID)
	}
	return nil, strings.TrimSpace(raw.SessionID)
}

func extractGeminiContentText(content any) string {
	switch x := content.(type) {
	case string:
		return x
	case []any:
		var b strings.Builder
		for _, item := range x {
			if m, ok := item.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
		return b.String()
	}
	return ""
}

func (d *GeminiDriver) NativeResumeCommand(workdir, nativeSessionID string) (worker.NativeCommand, error) {
	if strings.TrimSpace(nativeSessionID) == "" {
		return worker.NativeCommand{}, fmt.Errorf("gemini session has no session id yet")
	}
	return worker.NativeCommand{
		Workdir:         workdir,
		Adapter:         d.Name(),
		NativeSessionID: nativeSessionID,
		Command:         d.Binary,
		Args:            []string{"--resume", nativeSessionID},
	}, nil
}
