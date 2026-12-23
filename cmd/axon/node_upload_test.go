package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScanLocalAgentSessionsAndCanonicalNames(t *testing.T) {
	home := t.TempDir()

	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	write(".codex/sessions/2026/12/12/rollout-2026-12-12-abc.jsonl", `{"type":"event_msg"}`+"\n")
	write(".gemini/tmp/proj-hash-1/chats/session-2026-12-12-gem.json", `{"sessionId":"gem-1","messages":[{"type":"user","content":"hi"}]}`+"\n")
	write(".gemini/antigravity/brain/conv-uuid-1/.system_generated/logs/transcript.jsonl", `{"type":"USER_INPUT"}`+"\n")
	write(".gemini/antigravity/brain/conv-uuid-1/.system_generated/logs/transcript_full.jsonl", `{"ignore":true}`+"\n")
	write(".dsh/sessions/sess-42/session.v4.jsonl.zstd", "zstd-bytes")
	write(".pi/agent/sessions/proj/pi-1.jsonl", `{"type":"message"}`+"\n")
	write(".claude/projects/myproj/cl-1.jsonl", `{"type":"user"}`+"\n")

	found := scanLocalAgentSessions(home, parseAgentFilter("all"), time.Time{})
	if len(found) != 6 {
		t.Fatalf("expected 6 session files, got %d: %+v", len(found), found)
	}

	got := map[string]string{}
	for _, f := range found {
		got[f.Adapter] = f.CanonName
	}
	if got["codex"] != "rollout-2026-12-12-abc.jsonl" {
		t.Fatalf("unexpected codex canon name: %q", got["codex"])
	}
	if got["gemini"] != "proj-hash-1__session-2026-12-12-gem.json" {
		t.Fatalf("unexpected gemini canon name: %q", got["gemini"])
	}
	if got["agy"] != "conv-uuid-1__transcript_full.jsonl" {
		t.Fatalf("unexpected agy canon name: %q", got["agy"])
	}
	if got["deepseek"] != "sess-42__session.v4.jsonl.zstd" {
		t.Fatalf("unexpected deepseek canon name: %q", got["deepseek"])
	}
	if got["pi"] != "pi-1.jsonl" {
		t.Fatalf("unexpected pi canon name: %q", got["pi"])
	}
	if got["claude"] != "cl-1.jsonl" {
		t.Fatalf("unexpected claude canon name: %q", got["claude"])
	}

	onlyGemini := scanLocalAgentSessions(home, parseAgentFilter("gemini-cli"), time.Time{})
	if len(onlyGemini) != 1 || onlyGemini[0].Adapter != "gemini" {
		t.Fatalf("expected agent filter alias 'gemini-cli' -> gemini, got %+v", onlyGemini)
	}
	onlyDSH := scanLocalAgentSessions(home, parseAgentFilter("dsh"), time.Time{})
	if len(onlyDSH) != 1 || onlyDSH[0].Adapter != "deepseek" {
		t.Fatalf("expected agent filter alias 'dsh' -> deepseek, got %+v", onlyDSH)
	}
	onlyAgy := scanLocalAgentSessions(home, parseAgentFilter("antigravity"), time.Time{})
	if len(onlyAgy) != 1 || onlyAgy[0].Adapter != "agy" {
		t.Fatalf("expected agent filter alias 'antigravity' -> agy, got %+v", onlyAgy)
	}
}

func TestBuildUploadBatches(t *testing.T) {
	files := []localSessionFile{
		{Adapter: "codex", Size: 60},
		{Adapter: "codex", Size: 60},
		{Adapter: "codex", Size: 30},
		{Adapter: "gemini", Size: 10},
	}
	batches := buildUploadBatches(files, 10, 100)
	if len(batches) != 3 {
		t.Fatalf("expected 3 batches (size split + adapter split), got %d", len(batches))
	}
	if len(batches[0]) != 1 || len(batches[1]) != 2 || len(batches[2]) != 1 {
		t.Fatalf("unexpected batch sizes: %d, %d, %d", len(batches[0]), len(batches[1]), len(batches[2]))
	}
}
