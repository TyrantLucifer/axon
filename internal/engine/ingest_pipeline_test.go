package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/surface"
	"github.com/TyrantLucifer/axon/internal/worker/importer"
)

func boolPtrTest(v bool) *bool { return &v }

func TestUploadAutoAdoptStage1AndStage2AIEnrich(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	proj := core.Project{
		ID:          "proj_axon",
		Name:        "Axon Control Plane",
		Description: "Personal super agent control plane",
		RepoPath:    "/cloud/projects/axon",
		Zone:        "default",
	}
	if err := st.CreateProject(ctx, proj); err != nil {
		t.Fatalf("create project: %v", err)
	}

	roots := importer.SourceRoots{
		ImportedDir: filepath.Join(tmp, "imported"),
	}
	mgr := NewManager(Options{
		DataDir:     tmp,
		DefaultZone: "default",
		Utility: core.UtilityConfig{
			AutoSummarize:       true,
			Engine:              "pi",
			Thinking:            "off",
			AutoAdoptUploads:    boolPtrTest(true),
			AutoAdoptCloudLocal: boolPtrTest(true),
			AutoClassifyAdopted: boolPtrTest(true),
			AutoArchiveNoise:    boolPtrTest(true),
			AutoConsolidateTags: boolPtrTest(false),
		},
		Store:     st,
		Bus:       core.NewEventBus(),
		Router:    core.NewRouter("pi", "pi"),
		Importers: importer.NewRegistry(roots),
	})
	mgr.ingestDebounce = 40 * time.Millisecond
	defer mgr.Close()

	var aiCalls int32
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, sysPrompt, userPrompt string) (string, error) {
		atomic.AddInt32(&aiCalls, 1)
		if !strings.Contains(sysPrompt, "needs_title") {
			t.Errorf("expected batch prompt to include needs_title instructions")
		}
		// Extract the session ID from the JSON array in userPrompt.
		idx := strings.Index(userPrompt, "[")
		if idx < 0 {
			return "[]", nil
		}
		var inputs []aiClassifyInputItem
		if err := json.Unmarshal([]byte(userPrompt[idx:]), &inputs); err != nil {
			return "[]", err
		}
		var outputs []aiClassifyOutputItem
		for _, in := range inputs {
			outputs = append(outputs, aiClassifyOutputItem{
				ID:                in.ID,
				Category:          "coding",
				Tags:              []string{"Axon", "Pipeline"},
				Title:             "重构历史会话自动入库打标流水线",
				Summary:           "设计客户端上传自动认领、规则去噪与后台批量AI打标",
				ProjectID:         "proj_axon",
				ProjectConfidence: "high",
			})
		}
		raw, _ := json.Marshal(outputs)
		return string(raw), nil
	}

	pipeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	mgr.StartIngestPipeline(pipeCtx)

	realLog := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-20T10:00:00Z","payload":{"cwd":"/Users/me/other/axon"}}`,
		`{"type":"response_item","timestamp":"2026-12-20T10:00:01Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"https://internal.example.com/issue/123 帮我重构 Axon 的历史会话自动认领和打标功能"}]}}`,
		`{"type":"response_item","timestamp":"2026-12-20T10:01:00Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"好的，我来分析现有的 extsync 和 classifier 架构并实现分层异步入库流水线。"}]}}`,
	}, "\n") + "\n"

	noiseLog := strings.Join([]string{
		`{"type":"response_item","timestamp":"2026-12-20T09:00:00Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"你是什么模型？"}]}}`,
		`{"type":"response_item","timestamp":"2026-12-20T09:00:02Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"我是 AI 助手。"}]}}`,
	}, "\n") + "\n"

	res, err := mgr.UploadExternalSessions(ctx, "macbook", "codex", []surface.UploadedExternalFile{
		{FileName: "rollout-2026-12-20T10-00-00-real-001.jsonl", Data: []byte(realLog)},
		{FileName: "rollout-2026-12-20T09-00-00-noise-002.jsonl", Data: []byte(noiseLog)},
	}, true, "")
	if err != nil {
		t.Fatalf("UploadExternalSessions: %v", err)
	}
	if res.Uploaded != 2 || len(res.Adopted) != 2 {
		t.Fatalf("expected 2 uploaded & 2 adopted, got uploaded=%d adopted=%d failed=%v", res.Uploaded, len(res.Adopted), res.Failed)
	}

	var realSessID, noiseSessID string
	for _, s := range res.Adopted {
		if s.OriginHost != "macbook" {
			t.Fatalf("expected origin_host=macbook, got %q", s.OriginHost)
		}
		if strings.Contains(s.ExternalKey, "noise-002") {
			noiseSessID = s.ID
		} else {
			realSessID = s.ID
		}
	}

	// Noise session must be immediately classified as noise AND auto-archived at Stage 1 (0 LLM tokens).
	gotNoise, err := st.GetSession(ctx, noiseSessID)
	if err != nil {
		t.Fatalf("get noise session: %v", err)
	}
	if gotNoise.Category != core.SessionCategoryNoise {
		t.Fatalf("expected noise category at Stage 1, got %q", gotNoise.Category)
	}
	if gotNoise.Status != core.SessionArchived {
		t.Fatalf("expected noise session auto-archived at Stage 1, got status=%q", gotNoise.Status)
	}

	// Wait for Stage 2 background AI enrichment to finish on the real session.
	deadline := time.Now().Add(4 * time.Second)
	var gotReal core.Session
	for time.Now().Before(deadline) {
		gotReal, _ = st.GetSession(ctx, realSessID)
		if gotReal.Category == core.SessionCategoryCoding && gotReal.ProjectID == "proj_axon" && gotReal.Title == "重构历史会话自动入库打标流水线" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if atomic.LoadInt32(&aiCalls) < 1 {
		t.Fatalf("expected Stage 2 AI enrichment to invoke utility runner")
	}
	if gotReal.Category != core.SessionCategoryCoding {
		t.Fatalf("expected real session category=coding, got %q", gotReal.Category)
	}
	if len(gotReal.Tags) != 2 || gotReal.Tags[0] != "Axon" {
		t.Fatalf("expected real session tags [Axon Pipeline], got %v", gotReal.Tags)
	}
	if gotReal.ProjectID != "proj_axon" {
		t.Fatalf("expected real session project_id=proj_axon, got %q", gotReal.ProjectID)
	}
	if gotReal.Title != "重构历史会话自动入库打标流水线" {
		t.Fatalf("expected polished title, got %q", gotReal.Title)
	}
	// Ensure original conversation timestamp was preserved (not bumped to upload time).
	if gotReal.UpdatedAt.Year() != 2026 || gotReal.UpdatedAt.Day() != 20 {
		t.Fatalf("expected preserved conversation timestamp 2026-12-20, got %v", gotReal.UpdatedAt)
	}
}

