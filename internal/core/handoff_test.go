package core

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCompileHandoff(t *testing.T) {
	sess := Session{
		ID:           "sess_h1",
		Title:        "Fix auth timeout",
		WorktreePath: "/tmp/wt/sess_h1",
		Branch:       "axon/sess_h1",
	}
	events := []CanonicalEvent{
		{Seq: 1, Type: EventUserMessage, Payload: json.RawMessage(`{"text":"investigate login timeout"}`)},
		{Seq: 2, Type: EventWorkerDelta, Payload: json.RawMessage(`{"delta":"root cause: mutex not released"}`)},
	}
	diff := DiffSnapshot{Status: "M auth.go", Stat: "auth.go | 4 ++--"}

	md := CompileHandoff(sess, events, diff, "claude", "codex")
	for _, want := range []string{"sess_h1", "`claude` -> `codex`", "investigate login timeout", "mutex not released", "M auth.go"} {
		if !strings.Contains(md, want) {
			t.Fatalf("handoff missing %q:\n%s", want, md)
		}
	}
}

func TestParseInlinePresetDirective(t *testing.T) {
	cases := []struct {
		name      string
		input     string
		wantOK    bool
		wantKind  string
		wantTgt   string
		wantTask  string
		wantEsc   bool
		wantClean string
	}{
		{name: "bare rsi", input: "@rsi", wantOK: true, wantKind: "mention", wantTgt: "rsi", wantTask: ""},
		{name: "rsi with task", input: "@rsi 排查飞书卡片卡住", wantOK: true, wantKind: "mention", wantTgt: "rsi", wantTask: "排查飞书卡片卡住"},
		{name: "rsi with cn comma", input: "@rsi，帮我排查卡片问题", wantOK: true, wantKind: "mention", wantTgt: "rsi", wantTask: "帮我排查卡片问题"},
		{name: "rsi with colon", input: "@rsi: 排查卡片问题", wantOK: true, wantKind: "mention", wantTgt: "rsi", wantTask: "排查卡片问题"},
		{name: "hyphenated preset", input: "@mr-reviewer 检查并发锁", wantOK: true, wantKind: "mention", wantTgt: "mr-reviewer", wantTask: "检查并发锁"},
		{name: "delegate without task", input: "/delegate @rsi", wantOK: true, wantKind: "delegate", wantTgt: "rsi", wantTask: ""},
		{name: "delegate with task", input: "/delegate @review 审查边界", wantOK: true, wantKind: "delegate", wantTgt: "review", wantTask: "审查边界"},
		{name: "escaped mention", input: `\@rsi 保持原样`, wantOK: false, wantEsc: true, wantClean: "@rsi 保持原样"},
		{name: "scoped npm pkg rejected", input: "@acme/axon-cli 如何安装", wantOK: false},
		{name: "mid-sentence rejected", input: "请帮我看看 @rsi 是什么", wantOK: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseInlinePresetDirective(tc.input)
			if ok != tc.wantOK {
				t.Fatalf("ParseInlinePresetDirective(%q) ok=%v, want %v (got=%+v)", tc.input, ok, tc.wantOK, got)
			}
			if got.Escaped != tc.wantEsc || got.CleanText != tc.wantClean {
				t.Fatalf("escape mismatch: got (%v,%q) want (%v,%q)", got.Escaped, got.CleanText, tc.wantEsc, tc.wantClean)
			}
			if ok && (got.Kind != tc.wantKind || got.Target != tc.wantTgt || got.Task != tc.wantTask) {
				t.Fatalf("got (%s,%q,%q) want (%s,%q,%q)", got.Kind, got.Target, got.Task, tc.wantKind, tc.wantTgt, tc.wantTask)
			}
		})
	}
}

