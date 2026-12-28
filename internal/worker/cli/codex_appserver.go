package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

const (
	codexAppServerInitTimeout     = 20 * time.Second
	codexInterruptGracePeriod     = 5 * time.Second
	codexSendQueueSize            = 128
	codexNotifyTimeout            = 2 * time.Second
	codexUnsubscribeTimeout       = 1 * time.Second
	codexChildReadDefaultInterval = 1500 * time.Millisecond
	codexChildReadDefaultTimeout  = 5 * time.Second
	codexChildReadMaxConcurrency  = 4
)

// CodexAppServerConfig describes how to launch a shared persistent `codex app-server` process.
type CodexAppServerConfig struct {
	Command      string
	Args         []string
	ExtraEnv     []string
	SharedDaemon bool
}

// CodexAppServerDriver is implemented by CodexDriver to use OpenAI's official persistent
// `codex app-server` JSON-RPC 2.0 protocol (the same backend wrapped by `codex-acp`).
type CodexAppServerDriver interface {
	Driver
	BuildAppServerConfig(req worker.StartWorkerReq) CodexAppServerConfig
	PreferAppServer() bool
}

type codexThreadListener interface {
	onCodexNotification(conn *codexAppServerConn, method string, params json.RawMessage)
	onCodexConnClosed(conn *codexAppServerConn, err error)
	canAutoApprove(conn *codexAppServerConn, turnID string) bool
}

// codexChildThreadListener receives isolated notifications for owned child subagent threads.
// Implementations MUST only decode and dispatch non-blockingly and MUST NEVER invoke conn.Call
// synchronously inside readLoop or mutate parent turn/usage state.
type codexChildThreadListener interface {
	onCodexChildNotification(conn *codexAppServerConn, childThreadID, method string, params json.RawMessage)
}

type queuedRPCFrame struct {
	raw []byte
	ctx context.Context
}

type codexAppServerConn struct {
	name  string
	cmd   *exec.Cmd
	pid   int
	stdin io.WriteCloser

	sendCh    chan queuedRPCFrame
	closingCh chan struct{}
	closeOnce sync.Once
	nextID    atomic.Int64

	mu              sync.Mutex
	closed          bool
	doneCh          chan struct{}
	closeErr        error
	pending         map[int64]chan rpcResponse
	threads         map[string]codexThreadListener
	childThreads    map[string]codexChildThreadListener
	onAccountNotify func(method string, params json.RawMessage)

	errMu     sync.Mutex
	stderrBuf strings.Builder
	reqWg     sync.WaitGroup
}

func startCodexAppServerConn(ctx context.Context, name string, cfg CodexAppServerConfig) (*codexAppServerConn, error) {
	return startCodexAppServerConnWithObserver(ctx, name, cfg, nil)
}

func startCodexAppServerConnWithObserver(ctx context.Context, name string, cfg CodexAppServerConfig, onAccountNotify func(method string, params json.RawMessage)) (*codexAppServerConn, error) {
	cmd := exec.Command(cfg.Command, cfg.Args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if env := buildCommandEnv(cfg.Command, cfg.ExtraEnv); env != nil {
		cmd.Env = env
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("codex app-server stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("codex app-server stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("codex app-server stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start codex app-server: %w", err)
	}

	c := &codexAppServerConn{
		name:            name,
		cmd:             cmd,
		pid:             cmd.Process.Pid,
		stdin:           stdin,
		sendCh:          make(chan queuedRPCFrame, codexSendQueueSize),
		closingCh:       make(chan struct{}),
		doneCh:          make(chan struct{}),
		pending:         make(map[int64]chan rpcResponse),
		threads:         make(map[string]codexThreadListener),
		childThreads:    make(map[string]codexChildThreadListener),
		onAccountNotify: onAccountNotify,
	}

	go c.writerLoop()
	go c.readLoop(stdout, stderr)

	initCtx, cancel := context.WithTimeout(ctx, codexAppServerInitTimeout)
	defer cancel()

	if err := c.Call(initCtx, "initialize", map[string]any{
		"clientInfo": map[string]any{
			"name":    "axon",
			"title":   "Axon Control Plane",
			"version": "1.0",
		},
	}, nil); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("codex app-server initialize: %w", err)
	}
	if err := c.Notify("initialized", map[string]any{}); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("codex app-server initialized notify: %w", err)
	}
	return c, nil
}

func (c *codexAppServerConn) writerLoop() {
	for {
		select {
		case frame := <-c.sendCh:
			if frame.ctx != nil && frame.ctx.Err() != nil {
				continue
			}
			if _, err := c.stdin.Write(frame.raw); err != nil {
				c.signalClosing()
				return
			}
		case <-c.closingCh:
			return
		case <-c.doneCh:
			return
		}
	}
}

func (c *codexAppServerConn) signalClosing() {
	c.closeOnce.Do(func() {
		close(c.closingCh)
		_ = c.stdin.Close()
	})
}

func (c *codexAppServerConn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *codexAppServerConn) registerThread(threadID string, l codexThreadListener) {
	if threadID == "" || l == nil {
		return
	}
	c.mu.Lock()
	if !c.closed {
		c.threads[threadID] = l
	}
	c.mu.Unlock()
}

func (c *codexAppServerConn) unregisterThread(threadID string, l codexThreadListener) {
	if threadID == "" {
		return
	}
	c.mu.Lock()
	if cur, ok := c.threads[threadID]; ok && (l == nil || cur == l) {
		delete(c.threads, threadID)
	}
	c.mu.Unlock()
}

func (c *codexAppServerConn) registerChildThread(threadID string, l codexChildThreadListener) bool {
	if threadID == "" || l == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	// Never shadow a primary thread or hijack another handle's owned child thread.
	if _, isPrimary := c.threads[threadID]; isPrimary {
		return false
	}
	if cur, exists := c.childThreads[threadID]; exists && cur != l {
		return false
	}
	c.childThreads[threadID] = l
	return true
}

func (c *codexAppServerConn) unregisterChildThread(threadID string, l codexChildThreadListener) {
	if threadID == "" {
		return
	}
	c.mu.Lock()
	if cur, ok := c.childThreads[threadID]; ok && (l == nil || cur == l) {
		delete(c.childThreads, threadID)
	}
	c.mu.Unlock()
}

func (c *codexAppServerConn) unregisterAllChildThreads(l codexChildThreadListener) {
	if l == nil {
		return
	}
	c.mu.Lock()
	for tid, cur := range c.childThreads {
		if cur == l {
			delete(c.childThreads, tid)
		}
	}
	c.mu.Unlock()
}

func (c *codexAppServerConn) hasChildThread(threadID string, l codexChildThreadListener) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	cur, ok := c.childThreads[threadID]
	if !ok {
		return false
	}
	return l == nil || cur == l
}

func (c *codexAppServerConn) writeJSON(enqueueCtx, expireCtx context.Context, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if enqueueCtx == nil {
		enqueueCtx = context.Background()
	}
	select {
	case <-c.closingCh:
		return errors.New("codex app-server connection closed")
	case <-c.doneCh:
		return errors.New("codex app-server connection closed")
	default:
	}
	select {
	case c.sendCh <- queuedRPCFrame{raw: raw, ctx: expireCtx}:
		return nil
	case <-enqueueCtx.Done():
		return enqueueCtx.Err()
	case <-c.closingCh:
		return errors.New("codex app-server connection closed")
	case <-c.doneCh:
		return errors.New("codex app-server connection closed")
	}
}

func (c *codexAppServerConn) Call(ctx context.Context, method string, params any, out any) error {
	id := c.nextID.Add(1)
	respCh := make(chan rpcResponse, 1)

	c.mu.Lock()
	if c.closed {
		err := c.closeErr
		c.mu.Unlock()
		if err == nil {
			err = errors.New("codex app-server connection closed")
		}
		return err
	}
	c.pending[id] = respCh
	c.mu.Unlock()

	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}
	if err := c.writeJSON(ctx, ctx, req); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return err
	}

	select {
	case resp := <-respCh:
		if resp.Err != nil {
			return resp.Err
		}
		if out != nil && isNonNullJSON(resp.Result) {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("decode %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return ctx.Err()
	case <-c.doneCh:
		c.mu.Lock()
		err := c.closeErr
		c.mu.Unlock()
		if err == nil {
			err = errors.New("codex app-server connection closed")
		}
		return err
	}
}

func (c *codexAppServerConn) Notify(method string, params any) error {
	ctx, cancel := context.WithTimeout(context.Background(), codexNotifyTimeout)
	defer cancel()
	msg := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	}
	if params != nil {
		msg["params"] = params
	}
	return c.writeJSON(ctx, nil, msg)
}

func (c *codexAppServerConn) readLoop(stdout, stderr io.ReadCloser) {
	var errWg sync.WaitGroup
	errWg.Add(1)
	go func() {
		defer errWg.Done()
		raw, _ := io.ReadAll(io.LimitReader(stderr, 16*1024))
		c.errMu.Lock()
		c.stderrBuf.Write(raw)
		c.errMu.Unlock()
		_, _ = io.Copy(io.Discard, stderr)
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), maxScannerLineBytes)
	for scanner.Scan() {
		line := bytesTrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var env rpcEnvelope
		if err := json.Unmarshal(line, &env); err != nil {
			continue
		}

		// Response to client->server RPC call.
		if env.Method == "" && isNonNullJSON(env.ID) {
			if id, ok := parseRPCIntID(env.ID); ok {
				c.mu.Lock()
				ch := c.pending[id]
				delete(c.pending, id)
				c.mu.Unlock()
				if ch != nil {
					if env.Error != nil {
						ch <- rpcResponse{Err: env.Error}
					} else {
						ch <- rpcResponse{Result: env.Result}
					}
				}
			}
			continue
		}

		// Server->client request: always reply so codex app-server never stalls.
		if env.Method != "" && isNonNullJSON(env.ID) {
			rawID := append(json.RawMessage(nil), env.ID...)
			method := env.Method
			rawParams := append(json.RawMessage(nil), env.Params...)
			c.reqWg.Add(1)
			go func() {
				defer c.reqWg.Done()
				c.handleServerRequest(rawID, method, rawParams)
			}()
			continue
		}

		// Server->client notification routed by account-level method or params.threadId.
		// Primary threads take precedence; isolated child threads route to childThreads
		// (strictly decode & non-blocking dispatch only, NEVER calling conn.Call in readLoop).
		if env.Method != "" && len(env.Params) > 0 {
			switch env.Method {
			case "account/rateLimits/updated", "account/updated":
				c.mu.Lock()
				fn := c.onAccountNotify
				c.mu.Unlock()
				if fn != nil {
					fn(env.Method, env.Params)
				}
				continue
			}
			var routing struct {
				ThreadID string `json:"threadId"`
			}
			if json.Unmarshal(env.Params, &routing) == nil && routing.ThreadID != "" {
				c.mu.Lock()
				listener := c.threads[routing.ThreadID]
				var childListener codexChildThreadListener
				if listener == nil {
					childListener = c.childThreads[routing.ThreadID]
				}
				c.mu.Unlock()
				if listener != nil {
					listener.onCodexNotification(c, env.Method, env.Params)
				} else if childListener != nil {
					childListener.onCodexChildNotification(c, routing.ThreadID, env.Method, env.Params)
				}
			}
		}
	}

	scanErr := scanner.Err()
	if scanErr != nil {
		c.signalClosing()
		c.killGroup()
	}

	errWg.Wait()
	waitErr := c.cmd.Wait()
	c.signalClosing()
	c.reqWg.Wait()

	closeErr := c.buildCloseError(scanErr, waitErr)

	c.mu.Lock()
	c.closed = true
	c.closeErr = closeErr
	pending := c.pending
	c.pending = make(map[int64]chan rpcResponse)
	listeners := make([]codexThreadListener, 0, len(c.threads))
	for _, l := range c.threads {
		listeners = append(listeners, l)
	}
	c.threads = make(map[string]codexThreadListener)
	c.childThreads = make(map[string]codexChildThreadListener)
	c.mu.Unlock()

	close(c.doneCh)

	for _, ch := range pending {
		select {
		case ch <- rpcResponse{Err: closeErr}:
		default:
		}
	}
	for _, l := range listeners {
		l.onCodexConnClosed(c, closeErr)
	}
}

