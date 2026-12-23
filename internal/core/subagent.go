package core

import (
	"bufio"
	"container/list"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	DefaultNativeSubLogMaxBytes       int64 = 8 * 1024 * 1024 // 8 MB hard cap per native subagent log
	DefaultNativeSubLogMaxOpenHandles       = 32
	DefaultNativeSubLogPageLimit            = 100
	MaxNativeSubLogPageLimit                = 500
	nativeSubLogScannerMaxBytes             = 16 * 1024 * 1024
)

type SubagentKind string

const (
	SubagentKindManagedSession SubagentKind = "managed_session"
	SubagentKindNative         SubagentKind = "native"
)

// SubagentRunRef uniquely identifies a child agent run (managed child session or native engine subagent).
type SubagentRunRef struct {
	RunID           string       `json:"run_id"`
	ParentSessionID string       `json:"parent_session_id"`
	ParentRunID     string       `json:"parent_run_id,omitempty"`
	ParentCallID    string       `json:"parent_call_id,omitempty"`
	Kind            SubagentKind `json:"kind"`
	Engine          string       `json:"engine"`
	NativeID        string       `json:"native_id,omitempty"`
	ChildSessionID  string       `json:"child_session_id,omitempty"`
	DelegationID    string       `json:"delegation_id,omitempty"`
}

// SubagentLifecyclePayload is a self-contained timeline snapshot written to the parent session's events.jsonl.
// Any single latest snapshot contains enough fields for the UI to render a complete card without assembling diffs.
type SubagentLifecyclePayload struct {
	SubagentRunRef
	Revision   uint64    `json:"revision"`
	Model      string    `json:"model,omitempty"`
	Title      string    `json:"title,omitempty"`
	Task       string    `json:"task,omitempty"`
	Status     string    `json:"status"`
	LatestStep string    `json:"latest_step,omitempty"`
	StepCount  int       `json:"step_count,omitempty"`
	DetailSeq  uint64    `json:"detail_seq,omitempty"`
	Truncated  bool      `json:"truncated,omitempty"`
	DurationMs int64     `json:"duration_ms,omitempty"`
	Summary    string    `json:"summary,omitempty"`
	Error      string    `json:"error,omitempty"`
	Depth      int       `json:"depth,omitempty"`
	ReadOnly   bool      `json:"read_only,omitempty"`
	ObservedAt time.Time `json:"observed_at"`
}

// SubagentInnerEventPayload wraps one inner event emitted by a native engine subagent.
// These events are pre-routed to NativeSubLog and must never enter the parent session's events.jsonl or EventBus.
type SubagentInnerEventPayload struct {
	RunID     string          `json:"run_id"`
	NativeID  string          `json:"native_id,omitempty"`
	Engine    string          `json:"engine,omitempty"`
	InnerType EventType       `json:"inner_type"`
	Payload   json.RawMessage `json:"payload"`
}

// SubagentEventsPage is the unified paginated event response for both managed child sessions and native subagents.
type SubagentEventsPage struct {
	Events       []CanonicalEvent `json:"events"`
	NextAfterSeq uint64           `json:"next_after_seq"`
	LatestSeq    uint64           `json:"latest_seq"`
	HasMore      bool             `json:"has_more"`
	Truncated    bool             `json:"truncated"`
}

// WorkerSessionContext holds server-verified identity attached to a Worker MCP request via WorkerGrant.
type WorkerSessionContext struct {
	TokenID    string   `json:"token_id,omitempty"`
	SessionID  string   `json:"session_id"`
	Worker     string   `json:"worker"`
	Zone       string   `json:"zone"`
	TrustTier  string   `json:"trust_tier"` // "corp" | "personal" | ""
	Generation uint64   `json:"generation,omitempty"`
	Scopes     []string `json:"scopes,omitempty"`
}

// HasScope reports whether the worker grant authorizes the requested scope.
func (w WorkerSessionContext) HasScope(scope string) bool {
	if len(w.Scopes) == 0 {
		return true
	}
	for _, s := range w.Scopes {
		if s == scope || s == "*" {
			return true
		}
	}
	return false
}

