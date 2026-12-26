package feishu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
)

// HandleIncomingMessage processes a Feishu Bot message (command, text, or image/file attachment) and routes it to SessionController.
// Routing priority:
//  1. Topic Groups (chat_mode="topic" or registered workspace):
//     - Top-level message -> creates a brand-new concurrent Axon session (inheriting bound project if any) & replies in-thread.
//     - Reply inside a topic -> deterministically routes by thread_id / root_id / parent_id to that topic's session (zero switching!).
//     - Reply inside an undispatched P0/P1 Alert topic -> auto-dispatches the alert right inside that topic!
//  2. P2P DM:
//     - Quote-replying any historical card/message -> routes deterministically to that card's session!
//     - Direct new message -> uses active DM session (or creates one).
func (s *Surface) HandleIncomingMessage(ctx context.Context, ev lark.MessageEvent) {
	text := strings.TrimSpace(ev.Content)
	if (text == "" && len(ev.Attachments) == 0) || s.ctrl == nil {
		return
	}

	replyTo := ev.MessageID
	if ev.RootID != "" {
		replyTo = ev.RootID
	}
	im, hasInteractive := s.interactive()

	ws, isTopicGroup := s.detectWorkspace(ctx, ev.ChatID, ev.ChatType)
	// Public/shared group (not private P2P DM and not a dedicated personal Topic Group workspace).
	isPublicGroup := ev.ChatType == "group" && !isTopicGroup
	// Note: Feishu Topic Groups attach thread_id even to brand-new top-level topics (with root_id == "").
	// A reply inside an existing topic always has RootID or ParentID set.
	isThreadReply := ev.RootID != "" || ev.ParentID != ""
	replyInThread := isTopicGroup || ev.ChatType == "group"

	log.Printf("feishu bot recv: chat=%s type=%s topic=%v reply=%v mention=%v msg=%s root=%s thread=%s text=%q atts=%d",
		ev.ChatID, ev.ChatType, isTopicGroup, isThreadReply, ev.MentionsBot, ev.MessageID, ev.RootID, ev.ThreadID, truncateStr(text, 60), len(ev.Attachments))

	// 0. Non-workspace normal groups where Axon Bot was invited:
	//    - Intercept owner /axon (and /axon!, /super, etc.) in ~0.1s directly to Axon Core instead of falling into DM sessions!
	//    - Smart multi-turn follow-up inside `/axon`-bound threads:
	//        * Top-level `/axon` topic (OwnerInitiated=true): owner's direct replies seamlessly continue Axon Core in-thread; coworkers ignored.
	//        * Existing discussion thread (OwnerInitiated=false): owner's `@Axon ...` seamlessly continues Axon Core in-thread; plain text & coworkers ignored.
	//    - Silently ignore regular group chatter unless it @mentions Axon Bot or replies inside an already-bound bot thread.
	if ev.ChatType == "group" && !isTopicGroup {
		if handler := s.getSelfCommandHandler(); handler != nil && handler(ctx, ev) {
			return
		}
		isOwner := strings.TrimSpace(s.ownerOpenID) != "" && ev.SenderID == strings.TrimSpace(s.ownerOpenID)
		if agt, ok := s.lookupAxonGroupThread(ev); ok {
			if !isOwner {
				return
			}
			if agt.OwnerInitiated || ev.MentionsBot || agt.isReplyToAxonCard(ev.ParentID) {
				if fh := s.getGroupFollowupHandler(); fh != nil {
					fh(ctx, ev, agt.SessionID, agt.ChatName, agt.RootMsgID, agt.LastSeenCreateMs)
				} else {
					s.handleAxonGroupFollowup(ctx, ev, agt)
				}
			}
			return
		}
		// Zero-friction `@Axon <instruction>` in any non-workspace group by the owner:
		// ALWAYS route as Bot identity (`--as-bot`) so coworker groups receive the clean,
		// button-free privacy Bot streaming card (buildPublicTurnCard) and are NEVER hijacked
		// by global user-identity settings.
		if isOwner && ev.MentionsBot {
			if handler := s.getSelfCommandHandler(); handler != nil {
				evCopy := ev
				evCopy.Content = "/a --as-bot " + strings.TrimSpace(ev.Content)
				if handler(ctx, evCopy) {
					return
				}
			}
		}
	}

	// 1. Resolve thread/quote-specific binding first (works in BOTH Topic Groups and P2P quote-replies!).
	threadBinding, hasThreadBinding := s.resolveThreadBinding(ctx, ev)
	if hasThreadBinding && s.isThreadPublic(ev) {
		isPublicGroup = true
	}
	if ev.ChatType == "group" && !isTopicGroup && !hasThreadBinding && !ev.MentionsBot {
		// Allow explicit `/workspace bind` by the owner in a regular group; ignore all other unmentioned chatter.
		if !s.isOwnerActor(ev.SenderID) || (text != "/workspace" && !strings.HasPrefix(text, "/workspace ")) {
			return
		}
	}
	// Enforce owner-only guard on privileged slash commands in any non-DM chat (Codex #8 & #9).
	if ev.ChatType != "p2p" && isPrivilegedSlashCommand(text) && !s.isOwnerActor(ev.SenderID) {
		return
	}
	activeID := ""
	if hasThreadBinding && threadBinding.SessionID != "" {
		if _, err := s.ctrl.GetSession(ctx, threadBinding.SessionID); err == nil {
			activeID = threadBinding.SessionID
		}
	}
	// Only fall back to chat/user-level active session in P2P DM (NEVER in any group chat!).
	if activeID == "" && ev.ChatType == "p2p" {
		if sid := s.resolveBoundSession(ev.ChatID, replyTo, ev.SenderID); sid != "" {
			if _, err := s.ctrl.GetSession(ctx, sid); err == nil {
				activeID = sid
			}
		}
	}

	// Explicit slash escape (`\/delegate ...`, `\/send ...`): strip leading backslash and bypass
	// all slash command, inline delegate, and interrupt prefix parsers so literal text reaches the LLM.
	commandEscaped := false
	if strings.HasPrefix(text, `\/`) {
		text = text[1:]
		commandEscaped = true
	} else if s.handleSlashCommand(ctx, ev, text, replyTo, activeID, ws, isTopicGroup, isPublicGroup, replyInThread, hasInteractive, im) {
		return
	}

	// Route forwarded chat bundles (`merge_forward`) in P2P DM directly to Super Chat (Chief of Staff)
	// ONLY for the authenticated owner (preventing non-owner DM users from accessing private SuperBrain context).
	// Bind only this message & its reply card via bindThreadMode (NEVER overwrite the user's default DM session binding!).
	isMergeForwardSuper := false
	if ev.MessageType == "merge_forward" && ev.ChatType == "p2p" && s.isOwnerActor(ev.SenderID) {
		type ingressResolver interface {
			ResolveIngress(ctx context.Context, env core.IngressEnvelope) core.IngressDecision
		}
		shouldBindDM := false
		if ir, ok := s.ctrl.(ingressResolver); ok {
			dec := ir.ResolveIngress(ctx, core.IngressEnvelope{
				RequestID:      s.nextRequestID(),
				Surface:        "feishu",
				ChannelType:    core.IngressChannelDM,
				ActorID:        ev.SenderID,
				IsOwner:        s.isOwnerActor(ev.SenderID),
				ChatID:         ev.ChatID,
				ThreadID:       ev.ThreadID,
				RootMsgID:      ev.RootID,
				MessageID:      ev.MessageID,
				MessageType:    ev.MessageType,
				Text:           text,
				BoundSessionID: activeID,
				IsThreadReply:  isThreadReply,
			})
			shouldBindDM = dec.ShouldBindDM
		}
		type superGetter interface {
			GetOrCreateSuperSession(ctx context.Context) (core.Session, error)
		}
		if sg, ok := s.ctrl.(superGetter); ok {
			if superSess, sErr := sg.GetOrCreateSuperSession(ctx); sErr == nil {
				activeID = superSess.ID
				isMergeForwardSuper = !shouldBindDM
				s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, ev.MessageID, superSess.ID, "", false)
				text = "【来自飞书任意群合并转发】\n" + text + "\n\n请由你（Axon Core 中枢主脑）自动判断意图：如果是讨论/信息流请提炼精简总结与待办；如果包含报错/任务失败/MR 链接请直接自主拆解或派后台专家排查，完成后给出 3 行结论或决策卡。"
			}
		}
	}

	// Precise decision-card thread reply: if user replies directly under a Decision Card topic/message,
	// bind that free-text note strictly to that exact decision card (zero crosstalk with other tasks!).
	if text != "" && !strings.HasPrefix(text, "/") {
		var boundDecisionID string
		var boundCardMsgID string
		s.mu.RLock()
		for _, candidate := range []string{ev.RootID, ev.ParentID} {
			if candidate != "" {
				if did := s.msgToDecision[candidate]; did != "" {
					boundDecisionID = did
					boundCardMsgID = candidate
					break
				}
			}
		}
		s.mu.RUnlock()
		if boundDecisionID != "" {
			type decisionPicker interface {
				PickDecisionCard(ctx context.Context, cardID, optionLabel, customNote, surfaceName string, notifyRouter bool) (core.DecisionCard, error)
			}
			if dp, ok := s.ctrl.(decisionPicker); ok {
				s.mu.RLock()
				boundSessionID := s.decisionCardTargets[boundDecisionID].SessionID
				if boundSessionID == "" && boundCardMsgID != "" {
					boundSessionID = s.rootToSession[boundCardMsgID]
				}
				s.mu.RUnlock()
				reqID := s.nextRequestID()
				promptCtx := core.WithPromptRequestID(ctx, reqID)
				s.queueDecisionReplyTarget(boundSessionID, reqID, boundCardMsgID, ev.ChatID, ev.ThreadID, replyInThread, ev.ChatType == "p2p")

				beforeCall := time.Now().UTC()
				if updated, rErr := dp.PickDecisionCard(promptCtx, boundDecisionID, "", text, "feishu", true); rErr == nil {
					if boundCardMsgID != "" && updated.State != core.DecisionStatePending && updated.State != core.DecisionStateReceded {
						s.mu.Lock()
						delete(s.msgToDecision, boundCardMsgID)
						s.mu.Unlock()
					}
					alreadySettled := updated.State != core.DecisionStateCustom ||
						strings.TrimSpace(updated.PickedNote) != strings.TrimSpace(text) ||
						(updated.ResolvedAt != nil && updated.ResolvedAt.Before(beforeCall))
					if alreadySettled {
						// Decision was already settled earlier (e.g. via Web UI or button click);
						// clean up the pre-registered target and fall through to normal thread routing
						// so the user's follow-up message is never silently dropped.
						s.removePendingQueuedByRequestID(boundSessionID, reqID)
					} else {
						if hasInteractive && boundCardMsgID != "" {
							_ = im.PatchCard(ctx, boundCardMsgID, buildDecisionCard(updated))
						}
						_, _ = s.client.ReplyText(ctx, "bot", replyTo,
							fmt.Sprintf("✅ 已将你的补充意见精确绑定至决策卡「%s」，中枢主脑已开始按此推进。", truncateStr(updated.Title, 32)),
							replyInThread)
						return
					}
				} else {
					s.removePendingQueuedByRequestID(boundSessionID, reqID)
				}
			}
		}
	}

	// Special case: user replied directly inside an undispatched P0/P1 Alert topic!
	// Auto-dispatch that alert with the user's follow-up instruction right inside this topic.
	if activeID == "" && hasThreadBinding && threadBinding.InboxID != "" {
		hintedWorker, cleanPrompt := parseLeadingWorkerHint(text)
		sess, err := s.ctrl.DispatchInbox(ctx, threadBinding.InboxID, hintedWorker, cleanPrompt)
		if err != nil {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "自动派单失败: "+err.Error(), replyInThread)
			return
		}
		s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, ev.MessageID, sess.ID, threadBinding.InboxID, isPublicGroup)
		if hasInteractive {
			turn := &liveTurnState{
				SessionID:       sess.ID,
				SessionTitle:    sess.Title,
				WorkerName:      sess.ActiveWorker.AdapterName,
				ModelName:       sess.ActiveWorker.Model,
				PublicMode:      isPublicGroup,
				PublicTraceMode: s.PublicGroupTraceMode(),
				PublicBaseURL:   s.PublicBaseURL(),
				ChatID:          ev.ChatID,
				ReplyToMsgID:    replyTo,
				InTopic:         isTopicGroup,
				HasRepo:         sessionHasRepo(sess),
				StartedAt:       time.Now(),
				Status:          "running",
				PhaseText:       "正在分析告警并处理...",
			}
			if cardMsgID, cErr := im.ReplyCard(ctx, "bot", replyTo, buildLiveTurnCard(turn), replyInThread); cErr == nil && cardMsgID != "" {
				turn.CardMsgID = cardMsgID
				s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, cardMsgID, sess.ID, threadBinding.InboxID, isPublicGroup)
				s.mu.Lock()
				s.activeTurns[sess.ID] = turn
				s.mu.Unlock()
			}
		}
		return
	}

	// Regular prompt (text and/or image/file attachments) or inline `/switch <worker> ...`:
	// In a Topic Group, a top-level message (not a reply) ALWAYS starts a brand-new concurrent session!
	sessID := activeID
	if isTopicGroup && !isThreadReply {
		sessID = ""
	}
	wasNewSession := sessID == ""
	var sess core.Session
	if sessID == "" {
		hintedWorker, hintedPreset, cleanText := s.parseLeadingHint(text)
		if (hintedWorker != "" || hintedPreset != "") && cleanText != "" {
			text = cleanText
		}
		title := truncateStr(text, 36)
		if title == "" && len(ev.Attachments) > 0 {
			title = "附件：" + ev.Attachments[0].FileName
		}
		var (
			created core.Session
			err     error
		)
		type optionCreator interface {
			CreateSessionWithOptions(ctx context.Context, opts core.CreateSessionOptions) (core.Session, error)
		}
		if oc, ok := s.ctrl.(optionCreator); ok && hintedPreset != "" {
			projID := ""
			if isTopicGroup {
				projID = ws.ProjectID
			}
			created, err = oc.CreateSessionWithOptions(ctx, core.CreateSessionOptions{
				ProjectID:     projID,
				Title:         title,
				WorkerName:    hintedWorker,
				AgentPresetID: hintedPreset,
			})
		} else if isTopicGroup && ws.ProjectID != "" {
			created, err = s.ctrl.CreateSessionInProject(ctx, ws.ProjectID, title, "", hintedWorker)
		} else {
			created, err = s.ctrl.CreateSession(ctx, title, "", hintedWorker)
		}
		if err != nil {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "自动创建会话失败: "+err.Error(), replyInThread)
			return
		}
		sess = created
		sessID = sess.ID
		if isTopicGroup || isPublicGroup {
			s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, ev.MessageID, sessID, "", isPublicGroup)
		} else {
			s.bindDM(ctx, ev.ChatID, replyTo, ev.SenderID, sessID)
		}
	} else {
		if loaded, err := s.ctrl.GetSession(ctx, sessID); err == nil {
			sess = loaded
		}
		if isTopicGroup || isPublicGroup || isMergeForwardSuper {
			s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, ev.MessageID, sessID, "", isPublicGroup)
		} else {
			s.bindDM(ctx, ev.ChatID, replyTo, ev.SenderID, sessID)
		}
	}

	// Download any attached Feishu images/files and persist them into the session's attachments folder.
	var savedAttachments []core.Attachment
	if len(ev.Attachments) > 0 {
		savedAttachments = s.downloadIncomingAttachments(ctx, sessID, ev.MessageID, ev.Attachments)
		if len(savedAttachments) == 0 && text == "" {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "收到附件，但下载或保存失败（请确认机器人已开通读取消息资源权限）。", replyInThread)
			return
		}
	}

	// Record latest reply context so dequeued BTW turns know exactly which topic/chat to stream into.
	s.mu.Lock()
	s.sessionReply[sessID] = feishuSessionReplyCtx{
		ChatID:     ev.ChatID,
		ReplyTo:    replyTo,
		ThreadID:   ev.ThreadID,
		InTopic:    replyInThread,
		PublicMode: isPublicGroup,
		IsDM:       ev.ChatType == "p2p",
	}
	s.mu.Unlock()

	// Unified inline `@<preset> [task]` (and `/delegate @<preset>`) inside an existing session:
	// spawns a background specialist carrying parent context without interrupting or queuing the active turn.
	// Enforce owner-only authorization in non-DM chats (matching `/delegate` privileged command rules).
	if !commandEscaped && !wasNewSession && (ev.ChatType == "p2p" || s.isOwnerActor(ev.SenderID)) {
		type inlinePresetDelegator interface {
			TryInlinePresetDelegate(ctx context.Context, parentSessionID, surface, text string, attachments []core.Attachment, extraContext string) (core.DelegationTask, bool, string, error)
		}
		if idg, ok := s.ctrl.(inlinePresetDelegator); ok {
			dlg, handled, cleanText, dErr := idg.TryInlinePresetDelegate(ctx, sessID, "feishu", text, savedAttachments, "")
			if handled {
				if dErr != nil {
					_, _ = s.client.ReplyText(ctx, "bot", replyTo, "委派失败："+dErr.Error(), replyInThread)
					return
				}
				_, _ = s.client.ReplyText(ctx, "bot", replyTo, s.formatDelegationAck(ctx, dlg), replyInThread)
				return
			}
			text = cleanText
		}
	}

	// Support explicit instant-interrupt BTW prefix: `!xxx`, `！xxx`, `/interrupt xxx`, `/btw xxx`.
	wantInterrupt := false
	if !commandEscaped {
		for _, prefix := range []string{"/interrupt ", "/btw ", "!", "！"} {
			if strings.HasPrefix(text, prefix) {
				trimmed := strings.TrimSpace(strings.TrimPrefix(text, prefix))
				if trimmed != "" || len(savedAttachments) > 0 {
					text = trimmed
					wantInterrupt = true
				}
				break
			}
		}
	}

	reqID := s.nextRequestID()
	promptCtx := core.WithPromptPublicGroup(core.WithPromptRequestID(ctx, reqID), isPublicGroup)

	// If a turn is already running on this session, handle BTW queue or instant interrupt cleanly!
	isAlreadyRunning := s.ctrl.GetSessionRuntime(ctx, sessID).Running
	if isAlreadyRunning {
		dispatchMode := "queue"
		if wantInterrupt {
			dispatchMode = "interrupt"
		}
		var (
			queued bool
			err    error
		)
		if len(savedAttachments) > 0 {
			if ac, ok := s.ctrl.(attachmentController); ok {
				queued, err = ac.SendPromptWithAttachments(promptCtx, sessID, "feishu", text, dispatchMode, savedAttachments)
			} else {
				queued, err = s.ctrl.SendPromptWithMode(promptCtx, sessID, "feishu", text, dispatchMode)
			}
		} else {
			queued, err = s.ctrl.SendPromptWithMode(promptCtx, sessID, "feishu", text, dispatchMode)
		}
		if err != nil {
			if errors.Is(err, core.ErrDeferredForUpgrade) {
				if hasInteractive {
					deferCard := cardRoot("blue", "🔄 系统正在升级排空，消息已自动暂存", truncateStr(text, 44), "等待重启续发", "blue", []any{
						map[string]any{"tag": "markdown", "content": "Axon 正在完成零中断升级切换，你的消息已安全持久化，新版本启动后将自动继续处理，无需重发。"},
					})
					_, _ = im.ReplyCard(ctx, "bot", replyTo, deferCard, replyInThread)
				} else {
					_, _ = s.client.ReplyText(ctx, "bot", replyTo, "🔄 Axon 正在升级排空，你的消息已自动暂存，升级完成后将自动继续处理，无需重发。", replyInThread)
				}
				return
			}
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "发送失败: "+err.Error(), replyInThread)
			return
		}
		if wantInterrupt {
			// Turn 1 will emit "turn interrupted", then our promoted prompt emits EventUserMessage
			// and forwardBusEvents will immediately upgrade/post a fresh live streaming card!
			if hasInteractive {
				interruptCard := cardRoot("blue", "⚡ 正在打断并切入执行...", truncateStr(text, 44), "插队中", "blue", []any{
					map[string]any{"tag": "markdown", "content": "*正在停止上一轮并立即开始处理你的新指令...*"},
				})
				if isPublicGroup {
					interruptCard = buildPublicTurnCard(&liveTurnState{
						PublicMode:      true,
						PublicTraceMode: s.PublicGroupTraceMode(),
						StartedAt:       time.Now(),
						Status:          "running",
					})
				}
				cardMsgID, cErr := im.ReplyCard(ctx, "bot", replyTo, interruptCard, replyInThread)
				if cErr == nil && cardMsgID != "" {
					s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, cardMsgID, sessID, "", isPublicGroup)
					s.mu.Lock()
					s.pendingQueued[sessID] = append([]pendingQueuedCard{{
						RequestID:  reqID,
						QueueID:    "interrupt",
						CardMsgID:  cardMsgID,
						PromptText: text,
						ChatID:     ev.ChatID,
						ReplyTo:    replyTo,
						ThreadID:   ev.ThreadID,
						InTopic:    replyInThread,
						PublicMode: isPublicGroup,
						IsDM:       ev.ChatType == "p2p",
					}}, s.pendingQueued[sessID]...)
					s.mu.Unlock()
				}
			}
			return
		}
		if queued {
			rt := s.ctrl.GetSessionRuntime(ctx, sessID)
			queueID := ""
			queuePos := len(rt.Queue)
			if len(rt.Queue) > 0 {
				queueID = rt.Queue[len(rt.Queue)-1].ID
			}
			if hasInteractive {
				queuedCard := buildQueuedPromptCard(sessID, queueID, text, queuePos)
				if isPublicGroup {
					queuedCard = buildPublicTurnCard(&liveTurnState{
						PublicMode:      true,
						PublicTraceMode: s.PublicGroupTraceMode(),
						StartedAt:       time.Now(),
						Status:          "running",
					})
				}
				cardMsgID, cErr := im.ReplyCard(ctx, "bot", replyTo, queuedCard, replyInThread)
				if cErr == nil && cardMsgID != "" {
					s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, cardMsgID, sessID, "", isPublicGroup)
					s.mu.Lock()
					s.pendingQueued[sessID] = append(s.pendingQueued[sessID], pendingQueuedCard{
						RequestID:  reqID,
						QueueID:    queueID,
						CardMsgID:  cardMsgID,
						PromptText: text,
						ChatID:     ev.ChatID,
						ReplyTo:    replyTo,
						ThreadID:   ev.ThreadID,
						InTopic:    replyInThread,
						PublicMode: isPublicGroup,
						IsDM:       ev.ChatType == "p2p",
					})
					s.mu.Unlock()
					return
				}
			}
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "⏳ 当前话题任务运行中，你的补充指令已加入队列，完成后自动执行（下次发 `!指令` 可直接打断）。", replyInThread)
			return
		}
	}

	// In Interactive Card mode, immediately post a live-updating Thinking & Streaming Card!
	if hasInteractive {
		turn := &liveTurnState{
			SessionID:       sessID,
			SessionTitle:    sess.Title,
			WorkerName:      sess.ActiveWorker.AdapterName,
			ModelName:       sess.ActiveWorker.Model,
			PublicMode:      isPublicGroup,
			PublicTraceMode: s.PublicGroupTraceMode(),
			PublicBaseURL:   s.PublicBaseURL(),
			ChatID:          ev.ChatID,
			ReplyToMsgID:    replyTo,
			InTopic:         replyInThread,
			IsDM:            ev.ChatType == "p2p",
			HasRepo:         sessionHasRepo(sess),
			StartedAt:       time.Now(),
			Status:          "running",
			PhaseText:       "正在思考中...",
		}
		cardMsgID, cardErr := im.ReplyCard(ctx, "bot", replyTo, buildLiveTurnCard(turn), replyInThread)
		if cardErr != nil {
			log.Printf("feishu bot ReplyCard failed (chat=%s replyTo=%s inThread=%v): %v", ev.ChatID, replyTo, replyInThread, cardErr)
		} else if cardMsgID != "" {
			turn.CardMsgID = cardMsgID
			// Bind the bot's reply card ID as well so quote-replying this card in DM or topic always hits sessID!
			s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, cardMsgID, sessID, "", isPublicGroup)
			s.mu.Lock()
			s.activeTurns[sessID] = turn
			s.mu.Unlock()
		}
	}

	var sendErr error
	if len(savedAttachments) > 0 {
		if ac, ok := s.ctrl.(attachmentController); ok {
			_, sendErr = ac.SendPromptWithAttachments(promptCtx, sessID, "feishu", text, "auto", savedAttachments)
		} else {
			sendErr = s.ctrl.SendPrompt(promptCtx, sessID, "feishu", text)
		}
	} else {
		sendErr = s.ctrl.SendPrompt(promptCtx, sessID, "feishu", text)
	}
	if sendErr != nil {
		if errors.Is(sendErr, core.ErrDeferredForUpgrade) {
			s.mu.Lock()
			turn := s.activeTurns[sessID]
			delete(s.activeTurns, sessID)
			s.mu.Unlock()
			if hasInteractive && turn != nil && turn.CardMsgID != "" {
				deferCard := cardRoot("blue", "🔄 系统正在升级排空，消息已自动暂存", truncateStr(text, 44), "等待重启续发", "blue", []any{
					map[string]any{"tag": "markdown", "content": "Axon 正在完成零中断升级切换，你的消息已安全持久化，新版本启动后将自动继续处理，无需重发。"},
				})
				_ = im.PatchCard(ctx, turn.CardMsgID, deferCard)
				return
			}
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "🔄 Axon 正在升级排空，你的消息已自动暂存，升级完成后将自动继续处理，无需重发。", replyInThread)
			return
		}
		s.mu.Lock()
		turn := s.activeTurns[sessID]
		if turn != nil {
			turn.Status = "error"
			turn.FinishedAt = time.Now()
			turn.NoticeText = "发送失败：" + sendErr.Error()
			delete(s.activeTurns, sessID)
		}
		s.mu.Unlock()
		if hasInteractive && turn != nil && turn.CardMsgID != "" {
			_ = im.PatchCard(ctx, turn.CardMsgID, buildLiveTurnCard(turn))
			return
		}
		_, _ = s.client.ReplyText(ctx, "bot", replyTo, "发送失败: "+sendErr.Error(), replyInThread)
	}
}

