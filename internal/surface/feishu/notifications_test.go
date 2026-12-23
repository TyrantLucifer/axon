package feishu

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
)

type sentCardCall struct {
	receiveType string
	receiveID   string
	card        map[string]any
}

type notifyMockMessenger struct {
	fakeMessenger
	mu           sync.Mutex
	sentCards    []sentCardCall
	repliedCards []map[string]any
	patchedCards []map[string]any
	chatNames    map[string]string
}

func (m *notifyMockMessenger) SendCard(_ context.Context, _, receiveType, receiveID string, card map[string]any) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sentCards = append(m.sentCards, sentCardCall{
		receiveType: receiveType,
		receiveID:   receiveID,
		card:        card,
	})
	return "om_dm_receipt_1", nil
}

func (m *notifyMockMessenger) ReplyCard(_ context.Context, _, _ string, card map[string]any, _ bool) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.repliedCards = append(m.repliedCards, card)
	return "om_live_card_1", nil
}

func (m *notifyMockMessenger) PatchCard(_ context.Context, _ string, card map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.patchedCards = append(m.patchedCards, card)
	return nil
}

func (m *notifyMockMessenger) ConsumeBotEvents(ctx context.Context, _ lark.BotEventHandlers) error {
	<-ctx.Done()
	return ctx.Err()
}

func (m *notifyMockMessenger) ResolveChatName(_ context.Context, chatID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.chatNames[chatID]
}

func (m *notifyMockMessenger) snapshot() (replies []fakeReplyCall, dmCards []sentCardCall) {
	m.fakeMessenger.mu.Lock()
	replies = append([]fakeReplyCall(nil), m.fakeMessenger.replyCalls...)
	m.fakeMessenger.mu.Unlock()

	m.mu.Lock()
	dmCards = append([]sentCardCall(nil), m.sentCards...)
	m.mu.Unlock()
	return replies, dmCards
}

func waitForCondition(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", msg)
}

func TestCompletionNotifications_TopicGroupDualChannel(t *testing.T) {
	bus := core.NewEventBus()
	msg := &notifyMockMessenger{chatNames: map[string]string{"oc_topic_1": "Axon 控制台"}}
	ctrl := &fakeCtrl{
		bus: bus,
		sessions: map[string]core.Session{
			"sess_t1": {
				ID:           "sess_t1",
				Title:        "修复支付超时",
				Status:       core.SessionRunning,
				ActiveWorker: core.WorkerBinding{AdapterName: "codex", Model: "gpt-5"},
			},
		},
	}

	surf := NewSurface(msg, "ou_owner_123")
	surf.SetPublicBaseURL("https://axon.corp.example")
	surf.SetBrand("feishu")
	surf.mu.Lock()
	surf.registeredWorkspaces["oc_topic_1"] = core.FeishuWorkspace{
		ChatID: "oc_topic_1",
		Name:   "Axon 工作台",
	}
	surf.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := surf.Start(ctx, bus, ctrl); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// Simulate an active turn in a workspace topic group with 1 tool step.
	surf.mu.Lock()
	surf.activeTurns["sess_t1"] = &liveTurnState{
		SessionID:    "sess_t1",
		SessionTitle: "修复支付超时",
		WorkerName:   "codex",
		ModelName:    "gpt-5",
		CardMsgID:    "om_live_card_1",
		ChatID:       "oc_topic_1",
		ReplyToMsgID: "om_root_1",
		InTopic:      true,
		IsDM:         false,
		StartedAt:    time.Now().Add(-3 * time.Second),
		Status:       "running",
		Steps:        []turnToolStep{{Title: "运行单测", Status: "completed"}},
	}
	surf.activeTurns["sess_t1"].AnswerBuf.WriteString("已完成修复，全部单测通过并推送。")
	surf.mu.Unlock()

	bus.Publish(core.CanonicalEvent{
		Seq:       10,
		SessionID: "sess_t1",
		Type:      core.EventSystemNotice,
		Worker:    "codex",
		Payload:   json.RawMessage(`{"message":"turn completed"}`),
	})

	waitForCondition(t, 2*time.Second, func() bool {
		replies, dmCards := msg.snapshot()
		return len(replies) == 1 && len(dmCards) == 1
	}, "in-thread @owner reply and DM receipt card")

	replies, dmCards := msg.snapshot()
	if !replies[0].inThread || replies[0].messageID != "om_root_1" {
		t.Fatalf("expected in-thread reply to om_root_1, got %+v", replies[0])
	}
	if !strings.Contains(replies[0].text, `<at user_id="ou_owner_123"></at>`) {
		t.Fatalf("expected @owner tag in reply, got %q", replies[0].text)
	}
	if dmCards[0].receiveType != "open_id" || dmCards[0].receiveID != "ou_owner_123" {
		t.Fatalf("expected DM receipt to ou_owner_123, got %+v", dmCards[0])
	}
	cardJSON, _ := json.Marshal(dmCards[0].card)
	cardStr := string(cardJSON)
	if !strings.Contains(cardStr, "https://applink.feishu.cn/client/chat/open?openChatId=oc_topic_1") {
		t.Fatalf("expected Feishu chat AppLink in DM card, got %s", cardStr)
	}
	if !strings.Contains(cardStr, "https://axon.corp.example/?session=sess_t1") {
		t.Fatalf("expected Web deep link in DM card, got %s", cardStr)
	}
	if !strings.Contains(cardStr, "open_tasks") || !strings.Contains(cardStr, "resume_session") {
		t.Fatalf("expected task board and resume buttons in DM card, got %s", cardStr)
	}
}

