package nodemesh

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func TestYamuxNodeMeshEndToEnd(t *testing.T) {
	hub := NewHub()
	const secret = "tok_test_secret_12345"

	onlineCh := make(chan core.NodeInfo, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.AcceptTunnel(
			w, r,
			func(_ context.Context, tok string) (string, bool) {
				return "tok_1", tok == secret
			},
			func(info core.NodeInfo) {
				select {
				case onlineCh <- info:
				default:
				}
			},
			nil,
		)
	}))
	defer srv.Close()

	workDir := t.TempDir()
	sampleFile := filepath.Join(workDir, "hello.txt")
	if err := os.WriteFile(sampleFile, []byte("hello from remote yamux node\n"), 0o644); err != nil {
		t.Fatalf("write sample: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(workDir, "subrepo", ".git"), 0o755); err != nil {
		t.Fatalf("mkdir subrepo: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	agent := NewAgent(AgentConfig{
		ServerURL:      srv.URL,
		Token:          secret,
		NodeID:         "node_test_mac",
		Name:           "Test-MacBook",
		DefaultWorkdir: workDir,
	})
	go func() { _ = agent.RunOnce(ctx) }()

	select {
	case info := <-onlineCh:
		if info.ID != "node_test_mac" || info.Name != "Test-MacBook" || info.Status != "online" {
			t.Fatalf("unexpected online node info: %+v", info)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for node tunnel handshake")
	}

	// 1. Ping over yamux
	rtt, _, err := hub.Ping(ctx, "node_test_mac")
	if err != nil || rtt <= 0 {
		t.Fatalf("Ping failed: rtt=%d err=%v", rtt, err)
	}

	// 2. Concurrent multiplexed ListDirs + ReadFile + Exec over the SINGLE yamux tunnel!
	var wg sync.WaitGroup
	errs := make(chan error, 3)

	wg.Add(3)
	go func() {
		defer wg.Done()
		dirs, err := hub.ListDirs(ctx, "node_test_mac", workDir, "")
		if err != nil {
			errs <- err
			return
		}
		if len(dirs.Entries) != 1 || dirs.Entries[0].Name != "subrepo" || !dirs.Entries[0].IsGit {
			errs <- os.ErrInvalid
		}
	}()
	go func() {
		defer wg.Done()
		fp, err := hub.ReadFile(ctx, "node_test_mac", sampleFile, 4096)
		if err != nil {
			errs <- err
			return
		}
		if !strings.Contains(fp.Content, "hello from remote yamux node") {
			errs <- os.ErrInvalid
		}
	}()
	go func() {
		defer wg.Done()
		res, err := hub.Exec(ctx, "node_test_mac", core.NodeExecRequest{
			Command: "echo yamux_exec_ok",
			Workdir: workDir,
		})
		if err != nil {
			errs <- err
			return
		}
		if res.ExitCode != 0 || !strings.Contains(res.Stdout, "yamux_exec_ok") {
			errs <- os.ErrInvalid
		}
	}()
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent yamux RPC failed: %v", e)
	}

	// 3. Interactive PTY stream over yamux!
	ptyStream, err := hub.OpenPTY(ctx, "node_test_mac", workDir, 80, 24)
	if err != nil {
		t.Fatalf("OpenPTY failed: %v", err)
	}
	defer ptyStream.Close()

	if err := WritePTYFrame(ptyStream, PTYFrameData, []byte("echo YAMUX_PTY_VERIFIED && exit\n")); err != nil {
		t.Fatalf("WritePTYFrame failed: %v", err)
	}
	var out strings.Builder
	_ = ptyStream.SetReadDeadline(time.Now().Add(4 * time.Second))
	for {
		ft, payload, err := ReadPTYFrame(ptyStream)
		if err != nil {
			break
		}
		if ft == PTYFrameData {
			out.Write(payload)
			if strings.Contains(out.String(), "YAMUX_PTY_VERIFIED") {
				break
			}
		}
	}
	if !strings.Contains(out.String(), "YAMUX_PTY_VERIFIED") {
		t.Fatalf("expected PTY output to contain YAMUX_PTY_VERIFIED, got: %q", out.String())
	}
}

func TestAgentFastFailOnAuthRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "invalid token", http.StatusUnauthorized)
	}))
	defer srv.Close()

	var states []string
	agent := NewAgent(AgentConfig{
		ServerURL: srv.URL,
		Token:     "bad_token",
		NodeID:    "node_bad_auth",
		Name:      "BadAuth",
		OnStateChange: func(state, _ string, _ []string) {
			states = append(states, state)
		},
	})

	start := time.Now()
	err := agent.Run(context.Background())
	if !errors.Is(err, ErrAuthRejected) {
		t.Fatalf("expected ErrAuthRejected, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("expected fast fail on 401, took %v", time.Since(start))
	}
	foundAuthFailed := false
	for _, s := range states {
		if s == "auth_failed" {
			foundAuthFailed = true
		}
	}
	if !foundAuthFailed {
		t.Fatalf("expected auth_failed state callback, got %v", states)
	}
}

func TestAgentInstantCancelShutdown(t *testing.T) {
	hub := NewHub()
	const secret = "tok_cancel_test"
	connectedCh := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.AcceptTunnel(
			w, r,
			func(_ context.Context, tok string) (string, bool) { return "tok_1", tok == secret },
			nil,
			nil,
		)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	agent := NewAgent(AgentConfig{
		ServerURL: srv.URL,
		Token:     secret,
		NodeID:    "node_cancel_test",
		Name:      "CancelTest",
		OnStateChange: func(state, _ string, _ []string) {
			if state == "connected" {
				select {
				case connectedCh <- struct{}{}:
				default:
				}
			}
		},
	})

	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()

	select {
	case <-connectedCh:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatalf("timed out waiting for tunnel connection")
	}

	cancelAt := time.Now()
	cancel()

	select {
	case <-done:
		if elapsed := time.Since(cancelAt); elapsed > time.Second {
			t.Fatalf("shutdown took too long (%v), expected < 1s", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("agent.Run hung after ctx cancel!")
	}
}

func TestHubKickByTokenID(t *testing.T) {
	hub := NewHub()
	onlineCh := make(chan string, 4)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.AcceptTunnel(
			w, r,
			func(_ context.Context, tok string) (string, bool) {
				switch tok {
				case "secret_revoke":
					return "tok_revoked", true
				case "secret_keep":
					return "tok_keep", true
				default:
					return "", false
				}
			},
			func(info core.NodeInfo) { onlineCh <- info.ID },
			nil,
		)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	revokedDone := make(chan error, 1)
	agentRevoked := NewAgent(AgentConfig{
		ServerURL: srv.URL,
		Token:     "secret_revoke",
		NodeID:    "node_revoked",
		Name:      "RevokedNode",
	})
	go func() { revokedDone <- agentRevoked.RunOnce(ctx) }()

	agentKeep := NewAgent(AgentConfig{
		ServerURL: srv.URL,
		Token:     "secret_keep",
		NodeID:    "node_keep",
		Name:      "KeepNode",
	})
	go func() { _ = agentKeep.RunOnce(ctx) }()

	for i := 0; i < 2; i++ {
		select {
		case <-onlineCh:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for agents to connect")
		}
	}

	kicked := hub.KickByTokenID("tok_revoked")
	if kicked != 1 {
		t.Fatalf("expected KickByTokenID to kick 1 peer, got %d", kicked)
	}
	if hub.IsOnline("node_revoked") {
		t.Fatalf("expected node_revoked to be offline immediately after KickByTokenID")
	}
	select {
	case <-revokedDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("revoked agent tunnel did not disconnect promptly")
	}

	if !hub.IsOnline("node_keep") {
		t.Fatalf("expected node_keep to remain online")
	}
	if _, _, err := hub.Ping(ctx, "node_keep"); err != nil {
		t.Fatalf("expected node_keep Ping to succeed, got %v", err)
	}
}

func TestHubAcceptTunnelReconnectRaceNoStaleOffline(t *testing.T) {
	hub := NewHub()
	const secret = "tok_race_secret"
	onlineCh := make(chan struct{}, 4)
	var offlineCount int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.AcceptTunnel(
			w, r,
			func(_ context.Context, tok string) (string, bool) { return "tok_race", tok == secret },
			func(_ core.NodeInfo) { onlineCh <- struct{}{} },
			func(_ core.NodeInfo) { atomic.AddInt32(&offlineCount, 1) },
		)
	}))
	defer srv.Close()

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	done1 := make(chan error, 1)
	agent1 := NewAgent(AgentConfig{
		ServerURL: srv.URL,
		Token:     secret,
		NodeID:    "node_same_id",
		Name:      "Peer1",
	})
	go func() { done1 <- agent1.RunOnce(ctx1) }()

	select {
	case <-onlineCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for peer 1 online")
	}

	// Peer 2 reconnects with the SAME NodeID, superseding Peer 1.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	done2 := make(chan error, 1)
	agent2 := NewAgent(AgentConfig{
		ServerURL: srv.URL,
		Token:     secret,
		NodeID:    "node_same_id",
		Name:      "Peer2",
	})
	go func() { done2 <- agent2.RunOnce(ctx2) }()

	select {
	case <-onlineCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for peer 2 online")
	}

	// Wait for Peer 1's tunnel to close completely.
	select {
	case <-done1:
	case <-time.After(3 * time.Second):
		t.Fatalf("peer 1 did not close after replacement")
	}
	// Brief grace window for AcceptTunnel goroutine of peer 1 to finish teardown.
	time.Sleep(100 * time.Millisecond)

	if got := atomic.LoadInt32(&offlineCount); got != 0 {
		t.Fatalf("stale peer 1 fired onOffline %d times despite replacement by peer 2", got)
	}
	if !hub.IsOnline("node_same_id") {
		t.Fatalf("expected node_same_id to remain online on peer 2")
	}
	if _, _, err := hub.Ping(ctx2, "node_same_id"); err != nil {
		t.Fatalf("expected Ping on peer 2 to succeed, got %v", err)
	}

	// Now disconnect peer 2 cleanly -> onOffline should fire exactly once.
	cancel2()
	select {
	case <-done2:
	case <-time.After(3 * time.Second):
		t.Fatalf("peer 2 did not exit on cancel")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if atomic.LoadInt32(&offlineCount) == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected onOffline to fire once after active peer 2 disconnected, got %d", atomic.LoadInt32(&offlineCount))
}