func (s *Surface) downloadIncomingAttachments(ctx context.Context, sessionID, messageID string, atts []lark.MessageAttachment) []core.Attachment {
	if len(atts) == 0 {
		return nil
	}
	mm, hasMedia := s.mediaClient()
	ac, hasAttCtrl := s.ctrl.(attachmentController)
	if !hasMedia || !hasAttCtrl {
		return nil
	}
	var saved []core.Attachment
	for _, fa := range atts {
		data, dlName, dlErr := mm.DownloadMessageResource(ctx, messageID, fa.FileKey, fa.Type)
		if dlErr != nil || len(data) == 0 {
			continue
		}
		name := strings.TrimSpace(fa.FileName)
		if name == "" || name == "image.png" || strings.HasPrefix(name, "post_image_") {
			if dlName != "" {
				if strings.HasPrefix(name, "post_image_") {
					if ext := filepath.Ext(dlName); ext != "" {
						name = strings.TrimSuffix(name, filepath.Ext(name)) + ext
					} else {
						name = dlName
					}
				} else {
					name = dlName
				}
			} else if name == "" {
				name = "feishu_" + fa.Type + ".png"
			}
		}
		if att, saveErr := ac.SaveSessionAttachment(ctx, sessionID, name, data); saveErr == nil {
			saved = append(saved, att)
		}
	}
	return saved
}

