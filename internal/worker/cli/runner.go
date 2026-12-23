package cli

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

const (
	maxScannerLineBytes       = 16 * 1024 * 1024
	subagentLifecycleThrottle = 1500 * time.Millisecond
)

// TurnSpec describes how to spawn one streaming CLI turn and parse its NDJSON stdout lines.
type TurnSpec struct {
	Command     string
	Args        []string
	Stdin       string
	Workdir     string
	ExtraEnv    []string
	SetupBridge func() (extraEnv []string, extraFile *os.File, cleanup func(), reader func(emit func(core.CanonicalEvent)))
}

// LineParser converts one stdout JSONL line from a CLI worker into zero or more CanonicalEvents
// and optionally returns a newly discovered NativeSessionID.
type LineParser func(line []byte) (events []core.CanonicalEvent, nativeSessionID string)

type Driver interface {
	Name() string
	Capabilities() worker.WorkerCaps
	BuildTurn(req worker.StartWorkerReq, nativeSessionID, prompt string) TurnSpec
	ParseLine(line []byte) ([]core.CanonicalEvent, string)
	NativeResumeCommand(workdir, nativeSessionID string) (worker.NativeCommand, error)
}

// TurnParser is a per-turn stateful NDJSON line parser used by drivers that need
// turn-local correlation state without mutating a shared stateless Driver.
type TurnParser interface {
	ParseLine(line []byte) ([]core.CanonicalEvent, string)
}

// TurnParserFactory is an optional interface implemented by Drivers that allocate
// a fresh isolated TurnParser for each executed turn.
type TurnParserFactory interface {
	NewTurnParser() TurnParser
}

type CatalogDriver interface {
	ModelCatalog() core.WorkerModelCatalog
}

// QuotaDriver is an optional Driver extension for CLIs that expose subscription quota
// via official protocol RPCs (e.g. `codex app-server` `account/rateLimits/read`)
// or official CLI subcommands.
type QuotaDriver interface {
	FetchQuota(ctx context.Context, adapter *Adapter) (core.SubscriptionQuotaSnapshot, error)
}

type acpPreferenceDriver interface {
	ACPDriver
	PreferACP() bool
}

type streamPreferenceDriver interface {
	StreamDriver
	PreferStream() bool
}

// Adapter wraps a CLI Driver into a standard worker.WorkerAdapter + worker.NativeResumer.
type Adapter struct {
	driver      Driver
	oneShotOnly bool
	acpPool     *acpPool
	codexPool   *codexAppServerPool
}

func NewAdapter(driver Driver) *Adapter {
	a := &Adapter{driver: driver}
	if _, ok := driver.(ACPDriver); ok {
		a.acpPool = newACPPool(driver.Name())
	}
	if _, ok := driver.(CodexAppServerDriver); ok {
		a.codexPool = newCodexAppServerPool(driver.Name())
	}
	return a
}

// NewTurnAdapter creates an Adapter that always executes one-shot CLI turns (turnHandle) without
// spawning long-lived shared daemons, suitable for stateless per-turn transports like nodemesh.
func NewTurnAdapter(driver Driver) *Adapter {
	return &Adapter{driver: driver, oneShotOnly: true}
}

func (a *Adapter) Name() string { return a.driver.Name() }

func (a *Adapter) Capabilities() worker.WorkerCaps { return a.driver.Capabilities() }

func (a *Adapter) NativeResumeCommand(workdir, nativeSessionID string) (worker.NativeCommand, error) {
	return a.driver.NativeResumeCommand(workdir, nativeSessionID)
}

func (a *Adapter) ModelCatalog() core.WorkerModelCatalog {
	if cd, ok := a.driver.(CatalogDriver); ok {
		return cd.ModelCatalog()
	}
	return core.WorkerModelCatalog{}
}

// FetchQuota queries subscription quota / rate-limit windows when the underlying driver supports it.
func (a *Adapter) FetchQuota(ctx context.Context) (core.SubscriptionQuotaSnapshot, error) {
	if qd, ok := a.driver.(QuotaDriver); ok {
		return qd.FetchQuota(ctx, a)
	}
	return core.SubscriptionQuotaSnapshot{
		Adapter:   a.driver.Name(),
		Available: false,
		FetchedAt: time.Now().UTC(),
		Error:     "subscription quota is not supported by this adapter",
	}, fmt.Errorf("adapter %q does not support subscription quota", a.driver.Name())
}

