package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/TyrantLucifer/axon/internal/worker"
)

const (
	acpProtocolVersion     = 1
	acpInitTimeout         = 20 * time.Second
	acpCancelGracePeriod   = 5 * time.Second
	acpCloseSessionTimeout = 1 * time.Second
	acpSendQueueSize       = 128
	acpNotifyTimeout       = 2 * time.Second
)

// ACPConfig describes how to launch an Agent Client Protocol (ACP) JSON-RPC 2.0 stdio server.
type ACPConfig struct {
	Command      string
	Args         []string
	Workdir      string
	ExtraEnv     []string
	AutoApprove  bool
	SharedDaemon bool
	// IdleTimeout, when > 0 for non-SharedDaemon connections, reclaims the dedicated ACP
	// process after this idle period between turns (transparently resuming via session/resume
	// on the next turn).
	IdleTimeout time.Duration
	// RequireModelCatalog, when true, treats an ACP session whose session/new or
	// session/resume response advertises zero valid models and no non-placeholder current
	// model as a poisoned/unhydrated server process (e.g. agy acp after a transient
	// LoadCodeAssist/FetchAvailableModels network EOF). Axon evicts and rebuilds the
	// process pre-prompt instead of sending session/prompt into a broken executor.
	RequireModelCatalog bool
}

// ACPDriver is an optional Driver extension for CLIs that expose a standard Agent Client Protocol
// (ACP v1) JSON-RPC 2.0 stdio server (e.g. `gemini --acp`, `opencode acp`).
type ACPDriver interface {
	Driver
	BuildACPConfig(req worker.StartWorkerReq) ACPConfig
}

type acpAgentCapabilities struct {
	LoadSession           bool
	Resume                bool
	Close                 bool
	AdditionalDirectories bool
	Image                 bool
	Audio                 bool
	MCPHTTP               bool
}

type acpSessionListener interface {
	onSessionUpdate(conn *acpConn, update json.RawMessage)
	onChildSessionUpdate(conn *acpConn, childSessionID string, update json.RawMessage)
	onConnClosed(conn *acpConn, err error)
	canAutoApprove(conn *acpConn) bool
	canAutoApproveChild(conn *acpConn, childSessionID string) bool
}

