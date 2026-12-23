package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TyrantLucifer/axon/internal/auth"
	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/command/builtin"
	"github.com/TyrantLucifer/axon/internal/command/custom"
	"github.com/TyrantLucifer/axon/internal/core"
)

type fakeCmdOutbound struct {
	calls int
}

func (f *fakeCmdOutbound) SendOutbound(_ context.Context, caller core.OutboundCaller, req core.OutboundSendReq) (core.OutboundSendResult, error) {
	f.calls++
	st := core.OutboundStatusSent
	if req.DryRun {
		st = core.OutboundStatusDryRun
	} else if caller.Constraints.RequireApproval {
		st = core.OutboundStatusPendingApproval
	}
	return core.OutboundSendResult{
		Status:     st,
		Identity:   req.Identity,
		TargetType: req.TargetType,
		TargetID:   req.TargetID,
		ApprovalID: "apv_http_1",
	}, nil
}

func (f *fakeCmdOutbound) ListOutboundChats(context.Context, string) ([]core.OutboundChatOption, string, error) {
	return []core.OutboundChatOption{{ChatID: "oc_1", Name: "Review群"}}, "", nil
}

type promptRecordingCtrl struct {
	*fakeController
	prompts     []string
	delegations int
}

func (p *promptRecordingCtrl) SendPromptWithMode(_ context.Context, _, _, text, _ string) (bool, error) {
	p.prompts = append(p.prompts, text)
	return false, nil
}

func (p *promptRecordingCtrl) TryInlinePresetDelegate(_ context.Context, _, _, text string, _ []core.Attachment, _ string) (core.DelegationTask, bool, string, error) {
	if _, ok := core.ParseInlinePresetDirective(text); ok {
		p.delegations++
		return core.DelegationTask{ID: "dlg_unexpected"}, true, "", nil
	}
	return core.DelegationTask{}, false, text, nil
}

