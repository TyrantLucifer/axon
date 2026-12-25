package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker/importer"
)

type cloudFileSig struct {
	Size        int64
	ModTimeUnix int64
}

const (
	ingestBatchSize        = 12
	autoTagMergeMinGap     = 10 * time.Minute
	autoTagMergeTotalFloor = 60
)

func (m *Manager) loadProjectsByID(ctx context.Context) map[string]core.Project {
	out := make(map[string]core.Project)
	if m.store == nil {
		return out
	}
	if projs, err := m.store.ListProjects(ctx); err == nil {
		for _, p := range projs {
			out[p.ID] = p
		}
	}
	return out
}

func isSessionCorpZone(s core.Session, projectsByID map[string]core.Project) bool {
	if strings.EqualFold(strings.TrimSpace(s.Zone), "corp") {
		return true
	}
	if s.ProjectID != "" && projectsByID != nil {
		if p, ok := projectsByID[s.ProjectID]; ok && strings.EqualFold(strings.TrimSpace(p.Zone), "corp") {
			return true
		}
	}
	return false
}

func filterSessionsForUtilityLLM(sessions []core.Session, isPersonalUtil bool, projectsByID map[string]core.Project) []core.Session {
	if !isPersonalUtil {
		return sessions
	}
	out := make([]core.Session, 0, len(sessions))
	for _, s := range sessions {
		if isSessionCorpZone(s, projectsByID) {
			continue
		}
		out = append(out, s)
	}
	return out
}

// collectProtectedEntities returns project names, distinct repo basenames, and user-configured
// protected tags so semantic tag consolidation never merges away domain/project identifiers.
func (m *Manager) collectProtectedEntities(ctx context.Context, cfg core.UtilityConfig) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(raw string) {
		s := strings.TrimSpace(raw)
		if s == "" {
			return
		}
		k := tagLexicalKey(s)
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
		out = append(out, s)
	}
	for _, t := range cfg.Prompts.ProtectedTags {
		add(t)
	}
	if m.store != nil {
		if projs, err := m.store.ListProjects(ctx); err == nil {
			isPersonalUtil := m.isUtilityEnginePersonal()
			for _, p := range projs {
				if isPersonalUtil && strings.EqualFold(strings.TrimSpace(p.Zone), "corp") {
					continue
				}
				add(p.Name)
				for _, mt := range p.EffectiveMounts() {
					if repo := meaningfulRepoTag(mt.Path); repo != "" {
						add(repo)
					}
				}
			}
		}
	}
	if len(out) > 60 {
		out = out[:60]
	}
	return out
}

func normalizeLockedCategories(raw []string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, r := range raw {
		c := core.NormalizeSessionCategory(r)
		if c == "" || core.IsStructuralSessionCategory(c) || isGenericTagStopword(string(c)) {
			continue
		}
		key := string(c)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
		if len(out) >= 12 {
			break
		}
	}
	return out
}

func formatCategoryChoicesBlock(activeDynamicCats, lockedCats []string) (choicesBlock string, exampleCat string) {
	if len(lockedCats) > 0 {
		return fmt.Sprintf(`category 必须且只能从以下固定分类中选择 1 个：
- 业务主题分类（非委派、非无效会话必选其一）：%s
- "delegation"：子智能体委派任务、审计回报、自动化子流程
- "noise"：无实质价值的短测试、纯打招呼/问模型名称（如“你是谁”“你是什么模型”）、未收到回复的中断空对话、玩具重复测试`,
			strings.Join(lockedCats, "、")), lockedCats[0]
	}
	if len(activeDynamicCats) > 0 {
		return fmt.Sprintf(`【当前动态主题分类词表】category 请优先从以下已确立的动态主题分类中精确选择 1 个：
- 已有主题分类（优先直接复用）：%s
- "delegation"：子智能体委派任务、审计回报、自动化子流程
- "noise"：无实质价值的短测试、纯打招呼/问模型名称（如“你是谁”“你是什么模型”）、未收到回复的中断空对话、玩具重复测试
（仅当会话主题完全不属于上述任何分类时，才可新建 1 个 2~6 字简洁中文主题名；严禁回退输出英文 coding/debug/research/ops）`,
			strings.Join(activeDynamicCats, "、")), activeDynamicCats[0]
	}
	return `category 必须且只能从以下 6 个枚举值中选择 1 个：
- "coding"：功能开发、重构、UI/前端/后端实现、单测、架构改造、代码编写
- "debug"：故障排查、报错定位、Bug 修复、线上告警值班、崩溃分析
- "research"：了解项目结构、技术原理、方案对比、代码评审/评价、文档总结、知识问答
- "ops"：数据清洗/回捞、HDFS/YARN/SQL/脚本任务、部署升级、环境安装、DNS/配置、飞书/审批/流程操作
- "delegation"：子智能体委派任务、审计回报、自动化子流程
- "noise"：无实质价值的短测试、纯打招呼/问模型名称（如“你是谁”“你是什么模型”）、未收到回复的中断空对话、玩具重复测试`, "coding"
}

func formatCustomGuidanceSection(guidance string) string {
	g := strings.TrimSpace(guidance)
	if g == "" {
		return ""
	}
	return "\n\n【用户自定义分类与打标偏好（高优先级遵循，但不得破坏 JSON 输出格式）】\n" + g
}

func formatProtectedEntitiesPromptSection(entities []string) string {
	if len(entities) == 0 {
		return ""
	}
	return "\n\n【受保护的项目与实体词表（禁止合并成其他词）】\n" + strings.Join(entities, "、")
}