func (s *Surface) handleAxonGroupFollowup(ctx context.Context, ev lark.MessageEvent, agt axonGroupThread) {
	text := strings.TrimSpace(ev.Content)
	if text == "" && len(ev.Attachments) == 0 {
		return
	}
	rootID := agt.RootMsgID
	if rootID == "" {
		rootID = ev.RootID
	}
	if rootID == "" {
		rootID = ev.MessageID
	}
	chatName := agt.ChatName
	if chatName == "" {
		chatName = ev.ChatID
	}

	savedAttachments := s.downloadIncomingAttachments(ctx, agt.SessionID, ev.MessageID, ev.Attachments)

	type inlinePresetDelegator interface {
		TryInlinePresetDelegate(ctx context.Context, parentSessionID, surface, text string, attachments []core.Attachment, extraContext string) (core.DelegationTask, bool, string, error)
	}
	if idg, ok := s.ctrl.(inlinePresetDelegator); ok {
		dlg, handled, cleanText, dErr := idg.TryInlinePresetDelegate(ctx, agt.SessionID, "feishu-self-cmd", text, savedAttachments, "")
		if handled {
			if dErr != nil {
				_, _ = s.client.ReplyText(ctx, "bot", rootID, "委派失败："+dErr.Error(), true)
				return
			}
			_, _ = s.client.ReplyText(ctx, "bot", rootID, s.formatDelegationAck(ctx, dlg), true)
			return
		}
		text = cleanText
	}

	// Register a live in-thread public card immediately (~0.1s) without spamming the private Workspace.
	rec := core.AutoDispatchRecord{
		ID:            fmt.Sprintf("followup_%d_%d", time.Now().UnixNano(), s.reqSeq.Add(1)),
		Kind:          "self_command",
		ChatID:        ev.ChatID,
		ChatName:      chatName,
		MessageID:     ev.MessageID,
		RootMessageID: rootID,
		ThreadID:      ev.ThreadID,
		Trigger:       "话题追问",
		Target:        fmt.Sprintf("群话题 · %s", truncateStr(chatName, 18)),
		SessionID:     agt.SessionID,
		Snippet:       truncateStr(text, 200),
		ReplyAsUser:   true,
		CreatedAt:     time.Now().UTC(),
	}
	s.RegisterAutoReplyTarget(ctx, rec)

	prompt := fmt.Sprintf(
		"【来源：飞书群「%s」（chat_id: `%s`）· 原话题内续聊追问】\n%s\n\n（请直接基于当前上下文与已有群聊记录简明回复，严禁调用外部工具往原群另发消息，当前通道会自动将你的回复实时渲染至原话题卡片。）",
		chatName, ev.ChatID, text,
	)

	promptCtx := core.WithPromptPublicGroup(core.WithPromptRequestID(ctx, rec.ID), true)
	var sendErr error
	if len(savedAttachments) > 0 {
		if ac, ok := s.ctrl.(attachmentController); ok {
			_, sendErr = ac.SendPromptWithAttachments(promptCtx, agt.SessionID, "feishu-self-cmd", prompt, "auto", savedAttachments)
		} else {
			_, sendErr = s.ctrl.SendPromptWithMode(promptCtx, agt.SessionID, "feishu-self-cmd", prompt, "auto")
		}
	} else {
		_, sendErr = s.ctrl.SendPromptWithMode(promptCtx, agt.SessionID, "feishu-self-cmd", prompt, "auto")
	}
	if sendErr != nil {
		s.FailAutoReplyTarget(ctx, agt.SessionID, rec.ID, sendErr.Error())
	}
}

