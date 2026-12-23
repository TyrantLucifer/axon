package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

func TestClaudeSubagentLifecycleNestedAndStrictIsolation(t *testing.T) {
	drv := &ClaudeDriver{Binary: "claude"}
	parser := drv.NewTurnParser()

	// 1. Parent system line establishes parent session_id.
	evs, sid := parser.ParseLine([]byte(`{"type":"system","subtype":"init","session_id":"parent-sess-1"}`))
	if len(evs) != 0 || sid != "parent-sess-1" {
		t.Fatalf("unexpected parent init: evs=%+v sid=%q", evs, sid)
	}

	// 2. Parent invokes Agent tool -> emits EventWorkerToolCall + EventSubagentLifecycle(starting).
	evs, sid = parser.ParseLine([]byte(`{
		"type":"assistant",
		"session_id":"parent-sess-1",
		"message":{
			"model":"claude-sonnet",
			"content":[
				{"type":"text","text":"Delegating to reviewer."},
				{"type":"tool_use","id":"toolu_agent_1","name":"Agent","input":{"description":"Check tests","prompt":"Run all unit tests","model":"haiku"}}
			]
		}
	}`))
	if sid != "parent-sess-1" {
		t.Fatalf("expected parent session_id, got %q", sid)
	}
	if len(evs) != 3 || evs[0].Type != core.EventWorkerDelta || evs[1].Type != core.EventWorkerToolCall || evs[2].Type != core.EventSubagentLifecycle {
		t.Fatalf("unexpected parent Agent start events: %+v", evs)
	}
	var startSnap core.SubagentLifecyclePayload
	if err := json.Unmarshal(evs[2].Payload, &startSnap); err != nil {
		t.Fatalf("unmarshal startSnap: %v", err)
	}
	if err := core.ValidateSubagentRunID(startSnap.RunID); err != nil {
		t.Fatalf("invalid run_id: %v", err)
	}
	if startSnap.Status != "starting" || startSnap.ParentCallID != "toolu_agent_1" || startSnap.NativeID != "toolu_agent_1" || startSnap.Engine != "claude" || startSnap.Kind != core.SubagentKindNative || startSnap.Depth != 1 || startSnap.Revision != 1 || startSnap.Task != "Run all unit tests" || startSnap.Model != "haiku" || !startSnap.ReadOnly {
		t.Fatalf("unexpected start snapshot: %+v", startSnap)
	}
	outerRunID := startSnap.RunID

	// 3. Child system event with different session_id MUST return discoveredID == "".
	evs, sid = parser.ParseLine([]byte(`{"type":"system","subtype":"init","session_id":"child-sess-999","parent_tool_use_id":"toolu_agent_1"}`))
	if len(evs) != 0 || sid != "" {
		t.Fatalf("child system event must not return session_id or events: evs=%+v sid=%q", evs, sid)
	}

	// 4. Child assistant event with text + Bash tool_use + nested Task tool_use.
	evs, sid = parser.ParseLine([]byte(`{
		"type":"assistant",
		"session_id":"child-sess-999",
		"parent_tool_use_id":"toolu_agent_1",
		"message":{
			"model":"claude-haiku",
			"content":[
				{"type":"text","text":"Running tests now."},
				{"type":"tool_use","id":"toolu_bash_1","name":"Bash","input":{"command":"go test ./..."}},
				{"type":"tool_use","id":"toolu_nested_task","name":"Task","input":{"description":"Inspect logs","prompt":"Check failure log"}}
			]
		}
	}`))
	if sid != "" {
		t.Fatalf("child assistant event MUST return empty discoveredID, got %q", sid)
	}
	var (
		innerDeltas   int
		innerCalls    int
		outerRunning  *core.SubagentLifecyclePayload
		nestedStarted *core.SubagentLifecyclePayload
	)
	for _, ev := range evs {
		switch ev.Type {
		case core.EventWorkerDelta, core.EventWorkerToolCall, core.EventWorkerToolResult, core.EventWorkerUsage, core.EventSystemNotice:
			t.Fatalf("child line leaked parent event type %s: %s", ev.Type, string(ev.Payload))
		case core.EventSubagentEvent:
			var inner core.SubagentInnerEventPayload
			_ = json.Unmarshal(ev.Payload, &inner)
			if inner.RunID != outerRunID || inner.NativeID != "toolu_agent_1" || inner.Engine != "claude" {
				t.Fatalf("unexpected child inner envelope: %+v", inner)
			}
			if inner.InnerType == core.EventWorkerDelta {
				innerDeltas++
			} else if inner.InnerType == core.EventWorkerToolCall {
				innerCalls++
			}
		case core.EventSubagentLifecycle:
			var snap core.SubagentLifecyclePayload
			_ = json.Unmarshal(ev.Payload, &snap)
			if snap.NativeID == "toolu_agent_1" {
				cp := snap
				outerRunning = &cp
			} else if snap.NativeID == "toolu_nested_task" {
				cp := snap
				nestedStarted = &cp
			}
		}
	}
	if innerDeltas != 1 || innerCalls != 2 {
		t.Fatalf("expected 1 inner delta + 2 inner tool calls, got deltas=%d calls=%d", innerDeltas, innerCalls)
	}
	if outerRunning == nil || outerRunning.Status != "running" || outerRunning.StepCount != 2 || outerRunning.Revision != 2 {
		t.Fatalf("unexpected outer running snapshot: %+v", outerRunning)
	}
	if nestedStarted == nil || nestedStarted.ParentRunID != outerRunID || nestedStarted.Depth != 2 || nestedStarted.Status != "starting" {
		t.Fatalf("expected nested subagent with parent_run_id=%q depth=2, got %+v", outerRunID, nestedStarted)
	}

	// 5. Grandchild assistant line routes to nested RunID.
	evs, sid = parser.ParseLine([]byte(`{
		"type":"assistant",
		"session_id":"grandchild-sess-777",
		"parent_tool_use_id":"toolu_nested_task",
		"message":{"content":[{"type":"text","text":"Log looks clean."}]}
	}`))
	if sid != "" {
		t.Fatalf("grandchild event must return empty discoveredID, got %q", sid)
	}
	foundGrandchildInner := false
	for _, ev := range evs {
		if ev.Type == core.EventSubagentEvent {
			var inner core.SubagentInnerEventPayload
			_ = json.Unmarshal(ev.Payload, &inner)
			if inner.RunID == nestedStarted.RunID && inner.InnerType == core.EventWorkerDelta {
				foundGrandchildInner = true
			}
		}
	}
	if !foundGrandchildInner {
		t.Fatalf("expected grandchild delta wrapped under nested RunID %q, got %+v", nestedStarted.RunID, evs)
	}

	// 6. Child user tool_result completes nested Task subagent.
	evs, sid = parser.ParseLine([]byte(`{
		"type":"user",
		"session_id":"child-sess-999",
		"parent_tool_use_id":"toolu_agent_1",
		"message":{"content":[{"type":"tool_result","tool_use_id":"toolu_nested_task","content":"No errors found","is_error":false}]}
	}`))
	if sid != "" {
		t.Fatalf("child tool_result must return empty discoveredID, got %q", sid)
	}
	nestedDone := false
	for _, ev := range evs {
		if ev.Type == core.EventSubagentLifecycle {
			var snap core.SubagentLifecyclePayload
			_ = json.Unmarshal(ev.Payload, &snap)
			if snap.RunID == nestedStarted.RunID && snap.Status == "completed" && snap.Summary == "No errors found" {
				nestedDone = true
			}
		}
	}
	if !nestedDone {
		t.Fatalf("expected nested subagent completed lifecycle, got %+v", evs)
	}

	// 7. Child result line MUST NOT emit parent EventSystemNotice, parent EventWorkerUsage, or child session_id!
	evs, sid = parser.ParseLine([]byte(`{
		"type":"result",
		"session_id":"child-sess-999",
		"parent_tool_use_id":"toolu_agent_1",
		"result":"All 42 tests pass",
		"is_error":false,
		"total_cost_usd":9.99,
		"usage":{"input_tokens":50000,"output_tokens":10000}
	}`))
	if sid != "" {
		t.Fatalf("child result must return empty discoveredID, got %q", sid)
	}
	gotChildNotice := false
	gotOuterCompleted := false
	for _, ev := range evs {
		switch ev.Type {
		case core.EventSystemNotice, core.EventWorkerUsage:
			t.Fatalf("child result leaked parent %s: %s", ev.Type, string(ev.Payload))
		case core.EventSubagentEvent:
			var inner core.SubagentInnerEventPayload
			_ = json.Unmarshal(ev.Payload, &inner)
			if inner.RunID == outerRunID && inner.InnerType == core.EventSystemNotice {
				gotChildNotice = true
			}
		case core.EventSubagentLifecycle:
			var snap core.SubagentLifecyclePayload
			_ = json.Unmarshal(ev.Payload, &snap)
			if snap.RunID == outerRunID && snap.Status == "completed" && snap.Summary == "All 42 tests pass" {
				gotOuterCompleted = true
			}
		}
	}
	if !gotChildNotice || !gotOuterCompleted {
		t.Fatalf("expected wrapped child notice and completed lifecycle, got notice=%v completed=%v evs=%+v", gotChildNotice, gotOuterCompleted, evs)
	}

	// 8. Parent user tool_result for toolu_agent_1 emits parent EventWorkerToolResult with tool name "Agent".
	evs, sid = parser.ParseLine([]byte(`{
		"type":"user",
		"session_id":"parent-sess-1",
		"message":{"content":[{"type":"tool_result","tool_use_id":"toolu_agent_1","content":"All 42 tests pass (verified)","is_error":false}]}
	}`))
	if sid != "parent-sess-1" {
		t.Fatalf("expected parent session_id, got %q", sid)
	}
	if len(evs) != 2 || evs[0].Type != core.EventWorkerToolResult || evs[1].Type != core.EventSubagentLifecycle {
		t.Fatalf("expected parent tool_result + updated lifecycle summary, got %+v", evs)
	}
	var tr ToolEventData
	_ = json.Unmarshal(evs[0].Payload, &tr)
	if tr.Tool != "Agent" || tr.CallID != "toolu_agent_1" {
		t.Fatalf("expected tool name Agent on parent tool_result, got %+v", tr)
	}

	// 9. Failed Task subagent via parent tool_result(is_error: true).
	evs, _ = parser.ParseLine([]byte(`{
		"type":"assistant",
		"session_id":"parent-sess-1",
		"message":{"content":[{"type":"tool_use","id":"toolu_task_fail","name":"Task","input":{"prompt":"Failing job"}}]}
	}`))
	if len(evs) != 2 || evs[1].Type != core.EventSubagentLifecycle {
		t.Fatalf("expected Task lifecycle start, got %+v", evs)
	}
	evs, _ = parser.ParseLine([]byte(`{
		"type":"user",
		"session_id":"parent-sess-1",
		"message":{"content":[{"type":"tool_result","tool_use_id":"toolu_task_fail","content":"permission denied","is_error":true}]}
	}`))
	if len(evs) != 2 || evs[1].Type != core.EventSubagentLifecycle {
		t.Fatalf("expected failed lifecycle snapshot, got %+v", evs)
	}
	var failSnap core.SubagentLifecyclePayload
	_ = json.Unmarshal(evs[1].Payload, &failSnap)
	if failSnap.Status != "failed" || failSnap.Error != "permission denied" {
		t.Fatalf("unexpected failed Task snapshot: %+v", failSnap)
	}

	// 10. Parent result emits ONLY parent usage and parent terminal notice.
	evs, sid = parser.ParseLine([]byte(`{
		"type":"result",
		"session_id":"parent-sess-1",
		"result":"Done",
		"is_error":false,
		"total_cost_usd":0.01,
		"usage":{"input_tokens":100,"output_tokens":25}
	}`))
	if sid != "parent-sess-1" || len(evs) != 2 || evs[0].Type != core.EventWorkerUsage || evs[1].Type != core.EventSystemNotice {
		t.Fatalf("unexpected parent result events: sid=%q evs=%+v", sid, evs)
	}
}

