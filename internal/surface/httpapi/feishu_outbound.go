package httpapi

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/auth"
	"github.com/TyrantLucifer/axon/internal/core"
)

// FeishuOutboundService is the narrow surface contract for outbound Feishu delivery,
// approvals, policy config, and audit logs (A2 compliant: no engine/store/worker imports).
type FeishuOutboundService interface {
	SendOutbound(ctx context.Context, caller core.OutboundCaller, req core.OutboundSendReq) (core.OutboundSendResult, error)
	PatchOutboundCard(ctx context.Context, caller core.OutboundCaller, req core.OutboundCardPatchReq) (core.OutboundSendResult, error)
	ApproveOutbound(ctx context.Context, approvalID, actor string) (core.OutboundSendResult, core.OutboundApproval, error)
	RejectOutbound(ctx context.Context, approvalID, actor, reason string) (core.OutboundApproval, error)
	WaitOutboundApproval(ctx context.Context, approvalID string) (core.OutboundApproval, error)
	GetOutboundApproval(ctx context.Context, approvalID string) (core.OutboundApproval, error)
	ListOutboundApprovals(ctx context.Context, statusFilter string, limit int) ([]core.OutboundApproval, error)
	ListOutboundAudit(ctx context.Context, limit int) ([]core.OutboundAuditRecord, error)
	OutboundStatus(ctx context.Context) core.OutboundStatusView
	UpdateOutboundConfig(ctx context.Context, cfg core.FeishuOutboundConfig) (core.OutboundStatusView, error)
	ListOutboundChats(ctx context.Context, query string) ([]core.OutboundChatOption, string, error)
}

func (s *Server) SetFeishuOutbound(svc FeishuOutboundService) {
	s.feishuOutbound = svc
}

type outboundSendHTTPRequest struct {
	core.OutboundSendReq
	CallerType     string `json:"caller_type,omitempty"`
	BypassApproval bool   `json:"bypass_approval,omitempty"`
	Wait           bool   `json:"wait,omitempty"`
	WaitTimeoutSec int    `json:"wait_timeout_sec,omitempty"`
}

func (s *Server) handleFeishuMessagesSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.feishuOutbound == nil {
		writeErr(w, http.StatusBadRequest, "飞书外发服务未初始化")
		return
	}
	var payload outboundSendHTTPRequest
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	s.dispatchOutboundSend(w, r, payload)
}

func (s *Server) handleFeishuMessagesReply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.feishuOutbound == nil {
		writeErr(w, http.StatusBadRequest, "飞书外发服务未初始化")
		return
	}
	var payload outboundSendHTTPRequest
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(payload.ReplyToMsgID) == "" {
		writeErr(w, http.StatusBadRequest, "reply_to message_id is required")
		return
	}
	s.dispatchOutboundSend(w, r, payload)
}

// isTrustedLocalCLI verifies that a request claiming local CLI privilege arrived directly over
// loopback without reverse-proxy forwarding headers and under a trusted admin/local auth principal
// (never Feishu SSO browser sessions or remote callers).
func isTrustedLocalCLI(r *http.Request) bool {
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Axon-Caller")), string(core.OutboundCallerCLI)) {
		return false
	}
	if strings.TrimSpace(r.Header.Get("X-Forwarded-For")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Real-IP")) != "" ||
		strings.TrimSpace(r.Header.Get("Forwarded")) != "" {
		return false
	}
	if !isLoopbackRemoteAddr(r.RemoteAddr) {
		return false
	}
	if p, ok := auth.PrincipalFromContext(r.Context()); ok {
		return p.Provider == "admin_token" || p.Provider == auth.ModeNone
	}
	return true
}

