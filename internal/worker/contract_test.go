package worker_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
	"github.com/TyrantLucifer/axon/internal/worker/cli"
	"github.com/TyrantLucifer/axon/internal/worker/mock"
)

type contractOptions struct {
	// expectTerminalNotice requires a normal turn to conclude with an EventSystemNotice
	// carrying structured JSON {"outcome": "completed"}.
	expectTerminalNotice bool
}

// verifyWorkerHandleContract verifies the full WorkerHandle lifecycle contract:
//  1. Normal turn produces assistant delta + terminal EventSystemNotice with outcome="completed".
//  2. Cancel is idempotent and safe when idle or active.
//  3. Close is idempotent and closes Events() promptly without deadlocking.
//  4. Prompt after Close returns an error without panicking or blocking.
func verifyWorkerHandleContract(t *testing.T, start func(t *testing.T) worker.WorkerHandle) {
	t.Helper()
	verifyWorkerHandleContractWithOpts(t, start, contractOptions{expectTerminalNotice: true})
}

func verifyWorkerHandleContractWithOpts(t *testing.T, start func(t *testing.T) worker.WorkerHandle, opts contractOptions) {
	t.Helper()

	t.Run("NormalTurnProducesDeltaAndTerminalNotice", func(t *testing.T) {
		h := start(t)
		defer func() { _ = h.Close() }()

		const promptText = "hello contract"
		if err := h.Prompt(context.Background(), worker.PromptInput{
			Text:          promptText,
			SourceSurface: "test",
		}); err != nil {
			t.Fatalf("Prompt failed: %v", err)
		}

		deadline := time.After(5 * time.Second)
		var (
			gotDelta    bool
			deltaText   strings.Builder
			gotTerminal bool
		)
		for {
			select {
			case ev, ok := <-h.Events():
				if !ok {
					t.Fatalf("Events channel closed before turn completed (gotDelta=%v, gotTerminal=%v)", gotDelta, gotTerminal)
				}
				switch ev.Type {
				case core.EventWorkerDelta:
					var p struct {
						Delta string `json:"delta"`
					}
					if err := json.Unmarshal(ev.Payload, &p); err != nil {
						t.Fatalf("unmarshal delta payload %q: %v", string(ev.Payload), err)
					}
					if p.Delta != "" {
						gotDelta = true
						deltaText.WriteString(p.Delta)
					}
					if !opts.expectTerminalNotice && gotDelta {
						if !strings.Contains(deltaText.String(), promptText) {
							t.Fatalf("expected delta to include %q, got %q", promptText, deltaText.String())
						}
						return
					}
				case core.EventSystemNotice:
					var p struct {
						Outcome string `json:"outcome"`
						Message string `json:"message"`
					}
					if err := json.Unmarshal(ev.Payload, &p); err != nil {
						t.Fatalf("unmarshal system notice payload %q: %v", string(ev.Payload), err)
					}
					if p.Outcome != "" {
						if p.Outcome != "completed" {
							t.Fatalf("expected terminal outcome=%q, got %q (message=%q)", "completed", p.Outcome, p.Message)
						}
						gotTerminal = true
						if !gotDelta {
							t.Fatalf("received terminal notice before any assistant delta")
						}
						if !strings.Contains(deltaText.String(), promptText) {
							t.Fatalf("expected assistant delta to include %q, got %q", promptText, deltaText.String())
						}
						return
					}
				}
			case <-deadline:
				t.Fatalf("timed out waiting for turn completion (gotDelta=%v, gotTerminal=%v)", gotDelta, gotTerminal)
			}
		}
	})

	t.Run("CancelIsIdempotentWhenIdle", func(t *testing.T) {
		h := start(t)
		defer func() { _ = h.Close() }()

		if err := h.Cancel(context.Background()); err != nil {
			t.Fatalf("first idle Cancel failed: %v", err)
		}
		if err := h.Cancel(context.Background()); err != nil {
			t.Fatalf("second idle Cancel failed: %v", err)
		}
		// Handle should remain usable after idle cancellation.
		if err := h.Prompt(context.Background(), worker.PromptInput{
			Text:          "after idle cancel",
			SourceSurface: "test",
		}); err != nil {
			t.Fatalf("Prompt after idle Cancel failed: %v", err)
		}
		select {
		case ev, ok := <-h.Events():
			if !ok {
				t.Fatalf("Events channel closed unexpectedly after idle Cancel")
			}
			if ev.Type != core.EventWorkerDelta && ev.Type != core.EventSystemNotice {
				t.Fatalf("unexpected event after idle Cancel: %v", ev.Type)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for event after idle Cancel")
		}
	})

	t.Run("CloseIsIdempotentAndClosesEventsPromptly", func(t *testing.T) {
		h := start(t)

		closeDone := make(chan error, 1)
		go func() {
			if err := h.Close(); err != nil {
				closeDone <- err
				return
			}
			closeDone <- h.Close()
		}()

		select {
		case err := <-closeDone:
			if err != nil {
				t.Fatalf("idempotent Close failed: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("Close timed out or deadlocked")
		}

		// Drain any buffered events and ensure Events() is closed promptly.
		deadline := time.After(2 * time.Second)
		for {
			select {
			case _, ok := <-h.Events():
				if !ok {
					return
				}
			case <-deadline:
				t.Fatalf("Events() channel did not close promptly after Close()")
			}
		}
	})

	t.Run("PromptAfterCloseReturnsError", func(t *testing.T) {
		h := start(t)
		if err := h.Close(); err != nil {
			t.Fatalf("Close failed: %v", err)
		}

		errCh := make(chan error, 1)
		go func() {
			errCh <- h.Prompt(context.Background(), worker.PromptInput{
				Text:          "should fail",
				SourceSurface: "test",
			})
		}()

		select {
		case err := <-errCh:
			if err == nil {
				t.Fatalf("expected error calling Prompt after Close, got nil")
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("Prompt after Close blocked instead of returning an error")
		}
	})
}

type contractShellDriver struct {
	name   string
	script string
}

func (d *contractShellDriver) Name() string { return d.name }

func (d *contractShellDriver) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{AllowBackground: true}
}

func (d *contractShellDriver) BuildTurn(_ worker.StartWorkerReq, _, prompt string) cli.TurnSpec {
	if d.script != "" {
		return cli.TurnSpec{
			Command: "/bin/sh",
			Args:    []string{"-c", d.script},
		}
	}
	return cli.TurnSpec{
		Command: "/bin/sh",
		Args:    []string{"-c", `printf 'shell-echo: %s\n' "$1"`, "--", prompt},
	}
}

func (d *contractShellDriver) ParseLine(line []byte) ([]core.CanonicalEvent, string) {
	payload, _ := json.Marshal(map[string]string{"delta": string(line)})
	return []core.CanonicalEvent{{
		Type:    core.EventWorkerDelta,
		Payload: payload,
	}}, "shell_native_1"
}

func (d *contractShellDriver) NativeResumeCommand(_, _ string) (worker.NativeCommand, error) {
	return worker.NativeCommand{}, nil
}

func TestMockWorkerHandleContract(t *testing.T) {
	adapter := mock.New()
	// mock.New() is a synchronous single-event test double (no terminal notice) preserved for
	// existing mock_test.go round-trip expectations; verify all lifecycle & safety invariants.
	verifyWorkerHandleContractWithOpts(t, func(t *testing.T) worker.WorkerHandle {
		t.Helper()
		h, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess_contract_mock"})
		if err != nil {
			t.Fatalf("mock Start failed: %v", err)
		}
		return h
	}, contractOptions{expectTerminalNotice: false})
}

func TestCLIRunnerWorkerHandleContract(t *testing.T) {
	adapter := cli.NewAdapter(&contractShellDriver{name: "contract-shell"})
	verifyWorkerHandleContract(t, func(t *testing.T) worker.WorkerHandle {
		t.Helper()
		h, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess_contract_cli"})
		if err != nil {
			t.Fatalf("cli Start failed: %v", err)
		}
		return h
	})

	t.Run("CancelIsIdempotentWhenActive", func(t *testing.T) {
		slowAdapter := cli.NewAdapter(&contractShellDriver{
			name:   "contract-shell-cancel",
			script: `echo "started"; sleep 30`,
		})
		h, err := slowAdapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess_contract_cancel"})
		if err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		defer func() { _ = h.Close() }()

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "wait", SourceSurface: "test"}); err != nil {
			t.Fatalf("Prompt failed: %v", err)
		}

		// Wait for initial delta proving child process is actively running.
		select {
		case ev, ok := <-h.Events():
			if !ok || ev.Type != core.EventWorkerDelta {
				t.Fatalf("expected initial delta event, got ok=%v type=%v", ok, ev.Type)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for active turn delta")
		}

		if err := h.Cancel(context.Background()); err != nil {
			t.Fatalf("first active Cancel failed: %v", err)
		}
		if err := h.Cancel(context.Background()); err != nil {
			t.Fatalf("second active Cancel failed: %v", err)
		}

		deadline := time.After(5 * time.Second)
		for {
			select {
			case ev, ok := <-h.Events():
				if !ok {
					t.Fatalf("Events closed before interrupted notice")
				}
				if ev.Type == core.EventSystemNotice {
					var p struct {
						Outcome string `json:"outcome"`
					}
					if err := json.Unmarshal(ev.Payload, &p); err != nil {
						t.Fatalf("unmarshal notice: %v", err)
					}
					if p.Outcome == "interrupted" {
						return
					}
					t.Fatalf("expected outcome=interrupted, got %q", p.Outcome)
				}
			case <-deadline:
				t.Fatalf("timed out waiting for interrupted notice after active Cancel")
			}
		}
	})

	t.Run("CloseWhileActiveTerminatesPromptly", func(t *testing.T) {
		slowAdapter := cli.NewAdapter(&contractShellDriver{
			name:   "contract-shell-close",
			script: `echo "running"; sleep 30`,
		})
		h, err := slowAdapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess_contract_close_active"})
		if err != nil {
			t.Fatalf("Start failed: %v", err)
		}

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "block", SourceSurface: "test"}); err != nil {
			t.Fatalf("Prompt failed: %v", err)
		}

		select {
		case ev, ok := <-h.Events():
			if !ok || ev.Type != core.EventWorkerDelta {
				t.Fatalf("expected initial delta event, got ok=%v type=%v", ok, ev.Type)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for running delta")
		}

		closeDone := make(chan error, 1)
		go func() {
			if err := h.Close(); err != nil {
				closeDone <- err
				return
			}
			closeDone <- h.Close()
		}()

		select {
		case err := <-closeDone:
			if err != nil {
				t.Fatalf("Close while active failed: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("Close while active timed out or deadlocked")
		}

		// Ensure Events() is closed after draining any buffered events.
		deadline := time.After(2 * time.Second)
		for {
			select {
			case _, ok := <-h.Events():
				if !ok {
					goto closed
				}
			case <-deadline:
				t.Fatalf("Events() channel did not close after Close while active")
			}
		}
	closed:
		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "after active close"}); err == nil {
			t.Fatalf("expected error from Prompt after active Close, got nil")
		}
	})
}

type contractStreamDriver struct{}

func (d *contractStreamDriver) Name() string { return "contract-stream" }
func (d *contractStreamDriver) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{SupportsResume: true, SupportsACP: true}
}
func (d *contractStreamDriver) BuildTurn(_ worker.StartWorkerReq, _, _ string) cli.TurnSpec {
	return cli.TurnSpec{Command: "sh", Args: []string{"-c", "true"}}
}
func (d *contractStreamDriver) BuildStreamSession(_ worker.StartWorkerReq, _ string) cli.TurnSpec {
	return cli.TurnSpec{
		Command: "bash",
		Args: []string{"-c", `
echo 'INIT:stream-contract-1'
while IFS= read -r line; do
  echo "DELTA:$line"
  echo "DONE"
done
`},
	}
}
func (d *contractStreamDriver) EncodeStreamPrompt(prompt string, _ worker.StartWorkerReq) ([]byte, error) {
	return []byte(prompt), nil
}
func (d *contractStreamDriver) ParseLine(line []byte) ([]core.CanonicalEvent, string) {
	s := string(line)
	switch {
	case strings.HasPrefix(s, "INIT:"):
		return nil, strings.TrimPrefix(s, "INIT:")
	case strings.HasPrefix(s, "DELTA:"):
		p, _ := json.Marshal(map[string]string{"delta": strings.TrimPrefix(s, "DELTA:")})
		return []core.CanonicalEvent{{Type: core.EventWorkerDelta, Payload: p}}, ""
	case s == "DONE":
		p, _ := json.Marshal(map[string]string{"message": "turn completed", "outcome": "completed"})
		return []core.CanonicalEvent{{Type: core.EventSystemNotice, Payload: p}}, ""
	}
	return nil, ""
}
func (d *contractStreamDriver) NativeResumeCommand(_, _ string) (worker.NativeCommand, error) {
	return worker.NativeCommand{}, nil
}

