package mock

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

// Adapter is an offline deterministic WorkerAdapter used for harness and integration testing.
type Adapter struct{}

func New() *Adapter { return &Adapter{} }

func (a *Adapter) Name() string { return "mock" }

func (a *Adapter) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{
		SupportsResume:  true,
		AllowBackground: true,
	}
}

func (a *Adapter) Start(_ context.Context, req worker.StartWorkerReq) (worker.WorkerHandle, error) {
	nativeID := req.NativeSessionID
	if nativeID == "" {
		nativeID = "mock_" + req.SessionID
	}
	return &handle{
		sessionID: req.SessionID,
		nativeID:  nativeID,
		events:    make(chan core.CanonicalEvent, 32),
	}, nil
}

type handle struct {
	mu        sync.Mutex
	closed    bool
	sessionID string
	nativeID  string
	events    chan core.CanonicalEvent
}

func (h *handle) Prompt(_ context.Context, input worker.PromptInput) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return fmt.Errorf("mock worker already closed")
	}

	payload, _ := json.Marshal(map[string]string{
		"delta": "mock-echo: " + input.Text,
	})
	h.events <- core.CanonicalEvent{
		SessionID: h.sessionID,
		Type:      core.EventWorkerDelta,
		Worker:    "mock",
		Timestamp: time.Now().UTC(),
		Payload:   payload,
	}
	return nil
}

func (h *handle) RespondApproval(_ context.Context, approvalID string, decision core.ApprovalDecision) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return fmt.Errorf("mock worker already closed")
	}
	payload, _ := json.Marshal(map[string]any{
		"approval_id": approvalID,
		"approved":    decision.Approved,
	})
	h.events <- core.CanonicalEvent{
		SessionID: h.sessionID,
		Type:      core.EventApprovalResolved,
		Worker:    "mock",
		Timestamp: time.Now().UTC(),
		Payload:   payload,
	}
	return nil
}

func (h *handle) Cancel(_ context.Context) error { return nil }

func (h *handle) NativeSessionID() string { return h.nativeID }

func (h *handle) Events() <-chan core.CanonicalEvent { return h.events }

func (h *handle) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.closed {
		h.closed = true
		close(h.events)
	}
	return nil
}
