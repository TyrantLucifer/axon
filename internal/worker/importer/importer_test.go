package importer

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

func TestDiscoverAndParseCodexBoilerplateAndGeminiSession(t *testing.T) {
	tmp := t.TempDir()

	// 1. Write a zstd-compressed Codex rollout file containing injected boilerplate + real Q&A.
	codexDir := filepath.Join(tmp, "codex", "2026", "12", "07")
	_ = os.MkdirAll(codexDir, 0o755)
	codexFile := filepath.Join(codexDir, "rollout-2026-12-07T10-20-30-01a24fd4-1111-2222-3333-444455556666.jsonl.zst")
	codexRaw := strings.Join([]string{
		`{"type":"session_meta","payload":{"cwd":"/home/dev/app"}}`,
		`{"type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions for /home/dev/app"}]}}`,
		`{"type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"<recommended_plugins> Here is a list of plugins..."}]}}`,
		`{"type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"Fix redis connection leak"}]}}`,
		`{"type":"response_item","payload":{"role":"assistant","content":[{"type":"output_text","text":"Found missing Close() in pool.go"}]}}`,
	}, "\n") + "\n"
	writeZst(t, codexFile, codexRaw)

	// 2. Write a real Gemini CLI session JSON under ~/.gemini/tmp/<project>/chats/.
	geminiDir := filepath.Join(tmp, "gemini", "proj-hash-abc", "chats")
	_ = os.MkdirAll(geminiDir, 0o755)
	geminiFile := filepath.Join(geminiDir, "session-2026-12-07T11-00-gem123.json")
	geminiRaw := `{
  "sessionId": "gem123",
  "projectHash": "proj-hash-abc",
  "startTime": "2026-12-07T11:00:00Z",
  "lastUpdated": "2026-12-07T11:05:00Z",
  "messages": [
    {"id": "m1", "timestamp": "2026-12-07T11:00:01Z", "type": "user", "content": "请排查网关 504 超时"},
    {"id": "m2", "timestamp": "2026-12-07T11:05:00Z", "type": "gemini", "content": "根因是上游连接池耗尽"}
  ]
}`
	if err := os.WriteFile(geminiFile, []byte(geminiRaw), 0o644); err != nil {
		t.Fatal(err)
	}

	reg := NewRegistry(SourceRoots{
		CodexDir:  filepath.Join(tmp, "codex"),
		GeminiDir: filepath.Join(tmp, "gemini"),
	})
	metas, err := reg.DiscoverAll(context.Background(), 10)
	if err != nil || len(metas) != 2 {
		t.Fatalf("expected 2 discovered sessions, got %d, err=%v", len(metas), err)
	}

	// Verify Codex skipped AGENTS.md and <recommended_plugins>.
	cEvents, cTitle, cSummary, cWorkdir, err := ParseFile("codex", codexFile, 50)
	if err != nil {
		t.Fatalf("ParseFile codex failed: %v", err)
	}
	if len(cEvents) != 2 || cWorkdir != "/home/dev/app" || cTitle != "Fix redis connection leak" || !strings.Contains(cSummary, "pool.go") {
		t.Fatalf("unexpected codex parse: events=%d title=%q workdir=%q summary=%q", len(cEvents), cTitle, cWorkdir, cSummary)
	}

	// Verify Gemini session JSON extracted title, messages, and timestamps.
	gEvents, gTitle, gSummary, _, firstTS, lastTS, err := ParseFileWithTimes("gemini", geminiFile, 50)
	if err != nil {
		t.Fatalf("ParseFileWithTimes gemini failed: %v", err)
	}
	if gTitle != "请排查网关 504 超时" || len(gEvents) != 2 {
		t.Fatalf("unexpected gemini parse: title=%q events=%d (%+v)", gTitle, len(gEvents), gEvents)
	}
	if gEvents[0].Type != core.EventUserMessage || gEvents[1].Type != core.EventWorkerDelta {
		t.Fatalf("unexpected gemini event sequence: %+v", gEvents)
	}
	if !strings.Contains(gSummary, "连接池耗尽") {
		t.Fatalf("gemini summary missed answer: %s", gSummary)
	}
	if firstTS.Format(time.RFC3339) != "2026-12-07T11:00:00Z" || lastTS.Format(time.RFC3339) != "2026-12-07T11:05:00Z" {
		t.Fatalf("unexpected gemini time range: [%v, %v]", firstTS, lastTS)
	}
}

