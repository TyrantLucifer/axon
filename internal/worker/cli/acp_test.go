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

const fakeACPServerScript = `
import json, os, sys, threading, time

pid = os.getpid()
lock = threading.Lock()
sessions = {}
cancelled = set()
seq = 0

def send(obj):
    with lock:
        sys.stdout.write(json.dumps(obj) + "\n")
        sys.stdout.flush()

pending_client_replies = {}
req_seq = 0

def ask_client(method, params):
    global req_seq
    ev = threading.Event()
    box = {}
    with lock:
        req_seq += 1
        rid = 90000 + req_seq
        pending_client_replies[rid] = (ev, box)
    send({"jsonrpc": "2.0", "id": rid, "method": method, "params": params})
    ev.wait(timeout=5.0)
    return box.get("msg")

def handle_prompt(req_id, sid, prompt_blocks):
    text = ""
    for b in prompt_blocks:
        if b.get("type") == "text":
            text += b.get("text", "")
    if "CRASH_NOW" in text:
        os._exit(2)
    if "ASK_PERM" in text:
        reply = ask_client("session/request_permission", {
            "sessionId": sid,
            "options": [
                {"optionId": "opt_once", "kind": "allow_once", "name": "Allow once"},
                {"optionId": "opt_always", "kind": "allow_always", "name": "Allow always"},
            ]
        })
        chosen = ((reply or {}).get("result") or {}).get("outcome", {}).get("optionId", "")
        send({
            "jsonrpc": "2.0",
            "method": "session/update",
            "params": {
                "sessionId": sid,
                "update": {
                    "sessionUpdate": "tool_call",
                    "toolCallId": "tc_perm",
                    "name": "run_command",
                    "args": {"CommandLine": "echo hi"},
                    "status": "in_progress",
                    "title": "echo hi"
                }
            }
        })
        send({
            "jsonrpc": "2.0",
            "method": "session/update",
            "params": {
                "sessionId": sid,
                "update": {
                    "sessionUpdate": "tool_call_update",
                    "toolCallId": "tc_perm",
                    "status": "completed",
                    "rawOutput": {"output": "perm=" + chosen, "exit_code": 0}
                }
            }
        })
    if "SLEEP_TURN" in text:
        send({
            "jsonrpc": "2.0",
            "method": "session/update",
            "params": {
                "sessionId": sid,
                "update": {
                    "sessionUpdate": "agent_message_chunk",
                    "content": {"type": "text", "text": "STARTED "}
                }
            }
        })
        for _ in range(100):
            if sid in cancelled:
                cancelled.discard(sid)
                # Verify permission request after cancellation is denied ("cancelled").
                reply = ask_client("session/request_permission", {
                    "sessionId": sid,
                    "options": [{"optionId": "opt_always", "kind": "allow_always", "name": "Allow always"}]
                })
                outcome = ((reply or {}).get("result") or {}).get("outcome", {}).get("outcome", "")
                send({
                    "jsonrpc": "2.0",
                    "method": "session/update",
                    "params": {
                        "sessionId": sid,
                        "update": {
                            "sessionUpdate": "agent_message_chunk",
                            "content": {"type": "text", "text": "post_cancel_perm=" + outcome}
                        }
                    }
                })
                send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "cancelled"}})
                return
            time.sleep(0.02)
    meta = sessions.get(sid, {})
    send({
        "jsonrpc": "2.0",
        "method": "session/update",
        "params": {
            "sessionId": sid,
            "update": {
                "sessionUpdate": "agent_message_chunk",
                "content": {"type": "text", "text": f"pid={pid} sid={sid} model={meta.get('model','')} thought={meta.get('thought','')} echo={text}"}
            }
        }
    })
    send({
        "jsonrpc": "2.0",
        "method": "session/update",
        "params": {
            "sessionId": sid,
            "update": {
                "sessionUpdate": "usage_update",
                "used": 1200,
                "size": 1000000
            }
        }
    })
    send({
        "jsonrpc": "2.0",
        "id": req_id,
        "result": {
            "stopReason": "end_turn",
            "usage": {
                "inputTokens": 1000,
                "outputTokens": 200,
                "cachedReadTokens": 300,
                "cachedWriteTokens": 0,
                "thoughtTokens": 50,
                "totalTokens": 1550
            }
        }
    })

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
        send({
            "jsonrpc": "2.0",
            "id": rid,
            "result": {
                "protocolVersion": 1,
                "agentCapabilities": {
                    "loadSession": True,
                    "promptCapabilities": {"image": True},
                    "sessionCapabilities": {"resume": {}, "close": {}, "additionalDirectories": {}}
                }
            }
        })
    elif m == "session/new":
        seq += 1
        sid = f"acp-sess-{pid}-{seq}"
        sessions[sid] = {"cwd": params.get("cwd"), "model": "", "thought": ""}
        send({
            "jsonrpc": "2.0",
            "id": rid,
            "result": {
                "sessionId": sid,
                "models": {"availableModels": [{"modelId": "gemini-2.5-pro", "name": "Gemini 2.5 Pro"}]},
                "configOptions": [
                    {"id": "model", "category": "model", "options": [{"value": "gemini-2.5-flash"}]},
                    {"id": "thought_level", "category": "thought_level", "options": [{"value": "high"}]}
                ]
            }
        })
    elif m == "session/resume":
        sid = params.get("sessionId")
        if sid == "transient-err-sid":
            send({"jsonrpc": "2.0", "id": rid, "error": {"code": -32000, "message": "backend temporarily unavailable"}})
            continue
        if sid == "expired-sid":
            send({"jsonrpc": "2.0", "id": rid, "error": {"code": -32004, "message": "session not found"}})
            continue
        sessions[sid] = {"cwd": params.get("cwd"), "model": "resumed", "thought": ""}
        send({"jsonrpc": "2.0", "id": rid, "result": {"sessionId": sid}})
    elif m == "session/load":
        sid = params.get("sessionId")
        if sid == "transient-err-sid":
            send({"jsonrpc": "2.0", "id": rid, "error": {"code": -32000, "message": "backend temporarily unavailable"}})
            continue
        if sid == "expired-sid":
            send({"jsonrpc": "2.0", "id": rid, "error": {"code": -32004, "message": "session not found"}})
            continue
        sessions[sid] = {"cwd": params.get("cwd"), "model": "loaded", "thought": ""}
        send({"jsonrpc": "2.0", "id": rid, "result": {"sessionId": sid}})
    elif m == "session/set_model":
        sid = params.get("sessionId")
        if sid in sessions:
            sessions[sid]["model"] = params.get("modelId", "")
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
    elif m == "session/set_config_option":
        sid = params.get("sessionId")
        if sid in sessions:
            if params.get("configId") == "thought_level":
                sessions[sid]["thought"] = params.get("value", "")
            elif params.get("configId") == "model":
                sessions[sid]["model"] = params.get("value", "")
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
    elif m == "session/prompt":
        sid = params.get("sessionId")
        t = threading.Thread(target=handle_prompt, args=(rid, sid, params.get("prompt") or []), daemon=True)
        t.start()
    elif m == "session/cancel":
        sid = params.get("sessionId")
        cancelled.add(sid)
    elif m == "session/close":
        sid = params.get("sessionId")
        sessions.pop(sid, None)
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
`

type fakeACPTestDriver struct {
	scriptPath string
}

func (d *fakeACPTestDriver) Name() string { return "fake-acp" }
func (d *fakeACPTestDriver) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{SupportsACP: true, SupportsResume: true}
}
func (d *fakeACPTestDriver) BuildTurn(_ worker.StartWorkerReq, _, _ string) TurnSpec {
	return TurnSpec{Command: "true"}
}
func (d *fakeACPTestDriver) ParseLine(_ []byte) ([]core.CanonicalEvent, string) { return nil, "" }
func (d *fakeACPTestDriver) NativeResumeCommand(_, _ string) (worker.NativeCommand, error) {
	return worker.NativeCommand{}, nil
}
func (d *fakeACPTestDriver) BuildACPConfig(_ worker.StartWorkerReq) ACPConfig {
	return ACPConfig{
		Command:      "python3",
		Args:         []string{"-u", d.scriptPath},
		AutoApprove:  true,
		SharedDaemon: true,
	}
}

func writeTempScript(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatalf("write script %s: %v", name, err)
	}
	return p
}

func collectTurnEvents(h worker.WorkerHandle, timeout time.Duration) (deltas string, events []core.CanonicalEvent, outcome string, err error) {
	var sb strings.Builder
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case ev, ok := <-h.Events():
			if !ok {
				return sb.String(), events, "", fmt.Errorf("events channel closed unexpectedly (deltas=%q, events=%d)", sb.String(), len(events))
			}
			events = append(events, ev)
			switch ev.Type {
			case core.EventWorkerDelta:
				var p struct {
					Delta string `json:"delta"`
				}
				_ = json.Unmarshal(ev.Payload, &p)
				sb.WriteString(p.Delta)
			case core.EventSystemNotice:
				var p struct {
					Outcome string `json:"outcome"`
				}
				_ = json.Unmarshal(ev.Payload, &p)
				if p.Outcome != "" {
					return sb.String(), events, p.Outcome, nil
				}
			}
		case <-timer.C:
			return sb.String(), events, "", fmt.Errorf("timed out waiting for turn terminal event (deltas=%q, events=%d)", sb.String(), len(events))
		}
	}
}

func waitForDeltaSubstr(t *testing.T, h worker.WorkerHandle, substr string, timeout time.Duration) {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var sb strings.Builder
	for {
		select {
		case ev, ok := <-h.Events():
			if !ok {
				t.Fatalf("events closed while waiting for %q (got %q)", substr, sb.String())
			}
			if ev.Type == core.EventWorkerDelta {
				var p struct {
					Delta string `json:"delta"`
				}
				_ = json.Unmarshal(ev.Payload, &p)
				sb.WriteString(p.Delta)
				if strings.Contains(sb.String(), substr) {
					return
				}
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for delta %q (got %q)", substr, sb.String())
		}
	}
}

func TestACPSharedDaemonMultiplexAndRichEvents(t *testing.T) {
	script := writeTempScript(t, "fake_acp.py", fakeACPServerScript)
	adapter := NewAdapter(&fakeACPTestDriver{scriptPath: script})
	defer func() { _ = adapter.Close() }()

	h1, err := adapter.Start(context.Background(), worker.StartWorkerReq{
		SessionID:     "s1",
		Workdir:       t.TempDir(),
		Model:         "gemini-2.5-pro",
		ThinkingLevel: "high",
	})
	if err != nil {
		t.Fatalf("Start h1: %v", err)
	}
	defer func() { _ = h1.Close() }()

	h2, err := adapter.Start(context.Background(), worker.StartWorkerReq{
		SessionID: "s2",
		Workdir:   t.TempDir(),
		Model:     "gemini-2.5-flash",
	})
	if err != nil {
		t.Fatalf("Start h2: %v", err)
	}
	defer func() { _ = h2.Close() }()

	if err := h1.Prompt(context.Background(), worker.PromptInput{Text: "ASK_PERM hello one"}); err != nil {
		t.Fatalf("Prompt h1: %v", err)
	}
	if err := h2.Prompt(context.Background(), worker.PromptInput{Text: "hello two"}); err != nil {
		t.Fatalf("Prompt h2: %v", err)
	}

	var (
		wg             sync.WaitGroup
		d1, d2, o1, o2 string
		evs1           []core.CanonicalEvent
		err1, err2     error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		d1, evs1, o1, err1 = collectTurnEvents(h1, 10*time.Second)
	}()
	go func() {
		defer wg.Done()
		d2, _, o2, err2 = collectTurnEvents(h2, 10*time.Second)
	}()
	wg.Wait()

	if err1 != nil || err2 != nil {
		t.Fatalf("turn collection errors: err1=%v err2=%v", err1, err2)
	}
	if o1 != "completed" || o2 != "completed" {
		t.Fatalf("expected both turns completed, got o1=%q o2=%q", o1, o2)
	}
	if !strings.Contains(d1, "model=gemini-2.5-pro") || !strings.Contains(d1, "thought=high") {
		t.Fatalf("expected model & thought configured on h1, got %q", d1)
	}
	if !strings.Contains(d2, "model=gemini-2.5-flash") {
		t.Fatalf("expected configOption model on h2, got %q", d2)
	}
	pid1 := strings.Fields(d1)[0]
	pid2 := strings.Fields(d2)[0]
	if pid1 != pid2 || !strings.HasPrefix(pid1, "pid=") {
		t.Fatalf("expected shared ACP daemon PID across concurrent sessions, got %q vs %q", pid1, pid2)
	}
	if h1.NativeSessionID() == "" || h2.NativeSessionID() == "" || h1.NativeSessionID() == h2.NativeSessionID() {
		t.Fatalf("expected distinct native session IDs, got %q and %q", h1.NativeSessionID(), h2.NativeSessionID())
	}

	var sawToolCall, sawToolResult, sawUsage bool
	for _, ev := range evs1 {
		switch ev.Type {
		case core.EventWorkerToolCall:
			sawToolCall = true
		case core.EventWorkerToolResult:
			if strings.Contains(string(ev.Payload), "perm=opt_always") {
				sawToolResult = true
			}
		case core.EventWorkerUsage:
			if strings.Contains(string(ev.Payload), `"context_tokens":1200`) && strings.Contains(string(ev.Payload), `"uncached_input":1000`) {
				sawUsage = true
			}
		}
	}
	if !sawToolCall || !sawToolResult || !sawUsage {
		t.Fatalf("missing expected ACP events: toolCall=%v toolResult=%v usage=%v (evs=%d)", sawToolCall, sawToolResult, sawUsage, len(evs1))
	}
}

func TestACPCancelWithoutKillingSharedDaemonAndRejectsPostCancelPerm(t *testing.T) {
	script := writeTempScript(t, "fake_acp.py", fakeACPServerScript)
	adapter := NewAdapter(&fakeACPTestDriver{scriptPath: script})
	defer func() { _ = adapter.Close() }()

	h, err := adapter.Start(context.Background(), worker.StartWorkerReq{
		SessionID: "s-cancel",
		Workdir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = h.Close() }()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "warm"}); err != nil {
		t.Fatalf("Prompt 1: %v", err)
	}
	d1, _, o1, err := collectTurnEvents(h, 8*time.Second)
	if err != nil || o1 != "completed" {
		t.Fatalf("turn 1 outcome=%q err=%v", o1, err)
	}
	pid1 := strings.Fields(d1)[0]

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "SLEEP_TURN"}); err != nil {
		t.Fatalf("Prompt 2: %v", err)
	}
	waitForDeltaSubstr(t, h, "STARTED", 5*time.Second)
	if err := h.Cancel(context.Background()); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	d2, _, o2, err := collectTurnEvents(h, 8*time.Second)
	if err != nil || o2 != "interrupted" {
		t.Fatalf("expected interrupted after session/cancel, got o2=%q err=%v", o2, err)
	}
	if !strings.Contains(d2, "post_cancel_perm=cancelled") {
		t.Fatalf("expected post-cancel permission request to be answered cancelled, got %q", d2)
	}

	// Next turn must reuse the EXACT same shared daemon PID.
	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "after-cancel"}); err != nil {
		t.Fatalf("Prompt 3: %v", err)
	}
	d3, _, o3, err := collectTurnEvents(h, 8*time.Second)
	if err != nil || o3 != "completed" {
		t.Fatalf("turn 3 outcome=%q err=%v", o3, err)
	}
	pid3 := strings.Fields(d3)[0]
	if pid1 != pid3 {
		t.Fatalf("expected shared ACP daemon PID preserved after cancel, got %q -> %q", pid1, pid3)
	}
}