// buildBatchClassifySystemPrompt renders a conflict-free system prompt for batched classification,
// optional weak-title/summary polishing, project assignment, and canonical tag reuse.
func buildBatchClassifySystemPrompt(
	cfg core.UtilityConfig,
	activeDynamicCats []string,
	catalogJSON string,
	canonicalTags []string,
	includeTitlePolish bool,
) string {
	lockedCats := normalizeLockedCategories(cfg.Prompts.LockedCategories)
	var base string
	if rawOverride := strings.TrimSpace(cfg.Prompts.ClassifyOverride); rawOverride != "" {
		base = rawOverride
	} else {
		catBlock, exCat := formatCategoryChoicesBlock(activeDynamicCats, lockedCats)
		titleInstruction := ""
		exampleObj := fmt.Sprintf(`{"id":"sess_xxx","category":%q,"tags":["Axon","UI"]}`, exCat)
		if includeTitlePolish {
			titleInstruction = `
4. 对于输入中带有 "needs_title":true 的会话，请同时生成精炼中文 "title"（8~18字，一眼看出对象+核心动作，禁用裸URL/机器人通知/会话ID）和 "summary"（20~56字一句话核心结论）；未标记 needs_title 的会话可省略 title/summary。`
			exampleObj = fmt.Sprintf(`{"id":"sess_xxx","category":%q,"tags":["Axon","UI"],"title":"重构历史会话自动入库打标流水线","summary":"设计外部会话自动认领、规则去噪与后台批量AI打标方案"}`, exCat)
		}
		base = fmt.Sprintf(`你是研发智能体工作台 Axon 的历史会话内容分类器与整理引擎。
给定一批历史会话（含 id、标题、摘要、首轮提问、代码目录、消息条数），请逐条判断每条会话最匹配的 category 和 1~3 个简短中文/英文主题标签 tags。

%s

要求：
1. 严格只输出一个合法 JSON 数组，不要输出任何额外解释或 markdown 代码块：
[%s]
2. 每条输入的 id 都必须出现在输出数组中。
3. 每个 tag 不超过 10 个字符，不要重复或使用无意义泛词（如“对话”“问题”“其他”“杂项”）。%s`,
			catBlock, exampleObj, titleInstruction)
	}

	var b strings.Builder
	b.WriteString(base)
	if catalogJSON != "" {
		b.WriteString(formatProjectCatalogPromptSection(catalogJSON))
		b.WriteString(`
- 若某会话明确属于上方某个已知项目空间（且非 noise），请同时输出 "project_id"（必须精确取自清单中的 project_id）和 "project_confidence"（"high"|"medium"|"low"）；不确定或跨项目闲聊请输出 "project_id":""、"project_confidence":"low"。`)
	}
	if vocab := formatCanonicalTagsPromptSection(canonicalTags, classifyPromptCanonicalLimit); vocab != "" {
		b.WriteString(vocab)
	}
	if guidance := formatCustomGuidanceSection(cfg.Prompts.ClassifyGuidance); guidance != "" {
		b.WriteString(guidance)
	}
	return b.String()
}

// buildSummarySystemPrompt renders a conflict-free single-session summarization & tagging prompt.
func buildSummarySystemPrompt(
	cfg core.UtilityConfig,
	activeDynamicCats []string,
	autoProjectHint string,
	canonicalTags []string,
) string {
	lockedCats := normalizeLockedCategories(cfg.Prompts.LockedCategories)
	var base string
	if rawOverride := strings.TrimSpace(cfg.Prompts.SummaryOverride); rawOverride != "" {
		base = rawOverride
	} else {
		catBlock, exCat := formatCategoryChoicesBlock(activeDynamicCats, lockedCats)
		base = fmt.Sprintf(`你是资深研发工作台的会话标题、摘要与分类提炼助手。
根据给定的对话摘录，提炼：
1. title：8~18个中文字符（可含必要英文术语/编号），一眼看出“具体对象 + 做了什么/核心结论”。禁止使用“讨论了”、“帮我查一下”、“机器人通知”、完整 URL 或空泛词汇；如果原标题带 [P0]/[P1]/[P2] 级别前缀，请保留该前缀并精炼后续内容。
2. summary：24~60个中文字符，一句完整的话说明本会话排查/开发了什么、最终结论或当前卡点。
3. %s
4. tags：1~3 个简短中文或英文关键词标签（每个不超过 10 字，如 ["Backend","UI"]）。

必须严格只输出一行合法 JSON，不要输出任何额外解释或代码块标记：
{"title":"...","summary":"...","category":%q,"tags":["..."]}`, catBlock, exCat)
	}

	var b strings.Builder
	b.WriteString(base)
	if autoProjectHint != "" {
		b.WriteString(formatProjectCatalogPromptSection(autoProjectHint))
		b.WriteString(`
5. 可选字段 project_id 与 project_confidence：若对话明确属于上方某个已知项目空间（且非 noise），请同时输出 "project_id" 和 "project_confidence"（"high"|"medium"|"low"）；不确定或属于杂项请留空 ""。`)
	}
	if vocab := formatCanonicalTagsPromptSection(canonicalTags, summarizePromptCanonicalLimit); vocab != "" {
		b.WriteString(vocab)
	}
	if guidance := formatCustomGuidanceSection(cfg.Prompts.ClassifyGuidance); guidance != "" {
		b.WriteString(guidance)
	}
	return b.String()
}

