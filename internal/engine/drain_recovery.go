package engine

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

var errSessionBusyDuringReplay = errors.New("session slot is busy during deferred replay")

// SetCanaryBusyCheck installs a callback that reports whether a parent upgrade helper is still
// verifying canary health (holding upgrade_apply.lock), gating deferred prompt replay until confirmed.
func (m *Manager) SetCanaryBusyCheck(fn func() bool) {
	m.mu.Lock()
	m.canaryBusyCheck = fn
	m.mu.Unlock()
}

func (m *Manager) isCanaryBusy() bool {
	m.mu.RLock()
	fn := m.canaryBusyCheck
	m.mu.RUnlock()
	return fn != nil && fn()
}

// ScheduleDeferredReplay spawns a shutdown-tracked goroutine that waits for optional delay and
// canary cutover finalization, then replays all durably deferred prompts.
func (m *Manager) ScheduleDeferredReplay(delay time.Duration) {
	m.replayLaunchMu.Lock()
	if m.replayClosed || m.closed.Load() {
		m.replayLaunchMu.Unlock()
		return
	}
	if m.replayCtx == nil {
		m.replayCtx, m.replayCancel = context.WithCancel(context.Background())
	}
	rctx := m.replayCtx
	m.replayWg.Add(1)
	m.replayLaunchMu.Unlock()

	go func() {
		defer m.replayWg.Done()
		if delay > 0 {
			select {
			case <-rctx.Done():
				return
			case <-time.After(delay):
			}
		}
		for m.isCanaryBusy() {
			select {
			case <-rctx.Done():
				return
			case <-time.After(250 * time.Millisecond):
			}
		}
		if n := m.ReplayDeferredPrompts(rctx); n > 0 {
			log.Printf("replayed %d deferred prompt(s) queued during upgrade drain", n)
		}
		m.reconcileWork(rctx)
	}()
}

func (m *Manager) stopReplayWorkers() {
	m.replayLaunchMu.Lock()
	m.replayClosed = true
	cancel := m.replayCancel
	m.replayLaunchMu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.replayWg.Wait()
}

