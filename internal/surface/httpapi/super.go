package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
)

type superChatController interface {
	GetSuperOverview(ctx context.Context) (core.SuperOverview, error)
	CreateDecisionCard(ctx context.Context, card core.DecisionCard) (core.DecisionCard, error)
	ListSessionDecisions(ctx context.Context, sessionID string, onlyPending bool) ([]core.DecisionCard, error)
	PickDecisionCard(ctx context.Context, cardID, optionLabel, customNote, surfaceName string, notifyRouter bool) (core.DecisionCard, error)
	DismissDecisionCard(ctx context.Context, cardID string) (core.DecisionCard, error)
	DismissAllPendingDecisions(ctx context.Context, sessionID string) (int, error)
	SendPromptWithQuote(ctx context.Context, sessionID, surfaceName, text, mode, quoteCardID string, attachments []core.Attachment) (bool, error)
	PerformSuperHandover(ctx context.Context, sessionID, trigger string) (core.SuperHandoverRecord, error)
}

func (s *Server) handleSuperSubroutes(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.ctrl.(superChatController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "super chat not supported")
		return
	}
	sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/super/"), "/")
	switch sub {
	case "overview", "":
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		ov, err := sc.GetSuperOverview(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, ov)

	case "missions":
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		type missionTimelineController interface {
			BuildSuperMissionTimeline(ctx context.Context, sessionID string) (core.SuperMissionTimeline, error)
		}
		mc, ok := s.ctrl.(missionTimelineController)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "super mission timeline not supported")
			return
		}
		tl, err := mc.BuildSuperMissionTimeline(r.Context(), r.URL.Query().Get("session_id"))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, tl)

	case "decisions":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req core.DecisionCard
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		created, err := sc.CreateDecisionCard(r.Context(), req)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, created)

	case "handover":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			SessionID string `json:"session_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		rec, err := sc.PerformSuperHandover(r.Context(), req.SessionID, "manual")
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, rec)

	case "routing":
		type routingController interface {
			GetSuperRoutingConfig() core.SuperRoutingConfig
			UpdateSuperRoutingConfig(ctx context.Context, next core.SuperRoutingConfig, applyToBrain bool) (core.SuperRoutingConfig, error)
		}
		rc, ok := s.ctrl.(routingController)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "super routing config not supported")
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, rc.GetSuperRoutingConfig())
		case http.MethodPut, http.MethodPatch, http.MethodPost:
			var req struct {
				core.SuperRoutingConfig
				ApplyToBrain *bool `json:"apply_to_brain,omitempty"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeErr(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			apply := true
			if req.ApplyToBrain != nil {
				apply = *req.ApplyToBrain
			}
			updated, err := rc.UpdateSuperRoutingConfig(r.Context(), req.SuperRoutingConfig, apply)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, updated)
		default:
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		}

	case "routing/reset":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		type routingResetter interface {
			ResetSuperRoutingConfig(ctx context.Context) (core.SuperRoutingConfig, error)
		}
		rr, ok := s.ctrl.(routingResetter)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "super routing reset not supported")
			return
		}
		updated, err := rr.ResetSuperRoutingConfig(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, updated)

	default:
		writeErr(w, http.StatusNotFound, "unknown super endpoint")
	}
}

func (s *Server) handleDecisionSubroutes(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.ctrl.(superChatController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "decision cards not supported")
		return
	}
	sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/decisions/"), "/")
	parts := strings.Split(sub, "/")
	if len(parts) != 2 || r.Method != http.MethodPost {
		writeErr(w, http.StatusNotFound, "unknown decision endpoint")
		return
	}
	cardID, action := parts[0], parts[1]
	switch action {
	case "pick":
		var req struct {
			Option  string `json:"option"`
			Note    string `json:"note"`
			Surface string `json:"surface"`
			Effect  string `json:"effect,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		notifyRouter := !strings.EqualFold(strings.TrimSpace(req.Effect), core.DecisionEffectAck) || strings.TrimSpace(req.Note) != ""
		updated, err := sc.PickDecisionCard(r.Context(), cardID, req.Option, req.Note, req.Surface, notifyRouter)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, updated)

	case "dismiss":
		updated, err := sc.DismissDecisionCard(r.Context(), cardID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, updated)

	default:
		writeErr(w, http.StatusNotFound, "unknown decision action")
	}
}
