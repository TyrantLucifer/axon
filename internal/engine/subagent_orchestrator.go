package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/store"
)

const (
	maxDelegationDepth          = 2
	maxConcurrentChildren       = 4
	subagentLifecycleThrottle   = 1500 * time.Millisecond
	subagentIngestQueueSize     = 512
	defaultAgentWaitTimeoutSec  = 600
	maxAgentWaitTimeoutSec      = 1800
	delegationWaitPollInterval  = 1500 * time.Millisecond
	delegationDrainPollInterval = 200 * time.Millisecond
)

type syncWaiterEntry struct {
	id              uint64
	delegationID    string
	childSessionID  string
	followUpRunID   string
	cancel          context.CancelFunc
	cancelledByStop *atomic.Bool
}

type followUpRunInfo struct {
	runID           string
	parentSessionID string
	childSessionID  string
	delegationID    string
	worker          string
	model           string
	title           string
	task            string
	startedAt       time.Time
	doneCh          chan struct{}
	terminalEmitted bool
	finalStatus     string
	finalSummary    string
	finalError      string
}

type subagentIngestItem struct {
	sessionID string
	ev        core.CanonicalEvent
}

type nativeRunState struct {
	ref               core.SubagentRunRef
	revision          uint64
	status            string
	title             string
	latestStep        string
	stepCount         int
	detailSeq         uint64
	truncated         bool
	summary           string
	errMsg            string
	startedAt         time.Time
	lastEmitAt        time.Time
	lastEmittedStatus string
	lastEmittedStep   string
	lastEmittedCount  int
	lastEmittedTrunc  bool
}

type managedRunTrack struct {
	revision   uint64
	lastEmitAt time.Time
	latestStep string
	stepCount  int
}

// InvokeAgent implements onecontext.AgentDelegator for the restricted Worker MCP endpoint.
// It strictly binds parent ownership to caller.SessionID, enforces delegation depth & concurrency
// quotas under parentSlot.delegationMu, evaluates compliance policy on the fully resolved target,
// and guards cross-zone context spillover.
func (m *Manager) InvokeAgent(ctx context.Context, caller core.WorkerSessionContext, req core.InvokeAgentReq) (core.InvokeAgentResult, error) {
	parentSessionID := strings.TrimSpace(caller.SessionID)
	if parentSessionID == "" {
		return core.InvokeAgentResult{}, fmt.Errorf("verified caller session id is required")
	}
	task := strings.TrimSpace(req.Task)
	if task == "" {
		return core.InvokeAgentResult{}, fmt.Errorf("delegation task prompt cannot be empty")
	}
	parent, err := m.store.GetSession(ctx, parentSessionID)
	if err != nil {
		return core.InvokeAgentResult{}, fmt.Errorf("parent session %q not found: %w", parentSessionID, err)
	}

	presetID := strings.TrimSpace(req.Preset)
	workerName := strings.TrimSpace(req.Worker)
	modelOverride := strings.TrimSpace(req.Model)
	thinkingOverride := strings.TrimSpace(req.ThinkingLevel)
	workdir := strings.TrimSpace(req.Workdir)
	reqID := strings.TrimSpace(req.RequestID)

	// 1. Resolve Preset -> effective (Project, Workdir, Worker, Model, Thinking, Node) BEFORE compliance evaluation.
	var (
		presetName   = "子 Agent"
		presetAvatar = "🤖"
		resolvedID   = ""
		resolvedPtr  *core.AgentPreset
	)
	if presetID != "" {
		preset, pErr := m.GetAgentPreset(presetID)
		if pErr != nil {
			return core.InvokeAgentResult{}, fmt.Errorf("专家预设 %q 不存在", presetID)
		}
		resolvedID = preset.ID
		presetName = preset.Name
		presetAvatar = preset.Avatar
		pCopy := preset
		resolvedPtr = &pCopy
		if workerName == "" {
			workerName = strings.TrimSpace(preset.Worker)
		}
		if modelOverride == "" {
			modelOverride = strings.TrimSpace(preset.Model)
		}
		if thinkingOverride == "" {
			thinkingOverride = strings.TrimSpace(preset.ThinkingLevel)
		}
	} else if workerName != "" {
		presetName = workerName
	}

	targetProjectID := parent.ProjectID
	targetNode := ""
	targetRepo := workdir
	usedPresetWorkspace := false
	if workdir == "" && resolvedPtr != nil {
		if defProjID, defRepo := m.resolvePresetWorkspace(ctx, *resolvedPtr); defProjID != "" || defRepo != "" {
			usedPresetWorkspace = true
			targetProjectID = defProjID
			targetRepo = defRepo
			if defProjID != "" {
				if dp, err := m.store.GetProject(ctx, defProjID); err == nil {
					targetNode = dp.NodeID
				}
			}
		}
	}
	if !usedPresetWorkspace {
		targetNode = parent.NodeID
		if targetRepo == "" {
			targetRepo = parent.RepoPath
		}
	}

	// Resolve effective target worker via base router so compliance evaluates the actual engine.
	effectiveWorker := workerName
	if effectiveWorker == "" && targetProjectID != "" {
		if proj, pErr := m.store.GetProject(ctx, targetProjectID); pErr == nil && strings.TrimSpace(proj.DefaultWorker) != "" {
			effectiveWorker = strings.TrimSpace(proj.DefaultWorker)
		}
	}
	if m.router != nil {
		if dec, rErr := m.router.Resolve(ctx, core.RouteRequest{
			SessionID:  parentSessionID,
			Zone:       parent.Zone,
			WorkerName: effectiveWorker,
		}); rErr == nil && strings.TrimSpace(dec.WorkerName) != "" {
			effectiveWorker = strings.TrimSpace(dec.WorkerName)
		}
	}
	if presetName == "子 Agent" && effectiveWorker != "" {
		presetName = effectiveWorker
	}

	// 2. Evaluate compliance routing on the fully resolved target.
	policy := m.GetRoutingPolicy()
	evalProjZone := ""
	if targetProjectID != "" {
		if proj, pErr := m.store.GetProject(ctx, targetProjectID); pErr == nil {
			evalProjZone = strings.TrimSpace(proj.Zone)
		}
	}
	if evalProjZone == "" && strings.EqualFold(strings.TrimSpace(parent.Zone), routing.ZoneCorp) {
		evalProjZone = routing.ZoneCorp
	}
	evalRes := m.EvaluateRouting(ctx, routing.EvalRequest{
		Surface:        "worker_mcp",
		ProjectID:      targetProjectID,
		ProjectZone:    evalProjZone,
		CurrentZone:    parent.Zone,
		ExplicitEngine: effectiveWorker,
		PromptText:     task,
	})
	if evalRes.GuardAction == routing.GuardBlock {
		return core.InvokeAgentResult{}, fmt.Errorf("%s", evalRes.GuardMessage)
	}

	parentIsCorp := strings.EqualFold(strings.TrimSpace(parent.Zone), routing.ZoneCorp) ||
		strings.EqualFold(strings.TrimSpace(caller.Zone), routing.ZoneCorp) ||
		strings.EqualFold(strings.TrimSpace(caller.TrustTier), routing.TrustTierCorp) ||
		policy.EngineTrustTier(parent.ActiveWorker.AdapterName) == routing.TrustTierCorp
	targetTrustTier := policy.EngineTrustTier(effectiveWorker)
	crossZoneCorpToPersonal := parentIsCorp && targetTrustTier == routing.TrustTierPersonal

	var warningMsg string
	skipParentContext := false
	if evalRes.GuardAction == routing.GuardWarn || crossZoneCorpToPersonal {
		skipParentContext = true
		warningMsg = strings.TrimSpace(evalRes.GuardMessage)
		if warningMsg == "" {
			warningMsg = fmt.Sprintf("跨信任区调用提醒（corp -> %s）：已开启上下文隔离，仅传递当前任务描述", effectiveWorker)
		}
	}

	parentSlot, err := m.getOrCreateSlot(parentSessionID)
	if err != nil {
		return core.InvokeAgentResult{}, err
	}

	// 3. Serialize idempotency check, depth check, concurrency quota, and child creation under parentSlot.delegationMu.
	parentSlot.delegationMu.Lock()
	parentSlot.mu.Lock()
	batchID := parentSlot.activeBatchID
	startTurnGen := parentSlot.turnGeneration
	parentSlot.mu.Unlock()

	identity, _ := json.Marshal([]string{resolvedID, effectiveWorker, modelOverride, thinkingOverride, targetNode, workdir, task})
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(identity))
	if previous, existErr := m.store.ExistingDelegation(ctx, parentSessionID, batchID, reqID, fingerprint); !errors.Is(existErr, store.ErrNotFound) {
		parentSlot.delegationMu.Unlock()
		if existErr != nil {
			return core.InvokeAgentResult{}, existErr
		}
		if req.Wait {
			return m.waitForDelegation(ctx, caller, parentSlot, startTurnGen, previous, req.TimeoutSec, warningMsg)
		}
		return m.buildInvokeResult(caller, previous, warningMsg, false), nil
	}

	depth := m.sessionDelegationDepth(ctx, parent)
	if depth >= maxDelegationDepth {
		parentSlot.delegationMu.Unlock()
		return core.InvokeAgentResult{}, fmt.Errorf("已达到最大子 Agent 嵌套深度上限（%d），禁止继续递归派生", maxDelegationDepth)
	}

	activeCount, countErr := m.store.CountActiveDelegationsByParent(ctx, parentSessionID)
	if countErr != nil {
		parentSlot.delegationMu.Unlock()
		return core.InvokeAgentResult{}, fmt.Errorf("count active delegations: %w", countErr)
	}
	if activeCount >= maxConcurrentChildren {
		parentSlot.delegationMu.Unlock()
		return core.InvokeAgentResult{}, fmt.Errorf("当前会话并发子 Agent 数量已达上限（%d），请等待已有子任务完成后再派发", maxConcurrentChildren)
	}

	childTitle := fmt.Sprintf("[委派·%s] %s", presetName, truncateRunes(strings.ReplaceAll(task, "\n", " "), 36))
	childZone := ""
	childProjectID := targetProjectID
	childRepo := targetRepo
	if crossZoneCorpToPersonal {
		// Prevent personal-tier child from inheriting corp project instructions, workspace mounts,
		// case hydration, or corp memory/vault scope under warn mode.
		childZone = routing.ZonePersonal
		childProjectID = ""
		if workdir == "" && !usedPresetWorkspace {
			childRepo = ""
		}
	} else if pz := strings.ToLower(strings.TrimSpace(parent.Zone)); pz == core.WorldZoneCorp || pz == core.WorldZonePersonal {
		childZone = pz
	}

	child, err := m.CreateSessionWithOptions(ctx, core.CreateSessionOptions{
		ProjectID:       childProjectID,
		NodeID:          targetNode,
		Title:           childTitle,
		RepoPath:        childRepo,
		WorkerName:      effectiveWorker,
		Model:           modelOverride,
		ThinkingLevel:   thinkingOverride,
		AgentPresetID:   resolvedID,
		ParentSessionID: parentSessionID,
		Zone:            childZone,
	})
	if err != nil {
		parentSlot.delegationMu.Unlock()
		return core.InvokeAgentResult{}, err
	}
	if crossZoneCorpToPersonal {
		// Lock project & zone to personal so hydration/auto-assign cannot restore corp context.
		child.ProjectID = ""
		child.ProjectLocked = true
		child.Zone = routing.ZonePersonal
		_ = m.store.UpdateSession(ctx, child)
	} else if !usedPresetWorkspace && workdir == "" && len(child.Mounts) == 0 && len(parent.Mounts) > 0 {
		child.Mounts = parent.Mounts
		child.WorktreePath = parent.WorktreePath
		_ = m.store.UpdateSession(ctx, child)
	}

	status := "pending"
	if !m.recoveryAllowed() {
		status = "deferred"
	}
	routingReason := fmt.Sprintf("由父会话 Worker (%s) 通过 MCP 编排调用", caller.Worker)
	if warningMsg != "" {
		routingReason += " · " + warningMsg
	}

	parentSlot.mu.Lock()
	batchID = newPrefixedID("bat")
	if parentSlot.running && parentSlot.activeBatchID != "" {
		batchID = parentSlot.activeBatchID
	}
	dlg := core.DelegationTask{
		ID:              newPrefixedID("dlg"),
		BatchID:         batchID,
		ParentSessionID: parentSessionID,
		ChildSessionID:  child.ID,
		PresetID:        resolvedID,
		PresetName:      presetName,
		PresetAvatar:    presetAvatar,
		Worker:          child.ActiveWorker.AdapterName,
		Model:           child.ActiveWorker.Model,
		RoutingReason:   routingReason,
		Task:            task,
		Status:          status,
		CreatedAt:       time.Now().UTC(),
	}
	admitErr := m.store.AdmitDelegation(ctx, dlg, reqID, fingerprint, !parentSlot.running)
	if admitErr == nil && parentSlot.running {
		parentSlot.activeBatchID = batchID
	}
	parentSlot.mu.Unlock()
	parentSlot.delegationMu.Unlock()

	if admitErr != nil {
		return core.InvokeAgentResult{}, admitErr
	}

	if skipParentContext {
		m.markDelegationSkipContext(dlg.ID)
	}
	m.emitManagedSubagentLifecycle(ctx, dlg, "", 0, 0, true)
	if status == "deferred" {
		m.publishBatchProgressNotice(ctx, parentSessionID, batchID, dlg, delegationDeferredNotice(dlg))
	}

	dispatched, dispErr := m.dispatchDelegationWithOptions(ctx, dlg, nil, skipParentContext)
	if dispErr != nil && dispatched.Status != "deferred" && dispatched.Status != "retry_wait" {
		return core.InvokeAgentResult{
			RunID:          dispatched.ID,
			DelegationID:   dispatched.ID,
			ChildSessionID: dispatched.ChildSessionID,
			Status:         dispatched.Status,
			Worker:         dispatched.Worker,
			Model:          dispatched.Model,
			Preset:         dispatched.PresetID,
			Error:          dispErr.Error(),
			Warning:        warningMsg,
		}, dispErr
	}
	if req.Wait {
		return m.waitForDelegation(ctx, caller, parentSlot, startTurnGen, dispatched, req.TimeoutSec, warningMsg)
	}
	return m.buildInvokeResult(caller, dispatched, warningMsg, false), nil
}

