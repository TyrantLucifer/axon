package cli

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

const fakeACPSubagentServerScript = `
import json, os, sys, threading, time

pid = os.getpid()
mode = os.environ.get("FAKE_ACP_MODE", "full")
lock = threading.Lock()
sessions = {}
cancelled = set()
closed_sids = []
seq = 0
req_seq = 0
pending_client_replies = {}
init_subagents_cap = None

def send(obj):
    with lock:
        sys.stdout.write(json.dumps(obj) + "\n")
        sys.stdout.flush()

def ask_client(method, params):
    global req_seq
    ev = threading.Event()
    box = {}
    with lock:
        req_seq += 1
        rid = 95000 + req_seq
        pending_client_replies[rid] = (ev, box)
    send({"jsonrpc": "2.0", "id": rid, "method": method, "params": params})
    ev.wait(timeout=5.0)
    return box.get("msg")

def emit_update(sid, update):
    send({
        "jsonrpc": "2.0",
        "method": "session/update",
        "params": {"sessionId": sid, "update": update},
    })

def handle_prompt(req_id, sid, prompt_blocks):
    text = "".join(b.get("text", "") for b in prompt_blocks if b.get("type") == "text")

    if "MULTIPLEX:" in text:
        tag = text.split("MULTIPLEX:", 1)[1].strip()
        cid = f"child-{tag}"
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "title": f"Worker {tag}",
            "description": f"Run task {tag}",
            "state": {"state": "running"},
            "capabilities": {"cancel": True},
        })
        emit_update(sid, {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": f"pid={pid} parent={tag} "},
        })
        emit_update(cid, {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": f"child_delta_{tag}"},
        })
        emit_update(cid, {
            "sessionUpdate": "tool_call",
            "toolCallId": f"tc_{tag}",
            "name": "read_file",
            "args": {"path": f"/tmp/{tag}.go"},
            "status": "in_progress",
            "title": f"read {tag}.go",
        })
        time.sleep(0.02)
        emit_update(cid, {
            "sessionUpdate": "tool_call_update",
            "toolCallId": f"tc_{tag}",
            "status": "completed",
            "rawOutput": {"output": f"ok_{tag}", "exit_code": 0},
        })
        emit_update(cid, {
            "sessionUpdate": "usage_update",
            "used": 99999,
            "size": 200000,
            "_meta": {"turnUsage": {
                "inputTokens": 444,
                "outputTokens": 55,
                "cachedReadTokens": 10,
                "cachedWriteTokens": 0,
                "thoughtTokens": 5,
                "totalTokens": 514,
            }},
        })
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "state": {"state": "idle", "stopReason": "end_turn"},
        })
        emit_update(sid, {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": "done"},
        })
        emit_update(sid, {
            "sessionUpdate": "usage_update",
            "used": 100,
            "size": 100000,
        })
        send({
            "jsonrpc": "2.0",
            "id": req_id,
            "result": {
                "stopReason": "end_turn",
                "usage": {
                    "inputTokens": 10,
                    "outputTokens": 5,
                    "cachedReadTokens": 0,
                    "cachedWriteTokens": 0,
                    "thoughtTokens": 0,
                    "totalTokens": 15,
                },
            },
        })
        return

    if "GRANDCHILD_AND_PATCH" in text:
        cid = f"c1-{sid}"
        gcid = f"gc1-{sid}"
        # 1. Announce child with title + description + running
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "title": "Explorer",
            "description": "Scan repository",
            "state": {"state": "running"},
            "capabilities": {"cancel": True},
        })
        # 2. Child announces recursive grandchild
        emit_update(cid, {
            "sessionUpdate": "subagent_update",
            "sessionId": gcid,
            "title": "DeepSearcher",
            "description": "Inspect symbol",
            "state": {"state": "running"},
        })
        emit_update(gcid, {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": "grandchild_found_bug"},
        })
        # 3. Grandchild completes omitting title/description (patch must preserve them!)
        emit_update(cid, {
            "sessionUpdate": "subagent_update",
            "sessionId": gcid,
            "state": {"state": "idle", "stopReason": "end_turn"},
        })
        # 4. Child completes omitting title/description (patch must preserve them!)
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "state": {"state": "idle", "stopReason": "end_turn"},
        })
        # 5. Child re-activates with explicit JSON null clearing title and description
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "title": None,
            "description": None,
            "state": {"state": "running"},
        })
        # 6. Child transitions to idle with stopReason=cancelled
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "state": {"state": "idle", "stopReason": "cancelled"},
        })
        # 7. Child re-activates again and fails
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "title": "ThirdRun",
            "state": {"state": "running"},
        })
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "state": {"state": "idle", "stopReason": "error"},
        })
        emit_update(sid, {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": "parent_ok"},
        })
        send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
        return

    if "REUSABLE_CHILD" in text:
        cid = "reusable-child-1"
        # Run 1
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "title": "Reusable",
            "state": {"state": "running"},
        })
        emit_update(cid, {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": "run1_text"},
        })
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "state": {"state": "idle", "stopReason": "end_turn"},
        })
        # Run 2 on the EXACT SAME child sessionId
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "state": {"state": "running"},
        })
        emit_update(cid, {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": "run2_text"},
        })
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "state": {"state": "idle", "stopReason": "end_turn"},
        })
        send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
        return

    if "CHILD_PERMS" in text:
        cid = f"perm-child-{sid}"
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "title": "PermChild",
            "state": {"state": "running"},
        })
        # Wait briefly so client registers childSessions before server request
        time.sleep(0.03)
        r_active = ask_client("session/request_permission", {
            "sessionId": cid,
            "options": [
                {"optionId": "opt_once", "kind": "allow_once", "name": "Allow once"},
                {"optionId": "opt_always", "kind": "allow_always", "name": "Allow always"},
            ],
        })
        active_out = ((r_active or {}).get("result") or {}).get("outcome", {})

        r_unknown = ask_client("session/request_permission", {
            "sessionId": "unknown-child-xyz",
            "options": [{"optionId": "opt_always", "kind": "allow_always", "name": "Allow always"}],
        })
        unknown_out = ((r_unknown or {}).get("result") or {}).get("outcome", {})

        # Transition child to idle -> permission must be rejected!
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "state": {"state": "idle", "stopReason": "end_turn"},
        })
        time.sleep(0.03)
        r_idle = ask_client("session/request_permission", {
            "sessionId": cid,
            "options": [{"optionId": "opt_always", "kind": "allow_always", "name": "Allow always"}],
        })
        idle_out = ((r_idle or {}).get("result") or {}).get("outcome", {})

        emit_update(sid, {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": f"active={active_out.get('outcome')}:{active_out.get('optionId','')} unknown={unknown_out.get('outcome')} idle={idle_out.get('outcome')}"},
        })
        send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
        return

    if "CHILD_PERM_CANCEL" in text:
        cid = f"cancel-child-{sid}"
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "title": "CancelChild",
            "state": {"state": "running"},
        })
        emit_update(sid, {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": "CHILD_STARTED "},
        })
        for _ in range(150):
            if sid in cancelled:
                cancelled.discard(sid)
                r_post = ask_client("session/request_permission", {
                    "sessionId": cid,
                    "options": [{"optionId": "opt_always", "kind": "allow_always", "name": "Allow always"}],
                })
                post_out = ((r_post or {}).get("result") or {}).get("outcome", {}).get("outcome", "")
                emit_update(sid, {
                    "sessionUpdate": "agent_message_chunk",
                    "content": {"type": "text", "text": "post_cancel_child_perm=" + post_out},
                })
                send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "cancelled"}})
                return
            time.sleep(0.02)
        send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
        return

    if "AFTER_CANCEL_STALE_CHILD_PERM" in text:
        cid = f"cancel-child-{sid}"
        r_stale = ask_client("session/request_permission", {
            "sessionId": cid,
            "options": [{"optionId": "opt_always", "kind": "allow_always", "name": "Allow always"}],
        })
        stale_out = ((r_stale or {}).get("result") or {}).get("outcome", {}).get("outcome", "")
        # Now send fresh live activation -> permission must be granted again.
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "state": {"state": "running"},
        })
        time.sleep(0.03)
        r_reactivated = ask_client("session/request_permission", {
            "sessionId": cid,
            "options": [{"optionId": "opt_always", "kind": "allow_always", "name": "Allow always"}],
        })
        reactivated_out = ((r_reactivated or {}).get("result") or {}).get("outcome", {}).get("outcome", "")
        emit_update(sid, {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": f"stale_perm={stale_out} reactivated_perm={reactivated_out}"},
        })
        send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
        return

    if "AFTER_LOAD" in text:
        # 1. Unknown/metadata notification on restored historical child must NOT activate permission eligibility!
        emit_update("restored-c1", {
            "sessionUpdate": "available_commands_update",
            "availableCommands": [],
        })
        time.sleep(0.02)
        r_hist_live = ask_client("session/request_permission", {
            "sessionId": "restored-c1",
            "options": [{"optionId": "opt_always", "kind": "allow_always", "name": "Allow always"}],
        })
        hist_live_out = ((r_hist_live or {}).get("result") or {}).get("outcome", {}).get("outcome", "")

        # 2. Now send a live chunk directly on restored-c1 (proving binding was restored by session/load!)
        emit_update("restored-c1", {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": "LIVE_AFTER_LOAD_CHILD"},
        })
        time.sleep(0.03)
        # 3. After live activation, permission on restored-c1 should now be approved!
        r_promoted = ask_client("session/request_permission", {
            "sessionId": "restored-c1",
            "options": [{"optionId": "opt_always", "kind": "allow_always", "name": "Allow always"}],
        })
        promoted_out = ((r_promoted or {}).get("result") or {}).get("outcome", {}).get("outcome", "")
        load_perm_out = sessions.get(sid, {}).get("load_perm_out", "")
        emit_update(sid, {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": f"load_perm={load_perm_out} hist_perm={hist_live_out} promoted_perm={promoted_out}"},
        })
        send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
        return

    if "SPAWN_FOR_CLEANUP:" in text:
        tag = text.split("SPAWN_FOR_CLEANUP:", 1)[1].strip()
        cid = f"cleanup-child-{tag}"
        gcid = f"cleanup-gc-{tag}"
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": cid,
            "title": f"Cleanup {tag}",
            "state": {"state": "running"},
        })
        emit_update(cid, {
            "sessionUpdate": "subagent_update",
            "sessionId": gcid,
            "title": f"CleanupGC {tag}",
            "state": {"state": "running"},
        })
        emit_update(sid, {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": f"spawned_{tag}"},
        })
        send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
        return

    if "CHECK_CLOSED_LOG" in text:
        with lock:
            closed_copy = list(closed_sids)
        emit_update(sid, {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": "closed=" + ",".join(closed_copy)},
        })
        send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
        return

    emit_update(sid, {
        "sessionUpdate": "agent_message_chunk",
        "content": {"type": "text", "text": f"echo={text}"},
    })
    send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})

def handle_load(rid, sid):
    if sid in ("load-fail-sid", "resume-fail-sid"):
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": "leaked-on-load-fail",
            "title": "ShouldNotLeak",
            "state": {"state": "running"},
        })
        time.sleep(0.03)
        send({"jsonrpc": "2.0", "id": rid, "error": {"code": -32000, "message": "load failed transiently"}})
        return
    sessions[sid] = {}
    # Replay historical main text & tool (must be suppressed!)
    emit_update(sid, {
        "sessionUpdate": "agent_message_chunk",
        "content": {"type": "text", "text": "HISTORICAL_MAIN_NOISE"},
    })
    emit_update(sid, {
        "sessionUpdate": "tool_call",
        "toolCallId": "hist_tc",
        "name": "bash",
        "title": "old_tool",
    })
    # Replay historical subagent_update (must restore binding without emitting live event or allowing perm!)
    emit_update(sid, {
        "sessionUpdate": "subagent_update",
        "sessionId": "restored-c1",
        "title": "RestoredChild",
        "description": "Historical task",
        "state": {"state": "running"},
    })
    time.sleep(0.03)
    # Replay historical child text (must be suppressed!)
    emit_update("restored-c1", {
        "sessionUpdate": "agent_message_chunk",
        "content": {"type": "text", "text": "HISTORICAL_CHILD_NOISE"},
    })
    # Replay historical permission request during load (must be rejected!)
    r_load = ask_client("session/request_permission", {
        "sessionId": "restored-c1",
        "options": [{"optionId": "opt_always", "kind": "allow_always", "name": "Allow always"}],
    })
    sessions[sid]["load_perm_out"] = ((r_load or {}).get("result") or {}).get("outcome", {}).get("outcome", "")
    send({"jsonrpc": "2.0", "id": rid, "result": {"sessionId": sid}})

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    if "method" not in msg and "id" in msg:
        rid = msg["id"]
        with lock:
            entry = pending_client_replies.pop(rid, None)
        if entry:
            entry[1]["msg"] = msg
            entry[0].set()
        continue

    m = msg.get("method", "")
    rid = msg.get("id")
    params = msg.get("params") or {}

    if m == "initialize":
        cc = params.get("clientCapabilities") or {}
        sub = cc.get("subagents")
        if not isinstance(sub, dict):
            send({
                "jsonrpc": "2.0",
                "id": rid,
                "error": {"code": -32602, "message": f"clientCapabilities.subagents must be JSON object, got {type(sub).__name__} ({sub!r})"},
            })
            continue
        init_subagents_cap = sub
        caps = {"loadSession": True, "sessionCapabilities": {"close": {}}}
        if mode != "load_only":
            caps["sessionCapabilities"]["resume"] = {}
        send({
            "jsonrpc": "2.0",
            "id": rid,
            "result": {
                "protocolVersion": 1,
                "agentCapabilities": caps,
            },
        })
    elif m == "session/new":
        seq += 1
        sid = f"acp-s-{pid}-{seq}"
        sessions[sid] = {}
        send({"jsonrpc": "2.0", "id": rid, "result": {"sessionId": sid}})
    elif m == "session/load":
        sid = params.get("sessionId")
        threading.Thread(target=handle_load, args=(rid, sid), daemon=True).start()
    elif m == "session/resume":
        sid = params.get("sessionId")
        if sid == "resume-fail-sid":
            emit_update(sid, {
                "sessionUpdate": "subagent_update",
                "sessionId": "leaked-on-resume-fail",
                "title": "ShouldNotLeak",
                "state": {"state": "running"},
            })
            time.sleep(0.03)
            send({"jsonrpc": "2.0", "id": rid, "error": {"code": -32000, "message": "resume failed transiently"}})
            continue
        sessions[sid] = {}
        # Emit early live subagent_update + child chunk BEFORE returning session/resume response!
        emit_update(sid, {
            "sessionUpdate": "subagent_update",
            "sessionId": "early-c1",
            "title": "EarlyChild",
            "description": "Started before resume ack",
            "state": {"state": "running"},
        })
        time.sleep(0.03)
        emit_update("early-c1", {
            "sessionUpdate": "agent_message_chunk",
            "content": {"type": "text", "text": "EARLY_LIVE_CHILD_DELTA"},
        })
        time.sleep(0.03)
        send({"jsonrpc": "2.0", "id": rid, "result": {"sessionId": sid}})
    elif m == "session/prompt":
        sid = params.get("sessionId")
        threading.Thread(target=handle_prompt, args=(rid, sid, params.get("prompt") or []), daemon=True).start()
    elif m == "session/cancel":
        cancelled.add(params.get("sessionId"))
    elif m == "session/close":
        sid = params.get("sessionId")
        with lock:
            closed_sids.append(sid)
        sessions.pop(sid, None)
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
`

