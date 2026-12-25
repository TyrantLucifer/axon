package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/onecontext"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/worker/mock"
)

func TestSmartPendingThreeRules(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: dir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr.RegisterWorker(mock.New())

	ctx := context.Background()
	superSess, err := mgr.GetOrCreateSuperSession(ctx)
	if err != nil {
		t.Fatalf("GetOrCreateSuperSession: %v", err)
	}
	if !superSess.IsSuper {
		t.Fatalf("expected IsSuper=true")
	}

	// Verify ROUTER.md and AGENTS.md symlink were created.
	if target, err := os.Readlink(filepath.Join(dir, "router", "AGENTS.md")); err != nil || target != "ROUTER.md" {
		t.Fatalf("expected AGENTS.md -> ROUTER.md symlink, got (%q, %v)", target, err)
	}

	baseTime := time.Now().UTC()

	// Create earlier concurrent --opt card #1
	card1, err := mgr.CreateDecisionCard(ctx, core.DecisionCard{
		SessionID: superSess.ID,
		Kind:      core.DecisionKindOpt,
		Title:     "任务A拍板",
		Summary:   "任务A发现两个方案",
		Options:   []core.DecisionOption{{Label: "方案1"}, {Label: "方案2"}},
		CreatedAt: baseTime.Add(-2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("create card1: %v", err)
	}

	// Create adjacent fresh --opt card #2 (1 minute ago)
	card2, err := mgr.CreateDecisionCard(ctx, core.DecisionCard{
		SessionID: superSess.ID,
		Kind:      core.DecisionKindOpt,
		Title:     "任务B拍板",
		Summary:   "任务B建议直接合入",
		Options:   []core.DecisionOption{{Label: "直接合入"}, {Label: "先补测试"}},
		CreatedAt: baseTime.Add(-1 * time.Minute),
	})
	if err != nil {
		t.Fatalf("create card2: %v", err)
	}

	// Rule 2: Unquoted direct reply within 5m MUST recede ONLY adjacent card2, NEVER earlier card1!
	receded, err := mgr.ApplySmartPendingOnUserPrompt(ctx, superSess.ID, "", "先等等，帮我查下日志", baseTime)
	if err != nil || receded == nil || receded.ID != card2.ID || receded.State != core.DecisionStateReceded {
		t.Fatalf("expected card2 receded, got %+v err=%v", receded, err)
	}
	c1After, _ := st.GetDecisionCard(ctx, card1.ID)
	if c1After.State != core.DecisionStatePending {
		t.Fatalf("earlier concurrent card1 must remain pending, got %s", c1After.State)
	}

	// Receded card2 must STILL be clickable via PickDecisionCard!
	picked, err := mgr.PickDecisionCard(ctx, card2.ID, "直接合入", "", "web", false)
	if err != nil || picked.State != core.DecisionStatePicked || picked.PickedOption != "直接合入" {
		t.Fatalf("receded card should remain pickable, got %+v err=%v", picked, err)
	}

	// Rule 2 negative check: --check card MUST NEVER be auto-receded even 1 second later!
	checkCard, err := mgr.CreateDecisionCard(ctx, core.DecisionCard{
		SessionID: superSess.ID,
		Kind:      core.DecisionKindCheck,
		Title:     "生产发布确认",
		Summary:   "请确认是否推送生产环境",
		CreatedAt: baseTime.Add(1 * time.Second),
	})
	if err != nil {
		t.Fatalf("create checkCard: %v", err)
	}
	recCheck, err := mgr.ApplySmartPendingOnUserPrompt(ctx, superSess.ID, "", "顺便问个问题", baseTime.Add(2*time.Second))
	if err != nil || recCheck != nil {
		t.Fatalf("--check card must never auto-recede, got %+v err=%v", recCheck, err)
	}
	chkAfter, _ := st.GetDecisionCard(ctx, checkCard.ID)
	if chkAfter.State != core.DecisionStatePending {
		t.Fatalf("--check card must stay pending, got %s", chkAfter.State)
	}

	// Rule 1: Explicit quoted reply closes the --check card cleanly.
	quoted, err := mgr.ApplySmartPendingOnUserPrompt(ctx, superSess.ID, checkCard.ID, "确认推生产", baseTime.Add(3*time.Second))
	if err != nil || quoted == nil || quoted.State != core.DecisionStateCustom {
		t.Fatalf("quoted reply must resolve checkCard to custom, got %+v err=%v", quoted, err)
	}

	// Rule 2 staleness check: --opt card older than 5 minutes must NOT auto-recede.
	oldCard, err := mgr.CreateDecisionCard(ctx, core.DecisionCard{
		SessionID: superSess.ID,
		Kind:      core.DecisionKindOpt,
		Title:     "过时拍板",
		Summary:   "10分钟前的卡片",
		CreatedAt: baseTime.Add(-10 * time.Minute),
	})
	if err != nil {
		t.Fatalf("create oldCard: %v", err)
	}
	recOld, _ := mgr.ApplySmartPendingOnUserPrompt(ctx, superSess.ID, "", "普通打字", baseTime)
	if recOld != nil {
		t.Fatalf("stale >5m card must not auto-recede, got %+v", recOld)
	}

	// Rule 3: Batch DismissAll clears remaining pending cards (card1 + oldCard) idempotently.
	dismissed, err := mgr.DismissAllPendingDecisions(ctx, superSess.ID)
	if err != nil || dismissed != 2 {
		t.Fatalf("expected 2 pending cards dismissed (card1+oldCard), got %d err=%v", dismissed, err)
	}
	if oldAfter, _ := st.GetDecisionCard(ctx, oldCard.ID); oldAfter.State != core.DecisionStateDismissed {
		t.Fatalf("expected oldCard dismissed, got %s", oldAfter.State)
	}
}

func TestSuperHandoverPersistsMemoryAndResetsNativeSession(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	vault, err := onecontext.NewVault(filepath.Join(dir, "vault"), "default", st)
	if err != nil {
		t.Fatalf("open vault: %v", err)
	}

	mgr := NewManager(Options{
		DataDir: dir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
		Vault:   vault,
	})
	mgr.RegisterWorker(&recordingMockAdapter{name: "mock"})
	defer mgr.Close()
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, _, _ string) (string, error) {
		return "1. 进行中：MR #55 审查\n2. 偏好：结论不超过3行\n3. 待确认：是否发版", nil
	}

	ctx := context.Background()
	superSess, err := mgr.GetOrCreateSuperSession(ctx)
	if err != nil {
		t.Fatalf("GetOrCreateSuperSession: %v", err)
	}
	if err := mgr.SendPrompt(ctx, superSess.ID, "web", "请审查 MR #55 并准备发版"); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	// Wait for the mock turn to become idle before triggering atomic rollover.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !mgr.GetSessionRuntime(ctx, superSess.ID).Running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	superSess, _ = st.GetSession(ctx, superSess.ID)
	superSess.ActiveWorker.NativeSessionID = "old_bloated_native_id"
	_ = st.UpdateSession(ctx, superSess)

	// Plant a legacy unscoped vault note to prove buildSuperRouterContextForSession ignores super_handover_latest.
	_, _ = vault.UpsertWithMeta(ctx, "super_handover_latest", "LEGACY_VAULT_BYPASS_SHOULD_NOT_LEAK", onecontext.NoteMeta{
		Scope: onecontext.ScopeCorp,
		Kind:  onecontext.KindHandover,
	})

	rec, err := mgr.PerformSuperHandover(ctx, superSess.ID, "manual")
	if err != nil {
		t.Fatalf("PerformSuperHandover: %v", err)
	}
	if !strings.Contains(rec.Summary, "MR #55") {
		t.Fatalf("unexpected handover summary: %s", rec.Summary)
	}

	updated, _ := st.GetSession(ctx, superSess.ID)
	if updated.ActiveWorker.NativeSessionID != "" {
		t.Fatalf("expected NativeSessionID reset to empty after handover, got %q", updated.ActiveWorker.NativeSessionID)
	}
	snap, err := st.GetLatestSuperRollover(ctx, superSess.ID)
	if err != nil {
		t.Fatalf("expected SuperRolloverSnapshot persisted, got err=%v", err)
	}
	if snap.Generation != 1 || !strings.Contains(snap.DialogueHorizon, "MR #55") {
		t.Fatalf("unexpected rollover snapshot: %+v", snap)
	}
	rebuiltCtx := mgr.buildSuperRouterContextForSession(ctx, updated)
	if strings.Contains(rebuiltCtx, "LEGACY_VAULT_BYPASS_SHOULD_NOT_LEAK") {
		t.Fatalf("buildSuperRouterContextForSession must not read legacy super_handover_latest vault bypass")
	}
	if !strings.Contains(rebuiltCtx, "MR #55") {
		t.Fatalf("expected rebuilt router context to include rollover DialogueHorizon, got:\n%s", rebuiltCtx)
	}
}

func TestParallelBatchFanInQueuesAndAggregatesOnce(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: dir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr.RegisterWorker(mock.New())

	ctx := context.Background()
	superSess, err := mgr.GetOrCreateSuperSession(ctx)
	if err != nil {
		t.Fatalf("GetOrCreateSuperSession: %v", err)
	}

	slot, err := mgr.getOrCreateSlot(superSess.ID)
	if err != nil {
		t.Fatalf("getOrCreateSlot: %v", err)
	}

	// Simulate an active spawning turn in Axon Core.
	slot.mu.Lock()
	slot.running = true
	slot.activeBatchID = ""
	slot.mu.Unlock()

	d1, err := mgr.DelegateSubtaskWithOptions(ctx, superSess.ID, "review", "mock", "", "", "审查后端核心逻辑")
	if err != nil {
		t.Fatalf("spawn d1: %v", err)
	}
	d2, err := mgr.DelegateSubtaskWithOptions(ctx, superSess.ID, "triage", "mock", "", "", "排查线上告警日志")
	if err != nil {
		t.Fatalf("spawn d2: %v", err)
	}

	if d1.BatchID == "" || d2.BatchID == "" || d1.BatchID != d2.BatchID {
		t.Fatalf("expected sibling delegations in same turn to share BatchID, got d1=%q d2=%q", d1.BatchID, d2.BatchID)
	}

	// Allow background mock children spawned above to settle, then clear any queue before deterministic barrier assertions.
	time.Sleep(120 * time.Millisecond)
	slot.mu.Lock()
	slot.queue = nil
	slot.mu.Unlock()

	// Create a controlled synthetic 2-task batch to deterministically verify the fan-in barrier & queued callback.
	synBatch := "batch_barrier_verify"
	now := time.Now().UTC()
	syn1 := core.DelegationTask{
		ID:              "dlg_syn_1",
		BatchID:         synBatch,
		ParentSessionID: superSess.ID,
		ChildSessionID:  "sess_syn_1",
		PresetID:        "review",
		PresetName:      "代码审查专家",
		PresetAvatar:    "🔍",
		Worker:          "mock",
		Task:            "任务一：审查安全风险",
		Status:          "completed",
		ResultSummary:   "发现 0 个高危漏洞",
		CreatedAt:       now,
		CompletedAt:     &now,
	}
	syn2 := core.DelegationTask{
		ID:              "dlg_syn_2",
		BatchID:         synBatch,
		ParentSessionID: superSess.ID,
		ChildSessionID:  "sess_syn_2",
		PresetID:        "triage",
		PresetName:      "故障排查专家",
		PresetAvatar:    "🚨",
		Worker:          "mock",
		Task:            "任务二：分析超时根因",
		Status:          "running",
		CreatedAt:       now,
	}
	_ = st.CreateDelegation(ctx, syn1)
	_ = st.CreateDelegation(ctx, syn2)

	// A nonterminal sibling or an open spawning turn prevents dispatch.
	batchState := func() string {
		t.Helper()
		rows, err := st.UnfinishedBatches(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.ID == synBatch {
				return row.State
			}
		}
		return ""
	}
	for _, status := range []string{"running", "pending", "deferred", "retry_wait", "unknown"} {
		syn2.Status = status
		if err := st.UpdateDelegation(ctx, syn2); err != nil {
			t.Fatal(err)
		}
		mgr.checkAndFanInBatch(superSess.ID, synBatch)
		if state := batchState(); state != "waiting" {
			t.Fatalf("%s allowed early fan-in: %s", status, state)
		}
	}
	doneAt := time.Now().UTC()
	syn2.Status = "completed"
	syn2.ResultSummary = "定位到上游连接池耗尽"
	syn2.CompletedAt = &doneAt
	if err := st.UpdateDelegation(ctx, syn2); err != nil {
		t.Fatal(err)
	}
	slot.mu.Lock()
	slot.activeBatchID = synBatch
	slot.mu.Unlock()
	mgr.checkAndFanInBatch(superSess.ID, synBatch)
	if state := batchState(); state != "waiting" {
		t.Fatalf("active spawning turn allowed early fan-in: %s", state)
	}
	// While another parent turn is busy, use exactly one durable callback,
	// never a volatile in-memory queue entry.
	slot.mu.Lock()
	slot.activeBatchID = ""
	slot.mu.Unlock()
	for i := 0; i < 2; i++ {
		mgr.checkAndFanInBatch(superSess.ID, synBatch)
		if state := batchState(); state != "ready" {
			t.Fatalf("callback not durable: %q", state)
		}
	}
	slot.mu.Lock()
	n := len(slot.queue)
	slot.running = false
	slot.mu.Unlock()
	if n != 0 {
		t.Fatalf("unexpected volatile callbacks: %d", n)
	}
	items, err := st.ListDelegationsByBatch(ctx, synBatch)
	if err != nil {
		t.Fatal(err)
	}
	text := batchCallbackText(synBatch, items)
	if !strings.Contains(text, syn1.ResultSummary) || !strings.Contains(text, syn2.ResultSummary) || !strings.Contains(text, synBatch) {
		t.Fatalf("missing aggregate: %s", text)
	}

}

func TestSuperRoutingConfigPersistsUpdatesRouterAndDetailedDelegation(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir:    dir,
		ConfigPath: cfgPath,
		Store:      st,
		Bus:        core.NewEventBus(),
		Router:     core.NewRouter("mock", "mock"),
	})
	mgr.RegisterWorker(mock.New())

	// 1. Verify recommended defaults: SOTA Brain claude/claude-sonnet-4-5 + codex/gpt-5.4 for triage.
	def := mgr.GetSuperRoutingConfig()
	if def.BrainWorker != "claude" || def.BrainModel != "claude-sonnet-4-5" || def.BrainThinking != "high" {
		t.Fatalf("unexpected default brain config: %+v", def)
	}
	foundTriageCodex := false
	for _, r := range def.Rules {
		if r.PresetID == "incident-triage" && r.Worker == "codex" && r.Model == "gpt-5.4" {
			foundTriageCodex = true
		}
	}
	if !foundTriageCodex {
		t.Fatalf("expected default routing rules to assign incident-triage -> codex/gpt-5.4, got %+v", def.Rules)
	}

	// 2. Update routing config -> persists to config.json, rewrites ROUTER.md, and applies model/thinking to Brain.
	ctx := context.Background()
	superSess, err := mgr.GetOrCreateSuperSession(ctx)
	if err != nil {
		t.Fatalf("GetOrCreateSuperSession: %v", err)
	}
	next := def
	next.BrainWorker = "mock"
	next.BrainModel = "mock-sota-v1"
	next.BrainThinking = "max"
	next.CustomPolicy = "P0 故障必须深挖代码根因，禁止只看表层日志"
	updated, err := mgr.UpdateSuperRoutingConfig(ctx, next, true)
	if err != nil {
		t.Fatalf("UpdateSuperRoutingConfig: %v", err)
	}
	if updated.BrainModel != "mock-sota-v1" {
		t.Fatalf("expected updated BrainModel=mock-sota-v1, got %+v", updated)
	}
	routerBytes, err := os.ReadFile(filepath.Join(dir, "router", "ROUTER.md"))
	if err != nil {
		t.Fatalf("read ROUTER.md: %v", err)
	}
	routerText := string(routerBytes)
	if !strings.Contains(routerText, "Incident Triage & Root-Cause") || !strings.Contains(routerText, "P0 故障必须深挖代码根因") {
		t.Fatalf("expected ROUTER.md to include smart routing table & custom policy, got:\n%s", routerText)
	}
	reloadedSess, _ := st.GetSession(ctx, superSess.ID)
	if reloadedSess.ActiveWorker.Model != "mock-sota-v1" || reloadedSess.ActiveWorker.ThinkingLevel != "max" {
		t.Fatalf("expected Brain session updated in-place, got %+v", reloadedSess.ActiveWorker)
	}

	// 3. Detailed delegation persists Model & RoutingReason cleanly.
	dlg, err := mgr.DelegateSubtaskDetailed(ctx, superSess.ID, "", "mock", "gpt-5.4", "high", "", "", "线上故障深挖命中 codex 规则", "排查 OOM 根因")
	if err != nil {
		t.Fatalf("DelegateSubtaskDetailed: %v", err)
	}
	gotDlg, err := st.GetDelegationByChild(ctx, dlg.ChildSessionID)
	if err != nil {
		t.Fatalf("GetDelegationByChild: %v", err)
	}
	if gotDlg.Model != "gpt-5.4" || gotDlg.RoutingReason != "线上故障深挖命中 codex 规则" {
		t.Fatalf("expected persisted model & routing_reason, got %+v", gotDlg)
	}
}

