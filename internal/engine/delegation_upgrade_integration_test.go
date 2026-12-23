package engine

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/worker"
)

func TestDelegationUpgradeDrainCanaryReconcile(t *testing.T) {
	ctx, dataDir := context.Background(), t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	var active *Manager
	defer func() {
		if active != nil {
			active.Close()
		}
	}()
	newMgr := func() (*Manager, *recordingMockAdapter) {
		if active != nil {
			active.Close()
		}
		ad := &recordingMockAdapter{name: "mock"}
		active = NewManager(Options{DataDir: dataDir, Store: st, Bus: core.NewEventBus(), Router: core.NewRouter("mock", "mock")})
		active.RegisterWorker(ad)
		return active, ad
	}
	inspect := func(ad *recordingMockAdapter, sub string) (matched int, ps []string) {
		ad.mu.Lock()
		ps = append([]string(nil), ad.prompts...)
		ad.mu.Unlock()
		for _, s := range ps {
			if sub != "" && strings.Contains(s, sub) {
				matched++
			}
		}
		return matched, ps
	}
	mgr1, ad1 := newMgr()
	superSess, err := mgr1.GetOrCreateSuperSession(ctx)
	if err != nil {
		t.Fatalf("GetOrCreateSuperSession: %v", err)
	}
	var draining, canary atomic.Bool
	draining.Store(true)
	mgr1.SetDrainCheck(draining.Load)
	req := DelegateParams{Worker: "mock", Task: "upgrade-drain-task", RequestID: "req-upgrade-1"}
	t1, err1 := mgr1.DelegateSubtaskRich(ctx, superSess.ID, req)
	t2, err2 := mgr1.DelegateSubtaskRich(ctx, superSess.ID, req)
	if err1 != nil || err2 != nil {
		t.Fatalf("DelegateSubtaskRich unexpected err: err1=%v err2=%v", err1, err2)
	}
	if t1.ID == "" || t1.BatchID == "" || t1.ID != t2.ID || t1.BatchID != t2.BatchID || t1.Status != "deferred" || t2.Status != "deferred" {
		t.Fatalf("expected 1 deduplicated deferred task, got t1=%+v t2=%+v", t1, t2)
	}
	if _, ps1 := inspect(ad1, ""); mgr1.RunningSessionCount() != 0 || len(mgr1.ActiveSessionSnapshots()) != 0 || len(ps1) != 0 {
		t.Fatalf("expected idle mgr1 during drain, running=%d snaps=%d prompts=%v", mgr1.RunningSessionCount(), len(mgr1.ActiveSessionSnapshots()), ps1)
	}
	mgr2, ad2 := newMgr()
	canary.Store(true)
	mgr2.SetCanaryBusyCheck(canary.Load)
	mgr2.reconcileWork(ctx)
	if _, ps2 := inspect(ad2, ""); mgr2.RunningSessionCount() != 0 || len(ps2) != 0 {
		t.Fatalf("expected no dispatch during canary, running=%d prompts=%v", mgr2.RunningSessionCount(), ps2)
	}
	canary.Store(false)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(6)
	for i := 0; i < 6; i++ {
		go func() {
			defer wg.Done()
			<-start
			mgr2.reconcileWork(ctx)
		}()
	}
	close(start)
	wg.Wait()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if cb, _ := inspect(ad2, t1.BatchID); cb >= 1 && mgr2.RunningSessionCount() == 0 && len(mgr2.ActiveSessionSnapshots()) == 0 {
			break
		}
	}
	if cb, ps2 := inspect(ad2, t1.BatchID); cb != 1 || len(ps2) != 2 || mgr2.RunningSessionCount() != 0 {
		t.Fatalf("expected 1 dispatch + 1 callback (batchID=%q), got cb=%d running=%d prompts=%v", t1.BatchID, cb, mgr2.RunningSessionCount(), ps2)
	}
	mgr3, ad3 := newMgr()
	mgr3.reconcileWork(ctx)
	if _, ps3 := inspect(ad3, ""); mgr3.RunningSessionCount() != 0 || len(mgr3.ActiveSessionSnapshots()) != 0 || len(ps3) != 0 {
		t.Fatalf("expected no duplicate work on mgr3, running=%d snaps=%d prompts=%v", mgr3.RunningSessionCount(), len(mgr3.ActiveSessionSnapshots()), ps3)
	}
}

