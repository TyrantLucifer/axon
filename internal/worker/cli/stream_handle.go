package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

const (
	defaultStallNoticeInterval = 90 * time.Second
	defaultStreamIdleTimeout   = 10 * time.Minute
)

func configuredStallNoticeInterval() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("AXON_CLI_STALL_NOTICE_SEC")); raw != "" {
		if sec, err := strconv.Atoi(raw); err == nil {
			if sec <= 0 {
				return 0
			}
			return time.Duration(sec) * time.Second
		}
	}
	return defaultStallNoticeInterval
}

func configuredStreamIdleTimeout() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("AXON_STREAM_IDLE_SEC")); raw != "" {
		if sec, err := strconv.Atoi(raw); err == nil {
			if sec <= 0 {
				return 0
			}
			return time.Duration(sec) * time.Second
		}
	}
	return defaultStreamIdleTimeout
}

// StreamDriver is an optional Driver extension for CLIs that support a single persistent
// bidirectional NDJSON process across multiple turns (e.g. `pi --mode rpc`).
// Keeping one process alive across turns eliminates per-turn server restarts, avoids killing
// background tasks/subagents between turns, and removes per-turn cold-start latency.
type StreamDriver interface {
	Driver
	BuildStreamSession(req worker.StartWorkerReq, nativeSessionID string) TurnSpec
	EncodeStreamPrompt(prompt string, req worker.StartWorkerReq) ([]byte, error)
}

// StreamReplyDriver is an optional StreamDriver extension for protocols that may send
// interactive server-to-client requests over stdout (e.g. Pi RPC `extension_ui_request`)
// requiring an immediate stdin reply to avoid stalling.
type StreamReplyDriver interface {
	StreamDriver
	BuildStreamControlReply(line []byte) []byte
}

type streamProc struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	writeMu   sync.Mutex
	pid       int
	doneCh    chan struct{}
	stderrBuf strings.Builder
	exitMsg   string
	errMu     sync.Mutex
}

func (p *streamProc) setExitSummary(msg string) {
	p.errMu.Lock()
	p.exitMsg = msg
	p.errMu.Unlock()
}

func (p *streamProc) exitSummary(driverName string) string {
	p.errMu.Lock()
	msg := p.exitMsg
	p.errMu.Unlock()
	if msg != "" {
		return msg
	}
	return fmt.Sprintf("%s stream exited unexpectedly without terminal result", driverName)
}

func (p *streamProc) writePayload(payload []byte) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, err := p.stdin.Write(payload)
	return err
}

func (p *streamProc) killGroup() {
	if p == nil || p.pid <= 0 {
		return
	}
	_ = syscall.Kill(-p.pid, syscall.SIGKILL)
}

func (p *streamProc) stderrSummary() string {
	if p == nil {
		return ""
	}
	p.errMu.Lock()
	defer p.errMu.Unlock()
	return strings.TrimSpace(p.stderrBuf.String())
}

// streamHandle implements worker.WorkerHandle backed by a persistent bidirectional NDJSON CLI process.
type streamHandle struct {
	driver        StreamDriver
	req           worker.StartWorkerReq
	stallInterval time.Duration
	idleTimeout   time.Duration

	mu             sync.Mutex
	closed         bool
	closedCh       chan struct{}
	nativeID       string
	handoff        string
	proc           *streamProc
	idleTimer      *time.Timer
	nextTurnSeq    uint64
	completedSeq   uint64
	cancelledSeq   uint64
	turnActive     bool
	turnRetryable  bool
	turnCancelled  bool
	turnEmitted    bool
	turnPendingErr string
	turnDone       chan struct{}

	lastEventUnixNs atomic.Int64
	promptSem       chan struct{}
	events          chan core.CanonicalEvent
	wg              sync.WaitGroup
}

