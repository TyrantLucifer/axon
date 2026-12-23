package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/nodemesh"
	"github.com/TyrantLucifer/axon/internal/worker"
)

func (m *Manager) SetNodeHub(hub *nodemesh.Hub) {
	m.mu.Lock()
	m.nodeHub = hub
	m.mu.Unlock()
}

func (m *Manager) NodeHub() *nodemesh.Hub {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.nodeHub
}

func (m *Manager) UpdateNodeSyncStatus(nodeID string, st core.NodeSyncStatus) {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return
	}
	if st.UpdatedAt.IsZero() {
		st.UpdatedAt = time.Now().UTC()
	}
	m.mu.Lock()
	if m.nodeSyncStatus == nil {
		m.nodeSyncStatus = make(map[string]core.NodeSyncStatus)
	}
	m.nodeSyncStatus[nodeID] = st
	m.mu.Unlock()
}

func (m *Manager) attachNodeSyncStatus(n core.NodeInfo) core.NodeInfo {
	m.mu.RLock()
	st, ok := m.nodeSyncStatus[n.ID]
	m.mu.RUnlock()
	if ok {
		cp := st
		n.SyncStatus = &cp
	}
	return n
}

func (m *Manager) LocalNodeInfo() core.NodeInfo {
	host, _ := os.Hostname()
	home, _ := os.UserHomeDir()
	now := time.Now().UTC()
	workers := m.ListWorkers()
	wNames := make([]string, 0, len(workers))
	for _, w := range workers {
		wNames = append(wNames, w.Name)
	}
	name := "本机"
	if host != "" {
		name = "本机 · " + host
	}
	return core.NodeInfo{
		ID:             "local",
		Name:           name,
		Hostname:       host,
		OS:             runtime.GOOS,
		Arch:           runtime.GOARCH,
		HomeDir:        home,
		DefaultWorkdir: home,
		Status:         "online",
		IsLocal:        true,
		Workers:        wNames,
		LatencyMs:      0,
		ConnectedAt:    &now,
		LastSeenAt:     now,
	}
}

func (m *Manager) ListNodes(ctx context.Context) ([]core.NodeInfo, error) {
	out := []core.NodeInfo{m.LocalNodeInfo()}

	liveMap := map[string]core.NodeInfo{}
	if hub := m.NodeHub(); hub != nil {
		for _, ln := range hub.ListLive() {
			liveMap[ln.ID] = ln
		}
	}

	seen := map[string]bool{"local": true}
	if m.store != nil {
		if persisted, err := m.store.ListNodes(ctx); err == nil {
			for _, n := range persisted {
				if seen[n.ID] {
					continue
				}
				seen[n.ID] = true
				if live, ok := liveMap[n.ID]; ok {
					out = append(out, live)
				} else {
					n.Status = "offline"
					out = append(out, n)
				}
			}
		}
	}
	for id, live := range liveMap {
		if !seen[id] {
			out = append(out, live)
		}
	}
	for i := range out {
		out[i] = m.attachNodeSyncStatus(out[i])
	}
	return out, nil
}

func (m *Manager) CreateNodeToken(ctx context.Context, name string) (core.NodeToken, error) {
	if m.store == nil {
		return core.NodeToken{}, fmt.Errorf("store not initialized")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Remote Node"
	}
	var secret [24]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return core.NodeToken{}, err
	}
	tok := core.NodeToken{
		ID:        newPrefixedID("ntok"),
		Name:      name,
		Token:     "axn_" + hex.EncodeToString(secret[:]),
		CreatedAt: time.Now().UTC(),
	}
	if err := m.store.CreateNodeToken(ctx, tok); err != nil {
		return core.NodeToken{}, err
	}
	return tok, nil
}

func (m *Manager) ListNodeTokens(ctx context.Context) ([]core.NodeToken, error) {
	if m.store == nil {
		return nil, nil
	}
	items, err := m.store.ListNodeTokens(ctx)
	if err != nil {
		return nil, err
	}
	if items == nil {
		return []core.NodeToken{}, nil
	}
	return items, nil
}

func (m *Manager) DeleteNodeToken(ctx context.Context, id string) error {
	if m.store == nil {
		return fmt.Errorf("store not initialized")
	}
	if err := m.store.DeleteNodeToken(ctx, id); err != nil {
		return err
	}
	if hub := m.NodeHub(); hub != nil {
		hub.KickByTokenID(id)
	}
	return nil
}

func (m *Manager) ValidateNodeToken(ctx context.Context, secret string) (string, bool) {
	if m.store == nil || strings.TrimSpace(secret) == "" {
		return "", false
	}
	tok, err := m.store.FindNodeTokenBySecret(ctx, strings.TrimSpace(secret))
	if err != nil {
		return "", false
	}
	_ = m.store.TouchNodeToken(ctx, tok.ID)
	return tok.ID, true
}

