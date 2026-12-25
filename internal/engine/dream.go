package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/config"
	"github.com/TyrantLucifer/axon/internal/configstore"
	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/onecontext"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/surface"
)

const dreamSystemPrompt = `你是个人 AI 研发中枢 Axon 的「四阶段记忆复盘与技能进化」引擎（AutoDream）。
你的任务是回顾用户近期**增量新增**的对话记录，并对照已有的相关长期记忆正文，做两件高信噪比的事：

1. **长期记忆生命周期操作（memory_ops，0~4 条）**：
   - 严格高门槛：只提炼**跨会话长期有效**的信息——用户明确表达的协作偏好（preference）、架构/流程红线（rule）、反复踩坑的根因避坑指南（pitfall）、核心技术决策（decision）。
   - **严禁写入**：一次性临时任务、按版本号命名的发版流水账（MR 号/commit SHA/测试计数）、可从 git/代码直接推导的细节、以及已有记忆中已完整覆盖的内容。
   - 必须先对照下方提供的【相关已有记忆正文】：
     * 若新收获属于已有主题的补充、修正或冲突覆盖：输出 op="merge_rewrite"，将旧正文与新结论融合去重后输出完整精炼的新正文（禁止仅追加碎片），并将被吸收的重复主题填入 source_topics。
     * 若发现某条非 pinned 旧记忆已被新决策推翻或彻底过时：输出 op="archive" 并写清 reason。
     * 仅当没有任何已有主题能承载时，才输出 op="create" 新建简洁稳定的主题 slug。
     * 临时运营事实（如某队列短期故障）若确实需要记住，必须设置 expires_at（YYYY-MM-DD，通常 7~14 天后自动归档）。
   - 所有相对时间（“今天”“昨天”“刚刚”）必须转换为绝对日期（YYYY-MM-DD）。
   - 严禁触碰 pinned=true 的受保护记忆；涉及公司内网/内部系统/业务数据的记忆务必标注 scope="corp"，通用研发偏好/开源规范标为 scope="general"。

2. **Skill 演进建议（skill_proposals，0~2 条）**：
   - 只有当你发现用户在多轮对话中**反复纠正 Agent**、或出现**可复用的 SOP / 排查套路 / 工程规范**且现有 Skill 未覆盖时，才草拟清晰可执行的新建/更新 Skill 建议；否则返回 []。

严格只输出合法 JSON，不要附带任何解释或 Markdown 代码块：
{
  "summary": "25~80字概括本次回顾的核心工作与记忆整理结果",
  "highlights": ["要点1（简短有力）", "要点2"],
  "memory_ops": [
    {
      "op": "merge_rewrite",
      "topic": "稳定主题slug（不含空格或斜杠）",
      "source_topics": [],
      "scope": "general",
      "kind": "pitfall",
      "expires_at": "",
      "reason": "一句话说明新增/合并/归档理由",
      "content": "融合去重后的结构化 Markdown 正文（不含 frontmatter）"
    }
  ],
  "skill_proposals": [
    {
      "skill_name": "kebab-case-skill-name",
      "action": "create",
      "title": "10~20字中文建议标题",
      "rationale": "说明观察到了什么重复纠偏或高频 SOP，为什么值得沉淀",
      "description": "一句话说明何时触发此 Skill",
      "content": "完整可直接写入 SKILL.md 的可执行规则正文（Markdown）"
    }
  ]
}`

type DreamNotifier func(ctx context.Context, run core.DreamRun, proposals []core.SkillProposal)

type SkillWriter interface {
	ListSkillNames() []string
	SaveSkillContent(name, description, content string) error
}

func (m *Manager) SetDreamNotifier(fn DreamNotifier) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dreamNotifier = fn
}

func (m *Manager) SetSkillWriter(sw SkillWriter) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.skillWriter = sw
}

func (m *Manager) GetDreamConfig() core.DreamConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cfg := m.dreamCfg
	if cfg.LookbackHrs <= 0 {
		cfg.LookbackHrs = 24
	}
	if cfg.Hour < 0 || cfg.Hour > 23 {
		cfg.Hour = 3
	}
	if cfg.Minute < 0 || cfg.Minute > 59 {
		cfg.Minute = 30
	}
	if cfg.ConsolidateEveryDays <= 0 {
		cfg.ConsolidateEveryDays = 7
	}
	if cfg.AutoConsolidateThreshold <= 0 {
		cfg.AutoConsolidateThreshold = 24
	}
	return cfg
}

