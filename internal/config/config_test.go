package config

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultConfigValid(t *testing.T) {
	cfg := Default()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default config should be valid: %v", err)
	}
}

func TestExampleConfigValid(t *testing.T) {
	path := filepath.Join("..", "..", "configs", "config.example.json")
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatalf("example config failed to load: %v", err)
	}
	if cfg.Daemon.DefaultZone != "default" {
		t.Fatalf("expected default zone, got %q", cfg.Daemon.DefaultZone)
	}
}

func TestFeishuAntiBanGuards(t *testing.T) {
	cfg := Default()
	cfg.Feishu.UserIngestor.Enabled = true
	cfg.Feishu.UserIngestor.Watchlist.MaxTotalChats = 50
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "max_total_chats") {
		t.Fatalf("expected max_total_chats error, got: %v", err)
	}

	cfg = Default()
	cfg.Feishu.UserIngestor.Enabled = true
	cfg.Feishu.UserIngestor.Watchlist.PollIntervalSec = 10
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "poll_interval_sec") {
		t.Fatalf("expected poll_interval_sec error, got: %v", err)
	}
}

func TestBackgroundWorkerRejectsSubscriptionOnly(t *testing.T) {
	cfg := Default()
	cfg.Workers.Entries["codex"] = WorkerEntryConfig{
		Type:            "acp",
		Command:         "codex-acp",
		AllowBackground: false,
	}
	cfg.Workers.DefaultBackground = "codex"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "allow_background=false") {
		t.Fatalf("expected background restriction error, got: %v", err)
	}
}

func TestFeishuNotificationDefaultsAndOverrides(t *testing.T) {
	var cfg Config
	if err := json.Unmarshal([]byte(`{"feishu":{"bot":{"enabled":true}}}`), &cfg); err != nil {
		t.Fatalf("unmarshal legacy config: %v", err)
	}
	n := cfg.Feishu.Notifications
	if !n.EffectiveMentionOnComplete() || !n.EffectiveDMReceiptOnComplete() || n.EffectiveMinDurationSec() != 15 || n.EffectivePublicGroupMention() {
		t.Fatalf("unexpected default notification settings: mention=%v dm=%v minSec=%d pub=%v",
			n.EffectiveMentionOnComplete(), n.EffectiveDMReceiptOnComplete(), n.EffectiveMinDurationSec(), n.EffectivePublicGroupMention())
	}

	raw := `{"feishu":{"notifications":{"mention_on_complete":false,"dm_receipt_on_complete":false,"min_duration_sec":0,"public_group_mention":true}}}`
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("unmarshal override config: %v", err)
	}
	n = cfg.Feishu.Notifications
	if n.EffectiveMentionOnComplete() || n.EffectiveDMReceiptOnComplete() || n.EffectiveMinDurationSec() != 0 || !n.EffectivePublicGroupMention() {
		t.Fatalf("unexpected overridden notification settings: mention=%v dm=%v minSec=%d pub=%v",
			n.EffectiveMentionOnComplete(), n.EffectiveDMReceiptOnComplete(), n.EffectiveMinDurationSec(), n.EffectivePublicGroupMention())
	}
}

