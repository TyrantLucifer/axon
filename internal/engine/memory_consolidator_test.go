package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/onecontext"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/surface"
	"github.com/TyrantLucifer/axon/internal/worker/mock"
)

func TestDreamIncrementalCursorsAndMergeRewrite(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	vault, err := onecontext.NewVault(filepath.Join(tmp, "vault"), "default", st)
	if err != nil {
		t.Fatal(err)
	}

	// Pre-seed two overlapping notes (one corp, one general) + one pinned note.
	_, _ = vault.UpsertWithMeta(ctx, "service-debug", "老版本：OOM 导致 shuffle 失败。", onecontext.NoteMeta{
		Scope: onecontext.ScopeCorp,
		Kind:  onecontext.KindPitfall,
	})
	_, _ = vault.UpsertWithMeta(ctx, "service-debug-extra", "补充：先看阶段再查重试次数。", onecontext.NoteMeta{
		Scope: onecontext.ScopeGeneral,
		Kind:  onecontext.KindNote,
	})
	_, _ = vault.UpsertWithMeta(ctx, "pinned-constitution", "不可覆盖的核心红线规则。", onecontext.NoteMeta{
		Scope:  onecontext.ScopeGeneral,
		Kind:   onecontext.KindRule,
		Pinned: true,
	})

	mgr := NewManager(Options{
		DataDir: tmp,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
		Vault:   vault,
		Utility: core.UtilityConfig{Engine: "pi", Thinking: "off"},
		Dream:   core.DreamConfig{Enabled: true, Hour: 3, Minute: 30, LookbackHrs: 24},
	})
	mgr.RegisterWorker(mock.New())

	llmCalls := 0
	var lastPrompt string
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, _, userPrompt string) (string, error) {
		llmCalls++
		lastPrompt = userPrompt
		return `{
			"summary": "合并 OrderService 排障要点，并尝试触碰受保护规则（应被安全拦截）",
			"highlights": ["合并 OrderService 重复笔记"],
			"memory_ops": [
				{
					"op": "merge_rewrite",
					"topic": "service-debug",
					"source_topics": ["service-debug-extra"],
					"scope": "general",
					"kind": "pitfall",
					"reason": "合并重复排障笔记",
					"content": "## OrderService 排障规范\n- 按阶段定位失败，区分 OOM shuffle 与 JWT 过期。"
				},
				{
					"op": "archive",
					"topic": "pinned-constitution",
					"reason": "测试拦截 pinned"
				}
			],
			"skill_proposals": []
		}`, nil
	}

	sess, err := mgr.CreateSession(ctx, "OrderService 排查", "", "mock")
	if err != nil {
		t.Fatal(err)
	}
	slot, _ := mgr.getOrCreateSlot(sess.ID)
	_, _ = slot.log.Append(core.CanonicalEvent{
		SessionID: sess.ID, Type: core.EventUserMessage,
		Payload: json.RawMessage(`{"text":"OrderService shuffle 失败怎么排查？"}`),
	})
	_, _ = slot.log.Append(core.CanonicalEvent{
		SessionID: sess.ID, Type: core.EventWorkerDelta,
		Payload: json.RawMessage(`{"delta":"根因是 executor OOM 导致 shuffle 索引丢失，建议先按阶段定位。"}`),
	})

	// Run 1: processes turn 1, queues merge_rewrite against existing topic as a MemoryProposal (never
	// silently overwrites curated knowledge), enforces corp scope escalation, and protects pinned.
	run1, err := mgr.RunDream(ctx, "manual", 24)
	if err != nil {
		t.Fatalf("RunDream #1 failed: %v", err)
	}
	if run1.Status != "completed" || run1.ProposalsCreated != 1 || run1.MemoriesDropped != 1 {
		t.Fatalf("unexpected run1 metrics: %+v", run1)
	}
	if !strings.Contains(lastPrompt, "最终结论") || !strings.Contains(lastPrompt, "相关已有记忆正文") {
		t.Fatalf("expected incremental prompt to include assistant conclusion and related full bodies:\n%s", lastPrompt)
	}
	props, err := mgr.ListMemoryProposals(ctx, "pending", 10)
	if err != nil || len(props) != 1 || props[0].TargetTopic != "service-debug" {
		t.Fatalf("expected 1 pending memory proposal for service-debug, got %+v err=%v", props, err)
	}
	if props[0].Scope != onecontext.ScopeCorp {
		t.Fatalf("expected proposal scope escalation to corp, got %q", props[0].Scope)
	}
	// Approve proposal -> applies merge_rewrite and archives source topic.
	if _, err := mgr.AcceptMemoryProposal(ctx, props[0].ID, ""); err != nil {
		t.Fatalf("AcceptMemoryProposal failed: %v", err)
	}

	// Verify corp scope escalation (corp + general MUST remain corp, never downgraded to general).
	merged, ok, err := vault.Get(ctx, "service-debug")
	if err != nil || !ok {
		t.Fatalf("expected merged service-debug note, ok=%v err=%v", ok, err)
	}
	if merged.Meta.Scope != onecontext.ScopeCorp {
		t.Fatalf("expected scope escalation to keep corp, got %q", merged.Meta.Scope)
	}
	if _, extraStillActive, _ := vault.Get(ctx, "service-debug-extra"); extraStillActive {
		t.Fatalf("expected source topic service-debug-extra archived after merge")
	}
	if _, pinnedStillActive, _ := vault.Get(ctx, "pinned-constitution"); !pinnedStillActive {
		t.Fatalf("expected pinned note protected from automated archive")
	}

	// Run 2 immediately with no new session events: MUST skip via incremental cursor without calling LLM!
	run2, err := mgr.RunDream(ctx, "manual", 24)
	if err != nil {
		t.Fatalf("RunDream #2 failed: %v", err)
	}
	if run2.Status != "skipped" || llmCalls != 1 {
		t.Fatalf("expected RunDream #2 skipped with 0 extra LLM calls, got status=%s llmCalls=%d", run2.Status, llmCalls)
	}

	// Append Turn 2: Run 3 must process ONLY the new delta turn!
	_, _ = slot.log.Append(core.CanonicalEvent{
		SessionID: sess.ID, Type: core.EventUserMessage,
		Payload: json.RawMessage(`{"text":"以后输出先给一句话人话结论"}`),
	})
	run3, err := mgr.RunDream(ctx, "manual", 24)
	if err != nil {
		t.Fatalf("RunDream #3 failed: %v", err)
	}
	if run3.Status != "completed" || llmCalls != 2 {
		t.Fatalf("expected RunDream #3 to process new delta turn, got status=%s llmCalls=%d", run3.Status, llmCalls)
	}
	if strings.Contains(lastPrompt, "shuffle 失败怎么排查") || !strings.Contains(lastPrompt, "先给一句话人话结论") {
		t.Fatalf("expected delta-only prompt for turn 2, got:\n%s", lastPrompt)
	}
}

