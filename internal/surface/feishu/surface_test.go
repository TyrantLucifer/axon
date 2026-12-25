package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/surface"
)

type fakeReplyCall struct {
	identity  string
	messageID string
	text      string
	inThread  bool
}

type fakeMessenger struct {
	mu         sync.Mutex
	replies    []string
	replyCalls []fakeReplyCall
	sent       []string
}

func (f *fakeMessenger) SendText(_ context.Context, _, _, _, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, text)
	return "om_sent", nil
}

func (f *fakeMessenger) ReplyText(_ context.Context, identity, msgID, text string, inThread bool) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies = append(f.replies, text)
	f.replyCalls = append(f.replyCalls, fakeReplyCall{identity: identity, messageID: msgID, text: text, inThread: inThread})
	return "om_reply", nil
}

func (f *fakeMessenger) ConsumeIMMessages(ctx context.Context, _ string, _ func(lark.MessageEvent)) error {
	<-ctx.Done()
	return ctx.Err()
}

type fakeCtrl struct {
	bus                *core.EventBus
	sessions           map[string]core.Session
	prompts            []string
	lastRequestID      string
	lastPublicGroup    bool
	nextSeq            int
	dispatches         []string
	running            bool
	queue              []surface.QueuedPrompt
	promoted           []string
	decisions          map[string]core.DecisionCard
	pickedDecisions    []string
	dismissedDecisions []string
}

func (f *fakeCtrl) ListSessions(_ context.Context) ([]core.Session, error) {
	var out []core.Session
	for _, s := range f.sessions {
		out = append(out, s)
	}
	return out, nil
}
func (f *fakeCtrl) GetSession(_ context.Context, id string) (core.Session, error) {
	return f.sessions[id], nil
}
func (f *fakeCtrl) CreateSession(_ context.Context, title, _, workerName string) (core.Session, error) {
	if workerName == "" {
		workerName = "pi"
	}
	f.nextSeq++
	id := "sess_f1"
	if f.nextSeq > 1 {
		id = fmt.Sprintf("sess_f%d", f.nextSeq)
	}
	s := core.Session{ID: id, Title: title, Status: core.SessionIdle, ActiveWorker: core.WorkerBinding{AdapterName: workerName}}
	f.sessions[s.ID] = s
	return s, nil
}
func (f *fakeCtrl) SendPrompt(ctx context.Context, sessionID, _, text string) error {
	f.lastRequestID = core.PromptRequestIDFromContext(ctx)
	f.lastPublicGroup = core.PromptIsPublicGroupFromContext(ctx)
	f.prompts = append(f.prompts, sessionID+":"+text)
	f.bus.Publish(core.CanonicalEvent{
		Seq: 1, SessionID: sessionID, Type: core.EventWorkerToolCall, Worker: "pi",
		Payload: json.RawMessage(`{"call_id":"c1","category":"command","title":"执行命令","command":"git status"}`),
	})
	f.bus.Publish(core.CanonicalEvent{
		Seq: 2, SessionID: sessionID, Type: core.EventWorkerToolResult, Worker: "pi",
		Payload: json.RawMessage(`{"call_id":"c1","status":"completed","exit_code":0,"duration_ms":42}`),
	})
	f.bus.Publish(core.CanonicalEvent{
		Seq: 3, SessionID: sessionID, Type: core.EventWorkerDelta, Worker: "pi",
		Payload: json.RawMessage(`{"delta":"fixed!"}`),
	})
	f.bus.Publish(core.CanonicalEvent{
		Seq: 4, SessionID: sessionID, Type: core.EventSystemNotice, Worker: "pi",
		Payload: json.RawMessage(`{"message":"turn completed"}`),
	})
	return nil
}
func (f *fakeCtrl) ListProjects(_ context.Context) ([]core.Project, error) { return nil, nil }
func (f *fakeCtrl) GetProject(_ context.Context, _ string) (core.Project, error) {
	return core.Project{}, nil
}
func (f *fakeCtrl) CreateProject(_ context.Context, p core.Project) (core.Project, error) {
	return p, nil
}
func (f *fakeCtrl) UpdateProject(_ context.Context, p core.Project) (core.Project, error) {
	return p, nil
}
func (f *fakeCtrl) DeleteProject(_ context.Context, _ string) error { return nil }
func (f *fakeCtrl) ImportProjectContext(_ context.Context, _ string) (surface.ProjectContextDraft, error) {
	return surface.ProjectContextDraft{}, nil
}
func (f *fakeCtrl) CreateSessionInProject(ctx context.Context, _, title, repoPath, workerName string) (core.Session, error) {
	return f.CreateSession(ctx, title, repoPath, workerName)
}
func (f *fakeCtrl) AssignSessionProject(_ context.Context, id, _ string) (core.Session, error) {
	return f.sessions[id], nil
}
func (f *fakeCtrl) SendPromptWithMode(ctx context.Context, sessionID, surfaceName, text, mode string) (bool, error) {
	f.lastRequestID = core.PromptRequestIDFromContext(ctx)
	f.lastPublicGroup = core.PromptIsPublicGroupFromContext(ctx)
	if f.running && mode == "queue" {
		qid := fmt.Sprintf("q_%d", len(f.queue)+1)
		f.queue = append(f.queue, surface.QueuedPrompt{ID: qid, Text: text, Surface: surfaceName})
		return true, nil
	}
	return false, f.SendPrompt(ctx, sessionID, surfaceName, text)
}
func (f *fakeCtrl) CancelTurn(_ context.Context, _ string) error { return nil }
func (f *fakeCtrl) RemoveQueuedPrompt(_ context.Context, _, qid string) error {
	for i, q := range f.queue {
		if q.ID == qid {
			f.queue = append(f.queue[:i], f.queue[i+1:]...)
			return nil
		}
	}
	return nil
}
func (f *fakeCtrl) PromoteQueuedPrompt(_ context.Context, sessionID, qid string) error {
	f.promoted = append(f.promoted, sessionID+":"+qid)
	return nil
}
func (f *fakeCtrl) GetSessionRuntime(_ context.Context, _ string) surface.SessionRuntimeState {
	return surface.SessionRuntimeState{Running: f.running, Queue: append([]surface.QueuedPrompt(nil), f.queue...)}
}
func (f *fakeCtrl) UpdateSessionWorkerConfig(_ context.Context, id, model, thinking string) (core.Session, error) {
	s := f.sessions[id]
	s.ActiveWorker.Model = model
	s.ActiveWorker.ThinkingLevel = thinking
	f.sessions[id] = s
	return s, nil
}
func (f *fakeCtrl) SwitchWorker(_ context.Context, _, _ string) error { return nil }
func (f *fakeCtrl) DeleteSession(_ context.Context, id string) error {
	delete(f.sessions, id)
	return nil
}
func (f *fakeCtrl) ResolveApproval(_ context.Context, _, _ string, _ core.ApprovalDecision) error {
	return nil
}
func (f *fakeCtrl) ReplayEvents(_ context.Context, _ string, _ uint64) ([]core.CanonicalEvent, error) {
	return nil, nil
}
func (f *fakeCtrl) GetDiff(_ context.Context, _ string) (core.DiffSnapshot, error) {
	return core.DiffSnapshot{}, nil
}
func (f *fakeCtrl) PrepareNativeHandoff(_ context.Context, _ string) (surface.NativeHandoff, error) {
	return surface.NativeHandoff{}, nil
}
func (f *fakeCtrl) ListInbox(_ context.Context) ([]core.InboxItem, error) { return nil, nil }
func (f *fakeCtrl) DismissInbox(_ context.Context, _ string) error        { return nil }
func (f *fakeCtrl) DispatchInbox(_ context.Context, _, _, _ string) (core.Session, error) {
	return core.Session{}, nil
}
func (f *fakeCtrl) ListExternalSessions(_ context.Context, _ int, _ string) ([]surface.ExternalSession, error) {
	return nil, nil
}
func (f *fakeCtrl) AdoptExternalSession(_ context.Context, _, _, _ string) (core.Session, error) {
	return core.Session{}, nil
}
func (f *fakeCtrl) AdoptExternalSessionsBatch(_ context.Context, _ []surface.AdoptExternalItem, _ string) (surface.BatchAdoptResult, error) {
	return surface.BatchAdoptResult{}, nil
}
func (f *fakeCtrl) UploadExternalSessions(_ context.Context, _, _ string, _ []surface.UploadedExternalFile, _ bool, _ string) (surface.UploadExternalResult, error) {
	return surface.UploadExternalResult{}, nil
}
func (f *fakeCtrl) ExternalManifest(_ context.Context, _ string) (map[string]int64, error) {
	return map[string]int64{}, nil
}
func (f *fakeCtrl) IndexExternalHistory(_ context.Context, _ int) (int, error) { return 0, nil }
func (f *fakeCtrl) ListMemory(_ context.Context, _ string) ([]surface.MemoryNote, error) {
	return nil, nil
}
func (f *fakeCtrl) UpsertMemory(_ context.Context, _, _ string) error { return nil }
func (f *fakeCtrl) ListWorkers() []surface.WorkerInfo                 { return nil }
func (f *fakeCtrl) PickDecisionCard(ctx context.Context, cardID, optionLabel, customNote, _ string, _ bool) (core.DecisionCard, error) {
	f.lastRequestID = core.PromptRequestIDFromContext(ctx)
	c := f.decisions[cardID]
	if c.ID == "" {
		c = core.DecisionCard{ID: cardID, Title: "默认决策"}
	}
	if optionLabel != "" {
		c.State = core.DecisionStatePicked
		c.PickedOption = optionLabel
		c.PickedNote = customNote
	} else {
		c.State = core.DecisionStateCustom
		c.PickedNote = customNote
	}
	if f.decisions == nil {
		f.decisions = make(map[string]core.DecisionCard)
	}
	f.decisions[cardID] = c
	f.pickedDecisions = append(f.pickedDecisions, cardID+":"+optionLabel+":"+customNote)
	return c, nil
}
func (f *fakeCtrl) DismissDecisionCard(_ context.Context, cardID string) (core.DecisionCard, error) {
	c := f.decisions[cardID]
	if c.ID == "" {
		c = core.DecisionCard{ID: cardID, Title: "默认决策"}
	}
	c.State = core.DecisionStateDismissed
	if f.decisions == nil {
		f.decisions = make(map[string]core.DecisionCard)
	}
	f.decisions[cardID] = c
	f.dismissedDecisions = append(f.dismissedDecisions, cardID)
	return c, nil
}

func TestFeishuSurfaceNewPromptAndForwardReply(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bus := core.NewEventBus()
	msg := &fakeMessenger{}
	ctrl := &fakeCtrl{bus: bus, sessions: make(map[string]core.Session)}
	surf := NewSurface(msg, "ou_owner")

	if err := surf.Start(ctx, bus, ctrl); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID: "oc_1", ChatType: "p2p", SenderID: "ou_owner", MessageID: "om_1", Content: "/new --worker pi Investigate timeout",
	})
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID: "oc_1", ChatType: "p2p", SenderID: "ou_owner", RootID: "om_1", MessageID: "om_2", Content: "check auth.go",
	})

	time.Sleep(100 * time.Millisecond)

	msg.mu.Lock()
	defer msg.mu.Unlock()
	joined := strings.Join(msg.replies, "\n")
	if !strings.Contains(joined, "sess_f1") || !strings.Contains(joined, "fixed!") {
		t.Fatalf("expected bound confirmation and forwarded reply, got: %v", msg.replies)
	}
}

type fakeInteractiveMessenger struct {
	fakeMessenger
	sentCards        []map[string]any
	repliedCards     []map[string]any
	repliedCardTo    []string
	patchedCards     []map[string]any
	patchedCardIDs   []string
	replyCardCounter int
}

func (f *fakeInteractiveMessenger) SendCard(_ context.Context, _, _, _ string, card map[string]any) (string, error) {
	f.mu.Lock()
	f.sentCards = append(f.sentCards, card)
	f.mu.Unlock()
	return "om_card_sent", nil
}
func (f *fakeInteractiveMessenger) ReplyCard(_ context.Context, _, messageID string, card map[string]any, _ bool) (string, error) {
	f.mu.Lock()
	f.replyCardCounter++
	id := fmt.Sprintf("om_card_reply_%d", f.replyCardCounter)
	if f.replyCardCounter == 1 {
		id = "om_card_reply"
	}
	f.repliedCards = append(f.repliedCards, card)
	f.repliedCardTo = append(f.repliedCardTo, messageID)
	f.mu.Unlock()
	return id, nil
}
func (f *fakeInteractiveMessenger) PatchCard(_ context.Context, messageID string, card map[string]any) error {
	f.mu.Lock()
	f.patchedCards = append(f.patchedCards, card)
	f.patchedCardIDs = append(f.patchedCardIDs, messageID)
	f.mu.Unlock()
	return nil
}
func (f *fakeInteractiveMessenger) ConsumeBotEvents(ctx context.Context, _ lark.BotEventHandlers) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestFeishuMasterControlPlaneCardsAndLiveThinking(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bus := core.NewEventBus()
	msg := &fakeInteractiveMessenger{}
	ctrl := &fakeCtrl{
		bus: bus,
		sessions: map[string]core.Session{
			"sess_web_1": {
				ID:           "sess_web_1",
				Title:        "排查 pipeline 超时",
				Status:       core.SessionIdle,
				ActiveWorker: core.WorkerBinding{AdapterName: "codex"},
				UpdatedAt:    time.Now(),
			},
		},
	}
	surf := NewSurface(msg, "ou_owner")
	if err := surf.Start(ctx, bus, ctrl); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// 1. Bot custom menu click opens Sessions Hub Card 2.0
	surf.HandleBotMenu(ctx, lark.BotMenuEvent{EventKey: "axon_sessions", OperatorOpenID: "ou_owner"})
	msg.mu.Lock()
	if len(msg.sentCards) != 1 || msg.sentCards[0]["schema"] != "2.0" {
		t.Fatalf("expected Card 2.0 sessions card from bot menu, got %+v", msg.sentCards)
	}
	msg.mu.Unlock()

	// 2. Clicking "继续" resumes that exact session in Feishu
	res := surf.HandleCardAction(ctx, lark.CardActionEvent{
		OperatorOpenID: "ou_owner",
		ChatID:         "oc_dm_1",
		Value:          map[string]any{"action": "resume_session", "session_id": "sess_web_1"},
	})
	if res == nil || res.ToastType != "success" || res.Card == nil {
		t.Fatalf("expected success toast & resumed card, got %+v", res)
	}

	// 3. Sending a prompt spawns a live Thinking/Tool Streaming Card and patches it with tool steps + final answer
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID:    "oc_dm_1",
		ChatType:  "p2p",
		MessageID: "om_u1",
		SenderID:  "ou_owner",
		Content:   "继续排查",
	})
	time.Sleep(150 * time.Millisecond)

	msg.mu.Lock()
	defer msg.mu.Unlock()
	if len(msg.repliedCards) == 0 {
		t.Fatalf("expected immediate live streaming card reply")
	}
	if len(msg.patchedCards) == 0 {
		t.Fatalf("expected final patched card on turn completion")
	}
	raw, _ := json.Marshal(msg.patchedCards[len(msg.patchedCards)-1])
	if !strings.Contains(string(raw), "collapsible_panel") || !strings.Contains(string(raw), "fixed!") {
		t.Fatalf("expected collapsible thinking panel and final answer in patched card, got %s", string(raw))
	}
}

