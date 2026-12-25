package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

var (
	missionTagRe         = regexp.MustCompile(`\[(?:事务血缘|mission)\s*[:：]\s*(mis_[a-zA-Z0-9_]+)\]`)
	decisionReplyTitleRe = regexp.MustCompile(`针对决策「([^」]+)」`)
)

// extractFinalAssistantConclusion isolates the final post-tool assistant reply segment from a session's event stream.
// This eliminates pre-tool narration noise ("我会先加载相关技能...") so delegations always report the true final conclusion.
func extractFinalAssistantConclusion(events []core.CanonicalEvent, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 1600
	}
	var cur strings.Builder
	var segments []string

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
				if d, _ := p["delta"].(string); d != "" {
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
	// Prefer the last substantial segment (after all tools have finished).
	for i := len(segments) - 1; i >= 0; i-- {
		seg := cleanLeadingNarration(segments[i])
		if len([]rune(seg)) >= 12 {
			return truncateRunes(seg, maxRunes)
		}
	}
	return truncateRunes(cleanLeadingNarration(segments[len(segments)-1]), maxRunes)
}

func isNarrationOpening(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" {
		return false
	}
	prefixes := []string{
		"我会先", "我先", "我会用", "我来先", "先加载", "让我先", "我将先",
		"I'll first", "I will first", "Let me first", "Let me check",
	}
	for _, p := range prefixes {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

func cleanLeadingNarration(text string) string {
	t := strings.TrimSpace(text)
	if t == "" {
		return ""
	}
	lines := strings.Split(t, "\n")
	if len(lines) >= 2 && isNarrationOpening(lines[0]) {
		rest := strings.TrimSpace(strings.Join(lines[1:], "\n"))
		if rest != "" {
			return rest
		}
	}
	return t
}

func classifyMissionSource(surface, text string) (string, string) {
	s := strings.ToLower(strings.TrimSpace(surface))
	t := strings.TrimSpace(text)
	switch {
	case strings.Contains(t, "[飞书群告警") || strings.Contains(t, "自动监控") || strings.Contains(s, "alert"):
		return "feishu_alert", "飞书告警触发"
	case strings.Contains(t, "/axon") || strings.Contains(t, "[飞书群指令") || strings.Contains(s, "feishu_cmd"):
		return "feishu_cmd", "飞书 /axon 指令"
	case strings.HasPrefix(s, "feishu"):
		return "feishu", "飞书对话"
	case s == "schedule" || s == "cron":
		return "schedule", "定时任务"
	case s == "web":
		return "web", "Web 指令"
	default:
		if s == "" {
			return "super", "中枢指令"
		}
		return s, "中枢指令"
	}
}

func cleanTriggerPreview(raw string) string {
	t := strings.TrimSpace(raw)
	t = missionTagRe.ReplaceAllString(t, "")
	t = strings.TrimSpace(t)
	lines := strings.Split(t, "\n")
	var kept []string
	for _, ln := range lines {
		s := strings.TrimSpace(ln)
		if s == "" {
			continue
		}
		if strings.HasPrefix(s, "[Axon Core 中枢主脑") || strings.HasPrefix(s, "请遵循当前目录 ROUTER.md") {
			continue
		}
		kept = append(kept, s)
		if len(kept) >= 4 {
			break
		}
	}
	if len(kept) == 0 {
		return truncateRunes(t, 180)
	}
	return truncateRunes(strings.Join(kept, "\n"), 220)
}

func deriveMissionTitle(triggerText string, dlgs []core.SuperMissionDelegation, decs []core.DecisionCard) string {
	// 1. Prefer the latest decision card's crisp title if available.
	for i := len(decs) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(decs[i].Title); t != "" {
			if len(decs) > 1 {
				// If a batch mission produced multiple distinct decision cards, summarize cleanly.
				return truncateRunes(t, 42)
			}
			return truncateRunes(t, 42)
		}
	}
	// 2. Otherwise use a clean first line from trigger text.
	clean := cleanTriggerPreview(triggerText)
	if clean != "" {
		firstLine := strings.TrimSpace(strings.Split(clean, "\n")[0])
		firstLine = strings.TrimLeft(firstLine, "#-*•> ")
		if firstLine != "" && !strings.HasPrefix(firstLine, "针对决策") {
			return truncateRunes(firstLine, 42)
		}
	}
	// 3. Fallback to first delegation task.
	if len(dlgs) > 0 {
		first := strings.TrimSpace(strings.Split(dlgs[0].Task, "\n")[0])
		if first != "" {
			return truncateRunes(first, 42)
		}
	}
	return "中枢调度事务"
}

