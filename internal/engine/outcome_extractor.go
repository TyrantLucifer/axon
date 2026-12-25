package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

var (
	outcomeTaskIDRe    = regexp.MustCompile(`\b100\d{4,6}\b`)
	outcomeMRRe        = regexp.MustCompile(`(?i)\b(?:MR|PR)\s*[!#](\d+)\b|(?:^|[\s(（])!(\d{2,5})\b`)
	outcomeGroupIDRe   = regexp.MustCompile(`(?i)\bGroup\s+(\d{2,6})\b`)
	outcomeAxonIDRe    = regexp.MustCompile(`\b(?:case|sess|dec|dlg|apv|rov)_[a-zA-Z0-9_]+\b`)
	outcomeVersionRe   = regexp.MustCompile(`\bv\d+\.\d+\.\d+\b`)
	outcomeFilePathRe  = regexp.MustCompile(`(?:internal|cmd|web|docs|scripts|src|skills)/[a-zA-Z0-9_./-]+\.[a-zA-Z0-9]+`)
	outcomePrefixLine  = regexp.MustCompile(`^(?:\[来自主会话[^\]]*\]|\[关联全局背景[^\]]*\]|\[系统汇聚回调[^\]]*\]|\[系统回调\]|\[Axon Core 中枢主脑[^\]]*\]|\[执行交付要求\]|【绝对红线[^】]*】|【来源：[^】]*】)`)
	outcomeRedlineBody = regexp.MustCompile(`(?s)^【绝对红线[^】]*】\s*`)
)

// stripDelegationAndGuardrailNoise cleans boilerplate delegation wrappers, redline headers,
// system preamble blocks, and callback instructions so downstream summaries & outcomes capture
// the real user intent instead of guardrail boilerplate.
func stripDelegationAndGuardrailNoise(raw string) string {
	s := stripInjectedSystemBlocks(raw)
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// Drop trailing [执行交付要求] boilerplate injected by PickDecisionCard.
	if idx := strings.Index(s, "[执行交付要求]"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	// Strip delegation wrapper headers line by line at the front.
	lines := strings.Split(s, "\n")
	start := 0
	for start < len(lines) {
		ln := strings.TrimSpace(lines[start])
		if ln == "" {
			start++
			continue
		}
		if strings.HasPrefix(ln, "[来自主会话") ||
			strings.HasPrefix(ln, "请独立、高效地完成以下子任务") ||
			strings.HasPrefix(ln, "【绝对红线") ||
			strings.HasPrefix(ln, "[系统汇聚回调") ||
			strings.HasPrefix(ln, "[系统回调]") {
			start++
			continue
		}
		break
	}
	cleaned := strings.TrimSpace(strings.Join(lines[start:], "\n"))
	cleaned = strings.TrimSpace(outcomeRedlineBody.ReplaceAllString(cleaned, ""))
	// Drop appended parent conversation history after "---" in delegation prompts when present.
	if idx := strings.Index(cleaned, "\n---\n"); idx > 40 {
		tail := cleaned[idx:]
		if strings.Contains(tail, "主会话近期上下文") || strings.Contains(tail, "最近对话") || strings.Contains(tail, "events.jsonl") {
			cleaned = strings.TrimSpace(cleaned[:idx])
		}
	}
	return cleaned
}

func isLowSignalChitchat(intent, deliverable string, entities []string) bool {
	if len(entities) > 0 {
		return false
	}
	i := strings.ToLower(strings.TrimSpace(intent))
	d := strings.TrimSpace(deliverable)
	if i == "" && d == "" {
		return true
	}
	// Short acknowledgements / test pings with no concrete entities.
	trivialInputs := map[string]bool{
		"hi": true, "hello": true, "ping": true, "test": true, "ok": true, "thanks": true,
		"你好": true, "在吗": true, "谢谢": true, "收到": true, "好的": true, "好": true,
		"你是谁": true, "你是什么模型": true, "测试": true,
	}
	if trivialInputs[i] && len([]rune(d)) < 120 {
		return true
	}
	return false
}

// extractDeterministicEntities extracts high-signal structured tokens (task IDs, MR numbers,
// group IDs, Axon IDs, versions, and repo file paths) without calling an LLM.
func extractDeterministicEntities(texts ...string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, 12)
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || len([]rune(v)) < 2 {
			return
		}
		k := strings.ToLower(v)
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, v)
	}
	joined := strings.Join(texts, "\n")
	for _, m := range outcomeTaskIDRe.FindAllString(joined, 16) {
		add(m)
	}
	for _, sub := range outcomeMRRe.FindAllStringSubmatch(joined, 12) {
		if sub[1] != "" {
			add("MR!" + sub[1])
		} else if sub[2] != "" {
			add("MR!" + sub[2])
		}
	}
	for _, sub := range outcomeGroupIDRe.FindAllStringSubmatch(joined, 8) {
		if len(sub) > 1 && sub[1] != "" {
			add("Group " + sub[1])
		}
	}
	for _, m := range outcomeAxonIDRe.FindAllString(joined, 10) {
		add(m)
	}
	for _, m := range outcomeVersionRe.FindAllString(joined, 6) {
		add(m)
	}
	for _, m := range outcomeFilePathRe.FindAllString(joined, 12) {
		add(m)
	}
	if len(out) > 24 {
		out = out[:24]
	}
	return out
}