func TestSuperMissionTimelineLineageAndConclusionExtraction(t *testing.T) {
	// 1. Verify extractFinalAssistantConclusion discards pre-tool narration and captures final verdict.
	sampleEvs := []core.CanonicalEvent{
		{Seq: 1, Type: core.EventUserMessage, Payload: []byte(`{"text":"排查 OOM"}`)},
		{Seq: 2, Type: core.EventWorkerDelta, Payload: []byte(`{"delta":"我会先加载排查技能，并查看日志。"}`)},
		{Seq: 3, Type: core.EventWorkerToolCall, Payload: []byte(`{"call_id":"c1","title":"执行命令"}`)},
		{Seq: 4, Type: core.EventWorkerToolResult, Payload: []byte(`{"call_id":"c1","status":"completed"}`)},
		{Seq: 5, Type: core.EventWorkerDelta, Payload: []byte(`{"delta":"根因已确认：executor 内存上限 8G 触发 shuffle OOM，建议调大至 32G 重跑。"}`)},
	}
	gotConclusion := extractFinalAssistantConclusion(sampleEvs, 500)
	if strings.Contains(gotConclusion, "我会先加载") || !strings.Contains(gotConclusion, "调大至 32G 重跑") {
		t.Fatalf("expected final post-tool verdict without narration, got %q", gotConclusion)
	}

	// 2. Verify BuildSuperMissionTimeline builds clean lineage, merges follow-ups & fan-ins, and counts accurately.
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: dir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr.RegisterWorker(mock.New())

	ctx := context.Background()
	superSess, err := mgr.GetOrCreateSuperSession(ctx)
	if err != nil {
		t.Fatalf("GetOrCreateSuperSession: %v", err)
	}
	slot, err := mgr.getOrCreateSlot(superSess.ID)
	if err != nil {
		t.Fatalf("getOrCreateSlot: %v", err)
	}

	t0 := time.Now().UTC().Add(-10 * time.Minute)
	// Mission 1 trigger
	ev1, _ := mgr.appendAndPublish(slot, core.CanonicalEvent{
		SessionID:     superSess.ID,
		Type:          core.EventUserMessage,
		SourceSurface: "feishu_cmd",
		Timestamp:     t0,
		Payload:       []byte(`{"text":"/axon 排查宪法判官误报率突增 62% 的根因"}`),
	})
	// Delegation spawned for Mission 1
	doneAt := t0.Add(2 * time.Minute)
	_ = st.CreateDelegation(ctx, core.DelegationTask{
		ID:              "dlg_m1",
		BatchID:         "bat_m1",
		ParentSessionID: superSess.ID,
		ChildSessionID:  "sess_child_m1",
		PresetID:        "incident-triage",
		PresetName:      "Incident Triage Specialist",
		PresetAvatar:    "🚨",
		Worker:          "codex",
		Model:           "gpt-5.4",
		RoutingReason:   "线上根因深挖",
		Task:            "排查宪法判官误报",
		Status:          "completed",
		ResultSummary:   "确认是新判官未覆盖溢出分支导致误报 62%",
		CreatedAt:       t0.Add(10 * time.Second),
		CompletedAt:     &doneAt,
	})
	// Internal super_callback must NOT become a separate Mission!
	_, _ = mgr.appendAndPublish(slot, core.CanonicalEvent{
		SessionID:     superSess.ID,
		Type:          core.EventUserMessage,
		SourceSurface: "super_callback",
		Timestamp:     doneAt.Add(2 * time.Second),
		Payload:       []byte(`{"text":"[系统汇聚回调 · 并行批次 bat_m1 全部 1/1 个专家任务已完成]"}`),
	})
	// Decision card emitted for Mission 1
	_, _ = mgr.CreateDecisionCard(ctx, core.DecisionCard{
		SessionID: superSess.ID,
		Kind:      core.DecisionKindOpt,
		Title:     "宪法判官误报 62% 处置方案",
		Summary:   "根因已确认为判官换代，建议先回滚保交付。",
		Options:   []core.DecisionOption{{Label: "回滚保交付"}, {Label: "直接热修"}},
		CreatedAt: doneAt.Add(15 * time.Second),
	})
	// Follow-up tagged with Mission 1 ID must merge into Mission 1 (NOT create Mission 2!)
	_, _ = mgr.appendAndPublish(slot, core.CanonicalEvent{
		SessionID:     superSess.ID,
		Type:          core.EventUserMessage,
		SourceSurface: "web",
		Timestamp:     doneAt.Add(1 * time.Minute),
		Payload:       []byte(`{"text":"[事务血缘: mis_` + fmt.Sprintf("%d", ev1.Seq) + `] 再确认一下影响了几个合版任务"}`),
	})

	tl, err := mgr.BuildSuperMissionTimeline(ctx, superSess.ID)
	if err != nil {
		t.Fatalf("BuildSuperMissionTimeline: %v", err)
	}
	if len(tl.Missions) != 1 {
		t.Fatalf("expected 1 merged mission (callbacks + tagged follow-ups merged), got %d: %+v", len(tl.Missions), tl.Missions)
	}
	m1 := tl.Missions[0]
	if m1.Title != "宪法判官误报 62% 处置方案" {
		t.Fatalf("expected title from decision card, got %q", m1.Title)
	}
	if m1.Status != "pending_decision" || tl.Counts.PendingDecision != 1 {
		t.Fatalf("expected pending_decision status & count=1, got status=%s counts=%+v", m1.Status, tl.Counts)
	}
	if len(m1.Delegations) != 1 || m1.Delegations[0].Worker != "codex" || m1.FollowUpCount != 1 {
		t.Fatalf("expected 1 codex delegation & 1 merged follow-up, got dlgs=%d followups=%d", len(m1.Delegations), m1.FollowUpCount)
	}
}

