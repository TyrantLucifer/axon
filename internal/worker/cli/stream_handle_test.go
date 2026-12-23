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

type mockPersistentStreamDriver struct {
	script      string
	resumedIDs  []string
	parseCustom func([]byte) ([]core.CanonicalEvent, string)
}

func (d *mockPersistentStreamDriver) Name() string { return "mock-stream" }
func (d *mockPersistentStreamDriver) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{SupportsResume: true, SupportsACP: true}
}
func (d *mockPersistentStreamDriver) BuildTurn(_ worker.StartWorkerReq, _, _ string) TurnSpec {
	return TurnSpec{Command: "sh", Args: []string{"-c", "true"}}
}
func (d *mockPersistentStreamDriver) BuildStreamSession(_ worker.StartWorkerReq, nativeID string) TurnSpec {
	if nativeID != "" {
		d.resumedIDs = append(d.resumedIDs, nativeID)
	}
	return TurnSpec{
		Command:  "bash",
		Args:     []string{"-c", d.script},
		ExtraEnv: []string{"MOCK_RESUME_ID=" + nativeID},
	}
}
func (d *mockPersistentStreamDriver) EncodeStreamPrompt(prompt string, _ worker.StartWorkerReq) ([]byte, error) {
	return json.Marshal(map[string]string{"prompt": prompt})
}
func (d *mockPersistentStreamDriver) ParseLine(line []byte) ([]core.CanonicalEvent, string) {
	if d.parseCustom != nil {
		return d.parseCustom(line)
	}
	var msg struct {
		Type   string `json:"type"`
		ConvID string `json:"conv_id"`
		Delta  string `json:"delta"`
	}
	if json.Unmarshal(line, &msg) != nil {
		return nil, ""
	}
	switch msg.Type {
	case "init":
		return nil, msg.ConvID
	case "delta":
		return []core.CanonicalEvent{{
			Type:    core.EventWorkerDelta,
			Payload: marshalPayload(map[string]string{"delta": msg.Delta}),
		}}, msg.ConvID
	case "done":
		return []core.CanonicalEvent{{
			Type:    core.EventSystemNotice,
			Payload: marshalPayload(map[string]string{"message": "turn completed (SUCCESS)", "outcome": "completed"}),
		}}, msg.ConvID
	}
	return nil, ""
}
func (d *mockPersistentStreamDriver) NativeResumeCommand(_, _ string) (worker.NativeCommand, error) {
	return worker.NativeCommand{}, nil
}

func waitTurnOutcome(t *testing.T, ch <-chan core.CanonicalEvent, timeout time.Duration) (delta string, notices []string, outcome string) {
	t.Helper()
	var buf strings.Builder
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("events channel closed unexpectedly (delta=%q, notices=%v)", buf.String(), notices)
			}
			switch ev.Type {
			case core.EventWorkerDelta:
				var p struct {
					Delta string `json:"delta"`
				}
				_ = json.Unmarshal(ev.Payload, &p)
				buf.WriteString(p.Delta)
			case core.EventSystemNotice:
				var p struct {
					Message string `json:"message"`
					Outcome string `json:"outcome"`
				}
				_ = json.Unmarshal(ev.Payload, &p)
				notices = append(notices, p.Message)
				if p.Outcome != "" {
					return buf.String(), notices, p.Outcome
				}
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for turn outcome (delta=%q, notices=%v)", buf.String(), notices)
		}
	}
}

func TestStreamHandleMultiTurnSingleProcessNoRestart(t *testing.T) {
	// Persistent bash loop that echoes its own PID on every stdin turn without exiting.
	script := `
echo '{"type":"init","conv_id":"conv-persistent-1"}'
while IFS= read -r line; do
  echo "{\"type\":\"delta\",\"conv_id\":\"conv-persistent-1\",\"delta\":\"pid=$$:\"}"
  echo '{"type":"done","conv_id":"conv-persistent-1"}'
done
`
	drv := &mockPersistentStreamDriver{script: script}
	adapter := NewAdapter(drv)
	h, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess-stream-1"})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = h.Close() }()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "turn 1"}); err != nil {
		t.Fatalf("Turn 1 Prompt failed: %v", err)
	}
	delta1, _, out1 := waitTurnOutcome(t, h.Events(), 5*time.Second)
	if out1 != "completed" || !strings.HasPrefix(delta1, "pid=") {
		t.Fatalf("unexpected Turn 1 result: outcome=%q delta=%q", out1, delta1)
	}

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "turn 2"}); err != nil {
		t.Fatalf("Turn 2 Prompt failed: %v", err)
	}
	delta2, _, out2 := waitTurnOutcome(t, h.Events(), 5*time.Second)
	if out2 != "completed" || delta2 != delta1 {
		t.Fatalf("expected Turn 2 to reuse same persistent PID %q, got delta=%q outcome=%q", delta1, delta2, out2)
	}
	if got := h.NativeSessionID(); got != "conv-persistent-1" {
		t.Fatalf("expected NativeSessionID=conv-persistent-1, got %q", got)
	}
}