// InvokeAgentReq is the shared MCP DTO for spawning a managed child agent session.
type InvokeAgentReq struct {
	Worker        string `json:"worker,omitempty"`
	Model         string `json:"model,omitempty"`
	ThinkingLevel string `json:"thinking,omitempty"`
	Preset        string `json:"preset,omitempty"`
	Workdir       string `json:"workdir,omitempty"`
	Task          string `json:"task"`
	RequestID     string `json:"request_id,omitempty"`
	Wait          bool   `json:"wait,omitempty"`
	TimeoutSec    int    `json:"timeout_sec,omitempty"`
}

// InvokeAgentResult is the shared MCP DTO returned when a managed child agent is invoked.
type InvokeAgentResult struct {
	RunID          string `json:"run_id"`
	DelegationID   string `json:"delegation_id"`
	ChildSessionID string `json:"child_session_id"`
	Status         string `json:"status"`
	Worker         string `json:"worker"`
	Model          string `json:"model,omitempty"`
	Preset         string `json:"preset,omitempty"`
	Summary        string `json:"summary,omitempty"`
	Error          string `json:"error,omitempty"`
	Warning        string `json:"warning,omitempty"`
	Recoverable    bool   `json:"recoverable,omitempty"`
	TimedOut       bool   `json:"timed_out,omitempty"`
	Redacted       bool   `json:"redacted,omitempty"`
}

// AgentStatusResult is the shared MCP DTO returned by axon_agent_status.
type AgentStatusResult struct {
	RunID          string   `json:"run_id"`
	DelegationID   string   `json:"delegation_id,omitempty"`
	ChildSessionID string   `json:"child_session_id"`
	Status         string   `json:"status"`
	Worker         string   `json:"worker,omitempty"`
	Model          string   `json:"model,omitempty"`
	Title          string   `json:"title,omitempty"`
	LatestStep     string   `json:"latest_step,omitempty"`
	RecentSteps    []string `json:"recent_steps,omitempty"`
	StepCount      int      `json:"step_count,omitempty"`
	DurationMs     int64    `json:"duration_ms,omitempty"`
	Summary        string   `json:"summary,omitempty"`
	Error          string   `json:"error,omitempty"`
	Redacted       bool     `json:"redacted,omitempty"`
}

// SendAgentReq is the shared MCP DTO for sending a follow-up message to a managed child agent.
type SendAgentReq struct {
	ChildSessionID string `json:"child_session_id"`
	Message        string `json:"message"`
	Wait           bool   `json:"wait,omitempty"`
	TimeoutSec     int    `json:"timeout_sec,omitempty"`
}

// SendAgentResult is the shared MCP DTO returned by axon_agent_send.
type SendAgentResult struct {
	RunID          string `json:"run_id"`
	DelegationID   string `json:"delegation_id,omitempty"`
	ChildSessionID string `json:"child_session_id"`
	Status         string `json:"status"`
	Queued         bool   `json:"queued,omitempty"`
	Summary        string `json:"summary,omitempty"`
	Error          string `json:"error,omitempty"`
	Recoverable    bool   `json:"recoverable,omitempty"`
	TimedOut       bool   `json:"timed_out,omitempty"`
	Redacted       bool   `json:"redacted,omitempty"`
}

// CancelAgentResult is the shared MCP DTO returned by axon_agent_cancel.
type CancelAgentResult struct {
	RunID          string `json:"run_id,omitempty"`
	DelegationID   string `json:"delegation_id,omitempty"`
	ChildSessionID string `json:"child_session_id"`
	Status         string `json:"status"`
	Cancelled      bool   `json:"cancelled"`
	Message        string `json:"message,omitempty"`
}

