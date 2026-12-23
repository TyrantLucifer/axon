package feishubridge

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/config"
	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/engine"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/worker"
)

type bridgeTestMockAdapter struct {
	name    string
	mu      sync.Mutex
	prompts []string
}

func (a *bridgeTestMockAdapter) Name() string        { return a.name }
func (a *bridgeTestMockAdapter) DisplayName() string { return a.name }
func (a *bridgeTestMockAdapter) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{SupportsResume: true}
}
func (a *bridgeTestMockAdapter) Start(_ context.Context, req worker.StartWorkerReq) (worker.WorkerHandle, error) {
	return &bridgeTestMockHandle{adapter: a, sid: req.SessionID, events: make(chan core.CanonicalEvent, 8)}, nil
}

type bridgeTestMockHandle struct {
	adapter *bridgeTestMockAdapter
	sid     string
	events  chan core.CanonicalEvent
	closed  atomic.Bool
	wg      sync.WaitGroup
}

func (h *bridgeTestMockHandle) Prompt(_ context.Context, input worker.PromptInput) error {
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
			Payload:   []byte(`{"delta":"checked"}`),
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
func (h *bridgeTestMockHandle) RespondApproval(context.Context, string, core.ApprovalDecision) error {
	return nil
}
func (h *bridgeTestMockHandle) Cancel(context.Context) error       { return nil }
func (h *bridgeTestMockHandle) NativeSessionID() string            { return "" }
func (h *bridgeTestMockHandle) Events() <-chan core.CanonicalEvent { return h.events }
func (h *bridgeTestMockHandle) Close() error {
	if h.closed.CompareAndSwap(false, true) {
		h.wg.Wait()
		close(h.events)
	}
	return nil
}

func TestHandlePolledSignalAutoAlertDeferredDuringUpgradeDrain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "axon.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	adapter1 := &bridgeTestMockAdapter{name: "mock"}
	bus := core.NewEventBus()
	mgr1 := engine.NewManager(engine.Options{
		DataDir: tmpDir,
		Store:   st,
		Bus:     bus,
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr1.RegisterWorker(adapter1)
	defer mgr1.Close()

	var draining atomic.Bool
	draining.Store(true)
	mgr1.SetDrainCheck(draining.Load)

	cfg := config.Default()
	cfg.Feishu.UserIngestor.AutoDispatch.AutoAlertEnabled = true
	cfg.Feishu.UserIngestor.AutoDispatch.AutoAlertMinLevel = "P1"
	cfg.Feishu.UserIngestor.AutoDispatch.AutoAlertTarget = "super"
	cfg.Feishu.UserIngestor.AutoDispatch.NotifyFeishu = false
	cfg.Feishu.UserIngestor.AutoDispatch.MaxPerHour = 20

	cfgPath := filepath.Join(tmpDir, "config.json")
	if err := config.SaveFile(cfgPath, cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	client := lark.NewClient(lark.Credentials{DataDir: tmpDir}, 2, 5)
	b := NewBridge(ctx, bus, mgr1, client, nil, &cfg, cfgPath, tmpDir)

	// Send 2 P1 alerts while axond is draining for upgrade.
	for _, tc := range []struct {
		msgID   string
		content string
	}{
		{msgID: "om_drain_alert_1", content: "P1 告警：合规清洗任务执行失败"},
		{msgID: "om_drain_alert_2", content: "P1 告警：group 517 多作业失败待排查"},
	} {
		sig := core.Signal{
			ID:      "feishu:" + tc.msgID,
			Source:  "feishu_user_poller",
			Zone:    "default",
			ChatID:  "oc_test_alert_group",
			Sender:  "告警机器人",
			Content: tc.content,
			Metadata: map[string]string{
				"message_id":  tc.msgID,
				"chat_name":   "Acme任务排查群",
				"sender_type": "app",
			},
			CreatedAt: time.Now().UTC(),
		}
		if err := b.handlePolledSignal(ctx, sig, false); err != nil {
			t.Fatalf("handlePolledSignal(%s): %v", tc.msgID, err)
		}
	}

	// Verify both inbox items are linked to Super (no phantom unread badge!) and recorded in autoGuard.
	items, err := mgr1.ListInbox(ctx)
	if err != nil {
		t.Fatalf("ListInbox: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 inbox items, got %d", len(items))
	}
	superSess, err := mgr1.GetOrCreateSuperSession(ctx)
	if err != nil {
		t.Fatalf("GetOrCreateSuperSession: %v", err)
	}
	for _, it := range items {
		if it.LinkedSessionID != superSess.ID {
			t.Fatalf("expected inbox item %s linked to super session %s during drain, got %q", it.ID, superSess.ID, it.LinkedSessionID)
		}
	}
	if rec := b.autoGuard.Recent(); len(rec) != 2 {
		t.Fatalf("expected 2 recorded auto-dispatch entries, got %d", len(rec))
	}
	if got := mgr1.RunningSessionCount(); got != 0 {
		t.Fatalf("expected RunningSessionCount == 0 while draining, got %d", got)
	}

	// Simulate restart: new Manager on same SQLite replays both alerts sequentially onto Super.
	adapter2 := &bridgeTestMockAdapter{name: "mock"}
	mgr2 := engine.NewManager(engine.Options{
		DataDir: tmpDir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr2.RegisterWorker(adapter2)
	defer mgr2.Close()

	if n := mgr2.ReplayDeferredPrompts(ctx); n != 1 {
		t.Fatalf("expected 1st deferred alert replayed immediately for super, got %d", n)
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
		t.Fatalf("expected both deferred auto-alerts replayed after restart, got %d", len(gotPrompts))
	}
	if left := mgr2.ReplayDeferredPrompts(ctx); left != 0 {
		t.Fatalf("expected 0 deferred prompts remaining after replay, got %d", left)
	}
}
