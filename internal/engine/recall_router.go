package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/onecontext"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/store"
)

const (
	tier1AlwaysRulesMaxRunes = 400
	tier1ProjectMapMaxRunes  = 600
	tier2TotalMaxRunes       = 2000
	tier2ProjectCardMaxRunes = 450
	tier2SectionMaxRunes     = 580
	tier2OutcomeMaxRunes     = 580
	midTurnPatchMaxRunes     = 600
)

// SyncKnowledgeIndex indexes all active semantic OneMemory notes (split by Markdown ##/### headings)
// and all configured Projects (compact overview chunks) into SQLite knowledge_chunks + FTS5.
func (m *Manager) SyncKnowledgeIndex(ctx context.Context) (memoryChunks int, projectChunks int, err error) {
	if m.store == nil {
		return 0, 0, fmt.Errorf("store not initialized")
	}
	if m.vault != nil {
		_ = m.vault.SyncFromDisk(ctx)
		notes, nErr := m.vault.ListActiveNotes(ctx, 500, false)
		if nErr == nil {
			activeMemKeys := make([]string, 0, len(notes))
			for _, note := range notes {
				activeMemKeys = append(activeMemKeys, note.Topic)
				sections := onecontext.SplitMarkdownSections(note.Topic, note.Content, note.Meta)
				chunks := make([]core.KnowledgeChunk, 0, len(sections))
				for _, sec := range sections {
					aud := sec.Meta.Audience
					if aud == "" {
						aud = core.WorldAudiencePrivate
					}
					chunks = append(chunks, core.KnowledgeChunk{
						SourceKind:   "memory",
						SourceKey:    note.Topic,
						SectionTitle: sec.SectionTitle,
						Scope:        onecontext.NormalizeScope(sec.Meta.Scope),
						Audience:     aud,
						Aliases:      sec.Meta.Aliases,
						Body:         sec.Body,
						ContentHash:  sec.ContentHash,
						UpdatedAt:    note.UpdatedAt,
					})
				}
				if rErr := m.store.ReplaceKnowledgeChunks(ctx, "memory", note.Topic, chunks); rErr == nil {
					memoryChunks += len(chunks)
				}
			}
			_ = m.store.PruneKnowledgeChunksExcept(ctx, "memory", activeMemKeys)
		}
	}

	if projs, pErr := m.store.ListProjects(ctx); pErr == nil {
		activeProjKeys := make([]string, 0, len(projs))
		for _, p := range projs {
			activeProjKeys = append(activeProjKeys, p.ID)
			card := buildProjectQuickCard(p)
			scope := "general"
			if core.NormalizeWorldZone(p.Zone) == core.WorldZoneCorp {
				scope = "corp"
			}
			aliases := extractProjectAliases(p)
			chunk := core.KnowledgeChunk{
				SourceKind:   "project",
				SourceKey:    p.ID,
				SectionTitle: p.Name,
				Scope:        scope,
				Audience:     core.WorldAudiencePrivate,
				Aliases:      aliases,
				Body:         card,
				UpdatedAt:    p.UpdatedAt,
			}
			if rErr := m.store.ReplaceKnowledgeChunks(ctx, "project", p.ID, []core.KnowledgeChunk{chunk}); rErr == nil {
				projectChunks++
			}
		}
		_ = m.store.PruneKnowledgeChunksExcept(ctx, "project", activeProjKeys)
	}
	return memoryChunks, projectChunks, nil
}

func extractProjectAliases(p core.Project) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if utf8.RuneCountInString(v) < 2 {
			return
		}
		k := strings.ToLower(v)
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, v)
	}
	add(p.Name)
	for _, mt := range p.EffectiveMounts() {
		if b := normalizeDistinctRepoBase(mt.Path); b != "" {
			add(b)
		}
		if tag := meaningfulRepoTag(mt.Path); tag != "" {
			add(tag)
		}
		if mt.Name != "" {
			add(mt.Name)
		}
	}
	return out
}

