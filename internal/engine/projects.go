package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/onecontext"
	"github.com/TyrantLucifer/axon/internal/surface"
)

func (m *Manager) ListProjects(ctx context.Context) ([]core.Project, error) {
	return m.store.ListProjects(ctx)
}

func (m *Manager) GetProject(ctx context.Context, projectID string) (core.Project, error) {
	return m.store.GetProject(ctx, projectID)
}

func (m *Manager) CreateProject(ctx context.Context, proj core.Project) (core.Project, error) {
	proj.Name = strings.TrimSpace(proj.Name)
	if proj.Name == "" {
		return core.Project{}, fmt.Errorf("project name must not be empty")
	}
	if proj.ID == "" {
		proj.ID = newProjectID()
	}
	proj.Description = strings.TrimSpace(proj.Description)
	proj.NodeID = strings.TrimSpace(proj.NodeID)
	normalizeProjectWorkspace(&proj)
	proj.DefaultWorker = strings.TrimSpace(proj.DefaultWorker)
	proj.Instructions = strings.TrimSpace(proj.Instructions)
	if proj.Zone == "" {
		proj.Zone = m.defaultZone
	}
	now := time.Now().UTC()
	proj.CreatedAt = now
	proj.UpdatedAt = now

	if err := m.store.CreateProject(ctx, proj); err != nil {
		return core.Project{}, err
	}
	m.syncProjectToVault(ctx, proj)
	return m.store.GetProject(ctx, proj.ID)
}

func (m *Manager) UpdateProject(ctx context.Context, proj core.Project) (core.Project, error) {
	proj.ID = strings.TrimSpace(proj.ID)
	proj.Name = strings.TrimSpace(proj.Name)
	if proj.ID == "" || proj.Name == "" {
		return core.Project{}, fmt.Errorf("project id and name are required")
	}
	existing, err := m.store.GetProject(ctx, proj.ID)
	if err != nil {
		return core.Project{}, err
	}
	existing.Name = proj.Name
	existing.Description = strings.TrimSpace(proj.Description)
	if nid := strings.TrimSpace(proj.NodeID); nid != "" {
		if nid == "local" {
			existing.NodeID = ""
		} else {
			existing.NodeID = nid
		}
	}
	existing.RepoPath = proj.RepoPath
	existing.Mounts = proj.Mounts
	existing.WorktreeMode = proj.WorktreeMode
	normalizeProjectWorkspace(&existing)
	existing.DefaultWorker = strings.TrimSpace(proj.DefaultWorker)
	existing.Instructions = strings.TrimSpace(proj.Instructions)
	if err := m.store.UpdateProject(ctx, existing); err != nil {
		return core.Project{}, err
	}
	m.syncProjectToVault(ctx, existing)
	return m.store.GetProject(ctx, existing.ID)
}

func normalizeProjectWorkspace(proj *core.Project) {
	proj.RepoPath = expandUserPath(strings.TrimSpace(proj.RepoPath))
	for i := range proj.Mounts {
		proj.Mounts[i].Path = expandUserPath(strings.TrimSpace(proj.Mounts[i].Path))
	}
	proj.Mounts = core.NormalizeMounts(proj.Mounts, proj.RepoPath)
	if len(proj.Mounts) > 0 {
		proj.RepoPath = proj.Mounts[0].Path
	} else {
		proj.RepoPath = ""
	}
	switch strings.ToLower(strings.TrimSpace(proj.WorktreeMode)) {
	case "direct", "worktree", "auto":
		proj.WorktreeMode = strings.ToLower(strings.TrimSpace(proj.WorktreeMode))
	default:
		proj.WorktreeMode = ""
	}
}

func (m *Manager) DeleteProject(ctx context.Context, projectID string) error {
	pid := strings.TrimSpace(projectID)
	err := m.store.DeleteProject(ctx, pid)
	if err == nil && pid != "" {
		_ = m.store.ReplaceKnowledgeChunks(ctx, "project", pid, nil)
	}
	return err
}

