package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

// NotifyScheduleRun pushes a scheduled-task execution summary card as a new independent topic
// in the configured Workspace Topic Group (or project-specific topic group), falling back to DM.
func (s *Surface) NotifyScheduleRun(ctx context.Context, task core.ScheduledTask, run core.ScheduledTaskRun) error {
	receiveType, receiveID := s.pickNotificationTarget(ctx, task.ProjectID, task.NotifyChatID)
	if receiveID == "" {
		return nil
	}
	if im, ok := s.interactive(); ok {
		cardMsgID, err := im.SendCard(ctx, "bot", receiveType, receiveID, buildScheduleRunCard(task, run))
		if err == nil && cardMsgID != "" && run.SessionID != "" {
			chatID := ""
			if receiveType == "chat_id" {
				chatID = receiveID
			}
			s.bindThread(ctx, chatID, cardMsgID, "", cardMsgID, run.SessionID, "")
		}
		return err
	}
	statusText := "完成"
	if run.Status == core.ScheduleRunFailed {
		statusText = "失败"
	}
	text := fmt.Sprintf("[Axon 定时任务%s] %s\n%s", statusText, task.Name, truncateStr(run.Summary+run.Error, 600))
	_, err := s.client.SendText(ctx, "bot", receiveType, receiveID, text)
	return err
}

func (s *Surface) NotifyDreamRun(ctx context.Context, run core.DreamRun, proposals []core.SkillProposal) error {
	receiveType, receiveID := s.pickNotificationTarget(ctx, "", "")
	if receiveID == "" {
		return nil
	}
	if im, ok := s.interactive(); ok {
		_, err := im.SendCard(ctx, "bot", receiveType, receiveID, buildDreamReportCard(run, proposals))
		return err
	}
	text := fmt.Sprintf("[Axon 记忆复盘] %s（回顾 %d 会话，沉淀 %d 记忆，%d 条 Skill 提案）",
		run.Summary, run.SessionsReviewed, run.MemoriesWritten, run.ProposalsCreated)
	_, err := s.client.SendText(ctx, "bot", receiveType, receiveID, text)
	return err
}

func (s *Surface) NotifyWatchdogStall(ctx context.Context, alert core.StalledSessionAlert) error {
	// Prefer replying right inside the stalled session's bound Feishu topic/thread if available!
	s.mu.RLock()
	replyCtx, hasReply := s.sessionReply[alert.SessionID]
	replyTo := s.sessionToMsg[alert.SessionID]
	s.mu.RUnlock()

	if im, ok := s.interactive(); ok {
		card := buildWatchdogStallCard(alert)
		if hasReply && replyCtx.ReplyTo != "" {
			_, err := im.ReplyCard(ctx, "bot", replyCtx.ReplyTo, card, replyCtx.InTopic)
			return err
		}
		if replyTo != "" {
			_, err := im.ReplyCard(ctx, "bot", replyTo, card, true)
			return err
		}
		receiveType, receiveID := s.pickNotificationTarget(ctx, "", "")
		if receiveID == "" {
			return nil
		}
		_, err := im.SendCard(ctx, "bot", receiveType, receiveID, card)
		return err
	}
	receiveType, receiveID := s.pickNotificationTarget(ctx, "", "")
	if receiveID == "" {
		return nil
	}
	_, err := s.client.SendText(ctx, "bot", receiveType, receiveID, fmt.Sprintf("[Axon 守护巡检] %s: %s", alert.SessionTitle, alert.Diagnosis))
	return err
}

func (s *Surface) NotifyInbox(ctx context.Context, item core.InboxItem) error {
	receiveType, receiveID := s.pickNotificationTarget(ctx, "", "")
	if receiveID == "" {
		return nil
	}
	if im, ok := s.interactive(); ok {
		cardMsgID, err := im.SendCard(ctx, "bot", receiveType, receiveID, buildInboxCard(item))
		if err == nil && cardMsgID != "" {
			chatID := ""
			if receiveType == "chat_id" {
				chatID = receiveID
			}
			s.bindThread(ctx, chatID, cardMsgID, "", cardMsgID, "", item.ID)
		}
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Axon %s] %s\n%s\n", item.Level, item.Title, item.Summary)
	if len(item.SuggestedActions) > 0 {
		fmt.Fprintf(&b, "\n建议动作: %s\n", strings.Join(item.SuggestedActions, " | "))
	}
	fmt.Fprintf(&b, "快速派单: 回复 `/dispatch %s pi` 或 `/dispatch %s codex`", item.ID, item.ID)
	_, err := s.client.SendText(ctx, "bot", receiveType, receiveID, b.String())
	return err
}

// NotifyAutoDispatch sends a private Card 2.0 notification into the owner's Axon Workspace
// (or Bot DM) whenever a monitored-group self-command or alert triggers an autonomous dispatch,
// and queues the kickoff card + optional live in-thread reply card for the upcoming turn.
func (s *Surface) NotifyAutoDispatch(ctx context.Context, rec core.AutoDispatchRecord) error {
	receiveType, receiveID := s.pickNotificationTarget(ctx, "", "")
	if receiveID == "" {
		if rec.ReplyAsUser {
			s.RegisterAutoReplyTarget(ctx, rec)
		}
		return nil
	}
	if im, ok := s.interactive(); ok {
		sourceCardMsgID := s.sendInitialSourceLiveCard(ctx, rec)
		s.registerAxonGroupThread(rec, sourceCardMsgID)
		cardMsgID, err := im.SendCard(ctx, "bot", receiveType, receiveID, buildAutoDispatchCard(rec))
		chatID := ""
		if receiveType == "chat_id" {
			chatID = receiveID
		}
		if rec.SessionID != "" {
			s.mu.Lock()
			s.autoReplyQueue[rec.SessionID] = append(s.autoReplyQueue[rec.SessionID], autoReplyTarget{
				RequestID:          strings.TrimSpace(rec.ID),
				SessionID:          rec.SessionID,
				WorkspaceCardMsgID: cardMsgID,
				WorkspaceChatID:    chatID,
				SourceChatID:       rec.ChatID,
				SourceMessageID:    rec.MessageID,
				SourceRootMsgID:    rec.RootMessageID,
				SourceCardMsgID:    sourceCardMsgID,
				SourceChatName:     rec.ChatName,
				ReplyAsUser:        rec.ReplyAsUser,
				ReplyIdentity:      rec.ReplyIdentity,
				ReplyMode:          rec.ReplyMode,
				ReplyFormat:        rec.ReplyFormat,
				WarningNote:        rec.WarningNote,
				Trigger:            rec.Trigger,
			})
			s.mu.Unlock()
			// Only bind persistent sessionReply for isolated single-purpose sessions (Axon Core pops per-turn from autoReplyQueue).
			if err == nil && cardMsgID != "" && !strings.Contains(rec.Target, "Axon Core") {
				s.bindThread(ctx, chatID, cardMsgID, "", cardMsgID, rec.SessionID, "")
			}
		}
		return err
	}
	if rec.ReplyAsUser {
		s.RegisterAutoReplyTarget(ctx, rec)
	}
	label := "群指令静默派活"
	if rec.Kind == "auto_alert" {
		label = "监控告警全自动派活"
	}
	text := fmt.Sprintf("[Axon %s] %s (%s) -> %s\n%s", label, rec.Trigger, rec.ChatName, rec.Target, truncateStr(rec.Snippet, 360))
	_, err := s.client.SendText(ctx, "bot", receiveType, receiveID, text)
	return err
}