func TestFeishuBindingsPersistAndMobileCardLayout(t *testing.T) {
	bindPath := t.TempDir() + "/feishu_bindings.json"
	s1 := NewSurface(&fakeMessenger{}, "ou_owner")
	s1.SetBindingsFile(bindPath)
	s1.bind("oc_dm_9", "om_root", "ou_owner", "sess_persist_1")

	// Restart a fresh Surface reading the persisted bindings file.
	s2 := NewSurface(&fakeMessenger{}, "ou_owner")
	s2.SetBindingsFile(bindPath)
	if got := s2.resolveBoundSession("oc_dm_9", "", "ou_owner"); got != "sess_persist_1" {
		t.Fatalf("expected persisted binding sess_persist_1, got %q", got)
	}

	// Verify mobile-friendly flow button layout + inline image block in live card.
	st := &liveTurnState{
		SessionID:    "sess_persist_1",
		SessionTitle: "手机端测试",
		WorkerName:   "codex",
		StartedAt:    time.Now(),
		FinishedAt:   time.Now(),
		Status:       "completed",
		Images:       []turnMediaImage{{ImageKey: "img_v3_test", Title: "cat.png", Path: "/tmp/cat.png"}},
	}
	st.AnswerBuf.WriteString("已生成图片")
	card := buildLiveTurnCard(st)
	raw, _ := json.Marshal(card)
	s := string(raw)
	if !strings.Contains(s, `"flex_mode":"flow"`) {
		t.Fatalf("expected flow flex_mode for mobile card buttons, got %s", s)
	}
	if !strings.Contains(s, `"img_key":"img_v3_test"`) {
		t.Fatalf("expected embedded img_key in card, got %s", s)
	}
}

func TestFeishuTopicConcurrentRoutingAndSQLitePersistence(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(t.TempDir() + "/axon.db")
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	defer st.Close()

	// Register a Workspace Topic Group in SQLite.
	_, err = st.UpsertFeishuWorkspace(ctx, core.FeishuWorkspace{
		ChatID:      "oc_ws_main",
		Name:        "Axon · 并发工作台",
		ProjectID:   "",
		ChatMode:    "topic",
		OwnerOpenID: "ou_owner",
	})
	if err != nil {
		t.Fatalf("upsert workspace: %v", err)
	}

	bus := core.NewEventBus()
	msg := &fakeInteractiveMessenger{}
	ctrl := &fakeCtrl{bus: bus, sessions: map[string]core.Session{}}
	surf := NewSurface(msg, "ou_owner")
	surf.SetBindingStore(st)
	if err := surf.Start(ctx, bus, ctrl); err != nil {
		t.Fatalf("start: %v", err)
	}

	// 1. Two top-level topics in the Workspace Topic Group must spawn 2 distinct concurrent sessions!
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID: "oc_ws_main", ChatType: "group", MessageID: "om_topic_1", SenderID: "ou_owner", Content: "@codex 任务一：排查超时",
	})
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID: "oc_ws_main", ChatType: "group", MessageID: "om_topic_2", SenderID: "ou_owner", Content: "@agy 任务二：优化前端",
	})

	if len(ctrl.sessions) != 2 {
		t.Fatalf("expected 2 isolated sessions for 2 topics, got %d: %+v", len(ctrl.sessions), ctrl.sessions)
	}
	if ctrl.sessions["sess_f1"].ActiveWorker.AdapterName != "codex" {
		t.Fatalf("expected @codex hint to select codex, got %q", ctrl.sessions["sess_f1"].ActiveWorker.AdapterName)
	}
	if ctrl.sessions["sess_f2"].ActiveWorker.AdapterName != "agy" {
		t.Fatalf("expected @agy hint to select agy, got %q", ctrl.sessions["sess_f2"].ActiveWorker.AdapterName)
	}

	// 2. Simulate full axond restart (brand-new Surface sharing the same SQLite store) and reply inside Topic 1!
	surf2 := NewSurface(msg, "ou_owner")
	surf2.SetBindingStore(st)
	surf2.ctrl = ctrl
	surf2.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID: "oc_ws_main", ChatType: "group", MessageID: "om_reply_1b", RootID: "om_topic_1", SenderID: "ou_owner", Content: "补充追问任务一",
	})

	lastPrompt := ctrl.prompts[len(ctrl.prompts)-1]
	if lastPrompt != "sess_f1:补充追问任务一" {
		t.Fatalf("expected topic 1 reply after restart to route to sess_f1, got %q", lastPrompt)
	}

	// 3. Slim card in Topic mode must NOT include redundant "会话列表" button.
	slimCard := buildLiveTurnCard(&liveTurnState{
		SessionID:  "sess_f1",
		WorkerName: "codex",
		InTopic:    true,
		HasRepo:    false,
		StartedAt:  time.Now(),
		FinishedAt: time.Now(),
		Status:     "completed",
	})
	rawSlim, _ := json.Marshal(slimCard)
	if strings.Contains(string(rawSlim), "会话列表") {
		t.Fatalf("expected slim topic card to omit redundant session-switch button, got %s", string(rawSlim))
	}
}

func TestFeishuBTWQueuePromoteAndLiveCardUpgrade(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(t.TempDir() + "/axon.db")
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	defer st.Close()
	if _, err := st.UpsertFeishuWorkspace(ctx, core.FeishuWorkspace{
		ChatID:      "oc_ws_1",
		Name:        "Axon · BTW 工作台",
		ChatMode:    "topic",
		OwnerOpenID: "ou_owner",
	}); err != nil {
		t.Fatalf("upsert workspace: %v", err)
	}

	bus := core.NewEventBus()
	msg := &fakeInteractiveMessenger{}
	ctrl := &fakeCtrl{
		bus: bus,
		sessions: map[string]core.Session{
			"sess_btw_1": {
				ID:           "sess_btw_1",
				Title:        "排查代理超时",
				Status:       core.SessionRunning,
				ActiveWorker: core.WorkerBinding{AdapterName: "codex"},
			},
		},
		running: true,
	}
	surf := NewSurface(msg, "ou_owner")
	surf.SetBindingStore(st)
	surf.bindThread(ctx, "oc_ws_1", "om_root_1", "omt_1", "om_root_1", "sess_btw_1", "")
	if err := surf.Start(ctx, bus, ctrl); err != nil {
		t.Fatalf("start: %v", err)
	}

	// 1. User sends a BTW follow-up while session is running -> must post interactive BTW Queue Card!
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID: "oc_ws_1", ChatType: "group", MessageID: "om_btw_1", RootID: "om_root_1", ThreadID: "omt_1",
		SenderID: "ou_owner", Content: "为啥 tls 链接超时了？你用代理了吗",
	})
	msg.mu.Lock()
	if len(msg.repliedCards) != 1 {
		t.Fatalf("expected interactive BTW queue card, got %d replied cards", len(msg.repliedCards))
	}
	rawBTW, _ := json.Marshal(msg.repliedCards[0])
	msg.mu.Unlock()
	if !strings.Contains(string(rawBTW), "promote_queued") || !strings.Contains(string(rawBTW), "remove_queued") {
		t.Fatalf("expected promote_queued & remove_queued buttons in BTW card, got %s", string(rawBTW))
	}

	// 2. Clicking "⚡ 立即打断并执行" calls PromoteQueuedPrompt.
	res := surf.HandleCardAction(ctx, lark.CardActionEvent{
		OperatorOpenID: "ou_owner",
		ChatID:         "oc_ws_1",
		Value:          map[string]any{"action": "promote_queued", "session_id": "sess_btw_1", "queue_id": "q_1"},
	})
	if res == nil || res.ToastType != "success" || len(ctrl.promoted) != 1 || ctrl.promoted[0] != "sess_btw_1:q_1" {
		t.Fatalf("expected promote_queued to call PromoteQueuedPrompt, got res=%+v promoted=%v", res, ctrl.promoted)
	}

	// 3. When the dequeued BTW turn starts (EventUserMessage -> EventWorkerDelta -> turn completed),
	//    forwardBusEvents must upgrade the waiting BTW card in-place into a live streaming card and deliver the answer!
	bus.Publish(core.CanonicalEvent{
		Seq: 10, SessionID: "sess_btw_1", Type: core.EventUserMessage, SourceSurface: "feishu", Worker: "codex",
		Payload: json.RawMessage(fmt.Sprintf(`{"text":"为啥 tls 链接超时了？你用代理了吗","request_id":%q}`, ctrl.lastRequestID)),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 11, SessionID: "sess_btw_1", Type: core.EventWorkerDelta, Worker: "codex",
		Payload: json.RawMessage(`{"delta":"是的，检测到代理超时，已切直连。"}`),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 12, SessionID: "sess_btw_1", Type: core.EventSystemNotice, Worker: "codex",
		Payload: json.RawMessage(`{"message":"turn completed"}`),
	})
	time.Sleep(150 * time.Millisecond)

	msg.mu.Lock()
	defer msg.mu.Unlock()
	if len(msg.patchedCards) < 2 {
		t.Fatalf("expected BTW card to upgrade in-place and patch with final answer, got %d patches", len(msg.patchedCards))
	}
	rawFinal, _ := json.Marshal(msg.patchedCards[len(msg.patchedCards)-1])
	if !strings.Contains(string(rawFinal), "已切直连") {
		t.Fatalf("expected final upgraded BTW card to contain answer, got %s", string(rawFinal))
	}
}

func TestMarkdownToCardElementsGFMTablesAndCJKBold(t *testing.T) {
	md := strings.Join([]string{
		"**没有走代理。**环境配置了 Mihomo，但 `NO_PROXY` 已包含 `.example.internal`。",
		"",
		"| 入口 | TLS 握手 |",
		"|---|---|",
		"| `192.0.2.10` | 10 ms，成功 |",
		"| `192.0.2.11` | 超时 |",
		"",
		"## 线上数据回放结果",
		"",
		"| 样本 | 数量 | 合入前 | 合入后 | 变化 |",
		"|---|---|---:|---:|---:|",
		"| Design2Code | 80 | 26.75 ms | 17.42 ms | 🟢 -34.9% |",
		"",
		"```txt",
		"| not | a | table |",
		"|---|---|---|",
		"| inside | code | fence |",
		"```",
	}, "\n")

	elems := markdownToCardElements(md)
	tableCount := 0
	mdCount := 0
	for _, el := range elems {
		m, ok := el.(map[string]any)
		if !ok {
			continue
		}
		switch m["tag"] {
		case "table":
			tableCount++
			cols := m["columns"].([]any)
			rows := m["rows"].([]map[string]any)
			if tableCount == 1 {
				if len(cols) != 2 || len(rows) != 2 {
					t.Fatalf("expected 2x2 first table, got %d cols %d rows", len(cols), len(rows))
				}
			}
			if tableCount == 2 {
				if len(cols) != 5 || len(rows) != 1 {
					t.Fatalf("expected 5x1 second table, got %d cols %d rows", len(cols), len(rows))
				}
				c4 := cols[4].(map[string]any)
				if c4["horizontal_align"] != "right" || c4["data_type"] != "lark_md" {
					t.Fatalf("expected right-aligned lark_md column, got %+v", c4)
				}
			}
		case "markdown":
			mdCount++
			content, _ := m["content"].(string)
			if mdCount == 1 && !strings.Contains(content, "**没有走代理。** 环境配置了") {
				t.Fatalf("expected CJK punctuation bold flanking space fix, got %q", content)
			}
		}
	}
	if tableCount != 2 {
		t.Fatalf("expected exactly 2 native Card 2.0 tables (ignoring code fence table), got %d", tableCount)
	}
	if mdCount != 3 {
		t.Fatalf("expected 3 interleaved markdown chunks, got %d", mdCount)
	}
}

func TestFeishuMarkdownToCardElementsNormalizesHTMLBreaksAndCJKCodeBold(t *testing.T) {
	md := strings.Join([]string{
		"说明第一行 <br> 第二行，行内代码 `<br>` 与测试**`code`**后面",
		"",
		"| 所在场景 | 怎么发才能继续聊 | 回复身份 |",
		"| --- | --- | --- |",
		"| 同事群 · 有 Bot | ① 直接发消息（免 `/a`） <br>② 发 `/a <内容>` | ① Bot 无按钮隐私卡片<br/>② **本人身份**回原话题 |",
		"",
		"```html",
		"<br>",
		"```",
	}, "\n")

	elems := markdownToCardElements(md)
	if len(elems) != 3 {
		t.Fatalf("expected 3 elements (md + table + md), got %d: %#v", len(elems), elems)
	}

	firstMD := elems[0].(map[string]any)["content"].(string)
	if !strings.Contains(firstMD, "说明第一行\n第二行") {
		t.Fatalf("expected <br> in markdown to become newline, got %q", firstMD)
	}
	if !strings.Contains(firstMD, "`<br>`") {
		t.Fatalf("expected inline code `<br>` to stay intact, got %q", firstMD)
	}
	if !strings.Contains(firstMD, "测试 **`code`** 后面") {
		t.Fatalf("expected CJK bold flanking around inline code to be fixed, got %q", firstMD)
	}

	tbl := elems[1].(map[string]any)
	rows := tbl["rows"].([]map[string]any)
	c1 := rows[0]["c1"].(string)
	c2 := rows[0]["c2"].(string)
	if c1 != "① 直接发消息（免 `/a`）\n② 发 `/a <内容>`" {
		t.Fatalf("expected table cell <br> converted to newline, got %q", c1)
	}
	if c2 != "① Bot 无按钮隐私卡片\n② **本人身份**回原话题" {
		t.Fatalf("expected table cell <br/> converted to newline, got %q", c2)
	}

	codeMD := elems[2].(map[string]any)["content"].(string)
	if !strings.Contains(codeMD, "```html\n<br>\n```") {
		t.Fatalf("expected <br> inside fenced code block to stay intact, got %q", codeMD)
	}
}

func TestFeishuBoundTopicWebTurnRendersCardNotPlainText(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bus := core.NewEventBus()
	msg := &fakeInteractiveMessenger{}
	ctrl := &fakeCtrl{
		bus: bus,
		sessions: map[string]core.Session{
			"sess_web_1": {
				ID:           "sess_web_1",
				Title:        "话题续聊",
				Status:       core.SessionIdle,
				ActiveWorker: core.WorkerBinding{AdapterName: "codex"},
			},
		},
	}
	surf := NewSurface(msg, "ou_owner")
	surf.bindThread(ctx, "oc_ws_1", "om_root_web", "omt_web_1", "om_root_web", "sess_web_1", "")
	if err := surf.Start(ctx, bus, ctrl); err != nil {
		t.Fatalf("start: %v", err)
	}

	// Simulate a turn initiated from the Web UI on a Feishu-bound topic session.
	bus.Publish(core.CanonicalEvent{
		Seq: 1, SessionID: "sess_web_1", Type: core.EventUserMessage, SourceSurface: "web", Worker: "codex",
		Payload: json.RawMessage(`{"text":"请给个汇总表格"}`),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 2, SessionID: "sess_web_1", Type: core.EventWorkerDelta, Worker: "codex",
		Payload: json.RawMessage(`{"delta":"## 汇总\n\n| 项 | 状态 |\n|---|---|\n| TLS | 成功 |"}`),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 3, SessionID: "sess_web_1", Type: core.EventSystemNotice, Worker: "codex",
		Payload: json.RawMessage(`{"message":"turn completed"}`),
	})
	time.Sleep(150 * time.Millisecond)

	msg.mu.Lock()
	defer msg.mu.Unlock()
	if len(msg.replies) != 0 {
		t.Fatalf("expected 0 plain-text ReplyText calls in interactive mode, got %v", msg.replies)
	}
	if len(msg.repliedCards) != 1 || len(msg.patchedCards) == 0 {
		t.Fatalf("expected Card 2.0 reply + final patch for web turn, got repliedCards=%d patchedCards=%d", len(msg.repliedCards), len(msg.patchedCards))
	}
	rawFinal, _ := json.Marshal(msg.patchedCards[len(msg.patchedCards)-1])
	if !strings.Contains(string(rawFinal), `"tag":"table"`) || !strings.Contains(string(rawFinal), "TLS") {
		t.Fatalf("expected final Card 2.0 to render GFM table as native table element, got %s", string(rawFinal))
	}
}