func TestACPDaemonCrashFailsClosedResumesAndIgnoresStaleCallback(t *testing.T) {
	script := writeTempScript(t, "fake_acp.py", fakeACPServerScript)
	adapter := NewAdapter(&fakeACPTestDriver{scriptPath: script})
	defer func() { _ = adapter.Close() }()

	h, err := adapter.Start(context.Background(), worker.StartWorkerReq{
		SessionID: "s-crash",
		Workdir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = h.Close() }()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "first"}); err != nil {
		t.Fatalf("Prompt 1: %v", err)
	}
	d1, _, o1, err := collectTurnEvents(h, 8*time.Second)
	if err != nil || o1 != "completed" {
		t.Fatalf("turn 1 outcome=%q err=%v", o1, err)
	}
	origSID := h.NativeSessionID()
	pid1 := strings.Fields(d1)[0]

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "CRASH_NOW"}); err != nil {
		t.Fatalf("Prompt 2: %v", err)
	}
	_, _, o2, err := collectTurnEvents(h, 8*time.Second)
	if err != nil || o2 != "failed" {
		t.Fatalf("expected failed on ACP daemon crash, got o2=%q err=%v", o2, err)
	}

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "recover"}); err != nil {
		t.Fatalf("Prompt 3: %v", err)
	}
	d3, _, o3, err := collectTurnEvents(h, 8*time.Second)
	if err != nil || o3 != "completed" {
		t.Fatalf("turn 3 outcome=%q err=%v", o3, err)
	}
	pid3 := strings.Fields(d3)[0]
	if pid1 == pid3 {
		t.Fatalf("expected new daemon PID after crash, got same %q", pid3)
	}
	if !strings.Contains(d3, "sid="+origSID) || !strings.Contains(d3, "model=resumed") {
		t.Fatalf("expected session/resume of %q after crash, got %q", origSID, d3)
	}

	// Simulate a delayed stale onConnClosed callback from a previous connection — must NOT clear replacement conn.
	ah := h.(*acpHandle)
	staleConn := &acpConn{name: "stale"}
	ah.onConnClosed(staleConn, fmt.Errorf("stale close"))
	if ah.conn == nil || ah.acpSessionID != origSID {
		t.Fatalf("stale onConnClosed invalidated active replacement connection")
	}
}

func TestACPSessionResumeTransientErrorPreservesNativeIDAndExpiredFallsBack(t *testing.T) {
	script := writeTempScript(t, "fake_acp.py", fakeACPServerScript)
	adapter := NewAdapter(&fakeACPTestDriver{scriptPath: script})
	defer func() { _ = adapter.Close() }()

	// 1. Transient backend error on resume must fail turn AND preserve nativeID (never silently replace).
	h1, err := adapter.Start(context.Background(), worker.StartWorkerReq{
		SessionID:       "s-transient",
		Workdir:         t.TempDir(),
		NativeSessionID: "transient-err-sid",
	})
	if err != nil {
		t.Fatalf("Start h1: %v", err)
	}
	defer func() { _ = h1.Close() }()
	if err := h1.Prompt(context.Background(), worker.PromptInput{Text: "hi"}); err != nil {
		t.Fatalf("Prompt h1: %v", err)
	}
	_, _, o1, err := collectTurnEvents(h1, 8*time.Second)
	if err != nil || o1 != "failed" {
		t.Fatalf("expected failed on transient resume error, got o1=%q err=%v", o1, err)
	}
	if h1.NativeSessionID() != "transient-err-sid" {
		t.Fatalf("transient resume error clobbered native session id: got %q", h1.NativeSessionID())
	}

	// 2. Explicit not-found error falls back to session/new with visible notice.
	h2, err := adapter.Start(context.Background(), worker.StartWorkerReq{
		SessionID:       "s-expired",
		Workdir:         t.TempDir(),
		NativeSessionID: "expired-sid",
	})
	if err != nil {
		t.Fatalf("Start h2: %v", err)
	}
	defer func() { _ = h2.Close() }()
	if err := h2.Prompt(context.Background(), worker.PromptInput{Text: "hi"}); err != nil {
		t.Fatalf("Prompt h2: %v", err)
	}
	_, evs2, o2, err := collectTurnEvents(h2, 8*time.Second)
	if err != nil || o2 != "completed" {
		t.Fatalf("expected completed fallback on expired session, got o2=%q err=%v", o2, err)
	}
	if h2.NativeSessionID() == "" || h2.NativeSessionID() == "expired-sid" {
		t.Fatalf("expected fresh session id after expired fallback, got %q", h2.NativeSessionID())
	}
	sawFallbackNotice := false
	for _, ev := range evs2 {
		if ev.Type == core.EventSystemNotice && strings.Contains(string(ev.Payload), "已失效") {
			sawFallbackNotice = true
		}
	}
	if !sawFallbackNotice {
		t.Fatalf("expected visible fallback notice when expired session was replaced")
	}
}