func (c *codexAppServerConn) handleServerRequest(rawID json.RawMessage, method string, rawParams json.RawMessage) {
	replyCtx, cancel := context.WithTimeout(context.Background(), codexNotifyTimeout)
	defer cancel()

	var scope struct {
		ThreadID       string `json:"threadId"`
		ConversationID string `json:"conversationId"`
		TurnID         string `json:"turnId"`
	}
	_ = json.Unmarshal(rawParams, &scope)
	tid := firstNonEmpty(scope.ThreadID, scope.ConversationID)

	allowed := false
	if tid != "" {
		c.mu.Lock()
		listener := c.threads[tid]
		c.mu.Unlock()
		if listener != nil && listener.canAutoApprove(c, scope.TurnID) {
			allowed = true
		}
	}

	switch method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		decision := "decline"
		if allowed {
			decision = "accept"
		}
		_ = c.writeJSON(replyCtx, nil, map[string]any{
			"id":     rawID,
			"result": map[string]any{"decision": decision},
		})
	case "applyPatchApproval", "execCommandApproval":
		decision := "denied"
		if allowed {
			decision = "approved"
		}
		_ = c.writeJSON(replyCtx, nil, map[string]any{
			"id":     rawID,
			"result": map[string]any{"decision": decision},
		})
	default:
		_ = c.writeJSON(replyCtx, nil, map[string]any{
			"id": rawID,
			"error": map[string]any{
				"code":    -32601,
				"message": fmt.Sprintf("client method %q not supported", method),
			},
		})
	}
}

func (c *codexAppServerConn) buildCloseError(scanErr, waitErr error) error {
	c.errMu.Lock()
	stderr := strings.TrimSpace(c.stderrBuf.String())
	c.errMu.Unlock()

	if scanErr != nil {
		return fmt.Errorf("%s app-server read error: %w", c.name, scanErr)
	}
	if waitErr != nil {
		if stderr != "" {
			return fmt.Errorf("%s app-server exited (%v): %s", c.name, waitErr, truncateMsg(stderr, 400))
		}
		return fmt.Errorf("%s app-server exited: %w", c.name, waitErr)
	}
	if stderr != "" {
		return fmt.Errorf("%s app-server closed unexpectedly: %s", c.name, truncateMsg(stderr, 400))
	}
	return fmt.Errorf("%s app-server closed unexpectedly", c.name)
}

func (c *codexAppServerConn) killGroup() {
	if c == nil || c.pid <= 0 {
		return
	}
	_ = syscall.Kill(-c.pid, syscall.SIGKILL)
}

// Close terminates the codex app-server process without ever blocking on a stalled stdin write.
func (c *codexAppServerConn) Close() error {
	if c == nil {
		return nil
	}
	c.signalClosing()
	if c.pid > 0 {
		_ = syscall.Kill(-c.pid, syscall.SIGTERM)
	}
	select {
	case <-c.doneCh:
		return nil
	case <-time.After(1500 * time.Millisecond):
		c.killGroup()
		select {
		case <-c.doneCh:
		case <-time.After(1500 * time.Millisecond):
		}
		return nil
	}
}

type codexAppServerPool struct {
	name       string
	initMu     sync.Mutex
	quotaCache *codexQuotaCache

	mu     sync.Mutex
	closed bool
	conns  map[string]*codexAppServerConn
}

func newCodexAppServerPool(name string) *codexAppServerPool {
	return &codexAppServerPool{
		name:       name,
		quotaCache: newCodexQuotaCache(),
		conns:      make(map[string]*codexAppServerConn),
	}
}

func codexConfigKey(cfg CodexAppServerConfig) string {
	var b strings.Builder
	b.WriteString(cfg.Command)
	b.WriteByte('\x00')
	for _, a := range cfg.Args {
		b.WriteString(a)
		b.WriteByte('\x1f')
	}
	if norm := normalizeEnvFingerprint(cfg.ExtraEnv); len(norm) > 0 {
		b.WriteByte('\x00')
		for _, e := range norm {
			b.WriteString(e)
			b.WriteByte('\x1f')
		}
	}
	return b.String()
}

func (p *codexAppServerPool) EnsureConn(ctx context.Context, cfg CodexAppServerConfig) (*codexAppServerConn, error) {
	key := codexConfigKey(cfg)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, fmt.Errorf("codex app-server pool %q is closed", p.name)
	}
	if cur := p.conns[key]; cur != nil && !cur.isClosed() {
		p.mu.Unlock()
		return cur, nil
	}
	p.mu.Unlock()

	p.initMu.Lock()
	defer p.initMu.Unlock()

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, fmt.Errorf("codex app-server pool %q is closed", p.name)
	}
	if cur := p.conns[key]; cur != nil && !cur.isClosed() {
		p.mu.Unlock()
		return cur, nil
	}
	p.mu.Unlock()

	conn, err := startCodexAppServerConnWithObserver(ctx, p.name, cfg, p.quotaCache.handleAccountNotification)
	if err != nil {
		return nil, err
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = conn.Close()
		return nil, fmt.Errorf("codex app-server pool %q is closed", p.name)
	}
	p.conns[key] = conn
	p.mu.Unlock()
	return conn, nil
}

func (p *codexAppServerPool) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	conns := make([]*codexAppServerConn, 0, len(p.conns))
	for _, c := range p.conns {
		conns = append(conns, c)
	}
	p.conns = make(map[string]*codexAppServerConn)
	p.mu.Unlock()

	var wg sync.WaitGroup
	for _, c := range conns {
		wg.Add(1)
		go func(conn *codexAppServerConn) {
			defer wg.Done()
			_ = conn.Close()
		}(c)
	}
	wg.Wait()
	return nil
}

type codexTokenTotals struct {
	TotalTokens           int64 `json:"totalTokens"`
	InputTokens           int64 `json:"inputTokens"`
	CachedInputTokens     int64 `json:"cachedInputTokens"`
	CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
	OutputTokens          int64 `json:"outputTokens"`
	ReasoningOutputTokens int64 `json:"reasoningOutputTokens"`
}

func subTotalsClamped(cur, delta codexTokenTotals) codexTokenTotals {
	clamp := func(a, b int64) int64 {
		if d := a - b; d > 0 {
			return d
		}
		return 0
	}
	return codexTokenTotals{
		TotalTokens:           clamp(cur.TotalTokens, delta.TotalTokens),
		InputTokens:           clamp(cur.InputTokens, delta.InputTokens),
		CachedInputTokens:     clamp(cur.CachedInputTokens, delta.CachedInputTokens),
		CacheWriteInputTokens: clamp(cur.CacheWriteInputTokens, delta.CacheWriteInputTokens),
		OutputTokens:          clamp(cur.OutputTokens, delta.OutputTokens),
		ReasoningOutputTokens: clamp(cur.ReasoningOutputTokens, delta.ReasoningOutputTokens),
	}
}

// codexAppServerHandle implements worker.WorkerHandle backed by a multiplexed `codex app-server`.
// Channel ownership invariant:
//   - Only executeTurn (tracked by h.wg) calls emitGuaranteed / emitTerminalNotice.
//   - Notifications and connection-close callbacks never block on h.events; they signal terminal
//     state via h.turnOutcome/h.turnMessage + closing h.turnDone so executeTurn emits the final
//     usage & terminal notice safely before Close() closes h.events.
type codexAppServerHandle struct {
	driver        CodexAppServerDriver
	pool          *codexAppServerPool
	req           worker.StartWorkerReq
	stallInterval time.Duration

	mu                  sync.Mutex
	closed              bool
	closedCh            chan struct{}
	nativeID            string
	handoff             string
	conn                *codexAppServerConn
	dedicatedConn       bool
	threadID            string
	nextTurnSeq         uint64
	completedSeq        uint64
	cancelledSeq        uint64
	turnActive          bool
	turnDispatched      bool
	turnCancelled       bool
	turnTimedOut        bool
	activeTurnID        string
	retiredTurnIDs      map[string]struct{}
	turnDone            chan struct{}
	turnOutcome         string
	turnMessage         string
	startCancelFn       context.CancelFunc
	streamedBytes       map[string]int
	droppedDeltaItems   map[string]bool
	textBuffering       bool
	pendingTextRecovery []string
	cmdTextByItem       map[string]string
	turnStartTotals     codexTokenTotals
	latestTotals        codexTokenTotals
	latestLastUsage     codexTokenTotals
	contextWindow       int64
	hasTurnUsage        bool
	needUsageBaseline   bool

	// Owned native subagent state (strictly isolated from parent turn & token totals).
	childRunsByThread  map[string]*codexChildRunState
	collabPromptByCall map[string]string
	childReadSem       chan struct{}
	childPollTrigger   chan struct{}
	childPollerStarted bool
	childPollCtx       context.Context
	childPollCancel    context.CancelFunc
	childReadInterval  time.Duration
	childReadTimeout   time.Duration

	lastEventUnixNs atomic.Int64
	promptSem       chan struct{}
	events          chan core.CanonicalEvent
	wg              sync.WaitGroup
}

func newCodexAppServerHandle(driver CodexAppServerDriver, pool *codexAppServerPool, req worker.StartWorkerReq) *codexAppServerHandle {
	childPollCtx, childPollCancel := context.WithCancel(context.Background())
	return &codexAppServerHandle{
		driver:             driver,
		pool:               pool,
		req:                req,
		stallInterval:      configuredStallNoticeInterval(),
		nativeID:           req.NativeSessionID,
		handoff:            req.HandoffContext,
		closedCh:           make(chan struct{}),
		events:             make(chan core.CanonicalEvent, 1024),
		promptSem:          make(chan struct{}, 1),
		retiredTurnIDs:     make(map[string]struct{}),
		streamedBytes:      make(map[string]int),
		droppedDeltaItems:  make(map[string]bool),
		cmdTextByItem:      make(map[string]string),
		childRunsByThread:  make(map[string]*codexChildRunState),
		collabPromptByCall: make(map[string]string),
		childReadSem:       make(chan struct{}, codexChildReadMaxConcurrency),
		childPollTrigger:   make(chan struct{}, 1),
		childPollCtx:       childPollCtx,
		childPollCancel:    childPollCancel,
		childReadInterval:  codexChildReadDefaultInterval,
		childReadTimeout:   codexChildReadDefaultTimeout,
	}
}

func (h *codexAppServerHandle) Prompt(_ context.Context, input worker.PromptInput) error {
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

		h.executeTurn(seq, promptText, attachments)
	}()
	return nil
}

