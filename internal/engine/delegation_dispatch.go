package engine

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
)

type delegationKey struct{}

func delegationDeferredNotice(d core.DelegationTask) string {
	return fmt.Sprintf("⏳ 已受理后台专家 %s 的任务，升级结束后将自动派发，无需重试（子会话 %s）", d.PresetName, d.ChildSessionID)
}

// Both first delivery and replay must claim the same durable task. The child
// lock also excludes the watchdog during handoff, before slot.running is set.
func (m *Manager) dispatchDelegation(ctx context.Context, d core.DelegationTask) (core.DelegationTask, error) {
	return m.dispatchDelegationWithAttachments(ctx, d, nil)
}

func (m *Manager) dispatchDelegationWithAttachments(ctx context.Context, d core.DelegationTask, attachments []core.Attachment) (core.DelegationTask, error) {
	return m.dispatchDelegationWithOptions(ctx, d, attachments, m.shouldSkipDelegationContext(d.ID))
}

func (m *Manager) dispatchDelegationWithOptions(ctx context.Context, d core.DelegationTask, attachments []core.Attachment, skipParentContext bool) (core.DelegationTask, error) {
	if !m.recoveryAllowed() && d.Status == "deferred" {
		return d, nil
	}
	if !skipParentContext && m.shouldSkipDelegationContext(d.ID) {
		skipParentContext = true
	}
	child, err := m.getOrCreateSlot(d.ChildSessionID)
	if err != nil {
		return d, err
	}
	child.delegationMu.Lock()
	defer child.delegationMu.Unlock()
	if ok, err := m.store.ClaimDelegation(ctx, d.ID, m.bootID); err != nil {
		return d, err
	} else if !ok {
		return m.store.GetDelegationByChild(ctx, d.ChildSessionID)
	}
	d.Status = "dispatching"
	// After acceptance a disconnected HTTP caller cannot cancel the handoff
	// or prevent its durable outcome from being recorded.
	dispatchCtx := context.WithValue(context.WithoutCancel(ctx), replayNoDeferKey{}, true)
	parent, err := m.store.GetSession(dispatchCtx, d.ParentSessionID)
	if err == nil && !m.recoveryAllowed() {
		err = core.ErrDeferredForUpgrade
	}
	if err == nil {
		tag := d.Worker
		if d.Model != "" {
			tag += "/" + d.Model
		}
		if childSess, cErr := m.store.GetSession(dispatchCtx, d.ChildSessionID); cErr == nil {
			if !skipParentContext && m.isDurableCrossZoneDelegation(parent, childSess, d.Worker) {
				skipParentContext = true
			}
			repo := strings.TrimSpace(childSess.RepoPath)
			if repo == "" {
				repo = strings.TrimSpace(childSess.WorktreePath)
			}
			if repo != "" {
				tag += " · 工作区：" + filepath.Base(filepath.Clean(repo))
			}
		}
		if d.RoutingReason != "" {
			tag += " · 路由理由：" + truncateRunes(d.RoutingReason, 60)
		}
		var prompt string
		if skipParentContext {
			m.publishBatchProgressNotice(dispatchCtx, d.ParentSessionID, d.BatchID, d,
				fmt.Sprintf("🤖 已委派后台专家 %s %s（跨区上下文隔离 · 仅传递任务 · 引擎：%s，子会话 %s）执行子任务：%s", d.PresetAvatar, d.PresetName, tag, d.ChildSessionID, truncateRunes(d.Task, 140)))
			prompt = fmt.Sprintf("[来自主会话的子任务（跨区上下文隔离模式）]\n请独立、高效地完成以下子任务并直接给出结构化结论：\n\n%s", d.Task)
		} else {
			m.publishBatchProgressNotice(dispatchCtx, d.ParentSessionID, d.BatchID, d,
				fmt.Sprintf("🤖 已委派后台专家 %s %s（已携带主会话上下文 · 引擎：%s，子会话 %s）执行子任务：%s", d.PresetAvatar, d.PresetName, tag, d.ChildSessionID, truncateRunes(d.Task, 140)))

			maxTurns, maxRunes := 8, 6000
			if parent.IsSuper {
				maxTurns, maxRunes = 4, 2500
			}
			parentEvents, _ := m.ReplayEvents(dispatchCtx, parent.ID, 0)
			parentLogPath := filepath.Join(m.sessionDir(parent.ID), "events.jsonl")
			parentBrief := core.CompileDelegationContext(parent, parentEvents, parentLogPath, maxTurns, maxRunes)

			var pb strings.Builder
			parentTitle := strings.TrimSpace(parent.Title)
			if parentTitle == "" {
				parentTitle = parent.ID
			}
			fmt.Fprintf(&pb, "[来自主会话「%s」(%s) 的后台委派子任务]\n请独立、高效地完成以下子任务并直接给出结构化结论：\n\n%s", parentTitle, parent.ID, d.Task)
			if parentBrief != "" {
				pb.WriteString("\n\n---\n\n")
				pb.WriteString(parentBrief)
			}
			if strings.EqualFold(strings.TrimSpace(d.PresetID), "rsi") && strings.TrimSpace(m.dataDir) != "" {
				fmt.Fprintf(&pb, "\n\n### Axon 运行时诊断路径\n- **数据目录**: `%s`（含各会话 `sessions/<id>/events.jsonl` 与运行日志）\n", m.dataDir)
			}
			prompt = pb.String()
		}

		dispatchCtx = context.WithValue(dispatchCtx, delegationKey{}, d.ID)
		if len(attachments) > 0 {
			_, err = m.SendPromptWithAttachments(dispatchCtx, d.ChildSessionID, "delegation", prompt, "auto", attachments)
		} else {
			err = m.SendPrompt(dispatchCtx, d.ChildSessionID, "delegation", prompt)
		}
	}
	if err == nil {
		d.Status = "running"
		m.clearDelegationSkipContext(d.ID)
		m.emitManagedSubagentLifecycle(dispatchCtx, d, "", 0, 0, true)
		return d, nil
	}
	// These two typed refusals occur before any worker can accept a prompt.
	// Never infer retryability from a worker error string or missing tool event.
	if errors.Is(err, core.ErrDeferredForUpgrade) || errors.Is(err, errSessionBusyDuringReplay) {
		d.Status = "deferred"
		notice := delegationDeferredNotice(d)
		if errors.Is(err, errSessionBusyDuringReplay) {
			d.Status = "retry_wait"
			notice = "⏳ 子会话繁忙，后台专家任务已受理，待空闲后自动派发"
		}
		if ok, e := m.store.ResolveDelegation(dispatchCtx, d); e != nil {
			return d, e
		} else if !ok {
			return m.store.GetDelegationByChild(dispatchCtx, d.ChildSessionID)
		}
		m.emitManagedSubagentLifecycle(dispatchCtx, d, "", 0, 0, true)
		m.publishBatchProgressNotice(dispatchCtx, d.ParentSessionID, d.BatchID, d, notice)
		return d, nil
	}
	m.completeDelegation(dispatchCtx, d, true, err.Error(), "")
	updated, readErr := m.store.GetDelegationByChild(dispatchCtx, d.ChildSessionID)
	if readErr != nil {
		return d, readErr
	}
	return updated, err
}

