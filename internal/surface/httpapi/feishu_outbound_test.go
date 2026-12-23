package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TyrantLucifer/axon/internal/auth"
	"github.com/TyrantLucifer/axon/internal/core"
)

type fakeFeishuOutboundService struct {
	lastCaller core.OutboundCaller
	lastReq    core.OutboundSendReq
	sendResult core.OutboundSendResult
	waitApv    core.OutboundApproval
}

func (f *fakeFeishuOutboundService) SendOutbound(_ context.Context, caller core.OutboundCaller, req core.OutboundSendReq) (core.OutboundSendResult, error) {
	f.lastCaller = caller
	f.lastReq = req
	return f.sendResult, nil
}
func (f *fakeFeishuOutboundService) PatchOutboundCard(_ context.Context, _ core.OutboundCaller, req core.OutboundCardPatchReq) (core.OutboundSendResult, error) {
	return core.OutboundSendResult{Status: core.OutboundStatusPatched, MessageID: req.MessageID}, nil
}
func (f *fakeFeishuOutboundService) ApproveOutbound(_ context.Context, approvalID, _ string) (core.OutboundSendResult, core.OutboundApproval, error) {
	return core.OutboundSendResult{Status: core.OutboundStatusSent, ApprovalID: approvalID, MessageID: "om_apv_sent"}, core.OutboundApproval{ID: approvalID, Status: core.OutboundStatusSent}, nil
}
func (f *fakeFeishuOutboundService) RejectOutbound(_ context.Context, approvalID, _, _ string) (core.OutboundApproval, error) {
	return core.OutboundApproval{ID: approvalID, Status: core.OutboundStatusRejected}, nil
}
func (f *fakeFeishuOutboundService) WaitOutboundApproval(_ context.Context, _ string) (core.OutboundApproval, error) {
	return f.waitApv, nil
}
func (f *fakeFeishuOutboundService) GetOutboundApproval(_ context.Context, approvalID string) (core.OutboundApproval, error) {
	return core.OutboundApproval{ID: approvalID, Status: core.OutboundStatusPendingApproval}, nil
}
func (f *fakeFeishuOutboundService) ListOutboundApprovals(_ context.Context, _ string, _ int) ([]core.OutboundApproval, error) {
	return []core.OutboundApproval{{ID: "apv_1", Status: core.OutboundStatusPendingApproval}}, nil
}
func (f *fakeFeishuOutboundService) ListOutboundAudit(_ context.Context, _ int) ([]core.OutboundAuditRecord, error) {
	return []core.OutboundAuditRecord{{ID: "aud_1", Status: core.OutboundStatusSent}}, nil
}
func (f *fakeFeishuOutboundService) OutboundStatus(_ context.Context) core.OutboundStatusView {
	return core.OutboundStatusView{Enabled: true, BotPolicyMode: core.OutboundPolicyWhitelistOrApproval, RateLimitPerMin: 10}
}
func (f *fakeFeishuOutboundService) UpdateOutboundConfig(_ context.Context, cfg core.FeishuOutboundConfig) (core.OutboundStatusView, error) {
	return core.OutboundStatusView{Enabled: cfg.EffectiveEnabled(), BotPolicyMode: cfg.EffectiveBotPolicyMode()}, nil
}
func (f *fakeFeishuOutboundService) ListOutboundChats(_ context.Context, _ string) ([]core.OutboundChatOption, string, error) {
	return []core.OutboundChatOption{{ChatID: "oc_1", Name: "Review"}}, "bot", nil
}

