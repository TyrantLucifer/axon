package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TyrantLucifer/axon/internal/core"
)

const batchClassifySystemPrompt = `你是研发智能体工作台 Axon 的历史会话内容分类器。
给定一批历史会话（含 id、标题、摘要、首轮提问、代码目录、消息条数），请逐条判断每条会话最匹配的 category 和 1~2 个简短中文/英文主题标签 tags。

category 必须且只能从以下 6 个枚举值中选择 1 个：
- "coding"：功能开发、重构、UI/前端/后端实现、单测、架构改造、代码编写
- "debug"：故障排查、报错定位、Bug 修复、线上告警值班、崩溃分析
- "research"：了解项目结构、技术原理、方案对比、代码评审/评价、文档总结、知识问答
- "ops"：数据清洗/回捞、HDFS/YARN/SQL/脚本任务、部署升级、环境安装、DNS/配置、飞书/审批/流程操作
- "delegation"：子智能体委派任务、审计回报、自动化子流程
- "noise"：无实质价值的短测试、纯打招呼/问模型名称（如“你是谁”“你是什么模型”）、未收到回复的中断空对话、玩具重复测试

要求：
1. 严格只输出一个合法 JSON 数组，不要输出任何额外解释或 markdown 代码块：
[{"id":"sess_xxx","category":"coding","tags":["Axon","UI"]}]
2. 每条输入的 id 都必须出现在输出数组中。
3. 每个 tag 不超过 10 个字符，不要重复或无意义泛词（如“对话”“问题”）。`

var trivialNoiseTitles = map[string]bool{
	"hi": true, "hello": true, "hey": true, "ping": true, "pong": true,
	"test": true, "testing": true, "ok": true, "okay": true, "1": true, "123": true, "111": true,
	"你好": true, "您好": true, "哈喽": true, "在吗": true, "测试": true, "测试一下": true, "试一下": true,
	"你是谁": true, "你是谁？": true, "你是谁?": true,
	"你是什么模型": true, "你是什么模型？": true, "你是什么模型?": true,
	"什么模型": true, "什么模型？": true, "什么模型?": true,
	"你是哪个模型": true, "你是哪个模型？": true, "你是哪个模型?": true,
	"who are you": true, "who are you?": true, "what model are you": true, "what model are you?": true,
	"?": true, "？": true, "。": true, ".": true,
}

var genericRepoNames = func() map[string]bool {
	m := map[string]bool{
		"": true, ".": true, "/": true, "home": true, "users": true,
		"projects": true, "documents": true, "desktop": true,
		"downloads": true, "tmp": true, "temp": true, "log": true, "logs": true,
		"test": true, "test1": true, "test2": true, "test3": true, "demo": true,
		".claude": true, ".codex": true, ".axon": true, "codex": true,
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		base := strings.ToLower(filepath.Base(strings.TrimRight(home, "/")))
		if base != "" {
			m[base] = true
		}
	}
	return m
}()

var (
	debugKeywords = []string{
		"排查", "报错", "异常", "故障", "崩溃", "crash", "bug", "error", "panic", "exception",
		"oncall", "告警", "[p0]", "[p1]", "[p2]", "失败", "卡住", "死锁", "修复", "fix", "诊断",
		"timeout", "超时", "oom", "500", "404", "403", "挂了", "为什么不", "无法", "打不开", "报错了",
	}
	opsKeywords = []string{
		"清洗", "回捞", "clean_", "datacard", "hdfs", "yarn", "pyspark", "spark", "sql", "hive",
		"部署", "发布", "上线", "升级", "巡检", "监控", "飞书", "审批", "导出", "同步", "迁移",
		"安装", "dns", "配置", "权限", "账号", "token", "定时", "cron", "docker", "k8s", "pod",
		"集群", "机器", "环境", "脚本", "批处理", "提交任务", "提个", "重跑", "合版",
	}
	codingKeywords = []string{
		"实现", "开发", "重构", "架构", "代码", "组件", "接口", "api", "ui", "css", "样式", "下拉",
		"前端", "后端", "优化", "编写", "新增", "支持", "改造", "页面", "单测", "测试用", "pr", "mr",
		"diff", "git", "build", "编译", "函数", "模块", "字段", "表结构", "migration", "sdk", "cli",
		"按钮", "弹窗", "布局", "交互", "分类", "筛选", "虚拟列表", "写一个", "帮我写", "加上", "补齐",
	}
	researchKeywords = []string{
		"了解", "介绍", "解释", "区别", "对比", "原理", "评价", "分析", "总结", "文档", "调研",
		"方案", "建议", "为什么", "怎么", "如何", "查一下", "帮我查", "什么意思", "梳理", "盘点",
		"详细", "哪些", "能不能", "可以吗", "好实现", "可行性", "看下", "看看", "评估", "review",
	}
)

const (
	freshDraftGracePeriod   = 15 * time.Minute
	noiseAutoArchiveGrace   = 10 * time.Minute
	smallEventLogInspectCap = 4096
)

func sessionIdleAge(sess core.Session, now time.Time) time.Duration {
	if now.IsZero() {
		return 0
	}
	ref := sess.UpdatedAt
	if ref.IsZero() {
		ref = sess.CreatedAt
	}
	if ref.IsZero() || !now.After(ref) {
		return 0
	}
	return now.Sub(ref)
}

func isDefaultUntitledSession(sess core.Session) bool {
	title := strings.TrimSpace(sess.Title)
	return title == "" || title == sess.ID || title == "新对话" || title == "未命名会话"
}

func isTrivialProbeTitle(title string) bool {
	lowerTitle := strings.ToLower(strings.TrimSpace(title))
	cleanProbe := strings.TrimRight(lowerTitle, "?!？！。.~ ")
	return trivialNoiseTitles[lowerTitle] || trivialNoiseTitles[cleanProbe] ||
		strings.HasPrefix(cleanProbe, "你是什么模型") ||
		strings.HasPrefix(cleanProbe, "你是哪个模型") ||
		strings.HasPrefix(cleanProbe, "你是谁") ||
		strings.HasPrefix(cleanProbe, "what model")
}

// isUnstartedInteractiveDraft reports whether sess is a freshly created native interactive
// session with zero conversation messages (e.g., user just clicked "New Session" and is still
// composing their first message). Background sweeps and AI batch classifiers must skip it.
func isUnstartedInteractiveDraft(sess core.Session, msgCount int, firstUserMsg string, now time.Time) bool {
	if sess.IsSuper || sess.ParentSessionID != "" || strings.TrimSpace(sess.ExternalKey) != "" {
		return false
	}
	if msgCount != 0 {
		return false
	}
	if strings.TrimSpace(sess.Summary) != "" || sess.SummaryTurnCount > 0 || strings.TrimSpace(firstUserMsg) != "" {
		return false
	}
	if sessionIdleAge(sess, now) > freshDraftGracePeriod {
		return false
	}
	if !isDefaultUntitledSession(sess) && isTrivialProbeTitle(sess.Title) {
		return false
	}
	return true
}