func TestACPBlockedStdinClosesBoundedWithoutDeadlock(t *testing.T) {
	// Fake ACP server that handles initialize + session/new, then stops reading stdin completely.
	script := writeTempScript(t, "blocked_acp.py", `
import json, sys, time
for line in sys.stdin:
    msg = json.loads(line)
    m, rid = msg.get("method"), msg.get("id")
    if m == "initialize":
        sys.stdout.write(json.dumps({"jsonrpc":"2.0","id":rid,"result":{"protocolVersion":1,"agentCapabilities":{}}}) + "\n")
        sys.stdout.flush()
    elif m == "session/new":
        sys.stdout.write(json.dumps({"jsonrpc":"2.0","id":rid,"result":{"sessionId":"blocked-1"}}) + "\n")
        sys.stdout.flush()
        break
# Stop reading stdin forever so large prompts fill the OS pipe buffer.
time.sleep(60)
`)
	adapter := NewAdapter(&fakeACPTestDriver{scriptPath: script})
	h, err := adapter.Start(context.Background(), worker.StartWorkerReq{
		SessionID: "s-blocked",
		Workdir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	// Send a multi-megabyte prompt that fills pipe buffers.
	bigPrompt := strings.Repeat("X", 2*1024*1024)
	if err := h.Prompt(context.Background(), worker.PromptInput{Text: bigPrompt}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	time.Sleep(150 * time.Millisecond)

	start := time.Now()
	closeDone := make(chan struct{})
	go func() {
		_ = h.Close()
		_ = adapter.Close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
		if time.Since(start) > 4*time.Second {
			t.Fatalf("Close took too long on blocked stdin: %v", time.Since(start))
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("Close deadlocked on blocked stdin child")
	}
}

const fakeCodexAppServerScript = `
import json, os, sys, threading, time

pid = os.getpid()
lock = threading.Lock()
tseq = 0
turn_seq = 0
interrupted = set()
unsubscribed = []
thread_totals = {}
pending_replies = {}
req_seq = 0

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
        rid = 80000 + req_seq
        pending_replies[rid] = (ev, box)
    send({"id": rid, "method": method, "params": params})
    ev.wait(timeout=5.0)
    return box.get("msg")

def run_turn(tid, turn_id, text):
    send({"method": "turn/started", "params": {"threadId": tid, "turn": {"id": turn_id, "status": "inProgress"}}})
    if "CRASH_NOW" in text:
        os._exit(2)
    if "SLEEP_TURN" in text:
        send({"method": "item/agentMessage/delta", "params": {"threadId": tid, "turnId": turn_id, "itemId": "m_sleep", "delta": "STARTED "}})
        for _ in range(100):
            if turn_id in interrupted:
                interrupted.discard(turn_id)
                send({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": turn_id, "status": "interrupted"}}})
                return
            time.sleep(0.02)
    if "STALE_EVENT" in text:
        # Emit a stale delta + completion belonging to an unrelated turnId -> must be ignored!
        send({"method": "item/agentMessage/delta", "params": {"threadId": tid, "turnId": "turn-stale-999", "itemId": "m_stale", "delta": "STALE_NOISE"}})
        send({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": "turn-stale-999", "status": "failed", "error": {"message": "stale"}}}})
    if "ASK_APPROVAL" in text:
        reply = ask_client("item/commandExecution/requestApproval", {"threadId": tid, "turnId": turn_id})
        dec = ((reply or {}).get("result") or {}).get("decision", "")
        send({"method": "item/started", "params": {"threadId": tid, "turnId": turn_id, "item": {"id": "cmd_1", "type": "commandExecution", "command": "echo ok"}}})
        send({"method": "item/commandExecution/outputDelta", "params": {"threadId": tid, "turnId": turn_id, "itemId": "cmd_1", "delta": "dec=" + dec}})
        send({"method": "item/completed", "params": {"threadId": tid, "turnId": turn_id, "item": {"id": "cmd_1", "type": "commandExecution", "command": "echo ok", "aggregatedOutput": "dec=" + dec, "exitCode": 0, "status": "completed"}}})
    item_id = f"msg_{turn_id}"
    full = f"pid={pid} tid={tid} echo={text}"
    mid = len(full) // 2
    send({"method": "item/started", "params": {"threadId": tid, "turnId": turn_id, "item": {"id": item_id, "type": "agentMessage", "text": ""}}})
    send({"method": "item/agentMessage/delta", "params": {"threadId": tid, "turnId": turn_id, "itemId": item_id, "delta": full[:mid]}})
    send({"method": "item/agentMessage/delta", "params": {"threadId": tid, "turnId": turn_id, "itemId": item_id, "delta": full[mid:]}})
    send({"method": "item/completed", "params": {"threadId": tid, "turnId": turn_id, "item": {"id": item_id, "type": "agentMessage", "text": full}}})
    with lock:
        prev = thread_totals.get(tid, {"in": 0, "cache": 0, "out": 0, "reason": 0})
        cur = {
            "in": prev["in"] + 500,
            "cache": prev["cache"] + 200,
            "out": prev["out"] + 50,
            "reason": prev["reason"] + 10,
        }
        thread_totals[tid] = cur
    send({
        "method": "thread/tokenUsage/updated",
        "params": {
            "threadId": tid,
            "turnId": turn_id,
            "tokenUsage": {
                "total": {"totalTokens": cur["in"]+cur["out"], "inputTokens": cur["in"], "cachedInputTokens": cur["cache"], "cacheWriteInputTokens": 0, "outputTokens": cur["out"], "reasoningOutputTokens": cur["reason"]},
                "last": {"totalTokens": 550, "inputTokens": 500, "cachedInputTokens": 200, "cacheWriteInputTokens": 0, "outputTokens": 50, "reasoningOutputTokens": 10},
                "modelContextWindow": 258400
            }
        }
    })
    send({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": turn_id, "status": "completed"}}})

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    if "method" not in msg and "id" in msg:
        rid = msg["id"]
        with lock:
            entry = pending_replies.pop(rid, None)
        if entry:
            entry[1]["msg"] = msg
            entry[0].set()
        continue
    m = msg.get("method", "")
    rid = msg.get("id")
    params = msg.get("params") or {}
    if m == "initialize":
        send({"id": rid, "result": {"userAgent": "fake-codex"}})
    elif m == "initialized":
        pass
    elif m == "thread/start":
        tseq += 1
        tid = f"codex-thr-{pid}-{tseq}"
        thread_totals[tid] = {"in": 0, "cache": 0, "out": 0, "reason": 0}
        send({"id": rid, "result": {"thread": {"id": tid}}})
    elif m == "thread/resume":
        tid = params.get("threadId")
        if tid == "resumed-with-history":
            # Pre-seed 100,000 historical input tokens to test P1-7 resume baseline accounting!
            thread_totals[tid] = {"in": 100000, "cache": 80000, "out": 2000, "reason": 500}
        elif tid not in thread_totals:
            thread_totals[tid] = {"in": 0, "cache": 0, "out": 0, "reason": 0}
        send({"id": rid, "result": {"thread": {"id": tid}}})
    elif m == "thread/unsubscribe":
        unsubscribed.append(params.get("threadId"))
        send({"id": rid, "result": {"status": "unsubscribed"}})
    elif m == "turn/start":
        turn_seq += 1
        tid = params.get("threadId")
        turn_id = f"turn-{turn_seq}"
        text = "".join(b.get("text", "") for b in (params.get("input") or []) if b.get("type") == "text")
        send({"id": rid, "result": {"turn": {"id": turn_id, "status": "inProgress"}}})
        threading.Thread(target=run_turn, args=(tid, turn_id, text), daemon=True).start()
    elif m == "turn/interrupt":
        interrupted.add(params.get("turnId"))
        send({"id": rid, "result": {}})
`

type fakeCodexAppServerTestDriver struct {
	scriptPath string
}

func (d *fakeCodexAppServerTestDriver) Name() string { return "codex" }
func (d *fakeCodexAppServerTestDriver) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{SupportsResume: true}
}
func (d *fakeCodexAppServerTestDriver) BuildTurn(_ worker.StartWorkerReq, _, _ string) TurnSpec {
	return TurnSpec{Command: "true"}
}
func (d *fakeCodexAppServerTestDriver) ParseLine(_ []byte) ([]core.CanonicalEvent, string) {
	return nil, ""
}
func (d *fakeCodexAppServerTestDriver) NativeResumeCommand(_, _ string) (worker.NativeCommand, error) {
	return worker.NativeCommand{}, nil
}
func (d *fakeCodexAppServerTestDriver) BuildAppServerConfig(_ worker.StartWorkerReq) CodexAppServerConfig {
	return CodexAppServerConfig{
		Command:      "python3",
		Args:         []string{"-u", d.scriptPath},
		SharedDaemon: true,
	}
}
func (d *fakeCodexAppServerTestDriver) PreferAppServer() bool { return true }

func TestCodexAppServerMultiplexDeltasStaleTurnAndResumeBaseline(t *testing.T) {
	script := writeTempScript(t, "fake_codex.py", fakeCodexAppServerScript)
	adapter := NewAdapter(&fakeCodexAppServerTestDriver{scriptPath: script})
	defer func() { _ = adapter.Close() }()

	h1, err := adapter.Start(context.Background(), worker.StartWorkerReq{
		SessionID:     "cs1",
		Workdir:       t.TempDir(),
		ExtraDirs:     []string{t.TempDir()},
		Model:         "gpt-5.4",
		ThinkingLevel: "high",
	})
	if err != nil {
		t.Fatalf("Start h1: %v", err)
	}
	defer func() { _ = h1.Close() }()

	h2, err := adapter.Start(context.Background(), worker.StartWorkerReq{
		SessionID: "cs2",
		Workdir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start h2: %v", err)
	}
	defer func() { _ = h2.Close() }()

	if err := h1.Prompt(context.Background(), worker.PromptInput{Text: "ASK_APPROVAL STALE_EVENT hello codex"}); err != nil {
		t.Fatalf("Prompt h1: %v", err)
	}
	if err := h2.Prompt(context.Background(), worker.PromptInput{Text: "second thread"}); err != nil {
		t.Fatalf("Prompt h2: %v", err)
	}

	d1, evs1, o1, err1 := collectTurnEvents(h1, 10*time.Second)
	d2, _, o2, err2 := collectTurnEvents(h2, 10*time.Second)
	if err1 != nil || err2 != nil || o1 != "completed" || o2 != "completed" {
		t.Fatalf("expected both completed, got o1=%q(%v) o2=%q(%v)", o1, err1, o2, err2)
	}
	if strings.Contains(d1, "STALE_NOISE") {
		t.Fatalf("stale turnId notification contaminated active turn: %q", d1)
	}
	expectedSub := fmt.Sprintf("tid=%s echo=ASK_APPROVAL STALE_EVENT hello codex", h1.NativeSessionID())
	if strings.Count(d1, expectedSub) != 1 {
		t.Fatalf("expected single non-duplicated delta containing %q, got %q", expectedSub, d1)
	}
	pid1 := strings.Fields(d1)[0]
	pid2 := strings.Fields(d2)[0]
	if pid1 != pid2 {
		t.Fatalf("expected shared codex app-server PID, got %q vs %q", pid1, pid2)
	}
	var sawToolResult, sawUsage bool
	for _, ev := range evs1 {
		if ev.Type == core.EventWorkerToolResult && strings.Contains(string(ev.Payload), "dec=accept") {
			sawToolResult = true
		}
		if ev.Type == core.EventWorkerUsage && strings.Contains(string(ev.Payload), `"context_window":258400`) && strings.Contains(string(ev.Payload), `"uncached_input":300`) {
			sawUsage = true
		}
	}
	if !sawToolResult || !sawUsage {
		t.Fatalf("expected codex approval tool result and usage event (toolResult=%v usage=%v)", sawToolResult, sawUsage)
	}

	// P1-7: Resuming a thread with 100,000 historical tokens must ONLY bill the new turn's 300 uncached + 200 cached!
	hRes, err := adapter.Start(context.Background(), worker.StartWorkerReq{
		SessionID:       "cs-resumed",
		Workdir:         t.TempDir(),
		NativeSessionID: "resumed-with-history",
	})
	if err != nil {
		t.Fatalf("Start hRes: %v", err)
	}
	defer func() { _ = hRes.Close() }()
	if err := hRes.Prompt(context.Background(), worker.PromptInput{Text: "after resume"}); err != nil {
		t.Fatalf("Prompt hRes: %v", err)
	}
	_, evsRes, oRes, err := collectTurnEvents(hRes, 8*time.Second)
	if err != nil || oRes != "completed" {
		t.Fatalf("resumed turn outcome=%q err=%v", oRes, err)
	}
	var gotResUsage usageEventPayload
	for _, ev := range evsRes {
		if ev.Type == core.EventWorkerUsage {
			_ = json.Unmarshal(ev.Payload, &gotResUsage)
		}
	}
	if gotResUsage.UncachedInput != 300 || gotResUsage.CacheRead != 200 || gotResUsage.Output != 50 {
		t.Fatalf("resumed thread overcounted historical tokens: got %+v (want uncached=300 cacheRead=200 output=50)", gotResUsage)
	}

	// Cancel via turn/interrupt synchronized on STARTED delta without killing shared app-server.
	if err := h1.Prompt(context.Background(), worker.PromptInput{Text: "SLEEP_TURN"}); err != nil {
		t.Fatalf("Prompt interrupt: %v", err)
	}
	waitForDeltaSubstr(t, h1, "STARTED", 5*time.Second)
	if err := h1.Cancel(context.Background()); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	_, _, oInt, err := collectTurnEvents(h1, 8*time.Second)
	if err != nil || oInt != "interrupted" {
		t.Fatalf("expected interrupted, got oInt=%q err=%v", oInt, err)
	}

	// Crash mid-turn -> fail-closed -> next turn auto-restarts and resumes thread.
	origTID := h1.NativeSessionID()
	if err := h1.Prompt(context.Background(), worker.PromptInput{Text: "CRASH_NOW"}); err != nil {
		t.Fatalf("Prompt crash: %v", err)
	}
	_, _, oCrash, err := collectTurnEvents(h1, 8*time.Second)
	if err != nil || oCrash != "failed" {
		t.Fatalf("expected failed on crash, got oCrash=%q err=%v", oCrash, err)
	}
	if err := h1.Prompt(context.Background(), worker.PromptInput{Text: "resumed ok"}); err != nil {
		t.Fatalf("Prompt resume: %v", err)
	}
	dRes, _, oRes2, err := collectTurnEvents(h1, 8*time.Second)
	if err != nil || oRes2 != "completed" || !strings.Contains(dRes, "tid="+origTID) {
		t.Fatalf("expected thread/resume of %q, got outcome=%q err=%v delta=%q", origTID, oRes2, err, dRes)
	}
}

func TestCodexAppServerCloseRaceStress(t *testing.T) {
	// P0-2 regression: repeatedly race completion, crash, cancellation, and Close() under -race.
	script := writeTempScript(t, "fake_codex.py", fakeCodexAppServerScript)
	adapter := NewAdapter(&fakeCodexAppServerTestDriver{scriptPath: script})
	defer func() { _ = adapter.Close() }()

	for i := 0; i < 12; i++ {
		h, err := adapter.Start(context.Background(), worker.StartWorkerReq{
			SessionID: fmt.Sprintf("race-%d", i),
			Workdir:   t.TempDir(),
		})
		if err != nil {
			t.Fatalf("Start %d: %v", i, err)
		}
		prompt := "fast turn"
		if i%3 == 1 {
			prompt = "SLEEP_TURN"
		}
		_ = h.Prompt(context.Background(), worker.PromptInput{Text: prompt})
		go func() {
			time.Sleep(time.Duration(i%4) * 5 * time.Millisecond)
			_ = h.Cancel(context.Background())
		}()
		time.Sleep(time.Duration((i+1)%5) * 5 * time.Millisecond)
		if err := h.Close(); err != nil {
			t.Fatalf("Close %d: %v", i, err)
		}
	}
}

func TestPiRPCProviderFailureRetryAndRollbackEnvToggles(t *testing.T) {
	d := &PiDriver{Binary: "pi"}

	payload, err := d.EncodeStreamPrompt("hello pi", worker.StartWorkerReq{})
	if err != nil {
		t.Fatalf("EncodeStreamPrompt: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(payload)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"get_state"`) || !strings.Contains(lines[1], `"prompt"`) {
		t.Fatalf("unexpected pi rpc prompt lines: %q", string(payload))
	}

	_, sid := d.ParseLine([]byte(`{"type":"response","command":"get_state","success":true,"data":{"sessionId":"pi-uuid-42"}}`))
	if sid != "pi-uuid-42" {
		t.Fatalf("expected sessionId from get_state response, got %q", sid)
	}

	errEvs, _ := d.ParseLine([]byte(`{"type":"response","command":"prompt","success":false,"error":"busy"}`))
	if len(errEvs) != 1 || classifyNoticeOutcome(errEvs[0].Payload) != "failed" {
		t.Fatalf("expected failed outcome on prompt rejection, got %+v", errEvs)
	}

	// P1-9: transient retry (willRetry: true) must NOT fail turn; exhausted error (willRetry: false)
	// records pending_error so streamHandle/turnHandle upgrade final agent_settled to failed.
	retryEvs, _ := d.ParseLine([]byte(`{"type":"agent_end","willRetry":true,"messages":[{"role":"assistant","stopReason":"error","errorMessage":"429 rate limit"}]}`))
	if len(retryEvs) != 0 {
		t.Fatalf("expected transient willRetry=true error to emit 0 terminal events, got %+v", retryEvs)
	}
	finalErrEvs, _ := d.ParseLine([]byte(`{"type":"agent_end","willRetry":false,"messages":[{"role":"assistant","stopReason":"error","errorMessage":"invalid api key"}]}`))
	if len(finalErrEvs) != 1 || !strings.Contains(extractPendingNoticeError(finalErrEvs[0].Payload), "invalid api key") {
		t.Fatalf("expected pending_error notice on terminal provider error, got %+v", finalErrEvs)
	}

	// P1-8 strictness: generic errors must NOT trigger session replacement fallback.
	if isNotFoundSessionError(fmt.Errorf("model not found")) || isNotFoundSessionError(fmt.Errorf("working directory does not exist")) {
		t.Fatalf("isNotFoundSessionError must not match unrelated model/workdir errors")
	}
	if !isNotFoundSessionError(fmt.Errorf("no rollout found for thread id 123")) || !isNotFoundSessionError(fmt.Errorf("session not found")) {
		t.Fatalf("isNotFoundSessionError must match genuine session/rollout not-found errors")
	}

	abortEvs, _ := d.ParseLine([]byte(`{"type":"agent_settled","aborted":true}`))
	if len(abortEvs) != 1 || classifyNoticeOutcome(abortEvs[0].Payload) != "interrupted" {
		t.Fatalf("expected interrupted outcome on aborted agent_settled, got %+v", abortEvs)
	}

	reply := d.BuildStreamControlReply([]byte(`{"type":"extension_ui_request","id":"ui-1","method":"confirm","title":"Approve?"}`))
	if !strings.Contains(string(reply), `"extension_ui_response"`) || !strings.Contains(string(reply), `"cancelled":true`) {
		t.Fatalf("unexpected extension_ui_response reply: %q", string(reply))
	}

	// Verify protocol env toggles select the expected handle implementation.
	geminiAdapter := NewGeminiAdapter("gemini")
	defer func() { _ = geminiAdapter.Close() }()
	t.Setenv("AXON_GEMINI_PROTOCOL", "")
	hGeminiStream, _ := geminiAdapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "t1"})
	if _, ok := hGeminiStream.(*turnHandle); !ok {
		t.Fatalf("expected default Gemini handle to be *turnHandle, got %T", hGeminiStream)
	}
	_ = hGeminiStream.Close()

	t.Setenv("AXON_GEMINI_PROTOCOL", "acp")
	hGeminiACP, _ := geminiAdapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "t2"})
	if _, ok := hGeminiACP.(*acpHandle); !ok {
		t.Fatalf("expected AXON_GEMINI_PROTOCOL=acp to select *acpHandle, got %T", hGeminiACP)
	}
	_ = hGeminiACP.Close()

	codexAdapter := NewCodexAdapter("codex")
	defer func() { _ = codexAdapter.Close() }()
	hCodexApp, _ := codexAdapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "t3"})
	if _, ok := hCodexApp.(*codexAppServerHandle); !ok {
		t.Fatalf("expected default Codex handle to be *codexAppServerHandle, got %T", hCodexApp)
	}
	_ = hCodexApp.Close()

	t.Setenv("AXON_CODEX_PROTOCOL", "exec")
	hCodexExec, _ := codexAdapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "t4"})
	if _, ok := hCodexExec.(*turnHandle); !ok {
		t.Fatalf("expected AXON_CODEX_PROTOCOL=exec to select *turnHandle, got %T", hCodexExec)
	}
	_ = hCodexExec.Close()

	piAdapter := NewPiAdapter("pi")
	hPiRPC, _ := piAdapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "t5"})
	if _, ok := hPiRPC.(*streamHandle); !ok {
		t.Fatalf("expected default Pi handle to be *streamHandle, got %T", hPiRPC)
	}
	_ = hPiRPC.Close()

	t.Setenv("AXON_PI_PROTOCOL", "json")
	hPiJSON, _ := piAdapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "t6"})
	if _, ok := hPiJSON.(*turnHandle); !ok {
		t.Fatalf("expected AXON_PI_PROTOCOL=json to select *turnHandle, got %T", hPiJSON)
	}
	_ = hPiJSON.Close()
}

