package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/worker"
)

type captureWorkerAdapter struct {
	name     string
	caps     worker.WorkerCaps
	mu       sync.Mutex
	lastReq  worker.StartWorkerReq
	prompts  []string
	onPrompt func(h *captureWorkerHandle, input worker.PromptInput)
	onCancel func(h *captureWorkerHandle)
}

type captureWorkerHandle struct {
	adapter   *captureWorkerAdapter
	events    chan core.CanonicalEvent
	closed    bool
	cancelled bool
	mu        sync.Mutex
}

func (a *captureWorkerAdapter) Name() string                    { return a.name }
func (a *captureWorkerAdapter) Capabilities() worker.WorkerCaps { return a.caps }
func (a *captureWorkerAdapter) Start(_ context.Context, req worker.StartWorkerReq) (worker.WorkerHandle, error) {
	a.mu.Lock()
	a.lastReq = req
	a.mu.Unlock()
	return &captureWorkerHandle{
		adapter: a,
		events:  make(chan core.CanonicalEvent, 64),
	}, nil
}

func (h *captureWorkerHandle) Prompt(_ context.Context, input worker.PromptInput) error {
	h.adapter.mu.Lock()
	h.adapter.prompts = append(h.adapter.prompts, input.Text)
	fn := h.adapter.onPrompt
	h.adapter.mu.Unlock()
	if fn != nil {
		go fn(h, input)
		return nil
	}
	go func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.closed {
			return
		}
		h.events <- core.CanonicalEvent{Type: core.EventWorkerDelta, Payload: json.RawMessage(`{"delta":"done"}`)}
		h.events <- core.CanonicalEvent{Type: core.EventSystemNotice, Payload: json.RawMessage(`{"message":"turn completed","outcome":"completed"}`)}
	}()
	return nil
}

func (h *captureWorkerHandle) RespondApproval(context.Context, string, core.ApprovalDecision) error {
	return nil
}
func (h *captureWorkerHandle) Cancel(context.Context) error {
	h.mu.Lock()
	h.cancelled = true
	h.mu.Unlock()
	h.adapter.mu.Lock()
	fn := h.adapter.onCancel
	h.adapter.mu.Unlock()
	if fn != nil {
		go fn(h)
	}
	return nil
}
func (h *captureWorkerHandle) NativeSessionID() string            { return "" }
func (h *captureWorkerHandle) Events() <-chan core.CanonicalEvent { return h.events }
func (h *captureWorkerHandle) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.closed {
		h.closed = true
		close(h.events)
	}
	return nil
}

func newSubagentTestManager(t *testing.T, policy routing.Policy) (*Manager, *store.Store, *core.EventBus) {
	t.Helper()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	bus := core.NewEventBus()
	mgr := NewManager(Options{
		DataDir:       tmp,
		DefaultZone:   "corp",
		RoutingPolicy: policy,
		Store:         st,
		Bus:           bus,
		Router:        core.NewRouter("pi", "pi"),
	})
	mgr.SetLocalServerAddr("http://127.0.0.1:7788")
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr, st, bus
}

func TestWorkerGrantLifecycleAndValidation(t *testing.T) {
	gm := NewWorkerGrantManager(time.Hour)
	now := time.Now().UTC()
	gm.nowFn = func() time.Time { return now }

	g1 := gm.Issue("sess_1", "gemini", "corp", "personal", nil)
	if len(g1.TokenID) != 64 || g1.Generation != 1 {
		t.Fatalf("unexpected grant g1: %+v", g1)
	}
	got, ok := gm.Validate(g1.TokenID)
	if !ok || got.SessionID != "sess_1" || got.Worker != "gemini" {
		t.Fatalf("expected valid grant g1, got ok=%v grant=%+v", ok, got)
	}

	g2 := gm.Issue("sess_1", "codex", "corp", "personal", nil)
	if g2.Generation != 2 || g2.TokenID == g1.TokenID {
		t.Fatalf("expected distinct gen=2 grant, got %+v", g2)
	}

	gm.RevokeToken(g1.TokenID)
	if _, ok := gm.Validate(g1.TokenID); ok {
		t.Fatalf("revoked token g1 must fail validation")
	}
	if _, ok := gm.Validate(g2.TokenID); !ok {
		t.Fatalf("unrevoked token g2 must remain valid")
	}

	// Expiry check
	now = now.Add(2 * time.Hour)
	if _, ok := gm.Validate(g2.TokenID); ok {
		t.Fatalf("expired token g2 must fail validation")
	}

	// Session-level revocation
	now = time.Now().UTC()
	g3 := gm.Issue("sess_2", "pi", "corp", "corp", nil)
	gm.RevokeSession("sess_2")
	if _, ok := gm.Validate(g3.TokenID); ok {
		t.Fatalf("session-revoked token g3 must fail validation")
	}
}

