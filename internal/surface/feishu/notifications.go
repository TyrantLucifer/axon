package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

// NotificationPolicy controls task-completion @mention reminders and centralized DM receipts.
type NotificationPolicy struct {
	MentionOnComplete   bool
	DMReceiptOnComplete bool
	MinDurationSec      int
	PublicGroupMention  bool
}

// DefaultNotificationPolicy returns the pragmatic default notification policy:
// - Mention owner in-thread when a non-trivial task finishes or fails (enables native Feishu jump-to-thread)
// - Push a compact receipt card to owner's Bot DM for tasks started outside DM (topic groups, normal groups, Web/CLI)
// - Avoid pinging on quick <15s chatter with zero tool calls
// - Never spam shared/public coworker groups with extra @mentions by default
func DefaultNotificationPolicy() NotificationPolicy {
	return NotificationPolicy{
		MentionOnComplete:   true,
		DMReceiptOnComplete: true,
		MinDurationSec:      15,
		PublicGroupMention:  false,
	}
}

type completedTaskRecord struct {
	SessionID    string
	SessionTitle string
	SourceKind   string // "topic" | "group" | "dm" | "web" | "cli" | "external"
	SourceLabel  string
	ChatID       string
	ReplyToMsgID string
	WorkerName   string
	ModelName    string
	Status       string // "completed" | "error" | "interrupted"
	Summary      string
	Elapsed      time.Duration
	Usage        core.TokenUsage
	FinishedAt   time.Time
	Acked        bool
}

type externalTurnState struct {
	SessionID     string
	SessionTitle  string
	SourceSurface string
	WorkerName    string
	ModelName     string
	StartedAt     time.Time
	StepCount     int
	LastPhase     string
	AnswerBuf     strings.Builder
}

type runningTaskView struct {
	SessionID   string
	Title       string
	SourceLabel string
	ChatID      string
	WorkerName  string
	ModelName   string
	PhaseText   string
	Elapsed     time.Duration
}

type chatNameResolver interface {
	ResolveChatName(ctx context.Context, chatID string) string
}

const maxRecentFinishedTasks = 20

// SetBrand sets the Feishu/Lark brand used when constructing AppLink URLs ("feishu" or "lark").
func (s *Surface) SetBrand(brand string) {
	b := strings.ToLower(strings.TrimSpace(brand))
	if b != "lark" {
		b = "feishu"
	}
	s.mu.Lock()
	s.brand = b
	s.mu.Unlock()
}

// Brand returns the active brand ("feishu" or "lark").
func (s *Surface) Brand() string {
	s.mu.RLock()
	b := s.brand
	s.mu.RUnlock()
	if b == "lark" {
		return "lark"
	}
	return "feishu"
}

// SetNotificationPolicy configures task-completion @mention and centralized DM receipt behavior.
func (s *Surface) SetNotificationPolicy(p NotificationPolicy) {
	if p.MinDurationSec < 0 {
		p.MinDurationSec = 0
	}
	s.mu.Lock()
	s.notifyPolicy = p
	s.mu.Unlock()
}

// NotificationPolicy returns the active task-completion notification policy.
func (s *Surface) NotificationPolicy() NotificationPolicy {
	s.mu.RLock()
	p := s.notifyPolicy
	s.mu.RUnlock()
	return p
}

func shouldNotifyCompletion(p NotificationPolicy, status string, elapsed time.Duration, stepCount int) bool {
	if status == "error" {
		return true
	}
	if p.MinDurationSec <= 0 {
		return true
	}
	if stepCount > 0 {
		return true
	}
	return elapsed >= time.Duration(p.MinDurationSec)*time.Second
}

func feishuChatAppLink(brand, chatID string) string {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return ""
	}
	host := "applink.feishu.cn"
	if strings.EqualFold(strings.TrimSpace(brand), "lark") {
		host = "applink.larksuite.com"
	}
	return "https://" + host + "/client/chat/open?openChatId=" + url.QueryEscape(chatID)
}