func normalizeAgentWaitTimeout(timeoutSec int) time.Duration {
	if timeoutSec <= 0 {
		timeoutSec = defaultAgentWaitTimeoutSec
	}
	if timeoutSec > maxAgentWaitTimeoutSec {
		timeoutSec = maxAgentWaitTimeoutSec
	}
	return time.Duration(timeoutSec) * time.Second
}

func isTerminalDelegationStatus(status string) bool {
	return status == "completed" || status == "failed" || status == "cancelled"
}

func isDeferredDelegationStatus(status string) bool {
	return status == "deferred" || status == "retry_wait"
}

func (m *Manager) buildInvokeResult(caller core.WorkerSessionContext, d core.DelegationTask, warningMsg string, timedOut bool) core.InvokeAgentResult {
	readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var childSess core.Session
	if m.store != nil && d.ChildSessionID != "" {
		if cs, err := m.store.GetSession(readCtx, d.ChildSessionID); err == nil {
			childSess = cs
		}
	}
	redacted := m.shouldRedactChildForCaller(caller, childSess, d.Worker)
	summary := d.ResultSummary
	errMsg := d.Error
	if redacted {
		summary = "[合规隔离] 子会话位于企业合规分区（corp），输出详情仅限在 Web/飞书查看，已对当前个人引擎隐藏"
		errMsg = ""
	} else if summary == "" && d.Status == "completed" && d.ChildSessionID != "" {
		if evs, err := m.ReplayEvents(readCtx, d.ChildSessionID, 0); err == nil {
			summary = extractFinalAssistantConclusion(evs, 1000)
		}
	}
	return core.InvokeAgentResult{
		RunID:          d.ID,
		DelegationID:   d.ID,
		ChildSessionID: d.ChildSessionID,
		Status:         d.Status,
		Worker:         d.Worker,
		Model:          d.Model,
		Preset:         d.PresetID,
		Summary:        truncateRunes(summary, 1000),
		Error:          errMsg,
		Warning:        warningMsg,
		Recoverable:    isDeferredDelegationStatus(d.Status),
		TimedOut:       timedOut,
		Redacted:       redacted,
	}
}

func (m *Manager) latestDelegation(fallback core.DelegationTask) (core.DelegationTask, bool) {
	if m.store == nil || fallback.ID == "" {
		return fallback, false
	}
	readCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cur, err := m.store.GetDelegationByID(readCtx, fallback.ID)
	if err != nil {
		return fallback, false
	}
	return cur, true
}

func (m *Manager) registerSyncWaiter(slot *runtimeSlot, turnGen uint64, entry *syncWaiterEntry) (uint64, bool) {
	id := m.nextWaiterID.Add(1)
	entry.id = id
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.stoppedTurnGeneration == turnGen || (slot.stopRequested && slot.turnGeneration == turnGen) {
		return 0, false
	}
	if slot.syncWaiters == nil {
		slot.syncWaiters = make(map[uint64][]*syncWaiterEntry)
	}
	slot.syncWaiters[turnGen] = append(slot.syncWaiters[turnGen], entry)
	return id, true
}

