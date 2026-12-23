package core

import (
	"encoding/json"
	"strings"
	"time"
)

const (
	defaultEventWindowLimit    = 120
	maxEventWindowLimit        = 2000
	maxTurnPreviewRunes        = 80
	compactToolOutputMaxBytes  = 8192
	compactToolOutputHeadBytes = 4096
	compactToolOutputTailBytes = 2048
)

// TurnIndexItem is a compact metadata summary of a single user turn in a session,
// enabling full-session navigation (desktop turn rail & mobile time capsule) even
// when only a paginated tail window of full events is loaded in the client.
type TurnIndexItem struct {
	Seq       uint64    `json:"seq"`
	Index     int       `json:"index"` // 1-based user turn number
	Preview   string    `json:"preview"`
	Timestamp time.Time `json:"timestamp"`
}

// EventWindowOptions configures read-time compaction, pagination, and turn-index
// projection over a session's canonical event stream without mutating events.jsonl.
type EventWindowOptions struct {
	Compact          bool
	Tail             int    // Return the latest N events when > 0 (and BeforeSeq/AroundSeq == 0)
	BeforeSeq        uint64 // Return up to Limit events strictly older than BeforeSeq
	AroundSeq        uint64 // Return up to Limit events centered around AroundSeq
	Limit            int    // Page size for BeforeSeq / AroundSeq (default 120)
	IncludeTurnIndex bool   // Include lightweight index of all user turns across the session
}

// EventWindowResult is the projected view returned to clients requesting compacted
// or paginated session timelines.
type EventWindowResult struct {
	Events          []CanonicalEvent `json:"events"`
	LatestSeq       uint64           `json:"latest_seq"`
	OldestSeq       uint64           `json:"oldest_seq"`
	HasMoreBefore   bool             `json:"has_more_before"`
	HasMoreAfter    bool             `json:"has_more_after"`
	TotalEvents     int              `json:"total_events"`
	CompactedEvents int              `json:"compacted_events"`
	TurnIndex       []TurnIndexItem  `json:"turn_index,omitempty"`
}

type userMessagePreviewPayload struct {
	Text        string            `json:"text"`
	Attachments []json.RawMessage `json:"attachments"`
}

type workerDeltaPayload struct {
	Delta  string `json:"delta"`
	Edited bool   `json:"edited,omitempty"`
}

type toolResultMetaPayload struct {
	CallID    string `json:"call_id"`
	IsPartial bool   `json:"is_partial"`
}

type decisionIDPayload struct {
	ID string `json:"id"`
}

type subagentLifecycleMetaPayload struct {
	RunID    string `json:"run_id"`
	Revision uint64 `json:"revision"`
}

func isSuperCallbackUserMessage(sourceSurface, text string) bool {
	if sourceSurface == "super_callback" {
		return true
	}
	trimmed := strings.TrimLeft(text, " \t\r\n")
	return strings.HasPrefix(trimmed, "[系统汇聚回调") || strings.HasPrefix(trimmed, "[后台专家")
}

func compactTurnPreview(raw string, hasAttachments bool) string {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		if hasAttachments {
			return "(附件消息)"
		}
		return "(空消息)"
	}
	joined := strings.Join(fields, " ")
	runes := []rune(joined)
	if len(runes) <= maxTurnPreviewRunes {
		return joined
	}
	return string(runes[:maxTurnPreviewRunes]) + "…"
}

// BuildTurnIndex extracts a lightweight ordered list of user turns across the full session.
func BuildTurnIndex(events []CanonicalEvent) []TurnIndexItem {
	if len(events) == 0 {
		return nil
	}
	out := make([]TurnIndexItem, 0, 16)
	for _, ev := range events {
		if ev.Type != EventUserMessage {
			continue
		}
		var p userMessagePreviewPayload
		if len(ev.Payload) > 0 {
			_ = json.Unmarshal(ev.Payload, &p)
		}
		if isSuperCallbackUserMessage(ev.SourceSurface, p.Text) {
			continue
		}
		out = append(out, TurnIndexItem{
			Seq:       ev.Seq,
			Index:     len(out) + 1,
			Preview:   compactTurnPreview(p.Text, len(p.Attachments) > 0),
			Timestamp: ev.Timestamp,
		})
	}
	return out
}

