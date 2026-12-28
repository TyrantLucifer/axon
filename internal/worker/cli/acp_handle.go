package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

const (
	maxACPImageBytes         = 10 * 1024 * 1024
	acpResumeNoticeDelay     = 3 * time.Second
	acpPoisonRebuildDelay    = 500 * time.Millisecond
	acpMaxPoisonRebuildTries = 4 // 1 initial attempt + 3 fresh-process rebuilds with backoff
	acpExecutorPrefixMaxLen  = 384
	maxACPStagedEvents       = 256
)

var errACPPoisonedModelCache = errors.New("acp server model catalog unhydrated")

var acpSubagentRunSeq atomic.Uint64

type acpSessionPhase int

const (
	acpPhaseIdle acpSessionPhase = iota
	acpPhaseLoading
	acpPhaseResuming
	acpPhaseLive
	acpPhaseQuarantined
	acpPhaseClosed
)

type acpSubagentState struct {
	childSessionID  string
	parentSessionID string
	parentChildID   string
	depth           int

	runID       string
	parentRunID string
	revision    uint64
	startedAt   time.Time

	title       string
	task        string
	rawState    string
	stopReason  string
	status      string
	canCancel   bool
	historical  bool
	permRevoked bool

	stepCount  int
	latestStep string
	summary    string
	toolMeta   map[string]acpToolTrack
	lastUsage  *acpTurnUsage
	ctxUsed    int64
	ctxSize    int64
}

type acpPatchString struct {
	Present bool
	Null    bool
	Value   string
}

func parseACPPatchString(raw json.RawMessage) acpPatchString {
	if len(raw) == 0 {
		return acpPatchString{}
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return acpPatchString{}
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return acpPatchString{Present: true, Null: true}
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		return acpPatchString{Present: true, Value: s}
	}
	return acpPatchString{}
}

func nextACPSubagentRunID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("acp_sub_%s_%d", hex.EncodeToString(b[:]), acpSubagentRunSeq.Add(1))
}

func isACPSubagentActiveStatus(status string) bool {
	return status == "running" || status == "starting"
}

func isACPSubagentTerminalStatus(status string) bool {
	return status == "completed" || status == "failed" || status == "cancelled"
}

func mapACPSubagentStatus(rawState, stopReason, prevStatus string) string {
	st := strings.ToLower(strings.TrimSpace(rawState))
	sr := strings.ToLower(strings.TrimSpace(stopReason))
	switch st {
	case "running", "working", "in_progress":
		return "running"
	case "pending", "starting":
		return "starting"
	case "idle":
		switch sr {
		case "cancelled", "canceled", "interrupted":
			return "cancelled"
		case "error", "failed":
			return "failed"
		default:
			return "completed"
		}
	case "completed", "done":
		return "completed"
	case "cancelled", "canceled", "interrupted":
		return "cancelled"
	case "failed", "error":
		return "failed"
	default:
		if prevStatus != "" {
			return prevStatus
		}
		return "starting"
	}
}

func truncateACPSubagentText(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

type acpTurnUsage struct {
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CachedReadTokens int64 `json:"cachedReadTokens"`
	CachedWriteToken int64 `json:"cachedWriteTokens"`
	ThoughtTokens    int64 `json:"thoughtTokens"`
	TotalTokens      int64 `json:"totalTokens"`
}

type acpToolTrack struct {
	Name    string
	Command string
	Path    string
	Summary string
}

type acpSessionMetaResult struct {
	SessionID string `json:"sessionId"`
	Models    struct {
		AvailableModels []struct {
			ModelID string `json:"modelId"`
			Name    string `json:"name"`
		} `json:"availableModels"`
		CurrentModelID string `json:"currentModelId"`
	} `json:"models"`
	ConfigOptions []struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		Category     string `json:"category"`
		CurrentValue string `json:"currentValue"`
		Options      []struct {
			Value string `json:"value"`
			Name  string `json:"name"`
		} `json:"options"`
	} `json:"configOptions"`
	Meta struct {
		Tier struct {
			Name string `json:"name"`
			ID   string `json:"id"`
		} `json:"tier"`
		Antigravity struct {
			Tier struct {
				Name string `json:"name"`
				ID   string `json:"id"`
			} `json:"tier"`
		} `json:"antigravity"`
	} `json:"_meta"`
}

// acpHandle implements worker.WorkerHandle backed by a standard ACP v1 JSON-RPC 2.0 connection.
// Channel ownership invariant:
//   - Only executeTurn (tracked by h.wg) calls emitGuaranteed (blocking send to h.events).
//   - Callbacks from the shared acpConn readLoop only call emit() which performs a non-blocking
//     send under h.mu while verifying !h.closed, guaranteeing zero panics on close(h.events) and
//     zero head-of-line blocking across multiplexed sessions.
type acpHandle struct {
	driver        ACPDriver
	pool          *acpPool
	req           worker.StartWorkerReq
	stallInterval time.Duration

	mu                sync.Mutex
	closed            bool
	closedCh          chan struct{}
	phase             acpSessionPhase
	nativeID          string
	handoff           string
	conn              *acpConn
	bindingConn       *acpConn
	bindingSID        string
	quarantinedConns  map[*acpConn]struct{}
	dedicatedConn     bool
	acpSessionID      string
	subagents         map[string]*acpSubagentState
	stagedEvents      []core.CanonicalEvent
	effectiveModel    string
	sessionHasModels  bool
	nextTurnSeq       uint64
	completedSeq      uint64
	cancelledSeq      uint64
	turnActive        bool
	turnCancelled     bool
	turnTimedOut      bool
	turnToolCalls     int
	turnCleanChars    int
	prefixDecided     bool
	prefixBuf         strings.Builder
	turnCancelFn      context.CancelFunc
	turnDoneCh        <-chan struct{}
	resumeDelay       time.Duration
	rebuildDelay      time.Duration
	maxPoisonAttempts int
	idleTimeout       time.Duration
	idleTimer         *time.Timer
	idleTimerGen      uint64
	lastContextUsed   int64
	lastContextSize   int64
	lastTurnUsage     *acpTurnUsage
	toolMeta          map[string]acpToolTrack
	droppedDeltaBuf   strings.Builder
	deltaDropping     bool
	agyTailer         *agySubagentTailer
	agyTailerRetired  bool

	lastEventUnixNs atomic.Int64
	promptSem       chan struct{}
	events          chan core.CanonicalEvent
	wg              sync.WaitGroup
}

func newACPHandle(driver ACPDriver, pool *acpPool, req worker.StartWorkerReq) *acpHandle {
	return &acpHandle{
		driver:            driver,
		pool:              pool,
		req:               req,
		stallInterval:     configuredStallNoticeInterval(),
		resumeDelay:       acpResumeNoticeDelay,
		rebuildDelay:      acpPoisonRebuildDelay,
		maxPoisonAttempts: acpMaxPoisonRebuildTries,
		nativeID:          req.NativeSessionID,
		effectiveModel:    strings.TrimSpace(req.Model),
		handoff:           req.HandoffContext,
		closedCh:          make(chan struct{}),
		events:            make(chan core.CanonicalEvent, 1024),
		promptSem:         make(chan struct{}, 1),
		quarantinedConns:  make(map[*acpConn]struct{}),
		subagents:         make(map[string]*acpSubagentState),
		toolMeta:          make(map[string]acpToolTrack),
	}
}

func (h *acpHandle) Prompt(_ context.Context, input worker.PromptInput) error {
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
	h.nextTurnSeq++
	seq := h.nextTurnSeq
	h.stopIdleTimerLocked()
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
		defer func() {
			<-h.promptSem
			h.mu.Lock()
			h.armIdleTimerLocked()
			h.mu.Unlock()
		}()

		h.executeTurn(seq, promptText, attachments)
	}()
	return nil
}