func webSessionURL(publicBaseURL, sessionID string) string {
	base := strings.TrimRight(strings.TrimSpace(publicBaseURL), "/")
	sid := strings.TrimSpace(sessionID)
	if base == "" || sid == "" {
		return ""
	}
	return base + "/?session=" + url.QueryEscape(sid)
}

func cardURLButton(label, btnType, targetURL string) map[string]any {
	return map[string]any{
		"tag":  "button",
		"text": map[string]any{"tag": "plain_text", "content": label},
		"type": btnType,
		"size": "small",
		"behaviors": []any{
			map[string]any{
				"type":        "open_url",
				"default_url": targetURL,
			},
		},
	}
}

func summarizeForNotification(text, noticeText, status string, maxRunes int) string {
	raw := strings.TrimSpace(text)
	if status == "error" && strings.TrimSpace(noticeText) != "" {
		raw = strings.TrimSpace(noticeText)
	} else if raw == "" {
		raw = strings.TrimSpace(noticeText)
	}
	if raw == "" {
		switch status {
		case "error":
			return "执行出现异常，请进入话题查看详情。"
		case "interrupted":
			return "任务已停止。"
		default:
			return "任务已完成，请点击查看详细结果。"
		}
	}
	// Strip fenced code markers and collapse excess blank lines for crisp single/multi-line notification preview.
	lines := strings.Split(raw, "\n")
	cleaned := make([]string, 0, len(lines))
	inFence := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence || trimmed == "" {
			continue
		}
		// Strip leading Markdown heading hashes / bullet symbols for compact one-line display.
		trimmed = strings.TrimLeft(trimmed, "#> ")
		if trimmed == "" {
			continue
		}
		cleaned = append(cleaned, trimmed)
		if len(cleaned) >= 4 {
			break
		}
	}
	if len(cleaned) == 0 {
		return truncateStr(strings.ReplaceAll(raw, "\n", " "), maxRunes)
	}
	return truncateStr(strings.Join(cleaned, " "), maxRunes)
}

func (s *Surface) resolveSourceLabel(ctx context.Context, chatID string, autoTgt *autoReplyTarget, isDM, isPublic bool, sourceSurface string) (kind, label string) {
	if isDM {
		return "dm", "机器人私聊"
	}
	if chatID == "" {
		switch strings.ToLower(strings.TrimSpace(sourceSurface)) {
		case "web", "http", "httpapi":
			return "web", "Web 控制台"
		case "cli", "tui":
			return "cli", "终端 CLI"
		default:
			if sourceSurface != "" {
				return "external", sourceSurface
			}
			return "external", "Web / CLI"
		}
	}
	if ws, ok := s.detectWorkspace(ctx, chatID, "group"); ok {
		name := strings.TrimSpace(ws.Name)
		if name == "" {
			name = "工作台话题群"
		}
		return "topic", "工作台 · " + name
	}
	if autoTgt != nil && strings.TrimSpace(autoTgt.SourceChatName) != "" {
		return "group", "群聊 · " + strings.TrimSpace(autoTgt.SourceChatName)
	}
	if resolver, ok := s.client.(chatNameResolver); ok {
		if name := strings.TrimSpace(resolver.ResolveChatName(ctx, chatID)); name != "" {
			if isPublic {
				return "group", "群聊 · " + name
			}
			return "topic", "话题群 · " + name
		}
	}
	if isPublic {
		return "group", "飞书群聊"
	}
	return "topic", "飞书话题群"
}

func (s *Surface) recordCompletedTask(rec completedTaskRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Replace existing entry for the same session so the board stays clean and deduplicated.
	filtered := make([]completedTaskRecord, 0, len(s.recentFinished)+1)
	filtered = append(filtered, rec)
	for _, existing := range s.recentFinished {
		if existing.SessionID == rec.SessionID && existing.SessionID != "" {
			continue
		}
		filtered = append(filtered, existing)
		if len(filtered) >= maxRecentFinishedTasks {
			break
		}
	}
	s.recentFinished = filtered
}

