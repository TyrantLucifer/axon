package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEventLogAppendReplayAndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sess_1", "events.jsonl")

	log1, err := OpenEventLog(path)
	if err != nil {
		t.Fatalf("OpenEventLog failed: %v", err)
	}

	e1, err := log1.Append(CanonicalEvent{
		SessionID: "sess_1",
		Type:      EventUserMessage,
		Payload:   json.RawMessage(`{"text":"hello"}`),
	})
	if err != nil {
		t.Fatalf("Append 1 failed: %v", err)
	}
	e2, err := log1.Append(CanonicalEvent{
		SessionID: "sess_1",
		Type:      EventWorkerDelta,
		Payload:   json.RawMessage(`{"delta":"world"}`),
	})
	if err != nil {
		t.Fatalf("Append 2 failed: %v", err)
	}
	if e1.Seq != 1 || e2.Seq != 2 {
		t.Fatalf("expected seq 1,2 got %d,%d", e1.Seq, e2.Seq)
	}

	// Simulate daemon restart by reopening the same file.
	log2, err := OpenEventLog(path)
	if err != nil {
		t.Fatalf("reopen failed: %v", err)
	}
	e3, err := log2.Append(CanonicalEvent{SessionID: "sess_1", Type: EventSystemNotice})
	if err != nil {
		t.Fatalf("Append 3 after reopen failed: %v", err)
	}
	if e3.Seq != 3 {
		t.Fatalf("expected seq 3 after reopen, got %d", e3.Seq)
	}

	replayed, err := log2.Replay(1)
	if err != nil {
		t.Fatalf("Replay failed: %v", err)
	}
	if len(replayed) != 2 || replayed[0].Seq != 2 || replayed[1].Seq != 3 {
		t.Fatalf("unexpected replay result: %+v", replayed)
	}
}

