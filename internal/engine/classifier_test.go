package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/worker/mock"
)

func TestClassifySessionByRules(t *testing.T) {
	now := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)

	tests := []struct {
		name              string
		sess              core.Session
		msgCount          int
		firstMsg          string
		includeHeuristics bool
		wantCat           core.SessionCategory
		wantConfident     bool
	}{
		{
			name:              "super session is never classified",
			sess:              core.Session{ID: "s0", IsSuper: true, Title: "中枢主脑", UpdatedAt: now.Add(-time.Hour)},
			msgCount:          0,
			includeHeuristics: true,
			wantCat:           "",
			wantConfident:     false,
		},
		{
			name:              "delegated child session",
			sess:              core.Session{ID: "s1", ParentSessionID: "parent_1", Title: "排查子任务", UpdatedAt: now},
			msgCount:          2,
			includeHeuristics: false,
			wantCat:           core.SessionCategoryDelegation,
			wantConfident:     true,
		},
		{
			name:              "audit caller agent report",
			sess:              core.Session{ID: "s2", Title: "Audit completed and findings reported to the caller agent.", ExternalKey: "gemini:1", UpdatedAt: now},
			msgCount:          1,
			includeHeuristics: false,
			wantCat:           core.SessionCategoryDelegation,
			wantConfident:     true,
		},
		{
			name:              "brand new interactive empty session is NOT noise",
			sess:              core.Session{ID: "s3", Title: "新对话", UpdatedAt: now.Add(-1 * time.Minute)},
			msgCount:          0,
			includeHeuristics: true,
			wantCat:           "",
			wantConfident:     false,
		},
		{
			name:              "empty external session is noise",
			sess:              core.Session{ID: "s4", Title: "codex 会话 rollout-2025", ExternalKey: "codex:1", UpdatedAt: now},
			msgCount:          0,
			includeHeuristics: false,
			wantCat:           core.SessionCategoryNoise,
			wantConfident:     true,
		},
		{
			name:              "unindexed external session (msgCount=-1) is NOT misclassified as noise",
			sess:              core.Session{ID: "s4b", Title: "优化 MySQL 索引查询性能", ExternalKey: "codex:501", RepoPath: "/home/u/projects/axon", UpdatedAt: now.Add(-48 * time.Hour)},
			msgCount:          -1,
			includeHeuristics: true,
			wantCat:           core.SessionCategoryCoding,
			wantConfident:     false,
		},
		{
			name:              "session with summary is NOT empty noise even if msgCount==0",
			sess:              core.Session{ID: "s4c", Title: "排查线上接口超时", Summary: "定位慢查询导致超时", ExternalKey: "codex:502", UpdatedAt: now.Add(-48 * time.Hour)},
			msgCount:          0,
			includeHeuristics: true,
			wantCat:           core.SessionCategoryDebug,
			wantConfident:     false,
		},
		{
			name:              "trivial model probe is noise",
			sess:              core.Session{ID: "s5", Title: "你是什么模型？", ExternalKey: "pi:1", UpdatedAt: now},
			msgCount:          2,
			includeHeuristics: false,
			wantCat:           core.SessionCategoryNoise,
			wantConfident:     true,
		},
		{
			name:              "debug content heuristic",
			sess:              core.Session{ID: "s6", Title: "排查 acme-service 作业 crash 报错", RepoPath: "/home/u/projects/acme-service", UpdatedAt: now},
			msgCount:          6,
			includeHeuristics: true,
			wantCat:           core.SessionCategoryDebug,
			wantConfident:     false,
		},
		{
			name:              "ops content heuristic",
			sess:              core.Session{ID: "s7", Title: "提交 clean_5 回捞清洗任务到 HDFS", UpdatedAt: now},
			msgCount:          4,
			includeHeuristics: true,
			wantCat:           core.SessionCategoryOps,
			wantConfident:     false,
		},
		{
			name:              "coding content heuristic",
			sess:              core.Session{ID: "s8", Title: "重构 UI 下拉菜单组件和样式", RepoPath: "/home/u/projects/axon", UpdatedAt: now},
			msgCount:          8,
			includeHeuristics: true,
			wantCat:           core.SessionCategoryCoding,
			wantConfident:     false,
		},
		{
			name:              "research content heuristic",
			sess:              core.Session{ID: "s9", Title: "对项目做一个详细的了解，并评价下架构设计", RepoPath: "/home/u/projects/werewolf-arena-v2", UpdatedAt: now},
			msgCount:          2,
			includeHeuristics: true,
			wantCat:           core.SessionCategoryResearch,
			wantConfident:     false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cat, _, conf := ClassifySessionByRules(tc.sess, tc.msgCount, tc.firstMsg, now, tc.includeHeuristics)
			if cat != tc.wantCat || conf != tc.wantConfident {
				t.Fatalf("got (cat=%q, confident=%v), want (cat=%q, confident=%v)", cat, conf, tc.wantCat, tc.wantConfident)
			}
		})
	}
}