func TestClaudeEndToEndTurnHandleConcurrentParserIsolation(t *testing.T) {
	t.Setenv("AXON_CLAUDE_FORWARD_SUBAGENT_TEXT", "0")

	const script = `#!/usr/bin/env python3
import json, sys, time

prompt = sys.argv[-1]
# prompt format: "TAG:<tag>"
tag = prompt.split("TAG:", 1)[1]
parent_sid = f"parent-{tag}"
child_sid = f"child-{tag}"

lines = [
    {"type": "system", "subtype": "init", "session_id": parent_sid},
    {
        "type": "assistant",
        "session_id": parent_sid,
        "message": {
            "content": [
                {"type": "tool_use", "id": "toolu_shared_collision", "name": "Agent", "input": {"prompt": f"task-{tag}"}}
            ]
        },
    },
    {"type": "system", "subtype": "init", "session_id": child_sid, "parent_tool_use_id": "toolu_shared_collision"},
    {
        "type": "assistant",
        "session_id": child_sid,
        "parent_tool_use_id": "toolu_shared_collision",
        "message": {
            "content": [
                {"type": "text", "text": f"child-text-{tag}"},
                {"type": "tool_use", "id": "toolu_inner_read", "name": "Read", "input": {"file_path": f"/tmp/{tag}.go"}}
            ]
        },
    },
    {
        "type": "result",
        "session_id": child_sid,
        "parent_tool_use_id": "toolu_shared_collision",
        "result": f"child-done-{tag}",
        "is_error": False,
        "usage": {"input_tokens": 99999, "output_tokens": 88888},
        "total_cost_usd": 5.0,
    },
    {
        "type": "user",
        "session_id": parent_sid,
        "message": {
            "content": [
                {"type": "tool_result", "tool_use_id": "toolu_shared_collision", "content": f"summary-{tag}", "is_error": False}
            ]
        },
    },
    {
        "type": "assistant",
        "session_id": parent_sid,
        "message": {"content": [{"type": "text", "text": f"parent-final-{tag}"}]},
    },
    {
        "type": "result",
        "session_id": parent_sid,
        "result": "ok",
        "is_error": False,
        "usage": {"input_tokens": 50, "output_tokens": 10},
        "total_cost_usd": 0.002,
    },
]

for obj in lines:
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()
    time.sleep(0.003)
`
	dir := t.TempDir()
	fakeClaude := filepath.Join(dir, "fake_claude.py")
	if err := os.WriteFile(fakeClaude, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	// Single shared stateless ClaudeDriver + Adapter serving 8 concurrent sessions.
	adapter := NewClaudeAdapter(fakeClaude)
	defer func() { _ = adapter.Close() }()

	const concurrency = 8
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		runIDs  = make(map[string]string)
		errList []string
	)
	recordErr := func(format string, args ...any) {
		mu.Lock()
		errList = append(errList, fmt.Sprintf(format, args...))
		mu.Unlock()
	}

	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			tag := fmt.Sprintf("s%d", idx)
			sessID := "axon_sess_" + tag
			h, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: sessID})
			if err != nil {
				recordErr("[%s] Start failed: %v", tag, err)
				return
			}
			defer func() { _ = h.Close() }()

			if err := h.Prompt(context.Background(), worker.PromptInput{Text: "TAG:" + tag}); err != nil {
				recordErr("[%s] Prompt failed: %v", tag, err)
				return
			}

			var (
				parentDelta strings.Builder
				usageCount  int
				noticeCount int
				seenRunID   string
				gotDoneLife bool
			)
			deadline := time.After(8 * time.Second)
		loop:
			for {
				select {
				case ev, ok := <-h.Events():
					if !ok {
						break loop
					}
					switch ev.Type {
					case core.EventWorkerDelta:
						var p struct{ Delta string }
						_ = json.Unmarshal(ev.Payload, &p)
						parentDelta.WriteString(p.Delta)
					case core.EventWorkerUsage:
						usageCount++
						var u usageEventPayload
						_ = json.Unmarshal(ev.Payload, &u)
						if u.UncachedInput != 50 || u.Output != 10 {
							recordErr("[%s] polluted parent usage: %+v", tag, u)
						}
					case core.EventSubagentLifecycle:
						var snap core.SubagentLifecyclePayload
						_ = json.Unmarshal(ev.Payload, &snap)
						if snap.ParentSessionID != sessID {
							recordErr("[%s] expected ParentSessionID=%q, got %q", tag, sessID, snap.ParentSessionID)
						}
						if snap.Task != "task-"+tag {
							recordErr("[%s] cross-session task bleed: got %q", tag, snap.Task)
						}
						seenRunID = snap.RunID
						if snap.Status == "completed" && snap.Summary == "summary-"+tag {
							gotDoneLife = true
						}
					case core.EventSystemNotice:
						if out := classifyNoticeOutcome(ev.Payload); out != "" {
							noticeCount++
							if out != "completed" {
								recordErr("[%s] expected completed outcome, got %q", tag, out)
							}
							break loop
						}
					}
				case <-deadline:
					recordErr("[%s] timed out waiting for completion", tag)
					return
				}
			}

			if got := h.NativeSessionID(); got != "parent-"+tag {
				recordErr("[%s] NativeSessionID overwritten: got %q, want %q", tag, got, "parent-"+tag)
			}
			if got := parentDelta.String(); got != "parent-final-"+tag {
				recordErr("[%s] parent delta mismatch: got %q", tag, got)
			}
			if usageCount != 1 || noticeCount != 1 || !gotDoneLife || seenRunID == "" {
				recordErr("[%s] unexpected counts usage=%d notice=%d doneLife=%v runID=%q", tag, usageCount, noticeCount, gotDoneLife, seenRunID)
			}

			mu.Lock()
			if prev, dup := runIDs[seenRunID]; dup {
				errList = append(errList, fmt.Sprintf("duplicate RunID %q shared by %s and %s", seenRunID, prev, tag))
			} else if seenRunID != "" {
				runIDs[seenRunID] = tag
			}
			mu.Unlock()
		}(i)
	}
	wg.Wait()

	if len(errList) > 0 {
		t.Fatalf("concurrent isolation failures:\n%s", strings.Join(errList, "\n"))
	}
}