func TestFeishuDecisionCardPushButtonThreadReplyAndCrossSurfaceSync(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bus := core.NewEventBus()
	msg := &fakeInteractiveMessenger{}
	card := core.DecisionCard{
		ID:        "dec_test_1",
		SessionID: "sess_super_1",
		Kind:      core.DecisionKindOpt,
		Title:     "是否合入性能修复 MR",
		Summary:   "两路并行审查已完成：单测全绿且性能提升 18%。",
		Options: []core.DecisionOption{
			{Label: "直接合入并发布", Style: "primary"},
			{Label: "暂缓观察"},
		},
		State: core.DecisionStatePending,
	}
	ctrl := &fakeCtrl{
		bus: bus,
		sessions: map[string]core.Session{
			"sess_super_1": {ID: "sess_super_1", Title: "中枢主脑 · Axon Core", IsSuper: true},
		},
		decisions: map[string]core.DecisionCard{
			card.ID: card,
		},
	}
	surf := NewSurface(msg, "ou_owner")
	if err := surf.Start(ctx, bus, ctrl); err != nil {
		t.Fatalf("start: %v", err)
	}

	// 1. Publish EventDecisionCard even when there is NO active turn on sess_super_1.
	payload, _ := json.Marshal(card)
	bus.Publish(core.CanonicalEvent{
		Seq: 1, SessionID: card.SessionID, Type: core.EventDecisionCard, SourceSurface: "super", Payload: payload,
	})
	time.Sleep(120 * time.Millisecond)

	msg.mu.Lock()
	sentCount := len(msg.sentCards)
	var firstCardJSON []byte
	if sentCount > 0 {
		firstCardJSON, _ = json.Marshal(msg.sentCards[0])
	}
	msg.mu.Unlock()
	if sentCount != 1 {
		t.Fatalf("expected 1 Feishu decision card pushed globally, got %d", sentCount)
	}
	if !strings.Contains(string(firstCardJSON), "resolve_decision") || !strings.Contains(string(firstCardJSON), "直接合入并发布") {
		t.Fatalf("expected clickable resolve_decision buttons in card, got %s", string(firstCardJSON))
	}

	// 2. Clicking a button invokes PickDecisionCard and returns updated green Card 2.0.
	res := surf.HandleCardAction(ctx, lark.CardActionEvent{
		OperatorOpenID: "ou_owner",
		Value: map[string]any{
			"action":      "resolve_decision",
			"decision_id": card.ID,
			"option":      "直接合入并发布",
		},
	})
	if res == nil || res.ToastType != "success" || res.Card == nil {
		t.Fatalf("expected success CardActionResult with updated card, got %+v", res)
	}
	if len(ctrl.pickedDecisions) != 1 || !strings.Contains(ctrl.pickedDecisions[0], "直接合入并发布") {
		t.Fatalf("expected PickDecisionCard called with option, got %v", ctrl.pickedDecisions)
	}

	// 3. Direct thread reply under a pending pushed card message resolves THAT exact decision with custom note.
	card2 := card
	card2.ID = "dec_test_2"
	ctrl.decisions[card2.ID] = card2
	surf.mu.Lock()
	surf.decisionCardMsg[card2.ID] = "om_card_sent_2"
	surf.msgToDecision["om_card_sent_2"] = card2.ID
	surf.mu.Unlock()
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID:    "oc_dm",
		ChatType:  "p2p",
		SenderID:  "ou_owner",
		RootID:    "om_card_sent_2",
		ParentID:  "om_card_sent_2",
		MessageID: "om_user_custom_1",
		Content:   "先灰度 10% 观察 1 小时",
	})
	if len(ctrl.pickedDecisions) != 2 || !strings.Contains(ctrl.pickedDecisions[1], "先灰度 10% 观察 1 小时") {
		t.Fatalf("expected thread reply under pending decision card to bind custom note, got %v", ctrl.pickedDecisions)
	}

	// 4. Cross-surface EventDecisionUpdated patches the existing Feishu card in-place.
	resolved := card
	resolved.State = core.DecisionStatePicked
	resolved.PickedOption = "直接合入并发布"
	updPayload, _ := json.Marshal(resolved)
	bus.Publish(core.CanonicalEvent{
		Seq: 2, SessionID: card.SessionID, Type: core.EventDecisionUpdated, SourceSurface: "super", Payload: updPayload,
	})
	time.Sleep(120 * time.Millisecond)

	msg.mu.Lock()
	patchedCount := len(msg.patchedCards)
	var lastPatched []byte
	if patchedCount > 0 {
		lastPatched, _ = json.Marshal(msg.patchedCards[patchedCount-1])
	}
	msg.mu.Unlock()
	if patchedCount == 0 || !strings.Contains(string(lastPatched), "已确认") {
		t.Fatalf("expected cross-surface EventDecisionUpdated to patch Feishu card in-place, got count=%d body=%s", patchedCount, string(lastPatched))
	}
}

func TestFeishuBatchProgressCardUpdatesInPlace(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bus := core.NewEventBus()
	msg := &fakeInteractiveMessenger{}
	ctrl := &fakeCtrl{bus: bus, sessions: map[string]core.Session{}}
	surf := NewSurface(msg, "ou_owner")
	if err := surf.Start(ctx, bus, ctrl); err != nil {
		t.Fatalf("start: %v", err)
	}

	// First notice: 0/2 running -> sends ONE card.
	p1, _ := json.Marshal(map[string]any{
		"message":      "已派发并行任务",
		"batch_id":     "batch_live_1",
		"batch_total":  2,
		"batch_done":   0,
		"batch_failed": 0,
		"batch_items": []map[string]any{
			{"preset_name": "代码审查专家", "preset_avatar": "🔍", "task": "审查后端", "status": "running"},
			{"preset_name": "故障排查专家", "preset_avatar": "🚨", "task": "查日志", "status": "running"},
		},
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 1, SessionID: "sess_super_1", Type: core.EventSystemNotice, SourceSurface: "delegation", Payload: p1,
	})
	time.Sleep(100 * time.Millisecond)

	// Second notice: 2/2 done -> patches the SAME card in-place (zero spam!).
	p2, _ := json.Marshal(map[string]any{
		"message":      "并行任务全部完成",
		"batch_id":     "batch_live_1",
		"batch_total":  2,
		"batch_done":   2,
		"batch_failed": 0,
		"batch_items": []map[string]any{
			{"preset_name": "代码审查专家", "preset_avatar": "🔍", "task": "审查后端", "status": "completed", "summary": "无漏洞"},
			{"preset_name": "故障排查专家", "preset_avatar": "🚨", "task": "查日志", "status": "completed", "summary": "已定位"},
		},
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 2, SessionID: "sess_super_1", Type: core.EventSystemNotice, SourceSurface: "delegation", Payload: p2,
	})
	time.Sleep(120 * time.Millisecond)

	msg.mu.Lock()
	defer msg.mu.Unlock()
	if len(msg.sentCards) != 1 {
		t.Fatalf("expected exactly 1 batch progress card sent (no spam), got %d", len(msg.sentCards))
	}
	if len(msg.patchedCards) != 1 {
		t.Fatalf("expected 1 in-place PatchCard update on completion, got %d", len(msg.patchedCards))
	}
	rawFinal, _ := json.Marshal(msg.patchedCards[0])
	if !strings.Contains(string(rawFinal), "全部完成") || !strings.Contains(string(rawFinal), "中枢主脑正在汇聚") {
		t.Fatalf("expected final batch card to show completion & fan-in status, got %s", string(rawFinal))
	}
}

func TestFeishuAutoDispatchAxonCoreDirectAnswerAndUserThreadReply(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bus := core.NewEventBus()
	msg := &fakeInteractiveMessenger{}
	ctrl := &fakeCtrl{
		bus: bus,
		sessions: map[string]core.Session{
			"sess_super_1": {
				ID:           "sess_super_1",
				Title:        "中枢主脑 · Axon Core",
				IsSuper:      true,
				ActiveWorker: core.WorkerBinding{AdapterName: "gemini", Model: "gemini-2.5-pro"},
			},
		},
	}
	surf := NewSurface(msg, "ou_owner")
	if err := surf.Start(ctx, bus, ctrl); err != nil {
		t.Fatalf("start: %v", err)
	}

	// 1. NotifyAutoDispatch for Axon Core (pre-prompt) sends kickoff card + queues autoReplyTarget with ReplyAsUser=true.
	if err := surf.NotifyAutoDispatch(ctx, core.AutoDispatchRecord{
		ID:          "ad_1",
		Kind:        "self_command",
		ChatID:      "oc_group_1",
		ChatName:    "人是铁饭是钢",
		MessageID:   "om_user_axon_orig",
		Trigger:     "/axon",
		Target:      "中枢主脑 · Axon Core",
		SessionID:   "sess_super_1",
		Snippet:     "总结下这个群的历史消息",
		ReplyAsUser: true,
	}); err != nil {
		t.Fatalf("NotifyAutoDispatch: %v", err)
	}

	// 2. Axon Core runs a direct-answer turn (no spawned batch, no decision card) and completes.
	bus.Publish(core.CanonicalEvent{
		Seq: 1, SessionID: "sess_super_1", Type: core.EventUserMessage, SourceSurface: "feishu-self-cmd", Worker: "agy",
		Payload: json.RawMessage(`{"text":"/axon 总结下这个群的历史消息","request_id":"ad_1"}`),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 2, SessionID: "sess_super_1", Type: core.EventWorkerDelta, Worker: "agy",
		Payload: json.RawMessage(`{"delta":"群聊总结：近期大家主要讨论约饭与 SuperAgent。"}`),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 3, SessionID: "sess_super_1", Type: core.EventSystemNotice, Worker: "agy",
		Payload: json.RawMessage(`{"message":"turn completed (SUCCESS)"}`),
	})
	time.Sleep(150 * time.Millisecond)

	msg.mu.Lock()
	defer msg.mu.Unlock()
	// Kickoff workspace card (1) + immediate live in-thread public card (om_card_reply) + workspace live reply card (om_card_reply_2).
	if len(msg.sentCards) != 1 || len(msg.repliedCards) != 2 || len(msg.patchedCards) < 2 {
		t.Fatalf("expected kickoff card + live in-thread card + workspace live card + patches, got sent=%d replied=%d patched=%d",
			len(msg.sentCards), len(msg.repliedCards), len(msg.patchedCards))
	}
	if msg.repliedCardTo[0] != "om_user_axon_orig" {
		t.Fatalf("expected first live card to reply directly under om_user_axon_orig, got %v", msg.repliedCardTo)
	}
	// Verify the public in-thread mirror card ("om_card_reply") was patched to Completed with the summary AND has NO private session buttons!
	foundPublicFinal := false
	for i, pid := range msg.patchedCardIDs {
		if pid != "om_card_reply" {
			continue
		}
		raw, _ := json.Marshal(msg.patchedCards[i])
		if strings.Contains(string(raw), "SuperAgent") && strings.Contains(string(raw), "已完成") {
			foundPublicFinal = true
			if strings.Contains(string(raw), "open_sessions") || strings.Contains(string(raw), "open_engine") {
				t.Fatalf("public group mirror card must not expose private workspace buttons, got %s", string(raw))
			}
		}
	}
	if !foundPublicFinal {
		t.Fatalf("expected in-thread mirror card om_card_reply to be live-patched to Completed with SuperAgent summary, patchedIDs=%v", msg.patchedCardIDs)
	}
}

func TestFeishuNormalGroupSelfCommandDoesNotHijackDMSession(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bus := core.NewEventBus()
	msg := &fakeInteractiveMessenger{}
	ctrl := &fakeCtrl{
		bus: bus,
		sessions: map[string]core.Session{
			"sess_dm_pi": {
				ID:           "sess_dm_pi",
				Title:        "MR54 审查：旧 DM 会话",
				ActiveWorker: core.WorkerBinding{AdapterName: "pi"},
			},
		},
	}
	surf := NewSurface(msg, "ou_owner")
	// Bind owner's P2P DM to an existing Pi session.
	surf.bindDM(ctx, "oc_dm_private", "om_dm_1", "ou_owner", "sess_dm_pi")

	intercepted := []string{}
	surf.SetSelfCommandHandler(func(_ context.Context, ev lark.MessageEvent) bool {
		if strings.HasPrefix(strings.TrimSpace(ev.Content), "/axon") {
			intercepted = append(intercepted, ev.ChatID+":"+ev.Content)
			return true
		}
		return false
	})
	if err := surf.Start(ctx, bus, ctrl); err != nil {
		t.Fatalf("start: %v", err)
	}

	// 1. Owner sends `/axon 总结下这个群的历史消息` in a normal group where Axon Bot was invited.
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID:    "oc_coworker_group",
		ChatType:  "group",
		MessageID: "om_grp_1",
		RootID:    "om_grp_root",
		SenderID:  "ou_owner",
		Content:   "/axon 总结下这个群的历史消息",
	})

	// 2. Coworker or owner sends normal unmentioned chatter in that group.
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID:    "oc_coworker_group",
		ChatType:  "group",
		MessageID: "om_grp_2",
		SenderID:  "ou_owner",
		Content:   "中午吃什么？",
	})

	if len(intercepted) != 1 || !strings.Contains(intercepted[0], "/axon 总结下这个群的历史消息") {
		t.Fatalf("expected /axon in normal group to be intercepted by selfCommandHandler, got %v", intercepted)
	}
	if len(ctrl.prompts) != 0 {
		t.Fatalf("expected ZERO prompts routed to DM Pi session sess_dm_pi, got %v", ctrl.prompts)
	}
	msg.mu.Lock()
	replied := len(msg.repliedCards) + len(msg.replies)
	msg.mu.Unlock()
	if replied != 0 {
		t.Fatalf("expected ZERO bogus Pi cards or replies in normal group, got %d", replied)
	}
}