func buildProjectQuickCard(p core.Project) string {
	var b strings.Builder
	fmt.Fprintf(&b, "项目：%s（id=%s，zone=%s）\n", p.Name, p.ID, core.NormalizeWorldZone(p.Zone))
	if desc := strings.TrimSpace(p.Description); desc != "" {
		fmt.Fprintf(&b, "职责：%s\n", truncateRunes(compactSpaces(desc), 140))
	}
	mounts := p.EffectiveMounts()
	if len(mounts) > 0 {
		b.WriteString("仓库目录：\n")
		for _, mt := range mounts {
			label := strings.TrimSpace(mt.Name)
			if label != "" {
				fmt.Fprintf(&b, "- %s: `%s`\n", label, mt.Path)
			} else {
				fmt.Fprintf(&b, "- `%s`\n", mt.Path)
			}
			for _, doc := range []string{"AGENTS.md", "CLAUDE.md"} {
				docPath := filepath.Join(mt.Path, doc)
				if _, err := os.Stat(docPath); err == nil {
					fmt.Fprintf(&b, "  完整规范见: `%s`\n", docPath)
					break
				}
			}
		}
	}
	if instr := strings.TrimSpace(p.Instructions); instr != "" {
		fmt.Fprintf(&b, "核心约束：%s\n", truncateRunes(compactSpaces(instr), 160))
	}
	return truncateRunes(strings.TrimSpace(b.String()), tier2ProjectCardMaxRunes)
}

func (m *Manager) allowedScopesForSession(sess core.Session) []string {
	scopes := onecontext.AllowedScopesForZone(sess.Zone)
	workerName := strings.TrimSpace(sess.ActiveWorker.AdapterName)
	if workerName == "" {
		workerName = m.DefaultWorkerName()
	}
	if m.GetRoutingPolicy().EngineTrustTier(workerName) == routing.TrustTierPersonal {
		return []string{onecontext.ScopeGeneral}
	}
	return scopes
}

func (m *Manager) authorizedProjectsForSession(ctx context.Context, sess core.Session) []core.Project {
	if m.store == nil {
		return nil
	}
	all, err := m.store.ListProjects(ctx)
	if err != nil || len(all) == 0 {
		return nil
	}
	scopes := m.allowedScopesForSession(sess)
	allowCorp := false
	for _, sc := range scopes {
		if sc == onecontext.ScopeCorp {
			allowCorp = true
			break
		}
	}
	out := make([]core.Project, 0, len(all))
	for _, p := range all {
		if core.NormalizeWorldZone(p.Zone) == core.WorldZoneCorp && !allowCorp {
			continue
		}
		out = append(out, p)
	}
	return out
}

// buildTier1AlwaysAndProjectMap builds the compact Tier 1 standing map (<= 1000 runes before
// OneMemory index): explicit injection=always guardrails + global Project/Repo directory.
func (m *Manager) buildTier1AlwaysAndProjectMap(ctx context.Context, sess core.Session, isPublicGroup bool) string {
	var parts []string

	// 1. Explicit injection=always rules (strictly scoped by zone, trust tier, and audience).
	if m.vault != nil {
		scopes := m.allowedScopesForSession(sess)
		scopeSet := make(map[string]bool, len(scopes))
		for _, s := range scopes {
			scopeSet[s] = true
		}
		if notes, err := m.vault.ListActiveNotes(ctx, 200, false); err == nil {
			var rules []string
			used := 0
			for _, n := range notes {
				if !strings.EqualFold(strings.TrimSpace(n.Meta.Injection), "always") {
					continue
				}
				if !scopeSet[onecontext.NormalizeScope(n.Meta.Scope)] {
					continue
				}
				if isPublicGroup && !strings.EqualFold(strings.TrimSpace(n.Meta.Audience), "group") {
					continue
				}
				snippet := truncateRunes(compactSpaces(n.Body), 180)
				line := fmt.Sprintf("- [%s] %s", n.Topic, snippet)
				lr := utf8.RuneCountInString(line)
				if used+lr > tier1AlwaysRulesMaxRunes && len(rules) > 0 {
					break
				}
				rules = append(rules, line)
				used += lr + 1
			}
			if len(rules) > 0 {
				parts = append(parts, "# 核心常驻红线（Always-On）\n"+strings.Join(rules, "\n"))
			}
		}
	}

	// 2. Global Project & Repo Directory Map (<= 600 runes) so any new session immediately knows
	// every configured project and repository path without manual selection.
	if !isPublicGroup {
		if projs := m.authorizedProjectsForSession(ctx, sess); len(projs) > 0 {
			if pm := BuildGlobalProjectMap(projs, tier1ProjectMapMaxRunes); pm != "" {
				parts = append(parts, "# 全局项目与仓库地图\n"+pm)
			}
		}
	}

	return strings.Join(parts, "\n\n")
}