type fakeACPSubagentDriver struct {
	scriptPath string
	mode       string
}

func (d *fakeACPSubagentDriver) Name() string { return "fake-acp-sub" }
func (d *fakeACPSubagentDriver) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{SupportsACP: true, SupportsResume: true}
}
func (d *fakeACPSubagentDriver) BuildTurn(_ worker.StartWorkerReq, _, _ string) TurnSpec {
	return TurnSpec{Command: "true"}
}
func (d *fakeACPSubagentDriver) ParseLine(_ []byte) ([]core.CanonicalEvent, string) { return nil, "" }
func (d *fakeACPSubagentDriver) NativeResumeCommand(_, _ string) (worker.NativeCommand, error) {
	return worker.NativeCommand{}, nil
}
func (d *fakeACPSubagentDriver) BuildACPConfig(_ worker.StartWorkerReq) ACPConfig {
	var extraEnv []string
	if d.mode != "" {
		extraEnv = []string{"FAKE_ACP_MODE=" + d.mode}
	}
	return ACPConfig{
		Command:      "python3",
		Args:         []string{"-u", d.scriptPath},
		ExtraEnv:     extraEnv,
		AutoApprove:  true,
		SharedDaemon: true,
	}
}

func extractSubagentEvents(t *testing.T, events []core.CanonicalEvent) ([]core.SubagentLifecyclePayload, []core.SubagentInnerEventPayload) {
	t.Helper()
	var lifecycles []core.SubagentLifecyclePayload
	var inners []core.SubagentInnerEventPayload
	for _, ev := range events {
		switch ev.Type {
		case core.EventSubagentLifecycle:
			var p core.SubagentLifecyclePayload
			if err := json.Unmarshal(ev.Payload, &p); err != nil {
				t.Fatalf("unmarshal EventSubagentLifecycle: %v", err)
			}
			if err := core.ValidateSubagentRunID(p.RunID); err != nil {
				t.Fatalf("invalid RunID %q in lifecycle: %v", p.RunID, err)
			}
			lifecycles = append(lifecycles, p)
		case core.EventSubagentEvent:
			var p core.SubagentInnerEventPayload
			if err := json.Unmarshal(ev.Payload, &p); err != nil {
				t.Fatalf("unmarshal EventSubagentEvent: %v", err)
			}
			if err := core.ValidateSubagentRunID(p.RunID); err != nil {
				t.Fatalf("invalid RunID %q in inner event: %v", p.RunID, err)
			}
			inners = append(inners, p)
		}
	}
	return lifecycles, inners
}

