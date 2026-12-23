package feishu

import (
	"context"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
)

type fakeOutboundApprover struct {
	approvedIDs []string
	rejectedIDs []string
}

func (f *fakeOutboundApprover) ApproveOutbound(_ context.Context, approvalID, _ string) (core.OutboundSendResult, core.OutboundApproval, error) {
	f.approvedIDs = append(f.approvedIDs, approvalID)
	apv := core.OutboundApproval{
		ID:            approvalID,
		Identity:      core.OutboundIdentityBot,
		TargetID:      "oc_review_1",
		TargetName:    "Code Review",
		Status:        core.OutboundStatusSent,
		SentMessageID: "om_sent_card_1",
		Request:       core.OutboundSendReq{Format: core.OutboundFormatMarkdown, Text: "MR !74"},
		ExpiresAt:     time.Now().Add(10 * time.Minute),
	}
	return core.OutboundSendResult{
		Status:    core.OutboundStatusSent,
		MessageID: "om_sent_card_1",
	}, apv, nil
}

func (f *fakeOutboundApprover) RejectOutbound(_ context.Context, approvalID, _, _ string) (core.OutboundApproval, error) {
	f.rejectedIDs = append(f.rejectedIDs, approvalID)
	return core.OutboundApproval{
		ID:       approvalID,
		Identity: core.OutboundIdentityBot,
		TargetID: "oc_review_1",
		Status:   core.OutboundStatusRejected,
		Request:  core.OutboundSendReq{Format: core.OutboundFormatText, Text: "hello"},
	}, nil
}

func TestHandleOutboundCardActionOwnerOnly(t *testing.T) {
	surf := NewSurface(nil, "ou_owner_1")
	approver := &fakeOutboundApprover{}
	surf.SetOutboundApprover(approver)

	// Non-owner must be rejected.
	res, handled := surf.handleOutboundCardAction(context.Background(), lark.CardActionEvent{
		OperatorOpenID: "ou_stranger_2",
		Value:          map[string]any{"action": "outbound_approve", "approval_id": "apv_1"},
	}, "outbound_approve")
	if !handled || res == nil || res.ToastType != "warning" {
		t.Fatalf("expected non-owner warning, got handled=%v res=%+v", handled, res)
	}
	if len(approver.approvedIDs) != 0 {
		t.Fatalf("non-owner must not trigger approve")
	}

	// Verified owner approves cleanly and card updates to green receipt.
	res, handled = surf.handleOutboundCardAction(context.Background(), lark.CardActionEvent{
		OperatorOpenID: "ou_owner_1",
		Value:          map[string]any{"action": "outbound_approve", "approval_id": "apv_1"},
	}, "outbound_approve")
	if !handled || res == nil || res.ToastType != "success" || res.Card == nil {
		t.Fatalf("expected owner approve success with updated card, got %+v", res)
	}
	if len(approver.approvedIDs) != 1 || approver.approvedIDs[0] != "apv_1" {
		t.Fatalf("unexpected approvedIDs: %v", approver.approvedIDs)
	}

	// Verified owner rejects cleanly.
	res, handled = surf.handleOutboundCardAction(context.Background(), lark.CardActionEvent{
		OperatorOpenID: "ou_owner_1",
		Value:          map[string]any{"action": "outbound_reject", "approval_id": "apv_2"},
	}, "outbound_reject")
	if !handled || res == nil || res.ToastType != "info" || res.Card == nil {
		t.Fatalf("expected owner reject info with updated card, got %+v", res)
	}
	if len(approver.rejectedIDs) != 1 || approver.rejectedIDs[0] != "apv_2" {
		t.Fatalf("unexpected rejectedIDs: %v", approver.rejectedIDs)
	}
}

type fakeSourceThreadReplier struct {
	ready  bool
	reqs   []SourceThreadReplyReq
	result SourceThreadReplyResult
	err    error
}

func (f *fakeSourceThreadReplier) UserThreadReplyReady() bool { return f.ready }
func (f *fakeSourceThreadReplier) ReplyToSourceThread(_ context.Context, req SourceThreadReplyReq) (SourceThreadReplyResult, error) {
	f.reqs = append(f.reqs, req)
	return f.result, f.err
}

