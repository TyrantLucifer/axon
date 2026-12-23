package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestNodeSessionSyncerIncrementalDelta(t *testing.T) {
	home := t.TempDir()
	codexDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "17")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessFile := filepath.Join(codexDir, "rollout-2026-12-17T10-00-00-test.jsonl")
	line1 := `{"type":"session_meta","payload":{"id":"test-1","cwd":"/tmp/demo"}}` + "\n"
	if err := os.WriteFile(sessFile, []byte(line1), 0o644); err != nil {
		t.Fatal(err)
	}

	var manifestCalls int32
	var uploadCalls int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/external-sessions/manifest":
			atomic.AddInt32(&manifestCalls, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{"files": map[string]int64{}})
		case "/api/v1/external-sessions/upload":
			atomic.AddInt32(&uploadCalls, 1)
			_, _ = io.Copy(io.Discard, r.Body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"uploaded": 1,
				"indexed":  1,
				"adopted":  []any{},
				"failed":   []string{},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	syncer := newNodeSessionSyncer(nodeSyncConfig{
		ServerURL:  srv.URL,
		SourceHost: "my-mac",
		HomeDir:    home,
		Agents:     "all",
		Interval:   30 * time.Second,
		Quiet:      true,
	})

	// Pass 1: initial sync uploads 1 file.
	st1, err := syncer.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("pass 1 err: %v", err)
	}
	if st1.Uploaded != 1 || st1.Unchanged != 0 {
		t.Fatalf("pass 1 unexpected stats: %+v", st1)
	}
	if atomic.LoadInt32(&uploadCalls) != 1 {
		t.Fatalf("expected 1 upload call after pass 1, got %d", uploadCalls)
	}

	// Pass 2: unchanged file triggers ZERO HTTP upload calls.
	st2, err := syncer.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("pass 2 err: %v", err)
	}
	if st2.Uploaded != 0 || st2.Unchanged != 1 {
		t.Fatalf("pass 2 unexpected stats: %+v", st2)
	}
	if atomic.LoadInt32(&uploadCalls) != 1 {
		t.Fatalf("expected 0 new upload calls on unchanged pass 2, got total %d", uploadCalls)
	}

	// Pass 3: appending a new turn to local session file triggers incremental delta upload.
	f, err := os.OpenFile(sessFile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"event_msg","payload":{"type":"user_message","message":"hello from mac"}}` + "\n")
	_ = f.Close()

	st3, err := syncer.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("pass 3 err: %v", err)
	}
	if st3.Uploaded != 1 {
		t.Fatalf("pass 3 expected 1 delta upload, got %+v", st3)
	}
	if atomic.LoadInt32(&uploadCalls) != 2 {
		t.Fatalf("expected 2 total upload calls after pass 3, got %d", uploadCalls)
	}
	if atomic.LoadInt32(&manifestCalls) != 1 {
		t.Fatalf("expected manifest fetched only once, got %d", manifestCalls)
	}
}

func TestStripDaemonFlags(t *testing.T) {
	got := stripDaemonFlags([]string{"-d", "-f", "--foreground", "--install", "--server", "http://x:7788", "--daemon=true", "--token", "axn_123"})
	want := []string{"--server", "http://x:7788", "--token", "axn_123"}
	if len(got) != len(want) {
		t.Fatalf("stripDaemonFlags got=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("stripDaemonFlags[%d] got=%q want=%q", i, got[i], want[i])
		}
	}
}

func TestScanLocalAgentSessionsPrunesSubagentsAndGeminiArtifacts(t *testing.T) {
	home := t.TempDir()

	// 1. Claude main session + subagent file (subagent must be ignored).
	claudeProj := filepath.Join(home, ".claude", "projects", "-tmp-demo")
	_ = os.MkdirAll(filepath.Join(claudeProj, "sess-1", "subagents"), 0o755)
	_ = os.WriteFile(filepath.Join(claudeProj, "sess-1.jsonl"), []byte(`{"role":"user","content":"hi"}`+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(claudeProj, "sess-1", "subagents", "agent-1.jsonl"), []byte(`{"role":"user","content":"sub"}`+"\n"), 0o644)

	// 2. Codex archived session should also be discovered.
	codexArch := filepath.Join(home, ".codex", "archived_sessions")
	_ = os.MkdirAll(codexArch, 0o755)
	_ = os.WriteFile(filepath.Join(codexArch, "rollout-2026-12-01T10-00-00-abcd.jsonl"), []byte(`{"type":"session_meta","payload":{"cwd":"/tmp"}}`+"\n"), 0o644)

	// 3. Gemini CLI chat session JSON.
	geminiChats := filepath.Join(home, ".gemini", "tmp", "proj-hash-1", "chats")
	_ = os.MkdirAll(geminiChats, 0o755)
	_ = os.WriteFile(filepath.Join(geminiChats, "session-2026-12-01-abc.json"), []byte(`{"sessionId":"gem-1","messages":[{"type":"user","content":"hello"}]}`+"\n"), 0o644)

	// 4. Agy brain with transcript_full.jsonl + scratch/node_modules decoy.
	agyConv := filepath.Join(home, ".gemini", "antigravity", "brain", "conv-uuid-1")
	_ = os.MkdirAll(filepath.Join(agyConv, ".system_generated", "logs"), 0o755)
	_ = os.MkdirAll(filepath.Join(agyConv, "scratch", "node_modules", "pkg"), 0o755)
	_ = os.WriteFile(filepath.Join(agyConv, ".system_generated", "logs", "transcript_full.jsonl"), []byte(`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"hello"}`+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(agyConv, ".system_generated", "logs", "transcript.jsonl"), []byte(`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"compact"}`+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(agyConv, "scratch", "node_modules", "pkg", "transcript_full.jsonl"), []byte(`decoy`), 0o644)

	// 5. Zero-byte file must not be counted.
	_ = os.WriteFile(filepath.Join(claudeProj, "empty.jsonl"), nil, 0o644)

	files := scanLocalAgentSessions(home, parseAgentFilter("all"), time.Time{})
	if len(files) != 4 {
		t.Fatalf("expected 4 scanned files (claude main + codex archived + gemini chat + agy full), got %d: %+v", len(files), files)
	}
	found := map[string]bool{}
	for _, f := range files {
		found[f.Adapter+"/"+f.CanonName] = true
	}
	for _, want := range []string{
		"claude/sess-1.jsonl",
		"codex/rollout-2026-12-01T10-00-00-abcd.jsonl",
		"gemini/proj-hash-1__session-2026-12-01-abc.json",
		"agy/conv-uuid-1__transcript_full.jsonl",
	} {
		if !found[want] {
			t.Fatalf("missing expected scanned session %q in %v", want, found)
		}
	}
}

func TestNodeSessionSyncerSendsFileMtimesAndHandlesPartialFailure(t *testing.T) {
	home := t.TempDir()
	codexDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "17")
	_ = os.MkdirAll(codexDir, 0o755)

	oldTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	f1 := filepath.Join(codexDir, "rollout-2026-06-01T12-00-00-ok1.jsonl")
	f2 := filepath.Join(codexDir, "rollout-2026-06-01T12-00-00-bad2.jsonl")
	_ = os.WriteFile(f1, []byte(`{"type":"session_meta","payload":{"id":"ok1"}}`+"\n"), 0o644)
	_ = os.WriteFile(f2, []byte(`{"type":"session_meta","payload":{"id":"bad2"}}`+"\n"), 0o644)
	_ = os.Chtimes(f1, oldTime, oldTime)
	_ = os.Chtimes(f2, oldTime, oldTime)

	var gotMtimes map[string]int64
	var uploadCount int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/external-sessions/manifest":
			_ = json.NewEncoder(w).Encode(map[string]any{"files": map[string]int64{}})
		case "/api/v1/external-sessions/upload":
			n := atomic.AddInt32(&uploadCount, 1)
			if err := r.ParseMultipartForm(4 << 20); err == nil {
				if raw := r.FormValue("file_mtimes"); raw != "" {
					_ = json.Unmarshal([]byte(raw), &gotMtimes)
				}
			}
			if n == 1 {
				// Partial failure: bad2 fails, ok1 succeeds.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"uploaded": 1,
					"indexed":  1,
					"adopted":  []any{},
					"failed":   []string{"rollout-2026-06-01T12-00-00-bad2.jsonl: write failed"},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"uploaded": 1,
				"indexed":  1,
				"adopted":  []any{},
				"failed":   []string{},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	syncer := newNodeSessionSyncer(nodeSyncConfig{
		ServerURL:  srv.URL,
		SourceHost: "my-mac",
		HomeDir:    home,
		Agents:     "codex",
		Interval:   30 * time.Second,
		Quiet:      true,
	})

	st1, err := syncer.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("pass 1 unexpected fatal error: %v", err)
	}
	if st1.Uploaded != 1 || st1.Failed != 1 {
		t.Fatalf("pass 1 expected uploaded=1 failed=1, got %+v", st1)
	}
	if gotMtimes["rollout-2026-06-01T12-00-00-ok1.jsonl"] != oldTime.Unix() {
		t.Fatalf("expected file_mtimes to include original mtime %d, got %v", oldTime.Unix(), gotMtimes)
	}

	// Pass 2: ok1 must be skipped as unchanged, only bad2 retried!
	st2, err := syncer.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("pass 2 err: %v", err)
	}
	if st2.Unchanged != 1 || st2.Uploaded != 1 || st2.Failed != 0 {
		t.Fatalf("pass 2 expected unchanged=1 uploaded=1 failed=0, got %+v", st2)
	}
}

func TestNodeSessionSyncerForceReuploadsAllFiles(t *testing.T) {
	home := t.TempDir()
	codexDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "20")
	_ = os.MkdirAll(codexDir, 0o755)

	f1 := filepath.Join(codexDir, "rollout-2026-12-20T10-00-00-f1.jsonl")
	f2 := filepath.Join(codexDir, "rollout-2026-12-20T11-00-00-f2.jsonl")
	_ = os.WriteFile(f1, []byte(`{"type":"session_meta","payload":{"id":"f1"}}`+"\n"), 0o644)
	_ = os.WriteFile(f2, []byte(`{"type":"session_meta","payload":{"id":"f2"}}`+"\n"), 0o644)

	var uploadedFiles int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/external-sessions/manifest":
			_ = json.NewEncoder(w).Encode(map[string]any{"files": map[string]int64{}})
		case "/api/v1/external-sessions/upload":
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			n := len(r.MultipartForm.File["files"])
			atomic.AddInt32(&uploadedFiles, int32(n))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"uploaded": n,
				"indexed":  n,
				"adopted":  []any{},
				"failed":   []string{},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	syncer := newNodeSessionSyncer(nodeSyncConfig{
		ServerURL:  srv.URL,
		SourceHost: "force-mac",
		HomeDir:    home,
		Agents:     "codex",
		AutoAdopt:  true,
		Quiet:      true,
	})

	// Pass 1: incremental uploads 2 files.
	st1, err := syncer.SyncOnce(context.Background())
	if err != nil || st1.Uploaded != 2 {
		t.Fatalf("pass 1 expected uploaded=2, got %+v err=%v", st1, err)
	}
	// Pass 2: incremental skips both files.
	st2, err := syncer.SyncOnce(context.Background())
	if err != nil || st2.Uploaded != 0 || st2.Unchanged != 2 {
		t.Fatalf("pass 2 expected unchanged=2 uploaded=0, got %+v err=%v", st2, err)
	}
	// Pass 3: force=true ignores lastSynced and re-uploads BOTH files.
	st3, err := syncer.SyncOnceWithOptions(context.Background(), true)
	if err != nil || st3.Uploaded != 2 || st3.Unchanged != 0 {
		t.Fatalf("pass 3 (force) expected uploaded=2 unchanged=0, got %+v err=%v", st3, err)
	}
	if atomic.LoadInt32(&uploadedFiles) != 4 {
		t.Fatalf("expected 4 total uploaded files across pass 1 + pass 3, got %d", uploadedFiles)
	}
}

func TestNodeSessionSyncerExplicitAutoAdoptFalseSent(t *testing.T) {
	home := t.TempDir()
	codexDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "20")
	_ = os.MkdirAll(codexDir, 0o755)
	_ = os.WriteFile(filepath.Join(codexDir, "rollout-2026-12-20T10-00-00-optout.jsonl"), []byte(`{"type":"session_meta","payload":{"id":"optout"}}`+"\n"), 0o644)

	var gotAutoAdopt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/external-sessions/manifest":
			_ = json.NewEncoder(w).Encode(map[string]any{"files": map[string]int64{}})
		case "/api/v1/external-sessions/upload":
			_ = r.ParseMultipartForm(4 << 20)
			gotAutoAdopt = r.FormValue("auto_adopt")
			_ = json.NewEncoder(w).Encode(map[string]any{"uploaded": 1, "indexed": 1})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	syncer := newNodeSessionSyncer(nodeSyncConfig{
		ServerURL:     srv.URL,
		SourceHost:    "optout-mac",
		HomeDir:       home,
		Agents:        "codex",
		AutoAdoptMode: "false",
		Quiet:         true,
	})
	if _, err := syncer.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	if gotAutoAdopt != "false" {
		t.Fatalf("expected explicit auto_adopt=false form field, got %q", gotAutoAdopt)
	}
}
