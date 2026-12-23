package core

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const deltaSyncInterval = 250 * time.Millisecond

// EventLog is an append-only JSONL store for a single CanonicalSession,
// backed by a persistent file handle, coalesced fsync, and an in-memory replay cache.
type EventLog struct {
	mu       sync.Mutex
	path     string
	f        *os.File
	nextSeq  uint64
	events   []CanonicalEvent
	lastSync time.Time
}

func OpenEventLog(path string) (*EventLog, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create eventlog dir: %w", err)
	}
	l := &EventLog{path: path}
	events, err := l.readAllFromDiskLocked()
	if err != nil {
		return nil, err
	}
	l.events = events
	for _, ev := range events {
		if ev.Seq > l.nextSeq {
			l.nextSeq = ev.Seq
		}
	}
	return l, nil
}

// Close flushes any pending OS buffers via fsync and closes the persistent file handle.
func (l *EventLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	syncErr := l.f.Sync()
	closeErr := l.f.Close()
	l.f = nil
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func (l *EventLog) ensureOpenLocked() (*os.File, error) {
	if l.f != nil {
		return l.f, nil
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open eventlog: %w", err)
	}
	l.f = f
	return f, nil
}

func shouldImmediateSync(t EventType) bool {
	switch t {
	case EventUserMessage, EventSystemNotice, EventWorkerToolCall, EventApprovalRequested, EventApprovalResolved:
		return true
	default:
		return false
	}
}

func cloneEvent(ev CanonicalEvent) CanonicalEvent {
	if len(ev.Payload) > 0 {
		cp := make(json.RawMessage, len(ev.Payload))
		copy(cp, ev.Payload)
		ev.Payload = cp
	}
	return ev
}

// Append assigns the next monotonic sequence number, writes one JSONL line, updates
// the in-memory cache, and fsyncs immediately on durable boundaries (coalesced at
// 250ms for streaming worker.delta tokens).
func (l *EventLog) Append(ev CanonicalEvent) (CanonicalEvent, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	seq := l.nextSeq + 1
	ev.Seq = seq
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}

	line, err := json.Marshal(ev)
	if err != nil {
		return CanonicalEvent{}, fmt.Errorf("marshal event: %w", err)
	}
	line = append(line, '\n')

	f, err := l.ensureOpenLocked()
	if err != nil {
		return CanonicalEvent{}, err
	}
	if _, err := f.Write(line); err != nil {
		return CanonicalEvent{}, fmt.Errorf("write eventlog: %w", err)
	}
	// Bytes are already written to the file descriptor; advance sequence & cache before Sync
	// so a transient fsync error can never cause duplicate sequence numbers on subsequent appends.
	l.nextSeq = seq
	l.events = append(l.events, cloneEvent(ev))
	if shouldImmediateSync(ev.Type) || l.lastSync.IsZero() || time.Since(l.lastSync) >= deltaSyncInterval {
		if err := f.Sync(); err != nil {
			return ev, fmt.Errorf("sync eventlog: %w", err)
		}
		l.lastSync = time.Now()
	}

	return ev, nil
}