// RunUnifiedRecall executes the local-first 3-tier recall funnel (L0 exact aliases/entities ->
// L1 local SQLite FTS5 + optional BLOB vector RRF -> L2 fast LLM Judge only when ambiguous),
// auto-binding high-confidence projects and returning a strictly budgeted Tier 2 injection block.
func (m *Manager) RunUnifiedRecall(
	ctx context.Context,
	sess *core.Session,
	prompt string,
	isFirstTurn bool,
	isPublicGroup bool,
	injectedKeys map[string]bool,
) core.RecallResult {
	start := time.Now()
	res := core.RecallResult{TierUsed: "none"}
	if m.store == nil || sess == nil || sess.IsSuper {
		return res
	}
	cleanPrompt := strings.TrimSpace(prompt)
	if cleanPrompt == "" {
		return res
	}
	// Never leak private knowledge into public groups unless explicitly marked audience=group.
	audience := core.WorldAudiencePrivate
	if isPublicGroup {
		audience = "group"
	}
	scopes := m.allowedScopesForSession(*sess)
	if len(scopes) == 0 {
		return res
	}

	if injectedKeys == nil {
		injectedKeys = map[string]bool{}
	}
	promptLower := strings.ToLower(cleanPrompt)
	projects := m.authorizedProjectsForSession(ctx, *sess)
	projByID := make(map[string]core.Project, len(projects))
	for _, p := range projects {
		projByID[p.ID] = p
	}

	// --- L0: < 2ms exact in-memory matching (aliases, project/repo names, strong entities) ---
	var matchedChunks []core.KnowledgeChunk
	seenChunkKey := map[string]bool{}
	addChunk := func(c core.KnowledgeChunk) {
		k := c.SourceKind + ":" + c.SourceKey + ":" + c.SectionTitle
		if injectedKeys[k] || seenChunkKey[k] {
			return
		}
		seenChunkKey[k] = true
		matchedChunks = append(matchedChunks, c)
	}

	// L0a: Exact unambiguous project mention in prompt (only when not in public group).
	if !isPublicGroup && len(projects) > 0 {
		var exactProjMatches []core.Project
		for _, p := range projects {
			if textMentionsProject(promptLower, p) {
				exactProjMatches = append(exactProjMatches, p)
			}
		}
		if len(exactProjMatches) == 1 {
			res.MatchedProjectID = exactProjMatches[0].ID
			res.ProjectConfidence = "high"
			res.TierUsed = "L0"
		}
	}

	// L0b: Exact OneMemory alias / topic slug match from indexed chunks,
	// excluding notes configured with injection=manual or no longer active.
	rawMemChunks, _ := m.store.ListKnowledgeChunks(ctx, store.KnowledgeChunkFilter{
		SourceKind: "memory",
		Scopes:     scopes,
		Audience:   audience,
		Limit:      200,
	})
	manualTopics := map[string]bool{}
	if m.vault != nil {
		if activeNotes, nErr := m.vault.ListActiveNotes(ctx, 500, false); nErr == nil {
			for _, n := range activeNotes {
				if strings.EqualFold(strings.TrimSpace(n.Meta.Injection), "manual") {
					manualTopics[strings.ToLower(n.Topic)] = true
				}
			}
		}
	}
	allMemChunks := make([]core.KnowledgeChunk, 0, len(rawMemChunks))
	for _, c := range rawMemChunks {
		if manualTopics[strings.ToLower(c.SourceKey)] {
			continue
		}
		allMemChunks = append(allMemChunks, c)
	}
	for _, c := range allMemChunks {
		if matchesChunkAlias(promptLower, c) {
			addChunk(c)
			res.TierUsed = "L0"
		}
	}

	// L0c: Strong deterministic entity recall against turn_outcomes (first turn or explicit entity query).
	var outcomeHits []core.TurnOutcome
	strongEntities := extractDeterministicEntities(cleanPrompt)
	if !isPublicGroup && len(strongEntities) > 0 {
		zoneFilter := ""
		if len(scopes) == 1 && scopes[0] == onecontext.ScopeGeneral {
			zoneFilter = core.WorldZonePersonal
		} else {
			zoneFilter = core.NormalizeWorldZone(sess.Zone)
		}
		seenOut := map[string]bool{}
		for _, ent := range strongEntities {
			if len(outcomeHits) >= 2 {
				break
			}
			hits, err := m.store.SearchTurnOutcomesFTS(ctx, ent, zoneFilter, 4)
			if err != nil {
				continue
			}
			for _, o := range hits {
				if o.SessionID == sess.ID || o.Empty || seenOut[o.ID] || injectedKeys["outcome:"+o.ID] {
					continue
				}
				seenOut[o.ID] = true
				outcomeHits = append(outcomeHits, o)
				res.TierUsed = "L0"
				if len(outcomeHits) >= 2 {
					break
				}
			}
		}
	}

	// On follow-up turns (mid-turn topic shift), stay strictly in L0 (<2ms) to avoid latency or noise.
	if !isFirstTurn {
		res = m.finalizeRecallResult(ctx, sess, res, projByID, matchedChunks, outcomeHits, true, isPublicGroup)
		res.LatencyMs = time.Since(start).Milliseconds()
		return res
	}

	// --- L1: < 20ms Local SQLite FTS5 (+ optional BLOB vector RRF when Embedder enabled) ---
	if len(matchedChunks) < 2 {
		ftsQuery := buildDistinctiveRecallQuery(cleanPrompt)
		var lexicalIDs []string
		chunkByID := make(map[string]core.KnowledgeChunk, len(allMemChunks))
		for _, c := range allMemChunks {
			chunkByID[c.ID] = c
		}
		if ftsQuery != "" {
			if ftsHits, err := m.store.SearchKnowledgeChunksFTS(ctx, ftsQuery, scopes, audience, 6); err == nil {
				for _, h := range ftsHits {
					if h.SourceKind != "memory" || manualTopics[strings.ToLower(h.SourceKey)] {
						continue
					}
					lexicalIDs = append(lexicalIDs, h.ID)
					chunkByID[h.ID] = h
				}
			}
		}
		var vectorIDs []string
		if m.embedder != nil && len(allMemChunks) > 0 {
			embCtx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
			qVec, eErr := m.embedder.Embed(embCtx, cleanPrompt)
			cancel()
			if eErr == nil && len(qVec) > 0 {
				type vecScored struct {
					id    string
					score float64
				}
				var vs []vecScored
				for _, c := range allMemChunks {
					if len(c.Embedding) == len(qVec) {
						sc := CosineSimilarity(qVec, c.Embedding)
						if sc >= 0.45 {
							vs = append(vs, vecScored{id: c.ID, score: sc})
						}
					}
				}
				sort.Slice(vs, func(i, j int) bool { return vs[i].score > vs[j].score })
				for i, item := range vs {
					if i >= 6 {
						break
					}
					vectorIDs = append(vectorIDs, item.id)
				}
			}
		}
		if len(lexicalIDs) > 0 || len(vectorIDs) > 0 {
			fused := ReciprocalRankFusion(lexicalIDs, vectorIDs, 60)
			for _, f := range fused {
				if c, ok := chunkByID[f.ID]; ok {
					// Require either vector support or distinctive keyword overlap so generic words never pollute.
					if len(vectorIDs) > 0 || hasDistinctiveChunkMatch(promptLower, c) {
						addChunk(c)
						if res.TierUsed == "none" {
							res.TierUsed = "L1"
						}
					}
				}
				if len(matchedChunks) >= 2 {
					break
				}
			}
		}
	}

	// --- L2: Fast LLM Judge on tiny catalog (only when first turn still has no confident hit) ---
	if !isPublicGroup && res.MatchedProjectID == "" && len(matchedChunks) == 0 && len([]rune(cleanPrompt)) >= 6 {
		if judgeProjID, judgeConf, judgeTopics, ok := m.runFastRecallJudge(ctx, cleanPrompt, projects, allMemChunks); ok {
			if judgeProjID != "" && judgeConf == "high" {
				if _, exists := projByID[judgeProjID]; exists {
					res.MatchedProjectID = judgeProjID
					res.ProjectConfidence = "high"
					res.TierUsed = "L2"
				}
			}
			for _, topic := range judgeTopics {
				for _, c := range allMemChunks {
					if strings.EqualFold(c.SourceKey, topic) {
						addChunk(c)
						res.TierUsed = "L2"
						break
					}
				}
				if len(matchedChunks) >= 2 {
					break
				}
			}
		}
	}

	res = m.finalizeRecallResult(ctx, sess, res, projByID, matchedChunks, outcomeHits, false, isPublicGroup)
	res.LatencyMs = time.Since(start).Milliseconds()
	return res
}

