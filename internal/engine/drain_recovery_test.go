package engine

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/worker"
)

type recordingMockAdapter struct {
	name    string
	mu      sync.Mutex
	prompts []string
}

func (a *recordingMockAdapter) Name() string        { return a.name }
func (a *recordingMockAdapter) DisplayName() string { return a.name }
func (a *recordingMockAdapter) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{SupportsResume: true}
}
func (a *recordingMockAdapter) Start(_ context.Context, req worker.StartWorkerReq) (worker.WorkerHandle, error) {
	return &recordingMockHandle{adapter: a, sid: req.SessionID, events: make(chan core.CanonicalEvent, 16)}, nil
}

type recordingMockHandle struct {
	adapter *recordingMockAdapter
	sid     string
	events  chan core.CanonicalEvent
	closed  atomic.Bool
	wg      sync.WaitGroup
}

func (h *recordingMockHandle) Prompt(_ context.Context, input worker.PromptInput) error {
	h.adapter.mu.Lock()
	h.adapter.prompts = append(h.adapter.prompts, input.Text)
	h.adapter.mu.Unlock()
	if h.closed.Load() {
		return nil
	}
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		if h.closed.Load() {
			return
		}
		h.events <- core.CanonicalEvent{
			SessionID: h.sid,
			Worker:    h.adapter.name,
			Type:      core.EventWorkerDelta,
			Payload:   []byte(`{"delta":"ok"}`),
			Timestamp: time.Now().UTC(),
		}
		h.events <- core.CanonicalEvent{
			SessionID: h.sid,
			Worker:    h.adapter.name,
			Type:      core.EventSystemNotice,
			Payload:   []byte(`{"message":"turn completed","outcome":"completed"}`),
			Timestamp: time.Now().UTC(),
		}
	}()
	return nil
}
func (h *recordingMockHandle) RespondApproval(context.Context, string, core.ApprovalDecision) error {
	return nil
}
func (h *recordingMockHandle) Cancel(context.Context) error { return nil }
func (h *recordingMockHandle) NativeSessionID() string      { return "" }
func (h *recordingMockHandle) Events() <-chan core.CanonicalEvent {
	return h.events
}
func (h *recordingMockHandle) Close() error {
	if h.closed.CompareAndSwap(false, true) {
		h.wg.Wait()
		close(h.events)
	}
	return nil
}

