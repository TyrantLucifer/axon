package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/onecontext"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/surface"
)

const (
	dreamStateLastDreamAt        = "last_dream_at"
	dreamStateLastConsolidatedAt = "last_consolidated_at"
)

const memoryConsolidateSystemPrompt = `你是个人 AI 研发中枢 Axon 的「OneMemory 语义记忆整理引擎」（参考 Anthropic Claude AutoDream 与 OpenAI Dreaming 记忆整合架构）。
你的任务是审查现有长期记忆库中的全部活跃条目，执行**语义聚类合并、冲突消解、去重浓缩与过期淘汰**，把碎片化/冗余的笔记重构为高信噪比、按主题组织的活文档（Living Documents）。

核心整理原则（务必严格遵守）：
1. **合并同主题碎片与版本流水账**：
   - 多个按版本号命名的发版/修复战报（如 rsi-*-v1-0-xx、axon_*_v1_0_*）应按技术域归并成 2~4 份清晰的长期活文档（例如 axon-runtime-and-acp-pitfalls、axon-web-ui-and-feishu-pitfalls、axon-release-and-upgrade-guardrails），只保留**跨会话长期成立的根因模式与防复发规则**，剥离一次性 MR 号、commit SHA、测试通过计数、流水线 ID 等时效细节（这些在 CHANGELOG/git 中已有记录）。
   - 高度重叠的同域笔记（如「xxx排障要点」与「xxx排障要点补充」）必须合并成 1 份权威、无重复的文档，并通过 source_topics 归档被吸收的旧主题。
2. **新事实覆盖旧冲突 & 相对时间绝对化**：
   - 若两条记忆存在矛盾，以更新（updated_at 更晚）的结论为准，重写为一致的当前事实；把“昨天”“最近”“这次”改写为明确的绝对日期（YYYY-MM-DD）或去掉时间废话。
3. **淘汰一次性噪声（archive）**：
   - 一次性临时故障、已结束的临时排期或无长期复用价值的零散记录，直接输出 op="archive" 移入归档（可随时恢复）。
4. **绝不丢失高价值规则与用户偏好**：
   - 用户明确表达的协作风格、红线规范、环境排障避坑、核心架构约束必须完整保留且精炼可读。
   - 标记为 pinned=true 的受保护记忆严禁归档或覆盖。
5. **合规作用域严格只升不降**：
   - 合并多个 source_topics 时，只要其中任意一条为 scope="corp"，合并后的目标主题必须为 scope="corp"；仅当全部来源均为 general 时才可标为 general。
6. **主题命名规范**：
   - 使用简洁稳定的主题 slug（不含版本号 v1-0-x、不含空格或斜杠），kind 从 rule|decision|pitfall|preference|note 中精准选择。
   - 合并后每份活文档结构清晰（短小分组列表），单篇尽量控制在 400~1500 字以内，高信噪比、拒绝冗余废话。

严格只输出合法 JSON，不要附带任何解释或 Markdown 代码块：
{
  "summary": "20~80字总结本次整合合并了哪些主题、归档了哪些冗余/过期笔记",
  "actions": [
    {
      "op": "merge_rewrite",
      "topic": "合并后的权威主题slug",
      "source_topics": ["被合并吸收并归档的旧主题1", "旧主题2"],
      "scope": "corp",
      "kind": "pitfall",
      "expires_at": "",
      "reason": "一句话说明合并依据",
      "content": "整合去重后的完整 Markdown 正文（不含 YAML frontmatter）"
    },
    {
      "op": "archive",
      "topic": "待归档的过时或一次性主题slug",
      "reason": "一句话说明归档原因"
    }
  ]
}`

// MemoryOp represents a single atomic lifecycle operation produced by Dream or Consolidator.
type memoryOpSpec struct {
	Op           string   `json:"op"` // "create" | "merge_rewrite" | "update" | "archive" | "noop"
	Topic        string   `json:"topic"`
	SourceTopics []string `json:"source_topics,omitempty"`
	Scope        string   `json:"scope,omitempty"`
	Kind         string   `json:"kind,omitempty"`
	ExpiresAt    string   `json:"expires_at,omitempty"`
	Content      string   `json:"content,omitempty"`
	Reason       string   `json:"reason,omitempty"`
}

type consolidationLLMOutput struct {
	Summary string         `json:"summary"`
	Actions []memoryOpSpec `json:"actions"`
}

// isUtilityEnginePersonal checks whether the configured utility LLM belongs to the personal/external tier.
func (m *Manager) isUtilityEnginePersonal() bool {
	cfg := m.GetUtilityConfig()
	policy := m.GetRoutingPolicy()
	if policy.EngineTrustTier(cfg.Engine) == routing.TrustTierPersonal {
		return true
	}
	consCfg := cfg.ResolveConsolidateConfig()
	return policy.EngineTrustTier(consCfg.Engine) == routing.TrustTierPersonal
}

