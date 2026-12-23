package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

type callbackKey struct{}

func delegationTerminal(status string) bool {
	return status == "completed" || status == "failed" || status == "cancelled"
}

func (m *Manager) recoveryAllowed() bool {
	return m.store != nil && !m.closed.Load() && !m.isDraining() && !m.isCanaryBusy()
}

// A scheduled replay, the 30s watchdog and a drain-clear signal may overlap.
// Do not share a transaction (or a lock) with a worker call.
func (m *Manager) reconcileWork(ctx context.Context) {
	if !m.recoveryAllowed() || !m.recovering.CompareAndSwap(false, true) {
		return
	}
	defer m.recovering.Store(false)
	m.reconcileDelegations(ctx)
	batches, err := m.store.UnfinishedBatches(ctx)
	if err != nil {
		log.Printf("batch reconciliation: %v", err)
		return
	}
	for _, b := range batches {
		if ctx.Err() != nil || !m.recoveryAllowed() {
			return
		}
		switch b.State {
		case "waiting", "ready":
			// A restart can separate a terminal SQLite update from its progress event.
			if items, err := m.store.ListDelegationsByBatch(ctx, b.ID); err == nil {
				done := 0
				var latest core.DelegationTask
				for _, d := range items {
					if delegationTerminal(d.Status) {
						done++
						latest = d
					}
				}
				if done > b.Reported {
					m.publishBatchProgressNotice(ctx, b.ParentID, b.ID, latest, "已恢复专家批次进度")
				}
			}
			m.checkAndFanInBatch(b.ParentID, b.ID)
		case "sending", "accepted":
			// A process may have died after a tool ran but before the turn finished.
			// Never replay an ambiguous callback as a new instruction.
			if b.Owner != m.bootID && !m.restoreCallbackOutcome(ctx, b) {
				m.failCallback(b, "服务重启，无法确认上次汇总是否完成。请核对主会话后再决定是否重试。")
			}
		}
	}
}

// The terminal event is appended before the outbox acknowledgement. A
// crash in between must not turn a completed delivery into an alarm.
func (m *Manager) restoreCallbackOutcome(ctx context.Context, b store.DelegationBatch) bool {
	events, err := m.ReplayEvents(ctx, b.ParentID, 0)
	if err != nil {
		return false
	}
	active := false
	for _, e := range events {
		if e.Type == core.EventUserMessage {
			var p struct {
				ID string `json:"delivery_id"`
			}
			active = e.SourceSurface == "super_callback" && json.Unmarshal(e.Payload, &p) == nil && p.ID == b.ID
		}
		if active && e.Type == core.EventSystemNotice && e.Worker != "" && e.SourceSurface != "watchdog" {
			if outcome, _ := parseNoticeTurnOutcome(e.Payload); outcome != TurnOutcomeNone {
				if outcome != TurnOutcomeCompleted {
					return false
				}
				return m.store.FinishCallback(ctx, b.ID, b.Owner, true) == nil
			}
		}
	}
	return false
}

func (m *Manager) failCallback(b store.DelegationBatch, reason string) {
	ok, err := m.store.AdvanceCallback(context.Background(), b.ID, b.State, b.Owner, "failed", b.Owner, reason)
	if err != nil {
		log.Printf("callback %s failure transition: %v", b.ID, err)
		return
	}
	if !ok {
		return
	}
	log.Printf("batch %s callback failed: %s", b.ID, reason)
	m.mu.RLock()
	notify := m.watchdogNotifier
	m.mu.RUnlock()
	if cfg := m.GetWatchdogConfig(); cfg.Enabled && cfg.NotifyFeishu && notify != nil {
		go notify(context.Background(), core.StalledSessionAlert{SessionID: b.ParentID, SessionTitle: "专家批次 " + b.ID, Phase: "super_callback", Diagnosis: reason, DetectedAt: time.Now().UTC(), AlertCount: 1})
	}
	items, err := m.store.ListDelegationsByBatch(context.Background(), b.ID)
	if err == nil && len(items) > 0 {
		m.publishBatchProgressNotice(context.Background(), b.ParentID, b.ID, items[len(items)-1], "⚠️ 专家批次 "+b.ID+" 汇总异常。"+reason)
	}
}

// A busy parent keeps the callback in SQLite. The in-memory turn queue is
// deliberately bypassed, since it disappears on upgrade or crash.
func (m *Manager) checkAndFanInBatch(parentID, batchID string) {
	if parentID == "" || batchID == "" || m.store == nil || m.closed.Load() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	parent, err := m.store.GetSession(ctx, parentID)
	if err != nil {
		return
	}
	slot, err := m.getOrCreateSlot(parentID)
	if err != nil {
		return
	}
	// Serialize instead of dropping a concurrent final-child wakeup.
	slot.batchCheckMu.Lock()
	defer slot.batchCheckMu.Unlock()
	slot.mu.Lock()
	spawning := slot.running && slot.activeBatchID == batchID
	slot.mu.Unlock()
	if spawning {
		return
	}
	ready, err := m.store.SealDelegationBatch(ctx, batchID, parentID, parent.IsSuper)
	if err != nil {
		log.Printf("seal batch %s: %v", batchID, err)
		return
	}
	if !ready || !m.recoveryAllowed() {
		return
	}
	items, err := m.store.ListDelegationsByBatch(ctx, batchID)
	if err != nil || len(items) == 0 {
		return
	}
	for _, d := range items {
		if !delegationTerminal(d.Status) {
			return
		}
	}
	ctx = context.WithValue(ctx, replayNoDeferKey{}, true)
	ctx = context.WithValue(ctx, callbackKey{}, batchID)
	_, err = m.SendPromptWithMode(ctx, parentID, "super_callback", batchCallbackText(batchID, items), "queue")
	if errors.Is(err, errSessionBusyDuringReplay) {
		slot.mu.Lock()
		slot.awaitingCallback = slot.running || slot.dispatching
		idle := !slot.awaitingCallback
		slot.mu.Unlock()
		if idle {
			m.ScheduleDeferredReplay(0)
		}
		return
	}
	if err == nil || errors.Is(err, core.ErrDeferredForUpgrade) {
		return
	}
	// Errors before handoff can be retried. An ambiguous Prompt error is
	// handled by dispatchPromptNow and never returns to ready.
	log.Printf("callback %s: %v", batchID, err)
	if exhausted, dbErr := m.store.RecordCallbackFailure(ctx, batchID, err.Error()); dbErr != nil {
		log.Printf("record callback %s: %v", batchID, dbErr)
	} else if exhausted {
		m.failCallback(store.DelegationBatch{ID: batchID, ParentID: parentID, State: "ready"}, "汇总连续派发失败，请检查主会话引擎。")
	}
}

func (m *Manager) beginCallback(ctx context.Context, id string) error {
	if !m.recoveryAllowed() {
		return core.ErrDeferredForUpgrade
	}
	ok, err := m.store.AdvanceCallback(ctx, id, "ready", "", "sending", m.bootID, "")
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("callback %s already claimed", id)
	}
	return nil
}

func (m *Manager) finishCallback(parent, id string, success bool) {
	if id == "" {
		return
	}
	// A very fast worker can emit its terminal event before Prompt returns.
	// Accept both phases atomically so the late acceptance cannot undo it.
	if err := m.store.FinishCallback(context.Background(), id, m.bootID, success); err != nil {
		log.Printf("finish callback %s of %s: %v", id, parent, err)
	}
}