func TestFeishuSmartGroupThreadFollowups(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bus := core.NewEventBus()
	msg := &fakeInteractiveMessenger{}
	ctrl := &fakeCtrl{
		bus: bus,
		sessions: map[string]core.Session{
			"sess_super_1": {
				ID:           "sess_super_1",
				Title:        "中枢主脑 · Axon Core",
				IsSuper:      true,
				ActiveWorker: core.WorkerBinding{AdapterName: "gemini", Model: "gemini-2.5-pro"},
			},
		},
	}
	surf := NewSurface(msg, "ou_owner")
	if err := surf.Start(ctx, bus, ctrl); err != nil {
		t.Fatalf("start: %v", err)
	}

	// Case A: Top-level `/axon` (RootMessageID=="") starts an OwnerInitiated thread.
	if err := surf.NotifyAutoDispatch(ctx, core.AutoDispatchRecord{
		ID:          "ad_top_1",
		Kind:        "self_command",
		ChatID:      "oc_grp_a",
		ChatName:    "人是铁饭是钢",
		MessageID:   "om_top_axon",
		ThreadID:    "omt_top_1",
		Trigger:     "/axon",
		Target:      "中枢主脑 · Axon Core",
		SessionID:   "sess_super_1",
		Snippet:     "总结下这个群",
		ReplyAsUser: true,
	}); err != nil {
		t.Fatalf("NotifyAutoDispatch top: %v", err)
	}
	// Finish initial turn so activeTurns clears.
	bus.Publish(core.CanonicalEvent{Seq: 1, SessionID: "sess_super_1", Type: core.EventUserMessage, SourceSurface: "feishu-self-cmd", Payload: json.RawMessage(`{"text":"init","request_id":"ad_top_1"}`)})
	bus.Publish(core.CanonicalEvent{Seq: 2, SessionID: "sess_super_1", Type: core.EventWorkerDelta, Payload: json.RawMessage(`{"delta":"首轮总结"}`)})
	bus.Publish(core.CanonicalEvent{Seq: 3, SessionID: "sess_super_1", Type: core.EventSystemNotice, Payload: json.RawMessage(`{"message":"turn completed"}`)})
	time.Sleep(100 * time.Millisecond)

	// A1. Coworker reply in top-level `/axon` thread MUST be ignored.
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID: "oc_grp_a", ChatType: "group", MessageID: "om_cw_1", RootID: "om_top_axon", ThreadID: "omt_top_1",
		SenderID: "ou_coworker", Content: "哈哈笑死",
	})
	if len(ctrl.prompts) != 0 {
		t.Fatalf("expected coworker reply in owner /axon thread to be ignored, got prompts=%v", ctrl.prompts)
	}

	// A2. Owner's direct plain-text reply in top-level `/axon` thread MUST seamlessly continue sess_super_1!
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID: "oc_grp_a", ChatType: "group", MessageID: "om_owner_f1", RootID: "om_top_axon", ThreadID: "omt_top_1",
		SenderID: "ou_owner", Content: "再展开说说第三点",
	})
	if len(ctrl.prompts) != 1 || !strings.HasPrefix(ctrl.prompts[0], "sess_super_1:") || !strings.Contains(ctrl.prompts[0], "再展开说说第三点") {
		t.Fatalf("expected owner direct follow-up in top-level /axon thread to route to sess_super_1, got %v", ctrl.prompts)
	}

	// Case B: `/axon` inside an existing discussion thread (RootMessageID!="") -> OwnerInitiated=false.
	if err := surf.NotifyAutoDispatch(ctx, core.AutoDispatchRecord{
		ID:            "ad_sub_1",
		Kind:          "self_command",
		ChatID:        "oc_grp_a",
		ChatName:      "人是铁饭是钢",
		MessageID:     "om_sub_axon",
		RootMessageID: "om_existing_root",
		ThreadID:      "omt_existing_1",
		Trigger:       "/axon",
		Target:        "中枢主脑 · Axon Core",
		SessionID:     "sess_super_1",
		Snippet:       "评价一下这个",
		ReplyAsUser:   true,
	}); err != nil {
		t.Fatalf("NotifyAutoDispatch sub: %v", err)
	}

	// B1. Owner plain text (without @Axon) in existing coworker thread MUST be ignored.
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID: "oc_grp_a", ChatType: "group", MessageID: "om_owner_chat", RootID: "om_existing_root", ThreadID: "omt_existing_1",
		SenderID: "ou_owner", Content: "确实有点贵", MentionsBot: false,
	})
	if len(ctrl.prompts) != 1 {
		t.Fatalf("expected plain text in existing discussion thread not to trigger Axon, got %v", ctrl.prompts)
	}

	// B2. Owner `@Axon` mention in existing discussion thread MUST seamlessly continue sess_super_1!
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID: "oc_grp_a", ChatType: "group", MessageID: "om_owner_mention", RootID: "om_existing_root", ThreadID: "omt_existing_1",
		SenderID: "ou_owner", Content: "锐评一下", MentionsBot: true,
	})
	if len(ctrl.prompts) != 2 || !strings.HasPrefix(ctrl.prompts[1], "sess_super_1:") || !strings.Contains(ctrl.prompts[1], "锐评一下") {
		t.Fatalf("expected owner @Axon follow-up in existing thread to continue sess_super_1, got %v", ctrl.prompts)
	}

	// B3. Owner directly quote-replying Axon's card (ParentID == sourceCardMsgID) inside an existing thread MUST also continue sess_super_1!
	msg.mu.Lock()
	lastCardID := fmt.Sprintf("om_card_reply_%d", msg.replyCardCounter)
	msg.mu.Unlock()
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID: "oc_grp_a", ChatType: "group", MessageID: "om_owner_quote_card", RootID: "om_existing_root", ParentID: lastCardID, ThreadID: "omt_existing_1",
		SenderID: "ou_owner", Content: "不够犀利，再犀利点", MentionsBot: false,
	})
	if len(ctrl.prompts) != 3 || !strings.Contains(ctrl.prompts[2], "不够犀利") {
		t.Fatalf("expected owner quote-replying Axon's card in existing thread to continue sess_super_1, got %v", ctrl.prompts)
	}

	// B4. Coworker `@Axon` in owner's `/axon` thread MUST still be ignored (never leak private Axon Core!).
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID: "oc_grp_a", ChatType: "group", MessageID: "om_cw_mention", RootID: "om_existing_root", ThreadID: "omt_existing_1",
		SenderID: "ou_coworker", Content: "也给我总结下", MentionsBot: true,
	})
	if len(ctrl.prompts) != 3 {
		t.Fatalf("expected coworker @Axon in owner Axon Core thread to be ignored, got %v", ctrl.prompts)
	}
}

type fakeFileInteractiveMessenger struct {
	fakeInteractiveMessenger
	uploadedPaths []string
	repliedFiles  []string
	sentFiles     []string
	topicChatMode string
}

func (f *fakeFileInteractiveMessenger) UploadFile(_ context.Context, filePath string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploadedPaths = append(f.uploadedPaths, filePath)
	return fmt.Sprintf("file_v3_%d", len(f.uploadedPaths)), nil
}

func (f *fakeFileInteractiveMessenger) ReplyFile(_ context.Context, replyToMsgID, fileKey string, inThread bool) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repliedFiles = append(f.repliedFiles, fmt.Sprintf("%s:%s:%v", replyToMsgID, fileKey, inThread))
	return "om_file_reply", nil
}

func (f *fakeFileInteractiveMessenger) SendFile(_ context.Context, receiveIDType, receiveID, fileKey string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sentFiles = append(f.sentFiles, fmt.Sprintf("%s:%s:%s", receiveIDType, receiveID, fileKey))
	return "om_file_send", nil
}

func (f *fakeFileInteractiveMessenger) CreateTopicChat(_ context.Context, name, description, _ string) (lark.ChatSummary, error) {
	return lark.ChatSummary{ChatID: "oc_created_topic", Name: name, Description: description, ChatMode: "topic"}, nil
}

func (f *fakeFileInteractiveMessenger) GetChatInfo(_ context.Context, chatID string) (lark.ChatSummary, error) {
	mode := f.topicChatMode
	if mode == "" {
		mode = "group"
	}
	return lark.ChatSummary{ChatID: chatID, Name: "Test Chat", ChatMode: mode}, nil
}

func TestRewriteCardFileLinks(t *testing.T) {
	md := strings.Join([]string{
		"查看报告 [report.md](file:///Users/demo/report.md#L10-L20) 和代码 [main.go](/home/dev/main.go)。",
		"本地链接：[预览](http://127.0.0.1:7788/api/v1/files/view?path=%2Ftmp%2Fa.txt) 和 [控制台](http://localhost:7788/sessions/s1)。",
		"行内代码不改：`[keep.go](file:///tmp/keep.go)`。",
		"```md",
		"[fence.go](file:///tmp/fence.go)",
		"```",
	}, "\n")

	rewritten := rewriteCardFileLinks(md, "https://axon.corp.example/", "sess_123")
	if strings.Contains(rewritten, "file:///Users/demo/report.md") {
		t.Fatalf("expected non-code file:// link to be rewritten, got:\n%s", rewritten)
	}
	wantReport := "[📄 report.md](https://axon.corp.example/api/v1/files/view?path=%2FUsers%2Fdemo%2Freport.md&line=L10-L20&session=sess_123)"
	if !strings.Contains(rewritten, wantReport) {
		t.Fatalf("expected rewritten file:// link %q, got:\n%s", wantReport, rewritten)
	}
	wantMain := "[📄 main.go](https://axon.corp.example/api/v1/files/view?path=%2Fhome%2Fdev%2Fmain.go&session=sess_123)"
	if !strings.Contains(rewritten, wantMain) {
		t.Fatalf("expected rewritten abs-path link %q, got:\n%s", wantMain, rewritten)
	}
	if !strings.Contains(rewritten, "[预览](https://axon.corp.example/api/v1/files/view?path=%2Ftmp%2Fa.txt)") {
		t.Fatalf("expected 127.0.0.1 link rewritten to publicBaseURL, got:\n%s", rewritten)
	}
	if !strings.Contains(rewritten, "[控制台](https://axon.corp.example/sessions/s1)") {
		t.Fatalf("expected localhost link rewritten to publicBaseURL, got:\n%s", rewritten)
	}
	if !strings.Contains(rewritten, "`[keep.go](file:///tmp/keep.go)`") || !strings.Contains(rewritten, "[fence.go](file:///tmp/fence.go)") {
		t.Fatalf("expected inline code and fenced code blocks to remain untouched, got:\n%s", rewritten)
	}

	// Empty publicBaseURL MUST downgrade file:// and /abs/path links to inline code (never emit dead file:// URLs).
	stripped := rewriteCardFileLinks("打开 [report.md](file:///Users/demo/report.md#L10-L20) 与 [main.go](/home/dev/main.go)", "", "sess_123")
	if strings.Contains(stripped, "file://") || strings.Contains(stripped, "/Users/demo") || strings.Contains(stripped, "/home/dev") {
		t.Fatalf("expected empty publicBaseURL to strip dead file links, got: %q", stripped)
	}
	if !strings.Contains(stripped, "`report.md`") || !strings.Contains(stripped, "`main.go`") {
		t.Fatalf("expected inline code fallback labels, got: %q", stripped)
	}
}

func TestFeishuCardFileLinksDoNotAutoUploadFiles(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tmpDir := t.TempDir()
	reportPath := filepath.Join(tmpDir, "analysis_report.md")
	if err := os.WriteFile(reportPath, []byte("# Analysis\nAll checks passed.\n"), 0o600); err != nil {
		t.Fatalf("write %s: %v", reportPath, err)
	}

	bus := core.NewEventBus()
	msg := &fakeFileInteractiveMessenger{}
	ctrl := &fakeCtrl{
		bus: bus,
		sessions: map[string]core.Session{
			"sess_dm_local": {
				ID:           "sess_dm_local",
				Title:        "本地分析",
				ActiveWorker: core.WorkerBinding{AdapterName: "codex"},
			},
		},
	}

	surf := NewSurface(msg, "ou_owner")
	surf.SetPublicBaseURL("https://axon.corp.example/")
	if err := surf.Start(ctx, bus, ctrl); err != nil {
		t.Fatalf("start: %v", err)
	}

	answerWithFiles := fmt.Sprintf("已完成报告：[analysis_report.md](file://%s#L1-L2)", reportPath)

	surf.mu.Lock()
	surf.activeTurns["sess_dm_local"] = &liveTurnState{
		SessionID:    "sess_dm_local",
		CardMsgID:    "om_dm_card_1",
		ChatID:       "oc_dm_1",
		ReplyToMsgID: "om_dm_user_1",
		InTopic:      false,
		PublicMode:   false,
		StartedAt:    time.Now(),
		Status:       "running",
	}
	surf.mu.Unlock()
	bus.Publish(core.CanonicalEvent{
		Seq: 1, SessionID: "sess_dm_local", Type: core.EventWorkerDelta, Worker: "codex",
		Payload: mustJSON(map[string]string{"delta": answerWithFiles}),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 2, SessionID: "sess_dm_local", Type: core.EventSystemNotice, Worker: "codex",
		Payload: json.RawMessage(`{"message":"turn completed"}`),
	})
	time.Sleep(180 * time.Millisecond)

	msg.mu.Lock()
	defer msg.mu.Unlock()
	if len(msg.uploadedPaths) != 0 || len(msg.repliedFiles) != 0 || len(msg.sentFiles) != 0 {
		t.Fatalf("expected ZERO auto-uploaded files on turn completion, got uploaded=%v replied=%v sent=%v",
			msg.uploadedPaths, msg.repliedFiles, msg.sentFiles)
	}
	if len(msg.patchedCards) == 0 {
		t.Fatalf("expected patched card for DM turn")
	}
	rawCard, _ := json.Marshal(msg.patchedCards[len(msg.patchedCards)-1])
	if !strings.Contains(string(rawCard), "https://axon.corp.example/api/v1/files/view") {
		t.Fatalf("expected patched DM card to rewrite file:// link using configured publicBaseURL, got %s", string(rawCard))
	}
}

func TestFeishuFailClosedOwnerChecksAndPublicGroupHardening(t *testing.T) {
	ctx := context.Background()

	st, err := store.Open(t.TempDir() + "/axon.db")
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	defer st.Close()

	bus := core.NewEventBus()
	msg := &fakeFileInteractiveMessenger{topicChatMode: "topic"}
	ctrl := &fakeCtrl{bus: bus, sessions: map[string]core.Session{}}
	surf := NewSurface(msg, "ou_owner")
	surf.SetBindingStore(st)
	surf.ctrl = ctrl

	// 1. Fail-closed HandleCardAction: empty OperatorOpenID MUST be rejected when ownerOpenID is set.
	if res := surf.HandleCardAction(ctx, lark.CardActionEvent{
		OperatorOpenID: "",
		Value:          map[string]any{"action": "open_sessions"},
	}); res == nil || res.ToastType != "warning" {
		t.Fatalf("expected fail-closed rejection for empty OperatorOpenID, got %+v", res)
	}

	// 2. Fail-closed HandleCardAction: mismatched OperatorOpenID MUST be rejected.
	if res := surf.HandleCardAction(ctx, lark.CardActionEvent{
		OperatorOpenID: "ou_coworker",
		Value:          map[string]any{"action": "open_sessions"},
	}); res == nil || res.ToastType != "warning" {
		t.Fatalf("expected rejection for non-owner OperatorOpenID, got %+v", res)
	}

	// 3. Fail-closed HandleBotMenu: non-owner menu click MUST NOT leak sessions/cards.
	surf.HandleBotMenu(ctx, lark.BotMenuEvent{EventKey: "axon_sessions", OperatorOpenID: "ou_coworker"})
	msg.mu.Lock()
	if len(msg.sentCards) != 0 {
		t.Fatalf("expected non-owner bot menu click to send 0 cards, got %d", len(msg.sentCards))
	}
	msg.mu.Unlock()

	// 4. Coworker sending `/workspace bind` in a shared group MUST NOT register it as owner's workspace.
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID: "oc_shared_topic", ChatType: "group", MessageID: "om_cw_bind", SenderID: "ou_coworker", Content: "/workspace bind",
	})
	if _, ok, _ := st.GetFeishuWorkspace(ctx, "oc_shared_topic"); ok {
		t.Fatalf("coworker must not be able to bind shared group as personal workspace")
	}

	// 5. Codex #25: Unregistered group with chat_mode="topic" MUST NOT be treated as a trusted workspace!
	if _, isWS := surf.detectWorkspace(ctx, "oc_shared_topic", "group"); isWS {
		t.Fatalf("unregistered Feishu topic group must not be treated as a trusted personal workspace")
	}

	// 6. Coworker sending privileged slash commands in non-DM group MUST be blocked.
	for _, cmd := range []string{"/new hijack", "/sessions", "/cron", "/stop", "/super"} {
		surf.HandleIncomingMessage(ctx, lark.MessageEvent{
			ChatID: "oc_shared_topic", ChatType: "group", MessageID: "om_cw_cmd", SenderID: "ou_coworker", MentionsBot: true, Content: cmd,
		})
	}
	if len(ctrl.sessions) != 0 {
		t.Fatalf("expected coworker privileged slash commands to create 0 sessions, got %+v", ctrl.sessions)
	}

	// 7. Owner sending `/workspace bind` succeeds and registers the workspace.
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID: "oc_owner_topic", ChatType: "group", MessageID: "om_owner_bind", SenderID: "ou_owner", Content: "/workspace bind",
	})
	if _, isWS := surf.detectWorkspace(ctx, "oc_owner_topic", "group"); !isWS {
		t.Fatalf("expected owner /workspace bind to register workspace")
	}

	// 8. Codex #27: PublicMode cards on interrupted/error MUST show generic public status without leaking partial buffer/error details.
	for _, tc := range []struct {
		status string
		want   string
	}{
		{"interrupted", "任务已中止"},
		{"error", "处理未完成，请稍后重试"},
	} {
		pub := &liveTurnState{
			PublicMode: true,
			Status:     tc.status,
			StartedAt:  time.Now(),
			FinishedAt: time.Now(),
			NoticeText: "internal panic: secret_db_dsn",
		}
		pub.AnswerBuf.WriteString("partial internal stack trace /Users/owner/.axon/config.json")
		raw, _ := json.Marshal(buildLiveTurnCard(pub))
		s := string(raw)
		if !strings.Contains(s, tc.want) {
			t.Fatalf("expected public %s card to contain %q, got %s", tc.status, tc.want, s)
		}
		if strings.Contains(s, "secret_db_dsn") || strings.Contains(s, "stack trace") || strings.Contains(s, ".axon") {
			t.Fatalf("public %s card leaked internal details: %s", tc.status, s)
		}
	}
}