func TestEstimateSessionContextPercentRespectsHandoverAndGeminiTokens(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: dir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr.RegisterWorker(mock.New())

	ctx := context.Background()
	superSess, err := mgr.GetOrCreateSuperSession(ctx)
	if err != nil {
		t.Fatalf("GetOrCreateSuperSession: %v", err)
	}

	t0 := time.Now().UTC().Add(-20 * time.Minute)
	// Old pre-handover usage at 89% (pi)
	_ = st.UpsertUsageRecord(ctx, core.UsageRecord{
		RecordKey:     "rec_old_pi",
		SessionID:     superSess.ID,
		Adapter:       "pi",
		Model:         "claude-sonnet-4-5",
		ContextTokens: 114000,
		ContextWindow: 128000,
		RecordedAt:    t0,
	})
	if pct := mgr.estimateSessionContextPercent(ctx, superSess.ID); pct < 88 || pct > 90 {
		t.Fatalf("expected ~89%% before handover, got %.2f%%", pct)
	}

	// Handover occurs at t0 + 5m -> context percent must reset to 0% (never re-read old 89%!).
	handoverAt := t0.Add(5 * time.Minute)
	_ = st.CreateHandoverRecord(ctx, core.SuperHandoverRecord{
		ID:             "hov_test_1",
		SessionID:      superSess.ID,
		Trigger:        "auto",
		ContextPercent: 89.0,
		CreatedAt:      handoverAt,
	})
	if pct := mgr.estimateSessionContextPercent(ctx, superSess.ID); pct != 0 {
		t.Fatalf("expected 0%% immediately after handover, got %.2f%%", pct)
	}

	// New gemini turn after handover reports UncachedInput+CacheRead with ContextTokens=0 -> must compute ~4.08%!
	_ = st.UpsertUsageRecord(ctx, core.UsageRecord{
		RecordKey:     "rec_new_gemini",
		SessionID:     superSess.ID,
		Adapter:       "gemini",
		Model:         "gemini-2.5-pro",
		UncachedInput: 23493,
		CacheRead:     17374,
		ContextTokens: 0,
		ContextWindow: 1000000,
		RecordedAt:    handoverAt.Add(2 * time.Minute),
	})
	pct := mgr.estimateSessionContextPercent(ctx, superSess.ID)
	if pct < 3.5 || pct > 4.5 {
		t.Fatalf("expected ~4.08%% for gemini turn after handover, got %.2f%%", pct)
	}
}