func (h *acpHandle) executeTurn(seq uint64, promptText string, attachments []core.Attachment) {
	defer func() {
		h.mu.Lock()
		if seq > h.completedSeq {
			h.completedSeq = seq
		}
		h.mu.Unlock()
	}()

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	if seq <= h.cancelledSeq {
		h.mu.Unlock()
		h.emitTerminalNotice("turn interrupted", "interrupted")
		return
	}
	turnCtx, turnCancel := context.WithCancel(context.Background())
	h.turnActive = true
	h.turnCancelled = false
	h.turnTimedOut = false
	h.turnToolCalls = 0
	h.turnCleanChars = 0
	h.prefixDecided = false
	h.prefixBuf.Reset()
	h.turnCancelFn = turnCancel
	h.turnDoneCh = turnCtx.Done()
	h.lastTurnUsage = nil
	h.toolMeta = make(map[string]acpToolTrack)
	h.droppedDeltaBuf.Reset()
	h.deltaDropping = false
	h.lastEventUnixNs.Store(time.Now().UnixNano())
	h.mu.Unlock()

	defer func() {
		turnCancel()
		h.mu.Lock()
		h.turnActive = false
		h.turnCancelFn = nil
		h.turnDoneCh = nil
		h.mu.Unlock()
	}()

	var (
		promptRes struct {
			StopReason string        `json:"stopReason"`
			Usage      *acpTurnUsage `json:"usage"`
		}
		callErr error
	)

	h.mu.Lock()
	maxAttempts := h.maxPoisonAttempts
	h.mu.Unlock()
	if maxAttempts < 2 {
		maxAttempts = acpMaxPoisonRebuildTries
	}
	repairModel := false
	healthyRepairTried := false

	for attempt := 0; attempt < maxAttempts; attempt++ {
		h.mu.Lock()
		h.turnToolCalls = 0
		h.turnCleanChars = 0
		h.prefixDecided = false
		h.prefixBuf.Reset()
		h.toolMeta = make(map[string]acpToolTrack)
		h.droppedDeltaBuf.Reset()
		h.deltaDropping = false
		resumeDelay := h.resumeDelay
		h.mu.Unlock()

		// Emit a lightweight progress hint if cold-starting or resuming ACP takes > resumeDelay,
		// and join the timer goroutine before continuing so it can never emit after ensureSession returns.
		readyCh := make(chan struct{})
		readyDone := make(chan struct{})
		if resumeDelay > 0 {
			go func(delay time.Duration) {
				defer close(readyDone)
				timer := time.NewTimer(delay)
				defer timer.Stop()
				select {
				case <-readyCh:
				case <-turnCtx.Done():
				case <-h.closedCh:
				case <-timer.C:
					h.emitNotice("正在恢复会话连接与上下文，请稍候…")
				}
			}(resumeDelay)
		} else {
			close(readyDone)
		}

		conn, sid, err := h.ensureSession(turnCtx, repairModel)
		close(readyCh)
		<-readyDone
		if err != nil {
			if h.isClosed() {
				return
			}
			if h.isTurnCancelled(seq) {
				h.emitTerminalNotice("turn interrupted", "interrupted")
				return
			}
			if errors.Is(err, errACPPoisonedModelCache) {
				if attempt < maxAttempts-1 {
					h.emitNotice(fmt.Sprintf("检测到 ACP 进程模型目录未就绪，正在重建连接并重试（%d/%d）…", attempt+1, maxAttempts-1))
					if !h.waitRebuildDelay(turnCtx, attempt) {
						if h.isClosed() {
							return
						}
						h.emitTerminalNotice("turn interrupted", "interrupted")
						return
					}
					continue
				}
				h.emitTerminalNotice(fmt.Sprintf("%s acp 模型目录初始化失败（已重试 %d 次，通常为代理或上游网络超时/EOF，请检查代理链路后重试）: %v", h.driver.Name(), maxAttempts, err), "failed")
				return
			}
			h.emitTerminalNotice(fmt.Sprintf("%s acp session init failed: %v", h.driver.Name(), err), "failed")
			return
		}

		if h.isClosed() {
			return
		}
		if h.isTurnCancelled(seq) {
			h.emitTerminalNotice("turn interrupted", "interrupted")
			return
		}

		blocks := buildACPPromptBlocks(promptText, attachments, conn.Capabilities().Image)
		stopHeartbeat := h.startStallHeartbeat(turnCtx.Done())

		promptRes.StopReason = ""
		promptRes.Usage = nil
		callDone, dispatchErr := conn.CallAsync(turnCtx, "session/prompt", map[string]any{
			"sessionId": sid,
			"prompt":    blocks,
		}, &promptRes)

		if dispatchErr != nil {
			callErr = dispatchErr
		} else {
			if h.isTurnCancelled(seq) {
				_ = conn.Notify("session/cancel", map[string]any{"sessionId": sid})
			}
			callErr = <-callDone
		}
		stopHeartbeat()

		// If cancellation timed out (agent ignored session/cancel), synchronously quarantine and
		// close this session before accepting any subsequent turn on the same connection.
		h.mu.Lock()
		timedOut := h.turnTimedOut
		toolCalls := h.turnToolCalls
		cleanChars := h.turnCleanChars
		sessionHasModels := h.sessionHasModels
		bufferedPrefix := h.prefixBuf.String()
		h.prefixBuf.Reset()
		h.prefixDecided = true
		h.mu.Unlock()
		if timedOut {
			h.quarantineSession(conn, sid, false)
		}

		if h.isClosed() {
			return
		}

		// Classify the complete anchored initial prefix only when the turn had zero tool activity,
		// zero normal streamed text, no RPC error, and stopReason == "end_turn".
		stopLower := strings.ToLower(strings.TrimSpace(promptRes.StopReason))
		isCleanEndTurn := callErr == nil && (stopLower == "" || stopLower == "end_turn")
		if isCleanEndTurn && toolCalls == 0 && cleanChars == 0 && !h.isTurnCancelled(seq) && isACPExecutorFailureBanner(bufferedPrefix) {
			execErr := strings.TrimSpace(bufferedPrefix)
			evictPoisonedConn := !sessionHasModels
			h.quarantineSession(conn, sid, evictPoisonedConn)
			canRetry := false
			if evictPoisonedConn {
				canRetry = attempt < maxAttempts-1
			} else if !healthyRepairTried {
				canRetry = attempt < maxAttempts-1
				healthyRepairTried = true
			}
			if canRetry {
				repairModel = true
				if evictPoisonedConn {
					h.emitNotice(fmt.Sprintf("检测到 ACP 模型执行器冷恢复异常，正在自动重新建立会话并重试（%d/%d）…", attempt+1, maxAttempts-1))
					if !h.waitRebuildDelay(turnCtx, attempt) {
						if h.isClosed() {
							return
						}
						h.emitTerminalNotice("turn interrupted", "interrupted")
						return
					}
				} else {
					h.emitNotice("检测到 ACP 模型执行器冷恢复异常，正在自动重新建立会话并重试…")
				}
				continue
			}
			h.emitGuaranteed(core.CanonicalEvent{
				Type:    core.EventWorkerDelta,
				Payload: marshalPayload(map[string]string{"delta": bufferedPrefix}),
			})
			h.emitUsageFromTurn(promptRes.Usage)
			if !sessionHasModels {
				h.emitTerminalNotice(fmt.Sprintf("%s acp executor failed（模型目录未就绪，通常为代理或上游网络超时/EOF，请检查代理链路后重试）: %s", h.driver.Name(), execErr), "failed")
			} else {
				h.emitTerminalNotice(fmt.Sprintf("%s acp executor failed: %s", h.driver.Name(), execErr), "failed")
			}
			return
		}
		if bufferedPrefix != "" {
			h.emitGuaranteed(core.CanonicalEvent{
				Type:    core.EventWorkerDelta,
				Payload: marshalPayload(map[string]string{"delta": bufferedPrefix}),
			})
		}
		break
	}

	// Flush any assistant text buffered under channel saturation in order before usage/terminal events.
	h.flushDroppedDeltas()

	// Emit usage even if the turn was interrupted/completed whenever token data is available.
	h.emitUsageFromTurn(promptRes.Usage)

	if callErr != nil {
		if h.isTurnCancelled(seq) {
			h.emitTerminalNotice("turn interrupted", "interrupted")
			return
		}
		h.emitTerminalNotice(fmt.Sprintf("%s acp prompt failed: %v", h.driver.Name(), callErr), "failed")
		return
	}

	stopReason := strings.ToLower(strings.TrimSpace(promptRes.StopReason))
	switch stopReason {
	case "cancelled", "canceled", "interrupted":
		h.emitTerminalNotice(fmt.Sprintf("turn interrupted (%s)", promptRes.StopReason), "interrupted")
	case "error", "failed":
		h.emitTerminalNotice(fmt.Sprintf("%s acp failed (%s)", h.driver.Name(), promptRes.StopReason), "failed")
	default:
		if h.isTurnCancelled(seq) {
			h.emitTerminalNotice("turn interrupted", "interrupted")
			return
		}
		msg := "turn completed"
		if promptRes.StopReason != "" {
			msg = fmt.Sprintf("turn completed (%s)", promptRes.StopReason)
		}
		h.emitTerminalNotice(msg, "completed")
	}
}

func (h *acpHandle) markToolActivityAndFlushPrefix() {
	h.mu.Lock()
	h.turnToolCalls++
	pending := ""
	if !h.prefixDecided {
		h.prefixDecided = true
		pending = h.prefixBuf.String()
		h.prefixBuf.Reset()
		if pending != "" {
			h.turnCleanChars += len(strings.TrimSpace(pending))
		}
	}
	if pending != "" && h.deltaDropping {
		h.droppedDeltaBuf.WriteString(pending)
		h.mu.Unlock()
		return
	}
	h.mu.Unlock()
	if pending != "" {
		if !h.emit(core.CanonicalEvent{
			Type:    core.EventWorkerDelta,
			Payload: marshalPayload(map[string]string{"delta": pending}),
		}) {
			h.mu.Lock()
			h.deltaDropping = true
			h.droppedDeltaBuf.WriteString(pending)
			h.mu.Unlock()
		}
	}
}

func (h *acpHandle) flushDroppedDeltas() {
	h.mu.Lock()
	pending := h.droppedDeltaBuf.String()
	h.droppedDeltaBuf.Reset()
	h.deltaDropping = false
	h.mu.Unlock()
	if pending != "" {
		h.emitGuaranteed(core.CanonicalEvent{
			Type:    core.EventWorkerDelta,
			Payload: marshalPayload(map[string]string{"delta": pending}),
		})
	}
}

func (h *acpHandle) waitRebuildDelay(ctx context.Context, attempt int) bool {
	h.mu.Lock()
	d := h.rebuildDelay
	h.mu.Unlock()
	if d <= 0 {
		return true
	}
	if attempt > 0 {
		shift := attempt
		if shift > 3 {
			shift = 3
		}
		d <<= shift
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	case <-h.closedCh:
		return false
	}
}

func (h *acpHandle) quarantineSession(conn *acpConn, sid string, evictConn bool) {
	if conn == nil {
		return
	}
	conn.unregisterChildSessionsForListener(h)
	if sid != "" {
		conn.unregisterSession(sid, h)
	}
	closedCleanly := false
	if sid != "" && conn.Capabilities().Close && !conn.isClosed() {
		closeCtx, cancel := context.WithTimeout(context.Background(), acpCloseSessionTimeout)
		err := conn.Call(closeCtx, "session/close", map[string]any{"sessionId": sid}, nil)
		cancel()
		closedCleanly = (err == nil)
	}

	var closeDedicated *acpConn
	var evictPooled *acpConn

	h.mu.Lock()
	wasDedicated := h.dedicatedConn && h.conn == conn
	if h.conn == conn && (sid == "" || h.acpSessionID == sid) {
		h.acpSessionID = ""
		h.subagents = make(map[string]*acpSubagentState)
		if !h.closed {
			h.phase = acpPhaseQuarantined
		}
		if evictConn || wasDedicated {
			h.conn = nil
			h.dedicatedConn = false
			h.stopIdleTimerLocked()
		}
	}
	if h.bindingConn == conn {
		h.bindingConn = nil
		h.bindingSID = ""
	}
	if evictConn || !closedCleanly {
		// If session/close was unsupported/failed or the process itself has a poisoned
		// model cache, never re-bind this handle onto this connection.
		if h.quarantinedConns == nil {
			h.quarantinedConns = make(map[*acpConn]struct{})
		}
		h.quarantinedConns[conn] = struct{}{}
	}
	if wasDedicated {
		closeDedicated = conn
	} else if evictConn && h.pool != nil {
		evictPooled = conn
	}
	h.mu.Unlock()

	if closeDedicated != nil {
		_ = closeDedicated.Close()
	}
	if evictPooled != nil {
		h.pool.Evict(evictPooled)
	}
}