func (m *Manager) finalizeRecallResult(
	ctx context.Context,
	sess *core.Session,
	res core.RecallResult,
	projByID map[string]core.Project,
	chunks []core.KnowledgeChunk,
	outcomes []core.TurnOutcome,
	midTurn bool,
	isPublicGroup bool,
) core.RecallResult {
	var sections []string
	usedRunes := 0
	budget := tier2TotalMaxRunes
	if midTurn {
		budget = midTurnPatchMaxRunes
	}

	// 1. Auto-bind project + prepare isolated worktree/mounts atomically when high-confidence & unbound (Option 1).
	if !midTurn && !isPublicGroup && res.MatchedProjectID != "" && res.ProjectConfidence == "high" {
		if proj, ok := projByID[res.MatchedProjectID]; ok {
			if sess.ProjectID == "" && !sess.ProjectLocked &&
				strings.TrimSpace(sess.RepoPath) == "" &&
				strings.TrimSpace(sess.WorktreePath) == "" &&
				len(sess.Mounts) == 0 {
				nodeID := strings.TrimSpace(proj.NodeID)
				isRemoteNode := nodeID != "" && nodeID != "local"
				baseMounts := proj.EffectiveMounts()
				wtBase := filepath.Join(m.dataDir, "worktrees")
				wtMode := proj.EffectiveWorktreeMode()

				var (
					preparedMounts []core.WorkspaceMount
					repoPath       string
					wtPath         string
					branch         string
					prepOK         = true
				)
				if len(baseMounts) > 0 {
					preparedMounts = make([]core.WorkspaceMount, 0, len(baseMounts))
					for i, mt := range baseMounts {
						sm := mt
						if isRemoteNode || wtMode == "direct" {
							sm.WorktreePath = mt.Path
							sm.Branch = ""
						} else if len(baseMounts) == 1 {
							w, br, wErr := core.CreateWorktree(ctx, mt.Path, wtBase, sess.ID)
							if wErr != nil {
								prepOK = false
								break
							}
							sm.WorktreePath = w
							sm.Branch = br
						} else {
							slug := fmt.Sprintf("%02d-%s", i+1, sanitizeSegment(mt.Name, "repo"))
							w, br, wErr := core.CreateWorktreeInDir(ctx, mt.Path, filepath.Join(wtBase, sess.ID, slug), sess.ID+"-"+sanitizeSegment(mt.Name, fmt.Sprintf("m%d", i+1)))
							if wErr != nil {
								prepOK = false
								break
							}
							sm.WorktreePath = w
							sm.Branch = br
						}
						preparedMounts = append(preparedMounts, sm)
					}
					if prepOK && len(preparedMounts) > 0 {
						repoPath = preparedMounts[0].Path
						wtPath = preparedMounts[0].EffectivePath()
						branch = preparedMounts[0].Branch
					}
				}
				if prepOK {
					bound, bErr := m.store.AutoBindSessionProjectIfEmpty(ctx, sess.ID, proj.ID, nodeID, repoPath, wtPath, branch, preparedMounts)
					if bErr == nil && bound {
						if refreshed, rErr := m.store.GetSession(ctx, sess.ID); rErr == nil {
							*sess = refreshed
						} else {
							sess.ProjectID = proj.ID
							sess.NodeID = nodeID
							sess.RepoPath = repoPath
							sess.WorktreePath = wtPath
							sess.Branch = branch
							sess.Mounts = preparedMounts
						}
						res.AutoBindProject = true
					} else if !bound {
						// Concurrent manual bind won; clean up any newly created worktrees and reload session.
						for _, sm := range preparedMounts {
							if sm.WorktreePath != "" && sm.WorktreePath != sm.Path && strings.HasPrefix(sm.WorktreePath, wtBase) {
								_ = os.RemoveAll(sm.WorktreePath)
							}
						}
						if refreshed, rErr := m.store.GetSession(ctx, sess.ID); rErr == nil {
							*sess = refreshed
						}
					}
				}
			}
			pKey := "project:" + proj.ID
			card := buildProjectQuickCard(proj)
			if card != "" {
				block := "### 关联项目速览\n" + card
				sections = append(sections, block)
				usedRunes += utf8.RuneCountInString(block)
				res.InjectedKeys = append(res.InjectedKeys, pKey)
				res.Matches = append(res.Matches, core.RecallMatch{
					Kind:        "project",
					Key:         proj.ID,
					Reason:      res.TierUsed,
					Snippet:     card,
					FullPointer: sess.RepoPath,
				})
			}
		}
	}

	// 2. Inject up to 2 matched OneMemory section slices (never entire raw documents).
	maxChunks := 2
	if midTurn {
		maxChunks = 1
	}
	addedMem := 0
	for _, c := range chunks {
		if addedMem >= maxChunks {
			break
		}
		secChunk := onecontext.SectionChunk{
			Topic:        c.SourceKey,
			SectionTitle: c.SectionTitle,
			Body:         c.Body,
		}
		perBudget := tier2SectionMaxRunes
		if remaining := budget - usedRunes; remaining < perBudget {
			perBudget = remaining
		}
		if perBudget < 120 {
			break
		}
		rendered := onecontext.RenderCompactSection(secChunk, perBudget)
		if rendered == "" {
			continue
		}
		block := fmt.Sprintf("### 知识/流程切片（`%s`）\n%s", c.SourceKey, rendered)
		sections = append(sections, block)
		usedRunes += utf8.RuneCountInString(block)
		key := c.SourceKind + ":" + c.SourceKey + ":" + c.SectionTitle
		res.InjectedKeys = append(res.InjectedKeys, key)
		res.Matches = append(res.Matches, core.RecallMatch{
			Kind:         "memory",
			Key:          c.SourceKey,
			SectionTitle: c.SectionTitle,
			Reason:       res.TierUsed,
			Snippet:      rendered,
			FullPointer:  fmt.Sprintf("memory_get(topic=%s)", c.SourceKey),
		})
		addedMem++
	}

	// 3. Inject strong-entity matched recent TurnOutcomes (strictly non-empty).
	if !midTurn {
		for _, o := range outcomes {
			remaining := budget - usedRunes
			if remaining < 120 {
				break
			}
			perBudget := min(tier2OutcomeMaxRunes, remaining)
			body := truncateRunes(compactSpaces(o.Deliverable), perBudget-80)
			if body == "" {
				continue
			}
			line := fmt.Sprintf("- [%s · 会话 `%s`] 实体(%s)：%s",
				o.CreatedAt.Format("01-02 15:04"), o.SessionID, strings.Join(o.Entities, ","), body)
			sections = append(sections, "### 关联近期硬结论\n"+line)
			usedRunes += utf8.RuneCountInString(line) + 16
			res.InjectedKeys = append(res.InjectedKeys, "outcome:"+o.ID)
			res.Matches = append(res.Matches, core.RecallMatch{
				Kind:        "outcome",
				Key:         o.ID,
				Reason:      res.TierUsed,
				Snippet:     body,
				FullPointer: o.SessionID,
			})
		}
	}

	if len(sections) > 0 {
		res.InjectedText = "[中央记忆快召回 · 精准上下文]\n" + strings.Join(sections, "\n\n")
	}
	return res
}

