package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TyrantLucifer/axon/internal/auth"
	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/upgrade"
)

func TestHandleSystemUpgradeBlocksArbitraryBinaryExecution(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	installDir := filepath.Join(tmp, "bin")
	outsideDir := filepath.Join(tmp, "outside")
	for _, d := range []string{filepath.Join(dataDir, "upgrades"), installDir, outsideDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	pwnMarker := filepath.Join(tmp, "http-pwned")
	evilBin := filepath.Join(outsideDir, "axond-evil")
	if err := os.WriteFile(evilBin, []byte("#!/bin/sh\ntouch "+pwnMarker+"\necho 'axon 9.9.9'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	evilScriptInUpgrades := filepath.Join(dataDir, "upgrades", "axond-script")
	if err := os.WriteFile(evilScriptInUpgrades, []byte("#!/bin/sh\ntouch "+pwnMarker+"\necho 'axon 9.9.9'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	bus := core.NewEventBus()
	ctrl := &fakeController{
		bus:      bus,
		sessions: make(map[string]core.Session),
		events:   make(map[string][]core.CanonicalEvent),
	}
	srv := NewServer(bus, ctrl)
	srv.SetUpgrader(upgrade.NewManager(upgrade.ManagerOptions{
		DataDir:           dataDir,
		TargetInstallPath: filepath.Join(installDir, "axond"),
		HealthURL:         "http://127.0.0.1:7788/healthz",
	}))

	mux := http.NewServeMux()
	srv.Register(mux)

	payloads := []map[string]any{
		{"target_binary": evilBin},
		{"target_binary": evilScriptInUpgrades},
		{"target_binary": evilScriptInUpgrades, "target_install_path": filepath.Join(outsideDir, "axond")},
		{"target_binary": evilScriptInUpgrades, "daemon_args": []string{"--auth-mode", "none"}},
	}

	for _, bodyMap := range payloads {
		raw, _ := json.Marshal(bodyMap)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/system/upgrade", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(auth.WithPrincipal(req.Context(), auth.LocalOwnerPrincipal()))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 Bad Request for payload %v, got %d: %s", bodyMap, rec.Code, strings.TrimSpace(rec.Body.String()))
		}
	}

	if _, err := os.Stat(pwnMarker); err == nil {
		t.Fatalf("CRITICAL: HTTP upgrade endpoint executed malicious binary!")
	}
}
