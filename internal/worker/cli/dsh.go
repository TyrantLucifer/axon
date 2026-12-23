package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

// DSHDriver drives DeepSeek Harness (`dsh`) via `--profile headless --json` and `--session-id`.
type DSHDriver struct {
	Binary    string
	BridgeDir string // optional override for materialized Cordis patch/plugin files
}

func NewDSHAdapter(binary string) *Adapter {
	if binary == "" {
		binary = "dsh"
	}
	return NewAdapter(&DSHDriver{Binary: binary})
}

func (d *DSHDriver) Name() string { return "deepseek" }

func (d *DSHDriver) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{
		SupportsResume:        true,
		SupportsMCP:           true,
		SupportsNativeHandoff: true,
		SupportsHistoryImport: true,
		AllowBackground:       true, // API-backed harness: safe for 24/7 background tasks.
	}
}

func (d *DSHDriver) ModelCatalog() core.WorkerModelCatalog {
	return discoverDSHCatalog()
}

func (d *DSHDriver) BuildTurn(req worker.StartWorkerReq, nativeSessionID, prompt string) TurnSpec {
	args := []string{"--profile", "headless"}
	var setupBridge func() ([]string, *os.File, func(), func(func(core.CanonicalEvent)))
	if supportsDSHPatch(d.Binary) {
		if patchPath, err := materializeDSHBridgeFiles(d.BridgeDir); err == nil && patchPath != "" {
			args = append(args, "--patch", patchPath)
			setupBridge = newDSHBridgeSetup(req.SessionID)
		}
	}
	args = append(args, "--json")
	if nativeSessionID != "" {
		args = append(args, "--session-id", nativeSessionID)
	}
	args = append(args, "-")
	return TurnSpec{
		Command:     d.Binary,
		Args:        args,
		Stdin:       prompt,
		Workdir:     req.Workdir,
		ExtraEnv:    resolveDSHEnv(),
		SetupBridge: setupBridge,
	}
}

// resolveDSHEnv loads Axon-managed provider API keys from ~/.axon/providers.env (for unset env vars)
// and clears unsupported socks all_proxy variables that cause noisy warnings on dsh stderr.
func resolveDSHEnv() []string {
	var extra []string
	added := map[string]bool{}
	home, _ := os.UserHomeDir()
	// Load Axon-managed provider API keys (~/.axon/providers.env, 0600) for any unset env vars.
	if home != "" {
		if raw, err := os.ReadFile(filepath.Join(home, ".axon", "providers.env")); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				k, v, ok := strings.Cut(line, "=")
				k = strings.TrimSpace(k)
				v = strings.TrimSpace(v)
				if !ok || k == "" || v == "" || added[k] {
					continue
				}
				if strings.TrimSpace(os.Getenv(k)) == "" {
					extra = append(extra, k+"="+v)
					added[k] = true
				}
			}
		}
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(os.Getenv("all_proxy"))), "socks") {
		extra = append(extra, "all_proxy=")
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(os.Getenv("ALL_PROXY"))), "socks") {
		extra = append(extra, "ALL_PROXY=")
	}
	return extra
}

