package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
)

type askQuestionTestCtrl struct {
	*fakeCtrl
	mu          sync.Mutex
	sentPrompts []string
	failNext    bool
}

func (c *askQuestionTestCtrl) SendPromptWithMode(_ context.Context, sessionID, _, text, _ string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failNext {
		c.failNext = false
		return false, errors.New("policy blocked")
	}
	c.sentPrompts = append(c.sentPrompts, sessionID+":"+text)
	return false, nil
}

func TestFeishuAskQuestionCardAndQuickReply(t *testing.T) {
	// 1. Single-select question renders clickable option buttons on private card, never on PublicMode card.
	singleArgs := map[string]any{
		"questions": []any{
			map[string]any{
				"question":        "仓库可见性怎么定？",
				"options":         []any{"(Recommended) public", "private"},
				"is_multi_select": false,
			},
		},
	}
	qs := parseFeishuAskQuestions("ask_question", singleArgs)
	if len(qs) != 1 || len(qs[0].Options) != 2 || !qs[0].Options[0].Recommended || qs[0].Options[0].Label != "public" {
		t.Fatalf("unexpected parsed questions: %+v", qs)
	}

	st := &liveTurnState{
		SessionID:    "sess_q_1",
		WorkerName:   "agy",
		Status:       "completed",
		StartedAt:    time.Now().Add(-2 * time.Second),
		FinishedAt:   time.Now(),
		AskQuestions: qs,
		Steps: []turnToolStep{
			{CallID: "call_q1", Category: "question", Title: "向用户确认", Summary: "仓库可见性怎么定？", Status: "completed"},
		},
	}
	privateCard := buildLiveTurnCard(st)
	privateJSON, _ := json.Marshal(privateCard)
	if !strings.Contains(string(privateJSON), `"action":"ask_question_reply"`) {
		t.Fatalf("expected ask_question_reply buttons on completed private card, got: %s", string(privateJSON))
	}
	if !strings.Contains(string(privateJSON), "仓库可见性怎么定") {
		t.Fatalf("expected fallback markdown rendering when AnswerBuf is empty")
	}

	pubState := *st
	pubState.PublicMode = true
	publicCard := buildLiveTurnCard(&pubState)
	publicJSON, _ := json.Marshal(publicCard)
	if strings.Contains(string(publicJSON), `"action":"ask_question_reply"`) {
		t.Fatalf("public card must never expose ask_question_reply buttons")
	}

	// 2. Multi-question (including multi-select with multiple recommended options) renders complete adopt-all button.
	multiArgs := map[string]any{
		"questions": []any{
			map[string]any{
				"question": "可见性？",
				"options":  []any{"(Recommended) public", "private"},
			},
			map[string]any{
				"question":        "语言？",
				"options":         []any{"(Recommended) Go", "(Recommended) Python", "Rust"},
				"is_multi_select": true,
			},
		},
	}
	multiQs := parseFeishuAskQuestions("ask_question", multiArgs)
	btns, hint := buildAskQuestionQuickButtons("sess_q_2", multiQs)
	if len(btns) != 1 || hint == "" {
		t.Fatalf("expected 1 adopt-all-recommended button + hint, got %d btns, hint=%q", len(btns), hint)
	}
	btnJSON, _ := json.Marshal(btns[0])
	if !strings.Contains(string(btnJSON), "全部采用推荐方案") || !strings.Contains(string(btnJSON), "[1] Go；[2] Python") {
		t.Fatalf("expected multi-select recommended options preserved, got %s", string(btnJSON))
	}

	// 3. Clicking ask_question_reply dispatches prompt once and guards against double-click on same card.
	ctrl := &askQuestionTestCtrl{
		fakeCtrl: &fakeCtrl{bus: core.NewEventBus(), sessions: make(map[string]core.Session)},
	}
	client := &fakeMessenger{}
	s := NewSurface(client, "ou_owner")
	s.ctrl = ctrl

	res1 := s.HandleCardAction(context.Background(), lark.CardActionEvent{
		OperatorOpenID: "ou_owner",
		MessageID:      "om_card_ask_1",
		ChatID:         "oc_chat_1",
		Value: map[string]any{
			"action":     "ask_question_reply",
			"session_id": "sess_q_1",
			"answer":     "[1] public",
		},
	})
	if res1 == nil || res1.ToastType != "success" {
		t.Fatalf("expected success toast on first click, got %+v", res1)
	}

	// Wait briefly for async SendPrompt goroutine.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.mu.Lock()
		n := len(ctrl.sentPrompts)
		ctrl.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	ctrl.mu.Lock()
	gotPrompts := append([]string(nil), ctrl.sentPrompts...)
	ctrl.mu.Unlock()
	if len(gotPrompts) != 1 || gotPrompts[0] != "sess_q_1:[1] public" {
		t.Fatalf("expected prompt 'sess_q_1:[1] public' dispatched once, got %v", gotPrompts)
	}

	// Second click on same card message ID must be ignored (double-click guard).
	res2 := s.HandleCardAction(context.Background(), lark.CardActionEvent{
		OperatorOpenID: "ou_owner",
		MessageID:      "om_card_ask_1",
		ChatID:         "oc_chat_1",
		Value: map[string]any{
			"action":     "ask_question_reply",
			"session_id": "sess_q_1",
			"answer":     "[2] private",
		},
	})
	if res2 == nil || res2.ToastType != "info" {
		t.Fatalf("expected info toast on duplicate card click, got %+v", res2)
	}
	time.Sleep(30 * time.Millisecond)
	ctrl.mu.Lock()
	afterDup := len(ctrl.sentPrompts)
	ctrl.mu.Unlock()
	if afterDup != 1 {
		t.Fatalf("expected duplicate click not to dispatch a second prompt, got %d prompts", afterDup)
	}
}

