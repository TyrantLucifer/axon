package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

func TestTagLexicalKeyAndCanonicalSpelling(t *testing.T) {
	keys := []string{
		tagLexicalKey("code review"),
		tagLexicalKey("CodeReview"),
		tagLexicalKey("code-review"),
		tagLexicalKey("code_review"),
		tagLexicalKey("#Code Review"),
	}
	for _, k := range keys {
		if k != "codereview" {
			t.Fatalf("expected lexical key codereview, got %q", k)
		}
	}
	if tagLexicalKey("AGENTS.md") != "agents.md" {
		t.Fatalf("expected dot preserved in AGENTS.md, got %q", tagLexicalKey("AGENTS.md"))
	}

	// NormalizeSessionTags deduplicates ASCII case-insensitively while preserving first spelling.
	got := core.NormalizeSessionTags([]string{"Go", "go", "Pipeline", "pipeline", "测试"})
	want := []string{"Go", "Pipeline", "测试"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("NormalizeSessionTags got %v, want %v", got, want)
	}

	// Tie-breaker prefers mixed-case/uppercase over all-lowercase when counts are equal.
	canon := pickCanonicalSpelling([]tagVariant{
		{Tag: "pipeline", TotalCount: 5},
		{Tag: "Pipeline", TotalCount: 5},
	})
	if canon != "Pipeline" {
		t.Fatalf("expected Pipeline over pipeline on tie, got %q", canon)
	}
}

func TestResolveTagMergeMapValidationAndCycles(t *testing.T) {
	allowed := map[string]bool{
		"A": true, "B": true, "C": true,
		"X": true, "Y": true,
		"Bad": true, "CaseVar": true,
	}
	counts := map[string]int{
		"A": 1, "B": 2, "C": 10,
		"X": 2, "Y": 9,
		"Bad": 3, "CaseVar": 2, "Pipeline": 12,
	}
	lex := map[string]string{
		"pipeline": "Pipeline",
	}
	raw := map[string]string{
		"A":            "B",
		"B":            "C",
		"X":            "Y",
		"Y":            "X",        // cycle: Y has higher count (9 > 2) -> X -> Y
		"Bad":          "其他",       // stopword -> rejected
		"Hallucinated": "C",        // not in allowed -> rejected
		"CaseVar":      "pipeline", // snapped to canonical "Pipeline"
	}

	got := resolveTagMergeMap(raw, counts, allowed, lex)
	want := map[string]string{
		"A":       "C",
		"B":       "C",
		"X":       "Y",
		"CaseVar": "Pipeline",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resolveTagMergeMap got %#v, want %#v", got, want)
	}
}

