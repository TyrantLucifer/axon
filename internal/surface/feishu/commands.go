package feishu

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
)

// handleSlashCommand dispatches built-in Feishu Bot slash commands.
// It returns true if the message was completely handled and should not fall through to prompt execution.
func (s *Surface) handleSlashCommand(
	ctx context.Context,
	ev lark.MessageEvent,
	text, replyTo, activeID string,
	ws core.FeishuWorkspace,
	isTopicGroup, isPublicGroup, replyInThread, hasInteractive bool,
	im InteractiveMessenger,
) bool {
	if handled, _ := s.handleKernelCommand(ctx, ev, text, replyTo, activeID, ws, isTopicGroup, isPublicGroup, replyInThread, hasInteractive, im); handled {
		return true
	}
	if s.handleSuperSlashCommand(ctx, ev, text, replyTo, isPublicGroup, replyInThread, hasInteractive, im) {
		return true
	}
	switch {
	case text == "/workspace" || strings.HasPrefix(text, "/workspace "):
		rest := ""
		if strings.HasPrefix(text, "/workspace ") {
			rest = strings.TrimSpace(strings.TrimPrefix(text, "/workspace "))
		}
		s.handleWorkspaceCommand(ctx, ev, replyTo, replyInThread, rest, hasInteractive, im)
		return true

	case text == "/tasks" || text == "任务":
		if !s.isOwnerActor(ev.SenderID) {
			return true
		}
		// Never leak cross-session private task summaries into shared/public coworker groups:
		// deliver privately to owner's DM instead.
		if isPublicGroup {
			ownerID := strings.TrimSpace(s.ownerOpenID)
			if ownerID == "" {
				ownerID = strings.TrimSpace(ev.SenderID)
			}
			if ownerID != "" {
				if hasInteractive {
					_, _ = im.SendCard(ctx, "bot", "open_id", ownerID, s.buildTaskBoardCard(ctx))
				} else {
					_, _ = s.client.SendText(ctx, "bot", "open_id", ownerID, s.formatTaskBoardText(ctx))
				}
			}
			return true
		}
		if hasInteractive {
			_, _ = im.ReplyCard(ctx, "bot", replyTo, s.buildTaskBoardCard(ctx), replyInThread)
			return true
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, s.formatTaskBoardText(ctx), replyInThread)
		return true

	case text == "/menu" || text == "/help" || text == "菜单":
		if hasInteractive {
			sessions, _ := s.ctrl.ListSessions(ctx)
			_, _ = im.ReplyCard(ctx, "bot", replyTo, buildControlPanelCard(sessions, activeID), replyInThread)
			return true
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo,
			"Axon 飞书控制台：\n- 高频：/menu /super /new /fork /stop /engine /todo /memo /send\n- 管理：/tasks /diff /cron /workspace /history /case /agents\n- 同事群：@Axon（无按钮卡片）| /a（本人身份回话题）| /super 或 /a?（私密给主脑）",
			replyInThread)
		return true

	case text == "/cron" || strings.HasPrefix(text, "/cron "):
		s.handleCronCommand(ctx, replyTo, strings.TrimSpace(strings.TrimPrefix(text, "/cron")), hasInteractive, im)
		return true

	case text == "/engine":
		if hasInteractive {
			var sessPtr *core.Session
			if activeID != "" {
				if sess, err := s.ctrl.GetSession(ctx, activeID); err == nil {
					sessPtr = &sess
				}
			}
			_, _ = im.ReplyCard(ctx, "bot", replyTo, buildEngineCard(sessPtr, s.ctrl.ListWorkers()), replyInThread)
			return true
		}

	case text == "/history" || strings.HasPrefix(text, "/history "):
		if hasInteractive {
			q := strings.TrimSpace(strings.TrimPrefix(text, "/history"))
			items, _ := s.ctrl.ListExternalSessions(ctx, 20, q)
			_, _ = im.ReplyCard(ctx, "bot", replyTo, buildHistoryCard(items, q), replyInThread)
			return true
		}

	case text == "/stop":
		if activeID == "" {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "当前话题没有正在运行的会话。", replyInThread)
			return true
		}
		if err := s.ctrl.CancelTurn(ctx, activeID); err != nil {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "停止失败: "+err.Error(), replyInThread)
			return true
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, "已发送停止指令。", replyInThread)
		return true

	case text == "/status":
		if activeID == "" {
			if hasInteractive {
				sessions, _ := s.ctrl.ListSessions(ctx)
				projects, _ := s.ctrl.ListProjects(ctx)
				_, _ = im.ReplyCard(ctx, "bot", replyTo, buildSessionsCard(sessions, projects, "", "all", 0), replyInThread)
				return true
			}
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "当前尚未绑定会话，直接发消息会自动创建或发送 `/s` 选择。", replyInThread)
			return true
		}
		sess, err := s.ctrl.GetSession(ctx, activeID)
		if err != nil {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "查询当前会话失败: "+err.Error(), replyInThread)
			return true
		}
		if hasInteractive {
			recent, _ := s.ctrl.ReplayEvents(ctx, sess.ID, 0)
			_, _ = im.ReplyCard(ctx, "bot", replyTo, buildResumedSessionCard(sess, recent), replyInThread)
			return true
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, fmt.Sprintf("当前会话: %s [%s/%s] %s", sess.ID, sess.ActiveWorker.AdapterName, sess.Status, sess.Title), replyInThread)
		return true

	case text == "/diff":
		if activeID == "" {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "当前尚未绑定会话，请先用 `/s` 选择会话。", replyInThread)
			return true
		}
		snap, err := s.ctrl.GetDiff(ctx, activeID)
		if err != nil {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "无法获取变更: "+err.Error(), replyInThread)
			return true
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
		if hasInteractive {
			_, _ = im.ReplyCard(ctx, "bot", replyTo, cardRoot("slate", "Axon · 代码变更摘要", activeID, "", "", []any{
				map[string]any{"tag": "markdown", "content": summary},
			}), replyInThread)
			return true
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, summary, replyInThread)
		return true

	case text == "/new" || strings.HasPrefix(text, "/new "):
		rest := strings.TrimSpace(strings.TrimPrefix(text, "/new"))
		if rest == "" && hasInteractive {
			projects, _ := s.ctrl.ListProjects(ctx)
			_, _ = im.ReplyCard(ctx, "bot", replyTo, buildNewSessionCard(projects, s.ctrl.ListWorkers()), replyInThread)
			return true
		}
		workerName, title := parseNewCommand(rest)
		var (
			sess core.Session
			err  error
		)
		if isTopicGroup && ws.ProjectID != "" {
			sess, err = s.ctrl.CreateSessionInProject(ctx, ws.ProjectID, title, "", workerName)
		} else {
			sess, err = s.ctrl.CreateSession(ctx, title, "", workerName)
		}
		if err != nil {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "创建会话失败: "+err.Error(), replyInThread)
			return true
		}
		if isTopicGroup {
			s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, ev.MessageID, sess.ID, "", isPublicGroup)
		} else {
			s.bindDM(ctx, ev.ChatID, replyTo, ev.SenderID, sess.ID)
		}
		if hasInteractive {
			cardMsgID, _ := im.ReplyCard(ctx, "bot", replyTo, buildResumedSessionCard(sess, nil), replyInThread)
			if cardMsgID != "" {
				s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, cardMsgID, sess.ID, "", isPublicGroup)
			}
			return true
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo,
			fmt.Sprintf("已创建并绑定会话 `%s` (worker=%s)。直接回复此话题即可继续，回到电脑用 `axon attach %s` 或 Web 无缝接管。",
				sess.ID, sess.ActiveWorker.AdapterName, sess.ID), replyInThread)
		return true

	case strings.HasPrefix(text, "/bind "):
		targetID := strings.TrimSpace(strings.TrimPrefix(text, "/bind "))
		sess, err := s.ctrl.GetSession(ctx, targetID)
		if err != nil {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "未找到会话: "+targetID, replyInThread)
			return true
		}
		if isTopicGroup {
			s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, ev.MessageID, targetID, "", isPublicGroup)
		} else {
			s.bindDM(ctx, ev.ChatID, replyTo, ev.SenderID, targetID)
		}
		if hasInteractive {
			recent, _ := s.ctrl.ReplayEvents(ctx, sess.ID, 0)
			cardMsgID, _ := im.ReplyCard(ctx, "bot", replyTo, buildResumedSessionCard(sess, recent), replyInThread)
			if cardMsgID != "" {
				s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, cardMsgID, targetID, "", isPublicGroup)
			}
			return true
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, "已绑定当前话题到会话 `"+targetID+"`。", replyInThread)
		return true

	case text == "/fork" || strings.HasPrefix(text, "/fork "):
		if activeID == "" {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "当前尚未绑定会话，请先用 `/s` 选择会话后再执行 `/fork`。", replyInThread)
			return true
		}
		type sessionForker interface {
			ForkSession(ctx context.Context, sessionID string, opts core.ForkSessionOptions) (core.Session, error)
		}
		fk, ok := s.ctrl.(sessionForker)
		if !ok {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "当前服务暂不支持对话分叉（fork）。", replyInThread)
			return true
		}
		customTitle := ""
		if strings.HasPrefix(text, "/fork ") {
			customTitle = strings.TrimSpace(strings.TrimPrefix(text, "/fork "))
		}
		forked, err := fk.ForkSession(ctx, activeID, core.ForkSessionOptions{Title: customTitle})
		if err != nil {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "分叉会话失败: "+err.Error(), replyInThread)
			return true
		}
		if isTopicGroup {
			s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, ev.MessageID, forked.ID, "", isPublicGroup)
		} else {
			s.bindDM(ctx, ev.ChatID, replyTo, ev.SenderID, forked.ID)
		}
		if hasInteractive {
			recent, _ := s.ctrl.ReplayEvents(ctx, forked.ID, 0)
			cardMsgID, _ := im.ReplyCard(ctx, "bot", replyTo, buildResumedSessionCard(forked, recent), replyInThread)
			if cardMsgID != "" {
				s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, cardMsgID, forked.ID, "", isPublicGroup)
			}
			return true
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo,
			fmt.Sprintf("已从 `%s` 分叉出新会话 `%s`（%s），当前对话已自动切换至新分支。",
				activeID, forked.ID, forked.Title), replyInThread)
		return true

	case text == "/agents" || text == "专家":
		type presetLister interface {
			ListAgentPresets() ([]core.AgentPreset, error)
		}
		if pl, ok := s.ctrl.(presetLister); ok {
			presets, _ := pl.ListAgentPresets()
			var b strings.Builder
			b.WriteString("可用专家预设（发新话题首句 `@别名 内容` 即可直接召唤，或在对话中发 `/delegate @别名 子任务` 后台委派）：\n")
			for _, p := range presets {
				aliases := "@" + p.ID
				for _, a := range p.Aliases {
					aliases += " / @" + a
				}
				fmt.Fprintf(&b, "- %s **%s**（%s · 引擎 `%s`）：%s\n", p.Avatar, p.Name, aliases, p.Worker, p.Description)
			}
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, b.String(), replyInThread)
			return true
		}

	case strings.HasPrefix(strings.ToLower(text), "/delegate "):
		if activeID == "" {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "当前没有活跃会话，请先在一个会话或话题中发送 `/delegate @review 审查任务`。", replyInThread)
			return true
		}
		type inlinePresetDelegator interface {
			TryInlinePresetDelegate(ctx context.Context, parentSessionID, surface, text string, attachments []core.Attachment, extraContext string) (core.DelegationTask, bool, string, error)
		}
		if idg, ok := s.ctrl.(inlinePresetDelegator); ok {
			dlg, handled, _, dErr := idg.TryInlinePresetDelegate(ctx, activeID, "feishu", text, nil, "")
			if handled {
				if dErr != nil {
					_, _ = s.client.ReplyText(ctx, "bot", replyTo, "委派失败："+dErr.Error(), replyInThread)
					return true
				}
				_, _ = s.client.ReplyText(ctx, "bot", replyTo, s.formatDelegationAck(ctx, dlg), replyInThread)
				return true
			}
		}
		type delegator interface {
			GetAgentPreset(idOrAlias string) (core.AgentPreset, error)
			DelegateSubtask(ctx context.Context, parentSessionID, presetID, workerName, task string) (core.DelegationTask, error)
		}
		dl, ok := s.ctrl.(delegator)
		if !ok {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "当前服务暂不支持后台专家委派。", replyInThread)
			return true
		}
		rest := strings.TrimSpace(text[len("/delegate "):])
		parts := strings.SplitN(rest, " ", 2)
		if len(parts) < 2 || strings.TrimSpace(parts[1]) == "" {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "用法：`/delegate @review 请帮我审查这个模块的边界条件`", replyInThread)
			return true
		}
		target := strings.TrimLeft(strings.TrimSpace(parts[0]), "@/")
		taskText := strings.TrimSpace(parts[1])
		presetID, workerName := target, ""
		if _, pErr := dl.GetAgentPreset(target); pErr != nil {
			presetID, workerName = "", target
		}
		dlg, dErr := dl.DelegateSubtask(ctx, activeID, presetID, workerName, taskText)
		if dErr != nil {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "委派失败："+dErr.Error(), replyInThread)
			return true
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, s.formatDelegationAck(ctx, dlg), replyInThread)
		return true
	}

	return false
}

