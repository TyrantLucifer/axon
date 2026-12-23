package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidateSubagentRunID(t *testing.T) {
	valid := []string{"run_123", "sub-abc-01", "A1_b2-C3", "dlg_20261220_abcd"}
	for _, id := range valid {
		if err := ValidateSubagentRunID(id); err != nil {
			t.Fatalf("expected valid run_id %q, got err=%v", id, err)
		}
	}
	invalid := []string{"", "../etc/passwd", "a/b", "a\\b", "run id", "run.1", strings.Repeat("a", 129)}
	for _, id := range invalid {
		if err := ValidateSubagentRunID(id); err == nil {
			t.Fatalf("expected invalid run_id %q to fail validation", id)
		}
	}
}

func TestNativeSubLogAppendPaginationAndTruncation(t *testing.T) {
	sessionDir := t.TempDir()
	// Use a small maxBytes (600 bytes) to deterministically verify stop-append truncation
	// without rewriting historical lines or resetting seq.
	mgr := NewNativeSubLogManager(600, 4)
	defer mgr.CloseAll()

	runID := "sub_run_01"
	var written []CanonicalEvent
	truncatedHit := false
	for i := 0; i < 20; i++ {
		payload, _ := json.Marshal(map[string]any{"delta": fmt.Sprintf("chunk-%02d-payload-content", i)})
		ev, trunc, err := mgr.Append(sessionDir, runID, CanonicalEvent{
			SessionID: "sess_parent",
			Type:      EventWorkerDelta,
			Worker:    "codex",
			Payload:   payload,
		})
		if err != nil {
			t.Fatalf("Append %d failed: %v", i, err)
		}
		if trunc {
			truncatedHit = true
			break
		}
		written = append(written, ev)
	}
	if !truncatedHit {
		t.Fatalf("expected truncation to trigger under 600-byte cap")
	}
	if len(written) < 2 {
		t.Fatalf("expected at least 2 events before truncation, got %d", len(written))
	}
	for i, ev := range written {
		if ev.Seq != uint64(i+1) {
			t.Fatalf("expected monotonic seq %d, got %d", i+1, ev.Seq)
		}
	}

	// Capture raw bytes on disk before another append attempt to prove historical lines are never rewritten.
	logFile := filepath.Join(sessionDir, "subagents", runID+".jsonl")
	beforeBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	_, trunc2, err := mgr.Append(sessionDir, runID, CanonicalEvent{
		SessionID: "sess_parent",
		Type:      EventWorkerDelta,
		Payload:   json.RawMessage(`{"delta":"should-not-append"}`),
	})
	if err != nil || !trunc2 {
		t.Fatalf("expected subsequent append to remain truncated=true err=nil, got trunc=%v err=%v", trunc2, err)
	}
	afterBytes, _ := os.ReadFile(logFile)
	if string(beforeBytes) != string(afterBytes) {
		t.Fatalf("historical JSONL lines must never be modified after truncation")
	}

	// Paginate page by page (limit=2) and verify next_after_seq, latest_seq, has_more, truncated.
	var collected []CanonicalEvent
	var cursor uint64
	expectedLatest := uint64(len(written))
	for {
		page, err := mgr.ReadPage(sessionDir, runID, cursor, 2)
		if err != nil {
			t.Fatalf("ReadPage(after=%d): %v", cursor, err)
		}
		if page.LatestSeq != expectedLatest {
			t.Fatalf("expected latest_seq=%d, got %d", expectedLatest, page.LatestSeq)
		}
		if !page.Truncated {
			t.Fatalf("expected truncated=true in page response")
		}
		collected = append(collected, page.Events...)
		cursor = page.NextAfterSeq
		if !page.HasMore {
			break
		}
	}
	if len(collected) != len(written) {
		t.Fatalf("paginated read got %d events, want %d", len(collected), len(written))
	}
	for i := range collected {
		if collected[i].Seq != written[i].Seq {
			t.Fatalf("seq mismatch at %d: got %d want %d", i, collected[i].Seq, written[i].Seq)
		}
	}

	// Close & reopen via a fresh manager to confirm seq recovery does not reset to 1.
	if err := mgr.CloseRun(sessionDir, runID); err != nil {
		t.Fatalf("CloseRun: %v", err)
	}
	mgr2 := NewNativeSubLogManager(1024*1024, 4)
	defer mgr2.CloseAll()
	evNext, truncNext, err := mgr2.Append(sessionDir, runID, CanonicalEvent{
		SessionID: "sess_parent",
		Type:      EventSystemNotice,
		Payload:   json.RawMessage(`{"message":"after reopen"}`),
	})
	if err != nil || truncNext {
		t.Fatalf("append after reopen failed: trunc=%v err=%v", truncNext, err)
	}
	if evNext.Seq != expectedLatest+1 {
		t.Fatalf("expected seq to continue at %d after reopen, got %d", expectedLatest+1, evNext.Seq)
	}
}

