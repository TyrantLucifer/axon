package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

func collectCodexAllEvents(t *testing.T, h worker.WorkerHandle, timeout time.Duration) ([]core.CanonicalEvent, string) {
	t.Helper()
	deadline := time.After(timeout)
	var all []core.CanonicalEvent
	for {
		select {
		case ev, ok := <-h.Events():
			if !ok {
				return all, ""
			}
			all = append(all, ev)
			if ev.Type == core.EventSystemNotice {
				if out := classifyNoticeOutcome(ev.Payload); out != "" {
					return all, out
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for codex turn completion (collected %d events)", len(all))
		}
	}
}

func TestCodexCollabStatusMapping(t *testing.T) {
	cases := map[string]string{
		"pendingInit":  "starting",
		"pending_init": "starting",
		"running":      "running",
		"inProgress":   "running",
		"completed":    "completed",
		"errored":      "failed",
		"interrupted":  "cancelled",
		"shutdown":     "cancelled",
		"notFound":     "unknown",
		"somethingNew": "unknown",
		"":             "",
	}
	for in, want := range cases {
		if got := mapCodexCollabStatus(in); got != want {
			t.Fatalf("mapCodexCollabStatus(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCodexCollabAgentToolCallLifecycleAndOwnership(t *testing.T) {
	const script = `
import json, sys, threading

lock = threading.Lock()
tseq = 0
turn_seq = 0

def send(obj):
    with lock:
        sys.stdout.write(json.dumps(obj) + "\n")
        sys.stdout.flush()

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    m = msg.get("method", "")
    rid = msg.get("id")
    params = msg.get("params") or {}
    if m == "initialize":
        send({"id": rid, "result": {"userAgent": "mock-codex"}})
    elif m == "thread/start":
        tseq += 1
        send({"id": rid, "result": {"thread": {"id": f"thr_parent_{tseq}"}}})
    elif m == "thread/read":
        send({"id": rid, "result": {"thread": {"id": params.get("threadId", ""), "turns": []}}})
    elif m == "thread/unsubscribe":
        send({"id": rid, "result": {}})
    elif m == "turn/start":
        tid = params.get("threadId", "")
        turn_seq += 1
        turn_id = f"turn_{turn_seq}"
        send({"id": rid, "result": {"turn": {"id": turn_id, "status": "inProgress"}}})
        send({"method": "turn/started", "params": {"threadId": tid, "turn": {"id": turn_id}}})

        # 1. Unowned wait reference MUST NOT establish ownership.
        send({
            "method": "item/completed",
            "params": {
                "threadId": tid,
                "turnId": turn_id,
                "item": {
                    "id": "call_wait_stranger",
                    "type": "collabAgentToolCall",
                    "tool": "wait",
                    "status": "completed",
                    "senderThreadId": tid,
                    "receiverThreadIds": ["thr_stranger_1"],
                    "agentsStates": {
                        "thr_stranger_1": {"status": "running", "message": "should be ignored"}
                    }
                }
            }
        })

        # 2. Unowned subAgentActivity without trusted source MUST NOT establish ownership.
        send({
            "method": "item/started",
            "params": {
                "threadId": tid,
                "turnId": turn_id,
                "item": {
                    "id": "act_stranger",
                    "type": "subAgentActivity",
                    "agentThreadId": "thr_stranger_2",
                    "kind": "tool_call",
                    "status": "running",
                    "message": "untrusted activity"
                }
            }
        })

        # 3. Trusted spawnAgent establishes ownership for thr_child_1.
        send({
            "method": "item/started",
            "params": {
                "threadId": tid,
                "turnId": turn_id,
                "item": {
                    "id": "call_spawn_1",
                    "type": "collabAgentToolCall",
                    "tool": "spawnAgent",
                    "status": "inProgress",
                    "prompt": "Audit auth middleware",
                    "senderThreadId": tid,
                    "receiverThreadIds": ["thr_child_1"],
                    "agentsStates": {
                        "thr_child_1": {"status": "pendingInit", "message": None}
                    }
                }
            }
        })

        # 4. subAgentActivity updates owned thr_child_1 to running.
        send({
            "method": "item/started",
            "params": {
                "threadId": tid,
                "turnId": turn_id,
                "item": {
                    "id": "act_1",
                    "type": "subAgentActivity",
                    "agentThreadId": "thr_child_1",
                    "kind": "tool_call",
                    "status": "running",
                    "message": "grep auth.go"
                }
            }
        })

        # 5. wait updates owned thr_child_1 to completed with summary.
        send({
            "method": "item/completed",
            "params": {
                "threadId": tid,
                "turnId": turn_id,
                "item": {
                    "id": "call_wait_1",
                    "type": "collabAgentToolCall",
                    "tool": "wait",
                    "status": "completed",
                    "senderThreadId": tid,
                    "receiverThreadIds": ["thr_child_1"],
                    "agentsStates": {
                        "thr_child_1": {"status": "completed", "message": "Auth middleware verified"}
                    }
                }
            }
        })

        # 6. Trusted ThreadSpawnSubAgentSource on subAgentActivity establishes ownership for thr_child_2.
        send({
            "method": "item/completed",
            "params": {
                "threadId": tid,
                "turnId": turn_id,
                "item": {
                    "id": "act_trusted_2",
                    "type": "subAgentActivity",
                    "agentThreadId": "thr_child_2",
                    "kind": "status",
                    "status": "errored",
                    "message": "compile error",
                    "source": {"type": "threadSpawn", "parentThreadId": tid}
                }
            }
        })

        send({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": turn_id, "status": "completed"}}})
`
	pyFile := writeTempScript(t, "fake_codex_collab.py", script)
	drv := &fakeCodexAppServerTestDriver{scriptPath: pyFile}
	pool := newCodexAppServerPool("codex-collab-test")
	defer func() { _ = pool.Close() }()

	h := newCodexAppServerHandle(drv, pool, worker.StartWorkerReq{SessionID: "sess_parent_collab"})
	defer func() { _ = h.Close() }()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "check auth"}); err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}

	events, outcome := collectCodexAllEvents(t, h, 5*time.Second)
	if outcome != "completed" {
		t.Fatalf("expected completed, got %q", outcome)
	}

	var snapsByNative = make(map[string][]core.SubagentLifecyclePayload)
	for _, ev := range events {
		if ev.Type != core.EventSubagentLifecycle {
			continue
		}
		var snap core.SubagentLifecyclePayload
		if err := json.Unmarshal(ev.Payload, &snap); err != nil {
			t.Fatalf("unmarshal lifecycle: %v", err)
		}
		if err := core.ValidateSubagentRunID(snap.RunID); err != nil {
			t.Fatalf("invalid run_id %q: %v", snap.RunID, err)
		}
		snapsByNative[snap.NativeID] = append(snapsByNative[snap.NativeID], snap)
	}

	if _, leaked := snapsByNative["thr_stranger_1"]; leaked {
		t.Fatalf("wait without prior spawnAgent must NEVER establish ownership")
	}
	if _, leaked := snapsByNative["thr_stranger_2"]; leaked {
		t.Fatalf("subAgentActivity without trusted source must NEVER establish ownership")
	}

	c1 := snapsByNative["thr_child_1"]
	if len(c1) < 3 {
		t.Fatalf("expected >=3 lifecycle snapshots for thr_child_1 (starting->running->completed), got %d: %+v", len(c1), c1)
	}
	if c1[0].Status != "starting" || c1[0].ParentCallID != "call_spawn_1" || c1[0].Task != "Audit auth middleware" || c1[0].Kind != core.SubagentKindNative || c1[0].Engine != "codex" || !c1[0].ReadOnly {
		t.Fatalf("unexpected initial snapshot: %+v", c1[0])
	}
	if c1[1].Status != "running" || c1[1].LatestStep != "grep auth.go" || c1[1].StepCount != 1 {
		t.Fatalf("unexpected running snapshot: %+v", c1[1])
	}
	last1 := c1[len(c1)-1]
	if last1.Status != "completed" || last1.Summary != "Auth middleware verified" {
		t.Fatalf("unexpected completed snapshot: %+v", last1)
	}
	for i := 1; i < len(c1); i++ {
		if c1[i].RunID != c1[0].RunID || c1[i].Revision <= c1[i-1].Revision {
			t.Fatalf("expected stable run_id and strictly increasing revision: %+v", c1)
		}
	}

	c2 := snapsByNative["thr_child_2"]
	if len(c2) != 1 || c2[0].Status != "failed" || c2[0].Error != "compile error" {
		t.Fatalf("expected trusted ThreadSpawnSubAgentSource to establish thr_child_2 failed snapshot, got %+v", c2)
	}
}

func TestCodexChildThreadNotificationsStrictIsolation(t *testing.T) {
	const script = `
import json, sys, threading, time

lock = threading.Lock()
tseq = 0
turn_seq = 0

def send(obj):
    with lock:
        sys.stdout.write(json.dumps(obj) + "\n")
        sys.stdout.flush()

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    m = msg.get("method", "")
    rid = msg.get("id")
    params = msg.get("params") or {}
    if m == "initialize":
        send({"id": rid, "result": {"userAgent": "mock-codex"}})
    elif m == "thread/start":
        tseq += 1
        send({"id": rid, "result": {"thread": {"id": f"thr_parent_{tseq}"}}})
    elif m == "thread/read":
        send({"id": rid, "result": {"thread": {"id": params.get("threadId", ""), "turns": []}}})
    elif m == "thread/unsubscribe":
        send({"id": rid, "result": {}})
    elif m == "turn/start":
        tid = params.get("threadId", "")
        turn_seq += 1
        turn_id = f"turn_{turn_seq}"
        send({"id": rid, "result": {"turn": {"id": turn_id, "status": "inProgress"}}})
        send({"method": "turn/started", "params": {"threadId": tid, "turn": {"id": turn_id}}})

        # Spawn child thread.
        send({
            "method": "item/completed",
            "params": {
                "threadId": tid,
                "turnId": turn_id,
                "item": {
                    "id": "call_spawn_iso",
                    "type": "collabAgentToolCall",
                    "tool": "spawnAgent",
                    "status": "completed",
                    "prompt": "Run diagnostics",
                    "senderThreadId": tid,
                    "receiverThreadIds": ["thr_child_iso"],
                    "agentsStates": {"thr_child_iso": {"status": "running", "message": None}}
                }
            }
        })

        # Interleaved child thread notifications on the same connection.
        send({"method": "turn/started", "params": {"threadId": "thr_child_iso", "turn": {"id": "child_turn_1"}}})
        send({
            "method": "item/started",
            "params": {
                "threadId": "thr_child_iso",
                "turnId": "child_turn_1",
                "item": {"id": "c_item_1", "type": "commandExecution", "command": "go test ./..."}
            }
        })
        send({
            "method": "item/completed",
            "params": {
                "threadId": "thr_child_iso",
                "turnId": "child_turn_1",
                "item": {"id": "c_item_1", "type": "commandExecution", "command": "go test ./...", "aggregatedOutput": "PASS", "exitCode": 0, "status": "completed"}
            }
        })
        send({
            "method": "item/agentMessage/delta",
            "params": {
                "threadId": "thr_child_iso",
                "turnId": "child_turn_1",
                "itemId": "c_msg_1",
                "delta": "CHILD_SECRET_DELTA"
            }
        })
        # Huge child token usage MUST NOT pollute parent usage baseline.
        send({
            "method": "thread/tokenUsage/updated",
            "params": {
                "threadId": "thr_child_iso",
                "tokenUsage": {
                    "total": {"totalTokens": 999999, "inputTokens": 900000, "outputTokens": 99999},
                    "last": {"totalTokens": 999999, "inputTokens": 900000, "outputTokens": 99999},
                    "modelContextWindow": 200000
                }
            }
        })
        # Child turn/completed MUST NOT terminate parent turn!
        send({
            "method": "turn/completed",
            "params": {"threadId": "thr_child_iso", "turn": {"id": "child_turn_1", "status": "completed"}}
        })

        # Parent continues emitting its own delta, usage, and completion AFTER child finishes.
        time.sleep(0.03)
        send({
            "method": "item/agentMessage/delta",
            "params": {"threadId": tid, "turnId": turn_id, "itemId": "p_msg_1", "delta": "PARENT_FINAL_ANSWER"}
        })
        send({
            "method": "thread/tokenUsage/updated",
            "params": {
                "threadId": tid,
                "tokenUsage": {
                    "total": {"totalTokens": 150, "inputTokens": 120, "outputTokens": 30},
                    "last": {"totalTokens": 150, "inputTokens": 120, "outputTokens": 30},
                    "modelContextWindow": 128000
                }
            }
        })
        send({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": turn_id, "status": "completed"}}})
`
	pyFile := writeTempScript(t, "fake_codex_child_iso.py", script)
	drv := &fakeCodexAppServerTestDriver{scriptPath: pyFile}
	pool := newCodexAppServerPool("codex-iso-test")
	defer func() { _ = pool.Close() }()

	h := newCodexAppServerHandle(drv, pool, worker.StartWorkerReq{SessionID: "sess_iso_parent"})
	defer func() { _ = h.Close() }()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "diagnose"}); err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}

	events, outcome := collectCodexAllEvents(t, h, 5*time.Second)
	if outcome != "completed" {
		t.Fatalf("expected parent completed, got %q", outcome)
	}

	var (
		parentDeltas    strings.Builder
		parentUsage     *usageEventPayload
		childEventTypes = make(map[core.EventType]int)
		childCompleted  bool
	)
	for _, ev := range events {
		switch ev.Type {
		case core.EventWorkerDelta:
			var p struct{ Delta string }
			_ = json.Unmarshal(ev.Payload, &p)
			parentDeltas.WriteString(p.Delta)
		case core.EventWorkerUsage:
			var u usageEventPayload
			if json.Unmarshal(ev.Payload, &u) == nil {
				parentUsage = &u
			}
		case core.EventSubagentEvent:
			var inner core.SubagentInnerEventPayload
			if err := json.Unmarshal(ev.Payload, &inner); err != nil {
				t.Fatalf("unmarshal inner: %v", err)
			}
			if inner.NativeID != "thr_child_iso" || inner.Engine != "codex" {
				t.Fatalf("unexpected inner metadata: %+v", inner)
			}
			childEventTypes[inner.InnerType]++
		case core.EventSubagentLifecycle:
			var snap core.SubagentLifecyclePayload
			if json.Unmarshal(ev.Payload, &snap) == nil && snap.NativeID == "thr_child_iso" && snap.Status == "completed" {
				childCompleted = true
			}
		}
	}

	if got := parentDeltas.String(); got != "PARENT_FINAL_ANSWER" {
		t.Fatalf("parent delta polluted or truncated: got %q, want %q", got, "PARENT_FINAL_ANSWER")
	}
	if parentUsage == nil {
		t.Fatalf("expected parent EventWorkerUsage")
	}
	if parentUsage.UncachedInput != 120 || parentUsage.Output != 30 {
		t.Fatalf("parent usage polluted by child tokens: %+v", parentUsage)
	}
	if childEventTypes[core.EventWorkerToolCall] != 1 || childEventTypes[core.EventWorkerToolResult] != 1 || childEventTypes[core.EventWorkerDelta] != 1 || childEventTypes[core.EventSystemNotice] != 1 {
		t.Fatalf("unexpected child inner event counts: %+v", childEventTypes)
	}
	if !childCompleted {
		t.Fatalf("expected child lifecycle transition to completed")
	}
}