func TestInterruptedCallbackNoDoubleDelivery(t *testing.T) {
	m, _, a := delegationFixture(t)
	ctx := context.Background()
	parent, err := m.GetOrCreateSuperSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	slot, err := m.getOrCreateSlot(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"sent", "completed"} {
		d := core.DelegationTask{ID: "d-" + id, ParentSessionID: parent.ID, ChildSessionID: "c-" + id, BatchID: id, Status: "completed"}
		if err := m.store.AdmitDelegation(ctx, d, "", "", true); err != nil {
			t.Fatal(err)
		}
		if ok, err := m.store.SealDelegationBatch(ctx, id, parent.ID, true); err != nil || !ok {
			t.Fatal("not ready", err)
		}
		if ok, err := m.store.AdvanceCallback(ctx, id, "ready", "", "sending", "previous", ""); err != nil || !ok {
			t.Fatal("not claimed", err)
		}
		if _, err := m.appendAndPublish(slot, core.CanonicalEvent{SessionID: parent.ID, Type: core.EventUserMessage, SourceSurface: "super_callback", Payload: []byte(`{"delivery_id":"` + id + `"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.appendAndPublish(slot, core.CanonicalEvent{SessionID: parent.ID, Worker: "mock", Type: core.EventSystemNotice, Payload: []byte(`{"outcome":"completed"}`)}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		m.reconcileWork(ctx)
	}
	rows, err := m.store.UnfinishedBatches(ctx)
	if err != nil || len(rows) != 0 {
		t.Fatal("stranded callbacks", rows, err)
	}
	evs, err := m.ReplayEvents(ctx, parent.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var warnings int
	for _, ev := range evs {
		if ev.SourceSurface == "delegation" && strings.Contains(string(ev.Payload), "汇总异常") {
			warnings++
			if !strings.Contains(string(ev.Payload), "sent") {
				t.Fatal("false alarm", string(ev.Payload))
			}
		}
	}
	if warnings != 1 {
		t.Fatalf("warnings=%d", warnings)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.prompts) != 0 {
		t.Fatal("replayed uncertain callback")
	}
}

func TestDeletingDeferredParentRetractsWork(t *testing.T) {
	m, p, a := delegationFixture(t)
	ctx := context.Background()
	m.SetDrainCheck(func() bool { return true })
	d, err := m.DelegateSubtaskRich(ctx, p.ID, DelegateParams{Worker: "mock", Task: "cancel me"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteSession(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	m.SetDrainCheck(nil)
	m.reconcileWork(ctx)
	item, err := m.store.GetDelegationByChild(ctx, d.ChildSessionID)
	if err != nil || item.Status != "cancelled" {
		t.Fatal(item, err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.prompts) != 0 {
		t.Fatal("replayed deleted parent")
	}
}

func TestSyncWaitUnblocksOnUpgradeDrainWithoutDeadlock(t *testing.T) {
	ctx, dataDir := context.Background(), t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	childStarted := make(chan struct{}, 1)
	releaseChild := make(chan struct{})
	defer close(releaseChild)

	ad := &captureWorkerAdapter{
		name: "mock",
		onPrompt: func(h *captureWorkerHandle, _ worker.PromptInput) {
			select {
			case childStarted <- struct{}{}:
			default:
			}
			<-releaseChild
		},
	}

	mgr := NewManager(Options{
		DataDir: dataDir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	defer mgr.Close()
	mgr.RegisterWorker(ad)

	var draining atomic.Bool
	mgr.SetDrainCheck(draining.Load)

	parent, err := mgr.CreateSession(ctx, "Drain Wait Parent", "", "mock")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	caller := core.WorkerSessionContext{
		SessionID: parent.ID,
		Worker:    "mock",
		Zone:      "corp",
		TrustTier: "corp",
		Scopes:    []string{"agent:invoke", "agent:read"},
	}

	type waitResult struct {
		res core.InvokeAgentResult
		err error
	}
	doneCh := make(chan waitResult, 1)
	go func() {
		r, e := mgr.InvokeAgent(ctx, caller, core.InvokeAgentReq{
			Worker:     "mock",
			Task:       "long child task during drain",
			Wait:       true,
			TimeoutSec: 60,
		})
		doneCh <- waitResult{res: r, err: e}
	}()

	select {
	case <-childStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("child task never started")
	}

	// Daemon enters upgrade Drain while parent Worker is synchronously waiting!
	draining.Store(true)

	select {
	case out := <-doneCh:
		if out.err != nil {
			t.Fatalf("wait=true InvokeAgent returned error on drain: %v", out.err)
		}
		if out.res.ChildSessionID == "" || out.res.DelegationID == "" {
			t.Fatalf("expected child/delegation IDs preserved on drain unblock, got %+v", out.res)
		}
		// Durable child delegation must remain intact (not deleted or corrupted).
		dlg, dErr := st.GetDelegationByID(ctx, out.res.DelegationID)
		if dErr != nil || dlg.Status == "cancelled" {
			t.Fatalf("expected durable delegation preserved on drain, got dlg=%+v err=%v", dlg, dErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("DEADLOCK: wait=true InvokeAgent failed to unblock when upgrade Drain started")
	}

	// New wait=true call while already draining must immediately return deferred + recoverable=true without blocking!
	defRes, err := mgr.InvokeAgent(ctx, caller, core.InvokeAgentReq{
		Worker:     "mock",
		Task:       "task submitted during drain",
		Wait:       true,
		TimeoutSec: 60,
	})
	if err != nil {
		t.Fatalf("InvokeAgent(wait=true) during drain failed: %v", err)
	}
	if defRes.Status != "deferred" || !defRes.Recoverable {
		t.Fatalf("expected immediate deferred + recoverable=true during drain, got %+v", defRes)
	}
}

func TestCancelledDeferredDelegationDoesNotResurrectAfterUpgradeRestart(t *testing.T) {
	ctx, dataDir := context.Background(), t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	// Process 1: daemon enters Drain, parent spawns deferred child, then cancels it via CancelAgent.
	mgr1 := NewManager(Options{
		DataDir: dataDir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	ad1 := &recordingMockAdapter{name: "mock"}
	mgr1.RegisterWorker(ad1)
	mgr1.SetDrainCheck(func() bool { return true })

	parent, err := mgr1.CreateSession(ctx, "Deferred Cancel Parent", "", "mock")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	caller := core.WorkerSessionContext{
		SessionID: parent.ID,
		Worker:    "mock",
		Zone:      "corp",
		TrustTier: "corp",
		Scopes:    []string{"agent:invoke", "agent:read"},
	}

	res, err := mgr1.InvokeAgent(ctx, caller, core.InvokeAgentReq{
		Worker:     "mock",
		Task:       "must not resurrect after upgrade",
		RequestID:  "req-cancel-deferred-1",
		Wait:       true,
		TimeoutSec: 30,
	})
	if err != nil {
		t.Fatalf("InvokeAgent during drain: %v", err)
	}
	if res.Status != "deferred" || !res.Recoverable {
		t.Fatalf("expected deferred status, got %+v", res)
	}

	cancelRes, err := mgr1.CancelAgent(ctx, caller, res.ChildSessionID)
	if err != nil {
		t.Fatalf("CancelAgent on deferred child: %v", err)
	}
	if !cancelRes.Cancelled || cancelRes.Status != "cancelled" {
		t.Fatalf("expected deferred child cancelled, got %+v", cancelRes)
	}
	_ = mgr1.Close()

	// Process 2: upgraded daemon starts cleanly (drain cleared) and reconciles durable work.
	mgr2 := NewManager(Options{
		DataDir: dataDir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	defer mgr2.Close()
	ad2 := &recordingMockAdapter{name: "mock"}
	mgr2.RegisterWorker(ad2)
	mgr2.reconcileWork(ctx)

	dlg, err := st.GetDelegationByID(ctx, res.DelegationID)
	if err != nil {
		t.Fatalf("GetDelegationByID after restart: %v", err)
	}
	if dlg.Status != "cancelled" {
		t.Fatalf("cancelled deferred delegation resurrected after upgrade restart: %+v", dlg)
	}
	ad2.mu.Lock()
	prompts := append([]string(nil), ad2.prompts...)
	ad2.mu.Unlock()
	if len(prompts) != 0 {
		t.Fatalf("expected zero prompts dispatched after upgrade restart for cancelled deferred task, got %v", prompts)
	}
}
