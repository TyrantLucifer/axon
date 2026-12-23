package httpapi

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/TyrantLucifer/axon/internal/core"
)

type utilityController interface {
	GetUtilityConfig() core.UtilityConfig
	UpdateUtilityConfig(next core.UtilityConfig) (core.UtilityConfig, error)
	RenameSession(ctx context.Context, sessionID, title string) (core.Session, error)
	SummarizeSession(ctx context.Context, sessionID string, force bool) (core.Session, error)
	StartBatchSummarize(ctx context.Context, onlyWeak bool, limit int) (core.BatchSummarizeStatus, error)
	GetBatchSummarizeStatus() core.BatchSummarizeStatus
}

type utilityPromptsController interface {
	GetUtilityPromptsInfo(ctx context.Context) core.UtilityPromptsInfo
}

func (s *Server) handleUtilityConfig(w http.ResponseWriter, r *http.Request) {
	uc, ok := s.ctrl.(utilityController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "utility llm config not supported")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, uc.GetUtilityConfig())
	case http.MethodPut, http.MethodPatch:
		var req core.UtilityConfig
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		updated, err := uc.UpdateUtilityConfig(req)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, updated)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleUtilityPrompts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	pc, ok := s.ctrl.(utilityPromptsController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "utility prompts info not supported")
		return
	}
	writeJSON(w, http.StatusOK, pc.GetUtilityPromptsInfo(r.Context()))
}

func (s *Server) handleUtilitySummarizeBatch(w http.ResponseWriter, r *http.Request) {
	uc, ok := s.ctrl.(utilityController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "batch summarize not supported")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, uc.GetBatchSummarizeStatus())
	case http.MethodPost:
		var req struct {
			OnlyWeak *bool `json:"only_weak,omitempty"`
			Limit    int   `json:"limit,omitempty"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		onlyWeak := true
		if req.OnlyWeak != nil {
			onlyWeak = *req.OnlyWeak
		}
		st, err := uc.StartBatchSummarize(r.Context(), onlyWeak, req.Limit)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, st)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
