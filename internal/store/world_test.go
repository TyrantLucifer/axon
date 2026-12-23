package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func openTestWorldStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "world.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestWorldCaseEventPartialUniqueAndDedupe(t *testing.T) {
	st := openTestWorldStore(t)
	ctx := context.Background()

	c, err := st.CreateCase(ctx, core.Case{
		Zone:     core.WorldZoneCorp,
		Kind:     core.CaseKindIncident,
		Status:   core.CaseStatusInvestigating,
		Priority: "P1",
		Title:    "OrderService 1002070 告警",
		Summary:  "Worker Detect 启动失败",
		Entities: []string{"1002070", "Ray 47/1660"},
	})
	if err != nil {
		t.Fatalf("CreateCase: %v", err)
	}

	// Two synthetic alerts with empty session_id and event_seq=0 MUST NOT collide when dedupe_key differs!
	ins1, err := st.AppendCaseEvent(ctx, core.CaseEvent{
		CaseID:    c.ID,
		DedupeKey: "alert:ib_1",
		Source:    "feishu-auto-alert",
		Kind:      "alert",
		Fact:      "First P1 alert on 1002070",
	})
	if err != nil || !ins1 {
		t.Fatalf("first synthetic alert failed: ins=%v err=%v", ins1, err)
	}
	ins2, err := st.AppendCaseEvent(ctx, core.CaseEvent{
		CaseID:    c.ID,
		DedupeKey: "alert:ib_2",
		Source:    "feishu-auto-alert",
		Kind:      "alert",
		Fact:      "Second P1 alert on 1002070",
	})
	if err != nil || !ins2 {
		t.Fatalf("second synthetic alert must not collide on (session_id='', event_seq=0): ins=%v err=%v", ins2, err)
	}
	// Exact duplicate dedupe_key is idempotently ignored.
	insDup, err := st.AppendCaseEvent(ctx, core.CaseEvent{
		CaseID:    c.ID,
		DedupeKey: "alert:ib_2",
		Source:    "feishu-auto-alert",
		Kind:      "alert",
		Fact:      "Duplicate",
	})
	if err != nil || insDup {
		t.Fatalf("duplicate dedupe_key must be ignored: ins=%v err=%v", insDup, err)
	}
}