func writeZst(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create zst: %v", err)
	}
	enc, _ := zstd.NewWriter(f)
	_, _ = enc.Write([]byte(content))
	_ = enc.Close()
	_ = f.Close()
}

func TestCanonicalExternalIDAndDedup(t *testing.T) {
	cases := []struct {
		adapter string
		path    string
		want    string
	}{
		{"codex", "/data/imported/mac/codex/rollout-2026-12-07T10-20-30-01a24fd4-1111-2222-3333-444455556666.jsonl.zst", "01a24fd4-1111-2222-3333-444455556666"},
		{"pi", "/data/imported/mac/pi/2026-12-07T09-38-02-630Z_abcdef-1234.jsonl", "abcdef-1234"},
		{"gemini", "/data/imported/mac/gemini/projhash__session-2026-12-07T11-00-gem123.json", "2026-12-07T11-00-gem123"},
		{"claude", "/data/imported/mac/claude/abc-123.jsonl", "abc-123"},
	}
	for _, tc := range cases {
		if got := CanonicalExternalID(tc.adapter, tc.path); got != tc.want {
			t.Fatalf("CanonicalExternalID(%q, %q) = %q, want %q", tc.adapter, tc.path, got, tc.want)
		}
	}

	now := time.Now().UTC()
	older := worker.ExternalSessionMeta{
		AdapterName: "gemini",
		ExternalID:  "sess-1",
		SourcePath:  "/tmp/old.json",
		UpdatedAt:   now,
	}
	newer := worker.ExternalSessionMeta{
		AdapterName: "gemini",
		ExternalID:  "sess-1",
		SourcePath:  "/tmp/new.json",
		UpdatedAt:   now.Add(5 * time.Second),
	}
	if !shouldReplaceDuplicate(older, newer) {
		t.Fatalf("expected newer duplicate to replace older")
	}
	if shouldReplaceDuplicate(newer, older) {
		t.Fatalf("expected older duplicate not to replace newer")
	}
}

func TestParseSummaryFastBoundedScan(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "huge.jsonl")
	var b strings.Builder
	b.WriteString(`{"type":"session_meta","payload":{"cwd":"/tmp/demo"}}` + "\n")
	for i := 0; i < 450; i++ {
		b.WriteString(`{"type":"event_msg","payload":{"type":"heartbeat"}}` + "\n")
	}
	b.WriteString(`{"type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"tail message beyond cap"}]}}` + "\n")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	title, _, workdir, err := ParseSummaryFast("codex", path)
	if err != nil {
		t.Fatalf("ParseSummaryFast failed: %v", err)
	}
	if workdir != "/tmp/demo" {
		t.Fatalf("expected workdir /tmp/demo, got %q", workdir)
	}
	if !strings.Contains(title, "tail message beyond cap") {
		t.Fatalf("expected ParseSummaryFast to find user title after long preamble, got title=%q", title)
	}
}