func TestClaudeCapabilityProbeForwardSubagentText(t *testing.T) {
	dir := t.TempDir()
	probeLog := filepath.Join(dir, "probe_count.log")

	supportedBin := filepath.Join(dir, "claude_with_flag.sh")
	supportedScript := fmt.Sprintf("#!/usr/bin/env bash\necho probe >> %q\necho 'Usage: claude [options]'\necho '  --forward-subagent-text  Stream subagent output'\n", probeLog)
	if err := os.WriteFile(supportedBin, []byte(supportedScript), 0o755); err != nil {
		t.Fatal(err)
	}

	unsupportedBin := filepath.Join(dir, "claude_without_flag.sh")
	unsupportedScript := "#!/usr/bin/env bash\necho 'Usage: claude [options]'\necho '  --output-format  stream-json'\n"
	if err := os.WriteFile(unsupportedBin, []byte(unsupportedScript), 0o755); err != nil {
		t.Fatal(err)
	}

	// Ensure env override is unset when testing real binary probing.
	t.Setenv("AXON_CLAUDE_FORWARD_SUBAGENT_TEXT", "")

	drvSupported := &ClaudeDriver{Binary: supportedBin}
	spec1 := drvSupported.BuildTurn(worker.StartWorkerReq{}, "", "hello 1")
	spec2 := drvSupported.BuildTurn(worker.StartWorkerReq{}, "", "hello 2")
	if !strings.Contains(strings.Join(spec1.Args, " "), "--forward-subagent-text") {
		t.Fatalf("expected --forward-subagent-text when supported, got args=%v", spec1.Args)
	}
	if !strings.Contains(strings.Join(spec2.Args, " "), "--forward-subagent-text") {
		t.Fatalf("expected cached --forward-subagent-text on second call, got args=%v", spec2.Args)
	}

	rawLog, _ := os.ReadFile(probeLog)
	probeLines := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
	if len(probeLines) != 1 {
		t.Fatalf("expected --help probe to be cached (1 execution), got %d executions", len(probeLines))
	}

	drvUnsupported := &ClaudeDriver{Binary: unsupportedBin}
	spec3 := drvUnsupported.BuildTurn(worker.StartWorkerReq{}, "", "hello 3")
	if strings.Contains(strings.Join(spec3.Args, " "), "--forward-subagent-text") {
		t.Fatalf("must NOT append --forward-subagent-text when unsupported, got args=%v", spec3.Args)
	}

	// Env overrides take precedence over probe cache.
	t.Setenv("AXON_CLAUDE_FORWARD_SUBAGENT_TEXT", "1")
	specForcedOn := drvUnsupported.BuildTurn(worker.StartWorkerReq{}, "", "forced on")
	if !strings.Contains(strings.Join(specForcedOn.Args, " "), "--forward-subagent-text") {
		t.Fatalf("expected env=1 override to enable --forward-subagent-text, got %v", specForcedOn.Args)
	}

	t.Setenv("AXON_CLAUDE_FORWARD_SUBAGENT_TEXT", "0")
	specForcedOff := drvSupported.BuildTurn(worker.StartWorkerReq{}, "", "forced off")
	if strings.Contains(strings.Join(specForcedOff.Args, " "), "--forward-subagent-text") {
		t.Fatalf("expected env=0 override to disable --forward-subagent-text, got %v", specForcedOff.Args)
	}
}

func TestClaudeCapabilityProbeBoundedWhenDescendantHoldsPipes(t *testing.T) {
	dir := t.TempDir()
	// Wrapper exits quickly after spawning a descendant that inherits stdout/stderr and sleeps 30s.
	hangingBin := filepath.Join(dir, "claude_hanging_descendant.sh")
	script := "#!/usr/bin/env bash\nsleep 30 &\necho 'Usage: claude [options]'\n"
	if err := os.WriteFile(hangingBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AXON_CLAUDE_FORWARD_SUBAGENT_TEXT", "")
	oldTimeout := claudeCapProbeTimeout
	claudeCapProbeTimeout = 150 * time.Millisecond
	defer func() { claudeCapProbeTimeout = oldTimeout }()

	start := time.Now()
	supported := probeClaudeForwardSubagentText(hangingBin)
	elapsed := time.Since(start)
	if supported {
		t.Fatalf("expected false for hanging probe without --forward-subagent-text")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("probe hung waiting on descendant holding stdout/stderr pipes: elapsed=%v", elapsed)
	}
}