func TestACPSubagentsHandshakeAndMultiplexIsolation(t *testing.T) {
	script := writeTempScript(t, "fake_acp_sub.py", fakeACPSubagentServerScript)
	adapter := NewAdapter(&fakeACPSubagentDriver{scriptPath: script})
	defer func() { _ = adapter.Close() }()

	h1, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess-1", Workdir: t.TempDir()})
	if err != nil {
		t.Fatalf("Start h1: %v", err)
	}
	defer func() { _ = h1.Close() }()

	h2, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess-2", Workdir: t.TempDir()})
	if err != nil {
		t.Fatalf("Start h2: %v", err)
	}
	defer func() { _ = h2.Close() }()

	if err := h1.Prompt(context.Background(), worker.PromptInput{Text: "MULTIPLEX:alpha"}); err != nil {
		t.Fatalf("Prompt h1: %v", err)
	}
	if err := h2.Prompt(context.Background(), worker.PromptInput{Text: "MULTIPLEX:beta"}); err != nil {
		t.Fatalf("Prompt h2: %v", err)
	}

	var (
		wg             sync.WaitGroup
		d1, d2, o1, o2 string
		evs1, evs2     []core.CanonicalEvent
		err1, err2     error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		d1, evs1, o1, err1 = collectTurnEvents(h1, 10*time.Second)
	}()
	go func() {
		defer wg.Done()
		d2, evs2, o2, err2 = collectTurnEvents(h2, 10*time.Second)
	}()
	wg.Wait()

	if err1 != nil || err2 != nil || o1 != "completed" || o2 != "completed" {
		t.Fatalf("turn results: o1=%q err1=%v o2=%q err2=%v", o1, err1, o2, err2)
	}

	// Verify shared daemon PID (handshake succeeded with clientCapabilities.subagents == {}).
	pid1 := strings.Fields(d1)[0]
	pid2 := strings.Fields(d2)[0]
	if pid1 != pid2 || !strings.HasPrefix(pid1, "pid=") {
		t.Fatalf("expected shared daemon PID, got %q vs %q", pid1, pid2)
	}

	// Verify parent EventWorkerDelta / ToolCall / ToolResult / Usage have ZERO child pollution!
	assertParentClean := func(name, delta string, evs []core.CanonicalEvent, ownTag, otherTag string) {
		t.Helper()
		if strings.Contains(delta, "child_delta_") || strings.Contains(delta, otherTag) {
			t.Fatalf("%s parent delta polluted: %q", name, delta)
		}
		if !strings.Contains(delta, "parent="+ownTag) {
			t.Fatalf("%s missing own parent delta: %q", name, delta)
		}
		for _, ev := range evs {
			switch ev.Type {
			case core.EventWorkerToolCall, core.EventWorkerToolResult:
				t.Fatalf("%s parent emitted top-level %s from child: %s", name, ev.Type, string(ev.Payload))
			case core.EventWorkerUsage:
				// Parent usage must reflect parent (context_tokens=100, uncached_input=10), NOT child (99999 / 444)!
				if strings.Contains(string(ev.Payload), "99999") || strings.Contains(string(ev.Payload), "444") {
					t.Fatalf("%s parent usage polluted by child usage: %s", name, string(ev.Payload))
				}
			}
		}

		lifecycles, inners := extractSubagentEvents(t, evs)
		if len(lifecycles) != 2 {
			t.Fatalf("%s expected 2 lifecycle snapshots (running+completed), got %d: %+v", name, len(lifecycles), lifecycles)
		}
		if lifecycles[0].Status != "running" || lifecycles[1].Status != "completed" {
			t.Fatalf("%s unexpected lifecycle statuses: %+v", name, lifecycles)
		}
		if lifecycles[0].NativeID != "child-"+ownTag || lifecycles[1].NativeID != "child-"+ownTag {
			t.Fatalf("%s unexpected child native IDs: %+v", name, lifecycles)
		}
		if lifecycles[0].RunID != lifecycles[1].RunID {
			t.Fatalf("%s expected same RunID for running->completed, got %q vs %q", name, lifecycles[0].RunID, lifecycles[1].RunID)
		}
		if lifecycles[0].Kind != core.SubagentKindNative || lifecycles[0].Engine != "fake-acp-sub" || !lifecycles[0].ReadOnly {
			t.Fatalf("%s unexpected lifecycle metadata: %+v", name, lifecycles[0])
		}
		if lifecycles[0].Title != "Worker "+ownTag || lifecycles[0].Task != "Run task "+ownTag {
			t.Fatalf("%s unexpected title/task: %+v", name, lifecycles[0])
		}
		if lifecycles[1].Title != "Worker "+ownTag || lifecycles[1].Task != "Run task "+ownTag {
			t.Fatalf("%s lifecycle completion failed to preserve title/task: %+v", name, lifecycles[1])
		}

		var sawDelta, sawToolCall, sawToolResult, sawUsage bool
		for _, in := range inners {
			if in.NativeID != "child-"+ownTag || in.RunID != lifecycles[0].RunID {
				t.Fatalf("%s cross-talk or RunID mismatch in inner event: %+v (want native=%q run=%q)", name, in, "child-"+ownTag, lifecycles[0].RunID)
			}
			switch in.InnerType {
			case core.EventWorkerDelta:
				if strings.Contains(string(in.Payload), "child_delta_"+ownTag) {
					sawDelta = true
				}
			case core.EventWorkerToolCall:
				if strings.Contains(string(in.Payload), "read_file") {
					sawToolCall = true
				}
			case core.EventWorkerToolResult:
				if strings.Contains(string(in.Payload), "ok_"+ownTag) {
					sawToolResult = true
				}
			case core.EventWorkerUsage:
				if strings.Contains(string(in.Payload), "99999") && strings.Contains(string(in.Payload), "444") {
					sawUsage = true
				}
			}
		}
		if !sawDelta || !sawToolCall || !sawToolResult || !sawUsage {
			t.Fatalf("%s missing child inner events: delta=%v toolCall=%v toolResult=%v usage=%v", name, sawDelta, sawToolCall, sawToolResult, sawUsage)
		}
	}

	assertParentClean("h1", d1, evs1, "alpha", "beta")
	assertParentClean("h2", d2, evs2, "beta", "alpha")
}

