package usage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

func TestCodexPiGeminiScannerAndZeroDoubleCount(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	dataDir := filepath.Join(tmp, "data")

	// 1. Seed a real-format Codex rollout JSONL with duplicate heartbeat token_count + 2 turns.
	codexDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "14")
	_ = os.MkdirAll(codexDir, 0o755)
	codexID := "01a2743c-2c44-73a0-8c3f-4e9a7ad2c016"
	codexFile := filepath.Join(codexDir, "rollout-2026-12-14T10-00-00-"+codexID+".jsonl")
	today := time.Now().UTC().Format("2006-01-02")
	codexLines := "" +
		`{"timestamp":"` + today + `T01:00:00Z","type":"session_meta","payload":{"cwd":"/repo/backend","model":"gpt-5.4"}}` + "\n" +
		`{"timestamp":"` + today + `T01:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"检查缓存一致性和性能"}}` + "\n" +
		`{"timestamp":"` + today + `T01:00:05Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10000,"cached_input_tokens":6000,"cache_write_input_tokens":0,"output_tokens":500,"reasoning_output_tokens":50,"total_tokens":10500},"last_token_usage":{"input_tokens":10000},"model_context_window":258400}}}` + "\n" +
		// Duplicate heartbeat with identical total_tokens -> must NOT double count!
		`{"timestamp":"` + today + `T01:00:06Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10000,"cached_input_tokens":6000,"cache_write_input_tokens":0,"output_tokens":500,"reasoning_output_tokens":50,"total_tokens":10500},"last_token_usage":{"input_tokens":10000},"model_context_window":258400}}}` + "\n" +
		// Second API call
		`{"timestamp":"` + today + `T01:00:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":25000,"cached_input_tokens":18000,"cache_write_input_tokens":0,"output_tokens":1500,"reasoning_output_tokens":200,"total_tokens":26500},"last_token_usage":{"input_tokens":15000},"model_context_window":258400}}}` + "\n"
	_ = os.WriteFile(codexFile, []byte(codexLines), 0o644)

	// 2. Seed a real-format Pi JSONL.
	piDir := filepath.Join(home, ".pi", "agent", "sessions", "--repo--")
	_ = os.MkdirAll(piDir, 0o755)
	piFile := filepath.Join(piDir, "2026-12-14T02-00-00Z_pi-sess-1.jsonl")
	piLines := "" +
		`{"type":"session","id":"pi-sess-1","cwd":"/repo/backend"}` + "\n" +
		`{"type":"message","id":"m1","timestamp":"` + today + `T02:00:01Z","message":{"role":"user","content":"分析代码"}}` + "\n" +
		`{"type":"message","id":"m2","timestamp":"` + today + `T02:00:03Z","message":{"role":"assistant","provider":"deepseek","model":"deepseek-chat","usage":{"input":2000,"output":300,"cacheRead":8000,"cacheWrite":0,"totalTokens":10300,"cost":{"total":0}}}}` + "\n"
	_ = os.WriteFile(piFile, []byte(piLines), 0o644)

	// 3. Seed a real-format Gemini CLI session JSON under ~/.gemini/tmp/<proj>/chats/.
	geminiDir := filepath.Join(home, ".gemini", "tmp", "proj-hash-1", "chats")
	_ = os.MkdirAll(geminiDir, 0o755)
	geminiJSON := `{
  "sessionId": "gem-sess-1",
  "startTime": "` + today + `T03:00:00Z",
  "lastUpdated": "` + today + `T03:00:10Z",
  "messages": [
    {"id": "u1", "timestamp": "` + today + `T03:00:00Z", "type": "user", "content": "设计 Token 统计方案"},
    {"id": "g1", "timestamp": "` + today + `T03:00:05Z", "type": "gemini", "content": "以下是方案", "model": "gemini-2.5-pro", "tokens": {"input": 25000, "cached": 5000, "output": 1000, "thoughts": 0, "tool": 0, "total": 26000}}
  ]
}`
	_ = os.WriteFile(filepath.Join(geminiDir, "session-2026-12-14T03-00-gem-sess-1.json"), []byte(geminiJSON), 0o644)

	st, err := store.Open(filepath.Join(dataDir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	// Create an Axon project & adopted session matching the Codex rollout AND add a live record for the same external_key
	// to verify zero double-counting!
	_ = st.CreateProject(ctx, core.Project{ID: "proj_1", Name: "主站后端", RepoPath: "/repo/backend"})
	_ = st.CreateSession(ctx, core.Session{
		ID:          "sess_codex_1",
		ProjectID:   "proj_1",
		ExternalKey: "codex:" + codexID,
		Title:       "缓存排查",
		Status:      core.SessionIdle,
		ActiveWorker: core.WorkerBinding{
			AdapterName:     "codex",
			Model:           "gpt-5.4",
			NativeSessionID: codexID,
		},
	})
	_ = st.UpsertUsageRecord(ctx, core.UsageRecord{
		RecordKey:     "live:sess_codex_1:99",
		SessionID:     "sess_codex_1",
		ExternalKey:   "codex:" + codexID,
		ProjectID:     "proj_1",
		Source:        "live",
		Adapter:       "codex",
		Model:         "gpt-5.4",
		UncachedInput: 7000,
		CacheRead:     18000,
		OutputTokens:  1500,
		TotalTokens:   26500,
		CostUSD:       0.05,
		RecordedAt:    time.Now().UTC(),
	})

	svc := NewService(st, home, dataDir)
	n, err := svc.ScanAll(ctx)
	if err != nil {
		t.Fatalf("ScanAll: %v", err)
	}
	if n != 3 {
		t.Fatalf("expected 3 scanned files, got %d", n)
	}
	// Second scan with no file changes should skip everything (0 parsed).
	if n2, err := svc.ScanAll(ctx); err != nil || n2 != 0 {
		t.Fatalf("expected incremental 0 on unchanged files, got n=%d err=%v", n2, err)
	}

	// Verify per-session usage for sess_codex_1:
	// Total must be exactly 26,500 (NOT doubled with live record and NOT doubled by heartbeat!).
	// ContextTokens must be 15,000 (from last_token_usage, NOT 25,000 cumulative!).
	su, err := svc.SessionUsage(ctx, "sess_codex_1")
	if err != nil {
		t.Fatalf("SessionUsage: %v", err)
	}
	if su.Total.TotalTokens != 26500 {
		t.Fatalf("expected 26500 total tokens (zero double-count), got %d", su.Total.TotalTokens)
	}
	if su.ContextTokens != 15000 || su.ContextWindow != 258400 {
		t.Fatalf("expected context 15000/258400, got %d/%d", su.ContextTokens, su.ContextWindow)
	}

	// Verify global overview includes all 3 sessions (codex 26500 + pi 10300 + gemini 26000 = 62800).
	ov, err := svc.GlobalOverview(ctx, "all", "all")
	if err != nil {
		t.Fatalf("GlobalOverview: %v", err)
	}
	if ov.Summary.TotalTokens != 62800 {
		t.Fatalf("expected global total 62800, got %d", ov.Summary.TotalTokens)
	}
	if ov.Summary.SessionCount != 3 || ov.Summary.CostUSD <= 0 {
		t.Fatalf("unexpected global summary: %+v", ov.Summary)
	}
	if len(ov.ByAdapter) != 3 {
		t.Fatalf("expected 3 adapters, got %d", len(ov.ByAdapter))
	}
}
