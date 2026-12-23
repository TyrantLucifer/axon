package feishu

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/command/builtin"
	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
)

type todoController interface {
	ListTodos(ctx context.Context, statusFilter, projectID string) ([]core.TodoItem, error)
	GetTodo(ctx context.Context, id string) (core.TodoItem, error)
	CreateTodo(ctx context.Context, req core.TodoCreateRequest) (core.TodoItem, error)
	UpdateTodo(ctx context.Context, id string, patch core.TodoPatch) (core.TodoItem, error)
	DeleteTodo(ctx context.Context, id string) error
	SnoozeTodo(ctx context.Context, id string, nextAt time.Time) (core.TodoItem, error)
	StartSessionFromTodo(ctx context.Context, todoID, workerName string) (core.Session, core.TodoItem, error)
	ExtractAndCreateTodos(ctx context.Context, req core.TodoExtractRequest) ([]core.TodoItem, error)
	GetTodoReminderConfig() core.TodoReminderConfig
}

func (s *Surface) getTodoController() todoController {
	if s.ctrl == nil {
		return nil
	}
	tc, _ := s.ctrl.(todoController)
	return tc
}

// isVerifiedTodoOwner fails closed whenever ownerOpenID is unconfigured or does not match actorOpenID.
func (s *Surface) isVerifiedTodoOwner(actorOpenID string) bool {
	s.mu.RLock()
	ownerID := strings.TrimSpace(s.ownerOpenID)
	s.mu.RUnlock()
	actor := strings.TrimSpace(actorOpenID)
	return ownerID != "" && actor != "" && actor == ownerID
}

// pickTodoDMTarget strictly requires a verified owner DM open_id so personal todos can never leak to any group.
func (s *Surface) pickTodoDMTarget() (string, string, error) {
	s.mu.RLock()
	ownerID := strings.TrimSpace(s.ownerOpenID)
	s.mu.RUnlock()
	if ownerID == "" {
		return "", "", fmt.Errorf("feishu owner_open_id is not configured for private todo delivery")
	}
	return "open_id", ownerID, nil
}

// NotifyTodoReminder pushes a lightweight, zero-token reminder card for a single due todo strictly to the owner's DM.
func (s *Surface) NotifyTodoReminder(ctx context.Context, item core.TodoItem) error {
	receiveType, receiveID, err := s.pickTodoDMTarget()
	if err != nil {
		return err
	}
	if im, ok := s.interactive(); ok {
		_, err := im.SendCard(ctx, "bot", receiveType, receiveID, s.buildTodoReminderCard(item))
		return err
	}
	_, err = s.client.SendText(ctx, "bot", receiveType, receiveID, formatTodoReminderText(item))
	return err
}

// NotifyTodoDigest pushes a single consolidated open-todo summary card strictly to the owner's DM.
func (s *Surface) NotifyTodoDigest(ctx context.Context, slotLabel string, items []core.TodoItem) error {
	receiveType, receiveID, err := s.pickTodoDMTarget()
	if err != nil {
		return err
	}
	if im, ok := s.interactive(); ok {
		_, err := im.SendCard(ctx, "bot", receiveType, receiveID, s.buildTodoDigestCard(slotLabel, items))
		return err
	}
	_, err = s.client.SendText(ctx, "bot", receiveType, receiveID, formatTodoListText("个人待办汇总 · "+slotLabel, items))
	return err
}

// NotifyTodosCreated sends a confirmation card strictly to the owner's DM when todos are created from a group command.
func (s *Surface) NotifyTodosCreated(ctx context.Context, items []core.TodoItem, sourceLabel string) error {
	if len(items) == 0 {
		return nil
	}
	receiveType, receiveID, err := s.pickTodoDMTarget()
	if err != nil {
		return err
	}
	if im, ok := s.interactive(); ok {
		_, err := im.SendCard(ctx, "bot", receiveType, receiveID, s.buildTodoCreatedCard(items, sourceLabel))
		return err
	}
	_, err = s.client.SendText(ctx, "bot", receiveType, receiveID, formatTodoListText("已加入我的待办", items))
	return err
}

