package core

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestCompactEvents_DedupsPartialToolResultsAndMergesAdjacentDeltas(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	events := []CanonicalEvent{
		{Seq: 1, SessionID: "s1", Type: EventUserMessage, Timestamp: t0, Payload: json.RawMessage(`{"text":"run build"}`)},
		{Seq: 2, SessionID: "s1", Type: EventWorkerToolCall, Worker: "codex", Timestamp: t0.Add(time.Second), Payload: json.RawMessage(`{"call_id":"c1","tool":"bash","command":"make build"}`)},
		{Seq: 3, SessionID: "s1", Type: EventWorkerToolResult, Worker: "codex", Timestamp: t0.Add(2 * time.Second), Payload: json.RawMessage(`{"call_id":"c1","tool":"bash","is_partial":true,"output":"step 1"}`)},
		{Seq: 4, SessionID: "s1", Type: EventWorkerToolResult, Worker: "codex", Timestamp: t0.Add(3 * time.Second), Payload: json.RawMessage(`{"call_id":"c1","tool":"bash","is_partial":true,"output":"step 1\nstep 2"}`)},
		{Seq: 5, SessionID: "s1", Type: EventWorkerToolResult, Worker: "codex", Timestamp: t0.Add(4 * time.Second), Payload: json.RawMessage(`{"call_id":"c1","tool":"bash","is_partial":false,"output":"step 1\nstep 2\ndone","exit_code":0}`)},
		// Active in-flight partial result (no newer result for c2) MUST be preserved!
		{Seq: 6, SessionID: "s1", Type: EventWorkerToolCall, Worker: "codex", Timestamp: t0.Add(5 * time.Second), Payload: json.RawMessage(`{"call_id":"c2","tool":"bash","command":"go test"}`)},
		{Seq: 7, SessionID: "s1", Type: EventWorkerToolResult, Worker: "codex", Timestamp: t0.Add(6 * time.Second), Payload: json.RawMessage(`{"call_id":"c2","tool":"bash","is_partial":true,"output":"running..."}`)},
		// Adjacent worker deltas from same worker should coalesce with last seq
		{Seq: 8, SessionID: "s1", Type: EventWorkerDelta, Worker: "codex", Timestamp: t0.Add(7 * time.Second), Payload: json.RawMessage(`{"delta":"Hello "}`)},
		{Seq: 9, SessionID: "s1", Type: EventWorkerDelta, Worker: "codex", Timestamp: t0.Add(8 * time.Second), Payload: json.RawMessage(`{"delta":"world!"}`)},
		// Different worker starts a separate delta block
		{Seq: 10, SessionID: "s1", Type: EventWorkerDelta, Worker: "agy", Timestamp: t0.Add(9 * time.Second), Payload: json.RawMessage(`{"delta":"Second"}`)},
		{Seq: 11, SessionID: "s1", Type: EventWorkerDelta, Worker: "agy", Timestamp: t0.Add(10 * time.Second), Payload: json.RawMessage(`{"delta":" worker","edited":true}`)},
	}

	got := CompactEvents(events)
	if len(got) != 7 {
		t.Fatalf("expected 7 compacted events, got %d: %+v", len(got), got)
	}
	wantSeqs := []uint64{1, 2, 5, 6, 7, 9, 11}
	for i, w := range wantSeqs {
		if got[i].Seq != w {
			t.Fatalf("idx %d: expected seq %d, got %d (type=%s)", i, w, got[i].Seq, got[i].Type)
		}
	}

	var dp1 workerDeltaPayload
	if err := json.Unmarshal(got[5].Payload, &dp1); err != nil {
		t.Fatalf("unmarshal delta 1: %v", err)
	}
	if dp1.Delta != "Hello world!" || dp1.Edited {
		t.Fatalf("unexpected delta 1: %+v", dp1)
	}
	if !got[5].Timestamp.Equal(t0.Add(7 * time.Second)) {
		t.Fatalf("expected merged delta to retain start timestamp, got %v", got[5].Timestamp)
	}

	var dp2 workerDeltaPayload
	if err := json.Unmarshal(got[6].Payload, &dp2); err != nil {
		t.Fatalf("unmarshal delta 2: %v", err)
	}
	if dp2.Delta != "Second worker" || !dp2.Edited {
		t.Fatalf("unexpected delta 2: %+v", dp2)
	}
}

