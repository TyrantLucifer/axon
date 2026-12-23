package cli

import (
	"encoding/json"

	"github.com/TyrantLucifer/axon/internal/core"
)

type usageEventPayload struct {
	Model         string  `json:"model,omitempty"`
	UncachedInput int64   `json:"uncached_input"`
	CacheRead     int64   `json:"cache_read"`
	CacheWrite    int64   `json:"cache_write"`
	Output        int64   `json:"output"`
	Reasoning     int64   `json:"reasoning,omitempty"`
	TotalTokens   int64   `json:"total_tokens"`
	ContextTokens int64   `json:"context_tokens,omitempty"`
	ContextWindow int64   `json:"context_window,omitempty"`
	CostUSD       float64 `json:"cost_usd"`
}

func buildUsageEvent(adapter, model string, u core.TokenUsage) (core.CanonicalEvent, bool) {
	u.Normalize(adapter, model)
	if u.TotalTokens <= 0 && u.ContextTokens <= 0 {
		return core.CanonicalEvent{}, false
	}
	raw, _ := json.Marshal(usageEventPayload{
		Model:         model,
		UncachedInput: u.UncachedInput,
		CacheRead:     u.CacheRead,
		CacheWrite:    u.CacheWrite,
		Output:        u.Output,
		Reasoning:     u.Reasoning,
		TotalTokens:   u.TotalTokens,
		ContextTokens: u.ContextTokens,
		ContextWindow: u.ContextWindow,
		CostUSD:       u.CostUSD,
	})
	return core.CanonicalEvent{
		Type:    core.EventWorkerUsage,
		Payload: raw,
	}, true
}

func int64FromAny(m map[string]any, keys ...string) int64 {
	if len(m) == 0 {
		return 0
	}
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case float64:
			return int64(x)
		case int64:
			return x
		case int:
			return int64(x)
		case json.Number:
			if n, err := x.Int64(); err == nil {
				return n
			}
		}
	}
	return 0
}

func float64FromAny(m map[string]any, keys ...string) float64 {
	if len(m) == 0 {
		return 0
	}
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case float64:
			return x
		case int64:
			return float64(x)
		case int:
			return float64(x)
		}
	}
	return 0
}
