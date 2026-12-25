package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/onecontext"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/worker/mock"
)

func TestExtractTurnOutcomePreservesDecisionCardsAndStripsRedlineBoilerplate(t *testing.T) {
	sess := core.Session{
		ID:        "sess_test_outcome",
		Title:     "OrderPipeline 1003137 告警排查",
		Zone:      core.WorldZoneCorp,
		ProjectID: "proj_orders",
	}

	userPayload, _ := json.Marshal(map[string]any{
		"text": "[来自主会话「中枢主脑」(sess_super) 的后台委派子任务]\n请独立、高效地完成以下子任务并直接给出结构化结论：\n\n【绝对红线：严禁向任何飞书群或个人发送消息，严禁执行写操作】\n\n排查 OrderPipeline 任务 1003137 与 Group 42 失败根因，同步检查 MR !88",
	})
	cardPayload, _ := json.Marshal(core.DecisionCard{
		ID:      "dec_test_1",
		Title:   "1003137 责任定界",
		Summary: "任务 1003137 出站仅 957B，定界为上游模板展开超 knobs_json 列限，主站不回滚。",
	})
	deltaPayload, _ := json.Marshal(map[string]any{
		"delta": "排查完成，详见决策卡。",
	})

	events := []core.CanonicalEvent{
		{Seq: 10, Type: core.EventUserMessage, SourceSurface: "delegation", Payload: userPayload, Timestamp: time.Now().UTC()},
		{Seq: 11, Type: core.EventDecisionCard, Payload: cardPayload, Timestamp: time.Now().UTC()},
		{Seq: 12, Type: core.EventWorkerDelta, Payload: deltaPayload, Timestamp: time.Now().UTC()},
	}

	out := ExtractTurnOutcome(sess, events, 10, 12, "req_1", "delegation", "completed")
	if out.Empty {
		t.Fatalf("expected substantive TurnOutcome, got empty=true")
	}
	if strings.Contains(out.UserIntent, "绝对红线") || strings.Contains(out.UserIntent, "来自主会话") {
		t.Fatalf("expected boilerplate stripped from UserIntent, got %q", out.UserIntent)
	}
	if !strings.Contains(out.Deliverable, "上游模板展开超 knobs_json 列限") {
		t.Fatalf("expected DecisionCard summary preserved in Deliverable, got %q", out.Deliverable)
	}
	if strings.Contains(out.Deliverable, "详见决策卡") {
		t.Fatalf("expected card-pointer-only filler excluded when card summary present, got %q", out.Deliverable)
	}
	joinedEnt := strings.Join(out.Entities, " ")
	for _, want := range []string{"1003137", "Group 42", "MR!88"} {
		if !strings.Contains(joinedEnt, want) {
			t.Fatalf("expected entity %q in %v", want, out.Entities)
		}
	}
}

func TestExtractTurnOutcomeKeepsCrispShortConclusionAndMarksChitchatEmpty(t *testing.T) {
	sess := core.Session{ID: "sess_short", Zone: core.WorldZoneCorp}

	u1, _ := json.Marshal(map[string]any{"text": "检查任务 1009999 状态"})
	d1, _ := json.Marshal(map[string]any{"delta": "已恢复，无需重跑"})
	out := ExtractTurnOutcome(sess, []core.CanonicalEvent{
		{Seq: 1, Type: core.EventUserMessage, Payload: u1},
		{Seq: 2, Type: core.EventWorkerDelta, Payload: d1},
	}, 1, 2, "", "user", "completed")
	if out.Deliverable != "已恢复，无需重跑" {
		t.Fatalf("expected crisp short conclusion preserved, got %q", out.Deliverable)
	}

	u2, _ := json.Marshal(map[string]any{"text": "你好"})
	d2, _ := json.Marshal(map[string]any{"delta": "你好，有什么可以帮你？"})
	emptyOut := ExtractTurnOutcome(sess, []core.CanonicalEvent{
		{Seq: 3, Type: core.EventUserMessage, Payload: u2},
		{Seq: 4, Type: core.EventWorkerDelta, Payload: d2},
	}, 3, 4, "", "user", "completed")
	if !emptyOut.Empty {
		t.Fatalf("expected trivial greeting to be marked Empty=true")
	}
}

func TestWorkerGrantTouchAndGenerationEnforcement(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	gm := NewWorkerGrantManager(24 * time.Hour)
	gm.nowFn = func() time.Time { return now }

	g1 := gm.Issue("sess_super", "agy", "corp", "corp", nil)

	// Advance 23h and touch: TTL must slide forward by another 24h.
	now = now.Add(23 * time.Hour)
	if n := gm.TouchSession("sess_super"); n != 1 {
		t.Fatalf("expected 1 grant touched, got %d", n)
	}
	now = now.Add(10 * time.Hour) // 33h after initial issue, still valid due to touch!
	if _, ok := gm.Validate(g1.TokenID); !ok {
		t.Fatalf("expected touched grant to remain valid past original 24h TTL")
	}

	// Issuing a new generation must immediately invalidate previous generation tokens.
	g2 := gm.Issue("sess_super", "agy", "corp", "corp", nil)
	if _, ok := gm.Validate(g1.TokenID); ok {
		t.Fatalf("expected superseded generation grant g1 to be rejected")
	}
	if _, ok := gm.Validate(g2.TokenID); !ok {
		t.Fatalf("expected latest generation grant g2 to validate")
	}
}