func initialSourceCardPhaseText(isSuper bool) string {
	if isSuper {
		return "正在拉取群聊上下文并调度中枢主脑..."
	}
	return "正在拉取群聊上下文并分析..."
}

func (s *Surface) shouldDeliverSourceAsUser(rec core.AutoDispatchRecord) bool {
	id := strings.ToLower(strings.TrimSpace(rec.ReplyIdentity))
	if id == "user" {
		return true
	}
	if id == "bot" {
		return false
	}
	s.mu.RLock()
	replier := s.sourceThreadReplier
	s.mu.RUnlock()
	if replier == nil || !replier.UserThreadReplyReady() {
		return false
	}
	mode := strings.ToLower(strings.TrimSpace(rec.ReplyMode))
	return mode == "thread_auto" || mode == "thread_confirm"
}

func (s *Surface) sendInitialSourceLiveCard(ctx context.Context, rec core.AutoDispatchRecord) string {
	if !rec.ReplyAsUser || strings.TrimSpace(rec.MessageID) == "" {
		return ""
	}
	// P0-1: thread_confirm MUST NEVER post a public live card before owner approval!
	if strings.EqualFold(strings.TrimSpace(rec.ReplyMode), "thread_confirm") {
		return ""
	}
	// When delivering the final reply under the owner's personal identity, do NOT pop a Bot card
	// in the coworker group (progress streams privately in Owner's Workspace/DM card instead).
	if s.shouldDeliverSourceAsUser(rec) {
		return ""
	}
	im, ok := s.interactive()
	if !ok {
		return ""
	}
	workerName := ""
	modelName := ""
	sessionTitle := rec.Target
	isSuper := false
	if s.ctrl != nil && rec.SessionID != "" {
		if sess, err := s.ctrl.GetSession(ctx, rec.SessionID); err == nil {
			workerName = sess.ActiveWorker.AdapterName
			modelName = sess.ActiveWorker.Model
			isSuper = sess.IsSuper
			if sess.Title != "" {
				sessionTitle = sess.Title
			}
		}
	}
	initTurn := &liveTurnState{
		SessionID:       rec.SessionID,
		SessionTitle:    sessionTitle,
		WorkerName:      workerName,
		ModelName:       modelName,
		PublicMode:      true,
		PublicTraceMode: s.PublicGroupTraceMode(),
		StartedAt:       time.Now(),
		Status:          "running",
		PhaseText:       initialSourceCardPhaseText(isSuper),
	}
	card := buildLiveTurnCard(initTurn)
	replyTarget := strings.TrimSpace(rec.RootMessageID)
	if replyTarget == "" {
		replyTarget = rec.MessageID
	}
	msgID, err := im.ReplyCard(ctx, "bot", replyTarget, card, true)
	if err != nil && replyTarget != rec.MessageID {
		msgID, err = im.ReplyCard(ctx, "bot", rec.MessageID, card, true)
	}
	if err != nil {
		return ""
	}
	return msgID
}