func (s *Surface) pushDecisionCardToFeishu(ctx context.Context, card core.DecisionCard, im InteractiveMessenger, hasInteractive bool) {
	receiveType, receiveID := s.pickNotificationTarget(ctx, "", "")
	if receiveID == "" {
		return
	}
	if hasInteractive && im != nil {
		cardMsgID, err := im.SendCard(ctx, "bot", receiveType, receiveID, buildDecisionCard(card))
		if err != nil {
			log.Printf("warning: feishu send decision card failed (%s): %v", card.ID, err)
			return
		}
		if cardMsgID != "" {
			chatID := ""
			isDM := receiveType == "open_id"
			if receiveType == "chat_id" {
				chatID = receiveID
			}
			inTopic := !isDM && chatID != ""
			s.mu.Lock()
			s.decisionCardMsg[card.ID] = cardMsgID
			s.decisionCardTargets[card.ID] = decisionCardTarget{
				SessionID: card.SessionID,
				CardMsgID: cardMsgID,
				ChatID:    chatID,
				InTopic:   inTopic,
				IsDM:      isDM,
			}
			s.msgToDecision[cardMsgID] = card.ID
			if existing, exists := s.sessionReply[card.SessionID]; !exists || !existing.PublicMode {
				s.sessionReply[card.SessionID] = feishuSessionReplyCtx{
					ChatID:     chatID,
					ReplyTo:    cardMsgID,
					InTopic:    inTopic,
					PublicMode: false,
					IsDM:       isDM,
				}
			}
			s.mu.Unlock()
			s.bindThread(ctx, chatID, cardMsgID, "", cardMsgID, card.SessionID, "")
		}
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Axon 待决事项] %s\n%s", card.Title, truncateStr(card.Summary, 600))
	if len(card.Options) > 0 {
		b.WriteString("\n可选方案：")
		for i, o := range card.Options {
			if i > 0 {
				b.WriteString(" / ")
			}
			b.WriteString(o.Label)
		}
	}
	_, _ = s.client.SendText(ctx, "bot", receiveType, receiveID, b.String())
}

func (s *Surface) upsertBatchProgressCardToFeishu(ctx context.Context, batchID string, done, total, failed int, rawItems any, im InteractiveMessenger) {
	if im == nil || batchID == "" || total <= 0 {
		return
	}
	var items []batchProgressItemView
	if arr, ok := rawItems.([]any); ok {
		for _, el := range arr {
			m, ok := el.(map[string]any)
			if !ok {
				continue
			}
			str := func(k string) string {
				v, _ := m[k].(string)
				return v
			}
			items = append(items, batchProgressItemView{
				ID:             str("id"),
				ChildSessionID: str("child_session_id"),
				PresetName:     str("preset_name"),
				PresetAvatar:   str("preset_avatar"),
				Worker:         str("worker"),
				Model:          str("model"),
				RoutingReason:  str("routing_reason"),
				Status:         str("status"),
				Task:           str("task"),
				Summary:        str("summary"),
			})
		}
	}
	card := buildBatchProgressCard(batchID, done, total, failed, items)

	s.mu.RLock()
	existingMsgID := s.batchCardMsg[batchID].MessageID
	s.mu.RUnlock()

	if existingMsgID != "" {
		if err := im.PatchCard(ctx, existingMsgID, card); err != nil {
			log.Printf("warning: feishu patch batch progress card failed (%s): %v", batchID, err)
		}
		return
	}

	receiveType, receiveID := s.pickNotificationTarget(ctx, "", "")
	if receiveID == "" {
		return
	}
	msgID, err := im.SendCard(ctx, "bot", receiveType, receiveID, card)
	if err != nil {
		log.Printf("warning: feishu send batch progress card failed (%s): %v", batchID, err)
		return
	}
	if msgID != "" {
		s.mu.Lock()
		// Keep recent mappings across upgrades, including terminal snapshots that may be replayed.
		now := time.Now()
		for id, binding := range s.batchCardMsg {
			if now.Sub(binding.CreatedAt) > 7*24*time.Hour {
				delete(s.batchCardMsg, id)
			}
		}
		s.batchCardMsg[batchID] = batchCardBinding{MessageID: msgID, CreatedAt: now}
		path, data, gen := s.snapshotBindingsLocked()
		s.mu.Unlock()
		s.writeBindingsFile(path, data, gen)
	}
}

type cardPatchJob struct {
	sessionID string
	messageID string
	card      map[string]any
	logLabel  string
	preserve  bool
}

// cardPatchCoalescer decouples EventBus consumption from synchronous Feishu PatchCard HTTP I/O.
// It executes patches across a bounded pool of worker goroutines while strictly serializing
// patches targeting the same messageID and coalescing redundant intermediate streaming frames.
type cardPatchCoalescer struct {
	mu       sync.Mutex
	cond     *sync.Cond
	closed   bool
	inFlight map[string]bool
	pending  map[string][]cardPatchJob
	readyQ   []string
	inQueue  map[string]bool
}

func newCardPatchCoalescer(ctx context.Context, workers int, exec func(context.Context, cardPatchJob)) *cardPatchCoalescer {
	if workers <= 0 {
		workers = 4
	}
	c := &cardPatchCoalescer{
		inFlight: make(map[string]bool),
		pending:  make(map[string][]cardPatchJob),
		inQueue:  make(map[string]bool),
	}
	c.cond = sync.NewCond(&c.mu)

	for i := 0; i < workers; i++ {
		go func() {
			for {
				job, ok := c.next()
				if !ok {
					return
				}
				exec(ctx, job)
				c.done(job.messageID)
			}
		}()
	}

	go func() {
		<-ctx.Done()
		c.Close()
	}()
	return c
}

func (c *cardPatchCoalescer) Enqueue(job cardPatchJob) {
	if c == nil || job.messageID == "" || job.card == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	q := c.pending[job.messageID]
	if len(q) == 0 {
		c.pending[job.messageID] = []cardPatchJob{job}
	} else if len(q) == 1 && q[0].preserve && !job.preserve {
		// Preserve an initial transition/upgrade patch while coalescing subsequent updates behind it.
		c.pending[job.messageID] = append(q, job)
	} else {
		// Coalesce into the tail slot so memory stays O(1) per card and the latest state always wins.
		q[len(q)-1] = job
		c.pending[job.messageID] = q
	}
	if !c.inFlight[job.messageID] && !c.inQueue[job.messageID] {
		c.readyQ = append(c.readyQ, job.messageID)
		c.inQueue[job.messageID] = true
		c.cond.Signal()
	}
	c.mu.Unlock()
}

func (c *cardPatchCoalescer) next() (cardPatchJob, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		if c.closed {
			return cardPatchJob{}, false
		}
		if len(c.readyQ) == 0 {
			c.cond.Wait()
			continue
		}
		msgID := c.readyQ[0]
		c.readyQ = c.readyQ[1:]
		delete(c.inQueue, msgID)

		q := c.pending[msgID]
		if len(q) == 0 {
			continue
		}
		job := q[0]
		if len(q) == 1 {
			delete(c.pending, msgID)
		} else {
			c.pending[msgID] = q[1:]
		}
		c.inFlight[msgID] = true
		return job, true
	}
}

func (c *cardPatchCoalescer) done(msgID string) {
	if msgID == "" {
		return
	}
	c.mu.Lock()
	delete(c.inFlight, msgID)
	if len(c.pending[msgID]) > 0 && !c.inQueue[msgID] && !c.closed {
		c.readyQ = append(c.readyQ, msgID)
		c.inQueue[msgID] = true
		c.cond.Signal()
	}
	c.mu.Unlock()
}