// ExtractTurnOutcome deterministically extracts a single canonical TurnOutcome from the sealed
// event span [startSeq, terminalSeq], capturing DecisionCard summaries, user picks, delegation
// conclusions, and post-tool assistant answers without truncation blindness.
func ExtractTurnOutcome(
	sess core.Session,
	events []core.CanonicalEvent,
	startSeq, terminalSeq uint64,
	requestID, origin, status string,
) core.TurnOutcome {
	var (
		userIntent    string
		decisionTexts []string
		decisionIDs   []string
		seenDec       = map[string]bool{}
		delegationIDs []string
		seenDlg       = map[string]bool{}
		toolFiles     []string
		seenFile      = map[string]bool{}
		lastEventAt   time.Time
		spanEvents    []core.CanonicalEvent
	)

	for _, ev := range events {
		if startSeq > 0 && ev.Seq < startSeq {
			continue
		}
		if terminalSeq > 0 && ev.Seq > terminalSeq {
			break
		}
		spanEvents = append(spanEvents, ev)
		if !ev.Timestamp.IsZero() && ev.Timestamp.After(lastEventAt) {
			lastEventAt = ev.Timestamp
		}
		var p map[string]any
		_ = json.Unmarshal(ev.Payload, &p)

		switch ev.Type {
		case core.EventUserMessage:
			if userIntent == "" {
				raw := stringField(p, "text")
				userIntent = stripDelegationAndGuardrailNoise(raw)
				if origin == "" {
					switch ev.SourceSurface {
					case "super_callback":
						origin = "super_callback"
					case "delegation":
						origin = "delegation"
					case "feishu-auto-alert":
						origin = "auto_alert"
					default:
						origin = "user"
					}
				}
			}
			if requestID == "" {
				requestID = stringField(p, "request_id")
			}

		case core.EventDecisionCard:
			var card core.DecisionCard
			if json.Unmarshal(ev.Payload, &card) == nil {
				if card.ID != "" && !seenDec[card.ID] {
					seenDec[card.ID] = true
					decisionIDs = append(decisionIDs, card.ID)
				}
				var parts []string
				if t := strings.TrimSpace(card.Title); t != "" {
					parts = append(parts, "【决策卡："+t+"】")
				}
				if s := strings.TrimSpace(card.Summary); s != "" {
					parts = append(parts, s)
				}
				if len(parts) > 0 {
					decisionTexts = append(decisionTexts, strings.Join(parts, " "))
				}
			}

		case core.EventDecisionUpdated:
			var card core.DecisionCard
			if json.Unmarshal(ev.Payload, &card) == nil && card.State != core.DecisionStatePending {
				if card.ID != "" && !seenDec[card.ID] {
					seenDec[card.ID] = true
					decisionIDs = append(decisionIDs, card.ID)
				}
				pick := strings.TrimSpace(card.PickedOption)
				note := strings.TrimSpace(card.PickedNote)
				if pick != "" || note != "" {
					decisionTexts = append(decisionTexts, fmt.Sprintf("【决策确认：%s】选择=%s %s", card.Title, pick, note))
				}
			}

		case core.EventWorkerToolCall:
			if fp := strings.TrimSpace(stringField(p, "path")); fp != "" && !seenFile[fp] && len(toolFiles) < 8 {
				seenFile[fp] = true
				toolFiles = append(toolFiles, fp)
			}
			if cid := strings.TrimSpace(stringField(p, "child_session_id")); cid != "" && !seenDlg[cid] {
				seenDlg[cid] = true
				delegationIDs = append(delegationIDs, cid)
			}
		}
	}

	// Extract final post-tool assistant reply WITHOUT discarding crisp short conclusions like "已恢复".
	assistantConclusion := extractPostToolConclusionAllowShort(spanEvents, 1800)

	// Deliverable priority: DecisionCard/Updated content > substantive post-tool assistant answer.
	var deliverableParts []string
	if len(decisionTexts) > 0 {
		deliverableParts = append(deliverableParts, strings.Join(decisionTexts, "\n"))
	}
	if assistantConclusion != "" && !isCardPointerOnly(assistantConclusion) {
		deliverableParts = append(deliverableParts, assistantConclusion)
	}
	deliverable := truncateRunes(strings.TrimSpace(strings.Join(deliverableParts, "\n")), 2200)
	if deliverable == "" && assistantConclusion != "" {
		deliverable = truncateRunes(assistantConclusion, 2200)
	}

	entities := extractDeterministicEntities(sess.Title, userIntent, deliverable, strings.Join(toolFiles, " "))
	if sess.ProjectID != "" {
		entities = appendUniqueStr(entities, sess.ProjectID)
	}
	if lastEventAt.IsZero() {
		lastEventAt = time.Now().UTC()
	}
	if origin == "" {
		origin = "user"
	}
	if status == "" {
		status = "completed"
	}

	empty := isLowSignalChitchat(userIntent, deliverable, entities) && len(decisionIDs) == 0 && len(delegationIDs) == 0

	return core.TurnOutcome{
		ID:            fmt.Sprintf("out_%s_%d", sess.ID, terminalSeq),
		SessionID:     sess.ID,
		Zone:          core.NormalizeWorldZone(sess.Zone),
		Audience:      core.WorldAudiencePrivate,
		RequestID:     strings.TrimSpace(requestID),
		StartSeq:      startSeq,
		TerminalSeq:   terminalSeq,
		Origin:        origin,
		Status:        status,
		Empty:         empty,
		UserIntent:    truncateRunes(compactSpaces(userIntent), 600),
		Deliverable:   deliverable,
		Entities:      entities,
		DecisionIDs:   decisionIDs,
		DelegationIDs: delegationIDs,
		CreatedAt:     lastEventAt,
	}
}