func TestCompileDelegationContextCoalescesTurns(t *testing.T) {
	parent := Session{
		ID:           "sess_parent_1",
		Title:        "排查订单服务超时任务",
		RepoPath:     "/home/u/projects/order-service",
		ActiveWorker: WorkerBinding{AdapterName: "gemini", Model: "gemini-2.5-pro"},
	}
	events := []CanonicalEvent{
		{Seq: 1, Type: EventUserMessage, Payload: json.RawMessage(`{"text":"飞书卡片一直卡在处理中","attachments":[{"name":"shot.png","path":"/tmp/shot.png"}]}`)},
		{Seq: 2, Type: EventWorkerDelta, Payload: json.RawMessage(`{"delta":"我看到"}`)},
		{Seq: 3, Type: EventWorkerDelta, Payload: json.RawMessage(`{"delta":"飞书卡片确实没有收到终态 patch。"}`)},
		{Seq: 4, Type: EventSystemNotice, Payload: json.RawMessage(`{"message":"turn completed"}`)},
		{Seq: 5, Type: EventSystemNotice, Payload: json.RawMessage(`{"message":"patch card failed: timeout","outcome":"failed"}`)},
	}

	got := CompileDelegationContext(parent, events, "/tmp/sess_parent_1/events.jsonl", 8, 6000)
	for _, want := range []string{
		"sess_parent_1",
		"排查订单服务超时任务",
		"/tmp/sess_parent_1/events.jsonl",
		"飞书卡片一直卡在处理中",
		"/tmp/shot.png",
		"我看到飞书卡片确实没有收到终态 patch。",
		"patch card failed: timeout",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("CompileDelegationContext missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "turn completed") {
		t.Fatalf("expected routine turn completed notice to be filtered out:\n%s", got)
	}
}

func TestCompileForkContextCoalescesTurns(t *testing.T) {
	source := Session{
		ID:           "sess_src_1",
		Title:        "优化检索链路",
		ActiveWorker: WorkerBinding{AdapterName: "codex", Model: "gpt-5.4"},
	}
	forked := Session{
		ID:                  "sess_fork_1",
		Title:               "优化检索链路 (Fork)",
		ForkedFromSessionID: source.ID,
		ForkedAtSeq:         4,
		WorktreePath:        "/tmp/wt/sess_fork_1",
		Branch:              "axon/sess_fork_1",
	}
	events := []CanonicalEvent{
		{Seq: 1, Type: EventUserMessage, Payload: json.RawMessage(`{"text":"帮我分析检索延迟"}`)},
		{Seq: 2, Type: EventWorkerDelta, Payload: json.RawMessage(`{"delta":"瓶颈在"}`)},
		{Seq: 3, Type: EventWorkerDelta, Payload: json.RawMessage(`{"delta":"全表扫描，建议补索引。"}`)},
		{Seq: 4, Type: EventSystemNotice, Payload: json.RawMessage(`{"message":"turn completed"}`)},
	}

	got := CompileForkContext(source, forked, events, "/tmp/sess_fork_1/events.jsonl", 4, 24, 16000)
	for _, want := range []string{
		"sess_fork_1",
		"sess_src_1",
		"优化检索链路",
		"#4",
		"axon/sess_fork_1",
		"/tmp/sess_fork_1/events.jsonl",
		"帮我分析检索延迟",
		"瓶颈在全表扫描，建议补索引。",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("CompileForkContext missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "turn completed") {
		t.Fatalf("expected routine turn completed notice filtered out:\n%s", got)
	}
}

func TestPendingHandoffFileLifecycle(t *testing.T) {
	dir := t.TempDir()
	if _, ok := ReadPendingHandoffFile(dir); ok {
		t.Fatalf("expected no pending handoff initially")
	}
	if _, err := WritePendingHandoffFile(dir, "# Fork Context\nhello"); err != nil {
		t.Fatalf("WritePendingHandoffFile: %v", err)
	}
	got, ok := ReadPendingHandoffFile(dir)
	if !ok || !strings.Contains(got, "Fork Context") {
		t.Fatalf("unexpected pending handoff: ok=%v got=%q", ok, got)
	}
	ClearPendingHandoffFile(dir)
	if _, ok := ReadPendingHandoffFile(dir); ok {
		t.Fatalf("expected pending handoff cleared")
	}
}
