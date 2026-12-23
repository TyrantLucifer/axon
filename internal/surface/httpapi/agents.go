package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
)

type agentPresetController interface {
	ListAgentPresets() ([]core.AgentPreset, error)
	GetAgentPreset(idOrAlias string) (core.AgentPreset, error)
	SaveAgentPreset(p core.AgentPreset) (core.AgentPreset, error)
	DeleteAgentPreset(id string) error
	ResetBuiltinAgentPresets() ([]core.AgentPreset, error)
	CreateSessionWithOptions(ctx context.Context, opts core.CreateSessionOptions) (core.Session, error)
	DelegateSubtask(ctx context.Context, parentSessionID, presetID, workerName, task string) (core.DelegationTask, error)
	ListSessionDelegations(ctx context.Context, parentSessionID string) ([]core.DelegationTask, error)
}

type inlinePresetDelegator interface {
	TryInlinePresetDelegate(ctx context.Context, parentSessionID, surface, text string, attachments []core.Attachment, extraContext string) (core.DelegationTask, bool, string, error)
}

func (s *Server) handleAgents(w http.ResponseWriter, r *http.Request) {
	ac, ok := s.ctrl.(agentPresetController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "agent presets not supported")
		return
	}
	switch r.Method {
	case http.MethodGet:
		presets, err := ac.ListAgentPresets()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if presets == nil {
			presets = []core.AgentPreset{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"agents": presets})

	case http.MethodPost, http.MethodPut:
		var req core.AgentPreset
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		saved, err := ac.SaveAgentPreset(req)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, saved)

	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleAgentSubroutes(w http.ResponseWriter, r *http.Request) {
	ac, ok := s.ctrl.(agentPresetController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "agent presets not supported")
		return
	}
	sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/agents/"), "/")
	if sub == "" {
		writeErr(w, http.StatusNotFound, "missing agent id")
		return
	}
	if sub == "reset-builtins" && r.Method == http.MethodPost {
		presets, err := ac.ResetBuiltinAgentPresets()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"agents": presets})
		return
	}

	switch r.Method {
	case http.MethodGet:
		p, err := ac.GetAgentPreset(sub)
		if err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, p)

	case http.MethodPut, http.MethodPatch:
		var req core.AgentPreset
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.ID == "" {
			req.ID = sub
		}
		saved, err := ac.SaveAgentPreset(req)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, saved)

	case http.MethodDelete:
		if err := ac.DeleteAgentPreset(sub); err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "id": sub})

	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