func TestFeishuSQLiteSessionBindingsPersistenceAndLegacyJSONMigration(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	// 1. Write a legacy feishu_bindings.json file before opening SQLite.
	legacyPath := filepath.Join(tmpDir, "feishu_bindings.json")
	legacyJSON := `{"chat_to_session":{"oc_legacy_dm":"sess_legacy_1"},"user_to_session":{"ou_owner":"sess_legacy_1"}}`
	if err := os.WriteFile(legacyPath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatalf("write legacy bindings json: %v", err)
	}

	st, err := store.Open(filepath.Join(tmpDir, "axon.db"))
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	defer st.Close()

	// First startup: SetBindingsFile then SetBindingStore must auto-import legacy JSON into SQLite.
	s1 := NewSurface(&fakeMessenger{}, "ou_owner")
	s1.SetBindingsFile(legacyPath)
	s1.SetBindingStore(st)

	// Persist an additional public group thread binding and a new chat binding atomically to SQLite.
	s1.bind("oc_new_dm", "om_new_root", "ou_other", "sess_sqlite_2")
	s1.bindThreadMode(ctx, "oc_pub_grp", "om_pub_root", "omt_pub_1", "om_pub_msg", "sess_pub_3", "", true)

	// 2. Restart with a brand-new Surface wired ONLY to SQLite (no legacy JSON file).
	s2 := NewSurface(&fakeMessenger{}, "ou_owner")
	s2.SetBindingStore(st)

	if got := s2.resolveBoundSession("oc_legacy_dm", "", "ou_owner"); got != "sess_legacy_1" {
		t.Fatalf("expected migrated legacy binding sess_legacy_1, got %q", got)
	}
	if got := s2.resolveBoundSession("oc_new_dm", "", ""); got != "sess_sqlite_2" {
		t.Fatalf("expected SQLite persisted chat binding sess_sqlite_2, got %q", got)
	}
	if got := s2.resolveBoundSession("", "om_pub_root", ""); got != "sess_pub_3" {
		t.Fatalf("expected SQLite persisted root binding sess_pub_3, got %q", got)
	}
	if !s2.isThreadPublicKeys("om_pub_root", "omt_pub_1") {
		t.Fatalf("expected public_mode flag to persist across restart in SQLite")
	}

	// 3. DeleteFeishuSessionBindingsBySession removes rows for the deleted session.
	if err := st.DeleteFeishuSessionBindingsBySession(ctx, "sess_sqlite_2"); err != nil {
		t.Fatalf("DeleteFeishuSessionBindingsBySession: %v", err)
	}
	s3 := NewSurface(&fakeMessenger{}, "ou_owner")
	s3.SetBindingStore(st)
	if got := s3.resolveBoundSession("oc_new_dm", "", "ou_other"); got != "" {
		t.Fatalf("expected deleted session bindings to be cleared, got %q", got)
	}
	if got := s3.resolveBoundSession("oc_legacy_dm", "", "ou_owner"); got != "sess_legacy_1" {
		t.Fatalf("expected unaffected session binding to remain, got %q", got)
	}
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func TestFeishuLiveCardShowsBackgroundHeartbeatWhenSilent(t *testing.T) {
	// >= 20s silent displays explicit background heartbeat notice.
	st := &liveTurnState{
		SessionID:      "sess_hb_1",
		SessionTitle:   "RSI 验证",
		WorkerName:     "agy",
		Status:         "running",
		PhaseText:      "执行：make verify",
		StartedAt:      time.Now().Add(-45 * time.Second),
		LastActivityAt: time.Now().Add(-35 * time.Second),
	}
	raw, err := json.Marshal(buildLiveTurnCard(st))
	if err != nil {
		t.Fatalf("marshal card: %v", err)
	}
	s := string(raw)
	if !strings.Contains(s, "后台运行中") || !strings.Contains(s, "后台任务持续执行中") {
		t.Fatalf("expected live card to display background heartbeat notice when silent >= 20s, got: %s", s)
	}

	// < 20s silent omits background heartbeat notice.
	active := &liveTurnState{
		SessionID:      "sess_hb_2",
		SessionTitle:   "RSI 验证",
		WorkerName:     "agy",
		Status:         "running",
		PhaseText:      "正在生成回复...",
		StartedAt:      time.Now().Add(-45 * time.Second),
		LastActivityAt: time.Now().Add(-5 * time.Second),
	}
	rawActive, _ := json.Marshal(buildLiveTurnCard(active))
	if strings.Contains(string(rawActive), "后台运行中") || strings.Contains(string(rawActive), "后台任务持续执行中") {
		t.Fatalf("expected active card (<20s silent) to omit heartbeat notice, got: %s", string(rawActive))
	}

	// Zero LastActivityAt falls back to StartedAt.
	fallback := &liveTurnState{
		SessionID:    "sess_hb_3",
		SessionTitle: "RSI 验证",
		WorkerName:   "agy",
		Status:       "running",
		StartedAt:    time.Now().Add(-25 * time.Second),
	}
	rawFallback, _ := json.Marshal(buildLiveTurnCard(fallback))
	if !strings.Contains(string(rawFallback), "后台任务持续执行中") {
		t.Fatalf("expected zero LastActivityAt to fall back to StartedAt, got: %s", string(rawFallback))
	}
}

func TestFormatHumanDurationUnits(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{-2 * time.Second, "0.0s"},
		{0, "0.0s"},
		{800 * time.Millisecond, "0.8s"},
		{12300 * time.Millisecond, "12.3s"},
		{59940 * time.Millisecond, "59.9s"},
		{59950 * time.Millisecond, "1min"},
		{60 * time.Second, "1min"},
		{65 * time.Second, "1min 5s"},
		{135 * time.Second, "2min 15s"},
		{3599 * time.Second, "59min 59s"},
		{3600 * time.Second, "1hour"},
		{4320 * time.Second, "1hour 12min"},
		{9000 * time.Second, "2hour 30min"},
	}
	for _, tc := range cases {
		if got := formatHumanDuration(tc.d); got != tc.want {
			t.Errorf("formatHumanDuration(%v) = %q, want %q", tc.d, got, tc.want)
		}
	}

	if got := formatStepDurationMs(-5); got != "0ms" {
		t.Errorf("formatStepDurationMs(-5) = %q, want 0ms", got)
	}
	if got := formatStepDurationMs(420); got != "420ms" {
		t.Errorf("formatStepDurationMs(420) = %q, want 420ms", got)
	}
	if got := formatStepDurationMs(125000); got != "2min 5s" {
		t.Errorf("formatStepDurationMs(125000) = %q, want 2min 5s", got)
	}
	if got := formatTokensCompact(999_950); got != "1.00M" {
		t.Errorf("formatTokensCompact(999_950) = %q, want 1.00M", got)
	}
	if got := formatTokensCompact(999_950_000); got != "1.00B" {
		t.Errorf("formatTokensCompact(999_950_000) = %q, want 1.00B", got)
	}
}

func TestFeishuTurnUsageParsingAndCardRendering(t *testing.T) {
	// 1. Canonical EventWorkerUsage payload + multi-step accumulation without float noise
	u1, ok := parseFeishuUsageMap(map[string]any{
		"uncached_input": float64(2000),
		"cache_read":     float64(8000),
		"output":         float64(2500),
		"total_tokens":   float64(12500),
		"cost_usd":       float64(0.0123),
	}, "agy", "gemini-3-pro")
	if !ok {
		t.Fatal("expected canonical usage map to parse")
	}
	u2, ok := parseFeishuUsageMap(map[string]any{
		"uncached_input": float64(500),
		"output":         float64(500),
		"cost_usd":       float64(0.0027),
	}, "agy", "gemini-3-pro")
	if !ok {
		t.Fatal("expected second canonical usage map to parse")
	}
	var acc core.TokenUsage
	addTurnUsage(&acc, u1)
	addTurnUsage(&acc, u2)
	if acc.TotalTokens != 13500 {
		t.Fatalf("acc.TotalTokens = %d, want 13500", acc.TotalTokens)
	}
	if acc.CostUSD != 0.015 {
		t.Fatalf("acc.CostUSD = %v, want 0.015", acc.CostUSD)
	}

	// 2. Fallback raw Codex usage map (input_tokens includes cached_input_tokens)
	uCodex, ok := parseFeishuUsageMap(map[string]any{
		"input_tokens":        float64(10000),
		"cached_input_tokens": float64(8000),
		"output_tokens":       float64(1000),
	}, "codex", "gpt-5.4")
	if !ok {
		t.Fatal("expected raw codex usage map to parse")
	}
	if uCodex.UncachedInput != 2000 || uCodex.CacheRead != 8000 || uCodex.TotalTokens != 11000 || uCodex.CostUSD <= 0 {
		t.Fatalf("unexpected codex usage normalization: %+v", uCodex)
	}

	// 3. Private card renders token usage, USD cost, and min/hour duration
	now := time.Now()
	st := &liveTurnState{
		SessionID:    "sess_usage_1",
		SessionTitle: "Token 统计优化",
		WorkerName:   "agy",
		ModelName:    "gemini-3-pro",
		Status:       "completed",
		StartedAt:    now.Add(-135 * time.Second),
		FinishedAt:   now,
		TurnUsage:    acc,
	}
	st.AnswerBuf.WriteString("优化完成。")
	rawPriv, err := json.Marshal(buildLiveTurnCard(st))
	if err != nil {
		t.Fatalf("marshal private card: %v", err)
	}
	privStr := string(rawPriv)
	for _, want := range []string{"耗时 2min 15s", "📊 本轮消耗：13.5K tokens", "输入 10.5K", "缓存命中 8.00K", "输出 3.00K", "预估 $0.015"} {
		if !strings.Contains(privStr, want) {
			t.Errorf("private card missing %q in:\n%s", want, privStr)
		}
	}

	// 4. PublicMode strictly redacts token counts and USD cost while still formatting duration cleanly
	rawPub, err := json.Marshal(buildPublicLiveTurnCard(st))
	if err != nil {
		t.Fatalf("marshal public card: %v", err)
	}
	pubStr := string(rawPub)
	if !strings.Contains(pubStr, "耗时 2min 15s") {
		t.Errorf("public card expected scaled duration '耗时 2min 15s', got:\n%s", pubStr)
	}
	for _, forbidden := range []string{"本轮消耗", "tokens", "$0.015", "预估"} {
		if strings.Contains(pubStr, forbidden) {
			t.Errorf("public card must NOT expose %q, got:\n%s", forbidden, pubStr)
		}
	}
}

func TestHandleInteractiveTurnEventAccumulatesUsageAndAvoidsDoubleCount(t *testing.T) {
	s := &Surface{activeTurns: make(map[string]*liveTurnState)}
	now := time.Now()
	turn := &liveTurnState{
		SessionID:  "sess_ev_usage",
		WorkerName: "agy",
		ModelName:  "gemini-3-pro",
		Status:     "running",
		StartedAt:  now.Add(-90 * time.Second),
	}
	s.activeTurns[turn.SessionID] = turn

	patchCount := 0
	patchFn := func(string, bool) { patchCount++ }

	// Step 1: EventWorkerUsage arrives before turn completed
	s.handleInteractiveTurnEvent(context.Background(), core.CanonicalEvent{
		SessionID: turn.SessionID,
		Type:      core.EventWorkerUsage,
		Worker:    "agy",
	}, map[string]any{
		"uncached_input": float64(4000),
		"cache_read":     float64(6000),
		"output":         float64(2000),
		"total_tokens":   float64(12000),
		"cost_usd":       float64(0.025),
	}, turn, nil, nil, patchFn)

	// Step 2: EventSystemNotice("turn completed") also carries raw usage — must NOT double-count!
	s.handleInteractiveTurnEvent(context.Background(), core.CanonicalEvent{
		SessionID: turn.SessionID,
		Type:      core.EventSystemNotice,
		Worker:    "agy",
	}, map[string]any{
		"message": "turn completed (success)",
		"usage": map[string]any{
			"input_tokens":  float64(4000),
			"output_tokens": float64(2000),
		},
	}, turn, nil, nil, patchFn)

	if turn.Status != "completed" {
		t.Fatalf("turn.Status = %q, want completed", turn.Status)
	}
	if turn.TurnUsage.TotalTokens != 12000 || turn.TurnUsage.CostUSD != 0.025 {
		t.Fatalf("expected EventWorkerUsage not to be double-counted, got %+v", turn.TurnUsage)
	}
	if patchCount == 0 {
		t.Fatalf("expected final card patch on turn completed")
	}

	// Step 3: Fallback when no EventWorkerUsage arrived before turn completed
	turnFallback := &liveTurnState{
		SessionID:  "sess_ev_usage_fallback",
		WorkerName: "agy",
		ModelName:  "gemini-3-pro",
		Status:     "running",
		StartedAt:  now.Add(-75 * time.Second),
	}
	s.activeTurns[turnFallback.SessionID] = turnFallback
	s.handleInteractiveTurnEvent(context.Background(), core.CanonicalEvent{
		SessionID: turnFallback.SessionID,
		Type:      core.EventSystemNotice,
		Worker:    "agy",
	}, map[string]any{
		"message": "turn completed",
		"usage": map[string]any{
			"input_tokens":      float64(3000),
			"cache_read_tokens": float64(5000),
			"output_tokens":     float64(1000),
		},
	}, turnFallback, nil, nil, patchFn)

	if turnFallback.TurnUsage.TotalTokens != 9000 || turnFallback.TurnUsage.CostUSD <= 0 {
		t.Fatalf("expected fallback raw usage to populate TurnUsage, got %+v", turnFallback.TurnUsage)
	}
}

type replayUsageCtrl struct {
	fakeCtrl
	replayed []core.CanonicalEvent
}

func (r *replayUsageCtrl) ReplayEvents(_ context.Context, _ string, _ uint64) ([]core.CanonicalEvent, error) {
	return r.replayed, nil
}