func (s *Surface) ackAllCompletedTasks() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for i := range s.recentFinished {
		if !s.recentFinished[i].Acked {
			s.recentFinished[i].Acked = true
			count++
		}
	}
	return count
}

func (s *Surface) onInteractiveTurnFinished(ctx context.Context, turn *liveTurnState, im InteractiveMessenger, hasInteractive bool) {
	if turn == nil {
		return
	}
	s.mu.Lock()
	if turn.Notified {
		s.mu.Unlock()
		return
	}
	turn.Notified = true
	sid := turn.SessionID
	title := strings.TrimSpace(turn.SessionTitle)
	if title == "" {
		title = sid
	}
	worker := turn.WorkerName
	model := turn.ModelName
	status := turn.Status
	chatID := strings.TrimSpace(turn.ChatID)
	replyTo := strings.TrimSpace(turn.ReplyToMsgID)
	inTopic := turn.InTopic
	isPublic := turn.PublicMode
	isDM := turn.IsDM
	autoTgt := turn.AutoTarget
	stepCount := len(turn.Steps)
	answer := strings.TrimSpace(turn.AnswerBuf.String())
	notice := strings.TrimSpace(turn.NoticeText)
	usage := turn.TurnUsage
	startedAt := turn.StartedAt
	finishedAt := turn.FinishedAt
	if finishedAt.IsZero() {
		finishedAt = time.Now()
	}
	elapsed := finishedAt.Sub(startedAt)
	if elapsed < 0 {
		elapsed = 0
	}
	// If this turn was mirrored from a regular group /axon into the workspace, prefer the workspace chat for jump-back
	// unless workspace chat is absent.
	if chatID == "" && autoTgt != nil && autoTgt.WorkspaceChatID != "" {
		chatID = autoTgt.WorkspaceChatID
	}
	if !isDM && chatID == "" && !inTopic && !isPublic && autoTgt == nil {
		isDM = true
	}
	s.mu.Unlock()

	kind, sourceLabel := s.resolveSourceLabel(ctx, chatID, autoTgt, isDM, isPublic, "feishu")
	rec := completedTaskRecord{
		SessionID:    sid,
		SessionTitle: title,
		SourceKind:   kind,
		SourceLabel:  sourceLabel,
		ChatID:       chatID,
		ReplyToMsgID: replyTo,
		WorkerName:   worker,
		ModelName:    model,
		Status:       status,
		Summary:      summarizeForNotification(answer, notice, status, 220),
		Elapsed:      elapsed,
		Usage:        usage,
		FinishedAt:   finishedAt,
		Acked:        isDM, // Tasks directly inside DM are already visible in DM.
	}
	s.recordCompletedTask(rec)
	s.dispatchCompletionNotifications(ctx, rec, isDM, isPublic, inTopic, stepCount, im, hasInteractive)
}