func TestInvokeAgentDepthQuotaIdempotencyAndCompliance(t *testing.T) {
	ctx := context.Background()
	policy := routing.Policy{
		GuardrailMode: routing.GuardrailWarn,
		Engines: map[string]routing.EngineProfile{
			"pi":     {Name: "pi", TrustTier: routing.TrustTierCorp, Enabled: true},
			"codex":  {Name: "codex", TrustTier: routing.TrustTierPersonal, Enabled: true},
			"gemini": {Name: "gemini", TrustTier: routing.TrustTierPersonal, Enabled: true},
		},
	}
	mgr, st, _ := newSubagentTestManager(t, policy)

	holdCh := make(chan struct{})
	defer close(holdCh)

	piAdapter := &captureWorkerAdapter{
		name: "pi",
		caps: worker.WorkerCaps{SupportsResume: true, AllowBackground: true},
		onPrompt: func(h *captureWorkerHandle, _ worker.PromptInput) {
			<-holdCh
		},
	}
	codexAdapter := &captureWorkerAdapter{
		name: "codex",
		caps: worker.WorkerCaps{SupportsResume: true},
		onPrompt: func(h *captureWorkerHandle, _ worker.PromptInput) {
			<-holdCh
		},
	}
	mgr.RegisterWorker(piAdapter)
	mgr.RegisterWorker(codexAdapter)

	parent, err := mgr.CreateSession(ctx, "Corp Parent", "", "pi")
	if err != nil {
		t.Fatalf("CreateSession parent: %v", err)
	}
	// Seed a sensitive parent message to confirm warn cross-zone skips CompileDelegationContext.
	pSlot, _ := mgr.getOrCreateSlot(parent.ID)
	_, _ = mgr.appendAndPublish(pSlot, core.CanonicalEvent{
		SessionID: parent.ID,
		Type:      core.EventUserMessage,
		Payload:   json.RawMessage(`{"text":"TOP_SECRET_CORP_INTERNAL_DATA"}`),
	})

	caller := core.WorkerSessionContext{
		SessionID: parent.ID,
		Worker:    "pi",
		Zone:      "corp",
		TrustTier: "corp",
		Scopes:    []string{"agent:invoke", "agent:read"},
	}

	// 1. Warn mode: corp parent invoking personal codex succeeds with warning and skips parent context!
	res1, err := mgr.InvokeAgent(ctx, caller, core.InvokeAgentReq{
		Worker:    "codex",
		Task:      "Review public helper",
		RequestID: "req-1",
	})
	if err != nil {
		t.Fatalf("InvokeAgent warn cross-zone failed: %v", err)
	}
	if res1.Warning == "" {
		t.Fatalf("expected cross-zone warning message in warn mode")
	}
	codexAdapter.mu.Lock()
	codexPrompts := append([]string(nil), codexAdapter.prompts...)
	codexAdapter.mu.Unlock()
	if len(codexPrompts) == 0 || strings.Contains(codexPrompts[0], "TOP_SECRET_CORP_INTERNAL_DATA") {
		t.Fatalf("cross-zone warn delegation MUST NOT leak parent history into personal worker prompt: %v", codexPrompts)
	}

	// 2. Idempotency: repeating request_id returns exact same delegation without consuming a second slot.
	res1Dup, err := mgr.InvokeAgent(ctx, caller, core.InvokeAgentReq{
		Worker:    "codex",
		Task:      "Review public helper",
		RequestID: "req-1",
	})
	if err != nil {
		t.Fatalf("idempotent InvokeAgent failed: %v", err)
	}
	if res1Dup.DelegationID != res1.DelegationID || res1Dup.ChildSessionID != res1.ChildSessionID {
		t.Fatalf("expected idempotent result %+v, got %+v", res1, res1Dup)
	}

	// 3. Concurrency quota (max 4 active children): spawn 3 more (total 4), then 5th MUST fail!
	for i := 2; i <= 4; i++ {
		if _, err := mgr.InvokeAgent(ctx, caller, core.InvokeAgentReq{
			Worker: "pi",
			Task:   "subtask",
		}); err != nil {
			t.Fatalf("InvokeAgent #%d failed unexpectedly: %v", i, err)
		}
	}
	if _, err := mgr.InvokeAgent(ctx, caller, core.InvokeAgentReq{
		Worker: "pi",
		Task:   "5th subtask should be rejected",
	}); err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("expected 5th concurrent child rejected by quota, got err=%v", err)
	}
	// Repeating idempotent req-1 still succeeds even when quota is full!
	if dup, err := mgr.InvokeAgent(ctx, caller, core.InvokeAgentReq{
		Worker:    "codex",
		Task:      "Review public helper",
		RequestID: "req-1",
	}); err != nil || dup.DelegationID != res1.DelegationID {
		t.Fatalf("expected idempotent retry to succeed at quota cap, got dup=%+v err=%v", dup, err)
	}

	// 4. Depth limit (max_delegation_depth = 2): root(0) -> child(1) -> grandchild(2) -> great-grandchild(REJECT).
	child1Caller := core.WorkerSessionContext{SessionID: res1.ChildSessionID, Worker: "codex", Zone: "personal", TrustTier: "personal"}
	grandRes, err := mgr.InvokeAgent(ctx, child1Caller, core.InvokeAgentReq{Worker: "codex", Task: "depth 2 ok"})
	if err != nil {
		t.Fatalf("depth 1 -> 2 should succeed, got err=%v", err)
	}
	grandCaller := core.WorkerSessionContext{SessionID: grandRes.ChildSessionID, Worker: "codex", Zone: "personal", TrustTier: "personal"}
	if _, err := mgr.InvokeAgent(ctx, grandCaller, core.InvokeAgentReq{Worker: "codex", Task: "depth 3 reject"}); err == nil || !strings.Contains(err.Error(), "深度") {
		t.Fatalf("expected depth 2 -> 3 rejected, got err=%v", err)
	}

	// 5. Strict mode: blocks corp -> personal cross-zone invocation.
	strictPolicy := policy
	strictPolicy.GuardrailMode = routing.GuardrailStrict
	_, _ = mgr.UpdateRoutingPolicy(ctx, strictPolicy)
	// Cancel one active delegation on parent so quota doesn't mask compliance check.
	_, _ = st.CancelDelegation(ctx, res1.DelegationID, "free slot")
	if _, err := mgr.InvokeAgent(ctx, caller, core.InvokeAgentReq{
		Worker: "codex",
		Task:   "strict block test",
	}); err == nil {
		t.Fatalf("expected strict guardrail to block corp -> personal invocation")
	}
}

