package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
)

type dreamWatchdogController interface {
	GetDreamOverview(ctx context.Context) (core.DreamOverview, error)
	UpdateDreamConfig(next core.DreamConfig) (core.DreamConfig, error)
	RunDream(ctx context.Context, trigger string, lookbackHrs int) (core.DreamRun, error)
	AcceptSkillProposal(ctx context.Context, proposalID, overrideContent string) (core.SkillProposal, error)
	DismissSkillProposal(ctx context.Context, proposalID string) (core.SkillProposal, error)
	ListMemoryProposals(ctx context.Context, status string, limit int) ([]core.MemoryProposal, error)
	AcceptMemoryProposal(ctx context.Context, proposalID, overrideBody string) (core.MemoryProposal, error)
	DismissMemoryProposal(ctx context.Context, proposalID string) (core.MemoryProposal, error)
	GetWatchdogConfig() core.WatchdogConfig
	UpdateWatchdogConfig(next core.WatchdogConfig) (core.WatchdogConfig, error)
	RetryStalledSession(ctx context.Context, sessionID, surfaceName string) error
}

func (s *Server) handleDream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	dc, ok := s.ctrl.(dreamWatchdogController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "dream engine not supported")
		return
	}
	ov, err := dc.GetDreamOverview(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleDreamSubroutes(w http.ResponseWriter, r *http.Request) {
	dc, ok := s.ctrl.(dreamWatchdogController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "dream engine not supported")
		return
	}
	sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/dream/"), "/")
	parts := strings.Split(sub, "/")

	switch parts[0] {
	case "config":
		if r.Method != http.MethodPut && r.Method != http.MethodPatch {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req core.DreamConfig
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		updated, err := dc.UpdateDreamConfig(req)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, updated)

	case "run":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			LookbackHours int `json:"lookback_hours,omitempty"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		run, err := dc.RunDream(r.Context(), "manual", req.LookbackHours)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "run": run})
			return
		}
		writeJSON(w, http.StatusOK, run)

	case "proposals":
		if len(parts) != 3 || r.Method != http.MethodPost {
			writeErr(w, http.StatusNotFound, "unknown dream proposal endpoint")
			return
		}
		propID := parts[1]
		switch parts[2] {
		case "accept":
			var req struct {
				Content string `json:"content,omitempty"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			updated, err := dc.AcceptSkillProposal(r.Context(), propID, req.Content)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, updated)
		case "dismiss":
			updated, err := dc.DismissSkillProposal(r.Context(), propID)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, updated)
		default:
			writeErr(w, http.StatusNotFound, "unknown proposal action")
		}

	case "memory-proposals":
		if len(parts) == 1 && r.Method == http.MethodGet {
			status := strings.TrimSpace(r.URL.Query().Get("status"))
			items, err := dc.ListMemoryProposals(r.Context(), status, 50)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"items": items})
			return
		}
		if len(parts) != 3 || r.Method != http.MethodPost {
			writeErr(w, http.StatusNotFound, "unknown memory proposal endpoint")
			return
		}
		propID := parts[1]
		switch parts[2] {
		case "accept":
			var req struct {
				Body string `json:"body,omitempty"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			updated, err := dc.AcceptMemoryProposal(r.Context(), propID, req.Body)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, updated)
		case "dismiss":
			updated, err := dc.DismissMemoryProposal(r.Context(), propID)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, updated)
		default:
			writeErr(w, http.StatusNotFound, "unknown memory proposal action")
		}

	default:
		writeErr(w, http.StatusNotFound, "unknown dream endpoint")
	}
}

func (s *Server) handleWatchdogConfig(w http.ResponseWriter, r *http.Request) {
	dc, ok := s.ctrl.(dreamWatchdogController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "watchdog not supported")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, dc.GetWatchdogConfig())
	case http.MethodPut, http.MethodPatch:
		var req core.WatchdogConfig
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		updated, err := dc.UpdateWatchdogConfig(req)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, updated)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