func TestHTTPCommandsCatalogExecuteAndPromptInterception(t *testing.T) {
	bus := core.NewEventBus()
	fc := &promptRecordingCtrl{
		fakeController: &fakeController{
			bus:      bus,
			sessions: map[string]core.Session{"sess_1": {ID: "sess_1", Title: "Test"}},
			events:   map[string][]core.CanonicalEvent{},
		},
	}
	srv := NewServer(bus, fc)

	reg := command.NewRegistry()
	outSvc := &fakeCmdOutbound{}
	_ = builtin.RegisterExplain(reg)
	_ = builtin.RegisterSend(reg, outSvc)
	srv.SetCommandRegistry(reg)

	mux := http.NewServeMux()
	srv.Register(mux)

	// 1. GET /api/v1/commands returns visible commands (/send for owner, hidden /explain excluded from default catalog).
	req := httptest.NewRequest(http.MethodGet, "/api/v1/commands", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/commands status=%d body=%s", rec.Code, rec.Body.String())
	}
	var catResp struct {
		Commands []command.CatalogEntry `json:"commands"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &catResp); err != nil {
		t.Fatalf("decode catalog: %v", err)
	}
	if len(catResp.Commands) != 1 || catResp.Commands[0].Name != "send" {
		t.Fatalf("expected 1 visible command (/send) for owner, got %+v", catResp.Commands)
	}

	// Non-owner Feishu SSO user must NOT see owner-only /send in catalog.
	guestCtx := auth.WithPrincipal(context.Background(), auth.Principal{
		Provider: "feishu_sso",
		Subject:  "ou_guest",
		Roles:    []string{"member"},
	})
	guestReq := httptest.NewRequest(http.MethodGet, "/api/v1/commands", nil).WithContext(guestCtx)
	guestRec := httptest.NewRecorder()
	mux.ServeHTTP(guestRec, guestReq)
	var guestCat struct {
		Commands []command.CatalogEntry `json:"commands"`
	}
	_ = json.Unmarshal(guestRec.Body.Bytes(), &guestCat)
	if len(guestCat.Commands) != 0 {
		t.Fatalf("expected 0 visible commands for guest, got %+v", guestCat.Commands)
	}

	// 2. POST /api/v1/sessions/sess_1/prompt with `/explain /send --as user --to oc_1 hi`
	//    is intercepted cleanly without waking LLM or calling OutboundService.
	promptBody, _ := json.Marshal(map[string]any{"text": "/explain /send --as user --to oc_1 hi", "surface": "cli"})
	pReq := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/sess_1/prompt", bytes.NewReader(promptBody))
	pRec := httptest.NewRecorder()
	mux.ServeHTTP(pRec, pReq)
	if pRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /explain in prompt, got %d: %s", pRec.Code, pRec.Body.String())
	}
	if outSvc.calls != 0 || len(fc.prompts) != 0 {
		t.Fatalf("expected zero outbound calls and zero LLM prompts, got out=%d prompts=%d", outSvc.calls, len(fc.prompts))
	}

	// 3. Invalid `/send --to oc_1` (missing body) returns 400 and NEVER falls back to LLM!
	badBody, _ := json.Marshal(map[string]any{"text": "/send --to oc_1"})
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/sess_1/prompt", bytes.NewReader(badBody))
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid /send, got %d: %s", badRec.Code, badRec.Body.String())
	}
	if len(fc.prompts) != 0 {
		t.Fatalf("invalid /send must NEVER fall back to LLM prompt, got %v", fc.prompts)
	}

	// 4. Denied non-owner `/send --to oc_1 hi` returns 403 and NEVER falls back to LLM!
	deniedBody, _ := json.Marshal(map[string]any{"text": "/send --to oc_1 hi", "surface": "cli"})
	deniedReq := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/sess_1/prompt", bytes.NewReader(deniedBody)).WithContext(guestCtx)
	deniedRec := httptest.NewRecorder()
	mux.ServeHTTP(deniedRec, deniedReq)
	if deniedRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner /send, got %d: %s", deniedRec.Code, deniedRec.Body.String())
	}
	if len(fc.prompts) != 0 || outSvc.calls != 0 {
		t.Fatalf("denied /send must NEVER fall back to LLM or call outbound")
	}

	// 5. Escaped `\/send --to oc_1 hi` strips backslash and passes literal `/send --to oc_1 hi` to LLM!
	escBody, _ := json.Marshal(map[string]any{"text": `\/send --to oc_1 hi`})
	escReq := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/sess_1/prompt", bytes.NewReader(escBody))
	escRec := httptest.NewRecorder()
	mux.ServeHTTP(escRec, escReq)
	if escRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for escaped prompt, got %d: %s", escRec.Code, escRec.Body.String())
	}
	if len(fc.prompts) != 1 || fc.prompts[0] != "/send --to oc_1 hi" {
		t.Fatalf("expected unescaped literal prompt forwarded to LLM, got %v", fc.prompts)
	}

	// 5b. P1-6: Escaped `\/delegate @rsi fix` MUST bypass TryInlinePresetDelegate and send literal text to LLM!
	escDelBody, _ := json.Marshal(map[string]any{"text": `\/delegate @rsi fix`})
	escDelReq := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/sess_1/prompt", bytes.NewReader(escDelBody))
	escDelRec := httptest.NewRecorder()
	mux.ServeHTTP(escDelRec, escDelReq)
	if escDelRec.Code != http.StatusAccepted || fc.delegations != 0 {
		t.Fatalf("expected escaped \\/delegate forwarded literally without delegation, code=%d delegations=%d", escDelRec.Code, fc.delegations)
	}
	if len(fc.prompts) != 2 || fc.prompts[1] != "/delegate @rsi fix" {
		t.Fatalf("expected literal /delegate prompt, got %v", fc.prompts)
	}

	// 6. Custom command CRUD API (/api/v1/commands/custom): owner succeeds, non-owner gets 403.
	cmgr := custom.NewManager(t.TempDir(), reg, nil, nil)
	_ = cmgr.RegisterRunAndReload()
	srv.SetCustomCommandStore(cmgr)

	saveBody, _ := json.Marshal(custom.Manifest{
		Name:     "standup",
		Summary:  "每日站会汇总",
		Template: "总结今日进展：{{args}}",
	})
	guestSaveReq := httptest.NewRequest(http.MethodPost, "/api/v1/commands/custom", bytes.NewReader(saveBody)).WithContext(guestCtx)
	guestSaveRec := httptest.NewRecorder()
	mux.ServeHTTP(guestSaveRec, guestSaveReq)
	if guestSaveRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner saving custom command, got %d", guestSaveRec.Code)
	}

	ownerSaveReq := httptest.NewRequest(http.MethodPost, "/api/v1/commands/custom", bytes.NewReader(saveBody))
	ownerSaveRec := httptest.NewRecorder()
	mux.ServeHTTP(ownerSaveRec, ownerSaveReq)
	if ownerSaveRec.Code != http.StatusOK {
		t.Fatalf("expected 200 saving custom command, got %d: %s", ownerSaveRec.Code, ownerSaveRec.Body.String())
	}

	// Verify GET /api/v1/commands marks custom command with is_custom=true.
	catAfterReq := httptest.NewRequest(http.MethodGet, "/api/v1/commands", nil)
	catAfterRec := httptest.NewRecorder()
	mux.ServeHTTP(catAfterRec, catAfterReq)
	var catAfter struct {
		Commands []command.CatalogEntry `json:"commands"`
	}
	_ = json.Unmarshal(catAfterRec.Body.Bytes(), &catAfter)
	foundCustom := false
	for _, c := range catAfter.Commands {
		if c.Name == "standup" && c.IsCustom {
			foundCustom = true
		}
	}
	if !foundCustom {
		t.Fatalf("expected standup with is_custom=true in catalog, got %+v", catAfter.Commands)
	}

	// 7. POST /api/v1/commands/explain supports multi-origin simulation with zero side effects,
	//    strips optional `/explain` prefix, and never lets non-owner escalate verified_owner.
	expBody, _ := json.Marshal(map[string]any{
		"text":   "/explain /send --as user --to oc_1 测试消息",
		"origin": "feishu_bot_group",
	})
	expReq := httptest.NewRequest(http.MethodPost, "/api/v1/commands/explain", bytes.NewReader(expBody))
	expRec := httptest.NewRecorder()
	mux.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for explain, got %d: %s", expRec.Code, expRec.Body.String())
	}
	var expResp struct {
		Explanation command.Explanation `json:"explanation"`
		Text        string              `json:"text"`
	}
	if err := json.Unmarshal(expRec.Body.Bytes(), &expResp); err != nil {
		t.Fatalf("decode explain response: %v", err)
	}
	if expResp.Explanation.Status != "denied" || expResp.Explanation.ErrorCode != "ORIGIN_NOT_ALLOWED" || expResp.Explanation.Origin != core.OriginFeishuBotGroup {
		t.Fatalf("expected /send denied in feishu_bot_group, got %+v", expResp.Explanation)
	}
	if outSvc.calls != 0 {
		t.Fatalf("explain must have zero side effects, got outSvc.calls=%d", outSvc.calls)
	}

	// Owner can simulate non-owner (verified_owner=false) on Web -> /send denied as OWNER_REQUIRED.
	simNonOwnerBody, _ := json.Marshal(map[string]any{
		"text":           "/send --to oc_1 hi",
		"origin":         "web",
		"verified_owner": false,
	})
	simNonOwnerReq := httptest.NewRequest(http.MethodPost, "/api/v1/commands/explain", bytes.NewReader(simNonOwnerBody))
	simNonOwnerRec := httptest.NewRecorder()
	mux.ServeHTTP(simNonOwnerRec, simNonOwnerReq)
	var simNonOwnerResp struct {
		Explanation command.Explanation `json:"explanation"`
	}
	_ = json.Unmarshal(simNonOwnerRec.Body.Bytes(), &simNonOwnerResp)
	if simNonOwnerResp.Explanation.Status != "denied" || simNonOwnerResp.Explanation.ErrorCode != "OWNER_REQUIRED" || simNonOwnerResp.Explanation.VerifiedOwner {
		t.Fatalf("expected owner simulating non-owner to get OWNER_REQUIRED, got %+v", simNonOwnerResp.Explanation)
	}

	// Non-owner guest attempting to pass verified_owner=true MUST stay denied (no escalation).
	guestSpoofBody, _ := json.Marshal(map[string]any{
		"text":           "/send --to oc_1 hi",
		"origin":         "web",
		"verified_owner": true,
	})
	guestSpoofReq := httptest.NewRequest(http.MethodPost, "/api/v1/commands/explain", bytes.NewReader(guestSpoofBody)).WithContext(guestCtx)
	guestSpoofRec := httptest.NewRecorder()
	mux.ServeHTTP(guestSpoofRec, guestSpoofReq)
	var guestSpoofResp struct {
		Explanation command.Explanation `json:"explanation"`
	}
	_ = json.Unmarshal(guestSpoofRec.Body.Bytes(), &guestSpoofResp)
	if guestSpoofResp.Explanation.Status != "denied" || guestSpoofResp.Explanation.ErrorCode != "OWNER_REQUIRED" || guestSpoofResp.Explanation.VerifiedOwner {
		t.Fatalf("non-owner guest must NOT escalate verified_owner in explain, got %+v", guestSpoofResp.Explanation)
	}

	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/commands/custom/standup", nil)
	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting custom command, got %d: %s", delRec.Code, delRec.Body.String())
	}
}