// ImportProjectContext scans AGENTS.md / CLAUDE.md / README.md across all mounted project directories
// and returns a clean Markdown draft without modifying any repository.
func (m *Manager) ImportProjectContext(ctx context.Context, projectID string) (surface.ProjectContextDraft, error) {
	proj, err := m.store.GetProject(ctx, projectID)
	if err != nil {
		return surface.ProjectContextDraft{}, err
	}
	mounts := proj.EffectiveMounts()
	if len(mounts) == 0 {
		return surface.ProjectContextDraft{}, fmt.Errorf("project %q has no mounted directories configured", proj.Name)
	}
	candidates := []string{"AGENTS.md", "CLAUDE.md", "README.md"}
	var (
		sections []string
		sources  []string
		budget   = 16000
	)
	multi := len(mounts) > 1
	for _, mt := range mounts {
		dir := expandUserPath(strings.TrimSpace(mt.Path))
		if dir == "" {
			continue
		}
		prefix := mt.Name
		if mt.Role != "" {
			prefix = mt.Role + " · " + mt.Name
		}
		for _, name := range candidates {
			if budget <= 0 {
				break
			}
			full := filepath.Join(dir, name)
			data, err := os.ReadFile(full)
			if err != nil {
				continue
			}
			text := strings.TrimSpace(string(data))
			if text == "" {
				continue
			}
			text = truncateRunes(text, min(budget, 4200))
			budget -= len([]rune(text))
			srcLabel := name
			if multi {
				srcLabel = fmt.Sprintf("[%s] %s", prefix, name)
			}
			sources = append(sources, srcLabel)
			sections = append(sections, fmt.Sprintf("### 来源：%s\n\n%s", srcLabel, text))
		}
	}
	if len(sources) == 0 {
		return surface.ProjectContextDraft{}, fmt.Errorf("no AGENTS.md, CLAUDE.md, or README.md found in mounted directories")
	}
	return surface.ProjectContextDraft{
		Content: strings.Join(sections, "\n\n---\n\n"),
		Sources: sources,
	}, nil
}

func (m *Manager) AssignSessionProject(ctx context.Context, sessionID, projectID string) (core.Session, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID != "" {
		if _, err := m.store.GetProject(ctx, projectID); err != nil {
			return core.Session{}, fmt.Errorf("project %q not found: %w", projectID, err)
		}
	}
	if err := m.store.AssignSessionProject(ctx, sessionID, projectID); err != nil {
		return core.Session{}, err
	}
	return m.GetSession(ctx, sessionID)
}

func (m *Manager) syncProjectToVault(ctx context.Context, proj core.Project) {
	if m.vault == nil {
		return
	}
	mounts := proj.EffectiveMounts()
	if proj.Instructions == "" && proj.Description == "" && len(mounts) == 0 {
		return
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("# 项目空间：%s\n\n", proj.Name))
	if proj.Description != "" {
		b.WriteString(fmt.Sprintf("- **简介**：%s\n", proj.Description))
	}
	if len(mounts) == 1 {
		b.WriteString(fmt.Sprintf("- **云端目录**：`%s`\n", mounts[0].Path))
	} else if len(mounts) > 1 {
		b.WriteString("- **多目录工作区**：\n")
		for _, mt := range mounts {
			tag := ""
			if mt.Primary {
				tag = "主目录"
			}
			if mt.Role != "" {
				if tag != "" {
					tag += " · " + mt.Role
				} else {
					tag = mt.Role
				}
			}
			if tag != "" {
				b.WriteString(fmt.Sprintf("  - `%s`（%s）：`%s`\n", mt.Name, tag, mt.Path))
			} else {
				b.WriteString(fmt.Sprintf("  - `%s`：`%s`\n", mt.Name, mt.Path))
			}
		}
	}
	if proj.DefaultWorker != "" {
		b.WriteString(fmt.Sprintf("- **默认引擎**：`%s`\n", proj.DefaultWorker))
	}
	if proj.Instructions != "" {
		b.WriteString("\n## 项目背景与约束\n\n")
		b.WriteString(proj.Instructions)
		b.WriteString("\n")
	}
	scope := onecontext.ScopeGeneral
	if strings.EqualFold(strings.TrimSpace(proj.Zone), onecontext.ScopeCorp) {
		scope = onecontext.ScopeCorp
	}
	_, _ = m.vault.UpsertWithMeta(ctx, "project-"+proj.ID, b.String(), onecontext.NoteMeta{
		Scope: scope,
		Kind:  onecontext.KindProject,
	})
}

// resolveSessionMounts merges session-specific mounts with any newly added project mounts
// so adding a sibling repository to a Project immediately becomes available to existing sessions.
func (m *Manager) resolveSessionMounts(ctx context.Context, sess core.Session) []core.WorkspaceMount {
	mounts := sess.EffectiveMounts()
	if sess.ProjectID == "" {
		return mounts
	}
	proj, err := m.store.GetProject(ctx, sess.ProjectID)
	if err != nil {
		return mounts
	}
	projMounts := proj.EffectiveMounts()
	if len(projMounts) == 0 {
		return mounts
	}
	if len(mounts) == 0 {
		return projMounts
	}
	seen := make(map[string]bool, len(mounts))
	for _, mt := range mounts {
		seen[normalizeMatchPath(mt.Path)] = true
		if mt.WorktreePath != "" {
			seen[normalizeMatchPath(mt.WorktreePath)] = true
		}
	}
	for _, pm := range projMounts {
		key := normalizeMatchPath(pm.Path)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		pm.Primary = false
		mounts = append(mounts, pm)
	}
	return mounts
}