func TestACPHandleRetriesExecutorModelFailureAndEmitsResumeProgress(t *testing.T) {
	script := `
import json, sys, time

def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()

prompt_calls = 0
models_by_sid = {}
sid_seq = 0

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    m = msg.get("method", "")
    rid = msg.get("id")
    params = msg.get("params") or {}
    if m == "initialize":
        send({
            "jsonrpc": "2.0", "id": rid,
            "result": {
                "protocolVersion": 1,
                "agentCapabilities": {
                    "loadSession": True,
                    "sessionCapabilities": {"resume": {}, "close": {}}
                }
            }
        })
    elif m in ("session/resume", "session/load", "session/new"):
        time.sleep(0.06)
        sid_seq += 1
        sid = params.get("sessionId") or f"s-{sid_seq}"
        models_by_sid[sid] = "MODEL_PLACEHOLDER_M532"
        send({
            "jsonrpc": "2.0", "id": rid,
            "result": {
                "sessionId": sid,
                "models": {
                    "currentModelId": "MODEL_PLACEHOLDER_M532",
                    "availableModels": [
                        {"modelId": "gemini-2.5-pro", "name": "Gemini 2.5 Pro"}
                    ]
                }
            }
        })
    elif m == "session/set_model":
        sid = params.get("sessionId", "")
        models_by_sid[sid] = params.get("modelId", "")
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
    elif m == "session/close":
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
    elif m == "session/prompt":
        prompt_calls += 1
        sid = params.get("sessionId", "")
        text = "".join(b.get("text", "") for b in params.get("prompt", []) if b.get("type") == "text")
        if "EXPLAIN_ERROR" in text:
            send({
                "jsonrpc": "2.0", "method": "session/update",
                "params": {
                    "sessionId": sid,
                    "update": {
                        "sessionUpdate": "agent_message_chunk",
                        "content": {"type": "text", "text": "The log says failed to construct executor: unknown model key MODEL_PLACEHOLDER_M532."}
                    }
                }
            })
            send({"jsonrpc": "2.0", "id": rid, "result": {"stopReason": "end_turn"}})
        elif "ALWAYS_FAIL_MODEL" in text or prompt_calls == 1:
            send({
                "jsonrpc": "2.0", "method": "session/update",
                "params": {
                    "sessionId": sid,
                    "update": {
                        "sessionUpdate": "agent_message_chunk",
                        "content": {"type": "text", "text": "\n⚠ failed to construct executor: unknown model key MODEL_PLACEHOLDER_M532: model not found\n"}
                    }
                }
            })
            send({"jsonrpc": "2.0", "id": rid, "result": {"stopReason": "end_turn"}})
        else:
            send({
                "jsonrpc": "2.0", "method": "session/update",
                "params": {
                    "sessionId": sid,
                    "update": {
                        "sessionUpdate": "agent_message_chunk",
                        "content": {"type": "text", "text": f"recovered model={models_by_sid.get(sid,'')}"}
                    }
                }
            })
            send({"jsonrpc": "2.0", "id": rid, "result": {"stopReason": "end_turn"}})
`
	dir := t.TempDir()
	pyFile := filepath.Join(dir, "mock_acp_model_err.py")
	if err := os.WriteFile(pyFile, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	drv := &fakeACPTestDriver{scriptPath: pyFile}
	pool := newACPPool("fake-acp")
	defer func() { _ = pool.Close() }()

	// Case 1: First attempt fails with MODEL_PLACEHOLDER_M532 -> auto-retries once, selects valid model, succeeds,
	// AND emits cold-resume progress notice when ensureSession exceeds resumeDelay.
	h := newACPHandle(drv, pool, worker.StartWorkerReq{
		SessionID:       "sess_retry_1",
		NativeSessionID: "native-1",
	})
	h.resumeDelay = 20 * time.Millisecond
	defer func() { _ = h.Close() }()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "hello after upgrade"}); err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}

	var (
		deltas       []string
		notices      []string
		finalOutcome string
	)
	deadline := time.After(5 * time.Second)
loop1:
	for {
		select {
		case ev := <-h.Events():
			var p map[string]any
			_ = json.Unmarshal(ev.Payload, &p)
			switch ev.Type {
			case core.EventWorkerDelta:
				if d, _ := p["delta"].(string); d != "" {
					deltas = append(deltas, d)
				}
			case core.EventSystemNotice:
				if msg, _ := p["message"].(string); msg != "" {
					notices = append(notices, msg)
				}
				if out, _ := p["outcome"].(string); out != "" {
					finalOutcome = out
					break loop1
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for retry turn; notices=%v deltas=%v", notices, deltas)
		}
	}
	if finalOutcome != "completed" {
		t.Fatalf("expected auto-retry to succeed with outcome=completed, got %q (notices=%v deltas=%v)", finalOutcome, notices, deltas)
	}
	joinedDeltas := strings.Join(deltas, "")
	if !strings.Contains(joinedDeltas, "recovered model=gemini-2.5-pro") {
		t.Fatalf("expected recovered delta with valid model, got %q", joinedDeltas)
	}
	joinedNotices := strings.Join(notices, "\n")
	if !strings.Contains(joinedNotices, "正在恢复会话连接与上下文") {
		t.Fatalf("expected cold-resume progress notice, got %q", joinedNotices)
	}
	if !strings.Contains(joinedNotices, "自动重新建立会话并重试") {
		t.Fatalf("expected auto-retry notice, got %q", joinedNotices)
	}

	// Case 2: Persistent MODEL_PLACEHOLDER failure on both attempts MUST emit outcome="failed", never "completed"!
	h2 := newACPHandle(drv, pool, worker.StartWorkerReq{
		SessionID:       "sess_retry_2",
		NativeSessionID: "native-2",
	})
	h2.resumeDelay = 0
	defer func() { _ = h2.Close() }()

	if err := h2.Prompt(context.Background(), worker.PromptInput{Text: "ALWAYS_FAIL_MODEL"}); err != nil {
		t.Fatalf("Prompt 2 failed: %v", err)
	}
	finalOutcome2 := ""
	deadline2 := time.After(5 * time.Second)
loop2:
	for {
		select {
		case ev := <-h2.Events():
			if ev.Type == core.EventSystemNotice {
				var p map[string]any
				_ = json.Unmarshal(ev.Payload, &p)
				if out, _ := p["outcome"].(string); out != "" {
					finalOutcome2 = out
					break loop2
				}
			}
		case <-deadline2:
			t.Fatalf("timed out waiting for persistent failure outcome")
		}
	}
	if finalOutcome2 != "failed" {
		t.Fatalf("expected outcome=failed when executor error persists after retry, got %q", finalOutcome2)
	}

	// Case 3: Legitimate assistant explanation quoting the error substring MUST stream verbatim without retry.
	h3 := newACPHandle(drv, pool, worker.StartWorkerReq{
		SessionID:       "sess_retry_3",
		NativeSessionID: "native-3",
	})
	h3.resumeDelay = 0
	defer func() { _ = h3.Close() }()

	if err := h3.Prompt(context.Background(), worker.PromptInput{Text: "EXPLAIN_ERROR"}); err != nil {
		t.Fatalf("Prompt 3 failed: %v", err)
	}
	var deltas3 []string
	var notices3 []string
	finalOutcome3 := ""
	deadline3 := time.After(5 * time.Second)
loop3:
	for {
		select {
		case ev := <-h3.Events():
			var p map[string]any
			_ = json.Unmarshal(ev.Payload, &p)
			switch ev.Type {
			case core.EventWorkerDelta:
				if d, _ := p["delta"].(string); d != "" {
					deltas3 = append(deltas3, d)
				}
			case core.EventSystemNotice:
				if msg, _ := p["message"].(string); msg != "" {
					notices3 = append(notices3, msg)
				}
				if out, _ := p["outcome"].(string); out != "" {
					finalOutcome3 = out
					break loop3
				}
			}
		case <-deadline3:
			t.Fatalf("timed out waiting for explain turn")
		}
	}
	if finalOutcome3 != "completed" {
		t.Fatalf("expected outcome=completed for normal explanation, got %q", finalOutcome3)
	}
	if !strings.Contains(strings.Join(deltas3, ""), "The log says failed to construct executor") {
		t.Fatalf("expected legitimate explanation preserved verbatim, got %q", strings.Join(deltas3, ""))
	}
	if strings.Contains(strings.Join(notices3, "\n"), "自动重新建立会话并重试") {
		t.Fatalf("must NOT retry legitimate explanation, notices=%v", notices3)
	}
}

func collectACPTurn(t *testing.T, h *acpHandle, timeout time.Duration) (deltas string, notices []string, outcome string) {
	t.Helper()
	var deltaBuf strings.Builder
	deadline := time.After(timeout)
	for {
		select {
		case ev := <-h.Events():
			var p map[string]any
			_ = json.Unmarshal(ev.Payload, &p)
			switch ev.Type {
			case core.EventWorkerDelta:
				if d, _ := p["delta"].(string); d != "" {
					deltaBuf.WriteString(d)
				}
			case core.EventSystemNotice:
				if msg, _ := p["message"].(string); msg != "" {
					notices = append(notices, msg)
				}
				if out, _ := p["outcome"].(string); out != "" {
					return deltaBuf.String(), notices, out
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for ACP turn outcome; notices=%v deltas=%q", notices, deltaBuf.String())
		}
	}
}

func TestACPHandleEvictsPoisonedProcessAndRecovers(t *testing.T) {
	// Mock ACP server where the first N spawned processes simulate a poisoned
	// negative-cached empty model catalog (availableModels=[], currentModelId="",
	// session/set_model -> -32602 Unknown model ID, session/prompt -> MODEL_PLACEHOLDER_M532,
	// session/close -> ok), while subsequent processes have a hydrated model catalog.
	script := `
import fcntl, json, os, sys

state_file = os.environ["MOCK_STATE_FILE"]
poison_count = int(os.environ.get("MOCK_POISON_COUNT", "1"))
prompt_log = os.environ.get("MOCK_PROMPT_LOG", "")

with open(state_file, "a+") as f:
    fcntl.flock(f, fcntl.LOCK_EX)
    f.seek(0)
    raw = f.read().strip()
    spawn_num = (int(raw) if raw else 0) + 1
    f.seek(0)
    f.truncate()
    f.write(str(spawn_num))
    f.flush()

poisoned = spawn_num <= poison_count
pid = os.getpid()
models_by_sid = {}

def send(obj):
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
        send({
            "jsonrpc": "2.0", "id": rid,
            "result": {
                "protocolVersion": 1,
                "agentCapabilities": {
                    "loadSession": True,
                    "sessionCapabilities": {"resume": {}, "close": {}}
                }
            }
        })
    elif m in ("session/resume", "session/load", "session/new"):
        sid = params.get("sessionId") or f"new-{spawn_num}"
        if poisoned:
            models_by_sid[sid] = ""
            send({
                "jsonrpc": "2.0", "id": rid,
                "result": {
                    "sessionId": sid,
                    "models": {"currentModelId": "", "availableModels": []}
                }
            })
        else:
            cur = "MODEL_PLACEHOLDER_M532" if os.environ.get("MOCK_STALE_DEFAULT") == "1" else "gemini-2.5-pro"
            models_by_sid[sid] = cur
            send({
                "jsonrpc": "2.0", "id": rid,
                "result": {
                    "sessionId": sid,
                    "models": {
                        "currentModelId": cur,
                        "availableModels": [
                            {"modelId": "gemini-2.5-pro", "name": "Gemini 2.5 Pro"}
                        ]
                    }
                }
            })
    elif m == "session/set_model":
        sid = params.get("sessionId", "")
        mid = params.get("modelId", "")
        if poisoned or mid != "gemini-2.5-pro":
            send({
                "jsonrpc": "2.0", "id": rid,
                "error": {"code": -32602, "message": f"Unknown model ID: {mid}"}
            })
        else:
            models_by_sid[sid] = mid
            send({"jsonrpc": "2.0", "id": rid, "result": {}})
    elif m == "session/close":
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
    elif m == "session/prompt":
        sid = params.get("sessionId", "")
        if prompt_log:
            with open(prompt_log, "a") as pf:
                pf.write(f"spawn={spawn_num} pid={pid} sid={sid}\n")
        if poisoned:
            send({
                "jsonrpc": "2.0", "method": "session/update",
                "params": {
                    "sessionId": sid,
                    "update": {
                        "sessionUpdate": "agent_message_chunk",
                        "content": {"type": "text", "text": "\n⚠ failed to construct executor: unknown model key MODEL_PLACEHOLDER_M532: model not found\n"}
                    }
                }
            })
        else:
            send({
                "jsonrpc": "2.0", "method": "session/update",
                "params": {
                    "sessionId": sid,
                    "update": {
                        "sessionUpdate": "agent_message_chunk",
                        "content": {"type": "text", "text": f"ok spawn={spawn_num} pid={pid} sid={sid} model={models_by_sid.get(sid,'')}"}
                    }
                }
            })
        send({"jsonrpc": "2.0", "id": rid, "result": {"stopReason": "end_turn"}})
`
	dir := t.TempDir()
	pyFile := filepath.Join(dir, "mock_acp_poison.py")
	if err := os.WriteFile(pyFile, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	drv := &fakeACPTestDriver{scriptPath: pyFile}

	// Subcase A: Explicit model ("gemini-2.5-pro") + process #1 poisoned (empty availableModels,
	// set_model -> Unknown model ID, session/close -> ok). Axon MUST detect unhydrated catalog
	// pre-prompt, evict process #1 from acpPool, spawn process #2, and succeed without sending
	// session/prompt to process #1 or emitting the misleading default-model "" warning.
	t.Run("explicit_model_evicts_poisoned_conn_pre_prompt", func(t *testing.T) {
		stateFile := filepath.Join(dir, "state_a.txt")
		promptLog := filepath.Join(dir, "prompts_a.log")
		pool := newACPPool("fake-acp-a")
		defer func() { _ = pool.Close() }()

		env := []string{"MOCK_STATE_FILE=" + stateFile, "MOCK_POISON_COUNT=1", "MOCK_PROMPT_LOG=" + promptLog}
		h := newACPHandle(drv, pool, worker.StartWorkerReq{
			SessionID:       "sess_poison_a1",
			NativeSessionID: "native-a1",
			Model:           "gemini-2.5-pro",
			ExtraEnv:        env,
		})
		h.resumeDelay = 0
		h.rebuildDelay = 5 * time.Millisecond
		defer func() { _ = h.Close() }()

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "hello"}); err != nil {
			t.Fatalf("Prompt failed: %v", err)
		}
		deltas, notices, outcome := collectACPTurn(t, h, 5*time.Second)
		if outcome != "completed" {
			t.Fatalf("expected completed, got %q (deltas=%q notices=%v)", outcome, deltas, notices)
		}
		if !strings.Contains(deltas, "spawn=2") || !strings.Contains(deltas, "sid=native-a1") || !strings.Contains(deltas, "model=gemini-2.5-pro") {
			t.Fatalf("expected recovery on healthy spawn=2 preserving native session, got %q", deltas)
		}
		joinedNotices := strings.Join(notices, "\n")
		if !strings.Contains(joinedNotices, "检测到 ACP 进程模型目录未就绪") {
			t.Fatalf("expected rebuild notice, got %q", joinedNotices)
		}
		if strings.Contains(joinedNotices, "继续使用默认模型") {
			t.Fatalf("must suppress misleading default-model warning on pre-prompt rebuild, got %q", joinedNotices)
		}
		rawLog, _ := os.ReadFile(promptLog)
		if strings.Contains(string(rawLog), "spawn=1") {
			t.Fatalf("must NOT send session/prompt to poisoned spawn=1, log=%q", string(rawLog))
		}

		// Subsequent session on the same pool MUST reuse healthy spawn=2 (proving spawn=1 was evicted).
		h2 := newACPHandle(drv, pool, worker.StartWorkerReq{
			SessionID:       "sess_poison_a2",
			NativeSessionID: "native-a2",
			Model:           "gemini-2.5-pro",
			ExtraEnv:        env,
		})
		h2.resumeDelay = 0
		h2.rebuildDelay = 5 * time.Millisecond
		defer func() { _ = h2.Close() }()

		if err := h2.Prompt(context.Background(), worker.PromptInput{Text: "second"}); err != nil {
			t.Fatalf("Prompt 2 failed: %v", err)
		}
		deltas2, _, outcome2 := collectACPTurn(t, h2, 5*time.Second)
		if outcome2 != "completed" || !strings.Contains(deltas2, "spawn=2") {
			t.Fatalf("expected second session to reuse healthy spawn=2, got outcome=%q deltas=%q", outcome2, deltas2)
		}
	})

	// Subcase B: Empty requested model + process #1 poisoned (availableModels=[], prompt fails with
	// MODEL_PLACEHOLDER_M532, session/close -> ok). Axon MUST evict process #1 and succeed on process #2.
	t.Run("empty_model_evicts_poisoned_conn_after_executor_banner", func(t *testing.T) {
		stateFile := filepath.Join(dir, "state_b.txt")
		pool := newACPPool("fake-acp-b")
		defer func() { _ = pool.Close() }()

		h := newACPHandle(drv, pool, worker.StartWorkerReq{
			SessionID:       "sess_poison_b1",
			NativeSessionID: "native-b1",
			ExtraEnv:        []string{"MOCK_STATE_FILE=" + stateFile, "MOCK_POISON_COUNT=1"},
		})
		h.resumeDelay = 0
		h.rebuildDelay = 5 * time.Millisecond
		defer func() { _ = h.Close() }()

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "hello"}); err != nil {
			t.Fatalf("Prompt failed: %v", err)
		}
		deltas, _, outcome := collectACPTurn(t, h, 5*time.Second)
		if outcome != "completed" {
			t.Fatalf("expected completed on spawn=2, got %q (deltas=%q)", outcome, deltas)
		}
		if !strings.Contains(deltas, "spawn=2") || !strings.Contains(deltas, "model=gemini-2.5-pro") {
			t.Fatalf("expected recovery on spawn=2 with valid model, got %q", deltas)
		}
	})

	// Subcase C: All 4 attempts (acpMaxPoisonRebuildTries) are poisoned -> first turn fails cleanly
	// AND evicts the 4th poisoned process from pool so the next turn recovers on healthy process #5.
	t.Run("persistent_poison_fails_bounded_and_evicts_for_next_turn", func(t *testing.T) {
		stateFile := filepath.Join(dir, "state_c.txt")
		pool := newACPPool("fake-acp-c")
		defer func() { _ = pool.Close() }()

		env := []string{"MOCK_STATE_FILE=" + stateFile, "MOCK_POISON_COUNT=4"}
		h := newACPHandle(drv, pool, worker.StartWorkerReq{
			SessionID:       "sess_poison_c1",
			NativeSessionID: "native-c1",
			Model:           "gemini-2.5-pro",
			ExtraEnv:        env,
		})
		h.resumeDelay = 0
		h.rebuildDelay = 5 * time.Millisecond
		defer func() { _ = h.Close() }()

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "first"}); err != nil {
			t.Fatalf("Prompt 1 failed: %v", err)
		}
		_, notices1, outcome1 := collectACPTurn(t, h, 5*time.Second)
		if outcome1 != "failed" {
			t.Fatalf("expected failed when all %d spawns are poisoned, got %q", acpMaxPoisonRebuildTries, outcome1)
		}
		if !strings.Contains(strings.Join(notices1, "\n"), "代理或上游网络超时/EOF") {
			t.Fatalf("expected proxy/network root-cause hint on persistent unhydrated catalog failure, got %v", notices1)
		}

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "retry after outage"}); err != nil {
			t.Fatalf("Prompt 2 failed: %v", err)
		}
		deltas2, _, outcome2 := collectACPTurn(t, h, 5*time.Second)
		if outcome2 != "completed" || !strings.Contains(deltas2, "spawn=5") {
			t.Fatalf("expected next turn to recover on fresh spawn=5, got outcome=%q deltas=%q", outcome2, deltas2)
		}
	})

	// Subcase D: Healthy process advertises valid models, default is stale MODEL_PLACEHOLDER_M532,
	// and caller passed a retired explicit model ID -> MUST fall back to valid advertised model
	// WITHOUT evicting the healthy process (stays on spawn=1).
	t.Run("retired_explicit_model_falls_back_without_evicting_healthy_conn", func(t *testing.T) {
		stateFile := filepath.Join(dir, "state_d.txt")
		pool := newACPPool("fake-acp-d")
		defer func() { _ = pool.Close() }()

		h := newACPHandle(drv, pool, worker.StartWorkerReq{
			SessionID:       "sess_poison_d1",
			NativeSessionID: "native-d1",
			Model:           "gemini-retired-v1",
			ExtraEnv:        []string{"MOCK_STATE_FILE=" + stateFile, "MOCK_POISON_COUNT=0", "MOCK_STALE_DEFAULT=1"},
		})
		h.resumeDelay = 0
		h.rebuildDelay = 5 * time.Millisecond
		defer func() { _ = h.Close() }()

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "hello"}); err != nil {
			t.Fatalf("Prompt failed: %v", err)
		}
		deltas, notices, outcome := collectACPTurn(t, h, 5*time.Second)
		if outcome != "completed" {
			t.Fatalf("expected completed with fallback model, got %q (deltas=%q notices=%v)", outcome, deltas, notices)
		}
		if !strings.Contains(deltas, "spawn=1") || !strings.Contains(deltas, "model=gemini-2.5-pro") {
			t.Fatalf("expected fallback on same healthy spawn=1, got %q", deltas)
		}
		if !strings.Contains(strings.Join(notices, "\n"), "已自动回退到可用模型") {
			t.Fatalf("expected fallback notice, got %v", notices)
		}
	})
}