func TestCompletionNotifications_ShortChatterSuppressed_ErrorAlwaysNotifies(t *testing.T) {
	bus := core.NewEventBus()
	msg := &notifyMockMessenger{}
	ctrl := &fakeCtrl{bus: bus, sessions: map[string]core.Session{}}

	surf := NewSurface(msg, "ou_owner_123")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = surf.Start(ctx, bus, ctrl)

	// 1. Short 2s chatter with 0 tool steps should NOT spam @mention or DM receipt.
	surf.mu.Lock()
	surf.activeTurns["sess_short"] = &liveTurnState{
		SessionID:    "sess_short",
		SessionTitle: "你好",
		WorkerName:   "pi",
		CardMsgID:    "om_c_short",
		ChatID:       "oc_topic_1",
		ReplyToMsgID: "om_root_short",
		InTopic:      true,
		StartedAt:    time.Now().Add(-2 * time.Second),
		Status:       "running",
	}
	surf.activeTurns["sess_short"].AnswerBuf.WriteString("你好！")
	surf.mu.Unlock()

	bus.Publish(core.CanonicalEvent{
		Seq:       1,
		SessionID: "sess_short",
		Type:      core.EventSystemNotice,
		Payload:   json.RawMessage(`{"message":"turn completed"}`),
	})

	time.Sleep(120 * time.Millisecond)
	replies, dmCards := msg.snapshot()
	if len(replies) != 0 || len(dmCards) != 0 {
		t.Fatalf("expected short chatter to be suppressed, got replies=%d dmCards=%d", len(replies), len(dmCards))
	}

	// 2. Fast 1s error with 0 steps MUST still trigger immediate @mention + DM receipt!
	surf.mu.Lock()
	surf.activeTurns["sess_err"] = &liveTurnState{
		SessionID:    "sess_err",
		SessionTitle: "发布失败排查",
		WorkerName:   "codex",
		CardMsgID:    "om_c_err",
		ChatID:       "oc_topic_1",
		ReplyToMsgID: "om_root_err",
		InTopic:      true,
		StartedAt:    time.Now().Add(-1 * time.Second),
		Status:       "running",
	}
	surf.mu.Unlock()

	bus.Publish(core.CanonicalEvent{
		Seq:       2,
		SessionID: "sess_err",
		Type:      core.EventSystemNotice,
		Payload:   json.RawMessage(`{"message":"worker exited with error: exit status 1"}`),
	})

	waitForCondition(t, 2*time.Second, func() bool {
		r, c := msg.snapshot()
		return len(r) == 1 && len(c) == 1
	}, "error completion notifications")
	replies, dmCards = msg.snapshot()
	if !strings.Contains(replies[0].text, "执行异常") {
		t.Fatalf("expected error label in @mention reply, got %q", replies[0].text)
	}
	cardJSON, _ := json.Marshal(dmCards[0].card)
	if !strings.Contains(string(cardJSON), `"template":"red"`) {
		t.Fatalf("expected red template on error DM card, got %s", string(cardJSON))
	}
}