func isPrivilegedSlashCommand(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	if trimmed == "菜单" || trimmed == "专家" || trimmed == "任务" {
		return true
	}
	if !strings.HasPrefix(trimmed, "/") {
		return false
	}
	cmd := strings.ToLower(strings.Fields(trimmed)[0])
	switch cmd {
	case "/workspace",
		"/tasks",
		"/new", "/switch", "/stop", "/clear",
		"/sessions", "/menu", "/help",
		"/cron", "/super", "/engine", "/history",
		"/status", "/diff", "/bind", "/fork",
		"/agents", "/delegate",
		"/interrupt", "/btw", "/send":
		return true
	}
	return false
}

func parseNewCommand(rest string) (workerName, title string) {
	fields := strings.Fields(rest)
	var titleParts []string
	for i := 0; i < len(fields); i++ {
		if (fields[i] == "--worker" || fields[i] == "-w") && i+1 < len(fields) {
			workerName = fields[i+1]
			i++
			continue
		}
		titleParts = append(titleParts, fields[i])
	}
	title = strings.Join(titleParts, " ")
	if title == "" {
		title = "Feishu Session"
	}
	return workerName, title
}

func (s *Surface) handleCronCommand(ctx context.Context, replyTo, rest string, hasInteractive bool, im InteractiveMessenger) {
	sc := s.getScheduler()
	if sc == nil {
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, "定时任务服务未就绪。", false)
		return
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 || fields[0] == "ls" || fields[0] == "list" {
		ov, err := sc.Overview(ctx)
		if err != nil {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "查询定时任务失败: "+err.Error(), false)
			return
		}
		if hasInteractive {
			_, _ = im.ReplyCard(ctx, "bot", replyTo, buildSchedulesCard(ov), false)
			return
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Axon 定时任务（共 %d 个，启用 %d）：\n", ov.TotalCount, ov.EnabledCount)
		for _, t := range ov.Tasks {
			state := "暂停"
			if t.Enabled {
				state = "启用"
			}
			fmt.Fprintf(&b, "- %s [%s/%s] %s (%s)\n", t.ID, state, t.Worker, t.Name, t.ScheduleDesc)
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, b.String(), false)
		return
	}

	sub := strings.ToLower(fields[0])
	switch sub {
	case "run":
		if len(fields) < 2 {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "用法：`/cron run <任务ID>`（发 `/cron` 查看 ID）", false)
			return
		}
		run, err := sc.RunNow(ctx, fields[1], "feishu")
		if err != nil {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "触发失败: "+err.Error(), false)
			return
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, fmt.Sprintf("已触发定时任务 `%s`（run=%s），完成后会推送结果。", run.TaskName, run.ID), false)
	case "pause", "disable", "stop":
		if len(fields) < 2 {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "用法：`/cron pause <任务ID>`", false)
			return
		}
		task, err := sc.ToggleTask(ctx, fields[1], false)
		if err != nil {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "暂停失败: "+err.Error(), false)
			return
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, fmt.Sprintf("已暂停定时任务：%s (`%s`)", task.Name, task.ID), false)
	case "resume", "enable", "start":
		if len(fields) < 2 {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "用法：`/cron resume <任务ID>`", false)
			return
		}
		task, err := sc.ToggleTask(ctx, fields[1], true)
		if err != nil {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "启用失败: "+err.Error(), false)
			return
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, fmt.Sprintf("已启用定时任务：%s (`%s`)", task.Name, task.ID), false)
	default:
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, "支持的命令：\n- `/cron` 查看定时任务卡片\n- `/cron run <id>` 立即执行一次\n- `/cron pause <id>` 暂停任务\n- `/cron resume <id>` 启用任务", false)
	}
}