func isCardPointerOnly(text string) bool {
	t := strings.TrimSpace(text)
	if len([]rune(t)) > 48 {
		return false
	}
	for _, kw := range []string{"详见决策卡", "已发出决策卡", "已发出结论卡", "请在卡片", "请确认卡片", "详见卡片"} {
		if strings.Contains(t, kw) {
			return true
		}
	}
	return false
}

func extractPostToolConclusionAllowShort(events []core.CanonicalEvent, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 1800
	}
	var (
		cur      strings.Builder
		segments []string
	)
	flush := func() {
		if txt := strings.TrimSpace(cur.String()); txt != "" {
			segments = append(segments, txt)
		}
		cur.Reset()
	}
	for _, ev := range events {
		switch ev.Type {
		case core.EventWorkerDelta:
			var p map[string]any
			if json.Unmarshal(ev.Payload, &p) == nil {
				if d := stringField(p, "delta"); d != "" {
					cur.WriteString(d)
				}
			}
		case core.EventWorkerToolCall, core.EventUserMessage:
			flush()
		}
	}
	flush()
	if len(segments) == 0 {
		return ""
	}
	// Prefer the final non-empty post-tool segment even when short (e.g. "已恢复，无需重跑").
	last := cleanLeadingNarration(segments[len(segments)-1])
	if last != "" {
		return truncateRunes(last, maxRunes)
	}
	for i := len(segments) - 2; i >= 0; i-- {
		seg := cleanLeadingNarration(segments[i])
		if seg != "" {
			return truncateRunes(seg, maxRunes)
		}
	}
	return ""
}

func appendUniqueStr(slice []string, item string) []string {
	item = strings.TrimSpace(item)
	if item == "" {
		return slice
	}
	for _, s := range slice {
		if strings.EqualFold(s, item) {
			return slice
		}
	}
	return append(slice, item)
}

