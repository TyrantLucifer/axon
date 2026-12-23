package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/worker"
	"github.com/TyrantLucifer/axon/internal/worker/cli"
	"github.com/TyrantLucifer/axon/internal/worker/mock"
)

func initTestGitRepo(t *testing.T, dir, fileName, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte(content), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	runGit := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Axon Test",
			"GIT_AUTHOR_EMAIL=axon@test.local",
			"GIT_COMMITTER_NAME=Axon Test",
			"GIT_COMMITTER_EMAIL=axon@test.local",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}
	runGit("init")
	runGit("add", ".")
	runGit("commit", "-m", "initial")
}

func TestMultiMountProjectSessionContextDiffAndMatching(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	backendDir := filepath.Join(tmp, "backend-api")
	frontendDir := filepath.Join(tmp, "frontend-web")

	initTestGitRepo(t, backendDir, "AGENTS.md", "# Backend Rules\nUse Go 1.23.\n")
	initTestGitRepo(t, frontendDir, "README.md", "# Frontend App\nUse React + Vite.\n")

	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir:     tmp,
		DefaultZone: "default",
		Store:       st,
		Bus:         core.NewEventBus(),
		Router:      core.NewRouter("mock", "mock"),
	})
	defer mgr.Close()
	mgr.RegisterWorker(mock.New())

	proj, err := mgr.CreateProject(ctx, core.Project{
		Name: "Fullstack App",
		Mounts: []core.WorkspaceMount{
			{Name: "backend-api", Role: "后端", Path: backendDir, Primary: true},
			{Name: "frontend-web", Role: "前端", Path: frontendDir},
		},
		DefaultWorker: "mock",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if len(proj.Mounts) != 2 {
		t.Fatalf("expected 2 mounts, got %d", len(proj.Mounts))
	}
	if proj.RepoPath != backendDir {
		t.Fatalf("expected legacy RepoPath synced to primary %q, got %q", backendDir, proj.RepoPath)
	}
	if proj.EffectiveWorktreeMode() != "direct" {
		t.Fatalf("expected multi-mount default worktree mode 'direct', got %q", proj.EffectiveWorktreeMode())
	}

	// ImportProjectContext should merge docs across both mounted repos.
	draft, err := mgr.ImportProjectContext(ctx, proj.ID)
	if err != nil {
		t.Fatalf("ImportProjectContext: %v", err)
	}
	if len(draft.Sources) != 2 || !strings.Contains(draft.Content, "Backend Rules") || !strings.Contains(draft.Content, "Frontend App") {
		t.Fatalf("expected merged multi-repo draft, got sources=%v content=%q", draft.Sources, draft.Content)
	}

	// matchProjectByWorkdir should match BOTH backend and frontend paths (including subdirs).
	projects := []core.Project{proj}
	if got := matchProjectByWorkdir(projects, filepath.Join(backendDir, "cmd")); got == nil || got.ID != proj.ID {
		t.Fatalf("expected backend subdir to match project")
	}
	if got := matchProjectByWorkdir(projects, filepath.Join(frontendDir, "src")); got == nil || got.ID != proj.ID {
		t.Fatalf("expected frontend subdir to match project")
	}

	// Creating a session in a multi-mount auto project should default to direct mode with both mounts.
	sess, err := mgr.CreateSessionInProject(ctx, proj.ID, "联调任务", "", "mock")
	if err != nil {
		t.Fatalf("CreateSessionInProject: %v", err)
	}
	if len(sess.Mounts) != 2 {
		t.Fatalf("expected 2 session mounts, got %d", len(sess.Mounts))
	}
	if sess.WorktreePath != backendDir {
		t.Fatalf("expected direct mode primary workdir %q, got %q", backendDir, sess.WorktreePath)
	}
	extra := sess.ExtraWorkdirs()
	if len(extra) != 1 || extra[0] != frontendDir {
		t.Fatalf("expected ExtraWorkdirs=[%q], got %v", frontendDir, extra)
	}

	// Modify a file in frontendDir and verify GetDiff captures both repos with frontend change.
	if err := os.WriteFile(filepath.Join(frontendDir, "README.md"), []byte("# Frontend App\nUpdated UI.\n"), 0o644); err != nil {
		t.Fatalf("modify frontend file: %v", err)
	}
	diff, err := mgr.GetDiff(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetDiff: %v", err)
	}
	if len(diff.Repos) != 2 {
		t.Fatalf("expected 2 repos in DiffSnapshot, got %d", len(diff.Repos))
	}
	if diff.Repos[1].Name != "frontend-web" || !strings.Contains(diff.Repos[1].Diff, "Updated UI.") {
		t.Fatalf("expected frontend repo diff, got %+v", diff.Repos[1])
	}
}

func TestCLIDriversPassAddDirFlags(t *testing.T) {
	req := worker.StartWorkerReq{
		SessionID: "sess_1",
		Workdir:   "/repo/backend",
		ExtraDirs: []string{"/repo/frontend", "/repo/shared"},
	}

	codexSpec := (&cli.CodexDriver{Binary: "codex"}).BuildTurn(req, "", "hi")
	joinedCodex := strings.Join(codexSpec.Args, " ")
	if !strings.Contains(joinedCodex, "--add-dir /repo/frontend") || !strings.Contains(joinedCodex, "--add-dir /repo/shared") {
		t.Fatalf("codex missing --add-dir: %q", joinedCodex)
	}
	// Ensure codex resume does NOT emit unsupported --add-dir flag.
	codexResume := (&cli.CodexDriver{Binary: "codex"}).BuildTurn(req, "thread-123", "hi")
	if strings.Contains(strings.Join(codexResume.Args, " "), "--add-dir") {
		t.Fatalf("codex exec resume must not pass --add-dir: %v", codexResume.Args)
	}

	claudeSpec := (&cli.ClaudeDriver{Binary: "claude"}).BuildTurn(req, "", "hi")
	joinedClaude := strings.Join(claudeSpec.Args, " ")
	if !strings.Contains(joinedClaude, "--add-dir /repo/frontend") || !strings.Contains(joinedClaude, "--add-dir /repo/shared") {
		t.Fatalf("claude missing --add-dir: %q", joinedClaude)
	}
}