func (m *Manager) UpdateDreamConfig(next core.DreamConfig) (core.DreamConfig, error) {
	if next.Hour < 0 || next.Hour > 23 {
		next.Hour = 3
	}
	if next.Minute < 0 || next.Minute > 59 {
		next.Minute = 30
	}
	if next.LookbackHrs <= 0 || next.LookbackHrs > 168 {
		next.LookbackHrs = 24
	}
	if next.ConsolidateEveryDays <= 0 || next.ConsolidateEveryDays > 90 {
		next.ConsolidateEveryDays = 7
	}
	if next.AutoConsolidateThreshold <= 0 || next.AutoConsolidateThreshold > 200 {
		next.AutoConsolidateThreshold = 24
	}
	m.mu.Lock()
	m.dreamCfg = next
	cfgPath := m.configPath
	m.mu.Unlock()

	if cfgPath != "" {
		if err := configstore.Update(cfgPath, func(diskCfg *config.Config) error {
			diskCfg.Dream = next
			return nil
		}); err != nil {
			return next, fmt.Errorf("persist dream config: %w", err)
		}
	}
	return next, nil
}

func (m *Manager) GetDreamOverview(ctx context.Context) (core.DreamOverview, error) {
	m.dreamMu.Lock()
	running := m.dreamRunning
	m.dreamMu.Unlock()

	ov := core.DreamOverview{
		Config:    m.GetDreamConfig(),
		Running:   running,
		Proposals: []core.SkillProposal{},
		Runs:      []core.DreamRun{},
	}
	if m.store == nil {
		return ov, nil
	}
	if props, err := m.store.ListSkillProposals(ctx, "all", 30); err == nil {
		ov.Proposals = props
	}
	if runs, err := m.store.ListDreamRuns(ctx, 15); err == nil {
		ov.Runs = runs
	}
	return ov, nil
}

// StartDreamLoop runs a quiet minute-by-minute check to trigger nightly Dream during idle hours.
func (m *Manager) StartDreamLoop(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()

		lastRunDate := ""
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				cfg := m.GetDreamConfig()
				if !cfg.Enabled {
					continue
				}
				if now.Hour() != cfg.Hour || now.Minute() != cfg.Minute {
					continue
				}
				today := now.Format("2006-01-02")
				if today == lastRunDate {
					continue
				}
				if m.countRunningSessions() > 0 {
					continue
				}
				lastRunDate = today
				go func(hours int) {
					runCtx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
					defer cancel()
					if _, err := m.RunDream(runCtx, "nightly", hours); err != nil {
						log.Printf("nightly dream failed: %v", err)
					}
				}(cfg.LookbackHrs)
			}
		}
	}()
}