func TestCompletionNotifications_PublicGroupAndDMOriginRules(t *testing.T) {
	bus := core.NewEventBus()
	msg := &notifyMockMessenger{chatNames: map[string]string{"oc_coworker": "研发讨论群"}}
	ctrl := &fakeCtrl{bus: bus, sessions: map[string]core.Session{}}

	surf := NewSurface(msg, "ou_owner_123")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = surf.Start(ctx, bus, ctrl)

	// Public group: default PublicGroupMention=false -> NO @mention in public group, YES DM receipt card.
	surf.mu.Lock()
	surf.activeTurns["sess_pub"] = &liveTurnState{
		SessionID:    "sess_pub",
		SessionTitle: "群内排查",
		WorkerName:   "agy",
		CardMsgID:    "om_c_pub",
		ChatID:       "oc_coworker",
		ReplyToMsgID: "om_root_pub",
		InTopic:      true,
		PublicMode:   true,
		StartedAt:    time.Now().Add(-30 * time.Second),
		Status:       "running",
	}
	surf.activeTurns["sess_pub"].AnswerBuf.WriteString("排查完成，是下游超时。")
	surf.mu.Unlock()

	bus.Publish(core.CanonicalEvent{
		Seq:       1,
		SessionID: "sess_pub",
		Type:      core.EventSystemNotice,
		Payload:   json.RawMessage(`{"message":"turn completed"}`),
	})

	waitForCondition(t, 2*time.Second, func() bool {
		_, c := msg.snapshot()
		return len(c) == 1
	}, "public group DM receipt")
	time.Sleep(80 * time.Millisecond)
	replies, _ := msg.snapshot()
	if len(replies) != 0 {
		t.Fatalf("expected no extra @mention in public coworker group by default, got %+v", replies)
	}

	// DM origin: sends short unread ping in DM, does NOT send a duplicate DM receipt card.
	surf.mu.Lock()
	surf.activeTurns["sess_dm"] = &liveTurnState{
		SessionID:    "sess_dm",
		SessionTitle: "私聊长任务",
		WorkerName:   "codex",
		CardMsgID:    "om_c_dm",
		ChatID:       "oc_dm_1",
		ReplyToMsgID: "om_root_dm",
		InTopic:      false,
		IsDM:         true,
		StartedAt:    time.Now().Add(-40 * time.Second),
		Status:       "running",
	}
	surf.activeTurns["sess_dm"].AnswerBuf.WriteString("私聊任务已搞定。")
	surf.mu.Unlock()

	bus.Publish(core.CanonicalEvent{
		Seq:       2,
		SessionID: "sess_dm",
		Type:      core.EventSystemNotice,
		Payload:   json.RawMessage(`{"message":"turn completed"}`),
	})

	waitForCondition(t, 2*time.Second, func() bool {
		r, _ := msg.snapshot()
		return len(r) == 1
	}, "DM unread ping reply")
	time.Sleep(80 * time.Millisecond)
	replies, dmCards := msg.snapshot()
	if len(dmCards) != 1 {
		t.Fatalf("expected NO duplicate DM receipt card for DM-origin turn, got total dmCards=%d", len(dmCards))
	}
	if strings.Contains(replies[0].text, "<at ") {
		t.Fatalf("expected clean DM ping without redundant <at> tag, got %q", replies[0].text)
	}
}

