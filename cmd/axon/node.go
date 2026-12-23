package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/nodemesh"
)

func runNode(args []string) {
	if len(args) == 0 {
		printNodeUsage()
		os.Exit(1)
	}
	switch args[0] {
	case "join":
		runNodeJoin(args[1:])
	case "sync":
		runNodeSync(args[1:])
	case "status":
		runNodeStatus()
	case "restart":
		runNodeRestart()
	case "logs", "log":
		runNodeLogs(args[1:])
	case "stop":
		runNodeStop()
	case "uninstall":
		runNodeUninstall()
	case "ls", "list":
		runNodeList()
	case "token", "tokens":
		runNodeToken(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown node subcommand: %s\n\n", args[0])
		printNodeUsage()
		os.Exit(1)
	}
}

func printNodeUsage() {
	fmt.Println(`Usage:
  axon node join --server URL --token TOKEN [--name LABEL] [--workdir DIR] [--tags a,b]
                 [--foreground|-f] [--install] [--sync-sessions=true] [--sync-interval 60] [--auto-adopt=true]
      Connect this machine to a cloud Axon control plane via reverse yamux tunnel,
      and continuously incremental-sync local Agent CLI sessions (Codex/Claude/Agy/Pi/DeepSeek).
      Uploaded sessions are automatically adopted and AI-classified by default.
      Runs in background daemon mode by default (never blocks your terminal).
      Pass --foreground / -f to run interactively in the foreground, or --install to register a
      macOS LaunchAgent / Linux systemd user service for automatic boot persistence.
  axon node sync [--force] [--server URL] [--token TOKEN] [--name LABEL] [--agents all] [--days 0] [--auto-adopt=true]
      Run an immediate one-shot sync of local Agent CLI sessions to the Axon control plane.
      Pass --force to ignore cloud byte-size manifest caches and re-upload ALL local sessions.
      Automatically reuses saved server/token/name from 'axon node join' when omitted.
  axon node status
      Show local node daemon status, tunnel health, and real-time historical session sync progress.
  axon node restart
      Restart the background node daemon using the last saved connection arguments.
  axon node logs [-f] [-n 60]
      View or follow background node daemon logs (~/.axon/node_agent.log).
  axon node stop
      Stop the background node daemon process.
  axon node uninstall
      Stop and remove any installed macOS LaunchAgent / Linux systemd user service.
  axon node ls
      List local and remote nodes registered on axond.
  axon node token [ls | create --name LABEL | rm ID]
      Manage revocable join tokens for remote nodes.`)
}

func runNodeJoin(args []string) {
	fs := flag.NewFlagSet("node join", flag.ExitOnError)
	daemon := fs.Bool("daemon", true, "Run node agent in background daemon mode (default true)")
	daemonShort := fs.Bool("d", true, "Shorthand for --daemon (default true)")
	foreground := fs.Bool("foreground", false, "Run in the foreground instead of background daemon mode")
	foregroundShort := fs.Bool("f", false, "Shorthand for --foreground")
	installSvc := fs.Bool("install", false, "Install and start as a persistent OS background service (macOS LaunchAgent / Linux systemd)")
	server := fs.String("server", "", "Axon control plane URL (defaults to saved axon addr)")
	token := fs.String("token", os.Getenv("AXON_NODE_TOKEN"), "Node join token (or AXON_NODE_TOKEN env)")
	name := fs.String("name", "", "Display name for this node (defaults to hostname)")
	workdir := fs.String("workdir", "", "Default working directory on this node")
	tagsRaw := fs.String("tags", "", "Optional comma-separated tags (e.g. mac,gpu)")
	nodeID := fs.String("id", "", "Optional explicit node ID (defaults to persistent ~/.axon/node_id)")
	syncSessions := fs.Bool("sync-sessions", true, "Automatically incremental-sync local Agent CLI sessions to Axon control plane")
	syncInterval := fs.Int("sync-interval", 60, "Interval in seconds between background local session sync checks (>=15)")
	syncAgents := fs.String("sync-agents", "all", "Comma-separated agents to sync: all,codex,agy,pi,claude,deepseek")
	syncDays := fs.Int("sync-days", 0, "Only sync local sessions modified within the last N days (0 = all)")
	autoAdopt := fs.Bool("auto-adopt", true, "Automatically adopt newly synced local sessions into live Axon sidebar (omitted = follow server policy)")
	projectID := fs.String("project", "", "Optional target project ID when --auto-adopt is enabled")
	_ = fs.Parse(args)
	autoAdoptExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "auto-adopt" {
			autoAdoptExplicit = true
		}
	})
	autoAdoptMode := "auto"
	if autoAdoptExplicit {
		if *autoAdopt {
			autoAdoptMode = "true"
		} else {
			autoAdoptMode = "false"
		}
	}

	srv := strings.TrimSpace(*server)
	if srv == "" {
		srv = baseAddr()
	}
	tok := strings.TrimSpace(*token)
	if err := validateJoinToken(tok); err != nil {
		fatalf("%v", err)
	}

	resolvedNodeID := strings.TrimSpace(*nodeID)
	if resolvedNodeID == "" {
		resolvedNodeID = nodemesh.LoadOrCreateNodeID()
	}
	resolvedName := strings.TrimSpace(*name)
	if resolvedName == "" {
		resolvedName, _ = os.Hostname()
	}

	isDaemonChild := os.Getenv("AXON_NODE_DAEMON_CHILD") == "1"
	if *installSvc && !isDaemonChild {
		installNodeService(args, resolvedNodeID, resolvedName, srv)
		return
	}

	runForeground := isDaemonChild || *foreground || *foregroundShort || (!*daemon) || (!*daemonShort)
	if !runForeground {
		launchNodeJoinDaemon(args, resolvedNodeID, resolvedName, srv)
		return
	}

	// Acquire exclusive daemon lock when running as daemon child (or managed OS service) so
	// two background agents can never race on the same node ID.
	var lockFile *os.File
	if isDaemonChild {
		var err error
		lockFile, err = acquireNodeDaemonLock()
		if err != nil {
			fatalf("another Axon node daemon is already running: %v", err)
		}
		defer releaseNodeDaemonLock(lockFile)
	}

	daemonGen := strings.TrimSpace(os.Getenv("AXON_NODE_DAEMON_GEN"))
	savedArgs := stripDaemonFlags(args)
	updateMeta := func(tunnelState, lastErr string, workers []string) {
		if !isDaemonChild {
			return
		}
		_ = writeNodeDaemonState(nodeDaemonMeta{
			PID:         os.Getpid(),
			Generation:  daemonGen,
			NodeID:      resolvedNodeID,
			Name:        resolvedName,
			ServerURL:   srv,
			LogPath:     nodeDaemonLogPath(),
			Args:        savedArgs,
			TunnelState: tunnelState,
			LastError:   lastErr,
			Workers:     workers,
			StartedAt:   nodeDaemonStartTime,
			UpdatedAt:   time.Now().UTC(),
		})
	}
	nodeDaemonStartTime = time.Now().UTC()
	updateMeta("connecting", "", nil)

	var tags []string
	for _, t := range strings.Split(*tagsRaw, ",") {
		if t = strings.TrimSpace(t); t != "" {
			tags = append(tags, t)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Graceful + guaranteed-bounded signal shutdown:
	// 1st SIGINT/SIGTERM cancels ctx and sets a 2s hard exit watchdog; 2nd Ctrl+C exits immediately.
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		sig := <-sigCh
		if !isDaemonChild {
			fmt.Fprintf(os.Stderr, "\nDisconnecting Axon node (%s)...\n", sig)
		}
		updateMeta("stopping", "", nil)
		cancel()
		go func() {
			select {
			case <-sigCh:
				os.Exit(130)
			case <-time.After(2 * time.Second):
				os.Exit(0)
			}
		}()
	}()

	var syncer *nodeSessionSyncer
	if *syncSessions {
		sourceHost := sanitizeHostSegment(resolvedName, defaultLocalHostTag())
		intervalSec := *syncInterval
		if intervalSec < 15 {
			intervalSec = 15
		}
		syncer = newNodeSessionSyncer(nodeSyncConfig{
			ServerURL:     srv,
			Token:         tok,
			NodeID:        resolvedNodeID,
			SourceHost:    sourceHost,
			Agents:        *syncAgents,
			Days:          *syncDays,
			Interval:      time.Duration(intervalSec) * time.Second,
			AutoAdopt:     *autoAdopt,
			AutoAdoptMode: autoAdoptMode,
			ProjectID:     strings.TrimSpace(*projectID),
		})
		go syncer.Run(ctx)
		fmt.Printf("Auto session sync enabled (node=%s, host=%s, agents=%s, interval=%ds, auto_adopt=%s)\n",
			resolvedNodeID, sourceHost, *syncAgents, intervalSec, autoAdoptMode)
	}

	agent := nodemesh.NewAgent(nodemesh.AgentConfig{
		ServerURL:      srv,
		Token:          tok,
		NodeID:         resolvedNodeID,
		Name:           resolvedName,
		DefaultWorkdir: strings.TrimSpace(*workdir),
		Tags:           tags,
		OnStateChange: func(state, detail string, workers []string) {
			updateMeta(state, detail, workers)
		},
		OnSyncRequest: func(_ context.Context, force bool) error {
			if syncer == nil {
				return fmt.Errorf("session sync is disabled on this node (--sync-sessions=false)")
			}
			syncer.TriggerSync(force)
			return nil
		},
	})
	fmt.Printf("Connecting to Axon control plane at %s via WebSocket + yamux tunnel...\n", srv)
	if err := agent.Run(ctx); err != nil && ctx.Err() == nil {
		updateMeta("error", err.Error(), nil)
		fatalf("node tunnel exited: %v", err)
	}
	updateMeta("stopped", "", nil)
}