func (h *acpHandle) clearBindingState(conn *acpConn) {
	h.mu.Lock()
	if h.bindingConn == conn {
		h.bindingConn = nil
		h.bindingSID = ""
		h.subagents = make(map[string]*acpSubagentState)
		h.stagedEvents = nil
		if !h.closed && (h.phase == acpPhaseLoading || h.phase == acpPhaseResuming) {
			h.phase = acpPhaseIdle
		}
	}
	h.mu.Unlock()
}

func (h *acpHandle) ensureSession(ctx context.Context, repairModel bool) (*acpConn, string, error) {
	h.mu.Lock()
	curConn := h.conn
	_, curQuarantined := h.quarantinedConns[curConn]
	curSID := h.acpSessionID
	curPhase := h.phase
	nativeID := h.nativeID
	reqCopy := h.req
	h.mu.Unlock()

	if curConn != nil && !curConn.isClosed() && curSID != "" && !curQuarantined && curPhase == acpPhaseLive {
		return curConn, curSID, nil
	}

	cfg := h.driver.BuildACPConfig(reqCopy)
	if len(reqCopy.ExtraEnv) > 0 {
		cfg.ExtraEnv = append(append([]string(nil), cfg.ExtraEnv...), reqCopy.ExtraEnv...)
	}

	var (
		conn        *acpConn
		releaseInit func()
		dedicated   bool
		err         error
	)
	if cfg.SharedDaemon && h.pool != nil {
		conn, releaseInit, err = h.pool.AcquireConn(ctx, cfg)
		if err == nil {
			defer func() {
				if releaseInit != nil {
					releaseInit()
				}
			}()
			h.mu.Lock()
			_, isQuarantined := h.quarantinedConns[conn]
			h.mu.Unlock()
			if isQuarantined {
				// Release the pool lease on the quarantined conn before starting a dedicated one.
				releaseInit()
				releaseInit = nil
				// Avoid reusing any connection where an unresolved unclosed session is still active.
				dedicated = true
				conn, err = startACPConn(ctx, h.driver.Name(), cfg)
			}
		}
	} else {
		dedicated = true
		conn, err = startACPConn(ctx, h.driver.Name(), cfg)
	}
	if err != nil {
		return nil, "", err
	}

	var (
		preRegisteredSID string
		committed        bool
	)
	defer func() {
		if !committed && conn != nil {
			conn.unregisterChildSessionsForListener(h)
			if preRegisteredSID != "" {
				conn.unregisterSession(preRegisteredSID, h)
			}
			h.clearBindingState(conn)
		}
	}()

	cwd := resolveACPCwd(reqCopy.Workdir)
	var extraDirs []string
	for _, d := range reqCopy.ExtraDirs {
		d = strings.TrimSpace(d)
		if d != "" && d != cwd {
			extraDirs = append(extraDirs, d)
		}
	}

	caps := conn.Capabilities()
	mcpServers := buildACPMCPServers(reqCopy, caps)
	var meta acpSessionMetaResult
	var sessionID string

	if nativeID != "" {
		var resumeErr error
		if caps.Resume {
			h.mu.Lock()
			if h.closed {
				h.mu.Unlock()
				if dedicated {
					_ = conn.Close()
				}
				return nil, "", fmt.Errorf("worker %q is closed", h.driver.Name())
			}
			h.phase = acpPhaseResuming
			h.bindingConn = conn
			h.bindingSID = nativeID
			h.subagents = make(map[string]*acpSubagentState)
			h.stagedEvents = nil
			h.mu.Unlock()
			if !conn.registerSession(nativeID, h) {
				h.clearBindingState(conn)
				if dedicated {
					_ = conn.Close()
				}
				return nil, "", fmt.Errorf("acp session %s is already bound to another handle", nativeID)
			}
			preRegisteredSID = nativeID

			params := map[string]any{
				"sessionId":  nativeID,
				"cwd":        cwd,
				"mcpServers": mcpServers,
			}
			if caps.AdditionalDirectories && len(extraDirs) > 0 {
				params["additionalDirectories"] = extraDirs
			}
			var res acpSessionMetaResult
			if err := conn.Call(ctx, "session/resume", params, &res); err == nil {
				meta = res
				sessionID = strings.TrimSpace(res.SessionID)
				if sessionID == "" {
					sessionID = nativeID
				}
				if sessionID != preRegisteredSID {
					if !conn.rebindSession(preRegisteredSID, sessionID, h) {
						if dedicated {
							_ = conn.Close()
						}
						return nil, "", fmt.Errorf("acp session %s is already bound to another handle", sessionID)
					}
					preRegisteredSID = sessionID
					h.mu.Lock()
					if h.bindingConn == conn {
						h.bindingSID = sessionID
					}
					h.mu.Unlock()
				}
			} else {
				resumeErr = err
				conn.unregisterChildSessionsForListener(h)
				conn.unregisterSession(preRegisteredSID, h)
				preRegisteredSID = ""
				h.clearBindingState(conn)
			}
		}
		if sessionID == "" && caps.LoadSession {
			// Register BEFORE session/load in acpPhaseLoading so historical main text/tool
			// replay is suppressed while subagent_update frames restore parent->child bindings.
			h.mu.Lock()
			if h.closed {
				h.mu.Unlock()
				if dedicated {
					_ = conn.Close()
				}
				return nil, "", fmt.Errorf("worker %q is closed", h.driver.Name())
			}
			h.phase = acpPhaseLoading
			h.bindingConn = conn
			h.bindingSID = nativeID
			h.subagents = make(map[string]*acpSubagentState)
			h.stagedEvents = nil
			h.mu.Unlock()
			if !conn.registerSession(nativeID, h) {
				h.clearBindingState(conn)
				if dedicated {
					_ = conn.Close()
				}
				return nil, "", fmt.Errorf("acp session %s is already bound to another handle", nativeID)
			}
			preRegisteredSID = nativeID

			params := map[string]any{
				"sessionId":  nativeID,
				"cwd":        cwd,
				"mcpServers": mcpServers,
			}
			if caps.AdditionalDirectories && len(extraDirs) > 0 {
				params["additionalDirectories"] = extraDirs
			}
			var res acpSessionMetaResult
			if err := conn.Call(ctx, "session/load", params, &res); err == nil {
				meta = res
				sessionID = strings.TrimSpace(res.SessionID)
				if sessionID == "" {
					sessionID = nativeID
				}
				if sessionID != preRegisteredSID {
					if !conn.rebindSession(preRegisteredSID, sessionID, h) {
						if dedicated {
							_ = conn.Close()
						}
						return nil, "", fmt.Errorf("acp session %s is already bound to another handle", sessionID)
					}
					preRegisteredSID = sessionID
					h.mu.Lock()
					if h.bindingConn == conn {
						h.bindingSID = sessionID
					}
					h.mu.Unlock()
				}
				resumeErr = nil
			} else {
				resumeErr = err
				conn.unregisterChildSessionsForListener(h)
				conn.unregisterSession(preRegisteredSID, h)
				preRegisteredSID = ""
				h.clearBindingState(conn)
			}
		}
		// Never silently replace an existing native session binding on transient/RPC errors;
		// only fall back to session/new when the session is explicitly not found/expired.
		if sessionID == "" {
			if resumeErr != nil && !isNotFoundSessionError(resumeErr) {
				if dedicated {
					_ = conn.Close()
				}
				return nil, "", fmt.Errorf("resume session %s: %w", nativeID, resumeErr)
			}
			if resumeErr == nil && !caps.Resume && !caps.LoadSession {
				if dedicated {
					_ = conn.Close()
				}
				return nil, "", fmt.Errorf("acp server does not advertise session resume/load for %s", nativeID)
			}
			h.emitNotice(fmt.Sprintf("原 %s 会话（%s）已失效，已自动新建会话继续", h.driver.Name(), nativeID))
		}
	}

	if sessionID == "" {
		params := map[string]any{
			"cwd":        cwd,
			"mcpServers": mcpServers,
		}
		if caps.AdditionalDirectories && len(extraDirs) > 0 {
			params["additionalDirectories"] = extraDirs
		}
		var res acpSessionMetaResult
		if err := conn.Call(ctx, "session/new", params, &res); err != nil {
			if dedicated {
				_ = conn.Close()
			}
			return nil, "", fmt.Errorf("session/new: %w", err)
		}
		meta = res
		sessionID = strings.TrimSpace(res.SessionID)
		if sessionID == "" {
			if dedicated {
				_ = conn.Close()
			}
			return nil, "", fmt.Errorf("session/new returned empty sessionId")
		}
		h.mu.Lock()
		h.subagents = make(map[string]*acpSubagentState)
		h.mu.Unlock()
	}

	if tierName := firstNonEmpty(strings.TrimSpace(meta.Meta.Antigravity.Tier.Name), strings.TrimSpace(meta.Meta.Tier.Name)); tierName != "" && h.pool != nil {
		h.pool.SetTierName(tierName)
	}

	cfgRes := applyACPSessionConfig(ctx, conn, sessionID, meta, reqCopy.Model, reqCopy.ThinkingLevel, repairModel, cfg.RequireModelCatalog)
	if cfgRes.poisonedModelCache {
		if caps.Close && !conn.isClosed() {
			closeCtx, cancel := context.WithTimeout(context.Background(), acpCloseSessionTimeout)
			_ = conn.Call(closeCtx, "session/close", map[string]any{"sessionId": sessionID}, nil)
			cancel()
		}
		h.mu.Lock()
		if h.quarantinedConns == nil {
			h.quarantinedConns = make(map[*acpConn]struct{})
		}
		h.quarantinedConns[conn] = struct{}{}
		h.mu.Unlock()
		if dedicated {
			_ = conn.Close()
		} else if h.pool != nil {
			h.pool.Evict(conn)
		}
		return nil, "", errACPPoisonedModelCache
	}
	for _, w := range cfgRes.warnings {
		h.emitNotice(w)
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		if caps.Close {
			closeCtx, cancel := context.WithTimeout(context.Background(), acpCloseSessionTimeout)
			_ = conn.Call(closeCtx, "session/close", map[string]any{"sessionId": sessionID}, nil)
			cancel()
		}
		if dedicated {
			_ = conn.Close()
		}
		return nil, "", fmt.Errorf("worker %q is closed", h.driver.Name())
	}
	oldDedicated := h.dedicatedConn
	oldConn := h.conn
	oldSID := h.acpSessionID
	h.conn = conn
	h.bindingConn = nil
	h.bindingSID = ""
	h.dedicatedConn = dedicated
	h.idleTimeout = cfg.IdleTimeout
	h.acpSessionID = sessionID
	// Flush any early live events buffered during acpPhaseResuming in strict FIFO order
	// under h.mu before transitioning to acpPhaseLive so no subsequent live event can overtake them.
	for _, ev := range h.stagedEvents {
		select {
		case h.events <- ev:
		default:
		}
	}
	h.stagedEvents = nil
	h.phase = acpPhaseLive
	h.sessionHasModels = cfgRes.hasValidModels
	if cfgRes.effectiveModel != "" {
		h.effectiveModel = cfgRes.effectiveModel
	}
	h.mu.Unlock()

	// Only unregister previous session/child bindings when switching away from a different
	// connection; when recovering on the same shared connection after quarantineSession,
	// oldSID is empty and any child bindings on conn belong to the freshly staged session.
	if oldConn != nil && oldConn != conn {
		oldConn.unregisterChildSessionsForListener(h)
		if oldSID != "" {
			oldConn.unregisterSession(oldSID, h)
		}
	} else if oldConn == conn && oldSID != "" && oldSID != sessionID && oldSID != preRegisteredSID {
		oldConn.unregisterSession(oldSID, h)
	}
	if oldDedicated && oldConn != nil && oldConn != conn {
		_ = oldConn.Close()
	}

	if preRegisteredSID == "" {
		if !conn.registerSession(sessionID, h) {
			if dedicated {
				_ = conn.Close()
			}
			return nil, "", fmt.Errorf("acp session %s is already bound to another handle", sessionID)
		}
	}
	committed = true
	h.setNativeID(sessionID)
	return conn, sessionID, nil
}