// buildMemoryIndexContext builds a compact (<1.4KB) Progressive Disclosure JIT memory catalog
// strictly intersecting the session compliance zone with the active worker's trust tier so
// personal workers NEVER receive corp-scoped memory titles or summaries.
func (m *Manager) buildMemoryIndexContext(ctx context.Context, sess core.Session) string {
	if m.vault == nil {
		return ""
	}
	allowedScopes := onecontext.AllowedScopesForZone(sess.Zone)
	workerName := strings.TrimSpace(sess.ActiveWorker.AdapterName)
	if workerName == "" {
		workerName = m.DefaultWorkerName()
	}
	if m.GetRoutingPolicy().EngineTrustTier(workerName) == routing.TrustTierPersonal {
		allowedScopes = []string{onecontext.ScopeGeneral}
	}
	entries, err := m.vault.ListIndexFiltered(ctx, allowedScopes, false)
	if err != nil || len(entries) == 0 {
		return ""
	}
	rendered := onecontext.RenderIndexMarkdown(entries, onecontext.DefaultIndexBudgetBytes)
	if rendered == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("# OneMemory 长期记忆索引（Progressive Disclosure · 按需读取）\n")
	b.WriteString("以下为当前合规分区可见的长期记忆轻量目录。遇到相关主题时请调用 `memory_get` 或 `memory_search` 读取全文；仅当发现跨会话长期有效的规范/偏好/避坑结论时，用 `memory_upsert` 更新对应主题活文档（严禁按版本号新建一次性变更日志）：\n")
	b.WriteString(rendered)
	return b.String()
}

// GetMemoryStats returns health & Progressive Disclosure budget metrics for OneMemory.
func (m *Manager) GetMemoryStats(ctx context.Context) core.MemoryStats {
	stats := core.MemoryStats{
		IndexBudgetBytes: onecontext.DefaultIndexBudgetBytes,
	}
	if m.vault != nil {
		if all, err := m.vault.ListActiveNotes(ctx, 500, true); err == nil {
			for _, n := range all {
				if onecontext.IsSystemKind(n.Meta.Kind) {
					stats.SystemCount++
				} else {
					stats.ActiveSemanticCount++
				}
			}
		}
		if archived, err := m.vault.ListArchivedNotes(ctx, 500); err == nil {
			stats.ArchivedCount = len(archived)
		}
		if entries, err := m.vault.ListIndexFiltered(ctx, []string{onecontext.ScopeCorp, onecontext.ScopeGeneral}, false); err == nil {
			rendered := onecontext.RenderIndexMarkdown(entries, onecontext.DefaultIndexBudgetBytes)
			stats.IndexBytes = len(rendered)
			if rendered != "" {
				stats.IndexEntryCount = len(strings.Split(rendered, "\n"))
			}
		}
	}
	if m.store != nil {
		stats.LastDreamAt, _ = m.store.GetDreamState(ctx, dreamStateLastDreamAt)
		stats.LastConsolidatedAt, _ = m.store.GetDreamState(ctx, dreamStateLastConsolidatedAt)
	}
	return stats
}

// ListMemoryDetailed lists memory notes with rich metadata filtered by view ("semantic"|"system"|"archived"|"all") and optional query.
func (m *Manager) ListMemoryDetailed(ctx context.Context, query, view string) ([]surface.MemoryNote, core.MemoryStats, error) {
	stats := m.GetMemoryStats(ctx)
	if m.vault == nil {
		return []surface.MemoryNote{}, stats, nil
	}
	view = strings.ToLower(strings.TrimSpace(view))
	if view == "" {
		view = "all"
	}
	query = strings.TrimSpace(query)

	var notes []onecontext.Note
	switch view {
	case "archived":
		var err error
		notes, err = m.vault.ListArchivedNotes(ctx, 200)
		if err != nil {
			return nil, stats, err
		}
		if query != "" {
			qLower := strings.ToLower(query)
			filtered := make([]onecontext.Note, 0, len(notes))
			for _, n := range notes {
				if strings.Contains(strings.ToLower(n.Topic+"\n"+n.Body+"\n"+n.Meta.ArchiveReason), qLower) {
					filtered = append(filtered, n)
				}
			}
			notes = filtered
		}
	default:
		if query != "" {
			hits, err := m.vault.Search(ctx, query, 100)
			if err != nil {
				return nil, stats, err
			}
			notes = make([]onecontext.Note, 0, len(hits))
			for _, h := range hits {
				meta, body := onecontext.ParseFrontmatter(h.Content)
				meta.Kind = onecontext.InferEffectiveKind(h.Topic, meta.Kind)
				if !matchesMemoryView(meta.Kind, view) {
					continue
				}
				notes = append(notes, onecontext.Note{
					Topic:     h.Topic,
					Content:   h.Content,
					Body:      body,
					Meta:      meta,
					Status:    onecontext.StatusActive,
					UpdatedAt: h.UpdatedAt,
				})
			}
		} else {
			includeSystem := view != "semantic"
			all, err := m.vault.ListActiveNotes(ctx, 200, includeSystem)
			if err != nil {
				return nil, stats, err
			}
			for _, n := range all {
				if matchesMemoryView(n.Meta.Kind, view) {
					notes = append(notes, n)
				}
			}
		}
	}

	out := make([]surface.MemoryNote, 0, len(notes))
	for _, n := range notes {
		out = append(out, toSurfaceMemoryNote(n))
	}
	return out, stats, nil
}