// canAutoArchiveNoiseSession enforces a uniform safety gate across Stage 1, Stage 2 AI, and
// batch classification so recently active/created sessions are never prematurely archived.
func canAutoArchiveNoiseSession(sess core.Session, now time.Time) bool {
	if sess.IsSuper || sess.Pinned || sess.CategoryLocked || sess.Status == core.SessionRunning || sess.Status == core.SessionArchived {
		return false
	}
	if !sess.UpdatedAt.IsZero() || !sess.CreatedAt.IsZero() {
		if sessionIdleAge(sess, now) <= noiseAutoArchiveGrace {
			return false
		}
	}
	return true
}

func eventLogHasConversationEvent(path string, size int64) bool {
	if size <= 0 {
		return false
	}
	if size > smallEventLogInspectCap {
		return true
	}
	data, err := os.ReadFile(path)
	if err != nil {
		// Conservative fallback: never treat an unreadable log as empty.
		return true
	}
	for _, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var hdr struct {
			Type core.EventType `json:"type"`
		}
		if json.Unmarshal(line, &hdr) != nil {
			continue
		}
		switch hdr.Type {
		case core.EventUserMessage, core.EventWorkerDelta, core.EventWorkerToolCall:
			return true
		}
	}
	return false
}

// resolveEffectiveMessageCount returns the known message count for a session, or -1 if unindexed/unknown
// (so unindexed sessions beyond timeline backfill limits are NEVER falsely marked as empty noise).
func (m *Manager) resolveEffectiveMessageCount(sess core.Session, indexedCounts map[string]int, indexOK bool) int {
	if !indexOK {
		return -1
	}
	if cnt := indexedCounts[sess.ID]; cnt > 0 {
		return cnt
	}
	if strings.TrimSpace(sess.Summary) != "" || sess.SummaryTurnCount > 0 {
		return -1
	}
	if m.dataDir != "" {
		evPath := filepath.Join(m.sessionDir(sess.ID), "events.jsonl")
		if fi, err := os.Stat(evPath); err == nil && fi.Size() > 0 {
			if eventLogHasConversationEvent(evPath, fi.Size()) {
				return -1
			}
		}
	}
	return 0
}

func (m *Manager) isSessionSlotRunning(sessionID string) bool {
	m.mu.RLock()
	slot := m.slots[sessionID]
	m.mu.RUnlock()
	if slot == nil {
		return false
	}
	slot.mu.Lock()
	running := slot.running
	slot.mu.Unlock()
	return running
}

// ClassifySessionByRules deterministically classifies a session using metadata and lightweight content heuristics.
// A negative msgCount (-1) indicates the message count is unknown/unindexed; in that case empty/turn-count noise
// heuristics are conservatively skipped so real unindexed sessions are never misclassified as noise.
// When confident is true, the category is structurally certain (delegation or clear noise) and does not need LLM inference.
func ClassifySessionByRules(sess core.Session, msgCount int, firstUserMsg string, now time.Time, includeHeuristics bool) (core.SessionCategory, []string, bool) {
	if sess.IsSuper {
		return "", nil, false
	}

	title := strings.TrimSpace(sess.Title)
	lowerTitle := strings.ToLower(title)
	summary := strings.TrimSpace(sess.Summary)
	firstMsg := strings.TrimSpace(firstUserMsg)
	tags := extractRuleTags(sess)
	hasKnownContent := summary != "" || sess.SummaryTurnCount > 0 || firstMsg != ""

	// 1. Structural delegation / subagent sessions.
	if sess.ParentSessionID != "" ||
		strings.HasPrefix(title, "[委派") ||
		strings.HasPrefix(title, "[Agent") ||
		strings.HasPrefix(lowerTitle, "audit completed") ||
		strings.HasPrefix(lowerTitle, "audit findings") ||
		strings.Contains(lowerTitle, "caller agent") ||
		strings.Contains(lowerTitle, "send_message") ||
		strings.Contains(summary, "来自主会话") {
		return core.SessionCategoryDelegation, tags, true
	}

	// 2. Clear low-value / noise sessions.
	isExternal := strings.TrimSpace(sess.ExternalKey) != ""
	age := sessionIdleAge(sess, now)

	// Brand-new native interactive session with no conversation messages yet: leave unclassified.
	if isUnstartedInteractiveDraft(sess, msgCount, firstMsg, now) {
		return "", tags, false
	}

	// Verified empty sessions only (msgCount == 0 AND no summary/turn evidence; never trigger on msgCount == -1).
	if msgCount == 0 && !hasKnownContent {
		if isExternal || age > freshDraftGracePeriod || strings.HasPrefix(lowerTitle, "codex 会话 rollout-") {
			return core.SessionCategoryNoise, nil, true
		}
		if !includeHeuristics {
			return "", tags, false
		}
	}

	// Trivial greetings / model probes / ping tests.
	if isTrivialProbeTitle(title) && ((msgCount >= 0 && msgCount <= 2) || (msgCount < 0 && sess.SummaryTurnCount <= 1)) {
		return core.SessionCategoryNoise, nil, true
	}

	// Repeated toy playground tests in /test* folders with very few known turns.
	if msgCount >= 0 && msgCount <= 2 && isPlaygroundPath(sess.RepoPath) && isExternal {
		return core.SessionCategoryNoise, nil, true
	}

	// Single unanswered short message (aborted/accidental) on verified historical/external sessions.
	if msgCount == 1 && (isExternal || age > 30*time.Minute) {
		if utf8.RuneCountInString(title) <= 20 && !containsAny(lowerTitle, debugKeywords) &&
			!containsAny(lowerTitle, opsKeywords) && !containsAny(lowerTitle, codingKeywords) {
			return core.SessionCategoryNoise, nil, true
		}
	}

	if !includeHeuristics {
		return "", tags, false
	}

	// 3. Content heuristics across title + summary + first user message.
	combined := strings.ToLower(strings.Join([]string{title, summary, truncateRunes(firstMsg, 320)}, " "))
	if strings.TrimSpace(combined) == "" || combined == strings.ToLower(sess.ID) {
		return "", tags, false
	}

	debugScore := keywordScore(combined, debugKeywords)
	opsScore := keywordScore(combined, opsKeywords)
	codingScore := keywordScore(combined, codingKeywords)
	researchScore := keywordScore(combined, researchKeywords)

	// Boost coding slightly when tied to a real repository with multi-turn work.
	if (msgCount >= 3 || msgCount < 0) && hasRealRepoPath(sess.RepoPath) {
		codingScore++
	}

	bestCat := core.SessionCategory("")
	bestScore := 0
	// Priority tie-break: debug > ops > coding > research
	for _, cand := range []struct {
		cat   core.SessionCategory
		score int
	}{
		{core.SessionCategoryDebug, debugScore},
		{core.SessionCategoryOps, opsScore},
		{core.SessionCategoryCoding, codingScore},
		{core.SessionCategoryResearch, researchScore},
	} {
		if cand.score > bestScore {
			bestScore = cand.score
			bestCat = cand.cat
		}
	}
	if bestCat != "" {
		return bestCat, tags, false
	}

	// Fallback for non-empty or unindexed historical sessions with no keyword hits.
	if msgCount > 0 || msgCount < 0 || hasKnownContent {
		if hasRealRepoPath(sess.RepoPath) && (msgCount >= 4 || msgCount < 0) {
			return core.SessionCategoryCoding, tags, false
		}
		return core.SessionCategoryResearch, tags, false
	}
	return "", tags, false
}