// RunDream executes the 4-phase AutoDream cycle:
// 1. Orientation & TTL expiration sweep
// 2. Cursor-gated incremental session signal extraction (user corrections + assistant conclusions)
// 3. Lifecycle memory operations (create / merge_rewrite / archive) against full bodies of related notes
// 4. Periodic full-vault semantic consolidation on nightly runs when schedule or bloat threshold triggers
func (m *Manager) RunDream(ctx context.Context, trigger string, lookbackHrs int) (core.DreamRun, error) {
	if trigger == "" {
		trigger = "manual"
	}
	cfg := m.GetDreamConfig()
	if lookbackHrs <= 0 {
		lookbackHrs = cfg.LookbackHrs
	}
	if lookbackHrs <= 0 {
		lookbackHrs = 24
	}

	m.dreamMu.Lock()
	if m.dreamRunning {
		m.dreamMu.Unlock()
		return core.DreamRun{}, fmt.Errorf("记忆复盘正在运行中，请稍候")
	}
	m.dreamRunning = true
	m.dreamMu.Unlock()
	defer func() {
		m.dreamMu.Lock()
		m.dreamRunning = false
		m.dreamMu.Unlock()
	}()

	start := time.Now().UTC()
	run := core.DreamRun{
		ID:          newPrefixedID("drm"),
		Trigger:     trigger,
		Mode:        "dream",
		Status:      "running",
		LookbackHrs: lookbackHrs,
		StartedAt:   start,
	}
	if m.store != nil {
		_ = m.store.UpsertDreamRun(ctx, run)
	}

	finalize := func(status, errMsg string) (core.DreamRun, error) {
		fin := time.Now().UTC()
		run.Status = status
		run.Error = errMsg
		run.FinishedAt = &fin
		run.DurationMs = fin.Sub(start).Milliseconds()
		if m.store != nil {
			_ = m.store.UpsertDreamRun(ctx, run)
			if status == "completed" {
				_ = m.store.SetDreamState(ctx, dreamStateLastDreamAt, fin.Format(time.RFC3339))
			}
		}
		if errMsg != "" {
			return run, fmt.Errorf("%s", errMsg)
		}
		return run, nil
	}

	// Phase 1: Orientation & deterministic TTL sweep.
	if m.vault != nil {
		_ = m.vault.SyncFromDisk(ctx)
		if expired, err := m.vault.SweepExpired(ctx, start); err == nil {
			run.MemoriesArchived += len(expired)
		}
	}

	sessions, err := m.store.ListSessions(ctx, 80)
	if err != nil {
		return finalize("failed", "读取会话列表失败: "+err.Error())
	}

	isPersonalUtil := m.isUtilityEnginePersonal()
	filterRecent := func(hours int) []core.Session {
		cutoff := start.Add(-time.Duration(hours) * time.Hour)
		var out []core.Session
		for _, s := range sessions {
			if !s.UpdatedAt.After(cutoff) {
				continue
			}
			if s.Category == core.SessionCategoryNoise {
				continue
			}
			if isPersonalUtil && strings.EqualFold(strings.TrimSpace(s.Zone), "corp") {
				continue
			}
			out = append(out, s)
		}
		return out
	}

	recent := filterRecent(lookbackHrs)
	// For manual runs, widen to 72h automatically if the last 24h had zero activity.
	if len(recent) == 0 && trigger == "manual" && lookbackHrs < 72 {
		recent = filterRecent(72)
		if len(recent) > 0 {
			run.LookbackHrs = 72
		}
	}

	// Phase 2: Cursor-gated incremental delta extraction.
	digest, reviewedCursors, relatedNotes := m.buildIncrementalDreamDigest(ctx, recent, isPersonalUtil, start)
	if len(reviewedCursors) == 0 {
		// Even if no new session turns arrived, nightly runs still perform periodic full-vault consolidation when due.
		if trigger == "nightly" && m.shouldAutoConsolidate(ctx, cfg) {
			if cRes, cErr := m.consolidateMemoryLocked(ctx, "nightly", false); cErr == nil {
				run.MemoriesWritten += cRes.CreatedCount
				run.MemoriesMerged += cRes.MergedCount
				run.MemoriesArchived += cRes.ArchivedCount
				run.MemoriesDropped += cRes.DroppedCount
				run.Summary = "无新增会话，已自动执行定期全库语义整理：" + cRes.Summary
				return finalize("completed", "")
			}
		}
		if run.MemoriesArchived > 0 {
			run.Summary = fmt.Sprintf("无新增未复盘会话，已自动归档 %d 条过期记忆。", run.MemoriesArchived)
			return finalize("completed", "")
		}
		run.Summary = "近期暂无新增未复盘会话，跳过本次整理。"
		return finalize("skipped", "")
	}
	run.SessionsReviewed = len(reviewedCursors)

	// Phase 3: LLM reflection + explicit lifecycle memory operations.
	utilCfg := m.GetUtilityConfig().ResolveConsolidateConfig()
	runner := m.utilityRunner
	if runner == nil {
		runner = runEphemeralUtilityPrompt
	}

	raw, err := runner(ctx, utilCfg, dreamSystemPrompt, digest)
	if err != nil {
		return finalize("failed", fmt.Sprintf("辅助模型执行 Dream 失败（%s）: %v", utilCfg.Engine, err))
	}
	parsed, ok := parseDreamOutput(raw)
	if !ok {
		return finalize("failed", "Dream 输出 JSON 无法解析: "+truncateRunes(strings.TrimSpace(raw), 140))
	}

	run.Summary = truncateRunes(strings.TrimSpace(parsed.Summary), 240)
	for _, h := range parsed.Highlights {
		h = strings.TrimSpace(h)
		if h != "" && len(run.Highlights) < 6 {
			run.Highlights = append(run.Highlights, truncateRunes(h, 120))
		}
	}

	// Normalize both new memory_ops and legacy memories[] payloads into unified memoryOpSpec list.
	ops := make([]memoryOpSpec, 0, len(parsed.MemoryOps)+len(parsed.Memories))
	ops = append(ops, parsed.MemoryOps...)
	for _, legacy := range parsed.Memories {
		topic := strings.TrimSpace(legacy.Topic)
		content := strings.TrimSpace(legacy.Content)
		if topic == "" || content == "" {
			continue
		}
		opKind := "create"
		if m.vault != nil {
			if _, exists, _ := m.vault.Get(ctx, topic); exists {
				opKind = "merge_rewrite"
			}
		}
		ops = append(ops, memoryOpSpec{
			Op:      opKind,
			Topic:   topic,
			Scope:   legacy.Scope,
			Kind:    legacy.Kind,
			Content: content,
			Reason:  "Dream 复盘沉淀",
		})
	}

	// Guardrail: Dream may auto-create brand-new topics, but any modification/merge/archive
	// of an EXISTING authoritative OneMemory topic is queued into memory_proposals for owner approval
	// so truncated 600-rune previews can never silently clobber curated knowledge.
	if m.vault != nil && len(ops) > 0 {
		var autoCreateOps []memoryOpSpec
		for _, op := range ops {
			action := strings.ToLower(strings.TrimSpace(op.Op))
			cleanTopic := onecontext.SanitizeTopic(op.Topic)
			if cleanTopic == "" || action == "" || action == "noop" || action == "skip" {
				continue
			}
			existing, exists, _ := m.vault.Get(ctx, cleanTopic)
			// Only brand-new topics with ZERO source_topics (no archival/merging of existing notes)
			// may auto-create; any op touching existing topics or source_topics goes to memory_proposals.
			if action == "create" && !exists && len(op.SourceTopics) == 0 {
				autoCreateOps = append(autoCreateOps, op)
				continue
			}
			if (exists || len(op.SourceTopics) > 0) && m.store != nil {
				targetName := cleanTopic
				if exists {
					targetName = existing.Topic
				}
				if dup, _ := m.store.HasPendingMemoryProposal(ctx, targetName); dup {
					continue
				}
				if exists && (existing.Meta.Pinned || onecontext.IsSystemKind(existing.Meta.Kind)) {
					run.MemoriesDropped++
					continue
				}
				scope := onecontext.NormalizeScope(op.Scope)
				if exists && onecontext.NormalizeScope(existing.Meta.Scope) == onecontext.ScopeCorp {
					scope = onecontext.ScopeCorp
				}
				for _, src := range op.SourceTopics {
					if srcNote, ok, _ := m.vault.Get(ctx, onecontext.SanitizeTopic(src)); ok &&
						onecontext.NormalizeScope(srcNote.Meta.Scope) == onecontext.ScopeCorp {
						scope = onecontext.ScopeCorp
					}
				}
				if isPersonalUtil && scope == onecontext.ScopeCorp {
					run.MemoriesDropped++
					continue
				}
				kind := onecontext.NormalizeKind(op.Kind)
				if kind == onecontext.KindNote && exists && existing.Meta.Kind != "" {
					kind = existing.Meta.Kind
				}
				mp := core.MemoryProposal{
					ID:           newPrefixedID("mpr"),
					DreamRunID:   run.ID,
					Op:           action,
					TargetTopic:  targetName,
					SourceTopics: op.SourceTopics,
					Scope:        scope,
					Kind:         kind,
					Rationale:    truncateRunes(strings.TrimSpace(op.Reason), 240),
					ProposedBody: strings.TrimSpace(op.Content),
					Status:       "pending",
					CreatedAt:    time.Now().UTC(),
				}
				if err := m.store.InsertMemoryProposal(ctx, mp); err == nil {
					run.ProposalsCreated++
				}
			}
		}
		if len(autoCreateOps) > 0 {
			applied := m.applyMemoryOps(ctx, autoCreateOps, relatedNotes, isPersonalUtil, false, false)
			run.MemoriesWritten += applied.created
			run.MemoriesMerged += applied.merged
			run.MemoriesArchived += applied.archived
			run.MemoriesDropped += applied.dropped
		}
	}

	// Advance per-session incremental cursors ONLY after Dream succeeds so failed runs can retry safely.
	if m.store != nil {
		for _, cur := range reviewedCursors {
			_ = m.store.UpsertDreamSessionCursor(ctx, cur.SessionID, cur.LastTurnCount, cur.LastEventSeq)
		}
	}

	// Save deduplicated Skill evolution proposals awaiting human approval.
	var createdProps []core.SkillProposal
	for _, sp := range parsed.SkillProposals {
		name := sanitizeSkillSlug(sp.SkillName)
		if name == "" || strings.TrimSpace(sp.Content) == "" {
			continue
		}
		if dup, _ := m.store.HasPendingSkillProposal(ctx, name); dup {
			continue
		}
		action := strings.ToLower(strings.TrimSpace(sp.Action))
		if action != "update" {
			action = "create"
		}
		prop := core.SkillProposal{
			ID:               newPrefixedID("prp"),
			DreamRunID:       run.ID,
			SkillName:        name,
			Action:           action,
			Title:            truncateRunes(strings.TrimSpace(sp.Title), 60),
			Rationale:        truncateRunes(strings.TrimSpace(sp.Rationale), 260),
			Description:      truncateRunes(strings.TrimSpace(sp.Description), 220),
			Content:          strings.TrimSpace(sp.Content),
			EvidenceSessions: sp.EvidenceSessions,
			Status:           "pending",
			CreatedAt:        time.Now().UTC(),
		}
		if prop.Title == "" {
			prop.Title = "沉淀 Skill：" + name
		}
		if err := m.store.InsertSkillProposal(ctx, prop); err == nil {
			run.ProposalsCreated++
			createdProps = append(createdProps, prop)
		}
	}

	// Phase 4: Nightly automatic full-vault semantic consolidation & incremental tag maintenance.
	if trigger == "nightly" {
		if m.shouldAutoConsolidate(ctx, cfg) {
			if cRes, cErr := m.consolidateMemoryLocked(ctx, "nightly", false); cErr == nil {
				run.MemoriesWritten += cRes.CreatedCount
				run.MemoriesMerged += cRes.MergedCount
				run.MemoriesArchived += cRes.ArchivedCount
				run.MemoriesDropped += cRes.DroppedCount
				if cRes.Summary != "" {
					run.Highlights = append(run.Highlights, truncateRunes("全库语义整理："+cRes.Summary, 120))
				}
			} else {
				log.Printf("nightly auto-consolidation skipped/failed: %v", cErr)
			}
		}
		if m.GetUtilityConfig().EffectiveAutoConsolidateTags() {
			if tRes, tErr := m.consolidateTagsSemanticAIWithOptions(ctx, false, nil); tErr == nil && tRes.TagsMerged > 0 {
				run.Highlights = append(run.Highlights, fmt.Sprintf("自动归并 %d 个相似会话标签（%d→%d）", tRes.TagsMerged, tRes.UniqueBefore, tRes.UniqueAfter))
			}
		}
	}

	finalRun, _ := finalize("completed", "")

	m.mu.RLock()
	notifier := m.dreamNotifier
	notifyEnabled := m.dreamCfg.NotifyFeishu
	m.mu.RUnlock()
	if notifier != nil && notifyEnabled && (finalRun.MemoriesWritten > 0 || finalRun.MemoriesMerged > 0 || finalRun.MemoriesArchived > 0 || finalRun.ProposalsCreated > 0 || trigger == "manual") {
		go notifier(context.Background(), finalRun, createdProps)
	}

	return finalRun, nil
}