func TestEventLogReplaceImportedEventsPreservesNativeTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sess_upsert", "events.jsonl")
	l, err := OpenEventLog(path)
	if err != nil {
		t.Fatal(err)
	}

	_, err = l.AppendBatch([]CanonicalEvent{
		{SessionID: "sess_upsert", Type: EventUserMessage, SourceSurface: "imported:agy", Payload: json.RawMessage(`{"text":"turn1"}`)},
		{SessionID: "sess_upsert", Type: EventWorkerDelta, SourceSurface: "imported:agy", Payload: json.RawMessage(`{"delta":"reply1"}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an Axon-native follow-up turn.
	if _, err := l.Append(CanonicalEvent{
		SessionID:     "sess_upsert",
		Type:          EventUserMessage,
		SourceSurface: "web",
		Payload:       json.RawMessage(`{"text":"axon-followup"}`),
	}); err != nil {
		t.Fatal(err)
	}

	combined, err := l.ReplaceImportedEvents([]CanonicalEvent{
		{SessionID: "sess_upsert", Type: EventUserMessage, SourceSurface: "imported:agy", Payload: json.RawMessage(`{"text":"turn1"}`)},
		{SessionID: "sess_upsert", Type: EventWorkerDelta, SourceSurface: "imported:agy", Payload: json.RawMessage(`{"delta":"reply1-full"}`)},
		{SessionID: "sess_upsert", Type: EventUserMessage, SourceSurface: "imported:agy", Payload: json.RawMessage(`{"text":"turn2"}`)},
	})
	if err != nil {
		t.Fatalf("ReplaceImportedEvents failed: %v", err)
	}
	if len(combined) != 4 {
		t.Fatalf("expected 4 events (3 imported + 1 preserved native), got %d", len(combined))
	}
	if combined[3].SourceSurface != "web" || combined[3].Seq != 4 {
		t.Fatalf("expected native tail preserved at seq 4, got %+v", combined[3])
	}
}

func TestEventLogUpdateEventContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sess_edit", "events.jsonl")
	l, err := OpenEventLog(path)
	if err != nil {
		t.Fatal(err)
	}

	e1, err := l.Append(CanonicalEvent{
		SessionID: "sess_edit",
		Type:      EventUserMessage,
		Payload:   json.RawMessage(`{"text":"old question","attachments":[{"id":"a1","path":"/tmp/x.png"}]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	e2, err := l.Append(CanonicalEvent{
		SessionID: "sess_edit",
		Type:      EventWorkerDelta,
		Worker:    "codex",
		Payload:   json.RawMessage(`{"delta":"part1 "}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	e3, err := l.Append(CanonicalEvent{
		SessionID: "sess_edit",
		Type:      EventWorkerDelta,
		Worker:    "codex",
		Payload:   json.RawMessage(`{"delta":"part2"}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Edit user message -> preserves attachments.
	uUpdated, err := l.UpdateEventContent(e1.Seq, nil, "refined question")
	if err != nil {
		t.Fatalf("UpdateEventContent user failed: %v", err)
	}
	var up map[string]any
	if err := json.Unmarshal(uUpdated.Payload, &up); err != nil {
		t.Fatal(err)
	}
	if up["text"] != "refined question" || up["edited"] != true {
		t.Fatalf("unexpected user payload: %+v", up)
	}
	if atts, ok := up["attachments"].([]any); !ok || len(atts) != 1 {
		t.Fatalf("expected attachments preserved, got %+v", up["attachments"])
	}

	// 2. Edit merged worker.delta block -> collapses e3 into e2.
	aUpdated, err := l.UpdateEventContent(e2.Seq, []uint64{e3.Seq}, "clean final answer")
	if err != nil {
		t.Fatalf("UpdateEventContent agent failed: %v", err)
	}
	var ap map[string]any
	if err := json.Unmarshal(aUpdated.Payload, &ap); err != nil {
		t.Fatal(err)
	}
	if ap["delta"] != "clean final answer" {
		t.Fatalf("unexpected agent payload: %+v", ap)
	}

	// 3. Replay should have 2 events (e1, e2), and next append still gets monotonic seq 4.
	replayed, err := l.Replay(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(replayed) != 2 || replayed[0].Seq != 1 || replayed[1].Seq != 2 {
		t.Fatalf("expected 2 events after merge edit, got %+v", replayed)
	}
	e4, err := l.Append(CanonicalEvent{SessionID: "sess_edit", Type: EventSystemNotice, Payload: json.RawMessage(`{"message":"ok"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if e4.Seq != 4 {
		t.Fatalf("expected monotonic nextSeq 4, got %d", e4.Seq)
	}
}

func TestEventLogLargeSingleEventRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sess_large", "events.jsonl")
	l, err := OpenEventLog(path)
	if err != nil {
		t.Fatalf("OpenEventLog: %v", err)
	}

	// Build a >5 MiB single event payload (previously bricked bufio.Scanner's 4 MiB cap).
	bigOutput := strings.Repeat("A", 6*1024*1024)
	payload, err := json.Marshal(map[string]string{"output": bigOutput})
	if err != nil {
		t.Fatalf("marshal big payload: %v", err)
	}
	appended, err := l.Append(CanonicalEvent{
		SessionID: "sess_large",
		Type:      EventWorkerToolResult,
		Worker:    "codex",
		Payload:   payload,
	})
	if err != nil {
		t.Fatalf("Append large event: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := OpenEventLog(path)
	if err != nil {
		t.Fatalf("reopen large eventlog: %v", err)
	}
	defer reopened.Close()

	evs, err := reopened.Replay(0)
	if err != nil {
		t.Fatalf("Replay(0): %v", err)
	}
	if len(evs) != 1 || evs[0].Seq != appended.Seq {
		t.Fatalf("expected 1 event with seq %d, got %d", appended.Seq, len(evs))
	}
	var decoded struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(evs[0].Payload, &decoded); err != nil {
		t.Fatalf("unmarshal replayed payload: %v", err)
	}
	if len(decoded.Output) != len(bigOutput) {
		t.Fatalf("expected %d bytes round-tripped, got %d", len(bigOutput), len(decoded.Output))
	}
}

func TestEventLogReplayIncrementalFromMemoryCache(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sess_cache", "events.jsonl")
	l, err := OpenEventLog(path)
	if err != nil {
		t.Fatalf("OpenEventLog: %v", err)
	}
	defer l.Close()

	for i := 0; i < 5; i++ {
		if _, err := l.Append(CanonicalEvent{
			SessionID: "sess_cache",
			Type:      EventWorkerDelta,
			Payload:   json.RawMessage(`{"delta":"tok"}`),
		}); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}

	// Remove the on-disk file to prove Replay serves purely from the in-memory cache with zero disk reads.
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove file: %v", err)
	}

	tail, err := l.Replay(3)
	if err != nil {
		t.Fatalf("Replay(3): %v", err)
	}
	if len(tail) != 2 || tail[0].Seq != 4 || tail[1].Seq != 5 {
		t.Fatalf("expected seqs [4,5], got %+v", tail)
	}

	empty, err := l.Replay(5)
	if err != nil {
		t.Fatalf("Replay(5): %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("expected nil/empty tail at head, got %+v", empty)
	}
}

func TestEventLogReplaceAndEditCacheDiskConsistency(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sess_consistency", "events.jsonl")
	l, err := OpenEventLog(path)
	if err != nil {
		t.Fatalf("OpenEventLog: %v", err)
	}
	defer l.Close()

	if _, err := l.AppendBatch([]CanonicalEvent{
		{SessionID: "sess_consistency", Type: EventUserMessage, SourceSurface: "imported:codex", Payload: json.RawMessage(`{"text":"old"}`)},
		{SessionID: "sess_consistency", Type: EventUserMessage, SourceSurface: "web", Payload: json.RawMessage(`{"text":"native-q"}`)},
	}); err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}

	if _, err := l.ReplaceImportedEvents([]CanonicalEvent{
		{SessionID: "sess_consistency", Type: EventUserMessage, SourceSurface: "imported:codex", Payload: json.RawMessage(`{"text":"imported-v2"}`)},
		{SessionID: "sess_consistency", Type: EventWorkerDelta, SourceSurface: "imported:codex", Payload: json.RawMessage(`{"delta":"imp-reply"}`)},
	}); err != nil {
		t.Fatalf("ReplaceImportedEvents: %v", err)
	}

	// Edit the preserved native user message (now at seq 3).
	if _, err := l.UpdateEventContent(3, nil, "native-q-edited"); err != nil {
		t.Fatalf("UpdateEventContent: %v", err)
	}

	// Append one more event after rewrite to verify persistent file handle reopens cleanly on the new inode.
	if _, err := l.Append(CanonicalEvent{
		SessionID: "sess_consistency",
		Type:      EventSystemNotice,
		Payload:   json.RawMessage(`{"message":"turn completed","outcome":"completed"}`),
	}); err != nil {
		t.Fatalf("Append post-rewrite: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	memEvents, err := l.Replay(0)
	if err != nil {
		t.Fatalf("mem Replay(0): %v", err)
	}
	diskLog, err := OpenEventLog(path)
	if err != nil {
		t.Fatalf("reopen disk log: %v", err)
	}
	defer diskLog.Close()

	diskEvents, err := diskLog.Replay(0)
	if err != nil {
		t.Fatalf("disk Replay(0): %v", err)
	}
	if len(memEvents) != 4 || len(diskEvents) != 4 {
		t.Fatalf("expected 4 events in both cache (%d) and disk (%d)", len(memEvents), len(diskEvents))
	}
	for i := range memEvents {
		if memEvents[i].Seq != diskEvents[i].Seq ||
			memEvents[i].Type != diskEvents[i].Type ||
			string(memEvents[i].Payload) != string(diskEvents[i].Payload) {
			t.Fatalf("cache/disk mismatch at idx %d: mem=%+v disk=%+v", i, memEvents[i], diskEvents[i])
		}
	}
}
