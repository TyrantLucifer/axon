package core

import (
	"math"
	"strings"
	"sync/atomic"
	"time"
)

// ContextWindowLookup resolves an explicitly configured context window size (in tokens)
// from managed provider configs or local agent config files. Returning <= 0 falls back
// to the built-in heuristic table in ResolveContextWindow.
type ContextWindowLookup func(adapter, model string) int64

var customContextWindowLookup atomic.Pointer[ContextWindowLookup]

// SetContextWindowLookup registers a race-free process-wide context window resolver
// (typically backed by providers.Manager) while keeping internal/core stdlib-only (A1).
func SetContextWindowLookup(fn ContextWindowLookup) {
	if fn == nil {
		customContextWindowLookup.Store(nil)
		return
	}
	customContextWindowLookup.Store(&fn)
}

// LookupConfiguredContextWindow returns an explicitly configured context window (> 0) if known.
func LookupConfiguredContextWindow(adapter, model string) int64 {
	if fnPtr := customContextWindowLookup.Load(); fnPtr != nil && *fnPtr != nil {
		if win := (*fnPtr)(adapter, model); win > 0 {
			return win
		}
	}
	return 0
}

// TokenUsage represents normalized token consumption and context-window occupancy for a turn or aggregate.
type TokenUsage struct {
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

// UsageRecord is one immutable ledger row representing a single LLM call or turn usage record.
type UsageRecord struct {
	RecordKey     string    `json:"record_key"`
	SessionID     string    `json:"session_id,omitempty"`
	ExternalKey   string    `json:"external_key,omitempty"`
	ProjectID     string    `json:"project_id,omitempty"`
	Source        string    `json:"source"` // "live" | "external"
	Adapter       string    `json:"adapter"`
	Model         string    `json:"model,omitempty"`
	Title         string    `json:"title,omitempty"`
	Workdir       string    `json:"workdir,omitempty"`
	UncachedInput int64     `json:"uncached_input"`
	CacheRead     int64     `json:"cache_read"`
	CacheWrite    int64     `json:"cache_write"`
	OutputTokens  int64     `json:"output_tokens"`
	Reasoning     int64     `json:"reasoning_tokens,omitempty"`
	TotalTokens   int64     `json:"total_tokens"`
	ContextTokens int64     `json:"context_tokens,omitempty"`
	ContextWindow int64     `json:"context_window,omitempty"`
	CostUSD       float64   `json:"cost_usd"`
	TTFTMs        int64     `json:"ttft_ms,omitempty"`
	DurationMs    int64     `json:"duration_ms,omitempty"`
	TPS           float64   `json:"tps,omitempty"`
	TrustTier     string    `json:"trust_tier,omitempty"` // "corp" | "personal" | ""
	RecordedAt    time.Time `json:"recorded_at"`
}

// ModelPricing defines official public API pricing in USD per 1,000,000 tokens.
type ModelPricing struct {
	InputPer1M      float64
	CacheReadPer1M  float64
	CacheWritePer1M float64
	OutputPer1M     float64
}

// Normalize fills derived totals, context window defaults, and standard API cost if not already set.
func (u *TokenUsage) Normalize(adapter, model string) {
	if u.UncachedInput < 0 {
		u.UncachedInput = 0
	}
	if u.CacheRead < 0 {
		u.CacheRead = 0
	}
	if u.CacheWrite < 0 {
		u.CacheWrite = 0
	}
	if u.Output < 0 {
		u.Output = 0
	}
	if u.Reasoning < 0 {
		u.Reasoning = 0
	}
	sum := u.UncachedInput + u.CacheRead + u.CacheWrite + u.Output
	if u.TotalTokens <= 0 || sum > u.TotalTokens {
		u.TotalTokens = sum
	}
	if u.ContextWindow <= 0 {
		u.ContextWindow = ResolveContextWindow(adapter, model)
	}
	if u.CostUSD <= 0 && u.TotalTokens > 0 {
		u.CostUSD = EstimateCostUSD(adapter, model, *u)
	}
}

// CacheHitRate returns CacheRead / (UncachedInput + CacheRead + CacheWrite) in [0, 1].
func (u TokenUsage) CacheHitRate() float64 {
	totalIn := u.UncachedInput + u.CacheRead + u.CacheWrite
	if totalIn <= 0 {
		return 0
	}
	return float64(u.CacheRead) / float64(totalIn)
}

// LookupStandardPricing returns standard official API pricing (USD / 1M tokens) for a model/engine.
func LookupStandardPricing(adapter, model string) ModelPricing {
	m := strings.ToLower(strings.TrimSpace(model))
	a := strings.ToLower(strings.TrimSpace(adapter))

	// Strip provider prefix like "deepseek/deepseek-chat" or "openai/gpt-5.4".
	if idx := strings.LastIndex(m, "/"); idx >= 0 {
		m = m[idx+1:]
	}

	switch {
	// DeepSeek family (standard official DeepSeek API rates: $0.28 / $0.028 / $0.42 per 1M)
	case strings.Contains(m, "deepseek"):
		if strings.Contains(m, "flash") || strings.Contains(m, "lite") {
			return ModelPricing{InputPer1M: 0.14, CacheReadPer1M: 0.014, CacheWritePer1M: 0.14, OutputPer1M: 0.28}
		}
		return ModelPricing{InputPer1M: 0.28, CacheReadPer1M: 0.028, CacheWritePer1M: 0.28, OutputPer1M: 0.42}

	// Anthropic Claude family (standard Anthropic API rates)
	case strings.Contains(m, "claude") || strings.Contains(m, "opus") || strings.Contains(m, "sonnet") || strings.Contains(m, "haiku"):
		switch {
		case strings.Contains(m, "opus"):
			return ModelPricing{InputPer1M: 15.0, CacheReadPer1M: 1.50, CacheWritePer1M: 18.75, OutputPer1M: 75.0}
		case strings.Contains(m, "haiku"):
			return ModelPricing{InputPer1M: 0.80, CacheReadPer1M: 0.08, CacheWritePer1M: 1.00, OutputPer1M: 4.0}
		default: // sonnet
			return ModelPricing{InputPer1M: 3.0, CacheReadPer1M: 0.30, CacheWritePer1M: 3.75, OutputPer1M: 15.0}
		}

	// Google Gemini family (standard Gemini API rates)
	case strings.Contains(m, "gemini"):
		if strings.Contains(m, "flash") || strings.Contains(m, "lite") {
			return ModelPricing{InputPer1M: 0.30, CacheReadPer1M: 0.075, CacheWritePer1M: 0.30, OutputPer1M: 2.50}
		}
		return ModelPricing{InputPer1M: 1.25, CacheReadPer1M: 0.3125, CacheWritePer1M: 1.25, OutputPer1M: 10.0}

	// OpenAI GPT / o-series family (standard OpenAI API rates)
	case strings.Contains(m, "gpt-") || strings.HasPrefix(m, "o1") || strings.HasPrefix(m, "o3") || strings.HasPrefix(m, "o4"):
		if strings.Contains(m, "nano") {
			return ModelPricing{InputPer1M: 0.10, CacheReadPer1M: 0.01, CacheWritePer1M: 0.10, OutputPer1M: 0.40}
		}
		if strings.Contains(m, "mini") {
			return ModelPricing{InputPer1M: 0.25, CacheReadPer1M: 0.025, CacheWritePer1M: 0.25, OutputPer1M: 2.00}
		}
		// Flagship GPT-5 / Codex tier ($1.25 input / $0.125 cached / $10.00 output)
		return ModelPricing{InputPer1M: 1.25, CacheReadPer1M: 0.125, CacheWritePer1M: 1.25, OutputPer1M: 10.0}
	}

	// Adapter-level fallback when model name is absent or custom (e.g. auto).
	switch a {
	case "pi", "deepseek", "dsh":
		return ModelPricing{InputPer1M: 0.28, CacheReadPer1M: 0.028, CacheWritePer1M: 0.28, OutputPer1M: 0.42}
	case "codex", "openai":
		return ModelPricing{InputPer1M: 1.25, CacheReadPer1M: 0.125, CacheWritePer1M: 1.25, OutputPer1M: 10.0}
	case "agy", "gemini", "google":
		return ModelPricing{InputPer1M: 1.25, CacheReadPer1M: 0.3125, CacheWritePer1M: 1.25, OutputPer1M: 10.0}
	case "claude", "anthropic":
		return ModelPricing{InputPer1M: 3.0, CacheReadPer1M: 0.30, CacheWritePer1M: 3.75, OutputPer1M: 15.0}
	default:
		return ModelPricing{InputPer1M: 1.25, CacheReadPer1M: 0.125, CacheWritePer1M: 1.25, OutputPer1M: 10.0}
	}
}

// EstimateCostUSD calculates standard official API cost in USD (rounded to 6 decimal places).
func EstimateCostUSD(adapter, model string, u TokenUsage) float64 {
	p := LookupStandardPricing(adapter, model)
	cost := (float64(u.UncachedInput)*p.InputPer1M +
		float64(u.CacheRead)*p.CacheReadPer1M +
		float64(u.CacheWrite)*p.CacheWritePer1M +
		float64(u.Output)*p.OutputPer1M) / 1_000_000.0
	return math.Round(cost*1_000_000) / 1_000_000
}

// ResolveContextWindow returns the context window size (in tokens) for a known model/engine.
// Resolution priority: configured provider/local model spec > built-in model heuristics > adapter defaults.
func ResolveContextWindow(adapter, model string) int64 {
	if win := LookupConfiguredContextWindow(adapter, model); win > 0 {
		return win
	}
	m := strings.ToLower(strings.TrimSpace(model))
	a := strings.ToLower(strings.TrimSpace(adapter))
	if idx := strings.LastIndex(m, "/"); idx >= 0 {
		m = m[idx+1:]
	}

	switch {
	case strings.Contains(m, "gpt-5"):
		return 272_000
	case strings.Contains(m, "gpt-4.1"):
		return 1_000_000
	case strings.HasPrefix(m, "o3") || strings.HasPrefix(m, "o4"):
		return 200_000
	case strings.Contains(m, "gemini"):
		return 1_000_000
	case strings.Contains(m, "deepseek"):
		return 200_000
	case strings.Contains(m, "claude"):
		if strings.Contains(m, "1m") {
			return 1_000_000
		}
		return 200_000
	}

	switch a {
	case "codex", "openai":
		return 272_000
	case "pi", "deepseek", "dsh":
		return 200_000
	case "agy", "gemini", "google":
		return 1_000_000
	case "claude", "anthropic":
		return 200_000
	default:
		return 200_000
	}
}