func TestCodexAsyncChildThreadReadNonBlockingAndSingleFlight(t *testing.T) {
	dir := t.TempDir()
	rpcLog := filepath.Join(dir, "rpc.log")

	const script = `
import json, os, sys, threading, time

log_path = os.environ["MOCK_RPC_LOG"]
lock = threading.Lock()
tseq = 0
turn_seq = 0
read_count = 0

def log_rpc(entry):
    with lock:
        with open(log_path, "a") as f:
            f.write(entry + "\n")

def send(obj):
    with lock:
        sys.stdout.write(json.dumps(obj) + "\n")
        sys.stdout.flush()

def handle_slow_read(rid, tid):
    global read_count
    with lock:
        read_count += 1
        n = read_count
    log_rpc(f"thread/read:{tid}:{n}")
    # Deliberately sleep 450ms to verify readLoop & sibling sessions NEVER block!
    time.sleep(0.45)
    send({
        "id": rid,
        "result": {
            "thread": {
                "id": tid,
                "turns": [
                    {
                        "id": "ct_1",
                        "status": "completed",
                        "items": [
                            {"id": "ci_1", "type": "commandExecution", "command": "ls -la", "aggregatedOutput": "README.md", "exitCode": 0, "status": "completed"},
                            {"id": "ci_2", "type": "agentMessage", "text": "Backfilled child summary"}
                        ]
                    }
                ]
            }
        }
    })

def handle_parent_a_turn(tid, turn_id):
    send({"method": "turn/started", "params": {"threadId": tid, "turn": {"id": turn_id}}})
    send({
        "method": "item/completed",
        "params": {
            "threadId": tid,
            "turnId": turn_id,
            "item": {
                "id": "call_spawn_slow",
                "type": "collabAgentToolCall",
                "tool": "spawnAgent",
                "status": "completed",
                "prompt": "Slow child task",
                "senderThreadId": tid,
                "receiverThreadIds": ["thr_slow_child"],
                "agentsStates": {"thr_slow_child": {"status": "running", "message": None}}
            }
        }
    })
    # Keep parent A alive long enough for slow thread/read to finish.
    time.sleep(0.75)
    send({"method": "item/agentMessage/delta", "params": {"threadId": tid, "turnId": turn_id, "itemId": "pa_1", "delta": "parent-a-done"}})
    send({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": turn_id, "status": "completed"}}})

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    m = msg.get("method", "")
    rid = msg.get("id")
    params = msg.get("params") or {}
    if m == "initialize":
        send({"id": rid, "result": {"userAgent": "mock-codex"}})
    elif m == "thread/start":
        tseq += 1
        send({"id": rid, "result": {"thread": {"id": f"thr_sess_{tseq}"}}})
    elif m == "thread/resume":
        log_rpc(f"thread/resume:{params.get('threadId','')}")
        send({"id": rid, "error": {"code": -32000, "message": "resume must not be used for read-only child polling"}})
    elif m == "thread/read":
        tid = params.get("threadId", "")
        threading.Thread(target=handle_slow_read, args=(rid, tid), daemon=True).start()
    elif m == "thread/unsubscribe":
        send({"id": rid, "result": {}})
    elif m == "turn/start":
        tid = params.get("threadId", "")
        turn_seq += 1
        turn_id = f"turn_{turn_seq}"
        text = ""
        for blk in (params.get("input") or []):
            if blk.get("type") == "text":
                text += blk.get("text", "")
        send({"id": rid, "result": {"turn": {"id": turn_id, "status": "inProgress"}}})
        if "SLOW_CHILD" in text:
            threading.Thread(target=handle_parent_a_turn, args=(tid, turn_id), daemon=True).start()
        else:
            send({"method": "turn/started", "params": {"threadId": tid, "turn": {"id": turn_id}}})
            send({"method": "item/agentMessage/delta", "params": {"threadId": tid, "turnId": turn_id, "itemId": "pb_1", "delta": "fast-sibling-ok"}})
            send({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": turn_id, "status": "completed"}}})
`
	pyFile := writeTempScript(t, "fake_codex_slow_read.py", script)
	drv := &fakeCodexAppServerTestDriver{scriptPath: pyFile}
	pool := newCodexAppServerPool("codex-slow-read-test")
	defer func() { _ = pool.Close() }()

	env := []string{"MOCK_RPC_LOG=" + rpcLog}

	hA := newCodexAppServerHandle(drv, pool, worker.StartWorkerReq{SessionID: "sess_a", ExtraEnv: env})
	hA.childReadInterval = 40 * time.Millisecond
	defer func() { _ = hA.Close() }()

	hB := newCodexAppServerHandle(drv, pool, worker.StartWorkerReq{SessionID: "sess_b", ExtraEnv: env})
	defer func() { _ = hB.Close() }()

	if err := hA.Prompt(context.Background(), worker.PromptInput{Text: "SLOW_CHILD"}); err != nil {
		t.Fatalf("Prompt hA failed: %v", err)
	}

	// Wait until hA's slow thread/read is in flight (spawn lifecycle emitted), then run sibling hB.
	var aEvents []core.CanonicalEvent
	spawned := false
	spawnDeadline := time.After(3 * time.Second)
	for !spawned {
		select {
		case ev := <-hA.Events():
			aEvents = append(aEvents, ev)
			if ev.Type == core.EventSubagentLifecycle {
				spawned = true
			}
		case <-spawnDeadline:
			t.Fatalf("timed out waiting for hA spawn lifecycle")
		}
	}

	// Sibling session hB shares the exact same codexAppServerConn and MUST finish far faster than
	// the 450ms slow thread/read RPC (proving readLoop is never blocked by thread/read).
	bStart := time.Now()
	if err := hB.Prompt(context.Background(), worker.PromptInput{Text: "FAST_SIBLING"}); err != nil {
		t.Fatalf("Prompt hB failed: %v", err)
	}
	bEvents, bOutcome := collectCodexAllEvents(t, hB, 3*time.Second)
	bElapsed := time.Since(bStart)
	if bOutcome != "completed" {
		t.Fatalf("expected hB completed, got %q", bOutcome)
	}
	if bElapsed > 300*time.Millisecond {
		t.Fatalf("sibling session hB took %v (>300ms), indicating readLoop was blocked by slow thread/read", bElapsed)
	}
	var bText strings.Builder
	for _, ev := range bEvents {
		if ev.Type == core.EventWorkerDelta {
			var p struct{ Delta string }
			_ = json.Unmarshal(ev.Payload, &p)
			bText.WriteString(p.Delta)
		}
	}
	if bText.String() != "fast-sibling-ok" {
		t.Fatalf("unexpected hB output: %q", bText.String())
	}

	// Collect remaining events for hA.
	restA, aOutcome := collectCodexAllEvents(t, hA, 5*time.Second)
	aEvents = append(aEvents, restA...)
	if aOutcome != "completed" {
		t.Fatalf("expected hA completed, got %q", aOutcome)
	}

	var (
		toolCallCount   int
		toolResultCount int
		deltaCount      int
		gotBackfillSnap bool
	)
	for _, ev := range aEvents {
		switch ev.Type {
		case core.EventSubagentEvent:
			var inner core.SubagentInnerEventPayload
			if json.Unmarshal(ev.Payload, &inner) == nil && inner.NativeID == "thr_slow_child" {
				switch inner.InnerType {
				case core.EventWorkerToolCall:
					toolCallCount++
				case core.EventWorkerToolResult:
					toolResultCount++
				case core.EventWorkerDelta:
					deltaCount++
				}
			}
		case core.EventSubagentLifecycle:
			var snap core.SubagentLifecyclePayload
			if json.Unmarshal(ev.Payload, &snap) == nil && snap.NativeID == "thr_slow_child" {
				if snap.Status == "completed" && snap.Summary == "Backfilled child summary" && snap.StepCount == 1 {
					gotBackfillSnap = true
				}
			}
		}
	}
	if toolCallCount != 1 || toolResultCount != 1 || deltaCount != 1 {
		t.Fatalf("expected deduplicated backfilled items (1/1/1), got call=%d result=%d delta=%d", toolCallCount, toolResultCount, deltaCount)
	}
	if !gotBackfillSnap {
		t.Fatalf("expected completed lifecycle snapshot with backfilled summary and stepCount=1")
	}

	rawLog, _ := os.ReadFile(rpcLog)
	logStr := string(rawLog)
	if strings.Contains(logStr, "thread/resume:") {
		t.Fatalf("must NEVER call thread/resume as a read-only mount, log=%q", logStr)
	}
	// Single-flight: only 1 thread/read should have run while the first 450ms call was in flight
	// (and once completed, status became terminal so no further periodic reads were dispatched).
	readLines := 0
	for _, l := range strings.Split(strings.TrimSpace(logStr), "\n") {
		if strings.HasPrefix(l, "thread/read:thr_slow_child:") {
			readLines++
		}
	}
	if readLines != 1 {
		t.Fatalf("expected single-flight thread/read count == 1, got %d (log=%q)", readLines, logStr)
	}
}