func TestProjectEventWindow_TailBeforeAroundAndTurnIndex(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	var events []CanonicalEvent
	seq := uint64(0)
	for turn := 1; turn <= 30; turn++ {
		seq++
		events = append(events, CanonicalEvent{
			Seq:       seq,
			SessionID: "s-long",
			Type:      EventUserMessage,
			Timestamp: t0.Add(time.Duration(turn) * time.Minute),
			Payload:   json.RawMessage(fmt.Sprintf(`{"text":"Turn %d question"}`, turn)),
		})
		for d := 0; d < 5; d++ {
			seq++
			events = append(events, CanonicalEvent{
				Seq:       seq,
				SessionID: "s-long",
				Type:      EventWorkerDelta,
				Worker:    "agy",
				Timestamp: t0.Add(time.Duration(turn)*time.Minute + time.Duration(d)*time.Second),
				Payload:   json.RawMessage(fmt.Sprintf(`{"delta":"part%d "}`, d)),
			})
		}
	}
	// Total raw = 180 events; compacted = 60 events (30 user + 30 merged delta).

	// 1. Tail window + TurnIndex
	tailRes := ProjectEventWindow(events, EventWindowOptions{
		Compact:          true,
		Tail:             10,
		IncludeTurnIndex: true,
	})
	if tailRes.TotalEvents != 180 || tailRes.CompactedEvents != 60 {
		t.Fatalf("unexpected counts: total=%d compacted=%d", tailRes.TotalEvents, tailRes.CompactedEvents)
	}
	if tailRes.LatestSeq != 180 {
		t.Fatalf("expected LatestSeq=180, got %d", tailRes.LatestSeq)
	}
	if len(tailRes.TurnIndex) != 30 {
		t.Fatalf("expected 30 turn index entries, got %d", len(tailRes.TurnIndex))
	}
	if tailRes.TurnIndex[0].Seq != 1 || tailRes.TurnIndex[29].Index != 30 {
		t.Fatalf("unexpected turn index bounds: first=%+v last=%+v", tailRes.TurnIndex[0], tailRes.TurnIndex[29])
	}
	if len(tailRes.Events) != 10 || !tailRes.HasMoreBefore || tailRes.HasMoreAfter {
		t.Fatalf("unexpected tail window: len=%d before=%v after=%v", len(tailRes.Events), tailRes.HasMoreBefore, tailRes.HasMoreAfter)
	}
	if tailRes.OldestSeq != tailRes.Events[0].Seq {
		t.Fatalf("oldest_seq mismatch: %d vs %d", tailRes.OldestSeq, tailRes.Events[0].Seq)
	}

	// 2. BeforeSeq pagination
	prevRes := ProjectEventWindow(events, EventWindowOptions{
		Compact:   true,
		BeforeSeq: tailRes.OldestSeq,
		Limit:     10,
	})
	if len(prevRes.Events) != 10 || !prevRes.HasMoreBefore || !prevRes.HasMoreAfter {
		t.Fatalf("unexpected before_seq window: len=%d before=%v after=%v", len(prevRes.Events), prevRes.HasMoreBefore, prevRes.HasMoreAfter)
	}
	if prevRes.Events[len(prevRes.Events)-1].Seq >= tailRes.OldestSeq {
		t.Fatalf("before_seq page overlapped: last=%d >= cursor=%d", prevRes.Events[len(prevRes.Events)-1].Seq, tailRes.OldestSeq)
	}

	// 3. AroundSeq jump to Turn #5 (seq = 25)
	targetSeq := tailRes.TurnIndex[4].Seq
	aroundRes := ProjectEventWindow(events, EventWindowOptions{
		Compact:   true,
		AroundSeq: targetSeq,
		Limit:     12,
	})
	if !aroundRes.HasMoreAfter {
		t.Fatalf("expected HasMoreAfter=true when jumping near beginning of long session")
	}
	foundTarget := false
	for _, ev := range aroundRes.Events {
		if ev.Seq == targetSeq {
			foundTarget = true
			break
		}
	}
	if !foundTarget {
		t.Fatalf("around_seq=%d not present in returned window", targetSeq)
	}
}

func TestProjectEventWindow_HydratesOrphanDecisionUpdate(t *testing.T) {
	events := []CanonicalEvent{
		{Seq: 1, Type: EventDecisionCard, Payload: json.RawMessage(`{"id":"dec1","title":"Deploy?","status":"pending"}`)},
		{Seq: 2, Type: EventUserMessage, Payload: json.RawMessage(`{"text":"hello"}`)},
		{Seq: 3, Type: EventWorkerDelta, Worker: "agy", Payload: json.RawMessage(`{"delta":"hi"}`)},
		{Seq: 4, Type: EventDecisionUpdated, Payload: json.RawMessage(`{"id":"dec1","status":"resolved","chosen":"yes"}`)},
	}

	res := ProjectEventWindow(events, EventWindowOptions{
		Compact: true,
		Tail:    2,
	})
	if len(res.Events) != 2 {
		t.Fatalf("expected 2 events, got %d", len(res.Events))
	}
	if res.Events[1].Type != EventDecisionCard {
		t.Fatalf("expected orphan decision.updated to be hydrated into decision.card, got %s", res.Events[1].Type)
	}
	var card map[string]any
	if err := json.Unmarshal(res.Events[1].Payload, &card); err != nil {
		t.Fatalf("unmarshal card: %v", err)
	}
	if card["title"] != "Deploy?" || card["status"] != "resolved" {
		t.Fatalf("expected merged card fields, got %+v", card)
	}
}

func TestProjectEventWindow_CompactTrimsOversizedToolResultOutput(t *testing.T) {
	bigOutput := strings.Repeat("line-of-tool-stdout-0123456789\n", 1000) // ~31 KB
	payload, _ := json.Marshal(map[string]any{
		"call_id": "c1",
		"tool":    "shell",
		"status":  "success",
		"output":  bigOutput,
	})
	events := []CanonicalEvent{
		{Seq: 1, Type: EventWorkerToolResult, Payload: payload},
	}

	compactRes := ProjectEventWindow(events, EventWindowOptions{Compact: true, Tail: 10})
	if len(compactRes.Events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(compactRes.Events))
	}
	if len(compactRes.Events[0].Payload) >= len(payload)/2 {
		t.Fatalf("expected compact tool_result payload to shrink substantially: orig=%d compact=%d", len(payload), len(compactRes.Events[0].Payload))
	}
	var m map[string]any
	if err := json.Unmarshal(compactRes.Events[0].Payload, &m); err != nil {
		t.Fatal(err)
	}
	if m["output_truncated"] != true {
		t.Fatalf("expected output_truncated=true, got %+v", m)
	}

	// Non-compact mode must keep full original output untouched.
	fullRes := ProjectEventWindow(events, EventWindowOptions{Compact: false, Tail: 10})
	if len(fullRes.Events[0].Payload) != len(payload) {
		t.Fatalf("expected non-compact payload unchanged: got %d want %d", len(fullRes.Events[0].Payload), len(payload))
	}
}