func TestPickDecisionCardAckSilentConcurrentAndCustomNote(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: dir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr.RegisterWorker(&recordingMockAdapter{name: "mock"})
	defer mgr.Close()

	ctx := context.Background()
	superSess, err := mgr.GetOrCreateSuperSession(ctx)
	if err != nil {
		t.Fatalf("GetOrCreateSuperSession: %v", err)
	}

	// Create a linked Case with 2 pending decision cards to verify silent ack and multi-card resolve guard.
	linkedCase, err := st.CreateCase(ctx, core.Case{
		Zone:             core.WorldZoneCorp,
		Kind:             core.CaseKindIncident,
		Status:           core.CaseStatusWaitingUser,
		Priority:         "P1",
		Title:            "OrderService OOM 归档确认",
		Summary:          "任务已恢复，待确认归档",
		PrimarySessionID: superSess.ID,
		Audience:         core.WorldAudiencePrivate,
	})
	if err != nil {
		t.Fatalf("CreateCase: %v", err)
	}

	cardAck1, err := mgr.CreateDecisionCard(ctx, core.DecisionCard{
		SessionID: superSess.ID,
		CaseID:    linkedCase.ID,
		Kind:      core.DecisionKindOpt,
		Title:     "归档确认 1",
		Summary:   "确认知悉即可",
		Options: []core.DecisionOption{
			{Key: "ack_1", Label: "已收到", Effect: core.DecisionEffectAck},
			{Key: "exec_1", Label: "继续排查", Effect: core.DecisionEffectExecute},
		},
	})
	if err != nil {
		t.Fatalf("create cardAck1: %v", err)
	}
	cardAck2, err := mgr.CreateDecisionCard(ctx, core.DecisionCard{
		SessionID: superSess.ID,
		CaseID:    linkedCase.ID,
		Kind:      core.DecisionKindOpt,
		Title:     "归档确认 2",
		Summary:   "兼容旧卡纯归档文案",
		Options: []core.DecisionOption{
			{Key: "legacy_ack", Label: "确认知悉并归档"},
		},
	})
	if err != nil {
		t.Fatalf("create cardAck2: %v", err)
	}

	countEventsByType := func(evType core.EventType) int {
		evs, _ := mgr.ReplayEvents(ctx, superSess.ID, 0)
		n := 0
		for _, ev := range evs {
			if ev.Type == evType {
				n++
			}
		}
		return n
	}

	// 1. Ack cardAck1 (by option key) must settle silently WITHOUT waking the worker,
	//    and must NOT resolve the Case yet because cardAck2 is still pending.
	picked1, err := mgr.PickDecisionCard(ctx, cardAck1.ID, "ack_1", "", "web", true)
	if err != nil {
		t.Fatalf("PickDecisionCard ack1: %v", err)
	}
	if picked1.State != core.DecisionStatePicked || picked1.PickedOption != "已收到" {
		t.Fatalf("unexpected picked1: %+v", picked1)
	}
	if n := countEventsByType(core.EventUserMessage); n != 0 {
		t.Fatalf("silent ack must NOT wake worker, got %d EventUserMessage(s)", n)
	}
	cAfter1, _ := st.GetCase(ctx, linkedCase.ID)
	if cAfter1.Status != core.CaseStatusWaitingUser {
		t.Fatalf("case with another pending card must stay waiting_user, got %s", cAfter1.Status)
	}

	// 2. Ack cardAck2 (legacy label fallback) must also stay silent AND resolve the Case now that 0 pending cards remain.
	if _, err := mgr.PickDecisionCard(ctx, cardAck2.ID, "确认知悉并归档", "", "web", true); err != nil {
		t.Fatalf("PickDecisionCard ack2: %v", err)
	}
	if n := countEventsByType(core.EventUserMessage); n != 0 {
		t.Fatalf("legacy silent ack must NOT wake worker, got %d EventUserMessage(s)", n)
	}
	cAfter2, _ := st.GetCase(ctx, linkedCase.ID)
	if cAfter2.Status != core.CaseStatusResolved {
		t.Fatalf("case should transition to resolved when last pending card is acked, got %s", cAfter2.Status)
	}
	cevs, _ := st.ListCaseEvents(ctx, linkedCase.ID, 10)
	resolvedFacts := 0
	for _, ce := range cevs {
		if ce.Kind == "decision_resolved" {
			resolvedFacts++
		}
	}
	if resolvedFacts != 2 {
		t.Fatalf("expected 2 decision_resolved case events, got %d", resolvedFacts)
	}

	// 3. Free-text customNote ALWAYS overrides ack and wakes the worker!
	cardCustomOverride, err := mgr.CreateDecisionCard(ctx, core.DecisionCard{
		SessionID: superSess.ID,
		Kind:      core.DecisionKindOpt,
		Title:     "带补充意见的归档",
		Summary:   "测试 customNote 覆盖 ack",
		Options:   []core.DecisionOption{{Key: "ack_opt", Label: "确认知悉并归档", Effect: core.DecisionEffectAck}},
	})
	if err != nil {
		t.Fatalf("create cardCustomOverride: %v", err)
	}
	if _, err := mgr.PickDecisionCard(ctx, cardCustomOverride.ID, "ack_opt", "顺便把昨天的告警日志也复核一下", "web", true); err != nil {
		t.Fatalf("PickDecisionCard customNote override: %v", err)
	}
	if n := countEventsByType(core.EventUserMessage); n != 1 {
		t.Fatalf("customNote must override ack and wake worker once, got %d EventUserMessage(s)", n)
	}

	// Wait for the mock worker turn to finish before testing concurrent double-click.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !mgr.GetSessionRuntime(ctx, superSess.ID).Running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 4. Concurrent double-click race: only ONE caller wins atomic SQLite transition,
	//    emitting exactly 1 EventDecisionUpdated and waking the worker at most once.
	cardRace, err := mgr.CreateDecisionCard(ctx, core.DecisionCard{
		SessionID: superSess.ID,
		Kind:      core.DecisionKindOpt,
		Title:     "并发双击防重",
		Summary:   "验证条件原子更新",
		Options:   []core.DecisionOption{{Key: "go", Label: "立即执行", Effect: core.DecisionEffectExecute}},
	})
	if err != nil {
		t.Fatalf("create cardRace: %v", err)
	}
	beforeUpdated := countEventsByType(core.EventDecisionUpdated)
	beforeUserMsgs := countEventsByType(core.EventUserMessage)

	const racers = 8
	var wg sync.WaitGroup
	errs := make(chan error, racers)
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, pErr := mgr.PickDecisionCard(ctx, cardRace.ID, "go", "", "web", true)
			errs <- pErr
		}()
	}
	wg.Wait()
	close(errs)
	for pErr := range errs {
		if pErr != nil {
			t.Fatalf("concurrent PickDecisionCard returned unexpected err: %v", pErr)
		}
	}
	if got := countEventsByType(core.EventDecisionUpdated) - beforeUpdated; got != 1 {
		t.Fatalf("expected exactly 1 EventDecisionUpdated winner across %d concurrent clicks, got %d", racers, got)
	}
	if got := countEventsByType(core.EventUserMessage) - beforeUserMsgs; got != 1 {
		t.Fatalf("expected exactly 1 worker wake-up across %d concurrent clicks, got %d", racers, got)
	}
}