// RegisterAutoReplyTarget registers a per-turn auto-reply target without sending a kickoff workspace card
// (used when NotifyFeishu is off or for fast in-thread group follow-ups).
func (s *Surface) RegisterAutoReplyTarget(ctx context.Context, rec core.AutoDispatchRecord) {
	if rec.SessionID == "" {
		return
	}
	sourceCardMsgID := s.sendInitialSourceLiveCard(ctx, rec)
	s.registerAxonGroupThread(rec, sourceCardMsgID)
	s.mu.Lock()
	s.autoReplyQueue[rec.SessionID] = append(s.autoReplyQueue[rec.SessionID], autoReplyTarget{
		RequestID:       strings.TrimSpace(rec.ID),
		SessionID:       rec.SessionID,
		SourceChatID:    rec.ChatID,
		SourceMessageID: rec.MessageID,
		SourceRootMsgID: rec.RootMessageID,
		SourceCardMsgID: sourceCardMsgID,
		SourceChatName:  rec.ChatName,
		ReplyAsUser:     rec.ReplyAsUser,
		ReplyIdentity:   rec.ReplyIdentity,
		ReplyMode:       rec.ReplyMode,
		ReplyFormat:     rec.ReplyFormat,
		WarningNote:     rec.WarningNote,
		Trigger:         rec.Trigger,
	})
	s.mu.Unlock()
}