func TestPersistentStreamHandleContract(t *testing.T) {
	adapter := cli.NewAdapter(&contractStreamDriver{})
	verifyWorkerHandleContract(t, func(t *testing.T) worker.WorkerHandle {
		h, err := adapter.Start(context.Background(), worker.StartWorkerReq{
			SessionID: "contract-stream-sess",
		})
		if err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		return h
	})
}

type contractACPDriver struct {
	script string
}

func (d *contractACPDriver) Name() string { return "contract-acp" }
func (d *contractACPDriver) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{SupportsACP: true, SupportsResume: true}
}
func (d *contractACPDriver) BuildTurn(_ worker.StartWorkerReq, _, _ string) cli.TurnSpec {
	return cli.TurnSpec{Command: "true"}
}
func (d *contractACPDriver) ParseLine(_ []byte) ([]core.CanonicalEvent, string) { return nil, "" }
func (d *contractACPDriver) NativeResumeCommand(_, _ string) (worker.NativeCommand, error) {
	return worker.NativeCommand{}, nil
}
func (d *contractACPDriver) BuildACPConfig(_ worker.StartWorkerReq) cli.ACPConfig {
	return cli.ACPConfig{
		Command:      "python3",
		Args:         []string{"-u", "-c", d.script},
		AutoApprove:  true,
		SharedDaemon: true,
	}
}

