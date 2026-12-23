package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/gorilla/websocket"

	"github.com/TyrantLucifer/axon/internal/core"
)

const (
	termScrollbackMax  = 64 * 1024 // 64 KiB scrollback replay buffer
	termWriteWait      = 10 * time.Second
	termPingPeriod     = 25 * time.Second
	termReadDeadline   = 180 * time.Second
	maxTerminalsPerSes = 10
)

type termOutMsg struct {
	msgType int
	payload []byte
}

type termClient struct {
	send chan termOutMsg
}

type terminalSummary struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Shell     string    `json:"shell"`
	Cwd       string    `json:"cwd"`
	Alive     bool      `json:"alive"`
	ExitCode  int       `json:"exit_code"`
	CreatedAt time.Time `json:"created_at"`
}

type terminalInstance struct {
	sessionID string
	termID    string
	title     string
	cwd       string
	shell     string
	createdAt time.Time

	mu       sync.Mutex
	ptmx     *os.File
	cmd      *exec.Cmd
	scroll   []byte
	clients  map[*termClient]struct{}
	exited   bool
	exitCode int
	closed   bool
}

type terminalHub struct {
	mu       sync.Mutex
	sessions map[string]map[string]*terminalInstance // sessionID -> termID -> inst
}

func newTerminalHub() *terminalHub {
	return &terminalHub{
		sessions: make(map[string]map[string]*terminalInstance),
	}
}

func detectUserShell() string {
	candidates := []string{
		strings.TrimSpace(os.Getenv("SHELL")),
		"/bin/zsh",
		"/bin/bash",
		"/bin/sh",
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() && (fi.Mode()&0o111 != 0) {
			return c
		}
	}
	return "/bin/sh"
}

func clampTermSize(cols, rows int) (uint16, uint16) {
	if cols < 20 {
		cols = 100
	}
	if cols > 400 {
		cols = 400
	}
	if rows < 6 {
		rows = 24
	}
	if rows > 160 {
		rows = 160
	}
	return uint16(cols), uint16(rows)
}

func sanitizeTermID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return "term-1"
	}
	var b strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
		if b.Len() >= 32 {
			break
		}
	}
	if b.Len() == 0 {
		return "term-1"
	}
	return b.String()
}

func startTerminalInstance(sessionID, termID, title, cwd string, cols, rows uint16) (*terminalInstance, error) {
	shell := detectUserShell()
	if cwd == "" {
		cwd, _ = os.UserHomeDir()
	}
	if cwd == "" {
		cwd = "/"
	}
	if fi, err := os.Stat(cwd); err != nil || !fi.IsDir() {
		home, _ := os.UserHomeDir()
		if home != "" {
			cwd = home
		} else {
			cwd = "/"
		}
	}

	// Explicitly launch an interactive shell (-i) with reset traps so SIGINT/SIGQUIT/SIGHUP
	// inherited from a backgrounded/nohup daemon never break Ctrl+C in child commands.
	shellBase := filepath.Base(shell)
	var cmd *exec.Cmd
	if shellBase == "zsh" || shellBase == "bash" {
		cmd = exec.Command(shell, "-i")
	} else {
		cmd = exec.Command(shell)
	}
	cmd.Dir = cwd

	env := make([]string, 0, len(os.Environ())+6)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TERM=") || strings.HasPrefix(kv, "COLORTERM=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"TERM=xterm-256color",
		"COLORTERM=truecolor",
		"AXON_SESSION_ID="+sessionID,
		"AXON_TERM_ID="+termID,
		"AXON_WORKDIR="+cwd,
	)
	cmd.Env = env

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		return nil, err
	}

	if title == "" {
		title = termID
	}

	inst := &terminalInstance{
		sessionID: sessionID,
		termID:    termID,
		title:     title,
		cwd:       cwd,
		shell:     shellBase,
		createdAt: time.Now(),
		ptmx:      ptmx,
		cmd:       cmd,
		clients:   make(map[*termClient]struct{}),
	}

	go inst.readLoop()
	return inst, nil
}

func (inst *terminalInstance) readLoop() {
	buf := make([]byte, 8192)
	for {
		n, err := inst.ptmx.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			inst.broadcastOutput(chunk)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				_ = err
			}
			break
		}
	}

	exitCode := 0
	if inst.cmd != nil {
		if err := inst.cmd.Wait(); err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				exitCode = exitErr.ExitCode()
			} else {
				exitCode = -1
			}
		}
	}

	exitFrame, _ := json.Marshal(map[string]any{
		"type":    "exit",
		"term_id": inst.termID,
		"code":    exitCode,
	})

	inst.mu.Lock()
	inst.exited = true
	inst.exitCode = exitCode
	for c := range inst.clients {
		select {
		case c.send <- termOutMsg{msgType: websocket.TextMessage, payload: exitFrame}:
		default:
		}
	}
	inst.mu.Unlock()
}