func TestReadLocalFileSensitivePathDenylist(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)

	write := func(rel, content string) string {
		t.Helper()
		full := filepath.Join(fakeHome, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return full
	}

	sshKey := write(".ssh/id_rsa", "PRIVATE KEY")
	axonCfg := write(".axon/config.json", `{"secret":"1"}`)
	awsCred := write(".aws/credentials", "aws_secret")
	gnupgFile := write(".gnupg/secring.gpg", "gpg")
	kubeCfg := write(".kube/config", "kube")
	codexAuth := write(".codex/auth.json", `{"token":"x"}`)
	looseEdKey := write("projects/demo/id_ed25519", "ED25519 KEY")
	okFile := write("projects/demo/notes.txt", "safe content")

	// Symlink inside a normal directory pointing to ~/.ssh/id_rsa must also be blocked.
	symlinkPath := filepath.Join(fakeHome, "projects", "demo", "harmless.txt")
	if err := os.Symlink(sshKey, symlinkPath); err != nil {
		t.Fatal(err)
	}

	deniedPaths := []string{
		"~/.ssh/id_rsa",
		"~/.axon/config.json",
		sshKey,
		axonCfg,
		awsCred,
		gnupgFile,
		kubeCfg,
		codexAuth,
		looseEdKey,
		symlinkPath,
	}
	for _, p := range deniedPaths {
		if _, err := readLocalFile(p, 4096); err == nil {
			t.Fatalf("expected readLocalFile(%q) to be blocked, but it succeeded", p)
		}
	}

	prev, err := readLocalFile(okFile, 4096)
	if err != nil {
		t.Fatalf("expected safe file %q to succeed, got %v", okFile, err)
	}
	if prev.Content != "safe content" {
		t.Fatalf("unexpected content: %q", prev.Content)
	}
}