// ActiveSessionSnapshots returns metadata about every session currently running, dispatching,
// or holding queued turns so authenticated upgrade diagnostics expose exact drain blockers.
func (m *Manager) ActiveSessionSnapshots() []core.ActiveSessionSnapshot {
	type slotRef struct {
		id   string
		slot *runtimeSlot
	}
	m.mu.RLock()
	refs := make([]slotRef, 0, len(m.slots))
	for id, slot := range m.slots {
		if slot != nil {
			refs = append(refs, slotRef{id: id, slot: slot})
		}
	}
	m.mu.RUnlock()

	now := time.Now()
	var out []core.ActiveSessionSnapshot
	for _, r := range refs {
		r.slot.mu.Lock()
		active := r.slot.running || r.slot.dispatching || r.slot.rolloverInProgress || len(r.slot.queue) > 0
		adapter := r.slot.adapter
		startedAt := r.slot.startedAt
		r.slot.mu.Unlock()
		if !active {
			continue
		}
		snap := core.ActiveSessionSnapshot{
			ID:      r.id,
			Adapter: adapter,
		}
		if !startedAt.IsZero() {
			if sec := int64(now.Sub(startedAt).Seconds()); sec > 0 {
				snap.ElapsedSec = sec
			}
		}
		if m.store != nil {
			if sess, err := m.store.GetSession(context.Background(), r.id); err == nil {
				snap.Title = sess.Title
				if snap.Adapter == "" {
					snap.Adapter = sess.ActiveWorker.AdapterName
				}
			}
		}
		out = append(out, snap)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ElapsedSec != out[j].ElapsedSec {
			return out[i].ElapsedSec > out[j].ElapsedSec
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// isDeferrableUserSurface restricts upgrade-drain persistence to surfaces whose callers
// explicitly understand core.ErrDeferredForUpgrade, preventing internal delegations,
// cron runs, or self-commands from recording failure while also replaying later.
func isDeferrableUserSurface(surfaceName string) bool {
	switch strings.ToLower(strings.TrimSpace(surfaceName)) {
	case "", "web", "feishu", "tui", "cli", "feishu-auto-alert", "feishu-inbox":
		return true
	default:
		return false
	}
}

type replayNoDeferKey struct{}

func isReplayNoDefer(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(replayNoDeferKey{}).(bool)
	return v
}

func (m *Manager) deferPromptDuringDrain(ctx context.Context, sessionID, surfaceName, text, mode string, useQuote bool, quoteDecisionID string, attachments []core.Attachment) (bool, error) {
	if isReplayNoDefer(ctx) {
		return false, core.ErrDeferredForUpgrade
	}
	if !isDeferrableUserSurface(surfaceName) {
		return false, fmt.Errorf("axond is draining for upgrade; please retry in a few seconds")
	}
	text = strings.TrimSpace(text)
	if text == "" && len(attachments) == 0 {
		return false, fmt.Errorf("prompt text must not be empty")
	}
	if m.store == nil {
		return false, fmt.Errorf("axond is draining for upgrade; please retry in a few seconds")
	}
	if surfaceName == "" {
		surfaceName = "web"
	}
	if strings.TrimSpace(mode) == "" {
		mode = "auto"
	}
	dp := core.DeferredPrompt{
		ID:              newQueueID(),
		RequestID:       core.PromptRequestIDFromContext(ctx),
		PublicGroup:     core.PromptIsPublicGroupFromContext(ctx),
		SessionID:       sessionID,
		Surface:         surfaceName,
		Text:            text,
		Mode:            mode,
		UseQuote:        useQuote || strings.TrimSpace(quoteDecisionID) != "",
		QuoteDecisionID: strings.TrimSpace(quoteDecisionID),
		Attachments:     append([]core.Attachment(nil), attachments...),
		CreatedAt:       time.Now().UTC(),
	}

	// Linearize enqueue against ReplayDeferredPrompts under replayMu so an enqueue that races
	// with draining clearing to false can never be stranded after a drain-clear replay snapshot.
	m.replayMu.Lock()
	if err := m.store.EnqueueDeferredPrompt(ctx, dp); err != nil {
		m.replayMu.Unlock()
		return false, fmt.Errorf("axond is draining for upgrade (failed to queue prompt: %v)", err)
	}
	m.hasDeferredPrompts.Store(true)
	drainCleared := !m.isDraining() && !m.closed.Load()
	m.replayMu.Unlock()

	if drainCleared {
		m.ScheduleDeferredReplay(0)
	}
	return true, core.ErrDeferredForUpgrade
}

func (m *Manager) isSessionSlotBusy(sessionID string) bool {
	m.mu.RLock()
	slot := m.slots[sessionID]
	m.mu.RUnlock()
	if slot == nil {
		return false
	}
	slot.mu.Lock()
	busy := slot.running || slot.dispatching || slot.rolloverInProgress || len(slot.queue) > 0
	slot.mu.Unlock()
	return busy
}

// ReplayDeferredPrompts dispatches prompts durably deferred during an upgrade drain in FIFO order.
// It dispatches strictly onto idle sessions (rejecting RAM-only queuing via replayNoDeferKey) and
// deletes each SQLite row ONLY after durable handoff (EventUserMessage appended to events.jsonl),
// leaving subsequent prompts for busy sessions safely in SQLite until their active turn completes.
func (m *Manager) ReplayDeferredPrompts(ctx context.Context) int {
	if m.store == nil || m.isDraining() || m.isCanaryBusy() || m.closed.Load() {
		return 0
	}
	m.replayMu.Lock()
	defer m.replayMu.Unlock()

	if m.isDraining() || m.isCanaryBusy() || m.closed.Load() || ctx.Err() != nil {
		return 0
	}
	items, err := m.store.ListDeferredPrompts(ctx)
	if err != nil {
		return 0
	}
	if len(items) == 0 {
		m.hasDeferredPrompts.Store(false)
		return 0
	}
	m.hasDeferredPrompts.Store(true)

	replayed := 0
	remaining := 0
	dispatchedSessions := make(map[string]bool)
	for _, item := range items {
		if ctx.Err() != nil || m.isDraining() || m.isCanaryBusy() || m.closed.Load() {
			remaining++
			continue
		}
		if dispatchedSessions[item.SessionID] || m.isSessionSlotBusy(item.SessionID) {
			remaining++
			continue
		}
		if _, sErr := m.store.GetSession(ctx, item.SessionID); sErr != nil {
			if errors.Is(sErr, store.ErrNotFound) {
				_ = m.store.DeleteDeferredPrompt(ctx, item.ID)
			} else {
				log.Printf("warning: deferring replay of prompt %s (session lookup transient error: %v)", item.ID, sErr)
				remaining++
			}
			continue
		}
		replayItemCtx := context.WithValue(ctx, replayNoDeferKey{}, true)
		if item.RequestID != "" {
			replayItemCtx = core.WithPromptRequestID(replayItemCtx, item.RequestID)
		}
		if item.PublicGroup {
			replayItemCtx = core.WithPromptPublicGroup(replayItemCtx, true)
		}
		var sendErr error
		if item.UseQuote || item.QuoteDecisionID != "" {
			_, sendErr = m.SendPromptWithQuote(replayItemCtx, item.SessionID, item.Surface, item.Text, item.Mode, item.QuoteDecisionID, item.Attachments)
		} else {
			_, sendErr = m.SendPromptWithAttachments(replayItemCtx, item.SessionID, item.Surface, item.Text, item.Mode, item.Attachments)
		}
		if sendErr != nil {
			remaining++
			if errors.Is(sendErr, errSessionBusyDuringReplay) {
				// Concurrent prompt took the slot; keep row durably in SQLite until that turn finishes.
				dispatchedSessions[item.SessionID] = true
				continue
			}
			if errors.Is(sendErr, core.ErrDeferredForUpgrade) {
				break
			}
			log.Printf("warning: failed to replay deferred prompt %s for session %s: %v", item.ID, item.SessionID, sendErr)
			continue
		}
		if m.isSessionSlotBusy(item.SessionID) {
			dispatchedSessions[item.SessionID] = true
		}
		if delErr := m.store.DeleteDeferredPrompt(ctx, item.ID); delErr != nil {
			log.Printf("warning: failed to delete replayed deferred prompt %s: %v", item.ID, delErr)
		}
		replayed++
	}
	if remaining == 0 {
		if left, lErr := m.store.ListDeferredPrompts(ctx); lErr == nil && len(left) == 0 {
			m.hasDeferredPrompts.Store(false)
		}
	}
	return replayed
}