// GetUtilityPromptsInfo exposes all built-in and effective prompts, active models per tier,
// live dynamic categories, canonical tags, protected entities, and ingest pipeline metrics.
func (m *Manager) GetUtilityPromptsInfo(ctx context.Context) core.UtilityPromptsInfo {
	cfg := m.GetUtilityConfig()
	consCfg := cfg.ResolveConsolidateConfig()

	var (
		activeCats []string
		topTags    []string
	)
	if m.store != nil {
		if sessions, err := m.store.ListSessions(ctx, 0); err == nil {
			snap := buildCanonicalTagSnapshot(sessions)
			topTags = snap.sortedCanonical
			if len(topTags) > 40 {
				topTags = topTags[:40]
			}
			activeCats = buildActiveDynamicCategories(sessions)
		}
	}
	if locked := normalizeLockedCategories(cfg.Prompts.LockedCategories); len(locked) > 0 {
		activeCats = locked
	}
	protected := m.collectProtectedEntities(ctx, cfg)

	defaultCfg := cfg
	defaultCfg.Prompts = core.UtilityPromptsConfig{}
	builtinClassify := buildBatchClassifySystemPrompt(defaultCfg, activeCats, "", topTags, true)
	effectiveClassify := buildBatchClassifySystemPrompt(cfg, activeCats, "", topTags, true)
	builtinSummary := buildSummarySystemPrompt(defaultCfg, activeCats, "", topTags)
	effectiveSummary := buildSummarySystemPrompt(cfg, activeCats, "", topTags)

	protectedSection := formatProtectedEntitiesPromptSection(protected)
	builtinTagMerge := tagConsolidateHeadSystemPrompt + protectedSection
	effectiveTagMerge := builtinTagMerge
	if ov := strings.TrimSpace(cfg.Prompts.TagMergeOverride); ov != "" {
		effectiveTagMerge = ov + protectedSection
	}
	if g := formatCustomGuidanceSection(cfg.Prompts.ClassifyGuidance); g != "" {
		effectiveTagMerge += g
	}

	builtinCat := categoryConsolidateSystemPrompt
	effectiveCat := builtinCat
	if ov := strings.TrimSpace(cfg.Prompts.CategoryOverride); ov != "" {
		effectiveCat = ov
	}
	if g := formatCustomGuidanceSection(cfg.Prompts.ClassifyGuidance); g != "" {
		effectiveCat += g
	}

	entries := []core.UtilityPromptEntry{
		{
			Key:        "classify",
			Name:       "批量自动打标 & 外部会话整理",
			Purpose:    "客户端上传/云端发现的历史会话自动认领后，批量打分类、标签、弱标题精炼与项目归属（12 条/批）",
			Tier:       "realtime",
			Engine:     cfg.Engine,
			Model:      cfg.Model,
			Thinking:   cfg.Thinking,
			Builtin:    builtinClassify,
			Effective:  effectiveClassify,
			Overridden: strings.TrimSpace(cfg.Prompts.ClassifyOverride) != "",
		},
		{
			Key:        "summary",
			Name:       "单会话自动命名与摘要",
			Purpose:    "对话首轮及每 3 轮完成后自动提炼标题、一句话摘要、分类与标签",
			Tier:       "realtime",
			Engine:     cfg.Engine,
			Model:      cfg.Model,
			Thinking:   cfg.Thinking,
			Builtin:    builtinSummary,
			Effective:  effectiveSummary,
			Overridden: strings.TrimSpace(cfg.Prompts.SummaryOverride) != "",
		},
		{
			Key:        "tag_merge",
			Name:       "标签规范化与语义自动合并",
			Purpose:    "识别同义/中英文/大小写与长尾标签，收敛到统一规范词表（自动保护项目与系统实体名）",
			Tier:       "consolidate",
			Engine:     consCfg.Engine,
			Model:      consCfg.Model,
			Thinking:   consCfg.Thinking,
			Builtin:    builtinTagMerge,
			Effective:  effectiveTagMerge,
			Overridden: strings.TrimSpace(cfg.Prompts.TagMergeOverride) != "",
		},
		{
			Key:        "category",
			Name:       "动态主题分类体系归纳",
			Purpose:    "按真实标签分布归纳 5~8 个中文主题大类驱动侧边栏筛选（日常合并保持大类稳定，仅重塑时重写）",
			Tier:       "consolidate",
			Engine:     consCfg.Engine,
			Model:      consCfg.Model,
			Thinking:   consCfg.Thinking,
			Builtin:    builtinCat,
			Effective:  effectiveCat,
			Overridden: strings.TrimSpace(cfg.Prompts.CategoryOverride) != "",
		},
	}

	return core.UtilityPromptsInfo{
		Config:            cfg,
		Prompts:           entries,
		ActiveCategories:  activeCats,
		TopCanonicalTags:  topTags,
		ProtectedEntities: protected,
		Pipeline:          m.GetIngestPipelineStatus(),
	}
}

// GetIngestPipelineStatus returns a snapshot of the background auto-adopt & AI enrichment pipeline.
func (m *Manager) GetIngestPipelineStatus() core.IngestPipelineStatus {
	m.ingestMu.Lock()
	defer m.ingestMu.Unlock()
	st := m.ingestStatus
	st.PendingCount = len(m.ingestPending)
	return st
}

// EnqueueSessionEnrich schedules a session for debounced background AI tagging, weak-title polish,
// and project assignment. Duplicate enqueues are coalesced cleanly.
func (m *Manager) EnqueueSessionEnrich(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || m.closed.Load() {
		return
	}
	if !m.GetUtilityConfig().EffectiveAutoClassifyAdopted() {
		return
	}
	m.ingestMu.Lock()
	if m.ingestPending == nil {
		m.ingestPending = make(map[string]struct{})
	}
	m.ingestPending[sessionID] = struct{}{}
	m.ingestStatus.PendingCount = len(m.ingestPending)
	m.ingestMu.Unlock()

	select {
	case m.ingestWake <- struct{}{}:
	default:
	}
}

// StartIngestPipeline launches the background auto-ingest & enrichment daemon loops:
// 1. Debounced AI batch enrichment worker (newest-first, 12 sessions/batch, auto-archive noise, threshold auto tag merge)
// 2. Periodic cloud-local + legacy-imported external session auto-discovery & auto-adopt scanner
func (m *Manager) StartIngestPipeline(ctx context.Context) {
	m.ingestMu.Lock()
	if m.ingestCancel != nil {
		m.ingestMu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	m.ingestCancel = cancel
	m.ingestMu.Unlock()

	m.ingestWg.Add(2)
	go func() {
		defer m.ingestWg.Done()
		m.runIngestEnrichLoop(runCtx)
	}()
	go func() {
		defer m.ingestWg.Done()
		m.runCloudAutoAdoptLoop(runCtx)
	}()
}

func (m *Manager) stopIngestPipeline() {
	m.ingestMu.Lock()
	cancel := m.ingestCancel
	m.ingestCancel = nil
	m.ingestMu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.ingestWg.Wait()
}

func (m *Manager) runCloudAutoAdoptLoop(ctx context.Context) {
	// Wait briefly after boot so HTTP/DB/engine startup completes smoothly.
	select {
	case <-ctx.Done():
		return
	case <-time.After(4 * time.Second):
	}

	if m.GetUtilityConfig().EffectiveAutoAdoptCloudLocal() {
		if _, err := m.SyncCloudExternalSessions(ctx, false); err != nil && ctx.Err() == nil {
			log.Printf("initial cloud auto-adopt scan warning: %v", err)
		}
	}

	interval := m.ingestCloudInterval
	if interval <= 0 {
		interval = 2 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if m.closed.Load() || m.isDraining() {
				continue
			}
			if !m.GetUtilityConfig().EffectiveAutoAdoptCloudLocal() {
				continue
			}
			if _, err := m.SyncCloudExternalSessions(ctx, false); err != nil && ctx.Err() == nil {
				log.Printf("periodic cloud auto-adopt scan warning: %v", err)
			}
		}
	}
}