func TestGetAgentStatusOwnershipAndReturnPathRedaction(t *testing.T) {
	ctx := context.Background()
	policy := routing.Policy{
		GuardrailMode: routing.GuardrailWarn,
		Engines: map[string]routing.EngineProfile{
			"pi":     {Name: "pi", TrustTier: routing.TrustTierCorp, Enabled: true},
			"gemini": {Name: "gemini", TrustTier: routing.TrustTierPersonal, Enabled: true},
		},
	}
	mgr, st, _ := newSubagentTestManager(t, policy)
	mgr.RegisterWorker(&captureWorkerAdapter{name: "pi", caps: worker.WorkerCaps{AllowBackground: true}})
	mgr.RegisterWorker(&captureWorkerAdapter{name: "gemini", caps: worker.WorkerCaps{SupportsACP: true}})

	parent, err := mgr.CreateSessionWithOptions(ctx, core.CreateSessionOptions{
		Title:      "Personal Parent",
		WorkerName: "gemini",
		Zone:       "personal",
	})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	other, err := mgr.CreateSessionWithOptions(ctx, core.CreateSessionOptions{
		Title:      "Unrelated Session",
		WorkerName: "gemini",
		Zone:       "personal",
	})
	if err != nil {
		t.Fatalf("create other: %v", err)
	}
	corpChild, err := mgr.CreateSessionWithOptions(ctx, core.CreateSessionOptions{
		Title:           "Corp Child",
		WorkerName:      "pi",
		ParentSessionID: parent.ID,
		Zone:            "corp",
	})
	if err != nil {
		t.Fatalf("create corpChild: %v", err)
	}
	now := time.Now().UTC()
	_ = st.CreateDelegation(ctx, core.DelegationTask{
		ID:              "dlg_corp_1",
		ParentSessionID: parent.ID,
		ChildSessionID:  corpChild.ID,
		Worker:          "pi",
		Task:            "internal check",
		Status:          "completed",
		ResultSummary:   "CONFIDENTIAL_CORP_FINDING",
		CreatedAt:       now,
		CompletedAt:     &now,
	})

	// Non-parent must be denied.
	if _, err := mgr.GetAgentStatus(ctx, core.WorkerSessionContext{SessionID: other.ID, Worker: "gemini", TrustTier: "personal"}, corpChild.ID); err == nil {
		t.Fatalf("expected non-parent caller denied by GetAgentStatus")
	}

	// Personal parent reading corp child MUST get redacted summary!
	statusRes, err := mgr.GetAgentStatus(ctx, core.WorkerSessionContext{SessionID: parent.ID, Worker: "gemini", TrustTier: "personal"}, corpChild.ID)
	if err != nil {
		t.Fatalf("GetAgentStatus failed: %v", err)
	}
	if !statusRes.Redacted || strings.Contains(statusRes.Summary, "CONFIDENTIAL_CORP_FINDING") {
		t.Fatalf("expected corp child result redacted for personal caller, got %+v", statusRes)
	}
}