func TestPhase1RolloverMemoryIndexWaitingUserAndSelfCmdGuards(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	vault, err := onecontext.NewVault(filepath.Join(dir, "vault"), "", st)
	if err != nil {
		t.Fatalf("new vault: %v", err)
	}
	if _, err := vault.UpsertWithMeta(ctx, "corp-secret-playbook", "# Corp Playbook\n- internal rule", onecontext.NoteMeta{
		Scope: onecontext.ScopeCorp,
		Kind:  onecontext.KindRule,
	}); err != nil {
		t.Fatalf("upsert corp note: %v", err)
	}
	if _, err := vault.UpsertWithMeta(ctx, "general-style", "# General Style\n- concise replies", onecontext.NoteMeta{
		Scope: onecontext.ScopeGeneral,
		Kind:  onecontext.KindPreference,
	}); err != nil {
		t.Fatalf("upsert general note: %v", err)
	}

	mgr := NewManager(Options{
		DataDir:     dir,
		DefaultZone: core.WorldZoneCorp,
		Store:       st,
		Bus:         core.NewEventBus(),
		Router:      core.NewRouter("mock", core.WorldZoneCorp),
		Vault:       vault,
		RoutingPolicy: routing.Policy{
			GuardrailMode: routing.GuardrailWarn,
			Engines: map[string]routing.EngineProfile{
				"mock":  {Name: "mock", TrustTier: routing.TrustTierCorp, Enabled: true},
				"codex": {Name: "codex", TrustTier: routing.TrustTierPersonal, Enabled: true},
			},
		},
	})
	mgr.RegisterWorker(mock.New())
	defer mgr.Close()

	// 1. Hot Rollover must preserve OneMemory catalog in handoffContext.
	superSess, err := mgr.GetOrCreateSuperSessionForZone(ctx, core.WorldZoneCorp)
	if err != nil {
		t.Fatalf("get super session: %v", err)
	}
	superSess.ActiveWorker.AdapterName = "mock"
	_ = st.UpdateSession(ctx, superSess)

	snap, err := mgr.PerformSuperRollover(ctx, superSess.ID, "manual")
	if err != nil {
		t.Fatalf("perform rollover: %v", err)
	}
	slot, _ := mgr.getOrCreateSlot(superSess.ID)
	slot.mu.Lock()
	handoff := slot.handoff
	slot.mu.Unlock()
	if !strings.Contains(handoff, "OneMemory 长期记忆索引") || !strings.Contains(handoff, "corp-secret-playbook") {
		t.Fatalf("expected hot rollover handoff (gen=%d) to include OneMemory index, got: %s", snap.Generation, handoff)
	}

	// 2. Self-command inbox item must NOT auto-create a P1 incident case.
	if err := mgr.RecordInboxItem(ctx, core.InboxItem{
		ID:      "selfcmd:om_12345",
		Zone:    core.WorldZoneCorp,
		Level:   core.TriageP1,
		Title:   "[群自发指令 /a · 测试群]",
		Summary: "顺手帮我查下日志",
	}); err != nil {
		t.Fatalf("record selfcmd inbox: %v", err)
	}
	pendingEvs, _ := st.ListWorldPendingEvents(ctx, 20)
	for _, pe := range pendingEvs {
		if pe.DedupeKey == "inbox:selfcmd:om_12345" {
			t.Fatalf("self-command inbox item must not enqueue P1 incident world signal")
		}
	}

	// 3. DismissDecisionCard must exit waiting_user on the linked Case.
	c, err := st.CreateCase(ctx, core.Case{
		Zone:        core.WorldZoneCorp,
		Kind:        core.CaseKindIncident,
		Status:      core.CaseStatusWaitingUser,
		Priority:    "P1",
		Title:       "测试待决事项",
		Audience:    core.WorldAudiencePrivate,
		LastEventAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("create case: %v", err)
	}
	card, err := mgr.CreateDecisionCard(ctx, core.DecisionCard{
		SessionID: superSess.ID,
		CaseID:    c.ID,
		Title:     "处置选择",
		Summary:   "方案A或B",
		Options:   []core.DecisionOption{{Key: "opt_1", Label: "方案A"}},
	})
	if err != nil {
		t.Fatalf("create decision card: %v", err)
	}
	if _, err := mgr.DismissDecisionCard(ctx, card.ID); err != nil {
		t.Fatalf("dismiss card: %v", err)
	}
	updatedCase, err := st.GetCase(ctx, c.ID)
	if err != nil {
		t.Fatalf("get updated case: %v", err)
	}
	if updatedCase.Status == core.CaseStatusWaitingUser {
		t.Fatalf("expected Case to exit waiting_user after dismissing last pending card")
	}

	// 4. CleanupLegacyZombieCases cleans orphan waiting_user and legacy selfcmd P1 incidents.
	zombie, _ := st.CreateCase(ctx, core.Case{
		Zone:        core.WorldZoneCorp,
		Kind:        core.CaseKindIncident,
		Status:      core.CaseStatusWaitingUser,
		Priority:    "P1",
		Title:       "[群自发指令 /a · 老群]",
		Fingerprint: "inbox:selfcmd:legacy",
		Audience:    core.WorldAudiencePrivate,
		LastEventAt: time.Now().UTC().Add(-10 * 24 * time.Hour),
	})
	unblocked, demoted, _, err := st.CleanupLegacyZombieCases(ctx, 5)
	if err != nil {
		t.Fatalf("cleanup zombie cases: %v", err)
	}
	if unblocked < 1 || demoted < 1 {
		t.Fatalf("expected unblocked>=1 and demoted>=1, got unblocked=%d demoted=%d", unblocked, demoted)
	}
	repaired, _ := st.GetCase(ctx, zombie.ID)
	if repaired.Kind != core.CaseKindGroupTopic || repaired.Status != core.CaseStatusArchived {
		t.Fatalf("expected repaired zombie kind=group_topic status=archived, got kind=%s status=%s", repaired.Kind, repaired.Status)
	}
}