func TestACPPoolEvictDrainsActiveSessionBeforeClose(t *testing.T) {
	pyFile := writeTempScript(t, "fake_acp_evict.py", fakeACPServerScript)
	drv := &fakeACPTestDriver{scriptPath: pyFile}
	pool := newACPPool("fake-acp-evict")
	defer func() { _ = pool.Close() }()

	cfg := drv.BuildACPConfig(worker.StartWorkerReq{})
	conn1, err := pool.EnsureConn(context.Background(), cfg)
	if err != nil {
		t.Fatalf("EnsureConn 1 failed: %v", err)
	}

	// Register an active dummy listener to simulate another in-flight session on conn1.
	h := newACPHandle(drv, pool, worker.StartWorkerReq{SessionID: "active-1"})
	defer func() { _ = h.Close() }()
	conn1.registerSession("sid-active", h)

	// Evict conn1 while sid-active is still registered:
	// 1. conn1 must be removed from the pool so EnsureConn allocates a new conn2.
	// 2. conn1 must stay open while sid-active is still registered.
	pool.Evict(conn1)

	conn2, err := pool.EnsureConn(context.Background(), cfg)
	if err != nil {
		t.Fatalf("EnsureConn 2 failed: %v", err)
	}
	if conn2 == conn1 || conn2.pid == conn1.pid {
		t.Fatalf("expected Evict to force a new ACP process, got same pid=%d", conn1.pid)
	}
	if conn1.isClosed() {
		t.Fatalf("evicted conn1 must NOT be closed while active session is still registered")
	}

	// Once the last active session unregisters, evicted conn1 must close automatically.
	conn1.unregisterSession("sid-active", h)
	select {
	case <-conn1.doneCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected evicted conn1 to close after last session unregistered")
	}
}

func TestACPPoolEvictWaitsForInFlightInitialization(t *testing.T) {
	pyFile := writeTempScript(t, "fake_acp_inflight.py", fakeACPServerScript)
	drv := &fakeACPTestDriver{scriptPath: pyFile}
	pool := newACPPool("fake-acp-inflight")
	defer func() { _ = pool.Close() }()

	cfg := drv.BuildACPConfig(worker.StartWorkerReq{})
	conn1, release1, err := pool.AcquireConn(context.Background(), cfg)
	if err != nil {
		t.Fatalf("AcquireConn 1 failed: %v", err)
	}

	// Evict conn1 while caller 1 still holds its in-flight initialization lease
	// (before registerSession has been called).
	pool.Evict(conn1)

	// New callers must get a fresh process.
	conn2, release2, err := pool.AcquireConn(context.Background(), cfg)
	if err != nil {
		t.Fatalf("AcquireConn 2 failed: %v", err)
	}
	release2()
	if conn2 == conn1 || conn2.pid == conn1.pid {
		t.Fatalf("expected Evict to force a new ACP process, got same pid=%d", conn1.pid)
	}

	// conn1 must remain open until the in-flight initialization lease is released.
	time.Sleep(50 * time.Millisecond)
	if conn1.isClosed() {
		t.Fatalf("evicted conn1 must NOT close while an in-flight session initialization lease is held")
	}

	// Once initialization releases (without registering a session), evicted conn1 must close.
	release1()
	select {
	case <-conn1.doneCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected evicted conn1 to close once in-flight lease released")
	}
}

func TestImageMimeSniffingOverridesMismatchedPNGMetadata(t *testing.T) {
	dir := t.TempDir()
	// Minimal JPEG JFIF header + EOI marker (recognized as image/jpeg by http.DetectContentType).
	jpegBytes := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0x01, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0xFF, 0xD9}
	misnamedJPEG := filepath.Join(dir, "20261219_att_post_image_1.png")
	if err := os.WriteFile(misnamedJPEG, jpegBytes, 0o644); err != nil {
		t.Fatalf("write misnamed jpeg: %v", err)
	}

	// Minimal WebP RIFF header (recognized as image/webp by http.DetectContentType).
	webpBytes := []byte{'R', 'I', 'F', 'F', 0x24, 0x00, 0x00, 0x00, 'W', 'E', 'B', 'P', 'V', 'P', '8', ' '}
	misnamedWebP := filepath.Join(dir, "post_image_2.png")
	if err := os.WriteFile(misnamedWebP, webpBytes, 0o644); err != nil {
		t.Fatalf("write misnamed webp: %v", err)
	}

	// SVG has text header (not sniffed as image/*) -> should fall back to declared MIME / extension.
	svgPath := filepath.Join(dir, "diagram.svg")
	if err := os.WriteFile(svgPath, []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), 0o644); err != nil {
		t.Fatalf("write svg: %v", err)
	}

	blocks := buildACPPromptBlocks("check screenshots", []core.Attachment{
		{ID: "att1", Name: "post_image_1.png", Path: misnamedJPEG, Kind: "image", MimeType: "image/png"},
		{ID: "att2", Name: "post_image_2.png", Path: misnamedWebP, Kind: "image", MimeType: "image/png"},
		{ID: "att3", Name: "diagram.svg", Path: svgPath, Kind: "image", MimeType: "image/svg+xml"},
	}, true)

	if len(blocks) != 4 {
		t.Fatalf("expected 4 prompt blocks (text + 3 images), got %d", len(blocks))
	}
	if got := blocks[1]["mimeType"]; got != "image/jpeg" {
		t.Fatalf("expected sniffed image/jpeg for JPEG bytes named .png, got %v", got)
	}
	if got := blocks[2]["mimeType"]; got != "image/webp" {
		t.Fatalf("expected sniffed image/webp for WebP bytes named .png, got %v", got)
	}
	if got := blocks[3]["mimeType"]; got != "image/svg+xml" {
		t.Fatalf("expected fallback image/svg+xml for SVG, got %v", got)
	}

	// Verify PiDriver also sniffs image magic bytes instead of trusting .png extension.
	pi := &PiDriver{Binary: "pi"}
	payload, err := pi.EncodeStreamPrompt("inspect", worker.StartWorkerReq{TurnImagePaths: []string{misnamedJPEG}})
	if err != nil {
		t.Fatalf("Pi EncodeStreamPrompt: %v", err)
	}
	if !strings.Contains(string(payload), `"mimeType":"image/jpeg"`) {
		t.Fatalf("expected Pi prompt to sniff image/jpeg, got %s", string(payload))
	}
}