func newStreamHandle(driver StreamDriver, req worker.StartWorkerReq) *streamHandle {
	return &streamHandle{
		driver:        driver,
		req:           req,
		stallInterval: configuredStallNoticeInterval(),
		idleTimeout:   configuredStreamIdleTimeout(),
		nativeID:      req.NativeSessionID,
		handoff:       req.HandoffContext,
		closedCh:      make(chan struct{}),
		events:        make(chan core.CanonicalEvent, 512),
		promptSem:     make(chan struct{}, 1),
	}
}

func (h *streamHandle) Prompt(_ context.Context, input worker.PromptInput) error {
	h.mu.Lock()
	if h.idleTimer != nil {
		h.idleTimer.Stop()
		h.idleTimer = nil
	}
	if h.closed {
		h.mu.Unlock()
		return fmt.Errorf("worker %q is closed", h.driver.Name())
	}
	promptText := input.Text
	if h.handoff != "" {
		promptText = h.handoff + "\n\n---\nUser request:\n" + input.Text
		h.handoff = ""
	}
	h.nextTurnSeq++
	seq := h.nextTurnSeq
	h.wg.Add(1)
	h.mu.Unlock()

	attachments := append([]core.Attachment(nil), input.Attachments...)
	go func() {
		defer h.wg.Done()
		select {
		case h.promptSem <- struct{}{}:
		case <-h.closedCh:
			return
		}
		defer func() { <-h.promptSem }()

		h.executeStreamTurn(seq, promptText, attachments)
	}()
	return nil
}

func (h *streamHandle) executeStreamTurn(seq uint64, promptText string, attachments []core.Attachment) {
	defer func() {
		h.mu.Lock()
		if seq > h.completedSeq {
			h.completedSeq = seq
		}
		h.armIdleReaperLocked()
		h.mu.Unlock()
	}()

	reqCopy := h.req
	for _, att := range attachments {
		if att.Kind == "image" && strings.TrimSpace(att.Path) != "" {
			reqCopy.TurnImagePaths = append(reqCopy.TurnImagePaths, att.Path)
		}
	}

	payload, err := h.driver.EncodeStreamPrompt(promptText, reqCopy)
	if err != nil {
		h.emitTerminalNotice(fmt.Sprintf("encode stream prompt: %v", err), "failed")
		return
	}
	if len(payload) == 0 || payload[len(payload)-1] != '\n' {
		payload = append(payload, '\n')
	}

	h.mu.Lock()
	if h.idleTimer != nil {
		h.idleTimer.Stop()
		h.idleTimer = nil
	}
	if h.closed {
		h.mu.Unlock()
		return
	}
	if seq <= h.cancelledSeq {
		h.mu.Unlock()
		h.emitTerminalNotice("turn interrupted", "interrupted")
		return
	}

	proc, err := h.ensureProcessLocked(reqCopy)
	if err != nil {
		h.mu.Unlock()
		h.emitTerminalNotice(fmt.Sprintf("failed to start %s stream session: %v", h.driver.Name(), err), "failed")
		return
	}
	turnDone := make(chan struct{})
	h.turnActive = true
	h.turnRetryable = true
	h.turnCancelled = false
	h.turnEmitted = false
	h.turnPendingErr = ""
	h.turnDone = turnDone
	h.lastEventUnixNs.Store(time.Now().UnixNano())
	h.mu.Unlock()

	if wErr := proc.writePayload(payload); wErr != nil {
		// Wait for the stale/broken process to exit cleanly before deciding whether to retry once.
		proc.killGroup()
		<-proc.doneCh

		h.mu.Lock()
		h.turnRetryable = false
		if h.closed {
			h.finishTurnLocked()
			h.mu.Unlock()
			return
		}
		if h.turnCancelled || seq <= h.cancelledSeq {
			already := h.turnEmitted
			h.turnEmitted = true
			h.finishTurnLocked()
			h.mu.Unlock()
			if !already {
				h.emitTerminalNotice("turn interrupted", "interrupted")
			}
			return
		}
		if h.proc == proc {
			h.proc = nil
		}
		proc2, rErr := h.ensureProcessLocked(reqCopy)
		if rErr != nil {
			h.turnEmitted = true
			h.finishTurnLocked()
			h.mu.Unlock()
			h.emitTerminalNotice(fmt.Sprintf("failed to restart %s stream session: %v", h.driver.Name(), rErr), "failed")
			return
		}
		h.lastEventUnixNs.Store(time.Now().UnixNano())
		h.mu.Unlock()

		if wErr2 := proc2.writePayload(payload); wErr2 != nil {
			proc2.killGroup()
			<-proc2.doneCh
			h.mu.Lock()
			already := h.turnEmitted
			cancelled := h.turnCancelled || seq <= h.cancelledSeq
			h.turnEmitted = true
			h.finishTurnLocked()
			h.mu.Unlock()
			if !already {
				if cancelled {
					h.emitTerminalNotice("turn interrupted", "interrupted")
				} else {
					h.emitTerminalNotice(fmt.Sprintf("write %s stream stdin failed: %v", h.driver.Name(), wErr2), "failed")
				}
			}
			return
		}
	} else {
		h.mu.Lock()
		h.turnRetryable = false
		exitedDuringWrite := h.proc != proc && h.turnActive && !h.turnEmitted && !h.closed
		wasCancelled := h.turnCancelled || seq <= h.cancelledSeq
		if exitedDuringWrite {
			h.turnEmitted = true
			h.finishTurnLocked()
		}
		h.mu.Unlock()
		if exitedDuringWrite {
			if wasCancelled {
				h.emitTerminalNotice("turn interrupted", "interrupted")
			} else {
				h.emitTerminalNotice(proc.exitSummary(h.driver.Name()), "failed")
			}
			return
		}
	}

	stopHeartbeat := h.startStallHeartbeat(turnDone)
	defer stopHeartbeat()

	select {
	case <-turnDone:
	case <-h.closedCh:
	}
}

