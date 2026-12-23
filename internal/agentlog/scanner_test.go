package agentlog

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScanLocalSessionsCoversAllAgentsAndFilters(t *testing.T) {
	home := t.TempDir()

	write := func(rel, content string) string {
		t.Helper()
		full := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return full
	}

	// Codex active + archived
	write(".codex/sessions/2026/12/12/rollout-2026-12-12-active.jsonl", `{"type":"event_msg"}`+"\n")
	write(".codex/archived_sessions/rollout-2026-12-01-archived.jsonl.zst", "zst-bytes")

	// Claude main + subagent (must be skipped) + zero-byte (must be skipped)
	write(".claude/projects/myproj/cl-1.jsonl", `{"type":"user"}`+"\n")
	write(".claude/projects/myproj/sess-1/subagents/sub-1.jsonl", `{"type":"user"}`+"\n")
	write(".claude/projects/myproj/empty.jsonl", "")

	// Pi
	write(".pi/agent/sessions/proj/pi-1.jsonl", `{"type":"message"}`+"\n")

	// Gemini CLI chats
	write(".gemini/tmp/proj-hash-1/chats/session-2026-12-12T10-00-gem1.json", `{"sessionId":"gem1","messages":[]}`+"\n")
	write(".gemini/tmp/proj-hash-1/other.json", `{"ignore":true}`)

	// Antigravity (agy) brain transcript
	write(".gemini/antigravity/brain/conv-uuid-1/.system_generated/logs/transcript_full.jsonl", `{"type":"USER_INPUT"}`+"\n")
	write(".gemini/antigravity/brain/conv-uuid-1/.system_generated/logs/transcript.jsonl", `{"type":"USER_INPUT"}`+"\n")
	write(".gemini/antigravity/brain/conv-uuid-1/scratch/node_modules/pkg/transcript_full.jsonl", `decoy`)

	// DeepSeek Harness (dsh)
	write(".dsh/sessions/sess-42/session.v4.jsonl.zstd", "zstd-bytes")

	files := ScanLocalSessions(home, nil, time.Time{})
	if len(files) != 7 {
		t.Fatalf("expected 7 session files, got %d: %+v", len(files), files)
	}

	got := map[string]SessionFile{}
	for _, f := range files {
		got[f.Adapter+"/"+f.CanonName] = f
	}
	wantKeys := []string{
		"codex/rollout-2026-12-12-active.jsonl",
		"codex/rollout-2026-12-01-archived.jsonl.zst",
		"claude/cl-1.jsonl",
		"pi/pi-1.jsonl",
		"gemini/proj-hash-1__session-2026-12-12T10-00-gem1.json",
		"agy/conv-uuid-1__transcript_full.jsonl",
		"deepseek/sess-42__session.v4.jsonl.zstd",
	}
	for _, k := range wantKeys {
		if _, ok := got[k]; !ok {
			t.Fatalf("missing expected key %q in %v", k, got)
		}
	}

	// Alias filter checks
	onlyGemini := ScanLocalSessions(home, ParseAgentFilter("gemini-cli"), time.Time{})
	if len(onlyGemini) != 1 || onlyGemini[0].Adapter != "gemini" {
		t.Fatalf("expected gemini-cli alias -> gemini, got %+v", onlyGemini)
	}
	onlyClaude := ScanLocalSessions(home, ParseAgentFilter("claude-code"), time.Time{})
	if len(onlyClaude) != 1 || onlyClaude[0].Adapter != "claude" {
		t.Fatalf("expected claude-code alias -> claude, got %+v", onlyClaude)
	}
	onlyAgy := ScanLocalSessions(home, ParseAgentFilter("antigravity"), time.Time{})
	if len(onlyAgy) != 1 || onlyAgy[0].Adapter != "agy" {
		t.Fatalf("expected antigravity alias -> agy, got %+v", onlyAgy)
	}
	onlyDSH := ScanLocalSessions(home, ParseAgentFilter("dsh"), time.Time{})
	if len(onlyDSH) != 1 || onlyDSH[0].Adapter != "deepseek" {
		t.Fatalf("expected dsh alias -> deepseek, got %+v", onlyDSH)
	}
}