func TestFeishuUsageReviewRegressions(t *testing.T) {
	// P1-1: Re-price non-default model when driver emitted empty `model` with adapter-default cost_usd.
	defaultPro := core.TokenUsage{UncachedInput: 100_000, Output: 10_000}
	defaultPro.Normalize("agy", "")
	uFlash, ok := parseFeishuUsageMap(map[string]any{
		"uncached_input": float64(100_000),
		"output":         float64(10_000),
		"total_tokens":   float64(110_000),
		"cost_usd":       defaultPro.CostUSD,
	}, "agy", "gemini-3-flash")
	if !ok {
		t.Fatal("expected flash usage to parse")
	}
	wantFlash := core.EstimateCostUSD("agy", "gemini-3-flash", uFlash)
	if uFlash.CostUSD >= defaultPro.CostUSD || uFlash.CostUSD != wantFlash {
		t.Fatalf("expected gemini-3-flash re-pricing (%v), got %v (default pro was %v)", wantFlash, uFlash.CostUSD, defaultPro.CostUSD)
	}

	// P1-2a: Multi-turn cumulative agy/codex computes per-turn delta instead of cumulative total.
	s := NewSurface(&fakeMessenger{}, "ou_owner")
	t1 := &liveTurnState{SessionID: "sess_cum", WorkerName: "agy", ModelName: "gemini-3-pro", Status: "running", StartedAt: time.Now()}
	s.recordTurnUsage(context.Background(), t1, "sess_cum", "agy", 10, map[string]any{
		"uncached_input": float64(20_000),
		"cache_read":     float64(80_000),
		"output":         float64(2_000),
		"total_tokens":   float64(102_000),
	}, true)
	if t1.TurnUsage.TotalTokens != 102_000 {
		t.Fatalf("turn 1 tokens = %d, want 102000", t1.TurnUsage.TotalTokens)
	}

	t2 := &liveTurnState{SessionID: "sess_cum", WorkerName: "agy", ModelName: "gemini-3-pro", Status: "running", StartedAt: time.Now()}
	s.recordTurnUsage(context.Background(), t2, "sess_cum", "agy", 20, map[string]any{
		"uncached_input": float64(21_000),
		"cache_read":     float64(90_000),
		"output":         float64(2_500),
		"total_tokens":   float64(113_500),
	}, true)
	if t2.TurnUsage.TotalTokens != 11_500 || t2.TurnUsage.UncachedInput != 1_000 || t2.TurnUsage.CacheRead != 10_000 || t2.TurnUsage.Output != 500 {
		t.Fatalf("turn 2 expected per-turn delta (11500), got %+v", t2.TurnUsage)
	}

	// P1-2b: Fresh Surface after axond restart seeds cumulative watermark from ReplayEvents.
	sRestart := NewSurface(&fakeMessenger{}, "ou_owner")
	sRestart.ctrl = &replayUsageCtrl{
		replayed: []core.CanonicalEvent{
			{
				Seq:       10,
				SessionID: "sess_restart",
				Type:      core.EventWorkerUsage,
				Worker:    "codex",
				Payload:   json.RawMessage(`{"uncached_input":50000,"cache_read":200000,"output":5000,"total_tokens":255000}`),
			},
		},
	}
	tAfterRestart := &liveTurnState{SessionID: "sess_restart", WorkerName: "codex", ModelName: "gpt-5-mini", Status: "running", StartedAt: time.Now()}
	sRestart.recordTurnUsage(context.Background(), tAfterRestart, "sess_restart", "codex", 25, map[string]any{
		"uncached_input": float64(52_000),
		"cache_read":     float64(210_000),
		"output":         float64(6_000),
		"total_tokens":   float64(268_000),
	}, true)
	if tAfterRestart.TurnUsage.TotalTokens != 13_000 || tAfterRestart.TurnUsage.Output != 1_000 {
		t.Fatalf("post-restart turn expected delta (13000), got %+v", tAfterRestart.TurnUsage)
	}

	// P1-3: Omit misleading "预估 $0.00" when TotalTokens > 0 and CostUSD == 0.
	lineNoCost := formatTurnUsageLine(core.TokenUsage{TotalTokens: 50_000, CostUSD: 0}, "1min 5s")
	if strings.Contains(lineNoCost, "$0.00") || strings.Contains(lineNoCost, "预估") {
		t.Fatalf("expected zero-cost usage line to omit '预估 $0.00', got: %q", lineNoCost)
	}
	if !strings.Contains(lineNoCost, "50.0K tokens") || !strings.Contains(lineNoCost, "耗时 1min 5s") {
		t.Fatalf("unexpected zero-cost usage line: %q", lineNoCost)
	}

	// P2-2: Mixed keys (input_tokens + cache_read without uncached_input) must not drop input_tokens.
	uMixed, ok := parseFeishuUsageMap(map[string]any{
		"input_tokens":  float64(4000),
		"cache_read":    float64(2000),
		"output_tokens": float64(500),
	}, "agy", "gemini-3-pro")
	if !ok || uMixed.UncachedInput != 4000 || uMixed.CacheRead != 2000 || uMixed.TotalTokens != 6500 {
		t.Fatalf("mixed-key usage map dropped input_tokens: %+v", uMixed)
	}
}

func TestDeferredBatchPatchesOriginalCardAfterRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bindings.json")
	msg := &fakeInteractiveMessenger{}
	send := func(status string, done int) {
		s := NewSurface(msg, "ou_owner")
		s.SetBindingsFile(path)
		items := []any{map[string]any{"status": status, "preset_name": "专家"}}
		s.upsertBatchProgressCardToFeishu(ctx, "batch_restart", done, 1, 0, items, msg)
	}
	send("deferred", 0)
	send("running", 0)
	send("completed", 1)
	if len(msg.sentCards) != 1 || len(msg.patchedCardIDs) != 2 {
		t.Fatalf("expected one card with two patches, got %d sent, %d patched", len(msg.sentCards), len(msg.patchedCardIDs))
	}
	for _, id := range msg.patchedCardIDs {
		if id != "om_card_sent" {
			t.Fatalf("unexpected patch target %q", id)
		}
	}
	raw, _ := json.Marshal(msg.sentCards[0])
	if !strings.Contains(string(raw), "请勿重复派发") {
		t.Fatalf("missing deferred status in %s", raw)
	}
}

func TestBatchProgressReportsPartialFailure(t *testing.T) {
	raw, _ := json.Marshal(buildBatchProgressCard("mixed", 2, 2, 1, nil))
	if !strings.Contains(string(raw), "1 项异常") || strings.Contains(string(raw), "全部完成") {
		t.Fatalf("wrong batch status: %s", raw)
	}
}

type feishuInlineDelegateCtrl struct {
	*fakeCtrl
	delegatedParent string
	delegatedText   string
	sentPrompts     []string
}

func (c *feishuInlineDelegateCtrl) TryInlinePresetDelegate(_ context.Context, parentSessionID, _, text string, _ []core.Attachment, _ string) (core.DelegationTask, bool, string, error) {
	dir, ok := core.ParseInlinePresetDirective(text)
	if dir.Escaped {
		return core.DelegationTask{}, false, dir.CleanText, nil
	}
	if !ok || dir.Target != "rsi" {
		return core.DelegationTask{}, false, text, nil
	}
	c.delegatedParent = parentSessionID
	c.delegatedText = text
	return core.DelegationTask{
		ID:              "dlg_fs_1",
		ParentSessionID: parentSessionID,
		ChildSessionID:  "sess_child_fs_rsi",
		PresetID:        "rsi",
		PresetName:      "RSI 自进化工程师",
		PresetAvatar:    "🔄",
		Worker:          "agy",
		Status:          "running",
	}, true, "", nil
}

func (c *feishuInlineDelegateCtrl) SendPrompt(_ context.Context, sessionID, surface, text string) error {
	c.sentPrompts = append(c.sentPrompts, sessionID+":"+text)
	return c.fakeCtrl.SendPrompt(context.Background(), sessionID, surface, text)
}

func TestFeishuExistingSessionInlinePresetMention(t *testing.T) {
	ctx := context.Background()
	msg := &fakeMessenger{}
	s := NewSurface(msg, "ou_owner")
	fc := &fakeCtrl{
		bus: core.NewEventBus(),
		sessions: map[string]core.Session{
			"sess_parent_dm":    {ID: "sess_parent_dm", Title: "业务排障", ActiveWorker: core.WorkerBinding{AdapterName: "agy"}},
			"sess_child_fs_rsi": {ID: "sess_child_fs_rsi", Title: "RSI", RepoPath: "/home/u/projects/axon", ActiveWorker: core.WorkerBinding{AdapterName: "agy"}},
		},
	}
	ctrl := &feishuInlineDelegateCtrl{fakeCtrl: fc}
	s.ctrl = ctrl
	s.bindDM(ctx, "oc_dm_1", "om_0", "ou_owner", "sess_parent_dm")

	// Send bare `@rsi` inside existing DM session -> delegates without calling SendPrompt on parent.
	s.HandleIncomingMessage(ctx, lark.MessageEvent{
		MessageID: "om_1",
		ChatID:    "oc_dm_1",
		ChatType:  "p2p",
		SenderID:  "ou_owner",
		Content:   "@rsi",
	})
	if ctrl.delegatedParent != "sess_parent_dm" || ctrl.delegatedText != "@rsi" {
		t.Fatalf("expected inline delegation on sess_parent_dm, got parent=%q text=%q", ctrl.delegatedParent, ctrl.delegatedText)
	}
	if len(ctrl.sentPrompts) != 0 {
		t.Fatalf("expected parent SendPrompt not called when delegated, got %v", ctrl.sentPrompts)
	}
	if len(msg.replies) == 0 || !strings.Contains(msg.replies[len(msg.replies)-1], "sess_child_fs_rsi") || !strings.Contains(msg.replies[len(msg.replies)-1], "axon") {
		t.Fatalf("expected delegation confirmation mentioning child session and repo, got %+v", msg.replies)
	}

	// Non-owner in a bound group thread MUST NOT trigger inline preset delegation.
	ctrl.delegatedParent = ""
	ctrl.delegatedText = ""
	s.bindThreadMode(ctx, "oc_grp_1", "om_root_1", "omt_1", "om_root_1", "sess_parent_dm", "", true)
	s.HandleIncomingMessage(ctx, lark.MessageEvent{
		MessageID: "om_2",
		RootID:    "om_root_1",
		ThreadID:  "omt_1",
		ChatID:    "oc_grp_1",
		ChatType:  "group",
		SenderID:  "ou_coworker",
		Content:   "@rsi 排查问题",
	})
	if ctrl.delegatedParent != "" {
		t.Fatalf("expected non-owner group @rsi NOT to trigger delegation, got parent=%q", ctrl.delegatedParent)
	}
}

type fakeMediaDownloadMessenger struct {
	fakeInteractiveMessenger
	dlName string
	dlData []byte
}

func (f *fakeMediaDownloadMessenger) UploadImage(_ context.Context, _ string) (string, error) {
	return "img_v3_test", nil
}

func (f *fakeMediaDownloadMessenger) DownloadMessageResource(_ context.Context, _, _, _ string) ([]byte, string, error) {
	return f.dlData, f.dlName, nil
}

type fakeAttachmentCtrl struct {
	*fakeCtrl
	savedNames []string
}

func (c *fakeAttachmentCtrl) SaveSessionAttachment(_ context.Context, _ string, filename string, data []byte) (core.Attachment, error) {
	c.savedNames = append(c.savedNames, filename)
	return core.Attachment{
		ID:       "att_test",
		Name:     filename,
		Path:     "/tmp/" + filename,
		Kind:     "image",
		MimeType: "image/jpeg",
		Size:     int64(len(data)),
	}, nil
}

func (c *fakeAttachmentCtrl) SendPromptWithAttachments(_ context.Context, _, _, _, _ string, _ []core.Attachment) (bool, error) {
	return false, nil
}

func TestDownloadIncomingAttachmentsUsesSniffedExtForPostImages(t *testing.T) {
	ctx := context.Background()
	msg := &fakeMediaDownloadMessenger{
		dlName: "feishu_image.jpg",
		dlData: []byte{0xFF, 0xD8, 0xFF, 0xE0},
	}
	ctrl := &fakeAttachmentCtrl{fakeCtrl: &fakeCtrl{bus: core.NewEventBus(), sessions: map[string]core.Session{}}}
	surf := NewSurface(msg, "ou_owner")
	surf.ctrl = ctrl

	saved := surf.downloadIncomingAttachments(ctx, "sess_1", "om_1", []lark.MessageAttachment{
		{Type: "image", FileKey: "img_1", FileName: "post_image_1.png"},
		{Type: "image", FileKey: "img_2", FileName: "image.png"},
		{Type: "image", FileKey: "img_3", FileName: "custom_diagram.png"},
	})
	if len(saved) != 3 {
		t.Fatalf("expected 3 saved attachments, got %d", len(saved))
	}
	want := []string{"post_image_1.jpg", "feishu_image.jpg", "custom_diagram.png"}
	for i, w := range want {
		if ctrl.savedNames[i] != w {
			t.Fatalf("savedNames[%d] = %q, want %q (all=%v)", i, ctrl.savedNames[i], w, ctrl.savedNames)
		}
	}
}

type feishuForkCtrl struct {
	*fakeCtrl
	forkSource string
	forkOpts   core.ForkSessionOptions
}

func (c *feishuForkCtrl) ForkSession(_ context.Context, sessionID string, opts core.ForkSessionOptions) (core.Session, error) {
	c.forkSource = sessionID
	c.forkOpts = opts
	title := opts.Title
	if title == "" {
		title = "原会话 (Fork)"
	}
	sess := core.Session{
		ID:                  "sess_fork_fs_1",
		Title:               title,
		ForkedFromSessionID: sessionID,
		Status:              core.SessionIdle,
		ActiveWorker:        core.WorkerBinding{AdapterName: "codex"},
	}
	if c.sessions == nil {
		c.sessions = map[string]core.Session{}
	}
	c.sessions[sess.ID] = sess
	return sess, nil
}

func TestFeishuForkSlashCommand(t *testing.T) {
	ctx := context.Background()
	ctrl := &feishuForkCtrl{
		fakeCtrl: &fakeCtrl{
			bus: core.NewEventBus(),
			sessions: map[string]core.Session{
				"sess_dm_src": {
					ID:           "sess_dm_src",
					Title:        "原会话",
					Status:       core.SessionIdle,
					ActiveWorker: core.WorkerBinding{AdapterName: "codex"},
				},
			},
		},
	}
	msg := &fakeMessenger{}
	s := NewSurface(msg, "ou_owner")
	s.ctrl = ctrl
	s.bindDM(ctx, "oc_dm_1", "om_0", "ou_owner", "sess_dm_src")

	s.HandleIncomingMessage(ctx, lark.MessageEvent{
		MessageID: "om_fork_1",
		ChatID:    "oc_dm_1",
		ChatType:  "p2p",
		SenderID:  "ou_owner",
		Content:   "/fork 方案二分支",
	})

	if ctrl.forkSource != "sess_dm_src" || ctrl.forkOpts.Title != "方案二分支" {
		t.Fatalf("unexpected ForkSession call: source=%q opts=%+v", ctrl.forkSource, ctrl.forkOpts)
	}
	if len(msg.replies) == 0 || !strings.Contains(msg.replies[len(msg.replies)-1], "sess_fork_fs_1") {
		t.Fatalf("expected reply containing forked session ID, got %+v", msg.replies)
	}

	// Non-owner member in a public group thread MUST NOT be able to run /fork.
	ctrl.forkSource = ""
	ctrl.forkOpts = core.ForkSessionOptions{}
	s.bindThreadMode(ctx, "oc_grp_fork", "om_root_f", "omt_f", "om_root_f", "sess_dm_src", "", true)
	s.HandleIncomingMessage(ctx, lark.MessageEvent{
		MessageID: "om_fork_nonowner",
		RootID:    "om_root_f",
		ThreadID:  "omt_f",
		ChatID:    "oc_grp_fork",
		ChatType:  "group",
		SenderID:  "ou_coworker",
		Content:   "/fork steal",
	})
	if ctrl.forkSource != "" {
		t.Fatalf("expected non-owner /fork in group to be rejected, got forkSource=%q", ctrl.forkSource)
	}
}

type fakeSuperWorldCtrl struct {
	*fakeCtrl
	superSess core.Session
	worldOv   core.WorldOverview
}

func (c *fakeSuperWorldCtrl) GetOrCreateSuperSession(_ context.Context) (core.Session, error) {
	if c.sessions == nil {
		c.sessions = map[string]core.Session{}
	}
	c.sessions[c.superSess.ID] = c.superSess
	return c.superSess, nil
}

func (c *fakeSuperWorldCtrl) GetWorldOverview(_ context.Context, _ string) (core.WorldOverview, error) {
	return c.worldOv, nil
}