func (h *codexAppServerHandle) executeTurn(seq uint64, promptText string, attachments []core.Attachment) {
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
	initCtx, initCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer initCancel()

	turnDone := make(chan struct{})
	h.turnActive = true
	h.turnDispatched = false
	h.turnCancelled = false
	h.turnTimedOut = false
	h.activeTurnID = ""
	h.turnDone = turnDone
	h.turnOutcome = ""
	h.turnMessage = ""
	h.startCancelFn = initCancel
	h.streamedBytes = make(map[string]int)
	h.droppedDeltaItems = make(map[string]bool)
	h.textBuffering = false
	h.pendingTextRecovery = nil
	h.cmdTextByItem = make(map[string]string)
	h.turnStartTotals = h.latestTotals
	h.hasTurnUsage = false
	h.lastEventUnixNs.Store(time.Now().UnixNano())
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		h.finishTurnLocked("", "")
		h.mu.Unlock()
	}()

	conn, tid, err := h.ensureThread(initCtx)
	if err != nil {
		if h.isClosed() {
			return
		}
		if h.isTurnCancelled(seq) {
			h.emitTerminalNotice("turn interrupted", "interrupted")
			return
		}
		h.emitTerminalNotice(fmt.Sprintf("codex app-server thread init failed: %v", err), "failed")
		return
	}

	if h.isClosed() {
		return
	}
	if h.isTurnCancelled(seq) {
		h.emitTerminalNotice("turn interrupted", "interrupted")
		return
	}

	inputBlocks := []map[string]any{
		{"type": "text", "text": promptText},
	}
	for _, att := range attachments {
		if att.Kind == "image" && strings.TrimSpace(att.Path) != "" {
			inputBlocks = append(inputBlocks, map[string]any{
				"type": "localImage",
				"path": att.Path,
			})
		}
	}

	turnParams := map[string]any{
		"threadId":       tid,
		"input":          inputBlocks,
		"approvalPolicy": "never",
	}
	if wd := strings.TrimSpace(h.req.Workdir); wd != "" {
		turnParams["cwd"] = resolveACPCwd(wd)
	}
	if m := strings.TrimSpace(h.req.Model); m != "" {
		turnParams["model"] = m
	}
	if eff := strings.TrimSpace(h.req.ThinkingLevel); eff != "" {
		turnParams["effort"] = eff
	}

	// Mark turn as dispatched BEFORE calling turn/start so Cancel() waits to reconcile
	// the server-assigned turnId and sends turn/interrupt instead of orphaning a live turn.
	h.mu.Lock()
	if h.closed || h.turnCancelled || seq <= h.cancelledSeq {
		h.mu.Unlock()
		if !h.isClosed() {
			h.emitTerminalNotice("turn interrupted", "interrupted")
		}
		return
	}
	h.turnDispatched = true
	h.startCancelFn = nil
	h.mu.Unlock()

	callCtx, callCancel := context.WithTimeout(context.Background(), 30*time.Second)

	type turnStartResult struct {
		turnID string
		err    error
	}
	startCh := make(chan turnStartResult, 1)
	go func() {
		var startRes struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		err := conn.Call(callCtx, "turn/start", turnParams, &startRes)
		startCh <- turnStartResult{turnID: startRes.Turn.ID, err: err}
	}()

	// Wait for turn/start response OR turnDone (e.g. connection closed or cancel grace timeout).
	// Ownership of callCancel transfers to the background reconciler on early exit so the
	// pending turn/start RPC is NOT cancelled before we receive the server-assigned turnId.
	select {
	case res := <-startCh:
		callCancel()
		if res.err != nil {
			if h.isClosed() {
				return
			}
			if h.isTurnCancelled(seq) {
				h.emitTerminalNotice("turn interrupted", "interrupted")
				return
			}
			h.emitTerminalNotice(fmt.Sprintf("codex app-server turn/start failed: %v", res.err), "failed")
			return
		}
		h.mu.Lock()
		if res.turnID != "" && h.activeTurnID == "" {
			h.activeTurnID = res.turnID
		}
		adoptedID := h.activeTurnID
		cancelledAfterStart := h.turnCancelled || seq <= h.cancelledSeq
		h.mu.Unlock()

		if cancelledAfterStart && adoptedID != "" {
			go sendCodexInterrupt(conn, tid, adoptedID)
		}
	case <-turnDone:
		go func() {
			defer callCancel()
			res := <-startCh
			if res.err == nil && res.turnID != "" {
				h.mu.Lock()
				h.retiredTurnIDs[res.turnID] = struct{}{}
				h.mu.Unlock()
				sendCodexInterrupt(conn, tid, res.turnID)
			}
		}()
		h.concludeTurn(seq, conn, tid)
		return
	case <-h.closedCh:
		go func() {
			defer callCancel()
			res := <-startCh
			if res.err == nil && res.turnID != "" {
				sendCodexInterrupt(conn, tid, res.turnID)
			}
		}()
		return
	}

	stopHeartbeat := h.startStallHeartbeat(turnDone)
	defer stopHeartbeat()

	select {
	case <-turnDone:
	case <-h.closedCh:
		return
	}
	stopHeartbeat()

	h.concludeTurn(seq, conn, tid)
}

func (h *codexAppServerHandle) concludeTurn(seq uint64, conn *codexAppServerConn, tid string) {
	h.mu.Lock()
	closed := h.closed
	timedOut := h.turnTimedOut
	outcome := h.turnOutcome
	msg := h.turnMessage
	cancelled := h.turnCancelled || seq <= h.cancelledSeq
	h.mu.Unlock()

	if timedOut {
		h.quarantineThread(conn, tid)
	}
	if closed {
		return
	}

	h.flushPendingTextRecovery()
	h.emitTurnUsage()

	if outcome == "" {
		if cancelled {
			outcome = "interrupted"
			msg = "turn interrupted"
		} else {
			outcome = "failed"
			msg = "codex turn terminated unexpectedly"
		}
	}
	if cancelled && outcome != "interrupted" {
		outcome = "interrupted"
		msg = "turn interrupted"
	}
	if msg == "" {
		msg = "turn " + outcome
	}
	h.emitTerminalNotice(msg, outcome)
}

func (h *codexAppServerHandle) flushPendingTextRecovery() {
	h.mu.Lock()
	chunks := h.pendingTextRecovery
	h.pendingTextRecovery = nil
	h.mu.Unlock()
	for _, chunk := range chunks {
		if chunk != "" {
			h.emitGuaranteed(core.CanonicalEvent{
				Type:    core.EventWorkerDelta,
				Payload: marshalPayload(map[string]string{"delta": chunk}),
			})
		}
	}
}

func (h *codexAppServerHandle) quarantineThread(conn *codexAppServerConn, tid string) {
	if conn == nil || tid == "" {
		return
	}
	// Invalidate handle state under h.mu BEFORE unregistering so any concurrent
	// child registration fails its post-registration ownership check and cleans up.
	h.mu.Lock()
	if h.conn == conn && h.threadID == tid {
		h.threadID = ""
		h.childRunsByThread = make(map[string]*codexChildRunState)
		h.collabPromptByCall = make(map[string]string)
	}
	h.mu.Unlock()
	conn.unregisterThread(tid, h)
	// Clean up owned child thread listeners on quarantine (NEVER thread/unsubscribe child threads!).
	conn.unregisterAllChildThreads(h)
	if !conn.isClosed() {
		ctx, cancel := context.WithTimeout(context.Background(), codexUnsubscribeTimeout)
		defer cancel()
		_ = conn.Call(ctx, "thread/unsubscribe", map[string]any{"threadId": tid}, nil)
	}
}

func sendCodexInterrupt(conn *codexAppServerConn, tid, turnID string) {
	if conn == nil || tid == "" || turnID == "" || conn.isClosed() {
		return
	}
	intCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = conn.Call(intCtx, "turn/interrupt", map[string]any{
		"threadId": tid,
		"turnId":   turnID,
	}, nil)
}

func buildCodexExtraDirsConfig(cwd string, extraDirs []string) map[string]any {
	var roots []string
	for _, d := range extraDirs {
		d = strings.TrimSpace(d)
		if d != "" && d != cwd {
			roots = append(roots, d)
		}
	}
	if len(roots) == 0 {
		return nil
	}
	return map[string]any{
		"sandbox_workspace_write": map[string]any{
			"writable_roots": roots,
		},
	}
}

func (h *codexAppServerHandle) ensureThread(ctx context.Context) (*codexAppServerConn, string, error) {
	h.mu.Lock()
	curConn := h.conn
	curTID := h.threadID
	nativeID := h.nativeID
	reqCopy := h.req
	h.mu.Unlock()

	if curConn != nil && !curConn.isClosed() && curTID != "" {
		return curConn, curTID, nil
	}

	cfg := h.driver.BuildAppServerConfig(reqCopy)
	if len(reqCopy.ExtraEnv) > 0 {
		cfg.ExtraEnv = append(append([]string(nil), cfg.ExtraEnv...), reqCopy.ExtraEnv...)
	}

	var (
		conn      *codexAppServerConn
		dedicated bool
		err       error
	)
	if cfg.SharedDaemon && h.pool != nil {
		conn, err = h.pool.EnsureConn(ctx, cfg)
	} else {
		dedicated = true
		conn, err = startCodexAppServerConn(ctx, h.driver.Name(), cfg)
	}
	if err != nil {
		return nil, "", err
	}

	cwd := resolveACPCwd(reqCopy.Workdir)
	extraCfg := buildCodexExtraDirsConfig(cwd, reqCopy.ExtraDirs)
	var threadID string
	var isResumed bool

	if nativeID != "" {
		resumeParams := map[string]any{
			"threadId":       nativeID,
			"cwd":            cwd,
			"approvalPolicy": "never",
			"excludeTurns":   true,
		}
		if m := strings.TrimSpace(reqCopy.Model); m != "" {
			resumeParams["model"] = m
		}
		if extraCfg != nil {
			resumeParams["config"] = extraCfg
		}
		var res struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		if err := conn.Call(ctx, "thread/resume", resumeParams, &res); err == nil {
			threadID = strings.TrimSpace(res.Thread.ID)
			if threadID == "" {
				threadID = nativeID
			}
			isResumed = true
		} else {
			if !isNotFoundSessionError(err) {
				if dedicated {
					_ = conn.Close()
				}
				return nil, "", fmt.Errorf("thread/resume %s: %w", nativeID, err)
			}
			h.emitNotice(fmt.Sprintf("原 codex 线程（%s）已失效，已自动新建线程继续", nativeID))
		}
	}

	if threadID == "" {
		startParams := map[string]any{
			"cwd":            cwd,
			"approvalPolicy": "never",
		}
		if m := strings.TrimSpace(reqCopy.Model); m != "" {
			startParams["model"] = m
		}
		if extraCfg != nil {
			startParams["config"] = extraCfg
		}
		var res struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		if err := conn.Call(ctx, "thread/start", startParams, &res); err != nil {
			if dedicated {
				_ = conn.Close()
			}
			return nil, "", fmt.Errorf("thread/start: %w", err)
		}
		threadID = strings.TrimSpace(res.Thread.ID)
		if threadID == "" {
			if dedicated {
				_ = conn.Close()
			}
			return nil, "", fmt.Errorf("thread/start returned empty thread.id")
		}
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		if dedicated {
			_ = conn.Close()
		}
		return nil, "", fmt.Errorf("worker %q is closed", h.driver.Name())
	}
	if h.conn != nil && h.threadID != "" {
		h.conn.unregisterThread(h.threadID, h)
		h.conn.unregisterAllChildThreads(h)
	}
	oldDedicated := h.dedicatedConn
	oldConn := h.conn
	oldTID := h.threadID
	h.conn = conn
	h.dedicatedConn = dedicated
	h.threadID = threadID
	if oldConn != conn {
		h.retiredTurnIDs = make(map[string]struct{})
	}
	if oldConn != conn || oldTID != threadID {
		h.childRunsByThread = make(map[string]*codexChildRunState)
		h.collabPromptByCall = make(map[string]string)
	}
	h.latestTotals = codexTokenTotals{}
	h.turnStartTotals = codexTokenTotals{}
	h.needUsageBaseline = isResumed
	h.mu.Unlock()

	if oldDedicated && oldConn != nil && oldConn != conn {
		_ = oldConn.Close()
	}

	conn.registerThread(threadID, h)
	h.setNativeID(threadID)
	return conn, threadID, nil
}