func TestCodexChildThreadsCleanupOnCloseAndNeverUnsubscribesChild(t *testing.T) {
	dir := t.TempDir()
	unsubLog := filepath.Join(dir, "unsub.log")

	const script = `
import json, os, sys, threading

log_path = os.environ["MOCK_UNSUB_LOG"]
lock = threading.Lock()
tseq = 0

def send(obj):
    with lock:
        sys.stdout.write(json.dumps(obj) + "\n")
        sys.stdout.flush()

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    m = msg.get("method", "")
    rid = msg.get("id")
    params = msg.get("params") or {}
    if m == "initialize":
        send({"id": rid, "result": {"userAgent": "mock-codex"}})
    elif m == "thread/start":
        tseq += 1
        send({"id": rid, "result": {"thread": {"id": f"thr_parent_clean_{tseq}"}}})
    elif m == "thread/read":
        send({"id": rid, "result": {"thread": {"id": params.get("threadId", ""), "turns": []}}})
    elif m == "thread/unsubscribe":
        with lock:
            with open(log_path, "a") as f:
                f.write(params.get("threadId", "") + "\n")
        send({"id": rid, "result": {}})
    elif m == "turn/start":
        tid = params.get("threadId", "")
        send({"id": rid, "result": {"turn": {"id": "turn_1", "status": "inProgress"}}})
        send({"method": "turn/started", "params": {"threadId": tid, "turn": {"id": "turn_1"}}})
        send({
            "method": "item/completed",
            "params": {
                "threadId": tid,
                "turnId": "turn_1",
                "item": {
                    "id": "call_spawn_clean",
                    "type": "collabAgentToolCall",
                    "tool": "spawnAgent",
                    "status": "completed",
                    "prompt": "Cleanup test",
                    "senderThreadId": tid,
                    "receiverThreadIds": ["thr_child_cleanup"],
                    "agentsStates": {"thr_child_cleanup": {"status": "running", "message": None}}
                }
            }
        })
        send({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": "turn_1", "status": "completed"}}})
`
	pyFile := writeTempScript(t, "fake_codex_cleanup.py", script)
	drv := &fakeCodexAppServerTestDriver{scriptPath: pyFile}
	pool := newCodexAppServerPool("codex-cleanup-test")
	defer func() { _ = pool.Close() }()

	h := newCodexAppServerHandle(drv, pool, worker.StartWorkerReq{
		SessionID: "sess_cleanup",
		ExtraEnv:  []string{"MOCK_UNSUB_LOG=" + unsubLog},
	})

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "spawn"}); err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}
	_, outcome := collectCodexAllEvents(t, h, 5*time.Second)
	if outcome != "completed" {
		t.Fatalf("expected completed, got %q", outcome)
	}

	h.mu.Lock()
	conn := h.conn
	parentTID := h.threadID
	h.mu.Unlock()
	if conn == nil {
		t.Fatalf("expected live conn before Close")
	}
	if !conn.hasChildThread("thr_child_cleanup", h) {
		t.Fatalf("expected thr_child_cleanup registered in conn.childThreads before Close")
	}

	if err := h.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	if conn.hasChildThread("thr_child_cleanup", nil) {
		t.Fatalf("expected thr_child_cleanup unregistered from conn.childThreads after Close")
	}

	raw, _ := os.ReadFile(unsubLog)
	unsubList := strings.TrimSpace(string(raw))
	if !strings.Contains(unsubList, parentTID) {
		t.Fatalf("expected parent thread %q to be unsubscribed on Close, got %q", parentTID, unsubList)
	}
	if strings.Contains(unsubList, "thr_child_cleanup") {
		t.Fatalf("must NEVER call thread/unsubscribe on child thread, got %q", unsubList)
	}
	_ = fmt.Sprintf("verified cleanup for %s", parentTID)
}