func buildACPMCPServers(req worker.StartWorkerReq, caps acpAgentCapabilities) any {
	url := strings.TrimSpace(req.WorkerMCPURL)
	tok := strings.TrimSpace(req.WorkerGrantToken)
	if caps.MCPHTTP && url != "" && tok != "" {
		return []map[string]any{{
			"type": "http",
			"name": "axon-orchestrator",
			"url":  url,
			"headers": []map[string]string{{
				"name":  "Authorization",
				"value": "Bearer " + tok,
			}},
		}}
	}
	return []any{}
}

func resolveACPCwd(workdir string) string {
	wd := strings.TrimSpace(workdir)
	if wd != "" {
		if abs, err := filepath.Abs(wd); err == nil {
			return abs
		}
		return wd
	}
	if cwd, err := os.Getwd(); err == nil && cwd != "" {
		return cwd
	}
	return os.TempDir()
}

type acpSessionConfigResult struct {
	effectiveModel     string
	warnings           []string
	hasValidModels     bool
	poisonedModelCache bool
}

func isPlaceholderModelID(id string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(id)), "MODEL_PLACEHOLDER_")
}

func firstValidAdvertisedModel(meta acpSessionMetaResult, exclude string) string {
	exclude = strings.TrimSpace(exclude)
	for _, m := range meta.Models.AvailableModels {
		cand := strings.TrimSpace(m.ModelID)
		if cand != "" && cand != exclude && !isPlaceholderModelID(cand) {
			return cand
		}
	}
	for _, opt := range meta.ConfigOptions {
		if opt.Category == "model" || opt.ID == "model" {
			for _, choice := range opt.Options {
				cand := strings.TrimSpace(choice.Value)
				if cand != "" && cand != exclude && !isPlaceholderModelID(cand) {
					return cand
				}
			}
			break
		}
	}
	return ""
}

func isUnknownModelRPCError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "unknown model") || strings.Contains(lower, "model not found")
}

func applyACPSessionConfig(ctx context.Context, conn *acpConn, sessionID string, meta acpSessionMetaResult, model, thinking string, repairModel, requireModelCatalog bool) acpSessionConfigResult {
	model = strings.TrimSpace(model)
	thinking = strings.TrimSpace(thinking)
	res := acpSessionConfigResult{
		effectiveModel: strings.TrimSpace(meta.Models.CurrentModelID),
	}
	firstValid := firstValidAdvertisedModel(meta, "")
	res.hasValidModels = firstValid != ""

	modelConfigID := ""
	for _, opt := range meta.ConfigOptions {
		if opt.Category == "model" || opt.ID == "model" {
			modelConfigID = opt.ID
			if res.effectiveModel == "" {
				res.effectiveModel = strings.TrimSpace(opt.CurrentValue)
			}
			break
		}
	}

	// For drivers that always hydrate a model catalog at startup (e.g. agy acp), receiving
	// zero valid models and no non-placeholder active model means the server's startup
	// LoadCodeAssist / FetchAvailableModels failed and negative-cached an empty catalog.
	// Signal immediate pre-prompt eviction and rebuild even when caller left model empty.
	if requireModelCatalog && !res.hasValidModels && (res.effectiveModel == "" || isPlaceholderModelID(res.effectiveModel)) {
		res.poisonedModelCache = true
		return res
	}

	// When the session has no active model (e.g. resuming a conversation created during a
	// prior outage) or holds a stale placeholder key, or when repairing after an executor
	// failure, explicitly bind the first valid advertised model so ACP constructs a clean executor.
	if model == "" && (repairModel || res.effectiveModel == "" || isPlaceholderModelID(res.effectiveModel)) {
		model = firstValid
	}

	setModel := func(target string) error {
		matchedModelID := false
		for _, m := range meta.Models.AvailableModels {
			if m.ModelID == target {
				matchedModelID = true
				break
			}
		}
		matchedConfigValue := false
		if modelConfigID != "" {
			for _, opt := range meta.ConfigOptions {
				if opt.ID == modelConfigID {
					for _, choice := range opt.Options {
						if choice.Value == target {
							matchedConfigValue = true
							break
						}
					}
					break
				}
			}
		}
		switch {
		case matchedModelID:
			return conn.Call(ctx, "session/set_model", map[string]any{
				"sessionId": sessionID,
				"modelId":   target,
			}, nil)
		case modelConfigID != "" && matchedConfigValue:
			return conn.Call(ctx, "session/set_config_option", map[string]any{
				"sessionId": sessionID,
				"configId":  modelConfigID,
				"value":     target,
			}, nil)
		default:
			err := conn.Call(ctx, "session/set_model", map[string]any{
				"sessionId": sessionID,
				"modelId":   target,
			}, nil)
			if err != nil && modelConfigID != "" {
				err = conn.Call(ctx, "session/set_config_option", map[string]any{
					"sessionId": sessionID,
					"configId":  modelConfigID,
					"value":     target,
				}, nil)
			}
			return err
		}
	}

	if model != "" {
		modelErr := setModel(model)
		if modelErr == nil {
			res.effectiveModel = model
		} else if !res.hasValidModels && isUnknownModelRPCError(modelErr) {
			// Server advertised zero valid models and rejected set_model with Unknown model:
			// this matches an ACP server whose startup model cache failed and
			// is negative-cached in-process. Signal caller to evict and rebuild the process.
			res.poisonedModelCache = true
			res.warnings = append(res.warnings, fmt.Sprintf("ACP 切换模型 %q 失败，继续使用默认模型 %q (%v)", model, res.effectiveModel, modelErr))
		} else if res.hasValidModels && isUnknownModelRPCError(modelErr) && (repairModel || res.effectiveModel == "" || isPlaceholderModelID(res.effectiveModel)) {
			fallback := firstValidAdvertisedModel(meta, model)
			if fallback != "" && setModel(fallback) == nil {
				res.effectiveModel = fallback
				res.warnings = append(res.warnings, fmt.Sprintf("ACP 切换模型 %q 失败，已自动回退到可用模型 %q (%v)", model, fallback, modelErr))
			} else {
				res.warnings = append(res.warnings, fmt.Sprintf("ACP 切换模型 %q 失败，继续使用默认模型 %q (%v)", model, res.effectiveModel, modelErr))
			}
		} else {
			res.warnings = append(res.warnings, fmt.Sprintf("ACP 切换模型 %q 失败，继续使用默认模型 %q (%v)", model, res.effectiveModel, modelErr))
		}
	}

	if thinking != "" && !res.poisonedModelCache {
		thoughtConfigID := ""
		for _, opt := range meta.ConfigOptions {
			if opt.Category == "thought_level" || opt.ID == "thought_level" || opt.ID == "reasoning_effort" {
				thoughtConfigID = opt.ID
				break
			}
		}
		if thoughtConfigID != "" {
			if err := conn.Call(ctx, "session/set_config_option", map[string]any{
				"sessionId": sessionID,
				"configId":  thoughtConfigID,
				"value":     thinking,
			}, nil); err != nil {
				res.warnings = append(res.warnings, fmt.Sprintf("ACP 设置思考强度 %q 失败 (%v)", thinking, err))
			}
		}
	}
	return res
}

func buildACPPromptBlocks(promptText string, attachments []core.Attachment, supportsImage bool) []map[string]any {
	blocks := []map[string]any{
		{"type": "text", "text": promptText},
	}
	if !supportsImage || len(attachments) == 0 {
		return blocks
	}
	for _, att := range attachments {
		if att.Kind != "image" || strings.TrimSpace(att.Path) == "" {
			continue
		}
		fi, err := os.Stat(att.Path)
		if err != nil || fi.IsDir() || fi.Size() <= 0 || fi.Size() > maxACPImageBytes {
			continue
		}
		raw, err := os.ReadFile(att.Path)
		if err != nil || len(raw) == 0 {
			continue
		}
		mimeType := detectImageMimeType(raw, att.MimeType, att.Path)
		blocks = append(blocks, map[string]any{
			"type":     "image",
			"data":     base64.StdEncoding.EncodeToString(raw),
			"mimeType": mimeType,
		})
	}
	return blocks
}