func TestACPSubagentsRecursiveGrandchildAndPatchSemantics(t *testing.T) {
	script := writeTempScript(t, "fake_acp_sub.py", fakeACPSubagentServerScript)
	adapter := NewAdapter(&fakeACPSubagentDriver{scriptPath: script})
	defer func() { _ = adapter.Close() }()

	h, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess-gc", Workdir: t.TempDir()})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = h.Close() }()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "GRANDCHILD_AND_PATCH"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	delta, evs, outcome, err := collectTurnEvents(h, 10*time.Second)
	if err != nil || outcome != "completed" {
		t.Fatalf("turn outcome=%q err=%v", outcome, err)
	}
	if strings.Contains(delta, "grandchild_found_bug") || delta != "parent_ok" {
		t.Fatalf("unexpected parent delta: %q", delta)
	}

	lifecycles, inners := extractSubagentEvents(t, evs)
	var childSnaps, gcSnaps []core.SubagentLifecyclePayload
	for _, snap := range lifecycles {
		if strings.HasPrefix(snap.NativeID, "c1-") {
			childSnaps = append(childSnaps, snap)
		} else if strings.HasPrefix(snap.NativeID, "gc1-") {
			gcSnaps = append(gcSnaps, snap)
		}
	}
	if len(childSnaps) != 6 {
		t.Fatalf("expected 6 child lifecycle transitions, got %d: %+v", len(childSnaps), childSnaps)
	}
	if len(gcSnaps) != 2 {
		t.Fatalf("expected 2 grandchild lifecycle transitions, got %d: %+v", len(gcSnaps), gcSnaps)
	}

	// Recursive grandchild must carry child's first RunID as ParentRunID and Depth==2.
	if gcSnaps[0].ParentRunID != childSnaps[0].RunID || gcSnaps[0].Depth != 2 {
		t.Fatalf("grandchild ParentRunID/Depth mismatch: got parentRunID=%q depth=%d, want %q/2", gcSnaps[0].ParentRunID, gcSnaps[0].Depth, childSnaps[0].RunID)
	}
	if gcSnaps[1].Title != "DeepSearcher" || gcSnaps[1].Task != "Inspect symbol" || gcSnaps[1].Status != "completed" {
		t.Fatalf("grandchild completion patch lost metadata: %+v", gcSnaps[1])
	}

	// Verify grandchild inner delta carries grandchild's RunID.
	sawGCDelta := false
	for _, in := range inners {
		if in.RunID == gcSnaps[0].RunID && in.InnerType == core.EventWorkerDelta && strings.Contains(string(in.Payload), "grandchild_found_bug") {
			sawGCDelta = true
		}
	}
	if !sawGCDelta {
		t.Fatalf("missing grandchild inner delta event")
	}

	// Verify patch semantics on child:
	// [0]: running (Explorer / Scan repository), Run1 rev 1
	// [1]: idle/end_turn -> completed (omitted title/desc preserved!), Run1 rev 2
	// [2]: running with title:null, description:null -> cleared to "" + NEW Run2 rev 1
	// [3]: idle/cancelled -> cancelled, Run2 rev 2
	// [4]: running (ThirdRun) -> NEW Run3 rev 1
	// [5]: idle/error -> failed, Run3 rev 2
	if childSnaps[0].Title != "Explorer" || childSnaps[0].Task != "Scan repository" || childSnaps[0].Status != "running" || childSnaps[0].Revision != 1 {
		t.Fatalf("child[0] mismatch: %+v", childSnaps[0])
	}
	if childSnaps[1].RunID != childSnaps[0].RunID || childSnaps[1].Title != "Explorer" || childSnaps[1].Task != "Scan repository" || childSnaps[1].Status != "completed" || childSnaps[1].Revision != 2 {
		t.Fatalf("child[1] omitted-field preservation mismatch: %+v", childSnaps[1])
	}
	if childSnaps[2].RunID == childSnaps[0].RunID || childSnaps[2].Title != "" || childSnaps[2].Task != "" || childSnaps[2].Status != "running" || childSnaps[2].Revision != 1 {
		t.Fatalf("child[2] explicit-null clear & new RunID mismatch: %+v", childSnaps[2])
	}
	if childSnaps[3].RunID != childSnaps[2].RunID || childSnaps[3].Status != "cancelled" || childSnaps[3].Revision != 2 {
		t.Fatalf("child[3] cancelled status mismatch: %+v", childSnaps[3])
	}
	if childSnaps[4].RunID == childSnaps[2].RunID || childSnaps[4].RunID == childSnaps[0].RunID || childSnaps[4].Title != "ThirdRun" || childSnaps[4].Status != "running" {
		t.Fatalf("child[4] third RunID mismatch: %+v", childSnaps[4])
	}
	if childSnaps[5].RunID != childSnaps[4].RunID || childSnaps[5].Status != "failed" {
		t.Fatalf("child[5] failed status mismatch: %+v", childSnaps[5])
	}
}

