package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/config"
	"github.com/TyrantLucifer/axon/internal/configstore"
	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker/cli"
)

const summarySystemPrompt = `你是资深研发工作台的会话标题、摘要与分类提炼助手。
根据给定的对话摘录，提炼：
1. title：8~18个中文字符（可含必要英文术语/编号），一眼看出“具体对象 + 做了什么/核心结论”。禁止使用“讨论了”、“帮我查一下”、“机器人通知”、完整 URL 或空泛词汇；如果原标题带 [P0]/[P1]/[P2] 级别前缀，请保留该前缀并精炼后续内容。
2. summary：24~60个中文字符，一句完整的话说明本会话排查/开发了什么、最终结论或当前卡点。
3. category：从以下 6 个固定枚举中精确选 1 个：
   - "coding"：代码开发、重构、UI/功能实现、单测、架构改造
   - "debug"：故障排查、报错分析、Bug 修复、告警值班
   - "research"：项目了解、技术调研、原理/方案分析、文档问答
   - "ops"：数据清洗/回捞、调度/YARN/HDFS/SQL、部署发布、配置安装、流程审批
   - "delegation"：专家委派子任务、内部审计回报
   - "noise"：空对话、纯打招呼/测模型（如“你是谁”“你是什么模型”）、无实质内容的短测试
4. tags：1~3 个简短中文或英文关键词标签（每个不超过 10 字，如 ["Backend","UI"]）。

必须严格只输出一行合法 JSON，不要输出任何额外解释或代码块标记：
{"title":"...","summary":"...","category":"coding","tags":["..."]}`

type utilityPromptRunner func(ctx context.Context, cfg core.UtilityConfig, systemPrompt, userPrompt string) (string, error)

// GetUtilityConfig returns the active auxiliary LLM configuration.
func (m *Manager) GetUtilityConfig() core.UtilityConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cfg := m.utilityCfg
	if strings.TrimSpace(cfg.Engine) == "" {
		cfg.Engine = "pi"
	}
	if strings.TrimSpace(cfg.Thinking) == "" {
		cfg.Thinking = "off"
	}
	return cfg
}

// UpdateUtilityConfig updates the in-memory auxiliary LLM config and persists it to config.json if configured.
func (m *Manager) UpdateUtilityConfig(next core.UtilityConfig) (core.UtilityConfig, error) {
	next.Engine = strings.ToLower(strings.TrimSpace(next.Engine))
	if next.Engine == "" {
		next.Engine = "pi"
	}
	next.Model = strings.TrimSpace(next.Model)
	next.Thinking = strings.TrimSpace(next.Thinking)
	if next.Thinking == "" {
		next.Thinking = "off"
	}
	if next.ConsolidateModel != nil {
		next.ConsolidateModel.Engine = strings.ToLower(strings.TrimSpace(next.ConsolidateModel.Engine))
		next.ConsolidateModel.Model = strings.TrimSpace(next.ConsolidateModel.Model)
		next.ConsolidateModel.Thinking = strings.TrimSpace(next.ConsolidateModel.Thinking)
		if next.ConsolidateModel.Engine == "" && next.ConsolidateModel.Model == "" && next.ConsolidateModel.Thinking == "" {
			next.ConsolidateModel = nil
		}
	}
	if next.TagMergeThreshold < 0 {
		next.TagMergeThreshold = 0
	} else if next.TagMergeThreshold > 200 {
		next.TagMergeThreshold = 200
	}
	next.Prompts.ClassifyGuidance = strings.TrimSpace(next.Prompts.ClassifyGuidance)
	next.Prompts.SummaryOverride = strings.TrimSpace(next.Prompts.SummaryOverride)
	next.Prompts.ClassifyOverride = strings.TrimSpace(next.Prompts.ClassifyOverride)
	next.Prompts.TagMergeOverride = strings.TrimSpace(next.Prompts.TagMergeOverride)
	next.Prompts.CategoryOverride = strings.TrimSpace(next.Prompts.CategoryOverride)
	next.Prompts.ProtectedTags = cleanStringList(next.Prompts.ProtectedTags, 40)
	next.Prompts.LockedCategories = normalizeLockedCategories(next.Prompts.LockedCategories)

	m.mu.Lock()
	// Preserve existing policy booleans when a legacy caller omits pointer fields.
	prev := m.utilityCfg
	if next.AutoAdoptUploads == nil {
		v := prev.EffectiveAutoAdoptUploads()
		next.AutoAdoptUploads = &v
	}
	if next.AutoAdoptCloudLocal == nil {
		v := prev.EffectiveAutoAdoptCloudLocal()
		next.AutoAdoptCloudLocal = &v
	}
	if next.AutoClassifyAdopted == nil {
		v := prev.EffectiveAutoClassifyAdopted()
		next.AutoClassifyAdopted = &v
	}
	if next.AutoArchiveNoise == nil {
		v := prev.EffectiveAutoArchiveNoise()
		next.AutoArchiveNoise = &v
	}
	if next.AutoConsolidateTags == nil {
		v := prev.EffectiveAutoConsolidateTags()
		next.AutoConsolidateTags = &v
	}
	if next.TagMergeThreshold == 0 {
		next.TagMergeThreshold = prev.EffectiveTagMergeThreshold()
	}
	m.utilityCfg = next
	cfgPath := m.configPath
	m.mu.Unlock()

	if cfgPath != "" {
		if err := configstore.Update(cfgPath, func(diskCfg *config.Config) error {
			diskCfg.Utility = next
			return nil
		}); err != nil {
			return next, fmt.Errorf("persist utility config: %w", err)
		}
	}
	return next, nil
}