func TestNativeSubagentPreRoutingIsolationAndForkReadOnly(t *testing.T) {
	ctx := context.Background()
	mgr, _, bus := newSubagentTestManager(t, routing.DefaultPolicy())

	wildCh, unsubWild := bus.Subscribe(core.WildcardSession, 64)
	defer unsubWild()

	nativeAdapter := &captureWorkerAdapter{
		name: "gemini",
		caps: worker.WorkerCaps{SupportsACP: true},
		onPrompt: func(h *captureWorkerHandle, _ worker.PromptInput) {
			inner1, _ := json.Marshal(core.SubagentInnerEventPayload{
				RunID:     "nat_run_1",
				NativeID:  "conv_abc",
				Engine:    "gemini",
				InnerType: core.EventWorkerToolCall,
				Payload:   json.RawMessage(`{"tool":"run_command","title":"go test ./..."}`),
			})
			inner2, _ := json.Marshal(core.SubagentInnerEventPayload{
				RunID:     "nat_run_1",
				NativeID:  "conv_abc",
				Engine:    "gemini",
				InnerType: core.EventSystemNotice,
				Payload:   json.RawMessage(`{"message":"turn completed","outcome":"completed"}`),
			})
			h.events <- core.CanonicalEvent{Type: core.EventSubagentEvent, Payload: inner1}
			h.events <- core.CanonicalEvent{Type: core.EventSubagentEvent, Payload: inner2}
			h.events <- core.CanonicalEvent{Type: core.EventWorkerDelta, Payload: json.RawMessage(`{"delta":"parent ok"}`)}
			h.events <- core.CanonicalEvent{Type: core.EventSystemNotice, Payload: json.RawMessage(`{"message":"turn completed","outcome":"completed"}`)}
		},
	}
	piAdapter := &captureWorkerAdapter{
		name: "pi",
		caps: worker.WorkerCaps{AllowBackground: true},
	}
	mgr.RegisterWorker(nativeAdapter)
	mgr.RegisterWorker(piAdapter)

	sess, err := mgr.CreateSession(ctx, "Native Parent", "", "gemini")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := mgr.SendPrompt(ctx, sess.ID, "web", "run subagent"); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}

	// Verify ACP adapter received WorkerMCPURL & WorkerGrantToken WITHOUT leaking AXON_WORKER_GRANT into ExtraEnv!
	nativeAdapter.mu.Lock()
	acpReq := nativeAdapter.lastReq
	nativeAdapter.mu.Unlock()
	if acpReq.WorkerMCPURL != "http://127.0.0.1:7788/api/v1/worker-mcp" || acpReq.WorkerGrantToken == "" {
		t.Fatalf("expected WorkerMCPURL & WorkerGrantToken set on StartWorkerReq, got %+v", acpReq)
	}
	for _, envKV := range acpReq.ExtraEnv {
		if strings.HasPrefix(envKV, "AXON_WORKER_GRANT=") {
			t.Fatalf("SharedDaemon ACP adapter must NOT receive AXON_WORKER_GRANT in ExtraEnv: %v", acpReq.ExtraEnv)
		}
	}

	// Verify non-SharedDaemon adapter (pi) DOES receive AXON_WORKER_GRANT in ExtraEnv!
	piSess, err := mgr.CreateSession(ctx, "Pi Session", "", "pi")
	if err != nil {
		t.Fatalf("CreateSession pi: %v", err)
	}
	if err := mgr.SendPrompt(ctx, piSess.ID, "web", "hello pi"); err != nil {
		t.Fatalf("SendPrompt pi: %v", err)
	}
	piAdapter.mu.Lock()
	piReq := piAdapter.lastReq
	piAdapter.mu.Unlock()
	hasGrantEnv := false
	for _, envKV := range piReq.ExtraEnv {
		if strings.HasPrefix(envKV, "AXON_WORKER_GRANT=") {
			hasGrantEnv = true
		}
	}
	if !hasGrantEnv {
		t.Fatalf("expected non-SharedDaemon pi adapter to receive AXON_WORKER_GRANT in ExtraEnv, got %v", piReq.ExtraEnv)
	}

	// Wait for async subagent ingest loop to persist NativeSubLog & emit lifecycle snapshot.
	deadline := time.Now().Add(3 * time.Second)
	var page core.SubagentEventsPage
	for time.Now().Before(deadline) {
		page, _ = mgr.ReplaySubagentEvents(ctx, sess.ID, "nat_run_1", 0, 50)
		if len(page.Events) >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(page.Events) != 2 {
		t.Fatalf("expected 2 native subagent inner events in NativeSubLog, got %d", len(page.Events))
	}

	// Verify parent events.jsonl contains ZERO EventSubagentEvent entries and HAS EventSubagentLifecycle!
	parentEvents, err := mgr.ReplayEvents(ctx, sess.ID, 0)
	if err != nil {
		t.Fatalf("ReplayEvents: %v", err)
	}
	lifecycleCount := 0
	for _, ev := range parentEvents {
		if ev.Type == core.EventSubagentEvent {
			t.Fatalf("EventSubagentEvent must NEVER be persisted to parent events.jsonl!")
		}
		if ev.Type == core.EventSubagentLifecycle {
			lifecycleCount++
		}
	}
	if lifecycleCount == 0 {
		t.Fatalf("expected at least 1 EventSubagentLifecycle snapshot in parent events.jsonl")
	}

	// Verify wildcard EventBus NEVER received EventSubagentEvent.
	for {
		select {
		case ev := <-wildCh:
			if ev.Type == core.EventSubagentEvent {
				t.Fatalf("EventSubagentEvent must NEVER be published to parent EventBus!")
			}
		default:
			goto busChecked
		}
	}
busChecked:

	// Verify ListSessionSubagents returns the native run with completed status.
	subagents, err := mgr.ListSessionSubagents(ctx, sess.ID)
	if err != nil || len(subagents) == 0 {
		t.Fatalf("expected ListSessionSubagents to include nat_run_1, got %+v err=%v", subagents, err)
	}

	// Verify ForkSession marks copied EventSubagentLifecycle snapshots with read_only=true!
	forked, err := mgr.ForkSession(ctx, sess.ID, core.ForkSessionOptions{Title: "Forked"})
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	forkEvents, err := mgr.ReplayEvents(ctx, forked.ID, 0)
	if err != nil {
		t.Fatalf("ReplayEvents fork: %v", err)
	}
	foundForkedLifecycle := false
	for _, ev := range forkEvents {
		if ev.Type == core.EventSubagentLifecycle {
			var snap core.SubagentLifecyclePayload
			if err := json.Unmarshal(ev.Payload, &snap); err != nil {
				t.Fatalf("unmarshal forked lifecycle: %v", err)
			}
			if !snap.ReadOnly {
				t.Fatalf("expected forked EventSubagentLifecycle to have read_only=true, got %+v", snap)
			}
			foundForkedLifecycle = true
		}
	}
	if !foundForkedLifecycle {
		t.Fatalf("expected forked session to retain read-only EventSubagentLifecycle snapshot")
	}
}