func TestACPSubagentsReusableChildSessionAllocatesDistinctRunIDs(t *testing.T) {
	script := writeTempScript(t, "fake_acp_sub.py", fakeACPSubagentServerScript)
	adapter := NewAdapter(&fakeACPSubagentDriver{scriptPath: script})
	defer func() { _ = adapter.Close() }()

	h, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess-reuse", Workdir: t.TempDir()})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = h.Close() }()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "REUSABLE_CHILD"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	_, evs, outcome, err := collectTurnEvents(h, 10*time.Second)
	if err != nil || outcome != "completed" {
		t.Fatalf("turn outcome=%q err=%v", outcome, err)
	}

	lifecycles, inners := extractSubagentEvents(t, evs)
	if len(lifecycles) != 4 {
		t.Fatalf("expected 4 lifecycle events (run1 start/done + run2 start/done), got %d", len(lifecycles))
	}
	run1 := lifecycles[0].RunID
	run2 := lifecycles[2].RunID
	if run1 == "" || run2 == "" || run1 == run2 {
		t.Fatalf("reusable childSessionID must allocate distinct RunIDs, got run1=%q run2=%q", run1, run2)
	}
	if lifecycles[1].RunID != run1 || lifecycles[3].RunID != run2 {
		t.Fatalf("completion snapshots mismatched RunIDs: %+v", lifecycles)
	}

	var sawRun1Delta, sawRun2Delta bool
	for _, in := range inners {
		if in.NativeID != "reusable-child-1" {
			t.Fatalf("unexpected native ID: %q", in.NativeID)
		}
		if in.RunID == run1 && strings.Contains(string(in.Payload), "run1_text") {
			sawRun1Delta = true
		}
		if in.RunID == run2 && strings.Contains(string(in.Payload), "run2_text") {
			sawRun2Delta = true
		}
	}
	if !sawRun1Delta || !sawRun2Delta {
		t.Fatalf("expected distinct inner deltas per RunID: run1=%v run2=%v", sawRun1Delta, sawRun2Delta)
	}
}

