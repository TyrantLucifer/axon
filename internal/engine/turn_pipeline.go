package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/surface"
	"github.com/TyrantLucifer/axon/internal/worker"
	"github.com/TyrantLucifer/axon/internal/worker/cli"
)

func (m *Manager) SendPrompt(ctx context.Context, sessionID, surfaceName, text string) error {
	_, err := m.SendPromptWithMode(ctx, sessionID, surfaceName, text, "auto")
	return err
}

// SendPromptWithMode sends a prompt immediately when idle, or when busy either queues it ("auto"/"queue")
// or interrupts the currently running turn and executes it next ("interrupt").
func (m *Manager) SendPromptWithMode(ctx context.Context, sessionID, surfaceName, text, mode string) (bool, error) {
	return m.SendPromptWithAttachments(ctx, sessionID, surfaceName, text, mode, nil)
}

// SendPromptWithAttachments sends a prompt (with optional uploaded images/files) to the session.
func (m *Manager) SendPromptWithAttachments(ctx context.Context, sessionID, surfaceName, text, mode string, attachments []core.Attachment) (bool, error) {
	if m.isDraining() {
		return m.deferPromptDuringDrain(ctx, sessionID, surfaceName, text, mode, false, "", attachments)
	}
	text = strings.TrimSpace(text)
	if text == "" && len(attachments) == 0 {
		return false, fmt.Errorf("prompt text must not be empty")
	}
	if surfaceName == "" {
		surfaceName = "web"
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "auto"
	}

	// Support inline `/switch <worker> [optional follow-up prompt]` from any surface.
	var (
		heldReplaySlot bool
		replaySlot     *runtimeSlot
	)
	if strings.HasPrefix(text, "/switch ") {
		if isReplayNoDefer(ctx) {
			s, sErr := m.getOrCreateSlot(sessionID)
			if sErr != nil {
				return false, sErr
			}
			s.mu.Lock()
			busy := s.running || s.dispatching || s.rolloverInProgress
			if !busy {
				s.dispatching = true
				s.stopRequested = false
				heldReplaySlot = true
				replaySlot = s
			}
			s.mu.Unlock()
			if busy {
				return false, errSessionBusyDuringReplay
			}
			defer func() {
				if heldReplaySlot && replaySlot != nil {
					replaySlot.mu.Lock()
					replaySlot.dispatching = false
					replaySlot.mu.Unlock()
				}
			}()
		}
		rest := strings.TrimSpace(strings.TrimPrefix(text, "/switch "))
		parts := strings.SplitN(rest, " ", 2)
		targetWorker := strings.TrimSpace(parts[0])
		if err := m.SwitchWorker(ctx, sessionID, targetWorker); err != nil {
			return false, err
		}
		if (len(parts) == 1 || strings.TrimSpace(parts[1]) == "") && len(attachments) == 0 {
			return false, nil
		}
		if len(parts) > 1 {
			text = strings.TrimSpace(parts[1])
		} else {
			text = ""
		}
	}

	// Server-side compliance guardrail check on outgoing prompt text (blocks only under strict mode/rule).
	if m.store != nil {
		if sess, sErr := m.store.GetSession(ctx, sessionID); sErr == nil {
			evalRes := m.EvaluateRouting(ctx, routing.EvalRequest{
				Surface:        surfaceName,
				ProjectID:      sess.ProjectID,
				CurrentZone:    sess.Zone,
				ExplicitEngine: sess.ActiveWorker.AdapterName,
				PromptText:     text,
			})
			if evalRes.GuardAction == routing.GuardBlock {
				return false, fmt.Errorf("%s", evalRes.GuardMessage)
			}
		}
	}

	if heldReplaySlot {
		// Ownership of slot.dispatching=true transfers to dispatchPromptNow's defer.
		heldReplaySlot = false
		if err := m.dispatchPromptNow(ctx, sessionID, surfaceName, text, attachments); err != nil {
			return false, err
		}
		return false, nil
	}

	slot, err := m.getOrCreateSlot(sessionID)
	if err != nil {
		return false, err
	}

	slot.mu.Lock()
	isBusy := slot.running || slot.dispatching || slot.rolloverInProgress
	rollover := slot.rolloverInProgress
	activeHandle := slot.handle
	if isBusy {
		if isReplayNoDefer(ctx) {
			slot.mu.Unlock()
			return false, errSessionBusyDuringReplay
		}
		var metaCopy *core.ExecutionMeta
		if meta, ok := core.ExecutionMetaFromContext(ctx); ok {
			m := meta
			metaCopy = &m
		}
		entry := queuedPromptEntry{
			ID:          newQueueID(),
			requestID:   core.PromptRequestIDFromContext(ctx),
			publicGroup: core.PromptIsPublicGroupFromContext(ctx),
			execMeta:    metaCopy,
			Text:        text,
			Surface:     surfaceName,
			Attachments: append([]core.Attachment(nil), attachments...),
			CreatedAt:   time.Now().UTC(),
		}
		if mode == "interrupt" {
			// Put interrupting prompt at the front of the queue and cancel active turn;
			// pumpWorkerEvents will dispatch it immediately once the cancelled process exits.
			slot.stopRequested = false
			slot.stalled = false
			slot.stallAlerts = 0
			slot.stallDiagnosis = ""
			slot.queue = append([]queuedPromptEntry{entry}, slot.queue...)
			slot.mu.Unlock()
			if activeHandle != nil && !rollover {
				_ = activeHandle.Cancel(ctx)
			}
			return false, nil
		}
		// Queue mode ("auto" or "queue")
		slot.queue = append(slot.queue, entry)
		slot.mu.Unlock()
		return true, nil
	}
	slot.dispatching = true
	slot.stopRequested = false
	slot.mu.Unlock()

	if err := m.dispatchPromptNow(ctx, sessionID, surfaceName, text, attachments); err != nil {
		return false, err
	}
	return false, nil
}