func TestSurfaceSourceThreadReplierRoutingAndNoBlacklistBypass(t *testing.T) {
	msgr := &fakeMessenger{}
	surf := NewSurface(msgr, "ou_owner_1")

	replier := &fakeSourceThreadReplier{
		ready:  true,
		result: SourceThreadReplyResult{Status: "sent", Identity: "user", MessageID: "772299990001"},
	}
	surf.SetSourceThreadReplier(replier)

	// 1. User-ready thread_auto skips initial Bot card in group (no Bot spam in coworker group).
	if !surf.shouldDeliverSourceAsUser(core.AutoDispatchRecord{ReplyAsUser: true, ReplyMode: "thread_auto"}) {
		t.Fatal("expected thread_auto with ready user sender to deliver as user")
	}
	if surf.shouldDeliverSourceAsUser(core.AutoDispatchRecord{ReplyAsUser: true, ReplyIdentity: "bot", ReplyMode: "thread_auto"}) {
		t.Fatal("expected explicit reply_identity=bot to keep Bot card")
	}

	// 2. replyToSourceThread delivers via SourceThreadReplier (Gateway) without calling legacy OpenAPI user ReplyText.
	res, err := surf.replyToSourceThread(context.Background(), autoReplyTarget{
		SourceChatID:    "oc_hermes_topic",
		SourceMessageID: "om_src_1",
		Trigger:         "/axon!",
		ReplyAsUser:     true,
		ReplyMode:       "thread_auto",
	}, "第一行\n第二行", nil, false)
	if err != nil || res.Status != "sent" || res.Identity != "user" {
		t.Fatalf("expected sent via SourceThreadReplier, got res=%+v err=%v", res, err)
	}
	if len(replier.reqs) != 1 || replier.reqs[0].MessageID != "om_src_1" {
		t.Fatalf("unexpected replier reqs: %+v", replier.reqs)
	}
	if len(msgr.replies) != 0 {
		t.Fatalf("expected 0 legacy ReplyText calls, got %d", len(msgr.replies))
	}

	// 3. When SourceThreadReplier returns blocked (e.g. blacklist), NEVER fall back to Bot!
	replier.result = SourceThreadReplyResult{Status: "blocked", Identity: "user", Reason: "TARGET_BLACKLISTED"}
	replier.err = nil
	resBlk, blkErr := surf.replyToSourceThread(context.Background(), autoReplyTarget{
		SourceChatID:    "oc_blacklisted",
		SourceMessageID: "om_src_2",
		Trigger:         "/axon!",
		ReplyAsUser:     true,
		ReplyMode:       "thread_auto",
	}, "blocked text", nil, false)
	if blkErr == nil || resBlk.Status != "blocked" {
		t.Fatalf("expected blocked error without Bot fallback, got res=%+v err=%v", resBlk, blkErr)
	}
	if len(msgr.replies) != 0 {
		t.Fatalf("blocked user reply must never fall back to Bot, got %d bot replies", len(msgr.replies))
	}

	// 4. P0-1: thread_confirm MUST NEVER pop a public Bot card or fall back to direct Bot reply
	//    even when reply_identity=bot or user sender is not ready.
	replier.ready = false
	replier.result = SourceThreadReplyResult{Status: "pending_approval", Identity: "bot", ApprovalID: "apv_confirm_1"}
	replier.err = nil
	if cardID := surf.sendInitialSourceLiveCard(context.Background(), core.AutoDispatchRecord{
		ChatID:        "oc_hermes_topic",
		MessageID:     "om_src_3",
		ReplyAsUser:   true,
		ReplyIdentity: "bot",
		ReplyMode:     "thread_confirm",
	}); cardID != "" {
		t.Fatalf("thread_confirm must never create an initial public Bot card, got %q", cardID)
	}
	resConf, confErr := surf.replyToSourceThread(context.Background(), autoReplyTarget{
		SourceChatID:    "oc_hermes_topic",
		SourceMessageID: "om_src_3",
		Trigger:         "/axon --as-bot --confirm",
		ReplyAsUser:     true,
		ReplyIdentity:   "bot",
		ReplyMode:       "thread_confirm",
	}, "needs approval", nil, false)
	if confErr != nil || resConf.Status != "pending_approval" || resConf.ApprovalID != "apv_confirm_1" {
		t.Fatalf("expected thread_confirm to route to Gateway approval, got res=%+v err=%v", resConf, confErr)
	}
	if len(msgr.replies) != 0 {
		t.Fatalf("thread_confirm must never call direct Bot ReplyText, got %d", len(msgr.replies))
	}
}