func TestFeishuRequestIDExactMatchPreventsCrossGroupCrosstalk(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bus := core.NewEventBus()
	msg := &fakeInteractiveMessenger{}
	ctrl := &fakeCtrl{
		bus: bus,
		sessions: map[string]core.Session{
			"sess_shared_brain": {
				ID:           "sess_shared_brain",
				Title:        "中枢主脑 · Axon Core",
				IsSuper:      true,
				ActiveWorker: core.WorkerBinding{AdapterName: "agy"},
			},
		},
	}
	surf := NewSurface(msg, "ou_owner")
	if err := surf.Start(ctx, bus, ctrl); err != nil {
		t.Fatalf("start: %v", err)
	}

	// Queue Group A and Group B targets on the same session in order A then B.
	surf.RegisterAutoReplyTarget(ctx, core.AutoDispatchRecord{
		ID:          "req_grp_A",
		Kind:        "self_command",
		ChatID:      "oc_grp_A",
		ChatName:    "Group A",
		MessageID:   "om_msg_A",
		Trigger:     "/axon",
		Target:      "群话题 · Group A",
		SessionID:   "sess_shared_brain",
		ReplyAsUser: true,
	})
	surf.RegisterAutoReplyTarget(ctx, core.AutoDispatchRecord{
		ID:          "req_grp_B",
		Kind:        "self_command",
		ChatID:      "oc_grp_B",
		ChatName:    "Group B",
		MessageID:   "om_msg_B",
		Trigger:     "/axon",
		Target:      "群话题 · Group B",
		SessionID:   "sess_shared_brain",
		ReplyAsUser: true,
	})
	// Also queue a third request to verify FailAutoReplyTarget only removes the exact request_id.
	surf.RegisterAutoReplyTarget(ctx, core.AutoDispatchRecord{
		ID:          "req_grp_C",
		Kind:        "self_command",
		ChatID:      "oc_grp_C",
		ChatName:    "Group C",
		MessageID:   "om_msg_C",
		Trigger:     "/axon",
		Target:      "群话题 · Group C",
		SessionID:   "sess_shared_brain",
		ReplyAsUser: true,
	})
	surf.FailAutoReplyTarget(ctx, "sess_shared_brain", "req_grp_C", "boom")

	surf.mu.RLock()
	if got := len(surf.autoReplyQueue["sess_shared_brain"]); got != 2 {
		surf.mu.RUnlock()
		t.Fatalf("expected FailAutoReplyTarget(req_grp_C) to leave A and B intact (len=2), got %d", got)
	}
	cardA := surf.autoReplyQueue["sess_shared_brain"][0].SourceCardMsgID
	cardB := surf.autoReplyQueue["sess_shared_brain"][1].SourceCardMsgID
	surf.mu.RUnlock()

	// 1. Out-of-order execution: Group B (req_grp_B) runs BEFORE Group A!
	bus.Publish(core.CanonicalEvent{
		Seq: 1, SessionID: "sess_shared_brain", Type: core.EventUserMessage, SourceSurface: "feishu-self-cmd", Worker: "agy",
		Payload: json.RawMessage(`{"text":"B question","request_id":"req_grp_B"}`),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 2, SessionID: "sess_shared_brain", Type: core.EventWorkerDelta, Worker: "agy",
		Payload: json.RawMessage(`{"delta":"ANSWER_FOR_GROUP_B"}`),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 3, SessionID: "sess_shared_brain", Type: core.EventSystemNotice, Worker: "agy",
		Payload: json.RawMessage(`{"message":"turn completed"}`),
	})
	time.Sleep(150 * time.Millisecond)

	// Verify B's reply landed strictly on cardB, NEVER on cardA, and req_grp_A is still queued!
	msg.mu.Lock()
	bMatched := false
	for i, pid := range msg.patchedCardIDs {
		raw, _ := json.Marshal(msg.patchedCards[i])
		if pid == cardA && strings.Contains(string(raw), "ANSWER_FOR_GROUP_B") {
			msg.mu.Unlock()
			t.Fatalf("CROSSTALK: Group B answer leaked into Group A card %s!", cardA)
		}
		if pid == cardB && strings.Contains(string(raw), "ANSWER_FOR_GROUP_B") {
			bMatched = true
		}
	}
	msg.mu.Unlock()
	if !bMatched {
		t.Fatalf("expected Group B card %s to receive ANSWER_FOR_GROUP_B", cardB)
	}

	// 2. Unmatched non-empty request_id AND legacy empty request_id MUST NOT steal req_grp_A!
	bus.Publish(core.CanonicalEvent{
		Seq: 4, SessionID: "sess_shared_brain", Type: core.EventUserMessage, SourceSurface: "feishu-self-cmd", Worker: "agy",
		Payload: json.RawMessage(`{"text":"stranger","request_id":"req_unknown_999"}`),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 5, SessionID: "sess_shared_brain", Type: core.EventUserMessage, SourceSurface: "feishu-self-cmd", Worker: "agy",
		Payload: json.RawMessage(`{"text":"legacy no req id"}`),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 6, SessionID: "sess_shared_brain", Type: core.EventSystemNotice, Worker: "agy",
		Payload: json.RawMessage(`{"message":"turn completed"}`),
	})
	time.Sleep(100 * time.Millisecond)

	surf.mu.RLock()
	remaining := append([]autoReplyTarget(nil), surf.autoReplyQueue["sess_shared_brain"]...)
	surf.mu.RUnlock()
	if len(remaining) != 1 || remaining[0].RequestID != "req_grp_A" {
		t.Fatalf("expected req_grp_A to remain untouched after unmatched/legacy events, got %+v", remaining)
	}

	// 3. Finally req_grp_A arrives and lands strictly on cardA!
	bus.Publish(core.CanonicalEvent{
		Seq: 7, SessionID: "sess_shared_brain", Type: core.EventUserMessage, SourceSurface: "feishu-self-cmd", Worker: "agy",
		Payload: json.RawMessage(`{"text":"A question","request_id":"req_grp_A"}`),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 8, SessionID: "sess_shared_brain", Type: core.EventWorkerDelta, Worker: "agy",
		Payload: json.RawMessage(`{"delta":"ANSWER_FOR_GROUP_A"}`),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 9, SessionID: "sess_shared_brain", Type: core.EventSystemNotice, Worker: "agy",
		Payload: json.RawMessage(`{"message":"turn completed"}`),
	})
	time.Sleep(150 * time.Millisecond)

	msg.mu.Lock()
	aMatched := false
	for i, pid := range msg.patchedCardIDs {
		raw, _ := json.Marshal(msg.patchedCards[i])
		if pid == cardA && strings.Contains(string(raw), "ANSWER_FOR_GROUP_A") {
			aMatched = true
		}
	}
	msg.mu.Unlock()
	if !aMatched {
		t.Fatalf("expected Group A card %s to receive ANSWER_FOR_GROUP_A", cardA)
	}
}

func TestFeishuMergeForwardDoesNotHijackDMDefaultBinding(t *testing.T) {
	ctx := context.Background()
	bus := core.NewEventBus()
	msg := &fakeInteractiveMessenger{}
	ctrl := &fakeSuperWorldCtrl{
		fakeCtrl: &fakeCtrl{
			bus: bus,
			sessions: map[string]core.Session{
				"sess_dm_coding": {
					ID:           "sess_dm_coding",
					Title:        "日常编码会话",
					Status:       core.SessionIdle,
					ActiveWorker: core.WorkerBinding{AdapterName: "codex"},
				},
			},
		},
		superSess: core.Session{
			ID:           "sess_super_brain",
			Title:        "中枢主脑 · Axon Core",
			IsSuper:      true,
			Status:       core.SessionIdle,
			ActiveWorker: core.WorkerBinding{AdapterName: "agy"},
		},
	}
	surf := NewSurface(msg, "ou_owner")
	surf.ctrl = ctrl
	surf.bindDM(ctx, "oc_dm_owner", "om_dm_init", "ou_owner", "sess_dm_coding")

	// 1. Owner forwards a merge_forward chat bundle in DM -> routes to SuperBrain, MUST NOT hijack DM default binding!
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID:      "oc_dm_owner",
		ChatType:    "p2p",
		MessageID:   "om_fwd_1",
		MessageType: "merge_forward",
		SenderID:    "ou_owner",
		Content:     "[Alice] 线上 OOM 了\n[Bob] 看下日志",
	})
	if len(ctrl.prompts) != 1 || !strings.HasPrefix(ctrl.prompts[0], "sess_super_brain:") {
		t.Fatalf("expected merge_forward to route to sess_super_brain, got prompts=%v", ctrl.prompts)
	}
	if bound := surf.resolveBoundSession("oc_dm_owner", "", "ou_owner"); bound != "sess_dm_coding" {
		t.Fatalf("expected DM default binding to stay on sess_dm_coding (no sticky hijack), got %q", bound)
	}

	// 2. Subsequent plain-text DM message MUST still route to original sess_dm_coding!
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID:      "oc_dm_owner",
		ChatType:    "p2p",
		MessageID:   "om_dm_plain_2",
		MessageType: "text",
		SenderID:    "ou_owner",
		Content:     "继续改刚才那个函数",
	})
	if len(ctrl.prompts) != 2 || !strings.HasPrefix(ctrl.prompts[1], "sess_dm_coding:") {
		t.Fatalf("expected next plain DM text to route to sess_dm_coding, got prompts=%v", ctrl.prompts)
	}

	// 3. Quote-replying the forwarded message (or its reply card) MUST route directly to sess_super_brain!
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID:      "oc_dm_owner",
		ChatType:    "p2p",
		MessageID:   "om_quote_fwd",
		ParentID:    "om_fwd_1",
		MessageType: "text",
		SenderID:    "ou_owner",
		Content:     "帮我再追问一下根因",
	})
	if len(ctrl.prompts) != 3 || !strings.HasPrefix(ctrl.prompts[2], "sess_super_brain:") {
		t.Fatalf("expected quote-reply on forwarded card to route to sess_super_brain, got prompts=%v", ctrl.prompts)
	}
}

func TestFeishuNormalGroupAxonCardPhaseTextNotMisleading(t *testing.T) {
	ctx := context.Background()
	bus := core.NewEventBus()
	msg := &fakeInteractiveMessenger{}
	ctrl := &fakeCtrl{
		bus: bus,
		sessions: map[string]core.Session{
			"sess_grp_topic": {
				ID:           "sess_grp_topic",
				Title:        "[群·项目讨论] 查日志",
				IsSuper:      false,
				ActiveWorker: core.WorkerBinding{AdapterName: "pi"},
			},
			"sess_super_1": {
				ID:           "sess_super_1",
				Title:        "中枢主脑 · Axon Core",
				IsSuper:      true,
				ActiveWorker: core.WorkerBinding{AdapterName: "agy"},
			},
		},
	}
	surf := NewSurface(msg, "ou_owner")
	surf.ctrl = ctrl
	surf.SetPublicGroupTraceMode(PublicTracePhaseOnly)

	// Verify exact phase text selection for non-super vs super sessions.
	if got := initialSourceCardPhaseText(false); got != "正在拉取群聊上下文并分析..." {
		t.Fatalf("expected normal group phase text '正在拉取群聊上下文并分析...', got %q", got)
	}
	if got := initialSourceCardPhaseText(true); got != "正在拉取群聊上下文并调度中枢主脑..." {
		t.Fatalf("expected super session phase text '正在拉取群聊上下文并调度中枢主脑...', got %q", got)
	}

	// Non-super group thread session card MUST NOT mention "调度中枢主脑".
	surf.sendInitialSourceLiveCard(ctx, core.AutoDispatchRecord{
		ID:          "ad_grp_1",
		ChatID:      "oc_normal_grp",
		MessageID:   "om_grp_msg_1",
		Target:      "群话题 · 项目讨论",
		SessionID:   "sess_grp_topic",
		ReplyAsUser: true,
	})
	surf.sendInitialSourceLiveCard(ctx, core.AutoDispatchRecord{
		ID:          "ad_super_1",
		ChatID:      "oc_normal_grp",
		MessageID:   "om_grp_msg_2",
		Target:      "中枢主脑 · Axon Core",
		SessionID:   "sess_super_1",
		ReplyAsUser: true,
	})

	msg.mu.Lock()
	defer msg.mu.Unlock()
	if len(msg.repliedCards) != 2 {
		t.Fatalf("expected 2 initial live cards, got %d", len(msg.repliedCards))
	}
	rawNormal, _ := json.Marshal(msg.repliedCards[0])
	if strings.Contains(string(rawNormal), "调度中枢主脑") || strings.Contains(string(rawNormal), "中枢主脑") {
		t.Fatalf("normal group card must NOT contain misleading SuperBrain copy, got %s", string(rawNormal))
	}
}

func TestFeishuDMSuperSlashCommandAndAckToast(t *testing.T) {
	ctx := context.Background()
	bus := core.NewEventBus()
	msg := &fakeInteractiveMessenger{}
	ctrl := &fakeSuperWorldCtrl{
		fakeCtrl: &fakeCtrl{
			bus: bus,
			sessions: map[string]core.Session{
				"sess_dm_default": {
					ID:           "sess_dm_default",
					Title:        "普通会话",
					Status:       core.SessionIdle,
					ActiveWorker: core.WorkerBinding{AdapterName: "codex"},
				},
			},
			decisions: map[string]core.DecisionCard{
				"dec_ack_1": {
					ID:        "dec_ack_1",
					SessionID: "sess_super_brain",
					Kind:      core.DecisionKindOpt,
					Title:     "告警已恢复",
					Summary:   "自动恢复完成。",
					State:     core.DecisionStatePending,
					Options: []core.DecisionOption{
						{Key: "opt_1", Label: "立即重跑", Style: "primary", Effect: core.DecisionEffectExecute},
						{Key: "ack_1", Label: "确认知悉并归档", Style: "default", Effect: core.DecisionEffectAck},
					},
				},
			},
		},
		superSess: core.Session{
			ID:           "sess_super_brain",
			Title:        "中枢主脑 · Axon Core",
			IsSuper:      true,
			Status:       core.SessionIdle,
			ActiveWorker: core.WorkerBinding{AdapterName: "gemini", Model: "gemini-2.5-pro"},
		},
		worldOv: core.WorldOverview{
			Zone: core.WorldZoneCorp,
			Counts: core.WorldCounts{
				Active:        3,
				WaitingUser:   1,
				Investigating: 2,
				Resolved24h:   4,
			},
			Cases: []core.Case{
				{ID: "case_1", Priority: "P0", Kind: core.CaseKindIncident, Title: "Acme OOM", NextAction: "确认调大内存"},
			},
		},
	}
	surf := NewSurface(msg, "ou_owner")
	surf.ctrl = ctrl
	surf.bindDM(ctx, "oc_dm_owner", "om_init", "ou_owner", "sess_dm_default")

	// 1. `/super` without task -> renders World Board / SuperBrain overview card!
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID:    "oc_dm_owner",
		ChatType:  "p2p",
		MessageID: "om_super_status",
		SenderID:  "ou_owner",
		Content:   "/super",
	})
	msg.mu.Lock()
	if len(msg.repliedCards) != 1 {
		msg.mu.Unlock()
		t.Fatalf("expected 1 status card for /super, got %d", len(msg.repliedCards))
	}
	rawStatus, _ := json.Marshal(msg.repliedCards[0])
	msg.mu.Unlock()
	if !strings.Contains(string(rawStatus), "活态势板") || !strings.Contains(string(rawStatus), "Acme OOM") {
		t.Fatalf("expected /super status card to include World Overview & case title, got %s", string(rawStatus))
	}

	// 2. `/super <task>` in DM -> dispatches directly to SuperBrain with live card and non-empty request_id!
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID:    "oc_dm_owner",
		ChatType:  "p2p",
		MessageID: "om_super_task",
		SenderID:  "ou_owner",
		Content:   "/super 帮我汇总今天的告警",
	})
	if len(ctrl.prompts) != 1 || ctrl.prompts[0] != "sess_super_brain:帮我汇总今天的告警" {
		t.Fatalf("expected /super <task> to dispatch to sess_super_brain, got prompts=%v", ctrl.prompts)
	}
	if ctrl.lastRequestID == "" {
		t.Fatalf("expected /super <task> to attach non-empty request_id to ctx")
	}
	if bound := surf.resolveBoundSession("oc_dm_owner", "", "ou_owner"); bound != "sess_dm_default" {
		t.Fatalf("expected /super in DM not to overwrite default DM binding, got %q", bound)
	}

	// 3. Silent-ack decision option shows archive toast; execute option shows推进 toast!
	ackRes := surf.HandleCardAction(ctx, lark.CardActionEvent{
		OperatorOpenID: "ou_owner",
		ChatID:         "oc_dm_owner",
		Value: map[string]any{
			"action":      "resolve_decision",
			"decision_id": "dec_ack_1",
			"option":      "确认知悉并归档",
		},
	})
	if ackRes == nil || ackRes.ToastText != "已归档「确认知悉并归档」" {
		t.Fatalf("expected silent-ack toast '已归档「确认知悉并归档」', got %+v", ackRes)
	}
	execRes := surf.HandleCardAction(ctx, lark.CardActionEvent{
		OperatorOpenID: "ou_owner",
		ChatID:         "oc_dm_owner",
		Value: map[string]any{
			"action":      "resolve_decision",
			"decision_id": "dec_ack_1",
			"option":      "立即重跑",
		},
	})
	if execRes == nil || execRes.ToastText != "已确认「立即重跑」，中枢主脑已开始推进" {
		t.Fatalf("expected execute toast '已确认「立即重跑」，中枢主脑已开始推进', got %+v", execRes)
	}
}