func (m *Manager) OnNodeOnline(info core.NodeInfo) {
	if m.store != nil {
		_ = m.store.UpsertNode(context.Background(), info)
	}
}

func (m *Manager) OnNodeOffline(info core.NodeInfo) {
	if m.store != nil {
		_ = m.store.UpsertNode(context.Background(), info)
	}
}

func (m *Manager) DeleteNode(ctx context.Context, nodeID string) error {
	if nodeID == "" || nodeID == "local" {
		return fmt.Errorf("cannot delete built-in local node")
	}
	if hub := m.NodeHub(); hub != nil {
		hub.Disconnect(nodeID)
	}
	if m.store != nil {
		return m.store.DeleteNode(ctx, nodeID)
	}
	return nil
}

func (m *Manager) PingNode(ctx context.Context, nodeID string) (int64, []string, error) {
	if nodeID == "" || nodeID == "local" {
		loc := m.LocalNodeInfo()
		return 0, loc.Workers, nil
	}
	hub := m.NodeHub()
	if hub == nil {
		return 0, nil, fmt.Errorf("node mesh hub not initialized")
	}
	rtt, workers, err := hub.Ping(ctx, nodeID)
	if err != nil {
		return 0, nil, err
	}
	if m.store != nil {
		if nodes, lErr := m.ListNodes(ctx); lErr == nil {
			for _, n := range nodes {
				if n.ID == nodeID {
					_ = m.store.UpsertNode(ctx, n)
					break
				}
			}
		}
	}
	return rtt, workers, nil
}

func (m *Manager) ListNodeDirs(ctx context.Context, nodeID, path, query string) (core.NodeFSDirsResponse, error) {
	hub := m.NodeHub()
	if hub == nil {
		return core.NodeFSDirsResponse{}, fmt.Errorf("node mesh hub not initialized")
	}
	return hub.ListDirs(ctx, nodeID, path, query)
}

func (m *Manager) ReadNodeFile(ctx context.Context, nodeID, path string) (core.NodeFilePreview, error) {
	hub := m.NodeHub()
	if hub == nil {
		return core.NodeFilePreview{}, fmt.Errorf("node mesh hub not initialized")
	}
	return hub.ReadFile(ctx, nodeID, path, 256*1024)
}

func (m *Manager) ExecOnNode(ctx context.Context, nodeID string, req core.NodeExecRequest) (core.NodeExecResponse, error) {
	hub := m.NodeHub()
	if hub == nil {
		return core.NodeExecResponse{}, fmt.Errorf("node mesh hub not initialized")
	}
	return hub.Exec(ctx, nodeID, req)
}

func (m *Manager) OpenNodePTY(ctx context.Context, nodeID, workdir string, cols, rows uint16) (*yamux.Stream, error) {
	hub := m.NodeHub()
	if hub == nil {
		return nil, fmt.Errorf("node mesh hub not initialized")
	}
	return hub.OpenPTY(ctx, nodeID, workdir, cols, rows)
}

// TriggerNodeSync triggers an immediate session sync on the cloud local node or any online remote node.
// When force==true, the target node ignores incremental size caches and re-uploads / re-adopts all sessions.
func (m *Manager) TriggerNodeSync(ctx context.Context, nodeID string, force bool) error {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" || nodeID == "local" {
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			_, _ = m.SyncCloudExternalSessions(bgCtx, force)
		}()
		return nil
	}
	hub := m.NodeHub()
	if hub == nil {
		return fmt.Errorf("node mesh hub not initialized")
	}
	return hub.TriggerSync(ctx, nodeID, force)
}

// remoteWorkerHandle implements worker.WorkerHandle by streaming each turn over a node's yamux tunnel.
type remoteWorkerHandle struct {
	hub             *nodemesh.Hub
	nodeID          string
	sessionID       string
	adapterName     string
	workdir         string
	extraDirs       []string
	model           string
	thinking        string
	zone            string
	nativeSessionID string
	handoffCtx      string
	onNativeSession func(string)

	events   chan core.CanonicalEvent
	closedCh chan struct{}
	wg       sync.WaitGroup

	mu          sync.Mutex
	cur         *yamux.Stream
	curCanceled *atomic.Bool
	closed      bool
}