// FailAutoReplyTarget pops the matching queued auto-reply target (by requestID when non-empty,
// or latest legacy empty-requestID entry) on dispatch failure and updates any pre-created source
// group card so it never stays stuck in "running" state.
func (s *Surface) FailAutoReplyTarget(ctx context.Context, sessionID, requestID, errMsg string) {
	if sessionID == "" {
		return
	}
	reqID := strings.TrimSpace(requestID)
	var popped *autoReplyTarget
	s.mu.Lock()
	if q := s.autoReplyQueue[sessionID]; len(q) > 0 {
		matchIdx := -1
		if reqID != "" {
			for i := len(q) - 1; i >= 0; i-- {
				if q[i].RequestID == reqID {
					matchIdx = i
					break
				}
			}
		} else {
			for i := len(q) - 1; i >= 0; i-- {
				if q[i].RequestID == "" {
					matchIdx = i
					break
				}
			}
		}
		if matchIdx >= 0 {
			item := q[matchIdx]
			popped = &item
			if len(q) == 1 {
				delete(s.autoReplyQueue, sessionID)
			} else {
				s.autoReplyQueue[sessionID] = append(q[:matchIdx], q[matchIdx+1:]...)
			}
		}
	}
	s.mu.Unlock()
	if popped != nil && popped.SourceCardMsgID != "" {
		if im, ok := s.interactive(); ok {
			title := "Axon"
			if s.ctrl != nil {
				if sess, err := s.ctrl.GetSession(ctx, sessionID); err == nil && sess.Title != "" {
					title = sess.Title
				}
			}
			errTurn := &liveTurnState{
				SessionID:       sessionID,
				SessionTitle:    title,
				PublicMode:      true,
				PublicTraceMode: s.PublicGroupTraceMode(),
				StartedAt:       time.Now(),
				FinishedAt:      time.Now(),
				Status:          "error",
				NoticeText:      "调度失败：" + errMsg,
			}
			_ = im.PatchCard(ctx, popped.SourceCardMsgID, buildLiveTurnCard(errTurn))
		}
	}
}