func matchesChunkAlias(promptLower string, c core.KnowledgeChunk) bool {
	if c.SourceKey != "" && len(c.SourceKey) >= 5 && strings.Contains(promptLower, strings.ToLower(c.SourceKey)) {
		return true
	}
	for _, a := range c.Aliases {
		al := strings.ToLower(strings.TrimSpace(a))
		if utf8.RuneCountInString(al) < 2 {
			continue
		}
		if strings.Contains(promptLower, al) {
			return true
		}
	}
	return false
}

var recallGenericHighFreqWords = map[string]bool{
	"axon": true, "feishu": true, "agent": true, "codex": true,
	"问题": true, "一下": true, "帮我": true, "看看": true, "怎么": true, "什么": true,
	"排查": true, "修复": true, "架构": true, "设计": true, "代码": true, "系统": true,
}

func buildDistinctiveRecallQuery(prompt string) string {
	tokens := extractPromptTokens(strings.ToLower(prompt))
	var kept []string
	for _, tok := range tokens {
		if recallGenericHighFreqWords[tok] {
			continue
		}
		kept = append(kept, tok)
		if len(kept) >= 8 {
			break
		}
	}
	return strings.Join(kept, " ")
}

func hasDistinctiveChunkMatch(promptLower string, c core.KnowledgeChunk) bool {
	if matchesChunkAlias(promptLower, c) {
		return true
	}
	tokens := extractPromptTokens(promptLower)
	haystack := strings.ToLower(c.SectionTitle + " " + strings.Join(c.Aliases, " ") + " " + c.Body)
	distinctHits := 0
	for _, tok := range tokens {
		if recallGenericHighFreqWords[tok] || utf8.RuneCountInString(tok) < 2 {
			continue
		}
		if strings.Contains(haystack, tok) {
			distinctHits++
			if distinctHits >= 2 {
				return true
			}
		}
	}
	return false
}