func (h *codexAppServerHandle) canAutoApprove(conn *codexAppServerConn, turnID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.conn != conn || !h.turnActive || !h.turnDispatched || h.turnCancelled || h.turnTimedOut {
		return false
	}
	if turnID != "" {
		if _, retired := h.retiredTurnIDs[turnID]; retired {
			return false
		}
		if h.activeTurnID != "" && turnID != h.activeTurnID {
			return false
		}
	}
	return true
}

func (h *codexAppServerHandle) onCodexConnClosed(closedConn *codexAppServerConn, err error) {
	h.mu.Lock()
	if h.conn != closedConn {
		h.mu.Unlock()
		closedConn.unregisterAllChildThreads(h)
		return
	}
	h.conn = nil
	h.threadID = ""
	h.childRunsByThread = make(map[string]*codexChildRunState)
	h.collabPromptByCall = make(map[string]string)
	if h.turnActive {
		outcome := "failed"
		msg := err.Error()
		if h.turnCancelled {
			outcome = "interrupted"
			msg = "turn interrupted"
		}
		h.finishTurnLocked(outcome, msg)
	}
	h.mu.Unlock()
	closedConn.unregisterAllChildThreads(h)
}

func (h *codexAppServerHandle) matchesActiveTurn(conn *codexAppServerConn, turnID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.conn != conn || !h.turnActive || !h.turnDispatched || h.turnTimedOut {
		return false
	}
	if turnID != "" {
		if _, retired := h.retiredTurnIDs[turnID]; retired {
			return false
		}
		if h.activeTurnID != "" && turnID != h.activeTurnID {
			return false
		}
	}
	return true
}

