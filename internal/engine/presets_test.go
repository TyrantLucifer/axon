package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/worker"
	"github.com/TyrantLucifer/axon/internal/worker/mock"
)

func TestAgentPresetsCRUDAndAliasLookup(t *testing.T) {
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

	presets, err := mgr.ListAgentPresets()
	if err != nil {
		t.Fatalf("ListAgentPresets: %v", err)
	}
	if len(presets) < 4 {
		t.Fatalf("expected >=4 built-in presets, got %d", len(presets))
	}

	// Alias lookup with @ prefix.
	rev, err := mgr.GetAgentPreset("@review")
	if err != nil {
		t.Fatalf("GetAgentPreset(@review): %v", err)
	}
	if rev.ID != "mr-reviewer" || rev.PermissionMode != core.PermissionReadOnly {
		t.Fatalf("unexpected mr-reviewer preset: %+v", rev)
	}

	// Custom preset create + persist + delete.
	saved, err := mgr.SaveAgentPreset(core.AgentPreset{
		ID:             "perf-hunter",
		Name:           "性能压测猎手",
		Aliases:        []string{"@perf", "bench"},
		Avatar:         "⚡",
		Worker:         "mock",
		ThinkingLevel:  "high",
		PermissionMode: core.PermissionNoPush,
		Skills:         []string{"go-pprof"},
		SystemPrompt:   "专注 CPU/内存火焰图与热点路径优化。",
	})
	if err != nil {
		t.Fatalf("SaveAgentPreset: %v", err)
	}
	if saved.FilePath == "" || !strings.HasSuffix(saved.FilePath, "perf-hunter.json") {
		t.Fatalf("expected json file path, got %q", saved.FilePath)
	}
	found, err := mgr.GetAgentPreset("perf")
	if err != nil || found.ID != "perf-hunter" {
		t.Fatalf("alias lookup failed: %+v err=%v", found, err)
	}
	ctxText := FormatAgentPresetContext(found)
	if !strings.Contains(ctxText, "禁止推送") || !strings.Contains(ctxText, "go-pprof") {
		t.Fatalf("expected guardrail & skill in preset context, got:\n%s", ctxText)
	}

	if err := mgr.DeleteAgentPreset("perf-hunter"); err != nil {
		t.Fatalf("DeleteAgentPreset: %v", err)
	}
	if _, err := mgr.GetAgentPreset("perf-hunter"); err == nil {
		t.Fatalf("expected deleted preset to be gone")
	}
}

type captureWorker struct {
	mu              sync.Mutex
	name            string
	capturedHandoff string
	capturedPrompts map[string]string
	capturedWorkdir map[string]string
}

func (c *captureWorker) Name() string { return c.name }
func (c *captureWorker) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{AllowBackground: true}
}
func (c *captureWorker) Start(_ context.Context, req worker.StartWorkerReq) (worker.WorkerHandle, error) {
	c.mu.Lock()
	c.capturedHandoff = req.HandoffContext
	if c.capturedWorkdir == nil {
		c.capturedWorkdir = map[string]string{}
	}
	c.capturedWorkdir[req.SessionID] = req.Workdir
	c.mu.Unlock()
	return &captureHandle{parent: c, sessionID: req.SessionID, name: c.name, ch: make(chan core.CanonicalEvent, 8)}, nil
}

type captureHandle struct {
	parent    *captureWorker
	sessionID string
	name      string
	ch        chan core.CanonicalEvent
}

func (h *captureHandle) Prompt(_ context.Context, input worker.PromptInput) error {
	if h.parent != nil {
		h.parent.mu.Lock()
		if h.parent.capturedPrompts == nil {
			h.parent.capturedPrompts = map[string]string{}
		}
		h.parent.capturedPrompts[h.sessionID] = input.Text
		h.parent.mu.Unlock()
	}
	h.ch <- core.CanonicalEvent{
		SessionID: h.sessionID,
		Type:      core.EventWorkerDelta,
		Worker:    h.name,
		Timestamp: time.Now().UTC(),
		Payload:   []byte(`{"delta":"审计结论：所有写接口均已校验鉴权，无 P0 漏洞。"}`),
	}
	h.ch <- core.CanonicalEvent{
		SessionID: h.sessionID,
		Type:      core.EventSystemNotice,
		Worker:    h.name,
		Timestamp: time.Now().UTC(),
		Payload:   []byte(`{"message":"turn completed"}`),
	}
	return nil
}
func (h *captureHandle) RespondApproval(context.Context, string, core.ApprovalDecision) error {
	return nil
}
func (h *captureHandle) Cancel(context.Context) error       { return nil }
func (h *captureHandle) NativeSessionID() string            { return "cap_" + h.sessionID }
func (h *captureHandle) Events() <-chan core.CanonicalEvent { return h.ch }
func (h *captureHandle) Close() error                       { close(h.ch); return nil }