// SyncCloudExternalSessions discovers all cloud-local CLI sessions and any previously uploaded
// unadopted files under `<dataDir>/imported/`, auto-adopts them (skipping user-deleted tombstones),
// applies instant Stage 1 rules/noise-archiving, and enqueues unenriched sessions for Stage 2 AI tagging.
func (m *Manager) SyncCloudExternalSessions(ctx context.Context, force bool) (core.CloudSyncResult, error) {
	var res core.CloudSyncResult
	if m.importers == nil || m.store == nil || m.closed.Load() {
		return res, nil
	}

	m.cloudScanMu.Lock()
	defer m.cloudScanMu.Unlock()

	m.ingestMu.Lock()
	m.ingestStatus.CloudScanRunning = true
	m.ingestMu.Unlock()
	defer func() {
		now := time.Now().UTC()
		m.ingestMu.Lock()
		m.ingestStatus.CloudScanRunning = false
		m.ingestStatus.LastCloudScanAt = &now
		m.ingestMu.Unlock()
	}()

	m.UpdateNodeSyncStatus("local", core.NodeSyncStatus{
		Phase:      "scanning",
		SourceHost: "cloud",
		Message:    "正在扫描云端本机历史会话...",
	})

	metas, err := m.importers.DiscoverAll(ctx, 0)
	if err != nil {
		m.UpdateNodeSyncStatus("local", core.NodeSyncStatus{
			Phase:      "error",
			SourceHost: "cloud",
			LastError:  err.Error(),
			Message:    "扫描云端历史会话失败",
		})
		return res, err
	}
	res.Scanned = len(metas)

	adoptedExtKeys, adoptedNative, err := m.store.ListAdoptedExternalKeys(ctx)
	if err != nil {
		return res, err
	}
	if adoptedExtKeys == nil {
		adoptedExtKeys = make(map[string]bool)
	}
	if adoptedNative == nil {
		adoptedNative = make(map[string]bool)
	}
	// Also protect live in-memory worker handles whose NativeSessionID has not yet been
	// persisted to SQLite (eliminates startup-window race during active session turns).
	for _, nid := range m.liveWorkerNativeSessionIDs() {
		adoptedNative[nid] = true
	}
	dismissedKeys, err := m.store.ListDismissedExternalKeys(ctx)
	if err != nil {
		return res, err
	}
	byAdapter := make(map[string]int)

	if force {
		m.ingestMu.Lock()
		m.cloudSeenFiles = make(map[string]cloudFileSig)
		m.ingestMu.Unlock()
	}

	cfg := m.GetUtilityConfig()
	for _, meta := range metas {
		if ctx.Err() != nil || m.closed.Load() || m.isDraining() {
			break
		}
		byAdapter[meta.AdapterName]++
		extKey := meta.AdapterName + ":" + meta.ExternalID

		// Separate cloud-local native CLI logs from remote-uploaded files under imported/:
		// - Periodic cloud scans (!force) only auto-adopt cloud-local logs so explicit upload opt-outs stay honored.
		// - Force scans also sweep unadopted uploaded files unless upload auto-adopt is explicitly disabled.
		isCloudLocal := strings.EqualFold(strings.TrimSpace(meta.SourceHost), "cloud") || strings.TrimSpace(meta.SourceHost) == ""
		if !isCloudLocal && (!force || !cfg.EffectiveAutoAdoptUploads()) {
			res.Skipped++
			continue
		}

		// Never auto-adopt Axon-originated, internal subagent, or non-interactive exec logs across any engine.
		if importer.IsNonExternalSession(meta.AdapterName, meta.SourcePath) {
			res.Skipped++
			continue
		}

		// Never touch files owned natively by an Axon-created session (matched only by native_session_id,
		// with no ExternalKey), even under force=true, to avoid duplicating native events with imported copies.
		if adoptedNative[meta.ExternalID] && !adoptedExtKeys[extKey] {
			res.Skipped++
			continue
		}

		if dismissedKeys[extKey] {
			res.Skipped++
			continue
		}

		var sig cloudFileSig
		if fi, sErr := os.Stat(meta.SourcePath); sErr == nil {
			sig = cloudFileSig{Size: fi.Size(), ModTimeUnix: fi.ModTime().Unix()}
		}

		alreadyAdopted := adoptedExtKeys[extKey]
		if !force && alreadyAdopted {
			m.ingestMu.Lock()
			prevSig, seen := m.cloudSeenFiles[meta.SourcePath]
			m.ingestMu.Unlock()
			if seen && prevSig == sig {
				res.Skipped++
				continue
			}
			// First scan after restart: seed seen signature without re-parsing hundreds of unchanged files.
			if !seen {
				m.ingestMu.Lock()
				m.cloudSeenFiles[meta.SourcePath] = sig
				m.ingestMu.Unlock()
				res.Skipped++
				continue
			}
		}

		sess, isNew, aErr := m.adoptExternalSessionInternal(ctx, meta.AdapterName, meta.ExternalID, meta.SourcePath, meta.SourceHost, false)
		if aErr != nil {
			res.Failed++
			continue
		}
		m.ingestMu.Lock()
		m.cloudSeenFiles[meta.SourcePath] = sig
		m.ingestMu.Unlock()
		if sess.ID == "" {
			res.Skipped++
			continue
		}
		if isNew {
			res.Adopted++
			m.ingestMu.Lock()
			m.ingestStatus.AutoAdoptedTotal++
			m.ingestMu.Unlock()
		} else {
			res.Updated++
		}
		res.EnqueuedAI++
	}

	// Also sweep any existing unlocked sessions without a category (e.g., adopted before auto-tagging existed)
	// and queue them for background AI tagging so ALL sessions get classified automatically.
	// Skip actively running turns and freshly created empty interactive drafts so brand-new sessions
	// are never prematurely classified as noise while the user is still typing.
	if m.GetUtilityConfig().EffectiveAutoClassifyAdopted() && ctx.Err() == nil && !m.closed.Load() {
		if allSessions, lErr := m.store.ListSessions(ctx, 0); lErr == nil {
			msgCounts, idxErr := m.store.IndexedSessionCounts(ctx)
			indexOK := idxErr == nil
			now := time.Now().UTC()
			for _, s := range allSessions {
				if s.IsSuper || s.CategoryLocked || s.Status == core.SessionArchived || s.Status == core.SessionRunning || m.isSessionSlotRunning(s.ID) {
					continue
				}
				if s.Category == "" {
					effCnt := m.resolveEffectiveMessageCount(s, msgCounts, indexOK)
					if isUnstartedInteractiveDraft(s, effCnt, "", now) {
						continue
					}
					m.EnqueueSessionEnrich(s.ID)
					res.EnqueuedAI++
				}
			}
		}
	}

	msg := fmt.Sprintf("云端历史已同步（共 %d 条，新增认领 %d，更新 %d）", res.Scanned, res.Adopted, res.Updated)
	m.UpdateNodeSyncStatus("local", core.NodeSyncStatus{
		Phase:      "idle",
		SourceHost: "cloud",
		Scanned:    res.Scanned,
		Adopted:    res.Adopted,
		Unchanged:  res.Skipped,
		Failed:     res.Failed,
		ByAdapter:  byAdapter,
		Message:    msg,
	})
	return res, nil
}