func (inst *terminalInstance) broadcastOutput(chunk []byte) {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	if inst.closed {
		return
	}
	inst.scroll = append(inst.scroll, chunk...)
	if len(inst.scroll) > termScrollbackMax {
		inst.scroll = append([]byte(nil), inst.scroll[len(inst.scroll)-termScrollbackMax:]...)
	}
	for c := range inst.clients {
		select {
		case c.send <- termOutMsg{msgType: websocket.BinaryMessage, payload: chunk}:
		default:
		}
	}
}

func (inst *terminalInstance) summary() terminalSummary {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	return terminalSummary{
		ID:        inst.termID,
		Title:     inst.title,
		Shell:     inst.shell,
		Cwd:       inst.cwd,
		Alive:     !inst.exited && !inst.closed,
		ExitCode:  inst.exitCode,
		CreatedAt: inst.createdAt,
	}
}

func (inst *terminalInstance) attach(c *termClient) ([]byte, bool, int) {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	inst.clients[c] = struct{}{}
	replay := make([]byte, len(inst.scroll))
	copy(replay, inst.scroll)
	return replay, inst.exited, inst.exitCode
}

func (inst *terminalInstance) detach(c *termClient) {
	inst.mu.Lock()
	delete(inst.clients, c)
	inst.mu.Unlock()
}

func (inst *terminalInstance) writeInput(data []byte) error {
	inst.mu.Lock()
	ptmx := inst.ptmx
	closed := inst.closed || inst.exited
	inst.mu.Unlock()
	if closed || ptmx == nil {
		return errors.New("terminal session is closed")
	}
	_, err := ptmx.Write(data)
	return err
}

func (inst *terminalInstance) resize(cols, rows uint16) {
	inst.mu.Lock()
	ptmx := inst.ptmx
	closed := inst.closed || inst.exited
	inst.mu.Unlock()
	if closed || ptmx == nil {
		return
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Cols: cols, Rows: rows})
}

func (inst *terminalInstance) close() {
	inst.mu.Lock()
	if inst.closed {
		inst.mu.Unlock()
		return
	}
	inst.closed = true
	exited := inst.exited
	ptmx := inst.ptmx
	cmd := inst.cmd
	inst.mu.Unlock()

	if ptmx != nil {
		_ = ptmx.Close()
	}
	if !exited && cmd != nil && cmd.Process != nil {
		pid := cmd.Process.Pid
		if pid > 0 {
			_ = syscall.Kill(-pid, syscall.SIGHUP)
		}
		_ = cmd.Process.Signal(syscall.SIGHUP)
		go func(p *os.Process, pgid int) {
			time.Sleep(600 * time.Millisecond)
			inst.mu.Lock()
			alreadyExited := inst.exited
			inst.mu.Unlock()
			if alreadyExited {
				return
			}
			if pgid > 0 {
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
			}
			_ = p.Kill()
		}(cmd.Process, pid)
	}
}