// parseDirectTodoInput delegates to the unified Command Kernel `/todo` parser so legacy tests
// verify the single source of truth without maintaining a duplicate parser.
func parseDirectTodoInput(trimmed string) (string, bool) {
	reg := command.NewRegistry()
	_ = builtin.RegisterTodo(reg, nil)
	res := reg.Resolve(command.Request{
		Meta: core.ExecutionMeta{
			Principal: core.Principal{
				ActorID:  "ou_owner",
				Origin:   core.OriginFeishuDM,
				Verified: true,
				IsOwner:  true,
			},
			InputAudience:  core.AudiencePrivateOwner,
			OutputAudience: core.AudiencePrivateOwner,
		},
	}, trimmed)
	if res.Status != command.MatchMatched || res.Plan == nil || res.Plan.Action != "todo.extract" {
		return "", false
	}
	return res.Invocation.Args, true
}

// handleTodoCardAction handles interactive button callbacks on Todo cards (strictly fail-closed on verified owner).
func (s *Surface) handleTodoCardAction(ctx context.Context, ev lark.CardActionEvent, action string) (*lark.CardActionResult, bool) {
	switch action {
	case "open_todos", "todo_complete", "todo_doing", "todo_snooze_1h", "todo_snooze_tomorrow", "todo_delete", "todo_start_session":
	default:
		return nil, false
	}
	if !s.isVerifiedTodoOwner(ev.OperatorOpenID) {
		return &lark.CardActionResult{ToastType: "warning", ToastText: "仅已绑定本人的待办所有者可操作"}, true
	}
	tc := s.getTodoController()
	if tc == nil {
		return &lark.CardActionResult{ToastType: "error", ToastText: "待办服务未就绪"}, true
	}

	switch action {
	case "open_todos":
		items, _ := tc.ListTodos(ctx, "open", "")
		return &lark.CardActionResult{
			Card: s.buildTodoDigestCard("我的待办", items),
		}, true

	case "todo_complete":
		id, _ := ev.Value["todo_id"].(string)
		done := string(core.TodoStatusDone)
		updated, err := tc.UpdateTodo(ctx, id, core.TodoPatch{Status: &done})
		if err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "标记完成失败: " + err.Error()}, true
		}
		if view, _ := ev.Value["view"].(string); view == "digest" {
			items, _ := tc.ListTodos(ctx, "open", "")
			return &lark.CardActionResult{
				ToastType: "success",
				ToastText: "✅ 已完成：" + truncateStr(updated.Title, 24),
				Card:      s.buildTodoDigestCard("我的待办", items),
			}, true
		}
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: "✅ 已完成：" + truncateStr(updated.Title, 24),
			Card:      s.buildTodoReminderCard(updated),
		}, true

	case "todo_doing":
		id, _ := ev.Value["todo_id"].(string)
		doing := string(core.TodoStatusDoing)
		updated, err := tc.UpdateTodo(ctx, id, core.TodoPatch{Status: &doing})
		if err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "更新状态失败: " + err.Error()}, true
		}
		if view, _ := ev.Value["view"].(string); view == "digest" {
			items, _ := tc.ListTodos(ctx, "open", "")
			return &lark.CardActionResult{
				ToastType: "success",
				ToastText: "▶️ 已开始：" + truncateStr(updated.Title, 24),
				Card:      s.buildTodoDigestCard("我的待办", items),
			}, true
		}
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: "▶️ 已标记进行中",
			Card:      s.buildTodoReminderCard(updated),
		}, true

	case "todo_snooze_1h":
		id, _ := ev.Value["todo_id"].(string)
		updated, err := tc.SnoozeTodo(ctx, id, time.Now().UTC().Add(1*time.Hour))
		if err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "延后失败: " + err.Error()}, true
		}
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: "⏰ 已延后 1 小时再提醒",
			Card:      s.buildTodoReminderCard(updated),
		}, true

	case "todo_snooze_tomorrow":
		id, _ := ev.Value["todo_id"].(string)
		cfg := tc.GetTodoReminderConfig()
		loc, err := time.LoadLocation(cfg.EffectiveTimezone())
		if err != nil {
			loc = time.FixedZone("CST", 8*3600)
		}
		tmr := time.Now().In(loc).AddDate(0, 0, 1)
		nextAt := time.Date(tmr.Year(), tmr.Month(), tmr.Day(), 10, 0, 0, 0, loc).UTC()
		updated, err := tc.SnoozeTodo(ctx, id, nextAt)
		if err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "延后失败: " + err.Error()}, true
		}
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: "📅 已推迟到明早 10:00 提醒",
			Card:      s.buildTodoReminderCard(updated),
		}, true

	case "todo_delete":
		id, _ := ev.Value["todo_id"].(string)
		if err := tc.DeleteTodo(ctx, id); err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "撤销失败: " + err.Error()}, true
		}
		items, _ := tc.ListTodos(ctx, "open", "")
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: "已撤销该待办",
			Card:      s.buildTodoDigestCard("我的待办", items),
		}, true

	case "todo_start_session":
		id, _ := ev.Value["todo_id"].(string)
		sess, updated, err := tc.StartSessionFromTodo(ctx, id, "")
		if err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "启动 AI 会话失败: " + err.Error()}, true
		}
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: fmt.Sprintf("💬 已创建会话「%s」协助推进", truncateStr(sess.Title, 20)),
			Card:      s.buildTodoReminderCard(updated),
		}, true
	}

	return nil, false
}

