package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"

	"github.com/TyrantLucifer/axon/internal/auth"
	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/nodemesh"
)

var (
	wsOriginsMu      sync.RWMutex
	allowedWSOrigins []string
)

// SetAllowedWSOrigins configures additional allowed WebSocket Origin entries (URLs or hosts)
// accepted by node PTY WebSocket upgrades alongside same-host and loopback origins.
func SetAllowedWSOrigins(origins []string) {
	wsOriginsMu.Lock()
	defer wsOriginsMu.Unlock()
	if len(origins) == 0 {
		allowedWSOrigins = nil
		return
	}
	cp := make([]string, len(origins))
	copy(cp, origins)
	allowedWSOrigins = cp
}

// IsAllowedWSOrigin validates the HTTP request's WebSocket Origin header.
func IsAllowedWSOrigin(r *http.Request) bool {
	return isAllowedWSOrigin(r)
}

func isAllowedWSOrigin(r *http.Request) bool {
	wsOriginsMu.RLock()
	configured := allowedWSOrigins
	wsOriginsMu.RUnlock()
	return auth.IsAllowedWSOrigin(r, configured...)
}

type nodeMeshController interface {
	NodeHub() *nodemesh.Hub
	ListNodes(ctx context.Context) ([]core.NodeInfo, error)
	CreateNodeToken(ctx context.Context, name string) (core.NodeToken, error)
	ListNodeTokens(ctx context.Context) ([]core.NodeToken, error)
	DeleteNodeToken(ctx context.Context, id string) error
	ValidateNodeToken(ctx context.Context, secret string) (string, bool)
	OnNodeOnline(info core.NodeInfo)
	OnNodeOffline(info core.NodeInfo)
	DeleteNode(ctx context.Context, nodeID string) error
	PingNode(ctx context.Context, nodeID string) (int64, []string, error)
	UpdateNodeSyncStatus(nodeID string, st core.NodeSyncStatus)
	ListNodeDirs(ctx context.Context, nodeID, path, query string) (core.NodeFSDirsResponse, error)
	ReadNodeFile(ctx context.Context, nodeID, path string) (core.NodeFilePreview, error)
	ExecOnNode(ctx context.Context, nodeID string, req core.NodeExecRequest) (core.NodeExecResponse, error)
	OpenNodePTY(ctx context.Context, nodeID, workdir string, cols, rows uint16) (*yamux.Stream, error)
}

type nodeSyncTriggerController interface {
	TriggerNodeSync(ctx context.Context, nodeID string, force bool) error
}

func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	nc, ok := s.ctrl.(nodeMeshController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "node mesh not supported")
		return
	}
	nodes, err := nc.ListNodes(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes})
}

func (s *Server) handleNodeSubroutes(w http.ResponseWriter, r *http.Request) {
	nc, ok := s.ctrl.(nodeMeshController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "node mesh not supported")
		return
	}
	sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/nodes/"), "/")
	parts := strings.Split(sub, "/")
	if len(parts) == 0 || parts[0] == "" {
		writeErr(w, http.StatusNotFound, "missing node subroute")
		return
	}

	switch parts[0] {
	case "tunnel":
		hub := nc.NodeHub()
		if hub == nil {
			writeErr(w, http.StatusServiceUnavailable, "node mesh hub not ready")
			return
		}
		hub.AcceptTunnel(w, r, nc.ValidateNodeToken, nc.OnNodeOnline, nc.OnNodeOffline)
		return

	case "tokens":
		if len(parts) == 1 {
			switch r.Method {
			case http.MethodGet:
				tokens, err := nc.ListNodeTokens(r.Context())
				if err != nil {
					writeErr(w, http.StatusInternalServerError, err.Error())
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"tokens": tokens})
			case http.MethodPost:
				var req struct {
					Name string `json:"name"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				tok, err := nc.CreateNodeToken(r.Context(), req.Name)
				if err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				writeJSON(w, http.StatusCreated, tok)
			default:
				writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			}
			return
		}
		if len(parts) == 2 && r.Method == http.MethodDelete {
			if err := nc.DeleteNodeToken(r.Context(), parts[1]); err != nil {
				writeErr(w, http.StatusNotFound, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "id": parts[1]})
			return
		}
		writeErr(w, http.StatusNotFound, "unknown node token endpoint")
		return
	}

	nodeID := parts[0]
	if len(parts) == 1 {
		if r.Method == http.MethodDelete {
			if err := nc.DeleteNode(r.Context(), nodeID); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "id": nodeID})
			return
		}
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	switch parts[1] {
	case "ping":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		rtt, workers, err := nc.PingNode(r.Context(), nodeID)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"node_id":    nodeID,
			"latency_ms": rtt,
			"workers":    workers,
		})

	case "sync-status":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var st core.NodeSyncStatus
		if err := json.NewDecoder(r.Body).Decode(&st); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid sync status payload")
			return
		}
		nc.UpdateNodeSyncStatus(nodeID, st)
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "node_id": nodeID})

	case "sync":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		sc, ok := s.ctrl.(nodeSyncTriggerController)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "remote node sync trigger not supported")
			return
		}
		var req struct {
			Force bool `json:"force"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if err := sc.TriggerNodeSync(r.Context(), nodeID, req.Force); err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"status":  "triggered",
			"node_id": nodeID,
			"force":   req.Force,
		})

	case "fs":
		if len(parts) < 3 || r.Method != http.MethodGet {
			writeErr(w, http.StatusNotFound, "unknown node fs endpoint")
			return
		}
		switch parts[2] {
		case "dirs":
			res, err := nc.ListNodeDirs(r.Context(), nodeID, r.URL.Query().Get("path"), r.URL.Query().Get("q"))
			if err != nil {
				writeErr(w, http.StatusBadGateway, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, res)
		case "read":
			res, err := nc.ReadNodeFile(r.Context(), nodeID, r.URL.Query().Get("path"))
			if err != nil {
				writeErr(w, http.StatusBadGateway, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, res)
		default:
			writeErr(w, http.StatusNotFound, "unknown node fs op")
		}

	case "exec":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req core.NodeExecRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		res, err := nc.ExecOnNode(r.Context(), nodeID, req)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)

	case "pty":
		s.handleNodePTYWebSocket(w, r, nc, nodeID)

	default:
		writeErr(w, http.StatusNotFound, "unknown node endpoint")
	}
}