// runFastRecallJudge calls a low-latency OpenAI-compatible flash model (configured via
// AXON_RECALL_JUDGE_URL / AXON_RECALL_JUDGE_KEY / AXON_RECALL_JUDGE_MODEL, or an injected
// recallJudgeRunner in tests) over the tiny ~2KB catalog.
func (m *Manager) runFastRecallJudge(
	ctx context.Context,
	prompt string,
	projects []core.Project,
	memChunks []core.KnowledgeChunk,
) (projectID, projectConf string, topics []string, ok bool) {
	if len(projects) == 0 && len(memChunks) == 0 {
		return "", "", nil, false
	}

	var catalog strings.Builder
	if len(projects) > 0 {
		catalog.WriteString("Projects:\n")
		for _, p := range projects {
			fmt.Fprintf(&catalog, "- id=%s name=%s desc=%s\n", p.ID, p.Name, truncateRunes(compactSpaces(p.Description), 60))
		}
	}
	seenTopic := map[string]bool{}
	if len(memChunks) > 0 {
		catalog.WriteString("Knowledge Topics:\n")
		for _, c := range memChunks {
			if seenTopic[c.SourceKey] {
				continue
			}
			seenTopic[c.SourceKey] = true
			fmt.Fprintf(&catalog, "- topic=%s title=%s aliases=%s\n",
				c.SourceKey, truncateRunes(c.SectionTitle, 40), strings.Join(c.Aliases, ","))
			if len(seenTopic) >= 30 {
				break
			}
		}
	}

	userMsg := fmt.Sprintf(
		"Catalog:\n%s\nUser Query: %s\n\nPick ONLY strongly relevant items (prefer empty over false positives). Reply strict JSON only:\n{\"project_id\":\"\",\"project_confidence\":\"high|low\",\"topics\":[]}",
		catalog.String(), truncateRunes(prompt, 300),
	)

	var (
		raw string
		err error
	)
	if m.recallJudgeRunner != nil {
		raw, err = m.recallJudgeRunner(ctx, userMsg)
	} else {
		raw, err = callFastOpenAICompatJudge(ctx, userMsg)
	}
	if err != nil || strings.TrimSpace(raw) == "" {
		return "", "", nil, false
	}

	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "{"); idx >= 0 {
		if end := strings.LastIndex(s, "}"); end > idx {
			s = s[idx : end+1]
		}
	}
	var parsed struct {
		ProjectID         string   `json:"project_id"`
		ProjectConfidence string   `json:"project_confidence"`
		Topics            []string `json:"topics"`
	}
	if json.Unmarshal([]byte(s), &parsed) != nil {
		return "", "", nil, false
	}
	return strings.TrimSpace(parsed.ProjectID), strings.ToLower(strings.TrimSpace(parsed.ProjectConfidence)), parsed.Topics, true
}