func TestCoworkerGroupMentionForcesBotCardAndMenuControlPanel(t *testing.T) {
	ctx := context.Background()
	msg := &fakeInteractiveMessenger{}
	ctrl := &fakeCtrl{
		bus: core.NewEventBus(),
		sessions: map[string]core.Session{
			"sess_1": {ID: "sess_1", Title: "Demo", Status: core.SessionRunning, ActiveWorker: core.WorkerBinding{AdapterName: "codex"}},
		},
	}
	surf := NewSurface(msg, "ou_owner")
	surf.ctrl = ctrl

	var capturedContent string
	surf.SetSelfCommandHandler(func(_ context.Context, ev lark.MessageEvent) bool {
		if strings.HasPrefix(strings.TrimSpace(ev.Content), "/a ") {
			capturedContent = ev.Content
			return true
		}
		return false
	})

	// 1. Owner @Axon in coworker group MUST inject `--as-bot` so it ALWAYS renders button-free privacy Bot card.
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID:      "oc_coworker_grp",
		ChatType:    "group",
		MessageID:   "om_at_bot_1",
		SenderID:    "ou_owner",
		MentionsBot: true,
		Content:     "总结下上面的讨论",
	})
	if capturedContent != "/a --as-bot 总结下上面的讨论" {
		t.Fatalf("expected @Axon to route with --as-bot, got %q", capturedContent)
	}

	// 2. `/menu` in owner DM renders the unified Control Panel card with navigation buttons.
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID:    "oc_dm_owner",
		ChatType:  "p2p",
		MessageID: "om_menu_1",
		SenderID:  "ou_owner",
		Content:   "/menu",
	})
	msg.mu.Lock()
	if len(msg.repliedCards) != 1 {
		msg.mu.Unlock()
		t.Fatalf("expected 1 control panel card for /menu, got %d", len(msg.repliedCards))
	}
	rawCard, _ := json.Marshal(msg.repliedCards[0])
	msg.mu.Unlock()
	if !strings.Contains(string(rawCard), "Axon 飞书控制台") || !strings.Contains(string(rawCard), "open_sessions") || !strings.Contains(string(rawCard), "open_engine") {
		t.Fatalf("expected /menu control panel card with quick action buttons, got %s", string(rawCard))
	}
}

type fakeDecisionBindingStore struct {
	workspaces []core.FeishuWorkspace
	rows       []struct {
		kind, key, sid string
		pub            bool
	}
	threads map[string]core.FeishuThreadBinding
}

func (f *fakeDecisionBindingStore) UpsertFeishuWorkspace(_ context.Context, ws core.FeishuWorkspace) (core.FeishuWorkspace, error) {
	f.workspaces = append(f.workspaces, ws)
	return ws, nil
}
func (f *fakeDecisionBindingStore) ListFeishuWorkspaces(_ context.Context) ([]core.FeishuWorkspace, error) {
	return f.workspaces, nil
}
func (f *fakeDecisionBindingStore) GetFeishuWorkspace(_ context.Context, chatID string) (core.FeishuWorkspace, bool, error) {
	for _, ws := range f.workspaces {
		if ws.ChatID == chatID {
			return ws, true, nil
		}
	}
	return core.FeishuWorkspace{}, false, nil
}
func (f *fakeDecisionBindingStore) GetFeishuWorkspaceByProject(_ context.Context, _ string) (core.FeishuWorkspace, bool, error) {
	return core.FeishuWorkspace{}, false, nil
}
func (f *fakeDecisionBindingStore) DeleteFeishuWorkspace(_ context.Context, _ string) error {
	return nil
}
func (f *fakeDecisionBindingStore) UpsertFeishuThreadBinding(_ context.Context, b core.FeishuThreadBinding) error {
	if f.threads == nil {
		f.threads = make(map[string]core.FeishuThreadBinding)
	}
	f.threads[b.BindKey] = b
	return nil
}
func (f *fakeDecisionBindingStore) GetFeishuThreadBinding(_ context.Context, bindKey string) (core.FeishuThreadBinding, bool, error) {
	b, ok := f.threads[bindKey]
	return b, ok, nil
}
func (f *fakeDecisionBindingStore) SaveFeishuSessionBinding(_ context.Context, kind, key, sid string, pub bool) error {
	f.rows = append(f.rows, struct {
		kind, key, sid string
		pub            bool
	}{kind: kind, key: key, sid: sid, pub: pub})
	return nil
}
func (f *fakeDecisionBindingStore) ListFeishuSessionBindings(_ context.Context, fn func(kind, key, sid string, pub bool)) error {
	for _, r := range f.rows {
		fn(r.kind, r.key, r.sid, r.pub)
	}
	return nil
}
func (f *fakeDecisionBindingStore) DeleteFeishuSessionBindingsBySession(_ context.Context, _ string) error {
	return nil
}

func TestFeishuDecisionClickRepliesUnderExactCardAndLatestBindingRestore(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bus := core.NewEventBus()
	msg := &fakeInteractiveMessenger{}
	card := core.DecisionCard{
		ID:        "dec_exact_1",
		SessionID: "sess_super_1",
		Kind:      core.DecisionKindOpt,
		Title:     "P1 批量爆发定界",
		Summary:   "发现 13 单同因失败。",
		Options: []core.DecisionOption{
			{Key: "opt_1", Label: "拟定升级文案", Style: "primary", Effect: core.DecisionEffectExecute},
			{Key: "ack_1", Label: "确认知悉并归档", Style: "default", Effect: core.DecisionEffectAck},
		},
		State: core.DecisionStatePending,
	}
	deliveryCard := core.DecisionCard{
		ID:        "dec_delivery_1",
		SessionID: "sess_super_1",
		Kind:      core.DecisionKindOpt,
		Title:     "两份沟通文案已拟好",
		Summary:   "1. 升级平台文案\n2. 止损提醒",
		Options: []core.DecisionOption{
			{Key: "ack_1", Label: "确认知悉并归档", Style: "default", Effect: core.DecisionEffectAck},
		},
		State: core.DecisionStatePending,
	}
	ctrl := &fakeCtrl{
		bus: bus,
		sessions: map[string]core.Session{
			"sess_super_1": {ID: "sess_super_1", Title: "中枢主脑 · Axon Core", IsSuper: true},
		},
		decisions: map[string]core.DecisionCard{
			card.ID:         card,
			deliveryCard.ID: deliveryCard,
		},
	}

	// Seed SQLite binding store with oldest -> newest root rows (simulating daemon restart).
	bStore := &fakeDecisionBindingStore{
		workspaces: []core.FeishuWorkspace{
			{ChatID: "oc_ws_topic", Name: "Axon · 并发工作台", ChatMode: "topic", OwnerOpenID: "ou_owner"},
		},
		rows: []struct {
			kind, key, sid string
			pub            bool
		}{
			{kind: "root", key: "om_ancient_dec18", sid: "sess_super_1", pub: false},
			{kind: "root", key: "om_recent_dec25", sid: "sess_super_1", pub: false},
		},
	}

	surf := NewSurface(msg, "ou_owner")
	surf.SetBindingStore(bStore)

	// 1. Verify startup binding restore uses the NEWEST root row, NOT the ancient Dec 18 row.
	surf.mu.RLock()
	restoredReplyTo := surf.sessionReply["sess_super_1"].ReplyTo
	surf.mu.RUnlock()
	if restoredReplyTo != "om_recent_dec25" {
		t.Fatalf("expected restored sessionReply.ReplyTo=om_recent_dec25, got %q", restoredReplyTo)
	}

	if err := surf.Start(ctx, bus, ctrl); err != nil {
		t.Fatalf("start: %v", err)
	}

	// 2. Push decision card to workspace topic group; fake SendCard returns "om_card_sent".
	cardPayload, _ := json.Marshal(card)
	bus.Publish(core.CanonicalEvent{
		Seq: 1, SessionID: card.SessionID, Type: core.EventDecisionCard, SourceSurface: "super_router", Payload: cardPayload,
	})
	time.Sleep(120 * time.Millisecond)

	// Overwrite sessionReply to simulate another intervening event — clicking dec_exact_1 MUST still reply under om_card_sent!
	surf.mu.Lock()
	surf.sessionReply["sess_super_1"] = feishuSessionReplyCtx{ChatID: "oc_ws_topic", ReplyTo: "om_other_unrelated_msg", InTopic: true}
	surf.mu.Unlock()

	// 3. Click execute option on Feishu -> registers request_id-scoped target -> EventUserMessage replies under om_card_sent.
	res := surf.HandleCardAction(ctx, lark.CardActionEvent{
		OperatorOpenID: "ou_owner",
		ChatID:         "oc_ws_topic",
		MessageID:      "om_card_sent",
		Value: map[string]any{
			"action":      "resolve_decision",
			"decision_id": card.ID,
			"option":      "拟定升级文案",
			"session_id":  card.SessionID,
		},
	})
	if res == nil || res.ToastType != "success" {
		t.Fatalf("expected success on execute click, got %+v", res)
	}
	if ctrl.lastRequestID == "" {
		t.Fatalf("expected non-empty request_id passed into PickDecisionCard")
	}

	bus.Publish(core.CanonicalEvent{
		Seq: 2, SessionID: card.SessionID, Type: core.EventUserMessage, SourceSurface: "feishu",
		Payload: json.RawMessage(fmt.Sprintf(`{"text":"针对决策「P1 批量爆发定界」","request_id":%q}`, ctrl.lastRequestID)),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 3, SessionID: card.SessionID, Type: core.EventSystemNotice,
		Payload: json.RawMessage(`{"message":"turn completed (end_turn)"}`),
	})
	time.Sleep(150 * time.Millisecond)

	msg.mu.Lock()
	if len(msg.repliedCardTo) == 0 || msg.repliedCardTo[0] != "om_card_sent" {
		got := append([]string(nil), msg.repliedCardTo...)
		msg.mu.Unlock()
		t.Fatalf("expected Feishu live reply card targeting om_card_sent (exact decision card), got %v", got)
	}
	msg.mu.Unlock()

	// 4. Web-originated decision click ("dec_pick:dec_exact_1") ALSO routes directly under om_card_sent!
	bus.Publish(core.CanonicalEvent{
		Seq: 4, SessionID: card.SessionID, Type: core.EventUserMessage, SourceSurface: "web",
		Payload: json.RawMessage(`{"text":"针对决策「P1 批量爆发定界」","request_id":"dec_pick:dec_exact_1"}`),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 5, SessionID: card.SessionID, Type: core.EventSystemNotice,
		Payload: json.RawMessage(`{"message":"turn completed (end_turn)"}`),
	})
	time.Sleep(150 * time.Millisecond)

	msg.mu.Lock()
	if len(msg.repliedCardTo) < 2 || msg.repliedCardTo[1] != "om_card_sent" {
		got := append([]string(nil), msg.repliedCardTo...)
		msg.mu.Unlock()
		t.Fatalf("expected Web-originated dec_pick reply card targeting om_card_sent, got %v", got)
	}
	msg.mu.Unlock()

	// 5. Silent-ack click cleans up its pre-queued pending target (zero leak) AND delivery card renders "结论交付".
	delivJSON, _ := json.Marshal(buildDecisionCard(deliveryCard))
	if !strings.Contains(string(delivJSON), "结论交付") {
		t.Fatalf("expected pure-ack card to render 结论交付 badge/prefix, got %s", string(delivJSON))
	}
	ackRes := surf.HandleCardAction(ctx, lark.CardActionEvent{
		OperatorOpenID: "ou_owner",
		ChatID:         "oc_ws_topic",
		MessageID:      "om_delivery_card",
		Value: map[string]any{
			"action":      "resolve_decision",
			"decision_id": deliveryCard.ID,
			"option":      "确认知悉并归档",
			"session_id":  deliveryCard.SessionID,
		},
	})
	if ackRes == nil || ackRes.ToastText != "已归档「确认知悉并归档」" {
		t.Fatalf("expected ack archive toast, got %+v", ackRes)
	}
	ackCardJSON, _ := json.Marshal(ackRes.Card)
	if !strings.Contains(string(ackCardJSON), "已归档") {
		t.Fatalf("expected ack resolved card to show 已归档, got %s", string(ackCardJSON))
	}
	surf.mu.RLock()
	leftover := len(surf.pendingQueued[deliveryCard.SessionID])
	_, stillMapped := surf.msgToDecision["om_delivery_card"]
	surf.mu.RUnlock()
	if leftover != 0 {
		t.Fatalf("expected silent-ack click to clean up pendingQueued, got %d leftover entries", leftover)
	}
	if stillMapped {
		t.Fatalf("expected resolved delivery card to be removed from msgToDecision so follow-ups reach SuperBrain")
	}

	// 6. P1-1 regression: replying in a resolved decision card topic must fall through to normal session prompt
	//    instead of getting swallowed by PickDecisionCard or leaking pendingQueued.
	prevPicked := len(ctrl.pickedDecisions)
	prevPrompts := len(ctrl.prompts)
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID:    "oc_ws_topic",
		ChatType:  "group",
		SenderID:  "ou_owner",
		RootID:    "om_card_sent",
		ParentID:  "om_card_sent",
		MessageID: "om_followup_after_pick",
		Content:   "帮我再补充一下给业务方的止损口径",
	})
	if len(ctrl.pickedDecisions) != prevPicked {
		t.Fatalf("expected follow-up after resolved card NOT to re-trigger PickDecisionCard, got %v", ctrl.pickedDecisions)
	}
	if len(ctrl.prompts) != prevPrompts+1 || !strings.Contains(ctrl.prompts[len(ctrl.prompts)-1], "止损口径") {
		t.Fatalf("expected follow-up in resolved decision topic to route to SuperBrain session, got prompts=%v", ctrl.prompts)
	}

	// 7. P1-2 regression: stale/duplicate execute click on an already-resolved card must NOT leak pendingQueued.
	oldResolvedAt := time.Now().UTC().Add(-2 * time.Minute)
	staleCard := core.DecisionCard{
		ID:           "dec_stale_1",
		SessionID:    "sess_super_1",
		Kind:         core.DecisionKindOpt,
		Title:        "已被 Web 处理的决策",
		State:        core.DecisionStatePicked,
		PickedOption: "方案A",
		ResolvedAt:   &oldResolvedAt,
		Options: []core.DecisionOption{
			{Key: "opt_1", Label: "方案A", Style: "primary", Effect: core.DecisionEffectExecute},
		},
	}
	ctrl.decisions[staleCard.ID] = staleCard
	surf.mu.Lock()
	surf.decisionCardTargets[staleCard.ID] = decisionCardTarget{
		SessionID: staleCard.SessionID,
		CardMsgID: "om_stale_card",
		ChatID:    "oc_ws_topic",
		InTopic:   true,
	}
	surf.mu.Unlock()
	staleRes := surf.HandleCardAction(ctx, lark.CardActionEvent{
		OperatorOpenID: "ou_owner",
		ChatID:         "oc_ws_topic",
		MessageID:      "om_stale_card",
		Value: map[string]any{
			"action":      "resolve_decision",
			"decision_id": staleCard.ID,
			"option":      "方案A",
			"session_id":  staleCard.SessionID,
		},
	})
	if staleRes == nil || staleRes.ToastText != "该待决事项已处理" {
		t.Fatalf("expected already-settled toast on duplicate/stale click, got %+v", staleRes)
	}
	surf.mu.RLock()
	staleLeftover := len(surf.pendingQueued[staleCard.SessionID])
	surf.mu.RUnlock()
	if staleLeftover != 0 {
		t.Fatalf("expected duplicate/stale click to clean up pendingQueued, got %d leftover", staleLeftover)
	}
}
