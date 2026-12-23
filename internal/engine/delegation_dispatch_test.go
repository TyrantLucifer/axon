package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/worker"
)

func delegationFixture(t *testing.T) (*Manager, core.Session, *recordingMockAdapter) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	m := NewManager(Options{DataDir: dir, Store: st, Bus: core.NewEventBus(), Router: core.NewRouter("mock", "mock")})
	t.Cleanup(func() { m.Close() })
	a := &recordingMockAdapter{name: "mock"}
	m.RegisterWorker(a)
	p, err := m.CreateSession(context.Background(), "Parent", "", "mock")
	if err != nil {
		t.Fatal(err)
	}
	return m, p, a
}

func TestDelegationDrainRestartAndConcurrentRecovery(t *testing.T) {
	m, p, a := delegationFixture(t)
	ctx := context.Background()
	slot, err := m.getOrCreateSlot(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	slot.mu.Lock()
	slot.running = true
	slot.mu.Unlock()
	m.SetDrainCheck(func() bool { return true })
	var wg sync.WaitGroup
	results := make(chan core.DelegationTask, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := m.DelegateSubtask(ctx, p.ID, "", "mock", "do this once")
			if err != nil {
				t.Error(err)
				return
			}
			results <- d
		}()
	}
	wg.Wait()
	close(results)
	first := <-results
	if first.Status != "deferred" {
		t.Fatalf("not deferred: %+v", first)
	}
	for d := range results {
		if d.ID != first.ID || d.ChildSessionID != first.ChildSessionID {
			t.Fatalf("duplicate: %+v", d)
		}
	}
	slot.mu.Lock()
	slot.running = false
	slot.activeBatchID = ""
	slot.mu.Unlock()
	if m.RunningSessionCount() != 0 {
		t.Fatal("deferred child blocks upgrade")
	}
	m.Close()

	next := NewManager(Options{DataDir: m.dataDir, Store: m.store, Bus: core.NewEventBus(), Router: core.NewRouter("mock", "mock")})
	next.RegisterWorker(a)
	defer next.Close()
	next.SetCanaryBusyCheck(func() bool { return true })
	next.reconcileDelegations(ctx)
	d, err := m.store.GetDelegationByChild(ctx, first.ChildSessionID)
	if err != nil || d.Status != "deferred" {
		t.Fatalf("premature canary replay: %+v %v", d, err)
	}
	next.SetCanaryBusyCheck(nil)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); next.reconcileDelegations(ctx) }()
	}
	wg.Wait()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		d, err = m.store.GetDelegationByChild(ctx, first.ChildSessionID)
		if err == nil && d.Status == "completed" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if err != nil || d.Status != "completed" || d.ResultSummary != "ok" {
		t.Fatalf("did not resume %+v %v", d, err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.prompts) != 1 {
		t.Fatalf("expected single prompt: %v", a.prompts)
	}
}

func TestDelegationRequestIdentityAndUnknownExecution(t *testing.T) {
	m, p, a := delegationFixture(t)
	ctx := context.Background()
	m.SetDrainCheck(func() bool { return true })
	params := DelegateParams{RequestID: "request1", Task: "do this", Worker: "mock"}
	d, err := m.DelegateSubtaskRich(ctx, p.ID, params)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := m.DelegateSubtaskRich(ctx, p.ID, params); err != nil || got.ID != d.ID {
		t.Fatalf("retry: %+v %v", got, err)
	}
	modified := params
	modified.Task = "different"
	if _, err := m.DelegateSubtaskRich(ctx, p.ID, modified); err == nil {
		t.Fatal("same key should reject different task")
	}
	params.RequestID = "request2"
	second, err := m.DelegateSubtaskRich(ctx, p.ID, params)
	if err != nil || second.ID == d.ID {
		t.Fatalf("explicit repeats should be separate: %+v %v", second, err)
	}
	for _, item := range []core.DelegationTask{d, second} {
		if ok, err := m.store.ClaimDelegation(ctx, item.ID, "other-boot"); err != nil || !ok {
			t.Fatalf("claim: %v %v", ok, err)
		}
		if err := m.store.BeginDelegation(ctx, item.ID, "other-boot"); err != nil {
			t.Fatal(err)
		}
		slot, err := m.getOrCreateSlot(item.ChildSessionID)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range []core.CanonicalEvent{
			{Type: core.EventUserMessage, SourceSurface: "delegation", Payload: []byte(`{"text":"do this"}`)},
			{Type: core.EventWorkerToolCall, Payload: []byte(`{"tool":"run_command"}`)},
			{Type: core.EventSystemNotice, SourceSurface: "watchdog", Payload: []byte(`{"message":"another operation failed"}`)},
		} {
			ev.SessionID = item.ChildSessionID
			if _, err := m.appendAndPublish(slot, ev); err != nil {
				t.Fatal(err)
			}
		}
		if item.ID == second.ID {
			_, err = m.appendAndPublish(slot, core.CanonicalEvent{SessionID: item.ChildSessionID, Worker: "mock", Type: core.EventSystemNotice, Payload: []byte(`{"outcome":"completed"}`)})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	m.SetDrainCheck(nil)
	m.reconcileDelegations(ctx)
	lost, err := m.store.GetDelegationByChild(ctx, d.ChildSessionID)
	if err != nil || lost.Status != "failed" || lost.Error == "another operation failed" {
		t.Fatalf("unknown outcome: %+v %v", lost, err)
	}
	done, err := m.store.GetDelegationByChild(ctx, second.ChildSessionID)
	if err != nil || done.Status != "completed" {
		t.Fatalf("logged outcome: %+v %v", done, err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.prompts) != 0 {
		t.Fatal("possibly executed worker call was repeated")
	}
}

type failingDelegationWorker struct{ *recordingMockAdapter }

func (failingDelegationWorker) Start(context.Context, worker.StartWorkerReq) (worker.WorkerHandle, error) {
	return nil, errors.New("start refused")
}

func TestDelegationStartFailurePublishesFinalSnapshot(t *testing.T) {
	m, p, a := delegationFixture(t)
	m.RegisterWorker(failingDelegationWorker{a})
	ctx := context.Background()
	d, err := m.DelegateSubtask(ctx, p.ID, "", "mock", "test")
	if err == nil || d.Status != "failed" {
		t.Fatalf("expected failed dispatch: %+v %v", d, err)
	}
	events, err := m.ReplayEvents(ctx, p.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var last struct {
		Status string `json:"status"`
		Done   int    `json:"batch_done"`
		Failed int    `json:"batch_failed"`
	}
	for _, ev := range events {
		if ev.SourceSurface == "delegation" {
			if err := json.Unmarshal(ev.Payload, &last); err != nil {
				t.Fatal(err)
			}
		}
	}
	if last.Status != "failed" || last.Done != 1 || last.Failed != 1 {
		t.Fatalf("stale batch progress %+v", last)
	}
}
