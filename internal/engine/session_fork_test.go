package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/store"
)

func TestForkSessionFullPartialAndAttachments(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		Store:       st,
		Bus:         core.NewEventBus(),
		Router:      core.NewRouter("mock", "default"),
		DataDir:     dir,
		DefaultZone: "default",
	})
	cw := &captureWorker{name: "mock"}
	mgr.RegisterWorker(cw)

	proj, err := mgr.CreateProject(ctx, core.Project{
		Name:         "Axon Fork Test",
		RepoPath:     dir,
		WorktreeMode: "direct",
		Instructions: "项目规则：保持最小改动。",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	src, err := mgr.CreateSessionWithOptions(ctx, core.CreateSessionOptions{
		ProjectID:     proj.ID,
		Title:         "重构会话引擎",
		WorkerName:    "mock",
		Model:         "mock-pro",
		ThinkingLevel: "high",
	})
	if err != nil {
		t.Fatalf("CreateSessionWithOptions: %v", err)
	}

	// Simulate an existing native worker session and two turns with an uploaded attachment.
	src.ActiveWorker.NativeSessionID = "native_src_999"
	src.IsSuper = true // Verify forked session never copies IsSuper singleton flag.
	if err := st.UpdateSession(ctx, src); err != nil {
		t.Fatalf("UpdateSession: %v", err)
	}

	att, err := mgr.SaveSessionAttachment(ctx, src.ID, "diagram.png", []byte("png-bytes-123"))
	if err != nil {
		t.Fatalf("SaveSessionAttachment: %v", err)
	}

	slot, err := mgr.getOrCreateSlot(src.ID)
	if err != nil {
		t.Fatalf("getOrCreateSlot: %v", err)
	}
	u1Payload, _ := json.Marshal(map[string]any{
		"text":        "第一轮：分析现有会话存储",
		"delivery_id": "cb_deliv_1",
		"attachments": []core.Attachment{att},
	})
	evU1, _ := slot.log.Append(core.CanonicalEvent{SessionID: src.ID, Type: core.EventUserMessage, SourceSurface: "web", Worker: "mock", Payload: u1Payload})
	_, _ = slot.log.Append(core.CanonicalEvent{SessionID: src.ID, Type: core.EventWorkerDelta, Worker: "mock", Payload: json.RawMessage(`{"delta":"第一轮回复："}`)})
	evA1, _ := slot.log.Append(core.CanonicalEvent{SessionID: src.ID, Type: core.EventWorkerDelta, Worker: "mock", Payload: json.RawMessage(`{"delta":"使用 SQLite + JSONL。"}`)})
	_, _ = slot.log.Append(core.CanonicalEvent{SessionID: src.ID, Type: core.EventApprovalRequested, Worker: "mock", Payload: json.RawMessage(`{"approval_id":"appr_1"}`)})
	_, _ = slot.log.Append(core.CanonicalEvent{SessionID: src.ID, Type: core.EventDecisionCard, Worker: "mock", Payload: json.RawMessage(`{"id":"dc_1","title":"待定决策","status":"pending"}`)})
	_, _ = slot.log.Append(core.CanonicalEvent{SessionID: src.ID, Type: core.EventUserMessage, SourceSurface: "web", Worker: "mock", Payload: json.RawMessage(`{"text":"第二轮：把存储改成 Redis"}`)})
	_, _ = slot.log.Append(core.CanonicalEvent{SessionID: src.ID, Type: core.EventWorkerDelta, Worker: "mock", Payload: json.RawMessage(`{"delta":"第二轮回复：不建议改 Redis。"}`)})

	// 1. Partial fork up to end of Turn 1 (evA1.Seq).
	partialFork, err := mgr.ForkSession(ctx, src.ID, core.ForkSessionOptions{
		UpToSeq: evA1.Seq,
	})
	if err != nil {
		t.Fatalf("ForkSession(partial): %v", err)
	}
	if partialFork.ID == src.ID {
		t.Fatalf("forked session must have a distinct ID")
	}
	if partialFork.ForkedFromSessionID != src.ID {
		t.Fatalf("ForkedFromSessionID=%q, want %q", partialFork.ForkedFromSessionID, src.ID)
	}
	if partialFork.ForkedAtSeq != evA1.Seq {
		t.Fatalf("ForkedAtSeq=%d, want %d", partialFork.ForkedAtSeq, evA1.Seq)
	}
	if partialFork.ParentSessionID != "" {
		t.Fatalf("forked session must not set ParentSessionID (delegation-only), got %q", partialFork.ParentSessionID)
	}
	if partialFork.IsSuper {
		t.Fatalf("forked session must never inherit IsSuper=true")
	}
	if partialFork.ActiveWorker.NativeSessionID != "" {
		t.Fatalf("forked session must clear NativeSessionID, got %q", partialFork.ActiveWorker.NativeSessionID)
	}
	if partialFork.ActiveWorker.Model != "mock-pro" || partialFork.ActiveWorker.ThinkingLevel != "high" {
		t.Fatalf("expected model/thinking inherited, got %+v", partialFork.ActiveWorker)
	}
	if partialFork.Title != "重构会话引擎 (Fork)" {
		t.Fatalf("unexpected default fork title: %q", partialFork.Title)
	}

	// Verify SQLite persistence round-trip of ForkedFromSessionID & ForkedAtSeq.
	reloaded, err := st.GetSession(ctx, partialFork.ID)
	if err != nil {
		t.Fatalf("GetSession(partialFork): %v", err)
	}
	if reloaded.ForkedFromSessionID != src.ID || reloaded.ForkedAtSeq != evA1.Seq {
		t.Fatalf("reloaded lineage mismatch: from=%q seq=%d", reloaded.ForkedFromSessionID, reloaded.ForkedAtSeq)
	}

	partialEvents, err := mgr.ReplayEvents(ctx, partialFork.ID, 0)
	if err != nil {
		t.Fatalf("ReplayEvents(partialFork): %v", err)
	}
	var copiedAttPath string
	for _, ev := range partialEvents {
		if strings.Contains(string(ev.Payload), "第二轮") {
			t.Fatalf("partial fork should not contain Turn 2 event: %s", string(ev.Payload))
		}
		if ev.Type == core.EventApprovalRequested {
			t.Fatalf("fork should not replay transient approval requests")
		}
		if ev.Type == core.EventUserMessage {
			var p map[string]any
			_ = json.Unmarshal(ev.Payload, &p)
			if _, hasDeliv := p["delivery_id"]; hasDeliv {
				t.Fatalf("forked user message must strip delivery_id")
			}
			var up struct {
				Attachments []core.Attachment `json:"attachments"`
			}
			_ = json.Unmarshal(ev.Payload, &up)
			if len(up.Attachments) == 1 {
				copiedAttPath = up.Attachments[0].Path
			}
		}
	}
	if copiedAttPath == "" || copiedAttPath == att.Path || !strings.Contains(copiedAttPath, partialFork.ID) {
		t.Fatalf("expected attachment cloned into forked session dir, got %q (src=%q)", copiedAttPath, att.Path)
	}
	_ = evU1

	// 2. Full fork (UpToSeq=0) includes Turn 2 and downgrades pending decision card.
	fullFork, err := mgr.ForkSession(ctx, src.ID, core.ForkSessionOptions{
		Title: "探索方案 B",
	})
	if err != nil {
		t.Fatalf("ForkSession(full): %v", err)
	}
	if fullFork.Title != "探索方案 B" || !fullFork.TitleLocked {
		t.Fatalf("expected custom title locked, got title=%q locked=%v", fullFork.Title, fullFork.TitleLocked)
	}
	fullEvents, err := mgr.ReplayEvents(ctx, fullFork.ID, 0)
	if err != nil {
		t.Fatalf("ReplayEvents(fullFork): %v", err)
	}
	sawTurn2 := false
	sawDismissedDecision := false
	for _, ev := range fullEvents {
		if strings.Contains(string(ev.Payload), "第二轮：把存储改成 Redis") {
			sawTurn2 = true
		}
		if ev.Type == core.EventDecisionCard && strings.Contains(string(ev.Payload), `"status":"dismissed"`) {
			sawDismissedDecision = true
		}
	}
	if !sawTurn2 {
		t.Fatalf("full fork missing Turn 2")
	}
	if !sawDismissedDecision {
		t.Fatalf("expected pending decision card downgraded to dismissed in fork")
	}

	// 3. Delete source session; forked session's copied attachment must remain intact on disk.
	if err := mgr.DeleteSession(ctx, src.ID); err != nil {
		t.Fatalf("DeleteSession(src): %v", err)
	}
	gotBytes, err := os.ReadFile(copiedAttPath)
	if err != nil || string(gotBytes) != "png-bytes-123" {
		t.Fatalf("forked attachment broken after deleting source session: err=%v data=%q", err, string(gotBytes))
	}

	// 4. First prompt in partialFork must inject both project instructions AND Turn 1 history (not Turn 2).
	if err := mgr.SendPrompt(ctx, partialFork.ID, "web", "请基于第一轮方案补充索引设计"); err != nil {
		t.Fatalf("SendPrompt(partialFork): %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var captured string
	for time.Now().Before(deadline) {
		cw.mu.Lock()
		captured = cw.capturedHandoff
		cw.mu.Unlock()
		if captured != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	for _, want := range []string{
		"项目规则：保持最小改动",
		"Axon Forked Conversation Context",
		"第一轮：分析现有会话存储",
		"使用 SQLite + JSONL。",
	} {
		if !strings.Contains(captured, want) {
			t.Fatalf("first-turn fork handoff missing %q:\n%s", want, captured)
		}
	}
	if strings.Contains(captured, "把存储改成 Redis") {
		t.Fatalf("partial fork handoff leaked post-fork Turn 2:\n%s", captured)
	}
}

func TestForkSessionPendingHandoffSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr1 := NewManager(Options{
		Store:       st,
		Bus:         core.NewEventBus(),
		Router:      core.NewRouter("mock", "default"),
		DataDir:     dir,
		DefaultZone: "default",
	})
	mgr1.RegisterWorker(&captureWorker{name: "mock"})

	src, err := mgr1.CreateSession(ctx, "重启前对话", "", "mock")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	slot, _ := mgr1.getOrCreateSlot(src.ID)
	_, _ = slot.log.Append(core.CanonicalEvent{SessionID: src.ID, Type: core.EventUserMessage, Payload: json.RawMessage(`{"text":"记住暗号 ALPHA-42"}`)})
	_, _ = slot.log.Append(core.CanonicalEvent{SessionID: src.ID, Type: core.EventWorkerDelta, Payload: json.RawMessage(`{"delta":"已记住暗号 ALPHA-42。"}`)})

	forked, err := mgr1.ForkSession(ctx, src.ID, core.ForkSessionOptions{})
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}

	// Simulate axond restart before the user sends any message in the forked session.
	mgr2 := NewManager(Options{
		Store:       st,
		Bus:         core.NewEventBus(),
		Router:      core.NewRouter("mock", "default"),
		DataDir:     dir,
		DefaultZone: "default",
	})
	cw2 := &captureWorker{name: "mock"}
	mgr2.RegisterWorker(cw2)

	if err := mgr2.SendPrompt(ctx, forked.ID, "web", "刚才的暗号是什么？"); err != nil {
		t.Fatalf("SendPrompt after restart: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var captured string
	for time.Now().Before(deadline) {
		cw2.mu.Lock()
		captured = cw2.capturedHandoff
		cw2.mu.Unlock()
		if captured != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !strings.Contains(captured, "ALPHA-42") {
		t.Fatalf("expected persisted pending fork handoff to survive restart, got:\n%s", captured)
	}
	if _, stillPending := core.ReadPendingHandoffFile(filepath.Join(dir, "sessions", forked.ID)); stillPending {
		t.Fatalf("expected pending_handoff.md to be cleared after worker start")
	}
}

func TestForkSessionRespectsComplianceBlock(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	policy := routing.DefaultPolicy()
	policy.GuardrailMode = routing.GuardrailStrict
	policy.DefaultCorpEngine = "pi"
	policy.Engines = map[string]routing.EngineProfile{
		"pi":    {Name: "pi", TrustTier: routing.TrustTierCorp, Enabled: true},
		"codex": {Name: "codex", TrustTier: routing.TrustTierPersonal, Enabled: true},
	}

	mgr := NewManager(Options{
		Store:         st,
		Bus:           core.NewEventBus(),
		Router:        core.NewRouter("pi", routing.ZoneCorp),
		DataDir:       dir,
		DefaultZone:   routing.ZoneCorp,
		RoutingPolicy: policy,
	})
	mgr.RegisterWorker(&captureWorker{name: "pi"})
	mgr.RegisterWorker(&captureWorker{name: "codex"})

	src, err := mgr.CreateSession(ctx, "内部合规项目", "", "pi")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if _, err := mgr.ForkSession(ctx, src.ID, core.ForkSessionOptions{WorkerName: "codex"}); err == nil {
		t.Fatalf("expected strict compliance routing to block forking corp session to external worker")
	}

	// Also verify strict keyword rule blocks forking a general session whose history hits a corp keyword.
	kwPolicy := routing.DefaultPolicy()
	kwPolicy.GuardrailMode = routing.GuardrailWarn
	kwPolicy.DefaultCorpEngine = "pi"
	kwPolicy.Engines = map[string]routing.EngineProfile{
		"pi":    {Name: "pi", TrustTier: routing.TrustTierCorp, Enabled: true},
		"codex": {Name: "codex", TrustTier: routing.TrustTierPersonal, Enabled: true},
	}
	kwPolicy.QuickRules = []routing.QuickRule{
		{
			ID:              "rule-secret",
			Name:            "Block corp secret keyword",
			MatchKeywords:   []string{"INTERNAL_SECRET_TOKEN"},
			TargetZone:      routing.ZoneCorp,
			PreferredEngine: "pi",
			StrictLock:      true,
		},
	}
	mgrKW := NewManager(Options{
		Store:         st,
		Bus:           core.NewEventBus(),
		Router:        core.NewRouter("pi", routing.ZoneGeneral),
		DataDir:       dir,
		DefaultZone:   routing.ZoneGeneral,
		RoutingPolicy: kwPolicy,
	})
	mgrKW.RegisterWorker(&captureWorker{name: "pi"})
	mgrKW.RegisterWorker(&captureWorker{name: "codex"})

	genSrc, err := mgrKW.CreateSession(ctx, "普通会话含敏感词", "", "pi")
	if err != nil {
		t.Fatalf("CreateSession(general): %v", err)
	}
	genSlot, _ := mgrKW.getOrCreateSlot(genSrc.ID)
	_, _ = genSlot.log.Append(core.CanonicalEvent{
		SessionID: genSrc.ID,
		Type:      core.EventUserMessage,
		Payload:   json.RawMessage(`{"text":"排查 INTERNAL_SECRET_TOKEN 配置"}`),
	})

	if _, err := mgrKW.ForkSession(ctx, genSrc.ID, core.ForkSessionOptions{WorkerName: "codex"}); err == nil {
		t.Fatalf("expected strict keyword compliance rule to block forking sensitive history to personal worker")
	}
}