func TestCompletionNotifications_ExternalWebTurnAndTaskBoard(t *testing.T) {
	bus := core.NewEventBus()
	msg := &notifyMockMessenger{}
	ctrl := &fakeCtrl{
		bus: bus,
		sessions: map[string]core.Session{
			"sess_web_1": {
				ID:           "sess_web_1",
				Title:        "Web 端发起的重构",
				Status:       core.SessionRunning,
				ActiveWorker: core.WorkerBinding{AdapterName: "codex"},
			},
			"sess_child_1": {
				ID:              "sess_child_1",
				ParentSessionID: "sess_super",
				Title:           "子委派任务",
				Status:          core.SessionRunning,
				ActiveWorker:    core.WorkerBinding{AdapterName: "codex"},
			},
		},
	}

	surf := NewSurface(msg, "ou_owner_123")
	surf.SetPublicBaseURL("https://axon.corp.example")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = surf.Start(ctx, bus, ctrl)

	// Child delegation session MUST NOT trigger DM receipt spam.
	bus.Publish(core.CanonicalEvent{
		Seq: 1, SessionID: "sess_child_1", Type: core.EventUserMessage, SourceSurface: "delegation",
		Payload: json.RawMessage(`{"text":"subtask"}`),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 2, SessionID: "sess_child_1", Type: core.EventSystemNotice, SourceSurface: "delegation",
		Payload: json.RawMessage(`{"message":"turn completed"}`),
	})

	// User-initiated Web session SHOULD trigger DM receipt card on completion.
	bus.Publish(core.CanonicalEvent{
		Seq: 1, SessionID: "sess_web_1", Type: core.EventUserMessage, SourceSurface: "web",
		Payload: json.RawMessage(`{"text":"refactor notifications"}`),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 2, SessionID: "sess_web_1", Type: core.EventWorkerToolCall, Worker: "codex",
		Payload: json.RawMessage(`{"call_id":"c1","title":"编辑文件"}`),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 3, SessionID: "sess_web_1", Type: core.EventWorkerDelta, Worker: "codex",
		Payload: json.RawMessage(`{"delta":"重构完成并通过测试。"}`),
	})
	bus.Publish(core.CanonicalEvent{
		Seq: 4, SessionID: "sess_web_1", Type: core.EventSystemNotice, Worker: "codex",
		Payload: json.RawMessage(`{"message":"turn completed"}`),
	})

	waitForCondition(t, 2*time.Second, func() bool {
		_, c := msg.snapshot()
		return len(c) == 1
	}, "Web turn DM receipt")

	_, dmCards := msg.snapshot()
	cardJSON, _ := json.Marshal(dmCards[0].card)
	if !strings.Contains(string(cardJSON), "Web 控制台") || !strings.Contains(string(cardJSON), "https://axon.corp.example/?session=sess_web_1") {
		t.Fatalf("unexpected Web DM receipt card: %s", string(cardJSON))
	}

	// Verify Task Board card action & ack_all_tasks flow.
	res := surf.HandleCardAction(ctx, lark.CardActionEvent{
		OperatorOpenID: "ou_owner_123",
		Value:          map[string]any{"action": "open_tasks"},
	})
	if res == nil || res.Card == nil {
		t.Fatalf("expected Task Board card from open_tasks")
	}
	boardJSON, _ := json.Marshal(res.Card)
	if !strings.Contains(string(boardJSON), "Web 端发起的重构") || !strings.Contains(string(boardJSON), "🆕") {
		t.Fatalf("expected unread finished task on Task Board, got %s", string(boardJSON))
	}

	ackRes := surf.HandleCardAction(ctx, lark.CardActionEvent{
		OperatorOpenID: "ou_owner_123",
		Value:          map[string]any{"action": "ack_all_tasks"},
	})
	if ackRes == nil || ackRes.Card == nil {
		t.Fatalf("expected refreshed Task Board card from ack_all_tasks")
	}
	ackedJSON, _ := json.Marshal(ackRes.Card)
	if strings.Contains(string(ackedJSON), "🆕") {
		t.Fatalf("expected unread badge cleared after ack_all_tasks, got %s", string(ackedJSON))
	}
}

func TestTaskBoardCommand_EnforcesOwnerOnlyAndNoPublicLeak(t *testing.T) {
	bus := core.NewEventBus()
	msg := &notifyMockMessenger{}
	ctrl := &fakeCtrl{bus: bus, sessions: map[string]core.Session{}}

	surf := NewSurface(msg, "ou_owner_123")
	surf.ctrl = ctrl
	surf.recordCompletedTask(completedTaskRecord{
		SessionID:    "sess_secret",
		SessionTitle: "私有架构重构",
		SourceLabel:  "Web 控制台",
		WorkerName:   "codex",
		Status:       "completed",
		Summary:      "机密摘要",
		FinishedAt:   time.Now(),
	})

	ctx := context.Background()

	// 1. Non-owner sending /tasks in P2P DM MUST be blocked (zero leak).
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID:    "oc_coworker_dm",
		ChatType:  "p2p",
		MessageID: "om_co_1",
		SenderID:  "ou_coworker_999",
		Content:   "/tasks",
	})
	if len(msg.repliedCards) != 0 || len(msg.sentCards) != 0 || len(msg.replies) != 0 {
		t.Fatalf("expected non-owner /tasks in DM to be blocked, got repliedCards=%d sentCards=%d replies=%d",
			len(msg.repliedCards), len(msg.sentCards), len(msg.replies))
	}

	// 2. Owner sending /tasks in a shared/public group MUST deliver privately to owner DM, NOT reply in group.
	surf.HandleIncomingMessage(ctx, lark.MessageEvent{
		ChatID:      "oc_public_grp",
		ChatType:    "group",
		MessageID:   "om_pub_1",
		SenderID:    "ou_owner_123",
		MentionsBot: true,
		Content:     "/tasks",
	})
	if len(msg.repliedCards) != 0 || len(msg.replies) != 0 {
		t.Fatalf("expected /tasks in public group NOT to reply into group, got repliedCards=%d replies=%d",
			len(msg.repliedCards), len(msg.replies))
	}
	if len(msg.sentCards) != 1 || msg.sentCards[0].receiveType != "open_id" || msg.sentCards[0].receiveID != "ou_owner_123" {
		t.Fatalf("expected /tasks in public group to redirect to owner DM, got sentCards=%+v", msg.sentCards)
	}
}