func (s *Surface) handleWorkspaceCommand(ctx context.Context, ev lark.MessageEvent, replyTo string, inThread bool, rest string, hasInteractive bool, im InteractiveMessenger) {
	// Codex #8 & #9: fail-closed owner check on all workspace management commands (especially bind/unbind).
	if !s.isOwnerActor(ev.SenderID) {
		return
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		if hasInteractive {
			workspaces := s.listWorkspacesSafe(ctx)
			projects, _ := s.ctrl.ListProjects(ctx)
			_, _ = im.ReplyCard(ctx, "bot", replyTo, buildWorkspacesCard(workspaces, projects), inThread)
			return
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, "用法：`/workspace` 管理并发话题群，或在话题群内发送 `/workspace bind [项目名]` 绑定当前群。", inThread)
		return
	}

	sub := strings.ToLower(fields[0])
	switch sub {
	case "bind":
		if ev.ChatType == "p2p" || ev.ChatID == "" {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "请在飞书**话题群**内发送 `/workspace bind [可选项目名]` 来绑定当前群。", false)
			return
		}
		projID := ""
		projName := ""
		if len(fields) > 1 {
			want := strings.ToLower(strings.TrimSpace(strings.Join(fields[1:], " ")))
			projects, _ := s.ctrl.ListProjects(ctx)
			for _, p := range projects {
				if strings.ToLower(p.ID) == want || strings.ToLower(p.Name) == want || strings.Contains(strings.ToLower(p.Name), want) {
					projID = p.ID
					projName = p.Name
					break
				}
			}
		}
		chatName := "Axon · 并发工作台"
		chatMode := "topic"
		if wm, ok := s.workspaceClient(); ok {
			if info, err := wm.GetChatInfo(ctx, ev.ChatID); err == nil {
				if info.Name != "" {
					chatName = info.Name
				}
				if info.ChatMode != "" {
					chatMode = info.ChatMode
				}
			}
		}
		ws := core.FeishuWorkspace{
			ChatID:      ev.ChatID,
			Name:        chatName,
			ProjectID:   projID,
			ChatMode:    chatMode,
			OwnerOpenID: ev.SenderID,
			CreatedAt:   time.Now().UTC(),
		}
		if st := s.getBindingStore(); st != nil {
			_, _ = st.UpsertFeishuWorkspace(ctx, ws)
		}
		s.mu.Lock()
		s.chatModes[ev.ChatID] = "topic"
		s.registeredWorkspaces[ev.ChatID] = ws
		s.mu.Unlock()
		scopeDesc := "总工作台（默认承接所有并发话题、定时任务与 P0/P1 告警）"
		if projName != "" {
			scopeDesc = fmt.Sprintf("项目「%s」专属工作台（新话题自动继承该项目代码目录与背景）", projName)
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, "✅ 已将当前群绑定为 **Axon 并发话题工作台**："+scopeDesc+"。\n现在发新话题 = 开新会话，话题内直接回复 = 续聊。", inThread)

	case "unbind":
		if ev.ChatID != "" {
			if st := s.getBindingStore(); st != nil {
				_ = st.DeleteFeishuWorkspace(ctx, ev.ChatID)
			}
			s.mu.Lock()
			delete(s.registeredWorkspaces, ev.ChatID)
			delete(s.chatModes, ev.ChatID)
			s.mu.Unlock()
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "已解除当前群的 Axon 工作台绑定。", inThread)
		}

	default:
		if hasInteractive {
			workspaces := s.listWorkspacesSafe(ctx)
			projects, _ := s.ctrl.ListProjects(ctx)
			_, _ = im.ReplyCard(ctx, "bot", replyTo, buildWorkspacesCard(workspaces, projects), inThread)
			return
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, "用法：`/workspace` 查看或一键创建话题群，`/workspace bind [项目名]` 绑定当前话题群，`/workspace unbind` 解绑。", inThread)
	}
}