func TestDaemonPublicURLValidationAndPrecedence(t *testing.T) {
	validCases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"http://host.example.org/", "http://host.example.org"},
		{"HTTPS://Axon.Example.ORG:8443/sub/", "https://Axon.Example.ORG:8443/sub"},
	}
	for _, tc := range validCases {
		got, err := NormalizePublicURL(tc.in)
		if err != nil {
			t.Fatalf("NormalizePublicURL(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("NormalizePublicURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalidCases := []string{
		"host.example.org",
		"javascript:alert(1)",
		"http://",
		"https://user:pass@host.example.org",
		"https://host.example.org?foo=bar",
		"https://host.example.org#frag",
	}
	for _, bad := range invalidCases {
		if _, err := NormalizePublicURL(bad); err == nil {
			t.Fatalf("NormalizePublicURL(%q) expected error, got nil", bad)
		}
		cfg := Default()
		cfg.Daemon.PublicURL = bad
		if err := cfg.Validate(); err == nil {
			t.Fatalf("Config.Validate() with daemon.public_url=%q expected error, got nil", bad)
		}
	}

	t.Setenv("AXON_PUBLIC_URL", "https://env.example.org/")
	d := DaemonConfig{PublicURL: "http://cfg.example.org/"}
	if got := d.EffectivePublicURL("http://fallback:7788"); got != "http://cfg.example.org" {
		t.Fatalf("expected daemon.public_url to win over env/fallback, got %q", got)
	}
	d.PublicURL = ""
	if got := d.EffectivePublicURL("http://fallback:7788"); got != "https://env.example.org" {
		t.Fatalf("expected AXON_PUBLIC_URL env to win over fallback, got %q", got)
	}
	t.Setenv("AXON_PUBLIC_URL", "")
	if got := d.EffectivePublicURL("http://fallback:7788/"); got != "http://fallback:7788" {
		t.Fatalf("expected fallback URL when config & env empty, got %q", got)
	}
}

func TestDaemonBasePathValidationAndPrecedence(t *testing.T) {
	validCases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"/", ""},
		{"axon", "/axon"},
		{"/axon/", "/axon"},
		{"/tools/axon_v2/", "/tools/axon_v2"},
	}
	for _, tc := range validCases {
		got, err := NormalizeBasePath(tc.in)
		if err != nil {
			t.Fatalf("NormalizeBasePath(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("NormalizeBasePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalidCases := []string{
		"/api",
		"/api/v1",
		"/ws",
		"/mcp",
		"/assets",
		"/healthz",
		"/axon/../etc",
		"/axon?x=1",
		"/axon#frag",
		"/axon bad",
		`/axon\bad`,
		"/axon/<script>",
	}
	for _, bad := range invalidCases {
		if _, err := NormalizeBasePath(bad); err == nil {
			t.Fatalf("NormalizeBasePath(%q) expected error, got nil", bad)
		}
		cfg := Default()
		cfg.Daemon.BasePath = bad
		if err := cfg.Validate(); err == nil {
			t.Fatalf("Config.Validate() with daemon.base_path=%q expected error, got nil", bad)
		}
	}

	if got := BasePathFromURL("https://axon.example.org/axon/"); got != "/axon" {
		t.Fatalf("BasePathFromURL subpath = %q, want /axon", got)
	}
	if got := BasePathFromURL("https://axon.example.org:8443"); got != "" {
		t.Fatalf("BasePathFromURL root = %q, want empty", got)
	}

	t.Setenv("AXON_BASE_PATH", "/env-axon")
	t.Setenv("AXON_PUBLIC_URL", "https://host.example.org/url-axon")
	d := DaemonConfig{BasePath: "/cfg-axon", PublicURL: "https://host.example.org/pub-axon"}
	if got := d.EffectiveBasePath(); got != "/cfg-axon" {
		t.Fatalf("expected daemon.base_path to win, got %q", got)
	}
	d.BasePath = ""
	if got := d.EffectiveBasePath(); got != "/env-axon" {
		t.Fatalf("expected AXON_BASE_PATH to win over public_url, got %q", got)
	}
	t.Setenv("AXON_BASE_PATH", "")
	if got := d.EffectiveBasePath(); got != "/pub-axon" {
		t.Fatalf("expected daemon.public_url path to win over env public_url, got %q", got)
	}
	d.PublicURL = ""
	if got := d.EffectiveBasePath(); got != "/url-axon" {
		t.Fatalf("expected AXON_PUBLIC_URL path fallback, got %q", got)
	}

	// Origin-only public_url combined with explicit base_path must append base_path.
	d2 := DaemonConfig{PublicURL: "https://axon.example.org", BasePath: "/axon"}
	if got := d2.EffectivePublicURL("http://fallback:7788"); got != "https://axon.example.org/axon" {
		t.Fatalf("expected base_path appended to origin-only public_url, got %q", got)
	}
	// PublicURL that already includes a subpath must not be double-appended.
	d3 := DaemonConfig{PublicURL: "https://axon.example.org/axon", BasePath: "/axon"}
	if got := d3.EffectivePublicURL("http://fallback:7788"); got != "https://axon.example.org/axon" {
		t.Fatalf("expected existing subpath preserved without duplication, got %q", got)
	}
}