func (c *cardPatchCoalescer) PendingCount() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.inFlight) + len(c.pending)
}

func (c *cardPatchCoalescer) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.closed = true
	c.cond.Broadcast()
	c.mu.Unlock()
}

func (s *Surface) forwardBusEvents(ctx context.Context, ch <-chan core.CanonicalEvent) {
	s.mu.Lock()
	s.busCh = ch
	s.mu.Unlock()
	defer func() {
		s.busBusy.Store(false)
		s.mu.Lock()
		if s.busCh == ch {
			s.busCh = nil
		}
		s.mu.Unlock()
	}()

	ticker := time.NewTicker(1200 * time.Millisecond)
	defer ticker.Stop()

	im, hasInteractive := s.interactive()

	var patcher *cardPatchCoalescer
	if hasInteractive {
		patcher = newCardPatchCoalescer(ctx, 4, func(pCtx context.Context, job cardPatchJob) {
			if err := im.PatchCard(pCtx, job.messageID, job.card); err != nil {
				label := job.logLabel
				if label == "" {
					label = "PatchCard"
				}
				log.Printf("feishu bot %s failed (session=%s msg=%s): %v", label, job.sessionID, job.messageID, err)
			}
		})
		s.mu.Lock()
		s.patcher = patcher
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			if s.patcher == patcher {
				s.patcher = nil
			}
			s.mu.Unlock()
			patcher.Close()
		}()
	}

	flushTextFallback := func(sessionID string) {
		s.mu.Lock()
		buf := s.deltaBuf[sessionID]
		if buf == nil || buf.Len() == 0 {
			s.mu.Unlock()
			return
		}
		text := strings.TrimSpace(buf.String())
		buf.Reset()
		replyTo := s.sessionToMsg[sessionID]
		s.mu.Unlock()

		if text != "" && replyTo != "" {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, text, true)
		}
	}

	patchCardIfNeeded := func(sessionID string, force bool) {
		if !hasInteractive {
			return
		}
		s.mu.Lock()
		turn := s.activeTurns[sessionID]
		if turn == nil || turn.CardMsgID == "" {
			s.mu.Unlock()
			return
		}
		if !force && !turn.Dirty && (turn.Status != "running" || time.Since(turn.LastPatchAt) < 3*time.Second) {
			s.mu.Unlock()
			return
		}
		turn.PublicTraceMode = normalizePublicGroupTraceMode(s.publicGroupTraceMode)
		turn.PublicBaseURL = s.publicBaseURL
		card := buildLiveTurnCard(turn)
		msgID := turn.CardMsgID
		mirrorMsgID := turn.MirrorCardMsgID
		var mirrorCard map[string]any
		if mirrorMsgID != "" && mirrorMsgID != msgID {
			mirrorCard = buildPublicLiveTurnCard(turn)
		}
		turn.Dirty = false
		turn.LastPatchAt = time.Now()
		if turn.Status != "running" {
			delete(s.activeTurns, sessionID)
		}
		s.mu.Unlock()

		patcher.Enqueue(cardPatchJob{
			sessionID: sessionID,
			messageID: msgID,
			card:      card,
			logLabel:  "PatchCard",
		})
		if mirrorMsgID != "" && mirrorCard != nil {
			patcher.Enqueue(cardPatchJob{
				sessionID: sessionID,
				messageID: mirrorMsgID,
				card:      mirrorCard,
				logLabel:  "mirror PatchCard",
			})
		}
	}

	for {
		s.busBusy.Store(false)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.busBusy.Store(true)
			s.mu.RLock()
			turnIDs := make([]string, 0, len(s.activeTurns))
			for id := range s.activeTurns {
				turnIDs = append(turnIDs, id)
			}
			textIDs := make([]string, 0, len(s.deltaBuf))
			for id, b := range s.deltaBuf {
				if b.Len() > 0 {
					textIDs = append(textIDs, id)
				}
			}
			s.mu.RUnlock()
			for _, id := range turnIDs {
				patchCardIfNeeded(id, false)
			}
			for _, id := range textIDs {
				flushTextFallback(id)
			}

		case ev, open := <-ch:
			if !open {
				return
			}
			s.busBusy.Store(true)

			// 1. Global Interactive Decision Cards: push every Axon Core decision card directly to Feishu
			// with clickable buttons + exact thread binding, and sync resolutions cross-surface in-place.
			if ev.Type == core.EventDecisionCard {
				var card core.DecisionCard
				if json.Unmarshal(ev.Payload, &card) == nil && card.ID != "" {
					s.pushDecisionCardToFeishu(ctx, card, im, hasInteractive)
					s.mu.Lock()
					carried, hasCarried := s.pendingSourceReply[card.SessionID]
					if hasCarried {
						delete(s.pendingSourceReply, card.SessionID)
					}
					s.mu.Unlock()
					if hasCarried && carried.ReplyAsUser && carried.SourceMessageID != "" {
						verdict := strings.TrimSpace(card.Title)
						if summary := strings.TrimSpace(card.Summary); summary != "" {
							if verdict != "" {
								verdict += "\n\n" + summary
							} else {
								verdict = summary
							}
						}
						if verdict != "" {
							s.inFlightOps.Add(1)
							go func(tgt autoReplyTarget, text string) {
								defer s.inFlightOps.Add(-1)
								if _, rErr := s.replyToSourceThread(ctx, tgt, text, im, hasInteractive, "", tgt.WorkspaceChatID); rErr != nil {
									log.Printf("warning: feishu source thread reply (decision) failed: %v", rErr)
								}
							}(carried, verdict)
						}
					}
				}
				continue
			}
			if ev.Type == core.EventDecisionUpdated {
				var card core.DecisionCard
				if json.Unmarshal(ev.Payload, &card) == nil && card.ID != "" {
					s.mu.Lock()
					cardMsgID := s.decisionCardMsg[card.ID]
					if cardMsgID != "" && card.State != core.DecisionStatePending && card.State != core.DecisionStateReceded {
						delete(s.msgToDecision, cardMsgID)
					}
					s.mu.Unlock()
					if hasInteractive && cardMsgID != "" {
						patcher.Enqueue(cardPatchJob{
							sessionID: card.SessionID,
							messageID: cardMsgID,
							card:      buildDecisionCard(card),
							logLabel:  "decision PatchCard",
						})
					}
				}
				continue
			}

			// 2. Global In-Place Batch Progress Card: one live-updating card per parallel delegation batch.
			if ev.Type == core.EventSystemNotice && ev.SourceSurface == "delegation" && hasInteractive {
				var bm map[string]any
				if json.Unmarshal(ev.Payload, &bm) == nil {
					if batchID, _ := bm["batch_id"].(string); batchID != "" {
						total := intFromAny(bm["batch_total"])
						if total > 0 {
							s.mu.Lock()
							if activeT := s.activeTurns[ev.SessionID]; activeT != nil {
								activeT.SpawnedBatch = true
								if activeT.AutoTarget != nil && activeT.AutoTarget.ReplyAsUser && activeT.AutoTarget.SourceMessageID != "" {
									s.pendingSourceReply[ev.SessionID] = *activeT.AutoTarget
								}
							}
							s.mu.Unlock()
							s.upsertBatchProgressCardToFeishu(ctx, batchID, intFromAny(bm["batch_done"]), total, intFromAny(bm["batch_failed"]), bm["batch_items"], im)
							continue
						}
					}
				}
			}

			s.mu.RLock()
			turn := s.activeTurns[ev.SessionID]
			replyTo := s.sessionToMsg[ev.SessionID]
			_, hasReplyCtx := s.sessionReply[ev.SessionID]
			hasPendingQueued := len(s.pendingQueued[ev.SessionID]) > 0
			hasAutoReply := len(s.autoReplyQueue[ev.SessionID]) > 0
			s.mu.RUnlock()

			// When ANY turn (Feishu BTW queue, /axon auto-dispatch, OR Web UI continuation on a Feishu-bound topic)
			// starts on a session with a Feishu reply target, ALWAYS render via Feishu Card 2.0 instead of raw text!
			isAutoDispatchSrc := ev.SourceSurface == "feishu-self-cmd" || ev.SourceSurface == "feishu-auto-alert"
			hasFeishuTarget := hasPendingQueued || hasAutoReply || hasReplyCtx || replyTo != "" || isAutoDispatchSrc
			if ev.Type == core.EventUserMessage && turn == nil && hasInteractive && hasFeishuTarget {
				reqID := extractEventRequestID(ev)
				_ = s.ensureLiveTurn(ctx, ev.SessionID, reqID, im, patcher)
				continue
			}

			// Belt-and-suspenders: if worker output arrives before a card was created (e.g. missed EventUserMessage),
			// lazily spawn a live Card 2.0 so Feishu never falls back to unrendered plain text.
			if turn == nil && hasInteractive && hasFeishuTarget &&
				(ev.Type == core.EventWorkerDelta || ev.Type == core.EventWorkerToolCall) {
				turn = s.ensureLiveTurn(ctx, ev.SessionID, "", im, patcher)
			}

			if turn == nil && replyTo == "" {
				s.handleExternalTurnEvent(ctx, ev, im, hasInteractive)
				continue
			}

			var m map[string]any
			_ = json.Unmarshal(ev.Payload, &m)

			if turn != nil && hasInteractive {
				s.handleInteractiveTurnEvent(ctx, ev, m, turn, im, patcher, patchCardIfNeeded)
				continue
			}

			// Never fall back to raw plain-text ReplyText when interactive Card 2.0 mode is enabled.
			if hasInteractive {
				continue
			}

			// Fallback text-only mode (for mock Messenger in unit tests)
			switch ev.Type {
			case core.EventWorkerDelta:
				if d, ok := m["delta"].(string); ok && d != "" {
					s.mu.Lock()
					if s.deltaBuf[ev.SessionID] == nil {
						s.deltaBuf[ev.SessionID] = &strings.Builder{}
					}
					s.deltaBuf[ev.SessionID].WriteString(d)
					s.mu.Unlock()
				}
			case core.EventWorkerSwitched:
				flushTextFallback(ev.SessionID)
				msg := fmt.Sprintf("── 已切换引擎: %v -> %v ──", m["from"], m["to"])
				_, _ = s.client.ReplyText(ctx, "bot", replyTo, msg, true)
			case core.EventSystemNotice:
				if msg, ok := m["message"].(string); ok && strings.Contains(msg, "turn completed") {
					flushTextFallback(ev.SessionID)
				}
			}
		}
	}
}

