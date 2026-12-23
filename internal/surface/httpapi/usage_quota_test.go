package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/engines"
)

func TestHandleUsageQuotasRoute(t *testing.T) {
	srv := NewServer(core.NewEventBus(), nil)
	mux := http.NewServeMux()
	srv.Register(mux)

	// Without engines manager wired -> 503.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/usage/quotas", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when engines nil, got %d", rec.Code)
	}

	// Non-GET method -> 405.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/usage/quotas", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on POST, got %d", rec.Code)
	}

	// With engines manager wired -> 200 JSON overview.
	engMgr := engines.NewManager(nil, t.TempDir(), t.TempDir())
	srv.SetEngines(engMgr)

	req = httptest.NewRequest(http.MethodGet, "/api/v1/usage/quotas?refresh=1", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with engines wired, got %d: %s", rec.Code, rec.Body.String())
	}
	var ov core.SubscriptionQuotaOverview
	if err := json.Unmarshal(rec.Body.Bytes(), &ov); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if ov.Items == nil {
		t.Fatalf("expected non-nil items slice in response")
	}
}