func (h *streamHandle) startStallHeartbeat(done <-chan struct{}) func() {
	interval := h.stallInterval
	if interval <= 0 {
		return func() {}
	}
	stopCh := make(chan struct{})
	exited := make(chan struct{})
	var once sync.Once
	go func() {
		defer close(exited)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-stopCh:
				return
			case <-h.closedCh:
				return
			case <-ticker.C:
				last := time.Unix(0, h.lastEventUnixNs.Load())
				silent := time.Since(last)
				if silent >= interval {
					h.mu.Lock()
					active := h.turnActive && !h.turnEmitted && !h.closed
					h.mu.Unlock()
					if active {
						h.emitNotice(fmt.Sprintf("后台仍在运行（已静默 %ds 无新事件；可能在执行耗时命令或等待子任务，可稍候或发送 /stop 中断）", int(silent.Seconds())))
					}
				}
			}
		}
	}()
	return func() {
		once.Do(func() { close(stopCh) })
		<-exited
	}
}

func (h *streamHandle) ensureProcessLocked(reqCopy worker.StartWorkerReq) (*streamProc, error) {
	if h.proc != nil {
		select {
		case <-h.proc.doneCh:
			h.proc = nil
		default:
			return h.proc, nil
		}
	}

	spec := h.driver.BuildStreamSession(reqCopy, h.nativeID)
	cmd := exec.Command(spec.Command, spec.Args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if spec.Workdir != "" {
		cmd.Dir = spec.Workdir
	}
	if env := buildCommandEnv(spec.Command, reqCopy.ExtraEnv, spec.ExtraEnv); env != nil {
		cmd.Env = env
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, err
	}

	proc := &streamProc{
		cmd:    cmd,
		stdin:  stdin,
		pid:    cmd.Process.Pid,
		doneCh: make(chan struct{}),
	}
	h.proc = proc
	h.wg.Add(1)
	go h.readLoop(proc, stdout, stderr)
	return proc, nil
}

func (h *streamHandle) readLoop(proc *streamProc, stdout, stderr io.ReadCloser) {
	defer h.wg.Done()
	defer close(proc.doneCh)

	var errWg sync.WaitGroup
	errWg.Add(1)
	go func() {
		defer errWg.Done()
		raw, _ := io.ReadAll(io.LimitReader(stderr, 16*1024))
		proc.errMu.Lock()
		proc.stderrBuf.Write(raw)
		proc.errMu.Unlock()
		_, _ = io.Copy(io.Discard, stderr)
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), maxScannerLineBytes)
	for scanner.Scan() {
		line := bytesTrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		h.lastEventUnixNs.Store(time.Now().UnixNano())
		if rd, ok := h.driver.(StreamReplyDriver); ok {
			if reply := rd.BuildStreamControlReply(line); len(reply) > 0 {
				if reply[len(reply)-1] != '\n' {
					reply = append(reply, '\n')
				}
				go func(p *streamProc, data []byte) {
					_ = p.writePayload(data)
				}(proc, reply)
			}
		}
		events, discoveredID := h.driver.ParseLine(line)
		if discoveredID != "" {
			h.setNativeID(discoveredID)
		}
		for _, ev := range events {
			if ev.Type == core.EventWorkerDelta || ev.Type == core.EventWorkerToolCall {
				// Any forward progress after a transient error clears pending failure state.
				h.mu.Lock()
				if h.proc == proc {
					h.turnPendingErr = ""
				}
				h.mu.Unlock()
			}
			if ev.Type == core.EventSystemNotice {
				if pendErr := extractPendingNoticeError(ev.Payload); pendErr != "" {
					h.mu.Lock()
					if h.proc == proc {
						h.turnPendingErr = pendErr
					}
					h.mu.Unlock()
					continue
				}
				outcome := classifyNoticeOutcome(ev.Payload)
				switch outcome {
				case "failed", "completed", "interrupted":
					h.mu.Lock()
					if h.proc != proc {
						h.mu.Unlock()
						continue
					}
					if outcome == "completed" && h.turnPendingErr != "" {
						outcome = "failed"
						ev.Payload = marshalPayload(map[string]string{
							"message": h.turnPendingErr,
							"outcome": "failed",
						})
					}
					if h.turnCancelled && outcome != "interrupted" {
						h.mu.Unlock()
						continue
					}
					alreadyEmitted := h.turnEmitted
					h.turnEmitted = true
					h.finishTurnLocked()
					h.mu.Unlock()
					if !alreadyEmitted {
						ev.Payload = withNoticeOutcome(ev.Payload, outcome)
						h.emitGuaranteed(ev)
					}
					continue
				}
			}
			h.emit(ev)
		}
	}
	scanErr := scanner.Err()
	if scanErr != nil {
		// Prevent persistent child from hanging on stdout/stderr pipes after scanner failure (e.g. >16MiB line).
		_ = proc.stdin.Close()
		proc.killGroup()
	}

	errWg.Wait()
	waitErr := proc.cmd.Wait()

	var exitMsg string
	switch {
	case scanErr != nil:
		exitMsg = fmt.Sprintf("%s stream read error: %v", h.driver.Name(), scanErr)
	case waitErr != nil:
		errMsg := proc.stderrSummary()
		if errMsg != "" {
			exitMsg = fmt.Sprintf("%s exited with error (%v): %s", h.driver.Name(), waitErr, truncateMsg(errMsg, 400))
		} else {
			exitMsg = fmt.Sprintf("%s exited with error: %v", h.driver.Name(), waitErr)
		}
	default:
		exitMsg = fmt.Sprintf("%s stream exited unexpectedly without terminal result", h.driver.Name())
	}
	proc.setExitSummary(exitMsg)

	h.mu.Lock()
	if h.proc != proc {
		// Stale/reaped process exiting after replacement already started: never touch replacement turn state.
		h.mu.Unlock()
		return
	}
	h.proc = nil
	wasRetryable := h.turnRetryable
	wasActive := h.turnActive
	wasCancelled := h.turnCancelled
	alreadyEmitted := h.turnEmitted
	closed := h.closed
	if wasActive && !wasRetryable {
		h.turnEmitted = true
		h.finishTurnLocked()
	}
	h.mu.Unlock()

	// If executeStreamTurn is still handling an initial write error on a dead idle proc, let it coordinate retry/termination.
	if closed || !wasActive || wasRetryable || alreadyEmitted {
		return
	}
	if wasCancelled {
		h.emitTerminalNotice("turn interrupted", "interrupted")
		return
	}
	h.emitTerminalNotice(exitMsg, "failed")
}