func TestPatchSessionAndBatchManage(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: tmp,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr.RegisterWorker(mock.New())

	s1, err := mgr.CreateSession(ctx, "你是谁", "", "mock")
	if err != nil {
		t.Fatal(err)
	}
	s2, err := mgr.CreateSession(ctx, "修复 UI 下拉框", "", "mock")
	if err != nil {
		t.Fatal(err)
	}
	superSess, err := mgr.GetOrCreateSuperSession(ctx)
	if err != nil {
		t.Fatal(err)
	}

	origUpdated := s1.UpdatedAt
	pin := true
	if _, err := mgr.PatchSession(ctx, superSess.ID, core.SessionPatch{Pinned: &pin}); err == nil {
		t.Fatal("super session already has a fixed position")
	}
	got, err := mgr.PatchSession(ctx, s1.ID, core.SessionPatch{Pinned: &pin})
	if err != nil || !got.Pinned || !got.UpdatedAt.Equal(origUpdated) {
		t.Fatalf("pin changed activity or did not persist: %+v, %v", got, err)
	}
	// Simulate an in-flight worker saving a pre-pin snapshot.
	if err := st.UpdateSession(ctx, s1); err != nil {
		t.Fatal(err)
	}
	list, err := mgr.ListSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range list {
		if item.ID == s1.ID {
			found = item.Pinned
			origUpdated = item.UpdatedAt // Worker activity legitimately advances updated_at.
		}
	}
	if !found {
		t.Fatal("pin missing from refreshed list after worker update")
	}

	// Patch category + archive without bumping updated_at
	catVal := "noise"
	archTrue := true
	patched, err := mgr.PatchSession(ctx, s1.ID, core.SessionPatch{
		Category: &catVal,
		Tags:     &[]string{"测试", "测试", "重复去重"},
		Archived: &archTrue,
	})
	if err != nil {
		t.Fatalf("PatchSession failed: %v", err)
	}
	if !patched.Pinned || patched.Category != core.SessionCategoryNoise || !patched.CategoryLocked || patched.Status != core.SessionArchived {
		t.Fatalf("unexpected patched session: %+v", patched)
	}
	if len(patched.Tags) != 2 {
		t.Fatalf("expected deduplicated tags, got %v", patched.Tags)
	}
	if !patched.UpdatedAt.Equal(origUpdated) {
		t.Fatalf("expected updated_at preserved (%v), got %v", origUpdated, patched.UpdatedAt)
	}

	// Super session cannot be archived
	if _, err := mgr.PatchSession(ctx, superSess.ID, core.SessionPatch{Archived: &archTrue}); err == nil {
		t.Fatalf("expected archiving super session to fail")
	}

	// Batch set_category and archive (super session must be skipped safely)
	n, _, err := mgr.BatchManageSessions(ctx, "set_category", []string{s2.ID}, "coding", "")
	if err != nil || n != 1 {
		t.Fatalf("batch set_category got n=%d err=%v", n, err)
	}
	n, _, err = mgr.BatchManageSessions(ctx, "archive", []string{s2.ID, superSess.ID}, "", "")
	if err != nil || n != 1 {
		t.Fatalf("batch archive expected 1 affected (skipping super), got n=%d err=%v", n, err)
	}

	gotS2, _ := mgr.GetSession(ctx, s2.ID)
	if gotS2.Status != core.SessionArchived || gotS2.Category != core.SessionCategoryCoding || !gotS2.CategoryLocked {
		t.Fatalf("unexpected s2 after batch: %+v", gotS2)
	}

	// Batch unarchive
	n, _, err = mgr.BatchManageSessions(ctx, "unarchive", []string{s1.ID, s2.ID}, "", "")
	if err != nil || n != 2 {
		t.Fatalf("batch unarchive expected 2, got n=%d err=%v", n, err)
	}

	pin = false
	got, err = mgr.PatchSession(ctx, s1.ID, core.SessionPatch{Pinned: &pin})
	if err != nil || got.Pinned || !got.UpdatedAt.Equal(origUpdated) || len(got.Tags) != 2 {
		t.Fatalf("unpin failed or disturbed metadata: %+v, %v", got, err)
	}

	// Batch delete (skipping super, deletedIDs must only contain actually deleted sessions)
	n, deletedIDs, err := mgr.BatchManageSessions(ctx, "delete", []string{s1.ID, superSess.ID}, "", "")
	if err != nil || n != 1 || len(deletedIDs) != 1 || deletedIDs[0] != s1.ID {
		t.Fatalf("batch delete expected 1 deleted=[%s], got n=%d deleted=%v err=%v", s1.ID, n, deletedIDs, err)
	}
	if _, err := mgr.GetSession(ctx, s1.ID); err == nil {
		t.Fatalf("expected s1 deleted")
	}
}

