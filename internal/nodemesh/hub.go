package nodemesh

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"

	"github.com/TyrantLucifer/axon/internal/core"
)

// TokenValidator verifies an incoming join token and returns true if authorized.
type TokenValidator func(ctx context.Context, token string) (tokenID string, ok bool)

// NodeHook is called on node registration and disconnection.
type NodeHook func(info core.NodeInfo)

type peerConn struct {
	info    core.NodeInfo
	tokenID string
	session *yamux.Session
	mu      sync.RWMutex
}

// Hub maintains active reverse yamux tunnels from all connected remote nodes.
type Hub struct {
	mu            sync.RWMutex
	peers         map[string]*peerConn
	revokedTokens map[string]time.Time
	upgrader      websocket.Upgrader
}

const revokedTokenTTL = 5 * time.Minute

// isAllowedOrigin allows non-browser clients with an empty Origin header (e.g. `axon node join`)
// and same-origin browser requests while rejecting cross-origin browser WebSocket handshakes.
func isAllowedOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func NewHub() *Hub {
	return &Hub{
		peers:         make(map[string]*peerConn),
		revokedTokens: make(map[string]time.Time),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  32 * 1024,
			WriteBufferSize: 32 * 1024,
			CheckOrigin:     isAllowedOrigin,
		},
	}
}

func (h *Hub) pruneRevokedLocked(now time.Time) {
	if len(h.revokedTokens) == 0 {
		return
	}
	for id, ts := range h.revokedTokens {
		if now.Sub(ts) > revokedTokenTTL {
			delete(h.revokedTokens, id)
		}
	}
}

func (h *Hub) checkRegistrationLocked(nodeID, tokenID string, now time.Time) error {
	h.pruneRevokedLocked(now)
	if tokenID != "" {
		if _, revoked := h.revokedTokens[tokenID]; revoked {
			return fmt.Errorf("node join token revoked")
		}
	}
	if old, exists := h.peers[nodeID]; exists && old != nil && old.session != nil && !old.session.IsClosed() {
		if old.tokenID != "" && tokenID != "" && old.tokenID != tokenID {
			return fmt.Errorf("node_id already owned by another token")
		}
	}
	return nil
}

func defaultYamuxConfig() *yamux.Config {
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = true
	cfg.KeepAliveInterval = 20 * time.Second
	cfg.ConnectionWriteTimeout = 15 * time.Second
	cfg.LogOutput = io.Discard
	return cfg
}