func TestFeishuOutboundHTTPRoutes(t *testing.T) {
	srv := NewServer(core.NewEventBus(), nil)
	svc := &fakeFeishuOutboundService{
		sendResult: core.OutboundSendResult{
			Status:     core.OutboundStatusPendingApproval,
			ApprovalID: "apv_http_1",
		},
		waitApv: core.OutboundApproval{
			ID:            "apv_http_1",
			Status:        core.OutboundStatusSent,
			SentMessageID: "om_waited_1",
		},
	}
	srv.SetFeishuOutbound(svc)
	mux := http.NewServeMux()
	srv.Register(mux)

	// 1. Direct loopback local CLI with wait=true resolves to sent after WaitOutboundApproval.
	body := bytes.NewBufferString(`{"target_id":"oc_1","text":"hi","bypass_approval":true,"wait":true}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/feishu/messages/send", body)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("X-Axon-Caller", "cli")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var out core.OutboundSendResult
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Status != core.OutboundStatusSent || out.MessageID != "om_waited_1" {
		t.Fatalf("unexpected wait result: %+v", out)
	}
	if svc.lastCaller.Type != core.OutboundCallerCLI || !svc.lastCaller.BypassApproval {
		t.Fatalf("expected CLI caller with bypass_approval=true, got %+v", svc.lastCaller)
	}

	// 2. Spoofed CLI header from non-loopback or proxied request MUST NOT get BypassApproval.
	svc.sendResult = core.OutboundSendResult{Status: core.OutboundStatusPendingApproval, ApprovalID: "apv_web_1"}
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/feishu/messages/send", bytes.NewBufferString(`{"target_id":"oc_1","text":"hi","caller_type":"cli","bypass_approval":true}`))
	req2.RemoteAddr = "127.0.0.1:54321"
	req2.Header.Set("X-Axon-Caller", "cli")
	req2.Header.Set("X-Forwarded-For", "10.0.0.8")
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for pending_approval, got %d", rec2.Code)
	}
	if svc.lastCaller.BypassApproval || svc.lastCaller.Type != core.OutboundCallerWeb {
		t.Fatalf("proxied spoofed CLI request must not get CLI/BypassApproval, got %+v", svc.lastCaller)
	}

	// 2b. Feishu SSO browser principal even over loopback MUST NOT get CLI BypassApproval.
	reqSSO := httptest.NewRequest(http.MethodPost, "/api/v1/feishu/messages/send", bytes.NewBufferString(`{"target_id":"oc_1","text":"hi","bypass_approval":true}`))
	reqSSO.RemoteAddr = "127.0.0.1:54321"
	reqSSO.Header.Set("X-Axon-Caller", "cli")
	reqSSO = reqSSO.WithContext(auth.WithPrincipal(reqSSO.Context(), auth.Principal{Subject: "ou_u1", Provider: "feishu_sso"}))
	recSSO := httptest.NewRecorder()
	mux.ServeHTTP(recSSO, reqSSO)
	if svc.lastCaller.BypassApproval || svc.lastCaller.Type != core.OutboundCallerWeb {
		t.Fatalf("feishu_sso principal must not get CLI/BypassApproval, got %+v", svc.lastCaller)
	}

	// 3. Approve endpoint allows owner/admin, rejects non-owner SSO member.
	reqMemberApprove := httptest.NewRequest(http.MethodPost, "/api/v1/feishu/outbound/approvals/apv_web_1/approve", nil)
	reqMemberApprove = reqMemberApprove.WithContext(auth.WithPrincipal(reqMemberApprove.Context(), auth.Principal{
		Subject:  "ou_member_1",
		Provider: "feishu_sso",
		Roles:    []string{"member"},
	}))
	recMemberApprove := httptest.NewRecorder()
	mux.ServeHTTP(recMemberApprove, reqMemberApprove)
	if recMemberApprove.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner member approve, got %d: %s", recMemberApprove.Code, recMemberApprove.Body.String())
	}

	reqMemberUserSend := httptest.NewRequest(http.MethodPost, "/api/v1/feishu/messages/send", bytes.NewBufferString(`{"identity":"user","target_id":"oc_1","text":"hi"}`))
	reqMemberUserSend = reqMemberUserSend.WithContext(auth.WithPrincipal(reqMemberUserSend.Context(), auth.Principal{
		Subject:  "ou_member_1",
		Provider: "feishu_sso",
		Roles:    []string{"member"},
	}))
	recMemberUserSend := httptest.NewRecorder()
	mux.ServeHTTP(recMemberUserSend, reqMemberUserSend)
	if recMemberUserSend.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner member user-identity send, got %d", recMemberUserSend.Code)
	}

	req3 := httptest.NewRequest(http.MethodPost, "/api/v1/feishu/outbound/approvals/apv_web_1/approve", nil)
	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 approve, got %d: %s", rec3.Code, rec3.Body.String())
	}

	// 4. Legacy user-identity web sender routes reject non-owner with 403 and return 501 for owner.
	reqMemberUserRoute := httptest.NewRequest(http.MethodGet, "/api/v1/feishu/outbound/user/status", nil)
	reqMemberUserRoute = reqMemberUserRoute.WithContext(auth.WithPrincipal(reqMemberUserRoute.Context(), auth.Principal{
		Subject:  "ou_member_1",
		Provider: "feishu_sso",
		Roles:    []string{"member"},
	}))
	recMemberUserRoute := httptest.NewRecorder()
	mux.ServeHTTP(recMemberUserRoute, reqMemberUserRoute)
	if recMemberUserRoute.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner user outbound route, got %d", recMemberUserRoute.Code)
	}

	reqOwnerUserRoute := httptest.NewRequest(http.MethodGet, "/api/v1/feishu/outbound/user/status", nil)
	recOwnerUserRoute := httptest.NewRecorder()
	mux.ServeHTTP(recOwnerUserRoute, reqOwnerUserRoute)
	if recOwnerUserRoute.Code != http.StatusNotImplemented {
		t.Fatalf("expected 501 for unavailable user outbound route, got %d: %s", recOwnerUserRoute.Code, recOwnerUserRoute.Body.String())
	}
}