func extractRuleTags(sess core.Session) []string {
	var tags []string
	if repo := meaningfulRepoTag(sess.RepoPath); repo != "" {
		tags = append(tags, repo)
	}
	lowerTitle := strings.ToLower(sess.Title)
	switch {
	case strings.Contains(lowerTitle, "axon"):
		tags = append(tags, "Axon")
	case strings.Contains(lowerTitle, "feishu") || strings.Contains(sess.Title, "飞书"):
		tags = append(tags, "飞书")
	}
	return core.NormalizeSessionTags(tags)
}

func meaningfulRepoTag(repoPath string) string {
	p := strings.TrimSpace(repoPath)
	if p == "" {
		return ""
	}
	base := filepath.Base(strings.TrimRight(p, "/"))
	low := strings.ToLower(base)
	if genericRepoNames[low] {
		return ""
	}
	for _, prefix := range []string{
		"platform-fe-",
	} {
		if strings.HasPrefix(low, prefix) && len(base) > len(prefix) {
			base = base[len(prefix):]
			break
		}
	}
	return truncateRunes(base, 18)
}

func hasRealRepoPath(repoPath string) bool {
	p := strings.TrimSpace(repoPath)
	if p == "" {
		return false
	}
	base := strings.ToLower(filepath.Base(strings.TrimRight(p, "/")))
	if genericRepoNames[base] {
		return false
	}
	return strings.Contains(p, "/projects/") || strings.Contains(p, "/worktrees/")
}

func isPlaygroundPath(repoPath string) bool {
	p := strings.TrimSpace(repoPath)
	if p == "" {
		return false
	}
	base := strings.ToLower(filepath.Base(strings.TrimRight(p, "/")))
	return base == "test" || base == "test1" || base == "test2" || base == "test3" || base == "tmp" || base == "demo"
}

func containsAny(haystack string, needles []string) bool {
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}

func keywordScore(haystack string, needles []string) int {
	score := 0
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			score++
		}
	}
	return score
}

// PatchSession updates a session's title, category, tags, project, or archive state without scrambling its timeline order
// or racing against concurrent turn status transitions.
func (m *Manager) PatchSession(ctx context.Context, sessionID string, patch core.SessionPatch) (core.Session, error) {
	sess, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return core.Session{}, err
	}

	metaDirty := false
	if patch.Title != nil {
		title := strings.TrimSpace(*patch.Title)
		if title == "" {
			return core.Session{}, fmt.Errorf("title must not be empty")
		}
		sess.Title = truncateRunes(strings.ReplaceAll(title, "\n", " "), 64)
		sess.TitleLocked = true
		metaDirty = true
	}

	if patch.Category != nil {
		raw := strings.TrimSpace(*patch.Category)
		if raw == "" {
			sess.Category = ""
			sess.CategoryLocked = false
		} else {
			cat := core.NormalizeSessionCategory(raw)
			if cat == "" {
				return core.Session{}, fmt.Errorf("unsupported session category %q", raw)
			}
			sess.Category = cat
			sess.CategoryLocked = true
		}
		metaDirty = true
	}

	if patch.Tags != nil {
		sess.Tags = core.NormalizeSessionTags(*patch.Tags)
		metaDirty = true
	}

	if patch.ProjectID != nil {
		pid := strings.TrimSpace(*patch.ProjectID)
		if pid != "" {
			if _, err := m.store.GetProject(ctx, pid); err != nil {
				return core.Session{}, fmt.Errorf("project %q not found", pid)
			}
		}
		sess.ProjectID = pid
		sess.ProjectLocked = true
		metaDirty = true
	}

	if patch.Archived != nil {
		if *patch.Archived {
			if sess.IsSuper {
				return core.Session{}, fmt.Errorf("cannot archive super session")
			}
			if sess.Status == core.SessionRunning || m.isSessionSlotRunning(sessionID) {
				return core.Session{}, fmt.Errorf("cannot archive a running session")
			}
		}
	}

	if patch.Pinned != nil && sess.IsSuper {
		return core.Session{}, fmt.Errorf("super session has a fixed position")
	}

	if metaDirty {
		if err := m.store.UpdateSessionMetadata(ctx, sess); err != nil {
			return core.Session{}, err
		}
	}

	if patch.Archived != nil {
		changed, err := m.store.UpdateSessionArchiveState(ctx, sessionID, *patch.Archived)
		if err != nil {
			return core.Session{}, err
		}
		if *patch.Archived && !changed {
			latest, gErr := m.store.GetSession(ctx, sessionID)
			if gErr == nil && latest.Status == core.SessionRunning {
				return core.Session{}, fmt.Errorf("cannot archive a running session")
			}
		}
	}

	if patch.Pinned != nil {
		if err := m.store.SetSessionPinned(ctx, sessionID, *patch.Pinned); err != nil {
			return core.Session{}, err
		}
	}

	if patch.Title != nil {
		if sums, err := m.store.GetSummariesByIDs(ctx, []string{sessionID}); err == nil {
			if hit, ok := sums[sessionID]; ok {
				sess.Summary = hit.Summary
				_ = m.store.UpsertSummaryWithWorkdir(ctx, sessionID, sess.Title, sess.Zone, hit.Summary, hit.Workdir)
			} else {
				_ = m.store.UpsertSummaryWithWorkdir(ctx, sessionID, sess.Title, sess.Zone, "", sess.RepoPath)
			}
		}
	}

	return m.GetSession(ctx, sessionID)
}

// BatchManageSessions applies archive, unarchive, delete, set_category, or set_project to multiple sessions safely.
// Returns (affectedCount, actuallyDeletedIDs, error) so callers only tear down resources for deleted sessions.
func (m *Manager) BatchManageSessions(ctx context.Context, action string, sessionIDs []string, category string, projectID string) (int, []string, error) {
	act := strings.ToLower(strings.TrimSpace(action))
	switch act {
	case "archive", "unarchive", "delete", "set_category", "set_project":
	default:
		return 0, nil, fmt.Errorf("unsupported batch action %q", action)
	}

	var normCat core.SessionCategory
	if act == "set_category" && strings.TrimSpace(category) != "" {
		normCat = core.NormalizeSessionCategory(category)
		if normCat == "" {
			return 0, nil, fmt.Errorf("unsupported session category %q", category)
		}
	}
	if act == "set_project" && strings.TrimSpace(projectID) != "" {
		if _, err := m.store.GetProject(ctx, strings.TrimSpace(projectID)); err != nil {
			return 0, nil, fmt.Errorf("project %q not found", projectID)
		}
	}

	seen := make(map[string]bool, len(sessionIDs))
	affected := 0
	var deletedIDs []string
	for _, rawID := range sessionIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true

		sess, err := m.store.GetSession(ctx, id)
		if err != nil {
			continue
		}
		if sess.IsSuper && (act == "archive" || act == "delete") {
			continue
		}
		if (sess.Status == core.SessionRunning || m.isSessionSlotRunning(id)) && (act == "archive" || act == "delete") {
			continue
		}

		switch act {
		case "delete":
			if err := m.DeleteSession(ctx, id); err == nil {
				affected++
				deletedIDs = append(deletedIDs, id)
			}
		case "archive":
			if changed, err := m.store.UpdateSessionArchiveState(ctx, id, true); err == nil && changed {
				affected++
			}
		case "unarchive":
			if changed, err := m.store.UpdateSessionArchiveState(ctx, id, false); err == nil && changed {
				affected++
			}
		case "set_category":
			locked := normCat != ""
			if err := m.store.UpdateSessionClassification(ctx, id, normCat, sess.Tags, locked); err == nil {
				affected++
			}
		case "set_project":
			sess.ProjectID = strings.TrimSpace(projectID)
			sess.ProjectLocked = true
			if err := m.store.UpdateSessionMetadata(ctx, sess); err == nil {
				affected++
			}
		}
	}
	return affected, deletedIDs, nil
}