func newRemoteWorkerHandle(hub *nodemesh.Hub, sess core.Session, adapterName, workdir string, extraDirs []string, handoffCtx string, onNativeSession func(string)) worker.WorkerHandle {
	return &remoteWorkerHandle{
		hub:             hub,
		nodeID:          sess.NodeID,
		sessionID:       sess.ID,
		adapterName:     adapterName,
		workdir:         workdir,
		extraDirs:       extraDirs,
		model:           sess.ActiveWorker.Model,
		thinking:        sess.ActiveWorker.ThinkingLevel,
		zone:            sess.Zone,
		nativeSessionID: sess.ActiveWorker.NativeSessionID,
		handoffCtx:      handoffCtx,
		onNativeSession: onNativeSession,
		events:          make(chan core.CanonicalEvent, 256),
		closedCh:        make(chan struct{}),
	}
}

func (h *remoteWorkerHandle) Prompt(ctx context.Context, input worker.PromptInput) error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return fmt.Errorf("remote worker handle closed")
	}
	handoff := h.handoffCtx
	h.handoffCtx = ""
	nativeID := h.nativeSessionID
	h.mu.Unlock()

	st, err := h.hub.OpenWorkerStream(ctx, h.nodeID, nodemesh.RemoteWorkerReq{
		SessionID:       h.sessionID,
		AdapterName:     h.adapterName,
		Workdir:         h.workdir,
		ExtraDirs:       h.extraDirs,
		Model:           h.model,
		ThinkingLevel:   h.thinking,
		NativeSessionID: nativeID,
		HandoffContext:  handoff,
		Zone:            h.zone,
		Prompt:          input.Text,
	})
	if err != nil {
		return err
	}

	turnCanceled := &atomic.Bool{}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		_ = st.Close()
		return fmt.Errorf("remote worker handle closed")
	}
	h.cur = st
	h.curCanceled = turnCanceled
	h.wg.Add(1)
	h.mu.Unlock()

	go func() {
		defer h.wg.Done()
		defer func() {
			_ = st.Close()
			h.mu.Lock()
			if h.cur == st {
				h.cur = nil
				h.curCanceled = nil
			}
			h.mu.Unlock()
		}()
		sawTerminal := false
		for {
			ev, rErr := nodemesh.ReadWorkerEvent(st)
			if rErr != nil {
				if !sawTerminal {
					outcome := "failed"
					msg := fmt.Sprintf("remote worker failed: %v", rErr)
					if turnCanceled.Load() {
						outcome = "interrupted"
						msg = "turn interrupted"
					} else if errors.Is(rErr, io.EOF) {
						msg = "remote worker failed: unexpected EOF"
					}
					payload, _ := json.Marshal(map[string]string{
						"message": msg,
						"outcome": outcome,
					})
					h.sendEvent(core.CanonicalEvent{
						SessionID: h.sessionID,
						Type:      core.EventSystemNotice,
						Worker:    h.adapterName,
						Timestamp: time.Now().UTC(),
						Payload:   payload,
					})
				}
				return
			}
			if nid, ok := nodemesh.ExtractNativeSessionID(ev); ok {
				h.mu.Lock()
				changed := h.nativeSessionID != nid
				if changed {
					h.nativeSessionID = nid
				}
				cb := h.onNativeSession
				h.mu.Unlock()
				if changed && cb != nil {
					cb(nid)
				}
				continue
			}
			if ev.Type == core.EventSystemNotice {
				if outcome, _ := parseNoticeTurnOutcome(ev.Payload); outcome != TurnOutcomeNone {
					sawTerminal = true
				}
			}
			h.sendEvent(ev)
		}
	}()
	return nil
}

func (h *remoteWorkerHandle) sendEvent(ev core.CanonicalEvent) {
	select {
	case <-h.closedCh:
		return
	default:
	}
	select {
	case h.events <- ev:
	case <-h.closedCh:
	}
}

func (h *remoteWorkerHandle) RespondApproval(context.Context, string, core.ApprovalDecision) error {
	return nil
}

func (h *remoteWorkerHandle) Cancel(context.Context) error {
	h.mu.Lock()
	cur := h.cur
	canceled := h.curCanceled
	h.mu.Unlock()
	if canceled != nil {
		canceled.Store(true)
	}
	if cur != nil {
		_ = cur.SetDeadline(time.Now())
		return cur.Close()
	}
	return nil
}

func (h *remoteWorkerHandle) NativeSessionID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.nativeSessionID
}

func (h *remoteWorkerHandle) Events() <-chan core.CanonicalEvent { return h.events }

func (h *remoteWorkerHandle) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	close(h.closedCh)
	cur := h.cur
	h.cur = nil
	h.curCanceled = nil
	h.mu.Unlock()
	if cur != nil {
		_ = cur.SetDeadline(time.Now())
		_ = cur.Close()
	}
	h.wg.Wait()
	close(h.events)
	return nil
}