func isLoopbackRemoteAddr(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		host = strings.TrimSpace(remoteAddr)
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// isOwnerOrAdminRequest enforces owner/admin authorization when auth principal context is present,
// preventing non-owner SSO members from managing user-identity credentials, sending as the owner,
// updating outbound policy, or self-approving outbound messages.
func isOwnerOrAdminRequest(r *http.Request) bool {
	if p, ok := auth.PrincipalFromContext(r.Context()); ok {
		return hasOwnerOrAdminRole(p)
	}
	return true
}

func (s *Server) dispatchOutboundSend(w http.ResponseWriter, r *http.Request, payload outboundSendHTTPRequest) {
	if strings.EqualFold(strings.TrimSpace(string(payload.Identity)), string(core.OutboundIdentityUser)) && !isOwnerOrAdminRequest(r) {
		writeErr(w, http.StatusForbidden, "only owner/admin can send messages with user identity")
		return
	}
	callerType := core.OutboundCallerWeb
	bypass := false
	if isTrustedLocalCLI(r) {
		callerType = core.OutboundCallerCLI
		bypass = payload.BypassApproval
	}
	caller := core.OutboundCaller{
		Type:           callerType,
		BypassApproval: bypass,
	}

	res, err := s.feishuOutbound.SendOutbound(r.Context(), caller, payload.OutboundSendReq)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if payload.Wait && res.Status == core.OutboundStatusPendingApproval && res.ApprovalID != "" {
		timeoutSec := payload.WaitTimeoutSec
		if timeoutSec <= 0 {
			timeoutSec = 120
		}
		if timeoutSec > 600 {
			timeoutSec = 600
		}
		waitCtx, cancel := context.WithTimeout(r.Context(), time.Duration(timeoutSec)*time.Second)
		defer cancel()
		apv, wErr := s.feishuOutbound.WaitOutboundApproval(waitCtx, res.ApprovalID)
		if wErr == nil && apv.ID != "" {
			res.Status = apv.Status
			res.MessageID = apv.SentMessageID
			if apv.ErrorMessage != "" {
				res.Message = apv.ErrorMessage
			} else if apv.Status == core.OutboundStatusSent {
				res.Message = "approved and sent"
			}
		}
	}

	statusCode := http.StatusOK
	switch res.Status {
	case core.OutboundStatusPendingApproval:
		statusCode = http.StatusAccepted
	case core.OutboundStatusBlocked:
		statusCode = http.StatusForbidden
		if res.ErrorCode == "INVALID_REQUEST" || res.ErrorCode == "USER_IDENTITY_CARD_UNSUPPORTED" ||
			res.ErrorCode == "FORMAT_UNSUPPORTED" || res.ErrorCode == "REPLY_UNSUPPORTED" ||
			res.ErrorCode == "THREAD_REPLY_UNSUPPORTED" || res.ErrorCode == "MENTIONS_UNSUPPORTED" {
			statusCode = http.StatusBadRequest
		} else if res.ErrorCode == "RATE_LIMITED" {
			statusCode = http.StatusTooManyRequests
		}
	case core.OutboundStatusFailed:
		statusCode = http.StatusBadGateway
	}
	writeJSON(w, statusCode, res)
}

func (s *Server) handleFeishuMessagesSubroutes(w http.ResponseWriter, r *http.Request) {
	if s.feishuOutbound == nil {
		writeErr(w, http.StatusBadRequest, "飞书外发服务未初始化")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/feishu/messages/")
	if strings.HasSuffix(rest, "/card") {
		if r.Method != http.MethodPatch && r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		msgID := strings.TrimSuffix(rest, "/card")
		var body struct {
			Card   map[string]any `json:"card"`
			Reason string         `json:"reason,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		callerType := core.OutboundCallerWeb
		if isTrustedLocalCLI(r) {
			callerType = core.OutboundCallerCLI
		}
		res, err := s.feishuOutbound.PatchOutboundCard(r.Context(), core.OutboundCaller{Type: callerType}, core.OutboundCardPatchReq{
			MessageID: msgID,
			Card:      body.Card,
			Reason:    body.Reason,
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, res)
			return
		}
		if res.Status == core.OutboundStatusBlocked {
			writeJSON(w, http.StatusBadRequest, res)
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}
	writeErr(w, http.StatusNotFound, "unknown feishu messages route")
}

func (s *Server) handleFeishuOutboundStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.feishuOutbound == nil {
		writeJSON(w, http.StatusOK, core.OutboundStatusView{
			Enabled:       false,
			BotAllowChats: []string{},
			ExcludeChats:  []string{},
			Senders:       []core.OutboundSenderHealth{},
		})
		return
	}
	writeJSON(w, http.StatusOK, s.feishuOutbound.OutboundStatus(r.Context()))
}

func (s *Server) handleFeishuOutboundConfig(w http.ResponseWriter, r *http.Request) {
	if s.feishuOutbound == nil {
		writeErr(w, http.StatusBadRequest, "飞书外发服务未初始化")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.feishuOutbound.OutboundStatus(r.Context()))
	case http.MethodPut, http.MethodPost:
		if !isOwnerOrAdminRequest(r) {
			writeErr(w, http.StatusForbidden, "only owner/admin can update outbound config")
			return
		}
		var cfg core.FeishuOutboundConfig
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		st, err := s.feishuOutbound.UpdateOutboundConfig(r.Context(), cfg)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, st)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleFeishuOutboundApprovals(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.feishuOutbound == nil {
		writeJSON(w, http.StatusOK, map[string]any{"approvals": []core.OutboundApproval{}})
		return
	}
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := s.feishuOutbound.ListOutboundApprovals(r.Context(), statusFilter, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if items == nil {
		items = []core.OutboundApproval{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"approvals": items})
}

func (s *Server) handleFeishuOutboundApprovalSubroutes(w http.ResponseWriter, r *http.Request) {
	if s.feishuOutbound == nil {
		writeErr(w, http.StatusBadRequest, "飞书外发服务未初始化")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/feishu/outbound/approvals/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || strings.TrimSpace(parts[0]) == "" {
		writeErr(w, http.StatusBadRequest, "missing approval_id")
		return
	}
	approvalID := parts[0]

	if len(parts) == 1 && r.Method == http.MethodGet {
		apv, err := s.feishuOutbound.GetOutboundApproval(r.Context(), approvalID)
		if err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, apv)
		return
	}

	if len(parts) == 2 && r.Method == http.MethodPost {
		if !isOwnerOrAdminRequest(r) {
			writeErr(w, http.StatusForbidden, "only owner/admin can approve or reject outbound messages")
			return
		}
		action := parts[1]
		switch action {
		case "approve":
			actor := "admin"
			if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Axon-Caller")), string(core.OutboundCallerCLI)) {
				actor = "cli_admin"
			}
			res, apv, err := s.feishuOutbound.ApproveOutbound(r.Context(), approvalID, actor)
			if err != nil {
				writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "result": res, "approval": apv})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"result": res, "approval": apv})
			return
		case "reject":
			var body struct {
				Reason string `json:"reason"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			actor := "admin"
			if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Axon-Caller")), string(core.OutboundCallerCLI)) {
				actor = "cli_admin"
			}
			apv, err := s.feishuOutbound.RejectOutbound(r.Context(), approvalID, actor, body.Reason)
			if err != nil {
				writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "approval": apv})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"approval": apv})
			return
		}
	}
	writeErr(w, http.StatusNotFound, "unknown approval route")
}

func (s *Server) handleFeishuOutboundAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.feishuOutbound == nil {
		writeJSON(w, http.StatusOK, map[string]any{"records": []core.OutboundAuditRecord{}})
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	records, err := s.feishuOutbound.ListOutboundAudit(r.Context(), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if records == nil {
		records = []core.OutboundAuditRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": records})
}

func (s *Server) handleFeishuOutboundChats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.feishuOutbound == nil {
		writeErr(w, http.StatusBadRequest, "飞书外发服务未初始化")
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	chats, identity, err := s.feishuOutbound.ListOutboundChats(r.Context(), query)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"identity": identity,
		"chats":    chats,
	})
}

func (s *Server) handleFeishuOutboundUserSubroutes(w http.ResponseWriter, r *http.Request) {
	if !isOwnerOrAdminRequest(r) {
		writeErr(w, http.StatusForbidden, "only owner/admin can access user-identity outbound endpoints")
		return
	}
	writeErr(w, http.StatusNotImplemented, "user-identity web sender is not available; use official Feishu bot outbound")
}