// popNextQueuedPromptLocked pops the head of slot.queue; when multiple queued feishu-auto-alert
// prompts are waiting consecutively for a busy SuperBrain, coalesces them into a single batch
// prompt so the brain sees the whole burst at once and decides what to merge vs split.
func popNextQueuedPromptLocked(slot *runtimeSlot) (queuedPromptEntry, bool) {
	if len(slot.queue) == 0 {
		return queuedPromptEntry{}, false
	}
	first := slot.queue[0]
	slot.queue = slot.queue[1:]
	if first.Surface != "feishu-auto-alert" {
		return first, true
	}
	var merged []queuedPromptEntry
	merged = append(merged, first)
	for len(slot.queue) > 0 && slot.queue[0].Surface == "feishu-auto-alert" && len(merged) < 10 {
		merged = append(merged, slot.queue[0])
		slot.queue = slot.queue[1:]
	}
	if len(merged) == 1 {
		return first, true
	}
	var b strings.Builder
	fmt.Fprintf(&b, "【排队期间合并收拢的 %d 批飞书监控告警 · 请统一评估】\n请结合近期已定界结论自主判断哪些同根因合查、哪些异根因分查、哪些可复用已有结论免重查：\n\n", len(merged))
	for i, it := range merged {
		fmt.Fprintf(&b, "--- 告警 #%d (%s) ---\n%s\n\n", i+1, it.CreatedAt.Format("15:04:05"), strings.TrimSpace(it.Text))
	}
	first.Text = strings.TrimSpace(b.String())
	return first, true
}