// UpdateAutoDispatchPhase patches the live in-thread card (either pre-prompt queued or active)
// with transparent context-fetch progress (e.g. "已读取当前话题（18 条消息 · 含 1 张图片），正在分析...").
func (s *Surface) UpdateAutoDispatchPhase(ctx context.Context, sessionID, phaseText string) {
	if sessionID == "" || strings.TrimSpace(phaseText) == "" {
		return
	}
	im, ok := s.interactive()
	if !ok {
		return
	}
	var patchTarget string
	var card map[string]any
	s.mu.Lock()
	traceMode := normalizePublicGroupTraceMode(s.publicGroupTraceMode)
	publicBaseURL := s.publicBaseURL
	if active := s.activeTurns[sessionID]; active != nil && active.Status == "running" {
		active.PhaseText = phaseText
		active.PublicTraceMode = traceMode
		active.PublicBaseURL = publicBaseURL
		active.Dirty = true
		if active.MirrorCardMsgID != "" {
			patchTarget = active.MirrorCardMsgID
			card = buildPublicLiveTurnCard(active)
		} else if active.CardMsgID != "" {
			patchTarget = active.CardMsgID
			card = buildLiveTurnCard(active)
		}
	} else if q := s.autoReplyQueue[sessionID]; len(q) > 0 {
		last := q[len(q)-1]
		if last.SourceCardMsgID != "" {
			patchTarget = last.SourceCardMsgID
			workerName, modelName, title := "", "", "Axon"
			if s.ctrl != nil {
				if sess, err := s.ctrl.GetSession(ctx, sessionID); err == nil {
					workerName = sess.ActiveWorker.AdapterName
					modelName = sess.ActiveWorker.Model
					if sess.Title != "" {
						title = sess.Title
					}
				}
			}
			card = buildLiveTurnCard(&liveTurnState{
				SessionID:       sessionID,
				SessionTitle:    title,
				WorkerName:      workerName,
				ModelName:       modelName,
				PublicMode:      true,
				PublicTraceMode: traceMode,
				StartedAt:       time.Now(),
				Status:          "running",
				PhaseText:       phaseText,
			})
		}
	}
	s.mu.Unlock()
	if patchTarget != "" && card != nil {
		_ = im.PatchCard(ctx, patchTarget, card)
	}
}

