package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

const (
	// SuperRolloverSoftCapTokens triggers lossless rollover before huge-window models enter context rot.
	SuperRolloverSoftCapTokens = 200000
	// SuperRolloverThresholdPct triggers lossless rollover once utilization reaches 75%.
	SuperRolloverThresholdPct = 75.0

	superRolloverCooldown         = 10 * time.Minute
	superRolloverDecisionGrace    = 30 * time.Minute
	superRolloverDialogueWindow   = 24 * time.Hour
	superRolloverDialogueMaxRunes = 16000
)

func configuredSuperRolloverSoftCapTokens() int64 {
	if raw := strings.TrimSpace(os.Getenv("AXON_SUPER_ROLLOVER_SOFT_CAP_TOKENS")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n >= 50000 {
			return n
		}
	}
	return SuperRolloverSoftCapTokens
}

// PerformSuperRollover atomically rolls a SuperBrain session onto a fresh physical native generation
// with zero deadlocks and zero loss of NativeSessionID if persistence fails (P1-6).
func (m *Manager) PerformSuperRollover(ctx context.Context, sessionID, trigger string) (core.SuperRolloverSnapshot, error) {
	if m.store == nil {
		return core.SuperRolloverSnapshot{}, fmt.Errorf("store not initialized")
	}
	trigger = strings.ToLower(strings.TrimSpace(trigger))
	if trigger == "" {
		trigger = "manual"
	}
	if strings.TrimSpace(sessionID) == "" {
		superSess, err := m.GetOrCreateSuperSession(ctx)
		if err != nil {
			return core.SuperRolloverSnapshot{}, err
		}
		sessionID = superSess.ID
	}

	if _, err := m.store.GetSession(ctx, sessionID); err != nil {
		return core.SuperRolloverSnapshot{}, err
	}

	slot, err := m.getOrCreateSlot(sessionID)
	if err != nil {
		return core.SuperRolloverSnapshot{}, err
	}

	// P1-6 Idle Barrier under slot.mu: NEVER interrupt a busy turn or hold slot.mu during I/O.
	slot.mu.Lock()
	busy := slot.running || slot.dispatching || len(slot.queue) > 0 || slot.rolloverInProgress
	if busy {
		slot.mu.Unlock()
		if trigger == "auto" {
			return core.SuperRolloverSnapshot{}, nil
		}
		return core.SuperRolloverSnapshot{}, fmt.Errorf("中枢主脑当前正在执行或有排队消息，暂不能执行上下文轮换，请等待本轮空闲后重试")
	}
	slot.rolloverInProgress = true
	slot.mu.Unlock()

	defer func() {
		var nextItem *queuedPromptEntry
		slot.mu.Lock()
		slot.rolloverInProgress = false
		if !slot.running && !slot.dispatching && !slot.stopRequested && len(slot.queue) > 0 {
			item := slot.queue[0]
			slot.queue = slot.queue[1:]
			nextItem = &item
			slot.dispatching = true
		}
		slot.mu.Unlock()

		if nextItem != nil {
			go func(item queuedPromptEntry) {
				nextCtx := item.contextFrom(context.Background())
				_ = m.dispatchPromptNow(nextCtx, sessionID, item.Surface, item.Text, item.Attachments)
			}(*nextItem)
		} else if m.hasDeferredPrompts.Load() && !m.isDraining() && !m.closed.Load() {
			m.ScheduleDeferredReplay(0)
		}
	}()

	// All DB reads, World View assembly, and EventLog replay happen strictly OUTSIDE slot.mu.
	sess, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return core.SuperRolloverSnapshot{}, err
	}
	if !sess.IsSuper {
		return core.SuperRolloverSnapshot{}, fmt.Errorf("session %q is not a super brain session", sessionID)
	}
	zone := core.NormalizeWorldZone(sess.Zone)
	ctxPct, _ := m.estimateSuperContextUsage(ctx, sessionID)

	worldSnapshot, activeCaseIDs, err := m.AssembleBrainWorldView(ctx, zone, sess.ActiveWorker.AdapterName)
	if err != nil {
		return core.SuperRolloverSnapshot{}, fmt.Errorf("assemble world view for rollover: %w", err)
	}

	events, _ := m.ReplayEvents(ctx, sessionID, 0)
	dialogueHorizon := buildCleanDialogueHorizon(events, time.Now().UTC(), superRolloverDialogueWindow, superRolloverDialogueMaxRunes)

	nextGen := 1
	if latest, lErr := m.store.GetLatestSuperRollover(ctx, sessionID); lErr == nil {
		nextGen = latest.Generation + 1
	} else if !errors.Is(lErr, store.ErrNotFound) {
		return core.SuperRolloverSnapshot{}, lErr
	}

	snap := core.SuperRolloverSnapshot{
		SessionID:           sessionID,
		Zone:                zone,
		Generation:          nextGen,
		Trigger:             trigger,
		ContextPercent:      ctxPct,
		PrevNativeSessionID: sess.ActiveWorker.NativeSessionID,
		ActiveCaseIDs:       activeCaseIDs,
		WorldSnapshot:       worldSnapshot,
		DialogueHorizon:     dialogueHorizon,
		Status:              "active",
		CreatedAt:           time.Now().UTC(),
	}

	// Atomic SQLite transaction: persists snapshot AND clears sessions.native_session_id together.
	// If this transaction fails, slot.handle and NativeSessionID remain completely untouched!
	committed, err := m.store.CommitSuperRolloverTx(ctx, snap)
	if err != nil {
		return core.SuperRolloverSnapshot{}, err
	}

	handoffCtx := m.buildRolloverHandoffContext(ctx, sess, committed)

	// Only AFTER DB commit succeeds: detach oldHandle and install next-generation handoff under slot.mu,
	// then close oldHandle strictly OUTSIDE slot.mu to guarantee zero deadlock.
	slot.mu.Lock()
	oldHandle := slot.handle
	slot.handle = nil
	slot.handoff = handoffCtx
	slot.lastDeliveredOutcomeAt = committed.CreatedAt
	slot.mu.Unlock()

	if oldHandle != nil {
		_ = oldHandle.Close()
	}
	m.RevokeSessionWorkerGrants(sessionID)

	notice := fmt.Sprintf("🔄 中枢主脑已完成无损上下文轮换（第 %d 代，触发：%s，原上下文 %.0f%%，活跃事项 %d 项），下轮将以纯净上下文无缝续聊。",
		committed.Generation, committed.Trigger, committed.ContextPercent, len(committed.ActiveCaseIDs))
	payload, _ := json.Marshal(map[string]any{
		"message":     notice,
		"rollover_id": committed.ID,
		"generation":  committed.Generation,
	})
	_, _ = m.appendAndPublish(slot, core.CanonicalEvent{
		SessionID:     sessionID,
		Type:          core.EventSystemNotice,
		SourceSurface: "super_rollover",
		Timestamp:     committed.CreatedAt,
		Payload:       payload,
	})
	m.publishWorldUpdated(zone, "", "rollover")

	return committed, nil
}