func TestCodexQuarantineRejectsStaleReadAndUnregisteredChildNotPolled(t *testing.T) {
	pyFile := writeTempScript(t, "fake_codex_q.py", fakeCodexAppServerScript)
	drv := &fakeCodexAppServerTestDriver{scriptPath: pyFile}
	pool := newCodexAppServerPool("codex-quarantine-test")
	defer func() { _ = pool.Close() }()

	h := newCodexAppServerHandle(drv, pool, worker.StartWorkerReq{SessionID: "sess_q"})
	defer func() { _ = h.Close() }()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "init"}); err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}
	_, outcome := collectCodexAllEvents(t, h, 5*time.Second)
	if outcome != "completed" {
		t.Fatalf("expected completed, got %q", outcome)
	}

	h.mu.Lock()
	conn := h.conn
	parentTID := h.threadID
	// 1. An unregistered child state MUST NOT be dispatched by dispatchChildReads.
	unreg := h.newChildRunStateLocked("thr_unreg", "call_unreg", "pending reg", time.Now().UTC())
	h.childRunsByThread["thr_unreg"] = unreg
	h.mu.Unlock()

	h.dispatchChildReads(10 * time.Millisecond)
	h.mu.Lock()
	inFlight := unreg.readInFlight
	h.mu.Unlock()
	if inFlight {
		t.Fatalf("dispatchChildReads must NEVER poll a child before registerChildThread succeeds")
	}

	// 2. Register a real child thread, then quarantine the parent thread:
	// childThreads must be cleaned up and a stale state pointer must not mutate replacement state.
	if !conn.registerChildThread("thr_q_child", h) {
		t.Fatalf("expected registerChildThread to succeed")
	}
	h.mu.Lock()
	oldSt := h.newChildRunStateLocked("thr_q_child", "call_old", "old task", time.Now().UTC())
	oldSt.registered = true
	h.childRunsByThread["thr_q_child"] = oldSt
	h.mu.Unlock()

	h.quarantineThread(conn, parentTID)
	if conn.hasChildThread("thr_q_child", nil) {
		t.Fatalf("quarantineThread must unregister all owned child threads")
	}
	h.mu.Lock()
	_, stillOwned := h.childRunsByThread["thr_q_child"]
	h.mu.Unlock()
	if stillOwned {
		t.Fatalf("quarantineThread must clear childRunsByThread")
	}
}