func matchesMemoryView(kind, view string) bool {
	isSys := onecontext.IsSystemKind(kind)
	switch view {
	case "semantic":
		return !isSys
	case "system":
		return isSys
	default:
		return true
	}
}

func toSurfaceMemoryNote(n onecontext.Note) surface.MemoryNote {
	return surface.MemoryNote{
		Topic:         n.Topic,
		Content:       n.Content,
		Body:          n.Body,
		Scope:         n.Meta.Scope,
		Kind:          n.Meta.Kind,
		Pinned:        n.Meta.Pinned,
		ExpiresAt:     n.Meta.ExpiresAt,
		SourceSession: n.Meta.SourceSession,
		Status:        n.Status,
		ArchivedAt:    n.Meta.ArchivedAt,
		ArchiveReason: n.Meta.ArchiveReason,
		SupersededBy:  n.Meta.SupersededBy,
		Supersedes:    n.Meta.Supersedes,
		UpdatedAt:     n.UpdatedAt.Format(time.RFC3339),
	}
}

// AppendMemory atomically appends a note block to an existing topic (preserving scope/kind and
// rejecting cross-scope downgrades) or creates a new topic if it does not yet exist.
func (m *Manager) AppendMemory(ctx context.Context, req surface.UpsertMemoryRequest) error {
	if m.vault == nil {
		return fmt.Errorf("onecontext vault not initialized")
	}
	topic := strings.TrimSpace(req.Topic)
	if topic == "" {
		return fmt.Errorf("topic is required")
	}
	_, err := m.vault.AppendNote(ctx, topic, req.Content, req.Scope, req.Kind, req.SourceSession)
	return err
}

// UpsertMemoryDetailed saves or updates a memory note with full structured metadata support.
func (m *Manager) UpsertMemoryDetailed(ctx context.Context, req surface.UpsertMemoryRequest) error {
	if m.vault == nil {
		return fmt.Errorf("onecontext vault not initialized")
	}
	topic := strings.TrimSpace(req.Topic)
	if topic == "" {
		return fmt.Errorf("topic is required")
	}
	// If no explicit structured fields were passed and content may carry raw frontmatter, preserve legacy behavior.
	hasExplicitMeta := strings.TrimSpace(req.Scope) != "" ||
		strings.TrimSpace(req.Kind) != "" ||
		req.Pinned != nil ||
		strings.TrimSpace(req.ExpiresAt) != "" ||
		req.ClearExpiry ||
		strings.TrimSpace(req.SourceSession) != ""

	if !hasExplicitMeta {
		_, err := m.vault.Upsert(ctx, topic, req.Content)
		return err
	}

	existingMeta, exists, metaErr := m.vault.GetTopicMeta(ctx, topic)
	if metaErr != nil {
		return fmt.Errorf("read existing memory metadata: %w", metaErr)
	}
	parsedMeta, body, explicitKeys := onecontext.ParseFrontmatterDetailed(req.Content)

	meta := parsedMeta
	if exists {
		// Preserve existing scope & kind whenever neither the request nor explicit frontmatter supplies them.
		if !explicitKeys["scope"] {
			meta.Scope = existingMeta.Scope
		}
		if !explicitKeys["kind"] {
			meta.Kind = existingMeta.Kind
		}
		if meta.SourceSession == "" {
			meta.SourceSession = existingMeta.SourceSession
		}
		if len(meta.Supersedes) == 0 {
			meta.Supersedes = existingMeta.Supersedes
		}
		if req.Pinned == nil && !explicitKeys["pinned"] {
			meta.Pinned = existingMeta.Pinned
		}
		if req.ExpiresAt == "" && !req.ClearExpiry && !explicitKeys["expires_at"] {
			meta.ExpiresAt = existingMeta.ExpiresAt
		}
		if !explicitKeys["aliases"] && len(meta.Aliases) == 0 {
			meta.Aliases = existingMeta.Aliases
		}
		if !explicitKeys["injection"] {
			meta.Injection = existingMeta.Injection
		}
		if !explicitKeys["audience"] {
			meta.Audience = existingMeta.Audience
		}
	}
	if strings.TrimSpace(req.Scope) != "" {
		meta.Scope = onecontext.NormalizeScope(req.Scope)
	}
	if strings.TrimSpace(req.Kind) != "" {
		meta.Kind = onecontext.NormalizeKind(req.Kind)
	}
	if req.Pinned != nil {
		meta.Pinned = *req.Pinned
	}
	if req.ClearExpiry {
		meta.ExpiresAt = ""
	} else if strings.TrimSpace(req.ExpiresAt) != "" {
		meta.ExpiresAt = strings.TrimSpace(req.ExpiresAt)
	}
	if strings.TrimSpace(req.SourceSession) != "" {
		meta.SourceSession = strings.TrimSpace(req.SourceSession)
	}

	_, err := m.vault.UpsertExact(ctx, topic, body, meta)
	if err == nil {
		go func() {
			sCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_, _, _ = m.SyncKnowledgeIndex(sCtx)
		}()
	}
	return err
}