func TestStreamHandleCancelAndRespawnWithResume(t *testing.T) {
	script := `
echo '{"type":"init","conv_id":"conv-resume-42"}'
while IFS= read -r line; do
  if [[ "$line" == *"hang"* ]]; then
    echo '{"type":"delta","conv_id":"conv-resume-42","delta":"working..."}'
    sleep 30
  else
    echo "{\"type\":\"delta\",\"conv_id\":\"conv-resume-42\",\"delta\":\"resumed=${MOCK_RESUME_ID}\"}"
    echo '{"type":"done","conv_id":"conv-resume-42"}'
  fi
done
`
	drv := &mockPersistentStreamDriver{script: script}
	h := newStreamHandle(drv, worker.StartWorkerReq{SessionID: "sess-stream-cancel"})
	defer func() { _ = h.Close() }()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "hang now"}); err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}
	// Wait until initial delta confirms process started & conv_id captured.
	select {
	case ev := <-h.Events():
		if ev.Type != core.EventWorkerDelta {
			t.Fatalf("expected delta, got %v", ev.Type)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for initial delta")
	}

	if err := h.Cancel(context.Background()); err != nil {
		t.Fatalf("Cancel failed: %v", err)
	}
	_, _, out1 := waitTurnOutcome(t, h.Events(), 5*time.Second)
	if out1 != "interrupted" {
		t.Fatalf("expected outcome=interrupted after Cancel, got %q", out1)
	}

	// Subsequent turn must respawn cleanly passing --resume=conv-resume-42.
	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "continue"}); err != nil {
		t.Fatalf("Prompt after Cancel failed: %v", err)
	}
	delta2, _, out2 := waitTurnOutcome(t, h.Events(), 5*time.Second)
	if out2 != "completed" || delta2 != "resumed=conv-resume-42" {
		t.Fatalf("expected resumed turn with conv-resume-42, got outcome=%q delta=%q", out2, delta2)
	}
}

func TestStreamHandleStallHeartbeatNotice(t *testing.T) {
	script := `
echo '{"type":"init","conv_id":"conv-hb"}'
while IFS= read -r line; do
  sleep 0.35
  echo '{"type":"delta","conv_id":"conv-hb","delta":"finished"}'
  echo '{"type":"done","conv_id":"conv-hb"}'
done
`
	drv := &mockPersistentStreamDriver{script: script}
	h := newStreamHandle(drv, worker.StartWorkerReq{SessionID: "sess-stream-hb"})
	h.stallInterval = 120 * time.Millisecond
	defer func() { _ = h.Close() }()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "slow work"}); err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}
	delta, notices, outcome := waitTurnOutcome(t, h.Events(), 5*time.Second)
	if outcome != "completed" || delta != "finished" {
		t.Fatalf("expected clean completion after heartbeat, got outcome=%q delta=%q", outcome, delta)
	}
	foundHeartbeat := false
	for _, n := range notices {
		if strings.Contains(n, "后台仍在运行") {
			foundHeartbeat = true
			break
		}
	}
	if !foundHeartbeat {
		t.Fatalf("expected silence heartbeat notice during slow turn, got notices=%v", notices)
	}
}

func TestStreamHandleImmediateCancelAndCleanEOFFailsClosed(t *testing.T) {
	t.Run("ImmediateCancelBeforeExecution", func(t *testing.T) {
		script := `
echo '{"type":"init","conv_id":"conv-imm"}'
while IFS= read -r line; do
  echo '{"type":"delta","conv_id":"conv-imm","delta":"should-not-complete"}'
  sleep 10
done
`
		drv := &mockPersistentStreamDriver{script: script}
		h := newStreamHandle(drv, worker.StartWorkerReq{SessionID: "sess-imm-cancel"})
		defer func() { _ = h.Close() }()

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "cancel me immediately"}); err != nil {
			t.Fatalf("Prompt failed: %v", err)
		}
		if err := h.Cancel(context.Background()); err != nil {
			t.Fatalf("immediate Cancel failed: %v", err)
		}
		_, _, outcome := waitTurnOutcome(t, h.Events(), 5*time.Second)
		if outcome != "interrupted" {
			t.Fatalf("expected outcome=interrupted on immediate Cancel, got %q", outcome)
		}
	})

	t.Run("CleanEOFWithoutTerminalResultFailsClosed", func(t *testing.T) {
		script := `
echo '{"type":"init","conv_id":"conv-eof"}'
IFS= read -r line
echo '{"type":"delta","conv_id":"conv-eof","delta":"partial"}'
exit 0
`
		drv := &mockPersistentStreamDriver{script: script}
		h := newStreamHandle(drv, worker.StartWorkerReq{SessionID: "sess-eof"})
		defer func() { _ = h.Close() }()

		if err := h.Prompt(context.Background(), worker.PromptInput{Text: "trigger eof"}); err != nil {
			t.Fatalf("Prompt failed: %v", err)
		}
		_, _, outcome := waitTurnOutcome(t, h.Events(), 5*time.Second)
		if outcome != "failed" {
			t.Fatalf("expected outcome=failed on unexpected clean EOF without terminal result, got %q", outcome)
		}
	})
}