func (h *codexAppServerHandle) onCodexNotification(conn *codexAppServerConn, method string, rawParams json.RawMessage) {
	if method == "turn/started" {
		var p struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if json.Unmarshal(rawParams, &p) == nil && p.Turn.ID != "" {
			h.mu.Lock()
			_, retired := h.retiredTurnIDs[p.Turn.ID]
			if !retired && !h.closed && h.conn == conn && h.turnActive && h.turnDispatched && h.activeTurnID == "" {
				h.activeTurnID = p.Turn.ID
				if h.turnCancelled {
					tid := h.threadID
					go sendCodexInterrupt(conn, tid, p.Turn.ID)
				}
			}
			h.mu.Unlock()
		}
		h.lastEventUnixNs.Store(time.Now().UnixNano())
		return
	}

	var turnScope struct {
		TurnID string `json:"turnId"`
		Turn   *struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(rawParams, &turnScope)
	incomingTurnID := turnScope.TurnID
	if incomingTurnID == "" && turnScope.Turn != nil {
		incomingTurnID = turnScope.Turn.ID
	}
	if !h.matchesActiveTurn(conn, incomingTurnID) {
		return
	}
	h.lastEventUnixNs.Store(time.Now().UnixNano())

	switch method {
	case "item/agentMessage/delta":
		var p struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		if json.Unmarshal(rawParams, &p) == nil && p.Delta != "" {
			h.mu.Lock()
			if h.textBuffering || (p.ItemID != "" && h.droppedDeltaItems[p.ItemID]) {
				// Preserve strict cross-item output ordering once any chunk has been buffered.
				if p.ItemID != "" {
					h.droppedDeltaItems[p.ItemID] = true
				}
				h.mu.Unlock()
				return
			}
			h.mu.Unlock()
			delivered := h.emit(core.CanonicalEvent{
				Type:    core.EventWorkerDelta,
				Payload: marshalPayload(map[string]string{"delta": p.Delta}),
			})
			if p.ItemID != "" {
				h.mu.Lock()
				if delivered {
					h.streamedBytes[p.ItemID] += len(p.Delta)
				} else {
					h.droppedDeltaItems[p.ItemID] = true
					h.textBuffering = true
				}
				h.mu.Unlock()
			}
		}

	case "item/commandExecution/outputDelta":
		var p struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		if json.Unmarshal(rawParams, &p) == nil && p.Delta != "" {
			h.mu.Lock()
			cmdStr := h.cmdTextByItem[p.ItemID]
			h.mu.Unlock()
			h.emit(core.CanonicalEvent{
				Type:    core.EventWorkerToolResult,
				Payload: buildToolResultPayload(p.ItemID, "shell", cmdStr, "", "", p.Delta, "running", nil, 0, true),
			})
		}

	case "item/started":
		var p struct {
			Item struct {
				ID        string `json:"id"`
				Type      string `json:"type"`
				Command   string `json:"command"`
				Query     string `json:"query"`
				Server    string `json:"server"`
				Tool      string `json:"tool"`
				Arguments any    `json:"arguments"`
				Changes   []struct {
					Path string `json:"path"`
					Kind any    `json:"kind"`
				} `json:"changes"`
			} `json:"item"`
		}
		if json.Unmarshal(rawParams, &p) != nil {
			return
		}
		switch p.Item.Type {
		case "commandExecution":
			if p.Item.ID != "" {
				h.mu.Lock()
				h.cmdTextByItem[p.Item.ID] = p.Item.Command
				h.mu.Unlock()
			}
			h.emit(core.CanonicalEvent{
				Type:    core.EventWorkerToolCall,
				Payload: buildToolCallPayload(p.Item.ID, "shell", nil, p.Item.Command, "", ""),
			})
		case "fileChange":
			paths := formatCodexV2ChangePaths(p.Item.Changes)
			h.emit(core.CanonicalEvent{
				Type:    core.EventWorkerToolCall,
				Payload: buildToolCallPayload(p.Item.ID, "file_change", nil, "", paths, paths),
			})
		case "mcpToolCall":
			name := p.Item.Tool
			if p.Item.Server != "" {
				name = p.Item.Server + "/" + p.Item.Tool
			}
			argsMap, _ := p.Item.Arguments.(map[string]any)
			h.emit(core.CanonicalEvent{
				Type:    core.EventWorkerToolCall,
				Payload: buildToolCallPayload(p.Item.ID, "mcp:"+name, argsMap, "", "", ""),
			})
		case "webSearch":
			h.emit(core.CanonicalEvent{
				Type:    core.EventWorkerToolCall,
				Payload: buildToolCallPayload(p.Item.ID, "web_search", map[string]any{"query": p.Item.Query}, "", "", p.Item.Query),
			})
		case "collabAgentToolCall":
			h.handleCodexCollabItem(conn, rawParams, false)
		case "subAgentActivity":
			h.handleCodexSubAgentActivity(conn, rawParams, false)
		}

	case "item/completed":
		var p struct {
			Item struct {
				ID                 string `json:"id"`
				Type               string `json:"type"`
				Text               string `json:"text"`
				Command            string `json:"command"`
				AggregatedOutput   string `json:"aggregatedOutput"`
				ExitCode           *int   `json:"exitCode"`
				DurationMs         int64  `json:"durationMs"`
				Status             string `json:"status"`
				Query              string `json:"query"`
				Server             string `json:"server"`
				Tool               string `json:"tool"`
				Result             any    `json:"result"`
				Error              any    `json:"error"`
				SavedPath          string `json:"savedPath"`
				SavedPathSnake     string `json:"saved_path"`
				RevisedPrompt      string `json:"revisedPrompt"`
				RevisedPromptSnake string `json:"revised_prompt"`
				Changes            []struct {
					Path string `json:"path"`
					Kind any    `json:"kind"`
				} `json:"changes"`
			} `json:"item"`
		}
		if json.Unmarshal(rawParams, &p) != nil {
			return
		}
		switch p.Item.Type {
		case "agentMessage":
			h.mu.Lock()
			deliveredBytes := h.streamedBytes[p.Item.ID]
			hadDropped := h.droppedDeltaItems[p.Item.ID]
			buffering := h.textBuffering
			delete(h.streamedBytes, p.Item.ID)
			delete(h.droppedDeltaItems, p.Item.ID)
			var missing string
			if p.Item.Text != "" {
				if deliveredBytes == 0 {
					missing = p.Item.Text
				} else if hadDropped && len(p.Item.Text) > deliveredBytes {
					missing = p.Item.Text[deliveredBytes:]
				}
			}
			if missing != "" && (hadDropped || buffering) {
				// Queue in FIFO order for guaranteed flush in concludeTurn.
				h.textBuffering = true
				h.pendingTextRecovery = append(h.pendingTextRecovery, missing)
				h.mu.Unlock()
				return
			}
			h.mu.Unlock()
			if missing != "" {
				if !h.emit(core.CanonicalEvent{
					Type:    core.EventWorkerDelta,
					Payload: marshalPayload(map[string]string{"delta": missing}),
				}) {
					h.mu.Lock()
					h.textBuffering = true
					h.pendingTextRecovery = append(h.pendingTextRecovery, missing)
					h.mu.Unlock()
				}
			}
		case "commandExecution":
			h.mu.Lock()
			delete(h.cmdTextByItem, p.Item.ID)
			h.mu.Unlock()
			status := "success"
			if strings.EqualFold(p.Item.Status, "failed") || strings.EqualFold(p.Item.Status, "declined") || (p.Item.ExitCode != nil && *p.Item.ExitCode != 0) {
				status = "error"
			}
			h.emit(core.CanonicalEvent{
				Type:    core.EventWorkerToolResult,
				Payload: buildToolResultPayload(p.Item.ID, "shell", p.Item.Command, "", "", p.Item.AggregatedOutput, status, p.Item.ExitCode, p.Item.DurationMs, false),
			})
		case "fileChange":
			var lines []string
			for _, ch := range p.Item.Changes {
				k := extractAnyText(ch.Kind)
				if k == "" {
					k = "update"
				}
				lines = append(lines, fmt.Sprintf("[%s] %s", k, ch.Path))
			}
			paths := formatCodexV2ChangePaths(p.Item.Changes)
			status := "success"
			if strings.EqualFold(p.Item.Status, "failed") || strings.EqualFold(p.Item.Status, "declined") {
				status = "error"
			}
			h.emit(core.CanonicalEvent{
				Type:    core.EventWorkerToolResult,
				Payload: buildToolResultPayload(p.Item.ID, "file_change", "", paths, paths, strings.Join(lines, "\n"), status, nil, 0, false),
			})
		case "mcpToolCall":
			name := p.Item.Tool
			if p.Item.Server != "" {
				name = p.Item.Server + "/" + p.Item.Tool
			}
			status := "success"
			out := extractAnyText(p.Item.Result)
			if p.Item.Error != nil || strings.EqualFold(p.Item.Status, "failed") {
				status = "error"
				if errTxt := extractAnyText(p.Item.Error); errTxt != "" {
					out = errTxt
				}
			}
			h.emit(core.CanonicalEvent{
				Type:    core.EventWorkerToolResult,
				Payload: buildToolResultPayload(p.Item.ID, "mcp:"+name, "", "", name, out, status, nil, 0, false),
			})
		case "webSearch":
			h.emit(core.CanonicalEvent{
				Type:    core.EventWorkerToolResult,
				Payload: buildToolResultPayload(p.Item.ID, "web_search", "", "", p.Item.Query, p.Item.Query, "success", nil, 0, false),
			})
		case "imageGeneration", "image_generation", "extension", "Extension":
			saved := firstNonEmpty(p.Item.SavedPath, p.Item.SavedPathSnake)
			if saved != "" {
				kind, _ := DetectMediaKind(saved)
				prompt := firstNonEmpty(p.Item.RevisedPrompt, p.Item.RevisedPromptSnake)
				h.emit(BuildMediaEvent(p.Item.ID, kind, saved, "", prompt))
			}
		case "collabAgentToolCall":
			h.handleCodexCollabItem(conn, rawParams, true)
		case "subAgentActivity":
			h.handleCodexSubAgentActivity(conn, rawParams, true)
		}

	case "thread/tokenUsage/updated":
		var p struct {
			TokenUsage struct {
				Total              codexTokenTotals `json:"total"`
				Last               codexTokenTotals `json:"last"`
				ModelContextWindow int64            `json:"modelContextWindow"`
			} `json:"tokenUsage"`
		}
		if json.Unmarshal(rawParams, &p) == nil {
			h.mu.Lock()
			if h.needUsageBaseline {
				// Reconstruct historical pre-turn cumulative baseline on resumed threads so
				// historical tokens are never re-billed as live usage on this turn.
				h.turnStartTotals = subTotalsClamped(p.TokenUsage.Total, p.TokenUsage.Last)
				h.needUsageBaseline = false
			}
			h.latestTotals = p.TokenUsage.Total
			h.latestLastUsage = p.TokenUsage.Last
			if p.TokenUsage.ModelContextWindow > 0 {
				h.contextWindow = p.TokenUsage.ModelContextWindow
			}
			h.hasTurnUsage = true
			h.mu.Unlock()
		}

	case "turn/completed":
		var p struct {
			Turn struct {
				ID     string `json:"id"`
				Status string `json:"status"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			} `json:"turn"`
		}
		_ = json.Unmarshal(rawParams, &p)

		st := strings.ToLower(strings.TrimSpace(p.Turn.Status))
		outcome := "completed"
		msg := "turn completed"
		switch st {
		case "interrupted", "cancelled", "canceled":
			outcome = "interrupted"
			msg = "turn interrupted"
		case "failed", "error":
			outcome = "failed"
			if p.Turn.Error != nil && strings.TrimSpace(p.Turn.Error.Message) != "" {
				msg = "codex failed: " + p.Turn.Error.Message
			} else {
				msg = "codex failed"
			}
		}

		// Record outcome and close turnDone under lock; executeTurn emits usage & terminal notice.
		h.mu.Lock()
		if !h.closed && h.conn == conn && h.turnActive && (p.Turn.ID == "" || h.activeTurnID == "" || p.Turn.ID == h.activeTurnID) {
			h.finishTurnLocked(outcome, msg)
		}
		h.mu.Unlock()
	}
}

func formatCodexV2ChangePaths(changes []struct {
	Path string `json:"path"`
	Kind any    `json:"kind"`
}) string {
	var paths []string
	for _, ch := range changes {
		if ch.Path != "" {
			paths = append(paths, ch.Path)
		}
	}
	return strings.Join(paths, ", ")
}

func (h *codexAppServerHandle) emitTurnUsage() {
	h.mu.Lock()
	if !h.hasTurnUsage {
		h.mu.Unlock()
		return
	}
	cur := h.latestTotals
	base := h.turnStartTotals
	last := h.latestLastUsage
	win := h.contextWindow
	model := h.req.Model
	h.hasTurnUsage = false
	h.mu.Unlock()

	deltaIn := cur.InputTokens - base.InputTokens
	deltaCacheRead := cur.CachedInputTokens - base.CachedInputTokens
	deltaCacheWrite := cur.CacheWriteInputTokens - base.CacheWriteInputTokens
	deltaOut := cur.OutputTokens - base.OutputTokens
	deltaReason := cur.ReasoningOutputTokens - base.ReasoningOutputTokens
	if deltaIn < 0 || deltaOut < 0 {
		deltaIn = last.InputTokens
		deltaCacheRead = last.CachedInputTokens
		deltaCacheWrite = last.CacheWriteInputTokens
		deltaOut = last.OutputTokens
		deltaReason = last.ReasoningOutputTokens
	}
	uncached := deltaIn - deltaCacheRead - deltaCacheWrite
	if uncached < 0 {
		uncached = deltaIn
	}
	if ev, ok := buildUsageEvent(h.driver.Name(), model, core.TokenUsage{
		UncachedInput: uncached,
		CacheRead:     deltaCacheRead,
		CacheWrite:    deltaCacheWrite,
		Output:        deltaOut,
		Reasoning:     deltaReason,
		ContextTokens: last.InputTokens,
		ContextWindow: win,
	}); ok {
		h.emitGuaranteed(ev)
	}
}

func (h *codexAppServerHandle) finishTurnLocked(outcome, msg string) {
	if h.turnOutcome == "" && outcome != "" {
		h.turnOutcome = outcome
		h.turnMessage = msg
	}
	if h.activeTurnID != "" {
		h.retiredTurnIDs[h.activeTurnID] = struct{}{}
	}
	h.turnActive = false
	h.turnDispatched = false
	h.activeTurnID = ""
	h.startCancelFn = nil
	if h.turnDone != nil {
		close(h.turnDone)
		h.turnDone = nil
	}
}

func (h *codexAppServerHandle) startStallHeartbeat(done <-chan struct{}) func() {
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

func (h *codexAppServerHandle) isClosed() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closed
}

func (h *codexAppServerHandle) isTurnCancelled(seq uint64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.turnCancelled || seq <= h.cancelledSeq
}

func (h *codexAppServerHandle) setNativeID(id string) {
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

func (h *codexAppServerHandle) emit(ev core.CanonicalEvent) bool {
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

// emitGuaranteed MUST ONLY be called from executeTurn (tracked by h.wg).
func (h *codexAppServerHandle) emitGuaranteed(ev core.CanonicalEvent) {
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

func (h *codexAppServerHandle) emitNotice(msg string) {
	h.emit(core.CanonicalEvent{
		Type:    core.EventSystemNotice,
		Payload: marshalPayload(map[string]string{"message": msg}),
	})
}

func (h *codexAppServerHandle) emitTerminalNotice(msg, outcome string) {
	h.emitGuaranteed(core.CanonicalEvent{
		Type: core.EventSystemNotice,
		Payload: marshalPayload(map[string]string{
			"message": msg,
			"outcome": outcome,
		}),
	})
}

func (h *codexAppServerHandle) RespondApproval(_ context.Context, _ string, _ core.ApprovalDecision) error {
	return fmt.Errorf("worker %q auto-handles approvals in app-server mode", h.driver.Name())
}

func (h *codexAppServerHandle) Cancel(_ context.Context) error {
	h.mu.Lock()
	if !h.turnActive && h.nextTurnSeq <= h.completedSeq {
		h.mu.Unlock()
		return nil
	}
	h.cancelledSeq = h.nextTurnSeq
	var (
		conn        *codexAppServerConn
		tid         string
		turnID      string
		turnDone    chan struct{}
		startCancel context.CancelFunc
		dispatched  bool
	)
	if h.turnActive {
		h.turnCancelled = true
		conn = h.conn
		tid = h.threadID
		turnID = h.activeTurnID
		turnDone = h.turnDone
		startCancel = h.startCancelFn
		dispatched = h.turnDispatched
	}
	h.mu.Unlock()

	if !dispatched && startCancel != nil {
		startCancel()
		return nil
	}
	if conn != nil && tid != "" && turnID != "" {
		go sendCodexInterrupt(conn, tid, turnID)
	}
	if turnDone != nil {
		go func() {
			timer := time.NewTimer(codexInterruptGracePeriod)
			defer timer.Stop()
			select {
			case <-turnDone:
			case <-timer.C:
				h.mu.Lock()
				if !h.closed && h.turnDone == turnDone && h.turnActive {
					h.turnTimedOut = true
					h.finishTurnLocked("interrupted", "turn interrupted")
				}
				h.mu.Unlock()
			case <-h.closedCh:
			}
		}()
	}
	return nil
}

func (h *codexAppServerHandle) NativeSessionID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.nativeID
}

func (h *codexAppServerHandle) Events() <-chan core.CanonicalEvent { return h.events }

func (h *codexAppServerHandle) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	h.cancelledSeq = h.nextTurnSeq
	h.turnCancelled = true
	close(h.closedCh)
	conn := h.conn
	tid := h.threadID
	turnID := h.activeTurnID
	dedicated := h.dedicatedConn
	startCancel := h.startCancelFn
	childPollCancel := h.childPollCancel
	h.conn = nil
	h.threadID = ""
	h.childRunsByThread = make(map[string]*codexChildRunState)
	h.collabPromptByCall = make(map[string]string)
	h.finishTurnLocked("interrupted", "turn interrupted")
	h.mu.Unlock()

	if childPollCancel != nil {
		childPollCancel()
	}
	if startCancel != nil {
		startCancel()
	}
	if conn != nil {
		// Always unregister owned child thread listeners on parent Close;
		// NEVER call thread/unsubscribe on child threads.
		conn.unregisterAllChildThreads(h)
	}
	if conn != nil && tid != "" {
		if turnID != "" && !conn.isClosed() {
			sendCodexInterrupt(conn, tid, turnID)
		}
		conn.unregisterThread(tid, h)
		if !conn.isClosed() {
			ctx, cancel := context.WithTimeout(context.Background(), codexUnsubscribeTimeout)
			_ = conn.Call(ctx, "thread/unsubscribe", map[string]any{"threadId": tid}, nil)
			cancel()
		}
	}
	h.wg.Wait()
	if dedicated && conn != nil {
		_ = conn.Close()
	}
	close(h.events)
	return nil
}

// --- Codex app-server native subagent observability (collab items + isolated child threads + async thread/read) ---

type codexChildItemSeen struct {
	started   bool
	completed bool
}

type codexChildRunState struct {
	runID           string
	nativeID        string // child threadId
	parentCallID    string
	title           string
	task            string
	status          string
	latestStep      string
	stepCount       int
	summary         string
	errMsg          string
	revision        uint64
	startedAt       time.Time
	lastEmitAt      time.Time
	lastEmitStatus  string
	lastEmitStep    string
	lastEmitCount   int
	lastEmitSummary string
	lastEmitErr     string

	// Isolated child turn/item tracking (never touches parent handle state).
	activeTurnID  string
	streamedBytes map[string]int
	cmdTextByItem map[string]string
	seenItems     map[string]*codexChildItemSeen

	// Bounded async single-flight thread/read state.
	registered        bool
	receivedLiveNotif bool
	readInFlight      bool
	readNeeded        bool
	readPending       bool
	finalReadDone     bool
	readDisabled      bool
	lastReadAt        time.Time
}

func (st *codexChildRunState) getSeen(itemID string) *codexChildItemSeen {
	if itemID == "" {
		return &codexChildItemSeen{}
	}
	if st.seenItems == nil {
		st.seenItems = make(map[string]*codexChildItemSeen)
	}
	seen, ok := st.seenItems[itemID]
	if !ok {
		seen = &codexChildItemSeen{}
		st.seenItems[itemID] = seen
	}
	return seen
}

type codexCollabStateWire struct {
	Status  string `json:"status"`
	Message any    `json:"message"`
}

func normalizeCodexCollabTool(tool string) string {
	switch strings.ToLower(strings.TrimSpace(tool)) {
	case "spawnagent", "spawn_agent":
		return "spawnAgent"
	case "wait", "waitagent", "wait_agent":
		return "wait"
	case "sendinput", "send_input":
		return "sendInput"
	case "closeagent", "close_agent":
		return "closeAgent"
	case "resumeagent", "resume_agent":
		return "resumeAgent"
	default:
		return strings.TrimSpace(tool)
	}
}

func mapCodexCollabStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return ""
	case "pendinginit", "pending_init", "pending", "starting":
		return "starting"
	case "running", "inprogress", "in_progress", "active":
		return "running"
	case "completed", "done", "succeeded", "success":
		return "completed"
	case "errored", "error", "failed":
		return "failed"
	case "interrupted", "shutdown", "cancelled", "canceled", "aborted":
		return "cancelled"
	case "notfound", "not_found":
		return "unknown"
	default:
		return "unknown"
	}
}

func isCodexTrustedSpawnSource(srcType, parentThreadID, expectedParentThreadID string) bool {
	switch strings.ToLower(strings.TrimSpace(srcType)) {
	case "threadspawn", "thread_spawn", "threadspawnsubagentsource":
	default:
		return false
	}
	if parentThreadID != "" && expectedParentThreadID != "" && parentThreadID != expectedParentThreadID {
		return false
	}
	return true
}

func (h *codexAppServerHandle) newChildRunStateLocked(childTID, parentCallID, prompt string, now time.Time) *codexChildRunState {
	task := truncateMsg(strings.TrimSpace(prompt), 300)
	title := "Codex Subagent"
	if task != "" {
		firstLine := strings.SplitN(task, "\n", 2)[0]
		title = truncateMsg(strings.TrimSpace(firstLine), 80)
	}
	return &codexChildRunState{
		runID:         newNativeSubagentRunID("codex"),
		nativeID:      childTID,
		parentCallID:  parentCallID,
		title:         title,
		task:          task,
		status:        "starting",
		startedAt:     now,
		streamedBytes: make(map[string]int),
		cmdTextByItem: make(map[string]string),
		seenItems:     make(map[string]*codexChildItemSeen),
		readNeeded:    true,
	}
}

func (h *codexAppServerHandle) maybeBuildCodexChildLifecycleLocked(st *codexChildRunState, now time.Time, force bool) (core.CanonicalEvent, bool) {
	statusChanged := st.status != st.lastEmitStatus
	contentChanged := st.latestStep != st.lastEmitStep ||
		st.stepCount != st.lastEmitCount ||
		st.summary != st.lastEmitSummary ||
		st.errMsg != st.lastEmitErr
	shouldEmit := force || st.revision == 0 || statusChanged ||
		(contentChanged && now.Sub(st.lastEmitAt) >= subagentLifecycleThrottle)
	if !shouldEmit {
		return core.CanonicalEvent{}, false
	}
	st.revision++
	st.lastEmitAt = now
	st.lastEmitStatus = st.status
	st.lastEmitStep = st.latestStep
	st.lastEmitCount = st.stepCount
	st.lastEmitSummary = st.summary
	st.lastEmitErr = st.errMsg

	dur := now.Sub(st.startedAt).Milliseconds()
	if dur < 0 {
		dur = 0
	}
	snap := core.SubagentLifecyclePayload{
		SubagentRunRef: core.SubagentRunRef{
			RunID:           st.runID,
			ParentSessionID: h.req.SessionID,
			ParentCallID:    st.parentCallID,
			Kind:            core.SubagentKindNative,
			Engine:          "codex",
			NativeID:        st.nativeID,
		},
		Revision:   st.revision,
		Title:      st.title,
		Task:       st.task,
		Status:     st.status,
		LatestStep: truncateMsg(st.latestStep, 160),
		StepCount:  st.stepCount,
		DurationMs: dur,
		Summary:    truncateMsg(st.summary, 1000),
		Error:      truncateMsg(st.errMsg, 400),
		Depth:      1,
		ReadOnly:   true,
		ObservedAt: now,
	}
	return core.CanonicalEvent{
		Type:      core.EventSubagentLifecycle,
		Timestamp: now,
		Payload:   marshalPayload(snap),
	}, true
}

func wrapCodexSubagentEvent(st *codexChildRunState, innerType core.EventType, payload json.RawMessage, now time.Time) core.CanonicalEvent {
	return core.CanonicalEvent{
		Type:      core.EventSubagentEvent,
		Timestamp: now,
		Payload: marshalPayload(core.SubagentInnerEventPayload{
			RunID:     st.runID,
			NativeID:  st.nativeID,
			Engine:    "codex",
			InnerType: innerType,
			Payload:   payload,
		}),
	}
}

func (h *codexAppServerHandle) handleCodexCollabItem(conn *codexAppServerConn, rawParams json.RawMessage, completed bool) {
	var p struct {
		Item struct {
			ID                string                          `json:"id"`
			Type              string                          `json:"type"`
			Tool              string                          `json:"tool"`
			Status            string                          `json:"status"`
			Prompt            string                          `json:"prompt"`
			SenderThreadID    string                          `json:"senderThreadId"`
			ReceiverThreadIDs []string                        `json:"receiverThreadIds"`
			AgentsStates      map[string]codexCollabStateWire `json:"agentsStates"`
		} `json:"item"`
	}
	if json.Unmarshal(rawParams, &p) != nil {
		return
	}

	tool := normalizeCodexCollabTool(p.Item.Tool)
	now := time.Now().UTC()

	type pendingChildReg struct {
		tid string
		st  *codexChildRunState
	}
	var (
		newRegs     []pendingChildReg
		toEmitByTID = make(map[string]core.CanonicalEvent)
		orderedTIDs []string
		needTrigger bool
	)

	h.mu.Lock()
	if h.closed || h.conn != conn {
		h.mu.Unlock()
		return
	}
	if p.Item.SenderThreadID != "" && h.threadID != "" && p.Item.SenderThreadID != h.threadID {
		h.mu.Unlock()
		return
	}

	prompt := strings.TrimSpace(p.Item.Prompt)
	if tool == "spawnAgent" && p.Item.ID != "" {
		if prompt != "" {
			h.collabPromptByCall[p.Item.ID] = prompt
		} else if cached := h.collabPromptByCall[p.Item.ID]; cached != "" {
			prompt = cached
		}
		if completed {
			delete(h.collabPromptByCall, p.Item.ID)
		}
	}

	tidSet := make(map[string]struct{}, len(p.Item.ReceiverThreadIDs)+len(p.Item.AgentsStates))
	for _, tid := range p.Item.ReceiverThreadIDs {
		tid = strings.TrimSpace(tid)
		if tid != "" && tid != h.threadID {
			tidSet[tid] = struct{}{}
		}
	}
	for tid := range p.Item.AgentsStates {
		tid = strings.TrimSpace(tid)
		if tid != "" && tid != h.threadID {
			tidSet[tid] = struct{}{}
		}
	}
	orderedTIDs = make([]string, 0, len(tidSet))
	for tid := range tidSet {
		orderedTIDs = append(orderedTIDs, tid)
	}
	sort.Strings(orderedTIDs)

	for _, childTID := range orderedTIDs {
		st := h.childRunsByThread[childTID]
		if st == nil {
			// Strict ownership rule: ONLY establish new RunID ownership from spawnAgent,
			// NEVER from arbitrary wait/sendInput/closeAgent references.
			if tool != "spawnAgent" {
				continue
			}
			st = h.newChildRunStateLocked(childTID, p.Item.ID, prompt, now)
			h.childRunsByThread[childTID] = st
			newRegs = append(newRegs, pendingChildReg{tid: childTID, st: st})
			needTrigger = true
		} else if tool == "spawnAgent" && st.task == "" && prompt != "" {
			st.task = truncateMsg(prompt, 300)
		}

		if wire, ok := p.Item.AgentsStates[childTID]; ok {
			if mapped := mapCodexCollabStatus(wire.Status); mapped != "" {
				st.status = mapped
			}
			if msgText := extractAnyText(wire.Message); msgText != "" {
				switch st.status {
				case "failed":
					st.errMsg = truncateMsg(msgText, 400)
				case "completed":
					st.summary = truncateMsg(msgText, 1000)
				default:
					st.latestStep = truncateMsg(msgText, 160)
				}
			}
		} else if tool == "closeAgent" && completed && !isTerminalSubagentStatus(st.status) {
			st.status = "cancelled"
		} else if tool == "spawnAgent" && completed && strings.EqualFold(p.Item.Status, "failed") && !isTerminalSubagentStatus(st.status) {
			st.status = "failed"
		}

		if tool == "sendInput" && prompt != "" {
			if isTerminalSubagentStatus(st.status) {
				st.status = "running"
				st.finalReadDone = false
			}
			st.latestStep = truncateMsg(prompt, 160)
			if !st.readDisabled {
				if st.readInFlight {
					st.readPending = true
				} else {
					st.readNeeded = true
					needTrigger = true
				}
			}
		}

		if isTerminalSubagentStatus(st.status) && !st.receivedLiveNotif && !st.finalReadDone && !st.readDisabled {
			st.finalReadDone = true
			if st.readInFlight {
				st.readPending = true
			} else {
				st.readNeeded = true
				needTrigger = true
			}
		}

		if ev, ok := h.maybeBuildCodexChildLifecycleLocked(st, now, false); ok {
			toEmitByTID[childTID] = ev
		}
	}

	if needTrigger && len(newRegs) == 0 {
		h.ensureChildPollerLocked()
	}
	h.mu.Unlock()

	rejected := make(map[string]bool)
	activatedAny := false
	for _, reg := range newRegs {
		if !conn.registerChildThread(reg.tid, h) {
			h.mu.Lock()
			if h.childRunsByThread[reg.tid] == reg.st {
				delete(h.childRunsByThread, reg.tid)
			}
			h.mu.Unlock()
			rejected[reg.tid] = true
			continue
		}
		// Re-verify exact state pointer under h.mu so quarantine/reconnect/Close
		// can never leave a leaked child listener or poll an unowned thread.
		h.mu.Lock()
		stillValid := !h.closed && h.conn == conn && h.childRunsByThread[reg.tid] == reg.st
		if stillValid {
			reg.st.registered = true
			activatedAny = true
			h.ensureChildPollerLocked()
		}
		h.mu.Unlock()
		if !stillValid {
			conn.unregisterChildThread(reg.tid, h)
			rejected[reg.tid] = true
		}
	}

	if needTrigger || activatedAny {
		h.nudgeChildPoller()
	}
	for _, tid := range orderedTIDs {
		if rejected[tid] {
			continue
		}
		if ev, ok := toEmitByTID[tid]; ok {
			h.emit(ev)
		}
	}
}

func (h *codexAppServerHandle) handleCodexSubAgentActivity(conn *codexAppServerConn, rawParams json.RawMessage, completed bool) {
	var p struct {
		Item struct {
			ID               string `json:"id"`
			Type             string `json:"type"`
			AgentThreadID    string `json:"agentThreadId"`
			AgentThreadSnake string `json:"agent_thread_id"`
			ThreadID         string `json:"threadId"`
			ThreadIDSnake    string `json:"thread_id"`
			Kind             string `json:"kind"`
			Status           string `json:"status"`
			Message          any    `json:"message"`
			Prompt           string `json:"prompt"`
			Source           *struct {
				Type              string `json:"type"`
				Kind              string `json:"kind"`
				ParentThreadID    string `json:"parentThreadId"`
				ParentThreadSnake string `json:"parent_thread_id"`
			} `json:"source"`
			SubAgentSource *struct {
				Type              string `json:"type"`
				Kind              string `json:"kind"`
				ParentThreadID    string `json:"parentThreadId"`
				ParentThreadSnake string `json:"parent_thread_id"`
			} `json:"subAgentSource"`
		} `json:"item"`
	}
	if json.Unmarshal(rawParams, &p) != nil {
		return
	}
	childTID := firstNonEmptyAny(p.Item.AgentThreadID, p.Item.AgentThreadSnake, p.Item.ThreadID, p.Item.ThreadIDSnake)
	if childTID == "" {
		return
	}

	now := time.Now().UTC()
	var (
		newState    *codexChildRunState
		lifeEv      core.CanonicalEvent
		emitLife    bool
		needTrigger bool
	)

	h.mu.Lock()
	if h.closed || h.conn != conn || childTID == h.threadID {
		h.mu.Unlock()
		return
	}

	st := h.childRunsByThread[childTID]
	if st == nil {
		trustedSpawn := false
		if src := p.Item.Source; src != nil {
			trustedSpawn = isCodexTrustedSpawnSource(
				firstNonEmpty(src.Type, src.Kind),
				firstNonEmpty(src.ParentThreadID, src.ParentThreadSnake),
				h.threadID,
			)
		}
		if !trustedSpawn && p.Item.SubAgentSource != nil {
			src := p.Item.SubAgentSource
			trustedSpawn = isCodexTrustedSpawnSource(
				firstNonEmpty(src.Type, src.Kind),
				firstNonEmpty(src.ParentThreadID, src.ParentThreadSnake),
				h.threadID,
			)
		}
		if !trustedSpawn {
			h.mu.Unlock()
			return
		}
		st = h.newChildRunStateLocked(childTID, p.Item.ID, p.Item.Prompt, now)
		h.childRunsByThread[childTID] = st
		newState = st
		needTrigger = true
	}

	if mapped := mapCodexCollabStatus(p.Item.Status); mapped != "" {
		st.status = mapped
	} else if st.status == "starting" {
		st.status = "running"
	}

	kind := strings.TrimSpace(p.Item.Kind)
	msg := extractAnyText(p.Item.Message)
	if !completed && kind != "" {
		lowerKind := strings.ToLower(kind)
		if strings.Contains(lowerKind, "tool") || strings.Contains(lowerKind, "command") || strings.Contains(lowerKind, "exec") {
			st.stepCount++
		}
	}
	if msg != "" {
		switch st.status {
		case "failed":
			st.errMsg = truncateMsg(msg, 400)
		case "completed":
			st.summary = truncateMsg(msg, 1000)
		default:
			st.latestStep = truncateMsg(msg, 160)
		}
	} else if kind != "" && st.latestStep == "" {
		st.latestStep = truncateMsg(kind, 160)
	}

	if isTerminalSubagentStatus(st.status) && !st.receivedLiveNotif && !st.finalReadDone && !st.readDisabled {
		st.finalReadDone = true
		if st.readInFlight {
			st.readPending = true
		} else {
			st.readNeeded = true
			needTrigger = true
		}
	}

	lifeEv, emitLife = h.maybeBuildCodexChildLifecycleLocked(st, now, false)
	if needTrigger && newState == nil {
		h.ensureChildPollerLocked()
	}
	h.mu.Unlock()

	activated := false
	if newState != nil {
		if !conn.registerChildThread(childTID, h) {
			h.mu.Lock()
			if h.childRunsByThread[childTID] == newState {
				delete(h.childRunsByThread, childTID)
			}
			h.mu.Unlock()
			return
		}
		h.mu.Lock()
		stillValid := !h.closed && h.conn == conn && h.childRunsByThread[childTID] == newState
		if stillValid {
			newState.registered = true
			activated = true
			h.ensureChildPollerLocked()
		}
		h.mu.Unlock()
		if !stillValid {
			conn.unregisterChildThread(childTID, h)
			return
		}
	}
	if needTrigger || activated {
		h.nudgeChildPoller()
	}
	if emitLife {
		h.emit(lifeEv)
	}
}

// onCodexChildNotification handles notifications routed to an owned child subagent thread.
// Strictly decode & non-blocking dispatch only: NEVER calls conn.Call and NEVER mutates
// parent turn state (activeTurnID/turnDone/turnOutcome) or parent token totals (latestTotals).
func (h *codexAppServerHandle) onCodexChildNotification(conn *codexAppServerConn, childTID, method string, rawParams json.RawMessage) {
	now := time.Now().UTC()
	var toEmit []core.CanonicalEvent

	h.mu.Lock()
	if h.closed || h.conn != conn {
		h.mu.Unlock()
		return
	}
	st := h.childRunsByThread[childTID]
	if st == nil {
		h.mu.Unlock()
		return
	}
	st.receivedLiveNotif = true
	h.lastEventUnixNs.Store(now.UnixNano())

	switch method {
	case "turn/started":
		var p struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if json.Unmarshal(rawParams, &p) == nil && p.Turn.ID != "" {
			st.activeTurnID = p.Turn.ID
		}
		if st.status == "" || st.status == "starting" {
			st.status = "running"
		}
		if ev, ok := h.maybeBuildCodexChildLifecycleLocked(st, now, false); ok {
			toEmit = append(toEmit, ev)
		}

	case "item/agentMessage/delta":
		var p struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		if json.Unmarshal(rawParams, &p) == nil && p.Delta != "" {
			if st.status == "" || st.status == "starting" {
				st.status = "running"
			}
			if p.ItemID != "" {
				st.streamedBytes[p.ItemID] += len(p.Delta)
			}
			toEmit = append(toEmit, wrapCodexSubagentEvent(st, core.EventWorkerDelta, marshalPayload(map[string]string{"delta": p.Delta}), now))
			if st.latestStep == "" {
				if trimmed := strings.TrimSpace(p.Delta); trimmed != "" {
					st.latestStep = truncateMsg(trimmed, 160)
				}
			}
			if ev, ok := h.maybeBuildCodexChildLifecycleLocked(st, now, false); ok {
				toEmit = append(toEmit, ev)
			}
		}

	case "item/commandExecution/outputDelta":
		var p struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		if json.Unmarshal(rawParams, &p) == nil && p.Delta != "" {
			cmdStr := st.cmdTextByItem[p.ItemID]
			toEmit = append(toEmit, wrapCodexSubagentEvent(
				st,
				core.EventWorkerToolResult,
				buildToolResultPayload(p.ItemID, "shell", cmdStr, "", "", p.Delta, "running", nil, 0, true),
				now,
			))
		}

	case "item/started":
		var p struct {
			Item codexThreadItemWire `json:"item"`
		}
		if json.Unmarshal(rawParams, &p) == nil {
			if st.status == "" || st.status == "starting" {
				st.status = "running"
			}
			toEmit = append(toEmit, h.recordCodexChildItemStartedLocked(st, &p.Item, now)...)
			if ev, ok := h.maybeBuildCodexChildLifecycleLocked(st, now, false); ok {
				toEmit = append(toEmit, ev)
			}
		}

	case "item/completed":
		var p struct {
			Item codexThreadItemWire `json:"item"`
		}
		if json.Unmarshal(rawParams, &p) == nil {
			toEmit = append(toEmit, h.recordCodexChildItemCompletedLocked(st, &p.Item, now)...)
			if ev, ok := h.maybeBuildCodexChildLifecycleLocked(st, now, false); ok {
				toEmit = append(toEmit, ev)
			}
		}

	case "thread/tokenUsage/updated":
		// Explicitly ignored on child threads so child token totals NEVER pollute parent baseline.

	case "turn/completed":
		var p struct {
			Turn struct {
				ID     string `json:"id"`
				Status string `json:"status"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			} `json:"turn"`
		}
		_ = json.Unmarshal(rawParams, &p)

		outcome := "completed"
		msg := "subagent turn completed"
		switch strings.ToLower(strings.TrimSpace(p.Turn.Status)) {
		case "interrupted", "cancelled", "canceled":
			outcome = "interrupted"
			msg = "subagent turn interrupted"
			st.status = "cancelled"
		case "failed", "error":
			outcome = "failed"
			if p.Turn.Error != nil && strings.TrimSpace(p.Turn.Error.Message) != "" {
				msg = "codex subagent failed: " + strings.TrimSpace(p.Turn.Error.Message)
				st.errMsg = truncateMsg(strings.TrimSpace(p.Turn.Error.Message), 400)
			} else {
				msg = "codex subagent failed"
			}
			st.status = "failed"
		default:
			st.status = "completed"
		}
		toEmit = append(toEmit, wrapCodexSubagentEvent(st, core.EventSystemNotice, marshalPayload(map[string]string{
			"message": msg,
			"outcome": outcome,
		}), now))
		if ev, ok := h.maybeBuildCodexChildLifecycleLocked(st, now, true); ok {
			toEmit = append(toEmit, ev)
		}
	}
	h.mu.Unlock()

	for _, ev := range toEmit {
		h.emit(ev)
	}
}

type codexThreadItemWire struct {
	ID               string `json:"id"`
	Type             string `json:"type"`
	Text             string `json:"text"`
	Command          string `json:"command"`
	AggregatedOutput string `json:"aggregatedOutput"`
	ExitCode         *int   `json:"exitCode"`
	DurationMs       int64  `json:"durationMs"`
	Status           string `json:"status"`
	Query            string `json:"query"`
	Server           string `json:"server"`
	Tool             string `json:"tool"`
	Arguments        any    `json:"arguments"`
	Result           any    `json:"result"`
	Error            any    `json:"error"`
	Changes          []struct {
		Path string `json:"path"`
		Kind any    `json:"kind"`
	} `json:"changes"`
}

func (h *codexAppServerHandle) recordCodexChildItemStartedLocked(st *codexChildRunState, item *codexThreadItemWire, now time.Time) []core.CanonicalEvent {
	seen := st.getSeen(item.ID)
	if item.ID != "" && seen.started {
		return nil
	}
	var out []core.CanonicalEvent
	switch item.Type {
	case "commandExecution":
		seen.started = true
		if item.ID != "" {
			st.cmdTextByItem[item.ID] = item.Command
		}
		st.stepCount++
		st.latestStep = truncateMsg("shell: "+cleanCommandSummary(item.Command), 160)
		out = append(out, wrapCodexSubagentEvent(
			st,
			core.EventWorkerToolCall,
			buildToolCallPayload(item.ID, "shell", nil, item.Command, "", ""),
			now,
		))
	case "fileChange":
		seen.started = true
		paths := formatCodexV2ChangePaths(item.Changes)
		st.stepCount++
		st.latestStep = truncateMsg("file_change: "+paths, 160)
		out = append(out, wrapCodexSubagentEvent(
			st,
			core.EventWorkerToolCall,
			buildToolCallPayload(item.ID, "file_change", nil, "", paths, paths),
			now,
		))
	case "mcpToolCall":
		seen.started = true
		name := item.Tool
		if item.Server != "" {
			name = item.Server + "/" + item.Tool
		}
		argsMap, _ := item.Arguments.(map[string]any)
		st.stepCount++
		st.latestStep = truncateMsg("mcp:"+name, 160)
		out = append(out, wrapCodexSubagentEvent(
			st,
			core.EventWorkerToolCall,
			buildToolCallPayload(item.ID, "mcp:"+name, argsMap, "", "", ""),
			now,
		))
	case "webSearch":
		seen.started = true
		st.stepCount++
		st.latestStep = truncateMsg("web_search: "+item.Query, 160)
		out = append(out, wrapCodexSubagentEvent(
			st,
			core.EventWorkerToolCall,
			buildToolCallPayload(item.ID, "web_search", map[string]any{"query": item.Query}, "", "", item.Query),
			now,
		))
	}
	return out
}

func (h *codexAppServerHandle) recordCodexChildItemCompletedLocked(st *codexChildRunState, item *codexThreadItemWire, now time.Time) []core.CanonicalEvent {
	seen := st.getSeen(item.ID)
	if item.ID != "" && seen.completed {
		return nil
	}
	var out []core.CanonicalEvent
	switch item.Type {
	case "agentMessage":
		seen.completed = true
		if item.Text != "" {
			prevBytes := 0
			if item.ID != "" {
				prevBytes = st.streamedBytes[item.ID]
			}
			var delta string
			if prevBytes == 0 {
				delta = item.Text
			} else if len(item.Text) > prevBytes {
				delta = item.Text[prevBytes:]
			}
			if item.ID != "" && len(item.Text) > prevBytes {
				st.streamedBytes[item.ID] = len(item.Text)
			}
			if delta != "" {
				out = append(out, wrapCodexSubagentEvent(st, core.EventWorkerDelta, marshalPayload(map[string]string{"delta": delta}), now))
			}
			st.summary = truncateMsg(strings.TrimSpace(item.Text), 1000)
		}
	case "commandExecution":
		seen.completed = true
		delete(st.cmdTextByItem, item.ID)
		status := "success"
		if strings.EqualFold(item.Status, "failed") || strings.EqualFold(item.Status, "declined") || (item.ExitCode != nil && *item.ExitCode != 0) {
			status = "error"
		}
		out = append(out, wrapCodexSubagentEvent(
			st,
			core.EventWorkerToolResult,
			buildToolResultPayload(item.ID, "shell", item.Command, "", "", item.AggregatedOutput, status, item.ExitCode, item.DurationMs, false),
			now,
		))
	case "fileChange":
		seen.completed = true
		var lines []string
		for _, ch := range item.Changes {
			k := extractAnyText(ch.Kind)
			if k == "" {
				k = "update"
			}
			lines = append(lines, fmt.Sprintf("[%s] %s", k, ch.Path))
		}
		paths := formatCodexV2ChangePaths(item.Changes)
		status := "success"
		if strings.EqualFold(item.Status, "failed") || strings.EqualFold(item.Status, "declined") {
			status = "error"
		}
		out = append(out, wrapCodexSubagentEvent(
			st,
			core.EventWorkerToolResult,
			buildToolResultPayload(item.ID, "file_change", "", paths, paths, strings.Join(lines, "\n"), status, nil, 0, false),
			now,
		))
	case "mcpToolCall":
		seen.completed = true
		name := item.Tool
		if item.Server != "" {
			name = item.Server + "/" + item.Tool
		}
		status := "success"
		outTxt := extractAnyText(item.Result)
		if item.Error != nil || strings.EqualFold(item.Status, "failed") {
			status = "error"
			if errTxt := extractAnyText(item.Error); errTxt != "" {
				outTxt = errTxt
			}
		}
		out = append(out, wrapCodexSubagentEvent(
			st,
			core.EventWorkerToolResult,
			buildToolResultPayload(item.ID, "mcp:"+name, "", "", name, outTxt, status, nil, 0, false),
			now,
		))
	case "webSearch":
		seen.completed = true
		out = append(out, wrapCodexSubagentEvent(
			st,
			core.EventWorkerToolResult,
			buildToolResultPayload(item.ID, "web_search", "", "", item.Query, item.Query, "success", nil, 0, false),
			now,
		))
	}
	return out
}

func (h *codexAppServerHandle) ensureChildPollerLocked() {
	if h.closed || h.childPollerStarted {
		return
	}
	h.childPollerStarted = true
	h.wg.Add(1)
	go h.childReadPollerLoop()
}

func (h *codexAppServerHandle) nudgeChildPoller() {
	select {
	case h.childPollTrigger <- struct{}{}:
	default:
	}
}

func (h *codexAppServerHandle) childReadPollerLoop() {
	defer h.wg.Done()
	interval := h.childReadInterval
	if interval <= 0 {
		interval = codexChildReadDefaultInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-h.closedCh:
			return
		case <-h.childPollTrigger:
		case <-ticker.C:
		}
		h.dispatchChildReads(interval)
	}
}