func extractFlagValueFromArgs(savedArgs []string, names ...string) string {
	for i := 0; i < len(savedArgs); i++ {
		arg := savedArgs[i]
		for _, n := range names {
			if arg == n && i+1 < len(savedArgs) {
				return strings.TrimSpace(savedArgs[i+1])
			}
			if strings.HasPrefix(arg, n+"=") {
				return strings.TrimSpace(arg[len(n)+1:])
			}
		}
	}
	return ""
}

func runNodeSync(args []string) {
	fs := flag.NewFlagSet("node sync", flag.ExitOnError)
	force := fs.Bool("force", false, "Ignore remote manifest byte-size cache and force re-upload ALL local sessions")
	server := fs.String("server", "", "Axon control plane URL (defaults to saved node daemon server or axon addr)")
	token := fs.String("token", os.Getenv("AXON_NODE_TOKEN"), "Node join token (defaults to saved node daemon token or AXON_NODE_TOKEN)")
	name := fs.String("name", "", "Source host label (defaults to saved node daemon name or hostname)")
	agents := fs.String("agents", "all", "Comma-separated agents to sync: all,codex,agy,pi,claude,deepseek")
	days := fs.Int("days", 0, "Only sync local sessions modified within the last N days (0 = all)")
	autoAdopt := fs.Bool("auto-adopt", true, "Automatically adopt uploaded sessions into live Axon sidebar (omitted = follow server policy)")
	projectID := fs.String("project", "", "Optional target project ID")
	_ = fs.Parse(args)
	autoAdoptExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "auto-adopt" {
			autoAdoptExplicit = true
		}
	})
	autoAdoptMode := "auto"
	if autoAdoptExplicit {
		if *autoAdopt {
			autoAdoptMode = "true"
		} else {
			autoAdoptMode = "false"
		}
	}

	meta, hasMeta := readNodeDaemonMeta()
	srv := strings.TrimSpace(*server)
	if srv == "" && hasMeta && strings.TrimSpace(meta.ServerURL) != "" {
		srv = strings.TrimSpace(meta.ServerURL)
	}
	if srv == "" {
		srv = baseAddr()
	}

	tok := strings.TrimSpace(*token)
	// Security guard: ONLY reuse the saved node daemon token when the target server matches
	// the saved daemon server URL, preventing accidental credential leakage to another host.
	if tok == "" && hasMeta && strings.TrimSpace(meta.ServerURL) != "" &&
		normalizeServerAddr(srv) == normalizeServerAddr(meta.ServerURL) {
		tok = extractFlagValueFromArgs(meta.Args, "--token", "-token")
	}
	if tok != "" {
		if err := validateJoinToken(tok); err != nil {
			fatalf("%v", err)
		}
	}

	resolvedName := strings.TrimSpace(*name)
	if resolvedName == "" && hasMeta && strings.TrimSpace(meta.Name) != "" {
		resolvedName = strings.TrimSpace(meta.Name)
	}
	if resolvedName == "" {
		resolvedName, _ = os.Hostname()
	}
	nodeID := ""
	if hasMeta && strings.TrimSpace(meta.NodeID) != "" {
		nodeID = strings.TrimSpace(meta.NodeID)
	} else {
		nodeID = nodemesh.LoadOrCreateNodeID()
	}

	sourceHost := sanitizeHostSegment(resolvedName, defaultLocalHostTag())
	syncer := newNodeSessionSyncer(nodeSyncConfig{
		ServerURL:     srv,
		Token:         tok,
		NodeID:        nodeID,
		SourceHost:    sourceHost,
		Agents:        *agents,
		Days:          *days,
		AutoAdopt:     *autoAdopt,
		AutoAdoptMode: autoAdoptMode,
		ProjectID:     strings.TrimSpace(*projectID),
	})

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	modeDesc := "增量同步"
	if *force {
		modeDesc = "强制全量重传 (--force)"
	}
	fmt.Printf("[node-sync] 🚀 开始%s（server=%s, host=%s, agents=%s, auto_adopt=%s）\n",
		modeDesc, srv, sourceHost, *agents, autoAdoptMode)
	started := time.Now()
	st, err := syncer.SyncOnceWithOptions(ctx, *force)
	if err != nil {
		fatalf("node sync failed: %v", err)
	}
	fmt.Printf("[node-sync] ✅ %s完成：扫描 %d 条，上传 %d 条，索引 %d 条，自动认领 %d 条，跳过 %d 条，失败 %d 条（耗时 %.1fs）\n",
		modeDesc, st.Scanned, st.Uploaded, st.Indexed, st.Adopted, st.Unchanged, st.Failed, time.Since(started).Seconds())
}