func cleanStringList(raw []string, maxCount int) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		s := strings.TrimSpace(r)
		if s == "" {
			continue
		}
		k := strings.ToLower(s)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, truncateRunes(s, 24))
		if maxCount > 0 && len(out) >= maxCount {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// RenameSession manually renames a session and locks its title so automatic summarization will not overwrite it.
func (m *Manager) RenameSession(ctx context.Context, sessionID, newTitle string) (core.Session, error) {
	title := strings.TrimSpace(newTitle)
	if title == "" {
		return core.Session{}, fmt.Errorf("title must not be empty")
	}
	title = truncateRunes(strings.ReplaceAll(title, "\n", " "), 64)

	sess, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return core.Session{}, err
	}
	sess.Title = title
	sess.TitleLocked = true
	if err := m.store.UpdateSession(ctx, sess); err != nil {
		return core.Session{}, err
	}
	if sums, err := m.store.GetSummariesByIDs(ctx, []string{sessionID}); err == nil {
		if hit, ok := sums[sessionID]; ok {
			sess.Summary = hit.Summary
			_ = m.store.UpsertSummaryWithWorkdir(ctx, sessionID, title, sess.Zone, hit.Summary, hit.Workdir)
		} else {
			_ = m.store.UpsertSummaryWithWorkdir(ctx, sessionID, title, sess.Zone, "", sess.RepoPath)
		}
	}
	return sess, nil
}

// maybeAutoSummarizeAsync triggers lightweight LLM summarization in the background after turn completion
// on turn 1 or every 3 subsequent turns, never blocking the main turn path.
func (m *Manager) maybeAutoSummarizeAsync(sessionID string) {
	cfg := m.GetUtilityConfig()
	if !cfg.AutoSummarize {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()

		sess, err := m.store.GetSession(ctx, sessionID)
		if err != nil {
			return
		}
		slot, err := m.getOrCreateSlot(sessionID)
		if err != nil {
			return
		}
		events, err := slot.log.Replay(0)
		if err != nil || len(events) == 0 {
			return
		}
		userTurns := countUserTurns(events)
		if userTurns == 0 {
			return
		}
		// Trigger on first completed turn, or every 3 turns thereafter to track topic evolution.
		if sess.SummaryTurnCount > 0 && userTurns < sess.SummaryTurnCount+3 {
			return
		}
		if _, err := m.SummarizeSession(ctx, sessionID, false); err != nil {
			log.Printf("auto-summarize session %s skipped/failed: %v", sessionID, err)
		}
	}()
}