func (s *Surface) dispatchCompletionNotifications(
	ctx context.Context,
	rec completedTaskRecord,
	isDMOrigin, isPublic, inTopic bool,
	stepCount int,
	im InteractiveMessenger,
	hasInteractive bool,
) {
	policy := s.NotificationPolicy()
	if !shouldNotifyCompletion(policy, rec.Status, rec.Elapsed, stepCount) {
		return
	}
	ownerID := strings.TrimSpace(s.ownerOpenID)
	brand := s.Brand()
	publicURL := s.PublicBaseURL()

	// Channel 1: In-thread lightweight @owner ping (or DM unread ping) so Feishu triggers native push + jump-to-thread.
	wantInThread := policy.MentionOnComplete && rec.ReplyToMsgID != "" && (!isPublic || policy.PublicGroupMention)
	// Channel 2: Centralized Bot DM receipt card for all tasks originating outside DM (topic groups, normal groups, Web/CLI).
	wantDMReceipt := policy.DMReceiptOnComplete && !isDMOrigin && ownerID != ""

	if !wantInThread && !wantDMReceipt {
		return
	}

	s.inFlightOps.Add(1)
	go func() {
		defer s.inFlightOps.Add(-1)

		if wantInThread {
			icon, verb := "✅", "已完成"
			switch rec.Status {
			case "error":
				icon, verb = "❌", "执行异常"
			case "interrupted":
				icon, verb = "⏹", "已停止"
			}
			meta := formatHumanDuration(rec.Elapsed)
			if eng := engineLabel(rec.WorkerName); eng != "" && eng != "Agent" {
				meta += " · " + eng
			}
			oneLine := truncateStr(rec.Summary, 90)
			var text string
			if !isDMOrigin && ownerID != "" {
				text = fmt.Sprintf("%s <at user_id=\"%s\"></at> 任务%s（%s）— %s", icon, ownerID, verb, meta, oneLine)
			} else {
				text = fmt.Sprintf("%s 任务%s（%s）— %s", icon, verb, meta, oneLine)
			}
			if _, err := s.client.ReplyText(ctx, "bot", rec.ReplyToMsgID, text, inTopic || !isDMOrigin); err != nil {
				log.Printf("warning: feishu completion @mention reply failed (session=%s replyTo=%s): %v", rec.SessionID, rec.ReplyToMsgID, err)
			}
		}

		if wantDMReceipt {
			if hasInteractive && im != nil {
				card := buildCompletionReceiptCard(rec, brand, publicURL)
				if _, err := im.SendCard(ctx, "bot", "open_id", ownerID, card); err != nil {
					log.Printf("warning: feishu DM completion receipt card failed (session=%s): %v", rec.SessionID, err)
				}
			} else {
				icon, verb := "✅", "已完成"
				if rec.Status == "error" {
					icon, verb = "❌", "执行异常"
				} else if rec.Status == "interrupted" {
					icon, verb = "⏹", "已停止"
				}
				msg := fmt.Sprintf("%s [Axon 任务%s] %s（%s · %s）\n%s",
					icon, verb, rec.SessionTitle, rec.SourceLabel, formatHumanDuration(rec.Elapsed), truncateStr(rec.Summary, 240))
				if link := feishuChatAppLink(brand, rec.ChatID); link != "" {
					msg += "\n直达来源群：" + link
				}
				if _, err := s.client.SendText(ctx, "bot", "open_id", ownerID, msg); err != nil {
					log.Printf("warning: feishu DM completion text failed (session=%s): %v", rec.SessionID, err)
				}
			}
		}
	}()
}

// isInternalBackgroundSurface filters out automated/child surfaces that already have dedicated
// notification channels (BatchProgressCard, NotifyScheduleRun, NotifyDreamRun, Watchdog).
func isInternalBackgroundSurface(surf string) bool {
	switch strings.ToLower(strings.TrimSpace(surf)) {
	case "delegation", "scheduler", "dream", "watchdog", "super-fanin", "feishu-self-cmd", "feishu-auto-alert":
		return true
	default:
		return false
	}
}