func firstNonEmptyAny(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func isACPExecutorFailureBanner(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || len(trimmed) > acpExecutorPrefixMaxLen {
		return false
	}
	lower := strings.ToLower(trimmed)
	lower = strings.TrimPrefix(lower, "⚠")
	lower = strings.TrimPrefix(lower, "\ufe0f")
	lower = strings.TrimSpace(lower)
	if !strings.HasPrefix(lower, "failed to construct executor:") {
		return false
	}
	return strings.Contains(lower, "unknown model key") ||
		strings.Contains(lower, "model not found") ||
		strings.Contains(lower, "model not specified")
}

func couldBeACPExecutorFailurePrefix(text string) bool {
	trimmed := strings.TrimLeft(text, " \t\r\n")
	if trimmed == "" {
		return true
	}
	if len(trimmed) > acpExecutorPrefixMaxLen {
		return false
	}
	lower := strings.ToLower(trimmed)
	const warnPrefix = "⚠"
	if strings.HasPrefix(warnPrefix, lower) {
		return true
	}
	if strings.HasPrefix(lower, warnPrefix) {
		lower = strings.TrimPrefix(lower, warnPrefix)
		lower = strings.TrimPrefix(lower, "\ufe0f")
		lower = strings.TrimLeft(lower, " \t")
		if lower == "" {
			return true
		}
	}
	const banner = "failed to construct executor:"
	return strings.HasPrefix(banner, lower) || strings.HasPrefix(lower, banner)
}

func guessImageMimeType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".bmp":
		return "image/bmp"
	default:
		return "image/png"
	}
}

func (h *acpHandle) canAutoApprove(conn *acpConn) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.closed && h.phase == acpPhaseLive && h.conn == conn && h.turnActive && !h.turnCancelled && !h.turnTimedOut
}

func (h *acpHandle) canAutoApproveChild(conn *acpConn, childSessionID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.phase != acpPhaseLive || h.conn != conn || !h.turnActive || h.turnCancelled || h.turnTimedOut {
		return false
	}
	st, ok := h.subagents[childSessionID]
	if !ok || st == nil || st.historical || st.permRevoked {
		return false
	}
	return isACPSubagentActiveStatus(st.status)
}

func (h *acpHandle) emitOrStageSubagentEvent(conn *acpConn, ev core.CanonicalEvent) {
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
	if h.phase == acpPhaseResuming && h.bindingConn == conn {
		if len(h.stagedEvents) < maxACPStagedEvents {
			h.stagedEvents = append(h.stagedEvents, ev)
		}
		return
	}
	if h.phase != acpPhaseLive || h.conn != conn {
		return
	}
	select {
	case h.events <- ev:
	default:
	}
}

func (h *acpHandle) onConnClosed(closedConn *acpConn, _ error) {
	h.mu.Lock()
	if h.conn == closedConn {
		h.conn = nil
		h.dedicatedConn = false
		h.acpSessionID = ""
		h.subagents = make(map[string]*acpSubagentState)
		h.stopIdleTimerLocked()
		if !h.closed {
			h.phase = acpPhaseIdle
		}
	}
	if h.bindingConn == closedConn {
		h.bindingConn = nil
		h.bindingSID = ""
		h.subagents = make(map[string]*acpSubagentState)
		h.stagedEvents = nil
		if !h.closed {
			h.phase = acpPhaseIdle
		}
	}
	h.mu.Unlock()
}

