package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/worker"
	"github.com/TyrantLucifer/axon/internal/worker/mock"
)

func newTestWorldManager(t *testing.T, policy routing.Policy) (*Manager, *store.Store, *core.EventBus) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	bus := core.NewEventBus()
	mgr := NewManager(Options{
		DataDir:       dir,
		DefaultZone:   "corp",
		RoutingPolicy: policy,
		Store:         st,
		Bus:           bus,
		Router:        core.NewRouter("mock", "mock"),
	})
	mgr.RegisterWorker(mock.New())
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr, st, bus
}

// trackingHandle verifies handle.Close() is invoked strictly outside slot.mu (anti-deadlock check).
type trackingHandle struct {
	nativeID string
	slot     *runtimeSlot
	closed   atomic.Bool
	events   chan core.CanonicalEvent
}

func newTrackingHandle(nativeID string, slot *runtimeSlot) *trackingHandle {
	return &trackingHandle{
		nativeID: nativeID,
		slot:     slot,
		events:   make(chan core.CanonicalEvent),
	}
}

func (h *trackingHandle) NativeSessionID() string                              { return h.nativeID }
func (h *trackingHandle) Prompt(_ context.Context, _ worker.PromptInput) error { return nil }
func (h *trackingHandle) Cancel(_ context.Context) error                       { return nil }
func (h *trackingHandle) RespondApproval(_ context.Context, _ string, _ core.ApprovalDecision) error {
	return nil
}
func (h *trackingHandle) Events() <-chan core.CanonicalEvent { return h.events }
func (h *trackingHandle) Close() error {
	if h.slot != nil {
		// Acquiring slot.mu inside Close() would deadlock immediately if caller held slot.mu!
		h.slot.mu.Lock()
		h.slot.mu.Unlock()
	}
	if h.closed.CompareAndSwap(false, true) {
		close(h.events)
	}
	return nil
}