// ValidateSubagentRunID verifies that runID is a safe filename segment (alphanumeric, dash, underscore; 1..128 bytes).
func ValidateSubagentRunID(runID string) error {
	if len(runID) == 0 || len(runID) > 128 {
		return fmt.Errorf("invalid subagent run_id length: %d", len(runID))
	}
	for i := 0; i < len(runID); i++ {
		c := runID[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isAlpha && !isDigit && c != '-' && c != '_' {
			return fmt.Errorf("invalid character %q in subagent run_id %q", c, runID)
		}
	}
	return nil
}

// NativeSubLog is an append-only, bounded JSONL log for a single native subagent run.
// Unlike core.EventLog, it does NOT keep full event history in memory and stops appending
// once maxBytes is reached (never rewriting historical lines or resetting seq).
type NativeSubLog struct {
	mu        sync.Mutex
	path      string
	maxBytes  int64
	f         *os.File
	size      int64
	nextSeq   uint64
	truncated bool
	scanned   bool
}

// OpenNativeSubLog initializes a NativeSubLog at path with the given maxBytes cap (<=0 defaults to 8MB).
// The underlying file handle is opened lazily on Append and closed via Close().
func OpenNativeSubLog(path string, maxBytes int64) (*NativeSubLog, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultNativeSubLogMaxBytes
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create subagent log dir: %w", err)
	}
	l := &NativeSubLog{
		path:     path,
		maxBytes: maxBytes,
	}
	if err := l.recoverMetadataLocked(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *NativeSubLog) recoverMetadataLocked() error {
	if l.scanned {
		return nil
	}
	info, err := os.Stat(l.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			l.scanned = true
			return nil
		}
		return fmt.Errorf("stat subagent log: %w", err)
	}
	l.size = info.Size()
	if l.size >= l.maxBytes {
		l.truncated = true
	}
	f, err := os.Open(l.path)
	if err != nil {
		return fmt.Errorf("open subagent log for recovery: %w", err)
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), nativeSubLogScannerMaxBytes)
	var maxSeq uint64
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var header struct {
			Seq uint64 `json:"seq"`
		}
		if json.Unmarshal([]byte(line), &header) == nil && header.Seq > maxSeq {
			maxSeq = header.Seq
		}
	}
	l.nextSeq = maxSeq
	l.scanned = true
	return nil
}

// Append writes one event with an independent monotonic seq starting at 1.
// If the log has reached maxBytes, Append becomes a no-op and returns truncated=true
// without rewriting historical lines or resetting seq.
func (l *NativeSubLog) Append(ev CanonicalEvent) (CanonicalEvent, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if err := l.recoverMetadataLocked(); err != nil {
		return CanonicalEvent{}, l.truncated, err
	}
	if l.truncated || l.size >= l.maxBytes {
		l.truncated = true
		return CanonicalEvent{}, true, nil
	}

	ev.Seq = l.nextSeq + 1
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	line, err := json.Marshal(ev)
	if err != nil {
		return CanonicalEvent{}, l.truncated, fmt.Errorf("marshal subagent event: %w", err)
	}
	line = append(line, '\n')

	if l.size+int64(len(line)) > l.maxBytes {
		l.truncated = true
		return CanonicalEvent{}, true, nil
	}

	if l.f == nil {
		f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return CanonicalEvent{}, l.truncated, fmt.Errorf("open subagent log for append: %w", err)
		}
		l.f = f
	}
	n, err := l.f.Write(line)
	if err != nil {
		return CanonicalEvent{}, l.truncated, fmt.Errorf("write subagent log: %w", err)
	}
	l.size += int64(n)
	l.nextSeq = ev.Seq
	return ev, false, nil
}