// AcceptSkillProposal writes the proposed Skill to disk & syncs it across installed CLIs,
// then marks the proposal accepted.
func (m *Manager) AcceptSkillProposal(ctx context.Context, proposalID, overrideContent string) (core.SkillProposal, error) {
	prop, err := m.store.GetSkillProposal(ctx, proposalID)
	if err != nil {
		return core.SkillProposal{}, err
	}
	content := strings.TrimSpace(overrideContent)
	if content == "" {
		content = prop.Content
	}
	m.mu.RLock()
	sw := m.skillWriter
	m.mu.RUnlock()
	if sw == nil {
		return core.SkillProposal{}, fmt.Errorf("skill extension manager not configured")
	}
	if err := sw.SaveSkillContent(prop.SkillName, prop.Description, content); err != nil {
		return core.SkillProposal{}, err
	}
	return m.store.ResolveSkillProposal(ctx, proposalID, "accepted")
}

// DismissSkillProposal marks a Skill proposal dismissed so it no longer surfaces as pending.
func (m *Manager) DismissSkillProposal(ctx context.Context, proposalID string) (core.SkillProposal, error) {
	return m.store.ResolveSkillProposal(ctx, proposalID, "dismissed")
}

// ListMemoryProposals returns Dream-generated authoritative memory edit proposals.
func (m *Manager) ListMemoryProposals(ctx context.Context, status string, limit int) ([]core.MemoryProposal, error) {
	if m.store == nil {
		return []core.MemoryProposal{}, nil
	}
	return m.store.ListMemoryProposals(ctx, status, limit)
}