// callFastOpenAICompatJudge uses the configured OpenAI-compatible fast flash endpoint with a
// strict 1.8s timeout so recall never blocks turn execution.
func callFastOpenAICompatJudge(ctx context.Context, prompt string) (string, error) {
	baseURL, apiKey, model := resolveFastRecallJudgeEndpoint()
	if baseURL == "" || apiKey == "" || model == "" {
		return "", fmt.Errorf("fast recall judge endpoint not configured")
	}
	jCtx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
	defer cancel()

	body, _ := json.Marshal(map[string]any{
		"model":      model,
		"max_tokens": 128,
		"thinking":   map[string]any{"type": "disabled"},
		"messages": []map[string]string{
			{"role": "user", "content": prompt},
		},
	})
	endpoint := strings.TrimRight(baseURL, "/") + "/v1/chat/completions"
	req, err := http.NewRequestWithContext(jCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	client := &http.Client{
		Timeout: 1800 * time.Millisecond,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("judge HTTP %d", resp.StatusCode)
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&out); err != nil {
		return "", err
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("empty judge choices")
	}
	return out.Choices[0].Message.Content, nil
}

func resolveFastRecallJudgeEndpoint() (baseURL, apiKey, model string) {
	if u := strings.TrimSpace(os.Getenv("AXON_RECALL_JUDGE_URL")); u != "" {
		k := strings.TrimSpace(os.Getenv("AXON_RECALL_JUDGE_KEY"))
		m := strings.TrimSpace(os.Getenv("AXON_RECALL_JUDGE_MODEL"))
		if m == "" {
			m = "gpt-4o-mini"
		}
		return u, k, m
	}
	return "", "", ""
}

// buildSuperDeltaPulse builds a versioned, zero-when-unchanged incremental update block
// for the SuperBrain containing only newly produced non-empty external TurnOutcomes since
// the session's last delivered timestamp.
func (m *Manager) buildSuperDeltaPulse(ctx context.Context, sess core.Session, since time.Time) (string, time.Time) {
	if m.store == nil || !sess.IsSuper {
		return "", since
	}
	zone := core.NormalizeWorldZone(sess.Zone)
	policy := m.GetRoutingPolicy()
	if zone == core.WorldZoneCorp &&
		policy.GuardrailMode == routing.GuardrailStrict &&
		policy.EngineTrustTier(sess.ActiveWorker.AdapterName) == routing.TrustTierPersonal {
		return "", since
	}
	if since.IsZero() {
		// On first turn of a freshly started handle, base world snapshot already covers history.
		return "", time.Now().UTC()
	}
	outs, err := m.store.ListTurnOutcomesSinceAsc(ctx, zone, since, 12)
	if err != nil || len(outs) == 0 {
		return "", since
	}
	var (
		lines  []string
		newest = since
	)
	for _, o := range outs {
		if o.SessionID == sess.ID || o.Empty || !o.CreatedAt.After(since) {
			continue
		}
		body := truncateRunes(compactSpaces(o.Deliverable), 140)
		if body == "" {
			continue
		}
		entTag := ""
		if len(o.Entities) > 0 {
			entTag = " [" + strings.Join(o.Entities[:min(3, len(o.Entities))], ",") + "]"
		}
		lines = append(lines, fmt.Sprintf("- (%s · `%s`)%s %s",
			o.CreatedAt.Format("15:04"), o.SessionID, entTag, body))
		// Advance cursor ONLY to the last item actually included in this batch so item #5+ is never skipped.
		newest = o.CreatedAt
		if len(lines) >= 4 {
			break
		}
	}
	if len(lines) == 0 {
		return "", since
	}
	return truncateRunes("[外围进展增量同步 · 自上次对话以来]\n"+strings.Join(lines, "\n"), 750), newest
}
