package feishu

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
)

// HandleBotMenu routes clicks from Feishu Bot Custom Menus (`application.bot.menu_v6`).
func (s *Surface) HandleBotMenu(ctx context.Context, ev lark.BotMenuEvent) {
	im, ok := s.interactive()
	if !ok || s.ctrl == nil || strings.TrimSpace(ev.OperatorOpenID) == "" {
		return
	}
	if !s.isOwnerActor(ev.OperatorOpenID) {
		return
	}
	activeID := s.resolveUserSession(ev.OperatorOpenID)

	switch strings.ToLower(strings.TrimSpace(ev.EventKey)) {
	case "axon_workspace", "workspace", "ws", "topic":
		workspaces := s.listWorkspacesSafe(ctx)
		projects, _ := s.ctrl.ListProjects(ctx)
		_, _ = im.SendCard(ctx, "bot", "open_id", ev.OperatorOpenID, buildWorkspacesCard(workspaces, projects))

	case "axon_tasks", "tasks", "t":
		_, _ = im.SendCard(ctx, "bot", "open_id", ev.OperatorOpenID, s.buildTaskBoardCard(ctx))

	case "axon_todos", "todos", "todo":
		if !s.isVerifiedTodoOwner(ev.OperatorOpenID) {
			return
		}
		if tc := s.getTodoController(); tc != nil {
			items, _ := tc.ListTodos(ctx, "open", "")
			_, _ = im.SendCard(ctx, "bot", "open_id", ev.OperatorOpenID, s.buildTodoDigestCard("我的待办", items))
			return
		}
		_, _ = s.client.SendText(ctx, "bot", "open_id", ev.OperatorOpenID, "待办服务未就绪。")

	case "axon_sessions", "sessions", "ls":
		sessions, _ := s.ctrl.ListSessions(ctx)
		projects, _ := s.ctrl.ListProjects(ctx)
		_, _ = im.SendCard(ctx, "bot", "open_id", ev.OperatorOpenID, buildSessionsCard(sessions, projects, activeID, "all", 0))

	case "axon_new", "new":
		projects, _ := s.ctrl.ListProjects(ctx)
		workers := s.ctrl.ListWorkers()
		_, _ = im.SendCard(ctx, "bot", "open_id", ev.OperatorOpenID, buildNewSessionCard(projects, workers))

	case "axon_current", "axon_engine", "engine":
		var sessPtr *core.Session
		if activeID != "" {
			if sess, err := s.ctrl.GetSession(ctx, activeID); err == nil {
				sessPtr = &sess
			}
		}
		_, _ = im.SendCard(ctx, "bot", "open_id", ev.OperatorOpenID, buildEngineCard(sessPtr, s.ctrl.ListWorkers()))

	case "axon_history", "history":
		items, _ := s.ctrl.ListExternalSessions(ctx, 20, "")
		_, _ = im.SendCard(ctx, "bot", "open_id", ev.OperatorOpenID, buildHistoryCard(items, ""))

	case "axon_cron", "cron", "schedules":
		if sc := s.getScheduler(); sc != nil {
			if ov, err := sc.Overview(ctx); err == nil {
				_, _ = im.SendCard(ctx, "bot", "open_id", ev.OperatorOpenID, buildSchedulesCard(ov))
				return
			}
		}
		_, _ = s.client.SendText(ctx, "bot", "open_id", ev.OperatorOpenID, "定时任务服务未就绪。")

	case "axon_inbox", "inbox":
		items, _ := s.ctrl.ListInbox(ctx)
		if len(items) == 0 {
			_, _ = s.client.SendText(ctx, "bot", "open_id", ev.OperatorOpenID, "收件箱暂无待处理的 P0/P1 重要消息。")
			return
		}
		limit := len(items)
		if limit > 3 {
			limit = 3
		}
		for _, it := range items[:limit] {
			_, _ = im.SendCard(ctx, "bot", "open_id", ev.OperatorOpenID, buildInboxCard(it))
		}

	default:
		sessions, _ := s.ctrl.ListSessions(ctx)
		projects, _ := s.ctrl.ListProjects(ctx)
		_, _ = im.SendCard(ctx, "bot", "open_id", ev.OperatorOpenID, buildSessionsCard(sessions, projects, activeID, "all", 0))
	}
}