func TestInvokeAgentWaitCompletionRedactionAndTimeout(t *testing.T) {
	ctx := context.Background()
	policy := routing.Policy{
		GuardrailMode: routing.GuardrailWarn,
		Engines: map[string]routing.EngineProfile{
			"pi":    {Name: "pi", TrustTier: routing.TrustTierCorp, Enabled: true},
			"codex": {Name: "codex", TrustTier: routing.TrustTierPersonal, Enabled: true},
		},
	}
	mgr, _, _ := newSubagentTestManager(t, policy)

	releaseSlow := make(chan struct{})
	defer close(releaseSlow)
	slowCancelled := make(chan struct{}, 1)

	piAdapter := &captureWorkerAdapter{
		name: "pi",
		caps: worker.WorkerCaps{AllowBackground: true},
		onPrompt: func(h *captureWorkerHandle, input worker.PromptInput) {
			if strings.Contains(input.Text, "SLOW_TASK") {
				<-releaseSlow
				return
			}
			time.Sleep(40 * time.Millisecond)
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.closed {
				return
			}
			h.events <- core.CanonicalEvent{Type: core.EventWorkerDelta, Payload: json.RawMessage(`{"delta":"CORP_SECRET_CONCLUSION"}`)}
			h.events <- core.CanonicalEvent{Type: core.EventSystemNotice, Payload: json.RawMessage(`{"message":"turn completed","outcome":"completed"}`)}
		},
		onCancel: func(h *captureWorkerHandle) {
			select {
			case slowCancelled <- struct{}{}:
			default:
			}
		},
	}
	mgr.RegisterWorker(piAdapter)
	mgr.RegisterWorker(&captureWorkerAdapter{name: "codex"})

	// 1. Normal wait=true completion (same zone corp -> corp).
	corpParent, err := mgr.CreateSessionWithOptions(ctx, core.CreateSessionOptions{
		Title:      "Corp Parent",
		WorkerName: "pi",
		Zone:       "corp",
	})
	if err != nil {
		t.Fatalf("create corp parent: %v", err)
	}
	corpCaller := core.WorkerSessionContext{
		SessionID: corpParent.ID,
		Worker:    "pi",
		Zone:      "corp",
		TrustTier: "corp",
		Scopes:    []string{"agent:invoke", "agent:read"},
	}
	res, err := mgr.InvokeAgent(ctx, corpCaller, core.InvokeAgentReq{
		Worker:     "pi",
		Task:       "FAST_TASK",
		Wait:       true,
		TimeoutSec: 10,
	})
	if err != nil {
		t.Fatalf("InvokeAgent(wait=true) failed: %v", err)
	}
	if res.Status != "completed" || !strings.Contains(res.Summary, "CORP_SECRET_CONCLUSION") || res.TimedOut || res.Redacted {
		t.Fatalf("unexpected wait=true result: %+v", res)
	}

	// 2. Return-path redaction on completed wait=true when personal caller invokes corp child.
	personalParent, err := mgr.CreateSessionWithOptions(ctx, core.CreateSessionOptions{
		Title:      "Personal Parent",
		WorkerName: "codex",
		Zone:       "personal",
	})
	if err != nil {
		t.Fatalf("create personal parent: %v", err)
	}
	personalCaller := core.WorkerSessionContext{
		SessionID: personalParent.ID,
		Worker:    "codex",
		Zone:      "personal",
		TrustTier: "personal",
		Scopes:    []string{"agent:invoke", "agent:read"},
	}
	redactedRes, err := mgr.InvokeAgent(ctx, personalCaller, core.InvokeAgentReq{
		Worker:     "pi",
		Task:       "FAST_TASK",
		Wait:       true,
		TimeoutSec: 10,
	})
	if err != nil {
		t.Fatalf("InvokeAgent(wait=true, personal->corp) failed: %v", err)
	}
	if redactedRes.Status != "completed" || !redactedRes.Redacted || strings.Contains(redactedRes.Summary, "CORP_SECRET_CONCLUSION") {
		t.Fatalf("expected corp child result redacted for personal caller on wait=true, got %+v", redactedRes)
	}

	// 3. Timeout: wait=true with timeout_sec=1 returns status=running, timed_out=true WITHOUT killing the child!
	timeoutRes, err := mgr.InvokeAgent(ctx, corpCaller, core.InvokeAgentReq{
		Worker:     "pi",
		Task:       "SLOW_TASK",
		Wait:       true,
		TimeoutSec: 1,
	})
	if err != nil {
		t.Fatalf("InvokeAgent(wait=true, timeout) returned unexpected error: %v", err)
	}
	if timeoutRes.Status != "running" || !timeoutRes.TimedOut || timeoutRes.ChildSessionID == "" {
		t.Fatalf("expected running + timed_out=true, got %+v", timeoutRes)
	}
	select {
	case <-slowCancelled:
		t.Fatalf("timeout must NOT kill the running child session")
	case <-time.After(80 * time.Millisecond):
	}
}

