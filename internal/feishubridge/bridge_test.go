package feishubridge

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/TyrantLucifer/axon/internal/config"
	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
	"github.com/TyrantLucifer/axon/internal/surface/httpapi"
)

func TestBridgePublicURLUpdatePersistenceAndFallback(t *testing.T) {
	t.Setenv("AXON_PUBLIC_URL", "")
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.json")
	cfg := config.Default()
	if err := config.SaveFile(cfgPath, cfg); err != nil {
		t.Fatalf("save initial config: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := lark.NewClient(lark.Credentials{DataDir: tmpDir}, 2, 5)
	b := NewBridge(ctx, core.NewEventBus(), nil, client, nil, &cfg, cfgPath, tmpDir)
	b.SetFallbackPublicBaseURL("http://host-fallback:7788/")

	if got := b.EffectivePublicBaseURL(); got != "http://host-fallback:7788" {
		t.Fatalf("expected initial fallback URL, got %q", got)
	}

	// 1. Set custom public_url with trailing slash -> normalized, persisted, and active immediately.
	customURL := "http://my-devbox.example.org/"
	st, err := b.UpdateConfig(ctx, httpapi.FeishuConfigUpdate{PublicURL: &customURL})
	if err != nil {
		t.Fatalf("UpdateConfig custom public_url: %v", err)
	}
	if st.PublicURL != "http://my-devbox.example.org" || st.EffectivePublicURL != "http://my-devbox.example.org" {
		t.Fatalf("unexpected status after setting public_url: public=%q effective=%q", st.PublicURL, st.EffectivePublicURL)
	}
	if got := b.EffectivePublicBaseURL(); got != "http://my-devbox.example.org" {
		t.Fatalf("expected EffectivePublicBaseURL updated, got %q", got)
	}
	reloaded, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if reloaded.Daemon.PublicURL != "http://my-devbox.example.org" {
		t.Fatalf("expected persisted daemon.public_url, got %q", reloaded.Daemon.PublicURL)
	}

	// 2. Updating another field with PublicURL == nil must preserve daemon.public_url.
	st, err = b.UpdateConfig(ctx, httpapi.FeishuConfigUpdate{PublicGroupTraceMode: "phase_only"})
	if err != nil {
		t.Fatalf("UpdateConfig trace mode: %v", err)
	}
	if st.PublicURL != "http://my-devbox.example.org" || st.EffectivePublicURL != "http://my-devbox.example.org" {
		t.Fatalf("expected public_url preserved when omitted, got public=%q effective=%q", st.PublicURL, st.EffectivePublicURL)
	}

	// 3. Invalid public_url must fail without mutating active config.
	badURL := "not-a-valid-url"
	if _, err := b.UpdateConfig(ctx, httpapi.FeishuConfigUpdate{PublicURL: &badURL}); err == nil {
		t.Fatalf("expected error for invalid public_url")
	}
	if got := b.EffectivePublicBaseURL(); got != "http://my-devbox.example.org" {
		t.Fatalf("expected effective URL unchanged after invalid update, got %q", got)
	}

	// 4. Clearing public_url ("") restores fallback URL cleanly.
	empty := ""
	st, err = b.UpdateConfig(ctx, httpapi.FeishuConfigUpdate{PublicURL: &empty})
	if err != nil {
		t.Fatalf("UpdateConfig clear public_url: %v", err)
	}
	if st.PublicURL != "" || st.EffectivePublicURL != "http://host-fallback:7788" {
		t.Fatalf("expected fallback restored on clear, got public=%q effective=%q", st.PublicURL, st.EffectivePublicURL)
	}

	// 5. CLI --public-url override survives unrelated config updates and is superseded only by explicit public_url edits.
	b.SetCLIPublicBaseURL("https://cli-override.example.org/")
	if got := b.EffectivePublicBaseURL(); got != "https://cli-override.example.org" {
		t.Fatalf("expected CLI override active, got %q", got)
	}
	st, err = b.UpdateConfig(ctx, httpapi.FeishuConfigUpdate{PublicGroupTraceMode: "conclusion_only"})
	if err != nil {
		t.Fatalf("UpdateConfig unrelated field with CLI override: %v", err)
	}
	if st.EffectivePublicURL != "https://cli-override.example.org" {
		t.Fatalf("expected CLI override preserved across unrelated update, got %q", st.EffectivePublicURL)
	}
	explicitURL := "http://runtime-edit.example.org"
	st, err = b.UpdateConfig(ctx, httpapi.FeishuConfigUpdate{PublicURL: &explicitURL})
	if err != nil {
		t.Fatalf("UpdateConfig explicit public_url over CLI override: %v", err)
	}
	if st.EffectivePublicURL != "http://runtime-edit.example.org" {
		t.Fatalf("expected explicit runtime public_url edit to supersede CLI override, got %q", st.EffectivePublicURL)
	}
}

func TestIsPrivateSuperShorthand(t *testing.T) {
	for _, in := range []string{"/a?", "/a? todo 查下这个", "/a？ summary 看看", "／a? 私下排查", "/a?：看下上下文"} {
		if !isPrivateSuperShorthand(in) {
			t.Fatalf("expected isPrivateSuperShorthand(%q)=true", in)
		}
	}
	for _, in := range []string{"/a 正常问题", "/a! 直发", "/a?foo", "/axon? foo", "hello"} {
		if isPrivateSuperShorthand(in) {
			t.Fatalf("expected isPrivateSuperShorthand(%q)=false", in)
		}
	}
}