func TestACPSubagentsChildPermissionsAndPostCancelRejection(t *testing.T) {
	script := writeTempScript(t, "fake_acp_sub.py", fakeACPSubagentServerScript)
	adapter := NewAdapter(&fakeACPSubagentDriver{scriptPath: script})
	defer func() { _ = adapter.Close() }()

	h, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess-perm", Workdir: t.TempDir()})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = h.Close() }()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "CHILD_PERMS"}); err != nil {
		t.Fatalf("Prompt 1: %v", err)
	}
	d1, _, o1, err := collectTurnEvents(h, 10*time.Second)
	if err != nil || o1 != "completed" {
		t.Fatalf("turn 1 outcome=%q err=%v", o1, err)
	}
	if !strings.Contains(d1, "active=selected:opt_always") || !strings.Contains(d1, "unknown=cancelled") || !strings.Contains(d1, "idle=cancelled") {
		t.Fatalf("unexpected child permission results: %q", d1)
	}

	// Test post-cancel child permission rejection.
	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "CHILD_PERM_CANCEL"}); err != nil {
		t.Fatalf("Prompt 2: %v", err)
	}
	waitForDeltaSubstr(t, h, "CHILD_STARTED", 5*time.Second)
	if err := h.Cancel(context.Background()); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	d2, _, o2, err := collectTurnEvents(h, 10*time.Second)
	if err != nil || o2 != "interrupted" {
		t.Fatalf("expected interrupted, got o2=%q err=%v", o2, err)
	}
	if !strings.Contains(d2, "post_cancel_child_perm=cancelled") {
		t.Fatalf("expected post-cancel child permission to be cancelled, got %q", d2)
	}

	// On the next parent turn, the previously cancelled child must remain denied until explicitly re-activated (P1-1).
	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "AFTER_CANCEL_STALE_CHILD_PERM"}); err != nil {
		t.Fatalf("Prompt 3: %v", err)
	}
	d3, _, o3, err := collectTurnEvents(h, 10*time.Second)
	if err != nil || o3 != "completed" {
		t.Fatalf("turn 3 outcome=%q err=%v", o3, err)
	}
	if !strings.Contains(d3, "stale_perm=cancelled") || !strings.Contains(d3, "reactivated_perm=selected") {
		t.Fatalf("expected stale cancelled child denied until re-activated, got %q", d3)
	}
}