func parseSuperSlashCommand(text string) (task string, matched bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || !strings.HasPrefix(trimmed, "/") {
		return "", false
	}
	lower := strings.ToLower(trimmed)
	for _, prefix := range []string{"/super"} {
		if lower == prefix {
			return "", true
		}
		if strings.HasPrefix(lower, prefix+" ") || strings.HasPrefix(lower, prefix+"\n") || strings.HasPrefix(lower, prefix+"\t") {
			return strings.TrimSpace(trimmed[len(prefix):]), true
		}
	}
	return "", false
}

// handleSuperSlashCommand handles `/super`, `/boss`, and `/core` in P2P DM and Topic Workspace groups.
// Owner-only. With a task body, dispatches directly to SuperBrain with a live streaming card;
// without a task body, displays a SuperBrain status & World Board summary card.
func (s *Surface) handleSuperSlashCommand(
	ctx context.Context,
	ev lark.MessageEvent,
	text, replyTo string,
	isPublicGroup, replyInThread, hasInteractive bool,
	im InteractiveMessenger,
) bool {
	task, matched := parseSuperSlashCommand(text)
	if !matched {
		return false
	}
	if !s.isOwnerActor(ev.SenderID) {
		return true
	}

	type superSessionGetter interface {
		GetOrCreateSuperSession(ctx context.Context) (core.Session, error)
	}
	type superOverviewGetter interface {
		GetSuperOverview(ctx context.Context) (core.SuperOverview, error)
	}
	type worldOverviewGetter interface {
		GetWorldOverview(ctx context.Context, zone string) (core.WorldOverview, error)
	}

	// Empty task -> render SuperBrain status / World Board overview card.
	if task == "" {
		var (
			superOv   *core.SuperOverview
			worldOv   *core.WorldOverview
			superSess *core.Session
		)
		if so, ok := s.ctrl.(superOverviewGetter); ok {
			if ov, err := so.GetSuperOverview(ctx); err == nil {
				superOv = &ov
				sessCopy := ov.Session
				superSess = &sessCopy
			}
		}
		if superSess == nil {
			if sg, ok := s.ctrl.(superSessionGetter); ok {
				if sess, err := sg.GetOrCreateSuperSession(ctx); err == nil {
					superSess = &sess
				}
			}
		}
		if wo, ok := s.ctrl.(worldOverviewGetter); ok {
			zone := core.WorldZoneCorp
			if superSess != nil && strings.TrimSpace(superSess.Zone) != "" {
				zone = core.NormalizeWorldZone(superSess.Zone)
			}
			if ov, err := wo.GetWorldOverview(ctx, zone); err == nil {
				worldOv = &ov
			}
		}

		// Never expose private SuperBrain / World Board overview inside a shared coworker group.
		if isPublicGroup {
			ownerID := strings.TrimSpace(s.ownerOpenID)
			if ownerID == "" {
				ownerID = strings.TrimSpace(ev.SenderID)
			}
			if ownerID != "" {
				if hasInteractive {
					_, _ = im.SendCard(ctx, "bot", "open_id", ownerID, buildSuperStatusCard(superOv, worldOv, superSess))
				} else {
					_, _ = s.client.SendText(ctx, "bot", "open_id", ownerID, formatSuperStatusText(superOv, worldOv, superSess))
				}
			}
			return true
		}
		if hasInteractive {
			_, _ = im.ReplyCard(ctx, "bot", replyTo, buildSuperStatusCard(superOv, worldOv, superSess), replyInThread)
		} else {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, formatSuperStatusText(superOv, worldOv, superSess), replyInThread)
		}
		return true
	}

	// Non-empty task -> dispatch directly to SuperBrain!
	sg, ok := s.ctrl.(superSessionGetter)
	if !ok {
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, "当前服务暂不支持中枢主脑（SuperBrain）。", replyInThread)
		return true
	}
	superSess, err := sg.GetOrCreateSuperSession(ctx)
	if err != nil {
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, "获取中枢主脑会话失败: "+err.Error(), replyInThread)
		return true
	}

	reqID := s.nextRequestID()
	promptCtx := core.WithPromptPublicGroup(core.WithPromptRequestID(ctx, reqID), false)

	// Codex P0-2: Even if `/super <task>` reached handleSlashCommand from a shared group,
	// never echo private SuperBrain replies into the shared group — send to owner's private Workspace/DM.
	if isPublicGroup {
		if hasInteractive {
			recType, recID := s.pickNotificationTarget(ctx, "", "")
			if recID != "" {
				turn := &liveTurnState{
					SessionID:       superSess.ID,
					SessionTitle:    superSess.Title,
					WorkerName:      superSess.ActiveWorker.AdapterName,
					ModelName:       superSess.ActiveWorker.Model,
					PublicMode:      false,
					PublicTraceMode: s.PublicGroupTraceMode(),
					PublicBaseURL:   s.PublicBaseURL(),
					HasRepo:         sessionHasRepo(superSess),
					StartedAt:       time.Now(),
					Status:          "running",
					PhaseText:       "正在调度中枢主脑...",
				}
				if recType == "chat_id" {
					turn.ChatID = recID
				}
				if cardMsgID, cErr := im.SendCard(ctx, "bot", recType, recID, buildLiveTurnCard(turn)); cErr == nil && cardMsgID != "" {
					turn.CardMsgID = cardMsgID
					s.mu.Lock()
					s.activeTurns[superSess.ID] = turn
					s.mu.Unlock()
				}
			}
		}
		if err := s.ctrl.SendPrompt(promptCtx, superSess.ID, "feishu", task); err != nil {
			s.mu.Lock()
			turn := s.activeTurns[superSess.ID]
			if turn != nil {
				turn.Status = "error"
				turn.FinishedAt = time.Now()
				turn.NoticeText = "发送失败：" + err.Error()
				delete(s.activeTurns, superSess.ID)
			}
			s.mu.Unlock()
			if hasInteractive && turn != nil && turn.CardMsgID != "" {
				_ = im.PatchCard(ctx, turn.CardMsgID, buildLiveTurnCard(turn))
			}
		}
		return true
	}

	// Bind only this message & reply card (never overwrite default DM session binding).
	s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, ev.MessageID, superSess.ID, "", false)
	s.mu.Lock()
	s.sessionReply[superSess.ID] = feishuSessionReplyCtx{
		ChatID:     ev.ChatID,
		ReplyTo:    replyTo,
		ThreadID:   ev.ThreadID,
		InTopic:    replyInThread,
		PublicMode: false,
		IsDM:       ev.ChatType == "p2p",
	}
	s.mu.Unlock()

	if s.ctrl.GetSessionRuntime(ctx, superSess.ID).Running {
		queued, qErr := s.ctrl.SendPromptWithMode(promptCtx, superSess.ID, "feishu", task, "queue")
		if qErr != nil {
			if errors.Is(qErr, core.ErrDeferredForUpgrade) {
				_, _ = s.client.ReplyText(ctx, "bot", replyTo, "🔄 Axon 正在升级排空，你的中枢主脑指令已暂存，升级完成后将自动执行。", replyInThread)
				return true
			}
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "发送给中枢主脑失败: "+qErr.Error(), replyInThread)
			return true
		}
		if queued {
			rt := s.ctrl.GetSessionRuntime(ctx, superSess.ID)
			queueID := ""
			if len(rt.Queue) > 0 {
				queueID = rt.Queue[len(rt.Queue)-1].ID
			}
			if hasInteractive {
				cardMsgID, cErr := im.ReplyCard(ctx, "bot", replyTo, buildQueuedPromptCard(superSess.ID, queueID, task, len(rt.Queue)), replyInThread)
				if cErr == nil && cardMsgID != "" {
					s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, cardMsgID, superSess.ID, "", false)
					s.mu.Lock()
					s.pendingQueued[superSess.ID] = append(s.pendingQueued[superSess.ID], pendingQueuedCard{
						RequestID:  reqID,
						QueueID:    queueID,
						CardMsgID:  cardMsgID,
						PromptText: task,
						ChatID:     ev.ChatID,
						ReplyTo:    replyTo,
						ThreadID:   ev.ThreadID,
						InTopic:    replyInThread,
						PublicMode: false,
						IsDM:       ev.ChatType == "p2p",
					})
					s.mu.Unlock()
					return true
				}
			}
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "⏳ 中枢主脑当前正在处理其他任务，你的指令已加入队列并将在本轮完成后自动执行。", replyInThread)
			return true
		}
	}

	if hasInteractive {
		turn := &liveTurnState{
			SessionID:       superSess.ID,
			SessionTitle:    superSess.Title,
			WorkerName:      superSess.ActiveWorker.AdapterName,
			ModelName:       superSess.ActiveWorker.Model,
			PublicMode:      false,
			PublicTraceMode: s.PublicGroupTraceMode(),
			PublicBaseURL:   s.PublicBaseURL(),
			ChatID:          ev.ChatID,
			ReplyToMsgID:    replyTo,
			InTopic:         replyInThread,
			IsDM:            ev.ChatType == "p2p",
			HasRepo:         sessionHasRepo(superSess),
			StartedAt:       time.Now(),
			Status:          "running",
			PhaseText:       "正在调度中枢主脑...",
		}
		if cardMsgID, cErr := im.ReplyCard(ctx, "bot", replyTo, buildLiveTurnCard(turn), replyInThread); cErr == nil && cardMsgID != "" {
			turn.CardMsgID = cardMsgID
			s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, cardMsgID, superSess.ID, "", false)
			s.mu.Lock()
			s.activeTurns[superSess.ID] = turn
			s.mu.Unlock()
		}
	}

	if sendErr := s.ctrl.SendPrompt(promptCtx, superSess.ID, "feishu", task); sendErr != nil {
		s.mu.Lock()
		turn := s.activeTurns[superSess.ID]
		if turn != nil {
			if errors.Is(sendErr, core.ErrDeferredForUpgrade) {
				delete(s.activeTurns, superSess.ID)
			} else {
				turn.Status = "error"
				turn.FinishedAt = time.Now()
				turn.NoticeText = "发送失败：" + sendErr.Error()
				delete(s.activeTurns, superSess.ID)
			}
		}
		s.mu.Unlock()
		if errors.Is(sendErr, core.ErrDeferredForUpgrade) {
			if hasInteractive && turn != nil && turn.CardMsgID != "" {
				deferCard := cardRoot("blue", "🔄 系统正在升级排空，消息已自动暂存", truncateStr(task, 44), "等待重启续发", "blue", []any{
					map[string]any{"tag": "markdown", "content": "Axon 正在完成零中断升级切换，你的中枢主脑指令已持久化，新版本启动后将自动继续处理。"},
				})
				_ = im.PatchCard(ctx, turn.CardMsgID, deferCard)
				return true
			}
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "🔄 Axon 正在升级排空，你的中枢主脑指令已暂存，升级完成后将自动执行。", replyInThread)
			return true
		}
		if hasInteractive && turn != nil && turn.CardMsgID != "" {
			_ = im.PatchCard(ctx, turn.CardMsgID, buildLiveTurnCard(turn))
			return true
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, "发送给中枢主脑失败: "+sendErr.Error(), replyInThread)
	}
	return true
}