// HandleCardAction handles button clicks and dropdown selections on Feishu Interactive Card 2.0.
func (s *Surface) HandleCardAction(ctx context.Context, ev lark.CardActionEvent) *lark.CardActionResult {
	if !s.isOwnerActor(ev.OperatorOpenID) {
		return &lark.CardActionResult{
			ToastType: "warning",
			ToastText: "仅任务发起人可操作此卡片",
		}
	}
	if s.ctrl == nil {
		return &lark.CardActionResult{ToastType: "error", ToastText: "Axon 控制器未就绪"}
	}
	action, _ := ev.Value["action"].(string)
	if res, handled := s.handleTodoCardAction(ctx, ev, action); handled {
		return res
	}
	if res, handled := s.handleOutboundCardAction(ctx, ev, action); handled {
		return res
	}
	activeID := s.resolveBoundSession(ev.ChatID, "", ev.OperatorOpenID)

	switch action {
	case "open_tasks":
		return &lark.CardActionResult{
			Card: s.buildTaskBoardCard(ctx),
		}

	case "ack_all_tasks":
		acked := s.ackAllCompletedTasks()
		toast := "已将全部完工任务标为已看"
		if acked == 0 {
			toast = "当前没有未阅的完工任务"
		}
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: toast,
			Card:      s.buildTaskBoardCard(ctx),
		}

	case "open_sessions":
		sessions, _ := s.ctrl.ListSessions(ctx)
		projects, _ := s.ctrl.ListProjects(ctx)
		return &lark.CardActionResult{
			Card: buildSessionsCard(sessions, projects, activeID, "all", 0),
		}

	case "filter_sessions_project":
		projID := ev.Option
		if projID == "" {
			projID = "all"
		}
		sessions, _ := s.ctrl.ListSessions(ctx)
		projects, _ := s.ctrl.ListProjects(ctx)
		return &lark.CardActionResult{
			Card: buildSessionsCard(sessions, projects, activeID, projID, 0),
		}

	case "sessions_page":
		projID, _ := ev.Value["project_id"].(string)
		page := intFromAny(ev.Value["page"])
		sessions, _ := s.ctrl.ListSessions(ctx)
		projects, _ := s.ctrl.ListProjects(ctx)
		return &lark.CardActionResult{
			Card: buildSessionsCard(sessions, projects, activeID, projID, page),
		}

	case "resume_session":
		sid, _ := ev.Value["session_id"].(string)
		sess, err := s.ctrl.GetSession(ctx, sid)
		if err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "会话不存在或已删除"}
		}
		recent, _ := s.ctrl.ReplayEvents(ctx, sess.ID, 0)
		_, isTopic := s.detectWorkspace(ctx, ev.ChatID, "")
		if isTopic && ev.ChatID != "" {
			if im, ok := s.interactive(); ok {
				if topicCardID, sErr := im.SendCard(ctx, "bot", "chat_id", ev.ChatID, buildResumedSessionCard(sess, recent)); sErr == nil && topicCardID != "" {
					s.bindThread(ctx, ev.ChatID, topicCardID, "", topicCardID, sess.ID, "")
					return &lark.CardActionResult{
						ToastType: "success",
						ToastText: "已为「" + truncateStr(sess.Title, 18) + "」新开独立话题，点进去直接续聊",
					}
				}
			}
		}
		s.bindDM(ctx, ev.ChatID, ev.MessageID, ev.OperatorOpenID, sess.ID)
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: "已切换到：" + truncateStr(sess.Title, 24),
			Card:      buildResumedSessionCard(sess, recent),
		}

	case "open_new":
		projects, _ := s.ctrl.ListProjects(ctx)
		return &lark.CardActionResult{
			Card: buildNewSessionCard(projects, s.ctrl.ListWorkers()),
		}

	case "create_session":
		projID, _ := ev.Value["project_id"].(string)
		var (
			sess core.Session
			err  error
		)
		if projID != "" {
			sess, err = s.ctrl.CreateSessionInProject(ctx, projID, "新对话", "", "")
		} else {
			sess, err = s.ctrl.CreateSession(ctx, "新对话", "", "")
		}
		if err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "创建失败：" + err.Error()}
		}
		s.bind(ev.ChatID, "", ev.OperatorOpenID, sess.ID)
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: "已新建并绑定会话",
			Card:      buildResumedSessionCard(sess, nil),
		}

	case "open_engine":
		sid, _ := ev.Value["session_id"].(string)
		if sid == "" {
			sid = activeID
		}
		var sessPtr *core.Session
		if sid != "" {
			if sess, err := s.ctrl.GetSession(ctx, sid); err == nil {
				sessPtr = &sess
			}
		}
		preserveCard, _ := ev.Value["preserve_card"].(bool)
		if preserveCard && ev.MessageID != "" {
			if im, ok := s.interactive(); ok {
				_, isTopic := s.detectWorkspace(ctx, ev.ChatID, "")
				cardMsgID, rErr := im.ReplyCard(ctx, "bot", ev.MessageID, buildEngineCard(sessPtr, s.ctrl.ListWorkers()), isTopic)
				if rErr == nil && cardMsgID != "" && sid != "" {
					s.bindThread(ctx, ev.ChatID, ev.MessageID, "", cardMsgID, sid, "")
					return &lark.CardActionResult{
						ToastType: "info",
						ToastText: "已弹出引擎/模型切换卡片",
					}
				}
			}
		}
		return &lark.CardActionResult{
			Card: buildEngineCard(sessPtr, s.ctrl.ListWorkers()),
		}

	case "switch_engine":
		sid, _ := ev.Value["session_id"].(string)
		if sid == "" {
			sid = activeID
		}
		target := strings.TrimSpace(ev.Option)
		if sid == "" || target == "" {
			return &lark.CardActionResult{ToastType: "warning", ToastText: "请先选择一个会话"}
		}
		if err := s.ctrl.SwitchWorker(ctx, sid, target); err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "切换失败：" + err.Error()}
		}
		sess, _ := s.ctrl.GetSession(ctx, sid)
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: "已切换引擎为 " + engineLabel(target),
			Card:      buildEngineCard(&sess, s.ctrl.ListWorkers()),
		}

	case "switch_model":
		sid, _ := ev.Value["session_id"].(string)
		if sid == "" {
			sid = activeID
		}
		model := strings.TrimSpace(ev.Option)
		sess, err := s.ctrl.UpdateSessionWorkerConfig(ctx, sid, model, "")
		if err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "切换模型失败：" + err.Error()}
		}
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: "已切换模型为 " + model,
			Card:      buildEngineCard(&sess, s.ctrl.ListWorkers()),
		}

	case "switch_thinking":
		sid, _ := ev.Value["session_id"].(string)
		if sid == "" {
			sid = activeID
		}
		lv := strings.TrimSpace(ev.Option)
		sess, err := s.ctrl.UpdateSessionWorkerConfig(ctx, sid, "", lv)
		if err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "切换思考强度失败：" + err.Error()}
		}
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: "思考强度已设为 " + lv,
			Card:      buildEngineCard(&sess, s.ctrl.ListWorkers()),
		}

	case "open_history":
		items, _ := s.ctrl.ListExternalSessions(ctx, 20, "")
		return &lark.CardActionResult{
			Card: buildHistoryCard(items, ""),
		}

	case "adopt_external":
		adapterName, _ := ev.Value["adapter_name"].(string)
		externalID, _ := ev.Value["external_id"].(string)
		sourcePath, _ := ev.Value["source_path"].(string)
		sess, err := s.ctrl.AdoptExternalSession(ctx, adapterName, externalID, sourcePath)
		if err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "认领失败：" + err.Error()}
		}
		recent, _ := s.ctrl.ReplayEvents(ctx, sess.ID, 0)
		_, isTopic := s.detectWorkspace(ctx, ev.ChatID, "")
		if isTopic && ev.ChatID != "" {
			if im, ok := s.interactive(); ok {
				if topicCardID, sErr := im.SendCard(ctx, "bot", "chat_id", ev.ChatID, buildResumedSessionCard(sess, recent)); sErr == nil && topicCardID != "" {
					s.bindThread(ctx, ev.ChatID, topicCardID, "", topicCardID, sess.ID, "")
					return &lark.CardActionResult{
						ToastType: "success",
						ToastText: "已认领并在群内新开独立话题，点进去直接续聊",
					}
				}
			}
		}
		s.bindDM(ctx, ev.ChatID, ev.MessageID, ev.OperatorOpenID, sess.ID)
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: "已认领并接管历史会话",
			Card:      buildResumedSessionCard(sess, recent),
		}

	case "stop_turn":
		sid, _ := ev.Value["session_id"].(string)
		if sid == "" {
			sid = activeID
		}
		if sid == "" {
			return &lark.CardActionResult{ToastType: "warning", ToastText: "当前无绑定会话"}
		}
		if err := s.ctrl.CancelTurn(ctx, sid); err != nil {
			return &lark.CardActionResult{ToastType: "warning", ToastText: err.Error()}
		}
		return &lark.CardActionResult{ToastType: "success", ToastText: "已发送停止指令"}

	case "ask_question_reply":
		sid, _ := ev.Value["session_id"].(string)
		if sid == "" {
			sid = activeID
		}
		answer, _ := ev.Value["answer"].(string)
		answer = strings.TrimSpace(answer)
		if sid == "" || answer == "" {
			return &lark.CardActionResult{ToastType: "warning", ToastText: "无效的问答选项或会话"}
		}
		cardKey := strings.TrimSpace(ev.MessageID)
		s.mu.Lock()
		if cardKey != "" {
			if s.answeredAskCards == nil {
				s.answeredAskCards = make(map[string]time.Time)
			}
			if _, already := s.answeredAskCards[cardKey]; already {
				s.mu.Unlock()
				return &lark.CardActionResult{ToastType: "info", ToastText: "此提问卡片已提交过回答"}
			}
			s.answeredAskCards[cardKey] = time.Now()
			if len(s.answeredAskCards) > 256 {
				cutoff := time.Now().Add(-24 * time.Hour)
				for k, ts := range s.answeredAskCards {
					if ts.Before(cutoff) {
						delete(s.answeredAskCards, k)
					}
				}
			}
		}
		if s.sessionToMsg[sid] == "" && ev.MessageID != "" {
			s.sessionToMsg[sid] = ev.MessageID
		}
		s.mu.Unlock()

		s.inFlightOps.Add(1)
		go func(sessionID, replyText, msgID string) {
			defer s.inFlightOps.Add(-1)
			if _, err := s.ctrl.SendPromptWithMode(context.Background(), sessionID, "feishu", replyText, "auto"); err != nil {
				if msgID != "" {
					s.mu.Lock()
					delete(s.answeredAskCards, msgID)
					s.mu.Unlock()
				}
				if s.client != nil && msgID != "" {
					_, _ = s.client.ReplyText(context.Background(), "bot", msgID, "⚠️ 提交回答失败："+err.Error()+"（可重新点击或直接回复）", false)
				}
			}
		}(sid, answer, cardKey)
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: "已提交回答，正在继续执行...",
		}

	case "watchdog_retry":
		sid, _ := ev.Value["session_id"].(string)
		if sid == "" {
			sid = activeID
		}
		type watchdogRetrier interface {
			RetryStalledSession(ctx context.Context, sessionID, surfaceName string) error
		}
		wr, ok := s.ctrl.(watchdogRetrier)
		if !ok || sid == "" {
			return &lark.CardActionResult{ToastType: "warning", ToastText: "暂不支持自动续跑"}
		}
		go func() {
			_ = wr.RetryStalledSession(context.Background(), sid, "feishu")
		}()
		return &lark.CardActionResult{ToastType: "success", ToastText: "已中断卡住的任务并开始续跑"}

	case "accept_skill_proposal", "dismiss_skill_proposal":
		propID, _ := ev.Value["proposal_id"].(string)
		type proposalResolver interface {
			AcceptSkillProposal(ctx context.Context, proposalID, overrideContent string) (core.SkillProposal, error)
			DismissSkillProposal(ctx context.Context, proposalID string) (core.SkillProposal, error)
		}
		pr, ok := s.ctrl.(proposalResolver)
		if !ok || propID == "" {
			return &lark.CardActionResult{ToastType: "warning", ToastText: "当前服务不支持 Skill 建议审批"}
		}
		if action == "accept_skill_proposal" {
			p, err := pr.AcceptSkillProposal(ctx, propID, "")
			if err != nil {
				return &lark.CardActionResult{ToastType: "error", ToastText: "采纳失败：" + err.Error()}
			}
			return &lark.CardActionResult{ToastType: "success", ToastText: "已采纳并写入 Skill：" + p.SkillName}
		}
		if _, err := pr.DismissSkillProposal(ctx, propID); err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "忽略失败：" + err.Error()}
		}
		return &lark.CardActionResult{ToastType: "info", ToastText: "已忽略该 Skill 建议"}

	case "promote_queued":
		sid, _ := ev.Value["session_id"].(string)
		qid, _ := ev.Value["queue_id"].(string)
		if sid == "" {
			sid = activeID
		}
		if sid == "" || qid == "" {
			return &lark.CardActionResult{ToastType: "warning", ToastText: "排队记录已失效"}
		}
		// Move this card to the front of pendingQueued so it upgrades in-place when EventUserMessage fires!
		s.mu.Lock()
		if list := s.pendingQueued[sid]; len(list) > 1 {
			for i, item := range list {
				if item.QueueID == qid || (ev.MessageID != "" && item.CardMsgID == ev.MessageID) {
					reordered := append([]pendingQueuedCard{item}, list[:i]...)
					reordered = append(reordered, list[i+1:]...)
					s.pendingQueued[sid] = reordered
					break
				}
			}
		}
		s.mu.Unlock()
		if err := s.ctrl.PromoteQueuedPrompt(ctx, sid, qid); err != nil {
			return &lark.CardActionResult{ToastType: "warning", ToastText: "插队失败：" + err.Error()}
		}
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: "⚡ 正在打断当前任务并立即执行此条指令...",
		}

	case "remove_queued":
		sid, _ := ev.Value["session_id"].(string)
		qid, _ := ev.Value["queue_id"].(string)
		if sid == "" {
			sid = activeID
		}
		var promptText string
		s.mu.Lock()
		list := s.pendingQueued[sid]
		for i, item := range list {
			if item.QueueID == qid || (ev.MessageID != "" && item.CardMsgID == ev.MessageID) {
				promptText = item.PromptText
				s.pendingQueued[sid] = append(list[:i], list[i+1:]...)
				break
			}
		}
		s.mu.Unlock()
		if sid != "" && qid != "" {
			if err := s.ctrl.RemoveQueuedPrompt(ctx, sid, qid); err != nil {
				return &lark.CardActionResult{ToastType: "warning", ToastText: "已不在队列中"}
			}
		}
		return &lark.CardActionResult{
			ToastType: "info",
			ToastText: "已移出待执行队列",
			Card:      buildQueuedCancelledCard(promptText),
		}

	case "show_diff":
		sid, _ := ev.Value["session_id"].(string)
		if sid == "" {
			sid = activeID
		}
		snap, err := s.ctrl.GetDiff(ctx, sid)
		if err != nil {
			return &lark.CardActionResult{ToastType: "warning", ToastText: "无法获取变更：" + err.Error()}
		}
		summary := strings.TrimSpace(snap.Stat)
		if summary == "" {
			summary = strings.TrimSpace(snap.Status)
		}
		if summary == "" {
			summary = "当前工作区无未提交的代码变更。"
		} else {
			summary = "```text\n" + truncateStr(summary, 3500) + "\n```"
		}
		if im, ok := s.interactive(); ok && ev.ChatID != "" {
			_, _ = im.SendCard(ctx, "bot", "chat_id", ev.ChatID, cardRoot("slate", "Axon · 代码变更摘要", sid, "", "", []any{
				map[string]any{"tag": "markdown", "content": summary},
			}))
		}
		return &lark.CardActionResult{ToastType: "info", ToastText: "已发送代码变更摘要"}

	case "open_schedules":
		sc := s.getScheduler()
		if sc == nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "定时任务服务未就绪"}
		}
		ov, err := sc.Overview(ctx)
		if err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "加载失败：" + err.Error()}
		}
		return &lark.CardActionResult{Card: buildSchedulesCard(ov)}

	case "run_schedule":
		sc := s.getScheduler()
		if sc == nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "定时任务服务未就绪"}
		}
		tid, _ := ev.Value["task_id"].(string)
		if _, err := sc.RunNow(ctx, tid, "feishu"); err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "触发失败：" + err.Error()}
		}
		ov, _ := sc.Overview(ctx)
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: "已触发执行，完成后会推送结果",
			Card:      buildSchedulesCard(ov),
		}

	case "toggle_schedule":
		sc := s.getScheduler()
		if sc == nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "定时任务服务未就绪"}
		}
		tid, _ := ev.Value["task_id"].(string)
		enabled, _ := ev.Value["enabled"].(bool)
		if _, err := sc.ToggleTask(ctx, tid, enabled); err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "操作失败：" + err.Error()}
		}
		ov, _ := sc.Overview(ctx)
		msg := "已暂停该定时任务"
		if enabled {
			msg = "已启用该定时任务"
		}
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: msg,
			Card:      buildSchedulesCard(ov),
		}

	case "open_workspaces":
		workspaces := s.listWorkspacesSafe(ctx)
		projects, _ := s.ctrl.ListProjects(ctx)
		return &lark.CardActionResult{
			Card: buildWorkspacesCard(workspaces, projects),
		}

	case "create_workspace":
		wm, ok := s.workspaceClient()
		if !ok {
			return &lark.CardActionResult{ToastType: "error", ToastText: "当前飞书客户端不支持自动建群"}
		}
		projID, _ := ev.Value["project_id"].(string)
		name, _ := ev.Value["name"].(string)
		owner := ev.OperatorOpenID
		if owner == "" {
			owner = s.ownerOpenID
		}
		desc := "1 话题 = 1 独立并发 Agent 会话：发新话题自动开新会话，话题内直接回复续聊。"
		if projID != "" {
			if p, err := s.ctrl.GetProject(ctx, projID); err == nil && p.Name != "" {
				if name == "" {
					name = "Axon · " + p.Name
				}
				desc = fmt.Sprintf("项目「%s」专属并发话题工作台：每个新话题自动继承该项目代码目录与背景知识。", p.Name)
			}
		}
		chat, err := wm.CreateTopicChat(ctx, name, desc, owner)
		if err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: truncateStr(err.Error(), 90)}
		}
		ws := core.FeishuWorkspace{
			ChatID:      chat.ChatID,
			Name:        chat.Name,
			ProjectID:   projID,
			ChatMode:    "topic",
			OwnerOpenID: owner,
			CreatedAt:   time.Now().UTC(),
		}
		if st := s.getBindingStore(); st != nil {
			_, _ = st.UpsertFeishuWorkspace(ctx, ws)
		}
		if im, ok := s.interactive(); ok {
			_, _ = im.SendCard(ctx, "bot", "chat_id", chat.ChatID, cardRoot("wathet", "🎉 "+ws.Name+" 已就绪", "1 话题 = 1 独立并发会话", "话题模式", "blue", []any{
				map[string]any{
					"tag": "markdown",
					"content": "**使用方式：**\n" +
						"1. 在本群直接发 **新话题** = 开启 1 个独立并发会话（首句可加 `@codex` / `@agy` / `@pi` 指定引擎）\n" +
						"2. 点进任意话题 **直接回复** = 无缝续聊该会话（无需 `@机器人`，不串台）\n" +
						"3. 定时任务结果与 P0/P1 告警会自动在本群新开独立话题，点进去即可追问",
				},
			}))
		}
		workspaces := s.listWorkspacesSafe(ctx)
		projects, _ := s.ctrl.ListProjects(ctx)
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: "已创建话题群：" + ws.Name,
			Card:      buildWorkspacesCard(workspaces, projects),
		}

	case "resolve_decision":
		decisionID, _ := ev.Value["decision_id"].(string)
		option, _ := ev.Value["option"].(string)
		sessionID, _ := ev.Value["session_id"].(string)
		type decisionPicker interface {
			PickDecisionCard(ctx context.Context, cardID, optionLabel, customNote, surfaceName string, notifyRouter bool) (core.DecisionCard, error)
		}
		dp, ok := s.ctrl.(decisionPicker)
		if !ok {
			return &lark.CardActionResult{ToastType: "error", ToastText: "当前服务暂不支持决策卡回调"}
		}

		// Pin the upcoming Super Brain reply directly under the clicked decision card so it
		// never falls back to a stale sessionReply thread from an earlier restart.
		cardMsgID := strings.TrimSpace(ev.MessageID)
		chatID := strings.TrimSpace(ev.ChatID)
		inTopic := false
		isDM := false
		s.mu.RLock()
		dt, hasDT := s.decisionCardTargets[decisionID]
		if cardMsgID == "" {
			if hasDT && dt.CardMsgID != "" {
				cardMsgID = dt.CardMsgID
			} else {
				cardMsgID = s.decisionCardMsg[decisionID]
			}
		}
		if chatID == "" && hasDT {
			chatID = dt.ChatID
		}
		if sessionID == "" {
			if hasDT && dt.SessionID != "" {
				sessionID = dt.SessionID
			} else if cardMsgID != "" {
				sessionID = s.rootToSession[cardMsgID]
			}
		}
		if hasDT && (chatID == "" || chatID == dt.ChatID) {
			inTopic = dt.InTopic
			isDM = dt.IsDM
		} else if chatID != "" {
			if s.chatModes[chatID] == "p2p" {
				isDM = true
			} else if s.chatModes[chatID] == "topic" {
				inTopic = true
			}
		}
		s.mu.RUnlock()
		if chatID != "" && !inTopic && !isDM {
			if _, isTopic := s.detectWorkspace(ctx, chatID, ""); isTopic {
				inTopic = true
			}
		}

		reqID := s.nextRequestID()
		promptCtx := core.WithPromptRequestID(ctx, reqID)
		s.queueDecisionReplyTarget(sessionID, reqID, cardMsgID, chatID, "", inTopic, isDM)

		beforeCall := time.Now().UTC()
		updated, err := dp.PickDecisionCard(promptCtx, decisionID, option, "", "feishu", true)
		if err != nil {
			s.removePendingQueuedByRequestID(sessionID, reqID)
			return &lark.CardActionResult{ToastType: "error", ToastText: "确认失败：" + err.Error()}
		}
		if cardMsgID != "" && updated.State != core.DecisionStatePending && updated.State != core.DecisionStateReceded {
			s.mu.Lock()
			delete(s.msgToDecision, cardMsgID)
			s.mu.Unlock()
		}
		pickedOpt := core.DecisionOption{Label: option}
		for _, opt := range updated.Options {
			if strings.EqualFold(strings.TrimSpace(opt.Label), strings.TrimSpace(option)) ||
				(opt.Key != "" && strings.EqualFold(strings.TrimSpace(opt.Key), strings.TrimSpace(option))) {
				pickedOpt = opt
				break
			}
		}
		alreadySettled := updated.State != core.DecisionStatePicked ||
			(updated.ResolvedAt != nil && updated.ResolvedAt.Before(beforeCall)) ||
			(strings.TrimSpace(updated.PickedOption) != "" &&
				!strings.EqualFold(strings.TrimSpace(updated.PickedOption), strings.TrimSpace(pickedOpt.Label)) &&
				!strings.EqualFold(strings.TrimSpace(updated.PickedOption), strings.TrimSpace(option)))
		toastText := "已确认「" + option + "」，中枢主脑已开始推进"
		if alreadySettled {
			s.removePendingQueuedByRequestID(sessionID, reqID)
			toastText = "该待决事项已处理"
		} else if core.ResolveDecisionOptionEffect(pickedOpt) == core.DecisionEffectAck {
			s.removePendingQueuedByRequestID(sessionID, reqID)
			toastText = "已归档「" + option + "」"
		}
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: toastText,
			Card:      buildDecisionCard(updated),
		}

	case "dismiss_decision":
		decisionID, _ := ev.Value["decision_id"].(string)
		type decisionDismisser interface {
			DismissDecisionCard(ctx context.Context, cardID string) (core.DecisionCard, error)
		}
		dd, ok := s.ctrl.(decisionDismisser)
		if !ok {
			return &lark.CardActionResult{ToastType: "error", ToastText: "当前服务暂不支持忽略决策卡"}
		}
		updated, err := dd.DismissDecisionCard(ctx, decisionID)
		if err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "忽略失败：" + err.Error()}
		}
		s.mu.Lock()
		if cardMsgID := strings.TrimSpace(ev.MessageID); cardMsgID != "" {
			delete(s.msgToDecision, cardMsgID)
		} else if cardMsgID := s.decisionCardMsg[decisionID]; cardMsgID != "" {
			delete(s.msgToDecision, cardMsgID)
		}
		s.mu.Unlock()
		return &lark.CardActionResult{
			ToastType: "info",
			ToastText: "已忽略此待决事项",
			Card:      buildDecisionCard(updated),
		}

	case "dispatch_inbox":
		inboxID, _ := ev.Value["inbox_id"].(string)
		workerName, _ := ev.Value["worker"].(string)
		sess, err := s.ctrl.DispatchInbox(ctx, inboxID, workerName, "")
		if err != nil {
			return &lark.CardActionResult{ToastType: "error", ToastText: "派单失败：" + err.Error()}
		}
		_, isTopic := s.detectWorkspace(ctx, ev.ChatID, "")
		if isTopic && ev.MessageID != "" {
			s.bindThread(ctx, ev.ChatID, ev.MessageID, "", ev.MessageID, sess.ID, inboxID)
			if im, ok := s.interactive(); ok {
				turn := &liveTurnState{
					SessionID:     sess.ID,
					SessionTitle:  sess.Title,
					WorkerName:    sess.ActiveWorker.AdapterName,
					ModelName:     sess.ActiveWorker.Model,
					PublicBaseURL: s.PublicBaseURL(),
					ChatID:        ev.ChatID,
					ReplyToMsgID:  ev.MessageID,
					InTopic:       true,
					HasRepo:       sessionHasRepo(sess),
					StartedAt:     time.Now(),
					Status:        "running",
					PhaseText:     "正在分析告警并排查...",
				}
				if cardMsgID, cErr := im.ReplyCard(ctx, "bot", ev.MessageID, buildLiveTurnCard(turn), true); cErr == nil && cardMsgID != "" {
					turn.CardMsgID = cardMsgID
					s.bindThread(ctx, ev.ChatID, ev.MessageID, "", cardMsgID, sess.ID, inboxID)
					s.mu.Lock()
					s.activeTurns[sess.ID] = turn
					s.mu.Unlock()
				}
			}
			return &lark.CardActionResult{
				ToastType: "success",
				ToastText: "已在本话题启动 " + engineLabel(sess.ActiveWorker.AdapterName) + " 排查",
			}
		}
		s.bindDM(ctx, ev.ChatID, ev.MessageID, ev.OperatorOpenID, sess.ID)
		return &lark.CardActionResult{
			ToastType: "success",
			ToastText: "已派单并绑定会话",
			Card:      buildResumedSessionCard(sess, nil),
		}
	}

	return &lark.CardActionResult{ToastType: "info", ToastText: "已收到操作"}
}
