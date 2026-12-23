package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/config"
	"github.com/TyrantLucifer/axon/internal/configstore"
	"github.com/TyrantLucifer/axon/internal/core"
)

// TodoReminderNotifier pushes zero-token Feishu reminder cards for due todos and scheduled digests.
type TodoReminderNotifier interface {
	NotifyTodoReminder(ctx context.Context, item core.TodoItem) error
	NotifyTodoDigest(ctx context.Context, slotLabel string, items []core.TodoItem) error
}

const todoExtractSystemPrompt = `你是个人工作台 Axon 的「待办提炼助手」。
请根据用户输入（以及可选的飞书聊天上下文），将其提炼为 1~5 条清晰、可执行的个人待办事项（供人类自己跟进，不是给 AI 执行的指令）。

输出严格是一个合法 JSON 数组（不要输出任何解释或 markdown 代码块）：
[
  {
    "title": "8~36字的一句话待办标题（清晰写明对象与动作，不含“提醒我”“加待办”等口水词）",
    "notes": "可选补充上下文/联系人/关键背景（不超过160字，无则留空）",
    "project_id": "若明确属于已知项目清单中的某个项目，填入精确 project_id，否则留空",
    "priority": "normal 或 high（含紧急/今天必须/P0/重要等语意时标 high）",
    "due_at": "可选截止时间，严格 RFC3339 带时区格式（如 2026-12-19T10:00:00+08:00），未提及则留空",
    "remind_at": "可选提醒时间，严格 RFC3339 带时区格式；若用户提到了具体时间点（如明天10点、2小时后、周五下午3点），请填入 remind_at（以及相应的 due_at）；未提及时间则留空"
  }
]

规则：
1. 根据当前本地时间准确推算相对时间（例如“明天上午10点”“今天18点”“2小时后”“下周一”“周五下班前”默认为当天18:00）。
2. 如果用户只提了一件事，数组只输出 1 条；若聊天上下文里明确包含多项不同待办，可拆分为多条（最多 5 条）。
3. 严禁虚构不存在的 project_id；不确定归属哪个项目时 project_id 留空 ""。`

func newTodoID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "todo_" + hex.EncodeToString(b[:])
}

func (m *Manager) SetTodoReminderNotifier(n TodoReminderNotifier) {
	m.mu.Lock()
	m.todoNotifier = n
	m.mu.Unlock()
}

func (m *Manager) getTodoNotifier() TodoReminderNotifier {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.todoNotifier
}

// GetTodoReminderConfig returns the active normalized todo reminder configuration.
func (m *Manager) GetTodoReminderConfig() core.TodoReminderConfig {
	m.mu.RLock()
	cfg := m.todoCfg
	m.mu.RUnlock()
	norm, err := core.NormalizeTodoReminderConfig(cfg)
	if err != nil {
		return core.DefaultTodoReminderConfig()
	}
	return norm
}

// UpdateTodoReminderConfig validates, applies, and persists the todo reminder configuration.
func (m *Manager) UpdateTodoReminderConfig(next core.TodoReminderConfig) (core.TodoReminderConfig, error) {
	norm, err := core.NormalizeTodoReminderConfig(next)
	if err != nil {
		return core.TodoReminderConfig{}, err
	}
	m.mu.Lock()
	m.todoCfg = norm
	cfgPath := m.configPath
	m.mu.Unlock()

	if cfgPath != "" {
		if err := configstore.Update(cfgPath, func(diskCfg *config.Config) error {
			diskCfg.Todos = norm
			return nil
		}); err != nil {
			return norm, fmt.Errorf("persist todo reminder config: %w", err)
		}
	}
	return norm, nil
}

func (m *Manager) ListTodos(ctx context.Context, statusFilter, projectID string) ([]core.TodoItem, error) {
	return m.store.ListTodos(ctx, statusFilter, projectID)
}

func (m *Manager) GetTodo(ctx context.Context, id string) (core.TodoItem, error) {
	return m.store.GetTodo(ctx, strings.TrimSpace(id))
}

