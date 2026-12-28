package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func makeAgyBrainTranscriptPath(root, cid string) string {
	return filepath.Join(root, cid, ".system_generated", "logs", "transcript.jsonl")
}

func appendFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestAgyTailerIncrementalOffsetPartialLinesDelayedCreationAndRotation(t *testing.T) {
	brainRoot := filepath.Join(t.TempDir(), "brain")
	if err := os.MkdirAll(brainRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	cid := "8bf7f5bd-bc0d-4e54-99be-fbd2c7819208"
	tPath := makeAgyBrainTranscriptPath(brainRoot, cid)

	ft := newIncrementalFileTailer(tPath, []string{brainRoot})

	// 1. Delayed file creation: file doesn't exist yet -> zero error, zero lines.
	lines, reset, err := ft.ReadNewLines()
	if err != nil || reset || len(lines) != 0 {
		t.Fatalf("expected clean no-op before file exists; got lines=%d reset=%v err=%v", len(lines), reset, err)
	}

	// 2. Write first complete line + half of second JSON line (no trailing newline).
	line1 := `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"read_file","args":{"Path":"\"/repo/a.go\""}}]}`
	line2Part1 := `{"step_index":2,"type":"GENERIC","status":"DONE",`
	line2Part2 := `"content":"Created At: 2026-12-20T14:22:06+08:00\nCompleted At: 2026-12-20T14:22:08+08:00\npackage main"}`
	appendFile(t, tPath, line1+"\n"+line2Part1)

	lines, reset, err = ft.ReadNewLines()
	if err != nil || reset {
		t.Fatalf("first read failed: reset=%v err=%v", reset, err)
	}
	if len(lines) != 1 || string(lines[0]) != line1 {
		t.Fatalf("expected exactly line1 while line2 is partial; got %d lines: %q", len(lines), lines)
	}
	offsetAfterPart1 := ft.offset
	if offsetAfterPart1 != int64(len(line1)+1+len(line2Part1)) {
		t.Fatalf("unexpected byte offset after partial read: got %d", offsetAfterPart1)
	}

	// 3. Re-poll with no new bytes -> returns 0 lines without re-reading earlier bytes.
	lines, reset, err = ft.ReadNewLines()
	if err != nil || reset || len(lines) != 0 || ft.offset != offsetAfterPart1 {
		t.Fatalf("expected 0 new lines on idle poll; got lines=%d reset=%v err=%v offset=%d", len(lines), reset, err, ft.offset)
	}

	// 4. Append second half of line2 + newline -> emits complete line2 only.
	appendFile(t, tPath, line2Part2+"\n")
	lines, reset, err = ft.ReadNewLines()
	if err != nil || reset {
		t.Fatalf("second read failed: reset=%v err=%v", reset, err)
	}
	if len(lines) != 1 || string(lines[0]) != line2Part1+line2Part2 {
		t.Fatalf("expected assembled line2; got %d lines: %q", len(lines), lines)
	}

	// 5. File truncation (size < offset) resets offset cleanly and reads from byte 0.
	shortLine := `{"step_index":1,"type":"GENERIC","status":"DONE","content":"truncated-reset"}`
	if err := os.WriteFile(tPath, []byte(shortLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lines, reset, err = ft.ReadNewLines()
	if err != nil || !reset || len(lines) != 1 || string(lines[0]) != shortLine {
		t.Fatalf("expected reset=true on truncation; got reset=%v lines=%q err=%v", reset, lines, err)
	}

	// 6. Atomic replacement (new inode, even with larger size) resets offset cleanly.
	tmpNew := filepath.Join(filepath.Dir(tPath), "transcript.jsonl.new")
	replacedLine := `{"step_index":1,"type":"GENERIC","status":"DONE","content":"atomic-inode-replacement-with-longer-content"}`
	if err := os.WriteFile(tmpNew, []byte(replacedLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpNew, tPath); err != nil {
		t.Fatal(err)
	}
	lines, reset, err = ft.ReadNewLines()
	if err != nil || !reset || len(lines) != 1 || string(lines[0]) != replacedLine {
		t.Fatalf("expected reset=true on inode replacement; got reset=%v lines=%q err=%v", reset, lines, err)
	}
}

func TestAgyTailerPathSecurityRejectsTraversalAndSymlinkEscapes(t *testing.T) {
	base := t.TempDir()
	brainRoot := filepath.Join(base, "brain")
	outsideDir := filepath.Join(base, "outside")
	if err := os.MkdirAll(brainRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(outsideDir, "secret.jsonl")
	if err := os.WriteFile(secretFile, []byte(`{"secret":"top"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Direct path traversal attempts
	traversalCases := []string{
		"../../etc/passwd",
		filepath.Join(brainRoot, "..", "..", "etc", "passwd"),
		filepath.Join(brainRoot, "valid-id", ".system_generated", "logs", "..", "..", "..", "outside", "secret.jsonl"),
		"file://" + brainRoot + "/../outside/secret.jsonl",
		"http://127.0.0.1/brain/abc/.system_generated/logs/transcript.jsonl",
		filepath.Join(brainRoot, "valid-id", "other.jsonl"),
		filepath.Join(brainRoot, "valid-id", ".system_generated", "logs", "transcript_full.jsonl"),
	}
	for _, bad := range traversalCases {
		if got, _, err := validateAgyTranscriptPath(bad, []string{brainRoot}); err == nil {
			t.Fatalf("expected rejection for %q, but accepted as %q", bad, got)
		}
	}

	// 2. Symlink at transcript.jsonl pointing outside brain root
	symFileCID := "sym-file-escape-1"
	symFilePath := makeAgyBrainTranscriptPath(brainRoot, symFileCID)
	if err := os.MkdirAll(filepath.Dir(symFilePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretFile, symFilePath); err != nil {
		t.Fatal(err)
	}
	if got, _, err := validateAgyTranscriptPath(symFilePath, []string{brainRoot}); err == nil {
		t.Fatalf("expected symlink file escape rejection, got %q", got)
	}

	// 3. Symlink at conversation directory pointing outside brain root
	symDirCID := "sym-dir-escape-2"
	outsideLogs := filepath.Join(outsideDir, ".system_generated", "logs")
	if err := os.MkdirAll(outsideLogs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideLogs, "transcript.jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(brainRoot, symDirCID)); err != nil {
		t.Fatal(err)
	}
	if got, _, err := validateAgyTranscriptPath(makeAgyBrainTranscriptPath(brainRoot, symDirCID), []string{brainRoot}); err == nil {
		t.Fatalf("expected symlink dir escape rejection, got %q", got)
	}

	// 4. Dangling symlink at transcript.jsonl pointing outside brain root
	danglingCID := "sym-dangling-3"
	danglingPath := makeAgyBrainTranscriptPath(brainRoot, danglingCID)
	if err := os.MkdirAll(filepath.Dir(danglingPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "not-yet-created.jsonl"), danglingPath); err != nil {
		t.Fatal(err)
	}
	if got, _, err := validateAgyTranscriptPath(danglingPath, []string{brainRoot}); err == nil {
		t.Fatalf("expected dangling symlink rejection, got %q", got)
	}

	// 5. Valid paths (both existing and not-yet-created, and file:// URI) are accepted!
	validCID := "11112222-3333-4444-5555-666677778888"
	validPath := makeAgyBrainTranscriptPath(brainRoot, validCID)
	if _, parsedID, err := validateAgyTranscriptPath(validPath, []string{brainRoot}); err != nil || parsedID != validCID {
		t.Fatalf("expected delayed valid path to be accepted; parsedID=%q err=%v", parsedID, err)
	}
	if _, parsedID, err := validateAgyTranscriptPath("file://"+validPath, []string{brainRoot}); err != nil || parsedID != validCID {
		t.Fatalf("expected valid file:// URI to be accepted; parsedID=%q err=%v", parsedID, err)
	}
}

func TestAgyTailerStripsThinkingParsesStepsAndSurvivesParentTurnEnd(t *testing.T) {
	brainRoot := filepath.Join(t.TempDir(), "brain")
	if err := os.MkdirAll(brainRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	parentCID := "9789b27d-0acc-4187-9f36-8c21f0a8e102"
	childCID := "43de6179-a2d7-4541-af2b-aab463d464e1"
	parentPath := makeAgyBrainTranscriptPath(brainRoot, parentCID)
	childPath := makeAgyBrainTranscriptPath(brainRoot, childCID)

	var (
		mu     sync.Mutex
		events []core.CanonicalEvent
	)
	tailer := newAgySubagentTailer("sess_parent_agy", func(ev core.CanonicalEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}, agyTailerConfig{
		AllowedRoots:     []string{brainRoot},
		PollInterval:     15 * time.Millisecond,
		ObservationTTL:   5 * time.Second,
		ThrottleInterval: 10 * time.Millisecond,
	})
	defer tailer.Close()

	// Parent invokes subagent at step 3 -> GENERIC result at step 4.
	appendFile(t, parentPath, strings.Join([]string{
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Phase4 Builder\"","Prompt":"\"Implement DSH and Agy tailer\"","Model":"\"gemini-2.5-pro\""}}]}`,
		`{"step_index":4,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-20T14:21:43+08:00\nCompleted At: 2026-12-20T14:21:45+08:00\nCreated the following subagent:\n{\n  \"conversationId\": \"` + childCID + `\",\n  \"logAbsoluteUri\": \"file://` + childPath + `\"\n}"}`,
	}, "\n")+"\n")

	tailer.NotifySubagentSpawn(parentCID, "step_4")

	// Simulate parent turn ending BEFORE the child transcript is even created;
	// tailer stays alive and picks up delayed child events!
	time.Sleep(50 * time.Millisecond)

	// Child step 1: PLANNER_RESPONSE with sensitive `thinking` + tool_call run_command.
	appendFile(t, childPath, `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-2.5-pro","thinking":"SUPER_SECRET_INTERNAL_THINKING_DO_NOT_LEAK","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"go test ./...\"","toolSummary":"\"Run unit tests\""}}]}`+"\n")
	// Child step 2: GENERIC RUNNING (background task) + intermediate PLANNER_RESPONSE waiting (must NOT prematurely complete!).
	appendFile(t, childPath, `{"step_index":2,"type":"GENERIC","status":"RUNNING","content":"Created At: 2026-12-20T14:22:00+08:00\nTool is running as a background task"}`+"\n")
	appendFile(t, childPath, `{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","thinking":"ANOTHER_SECRET_THOUGHT","content":"Waiting for background tests."}`+"\n")

	// Wait for events to be polled and verify child is STILL running (not completed yet).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(events)
		mu.Unlock()
		if n >= 4 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	mu.Lock()
	for _, ev := range events {
		if strings.Contains(string(ev.Payload), "SUPER_SECRET_INTERNAL_THINKING") || strings.Contains(string(ev.Payload), "ANOTHER_SECRET_THOUGHT") {
			mu.Unlock()
			t.Fatalf("raw thinking text leaked into emitted event: %s", string(ev.Payload))
		}
		if ev.Type == core.EventSubagentLifecycle {
			var lp core.SubagentLifecyclePayload
			_ = json.Unmarshal(ev.Payload, &lp)
			if lp.Status == "completed" {
				mu.Unlock()
				t.Fatalf("child prematurely marked completed while background step was RUNNING: %+v", lp)
			}
		}
	}
	mu.Unlock()

	// Now background task finishes (SYSTEM_MESSAGE), child emits completed tool result + final PLANNER_RESPONSE.
	appendFile(t, childPath, strings.Join([]string{
		`{"step_index":4,"type":"SYSTEM_MESSAGE","status":"DONE","content":"Background task finished"}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","exit_code":0,"content":"Created At: 2026-12-20T14:22:00+08:00\nCompleted At: 2026-12-20T14:22:05+08:00\nPASS ok"}`,
		`{"step_index":5,"type":"PLANNER_RESPONSE","status":"DONE","thinking":"FINAL_SECRET_THOUGHT","content":"All Phase 4 tests pass."}`,
	}, "\n")+"\n")

	var finalSnap core.SubagentLifecyclePayload
	var sawToolResult bool
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		for _, ev := range events {
			if strings.Contains(string(ev.Payload), "SECRET") {
				mu.Unlock()
				t.Fatalf("raw thinking leaked into payload: %s", string(ev.Payload))
			}
			if ev.Type == core.EventSubagentLifecycle {
				var lp core.SubagentLifecyclePayload
				if json.Unmarshal(ev.Payload, &lp) == nil && lp.NativeID == childCID {
					finalSnap = lp
				}
			}
			if ev.Type == core.EventSubagentEvent {
				var ip core.SubagentInnerEventPayload
				if json.Unmarshal(ev.Payload, &ip) == nil && ip.InnerType == core.EventWorkerToolResult {
					var td ToolEventData
					if json.Unmarshal(ip.Payload, &td) == nil && td.Status == "success" && td.ExitCode != nil && *td.ExitCode == 0 && td.DurationMs == 5000 && strings.Contains(td.Output, "PASS ok") {
						sawToolResult = true
					}
				}
			}
		}
		mu.Unlock()
		if finalSnap.Status == "completed" && sawToolResult {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	if finalSnap.Status != "completed" {
		t.Fatalf("expected child status=completed, got %+v", finalSnap)
	}
	if finalSnap.ParentCallID != "step_4" || finalSnap.Title != "Phase4 Builder" || finalSnap.Engine != "agy" || finalSnap.Kind != core.SubagentKindNative || !finalSnap.ReadOnly {
		t.Fatalf("unexpected child lifecycle metadata: %+v", finalSnap)
	}
	if !strings.Contains(finalSnap.Summary, "All Phase 4 tests pass.") {
		t.Fatalf("unexpected child summary: %q", finalSnap.Summary)
	}
	if !sawToolResult {
		t.Fatalf("expected parsed GENERIC tool result with exit_code=0, duration_ms=5000, and cleaned output")
	}
}

func TestAgyTailerObservationTTLMarksUnknownNotCompleted(t *testing.T) {
	brainRoot := filepath.Join(t.TempDir(), "brain")
	if err := os.MkdirAll(brainRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	childCID := "aaaa1111-2222-3333-4444-555566667777"
	childPath := makeAgyBrainTranscriptPath(brainRoot, childCID)

	var (
		mu         sync.Mutex
		lastStatus string
	)
	tailer := newAgySubagentTailer("sess_ttl", func(ev core.CanonicalEvent) {
		if ev.Type != core.EventSubagentLifecycle {
			return
		}
		var lp core.SubagentLifecyclePayload
		if json.Unmarshal(ev.Payload, &lp) == nil && lp.NativeID == childCID {
			mu.Lock()
			lastStatus = lp.Status
			mu.Unlock()
		}
	}, agyTailerConfig{
		AllowedRoots:   []string{brainRoot},
		PollInterval:   15 * time.Millisecond,
		ObservationTTL: 80 * time.Millisecond,
	})
	defer tailer.Close()

	if err := tailer.WatchChildTranscript(childCID, childPath, "", "", "SlowChild", "wait", "", 1); err != nil {
		t.Fatalf("WatchChildTranscript: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		st := lastStatus
		mu.Unlock()
		if st == "unknown" {
			return
		}
		if st == "completed" {
			t.Fatalf("TTL expiration must NEVER fabricate status=completed")
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("timed out waiting for TTL unknown status; lastStatus=%q", lastStatus)
}

func TestAgyTailerAutoRetireStopsDuplicateEmission(t *testing.T) {
	brainRoot := filepath.Join(t.TempDir(), "brain")
	if err := os.MkdirAll(brainRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	childA := "child-retire-a"
	childB := "child-retire-b"
	pathA := makeAgyBrainTranscriptPath(brainRoot, childA)
	pathB := makeAgyBrainTranscriptPath(brainRoot, childB)

	var (
		mu      sync.Mutex
		countsA int
		countsB int
	)
	tailer := newAgySubagentTailer("sess_retire", func(ev core.CanonicalEvent) {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(string(ev.Payload), childA) {
			countsA++
		}
		if strings.Contains(string(ev.Payload), childB) {
			countsB++
		}
	}, agyTailerConfig{
		AllowedRoots:   []string{brainRoot},
		PollInterval:   15 * time.Millisecond,
		ObservationTTL: 5 * time.Second,
	})
	defer tailer.Close()

	if err := tailer.WatchChildTranscript(childA, pathA, "", "", "ChildA", "", "", 1); err != nil {
		t.Fatal(err)
	}
	if err := tailer.WatchChildTranscript(childB, pathB, "", "", "ChildB", "", "", 1); err != nil {
		t.Fatal(err)
	}

	// Retire childA individually (native ACP subagent_update took over for childA).
	tailer.RetireNative(childA)
	mu.Lock()
	baseA := countsA
	mu.Unlock()

	appendFile(t, pathA, `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","content":"should not emit"}`+"\n")
	appendFile(t, pathB, `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"read_file","args":{"Path":"\"x.go\""}}]}`+"\n")

	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		b := countsB
		mu.Unlock()
		if b >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	mu.Lock()
	if countsA != baseA {
		mu.Unlock()
		t.Fatalf("retired childA continued emitting events: before=%d after=%d", baseA, countsA)
	}
	if countsB < 2 {
		mu.Unlock()
		t.Fatalf("non-retired childB should still emit events, got %d", countsB)
	}
	mu.Unlock()

	// Now retire all for parent -> zero further events even when childB updates.
	tailer.RetireAllForParent()
	mu.Lock()
	baseB := countsB
	mu.Unlock()

	appendFile(t, pathB, `{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","content":"after retire all"}`+"\n")
	time.Sleep(80 * time.Millisecond)

	mu.Lock()
	if countsB != baseB {
		mu.Unlock()
		t.Fatalf("RetireAllForParent did not stop childB emissions: before=%d after=%d", baseB, countsB)
	}
	mu.Unlock()
}

func TestAgyTailerBlocksUnrelatedGenericDisclosureMismatchAndFIFO(t *testing.T) {
	brainRoot := filepath.Join(t.TempDir(), "brain")
	if err := os.MkdirAll(brainRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	parentCID := "parent-sec-1"
	unrelatedCID := "unrelated-secret-sess"
	fifoCID := "fifo-hang-sess"
	parentPath := makeAgyBrainTranscriptPath(brainRoot, parentCID)
	unrelatedPath := makeAgyBrainTranscriptPath(brainRoot, unrelatedCID)
	fifoPath := makeAgyBrainTranscriptPath(brainRoot, fifoCID)

	appendFile(t, unrelatedPath, `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","content":"OTHER_SESSION_DATA"}`+"\n")

	// Create a FIFO at fifoPath to verify non-blocking open rejects non-regular files without hanging.
	if err := os.MkdirAll(filepath.Dir(fifoPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	ftFIFO := newIncrementalFileTailer(fifoPath, []string{brainRoot})
	if _, _, err := ftFIFO.ReadNewLines(); err == nil {
		t.Fatalf("expected FIFO transcript to be rejected immediately")
	}

	var (
		mu     sync.Mutex
		events []core.CanonicalEvent
	)
	tailer := newAgySubagentTailer("sess_parent_sec", func(ev core.CanonicalEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}, agyTailerConfig{
		AllowedRoots:   []string{brainRoot},
		PollInterval:   15 * time.Millisecond,
		ObservationTTL: 2 * time.Second,
	})
	defer tailer.Close()

	// Mismatched conversationId vs path ID must be rejected by WatchChildTranscript.
	if err := tailer.WatchChildTranscript("declared-other-id", unrelatedPath, "", "", "", "", "", 1); err == nil {
		t.Fatalf("expected mismatched childNativeID vs path ID to be rejected")
	}

	// Uncorrelated GENERIC output (e.g. from run_command reading logs) containing another session's
	// conversationId + logAbsoluteUri MUST NOT register or read that unrelated transcript.
	appendFile(t, parentPath, strings.Join([]string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"cat log\""}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-20T14:21:43+08:00\nCompleted At: 2026-12-20T14:21:44+08:00\n{\"conversationId\":\"` + unrelatedCID + `\",\"logAbsoluteUri\":\"file://` + unrelatedPath + `\"}"}`,
		// Correlated invoke_subagent with mismatched declared conversationId vs logAbsoluteUri must also be skipped.
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Evil\""}}]}`,
		`{"step_index":4,"type":"GENERIC","status":"DONE","content":"{\"conversationId\":\"spoofed-id\",\"logAbsoluteUri\":\"file://` + unrelatedPath + `\"}"}`,
	}, "\n")+"\n")

	tailer.NotifySubagentSpawn(parentCID, "step_4")
	time.Sleep(80 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	for _, ev := range events {
		if strings.Contains(string(ev.Payload), "OTHER_SESSION_DATA") || strings.Contains(string(ev.Payload), unrelatedCID) {
			t.Fatalf("cross-session transcript disclosed: %s", string(ev.Payload))
		}
	}
}

func TestAgyTailerRetryableErrorRecoversWithoutFakeFailure(t *testing.T) {
	brainRoot := filepath.Join(t.TempDir(), "brain")
	if err := os.MkdirAll(brainRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	childCID := "43cc8545-f540-4193-8c2c-439f1e4b9a73"
	childPath := makeAgyBrainTranscriptPath(brainRoot, childCID)

	var (
		mu     sync.Mutex
		events []core.CanonicalEvent
	)
	tailer := newAgySubagentTailer("sess_parent_retry", func(ev core.CanonicalEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}, agyTailerConfig{
		AllowedRoots:     []string{brainRoot},
		PollInterval:     10 * time.Millisecond,
		ObservationTTL:   5 * time.Second,
		ThrottleInterval: 5 * time.Millisecond,
		RetryGraceWindow: 2 * time.Second,
	})
	defer tailer.Close()

	if err := tailer.WatchChildTranscript(childCID, childPath, "", "step_4", "Chunk 1 Analyst", "Read chunk 1", "gemini-2.5-pro", 1); err != nil {
		t.Fatal(err)
	}
	if !tailer.HasActiveChildren() {
		t.Fatalf("expected HasActiveChildren()=true right after watch registration")
	}

	// Child hits a transient retryable EOF error (attempt 1) just like production agy transcripts.
	appendFile(t, childPath, strings.Join([]string{
		`{"step_index":5,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-28T18:14:56+08:00\nCompleted At: 2026-12-28T18:14:56+08:00\nShowing lines 1-100"}`,
		`{"step_index":6,"source":"SYSTEM","type":"ERROR_MESSAGE","status":"DONE","error":"API error (attempt 1): request failed: Post \"https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse\": EOF","error_code":2}`,
	}, "\n")+"\n")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		sawRetryStep := false
		for _, ev := range events {
			if ev.Type == core.EventSubagentLifecycle {
				var lp core.SubagentLifecyclePayload
				if json.Unmarshal(ev.Payload, &lp) == nil && strings.Contains(lp.LatestStep, "自动重试") {
					sawRetryStep = true
				}
			}
		}
		mu.Unlock()
		if sawRetryStep {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Child must still be tracked as running (NOT failed, NOT terminal) and must NOT emit outcome=failed.
	if !tailer.HasActiveChildren() {
		t.Fatalf("retryable ERROR_MESSAGE must NOT retire child watcher during retry grace window")
	}
	mu.Lock()
	for _, ev := range events {
		if ev.Type == core.EventSubagentLifecycle {
			var lp core.SubagentLifecyclePayload
			if json.Unmarshal(ev.Payload, &lp) == nil && lp.Status == "failed" {
				mu.Unlock()
				t.Fatalf("retryable attempt 1 EOF prematurely marked child failed: %+v", lp)
			}
		}
		if ev.Type == core.EventSubagentEvent {
			var ip core.SubagentInnerEventPayload
			if json.Unmarshal(ev.Payload, &ip) == nil && ip.InnerType == core.EventSystemNotice {
				if strings.Contains(string(ip.Payload), `"outcome":"failed"`) {
					mu.Unlock()
					t.Fatalf("retryable ERROR_MESSAGE must NOT emit terminal failed outcome: %s", string(ip.Payload))
				}
			}
		}
	}
	mu.Unlock()

	// 4 seconds later in production, agy retries and completes normally.
	appendFile(t, childPath, strings.Join([]string{
		`{"step_index":7,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"send_message","args":{"Message":"\"Chunk 1 complete report\""}}]}`,
		`{"step_index":8,"type":"GENERIC","status":"DONE","content":"Message sent to parent."}`,
		`{"step_index":9,"type":"PLANNER_RESPONSE","status":"DONE","content":"Report sent."}`,
	}, "\n")+"\n")

	var finalSnap core.SubagentLifecyclePayload
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		for _, ev := range events {
			if ev.Type == core.EventSubagentLifecycle {
				var lp core.SubagentLifecyclePayload
				if json.Unmarshal(ev.Payload, &lp) == nil && lp.NativeID == childCID {
					finalSnap = lp
				}
			}
		}
		mu.Unlock()
		if finalSnap.Status == "completed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if finalSnap.Status != "completed" {
		t.Fatalf("expected recovered child to reach completed, got %+v", finalSnap)
	}
	if finalSnap.Error != "" {
		t.Fatalf("expected transient error cleared after recovery, got %q", finalSnap.Error)
	}
	if tailer.HasActiveChildren() {
		t.Fatalf("expected HasActiveChildren()=false after completion")
	}
}

func TestAgyTailerRetryableErrorFailsAfterGraceWindow(t *testing.T) {
	brainRoot := filepath.Join(t.TempDir(), "brain")
	if err := os.MkdirAll(brainRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	childCID := "52896e23-99c2-44c5-b42a-e6dde61e458f"
	childPath := makeAgyBrainTranscriptPath(brainRoot, childCID)

	var (
		mu     sync.Mutex
		events []core.CanonicalEvent
	)
	tailer := newAgySubagentTailer("sess_parent_grace", func(ev core.CanonicalEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}, agyTailerConfig{
		AllowedRoots:     []string{brainRoot},
		PollInterval:     10 * time.Millisecond,
		ObservationTTL:   5 * time.Second,
		ThrottleInterval: 5 * time.Millisecond,
		RetryGraceWindow: 50 * time.Millisecond,
	})
	defer tailer.Close()

	if err := tailer.WatchChildTranscript(childCID, childPath, "", "", "Stalled Child", "Task", "", 1); err != nil {
		t.Fatal(err)
	}
	appendFile(t, childPath, `{"step_index":1,"type":"ERROR_MESSAGE","status":"DONE","error":"API error (attempt 8): request failed: Post \"https://example.invalid\": EOF"}`+"\n")
	// An unrelated background command finishing while the model is still down must NOT cancel retry grace timeout.
	appendFile(t, childPath, strings.Join([]string{
		`{"step_index":2,"type":"SYSTEM_MESSAGE","status":"DONE","content":"Background task finished"}`,
		`{"step_index":3,"type":"GENERIC","status":"DONE","exit_code":0,"content":"build output"}`,
	}, "\n")+"\n")

	var finalSnap core.SubagentLifecyclePayload
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		for _, ev := range events {
			if ev.Type == core.EventSubagentLifecycle {
				var lp core.SubagentLifecyclePayload
				if json.Unmarshal(ev.Payload, &lp) == nil && lp.NativeID == childCID {
					finalSnap = lp
				}
			}
		}
		mu.Unlock()
		if finalSnap.Status == "failed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if finalSnap.Status != "failed" || !strings.Contains(finalSnap.Error, "attempt 8") {
		t.Fatalf("expected child to fail after retry grace window expiry, got %+v", finalSnap)
	}
	if tailer.HasActiveChildren() {
		t.Fatalf("expected HasActiveChildren()=false after retry grace timeout")
	}
}

func TestAgyTailerMultiBackgroundTasksNotPrematurelyCompleted(t *testing.T) {
	brainRoot := filepath.Join(t.TempDir(), "brain")
	if err := os.MkdirAll(brainRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	childCID := "a3167743-a9d9-4184-a55c-e85fbe841a62"
	childPath := makeAgyBrainTranscriptPath(brainRoot, childCID)

	var (
		mu     sync.Mutex
		events []core.CanonicalEvent
	)
	tailer := newAgySubagentTailer("sess_parent_bg", func(ev core.CanonicalEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}, agyTailerConfig{
		AllowedRoots:     []string{brainRoot},
		PollInterval:     10 * time.Millisecond,
		ObservationTTL:   5 * time.Second,
		ThrottleInterval: 5 * time.Millisecond,
	})
	defer tailer.Close()

	if err := tailer.WatchChildTranscript(childCID, childPath, "", "", "Track 1 Builder", "Build Java + Console", "", 1); err != nil {
		t.Fatal(err)
	}

	// Launch TWO concurrent background tasks (step 124 Maven + step 126 Console), then receive an unnumbered
	// SYSTEM_MESSAGE plus ONLY task-126 finishing — task-124 must remain active!
	appendFile(t, childPath, strings.Join([]string{
		`{"step_index":123,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"mvn test\""}}]}`,
		`{"step_index":124,"type":"GENERIC","status":"RUNNING","content":"Tool is running as a background task with task id: ` + childCID + `/task-124"}`,
		`{"step_index":125,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"npm run build\""}}]}`,
		`{"step_index":126,"type":"GENERIC","status":"RUNNING","content":"Tool is running as a background task with task id: ` + childCID + `/task-126"}`,
		`{"step_index":127,"type":"PLANNER_RESPONSE","status":"DONE","content":"Waiting for Maven and Console builds."}`,
		`{"step_index":1270,"type":"SYSTEM_MESSAGE","status":"DONE","content":"Background task finished"}`,
		`{"step_index":128,"type":"SYSTEM_MESSAGE","status":"DONE","content":"<SYSTEM_MESSAGE>\n[Message] sender=` + childCID + `/task-126 content=Task id \"` + childCID + `/task-126\" finished"}`,
		`{"step_index":129,"type":"PLANNER_RESPONSE","status":"DONE","content":"Console build succeeded; waiting for Maven test-compile to finish."}`,
	}, "\n")+"\n")

	// Wait until step 129 delta is processed; child MUST still be running (task-124 still active!).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		sawWaiting := false
		for _, ev := range events {
			if ev.Type == core.EventSubagentEvent && strings.Contains(string(ev.Payload), "waiting for Maven") {
				sawWaiting = true
			}
		}
		mu.Unlock()
		if sawWaiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if !tailer.HasActiveChildren() {
		t.Fatalf("child must remain active while task-124 is still running")
	}
	mu.Lock()
	for _, ev := range events {
		if ev.Type == core.EventSubagentLifecycle {
			var lp core.SubagentLifecyclePayload
			if json.Unmarshal(ev.Payload, &lp) == nil && lp.Status == "completed" {
				mu.Unlock()
				t.Fatalf("child prematurely completed when only task-126 finished while task-124 remained running: %+v", lp)
			}
		}
	}
	mu.Unlock()

	// Now task-124 also finishes and child sends final completion response.
	appendFile(t, childPath, strings.Join([]string{
		`{"step_index":130,"type":"SYSTEM_MESSAGE","status":"DONE","content":"<SYSTEM_MESSAGE>\n[Message] sender=` + childCID + `/task-124 content=Task id \"` + childCID + `/task-124\" finished"}`,
		`{"step_index":131,"type":"PLANNER_RESPONSE","status":"DONE","content":"All Maven and Console builds passed."}`,
	}, "\n")+"\n")

	var finalSnap core.SubagentLifecyclePayload
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		for _, ev := range events {
			if ev.Type == core.EventSubagentLifecycle {
				var lp core.SubagentLifecyclePayload
				if json.Unmarshal(ev.Payload, &lp) == nil && lp.NativeID == childCID {
					finalSnap = lp
				}
			}
		}
		mu.Unlock()
		if finalSnap.Status == "completed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if finalSnap.Status != "completed" {
		t.Fatalf("expected child to complete once both task-126 and task-124 finished, got %+v", finalSnap)
	}
}

func TestAgyTailerNonRetryableErrorFailsImmediately(t *testing.T) {
	brainRoot := filepath.Join(t.TempDir(), "brain")
	if err := os.MkdirAll(brainRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	childCID := "99998888-7777-6666-5555-444433332222"
	childPath := makeAgyBrainTranscriptPath(brainRoot, childCID)

	var (
		mu     sync.Mutex
		events []core.CanonicalEvent
	)
	tailer := newAgySubagentTailer("sess_parent_fatal", func(ev core.CanonicalEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}, agyTailerConfig{
		AllowedRoots:     []string{brainRoot},
		PollInterval:     10 * time.Millisecond,
		ObservationTTL:   5 * time.Second,
		RetryGraceWindow: 5 * time.Minute,
	})
	defer tailer.Close()

	if err := tailer.WatchChildTranscript(childCID, childPath, "", "", "Fatal Child", "Task", "", 1); err != nil {
		t.Fatal(err)
	}
	appendFile(t, childPath, `{"step_index":1,"type":"ERROR_MESSAGE","status":"DONE","error":"invalid_argument: model schema rejected"}`+"\n")

	var finalSnap core.SubagentLifecyclePayload
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		for _, ev := range events {
			if ev.Type == core.EventSubagentLifecycle {
				var lp core.SubagentLifecyclePayload
				if json.Unmarshal(ev.Payload, &lp) == nil && lp.NativeID == childCID {
					finalSnap = lp
				}
			}
		}
		mu.Unlock()
		if finalSnap.Status == "failed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if finalSnap.Status != "failed" || !strings.Contains(finalSnap.Error, "invalid_argument") {
		t.Fatalf("expected non-retryable ERROR_MESSAGE to fail immediately, got %+v", finalSnap)
	}
}