// RecordTurnOutcome seals and persists the deterministic TurnOutcome for [startSeq, terminalSeq].
func (m *Manager) RecordTurnOutcome(ctx context.Context, sessionID string, startSeq, terminalSeq uint64, requestID, origin, status string) (core.TurnOutcome, error) {
	if m.store == nil || strings.TrimSpace(sessionID) == "" || terminalSeq == 0 {
		return core.TurnOutcome{}, nil
	}
	sess, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return core.TurnOutcome{}, err
	}
	slot, err := m.getOrCreateSlot(sessionID)
	if err != nil {
		return core.TurnOutcome{}, err
	}
	events, err := slot.log.Replay(0)
	if err != nil {
		return core.TurnOutcome{}, err
	}
	out := ExtractTurnOutcome(sess, events, startSeq, terminalSeq, requestID, origin, status)
	audience, chatID, _ := m.resolveSessionAudience(ctx, sess, "")
	out.Audience = audience
	out.SourceChatID = chatID
	if existingCase, cErr := m.store.GetCaseBySession(ctx, sessionID); cErr == nil && existingCase.ID != "" {
		out.TaskID = existingCase.ID
	}
	return m.store.UpsertTurnOutcome(ctx, out)
}

// BackfillTurnOutcomes scans recent native sessions and deterministically populates turn_outcomes
// from their JSONL event logs so recall, rollover, and summaries work immediately on historical sessions.
func (m *Manager) BackfillTurnOutcomes(ctx context.Context, days int, maxSessions int) (processed int, outcomes int, err error) {
	if m.store == nil {
		return 0, 0, fmt.Errorf("store not initialized")
	}
	if days <= 0 {
		days = 14
	}
	if maxSessions <= 0 {
		maxSessions = 200
	}
	cutoff := time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour)
	sessions, err := m.store.ListSessions(ctx, maxSessions*2)
	if err != nil {
		return 0, 0, err
	}
	for _, sess := range sessions {
		if processed >= maxSessions {
			break
		}
		if strings.TrimSpace(sess.ExternalKey) != "" {
			continue
		}
		if !sess.UpdatedAt.IsZero() && sess.UpdatedAt.Before(cutoff) {
			continue
		}
		slot, sErr := m.getOrCreateSlot(sess.ID)
		if sErr != nil {
			continue
		}
		events, rErr := slot.log.Replay(0)
		if rErr != nil || len(events) == 0 {
			continue
		}
		processed++
		audience, chatID, _ := m.resolveSessionAudience(ctx, sess, "")
		var curStart uint64
		var curReqID string
		var curOrigin string
		for _, ev := range events {
			switch ev.Type {
			case core.EventUserMessage:
				curStart = ev.Seq
				curReqID = ""
				curOrigin = ev.SourceSurface
				var p map[string]any
				if json.Unmarshal(ev.Payload, &p) == nil {
					curReqID = stringField(p, "request_id")
				}
			case core.EventSystemNotice:
				tOut, _ := parseNoticeTurnOutcome(ev.Payload)
				if tOut != TurnOutcomeNone && curStart > 0 {
					o := ExtractTurnOutcome(sess, events, curStart, ev.Seq, curReqID, curOrigin, string(tOut))
					o.Audience = audience
					o.SourceChatID = chatID
					if _, uErr := m.store.UpsertTurnOutcome(ctx, o); uErr == nil {
						outcomes++
					}
					curStart = 0
				}
			}
		}
	}
	return processed, outcomes, nil
}

// ReprocessSuperAgentV3Data backfills deterministic TurnOutcomes, cleans legacy zombie waiting_user
// and mislabeled self-command P1 incident cases, and rebuilds the SQLite knowledge chunk index.
func (m *Manager) ReprocessSuperAgentV3Data(ctx context.Context, days int, staleDays int) (map[string]any, error) {
	if m.store == nil {
		return nil, fmt.Errorf("store not initialized")
	}
	sessCnt, outCnt, err := m.BackfillTurnOutcomes(ctx, days, 300)
	if err != nil {
		return nil, fmt.Errorf("backfill turn outcomes: %w", err)
	}
	unblocked, demoted, archived, err := m.store.CleanupLegacyZombieCases(ctx, staleDays)
	if err != nil {
		return nil, fmt.Errorf("cleanup legacy zombie cases: %w", err)
	}
	memChunks, projChunks, err := m.SyncKnowledgeIndex(ctx)
	if err != nil {
		return nil, fmt.Errorf("sync knowledge index: %w", err)
	}
	return map[string]any{
		"sessions_backfilled":      sessCnt,
		"outcomes_created":         outCnt,
		"zombie_waiting_unblocked": unblocked,
		"selfcmd_p1_demoted":       demoted,
		"stale_cases_archived":     archived,
		"memory_chunks_indexed":    memChunks,
		"project_chunks_indexed":   projChunks,
	}, nil
}