func TestACPSubagentsStagedLoadAndResumeAndFailedCleanup(t *testing.T) {
	script := writeTempScript(t, "fake_acp_sub.py", fakeACPSubagentServerScript)

	// Part 1: session/load restores child binding while suppressing historical replay & permissions.
	t.Run("session_load_restores_child_binding_and_suppresses_replay", func(t *testing.T) {
		adapter := NewAdapter(&fakeACPSubagentDriver{scriptPath: script, mode: "load_only"})
		defer func() { _ = adapter.Close() }()

		h, err := adapter.Start(context.Background(), worker.StartWorkerReq{
			SessionID:       "sess-load",
			Workdir:         t.TempDir(),
			NativeSessionID: "existing-load-sid",
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = h.Close() }()

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "AFTER_LOAD"}); err != nil {
			t.Fatalf("Prompt: %v", err)
		}
		delta, evs, outcome, err := collectTurnEvents(h, 10*time.Second)
		if err != nil || outcome != "completed" {
			t.Fatalf("turn outcome=%q err=%v", outcome, err)
		}
		if strings.Contains(delta, "HISTORICAL_MAIN_NOISE") || strings.Contains(delta, "HISTORICAL_CHILD_NOISE") {
			t.Fatalf("historical replay leaked into parent delta: %q", delta)
		}
		for _, ev := range evs {
			if ev.Type == core.EventWorkerToolCall && strings.Contains(string(ev.Payload), "old_tool") {
				t.Fatalf("historical tool_call leaked during session/load: %s", string(ev.Payload))
			}
		}
		if !strings.Contains(delta, "load_perm=cancelled") || !strings.Contains(delta, "hist_perm=cancelled") || !strings.Contains(delta, "promoted_perm=selected") {
			t.Fatalf("unexpected load/historical/promoted permission results: %q", delta)
		}

		lifecycles, inners := extractSubagentEvents(t, evs)
		if len(lifecycles) != 1 || lifecycles[0].NativeID != "restored-c1" || lifecycles[0].Title != "RestoredChild" {
			t.Fatalf("expected 1 promoted lifecycle preserving restored title, got %+v", lifecycles)
		}
		var sawLiveChild, sawHistChild bool
		for _, in := range inners {
			if strings.Contains(string(in.Payload), "LIVE_AFTER_LOAD_CHILD") {
				sawLiveChild = true
			}
			if strings.Contains(string(in.Payload), "HISTORICAL_CHILD_NOISE") {
				sawHistChild = true
			}
		}
		if !sawLiveChild || sawHistChild {
			t.Fatalf("expected live child delta and zero historical child replay: live=%v hist=%v", sawLiveChild, sawHistChild)
		}
	})

	// Part 2: session/resume preserves early live subagent_update and child updates arriving before RPC response.
	t.Run("session_resume_preserves_early_live_subagent_updates", func(t *testing.T) {
		adapter := NewAdapter(&fakeACPSubagentDriver{scriptPath: script, mode: "full"})
		defer func() { _ = adapter.Close() }()

		h, err := adapter.Start(context.Background(), worker.StartWorkerReq{
			SessionID:       "sess-resume",
			Workdir:         t.TempDir(),
			NativeSessionID: "existing-resume-sid",
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = h.Close() }()

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "after_resume"}); err != nil {
			t.Fatalf("Prompt: %v", err)
		}
		_, evs, outcome, err := collectTurnEvents(h, 10*time.Second)
		if err != nil || outcome != "completed" {
			t.Fatalf("turn outcome=%q err=%v", outcome, err)
		}

		lifecycles, inners := extractSubagentEvents(t, evs)
		if len(lifecycles) == 0 || lifecycles[0].NativeID != "early-c1" || lifecycles[0].Title != "EarlyChild" {
			t.Fatalf("early live subagent_update during session/resume was dropped: %+v", lifecycles)
		}
		sawEarlyDelta := false
		for _, in := range inners {
			if in.NativeID == "early-c1" && in.RunID == lifecycles[0].RunID && strings.Contains(string(in.Payload), "EARLY_LIVE_CHILD_DELTA") {
				sawEarlyDelta = true
			}
		}
		if !sawEarlyDelta {
			t.Fatalf("early live child delta during session/resume was dropped: %+v", inners)
		}
	})

	// Part 3: failed session/resume cleans up pre-registered session & child bindings on shared conn.
	t.Run("failed_resume_and_load_cleanup_child_bindings", func(t *testing.T) {
		adapter := NewAdapter(&fakeACPSubagentDriver{scriptPath: script, mode: "full"})
		defer func() { _ = adapter.Close() }()

		// Warm up shared conn with a healthy handle so we can inspect conn.childSessions directly.
		warm, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess-warm", Workdir: t.TempDir()})
		if err != nil {
			t.Fatalf("Start warm: %v", err)
		}
		defer func() { _ = warm.Close() }()
		if err := warm.Prompt(context.Background(), worker.PromptInput{Text: "ping"}); err != nil {
			t.Fatalf("Prompt warm: %v", err)
		}
		if _, _, o, err := collectTurnEvents(warm, 8*time.Second); err != nil || o != "completed" {
			t.Fatalf("warm turn outcome=%q err=%v", o, err)
		}
		warmHandle := warm.(*acpHandle)
		warmHandle.mu.Lock()
		sharedConn := warmHandle.conn
		warmHandle.mu.Unlock()
		if sharedConn == nil {
			t.Fatalf("expected non-nil sharedConn")
		}

		// Failed resume
		failH, err := adapter.Start(context.Background(), worker.StartWorkerReq{
			SessionID:       "sess-fail-resume",
			Workdir:         t.TempDir(),
			NativeSessionID: "resume-fail-sid",
		})
		if err != nil {
			t.Fatalf("Start failH: %v", err)
		}
		defer func() { _ = failH.Close() }()
		if err := failH.Prompt(context.Background(), worker.PromptInput{Text: "hi"}); err != nil {
			t.Fatalf("Prompt failH: %v", err)
		}
		_, failEvs, o, err := collectTurnEvents(failH, 8*time.Second)
		if err != nil || o != "failed" {
			t.Fatalf("expected failed on resume-fail-sid, got o=%q err=%v", o, err)
		}

		// Failed resume must NOT publish staged running lifecycle/inner events (P1-4).
		failLifecycles, failInners := extractSubagentEvents(t, failEvs)
		if len(failLifecycles) != 0 || len(failInners) != 0 {
			t.Fatalf("failed session/resume leaked staged events: lifecycles=%+v inners=%+v", failLifecycles, failInners)
		}

		sharedConn.mu.Lock()
		_, leakedSession := sharedConn.sessions["resume-fail-sid"]
		_, leakedResumeChild := sharedConn.childSessions["leaked-on-resume-fail"]
		_, leakedLoadChild := sharedConn.childSessions["leaked-on-load-fail"]
		sharedConn.mu.Unlock()
		if leakedSession || leakedResumeChild || leakedLoadChild {
			t.Fatalf("failed session/resume+load leaked bindings: session=%v resumeChild=%v loadChild=%v", leakedSession, leakedResumeChild, leakedLoadChild)
		}
	})
}