func (s *Surface) todoLocation() *time.Location {
	if tc := s.getTodoController(); tc != nil {
		if loc, err := time.LoadLocation(tc.GetTodoReminderConfig().EffectiveTimezone()); err == nil {
			return loc
		}
	}
	return time.FixedZone("CST", 8*3600)
}

func (s *Surface) todoBoardURL() string {
	base := strings.TrimRight(strings.TrimSpace(s.PublicBaseURL()), "/")
	if base == "" {
		return ""
	}
	return base + "/todos"
}

func formatTodoTimeLocal(t *time.Time, loc *time.Location) string {
	if t == nil || t.IsZero() {
		return ""
	}
	lt := t.In(loc)
	now := time.Now().In(loc)
	if lt.Year() == now.Year() && lt.Month() == now.Month() && lt.Day() == now.Day() {
		return "今天 " + lt.Format("15:04")
	}
	tmr := now.AddDate(0, 0, 1)
	if lt.Year() == tmr.Year() && lt.Month() == tmr.Month() && lt.Day() == tmr.Day() {
		return "明天 " + lt.Format("15:04")
	}
	return lt.Format("01-02 15:04")
}

func todoStatusLabel(st core.TodoStatus) string {
	switch st {
	case core.TodoStatusDoing:
		return "进行中"
	case core.TodoStatusDone:
		return "已完成"
	default:
		return "待处理"
	}
}

func (s *Surface) buildTodoCreatedCard(items []core.TodoItem, sourceLabel string) map[string]any {
	loc := s.todoLocation()
	title := fmt.Sprintf("✅ 已加入我的待办（%d 条）", len(items))
	elements := make([]any, 0, len(items)*3+2)

	for i, it := range items {
		if i > 0 {
			elements = append(elements, map[string]any{"tag": "hr"})
		}
		var meta []string
		if it.Priority == core.TodoPriorityHigh {
			meta = append(meta, "⭐ 重要")
		}
		if it.ProjectName != "" {
			meta = append(meta, "📁 "+it.ProjectName)
		}
		if rt := formatTodoTimeLocal(it.RemindAt, loc); rt != "" {
			meta = append(meta, "⏰ "+rt)
		} else if dt := formatTodoTimeLocal(it.DueAt, loc); dt != "" {
			meta = append(meta, "📅 "+dt)
		}
		var b strings.Builder
		fmt.Fprintf(&b, "**%s**", it.Title)
		if len(meta) > 0 {
			fmt.Fprintf(&b, "\n<font color='grey'>%s</font>", strings.Join(meta, " · "))
		}
		if it.Notes != "" {
			fmt.Fprintf(&b, "\n> %s", truncateStr(strings.ReplaceAll(it.Notes, "\n", " "), 140))
		}
		elements = append(elements, map[string]any{"tag": "markdown", "content": b.String()})
		elements = append(elements, cardButtonRow(
			cardButton("✅ 完成", "primary", map[string]any{"action": "todo_complete", "todo_id": it.ID}),
			cardButton("⏰ 1h后提醒", "default", map[string]any{"action": "todo_snooze_1h", "todo_id": it.ID}),
			cardButton("🗑 撤销", "danger", map[string]any{"action": "todo_delete", "todo_id": it.ID}),
		))
	}

	footerBtns := []map[string]any{
		cardButton("📋 查看全部待办", "default", map[string]any{"action": "open_todos"}),
	}
	if u := s.todoBoardURL(); u != "" {
		footerBtns = append(footerBtns, cardLinkButton("🔗 打开看板", u))
	}
	elements = append(elements, map[string]any{"tag": "hr"})
	elements = append(elements, cardButtonRow(footerBtns...))

	return cardRoot("green", title, sourceLabel, "我的待办", "green", elements)
}