func runNodeList() {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(baseAddr() + "/api/v1/nodes")
	if err != nil {
		fatalf("list nodes: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(resp.Body)
		fatalf("list nodes failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var payload struct {
		Nodes []core.NodeInfo `json:"nodes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		fatalf("decode nodes: %v", err)
	}
	fmt.Printf("%-18s %-10s %-14s %-8s %-22s %s\n", "NODE ID", "STATUS", "OS/ARCH", "RTT", "WORKERS", "NAME")
	for _, n := range payload.Nodes {
		rtt := "-"
		if n.IsLocal {
			rtt = "local"
		} else if n.LatencyMs > 0 {
			rtt = fmt.Sprintf("%dms", n.LatencyMs)
		}
		fmt.Printf("%-18s %-10s %-14s %-8s %-22s %s\n",
			n.ID, n.Status, n.OS+"/"+n.Arch, rtt, strings.Join(n.Workers, ","), n.Name)
	}
}

func runNodeToken(args []string) {
	sub := "ls"
	rest := args
	if len(args) > 0 {
		sub = args[0]
		rest = args[1:]
	}
	switch sub {
	case "ls", "list":
		resp, err := http.Get(baseAddr() + "/api/v1/nodes/tokens")
		if err != nil {
			fatalf("list tokens: %v", err)
		}
		defer resp.Body.Close()
		var payload struct {
			Tokens []core.NodeToken `json:"tokens"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&payload)
		if len(payload.Tokens) == 0 {
			fmt.Println("No node tokens yet. Run: axon node token create --name \"My Mac\"")
			return
		}
		for _, t := range payload.Tokens {
			fmt.Printf("%-24s  %-18s  %s\n", t.ID, t.Name, t.Token)
		}

	case "create":
		fs := flag.NewFlagSet("node token create", flag.ExitOnError)
		name := fs.String("name", "Remote Node", "token label")
		_ = fs.Parse(rest)
		body, _ := json.Marshal(map[string]string{"name": *name})
		resp, err := http.Post(baseAddr()+"/api/v1/nodes/tokens", "application/json", bytes.NewReader(body))
		if err != nil {
			fatalf("create token: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			raw, _ := io.ReadAll(resp.Body)
			fatalf("create token failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var tok core.NodeToken
		_ = json.NewDecoder(resp.Body).Decode(&tok)
		fmt.Printf("Created token %s (%s)\n\nRun on your remote machine (background daemon):\n  axon node join -d --server %s --token %s --name %q\n",
			tok.ID, tok.Name, baseAddr(), tok.Token, tok.Name)

	case "rm", "delete":
		if len(rest) == 0 {
			fatalf("usage: axon node token rm <token_id>")
		}
		req, _ := http.NewRequest(http.MethodDelete, baseAddr()+"/api/v1/nodes/tokens/"+rest[0], nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			fatalf("delete token: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			raw, _ := io.ReadAll(resp.Body)
			fatalf("delete token failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		fmt.Printf("Revoked token %s\n", rest[0])

	default:
		fatalf("unknown node token subcommand: %s", sub)
	}
}

func isMaskedJoinToken(raw string) bool {
	t := strings.TrimSpace(raw)
	if t == "" {
		return false
	}
	lower := strings.ToLower(t)
	return strings.HasPrefix(lower, "sha256:") ||
		strings.Contains(t, "...") ||
		strings.Contains(t, "••••") ||
		strings.Contains(t, "****")
}

func validateJoinToken(raw string) error {
	tok := strings.TrimSpace(raw)
	if tok == "" {
		return fmt.Errorf("node join requires --token <TOKEN> (create one via `axon node token create` or Web UI -> 节点)")
	}
	if isMaskedJoinToken(tok) {
		return fmt.Errorf("invalid --token %q: looks like a masked token fingerprint rather than a plaintext join secret (Axon stores only SHA-256 hashes, so existing tokens cannot be re-copied). Generate a new token in Web UI -> 节点 or via `axon node token create`", tok)
	}
	return nil
}