// GetBatchClassifyStatus returns live or most-recent batch classification job progress.
func (m *Manager) GetBatchClassifyStatus() core.BatchClassifyStatus {
	m.sumMu.Lock()
	defer m.sumMu.Unlock()
	return m.batchClassify
}

// StartBatchClassify classifies unlocked sessions by rules (instant, zero cost) or hybrid rules + batched Utility LLM,
// and also auto-assigns unlocked scratch sessions to matching projects by default.
func (m *Manager) StartBatchClassify(ctx context.Context, mode string, force bool, limit int) (core.BatchClassifyStatus, error) {
	return m.StartBatchClassifyWithOptions(ctx, core.BatchClassifyOptions{
		Mode:              mode,
		Force:             force,
		Limit:             limit,
		AutoAssignProject: true,
	})
}

// StartBatchClassifyWithOptions classifies unlocked sessions, optionally auto-assigns unlocked scratch sessions
// to matching Axon projects using deterministic path matching (L1) and project-catalog semantic inference (L2),
// and optionally consolidates semantically similar tags into a unified canonical tag vocabulary.
// Manually locked categories (CategoryLocked == true) and manually assigned/locked projects (ProjectLocked == true or
// already assigned) are NEVER overwritten by automated batch passes.
func (m *Manager) StartBatchClassifyWithOptions(ctx context.Context, opts core.BatchClassifyOptions) (core.BatchClassifyStatus, error) {
	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	switch mode {
	case "ai", "tags", "categories":
	default:
		mode = "rules"
	}
	force := opts.Force
	limit := opts.Limit
	autoAssignProject := opts.AutoAssignProject
	consolidateTags := opts.ConsolidateTags
	reinduceCategories := opts.ReinduceCategories
	if mode == "tags" {
		consolidateTags = true
		autoAssignProject = false
	}
	if mode == "categories" {
		consolidateTags = true
		reinduceCategories = true
		autoAssignProject = false
	}

	now := time.Now().UTC()
	// Atomically reserve the single-flight slot before doing any DB work (prevents TOCTOU duplicate jobs).
	m.sumMu.Lock()
	if m.batchClassify.Running {
		st := m.batchClassify
		m.sumMu.Unlock()
		return st, nil
	}
	m.batchClassify = core.BatchClassifyStatus{
		Running:           true,
		Mode:              mode,
		AutoAssignProject: autoAssignProject,
		ConsolidateTags:   consolidateTags,
		StartedAt:         &now,
	}
	m.sumMu.Unlock()

	transferredToGoroutine := false
	defer func() {
		if !transferredToGoroutine {
			fin := time.Now().UTC()
			m.sumMu.Lock()
			m.batchClassify.Running = false
			m.batchClassify.CurrentBatch = ""
			m.batchClassify.FinishedAt = &fin
			m.sumMu.Unlock()
		}
	}()

	sessions, err := m.store.ListSessions(ctx, 0)
	if err != nil {
		return core.BatchClassifyStatus{}, err
	}
	projectsByID := m.loadProjectsByID(ctx)
	isPersonalUtil := m.isUtilityEnginePersonal()
	promptSafeSessions := filterSessionsForUtilityLLM(sessions, isPersonalUtil, projectsByID)
	tagSnap := buildCanonicalTagSnapshot(promptSafeSessions)
	activeDynamicCats := buildActiveDynamicCategories(promptSafeSessions)

	// Dedicated semantic tag & dynamic category consolidation mode (no full-session re-classification).
	if mode == "tags" || mode == "categories" {
		if len(tagSnap.rawCounts) < 2 {
			fin := time.Now().UTC()
			st := core.BatchClassifyStatus{
				Running:          false,
				Mode:             mode,
				ConsolidateTags:  true,
				Total:            len(tagSnap.rawCounts),
				Done:             len(tagSnap.rawCounts),
				UniqueTagsBefore: len(tagSnap.rawCounts),
				UniqueTagsAfter:  len(tagSnap.rawCounts),
				StartedAt:        &now,
				FinishedAt:       &fin,
			}
			m.sumMu.Lock()
			st.CanUndoProjectAssign = len(m.lastAutoProjectAssigns) > 0
			st.CanUndoTagConsolidation = len(m.lastTagConsolidations) > 0 || len(m.lastCategoryConsolidations) > 0
			m.batchClassify = st
			m.sumMu.Unlock()
			return st, nil
		}
		batchMsg := "正在准备相似标签语义归并..."
		if reinduceCategories {
			batchMsg = "正在准备标签归并与动态主题分类重塑..."
		}
		initSt := core.BatchClassifyStatus{
			Running:          true,
			Mode:             mode,
			ConsolidateTags:  true,
			Total:            len(tagSnap.sortedCanonical),
			UniqueTagsBefore: len(tagSnap.rawCounts),
			CurrentBatch:     batchMsg,
			StartedAt:        &now,
		}
		m.sumMu.Lock()
		m.batchClassify = initSt
		m.sumMu.Unlock()

		transferredToGoroutine = true
		go m.runStandaloneTagConsolidateAI(mode, reinduceCategories, now)
		return initSt, nil
	}

	var projects []core.Project
	if autoAssignProject {
		if list, pErr := m.store.ListProjects(ctx); pErr == nil {
			projects = list
		}
	}
	normProjects := precomputeNormalizedProjects(projects)
	msgCounts, idxErr := m.store.IndexedSessionCounts(ctx)
	indexOK := idxErr == nil

	var candidates []core.Session
	for _, s := range sessions {
		if s.IsSuper || s.Status == core.SessionRunning || m.isSessionSlotRunning(s.ID) {
			continue
		}
		needsCat := !s.CategoryLocked && (force || s.Category == "")
		needsProj := autoAssignProject && len(projects) > 0 && s.ProjectID == "" && !s.ProjectLocked
		if !needsCat && !needsProj {
			continue
		}
		effCnt := m.resolveEffectiveMessageCount(s, msgCounts, indexOK)
		if isUnstartedInteractiveDraft(s, effCnt, "", now) {
			continue
		}
		candidates = append(candidates, s)
		if limit > 0 && len(candidates) >= limit {
			break
		}
	}

	if len(candidates) == 0 {
		if mode == "ai" && consolidateTags && len(tagSnap.rawCounts) >= 2 {
			initSt := core.BatchClassifyStatus{
				Running:           true,
				Mode:              "ai",
				AutoAssignProject: autoAssignProject,
				ConsolidateTags:   true,
				Total:             len(tagSnap.sortedCanonical),
				UniqueTagsBefore:  len(tagSnap.rawCounts),
				CurrentBatch:      "正在准备标签语义归类...",
				StartedAt:         &now,
			}
			m.sumMu.Lock()
			m.batchClassify = initSt
			m.sumMu.Unlock()

			transferredToGoroutine = true
			go m.runStandaloneTagConsolidateAI("ai", reinduceCategories, now)
			return initSt, nil
		}

		st := core.BatchClassifyStatus{
			Running:           false,
			Mode:              mode,
			AutoAssignProject: autoAssignProject,
			ConsolidateTags:   consolidateTags,
			StartedAt:         &now,
		}
		var tagRecords []tagConsolidationRecord
		if mode == "rules" && consolidateTags && len(tagSnap.rawCounts) >= 2 {
			if tRes, tErr := m.consolidateTagsLexical(ctx); tErr == nil {
				st.TagsMerged = tRes.TagsMerged
				st.TagSessionsUpdated = tRes.SessionsUpdated
				st.UniqueTagsBefore = tRes.UniqueBefore
				st.UniqueTagsAfter = tRes.UniqueAfter
				tagRecords = tRes.Records
				if tRes.LastError != "" {
					st.LastError = tRes.LastError
				}
			} else {
				st.LastError = tErr.Error()
			}
		}
		fin := time.Now().UTC()
		st.FinishedAt = &fin
		m.sumMu.Lock()
		if len(tagRecords) > 0 {
			m.lastTagConsolidations = tagRecords
			m.lastCategoryConsolidations = nil
		}
		st.CanUndoProjectAssign = len(m.lastAutoProjectAssigns) > 0
		st.CanUndoTagConsolidation = len(m.lastTagConsolidations) > 0 || len(m.lastCategoryConsolidations) > 0
		m.batchClassify = st
		m.sumMu.Unlock()
		return st, nil
	}

	ids := make([]string, len(candidates))
	for i, s := range candidates {
		ids[i] = s.ID
	}
	sumMap, _ := m.store.GetSummariesByIDs(ctx, ids)
	firstMsgs, _ := m.store.GetFirstUserMessagesByIDs(ctx, ids)
	effectiveCounts := make(map[string]int, len(candidates))
	for i := range candidates {
		if hit, ok := sumMap[candidates[i].ID]; ok {
			candidates[i].Summary = compactSummary(hit.Summary, candidates[i].Title, 140)
		}
		effCnt := m.resolveEffectiveMessageCount(candidates[i], msgCounts, indexOK)
		effectiveCounts[candidates[i].ID] = effCnt
		if effCnt > 0 {
			candidates[i].MessageCount = effCnt
		}
	}

	// Fast synchronous rule pass.
	if mode == "rules" {
		st := core.BatchClassifyStatus{
			Running:           false,
			Mode:              "rules",
			AutoAssignProject: autoAssignProject,
			ConsolidateTags:   consolidateTags,
			Total:             len(candidates),
			StartedAt:         &now,
		}
		lexByKey := make(map[string]string, len(tagSnap.lexicalCanonByKey))
		for k, v := range tagSnap.lexicalCanonByKey {
			lexByKey[k] = v
		}
		var assigned []autoProjectAssignRecord
		for _, s := range candidates {
			needsCat := !s.CategoryLocked && (force || s.Category == "")
			needsProj := autoAssignProject && len(projects) > 0 && s.ProjectID == "" && !s.ProjectLocked
			didAny := false
			hadErr := false

			if needsCat {
				cat, tags, _ := ClassifySessionByRules(s, effectiveCounts[s.ID], firstMsgs[s.ID], now, true)
				if cat != "" {
					tags = foldTagsWithLexicalMap(tags, lexByKey, true)
					updated, err := m.store.UpdateSessionClassificationAuto(ctx, s.ID, cat, tags)
					if err != nil {
						hadErr = true
						st.LastError = err.Error()
					} else if updated {
						didAny = true
						st.RuleClassified++
						if cat == core.SessionCategoryNoise {
							st.NoiseDetected++
						}
					}
				}
			}

			if needsProj {
				if projID, _ := matchSessionProjectByRules(s, normProjects, projects, firstMsgs[s.ID], true); projID != "" {
					updated, err := m.store.UpdateSessionProjectAuto(ctx, s.ID, projID)
					if err != nil {
						hadErr = true
						st.LastError = err.Error()
					} else if updated {
						didAny = true
						st.ProjectAssigned++
						assigned = append(assigned, autoProjectAssignRecord{
							SessionID: s.ID,
							ProjectID: projID,
						})
					}
				}
			}

			st.Done++
			if hadErr && !didAny {
				st.Failed++
			} else if !didAny {
				st.Skipped++
			}
		}

		var tagRecords []tagConsolidationRecord
		if consolidateTags {
			if tRes, tErr := m.consolidateTagsLexical(ctx); tErr == nil {
				st.TagsMerged = tRes.TagsMerged
				st.TagSessionsUpdated = tRes.SessionsUpdated
				st.UniqueTagsBefore = tRes.UniqueBefore
				st.UniqueTagsAfter = tRes.UniqueAfter
				tagRecords = tRes.Records
				if tRes.LastError != "" && st.LastError == "" {
					st.LastError = tRes.LastError
				}
			} else if st.LastError == "" {
				st.LastError = tErr.Error()
			}
		}

		fin := time.Now().UTC()
		st.FinishedAt = &fin
		m.sumMu.Lock()
		if len(assigned) > 0 {
			m.lastAutoProjectAssigns = assigned
		}
		if len(tagRecords) > 0 {
			m.lastTagConsolidations = tagRecords
			m.lastCategoryConsolidations = nil
		}
		st.CanUndoProjectAssign = len(m.lastAutoProjectAssigns) > 0
		st.CanUndoTagConsolidation = len(m.lastTagConsolidations) > 0 || len(m.lastCategoryConsolidations) > 0
		m.batchClassify = st
		m.sumMu.Unlock()
		return st, nil
	}

	// Hybrid AI mode: confident rules first, then batched Utility LLM (16 sessions/request),
	// followed by optional semantic tag & dynamic category consolidation across all unlocked sessions.
	initSt := core.BatchClassifyStatus{
		Running:           true,
		Mode:              "ai",
		AutoAssignProject: autoAssignProject,
		ConsolidateTags:   consolidateTags,
		Total:             len(candidates),
		StartedAt:         &now,
	}
	m.sumMu.Lock()
	m.batchClassify = initSt
	m.sumMu.Unlock()

	transferredToGoroutine = true
	go m.runBatchClassifyAI(candidates, effectiveCounts, firstMsgs, projects, normProjects, autoAssignProject, consolidateTags, reinduceCategories, tagSnap, activeDynamicCats, force, now)
	return initSt, nil
}