func (m *Manager) CreateTodo(ctx context.Context, req core.TodoCreateRequest) (core.TodoItem, error) {
	title := compactSpaces(strings.TrimSpace(req.Title))
	if title == "" {
		return core.TodoItem{}, fmt.Errorf("todo title must not be empty")
	}
	title = truncateRunes(title, 120)

	projectID := strings.TrimSpace(req.ProjectID)
	if projectID != "" {
		if _, err := m.store.GetProject(ctx, projectID); err != nil {
			projectID = ""
		}
	}
	if projectID == "" {
		// Lightweight rule hint: if title/notes unambiguously mentions one project, auto-tag it.
		if projects, err := m.store.ListProjects(ctx); err == nil && len(projects) > 0 {
			combined := strings.ToLower(title + " " + strings.TrimSpace(req.Notes))
			var matched string
			for _, p := range projects {
				if textMentionsProject(combined, p) {
					if matched != "" && matched != p.ID {
						matched = ""
						break
					}
					matched = p.ID
				}
			}
			projectID = matched
		}
	}

	now := time.Now().UTC()
	status := core.NormalizeTodoStatus(string(req.Status))
	var completedAt *time.Time
	if status == core.TodoStatusDone {
		t := now
		completedAt = &t
	}
	sourceType := strings.TrimSpace(req.SourceType)
	if sourceType == "" {
		sourceType = "web"
	}

	item := core.TodoItem{
		ID:              newTodoID(),
		Title:           title,
		Notes:           strings.TrimSpace(req.Notes),
		Status:          status,
		Priority:        core.NormalizeTodoPriority(string(req.Priority)),
		ProjectID:       projectID,
		DueAt:           normalizeOptionalUTC(req.DueAt),
		RemindAt:        normalizeOptionalUTC(req.RemindAt),
		SourceType:      sourceType,
		SourceRef:       strings.TrimSpace(req.SourceRef),
		SourceLabel:     truncateRunes(strings.TrimSpace(req.SourceLabel), 64),
		LinkedSessionID: strings.TrimSpace(req.LinkedSessionID),
		CreatedAt:       now,
		UpdatedAt:       now,
		CompletedAt:     completedAt,
	}
	if err := m.store.CreateTodo(ctx, item); err != nil {
		return core.TodoItem{}, err
	}
	return m.store.GetTodo(ctx, item.ID)
}

func (m *Manager) UpdateTodo(ctx context.Context, id string, patch core.TodoPatch) (core.TodoItem, error) {
	item, err := m.store.GetTodo(ctx, strings.TrimSpace(id))
	if err != nil {
		return core.TodoItem{}, err
	}

	if patch.Title != nil {
		title := compactSpaces(strings.TrimSpace(*patch.Title))
		if title == "" {
			return core.TodoItem{}, fmt.Errorf("todo title must not be empty")
		}
		item.Title = truncateRunes(title, 120)
	}
	if patch.Notes != nil {
		item.Notes = strings.TrimSpace(*patch.Notes)
	}
	if patch.Status != nil {
		next := core.NormalizeTodoStatus(*patch.Status)
		if next == core.TodoStatusDone && item.Status != core.TodoStatusDone {
			now := time.Now().UTC()
			item.CompletedAt = &now
		} else if next != core.TodoStatusDone {
			item.CompletedAt = nil
		}
		item.Status = next
	}
	if patch.Priority != nil {
		item.Priority = core.NormalizeTodoPriority(*patch.Priority)
	}
	if patch.ProjectID != nil {
		pid := strings.TrimSpace(*patch.ProjectID)
		if pid != "" {
			if _, err := m.store.GetProject(ctx, pid); err != nil {
				return core.TodoItem{}, fmt.Errorf("project %q not found", pid)
			}
		}
		item.ProjectID = pid
	}
	if patch.ClearDueAt {
		item.DueAt = nil
	} else if patch.DueAt != nil {
		item.DueAt = normalizeOptionalUTC(patch.DueAt)
	}
	if patch.ClearRemindAt {
		item.RemindAt = nil
		item.RemindedAt = nil
	} else if patch.RemindAt != nil {
		item.RemindAt = normalizeOptionalUTC(patch.RemindAt)
		// Reset reminded_at when reminder timestamp moves forward so the new reminder fires cleanly.
		if item.RemindedAt != nil && item.RemindAt != nil && item.RemindAt.After(*item.RemindedAt) {
			item.RemindedAt = nil
		}
	}
	if patch.LinkedSessionID != nil {
		item.LinkedSessionID = strings.TrimSpace(*patch.LinkedSessionID)
	}

	if err := m.store.UpdateTodo(ctx, item); err != nil {
		return core.TodoItem{}, err
	}
	return m.store.GetTodo(ctx, item.ID)
}