func TestNativeSubLogManagerLRUHandleBound(t *testing.T) {
	sessionDir := t.TempDir()
	const maxOpen = 4
	mgr := NewNativeSubLogManager(DefaultNativeSubLogMaxBytes, maxOpen)
	defer mgr.CloseAll()

	for i := 0; i < 12; i++ {
		runID := fmt.Sprintf("run_%02d", i)
		_, _, err := mgr.Append(sessionDir, runID, CanonicalEvent{
			SessionID: "sess_parent",
			Type:      EventWorkerDelta,
			Payload:   json.RawMessage(`{"delta":"hi"}`),
		})
		if err != nil {
			t.Fatalf("Append %s: %v", runID, err)
		}
		if open := mgr.OpenHandleCount(); open > maxOpen {
			t.Fatalf("open handles %d exceeded LRU cap %d", open, maxOpen)
		}
	}
	ids, err := mgr.ListRunIDs(sessionDir)
	if err != nil {
		t.Fatalf("ListRunIDs: %v", err)
	}
	if len(ids) != 12 {
		t.Fatalf("expected 12 run IDs, got %d", len(ids))
	}
	if err := mgr.CloseAll(); err != nil {
		t.Fatalf("CloseAll: %v", err)
	}
	if open := mgr.OpenHandleCount(); open != 0 {
		t.Fatalf("expected 0 open handles after CloseAll, got %d", open)
	}
}

func TestCompactEventsPreservesLatestSubagentLifecycle(t *testing.T) {
	mkLife := func(seq uint64, runID string, rev uint64, status string) CanonicalEvent {
		b, _ := json.Marshal(SubagentLifecyclePayload{
			SubagentRunRef: SubagentRunRef{
				RunID:           runID,
				ParentSessionID: "sess_p",
				Kind:            SubagentKindManagedSession,
				Engine:          "codex",
			},
			Revision:   rev,
			Status:     status,
			ObservedAt: time.Now().UTC(),
		})
		return CanonicalEvent{Seq: seq, SessionID: "sess_p", Type: EventSubagentLifecycle, Payload: b}
	}

	events := []CanonicalEvent{
		{Seq: 1, SessionID: "sess_p", Type: EventWorkerDelta, Worker: "agy", Payload: json.RawMessage(`{"delta":"A"}`)},
		mkLife(2, "run_1", 1, "running"),
		mkLife(3, "run_2", 1, "running"),
		mkLife(4, "run_1", 2, "completed"),
		{Seq: 5, SessionID: "sess_p", Type: EventWorkerDelta, Worker: "agy", Payload: json.RawMessage(`{"delta":"B"}`)},
	}

	compacted := CompactEvents(events)
	var lifecycles []SubagentLifecyclePayload
	for _, ev := range compacted {
		if ev.Type == EventSubagentLifecycle {
			var p SubagentLifecyclePayload
			if err := json.Unmarshal(ev.Payload, &p); err != nil {
				t.Fatalf("unmarshal lifecycle: %v", err)
			}
			lifecycles = append(lifecycles, p)
		}
	}
	if len(lifecycles) != 2 {
		t.Fatalf("expected 2 compacted lifecycle snapshots (1 per run_id), got %d: %+v", len(lifecycles), lifecycles)
	}
	if lifecycles[0].RunID != "run_2" || lifecycles[0].Revision != 1 {
		t.Fatalf("unexpected first lifecycle: %+v", lifecycles[0])
	}
	if lifecycles[1].RunID != "run_1" || lifecycles[1].Revision != 2 || lifecycles[1].Status != "completed" {
		t.Fatalf("expected latest revision for run_1, got %+v", lifecycles[1])
	}
}