type missionTurnBucket struct {
	missionID            string
	triggerSeq           uint64
	triggerSurface       string
	triggerText          string
	startedAt            time.Time
	endedAt              time.Time
	assistantReply       string
	replyTurnAt          time.Time
	replyEmittedDecision bool
	followUpTexts        []struct {
		at              time.Time
		text            string
		reply           string
		replyAt         time.Time
		emittedDecision bool
	}
	fanInTimes []struct {
		at     time.Time
		detail string
	}
	delegations []core.SuperMissionDelegation
	decisions   []core.DecisionCard
}

// BuildSuperMissionTimeline projects Axon Core's flat event log, delegations, and decision cards
// into a clean, chronological Mission & Lineage Command Center view.
func (m *Manager) BuildSuperMissionTimeline(ctx context.Context, sessionID string) (core.SuperMissionTimeline, error) {
	if m.store == nil {
		return core.SuperMissionTimeline{}, fmt.Errorf("store not initialized")
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		sess, err := m.GetOrCreateSuperSession(ctx)
		if err != nil {
			return core.SuperMissionTimeline{}, err
		}
		sid = sess.ID
	}

	events, err := m.ReplayEvents(ctx, sid, 0)
	if err != nil {
		return core.SuperMissionTimeline{}, err
	}
	rawDlgs, _ := m.store.ListDelegationsByParent(ctx, sid, 120)
	rawDecs, _ := m.store.ListDecisionCards(ctx, sid, false, 120)

	// Sort delegations and decisions chronologically ascending for accurate lineage assignment.
	sort.Slice(rawDlgs, func(i, j int) bool { return rawDlgs[i].CreatedAt.Before(rawDlgs[j].CreatedAt) })
	sort.Slice(rawDecs, func(i, j int) bool { return rawDecs[i].CreatedAt.Before(rawDecs[j].CreatedAt) })

	// 1. Parse raw Super events into raw turn spans (separating true user triggers from internal super_callback fan-ins).
	type rawTurn struct {
		seq             uint64
		surface         string
		text            string
		at              time.Time
		endAt           time.Time
		assistantReply  string
		isCallback      bool
		emittedDecision bool
	}
	var turns []rawTurn
	var curTurn *rawTurn
	var curReplySeg strings.Builder
	var lastReplySeg string

	flushReply := func() {
		if txt := strings.TrimSpace(curReplySeg.String()); txt != "" {
			lastReplySeg = txt
		}
		curReplySeg.Reset()
	}
	finalizeTurn := func(endAt time.Time) {
		if curTurn == nil {
			return
		}
		flushReply()
		curTurn.assistantReply = cleanLeadingNarration(lastReplySeg)
		if !endAt.IsZero() && endAt.After(curTurn.endAt) {
			curTurn.endAt = endAt
		}
		turns = append(turns, *curTurn)
		curTurn = nil
		lastReplySeg = ""
	}

	for _, ev := range events {
		switch ev.Type {
		case core.EventUserMessage:
			finalizeTurn(ev.Timestamp)
			var p map[string]any
			_ = json.Unmarshal(ev.Payload, &p)
			txt, _ := p["text"].(string)
			src := strings.TrimSpace(ev.SourceSurface)
			isCb := src == "super_callback" || strings.HasPrefix(strings.TrimSpace(txt), "[系统汇聚回调") || strings.HasPrefix(strings.TrimSpace(txt), "[后台专家")
			curTurn = &rawTurn{
				seq:        ev.Seq,
				surface:    src,
				text:       strings.TrimSpace(txt),
				at:         ev.Timestamp,
				endAt:      ev.Timestamp,
				isCallback: isCb,
			}
		case core.EventWorkerDelta:
			if curTurn != nil {
				var p map[string]any
				_ = json.Unmarshal(ev.Payload, &p)
				if d, _ := p["delta"].(string); d != "" {
					curReplySeg.WriteString(d)
				}
				if ev.Timestamp.After(curTurn.endAt) {
					curTurn.endAt = ev.Timestamp
				}
			}
		case core.EventWorkerToolCall:
			flushReply()
			if curTurn != nil && ev.Timestamp.After(curTurn.endAt) {
				curTurn.endAt = ev.Timestamp
			}
		case core.EventDecisionCard:
			if curTurn != nil {
				curTurn.emittedDecision = true
				if ev.Timestamp.After(curTurn.endAt) {
					curTurn.endAt = ev.Timestamp
				}
			}
		default:
			if curTurn != nil && ev.Timestamp.After(curTurn.endAt) {
				curTurn.endAt = ev.Timestamp
			}
		}
	}
	finalizeTurn(time.Time{})

	// 2. Group turns into Mission buckets (merging callbacks, explicit [事务血缘: mis_...] follow-ups,
	//    and decision-pick replies into their parent Mission so lineage stays continuous!).
	var buckets []*missionTurnBucket
	byID := make(map[string]*missionTurnBucket)

	// Map decision titles -> bucket index for merging "针对决策「X」..." follow-ups back into the right mission.
	findBucketByDecisionTitle := func(title string) *missionTurnBucket {
		title = strings.TrimSpace(title)
		if title == "" {
			return nil
		}
		for i := len(buckets) - 1; i >= 0; i-- {
			b := buckets[i]
			for _, d := range b.decisions {
				if strings.TrimSpace(d.Title) == title || strings.Contains(d.Title, title) {
					return b
				}
			}
			if strings.Contains(b.triggerText, title) {
				return b
			}
		}
		return nil
	}

	// Attach decisions first? No — attach decisions to buckets after building user-turn buckets,
	// EXCEPT we can pre-index decision titles by timestamp to match decision replies cleanly!
	decByTitle := make(map[string]core.DecisionCard)
	for _, dc := range rawDecs {
		if t := strings.TrimSpace(dc.Title); t != "" {
			decByTitle[t] = dc
		}
	}

	for _, t := range turns {
		if t.isCallback {
			// System fan-in callback belongs to the most recent mission bucket.
			if len(buckets) > 0 {
				b := buckets[len(buckets)-1]
				firstLine := strings.TrimSpace(strings.Split(t.text, "\n")[0])
				b.fanInTimes = append(b.fanInTimes, struct {
					at     time.Time
					detail string
				}{at: t.at, detail: truncateRunes(firstLine, 120)})
				if t.assistantReply != "" {
					b.assistantReply = t.assistantReply
					b.replyTurnAt = t.at
					b.replyEmittedDecision = t.emittedDecision
				}
				if t.endAt.After(b.endedAt) {
					b.endedAt = t.endAt
				}
			}
			continue
		}

		var mergeTarget *missionTurnBucket
		// Rule A: Explicit [事务血缘: mis_...] tag from "针对此事追问".
		if mTag := missionTagRe.FindStringSubmatch(t.text); len(mTag) == 2 {
			mergeTarget = byID[mTag[1]]
		}
		// Rule B: Reply triggered by clicking a Decision Card ("针对决策「...」").
		if mergeTarget == nil {
			if dm := decisionReplyTitleRe.FindStringSubmatch(t.text); len(dm) == 2 {
				dTitle := strings.TrimSpace(dm[1])
				if dc, ok := decByTitle[dTitle]; ok {
					// Find the bucket whose window contains dc.CreatedAt.
					for i := len(buckets) - 1; i >= 0; i-- {
						if !buckets[i].startedAt.After(dc.CreatedAt.Add(5 * time.Second)) {
							mergeTarget = buckets[i]
							break
						}
					}
				}
				if mergeTarget == nil {
					mergeTarget = findBucketByDecisionTitle(dTitle)
				}
			}
		}
		// Rule C: Short continuation like "继续" / "重试" within 20 minutes of previous mission.
		if mergeTarget == nil && len(buckets) > 0 {
			lower := strings.TrimSpace(strings.ToLower(t.text))
			if lower == "继续" || lower == "重试" || lower == "继续执行" || lower == "continue" {
				prev := buckets[len(buckets)-1]
				if t.at.Sub(prev.endedAt) <= 30*time.Minute {
					mergeTarget = prev
				}
			}
		}

		if mergeTarget != nil {
			mergeTarget.followUpTexts = append(mergeTarget.followUpTexts, struct {
				at              time.Time
				text            string
				reply           string
				replyAt         time.Time
				emittedDecision bool
			}{
				at:              t.at,
				text:            cleanTriggerPreview(t.text),
				reply:           t.assistantReply,
				replyAt:         t.endAt,
				emittedDecision: t.emittedDecision,
			})
			if t.assistantReply != "" {
				mergeTarget.assistantReply = t.assistantReply
				mergeTarget.replyTurnAt = t.at
				mergeTarget.replyEmittedDecision = t.emittedDecision
			}
			if t.endAt.After(mergeTarget.endedAt) {
				mergeTarget.endedAt = t.endAt
			}
			continue
		}

		mid := fmt.Sprintf("mis_%d", t.seq)
		if t.seq == 0 {
			mid = fmt.Sprintf("mis_%d", t.at.Unix())
		}
		nb := &missionTurnBucket{
			missionID:            mid,
			triggerSeq:           t.seq,
			triggerSurface:       t.surface,
			triggerText:          t.text,
			startedAt:            t.at,
			endedAt:              t.endAt,
			assistantReply:       t.assistantReply,
			replyTurnAt:          t.at,
			replyEmittedDecision: t.emittedDecision,
		}
		buckets = append(buckets, nb)
		byID[mid] = nb
	}

	// Helper to locate the best bucket for a timestamped delegation or decision card.
	bucketForTime := func(ts time.Time) *missionTurnBucket {
		if len(buckets) == 0 {
			return nil
		}
		for i := len(buckets) - 1; i >= 0; i-- {
			if !buckets[i].startedAt.After(ts.Add(5 * time.Second)) {
				return buckets[i]
			}
		}
		return buckets[0]
	}

	// 3. Assign every delegation to its parent Mission bucket (and repair legacy narration-only summaries on the fly!).
	for _, d := range rawDlgs {
		conclusion := strings.TrimSpace(d.ResultSummary)
		if d.Status == "completed" && (conclusion == "" || isNarrationOpening(conclusion)) {
			if childEvs, rErr := m.ReplayEvents(ctx, d.ChildSessionID, 0); rErr == nil && len(childEvs) > 0 {
				if extracted := extractFinalAssistantConclusion(childEvs, 900); extracted != "" {
					conclusion = extracted
				}
			}
		}
		var dur int64
		if d.CompletedAt != nil && !d.CreatedAt.IsZero() {
			dur = int64(d.CompletedAt.Sub(d.CreatedAt).Seconds())
			if dur < 0 {
				dur = 0
			}
		} else if d.Status == "running" && !d.CreatedAt.IsZero() {
			dur = int64(time.Since(d.CreatedAt).Seconds())
		}
		view := core.SuperMissionDelegation{
			ID:             d.ID,
			BatchID:        d.BatchID,
			ChildSessionID: d.ChildSessionID,
			PresetID:       d.PresetID,
			PresetName:     d.PresetName,
			PresetAvatar:   d.PresetAvatar,
			Worker:         d.Worker,
			Model:          d.Model,
			RoutingReason:  d.RoutingReason,
			Task:           d.Task,
			Status:         d.Status,
			Conclusion:     truncateRunes(conclusion, 600),
			Error:          d.Error,
			CreatedAt:      d.CreatedAt,
			CompletedAt:    d.CompletedAt,
			DurationSec:    dur,
		}
		target := bucketForTime(d.CreatedAt)
		if target == nil {
			mid := "mis_dlg_" + d.ID
			target = &missionTurnBucket{
				missionID:   mid,
				triggerText: d.Task,
				startedAt:   d.CreatedAt,
				endedAt:     d.CreatedAt,
			}
			buckets = append(buckets, target)
			byID[mid] = target
		}
		target.delegations = append(target.delegations, view)
		if d.CompletedAt != nil && d.CompletedAt.After(target.endedAt) {
			target.endedAt = *d.CompletedAt
		} else if d.CreatedAt.After(target.endedAt) {
			target.endedAt = d.CreatedAt
		}
	}

	// 4. Assign every decision card to its parent Mission bucket.
	for _, dc := range rawDecs {
		target := bucketForTime(dc.CreatedAt)
		if target == nil {
			mid := "mis_dec_" + dc.ID
			target = &missionTurnBucket{
				missionID:   mid,
				triggerText: dc.Title,
				startedAt:   dc.CreatedAt,
				endedAt:     dc.CreatedAt,
			}
			buckets = append(buckets, target)
			byID[mid] = target
		}
		target.decisions = append(target.decisions, dc)
		if dc.ResolvedAt != nil && dc.ResolvedAt.After(target.endedAt) {
			target.endedAt = *dc.ResolvedAt
		} else if dc.CreatedAt.After(target.endedAt) {
			target.endedAt = dc.CreatedAt
		}
	}

	// 5. Materialize polished SuperMission objects (newest updated first).
	missions := make([]core.SuperMission, 0, len(buckets))
	var counts core.SuperMissionCounts

	for _, b := range buckets {
		// Skip empty ghost buckets with no trigger, no delegations, no decisions.
		if strings.TrimSpace(b.triggerText) == "" && len(b.delegations) == 0 && len(b.decisions) == 0 {
			continue
		}
		src, srcLabel := classifyMissionSource(b.triggerSurface, b.triggerText)
		title := deriveMissionTitle(b.triggerText, b.delegations, b.decisions)

		// Compute lifecycle status: running > pending_decision > failed > resolved > completed
		hasRunning := false
		allFailed := len(b.delegations) > 0
		for _, d := range b.delegations {
			if !delegationTerminal(d.Status) {
				hasRunning = true
			}
			if d.Status != "failed" && d.Status != "cancelled" {
				allFailed = false
			}
		}
		hasPendingDec := false
		hasResolvedDec := false
		for _, dc := range b.decisions {
			if dc.State == core.DecisionStatePending {
				hasPendingDec = true
			}
			if dc.State == core.DecisionStatePicked || dc.State == core.DecisionStateCustom || dc.State == core.DecisionStateDismissed {
				hasResolvedDec = true
			}
		}
		status := "completed"
		switch {
		case hasRunning:
			status = "running"
		case hasPendingDec:
			status = "pending_decision"
		case allFailed && len(b.decisions) == 0:
			status = "failed"
		case hasResolvedDec:
			status = "resolved"
		}

		// Pick the sharpest Executive Conclusion:
		// If a subsequent non-decision turn produced a direct reply AFTER the latest resolved decision card
		// (e.g. user clicked a decision option and the Super Brain delivered drafts/conclusions directly),
		// surface that latest reply instead of hiding it behind the older decision summary.
		conclusion := ""
		if len(b.decisions) > 0 {
			latestDec := b.decisions[len(b.decisions)-1]
			if strings.TrimSpace(b.assistantReply) != "" &&
				latestDec.State != core.DecisionStatePending &&
				!b.replyEmittedDecision &&
				b.replyTurnAt.After(latestDec.CreatedAt) {
				conclusion = truncateRunes(strings.TrimSpace(b.assistantReply), 1200)
			} else {
				conclusion = strings.TrimSpace(latestDec.Summary)
			}
		}
		if conclusion == "" && strings.TrimSpace(b.assistantReply) != "" {
			conclusion = truncateRunes(strings.TrimSpace(b.assistantReply), 1200)
		}
		if conclusion == "" {
			for i := len(b.delegations) - 1; i >= 0; i-- {
				if c := strings.TrimSpace(b.delegations[i].Conclusion); c != "" {
					conclusion = truncateRunes(c, 700)
					break
				}
			}
		}

		// Build chronological timeline steps.
		var steps []core.SuperMissionStep
		steps = append(steps, core.SuperMissionStep{
			Time:   b.startedAt,
			Kind:   "trigger",
			Label:  srcLabel,
			Detail: cleanTriggerPreview(b.triggerText),
			Status: "completed",
		})
		for _, d := range b.delegations {
			engineLabel := d.Worker
			if d.Model != "" {
				engineLabel += "/" + d.Model
			}
			steps = append(steps, core.SuperMissionStep{
				Time:   d.CreatedAt,
				Kind:   "dispatch",
				Label:  fmt.Sprintf("派发 %s %s（%s）", d.PresetAvatar, d.PresetName, engineLabel),
				Detail: truncateRunes(d.Task, 120),
				Status: d.Status,
				RefID:  d.ChildSessionID,
			})
			if d.CompletedAt != nil {
				detail := d.Conclusion
				if detail == "" {
					detail = d.Error
				}
				steps = append(steps, core.SuperMissionStep{
					Time:   *d.CompletedAt,
					Kind:   "expert_done",
					Label:  fmt.Sprintf("%s %s 返回结论", d.PresetAvatar, d.PresetName),
					Detail: truncateRunes(detail, 180),
					Status: d.Status,
					RefID:  d.ChildSessionID,
				})
			}
		}
		for _, fi := range b.fanInTimes {
			steps = append(steps, core.SuperMissionStep{
				Time:   fi.at,
				Kind:   "fanin",
				Label:  "并行批次汇聚回调主脑",
				Detail: fi.detail,
				Status: "completed",
			})
		}
		for _, fu := range b.followUpTexts {
			steps = append(steps, core.SuperMissionStep{
				Time:   fu.at,
				Kind:   "followup",
				Label:  "追问 / 决策推进",
				Detail: truncateRunes(fu.text, 160),
				Status: "completed",
			})
			if strings.TrimSpace(fu.reply) != "" && !fu.emittedDecision {
				replyAt := fu.replyAt
				if replyAt.IsZero() {
					replyAt = fu.at
				}
				steps = append(steps, core.SuperMissionStep{
					Time:   replyAt,
					Kind:   "reply",
					Label:  "中枢主脑执行回复",
					Detail: truncateRunes(fu.reply, 240),
					Status: "completed",
				})
			}
		}
		for _, dc := range b.decisions {
			st := "pending"
			lbl := "发出决策卡：" + dc.Title
			if dc.State == core.DecisionStatePicked {
				st = "resolved"
				lbl = fmt.Sprintf("已确认决策「%s」→ %s", dc.Title, dc.PickedOption)
			} else if dc.State == core.DecisionStateCustom {
				st = "resolved"
				lbl = fmt.Sprintf("已补充决策「%s」", dc.Title)
			} else if dc.State == core.DecisionStateDismissed {
				st = "resolved"
				lbl = fmt.Sprintf("已忽略决策「%s」", dc.Title)
			}
			ts := dc.CreatedAt
			if dc.ResolvedAt != nil {
				ts = *dc.ResolvedAt
			}
			steps = append(steps, core.SuperMissionStep{
				Time:   ts,
				Kind:   "decision",
				Label:  lbl,
				Detail: truncateRunes(dc.Summary, 160),
				Status: st,
				RefID:  dc.ID,
			})
		}
		sort.Slice(steps, func(i, j int) bool { return steps[i].Time.Before(steps[j].Time) })

		updatedAt := b.endedAt
		if updatedAt.IsZero() {
			updatedAt = b.startedAt
		}
		durSec := int64(updatedAt.Sub(b.startedAt).Seconds())
		if durSec < 0 {
			durSec = 0
		}

		dlgsOut := b.delegations
		if dlgsOut == nil {
			dlgsOut = []core.SuperMissionDelegation{}
		}
		decsOut := b.decisions
		if decsOut == nil {
			decsOut = []core.DecisionCard{}
		}
		missions = append(missions, core.SuperMission{
			ID:            b.missionID,
			Title:         title,
			Status:        status,
			Source:        src,
			SourceLabel:   srcLabel,
			TriggerText:   cleanTriggerPreview(b.triggerText),
			TriggerSeq:    b.triggerSeq,
			StartedAt:     b.startedAt,
			UpdatedAt:     updatedAt,
			DurationSec:   durSec,
			Conclusion:    conclusion,
			FollowUpCount: len(b.followUpTexts),
			Delegations:   dlgsOut,
			Decisions:     decsOut,
			Steps:         steps,
		})

		counts.All++
		switch status {
		case "running":
			counts.Running++
		case "pending_decision":
			counts.PendingDecision++
		default:
			counts.Resolved++
		}
	}

	// Sort newest updated missions first.
	sort.Slice(missions, func(i, j int) bool {
		if !missions[i].UpdatedAt.Equal(missions[j].UpdatedAt) {
			return missions[i].UpdatedAt.After(missions[j].UpdatedAt)
		}
		return missions[i].StartedAt.After(missions[j].StartedAt)
	})

	return core.SuperMissionTimeline{
		SessionID: sid,
		Missions:  missions,
		Counts:    counts,
	}, nil
}