// ArchiveMemory reversibly moves a note into .archive/ and removes it from active search.
func (m *Manager) ArchiveMemory(ctx context.Context, topic, reason string) error {
	if m.vault == nil {
		return fmt.Errorf("onecontext vault not initialized")
	}
	if strings.TrimSpace(reason) == "" {
		reason = "手动归档"
	}
	err := m.vault.Archive(ctx, topic, reason, "")
	if err == nil && m.store != nil {
		_ = m.store.ReplaceKnowledgeChunks(ctx, "memory", onecontext.SanitizeTopic(topic), nil)
	}
	return err
}

// RestoreMemory restores a previously archived note back into active OneMemory.
func (m *Manager) RestoreMemory(ctx context.Context, topic string) error {
	if m.vault == nil {
		return fmt.Errorf("onecontext vault not initialized")
	}
	return m.vault.Restore(ctx, topic)
}

// DeleteMemory permanently deletes the targeted memory revision ("active", "archived", or "").
func (m *Manager) DeleteMemory(ctx context.Context, topic, status string) error {
	if m.vault == nil {
		return fmt.Errorf("onecontext vault not initialized")
	}
	return m.vault.DeleteWithStatus(ctx, topic, status)
}

// ConsolidateMemory runs a full-vault semantic consolidation pass:
// sweeps expired TTL notes, clusters/merges duplicate & version-stamped notes into clean living documents,
// resolves conflicts, and reversibly archives obsolete entries into .archive/.
func (m *Manager) ConsolidateMemory(ctx context.Context, trigger string, dryRun bool) (core.MemoryConsolidationResult, error) {
	m.dreamMu.Lock()
	if m.dreamRunning {
		m.dreamMu.Unlock()
		return core.MemoryConsolidationResult{}, fmt.Errorf("记忆复盘或语义整理正在运行中，请稍候")
	}
	m.dreamRunning = true
	m.dreamMu.Unlock()
	defer func() {
		m.dreamMu.Lock()
		m.dreamRunning = false
		m.dreamMu.Unlock()
	}()

	return m.consolidateMemoryLocked(ctx, trigger, dryRun)
}