func TestBatchClassifyAIConsolidatesTagsAndUndo(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: tmp,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})

	now := time.Now().UTC().Add(-time.Hour)
	seed := []core.Session{
		{
			ID: "s1", Title: "代码评审 MR #101", Category: core.SessionCategoryResearch,
			Tags: []string{"code review", "AcmeService"}, Status: core.SessionIdle, Zone: "default",
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "s2", Title: "排查 Pipeline 任务报错", Category: core.SessionCategoryDebug,
			Tags: []string{"pipeline", "代码审查"}, Status: core.SessionIdle, Zone: "default",
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "s3", Title: "优化 Pipeline 调度性能", Category: core.SessionCategoryCoding,
			Tags: []string{"Pipeline", "CodeReview"}, Status: core.SessionIdle, Zone: "default",
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "s4_locked", Title: "手工锁定评审会话", Category: core.SessionCategoryResearch, CategoryLocked: true,
			Tags: []string{"code-review"}, Status: core.SessionIdle, Zone: "default",
			CreatedAt: now, UpdatedAt: now,
		},
	}
	for _, s := range seed {
		if err := st.CreateSession(ctx, s); err != nil {
			t.Fatalf("create session %s: %v", s.ID, err)
		}
		_ = st.UpsertSummary(ctx, s.ID, s.Title, "default", s.Title+" 详情")
	}

	var sawClassifyVocab int32
	var sawConsolidateCall int32
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, sysPrompt, userPrompt string) (string, error) {
		if strings.Contains(sysPrompt, "历史会话内容分类器") {
			if strings.Contains(sysPrompt, "已有高频规范标签参考") && strings.Contains(sysPrompt, "Pipeline") {
				atomic.AddInt32(&sawClassifyVocab, 1)
			}
			// Simulate LLM emitting scattered synonyms across sessions.
			return `[
				{"id":"s1","category":"research","tags":["code review","AcmeService"]},
				{"id":"s2","category":"debug","tags":["pipeline","代码审查"]},
				{"id":"s3","category":"coding","tags":["Pipeline","MR审查"]}
			]`, nil
		}
		if strings.Contains(sysPrompt, "标签体系规范化专家") {
			atomic.AddInt32(&sawConsolidateCall, 1)
			return `{"merges":{"code-review":"代码评审","code review":"代码评审","代码审查":"代码评审","MR审查":"代码评审"}}`, nil
		}
		return "", fmt.Errorf("unexpected prompt: %s", userPrompt)
	}

	stAI, err := mgr.StartBatchClassifyWithOptions(ctx, core.BatchClassifyOptions{
		Mode:            "ai",
		Force:           true,
		ConsolidateTags: true,
	})
	if err != nil {
		t.Fatalf("StartBatchClassifyWithOptions: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for stAI.Running && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		stAI = mgr.GetBatchClassifyStatus()
	}
	if stAI.Running {
		t.Fatalf("batch classify with tag consolidation did not finish in time")
	}

	if atomic.LoadInt32(&sawClassifyVocab) == 0 {
		t.Fatalf("expected existing canonical tag vocabulary injected into batch classify system prompt")
	}
	if atomic.LoadInt32(&sawConsolidateCall) != 1 {
		t.Fatalf("expected 1 head tag consolidation LLM call, got %d", sawConsolidateCall)
	}
	if !stAI.CanUndoTagConsolidation || stAI.TagsMerged < 2 || stAI.TagSessionsUpdated != 3 {
		t.Fatalf("unexpected tag consolidation stats: %+v", stAI)
	}

	g1, _ := st.GetSession(ctx, "s1")
	g2, _ := st.GetSession(ctx, "s2")
	g3, _ := st.GetSession(ctx, "s3")
	g4, _ := st.GetSession(ctx, "s4_locked")

	if !reflect.DeepEqual(g1.Tags, []string{"代码评审", "AcmeService"}) {
		t.Fatalf("s1 tags got %v, want [代码评审 AcmeService]", g1.Tags)
	}
	if !reflect.DeepEqual(g2.Tags, []string{"Pipeline", "代码评审"}) {
		t.Fatalf("s2 tags got %v, want [Pipeline 代码评审]", g2.Tags)
	}
	if !reflect.DeepEqual(g3.Tags, []string{"Pipeline", "代码评审"}) {
		t.Fatalf("s3 tags got %v, want [Pipeline 代码评审]", g3.Tags)
	}
	if !reflect.DeepEqual(g4.Tags, []string{"code-review"}) {
		t.Fatalf("locked session tags must never be modified, got %v", g4.Tags)
	}

	// Manually edit s1 tags before undo -> undo must preserve s1 and revert only s2 and s3!
	manualTags := []string{"手工标签"}
	if _, err := mgr.PatchSession(ctx, "s1", core.SessionPatch{Tags: &manualTags}); err != nil {
		t.Fatalf("PatchSession s1: %v", err)
	}
	reverted, err := mgr.UndoLastTagConsolidation(ctx)
	if err != nil {
		t.Fatalf("UndoLastTagConsolidation: %v", err)
	}
	if reverted != 2 {
		t.Fatalf("expected 2 reverted sessions (skipping manually edited s1), got %d", reverted)
	}

	g1After, _ := st.GetSession(ctx, "s1")
	g2After, _ := st.GetSession(ctx, "s2")
	g3After, _ := st.GetSession(ctx, "s3")
	if !reflect.DeepEqual(g1After.Tags, []string{"手工标签"}) {
		t.Fatalf("manually edited s1 should stay untouched on undo, got %v", g1After.Tags)
	}
	if !reflect.DeepEqual(g2After.Tags, []string{"Pipeline", "代码审查"}) {
		t.Fatalf("s2 should revert to pre-consolidation tags, got %v", g2After.Tags)
	}
	if !reflect.DeepEqual(g3After.Tags, []string{"Pipeline", "MR审查"}) {
		t.Fatalf("s3 should revert to pre-consolidation tags, got %v", g3After.Tags)
	}
	if mgr.GetBatchClassifyStatus().CanUndoTagConsolidation {
		t.Fatalf("expected CanUndoTagConsolidation cleared after undo")
	}
}