// liveWorkerNativeSessionIDs returns native session IDs currently held by in-memory worker
// handles (lock-free of nested locks) so background external scans never race with an active
// session turn before SQLite persistence completes.
func (m *Manager) liveWorkerNativeSessionIDs() []string {
	m.mu.RLock()
	slots := make([]*runtimeSlot, 0, len(m.slots))
	for _, slot := range m.slots {
		if slot != nil {
			slots = append(slots, slot)
		}
	}
	m.mu.RUnlock()

	var ids []string
	for _, slot := range slots {
		slot.mu.Lock()
		h := slot.handle
		slot.mu.Unlock()
		if h == nil {
			continue
		}
		if nid := strings.TrimSpace(h.NativeSessionID()); nid != "" {
			ids = append(ids, nid)
		}
	}
	return ids
}

// isAxonManagedWorkdir reports whether workdir lies inside Axon's internal managed
// `<dataDir>/worktrees` or `<dataDir>/router` directories (resolving symlinks such as
// `/home/...` -> `/data00/home/...`).
func (m *Manager) isAxonManagedWorkdir(workdir string) bool {
	w := strings.TrimSpace(workdir)
	dataDir := strings.TrimSpace(m.dataDir)
	if w == "" || dataDir == "" {
		return false
	}
	cleanW := filepath.Clean(w)
	resolvedW := cleanW
	if r, err := filepath.EvalSymlinks(cleanW); err == nil && r != "" {
		resolvedW = filepath.Clean(r)
	}
	candidates := []string{
		filepath.Join(dataDir, "worktrees"),
		filepath.Join(dataDir, "router"),
	}
	for _, base := range candidates {
		cleanBase := filepath.Clean(base)
		if isSubpathOrEqual(cleanW, cleanBase) || isSubpathOrEqual(resolvedW, cleanBase) {
			return true
		}
		if r, err := filepath.EvalSymlinks(cleanBase); err == nil && r != "" {
			resolvedBase := filepath.Clean(r)
			if isSubpathOrEqual(cleanW, resolvedBase) || isSubpathOrEqual(resolvedW, resolvedBase) {
				return true
			}
		}
	}
	return false
}

func isSubpathOrEqual(target, base string) bool {
	if target == "" || base == "" {
		return false
	}
	if target == base {
		return true
	}
	return strings.HasPrefix(target, base+string(filepath.Separator))
}

func (m *Manager) runIngestEnrichLoop(ctx context.Context) {
	debounce := m.ingestDebounce
	if debounce <= 0 {
		debounce = 12 * time.Second
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.ingestWake:
		}

		// Debounce window: coalesce bursty uploads (e.g. 15-file batches) while flushing immediately
		// once a full batch (ingestBatchSize) has accumulated.
		timer := time.NewTimer(debounce)
	waitDebounce:
		for {
			m.ingestMu.Lock()
			n := len(m.ingestPending)
			m.ingestMu.Unlock()
			if n >= ingestBatchSize {
				break waitDebounce
			}
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				break waitDebounce
			case <-m.ingestWake:
			}
		}
		timer.Stop()

		// Drain all queued sessions newest-first in bounded batches until queue is empty.
		for {
			if ctx.Err() != nil || m.closed.Load() {
				return
			}
			if m.isDraining() {
				select {
				case <-ctx.Done():
					return
				case <-time.After(3 * time.Second):
				}
				continue
			}

			batchIDs := m.takeNextIngestBatch(ctx, ingestBatchSize)
			if len(batchIDs) == 0 {
				break
			}
			m.processIngestEnrichBatch(ctx, batchIDs)
		}
	}
}

func (m *Manager) takeNextIngestBatch(ctx context.Context, maxN int) []string {
	m.ingestMu.Lock()
	if len(m.ingestPending) == 0 {
		m.ingestStatus.PendingCount = 0
		m.ingestMu.Unlock()
		return nil
	}
	allIDs := make([]string, 0, len(m.ingestPending))
	for id := range m.ingestPending {
		allIDs = append(allIDs, id)
	}
	m.ingestMu.Unlock()

	// Prioritize newest sessions first so recent conversations get tagged immediately
	// while older backfilled history catches up smoothly behind them.
	type scored struct {
		id  string
		upd time.Time
	}
	items := make([]scored, 0, len(allIDs))
	for _, id := range allIDs {
		var upd time.Time
		if m.store != nil {
			if s, err := m.store.GetSession(ctx, id); err == nil {
				upd = s.UpdatedAt
			}
		}
		items = append(items, scored{id: id, upd: upd})
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].upd.Equal(items[j].upd) {
			return items[i].upd.After(items[j].upd)
		}
		return items[i].id > items[j].id
	})
	if len(items) > maxN {
		items = items[:maxN]
	}
	chosen := make([]string, 0, len(items))
	m.ingestMu.Lock()
	for _, it := range items {
		delete(m.ingestPending, it.id)
		chosen = append(chosen, it.id)
	}
	m.ingestStatus.PendingCount = len(m.ingestPending)
	m.ingestMu.Unlock()
	return chosen
}