func TestWorldObserverDeterministicAndCursorAdvance(t *testing.T) {
	mgr, st, bus := newTestWorldManager(t, routing.DefaultPolicy())
	ctx := context.Background()

	// Subscribe to wildcard bus events to verify EventWorldUpdated broadcast.
	busCh, unsub := bus.Subscribe(core.WildcardSession, 32)
	defer unsub()

	sess, err := mgr.CreateSessionWithOptions(ctx, core.CreateSessionOptions{
		Title:         "OrderService 1002070 排障",
		Zone:          "corp",
		WorkerName:    "mock",
		AgentPresetID: "incident-triage",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Write a realistic turn (user msg + pre-tool narration + tool call + post-tool conclusion + completed notice).
	slot, err := mgr.getOrCreateSlot(sess.ID)
	if err != nil {
		t.Fatalf("getOrCreateSlot: %v", err)
	}
	appendEvt := func(evType core.EventType, payload map[string]any) core.CanonicalEvent {
		raw, _ := json.Marshal(payload)
		ev, aErr := slot.log.Append(core.CanonicalEvent{
			SessionID:     sess.ID,
			Type:          evType,
			SourceSurface: "web",
			Worker:        "mock",
			Timestamp:     time.Now().UTC(),
			Payload:       raw,
		})
		if aErr != nil {
			t.Fatalf("append event %s: %v", evType, aErr)
		}
		return ev
	}

	appendEvt(core.EventUserMessage, map[string]any{"text": "帮我排查任务 1002070 为啥 OOM"})
	appendEvt(core.EventWorkerDelta, map[string]any{"delta": "我会先加载排查技能然后查看日志。"})
	appendEvt(core.EventWorkerToolCall, map[string]any{"tool": "bash", "summary": "inspect yarn logs"})
	appendEvt(core.EventWorkerDelta, map[string]any{"delta": "已定位根因：executor shuffle 内存不足导致 OOM，建议调大至 32G 后重跑。"})
	lastEv := appendEvt(core.EventSystemNotice, map[string]any{"outcome": "completed", "message": "turn completed"})

	// Observe deterministically (m.utilityRunner is nil and "pi" is not mounted in unit test -> deterministic fallback).
	if err := mgr.observeSession(ctx, sess.ID); err != nil {
		t.Fatalf("observeSession first pass: %v", err)
	}

	c, err := st.GetCaseBySession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetCaseBySession: %v", err)
	}
	if c.Kind != core.CaseKindIncident {
		t.Fatalf("expected incident case kind for incident-triage, got %s", c.Kind)
	}
	if !strings.Contains(c.Summary, "executor shuffle") {
		t.Fatalf("expected post-tool conclusion in summary, got %q", c.Summary)
	}
	if strings.Contains(c.Summary, "我会先加载") {
		t.Fatalf("pre-tool narration should be discarded, got %q", c.Summary)
	}

	cur, err := st.GetObserverCursor(ctx, sess.ID)
	if err != nil || cur.LastEventSeq != lastEv.Seq || cur.CaseID != c.ID {
		t.Fatalf("expected cursor at seq=%d case=%s, got %+v err=%v", lastEv.Seq, c.ID, cur, err)
	}

	// Verify EventWorldUpdated was published (skipping earlier system notices from CreateSession).
	sawWorldUpdated := false
	waitDeadline := time.After(time.Second)
	for !sawWorldUpdated {
		select {
		case ev := <-busCh:
			if ev.Type == core.EventWorldUpdated {
				sawWorldUpdated = true
			}
		case <-waitDeadline:
			t.Fatalf("expected EventWorldUpdated broadcast")
		}
	}

	// Simulate an external concurrent edit bumping Case.Version, then append a second turn and observe again.
	c.NextAction = "等待调大内存"
	bumped, err := st.UpdateCase(ctx, c)
	if err != nil {
		t.Fatalf("UpdateCase bump: %v", err)
	}

	appendEvt(core.EventUserMessage, map[string]any{"text": "已经调大到 32G 重跑了，结果如何？"})
	appendEvt(core.EventWorkerDelta, map[string]any{"delta": "32G 重跑已全部通过，产出校验正常。"})
	lastEv2 := appendEvt(core.EventSystemNotice, map[string]any{"outcome": "completed", "message": "turn completed"})

	if err := mgr.observeSession(ctx, sess.ID); err != nil {
		t.Fatalf("observeSession second pass: %v", err)
	}

	c2, err := st.GetCase(ctx, c.ID)
	if err != nil {
		t.Fatalf("GetCase after second pass: %v", err)
	}
	if c2.Version <= bumped.Version {
		t.Fatalf("expected case version > %d, got %d", bumped.Version, c2.Version)
	}
	if !strings.Contains(c2.Summary, "32G 重跑已全部通过") {
		t.Fatalf("expected updated summary, got %q", c2.Summary)
	}
	cur2, _ := st.GetObserverCursor(ctx, sess.ID)
	if cur2.LastEventSeq != lastEv2.Seq {
		t.Fatalf("expected cursor advanced to %d, got %d", lastEv2.Seq, cur2.LastEventSeq)
	}

	// Verify NotifyWorldSignal durable pending queue + startup sweep.
	payloadJSON, _ := json.Marshal(map[string]any{
		"title":       "Ray 集群节点掉线告警",
		"summary":     "节点 47/1660 心跳超时",
		"priority":    "P1",
		"fingerprint": "ray:47/1660",
	})
	mgr.NotifyWorldSignal(ctx, core.WorldPendingEvent{
		DedupeKey:   "alert:ray_47_1660",
		Zone:        core.WorldZoneCorp,
		Audience:    core.WorldAudiencePrivate,
		Source:      "feishu-auto-alert",
		Kind:        "alert",
		PayloadJSON: string(payloadJSON),
	})

	obsCtx, obsCancel := context.WithCancel(ctx)
	defer obsCancel()
	mgr.StartWorldModel(obsCtx)

	// Wait briefly for startup sweep to consume the durable pending event.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		pending, _ := st.ListWorldPendingEvents(ctx, 10)
		if len(pending) == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	pendingLeft, _ := st.ListWorldPendingEvents(ctx, 10)
	if len(pendingLeft) != 0 {
		t.Fatalf("expected durable world_pending_events drained on StartWorldModel, got %d left", len(pendingLeft))
	}
	alertCase, err := st.GetCaseByFingerprint(ctx, core.WorldZoneCorp, core.WorldAudiencePrivate, "", "ray:47/1660")
	if err != nil {
		t.Fatalf("expected alert case created from pending signal: %v", err)
	}
	if alertCase.Kind != core.CaseKindIncident || alertCase.Priority != "P1" {
		t.Fatalf("unexpected alert case: %+v", alertCase)
	}
}

func TestWorldObserverComplianceChannelGate(t *testing.T) {
	policy := routing.Policy{
		GuardrailMode: routing.GuardrailWarn,
		Engines: map[string]routing.EngineProfile{
			"codex":  {Name: "codex", TrustTier: routing.TrustTierPersonal, Enabled: true},
			"gemini": {Name: "gemini", TrustTier: routing.TrustTierPersonal, Enabled: true},
			"pi":     {Name: "pi", TrustTier: routing.TrustTierCorp, Enabled: true},
		},
	}
	mgr, st, _ := newTestWorldManager(t, policy)
	ctx := context.Background()

	var llmCalls atomic.Int32
	// Seed a same-zone corp case and a personal-zone case to test LLM relation isolation.
	corpCand, err := st.CreateCase(ctx, core.Case{
		Zone:     core.WorldZoneCorp,
		Audience: core.WorldAudiencePrivate,
		Kind:     core.CaseKindIncident,
		Status:   core.CaseStatusInvestigating,
		Priority: "P1",
		Title:    "同资源组 Ray 47 任务挂起",
		Summary:  "Ray 47/1660 首次异常",
	})
	if err != nil {
		t.Fatalf("CreateCase corpCand: %v", err)
	}
	personalCase, err := st.CreateCase(ctx, core.Case{
		Zone:     core.WorldZonePersonal,
		Audience: core.WorldAudiencePrivate,
		Kind:     core.CaseKindGeneral,
		Status:   core.CaseStatusOpen,
		Priority: "P2",
		Title:    "个人家庭旅行规划",
		Summary:  "机票酒店",
	})
	if err != nil {
		t.Fatalf("CreateCase personalCase: %v", err)
	}

	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, _, _ string) (string, error) {
		llmCalls.Add(1)
		// Deliberately include BOTH a valid same-zone relation and a forbidden cross-zone relation!
		out := map[string]any{
			"action":   "create_new",
			"kind":     "incident",
			"priority": "P1",
			"status":   "investigating",
			"title":    "Ray 47 第二次超时",
			"summary":  "同资源组连续挂起，触发风险簇",
			"fact":     "检测到 Ray 47/1660 再次失败",
			"entities": []string{"Ray 47/1660"},
			"relations": []map[string]any{
				{"target_case_id": corpCand.ID, "relation": "risk_cluster", "confidence": 0.9, "evidence": "同资源组连续失败"},
				{"target_case_id": personalCase.ID, "relation": "related", "confidence": 0.9, "evidence": "跨区幻觉"},
			},
		}
		b, _ := json.Marshal(out)
		return string(b), nil
	}

	// 1. Forbidden consumer subscription engines MUST NEVER invoke utilityRunner!
	for _, banned := range []string{"codex", "gemini", "claude"} {
		mgr.mu.Lock()
		mgr.utilityCfg.Engine = banned
		mgr.mu.Unlock()
		if mgr.canUseObserverUtilityLLM(mgr.GetUtilityConfig()) {
			t.Fatalf("consumer subscription CLI %q must be rejected by Anti-Ban gate", banned)
		}
	}

	// Verify observeSession degrades deterministically without invoking utilityRunner when engine is "codex".
	sessBanned, _ := mgr.CreateSessionWithOptions(ctx, core.CreateSessionOptions{Title: "禁止订阅跑观察器", Zone: "corp", WorkerName: "mock"})
	slotBanned, _ := mgr.getOrCreateSlot(sessBanned.ID)
	rawMsg, _ := json.Marshal(map[string]any{"text": "测试消费级订阅拦截"})
	_, _ = slotBanned.log.Append(core.CanonicalEvent{SessionID: sessBanned.ID, Type: core.EventUserMessage, Timestamp: time.Now().UTC(), Payload: rawMsg})
	rawDelta, _ := json.Marshal(map[string]any{"delta": "确定性降级结论已生成，不需要调用消费订阅模型。"})
	_, _ = slotBanned.log.Append(core.CanonicalEvent{SessionID: sessBanned.ID, Type: core.EventWorkerDelta, Timestamp: time.Now().UTC(), Payload: rawDelta})

	mgr.mu.Lock()
	mgr.utilityCfg.Engine = "codex"
	mgr.mu.Unlock()
	if err := mgr.observeSession(ctx, sessBanned.ID); err != nil {
		t.Fatalf("observeSession fallback: %v", err)
	}
	if llmCalls.Load() != 0 {
		t.Fatalf("expected 0 utilityRunner calls when utility.engine=codex, got %d", llmCalls.Load())
	}

	// 2. Compliant pay-as-you-go engine ("pi" with corp tier) MUST invoke utilityRunner and filter cross-zone relations!
	mgr.mu.Lock()
	mgr.utilityCfg.Engine = "pi"
	mgr.mu.Unlock()
	if !mgr.canUseObserverUtilityLLM(mgr.GetUtilityConfig()) {
		t.Fatalf("expected compliant pi engine to pass observer compliance gate")
	}

	sessPi, _ := mgr.CreateSessionWithOptions(ctx, core.CreateSessionOptions{Title: "Ray 47 再次失败", Zone: "corp", WorkerName: "mock"})
	slotPi, _ := mgr.getOrCreateSlot(sessPi.ID)
	rawMsg2, _ := json.Marshal(map[string]any{"text": "排查 Ray 47 再次挂起"})
	_, _ = slotPi.log.Append(core.CanonicalEvent{SessionID: sessPi.ID, Type: core.EventUserMessage, Timestamp: time.Now().UTC(), Payload: rawMsg2})
	rawDelta2, _ := json.Marshal(map[string]any{"delta": "确认 Ray 47/1660 第二次失败。"})
	_, _ = slotPi.log.Append(core.CanonicalEvent{SessionID: sessPi.ID, Type: core.EventWorkerDelta, Timestamp: time.Now().UTC(), Payload: rawDelta2})

	if err := mgr.observeSession(ctx, sessPi.ID); err != nil {
		t.Fatalf("observeSession with pi: %v", err)
	}
	if llmCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 utilityRunner call for compliant pi, got %d", llmCalls.Load())
	}

	piCase, err := st.GetCaseBySession(ctx, sessPi.ID)
	if err != nil {
		t.Fatalf("GetCaseBySession pi: %v", err)
	}
	rels, err := st.ListCaseRelations(ctx, piCase.ID)
	if err != nil {
		t.Fatalf("ListCaseRelations: %v", err)
	}
	if len(rels) != 1 || rels[0].TargetCaseID != corpCand.ID || rels[0].Relation != core.CaseRelRiskCluster {
		t.Fatalf("expected only same-zone risk_cluster relation (cross-zone must be dropped), got %+v", rels)
	}
}