func TestGetOrCreateSuperSessionForZonePhysicalIsolation(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	vault, err := onecontext.NewVault(filepath.Join(dir, "vault"), "default", st)
	if err != nil {
		t.Fatalf("open vault: %v", err)
	}

	mgr := NewManager(Options{
		DataDir: dir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
		Vault:   vault,
	})
	mgr.RegisterWorker(&recordingMockAdapter{name: "mock"})
	defer mgr.Close()

	ctx := context.Background()
	corpSess, err := mgr.GetOrCreateSuperSessionForZone(ctx, core.WorldZoneCorp)
	if err != nil {
		t.Fatalf("GetOrCreateSuperSessionForZone(corp): %v", err)
	}
	personalSess, err := mgr.GetOrCreateSuperSessionForZone(ctx, core.WorldZonePersonal)
	if err != nil {
		t.Fatalf("GetOrCreateSuperSessionForZone(personal): %v", err)
	}

	if corpSess.ID == personalSess.ID {
		t.Fatalf("corp and personal SuperBrain sessions MUST be physically isolated, got same ID %q", corpSess.ID)
	}
	if corpSess.Zone != core.WorldZoneCorp || personalSess.Zone != core.WorldZonePersonal {
		t.Fatalf("unexpected zones: corp=%q personal=%q", corpSess.Zone, personalSess.Zone)
	}
	if !corpSess.IsSuper || !personalSess.IsSuper {
		t.Fatalf("both zone super sessions must have IsSuper=true")
	}

	// Repeat lookups must return the exact same zone-partitioned sessions.
	corpAgain, err := mgr.GetOrCreateSuperSessionForZone(ctx, "default")
	if err != nil || corpAgain.ID != corpSess.ID {
		t.Fatalf("default zone should map to corp super session %q, got %q err=%v", corpSess.ID, corpAgain.ID, err)
	}
	personalAgain, err := mgr.GetOrCreateSuperSessionForZone(ctx, "personal")
	if err != nil || personalAgain.ID != personalSess.ID {
		t.Fatalf("personal zone should return same super session %q, got %q err=%v", personalSess.ID, personalAgain.ID, err)
	}

	// Seed a corp Case and a legacy vault handover note; neither may leak into the personal SuperBrain context!
	_, _ = st.CreateCase(ctx, core.Case{
		Zone:     core.WorldZoneCorp,
		Kind:     core.CaseKindIncident,
		Status:   core.CaseStatusInvestigating,
		Priority: "P0",
		Title:    "CORP_SECRET_INCIDENT_999",
		Summary:  "机密企业告警内容",
		Audience: core.WorldAudiencePrivate,
	})
	_, _ = vault.UpsertWithMeta(ctx, "super_handover_latest", "VAULT_CROSS_ZONE_LEAK_888", onecontext.NoteMeta{
		Scope: onecontext.ScopeCorp,
		Kind:  onecontext.KindHandover,
	})

	personalCtx := mgr.buildSuperRouterContextForSession(ctx, personalSess)
	if strings.Contains(personalCtx, "CORP_SECRET_INCIDENT_999") {
		t.Fatalf("personal SuperBrain context leaked corp Case:\n%s", personalCtx)
	}
	if strings.Contains(personalCtx, "VAULT_CROSS_ZONE_LEAK_888") {
		t.Fatalf("personal SuperBrain context leaked legacy super_handover_latest vault note:\n%s", personalCtx)
	}
}

