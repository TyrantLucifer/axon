package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/providers"
)

func TestProvidersHTTPAPILifecycle(t *testing.T) {
	homeDir := filepath.Join(t.TempDir(), "home")
	dataDir := filepath.Join(homeDir, ".axon")
	if err := os.MkdirAll(homeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(core.NewEventBus(), nil)
	srv.SetProviders(providers.NewManager(homeDir, dataDir))
	mux := http.NewServeMux()
	srv.Register(mux)

	// 1. GET /api/v1/providers returns 6 targets & presets.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/providers", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/providers = %d: %s", rec.Code, rec.Body.String())
	}
	var ov core.ProvidersOverview
	if err := json.Unmarshal(rec.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if len(ov.Targets) != 6 {
		t.Fatalf("expected 6 targets (pi, deepseek, claude, codex, gemini, agy), got %d", len(ov.Targets))
	}
	if len(ov.Presets) == 0 {
		t.Fatalf("expected builtin presets")
	}

	// 2. POST /api/v1/providers creates a provider and redacts API key.
	body := `{
		"id": "demo-anth",
		"name": "Demo Anthropic",
		"protocol": "anthropic-messages",
		"base_url": "https://api.example.com",
		"auth": { "type": "bearer", "api_key": "sk-super-secret-value" },
		"trust_tier": "general",
		"enabled": true,
		"models": [{ "id": "demo-model-1" }]
	}`
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/providers", bytes.NewBufferString(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/providers = %d: %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("sk-super-secret-value")) {
		t.Fatalf("HTTP response leaked raw API key")
	}

	// 3. POST /api/v1/providers/sync/preview returns plans for all 6 targets.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/providers/sync/preview", bytes.NewBufferString(`{}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/providers/sync/preview = %d: %s", rec.Code, rec.Body.String())
	}
	var planResp struct {
		Plans []core.ProviderSyncPlan `json:"plans"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &planResp); err != nil {
		t.Fatal(err)
	}
	if len(planResp.Plans) != 6 {
		t.Fatalf("expected 6 sync plans, got %d", len(planResp.Plans))
	}

	// 4. POST /api/v1/providers/sync syncs compatible targets cleanly.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/providers/sync", bytes.NewBufferString(`{}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/providers/sync = %d: %s", rec.Code, rec.Body.String())
	}

	// 5. DELETE /api/v1/providers/demo-anth deletes cleanly.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/providers/demo-anth", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/v1/providers/demo-anth = %d: %s", rec.Code, rec.Body.String())
	}
}