func (m *Manager) DeleteTodo(ctx context.Context, id string) error {
	return m.store.DeleteTodo(ctx, strings.TrimSpace(id))
}

// SnoozeTodo moves a todo's remind_at forward (and re-opens it if completed) so it will fire again at nextAt.
func (m *Manager) SnoozeTodo(ctx context.Context, id string, nextAt time.Time) (core.TodoItem, error) {
	t := nextAt.UTC()
	return m.UpdateTodo(ctx, id, core.TodoPatch{
		RemindAt: &t,
	})
}

// StartSessionFromTodo creates an interactive Axon session seeded with this todo's context ONLY when explicitly requested by the user.
func (m *Manager) StartSessionFromTodo(ctx context.Context, todoID, workerName string) (core.Session, core.TodoItem, error) {
	item, err := m.store.GetTodo(ctx, strings.TrimSpace(todoID))
	if err != nil {
		return core.Session{}, core.TodoItem{}, err
	}
	title := truncateRunes("[待办] "+item.Title, 44)
	sess, err := m.CreateSessionInProject(ctx, item.ProjectID, title, "", strings.TrimSpace(workerName))
	if err != nil {
		return core.Session{}, item, err
	}

	var b strings.Builder
	b.WriteString("请协助我处理以下个人待办事项：\n\n")
	fmt.Fprintf(&b, "- **待办**：%s\n", item.Title)
	if item.ProjectName != "" {
		fmt.Fprintf(&b, "- **所属项目**：%s\n", item.ProjectName)
	}
	if item.SourceLabel != "" {
		fmt.Fprintf(&b, "- **来源**：%s\n", item.SourceLabel)
	}
	if item.Notes != "" {
		fmt.Fprintf(&b, "- **补充上下文**：\n%s\n", item.Notes)
	}
	b.WriteString("\n请先快速梳理可行思路或需要我确认的关键点，再按需推进。")

	if err := m.SendPrompt(ctx, sess.ID, "todo-handoff", b.String()); err != nil {
		return sess, item, err
	}

	patch := core.TodoPatch{LinkedSessionID: &sess.ID}
	if item.Status == core.TodoStatusTodo {
		doing := string(core.TodoStatusDoing)
		patch.Status = &doing
	}
	updated, _ := m.UpdateTodo(ctx, item.ID, patch)
	if updated.ID == "" {
		updated = item
	}
	return sess, updated, nil
}

type extractedTodoDraft struct {
	Title     string `json:"title"`
	Notes     string `json:"notes"`
	ProjectID string `json:"project_id"`
	Priority  string `json:"priority"`
	DueAt     string `json:"due_at"`
	RemindAt  string `json:"remind_at"`
}