func TestACPHandleContract(t *testing.T) {
	script := `
import json, sys, threading, time
lock = threading.Lock()
cancelled = set()
seq = 0
def send(obj):
    with lock:
        sys.stdout.write(json.dumps(obj) + "\n")
        sys.stdout.flush()
def run_prompt(rid, sid, blocks):
    txt = "".join(b.get("text", "") for b in blocks if b.get("type") == "text")
    if "long-running" in txt or "slow" in txt:
        for _ in range(100):
            if sid in cancelled:
                cancelled.discard(sid)
                send({"jsonrpc": "2.0", "id": rid, "result": {"stopReason": "cancelled"}})
                return
            time.sleep(0.05)
    send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": sid, "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": txt}}}})
    send({"jsonrpc": "2.0", "id": rid, "result": {"stopReason": "end_turn"}})
for line in sys.stdin:
    line = line.strip()
    if not line: continue
    msg = json.loads(line)
    m, rid, params = msg.get("method", ""), msg.get("id"), msg.get("params") or {}
    if m == "initialize":
        send({"jsonrpc": "2.0", "id": rid, "result": {"protocolVersion": 1, "agentCapabilities": {"sessionCapabilities": {"close": {}}}}})
    elif m == "session/new":
        seq += 1
        send({"jsonrpc": "2.0", "id": rid, "result": {"sessionId": f"s-{seq}"}})
    elif m == "session/prompt":
        threading.Thread(target=run_prompt, args=(rid, params.get("sessionId"), params.get("prompt") or []), daemon=True).start()
    elif m == "session/cancel":
        cancelled.add(params.get("sessionId"))
    elif m == "session/close":
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
`
	adapter := cli.NewAdapter(&contractACPDriver{script: script})
	defer func() { _ = adapter.Close() }()
	verifyWorkerHandleContract(t, func(t *testing.T) worker.WorkerHandle {
		h, err := adapter.Start(context.Background(), worker.StartWorkerReq{
			SessionID: "contract-acp-sess",
			Workdir:   t.TempDir(),
		})
		if err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		return h
	})
}