// Close shuts down any shared persistent worker daemons owned by this adapter (e.g. `gemini --acp`, `codex app-server`).
func (a *Adapter) Close() error {
	if a.acpPool != nil {
		_ = a.acpPool.Close()
	}
	if a.codexPool != nil {
		_ = a.codexPool.Close()
	}
	return nil
}

func (a *Adapter) Start(_ context.Context, req worker.StartWorkerReq) (worker.WorkerHandle, error) {
	if !a.oneShotOnly {
		if ad, ok := a.driver.(ACPDriver); ok {
			useACP := true
			if pref, ok := a.driver.(acpPreferenceDriver); ok {
				useACP = pref.PreferACP()
			}
			if useACP {
				return newACPHandle(ad, a.acpPool, req), nil
			}
		}
		if cd, ok := a.driver.(CodexAppServerDriver); ok && cd.PreferAppServer() {
			return newCodexAppServerHandle(cd, a.codexPool, req), nil
		}
		if sd, ok := a.driver.(StreamDriver); ok {
			useStream := true
			if pref, ok := a.driver.(streamPreferenceDriver); ok {
				useStream = pref.PreferStream()
			}
			if useStream {
				return newStreamHandle(sd, req), nil
			}
		}
	}
	return &turnHandle{
		driver:        a.driver,
		req:           req,
		stallInterval: configuredStallNoticeInterval(),
		nativeID:      req.NativeSessionID,
		handoff:       req.HandoffContext,
		closedCh:      make(chan struct{}),
		events:        make(chan core.CanonicalEvent, 512),
		promptSem:     make(chan struct{}, 1),
	}, nil
}

type turnHandle struct {
	driver        Driver
	req           worker.StartWorkerReq
	stallInterval time.Duration

	mu           sync.Mutex
	closed       bool
	closedCh     chan struct{}
	nativeID     string
	handoff      string
	activeCancel context.CancelFunc

	promptSem chan struct{}
	events    chan core.CanonicalEvent
	wg        sync.WaitGroup
}

func (h *turnHandle) Prompt(ctx context.Context, input worker.PromptInput) error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return fmt.Errorf("worker %q is closed", h.driver.Name())
	}
	promptText := input.Text
	if h.handoff != "" {
		promptText = h.handoff + "\n\n---\nUser request:\n" + input.Text
		h.handoff = ""
	}
	h.wg.Add(1)
	h.mu.Unlock()

	// Run turn asynchronously so Prompt returns immediately and events stream live to all surfaces.
	attachments := append([]core.Attachment(nil), input.Attachments...)
	go func() {
		defer h.wg.Done()
		h.promptSem <- struct{}{}
		defer func() { <-h.promptSem }()

		h.executeTurn(promptText, attachments)
	}()
	return nil
}