// maybeAutoRolloverSuper checks whether a SuperBrain session has reached the utilization or token
// soft-cap threshold and safely schedules an idle lossless rollover.
func (m *Manager) maybeAutoRolloverSuper(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if m.store == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	sess, err := m.store.GetSession(ctx, sessionID)
	if err != nil || !sess.IsSuper {
		return
	}

	ctxPct, ctxTokens := m.estimateSuperContextUsage(ctx, sessionID)
	if ctxPct < SuperRolloverThresholdPct && ctxTokens < configuredSuperRolloverSoftCapTokens() {
		return
	}

	// Enforce 10-minute cooldown since the last rollover or legacy handover.
	if latest, err := m.store.GetLatestSuperRollover(ctx, sessionID); err == nil {
		if time.Since(latest.CreatedAt) < superRolloverCooldown {
			return
		}
	}
	if recs, err := m.store.ListHandoverRecords(ctx, sessionID, 1); err == nil && len(recs) > 0 {
		if time.Since(recs[0].CreatedAt) < superRolloverCooldown {
			return
		}
	}

	// Do not auto-rollover while a recently created (<30m) pending decision card awaits user pick.
	if pending, err := m.store.ListDecisionCards(ctx, sessionID, true, 10); err == nil {
		for _, c := range pending {
			if time.Since(c.CreatedAt) < superRolloverDecisionGrace {
				return
			}
		}
	}

	_, _ = m.PerformSuperRollover(ctx, sessionID, "auto")
}

// ListSuperRollovers returns recent generation rollover snapshots for the given SuperBrain session.
func (m *Manager) ListSuperRollovers(ctx context.Context, sessionID string, limit int) ([]core.SuperRolloverSnapshot, error) {
	if m.store == nil {
		return nil, fmt.Errorf("store not initialized")
	}
	if strings.TrimSpace(sessionID) == "" {
		superSess, err := m.GetOrCreateSuperSession(ctx)
		if err != nil {
			return nil, err
		}
		sessionID = superSess.ID
	}
	items, err := m.store.ListSuperRollovers(ctx, sessionID, limit)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []core.SuperRolloverSnapshot{}
	}
	return items, nil
}