// handleExternalTurnEvent tracks user-initiated turns on non-Feishu surfaces (e.g. Web UI / CLI)
// so their completion or failure is automatically reported to the owner's centralized Bot DM & Task Board.
func (s *Surface) handleExternalTurnEvent(ctx context.Context, ev core.CanonicalEvent, im InteractiveMessenger, hasInteractive bool) {
	if strings.TrimSpace(ev.SessionID) == "" || isInternalBackgroundSurface(ev.SourceSurface) {
		return
	}

	var m map[string]any
	_ = json.Unmarshal(ev.Payload, &m)

	switch ev.Type {
	case core.EventUserMessage:
		// Only track direct top-level user sessions (skip child delegation sessions).
		var sess core.Session
		if s.ctrl != nil {
			loaded, err := s.ctrl.GetSession(ctx, ev.SessionID)
			if err != nil {
				return
			}
			if strings.TrimSpace(loaded.ParentSessionID) != "" {
				return
			}
			sess = loaded
		}
		s.mu.Lock()
		if s.externalTurns == nil {
			s.externalTurns = make(map[string]*externalTurnState)
		}
		s.externalTurns[ev.SessionID] = &externalTurnState{
			SessionID:     ev.SessionID,
			SessionTitle:  sess.Title,
			SourceSurface: ev.SourceSurface,
			WorkerName:    sess.ActiveWorker.AdapterName,
			ModelName:     sess.ActiveWorker.Model,
			StartedAt:     time.Now(),
			LastPhase:     "正在处理中...",
		}
		s.mu.Unlock()

	case core.EventWorkerDelta:
		d, _ := m["delta"].(string)
		if d == "" {
			return
		}
		s.mu.Lock()
		et := s.externalTurns[ev.SessionID]
		if et != nil {
			if ev.Worker != "" {
				et.WorkerName = ev.Worker
			}
			if et.AnswerBuf.Len() < 4096 {
				et.AnswerBuf.WriteString(d)
			}
			et.LastPhase = "正在生成回复..."
		}
		s.mu.Unlock()

	case core.EventWorkerToolCall:
		s.mu.Lock()
		et := s.externalTurns[ev.SessionID]
		if et != nil {
			et.StepCount++
			if ev.Worker != "" {
				et.WorkerName = ev.Worker
			}
			if title, _ := m["title"].(string); title != "" {
				et.LastPhase = "执行：" + title
			} else if tool, _ := m["tool"].(string); tool != "" {
				et.LastPhase = "执行：" + tool
			}
		}
		s.mu.Unlock()

	case core.EventSystemNotice:
		msg, _ := m["message"].(string)
		status := ""
		switch {
		case strings.Contains(msg, "turn completed"):
			status = "completed"
		case strings.Contains(msg, "turn interrupted") || strings.Contains(msg, "已中断"):
			status = "interrupted"
		case strings.Contains(msg, "exited with error") || strings.Contains(msg, "failed") || strings.Contains(msg, "MISSING_CREDENTIAL"):
			status = "error"
		default:
			return
		}

		s.mu.Lock()
		et := s.externalTurns[ev.SessionID]
		if et == nil {
			s.mu.Unlock()
			return
		}
		delete(s.externalTurns, ev.SessionID)
		title := strings.TrimSpace(et.SessionTitle)
		sourceSurface := et.SourceSurface
		worker := et.WorkerName
		model := et.ModelName
		startedAt := et.StartedAt
		stepCount := et.StepCount
		answer := strings.TrimSpace(et.AnswerBuf.String())
		s.mu.Unlock()

		if s.ctrl != nil && title == "" {
			if loaded, err := s.ctrl.GetSession(ctx, ev.SessionID); err == nil {
				title = strings.TrimSpace(loaded.Title)
				if worker == "" {
					worker = loaded.ActiveWorker.AdapterName
				}
				if model == "" {
					model = loaded.ActiveWorker.Model
				}
			}
		}
		if title == "" {
			title = ev.SessionID
		}
		finishedAt := time.Now()
		elapsed := finishedAt.Sub(startedAt)
		if elapsed < 0 {
			elapsed = 0
		}
		kind, sourceLabel := s.resolveSourceLabel(ctx, "", nil, false, false, sourceSurface)
		rec := completedTaskRecord{
			SessionID:    ev.SessionID,
			SessionTitle: title,
			SourceKind:   kind,
			SourceLabel:  sourceLabel,
			WorkerName:   worker,
			ModelName:    model,
			Status:       status,
			Summary:      summarizeForNotification(answer, msg, status, 220),
			Elapsed:      elapsed,
			FinishedAt:   finishedAt,
			Acked:        false,
		}
		s.recordCompletedTask(rec)
		s.dispatchCompletionNotifications(ctx, rec, false, false, false, stepCount, im, hasInteractive)
	}
}