func extractEventRequestID(ev core.CanonicalEvent) string {
	if len(ev.Payload) == 0 {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(ev.Payload, &m) != nil {
		return ""
	}
	if id, ok := m["request_id"].(string); ok {
		return strings.TrimSpace(id)
	}
	return ""
}

func (s *Surface) ensureLiveTurn(ctx context.Context, sessionID, requestID string, im InteractiveMessenger, patcher *cardPatchCoalescer) *liveTurnState {
	if im == nil {
		return nil
	}
	reqID := strings.TrimSpace(requestID)
	s.mu.Lock()
	if existing := s.activeTurns[sessionID]; existing != nil {
		s.mu.Unlock()
		return existing
	}
	hasQueuedTargets := len(s.pendingQueued[sessionID]) > 0 || len(s.autoReplyQueue[sessionID]) > 0
	var pCard *pendingQueuedCard
	var autoTgt *autoReplyTarget

	if reqID != "" {
		// Exact match by request_id: check pendingQueued first, then autoReplyQueue.
		// NEVER pop from both queues, and NEVER fall back to popping another request's target.
		if list := s.pendingQueued[sessionID]; len(list) > 0 {
			for i := range list {
				if list[i].RequestID == reqID {
					matched := list[i]
					pCard = &matched
					if len(list) == 1 {
						delete(s.pendingQueued, sessionID)
					} else {
						s.pendingQueued[sessionID] = append(list[:i], list[i+1:]...)
					}
					break
				}
			}
		}
		if pCard == nil {
			if aq := s.autoReplyQueue[sessionID]; len(aq) > 0 {
				for i := range aq {
					if aq[i].RequestID == reqID {
						matched := aq[i]
						autoTgt = &matched
						if len(aq) == 1 {
							delete(s.autoReplyQueue, sessionID)
						} else {
							s.autoReplyQueue[sessionID] = append(aq[:i], aq[i+1:]...)
						}
						break
					}
				}
			}
		}
	} else {
		// Legacy compatibility (request_id == ""): only consume legacy entries whose RequestID == "".
		// NEVER pop both queues, and NEVER steal a request_id-bound entry.
		if list := s.pendingQueued[sessionID]; len(list) > 0 {
			for i := range list {
				if list[i].RequestID == "" {
					matched := list[i]
					pCard = &matched
					if len(list) == 1 {
						delete(s.pendingQueued, sessionID)
					} else {
						s.pendingQueued[sessionID] = append(list[:i], list[i+1:]...)
					}
					break
				}
			}
		}
		if pCard == nil {
			if aq := s.autoReplyQueue[sessionID]; len(aq) > 0 {
				for i := range aq {
					if aq[i].RequestID == "" {
						matched := aq[i]
						autoTgt = &matched
						if len(aq) == 1 {
							delete(s.autoReplyQueue, sessionID)
						} else {
							s.autoReplyQueue[sessionID] = append(aq[:i], aq[i+1:]...)
						}
						break
					}
				}
			}
		}
	}

	if pCard == nil && autoTgt == nil && strings.HasPrefix(reqID, "dec_pick:") {
		decisionID := strings.TrimPrefix(reqID, "dec_pick:")
		if dt, ok := s.decisionCardTargets[decisionID]; ok && dt.CardMsgID != "" {
			pCard = &pendingQueuedCard{
				RequestID: reqID,
				ChatID:    dt.ChatID,
				ReplyTo:   dt.CardMsgID,
				InTopic:   dt.InTopic,
				IsDM:      dt.IsDM,
			}
		}
	}

	replyCtx, hasReplyCtx := s.sessionReply[sessionID]
	replyTo := s.sessionToMsg[sessionID]
	traceMode := normalizePublicGroupTraceMode(s.publicGroupTraceMode)
	publicBaseURL := s.publicBaseURL
	s.mu.Unlock()

	// If a non-empty request_id missed both queues while other targets are queued or the fallback
	// target is a public group, never guess a group or steal another turn's target.
	if reqID != "" && pCard == nil && autoTgt == nil {
		if hasQueuedTargets || replyCtx.PublicMode || s.isThreadPublicKeys(replyTo, replyCtx.ThreadID) {
			return nil
		}
	}

	var sess core.Session
	if s.ctrl != nil {
		if loaded, err := s.ctrl.GetSession(ctx, sessionID); err == nil {
			sess = loaded
		}
	}
	newTurn := &liveTurnState{
		SessionID:       sessionID,
		SessionTitle:    sess.Title,
		WorkerName:      sess.ActiveWorker.AdapterName,
		ModelName:       sess.ActiveWorker.Model,
		PublicTraceMode: traceMode,
		PublicBaseURL:   publicBaseURL,
		StartedAt:       time.Now(),
		Status:          "running",
		PhaseText:       "正在思考中...",
		HasRepo:         sessionHasRepo(sess),
		AutoTarget:      autoTgt,
	}
	if autoTgt != nil && strings.TrimSpace(autoTgt.WarningNote) != "" {
		newTurn.NoticeText = strings.TrimSpace(autoTgt.WarningNote)
	}
	if pCard != nil && pCard.CardMsgID != "" {
		newTurn.CardMsgID = pCard.CardMsgID
		newTurn.ChatID = pCard.ChatID
		newTurn.ReplyToMsgID = pCard.ReplyTo
		newTurn.InTopic = pCard.InTopic
		newTurn.PublicMode = pCard.PublicMode
		newTurn.IsDM = pCard.IsDM
		s.mu.Lock()
		s.activeTurns[sessionID] = newTurn
		upgradeCard := buildLiveTurnCard(newTurn)
		s.mu.Unlock()
		patcher.Enqueue(cardPatchJob{
			sessionID: sessionID,
			messageID: newTurn.CardMsgID,
			card:      upgradeCard,
			logLabel:  "upgrade BTW PatchCard",
			preserve:  true,
		})
		return newTurn
	}

	if autoTgt != nil && autoTgt.SourceCardMsgID != "" {
		if autoTgt.WorkspaceCardMsgID == "" {
			// No private workspace card — stream directly on the in-thread public card!
			newTurn.CardMsgID = autoTgt.SourceCardMsgID
			newTurn.PublicMode = true
			s.mu.Lock()
			s.activeTurns[sessionID] = newTurn
			liveCard := buildLiveTurnCard(newTurn)
			s.mu.Unlock()
			patcher.Enqueue(cardPatchJob{
				sessionID: sessionID,
				messageID: newTurn.CardMsgID,
				card:      liveCard,
				logLabel:  "source live PatchCard",
				preserve:  true,
			})
			return newTurn
		}
		newTurn.MirrorCardMsgID = autoTgt.SourceCardMsgID
	}

	targetMsg := replyTo
	inTopic := false
	isDM := false
	chatID := ""
	threadID := ""
	if pCard != nil && pCard.ReplyTo != "" {
		targetMsg = pCard.ReplyTo
		inTopic = pCard.InTopic
		isDM = pCard.IsDM
		chatID = pCard.ChatID
		threadID = pCard.ThreadID
		newTurn.PublicMode = pCard.PublicMode
	} else if autoTgt != nil && autoTgt.WorkspaceCardMsgID != "" {
		targetMsg = autoTgt.WorkspaceCardMsgID
		inTopic = true
		chatID = autoTgt.WorkspaceChatID
	} else if hasReplyCtx && replyCtx.ReplyTo != "" {
		targetMsg = replyCtx.ReplyTo
		inTopic = replyCtx.InTopic
		isDM = replyCtx.IsDM
		chatID = replyCtx.ChatID
		threadID = replyCtx.ThreadID
		newTurn.PublicMode = replyCtx.PublicMode || s.isThreadPublicKeys(targetMsg, threadID)
	}
	// Cold-restart recovery: if targetMsg came from feishu_session_bindings without ChatID,
	// hydrate ChatID/InTopic from feishu_thread_bindings so completion notifications never
	// misclassify a workspace topic group turn as DM.
	if targetMsg != "" && chatID == "" && !isDM {
		if st := s.getBindingStore(); st != nil {
			if tb, ok, _ := st.GetFeishuThreadBinding(ctx, "msg:"+targetMsg); ok && strings.TrimSpace(tb.ChatID) != "" {
				chatID = strings.TrimSpace(tb.ChatID)
				if tb.ThreadID != "" && threadID == "" {
					threadID = tb.ThreadID
				}
				if _, isTopic := s.detectWorkspace(ctx, chatID, ""); isTopic {
					inTopic = true
				} else {
					s.mu.RLock()
					if s.chatModes[chatID] == "topic" {
						inTopic = true
					}
					s.mu.RUnlock()
				}
			}
		}
	}
	if !newTurn.PublicMode && targetMsg != "" && s.isThreadPublicKeys(targetMsg, threadID) {
		newTurn.PublicMode = true
	}
	if autoTgt != nil && !autoTgt.ReplyAsUser && newTurn.PublicMode {
		targetMsg = ""
		newTurn.PublicMode = false
	}
	if targetMsg == "" {
		// Fallback for /axon or auto-alert turns where no kickoff card was bound:
		// push a standalone live Card 2.0 directly to the owner's Workspace/DM so direct answers are never lost!
		if autoTgt != nil || sess.IsSuper {
			recType, recID := s.pickNotificationTarget(ctx, "", "")
			if recID != "" {
				cardMsgID, cErr := im.SendCard(ctx, "bot", recType, recID, buildLiveTurnCard(newTurn))
				if cErr == nil && cardMsgID != "" {
					newTurn.CardMsgID = cardMsgID
					if recType == "chat_id" {
						newTurn.ChatID = recID
					}
					s.mu.Lock()
					s.activeTurns[sessionID] = newTurn
					s.mu.Unlock()
					return newTurn
				}
			}
		}
		return nil
	}
	newTurn.ChatID = chatID
	newTurn.ReplyToMsgID = targetMsg
	newTurn.InTopic = inTopic
	newTurn.IsDM = isDM
	cardMsgID, cErr := im.ReplyCard(ctx, "bot", targetMsg, buildLiveTurnCard(newTurn), inTopic)
	if cErr != nil {
		log.Printf("feishu bot ensureLiveTurn ReplyCard failed (session=%s target=%s inTopic=%v): %v", sessionID, targetMsg, inTopic, cErr)
		if newTurn.MirrorCardMsgID != "" {
			// Workspace reply failed, but we still have a live source group card — keep streaming on it!
			newTurn.CardMsgID = newTurn.MirrorCardMsgID
			newTurn.MirrorCardMsgID = ""
			newTurn.PublicMode = true
			s.mu.Lock()
			s.activeTurns[sessionID] = newTurn
			fallbackCard := buildLiveTurnCard(newTurn)
			s.mu.Unlock()
			patcher.Enqueue(cardPatchJob{
				sessionID: sessionID,
				messageID: newTurn.CardMsgID,
				card:      fallbackCard,
				logLabel:  "fallback live PatchCard",
				preserve:  true,
			})
			return newTurn
		}
		return nil
	}
	if cardMsgID == "" {
		return nil
	}
	newTurn.CardMsgID = cardMsgID
	if autoTgt == nil {
		s.bindThreadMode(ctx, chatID, targetMsg, threadID, cardMsgID, sessionID, "", newTurn.PublicMode)
	}
	s.mu.Lock()
	s.activeTurns[sessionID] = newTurn
	var mirrorCard map[string]any
	if newTurn.MirrorCardMsgID != "" {
		mirrorCard = buildPublicLiveTurnCard(newTurn)
	}
	s.mu.Unlock()
	if newTurn.MirrorCardMsgID != "" && mirrorCard != nil {
		patcher.Enqueue(cardPatchJob{
			sessionID: sessionID,
			messageID: newTurn.MirrorCardMsgID,
			card:      mirrorCard,
			logLabel:  "mirror live PatchCard",
			preserve:  true,
		})
	}
	return newTurn
}

func (s *Surface) handleInteractiveTurnEvent(
	ctx context.Context,
	ev core.CanonicalEvent,
	m map[string]any,
	turn *liveTurnState,
	im InteractiveMessenger,
	patcher *cardPatchCoalescer,
	patchCardIfNeeded func(sessionID string, force bool),
) {
	switch ev.Type {
	case core.EventWorkerDelta:
		if d, ok := m["delta"].(string); ok && d != "" {
			s.mu.Lock()
			if ev.Worker != "" {
				turn.WorkerName = ev.Worker
			}
			turn.AnswerBuf.WriteString(d)
			turn.PhaseText = "正在生成回复..."
			turn.LastActivityAt = time.Now()
			turn.Dirty = true
			s.mu.Unlock()
		}

	case core.EventWorkerToolCall:
		s.mu.Lock()
		if ev.Worker != "" {
			turn.WorkerName = ev.Worker
		}
		toolName, _ := m["tool"].(string)
		argsMap, _ := m["args"].(map[string]any)
		callID, _ := m["call_id"].(string)
		if qs := parseFeishuAskQuestions(toolName, argsMap); len(qs) > 0 {
			turn.AskQuestions = qs
			turn.AskQuestionCallID = callID
		}
		cat, _ := m["category"].(string)
		title, _ := m["title"].(string)
		if title == "" {
			title, _ = m["tool"].(string)
		}
		summary, _ := m["summary"].(string)
		if summary == "" {
			summary, _ = m["command"].(string)
		}
		if summary == "" {
			summary, _ = m["path"].(string)
		}
		updated := false
		if callID != "" {
			for i := range turn.Steps {
				if turn.Steps[i].CallID == callID {
					if title != "" {
						turn.Steps[i].Title = title
					}
					if summary != "" {
						turn.Steps[i].Summary = summary
					}
					updated = true
					break
				}
			}
		}
		if !updated {
			turn.Steps = append(turn.Steps, turnToolStep{
				CallID:   callID,
				Category: cat,
				Title:    title,
				Summary:  summary,
				Status:   "running",
			})
		}
		if title != "" {
			turn.PhaseText = "执行：" + title
		}
		turn.LastActivityAt = time.Now()
		turn.Dirty = true
		s.mu.Unlock()

	case core.EventWorkerToolResult:
		s.mu.Lock()
		callID, _ := m["call_id"].(string)
		status, _ := m["status"].(string)
		if status == "" {
			status = "completed"
		}
		exitCode := intFromAny(m["exit_code"])
		durMs := int64(intFromAny(m["duration_ms"]))
		if exitCode != 0 {
			status = "error"
		}
		isPartial, _ := m["is_partial"].(bool)
		stLow := strings.ToLower(strings.TrimSpace(status))
		if toolName, _ := m["tool"].(string); isFeishuAskQuestionTool(toolName) &&
			(turn.AskQuestionCallID == "" || callID == "" || callID == turn.AskQuestionCallID) &&
			!isPartial && stLow != "running" && stLow != "in_progress" && stLow != "pending" && stLow != "error" && stLow != "failed" && stLow != "cancelled" && stLow != "canceled" {
			turn.AskQuestions = nil
			turn.AskQuestionCallID = ""
		}
		matched := false
		for i := len(turn.Steps) - 1; i >= 0; i-- {
			if (callID != "" && turn.Steps[i].CallID == callID) || (callID == "" && turn.Steps[i].Status == "running") {
				turn.Steps[i].Status = status
				turn.Steps[i].ExitCode = exitCode
				if durMs > 0 {
					turn.Steps[i].DurationMs = durMs
				}
				matched = true
				break
			}
		}
		if !matched {
			title, _ := m["title"].(string)
			if title == "" {
				title = "工具执行"
			}
			turn.Steps = append(turn.Steps, turnToolStep{
				CallID:     callID,
				Title:      title,
				Status:     status,
				ExitCode:   exitCode,
				DurationMs: durMs,
			})
		}
		turn.LastActivityAt = time.Now()
		turn.Dirty = true
		s.mu.Unlock()

	case core.EventWorkerUsage:
		s.recordTurnUsage(ctx, turn, ev.SessionID, ev.Worker, ev.Seq, m, true)

	case core.EventWorkerSwitched:
		s.mu.Lock()
		if to, ok := m["to"].(string); ok && to != "" {
			turn.WorkerName = to
		}
		if s.lastCumulativeUsage != nil {
			delete(s.lastCumulativeUsage, ev.SessionID)
		}
		turn.PhaseText = fmt.Sprintf("已切换引擎：%v → %v", m["from"], m["to"])
		turn.Dirty = true
		s.mu.Unlock()

	case core.EventWorkerMedia:
		kind, _ := m["kind"].(string)
		mediaPath, _ := m["path"].(string)
		mediaTitle, _ := m["title"].(string)
		if strings.EqualFold(kind, "image") && mediaPath != "" {
			// Codex #13: block sensitive local paths and remote-node sessions from triggering daemon-local UploadImage.
			if isSensitiveFeishuFilePath(mediaPath) {
				log.Printf("feishu bot blocked sensitive media path for session %s", ev.SessionID)
				return
			}
			if s.isRemoteNodeSession(ctx, ev.SessionID) {
				log.Printf("feishu bot skipped local media upload for remote-node session %s", ev.SessionID)
				return
			}
			if mm, ok := s.mediaClient(); ok {
				turnRef := turn
				msgID := turn.CardMsgID
				s.inFlightOps.Add(1)
				go func(p, t string) {
					defer s.inFlightOps.Add(-1)
					imgKey, err := mm.UploadImage(ctx, p)
					if err != nil || imgKey == "" {
						return
					}
					s.mu.Lock()
					dup := false
					for _, existing := range turnRef.Images {
						if existing.Path == p || existing.ImageKey == imgKey {
							dup = true
							break
						}
					}
					if !dup {
						turnRef.Images = append(turnRef.Images, turnMediaImage{
							ImageKey: imgKey,
							Title:    t,
							Path:     p,
						})
						turnRef.Dirty = true
					}
					turnRef.PublicTraceMode = normalizePublicGroupTraceMode(s.publicGroupTraceMode)
					turnRef.PublicBaseURL = s.publicBaseURL
					card := buildLiveTurnCard(turnRef)
					s.mu.Unlock()
					if msgID != "" {
						patcher.Enqueue(cardPatchJob{
							sessionID: turnRef.SessionID,
							messageID: msgID,
							card:      card,
							logLabel:  "media PatchCard",
						})
					}
				}(mediaPath, mediaTitle)
			}
		}

	case core.EventSystemNotice:
		msg, _ := m["message"].(string)
		switch {
		case strings.Contains(msg, "turn completed"):
			s.mu.Lock()
			if turn.Status == "error" {
				// Preserve earlier error status instead of overwriting with a misleading green Completed card.
				s.mu.Unlock()
				return
			}
			needFallbackUsage := turn.TurnUsage.TotalTokens == 0
			s.mu.Unlock()
			if needFallbackUsage {
				if rawUsage, ok := m["usage"].(map[string]any); ok && len(rawUsage) > 0 {
					s.recordTurnUsage(ctx, turn, ev.SessionID, ev.Worker, ev.Seq, rawUsage, false)
				}
			}
			s.mu.Lock()
			if turn.Status == "error" {
				s.mu.Unlock()
				return
			}
			turn.Status = "completed"
			turn.FinishedAt = time.Now()
			for i := range turn.Steps {
				if turn.Steps[i].Category == "question" && turn.Steps[i].Status == "running" {
					turn.Steps[i].Status = "completed"
				}
			}
			turn.Dirty = true
			autoTgt := turn.AutoTarget
			spawnedBatch := turn.SpawnedBatch
			alreadyMirrored := turn.MirrorCardMsgID != "" || (autoTgt != nil && autoTgt.SourceCardMsgID != "" && turn.CardMsgID == autoTgt.SourceCardMsgID)
			finalAnswer := strings.TrimSpace(turn.AnswerBuf.String())
			if alreadyMirrored && turn.MirrorCardMsgID != "" {
				turn.NoticeText = "✅ 已在原消息话题下实时更新卡片"
			} else if autoTgt != nil && !autoTgt.ReplyAsUser && strings.TrimSpace(autoTgt.WarningNote) != "" {
				turn.NoticeText = strings.TrimSpace(autoTgt.WarningNote)
			}
			s.mu.Unlock()
			if !alreadyMirrored && autoTgt != nil && autoTgt.ReplyAsUser && autoTgt.SourceMessageID != "" && !spawnedBatch && finalAnswer != "" {
				s.mu.Lock()
				delete(s.activeTurns, ev.SessionID)
				turnRef := turn
				msgID := turn.CardMsgID
				wsChatID := strings.TrimSpace(turn.ChatID)
				if wsChatID == "" {
					wsChatID = strings.TrimSpace(autoTgt.WorkspaceChatID)
				}
				wsReplyRoot := strings.TrimSpace(turn.ReplyToMsgID)
				if wsReplyRoot == "" {
					wsReplyRoot = strings.TrimSpace(autoTgt.WorkspaceCardMsgID)
				}
				if wsReplyRoot == "" {
					wsReplyRoot = msgID
				}
				wsInTopic := turn.InTopic || wsChatID != ""
				var shareCard map[string]any
				wantFormat := strings.ToLower(strings.TrimSpace(autoTgt.ReplyFormat))
				isConfirm := strings.EqualFold(strings.TrimSpace(autoTgt.ReplyMode), "thread_confirm")
				if im != nil && !isConfirm && wantFormat != "text" && strings.ToLower(strings.TrimSpace(autoTgt.ReplyIdentity)) != "bot" {
					shareCard = buildShareableConclusionCard(turn, finalAnswer)
				}
				s.mu.Unlock()
				s.inFlightOps.Add(1)
				go func(tgt autoReplyTarget, ans string, tRef *liveTurnState, cardID, sid, wChatID, wRoot string, wInTopic bool, prebuiltShareCard map[string]any) {
					defer s.inFlightOps.Add(-1)
					cleanCardMsgID := ""
					if im != nil && prebuiltShareCard != nil {
						if wRoot != "" {
							if cid, cErr := im.ReplyCard(ctx, "bot", wRoot, prebuiltShareCard, wInTopic); cErr == nil && cid != "" {
								cleanCardMsgID = cid
							}
						}
						if cleanCardMsgID == "" {
							recType, recID := s.pickNotificationTarget(ctx, "", "")
							if recID != "" {
								if cid, cErr := im.SendCard(ctx, "bot", recType, recID, prebuiltShareCard); cErr == nil && cid != "" {
									cleanCardMsgID = cid
									if recType == "chat_id" && wChatID == "" {
										wChatID = recID
									}
								}
							}
						}
					}

					res, rErr := s.replyToSourceThread(ctx, tgt, ans, im, true, cleanCardMsgID, wChatID)
					s.mu.Lock()
					if rErr != nil {
						log.Printf("warning: feishu source thread reply failed (msg=%s): %v", tgt.SourceMessageID, rErr)
						reason := strings.TrimSpace(res.Reason)
						if reason == "" {
							reason = rErr.Error()
						}
						tRef.NoticeText = fmt.Sprintf("⚠️ 未能在原群话题下回复（%s）", truncateStr(reason, 180))
					} else if res.Status == "pending_approval" {
						tRef.NoticeText = fmt.Sprintf("📝 已生成原话题个人身份回复确认卡（`%s`），请在私聊点击确认发送", res.ApprovalID)
					} else if res.Reason == "card_forwarded" {
						tRef.NoticeText = "✅ 已将纯净结论卡转发至原消息话题下"
					} else if res.Identity == "user" {
						tRef.NoticeText = "✅ 已以你的个人身份回复至原消息话题下"
					} else {
						tRef.NoticeText = "✅ 已由 Axon 机器人以卡片形式回复至原消息话题下"
					}
					tRef.Dirty = false
					tRef.LastPatchAt = time.Now()
					tRef.PublicTraceMode = normalizePublicGroupTraceMode(s.publicGroupTraceMode)
					tRef.PublicBaseURL = s.publicBaseURL
					finalCard := buildLiveTurnCard(tRef)
					s.mu.Unlock()
					patcher.Enqueue(cardPatchJob{
						sessionID: sid,
						messageID: cardID,
						card:      finalCard,
						logLabel:  "PatchCard",
					})
					s.onInteractiveTurnFinished(ctx, tRef, im, im != nil)
				}(*autoTgt, finalAnswer, turnRef, msgID, ev.SessionID, wsChatID, wsReplyRoot, wsInTopic, shareCard)
			} else {
				patchCardIfNeeded(ev.SessionID, true)
				s.onInteractiveTurnFinished(ctx, turn, im, im != nil)
			}
		case strings.Contains(msg, "turn interrupted") || strings.Contains(msg, "已中断"):
			s.mu.Lock()
			turn.Status = "interrupted"
			turn.FinishedAt = time.Now()
			turn.NoticeText = "已停止当前执行。"
			turn.Dirty = true
			s.mu.Unlock()
			patchCardIfNeeded(ev.SessionID, true)
			s.onInteractiveTurnFinished(ctx, turn, im, im != nil)
		case strings.Contains(msg, "exited with error") || strings.Contains(msg, "failed") || strings.Contains(msg, "MISSING_CREDENTIAL"):
			s.mu.Lock()
			turn.Status = "error"
			turn.FinishedAt = time.Now()
			turn.NoticeText = msg
			turn.Dirty = true
			s.mu.Unlock()
			patchCardIfNeeded(ev.SessionID, true)
			s.onInteractiveTurnFinished(ctx, turn, im, im != nil)
		}
	}
}

func isCumulativeUsageAdapter(adapter string) bool {
	switch strings.ToLower(strings.TrimSpace(adapter)) {
	case "agy", "codex":
		return true
	default:
		return false
	}
}

func diffCumulativeUsage(prev, cur core.TokenUsage, adapter, model string) core.TokenUsage {
	sub := func(a, b int64) int64 {
		if a > b {
			return a - b
		}
		return 0
	}
	delta := core.TokenUsage{
		UncachedInput: sub(cur.UncachedInput, prev.UncachedInput),
		CacheRead:     sub(cur.CacheRead, prev.CacheRead),
		CacheWrite:    sub(cur.CacheWrite, prev.CacheWrite),
		Output:        sub(cur.Output, prev.Output),
		Reasoning:     sub(cur.Reasoning, prev.Reasoning),
		TotalTokens:   sub(cur.TotalTokens, prev.TotalTokens),
		ContextTokens: cur.ContextTokens,
		ContextWindow: cur.ContextWindow,
	}
	delta.Normalize(adapter, model)
	return delta
}

func (s *Surface) findPriorCumulativeUsage(ctx context.Context, sessionID, adapter, model string, beforeSeq uint64) (core.TokenUsage, bool) {
	if s.ctrl == nil || sessionID == "" || beforeSeq == 0 {
		return core.TokenUsage{}, false
	}
	events, err := s.ctrl.ReplayEvents(ctx, sessionID, 0)
	if err != nil || len(events) == 0 {
		return core.TokenUsage{}, false
	}
	var last core.TokenUsage
	found := false
	for _, e := range events {
		if e.Seq >= beforeSeq {
			break
		}
		switch e.Type {
		case core.EventWorkerSwitched:
			found = false
			last = core.TokenUsage{}
		case core.EventWorkerUsage:
			if !strings.EqualFold(strings.TrimSpace(e.Worker), strings.TrimSpace(adapter)) {
				continue
			}
			var pm map[string]any
			if err := json.Unmarshal(e.Payload, &pm); err != nil {
				continue
			}
			evModel, _ := pm["model"].(string)
			useModel := strings.TrimSpace(evModel)
			if useModel == "" {
				useModel = model
			}
			if u, ok := parseFeishuUsageMap(pm, adapter, useModel); ok {
				last = u
				found = true
			}
		}
	}
	return last, found
}

func (s *Surface) recordTurnUsage(ctx context.Context, turn *liveTurnState, sessionID, evWorker string, evSeq uint64, m map[string]any, markActivity bool) {
	if turn == nil || len(m) == 0 {
		return
	}
	s.mu.Lock()
	if evWorker != "" {
		turn.WorkerName = evWorker
	}
	evModel, _ := m["model"].(string)
	if turn.ModelName == "" && strings.TrimSpace(evModel) != "" {
		turn.ModelName = strings.TrimSpace(evModel)
	}
	adapter := turn.WorkerName
	model := strings.TrimSpace(evModel)
	if model == "" {
		model = turn.ModelName
	}
	cumulative := isCumulativeUsageAdapter(adapter)
	_, hasPrev := s.lastCumulativeUsage[sessionID]
	s.mu.Unlock()

	u, ok := parseFeishuUsageMap(m, adapter, model)
	if !ok {
		return
	}

	var seeded core.TokenUsage
	hasSeeded := false
	if cumulative && !hasPrev && evSeq > 0 && s.ctrl != nil {
		seeded, hasSeeded = s.findPriorCumulativeUsage(ctx, sessionID, adapter, model, evSeq)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	toAdd := u
	if cumulative {
		if s.lastCumulativeUsage == nil {
			s.lastCumulativeUsage = make(map[string]cumulativeUsageSnapshot)
		}
		prev, exists := s.lastCumulativeUsage[sessionID]
		if !exists && hasSeeded {
			prev = cumulativeUsageSnapshot{Adapter: adapter, Usage: seeded}
			exists = true
		}
		if exists && strings.EqualFold(prev.Adapter, adapter) && u.TotalTokens >= prev.Usage.TotalTokens {
			toAdd = diffCumulativeUsage(prev.Usage, u, adapter, model)
		}
		s.lastCumulativeUsage[sessionID] = cumulativeUsageSnapshot{Adapter: adapter, Usage: u}
	}

	if toAdd.TotalTokens > 0 {
		addTurnUsage(&turn.TurnUsage, toAdd)
		if markActivity {
			turn.LastActivityAt = time.Now()
		}
		turn.Dirty = true
	}
}

func parseFeishuUsageMap(m map[string]any, adapter, model string) (core.TokenUsage, bool) {
	if len(m) == 0 {
		return core.TokenUsage{}, false
	}
	var u core.TokenUsage
	if _, hasCanonicalUncached := m["uncached_input"]; hasCanonicalUncached {
		u.UncachedInput = int64FromMap(m, "uncached_input")
		u.CacheRead = int64FromMap(m, "cache_read", "cached_input_tokens", "cache_read_tokens", "cache_read_input_tokens", "cached_tokens", "cacheRead")
		u.CacheWrite = int64FromMap(m, "cache_write", "cache_write_tokens", "cache_write_input_tokens", "cache_creation_input_tokens", "cacheWrite")
		u.Output = int64FromMap(m, "output", "output_tokens", "response_output_tokens", "completion_tokens")
		u.Reasoning = int64FromMap(m, "reasoning", "reasoning_tokens", "reasoning_output_tokens", "thinking_output_tokens")
	} else {
		inVal := int64FromMap(m, "input_tokens", "prompt_tokens", "input")
		u.CacheRead = int64FromMap(m, "cache_read", "cached_input_tokens", "cache_read_tokens", "cache_read_input_tokens", "cached_tokens", "cacheRead")
		u.CacheWrite = int64FromMap(m, "cache_write", "cache_write_tokens", "cache_write_input_tokens", "cache_creation_input_tokens", "cacheWrite")
		if strings.EqualFold(strings.TrimSpace(adapter), "codex") || m["cached_input_tokens"] != nil {
			uncached := inVal - u.CacheRead - u.CacheWrite
			if uncached < 0 {
				uncached = inVal
			}
			u.UncachedInput = uncached
		} else {
			u.UncachedInput = inVal
		}
		u.Output = int64FromMap(m, "output", "output_tokens", "response_output_tokens", "completion_tokens")
		u.Reasoning = int64FromMap(m, "reasoning", "reasoning_tokens", "reasoning_output_tokens", "thinking_output_tokens")
	}
	u.TotalTokens = int64FromMap(m, "total_tokens")
	u.ContextTokens = int64FromMap(m, "context_tokens")
	u.ContextWindow = int64FromMap(m, "context_window")
	u.CostUSD = float64FromMap(m, "cost_usd")
	if math.IsNaN(u.CostUSD) || math.IsInf(u.CostUSD, 0) || u.CostUSD < 0 {
		u.CostUSD = 0
	}
	// CLI drivers (agy/codex/claude) emit EventWorkerUsage with empty `model`, which pre-computes
	// `cost_usd` using the adapter's default flagship pricing. When the session's actual model is
	// known, re-price if `cost_usd` matches that adapter-default estimate.
	evModel, _ := m["model"].(string)
	if strings.TrimSpace(evModel) == "" && strings.TrimSpace(model) != "" && u.CostUSD > 0 {
		defaultEst := core.EstimateCostUSD(adapter, "", u)
		if math.Abs(u.CostUSD-defaultEst) <= 1e-5 {
			u.CostUSD = 0
		}
	}
	u.Normalize(adapter, model)
	if u.TotalTokens <= 0 {
		return core.TokenUsage{}, false
	}
	return u, true
}

func addTurnUsage(dst *core.TokenUsage, src core.TokenUsage) {
	if dst == nil || src.TotalTokens <= 0 {
		return
	}
	dst.UncachedInput += src.UncachedInput
	dst.CacheRead += src.CacheRead
	dst.CacheWrite += src.CacheWrite
	dst.Output += src.Output
	dst.Reasoning += src.Reasoning
	dst.TotalTokens += src.TotalTokens
	if src.ContextTokens > 0 {
		dst.ContextTokens = src.ContextTokens
	}
	if src.ContextWindow > 0 {
		dst.ContextWindow = src.ContextWindow
	}
	dst.CostUSD = math.Round((dst.CostUSD+src.CostUSD)*1e6) / 1e6
}

func int64FromMap(m map[string]any, keys ...string) int64 {
	if len(m) == 0 {
		return 0
	}
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case float64:
			return int64(x)
		case int64:
			return x
		case int:
			return int64(x)
		case json.Number:
			if n, err := x.Int64(); err == nil {
				return n
			}
		}
	}
	return 0
}

func float64FromMap(m map[string]any, keys ...string) float64 {
	if len(m) == 0 {
		return 0
	}
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case float64:
			return x
		case int64:
			return float64(x)
		case int:
			return float64(x)
		case json.Number:
			if f, err := x.Float64(); err == nil {
				return f
			}
		}
	}
	return 0
}