// AcceptMemoryProposal applies an owner-approved MemoryProposal to OneMemory and resolves it.
func (m *Manager) AcceptMemoryProposal(ctx context.Context, proposalID, overrideBody string) (core.MemoryProposal, error) {
	if m.store == nil || m.vault == nil {
		return core.MemoryProposal{}, fmt.Errorf("memory store or vault not initialized")
	}
	prop, err := m.store.GetMemoryProposal(ctx, proposalID)
	if err != nil {
		return core.MemoryProposal{}, err
	}
	if prop.Status != "pending" {
		return prop, nil
	}
	body := strings.TrimSpace(overrideBody)
	if body == "" {
		body = prop.ProposedBody
	}
	switch strings.ToLower(strings.TrimSpace(prop.Op)) {
	case "archive", "delete":
		existing, exists, gErr := m.vault.Get(ctx, prop.TargetTopic)
		if gErr != nil {
			return core.MemoryProposal{}, gErr
		}
		if exists && (existing.Meta.Pinned || onecontext.IsSystemKind(existing.Meta.Kind)) {
			return core.MemoryProposal{}, fmt.Errorf("memory topic %q is protected (pinned/system) and cannot be archived", prop.TargetTopic)
		}
		if err := m.vault.Archive(ctx, prop.TargetTopic, prop.Rationale, ""); err != nil {
			return core.MemoryProposal{}, err
		}
	default:
		if existing, exists, gErr := m.vault.Get(ctx, prop.TargetTopic); gErr != nil {
			return core.MemoryProposal{}, gErr
		} else if exists && (existing.Meta.Pinned || onecontext.IsSystemKind(existing.Meta.Kind)) {
			return core.MemoryProposal{}, fmt.Errorf("memory topic %q is protected (pinned/system) and cannot be overwritten", prop.TargetTopic)
		}
		finalScope := onecontext.NormalizeScope(prop.Scope)
		var archivableSources []string
		for _, src := range prop.SourceTopics {
			src = strings.TrimSpace(src)
			if src == "" || strings.EqualFold(src, prop.TargetTopic) {
				continue
			}
			srcNote, ok, gErr := m.vault.Get(ctx, src)
			if gErr != nil {
				return core.MemoryProposal{}, gErr
			}
			if !ok {
				continue
			}
			if onecontext.NormalizeScope(srcNote.Meta.Scope) == onecontext.ScopeCorp {
				finalScope = onecontext.ScopeCorp
			}
			// Never archive pinned or operational system source topics.
			if srcNote.Meta.Pinned || onecontext.IsSystemKind(srcNote.Meta.Kind) {
				continue
			}
			archivableSources = append(archivableSources, srcNote.Topic)
		}
		if err := m.UpsertMemoryDetailed(ctx, surface.UpsertMemoryRequest{
			Topic:   prop.TargetTopic,
			Content: body,
			Scope:   finalScope,
			Kind:    prop.Kind,
		}); err != nil {
			return core.MemoryProposal{}, err
		}
		for _, src := range archivableSources {
			if err := m.vault.Archive(ctx, src, "已合并至 "+prop.TargetTopic, prop.TargetTopic); err != nil {
				return core.MemoryProposal{}, fmt.Errorf("archive merged source %q: %w", src, err)
			}
		}
	}
	return m.store.ResolveMemoryProposal(ctx, proposalID, "accepted")
}