func TestInvokeAgentWaitStopCascadeCancellationAndTurnGeneration(t *testing.T) {
	ctx := context.Background()
	mgr, st, _ := newSubagentTestManager(t, routing.DefaultPolicy())

	childStarted := make(chan struct{}, 1)
	childCancelled := make(chan struct{}, 1)

	ad := &captureWorkerAdapter{
		name: "pi",
		caps: worker.WorkerCaps{AllowBackground: true},
		onPrompt: func(h *captureWorkerHandle, _ worker.PromptInput) {
			select {
			case childStarted <- struct{}{}:
			default:
			}
		},
		onCancel: func(h *captureWorkerHandle) {
			select {
			case childCancelled <- struct{}{}:
			default:
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.closed {
				return
			}
			h.events <- core.CanonicalEvent{Type: core.EventSystemNotice, Payload: json.RawMessage(`{"message":"turn interrupted","outcome":"interrupted"}`)}
		},
	}
	mgr.RegisterWorker(ad)

	parent, err := mgr.CreateSession(ctx, "Stop Parent", "", "pi")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	caller := core.WorkerSessionContext{
		SessionID: parent.ID,
		Worker:    "pi",
		Zone:      "corp",
		TrustTier: "corp",
		Scopes:    []string{"agent:invoke", "agent:read"},
	}

	type waitOut struct {
		res core.InvokeAgentResult
		err error
	}
	doneCh := make(chan waitOut, 1)
	go func() {
		r, e := mgr.InvokeAgent(ctx, caller, core.InvokeAgentReq{
			Worker:     "pi",
			Task:       "long running task",
			Wait:       true,
			TimeoutSec: 30,
		})
		doneCh <- waitOut{res: r, err: e}
	}()

	select {
	case <-childStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("child never started")
	}

	// Trigger /stop on parent session!
	if err := mgr.CancelTurn(ctx, parent.ID); err != nil {
		t.Fatalf("CancelTurn(parent): %v", err)
	}

	var out waitOut
	select {
	case out = <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("wait=true InvokeAgent did not unblock after parent CancelTurn")
	}
	if out.err != nil {
		t.Fatalf("InvokeAgent returned unexpected error on /stop: %v", out.err)
	}
	if out.res.Status != "cancelled" {
		t.Fatalf("expected cancelled status after parent /stop, got %+v", out.res)
	}

	// Child worker handle must have received Cancel().
	select {
	case <-childCancelled:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected child turn to be cascade-cancelled on parent /stop")
	}

	// SQLite delegation row must be atomically marked cancelled.
	dlg, err := st.GetDelegationByID(ctx, out.res.DelegationID)
	if err != nil || dlg.Status != "cancelled" {
		t.Fatalf("expected SQLite delegation cancelled, got dlg=%+v err=%v", dlg, err)
	}

	// Verify turnGeneration isolation: a new turn increments turnGeneration so it never inherits old waiters.
	pSlot, _ := mgr.getOrCreateSlot(parent.ID)
	pSlot.mu.Lock()
	genBefore := pSlot.turnGeneration
	pSlot.mu.Unlock()
	if err := mgr.SendPrompt(ctx, parent.ID, "web", "new turn"); err != nil {
		t.Fatalf("SendPrompt new turn: %v", err)
	}
	pSlot.mu.Lock()
	genAfter := pSlot.turnGeneration
	pSlot.mu.Unlock()
	if genAfter <= genBefore {
		t.Fatalf("expected turnGeneration to increment on new turn: before=%d after=%d", genBefore, genAfter)
	}
}

func TestSendAgentMessageAndCancelAgent(t *testing.T) {
	ctx := context.Background()
	mgr, st, _ := newSubagentTestManager(t, routing.DefaultPolicy())

	var turnMu sync.Mutex
	turnCount := 0
	holdSecond := make(chan struct{})
	secondStarted := make(chan struct{}, 1)

	ad := &captureWorkerAdapter{
		name: "pi",
		caps: worker.WorkerCaps{AllowBackground: true},
		onPrompt: func(h *captureWorkerHandle, input worker.PromptInput) {
			turnMu.Lock()
			turnCount++
			n := turnCount
			turnMu.Unlock()

			if strings.Contains(input.Text, "HOLD_FOLLOWUP") {
				select {
				case secondStarted <- struct{}{}:
				default:
				}
				<-holdSecond
				return
			}
			time.Sleep(30 * time.Millisecond)
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.closed {
				return
			}
			reply := "INITIAL_TURN_REPLY"
			if n >= 2 {
				reply = "FOLLOWUP_TURN_REPLY_V2"
			}
			h.events <- core.CanonicalEvent{Type: core.EventWorkerDelta, Payload: json.RawMessage(`{"delta":"` + reply + `"}`)}
			h.events <- core.CanonicalEvent{Type: core.EventSystemNotice, Payload: json.RawMessage(`{"message":"turn completed","outcome":"completed"}`)}
		},
		onCancel: func(h *captureWorkerHandle) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.closed {
				return
			}
			h.events <- core.CanonicalEvent{Type: core.EventSystemNotice, Payload: json.RawMessage(`{"message":"turn interrupted","outcome":"interrupted"}`)}
		},
	}
	mgr.RegisterWorker(ad)

	parent, _ := mgr.CreateSession(ctx, "FollowUp Parent", "", "pi")
	other, _ := mgr.CreateSession(ctx, "Other Session", "", "pi")
	caller := core.WorkerSessionContext{
		SessionID: parent.ID,
		Worker:    "pi",
		Zone:      "corp",
		TrustTier: "corp",
		Scopes:    []string{"agent:invoke", "agent:read"},
	}

	// 1. Spawn and wait for initial delegation to complete.
	initRes, err := mgr.InvokeAgent(ctx, caller, core.InvokeAgentReq{
		Worker:     "pi",
		Task:       "initial task",
		Wait:       true,
		TimeoutSec: 10,
	})
	if err != nil || initRes.Status != "completed" {
		t.Fatalf("initial InvokeAgent failed: res=%+v err=%v", initRes, err)
	}

	// 2. Slash control commands MUST be rejected to prevent privilege escalation.
	for _, cmd := range []string{"/switch codex", "/stop", "/clear", "/compact", "/delegate @rsi fix", "/new hello", "  /SWITCH codex"} {
		if _, err := mgr.SendAgentMessage(ctx, caller, core.SendAgentReq{
			ChildSessionID: initRes.ChildSessionID,
			Message:        cmd,
		}); err == nil || !strings.Contains(err.Error(), "slash control commands") {
			t.Fatalf("expected slash command %q rejected, got err=%v", cmd, err)
		}
	}

	// 3. Direct parent->child ownership check on SendAgentMessage and CancelAgent.
	otherCaller := core.WorkerSessionContext{SessionID: other.ID, Worker: "pi", Zone: "corp", TrustTier: "corp"}
	if _, err := mgr.SendAgentMessage(ctx, otherCaller, core.SendAgentReq{
		ChildSessionID: initRes.ChildSessionID,
		Message:        "hijack attempt",
	}); err == nil {
		t.Fatalf("expected non-parent SendAgentMessage rejected")
	}
	if _, err := mgr.CancelAgent(ctx, otherCaller, initRes.ChildSessionID); err == nil {
		t.Fatalf("expected non-parent CancelAgent rejected")
	}

	// 4. SendAgentMessage with wait=true generates a brand-new run_id and waits for the NEW turn (not stale Turn 1!).
	followRes, err := mgr.SendAgentMessage(ctx, caller, core.SendAgentReq{
		ChildSessionID: initRes.ChildSessionID,
		Message:        "/home/user/repo/main.go please verify edge case", // absolute path must be allowed!
		Wait:           true,
		TimeoutSec:     10,
	})
	if err != nil {
		t.Fatalf("SendAgentMessage(wait=true) failed: %v", err)
	}
	if followRes.RunID == "" || followRes.RunID == initRes.DelegationID || followRes.RunID == initRes.RunID {
		t.Fatalf("expected brand-new run_id distinct from original delegation_id %q, got %+v", initRes.DelegationID, followRes)
	}
	if followRes.Status != "completed" || !strings.Contains(followRes.Summary, "FOLLOWUP_TURN_REPLY_V2") || strings.Contains(followRes.Summary, "INITIAL_TURN_REPLY") {
		t.Fatalf("expected follow-up wait=true to return NEW turn reply, got %+v", followRes)
	}

	// Parent timeline must contain EventSubagentLifecycle snapshots for the new run_id.
	parentEvents, _ := mgr.ReplayEvents(ctx, parent.ID, 0)
	foundFollowUpSnap := false
	for _, ev := range parentEvents {
		if ev.Type != core.EventSubagentLifecycle {
			continue
		}
		var snap core.SubagentLifecyclePayload
		if json.Unmarshal(ev.Payload, &snap) == nil && snap.RunID == followRes.RunID && snap.Status == "completed" {
			foundFollowUpSnap = true
		}
	}
	if !foundFollowUpSnap {
		t.Fatalf("expected EventSubagentLifecycle snapshot for follow-up run_id=%q", followRes.RunID)
	}

	// 5. CancelAgent on already-completed idle child MUST NOT overwrite completed delegation!
	cancelDoneRes, err := mgr.CancelAgent(ctx, caller, initRes.ChildSessionID)
	if err != nil {
		t.Fatalf("CancelAgent on completed child returned err: %v", err)
	}
	if cancelDoneRes.Cancelled || cancelDoneRes.Status != "completed" {
		t.Fatalf("CancelAgent must not overwrite completed delegation, got %+v", cancelDoneRes)
	}
	dlgCheck, _ := st.GetDelegationByID(ctx, initRes.DelegationID)
	if dlgCheck.Status != "completed" {
		t.Fatalf("completed delegation status was overwritten: %+v", dlgCheck)
	}

	// 6. CancelAgent on a running follow-up cancels the running child turn without overwriting the original completed delegation!
	holdRes, err := mgr.SendAgentMessage(ctx, caller, core.SendAgentReq{
		ChildSessionID: initRes.ChildSessionID,
		Message:        "HOLD_FOLLOWUP",
		Wait:           false,
	})
	if err != nil {
		t.Fatalf("SendAgentMessage(HOLD_FOLLOWUP) failed: %v", err)
	}
	select {
	case <-secondStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("follow-up turn never started")
	}
	cancelRunRes, err := mgr.CancelAgent(ctx, caller, initRes.ChildSessionID)
	close(holdSecond)
	if err != nil {
		t.Fatalf("CancelAgent on running follow-up failed: %v", err)
	}
	if !cancelRunRes.Cancelled || cancelRunRes.Status != "cancelled" || cancelRunRes.RunID != holdRes.RunID {
		t.Fatalf("expected follow-up run %q cancelled, got %+v", holdRes.RunID, cancelRunRes)
	}
	dlgCheck2, _ := st.GetDelegationByID(ctx, initRes.DelegationID)
	if dlgCheck2.Status != "completed" {
		t.Fatalf("original completed delegation must stay completed when cancelling follow-up, got %+v", dlgCheck2)
	}
}