// AcceptTunnel handles an inbound WebSocket connection from `axon node join`,
// validates the bearer/query token, exchanges NodeHello, and establishes a yamux.Client session
// so axond can open multiplexed streams back into the remote NAT'd machine.
func (h *Hub) AcceptTunnel(w http.ResponseWriter, r *http.Request, validate TokenValidator, onOnline, onOffline NodeHook) {
	var token string
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		token = strings.TrimSpace(auth[7:])
	}
	if token == "" {
		// Backward-compatible fallback for older node agents that passed ?token= in the query string.
		token = strings.TrimSpace(r.URL.Query().Get("token"))
	}
	var tokenID string
	if validate != nil {
		var ok bool
		tokenID, ok = validate(r.Context(), token)
		if !ok {
			http.Error(w, "invalid or revoked node join token", http.StatusUnauthorized)
			return
		}
	}

	ws, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	// Read NodeHello handshake within 10s.
	_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, helloRaw, err := ws.ReadMessage()
	if err != nil {
		_ = ws.Close()
		return
	}
	_ = ws.SetReadDeadline(time.Time{})

	var hello NodeHello
	if err := json.Unmarshal(helloRaw, &hello); err != nil || strings.TrimSpace(hello.NodeID) == "" {
		_ = ws.WriteMessage(websocket.TextMessage, []byte(`{"ok":false,"error":"invalid node hello"}`))
		_ = ws.Close()
		return
	}

	nodeID := strings.TrimSpace(hello.NodeID)
	h.mu.Lock()
	regErr := h.checkRegistrationLocked(nodeID, tokenID, time.Now())
	h.mu.Unlock()
	if regErr != nil {
		errAck, _ := json.Marshal(map[string]any{"ok": false, "error": regErr.Error()})
		_ = ws.WriteMessage(websocket.TextMessage, errAck)
		_ = ws.Close()
		return
	}

	// Acknowledge hello before handing over the stream to yamux.
	if err := ws.WriteMessage(websocket.TextMessage, []byte(`{"ok":true}`)); err != nil {
		_ = ws.Close()
		return
	}

	conn := newWSNetConn(ws)
	ysess, err := yamux.Client(conn, defaultYamuxConfig())
	if err != nil {
		_ = conn.Close()
		return
	}

	now := time.Now().UTC()
	name := strings.TrimSpace(hello.Name)
	if name == "" {
		name = hello.Hostname
	}
	if name == "" {
		name = nodeID
	}
	info := core.NodeInfo{
		ID:             nodeID,
		Name:           name,
		Hostname:       hello.Hostname,
		OS:             hello.OS,
		Arch:           hello.Arch,
		HomeDir:        hello.HomeDir,
		DefaultWorkdir: hello.DefaultWorkdir,
		Status:         "online",
		Workers:        hello.Workers,
		Tags:           hello.Tags,
		RemoteAddr:     r.RemoteAddr,
		ConnectedAt:    &now,
		LastSeenAt:     now,
	}

	peer := &peerConn{info: info, tokenID: tokenID, session: ysess}

	var oldSess *yamux.Session
	h.mu.Lock()
	if regErr := h.checkRegistrationLocked(info.ID, tokenID, time.Now()); regErr != nil {
		h.mu.Unlock()
		_ = ysess.Close()
		return
	}
	if old, exists := h.peers[info.ID]; exists && old.session != nil {
		oldSess = old.session
	}
	h.peers[info.ID] = peer
	h.mu.Unlock()
	if oldSess != nil {
		_ = oldSess.Close()
	}

	if onOnline != nil {
		onOnline(info)
	}

	// Block until the yamux tunnel closes.
	<-ysess.CloseChan()

	removed := false
	h.mu.Lock()
	if cur, ok := h.peers[info.ID]; ok && cur == peer {
		delete(h.peers, info.ID)
		removed = true
	}
	h.mu.Unlock()

	if removed && onOffline != nil {
		peer.mu.RLock()
		offInfo := peer.info
		peer.mu.RUnlock()
		offInfo.Status = "offline"
		offInfo.LastSeenAt = time.Now().UTC()
		onOffline(offInfo)
	}
}

func (h *Hub) getPeer(nodeID string) (*peerConn, error) {
	h.mu.RLock()
	p, ok := h.peers[nodeID]
	h.mu.RUnlock()
	if !ok || p == nil || p.session == nil || p.session.IsClosed() {
		return nil, fmt.Errorf("remote node %q is offline", nodeID)
	}
	return p, nil
}

func (h *Hub) IsOnline(nodeID string) bool {
	_, err := h.getPeer(nodeID)
	return err == nil
}

func (h *Hub) ListLive() []core.NodeInfo {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]core.NodeInfo, 0, len(h.peers))
	for _, p := range h.peers {
		if p.session == nil || p.session.IsClosed() {
			continue
		}
		p.mu.RLock()
		cp := p.info
		p.mu.RUnlock()
		cp.Status = "online"
		out = append(out, cp)
	}
	return out
}

func (h *Hub) Disconnect(nodeID string) {
	h.mu.Lock()
	p := h.peers[nodeID]
	delete(h.peers, nodeID)
	h.mu.Unlock()
	if p != nil && p.session != nil {
		_ = p.session.Close()
	}
}

// KickByTokenID immediately disconnects all live peers authenticated with the given revoked token ID.
// Returns the number of disconnected peers.
func (h *Hub) KickByTokenID(tokenID string) int {
	tokenID = strings.TrimSpace(tokenID)
	if tokenID == "" {
		return 0
	}
	var toClose []*yamux.Session
	kicked := 0
	now := time.Now()
	h.mu.Lock()
	h.pruneRevokedLocked(now)
	if h.revokedTokens == nil {
		h.revokedTokens = make(map[string]time.Time)
	}
	h.revokedTokens[tokenID] = now
	for id, p := range h.peers {
		if p != nil && p.tokenID == tokenID {
			delete(h.peers, id)
			kicked++
			if p.session != nil {
				toClose = append(toClose, p.session)
			}
		}
	}
	h.mu.Unlock()
	for _, sess := range toClose {
		_ = sess.Close()
	}
	return kicked
}