// SummarizeSession runs the configured fast Utility LLM to generate a crisp title and 1-line summary
// for the given session. If force==false and the user manually renamed the session (TitleLocked),
// only the summary is updated while preserving the user's title.
func (m *Manager) SummarizeSession(ctx context.Context, sessionID string, force bool) (core.Session, error) {
	sess, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return core.Session{}, err
	}

	m.sumMu.Lock()
	if m.sumInFlight == nil {
		m.sumInFlight = map[string]bool{}
	}
	if m.sumInFlight[sessionID] {
		m.sumMu.Unlock()
		return sess, fmt.Errorf("session %s is already being summarized", sessionID)
	}
	m.sumInFlight[sessionID] = true
	m.sumMu.Unlock()
	defer func() {
		m.sumMu.Lock()
		delete(m.sumInFlight, sessionID)
		m.sumMu.Unlock()
	}()

	// Bound concurrent summarizations to avoid devbox CPU/API bursts.
	select {
	case m.sumSem <- struct{}{}:
		defer func() { <-m.sumSem }()
	case <-ctx.Done():
		return sess, ctx.Err()
	}

	slot, err := m.getOrCreateSlot(sessionID)
	if err != nil {
		return sess, err
	}
	events, err := slot.log.Replay(0)
	if err != nil {
		return sess, err
	}
	if len(events) == 0 {
		return sess, fmt.Errorf("会话暂无对话内容，无法总结")
	}

	projName := ""
	var (
		projects        []core.Project
		validProjects   map[string]core.Project
		autoProjectHint string
		l1ProjectID     string
	)
	if sess.ProjectID != "" {
		if p, pErr := m.store.GetProject(ctx, sess.ProjectID); pErr == nil {
			projName = p.Name
		}
	} else if !sess.ProjectLocked && !sess.IsSuper {
		if list, pErr := m.store.ListProjects(ctx); pErr == nil && len(list) > 0 {
			projects = list
			l1ProjectID, _ = matchSessionProjectByRules(sess, precomputeNormalizedProjects(projects), projects, "", false)
			if l1ProjectID == "" {
				autoProjectHint, validProjects = m.buildProjectCatalogForLLM(ctx, projects)
			}
		}
	}
	digest, userTurns := buildSummaryDigest(sess, projName, events)
	if strings.TrimSpace(digest) == "" {
		return sess, fmt.Errorf("会话暂无可总结的文本内容")
	}

	cfg := m.GetUtilityConfig()
	runner := m.utilityRunner
	if runner == nil {
		runner = runEphemeralUtilityPrompt
	}

	var (
		tagSnap           tagSnapshot
		activeDynamicCats []string
	)
	if !sess.CategoryLocked && !sess.IsSuper {
		if allSessions, lErr := m.store.ListSessions(ctx, 0); lErr == nil {
			safeSessions := filterSessionsForUtilityLLM(allSessions, m.isUtilityEnginePersonal(), m.loadProjectsByID(ctx))
			tagSnap = buildCanonicalTagSnapshot(safeSessions)
			activeDynamicCats = buildActiveDynamicCategories(safeSessions)
		}
	}
	sysPrompt := buildSummarySystemPrompt(cfg, activeDynamicCats, autoProjectHint, tagSnap.sortedCanonical)

	raw, err := runner(ctx, cfg, sysPrompt, digest)
	if err != nil {
		return sess, fmt.Errorf("辅助模型总结失败（%s）: %w", cfg.Engine, err)
	}
	genTitle, genSummary, genCat, genTags, genProjID, genProjConf, ok := parseSummaryJSONExtended(raw)
	if !ok {
		return sess, fmt.Errorf("辅助模型返回格式无法解析: %s", truncateRunes(strings.TrimSpace(raw), 120))
	}
	genTags = foldTagsWithLexicalMap(genTags, tagSnap.lexicalCanonByKey, false)

	// Preserve [P0]/[P1]/[P2] urgency tags if the original session was an alert.
	genTitle = preserveAlertPrefix(sess.Title, genTitle)
	genTitle = truncateRunes(strings.TrimSpace(genTitle), 44)
	genSummary = truncateRunes(strings.TrimSpace(genSummary), 140)

	// Field-level metadata patch so summarization NEVER clobbers concurrent runtime fields
	// (status, active worker, native_session_id, updated_at, etc.).
	latest, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return sess, err
	}
	var patch core.SessionSummaryMetaPatch
	if genTitle != "" && (force || !latest.TitleLocked) {
		latest.Title = genTitle
		t := genTitle
		patch.Title = &t
		if force {
			latest.TitleLocked = false
			f := false
			patch.TitleLocked = &f
		}
	}
	if !latest.CategoryLocked && !latest.IsSuper {
		if genCat != "" {
			latest.Category = genCat
			c := genCat
			patch.Category = &c
		}
		if len(genTags) > 0 {
			latest.Tags = genTags
			tg := append([]string(nil), genTags...)
			patch.Tags = &tg
		}
	}
	if latest.ProjectID == "" && !latest.ProjectLocked && !latest.IsSuper && genCat != core.SessionCategoryNoise {
		if l1ProjectID != "" {
			latest.ProjectID = l1ProjectID
			pid := l1ProjectID
			patch.ProjectID = &pid
		} else if genProjID != "" && strings.EqualFold(genProjConf, "high") {
			if _, valid := validProjects[genProjID]; valid {
				latest.ProjectID = genProjID
				pid := genProjID
				patch.ProjectID = &pid
			}
		}
	}
	if userTurns < 1 {
		userTurns = 1
	}
	latest.SummaryTurnCount = userTurns
	stc := userTurns
	patch.SummaryTurnCount = &stc
	if err := m.store.UpdateSessionSummaryMeta(ctx, sessionID, patch); err != nil {
		return sess, err
	}
	if genSummary != "" {
		latest.Summary = genSummary
		_ = m.store.UpsertSummaryWithWorkdir(ctx, sessionID, latest.Title, latest.Zone, genSummary, latest.RepoPath)
	}
	return latest, nil
}