func TestRemoteWorkerStreamToolUsageAndNativeSessionID(t *testing.T) {
	binDir := t.TempDir()
	workDir := t.TempDir()
	extraDir := t.TempDir()
	argsLog := filepath.Join(workDir, "codex_args.log")

	// Fake `codex` CLI emitting realistic NDJSON: thread.started, tool call/result, delta, usage, turn.completed.
	fakeCodex := filepath.Join(binDir, "codex")
	script := `#!/bin/sh
echo "ZONE=$AXON_SESSION_ZONE ARGS=$*" >> ` + argsLog + `
cat >/dev/null
printf '%s\n' '{"type":"thread.started","thread_id":"thread-remote-777"}'
printf '%s\n' '{"type":"item.started","item":{"id":"tc_1","type":"command_execution","command":"echo hi"}}'
printf '%s\n' '{"type":"item.completed","item":{"id":"tc_1","type":"command_execution","command":"echo hi","aggregated_output":"hi\n","exit_code":0,"status":"completed"}}'
printf '%s\n' '{"type":"item.completed","item":{"id":"msg_1","type":"agent_message","text":"ALL_GOOD"}}'
printf '%s\n' '{"type":"turn.completed","usage":{"input_tokens":120,"cached_input_tokens":20,"output_tokens":30}}'
`
	if err := os.WriteFile(fakeCodex, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	hub := NewHub()
	const secret = "tok_worker_test"
	onlineCh := make(chan core.NodeInfo, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.AcceptTunnel(
			w, r,
			func(_ context.Context, tok string) (string, bool) { return "tok_w", tok == secret },
			func(info core.NodeInfo) { onlineCh <- info },
			nil,
		)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	agent := NewAgent(AgentConfig{
		ServerURL:      srv.URL,
		Token:          secret,
		NodeID:         "node_worker_test",
		Name:           "WorkerNode",
		DefaultWorkdir: workDir,
	})
	go func() { _ = agent.RunOnce(ctx) }()

	select {
	case <-onlineCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for node online")
	}

	// Unsupported desktop app pseudo-worker must fail immediately during stream handshake.
	if _, err := hub.OpenWorkerStream(ctx, "node_worker_test", RemoteWorkerReq{
		SessionID:   "sess_bad",
		AdapterName: "agy-desktop",
		Prompt:      "hi",
	}); err == nil {
		t.Fatalf("expected OpenWorkerStream to reject non-CLI agy-desktop")
	}

	// Turn 1: initial execution with ExtraDirs + Zone.
	st1, err := hub.OpenWorkerStream(ctx, "node_worker_test", RemoteWorkerReq{
		SessionID:   "sess_remote_1",
		AdapterName: "codex",
		Workdir:     workDir,
		ExtraDirs:   []string{extraDir},
		Zone:        "work",
		Prompt:      "hello turn 1",
	})
	if err != nil {
		t.Fatalf("OpenWorkerStream turn 1 failed: %v", err)
	}

	var (
		gotNativeID   string
		gotToolCall   bool
		gotToolResult bool
		gotDelta      string
		gotUsage      bool
		gotOutcome    string
	)
	for {
		ev, rErr := ReadWorkerEvent(st1)
		if errors.Is(rErr, io.EOF) {
			break
		}
		if rErr != nil {
			t.Fatalf("ReadWorkerEvent error: %v", rErr)
		}
		if nid, ok := ExtractNativeSessionID(ev); ok {
			gotNativeID = nid
			continue
		}
		switch ev.Type {
		case core.EventWorkerToolCall:
			gotToolCall = true
		case core.EventWorkerToolResult:
			gotToolResult = true
		case core.EventWorkerDelta:
			var p struct {
				Delta string `json:"delta"`
			}
			_ = json.Unmarshal(ev.Payload, &p)
			gotDelta += p.Delta
		case core.EventWorkerUsage:
			gotUsage = true
		case core.EventSystemNotice:
			var p struct {
				Outcome string `json:"outcome"`
			}
			_ = json.Unmarshal(ev.Payload, &p)
			if p.Outcome != "" {
				gotOutcome = p.Outcome
			}
		}
	}
	_ = st1.Close()

	if gotNativeID != "thread-remote-777" {
		t.Fatalf("expected native session id thread-remote-777, got %q", gotNativeID)
	}
	if !gotToolCall || !gotToolResult || !gotUsage || gotDelta != "ALL_GOOD" || gotOutcome != "completed" {
		t.Fatalf("incomplete streamed canonical events: toolCall=%v toolResult=%v usage=%v delta=%q outcome=%q",
			gotToolCall, gotToolResult, gotUsage, gotDelta, gotOutcome)
	}

	// Turn 2: pass discovered NativeSessionID -> real CodexDriver must invoke `exec resume ... thread-remote-777`.
	st2, err := hub.OpenWorkerStream(ctx, "node_worker_test", RemoteWorkerReq{
		SessionID:       "sess_remote_1",
		AdapterName:     "codex",
		Workdir:         workDir,
		NativeSessionID: gotNativeID,
		Prompt:          "hello turn 2",
	})
	if err != nil {
		t.Fatalf("OpenWorkerStream turn 2 failed: %v", err)
	}
	for {
		_, rErr := ReadWorkerEvent(st2)
		if rErr != nil {
			break
		}
	}
	_ = st2.Close()

	logged, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatalf("read args log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(logged)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 codex invocations, got %d: %q", len(lines), string(logged))
	}
	if !strings.Contains(lines[0], "ZONE=work") || !strings.Contains(lines[0], "--add-dir "+extraDir) {
		t.Fatalf("turn 1 missing zone or --add-dir: %q", lines[0])
	}
	if !strings.Contains(lines[1], "exec resume") || !strings.Contains(lines[1], "thread-remote-777") {
		t.Fatalf("turn 2 did not resume native session: %q", lines[1])
	}
}

func TestBuildTunnelWSURLNoTokenAndCheckOrigin(t *testing.T) {
	wsURL, err := buildTunnelWSURL("https://axon.example.com/base?foo=bar")
	if err != nil {
		t.Fatalf("buildTunnelWSURL error: %v", err)
	}
	if wsURL != "wss://axon.example.com/base/api/v1/nodes/tunnel" {
		t.Fatalf("unexpected wsURL: %q", wsURL)
	}
	if strings.Contains(wsURL, "token=") {
		t.Fatalf("wsURL must never include token query param: %q", wsURL)
	}

	// Non-browser client (empty Origin) -> allowed
	reqNoOrigin := httptest.NewRequest(http.MethodGet, "http://axon.local:7788/api/v1/nodes/tunnel", nil)
	if !isAllowedOrigin(reqNoOrigin) {
		t.Fatalf("expected empty Origin to be allowed")
	}
	// Same-origin browser request -> allowed
	reqSameOrigin := httptest.NewRequest(http.MethodGet, "http://axon.local:7788/api/v1/nodes/tunnel", nil)
	reqSameOrigin.Header.Set("Origin", "http://axon.local:7788")
	if !isAllowedOrigin(reqSameOrigin) {
		t.Fatalf("expected same-origin request to be allowed")
	}
	// Cross-origin browser request -> rejected
	reqCrossOrigin := httptest.NewRequest(http.MethodGet, "http://axon.local:7788/api/v1/nodes/tunnel", nil)
	reqCrossOrigin.Header.Set("Origin", "https://evil.example.com")
	if isAllowedOrigin(reqCrossOrigin) {
		t.Fatalf("expected cross-origin request to be rejected")
	}
}

func TestHubRejectsNodeImpersonationAndRevokedTokenRace(t *testing.T) {
	hub := NewHub()
	onlineCh := make(chan string, 4)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.AcceptTunnel(
			w, r,
			func(_ context.Context, tok string) (string, bool) {
				switch tok {
				case "secret_owner":
					return "tok_owner", true
				case "secret_attacker":
					return "tok_attacker", true
				case "secret_revoked":
					return "tok_revoked", true
				default:
					return "", false
				}
			},
			func(info core.NodeInfo) { onlineCh <- info.ID },
			nil,
		)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. Owner registers node_victim with tok_owner.
	owner := NewAgent(AgentConfig{
		ServerURL: srv.URL,
		Token:     "secret_owner",
		NodeID:    "node_victim",
		Name:      "VictimNode",
	})
	go func() { _ = owner.RunOnce(ctx) }()

	select {
	case id := <-onlineCh:
		if id != "node_victim" {
			t.Fatalf("unexpected node online: %q", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for owner node")
	}

	// 2. Attacker with a DIFFERENT valid token attempts to hijack node_victim -> MUST be rejected!
	attacker := NewAgent(AgentConfig{
		ServerURL: srv.URL,
		Token:     "secret_attacker",
		NodeID:    "node_victim",
		Name:      "AttackerNode",
	})
	err := attacker.RunOnce(ctx)
	if !errors.Is(err, ErrAuthRejected) || !strings.Contains(err.Error(), "node_id already owned by another token") {
		t.Fatalf("expected impersonation rejection error, got: %v", err)
	}
	if _, _, pErr := hub.Ping(ctx, "node_victim"); pErr != nil {
		t.Fatalf("expected legitimate owner node_victim to remain healthy, got %v", pErr)
	}

	// 3. Revoke tok_revoked via KickByTokenID before a racing registration completes.
	hub.KickByTokenID("tok_revoked")
	revokedAgent := NewAgent(AgentConfig{
		ServerURL: srv.URL,
		Token:     "secret_revoked",
		NodeID:    "node_after_revoke",
		Name:      "RevokedAgent",
	})
	err = revokedAgent.RunOnce(ctx)
	if !errors.Is(err, ErrAuthRejected) {
		t.Fatalf("expected revoked token to be rejected even if validator returned ok, got: %v", err)
	}
	if hub.IsOnline("node_after_revoke") {
		t.Fatalf("revoked node must not be registered online")
	}
}

func TestHubTriggerSyncRPC(t *testing.T) {
	hub := NewHub()
	const secret = "tok_sync_test"
	onlineCh := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.AcceptTunnel(
			w, r,
			func(_ context.Context, tok string) (string, bool) { return "tok_sync", tok == secret },
			func(info core.NodeInfo) { onlineCh <- info.ID },
			nil,
		)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	gotForceCh := make(chan bool, 2)
	agent := NewAgent(AgentConfig{
		ServerURL: srv.URL,
		Token:     secret,
		NodeID:    "node_sync_rpc",
		Name:      "SyncNode",
		OnSyncRequest: func(_ context.Context, force bool) error {
			gotForceCh <- force
			return nil
		},
	})
	go func() { _ = agent.RunOnce(ctx) }()

	select {
	case <-onlineCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for sync agent")
	}

	if err := hub.TriggerSync(ctx, "node_sync_rpc", true); err != nil {
		t.Fatalf("TriggerSync(force=true) failed: %v", err)
	}
	select {
	case f := <-gotForceCh:
		if !f {
			t.Fatalf("expected force=true callback")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for OnSyncRequest callback")
	}
}