// applyStage1RulesAndProject performs instant, zero-token deterministic classification,
// L1 project matching, lexical tag folding, and noise auto-archiving on a session.
// Returns (needsAI, appliedCategory).
func (m *Manager) applyStage1RulesAndProject(ctx context.Context, sess core.Session, msgCount int, firstMsg string) (bool, core.SessionCategory) {
	if sess.IsSuper || m.store == nil {
		return false, sess.Category
	}
	cfg := m.GetUtilityConfig()
	now := time.Now().UTC()

	var appliedCat = sess.Category
	needsCat := !sess.CategoryLocked && sess.Category == ""
	catResolved := !needsCat

	if needsCat {
		ruleCat, ruleTags, confident := ClassifySessionByRules(sess, msgCount, firstMsg, now, false)
		if confident && ruleCat != "" {
			if allSessions, err := m.store.ListSessions(ctx, 0); err == nil {
				snap := buildCanonicalTagSnapshot(allSessions)
				ruleTags = foldTagsWithLexicalMap(ruleTags, snap.lexicalCanonByKey, false)
			}
			if updated, err := m.store.UpdateSessionClassificationAuto(ctx, sess.ID, ruleCat, ruleTags); err == nil && updated {
				appliedCat = ruleCat
				catResolved = true
				m.ingestMu.Lock()
				m.ingestStatus.RuleClassifiedTotal++
				m.ingestMu.Unlock()
				if ruleCat == core.SessionCategoryNoise && cfg.EffectiveAutoArchiveNoise() && canAutoArchiveNoiseSession(sess, now) {
					if archived, aErr := m.store.UpdateSessionArchiveNoiseAuto(ctx, sess.ID); aErr == nil && archived {
						m.ingestMu.Lock()
						m.ingestStatus.NoiseArchivedTotal++
						m.ingestMu.Unlock()
					}
				}
			}
		}
	}

	needsProj := sess.ProjectID == "" && !sess.ProjectLocked && appliedCat != core.SessionCategoryNoise
	projResolved := !needsProj
	if needsProj {
		if projects, pErr := m.store.ListProjects(ctx); pErr == nil && len(projects) > 0 {
			normProjects := precomputeNormalizedProjects(projects)
			if projID, confident := matchSessionProjectByRules(sess, normProjects, projects, firstMsg, false); confident && projID != "" {
				if updated, err := m.store.UpdateSessionProjectAuto(ctx, sess.ID, projID); err == nil && updated {
					projResolved = true
					m.ingestMu.Lock()
					m.ingestStatus.ProjectsAssignedTotal++
					m.ingestMu.Unlock()
				}
			}
		} else {
			projResolved = true
		}
	}

	if appliedCat == core.SessionCategoryNoise {
		return false, appliedCat
	}
	needsTitle := !sess.TitleLocked && isWeakSessionTitleOrSummary(sess)
	return !catResolved || !projResolved || needsTitle, appliedCat
}

