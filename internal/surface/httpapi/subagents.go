package httpapi

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/onecontext"
)

type subagentController interface {
	ListSessionSubagents(ctx context.Context, sessionID string) ([]core.SubagentLifecyclePayload, error)
	ReplaySubagentEvents(ctx context.Context, sessionID, runID string, afterSeq uint64, limit int) (core.SubagentEventsPage, error)
}

// WorkerGrantValidator validates session-bound WorkerGrant tokens for /api/v1/worker-mcp.
type WorkerGrantValidator interface {
	ValidateWorkerGrant(ctx context.Context, token string) (core.WorkerSessionContext, bool)
}

func (s *Server) handleSessionSubagents(w http.ResponseWriter, r *http.Request, sessionID string, subparts []string) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	sc, ok := s.ctrl.(subagentController)
	if !ok {
		if len(subparts) == 0 {
			writeJSON(w, http.StatusOK, map[string]any{"subagents": []core.SubagentLifecyclePayload{}})
			return
		}
		writeErr(w, http.StatusNotImplemented, "subagent inspection not supported")
		return
	}

	switch len(subparts) {
	case 0:
		items, err := sc.ListSessionSubagents(r.Context(), sessionID)
		if err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		if items == nil {
			items = []core.SubagentLifecyclePayload{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"subagents": items})

	case 2:
		if subparts[1] != "events" {
			writeErr(w, http.StatusNotFound, "unknown subagent subroute")
			return
		}
		runID := strings.TrimSpace(subparts[0])
		if runID == "" {
			writeErr(w, http.StatusBadRequest, "missing subagent run_id")
			return
		}
		q := r.URL.Query()
		afterSeq, _ := strconv.ParseUint(q.Get("after_seq"), 10, 64)
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit <= 0 {
			limit = core.DefaultNativeSubLogPageLimit
		}
		page, err := sc.ReplaySubagentEvents(r.Context(), sessionID, runID, afterSeq, limit)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if page.Events == nil {
			page.Events = []core.CanonicalEvent{}
		}
		writeJSON(w, http.StatusOK, page)

	default:
		writeErr(w, http.StatusNotFound, "unknown subagent subroute")
	}
}

// NewWorkerMCPHandler wraps a restricted Worker MCP server with loopback-only network enforcement
// and WorkerGrant bearer authentication, independent of user auth middleware.
func NewWorkerMCPHandler(validator WorkerGrantValidator, mcpHandler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackWorkerRequest(r) {
			writeErr(w, http.StatusForbidden, "worker-mcp is restricted to loopback callers")
			return
		}
		if validator == nil || mcpHandler == nil {
			writeErr(w, http.StatusServiceUnavailable, "worker-mcp is not configured")
			return
		}
		token := extractBearerToken(r.Header.Get("Authorization"))
		if token == "" {
			writeErr(w, http.StatusUnauthorized, "missing worker grant bearer token")
			return
		}
		wctx, ok := validator.ValidateWorkerGrant(r.Context(), token)
		if !ok {
			writeErr(w, http.StatusUnauthorized, "invalid or expired worker grant")
			return
		}
		req := r.WithContext(onecontext.WithWorkerContext(r.Context(), wctx))
		mcpHandler.ServeHTTP(w, req)
	})
}

// WrapWorkerMCPDispatch routes exact matches on workerMCPPath directly to workerHandler
// before user authentication middleware, keeping /mcp and all other /api/v1/* routes untouched.
func WrapWorkerMCPDispatch(workerMCPPath string, workerHandler, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if workerHandler != nil && r.URL.Path == workerMCPPath {
			workerHandler.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isLoopbackWorkerRequest(r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get("X-Forwarded-For")) != "" || strings.TrimSpace(r.Header.Get("X-Real-IP")) != "" {
		return false
	}
	remote := strings.TrimSpace(r.RemoteAddr)
	if remote == "" {
		return false
	}
	host := remote
	if h, _, err := net.SplitHostPort(remote); err == nil {
		host = h
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func extractBearerToken(header string) string {
	h := strings.TrimSpace(header)
	if len(h) < 7 || !strings.EqualFold(h[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(h[7:])
}