func TestContextAssemblerPublicGroupFailClosedAndPrivateHydration(t *testing.T) {
	policy := routing.Policy{
		GuardrailMode: routing.GuardrailStrict,
		Engines: map[string]routing.EngineProfile{
			"codex": {Name: "codex", TrustTier: routing.TrustTierPersonal, Enabled: true},
			"pi":    {Name: "pi", TrustTier: routing.TrustTierCorp, Enabled: true},
		},
	}
	mgr, st, _ := newTestWorldManager(t, policy)
	ctx := context.Background()

	// Seed cases across corp/private, corp/public_group(A), and personal/private.
	_, err := st.CreateCase(ctx, core.Case{
		Zone:             core.WorldZoneCorp,
		Audience:         core.WorldAudiencePrivate,
		Kind:             core.CaseKindIncident,
		Status:           core.CaseStatusInvestigating,
		Priority:         "P1",
		Title:            "OrderService 1002070 VLM 启动失败",
		Summary:          "内部私密排查：Worker Detect VLM 镜像拉取超时",
		NextAction:       "检查内部镜像仓库权限",
		Entities:         []string{"1002070", "VLM", "Worker"},
		PrimarySessionID: "sess_private_incident",
	})
	if err != nil {
		t.Fatalf("CreateCase private corp: %v", err)
	}
	_, err = st.CreateCase(ctx, core.Case{
		Zone:         core.WorldZoneCorp,
		Audience:     core.WorldAudiencePublicGroup,
		SourceChatID: "oc_group_A",
		Kind:         core.CaseKindGroupTopic,
		Status:       core.CaseStatusOpen,
		Priority:     "P2",
		Title:        "群A 讨论 Kafka 消费延迟",
		Summary:      "Kafka 分区 3 出现堆积",
		Entities:     []string{"Kafka"},
	})
	if err != nil {
		t.Fatalf("CreateCase group A: %v", err)
	}
	_, err = st.CreateCase(ctx, core.Case{
		Zone:     core.WorldZonePersonal,
		Audience: core.WorldAudiencePrivate,
		Kind:     core.CaseKindGeneral,
		Status:   core.CaseStatusOpen,
		Priority: "P2",
		Title:    "个人 NAS 备份脚本",
		Summary:  "周末整理家庭照片同步",
		Entities: []string{"NAS"},
	})
	if err != nil {
		t.Fatalf("CreateCase personal: %v", err)
	}

	// 1. Strict compliance gate on AssembleBrainWorldView: personal engine in corp zone must be blocked!
	strictView, strictIDs, err := mgr.AssembleBrainWorldView(ctx, core.WorldZoneCorp, "codex")
	if err != nil {
		t.Fatalf("AssembleBrainWorldView strict codex: %v", err)
	}
	if len(strictIDs) != 0 || strings.Contains(strictView, "1002070") || !strings.Contains(strictView, "strict") {
		t.Fatalf("strict mode must block corp cases for personal engine, got ids=%v view=%q", strictIDs, strictView)
	}

	// Compliant corp engine ("pi") sees corp cases, NEVER personal cases.
	corpView, corpIDs, err := mgr.AssembleBrainWorldView(ctx, core.WorldZoneCorp, "pi")
	if err != nil {
		t.Fatalf("AssembleBrainWorldView pi: %v", err)
	}
	if len(corpIDs) < 2 || !strings.Contains(corpView, "1002070") || strings.Contains(corpView, "NAS") {
		t.Fatalf("corp view must include corp cases and exclude personal cases, got ids=%v view=%q", corpIDs, corpView)
	}

	// Personal zone view ONLY sees personal cases, NEVER corp cases.
	persView, persIDs, err := mgr.AssembleBrainWorldView(ctx, core.WorldZonePersonal, "codex")
	if err != nil {
		t.Fatalf("AssembleBrainWorldView personal: %v", err)
	}
	if len(persIDs) != 1 || !strings.Contains(persView, "NAS") || strings.Contains(persView, "1002070") {
		t.Fatalf("personal view must only contain personal cases, got ids=%v view=%q", persIDs, persView)
	}

	// 2. Public Group Fail-Closed (P0-2):
	// 2a) isPublicGroup=true WITHOUT SourceChatID -> MUST return empty string!
	sessNoChat := core.Session{
		ID:           "sess_pub_nochat",
		Zone:         core.WorldZoneCorp,
		ActiveWorker: core.WorkerBinding{AdapterName: "pi"},
	}
	bgNoChat, err := mgr.contextAssembler.HydrateSessionContext(ctx, sessNoChat, "帮我看下 1002070 VLM 和 Kafka 问题", true)
	if err != nil || bgNoChat != "" {
		t.Fatalf("public group without chat_id must fail-closed, got %q err=%v", bgNoChat, err)
	}
	rawPrompt := "帮我看下 1002070 VLM 问题"
	if got := mgr.HydrateNewSessionPrompt(ctx, sessNoChat, rawPrompt, true); got != rawPrompt {
		t.Fatalf("HydrateNewSessionPrompt must return prompt unchanged on fail-closed, got %q", got)
	}

	// 2b) isPublicGroup=true in Group B -> MUST NOT leak private corp or Group A cases!
	sessGroupB := core.Session{
		ID:            "sess_pub_B",
		Zone:          core.WorldZoneCorp,
		ActiveWorker:  core.WorkerBinding{AdapterName: "pi"},
		FeishuBinding: &core.FeishuBinding{ChatID: "oc_group_B"},
	}
	bgGroupB, err := mgr.contextAssembler.HydrateSessionContext(ctx, sessGroupB, "帮我看下 1002070 VLM 和 Kafka 延迟", true)
	if err != nil || bgGroupB != "" {
		t.Fatalf("group B must not receive private or group A cases, got %q err=%v", bgGroupB, err)
	}

	// 2c) isPublicGroup=true in Group A -> ONLY sees Group A's Kafka case, NEVER private 1002070!
	sessGroupA := core.Session{
		ID:            "sess_pub_A",
		Zone:          core.WorldZoneCorp,
		ActiveWorker:  core.WorkerBinding{AdapterName: "pi"},
		FeishuBinding: &core.FeishuBinding{ChatID: "oc_group_A"},
	}
	bgGroupA, err := mgr.contextAssembler.HydrateSessionContext(ctx, sessGroupA, "继续跟进 Kafka 消费延迟和 1002070", true)
	if err != nil {
		t.Fatalf("HydrateSessionContext group A: %v", err)
	}
	if !strings.Contains(bgGroupA, "Kafka") || strings.Contains(bgGroupA, "1002070") {
		t.Fatalf("group A must only hydrate group A public cases (never private), got %q", bgGroupA)
	}

	// 3. Private workspace session (isPublicGroup=false) -> recalls private 1002070 VLM case!
	sessPrivate := core.Session{
		ID:           "sess_topic_fix",
		Zone:         core.WorldZoneCorp,
		ActiveWorker: core.WorkerBinding{AdapterName: "pi"},
	}
	hydrated := mgr.HydrateNewSessionPrompt(ctx, sessPrivate, "把刚才监控群那个 VLM 1002070 Bug 顺手修了", false)
	if !strings.Contains(hydrated, "[关联全局背景") || !strings.Contains(hydrated, "1002070") {
		t.Fatalf("expected private workspace session hydrated with 1002070 background, got %q", hydrated)
	}
	if strings.Contains(hydrated, "NAS") {
		t.Fatalf("corp session must never hydrate personal NAS case, got %q", hydrated)
	}
}