func TestStandaloneTagConsolidationModeAndTailBatching(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: tmp,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})

	now := time.Now().UTC().Add(-time.Hour)
	// Create 125 distinct tags: 2 high-frequency head tags ("代码评审" x3, "code review" x2),
	// 122 medium/unique tags, and 1 tail synonym ("PR审查" x1) that falls into Stage 2.
	for i := 0; i < 3; i++ {
		_ = st.CreateSession(ctx, core.Session{
			ID: fmt.Sprintf("head_cr_%d", i), Title: "评审", Category: core.SessionCategoryResearch,
			Tags: []string{"代码评审"}, Status: core.SessionIdle, Zone: "default", CreatedAt: now, UpdatedAt: now,
		})
	}
	for i := 0; i < 2; i++ {
		_ = st.CreateSession(ctx, core.Session{
			ID: fmt.Sprintf("head_en_%d", i), Title: "review", Category: core.SessionCategoryResearch,
			Tags: []string{"code review"}, Status: core.SessionIdle, Zone: "default", CreatedAt: now, UpdatedAt: now,
		})
	}
	for i := 0; i < 122; i++ {
		_ = st.CreateSession(ctx, core.Session{
			ID: fmt.Sprintf("mid_%03d", i), Title: "mid", Category: core.SessionCategoryCoding,
			Tags: []string{fmt.Sprintf("Topic%03d", i)}, Status: core.SessionIdle, Zone: "default", CreatedAt: now, UpdatedAt: now,
		})
	}
	// Tail tag sorted after Topic000..Topic121 because "zzzz_pr_review" sorts lexicographically last on tie (count=1).
	_ = st.CreateSession(ctx, core.Session{
		ID: "tail_pr", Title: "PR review", Category: core.SessionCategoryResearch,
		Tags: []string{"zzzz_pr_review"}, Status: core.SessionIdle, Zone: "default", CreatedAt: now, UpdatedAt: now,
	})

	var headCalls, tailCalls int32
	var tailSawCanonical bool
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, sysPrompt, userPrompt string) (string, error) {
		if strings.Contains(sysPrompt, "标签体系规范化专家") {
			atomic.AddInt32(&headCalls, 1)
			return `{"merges":{"code review":"代码评审"}}`, nil
		}
		if strings.Contains(sysPrompt, "长尾标签归类专家") {
			atomic.AddInt32(&tailCalls, 1)
			if strings.Contains(userPrompt, "代码评审") && strings.Contains(userPrompt, "zzzz_pr_review") {
				tailSawCanonical = true
			}
			return `{"merges":{"zzzz_pr_review":"代码评审"}}`, nil
		}
		return `{"merges":{}}`, nil
	}

	stTags, err := mgr.StartBatchClassifyWithOptions(ctx, core.BatchClassifyOptions{
		Mode: "tags",
	})
	if err != nil {
		t.Fatalf("StartBatchClassifyWithOptions(tags): %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for stTags.Running && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		stTags = mgr.GetBatchClassifyStatus()
	}
	if stTags.Running {
		t.Fatalf("standalone tags consolidation did not finish in time")
	}

	if atomic.LoadInt32(&headCalls) != 1 || atomic.LoadInt32(&tailCalls) != 1 {
		t.Fatalf("expected 1 head call + 1 tail call, got head=%d tail=%d", headCalls, tailCalls)
	}
	if !tailSawCanonical {
		t.Fatalf("expected Stage 2 tail batch to receive consolidated canonical_tags including 代码评审")
	}
	if stTags.TagsMerged != 2 || stTags.TagSessionsUpdated != 3 || stTags.UniqueTagsBefore != 125 || stTags.UniqueTagsAfter != 123 {
		t.Fatalf("unexpected standalone tag consolidation stats: %+v", stTags)
	}

	gotTail, _ := st.GetSession(ctx, "tail_pr")
	if !reflect.DeepEqual(gotTail.Tags, []string{"代码评审"}) {
		t.Fatalf("tail session expected [代码评审], got %v", gotTail.Tags)
	}
}

