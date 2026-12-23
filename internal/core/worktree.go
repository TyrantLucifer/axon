package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const maxDiffBytes = 64 * 1024

type RepoDiff struct {
	Name      string `json:"name,omitempty"`
	Role      string `json:"role,omitempty"`
	Path      string `json:"path,omitempty"`
	Workdir   string `json:"workdir"`
	Branch    string `json:"branch,omitempty"`
	Status    string `json:"status"`
	Stat      string `json:"stat"`
	Diff      string `json:"diff"`
	Truncated bool   `json:"truncated,omitempty"`
	Primary   bool   `json:"primary,omitempty"`
	IsGit     bool   `json:"is_git"`
}

type DiffSnapshot struct {
	Workdir   string     `json:"workdir"`
	Branch    string     `json:"branch,omitempty"`
	Status    string     `json:"status"`
	Stat      string     `json:"stat"`
	Diff      string     `json:"diff"`
	Truncated bool       `json:"truncated,omitempty"`
	Repos     []RepoDiff `json:"repos,omitempty"`
}

// IsGitRepo checks whether dir is inside a git working tree.
func IsGitRepo(ctx context.Context, dir string) bool {
	if dir == "" {
		return false
	}
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--is-inside-work-tree")
	out, err := cmd.Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// CreateWorktreeInDir creates an isolated git worktree on branch "axon/<branchSuffix>" at targetDir.
func CreateWorktreeInDir(ctx context.Context, repoPath, targetDir, branchSuffix string) (worktreePath, branch string, err error) {
	if repoPath == "" {
		return "", "", nil
	}
	absRepo, err := filepath.Abs(repoPath)
	if err != nil {
		return "", "", fmt.Errorf("resolve repo path: %w", err)
	}
	if !IsGitRepo(ctx, absRepo) {
		return absRepo, "", nil
	}

	// Ensure repository has at least one commit; otherwise git worktree add cannot branch from HEAD.
	if err := exec.CommandContext(ctx, "git", "-C", absRepo, "rev-parse", "--verify", "HEAD").Run(); err != nil {
		return absRepo, "", nil
	}

	if err := os.MkdirAll(filepath.Dir(targetDir), 0o755); err != nil {
		return "", "", fmt.Errorf("create worktree parent dir: %w", err)
	}
	branch = "axon/" + branchSuffix
	worktreePath = targetDir

	cmd := exec.CommandContext(ctx, "git", "-C", absRepo, "worktree", "add", "-b", branch, worktreePath, "HEAD")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", "", fmt.Errorf("git worktree add: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return worktreePath, branch, nil
}

// CreateWorktree creates an isolated git worktree on branch "axon/<sessionID>" under baseDir.
// If repoPath is empty or not a git repository, it returns repoPath with empty branch and no error.
func CreateWorktree(ctx context.Context, repoPath, baseDir, sessionID string) (worktreePath, branch string, err error) {
	if repoPath == "" {
		return "", "", nil
	}
	return CreateWorktreeInDir(ctx, repoPath, filepath.Join(baseDir, sessionID), sessionID)
}

// CaptureDiffSnapshot returns git status, diff --stat, and bounded unified diff for workdir.
func CaptureDiffSnapshot(ctx context.Context, workdir string) (DiffSnapshot, error) {
	snap := DiffSnapshot{Workdir: workdir}
	if workdir == "" {
		return snap, nil
	}
	if !IsGitRepo(ctx, workdir) {
		return snap, nil
	}

	if out, err := exec.CommandContext(ctx, "git", "-C", workdir, "rev-parse", "--abbrev-ref", "HEAD").Output(); err == nil {
		snap.Branch = strings.TrimSpace(string(out))
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", workdir, "status", "--short").Output(); err == nil {
		snap.Status = strings.TrimSpace(string(out))
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", workdir, "diff", "--stat").Output(); err == nil {
		snap.Stat = strings.TrimSpace(string(out))
	}
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "diff").Output()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return snap, fmt.Errorf("git diff: %w", err)
		}
	}
	if len(out) > maxDiffBytes {
		snap.Diff = string(out[:maxDiffBytes])
		snap.Truncated = true
	} else {
		snap.Diff = string(out)
	}
	return snap, nil
}

// CaptureMultiDiffSnapshot captures git diffs across all mounted workspace directories.
// Top-level fields mirror the primary mount for backward compatibility while Repos holds every mount.
func CaptureMultiDiffSnapshot(ctx context.Context, mounts []WorkspaceMount) (DiffSnapshot, error) {
	if len(mounts) == 0 {
		return DiffSnapshot{}, nil
	}
	if len(mounts) == 1 {
		m := mounts[0]
		wd := m.EffectivePath()
		snap, err := CaptureDiffSnapshot(ctx, wd)
		if err != nil {
			return snap, err
		}
		snap.Repos = []RepoDiff{{
			Name:      m.Name,
			Role:      m.Role,
			Path:      m.Path,
			Workdir:   wd,
			Branch:    snap.Branch,
			Status:    snap.Status,
			Stat:      snap.Stat,
			Diff:      snap.Diff,
			Truncated: snap.Truncated,
			Primary:   true,
			IsGit:     IsGitRepo(ctx, wd),
		}}
		return snap, nil
	}

	repos := make([]RepoDiff, 0, len(mounts))
	var combinedStatus, combinedStat []string
	var primarySnap DiffSnapshot
	for i, m := range mounts {
		wd := m.EffectivePath()
		isGit := IsGitRepo(ctx, wd)
		var rs DiffSnapshot
		if isGit {
			rs, _ = CaptureDiffSnapshot(ctx, wd)
		} else {
			rs = DiffSnapshot{Workdir: wd}
		}
		label := m.Name
		if m.Role != "" {
			label = fmt.Sprintf("%s (%s)", m.Name, m.Role)
		}
		if rs.Status != "" {
			combinedStatus = append(combinedStatus, fmt.Sprintf("[%s]\n%s", label, rs.Status))
		}
		if rs.Stat != "" {
			combinedStat = append(combinedStat, fmt.Sprintf("[%s]\n%s", label, rs.Stat))
		}
		rd := RepoDiff{
			Name:      m.Name,
			Role:      m.Role,
			Path:      m.Path,
			Workdir:   wd,
			Branch:    rs.Branch,
			Status:    rs.Status,
			Stat:      rs.Stat,
			Diff:      rs.Diff,
			Truncated: rs.Truncated,
			Primary:   i == 0 || m.Primary,
			IsGit:     isGit,
		}
		repos = append(repos, rd)
		if i == 0 {
			primarySnap = rs
		}
	}

	out := DiffSnapshot{
		Workdir:   primarySnap.Workdir,
		Branch:    primarySnap.Branch,
		Status:    strings.Join(combinedStatus, "\n\n"),
		Stat:      strings.Join(combinedStat, "\n\n"),
		Diff:      primarySnap.Diff,
		Truncated: primarySnap.Truncated,
		Repos:     repos,
	}
	return out, nil
}