func (h *Hub) openStream(ctx context.Context, nodeID string) (*peerConn, *yamux.Stream, error) {
	peer, err := h.getPeer(nodeID)
	if err != nil {
		return nil, nil, err
	}
	type res struct {
		st  *yamux.Stream
		err error
	}
	ch := make(chan res)
	done := make(chan struct{})
	go func() {
		st, oErr := peer.session.OpenStream()
		select {
		case ch <- res{st: st, err: oErr}:
		case <-done:
			if st != nil {
				_ = st.Close()
			}
		}
	}()
	select {
	case <-ctx.Done():
		close(done)
		return nil, nil, ctx.Err()
	case r := <-ch:
		if r.err != nil {
			return nil, nil, fmt.Errorf("open yamux stream to %s: %w", nodeID, r.err)
		}
		return peer, r.st, nil
	}
}

func applyHandshakeDeadline(ctx context.Context, st *yamux.Stream) func() {
	if dl, ok := ctx.Deadline(); ok {
		_ = st.SetDeadline(dl)
	} else {
		_ = st.SetDeadline(time.Now().Add(15 * time.Second))
	}
	hsDone := make(chan struct{})
	if ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				_ = st.SetDeadline(time.Now())
			case <-hsDone:
			}
		}()
	}
	return func() {
		close(hsDone)
		_ = st.SetDeadline(time.Time{})
	}
}

func (h *Hub) rpcCall(ctx context.Context, nodeID string, req StreamRequest) (*peerConn, StreamResponse, error) {
	peer, st, err := h.openStream(ctx, nodeID)
	if err != nil {
		return nil, StreamResponse{}, err
	}
	defer st.Close()

	if dl, ok := ctx.Deadline(); ok {
		_ = st.SetDeadline(dl)
	}
	if err := writeJSONFrame(st, req); err != nil {
		return nil, StreamResponse{}, err
	}
	var resp StreamResponse
	if err := readJSONFrame(st, &resp); err != nil {
		return nil, StreamResponse{}, err
	}
	if !resp.OK {
		if resp.Error == "" {
			resp.Error = "remote node error"
		}
		return peer, resp, fmt.Errorf("%s", resp.Error)
	}
	return peer, resp, nil
}

func (h *Hub) Ping(ctx context.Context, nodeID string) (int64, []string, error) {
	start := time.Now()
	peer, resp, err := h.rpcCall(ctx, nodeID, StreamRequest{Op: OpPing})
	if err != nil {
		return 0, nil, err
	}
	rtt := time.Since(start).Milliseconds()
	if rtt < 1 {
		rtt = 1
	}
	peer.mu.Lock()
	peer.info.LatencyMs = rtt
	peer.info.LastSeenAt = time.Now().UTC()
	if len(resp.Workers) > 0 {
		peer.info.Workers = resp.Workers
	}
	peer.mu.Unlock()
	return rtt, resp.Workers, nil
}

func (h *Hub) ListDirs(ctx context.Context, nodeID, path, query string) (core.NodeFSDirsResponse, error) {
	_, resp, err := h.rpcCall(ctx, nodeID, StreamRequest{
		Op:    OpFSDirs,
		Path:  path,
		Query: query,
	})
	if err != nil {
		return core.NodeFSDirsResponse{}, err
	}
	var out core.NodeFSDirsResponse
	if err := json.Unmarshal(resp.Data, &out); err != nil {
		return core.NodeFSDirsResponse{}, err
	}
	return out, nil
}

