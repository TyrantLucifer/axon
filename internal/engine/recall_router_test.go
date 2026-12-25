package engine

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/onecontext"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/worker/mock"
)

func TestUnifiedRecallAutoProjectBindAliasAndL2Judge(t *testing.T) {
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
	if _, err := vault.UpsertWithMeta(ctx, "modelcard-lineage", "## 排查路径\nModelCard 名称查 lineage-next 必 0 命中，须先走 Registry 卡片接口反查 RL 到 SFT。\n\n## 常见断链\n实测召回约 4/9。", onecontext.NoteMeta{
		Scope:     onecontext.ScopeCorp,
		Kind:      onecontext.KindWorkflow,
		Aliases:   []string{"ModelCard", "血缘反查", "lineage-next"},
		Injection: "on_match",
		Audience:  "private",
	}); err != nil {
		t.Fatalf("upsert workflow note: %v", err)
	}
	if _, err := vault.UpsertWithMeta(ctx, "always-redline", "严禁后台向飞书群外发消息", onecontext.NoteMeta{
		Scope:     onecontext.ScopeCorp,
		Kind:      onecontext.KindRule,
		Injection: "always",
		Audience:  "private",
	}); err != nil {
		t.Fatalf("upsert always note: %v", err)
	}

	repoDir := filepath.Join(dir, "order-service")
	proj := core.Project{
		ID:           "proj_orders",
		Name:         "主站平台",
		Zone:         core.WorldZoneCorp,
		Description:  "核心合规清洗、预览与数据集检索平台",
		RepoPath:     repoDir,
		WorktreeMode: "direct",
		Mounts:       []core.WorkspaceMount{{Name: "后端", Path: repoDir}},
		UpdatedAt:    time.Now().UTC(),
	}
	if err := st.CreateProject(ctx, proj); err != nil {
		t.Fatalf("create project: %v", err)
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
				"mock": {Name: "mock", TrustTier: routing.TrustTierCorp, Enabled: true},
			},
		},
	})
	mgr.RegisterWorker(mock.New())
	defer mgr.Close()

	if memCnt, projCnt, err := mgr.SyncKnowledgeIndex(ctx); err != nil || memCnt < 2 || projCnt != 1 {
		t.Fatalf("SyncKnowledgeIndex unexpected: mem=%d proj=%d err=%v", memCnt, projCnt, err)
	}

	// 1. Tier 1 standing map must include always-on rule + global project map within budget.
	sess, err := mgr.CreateSession(ctx, "新对话", "", "mock")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	tier1 := mgr.buildTier1AlwaysAndProjectMap(ctx, sess, false)
	if !strings.Contains(tier1, "严禁后台向飞书群外发消息") || !strings.Contains(tier1, "主站平台") {
		t.Fatalf("expected Tier 1 map to contain always rule and global project map, got:\n%s", tier1)
	}

	// 2. L0 exact alias + project match auto-binds ProjectID and mounts repo directory!
	rr := mgr.RunUnifiedRecall(ctx, &sess, "帮我看下主站平台的 ModelCard 血缘反查流程", true, false, map[string]bool{})
	if rr.TierUsed != "L0" || !rr.AutoBindProject || sess.ProjectID != "proj_orders" || sess.RepoPath != repoDir {
		t.Fatalf("expected L0 auto project bind to proj_orders (%s), got tier=%s auto=%v pid=%s repo=%s",
			repoDir, rr.TierUsed, rr.AutoBindProject, sess.ProjectID, sess.RepoPath)
	}
	if !strings.Contains(rr.InjectedText, "Registry 卡片接口") {
		t.Fatalf("expected matched section slice injected, got:\n%s", rr.InjectedText)
	}
	if utf8.RuneCountInString(rr.InjectedText) > tier2TotalMaxRunes+100 {
		t.Fatalf("Tier 2 injection exceeded budget: %d runes", utf8.RuneCountInString(rr.InjectedText))
	}

	// 3. L2 Judge fires when literal query has zero keyword overlap (e.g. "怎么反查模型训练数据来源？").
	mgr.recallJudgeRunner = func(_ context.Context, _ string) (string, error) {
		return `{"project_id":"proj_orders","project_confidence":"high","topics":["modelcard-lineage"]}`, nil
	}
	sess2, _ := mgr.CreateSession(ctx, "新对话2", "", "mock")
	rr2 := mgr.RunUnifiedRecall(ctx, &sess2, "怎么反查模型训练数据来源？", true, false, map[string]bool{})
	if rr2.TierUsed != "L2" || !rr2.AutoBindProject || !strings.Contains(rr2.InjectedText, "modelcard-lineage") {
		t.Fatalf("expected L2 judge recall hit, got %+v", rr2)
	}

	// 4. Public group fails closed: private notes and projects must NEVER leak.
	sessPub, _ := mgr.CreateSession(ctx, "[群·同事群]", "", "mock")
	rrPub := mgr.RunUnifiedRecall(ctx, &sessPub, "帮我看下主站平台的 ModelCard 血缘反查流程", true, true, map[string]bool{})
	if rrPub.InjectedText != "" || rrPub.AutoBindProject {
		t.Fatalf("expected zero private leakage in public group, got %+v", rrPub)
	}
}

func TestSuperQueueAlertCoalescingAndDeltaPulse(t *testing.T) {
	now := time.Now().UTC()
	slot := &runtimeSlot{
		queue: []queuedPromptEntry{
			{ID: "1", Surface: "feishu-auto-alert", Text: "告警A：任务 1003137 失败", CreatedAt: now},
			{ID: "2", Surface: "feishu-auto-alert", Text: "告警B：任务 1003138 失败", CreatedAt: now.Add(time.Second)},
			{ID: "3", Surface: "web", Text: "普通用户消息", CreatedAt: now.Add(2 * time.Second)},
		},
	}
	first, ok := popNextQueuedPromptLocked(slot)
	if !ok {
		t.Fatalf("expected coalesced alert prompt")
	}
	if !strings.Contains(first.Text, "1003137") || !strings.Contains(first.Text, "1003138") || !strings.Contains(first.Text, "2 批") {
		t.Fatalf("expected consecutive queued alerts merged, got: %s", first.Text)
	}
	if len(slot.queue) != 1 || slot.queue[0].Surface != "web" {
		t.Fatalf("expected non-alert web prompt left intact in queue, got: %+v", slot.queue)
	}
}