// reconcileDelegations runs after startup, cancelled upgrades and periodically.
// Only work that is known not to have reached a worker is eligible for replay.
func (m *Manager) reconcileDelegations(ctx context.Context) {
	if !m.recoveryAllowed() {
		return
	}
	tasks, err := m.store.DelegationsToReconcile(ctx, m.bootID)
	if err != nil {
		log.Printf("list recoverable delegations: %v", err)
		return
	}
	for _, d := range tasks {
		if ctx.Err() != nil || !m.recoveryAllowed() {
			return
		}
		if m.isSessionSlotBusy(d.ChildSessionID) {
			continue
		}
		if d.Status != "running" {
			if _, err := m.dispatchDelegation(ctx, d); err != nil {
				log.Printf("recover delegation %s: %v", d.ID, err)
			}
			continue
		}
		child, err := m.getOrCreateSlot(d.ChildSessionID)
		if err != nil || !child.delegationMu.TryLock() {
			continue
		}
		if !m.isSessionSlotBusy(d.ChildSessionID) {
			// Restore a logged outcome if a shutdown interrupted the async
			// completion callback. Otherwise fail closed, never double-run.
			m.finishDelegationIfChild(d.ChildSessionID)
			m.completeDelegation(ctx, d, true, "进程或专家意外中断，执行结果未知，请核实副作用后再重试。", "")
		}
		child.delegationMu.Unlock()
	}
}
