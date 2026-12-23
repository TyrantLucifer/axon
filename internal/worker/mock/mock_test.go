package mock

import (
	"context"
	"strings"
	"testing"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

func TestMockWorkerRoundTrip(t *testing.T) {
	adapter := New()
	h, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess_test"})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer h.Close()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "ping", SourceSurface: "tui"}); err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}

	ev := <-h.Events()
	if ev.Type != core.EventWorkerDelta || !strings.Contains(string(ev.Payload), "mock-echo: ping") {
		t.Fatalf("unexpected event: %+v", ev)
	}

	if err := h.RespondApproval(context.Background(), "appr_1", core.ApprovalDecision{Approved: true}); err != nil {
		t.Fatalf("RespondApproval failed: %v", err)
	}
	ev2 := <-h.Events()
	if ev2.Type != core.EventApprovalResolved {
		t.Fatalf("expected approval resolved event, got %+v", ev2)
	}
}
