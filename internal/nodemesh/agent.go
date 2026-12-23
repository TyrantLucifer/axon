package nodemesh

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/creack/pty"
	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
	"github.com/TyrantLucifer/axon/internal/worker/cli"
)

// ErrAuthRejected signals that the control plane permanently rejected the join token (HTTP 401/403).
var ErrAuthRejected = errors.New("node authentication rejected")

// AgentConfig configures a remote node daemon connecting back to an Axon control plane.
type AgentConfig struct {
	ServerURL      string
	Token          string
	NodeID         string
	Name           string
	DefaultWorkdir string
	Tags           []string
	Logger         *log.Logger
	OnStateChange  func(state, detail string, workers []string)
	OnSyncRequest  func(ctx context.Context, force bool) error
}

// Agent dials outbound to axond over WebSocket and serves multiplexed yamux streams locally.
type Agent struct {
	cfg AgentConfig
}

func NewAgent(cfg AgentConfig) *Agent {
	if cfg.Logger == nil {
		cfg.Logger = log.New(os.Stderr, "[axon-node] ", log.LstdFlags)
	}
	return &Agent{cfg: cfg}
}

// LoadOrCreateNodeID returns a stable persistent node ID stored in ~/.axon/node_id.
func LoadOrCreateNodeID() string {
	home, _ := os.UserHomeDir()
	if home != "" {
		fp := filepath.Join(home, ".axon", "node_id")
		if raw, err := os.ReadFile(fp); err == nil {
			if id := strings.TrimSpace(string(raw)); id != "" {
				return id
			}
		}
		var b [6]byte
		_, _ = rand.Read(b[:])
		id := "node_" + hex.EncodeToString(b[:])
		_ = os.MkdirAll(filepath.Dir(fp), 0o755)
		_ = os.WriteFile(fp, []byte(id+"\n"), 0o600)
		return id
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "node_" + hex.EncodeToString(b[:])
}

// hasAntigravityDesktop checks whether the Antigravity Desktop app or its local brain session
// store exists on this machine, even when the standalone `agy` CLI is not installed.
func hasAntigravityDesktop() bool {
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "darwin" {
		for _, appPath := range []string{
			"/Applications/Antigravity.app",
			filepath.Join(home, "Applications", "Antigravity.app"),
		} {
			if fi, err := os.Stat(appPath); err == nil && fi.IsDir() {
				return true
			}
		}
	}
	if home != "" {
		brainDir := filepath.Join(home, ".gemini", "antigravity", "brain")
		if fi, err := os.Stat(brainDir); err == nil && fi.IsDir() {
			return true
		}
	}
	return false
}

// DetectLocalWorkers returns only executable Agent CLIs installed on this node.
// Non-CLI desktop apps (such as Antigravity Desktop) are reported separately via DetectLocalDesktopApps.
func DetectLocalWorkers() []string {
	candidates := []struct {
		name string
		bins []string
	}{
		{"pi", []string{"pi"}},
		{"codex", []string{"codex"}},
		{"agy", []string{"agy"}},
		{"claude", []string{"claude"}},
		{"deepseek", []string{"dsh", "deepseek"}},
	}
	var out []string
	for _, c := range candidates {
		for _, bin := range c.bins {
			if _, ok := cli.ResolveBinary(bin); ok {
				out = append(out, c.name)
				break
			}
		}
	}
	return out
}

// DetectLocalDesktopApps returns detected non-CLI AI desktop apps on this node (e.g. "agy-desktop")
// so they are never advertised as executable worker CLIs.
func DetectLocalDesktopApps(workers []string) []string {
	hasAgyCLI := false
	for _, w := range workers {
		if w == "agy" {
			hasAgyCLI = true
			break
		}
	}
	var apps []string
	if !hasAgyCLI && hasAntigravityDesktop() {
		apps = append(apps, "agy-desktop")
	}
	return apps
}

func (a *Agent) notifyState(state, detail string, workers []string) {
	if a.cfg.OnStateChange != nil {
		a.cfg.OnStateChange(state, detail, workers)
	}
}

// jitterDuration applies ±25% uniform jitter to a backoff duration.
func jitterDuration(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return base
	}
	frac := float64(binary.BigEndian.Uint16(b[:])) / 65535.0 // [0.0, 1.0]
	factor := 0.75 + 0.5*frac                                // [0.75, 1.25]
	d := time.Duration(float64(base) * factor)
	if d <= 0 {
		return base
	}
	return d
}