type acpChildBinding struct {
	parentSessionID string
	listener        acpSessionListener
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("rpc error %d", e.Code)
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcResponse struct {
	Result json.RawMessage
	Err    error
}

type acpConn struct {
	name        string
	cmd         *exec.Cmd
	pid         int
	stdin       io.WriteCloser
	autoApprove bool

	sendCh    chan queuedRPCFrame
	closingCh chan struct{}
	closeOnce sync.Once
	nextID    atomic.Int64

	mu            sync.Mutex
	closed        bool
	evicted       bool
	inFlight      int
	doneCh        chan struct{}
	closeErr      error
	pending       map[int64]chan rpcResponse
	sessions      map[string]acpSessionListener
	childSessions map[string]acpChildBinding
	caps          acpAgentCapabilities

	errMu     sync.Mutex
	stderrBuf strings.Builder
	reqWg     sync.WaitGroup
}

func isNonNullJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func startACPConn(ctx context.Context, name string, cfg ACPConfig) (*acpConn, error) {
	cmd := exec.Command(cfg.Command, cfg.Args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if cfg.Workdir != "" {
		cmd.Dir = cfg.Workdir
	}
	if env := buildCommandEnv(cfg.Command, cfg.ExtraEnv); env != nil {
		cmd.Env = env
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("acp %s stdin pipe: %w", name, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("acp %s stdout pipe: %w", name, err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("acp %s stderr pipe: %w", name, err)
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start acp %s: %w", name, err)
	}

	c := &acpConn{
		name:          name,
		cmd:           cmd,
		pid:           cmd.Process.Pid,
		stdin:         stdin,
		autoApprove:   cfg.AutoApprove,
		sendCh:        make(chan queuedRPCFrame, acpSendQueueSize),
		closingCh:     make(chan struct{}),
		doneCh:        make(chan struct{}),
		pending:       make(map[int64]chan rpcResponse),
		sessions:      make(map[string]acpSessionListener),
		childSessions: make(map[string]acpChildBinding),
	}

	go c.writerLoop()
	go c.readLoop(stdout, stderr)

	initCtx, cancel := context.WithTimeout(ctx, acpInitTimeout)
	defer cancel()

	var initRes struct {
		ProtocolVersion   int `json:"protocolVersion"`
		AgentCapabilities struct {
			LoadSession        bool `json:"loadSession"`
			LoadSessionSnake   bool `json:"load_session"`
			PromptCapabilities struct {
				Image bool `json:"image"`
				Audio bool `json:"audio"`
			} `json:"promptCapabilities"`
			MCPCapabilities struct {
				HTTP bool `json:"http"`
			} `json:"mcpCapabilities"`
			MCPCapabilitiesSnake struct {
				HTTP bool `json:"http"`
			} `json:"mcp_capabilities"`
			SessionCapabilities struct {
				Resume                json.RawMessage `json:"resume"`
				Close                 json.RawMessage `json:"close"`
				Load                  json.RawMessage `json:"load"`
				AdditionalDirectories json.RawMessage `json:"additionalDirectories"`
			} `json:"sessionCapabilities"`
			SessionCapabilitiesSnake struct {
				Resume                json.RawMessage `json:"resume"`
				Close                 json.RawMessage `json:"close"`
				Load                  json.RawMessage `json:"load"`
				AdditionalDirectories json.RawMessage `json:"additionalDirectories"`
			} `json:"session_capabilities"`
		} `json:"agentCapabilities"`
	}
	initParams := map[string]any{
		"protocolVersion": acpProtocolVersion,
		"clientCapabilities": map[string]any{
			"subagents": map[string]any{},
		},
		"clientInfo": map[string]any{
			"name":    "axon",
			"title":   "Axon Control Plane",
			"version": "1.0",
		},
	}
	if err := c.Call(initCtx, "initialize", initParams, &initRes); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("acp %s initialize: %w", name, err)
	}
	if initRes.ProtocolVersion <= 0 {
		_ = c.Close()
		return nil, fmt.Errorf("acp %s initialize returned invalid protocolVersion=%d", name, initRes.ProtocolVersion)
	}

	ac := initRes.AgentCapabilities
	c.mu.Lock()
	c.caps = acpAgentCapabilities{
		LoadSession:           ac.LoadSession || ac.LoadSessionSnake || isNonNullJSON(ac.SessionCapabilities.Load) || isNonNullJSON(ac.SessionCapabilitiesSnake.Load),
		Resume:                isNonNullJSON(ac.SessionCapabilities.Resume) || isNonNullJSON(ac.SessionCapabilitiesSnake.Resume),
		Close:                 isNonNullJSON(ac.SessionCapabilities.Close) || isNonNullJSON(ac.SessionCapabilitiesSnake.Close),
		AdditionalDirectories: isNonNullJSON(ac.SessionCapabilities.AdditionalDirectories) || isNonNullJSON(ac.SessionCapabilitiesSnake.AdditionalDirectories),
		Image:                 ac.PromptCapabilities.Image,
		Audio:                 ac.PromptCapabilities.Audio,
		MCPHTTP:               ac.MCPCapabilities.HTTP || ac.MCPCapabilitiesSnake.HTTP,
	}
	c.mu.Unlock()
	return c, nil
}

func (c *acpConn) writerLoop() {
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

func (c *acpConn) signalClosing() {
	c.closeOnce.Do(func() {
		close(c.closingCh)
		_ = c.stdin.Close()
	})
}

func (c *acpConn) Capabilities() acpAgentCapabilities {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.caps
}

func (c *acpConn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *acpConn) registerSession(sessionID string, l acpSessionListener) bool {
	if sessionID == "" || l == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	if cur, ok := c.sessions[sessionID]; ok && cur != l {
		return false
	}
	if curChild, ok := c.childSessions[sessionID]; ok && curChild.listener != nil && curChild.listener != l {
		return false
	}
	c.sessions[sessionID] = l
	return true
}

func (c *acpConn) rebindSession(oldSessionID, newSessionID string, l acpSessionListener) bool {
	if newSessionID == "" || l == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	if cur, ok := c.sessions[newSessionID]; ok && cur != l {
		return false
	}
	if curChild, ok := c.childSessions[newSessionID]; ok && curChild.listener != nil && curChild.listener != l {
		return false
	}
	if oldSessionID != "" && oldSessionID != newSessionID {
		if cur, ok := c.sessions[oldSessionID]; ok && cur == l {
			delete(c.sessions, oldSessionID)
		}
		for cid, b := range c.childSessions {
			if b.listener == l && b.parentSessionID == oldSessionID {
				b.parentSessionID = newSessionID
				c.childSessions[cid] = b
			}
		}
	}
	c.sessions[newSessionID] = l
	return true
}

func (c *acpConn) unregisterSession(sessionID string, l acpSessionListener) {
	if sessionID == "" {
		return
	}
	var closeEvicted bool
	c.mu.Lock()
	if cur, ok := c.sessions[sessionID]; ok && (l == nil || cur == l) {
		delete(c.sessions, sessionID)
		for cid, b := range c.childSessions {
			if b.listener == cur {
				delete(c.childSessions, cid)
			}
		}
		if c.evicted && !c.closed && len(c.sessions) == 0 && c.inFlight == 0 {
			closeEvicted = true
		}
	}
	c.mu.Unlock()
	if closeEvicted {
		go func() { _ = c.Close() }()
	}
}

func (c *acpConn) registerChildSession(parentSessionID, childSessionID string, l acpSessionListener) bool {
	if childSessionID == "" || l == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	// Never allow a child binding to hijack an existing parent session or another listener's child.
	if _, isParent := c.sessions[childSessionID]; isParent {
		return false
	}
	if cur, ok := c.childSessions[childSessionID]; ok && cur.listener != nil && cur.listener != l {
		return false
	}
	c.childSessions[childSessionID] = acpChildBinding{
		parentSessionID: parentSessionID,
		listener:        l,
	}
	return true
}

func (c *acpConn) unregisterChildSession(childSessionID string, l acpSessionListener) {
	if childSessionID == "" {
		return
	}
	c.mu.Lock()
	if cur, ok := c.childSessions[childSessionID]; ok && (l == nil || cur.listener == l) {
		delete(c.childSessions, childSessionID)
	}
	c.mu.Unlock()
}

func (c *acpConn) unregisterChildSessionsForListener(l acpSessionListener) {
	if l == nil {
		return
	}
	c.mu.Lock()
	for cid, b := range c.childSessions {
		if b.listener == l {
			delete(c.childSessions, cid)
		}
	}
	c.mu.Unlock()
}

func (c *acpConn) acquireInFlight() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	if c.closed || c.evicted {
		c.mu.Unlock()
		return false
	}
	c.inFlight++
	c.mu.Unlock()
	return true
}

func (c *acpConn) releaseInFlight() {
	if c == nil {
		return
	}
	var closeEvicted bool
	c.mu.Lock()
	if c.inFlight > 0 {
		c.inFlight--
	}
	if c.evicted && !c.closed && len(c.sessions) == 0 && c.inFlight == 0 {
		closeEvicted = true
	}
	c.mu.Unlock()
	if closeEvicted {
		go func() { _ = c.Close() }()
	}
}

func (c *acpConn) markEvicted() (shouldCloseNow bool) {
	if c == nil {
		return false
	}
	c.mu.Lock()
	c.evicted = true
	shouldCloseNow = !c.closed && len(c.sessions) == 0 && c.inFlight == 0
	c.mu.Unlock()
	return shouldCloseNow
}

func (c *acpConn) writeJSON(enqueueCtx, expireCtx context.Context, v any) error {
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
		return errors.New("acp connection closed")
	case <-c.doneCh:
		return errors.New("acp connection closed")
	default:
	}
	select {
	case c.sendCh <- queuedRPCFrame{raw: raw, ctx: expireCtx}:
		return nil
	case <-enqueueCtx.Done():
		return enqueueCtx.Err()
	case <-c.closingCh:
		return errors.New("acp connection closed")
	case <-c.doneCh:
		return errors.New("acp connection closed")
	}
}

func (c *acpConn) Call(ctx context.Context, method string, params any, out any) error {
	ch, err := c.CallAsync(ctx, method, params, out)
	if err != nil {
		return err
	}
	return <-ch
}

// CallAsync synchronously enqueues the JSON-RPC request onto the FIFO send queue before returning
// the response channel, guaranteeing that any subsequent Notify (such as session/cancel) is
// ordered strictly after the request on the wire.
func (c *acpConn) CallAsync(ctx context.Context, method string, params any, out any) (<-chan error, error) {
	id := c.nextID.Add(1)
	respCh := make(chan rpcResponse, 1)

	c.mu.Lock()
	if c.closed {
		err := c.closeErr
		c.mu.Unlock()
		if err == nil {
			err = errors.New("acp connection closed")
		}
		return nil, err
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
		return nil, err
	}

	errCh := make(chan error, 1)
	go func() {
		select {
		case resp := <-respCh:
			if resp.Err != nil {
				errCh <- resp.Err
				return
			}
			if out != nil && isNonNullJSON(resp.Result) {
				if err := json.Unmarshal(resp.Result, out); err != nil {
					errCh <- fmt.Errorf("decode %s result: %w", method, err)
					return
				}
			}
			errCh <- nil
		case <-ctx.Done():
			c.mu.Lock()
			delete(c.pending, id)
			c.mu.Unlock()
			errCh <- ctx.Err()
		case <-c.doneCh:
			c.mu.Lock()
			err := c.closeErr
			c.mu.Unlock()
			if err == nil {
				err = errors.New("acp connection closed")
			}
			errCh <- err
		}
	}()
	return errCh, nil
}

func (c *acpConn) Notify(method string, params any) error {
	ctx, cancel := context.WithTimeout(context.Background(), acpNotifyTimeout)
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

func (c *acpConn) readLoop(stdout, stderr io.ReadCloser) {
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

		// Response to a client->agent RPC call.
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

		// Server->client request (MUST reply so the agent never deadlocks waiting for a response).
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

		// Server->client notification.
		if env.Method == "session/update" && len(env.Params) > 0 {
			var p struct {
				SessionID string          `json:"sessionId"`
				Update    json.RawMessage `json:"update"`
			}
			if json.Unmarshal(env.Params, &p) == nil && p.SessionID != "" {
				c.mu.Lock()
				listener := c.sessions[p.SessionID]
				var childBinding acpChildBinding
				if listener == nil {
					childBinding = c.childSessions[p.SessionID]
				}
				c.mu.Unlock()
				if listener != nil {
					listener.onSessionUpdate(c, p.Update)
				} else if childBinding.listener != nil {
					childBinding.listener.onChildSessionUpdate(c, p.SessionID, p.Update)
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
	seenListeners := make(map[acpSessionListener]struct{}, len(c.sessions))
	listeners := make([]acpSessionListener, 0, len(c.sessions))
	for _, l := range c.sessions {
		if l == nil {
			continue
		}
		if _, exists := seenListeners[l]; !exists {
			seenListeners[l] = struct{}{}
			listeners = append(listeners, l)
		}
	}
	for _, b := range c.childSessions {
		if b.listener == nil {
			continue
		}
		if _, exists := seenListeners[b.listener]; !exists {
			seenListeners[b.listener] = struct{}{}
			listeners = append(listeners, b.listener)
		}
	}
	c.sessions = make(map[string]acpSessionListener)
	c.childSessions = make(map[string]acpChildBinding)
	c.mu.Unlock()

	close(c.doneCh)

	for _, ch := range pending {
		select {
		case ch <- rpcResponse{Err: closeErr}:
		default:
		}
	}
	for _, l := range listeners {
		l.onConnClosed(c, closeErr)
	}
}

func (c *acpConn) handleServerRequest(rawID json.RawMessage, method string, rawParams json.RawMessage) {
	replyCtx, cancel := context.WithTimeout(context.Background(), acpNotifyTimeout)
	defer cancel()

	switch method {
	case "session/request_permission":
		var params struct {
			SessionID string `json:"sessionId"`
			Options   []struct {
				OptionID string `json:"optionId"`
				Kind     string `json:"kind"`
				Name     string `json:"name"`
			} `json:"options"`
		}
		_ = json.Unmarshal(rawParams, &params)

		allowed := c.autoApprove
		if allowed {
			if params.SessionID == "" {
				allowed = false
			} else {
				c.mu.Lock()
				listener := c.sessions[params.SessionID]
				var childBinding acpChildBinding
				if listener == nil {
					childBinding = c.childSessions[params.SessionID]
				}
				c.mu.Unlock()
				if listener != nil {
					if !listener.canAutoApprove(c) {
						allowed = false
					}
				} else if childBinding.listener != nil {
					if !childBinding.listener.canAutoApproveChild(c, params.SessionID) {
						allowed = false
					}
				} else {
					allowed = false
				}
			}
		}
		if !allowed {
			_ = c.writeJSON(replyCtx, nil, map[string]any{
				"jsonrpc": "2.0",
				"id":      rawID,
				"result": map[string]any{
					"outcome": map[string]any{"outcome": "cancelled"},
				},
			})
			return
		}

		chosen := ""
		for _, opt := range params.Options {
			if opt.Kind == "allow_always" && opt.OptionID != "" {
				chosen = opt.OptionID
				break
			}
		}
		if chosen == "" {
			for _, opt := range params.Options {
				if opt.Kind == "allow_once" && opt.OptionID != "" {
					chosen = opt.OptionID
					break
				}
			}
		}
		if chosen == "" {
			for _, opt := range params.Options {
				if opt.OptionID != "" && !strings.HasPrefix(opt.Kind, "reject") {
					chosen = opt.OptionID
					break
				}
			}
		}
		if chosen != "" {
			_ = c.writeJSON(replyCtx, nil, map[string]any{
				"jsonrpc": "2.0",
				"id":      rawID,
				"result": map[string]any{
					"outcome": map[string]any{
						"outcome":  "selected",
						"optionId": chosen,
					},
				},
			})
			return
		}
		_ = c.writeJSON(replyCtx, nil, map[string]any{
			"jsonrpc": "2.0",
			"id":      rawID,
			"result": map[string]any{
				"outcome": map[string]any{"outcome": "cancelled"},
			},
		})
	default:
		_ = c.writeJSON(replyCtx, nil, map[string]any{
			"jsonrpc": "2.0",
			"id":      rawID,
			"error": map[string]any{
				"code":    -32601,
				"message": fmt.Sprintf("client method %q not supported", method),
			},
		})
	}
}

func (c *acpConn) buildCloseError(scanErr, waitErr error) error {
	stderr := c.stderrSummary()
	if scanErr != nil {
		return fmt.Errorf("%s acp stream read error: %w", c.name, scanErr)
	}
	if waitErr != nil {
		if stderr != "" {
			return fmt.Errorf("%s acp exited (%v): %s", c.name, waitErr, truncateMsg(stderr, 400))
		}
		return fmt.Errorf("%s acp exited: %w", c.name, waitErr)
	}
	if stderr != "" {
		return fmt.Errorf("%s acp stream closed unexpectedly: %s", c.name, truncateMsg(stderr, 400))
	}
	return fmt.Errorf("%s acp stream closed unexpectedly", c.name)
}

func (c *acpConn) stderrSummary() string {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	return strings.TrimSpace(c.stderrBuf.String())
}

func (c *acpConn) killGroup() {
	if c == nil || c.pid <= 0 {
		return
	}
	_ = syscall.Kill(-c.pid, syscall.SIGKILL)
}

// Close terminates the ACP process without ever blocking on a stalled stdin write.
func (c *acpConn) Close() error {
	if c == nil {
		return nil
	}
	select {
	case <-c.doneCh:
		return nil
	default:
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

func parseRPCIntID(raw json.RawMessage) (int64, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0, false
	}
	if s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func normalizeEnvFingerprint(extraEnv []string) []string {
	if len(extraEnv) == 0 {
		return nil
	}
	merged := make(map[string]string, len(extraEnv))
	for _, entry := range extraEnv {
		if idx := strings.IndexByte(entry, '='); idx > 0 {
			merged[entry[:idx]] = entry[idx+1:]
		} else if entry != "" {
			merged[entry] = ""
		}
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out
}

func isNotFoundSessionError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, sub := range []string{
		"session not found",
		"thread not found",
		"conversation not found",
		"no rollout found",
		"session does not exist",
		"thread does not exist",
		"conversation does not exist",
		"unknown session",
		"unknown thread",
		"no such session",
		"no such thread",
		"session expired",
	} {
		if strings.Contains(msg, sub) {
			return true
		}
	}
	return false
}

// acpPool maintains a shared persistent ACP server process per effective launch configuration,
// multiplexing multiple Axon sessions over one warm ACP server so new sessions start in
// milliseconds instead of cold-booting a language server every time.
type acpPool struct {
	name   string
	initMu sync.Mutex

	mu       sync.Mutex
	closed   bool
	conns    map[string]*acpConn
	draining map[*acpConn]struct{}
	tierName string
}

func newACPPool(name string) *acpPool {
	return &acpPool{
		name:     name,
		conns:    make(map[string]*acpConn),
		draining: make(map[*acpConn]struct{}),
	}
}

func (p *acpPool) SetTierName(name string) {
	if p == nil {
		return
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	p.mu.Lock()
	p.tierName = name
	p.mu.Unlock()
}

func (p *acpPool) TierName() string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tierName
}

func acpConfigKey(cfg ACPConfig) string {
	var b strings.Builder
	b.WriteString(cfg.Command)
	b.WriteByte('\x00')
	b.WriteString(cfg.Workdir)
	b.WriteByte('\x00')
	for _, a := range cfg.Args {
		b.WriteString(a)
		b.WriteByte('\x1f')
	}
	b.WriteByte('\x00')
	if cfg.AutoApprove {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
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

func (p *acpPool) EnsureConn(ctx context.Context, cfg ACPConfig) (*acpConn, error) {
	conn, release, err := p.AcquireConn(ctx, cfg)
	if err != nil {
		return nil, err
	}
	release()
	return conn, nil
}

// AcquireConn returns a shared ACP connection with an in-flight lease that prevents
// concurrent Evict calls from closing the connection before the caller finishes
// session initialization and calls registerSession. Callers MUST invoke the returned
// release function once initialization completes or aborts.
func (p *acpPool) AcquireConn(ctx context.Context, cfg ACPConfig) (*acpConn, func(), error) {
	key := acpConfigKey(cfg)
	makeRelease := func(c *acpConn) func() {
		var once sync.Once
		return func() { once.Do(c.releaseInFlight) }
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, nil, fmt.Errorf("acp pool %q is closed", p.name)
	}
	if cur := p.conns[key]; cur != nil && cur.acquireInFlight() {
		p.mu.Unlock()
		return cur, makeRelease(cur), nil
	}
	p.mu.Unlock()

	p.initMu.Lock()
	defer p.initMu.Unlock()

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, nil, fmt.Errorf("acp pool %q is closed", p.name)
	}
	if cur := p.conns[key]; cur != nil && cur.acquireInFlight() {
		p.mu.Unlock()
		return cur, makeRelease(cur), nil
	}
	p.mu.Unlock()

	conn, err := startACPConn(ctx, p.name, cfg)
	if err != nil {
		return nil, nil, err
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = conn.Close()
		return nil, nil, fmt.Errorf("acp pool %q is closed", p.name)
	}
	if !conn.acquireInFlight() {
		p.mu.Unlock()
		_ = conn.Close()
		return nil, nil, fmt.Errorf("acp %s closed during startup", p.name)
	}
	p.conns[key] = conn
	p.mu.Unlock()
	return conn, makeRelease(conn), nil
}

// Evict removes a poisoned or unhealthy shared connection from the pool so subsequent
// EnsureConn calls start a fresh ACP server process. If the connection currently serves
// other active sessions, it is marked evicted and closed once those sessions unregister
// (or when the pool closes).
func (p *acpPool) Evict(conn *acpConn) {
	if p == nil || conn == nil {
		return
	}
	var shouldTrack bool
	p.mu.Lock()
	for k, cur := range p.conns {
		if cur == conn {
			delete(p.conns, k)
		}
	}
	if !p.closed {
		if p.draining == nil {
			p.draining = make(map[*acpConn]struct{})
		}
		if _, exists := p.draining[conn]; !exists {
			p.draining[conn] = struct{}{}
			shouldTrack = true
		}
	}
	p.mu.Unlock()

	if shouldTrack {
		go func(c *acpConn) {
			<-c.doneCh
			p.mu.Lock()
			delete(p.draining, c)
			p.mu.Unlock()
		}(conn)
	}
	if conn.markEvicted() {
		go func(c *acpConn) { _ = c.Close() }(conn)
	}
}

func (p *acpPool) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	seen := make(map[*acpConn]struct{}, len(p.conns)+len(p.draining))
	conns := make([]*acpConn, 0, len(p.conns)+len(p.draining))
	for _, c := range p.conns {
		if c != nil {
			if _, ok := seen[c]; !ok {
				seen[c] = struct{}{}
				conns = append(conns, c)
			}
		}
	}
	for c := range p.draining {
		if c != nil {
			if _, ok := seen[c]; !ok {
				seen[c] = struct{}{}
				conns = append(conns, c)
			}
		}
	}
	p.conns = make(map[string]*acpConn)
	p.draining = make(map[*acpConn]struct{})
	p.mu.Unlock()

	var wg sync.WaitGroup
	for _, c := range conns {
		wg.Add(1)
		go func(conn *acpConn) {
			defer wg.Done()
			_ = conn.Close()
		}(c)
	}
	wg.Wait()
	return nil
}