func TestScanLocalSessionsSymlinksCutoffAndDedup(t *testing.T) {
	home := t.TempDir()
	ext := t.TempDir()

	// Real target outside home linked into ~/.codex/sessions
	realSessions := filepath.Join(ext, "real_codex_sessions")
	if err := os.MkdirAll(realSessions, 0o755); err != nil {
		t.Fatal(err)
	}
	realFile := filepath.Join(realSessions, "rollout-dup.jsonl")
	oldTime := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	newTime := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	if err := os.WriteFile(realFile, []byte("older-smaller\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(realFile, oldTime, oldTime)

	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realSessions, filepath.Join(home, ".codex", "sessions")); err != nil {
		t.Fatal(err)
	}

	// Duplicate canon name in archived_sessions with newer mtime should win dedup
	archDir := filepath.Join(home, ".codex", "archived_sessions")
	if err := os.MkdirAll(archDir, 0o755); err != nil {
		t.Fatal(err)
	}
	archFile := filepath.Join(archDir, "rollout-dup.jsonl")
	newerContent := "newer-larger-content\n"
	if err := os.WriteFile(archFile, []byte(newerContent), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(archFile, newTime, newTime)

	// Older file excluded by cutoff
	oldOnly := filepath.Join(archDir, "rollout-old.jsonl")
	if err := os.WriteFile(oldOnly, []byte("old-file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(oldOnly, oldTime, oldTime)

	cutoff := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	files := ScanLocalSessions(home, ParseAgentFilter("codex"), cutoff)
	if len(files) != 1 {
		t.Fatalf("expected 1 deduped post-cutoff file, got %d: %+v", len(files), files)
	}
	if files[0].CanonName != "rollout-dup.jsonl" || files[0].Size != int64(len(newerContent)) {
		t.Fatalf("expected newer duplicate to win, got %+v", files[0])
	}
}

func TestCanonicalUploadNameAndSanitizeSegment(t *testing.T) {
	if got := SanitizeSegment(" My MacBook! ", "fallback"); got != "mymacbook" {
		t.Fatalf("SanitizeSegment got %q", got)
	}
	if got := SanitizeSegment("!!!", "fallback"); got != "fallback" {
		t.Fatalf("SanitizeSegment fallback got %q", got)
	}
	if got := CanonicalUploadName(`proj-Hash_1\chats\session-2026-12-17.json`); got != "proj-hash_1__session-2026-12-17.json" {
		t.Fatalf("CanonicalUploadName windows path got %q", got)
	}
	if got := CanonicalUploadName("2026/12/17/rollout-abc.jsonl"); got != "rollout-abc.jsonl" {
		t.Fatalf("CanonicalUploadName codex got %q", got)
	}
}

func TestScanLocalSessionsRejectsEscapingSymlinks(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()

	secretFile := filepath.Join(outside, "secret.jsonl")
	if err := os.WriteFile(secretFile, []byte(`{"secret":"top"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Valid file inside ~/.codex/archived_sessions
	codexArch := filepath.Join(home, ".codex", "archived_sessions")
	codexSess := filepath.Join(home, ".codex", "sessions")
	if err := os.MkdirAll(codexArch, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(codexSess, 0o755); err != nil {
		t.Fatal(err)
	}
	validFile := filepath.Join(codexArch, "valid.jsonl")
	if err := os.WriteFile(validFile, []byte(`{"ok":true}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Escaping symlink inside ~/.codex/sessions -> outside/secret.jsonl (MUST be skipped)
	if err := os.Symlink(secretFile, filepath.Join(codexSess, "escape-codex.jsonl")); err != nil {
		t.Fatal(err)
	}
	// Internal symlink inside ~/.codex/sessions -> ~/.codex/archived_sessions/valid.jsonl (allowed)
	if err := os.Symlink(validFile, filepath.Join(codexSess, "internal-link.jsonl")); err != nil {
		t.Fatal(err)
	}

	// Escaping symlink inside ~/.gemini/tmp/*/chats (MUST be skipped)
	gemChats := filepath.Join(home, ".gemini", "tmp", "proj-escape", "chats")
	if err := os.MkdirAll(gemChats, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretFile, filepath.Join(gemChats, "session-escape.json")); err != nil {
		t.Fatal(err)
	}

	files := ScanLocalSessions(home, nil, time.Time{})
	for _, f := range files {
		if f.CanonName == "escape-codex.jsonl" || f.CanonName == "proj-escape__session-escape.json" {
			t.Fatalf("escaping symlink was not skipped: %+v", f)
		}
	}
	if len(files) != 2 {
		t.Fatalf("expected only valid.jsonl and internal-link.jsonl, got %d: %+v", len(files), files)
	}
}