// buildCompletionReceiptCard constructs a compact, centralized DM notification card
// with direct jump buttons to the source group, Web session, DM continuation, and Task Board.
func buildCompletionReceiptCard(rec completedTaskRecord, brand, publicBaseURL string) map[string]any {
	template := "green"
	tagText := "已完成"
	tagColor := "green"
	headerTitle := "✅ 任务已完成"
	switch rec.Status {
	case "error":
		template = "red"
		tagText = "执行异常"
		tagColor = "red"
		headerTitle = "❌ 任务执行异常"
	case "interrupted":
		template = "orange"
		tagText = "已停止"
		tagColor = "orange"
		headerTitle = "⏹ 任务已停止"
	}

	eng := engineLabel(rec.WorkerName)
	if rec.ModelName != "" {
		eng += " · " + rec.ModelName
	}
	subtitle := fmt.Sprintf("%s · %s · 耗时 %s", rec.SourceLabel, eng, formatHumanDuration(rec.Elapsed))

	var md strings.Builder
	fmt.Fprintf(&md, "**%s**\n\n%s", truncateStr(rec.SessionTitle, 64), rec.Summary)
	if usageLine := formatTurnUsageLine(rec.Usage, formatHumanDuration(rec.Elapsed)); usageLine != "" {
		fmt.Fprintf(&md, "\n\n<font color='grey'>%s</font>", usageLine)
	}
	if rec.ChatID != "" {
		md.WriteString("\n<font color='grey'>💡 提示：原话题内已 @你，点击飞书「@我」红点可一步直达该话题，或点下方按钮跳转来源群。</font>")
	}

	elements := []any{
		map[string]any{
			"tag":     "markdown",
			"content": md.String(),
		},
	}

	var buttons []map[string]any
	if chatLink := feishuChatAppLink(brand, rec.ChatID); chatLink != "" {
		buttons = append(buttons, cardURLButton("💬 打开来源群", "primary", chatLink))
	}
	if webLink := webSessionURL(publicBaseURL, rec.SessionID); webLink != "" {
		btnType := "default"
		if len(buttons) == 0 {
			btnType = "primary"
		}
		buttons = append(buttons, cardURLButton("🌐 Web 查看", btnType, webLink))
	}
	if rec.SessionID != "" {
		btnType := "default"
		if len(buttons) == 0 {
			btnType = "primary"
		}
		buttons = append(buttons, cardButton("↩️ 私聊续聊", btnType, map[string]any{
			"action":     "resume_session",
			"session_id": rec.SessionID,
		}))
	}
	buttons = append(buttons, cardButton("📋 任务看板", "default", map[string]any{
		"action": "open_tasks",
	}))

	elements = append(elements, cardButtonRow(buttons...))
	return cardRoot(template, headerTitle, subtitle, tagText, tagColor, elements)
}