func TestCodexChildThreadReadRefreshesParentLastEventTimestamp(t *testing.T) {
	script := `#!/usr/bin/env python3
import json, sys

def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    req = json.loads(line)
    m = req.get("method", "")
    rid = req.get("id")
    params = req.get("params") or {}
    if m == "initialize":
        send({"id": rid, "result": {"serverInfo": {"name": "fake-codex"}}})
    elif m == "thread/start":
        send({"id": rid, "result": {"thread": {"id": "thr_parent_hb"}}})
    elif m == "thread/read":
        send({
            "id": rid,
            "result": {
                "thread": {
                    "id": params.get("threadId", ""),
                    "turns": [{
                        "id": "turn_child_1",
                        "status": "running",
                        "items": [{
                            "id": "item_cmd_1",
                            "type": "commandExecution",
                            "status": "running",
                            "command": "go test ./..."
                        }]
                    }]
                }
            }
        })
    elif m == "turn/start":
        tid = params.get("threadId", "")
        send({"id": rid, "result": {"turn": {"id": "turn_1", "status": "inProgress"}}})
        send({"method": "turn/started", "params": {"threadId": tid, "turn": {"id": "turn_1"}}})
        send({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": "turn_1", "status": "completed"}}})
    elif rid is not None:
        send({"id": rid, "result": {}})
`
	pyFile := writeTempScript(t, "fake_codex_child_hb.py", script)
	drv := &fakeCodexAppServerTestDriver{scriptPath: pyFile}
	pool := newCodexAppServerPool("codex-child-hb-test")
	defer func() { _ = pool.Close() }()

	h := newCodexAppServerHandle(drv, pool, worker.StartWorkerReq{SessionID: "sess_codex_hb"})
	defer func() { _ = h.Close() }()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "init"}); err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}
	_, outcome := collectCodexAllEvents(t, h, 5*time.Second)
	if outcome != "completed" {
		t.Fatalf("expected completed, got %q", outcome)
	}

	h.mu.Lock()
	conn := h.conn
	st := h.newChildRunStateLocked("thr_child_hb", "call_hb", "Run tests", time.Now().UTC())
	st.registered = true
	h.childRunsByThread["thr_child_hb"] = st
	h.mu.Unlock()

	staleTS := time.Now().Add(-5 * time.Minute).UnixNano()
	h.lastEventUnixNs.Store(staleTS)

	h.childReadSem <- struct{}{}
	h.wg.Add(1)
	h.fetchCodexChildThreadRead(conn, "thr_child_hb", st)

	if got := h.lastEventUnixNs.Load(); got <= staleTS {
		t.Fatalf("expected fetchCodexChildThreadRead with child events to refresh lastEventUnixNs (> %d), got %d", staleTS, got)
	}
}
