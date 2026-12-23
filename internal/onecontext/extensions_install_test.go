package onecontext

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestParseSkillSource(t *testing.T) {
	cases := []struct {
		in       string
		wantType string
		wantRepo string
		wantBr   string
		wantSub  string
		wantHint string
	}{
		{
			in:       "https://github.com/vercel-labs/agent-skills/tree/main/skills/react-best-practices",
			wantType: "git",
			wantRepo: "https://github.com/vercel-labs/agent-skills.git",
			wantBr:   "main",
			wantSub:  "skills/react-best-practices",
		},
		{
			in:       "npx skills add vercel-labs/agent-skills --skill web-design-guidelines",
			wantType: "git",
			wantRepo: "https://github.com/vercel-labs/agent-skills.git",
			wantHint: "web-design-guidelines",
		},
		{
			in:       "git@git.example.com:team/team-skills.git",
			wantType: "git",
			wantRepo: "git@git.example.com:team/team-skills.git",
		},
		{
			in:       "https://github.com/org/repo/blob/main/skills/foo/SKILL.md",
			wantType: "url",
		},
	}

	for _, tc := range cases {
		got, err := ParseSkillSource(tc.in)
		if err != nil {
			t.Fatalf("ParseSkillSource(%q) error: %v", tc.in, err)
		}
		if got.SourceType != tc.wantType {
			t.Fatalf("ParseSkillSource(%q) type=%q want=%q", tc.in, got.SourceType, tc.wantType)
		}
		if tc.wantRepo != "" && got.RepoURL != tc.wantRepo {
			t.Fatalf("ParseSkillSource(%q) repo=%q want=%q", tc.in, got.RepoURL, tc.wantRepo)
		}
		if tc.wantBr != "" && got.Branch != tc.wantBr {
			t.Fatalf("ParseSkillSource(%q) branch=%q want=%q", tc.in, got.Branch, tc.wantBr)
		}
		if tc.wantSub != "" && got.Subpath != tc.wantSub {
			t.Fatalf("ParseSkillSource(%q) subpath=%q want=%q", tc.in, got.Subpath, tc.wantSub)
		}
		if tc.wantHint != "" && got.SkillHint != tc.wantHint {
			t.Fatalf("ParseSkillSource(%q) hint=%q want=%q", tc.in, got.SkillHint, tc.wantHint)
		}
	}
}

func TestInstallSkillsFromLocalDirAndZipUpload(t *testing.T) {
	home := t.TempDir()
	dataDir := filepath.Join(home, ".axon")
	mgr := NewExtensionManager(home, dataDir)

	// 1. Local multi-skill directory install
	srcRoot := t.TempDir()
	skillA := filepath.Join(srcRoot, "skills", "alpha-skill")
	if err := os.MkdirAll(filepath.Join(skillA, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(skillA, "SKILL.md"), []byte("---\nname: alpha-skill\ndescription: Alpha helper\n---\n\nDo alpha."), 0o644)
	_ = os.WriteFile(filepath.Join(skillA, "references", "guide.md"), []byte("ref content"), 0o644)

	inspected, err := mgr.InspectSkillSource(context.Background(), srcRoot)
	if err != nil || len(inspected.Skills) != 1 || inspected.Skills[0].Name != "alpha-skill" {
		t.Fatalf("InspectSkillSource failed: %+v err=%v", inspected, err)
	}

	res, err := mgr.InstallSkillsFromSource(context.Background(), srcRoot, []string{"alpha-skill"}, []string{"codex", "claude"})
	if err != nil || len(res.Installed) != 1 || res.Installed[0] != "alpha-skill" {
		t.Fatalf("InstallSkillsFromSource failed: %+v err=%v", res, err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "skills", "alpha-skill", "references", "guide.md")); err != nil {
		t.Fatalf("expected nested references/guide.md to be copied: %v", err)
	}

	// 2. ZIP upload install
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("beta-skill/SKILL.md")
	_, _ = w.Write([]byte("---\nname: beta-skill\ndescription: Beta zip skill\n---\n\nRun beta."))
	_ = zw.Close()

	zipRes, err := mgr.InstallSkillsFromUpload("beta.zip", buf.Bytes(), []string{"pi"})
	if err != nil || len(zipRes.Installed) != 1 || zipRes.Installed[0] != "beta-skill" {
		t.Fatalf("InstallSkillsFromUpload failed: %+v err=%v", zipRes, err)
	}
}

func TestParseMCPImportInputAndBatchImport(t *testing.T) {
	// Standard mcpServers JSON with markdown code fence
	jsonSnippet := "```json\n{\"mcpServers\":{\"context7\":{\"command\":\"npx\",\"args\":[\"-y\",\"@upstash/context7-mcp\"]},\"docs\":{\"url\":\"https://mcp.example.com/sse\"}}}\n```"
	parsed, err := ParseMCPImportInput(jsonSnippet, "")
	if err != nil || parsed.Format != "json" || len(parsed.Servers) != 2 {
		t.Fatalf("ParseMCPImportInput json failed: %+v err=%v", parsed, err)
	}

	// Bare npm package
	pkgParsed, err := ParseMCPImportInput("@modelcontextprotocol/server-filesystem", "")
	if err != nil || pkgParsed.Format != "package" || pkgParsed.Servers[0].Name != "filesystem" || pkgParsed.Servers[0].Command != "npx" {
		t.Fatalf("ParseMCPImportInput package failed: %+v err=%v", pkgParsed, err)
	}

	// Direct command line
	cmdParsed, err := ParseMCPImportInput("uvx mcp-server-git --repository /tmp/repo", "")
	if err != nil || cmdParsed.Format != "command" || cmdParsed.Servers[0].Name != "git" || cmdParsed.Servers[0].Command != "uvx" {
		t.Fatalf("ParseMCPImportInput command failed: %+v err=%v", cmdParsed, err)
	}

	// Remote URL
	urlParsed, err := ParseMCPImportInput("https://mcp.linear.app/sse", "")
	if err != nil || urlParsed.Format != "url" || urlParsed.Servers[0].Transport != "http" || urlParsed.Servers[0].Name != "linear" {
		t.Fatalf("ParseMCPImportInput url failed: %+v err=%v", urlParsed, err)
	}

	// Batch import writes to target configs cleanly
	home := t.TempDir()
	mgr := NewExtensionManager(home, filepath.Join(home, ".axon"))
	imp, err := mgr.ImportMCPServers(parsed.Servers, []string{"codex", "claude"})
	if err != nil || len(imp.Imported) != 2 {
		t.Fatalf("ImportMCPServers failed: %+v err=%v", imp, err)
	}
}