func (s *Surface) snapshotTaskBoardData(ctx context.Context) (running []runningTaskView, finished []completedTaskRecord) {
	seenRunning := make(map[string]bool)

	type rawActive struct {
		sid, title, chatID, worker, model, phase string
		isDM, isPublic                           bool
		autoTgt                                  *autoReplyTarget
		startedAt                                time.Time
	}
	var rawActives []rawActive
	var rawExternals []runningTaskView

	s.mu.RLock()
	for _, t := range s.activeTurns {
		if t == nil || t.Status != "running" {
			continue
		}
		seenRunning[t.SessionID] = true
		rawActives = append(rawActives, rawActive{
			sid:       t.SessionID,
			title:     t.SessionTitle,
			chatID:    t.ChatID,
			worker:    t.WorkerName,
			model:     t.ModelName,
			phase:     t.PhaseText,
			isDM:      t.IsDM,
			isPublic:  t.PublicMode,
			autoTgt:   t.AutoTarget,
			startedAt: t.StartedAt,
		})
	}
	for _, et := range s.externalTurns {
		if et == nil || seenRunning[et.SessionID] {
			continue
		}
		seenRunning[et.SessionID] = true
		rawExternals = append(rawExternals, runningTaskView{
			SessionID:   et.SessionID,
			Title:       et.SessionTitle,
			SourceLabel: et.SourceSurface,
			WorkerName:  et.WorkerName,
			ModelName:   et.ModelName,
			PhaseText:   et.LastPhase,
			Elapsed:     time.Since(et.StartedAt),
		})
	}
	finished = append([]completedTaskRecord(nil), s.recentFinished...)
	s.mu.RUnlock()

	for _, ra := range rawActives {
		_, label := s.resolveSourceLabel(ctx, ra.chatID, ra.autoTgt, ra.isDM, ra.isPublic, "feishu")
		title := strings.TrimSpace(ra.title)
		if title == "" {
			title = ra.sid
		}
		running = append(running, runningTaskView{
			SessionID:   ra.sid,
			Title:       title,
			SourceLabel: label,
			ChatID:      ra.chatID,
			WorkerName:  ra.worker,
			ModelName:   ra.model,
			PhaseText:   ra.phase,
			Elapsed:     time.Since(ra.startedAt),
		})
	}
	for _, re := range rawExternals {
		_, label := s.resolveSourceLabel(ctx, "", nil, false, false, re.SourceLabel)
		re.SourceLabel = label
		if strings.TrimSpace(re.Title) == "" {
			re.Title = re.SessionID
		}
		running = append(running, re)
	}

	// Merge any other sessions marked SessionRunning in the controller (e.g., started before Feishu surface reconnected).
	if s.ctrl != nil {
		if sessions, err := s.ctrl.ListSessions(ctx); err == nil {
			for _, sess := range sessions {
				if sess.Status != core.SessionRunning || seenRunning[sess.ID] || strings.TrimSpace(sess.ParentSessionID) != "" {
					continue
				}
				seenRunning[sess.ID] = true
				s.mu.RLock()
				rCtx := s.sessionReply[sess.ID]
				s.mu.RUnlock()
				_, label := s.resolveSourceLabel(ctx, rCtx.ChatID, nil, rCtx.IsDM, rCtx.PublicMode, "web")
				running = append(running, runningTaskView{
					SessionID:   sess.ID,
					Title:       sess.Title,
					SourceLabel: label,
					ChatID:      rCtx.ChatID,
					WorkerName:  sess.ActiveWorker.AdapterName,
					ModelName:   sess.ActiveWorker.Model,
					PhaseText:   "后台运行中...",
					Elapsed:     time.Since(sess.UpdatedAt),
				})
			}
		}
	}

	return running, finished
}