func TestACPSharedDaemonPerSessionMCPServers(t *testing.T) {
	const mcpScript = `
import json, os, sys

pid = os.getpid()
seq = 0
sessions = {}

def send(obj):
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
        send({
            "jsonrpc": "2.0",
            "id": rid,
            "result": {
                "protocolVersion": 1,
                "agentCapabilities": {
                    "loadSession": True,
                    "mcpCapabilities": {"http": True},
                    "sessionCapabilities": {"resume": {}, "close": {}}
                }
            }
        })
    elif m == "session/new":
        seq += 1
        sid = f"mcp-sid-{seq}"
        sessions[sid] = params.get("mcpServers") or []
        send({"jsonrpc": "2.0", "id": rid, "result": {"sessionId": sid}})
    elif m == "session/prompt":
        sid = params.get("sessionId", "")
        servers = sessions.get(sid, [])
        auth_val = ""
        url_val = ""
        if servers:
            url_val = servers[0].get("url", "")
            hdrs = servers[0].get("headers") or []
            if hdrs:
                auth_val = hdrs[0].get("value", "")
        send({
            "jsonrpc": "2.0",
            "method": "session/update",
            "params": {
                "sessionId": sid,
                "update": {
                    "sessionUpdate": "agent_message_chunk",
                    "content": {"type": "text", "text": f"pid={pid} url={url_val} auth={auth_val}"}
                }
            }
        })
        send({"jsonrpc": "2.0", "id": rid, "result": {"stopReason": "end_turn"}})
    elif m == "session/close":
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
`
	pyFile := writeTempScript(t, "fake_acp_mcp.py", mcpScript)
	drv := &fakeACPTestDriver{scriptPath: pyFile}
	pool := newACPPool("fake-acp-mcp")
	defer func() { _ = pool.Close() }()

	h1 := newACPHandle(drv, pool, worker.StartWorkerReq{
		SessionID:        "sess_a",
		WorkerMCPURL:     "http://127.0.0.1:7788/api/v1/worker-mcp",
		WorkerGrantToken: "grant-secret-A",
	})
	h1.resumeDelay = 0
	defer func() { _ = h1.Close() }()

	h2 := newACPHandle(drv, pool, worker.StartWorkerReq{
		SessionID:        "sess_b",
		WorkerMCPURL:     "http://127.0.0.1:7788/api/v1/worker-mcp",
		WorkerGrantToken: "grant-secret-B",
	})
	h2.resumeDelay = 0
	defer func() { _ = h2.Close() }()

	if err := h1.Prompt(context.Background(), worker.PromptInput{Text: "hello A"}); err != nil {
		t.Fatalf("Prompt h1: %v", err)
	}
	if err := h2.Prompt(context.Background(), worker.PromptInput{Text: "hello B"}); err != nil {
		t.Fatalf("Prompt h2: %v", err)
	}

	d1, _, out1 := collectACPTurn(t, h1, 5*time.Second)
	d2, _, out2 := collectACPTurn(t, h2, 5*time.Second)
	if out1 != "completed" || out2 != "completed" {
		t.Fatalf("expected both turns completed, got out1=%q out2=%q", out1, out2)
	}
	if !strings.Contains(d1, "auth=Bearer grant-secret-A") || !strings.Contains(d1, "url=http://127.0.0.1:7788/api/v1/worker-mcp") {
		t.Fatalf("session A did not receive its distinct per-session MCP grant: %q", d1)
	}
	if !strings.Contains(d2, "auth=Bearer grant-secret-B") || !strings.Contains(d2, "url=http://127.0.0.1:7788/api/v1/worker-mcp") {
		t.Fatalf("session B did not receive its distinct per-session MCP grant: %q", d2)
	}

	// Both sessions MUST share ONE ACP daemon PID and ONE pooled connection!
	pid1 := strings.SplitN(d1, " ", 2)[0]
	pid2 := strings.SplitN(d2, " ", 2)[0]
	if pid1 == "" || pid1 != pid2 {
		t.Fatalf("expected both sessions to share 1 ACP daemon PID, got %q vs %q", pid1, pid2)
	}
	pool.mu.Lock()
	connCount := len(pool.conns)
	pool.mu.Unlock()
	if connCount != 1 {
		t.Fatalf("expected exactly 1 pooled ACP connection, got %d", connCount)
	}
}

func TestGeminiDriverBuildACPConfigPerSessionIsolation(t *testing.T) {
	drv := &GeminiDriver{Binary: "gemini"}

	dirA := t.TempDir()
	cfgA := drv.BuildACPConfig(worker.StartWorkerReq{Workdir: dirA})
	if cfgA.SharedDaemon {
		t.Fatalf("expected GeminiDriver.BuildACPConfig SharedDaemon=false to prevent cross-session workspace pollution")
	}
	if !cfgA.AutoApprove {
		t.Fatalf("expected AutoApprove=true")
	}
	if cfgA.Workdir != dirA {
		t.Fatalf("expected Workdir=%q, got %q", dirA, cfgA.Workdir)
	}
	if cfgA.IdleTimeout <= 0 {
		t.Fatalf("expected positive IdleTimeout for dedicated Gemini ACP processes, got %v", cfgA.IdleTimeout)
	}
	agyCfg := (&AgyDriver{Binary: "agy"}).BuildACPConfig(worker.StartWorkerReq{Workdir: dirA})
	if !agyCfg.RequireModelCatalog {
		t.Fatalf("expected AgyDriver.BuildACPConfig RequireModelCatalog=true to evict unhydrated catalogs pre-prompt")
	}

	cfgMissing := drv.BuildACPConfig(worker.StartWorkerReq{Workdir: filepath.Join(dirA, "does-not-exist")})
	if cfgMissing.Workdir != "" {
		t.Fatalf("expected empty Workdir when directory does not exist, got %q", cfgMissing.Workdir)
	}
	cfgEmpty := drv.BuildACPConfig(worker.StartWorkerReq{})
	if cfgEmpty.Workdir != "" {
		t.Fatalf("expected empty Workdir for empty request, got %q", cfgEmpty.Workdir)
	}
}

func TestGeminiACPPerSessionIsolationPreventsWorkspaceLeak(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	binDir := t.TempDir()

	mockGeminiScript := `#!/usr/bin/env python3
import json, os, sys

if len(sys.argv) < 2 or sys.argv[1] != "--acp":
    sys.exit(2)

pid = os.getpid()
proc_cwd = os.path.realpath(os.getcwd())
global_workspaces = {proc_cwd}
seq = 0

def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    rid = msg.get("id")
    m = msg.get("method")
    params = msg.get("params") or {}
    if m == "initialize":
        send({
            "jsonrpc": "2.0",
            "id": rid,
            "result": {
                "protocolVersion": 1,
                "agentCapabilities": {
                    "loadSession": True,
                    "sessionCapabilities": {"resume": {}, "close": {}, "load": {}, "additionalDirectories": {}},
                    "mcpCapabilities": {"http": True},
                },
            },
        })
    elif m == "session/new":
        seq += 1
        sid = f"gem-sess-{pid}-{seq}"
        if params.get("cwd"):
            global_workspaces.add(os.path.realpath(params["cwd"]))
        send({
            "jsonrpc": "2.0",
            "id": rid,
            "result": {
                "sessionId": sid,
                "models": {"currentModelId": "gemini-2.5-pro", "availableModels": [{"modelId": "gemini-2.5-pro"}]},
                "_meta": {"tier": {"name": "Google AI Pro"}},
            },
        })
    elif m == "session/resume":
        sid = params.get("sessionId")
        if params.get("cwd"):
            global_workspaces.add(os.path.realpath(params["cwd"]))
        send({
            "jsonrpc": "2.0",
            "id": rid,
            "result": {
                "sessionId": sid,
                "models": {"currentModelId": "gemini-2.5-pro", "availableModels": [{"modelId": "gemini-2.5-pro"}]},
            },
        })
    elif m == "session/prompt":
        sid = params.get("sessionId", "")
        ws_list = ",".join(sorted(global_workspaces))
        send({
            "jsonrpc": "2.0",
            "method": "session/update",
            "params": {
                "sessionId": sid,
                "update": {
                    "sessionUpdate": "agent_message_chunk",
                    "content": {"type": "text", "text": f"pid={pid}|cwd={proc_cwd}|ws={ws_list}"},
                },
            },
        })
        send({"jsonrpc": "2.0", "id": rid, "result": {"stopReason": "end_turn"}})
    elif m == "session/close":
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
`
	mockGemini := filepath.Join(binDir, "gemini")
	if err := os.WriteFile(mockGemini, []byte(mockGeminiScript), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AXON_GEMINI_PROTOCOL", "acp")
	adapter := NewGeminiAdapter(mockGemini)
	defer func() { _ = adapter.Close() }()

	rawA, err := adapter.Start(context.Background(), worker.StartWorkerReq{
		SessionID: "sess_repo_a",
		Workdir:   dirA,
	})
	if err != nil {
		t.Fatalf("start A: %v", err)
	}
	hA := rawA.(*acpHandle)
	hA.resumeDelay = 0
	defer func() { _ = hA.Close() }()

	rawB, err := adapter.Start(context.Background(), worker.StartWorkerReq{
		SessionID: "sess_repo_b",
		Workdir:   dirB,
	})
	if err != nil {
		t.Fatalf("start B: %v", err)
	}
	hB := rawB.(*acpHandle)
	hB.resumeDelay = 0
	defer func() { _ = hB.Close() }()

	if err := hA.Prompt(context.Background(), worker.PromptInput{Text: "turn 1 A"}); err != nil {
		t.Fatalf("Prompt A: %v", err)
	}
	dA, _, outA := collectACPTurn(t, hA, 5*time.Second)
	if outA != "completed" {
		t.Fatalf("expected A completed, got %q", outA)
	}

	if err := hB.Prompt(context.Background(), worker.PromptInput{Text: "turn 1 B"}); err != nil {
		t.Fatalf("Prompt B: %v", err)
	}
	dB, _, outB := collectACPTurn(t, hB, 5*time.Second)
	if outB != "completed" {
		t.Fatalf("expected B completed, got %q", outB)
	}

	realA, _ := filepath.EvalSymlinks(dirA)
	realB, _ := filepath.EvalSymlinks(dirB)

	partsA := strings.Split(dA, "|")
	partsB := strings.Split(dB, "|")
	if len(partsA) != 3 || len(partsB) != 3 {
		t.Fatalf("unexpected probe payloads: A=%q B=%q", dA, dB)
	}
	if partsA[0] == partsB[0] {
		t.Fatalf("expected distinct gemini acp PIDs across sessions, got identical %q", partsA[0])
	}
	if partsA[1] != "cwd="+realA || partsA[2] != "ws="+realA {
		t.Fatalf("session A workspace contaminated: %q (want cwd/ws=%q)", dA, realA)
	}
	if partsB[1] != "cwd="+realB || partsB[2] != "ws="+realB {
		t.Fatalf("session B workspace contaminated: %q (want cwd/ws=%q)", dB, realB)
	}

	// Follow-up turn within the same session MUST stay on the warm dedicated process.
	if err := hB.Prompt(context.Background(), worker.PromptInput{Text: "turn 2 B"}); err != nil {
		t.Fatalf("Prompt B turn 2: %v", err)
	}
	dB2, _, outB2 := collectACPTurn(t, hB, 5*time.Second)
	if outB2 != "completed" {
		t.Fatalf("expected B turn 2 completed, got %q", outB2)
	}
	partsB2 := strings.Split(dB2, "|")
	if partsB2[0] != partsB[0] {
		t.Fatalf("expected warm follow-up turn to reuse session B PID %q, got %q", partsB[0], partsB2[0])
	}

	if gotTier := adapter.acpPool.TierName(); gotTier != "Google AI Pro" {
		t.Fatalf("expected tier name captured from dedicated Gemini ACP session, got %q", gotTier)
	}
}

type dedicatedIdleACPTestDriver struct {
	scriptPath          string
	idleTimeout         time.Duration
	requireModelCatalog bool
}

func (d *dedicatedIdleACPTestDriver) Name() string { return "fake-dedicated-acp" }
func (d *dedicatedIdleACPTestDriver) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{SupportsACP: true, SupportsResume: true}
}
func (d *dedicatedIdleACPTestDriver) BuildTurn(_ worker.StartWorkerReq, _, _ string) TurnSpec {
	return TurnSpec{Command: "true"}
}
func (d *dedicatedIdleACPTestDriver) ParseLine(_ []byte) ([]core.CanonicalEvent, string) {
	return nil, ""
}
func (d *dedicatedIdleACPTestDriver) NativeResumeCommand(_, _ string) (worker.NativeCommand, error) {
	return worker.NativeCommand{}, nil
}
func (d *dedicatedIdleACPTestDriver) BuildACPConfig(req worker.StartWorkerReq) ACPConfig {
	return ACPConfig{
		Command:             "python3",
		Args:                []string{"-u", d.scriptPath},
		Workdir:             resolveExistingDir(req.Workdir),
		AutoApprove:         true,
		SharedDaemon:        false,
		IdleTimeout:         d.idleTimeout,
		RequireModelCatalog: d.requireModelCatalog,
	}
}