func TestRolloverAtomicityBusySkipAndDBFailurePreservesNativeID(t *testing.T) {
	mgr, st, _ := newTestWorldManager(t, routing.DefaultPolicy())
	ctx := context.Background()

	nowInit := time.Now().UTC()
	superSess := core.Session{
		ID:      "sess_super_rollover_test",
		Title:   "中枢主脑 · Axon Core",
		Zone:    core.WorldZoneCorp,
		IsSuper: true,
		Status:  core.SessionIdle,
		ActiveWorker: core.WorkerBinding{
			AdapterName:     "mock",
			NativeSessionID: "native_gen_1",
		},
		CreatedAt: nowInit,
		UpdatedAt: nowInit,
	}
	if err := st.CreateSession(ctx, superSess); err != nil {
		t.Fatalf("CreateSession super: %v", err)
	}

	slot, err := mgr.getOrCreateSlot(superSess.ID)
	if err != nil {
		t.Fatalf("getOrCreateSlot: %v", err)
	}
	handle := newTrackingHandle("native_gen_1", slot)

	// Attach handle and mark slot busy.
	slot.mu.Lock()
	slot.handle = handle
	slot.running = true
	slot.mu.Unlock()

	// 1. Busy session: auto rollover skips gracefully without interrupting handle or clearing NativeSessionID.
	autoSnap, err := mgr.PerformSuperRollover(ctx, superSess.ID, "auto")
	if err != nil || autoSnap.ID != "" {
		t.Fatalf("auto rollover on busy session must skip cleanly, got snap=%+v err=%v", autoSnap, err)
	}
	if handle.closed.Load() {
		t.Fatalf("busy auto rollover must NEVER close active handle")
	}

	// 2. Busy session: manual rollover returns clear busy error without touching handle or NativeSessionID.
	if _, err := mgr.PerformSuperRollover(ctx, superSess.ID, "manual"); err == nil {
		t.Fatalf("manual rollover on busy session must return an error")
	}
	if handle.closed.Load() {
		t.Fatalf("busy manual rollover must NEVER close active handle")
	}
	if reloaded, _ := st.GetSession(ctx, superSess.ID); reloaded.ActiveWorker.NativeSessionID != "native_gen_1" {
		t.Fatalf("NativeSessionID must remain intact when busy, got %q", reloaded.ActiveWorker.NativeSessionID)
	}

	// Mark session idle now.
	slot.mu.Lock()
	slot.running = false
	slot.mu.Unlock()

	// Seed a real 24h dialogue with an injected system preamble (must be stripped in DialogueHorizon!).
	now := time.Now().UTC()
	injectedPayload, _ := json.Marshal(map[string]any{
		"text": "[Axon Core 中枢主脑已就绪]\n请遵循 ROUTER.md\n\n## 智能引擎路由策略\n| 场景 | 目标 |\n\n帮我盯着 OrderService 1002070 的重跑结果",
	})
	_, _ = slot.log.Append(core.CanonicalEvent{
		SessionID: superSess.ID, Type: core.EventUserMessage, Timestamp: now.Add(-10 * time.Minute), Payload: injectedPayload,
	})
	replyPayload, _ := json.Marshal(map[string]any{
		"delta": "好的，已派出排障专家跟进 OrderService 1002070，有结果立即汇报。",
	})
	_, _ = slot.log.Append(core.CanonicalEvent{
		SessionID: superSess.ID, Type: core.EventWorkerDelta, Timestamp: now.Add(-9 * time.Minute), Payload: replyPayload,
	})

	// Seed a corp Case so WorldSnapshot is populated.
	c, _ := st.CreateCase(ctx, core.Case{
		Zone:     core.WorldZoneCorp,
		Kind:     core.CaseKindIncident,
		Status:   core.CaseStatusInvestigating,
		Priority: "P1",
		Title:    "OrderService 1002070 重跑监控",
		Summary:  "正在监控 32G 重跑",
	})

	// 3. Simulate DB failure during rollover (cancelled context): NativeSessionID & handle MUST remain intact!
	cancelledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := mgr.PerformSuperRollover(cancelledCtx, superSess.ID, "manual"); err == nil {
		t.Fatalf("expected rollover with cancelled ctx to fail")
	}
	if handle.closed.Load() {
		t.Fatalf("failed rollover must NOT close existing handle")
	}
	if reloaded, _ := st.GetSession(ctx, superSess.ID); reloaded.ActiveWorker.NativeSessionID != "native_gen_1" {
		t.Fatalf("failed rollover must NOT clear NativeSessionID, got %q", reloaded.ActiveWorker.NativeSessionID)
	}
	slot.mu.Lock()
	stillInProg := slot.rolloverInProgress
	slot.mu.Unlock()
	if stillInProg {
		t.Fatalf("rolloverInProgress must be cleared on failure")
	}

	// 4. Successful idle rollover: commits generation 1, clears NativeSessionID atomically,
	//    closes oldHandle OUTSIDE slot.mu (proven by trackingHandle.Close acquiring slot.mu),
	//    installs handoff, and strips injected system preambles from DialogueHorizon!
	snap, err := mgr.PerformSuperRollover(ctx, superSess.ID, "manual")
	if err != nil {
		t.Fatalf("PerformSuperRollover success path: %v", err)
	}
	if snap.Generation != 1 || snap.PrevNativeSessionID != "native_gen_1" {
		t.Fatalf("unexpected rollover snapshot: %+v", snap)
	}
	if !strings.Contains(snap.WorldSnapshot, c.ID) {
		t.Fatalf("expected active case %s in WorldSnapshot, got %q", c.ID, snap.WorldSnapshot)
	}
	if strings.Contains(snap.DialogueHorizon, "[Axon Core 中枢主脑") {
		t.Fatalf("DialogueHorizon must strip injected system preambles, got %q", snap.DialogueHorizon)
	}
	if !strings.Contains(snap.DialogueHorizon, "OrderService 1002070") {
		t.Fatalf("DialogueHorizon must retain genuine user/assistant dialogue, got %q", snap.DialogueHorizon)
	}
	if !handle.closed.Load() {
		t.Fatalf("expected oldHandle closed after successful DB commit")
	}
	reloaded, err := st.GetSession(ctx, superSess.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if reloaded.ActiveWorker.NativeSessionID != "" {
		t.Fatalf("expected NativeSessionID cleared atomically, got %q", reloaded.ActiveWorker.NativeSessionID)
	}
	slot.mu.Lock()
	handoff := slot.handoff
	curHandle := slot.handle
	slot.mu.Unlock()
	if curHandle != nil || !strings.Contains(handoff, "第 1 代") || !strings.Contains(handoff, c.ID) {
		t.Fatalf("expected next-generation handoff primed and slot.handle nil, got handle=%v handoff=%q", curHandle, handoff)
	}

	rovs, err := mgr.ListSuperRollovers(ctx, superSess.ID, 5)
	if err != nil || len(rovs) != 1 || rovs[0].ID != snap.ID {
		t.Fatalf("ListSuperRollovers: got %+v err=%v", rovs, err)
	}
}

func TestRolloverAutoTriggerSoftCapAndGuards(t *testing.T) {
	mgr, st, _ := newTestWorldManager(t, routing.DefaultPolicy())
	ctx := context.Background()

	nowInit := time.Now().UTC()
	superSess := core.Session{
		ID:      "sess_super_auto_rollover",
		Title:   "中枢主脑 · Axon Core",
		Zone:    core.WorldZoneCorp,
		IsSuper: true,
		Status:  core.SessionIdle,
		ActiveWorker: core.WorkerBinding{
			AdapterName:     "mock",
			NativeSessionID: "native_1m_ctx",
		},
		CreatedAt: nowInit,
		UpdatedAt: nowInit,
	}
	if err := st.CreateSession(ctx, superSess); err != nil {
		t.Fatalf("CreateSession super: %v", err)
	}

	// Record 460k context tokens on a 1,000,000-token window (46% < 75%, but >= 450,000 soft cap!).
	if err := st.UpsertUsageRecord(ctx, core.UsageRecord{
		RecordKey:     "usg_softcap_1",
		SessionID:     superSess.ID,
		Source:        "live",
		Adapter:       "mock",
		Model:         "gemini-1m",
		ContextTokens: 460000,
		ContextWindow: 1000000,
		RecordedAt:    time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertUsageRecord: %v", err)
	}

	// Guard 1: Recent (<30m) pending decision card MUST block auto-rollover!
	card, err := mgr.CreateDecisionCard(ctx, core.DecisionCard{
		SessionID: superSess.ID,
		Kind:      core.DecisionKindOpt,
		Title:     "待用户拍板",
		Summary:   "请选方案",
		Options:   []core.DecisionOption{{Label: "方案1"}},
	})
	if err != nil {
		t.Fatalf("CreateDecisionCard: %v", err)
	}
	mgr.maybeAutoRolloverSuper(superSess.ID)
	if rovs, _ := mgr.ListSuperRollovers(ctx, superSess.ID, 5); len(rovs) != 0 {
		t.Fatalf("recent pending decision card must block auto-rollover, got %d", len(rovs))
	}

	// Dismiss pending decision card -> now soft-cap (>=450k tokens) MUST trigger auto-rollover!
	if _, err := mgr.DismissDecisionCard(ctx, card.ID); err != nil {
		t.Fatalf("DismissDecisionCard: %v", err)
	}
	mgr.maybeAutoRolloverSuper(superSess.ID)
	rovs, err := mgr.ListSuperRollovers(ctx, superSess.ID, 5)
	if err != nil || len(rovs) != 1 || rovs[0].Trigger != "auto" {
		t.Fatalf("expected auto rollover triggered by 450k soft cap, got %+v err=%v", rovs, err)
	}

	// Guard 2: 10-minute cooldown prevents immediate second auto-rollover even if new high usage arrives!
	_ = st.UpsertUsageRecord(ctx, core.UsageRecord{
		RecordKey:     "usg_softcap_2",
		SessionID:     superSess.ID,
		Source:        "live",
		Adapter:       "mock",
		Model:         "gemini-1m",
		ContextTokens: 800000,
		ContextWindow: 1000000,
		RecordedAt:    time.Now().UTC().Add(time.Second),
	})
	mgr.maybeAutoRolloverSuper(superSess.ID)
	rovs2, _ := mgr.ListSuperRollovers(ctx, superSess.ID, 5)
	if len(rovs2) != 1 {
		t.Fatalf("10m cooldown must block repeat auto-rollover, got %d", len(rovs2))
	}
}

func TestWorldAPIOverviewLinkMergeResolveAndAsk(t *testing.T) {
	mgr, _, _ := newTestWorldManager(t, routing.DefaultPolicy())
	ctx := context.Background()

	c1, err := mgr.CreateWorldCase(ctx, core.Case{
		Zone:     core.WorldZoneCorp,
		Kind:     core.CaseKindIncident,
		Status:   core.CaseStatusInvestigating,
		Priority: "P1",
		Title:    "OrderService 1002070 挂起",
		Summary:  "Worker 启动超时",
	})
	if err != nil {
		t.Fatalf("CreateWorldCase c1: %v", err)
	}
	c2, err := mgr.CreateWorldCase(ctx, core.Case{
		Zone:     core.WorldZoneCorp,
		Kind:     core.CaseKindRSI,
		Status:   core.CaseStatusOpen,
		Priority: "P2",
		Title:    "修复 Worker 超时重试逻辑",
		Summary:  "补丁开发中",
	})
	if err != nil {
		t.Fatalf("CreateWorldCase c2: %v", err)
	}

	rel, err := mgr.LinkWorldCases(ctx, c2.ID, c1.ID, core.CaseRelFollowUpOf, "由 1002070 告警衍生")
	if err != nil || rel.Relation != core.CaseRelFollowUpOf {
		t.Fatalf("LinkWorldCases: rel=%+v err=%v", rel, err)
	}

	detail, err := mgr.GetWorldCaseDetail(ctx, c1.ID)
	if err != nil || len(detail.Relations) != 1 || len(detail.Events) == 0 {
		t.Fatalf("GetWorldCaseDetail: detail=%+v err=%v", detail, err)
	}

	ov, err := mgr.GetWorldOverview(ctx, core.WorldZoneCorp)
	if err != nil || ov.Counts.Active != 2 || ov.Counts.Relations != 1 {
		t.Fatalf("GetWorldOverview: ov=%+v err=%v", ov, err)
	}

	found, err := mgr.ListWorldCases(ctx, core.CaseFilter{
		Zone:  core.WorldZoneCorp,
		Query: "1002070",
		Kind:  core.CaseKindIncident,
	})
	if err != nil || len(found) != 1 || found[0].ID != c1.ID {
		t.Fatalf("ListWorldCases filtered FTS: got %+v err=%v", found, err)
	}

	resolved, err := mgr.ResolveWorldCase(ctx, c2.ID, core.CaseStatusResolved, "补丁已验证合入")
	if err != nil || resolved.Status != core.CaseStatusResolved || resolved.ResolvedAt == nil {
		t.Fatalf("ResolveWorldCase: got %+v err=%v", resolved, err)
	}

	// Merge a duplicate incident into c1.
	cDup, _ := mgr.CreateWorldCase(ctx, core.Case{
		Zone:     core.WorldZoneCorp,
		Kind:     core.CaseKindIncident,
		Priority: "P1",
		Title:    "OrderService 1002070 重复告警",
	})
	if err := mgr.MergeWorldCases(ctx, cDup.ID, c1.ID, core.CaseRelSameIncident, "同一单据重复报警"); err != nil {
		t.Fatalf("MergeWorldCases: %v", err)
	}
	dupAfter, _ := mgr.GetWorldCaseDetail(ctx, cDup.ID)
	if dupAfter.Case.Status != core.CaseStatusArchived {
		t.Fatalf("expected merged source case archived, got %s", dupAfter.Case.Status)
	}

	// Verify concurrent ResolveWorldCase calls succeed cleanly under -race (optimistic retry).
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, rErr := mgr.ResolveWorldCase(ctx, c1.ID, core.CaseStatusInvestigating, "并发备注")
			errs <- rErr
		}(i)
	}
	wg.Wait()
	close(errs)
	for rErr := range errs {
		if rErr != nil {
			t.Fatalf("concurrent ResolveWorldCase failed: %v", rErr)
		}
	}

	// AskWorldSession dispatches a prompt into a live session.
	targetSess, err := mgr.CreateSessionWithOptions(ctx, core.CreateSessionOptions{Title: "跟进会话", Zone: "corp", WorkerName: "mock"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := mgr.AskWorldSession(ctx, targetSess.ID, "请汇报当前修复进度"); err != nil {
		t.Fatalf("AskWorldSession: %v", err)
	}
}