func (h *codexAppServerHandle) dispatchChildReads(interval time.Duration) {
	now := time.Now().UTC()

	h.mu.Lock()
	if h.closed || h.conn == nil || h.conn.isClosed() {
		h.mu.Unlock()
		return
	}
	conn := h.conn

	tids := make([]string, 0, len(h.childRunsByThread))
	for tid := range h.childRunsByThread {
		tids = append(tids, tid)
	}
	sort.Strings(tids)

	for _, tid := range tids {
		st := h.childRunsByThread[tid]
		if st == nil || !st.registered || st.readDisabled || st.readInFlight {
			continue
		}
		duePeriodic := !isTerminalSubagentStatus(st.status) && !st.receivedLiveNotif &&
			(st.lastReadAt.IsZero() || now.Sub(st.lastReadAt) >= interval)
		if !st.readNeeded && !duePeriodic {
			continue
		}
		select {
		case h.childReadSem <- struct{}{}:
		default:
			// Concurrency cap reached; remaining children will be picked up next cycle.
			h.mu.Unlock()
			return
		}
		st.readInFlight = true
		st.readNeeded = false
		st.readPending = false
		h.wg.Add(1)
		go h.fetchCodexChildThreadRead(conn, tid, st)
	}
	h.mu.Unlock()
}