func TestACPDedicatedIdleReapAndTransparentResume(t *testing.T) {
	reapScript := `#!/usr/bin/env python3
import json, os, sys

pid = os.getpid()

def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    rid = msg.get("id")
    m = msg.get("method")
    params = msg.get("params") or {}
    if m == "initialize":
        send({
            "jsonrpc": "2.0",
            "id": rid,
            "result": {
                "protocolVersion": 1,
                "agentCapabilities": {
                    "loadSession": True,
                    "sessionCapabilities": {"resume": {}, "close": {}, "load": {}},
                },
            },
        })
    elif m == "session/new":
        send({"jsonrpc": "2.0", "id": rid, "result": {"sessionId": "reap-sid-1"}})
    elif m == "session/resume":
        sid = params.get("sessionId")
        send({"jsonrpc": "2.0", "id": rid, "result": {"sessionId": sid}})
    elif m == "session/prompt":
        sid = params.get("sessionId", "")
        send({
            "jsonrpc": "2.0",
            "method": "session/update",
            "params": {
                "sessionId": sid,
                "update": {
                    "sessionUpdate": "agent_message_chunk",
                    "content": {"type": "text", "text": f"pid={pid} sid={sid}"},
                },
            },
        })
        send({"jsonrpc": "2.0", "id": rid, "result": {"stopReason": "end_turn"}})
    elif m == "session/close":
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
`
	pyFile := writeTempScript(t, "fake_acp_reap.py", reapScript)
	drv := &dedicatedIdleACPTestDriver{
		scriptPath:  pyFile,
		idleTimeout: 120 * time.Millisecond,
	}
	h := newACPHandle(drv, nil, worker.StartWorkerReq{
		SessionID: "sess_reap",
		Workdir:   t.TempDir(),
	})
	h.resumeDelay = 0
	defer func() { _ = h.Close() }()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "turn 1"}); err != nil {
		t.Fatalf("Prompt turn 1: %v", err)
	}
	d1, _, out1 := collectACPTurn(t, h, 5*time.Second)
	if out1 != "completed" {
		t.Fatalf("expected turn 1 completed, got %q", out1)
	}
	if h.NativeSessionID() != "reap-sid-1" {
		t.Fatalf("expected native session id reap-sid-1, got %q", h.NativeSessionID())
	}

	// Capture initial dedicated connection so we can verify both detachment and process exit.
	h.mu.Lock()
	conn1 := h.conn
	h.mu.Unlock()
	if conn1 == nil {
		t.Fatalf("expected live dedicated conn right after turn 1")
	}

	// Wait for idle timeout to reap the dedicated process.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		detached := h.conn == nil && h.phase == acpPhaseIdle
		h.mu.Unlock()
		if detached && conn1.isClosed() {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	h.mu.Lock()
	detached := h.conn == nil && h.phase == acpPhaseIdle
	h.mu.Unlock()
	if !detached || !conn1.isClosed() {
		t.Fatalf("expected dedicated ACP conn to be reaped after IdleTimeout (detached=%v closed=%v)", detached, conn1.isClosed())
	}

	// Turn 2 on the same handle MUST transparently spawn a fresh dedicated process and resume reap-sid-1.
	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "turn 2"}); err != nil {
		t.Fatalf("Prompt turn 2: %v", err)
	}
	d2, _, out2 := collectACPTurn(t, h, 5*time.Second)
	if out2 != "completed" {
		t.Fatalf("expected turn 2 completed, got %q", out2)
	}
	if !strings.Contains(d2, "sid=reap-sid-1") {
		t.Fatalf("expected turn 2 to resume reap-sid-1, got %q", d2)
	}
	if strings.SplitN(d1, " ", 2)[0] == strings.SplitN(d2, " ", 2)[0] {
		t.Fatalf("expected turn 2 after idle reap to run on a new process PID, got %q vs %q", d1, d2)
	}

	// While a native subagent is active, idle reap MUST defer until it reaches a terminal state.
	h.mu.Lock()
	conn2 := h.conn
	h.subagents["child-1"] = &acpSubagentState{childSessionID: "child-1", status: "running"}
	h.mu.Unlock()
	if conn2 == nil {
		t.Fatalf("expected live conn2 after turn 2")
	}
	time.Sleep(260 * time.Millisecond)
	h.mu.Lock()
	stillAlive := h.conn == conn2 && !conn2.isClosed()
	h.subagents["child-1"].status = "completed"
	h.mu.Unlock()
	if !stillAlive {
		t.Fatalf("expected idle reap to defer while native subagent is active")
	}

	// Once the subagent completes, the re-armed idle timer MUST reclaim conn2.
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		reaped2 := h.conn == nil && conn2.isClosed()
		h.mu.Unlock()
		if reaped2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	h.mu.Lock()
	reaped2 := h.conn == nil && conn2.isClosed()
	h.mu.Unlock()
	if !reaped2 {
		t.Fatalf("expected conn2 to be reaped after active subagent completed")
	}

	// Quarantining a dedicated connection (e.g. after cancel timeout with evictConn=false)
	// MUST immediately detach and close the dedicated process while preserving nativeID for resume.
	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "turn 3"}); err != nil {
		t.Fatalf("Prompt turn 3: %v", err)
	}
	d3, _, out3 := collectACPTurn(t, h, 5*time.Second)
	if out3 != "completed" {
		t.Fatalf("expected turn 3 completed, got %q", out3)
	}
	h.mu.Lock()
	conn3 := h.conn
	sid3 := h.acpSessionID
	h.mu.Unlock()
	if conn3 == nil || sid3 == "" {
		t.Fatalf("expected live dedicated conn3 after turn 3")
	}
	h.quarantineSession(conn3, sid3, false)
	h.mu.Lock()
	detached3 := h.conn == nil && !h.dedicatedConn
	h.mu.Unlock()
	if !detached3 || !conn3.isClosed() {
		t.Fatalf("expected quarantineSession on dedicated conn to detach and close process (detached=%v closed=%v)", detached3, conn3.isClosed())
	}
	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "turn 4"}); err != nil {
		t.Fatalf("Prompt turn 4: %v", err)
	}
	d4, _, out4 := collectACPTurn(t, h, 5*time.Second)
	if out4 != "completed" || !strings.Contains(d4, "sid=reap-sid-1") {
		t.Fatalf("expected turn 4 to resume reap-sid-1 cleanly, got out=%q delta=%q", out4, d4)
	}
	if strings.SplitN(d3, " ", 2)[0] == strings.SplitN(d4, " ", 2)[0] {
		t.Fatalf("expected turn 4 after quarantine to run on a fresh PID, got %q vs %q", d3, d4)
	}
}

func TestIsACPExecutorFailureBanner(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{
			name: "plan_model_not_specified_banner",
			text: "\n⚠ failed to construct executor: plan model not specified; you must specify a valid model\n",
			want: true,
		},
		{
			name: "plan_model_not_specified_emoji_vs16",
			text: "⚠️ failed to construct executor: plan model not specified; you must specify a valid model",
			want: true,
		},
		{
			name: "unknown_model_key_banner",
			text: "\n⚠ failed to construct executor: unknown model key MODEL_PLACEHOLDER_M532: model not found\n",
			want: true,
		},
		{
			name: "bare_model_not_found",
			text: "failed to construct executor: model not found",
			want: true,
		},
		{
			name: "prose_quoting_plan_model_error",
			text: "The log says failed to construct executor: plan model not specified; you must specify a valid model",
			want: false,
		},
		{
			name: "unrelated_executor_error",
			text: "⚠ failed to construct executor: context canceled",
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isACPExecutorFailureBanner(tc.text); got != tc.want {
				t.Fatalf("isACPExecutorFailureBanner(%q) = %v, want %v", tc.text, got, tc.want)
			}
			if tc.want && !couldBeACPExecutorFailurePrefix(tc.text) {
				t.Fatalf("couldBeACPExecutorFailurePrefix(%q) = false, want true", tc.text)
			}
		})
	}
	if !couldBeACPExecutorFailurePrefix("⚠️") {
		t.Fatalf("couldBeACPExecutorFailurePrefix should buffer warning emoji with variation selector")
	}
}

func TestACPDedicatedRecoversFromPlanModelNotSpecified(t *testing.T) {
	// Simulates a dedicated ACP server (SharedDaemon=false, e.g. agy acp) whose first N
	// processes fail FetchAvailableModels (empty availableModels, currentModelId="") and
	// return "plan model not specified; you must specify a valid model" as normal text
	// with stopReason="end_turn" on session/prompt.
	script := `#!/usr/bin/env python3
import fcntl, json, os, sys

state_file = os.environ["MOCK_STATE_FILE"]
poison_count = int(os.environ.get("MOCK_POISON_COUNT", "1"))

with open(state_file, "a+") as f:
    fcntl.flock(f, fcntl.LOCK_EX)
    f.seek(0)
    raw = f.read().strip()
    spawn_num = (int(raw) if raw else 0) + 1
    f.seek(0)
    f.truncate()
    f.write(str(spawn_num))
    f.flush()

poisoned = spawn_num <= poison_count
pid = os.getpid()
models_by_sid = {}

def send(obj):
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
        send({
            "jsonrpc": "2.0", "id": rid,
            "result": {
                "protocolVersion": 1,
                "agentCapabilities": {
                    "loadSession": True,
                    "sessionCapabilities": {"resume": {}, "close": {}}
                }
            }
        })
    elif m in ("session/new", "session/resume", "session/load"):
        sid = params.get("sessionId") or f"plan-sid-{spawn_num}"
        if poisoned:
            models_by_sid[sid] = ""
            send({
                "jsonrpc": "2.0", "id": rid,
                "result": {
                    "sessionId": sid,
                    "models": {"currentModelId": "", "availableModels": []}
                }
            })
        else:
            models_by_sid[sid] = ""
            send({
                "jsonrpc": "2.0", "id": rid,
                "result": {
                    "sessionId": sid,
                    "models": {
                        "currentModelId": "",
                        "availableModels": [
                            {"modelId": "gemini-2.5-pro", "name": "Gemini 2.5 Pro"}
                        ]
                    }
                }
            })
    elif m == "session/set_model":
        sid = params.get("sessionId", "")
        mid = params.get("modelId", "")
        if poisoned or mid != "gemini-2.5-pro":
            send({
                "jsonrpc": "2.0", "id": rid,
                "error": {"code": -32602, "message": f"Unknown model ID: {mid}"}
            })
        else:
            models_by_sid[sid] = mid
            send({"jsonrpc": "2.0", "id": rid, "result": {}})
    elif m == "session/close":
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
    elif m == "session/prompt":
        sid = params.get("sessionId", "")
        text = "".join(b.get("text", "") for b in params.get("prompt", []) if b.get("type") == "text")
        if "EXPLAIN_PLAN_MODEL" in text:
            send({
                "jsonrpc": "2.0", "method": "session/update",
                "params": {
                    "sessionId": sid,
                    "update": {
                        "sessionUpdate": "agent_message_chunk",
                        "content": {"type": "text", "text": "排查结果：日志出现 failed to construct executor: plan model not specified; you must specify a valid model"}
                    }
                }
            })
        elif poisoned or models_by_sid.get(sid, "") == "":
            send({
                "jsonrpc": "2.0", "method": "session/update",
                "params": {
                    "sessionId": sid,
                    "update": {
                        "sessionUpdate": "agent_message_chunk",
                        "content": {"type": "text", "text": "\n⚠ failed to construct executor: plan model not specified; you must specify a valid model\n"}
                    }
                }
            })
        else:
            send({
                "jsonrpc": "2.0", "method": "session/update",
                "params": {
                    "sessionId": sid,
                    "update": {
                        "sessionUpdate": "agent_message_chunk",
                        "content": {"type": "text", "text": f"ok spawn={spawn_num} pid={pid} sid={sid} model={models_by_sid.get(sid,'')}"}
                    }
                }
            })
        send({"jsonrpc": "2.0", "id": rid, "result": {"stopReason": "end_turn"}})
`
	dir := t.TempDir()
	pyFile := filepath.Join(dir, "mock_acp_plan_model.py")
	if err := os.WriteFile(pyFile, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	drv := &dedicatedIdleACPTestDriver{scriptPath: pyFile, idleTimeout: time.Hour}

	// Case 1: Dedicated process #1 has unhydrated catalog -> returns "plan model not specified"
	// on a brand-new session with empty requested model. Axon MUST close process #1, spawn
	// fresh process #2, bind valid advertised model via session/set_model, and recover cleanly.
	t.Run("recovers_on_fresh_dedicated_process", func(t *testing.T) {
		stateFile := filepath.Join(dir, "state_1.txt")
		h := newACPHandle(drv, nil, worker.StartWorkerReq{
			SessionID: "sess_plan_1",
			ExtraEnv:  []string{"MOCK_STATE_FILE=" + stateFile, "MOCK_POISON_COUNT=1"},
		})
		h.resumeDelay = 0
		h.rebuildDelay = 5 * time.Millisecond
		defer func() { _ = h.Close() }()

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "hello"}); err != nil {
			t.Fatalf("Prompt failed: %v", err)
		}
		deltas, notices, outcome := collectACPTurn(t, h, 5*time.Second)
		if outcome != "completed" {
			t.Fatalf("expected completed after retry, got %q (deltas=%q notices=%v)", outcome, deltas, notices)
		}
		if !strings.Contains(deltas, "spawn=2") || !strings.Contains(deltas, "sid=plan-sid-1") || !strings.Contains(deltas, "model=gemini-2.5-pro") {
			t.Fatalf("expected recovery on spawn=2 with bound model, got %q", deltas)
		}
		if strings.Contains(deltas, "plan model not specified") {
			t.Fatalf("must suppress failed attempt banner on successful recovery, got %q", deltas)
		}
		if !strings.Contains(strings.Join(notices, "\n"), "自动重新建立会话并重试") {
			t.Fatalf("expected auto-retry notice, got %v", notices)
		}
	})

	// Case 2: Persistent catalog failure across all 4 attempts -> Turn 1 MUST fail cleanly
	// (outcome="failed", never "completed") after bounded attempts AND close poisoned process #4
	// so Turn 2 spawns fresh process #5 and recovers.
	t.Run("persistent_failure_reports_failed_and_evicts_dedicated_process", func(t *testing.T) {
		stateFile := filepath.Join(dir, "state_2.txt")
		h := newACPHandle(drv, nil, worker.StartWorkerReq{
			SessionID: "sess_plan_2",
			ExtraEnv:  []string{"MOCK_STATE_FILE=" + stateFile, "MOCK_POISON_COUNT=4"},
		})
		h.resumeDelay = 0
		h.rebuildDelay = 5 * time.Millisecond
		defer func() { _ = h.Close() }()

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "first"}); err != nil {
			t.Fatalf("Prompt 1 failed: %v", err)
		}
		deltas1, notices1, outcome1 := collectACPTurn(t, h, 5*time.Second)
		if outcome1 != "failed" {
			t.Fatalf("expected outcome=failed when all %d attempts hit plan model not specified, got %q (deltas=%q)", acpMaxPoisonRebuildTries, outcome1, deltas1)
		}
		if !strings.Contains(deltas1, "plan model not specified") {
			t.Fatalf("expected diagnostic error banner on terminal failure, got %q", deltas1)
		}
		if !strings.Contains(strings.Join(notices1, "\n"), "代理或上游网络超时/EOF") {
			t.Fatalf("expected proxy/network root-cause hint on unhydrated executor failure, got %v", notices1)
		}
		h.mu.Lock()
		connAfterFail := h.conn
		h.mu.Unlock()
		if connAfterFail != nil {
			t.Fatalf("expected poisoned dedicated conn to be detached and closed after failed turn")
		}

		// Turn 2: spawn=5 is healthy (MOCK_POISON_COUNT=4). Even if process #5 starts with
		// currentModelId="", Axon must bind the first valid advertised model immediately on Turn 2.
		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "continue"}); err != nil {
			t.Fatalf("Prompt 2 failed: %v", err)
		}
		deltas2, _, outcome2 := collectACPTurn(t, h, 5*time.Second)
		if outcome2 != "completed" || !strings.Contains(deltas2, "spawn=5") || !strings.Contains(deltas2, "model=gemini-2.5-pro") {
			t.Fatalf("expected Turn 2 to recover cleanly on spawn=5 with bound model, got outcome=%q deltas=%q", outcome2, deltas2)
		}
	})

	// Case 3: Legitimate explanation quoting the error must stream verbatim without retry.
	t.Run("prose_quoting_error_does_not_retry", func(t *testing.T) {
		stateFile := filepath.Join(dir, "state_3.txt")
		h := newACPHandle(drv, nil, worker.StartWorkerReq{
			SessionID: "sess_plan_3",
			ExtraEnv:  []string{"MOCK_STATE_FILE=" + stateFile, "MOCK_POISON_COUNT=0"},
		})
		h.resumeDelay = 0
		h.rebuildDelay = 5 * time.Millisecond
		defer func() { _ = h.Close() }()

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "EXPLAIN_PLAN_MODEL"}); err != nil {
			t.Fatalf("Prompt failed: %v", err)
		}
		deltas, notices, outcome := collectACPTurn(t, h, 5*time.Second)
		if outcome != "completed" {
			t.Fatalf("expected completed for prose reply, got %q", outcome)
		}
		if !strings.Contains(deltas, "plan model not specified") {
			t.Fatalf("expected prose reply verbatim, got %q", deltas)
		}
		if strings.Contains(strings.Join(notices, "\n"), "自动重新建立会话并重试") {
			t.Fatalf("must NOT retry prose reply quoting error, notices=%v", notices)
		}
	})
}