func (h *turnHandle) executeTurn(promptText string, attachments []core.Attachment) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	turnCtx, cancel := context.WithCancel(context.Background())
	h.activeCancel = cancel
	nativeID := h.nativeID
	h.mu.Unlock()

	defer func() {
		cancel()
		h.mu.Lock()
		h.activeCancel = nil
		h.mu.Unlock()
	}()

	reqCopy := h.req
	for _, att := range attachments {
		if att.Kind == "image" && strings.TrimSpace(att.Path) != "" {
			reqCopy.TurnImagePaths = append(reqCopy.TurnImagePaths, att.Path)
		}
	}
	spec := h.driver.BuildTurn(reqCopy, nativeID, promptText)
	var (
		bridgeEnv     []string
		bridgeFile    *os.File
		bridgeCleanup func()
		bridgeReader  func(emit func(core.CanonicalEvent))
	)
	if spec.SetupBridge != nil {
		bridgeEnv, bridgeFile, bridgeCleanup, bridgeReader = spec.SetupBridge()
		if bridgeCleanup != nil {
			defer bridgeCleanup()
		}
	}
	cmd := exec.CommandContext(turnCtx, spec.Command, spec.Args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
	if spec.Workdir != "" {
		cmd.Dir = spec.Workdir
	}
	if env := buildCommandEnv(spec.Command, reqCopy.ExtraEnv, spec.ExtraEnv, bridgeEnv); env != nil {
		cmd.Env = env
	}
	if bridgeFile != nil {
		cmd.ExtraFiles = append(cmd.ExtraFiles, bridgeFile)
	}
	if spec.Stdin != "" {
		cmd.Stdin = strings.NewReader(spec.Stdin)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		h.emitTerminalNotice(fmt.Sprintf("stdout pipe error: %v", err), "failed")
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		h.emitTerminalNotice(fmt.Sprintf("stderr pipe error: %v", err), "failed")
		return
	}

	if err := cmd.Start(); err != nil {
		h.emitTerminalNotice(fmt.Sprintf("failed to start %s: %v", spec.Command, err), "failed")
		return
	}
	if bridgeFile != nil {
		_ = bridgeFile.Close()
		bridgeFile = nil
	}

	var stderrBuf strings.Builder
	var errWg sync.WaitGroup
	errWg.Add(1)
	go func() {
		defer errWg.Done()
		raw, _ := io.ReadAll(io.LimitReader(stderr, 16*1024))
		stderrBuf.Write(raw)
		_, _ = io.Copy(io.Discard, stderr)
	}()

	emittedCompletion := false
	emittedError := false
	emittedInterrupted := false
	var deferredTerminal *core.CanonicalEvent
	pendingErr := ""
	var lastEventUnixNs atomic.Int64
	lastEventUnixNs.Store(time.Now().UnixNano())

	var bridgeWg sync.WaitGroup
	if bridgeReader != nil {
		bridgeWg.Add(1)
		go func() {
			defer bridgeWg.Done()
			bridgeReader(func(ev core.CanonicalEvent) {
				lastEventUnixNs.Store(time.Now().UnixNano())
				h.emit(ev)
			})
		}()
	}
	waitBridge := func() {
		if bridgeReader == nil {
			return
		}
		done := make(chan struct{})
		go func() {
			bridgeWg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			if bridgeCleanup != nil {
				bridgeCleanup()
			}
			<-done
		}
	}
	heartbeatStop := make(chan struct{})
	heartbeatDone := make(chan struct{})
	var stopHeartbeatOnce sync.Once
	stopHeartbeat := func() {
		stopHeartbeatOnce.Do(func() { close(heartbeatStop) })
		<-heartbeatDone
	}
	if h.stallInterval > 0 {
		interval := h.stallInterval
		go func() {
			defer close(heartbeatDone)
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-heartbeatStop:
					return
				case <-turnCtx.Done():
					return
				case <-h.closedCh:
					return
				case <-ticker.C:
					silent := time.Since(time.Unix(0, lastEventUnixNs.Load()))
					if silent >= interval {
						h.emitNotice(fmt.Sprintf("后台仍在运行（已静默 %ds 无新事件；可能在执行耗时命令或等待子任务，可稍候或发送 /stop 中断）", int(silent.Seconds())))
					}
				}
			}
		}()
	} else {
		close(heartbeatDone)
	}
	defer stopHeartbeat()

	var lineParser TurnParser
	if factory, ok := h.driver.(TurnParserFactory); ok {
		lineParser = factory.NewTurnParser()
	}

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), maxScannerLineBytes)
	for scanner.Scan() {
		line := bytesTrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		lastEventUnixNs.Store(time.Now().UnixNano())
		var (
			events       []core.CanonicalEvent
			discoveredID string
		)
		if lineParser != nil {
			events, discoveredID = lineParser.ParseLine(line)
		} else {
			events, discoveredID = h.driver.ParseLine(line)
		}
		if discoveredID != "" {
			h.setNativeID(discoveredID)
		}
		for _, ev := range events {
			if ev.Type == core.EventWorkerDelta || ev.Type == core.EventWorkerToolCall {
				pendingErr = ""
			}
			if ev.Type == core.EventSystemNotice {
				if pErr := extractPendingNoticeError(ev.Payload); pErr != "" {
					pendingErr = pErr
					continue
				}
				outcome := classifyNoticeOutcome(ev.Payload)
				switch outcome {
				case "failed":
					stopHeartbeat()
					emittedError = true
					ev.Payload = withNoticeOutcome(ev.Payload, "failed")
					if bridgeReader != nil {
						evCopy := ev
						deferredTerminal = &evCopy
					} else {
						h.emitGuaranteed(ev)
					}
					continue
				case "completed":
					if emittedError {
						continue
					}
					stopHeartbeat()
					if pendingErr != "" {
						emittedError = true
						ev.Payload = marshalPayload(map[string]string{
							"message": pendingErr,
							"outcome": "failed",
						})
						if bridgeReader != nil {
							evCopy := ev
							deferredTerminal = &evCopy
						} else {
							h.emitGuaranteed(ev)
						}
						continue
					}
					emittedCompletion = true
					ev.Payload = withNoticeOutcome(ev.Payload, "completed")
					if bridgeReader != nil {
						evCopy := ev
						deferredTerminal = &evCopy
					} else {
						h.emitGuaranteed(ev)
					}
					continue
				case "interrupted":
					stopHeartbeat()
					emittedInterrupted = true
					ev.Payload = withNoticeOutcome(ev.Payload, "interrupted")
					if bridgeReader != nil {
						evCopy := ev
						deferredTerminal = &evCopy
					} else {
						h.emitGuaranteed(ev)
					}
					continue
				}
			}
			h.emit(ev)
		}
	}
	stopHeartbeat()
	if err := scanner.Err(); err != nil && turnCtx.Err() == nil {
		h.emitNotice(fmt.Sprintf("stream read error: %v", err))
	}

	errWg.Wait()
	waitErr := cmd.Wait()
	waitBridge()
	if waitErr != nil {
		if turnCtx.Err() != nil {
			h.emitTerminalNotice("turn interrupted", "interrupted")
			return
		}
		if deferredTerminal != nil && emittedError {
			h.emitGuaranteed(*deferredTerminal)
			return
		}
		errMsg := strings.TrimSpace(stderrBuf.String())
		if errMsg != "" {
			h.emitTerminalNotice(fmt.Sprintf("%s exited with error (%v): %s", h.driver.Name(), waitErr, truncateMsg(errMsg, 400)), "failed")
		} else {
			h.emitTerminalNotice(fmt.Sprintf("%s exited with error: %v", h.driver.Name(), waitErr), "failed")
		}
		return
	}
	if deferredTerminal != nil {
		h.emitGuaranteed(*deferredTerminal)
		return
	}
	if !emittedCompletion && !emittedError && !emittedInterrupted {
		h.emitTerminalNotice("turn completed", "completed")
	}
}

