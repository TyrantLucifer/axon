package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TyrantLucifer/axon/internal/core"
)

func TestParseFileRef(t *testing.T) {
	cases := []struct {
		in      string
		path    string
		line    int
		endLine int
	}{
		{"dataclean/main.py:276", "dataclean/main.py", 276, 276},
		{"pkg/foo.go:10-25", "pkg/foo.go", 10, 25},
		{"pkg/foo.go:42:8", "pkg/foo.go", 42, 42},
		{"file:///tmp/a/b.ts#L12-L19", "/tmp/a/b.ts", 12, 19},
		{"file:///tmp/a/b.ts#L7", "/tmp/a/b.ts", 7, 7},
		{"`utils/magnus_ops.py`", "utils/magnus_ops.py", 0, 0},
	}
	for _, tc := range cases {
		p, l, e := parseFileRef(tc.in)
		if p != tc.path || l != tc.line || e != tc.endLine {
			t.Fatalf("parseFileRef(%q) = (%q, %d, %d), want (%q, %d, %d)", tc.in, p, l, e, tc.path, tc.line, tc.endLine)
		}
	}
}

func TestBuildFilePreviewResolutionAndSecurity(t *testing.T) {
	root := t.TempDir()
	nestedDir := filepath.Join(root, "dataset_register", "utils")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(nestedDir, "magnus_ops.py")
	if err := os.WriteFile(filePath, []byte("def hello():\n    return 42\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Direct relative path
	resp, code, err := buildFilePreview(context.Background(), "dataset_register/utils/magnus_ops.py", 2, 2, []string{root}, root)
	if err != nil || code != 200 {
		t.Fatalf("direct lookup failed: code=%d err=%v", code, err)
	}
	if resp.Language != "python" || resp.TotalLines != 2 || resp.Line != 2 {
		t.Fatalf("unexpected resp: %+v", resp)
	}

	// 2. Suffix fallback lookup (agent omits top-level folder)
	resp2, code2, err2 := buildFilePreview(context.Background(), "utils/magnus_ops.py", 1, 2, []string{root}, root)
	if err2 != nil || code2 != 200 {
		t.Fatalf("suffix lookup failed: code=%d err=%v", code2, err2)
	}
	if resp2.RelativePath != "dataset_register/utils/magnus_ops.py" {
		t.Fatalf("unexpected relative path: %q", resp2.RelativePath)
	}

	// 3. Directory preview
	dirResp, code3, err3 := buildFilePreview(context.Background(), "dataset_register/utils", 0, 0, []string{root}, root)
	if err3 != nil || code3 != 200 || !dirResp.IsDir || len(dirResp.Entries) != 1 {
		t.Fatalf("dir preview failed: code=%d err=%v resp=%+v", code3, err3, dirResp)
	}

	// 4. Security check: outside root & homeDir must fail
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	_ = os.WriteFile(outsideFile, []byte("topsecret"), 0o644)
	_, code4, err4 := buildFilePreview(context.Background(), outsideFile, 0, 0, []string{root}, root)
	if err4 == nil || code4 != 403 {
		t.Fatalf("expected 403 for outside file, got code=%d err=%v", code4, err4)
	}
}

func TestHandleSessionMediaSVGSandboxHeaders(t *testing.T) {
	root := t.TempDir()
	svgPath := filepath.Join(root, "diagram.svg")
	if err := os.WriteFile(svgPath, []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), 0o644); err != nil {
		t.Fatal(err)
	}
	pngPath := filepath.Join(root, "chart.png")
	if err := os.WriteFile(pngPath, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, 0o644); err != nil {
		t.Fatal(err)
	}

	bus := core.NewEventBus()
	ctrl := &fakeController{
		bus: bus,
		sessions: map[string]core.Session{
			"sess_media": {
				ID:           "sess_media",
				WorktreePath: root,
				RepoPath:     root,
			},
		},
		events: map[string][]core.CanonicalEvent{},
	}
	srv := NewServer(bus, ctrl)

	// SVG must always be sandboxed and forced to attachment disposition to prevent XSS.
	svgReq := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/sess_media/media?path="+url.QueryEscape("diagram.svg"), nil)
	svgRec := httptest.NewRecorder()
	srv.handleSessionMedia(svgRec, svgReq, "sess_media")
	if svgRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for SVG media, got %d: %s", svgRec.Code, svgRec.Body.String())
	}
	if csp := svgRec.Header().Get("Content-Security-Policy"); csp != "sandbox" {
		t.Fatalf("expected Content-Security-Policy=sandbox for SVG, got %q", csp)
	}
	if disp := svgRec.Header().Get("Content-Disposition"); disp != `attachment; filename="diagram.svg"` {
		t.Fatalf("expected attachment Content-Disposition for SVG, got %q", disp)
	}
	if ct := svgRec.Header().Get("Content-Type"); !strings.HasPrefix(strings.ToLower(ct), "image/svg+xml") {
		t.Fatalf("expected image/svg+xml Content-Type, got %q", ct)
	}
	if nosniff := svgRec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options=nosniff, got %q", nosniff)
	}

	// Non-SVG raster image remains inline unless download=1 is requested.
	pngReq := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/sess_media/media?path="+url.QueryEscape("chart.png"), nil)
	pngRec := httptest.NewRecorder()
	srv.handleSessionMedia(pngRec, pngReq, "sess_media")
	if pngRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for PNG media, got %d: %s", pngRec.Code, pngRec.Body.String())
	}
	if disp := pngRec.Header().Get("Content-Disposition"); disp != "" {
		t.Fatalf("expected inline PNG without Content-Disposition, got %q", disp)
	}
}