// AppendBatch writes multiple events in a single buffered write/fsync cycle (fast path for session adoption).
func (l *EventLog) AppendBatch(events []CanonicalEvent) ([]CanonicalEvent, error) {
	if len(events) == 0 {
		return nil, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	out := make([]CanonicalEvent, 0, len(events))
	lines := make([][]byte, 0, len(events))
	seq := l.nextSeq
	now := time.Now().UTC()
	for _, ev := range events {
		seq++
		ev.Seq = seq
		if ev.Timestamp.IsZero() {
			ev.Timestamp = now
		}
		line, err := json.Marshal(ev)
		if err != nil {
			return nil, fmt.Errorf("marshal event: %w", err)
		}
		out = append(out, ev)
		lines = append(lines, line)
	}

	f, err := l.ensureOpenLocked()
	if err != nil {
		return nil, err
	}
	bw := bufio.NewWriterSize(f, 64*1024)
	for _, line := range lines {
		if _, err := bw.Write(line); err != nil {
			return nil, fmt.Errorf("write eventlog: %w", err)
		}
		if err := bw.WriteByte('\n'); err != nil {
			return nil, fmt.Errorf("write eventlog newline: %w", err)
		}
	}
	if err := bw.Flush(); err != nil {
		return nil, fmt.Errorf("flush eventlog: %w", err)
	}
	l.nextSeq = seq
	for _, ev := range out {
		l.events = append(l.events, cloneEvent(ev))
	}
	if err := f.Sync(); err != nil {
		return out, fmt.Errorf("sync eventlog: %w", err)
	}
	l.lastSync = time.Now()
	return out, nil
}

// ReplaceImportedEvents atomically replaces all previously imported events (`SourceSurface` starting
// with "imported:") with the newly parsed imported events while preserving any subsequent Axon-native
// turns (e.g. web/feishu/tui messages). This makes re-adopting / syncing external sessions idempotent.
func (l *EventLog) ReplaceImportedEvents(imported []CanonicalEvent) ([]CanonicalEvent, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	var nativeTail []CanonicalEvent
	for _, ev := range l.events {
		if !strings.HasPrefix(ev.SourceSurface, "imported:") {
			nativeTail = append(nativeTail, cloneEvent(ev))
		}
	}

	combined := make([]CanonicalEvent, 0, len(imported)+len(nativeTail))
	now := time.Now().UTC()
	var seq uint64
	for _, ev := range imported {
		seq++
		ev.Seq = seq
		if ev.Timestamp.IsZero() {
			ev.Timestamp = now
		}
		combined = append(combined, cloneEvent(ev))
	}
	for _, ev := range nativeTail {
		seq++
		ev.Seq = seq
		combined = append(combined, ev)
	}

	if err := l.rewriteLocked(combined); err != nil {
		return nil, err
	}
	l.nextSeq = seq
	l.events = combined

	res := make([]CanonicalEvent, len(combined))
	for i, ev := range combined {
		res[i] = cloneEvent(ev)
	}
	return res, nil
}

// Replay returns all events with Seq > afterSeq directly from the in-memory cache (O(delta), zero disk reads).
func (l *EventLog) Replay(afterSeq uint64) ([]CanonicalEvent, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	n := len(l.events)
	if n == 0 || afterSeq >= l.events[n-1].Seq {
		return nil, nil
	}
	start := 0
	if afterSeq > 0 {
		lo, hi := 0, n
		for lo < hi {
			mid := lo + (hi-lo)/2
			if l.events[mid].Seq <= afterSeq {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		start = lo
	}
	if start >= n {
		return nil, nil
	}
	out := make([]CanonicalEvent, n-start)
	for i := start; i < n; i++ {
		out[i-start] = cloneEvent(l.events[i])
	}
	return out, nil
}

// UpdateEventContent edits the text/delta content of an existing user.message or worker.delta
// event in-place (preserving other payload fields like attachments), optionally collapsing
// trailing worker.delta events listed in mergeSeqs into the primary event.
func (l *EventLog) UpdateEventContent(seq uint64, mergeSeqs []uint64, newText string) (CanonicalEvent, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	dropSet := make(map[uint64]struct{}, len(mergeSeqs))
	for _, s := range mergeSeqs {
		if s != 0 && s != seq {
			dropSet[s] = struct{}{}
		}
	}

	var (
		updated      CanonicalEvent
		found        bool
		isWorkerEdit bool
	)
	for _, ev := range l.events {
		if ev.Seq == seq {
			found = true
			if ev.Type != EventUserMessage && ev.Type != EventWorkerDelta {
				return CanonicalEvent{}, fmt.Errorf("event seq %d of type %q is not editable", seq, ev.Type)
			}
			isWorkerEdit = ev.Type == EventWorkerDelta
			break
		}
	}
	if !found {
		return CanonicalEvent{}, fmt.Errorf("event seq %d not found", seq)
	}

	out := make([]CanonicalEvent, 0, len(l.events))
	for _, ev := range l.events {
		if isWorkerEdit && ev.Type == EventWorkerDelta {
			if _, drop := dropSet[ev.Seq]; drop {
				continue
			}
		}
		evCopy := cloneEvent(ev)
		if evCopy.Seq == seq {
			payload := map[string]any{}
			if len(evCopy.Payload) > 0 {
				_ = json.Unmarshal(evCopy.Payload, &payload)
			}
			if evCopy.Type == EventUserMessage {
				payload["text"] = newText
			} else {
				payload["delta"] = newText
			}
			payload["edited"] = true
			raw, err := json.Marshal(payload)
			if err != nil {
				return CanonicalEvent{}, fmt.Errorf("marshal edited payload: %w", err)
			}
			evCopy.Payload = raw
			updated = cloneEvent(evCopy)
		}
		out = append(out, evCopy)
	}

	if err := l.rewriteLocked(out); err != nil {
		return CanonicalEvent{}, err
	}
	l.events = out
	return updated, nil
}

func (l *EventLog) rewriteLocked(events []CanonicalEvent) error {
	tmpPath := l.path + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("open temp eventlog: %w", err)
	}
	bw := bufio.NewWriterSize(f, 64*1024)
	for _, ev := range events {
		line, err := json.Marshal(ev)
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmpPath)
			return fmt.Errorf("marshal event: %w", err)
		}
		if _, err := bw.Write(line); err != nil {
			_ = f.Close()
			_ = os.Remove(tmpPath)
			return fmt.Errorf("write temp eventlog: %w", err)
		}
		if err := bw.WriteByte('\n'); err != nil {
			_ = f.Close()
			_ = os.Remove(tmpPath)
			return fmt.Errorf("write temp eventlog newline: %w", err)
		}
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("flush temp eventlog: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("sync temp eventlog: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp eventlog: %w", err)
	}
	if err := os.Rename(tmpPath, l.path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("replace eventlog: %w", err)
	}
	if l.f != nil {
		_ = l.f.Close()
		l.f = nil
	}
	l.lastSync = time.Now()
	return nil
}

func (l *EventLog) readAllFromDiskLocked() ([]CanonicalEvent, error) {
	f, err := os.Open(l.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("open eventlog for replay: %w", err)
	}
	defer f.Close()

	var out []CanonicalEvent
	br := bufio.NewReaderSize(f, 64*1024)
	for {
		raw, readErr := br.ReadBytes('\n')
		if len(raw) > 0 {
			raw = bytes.TrimSpace(raw)
			if len(raw) > 0 {
				var ev CanonicalEvent
				if err := json.Unmarshal(raw, &ev); err != nil {
					return nil, fmt.Errorf("decode eventlog line: %w", err)
				}
				out = append(out, ev)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return nil, fmt.Errorf("read eventlog: %w", readErr)
		}
	}
	return out, nil
}