func (m *Manager) consolidateMemoryLocked(ctx context.Context, trigger string, dryRun bool) (core.MemoryConsolidationResult, error) {
	if trigger == "" {
		if dryRun {
			trigger = "dry_run"
		} else {
			trigger = "manual"
		}
	}
	start := time.Now().UTC()
	res := core.MemoryConsolidationResult{
		RunID:     newPrefixedID("cns"),
		Trigger:   trigger,
		DryRun:    dryRun,
		Status:    "completed",
		StartedAt: start,
		Actions:   []core.MemoryActionRecord{},
	}

	finalize := func(status, errMsg string) (core.MemoryConsolidationResult, error) {
		fin := time.Now().UTC()
		res.Status = status
		res.Error = errMsg
		res.FinishedAt = &fin
		res.DurationMs = fin.Sub(start).Milliseconds()

		if !dryRun && m.store != nil {
			run := core.DreamRun{
				ID:               res.RunID,
				Trigger:          trigger,
				Mode:             "consolidate",
				Status:           status,
				SessionsReviewed: res.ScannedCount,
				MemoriesWritten:  res.CreatedCount,
				MemoriesMerged:   res.MergedCount,
				MemoriesArchived: res.ArchivedCount,
				MemoriesDropped:  res.DroppedCount,
				Summary:          res.Summary,
				Error:            errMsg,
				DurationMs:       res.DurationMs,
				StartedAt:        start,
				FinishedAt:       &fin,
			}
			_ = m.store.UpsertDreamRun(ctx, run)
			if status == "completed" {
				_ = m.store.SetDreamState(ctx, dreamStateLastConsolidatedAt, fin.Format(time.RFC3339))
			}
		}
		if errMsg != "" {
			return res, fmt.Errorf("%s", errMsg)
		}
		return res, nil
	}

	if m.vault == nil {
		return finalize("failed", "onecontext vault not initialized")
	}

	_ = m.vault.SyncFromDisk(ctx)

	// Step 1: Deterministic TTL expiry sweep.
	now := time.Now().UTC()
	if dryRun {
		activeAll, _ := m.vault.ListActiveNotes(ctx, 500, false)
		for _, n := range activeAll {
			if n.Meta.IsExpired(now) {
				res.ArchivedCount++
				res.Actions = append(res.Actions, core.MemoryActionRecord{
					Op:     "archive",
					Topic:  n.Topic,
					Scope:  n.Meta.Scope,
					Kind:   n.Meta.Kind,
					Reason: "TTL expired (" + n.Meta.ExpiresAt + ")",
				})
			}
		}
	} else {
		if expired, err := m.vault.SweepExpired(ctx, now); err == nil {
			for _, topic := range expired {
				res.ArchivedCount++
				res.Actions = append(res.Actions, core.MemoryActionRecord{
					Op:     "archive",
					Topic:  topic,
					Reason: "TTL expired",
				})
			}
		}
	}

	// Step 2: Load active semantic notes (excluding project/handover operational mirrors).
	allSemantic, err := m.vault.ListActiveNotes(ctx, 500, false)
	if err != nil {
		return finalize("failed", "读取长期记忆列表失败: "+err.Error())
	}

	// Enforce compliance tier isolation: never disclose corp-scoped notes to a personal utility engine.
	isPersonalUtil := m.isUtilityEnginePersonal()
	eligible := make([]onecontext.Note, 0, len(allSemantic))
	for _, n := range allSemantic {
		if isPersonalUtil && onecontext.NormalizeScope(n.Meta.Scope) == onecontext.ScopeCorp {
			continue
		}
		if dryRun && n.Meta.IsExpired(now) {
			continue
		}
		eligible = append(eligible, n)
	}
	res.ScannedCount = len(eligible)

	if len(eligible) < 2 {
		if res.ArchivedCount > 0 {
			res.Summary = fmt.Sprintf("已清理 %d 条过期记忆，剩余活跃长期记忆无需合并。", res.ArchivedCount)
			return finalize("completed", "")
		}
		res.Summary = "当前活跃长期记忆条目较少，无需语义合并。"
		return finalize("skipped", "")
	}

	// Step 3: Batch cleanly (global single pass for <= 45 notes; similarity-clustered batches for > 45).
	batches := partitionNotesForConsolidation(eligible, 45, 32)
	utilCfg := m.GetUtilityConfig().ResolveConsolidateConfig()
	runner := m.utilityRunner
	if runner == nil {
		runner = runEphemeralUtilityPrompt
	}

	var batchSummaries []string
	for batchIdx, batch := range batches {
		prompt := buildConsolidationUserPrompt(batch, now)
		raw, rErr := runner(ctx, utilCfg, memoryConsolidateSystemPrompt, prompt)
		if rErr != nil {
			return finalize("failed", fmt.Sprintf("辅助模型执行语义整理失败（批次 %d/%d, %s）: %v", batchIdx+1, len(batches), utilCfg.Engine, rErr))
		}
		parsed, ok := parseConsolidationOutput(raw)
		if !ok {
			return finalize("failed", "语义整理返回 JSON 无法解析: "+truncateRunes(strings.TrimSpace(raw), 140))
		}
		if s := strings.TrimSpace(parsed.Summary); s != "" {
			batchSummaries = append(batchSummaries, s)
		}

		applied := m.applyMemoryOps(ctx, parsed.Actions, batch, isPersonalUtil, dryRun, true)
		res.CreatedCount += applied.created
		res.MergedCount += applied.merged
		res.ArchivedCount += applied.archived
		res.DroppedCount += applied.dropped
		res.Actions = append(res.Actions, applied.records...)
	}

	if len(batchSummaries) > 0 {
		res.Summary = truncateRunes(strings.Join(batchSummaries, "；"), 240)
	} else {
		res.Summary = fmt.Sprintf("扫描 %d 条长期记忆：合并 %d 项，新增 %d 项，归档 %d 项。",
			res.ScannedCount, res.MergedCount, res.CreatedCount, res.ArchivedCount)
	}

	return finalize("completed", "")
}