func newProjectID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("proj_%s", hex.EncodeToString(b[:]))
}

func formatProjectContextPrompt(proj core.Project, mounts []core.WorkspaceMount) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("# 项目空间背景：%s\n\n", proj.Name))
	if proj.Description != "" {
		b.WriteString(fmt.Sprintf("- 简介：%s\n", proj.Description))
	}
	if len(mounts) == 0 {
		mounts = proj.EffectiveMounts()
	}
	if len(mounts) == 1 {
		b.WriteString(fmt.Sprintf("- 仓库目录：%s\n", mounts[0].EffectivePath()))
	} else if len(mounts) > 1 {
		b.WriteString("- 多目录联合工作区（请按各目录分工协同开发）：\n")
		for _, mt := range mounts {
			tag := ""
			if mt.Primary {
				tag = "主目录 / cwd"
			}
			if mt.Role != "" {
				if tag != "" {
					tag += " · " + mt.Role
				} else {
					tag = mt.Role
				}
			}
			if tag != "" {
				b.WriteString(fmt.Sprintf("  - `%s`（%s）：`%s`\n", mt.Name, tag, mt.EffectivePath()))
			} else {
				b.WriteString(fmt.Sprintf("  - `%s`：`%s`\n", mt.Name, mt.EffectivePath()))
			}
		}
	}
	if strings.TrimSpace(proj.Instructions) != "" {
		b.WriteString("\n请在本会话中严格遵循以下项目背景与约束：\n\n")
		b.WriteString(proj.Instructions)
	}
	return b.String()
}

type normalizedProject struct {
	project   *core.Project
	normPaths []string
}

func precomputeNormalizedProjects(projects []core.Project) []normalizedProject {
	out := make([]normalizedProject, 0, len(projects))
	for i := range projects {
		mounts := projects[i].EffectiveMounts()
		paths := make([]string, 0, len(mounts))
		for _, mt := range mounts {
			repo := normalizeMatchPath(mt.Path)
			if repo == "" || repo == "/" {
				continue
			}
			paths = append(paths, repo)
		}
		if len(paths) > 0 {
			out = append(out, normalizedProject{
				project:   &projects[i],
				normPaths: paths,
			})
		}
	}
	return out
}

func matchProjectByWorkdirFast(normProjects []normalizedProject, workdir string) *core.Project {
	if len(normProjects) == 0 || strings.TrimSpace(workdir) == "" {
		return nil
	}
	target := normalizeMatchPath(workdir)
	mappedRaw := mapLocalWorkdirToCloud(workdir)
	mapped := ""
	if mappedRaw != workdir {
		mapped = normalizeMatchPath(mappedRaw)
	}
	if target == "" && mapped == "" {
		return nil
	}
	var (
		best    *core.Project
		bestLen int
	)
	for _, np := range normProjects {
		for _, repo := range np.normPaths {
			if target != "" && (target == repo || strings.HasPrefix(target, repo+string(filepath.Separator))) {
				if len(repo) > bestLen {
					best = np.project
					bestLen = len(repo)
				}
			}
			if mapped != "" && mapped != target && (mapped == repo || strings.HasPrefix(mapped, repo+string(filepath.Separator))) {
				if len(repo) > bestLen {
					best = np.project
					bestLen = len(repo)
				}
			}
		}
	}
	return best
}

func matchProjectByWorkdir(projects []core.Project, workdir string) *core.Project {
	return matchProjectByWorkdirFast(precomputeNormalizedProjects(projects), workdir)
}

// mapLocalWorkdirToCloud rewrites Mac project paths like `/Users/<me>/Downloads/projects/<repo>`
// to the cloud devbox counterpart `~/projects/<repo>` when present so project matching & cloud resume work seamlessly.
func mapLocalWorkdirToCloud(workdir string) string {
	w := strings.TrimSpace(workdir)
	if w == "" {
		return ""
	}
	for _, marker := range []string{"/Downloads/projects/", "/projects/"} {
		if idx := strings.Index(w, marker); idx >= 0 && strings.HasPrefix(w, "/Users/") {
			rel := strings.TrimPrefix(w[idx+len(marker):], "/")
			if rel != "" {
				if home, err := os.UserHomeDir(); err == nil && home != "" {
					cand := filepath.Join(home, "projects", rel)
					if _, err := os.Stat(cand); err == nil {
						return cand
					}
				}
			}
		}
	}
	return w
}
