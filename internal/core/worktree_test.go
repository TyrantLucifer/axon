package core

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreateWorktreeAndCaptureDiff(t *testing.T) {
	ctx := context.Background()
	repoDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}

	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repoDir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	runGit("init", "-b", "main")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(repoDir, "hello.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatalf("write seed file: %v", err)
	}
	runGit("add", "hello.txt")
	runGit("commit", "-m", "init")

	wtBase := filepath.Join(t.TempDir(), "worktrees")
	wtPath, branch, err := CreateWorktree(ctx, repoDir, wtBase, "sess_wt1")
	if err != nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}
	if branch != "axon/sess_wt1" {
		t.Fatalf("expected branch axon/sess_wt1, got %q", branch)
	}

	if err := os.WriteFile(filepath.Join(wtPath, "hello.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatalf("modify worktree file: %v", err)
	}

	snap, err := CaptureDiffSnapshot(ctx, wtPath)
	if err != nil {
		t.Fatalf("CaptureDiffSnapshot failed: %v", err)
	}
	if !strings.Contains(snap.Status, "hello.txt") || !strings.Contains(snap.Diff, "+v2") {
		t.Fatalf("unexpected diff snapshot: %+v", snap)
	}
}