func (m *Manager) processIngestEnrichBatch(ctx context.Context, sessionIDs []string) {
	if len(sessionIDs) == 0 || m.store == nil {
		return
	}
	cfg := m.GetUtilityConfig()
	if !cfg.EffectiveAutoClassifyAdopted() {
		return
	}

	m.ingestMu.Lock()
	m.ingestStatus.Running = true
	m.ingestStatus.CurrentBatch = fmt.Sprintf("正在为 %d 条会话自动打标与整理...", len(sessionIDs))
	m.ingestMu.Unlock()
	defer func() {
		now := time.Now().UTC()
		m.ingestMu.Lock()
		m.ingestStatus.Running = false
		m.ingestStatus.CurrentBatch = ""
		m.ingestStatus.LastEnrichAt = &now
		m.ingestStatus.PendingCount = len(m.ingestPending)
		m.ingestMu.Unlock()
	}()

	allSessions, err := m.store.ListSessions(ctx, 0)
	if err != nil {
		return
	}
	projects, _ := m.store.ListProjects(ctx)
	projectsByID := make(map[string]core.Project, len(projects))
	for _, p := range projects {
		projectsByID[p.ID] = p
	}
	isPersonalUtil := m.isUtilityEnginePersonal()
	safeSessions := filterSessionsForUtilityLLM(allSessions, isPersonalUtil, projectsByID)
	tagSnap := buildCanonicalTagSnapshot(safeSessions)
	activeDynamicCats := buildActiveDynamicCategories(safeSessions)

	m.ingestMu.Lock()
	if !m.ingestKnownTagsReady {
		for k := range tagSnap.lexicalCanonByKey {
			m.ingestKnownTags[k] = true
		}
		m.ingestKnownTagsReady = true
	}
	m.ingestMu.Unlock()

	normProjects := precomputeNormalizedProjects(projects)
	msgCounts, idxErr := m.store.IndexedSessionCounts(ctx)
	indexOK := idxErr == nil
	sumMap, _ := m.store.GetSummariesByIDs(ctx, sessionIDs)
	firstMsgs, _ := m.store.GetFirstUserMessagesByIDs(ctx, sessionIDs)
	now := time.Now().UTC()

	type enrichItem struct {
		sess       core.Session
		effCount   int
		needsCat   bool
		needsProj  bool
		needsTitle bool
		l1ProjID   string
	}
	var aiQueue []enrichItem
	lexByKey := make(map[string]string, len(tagSnap.lexicalCanonByKey))
	for k, v := range tagSnap.lexicalCanonByKey {
		lexByKey[k] = v
	}

	for _, id := range sessionIDs {
		s, gErr := m.store.GetSession(ctx, id)
		if gErr != nil || s.IsSuper || s.Status == core.SessionArchived || s.Status == core.SessionRunning || m.isSessionSlotRunning(s.ID) {
			continue
		}
		if hit, ok := sumMap[id]; ok {
			s.Summary = compactSummary(hit.Summary, s.Title, 140)
		}
		effCnt := m.resolveEffectiveMessageCount(s, msgCounts, indexOK)
		if effCnt > 0 {
			s.MessageCount = effCnt
		}
		if isUnstartedInteractiveDraft(s, effCnt, firstMsgs[id], now) {
			continue
		}

		needsCat := !s.CategoryLocked && s.Category == ""
		needsProj := len(projects) > 0 && s.ProjectID == "" && !s.ProjectLocked
		needsTitle := !s.TitleLocked && isWeakSessionTitleOrSummary(s)
		if !needsCat && !needsProj && !needsTitle {
			continue
		}

		var (
			ruleCat      core.SessionCategory
			ruleTags     []string
			catConfident bool
			l1ProjID     string
			projConf     bool
		)
		if needsCat {
			ruleCat, ruleTags, catConfident = ClassifySessionByRules(s, effCnt, firstMsgs[id], now, false)
		}
		if needsProj {
			l1ProjID, projConf = matchSessionProjectByRules(s, normProjects, projects, firstMsgs[id], false)
		}

		// Apply confident deterministic results immediately.
		if needsCat && catConfident && ruleCat != "" {
			ruleTags = foldTagsWithLexicalMap(ruleTags, lexByKey, true)
			if updated, uErr := m.store.UpdateSessionClassificationAuto(ctx, s.ID, ruleCat, ruleTags); uErr == nil && updated {
				s.Category = ruleCat
				needsCat = false
				m.ingestMu.Lock()
				m.ingestStatus.RuleClassifiedTotal++
				m.ingestMu.Unlock()
				if ruleCat == core.SessionCategoryNoise && cfg.EffectiveAutoArchiveNoise() && canAutoArchiveNoiseSession(s, now) {
					if archived, aErr := m.store.UpdateSessionArchiveNoiseAuto(ctx, s.ID); aErr == nil && archived {
						m.ingestMu.Lock()
						m.ingestStatus.NoiseArchivedTotal++
						m.ingestMu.Unlock()
					}
					continue
				}
				if ruleCat == core.SessionCategoryNoise {
					continue
				}
			}
		}
		if needsProj && projConf && l1ProjID != "" && s.Category != core.SessionCategoryNoise {
			if updated, uErr := m.store.UpdateSessionProjectAuto(ctx, s.ID, l1ProjID); uErr == nil && updated {
				s.ProjectID = l1ProjID
				needsProj = false
				m.ingestMu.Lock()
				m.ingestStatus.ProjectsAssignedTotal++
				m.ingestMu.Unlock()
			}
		}
		if !needsCat && !needsProj && !needsTitle {
			continue
		}

		// Compliance isolation: never send corp-zone (or corp-project) sessions to a personal/external utility engine.
		if isPersonalUtil && isSessionCorpZone(s, projectsByID) {
			if needsCat {
				cat, tags, _ := ClassifySessionByRules(s, effCnt, firstMsgs[id], now, true)
				if cat != "" {
					tags = foldTagsWithLexicalMap(tags, lexByKey, true)
					if updated, uErr := m.store.UpdateSessionClassificationAuto(ctx, s.ID, cat, tags); uErr == nil && updated {
						m.ingestMu.Lock()
						m.ingestStatus.RuleClassifiedTotal++
						m.ingestMu.Unlock()
						if cat == core.SessionCategoryNoise && cfg.EffectiveAutoArchiveNoise() && canAutoArchiveNoiseSession(s, now) {
							if archived, aErr := m.store.UpdateSessionArchiveNoiseAuto(ctx, s.ID); aErr == nil && archived {
								m.ingestMu.Lock()
								m.ingestStatus.NoiseArchivedTotal++
								m.ingestMu.Unlock()
							}
						}
					}
				}
			}
			continue
		}

		// Never send an empty 0-message session with no content evidence to the LLM.
		if effCnt == 0 && strings.TrimSpace(s.Summary) == "" && s.SummaryTurnCount == 0 && strings.TrimSpace(firstMsgs[id]) == "" {
			continue
		}

		aiQueue = append(aiQueue, enrichItem{
			sess:       s,
			effCount:   effCnt,
			needsCat:   needsCat,
			needsProj:  needsProj,
			needsTitle: needsTitle,
			l1ProjID:   l1ProjID,
		})
	}

	if len(aiQueue) == 0 {
		return
	}

	catalogJSON, validProjects := "", map[string]core.Project{}
	if len(projects) > 0 {
		catalogJSON, validProjects = m.buildProjectCatalogForLLM(ctx, projects)
	}
	systemPrompt := buildBatchClassifySystemPrompt(cfg, activeDynamicCats, catalogJSON, tagSnap.sortedCanonical, true)

	inputs := make([]aiClassifyInputItem, 0, len(aiQueue))
	for _, entry := range aiQueue {
		s := entry.sess
		inputs = append(inputs, aiClassifyInputItem{
			ID:         s.ID,
			Title:      truncateRunes(compactSpaces(s.Title), 80),
			Summary:    truncateRunes(compactSpaces(s.Summary), 120),
			FirstMsg:   truncateRunes(compactSpaces(firstMsgs[s.ID]), 160),
			Repo:       meaningfulRepoTag(s.RepoPath),
			Messages:   s.MessageCount,
			NeedsTitle: entry.needsTitle,
		})
	}
	payloadBytes, _ := json.Marshal(inputs)

	runner := m.utilityRunner
	if runner == nil {
		runner = runEphemeralUtilityPrompt
	}

	select {
	case m.sumSem <- struct{}{}:
	case <-ctx.Done():
		return
	}
	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	raw, llmErr := runner(runCtx, cfg, systemPrompt, "待分类整理会话列表：\n"+string(payloadBytes))
	cancel()
	<-m.sumSem

	parsedMap := map[string]aiClassifyOutputItem{}
	if llmErr == nil {
		parsedMap = parseBatchClassifyJSON(raw)
	} else {
		m.ingestMu.Lock()
		m.ingestStatus.LastError = llmErr.Error()
		m.ingestMu.Unlock()
	}

	newlyAddedTags := 0
	for _, entry := range aiQueue {
		s := entry.sess
		// Re-check latest persisted state after the LLM round-trip so a stale classification
		// never overwrites or archives a session that became active while the LLM was running.
		latest, lErr := m.store.GetSession(ctx, s.ID)
		if lErr != nil || latest.IsSuper || latest.Status == core.SessionRunning || latest.Status == core.SessionArchived || m.isSessionSlotRunning(s.ID) {
			continue
		}
		if !s.UpdatedAt.IsZero() && !latest.UpdatedAt.Equal(s.UpdatedAt) {
			continue
		}
		item, hasAI := parsedMap[s.ID]

		effectiveCat := latest.Category
		if entry.needsCat && !latest.CategoryLocked {
			var (
				cat    core.SessionCategory
				tags   []string
				usedAI bool
			)
			if hasAI {
				cat = core.NormalizeSessionCategory(item.Category)
				tags = core.NormalizeSessionTags(item.Tags)
				if cat != "" {
					usedAI = true
				}
			}
			if cat == "" {
				cat, tags, _ = ClassifySessionByRules(s, entry.effCount, firstMsgs[s.ID], now, true)
			} else if len(tags) == 0 {
				tags = extractRuleTags(s)
			}
			tags = foldTagsWithLexicalMap(tags, lexByKey, true)
			if cat != "" {
				if updated, uErr := m.store.UpdateSessionClassificationAuto(ctx, s.ID, cat, tags); uErr == nil && updated {
					effectiveCat = cat
					m.ingestMu.Lock()
					if usedAI {
						m.ingestStatus.AIClassifiedTotal++
					} else {
						m.ingestStatus.RuleClassifiedTotal++
					}
					for _, t := range tags {
						k := tagLexicalKey(t)
						if k != "" && !m.ingestKnownTags[k] {
							m.ingestKnownTags[k] = true
							newlyAddedTags++
						}
					}
					m.ingestMu.Unlock()
				}
			}
		}

		// Auto-archive noise sessions (user decision #2: A), respecting the freshness grace window.
		if effectiveCat == core.SessionCategoryNoise && cfg.EffectiveAutoArchiveNoise() && canAutoArchiveNoiseSession(latest, time.Now().UTC()) {
			if archived, aErr := m.store.UpdateSessionArchiveNoiseAuto(ctx, s.ID); aErr == nil && archived {
				m.ingestMu.Lock()
				m.ingestStatus.NoiseArchivedTotal++
				m.ingestMu.Unlock()
			}
		}

		// Polish weak titles & summaries in the same LLM pass.
		if entry.needsTitle && hasAI && effectiveCat != core.SessionCategoryNoise {
			genTitle := preserveAlertPrefix(s.Title, strings.Trim(strings.TrimSpace(item.Title), "\"'“”`"))
			genTitle = truncateRunes(genTitle, 44)
			genSummary := truncateRunes(strings.Trim(strings.TrimSpace(item.Summary), "\"'“”`"), 140)
			if genTitle != "" {
				turnCnt := s.MessageCount
				if turnCnt < 1 {
					turnCnt = 1
				}
				if updated, tErr := m.store.UpdateSessionTitleAuto(ctx, s.ID, genTitle, turnCnt); tErr == nil && updated {
					m.ingestMu.Lock()
					m.ingestStatus.TitlesPolishedTotal++
					m.ingestMu.Unlock()
					sumToStore := genSummary
					if sumToStore == "" {
						sumToStore = s.Summary
					}
					_ = m.store.UpsertSummaryWithWorkdir(ctx, s.ID, genTitle, s.Zone, sumToStore, s.RepoPath)
				}
			} else if genSummary != "" {
				_ = m.store.UpsertSummaryWithWorkdir(ctx, s.ID, s.Title, s.Zone, genSummary, s.RepoPath)
			}
		}

		// Auto-assign project on high confidence (never for noise).
		if entry.needsProj && effectiveCat != core.SessionCategoryNoise {
			chosenProjID := entry.l1ProjID
			if chosenProjID == "" && hasAI {
				candID := strings.TrimSpace(item.ProjectID)
				conf := strings.ToLower(strings.TrimSpace(item.ProjectConfidence))
				if _, valid := validProjects[candID]; valid && conf == "high" {
					chosenProjID = candID
				}
			}
			if chosenProjID != "" {
				if updated, pErr := m.store.UpdateSessionProjectAuto(ctx, s.ID, chosenProjID); pErr == nil && updated {
					m.ingestMu.Lock()
					m.ingestStatus.ProjectsAssignedTotal++
					m.ingestMu.Unlock()
				}
			}
		}
	}

	if newlyAddedTags > 0 {
		m.ingestMu.Lock()
		m.ingestStatus.NewTagsSinceMerge += newlyAddedTags
		m.ingestMu.Unlock()
	}

	// Stage 3: Trigger incremental semantic tag consolidation automatically when tag entropy grows.
	m.maybeAutoConsolidateTags(ctx)
}