func buildSuperStatusCard(superOv *core.SuperOverview, worldOv *core.WorldOverview, superSess *core.Session) map[string]any {
	sub := "Axon Core · Personal Agent OS 实时活态势板"
	badge := "在线"
	if superSess != nil {
		model := strings.TrimSpace(superSess.ActiveWorker.Model)
		if model != "" {
			sub = fmt.Sprintf("引擎 `%s` · `%s`", superSess.ActiveWorker.AdapterName, model)
		} else if superSess.ActiveWorker.AdapterName != "" {
			sub = fmt.Sprintf("引擎 `%s`", superSess.ActiveWorker.AdapterName)
		}
		if superOv != nil && superOv.ContextPercent > 0 {
			sub += fmt.Sprintf(" · 上下文 %.0f%%", superOv.ContextPercent)
		}
	}

	var b strings.Builder
	if worldOv != nil {
		fmt.Fprintf(&b, "**活态势板（%s）**：活跃 **%d** · 待拍板 **%d** · 进行中 **%d** · 24h 闭环 **%d**\n",
			worldOv.Zone, worldOv.Counts.Active, worldOv.Counts.WaitingUser, worldOv.Counts.Investigating+worldOv.Counts.Open, worldOv.Counts.Resolved24h)
		if len(worldOv.PendingDecisions) > 0 {
			b.WriteString("\n**待你拍板：**\n")
			for i, d := range worldOv.PendingDecisions {
				if i >= 5 {
					fmt.Fprintf(&b, "- ...等共 %d 项待决\n", len(worldOv.PendingDecisions))
					break
				}
				title := strings.TrimSpace(d.Title)
				if title == "" {
					title = truncateStr(d.Summary, 40)
				}
				fmt.Fprintf(&b, "- ⚡ **%s**\n", title)
			}
		}
		if len(worldOv.Cases) > 0 {
			b.WriteString("\n**活跃事项（Cases）：**\n")
			for i, c := range worldOv.Cases {
				if i >= 6 {
					fmt.Fprintf(&b, "- ...等共 %d 条活跃事项\n", len(worldOv.Cases))
					break
				}
				fmt.Fprintf(&b, "- `[%s|%s]` **%s**", c.Priority, c.Kind, truncateStr(c.Title, 44))
				if c.NextAction != "" {
					fmt.Fprintf(&b, " — %s", truncateStr(c.NextAction, 48))
				}
				b.WriteString("\n")
			}
		}
	} else if superOv != nil {
		fmt.Fprintf(&b, "**中枢主脑状态**：待决卡 **%d** · 活跃专家委派 **%d**\n",
			len(superOv.PendingDecisions), len(superOv.ActiveDelegations))
		for i, d := range superOv.PendingDecisions {
			if i >= 5 {
				break
			}
			fmt.Fprintf(&b, "- ⚡ **%s**\n", truncateStr(d.Title, 44))
		}
	} else {
		b.WriteString("中枢主脑已就绪，当前暂无活跃待决事项。\n")
	}

	b.WriteString("\n<font color='grey'>💡 发送 `/super <任务内容>` 即可直接调度中枢主脑处理（也可使用 `/boss` 或 `/core`）。</font>")
	return cardRoot("indigo", "🧠 中枢主脑 · 活态势板", sub, badge, "indigo", []any{
		map[string]any{"tag": "markdown", "content": b.String()},
	})
}

func formatSuperStatusText(superOv *core.SuperOverview, worldOv *core.WorldOverview, superSess *core.Session) string {
	var b strings.Builder
	b.WriteString("🧠 中枢主脑 · 活态势板\n")
	if superSess != nil {
		fmt.Fprintf(&b, "会话: %s [%s]\n", superSess.ID, superSess.ActiveWorker.AdapterName)
	}
	if worldOv != nil {
		fmt.Fprintf(&b, "区域: %s | 活跃: %d | 待拍板: %d | 24h闭环: %d\n",
			worldOv.Zone, worldOv.Counts.Active, worldOv.Counts.WaitingUser, worldOv.Counts.Resolved24h)
		for i, c := range worldOv.Cases {
			if i >= 6 {
				break
			}
			fmt.Fprintf(&b, "- [%s|%s] %s\n", c.Priority, c.Kind, c.Title)
		}
	} else if superOv != nil {
		fmt.Fprintf(&b, "待决卡: %d | 活跃委派: %d\n", len(superOv.PendingDecisions), len(superOv.ActiveDelegations))
	}
	b.WriteString("发送 `/super <任务>` 可直接调度中枢主脑。")
	return b.String()
}