func TestSendAgentMessageStrictGuardAndQueuedCancelUnblock(t *testing.T) {
	ctx := context.Background()
	policy := routing.Policy{
		GuardrailMode: routing.GuardrailWarn,
		Engines: map[string]routing.EngineProfile{
			"pi":    {Name: "pi", TrustTier: routing.TrustTierCorp, Enabled: true},
			"codex": {Name: "codex", TrustTier: routing.TrustTierPersonal, Enabled: true},
		},
	}
	mgr, _, _ := newSubagentTestManager(t, policy)

	firstStarted := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	defer close(releaseFirst)

	mgr.RegisterWorker(&captureWorkerAdapter{
		name: "codex",
		onPrompt: func(h *captureWorkerHandle, input worker.PromptInput) {
			if strings.Contains(input.Text, "FIRST_HOLD") {
				select {
				case firstStarted <- struct{}{}:
				default:
				}
				<-releaseFirst
				return
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.closed {
				return
			}
			h.events <- core.CanonicalEvent{Type: core.EventWorkerDelta, Payload: json.RawMessage(`{"delta":"ok"}`)}
			h.events <- core.CanonicalEvent{Type: core.EventSystemNotice, Payload: json.RawMessage(`{"message":"turn completed","outcome":"completed"}`)}
		},
	})
	mgr.RegisterWorker(&captureWorkerAdapter{name: "pi", caps: worker.WorkerCaps{AllowBackground: true}})

	corpParent, _ := mgr.CreateSessionWithOptions(ctx, core.CreateSessionOptions{
		Title:      "Corp Strict Parent",
		WorkerName: "pi",
		Zone:       "corp",
	})
	caller := core.WorkerSessionContext{
		SessionID: corpParent.ID,
		Worker:    "pi",
		Zone:      "corp",
		TrustTier: "corp",
		Scopes:    []string{"agent:invoke", "agent:read"},
	}

	// 1. Create personal child under warn mode (running FIRST_HOLD).
	res, err := mgr.InvokeAgent(ctx, caller, core.InvokeAgentReq{
		Worker: "codex",
		Task:   "FIRST_HOLD",
	})
	if err != nil {
		t.Fatalf("InvokeAgent warn failed: %v", err)
	}
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("first turn never started")
	}

	// 2. Queue a synchronous follow-up behind FIRST_HOLD, then cancel it via CancelAgent -> waiter must unblock immediately!
	type sendOut struct {
		res core.SendAgentResult
		err error
	}
	waitCh := make(chan sendOut, 1)
	go func() {
		r, e := mgr.SendAgentMessage(ctx, caller, core.SendAgentReq{
			ChildSessionID: res.ChildSessionID,
			Message:        "queued follow-up",
			Wait:           true,
			TimeoutSec:     30,
		})
		waitCh <- sendOut{res: r, err: e}
	}()

	// Wait briefly until queued prompt is registered in child slot queue.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st := mgr.GetSessionRuntime(ctx, res.ChildSessionID)
		if len(st.Queue) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, err := mgr.CancelAgent(ctx, caller, res.ChildSessionID); err != nil {
		t.Fatalf("CancelAgent failed: %v", err)
	}
	select {
	case out := <-waitCh:
		if out.err != nil || out.res.Status != "cancelled" || out.res.TimedOut {
			t.Fatalf("expected queued follow-up waiter to unblock immediately as cancelled, got res=%+v err=%v", out.res, out.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("queued SendAgentMessage(wait=true) remained blocked after CancelAgent")
	}

	// 3. Switch routing policy to strict -> corp parent follow-up to personal child MUST be blocked!
	strictPolicy := policy
	strictPolicy.GuardrailMode = routing.GuardrailStrict
	_, _ = mgr.UpdateRoutingPolicy(ctx, strictPolicy)
	if _, err := mgr.SendAgentMessage(ctx, caller, core.SendAgentReq{
		ChildSessionID: res.ChildSessionID,
		Message:        "corp secret follow-up",
	}); err == nil {
		t.Fatalf("expected strict routing guardrail to block corp parent follow-up to personal child")
	}
}