func (m *Manager) dispatchPromptNow(ctx context.Context, sessionID, surfaceName, text string, attachments []core.Attachment) error {
	slot, err := m.getOrCreateSlot(sessionID)
	if err != nil {
		return err
	}
	defer func() {
		var nextItem *queuedPromptEntry
		slot.mu.Lock()
		slot.dispatching = false
		if !slot.running && !slot.stopRequested && !slot.rolloverInProgress && len(slot.queue) > 0 {
			if item, ok := popNextQueuedPromptLocked(slot); ok {
				nextItem = &item
				slot.dispatching = true
			}
		} else if !slot.running {
			slot.stopRequested = false
		}
		slot.mu.Unlock()
		if nextItem != nil {
			go func(item queuedPromptEntry) {
				nextCtx := item.contextFrom(context.Background())
				if dErr := m.dispatchPromptNow(nextCtx, sessionID, item.Surface, item.Text, item.Attachments); dErr != nil {
					m.failFollowUpRunIfAny(item.requestID, dErr)
				}
			}(*nextItem)
		}
	}()

	sess, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}

	// Detect fresh non-super session first turn BEFORE appending EventUserMessage so we can hydrate
	// relevant World Model context into the worker prompt without polluting the stored user message.
	isFirstUserTurn := false
	if !sess.IsSuper && sess.ActiveWorker.NativeSessionID == "" && strings.TrimSpace(text) != "" {
		if evs, rErr := slot.log.Replay(0); rErr == nil {
			hasUserMsg := false
			for _, ev := range evs {
				if ev.Type == core.EventUserMessage {
					hasUserMsg = true
					break
				}
			}
			isFirstUserTurn = !hasUserMsg
		}
	}

	callbackID, _ := ctx.Value(callbackKey{}).(string)
	reqID := core.PromptRequestIDFromContext(ctx)
	payloadObj := map[string]any{"text": text}
	if callbackID != "" {
		payloadObj["delivery_id"] = callbackID
	}
	if reqID != "" {
		payloadObj["request_id"] = reqID
	}
	if len(attachments) > 0 {
		payloadObj["attachments"] = attachments
	}
	userPayload, _ := json.Marshal(payloadObj)
	userEv, err := m.appendAndPublish(slot, core.CanonicalEvent{
		SessionID:     sessionID,
		Type:          core.EventUserMessage,
		SourceSurface: surfaceName,
		Worker:        sess.ActiveWorker.AdapterName,
		Payload:       userPayload,
	})
	if err != nil {
		return err
	}

	// Run unified local-first recall BEFORE ensureWorkerRunning so high-confidence auto-project
	// binding can mount the target repository directory before the worker starts!
	var recallInjected string
	isPubGroup := core.PromptIsPublicGroupFromContext(ctx)
	if !isPubGroup && m.store != nil {
		if pub, _, pErr := m.store.ResolveSessionPublicGroup(ctx, sess.ID); pErr == nil && pub {
			isPubGroup = true
		}
	}
	if !sess.IsSuper && surfaceName != "delegation" && strings.TrimSpace(text) != "" {
		slot.mu.Lock()
		existingInjected := make(map[string]bool, len(slot.injectedKeys))
		for k, v := range slot.injectedKeys {
			existingInjected[k] = v
		}
		slot.mu.Unlock()

		rr := m.RunUnifiedRecall(ctx, &sess, text, isFirstUserTurn, isPubGroup, existingInjected)
		if strings.TrimSpace(rr.InjectedText) != "" {
			recallInjected = rr.InjectedText
		}
		if len(rr.InjectedKeys) > 0 {
			slot.mu.Lock()
			if slot.injectedKeys == nil {
				slot.injectedKeys = make(map[string]bool)
			}
			for _, k := range rr.InjectedKeys {
				slot.injectedKeys[k] = true
			}
			slot.mu.Unlock()
		}
	}

	handle, err := m.ensureWorkerRunning(ctx, &sess, slot)
	if err != nil {
		return err
	}

	if id, _ := ctx.Value(delegationKey{}).(string); id != "" {
		if !m.recoveryAllowed() {
			return core.ErrDeferredForUpgrade
		}
		if err := m.store.BeginDelegation(ctx, id, m.bootID); err != nil {
			return err
		}
	}
	if callbackID != "" {
		if err := m.beginCallback(ctx, callbackID); err != nil {
			return err
		}
	}
	now := time.Now().UTC()
	slot.mu.Lock()
	if slot.stopRequested {
		slot.mu.Unlock()
		m.finishCallback(sessionID, callbackID, false)
		return context.Canceled
	}
	slot.callbackID = callbackID
	slot.running = true
	slot.activeRequestID = reqID
	slot.activeTurnStartSeq = userEv.Seq
	slot.activeTurnOrigin = surfaceName
	slot.turnGeneration++
	slot.dispatching = false
	slot.phase = "thinking"
	slot.activeTool = ""
	slot.startedAt = now
	slot.firstTokenAt = time.Time{}
	slot.lastActivity = now
	slot.lastSubagentActivity = time.Time{}
	slot.activeBatchID = ""
	slot.mu.Unlock()

	// Refresh user-editable metadata (e.g. concurrent manual category lock or rename during
	// worker startup) before persisting running status and clearing unlocked auto-noise tags.
	if latest, gErr := m.store.GetSession(ctx, sessionID); gErr == nil {
		sess.Category = latest.Category
		sess.CategoryLocked = latest.CategoryLocked
		sess.Tags = latest.Tags
		sess.Title = latest.Title
		sess.TitleLocked = latest.TitleLocked
		sess.Pinned = latest.Pinned
		sess.ProjectID = latest.ProjectID
		sess.ProjectLocked = latest.ProjectLocked
	}
	sess.Status = core.SessionRunning
	if !sess.CategoryLocked && sess.Category == core.SessionCategoryNoise {
		sess.Category = ""
		sess.Tags = nil
	}
	titleSeed := text
	if titleSeed == "" && len(attachments) > 0 {
		titleSeed = "附件：" + attachments[0].Name
	}
	if sess.Title == "" || sess.Title == sess.ID || sess.Title == "新对话" || sess.Title == "未命名会话" {
		sess.Title = truncateRunes(strings.ReplaceAll(titleSeed, "\n", " "), 48)
	}
	_ = m.store.UpdateSession(ctx, sess)
	if existing, err := m.store.GetSummariesByIDs(ctx, []string{sessionID}); err == nil {
		if _, ok := existing[sessionID]; !ok {
			_ = m.store.UpsertSummary(ctx, sessionID, sess.Title, sess.Zone, "[user] "+truncateRunes(titleSeed, 240))
		}
	}
	go m.IndexSessionTimeline(context.Background(), sessionID)

	promptForWorker := text
	var pendingDeltaCursor time.Time
	if recallInjected != "" {
		promptForWorker = recallInjected + "\n\n" + text
	} else if sess.IsSuper && surfaceName != "super_callback" && strings.TrimSpace(text) != "" {
		slot.mu.Lock()
		lastDelivered := slot.lastDeliveredOutcomeAt
		slot.mu.Unlock()
		if pulse, newest := m.buildSuperDeltaPulse(ctx, sess, lastDelivered); !newest.IsZero() {
			pendingDeltaCursor = newest
			if strings.TrimSpace(pulse) != "" {
				promptForWorker = pulse + "\n\n" + text
			}
		}
	}
	workerPrompt := formatPromptWithAttachments(promptForWorker, attachments)
	if err := handle.Prompt(ctx, worker.PromptInput{
		Text:          workerPrompt,
		SourceSurface: surfaceName,
		Attachments:   attachments,
	}); err != nil {
		slot.mu.Lock()
		slot.running = false
		slot.activeRequestID = ""
		slot.callbackID = ""
		slot.phase = ""
		slot.activeTool = ""
		slot.mu.Unlock()
		sess.Status = core.SessionIdle
		_ = m.store.UpdateSession(ctx, sess)
		m.finishCallback(sessionID, callbackID, false)
		return err
	}
	// Commit SuperBrain incremental delta cursor ONLY AFTER the worker accepted the prompt.
	if !pendingDeltaCursor.IsZero() {
		slot.mu.Lock()
		if pendingDeltaCursor.After(slot.lastDeliveredOutcomeAt) {
			slot.lastDeliveredOutcomeAt = pendingDeltaCursor
		}
		slot.mu.Unlock()
	}
	if callbackID != "" {
		if _, err := m.store.AdvanceCallback(context.Background(), callbackID, "sending", m.bootID, "accepted", m.bootID, ""); err != nil {
			log.Printf("accept callback %s: %v", callbackID, err)
		}
	}
	return nil
}