// GetBatchSummarizeStatus returns the current or most recent batch summarization status.
func (m *Manager) GetBatchSummarizeStatus() core.BatchSummarizeStatus {
	m.sumMu.Lock()
	defer m.sumMu.Unlock()
	return m.batchSum
}

// StartBatchSummarize launches a background job to re-title and summarize existing sessions.
// When onlyWeak==true, it targets sessions that haven't been LLM-summarized yet or have generic/URL/alert titles.
func (m *Manager) StartBatchSummarize(ctx context.Context, onlyWeak bool, limit int) (core.BatchSummarizeStatus, error) {
	if limit <= 0 || limit > 200 {
		limit = 60
	}
	m.sumMu.Lock()
	if m.batchSum.Running {
		st := m.batchSum
		m.sumMu.Unlock()
		return st, nil
	}
	m.sumMu.Unlock()

	sessions, err := m.store.ListSessions(ctx, limit)
	if err != nil {
		return core.BatchSummarizeStatus{}, err
	}
	ids := make([]string, 0, len(sessions))
	for _, s := range sessions {
		ids = append(ids, s.ID)
	}
	sumMap, _ := m.store.GetSummariesByIDs(ctx, ids)

	var targets []core.Session
	for _, s := range sessions {
		if hit, ok := sumMap[s.ID]; ok {
			s.Summary = hit.Summary
		}
		if s.TitleLocked && onlyWeak {
			continue
		}
		if !onlyWeak || isWeakSessionTitleOrSummary(s) {
			targets = append(targets, s)
		}
	}

	now := time.Now().UTC()
	m.sumMu.Lock()
	m.batchSum = core.BatchSummarizeStatus{
		Running:   len(targets) > 0,
		Total:     len(targets),
		StartedAt: &now,
	}
	if len(targets) == 0 {
		fin := time.Now().UTC()
		m.batchSum.FinishedAt = &fin
	}
	initStatus := m.batchSum
	m.sumMu.Unlock()

	if len(targets) == 0 {
		return initStatus, nil
	}

	go func(list []core.Session) {
		for _, s := range list {
			m.sumMu.Lock()
			m.batchSum.CurrentTitle = s.Title
			m.sumMu.Unlock()

			runCtx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
			_, sErr := m.SummarizeSession(runCtx, s.ID, !onlyWeak)
			cancel()

			m.sumMu.Lock()
			m.batchSum.Done++
			if sErr != nil {
				if strings.Contains(sErr.Error(), "暂无") {
					m.batchSum.Skipped++
				} else {
					m.batchSum.Failed++
					m.batchSum.LastError = sErr.Error()
				}
			} else {
				m.batchSum.Updated++
			}
			m.sumMu.Unlock()
		}
		fin := time.Now().UTC()
		m.sumMu.Lock()
		m.batchSum.Running = false
		m.batchSum.CurrentTitle = ""
		m.batchSum.FinishedAt = &fin
		m.sumMu.Unlock()
	}(targets)

	return initStatus, nil
}