// formatDelegationAck builds a concise Feishu confirmation message for an inline preset delegation.
func (s *Surface) formatDelegationAck(ctx context.Context, dlg core.DelegationTask) string {
	if dlg.Status == "deferred" {
		return fmt.Sprintf("⏳ 后台专家 %s 的任务已受理，升级结束后自动执行，请勿重复派发。子会话 `%s`", dlg.PresetName, dlg.ChildSessionID)
	}
	repoSuffix := ""
	if s.ctrl != nil && dlg.ChildSessionID != "" {
		if child, err := s.ctrl.GetSession(ctx, dlg.ChildSessionID); err == nil {
			repo := strings.TrimSpace(child.RepoPath)
			if repo == "" {
				repo = strings.TrimSpace(child.WorktreePath)
			}
			if repo != "" {
				// Use path basename without importing filepath extra if not needed, or standard string trim.
				trimmed := strings.TrimRight(repo, "/")
				if idx := strings.LastIndex(trimmed, "/"); idx >= 0 && idx+1 < len(trimmed) {
					repoSuffix = " · 工作区 `" + trimmed[idx+1:] + "`"
				}
			}
		}
	}
	return fmt.Sprintf("🤖 已携带当前会话上下文，委派后台专家 %s **%s**（引擎 `%s`%s · 子会话 `%s`）并发执行，完成后结果会自动回流。",
		dlg.PresetAvatar, dlg.PresetName, dlg.Worker, repoSuffix, dlg.ChildSessionID)
}

// parseLeadingHint extracts an optional leading engine (`@codex`) or specialist preset (`@review`, `@triage`) hint.
func (s *Surface) parseLeadingHint(text string) (workerName, presetID, cleanText string) {
	w, clean := parseLeadingWorkerHint(text)
	if w != "" {
		return w, "", clean
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || (!strings.HasPrefix(trimmed, "@") && !strings.HasPrefix(trimmed, "/")) {
		return "", "", trimmed
	}
	parts := strings.SplitN(trimmed, " ", 2)
	token := strings.TrimLeft(strings.TrimSpace(parts[0]), "@/")
	if token == "" {
		return "", "", trimmed
	}
	type presetFinder interface {
		GetAgentPreset(idOrAlias string) (core.AgentPreset, error)
	}
	if pf, ok := s.ctrl.(presetFinder); ok {
		if p, err := pf.GetAgentPreset(token); err == nil {
			rest := ""
			if len(parts) > 1 {
				rest = strings.TrimSpace(parts[1])
			}
			return "", p.ID, rest
		}
	}
	return "", "", trimmed
}

// parseLeadingWorkerHint extracts an optional leading engine hint like `@codex ...` or `/agy ...`
// on the first message of a new topic so users can pick an engine inline with zero clicks.
func parseLeadingWorkerHint(text string) (workerName, cleanText string) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", ""
	}
	parts := strings.SplitN(trimmed, " ", 2)
	first := strings.ToLower(strings.TrimSpace(parts[0]))
	aliasMap := map[string]string{
		"@codex":    "codex",
		"/codex":    "codex",
		"@agy":      "agy",
		"/agy":      "agy",
		"@pi":       "pi",
		"/pi":       "pi",
		"@claude":   "claude",
		"/claude":   "claude",
		"@deepseek": "deepseek",
		"/deepseek": "deepseek",
		"@dsh":      "deepseek",
		"/dsh":      "deepseek",
	}
	if w, ok := aliasMap[first]; ok {
		if len(parts) > 1 {
			return w, strings.TrimSpace(parts[1])
		}
		return w, ""
	}
	return "", trimmed
}