// UndoLastAutoProjectAssign reverts the project assignments applied by the most recent batch classify run.
// Sessions that were later manually moved or locked by the user are left untouched.
func (m *Manager) UndoLastAutoProjectAssign(ctx context.Context) (int, error) {
	m.sumMu.Lock()
	records := append([]autoProjectAssignRecord(nil), m.lastAutoProjectAssigns...)
	m.sumMu.Unlock()

	if len(records) == 0 {
		return 0, nil
	}
	reverted := 0
	for _, rec := range records {
		ok, err := m.store.RevertAutoAssignedProject(ctx, rec.SessionID, rec.ProjectID)
		if err != nil {
			return reverted, err
		}
		if ok {
			reverted++
		}
	}
	m.sumMu.Lock()
	m.lastAutoProjectAssigns = nil
	m.batchClassify.CanUndoProjectAssign = false
	m.sumMu.Unlock()
	return reverted, nil
}

// UndoLastTagConsolidation reverts tag and dynamic-category rewrites applied by the most recent
// consolidation pass. Sessions that were later manually edited or category-locked are left untouched.
func (m *Manager) UndoLastTagConsolidation(ctx context.Context) (int, error) {
	m.sumMu.Lock()
	tagRecs := append([]tagConsolidationRecord(nil), m.lastTagConsolidations...)
	catRecs := append([]categoryConsolidationRecord(nil), m.lastCategoryConsolidations...)
	m.sumMu.Unlock()

	if len(tagRecs) == 0 && len(catRecs) == 0 {
		return 0, nil
	}
	revertedSessions := make(map[string]bool)
	for _, rec := range tagRecs {
		ok, err := m.store.RevertAutoConsolidatedTags(ctx, rec.SessionID, rec.NewTags, rec.OldTags)
		if err != nil {
			return len(revertedSessions), err
		}
		if ok {
			revertedSessions[rec.SessionID] = true
		}
	}
	for _, rec := range catRecs {
		ok, err := m.store.RevertAutoConsolidatedCategory(ctx, rec.SessionID, rec.NewCategory, rec.OldCategory)
		if err != nil {
			return len(revertedSessions), err
		}
		if ok {
			revertedSessions[rec.SessionID] = true
		}
	}
	m.sumMu.Lock()
	m.lastTagConsolidations = nil
	m.lastCategoryConsolidations = nil
	m.batchClassify.CanUndoTagConsolidation = false
	m.sumMu.Unlock()
	return len(revertedSessions), nil
}

