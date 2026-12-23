package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/onecontext"
	"github.com/TyrantLucifer/axon/internal/routing"
)

type autoProjectAssignRecord struct {
	SessionID string
	ProjectID string
}

type llmProjectCatalogEntry struct {
	ID          string   `json:"project_id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Repos       []string `json:"repos,omitempty"`
	Hints       string   `json:"hints,omitempty"`
}

// matchSessionProjectByRules resolves a session's project deterministically from its mounted paths/workdirs
// (L1, confident=true), or optionally from unambiguous project name/repo mentions in title/summary/firstMsg
// (L1.5, confident=false, used in rule-only mode).
func matchSessionProjectByRules(
	sess core.Session,
	normProjects []normalizedProject,
	projects []core.Project,
	firstMsg string,
	includeNameHeuristics bool,
) (string, bool) {
	if len(projects) == 0 || sess.IsSuper {
		return "", false
	}

	// L1: Deterministic path match across session mounts, RepoPath, and WorktreePath.
	for _, mt := range sess.EffectiveMounts() {
		if mt.Path != "" {
			if p := matchProjectByWorkdirFast(normProjects, mt.Path); p != nil {
				return p.ID, true
			}
		}
		if mt.WorktreePath != "" {
			if p := matchProjectByWorkdirFast(normProjects, mt.WorktreePath); p != nil {
				return p.ID, true
			}
		}
	}
	if sess.RepoPath != "" {
		if p := matchProjectByWorkdirFast(normProjects, sess.RepoPath); p != nil {
			return p.ID, true
		}
	}
	if sess.WorktreePath != "" {
		if p := matchProjectByWorkdirFast(normProjects, sess.WorktreePath); p != nil {
			return p.ID, true
		}
	}

	// L1b: Unique repo basename match (handles worktrees or alternate clones of the same repo folder).
	if repoBase := normalizeDistinctRepoBase(sess.RepoPath); repoBase != "" {
		var matchedID string
		ambiguous := false
		for _, p := range projects {
			if projectOwnsRepoBase(p, repoBase) {
				if matchedID != "" && matchedID != p.ID {
					ambiguous = true
					break
				}
				matchedID = p.ID
			}
		}
		if matchedID != "" && !ambiguous {
			return matchedID, true
		}
	}

	if !includeNameHeuristics {
		return "", false
	}

	// L1.5: Unambiguous project name or distinctive repo keyword mention in title/summary/firstMsg.
	combined := strings.ToLower(strings.Join([]string{
		strings.TrimSpace(sess.Title),
		strings.TrimSpace(sess.Summary),
		truncateRunes(strings.TrimSpace(firstMsg), 320),
	}, " "))
	if strings.TrimSpace(combined) == "" {
		return "", false
	}

	var matchedID string
	for _, p := range projects {
		if textMentionsProject(combined, p) {
			if matchedID != "" && matchedID != p.ID {
				// Ambiguous across multiple projects; skip in heuristic mode.
				return "", false
			}
			matchedID = p.ID
		}
	}
	return matchedID, false
}

func normalizeDistinctRepoBase(repoPath string) string {
	p := strings.TrimSpace(repoPath)
	if p == "" {
		return ""
	}
	base := strings.ToLower(filepath.Base(strings.TrimRight(p, "/")))
	if base == "" || genericRepoNames[base] || utf8.RuneCountInString(base) < 3 {
		return ""
	}
	return base
}

func projectOwnsRepoBase(p core.Project, repoBase string) bool {
	for _, mt := range p.EffectiveMounts() {
		if b := normalizeDistinctRepoBase(mt.Path); b != "" && b == repoBase {
			return true
		}
	}
	return false
}

func textMentionsProject(lowerText string, p core.Project) bool {
	name := strings.ToLower(strings.TrimSpace(p.Name))
	if utf8.RuneCountInString(name) >= 2 && strings.Contains(lowerText, name) {
		return true
	}
	for _, mt := range p.EffectiveMounts() {
		if b := normalizeDistinctRepoBase(mt.Path); b != "" && utf8.RuneCountInString(b) >= 4 {
			if strings.Contains(lowerText, b) {
				return true
			}
			if short := strings.ToLower(meaningfulRepoTag(mt.Path)); utf8.RuneCountInString(short) >= 4 && strings.Contains(lowerText, short) {
				return true
			}
		}
	}
	return false
}

// buildProjectCatalogForLLM builds a compact JSON catalog of Axon projects enriched with
// OneMemory vault context (`project-<id>.md`) so auxiliary LLMs can accurately assign sessions and todos.
// Respects compliance zone/scope isolation: when the configured utility engine is a personal/external tier,
// corporate-zone projects and corp-scoped OneMemory notes are excluded so internal context is never disclosed.
func (m *Manager) buildProjectCatalogForLLM(ctx context.Context, projects []core.Project) (string, map[string]core.Project) {
	byID := make(map[string]core.Project, len(projects))
	if len(projects) == 0 {
		return "", byID
	}

	utilEngine := m.GetUtilityConfig().Engine
	isPersonalUtility := m.GetRoutingPolicy().EngineTrustTier(utilEngine) == routing.TrustTierPersonal

	vaultNotes := map[string]string{}
	if m.vault != nil {
		if hits, err := m.vault.List(ctx, 200); err == nil {
			for _, h := range hits {
				if strings.HasPrefix(h.Topic, "project-") {
					meta, body := onecontext.ParseFrontmatter(h.Content)
					if isPersonalUtility && onecontext.NormalizeScope(meta.Scope) == onecontext.ScopeCorp {
						continue
					}
					vaultNotes[h.Topic] = body
				}
			}
		}
	}

	entries := make([]llmProjectCatalogEntry, 0, len(projects))
	for _, p := range projects {
		if isPersonalUtility && !strings.EqualFold(strings.TrimSpace(p.Zone), routing.ZonePersonal) {
			// Skip corp/default corporate projects when calling an external personal utility engine.
			continue
		}
		byID[p.ID] = p
		var repos []string
		seenRepo := map[string]bool{}
		for _, mt := range p.EffectiveMounts() {
			label := strings.TrimSpace(mt.Name)
			if label == "" {
				label = filepath.Base(strings.TrimRight(mt.Path, "/"))
			}
			if label != "" && !seenRepo[label] {
				seenRepo[label] = true
				repos = append(repos, label)
			}
		}

		hints := strings.TrimSpace(p.Instructions)
		if body, ok := vaultNotes["project-"+p.ID]; ok && strings.TrimSpace(body) != "" {
			if hints == "" {
				hints = body
			} else if len(body) > len(hints) {
				hints = body
			}
		}
		hints = compactProjectHints(hints, 220)

		entries = append(entries, llmProjectCatalogEntry{
			ID:          p.ID,
			Name:        p.Name,
			Description: truncateRunes(compactSpaces(p.Description), 80),
			Repos:       repos,
			Hints:       hints,
		})
	}
	if len(entries) == 0 {
		return "", byID
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		return "", byID
	}
	return string(raw), byID
}

func compactProjectHints(md string, maxRunes int) string {
	if strings.TrimSpace(md) == "" {
		return ""
	}
	var parts []string
	for _, line := range strings.Split(md, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "---" || strings.HasPrefix(line, "```") {
			continue
		}
		// Skip boilerplate metadata lines already represented in structured fields.
		if strings.HasPrefix(line, "# 项目空间：") ||
			strings.HasPrefix(line, "- **默认引擎**：") ||
			strings.HasPrefix(line, "- **云端目录**：") ||
			strings.HasPrefix(line, "### 来源：") {
			continue
		}
		line = strings.TrimLeft(line, "#-*•> ")
		line = compactSpaces(line)
		if line == "" {
			continue
		}
		parts = append(parts, line)
		if utf8.RuneCountInString(strings.Join(parts, " | ")) >= maxRunes {
			break
		}
	}
	return truncateRunes(strings.Join(parts, " | "), maxRunes)
}

func formatProjectCatalogPromptSection(catalogJSON string) string {
	if strings.TrimSpace(catalogJSON) == "" {
		return ""
	}
	return fmt.Sprintf(`
已知项目空间清单（来自工作台项目配置与 OneMemory 全局记忆）：
%s`, catalogJSON)
}