func TestConsolidateMemoryAndJITContextInjection(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	vault, err := onecontext.NewVault(filepath.Join(tmp, "vault"), "default", st)
	if err != nil {
		t.Fatal(err)
	}

	_, _ = vault.UpsertWithMeta(ctx, "rsi-fix-a-v1-0-1", "v1.0.1 修复 A：避免竞态条件。", onecontext.NoteMeta{
		Scope: onecontext.ScopeGeneral, Kind: onecontext.KindPitfall,
	})
	_, _ = vault.UpsertWithMeta(ctx, "rsi-fix-b-v1-0-2", "v1.0.2 修复 B：升级前必须排空。", onecontext.NoteMeta{
		Scope: onecontext.ScopeCorp, Kind: onecontext.KindPitfall,
	})
	_, _ = vault.UpsertWithMeta(ctx, "project-proj_1", "# Project 1", onecontext.NoteMeta{
		Scope: onecontext.ScopeCorp, Kind: onecontext.KindProject,
	})

	mgr := NewManager(Options{
		DataDir:       tmp,
		Store:         st,
		Bus:           core.NewEventBus(),
		Router:        core.NewRouter("mock", "mock"),
		Vault:         vault,
		Utility:       core.UtilityConfig{Engine: "pi", Thinking: "off"},
		RoutingPolicy: routing.Policy{DefaultPersonalEngine: "codex"},
	})
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, _, _ string) (string, error) {
		return `{
			"summary": "合并 2 份 RSI 版本战报为 1 份 Axon 运行时避坑活文档",
			"actions": [
				{
					"op": "merge_rewrite",
					"topic": "axon-runtime-pitfalls",
					"source_topics": ["rsi-fix-a-v1-0-1", "rsi-fix-b-v1-0-2"],
					"scope": "general",
					"kind": "pitfall",
					"reason": "将版本流水账合并为长期活规范",
					"content": "## Axon 运行时避坑\n- 严防并发竞态；升级前必须先 drain 排空。"
				}
			]
		}`, nil
	}

	// Dry-run must NOT mutate vault.
	dryRes, err := mgr.ConsolidateMemory(ctx, "dry_run", true)
	if err != nil || !dryRes.DryRun || dryRes.MergedCount != 1 || dryRes.ArchivedCount != 2 {
		t.Fatalf("unexpected dry run result: %+v err=%v", dryRes, err)
	}
	if _, stillThere, _ := vault.Get(ctx, "rsi-fix-a-v1-0-1"); !stillThere {
		t.Fatalf("dry run should not archive notes")
	}

	// Real consolidation merges and archives both source notes, escalating scope to corp.
	realRes, err := mgr.ConsolidateMemory(ctx, "manual", false)
	if err != nil || realRes.Status != "completed" || realRes.MergedCount != 1 || realRes.ArchivedCount != 2 {
		t.Fatalf("unexpected consolidation result: %+v err=%v", realRes, err)
	}
	merged, ok, _ := vault.Get(ctx, "axon-runtime-pitfalls")
	if !ok || merged.Meta.Scope != onecontext.ScopeCorp {
		t.Fatalf("expected axon-runtime-pitfalls saved with escalated corp scope, ok=%v meta=%+v", ok, merged.Meta)
	}

	// Verify JIT Progressive Disclosure context injection respects both zone AND worker trust tier.
	corpCtx := mgr.buildMemoryIndexContext(ctx, core.Session{Zone: "corp"})
	if !strings.Contains(corpCtx, "axon-runtime-pitfalls") || strings.Contains(corpCtx, "project-proj_1") {
		t.Fatalf("unexpected corp JIT index context:\n%s", corpCtx)
	}
	personalCtx := mgr.buildMemoryIndexContext(ctx, core.Session{Zone: "personal"})
	if strings.Contains(personalCtx, "axon-runtime-pitfalls") {
		t.Fatalf("expected personal JIT index to hide corp memory, got:\n%s", personalCtx)
	}
	personalWorkerOnDefaultZone := mgr.buildMemoryIndexContext(ctx, core.Session{
		Zone:         "default",
		ActiveWorker: core.WorkerBinding{AdapterName: "codex"},
	})
	if strings.Contains(personalWorkerOnDefaultZone, "axon-runtime-pitfalls") {
		t.Fatalf("expected personal-tier worker on default zone to hide corp memory, got:\n%s", personalWorkerOnDefaultZone)
	}

	// Verify UpsertMemoryDetailed preserves existing corp scope & kind when only toggling pinned.
	pinTrue := true
	if err := mgr.UpsertMemoryDetailed(ctx, surface.UpsertMemoryRequest{
		Topic:   "axon-runtime-pitfalls",
		Content: "Updated body without frontmatter.",
		Pinned:  &pinTrue,
	}); err != nil {
		t.Fatalf("UpsertMemoryDetailed: %v", err)
	}
	afterPin, ok, _ := vault.Get(ctx, "axon-runtime-pitfalls")
	if !ok || afterPin.Meta.Scope != onecontext.ScopeCorp || afterPin.Meta.Kind != onecontext.KindPitfall || !afterPin.Meta.Pinned {
		t.Fatalf("expected corp scope & pitfall kind preserved on pin toggle, got %+v", afterPin.Meta)
	}

	// Verify pinned corp source still escalates scope & concurrent edit is never clobbered.
	_, _ = vault.UpsertWithMeta(ctx, "general-seed", "General note content for merge test.", onecontext.NoteMeta{
		Scope: onecontext.ScopeGeneral, Kind: onecontext.KindNote,
	})
	_, _ = vault.UpsertWithMeta(ctx, "concurrent-note", "Original body before LLM.", onecontext.NoteMeta{
		Scope: onecontext.ScopeGeneral, Kind: onecontext.KindNote,
	})
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, _, _ string) (string, error) {
		// Simulate user editing concurrent-note mid-inference!
		_, _ = vault.UpsertWithMeta(ctx, "concurrent-note", "Fresh user edit during LLM inference.", onecontext.NoteMeta{
			Scope: onecontext.ScopeGeneral, Kind: onecontext.KindNote,
		})
		return `{
			"summary": "测试 pinned corp 源作用域升级与并发编辑保护",
			"actions": [
				{
					"op": "merge_rewrite",
					"topic": "derived-summary",
					"source_topics": ["axon-runtime-pitfalls", "general-seed"],
					"scope": "general",
					"kind": "rule",
					"content": "## Derived rule combining pinned corp source and general seed."
				},
				{
					"op": "merge_rewrite",
					"topic": "concurrent-note",
					"scope": "general",
					"kind": "note",
					"content": "Stale LLM overwrite that must be dropped due to concurrent user edit."
				}
			]
		}`, nil
	}
	if _, err := mgr.ConsolidateMemory(ctx, "manual", false); err != nil {
		t.Fatalf("ConsolidateMemory #2: %v", err)
	}
	derived, ok, _ := vault.Get(ctx, "derived-summary")
	if !ok || derived.Meta.Scope != onecontext.ScopeCorp {
		t.Fatalf("expected pinned corp source to escalate derived-summary to corp, ok=%v meta=%+v", ok, derived.Meta)
	}
	liveConcurrent, ok, _ := vault.Get(ctx, "concurrent-note")
	if !ok || !strings.Contains(liveConcurrent.Body, "Fresh user edit") {
		t.Fatalf("expected concurrent user edit preserved, got %q", liveConcurrent.Body)
	}
}
