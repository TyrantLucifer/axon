package feishu

import (
	"context"
	"testing"

	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/command/builtin"
	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
)

type fakeFeishuOutboundSvc struct {
	calls      int
	lastCaller core.OutboundCaller
	lastReq    core.OutboundSendReq
}

func (f *fakeFeishuOutboundSvc) SendOutbound(_ context.Context, caller core.OutboundCaller, req core.OutboundSendReq) (core.OutboundSendResult, error) {
	f.calls++
	f.lastCaller = caller
	f.lastReq = req
	return core.OutboundSendResult{
		Status:     core.OutboundStatusPendingApproval,
		Identity:   req.Identity,
		TargetType: req.TargetType,
		TargetID:   req.TargetID,
		ApprovalID: "apv_dm_1",
	}, nil
}

func (f *fakeFeishuOutboundSvc) ListOutboundChats(context.Context, string) ([]core.OutboundChatOption, string, error) {
	return []core.OutboundChatOption{{ChatID: "oc_target_1", Name: "项目群"}}, "", nil
}

func TestFeishuKernelCommandExplainSendAndEscape(t *testing.T) {
	fc := &fakeTodoSurfaceCtrl{
		fakeCtrl: &fakeCtrl{
			bus:      core.NewEventBus(),
			sessions: map[string]core.Session{},
		},
		todos: map[string]core.TodoItem{},
	}
	msgr := &fakeInteractiveMessenger{}
	surf := NewSurface(msgr, "ou_owner")
	surf.ctrl = fc

	reg := command.NewRegistry()
	outSvc := &fakeFeishuOutboundSvc{}
	_ = builtin.RegisterExplain(reg)
	_ = builtin.RegisterTodo(reg, fc)
	_ = builtin.RegisterSend(reg, outSvc)
	surf.SetCommandRegistry(reg)

	// 1. DM `/explain /send --as user --to oc_target_1 hi` has zero side effects and does not prompt LLM.
	surf.HandleIncomingMessage(context.Background(), lark.MessageEvent{
		MessageID: "om_exp_1",
		ChatID:    "oc_dm",
		ChatType:  "p2p",
		SenderID:  "ou_owner",
		Content:   "/explain /send --as user --to oc_target_1 hi",
	})
	if outSvc.calls != 0 || len(fc.prompts) != 0 {
		t.Fatalf("expected /explain zero side effects, got out=%d prompts=%d", outSvc.calls, len(fc.prompts))
	}

	// 2. DM `/send --as user --to 项目群 确认发布` calls OutboundService with RequireApproval=true.
	surf.HandleIncomingMessage(context.Background(), lark.MessageEvent{
		MessageID: "om_snd_1",
		ChatID:    "oc_dm",
		ChatType:  "p2p",
		SenderID:  "ou_owner",
		Content:   "/send --as user --to 项目群 确认发布",
	})
	if outSvc.calls != 1 || !outSvc.lastCaller.Constraints.RequireApproval || outSvc.lastReq.TargetID != "oc_target_1" {
		t.Fatalf("unexpected outbound dispatch: calls=%d caller=%+v req=%+v", outSvc.calls, outSvc.lastCaller, outSvc.lastReq)
	}
	if len(fc.prompts) != 0 {
		t.Fatalf("expected /send not to prompt LLM, got %v", fc.prompts)
	}

	// 3. Invalid `/send --to oc_target_1` (missing text) MUST NOT fall back to LLM.
	surf.HandleIncomingMessage(context.Background(), lark.MessageEvent{
		MessageID: "om_snd_bad",
		ChatID:    "oc_dm",
		ChatType:  "p2p",
		SenderID:  "ou_owner",
		Content:   "/send --to oc_target_1",
	})
	if outSvc.calls != 1 || len(fc.prompts) != 0 {
		t.Fatalf("invalid /send must not call outbound or LLM: out=%d prompts=%v", outSvc.calls, fc.prompts)
	}

	// 4. Escaped `\/send --to oc_target_1 hi` strips backslash and forwards literal text to LLM.
	surf.HandleIncomingMessage(context.Background(), lark.MessageEvent{
		MessageID: "om_esc_1",
		ChatID:    "oc_dm",
		ChatType:  "p2p",
		SenderID:  "ou_owner",
		Content:   `\/send --to oc_target_1 hi`,
	})
	if outSvc.calls != 1 || len(fc.prompts) != 1 || fc.prompts[0] != "sess_f1:/send --to oc_target_1 hi" {
		t.Fatalf("expected unescaped literal text sent to LLM, got out=%d prompts=%v", outSvc.calls, fc.prompts)
	}
}