type contractCodexAppDriver struct {
	script string
}

func (d *contractCodexAppDriver) Name() string { return "contract-codex-app" }
func (d *contractCodexAppDriver) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{SupportsResume: true}
}
func (d *contractCodexAppDriver) BuildTurn(_ worker.StartWorkerReq, _, _ string) cli.TurnSpec {
	return cli.TurnSpec{Command: "true"}
}
func (d *contractCodexAppDriver) ParseLine(_ []byte) ([]core.CanonicalEvent, string) { return nil, "" }
func (d *contractCodexAppDriver) NativeResumeCommand(_, _ string) (worker.NativeCommand, error) {
	return worker.NativeCommand{}, nil
}
func (d *contractCodexAppDriver) BuildAppServerConfig(_ worker.StartWorkerReq) cli.CodexAppServerConfig {
	return cli.CodexAppServerConfig{
		Command:      "python3",
		Args:         []string{"-u", "-c", d.script},
		SharedDaemon: true,
	}
}
func (d *contractCodexAppDriver) PreferAppServer() bool { return true }

func TestCodexAppServerHandleContract(t *testing.T) {
	script := `
import json, sys, threading, time
lock = threading.Lock()
interrupted = set()
tseq = 0
turn_seq = 0
def send(obj):
    with lock:
        sys.stdout.write(json.dumps(obj) + "\n")
        sys.stdout.flush()
def run_turn(tid, turn_id, txt):
    if "long-running" in txt or "slow" in txt:
        for _ in range(100):
            if turn_id in interrupted:
                interrupted.discard(turn_id)
                send({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": turn_id, "status": "interrupted"}}})
                return
            time.sleep(0.05)
    send({"method": "item/agentMessage/delta", "params": {"threadId": tid, "turnId": turn_id, "itemId": "m1", "delta": txt}})
    send({"method": "item/completed", "params": {"threadId": tid, "turnId": turn_id, "item": {"id": "m1", "type": "agentMessage", "text": txt}}})
    send({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": turn_id, "status": "completed"}}})
for line in sys.stdin:
    line = line.strip()
    if not line: continue
    msg = json.loads(line)
    m, rid, params = msg.get("method", ""), msg.get("id"), msg.get("params") or {}
    if m == "initialize":
        send({"id": rid, "result": {}})
    elif m == "thread/start":
        tseq += 1
        send({"id": rid, "result": {"thread": {"id": f"t-{tseq}"}}})
    elif m == "turn/start":
        turn_seq += 1
        tid = params.get("threadId")
        turn_id = f"turn-{turn_seq}"
        txt = "".join(b.get("text", "") for b in (params.get("input") or []) if b.get("type") == "text")
        send({"id": rid, "result": {"turn": {"id": turn_id, "status": "inProgress"}}})
        threading.Thread(target=run_turn, args=(tid, turn_id, txt), daemon=True).start()
    elif m == "turn/interrupt":
        interrupted.add(params.get("turnId"))
        send({"id": rid, "result": {}})
    elif m == "thread/unsubscribe":
        send({"id": rid, "result": {"status": "unsubscribed"}})
`
	adapter := cli.NewAdapter(&contractCodexAppDriver{script: script})
	defer func() { _ = adapter.Close() }()
	verifyWorkerHandleContract(t, func(t *testing.T) worker.WorkerHandle {
		h, err := adapter.Start(context.Background(), worker.StartWorkerReq{
			SessionID: "contract-codex-app-sess",
			Workdir:   t.TempDir(),
		})
		if err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		return h
	})
}