// shouldAutoConsolidate checks whether nightly Dream should follow up with full-vault semantic consolidation.
func (m *Manager) shouldAutoConsolidate(ctx context.Context, cfg core.DreamConfig) bool {
	if m.vault == nil {
		return false
	}
	everyDays := cfg.ConsolidateEveryDays
	if everyDays <= 0 {
		everyDays = 7
	}
	threshold := cfg.AutoConsolidateThreshold
	if threshold <= 0 {
		threshold = 24
	}
	notes, err := m.vault.ListActiveNotes(ctx, 500, false)
	if err != nil {
		return false
	}
	if len(notes) >= threshold {
		return true
	}
	if len(notes) < 6 {
		return false
	}
	if m.store == nil {
		return false
	}
	lastRaw, _ := m.store.GetDreamState(ctx, dreamStateLastConsolidatedAt)
	if strings.TrimSpace(lastRaw) == "" {
		return true
	}
	lastTime, err := time.Parse(time.RFC3339, lastRaw)
	if err != nil {
		return true
	}
	return time.Since(lastTime) >= time.Duration(everyDays)*24*time.Hour
}

type applyOpsSummary struct {
	created  int
	merged   int
	archived int
	dropped  int
	records  []core.MemoryActionRecord
}

// applyMemoryOps executes Dream/Consolidator lifecycle operations with strict safety invariants:
// - Never mutates operational system notes (project/handover)
// - Never archives or overwrites pinned notes
// - Re-reads live notes before mutating and aborts if concurrently modified or pinned since snapshot
// - Computes scope escalation across ALL referenced sources (including pinned ones) before archive filtering
// - Preserves a recoverable pre-merge revision snapshot before replacing an existing active note
// - Rejects unseen cross-batch target collisions when enforceBatchVisibility is true
func (m *Manager) applyMemoryOps(
	ctx context.Context,
	ops []memoryOpSpec,
	snapshotNotes []onecontext.Note,
	isPersonalUtility bool,
	dryRun bool,
	enforceBatchVisibility bool,
) applyOpsSummary {
	var out applyOpsSummary
	if m.vault == nil || len(ops) == 0 {
		return out
	}

	snapshots := make(map[string]onecontext.Note, len(snapshotNotes))
	for _, n := range snapshotNotes {
		snapshots[strings.ToLower(n.Topic)] = n
	}

	// liveNote reads current on-disk state and checks whether a concurrent edit or pin invalidated the pre-LLM snapshot.
	liveNote := func(topic string) (note onecontext.Note, exists bool, stale bool) {
		clean := onecontext.SanitizeTopic(topic)
		if clean == "" {
			return onecontext.Note{}, false, false
		}
		live, ok, err := m.vault.Get(ctx, clean)
		if err != nil {
			return onecontext.Note{}, false, true
		}
		if snap, hadSnap := snapshots[strings.ToLower(clean)]; hadSnap {
			if !ok {
				return onecontext.Note{}, false, true
			}
			if live.Content != snap.Content || live.Meta.Pinned != snap.Meta.Pinned {
				return live, true, true
			}
		}
		return live, ok, false
	}

	for _, op := range ops {
		action := strings.ToLower(strings.TrimSpace(op.Op))
		if action == "" || action == "noop" || action == "skip" {
			out.dropped++
			continue
		}

		cleanTopic := onecontext.SanitizeTopic(op.Topic)
		if cleanTopic == "" {
			out.dropped++
			continue
		}

		// Protect system notes from automated modification.
		if onecontext.IsSystemKind(onecontext.InferEffectiveKind(cleanTopic, op.Kind)) {
			out.dropped++
			continue
		}

		switch action {
		case "archive", "delete":
			existing, ok, stale := liveNote(cleanTopic)
			if !ok || stale {
				out.dropped++
				continue
			}
			if enforceBatchVisibility {
				if _, seen := snapshots[strings.ToLower(existing.Topic)]; !seen {
					out.dropped++
					continue
				}
			}
			if onecontext.IsSystemKind(existing.Meta.Kind) || existing.Meta.Pinned {
				out.dropped++
				continue
			}
			if isPersonalUtility && onecontext.NormalizeScope(existing.Meta.Scope) == onecontext.ScopeCorp {
				out.dropped++
				continue
			}
			reason := strings.TrimSpace(op.Reason)
			if reason == "" {
				reason = "语义整理自动归档"
			}
			if !dryRun {
				if err := m.vault.Archive(ctx, existing.Topic, reason, ""); err != nil {
					out.dropped++
					continue
				}
			}
			delete(snapshots, strings.ToLower(existing.Topic))
			out.archived++
			out.records = append(out.records, core.MemoryActionRecord{
				Op:     "archive",
				Topic:  existing.Topic,
				Scope:  existing.Meta.Scope,
				Kind:   existing.Meta.Kind,
				Reason: reason,
			})

		case "create", "merge_rewrite", "update", "merge":
			content := strings.TrimSpace(op.Content)
			if len([]rune(content)) < 16 {
				out.dropped++
				continue
			}

			existingTarget, targetExists, targetStale := liveNote(cleanTopic)
			if targetStale {
				out.dropped++
				continue
			}
			if targetExists && enforceBatchVisibility {
				if _, seen := snapshots[strings.ToLower(existingTarget.Topic)]; !seen {
					// Reject unseen cross-batch target collisions so notes omitted from the prompt are never overwritten.
					out.dropped++
					continue
				}
			}
			if targetExists && (onecontext.IsSystemKind(existingTarget.Meta.Kind) || existingTarget.Meta.Pinned) {
				out.dropped++
				continue
			}
			if targetExists && isPersonalUtility && onecontext.NormalizeScope(existingTarget.Meta.Scope) == onecontext.ScopeCorp {
				out.dropped++
				continue
			}

			targetTopic := cleanTopic
			if targetExists {
				targetTopic = existingTarget.Topic
			}

			// Evaluate ALL referenced source_topics first (including pinned ones) for scope escalation & security checks.
			finalScope := onecontext.NormalizeScope(op.Scope)
			if targetExists && onecontext.NormalizeScope(existingTarget.Meta.Scope) == onecontext.ScopeCorp {
				finalScope = onecontext.ScopeCorp
			}

			var archivableSources []onecontext.Note
			seenSource := map[string]bool{strings.ToLower(targetTopic): true}
			blockedByPolicy := false
			for _, srcRaw := range op.SourceTopics {
				srcClean := onecontext.SanitizeTopic(srcRaw)
				if srcClean == "" || seenSource[strings.ToLower(srcClean)] {
					continue
				}
				srcNote, ok, srcStale := liveNote(srcClean)
				if srcStale {
					blockedByPolicy = true
					break
				}
				if !ok {
					continue
				}
				if enforceBatchVisibility {
					if _, seen := snapshots[strings.ToLower(srcNote.Topic)]; !seen {
						blockedByPolicy = true
						break
					}
				}
				// Scope escalation applies to ALL referenced sources (even pinned or system notes).
				if onecontext.NormalizeScope(srcNote.Meta.Scope) == onecontext.ScopeCorp {
					finalScope = onecontext.ScopeCorp
				}
				if isPersonalUtility && onecontext.NormalizeScope(srcNote.Meta.Scope) == onecontext.ScopeCorp {
					blockedByPolicy = true
					break
				}
				seenSource[strings.ToLower(srcNote.Topic)] = true
				if onecontext.IsSystemKind(srcNote.Meta.Kind) || srcNote.Meta.Pinned {
					// Keep pinned/system source intact; do not archive it.
					continue
				}
				archivableSources = append(archivableSources, srcNote)
			}
			if blockedByPolicy || (isPersonalUtility && finalScope == onecontext.ScopeCorp) {
				out.dropped++
				continue
			}

			finalKind := onecontext.NormalizeKind(op.Kind)
			if onecontext.IsSystemKind(finalKind) {
				finalKind = onecontext.KindNote
			}
			if finalKind == onecontext.KindNote && targetExists && existingTarget.Meta.Kind != "" && !onecontext.IsSystemKind(existingTarget.Meta.Kind) {
				finalKind = existingTarget.Meta.Kind
			}

			supersedes := make([]string, 0, len(archivableSources))
			for _, src := range archivableSources {
				supersedes = append(supersedes, src.Topic)
			}
			if targetExists && len(existingTarget.Meta.Supersedes) > 0 {
				supersedes = append(existingTarget.Meta.Supersedes, supersedes...)
			}

			meta := onecontext.NoteMeta{
				Scope:      finalScope,
				Kind:       finalKind,
				ExpiresAt:  strings.TrimSpace(op.ExpiresAt),
				Supersedes: supersedes,
			}
			if targetExists {
				meta.SourceSession = existingTarget.Meta.SourceSession
			}

			if !dryRun {
				// Preserve a recoverable backup of the previous target revision before replacing it.
				if targetExists {
					_, _ = m.vault.SnapshotRevision(ctx, targetTopic, "语义合并重写前自动备份")
				}
				if _, err := m.vault.UpsertExact(ctx, targetTopic, content, meta); err != nil {
					out.dropped++
					continue
				}
				reason := strings.TrimSpace(op.Reason)
				if reason == "" {
					reason = "语义合并至 " + targetTopic
				}
				for _, src := range archivableSources {
					if err := m.vault.Archive(ctx, src.Topic, reason, targetTopic); err == nil {
						delete(snapshots, strings.ToLower(src.Topic))
						out.archived++
					}
				}
				if refreshed, ok, err := m.vault.Get(ctx, targetTopic); err == nil && ok {
					snapshots[strings.ToLower(targetTopic)] = refreshed
				}
			} else {
				out.archived += len(archivableSources)
			}

			recordOp := "create"
			if targetExists || len(archivableSources) > 0 || action == "merge_rewrite" || action == "update" || action == "merge" {
				recordOp = "merge_rewrite"
				out.merged++
			} else {
				out.created++
			}
			srcNames := make([]string, 0, len(archivableSources))
			for _, src := range archivableSources {
				srcNames = append(srcNames, src.Topic)
			}
			out.records = append(out.records, core.MemoryActionRecord{
				Op:           recordOp,
				Topic:        targetTopic,
				SourceTopics: srcNames,
				Scope:        finalScope,
				Kind:         finalKind,
				Reason:       strings.TrimSpace(op.Reason),
			})
		default:
			out.dropped++
		}
	}

	return out
}

