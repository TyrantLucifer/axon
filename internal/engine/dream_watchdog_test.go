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
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/worker"
	"github.com/TyrantLucifer/axon/internal/worker/mock"
)

type fakeSkillWriter struct {
	saved map[string]string
}

func (f *fakeSkillWriter) ListSkillNames() []string { return []string{"existing-skill"} }
func (f *fakeSkillWriter) SaveSkillContent(name, _, content string) error {
	if f.saved == nil {
		f.saved = map[string]string{}
	}
	f.saved[name] = content
	return nil
}

func TestDreamConsolidatesMemoryAndSkillProposalAccept(t *testing.T) {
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
	sw := &fakeSkillWriter{}
	mgr.SetSkillWriter(sw)
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, _, _ string) (string, error) {
		return `{
			"summary": "回顾了 1 条 OrderService 排查会话，沉淀了代理绕过规范并草拟排查 Skill。",
			"highlights": ["定位内网代理超时", "提炼 OrderService 排查 SOP"],
			"memories": [{"topic": "devbox-proxy", "content": "内网 .internal.example 必须配置在 NO_PROXY 中"}],
			"skill_proposals": [{
				"skill_name": "OrderService Debug SOP",
				"action": "create",
				"title": "沉淀 OrderService 故障排查 SOP",
				"rationale": "多次排查任务超时与分片超限，步骤高度重复",
				"description": "排查 OrderService 故障失败时触发",
				"content": "# OrderService Debug SOP\n\n1. 先检查分片大小\n2. 再查 NO_PROXY"
			}]
		}`, nil
	}

	sess, err := mgr.CreateSession(ctx, "OrderService 故障排查", "", "mock")
	if err != nil {
		t.Fatal(err)
	}
	slot, _ := mgr.getOrCreateSlot(sess.ID)
	_, _ = slot.log.Append(core.CanonicalEvent{
		SessionID: sess.ID, Type: core.EventUserMessage,
		Payload: json.RawMessage(`{"text":"先查一下是不是代理超时了"}`),
	})

	run, err := mgr.RunDream(ctx, "manual", 24)
	if err != nil {
		t.Fatalf("RunDream failed: %v", err)
	}
	if run.Status != "completed" || run.MemoriesWritten != 1 || run.ProposalsCreated != 1 {
		t.Fatalf("unexpected dream run: %+v", run)
	}

	// Verify memory written into Vault.
	mems, err := vault.List(ctx, 10)
	if err != nil || len(mems) != 1 || mems[0].Topic != "devbox-proxy" {
		t.Fatalf("expected memory persisted to vault, got %+v err=%v", mems, err)
	}

	// Verify Skill proposal stored with sanitized kebab-case slug and adoptable.
	ov, err := mgr.GetDreamOverview(ctx)
	if err != nil || len(ov.Proposals) != 1 {
		t.Fatalf("expected 1 proposal in overview, got %+v err=%v", ov, err)
	}
	prop := ov.Proposals[0]
	if prop.SkillName != "orderservice-debug-sop" || prop.Status != "pending" {
		t.Fatalf("unexpected proposal: %+v", prop)
	}

	accepted, err := mgr.AcceptSkillProposal(ctx, prop.ID, "")
	if err != nil || accepted.Status != "accepted" {
		t.Fatalf("AcceptSkillProposal failed: %+v err=%v", accepted, err)
	}
	if !strings.Contains(sw.saved["orderservice-debug-sop"], "NO_PROXY") {
		t.Fatalf("expected skill content written via SkillWriter, got %+v", sw.saved)
	}
}

func TestWatchdogExponentialBackoffAndStallDetection(t *testing.T) {
	base := 12 * time.Minute
	if watchdogStallThreshold(base, 0) != 12*time.Minute {
		t.Fatalf("expected 12m first threshold")
	}
	if watchdogStallThreshold(base, 1) != 30*time.Minute {
		t.Fatalf("expected 30m second threshold")
	}
	if watchdogStallThreshold(base, 2) != 60*time.Minute {
		t.Fatalf("expected 60m third threshold")
	}

	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir:  tmp,
		Store:    st,
		Bus:      core.NewEventBus(),
		Router:   core.NewRouter("mock", "mock"),
		Watchdog: core.WatchdogConfig{Enabled: true, StallMinutes: 10, NotifyFeishu: false},
	})
	mgr.RegisterWorker(mock.New())
	sess, err := mgr.CreateSession(ctx, "长任务测试", "", "mock")
	if err != nil {
		t.Fatal(err)
	}
	slot, _ := mgr.getOrCreateSlot(sess.ID)
	now := time.Now()
	slot.mu.Lock()
	slot.running = true
	slot.adapter = "codex"
	slot.phase = "tool_running"
	slot.activeTool = "run_command"
	slot.startedAt = now.Add(-15 * time.Minute)
	slot.lastActivity = now.Add(-13 * time.Minute)
	slot.mu.Unlock()

	alerts := mgr.checkStalledWorkersAt(ctx, now)
	if len(alerts) != 1 || alerts[0].SessionID != sess.ID || alerts[0].AlertCount != 1 {
		t.Fatalf("expected 1 stall alert, got %+v", alerts)
	}
	rt := mgr.GetSessionRuntime(ctx, sess.ID)
	if !rt.Stalled || !strings.Contains(rt.StallDiagnosis, "run_command") {
		t.Fatalf("expected runtime state flagged as stalled, got %+v", rt)
	}
	// Second check 1 minute later must respect 2.5x backoff (25m) and NOT re-fire!
	if again := mgr.checkStalledWorkersAt(ctx, now.Add(time.Minute)); len(again) != 0 {
		t.Fatalf("expected backoff to suppress immediate repeat alert, got %+v", again)
	}
}