func (s *Surface) buildTaskBoardCard(ctx context.Context) map[string]any {
	running, finished := s.snapshotTaskBoardData(ctx)
	brand := s.Brand()
	publicURL := s.PublicBaseURL()

	unreadCount := 0
	errorCount := 0
	for _, f := range finished {
		if !f.Acked {
			unreadCount++
		}
		if f.Status == "error" && !f.Acked {
			errorCount++
		}
	}

	template := "blue"
	tagText := fmt.Sprintf("运行中 %d", len(running))
	tagColor := "blue"
	if errorCount > 0 {
		template = "red"
		tagText = fmt.Sprintf("异常 %d", errorCount)
		tagColor = "red"
	} else if len(running) == 0 && unreadCount > 0 {
		template = "green"
		tagText = fmt.Sprintf("新完工 %d", unreadCount)
		tagColor = "green"
	} else if len(running) == 0 {
		template = "turquoise"
		tagText = "全部空闲"
		tagColor = "turquoise"
	}

	subtitle := fmt.Sprintf("运行中 %d · 最近完工 %d（未阅 %d）· 更新于 %s",
		len(running), len(finished), unreadCount, time.Now().Format("15:04:05"))

	elements := make([]any, 0, 12)

	// 1. Running tasks section
	if len(running) > 0 {
		var b strings.Builder
		fmt.Fprintf(&b, "**🔄 正在执行（%d）**\n", len(running))
		for i, r := range running {
			if i >= 8 {
				fmt.Fprintf(&b, "- *...还有 %d 个运行中任务*\n", len(running)-i)
				break
			}
			phase := strings.TrimSpace(r.PhaseText)
			if phase == "" {
				phase = "执行中"
			}
			fmt.Fprintf(&b, "- **%s** · %s · `%s` · 已跑 %s\n  <font color='grey'>%s</font>\n",
				truncateStr(r.Title, 34), r.SourceLabel, engineLabel(r.WorkerName), formatHumanDuration(r.Elapsed), truncateStr(phase, 48))
		}
		elements = append(elements, map[string]any{"tag": "markdown", "content": strings.TrimSpace(b.String())})
	} else {
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": "**🔄 正在执行（0）**\n<font color='grey'>当前没有后台运行中的任务。</font>",
		})
	}

	// 2. Recent finished / errored tasks section with per-item quick actions
	elements = append(elements, map[string]any{"tag": "hr"})
	if len(finished) == 0 {
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": "**✅ 最近完工（0）**\n<font color='grey'>本次守护进程启动后尚无已完工任务；任务完成后会自动汇总到这里。</font>",
		})
	} else {
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": fmt.Sprintf("**✅ 最近完工与异常（%d）**", len(finished)),
		})
		limit := len(finished)
		if limit > 6 {
			limit = 6
		}
		for _, f := range finished[:limit] {
			icon := "✅"
			if f.Status == "error" {
				icon = "❌"
			} else if f.Status == "interrupted" {
				icon = "⏹"
			}
			badge := ""
			if !f.Acked {
				badge = " 🆕"
			}
			line := fmt.Sprintf("%s **%s**%s\n<font color='grey'>%s · %s · 耗时 %s · %s</font>\n%s",
				icon, truncateStr(f.SessionTitle, 38), badge,
				f.SourceLabel, engineLabel(f.WorkerName), formatHumanDuration(f.Elapsed), f.FinishedAt.Format("15:04"),
				truncateStr(f.Summary, 100))

			var rowBtns []map[string]any
			if chatLink := feishuChatAppLink(brand, f.ChatID); chatLink != "" {
				rowBtns = append(rowBtns, cardURLButton("💬 进群", "default", chatLink))
			}
			if webLink := webSessionURL(publicURL, f.SessionID); webLink != "" {
				rowBtns = append(rowBtns, cardURLButton("🌐 Web", "default", webLink))
			}
			if f.SessionID != "" {
				rowBtns = append(rowBtns, cardButton("↩️ 续聊", "primary_text", map[string]any{
					"action":     "resume_session",
					"session_id": f.SessionID,
				}))
			}
			elements = append(elements, map[string]any{"tag": "markdown", "content": line})
			if len(rowBtns) > 0 {
				elements = append(elements, cardButtonRow(rowBtns...))
			}
		}
	}

	// 3. Footer actions
	elements = append(elements, map[string]any{"tag": "hr"})
	footerBtns := []map[string]any{
		cardButton("🔄 刷新看板", "primary", map[string]any{"action": "open_tasks"}),
	}
	if unreadCount > 0 {
		footerBtns = append(footerBtns, cardButton("✓ 全部标为已看", "default", map[string]any{"action": "ack_all_tasks"}))
	}
	footerBtns = append(footerBtns, cardButton("📂 全部会话", "default", map[string]any{"action": "open_sessions"}))
	elements = append(elements, cardButtonRow(footerBtns...))

	return cardRoot(template, "Axon · 全局任务指挥台", subtitle, tagText, tagColor, elements)
}

func (s *Surface) formatTaskBoardText(ctx context.Context) string {
	running, finished := s.snapshotTaskBoardData(ctx)
	var b strings.Builder
	fmt.Fprintf(&b, "Axon 全局任务看板（运行中 %d · 最近完工 %d）\n", len(running), len(finished))
	for _, r := range running {
		fmt.Fprintf(&b, "- 🔄 %s [%s · %s · %s]\n", r.Title, r.SourceLabel, engineLabel(r.WorkerName), formatHumanDuration(r.Elapsed))
	}
	for i, f := range finished {
		if i >= 8 {
			break
		}
		icon := "✅"
		if f.Status == "error" {
			icon = "❌"
		} else if f.Status == "interrupted" {
			icon = "⏹"
		}
		fmt.Fprintf(&b, "- %s %s [%s · %s] %s\n", icon, f.SessionTitle, f.SourceLabel, formatHumanDuration(f.Elapsed), truncateStr(f.Summary, 60))
	}
	return b.String()
}