func (h *terminalHub) listSession(sessionID string) []terminalSummary {
	h.mu.Lock()
	defer h.mu.Unlock()
	bucket := h.sessions[sessionID]
	if len(bucket) == 0 {
		return []terminalSummary{}
	}
	out := make([]terminalSummary, 0, len(bucket))
	for _, inst := range bucket {
		out = append(out, inst.summary())
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (h *terminalHub) getOrCreate(sessionID, termID, title, cwd string, cols, rows uint16, reset bool) (*terminalInstance, bool, error) {
	termID = sanitizeTermID(termID)

	h.mu.Lock()
	defer h.mu.Unlock()

	bucket := h.sessions[sessionID]
	if bucket == nil {
		bucket = make(map[string]*terminalInstance)
		h.sessions[sessionID] = bucket
	}

	if cur, ok := bucket[termID]; ok {
		cur.mu.Lock()
		dead := cur.exited || cur.closed
		curTitle := cur.title
		cur.mu.Unlock()
		if !reset && !dead {
			cur.resize(cols, rows)
			return cur, true, nil
		}
		if title == "" {
			title = curTitle
		}
		cur.close()
		delete(bucket, termID)
	}

	if len(bucket) >= maxTerminalsPerSes {
		return nil, false, fmt.Errorf("too many open terminals for session (max %d)", maxTerminalsPerSes)
	}

	if title == "" {
		title = fmt.Sprintf("终端 %d", len(bucket)+1)
	}

	inst, err := startTerminalInstance(sessionID, termID, title, cwd, cols, rows)
	if err != nil {
		return nil, false, err
	}
	bucket[termID] = inst
	return inst, false, nil
}

func (h *terminalHub) closeTerm(sessionID, termID string) {
	termID = sanitizeTermID(termID)
	h.mu.Lock()
	var target *terminalInstance
	if bucket := h.sessions[sessionID]; bucket != nil {
		if inst, ok := bucket[termID]; ok {
			target = inst
			delete(bucket, termID)
		}
		if len(bucket) == 0 {
			delete(h.sessions, sessionID)
		}
	}
	h.mu.Unlock()
	if target != nil {
		target.close()
	}
}

func (h *terminalHub) closeSession(sessionID string) {
	h.mu.Lock()
	bucket := h.sessions[sessionID]
	delete(h.sessions, sessionID)
	h.mu.Unlock()
	for _, inst := range bucket {
		if inst != nil {
			inst.close()
		}
	}
}

// CloseAll terminates all open PTY sessions and their child process groups.
func (h *terminalHub) CloseAll() {
	if h == nil {
		return
	}
	h.mu.Lock()
	all := make([]*terminalInstance, 0)
	for _, bucket := range h.sessions {
		for _, inst := range bucket {
			if inst != nil {
				all = append(all, inst)
			}
		}
	}
	h.sessions = make(map[string]map[string]*terminalInstance)
	h.mu.Unlock()

	for _, inst := range all {
		inst.close()
	}
}

// Close releases resources held by the HTTP API server, including open PTY terminals.
func (s *Server) Close() {
	if s == nil {
		return
	}
	if s.terms != nil {
		s.terms.CloseAll()
	}
}

var termWSUpgrader = websocket.Upgrader{
	ReadBufferSize:  8192,
	WriteBufferSize: 16384,
	CheckOrigin:     isAllowedWSOrigin,
}

func (s *Server) resolveSessionMountsForTerminal(r *http.Request, sessionID string) ([]core.WorkspaceMount, error) {
	sess, err := s.ctrl.GetSession(r.Context(), sessionID)
	if err != nil {
		return nil, err
	}
	mounts := sess.EffectiveMounts()
	seen := make(map[string]bool)
	for _, mt := range mounts {
		seen[filepath.Clean(mt.Path)] = true
		if mt.WorktreePath != "" {
			seen[filepath.Clean(mt.WorktreePath)] = true
		}
	}
	if sess.ProjectID != "" {
		if proj, err := s.ctrl.GetProject(r.Context(), sess.ProjectID); err == nil {
			for _, pm := range proj.EffectiveMounts() {
				key := filepath.Clean(pm.Path)
				if key == "" || seen[key] {
					continue
				}
				seen[key] = true
				pm.Primary = len(mounts) == 0
				mounts = append(mounts, pm)
			}
		}
	}
	return mounts, nil
}

func (s *Server) resolveSessionWorkdir(r *http.Request, sessionID string, requestedCwd string) (string, error) {
	mounts, err := s.resolveSessionMountsForTerminal(r, sessionID)
	if err != nil {
		return "", err
	}
	req := strings.TrimSpace(requestedCwd)
	if req != "" {
		if absReq, err := filepath.Abs(req); err == nil {
			if fi, err := os.Stat(absReq); err == nil && fi.IsDir() {
				// Allow exact mount match or any subdirectory inside a mounted root.
				allowed := make([]string, 0, len(mounts)*2)
				for _, mt := range mounts {
					if mt.WorktreePath != "" {
						allowed = append(allowed, mt.WorktreePath)
					}
					if mt.Path != "" {
						allowed = append(allowed, mt.Path)
					}
				}
				if isPathWithinAny(absReq, allowed) {
					return absReq, nil
				}
			}
		}
	}
	for _, mt := range mounts {
		cand := strings.TrimSpace(mt.EffectivePath())
		if cand == "" {
			continue
		}
		if fi, err := os.Stat(cand); err == nil && fi.IsDir() {
			return cand, nil
		}
	}
	home, _ := os.UserHomeDir()
	return home, nil
}

func (s *Server) handleSessionTerminal(w http.ResponseWriter, r *http.Request, sessionID string, sub []string) {
	if s.terms == nil {
		s.terms = newTerminalHub()
	}

	if len(sub) == 0 {
		switch r.Method {
		case http.MethodGet:
			mounts, _ := s.resolveSessionMountsForTerminal(r, sessionID)
			writeJSON(w, http.StatusOK, map[string]any{
				"terminals": s.terms.listSession(sessionID),
				"mounts":    mounts,
			})
			return
		case http.MethodDelete:
			termID := strings.TrimSpace(r.URL.Query().Get("term_id"))
			if termID != "" {
				s.terms.closeTerm(sessionID, termID)
			} else {
				s.terms.closeSession(sessionID)
			}
			writeJSON(w, http.StatusOK, map[string]string{"status": "closed"})
			return
		default:
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
	}

	switch sub[0] {
	case "restart":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		termID := strings.TrimSpace(r.URL.Query().Get("term_id"))
		if termID != "" {
			s.terms.closeTerm(sessionID, termID)
		} else {
			s.terms.closeSession(sessionID)
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "restarted"})
		return

	case "ws":
		s.handleSessionTerminalWS(w, r, sessionID)
		return

	default:
		writeErr(w, http.StatusNotFound, "unknown terminal subroute")
	}
}

func (s *Server) handleSessionTerminalWS(w http.ResponseWriter, r *http.Request, sessionID string) {
	requestedCwd := strings.TrimSpace(r.URL.Query().Get("cwd"))
	cwd, err := s.resolveSessionWorkdir(r, sessionID, requestedCwd)
	if err != nil {
		writeErr(w, http.StatusNotFound, "session not found")
		return
	}

	termID := sanitizeTermID(r.URL.Query().Get("term_id"))
	title := strings.TrimSpace(r.URL.Query().Get("title"))
	colsParam, _ := strconv.Atoi(r.URL.Query().Get("cols"))
	rowsParam, _ := strconv.Atoi(r.URL.Query().Get("rows"))
	cols, rows := clampTermSize(colsParam, rowsParam)
	reset := r.URL.Query().Get("reset") == "1" || strings.EqualFold(r.URL.Query().Get("reset"), "true")

	conn, err := termWSUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()

	inst, reattached, err := s.terms.getOrCreate(sessionID, termID, title, cwd, cols, rows, reset)
	if err != nil {
		errFrame, _ := json.Marshal(map[string]any{"type": "error", "message": err.Error()})
		_ = conn.WriteMessage(websocket.TextMessage, errFrame)
		return
	}

	client := &termClient{send: make(chan termOutMsg, 256)}
	replay, alreadyExited, exitCode := inst.attach(client)
	defer inst.detach(client)

	done := make(chan struct{})
	var closeDone sync.Once
	stop := func() { closeDone.Do(func() { close(done) }) }

	// Single writer goroutine owns all WebSocket writes.
	go func() {
		ticker := time.NewTicker(termPingPeriod)
		defer ticker.Stop()

		sendMsg := func(msgType int, payload []byte) bool {
			_ = conn.SetWriteDeadline(time.Now().Add(termWriteWait))
			return conn.WriteMessage(msgType, payload) == nil
		}

		readyFrame, _ := json.Marshal(map[string]any{
			"type":       "ready",
			"term_id":    inst.termID,
			"title":      inst.title,
			"cwd":        inst.cwd,
			"shell":      inst.shell,
			"session_id": sessionID,
			"reattached": reattached,
		})
		if !sendMsg(websocket.TextMessage, readyFrame) {
			stop()
			return
		}
		if len(replay) > 0 {
			if !sendMsg(websocket.BinaryMessage, replay) {
				stop()
				return
			}
		}
		if alreadyExited {
			exitFrame, _ := json.Marshal(map[string]any{
				"type":    "exit",
				"term_id": inst.termID,
				"code":    exitCode,
			})
			_ = sendMsg(websocket.TextMessage, exitFrame)
		}

		for {
			select {
			case <-done:
				return
			case msg := <-client.send:
				if !sendMsg(msg.msgType, msg.payload) {
					stop()
					return
				}
			case <-ticker.C:
				_ = conn.SetWriteDeadline(time.Now().Add(termWriteWait))
				if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
					stop()
					return
				}
			}
		}
	}()

	conn.SetReadLimit(1 << 20)
	_ = conn.SetReadDeadline(time.Now().Add(termReadDeadline))
	conn.SetPongHandler(func(string) error {
		_ = conn.SetReadDeadline(time.Now().Add(termReadDeadline))
		return nil
	})

	type clientCmd struct {
		Type string `json:"type"`
		Data string `json:"data"`
		Cols int    `json:"cols"`
		Rows int    `json:"rows"`
	}

	for {
		msgType, raw, err := conn.ReadMessage()
		if err != nil {
			break
		}
		_ = conn.SetReadDeadline(time.Now().Add(termReadDeadline))

		if msgType == websocket.BinaryMessage {
			_ = inst.writeInput(raw)
			continue
		}
		var cmd clientCmd
		if err := json.Unmarshal(raw, &cmd); err != nil {
			continue
		}
		switch cmd.Type {
		case "input":
			if cmd.Data != "" {
				_ = inst.writeInput([]byte(cmd.Data))
			}
		case "resize":
			c, r := clampTermSize(cmd.Cols, cmd.Rows)
			inst.resize(c, r)
		case "ping":
			// client keepalive
		}
	}
	stop()
}