func (h *streamHandle) armIdleReaperLocked() {
	if h.idleTimer != nil {
		h.idleTimer.Stop()
		h.idleTimer = nil
	}
	if h.idleTimeout <= 0 || h.closed || h.turnActive || h.proc == nil {
		return
	}
	target := h.proc
	h.idleTimer = time.AfterFunc(h.idleTimeout, func() {
		h.mu.Lock()
		if h.closed || h.turnActive || h.proc != target {
			h.mu.Unlock()
			return
		}
		h.proc = nil
		h.idleTimer = nil
		h.mu.Unlock()
		_ = target.stdin.Close()
		select {
		case <-target.doneCh:
		case <-time.After(1500 * time.Millisecond):
			target.killGroup()
		}
	})
}

func (h *streamHandle) finishTurnLocked() {
	h.turnActive = false
	h.turnRetryable = false
	if h.turnDone != nil {
		close(h.turnDone)
		h.turnDone = nil
	}
}

func (h *streamHandle) setNativeID(id string) {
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

func (h *streamHandle) emit(ev core.CanonicalEvent) {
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
	select {
	case h.events <- ev:
	default:
	}
}

func (h *streamHandle) emitGuaranteed(ev core.CanonicalEvent) {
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

func (h *streamHandle) emitNotice(msg string) {
	h.emit(core.CanonicalEvent{
		Type:    core.EventSystemNotice,
		Payload: marshalPayload(map[string]string{"message": msg}),
	})
}

func (h *streamHandle) emitTerminalNotice(msg, outcome string) {
	h.emitGuaranteed(core.CanonicalEvent{
		Type: core.EventSystemNotice,
		Payload: marshalPayload(map[string]string{
			"message": msg,
			"outcome": outcome,
		}),
	})
}

func (h *streamHandle) RespondApproval(_ context.Context, _ string, _ core.ApprovalDecision) error {
	return fmt.Errorf("worker %q does not support interactive approval in headless mode", h.driver.Name())
}

func (h *streamHandle) Cancel(_ context.Context) error {
	h.mu.Lock()
	if !h.turnActive && h.nextTurnSeq <= h.completedSeq {
		h.mu.Unlock()
		return nil
	}
	h.cancelledSeq = h.nextTurnSeq
	var proc *streamProc
	if h.turnActive {
		h.turnCancelled = true
		proc = h.proc
	}
	h.mu.Unlock()

	if proc != nil {
		_ = proc.stdin.Close()
		proc.killGroup()
	}
	return nil
}

func (h *streamHandle) NativeSessionID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.nativeID
}

func (h *streamHandle) Events() <-chan core.CanonicalEvent { return h.events }

func (h *streamHandle) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	h.cancelledSeq = h.nextTurnSeq
	if h.idleTimer != nil {
		h.idleTimer.Stop()
		h.idleTimer = nil
	}
	close(h.closedCh)
	proc := h.proc
	h.mu.Unlock()

	if proc != nil {
		_ = proc.stdin.Close()
		proc.killGroup()
	}
	h.wg.Wait()
	close(h.events)
	return nil
}