type scriptWorkerHandle struct {
	events chan core.CanonicalEvent
}

func (h *scriptWorkerHandle) Prompt(context.Context, worker.PromptInput) error { return nil }
func (h *scriptWorkerHandle) RespondApproval(context.Context, string, core.ApprovalDecision) error {
	return nil
}
func (h *scriptWorkerHandle) Cancel(context.Context) error       { return nil }
func (h *scriptWorkerHandle) NativeSessionID() string            { return "" }
func (h *scriptWorkerHandle) Events() <-chan core.CanonicalEvent { return h.events }
func (h *scriptWorkerHandle) Close() error                       { return nil }

func TestSubagentActivityRefreshesParentWatchdogAndSuppressesSilenceHeartbeat(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir:  tmp,
		Store:    st,
		Bus:      core.NewEventBus(),
		Router:   core.NewRouter("mock", "mock"),
		Watchdog: core.WatchdogConfig{Enabled: true, StallMinutes: 10, NotifyFeishu: false},
	})
	defer mgr.Close()
	mgr.RegisterWorker(mock.New())

	sess, err := mgr.CreateSession(ctx, "多引擎子任务保活测试", "", "mock")
	if err != nil {
		t.Fatal(err)
	}
	slot, err := mgr.getOrCreateSlot(sess.ID)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	h := &scriptWorkerHandle{events: make(chan core.CanonicalEvent, 16)}
	slot.mu.Lock()
	slot.running = true
	slot.handle = h
	slot.adapter = "codex"
	slot.phase = "responding"
	slot.startedAt = now.Add(-15 * time.Minute)
	slot.lastActivity = now.Add(-13 * time.Minute)
	slot.stalled = true
	slot.stallAlerts = 1
	slot.stallDiagnosis = "stale"
	slot.mu.Unlock()

	// 1. Managed subagent progress (e.g. axon_invoke_agent wait=true on codex/claude/agy)
	// must refresh parent lastActivity, clear stalled state, and prevent Watchdog false alerts.
	mgr.emitManagedSubagentLifecycle(ctx, core.DelegationTask{
		ID:              "dlg_keepalive_1",
		ParentSessionID: sess.ID,
		ChildSessionID:  "sess_child_keepalive",
		PresetName:      "MR 审查官",
		Worker:          "codex",
		Status:          "running",
		CreatedAt:       now.Add(-2 * time.Minute),
	}, "运行单测", 3, 12, true)

	if alerts := mgr.checkStalledWorkersAt(ctx, time.Now().UTC()); len(alerts) != 0 {
		t.Fatalf("expected managed subagent progress to prevent watchdog alert, got %+v", alerts)
	}
	slot.mu.Lock()
	if slot.stalled || slot.stallAlerts != 0 || slot.lastSubagentActivity.IsZero() {
		slot.mu.Unlock()
		t.Fatalf("expected stalled flags cleared and lastSubagentActivity recorded")
	}
	// Age lastActivity again to verify native EventSubagentEvent + heartbeat suppression in pump.
	slot.lastActivity = now.Add(-13 * time.Minute)
	slot.lastSubagentActivity = time.Time{}
	slot.mu.Unlock()

	go mgr.pumpWorkerEvents(sess.ID, "codex", slot, h)

	// 2. Native EventSubagentEvent refreshes lastActivity and suppresses noisy CLI silence heartbeat.
	innerPayload, _ := json.Marshal(core.SubagentInnerEventPayload{
		RunID:     "codex_sub_1",
		NativeID:  "thr_child_1",
		Engine:    "codex",
		InnerType: core.EventWorkerToolCall,
		Payload:   json.RawMessage(`{"tool":"run_command","summary":"go test"}`),
	})
	h.events <- core.CanonicalEvent{Type: core.EventSubagentEvent, Payload: innerPayload}
	h.events <- core.CanonicalEvent{
		Type:    core.EventSystemNotice,
		Payload: json.RawMessage(`{"message":"后台仍在运行（已静默 95s 无新事件；可能在执行耗时命令或等待子任务，可稍候或发送 /stop 中断）"}`),
	}
	// Terminal notice must NEVER be suppressed.
	h.events <- core.CanonicalEvent{
		Type:    core.EventSystemNotice,
		Payload: json.RawMessage(`{"message":"turn completed","outcome":"completed"}`),
	}
	close(h.events)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		slot.mu.Lock()
		running := slot.running
		slot.mu.Unlock()
		if !running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	replayed, err := mgr.ReplayEvents(ctx, sess.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	sawTerminal := false
	for _, ev := range replayed {
		if ev.Type == core.EventSystemNotice && strings.Contains(string(ev.Payload), "后台仍在运行（已静默 95s") {
			t.Fatalf("expected redundant CLI silence heartbeat to be suppressed during active subagent progress")
		}
		if ev.Type == core.EventSystemNotice && strings.Contains(string(ev.Payload), `"outcome":"completed"`) {
			sawTerminal = true
		}
	}
	if !sawTerminal {
		t.Fatalf("expected terminal completion notice to be preserved")
	}

	// 3. Verify silence heartbeat helper strictly matches only non-terminal silence notices.
	if !isWorkerSilenceHeartbeatNotice(json.RawMessage(`{"message":"后台仍在运行（已静默 120s 无新事件；...）"}`)) {
		t.Fatalf("expected silence heartbeat notice to match")
	}
	if isWorkerSilenceHeartbeatNotice(json.RawMessage(`{"message":"后台仍在运行（已静默 120s）","outcome":"failed"}`)) {
		t.Fatalf("terminal notice must never match silence heartbeat filter")
	}
}