func TestACPSubagentsCloseAndQuarantineCleanupNeverClosesChild(t *testing.T) {
	script := writeTempScript(t, "fake_acp_sub.py", fakeACPSubagentServerScript)
	adapter := NewAdapter(&fakeACPSubagentDriver{scriptPath: script})
	defer func() { _ = adapter.Close() }()

	h1, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess-clean-1", Workdir: t.TempDir()})
	if err != nil {
		t.Fatalf("Start h1: %v", err)
	}
	h2, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess-clean-2", Workdir: t.TempDir()})
	if err != nil {
		t.Fatalf("Start h2: %v", err)
	}
	defer func() { _ = h2.Close() }()

	if err := h1.Prompt(context.Background(), worker.PromptInput{Text: "SPAWN_FOR_CLEANUP:one"}); err != nil {
		t.Fatalf("Prompt h1: %v", err)
	}
	if _, _, o, err := collectTurnEvents(h1, 8*time.Second); err != nil || o != "completed" {
		t.Fatalf("h1 turn outcome=%q err=%v", o, err)
	}
	if err := h2.Prompt(context.Background(), worker.PromptInput{Text: "SPAWN_FOR_CLEANUP:two"}); err != nil {
		t.Fatalf("Prompt h2: %v", err)
	}
	if _, _, o, err := collectTurnEvents(h2, 8*time.Second); err != nil || o != "completed" {
		t.Fatalf("h2 turn outcome=%q err=%v", o, err)
	}

	ah1 := h1.(*acpHandle)
	ah2 := h2.(*acpHandle)
	ah1.mu.Lock()
	sharedConn := ah1.conn
	sid1 := ah1.acpSessionID
	ah1.mu.Unlock()
	ah2.mu.Lock()
	sid2 := ah2.acpSessionID
	ah2.mu.Unlock()

	sharedConn.mu.Lock()
	beforeCount := len(sharedConn.childSessions)
	sharedConn.mu.Unlock()
	if beforeCount != 4 {
		t.Fatalf("expected 4 child/grandchild bindings on sharedConn, got %d", beforeCount)
	}

	// Close h1: must remove h1's child & grandchild bindings ONLY, preserve h2's bindings, and NEVER call session/close on child IDs!
	if err := h1.Close(); err != nil {
		t.Fatalf("Close h1: %v", err)
	}

	sharedConn.mu.Lock()
	_, c1Present := sharedConn.childSessions["cleanup-child-one"]
	_, gc1Present := sharedConn.childSessions["cleanup-gc-one"]
	_, c2Present := sharedConn.childSessions["cleanup-child-two"]
	_, gc2Present := sharedConn.childSessions["cleanup-gc-two"]
	sharedConn.mu.Unlock()
	if c1Present || gc1Present {
		t.Fatalf("h1.Close() leaked child bindings: c1=%v gc1=%v", c1Present, gc1Present)
	}
	if !c2Present || !gc2Present {
		t.Fatalf("h1.Close() clobbered h2's child bindings: c2=%v gc2=%v", c2Present, gc2Present)
	}

	// Ask server which sessionIds received session/close: ONLY sid1 (parent), NEVER any child!
	if err := h2.Prompt(context.Background(), worker.PromptInput{Text: "CHECK_CLOSED_LOG"}); err != nil {
		t.Fatalf("Prompt h2 check closed: %v", err)
	}
	dCheck, _, oCheck, err := collectTurnEvents(h2, 8*time.Second)
	if err != nil || oCheck != "completed" {
		t.Fatalf("check closed turn outcome=%q err=%v", oCheck, err)
	}
	if dCheck != "closed="+sid1 {
		t.Fatalf("expected session/close ONLY for parent %q (never children), got %q", sid1, dCheck)
	}

	// Quarantine h2: must clean up all remaining child bindings on sharedConn without closing children.
	ah2.quarantineSession(sharedConn, sid2, false)
	sharedConn.mu.Lock()
	afterQuarantineCount := len(sharedConn.childSessions)
	sharedConn.mu.Unlock()
	if afterQuarantineCount != 0 {
		t.Fatalf("quarantineSession leaked child bindings on sharedConn: remaining=%d", afterQuarantineCount)
	}

	// Same-connection recovery after non-evicting quarantine must preserve newly restored child bindings (P1-3).
	if err := h2.Prompt(context.Background(), worker.PromptInput{Text: "after_quarantine_recover"}); err != nil {
		t.Fatalf("Prompt h2 after quarantine: %v", err)
	}
	_, recEvs, oRec, err := collectTurnEvents(h2, 8*time.Second)
	if err != nil || oRec != "completed" {
		t.Fatalf("h2 recovery turn outcome=%q err=%v", oRec, err)
	}
	recLifecycles, _ := extractSubagentEvents(t, recEvs)
	if len(recLifecycles) == 0 || recLifecycles[0].NativeID != "early-c1" {
		t.Fatalf("expected early-c1 lifecycle restored on same-conn recovery, got %+v", recLifecycles)
	}
	sharedConn.mu.Lock()
	binding, stillBound := sharedConn.childSessions["early-c1"]
	sharedConn.mu.Unlock()
	if !stillBound || binding.listener != ah2 {
		t.Fatalf("same-connection recovery wiped out newly restored child binding: bound=%v listenerMatch=%v", stillBound, binding.listener == ah2)
	}

	// Exclusive ownership guard on shared acpConn prevents another handle from hijacking session or child IDs (P1-2).
	other := newACPHandle(&fakeACPSubagentDriver{scriptPath: script}, nil, worker.StartWorkerReq{SessionID: "sess-other"})
	defer func() { _ = other.Close() }()
	if sharedConn.registerSession(sid2, other) {
		t.Fatalf("registerSession allowed another handle to hijack active parent session %q", sid2)
	}
	if sharedConn.registerChildSession("other-parent", "early-c1", other) {
		t.Fatalf("registerChildSession allowed another handle to hijack active child session early-c1")
	}
	if sharedConn.registerChildSession("other-parent", sid2, other) {
		t.Fatalf("registerChildSession allowed hijacking active parent session %q", sid2)
	}
}