func (m *Manager) estimateSuperContextUsage(ctx context.Context, sessionID string) (float64, int64) {
	if m.store == nil {
		return 0, 0
	}
	var cutoff time.Time
	if latest, err := m.store.GetLatestSuperRollover(ctx, sessionID); err == nil {
		cutoff = latest.CreatedAt
	}
	if recs, err := m.store.ListHandoverRecords(ctx, sessionID, 1); err == nil && len(recs) > 0 {
		if recs[0].CreatedAt.After(cutoff) {
			cutoff = recs[0].CreatedAt
		}
	}

	recs, err := m.store.ListUsageRecordsForSession(ctx, sessionID, "")
	if err != nil || len(recs) == 0 {
		return 0, 0
	}
	for i := len(recs) - 1; i >= 0; i-- {
		r := recs[i]
		if !cutoff.IsZero() && !r.RecordedAt.After(cutoff) {
			break
		}
		used := r.ContextTokens
		if used <= 0 {
			used = r.UncachedInput + r.CacheRead + r.CacheWrite
		}
		if used <= 0 {
			continue
		}
		var pct float64
		if r.ContextWindow > 0 {
			pct = float64(used) * 100.0 / float64(r.ContextWindow)
			if pct > 100 {
				pct = 100
			}
		}
		return pct, used
	}
	return 0, 0
}

