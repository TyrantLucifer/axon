package usage

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

func TestTurnTelemetryPersistenceAndLeaderboard(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	// Verify point lookup GetUsageScanState (miss -> upsert -> hit).
	if _, ok, err := st.GetUsageScanState(ctx, "v3:/nonexistent.jsonl"); err != nil || ok {
		t.Fatalf("expected miss on GetUsageScanState, got ok=%v err=%v", ok, err)
	}
	if err := st.UpsertUsageScanState(ctx, "v3:/tmp/demo.jsonl", 123456789, 4096); err != nil {
		t.Fatalf("UpsertUsageScanState: %v", err)
	}
	gotState, ok, err := st.GetUsageScanState(ctx, "v3:/tmp/demo.jsonl")
	if err != nil || !ok || gotState.ModTimeNs != 123456789 || gotState.FileSize != 4096 {
		t.Fatalf("unexpected GetUsageScanState result: %+v ok=%v err=%v", gotState, ok, err)
	}

	now := time.Now().UTC()
	_ = st.CreateSession(ctx, core.Session{
		ID:     "sess_corp_pi",
		Title:  "Corp Pi Benchmark",
		Status: core.SessionIdle,
		Zone:   "corp",
		ActiveWorker: core.WorkerBinding{
			AdapterName: "pi",
			Model:       "deepseek-chat",
		},
		CreatedAt: now,
		UpdatedAt: now,
	})
	_ = st.CreateSession(ctx, core.Session{
		ID:     "sess_personal_codex",
		Title:  "Personal Codex Benchmark",
		Status: core.SessionIdle,
		Zone:   "personal",
		ActiveWorker: core.WorkerBinding{
			AdapterName: "codex",
			Model:       "gpt-5.4",
		},
		CreatedAt: now,
		UpdatedAt: now,
	})

	// Insert 20 corp/pi turns with TTFT 100ms..2000ms (step 100ms) -> exact P50=1000ms, P95=1900ms.
	// TPS = 80.0 on first 19 turns, 100.0 on last turn (avg = 81.0, last = 100.0).
	var piRecs []core.UsageRecord
	for i := 1; i <= 20; i++ {
		tps := 80.0
		if i == 20 {
			tps = 100.0
		}
		piRecs = append(piRecs, core.UsageRecord{
			RecordKey:     fmt.Sprintf("live:sess_corp_pi:%d", i),
			SessionID:     "sess_corp_pi",
			Source:        "live",
			Adapter:       "pi",
			Model:         "deepseek-chat",
			UncachedInput: 1000,
			CacheRead:     3000,
			OutputTokens:  400,
			TotalTokens:   4400,
			CostUSD:       0.01,
			TTFTMs:        int64(i * 100),
			DurationMs:    5000,
			TPS:           tps,
			TrustTier:     "corp",
			RecordedAt:    now.Add(time.Duration(i) * time.Second),
		})
	}
	if err := st.UpsertUsageRecordsBatch(ctx, piRecs); err != nil {
		t.Fatalf("UpsertUsageRecordsBatch pi: %v", err)
	}

	// Insert 2 personal/codex turns: one with explicit TPS=40, one with TPS=0 derived from 600 output / (6500-500)ms = 100 TPS.
	codexRecs := []core.UsageRecord{
		{
			RecordKey:     "live:sess_personal_codex:1",
			SessionID:     "sess_personal_codex",
			Source:        "live",
			Adapter:       "codex",
			Model:         "gpt-5.4",
			UncachedInput: 2000,
			CacheRead:     2000,
			OutputTokens:  500,
			TotalTokens:   4500,
			CostUSD:       0.05,
			TTFTMs:        300,
			DurationMs:    4000,
			TPS:           40.0,
			TrustTier:     "personal",
			RecordedAt:    now.Add(1 * time.Minute),
		},
		{
			RecordKey:     "live:sess_personal_codex:2",
			SessionID:     "sess_personal_codex",
			Source:        "live",
			Adapter:       "codex",
			Model:         "gpt-5.4",
			UncachedInput: 2000,
			CacheRead:     2000,
			OutputTokens:  600,
			TotalTokens:   4600,
			CostUSD:       0.06,
			TTFTMs:        500,
			DurationMs:    6500,
			TPS:           0, // derived: 600 / ((6500-500)/1000) = 100.0
			TrustTier:     "personal",
			RecordedAt:    now.Add(2 * time.Minute),
		},
	}
	if err := st.UpsertUsageRecordsBatch(ctx, codexRecs); err != nil {
		t.Fatalf("UpsertUsageRecordsBatch codex: %v", err)
	}

	// Verify raw SQLite persistence round-trip for the 4 new columns.
	listed, err := st.ListUsageRecordsForSession(ctx, "sess_corp_pi", "")
	if err != nil || len(listed) != 20 {
		t.Fatalf("ListUsageRecordsForSession: len=%d err=%v", len(listed), err)
	}
	if listed[0].TTFTMs != 100 || listed[0].DurationMs != 5000 || listed[0].TPS != 80.0 || listed[0].TrustTier != "corp" {
		t.Fatalf("unexpected persisted telemetry on row 0: %+v", listed[0])
	}

	svc := NewService(st, tmp, tmp)

	// 1. Verify SessionUsage speed metrics for sess_corp_pi.
	piView, err := svc.SessionUsage(ctx, "sess_corp_pi")
	if err != nil {
		t.Fatalf("SessionUsage pi: %v", err)
	}
	if math.Abs(piView.AvgTPS-81.0) > 0.01 || math.Abs(piView.LastTPS-100.0) > 0.01 {
		t.Fatalf("expected pi AvgTPS=81.0 LastTPS=100.0, got avg=%.2f last=%.2f", piView.AvgTPS, piView.LastTPS)
	}
	// Avg of 100..2000 is 1050ms; last is 2000ms.
	if piView.AvgTTFTMs != 1050 || piView.LastTTFTMs != 2000 {
		t.Fatalf("expected pi AvgTTFTMs=1050 LastTTFTMs=2000, got avg=%d last=%d", piView.AvgTTFTMs, piView.LastTTFTMs)
	}

	// 2. Verify SessionUsage derived TPS fallback for sess_personal_codex: avg(40, 100) = 70, last = 100.
	codexView, err := svc.SessionUsage(ctx, "sess_personal_codex")
	if err != nil {
		t.Fatalf("SessionUsage codex: %v", err)
	}
	if math.Abs(codexView.AvgTPS-70.0) > 0.01 || math.Abs(codexView.LastTPS-100.0) > 0.01 {
		t.Fatalf("expected codex AvgTPS=70.0 LastTPS=100.0, got avg=%.2f last=%.2f", codexView.AvgTPS, codexView.LastTPS)
	}
	if codexView.AvgTTFTMs != 400 || codexView.LastTTFTMs != 500 {
		t.Fatalf("expected codex AvgTTFTMs=400 LastTTFTMs=500, got avg=%d last=%d", codexView.AvgTTFTMs, codexView.LastTTFTMs)
	}

	// 3. Verify GlobalOverview SpeedLeaderboard + ByTier.
	ov, err := svc.GlobalOverview(ctx, "all", "all")
	if err != nil {
		t.Fatalf("GlobalOverview: %v", err)
	}
	if len(ov.SpeedLeaderboard) != 2 {
		t.Fatalf("expected 2 entries in SpeedLeaderboard, got %d: %+v", len(ov.SpeedLeaderboard), ov.SpeedLeaderboard)
	}
	// Sorted by AvgTPS DESC: pi (81.0) before codex (70.0).
	first := ov.SpeedLeaderboard[0]
	if first.Adapter != "pi" || first.Model != "deepseek-chat" || first.TrustTier != "corp" {
		t.Fatalf("unexpected leaderboard #1 identity: %+v", first)
	}
	if first.TurnCount != 20 || math.Abs(first.AvgTPS-81.0) > 0.01 || first.P50TTFTMs != 1000 || first.P95TTFTMs != 1900 || first.AvgDurationMs != 5000 || first.TotalOutputTokens != 8000 {
		t.Fatalf("unexpected leaderboard #1 metrics: %+v", first)
	}
	second := ov.SpeedLeaderboard[1]
	if second.Adapter != "codex" || second.Model != "gpt-5.4" || second.TrustTier != "personal" {
		t.Fatalf("unexpected leaderboard #2 identity: %+v", second)
	}
	if second.TurnCount != 2 || math.Abs(second.AvgTPS-70.0) > 0.01 || second.P50TTFTMs != 300 || second.P95TTFTMs != 500 || second.AvgDurationMs != 5250 || second.TotalOutputTokens != 1100 {
		t.Fatalf("unexpected leaderboard #2 metrics: %+v", second)
	}

	// Verify ByTier breakdown: corp (88,000 tokens, $0.20, 20 turns, 75% cache hit) vs personal (9,100 tokens, $0.11, 2 turns, 50% cache hit).
	if len(ov.ByTier) != 2 {
		t.Fatalf("expected 2 tier buckets, got %d: %+v", len(ov.ByTier), ov.ByTier)
	}
	if ov.ByTier[0].Key != "corp" || ov.ByTier[0].TotalTokens != 88000 || ov.ByTier[0].Turns != 20 || ov.ByTier[0].Sessions != 1 || math.Abs(ov.ByTier[0].CostUSD-0.20) > 0.0001 || math.Abs(ov.ByTier[0].CacheHitRate-75.0) > 0.1 {
		t.Fatalf("unexpected corp tier bucket: %+v", ov.ByTier[0])
	}
	if ov.ByTier[1].Key != "personal" || ov.ByTier[1].TotalTokens != 9100 || ov.ByTier[1].Turns != 2 || ov.ByTier[1].Sessions != 1 || math.Abs(ov.ByTier[1].CostUSD-0.11) > 0.0001 || math.Abs(ov.ByTier[1].CacheHitRate-50.0) > 0.1 {
		t.Fatalf("unexpected personal tier bucket: %+v", ov.ByTier[1])
	}
}