func TestParseFileWithTimesFallbackAndTailScan(t *testing.T) {
	tmp := t.TempDir()

	// 1. Fallback to file mtime when JSONL has no explicit timestamps (never time.Now()).
	noTSPath := filepath.Join(tmp, "no_ts.jsonl")
	noTSRaw := `{"role":"user","content":"legacy log without timestamp"}` + "\n" +
		`{"role":"assistant","content":"reply without timestamp"}` + "\n"
	if err := os.WriteFile(noTSPath, []byte(noTSRaw), 0o644); err != nil {
		t.Fatal(err)
	}
	oldMtime := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(noTSPath, oldMtime, oldMtime); err != nil {
		t.Fatal(err)
	}
	events, _, _, _, firstTS, lastTS, err := ParseFileWithTimes("claude", noTSPath, 50)
	if err != nil {
		t.Fatalf("ParseFileWithTimes no_ts failed: %v", err)
	}
	if !firstTS.Equal(oldMtime) || !lastTS.Equal(oldMtime) {
		t.Fatalf("expected file mtime fallback %v, got first=%v last=%v", oldMtime, firstTS, lastTS)
	}
	for i, ev := range events {
		if !ev.Timestamp.Equal(oldMtime) {
			t.Fatalf("event[%d] timestamp = %v, want mtime fallback %v", i, ev.Timestamp, oldMtime)
		}
	}

	// 2. Large uncompressed file (>256 KiB): ExtractLastTimestamp tail scan finds exact tail timestamp.
	bigPath := filepath.Join(tmp, "big.jsonl")
	bigStart := time.Date(2026, 10, 1, 1, 0, 0, 0, time.UTC)
	bigEnd := time.Date(2026, 10, 1, 3, 30, 0, 0, time.UTC)
	var b strings.Builder
	b.WriteString(`{"timestamp":"` + bigStart.Format(time.RFC3339) + `","role":"user","content":"start"}` + "\n")
	pad := strings.Repeat("x", 4096)
	for i := 0; i < 80; i++ {
		b.WriteString(`{"timestamp":"` + bigStart.Add(time.Duration(i+1)*time.Second).Format(time.RFC3339) + `","role":"assistant","content":"` + pad + `"}` + "\n")
	}
	b.WriteString(`{"timestamp":"` + bigEnd.Format(time.RFC3339) + `","role":"assistant","content":"done"}` + "\n")
	if err := os.WriteFile(bigPath, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ExtractLastTimestamp(bigPath); !got.Equal(bigEnd) {
		t.Fatalf("ExtractLastTimestamp(big) = %v, want %v", got, bigEnd)
	}
	// Truncating maxEvents to 2 still reports the full file's earliest firstTS and latest lastTS.
	events, _, _, _, firstTS, lastTS, err = ParseFileWithTimes("codex", bigPath, 2)
	if err != nil {
		t.Fatalf("ParseFileWithTimes big failed: %v", err)
	}
	if len(events) != 2 || !firstTS.Equal(bigStart) || !lastTS.Equal(bigEnd) {
		t.Fatalf("expected truncated events=2 with full range [%v, %v], got events=%d [%v, %v]", bigStart, bigEnd, len(events), firstTS, lastTS)
	}
}

func TestDiscoverSkipsAxonOwnedExecAndSubagentCodexRollouts(t *testing.T) {
	tmp := t.TempDir()
	codexDir := filepath.Join(tmp, "codex", "2026", "12", "25")
	importedCodexDir := filepath.Join(tmp, "imported", "mac", "codex")
	_ = os.MkdirAll(codexDir, 0o755)
	_ = os.MkdirAll(importedCodexDir, 0o755)

	writeFile := func(dir, name, content string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if strings.HasSuffix(name, ".zst") {
			writeZst(t, p, content)
			return
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	writeFile(codexDir, "rollout-2026-12-25T10-00-00-axon-001.jsonl",
		`{"type":"session_meta","payload":{"id":"axon-001","originator":"axon","source":"vscode","cwd":"/repo"}}`+"\n")
	writeFile(codexDir, "rollout-2026-12-25T10-01-00-axon-002.jsonl.zst",
		`{"type":"session_meta","payload":{"id":"axon-002","originator":"axon","source":"vscode","cwd":"/repo"}}`+"\n")
	writeFile(codexDir, "rollout-2026-12-25T10-02-00-exec-001.jsonl",
		`{"type":"session_meta","payload":{"id":"exec-001","originator":"codex_exec","source":"exec","cwd":"/repo"}}`+"\n")
	writeFile(importedCodexDir, "rollout-2026-12-25T10-03-00-exec-mac.jsonl",
		`{"type":"session_meta","payload":{"id":"exec-mac","originator":"codex_exec","source":"exec","cwd":"/repo"}}`+"\n")
	writeFile(codexDir, "rollout-2026-12-25T10-04-00-sub-001.jsonl",
		`{"type":"session_meta","payload":{"id":"sub-001","originator":"Codex Desktop","source":{"subagent":{"thread_spawn":{"parent_thread_id":"p1"}}},"cwd":"/repo"}}`+"\n")

	writeFile(codexDir, "rollout-2026-12-25T10-05-00-desktop-001.jsonl",
		`{"type":"session_meta","payload":{"id":"desktop-001","originator":"Codex Desktop","source":"vscode","cwd":"/repo"}}`+"\n")
	writeFile(codexDir, "rollout-2026-12-25T10-06-00-cli-001.jsonl",
		`{"type":"session_meta","payload":{"id":"cli-001","originator":"codex_cli_rs","source":"cli","cwd":"/repo"}}`+"\n")
	writeFile(codexDir, "rollout-2026-12-25T10-07-00-legacy-001.jsonl",
		`{"type":"session_meta","payload":{"cwd":"/repo"}}`+"\n")

	reg := NewRegistry(SourceRoots{
		CodexDir:    filepath.Join(tmp, "codex"),
		ImportedDir: filepath.Join(tmp, "imported"),
	})
	metas, err := reg.DiscoverAll(context.Background(), 20)
	if err != nil {
		t.Fatalf("DiscoverAll: %v", err)
	}
	got := map[string]bool{}
	for _, m := range metas {
		got[m.ExternalID] = true
	}
	for _, want := range []string{"desktop-001", "cli-001", "legacy-001"} {
		if !got[want] {
			t.Fatalf("expected interactive codex session %q to be discovered, got %+v", want, got)
		}
	}
	for _, skip := range []string{"axon-001", "axon-002", "exec-001", "exec-mac", "sub-001"} {
		if got[skip] {
			t.Fatalf("expected non-external codex session %q to be skipped, got %+v", skip, got)
		}
	}
}

func TestDiscoverSkipsNonExternalAgyClaudePiDeepSeekAndGeminiSessions(t *testing.T) {
	tmp := t.TempDir()

	agySubLogs := filepath.Join(tmp, "agy", "agy-sub-1", ".system_generated", "logs")
	agyAxonLogs := filepath.Join(tmp, "agy", "agy-axon-1", ".system_generated", "logs")
	agyRealLogs := filepath.Join(tmp, "agy", "agy-real-1", ".system_generated", "logs")
	agyLongLogs := filepath.Join(tmp, "agy", "agy-long-preamble-1", ".system_generated", "logs")
	for _, d := range []string{agySubLogs, agyAxonLogs, agyRealLogs, agyLongLogs} {
		_ = os.MkdirAll(d, 0o755)
	}
	_ = os.WriteFile(filepath.Join(agySubLogs, "transcript.jsonl"), []byte(strings.Join([]string{
		`{"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"subagent task"}`,
		`{"type":"PLANNER_RESPONSE","source":"MODEL","content":"Audit completed"}`,
	}, "\n")+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(agyAxonLogs, "transcript.jsonl"), []byte(strings.Join([]string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"<USER_REQUEST>\n[Axon 专家角色预设：RSI]\n请修复 bug\n</USER_REQUEST>"}`,
		`{"type":"PLANNER_RESPONSE","source":"MODEL","content":"好的"}`,
	}, "\n")+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(agyRealLogs, "transcript.jsonl"), []byte(strings.Join([]string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"<USER_REQUEST>\n帮我设计分布式锁\n</USER_REQUEST>"}`,
		`{"type":"PLANNER_RESPONSE","source":"MODEL","content":"方案如下"}`,
	}, "\n")+"\n"), 0o644)
	var agyLongBuf strings.Builder
	for i := 0; i < 35; i++ {
		agyLongBuf.WriteString(`{"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"boot notice"}` + "\n")
	}
	agyLongBuf.WriteString(`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"<USER_REQUEST>\n正常用户提问\n</USER_REQUEST>"}` + "\n")
	_ = os.WriteFile(filepath.Join(agyLongLogs, "transcript.jsonl"), []byte(agyLongBuf.String()), 0o644)

	claudeProj := filepath.Join(tmp, "claude", "-repo")
	claudeImported := filepath.Join(tmp, "imported", "mac", "claude")
	_ = os.MkdirAll(claudeProj, 0o755)
	_ = os.MkdirAll(claudeImported, 0o755)
	_ = os.WriteFile(filepath.Join(claudeImported, "agent-abc123.jsonl"), []byte(
		`{"type":"user","message":{"role":"user","content":"subagent prompt"}}`+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(claudeProj, "claude-sidechain-1.jsonl"), []byte(
		`{"type":"user","isSidechain":true,"message":{"role":"user","content":"sidechain"}}`+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(claudeProj, "claude-axon-1.jsonl"), []byte(
		`{"type":"queue-operation","operation":"enqueue","content":"# OneMemory 长期记忆索引（Progressive Disclosure · 按需读取）\n你好"}`+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(claudeProj, "claude-real-1.jsonl"), []byte(
		`{"type":"user","isSidechain":false,"message":{"role":"user","content":"Review my SQL query"}}`+"\n"), 0o644)

	piDir := filepath.Join(tmp, "pi", "--repo--")
	_ = os.MkdirAll(piDir, 0o755)
	_ = os.WriteFile(filepath.Join(piDir, "2026-12-25T10-00-00-000Z_pi-axon-1.jsonl"), []byte(strings.Join([]string{
		`{"type":"session","cwd":"/repo"}`,
		`{"type":"message","message":{"role":"user","content":"# OneMemory 长期记忆索引（Progressive Disclosure · 按需读取）\n你好"}}`,
	}, "\n")+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(piDir, "2026-12-25T10-01-00-000Z_pi-real-1.jsonl"), []byte(strings.Join([]string{
		`{"type":"session","cwd":"/repo"}`,
		`{"type":"message","message":{"role":"user","content":"帮我写个 Go 脚本"}}`,
	}, "\n")+"\n"), 0o644)

	dshAxonDir := filepath.Join(tmp, "dsh", "--repo--", "dsh-axon-1")
	dshRealDir := filepath.Join(tmp, "dsh", "--repo--", "dsh-real-1")
	dshReviewDir := filepath.Join(tmp, "dsh", "--repo--", "dsh-review-axon-1")
	for _, d := range []string{dshAxonDir, dshRealDir, dshReviewDir} {
		_ = os.MkdirAll(d, 0o755)
	}
	handoffJSON, _ := json.Marshal(core.CompileHandoff(core.Session{ID: "sess_1", Title: "排查"}, nil, core.DiffSnapshot{}, "codex", "deepseek"))
	writeZst(t, filepath.Join(dshAxonDir, "session.v4.jsonl.zstd"),
		`{"type":"session","version":4,"cwd":"/repo"}`+"\n"+
			`{"type":"user/message","data":{"content":[{"type":"text","text":`+string(handoffJSON)+`}]}}`+"\n")
	writeZst(t, filepath.Join(dshRealDir, "session.v4.jsonl.zstd"),
		`{"type":"session","version":4,"cwd":"/repo"}`+"\n"+
			`{"type":"user/message","data":{"content":[{"type":"text","text":"分析一下内存泄漏"}]}}`+"\n")
	writeZst(t, filepath.Join(dshReviewDir, "session.v4.jsonl.zstd"),
		`{"type":"session","version":4,"cwd":"/repo"}`+"\n"+
			`{"type":"user/message","data":{"content":[{"type":"text","text":"帮我 review 一下 importer.go"}]}}`+"\n"+
			`{"type":"assistant/message","data":{"message":{"role":"assistant","content":[{"type":"text","text":"里面包含 # Axon Session Handoff 标记"}]}}}`+"\n")

	geminiChats := filepath.Join(tmp, "gemini", "proj1", "chats")
	_ = os.MkdirAll(geminiChats, 0o755)
	_ = os.WriteFile(filepath.Join(geminiChats, "session-gemini-axon-1.json"), []byte(
		`{"sessionId":"gemini-axon-1","messages":[{"type":"user","content":`+string(handoffJSON)+`}]}`), 0o644)
	_ = os.WriteFile(filepath.Join(geminiChats, "session-gemini-real-1.json"), []byte(
		`{"sessionId":"gemini-real-1","messages":[{"type":"user","content":"Explain Go escape analysis"}]}`), 0o644)

	reg := NewRegistry(SourceRoots{
		AgyDir:      filepath.Join(tmp, "agy"),
		ClaudeDir:   filepath.Join(tmp, "claude"),
		PiDir:       filepath.Join(tmp, "pi"),
		DSHDir:      filepath.Join(tmp, "dsh"),
		GeminiDir:   filepath.Join(tmp, "gemini"),
		ImportedDir: filepath.Join(tmp, "imported"),
	})
	metas, err := reg.DiscoverAll(context.Background(), 50)
	if err != nil {
		t.Fatalf("DiscoverAll: %v", err)
	}
	got := map[string]bool{}
	for _, m := range metas {
		got[m.ExternalID] = true
	}
	for _, want := range []string{"agy-real-1", "agy-long-preamble-1", "claude-real-1", "pi-real-1", "dsh-real-1", "dsh-review-axon-1", "gemini-real-1"} {
		if !got[want] {
			t.Fatalf("expected genuine external session %q to be discovered, got %+v", want, got)
		}
	}
	for _, skip := range []string{"agy-sub-1", "agy-axon-1", "agent-abc123", "claude-sidechain-1", "claude-axon-1", "pi-axon-1", "dsh-axon-1", "gemini-axon-1"} {
		if got[skip] {
			t.Fatalf("expected non-external session %q to be skipped, got %+v", skip, got)
		}
	}
}