// CompactEvents creates a lossless read-time compacted projection of canonical events:
//  1. Drops intermediate is_partial=true worker.tool_result snapshots that are strictly
//     superseded by a later worker.tool_result with the same non-empty call_id.
//  2. Coalesces immediately adjacent worker.delta events from the same worker into a single
//     event carrying the last delta's Seq (preserving strict ascending Seq ordering, fork
//     up_to_seq semantics, and after_seq cursor progression).
//
// The underlying append-only events.jsonl is never modified.
func CompactEvents(events []CanonicalEvent) []CanonicalEvent {
	if len(events) == 0 {
		return []CanonicalEvent{}
	}

	// Pass 1: record the latest worker.tool_result index per non-empty call_id so
	// superseded partial streaming snapshots can be omitted safely, and record the
	// latest subagent.lifecycle revision/index per non-empty run_id so only the
	// freshest self-contained snapshot is retained in compacted views.
	lastToolResultByCallID := make(map[string]int)
	toolMeta := make([]toolResultMetaPayload, len(events))
	type lifecycleLatest struct {
		idx int
		rev uint64
	}
	lastLifecycleByRunID := make(map[string]lifecycleLatest)
	lifecycleMeta := make([]subagentLifecycleMetaPayload, len(events))
	for i, ev := range events {
		if len(ev.Payload) == 0 {
			continue
		}
		switch ev.Type {
		case EventWorkerToolResult:
			var meta toolResultMetaPayload
			if err := json.Unmarshal(ev.Payload, &meta); err == nil {
				toolMeta[i] = meta
				if meta.CallID != "" {
					lastToolResultByCallID[meta.CallID] = i
				}
			}
		case EventSubagentLifecycle:
			var meta subagentLifecycleMetaPayload
			if err := json.Unmarshal(ev.Payload, &meta); err == nil && meta.RunID != "" {
				lifecycleMeta[i] = meta
				prev, exists := lastLifecycleByRunID[meta.RunID]
				if !exists || meta.Revision >= prev.rev {
					lastLifecycleByRunID[meta.RunID] = lifecycleLatest{idx: i, rev: meta.Revision}
				}
			}
		}
	}

	// Pass 2: filter superseded partial tool results and coalesce adjacent worker deltas.
	out := make([]CanonicalEvent, 0, len(events)/2+1)

	var (
		hasPendingDelta bool
		pendingBase     CanonicalEvent
		pendingLastSeq  uint64
		pendingEdited   bool
		pendingBuf      strings.Builder
	)

	flushDelta := func() {
		if !hasPendingDelta {
			return
		}
		payload, _ := json.Marshal(workerDeltaPayload{
			Delta:  pendingBuf.String(),
			Edited: pendingEdited,
		})
		merged := pendingBase
		merged.Seq = pendingLastSeq
		merged.Payload = payload
		out = append(out, merged)

		hasPendingDelta = false
		pendingLastSeq = 0
		pendingEdited = false
		pendingBuf.Reset()
	}

	for i, ev := range events {
		if ev.Type == EventWorkerToolResult {
			meta := toolMeta[i]
			if meta.IsPartial && meta.CallID != "" {
				if lastIdx, ok := lastToolResultByCallID[meta.CallID]; ok && i < lastIdx {
					continue
				}
			}
			flushDelta()
			out = append(out, ev)
			continue
		}

		if ev.Type == EventSubagentLifecycle {
			meta := lifecycleMeta[i]
			if meta.RunID != "" {
				if best, ok := lastLifecycleByRunID[meta.RunID]; ok && i != best.idx {
					continue
				}
			}
			flushDelta()
			out = append(out, ev)
			continue
		}

		if ev.Type == EventWorkerDelta {
			var dp workerDeltaPayload
			if len(ev.Payload) > 0 {
				_ = json.Unmarshal(ev.Payload, &dp)
			}
			if dp.Delta == "" {
				continue
			}
			workerKey := ev.Worker
			if workerKey == "" {
				workerKey = "agent"
			}
			pendingWorker := pendingBase.Worker
			if pendingWorker == "" {
				pendingWorker = "agent"
			}
			if hasPendingDelta && pendingWorker == workerKey {
				pendingBuf.WriteString(dp.Delta)
				pendingLastSeq = ev.Seq
				if dp.Edited {
					pendingEdited = true
				}
				continue
			}
			flushDelta()
			hasPendingDelta = true
			pendingBase = ev
			pendingLastSeq = ev.Seq
			pendingEdited = dp.Edited
			pendingBuf.WriteString(dp.Delta)
			continue
		}

		flushDelta()
		out = append(out, ev)
	}
	flushDelta()
	return out
}

