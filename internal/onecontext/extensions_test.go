package onecontext

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtensionManagerSkillsLifecycle(t *testing.T) {
	home := t.TempDir()
	dataDir := filepath.Join(home, ".axon")
	mgr := NewExtensionManager(home, dataDir)

	// Pre-populate an external skill in ~/.agents/skills
	extDir := filepath.Join(home, ".agents", "skills", "lark-doc")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "SKILL.md"), []byte("---\nname: lark-doc\ndescription: \"飞书文档操作\"\n---\n# Doc\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create a new Axon-managed skill and mount to codex & pi
	det, err := mgr.SaveSkill("axon-review", "代码审查规范", "# Review Checklist\nCheck tests.", []string{"codex", "pi"})
	if err != nil {
		t.Fatalf("SaveSkill failed: %v", err)
	}
	if !det.Managed || !det.Targets["axon"] || !det.Targets["codex"] || !det.Targets["pi"] {
		t.Fatalf("unexpected saved skill detail: %+v", det)
	}
	if det.Description != "代码审查规范" {
		t.Fatalf("unexpected description: %q", det.Description)
	}

	// Toggle external skill onto codex
	ov, err := mgr.ToggleSkillTarget("lark-doc", "codex", true)
	if err != nil {
		t.Fatalf("ToggleSkillTarget enable failed: %v", err)
	}
	foundLark := false
	for _, s := range ov.Skills {
		if s.Name == "lark-doc" && s.Targets["codex"] && s.Targets["agents"] {
			foundLark = true
		}
	}
	if !foundLark {
		t.Fatalf("expected lark-doc mounted in codex and agents, got %+v", ov.Skills)
	}

	// Unmount symlink from codex
	ov, err = mgr.ToggleSkillTarget("lark-doc", "codex", false)
	if err != nil {
		t.Fatalf("ToggleSkillTarget disable failed: %v", err)
	}
	for _, s := range ov.Skills {
		if s.Name == "lark-doc" && s.Targets["codex"] {
			t.Fatalf("expected lark-doc removed from codex")
		}
	}

	// Delete managed skill cleans up symlinks
	ov, err = mgr.DeleteSkill("axon-review")
	if err != nil {
		t.Fatalf("DeleteSkill failed: %v", err)
	}
	for _, s := range ov.Skills {
		if s.Name == "axon-review" {
			t.Fatalf("expected axon-review deleted")
		}
	}
}

func TestExtensionManagerMCPSyncPreservesTOMLAndJSON(t *testing.T) {
	home := t.TempDir()
	dataDir := filepath.Join(home, ".axon")
	mgr := NewExtensionManager(home, dataDir)

	// Seed realistic ~/.codex/config.toml with hooks and projects
	codexCfg := filepath.Join(home, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(codexCfg), 0o755); err != nil {
		t.Fatal(err)
	}
	origToml := `model = "gpt-5.4"

[projects."/home/user/repo"]
trust_level = "trusted"

[mcp_servers.codebase-memory-mcp]
command = "/usr/local/bin/codebase-memory-mcp"

[[hooks.SessionStart]]
matcher = "startup"
`
	if err := os.WriteFile(codexCfg, []byte(origToml), 0o600); err != nil {
		t.Fatal(err)
	}

	// Seed realistic ~/.claude.json with unrelated keys
	claudeCfg := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(claudeCfg, []byte(`{"theme":"light","mcpServers":{"existing":{"command":"foo"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Upsert OneContext MCP into codex, claude, pi
	ov, err := mgr.InstallOneContextMCP([]string{"codex", "claude", "pi"})
	if err != nil {
		t.Fatalf("InstallOneContextMCP failed: %v", err)
	}
	foundOneCtx := false
	for _, s := range ov.Servers {
		if s.Name == "axon-onecontext" && s.Targets["codex"] && s.Targets["claude"] && s.Targets["pi"] {
			foundOneCtx = true
		}
	}
	if !foundOneCtx {
		t.Fatalf("expected axon-onecontext in all 3 targets, got %+v", ov.Servers)
	}

	// Verify TOML preserved unrelated sections
	afterToml, _ := os.ReadFile(codexCfg)
	if !strings.Contains(string(afterToml), `[[hooks.SessionStart]]`) || !strings.Contains(string(afterToml), `[mcp_servers.codebase-memory-mcp]`) {
		t.Fatalf("expected Codex TOML hooks and existing MCP preserved, got:\n%s", string(afterToml))
	}

	// Verify Claude JSON preserved unrelated keys
	afterClaude, _ := os.ReadFile(claudeCfg)
	if !strings.Contains(string(afterClaude), `"theme": "light"`) || !strings.Contains(string(afterClaude), `"existing"`) {
		t.Fatalf("expected Claude JSON unrelated keys preserved, got:\n%s", string(afterClaude))
	}

	// Delete removes cleanly from all 3 targets
	ov, err = mgr.DeleteMCPServer("axon-onecontext")
	if err != nil {
		t.Fatalf("DeleteMCPServer failed: %v", err)
	}
	for _, s := range ov.Servers {
		if s.Name == "axon-onecontext" {
			t.Fatalf("expected axon-onecontext removed")
		}
	}
}