// ReadPage reads up to limit events with seq > afterSeq directly from disk without caching
// the full log in memory. It always scans to EOF to report accurate latest_seq and has_more.
func (l *NativeSubLog) ReadPage(afterSeq uint64, limit int) (SubagentEventsPage, error) {
	if limit <= 0 {
		limit = DefaultNativeSubLogPageLimit
	}
	if limit > MaxNativeSubLogPageLimit {
		limit = MaxNativeSubLogPageLimit
	}

	l.mu.Lock()
	path := l.path
	maxBytes := l.maxBytes
	truncated := l.truncated
	l.mu.Unlock()

	page := SubagentEventsPage{
		Events:       []CanonicalEvent{},
		NextAfterSeq: afterSeq,
		Truncated:    truncated,
	}

	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return page, nil
		}
		return page, fmt.Errorf("stat subagent log: %w", err)
	}
	if info.Size() >= maxBytes {
		page.Truncated = true
	}

	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return page, nil
		}
		return page, fmt.Errorf("open subagent log: %w", err)
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), nativeSubLogScannerMaxBytes)
	for sc.Scan() {
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var ev CanonicalEvent
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			continue
		}
		if ev.Seq > page.LatestSeq {
			page.LatestSeq = ev.Seq
		}
		if ev.Seq <= afterSeq {
			continue
		}
		if len(page.Events) < limit {
			page.Events = append(page.Events, ev)
		} else {
			page.HasMore = true
		}
	}
	if err := sc.Err(); err != nil {
		return page, fmt.Errorf("scan subagent log: %w", err)
	}
	if len(page.Events) > 0 {
		page.NextAfterSeq = page.Events[len(page.Events)-1].Seq
	}
	return page, nil
}

// HasOpenHandle reports whether this log currently holds an open write file descriptor.
func (l *NativeSubLog) HasOpenHandle() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f != nil
}

// Close flushes and closes the underlying write file descriptor if open.
func (l *NativeSubLog) Close() error {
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

// NativeSubLogManager manages NativeSubLog instances under <sessionDir>/subagents/<run_id>.jsonl
// with a bounded LRU cache of open file handles (<= maxOpenHandles, default 32).
type NativeSubLogManager struct {
	mu             sync.Mutex
	maxBytes       int64
	maxOpenHandles int
	logs           map[string]*NativeSubLog
	openLRU        *list.List
	openElems      map[string]*list.Element
}

func NewNativeSubLogManager(maxBytes int64, maxOpenHandles int) *NativeSubLogManager {
	if maxBytes <= 0 {
		maxBytes = DefaultNativeSubLogMaxBytes
	}
	if maxOpenHandles <= 0 {
		maxOpenHandles = DefaultNativeSubLogMaxOpenHandles
	}
	return &NativeSubLogManager{
		maxBytes:       maxBytes,
		maxOpenHandles: maxOpenHandles,
		logs:           make(map[string]*NativeSubLog),
		openLRU:        list.New(),
		openElems:      make(map[string]*list.Element),
	}
}

func subagentLogPath(sessionDir, runID string) (string, error) {
	if err := ValidateSubagentRunID(runID); err != nil {
		return "", err
	}
	dir := strings.TrimSpace(sessionDir)
	if dir == "" {
		return "", fmt.Errorf("session directory must not be empty")
	}
	return filepath.Join(dir, "subagents", runID+".jsonl"), nil
}

func (m *NativeSubLogManager) getOrCreateLocked(path string) (*NativeSubLog, error) {
	if l, ok := m.logs[path]; ok {
		return l, nil
	}
	l, err := OpenNativeSubLog(path, m.maxBytes)
	if err != nil {
		return nil, err
	}
	m.logs[path] = l
	return l, nil
}

func (m *NativeSubLogManager) markHandleOpenLocked(path string) []*NativeSubLog {
	if el, ok := m.openElems[path]; ok {
		m.openLRU.MoveToFront(el)
		return nil
	}
	el := m.openLRU.PushFront(path)
	m.openElems[path] = el

	var evicted []*NativeSubLog
	for m.openLRU.Len() > m.maxOpenHandles {
		back := m.openLRU.Back()
		if back == nil {
			break
		}
		evictPath := back.Value.(string)
		m.openLRU.Remove(back)
		delete(m.openElems, evictPath)
		if l := m.logs[evictPath]; l != nil {
			evicted = append(evicted, l)
		}
	}
	return evicted
}

// Append appends an inner event to <sessionDir>/subagents/<run_id>.jsonl while maintaining the LRU handle bound.
func (m *NativeSubLogManager) Append(sessionDir, runID string, ev CanonicalEvent) (CanonicalEvent, bool, error) {
	path, err := subagentLogPath(sessionDir, runID)
	if err != nil {
		return CanonicalEvent{}, false, err
	}

	m.mu.Lock()
	l, err := m.getOrCreateLocked(path)
	m.mu.Unlock()
	if err != nil {
		return CanonicalEvent{}, false, err
	}

	persisted, truncated, err := l.Append(ev)
	if err != nil {
		return persisted, truncated, err
	}

	if l.HasOpenHandle() {
		m.mu.Lock()
		evicted := m.markHandleOpenLocked(path)
		m.mu.Unlock()
		for _, evLog := range evicted {
			_ = evLog.Close()
		}
	}
	return persisted, truncated, nil
}

// ReadPage reads a paginated window of events for runID without retaining an open write handle.
func (m *NativeSubLogManager) ReadPage(sessionDir, runID string, afterSeq uint64, limit int) (SubagentEventsPage, error) {
	path, err := subagentLogPath(sessionDir, runID)
	if err != nil {
		return SubagentEventsPage{Events: []CanonicalEvent{}, NextAfterSeq: afterSeq}, err
	}

	m.mu.Lock()
	l, ok := m.logs[path]
	maxBytes := m.maxBytes
	m.mu.Unlock()

	if !ok {
		l = &NativeSubLog{path: path, maxBytes: maxBytes}
	}
	return l.ReadPage(afterSeq, limit)
}

// ListRunIDs scans <sessionDir>/subagents/*.jsonl and returns valid run IDs sorted alphabetically.
func (m *NativeSubLogManager) ListRunIDs(sessionDir string) ([]string, error) {
	subDir := filepath.Join(strings.TrimSpace(sessionDir), "subagents")
	entries, err := os.ReadDir(subDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".jsonl") {
			continue
		}
		runID := strings.TrimSuffix(ent.Name(), ".jsonl")
		if ValidateSubagentRunID(runID) == nil {
			out = append(out, runID)
		}
	}
	sort.Strings(out)
	return out, nil
}