func partitionNotesForConsolidation(notes []onecontext.Note, singlePassLimit, batchSize int) [][]onecontext.Note {
	sorted := make([]onecontext.Note, len(notes))
	copy(sorted, notes)
	// Sort by normalized prefix / topic name so related notes (rsi-*, axon_*, service-*) stay clustered together.
	sort.Slice(sorted, func(i, j int) bool {
		ki := clusterSortKey(sorted[i].Topic)
		kj := clusterSortKey(sorted[j].Topic)
		if ki != kj {
			return ki < kj
		}
		return sorted[i].UpdatedAt.After(sorted[j].UpdatedAt)
	})
	if len(sorted) <= singlePassLimit {
		return [][]onecontext.Note{sorted}
	}
	var batches [][]onecontext.Note
	for i := 0; i < len(sorted); i += batchSize {
		end := i + batchSize
		if end > len(sorted) {
			end = len(sorted)
		}
		batches = append(batches, sorted[i:end])
	}
	return batches
}

func clusterSortKey(topic string) string {
	lower := strings.ToLower(strings.TrimSpace(topic))
	if strings.HasPrefix(lower, "rsi-") || strings.HasPrefix(lower, "axon_") || strings.HasPrefix(lower, "axon-") {
		return "00-axon-rsi:" + lower
	}
	return "10-" + lower
}