func (s *Server) handleNodePTYWebSocket(w http.ResponseWriter, r *http.Request, nc nodeMeshController, nodeID string) {
	if !isAllowedWSOrigin(r) {
		writeErr(w, http.StatusForbidden, "forbidden websocket origin")
		return
	}
	if !websocket.IsWebSocketUpgrade(r) {
		writeErr(w, http.StatusUpgradeRequired, "websocket upgrade required")
		return
	}

	workdir := strings.TrimSpace(r.URL.Query().Get("workdir"))
	cols, _ := strconv.Atoi(r.URL.Query().Get("cols"))
	rows, _ := strconv.Atoi(r.URL.Query().Get("rows"))
	if cols <= 0 {
		cols = 120
	}
	if rows <= 0 {
		rows = 32
	}

	stream, err := nc.OpenNodePTY(r.Context(), nodeID, workdir, uint16(cols), uint16(rows))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}

	upgrader := websocket.Upgrader{
		ReadBufferSize:  16 * 1024,
		WriteBufferSize: 16 * 1024,
		CheckOrigin:     isAllowedWSOrigin,
	}
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		_ = stream.Close()
		return
	}
	defer func() {
		_ = stream.Close()
		_ = ws.Close()
	}()

	var wsWriteMu sync.Mutex
	writeWS := func(mt int, data []byte) error {
		wsWriteMu.Lock()
		defer wsWriteMu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return ws.WriteMessage(mt, data)
	}

	done := make(chan struct{})
	// yamux PTY stdout -> browser xterm.js WebSocket
	go func() {
		defer close(done)
		for {
			ft, payload, rErr := nodemesh.ReadPTYFrame(stream)
			if rErr != nil {
				return
			}
			if ft == nodemesh.PTYFrameData && len(payload) > 0 {
				if err := writeWS(websocket.BinaryMessage, payload); err != nil {
					return
				}
			}
		}
	}()

	// browser xterm.js WebSocket -> yamux PTY stdin / resize
	for {
		mt, data, rErr := ws.ReadMessage()
		if rErr != nil {
			break
		}
		if mt == websocket.TextMessage {
			var ctrl struct {
				Type string `json:"type"`
				Cols uint16 `json:"cols"`
				Rows uint16 `json:"rows"`
				Data string `json:"data"`
			}
			if json.Unmarshal(data, &ctrl) == nil && ctrl.Type != "" {
				switch ctrl.Type {
				case "resize":
					if ctrl.Cols > 0 && ctrl.Rows > 0 {
						_ = nodemesh.WritePTYFrame(stream, nodemesh.PTYFrameResize, nodemesh.EncodePTYResize(ctrl.Cols, ctrl.Rows))
					}
					continue
				case "input":
					if ctrl.Data != "" {
						_ = nodemesh.WritePTYFrame(stream, nodemesh.PTYFrameData, []byte(ctrl.Data))
					}
					continue
				}
			}
		}
		if len(data) > 0 {
			if err := nodemesh.WritePTYFrame(stream, nodemesh.PTYFrameData, data); err != nil {
				break
			}
		}
	}
	_ = stream.Close()
	<-done
}