func TestWorldFTSAtomicRefreshNoStaleHits(t *testing.T) {
	st := openTestWorldStore(t)
	ctx := context.Background()

	c, err := st.CreateCase(ctx, core.Case{
		Zone:    core.WorldZoneCorp,
		Title:   "AlphaOmegaUniqueToken",
		Summary: "Initial summary",
	})
	if err != nil {
		t.Fatalf("CreateCase: %v", err)
	}

	// Update title to remove old token.
	c.Title = "BetaGammaReplacement"
	c.Summary = "Updated summary"
	if _, err := st.UpdateCase(ctx, c); err != nil {
		t.Fatalf("UpdateCase: %v", err)
	}

	// Old token must NOT match in FTS5!
	hits, err := st.SearchCasesFTS(ctx, core.CaseFilter{
		Zone:          core.WorldZoneCorp,
		Query:         "AlphaOmegaUniqueToken",
		IncludeClosed: true,
	})
	if err != nil {
		t.Fatalf("SearchCasesFTS old: %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("expected 0 stale FTS hits for removed token, got %d", len(hits))
	}

	// New token MUST match.
	newHits, err := st.SearchCasesFTS(ctx, core.CaseFilter{
		Zone:          core.WorldZoneCorp,
		Query:         "BetaGammaReplacement",
		IncludeClosed: true,
	})
	if err != nil {
		t.Fatalf("SearchCasesFTS new: %v", err)
	}
	if len(newHits) != 1 || newHits[0].ID != c.ID {
		t.Fatalf("expected 1 FTS hit for updated token, got %+v", newHits)
	}
}

func TestWorldAudienceAndZoneIsolation(t *testing.T) {
	st := openTestWorldStore(t)
	ctx := context.Background()

	privCorp, err := st.CreateCase(ctx, core.Case{
		Zone:     core.WorldZoneCorp,
		Audience: core.WorldAudiencePrivate,
		Title:    "Private Corp Secret",
		Summary:  "Internal secret",
	})
	if err != nil {
		t.Fatalf("CreateCase privCorp: %v", err)
	}
	pubChatA, err := st.CreateCase(ctx, core.Case{
		Zone:         core.WorldZoneCorp,
		Audience:     core.WorldAudiencePublicGroup,
		SourceChatID: "oc_group_A",
		Title:        "Group A Public Discussion",
		Summary:      "Public A",
	})
	if err != nil {
		t.Fatalf("CreateCase pubChatA: %v", err)
	}
	privPersonal, err := st.CreateCase(ctx, core.Case{
		Zone:     core.WorldZonePersonal,
		Audience: core.WorldAudiencePrivate,
		Title:    "Personal Note",
		Summary:  "Personal",
	})
	if err != nil {
		t.Fatalf("CreateCase privPersonal: %v", err)
	}

	// Public group filter with empty SourceChatID must fail-closed (return empty).
	empty, err := st.ListCases(ctx, core.CaseFilter{Zone: core.WorldZoneCorp, Audience: core.WorldAudiencePublicGroup})
	if err != nil || len(empty) != 0 {
		t.Fatalf("public_group without chat_id must fail-closed, got %d err=%v", len(empty), err)
	}

	// Group B cannot see Group A or Private Corp.
	chatB, err := st.ListCases(ctx, core.CaseFilter{Zone: core.WorldZoneCorp, Audience: core.WorldAudiencePublicGroup, SourceChatID: "oc_group_B"})
	if err != nil || len(chatB) != 0 {
		t.Fatalf("group B must see 0 cases, got %d err=%v", len(chatB), err)
	}

	// Cross-zone and cross-audience relations must be rejected.
	if _, err := st.UpsertCaseRelation(ctx, core.CaseRelation{CaseID: privCorp.ID, TargetCaseID: privPersonal.ID, Relation: core.CaseRelRelated}); err == nil {
		t.Fatalf("expected cross-zone relation to be rejected")
	}
	if _, err := st.UpsertCaseRelation(ctx, core.CaseRelation{CaseID: privCorp.ID, TargetCaseID: pubChatA.ID, Relation: core.CaseRelRelated}); err == nil {
		t.Fatalf("expected cross-audience relation to be rejected")
	}
}

func TestDecisionCardConditionalUpdateAndSuperRolloverTx(t *testing.T) {
	st := openTestWorldStore(t)
	ctx := context.Background()

	now := time.Now().UTC()
	sess := core.Session{
		ID:      "sess_super_corp",
		Title:   "中枢主脑 · Axon Core",
		Zone:    "corp",
		IsSuper: true,
		Status:  core.SessionIdle,
		ActiveWorker: core.WorkerBinding{
			AdapterName:     "gemini",
			NativeSessionID: "native_gen1",
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := st.CreateSession(ctx, sess); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := st.FindSuperSessionByZone(ctx, core.WorldZonePersonal); !errors.Is(err, ErrNotFound) {
		t.Fatalf("personal zone must NOT return corp super session, got err=%v", err)
	}
	if got, err := st.FindSuperSessionByZone(ctx, core.WorldZoneCorp); err != nil || got.ID != sess.ID {
		t.Fatalf("corp zone lookup failed: got=%+v err=%v", got, err)
	}

	card := core.DecisionCard{
		ID:        "dec_race_1",
		SessionID: sess.ID,
		Title:     "归档测试",
		Summary:   "测试原子更新",
		State:     core.DecisionStatePending,
		CreatedAt: now,
	}
	if err := st.CreateDecisionCard(ctx, card); err != nil {
		t.Fatalf("CreateDecisionCard: %v", err)
	}
	card.State = core.DecisionStatePicked
	card.PickedOption = "确认知悉并归档"
	won1, err := st.UpdateDecisionCardIfState(ctx, card, []string{core.DecisionStatePending, core.DecisionStateReceded})
	if err != nil || !won1 {
		t.Fatalf("first conditional update must win: won=%v err=%v", won1, err)
	}
	won2, err := st.UpdateDecisionCardIfState(ctx, card, []string{core.DecisionStatePending, core.DecisionStateReceded})
	if err != nil || won2 {
		t.Fatalf("second concurrent update must lose: won=%v err=%v", won2, err)
	}

	// Atomic Soft Rollover transaction must persist snapshot AND clear native_session_id together.
	snap, err := st.CommitSuperRolloverTx(ctx, core.SuperRolloverSnapshot{
		SessionID:           sess.ID,
		Zone:                core.WorldZoneCorp,
		Generation:          1,
		Trigger:             "auto",
		ContextPercent:      76.5,
		PrevNativeSessionID: "native_gen1",
		WorldSnapshot:       "[World View]",
	})
	if err != nil || snap.Generation != 1 {
		t.Fatalf("CommitSuperRolloverTx gen1: snap=%+v err=%v", snap, err)
	}
	reloaded, err := st.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if reloaded.ActiveWorker.NativeSessionID != "" {
		t.Fatalf("expected native_session_id cleared atomically, got %q", reloaded.ActiveWorker.NativeSessionID)
	}
	// Duplicate generation must return ErrVersionConflict.
	if _, err := st.CommitSuperRolloverTx(ctx, core.SuperRolloverSnapshot{
		SessionID:  sess.ID,
		Zone:       core.WorldZoneCorp,
		Generation: 1,
	}); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("expected ErrVersionConflict for stale generation, got %v", err)
	}
}

func TestBackfillWorldModelIdempotent(t *testing.T) {
	st := openTestWorldStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	// Seed legacy session, inbox alert, old pending decision card, and empty-batch delegation.
	if err := st.CreateSession(ctx, core.Session{
		ID:            "sess_rsi_1",
		Title:         "并行RSI自动升级Bug修复",
		Zone:          "default",
		Status:        core.SessionIdle,
		AgentPresetID: "rsi",
		CreatedAt:     now.Add(-2 * time.Hour),
		UpdatedAt:     now.Add(-1 * time.Hour),
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := st.UpsertInboxItem(ctx, core.InboxItem{
		ID:        "ib_p1_1",
		SignalID:  "feishu:msg_1",
		Zone:      "default",
		Level:     core.TriageP1,
		Title:     "OrderService 流水线清洗失败",
		Summary:   "任务 1002070 挂了",
		CreatedAt: now.Add(-30 * time.Minute),
	}); err != nil {
		t.Fatalf("RecordInboxItem: %v", err)
	}
	// Pending decision card older than 14 days must still be backfilled!
	if err := st.CreateDecisionCard(ctx, core.DecisionCard{
		ID:        "dec_old_pending",
		SessionID: "sess_super_legacy",
		Title:     "历史待决拍板",
		Summary:   "需要用户确认",
		State:     core.DecisionStatePending,
		CreatedAt: now.Add(-20 * 24 * time.Hour),
	}); err != nil {
		t.Fatalf("CreateDecisionCard: %v", err)
	}
	if err := st.CreateDelegation(ctx, core.DelegationTask{
		ID:              "dlg_no_batch",
		ParentSessionID: "sess_super_legacy",
		ChildSessionID:  "sess_child_1",
		PresetID:        "incident-triage",
		PresetName:      "排障员",
		Task:            "排查单据 1002070",
		Status:          "completed",
		ResultSummary:   "已定位 Worker 超时",
		CreatedAt:       now.Add(-1 * time.Hour),
	}); err != nil {
		t.Fatalf("CreateDelegation: %v", err)
	}

	n1, err := st.BackfillWorldModel(ctx)
	if err != nil {
		t.Fatalf("BackfillWorldModel first: %v", err)
	}
	if n1 < 4 {
		t.Fatalf("expected at least 4 backfilled cases (session + inbox + pending decision + delegation), got %d", n1)
	}

	// Second call must be idempotent (0 new cases).
	n2, err := st.BackfillWorldModel(ctx)
	if err != nil || n2 != 0 {
		t.Fatalf("second BackfillWorldModel must be idempotent: n=%d err=%v", n2, err)
	}

	cases, err := st.ListCases(ctx, core.CaseFilter{Zone: core.WorldZoneCorp, IncludeClosed: true, Limit: 20})
	if err != nil || len(cases) < 4 {
		t.Fatalf("expected >=4 cases after backfill, got %d err=%v", len(cases), err)
	}
}