func (m *Manager) buildRolloverHandoffContext(ctx context.Context, sess core.Session, snap core.SuperRolloverSnapshot) string {
	var b strings.Builder
	b.WriteString("[Axon Core 中枢主脑已就绪]\n")
	fmt.Fprintf(&b, "当前进入第 %d 代纯净上下文（zone=%s）。请遵循当前目录 ROUTER.md 规范并无缝延续以下世界模型态势与近期对话。\n\n", snap.Generation, snap.Zone)
	b.WriteString(m.renderRoutingPolicyMarkdown())

	if presets, err := m.ListAgentPresets(); err == nil && len(presets) > 0 {
		b.WriteString("\n可用专家预设（`--preset <id>`）：\n")
		for _, p := range presets {
			aliases := ""
			if len(p.Aliases) > 0 {
				aliases = " / @" + strings.Join(p.Aliases, ", @")
			}
			fmt.Fprintf(&b, "- `%s`%s：%s %s（引擎 %s，权限 %s）— %s\n",
				p.ID, aliases, p.Avatar, p.Name, p.Worker, p.PermissionMode, p.Description)
		}
	}
	if nodes, err := m.ListNodes(ctx); err == nil && len(nodes) > 0 {
		var online []core.NodeInfo
		for _, n := range nodes {
			if n.Status == "online" {
				online = append(online, n)
			}
		}
		if len(online) > 0 {
			b.WriteString("\n当前计算节点（`--node <id>`）：\n")
			for _, n := range online {
				fmt.Fprintf(&b, "- `%s`（%s · %s/%s · workers=%s）\n", n.ID, n.Name, n.OS, n.Arch, strings.Join(n.Workers, ","))
			}
		}
	}
	// Preserve Progressive Disclosure OneMemory index across hot rollovers (previously dropped when slot.handoff bypassed buildSessionBaseContext).
	if memCtx := m.buildMemoryIndexContext(ctx, sess); memCtx != "" {
		b.WriteString("\n")
		b.WriteString(memCtx)
		b.WriteByte('\n')
	}
	if ws := strings.TrimSpace(snap.WorldSnapshot); ws != "" {
		b.WriteString("\n")
		b.WriteString(ws)
		b.WriteByte('\n')
	}
	if dh := strings.TrimSpace(snap.DialogueHorizon); dh != "" {
		b.WriteString("\n【最近 24h 干净对话延续】\n")
		b.WriteString(dh)
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

// buildCleanDialogueHorizon extracts recent clean user/assistant turns within lookback,
// stripping injected system blocks to prevent nested snowballing across rollover generations,
// and keeps the most recent turns within maxRunes.
func buildCleanDialogueHorizon(events []core.CanonicalEvent, now time.Time, lookback time.Duration, maxRunes int) string {
	if len(events) == 0 {
		return ""
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if lookback <= 0 {
		lookback = superRolloverDialogueWindow
	}
	if maxRunes <= 0 {
		maxRunes = superRolloverDialogueMaxRunes
	}
	cutoff := now.Add(-lookback)

	type dialogueEntry struct {
		role string
		text string
	}
	var entries []dialogueEntry
	var curAssistant strings.Builder
	flushAssistant := func() {
		txt := stripInjectedSystemBlocks(curAssistant.String())
		if txt != "" {
			entries = append(entries, dialogueEntry{role: "Assistant", text: txt})
		}
		curAssistant.Reset()
	}

	for _, ev := range events {
		if !ev.Timestamp.IsZero() && ev.Timestamp.Before(cutoff) {
			continue
		}
		switch ev.Type {
		case core.EventUserMessage:
			flushAssistant()
			// Skip internal machine fan-in callback instructions from pretending to be user turns.
			if ev.SourceSurface == "super_callback" {
				continue
			}
			var p map[string]any
			if json.Unmarshal(ev.Payload, &p) == nil {
				raw := stringField(p, "text")
				if strings.HasPrefix(strings.TrimSpace(raw), "[系统汇聚回调") || strings.HasPrefix(strings.TrimSpace(raw), "[系统回调]") {
					continue
				}
				cleaned := stripDelegationAndGuardrailNoise(raw)
				if cleaned != "" {
					entries = append(entries, dialogueEntry{role: "User", text: cleaned})
				}
			}
		case core.EventDecisionCard:
			flushAssistant()
			var card core.DecisionCard
			if json.Unmarshal(ev.Payload, &card) == nil && strings.TrimSpace(card.Summary) != "" {
				label := strings.TrimSpace(card.Title)
				if label != "" {
					label = "【决策卡：" + label + "】"
				}
				entries = append(entries, dialogueEntry{role: "Decision", text: strings.TrimSpace(label + " " + truncateRunes(card.Summary, 600))})
			}
		case core.EventDecisionUpdated:
			var card core.DecisionCard
			if json.Unmarshal(ev.Payload, &card) == nil && card.State != core.DecisionStatePending {
				pick := strings.TrimSpace(card.PickedOption)
				note := strings.TrimSpace(card.PickedNote)
				if pick != "" || note != "" {
					entries = append(entries, dialogueEntry{role: "UserDecision", text: fmt.Sprintf("「%s」选择=%s %s", card.Title, pick, note)})
				}
			}
		case core.EventWorkerDelta:
			var p map[string]any
			if json.Unmarshal(ev.Payload, &p) == nil {
				if d := stringField(p, "delta"); d != "" {
					curAssistant.WriteString(d)
				}
			}
		case core.EventWorkerSwitched:
			flushAssistant()
		}
	}
	flushAssistant()

	if len(entries) == 0 {
		return ""
	}

	// Keep the most recent turns within the rune budget (preserving chronological order).
	kept := make([]string, 0, len(entries))
	usedRunes := 0
	for i := len(entries) - 1; i >= 0; i-- {
		line := fmt.Sprintf("[%s] %s", entries[i].role, entries[i].text)
		lineRunes := len([]rune(line))
		if usedRunes+lineRunes+1 > maxRunes {
			if len(kept) == 0 {
				kept = append(kept, truncateRunes(line, maxRunes))
			}
			break
		}
		kept = append(kept, line)
		usedRunes += lineRunes + 1
	}
	// Reverse back into chronological order.
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

var injectedSystemBlockPrefixes = []string{
	"[Axon Core 中枢主脑",
	"[关联全局背景",
	"【当前世界模型活态势板",
	"【最近一次上下文交接摘要",
	"【最近 24h 干净对话延续",
}

// stripInjectedSystemBlocks removes injected system preambles/world snapshots from dialogue text
// while preserving genuine user or assistant content that follows after a blank line.
func stripInjectedSystemBlocks(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	paragraphs := strings.Split(s, "\n\n")
	kept := make([]string, 0, len(paragraphs))
	skippingBlock := false
	for _, para := range paragraphs {
		trimmed := strings.TrimSpace(para)
		if trimmed == "" {
			continue
		}
		isSystemHeader := false
		for _, prefix := range injectedSystemBlockPrefixes {
			if strings.HasPrefix(trimmed, prefix) {
				isSystemHeader = true
				break
			}
		}
		if isSystemHeader {
			skippingBlock = true
			continue
		}
		if skippingBlock {
			// Skip markdown sections that belong to an injected router/world preamble.
			if strings.HasPrefix(trimmed, "## 智能引擎路由策略") ||
				strings.HasPrefix(trimmed, "### A. ") ||
				strings.HasPrefix(trimmed, "### B. ") ||
				strings.HasPrefix(trimmed, "### C. ") ||
				strings.HasPrefix(trimmed, "可用专家预设") ||
				strings.HasPrefix(trimmed, "当前计算节点") ||
				strings.HasPrefix(trimmed, "| 场景 |") {
				continue
			}
			skippingBlock = false
		}
		kept = append(kept, trimmed)
	}
	return strings.TrimSpace(strings.Join(kept, "\n\n"))
}
