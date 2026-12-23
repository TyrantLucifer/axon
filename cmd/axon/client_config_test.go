package main

import (
	"path/filepath"
	"testing"
)

func TestClientConfigPrecedenceAndNormalization(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "client.json")
	t.Setenv("AXON_CLIENT_CONFIG", cfgPath)
	t.Setenv("AXON_ADDR", "")
	globalAddrFlag = ""
	t.Cleanup(func() { globalAddrFlag = "" })

	// 1. Default
	addr, src := resolveBaseAddr()
	if addr != defaultServerAddr || src != "default" {
		t.Fatalf("expected default addr, got %q (%s)", addr, src)
	}

	// 2. Saved config file
	if err := saveClientConfig(clientConfig{Addr: normalizeServerAddr("192.0.2.10:7788/"), Host: "mac-work"}); err != nil {
		t.Fatal(err)
	}
	addr, src = resolveBaseAddr()
	if addr != "http://192.0.2.10:7788" || src != cfgPath {
		t.Fatalf("expected file addr http://192.0.2.10:7788, got %q (%s)", addr, src)
	}

	// 3. Env overrides file
	t.Setenv("AXON_ADDR", "https://axon.internal/")
	addr, src = resolveBaseAddr()
	if addr != "https://axon.internal" || src != "env (AXON_ADDR)" {
		t.Fatalf("expected env override, got %q (%s)", addr, src)
	}

	// 4. Global flag overrides env
	rest := extractGlobalFlags([]string{"--addr", "127.0.0.1:9999", "status"})
	if len(rest) != 1 || rest[0] != "status" {
		t.Fatalf("unexpected remaining args: %+v", rest)
	}
	addr, src = resolveBaseAddr()
	if addr != "http://127.0.0.1:9999" || src != "flag (--addr)" {
		t.Fatalf("expected flag override, got %q (%s)", addr, src)
	}
}