func TestDrainDefersPromptsAndReplaysAfterRestart(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "axon.db")

	st1, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store 1: %v", err)
	}
	defer st1.Close()

	adapter1 := &recordingMockAdapter{name: "mock"}
	mgr1 := NewManager(Options{
		DataDir: dataDir,
		Store:   st1,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr1.RegisterWorker(adapter1)
	defer mgr1.Close()

	sess, err := mgr1.CreateSession(ctx, "Upgrade Test Session", "", "mock")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Simulate axond entering drain mode.
	var draining atomic.Bool
	draining.Store(true)
	mgr1.SetDrainCheck(draining.Load)

	queued1, err := mgr1.SendPromptWithAttachments(ctx, sess.ID, "feishu", "升级好了吗", "auto", nil)
	if !queued1 || !errors.Is(err, core.ErrDeferredForUpgrade) {
		t.Fatalf("expected (true, ErrDeferredForUpgrade) during drain, got queued=%v err=%v", queued1, err)
	}
	queued2, err := mgr1.SendPromptWithQuote(ctx, sess.ID, "web", "顺便查下日志", "auto", "", nil)
	if !queued2 || !errors.Is(err, core.ErrDeferredForUpgrade) {
		t.Fatalf("expected quote prompt deferred during drain, got queued=%v err=%v", queued2, err)
	}
	// Internal background surfaces (scheduler/delegation/feishu-self-cmd) MUST NOT be deferred
	// so callers never record failure while replay executes later.
	for _, internalSurf := range []string{"scheduler", "delegation", "feishu-self-cmd"} {
		q, iErr := mgr1.SendPromptWithAttachments(ctx, sess.ID, internalSurf, "internal job", "auto", nil)
		if q || iErr == nil || errors.Is(iErr, core.ErrDeferredForUpgrade) {
			t.Fatalf("expected internal surface %q rejected without deferral, got queued=%v err=%v", internalSurf, q, iErr)
		}
	}
	// Crucial invariant: deferred prompts MUST NOT count as running sessions, otherwise drain would deadlock!
	if got := mgr1.RunningSessionCount(); got != 0 {
		t.Fatalf("expected RunningSessionCount == 0 while prompts are deferred, got %d", got)
	}
	if snaps := mgr1.ActiveSessionSnapshots(); len(snaps) != 0 {
		t.Fatalf("expected 0 active session snapshots, got %+v", snaps)
	}

	// Simulate axond restart: brand new Manager on the same SQLite store replays deferred prompts automatically.
	adapter2 := &recordingMockAdapter{name: "mock"}
	mgr2 := NewManager(Options{
		DataDir: dataDir,
		Store:   st1,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr2.RegisterWorker(adapter2)
	defer mgr2.Close()

	replayed := mgr2.ReplayDeferredPrompts(ctx)
	if replayed != 1 {
		t.Fatalf("expected 1 deferred prompt dispatched immediately for idle session (keeping 2nd durable in SQLite until turn 1 finishes), got %d", replayed)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		adapter2.mu.Lock()
		n := len(adapter2.prompts)
		adapter2.mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	adapter2.mu.Lock()
	gotPrompts := append([]string(nil), adapter2.prompts...)
	adapter2.mu.Unlock()
	if len(gotPrompts) != 2 || gotPrompts[0] != "升级好了吗" || gotPrompts[1] != "顺便查下日志" {
		t.Fatalf("expected both deferred prompts replayed in FIFO order across turn completion, got %v", gotPrompts)
	}
	// Once both have completed, replay must be idempotent (0 rows left in SQLite).
	if remaining := mgr2.ReplayDeferredPrompts(ctx); remaining != 0 {
		t.Fatalf("expected 0 prompts remaining after full replay, got %d", remaining)
	}
}

func TestDrainDefersAutoAlertAndInboxDispatchAndReplaysAfterRestart(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "axon.db")

	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	adapter1 := &recordingMockAdapter{name: "mock"}
	mgr1 := NewManager(Options{
		DataDir: dataDir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr1.RegisterWorker(adapter1)
	defer mgr1.Close()

	superSess, err := mgr1.GetOrCreateSuperSession(ctx)
	if err != nil {
		t.Fatalf("GetOrCreateSuperSession: %v", err)
	}

	inboxItem := core.InboxItem{
		ID:        "inb_drain_manual_1",
		SignalID:  "feishu:om_drain_manual_1",
		Zone:      "default",
		Level:     core.TriageP1,
		Title:     "[线上排障群] 批处理清洗任务执行失败",
		Summary:   "合规清洗任务执行失败",
		CreatedAt: time.Now().UTC(),
	}
	if err := mgr1.RecordInboxItem(ctx, inboxItem); err != nil {
		t.Fatalf("RecordInboxItem: %v", err)
	}

	// Enter upgrade drain mode.
	var draining atomic.Bool
	draining.Store(true)
	mgr1.SetDrainCheck(draining.Load)

	// 1. Auto-alert prompt targeting Super must be durably deferred (not hard-failed).
	queued, err := mgr1.SendPromptWithMode(ctx, superSess.ID, "feishu-auto-alert", "auto-alert payload during drain", "auto")
	if !queued || !errors.Is(err, core.ErrDeferredForUpgrade) {
		t.Fatalf("expected feishu-auto-alert deferred during drain, got queued=%v err=%v", queued, err)
	}

	// 2. Manual DispatchInbox during drain must succeed cleanly, link the inbox item, and defer execution.
	dispatchedSess, err := mgr1.DispatchInbox(ctx, inboxItem.ID, "mock", "")
	if err != nil {
		t.Fatalf("DispatchInbox during drain should not error, got: %v", err)
	}
	if dispatchedSess.ID == "" {
		t.Fatalf("expected created session ID from DispatchInbox")
	}
	gotItem, err := st.GetInboxItem(ctx, inboxItem.ID)
	if err != nil {
		t.Fatalf("GetInboxItem: %v", err)
	}
	if gotItem.LinkedSessionID != dispatchedSess.ID {
		t.Fatalf("expected inbox item linked to %s, got %q", dispatchedSess.ID, gotItem.LinkedSessionID)
	}

	// Drain invariant: neither deferred auto-alert nor deferred inbox dispatch may block drain.
	if got := mgr1.RunningSessionCount(); got != 0 {
		t.Fatalf("expected RunningSessionCount == 0 during drain, got %d", got)
	}

	// Simulate restart: new Manager on same SQLite replays both prompts automatically.
	adapter2 := &recordingMockAdapter{name: "mock"}
	mgr2 := NewManager(Options{
		DataDir: dataDir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr2.RegisterWorker(adapter2)
	defer mgr2.Close()

	if replayed := mgr2.ReplayDeferredPrompts(ctx); replayed != 2 {
		t.Fatalf("expected 2 deferred prompts replayed (auto-alert + manual inbox), got %d", replayed)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		adapter2.mu.Lock()
		n := len(adapter2.prompts)
		adapter2.mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	adapter2.mu.Lock()
	gotPrompts := append([]string(nil), adapter2.prompts...)
	adapter2.mu.Unlock()
	if len(gotPrompts) != 2 {
		t.Fatalf("expected 2 replayed prompts, got %d: %v", len(gotPrompts), gotPrompts)
	}
	if remaining := mgr2.ReplayDeferredPrompts(ctx); remaining != 0 {
		t.Fatalf("expected 0 remaining deferred prompts, got %d", remaining)
	}
}