// ExtractAndCreateTodos uses the configured Utility LLM (with deterministic fallback) to parse free-form
// text + optional chat context into 1..5 structured todos, auto-matching projects and reminder timestamps,
// and persists them directly into SQLite.
func (m *Manager) ExtractAndCreateTodos(ctx context.Context, req core.TodoExtractRequest) ([]core.TodoItem, error) {
	rawText := strings.TrimSpace(req.Text)
	rawCtx := strings.TrimSpace(req.Context)
	if rawText == "" && rawCtx == "" {
		return nil, fmt.Errorf("todo input text is empty")
	}

	todoCfg := m.GetTodoReminderConfig()
	loc, err := time.LoadLocation(todoCfg.EffectiveTimezone())
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	nowLocal := time.Now().In(loc)

	projects, _ := m.store.ListProjects(ctx)
	catalogJSON, validProjects := m.buildProjectCatalogForLLM(ctx, projects)

	var drafts []extractedTodoDraft
	cfg := m.GetUtilityConfig()
	runner := m.utilityRunner
	if runner == nil {
		runner = runEphemeralUtilityPrompt
	}

	sysPrompt := todoExtractSystemPrompt
	if catalogJSON != "" {
		sysPrompt += formatProjectCatalogPromptSection(catalogJSON)
	}
	var userPrompt strings.Builder
	fmt.Fprintf(&userPrompt, "当前本地时间：%s（%s，时区 %s）\n",
		nowLocal.Format("2006-01-02 15:04"), chineseWeekday(nowLocal.Weekday()), todoCfg.EffectiveTimezone())
	if req.SourceLabel != "" {
		fmt.Fprintf(&userPrompt, "消息来源：%s\n", req.SourceLabel)
	}
	if rawText != "" {
		fmt.Fprintf(&userPrompt, "用户指令：%s\n", rawText)
	}
	if rawCtx != "" {
		fmt.Fprintf(&userPrompt, "\n关联聊天上下文：\n%s\n", truncateRunes(rawCtx, 2400))
	}

	m.sumSem <- struct{}{}
	runCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
	rawOut, llmErr := runner(runCtx, cfg, sysPrompt, userPrompt.String())
	cancel()
	<-m.sumSem

	if llmErr == nil {
		drafts = parseExtractedTodosJSON(rawOut)
	} else {
		log.Printf("todo LLM extract fallback to rules (engine=%s): %v", cfg.Engine, llmErr)
	}

	if len(drafts) == 0 {
		fbTitle, fbRemind, fbPrio := parseFallbackTodo(rawText, rawCtx, nowLocal)
		fbNotes := ""
		if rawCtx != "" && rawText != "" {
			fbNotes = truncateRunes(rawCtx, 320)
		}
		var fbRemindS string
		if fbRemind != nil {
			fbRemindS = fbRemind.Format(time.RFC3339)
		}
		drafts = []extractedTodoDraft{{
			Title:    fbTitle,
			Notes:    fbNotes,
			Priority: string(fbPrio),
			DueAt:    fbRemindS,
			RemindAt: fbRemindS,
		}}
	}

	if len(drafts) > 5 {
		drafts = drafts[:5]
	}

	created := make([]core.TodoItem, 0, len(drafts))
	for _, d := range drafts {
		title := compactSpaces(strings.TrimSpace(d.Title))
		if title == "" {
			continue
		}
		pid := strings.TrimSpace(req.ProjectID)
		if pid == "" {
			cand := strings.TrimSpace(d.ProjectID)
			if _, ok := validProjects[cand]; ok {
				pid = cand
			}
		}
		dueAt := parseFlexibleTodoTime(d.DueAt, loc)
		remindAt := parseFlexibleTodoTime(d.RemindAt, loc)
		if remindAt == nil && dueAt != nil && dueAt.After(time.Now().UTC()) {
			remindAt = dueAt
		}
		item, cErr := m.CreateTodo(ctx, core.TodoCreateRequest{
			Title:       title,
			Notes:       strings.TrimSpace(d.Notes),
			Status:      core.TodoStatusTodo,
			Priority:    core.NormalizeTodoPriority(d.Priority),
			ProjectID:   pid,
			DueAt:       dueAt,
			RemindAt:    remindAt,
			SourceType:  req.SourceType,
			SourceRef:   req.SourceRef,
			SourceLabel: req.SourceLabel,
		})
		if cErr != nil {
			return created, cErr
		}
		created = append(created, item)
	}
	if len(created) == 0 {
		return nil, fmt.Errorf("failed to extract any valid todo item")
	}
	return created, nil
}

// StartTodoReminderLoop runs the lightweight, zero-token background reminder loop.
func (m *Manager) StartTodoReminderLoop(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.TickTodoReminders(ctx, time.Now())
			}
		}
	}()
}

