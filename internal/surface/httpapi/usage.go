package httpapi

import (
	"net/http"
	"strings"

	"github.com/TyrantLucifer/axon/internal/usage"
)

func (s *Server) SetUsage(u *usage.Service) {
	s.usage = u
}

func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	if s.usage == nil {
		writeErr(w, http.StatusServiceUnavailable, "usage service not initialized")
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	rangeKey := r.URL.Query().Get("range")
	scope := r.URL.Query().Get("scope")
	ov, err := s.usage.GlobalOverview(r.Context(), rangeKey, scope)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleUsageSubroutes(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/usage/"), "/")
	if rest == "quotas" {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if s.engines == nil {
			writeErr(w, http.StatusServiceUnavailable, "engines manager not initialized")
			return
		}
		refreshRaw := strings.TrimSpace(r.URL.Query().Get("refresh"))
		refresh := refreshRaw == "1" || strings.EqualFold(refreshRaw, "true")
		ov := s.engines.QuotaOverview(r.Context(), refresh)
		writeJSON(w, http.StatusOK, ov)
		return
	}
	if s.usage == nil {
		writeErr(w, http.StatusServiceUnavailable, "usage service not initialized")
		return
	}
	if rest == "scan" && r.Method == http.MethodPost {
		parsed, err := s.usage.ScanAll(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		rangeKey := r.URL.Query().Get("range")
		scope := r.URL.Query().Get("scope")
		ov, err := s.usage.GlobalOverview(r.Context(), rangeKey, scope)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"parsed":   parsed,
			"overview": ov,
		})
		return
	}
	writeErr(w, http.StatusNotFound, "unknown usage subroute")
}

func (s *Server) handleSessionUsage(w http.ResponseWriter, r *http.Request, sessionID string) {
	if s.usage == nil {
		writeErr(w, http.StatusServiceUnavailable, "usage service not initialized")
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	view, err := s.usage.SessionUsage(r.Context(), sessionID)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, view)
}