func (s *Surface) buildTodoReminderCard(item core.TodoItem) map[string]any {
	loc := s.todoLocation()
	template := "orange"
	headerTitle := "⏰ 待办提醒：" + truncateStr(item.Title, 32)
	tagText := todoStatusLabel(item.Status)
	tagColor := "orange"
	if item.Status == core.TodoStatusDone {
		template = "green"
		headerTitle = "✅ 已完成：" + truncateStr(item.Title, 32)
		tagColor = "green"
	}

	var meta []string
	if item.Priority == core.TodoPriorityHigh {
		meta = append(meta, "⭐ 重要")
	}
	if item.ProjectName != "" {
		meta = append(meta, "📁 "+item.ProjectName)
	}
	if rt := formatTodoTimeLocal(item.RemindAt, loc); rt != "" {
		meta = append(meta, "⏰ 提醒："+rt)
	}
	if item.SourceLabel != "" {
		meta = append(meta, "来源："+item.SourceLabel)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "**%s**\n", item.Title)
	if len(meta) > 0 {
		fmt.Fprintf(&b, "<font color='grey'>%s</font>\n", strings.Join(meta, " · "))
	}
	if item.Notes != "" {
		fmt.Fprintf(&b, "\n%s", truncateStr(item.Notes, 300))
	}

	elements := []any{
		map[string]any{"tag": "markdown", "content": strings.TrimSpace(b.String())},
	}

	if item.Status != core.TodoStatusDone {
		btns := []map[string]any{
			cardButton("✅ 已完成", "primary", map[string]any{"action": "todo_complete", "todo_id": item.ID}),
			cardButton("⏰ 1小时后", "default", map[string]any{"action": "todo_snooze_1h", "todo_id": item.ID}),
			cardButton("📅 明早10点", "default", map[string]any{"action": "todo_snooze_tomorrow", "todo_id": item.ID}),
			cardButton("💬 交给AI辅助", "default", map[string]any{"action": "todo_start_session", "todo_id": item.ID}),
		}
		elements = append(elements, cardButtonRow(btns...))
	}

	footerBtns := []map[string]any{
		cardButton("📋 查看全部待办", "default", map[string]any{"action": "open_todos"}),
	}
	if u := s.todoBoardURL(); u != "" {
		footerBtns = append(footerBtns, cardLinkButton("🔗 打开看板", u))
	}
	elements = append(elements, cardButtonRow(footerBtns...))

	return cardRoot(template, headerTitle, item.ProjectName, tagText, tagColor, elements)
}