func (m *Manager) unregisterSyncWaiter(slot *runtimeSlot, turnGen, waiterID uint64) {
	if slot == nil || waiterID == 0 {
		return
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	list := slot.syncWaiters[turnGen]
	for i, w := range list {
		if w != nil && w.id == waiterID {
			list = append(list[:i], list[i+1:]...)
			if len(list) == 0 {
				delete(slot.syncWaiters, turnGen)
			} else {
				slot.syncWaiters[turnGen] = list
			}
			return
		}
	}
}

func (m *Manager) removeQueuedPromptByRequestID(sessionID, requestID string) bool {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(requestID) == "" {
		return false
	}
	m.mu.RLock()
	slot := m.slots[sessionID]
	m.mu.RUnlock()
	if slot == nil {
		return false
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	for i, q := range slot.queue {
		if q.requestID == requestID {
			slot.queue = append(slot.queue[:i], slot.queue[i+1:]...)
			return true
		}
	}
	return false
}

func (m *Manager) cancelDelegationRecord(ctx context.Context, delegationID, reason string) (core.DelegationTask, bool) {
	if m.store == nil || strings.TrimSpace(delegationID) == "" {
		return core.DelegationTask{}, false
	}
	cancelled, err := m.store.CancelDelegation(ctx, delegationID, reason)
	if err != nil {
		return core.DelegationTask{}, false
	}
	updated, gErr := m.store.GetDelegationByID(ctx, delegationID)
	if gErr != nil {
		return core.DelegationTask{}, cancelled
	}
	if cancelled {
		m.clearDelegationSkipContext(updated.ID)
		m.emitManagedSubagentLifecycle(ctx, updated, "", 0, 0, true)
		m.NotifySessionObserved(updated.ChildSessionID, true)
		if updated.BatchID != "" {
			go m.checkAndFanInBatch(updated.ParentSessionID, updated.BatchID)
		}
	}
	return updated, cancelled
}

func (m *Manager) activeSlotRequestID(sessionID string) string {
	m.mu.RLock()
	slot := m.slots[sessionID]
	m.mu.RUnlock()
	if slot == nil {
		return ""
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if !slot.running && !slot.dispatching {
		return ""
	}
	return slot.activeRequestID
}

func (m *Manager) cascadeCancelSyncWaiters(ctx context.Context, parentSessionID string, waiters []*syncWaiterEntry) {
	cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	for _, w := range waiters {
		if w == nil {
			continue
		}
		if w.cancelledByStop != nil {
			w.cancelledByStop.Store(true)
		}
		shouldCancelChildTurn := false
		if w.delegationID != "" {
			_, _ = m.cancelDelegationRecord(cancelCtx, w.delegationID, "parent turn cancelled")
			shouldCancelChildTurn = true
		}
		if w.followUpRunID != "" {
			if m.removeQueuedPromptByRequestID(w.childSessionID, w.followUpRunID) {
				// Removed before dispatch: cancel only this follow-up without interrupting an unrelated running child turn.
				m.emitFollowUpLifecycle(cancelCtx, w.followUpRunID, "cancelled", "", "parent turn cancelled", "", 0, 0, true)
			} else if _, _, _, done := m.findFollowUpTurnOutcome(w.childSessionID, w.followUpRunID); !done {
				if m.activeSlotRequestID(w.childSessionID) == w.followUpRunID {
					shouldCancelChildTurn = true
				}
				m.emitFollowUpLifecycle(cancelCtx, w.followUpRunID, "cancelled", "", "parent turn cancelled", "", 0, 0, true)
			}
		}
		if w.cancel != nil {
			w.cancel()
		}
		if shouldCancelChildTurn && w.childSessionID != "" && w.childSessionID != parentSessionID {
			_ = m.CancelTurn(cancelCtx, w.childSessionID)
		}
	}
}

// waitForDelegation waits for a single SQLite delegation to reach terminal or deferred state
// without holding any slot lock. It uses subscribe-first EventBus + SQLite recheck + periodic
// poll fallback, and immediately unblocks on deferred/retry_wait, upgrade Drain, /stop, or timeout.
func (m *Manager) waitForDelegation(
	ctx context.Context,
	caller core.WorkerSessionContext,
	parentSlot *runtimeSlot,
	startTurnGen uint64,
	dlg core.DelegationTask,
	timeoutSec int,
	warningMsg string,
) (core.InvokeAgentResult, error) {
	if isTerminalDelegationStatus(dlg.Status) || isDeferredDelegationStatus(dlg.Status) {
		return m.buildInvokeResult(caller, dlg, warningMsg, false), nil
	}
	if !m.recoveryAllowed() {
		cur, _ := m.latestDelegation(dlg)
		return m.buildInvokeResult(caller, cur, warningMsg, false), nil
	}

	waitCtx, waitCancel := context.WithTimeout(ctx, normalizeAgentWaitTimeout(timeoutSec))
	defer waitCancel()

	stoppedByParent := &atomic.Bool{}
	waiterID, registered := m.registerSyncWaiter(parentSlot, startTurnGen, &syncWaiterEntry{
		delegationID:    dlg.ID,
		childSessionID:  dlg.ChildSessionID,
		cancel:          waitCancel,
		cancelledByStop: stoppedByParent,
	})
	if !registered {
		cancelCtx, cCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cCancel()
		updated, _ := m.cancelDelegationRecord(cancelCtx, dlg.ID, "parent turn cancelled")
		if dlg.ChildSessionID != "" && dlg.ChildSessionID != caller.SessionID {
			_ = m.CancelTurn(cancelCtx, dlg.ChildSessionID)
		}
		if updated.ID == "" {
			updated, _ = m.latestDelegation(dlg)
		}
		return m.buildInvokeResult(caller, updated, warningMsg, false), nil
	}
	defer m.unregisterSyncWaiter(parentSlot, startTurnGen, waiterID)

	// Subscribe BEFORE rechecking SQLite so no transition event can be missed.
	var evCh <-chan core.CanonicalEvent
	if m.bus != nil {
		var unsub func()
		evCh, unsub = m.bus.Subscribe(caller.SessionID, 64)
		defer unsub()
	}

	checkSQLite := func() (core.DelegationTask, bool) {
		cur, ok := m.latestDelegation(dlg)
		if !ok {
			return dlg, false
		}
		if isTerminalDelegationStatus(cur.Status) || isDeferredDelegationStatus(cur.Status) {
			return cur, true
		}
		return cur, false
	}

	if cur, done := checkSQLite(); done {
		return m.buildInvokeResult(caller, cur, warningMsg, false), nil
	}
	if !m.recoveryAllowed() {
		cur, _ := m.latestDelegation(dlg)
		return m.buildInvokeResult(caller, cur, warningMsg, false), nil
	}

	pollTicker := time.NewTicker(delegationWaitPollInterval)
	defer pollTicker.Stop()
	drainTicker := time.NewTicker(delegationDrainPollInterval)
	defer drainTicker.Stop()

	for {
		select {
		case ev, ok := <-evCh:
			if !ok {
				evCh = nil
				continue
			}
			if ev.Type != core.EventSubagentLifecycle && ev.Type != core.EventSystemNotice {
				continue
			}
			if cur, done := checkSQLite(); done {
				return m.buildInvokeResult(caller, cur, warningMsg, false), nil
			}
			if !m.recoveryAllowed() {
				cur, _ := m.latestDelegation(dlg)
				return m.buildInvokeResult(caller, cur, warningMsg, false), nil
			}

		case <-pollTicker.C:
			if cur, done := checkSQLite(); done {
				return m.buildInvokeResult(caller, cur, warningMsg, false), nil
			}
			if !m.recoveryAllowed() {
				cur, _ := m.latestDelegation(dlg)
				return m.buildInvokeResult(caller, cur, warningMsg, false), nil
			}

		case <-drainTicker.C:
			if !m.recoveryAllowed() {
				cur, _ := m.latestDelegation(dlg)
				return m.buildInvokeResult(caller, cur, warningMsg, false), nil
			}

		case <-waitCtx.Done():
			cur, _ := m.latestDelegation(dlg)
			if isTerminalDelegationStatus(cur.Status) || isDeferredDelegationStatus(cur.Status) {
				return m.buildInvokeResult(caller, cur, warningMsg, false), nil
			}
			if stoppedByParent.Load() {
				cur.Status = "cancelled"
				if cur.Error == "" {
					cur.Error = "parent turn cancelled"
				}
				return m.buildInvokeResult(caller, cur, warningMsg, false), nil
			}
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
				return m.buildInvokeResult(caller, cur, warningMsg, true), nil
			}
			return m.buildInvokeResult(caller, cur, warningMsg, false), ctx.Err()
		}
	}
}

// isSlashControlCommand reports whether msg begins with a single-segment slash control
// command (e.g. /switch, /stop, /clear, /compact, /delegate, /new) while allowing
// absolute filesystem paths such as /home/user/file.go.
func isSlashControlCommand(msg string) bool {
	trimmed := strings.TrimSpace(msg)
	if !strings.HasPrefix(trimmed, "/") {
		return false
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return false
	}
	first := fields[0]
	if len(first) <= 1 {
		return false
	}
	// File paths contain additional '/' segments (e.g. /usr/bin/go); slash control commands do not.
	return !strings.Contains(first[1:], "/")
}

// SendAgentMessage implements onecontext.AgentDelegator for sending a follow-up prompt to a direct child session.
// It enforces direct parent->child ownership, blocks slash control commands, allocates a brand-new run_id,
// emits an independent EventSubagentLifecycle snapshot, and optionally waits for this specific follow-up turn.
func (m *Manager) SendAgentMessage(ctx context.Context, caller core.WorkerSessionContext, req core.SendAgentReq) (core.SendAgentResult, error) {
	parentSessionID := strings.TrimSpace(caller.SessionID)
	childSessionID := strings.TrimSpace(req.ChildSessionID)
	msg := strings.TrimSpace(req.Message)
	if parentSessionID == "" || childSessionID == "" {
		return core.SendAgentResult{}, fmt.Errorf("caller session_id and child_session_id are required")
	}
	if msg == "" {
		return core.SendAgentResult{}, fmt.Errorf("follow-up message cannot be empty")
	}
	if isSlashControlCommand(msg) {
		return core.SendAgentResult{}, fmt.Errorf("permission denied: slash control commands (%s) are not allowed in agent follow-up messages", strings.Fields(msg)[0])
	}

	parent, err := m.store.GetSession(ctx, parentSessionID)
	if err != nil {
		return core.SendAgentResult{}, fmt.Errorf("parent session %q not found: %w", parentSessionID, err)
	}
	child, err := m.store.GetSession(ctx, childSessionID)
	if err != nil {
		return core.SendAgentResult{}, fmt.Errorf("child session %q not found: %w", childSessionID, err)
	}
	if child.ParentSessionID != parentSessionID {
		return core.SendAgentResult{}, fmt.Errorf("permission denied: session %q is not a direct child of %q", childSessionID, parentSessionID)
	}
	dlg, dlgErr := m.store.GetDelegationByChild(ctx, childSessionID)
	if dlgErr != nil && !errors.Is(dlgErr, store.ErrNotFound) {
		return core.SendAgentResult{}, dlgErr
	}
	if dlgErr == nil && dlg.ParentSessionID != parentSessionID {
		return core.SendAgentResult{}, fmt.Errorf("permission denied: delegation %q does not belong to %q", dlg.ID, parentSessionID)
	}

	// Enforce compliance routing against the originating parent's current zone/project
	// so switching from warn -> strict blocks corp follow-ups to personal-tier children.
	evalProjZone := ""
	if parent.ProjectID != "" {
		if proj, pErr := m.store.GetProject(ctx, parent.ProjectID); pErr == nil {
			evalProjZone = strings.TrimSpace(proj.Zone)
		}
	}
	if evalProjZone == "" && strings.EqualFold(strings.TrimSpace(parent.Zone), routing.ZoneCorp) {
		evalProjZone = routing.ZoneCorp
	}
	targetWorker := child.ActiveWorker.AdapterName
	if targetWorker == "" && dlgErr == nil {
		targetWorker = dlg.Worker
	}
	evalRes := m.EvaluateRouting(ctx, routing.EvalRequest{
		Surface:        "worker_mcp",
		ProjectID:      parent.ProjectID,
		ProjectZone:    evalProjZone,
		CurrentZone:    parent.Zone,
		ExplicitEngine: targetWorker,
		PromptText:     msg,
	})
	if evalRes.GuardAction == routing.GuardBlock {
		return core.SendAgentResult{}, fmt.Errorf("%s", evalRes.GuardMessage)
	}

	parentSlot, err := m.getOrCreateSlot(parentSessionID)
	if err != nil {
		return core.SendAgentResult{}, err
	}
	parentSlot.mu.Lock()
	startTurnGen := parentSlot.turnGeneration
	parentSlot.mu.Unlock()

	newRunID := newPrefixedID("run")
	dlgID := ""
	title := strings.TrimSpace(child.Title)
	workerName := child.ActiveWorker.AdapterName
	modelName := child.ActiveWorker.Model
	if dlgErr == nil {
		dlgID = dlg.ID
		if strings.TrimSpace(dlg.PresetName) != "" {
			title = dlg.PresetName
		}
		if dlg.Worker != "" {
			workerName = dlg.Worker
		}
		if dlg.Model != "" {
			modelName = dlg.Model
		}
	}
	if title == "" {
		title = workerName
	}

	info := &followUpRunInfo{
		runID:           newRunID,
		parentSessionID: parentSessionID,
		childSessionID:  childSessionID,
		delegationID:    dlgID,
		worker:          workerName,
		model:           modelName,
		title:           title,
		task:            truncateRunes(msg, 300),
		startedAt:       time.Now().UTC(),
		doneCh:          make(chan struct{}),
	}
	m.subagentMu.Lock()
	if m.followUpRuns == nil {
		m.followUpRuns = make(map[string]*followUpRunInfo)
	}
	m.followUpRuns[newRunID] = info
	m.subagentMu.Unlock()

	// Subscribe to child events BEFORE dispatching so a fast follow-up completion is never missed.
	var childEvCh <-chan core.CanonicalEvent
	if req.Wait && m.bus != nil {
		var unsub func()
		childEvCh, unsub = m.bus.Subscribe(childSessionID, 64)
		defer unsub()
	}

	promptCtx := core.WithPromptRequestID(ctx, newRunID)
	queued, sendErr := m.SendPromptWithMode(promptCtx, childSessionID, "delegation_followup", msg, "auto")
	if sendErr != nil {
		m.emitFollowUpLifecycle(ctx, newRunID, "failed", "", sendErr.Error(), "", 0, 0, true)
		return core.SendAgentResult{
			RunID:          newRunID,
			DelegationID:   dlgID,
			ChildSessionID: childSessionID,
			Status:         "failed",
			Error:          sendErr.Error(),
		}, sendErr
	}

	if !m.recoveryAllowed() {
		m.emitFollowUpLifecycle(ctx, newRunID, "deferred", "", "", "", 0, 0, true)
		return core.SendAgentResult{
			RunID:          newRunID,
			DelegationID:   dlgID,
			ChildSessionID: childSessionID,
			Status:         "deferred",
			Queued:         queued,
			Recoverable:    true,
		}, nil
	}

	m.emitFollowUpLifecycle(ctx, newRunID, "running", "", "", "", 0, 0, true)
	if !req.Wait {
		return core.SendAgentResult{
			RunID:          newRunID,
			DelegationID:   dlgID,
			ChildSessionID: childSessionID,
			Status:         "running",
			Queued:         queued,
		}, nil
	}

	return m.waitChildFollowUp(ctx, caller, parentSlot, startTurnGen, child, dlgID, newRunID, queued, req.TimeoutSec, childEvCh)
}

func (m *Manager) buildSendAgentResult(caller core.WorkerSessionContext, child core.Session, dlgID, runID, status, summary, errMsg string, queued, recoverable, timedOut bool) core.SendAgentResult {
	readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if m.store != nil && child.ID != "" {
		if latest, err := m.store.GetSession(readCtx, child.ID); err == nil {
			child = latest
		}
	}
	redacted := m.shouldRedactChildForCaller(caller, child, child.ActiveWorker.AdapterName)
	if redacted {
		summary = "[合规隔离] 子会话位于企业合规分区（corp），输出详情仅限在 Web/飞书查看，已对当前个人引擎隐藏"
		errMsg = ""
	}
	return core.SendAgentResult{
		RunID:          runID,
		DelegationID:   dlgID,
		ChildSessionID: child.ID,
		Status:         status,
		Queued:         queued,
		Summary:        truncateRunes(summary, 1000),
		Error:          errMsg,
		Recoverable:    recoverable,
		TimedOut:       timedOut,
		Redacted:       redacted,
	}
}

// findFollowUpTurnOutcome inspects the child's event log for the EventUserMessage tagged
// with request_id == runID and returns its terminal status & conclusion once reached.
func (m *Manager) findFollowUpTurnOutcome(childSessionID, runID string) (status, summary, errMsg string, done bool) {
	readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	scanEvents := func(events []core.CanonicalEvent) (userIdx int, st, sum, em string, ok bool) {
		userIdx = -1
		for i := len(events) - 1; i >= 0; i-- {
			ev := events[i]
			if ev.Type != core.EventUserMessage || len(ev.Payload) == 0 {
				continue
			}
			var p struct {
				RequestID string `json:"request_id"`
			}
			if json.Unmarshal(ev.Payload, &p) == nil && p.RequestID == runID {
				userIdx = i
				break
			}
		}
		if userIdx < 0 {
			return -1, "", "", "", false
		}
		for j := userIdx + 1; j < len(events); j++ {
			if events[j].Type == core.EventUserMessage {
				// A subsequent turn started without a terminal notice for this turn (e.g. failed dispatch).
				return userIdx, "failed", extractFinalAssistantConclusion(events[userIdx:j], 1000), "follow-up turn ended without terminal outcome", true
			}
			if events[j].Type != core.EventSystemNotice || events[j].Worker == "" || events[j].SourceSurface == "watchdog" {
				continue
			}
			outcome, msg := parseNoticeTurnOutcome(events[j].Payload)
			if outcome == TurnOutcomeNone {
				continue
			}
			conc := extractFinalAssistantConclusion(events[userIdx:j+1], 1000)
			switch outcome {
			case TurnOutcomeCompleted:
				return userIdx, "completed", conc, "", true
			case TurnOutcomeInterrupted:
				return userIdx, "cancelled", conc, msg, true
			default:
				return userIdx, "failed", conc, msg, true
			}
		}
		return userIdx, "", "", "", false
	}

	events, err := m.ReplayEvents(readCtx, childSessionID, 0)
	if err != nil {
		return "", "", "", false
	}
	userIdx, st, sum, em, ok := scanEvents(events)
	if ok || userIdx < 0 {
		return st, sum, em, ok
	}

	// If the child slot is already idle and no queued entry remains for runID, re-read
	// events once AFTER observing idle (happens-before guarantee: appendAndPublish always
	// precedes slot.running=false) to avoid misclassifying a just-finished turn as failed.
	if !m.isSessionSlotBusy(childSessionID) && !m.hasQueuedPromptWithRequestID(childSessionID, runID) {
		if latestEvents, rErr := m.ReplayEvents(readCtx, childSessionID, 0); rErr == nil {
			if u2, st2, sum2, em2, ok2 := scanEvents(latestEvents); ok2 {
				return st2, sum2, em2, true
			} else if u2 >= 0 {
				events = latestEvents
				userIdx = u2
			}
		}
		return "failed", extractFinalAssistantConclusion(events[userIdx:], 1000), "child worker exited before completing follow-up turn", true
	}
	return "", "", "", false
}

func (m *Manager) hasQueuedPromptWithRequestID(sessionID, requestID string) bool {
	m.mu.RLock()
	slot := m.slots[sessionID]
	m.mu.RUnlock()
	if slot == nil {
		return false
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	for _, q := range slot.queue {
		if q.requestID == requestID {
			return true
		}
	}
	return false
}

func (m *Manager) followUpDoneChanAndState(runID string) (<-chan struct{}, string, string, string, bool) {
	m.subagentMu.Lock()
	defer m.subagentMu.Unlock()
	info := m.followUpRuns[runID]
	if info == nil {
		return nil, "", "", "", false
	}
	return info.doneCh, info.finalStatus, info.finalSummary, info.finalError, info.terminalEmitted
}

func (m *Manager) waitChildFollowUp(
	ctx context.Context,
	caller core.WorkerSessionContext,
	parentSlot *runtimeSlot,
	startTurnGen uint64,
	child core.Session,
	dlgID, runID string,
	queued bool,
	timeoutSec int,
	childEvCh <-chan core.CanonicalEvent,
) (core.SendAgentResult, error) {
	doneCh, finStatus, finSummary, finErr, alreadyTerm := m.followUpDoneChanAndState(runID)
	if alreadyTerm {
		return m.buildSendAgentResult(caller, child, dlgID, runID, finStatus, finSummary, finErr, queued, false, false), nil
	}
	if status, summary, errMsg, done := m.findFollowUpTurnOutcome(child.ID, runID); done {
		m.emitFollowUpLifecycle(ctx, runID, status, summary, errMsg, "", 0, 0, true)
		return m.buildSendAgentResult(caller, child, dlgID, runID, status, summary, errMsg, queued, false, false), nil
	}
	if !m.recoveryAllowed() {
		return m.buildSendAgentResult(caller, child, dlgID, runID, "running", "", "", queued, true, false), nil
	}

	waitCtx, waitCancel := context.WithTimeout(ctx, normalizeAgentWaitTimeout(timeoutSec))
	defer waitCancel()

	stoppedByParent := &atomic.Bool{}
	waiterID, registered := m.registerSyncWaiter(parentSlot, startTurnGen, &syncWaiterEntry{
		childSessionID:  child.ID,
		followUpRunID:   runID,
		cancel:          waitCancel,
		cancelledByStop: stoppedByParent,
	})
	if !registered {
		cancelCtx, cCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cCancel()
		removedFromQueue := m.removeQueuedPromptByRequestID(child.ID, runID)
		if !removedFromQueue && child.ID != caller.SessionID && m.activeSlotRequestID(child.ID) == runID {
			_ = m.CancelTurn(cancelCtx, child.ID)
		}
		if _, fs, fsum, ferr, term := m.followUpDoneChanAndState(runID); term {
			return m.buildSendAgentResult(caller, child, dlgID, runID, fs, fsum, ferr, queued, false, false), nil
		}
		if status, summary, errMsg, done := m.findFollowUpTurnOutcome(child.ID, runID); done {
			m.emitFollowUpLifecycle(cancelCtx, runID, status, summary, errMsg, "", 0, 0, true)
			return m.buildSendAgentResult(caller, child, dlgID, runID, status, summary, errMsg, queued, false, false), nil
		}
		m.emitFollowUpLifecycle(cancelCtx, runID, "cancelled", "", "parent turn cancelled", "", 0, 0, true)
		return m.buildSendAgentResult(caller, child, dlgID, runID, "cancelled", "", "parent turn cancelled", queued, false, false), nil
	}
	defer m.unregisterSyncWaiter(parentSlot, startTurnGen, waiterID)

	pollTicker := time.NewTicker(delegationWaitPollInterval)
	defer pollTicker.Stop()
	drainTicker := time.NewTicker(delegationDrainPollInterval)
	defer drainTicker.Stop()

	for {
		select {
		case <-doneCh:
			_, fs, fsum, ferr, _ := m.followUpDoneChanAndState(runID)
			return m.buildSendAgentResult(caller, child, dlgID, runID, fs, fsum, ferr, queued, false, false), nil

		case ev, ok := <-childEvCh:
			if !ok {
				childEvCh = nil
				continue
			}
			if ev.Type != core.EventSystemNotice {
				continue
			}
			if _, fs, fsum, ferr, term := m.followUpDoneChanAndState(runID); term {
				return m.buildSendAgentResult(caller, child, dlgID, runID, fs, fsum, ferr, queued, false, false), nil
			}
			if status, summary, errMsg, done := m.findFollowUpTurnOutcome(child.ID, runID); done {
				m.emitFollowUpLifecycle(ctx, runID, status, summary, errMsg, "", 0, 0, true)
				return m.buildSendAgentResult(caller, child, dlgID, runID, status, summary, errMsg, queued, false, false), nil
			}
			if !m.recoveryAllowed() {
				return m.buildSendAgentResult(caller, child, dlgID, runID, "running", "", "", queued, true, false), nil
			}

		case <-pollTicker.C:
			if _, fs, fsum, ferr, term := m.followUpDoneChanAndState(runID); term {
				return m.buildSendAgentResult(caller, child, dlgID, runID, fs, fsum, ferr, queued, false, false), nil
			}
			if status, summary, errMsg, done := m.findFollowUpTurnOutcome(child.ID, runID); done {
				m.emitFollowUpLifecycle(ctx, runID, status, summary, errMsg, "", 0, 0, true)
				return m.buildSendAgentResult(caller, child, dlgID, runID, status, summary, errMsg, queued, false, false), nil
			}
			if !m.recoveryAllowed() {
				return m.buildSendAgentResult(caller, child, dlgID, runID, "running", "", "", queued, true, false), nil
			}

		case <-drainTicker.C:
			if !m.recoveryAllowed() {
				return m.buildSendAgentResult(caller, child, dlgID, runID, "running", "", "", queued, true, false), nil
			}

		case <-waitCtx.Done():
			if _, fs, fsum, ferr, term := m.followUpDoneChanAndState(runID); term {
				return m.buildSendAgentResult(caller, child, dlgID, runID, fs, fsum, ferr, queued, false, false), nil
			}
			if status, summary, errMsg, done := m.findFollowUpTurnOutcome(child.ID, runID); done {
				m.emitFollowUpLifecycle(context.Background(), runID, status, summary, errMsg, "", 0, 0, true)
				return m.buildSendAgentResult(caller, child, dlgID, runID, status, summary, errMsg, queued, false, false), nil
			}
			if stoppedByParent.Load() {
				m.emitFollowUpLifecycle(context.Background(), runID, "cancelled", "", "parent turn cancelled", "", 0, 0, true)
				return m.buildSendAgentResult(caller, child, dlgID, runID, "cancelled", "", "parent turn cancelled", queued, false, false), nil
			}
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
				return m.buildSendAgentResult(caller, child, dlgID, runID, "running", "", "", queued, false, true), nil
			}
			return m.buildSendAgentResult(caller, child, dlgID, runID, "running", "", "", queued, false, false), ctx.Err()
		}
	}
}

// CancelAgent implements onecontext.AgentDelegator for cancelling a direct child agent session.
// It strictly enforces direct parent->child ownership, atomically cancels non-terminal delegations
// without overwriting completed/failed results, stops any running child turn, and emits a cancelled snapshot.
func (m *Manager) CancelAgent(ctx context.Context, caller core.WorkerSessionContext, childSessionID string) (core.CancelAgentResult, error) {
	parentSessionID := strings.TrimSpace(caller.SessionID)
	childSessionID = strings.TrimSpace(childSessionID)
	if parentSessionID == "" || childSessionID == "" {
		return core.CancelAgentResult{}, fmt.Errorf("caller session_id and child_session_id are required")
	}

	child, err := m.store.GetSession(ctx, childSessionID)
	if err != nil {
		return core.CancelAgentResult{}, fmt.Errorf("child session %q not found: %w", childSessionID, err)
	}
	if child.ParentSessionID != parentSessionID {
		return core.CancelAgentResult{}, fmt.Errorf("permission denied: session %q is not a direct child of %q", childSessionID, parentSessionID)
	}
	dlg, dlgErr := m.store.GetDelegationByChild(ctx, childSessionID)
	if dlgErr != nil && !errors.Is(dlgErr, store.ErrNotFound) {
		return core.CancelAgentResult{}, dlgErr
	}
	if dlgErr == nil && dlg.ParentSessionID != parentSessionID {
		return core.CancelAgentResult{}, fmt.Errorf("permission denied: delegation %q does not belong to %q", dlg.ID, parentSessionID)
	}

	var (
		runID     = childSessionID
		dlgID     = ""
		status    = string(child.Status)
		cancelled = false
	)
	if dlgErr == nil {
		runID = dlg.ID
		dlgID = dlg.ID
		status = dlg.Status
		updated, didCancel := m.cancelDelegationRecord(ctx, dlg.ID, "cancelled by parent agent")
		if updated.ID != "" {
			status = updated.Status
		}
		if didCancel {
			cancelled = true
			status = "cancelled"
		}
	}

	// Collect all non-terminal follow-up runs on this child (both running and queued).
	activeReqID := m.activeSlotRequestID(childSessionID)
	m.subagentMu.Lock()
	var nonTerminalFollowUps []string
	for id, info := range m.followUpRuns {
		if info != nil && info.childSessionID == childSessionID && !info.terminalEmitted {
			nonTerminalFollowUps = append(nonTerminalFollowUps, id)
		}
	}
	m.subagentMu.Unlock()
	sort.Strings(nonTerminalFollowUps)

	// Remove any queued follow-ups before cancelling the active child turn.
	removedQueued := make(map[string]bool)
	for _, fid := range nonTerminalFollowUps {
		if m.removeQueuedPromptByRequestID(childSessionID, fid) {
			removedQueued[fid] = true
		}
	}

	wasBusy := m.isSessionSlotBusy(childSessionID)
	if wasBusy || cancelled || len(nonTerminalFollowUps) > 0 {
		_ = m.CancelTurn(ctx, childSessionID)
	}

	for _, fid := range nonTerminalFollowUps {
		if removedQueued[fid] {
			m.emitFollowUpLifecycle(ctx, fid, "cancelled", "", "cancelled by parent agent", "", 0, 0, true)
			cancelled = true
			status = "cancelled"
			if runID == dlgID || runID == childSessionID {
				runID = fid
			}
			continue
		}
		fuStatus, _, _, done := m.findFollowUpTurnOutcome(childSessionID, fid)
		if !done || fuStatus == "cancelled" {
			m.emitFollowUpLifecycle(ctx, fid, "cancelled", "", "cancelled by parent agent", "", 0, 0, true)
			cancelled = true
			status = "cancelled"
			if fid == activeReqID || runID == dlgID || runID == childSessionID {
				runID = fid
			}
		} else if !cancelled && fuStatus != "" && fid == activeReqID {
			status = fuStatus
			runID = fid
		}
	}
	if len(nonTerminalFollowUps) == 0 && wasBusy && !cancelled {
		cancelled = true
		status = "cancelled"
	}

	msg := "child agent cancelled"
	if !cancelled {
		msg = fmt.Sprintf("child agent already %s", status)
	}
	return core.CancelAgentResult{
		RunID:          runID,
		DelegationID:   dlgID,
		ChildSessionID: childSessionID,
		Status:         status,
		Cancelled:      cancelled,
		Message:        msg,
	}, nil
}

func (m *Manager) emitFollowUpLifecycle(ctx context.Context, runID, status, summary, errMsg, latestStep string, stepCount int, detailSeq uint64, force bool) {
	m.subagentMu.Lock()
	info := m.followUpRuns[runID]
	if info == nil {
		m.subagentMu.Unlock()
		return
	}
	isTerm := isTerminalDelegationStatus(status)
	// Never overwrite a terminal follow-up lifecycle snapshot with a late non-terminal or duplicate terminal snapshot.
	if info.terminalEmitted {
		m.subagentMu.Unlock()
		return
	}
	now := time.Now().UTC()
	key := info.parentSessionID + "|" + runID
	if m.managedRuns == nil {
		m.managedRuns = make(map[string]*managedRunTrack)
	}
	tr, ok := m.managedRuns[key]
	if !ok {
		tr = &managedRunTrack{}
		m.managedRuns[key] = tr
	}
	if !force && !isTerm {
		changed := (latestStep != "" && latestStep != tr.latestStep) || (stepCount > tr.stepCount)
		if !changed || (!tr.lastEmitAt.IsZero() && now.Sub(tr.lastEmitAt) < subagentLifecycleThrottle) {
			m.subagentMu.Unlock()
			return
		}
	}
	tr.revision++
	rev := tr.revision
	tr.lastEmitAt = now
	if latestStep != "" {
		tr.latestStep = latestStep
	} else {
		latestStep = tr.latestStep
	}
	if stepCount > tr.stepCount {
		tr.stepCount = stepCount
	} else {
		stepCount = tr.stepCount
	}
	if isTerm {
		info.terminalEmitted = true
		info.finalStatus = status
		info.finalSummary = truncateRunes(summary, 1000)
		info.finalError = truncateRunes(errMsg, 400)
		if info.doneCh != nil {
			close(info.doneCh)
		}
	}
	parentSessionID := info.parentSessionID
	childSessionID := info.childSessionID
	delegationID := info.delegationID
	workerName := info.worker
	modelName := info.model
	title := info.title
	task := info.task
	startedAt := info.startedAt
	m.subagentMu.Unlock()

	parentSlot, err := m.getOrCreateSlot(parentSessionID)
	if err != nil {
		return
	}
	dur := now.Sub(startedAt).Milliseconds()
	if dur < 0 {
		dur = 0
	}
	depth := 1
	if m.store != nil {
		if parentSess, pErr := m.store.GetSession(ctx, parentSessionID); pErr == nil {
			depth = m.sessionDelegationDepth(ctx, parentSess) + 1
		}
	}
	snap := core.SubagentLifecyclePayload{
		SubagentRunRef: core.SubagentRunRef{
			RunID:           runID,
			ParentSessionID: parentSessionID,
			Kind:            core.SubagentKindManagedSession,
			Engine:          workerName,
			ChildSessionID:  childSessionID,
			DelegationID:    delegationID,
		},
		Revision:   rev,
		Model:      modelName,
		Title:      title,
		Task:       task,
		Status:     status,
		LatestStep: truncateRunes(latestStep, 160),
		StepCount:  stepCount,
		DetailSeq:  detailSeq,
		DurationMs: dur,
		Summary:    truncateRunes(summary, 1000),
		Error:      truncateRunes(errMsg, 400),
		Depth:      depth,
		ReadOnly:   false,
		ObservedAt: now,
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return
	}
	_, _ = m.appendAndPublish(parentSlot, core.CanonicalEvent{
		SessionID:     parentSessionID,
		Type:          core.EventSubagentLifecycle,
		SourceSurface: "delegation_followup",
		Worker:        workerName,
		Timestamp:     now,
		Payload:       raw,
	})
	touchRunningSlotActivity(parentSlot, now, true)
}

func (m *Manager) finishFollowUpRunIfAny(childSessionID, runID string) {
	if strings.TrimSpace(childSessionID) == "" || strings.TrimSpace(runID) == "" {
		return
	}
	m.subagentMu.Lock()
	info := m.followUpRuns[runID]
	alreadyDone := info == nil || info.terminalEmitted || info.childSessionID != childSessionID
	m.subagentMu.Unlock()
	if alreadyDone {
		return
	}
	status, summary, errMsg, done := m.findFollowUpTurnOutcome(childSessionID, runID)
	if !done {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m.emitFollowUpLifecycle(ctx, runID, status, summary, errMsg, "", 0, 0, true)
}

func (m *Manager) failFollowUpRunIfAny(runID string, err error) {
	if strings.TrimSpace(runID) == "" || err == nil {
		return
	}
	m.subagentMu.Lock()
	info := m.followUpRuns[runID]
	alreadyDone := info == nil || info.terminalEmitted
	m.subagentMu.Unlock()
	if alreadyDone {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m.emitFollowUpLifecycle(ctx, runID, "failed", "", err.Error(), "", 0, 0, true)
}

// GetAgentStatus implements onecontext.AgentDelegator.
// Strictly enforces direct parent->child ownership and guards against leaking corp child results to personal workers.
func (m *Manager) GetAgentStatus(ctx context.Context, caller core.WorkerSessionContext, childSessionID string) (core.AgentStatusResult, error) {
	parentSessionID := strings.TrimSpace(caller.SessionID)
	childSessionID = strings.TrimSpace(childSessionID)
	if parentSessionID == "" || childSessionID == "" {
		return core.AgentStatusResult{}, fmt.Errorf("caller session_id and child_session_id are required")
	}

	child, err := m.store.GetSession(ctx, childSessionID)
	if err != nil {
		return core.AgentStatusResult{}, fmt.Errorf("child session %q not found: %w", childSessionID, err)
	}
	dlg, dlgErr := m.store.GetDelegationByChild(ctx, childSessionID)
	if dlgErr != nil && !errors.Is(dlgErr, store.ErrNotFound) {
		return core.AgentStatusResult{}, dlgErr
	}

	// Strict direct parent-child ownership check.
	if child.ParentSessionID != parentSessionID {
		return core.AgentStatusResult{}, fmt.Errorf("permission denied: session %q is not a direct child of %q", childSessionID, parentSessionID)
	}
	if dlgErr == nil && dlg.ParentSessionID != parentSessionID {
		return core.AgentStatusResult{}, fmt.Errorf("permission denied: delegation %q does not belong to %q", dlg.ID, parentSessionID)
	}

	runID := childSessionID
	status := string(child.Status)
	workerName := child.ActiveWorker.AdapterName
	modelName := child.ActiveWorker.Model
	createdAt := child.CreatedAt
	var completedAt *time.Time
	var summary, errMsg, dlgID string
	if dlgErr == nil {
		runID = dlg.ID
		dlgID = dlg.ID
		status = dlg.Status
		if dlg.Worker != "" {
			workerName = dlg.Worker
		}
		if dlg.Model != "" {
			modelName = dlg.Model
		}
		createdAt = dlg.CreatedAt
		completedAt = dlg.CompletedAt
		summary = dlg.ResultSummary
		errMsg = dlg.Error
	}

	var durationMs int64
	if !createdAt.IsZero() {
		end := time.Now().UTC()
		if completedAt != nil && !completedAt.IsZero() {
			end = *completedAt
		}
		durationMs = end.Sub(createdAt).Milliseconds()
		if durationMs < 0 {
			durationMs = 0
		}
	}

	// Return-path trust-tier guard: prevent higher-trust (corp) child content from leaking to lower-trust (personal) caller.
	if m.shouldRedactChildForCaller(caller, child, workerName) {
		return core.AgentStatusResult{
			RunID:          runID,
			DelegationID:   dlgID,
			ChildSessionID: childSessionID,
			Status:         status,
			Worker:         workerName,
			Model:          modelName,
			Title:          child.Title,
			DurationMs:     durationMs,
			Summary:        "[合规隔离] 该子会话属于 corp 信任区，已按返回方向护栏屏蔽内容与步骤详情，请在 Web/飞书查看子会话原文。",
			Redacted:       true,
		}, nil
	}

	events, _ := m.ReplayEvents(ctx, childSessionID, 0)
	stepCount, latestStep, recentSteps := summarizeChildSteps(events, 5)
	if summary == "" && status == "completed" {
		summary = extractFinalAssistantConclusion(events, 1000)
	}

	return core.AgentStatusResult{
		RunID:          runID,
		DelegationID:   dlgID,
		ChildSessionID: childSessionID,
		Status:         status,
		Worker:         workerName,
		Model:          modelName,
		Title:          child.Title,
		LatestStep:     latestStep,
		RecentSteps:    recentSteps,
		StepCount:      stepCount,
		DurationMs:     durationMs,
		Summary:        truncateRunes(summary, 1000),
		Error:          errMsg,
	}, nil
}

func (m *Manager) sessionDelegationDepth(ctx context.Context, sess core.Session) int {
	depth := 0
	cur := sess
	seen := map[string]bool{cur.ID: true}
	for cur.ParentSessionID != "" && depth < 10 {
		if seen[cur.ParentSessionID] {
			break
		}
		seen[cur.ParentSessionID] = true
		depth++
		parent, err := m.store.GetSession(ctx, cur.ParentSessionID)
		if err != nil {
			break
		}
		cur = parent
	}
	return depth
}

func (m *Manager) markDelegationSkipContext(delegationID string) {
	if delegationID == "" {
		return
	}
	m.subagentMu.Lock()
	if m.skipContextDelegations == nil {
		m.skipContextDelegations = make(map[string]bool)
	}
	m.skipContextDelegations[delegationID] = true
	m.subagentMu.Unlock()
}

func (m *Manager) shouldSkipDelegationContext(delegationID string) bool {
	if delegationID == "" {
		return false
	}
	m.subagentMu.Lock()
	defer m.subagentMu.Unlock()
	return m.skipContextDelegations[delegationID]
}

func (m *Manager) clearDelegationSkipContext(delegationID string) {
	if delegationID == "" {
		return
	}
	m.subagentMu.Lock()
	delete(m.skipContextDelegations, delegationID)
	m.subagentMu.Unlock()
}

// emitManagedSubagentLifecycle publishes a full, self-contained EventSubagentLifecycle snapshot
// to the parent session timeline. When force==false (live step progress), updates are throttled >= 1.5s.
func (m *Manager) emitManagedSubagentLifecycle(ctx context.Context, dlg core.DelegationTask, latestStep string, stepCount int, detailSeq uint64, force bool) {
	if strings.TrimSpace(dlg.ParentSessionID) == "" || strings.TrimSpace(dlg.ID) == "" {
		return
	}
	parentSlot, err := m.getOrCreateSlot(dlg.ParentSessionID)
	if err != nil {
		return
	}

	key := dlg.ParentSessionID + "|" + dlg.ID
	now := time.Now().UTC()

	m.subagentMu.Lock()
	if m.managedRuns == nil {
		m.managedRuns = make(map[string]*managedRunTrack)
	}
	tr, ok := m.managedRuns[key]
	if !ok {
		tr = &managedRunTrack{}
		m.managedRuns[key] = tr
	}
	if !force {
		changed := (latestStep != "" && latestStep != tr.latestStep) || (stepCount > tr.stepCount)
		if !changed || (!tr.lastEmitAt.IsZero() && now.Sub(tr.lastEmitAt) < subagentLifecycleThrottle) {
			m.subagentMu.Unlock()
			return
		}
	}
	tr.revision++
	rev := tr.revision
	tr.lastEmitAt = now
	if latestStep != "" {
		tr.latestStep = latestStep
	} else {
		latestStep = tr.latestStep
	}
	if stepCount > tr.stepCount {
		tr.stepCount = stepCount
	} else {
		stepCount = tr.stepCount
	}
	m.subagentMu.Unlock()

	var durationMs int64
	if !dlg.CreatedAt.IsZero() {
		end := now
		if dlg.CompletedAt != nil && !dlg.CompletedAt.IsZero() {
			end = *dlg.CompletedAt
		}
		durationMs = end.Sub(dlg.CreatedAt).Milliseconds()
		if durationMs < 0 {
			durationMs = 0
		}
	}

	title := strings.TrimSpace(dlg.PresetName)
	if title == "" {
		title = dlg.Worker
	}
	depth := 1
	if parentSess, pErr := m.store.GetSession(ctx, dlg.ParentSessionID); pErr == nil {
		depth = m.sessionDelegationDepth(ctx, parentSess) + 1
	}

	snap := core.SubagentLifecyclePayload{
		SubagentRunRef: core.SubagentRunRef{
			RunID:           dlg.ID,
			ParentSessionID: dlg.ParentSessionID,
			Kind:            core.SubagentKindManagedSession,
			Engine:          dlg.Worker,
			ChildSessionID:  dlg.ChildSessionID,
			DelegationID:    dlg.ID,
		},
		Revision:   rev,
		Model:      dlg.Model,
		Title:      title,
		Task:       truncateRunes(dlg.Task, 300),
		Status:     dlg.Status,
		LatestStep: truncateRunes(latestStep, 160),
		StepCount:  stepCount,
		DetailSeq:  detailSeq,
		DurationMs: durationMs,
		Summary:    truncateRunes(dlg.ResultSummary, 1000),
		Error:      truncateRunes(dlg.Error, 400),
		Depth:      depth,
		ReadOnly:   false,
		ObservedAt: now,
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return
	}
	_, _ = m.appendAndPublish(parentSlot, core.CanonicalEvent{
		SessionID:     dlg.ParentSessionID,
		Type:          core.EventSubagentLifecycle,
		SourceSurface: "delegation",
		Worker:        dlg.Worker,
		Timestamp:     now,
		Payload:       raw,
	})
	touchRunningSlotActivity(parentSlot, now, true)
}

// notifyChildDelegationProgress updates parent's managed lifecycle snapshot (throttled) when a child session runs tools.
func (m *Manager) notifyChildDelegationProgress(childSessionID, latestStep string, detailSeq uint64) {
	if m.store == nil || strings.TrimSpace(childSessionID) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// If this child is running a follow-up run (independent run_id), update that run's snapshot.
	activeFollowUpID := m.activeSlotRequestID(childSessionID)
	var followUpInfo *followUpRunInfo
	var followUpNextCount int
	if activeFollowUpID != "" {
		m.subagentMu.Lock()
		if info := m.followUpRuns[activeFollowUpID]; info != nil && info.childSessionID == childSessionID && !info.terminalEmitted {
			followUpInfo = info
			key := info.parentSessionID + "|" + info.runID
			if m.managedRuns == nil {
				m.managedRuns = make(map[string]*managedRunTrack)
			}
			tr, ok := m.managedRuns[key]
			if !ok {
				tr = &managedRunTrack{}
				m.managedRuns[key] = tr
			}
			followUpNextCount = tr.stepCount + 1
		}
		m.subagentMu.Unlock()
	}
	if followUpInfo != nil {
		m.emitFollowUpLifecycle(ctx, followUpInfo.runID, "running", "", "", latestStep, followUpNextCount, detailSeq, false)
		return
	}

	dlg, err := m.store.GetDelegationByChild(ctx, childSessionID)
	if err != nil || dlg.Status != "running" {
		return
	}
	key := dlg.ParentSessionID + "|" + dlg.ID
	m.subagentMu.Lock()
	if m.managedRuns == nil {
		m.managedRuns = make(map[string]*managedRunTrack)
	}
	tr, ok := m.managedRuns[key]
	if !ok {
		tr = &managedRunTrack{}
		m.managedRuns[key] = tr
	}
	nextCount := tr.stepCount + 1
	m.subagentMu.Unlock()

	m.emitManagedSubagentLifecycle(ctx, dlg, latestStep, nextCount, detailSeq, false)
}

// startSubagentIngestLoop launches the bounded async consumer for pre-routed EventSubagentEvent items.
func (m *Manager) startSubagentIngestLoop() {
	m.subagentWg.Add(1)
	go func() {
		defer m.subagentWg.Done()
		for {
			select {
			case item, ok := <-m.subagentCh:
				if !ok {
					return
				}
				m.processSubagentInnerEvent(item.sessionID, item.ev)
			case <-m.subagentStopCh:
				// Drain remaining queued items briefly before exiting.
				for {
					select {
					case item := <-m.subagentCh:
						m.processSubagentInnerEvent(item.sessionID, item.ev)
					default:
						return
					}
				}
			}
		}
	}()
}

func (m *Manager) stopSubagentIngestLoop() {
	m.subagentStopOnce.Do(func() {
		if m.subagentStopCh != nil {
			close(m.subagentStopCh)
		}
	})
	m.subagentWg.Wait()
	if m.nativeSubLogs != nil {
		_ = m.nativeSubLogs.CloseAll()
	}
}

// ingestSubagentEvent enqueues a native subagent inner event for asynchronous persistence into NativeSubLog.
// It is strictly non-blocking so native subagent noise can never stall parent turn completion.
func (m *Manager) ingestSubagentEvent(sessionID string, ev core.CanonicalEvent) {
	if m.closed.Load() || m.subagentCh == nil {
		return
	}
	select {
	case m.subagentCh <- subagentIngestItem{sessionID: sessionID, ev: ev}:
	default:
		// Bounded queue saturated: drop rather than block parent worker pump.
	}
}

func (m *Manager) processSubagentInnerEvent(sessionID string, ev core.CanonicalEvent) {
	if m.nativeSubLogs == nil || len(ev.Payload) == 0 {
		return
	}
	var inner core.SubagentInnerEventPayload
	if err := json.Unmarshal(ev.Payload, &inner); err != nil {
		return
	}
	runID := strings.TrimSpace(inner.RunID)
	if err := core.ValidateSubagentRunID(runID); err != nil {
		return
	}
	engineName := strings.TrimSpace(inner.Engine)
	if engineName == "" {
		engineName = strings.TrimSpace(ev.Worker)
	}
	innerType := inner.InnerType
	if innerType == "" {
		innerType = core.EventWorkerDelta
	}
	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}

	innerEv := core.CanonicalEvent{
		SessionID: sessionID,
		Type:      innerType,
		Worker:    engineName,
		Timestamp: ts,
		Payload:   inner.Payload,
	}
	persisted, truncated, err := m.nativeSubLogs.Append(m.sessionDir(sessionID), runID, innerEv)
	if err != nil {
		return
	}

	now := time.Now().UTC()
	key := sessionID + "|" + runID

	m.subagentMu.Lock()
	if m.nativeRuns == nil {
		m.nativeRuns = make(map[string]*nativeRunState)
	}
	st, ok := m.nativeRuns[key]
	if !ok {
		st = &nativeRunState{
			ref: core.SubagentRunRef{
				RunID:           runID,
				ParentSessionID: sessionID,
				Kind:            core.SubagentKindNative,
				Engine:          engineName,
				NativeID:        strings.TrimSpace(inner.NativeID),
			},
			status:    "running",
			startedAt: ts,
		}
		m.nativeRuns[key] = st
	}
	if st.ref.Engine == "" && engineName != "" {
		st.ref.Engine = engineName
	}
	if st.ref.NativeID == "" && inner.NativeID != "" {
		st.ref.NativeID = strings.TrimSpace(inner.NativeID)
	}
	if !truncated && persisted.Seq > st.detailSeq {
		st.detailSeq = persisted.Seq
	}
	if truncated {
		st.truncated = true
	}

	terminal := false
	switch innerType {
	case core.EventWorkerToolCall:
		st.stepCount++
		if desc := describeToolPayload(inner.Payload); desc != "" {
			st.latestStep = desc
		}
	case core.EventWorkerDelta:
		var dp struct {
			Delta string `json:"delta"`
		}
		if json.Unmarshal(inner.Payload, &dp) == nil && strings.TrimSpace(dp.Delta) != "" {
			st.summary = truncateRunes(st.summary+dp.Delta, 1000)
			if st.latestStep == "" {
				st.latestStep = truncateRunes(strings.TrimSpace(dp.Delta), 120)
			}
		}
	case core.EventSystemNotice:
		outcome, msg := parseNoticeTurnOutcome(inner.Payload)
		switch outcome {
		case TurnOutcomeCompleted:
			st.status = "completed"
			terminal = true
		case TurnOutcomeInterrupted:
			st.status = "cancelled"
			terminal = true
		case TurnOutcomeFailed:
			st.status = "failed"
			st.errMsg = msg
			terminal = true
		}
	}

	statusChanged := st.status != st.lastEmittedStatus
	contentChanged := st.latestStep != st.lastEmittedStep || st.stepCount != st.lastEmittedCount || st.truncated != st.lastEmittedTrunc
	shouldEmit := st.revision == 0 || statusChanged || (contentChanged && now.Sub(st.lastEmitAt) >= subagentLifecycleThrottle)

	var snap core.SubagentLifecyclePayload
	if shouldEmit {
		st.revision++
		st.lastEmitAt = now
		st.lastEmittedStatus = st.status
		st.lastEmittedStep = st.latestStep
		st.lastEmittedCount = st.stepCount
		st.lastEmittedTrunc = st.truncated
		dur := now.Sub(st.startedAt).Milliseconds()
		if dur < 0 {
			dur = 0
		}
		snap = core.SubagentLifecyclePayload{
			SubagentRunRef: st.ref,
			Revision:       st.revision,
			Title:          st.title,
			Status:         st.status,
			LatestStep:     truncateRunes(st.latestStep, 160),
			StepCount:      st.stepCount,
			DetailSeq:      st.detailSeq,
			Truncated:      st.truncated,
			DurationMs:     dur,
			Summary:        truncateRunes(st.summary, 1000),
			Error:          truncateRunes(st.errMsg, 400),
			ReadOnly:       true,
			ObservedAt:     now,
		}
	}
	m.subagentMu.Unlock()

	if terminal {
		_ = m.nativeSubLogs.CloseRun(m.sessionDir(sessionID), runID)
	}
	if !shouldEmit {
		return
	}
	parentSlot, err := m.getOrCreateSlot(sessionID)
	if err != nil {
		return
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return
	}
	_, _ = m.appendAndPublish(parentSlot, core.CanonicalEvent{
		SessionID: sessionID,
		Type:      core.EventSubagentLifecycle,
		Worker:    snap.Engine,
		Timestamp: now,
		Payload:   raw,
	})
}

// ListSessionSubagents merges managed SQLite delegations, live/historical native subagent runs,
// and parent lifecycle snapshots into a single unified list for GET /api/v1/sessions/{id}/subagents.
func (m *Manager) ListSessionSubagents(ctx context.Context, sessionID string) ([]core.SubagentLifecyclePayload, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return []core.SubagentLifecyclePayload{}, nil
	}
	if m.store != nil {
		if _, err := m.store.GetSession(ctx, sessionID); err != nil {
			return nil, err
		}
	}

	byRun := make(map[string]core.SubagentLifecyclePayload)

	// 1. Seed from parent's persisted EventSubagentLifecycle events (captures both managed revisions & native runs).
	if events, err := m.ReplayEvents(ctx, sessionID, 0); err == nil {
		for _, ev := range events {
			if ev.Type != core.EventSubagentLifecycle || len(ev.Payload) == 0 {
				continue
			}
			var snap core.SubagentLifecyclePayload
			if json.Unmarshal(ev.Payload, &snap) != nil || snap.RunID == "" {
				continue
			}
			if prev, exists := byRun[snap.RunID]; !exists || snap.Revision >= prev.Revision {
				byRun[snap.RunID] = snap
			}
		}
	}

	// 2. Authoritatively merge managed delegations from SQLite (single source of truth for managed status).
	if m.store != nil {
		if dlgs, err := m.store.ListDelegationsByParent(ctx, sessionID, 100); err == nil {
			now := time.Now().UTC()
			for _, dlg := range dlgs {
				snap := byRun[dlg.ID]
				snap.RunID = dlg.ID
				snap.ParentSessionID = dlg.ParentSessionID
				snap.Kind = core.SubagentKindManagedSession
				snap.Engine = dlg.Worker
				snap.ChildSessionID = dlg.ChildSessionID
				snap.DelegationID = dlg.ID
				snap.Model = dlg.Model
				if snap.Title == "" {
					if strings.TrimSpace(dlg.PresetName) != "" {
						snap.Title = dlg.PresetName
					} else {
						snap.Title = dlg.Worker
					}
				}
				if snap.Task == "" {
					snap.Task = truncateRunes(dlg.Task, 300)
				}
				snap.Status = dlg.Status
				if dlg.ResultSummary != "" {
					snap.Summary = truncateRunes(dlg.ResultSummary, 1000)
				}
				if dlg.Error != "" {
					snap.Error = truncateRunes(dlg.Error, 400)
				}
				if !dlg.CreatedAt.IsZero() {
					end := now
					if dlg.CompletedAt != nil && !dlg.CompletedAt.IsZero() {
						end = *dlg.CompletedAt
					}
					snap.DurationMs = end.Sub(dlg.CreatedAt).Milliseconds()
					if snap.DurationMs < 0 {
						snap.DurationMs = 0
					}
				}
				if snap.ObservedAt.IsZero() {
					if dlg.CompletedAt != nil && !dlg.CompletedAt.IsZero() {
						snap.ObservedAt = *dlg.CompletedAt
					} else {
						snap.ObservedAt = dlg.CreatedAt
					}
				}
				if snap.Revision == 0 {
					snap.Revision = 1
				}
				byRun[dlg.ID] = snap
			}
		}
	}

	// 3. Reconcile native runs on disk & mark stale pre-restart "running" native runs as "unknown".
	if m.nativeSubLogs != nil {
		if runIDs, err := m.nativeSubLogs.ListRunIDs(m.sessionDir(sessionID)); err == nil {
			for _, runID := range runIDs {
				if _, exists := byRun[runID]; !exists {
					page, _ := m.nativeSubLogs.ReadPage(m.sessionDir(sessionID), runID, 0, 1)
					byRun[runID] = core.SubagentLifecyclePayload{
						SubagentRunRef: core.SubagentRunRef{
							RunID:           runID,
							ParentSessionID: sessionID,
							Kind:            core.SubagentKindNative,
						},
						Revision:   1,
						Status:     "unknown",
						DetailSeq:  page.LatestSeq,
						Truncated:  page.Truncated,
						ReadOnly:   true,
						ObservedAt: time.Now().UTC(),
					}
				}
			}
		}
	}

	m.subagentMu.Lock()
	for runID, snap := range byRun {
		if snap.Kind == core.SubagentKindNative && (snap.Status == "running" || snap.Status == "starting") {
			if _, alive := m.nativeRuns[sessionID+"|"+runID]; !alive {
				snap.Status = "unknown"
				byRun[runID] = snap
			}
		}
	}
	m.subagentMu.Unlock()

	out := make([]core.SubagentLifecyclePayload, 0, len(byRun))
	for _, snap := range byRun {
		out = append(out, snap)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ObservedAt.Equal(out[j].ObservedAt) {
			return out[i].ObservedAt.After(out[j].ObservedAt)
		}
		return out[i].RunID < out[j].RunID
	})
	return out, nil
}

// ReplaySubagentEvents returns a paginated event slice for either a managed child session
// (matched by delegation ID or child session ID owned by sessionID) or a native NativeSubLog run.
func (m *Manager) ReplaySubagentEvents(ctx context.Context, sessionID, runID string, afterSeq uint64, limit int) (core.SubagentEventsPage, error) {
	sessionID = strings.TrimSpace(sessionID)
	runID = strings.TrimSpace(runID)
	if limit <= 0 {
		limit = core.DefaultNativeSubLogPageLimit
	}
	if limit > core.MaxNativeSubLogPageLimit {
		limit = core.MaxNativeSubLogPageLimit
	}
	empty := core.SubagentEventsPage{Events: []core.CanonicalEvent{}, NextAfterSeq: afterSeq}
	if sessionID == "" || runID == "" {
		return empty, fmt.Errorf("session_id and run_id are required")
	}

	// Check active/tracked follow-up run_id ownership first.
	m.subagentMu.Lock()
	followInfo := m.followUpRuns[runID]
	m.subagentMu.Unlock()
	if followInfo != nil {
		if followInfo.parentSessionID != sessionID {
			return empty, fmt.Errorf("subagent %q does not belong to session %q", runID, sessionID)
		}
		return m.replayManagedChildPage(ctx, followInfo.childSessionID, afterSeq, limit)
	}

	// Check managed delegation ownership (runID may be delegation_id or child_session_id).
	if m.store != nil {
		if dlg, err := m.store.GetDelegationByID(ctx, runID); err == nil {
			if dlg.ParentSessionID != sessionID {
				return empty, fmt.Errorf("subagent %q does not belong to session %q", runID, sessionID)
			}
			return m.replayManagedChildPage(ctx, dlg.ChildSessionID, afterSeq, limit)
		}
		if dlg, err := m.store.GetDelegationByChild(ctx, runID); err == nil {
			if dlg.ParentSessionID != sessionID {
				return empty, fmt.Errorf("subagent %q does not belong to session %q", runID, sessionID)
			}
			return m.replayManagedChildPage(ctx, dlg.ChildSessionID, afterSeq, limit)
		}
	}

	// Fallback for persisted managed follow-up run_ids after daemon restart.
	if strings.HasPrefix(runID, "run_") && m.store != nil {
		if events, err := m.ReplayEvents(ctx, sessionID, 0); err == nil {
			for i := len(events) - 1; i >= 0; i-- {
				if events[i].Type != core.EventSubagentLifecycle || len(events[i].Payload) == 0 {
					continue
				}
				var snap core.SubagentLifecyclePayload
				if json.Unmarshal(events[i].Payload, &snap) == nil && snap.RunID == runID && snap.Kind == core.SubagentKindManagedSession && snap.ChildSessionID != "" {
					if childSess, cErr := m.store.GetSession(ctx, snap.ChildSessionID); cErr == nil && childSess.ParentSessionID == sessionID {
						return m.replayManagedChildPage(ctx, snap.ChildSessionID, afterSeq, limit)
					}
					break
				}
			}
		}
	}

	if err := core.ValidateSubagentRunID(runID); err != nil {
		return empty, err
	}
	if m.nativeSubLogs == nil {
		return empty, nil
	}
	return m.nativeSubLogs.ReadPage(m.sessionDir(sessionID), runID, afterSeq, limit)
}

func (m *Manager) replayManagedChildPage(ctx context.Context, childSessionID string, afterSeq uint64, limit int) (core.SubagentEventsPage, error) {
	all, err := m.ReplayEvents(ctx, childSessionID, 0)
	if err != nil {
		return core.SubagentEventsPage{Events: []core.CanonicalEvent{}, NextAfterSeq: afterSeq}, err
	}
	page := core.SubagentEventsPage{
		Events:       []core.CanonicalEvent{},
		NextAfterSeq: afterSeq,
	}
	for _, ev := range all {
		if ev.Seq > page.LatestSeq {
			page.LatestSeq = ev.Seq
		}
		if ev.Seq <= afterSeq {
			continue
		}
		if len(page.Events) < limit {
			page.Events = append(page.Events, ev)
		} else {
			page.HasMore = true
		}
	}
	if len(page.Events) > 0 {
		page.NextAfterSeq = page.Events[len(page.Events)-1].Seq
	}
	return page, nil
}

func describeToolPayload(raw json.RawMessage) string {
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil {
		return ""
	}
	t, _ := payload["title"].(string)
	s, _ := payload["summary"].(string)
	if t != "" && s != "" {
		return t + " · " + s
	}
	if s != "" {
		return s
	}
	if t != "" {
		return t
	}
	name, _ := payload["tool"].(string)
	return name
}

func summarizeChildSteps(events []core.CanonicalEvent, maxRecent int) (int, string, []string) {
	var steps []string
	for _, ev := range events {
		if ev.Type == core.EventWorkerToolCall {
			if desc := describeToolPayload(ev.Payload); desc != "" {
				steps = append(steps, truncateRunes(desc, 140))
			} else {
				steps = append(steps, "tool_call")
			}
		}
	}
	count := len(steps)
	if count == 0 {
		return 0, "", nil
	}
	latest := steps[count-1]
	if maxRecent > 0 && count > maxRecent {
		steps = steps[count-maxRecent:]
	}
	return count, latest, steps
}

// shouldRedactChildForCaller returns true when a higher-trust (corp) child's output must not
// be returned to a lower-trust (personal) caller worker.
func (m *Manager) shouldRedactChildForCaller(caller core.WorkerSessionContext, child core.Session, workerName string) bool {
	policy := m.GetRoutingPolicy()
	if strings.TrimSpace(workerName) == "" {
		workerName = child.ActiveWorker.AdapterName
	}
	childIsCorp := strings.EqualFold(strings.TrimSpace(child.Zone), routing.ZoneCorp) ||
		policy.EngineTrustTier(workerName) == routing.TrustTierCorp
	callerIsPersonal := strings.EqualFold(strings.TrimSpace(caller.TrustTier), routing.TrustTierPersonal) ||
		policy.EngineTrustTier(caller.Worker) == routing.TrustTierPersonal
	return childIsCorp && callerIsPersonal
}

// isDurableCrossZoneDelegation derives cross-zone corp->personal isolation purely from
// persisted parent/child session metadata + routing policy so recovery after daemon restart
// never loses isolation.
func (m *Manager) isDurableCrossZoneDelegation(parent, child core.Session, targetWorker string) bool {
	policy := m.GetRoutingPolicy()
	if strings.TrimSpace(targetWorker) == "" {
		targetWorker = child.ActiveWorker.AdapterName
	}
	parentIsCorp := strings.EqualFold(strings.TrimSpace(parent.Zone), routing.ZoneCorp) ||
		policy.EngineTrustTier(parent.ActiveWorker.AdapterName) == routing.TrustTierCorp
	childIsPersonal := strings.EqualFold(strings.TrimSpace(child.Zone), routing.ZonePersonal) ||
		policy.EngineTrustTier(targetWorker) == routing.TrustTierPersonal
	return parentIsCorp && childIsPersonal
}