// TickTodoReminders evaluates due per-item reminders and configured weekday/daily digest slots.
// Completely zero-token and zero-worker: invokes TodoReminderNotifier directly.
func (m *Manager) TickTodoReminders(ctx context.Context, now time.Time) {
	if m.store == nil {
		return
	}
	notifier := m.getTodoNotifier()
	if notifier == nil {
		return
	}
	cfg := m.GetTodoReminderConfig()
	if !cfg.EffectiveEnabled() {
		return
	}

	m.todoTickMu.Lock()
	defer m.todoTickMu.Unlock()

	loc, err := time.LoadLocation(cfg.EffectiveTimezone())
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	localNow := now.In(loc)

	// 1. Per-item due reminders (suppressed during optional quiet hours until quiet window ends).
	if !core.InQuietWindow(localNow, cfg.QuietStart, cfg.QuietEnd) {
		if dueItems, err := m.store.ListDueTodoReminders(ctx, now.UTC()); err == nil {
			for _, item := range dueItems {
				if err := notifier.NotifyTodoReminder(ctx, item); err != nil {
					log.Printf("warning: todo reminder notify failed (%s): %v", item.ID, err)
					continue
				}
				_ = m.store.MarkTodoReminded(ctx, item.ID, now.UTC())
			}
		}
	}

	// 2. Scheduled daily / workday digest slots (e.g. Mon-Fri 10:00, 14:00, 19:00).
	if len(cfg.DigestTimes) == 0 {
		return
	}
	if cfg.EffectiveWorkdaysOnly() {
		wd := localNow.Weekday()
		if wd == time.Saturday || wd == time.Sunday {
			return
		}
	}
	datePrefix := localNow.Format("2006-01-02")
	curMin := localNow.Hour()*60 + localNow.Minute()

	for _, slot := range cfg.DigestTimes {
		slotMin, ok := parseSlotMinutes(slot)
		if !ok {
			continue
		}
		// Fire within [slot, slot+10m] window so brief daemon restarts/upgrades never miss a digest.
		diff := curMin - slotMin
		if diff < 0 || diff > 10 {
			continue
		}
		openItems, err := m.store.ListTodos(ctx, "open", "")
		if err != nil || len(openItems) == 0 {
			continue
		}
		slotKey := datePrefix + "@" + slot
		claimed, err := m.store.TryClaimTodoDigestSlot(ctx, slotKey, now.UTC())
		if err != nil || !claimed {
			continue
		}
		if err := notifier.NotifyTodoDigest(ctx, slot, openItems); err != nil {
			log.Printf("warning: todo digest notify failed (slot=%s): %v", slotKey, err)
			// Release slot claim so subsequent ticks within the window can retry once delivery recovers.
			_ = m.store.ReleaseTodoDigestSlot(ctx, slotKey)
		}
	}
}

// SendTodoDigestNow manually triggers an immediate Feishu digest card of all open todos for testing or on-demand review.
func (m *Manager) SendTodoDigestNow(ctx context.Context) (int, error) {
	notifier := m.getTodoNotifier()
	if notifier == nil {
		return 0, fmt.Errorf("飞书提醒通道未就绪，请先在设置中启用飞书机器人")
	}
	openItems, err := m.store.ListTodos(ctx, "open", "")
	if err != nil {
		return 0, err
	}
	if err := notifier.NotifyTodoDigest(ctx, "手动汇总", openItems); err != nil {
		return 0, err
	}
	return len(openItems), nil
}

func parseExtractedTodosJSON(raw string) []extractedTodoDraft {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if start := strings.Index(s, "["); start >= 0 {
		if end := strings.LastIndex(s, "]"); end > start {
			var list []extractedTodoDraft
			if json.Unmarshal([]byte(s[start:end+1]), &list) == nil && len(list) > 0 {
				return list
			}
		}
	}
	if start := strings.Index(s, "{"); start >= 0 {
		if end := strings.LastIndex(s, "}"); end > start {
			var wrap struct {
				Items []extractedTodoDraft `json:"items"`
			}
			if json.Unmarshal([]byte(s[start:end+1]), &wrap) == nil && len(wrap.Items) > 0 {
				return wrap.Items
			}
			var single extractedTodoDraft
			if json.Unmarshal([]byte(s[start:end+1]), &single) == nil && strings.TrimSpace(single.Title) != "" {
				return []extractedTodoDraft{single}
			}
		}
	}
	return nil
}

var (
	reRelHours   = regexp.MustCompile(`(\d{1,2})\s*(?:个)?小时后`)
	reRelMinutes = regexp.MustCompile(`(\d{1,3})\s*分钟后`)
	reClockHM    = regexp.MustCompile(`(?:(今天|今晚|明天|明早|后天)\s*)?(?:(上午|早上|早|中午|下午|晚上|晚)\s*)?(\d{1,2})(?:[:：点时](\d{1,2})?)?`)
)