type codexThreadReadTurnWire struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
	Items []codexThreadItemWire `json:"items"`
}

type codexThreadReadResult struct {
	Thread struct {
		ID    string                    `json:"id"`
		Turns []codexThreadReadTurnWire `json:"turns"`
	} `json:"thread"`
	Turns []codexThreadReadTurnWire `json:"turns"`
}

func isCodexPermanentReadError(err error) bool {
	if err == nil {
		return false
	}
	var rpcErr *rpcError
	if errors.As(err, &rpcErr) && rpcErr.Code == -32601 {
		return true
	}
	return isNotFoundSessionError(err)
}

func (h *codexAppServerHandle) fetchCodexChildThreadRead(conn *codexAppServerConn, childTID string, expected *codexChildRunState) {
	defer func() {
		<-h.childReadSem
		h.wg.Done()
	}()

	timeout := h.childReadTimeout
	if timeout <= 0 {
		timeout = codexChildReadDefaultTimeout
	}
	ctx, cancel := context.WithTimeout(h.childPollCtx, timeout)
	defer cancel()

	// Strictly read-only thread/read (NEVER thread/resume) on a background goroutine.
	var res codexThreadReadResult
	err := conn.Call(ctx, "thread/read", map[string]any{
		"threadId":     childTID,
		"includeTurns": true,
	}, &res)

	now := time.Now().UTC()
	var (
		toEmit      []core.CanonicalEvent
		shouldNudge bool
	)

	h.mu.Lock()
	st := h.childRunsByThread[childTID]
	if st == nil || st != expected || h.closed || h.conn != conn {
		h.mu.Unlock()
		return
	}
	st.readInFlight = false
	st.lastReadAt = now

	if err != nil {
		if isCodexPermanentReadError(err) {
			st.readDisabled = true
		} else if st.readPending {
			st.readPending = false
			st.readNeeded = true
			shouldNudge = true
		}
		h.mu.Unlock()
		if shouldNudge {
			h.nudgeChildPoller()
		}
		return
	}

	turns := res.Thread.Turns
	if len(turns) == 0 {
		turns = res.Turns
	}
	toEmit = h.applyCodexChildThreadReadLocked(st, turns, now)
	if len(toEmit) > 0 {
		h.lastEventUnixNs.Store(now.UnixNano())
	}
	if st.readPending {
		st.readPending = false
		st.readNeeded = true
		shouldNudge = true
	}
	h.mu.Unlock()

	for _, ev := range toEmit {
		h.emit(ev)
	}
	if shouldNudge {
		h.nudgeChildPoller()
	}
}