func (m *Manager) CancelTurn(ctx context.Context, sessionID string) error {
	slot, err := m.getOrCreateSlot(sessionID)
	if err != nil {
		return err
	}
	slot.mu.Lock()
	slot.stopRequested = true
	turnGen := slot.turnGeneration
	slot.stoppedTurnGeneration = turnGen
	var waiters []*syncWaiterEntry
	if slot.syncWaiters != nil {
		waiters = slot.syncWaiters[turnGen]
		delete(slot.syncWaiters, turnGen)
	}
	h := slot.handle
	wasRunning := slot.running
	slot.mu.Unlock()

	if len(waiters) > 0 {
		m.cascadeCancelSyncWaiters(ctx, sessionID, waiters)
	}

	if h != nil && wasRunning {
		return h.Cancel(ctx)
	}
	slot.mu.Lock()
	slot.running = false
	slot.phase = ""
	slot.activeTool = ""
	if !slot.dispatching {
		slot.stopRequested = false
	}
	slot.mu.Unlock()
	if cur, err := m.store.GetSession(ctx, sessionID); err == nil && cur.Status == core.SessionRunning {
		cur.Status = core.SessionIdle
		_ = m.store.UpdateSession(ctx, cur)
	}
	return nil
}

func (m *Manager) RemoveQueuedPrompt(_ context.Context, sessionID, queueID string) error {
	slot, err := m.getOrCreateSlot(sessionID)
	if err != nil {
		return err
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	for i, q := range slot.queue {
		if q.ID == queueID {
			slot.queue = append(slot.queue[:i], slot.queue[i+1:]...)
			return nil
		}
	}
	return fmt.Errorf("queued prompt %q not found", queueID)
}

func (m *Manager) PromoteQueuedPrompt(ctx context.Context, sessionID, queueID string) error {
	slot, err := m.getOrCreateSlot(sessionID)
	if err != nil {
		return err
	}
	slot.mu.Lock()
	idx := -1
	for i, q := range slot.queue {
		if q.ID == queueID {
			idx = i
			break
		}
	}
	if idx < 0 {
		slot.mu.Unlock()
		return fmt.Errorf("queued prompt %q not found", queueID)
	}
	item := slot.queue[idx]
	slot.queue = append(slot.queue[:idx], slot.queue[idx+1:]...)
	isBusy := slot.running || slot.dispatching || slot.rolloverInProgress
	rollover := slot.rolloverInProgress
	h := slot.handle
	if isBusy {
		slot.stopRequested = false
		slot.queue = append([]queuedPromptEntry{item}, slot.queue...)
		slot.mu.Unlock()
		if h != nil && !rollover {
			_ = h.Cancel(ctx)
		}
		return nil
	}
	slot.dispatching = true
	slot.stopRequested = false
	slot.mu.Unlock()
	nextCtx := item.contextFrom(ctx)
	return m.dispatchPromptNow(nextCtx, sessionID, item.Surface, item.Text, item.Attachments)
}

func (m *Manager) GetSessionRuntime(_ context.Context, sessionID string) surface.SessionRuntimeState {
	m.mu.RLock()
	slot := m.slots[sessionID]
	m.mu.RUnlock()

	st := surface.SessionRuntimeState{
		Queue: []surface.QueuedPrompt{},
	}
	if slot == nil {
		return st
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	st.Running = slot.running || slot.dispatching || slot.rolloverInProgress
	st.Phase = slot.phase
	st.ActiveTool = slot.activeTool
	if !slot.startedAt.IsZero() && slot.running {
		st.StartedAt = slot.startedAt.Format(time.RFC3339)
	}
	if !slot.lastActivity.IsZero() && slot.running {
		st.LastActivity = slot.lastActivity.Format(time.RFC3339)
	}
	if slot.running && slot.stalled {
		st.Stalled = true
		st.StallDiagnosis = slot.stallDiagnosis
		ref := slot.lastActivity
		if ref.IsZero() {
			ref = slot.startedAt
		}
		if !ref.IsZero() {
			st.SilentSec = int64(time.Since(ref).Seconds())
		}
	}
	if len(slot.queue) > 0 {
		st.Queue = make([]surface.QueuedPrompt, len(slot.queue))
		for i, q := range slot.queue {
			st.Queue[i] = surface.QueuedPrompt{
				ID:        q.ID,
				Text:      q.Text,
				Surface:   q.Surface,
				CreatedAt: q.CreatedAt.Format(time.RFC3339),
			}
		}
	}
	return st
}

func (m *Manager) ResolveApproval(ctx context.Context, sessionID, approvalID string, decision core.ApprovalDecision) error {
	slot, err := m.getOrCreateSlot(sessionID)
	if err != nil {
		return err
	}
	slot.mu.Lock()
	h := slot.handle
	slot.mu.Unlock()
	if h == nil {
		return fmt.Errorf("no active worker running for session %q", sessionID)
	}
	return h.RespondApproval(ctx, approvalID, decision)
}

func (m *Manager) buildSessionBaseContext(ctx context.Context, sess core.Session, resolvedMounts []core.WorkspaceMount) string {
	var parts []string
	if sess.IsSuper {
		if superTxt := m.buildSuperRouterContextForSession(ctx, sess); superTxt != "" {
			parts = append(parts, superTxt)
		}
	}
	if sess.AgentPresetID != "" {
		if preset, pErr := m.GetAgentPreset(sess.AgentPresetID); pErr == nil {
			if pTxt := FormatAgentPresetContext(preset); pTxt != "" {
				parts = append(parts, pTxt)
			}
		}
	}
	if sess.ProjectID != "" {
		if proj, pErr := m.store.GetProject(ctx, sess.ProjectID); pErr == nil && (strings.TrimSpace(proj.Instructions) != "" || len(resolvedMounts) > 1) {
			parts = append(parts, formatProjectContextPrompt(proj, resolvedMounts))
		}
	}
	isPublicGroup := core.PromptIsPublicGroupFromContext(ctx)
	if !isPublicGroup && m.store != nil && strings.TrimSpace(sess.ID) != "" {
		if pub, _, pErr := m.store.ResolveSessionPublicGroup(ctx, sess.ID); pErr == nil && pub {
			isPublicGroup = true
		}
	}
	if tier1 := m.buildTier1AlwaysAndProjectMap(ctx, sess, isPublicGroup); tier1 != "" {
		parts = append(parts, tier1)
	}
	if !isPublicGroup {
		if memCtx := m.buildMemoryIndexContext(ctx, sess); memCtx != "" {
			parts = append(parts, memCtx)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (m *Manager) ensureWorkerRunning(ctx context.Context, sess *core.Session, slot *runtimeSlot) (worker.WorkerHandle, error) {
	slot.mu.Lock()
	defer slot.mu.Unlock()

	if slot.handle != nil && slot.adapter == sess.ActiveWorker.AdapterName {
		m.TouchSessionWorkerGrants(sess.ID)
		return slot.handle, nil
	}
	if slot.handle != nil {
		_ = slot.handle.Close()
		slot.handle = nil
		m.RevokeSessionWorkerGrants(sess.ID)
	}

	resolvedMounts := m.resolveSessionMounts(ctx, *sess)
	primaryWorkdir := sess.WorktreePath
	if primaryWorkdir == "" && len(resolvedMounts) > 0 {
		primaryWorkdir = resolvedMounts[0].EffectivePath()
	}
	var extraDirs []string
	if len(resolvedMounts) > 1 {
		seen := map[string]bool{primaryWorkdir: true}
		for _, mt := range resolvedMounts {
			p := mt.EffectivePath()
			if p != "" && !seen[p] {
				seen[p] = true
				extraDirs = append(extraDirs, p)
			}
		}
	}

	handoffCtx := slot.handoff
	var extraEnv []string
	if z := strings.TrimSpace(sess.Zone); z != "" {
		extraEnv = append(extraEnv, "AXON_SESSION_ZONE="+z)
	}
	if sess.IsSuper {
		if rDir, rErr := m.EnsureRouterManual(); rErr == nil && rDir != "" && primaryWorkdir == "" {
			primaryWorkdir = rDir
		}
		extraEnv = append(extraEnv, m.superRouterExtraEnv(sess.ID)...)
	}
	if handoffCtx == "" && sess.ActiveWorker.NativeSessionID == "" {
		if pending, ok := core.ReadPendingHandoffFile(m.sessionDir(sess.ID)); ok {
			handoffCtx = pending
		} else {
			handoffCtx = m.buildSessionBaseContext(ctx, *sess, resolvedMounts)
		}
	}

	sessionID := sess.ID
	var (
		adapterName string
		handle      worker.WorkerHandle
	)
	if sess.NodeID != "" && sess.NodeID != "local" {
		hub := m.NodeHub()
		if hub == nil || !hub.IsOnline(sess.NodeID) {
			return nil, fmt.Errorf("remote node %q is offline; run `axon node join` on that machine", sess.NodeID)
		}
		adapterName = sess.ActiveWorker.AdapterName
		if adapterName == "" {
			adapterName = m.DefaultWorkerName()
		}
		onNative := func(nativeID string) {
			if nativeID == "" {
				return
			}
			cur, err := m.store.GetSession(context.Background(), sessionID)
			if err != nil || cur.ActiveWorker.AdapterName != adapterName {
				return
			}
			if cur.ActiveWorker.NativeSessionID != nativeID {
				cur.ActiveWorker.NativeSessionID = nativeID
				_ = m.store.UpdateSession(context.Background(), cur)
			}
		}
		handle = newRemoteWorkerHandle(hub, *sess, adapterName, primaryWorkdir, extraDirs, handoffCtx, onNative)
	} else {
		adapter, err := m.getAdapter(sess.ActiveWorker.AdapterName)
		if err != nil {
			return nil, err
		}
		adapterName = adapter.Name()
		localAddr := strings.TrimRight(strings.TrimSpace(m.LocalServerAddr()), "/")
		workerMCPURL := ""
		if localAddr != "" {
			workerMCPURL = localAddr + "/api/v1/worker-mcp"
		}
		grant := m.IssueWorkerGrant(sessionID, adapterName, sess.Zone)
		// Only inject per-session WorkerGrant env vars for non-SharedDaemon processes
		// (e.g. pi, claude). SharedDaemon adapters (gemini ACP, codex app-server)
		// receive WorkerMCPURL + WorkerGrantToken via per-session RPC params so pool keys
		// remain identical across normal sessions.
		adapterExtraEnv := extraEnv
		if !adapter.Capabilities().SupportsACP && adapterName != "codex" && workerMCPURL != "" && grant.TokenID != "" {
			adapterExtraEnv = append(append([]string(nil), extraEnv...),
				"AXON_WORKER_MCP_URL="+workerMCPURL,
				"AXON_WORKER_GRANT="+grant.TokenID,
			)
		}
		handle, err = adapter.Start(ctx, worker.StartWorkerReq{
			SessionID:        sessionID,
			Workdir:          primaryWorkdir,
			ExtraDirs:        extraDirs,
			Model:            sess.ActiveWorker.Model,
			ThinkingLevel:    sess.ActiveWorker.ThinkingLevel,
			NativeSessionID:  sess.ActiveWorker.NativeSessionID,
			HandoffContext:   handoffCtx,
			MCPServerAddr:    localAddr,
			WorkerMCPURL:     workerMCPURL,
			WorkerGrantToken: grant.TokenID,
			ExtraEnv:         adapterExtraEnv,
			OnNativeSessionID: func(nativeID string) {
				if nativeID == "" {
					return
				}
				cur, err := m.store.GetSession(context.Background(), sessionID)
				if err != nil || cur.ActiveWorker.AdapterName != adapterName {
					return
				}
				if cur.ActiveWorker.NativeSessionID != nativeID {
					cur.ActiveWorker.NativeSessionID = nativeID
					_ = m.store.UpdateSession(context.Background(), cur)
				}
			},
		})
		if err != nil {
			return nil, fmt.Errorf("start worker %q: %w", adapter.Name(), err)
		}
	}

	slot.handle = handle
	slot.adapter = adapterName
	slot.handoff = ""
	core.ClearPendingHandoffFile(m.sessionDir(sess.ID))

	if nid := handle.NativeSessionID(); nid != "" && nid != sess.ActiveWorker.NativeSessionID {
		sess.ActiveWorker.NativeSessionID = nid
		_ = m.store.UpdateSession(ctx, *sess)
	}

	go m.pumpWorkerEvents(sess.ID, adapterName, slot, handle)
	return handle, nil
}

type TurnOutcome string

const (
	TurnOutcomeNone        TurnOutcome = ""
	TurnOutcomeCompleted   TurnOutcome = "completed"
	TurnOutcomeInterrupted TurnOutcome = "interrupted"
	TurnOutcomeFailed      TurnOutcome = "failed"
)

func parseNoticeTurnOutcome(payload json.RawMessage) (TurnOutcome, string) {
	if len(payload) == 0 {
		return TurnOutcomeNone, ""
	}
	var p struct {
		Outcome string `json:"outcome"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return TurnOutcomeNone, ""
	}
	switch strings.ToLower(strings.TrimSpace(p.Outcome)) {
	case "completed":
		return TurnOutcomeCompleted, p.Message
	case "interrupted":
		return TurnOutcomeInterrupted, p.Message
	case "failed":
		return TurnOutcomeFailed, p.Message
	}
	msg := p.Message
	switch {
	case strings.Contains(msg, "turn completed"):
		return TurnOutcomeCompleted, msg
	case strings.Contains(msg, "turn interrupted"):
		return TurnOutcomeInterrupted, msg
	case strings.Contains(msg, "exited with error") || strings.Contains(msg, "failed"):
		return TurnOutcomeFailed, msg
	default:
		return TurnOutcomeNone, msg
	}
}

func (m *Manager) pumpWorkerEvents(sessionID, adapterName string, slot *runtimeSlot, handle worker.WorkerHandle) {
	defer func() {
		slot.mu.Lock()
		wasRunning := slot.running && (slot.handle == nil || slot.handle == handle)
		var interruptedCallback string
		var interruptedReqID string
		if wasRunning {
			interruptedCallback = slot.callbackID
			interruptedReqID = slot.activeRequestID
			slot.callbackID = ""
			slot.activeRequestID = ""
			slot.running = false
			slot.phase = ""
			slot.activeTool = ""
			slot.stalled = false
			slot.stallAlerts = 0
			slot.stallDiagnosis = ""
			slot.stopRequested = false
		}
		if slot.handle == handle {
			slot.handle = nil
			slot.adapter = ""
		}
		slot.mu.Unlock()

		m.finishCallback(sessionID, interruptedCallback, false)
		if wasRunning && interruptedReqID != "" {
			go m.finishFollowUpRunIfAny(sessionID, interruptedReqID)
		}
		if wasRunning && m.store != nil {
			_ = m.store.UpdateSessionStatusIf(context.Background(), sessionID, core.SessionRunning, core.SessionIdle)
		}
	}()

	for ev := range handle.Events() {
		ev.SessionID = sessionID
		ev.Worker = adapterName

		// Pre-route native subagent inner events BEFORE appendAndPublish so they
		// never pollute the parent session's events.jsonl, EventBus, or token totals.
		if ev.Type == core.EventSubagentEvent {
			touchRunningSlotActivity(slot, time.Now().UTC(), true)
			m.ingestSubagentEvent(sessionID, ev)
			continue
		}

		// Suppress redundant CLI-level silence heartbeats while a native or managed
		// subagent is actively emitting progress for this parent turn.
		if ev.Type == core.EventSystemNotice && isWorkerSilenceHeartbeatNotice(ev.Payload) {
			slot.mu.Lock()
			recentSubagent := slot.running && !slot.lastSubagentActivity.IsZero() && time.Since(slot.lastSubagentActivity) < subagentSilenceSuppressionWindow
			slot.mu.Unlock()
			if recentSubagent {
				continue
			}
		}

		persisted, _ := m.appendAndPublish(slot, ev)

		now := time.Now().UTC()
		switch ev.Type {
		case core.EventSubagentLifecycle:
			touchRunningSlotActivity(slot, now, true)

		case core.EventWorkerUsage:
			slot.mu.Lock()
			turnStart := slot.startedAt
			firstTok := slot.firstTokenAt
			slot.mu.Unlock()
			m.recordLiveUsageEvent(sessionID, adapterName, persisted.Seq, ev.Timestamp, turnStart, firstTok, ev.Payload)

		case core.EventWorkerToolCall:
			var payload map[string]any
			toolDesc := ""
			if json.Unmarshal(ev.Payload, &payload) == nil {
				t, _ := payload["title"].(string)
				s, _ := payload["summary"].(string)
				if t != "" && s != "" {
					toolDesc = t + " · " + s
				} else if s != "" {
					toolDesc = s
				} else if name, _ := payload["tool"].(string); name != "" {
					toolDesc = name
				}
			}
			slot.mu.Lock()
			slot.phase = "tool_running"
			slot.activeTool = toolDesc
			slot.lastActivity = now
			slot.stalled = false
			slot.stallAlerts = 0
			slot.stallDiagnosis = ""
			slot.mu.Unlock()
			if toolDesc != "" {
				go m.notifyChildDelegationProgress(sessionID, toolDesc, persisted.Seq)
			}

		case core.EventWorkerToolResult:
			var payload map[string]any
			isPartial := false
			if json.Unmarshal(ev.Payload, &payload) == nil {
				isPartial, _ = payload["is_partial"].(bool)
			}
			slot.mu.Lock()
			slot.lastActivity = now
			slot.stalled = false
			slot.stallAlerts = 0
			slot.stallDiagnosis = ""
			if !isPartial {
				slot.phase = "thinking"
				slot.activeTool = ""
			}
			slot.mu.Unlock()

		case core.EventWorkerDelta:
			slot.mu.Lock()
			if slot.firstTokenAt.IsZero() && !slot.startedAt.IsZero() {
				slot.firstTokenAt = now
			}
			slot.phase = "responding"
			slot.activeTool = ""
			slot.lastActivity = now
			slot.stalled = false
			slot.stallAlerts = 0
			slot.stallDiagnosis = ""
			slot.mu.Unlock()

		case core.EventSystemNotice:
			outcome, _ := parseNoticeTurnOutcome(ev.Payload)
			if outcome != TurnOutcomeNone {
				// For Codex turns that generated images/videos via built-in Extension tools,
				// codex exec --json omits the Extension item on stdout and writes it to the rollout;
				// emit any newly created media live before finalizing the turn.
				if adapterName == "codex" && outcome == TurnOutcomeCompleted {
					m.emitNewCodexMedia(sessionID, slot)
				}
				var nextItem *queuedPromptEntry
				var finishedBatchID string
				slot.mu.Lock()
				slot.running = false
				slot.phase = ""
				slot.activeTool = ""
				slot.stalled = false
				slot.stallAlerts = 0
				slot.stallDiagnosis = ""
				slot.lastSubagentActivity = time.Time{}
				awaiting := slot.awaitingCallback
				if len(slot.queue) == 0 {
					slot.awaitingCallback = false
				}
				finishedCallback := slot.callbackID
				slot.callbackID = ""
				finishedReqID := slot.activeRequestID
				slot.activeRequestID = ""
				finishedTurnStartSeq := slot.activeTurnStartSeq
				slot.activeTurnStartSeq = 0
				finishedTurnOrigin := slot.activeTurnOrigin
				slot.activeTurnOrigin = ""
				finishedBatchID = slot.activeBatchID
				slot.activeBatchID = ""
				if !slot.stopRequested && !slot.rolloverInProgress && len(slot.queue) > 0 {
					if item, ok := popNextQueuedPromptLocked(slot); ok {
						nextItem = &item
						slot.dispatching = true
					}
				}
				slot.stopRequested = false
				slot.mu.Unlock()

				m.finishCallback(sessionID, finishedCallback, outcome == TurnOutcomeCompleted)
				if finishedBatchID != "" {
					go m.checkAndFanInBatch(sessionID, finishedBatchID)
				}

				if nextItem != nil {
					go func(item queuedPromptEntry) {
						nextCtx := item.contextFrom(context.Background())
						if dErr := m.dispatchPromptNow(nextCtx, sessionID, item.Surface, item.Text, item.Attachments); dErr != nil {
							m.failFollowUpRunIfAny(item.requestID, dErr)
						}
					}(*nextItem)
				} else {
					if m.store != nil {
						_ = m.store.UpdateSessionStatusIf(context.Background(), sessionID, core.SessionRunning, core.SessionIdle)
					}
					if (awaiting || m.hasDeferredPrompts.Load()) && !m.isDraining() && !m.closed.Load() {
						m.ScheduleDeferredReplay(0)
					}
				}
				go m.IndexSessionTimeline(context.Background(), sessionID)
				go m.finishDelegationIfChild(sessionID)
				go m.finishFollowUpRunIfAny(sessionID, finishedReqID)
				terminalSeq := persisted.Seq
				go func(sid string, startSeq, endSeq uint64, reqID, origin string, out TurnOutcome) {
					recCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					if endSeq > 0 {
						_, _ = m.RecordTurnOutcome(recCtx, sid, startSeq, endSeq, reqID, origin, string(out))
					}
					m.NotifySessionObserved(sid, true)
					if out == TurnOutcomeCompleted {
						m.maybeAutoSummarizeAsync(sid)
						m.maybeAutoRolloverSuper(sid)
					}
				}(sessionID, finishedTurnStartSeq, terminalSeq, finishedReqID, finishedTurnOrigin, outcome)
			}
		}
	}
}

func (m *Manager) recordLiveUsageEvent(sessionID, adapterName string, seq uint64, ts, turnStart, firstTok time.Time, payload json.RawMessage) {
	if m.store == nil || len(payload) == 0 {
		return
	}
	var p struct {
		Model         string  `json:"model"`
		UncachedInput int64   `json:"uncached_input"`
		CacheRead     int64   `json:"cache_read"`
		CacheWrite    int64   `json:"cache_write"`
		Output        int64   `json:"output"`
		Reasoning     int64   `json:"reasoning"`
		TotalTokens   int64   `json:"total_tokens"`
		ContextTokens int64   `json:"context_tokens"`
		ContextWindow int64   `json:"context_window"`
		CostUSD       float64 `json:"cost_usd"`
		TTFTMs        int64   `json:"ttft_ms"`
		DurationMs    int64   `json:"duration_ms"`
		TPS           float64 `json:"tps"`
		TrustTier     string  `json:"trust_tier"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return
	}
	sess, _ := m.store.GetSession(context.Background(), sessionID)
	model := strings.TrimSpace(p.Model)
	if model == "" {
		model = strings.TrimSpace(sess.ActiveWorker.Model)
	}
	u := core.TokenUsage{
		UncachedInput: p.UncachedInput,
		CacheRead:     p.CacheRead,
		CacheWrite:    p.CacheWrite,
		Output:        p.Output,
		Reasoning:     p.Reasoning,
		TotalTokens:   p.TotalTokens,
		ContextTokens: p.ContextTokens,
		ContextWindow: p.ContextWindow,
		CostUSD:       p.CostUSD,
	}
	u.Normalize(adapterName, model)
	if u.TotalTokens <= 0 && u.ContextTokens <= 0 {
		return
	}
	extKey := strings.TrimSpace(sess.ExternalKey)
	if extKey == "" && sess.ActiveWorker.NativeSessionID != "" {
		extKey = adapterName + ":" + sess.ActiveWorker.NativeSessionID
	}
	now := time.Now().UTC()
	if ts.IsZero() {
		ts = now
	}
	ttftMs := p.TTFTMs
	if ttftMs <= 0 && !turnStart.IsZero() && !firstTok.IsZero() && !firstTok.Before(turnStart) {
		ttftMs = firstTok.Sub(turnStart).Milliseconds()
	}
	durationMs := p.DurationMs
	if durationMs <= 0 && !turnStart.IsZero() && !now.Before(turnStart) {
		durationMs = now.Sub(turnStart).Milliseconds()
	}
	tps := p.TPS
	if tps <= 0 && durationMs > 0 && u.Output > 0 {
		genMs := durationMs
		if ttftMs > 0 && ttftMs < durationMs {
			genMs = durationMs - ttftMs
		}
		if genMs > 0 {
			tps = float64(u.Output) / (float64(genMs) / 1000.0)
		}
	}
	trustTier := strings.TrimSpace(p.TrustTier)
	if trustTier == "" {
		trustTier = m.GetRoutingPolicy().EngineTrustTier(adapterName)
	}
	_ = m.store.UpsertUsageRecord(context.Background(), core.UsageRecord{
		RecordKey:     fmt.Sprintf("live:%s:%d", sessionID, seq),
		SessionID:     sessionID,
		ExternalKey:   extKey,
		ProjectID:     sess.ProjectID,
		Source:        "live",
		Adapter:       adapterName,
		Model:         model,
		Title:         sess.Title,
		Workdir:       sess.RepoPath,
		UncachedInput: u.UncachedInput,
		CacheRead:     u.CacheRead,
		CacheWrite:    u.CacheWrite,
		OutputTokens:  u.Output,
		Reasoning:     u.Reasoning,
		TotalTokens:   u.TotalTokens,
		ContextTokens: u.ContextTokens,
		ContextWindow: u.ContextWindow,
		CostUSD:       u.CostUSD,
		TTFTMs:        ttftMs,
		DurationMs:    durationMs,
		TPS:           tps,
		TrustTier:     trustTier,
		RecordedAt:    ts,
	})
}

func (m *Manager) emitNewCodexMedia(sessionID string, slot *runtimeSlot) {
	sess, err := m.store.GetSession(context.Background(), sessionID)
	if err != nil {
		return
	}
	threadID := strings.TrimSpace(sess.ActiveWorker.NativeSessionID)
	if threadID == "" && strings.HasPrefix(sess.ExternalKey, "codex:") {
		threadID = strings.TrimPrefix(sess.ExternalKey, "codex:")
	}
	if threadID == "" {
		return
	}
	media := cli.LoadCodexGeneratedMedia(threadID)
	if len(media) == 0 {
		return
	}
	existing := make(map[string]bool)
	if replayed, err := slot.log.Replay(0); err == nil {
		for _, ev := range replayed {
			if ev.Type == core.EventWorkerMedia {
				var d cli.MediaEventData
				if json.Unmarshal(ev.Payload, &d) == nil && d.Path != "" {
					existing[d.Path] = true
				}
			}
		}
	}
	for _, it := range media {
		if existing[it.Path] {
			continue
		}
		ev := cli.BuildMediaEvent(it.MediaID, it.Kind, it.Path, it.Title, it.Prompt)
		ev.SessionID = sessionID
		ev.Worker = "codex"
		_, _ = m.appendAndPublish(slot, ev)
		existing[it.Path] = true
	}
}

const subagentSilenceSuppressionWindow = 90 * time.Second

func touchRunningSlotActivity(slot *runtimeSlot, now time.Time, fromSubagent bool) {
	if slot == nil {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	slot.mu.Lock()
	if slot.running {
		if now.After(slot.lastActivity) {
			slot.lastActivity = now
		}
		if fromSubagent && now.After(slot.lastSubagentActivity) {
			slot.lastSubagentActivity = now
		}
		slot.stalled = false
		slot.stallAlerts = 0
		slot.stallDiagnosis = ""
	}
	slot.mu.Unlock()
}

func isWorkerSilenceHeartbeatNotice(payload json.RawMessage) bool {
	if len(payload) == 0 {
		return false
	}
	var p struct {
		Message string `json:"message"`
		Outcome string `json:"outcome"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return false
	}
	if strings.TrimSpace(p.Outcome) != "" {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(p.Message), "后台仍在运行（已静默 ")
}

func newQueueID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("q_%s", hex.EncodeToString(b[:]))
}