func TestRulesModeLexicalTagConsolidationZeroToken(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: tmp,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, _, _ string) (string, error) {
		t.Fatalf("rules mode must never invoke LLM")
		return "", nil
	}

	now := time.Now().UTC().Add(-time.Hour)
	for i, tags := range [][]string{{"Pipeline"}, {"Pipeline"}, {"pipeline"}, {"code-review"}, {"CodeReview"}} {
		_ = st.CreateSession(ctx, core.Session{
			ID: fmt.Sprintf("r_%d", i), Title: "已有分类会话", Category: core.SessionCategoryCoding,
			Tags: tags, Status: core.SessionIdle, Zone: "default", CreatedAt: now, UpdatedAt: now,
		})
	}

	stRules, err := mgr.StartBatchClassifyWithOptions(ctx, core.BatchClassifyOptions{
		Mode:            "rules",
		ConsolidateTags: true,
	})
	if err != nil {
		t.Fatalf("StartBatchClassifyWithOptions(rules): %v", err)
	}
	if stRules.Running || stRules.TagsMerged != 2 || stRules.UniqueTagsBefore != 4 || stRules.UniqueTagsAfter != 2 {
		t.Fatalf("unexpected lexical consolidation result: %+v", stRules)
	}
	gotPipe, _ := st.GetSession(ctx, "r_2")
	if !reflect.DeepEqual(gotPipe.Tags, []string{"Pipeline"}) {
		t.Fatalf("expected pipeline folded to Pipeline, got %v", gotPipe.Tags)
	}
	gotCR, _ := st.GetSession(ctx, "r_3")
	if !reflect.DeepEqual(gotCR.Tags, []string{"CodeReview"}) {
		t.Fatalf("expected code-review folded to CodeReview, got %v", gotCR.Tags)
	}
}

func TestSummarizeSessionInjectsCanonicalTagsAndFoldsLexical(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: tmp,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})

	now := time.Now().UTC().Add(-time.Hour)
	_ = st.CreateSession(ctx, core.Session{
		ID: "existing_1", Title: "已有会话", Category: core.SessionCategoryOps,
		Tags: []string{"Pipeline", "AcmeService"}, Status: core.SessionIdle, Zone: "default",
		CreatedAt: now, UpdatedAt: now,
	})
	target := core.Session{
		ID: "target_sum", Title: "新对话", Status: core.SessionIdle, Zone: "default",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateSession(ctx, target); err != nil {
		t.Fatal(err)
	}
	slot, err := mgr.getOrCreateSlot(target.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = slot.log.Append(core.CanonicalEvent{
		SessionID: target.ID,
		Type:      core.EventUserMessage,
		Payload:   json.RawMessage(`{"text":"排查 pipeline 调度延迟"}`),
	})

	var sawVocab bool
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, sysPrompt, _ string) (string, error) {
		if strings.Contains(sysPrompt, "已有高频规范标签参考") && strings.Contains(sysPrompt, "Pipeline") {
			sawVocab = true
		}
		return `{"title":"排查 Pipeline 调度延迟","summary":"定位调度队列积压原因","category":"debug","tags":["pipeline","acmeservice"]}`, nil
	}

	updated, err := mgr.SummarizeSession(ctx, target.ID, true)
	if err != nil {
		t.Fatalf("SummarizeSession: %v", err)
	}
	if !sawVocab {
		t.Fatalf("expected SummarizeSession prompt to include canonical tag vocabulary")
	}
	if !reflect.DeepEqual(updated.Tags, []string{"Pipeline", "AcmeService"}) {
		t.Fatalf("expected lexical folding to [Pipeline AcmeService], got %v", updated.Tags)
	}
}