func isWeakSessionTitleOrSummary(s core.Session) bool {
	if s.SummaryTurnCount == 0 {
		return true
	}
	t := strings.TrimSpace(s.Title)
	lower := strings.ToLower(t)
	if t == "" || t == s.ID || t == "新对话" || t == "未命名会话" ||
		strings.Contains(lower, "http://") || strings.Contains(lower, "https://") ||
		strings.Contains(t, "机器人通知") || strings.HasPrefix(lower, "review") {
		return true
	}
	sum := strings.TrimSpace(s.Summary)
	return sum == "" || strings.HasPrefix(sum, "[user]")
}

func countUserTurns(events []core.CanonicalEvent) int {
	n := 0
	for _, ev := range events {
		if ev.Type == core.EventUserMessage {
			n++
		}
	}
	return n
}

func buildSummaryDigest(sess core.Session, projName string, events []core.CanonicalEvent) (string, int) {
	var users []string
	var assistants []string
	var decisions []string
	var curAgent strings.Builder
	var files []string
	seenFiles := map[string]bool{}

	flushAgent := func() {
		txt := strings.TrimSpace(curAgent.String())
		if txt != "" {
			assistants = append(assistants, txt)
		}
		curAgent.Reset()
	}

	for _, ev := range events {
		var p map[string]any
		_ = json.Unmarshal(ev.Payload, &p)

		switch ev.Type {
		case core.EventUserMessage:
			flushAgent()
			if ev.SourceSurface == "super_callback" {
				continue
			}
			txt := stripDelegationAndGuardrailNoise(stringField(p, "text"))
			if txt != "" {
				users = append(users, txt)
			}
		case core.EventDecisionCard:
			flushAgent()
			var card core.DecisionCard
			if json.Unmarshal(ev.Payload, &card) == nil && strings.TrimSpace(card.Summary) != "" {
				decisions = append(decisions, fmt.Sprintf("【决策卡：%s】%s", strings.TrimSpace(card.Title), truncateRunes(compactSpaces(card.Summary), 360)))
			}
		case core.EventDecisionUpdated:
			var card core.DecisionCard
			if json.Unmarshal(ev.Payload, &card) == nil && card.State != core.DecisionStatePending {
				if strings.TrimSpace(card.PickedOption) != "" || strings.TrimSpace(card.PickedNote) != "" {
					decisions = append(decisions, fmt.Sprintf("【决策确认：%s】%s %s", strings.TrimSpace(card.Title), strings.TrimSpace(card.PickedOption), strings.TrimSpace(card.PickedNote)))
				}
			}
		case core.EventWorkerDelta:
			if d := stringField(p, "delta"); d != "" {
				curAgent.WriteString(d)
			}
		case core.EventWorkerToolCall:
			flushAgent()
			if fp := strings.TrimSpace(stringField(p, "path")); fp != "" && len(files) < 6 {
				base := filepath.Base(fp)
				if !seenFiles[base] {
					seenFiles[base] = true
					files = append(files, base)
				}
			}
		case core.EventWorkerSwitched:
			flushAgent()
		}
	}
	flushAgent()

	if len(users) == 0 && len(assistants) == 0 && len(decisions) == 0 {
		return "", 0
	}

	// Prefer post-tool final conclusion rather than pre-tool narration.
	finalConclusion := extractPostToolConclusionAllowShort(events, 700)
	entities := extractDeterministicEntities(sess.Title, strings.Join(users, " "), finalConclusion, strings.Join(decisions, " "))

	var b strings.Builder
	if projName != "" {
		fmt.Fprintf(&b, "所属项目：%s\n", projName)
	}
	if sess.Title != "" {
		fmt.Fprintf(&b, "原标题：%s\n", truncateRunes(sess.Title, 80))
	}
	if len(entities) > 0 {
		fmt.Fprintf(&b, "关键实体（请在摘要中优先保留任务号/MR/模块）：%s\n", strings.Join(entities, ", "))
	}
	if len(files) > 0 {
		fmt.Fprintf(&b, "涉及文件：%s\n", strings.Join(files, ", "))
	}

	b.WriteString("\n【用户核心诉求（已清洗系统/红线模板）】\n")
	if len(users) > 0 {
		fmt.Fprintf(&b, "首轮：%s\n", truncateRunes(compactSpaces(users[0]), 360))
		if len(users) >= 3 {
			fmt.Fprintf(&b, "后续：%s\n", truncateRunes(compactSpaces(users[len(users)-2]), 220))
		}
		if len(users) >= 2 {
			fmt.Fprintf(&b, "最新：%s\n", truncateRunes(compactSpaces(users[len(users)-1]), 300))
		}
	}

	if len(decisions) > 0 {
		b.WriteString("\n【决策卡与最终拍板结论】\n")
		startIdx := 0
		if len(decisions) > 3 {
			startIdx = len(decisions) - 3
		}
		for _, d := range decisions[startIdx:] {
			fmt.Fprintf(&b, "- %s\n", d)
		}
	}

	if finalConclusion != "" {
		b.WriteString("\n【助手最终结论】\n")
		fmt.Fprintf(&b, "%s\n", truncateRunes(compactSpaces(finalConclusion), 700))
	} else if len(assistants) > 0 {
		b.WriteString("\n【助手分析与结论】\n")
		fmt.Fprintf(&b, "%s\n", truncateRunes(compactSpaces(assistants[len(assistants)-1]), 600))
	}

	return b.String(), len(users)
}