func TestDelegateSubtaskAndPresetHandoffInjection(t *testing.T) {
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
	cw := &captureWorker{name: "mock"}
	mgr.RegisterWorker(cw)

	// Save a preset pointing to mock worker so delegation runs end-to-end.
	_, err = mgr.SaveAgentPreset(core.AgentPreset{
		ID:             "audit-bot",
		Name:           "审计专家",
		Aliases:        []string{"audit"},
		Avatar:         "🔎",
		Worker:         "mock",
		ThinkingLevel:  "high",
		PermissionMode: core.PermissionReadOnly,
		SystemPrompt:   "严格审计接口权限与边界条件。",
	})
	if err != nil {
		t.Fatalf("SaveAgentPreset: %v", err)
	}

	ctx := context.Background()
	parent, err := mgr.CreateSession(ctx, "主开发任务", "", "mock")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	dlg, err := mgr.DelegateSubtask(ctx, parent.ID, "audit", "", "检查 HTTP 接口鉴权是否遗漏")
	if err != nil {
		t.Fatalf("DelegateSubtask: %v", err)
	}
	if dlg.PresetID != "audit-bot" || dlg.ChildSessionID == "" {
		t.Fatalf("unexpected delegation: %+v", dlg)
	}

	// Wait for background mock worker to finish & propagate completion back to parent.
	deadline := time.Now().Add(4 * time.Second)
	var finalDlg core.DelegationTask
	for time.Now().Before(deadline) {
		list, _ := mgr.ListSessionDelegations(ctx, parent.ID)
		if len(list) > 0 && list[0].Status == "completed" {
			finalDlg = list[0]
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if finalDlg.Status != "completed" {
		t.Fatalf("expected delegation completed, got %+v", finalDlg)
	}
	if strings.TrimSpace(finalDlg.ResultSummary) == "" {
		t.Fatalf("expected non-empty ResultSummary on completed delegation")
	}
	if !strings.Contains(cw.capturedHandoff, "审计专家") || !strings.Contains(cw.capturedHandoff, "只读模式") {
		t.Fatalf("expected preset context injected into worker handoff, got:\n%s", cw.capturedHandoff)
	}

	// Verify parent session timeline received both kickoff and completion notices
	// (publishBatchProgressNotice runs right after ResolveDelegation commits status=completed).
	var gotKickoff, gotDone bool
	noticeDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(noticeDeadline) {
		events, err := mgr.ReplayEvents(ctx, parent.ID, 0)
		if err != nil {
			t.Fatalf("ReplayEvents: %v", err)
		}
		gotKickoff, gotDone = false, false
		for _, ev := range events {
			if ev.Type == core.EventSystemNotice {
				s := string(ev.Payload)
				if strings.Contains(s, "已委派后台专家") {
					gotKickoff = true
				}
				if strings.Contains(s, "已完成委派任务") {
					gotDone = true
				}
			}
		}
		if gotKickoff && gotDone {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !gotKickoff || !gotDone {
		t.Fatalf("expected kickoff (%v) and done (%v) notices in parent timeline", gotKickoff, gotDone)
	}
}

func TestBuiltinRSIPresetAllowsSerializedRemoteRelease(t *testing.T) {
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

	rsi, err := mgr.GetAgentPreset("rsi")
	if err != nil {
		t.Fatalf("GetAgentPreset(rsi): %v", err)
	}
	if rsi.PermissionMode != core.PermissionFull {
		t.Fatalf("expected rsi preset PermissionMode=%q, got %q", core.PermissionFull, rsi.PermissionMode)
	}
	ctxText := FormatAgentPresetContext(rsi)
	if strings.Contains(ctxText, "禁止推送") {
		t.Fatalf("expected rsi preset context to permit guarded remote release, got:\n%s", ctxText)
	}
	if !strings.Contains(ctxText, "FIFO") || !strings.Contains(ctxText, "scripts/rsi_release.sh") {
		t.Fatalf("expected rsi preset context to document FIFO release queue & scripts/rsi_release.sh, got:\n%s", ctxText)
	}
}

func TestTryInlinePresetDelegateCarriesParentContextAndDefaultWorkspace(t *testing.T) {
	dir := t.TempDir()
	bizRepo := filepath.Join(dir, "acme-biz")
	axonRepo := filepath.Join(dir, "axon-self")
	if err := os.MkdirAll(bizRepo, 0o755); err != nil {
		t.Fatalf("mkdir bizRepo: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(axonRepo, "cmd", "axond"), 0o755); err != nil {
		t.Fatalf("mkdir axonRepo cmd/axond: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(axonRepo, "scripts"), 0o755); err != nil {
		t.Fatalf("mkdir axonRepo scripts: %v", err)
	}
	if err := os.WriteFile(filepath.Join(axonRepo, "scripts", "rsi_release.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write rsi_release.sh: %v", err)
	}

	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	cw := &captureWorker{name: "capture"}
	mgr := NewManager(Options{
		DataDir: dir,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("capture", "capture"),
	})
	mgr.RegisterWorker(cw)

	ctx := context.Background()
	// Register both projects (direct mode avoids needing real git commits in tmpdir).
	bizProj, err := mgr.CreateProject(ctx, core.Project{
		Name:         "AcmeService",
		RepoPath:     bizRepo,
		WorktreeMode: "direct",
		Zone:         "corp",
	})
	if err != nil {
		t.Fatalf("CreateProject(biz): %v", err)
	}
	axonProj, err := mgr.CreateProject(ctx, core.Project{
		Name:         "Axon 控制面",
		RepoPath:     axonRepo,
		WorktreeMode: "direct",
		Zone:         "default",
	})
	if err != nil {
		t.Fatalf("CreateProject(axon): %v", err)
	}

	// Create parent session inside AcmeService (corp) and record a real multi-turn conversation.
	parent, err := mgr.CreateSessionInProject(ctx, bizProj.ID, "排查清洗任务", "", "capture")
	if err != nil {
		t.Fatalf("CreateSessionInProject: %v", err)
	}
	parentSlot, err := mgr.getOrCreateSlot(parent.ID)
	if err != nil {
		t.Fatalf("getOrCreateSlot: %v", err)
	}
	uPayload, _ := json.Marshal(map[string]any{"text": "刚才飞书卡片一直卡在处理中没刷新"})
	_, _ = mgr.appendAndPublish(parentSlot, core.CanonicalEvent{
		SessionID: parent.ID, Type: core.EventUserMessage, SourceSurface: "web", Timestamp: time.Now().UTC(), Payload: uPayload,
	})
	aPayload, _ := json.Marshal(map[string]any{"delta": "看起来是飞书终态 PatchCard 未触发"})
	_, _ = mgr.appendAndPublish(parentSlot, core.CanonicalEvent{
		SessionID: parent.ID, Type: core.EventWorkerDelta, Worker: "capture", Timestamp: time.Now().UTC(), Payload: aPayload,
	})

	// 1. Unknown @mention must NOT trigger delegation.
	_, handled, clean, err := mgr.TryInlinePresetDelegate(ctx, parent.ID, "web", "@nobody 请看下", nil, "")
	if err != nil || handled || clean != "@nobody 请看下" {
		t.Fatalf("expected unknown @mention untouched, got handled=%v clean=%q err=%v", handled, clean, err)
	}

	// 2. Escaped `\@rsi` strips backslash and does NOT trigger delegation.
	_, handled, clean, err = mgr.TryInlinePresetDelegate(ctx, parent.ID, "web", `\@rsi 仅讨论`, nil, "")
	if err != nil || handled || clean != "@rsi 仅讨论" {
		t.Fatalf("expected escaped mention unescaped, got handled=%v clean=%q err=%v", handled, clean, err)
	}

	// 3. Bare `@rsi` triggers delegation, auto-discovers Axon repo, carries parent context, and inherits corp zone.
	dlg, handled, _, err := mgr.TryInlinePresetDelegate(ctx, parent.ID, "web", "@rsi", nil, "")
	if err != nil || !handled {
		t.Fatalf("TryInlinePresetDelegate(@rsi) failed: handled=%v err=%v", handled, err)
	}
	childSess, err := mgr.GetSession(ctx, dlg.ChildSessionID)
	if err != nil {
		t.Fatalf("GetSession(child): %v", err)
	}
	if childSess.ProjectID != axonProj.ID || childSess.RepoPath != axonRepo {
		t.Fatalf("expected @rsi child to auto-target Axon project (%s, %s), got (%s, %s)", axonProj.ID, axonRepo, childSess.ProjectID, childSess.RepoPath)
	}
	if childSess.Zone != "corp" {
		t.Fatalf("expected @rsi child from corp parent to inherit corp zone, got %q", childSess.Zone)
	}

	// Wait for child prompt delivery and verify parent conversation context was carried over.
	deadline := time.Now().Add(3 * time.Second)
	var childPrompt string
	for time.Now().Before(deadline) {
		cw.mu.Lock()
		childPrompt = cw.capturedPrompts[dlg.ChildSessionID]
		cw.mu.Unlock()
		if childPrompt != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, want := range []string{
		"主会话上下文快照",
		parent.ID,
		"刚才飞书卡片一直卡在处理中没刷新",
		"看起来是飞书终态 PatchCard 未触发",
		"events.jsonl",
		"Axon 运行时诊断路径",
	} {
		if !strings.Contains(childPrompt, want) {
			t.Fatalf("expected child prompt to contain %q, got:\n%s", want, childPrompt)
		}
	}

	// 4. Generic preset (`@review`) with no default repo inherits parent AcmeService repo.
	revDlg, handled, _, err := mgr.TryInlinePresetDelegate(ctx, parent.ID, "web", "@review 检查并发锁", nil, "")
	if err != nil || !handled {
		t.Fatalf("TryInlinePresetDelegate(@review) failed: handled=%v err=%v", handled, err)
	}
	revChild, err := mgr.GetSession(ctx, revDlg.ChildSessionID)
	if err != nil {
		t.Fatalf("GetSession(revChild): %v", err)
	}
	if revChild.ProjectID != bizProj.ID || revChild.RepoPath != bizRepo {
		t.Fatalf("expected @review child to inherit parent biz repo (%s, %s), got (%s, %s)", bizProj.ID, bizRepo, revChild.ProjectID, revChild.RepoPath)
	}

	// 5. Corp parent delegating to a preset targeting a `general` project with a personal engine
	//    MUST still be blocked under strict guardrail (ProjectZone must not downgrade corp parent).
	personalWorker := &captureWorker{name: "claude"}
	mgr.RegisterWorker(personalWorker)
	genProj, err := mgr.CreateProject(ctx, core.Project{
		Name:         "Personal Sandbox",
		RepoPath:     filepath.Join(dir, "personal-sandbox"),
		WorktreeMode: "direct",
		Zone:         routing.ZoneGeneral,
	})
	if err != nil {
		t.Fatalf("CreateProject(general): %v", err)
	}
	if err := os.MkdirAll(genProj.RepoPath, 0o755); err != nil {
		t.Fatalf("mkdir personal-sandbox: %v", err)
	}
	_, err = mgr.SaveAgentPreset(core.AgentPreset{
		ID:               "ext-helper",
		Name:             "外部助手",
		Worker:           "claude",
		DefaultProjectID: genProj.ID,
	})
	if err != nil {
		t.Fatalf("SaveAgentPreset(ext-helper): %v", err)
	}
	pol := routing.DefaultPolicy()
	pol.GuardrailMode = routing.GuardrailStrict
	pol.Engines = map[string]routing.EngineProfile{
		"claude": {Name: "claude", TrustTier: routing.TrustTierPersonal, Enabled: true},
	}
	if _, err := mgr.UpdateRoutingPolicy(ctx, pol); err != nil {
		t.Fatalf("UpdateRoutingPolicy: %v", err)
	}
	_, handled, _, blockErr := mgr.TryInlinePresetDelegate(ctx, parent.ID, "web", "@ext-helper 帮我看一下", nil, "")
	if !handled || blockErr == nil {
		t.Fatalf("expected corp parent -> general project personal engine to be blocked under strict guardrail, got handled=%v err=%v", handled, blockErr)
	}
}

func TestPresetContextNotClobberedByProjectInstructionsAndSwitch(t *testing.T) {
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
	cw1 := &captureWorker{name: "mock"}
	cw2 := &captureWorker{name: "mock2"}
	mgr.RegisterWorker(cw1)
	mgr.RegisterWorker(cw2)

	// Create a project that looks like an Axon repo AND has explicit project Instructions
	// (this used to pre-fill slot.handoff and silently drop FormatAgentPresetContext!).
	axonRepo := filepath.Join(dir, "axon-repo")
	if err := os.MkdirAll(filepath.Join(axonRepo, "cmd", "axond"), 0o755); err != nil {
		t.Fatalf("mkdir cmd/axond: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(axonRepo, "scripts"), 0o755); err != nil {
		t.Fatalf("mkdir scripts: %v", err)
	}
	if err := os.WriteFile(filepath.Join(axonRepo, "scripts", "rsi_release.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write rsi_release.sh: %v", err)
	}

	ctx := context.Background()
	proj, err := mgr.CreateProject(ctx, core.Project{
		Name:         "Axon 控制面",
		RepoPath:     axonRepo,
		WorktreeMode: "direct",
		Instructions: "严格遵循 A1-A6 架构红线。",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// 1. @rsi session auto-binds to Axon project with Instructions; Turn 1 must include BOTH @rsi and project context.
	rsiSess, err := mgr.CreateSessionWithOptions(ctx, core.CreateSessionOptions{
		Title:         "测试 RSI 上下文注入",
		WorkerName:    "mock",
		AgentPresetID: "rsi",
	})
	if err != nil {
		t.Fatalf("CreateSessionWithOptions(rsi): %v", err)
	}
	if rsiSess.ProjectID != proj.ID {
		t.Fatalf("expected rsi session to bind Axon project %q, got %q", proj.ID, rsiSess.ProjectID)
	}
	if err := mgr.SendPrompt(ctx, rsiSess.ID, "feishu", "加一个刷新按钮"); err != nil {
		t.Fatalf("SendPrompt(rsi): %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var rsiHandoff string
	for time.Now().Before(deadline) {
		cw1.mu.Lock()
		rsiHandoff = cw1.capturedHandoff
		cw1.mu.Unlock()
		if rsiHandoff != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	for _, want := range []string{
		"Axon 专家角色预设",
		"RSI 自进化工程师",
		"scripts/rsi_release.sh",
		"项目空间背景：Axon 控制面",
		"严格遵循 A1-A6 架构红线",
	} {
		if !strings.Contains(rsiHandoff, want) {
			t.Fatalf("expected RSI first-turn handoff to contain %q, got:\n%s", want, rsiHandoff)
		}
	}

	// 2. Read-only preset in a project with Instructions must preserve PermissionReadOnly BOTH on Turn 1 AND after SwitchWorker.
	cw1.mu.Lock()
	cw1.capturedHandoff = ""
	cw1.mu.Unlock()

	revSess, err := mgr.CreateSessionWithOptions(ctx, core.CreateSessionOptions{
		ProjectID:     proj.ID,
		Title:         "审查 MR",
		WorkerName:    "mock",
		AgentPresetID: "mr-reviewer",
	})
	if err != nil {
		t.Fatalf("CreateSessionWithOptions(mr-reviewer): %v", err)
	}
	if err := mgr.SendPrompt(ctx, revSess.ID, "web", "请审查 diff"); err != nil {
		t.Fatalf("SendPrompt(mr-reviewer): %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	var revHandoff string
	for time.Now().Before(deadline) {
		cw1.mu.Lock()
		revHandoff = cw1.capturedHandoff
		cw1.mu.Unlock()
		if revHandoff != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	for _, want := range []string{"mr-reviewer", "权限红线（只读模式）", "项目空间背景：Axon 控制面"} {
		if !strings.Contains(revHandoff, want) {
			t.Fatalf("expected mr-reviewer first-turn handoff to contain %q, got:\n%s", want, revHandoff)
		}
	}

	// Wait briefly for Turn 1 completion before switching engines.
	waitTurnDone := time.Now().Add(3 * time.Second)
	for time.Now().Before(waitTurnDone) {
		if !mgr.GetSessionRuntime(ctx, revSess.ID).Running {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	if err := mgr.SwitchWorker(ctx, revSess.ID, "mock2"); err != nil {
		t.Fatalf("SwitchWorker: %v", err)
	}
	if err := mgr.SendPrompt(ctx, revSess.ID, "web", "继续检查并发安全"); err != nil {
		t.Fatalf("SendPrompt after switch: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	var switchedHandoff string
	for time.Now().Before(deadline) {
		cw2.mu.Lock()
		switchedHandoff = cw2.capturedHandoff
		cw2.mu.Unlock()
		if switchedHandoff != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	for _, want := range []string{"mr-reviewer", "权限红线（只读模式）", "项目空间背景：Axon 控制面"} {
		if !strings.Contains(switchedHandoff, want) {
			t.Fatalf("expected post-switch handoff to preserve %q, got:\n%s", want, switchedHandoff)
		}
	}
}