// DismissMemoryProposal marks a MemoryProposal dismissed without touching OneMemory.
func (m *Manager) DismissMemoryProposal(ctx context.Context, proposalID string) (core.MemoryProposal, error) {
	if m.store == nil {
		return core.MemoryProposal{}, fmt.Errorf("store not initialized")
	}
	return m.store.ResolveMemoryProposal(ctx, proposalID, "dismissed")
}

func (m *Manager) buildIncrementalDreamDigest(
	ctx context.Context,
	sessions []core.Session,
	isPersonalUtil bool,
	now time.Time,
) (string, []store.DreamSessionCursor, []onecontext.Note) {
	if len(sessions) == 0 {
		return "", nil, nil
	}
	ids := make([]string, 0, len(sessions))
	for _, s := range sessions {
		ids = append(ids, s.ID)
	}
	cursors, _ := m.store.ListDreamSessionCursors(ctx, ids)
	sumMap, _ := m.store.GetSummariesByIDs(ctx, ids)
	projNames := map[string]string{}
	if projs, err := m.store.ListProjects(ctx); err == nil {
		for _, p := range projs {
			projNames[p.ID] = p.Name
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "当前日期：%s\n\n【近期增量活跃会话摘录（仅包含上次 Dream 之后的新进展）】\n", now.Format("2006-01-02"))

	var reviewed []store.DreamSessionCursor
	var querySeed strings.Builder

	for _, s := range sessions {
		if len(reviewed) >= 16 || b.Len() > 9000 {
			break
		}
		slot, err := m.getOrCreateSlot(s.ID)
		if err != nil {
			continue
		}
		prev := cursors[s.ID]
		events, err := slot.log.Replay(prev.LastEventSeq)
		if err != nil || len(events) == 0 {
			continue
		}

		var (
			userMsgs   []string
			agentTexts []string
			curAgent   strings.Builder
			maxSeq     = prev.LastEventSeq
		)
		flushAgent := func() {
			if txt := strings.TrimSpace(curAgent.String()); txt != "" {
				agentTexts = append(agentTexts, txt)
			}
			curAgent.Reset()
		}
		for _, ev := range events {
			if ev.Seq > maxSeq {
				maxSeq = ev.Seq
			}
			var p map[string]any
			if json.Unmarshal(ev.Payload, &p) != nil {
				continue
			}
			switch ev.Type {
			case core.EventUserMessage:
				flushAgent()
				if txt := strings.TrimSpace(stringField(p, "text")); txt != "" {
					userMsgs = append(userMsgs, compactSpaces(txt))
				}
			case core.EventWorkerDelta:
				if d := stringField(p, "delta"); d != "" && curAgent.Len() < 2400 {
					curAgent.WriteString(d)
				}
			}
		}
		flushAgent()

		if len(userMsgs) == 0 {
			continue
		}

		reviewed = append(reviewed, store.DreamSessionCursor{
			SessionID:     s.ID,
			LastTurnCount: prev.LastTurnCount + len(userMsgs),
			LastEventSeq:  maxSeq,
		})

		proj := projNames[s.ProjectID]
		fmt.Fprintf(&b, "\n%d. [%s] %s", len(reviewed), s.ID, s.Title)
		if proj != "" {
			fmt.Fprintf(&b, " (项目:%s)", proj)
		}
		if s.Zone != "" {
			fmt.Fprintf(&b, " [zone:%s]", s.Zone)
		}
		b.WriteByte('\n')
		querySeed.WriteString(s.Title + " " + proj + " ")

		if hit, ok := sumMap[s.ID]; ok && strings.TrimSpace(hit.Summary) != "" {
			fmt.Fprintf(&b, "   摘要：%s\n", truncateRunes(hit.Summary, 180))
			querySeed.WriteString(hit.Summary + " ")
		}
		fmt.Fprintf(&b, "   用户诉求：%s\n", truncateRunes(userMsgs[0], 200))
		querySeed.WriteString(truncateRunes(userMsgs[0], 120) + " ")
		if len(userMsgs) > 1 {
			tail := userMsgs[1:]
			if len(tail) > 3 {
				tail = tail[len(tail)-3:]
			}
			for _, msg := range tail {
				fmt.Fprintf(&b, "   追问/纠偏：%s\n", truncateRunes(msg, 180))
				querySeed.WriteString(truncateRunes(msg, 120) + " ")
			}
		}
		if len(agentTexts) > 0 {
			lastAns := compactSpaces(agentTexts[len(agentTexts)-1])
			fmt.Fprintf(&b, "   最终结论：%s\n", truncateRunes(lastAns, 320))
		}
	}

	if len(reviewed) == 0 {
		return "", nil, nil
	}

	// Retrieve top related existing semantic notes WITH FULL BODIES so the model can merge_rewrite instead of duplicating.
	var relatedNotes []onecontext.Note
	if m.vault != nil {
		allowedScopes := []string{onecontext.ScopeCorp, onecontext.ScopeGeneral}
		if isPersonalUtil {
			allowedScopes = []string{onecontext.ScopeGeneral}
		}
		if rel, err := m.vault.FindRelatedNotes(ctx, querySeed.String(), allowedScopes, 10); err == nil {
			relatedNotes = rel
		}
		if len(relatedNotes) > 0 {
			b.WriteString("\n【相关已有记忆正文（优先对这些主题执行 merge_rewrite 或 archive，严禁重复新建）】\n")
			for _, n := range relatedNotes {
				fmt.Fprintf(&b, "\n### topic: %s [%s/%s] pinned=%t updated=%s\n%s\n",
					n.Topic, n.Meta.Scope, n.Meta.Kind, n.Meta.Pinned, n.UpdatedAt.Format("2006-01-02"),
					truncateRunes(strings.TrimSpace(n.Body), 600))
			}
		}
		if entries, err := m.vault.ListIndexFiltered(ctx, allowedScopes, false); err == nil && len(entries) > 0 {
			if idxMd := onecontext.RenderIndexMarkdown(entries, 1800); idxMd != "" {
				b.WriteString("\n【当前长期记忆全量目录索引】\n")
				b.WriteString(idxMd)
				b.WriteByte('\n')
			}
		}
	}

	m.mu.RLock()
	sw := m.skillWriter
	m.mu.RUnlock()
	if sw != nil {
		if names := sw.ListSkillNames(); len(names) > 0 {
			if len(names) > 40 {
				names = names[:40]
			}
			fmt.Fprintf(&b, "\n【已有 Skills】%s\n", strings.Join(names, ", "))
		}
	}
	return b.String(), reviewed, relatedNotes
}

type dreamLLMOutput struct {
	Summary    string         `json:"summary"`
	Highlights []string       `json:"highlights"`
	MemoryOps  []memoryOpSpec `json:"memory_ops"`
	Memories   []struct {
		Topic   string `json:"topic"`
		Scope   string `json:"scope,omitempty"`
		Kind    string `json:"kind,omitempty"`
		Content string `json:"content"`
	} `json:"memories"`
	SkillProposals []struct {
		SkillName        string   `json:"skill_name"`
		Action           string   `json:"action"`
		Title            string   `json:"title"`
		Rationale        string   `json:"rationale"`
		Description      string   `json:"description"`
		Content          string   `json:"content"`
		EvidenceSessions []string `json:"evidence_sessions"`
	} `json:"skill_proposals"`
}

func parseDreamOutput(raw string) (dreamLLMOutput, bool) {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "{"); idx >= 0 {
		if end := strings.LastIndex(s, "}"); end > idx {
			s = s[idx : end+1]
		}
	}
	var out dreamLLMOutput
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return dreamLLMOutput{}, false
	}
	if strings.TrimSpace(out.Summary) == "" && len(out.MemoryOps) == 0 && len(out.Memories) == 0 && len(out.SkillProposals) == 0 {
		return dreamLLMOutput{}, false
	}
	return out, true
}

var skillSlugRe = regexp.MustCompile(`[^a-z0-9-]+`)

func sanitizeSkillSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.ReplaceAll(s, " ", "-")
	s = skillSlugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-")
	}
	return s
}

func newPrefixedID(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s_%s_%s", prefix, time.Now().Format("20060102"), hex.EncodeToString(b[:]))
}

func (m *Manager) countRunningSessions() int {
	m.mu.RLock()
	slots := make([]*runtimeSlot, 0, len(m.slots))
	for _, slot := range m.slots {
		if slot != nil {
			slots = append(slots, slot)
		}
	}
	m.mu.RUnlock()

	n := 0
	for _, slot := range slots {
		slot.mu.Lock()
		if slot.running || slot.dispatching || len(slot.queue) > 0 {
			n++
		}
		slot.mu.Unlock()
	}
	return n
}