func (m *Manager) runStandaloneTagConsolidateAI(mode string, reinduceCategories bool, _ time.Time) {
	var (
		tagRecords []tagConsolidationRecord
		catRecords []categoryConsolidationRecord
	)
	defer func() {
		fin := time.Now().UTC()
		m.sumMu.Lock()
		if len(tagRecords) > 0 || len(catRecords) > 0 {
			m.lastTagConsolidations = tagRecords
			m.lastCategoryConsolidations = catRecords
		}
		m.batchClassify.CanUndoProjectAssign = len(m.lastAutoProjectAssigns) > 0
		m.batchClassify.CanUndoTagConsolidation = len(m.lastTagConsolidations) > 0 || len(m.lastCategoryConsolidations) > 0
		m.batchClassify.Running = false
		m.batchClassify.CurrentBatch = ""
		m.batchClassify.FinishedAt = &fin
		m.sumMu.Unlock()
	}()

	res, err := m.consolidateTagsSemanticAIWithOptions(context.Background(), reinduceCategories, func(done, total int, batchLabel string) {
		m.sumMu.Lock()
		m.batchClassify.Mode = mode
		if total > 0 {
			m.batchClassify.Total = total
		}
		m.batchClassify.Done = done
		if batchLabel != "" {
			m.batchClassify.CurrentBatch = batchLabel
		}
		m.sumMu.Unlock()
	})
	tagRecords = res.Records
	catRecords = res.CategoryRecords

	m.sumMu.Lock()
	m.batchClassify.TagsMerged = res.TagsMerged
	m.batchClassify.TagSessionsUpdated = res.SessionsUpdated
	m.batchClassify.UniqueTagsBefore = res.UniqueBefore
	m.batchClassify.UniqueTagsAfter = res.UniqueAfter
	m.batchClassify.CategoriesConsolidated = res.CategoriesConsolidated
	m.batchClassify.CategorySessionsUpdated = res.CategorySessionsUpdated
	m.batchClassify.ActiveCategories = res.ActiveCategories
	if m.batchClassify.Total > 0 {
		m.batchClassify.Done = m.batchClassify.Total
	}
	if err != nil {
		m.batchClassify.LastError = err.Error()
		m.batchClassify.Failed++
	} else if res.LastError != "" {
		m.batchClassify.LastError = res.LastError
	}
	m.sumMu.Unlock()
}

type aiClassifyInputItem struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Summary    string `json:"summary,omitempty"`
	FirstMsg   string `json:"first_msg,omitempty"`
	Repo       string `json:"repo,omitempty"`
	Messages   int    `json:"messages"`
	NeedsTitle bool   `json:"needs_title,omitempty"`
}

type aiClassifyOutputItem struct {
	ID                string   `json:"id"`
	Category          string   `json:"category"`
	Tags              []string `json:"tags,omitempty"`
	Title             string   `json:"title,omitempty"`
	Summary           string   `json:"summary,omitempty"`
	ProjectID         string   `json:"project_id,omitempty"`
	ProjectConfidence string   `json:"project_confidence,omitempty"`
}