func TestStartBatchClassifyRulesAndAI(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: tmp,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
		Utility: core.UtilityConfig{AutoSummarize: true, Engine: "pi", Thinking: "off"},
	})
	mgr.RegisterWorker(mock.New())

	// Create 3 sessions: 1 clear noise, 1 locked manual category, 1 substantive unclassified
	noiseSess := core.Session{
		ID: "sess_noise_1", Title: "你是谁？", ExternalKey: "pi:noise1",
		Status: core.SessionIdle, Zone: "default",
		CreatedAt: time.Now().UTC().Add(-2 * time.Hour),
		UpdatedAt: time.Now().UTC().Add(-2 * time.Hour),
	}
	lockedSess := core.Session{
		ID: "sess_locked_1", Title: "自定义分类会话", Category: core.SessionCategoryOps, CategoryLocked: true,
		Status: core.SessionIdle, Zone: "default",
		CreatedAt: time.Now().UTC().Add(-time.Hour),
		UpdatedAt: time.Now().UTC().Add(-time.Hour),
	}
	substantiveSess := core.Session{
		ID: "sess_ai_1", Title: "优化前端组件交互体验", RepoPath: "/home/u/projects/axon",
		Status: core.SessionIdle, Zone: "default",
		CreatedAt: time.Now().UTC().Add(-30 * time.Minute),
		UpdatedAt: time.Now().UTC().Add(-30 * time.Minute),
	}
	for _, s := range []core.Session{noiseSess, lockedSess, substantiveSess} {
		if err := st.CreateSession(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	// Seed timeline messages so substantiveSess has >2 messages
	now := time.Now().UTC()
	_ = st.ReplaceSessionTimeline(ctx, substantiveSess.ID, []store.TimelineMessage{
		{Seq: 1, Role: "user", Worker: "pi", Surface: "web", Content: "请重构 UI 下拉框样式并增加历史会话分类", CreatedAt: now},
		{Seq: 2, Role: "assistant", Worker: "pi", Surface: "web", Content: "已完成重构方案", CreatedAt: now},
		{Seq: 3, Role: "user", Worker: "pi", Surface: "web", Content: "开始实现吧", CreatedAt: now},
	})
	_ = st.ReplaceSessionTimeline(ctx, noiseSess.ID, []store.TimelineMessage{
		{Seq: 1, Role: "user", Worker: "pi", Surface: "web", Content: "你是谁？", CreatedAt: now},
	})

	var aiCalls int32
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, _, userPrompt string) (string, error) {
		atomic.AddInt32(&aiCalls, 1)
		if strings.Contains(userPrompt, noiseSess.ID) {
			t.Errorf("confident noise session should bypass LLM, got prompt: %s", userPrompt)
		}
		if strings.Contains(userPrompt, lockedSess.ID) {
			t.Errorf("locked session should not be sent when force=false")
		}
		return `[{"id":"sess_ai_1","category":"coding","tags":["Axon","UI"]}]`, nil
	}

	stAI, err := mgr.StartBatchClassify(ctx, "ai", true, 0)
	if err != nil {
		t.Fatalf("StartBatchClassify(ai) failed: %v", err)
	}
	if !stAI.Running || stAI.Total != 2 {
		t.Fatalf("expected running with 2 candidates (locked session MUST stay protected even with force=true), got %+v", stAI)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cur := mgr.GetBatchClassifyStatus()
		if !cur.Running {
			if cur.RuleClassified != 1 || cur.AIClassified != 1 || cur.NoiseDetected != 1 || cur.Failed != 0 {
				t.Fatalf("unexpected final classify status: %+v", cur)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if mgr.GetBatchClassifyStatus().Running {
		t.Fatalf("batch AI classify did not finish in time")
	}
	if atomic.LoadInt32(&aiCalls) != 1 {
		t.Fatalf("expected exactly 1 batched LLM call, got %d", aiCalls)
	}

	gotNoise, _ := st.GetSession(ctx, noiseSess.ID)
	gotLocked, _ := st.GetSession(ctx, lockedSess.ID)
	gotAI, _ := st.GetSession(ctx, substantiveSess.ID)
	if gotNoise.Category != core.SessionCategoryNoise {
		t.Fatalf("expected noise category, got %+v", gotNoise)
	}
	if gotLocked.Category != core.SessionCategoryOps {
		t.Fatalf("expected locked category preserved, got %+v", gotLocked)
	}
	if gotAI.Category != core.SessionCategoryCoding || len(gotAI.Tags) != 2 || gotAI.Tags[0] != "Axon" {
		t.Fatalf("expected AI coding category + tags, got %+v", gotAI)
	}

	// Verify SummarizeSession also extracts category & tags without clobbering CategoryLocked
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, _, _ string) (string, error) {
		return `{"title":"排查数据库连接超时","summary":"定位连接池耗尽问题","category":"debug","tags":["MySQL","排障"]}`, nil
	}
	slot, _ := mgr.getOrCreateSlot(lockedSess.ID)
	_, _ = slot.log.Append(core.CanonicalEvent{
		SessionID: lockedSess.ID, Type: core.EventUserMessage,
		Payload: json.RawMessage(`{"text":"排查数据库超时"}`),
	})
	sumUpdated, err := mgr.SummarizeSession(ctx, lockedSess.ID, false)
	if err != nil {
		t.Fatalf("SummarizeSession failed: %v", err)
	}
	if sumUpdated.Category != core.SessionCategoryOps {
		t.Fatalf("expected CategoryLocked to prevent overwrite during summarize, got %q", sumUpdated.Category)
	}
}