func (h *turnHandle) setNativeID(id string) {
	h.mu.Lock()
	changed := id != "" && id != h.nativeID
	if changed {
		h.nativeID = id
	}
	cb := h.req.OnNativeSessionID
	h.mu.Unlock()

	if changed && cb != nil {
		cb(id)
	}
}

func (h *turnHandle) emit(ev core.CanonicalEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	ev.SessionID = h.req.SessionID
	ev.Worker = h.driver.Name()
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	ev = enrichSubagentLifecycleSessionID(ev, h.req.SessionID)
	select {
	case h.events <- ev:
	default:
	}
}

func (h *turnHandle) emitGuaranteed(ev core.CanonicalEvent) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	ev.SessionID = h.req.SessionID
	ev.Worker = h.driver.Name()
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	h.mu.Unlock()

	select {
	case h.events <- ev:
	case <-h.closedCh:
	}
}

func (h *turnHandle) emitNotice(msg string) {
	payload, _ := json.Marshal(map[string]string{"message": msg})
	h.emit(core.CanonicalEvent{
		Type:    core.EventSystemNotice,
		Payload: payload,
	})
}

func (h *turnHandle) emitTerminalNotice(msg, outcome string) {
	payload, _ := json.Marshal(map[string]string{
		"message": msg,
		"outcome": outcome,
	})
	h.emitGuaranteed(core.CanonicalEvent{
		Type:    core.EventSystemNotice,
		Payload: payload,
	})
}