func TestIsSensitivePreviewPathAxonRefinement(t *testing.T) {
	home := t.TempDir()
	axonDir := filepath.Join(home, ".axon")
	wtDir := filepath.Join(axonDir, "worktrees", "sess-1")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(axonDir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"auth":{"mode":"token"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkLeak := filepath.Join(wtDir, "leak.json")
	if err := os.Symlink(cfgPath, symlinkLeak); err != nil {
		t.Fatal(err)
	}

	allowed := []string{
		filepath.Join(home, ".axon", "worktrees", "sess-1", "main.go"),
		filepath.Join(home, ".axon", "worktrees", "sess-1", "config.json"),
		filepath.Join(home, ".axon", "sessions", "sess-1", "attachment.png"),
		filepath.Join(home, ".axon", "vault", "notes.md"),
		filepath.Join(home, ".axon", "skills", "demo", "SKILL.md"),
		filepath.Join(home, ".axon", "agents", "chief.md"),
		filepath.Join(home, ".axon", "router", "manual.md"),
	}
	for _, p := range allowed {
		if IsSensitivePreviewPath(p, home) {
			t.Errorf("expected legitimate Axon workspace path %q to be allowed", p)
		}
	}

	blocked := []string{
		filepath.Join(home, ".axon", "config.json"),
		filepath.Join(home, ".axon", "axon.db"),
		filepath.Join(home, ".axon", "axon.db-wal"),
		filepath.Join(home, ".axon", "axon.db-shm"),
		filepath.Join(home, ".axon", "feishu_user_token.json"),
		filepath.Join(home, ".axon", "feishu_bindings.json"),
		filepath.Join(home, ".axon", "node_state.json"),
		filepath.Join(home, ".axon", "node_daemon.pid"),
		filepath.Join(home, ".axon", "client.json"),
		filepath.Join(home, ".axon", "worktrees", "sess-1", "server.key"),
		filepath.Join(home, ".axon", "worktrees", "sess-1", "cert.pem"),
		filepath.Join(home, ".axon", "worktrees", "sess-1", "keystore.p12"),
		filepath.Join(home, ".axon", "worktrees", "sess-1", ".env"),
		filepath.Join(home, ".axon", "worktrees", "sess-1", ".env.local"),
		filepath.Join(home, ".axon", "worktrees", "sess-1", "id_rsa"),
		filepath.Join(home, ".axon", "worktrees", "sess-1", "id_rsa.pub"),
		filepath.Join(home, ".axon", "worktrees", "sess-1", "id_ed25519_work"),
		filepath.Join(home, ".ssh", "config"),
		filepath.Join(home, ".aws", "credentials"),
		filepath.Join(home, ".gnupg", "secring.gpg"),
		filepath.Join(home, ".kube", "config"),
		filepath.Join(home, ".codex", "auth.json"),
		symlinkLeak,
	}
	for _, p := range blocked {
		if !IsSensitivePreviewPath(p, home) {
			t.Errorf("expected sensitive path %q to be blocked", p)
		}
	}
}