// OpenHandleCount returns the number of currently tracked open write handles (useful for diagnostics/tests).
func (m *NativeSubLogManager) OpenHandleCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for _, el := range m.openElems {
		path := el.Value.(string)
		if l := m.logs[path]; l != nil && l.HasOpenHandle() {
			count++
		}
	}
	return count
}

// CloseRun flushes and closes the handle for a specific run (and removes it from LRU tracking).
func (m *NativeSubLogManager) CloseRun(sessionDir, runID string) error {
	path, err := subagentLogPath(sessionDir, runID)
	if err != nil {
		return err
	}
	m.mu.Lock()
	l := m.logs[path]
	if el, ok := m.openElems[path]; ok {
		m.openLRU.Remove(el)
		delete(m.openElems, path)
	}
	m.mu.Unlock()
	if l != nil {
		return l.Close()
	}
	return nil
}

// CloseSession flushes and closes all open subagent handles belonging to sessionDir.
func (m *NativeSubLogManager) CloseSession(sessionDir string) error {
	prefix := filepath.Clean(filepath.Join(strings.TrimSpace(sessionDir), "subagents")) + string(filepath.Separator)
	m.mu.Lock()
	var toClose []*NativeSubLog
	for path, l := range m.logs {
		if strings.HasPrefix(path, prefix) {
			toClose = append(toClose, l)
			delete(m.logs, path)
			if el, ok := m.openElems[path]; ok {
				m.openLRU.Remove(el)
				delete(m.openElems, path)
			}
		}
	}
	m.mu.Unlock()
	var firstErr error
	for _, l := range toClose {
		if err := l.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// CloseAll flushes and closes all tracked subagent log handles.
func (m *NativeSubLogManager) CloseAll() error {
	m.mu.Lock()
	toClose := make([]*NativeSubLog, 0, len(m.logs))
	for _, l := range m.logs {
		toClose = append(toClose, l)
	}
	m.logs = make(map[string]*NativeSubLog)
	m.openLRU.Init()
	m.openElems = make(map[string]*list.Element)
	m.mu.Unlock()

	var firstErr error
	for _, l := range toClose {
		if err := l.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