func TestFeishuTurnCompletionMarksQuestionStepDone(t *testing.T) {
	s := NewSurface(&fakeMessenger{}, "ou_owner")
	turn := &liveTurnState{
		SessionID: "sess_q_step",
		Status:    "running",
		StartedAt: time.Now(),
	}
	toolPayload := map[string]any{
		"call_id":  "call_ask_1",
		"tool":     "ask_question",
		"category": "question",
		"title":    "向用户确认",
		"summary":  "仓库可见性怎么定？",
		"args": map[string]any{
			"questions": []any{
				map[string]any{
					"question": "仓库可见性怎么定？",
					"options":  []any{"(Recommended) public", "private"},
				},
			},
		},
	}
	s.handleInteractiveTurnEvent(context.Background(), core.CanonicalEvent{
		Type:      core.EventWorkerToolCall,
		SessionID: "sess_q_step",
		Worker:    "agy",
	}, toolPayload, turn, nil, nil, func(string, bool) {})

	if len(turn.AskQuestions) != 1 {
		t.Fatalf("expected AskQuestions populated from tool_call, got %d", len(turn.AskQuestions))
	}
	if len(turn.Steps) != 1 || turn.Steps[0].Status != "running" {
		t.Fatalf("expected running question step, got %+v", turn.Steps)
	}

	s.handleInteractiveTurnEvent(context.Background(), core.CanonicalEvent{
		Type:      core.EventSystemNotice,
		SessionID: "sess_q_step",
		Worker:    "agy",
	}, map[string]any{"message": "turn completed (end_turn)", "outcome": "completed"}, turn, nil, nil, func(string, bool) {})

	if turn.Steps[0].Status != "completed" {
		t.Fatalf("expected question step marked completed on turn end, got %q", turn.Steps[0].Status)
	}
}

func TestFeishuAskQuestionPartialOrErrorResultPreservesQuestionsAndRetryRollback(t *testing.T) {
	// 1. Non-terminal or error tool_result must NOT clear turn.AskQuestions.
	s := NewSurface(&fakeMessenger{}, "ou_owner")
	turn := &liveTurnState{
		SessionID: "sess_q_preserve",
		Status:    "running",
		StartedAt: time.Now(),
	}
	s.handleInteractiveTurnEvent(context.Background(), core.CanonicalEvent{
		Type:      core.EventWorkerToolCall,
		SessionID: "sess_q_preserve",
		Worker:    "claude",
	}, map[string]any{
		"call_id":  "call_ask_err",
		"tool":     "AskUserQuestion",
		"category": "question",
		"args": map[string]any{
			"questions": []any{
				map[string]any{
					"question": "Env?",
					"options":  []any{"(Recommended) staging", "prod"},
				},
			},
		},
	}, turn, nil, nil, func(string, bool) {})

	for _, resPayload := range []map[string]any{
		{"call_id": "call_ask_err", "tool": "AskUserQuestion", "status": "running", "is_partial": true},
		{"call_id": "call_ask_err", "tool": "AskUserQuestion", "status": "error", "output": "failed"},
	} {
		s.handleInteractiveTurnEvent(context.Background(), core.CanonicalEvent{
			Type:      core.EventWorkerToolResult,
			SessionID: "sess_q_preserve",
			Worker:    "claude",
		}, resPayload, turn, nil, nil, func(string, bool) {})
		if len(turn.AskQuestions) != 1 {
			t.Fatalf("expected AskQuestions preserved on non-success result %v", resPayload)
		}
	}

	// 2. Failed ask_question_reply rolls back answeredAskCards so user can retry cleanly.
	ctrl := &askQuestionTestCtrl{
		fakeCtrl: &fakeCtrl{bus: core.NewEventBus(), sessions: make(map[string]core.Session)},
		failNext: true,
	}
	messenger := &fakeMessenger{}
	s2 := NewSurface(messenger, "ou_owner")
	s2.ctrl = ctrl

	_ = s2.HandleCardAction(context.Background(), lark.CardActionEvent{
		OperatorOpenID: "ou_owner",
		MessageID:      "om_card_retry_1",
		ChatID:         "oc_chat_1",
		Value: map[string]any{
			"action":     "ask_question_reply",
			"session_id": "sess_q_retry",
			"answer":     "[1] staging",
		},
	})
	// Wait until rollback finishes.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s2.mu.RLock()
		_, stillReserved := s2.answeredAskCards["om_card_retry_1"]
		s2.mu.RUnlock()
		if !stillReserved {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	s2.mu.RLock()
	_, stillReserved := s2.answeredAskCards["om_card_retry_1"]
	s2.mu.RUnlock()
	if stillReserved {
		t.Fatalf("expected failed ask_question_reply to roll back answeredAskCards reservation")
	}

	// Second click now succeeds!
	resRetry := s2.HandleCardAction(context.Background(), lark.CardActionEvent{
		OperatorOpenID: "ou_owner",
		MessageID:      "om_card_retry_1",
		ChatID:         "oc_chat_1",
		Value: map[string]any{
			"action":     "ask_question_reply",
			"session_id": "sess_q_retry",
			"answer":     "[1] staging",
		},
	})
	if resRetry == nil || resRetry.ToastType != "success" {
		t.Fatalf("expected retry click to succeed, got %+v", resRetry)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.mu.Lock()
		n := len(ctrl.sentPrompts)
		ctrl.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	ctrl.mu.Lock()
	got := append([]string(nil), ctrl.sentPrompts...)
	ctrl.mu.Unlock()
	if len(got) != 1 || got[0] != "sess_q_retry:[1] staging" {
		t.Fatalf("expected retry prompt dispatched cleanly, got %v", got)
	}
}