func (s *Surface) buildTodoDigestCard(slotLabel string, items []core.TodoItem) map[string]any {
	loc := s.todoLocation()
	now := time.Now().In(loc)

	doingCnt, todoCnt, overdueCnt := 0, 0, 0
	for _, it := range items {
		if it.Status == core.TodoStatusDoing {
			doingCnt++
		} else if it.Status == core.TodoStatusTodo {
			todoCnt++
		}
		if it.DueAt != nil && it.DueAt.Before(now) {
			overdueCnt++
		}
	}

	subtitle := fmt.Sprintf("进行中 %d · 待处理 %d", doingCnt, todoCnt)
	if overdueCnt > 0 {
		subtitle += fmt.Sprintf(" · 逾期 %d", overdueCnt)
	}

	elements := make([]any, 0, len(items)*2+3)
	if len(items) == 0 {
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": "🎉 当前没有未完成的待办事项！发送 `待办：...` 或在任意群发送 `/axon 待办 ...` 随时记录。",
		})
	} else {
		limit := len(items)
		if limit > 8 {
			limit = 8
		}
		for i, it := range items[:limit] {
			if i > 0 {
				elements = append(elements, map[string]any{"tag": "hr"})
			}
			icon := "⬜"
			if it.Status == core.TodoStatusDoing {
				icon = "🔵"
			}
			if it.Priority == core.TodoPriorityHigh {
				icon = "⭐"
			}
			var meta []string
			if it.ProjectName != "" {
				meta = append(meta, "📁 "+it.ProjectName)
			}
			if it.DueAt != nil {
				lbl := formatTodoTimeLocal(it.DueAt, loc)
				if it.DueAt.Before(now) {
					meta = append(meta, "🔴 逾期 "+lbl)
				} else {
					meta = append(meta, "⏰ "+lbl)
				}
			} else if it.RemindAt != nil {
				meta = append(meta, "⏰ "+formatTodoTimeLocal(it.RemindAt, loc))
			}
			line := fmt.Sprintf("%s **%s**", icon, it.Title)
			if len(meta) > 0 {
				line += fmt.Sprintf("\n<font color='grey'>%s</font>", strings.Join(meta, " · "))
			}
			elements = append(elements, map[string]any{"tag": "markdown", "content": line})

			rowBtns := []map[string]any{
				cardButton("✅ 完成", "primary", map[string]any{"action": "todo_complete", "todo_id": it.ID, "view": "digest"}),
			}
			if it.Status == core.TodoStatusTodo {
				rowBtns = append(rowBtns, cardButton("▶️ 开始", "default", map[string]any{"action": "todo_doing", "todo_id": it.ID, "view": "digest"}))
			}
			elements = append(elements, cardButtonRow(rowBtns...))
		}
		if len(items) > limit {
			elements = append(elements, map[string]any{
				"tag":     "markdown",
				"content": fmt.Sprintf("<font color='grey'>还有 %d 条未展示，打开 Web 看板查看全部。</font>", len(items)-limit),
			})
		}
	}

	footerBtns := []map[string]any{
		cardButton("🔄 刷新待办", "default", map[string]any{"action": "open_todos"}),
	}
	if u := s.todoBoardURL(); u != "" {
		footerBtns = append(footerBtns, cardLinkButton("🔗 打开看板", u))
	}
	elements = append(elements, map[string]any{"tag": "hr"})
	elements = append(elements, cardButtonRow(footerBtns...))

	title := "📋 个人待办清单"
	if strings.TrimSpace(slotLabel) != "" && slotLabel != "我的待办" {
		title = "📋 待办提醒 · " + slotLabel
	}
	return cardRoot("indigo", title, subtitle, fmt.Sprintf("%d 条待办", len(items)), "indigo", elements)
}

func cardLinkButton(label, url string) map[string]any {
	return map[string]any{
		"tag":  "button",
		"text": map[string]any{"tag": "plain_text", "content": label},
		"type": "default",
		"size": "small",
		"behaviors": []any{
			map[string]any{
				"type":        "open_url",
				"default_url": url,
			},
		},
	}
}

func formatTodoReminderText(item core.TodoItem) string {
	return fmt.Sprintf("⏰ [Axon 待办提醒] %s\n%s", item.Title, item.Notes)
}

func formatTodoListText(heading string, items []core.TodoItem) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s（共 %d 条）\n", heading, len(items))
	for _, it := range items {
		fmt.Fprintf(&b, "- [%s] %s", todoStatusLabel(it.Status), it.Title)
		if it.ProjectName != "" {
			fmt.Fprintf(&b, " (%s)", it.ProjectName)
		}
		b.WriteString("\n")
	}
	return b.String()
}
