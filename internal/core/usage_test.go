package core

import (
	"math"
	"testing"
)

func TestEstimateCostUSD(t *testing.T) {
	// Codex: 100K uncached ($0.125) + 1M cached ($0.125) + 10K output ($0.10) = $0.35
	u := TokenUsage{
		UncachedInput: 100_000,
		CacheRead:     1_000_000,
		Output:        10_000,
	}
	u.Normalize("codex", "gpt-5.4")
	if math.Abs(u.CostUSD-0.35) > 0.0001 {
		t.Fatalf("expected codex cost ~0.35, got %.6f", u.CostUSD)
	}
	if u.ContextWindow != 272_000 {
		t.Fatalf("expected 272000 context window, got %d", u.ContextWindow)
	}

	// Pi DeepSeek: 1M uncached ($0.28) + 1M cached ($0.028) + 1M output ($0.42) = $0.728
	d := TokenUsage{
		UncachedInput: 1_000_000,
		CacheRead:     1_000_000,
		Output:        1_000_000,
	}
	d.Normalize("pi", "deepseek/deepseek-chat")
	if math.Abs(d.CostUSD-0.728) > 0.0001 {
		t.Fatalf("expected deepseek cost ~0.728, got %.6f", d.CostUSD)
	}
	if d.ContextWindow != 200_000 {
		t.Fatalf("expected 200000 context window, got %d", d.ContextWindow)
	}

	// Gemini: 1M context window
	g := TokenUsage{
		UncachedInput: 100_000,
		CacheRead:     0,
		Output:        10_000,
	}
	g.Normalize("gemini", "gemini-2.5-pro")
	if g.ContextWindow != 1_000_000 {
		t.Fatalf("expected 1000000 context window for gemini, got %d", g.ContextWindow)
	}
}