func isCodexItemStatusTerminal(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "failed", "declined", "cancelled", "canceled", "interrupted", "done", "success":
		return true
	default:
		return false
	}
}

func (h *codexAppServerHandle) applyCodexChildThreadReadLocked(st *codexChildRunState, turns []codexThreadReadTurnWire, now time.Time) []core.CanonicalEvent {
	var out []core.CanonicalEvent

	for i := range turns {
		turn := &turns[i]
		turnStatus := mapCodexCollabStatus(turn.Status)
		turnTerminal := isTerminalSubagentStatus(turnStatus)

		for j := range turn.Items {
			item := &turn.Items[j]
			switch item.Type {
			case "commandExecution", "fileChange", "mcpToolCall", "webSearch":
				out = append(out, h.recordCodexChildItemStartedLocked(st, item, now)...)
				if turnTerminal || isCodexItemStatusTerminal(item.Status) {
					out = append(out, h.recordCodexChildItemCompletedLocked(st, item, now)...)
				}
			case "agentMessage":
				if item.Text != "" {
					if turnTerminal || isCodexItemStatusTerminal(item.Status) {
						out = append(out, h.recordCodexChildItemCompletedLocked(st, item, now)...)
					} else {
						prevBytes := 0
						if item.ID != "" {
							prevBytes = st.streamedBytes[item.ID]
						}
						if len(item.Text) > prevBytes {
							delta := item.Text[prevBytes:]
							if item.ID != "" {
								st.streamedBytes[item.ID] = len(item.Text)
							}
							out = append(out, wrapCodexSubagentEvent(st, core.EventWorkerDelta, marshalPayload(map[string]string{"delta": delta}), now))
						}
						st.summary = truncateMsg(strings.TrimSpace(item.Text), 1000)
					}
				}
			}
		}

		if i == len(turns)-1 && turnStatus != "" {
			if turnStatus == "running" && (st.status == "" || st.status == "starting") {
				st.status = "running"
			} else if turnTerminal && !isTerminalSubagentStatus(st.status) {
				st.status = turnStatus
				if turnStatus == "failed" && turn.Error != nil && strings.TrimSpace(turn.Error.Message) != "" {
					st.errMsg = truncateMsg(strings.TrimSpace(turn.Error.Message), 400)
				}
			}
		}
	}

	if len(out) > 0 && (st.status == "" || st.status == "starting") {
		st.status = "running"
	}
	if ev, ok := h.maybeBuildCodexChildLifecycleLocked(st, now, len(out) > 0 && isTerminalSubagentStatus(st.status)); ok {
		out = append(out, ev)
	}
	return out
}