func stringField(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	v, _ := m[k].(string)
	return v
}

func compactSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

var alertPrefixRe = regexp.MustCompile(`^\[(P[0-2])\]\s*`)

func preserveAlertPrefix(oldTitle, newTitle string) string {
	oldTitle = strings.TrimSpace(oldTitle)
	newTitle = strings.TrimSpace(newTitle)
	if newTitle == "" {
		return oldTitle
	}
	m := alertPrefixRe.FindStringSubmatch(oldTitle)
	if len(m) < 2 {
		return newTitle
	}
	prefix := "[" + m[1] + "] "
	if alertPrefixRe.MatchString(newTitle) {
		return newTitle
	}
	return prefix + newTitle
}

func parseSummaryJSON(raw string) (title, summary string, ok bool) {
	t, s, _, _, valid := parseSummaryJSONDetailed(raw)
	return t, s, valid
}

func parseSummaryJSONDetailed(raw string) (title, summary string, category core.SessionCategory, tags []string, ok bool) {
	t, s, c, tg, _, _, valid := parseSummaryJSONExtended(raw)
	return t, s, c, tg, valid
}

func parseSummaryJSONExtended(raw string) (title, summary string, category core.SessionCategory, tags []string, projectID, projectConf string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", "", nil, "", "", false
	}
	// Strip markdown fences if model wrapped JSON.
	if idx := strings.Index(s, "{"); idx >= 0 {
		if end := strings.LastIndex(s, "}"); end > idx {
			s = s[idx : end+1]
		}
	}
	var parsed struct {
		Title             string   `json:"title"`
		Summary           string   `json:"summary"`
		Category          string   `json:"category"`
		Tags              []string `json:"tags"`
		ProjectID         string   `json:"project_id"`
		ProjectConfidence string   `json:"project_confidence"`
	}
	if err := json.Unmarshal([]byte(s), &parsed); err != nil {
		return "", "", "", nil, "", "", false
	}
	title = strings.Trim(strings.TrimSpace(parsed.Title), "\"'“”`")
	summary = strings.Trim(strings.TrimSpace(parsed.Summary), "\"'“”`")
	category = core.NormalizeSessionCategory(parsed.Category)
	tags = core.NormalizeSessionTags(parsed.Tags)
	projectID = strings.TrimSpace(parsed.ProjectID)
	projectConf = strings.ToLower(strings.TrimSpace(parsed.ProjectConfidence))
	if title == "" && summary == "" {
		return "", "", "", nil, "", "", false
	}
	return title, summary, category, tags, projectID, projectConf, true
}

// runEphemeralUtilityPrompt executes a fast, isolated, non-persistent one-shot completion
// using the unified CLI driver helper without polluting any native session history.
func runEphemeralUtilityPrompt(ctx context.Context, cfg core.UtilityConfig, systemPrompt, userPrompt string) (string, error) {
	return cli.RunEphemeral(ctx, cfg.Engine, cfg.Model, cfg.Thinking, systemPrompt, userPrompt)
}