func TestResolveIngressUnifiedRouting(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: dir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr.RegisterWorker(mock.New())
	ctx := context.Background()

	// 1. P2P DM merge_forward routes to SuperBrain WITHOUT hijacking sticky DM binding.
	dmMF := mgr.ResolveIngress(ctx, core.IngressEnvelope{
		RequestID:      "req_dm_mf",
		Surface:        "feishu",
		ChannelType:    core.IngressChannelDM,
		MessageType:    "merge_forward",
		BoundSessionID: "sess_existing_dm",
		Text:           "合并转发的群聊记录",
	})
	if dmMF.Action != core.IngressActionRouteSuperBrain || dmMF.ShouldBindDM || dmMF.ReplyPrivatelyOnly {
		t.Fatalf("unexpected DM merge_forward decision: %+v", dmMF)
	}
	if dmMF.PhaseText != "正在拉取群聊上下文并调度中枢主脑..." {
		t.Fatalf("unexpected DM merge_forward PhaseText: %q", dmMF.PhaseText)
	}

	// 2. Public group /super routes to SuperBrain with ReplyPrivatelyOnly=true (Codex P0-2).
	pubSuper := mgr.ResolveIngress(ctx, core.IngressEnvelope{
		RequestID:     "req_pub_super",
		Surface:       "feishu",
		ChannelType:   core.IngressChannelPublicGroup,
		IsPublicGroup: true,
		ChatID:        "oc_shared_group",
		Text:          "/super 帮我把群里这个故障和我的私密排查汇总下",
	})
	if pubSuper.Action != core.IngressActionRouteSuperBrain || !pubSuper.ReplyPrivatelyOnly || pubSuper.Audience != core.WorldAudiencePublicGroup {
		t.Fatalf("public group /super must route to super brain with ReplyPrivatelyOnly=true, got: %+v", pubSuper)
	}
	if pubSuper.PhaseText != "正在拉取群聊上下文并调度中枢主脑..." {
		t.Fatalf("unexpected public group /super PhaseText: %q", pubSuper.PhaseText)
	}

	// 3. Public group /axon creates an isolated execution session with accurate non-super PhaseText.
	pubAxon := mgr.ResolveIngress(ctx, core.IngressEnvelope{
		RequestID:     "req_pub_axon",
		Surface:       "feishu",
		ChannelType:   core.IngressChannelPublicGroup,
		IsPublicGroup: true,
		ChatID:        "oc_shared_group",
		Text:          "/axon 帮我看下这个 SQL 报错原因",
	})
	if pubAxon.Action != core.IngressActionCreateExecution || pubAxon.ReplyPrivatelyOnly || pubAxon.Audience != core.WorldAudiencePublicGroup {
		t.Fatalf("unexpected public group /axon decision: %+v", pubAxon)
	}
	if pubAxon.PhaseText != "正在拉取群聊上下文并分析..." {
		t.Fatalf("public group /axon must NOT claim SuperBrain in PhaseText, got: %q", pubAxon.PhaseText)
	}

	// 4. Topic group root creates execution session; bound thread routes existing.
	topicRoot := mgr.ResolveIngress(ctx, core.IngressEnvelope{
		Surface:      "feishu",
		ChannelType:  core.IngressChannelTopicGroup,
		IsTopicGroup: true,
		ChatID:       "oc_topic_ws",
		Text:         "修复一下编译报错",
	})
	if topicRoot.Action != core.IngressActionCreateExecution || topicRoot.PhaseText != "正在拉取群聊上下文并分析..." {
		t.Fatalf("unexpected topic root decision: %+v", topicRoot)
	}
	topicReply := mgr.ResolveIngress(ctx, core.IngressEnvelope{
		Surface:        "feishu",
		ChannelType:    core.IngressChannelTopicGroup,
		IsTopicGroup:   true,
		BoundSessionID: "sess_topic_1",
		Text:           "顺便跑下单测",
	})
	if topicReply.Action != core.IngressActionRouteExisting || topicReply.TargetSessionID != "sess_topic_1" || topicReply.PhaseText != "正在拉取群聊上下文并分析..." {
		t.Fatalf("unexpected topic reply decision: %+v", topicReply)
	}

	// 5. Monitor alert defaults to SuperBrain.
	alertDec := mgr.ResolveIngress(ctx, core.IngressEnvelope{
		Surface:     "feishu",
		ChannelType: core.IngressChannelMonitorAlert,
		Text:        "P0 告警：executor OOM",
	})
	if alertDec.Action != core.IngressActionRouteSuperBrain || alertDec.PhaseText != "正在拉取群聊上下文并调度中枢主脑..." {
		t.Fatalf("unexpected monitor alert decision: %+v", alertDec)
	}
}

