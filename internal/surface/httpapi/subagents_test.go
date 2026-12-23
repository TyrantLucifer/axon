package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/onecontext"
)

type fakeSubagentCtrl struct {
	*fakeController
	subagents []core.SubagentLifecyclePayload
	page      core.SubagentEventsPage
	lastRunID string
	lastAfter uint64
	lastLimit int
}

func (f *fakeSubagentCtrl) ListSessionSubagents(_ context.Context, _ string) ([]core.SubagentLifecyclePayload, error) {
	return f.subagents, nil
}

func (f *fakeSubagentCtrl) ReplaySubagentEvents(_ context.Context, _, runID string, afterSeq uint64, limit int) (core.SubagentEventsPage, error) {
	f.lastRunID = runID
	f.lastAfter = afterSeq
	f.lastLimit = limit
	return f.page, nil
}

type fakeGrantValidator struct {
	validToken string
	wctx       core.WorkerSessionContext
}

func (v *fakeGrantValidator) ValidateWorkerGrant(_ context.Context, token string) (core.WorkerSessionContext, bool) {
	if token == v.validToken {
		return v.wctx, true
	}
	return core.WorkerSessionContext{}, false
}

func TestSubagentHTTPRoutes(t *testing.T) {
	ctrl := &fakeSubagentCtrl{
		fakeController: &fakeController{
			sessions: map[string]core.Session{},
			events:   map[string][]core.CanonicalEvent{},
		},
		subagents: []core.SubagentLifecyclePayload{
			{
				SubagentRunRef: core.SubagentRunRef{
					RunID:           "dlg_1",
					ParentSessionID: "sess_1",
					Kind:            core.SubagentKindManagedSession,
					Engine:          "codex",
					ChildSessionID:  "sess_child_1",
				},
				Revision:   2,
				Status:     "running",
				LatestStep: "go test ./...",
				ObservedAt: time.Now().UTC(),
			},
		},
		page: core.SubagentEventsPage{
			Events: []core.CanonicalEvent{
				{Seq: 3, SessionID: "sess_child_1", Type: core.EventWorkerDelta, Payload: json.RawMessage(`{"delta":"hi"}`)},
			},
			NextAfterSeq: 3,
			LatestSeq:    5,
			HasMore:      true,
			Truncated:    false,
		},
	}

	srv := NewServer(core.NewEventBus(), ctrl)
	mux := http.NewServeMux()
	srv.Register(mux)

	// GET /api/v1/sessions/sess_1/subagents
	reqList := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/sess_1/subagents", nil)
	recList := httptest.NewRecorder()
	mux.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d body=%s", recList.Code, recList.Body.String())
	}
	if !strings.Contains(recList.Body.String(), `"run_id":"dlg_1"`) {
		t.Fatalf("unexpected subagents list response: %s", recList.Body.String())
	}

	// GET /api/v1/sessions/sess_1/subagents/dlg_1/events?after_seq=2&limit=50
	reqEv := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/sess_1/subagents/dlg_1/events?after_seq=2&limit=50", nil)
	recEv := httptest.NewRecorder()
	mux.ServeHTTP(recEv, reqEv)
	if recEv.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d body=%s", recEv.Code, recEv.Body.String())
	}
	if ctrl.lastRunID != "dlg_1" || ctrl.lastAfter != 2 || ctrl.lastLimit != 50 {
		t.Fatalf("unexpected ReplaySubagentEvents args: runID=%q after=%d limit=%d", ctrl.lastRunID, ctrl.lastAfter, ctrl.lastLimit)
	}
	var gotPage core.SubagentEventsPage
	if err := json.Unmarshal(recEv.Body.Bytes(), &gotPage); err != nil {
		t.Fatalf("decode page: %v", err)
	}
	if gotPage.NextAfterSeq != 3 || gotPage.LatestSeq != 5 || !gotPage.HasMore {
		t.Fatalf("unexpected page response: %+v", gotPage)
	}
}

func TestWorkerMCPHandlerLoopbackAuthAndDispatch(t *testing.T) {
	validator := &fakeGrantValidator{
		validToken: "valid-worker-grant",
		wctx: core.WorkerSessionContext{
			SessionID: "sess_verified",
			Worker:    "agy",
			Zone:      "corp",
			TrustTier: "personal",
		},
	}

	var capturedCtx core.WorkerSessionContext
	mcpEcho := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wctx, ok := onecontext.WorkerContextFromContext(r.Context())
		if !ok {
			http.Error(w, "missing context", http.StatusInternalServerError)
			return
		}
		capturedCtx = wctx
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	workerHandler := NewWorkerMCPHandler(validator, mcpEcho)
	protectedNext := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot) // sentinel proving normal auth chain ran
	})
	dispatch := WrapWorkerMCPDispatch("/api/v1/worker-mcp", workerHandler, protectedNext)

	// 1. Non-loopback caller -> 403 Forbidden.
	reqExt := httptest.NewRequest(http.MethodPost, "/api/v1/worker-mcp", nil)
	reqExt.RemoteAddr = "10.0.0.5:43210"
	reqExt.Header.Set("Authorization", "Bearer valid-worker-grant")
	recExt := httptest.NewRecorder()
	dispatch.ServeHTTP(recExt, reqExt)
	if recExt.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback caller, got %d", recExt.Code)
	}

	// 2. Loopback caller with X-Forwarded-For -> 403 Forbidden.
	reqFwd := httptest.NewRequest(http.MethodPost, "/api/v1/worker-mcp", nil)
	reqFwd.RemoteAddr = "127.0.0.1:43210"
	reqFwd.Header.Set("X-Forwarded-For", "198.51.100.1")
	reqFwd.Header.Set("Authorization", "Bearer valid-worker-grant")
	recFwd := httptest.NewRecorder()
	dispatch.ServeHTTP(recFwd, reqFwd)
	if recFwd.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for forwarded request, got %d", recFwd.Code)
	}

	// 3. Loopback caller with missing/bad grant -> 401 Unauthorized.
	reqBad := httptest.NewRequest(http.MethodPost, "/api/v1/worker-mcp", nil)
	reqBad.RemoteAddr = "127.0.0.1:43210"
	reqBad.Header.Set("Authorization", "Bearer wrong-token")
	recBad := httptest.NewRecorder()
	dispatch.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad worker grant, got %d", recBad.Code)
	}

	// 4. Loopback caller with valid WorkerGrant -> 200 OK + WorkerSessionContext injected.
	reqOK := httptest.NewRequest(http.MethodPost, "/api/v1/worker-mcp", nil)
	reqOK.RemoteAddr = "127.0.0.1:43210"
	reqOK.Header.Set("Authorization", "Bearer valid-worker-grant")
	recOK := httptest.NewRecorder()
	dispatch.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK || capturedCtx.SessionID != "sess_verified" {
		t.Fatalf("expected 200 OK with verified context, got code=%d ctx=%+v", recOK.Code, capturedCtx)
	}

	// 5. Normal user /mcp route still passes through auth middleware (protectedNext).
	reqUserMCP := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	reqUserMCP.RemoteAddr = "127.0.0.1:43210"
	recUserMCP := httptest.NewRecorder()
	dispatch.ServeHTTP(recUserMCP, reqUserMCP)
	if recUserMCP.Code != http.StatusTeapot {
		t.Fatalf("expected /mcp to stay on normal auth middleware path (418 sentinel), got %d", recUserMCP.Code)
	}
}
