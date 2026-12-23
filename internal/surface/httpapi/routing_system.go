package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/TyrantLucifer/axon/internal/auth"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/upgrade"
)

type routingPolicyController interface {
	GetRoutingPolicy() routing.Policy
	UpdateRoutingPolicy(ctx context.Context, next routing.Policy) (routing.Policy, error)
	EvaluateRouting(ctx context.Context, req routing.EvalRequest) routing.EvalResult
}

// SetUpgrader attaches the in-process zero-loss self-upgrade coordinator.
func (s *Server) SetUpgrader(u *upgrade.Manager) {
	s.upgrader = u
}

func (s *Server) handleRoutingPolicy(w http.ResponseWriter, r *http.Request) {
	rc, ok := s.ctrl.(routingPolicyController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "routing policy controller not available")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, rc.GetRoutingPolicy())
	case http.MethodPut, http.MethodPost:
		var next routing.Policy
		if err := json.NewDecoder(r.Body).Decode(&next); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		saved, err := rc.UpdateRoutingPolicy(r.Context(), next)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, saved)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleRoutingEvaluate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	rc, ok := s.ctrl.(routingPolicyController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "routing policy controller not available")
		return
	}
	var req routing.EvalRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	res := rc.EvaluateRouting(r.Context(), req)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSystemUpgrade(w http.ResponseWriter, r *http.Request) {
	if s.upgrader == nil {
		writeErr(w, http.StatusServiceUnavailable, "self-upgrade manager not initialized")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.upgrader.Status())
	case http.MethodPost:
		p, ok := auth.PrincipalFromContext(r.Context())
		if !ok || !hasOwnerOrAdminRole(p) {
			writeErr(w, http.StatusForbidden, "admin or owner role required for system upgrade")
			return
		}
		if r.ContentLength != 0 {
			ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
			if !strings.HasPrefix(ct, "application/json") {
				writeErr(w, http.StatusUnsupportedMediaType, "content-type must be application/json")
				return
			}
		}
		var req upgrade.UpgradeRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		// Never trust client-supplied probe URLs at the HTTP boundary.
		req.HealthURL = ""
		req.SessionsURL = ""
		st, err := s.upgrader.TriggerSelfUpgrade(req)
		if err != nil {
			if errors.Is(err, upgrade.ErrUpgradeInProgress) {
				writeJSON(w, http.StatusConflict, map[string]any{
					"error":  err.Error(),
					"status": st,
				})
				return
			}
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, st)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func hasOwnerOrAdminRole(p auth.Principal) bool {
	if p.Provider == auth.ModeNone {
		return true
	}
	for _, role := range p.Roles {
		switch strings.ToLower(strings.TrimSpace(role)) {
		case "owner", "admin":
			return true
		}
	}
	return false
}