func (m *Manager) maybeAutoConsolidateTags(ctx context.Context) {
	cfg := m.GetUtilityConfig()
	if !cfg.EffectiveAutoConsolidateTags() || m.closed.Load() || m.isDraining() || ctx.Err() != nil {
		return
	}
	threshold := cfg.EffectiveTagMergeThreshold()

	m.ingestMu.Lock()
	newCount := m.ingestStatus.NewTagsSinceMerge
	lastMerge := m.ingestStatus.LastAutoTagMergeAt
	totalKnown := len(m.ingestKnownTags)
	m.ingestMu.Unlock()

	if lastMerge != nil && time.Since(*lastMerge) < autoTagMergeMinGap {
		return
	}
	if newCount < threshold && !(totalKnown >= autoTagMergeTotalFloor && lastMerge == nil) {
		return
	}

	// Avoid colliding with a user-initiated batch classify job.
	m.sumMu.Lock()
	busy := m.batchClassify.Running
	m.sumMu.Unlock()
	if busy {
		return
	}

	m.ingestMu.Lock()
	m.ingestStatus.CurrentBatch = "正在自动归并相似标签..."
	m.ingestMu.Unlock()

	tRes, err := m.consolidateTagsSemanticAIWithOptions(ctx, false, nil)
	now := time.Now().UTC()
	m.ingestMu.Lock()
	m.ingestStatus.LastAutoTagMergeAt = &now
	m.ingestStatus.NewTagsSinceMerge = 0
	if err != nil {
		m.ingestStatus.LastError = err.Error()
	} else {
		m.ingestStatus.AutoTagsMergedTotal += tRes.TagsMerged
	}
	m.ingestMu.Unlock()

	if err == nil && (len(tRes.Records) > 0 || len(tRes.CategoryRecords) > 0) {
		m.sumMu.Lock()
		m.lastTagConsolidations = tRes.Records
		m.lastCategoryConsolidations = tRes.CategoryRecords
		m.batchClassify.CanUndoTagConsolidation = true
		m.sumMu.Unlock()
	}
}

// inferOriginHostFromPath extracts the source host name for an external session path
// (`<dataDir>/imported/<host>/<adapter>/...` -> `<host>`, otherwise `"cloud"`).
func (m *Manager) inferOriginHostFromPath(sourcePath string) string {
	if sourcePath == "" {
		return "cloud"
	}
	importedRoot := filepath.Clean(filepath.Join(m.dataDir, "imported"))
	clean := filepath.Clean(sourcePath)
	prefix := importedRoot + string(filepath.Separator)
	if strings.HasPrefix(clean, prefix) {
		rel := strings.TrimPrefix(clean, prefix)
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) > 0 && strings.TrimSpace(parts[0]) != "" {
			return strings.ToLower(strings.TrimSpace(parts[0]))
		}
	}
	return "cloud"
}

// ReconcileExternalSessionsSummary ensures external summary records exist for tests/audit.
func resolveFirstUserMessage(events []core.CanonicalEvent) string {
	for _, ev := range events {
		if ev.Type != core.EventUserMessage {
			continue
		}
		var p map[string]any
		if json.Unmarshal(ev.Payload, &p) == nil {
			if txt := strings.TrimSpace(stringField(p, "text")); txt != "" {
				return txt
			}
		}
	}
	return ""
}