// Run connects to axond and automatically reconnects with exponential backoff (±25% jitter) until ctx is cancelled.
func (a *Agent) Run(ctx context.Context) error {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		a.notifyState("connecting", "", nil)
		started := time.Now()
		err := a.RunOnce(ctx)
		if ctx.Err() != nil {
			a.notifyState("stopped", "", nil)
			return ctx.Err()
		}
		if errors.Is(err, ErrAuthRejected) {
			a.notifyState("auth_failed", err.Error(), nil)
			return err
		}
		if time.Since(started) > 30*time.Second {
			backoff = time.Second
		}
		wait := jitterDuration(backoff)
		a.notifyState("reconnecting", fmt.Sprintf("%v (retry in %s)", err, wait.Round(10*time.Millisecond)), nil)
		a.cfg.Logger.Printf("tunnel disconnected (%v); reconnecting in %s...", err, wait.Round(10*time.Millisecond))
		select {
		case <-ctx.Done():
			a.notifyState("stopped", "", nil)
			return ctx.Err()
		case <-time.After(wait):
		}
		if backoff < 15*time.Second {
			backoff *= 2
			if backoff > 15*time.Second {
				backoff = 15 * time.Second
			}
		}
	}
}

// RunOnce establishes a single WebSocket + yamux tunnel session and serves incoming streams until disconnect.
func (a *Agent) RunOnce(ctx context.Context) error {
	wsURL, err := buildTunnelWSURL(a.cfg.ServerURL)
	if err != nil {
		return err
	}
	hdr := http.Header{}
	if a.cfg.Token != "" {
		hdr.Set("Authorization", "Bearer "+a.cfg.Token)
	}

	dialer := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
	}
	ws, resp, err := dialer.DialContext(ctx, wsURL, hdr)
	if err != nil {
		if resp != nil {
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
				return fmt.Errorf("%w: HTTP %d from %s", ErrAuthRejected, resp.StatusCode, a.cfg.ServerURL)
			}
			return fmt.Errorf("dial %s (HTTP %d): %w", wsURL, resp.StatusCode, err)
		}
		return fmt.Errorf("dial %s: %w", wsURL, err)
	}

	// Ensure context cancellation immediately unblocks ANY in-flight WebSocket or yamux read/write.
	connDone := make(chan struct{})
	defer close(connDone)
	var closeOnce sync.Once
	forceCloseWS := func() {
		closeOnce.Do(func() {
			_ = ws.Close()
		})
	}
	defer forceCloseWS()
	go func() {
		select {
		case <-ctx.Done():
			forceCloseWS()
		case <-connDone:
		}
	}()

	nodeID := strings.TrimSpace(a.cfg.NodeID)
	if nodeID == "" {
		nodeID = LoadOrCreateNodeID()
	}
	host, _ := os.Hostname()
	home, _ := os.UserHomeDir()
	name := strings.TrimSpace(a.cfg.Name)
	if name == "" {
		name = host
	}
	workdir := strings.TrimSpace(a.cfg.DefaultWorkdir)
	if workdir == "" {
		if wd, err := os.Getwd(); err == nil {
			workdir = wd
		} else {
			workdir = home
		}
	}

	workers := DetectLocalWorkers()
	desktopApps := DetectLocalDesktopApps(workers)
	hello := NodeHello{
		NodeID:         nodeID,
		Name:           name,
		Hostname:       host,
		OS:             runtime.GOOS,
		Arch:           runtime.GOARCH,
		HomeDir:        home,
		DefaultWorkdir: workdir,
		Workers:        workers,
		DesktopApps:    desktopApps,
		Tags:           a.cfg.Tags,
	}
	helloBytes, _ := json.Marshal(hello)
	_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if err := ws.WriteMessage(websocket.TextMessage, helloBytes); err != nil {
		return fmt.Errorf("send hello: %w", err)
	}
	_ = ws.SetWriteDeadline(time.Time{})
	_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, ackRaw, err := ws.ReadMessage()
	if err != nil {
		return fmt.Errorf("read hello ack: %w", err)
	}
	_ = ws.SetReadDeadline(time.Time{})
	var ack struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(ackRaw, &ack); err != nil || !ack.OK {
		return fmt.Errorf("%w: %s", ErrAuthRejected, ack.Error)
	}

	conn := newWSNetConn(ws)
	ysess, err := yamux.Server(conn, defaultYamuxConfig())
	if err != nil {
		return fmt.Errorf("start yamux server: %w", err)
	}
	defer ysess.Close()

	a.notifyState("connected", "", workers)
	a.cfg.Logger.Printf("connected node %q (%s · %s/%s · workers=%v) via yamux tunnel",
		name, nodeID, runtime.GOOS, runtime.GOARCH, workers)

	go func() {
		select {
		case <-ctx.Done():
			forceCloseWS()
			_ = ysess.Close()
		case <-connDone:
		}
	}()

	for {
		stream, err := ysess.AcceptStream()
		if err != nil {
			return err
		}
		go a.handleStream(ctx, stream)
	}
}