func (d *DSHDriver) ParseLine(line []byte) ([]core.CanonicalEvent, string) {
	var raw struct {
		Type      string         `json:"type"`
		SessionID string         `json:"sessionId"`
		Phase     string         `json:"phase"`
		Text      string         `json:"text"`
		Delta     string         `json:"delta"`
		ID        string         `json:"id"`
		CallID    string         `json:"call_id"`
		Tool      string         `json:"tool"`
		Name      string         `json:"name"`
		Args      map[string]any `json:"args"`
		Arguments any            `json:"arguments"`
		Output    any            `json:"output"`
		Result    any            `json:"result"`
		Usage     map[string]any `json:"usage"`
		Model     string         `json:"model"`
		IsError   bool           `json:"is_error"`
		Reason    struct {
			Kind  string `json:"kind"`
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		} `json:"reason"`
	}
	if err := json.Unmarshal(line, &raw); err != nil {
		return nil, ""
	}

	toolName := raw.Tool
	if toolName == "" {
		toolName = raw.Name
	}
	callID := raw.CallID
	if callID == "" {
		callID = raw.ID
	}

	switch raw.Type {
	case "session":
		return nil, raw.SessionID
	case "delta", "text_delta":
		if raw.Delta != "" {
			return []core.CanonicalEvent{{
				Type:    core.EventWorkerDelta,
				Payload: marshalPayload(map[string]string{"delta": raw.Delta}),
			}}, ""
		}
	case "tool_call":
		args := raw.Args
		if len(args) == 0 {
			switch a := raw.Arguments.(type) {
			case map[string]any:
				args = a
			case string:
				_ = json.Unmarshal([]byte(a), &args)
			}
		}
		return []core.CanonicalEvent{{
			Type:    core.EventWorkerToolCall,
			Payload: buildToolCallPayload(callID, toolName, args, "", "", ""),
		}}, ""
	case "tool_result":
		status := "success"
		if raw.IsError {
			status = "error"
		}
		out := extractAnyText(raw.Output)
		if out == "" {
			out = extractAnyText(raw.Result)
		}
		return []core.CanonicalEvent{{
			Type:    core.EventWorkerToolResult,
			Payload: buildToolResultPayload(callID, toolName, "", "", "", out, status, nil, 0, false),
		}}, ""
	case "status":
		if raw.Phase == "turn_end" && raw.Reason.Kind == "error" && raw.Reason.Error.Message != "" {
			code := strings.TrimSpace(raw.Reason.Error.Code)
			if code == "" {
				code = "ERROR"
			}
			return []core.CanonicalEvent{{
				Type:    core.EventSystemNotice,
				Payload: marshalPayload(map[string]string{"message": fmt.Sprintf("deepseek failed (%s): %s", code, raw.Reason.Error.Message)}),
			}}, ""
		}
	case "usage":
		if len(raw.Usage) > 0 {
			inUncached := int64FromAny(raw.Usage, "input", "input_tokens", "prompt_tokens")
			cacheRead := int64FromAny(raw.Usage, "cacheRead", "cache_read_tokens", "cached_input_tokens")
			cacheWrite := int64FromAny(raw.Usage, "cacheWrite", "cache_write_tokens")
			output := int64FromAny(raw.Usage, "output", "output_tokens", "completion_tokens")
			if ev, ok := buildUsageEvent("deepseek", raw.Model, core.TokenUsage{
				UncachedInput: inUncached,
				CacheRead:     cacheRead,
				CacheWrite:    cacheWrite,
				Output:        output,
				ContextTokens: inUncached + cacheRead + cacheWrite,
			}); ok {
				return []core.CanonicalEvent{ev}, ""
			}
		}
	case "final":
		var out []core.CanonicalEvent
		if len(raw.Usage) > 0 {
			inUncached := int64FromAny(raw.Usage, "input", "input_tokens", "prompt_tokens")
			cacheRead := int64FromAny(raw.Usage, "cacheRead", "cache_read_tokens", "cached_input_tokens")
			cacheWrite := int64FromAny(raw.Usage, "cacheWrite", "cache_write_tokens")
			output := int64FromAny(raw.Usage, "output", "output_tokens", "completion_tokens")
			if ev, ok := buildUsageEvent("deepseek", raw.Model, core.TokenUsage{
				UncachedInput: inUncached,
				CacheRead:     cacheRead,
				CacheWrite:    cacheWrite,
				Output:        output,
				ContextTokens: inUncached + cacheRead + cacheWrite,
			}); ok {
				out = append(out, ev)
			}
		}
		if raw.Text != "" {
			out = append(out, core.CanonicalEvent{
				Type:    core.EventWorkerDelta,
				Payload: marshalPayload(map[string]string{"delta": raw.Text}),
			})
		}
		if raw.Text != "" || len(raw.Usage) > 0 {
			out = append(out, core.CanonicalEvent{
				Type:    core.EventSystemNotice,
				Payload: marshalPayload(map[string]string{"message": "turn completed"}),
			})
		}
		return out, ""
	}
	return nil, ""
}

func (d *DSHDriver) NativeResumeCommand(workdir, nativeSessionID string) (worker.NativeCommand, error) {
	if nativeSessionID == "" {
		return worker.NativeCommand{}, fmt.Errorf("deepseek session has no native sessionId yet")
	}
	return worker.NativeCommand{
		Workdir:         workdir,
		Adapter:         d.Name(),
		NativeSessionID: nativeSessionID,
		Command:         d.Binary,
		Args:            []string{"tui", "--resume", nativeSessionID},
	}, nil
}