func parseFallbackTodo(rawText, rawCtx string, nowLocal time.Time) (string, *time.Time, core.TodoPriority) {
	title := compactSpaces(strings.TrimSpace(rawText))
	if title == "" {
		title = compactSpaces(truncateRunes(strings.TrimSpace(rawCtx), 48))
	}
	for _, prefix := range []string{
		"提醒我", "帮我记", "记一下",
		"加待办：", "加待办:", "加待办，", "加待办,", "加待办 ", "加待办",
		"记待办：", "记待办:", "记待办，", "记待办,", "记待办 ",
		"待办：", "待办:", "待办，", "待办,", "待办、", "待办 ",
		"todo:", "todo：", "todo,", "todo，", "todo ",
	} {
		if strings.HasPrefix(strings.ToLower(title), strings.ToLower(prefix)) {
			title = strings.TrimSpace(strings.TrimLeft(title[len(prefix):], ":：,，、;；— \t\r\n"))
		}
	}
	if title == "" {
		title = "飞书新待办"
	}

	prio := core.TodoPriorityNormal
	low := strings.ToLower(rawText)
	if strings.Contains(low, "紧急") || strings.Contains(low, "重要") || strings.Contains(low, "p0") || strings.Contains(low, "务必") {
		prio = core.TodoPriorityHigh
	}

	var remindAt *time.Time
	if m := reRelMinutes.FindStringSubmatch(rawText); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			t := nowLocal.Add(time.Duration(n) * time.Minute).UTC()
			remindAt = &t
		}
	} else if m := reRelHours.FindStringSubmatch(rawText); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			t := nowLocal.Add(time.Duration(n) * time.Hour).UTC()
			remindAt = &t
		}
	} else if m := reClockHM.FindStringSubmatch(rawText); len(m) == 5 && (m[1] != "" || m[2] != "" || strings.Contains(m[0], ":") || strings.Contains(m[0], "：") || strings.Contains(m[0], "点")) {
		dayOffset := 0
		switch m[1] {
		case "明天", "明早":
			dayOffset = 1
		case "后天":
			dayOffset = 2
		}
		h, _ := strconv.Atoi(m[3])
		minVal := 0
		if m[4] != "" {
			minVal, _ = strconv.Atoi(m[4])
		}
		if (m[2] == "下午" || m[2] == "晚上" || m[2] == "晚" || m[1] == "今晚") && h >= 1 && h <= 11 {
			h += 12
		}
		if h >= 0 && h <= 23 && minVal >= 0 && minVal <= 59 {
			target := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), h, minVal, 0, 0, nowLocal.Location()).AddDate(0, 0, dayOffset)
			if dayOffset == 0 && !target.After(nowLocal) {
				target = target.AddDate(0, 0, 1)
			}
			u := target.UTC()
			remindAt = &u
		}
	}
	return truncateRunes(title, 80), remindAt, prio
}

func parseFlexibleTodoTime(raw string, loc *time.Location) *time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
	}
	for _, layout := range layouts {
		if strings.Contains(layout, "Z07") || layout == time.RFC3339 || layout == time.RFC3339Nano {
			if t, err := time.Parse(layout, s); err == nil {
				u := t.UTC()
				return &u
			}
		} else {
			if t, err := time.ParseInLocation(layout, s, loc); err == nil {
				u := t.UTC()
				return &u
			}
		}
	}
	return nil
}

func normalizeOptionalUTC(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

func parseSlotMinutes(hhmm string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(hhmm), ":")
	if len(parts) != 2 {
		return 0, false
	}
	h, errH := strconv.Atoi(parts[0])
	m, errM := strconv.Atoi(parts[1])
	if errH != nil || errM != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

func chineseWeekday(wd time.Weekday) string {
	switch wd {
	case time.Monday:
		return "星期一"
	case time.Tuesday:
		return "星期二"
	case time.Wednesday:
		return "星期三"
	case time.Thursday:
		return "星期四"
	case time.Friday:
		return "星期五"
	case time.Saturday:
		return "星期六"
	default:
		return "星期日"
	}
}