func TestDeletedExternalSessionNotResurrectedByAutoSync(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	codexDir := filepath.Join(tmp, "cloud_codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(codexDir, "rollout-2026-12-20T12-00-00-cloud-001.jsonl")
	logBody := strings.Join([]string{
		`{"type":"response_item","timestamp":"2026-12-20T12:00:00Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"排查 Go 并发竞态问题并补齐测试"}]}}`,
		`{"type":"response_item","timestamp":"2026-12-20T12:01:00Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"已定位竞态锁问题并修复。"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(logPath, []byte(logBody), 0o644); err != nil {
		t.Fatal(err)
	}

	roots := importer.SourceRoots{
		CodexDir:    codexDir,
		ImportedDir: filepath.Join(tmp, "imported"),
	}
	mgr := NewManager(Options{
		DataDir:     tmp,
		DefaultZone: "default",
		Utility: core.UtilityConfig{
			Engine:              "pi",
			AutoAdoptCloudLocal: boolPtrTest(true),
			AutoClassifyAdopted: boolPtrTest(false),
		},
		Store:     st,
		Bus:       core.NewEventBus(),
		Router:    core.NewRouter("pi", "pi"),
		Importers: importer.NewRegistry(roots),
	})
	defer mgr.Close()

	// First cloud scan auto-adopts the local Codex session.
	res1, err := mgr.SyncCloudExternalSessions(ctx, false)
	if err != nil {
		t.Fatalf("SyncCloudExternalSessions #1: %v", err)
	}
	if res1.Adopted != 1 {
		t.Fatalf("expected 1 adopted on first cloud scan, got %+v", res1)
	}

	sessions, _ := st.ListSessions(ctx, 0)
	if len(sessions) != 1 || sessions[0].OriginHost != "cloud" {
		t.Fatalf("unexpected adopted sessions: %+v", sessions)
	}

	// User explicitly deletes the session -> tombstone recorded.
	if err := mgr.DeleteSession(ctx, sessions[0].ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	// Subsequent cloud scan (even with force=true) must NOT resurrect the deleted session.
	res2, err := mgr.SyncCloudExternalSessions(ctx, true)
	if err != nil {
		t.Fatalf("SyncCloudExternalSessions #2: %v", err)
	}
	if res2.Adopted != 0 {
		t.Fatalf("deleted session must not be resurrected by auto scan, got %+v", res2)
	}
	afterScan, _ := st.ListSessions(ctx, 0)
	if len(afterScan) != 0 {
		t.Fatalf("expected 0 sessions after scan of deleted tombstone, got %d", len(afterScan))
	}

	// Explicit manual AdoptExternalSession clears the tombstone and brings it back.
	manual, err := mgr.AdoptExternalSession(ctx, "codex", "cloud-001", logPath)
	if err != nil {
		t.Fatalf("manual AdoptExternalSession: %v", err)
	}
	if manual.ID == "" {
		t.Fatalf("expected manually re-adopted session ID")
	}
}

func TestPromptBuildersAndUtilityPromptsInfo(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	_ = st.CreateProject(ctx, core.Project{ID: "p1", Name: "AcmeService", RepoPath: "/projects/acme-service", Zone: "default"})
	now := time.Now().UTC()
	_ = st.CreateSession(ctx, core.Session{
		ID: "s1", Title: "清洗", Category: "数据工程", Tags: []string{"Spark", "AcmeService"},
		Status: core.SessionIdle, Zone: "default", CreatedAt: now, UpdatedAt: now,
	})

	mgr := NewManager(Options{
		DataDir:     tmp,
		DefaultZone: "default",
		Utility: core.UtilityConfig{
			AutoSummarize: true,
			Engine:        "pi",
			Model:         "fast-model",
			Thinking:      "off",
			ConsolidateModel: &core.UtilityModelOverride{
				Engine:   "claude",
				Model:    "deep-reasoner",
				Thinking: "medium",
			},
			Prompts: core.UtilityPromptsConfig{
				ClassifyGuidance: "涉及数据清洗统一打 AcmeService 标签",
				ProtectedTags:    []string{"Flink"},
			},
		},
		Store:  st,
		Bus:    core.NewEventBus(),
		Router: core.NewRouter("pi", "pi"),
	})
	defer mgr.Close()

	info := mgr.GetUtilityPromptsInfo(ctx)
	if len(info.Prompts) != 4 {
		t.Fatalf("expected 4 prompt entries, got %d", len(info.Prompts))
	}

	byKey := map[string]core.UtilityPromptEntry{}
	for _, p := range info.Prompts {
		byKey[p.Key] = p
	}
	// Classify prompt must use dynamic category without contradictory hardcoded legacy enum.
	cls := byKey["classify"]
	if !strings.Contains(cls.Effective, "数据工程") || !strings.Contains(cls.Effective, "涉及数据清洗统一打 AcmeService 标签") {
		t.Fatalf("classify prompt missing dynamic category or custom guidance: %s", cls.Effective)
	}
	if strings.Contains(cls.Effective, `"coding"：功能开发`) {
		t.Fatalf("classify prompt should not contain conflicting legacy coding enum when dynamic categories exist")
	}
	// Tag merge prompt must use consolidation tier model & inject protected entities (AcmeService + Flink).
	tm := byKey["tag_merge"]
	if tm.Engine != "claude" || tm.Model != "deep-reasoner" || tm.Thinking != "medium" {
		t.Fatalf("expected consolidate model override on tag_merge, got %+v", tm)
	}
	if !strings.Contains(tm.Effective, "AcmeService") || !strings.Contains(tm.Effective, "Flink") {
		t.Fatalf("expected protected entities injected into tag_merge prompt: %s", tm.Effective)
	}
}

func TestPersonalUtilityEngineSkipsCorpZoneAndStableTagMerge(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().UTC()
	_ = st.CreateSession(ctx, core.Session{
		ID: "s_corp", Title: "内部核心数据排查", Category: "数据工程", Tags: []string{"code review", "InternalSecret"},
		Status: core.SessionIdle, Zone: "corp", CreatedAt: now, UpdatedAt: now,
	})
	_ = st.CreateSession(ctx, core.Session{
		ID: "s_gen1", Title: "开源代码审查", Category: "研发开发", Tags: []string{"code review", "Go"},
		Status: core.SessionIdle, Zone: "general", CreatedAt: now, UpdatedAt: now,
	})
	_ = st.CreateSession(ctx, core.Session{
		ID: "s_gen2", Title: "开源单测", Category: "研发开发", Tags: []string{"代码审查", "Go"},
		Status: core.SessionIdle, Zone: "general", CreatedAt: now, UpdatedAt: now,
	})

	policy := routing.DefaultPolicy()
	policy.Engines = map[string]routing.EngineProfile{
		"gemini": {TrustTier: routing.TrustTierPersonal},
	}
	mgr := NewManager(Options{
		DataDir:       tmp,
		DefaultZone:   "default",
		RoutingPolicy: policy,
		Utility: core.UtilityConfig{
			Engine:   "gemini", // personal/external trust tier
			Thinking: "off",
		},
		Store:  st,
		Bus:    core.NewEventBus(),
		Router: core.NewRouter("pi", "pi"),
	})
	defer mgr.Close()

	var sawCategoryReinduce int32
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, sysPrompt, userPrompt string) (string, error) {
		if strings.Contains(userPrompt, "InternalSecret") {
			t.Errorf("corp-zone tag leaked to personal utility engine: %s", userPrompt)
		}
		if strings.Contains(sysPrompt, "智能分类体系设计师") {
			atomic.AddInt32(&sawCategoryReinduce, 1)
			return `{"categories":["重塑分类"],"tag_to_category":{},"legacy_category_map":{}}`, nil
		}
		return `{"merges":{"code review":"代码评审","代码审查":"代码评审"}}`, nil
	}

	// Routine tag merge (reinduceCategories=false) must keep existing dynamic categories stable
	// and never send corp-zone tags to the personal engine.
	res, err := mgr.consolidateTagsSemanticAIWithOptions(ctx, false, nil)
	if err != nil {
		t.Fatalf("consolidateTagsSemanticAIWithOptions: %v", err)
	}
	if atomic.LoadInt32(&sawCategoryReinduce) != 0 {
		t.Fatalf("expected routine tag merge NOT to re-induce dynamic categories when they already exist")
	}
	if res.TagsMerged < 1 {
		t.Fatalf("expected general tags merged, got %+v", res)
	}
	// Corp session must remain untouched.
	gotCorp, _ := st.GetSession(ctx, "s_corp")
	if gotCorp.Tags[0] != "code review" {
		t.Fatalf("corp session should not have been touched under personal utility engine, got %v", gotCorp.Tags)
	}
}

func TestCorpProjectZoneInheritedAndSystemPromptIsolated(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	_ = st.CreateProject(ctx, core.Project{
		ID:       "proj_corp_secret",
		Name:     "SecretCorpApp",
		RepoPath: "/cloud/projects/secret-corp",
		Zone:     "corp",
	})
	now := time.Now().UTC()
	_ = st.CreateSession(ctx, core.Session{
		ID: "s_existing_corp", Title: "内部机密", Category: "内部专属分类", Tags: []string{"CorpSecretTag"},
		Status: core.SessionIdle, Zone: "corp", CreatedAt: now, UpdatedAt: now,
	})

	policy := routing.DefaultPolicy()
	policy.Engines = map[string]routing.EngineProfile{
		"gemini": {TrustTier: routing.TrustTierPersonal},
	}
	mgr := NewManager(Options{
		DataDir:       tmp,
		DefaultZone:   "default",
		RoutingPolicy: policy,
		Utility: core.UtilityConfig{
			AutoSummarize:       true,
			Engine:              "gemini",
			Thinking:            "off",
			AutoClassifyAdopted: boolPtrTest(true),
			AutoArchiveNoise:    boolPtrTest(true),
		},
		Store:     st,
		Bus:       core.NewEventBus(),
		Router:    core.NewRouter("pi", "pi"),
		Importers: importer.NewRegistry(importer.SourceRoots{ImportedDir: filepath.Join(tmp, "imported")}),
	})
	defer mgr.Close()

	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, sysPrompt, userPrompt string) (string, error) {
		if strings.Contains(sysPrompt, "CorpSecretTag") || strings.Contains(sysPrompt, "内部专属分类") {
			t.Errorf("corp tag/category leaked into personal utility systemPrompt: %s", sysPrompt)
		}
		if strings.Contains(userPrompt, "SecretCorpPayload") {
			t.Errorf("corp session content leaked into personal utility userPrompt: %s", userPrompt)
		}
		if strings.Contains(sysPrompt, "会话标题、摘要与分类提炼助手") {
			return `{"title":"开源工具开发","summary":"实现通用 CLI 功能","category":"coding","tags":["OSS"]}`, nil
		}
		return `[{"id":"s_gen_target","category":"coding","tags":["OSS"]}]`, nil
	}

	// Upload a session whose workdir matches the corp project -> must inherit Zone="corp".
	corpLog := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-20T10:00:00Z","payload":{"cwd":"/cloud/projects/secret-corp"}}`,
		`{"type":"response_item","timestamp":"2026-12-20T10:00:01Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"SecretCorpPayload 排查内部服务"}]}}`,
		`{"type":"response_item","timestamp":"2026-12-20T10:01:00Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"已处理"}]}}`,
	}, "\n") + "\n"
	res, err := mgr.UploadExternalSessions(ctx, "mac", "codex", []surface.UploadedExternalFile{
		{FileName: "rollout-2026-12-20T10-00-00-corp-001.jsonl", Data: []byte(corpLog)},
	}, true, "")
	if err != nil || len(res.Adopted) != 1 {
		t.Fatalf("upload corp session failed: res=%+v err=%v", res, err)
	}
	if res.Adopted[0].Zone != "corp" {
		t.Fatalf("expected adopted session to inherit corp project zone, got %q", res.Adopted[0].Zone)
	}

	// Process both the corp session and a general session in Stage 2 batch enrichment.
	genSess := core.Session{ID: "s_gen_target", Title: "开发开源工具", Status: core.SessionIdle, Zone: "general", CreatedAt: now, UpdatedAt: now}
	_ = st.CreateSession(ctx, genSess)
	slot, _ := mgr.getOrCreateSlot(genSess.ID)
	_, _ = slot.log.Append(core.CanonicalEvent{SessionID: genSess.ID, Type: core.EventUserMessage, Payload: json.RawMessage(`{"text":"写个开源 CLI"}`)})

	mgr.processIngestEnrichBatch(ctx, []string{res.Adopted[0].ID, genSess.ID})
	if _, err := mgr.SummarizeSession(ctx, genSess.ID, true); err != nil {
		t.Fatalf("SummarizeSession general: %v", err)
	}
}

func TestCloudScanSkipsAxonNativeSessionAndTombstonesOnDelete(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	codexDir := filepath.Join(tmp, "cloud_codex")
	_ = os.MkdirAll(codexDir, 0o755)
	logPath := filepath.Join(codexDir, "rollout-2026-12-20T12-00-00-native-999.jsonl")
	logBody := strings.Join([]string{
		`{"type":"response_item","timestamp":"2026-12-20T12:00:00Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"原生对话测试"}]}}`,
		`{"type":"response_item","timestamp":"2026-12-20T12:01:00Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"原生回复"}]}}`,
	}, "\n") + "\n"
	_ = os.WriteFile(logPath, []byte(logBody), 0o644)

	now := time.Now().UTC()
	nativeSess := core.Session{
		ID: "sess_axon_native", Title: "原生会话", Status: core.SessionIdle, Zone: "default",
		ActiveWorker: core.WorkerBinding{AdapterName: "codex", NativeSessionID: "native-999"},
		CreatedAt:    now, UpdatedAt: now,
	}
	_ = st.CreateSession(ctx, nativeSess)

	mgr := NewManager(Options{
		DataDir:     tmp,
		DefaultZone: "default",
		Utility:     core.UtilityConfig{Engine: "pi", AutoClassifyAdopted: boolPtrTest(false)},
		Store:       st,
		Bus:         core.NewEventBus(),
		Router:      core.NewRouter("pi", "pi"),
		Importers:   importer.NewRegistry(importer.SourceRoots{CodexDir: codexDir, ImportedDir: filepath.Join(tmp, "imported")}),
	})
	defer mgr.Close()

	slot, _ := mgr.getOrCreateSlot(nativeSess.ID)
	_, _ = slot.log.Append(core.CanonicalEvent{SessionID: nativeSess.ID, Type: core.EventUserMessage, SourceSurface: "web", Payload: json.RawMessage(`{"text":"原生对话测试"}`)})

	// Even with force=true, cloud scan must NOT duplicate events into the Axon-native session.
	if _, err := mgr.SyncCloudExternalSessions(ctx, true); err != nil {
		t.Fatalf("SyncCloudExternalSessions(force): %v", err)
	}
	evs, _ := slot.log.Replay(0)
	if len(evs) != 1 {
		t.Fatalf("expected Axon-native session events untouched (len=1), got %d", len(evs))
	}

	// Deleting the Axon-native session must record a tombstone for codex:native-999 so cloud scan won't resurrect it.
	if err := mgr.DeleteSession(ctx, nativeSess.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	res2, err := mgr.SyncCloudExternalSessions(ctx, true)
	if err != nil {
		t.Fatalf("SyncCloudExternalSessions after delete: %v", err)
	}
	if res2.Adopted != 0 {
		t.Fatalf("deleted Axon-native session must not be resurrected, got %+v", res2)
	}
}

func TestNoiseSessionRecoversWhenNewTurnsArrive(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir:     tmp,
		DefaultZone: "default",
		Utility: core.UtilityConfig{
			Engine:              "pi",
			AutoClassifyAdopted: boolPtrTest(false),
			AutoArchiveNoise:    boolPtrTest(true),
		},
		Store:     st,
		Bus:       core.NewEventBus(),
		Router:    core.NewRouter("pi", "pi"),
		Importers: importer.NewRegistry(importer.SourceRoots{ImportedDir: filepath.Join(tmp, "imported")}),
	})
	defer mgr.Close()

	// Initial upload: settled trivial probe -> classified as noise and auto-archived.
	oldNoise := strings.Join([]string{
		`{"type":"response_item","timestamp":"2026-12-20T09:00:00Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"你好"}]}}`,
		`{"type":"response_item","timestamp":"2026-12-20T09:00:05Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"你好，有什么可以帮你？"}]}}`,
	}, "\n") + "\n"
	res1, err := mgr.UploadExternalSessions(ctx, "mac", "codex", []surface.UploadedExternalFile{
		{FileName: "rollout-2026-12-20T09-00-00-grow-001.jsonl", Data: []byte(oldNoise)},
	}, true, "")
	if err != nil || len(res1.Adopted) != 1 {
		t.Fatalf("upload #1 failed: %+v %v", res1, err)
	}
	sid := res1.Adopted[0].ID
	s1, _ := st.GetSession(ctx, sid)
	if s1.Category != core.SessionCategoryNoise || s1.Status != core.SessionArchived {
		t.Fatalf("expected initial noise+archived, got cat=%q status=%q", s1.Category, s1.Status)
	}

	// Later incremental upload adds real substantive conversation turns -> must unarchive & clear noise!
	grownLog := oldNoise + strings.Join([]string{
		`{"type":"response_item","timestamp":"2026-12-20T09:05:00Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"帮我重构 internal/engine/extsync.go 并发逻辑并补齐单测"}]}}`,
		`{"type":"response_item","timestamp":"2026-12-20T09:06:00Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"好的，已完成重构并验证通过。"}]}}`,
	}, "\n") + "\n"
	if _, err := mgr.UploadExternalSessions(ctx, "mac", "codex", []surface.UploadedExternalFile{
		{FileName: "rollout-2026-12-20T09-00-00-grow-001.jsonl", Data: []byte(grownLog)},
	}, true, ""); err != nil {
		t.Fatalf("upload #2 failed: %v", err)
	}
	s2, _ := st.GetSession(ctx, sid)
	if s2.Category == core.SessionCategoryNoise {
		t.Fatalf("grown session should no longer stay stuck in noise category")
	}
	if s2.Status == core.SessionArchived {
		t.Fatalf("grown session should be unarchived back to idle, got %q", s2.Status)
	}
}
