package onecontext

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

type fakeMCPOutbound struct {
	lastCaller core.OutboundCaller
	lastReq    core.OutboundSendReq
	chats      []core.OutboundChatOption
}

func (f *fakeMCPOutbound) ListOutboundChats(_ context.Context, query string) ([]core.OutboundChatOption, string, error) {
	if query == "" {
		return f.chats, "bot", nil
	}
	var out []core.OutboundChatOption
	for _, c := range f.chats {
		if strings.Contains(strings.ToLower(c.Name), strings.ToLower(query)) {
			out = append(out, c)
		}
	}
	return out, "bot", nil
}

func (f *fakeMCPOutbound) SendOutbound(_ context.Context, caller core.OutboundCaller, req core.OutboundSendReq) (core.OutboundSendResult, error) {
	f.lastCaller = caller
	f.lastReq = req
	if caller.SessionID == "sess_delegated_child" {
		return core.OutboundSendResult{
			Status:    core.OutboundStatusBlocked,
			ErrorCode: "OUTBOUND_DENIED_FOR_DELEGATED_WORKER",
			Message:   "delegated worker cannot send",
		}, nil
	}
	return core.OutboundSendResult{
		Status:     core.OutboundStatusPendingApproval,
		ApprovalID: "apv_mcp_1",
		TargetID:   req.TargetID,
		Identity:   core.OutboundIdentityBot,
	}, nil
}

func (f *fakeMCPOutbound) GetOutboundApproval(_ context.Context, approvalID string) (core.OutboundApproval, error) {
	return core.OutboundApproval{
		ID:            approvalID,
		Status:        core.OutboundStatusSent,
		SentMessageID: "om_mcp_sent_1",
	}, nil
}

func TestMCPOutboundToolsAndWorkerContext(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	vault, err := NewVault(t.TempDir(), "default", st)
	if err != nil {
		t.Fatalf("new vault: %v", err)
	}

	fake := &fakeMCPOutbound{
		chats: []core.OutboundChatOption{
			{ChatID: "oc_review_1", Name: "Acme Code Review", InAllowlist: true},
		},
	}
	srv := NewWorkerMCPServer(vault, st, nil)
	srv.SetOutboundMessenger(fake)

	// 1. tools/list exposes the 3 outbound tools.
	listResp, ok := srv.HandleRaw(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if !ok || listResp.Error != nil {
		t.Fatalf("tools/list failed: %+v", listResp)
	}
	rawList, _ := json.Marshal(listResp.Result)
	for _, toolName := range []string{"axon_feishu_chats", "axon_feishu_send", "axon_feishu_send_status"} {
		if !strings.Contains(string(rawList), toolName) {
			t.Fatalf("expected tool %q in tools/list", toolName)
		}
	}

	// 2. worker-mcp without WorkerSessionContext must fail closed on axon_feishu_send.
	unauthResp, _ := srv.HandleRaw(context.Background(), []byte(`{
		"jsonrpc":"2.0","id":2,"method":"tools/call",
		"params":{"name":"axon_feishu_send","arguments":{"target_id":"oc_review_1","text":"hi"}}
	}`))
	rawUnauth, _ := json.Marshal(unauthResp.Result)
	if !strings.Contains(string(rawUnauth), `"isError":true`) {
		t.Fatalf("expected error without WorkerSessionContext, got %s", string(rawUnauth))
	}

	// 3. Verified main session forwards SessionID & never sets BypassApproval.
	mainCtx := WithWorkerContext(context.Background(), core.WorkerSessionContext{
		SessionID: "sess_main_1",
		Worker:    "codex",
		Zone:      "corp",
		TrustTier: "corp",
	})
	sendResp, _ := srv.HandleRaw(mainCtx, []byte(`{
		"jsonrpc":"2.0","id":3,"method":"tools/call",
		"params":{"name":"axon_feishu_send","arguments":{
			"target_id":"oc_review_1",
			"format":"markdown",
			"text":"MR !74 ready",
			"mentions":[{"open_id":"ou_alice_1","name":"Alice"}]
		}}
	}`))
	if sendResp.Error != nil {
		t.Fatalf("axon_feishu_send rpc error: %+v", sendResp.Error)
	}
	if fake.lastCaller.Type != core.OutboundCallerMCP || fake.lastCaller.SessionID != "sess_main_1" || fake.lastCaller.BypassApproval {
		t.Fatalf("unexpected forwarded caller: %+v", fake.lastCaller)
	}
	if len(fake.lastReq.Mentions) != 1 || fake.lastReq.Mentions[0].OpenID != "ou_alice_1" {
		t.Fatalf("unexpected mentions: %+v", fake.lastReq.Mentions)
	}

	// 4. axon_feishu_send_status returns approval receipt.
	statusResp, _ := srv.HandleRaw(mainCtx, []byte(`{
		"jsonrpc":"2.0","id":4,"method":"tools/call",
		"params":{"name":"axon_feishu_send_status","arguments":{"approval_id":"apv_mcp_1"}}
	}`))
	rawStatus, _ := json.Marshal(statusResp.Result)
	if !strings.Contains(string(rawStatus), "om_mcp_sent_1") {
		t.Fatalf("expected sent receipt in status response, got %s", string(rawStatus))
	}
}