func clampWindowLimit(n int) int {
	if n <= 0 {
		return defaultEventWindowLimit
	}
	if n > maxEventWindowLimit {
		return maxEventWindowLimit
	}
	return n
}

func alignStartToToolCall(events []CanonicalEvent, start int) int {
	// Avoid starting a page on a tool_result when its matching tool_call is right before it.
	steps := 0
	for start > 0 && steps < 4 && events[start].Type == EventWorkerToolResult {
		if events[start-1].Type != EventWorkerToolCall && events[start-1].Type != EventWorkerToolResult {
			break
		}
		start--
		steps++
	}
	return start
}

func firstIndexSeqGE(events []CanonicalEvent, targetSeq uint64) int {
	lo, hi := 0, len(events)
	for lo < hi {
		mid := lo + (hi-lo)/2
		if events[mid].Seq < targetSeq {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

func mergeJSONObjects(base, patch json.RawMessage) json.RawMessage {
	var baseMap map[string]any
	if err := json.Unmarshal(base, &baseMap); err != nil || baseMap == nil {
		return patch
	}
	var patchMap map[string]any
	if err := json.Unmarshal(patch, &patchMap); err != nil || patchMap == nil {
		return base
	}
	for k, v := range patchMap {
		baseMap[k] = v
	}
	merged, err := json.Marshal(baseMap)
	if err != nil {
		return patch
	}
	return merged
}

// hydrateOrphanDecisionUpdates ensures that if a sliced window contains a decision.updated
// event whose originating decision.card was earlier (outside the window), the update is
// promoted to a complete decision.card carrying the merged fields.
func hydrateOrphanDecisionUpdates(full []CanonicalEvent, start, end int) []CanonicalEvent {
	slice := make([]CanonicalEvent, end-start)
	copy(slice, full[start:end])
	if start == 0 || len(slice) == 0 {
		return slice
	}

	hasOrphanCandidate := false
	for _, ev := range slice {
		if ev.Type == EventDecisionUpdated {
			hasOrphanCandidate = true
			break
		}
	}
	if !hasOrphanCandidate {
		return slice
	}

	priorCards := make(map[string]json.RawMessage)
	for _, ev := range full[:start] {
		if ev.Type != EventDecisionCard && ev.Type != EventDecisionUpdated {
			continue
		}
		var idp decisionIDPayload
		if err := json.Unmarshal(ev.Payload, &idp); err != nil || idp.ID == "" {
			continue
		}
		if ev.Type == EventDecisionCard {
			priorCards[idp.ID] = ev.Payload
		} else if existing, ok := priorCards[idp.ID]; ok {
			priorCards[idp.ID] = mergeJSONObjects(existing, ev.Payload)
		}
	}

	seenInWindow := make(map[string]bool)
	for i := range slice {
		ev := &slice[i]
		if ev.Type != EventDecisionCard && ev.Type != EventDecisionUpdated {
			continue
		}
		var idp decisionIDPayload
		if err := json.Unmarshal(ev.Payload, &idp); err != nil || idp.ID == "" {
			continue
		}
		if ev.Type == EventDecisionCard {
			seenInWindow[idp.ID] = true
			continue
		}
		if !seenInWindow[idp.ID] {
			if base, ok := priorCards[idp.ID]; ok {
				merged := mergeJSONObjects(base, ev.Payload)
				ev.Type = EventDecisionCard
				ev.Payload = merged
				priorCards[idp.ID] = merged
				seenInWindow[idp.ID] = true
			}
		}
	}
	return slice
}

// ProjectEventWindow builds a compacted and/or paginated window over a session's event list.
func ProjectEventWindow(allEvents []CanonicalEvent, opts EventWindowOptions) EventWindowResult {
	res := EventWindowResult{
		Events:      []CanonicalEvent{},
		TotalEvents: len(allEvents),
	}
	if len(allEvents) > 0 {
		res.LatestSeq = allEvents[len(allEvents)-1].Seq
	}
	if opts.IncludeTurnIndex {
		res.TurnIndex = BuildTurnIndex(allEvents)
	}
	if len(allEvents) == 0 {
		return res
	}

	working := allEvents
	if opts.Compact {
		working = CompactEvents(allEvents)
	}
	res.CompactedEvents = len(working)
	if len(working) == 0 {
		return res
	}

	start, end := 0, len(working)
	switch {
	case opts.BeforeSeq > 0:
		limit := clampWindowLimit(opts.Limit)
		end = firstIndexSeqGE(working, opts.BeforeSeq)
		if end == 0 {
			res.HasMoreBefore = false
			res.HasMoreAfter = len(working) > 0
			return res
		}
		start = end - limit
		if start < 0 {
			start = 0
		}
		start = alignStartToToolCall(working, start)

	case opts.AroundSeq > 0:
		limit := clampWindowLimit(opts.Limit)
		targetIdx := firstIndexSeqGE(working, opts.AroundSeq)
		if targetIdx >= len(working) {
			targetIdx = len(working) - 1
		}
		beforeLead := limit / 6
		if beforeLead < 4 {
			beforeLead = 4
		}
		if beforeLead > 24 {
			beforeLead = 24
		}
		start = targetIdx - beforeLead
		if start < 0 {
			start = 0
		}
		end = start + limit
		if end > len(working) {
			end = len(working)
			if end-start < limit && start > 0 {
				start = end - limit
				if start < 0 {
					start = 0
				}
			}
		}
		start = alignStartToToolCall(working, start)

	case opts.Tail > 0:
		tail := clampWindowLimit(opts.Tail)
		if tail < len(working) {
			start = len(working) - tail
			start = alignStartToToolCall(working, start)
		}
	}

	res.Events = hydrateOrphanDecisionUpdates(working, start, end)
	if opts.Compact {
		for i := range res.Events {
			if res.Events[i].Type == EventWorkerToolResult && len(res.Events[i].Payload) > compactToolOutputMaxBytes {
				res.Events[i].Payload = trimCompactToolResultPayload(res.Events[i].Payload)
			}
		}
	}
	res.HasMoreBefore = start > 0
	res.HasMoreAfter = end < len(working)
	if len(res.Events) > 0 {
		res.OldestSeq = res.Events[0].Seq
	}
	return res
}

// trimCompactToolResultPayload truncates oversized worker.tool_result output fields in read-only
// compacted views so opening tool-heavy sessions stays fast (events.jsonl remains untouched).
func trimCompactToolResultPayload(raw json.RawMessage) json.RawMessage {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return raw
	}
	outStr, ok := m["output"].(string)
	if !ok || len(outStr) <= compactToolOutputMaxBytes {
		return raw
	}
	origLen := len(outStr)
	head := truncateUTF8Prefix(outStr, compactToolOutputHeadBytes)
	tail := truncateUTF8Suffix(outStr, compactToolOutputTailBytes)
	omittedKB := (origLen - len(head) - len(tail) + 512) / 1024
	if omittedKB < 1 {
		omittedKB = 1
	}
	m["output"] = head + "\n\n... [压缩视图已省略约 " + itoaSimple(omittedKB) + " KB 中间输出，原始完整日志保留在 events.jsonl] ...\n\n" + tail
	m["output_truncated"] = true
	m["output_bytes"] = origLen
	encoded, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return encoded
}

func truncateUTF8Prefix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && (s[i]&0xC0) == 0x80 {
		i--
	}
	return s[:i]
}

func truncateUTF8Suffix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	i := len(s) - maxBytes
	for i < len(s) && (s[i]&0xC0) == 0x80 {
		i++
	}
	return s[i:]
}

func itoaSimple(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