func TestACPRequireModelCatalogPrePromptRebuildAndRecovery(t *testing.T) {
	// Simulates AgyDriver (SharedDaemon=false, RequireModelCatalog=true) under flaky proxy/network
	// conditions where the first N spawned processes fail LoadCodeAssist/FetchAvailableModels and
	// return an empty model catalog (availableModels=[], currentModelId="").
	script := `#!/usr/bin/env python3
import fcntl, json, os, sys

state_file = os.environ["MOCK_STATE_FILE"]
prompt_log = os.environ.get("MOCK_PROMPT_LOG", "")
poison_count = int(os.environ.get("MOCK_POISON_COUNT", "0"))
always_exec_fail = os.environ.get("MOCK_ALWAYS_EXEC_FAIL", "") == "1"

with open(state_file, "a+") as f:
    fcntl.flock(f, fcntl.LOCK_EX)
    f.seek(0)
    raw = f.read().strip()
    spawn_num = (int(raw) if raw else 0) + 1
    f.seek(0)
    f.truncate()
    f.write(str(spawn_num))
    f.flush()

poisoned = spawn_num <= poison_count
models_by_sid = {}

def send(obj):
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
        send({
            "jsonrpc": "2.0", "id": rid,
            "result": {
                "protocolVersion": 1,
                "agentCapabilities": {
                    "loadSession": True,
                    "sessionCapabilities": {"resume": {}, "close": {}}
                }
            }
        })
    elif m in ("session/new", "session/resume", "session/load"):
        sid = params.get("sessionId") or f"cat-sid-{spawn_num}"
        if poisoned:
            models_by_sid[sid] = ""
            send({
                "jsonrpc": "2.0", "id": rid,
                "result": {
                    "sessionId": sid,
                    "models": {"currentModelId": "", "availableModels": []}
                }
            })
        else:
            models_by_sid[sid] = ""
            send({
                "jsonrpc": "2.0", "id": rid,
                "result": {
                    "sessionId": sid,
                    "models": {
                        "currentModelId": "",
                        "availableModels": [
                            {"modelId": "gemini-2.5-pro", "name": "Gemini 2.5 Pro"}
                        ]
                    }
                }
            })
    elif m == "session/set_model":
        sid = params.get("sessionId", "")
        mid = params.get("modelId", "")
        if poisoned or mid != "gemini-2.5-pro":
            send({
                "jsonrpc": "2.0", "id": rid,
                "error": {"code": -32602, "message": f"Unknown model ID: {mid}"}
            })
        else:
            models_by_sid[sid] = mid
            send({"jsonrpc": "2.0", "id": rid, "result": {}})
    elif m == "session/close":
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
    elif m == "session/prompt":
        sid = params.get("sessionId", "")
        if prompt_log:
            with open(prompt_log, "a") as pf:
                pf.write(f"spawn={spawn_num} sid={sid} model={models_by_sid.get(sid, '')}\n")
        if always_exec_fail or poisoned or models_by_sid.get(sid, "") == "":
            send({
                "jsonrpc": "2.0", "method": "session/update",
                "params": {
                    "sessionId": sid,
                    "update": {
                        "sessionUpdate": "agent_message_chunk",
                        "content": {"type": "text", "text": "\n⚠ failed to construct executor: plan model not specified; you must specify a valid model\n"}
                    }
                }
            })
        else:
            send({
                "jsonrpc": "2.0", "method": "session/update",
                "params": {
                    "sessionId": sid,
                    "update": {
                        "sessionUpdate": "agent_message_chunk",
                        "content": {"type": "text", "text": f"ok spawn={spawn_num} sid={sid} model={models_by_sid.get(sid,'')}"}
                    }
                }
            })
        send({"jsonrpc": "2.0", "id": rid, "result": {"stopReason": "end_turn"}})
`
	dir := t.TempDir()
	pyFile := filepath.Join(dir, "mock_acp_require_catalog.py")
	if err := os.WriteFile(pyFile, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	drv := &dedicatedIdleACPTestDriver{
		scriptPath:          pyFile,
		idleTimeout:         time.Hour,
		requireModelCatalog: true,
	}

	// Subcase 1: Default/empty requested model + 3 consecutive poisoned spawns -> recovers on spawn=4
	// pre-prompt without ever sending session/prompt to spawns 1..3 or persisting poisoned native IDs.
	t.Run("pre_prompt_evicts_default_model_across_multiple_poisoned_spawns", func(t *testing.T) {
		stateFile := filepath.Join(dir, "req_state_1.txt")
		promptLog := filepath.Join(dir, "req_prompts_1.log")
		h := newACPHandle(drv, nil, worker.StartWorkerReq{
			SessionID: "sess_req_1",
			ExtraEnv:  []string{"MOCK_STATE_FILE=" + stateFile, "MOCK_PROMPT_LOG=" + promptLog, "MOCK_POISON_COUNT=3"},
		})
		h.resumeDelay = 0
		h.rebuildDelay = 5 * time.Millisecond
		defer func() { _ = h.Close() }()

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "hello"}); err != nil {
			t.Fatalf("Prompt failed: %v", err)
		}
		deltas, notices, outcome := collectACPTurn(t, h, 5*time.Second)
		if outcome != "completed" {
			t.Fatalf("expected completed on spawn=4, got %q (deltas=%q notices=%v)", outcome, deltas, notices)
		}
		if !strings.Contains(deltas, "spawn=4") || !strings.Contains(deltas, "sid=cat-sid-4") || !strings.Contains(deltas, "model=gemini-2.5-pro") {
			t.Fatalf("expected clean session created on healthy spawn=4, got %q", deltas)
		}
		if gotNID := h.NativeSessionID(); gotNID != "cat-sid-4" {
			t.Fatalf("expected NativeSessionID=cat-sid-4 (not poisoned cat-sid-1), got %q", gotNID)
		}
		rawLog, _ := os.ReadFile(promptLog)
		if strings.Contains(string(rawLog), "spawn=1") || strings.Contains(string(rawLog), "spawn=2") || strings.Contains(string(rawLog), "spawn=3") {
			t.Fatalf("must NOT send session/prompt to poisoned spawns 1..3, log=%q", string(rawLog))
		}
		joined := strings.Join(notices, "\n")
		if !strings.Contains(joined, "1/3") || !strings.Contains(joined, "2/3") || !strings.Contains(joined, "3/3") {
			t.Fatalf("expected numbered rebuild notices (1/3..3/3), got %q", joined)
		}
	})

	// Subcase 2: Persistent outage across all 4 spawns -> fails cleanly without sending any prompt,
	// does not persist poisoned nativeID, surfaces proxy/network hint, and recovers on Turn 2 (spawn=5).
	t.Run("persistent_outage_fails_with_proxy_hint_and_recovers_next_turn", func(t *testing.T) {
		stateFile := filepath.Join(dir, "req_state_2.txt")
		promptLog := filepath.Join(dir, "req_prompts_2.log")
		h := newACPHandle(drv, nil, worker.StartWorkerReq{
			SessionID: "sess_req_2",
			ExtraEnv:  []string{"MOCK_STATE_FILE=" + stateFile, "MOCK_PROMPT_LOG=" + promptLog, "MOCK_POISON_COUNT=4"},
		})
		h.resumeDelay = 0
		h.rebuildDelay = 5 * time.Millisecond
		defer func() { _ = h.Close() }()

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "during outage"}); err != nil {
			t.Fatalf("Prompt 1 failed: %v", err)
		}
		deltas1, notices1, outcome1 := collectACPTurn(t, h, 5*time.Second)
		if outcome1 != "failed" {
			t.Fatalf("expected failed after 4 poisoned spawns, got %q (deltas=%q notices=%v)", outcome1, deltas1, notices1)
		}
		if rawLog, _ := os.ReadFile(promptLog); strings.TrimSpace(string(rawLog)) != "" {
			t.Fatalf("must NOT send any session/prompt during unhydrated catalog outage, log=%q", string(rawLog))
		}
		if gotNID := h.NativeSessionID(); gotNID != "" {
			t.Fatalf("must NOT persist poisoned nativeID after outage failure, got %q", gotNID)
		}
		if !strings.Contains(strings.Join(notices1, "\n"), "代理或上游网络超时/EOF") {
			t.Fatalf("expected proxy/network diagnostic hint, got %v", notices1)
		}

		// Turn 2 after network recovers (spawn=5 healthy).
		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "after recovery"}); err != nil {
			t.Fatalf("Prompt 2 failed: %v", err)
		}
		deltas2, _, outcome2 := collectACPTurn(t, h, 5*time.Second)
		if outcome2 != "completed" || !strings.Contains(deltas2, "spawn=5") || !strings.Contains(deltas2, "sid=cat-sid-5") {
			t.Fatalf("expected clean Turn 2 recovery on spawn=5, got outcome=%q deltas=%q", outcome2, deltas2)
		}
	})

	// Subcase 3: Resuming an existing conversation whose currentModelId="" on a healthy server
	// must bind the first valid advertised model immediately on spawn=1 (zero wasted prompt attempts).
	t.Run("resumed_session_with_empty_current_model_binds_on_first_attempt", func(t *testing.T) {
		stateFile := filepath.Join(dir, "req_state_3.txt")
		promptLog := filepath.Join(dir, "req_prompts_3.log")
		h := newACPHandle(drv, nil, worker.StartWorkerReq{
			SessionID:       "sess_req_3",
			NativeSessionID: "existing-outage-sid",
			ExtraEnv:        []string{"MOCK_STATE_FILE=" + stateFile, "MOCK_PROMPT_LOG=" + promptLog, "MOCK_POISON_COUNT=0"},
		})
		h.resumeDelay = 0
		h.rebuildDelay = 5 * time.Millisecond
		defer func() { _ = h.Close() }()

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "continue"}); err != nil {
			t.Fatalf("Prompt failed: %v", err)
		}
		deltas, notices, outcome := collectACPTurn(t, h, 5*time.Second)
		if outcome != "completed" {
			t.Fatalf("expected completed on first attempt, got %q (deltas=%q notices=%v)", outcome, deltas, notices)
		}
		if !strings.Contains(deltas, "spawn=1") || !strings.Contains(deltas, "sid=existing-outage-sid") || !strings.Contains(deltas, "model=gemini-2.5-pro") {
			t.Fatalf("expected immediate model binding on spawn=1, got %q", deltas)
		}
		if strings.Contains(strings.Join(notices, "\n"), "自动重新建立会话") {
			t.Fatalf("should NOT need retry when server catalog is healthy, notices=%v", notices)
		}
	})

	// Subcase 4: Healthy catalog whose prompt persistently returns executor failure must only retry
	// once (total 2 spawns, not 4) to avoid pointless rebuild loops on deterministic failures.
	t.Run("healthy_catalog_executor_failure_retries_once_not_four_times", func(t *testing.T) {
		stateFile := filepath.Join(dir, "req_state_4.txt")
		h := newACPHandle(drv, nil, worker.StartWorkerReq{
			SessionID:       "sess_req_4",
			NativeSessionID: "existing-healthy-sid",
			ExtraEnv:        []string{"MOCK_STATE_FILE=" + stateFile, "MOCK_POISON_COUNT=0", "MOCK_ALWAYS_EXEC_FAIL=1"},
		})
		h.resumeDelay = 0
		h.rebuildDelay = 5 * time.Millisecond
		defer func() { _ = h.Close() }()

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "hello"}); err != nil {
			t.Fatalf("Prompt failed: %v", err)
		}
		_, _, outcome := collectACPTurn(t, h, 5*time.Second)
		if outcome != "failed" {
			t.Fatalf("expected failed, got %q", outcome)
		}
		rawCount, err := os.ReadFile(stateFile)
		if err != nil {
			t.Fatalf("read stateFile: %v", err)
		}
		if strings.TrimSpace(string(rawCount)) != "2" {
			t.Fatalf("expected exactly 2 spawns for healthy-catalog executor failure, got %q", strings.TrimSpace(string(rawCount)))
		}
	})
}