func buildConsolidationUserPrompt(notes []onecontext.Note, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "当前日期：%s\n", now.Format("2006-01-02"))
	fmt.Fprintf(&b, "待整理活跃长期记忆共 %d 条：\n", len(notes))

	// Dynamically tune per-note body excerpt so the entire batch stays comfortably under ~32KB.
	perNoteMax := 900
	if len(notes) > 20 {
		perNoteMax = 680
	}
	if len(notes) > 32 {
		perNoteMax = 520
	}

	for i, n := range notes {
		fmt.Fprintf(&b, "\n--- [%d] topic: %s | scope: %s | kind: %s | pinned: %t | updated_at: %s",
			i+1, n.Topic, n.Meta.Scope, n.Meta.Kind, n.Meta.Pinned, n.UpdatedAt.Format("2006-01-02"))
		if n.Meta.ExpiresAt != "" {
			fmt.Fprintf(&b, " | expires_at: %s", n.Meta.ExpiresAt)
		}
		b.WriteString(" ---\n")
		b.WriteString(truncateRunes(strings.TrimSpace(n.Body), perNoteMax))
		b.WriteByte('\n')
		if b.Len() > 34000 {
			break
		}
	}
	return b.String()
}

func parseConsolidationOutput(raw string) (consolidationLLMOutput, bool) {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "{"); idx >= 0 {
		if end := strings.LastIndex(s, "}"); end > idx {
			s = s[idx : end+1]
		}
	}
	var out consolidationLLMOutput
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return consolidationLLMOutput{}, false
	}
	if strings.TrimSpace(out.Summary) == "" && len(out.Actions) == 0 {
		return consolidationLLMOutput{}, false
	}
	return out, true
}
