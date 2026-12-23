package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func TestEventsEndpoint_CompactionTailPaginationAndTurnIndex(t *testing.T) {
	ctrl := &fakeController{
		sessions: make(map[string]core.Session),
		events:   make(map[string][]core.CanonicalEvent),
	}
	sess := core.Session{
		ID:        "sess_long_window",
		Title:     "Long Session",
		Status:    core.SessionIdle,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	ctrl.sessions[sess.ID] = sess

	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	var seq uint64
	for turn := 1; turn <= 12; turn++ {
		seq++
		ctrl.events[sess.ID] = append(ctrl.events[sess.ID], core.CanonicalEvent{
			Seq:           seq,
			SessionID:     sess.ID,
			Type:          core.EventUserMessage,
			SourceSurface: "web",
			Timestamp:     t0.Add(time.Duration(turn) * time.Minute),
			Payload:       json.RawMessage(fmt.Sprintf(`{"text":"Question %d"}`, turn)),
		})
		// Tool call + 3 partial results + 1 final result
		callID := fmt.Sprintf("call_%d", turn)
		seq++
		ctrl.events[sess.ID] = append(ctrl.events[sess.ID], core.CanonicalEvent{
			Seq:       seq,
			SessionID: sess.ID,
			Type:      core.EventWorkerToolCall,
			Worker:    "codex",
			Timestamp: t0.Add(time.Duration(turn)*time.Minute + time.Second),
			Payload:   json.RawMessage(fmt.Sprintf(`{"call_id":%q,"tool":"bash","command":"echo hi"}`, callID)),
		})
		for p := 1; p <= 3; p++ {
			seq++
			ctrl.events[sess.ID] = append(ctrl.events[sess.ID], core.CanonicalEvent{
				Seq:       seq,
				SessionID: sess.ID,
				Type:      core.EventWorkerToolResult,
				Worker:    "codex",
				Timestamp: t0.Add(time.Duration(turn)*time.Minute + time.Duration(p+1)*time.Second),
				Payload:   json.RawMessage(fmt.Sprintf(`{"call_id":%q,"tool":"bash","is_partial":true,"output":"chunk %d"}`, callID, p)),
			})
		}
		seq++
		ctrl.events[sess.ID] = append(ctrl.events[sess.ID], core.CanonicalEvent{
			Seq:       seq,
			SessionID: sess.ID,
			Type:      core.EventWorkerToolResult,
			Worker:    "codex",
			Timestamp: t0.Add(time.Duration(turn)*time.Minute + 5*time.Second),
			Payload:   json.RawMessage(fmt.Sprintf(`{"call_id":%q,"tool":"bash","is_partial":false,"output":"final %d","exit_code":0}`, callID, turn)),
		})
		// 4 adjacent deltas
		for d := 1; d <= 4; d++ {
			seq++
			ctrl.events[sess.ID] = append(ctrl.events[sess.ID], core.CanonicalEvent{
				Seq:       seq,
				SessionID: sess.ID,
				Type:      core.EventWorkerDelta,
				Worker:    "codex",
				Timestamp: t0.Add(time.Duration(turn)*time.Minute + time.Duration(5+d)*time.Second),
				Payload:   json.RawMessage(fmt.Sprintf(`{"delta":"d%d "}`, d)),
			})
		}
	}
	// Each turn has 10 raw events -> 120 raw events; compacted = 4 events/turn -> 48 compacted events.

	srv := NewServer(core.NewEventBus(), ctrl)
	mux := http.NewServeMux()
	srv.Register(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	type pageResp struct {
		Events          []core.CanonicalEvent `json:"events"`
		LatestSeq       uint64                `json:"latest_seq"`
		OldestSeq       uint64                `json:"oldest_seq"`
		HasMoreBefore   bool                  `json:"has_more_before"`
		HasMoreAfter    bool                  `json:"has_more_after"`
		TotalEvents     int                   `json:"total_events"`
		CompactedEvents int                   `json:"compacted_events"`
		TurnIndex       []core.TurnIndexItem  `json:"turn_index"`
	}

	// 1. Tail + compact + turn_index
	res, err := http.Get(ts.URL + "/api/v1/sessions/" + sess.ID + "/events?compact=1&tail=12&include_turn_index=1")
	if err != nil {
		t.Fatalf("GET tail: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET tail status=%d", res.StatusCode)
	}
	var tailPage pageResp
	if err := json.NewDecoder(res.Body).Decode(&tailPage); err != nil {
		t.Fatalf("decode tail: %v", err)
	}
	if tailPage.TotalEvents != 120 || tailPage.CompactedEvents != 48 {
		t.Fatalf("expected total=120 compacted=48, got total=%d compacted=%d", tailPage.TotalEvents, tailPage.CompactedEvents)
	}
	if tailPage.LatestSeq != 120 || !tailPage.HasMoreBefore || tailPage.HasMoreAfter {
		t.Fatalf("unexpected tail metadata: %+v", tailPage)
	}
	if len(tailPage.Events) != 12 {
		t.Fatalf("expected 12 tail events, got %d", len(tailPage.Events))
	}
	if len(tailPage.TurnIndex) != 12 {
		t.Fatalf("expected 12 turn index entries, got %d", len(tailPage.TurnIndex))
	}

	// 2. Load older page using before_seq
	res2, err := http.Get(fmt.Sprintf("%s/api/v1/sessions/%s/events?compact=1&before_seq=%d&limit=12", ts.URL, sess.ID, tailPage.OldestSeq))
	if err != nil {
		t.Fatalf("GET before_seq: %v", err)
	}
	defer res2.Body.Close()
	var prevPage pageResp
	if err := json.NewDecoder(res2.Body).Decode(&prevPage); err != nil {
		t.Fatalf("decode before_seq: %v", err)
	}
	if len(prevPage.Events) != 12 || !prevPage.HasMoreBefore || !prevPage.HasMoreAfter {
		t.Fatalf("unexpected before_seq page: len=%d before=%v after=%v", len(prevPage.Events), prevPage.HasMoreBefore, prevPage.HasMoreAfter)
	}
	if prevPage.Events[len(prevPage.Events)-1].Seq >= tailPage.OldestSeq {
		t.Fatalf("before_seq page overlapped: last=%d >= oldest=%d", prevPage.Events[len(prevPage.Events)-1].Seq, tailPage.OldestSeq)
	}

	// 3. Jump to turn #2 via around_seq
	turn2Seq := tailPage.TurnIndex[1].Seq
	res3, err := http.Get(fmt.Sprintf("%s/api/v1/sessions/%s/events?compact=1&around_seq=%d&limit=12", ts.URL, sess.ID, turn2Seq))
	if err != nil {
		t.Fatalf("GET around_seq: %v", err)
	}
	defer res3.Body.Close()
	var aroundPage pageResp
	if err := json.NewDecoder(res3.Body).Decode(&aroundPage); err != nil {
		t.Fatalf("decode around_seq: %v", err)
	}
	if !aroundPage.HasMoreAfter {
		t.Fatalf("expected has_more_after=true for around_seq near start")
	}
	foundTurn2 := false
	for _, ev := range aroundPage.Events {
		if ev.Seq == turn2Seq {
			foundTurn2 = true
			break
		}
	}
	if !foundTurn2 {
		t.Fatalf("turn 2 seq=%d missing from around_seq response", turn2Seq)
	}

	// 4. Incremental after_seq + compact
	res4, err := http.Get(fmt.Sprintf("%s/api/v1/sessions/%s/events?after_seq=110&compact=1", ts.URL, sess.ID))
	if err != nil {
		t.Fatalf("GET after_seq compact: %v", err)
	}
	defer res4.Body.Close()
	var deltaPage pageResp
	if err := json.NewDecoder(res4.Body).Decode(&deltaPage); err != nil {
		t.Fatalf("decode after_seq compact: %v", err)
	}
	if deltaPage.LatestSeq != 120 || len(deltaPage.Events) != 4 {
		t.Fatalf("expected delta latest_seq=120 compacted len=4, got latest=%d len=%d", deltaPage.LatestSeq, len(deltaPage.Events))
	}
}
