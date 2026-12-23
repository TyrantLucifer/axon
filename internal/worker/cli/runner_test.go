package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

type shellTestDriver struct {
	name   string
	script string
}

func (d *shellTestDriver) Name() string { return d.name }

func (d *shellTestDriver) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{AllowBackground: true}
}

func (d *shellTestDriver) BuildTurn(_ worker.StartWorkerReq, _, _ string) TurnSpec {
	return TurnSpec{
		Command: "/bin/sh",
		Args:    []string{"-c", d.script},
	}
}

func (d *shellTestDriver) ParseLine(line []byte) ([]core.CanonicalEvent, string) {
	return []core.CanonicalEvent{{
		Type:    core.EventWorkerDelta,
		Payload: marshalPayload(map[string]string{"delta": string(line)}),
	}}, ""
}

func (d *shellTestDriver) NativeResumeCommand(_, _ string) (worker.NativeCommand, error) {
	return worker.NativeCommand{}, nil
}

func TestRunnerLargeStderrDoesNotDeadlock(t *testing.T) {
	// Write >256 KiB to stderr (well past the 16 KiB LimitReader and OS pipe buffer) then succeed.
	script := `dd if=/dev/zero bs=4096 count=70 2>/dev/null | tr '\0' 'e' >&2; echo "ok"`
	adapter := NewAdapter(&shellTestDriver{name: "stderr-test", script: script})
	h, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess_stderr"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer h.Close()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "go"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-h.Events():
			if ev.Type == core.EventSystemNotice {
				var p struct {
					Outcome string `json:"outcome"`
					Message string `json:"message"`
				}
				if err := json.Unmarshal(ev.Payload, &p); err != nil {
					t.Fatalf("unmarshal notice: %v", err)
				}
				if p.Outcome != "completed" || !strings.Contains(p.Message, "turn completed") {
					t.Fatalf("unexpected terminal notice: %+v", p)
				}
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for completion; stderr pipe likely deadlocked")
		}
	}
}

func TestRunnerTerminalNoticeGuaranteedWhenBufferFull(t *testing.T) {
	// Emit 700 lines (> 512 buffer capacity) before draining to verify terminal notice is never dropped.
	script := `i=0; while [ $i -lt 700 ]; do echo "line-$i"; i=$((i+1)); done`
	adapter := NewAdapter(&shellTestDriver{name: "burst-test", script: script})
	h, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess_burst"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer h.Close()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "burst"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	// Delay consumer briefly so producer fills the 512-item channel and blocks on emitGuaranteed.
	time.Sleep(150 * time.Millisecond)

	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-h.Events():
			if ev.Type == core.EventSystemNotice {
				var p struct {
					Outcome string `json:"outcome"`
					Message string `json:"message"`
				}
				if err := json.Unmarshal(ev.Payload, &p); err != nil {
					t.Fatalf("unmarshal notice: %v", err)
				}
				if p.Outcome != "completed" {
					t.Fatalf("expected outcome=completed, got %+v", p)
				}
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for guaranteed terminal notice after channel saturation")
		}
	}
}

func TestRunnerFailureAndCancelOutcomes(t *testing.T) {
	// 1. Failure outcome on non-zero exit
	failAdapter := NewAdapter(&shellTestDriver{name: "fail-test", script: `echo "boom" >&2; exit 2`})
	fh, err := failAdapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess_fail"})
	if err != nil {
		t.Fatalf("Start fail: %v", err)
	}
	defer fh.Close()
	if err := fh.Prompt(context.Background(), worker.PromptInput{Text: "fail"}); err != nil {
		t.Fatalf("Prompt fail: %v", err)
	}
	select {
	case ev := <-fh.Events():
		if ev.Type != core.EventSystemNotice {
			t.Fatalf("expected system notice, got %v", ev.Type)
		}
		var p struct {
			Outcome string `json:"outcome"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			t.Fatalf("unmarshal notice: %v", err)
		}
		if p.Outcome != "failed" || !strings.Contains(p.Message, "exited with error") {
			t.Fatalf("expected failed outcome, got %+v", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for failure notice")
	}

	// 2. Interrupted outcome on Cancel
	cancelAdapter := NewAdapter(&shellTestDriver{name: "cancel-test", script: `echo "started"; sleep 30`})
	ch, err := cancelAdapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess_cancel"})
	if err != nil {
		t.Fatalf("Start cancel: %v", err)
	}
	defer ch.Close()
	if err := ch.Prompt(context.Background(), worker.PromptInput{Text: "wait"}); err != nil {
		t.Fatalf("Prompt cancel: %v", err)
	}
	// Wait until first delta arrives so process is running, then Cancel.
	select {
	case ev := <-ch.Events():
		if ev.Type != core.EventWorkerDelta {
			t.Fatalf("expected initial delta, got %v", ev.Type)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for initial delta")
	}
	if err := ch.Cancel(context.Background()); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	select {
	case ev := <-ch.Events():
		if ev.Type != core.EventSystemNotice {
			t.Fatalf("expected system notice on cancel, got %v", ev.Type)
		}
		var p struct {
			Outcome string `json:"outcome"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			t.Fatalf("unmarshal notice: %v", err)
		}
		if p.Outcome != "interrupted" || !strings.Contains(p.Message, "turn interrupted") {
			t.Fatalf("expected interrupted outcome, got %+v", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for interrupted notice")
	}
}