func (h *acpHandle) onSessionUpdate(conn *acpConn, rawUpdate json.RawMessage) {
	if len(rawUpdate) == 0 {
		return
	}

	var kindCheck struct {
		SessionUpdate string `json:"sessionUpdate"`
	}
	if err := json.Unmarshal(rawUpdate, &kindCheck); err != nil {
		return
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	phase := h.phase
	isLiveConn := phase == acpPhaseLive && h.conn == conn
	isLoadingConn := phase == acpPhaseLoading && h.bindingConn == conn
	isResumingConn := phase == acpPhaseResuming && h.bindingConn == conn
	turnActive := h.turnActive
	turnTimedOut := h.turnTimedOut
	parentSID := h.acpSessionID
	if isLoadingConn || isResumingConn {
		parentSID = h.bindingSID
	}
	h.mu.Unlock()

	if kindCheck.SessionUpdate == "subagent_update" {
		switch {
		case isLoadingConn:
			h.handleSubagentUpdate(conn, parentSID, "", rawUpdate, true)
		case isResumingConn:
			h.lastEventUnixNs.Store(time.Now().UnixNano())
			h.handleSubagentUpdate(conn, parentSID, "", rawUpdate, false)
		case isLiveConn && !turnTimedOut:
			h.lastEventUnixNs.Store(time.Now().UnixNano())
			h.handleSubagentUpdate(conn, parentSID, "", rawUpdate, false)
		}
		return
	}

	if !isLiveConn || !turnActive || turnTimedOut {
		return
	}
	h.lastEventUnixNs.Store(time.Now().UnixNano())

	var upd struct {
		SessionUpdate string          `json:"sessionUpdate"`
		Content       json.RawMessage `json:"content"`
		ToolCallID    string          `json:"toolCallId"`
		Name          string          `json:"name"`
		Title         string          `json:"title"`
		Kind          string          `json:"kind"`
		Status        string          `json:"status"`
		Args          map[string]any  `json:"args"`
		RawInput      any             `json:"rawInput"`
		RawOutput     any             `json:"rawOutput"`
		Used          int64           `json:"used"`
		Size          int64           `json:"size"`
		Meta          struct {
			TurnUsage   *acpTurnUsage `json:"turnUsage"`
			Antigravity struct {
				TurnUsage *acpTurnUsage `json:"turnUsage"`
			} `json:"antigravity"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(rawUpdate, &upd); err != nil {
		return
	}

	switch upd.SessionUpdate {
	case "agent_message_chunk":
		text := extractACPContentText(upd.Content)
		if text != "" {
			var toEmit string
			h.mu.Lock()
			if !h.prefixDecided && h.turnToolCalls == 0 {
				h.prefixBuf.WriteString(text)
				candidate := h.prefixBuf.String()
				if couldBeACPExecutorFailurePrefix(candidate) {
					h.mu.Unlock()
					return
				}
				h.prefixDecided = true
				toEmit = candidate
				h.prefixBuf.Reset()
			} else {
				toEmit = text
			}
			h.turnCleanChars += len(strings.TrimSpace(toEmit))
			if h.deltaDropping {
				h.droppedDeltaBuf.WriteString(toEmit)
				h.mu.Unlock()
				return
			}
			h.mu.Unlock()
			if !h.emit(core.CanonicalEvent{
				Type:    core.EventWorkerDelta,
				Payload: marshalPayload(map[string]string{"delta": toEmit}),
			}) {
				h.mu.Lock()
				h.deltaDropping = true
				h.droppedDeltaBuf.WriteString(toEmit)
				h.mu.Unlock()
			}
		}

	case "tool_call":
		h.markToolActivityAndFlushPrefix()
		args := upd.Args
		if len(args) == 0 {
			if m, ok := upd.RawInput.(map[string]any); ok {
				args = m
			}
		}
		toolName := firstNonEmptyAny(upd.Name, upd.Kind, upd.Title, "tool")
		cmdStr := firstStringArg(args, "command", "cmd", "CommandLine", "script")
		pathStr := firstStringArg(args, "path", "file_path", "filePath", "Path", "TargetFile", "AbsolutePath", "SearchPath", "DirectoryPath")
		summaryStr := strings.TrimSpace(upd.Title)
		if upd.ToolCallID != "" {
			h.mu.Lock()
			h.toolMeta[upd.ToolCallID] = acpToolTrack{
				Name:    toolName,
				Command: cmdStr,
				Path:    pathStr,
				Summary: summaryStr,
			}
			h.mu.Unlock()
		}
		h.emit(core.CanonicalEvent{
			Type:    core.EventWorkerToolCall,
			Payload: buildToolCallPayload(upd.ToolCallID, toolName, args, cmdStr, pathStr, summaryStr),
		})
		h.maybeNotifyAgySubagentSpawn(toolName, upd.ToolCallID)

	case "tool_call_update":
		h.markToolActivityAndFlushPrefix()
		callID := upd.ToolCallID
		args := upd.Args
		if len(args) == 0 {
			if m, ok := upd.RawInput.(map[string]any); ok {
				args = m
			}
		}
		toolName := firstNonEmptyAny(upd.Name, upd.Kind, upd.Title)
		cmdStr := firstStringArg(args, "command", "cmd", "CommandLine", "script")
		pathStr := firstStringArg(args, "path", "file_path", "filePath", "Path", "TargetFile", "AbsolutePath", "SearchPath", "DirectoryPath")
		summaryStr := strings.TrimSpace(upd.Title)

		h.mu.Lock()
		prev, hasPrev := h.toolMeta[callID]
		if toolName == "" {
			toolName = prev.Name
		}
		if cmdStr == "" {
			cmdStr = prev.Command
		}
		if pathStr == "" {
			pathStr = prev.Path
		}
		if summaryStr == "" {
			summaryStr = prev.Summary
		}
		h.mu.Unlock()

		if toolName == "" {
			toolName = "tool"
		}

		stLower := strings.ToLower(strings.TrimSpace(upd.Status))
		switch stLower {
		case "completed", "done", "success", "failed", "error", "cancelled", "canceled":
			h.mu.Lock()
			delete(h.toolMeta, callID)
			h.mu.Unlock()

			status := "success"
			if stLower == "failed" || stLower == "error" || stLower == "cancelled" || stLower == "canceled" {
				status = "error"
			}
			out, exitCode := extractACPToolOutput(upd.RawOutput, upd.Content)
			if exitCode != nil && *exitCode != 0 {
				status = "error"
			}
			h.emit(core.CanonicalEvent{
				Type:    core.EventWorkerToolResult,
				Payload: buildToolResultPayload(callID, toolName, cmdStr, pathStr, summaryStr, out, status, exitCode, 0, false),
			})
		case "in_progress", "running", "pending", "":
			out, _ := extractACPToolOutput(upd.RawOutput, upd.Content)
			if out != "" {
				h.emit(core.CanonicalEvent{
					Type:    core.EventWorkerToolResult,
					Payload: buildToolResultPayload(callID, toolName, cmdStr, pathStr, summaryStr, out, "running", nil, 0, true),
				})
			} else if !hasPrev && callID != "" {
				h.mu.Lock()
				h.toolMeta[callID] = acpToolTrack{
					Name:    toolName,
					Command: cmdStr,
					Path:    pathStr,
					Summary: summaryStr,
				}
				h.mu.Unlock()
				h.emit(core.CanonicalEvent{
					Type:    core.EventWorkerToolCall,
					Payload: buildToolCallPayload(callID, toolName, args, cmdStr, pathStr, summaryStr),
				})
			}
		}

	case "subagent_update":
		h.retireAgyTailer("")
	case "usage_update":
		h.mu.Lock()
		if upd.Used > 0 {
			h.lastContextUsed = upd.Used
		}
		if upd.Size > 0 {
			h.lastContextSize = upd.Size
		}
		if tu := upd.Meta.Antigravity.TurnUsage; tu != nil {
			uCopy := *tu
			h.lastTurnUsage = &uCopy
		} else if upd.Meta.TurnUsage != nil {
			uCopy := *upd.Meta.TurnUsage
			h.lastTurnUsage = &uCopy
		}
		h.mu.Unlock()
	}
}

func (h *acpHandle) handleSubagentUpdate(conn *acpConn, parentACPSessionID, parentChildID string, rawUpdate json.RawMessage, historical bool) {
	var upd struct {
		SessionID    string          `json:"sessionId"`
		Title        json.RawMessage `json:"title"`
		Description  json.RawMessage `json:"description"`
		State        json.RawMessage `json:"state"`
		Capabilities json.RawMessage `json:"capabilities"`
	}
	if err := json.Unmarshal(rawUpdate, &upd); err != nil {
		return
	}
	childID := strings.TrimSpace(upd.SessionID)
	if childID == "" || childID == parentACPSessionID {
		return
	}

	titlePatch := parseACPPatchString(upd.Title)
	descPatch := parseACPPatchString(upd.Description)

	var (
		hasStatePatch bool
		stateNull     bool
		rawStatePatch acpPatchString
		stopPatch     acpPatchString
	)
	if trimmedState := bytes.TrimSpace(upd.State); len(trimmedState) > 0 {
		hasStatePatch = true
		if bytes.Equal(trimmedState, []byte("null")) {
			stateNull = true
		} else if trimmedState[0] == '"' {
			rawStatePatch = parseACPPatchString(trimmedState)
		} else {
			var sp struct {
				State      json.RawMessage `json:"state"`
				StopReason json.RawMessage `json:"stopReason"`
			}
			if json.Unmarshal(trimmedState, &sp) == nil {
				rawStatePatch = parseACPPatchString(sp.State)
				stopPatch = parseACPPatchString(sp.StopReason)
			}
		}
	}

	var (
		hasCapsPatch bool
		capsNull     bool
		hasCancelVal bool
		cancelVal    bool
	)
	if trimmedCaps := bytes.TrimSpace(upd.Capabilities); len(trimmedCaps) > 0 {
		hasCapsPatch = true
		if bytes.Equal(trimmedCaps, []byte("null")) {
			capsNull = true
		} else {
			var cp struct {
				Cancel json.RawMessage `json:"cancel"`
			}
			if json.Unmarshal(trimmedCaps, &cp) == nil {
				if tc := bytes.TrimSpace(cp.Cancel); len(tc) > 0 {
					hasCancelVal = true
					if !bytes.Equal(tc, []byte("null")) {
						_ = json.Unmarshal(tc, &cancelVal)
					}
				}
			}
		}
	}

	now := time.Now().UTC()
	var (
		emitSnap   *core.SubagentLifecyclePayload
		shouldBind bool
		createdNew bool
	)

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	// Verify connection & phase still match under lock.
	if historical {
		if h.phase != acpPhaseLoading || h.bindingConn != conn {
			h.mu.Unlock()
			return
		}
	} else {
		validLive := h.phase == acpPhaseLive && h.conn == conn && !h.turnTimedOut
		validResuming := h.phase == acpPhaseResuming && h.bindingConn == conn
		if !validLive && !validResuming {
			h.mu.Unlock()
			return
		}
	}

	rootSID := h.acpSessionID
	if h.phase == acpPhaseLoading || h.phase == acpPhaseResuming {
		rootSID = h.bindingSID
	}
	if childID == rootSID {
		h.mu.Unlock()
		return
	}
	if parentACPSessionID == "" {
		parentACPSessionID = rootSID
	}

	// Prevent cyclic parent->child chains.
	if parentChildID != "" {
		cur := parentChildID
		for hops := 0; cur != "" && hops < 32; hops++ {
			if cur == childID {
				h.mu.Unlock()
				return
			}
			p, ok := h.subagents[cur]
			if !ok || p == nil {
				break
			}
			cur = p.parentChildID
		}
	}

	if h.subagents == nil {
		h.subagents = make(map[string]*acpSubagentState)
	}
	st, exists := h.subagents[childID]
	if !exists {
		createdNew = true
		st = &acpSubagentState{
			childSessionID:  childID,
			parentSessionID: parentACPSessionID,
			parentChildID:   parentChildID,
			depth:           1,
			toolMeta:        make(map[string]acpToolTrack),
		}
		h.subagents[childID] = st
	} else {
		if parentACPSessionID != "" {
			st.parentSessionID = parentACPSessionID
		}
		if parentChildID != "" {
			st.parentChildID = parentChildID
		}
	}

	var parentRunID string
	if st.parentChildID != "" {
		if parentSt := h.subagents[st.parentChildID]; parentSt != nil {
			parentRunID = parentSt.runID
			st.depth = parentSt.depth + 1
		} else if st.depth < 2 {
			st.depth = 2
		}
	} else {
		st.depth = 1
	}

	if titlePatch.Present {
		if titlePatch.Null {
			st.title = ""
		} else {
			st.title = titlePatch.Value
		}
	}
	if descPatch.Present {
		if descPatch.Null {
			st.task = ""
		} else {
			st.task = descPatch.Value
		}
	}
	if hasCapsPatch {
		if capsNull {
			st.canCancel = false
		} else if hasCancelVal {
			st.canCancel = cancelVal
		}
	}

	prevStatus := st.status
	nextRawState := st.rawState
	nextStopReason := st.stopReason
	if hasStatePatch {
		if stateNull {
			nextRawState = ""
			nextStopReason = ""
		} else {
			if rawStatePatch.Present {
				if rawStatePatch.Null {
					nextRawState = ""
				} else {
					nextRawState = rawStatePatch.Value
				}
			}
			if stopPatch.Present {
				if stopPatch.Null {
					nextStopReason = ""
				} else {
					nextStopReason = stopPatch.Value
				}
			} else if rawStatePatch.Present {
				// New state transition without an explicit stopReason clears any stale stopReason.
				nextStopReason = ""
			}
		}
	}
	st.rawState = nextRawState
	st.stopReason = nextStopReason

	nextStatus := prevStatus
	if hasStatePatch {
		nextStatus = mapACPSubagentStatus(nextRawState, nextStopReason, prevStatus)
	} else if nextStatus == "" {
		nextStatus = "starting"
	}

	shouldBind = true
	if historical {
		// During session/load, restore binding & metadata only — never treat replayed
		// historical states or permissions as currently active.
		st.status = nextStatus
		st.historical = true
		st.permRevoked = false
		h.mu.Unlock()
	} else {
		needNewRun := st.runID == "" || (isACPSubagentTerminalStatus(prevStatus) && isACPSubagentActiveStatus(nextStatus))
		if needNewRun {
			st.runID = nextACPSubagentRunID()
			st.parentRunID = parentRunID
			st.revision = 0
			st.startedAt = now
			st.stepCount = 0
			st.latestStep = ""
			st.summary = ""
			st.toolMeta = make(map[string]acpToolTrack)
			st.lastUsage = nil
			st.ctxUsed = 0
			st.ctxSize = 0
			st.permRevoked = false
		} else if st.parentRunID == "" && parentRunID != "" {
			st.parentRunID = parentRunID
		}
		if hasStatePatch && isACPSubagentActiveStatus(nextStatus) {
			st.permRevoked = false
		}
		st.historical = false
		st.status = nextStatus
		st.revision++
		if st.startedAt.IsZero() {
			st.startedAt = now
		}
		durMs := now.Sub(st.startedAt).Milliseconds()
		if durMs < 0 {
			durMs = 0
		}
		errMsg := ""
		if st.status == "failed" && strings.TrimSpace(st.stopReason) != "" {
			errMsg = strings.TrimSpace(st.stopReason)
		}
		snap := core.SubagentLifecyclePayload{
			SubagentRunRef: core.SubagentRunRef{
				RunID:           st.runID,
				ParentSessionID: h.req.SessionID,
				ParentRunID:     st.parentRunID,
				Kind:            core.SubagentKindNative,
				Engine:          h.driver.Name(),
				NativeID:        childID,
			},
			Revision:   st.revision,
			Title:      st.title,
			Task:       truncateACPSubagentText(st.task, 300),
			Status:     st.status,
			LatestStep: truncateACPSubagentText(st.latestStep, 160),
			StepCount:  st.stepCount,
			DurationMs: durMs,
			Summary:    truncateACPSubagentText(st.summary, 1000),
			Error:      truncateACPSubagentText(errMsg, 400),
			Depth:      st.depth,
			ReadOnly:   true,
			ObservedAt: now,
		}
		emitSnap = &snap
		h.mu.Unlock()
	}

	if shouldBind {
		if !conn.registerChildSession(parentACPSessionID, childID, h) {
			// Ownership conflict on shared acpConn: do not hijack another handle's session/child.
			if createdNew {
				h.mu.Lock()
				if cur, ok := h.subagents[childID]; ok && cur == st {
					delete(h.subagents, childID)
				}
				h.mu.Unlock()
			}
			return
		}
		// Guard against racing with Close()/quarantineSession() between unlock and registerChildSession.
		h.mu.Lock()
		stale := h.closed || (h.conn != conn && h.bindingConn != conn)
		h.mu.Unlock()
		if stale {
			conn.unregisterChildSession(childID, h)
			return
		}
	}

	if emitSnap != nil {
		h.emitOrStageSubagentEvent(conn, core.CanonicalEvent{
			Type:      core.EventSubagentLifecycle,
			Timestamp: now,
			Payload:   marshalPayload(*emitSnap),
		})
	}
}

func (h *acpHandle) onChildSessionUpdate(conn *acpConn, childSessionID string, rawUpdate json.RawMessage) {
	if childSessionID == "" || len(rawUpdate) == 0 {
		return
	}

	var upd struct {
		SessionUpdate string          `json:"sessionUpdate"`
		Content       json.RawMessage `json:"content"`
		ToolCallID    string          `json:"toolCallId"`
		Name          string          `json:"name"`
		Title         string          `json:"title"`
		Kind          string          `json:"kind"`
		Status        string          `json:"status"`
		Args          map[string]any  `json:"args"`
		RawInput      any             `json:"rawInput"`
		RawOutput     any             `json:"rawOutput"`
		Used          int64           `json:"used"`
		Size          int64           `json:"size"`
		Meta          struct {
			TurnUsage   *acpTurnUsage `json:"turnUsage"`
			Antigravity struct {
				TurnUsage *acpTurnUsage `json:"turnUsage"`
			} `json:"antigravity"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(rawUpdate, &upd); err != nil {
		return
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	isLoading := h.phase == acpPhaseLoading && h.bindingConn == conn
	isResuming := h.phase == acpPhaseResuming && h.bindingConn == conn
	isLive := h.phase == acpPhaseLive && h.conn == conn && !h.turnTimedOut
	h.mu.Unlock()

	if !isLoading && !isResuming && !isLive {
		return
	}

	if upd.SessionUpdate == "subagent_update" {
		if !isLoading {
			h.lastEventUnixNs.Store(time.Now().UnixNano())
		}
		h.handleSubagentUpdate(conn, childSessionID, childSessionID, rawUpdate, isLoading)
		return
	}

	if isLoading {
		// Suppress historical child text/tool/usage replay during session/load.
		return
	}

	// Only recognized inner event types may update state or promote a historical child binding.
	switch upd.SessionUpdate {
	case "agent_message_chunk", "tool_call", "tool_call_update", "usage_update":
	default:
		return
	}

	h.lastEventUnixNs.Store(time.Now().UnixNano())

	now := time.Now().UTC()
	var (
		runID        string
		model        string
		promoteSnap  *core.SubagentLifecyclePayload
		emitInnerEv  bool
		innerType    core.EventType
		innerPayload json.RawMessage
	)

	h.mu.Lock()
	if h.closed || !((h.phase == acpPhaseLive && h.conn == conn && !h.turnTimedOut) || (h.phase == acpPhaseResuming && h.bindingConn == conn)) {
		h.mu.Unlock()
		return
	}
	if h.subagents == nil {
		h.subagents = make(map[string]*acpSubagentState)
	}
	st, exists := h.subagents[childSessionID]
	if !exists {
		st = &acpSubagentState{
			childSessionID: childSessionID,
			depth:          1,
			toolMeta:       make(map[string]acpToolTrack),
		}
		h.subagents[childSessionID] = st
	}
	if st.toolMeta == nil {
		st.toolMeta = make(map[string]acpToolTrack)
	}
	model = h.effectiveModel
	if model == "" {
		model = h.req.Model
	}

	allowPermOnPromote := false
	switch upd.SessionUpdate {
	case "agent_message_chunk":
		text := extractACPContentText(upd.Content)
		if text != "" {
			st.summary = truncateACPSubagentText(st.summary+text, 1000)
			if st.latestStep == "" {
				st.latestStep = truncateACPSubagentText(strings.TrimSpace(text), 120)
			}
			emitInnerEv = true
			allowPermOnPromote = true
			innerType = core.EventWorkerDelta
			innerPayload = marshalPayload(map[string]string{"delta": text})
		}

	case "tool_call":
		args := upd.Args
		if len(args) == 0 {
			if m, ok := upd.RawInput.(map[string]any); ok {
				args = m
			}
		}
		toolName := firstNonEmptyAny(upd.Name, upd.Kind, upd.Title, "tool")
		cmdStr := firstStringArg(args, "command", "cmd", "CommandLine", "script")
		pathStr := firstStringArg(args, "path", "file_path", "filePath", "Path", "TargetFile", "AbsolutePath", "SearchPath", "DirectoryPath")
		summaryStr := strings.TrimSpace(upd.Title)
		if upd.ToolCallID != "" {
			st.toolMeta[upd.ToolCallID] = acpToolTrack{
				Name:    toolName,
				Command: cmdStr,
				Path:    pathStr,
				Summary: summaryStr,
			}
		}
		st.stepCount++
		st.latestStep = truncateACPSubagentText(firstNonEmptyAny(summaryStr, cmdStr, pathStr, toolName), 160)
		emitInnerEv = true
		allowPermOnPromote = true
		innerType = core.EventWorkerToolCall
		innerPayload = buildToolCallPayload(upd.ToolCallID, toolName, args, cmdStr, pathStr, summaryStr)

	case "tool_call_update":
		callID := upd.ToolCallID
		args := upd.Args
		if len(args) == 0 {
			if m, ok := upd.RawInput.(map[string]any); ok {
				args = m
			}
		}
		toolName := firstNonEmptyAny(upd.Name, upd.Kind, upd.Title)
		cmdStr := firstStringArg(args, "command", "cmd", "CommandLine", "script")
		pathStr := firstStringArg(args, "path", "file_path", "filePath", "Path", "TargetFile", "AbsolutePath", "SearchPath", "DirectoryPath")
		summaryStr := strings.TrimSpace(upd.Title)

		prev, hasPrev := st.toolMeta[callID]
		if toolName == "" {
			toolName = prev.Name
		}
		if cmdStr == "" {
			cmdStr = prev.Command
		}
		if pathStr == "" {
			pathStr = prev.Path
		}
		if summaryStr == "" {
			summaryStr = prev.Summary
		}
		if toolName == "" {
			toolName = "tool"
		}

		stLower := strings.ToLower(strings.TrimSpace(upd.Status))
		switch stLower {
		case "completed", "done", "success", "failed", "error", "cancelled", "canceled":
			delete(st.toolMeta, callID)
			status := "success"
			if stLower == "failed" || stLower == "error" || stLower == "cancelled" || stLower == "canceled" {
				status = "error"
			}
			out, exitCode := extractACPToolOutput(upd.RawOutput, upd.Content)
			if exitCode != nil && *exitCode != 0 {
				status = "error"
			}
			emitInnerEv = true
			innerType = core.EventWorkerToolResult
			innerPayload = buildToolResultPayload(callID, toolName, cmdStr, pathStr, summaryStr, out, status, exitCode, 0, false)
		case "in_progress", "running", "pending", "":
			out, _ := extractACPToolOutput(upd.RawOutput, upd.Content)
			if out != "" {
				emitInnerEv = true
				allowPermOnPromote = true
				innerType = core.EventWorkerToolResult
				innerPayload = buildToolResultPayload(callID, toolName, cmdStr, pathStr, summaryStr, out, "running", nil, 0, true)
			} else if !hasPrev && callID != "" {
				st.toolMeta[callID] = acpToolTrack{
					Name:    toolName,
					Command: cmdStr,
					Path:    pathStr,
					Summary: summaryStr,
				}
				st.stepCount++
				st.latestStep = truncateACPSubagentText(firstNonEmptyAny(summaryStr, cmdStr, pathStr, toolName), 160)
				emitInnerEv = true
				allowPermOnPromote = true
				innerType = core.EventWorkerToolCall
				innerPayload = buildToolCallPayload(callID, toolName, args, cmdStr, pathStr, summaryStr)
			}
		}

	case "usage_update":
		if upd.Used > 0 {
			st.ctxUsed = upd.Used
		}
		if upd.Size > 0 {
			st.ctxSize = upd.Size
		}
		if tu := upd.Meta.Antigravity.TurnUsage; tu != nil {
			uCopy := *tu
			st.lastUsage = &uCopy
		} else if upd.Meta.TurnUsage != nil {
			uCopy := *upd.Meta.TurnUsage
			st.lastUsage = &uCopy
		}
		tok := buildACPTokenUsage(st.lastUsage, st.ctxUsed, st.ctxSize)
		if usageEv, ok := buildUsageEvent(h.driver.Name(), model, tok); ok {
			emitInnerEv = true
			innerType = core.EventWorkerUsage
			innerPayload = usageEv.Payload
		}
	}

	if emitInnerEv && st.runID == "" {
		// Promote a restored historical binding (or child receiving live updates directly)
		// ONLY when a meaningful, recognized live inner event was actually produced.
		st.runID = nextACPSubagentRunID()
		if st.parentChildID != "" {
			if parentSt := h.subagents[st.parentChildID]; parentSt != nil {
				st.parentRunID = parentSt.runID
				st.depth = parentSt.depth + 1
			}
		}
		st.historical = false
		st.permRevoked = !allowPermOnPromote
		st.status = "running"
		st.revision = 1
		st.startedAt = now
		snap := core.SubagentLifecyclePayload{
			SubagentRunRef: core.SubagentRunRef{
				RunID:           st.runID,
				ParentSessionID: h.req.SessionID,
				ParentRunID:     st.parentRunID,
				Kind:            core.SubagentKindNative,
				Engine:          h.driver.Name(),
				NativeID:        childSessionID,
			},
			Revision:   st.revision,
			Title:      st.title,
			Task:       truncateACPSubagentText(st.task, 300),
			Status:     st.status,
			LatestStep: truncateACPSubagentText(st.latestStep, 160),
			StepCount:  st.stepCount,
			Summary:    truncateACPSubagentText(st.summary, 1000),
			Depth:      st.depth,
			ReadOnly:   true,
			ObservedAt: now,
		}
		promoteSnap = &snap
	}
	runID = st.runID
	h.mu.Unlock()

	if promoteSnap != nil {
		h.emitOrStageSubagentEvent(conn, core.CanonicalEvent{
			Type:      core.EventSubagentLifecycle,
			Timestamp: now,
			Payload:   marshalPayload(*promoteSnap),
		})
	}
	if emitInnerEv {
		h.emitOrStageSubagentEvent(conn, core.CanonicalEvent{
			Type:      core.EventSubagentEvent,
			Timestamp: now,
			Payload: marshalPayload(core.SubagentInnerEventPayload{
				RunID:     runID,
				NativeID:  childSessionID,
				Engine:    h.driver.Name(),
				InnerType: innerType,
				Payload:   innerPayload,
			}),
		})
	}
}

func extractACPContentText(raw json.RawMessage) string {
	if !isNonNullJSON(raw) {
		return ""
	}
	var single struct {
		Type    string          `json:"type"`
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &single) == nil {
		if single.Text != "" {
			return single.Text
		}
		if isNonNullJSON(single.Content) {
			return extractACPContentText(single.Content)
		}
	}
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) == nil {
		var parts []string
		for _, item := range arr {
			if t := extractACPContentText(item); t != "" {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func extractACPToolOutput(rawOutput any, content json.RawMessage) (string, *int) {
	var exitCode *int
	var out string
	if m, ok := rawOutput.(map[string]any); ok {
		if code, ok := numberArg(m, "exit_code", "exitCode"); ok {
			exitCode = &code
		}
		if s := firstStringArg(m, "output", "stdout", "result", "error", "stderr"); s != "" {
			out = s
		}
	} else if rawOutput != nil {
		out = extractAnyText(rawOutput)
	}
	if out == "" && isNonNullJSON(content) {
		out = extractACPContentText(content)
	}
	return out, exitCode
}

func buildACPTokenUsage(u *acpTurnUsage, ctxUsed, ctxSize int64) core.TokenUsage {
	if u == nil {
		return core.TokenUsage{
			ContextTokens: ctxUsed,
			ContextWindow: ctxSize,
		}
	}
	uncached := u.InputTokens
	// Some ACP servers report inputTokens inclusive of cachedRead+cachedWrite, while
	// others report uncached inputTokens separately (input+cacheRead+output == total).
	if u.TotalTokens > 0 && u.InputTokens+u.CachedReadTokens+u.CachedWriteToken+u.OutputTokens+u.ThoughtTokens > u.TotalTokens {
		if diff := u.InputTokens - u.CachedReadTokens - u.CachedWriteToken; diff >= 0 {
			uncached = diff
		}
	}
	return core.TokenUsage{
		UncachedInput: uncached,
		CacheRead:     u.CachedReadTokens,
		CacheWrite:    u.CachedWriteToken,
		Output:        u.OutputTokens,
		Reasoning:     u.ThoughtTokens,
		TotalTokens:   u.TotalTokens,
		ContextTokens: ctxUsed,
		ContextWindow: ctxSize,
	}
}

func (h *acpHandle) emitUsageFromTurn(promptUsage *acpTurnUsage) {
	h.mu.Lock()
	u := promptUsage
	if u == nil {
		u = h.lastTurnUsage
	}
	ctxUsed := h.lastContextUsed
	ctxSize := h.lastContextSize
	model := h.effectiveModel
	if model == "" {
		model = h.req.Model
	}
	h.mu.Unlock()

	if u == nil && ctxUsed <= 0 {
		return
	}
	tok := buildACPTokenUsage(u, ctxUsed, ctxSize)
	if ev, ok := buildUsageEvent(h.driver.Name(), model, tok); ok {
		h.emitGuaranteed(ev)
	}
}

func (h *acpHandle) startStallHeartbeat(done <-chan struct{}) func() {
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
					active := h.turnActive && !h.closed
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

func (h *acpHandle) isClosed() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closed
}

func (h *acpHandle) isTurnCancelled(seq uint64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.turnCancelled || seq <= h.cancelledSeq
}

func (h *acpHandle) setNativeID(id string) {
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

func (h *acpHandle) emit(ev core.CanonicalEvent) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	ev.SessionID = h.req.SessionID
	ev.Worker = h.driver.Name()
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	select {
	case h.events <- ev:
		return true
	default:
		return false
	}
}

// emitGuaranteed MUST ONLY be called from executeTurn (tracked by h.wg), ensuring Close()
// never closes h.events while a blocking send is in flight.
func (h *acpHandle) emitGuaranteed(ev core.CanonicalEvent) {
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

func (h *acpHandle) emitNotice(msg string) {
	h.emit(core.CanonicalEvent{
		Type:    core.EventSystemNotice,
		Payload: marshalPayload(map[string]string{"message": msg}),
	})
}

func (h *acpHandle) emitTerminalNotice(msg, outcome string) {
	h.emitGuaranteed(core.CanonicalEvent{
		Type: core.EventSystemNotice,
		Payload: marshalPayload(map[string]string{
			"message": msg,
			"outcome": outcome,
		}),
	})
}

func (h *acpHandle) RespondApproval(_ context.Context, _ string, _ core.ApprovalDecision) error {
	return fmt.Errorf("worker %q auto-handles permissions in ACP mode", h.driver.Name())
}

func (h *acpHandle) Cancel(_ context.Context) error {
	h.mu.Lock()
	if !h.turnActive && h.nextTurnSeq <= h.completedSeq {
		h.mu.Unlock()
		return nil
	}
	h.cancelledSeq = h.nextTurnSeq
	var (
		conn     *acpConn
		sid      string
		cancelFn context.CancelFunc
		turnDone <-chan struct{}
	)
	if h.turnActive {
		h.turnCancelled = true
		for _, st := range h.subagents {
			if st != nil {
				st.permRevoked = true
			}
		}
		conn = h.conn
		sid = h.acpSessionID
		cancelFn = h.turnCancelFn
		turnDone = h.turnDoneCh
	}
	h.mu.Unlock()

	if conn != nil && sid != "" {
		_ = conn.Notify("session/cancel", map[string]any{"sessionId": sid})
		if cancelFn != nil {
			go func() {
				timer := time.NewTimer(acpCancelGracePeriod)
				defer timer.Stop()
				select {
				case <-turnDone:
				case <-timer.C:
					h.mu.Lock()
					if h.turnDoneCh == turnDone {
						h.turnTimedOut = true
					}
					h.mu.Unlock()
					cancelFn()
				case <-h.closedCh:
					cancelFn()
				}
			}()
		}
	} else if cancelFn != nil {
		cancelFn()
	}
	return nil
}

func (h *acpHandle) NativeSessionID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.nativeID
}

func (h *acpHandle) Events() <-chan core.CanonicalEvent { return h.events }

func (h *acpHandle) hasActiveSubagentsLocked() bool {
	for _, st := range h.subagents {
		if st != nil && isACPSubagentActiveStatus(st.status) {
			return true
		}
	}
	if h.agyTailer != nil && h.agyTailer.HasActiveChildren() {
		return true
	}
	return false
}

func (h *acpHandle) stopIdleTimerLocked() {
	h.idleTimerGen++
	if h.idleTimer != nil {
		h.idleTimer.Stop()
		h.idleTimer = nil
	}
}

func (h *acpHandle) armIdleTimerLocked() {
	h.stopIdleTimerLocked()
	if h.closed || !h.dedicatedConn || h.conn == nil || h.idleTimeout <= 0 || h.turnActive || h.nextTurnSeq > h.completedSeq || h.phase != acpPhaseLive || h.nativeID == "" {
		return
	}
	gen := h.idleTimerGen
	h.idleTimer = time.AfterFunc(h.idleTimeout, func() {
		h.reapIdleDedicatedConn(gen)
	})
}

func (h *acpHandle) reapIdleDedicatedConn(gen uint64) {
	select {
	case h.promptSem <- struct{}{}:
	default:
		return
	}
	defer func() { <-h.promptSem }()

	h.mu.Lock()
	if h.closed || h.idleTimerGen != gen || !h.dedicatedConn || h.conn == nil || h.turnActive || h.nextTurnSeq > h.completedSeq || h.phase != acpPhaseLive || h.nativeID == "" {
		h.mu.Unlock()
		return
	}
	if h.hasActiveSubagentsLocked() {
		// Native subagents are still active; re-arm to reclaim once they finish.
		h.armIdleTimerLocked()
		h.mu.Unlock()
		return
	}
	conn := h.conn
	sid := h.acpSessionID
	h.conn = nil
	h.dedicatedConn = false
	h.acpSessionID = ""
	h.phase = acpPhaseIdle
	h.subagents = make(map[string]*acpSubagentState)
	h.idleTimer = nil
	h.mu.Unlock()

	conn.unregisterChildSessionsForListener(h)
	if sid != "" {
		conn.unregisterSession(sid, h)
		if conn.Capabilities().Close && !conn.isClosed() {
			closeCtx, cancel := context.WithTimeout(context.Background(), acpCloseSessionTimeout)
			_ = conn.Call(closeCtx, "session/close", map[string]any{"sessionId": sid}, nil)
			cancel()
		}
	}
	_ = conn.Close()
}

func (h *acpHandle) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	h.phase = acpPhaseClosed
	h.cancelledSeq = h.nextTurnSeq
	h.turnCancelled = true
	h.stopIdleTimerLocked()
	close(h.closedCh)
	conn := h.conn
	bindingConn := h.bindingConn
	sid := h.acpSessionID
	bindingSID := h.bindingSID
	dedicated := h.dedicatedConn
	cancelFn := h.turnCancelFn
	h.conn = nil
	h.bindingConn = nil
	h.acpSessionID = ""
	h.bindingSID = ""
	h.subagents = make(map[string]*acpSubagentState)
	h.stagedEvents = nil
	h.mu.Unlock()

	if conn != nil && sid != "" {
		_ = conn.Notify("session/cancel", map[string]any{"sessionId": sid})
	}
	if cancelFn != nil {
		cancelFn()
	}
	h.wg.Wait()
	// Synchronize with any in-flight idle dedicated-conn reap before closing the handle.
	h.promptSem <- struct{}{}
	<-h.promptSem
	h.closeAgyTailer()

	if conn != nil {
		conn.unregisterChildSessionsForListener(h)
		if sid != "" {
			conn.unregisterSession(sid, h)
			if conn.Capabilities().Close && !conn.isClosed() {
				closeCtx, cancel := context.WithTimeout(context.Background(), acpCloseSessionTimeout)
				_ = conn.Call(closeCtx, "session/close", map[string]any{"sessionId": sid}, nil)
				cancel()
			}
		}
		if dedicated {
			_ = conn.Close()
		}
	}
	if bindingConn != nil && bindingConn != conn {
		bindingConn.unregisterChildSessionsForListener(h)
		if bindingSID != "" {
			bindingConn.unregisterSession(bindingSID, h)
		}
	}
	close(h.events)
	return nil
}