func TestSendPromptPropagatesRequestIDAndDeferredReplay(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: dir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr.RegisterWorker(&recordingMockAdapter{name: "mock"})
	defer mgr.Close()

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, "request-id-trace", "", "mock")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	extractUserMsgReqIDs := func() []string {
		evs, _ := mgr.ReplayEvents(ctx, sess.ID, 0)
		var ids []string
		for _, ev := range evs {
			if ev.Type != core.EventUserMessage {
				continue
			}
			var p struct {
				RequestID string `json:"request_id"`
			}
			if json.Unmarshal(ev.Payload, &p) == nil {
				ids = append(ids, p.RequestID)
			}
		}
		return ids
	}

	// 1. Direct dispatch carries request_id onto EventUserMessage.
	ctxDirect := core.WithPromptRequestID(ctx, "req_direct_001")
	if err := mgr.SendPrompt(ctxDirect, sess.ID, "feishu", "第一条消息"); err != nil {
		t.Fatalf("SendPrompt direct: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !mgr.GetSessionRuntime(ctx, sess.ID).Running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 2. Queued prompt during rollover/busy preserves request_id when later dispatched.
	slot, err := mgr.getOrCreateSlot(sess.ID)
	if err != nil {
		t.Fatalf("getOrCreateSlot: %v", err)
	}
	slot.mu.Lock()
	slot.rolloverInProgress = true
	slot.mu.Unlock()

	ctxQueued := core.WithPromptRequestID(ctx, "req_queued_002")
	queued, err := mgr.SendPromptWithMode(ctxQueued, sess.ID, "feishu", "轮换期间排队消息", "auto")
	if err != nil || !queued {
		t.Fatalf("expected prompt to queue while rolloverInProgress=true, got queued=%v err=%v", queued, err)
	}
	// Release rollover flag and promote the queued item to verify request_id flows into EventUserMessage.
	slot.mu.Lock()
	slot.rolloverInProgress = false
	qid := ""
	if len(slot.queue) > 0 {
		qid = slot.queue[0].ID
	}
	slot.mu.Unlock()
	if qid == "" {
		t.Fatalf("expected queued entry in slot.queue")
	}
	if err := mgr.PromoteQueuedPrompt(ctx, sess.ID, qid); err != nil {
		t.Fatalf("PromoteQueuedPrompt: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !mgr.GetSessionRuntime(ctx, sess.ID).Running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 3. Upgrade-drain deferral persists RequestID in SQLite and restores it on ReplayDeferredPrompts.
	draining := true
	mgr.SetDrainCheck(func() bool { return draining })
	ctxDrain := core.WithPromptRequestID(ctx, "req_drain_003")
	_, drainErr := mgr.SendPromptWithMode(ctxDrain, sess.ID, "feishu", "升级排空暂存消息", "auto")
	if !errors.Is(drainErr, core.ErrDeferredForUpgrade) {
		t.Fatalf("expected ErrDeferredForUpgrade while draining, got %v", drainErr)
	}
	deferred, err := st.ListDeferredPrompts(ctx)
	if err != nil || len(deferred) != 1 || deferred[0].RequestID != "req_drain_003" {
		t.Fatalf("expected persisted DeferredPrompt with RequestID=req_drain_003, got %+v err=%v", deferred, err)
	}

	draining = false
	replayed := mgr.ReplayDeferredPrompts(ctx)
	if replayed != 1 {
		t.Fatalf("expected 1 replayed deferred prompt, got %d", replayed)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !mgr.GetSessionRuntime(ctx, sess.ID).Running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	gotIDs := extractUserMsgReqIDs()
	wantIDs := []string{"req_direct_001", "req_queued_002", "req_drain_003"}
	if len(gotIDs) != len(wantIDs) {
		t.Fatalf("expected request_ids %v, got %v", wantIDs, gotIDs)
	}
	for i := range wantIDs {
		if gotIDs[i] != wantIDs[i] {
			t.Fatalf("mismatch at index %d: want %q got %q (all=%v)", i, wantIDs[i], gotIDs[i], gotIDs)
		}
	}
}

func TestPickDecisionCardDirectDeliveryPromptRequestIDAndMissionConclusion(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: dir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr.RegisterWorker(&recordingMockAdapter{name: "mock"})
	defer mgr.Close()

	ctx := context.Background()
	superSess, err := mgr.GetOrCreateSuperSession(ctx)
	if err != nil {
		t.Fatalf("GetOrCreateSuperSession: %v", err)
	}

	// 1. PickDecisionCard injects direct-delivery conclusion card instructions and a dec_pick:<id> request_id
	//    when the caller does not pass an explicit request_id (e.g. Web UI click).
	cardWeb, err := mgr.CreateDecisionCard(ctx, core.DecisionCard{
		SessionID: superSess.ID,
		Kind:      core.DecisionKindOpt,
		Title:     "P1 批量爆发定界（13 单失败 + 5 单高危）",
		Summary:   "旧决策卡摘要：检测到 13 单 knobs_json 超长失败。",
		Options: []core.DecisionOption{
			{Key: "opt_1", Label: "拟定升级上游平台文案与止损提醒", Style: "primary", Effect: core.DecisionEffectExecute},
			{Key: "ack_1", Label: "确认知悉并归档", Style: "default", Effect: core.DecisionEffectAck},
		},
	})
	if err != nil {
		t.Fatalf("CreateDecisionCard(web): %v", err)
	}
	if _, err := mgr.PickDecisionCard(ctx, cardWeb.ID, "opt_1", "", "web", true); err != nil {
		t.Fatalf("PickDecisionCard(web): %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !mgr.GetSessionRuntime(ctx, superSess.ID).Running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 2. Explicit caller request_id (e.g. Feishu button click) must be preserved verbatim.
	cardFeishu, err := mgr.CreateDecisionCard(ctx, core.DecisionCard{
		SessionID: superSess.ID,
		Kind:      core.DecisionKindOpt,
		Title:     "另一项待决事项",
		Summary:   "摘要",
		Options: []core.DecisionOption{
			{Key: "opt_1", Label: "直接执行", Style: "primary", Effect: core.DecisionEffectExecute},
		},
	})
	if err != nil {
		t.Fatalf("CreateDecisionCard(feishu): %v", err)
	}
	feishuCtx := core.WithPromptRequestID(ctx, "req_feishu_btn_99")
	if _, err := mgr.PickDecisionCard(feishuCtx, cardFeishu.ID, "opt_1", "", "feishu", true); err != nil {
		t.Fatalf("PickDecisionCard(feishu): %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !mgr.GetSessionRuntime(ctx, superSess.ID).Running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	events, err := mgr.ReplayEvents(ctx, superSess.ID, 0)
	if err != nil {
		t.Fatalf("ReplayEvents: %v", err)
	}
	var webReqID, feishuReqID, webPrompt string
	for _, ev := range events {
		if ev.Type != core.EventUserMessage {
			continue
		}
		var p struct {
			Text      string `json:"text"`
			RequestID string `json:"request_id"`
		}
		_ = json.Unmarshal(ev.Payload, &p)
		if strings.Contains(p.Text, "P1 批量爆发定界") {
			webReqID = p.RequestID
			webPrompt = p.Text
		}
		if strings.Contains(p.Text, "另一项待决事项") {
			feishuReqID = p.RequestID
		}
	}
	if webReqID != "dec_pick:"+cardWeb.ID {
		t.Fatalf("expected default dec_pick request_id %q, got %q", "dec_pick:"+cardWeb.ID, webReqID)
	}
	if !strings.Contains(webPrompt, "axon super reply") || !strings.Contains(webPrompt, "--ack-opt") {
		t.Fatalf("expected direct-delivery conclusion card requirement in prompt, got %q", webPrompt)
	}
	if feishuReqID != "req_feishu_btn_99" {
		t.Fatalf("expected caller request_id preserved as req_feishu_btn_99, got %q", feishuReqID)
	}
}

func TestBuildSuperMissionTimelineSurfacesDirectDecisionReplyWithoutClobberingDecisionCard(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: dir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr.RegisterWorker(mock.New())

	ctx := context.Background()
	superSess, err := mgr.GetOrCreateSuperSession(ctx)
	if err != nil {
		t.Fatalf("GetOrCreateSuperSession: %v", err)
	}
	slot, err := mgr.getOrCreateSlot(superSess.ID)
	if err != nil {
		t.Fatalf("getOrCreateSlot: %v", err)
	}

	t0 := time.Now().UTC().Add(-15 * time.Minute)
	// Trigger turn -> callback turn that emits decision card + short closing narration.
	_, _ = mgr.appendAndPublish(slot, core.CanonicalEvent{
		SessionID:     superSess.ID,
		Type:          core.EventUserMessage,
		SourceSurface: "feishu-auto-alert",
		Timestamp:     t0,
		Payload:       []byte(`{"text":"【来源：监控群 · P1 告警】合规清洗任务执行失败"}`),
	})
	_, _ = mgr.appendAndPublish(slot, core.CanonicalEvent{
		SessionID:     superSess.ID,
		Type:          core.EventUserMessage,
		SourceSurface: "super_callback",
		Timestamp:     t0.Add(2 * time.Minute),
		Payload:       []byte(`{"text":"[系统汇聚回调 · 并行批次 bat_1 1/1 个专家任务已结束]"}`),
	})
	card, err := mgr.CreateDecisionCard(ctx, core.DecisionCard{
		SessionID: superSess.ID,
		Kind:      core.DecisionKindOpt,
		Title:     "P1 批量爆发定界（13 单失败 + 5 单高危）",
		Summary:   "根因实锤：knobs_json 超数据库长度上限，建议升级平台侧排查。",
		Options: []core.DecisionOption{
			{Key: "opt_1", Label: "拟定升级文案与止损提醒", Style: "primary", Effect: core.DecisionEffectExecute},
		},
		CreatedAt: t0.Add(2*time.Minute + 15*time.Second),
	})
	if err != nil {
		t.Fatalf("CreateDecisionCard: %v", err)
	}
	// Closing narration in the SAME turn that emitted the decision card must NOT override decision summary.
	_, _ = mgr.appendAndPublish(slot, core.CanonicalEvent{
		SessionID: superSess.ID,
		Type:      core.EventWorkerDelta,
		Timestamp: t0.Add(2*time.Minute + 18*time.Second),
		Payload:   []byte(`{"delta":"已发出决策卡，请点击确认。"}`),
	})

	tlBeforePick, err := mgr.BuildSuperMissionTimeline(ctx, superSess.ID)
	if err != nil || len(tlBeforePick.Missions) != 1 {
		t.Fatalf("BuildSuperMissionTimeline before pick: err=%v len=%d", err, len(tlBeforePick.Missions))
	}
	if !strings.Contains(tlBeforePick.Missions[0].Conclusion, "根因实锤") {
		t.Fatalf("expected decision card summary while pending/same-turn narration, got %q", tlBeforePick.Missions[0].Conclusion)
	}

	// Now resolve the decision and simulate a subsequent direct-answer turn (without emitting a second card).
	if _, err := mgr.PickDecisionCard(ctx, card.ID, "opt_1", "", "feishu", false); err != nil {
		t.Fatalf("PickDecisionCard: %v", err)
	}
	pickTime := t0.Add(5 * time.Minute)
	_, _ = mgr.appendAndPublish(slot, core.CanonicalEvent{
		SessionID:     superSess.ID,
		Type:          core.EventUserMessage,
		SourceSurface: "feishu",
		Timestamp:     pickTime,
		Payload:       []byte(`{"text":"针对决策「P1 批量爆发定界（13 单失败 + 5 单高危）」，我确认选择：**拟定升级文案与止损提醒**，请按此执行。"}`),
	})
	_, _ = mgr.appendAndPublish(slot, core.CanonicalEvent{
		SessionID: superSess.ID,
		Type:      core.EventWorkerDelta,
		Timestamp: pickTime.Add(8 * time.Second),
		Payload:   []byte(`{"delta":"两份沟通文案已拟好（均未发送，可直接复制使用）：\n1. 发给平台侧的升级文案\n2. 给业务方的止损提醒"}`),
	})

	tlAfterPick, err := mgr.BuildSuperMissionTimeline(ctx, superSess.ID)
	if err != nil || len(tlAfterPick.Missions) != 1 {
		t.Fatalf("BuildSuperMissionTimeline after pick: err=%v len=%d", err, len(tlAfterPick.Missions))
	}
	m := tlAfterPick.Missions[0]
	if !strings.Contains(m.Conclusion, "两份沟通文案已拟好") {
		t.Fatalf("expected post-decision direct reply to surface as mission conclusion, got %q", m.Conclusion)
	}
	hasReplyStep := false
	for _, stp := range m.Steps {
		if stp.Kind == "reply" && strings.Contains(stp.Detail, "两份沟通文案已拟好") {
			hasReplyStep = true
			break
		}
	}
	if !hasReplyStep {
		t.Fatalf("expected chronological 'reply' step with direct execution output, got steps=%+v", m.Steps)
	}
}