func buildTunnelWSURL(serverURL string) (string, error) {
	raw := strings.TrimSpace(serverURL)
	if raw == "" {
		return "", fmt.Errorf("server URL is required")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v1/nodes/tunnel"
	u.RawQuery = ""
	return u.String(), nil
}

func (a *Agent) handleStream(ctx context.Context, st *yamux.Stream) {
	defer st.Close()

	var req StreamRequest
	if err := readJSONFrame(st, &req); err != nil {
		return
	}

	switch req.Op {
	case OpPing:
		workers := DetectLocalWorkers()
		_ = writeJSONFrame(st, StreamResponse{
			OK:          true,
			Workers:     workers,
			DesktopApps: DetectLocalDesktopApps(workers),
		})

	case OpFSDirs:
		res, err := listLocalDirs(req.Path, req.Query)
		if err != nil {
			_ = writeJSONFrame(st, StreamResponse{OK: false, Error: err.Error()})
			return
		}
		data, _ := json.Marshal(res)
		_ = writeJSONFrame(st, StreamResponse{OK: true, Data: data})

	case OpFSRead:
		res, err := readLocalFile(req.Path, req.MaxBytes)
		if err != nil {
			_ = writeJSONFrame(st, StreamResponse{OK: false, Error: err.Error()})
			return
		}
		data, _ := json.Marshal(res)
		_ = writeJSONFrame(st, StreamResponse{OK: true, Data: data})

	case OpExec:
		if req.Exec == nil {
			_ = writeJSONFrame(st, StreamResponse{OK: false, Error: "missing exec request"})
			return
		}
		res, err := runLocalExec(ctx, *req.Exec)
		if err != nil {
			_ = writeJSONFrame(st, StreamResponse{OK: false, Error: err.Error()})
			return
		}
		data, _ := json.Marshal(res)
		_ = writeJSONFrame(st, StreamResponse{OK: true, Data: data})

	case OpPTY:
		a.servePTYStream(ctx, st, req.PTY)

	case OpWorkerRun:
		if req.Worker == nil {
			_ = writeJSONFrame(st, StreamResponse{OK: false, Error: "missing worker request"})
			return
		}
		a.serveWorkerStream(ctx, st, *req.Worker)

	case OpSyncSessions:
		if a.cfg.OnSyncRequest == nil {
			_ = writeJSONFrame(st, StreamResponse{OK: false, Error: "session sync not enabled on this node"})
			return
		}
		force := req.Sync != nil && req.Sync.Force
		if err := a.cfg.OnSyncRequest(ctx, force); err != nil {
			_ = writeJSONFrame(st, StreamResponse{OK: false, Error: err.Error()})
			return
		}
		_ = writeJSONFrame(st, StreamResponse{OK: true})

	default:
		_ = writeJSONFrame(st, StreamResponse{OK: false, Error: "unknown op: " + req.Op})
	}
}

func listLocalDirs(reqPath, query string) (core.NodeFSDirsResponse, error) {
	home, _ := os.UserHomeDir()
	var roots []core.NodeFSRootBookmark
	for _, cand := range []struct{ label, path string }{
		{"projects", filepath.Join(home, "projects")},
		{"Downloads/projects", filepath.Join(home, "Downloads", "projects")},
		{"主目录 (~)", home},
	} {
		if cand.path != "" {
			if st, err := os.Stat(cand.path); err == nil && st.IsDir() {
				roots = append(roots, core.NodeFSRootBookmark{Label: cand.label, Path: cand.path})
			}
		}
	}

	reqPath = strings.TrimSpace(reqPath)
	if reqPath == "" {
		if len(roots) > 0 {
			reqPath = roots[0].Path
		} else {
			reqPath = "/"
		}
	} else if reqPath == "~" && home != "" {
		reqPath = home
	} else if strings.HasPrefix(reqPath, "~/") && home != "" {
		reqPath = filepath.Join(home, reqPath[2:])
	}
	current := filepath.Clean(reqPath)
	info, err := os.Stat(current)
	if err != nil || !info.IsDir() {
		return core.NodeFSDirsResponse{}, fmt.Errorf("directory not found: %s", current)
	}
	rawEntries, err := os.ReadDir(current)
	if err != nil {
		return core.NodeFSDirsResponse{}, err
	}

	q := strings.ToLower(strings.TrimSpace(query))
	showHidden := strings.HasPrefix(q, ".")
	entries := make([]core.NodeFSDirEntry, 0, len(rawEntries))
	for _, de := range rawEntries {
		name := de.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		if name == "node_modules" || name == "__pycache__" {
			continue
		}
		full := filepath.Join(current, name)
		isDir := de.IsDir()
		if !isDir && (de.Type()&os.ModeSymlink != 0) {
			if st, err := os.Stat(full); err == nil && st.IsDir() {
				isDir = true
			}
		}
		if !isDir {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(name), q) {
			continue
		}
		entries = append(entries, core.NodeFSDirEntry{
			Name:    name,
			Path:    full,
			IsGit:   fileExists(filepath.Join(full, ".git")),
			HasDocs: fileExists(filepath.Join(full, "AGENTS.md")) || fileExists(filepath.Join(full, "CLAUDE.md")) || fileExists(filepath.Join(full, "README.md")),
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsGit != entries[j].IsGit {
			return entries[i].IsGit
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	parent := filepath.Dir(current)
	if parent == current {
		parent = ""
	}
	return core.NodeFSDirsResponse{
		Current: current,
		Parent:  parent,
		Roots:   roots,
		Entries: entries,
	}, nil
}

const (
	maxExecOutputBytes    = 256 * 1024 // 256 KiB per stdout/stderr stream
	maxPTYInputFrameBytes = 256 * 1024 // 256 KiB per PTY input frame
)

type limitedBuffer struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.max <= 0 {
		return len(p), nil
	}
	rem := l.max - l.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			_, _ = l.buf.Write(p)
		} else {
			_, _ = l.buf.Write(p[:rem])
			l.truncated = true
		}
	} else if len(p) > 0 {
		l.truncated = true
	}
	// Always report full length written so child processes never block or get SIGPIPE.
	return len(p), nil
}

func (l *limitedBuffer) String() string {
	if !l.truncated {
		return l.buf.String()
	}
	return l.buf.String() + "\n... [output truncated at 256 KiB]"
}

func isSensitiveLocalPath(targetPath, home string) bool {
	clean := filepath.Clean(targetPath)
	norm := filepath.ToSlash(clean)
	lowerNorm := strings.ToLower(norm)
	base := strings.ToLower(filepath.Base(clean))

	// Block private SSH key filenames anywhere on the filesystem.
	if base == "id_rsa" || base == "id_ed25519" ||
		strings.HasPrefix(base, "id_rsa.") || strings.HasPrefix(base, "id_ed25519.") {
		return true
	}

	// Block sensitive directory segments and credential files regardless of mount point.
	segments := strings.Split(strings.Trim(lowerNorm, "/"), "/")
	for _, seg := range segments {
		switch seg {
		case ".ssh", ".axon", ".aws", ".gnupg", ".kube":
			return true
		}
	}
	if strings.HasSuffix(lowerNorm, "/.codex/auth.json") || lowerNorm == ".codex/auth.json" {
		return true
	}

	// Explicit home-relative prefix checks (both raw home and symlink-resolved home).
	var homeRoots []string
	if home != "" {
		homeRoots = append(homeRoots, filepath.Clean(home))
		if resolvedHome, err := filepath.EvalSymlinks(home); err == nil && resolvedHome != "" {
			if cleaned := filepath.Clean(resolvedHome); cleaned != filepath.Clean(home) {
				homeRoots = append(homeRoots, cleaned)
			}
		}
	}
	for _, hr := range homeRoots {
		for _, sub := range []string{".ssh", ".axon", ".aws", ".gnupg", ".kube", filepath.Join(".codex", "auth.json")} {
			denied := filepath.Join(hr, sub)
			if clean == denied || strings.HasPrefix(clean, denied+string(filepath.Separator)) {
				return true
			}
		}
	}
	return false
}

func readLocalFile(path string, maxBytes int64) (core.NodeFilePreview, error) {
	home, _ := os.UserHomeDir()
	path = strings.TrimSpace(path)
	if path == "~" && home != "" {
		path = home
	} else if strings.HasPrefix(path, "~/") && home != "" {
		path = filepath.Join(home, path[2:])
	}
	cleanPath := filepath.Clean(path)
	if isSensitiveLocalPath(cleanPath, home) {
		return core.NodeFilePreview{}, fmt.Errorf("access denied: reading sensitive path is not permitted")
	}
	if resolved, err := filepath.EvalSymlinks(cleanPath); err == nil && resolved != "" {
		if isSensitiveLocalPath(resolved, home) {
			return core.NodeFilePreview{}, fmt.Errorf("access denied: reading sensitive path is not permitted")
		}
	}
	if maxBytes <= 0 || maxBytes > 512*1024 {
		maxBytes = 256 * 1024
	}
	info, err := os.Stat(cleanPath)
	if err != nil {
		return core.NodeFilePreview{}, err
	}
	if info.IsDir() {
		return core.NodeFilePreview{}, fmt.Errorf("path is a directory: %s", cleanPath)
	}
	f, err := os.Open(cleanPath)
	if err != nil {
		return core.NodeFilePreview{}, err
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return core.NodeFilePreview{}, err
	}
	truncated := int64(len(raw)) > maxBytes
	if truncated {
		raw = raw[:maxBytes]
	}
	isBin := bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw)
	content := ""
	if !isBin {
		content = string(raw)
	}
	return core.NodeFilePreview{
		Path:      cleanPath,
		Name:      filepath.Base(cleanPath),
		Size:      info.Size(),
		Content:   content,
		Truncated: truncated,
		IsBinary:  isBin,
	}, nil
}

func runLocalExec(ctx context.Context, req core.NodeExecRequest) (core.NodeExecResponse, error) {
	if strings.TrimSpace(req.Command) == "" {
		return core.NodeExecResponse{}, fmt.Errorf("command is required")
	}
	timeout := time.Duration(req.TimeoutSec) * time.Second
	if timeout <= 0 || timeout > 5*time.Minute {
		timeout = 30 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var cmd *exec.Cmd
	if len(req.Args) > 0 {
		cmd = exec.CommandContext(runCtx, req.Command, req.Args...)
	} else {
		cmd = exec.CommandContext(runCtx, "sh", "-lc", req.Command)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
	if wd := strings.TrimSpace(req.Workdir); wd != "" {
		cmd.Dir = wd
	}
	stdout := &limitedBuffer{max: maxExecOutputBytes}
	stderr := &limitedBuffer{max: maxExecOutputBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	start := time.Now()
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			return core.NodeExecResponse{}, err
		}
	}
	return core.NodeExecResponse{
		ExitCode:   exitCode,
		Stdout:     stdout.String(),
		Stderr:     stderr.String(),
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

func detectNodeShell() string {
	for _, sh := range []string{strings.TrimSpace(os.Getenv("SHELL")), "/bin/zsh", "/bin/bash", "/bin/sh"} {
		if sh == "" {
			continue
		}
		if fi, err := os.Stat(sh); err == nil && !fi.IsDir() {
			return sh
		}
	}
	return "/bin/sh"
}

func (a *Agent) servePTYStream(ctx context.Context, st *yamux.Stream, req *PTYOpenReq) {
	shell := detectNodeShell()
	cmd := exec.CommandContext(ctx, shell, "-l")
	// Note: pty.StartWithSize sets Setsid=true, which creates a new session and process group
	// with pgid == pid; killing -cmd.Process.Pid tears down the entire PTY process group.
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
	if req != nil && strings.TrimSpace(req.Workdir) != "" {
		if fi, err := os.Stat(req.Workdir); err == nil && fi.IsDir() {
			cmd.Dir = req.Workdir
		}
	} else if a.cfg.DefaultWorkdir != "" {
		if fi, err := os.Stat(a.cfg.DefaultWorkdir); err == nil && fi.IsDir() {
			cmd.Dir = a.cfg.DefaultWorkdir
		}
	}
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")

	cols, rows := uint16(120), uint16(32)
	if req != nil {
		if req.Cols > 0 {
			cols = req.Cols
		}
		if req.Rows > 0 {
			rows = req.Rows
		}
	}
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		_ = writeJSONFrame(st, StreamResponse{OK: false, Error: err.Error()})
		return
	}
	defer func() {
		_ = ptmx.Close()
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	if err := writeJSONFrame(st, StreamResponse{OK: true}); err != nil {
		return
	}

	var writeMu sync.Mutex
	sendFrame := func(ft byte, payload []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return WritePTYFrame(st, ft, payload)
	}

	done := make(chan struct{})
	// Stream PTY output -> yamux stream
	go func() {
		defer func() {
			_ = st.Close()
			_ = ptmx.Close()
			close(done)
		}()
		buf := make([]byte, 16*1024)
		for {
			n, rErr := ptmx.Read(buf)
			if n > 0 {
				if err := sendFrame(PTYFrameData, buf[:n]); err != nil {
					return
				}
			}
			if rErr != nil {
				return
			}
		}
	}()

	// Stream yamux input/resize -> PTY
readLoop:
	for {
		ft, payload, rErr := ReadPTYFrame(st)
		if rErr != nil {
			break
		}
		switch ft {
		case PTYFrameData:
			if len(payload) > maxPTYInputFrameBytes {
				payload = payload[:maxPTYInputFrameBytes]
			}
			if len(payload) > 0 {
				if _, wErr := ptmx.Write(payload); wErr != nil {
					break readLoop
				}
			}
		case PTYFrameResize:
			if c, r, ok := DecodePTYResize(payload); ok && c > 0 && r > 0 {
				_ = pty.Setsize(ptmx, &pty.Winsize{Cols: c, Rows: r})
			}
		}
	}
	_ = st.Close()
	_ = ptmx.Close()
	<-done
}

func isTerminalNoticePayload(payload json.RawMessage) bool {
	var parsed struct {
		Outcome string `json:"outcome"`
	}
	if json.Unmarshal(payload, &parsed) == nil {
		switch strings.ToLower(strings.TrimSpace(parsed.Outcome)) {
		case "completed", "interrupted", "failed":
			return true
		}
	}
	return false
}

// serveWorkerStream executes an Agent CLI on the remote node via the authoritative cli.Adapter
// driver and streams all canonical events (deltas, tool calls/results, usage, media, native session ID,
// and terminal system notice with outcome) back over the yamux stream.
func (a *Agent) serveWorkerStream(ctx context.Context, st *yamux.Stream, req RemoteWorkerReq) {
	driver, err := cli.NewDriverByName(req.AdapterName)
	if err != nil {
		_ = writeJSONFrame(st, StreamResponse{OK: false, Error: err.Error()})
		return
	}

	workdir := strings.TrimSpace(req.Workdir)
	if workdir != "" {
		if fi, sErr := os.Stat(workdir); sErr != nil || !fi.IsDir() {
			workdir = ""
		}
	}
	if workdir == "" && a.cfg.DefaultWorkdir != "" {
		if fi, sErr := os.Stat(a.cfg.DefaultWorkdir); sErr == nil && fi.IsDir() {
			workdir = a.cfg.DefaultWorkdir
		}
	}

	extraEnv := append([]string(nil), req.ExtraEnv...)
	if zone := strings.TrimSpace(req.Zone); zone != "" {
		extraEnv = append(extraEnv, "AXON_SESSION_ZONE="+zone)
	}

	var writeMu sync.Mutex
	sendEvent := func(ev core.CanonicalEvent) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return writeJSONFrame(st, ev)
	}

	adapter := cli.NewTurnAdapter(driver)
	defer adapter.Close()
	handle, err := adapter.Start(ctx, worker.StartWorkerReq{
		SessionID:       req.SessionID,
		Workdir:         workdir,
		ExtraDirs:       req.ExtraDirs,
		Model:           req.Model,
		ThinkingLevel:   req.ThinkingLevel,
		NativeSessionID: req.NativeSessionID,
		HandoffContext:  req.HandoffContext,
		ExtraEnv:        extraEnv,
		OnNativeSessionID: func(nativeID string) {
			nativeID = strings.TrimSpace(nativeID)
			if nativeID == "" {
				return
			}
			payload, _ := json.Marshal(NativeSessionPayload{NativeSessionID: nativeID})
			_ = sendEvent(core.CanonicalEvent{
				SessionID: req.SessionID,
				Type:      EventWorkerNativeSession,
				Worker:    driver.Name(),
				Timestamp: time.Now().UTC(),
				Payload:   payload,
			})
		},
	})
	if err != nil {
		_ = writeJSONFrame(st, StreamResponse{OK: false, Error: err.Error()})
		return
	}
	defer handle.Close()

	if err := writeJSONFrame(st, StreamResponse{OK: true}); err != nil {
		return
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Monitor stream close from axond (for CancelTurn) and parent context cancellation.
	go func() {
		var tmp [1]byte
		_, _ = st.Read(tmp[:])
		cancel()
		_ = handle.Cancel(context.Background())
	}()
	go func() {
		<-runCtx.Done()
		_ = handle.Cancel(context.Background())
	}()

	if err := handle.Prompt(runCtx, worker.PromptInput{Text: req.Prompt}); err != nil {
		payload, _ := json.Marshal(map[string]string{
			"message": "remote worker prompt error: " + err.Error(),
			"outcome": "failed",
		})
		_ = sendEvent(core.CanonicalEvent{
			SessionID: req.SessionID,
			Type:      core.EventSystemNotice,
			Worker:    driver.Name(),
			Timestamp: time.Now().UTC(),
			Payload:   payload,
		})
		return
	}

	for ev := range handle.Events() {
		if err := sendEvent(ev); err != nil {
			_ = handle.Cancel(context.Background())
			return
		}
		if ev.Type == core.EventSystemNotice && isTerminalNoticePayload(ev.Payload) {
			return
		}
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