func TestNormalizeSessionCategoryDynamicAndReserved(t *testing.T) {
	cases := []struct {
		in   string
		want core.SessionCategory
	}{
		{"CODING", core.SessionCategoryCoding},
		{"  debug ", core.SessionCategoryDebug},
		{"数据工程", core.SessionCategory("数据工程")},
		{"  前端\t与\nUI  ", core.SessionCategory("前端 与 UI")},
		{"all", ""},
		{"Archived", ""},
		{"全部", ""},
		{"归档", ""},
		{"已归档", ""},
		{"委派", core.SessionCategoryDelegation},
		{"专家委派", core.SessionCategoryDelegation},
		{"无效", core.SessionCategoryNoise},
		{"无效会话", core.SessionCategoryNoise},
		{"", ""},
	}
	for _, tc := range cases {
		if got := core.NormalizeSessionCategory(tc.in); got != tc.want {
			t.Fatalf("NormalizeSessionCategory(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDynamicCategoryInductionAndUnifiedUndo(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: tmp,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
	})

	now := time.Now().UTC().Add(-time.Hour)
	seed := []core.Session{
		{ID: "d1", Title: "Spark 清洗作业调优", Category: core.SessionCategoryOps, Tags: []string{"Spark", "AcmeService"}, Status: core.SessionIdle, Zone: "default", CreatedAt: now, UpdatedAt: now},
		{ID: "d2", Title: "Airflow 调度回捞", Category: core.SessionCategoryOps, Tags: []string{"Airflow"}, Status: core.SessionIdle, Zone: "default", CreatedAt: now, UpdatedAt: now},
		{ID: "d3", Title: "排查线上接口超时", Category: core.SessionCategoryDebug, Tags: []string{"排障"}, Status: core.SessionIdle, Zone: "default", CreatedAt: now, UpdatedAt: now},
		{ID: "d4", Title: "重构侧边栏组件", Category: core.SessionCategoryCoding, Tags: []string{"前端", "UI"}, Status: core.SessionIdle, Zone: "default", CreatedAt: now, UpdatedAt: now},
		{ID: "d5", Title: "MR #88 代码评审", Category: core.SessionCategoryResearch, Tags: []string{"code review"}, Status: core.SessionIdle, Zone: "default", CreatedAt: now, UpdatedAt: now},
		{ID: "d6_notags", Title: "无标签遗留会话", Category: core.SessionCategoryCoding, Tags: nil, Status: core.SessionIdle, Zone: "default", CreatedAt: now, UpdatedAt: now},
		{ID: "d_locked", Title: "手工锁定运维", Category: core.SessionCategoryOps, CategoryLocked: true, Tags: []string{"Spark"}, Status: core.SessionIdle, Zone: "default", CreatedAt: now, UpdatedAt: now},
		{ID: "d_del", Title: "[委派] 审计子任务", Category: core.SessionCategoryDelegation, Tags: []string{"审计"}, Status: core.SessionIdle, Zone: "default", CreatedAt: now, UpdatedAt: now},
		{ID: "d_noise", Title: "你好", Category: core.SessionCategoryNoise, Tags: nil, Status: core.SessionIdle, Zone: "default", CreatedAt: now, UpdatedAt: now},
	}
	for _, s := range seed {
		if err := st.CreateSession(ctx, s); err != nil {
			t.Fatalf("create %s: %v", s.ID, err)
		}
	}

	var sawCategoryPrompt int32
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, sysPrompt, _ string) (string, error) {
		if strings.Contains(sysPrompt, "标签体系规范化专家") {
			return `{"merges":{"code review":"代码评审"}}`, nil
		}
		if strings.Contains(sysPrompt, "智能分类体系设计师") {
			atomic.AddInt32(&sawCategoryPrompt, 1)
			return `{
				"categories":["数据工程","故障排查","研发开发","代码评审"],
				"tag_to_category":{"Spark":"数据工程","AcmeService":"数据工程","Airflow":"数据工程","排障":"故障排查","前端":"研发开发","UI":"研发开发","代码评审":"代码评审"},
				"legacy_category_map":{"coding":"研发开发","debug":"故障排查","ops":"数据工程","research":"代码评审"}
			}`, nil
		}
		return `{"merges":{}}`, nil
	}

	stTags, err := mgr.StartBatchClassifyWithOptions(ctx, core.BatchClassifyOptions{Mode: "tags"})
	if err != nil {
		t.Fatalf("StartBatchClassifyWithOptions(tags): %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for stTags.Running && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		stTags = mgr.GetBatchClassifyStatus()
	}
	if stTags.Running {
		t.Fatalf("consolidation did not finish in time")
	}

	if atomic.LoadInt32(&sawCategoryPrompt) != 1 {
		t.Fatalf("expected 1 dynamic category consolidation LLM call, got %d", sawCategoryPrompt)
	}
	if stTags.CategoriesConsolidated != 4 || stTags.CategorySessionsUpdated != 6 || !stTags.CanUndoTagConsolidation {
		t.Fatalf("unexpected dynamic category stats: %+v", stTags)
	}

	wantCats := map[string]core.SessionCategory{
		"d1":        "数据工程",
		"d2":        "数据工程",
		"d3":        "故障排查",
		"d4":        "研发开发",
		"d5":        "代码评审",
		"d6_notags": "研发开发",
		"d_locked":  core.SessionCategoryOps,
		"d_del":     core.SessionCategoryDelegation,
		"d_noise":   core.SessionCategoryNoise,
	}
	for id, want := range wantCats {
		got, err := st.GetSession(ctx, id)
		if err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
		if got.Category != want {
			t.Fatalf("session %s category = %q, want %q", id, got.Category, want)
		}
	}

	// Verify future SummarizeSession receives dynamic category vocabulary and persists dynamic category.
	newSess := core.Session{ID: "d_new_sum", Title: "新对话", Status: core.SessionIdle, Zone: "default", CreatedAt: now, UpdatedAt: now}
	_ = st.CreateSession(ctx, newSess)
	slot, _ := mgr.getOrCreateSlot(newSess.ID)
	_, _ = slot.log.Append(core.CanonicalEvent{
		SessionID: newSess.ID,
		Type:      core.EventUserMessage,
		Payload:   json.RawMessage(`{"text":"优化 Spark 任务分区"}`),
	})
	var sawDynamicCatVocab bool
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, sysPrompt, _ string) (string, error) {
		if strings.Contains(sysPrompt, "当前动态主题分类词表") && strings.Contains(sysPrompt, "数据工程") {
			sawDynamicCatVocab = true
		}
		return `{"title":"优化 Spark 任务分区","summary":"调整 shuffle 分区数降低 OOM","category":"数据工程","tags":["Spark"]}`, nil
	}
	summed, err := mgr.SummarizeSession(ctx, newSess.ID, true)
	if err != nil {
		t.Fatalf("SummarizeSession: %v", err)
	}
	if !sawDynamicCatVocab || summed.Category != core.SessionCategory("数据工程") {
		t.Fatalf("expected dynamic category vocab & 数据工程, got vocab=%v cat=%q", sawDynamicCatVocab, summed.Category)
	}

	// Manually override d1's category -> unified Undo should preserve d1 and revert d2..d6_notags (5 sessions).
	manualCat := "手工分类"
	if _, err := mgr.PatchSession(ctx, "d1", core.SessionPatch{Category: &manualCat}); err != nil {
		t.Fatalf("PatchSession d1: %v", err)
	}
	reverted, err := mgr.UndoLastTagConsolidation(ctx)
	if err != nil {
		t.Fatalf("UndoLastTagConsolidation: %v", err)
	}
	if reverted != 5 {
		t.Fatalf("expected 5 reverted sessions (skipping manually locked d1), got %d", reverted)
	}
	gotD1, _ := st.GetSession(ctx, "d1")
	gotD5, _ := st.GetSession(ctx, "d5")
	if gotD1.Category != "手工分类" {
		t.Fatalf("manually overridden d1 must stay 手工分类, got %q", gotD1.Category)
	}
	if gotD5.Category != core.SessionCategoryResearch || !reflect.DeepEqual(gotD5.Tags, []string{"code review"}) {
		t.Fatalf("d5 should revert both category and tags, got cat=%q tags=%v", gotD5.Category, gotD5.Tags)
	}
}