func extractPendingNoticeError(payload json.RawMessage) string {
	var parsed struct {
		PendingError string `json:"pending_error"`
	}
	if json.Unmarshal(payload, &parsed) == nil {
		return strings.TrimSpace(parsed.PendingError)
	}
	return ""
}

func classifyNoticeOutcome(payload json.RawMessage) string {
	var parsed struct {
		Outcome string `json:"outcome"`
		Message string `json:"message"`
	}
	if json.Unmarshal(payload, &parsed) == nil {
		switch strings.ToLower(strings.TrimSpace(parsed.Outcome)) {
		case "completed", "interrupted", "failed":
			return strings.ToLower(strings.TrimSpace(parsed.Outcome))
		}
	}
	pl := string(payload)
	if strings.Contains(pl, "failed") || strings.Contains(pl, "exited with error") || strings.Contains(pl, "MISSING_CREDENTIAL") {
		return "failed"
	}
	if strings.Contains(pl, "turn interrupted") {
		return "interrupted"
	}
	if strings.Contains(pl, "turn completed") {
		return "completed"
	}
	return ""
}

func withNoticeOutcome(payload json.RawMessage, outcome string) json.RawMessage {
	if outcome == "" {
		return payload
	}
	obj := map[string]any{}
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &obj); err != nil {
			return payload
		}
	}
	if existing, _ := obj["outcome"].(string); strings.TrimSpace(existing) == "" {
		obj["outcome"] = outcome
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return payload
	}
	return raw
}

func (h *turnHandle) RespondApproval(_ context.Context, _ string, _ core.ApprovalDecision) error {
	return fmt.Errorf("worker %q does not support interactive approval in headless mode", h.driver.Name())
}

func (h *turnHandle) Cancel(_ context.Context) error {
	h.mu.Lock()
	cancel := h.activeCancel
	h.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (h *turnHandle) NativeSessionID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.nativeID
}

func (h *turnHandle) Events() <-chan core.CanonicalEvent { return h.events }

func (h *turnHandle) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	close(h.closedCh)
	cancel := h.activeCancel
	h.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	h.wg.Wait()
	close(h.events)
	return nil
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

func truncateMsg(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}

func marshalPayload(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

var nativeSubagentRunSeq atomic.Uint64

// newNativeSubagentRunID generates a collision-free, path-safe RunID accepted by core.ValidateSubagentRunID.
func newNativeSubagentRunID(engine string) string {
	var clean strings.Builder
	for i := 0; i < len(engine) && clean.Len() < 16; i++ {
		c := engine[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			clean.WriteByte(c)
		}
	}
	prefix := clean.String()
	if prefix == "" {
		prefix = "native"
	}
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return "sub_" + prefix + "_" + hex.EncodeToString(buf[:])
	}
	seq := nativeSubagentRunSeq.Add(1)
	return fmt.Sprintf("sub_%s_%d_%d", prefix, time.Now().UnixNano(), seq)
}

func isTerminalSubagentStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "failed", "cancelled":
		return true
	default:
		return false
	}
}

func parseEnvBool(key string) (bool, bool) {
	v, ok := os.LookupEnv(key)
	if !ok {
		return false, false
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	default:
		return false, false
	}
}

func enrichSubagentLifecycleSessionID(ev core.CanonicalEvent, sessionID string) core.CanonicalEvent {
	if ev.Type != core.EventSubagentLifecycle || sessionID == "" || len(ev.Payload) == 0 {
		return ev
	}
	var snap core.SubagentLifecyclePayload
	if err := json.Unmarshal(ev.Payload, &snap); err != nil {
		return ev
	}
	if snap.ParentSessionID != "" {
		return ev
	}
	snap.ParentSessionID = sessionID
	ev.Payload = marshalPayload(snap)
	return ev
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func resolveExistingDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return ""
	}
	return dir
}