func (m *Manager) runBatchClassifyAI(
	candidates []core.Session,
	effectiveCounts map[string]int,
	firstMsgs map[string]string,
	projects []core.Project,
	normProjects []normalizedProject,
	autoAssignProject bool,
	consolidateTags bool,
	reinduceCategories bool,
	tagSnap tagSnapshot,
	activeDynamicCats []string,
	force bool,
	now time.Time,
) {
	var (
		assigned   []autoProjectAssignRecord
		tagRecords []tagConsolidationRecord
		catRecords []categoryConsolidationRecord
	)
	defer func() {
		fin := time.Now().UTC()
		m.sumMu.Lock()
		if len(assigned) > 0 {
			m.lastAutoProjectAssigns = assigned
		}
		if len(tagRecords) > 0 || len(catRecords) > 0 {
			m.lastTagConsolidations = tagRecords
			m.lastCategoryConsolidations = catRecords
		}
		m.batchClassify.CanUndoProjectAssign = len(m.lastAutoProjectAssigns) > 0
		m.batchClassify.CanUndoTagConsolidation = len(m.lastTagConsolidations) > 0 || len(m.lastCategoryConsolidations) > 0
		m.batchClassify.Running = false
		m.batchClassify.CurrentBatch = ""
		m.batchClassify.FinishedAt = &fin
		m.sumMu.Unlock()
	}()

	catalogJSON, validProjects := "", map[string]core.Project{}
	if autoAssignProject && len(projects) > 0 {
		catalogJSON, validProjects = m.buildProjectCatalogForLLM(context.Background(), projects)
	}

	utilCfg := m.GetUtilityConfig()
	isPersonalUtil := m.isUtilityEnginePersonal()
	projectsByID := m.loadProjectsByID(context.Background())
	autoArchiveNoise := utilCfg.EffectiveAutoArchiveNoise()
	systemPrompt := buildBatchClassifySystemPrompt(utilCfg, activeDynamicCats, catalogJSON, tagSnap.sortedCanonical, true)

	lexByKey := make(map[string]string, len(tagSnap.lexicalCanonByKey))
	for k, v := range tagSnap.lexicalCanonByKey {
		lexByKey[k] = v
	}

	type aiQueueEntry struct {
		sess      core.Session
		needsCat  bool
		needsProj bool
		l1ProjID  string
	}
	var aiQueue []aiQueueEntry

	for _, s := range candidates {
		needsCat := !s.CategoryLocked && (force || s.Category == "")
		needsProj := autoAssignProject && len(projects) > 0 && s.ProjectID == "" && !s.ProjectLocked

		var (
			ruleCat       core.SessionCategory
			ruleTags      []string
			catConfident  bool
			l1ProjID      string
			projConfident bool
		)
		if needsCat {
			ruleCat, ruleTags, catConfident = ClassifySessionByRules(s, effectiveCounts[s.ID], firstMsgs[s.ID], now, false)
		}
		if needsProj {
			l1ProjID, projConfident = matchSessionProjectByRules(s, normProjects, projects, firstMsgs[s.ID], false)
		}

		// If neither category nor project needs LLM inference, apply deterministically right away.
		catResolved := !needsCat || (catConfident && ruleCat != "")
		projResolved := !needsProj || (projConfident && l1ProjID != "") || (catConfident && ruleCat == core.SessionCategoryNoise)

		if catResolved && projResolved {
			didAny := false
			hadErr := false
			var lastErr string
			catApplied := false
			projApplied := false
			if needsCat && ruleCat != "" {
				ruleTags = foldTagsWithLexicalMap(ruleTags, lexByKey, true)
				updated, err := m.store.UpdateSessionClassificationAuto(context.Background(), s.ID, ruleCat, ruleTags)
				if err != nil {
					hadErr = true
					lastErr = err.Error()
				} else if updated {
					didAny = true
					catApplied = true
					if ruleCat == core.SessionCategoryNoise && autoArchiveNoise && canAutoArchiveNoiseSession(s, now) {
						_, _ = m.store.UpdateSessionArchiveNoiseAuto(context.Background(), s.ID)
					}
				}
			}
			if needsProj && l1ProjID != "" && ruleCat != core.SessionCategoryNoise {
				updated, err := m.store.UpdateSessionProjectAuto(context.Background(), s.ID, l1ProjID)
				if err != nil {
					hadErr = true
					lastErr = err.Error()
				} else if updated {
					didAny = true
					projApplied = true
					assigned = append(assigned, autoProjectAssignRecord{SessionID: s.ID, ProjectID: l1ProjID})
				}
			}

			m.sumMu.Lock()
			m.batchClassify.Done++
			if lastErr != "" {
				m.batchClassify.LastError = lastErr
			}
			if hadErr && !didAny {
				m.batchClassify.Failed++
			} else if !didAny {
				m.batchClassify.Skipped++
			} else {
				if catApplied {
					m.batchClassify.RuleClassified++
					if ruleCat == core.SessionCategoryNoise {
						m.batchClassify.NoiseDetected++
					}
				}
				if projApplied {
					m.batchClassify.ProjectAssigned++
				}
			}
			m.sumMu.Unlock()
			continue
		}

		// Compliance isolation: never disclose corp-zone (or corp-project) session titles/content to a personal utility engine.
		if isPersonalUtil && isSessionCorpZone(s, projectsByID) {
			didAny := false
			catApplied := false
			projApplied := false
			var appliedCat core.SessionCategory
			if needsCat {
				cat, tags, _ := ClassifySessionByRules(s, effectiveCounts[s.ID], firstMsgs[s.ID], now, true)
				if cat != "" {
					tags = foldTagsWithLexicalMap(tags, lexByKey, true)
					if updated, uErr := m.store.UpdateSessionClassificationAuto(context.Background(), s.ID, cat, tags); uErr == nil && updated {
						didAny = true
						catApplied = true
						appliedCat = cat
						if cat == core.SessionCategoryNoise && autoArchiveNoise && canAutoArchiveNoiseSession(s, now) {
							_, _ = m.store.UpdateSessionArchiveNoiseAuto(context.Background(), s.ID)
						}
					}
				}
			}
			if needsProj && l1ProjID != "" && appliedCat != core.SessionCategoryNoise {
				if updated, uErr := m.store.UpdateSessionProjectAuto(context.Background(), s.ID, l1ProjID); uErr == nil && updated {
					didAny = true
					projApplied = true
					assigned = append(assigned, autoProjectAssignRecord{SessionID: s.ID, ProjectID: l1ProjID})
				}
			}
			m.sumMu.Lock()
			m.batchClassify.Done++
			if !didAny {
				m.batchClassify.Skipped++
			} else {
				if catApplied {
					m.batchClassify.RuleClassified++
					if appliedCat == core.SessionCategoryNoise {
						m.batchClassify.NoiseDetected++
					}
				}
				if projApplied {
					m.batchClassify.ProjectAssigned++
				}
			}
			m.sumMu.Unlock()
			continue
		}

		if effectiveCounts[s.ID] == 0 && strings.TrimSpace(s.Summary) == "" && s.SummaryTurnCount == 0 && strings.TrimSpace(firstMsgs[s.ID]) == "" {
			m.sumMu.Lock()
			m.batchClassify.Done++
			m.batchClassify.Skipped++
			m.sumMu.Unlock()
			continue
		}

		aiQueue = append(aiQueue, aiQueueEntry{
			sess:      s,
			needsCat:  needsCat,
			needsProj: needsProj,
			l1ProjID:  l1ProjID,
		})
	}

	const batchSize = 16
	totalBatches := (len(aiQueue) + batchSize - 1) / batchSize

	for bIdx := 0; bIdx < totalBatches; bIdx++ {
		if m.closed.Load() || m.isDraining() {
			break
		}
		start := bIdx * batchSize
		end := start + batchSize
		if end > len(aiQueue) {
			end = len(aiQueue)
		}
		chunk := aiQueue[start:end]

		m.sumMu.Lock()
		m.batchClassify.CurrentBatch = fmt.Sprintf("AI 批次 %d/%d（%d 条）", bIdx+1, totalBatches, len(chunk))
		m.sumMu.Unlock()

		inputs := make([]aiClassifyInputItem, 0, len(chunk))
		for _, entry := range chunk {
			s := entry.sess
			inputs = append(inputs, aiClassifyInputItem{
				ID:         s.ID,
				Title:      truncateRunes(compactSpaces(s.Title), 80),
				Summary:    truncateRunes(compactSpaces(s.Summary), 100),
				FirstMsg:   truncateRunes(compactSpaces(firstMsgs[s.ID]), 120),
				Repo:       meaningfulRepoTag(s.RepoPath),
				Messages:   s.MessageCount,
				NeedsTitle: !s.TitleLocked && isWeakSessionTitleOrSummary(s),
			})
		}
		payloadBytes, _ := json.Marshal(inputs)

		cfg := m.GetUtilityConfig()
		runner := m.utilityRunner
		if runner == nil {
			runner = runEphemeralUtilityPrompt
		}

		// Acquire semaphore to avoid bursting devbox CPU/API alongside summarizer.
		m.sumSem <- struct{}{}
		runCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		raw, err := runner(runCtx, cfg, systemPrompt, "待分类会话列表：\n"+string(payloadBytes))
		cancel()
		<-m.sumSem

		parsedMap := map[string]aiClassifyOutputItem{}
		if err == nil {
			parsedMap = parseBatchClassifyJSON(raw)
		}

		for _, entry := range chunk {
			s := entry.sess
			// Guard against mid-flight activity: if the session started running, was archived,
			// or received new activity while the LLM batch was running, skip stale writes.
			latest, lErr := m.store.GetSession(context.Background(), s.ID)
			if lErr != nil || latest.IsSuper || latest.Status == core.SessionRunning || latest.Status == core.SessionArchived || m.isSessionSlotRunning(s.ID) || (!s.UpdatedAt.IsZero() && !latest.UpdatedAt.Equal(s.UpdatedAt)) {
				m.sumMu.Lock()
				m.batchClassify.Done++
				m.batchClassify.Skipped++
				m.sumMu.Unlock()
				continue
			}
			var (
				cat         core.SessionCategory
				tags        []string
				usedAI      bool
				catApplied  bool
				projApplied bool
				writeErr    error
			)
			item, hasAI := parsedMap[s.ID]
			if entry.needsCat && !latest.CategoryLocked {
				if hasAI {
					cat = core.NormalizeSessionCategory(item.Category)
					tags = core.NormalizeSessionTags(item.Tags)
					if cat != "" {
						usedAI = true
					}
				}
				// Graceful fallback to heuristic rules if LLM call failed or omitted an ID.
				if cat == "" {
					cat, tags, _ = ClassifySessionByRules(s, effectiveCounts[s.ID], firstMsgs[s.ID], now, true)
				} else if len(tags) == 0 {
					tags = extractRuleTags(s)
				}
				tags = foldTagsWithLexicalMap(tags, lexByKey, true)
				if cat != "" {
					var updated bool
					updated, writeErr = m.store.UpdateSessionClassificationAuto(context.Background(), s.ID, cat, tags)
					if writeErr == nil && updated {
						catApplied = true
					}
				}
			}

			// Auto-archive noise sessions when configured.
			effectiveCat := cat
			if effectiveCat == "" {
				effectiveCat = latest.Category
			}
			if effectiveCat == core.SessionCategoryNoise && autoArchiveNoise && canAutoArchiveNoiseSession(latest, time.Now().UTC()) {
				_, _ = m.store.UpdateSessionArchiveNoiseAuto(context.Background(), s.ID)
			}
			// Polish weak titles/summaries returned by the same batch LLM call.
			if hasAI && !s.TitleLocked && isWeakSessionTitleOrSummary(s) && effectiveCat != core.SessionCategoryNoise {
				genTitle := preserveAlertPrefix(s.Title, strings.Trim(strings.TrimSpace(item.Title), "\"'“”`"))
				genTitle = truncateRunes(genTitle, 44)
				genSummary := truncateRunes(strings.Trim(strings.TrimSpace(item.Summary), "\"'“”`"), 140)
				if genTitle != "" {
					turnCnt := s.MessageCount
					if turnCnt < 1 {
						turnCnt = 1
					}
					if updated, tErr := m.store.UpdateSessionTitleAuto(context.Background(), s.ID, genTitle, turnCnt); tErr == nil && updated {
						sumToStore := genSummary
						if sumToStore == "" {
							sumToStore = s.Summary
						}
						_ = m.store.UpsertSummaryWithWorkdir(context.Background(), s.ID, genTitle, s.Zone, sumToStore, s.RepoPath)
					}
				}
			}

			// Project auto-assignment: L1 path hit takes precedence, otherwise accept high-confidence LLM match
			// (never assign noise sessions to a project).
			if entry.needsProj && effectiveCat != core.SessionCategoryNoise {
				chosenProjID := entry.l1ProjID
				if chosenProjID == "" && hasAI {
					candID := strings.TrimSpace(item.ProjectID)
					conf := strings.ToLower(strings.TrimSpace(item.ProjectConfidence))
					if _, valid := validProjects[candID]; valid && conf == "high" {
						chosenProjID = candID
					}
				}
				if chosenProjID == "" && !hasAI {
					chosenProjID, _ = matchSessionProjectByRules(s, normProjects, projects, firstMsgs[s.ID], true)
				}
				if chosenProjID != "" {
					updated, pErr := m.store.UpdateSessionProjectAuto(context.Background(), s.ID, chosenProjID)
					if pErr != nil && writeErr == nil {
						writeErr = pErr
					} else if pErr == nil && updated {
						projApplied = true
						assigned = append(assigned, autoProjectAssignRecord{SessionID: s.ID, ProjectID: chosenProjID})
					}
				}
			}

			m.sumMu.Lock()
			m.batchClassify.Done++
			if err != nil && !usedAI && !projApplied {
				m.batchClassify.LastError = err.Error()
			}
			if writeErr != nil && !catApplied && !projApplied {
				m.batchClassify.Failed++
				m.batchClassify.LastError = writeErr.Error()
			} else if !catApplied && !projApplied {
				m.batchClassify.Skipped++
			} else {
				if catApplied {
					if usedAI {
						m.batchClassify.AIClassified++
					} else {
						m.batchClassify.RuleClassified++
					}
					if cat == core.SessionCategoryNoise {
						m.batchClassify.NoiseDetected++
					}
				}
				if projApplied {
					m.batchClassify.ProjectAssigned++
				}
			}
			m.sumMu.Unlock()
		}
	}

	// Optional post-classification semantic tag consolidation pass across all unlocked sessions.
	if consolidateTags && !m.closed.Load() && !m.isDraining() {
		tRes, tErr := m.consolidateTagsSemanticAIWithOptions(context.Background(), reinduceCategories, func(_, _ int, batchLabel string) {
			if batchLabel == "" {
				return
			}
			m.sumMu.Lock()
			m.batchClassify.CurrentBatch = batchLabel
			m.sumMu.Unlock()
		})
		tagRecords = tRes.Records
		catRecords = tRes.CategoryRecords
		m.sumMu.Lock()
		m.batchClassify.TagsMerged = tRes.TagsMerged
		m.batchClassify.TagSessionsUpdated = tRes.SessionsUpdated
		m.batchClassify.UniqueTagsBefore = tRes.UniqueBefore
		m.batchClassify.UniqueTagsAfter = tRes.UniqueAfter
		m.batchClassify.CategoriesConsolidated = tRes.CategoriesConsolidated
		m.batchClassify.CategorySessionsUpdated = tRes.CategorySessionsUpdated
		m.batchClassify.ActiveCategories = tRes.ActiveCategories
		if tErr != nil && m.batchClassify.LastError == "" {
			m.batchClassify.LastError = tErr.Error()
		} else if tRes.LastError != "" && m.batchClassify.LastError == "" {
			m.batchClassify.LastError = tRes.LastError
		}
		m.sumMu.Unlock()
	}
}

func parseBatchClassifyJSON(raw string) map[string]aiClassifyOutputItem {
	out := map[string]aiClassifyOutputItem{}
	s := strings.TrimSpace(raw)
	if s == "" {
		return out
	}
	if start := strings.Index(s, "["); start >= 0 {
		if end := strings.LastIndex(s, "]"); end > start {
			s = s[start : end+1]
		}
	}
	var list []aiClassifyOutputItem
	if err := json.Unmarshal([]byte(s), &list); err != nil {
		return out
	}
	for _, it := range list {
		id := strings.TrimSpace(it.ID)
		if id == "" {
			continue
		}
		out[id] = it
	}
	return out
}
