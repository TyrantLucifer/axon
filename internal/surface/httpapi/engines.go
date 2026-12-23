package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/TyrantLucifer/axon/internal/engines"
)

func (s *Server) SetEngines(mgr *engines.Manager) {
	s.engines = mgr
}

func (s *Server) handleEngines(w http.ResponseWriter, r *http.Request) {
	if s.engines == nil {
		writeErr(w, http.StatusServiceUnavailable, "engines manager not initialized")
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, s.engines.Overview())
}

func (s *Server) handleEngineSubroutes(w http.ResponseWriter, r *http.Request) {
	if s.engines == nil {
		writeErr(w, http.StatusServiceUnavailable, "engines manager not initialized")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/engines/"), "/")
	if rest == "" {
		writeErr(w, http.StatusNotFound, "missing engine action")
		return
	}

	switch rest {
	case "scan":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		checkRemote := true
		if q := strings.TrimSpace(r.URL.Query().Get("remote")); q == "0" || strings.EqualFold(q, "false") {
			checkRemote = false
		}
		ov := s.engines.Scan(r.Context(), checkRemote)
		writeJSON(w, http.StatusOK, ov)
		return

	case "upgrade-all":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		results, ov := s.engines.UpgradeAll(r.Context())
		writeJSON(w, http.StatusOK, map[string]any{
			"results":  results,
			"overview": ov,
		})
		return
	}

	parts := strings.Split(rest, "/")
	if len(parts) != 2 || r.Method != http.MethodPost {
		writeErr(w, http.StatusNotFound, "unknown engine subroute")
		return
	}
	engineName, action := parts[0], parts[1]

	switch action {
	case "upgrade":
		res, ov, err := s.engines.Upgrade(r.Context(), engineName)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":    err.Error(),
				"result":   res,
				"overview": ov,
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"result":   res,
			"overview": ov,
		})
	case "toggle":
		var req struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		ov, err := s.engines.ToggleManaged(engineName, req.Enabled)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, ov)
	case "default":
		ov, err := s.engines.SetDefault(engineName)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, ov)
	default:
		writeErr(w, http.StatusNotFound, "unknown engine action")
	}
}
