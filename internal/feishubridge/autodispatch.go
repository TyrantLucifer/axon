package feishubridge

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
	feishuIngestor "github.com/TyrantLucifer/axon/internal/ingestor/feishu"
)

// runGlobalSelfCommandWatcher polls Feishu's user-scoped global message search
// (`POST /open-apis/search/v2/message` with empty query + from_ids=owner, 1 lightweight call per 3s)
// across ALL Feishu groups — completely independent of the Watchlist — so `/a` and `/super` work
// in every Feishu group without needing a keyword like "axon". Already-seen message IDs are skipped
// before calling GetMessageByID so steady-state polls make zero extra hydration calls.
func (b *Bridge) runGlobalSelfCommandWatcher(ctx context.Context) {
	startedAt := time.Now().UTC()
	seenMsgIDs := make(map[string]time.Time)
	failedHydrates := make(map[string]int)

	pruneSeen := func(now time.Time) {
		if len(seenMsgIDs) <= 800 {
			return
		}
		cutoff := now.Add(-30 * time.Minute)
		for id, ts := range seenMsgIDs {
			if ts.Before(cutoff) {
				delete(seenMsgIDs, id)
				delete(failedHydrates, id)
			}
		}
	}

	poll := func() time.Duration {
		st := b.client.GetAuthAndBotStatus(ctx)
		if !st.UserReady {
			b.mu.Lock()
			b.globalSearchStatus = "user_not_ready"
			b.globalSearchHint = "完成飞书个人 OAuth 授权后，即可解锁全飞书任意群发送 /a 与 /super 直接触发（不限白名单）"
			b.mu.Unlock()
			return 30 * time.Second
		}
		ownerID := strings.TrimSpace(st.UserOpenID)
		if ownerID == "" {
			ownerID, _ = b.resolveOwnerIdentity(ctx)
		}
		if ownerID == "" {
			return 30 * time.Second
		}

		now := time.Now().UTC()
		since := now.Add(-5 * time.Minute)
		if startedAt.After(since) {
			since = startedAt
		}
		msgIDs, err := b.client.SearchMyRecentMessageIDs(ctx, ownerID, "", since, 10)
		if err != nil {
			if errors.Is(err, lark.ErrSearchScopeMissing) {
				b.mu.Lock()
				b.globalSearchStatus = "missing_scope"
				b.globalSearchHint = "当前授权缺少 search:message 权限：点击上方「更换 / 配置机器人 → 为当前应用扫码补开权限」并重新完成一次个人 OAuth 授权，即可解锁全飞书任意群 /a 与 /super"
				b.mu.Unlock()
				return 5 * time.Minute
			}
			log.Printf("warning: feishu global /a search poll failed: %v", err)
			if strings.Contains(strings.ToLower(err.Error()), "429") || strings.Contains(strings.ToLower(err.Error()), "limit") {
				return 20 * time.Second
			}
			return 15 * time.Second
		}

		b.mu.Lock()
		b.globalSearchStatus = "ready"
		b.globalSearchHint = "已解锁全飞书任意群 /a 与 /super 全局捕捉（每 3 秒 1 次轻量检索，群内有机器人时 0.1 秒实时直达）"
		b.mu.Unlock()

		pruneSeen(now)
		for _, mid := range msgIDs {
			mid = strings.TrimSpace(mid)
			if mid == "" {
				continue
			}
			if _, seen := seenMsgIDs[mid]; seen {
				continue
			}

			m, gErr := b.client.GetMessageByID(ctx, "user", mid)
			if gErr != nil {
				// Retry transient GetMessageByID failures up to 3 times before giving up;
				// permanently deleted/recalled messages are marked seen immediately.
				lowErr := strings.ToLower(gErr.Error())
				if strings.Contains(lowErr, "deleted") || strings.Contains(lowErr, "recalled") || strings.Contains(lowErr, "empty") {
					seenMsgIDs[mid] = now
					delete(failedHydrates, mid)
				} else {
					failedHydrates[mid]++
					if failedHydrates[mid] >= 3 {
						seenMsgIDs[mid] = now
						delete(failedHydrates, mid)
					}
				}
				continue
			}
			seenMsgIDs[mid] = now
			delete(failedHydrates, mid)
			if m.MessageID == "" || m.ChatID == "" || (strings.TrimSpace(m.Content) == "" && len(m.Attachments) == 0) {
				continue
			}
			if b.isOwnWorkspaceChat(ctx, m.ChatID) {
				continue
			}
			createdAt := parseCreateTimeMs(m.CreateTime)
			if !createdAt.IsZero() && createdAt.Before(startedAt.Add(-2*time.Second)) {
				continue
			}
			sig := core.Signal{
				ID:      "feishu:" + m.MessageID,
				Source:  "feishu_global_search",
				Zone:    b.cfg.Daemon.DefaultZone,
				ChatID:  m.ChatID,
				Sender:  st.UserName,
				Content: m.Content,
				Metadata: map[string]string{
					"message_id":      m.MessageID,
					"root_message_id": m.RootID,
					"parent_id":       m.ParentID,
					"thread_id":       m.ThreadID,
					"msg_type":        m.MsgType,
					"chat_name":       m.ChatName,
					"sender_type":     "user",
					"sender_id":       ownerID,
				},
				CreatedAt: createdAt,
			}
			_ = b.tryHandleSelfCommandWithAtts(ctx, sig, 10*time.Minute, m.Attachments)
		}
		return 3 * time.Second
	}

	// Small initial delay so startup finishes cleanly.
	select {
	case <-ctx.Done():
		return
	case <-time.After(3 * time.Second):
	}
	for {
		wait := poll()
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (b *Bridge) handlePolledSignal(ctx context.Context, sig core.Signal, _ bool) error {
	isBackfill := sig.Metadata["startup_backfill"] == "true"

	// 1. Live owner self-command recognition (e.g. "/super ...", "/review ...", "/triage", "/codex ...").
	if !isBackfill && b.tryHandleSelfCommand(ctx, sig, 15*time.Minute) {
		return nil
	}

	// 2. Standard triage into Inbox.
	triage := b.buildTriageEngine(ctx)
	item, keep := triage.Evaluate(ctx, sig)
	if !keep {
		return nil
	}
	_ = b.mgr.RecordInboxItem(ctx, item)

	// Never push DM notifications or auto-dispatch during startup backfill.
	if isBackfill {
		return nil
	}

	b.mu.Lock()
	adCfg := feishuIngestor.NormalizeAutoDispatchConfig(b.cfg.Feishu.UserIngestor.AutoDispatch)
	surf := b.botSurface
	b.mu.Unlock()

	isFresh := sig.CreatedAt.IsZero() || time.Since(sig.CreatedAt) <= 15*time.Minute

	// 3. Autonomous on-call auto-dispatch for matching P0/P1 alerts.
	if isFresh && feishuIngestor.MatchesAutoAlertRule(adCfg, item) && b.autoGuard != nil {
		msgID := strings.TrimSpace(sig.Metadata["message_id"])
		if allowed, reason := b.autoGuard.TryAcquire(msgID, adCfg.MaxPerHour, time.Now().UTC()); allowed {
			chatName := strings.TrimSpace(sig.Metadata["chat_name"])
			if chatName == "" {
				chatName = sig.ChatID
			}
			// When routing to SuperBrain (and NOT during an upgrade drain, where alerts must be durably
			// deferred immediately into SQLite), coalesce bursts over a 25s micro-batch window so the
			// brain inspects all incoming alerts together and decides what to merge vs split.
			targetSpec := strings.TrimSpace(adCfg.AutoAlertTarget)
			if (targetSpec == "" || strings.EqualFold(targetSpec, "super")) && b.alertCoalescer != nil && (b.mgr == nil || !b.mgr.IsDraining()) {
				b.mu.Lock()
				if b.alertChatNames == nil {
					b.alertChatNames = make(map[string]string)
				}
				b.alertChatNames[sig.ChatID] = chatName
				b.mu.Unlock()
				cItem := CoalescedAlertItem{
					InboxID:   item.ID,
					MessageID: msgID,
					Title:     item.Title,
					Level:     string(item.Level),
					CreatedAt: item.CreatedAt,
					Summary:   item.Summary,
				}
				if b.alertCoalescer.Add(sig.ChatID, cItem) {
					log.Printf("feishu auto-alert buffered for super micro-batch: level=%s chat=%q msg=%s", item.Level, chatName, msgID)
					return nil
				}
			}
			recentCtx := b.fetchRecentGroupContext(ctx, sig.ChatID, msgID, 3)
			prompt := buildAutoAlertPrompt(chatName, item, recentCtx)
			title := fmt.Sprintf("[自动值班·%s] %s", item.Level, trimSnippet(item.Title, 38))
			reqID := fmt.Sprintf("ad_%d", time.Now().UnixNano())
			alertCtx := core.WithPromptPublicGroup(core.WithPromptRequestID(ctx, reqID), false)
			sessID, targetLabel, err := b.dispatchToTarget(alertCtx, adCfg.AutoAlertTarget, title, prompt, "feishu-auto-alert")
			deferred := errors.Is(err, core.ErrDeferredForUpgrade) && sessID != ""
			if err != nil && !deferred {
				log.Printf("warning: feishu auto-alert dispatch failed (msg=%s target=%s): %v", msgID, adCfg.AutoAlertTarget, err)
			} else {
				_ = b.mgr.LinkInboxSession(ctx, item.ID, sessID)
				rec := core.AutoDispatchRecord{
					ID:        reqID,
					Kind:      "auto_alert",
					ChatID:    sig.ChatID,
					ChatName:  chatName,
					MessageID: msgID,
					Trigger:   string(item.Level),
					Target:    targetLabel,
					SessionID: sessID,
					Snippet:   trimSnippet(item.Title+"\n"+item.Summary, 240),
					CreatedAt: time.Now().UTC(),
				}
				b.autoGuard.Record(rec)
				if deferred {
					log.Printf("feishu auto-alert deferred for upgrade: level=%s chat=%q target=%s session=%s", item.Level, chatName, targetLabel, sessID)
				} else {
					log.Printf("feishu auto-alert dispatched: level=%s chat=%q target=%s session=%s", item.Level, chatName, targetLabel, sessID)
				}
				if adCfg.NotifyFeishu && surf != nil {
					_ = surf.NotifyAutoDispatch(ctx, rec)
				}
				return nil
			}
		} else {
			log.Printf("feishu auto-alert skipped (%s): msg=%s chat=%s", reason, msgID, sig.ChatID)
		}
	}

	if surf != nil && (item.Level == core.TriageP0 || item.Level == core.TriageP1) {
		notifyItem := item
		// Give the fast Utility LLM up to 8s to refine title & summary before pushing to Feishu DM.
		if b.mgr.GetUtilityConfig().AutoSummarize {
			sumCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			if refined, sErr := b.mgr.SummarizeInboxItem(sumCtx, item.ID, false); sErr == nil {
				notifyItem = refined
			}
			cancel()
		}
		_ = surf.NotifyInbox(ctx, notifyItem)
	}
	return nil
}

// handleBotSelfCommand intercepts owner slash commands (/axon, /axon!, /super, /review, etc.)
// arriving directly over the Feishu Bot WebSocket in non-workspace groups (~0.1s latency, bypassing
// the 15-30s Feishu search index lag and preventing DM session hijacking).
func (b *Bridge) handleBotSelfCommand(ctx context.Context, ev lark.MessageEvent) bool {
	if strings.TrimSpace(ev.Content) == "" || strings.TrimSpace(ev.ChatID) == "" {
		return false
	}
	// Codex #7: require an exact, non-empty OwnerOpenID match and never inject ownerName synthetically.
	ownerID, _ := b.resolveOwnerIdentity(ctx)
	ownerID = strings.TrimSpace(ownerID)
	senderID := strings.TrimSpace(ev.SenderID)
	if ownerID == "" || senderID == "" || senderID != ownerID {
		return false
	}
	if b.isOwnWorkspaceChat(ctx, ev.ChatID) {
		return false
	}
	chatName := ev.ChatID
	if info, err := b.client.GetChatInfo(ctx, ev.ChatID); err == nil && strings.TrimSpace(info.Name) != "" {
		chatName = strings.TrimSpace(info.Name)
	}
	sig := core.Signal{
		ID:      "feishu:" + ev.MessageID,
		Source:  "feishu_bot_ws",
		Zone:    b.cfg.Daemon.DefaultZone,
		ChatID:  ev.ChatID,
		Sender:  "",
		Content: ev.Content,
		Metadata: map[string]string{
			"message_id":      ev.MessageID,
			"root_message_id": ev.RootID,
			"parent_id":       ev.ParentID,
			"thread_id":       ev.ThreadID,
			"msg_type":        ev.MessageType,
			"chat_name":       chatName,
			"sender_type":     "user",
			"sender_id":       senderID,
			"bot_in_chat":     "true",
		},
		CreatedAt: parseCreateTimeMs(ev.CreateTime),
	}
	return b.tryHandleSelfCommandWithAtts(ctx, sig, 10*time.Minute, ev.Attachments)
}

// handleBotGroupFollowup handles multi-turn follow-ups inside a bound group `/axon` thread
// (owner direct reply in a top-level `/axon` topic, or `@Axon` / quote-replying Axon's card in an existing thread).
// It pulls incremental new thread messages + any new images since the previous turn so the agent never misses recent replies!
func (b *Bridge) handleBotGroupFollowup(ctx context.Context, ev lark.MessageEvent, sessID, chatName, rootID string, lastSeenMs int64) {
	text := strings.TrimSpace(ev.Content)
	if (text == "" && len(ev.Attachments) == 0) || sessID == "" {
		return
	}
	b.mu.Lock()
	surf := b.botSurface
	b.mu.Unlock()

	ownerID, ownerName := b.resolveOwnerIdentity(ctx)
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" || strings.TrimSpace(ev.SenderID) != ownerID {
		return
	}
	if rootID == "" {
		rootID = ev.RootID
	}
	if rootID == "" {
		rootID = ev.MessageID
	}
	if chatName == "" {
		chatName = ev.ChatID
	}

	// Ensure the target session still exists; if deleted, recreate a clean isolated session for this thread.
	if _, err := b.mgr.GetSession(ctx, sessID); err != nil {
		if created, cErr := b.createGroupThreadSession(ctx, chatName, text); cErr == nil {
			sessID = created.ID
			lastSeenMs = 0
		} else {
			return
		}
	}

	// Unified inline `@<preset> [task]` / `/delegate @<preset>` inside a bound group thread:
	// pull incremental thread messages + images and delegate cleanly without popping a stale parent card.
	if dir, isDir := core.ParseInlinePresetDirective(text); dir.Escaped {
		text = dir.CleanText
	} else if isDir {
		shouldDelegate := dir.Kind == "delegate"
		if !shouldDelegate {
			if _, pErr := b.mgr.GetAgentPreset(dir.Target); pErr == nil {
				shouldDelegate = true
			}
		}
		if shouldDelegate {
			bundle := b.buildFeishuContextBundle(ctx, feishuContextReq{
				ChatID:             ev.ChatID,
				ChatName:           chatName,
				MessageID:          ev.MessageID,
				RootID:             rootID,
				ParentID:           ev.ParentID,
				ThreadID:           ev.ThreadID,
				Task:               text,
				OwnerOpenID:        ownerID,
				OwnerName:          ownerName,
				MaxChatMessages:    feishuIngestor.ResolveContextMessageLimit(text),
				SinceCreateMs:      lastSeenMs,
				TriggerAttachments: ev.Attachments,
			})
			savedAtts := b.downloadAndSaveFeishuImages(ctx, sessID, bundle.ImageRefs)
			extraCtx := ""
			if len(bundle.Lines) > 0 {
				extraCtx = fmt.Sprintf("飞书群「%s」当前话题增量消息：\n%s", chatName, strings.Join(bundle.Lines, "\n"))
			}
			dlg, handled, _, dErr := b.mgr.TryInlinePresetDelegate(ctx, sessID, "feishu-group-followup", text, savedAtts, extraCtx)
			if handled {
				if dErr != nil {
					_, _ = b.client.ReplyText(ctx, "bot", rootID, "委派失败："+dErr.Error(), true)
					return
				}
				ack := fmt.Sprintf("🤖 已携带当前话题上下文，委派后台专家 %s **%s**（引擎 `%s` · 子会话 `%s`）并发执行，完成后结果会自动回流。",
					dlg.PresetAvatar, dlg.PresetName, dlg.Worker, dlg.ChildSessionID)
				if dlg.Status == "deferred" {
					ack = fmt.Sprintf("⏳ 后台专家 %s 的任务已受理，升级结束后自动执行（子会话 `%s`）。", dlg.PresetName, dlg.ChildSessionID)
				}
				_, _ = b.client.ReplyText(ctx, "bot", rootID, ack, true)
				if surf != nil && bundle.LatestCreateMs > 0 {
					surf.UpdateAxonGroupThreadCursor(rootID, ev.ThreadID, bundle.LatestCreateMs)
				}
				return
			}
		}
	}

	// Immediately pop a clean public live card in-thread (~0.1s) for Bot-card threads (`@Axon`),
	// or stay on personal identity for `/a` threads; never echo private SuperBrain replies into a shared group.
	b.mu.Lock()
	adCfg := feishuIngestor.NormalizeAutoDispatchConfig(b.cfg.Feishu.UserIngestor.AutoDispatch)
	b.mu.Unlock()
	replyAsUser := !b.isExcludedOutboundChat(ev.ChatID)
	replyIdentity := strings.ToLower(strings.TrimSpace(adCfg.SelfCommandReplyIdentity))
	replyMode := ""
	if ev.MentionsBot {
		// Explicit `@Axon` follow-up ALWAYS stays on the button-free privacy Bot card.
		replyIdentity = "bot"
		replyMode = "thread_auto"
	} else if replyAsUser && replyIdentity == "user" {
		replyMode = "thread_auto"
	}
	if sess, sErr := b.mgr.GetSession(ctx, sessID); sErr == nil && sess.IsSuper {
		replyAsUser = false
		replyMode = "private"
	}
	recID := fmt.Sprintf("followup_%d", time.Now().UnixNano())
	if surf != nil {
		surf.RegisterAutoReplyTarget(ctx, core.AutoDispatchRecord{
			ID:            recID,
			Kind:          "self_command",
			ChatID:        ev.ChatID,
			ChatName:      chatName,
			MessageID:     ev.MessageID,
			RootMessageID: rootID,
			ThreadID:      ev.ThreadID,
			Trigger:       "话题追问",
			Target:        fmt.Sprintf("群话题 · %s", trimSnippet(chatName, 18)),
			SessionID:     sessID,
			Snippet:       trimSnippet(text, 200),
			ReplyAsUser:   replyAsUser,
			ReplyIdentity: replyIdentity,
			ReplyMode:     replyMode,
			CreatedAt:     time.Now().UTC(),
		})
	}

	bundle := b.buildFeishuContextBundle(ctx, feishuContextReq{
		ChatID:             ev.ChatID,
		ChatName:           chatName,
		MessageID:          ev.MessageID,
		RootID:             rootID,
		ParentID:           ev.ParentID,
		ThreadID:           ev.ThreadID,
		Task:               text,
		OwnerOpenID:        ownerID,
		OwnerName:          ownerName,
		MaxChatMessages:    feishuIngestor.ResolveContextMessageLimit(text),
		SinceCreateMs:      lastSeenMs,
		TriggerAttachments: ev.Attachments,
	})
	savedAtts := b.downloadAndSaveFeishuImages(ctx, sessID, bundle.ImageRefs)

	if surf != nil {
		phase := "正在结合话题上下文思考..."
		if bundle.MessageCount > 0 || len(savedAtts) > 0 {
			imgHint := ""
			if len(savedAtts) > 0 {
				imgHint = fmt.Sprintf(" · 含 %d 张图片", len(savedAtts))
			}
			phase = fmt.Sprintf("已同步%s（%d 条%s），正在分析...", bundle.ScopeLabel, bundle.MessageCount, imgHint)
		}
		surf.UpdateAutoDispatchPhase(ctx, sessID, phase)
	}

	isSuper := false
	if sess, err := b.mgr.GetSession(ctx, sessID); err == nil {
		isSuper = sess.IsSuper
	}
	prompt := buildUnifiedGroupPrompt(ev.ChatID, chatName, "话题追问", text, bundle, isSuper, true, !replyAsUser)
	promptCtx := core.WithPromptPublicGroup(core.WithPromptRequestID(ctx, recID), !isSuper)
	if _, err := b.mgr.SendPromptWithAttachments(promptCtx, sessID, "feishu-self-cmd", prompt, "auto", savedAtts); err != nil {
		log.Printf("warning: feishu group follow-up dispatch failed (sess=%s): %v", sessID, err)
		if surf != nil {
			surf.FailAutoReplyTarget(ctx, sessID, recID, err.Error())
		}
		return
	}
	if surf != nil {
		surf.UpdateAxonGroupThreadCursor(rootID, ev.ThreadID, bundle.LatestCreateMs)
	}
}

func (b *Bridge) createGroupThreadSession(ctx context.Context, chatName, task string) (core.Session, error) {
	routing := b.mgr.GetSuperRoutingConfig()
	title := fmt.Sprintf("[群·%s] %s", trimSnippet(chatName, 14), trimSnippet(task, 28))
	return b.mgr.CreateSessionWithOptions(ctx, core.CreateSessionOptions{
		Title:         title,
		WorkerName:    routing.BrainWorker,
		Model:         routing.BrainModel,
		ThinkingLevel: routing.BrainThinking,
	})
}

func (b *Bridge) tryHandleSelfCommand(ctx context.Context, sig core.Signal, maxAge time.Duration) bool {
	return b.tryHandleSelfCommandWithAtts(ctx, sig, maxAge, nil)
}

func (b *Bridge) tryHandleSelfCommandWithAtts(ctx context.Context, sig core.Signal, maxAge time.Duration, triggerAtts []lark.MessageAttachment) bool {
	if b.autoGuard == nil {
		return false
	}
	if !sig.CreatedAt.IsZero() && maxAge > 0 && time.Since(sig.CreatedAt) > maxAge {
		return false
	}
	b.mu.Lock()
	adCfg := feishuIngestor.NormalizeAutoDispatchConfig(b.cfg.Feishu.UserIngestor.AutoDispatch)
	surf := b.botSurface
	b.mu.Unlock()
	if !adCfg.SelfCommandEnabled {
		return false
	}

	ownerID, ownerName := b.resolveOwnerIdentity(ctx)
	ownerID = strings.TrimSpace(ownerID)
	sigSenderID := strings.TrimSpace(sig.Metadata["sender_id"])
	verifiedOwner := false
	if sig.Source == "feishu_bot_ws" || sigSenderID != "" {
		if ownerID == "" || sigSenderID == "" || sigSenderID != ownerID {
			return false
		}
		verifiedOwner = true
	} else if !feishuIngestor.IsOwnerSignal(sig, ownerID, ownerName) {
		return false
	}

	msgID := strings.TrimSpace(sig.Metadata["message_id"])
	if b.isOutboundEcho(sig.ChatID, msgID, sig.Content) {
		log.Printf("feishu self-command suppressed outbound echo: chat=%s msg=%s", sig.ChatID, msgID)
		return true
	}

	// Reserve `/a?` / `/a？` strictly for private SuperBrain dispatch so commands like
	// `/a? todo ...` or `/a? summary ...` are never intercepted by the Command Kernel first.
	if !isPrivateSuperShorthand(sig.Content) && b.tryHandleGroupKernelCommand(ctx, sig, ownerID, ownerName, verifiedOwner, triggerAtts) {
		return true
	}

	presets, _ := b.mgr.ListAgentPresets()
	workerInfos := b.mgr.ListWorkers()
	workerNames := make([]string, 0, len(workerInfos))
	for _, w := range workerInfos {
		workerNames = append(workerNames, w.Name)
	}
	cmd, ok := feishuIngestor.ParseSelfCommand(sig.Content, presets, workerNames)
	if !ok {
		return false
	}

	allowed, reason := b.autoGuard.TryAcquire(msgID, adCfg.MaxPerHour, time.Now().UTC())
	if !allowed {
		if reason == "rate_limited" {
			log.Printf("feishu self-command rate-limited: cmd=%s msg=%s", cmd.Command, msgID)
		}
		return true
	}

	chatName := strings.TrimSpace(sig.Metadata["chat_name"])
	if chatName == "" {
		chatName = sig.ChatID
	}
	ctxLimit := feishuIngestor.ResolveContextMessageLimit(cmd.Task)

	runDispatch := func(workCtx context.Context) {
		// Lightweight Todo capture path (`/axon todo ...`, `/axon 待办 ...`, `/todo ...`):
		// Grab thread/reply context from the group message, run LLM judge to structure into personal todos,
		// and deliver a private confirmation card to Owner DM without launching any coding agent or spamming the group.
		if cmd.TargetKind == "todo" {
			rootID := strings.TrimSpace(sig.Metadata["root_message_id"])
			parentID := strings.TrimSpace(sig.Metadata["parent_id"])
			threadID := strings.TrimSpace(sig.Metadata["thread_id"])
			if msgID != "" && rootID == "" && threadID == "" && parentID == "" {
				if orig, mErr := b.client.GetMessageByID(workCtx, "user", msgID); mErr == nil {
					rootID = strings.TrimSpace(orig.RootID)
					parentID = strings.TrimSpace(orig.ParentID)
					threadID = strings.TrimSpace(orig.ThreadID)
				}
			}
			bundle := b.buildFeishuContextBundle(workCtx, feishuContextReq{
				ChatID:             sig.ChatID,
				ChatName:           chatName,
				MessageID:          msgID,
				RootID:             rootID,
				ParentID:           parentID,
				ThreadID:           threadID,
				Task:               cmd.Task,
				OwnerOpenID:        ownerID,
				OwnerName:          ownerName,
				MaxChatMessages:    12,
				TriggerAttachments: triggerAtts,
			})
			var ctxParts []string
			if strings.TrimSpace(bundle.QuotedLine) != "" {
				ctxParts = append(ctxParts, "引用消息："+strings.TrimSpace(bundle.QuotedLine))
			}
			if len(bundle.Lines) > 0 {
				ctxParts = append(ctxParts, strings.Join(bundle.Lines, "\n"))
			}
			if len(ctxParts) == 0 && len(bundle.BackgroundLines) > 0 {
				ctxParts = append(ctxParts, strings.Join(bundle.BackgroundLines, "\n"))
			}
			sourceLabel := "飞书 · " + chatName
			created, tErr := b.mgr.ExtractAndCreateTodos(workCtx, core.TodoExtractRequest{
				Text:        cmd.Task,
				Context:     strings.Join(ctxParts, "\n"),
				SourceType:  "feishu",
				SourceRef:   sig.ChatID + ":" + msgID,
				SourceLabel: sourceLabel,
			})
			if tErr != nil {
				log.Printf("warning: feishu /axon todo extract failed (chat=%s msg=%s): %v", sig.ChatID, msgID, tErr)
				return
			}
			log.Printf("feishu /axon todo created %d item(s) from chat=%q", len(created), chatName)
			if surf != nil {
				_ = surf.NotifyTodosCreated(workCtx, created, sourceLabel)
			}
			return
		}

		targetSpec := "thread_session"
		switch cmd.TargetKind {
		case "super":
			targetSpec = "super"
		case "preset":
			targetSpec = "preset:" + cmd.TargetID
		case "worker":
			targetSpec = "worker:" + cmd.TargetID
		}

		replyAsUser := adCfg.SelfCommandReplyInThread
		replyIdentity := strings.ToLower(strings.TrimSpace(adCfg.SelfCommandReplyIdentity))
		replyMode := ""
		if replyAsUser {
			replyMode = "thread_auto"
		}
		if sig.Metadata["bot_in_chat"] == "true" {
			// When the user explicitly invited Axon Bot into this group, default to live in-thread card reply
			// unless they explicitly passed `--private` or requested personal user identity.
			replyAsUser = true
		}
		if cmd.ReplyOverride == "thread" {
			replyAsUser = true
			replyMode = "thread_auto"
		} else if cmd.ReplyOverride == "private" {
			replyAsUser = false
			replyMode = "private"
		}
		if cmd.ReplyIdentity != "" && cmd.ReplyOverride != "private" {
			replyIdentity = cmd.ReplyIdentity
			if replyIdentity == "user" && replyMode == "" {
				replyMode = "thread_auto"
			}
		}
		if cmd.ReplyFormat == "card" && cmd.ReplyIdentity == "" && sig.Metadata["bot_in_chat"] == "true" && replyAsUser {
			replyIdentity = "bot"
		}
		if cmd.ConfirmReply && cmd.ReplyOverride != "private" {
			replyAsUser = true
			replyMode = "thread_confirm"
		}
		// Codex P0-2: Never echo private SuperBrain context directly into a shared coworker group.
		// Always route `/super` replies privately to the owner's Workspace/DM.
		if targetSpec == "super" && !b.isOwnWorkspaceChat(workCtx, sig.ChatID) {
			replyAsUser = false
			replyMode = "private"
		}
		// Hard safety rail: exclude_chats blacklisted groups NEVER receive auto-replies.
		if b.isExcludedOutboundChat(sig.ChatID) {
			replyAsUser = false
			replyMode = "private"
		}
		warningNote := ""
		if cmd.UnknownFlag != "" {
			replyAsUser = false
			replyMode = "private"
			warningNote = fmt.Sprintf("⚠️ 检测到未识别参数 `%s`，为防误发已自动降级为私密模式（仅你可见）；支持 `-p`/`--private` 私密、`-t`/`--text` 富文本、`-c`/`--card` 卡片。", cmd.UnknownFlag)
		}

		rootID := strings.TrimSpace(sig.Metadata["root_message_id"])
		parentID := strings.TrimSpace(sig.Metadata["parent_id"])
		threadID := strings.TrimSpace(sig.Metadata["thread_id"])
		atts := append([]lark.MessageAttachment(nil), triggerAtts...)

		// For non-bot groups discovered via search/v2/message, discover thread_id/root_id/parent_id up-front
		// so we accurately know which thread we're in and whether to reuse an existing isolated thread session!
		if msgID != "" && rootID == "" && threadID == "" && parentID == "" {
			if orig, mErr := b.client.GetMessageByID(workCtx, "user", msgID); mErr == nil {
				rootID = strings.TrimSpace(orig.RootID)
				parentID = strings.TrimSpace(orig.ParentID)
				threadID = strings.TrimSpace(orig.ThreadID)
				if len(atts) == 0 && len(orig.Attachments) > 0 {
					atts = append(atts, orig.Attachments...)
				}
			}
		}

		// Quote-target thread anchoring: when the owner quotes/replies to a colleague's message M
		// (`parentID != ""`) from the main chat timeline (`rootID == ""`), anchor the thread reply
		// directly under M so the answer opens a clean thread on the original message instead of
		// replying under the trigger command itself.
		replyAnchorRootID := rootID
		if replyAnchorRootID == "" && parentID != "" {
			replyAnchorRootID = parentID
		}

		// Best-effort 👀 reaction feedback on the trigger message when replying as user identity
		// (gives immediate ~0.1s acknowledgment without posting noisy placeholder messages in coworker groups).
		if replyAsUser && replyIdentity == "user" && msgID != "" {
			b.addTriggerReaction(workCtx, msgID)
		}

		// Resolve or create the target session BEFORE fetching thread messages & images so ALL targets
		// (/a, /claude, /codex, /pi, /gemini, /review, /triage, /super, and /a @<target>) pop a 0.1s live card!
		var (
			sessID      string
			targetLabel string
			reused      bool
			lastSeenMs  int64
			preNotified bool
		)
		title := fmt.Sprintf("[群·%s] %s", trimSnippet(chatName, 14), trimSnippet(cmd.Task, 28))
		switch {
		case targetSpec == "thread_session":
			if surf != nil && (rootID != "" || threadID != "") {
				if existingID, cursorMs, found := surf.LookupAxonGroupThread(rootID, threadID); found {
					if existingSess, gErr := b.mgr.GetSession(workCtx, existingID); gErr == nil && !existingSess.IsSuper {
						sessID = existingID
						lastSeenMs = cursorMs
						reused = true
					}
				}
			}
			if sessID == "" {
				created, cErr := b.createGroupThreadSession(workCtx, chatName, cmd.Task)
				if cErr != nil {
					log.Printf("warning: create group thread session failed: %v", cErr)
					return
				}
				sessID = created.ID
			}
			targetLabel = fmt.Sprintf("群话题 · %s", trimSnippet(chatName, 18))

		case targetSpec == "super":
			superSess, sErr := b.mgr.GetOrCreateSuperSession(workCtx)
			if sErr != nil {
				log.Printf("warning: get super session failed: %v", sErr)
				return
			}
			sessID = superSess.ID
			targetLabel = "中枢主脑 · Axon Core"

		case strings.HasPrefix(strings.ToLower(targetSpec), "worker:"):
			workerName := strings.TrimSpace(targetSpec[len("worker:"):])
			created, cErr := b.mgr.CreateSessionWithOptions(workCtx, core.CreateSessionOptions{
				Title:      title,
				WorkerName: workerName,
			})
			if cErr != nil {
				log.Printf("warning: create worker session (%s) failed: %v", workerName, cErr)
				return
			}
			sessID = created.ID
			targetLabel = "引擎 · " + created.ActiveWorker.AdapterName

		case strings.HasPrefix(strings.ToLower(targetSpec), "preset:"):
			presetID := strings.TrimSpace(targetSpec[len("preset:"):])
			created, cErr := b.mgr.CreateSessionWithOptions(workCtx, core.CreateSessionOptions{
				Title:         title,
				AgentPresetID: presetID,
			})
			if cErr != nil {
				log.Printf("warning: create preset session (%s) failed: %v", presetID, cErr)
				return
			}
			sessID = created.ID
			targetLabel = "专家 · " + presetID
			if p, pErr := b.mgr.GetAgentPreset(presetID); pErr == nil {
				targetLabel = strings.TrimSpace(p.Avatar + " " + p.Name)
			}
		}

		rec := core.AutoDispatchRecord{
			ID:            fmt.Sprintf("ad_%d", time.Now().UnixNano()),
			Kind:          "self_command",
			ChatID:        sig.ChatID,
			ChatName:      chatName,
			MessageID:     msgID,
			RootMessageID: replyAnchorRootID,
			ThreadID:      threadID,
			Trigger:       cmd.Command,
			Target:        targetLabel,
			SessionID:     sessID,
			Snippet:       trimSnippet(cmd.Task, 220),
			ReplyAsUser:   replyAsUser,
			ReplyIdentity: replyIdentity,
			ReplyMode:     replyMode,
			ReplyFormat:   cmd.ReplyFormat,
			WarningNote:   warningNote,
			CreatedAt:     time.Now().UTC(),
		}

		// Immediately pop the live in-thread / workspace card BEFORE fetching thread messages & images!
		if sessID != "" && surf != nil {
			if adCfg.NotifyFeishu && !reused {
				_ = surf.NotifyAutoDispatch(workCtx, rec)
			} else {
				surf.RegisterAutoReplyTarget(workCtx, rec)
			}
			preNotified = true
		}

		// Pull accurate thread / quoted / group context + image references!
		sinceCursor := int64(0)
		if reused && ctxLimit <= 50 {
			sinceCursor = lastSeenMs
		}
		bundle := b.buildFeishuContextBundle(workCtx, feishuContextReq{
			ChatID:             sig.ChatID,
			ChatName:           chatName,
			MessageID:          msgID,
			RootID:             rootID,
			ParentID:           parentID,
			ThreadID:           threadID,
			Task:               cmd.Task,
			OwnerOpenID:        ownerID,
			OwnerName:          ownerName,
			MaxChatMessages:    ctxLimit,
			SinceCreateMs:      sinceCursor,
			TriggerAttachments: atts,
		})

		prompt := buildUnifiedGroupPrompt(sig.ChatID, chatName, cmd.Command, cmd.Task, bundle, targetSpec == "super", reused && sinceCursor > 0, !replyAsUser)

		savedAtts := b.downloadAndSaveFeishuImages(workCtx, sessID, bundle.ImageRefs)
		if surf != nil {
			imgHint := ""
			if len(savedAtts) > 0 {
				imgHint = fmt.Sprintf(" · 含 %d 张图片", len(savedAtts))
			}
			phase := fmt.Sprintf("已读取%s（%d 条消息%s），正在分析...", bundle.ScopeLabel, bundle.MessageCount, imgHint)
			surf.UpdateAutoDispatchPhase(workCtx, sessID, phase)
		}
		promptCtx := core.WithPromptPublicGroup(core.WithPromptRequestID(workCtx, rec.ID), replyAsUser && targetSpec != "super")
		if _, err := b.mgr.SendPromptWithAttachments(promptCtx, sessID, "feishu-self-cmd", prompt, "auto", savedAtts); err != nil {
			log.Printf("warning: feishu self-command send prompt failed (cmd=%s sess=%s): %v", cmd.Command, sessID, err)
			b.clearTriggerReaction(workCtx, msgID)
			if preNotified && surf != nil {
				surf.FailAutoReplyTarget(workCtx, sessID, rec.ID, err.Error())
			}
			return
		}

		if surf != nil && (bundle.RootID != "" || bundle.ThreadID != "" || msgID != "") {
			cursorRoot := bundle.RootID
			if cursorRoot == "" {
				cursorRoot = msgID
			}
			surf.UpdateAxonGroupThreadCursor(cursorRoot, bundle.ThreadID, bundle.LatestCreateMs)
		}

		inboxID := "selfcmd:" + msgID
		if msgID == "" {
			inboxID = fmt.Sprintf("selfcmd:%d", time.Now().UnixNano())
		}
		_ = b.mgr.RecordInboxItem(workCtx, core.InboxItem{
			ID:              inboxID,
			SignalID:        sig.ID,
			Zone:            sig.Zone,
			Level:           core.TriageP1,
			Title:           fmt.Sprintf("[群自发指令 %s · %s]", cmd.Command, chatName),
			Summary:         trimSnippet(sig.Content, 300),
			LinkedSessionID: sessID,
			CreatedAt:       time.Now().UTC(),
		})

		b.autoGuard.Record(rec)
		log.Printf("feishu self-command dispatched: cmd=%s chat=%q scope=%q ctx=%d imgs=%d reused=%v target=%s session=%s reply_as_user=%v",
			cmd.Command, chatName, bundle.ScopeLabel, bundle.MessageCount, len(savedAtts), reused, targetLabel, sessID, replyAsUser)
		if !preNotified && surf != nil {
			if adCfg.NotifyFeishu {
				_ = surf.NotifyAutoDispatch(workCtx, rec)
			} else if replyAsUser {
				surf.RegisterAutoReplyTarget(workCtx, rec)
			}
		}
	}

	// Run asynchronously so both the 3s global watcher and Bot WS loop stay snappy.
	go func() {
		bgCtx, cancel := context.WithTimeout(b.rootCtx, 15*time.Minute)
		defer cancel()
		runDispatch(bgCtx)
	}()
	return true
}

func (b *Bridge) dispatchToTarget(ctx context.Context, targetSpec, title, prompt, surfaceName string) (sessionID, targetLabel string, err error) {
	spec := strings.TrimSpace(targetSpec)
	if spec == "" || strings.EqualFold(spec, "super") {
		superSess, err := b.mgr.GetOrCreateSuperSession(ctx)
		if err != nil {
			return "", "super", err
		}
		if _, err := b.mgr.SendPromptWithMode(ctx, superSess.ID, surfaceName, prompt, "auto"); err != nil {
			return superSess.ID, "中枢主脑 · Axon Core", err
		}
		return superSess.ID, "中枢主脑 · Axon Core", nil
	}

	if strings.HasPrefix(strings.ToLower(spec), "preset:") {
		presetID := strings.TrimSpace(spec[len("preset:"):])
		superSess, err := b.mgr.GetOrCreateSuperSession(ctx)
		if err != nil {
			return "", spec, err
		}
		dlg, err := b.mgr.DelegateSubtask(ctx, superSess.ID, presetID, "", prompt)
		if err != nil {
			return "", spec, err
		}
		label := "专家 · " + presetID
		if p, pErr := b.mgr.GetAgentPreset(presetID); pErr == nil {
			label = strings.TrimSpace(p.Avatar + " " + p.Name)
		}
		return dlg.ChildSessionID, label, nil
	}

	workerName := strings.TrimPrefix(spec, "worker:")
	workerName = strings.TrimSpace(workerName)
	sess, err := b.mgr.CreateSession(ctx, title, "", workerName)
	if err != nil {
		return "", spec, err
	}
	if err := b.mgr.SendPrompt(ctx, sess.ID, surfaceName, prompt); err != nil {
		return sess.ID, "引擎 · " + sess.ActiveWorker.AdapterName, err
	}
	return sess.ID, "引擎 · " + sess.ActiveWorker.AdapterName, nil
}

func (b *Bridge) deliverCoalescedAlertsToSuper(chatID string, items []CoalescedAlertItem) {
	if len(items) == 0 || b.mgr == nil {
		return
	}
	b.mu.Lock()
	chatName := b.alertChatNames[chatID]
	adCfg := feishuIngestor.NormalizeAutoDispatchConfig(b.cfg.Feishu.UserIngestor.AutoDispatch)
	surf := b.botSurface
	b.mu.Unlock()
	if chatName == "" {
		chatName = chatID
	}
	prompt := FormatCoalescedAlertBatch(chatName, items)
	if prompt == "" {
		return
	}
	title := fmt.Sprintf("[自动值班·批量%d条] %s", len(items), trimSnippet(items[0].Title, 36))
	reqID := fmt.Sprintf("ad_batch_%d", time.Now().UnixNano())
	dispatchCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	alertCtx := core.WithPromptPublicGroup(core.WithPromptRequestID(dispatchCtx, reqID), false)
	sessID, targetLabel, err := b.dispatchToTarget(alertCtx, "super", title, prompt, "feishu-auto-alert")
	deferred := errors.Is(err, core.ErrDeferredForUpgrade) && sessID != ""
	if err != nil && !deferred {
		log.Printf("warning: feishu coalesced auto-alert dispatch failed (chat=%s count=%d): %v", chatID, len(items), err)
		return
	}
	for _, it := range items {
		if strings.TrimSpace(it.InboxID) != "" {
			_ = b.mgr.LinkInboxSession(dispatchCtx, it.InboxID, sessID)
		}
	}
	rec := core.AutoDispatchRecord{
		ID:        reqID,
		Kind:      "auto_alert",
		ChatID:    chatID,
		ChatName:  chatName,
		Trigger:   fmt.Sprintf("BATCH(%d)", len(items)),
		Target:    targetLabel,
		SessionID: sessID,
		Snippet:   trimSnippet(fmt.Sprintf("%d 条告警微批收拢：%s", len(items), items[0].Title), 240),
		CreatedAt: time.Now().UTC(),
	}
	if b.autoGuard != nil {
		b.autoGuard.Record(rec)
	}
	log.Printf("feishu coalesced auto-alert dispatched: chat=%q count=%d session=%s", chatName, len(items), sessID)
	if adCfg.NotifyFeishu && surf != nil {
		_ = surf.NotifyAutoDispatch(dispatchCtx, rec)
	}
}

func buildAutoAlertPrompt(chatName string, item core.InboxItem, recentCtx []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "【来源：飞书监控群「%s」· %s 级告警全自动值班派活】\n", chatName, item.Level)
	fmt.Fprintf(&b, "告警标题：%s\n", item.Title)
	fmt.Fprintf(&b, "告警内容：\n%s\n", item.Summary)
	if len(recentCtx) > 0 {
		b.WriteString("\n该群近期上下文：\n")
		for _, line := range recentCtx {
			b.WriteString(line + "\n")
		}
	}
	b.WriteString("\n请立刻开始排查定位：给出根因判断、影响面与可执行处置建议；如有多方案需我决策，直接发出决策卡。")
	return b.String()
}

// isPrivateSuperShorthand reports whether raw starts with `/a?` or `/a？` (with ASCII or full-width slash)
// followed by end-of-string or whitespace/punctuation, so it routes straight to SuperBrain instead of
// being intercepted by a subcommand in Command Kernel (e.g. `/a? todo ...` or `/a? summary ...`).
func isPrivateSuperShorthand(raw string) bool {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "／") {
		s = "/" + strings.TrimPrefix(s, "／")
	}
	if !strings.HasPrefix(s, "/") {
		return false
	}
	rest := s[1:]
	if len(rest) < 2 || (rest[0] != 'a' && rest[0] != 'A') {
		return false
	}
	after := rest[1:]
	if strings.HasPrefix(after, "?") {
		after = after[1:]
	} else if strings.HasPrefix(after, "？") {
		after = strings.TrimPrefix(after, "？")
	} else {
		return false
	}
	if after == "" {
		return true
	}
	return strings.IndexAny(after[:1], " \t\r\n:：,，、;；—") == 0 ||
		strings.HasPrefix(after, "：") || strings.HasPrefix(after, "，") || strings.HasPrefix(after, "、") || strings.HasPrefix(after, "；") || strings.HasPrefix(after, "—")
}