func (h *Hub) ReadFile(ctx context.Context, nodeID, path string, maxBytes int64) (core.NodeFilePreview, error) {
	_, resp, err := h.rpcCall(ctx, nodeID, StreamRequest{
		Op:       OpFSRead,
		Path:     path,
		MaxBytes: maxBytes,
	})
	if err != nil {
		return core.NodeFilePreview{}, err
	}
	var out core.NodeFilePreview
	if err := json.Unmarshal(resp.Data, &out); err != nil {
		return core.NodeFilePreview{}, err
	}
	return out, nil
}

func (h *Hub) Exec(ctx context.Context, nodeID string, req core.NodeExecRequest) (core.NodeExecResponse, error) {
	_, resp, err := h.rpcCall(ctx, nodeID, StreamRequest{
		Op:   OpExec,
		Exec: &req,
	})
	if err != nil {
		return core.NodeExecResponse{}, err
	}
	var out core.NodeExecResponse
	if err := json.Unmarshal(resp.Data, &out); err != nil {
		return core.NodeExecResponse{}, err
	}
	return out, nil
}

// TriggerSync instructs a connected remote node agent to immediately run a local-to-cloud
// session sync pass (when force=true, ignores remote manifest byte sizes and re-uploads all sessions).
func (h *Hub) TriggerSync(ctx context.Context, nodeID string, force bool) error {
	_, _, err := h.rpcCall(ctx, nodeID, StreamRequest{
		Op:   OpSyncSessions,
		Sync: &SyncSessionsReq{Force: force},
	})
	if err != nil && strings.Contains(err.Error(), "unknown op: "+OpSyncSessions) {
		return fmt.Errorf("该节点运行的 axon 客户端版本较旧，尚不支持远端「强制重传」（需 >= v1.0.52）。请在该节点终端执行 `axon upgrade` 升级并自动重启节点后重试")
	}
	return err
}

// OpenPTY opens a dedicated multiplexed yamux stream attached to a remote interactive PTY shell.
func (h *Hub) OpenPTY(ctx context.Context, nodeID, workdir string, cols, rows uint16) (*yamux.Stream, error) {
	_, st, err := h.openStream(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	clearDeadline := applyHandshakeDeadline(ctx, st)
	if err := writeJSONFrame(st, StreamRequest{
		Op: OpPTY,
		PTY: &PTYOpenReq{
			Workdir: workdir,
			Cols:    cols,
			Rows:    rows,
		},
	}); err != nil {
		clearDeadline()
		_ = st.Close()
		return nil, err
	}
	var resp StreamResponse
	if err := readJSONFrame(st, &resp); err != nil {
		clearDeadline()
		_ = st.Close()
		return nil, err
	}
	clearDeadline()
	if !resp.OK {
		_ = st.Close()
		return nil, fmt.Errorf("remote pty failed: %s", resp.Error)
	}
	return st, nil
}

// OpenWorkerStream opens a dedicated yamux stream executing an Agent CLI turn on the remote node.
// The caller reads core.CanonicalEvent JSON frames from the stream via ReadWorkerEvent until io.EOF.
// Closing the returned stream immediately cancels/kills the remote worker process.
func (h *Hub) OpenWorkerStream(ctx context.Context, nodeID string, req RemoteWorkerReq) (*yamux.Stream, error) {
	_, st, err := h.openStream(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	clearDeadline := applyHandshakeDeadline(ctx, st)
	if err := writeJSONFrame(st, StreamRequest{
		Op:     OpWorkerRun,
		Worker: &req,
	}); err != nil {
		clearDeadline()
		_ = st.Close()
		return nil, err
	}
	var resp StreamResponse
	if err := readJSONFrame(st, &resp); err != nil {
		clearDeadline()
		_ = st.Close()
		return nil, err
	}
	clearDeadline()
	if !resp.OK {
		_ = st.Close()
		return nil, fmt.Errorf("remote worker failed: %s", resp.Error)
	}
	return st, nil
}

// ReadWorkerEvent reads the next canonical event frame streamed over a remote worker yamux stream.
func ReadWorkerEvent(r io.Reader) (core.CanonicalEvent, error) {
	var ev core.CanonicalEvent
	if err := readJSONFrame(r, &ev); err != nil {
		return core.CanonicalEvent{}, err
	}
	return ev, nil
}
