package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/onecontext"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/version"
)

func main() {
	args := extractGlobalFlags(os.Args[1:])
	if len(args) < 1 {
		printUsage()
		os.Exit(1)
	}

	switch args[0] {
	case "version", "-v", "--version":
		fmt.Println(version.String())
	case "config":
		runConfig(args[1:])
	case "status":
		runStatus()
	case "ls":
		runList()
	case "new":
		runNew(args[1:])
	case "prompt":
		runPromptOnce(args[1:])
	case "attach":
		runAttach(args[1:])
	case "diff":
		runDiff(args[1:])
	case "native":
		runNative(args[1:])
	case "mcp-serve":
		runMCPServe(args[1:])
	case "engines":
		runEngines(args[1:])
	case "providers":
		runProviders(args[1:])
	case "cron", "schedules":
		runCron(args[1:])
	case "feishu":
		runFeishu(args[1:])
	case "node", "nodes":
		runNode(args[1:])
	case "super":
		runSuper(args[1:])
	case "world":
		runWorld(args[1:])
	case "upgrade", "update":
		runUpgrade(args[1:])
	case "backup":
		runBackup(args[1:])
	case "system":
		runSystem(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", args[0])
		printUsage()
		os.Exit(1)
	}
}

func runStatus() {
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(baseAddr() + "/healthz")
	if err != nil {
		fmt.Fprintf(os.Stderr, "axond unreachable at %s: %v\n", baseAddr(), err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	fmt.Printf("axond (%s): %s", baseAddr(), string(body))
}

func runList() {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(baseAddr() + "/api/v1/sessions")
	if err != nil {
		fatalf("list sessions: %v", err)
	}
	defer resp.Body.Close()

	var payload struct {
		Sessions []core.Session `json:"sessions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		fatalf("decode sessions: %v", err)
	}
	if len(payload.Sessions) == 0 {
		fmt.Println("No sessions yet. Create one with: axon new --title \"Fix bug\"")
		return
	}
	fmt.Printf("%-24s %-10s %-10s %-8s %s\n", "SESSION ID", "WORKER", "STATUS", "ZONE", "TITLE")
	for _, s := range payload.Sessions {
		fmt.Printf("%-24s %-10s %-10s %-8s %s\n", s.ID, s.ActiveWorker.AdapterName, s.Status, s.Zone, s.Title)
	}
}

func runNew(args []string) {
	fs := flag.NewFlagSet("new", flag.ExitOnError)
	title := fs.String("title", "", "session title")
	repo := fs.String("repo", "", "optional repository path")
	workerName := fs.String("worker", "", "initial worker adapter")
	_ = fs.Parse(args)

	body, _ := json.Marshal(map[string]string{
		"title":     *title,
		"repo_path": *repo,
		"worker":    *workerName,
	})
	resp, err := http.Post(baseAddr()+"/api/v1/sessions", "application/json", bytes.NewReader(body))
	if err != nil {
		fatalf("create session: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(resp.Body)
		fatalf("create session failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var sess core.Session
	if err := json.NewDecoder(resp.Body).Decode(&sess); err != nil {
		fatalf("decode session: %v", err)
	}
	fmt.Printf("Created %s (worker=%s, workdir=%s)\n", sess.ID, sess.ActiveWorker.AdapterName, sess.WorktreePath)
}

func runPromptOnce(args []string) {
	if len(args) < 2 {
		fatalf("usage: axon prompt <session_id> <text...>")
	}
	sessionID := args[0]
	text := strings.Join(args[1:], " ")
	if err := sendPrompt(sessionID, text); err != nil {
		fatalf("send prompt: %v", err)
	}
	fmt.Println("Prompt accepted.")
}

func runAttach(args []string) {
	if len(args) < 1 {
		fatalf("usage: axon attach <session_id>")
	}
	sessionID := args[0]

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseAddr()+"/api/v1/sessions/"+sessionID+"/stream", nil)
	if err != nil {
		fatalf("build stream request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fatalf("attach stream: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		fatalf("attach failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	fmt.Printf("Attached to %s (Ctrl+C to detach; type `/switch <worker>` to switch engine)\n", sessionID)

	go func() {
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var ev core.CanonicalEvent
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
				continue
			}
			printEvent(ev)
		}
	}()

	stdin := bufio.NewScanner(os.Stdin)
	for {
		if !stdin.Scan() {
			break
		}
		line := strings.TrimSpace(stdin.Text())
		if line == "" {
			continue
		}
		if err := sendPrompt(sessionID, line); err != nil {
			fmt.Fprintf(os.Stderr, "[error] %v\n", err)
		}
	}
}

func runDiff(args []string) {
	if len(args) < 1 {
		fatalf("usage: axon diff <session_id>")
	}
	resp, err := http.Get(baseAddr() + "/api/v1/sessions/" + args[0] + "/diff")
	if err != nil {
		fatalf("get diff: %v", err)
	}
	defer resp.Body.Close()
	var snap core.DiffSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		fatalf("decode diff: %v", err)
	}
	if snap.Status == "" && snap.Diff == "" {
		fmt.Println("(clean working tree)")
		return
	}
	if snap.Status != "" {
		fmt.Println(snap.Status)
	}
	if snap.Diff != "" {
		fmt.Println(snap.Diff)
	}
}

func runNative(args []string) {
	if len(args) < 1 {
		fatalf("usage: axon native <session_id>")
	}
	resp, err := http.Post(baseAddr()+"/api/v1/sessions/"+args[0]+"/native-handoff", "application/json", nil)
	if err != nil {
		fatalf("prepare native handoff: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(resp.Body)
		fatalf("native handoff failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var handoff struct {
		Workdir         string   `json:"workdir"`
		Adapter         string   `json:"adapter"`
		NativeSessionID string   `json:"native_session_id"`
		Command         string   `json:"command"`
		Args            []string `json:"args"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&handoff); err != nil {
		fatalf("decode native handoff: %v", err)
	}

	fmt.Printf("Handing off %s -> %s %s\n", args[0], handoff.Command, strings.Join(handoff.Args, " "))
	cmd := exec.Command(handoff.Command, handoff.Args...)
	if handoff.Workdir != "" {
		cmd.Dir = handoff.Workdir
	}
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fatalf("native cli exited with error: %v", err)
	}
}

func runMCPServe(args []string) {
	fs := flag.NewFlagSet("mcp-serve", flag.ExitOnError)
	dataDir := fs.String("data-dir", "", "Axon data directory (default ~/.axon)")
	_ = fs.Parse(args)

	dir := *dataDir
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".axon")
	}
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		fatalf("open axon.db: %v", err)
	}
	defer st.Close()
	vault, err := onecontext.NewVault(filepath.Join(dir, "vault"), "default", st)
	if err != nil {
		fatalf("init vault: %v", err)
	}
	srv := onecontext.NewMCPServer(vault, st)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := srv.ServeStdio(ctx, os.Stdin, os.Stdout); err != nil {
		fatalf("mcp-serve: %v", err)
	}
}

func runEngines(args []string) {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		args = args[1:]
	}

	type engineItem struct {
		Name             string `json:"name"`
		Label            string `json:"label"`
		Installed        bool   `json:"installed"`
		Mounted          bool   `json:"mounted"`
		IsDefault        bool   `json:"is_default"`
		InstalledVersion string `json:"installed_version"`
		LatestVersion    string `json:"latest_version"`
		UpdateAvailable  bool   `json:"update_available"`
		BinaryPath       string `json:"binary_path"`
	}
	type overview struct {
		Engines          []engineItem `json:"engines"`
		Registry         string       `json:"registry"`
		UpdatesAvailable int          `json:"updates_available"`
	}

	printTable := func(ov overview) {
		fmt.Printf("%-10s %-10s %-14s %-14s %-10s %s\n", "ENGINE", "STATUS", "INSTALLED", "LATEST", "UPDATE", "BINARY")
		for _, e := range ov.Engines {
			st := "not-inst"
			if e.Installed {
				if e.Mounted {
					st = "hosted"
					if e.IsDefault {
						st = "default"
					}
				} else {
					st = "paused"
				}
			}
			iv := e.InstalledVersion
			if iv == "" {
				iv = "-"
			}
			lv := e.LatestVersion
			if lv == "" {
				lv = "-"
			}
			upd := "-"
			if e.UpdateAvailable {
				upd = "AVAILABLE"
			} else if e.Installed && lv != "-" {
				upd = "up-to-date"
			}
			bp := e.BinaryPath
			if bp == "" {
				bp = "-"
			}
			fmt.Printf("%-10s %-10s %-14s %-14s %-10s %s\n", e.Name, st, iv, lv, upd, bp)
		}
		if ov.Registry != "" {
			fmt.Printf("\nRegistry: %s · Updates available: %d\n", ov.Registry, ov.UpdatesAvailable)
		}
	}

	client := &http.Client{Timeout: 3 * time.Minute}
	switch sub {
	case "list", "ls":
		resp, err := client.Get(baseAddr() + "/api/v1/engines")
		if err != nil {
			fatalf("list engines: %v", err)
		}
		defer resp.Body.Close()
		var ov overview
		if err := json.NewDecoder(resp.Body).Decode(&ov); err != nil {
			fatalf("decode engines: %v", err)
		}
		printTable(ov)
	case "scan":
		resp, err := client.Post(baseAddr()+"/api/v1/engines/scan", "application/json", nil)
		if err != nil {
			fatalf("scan engines: %v", err)
		}
		defer resp.Body.Close()
		var ov overview
		if err := json.NewDecoder(resp.Body).Decode(&ov); err != nil {
			fatalf("decode scan: %v", err)
		}
		printTable(ov)
	case "upgrade", "update":
		if len(args) == 0 {
			fatalf("usage: axon engines upgrade <name|--all>")
		}
		if args[0] == "--all" || args[0] == "all" {
			resp, err := client.Post(baseAddr()+"/api/v1/engines/upgrade-all", "application/json", nil)
			if err != nil {
				fatalf("upgrade all: %v", err)
			}
			defer resp.Body.Close()
			var out struct {
				Results []struct {
					Engine          string `json:"engine"`
					Status          string `json:"status"`
					PreviousVersion string `json:"previous_version"`
					CurrentVersion  string `json:"current_version"`
					Error           string `json:"error"`
				} `json:"results"`
				Overview overview `json:"overview"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
				fatalf("decode upgrade-all: %v", err)
			}
			if len(out.Results) == 0 {
				fmt.Println("All managed engines are already up to date.")
			}
			for _, r := range out.Results {
				fmt.Printf("[%s] %s (%s -> %s) %s\n", r.Engine, r.Status, r.PreviousVersion, r.CurrentVersion, r.Error)
			}
			fmt.Println()
			printTable(out.Overview)
			return
		}
		target := args[0]
		resp, err := client.Post(baseAddr()+"/api/v1/engines/"+target+"/upgrade", "application/json", nil)
		if err != nil {
			fatalf("upgrade %s: %v", target, err)
		}
		defer resp.Body.Close()
		var out struct {
			Error  string `json:"error"`
			Result struct {
				Status          string `json:"status"`
				PreviousVersion string `json:"previous_version"`
				CurrentVersion  string `json:"current_version"`
				Command         string `json:"command"`
				Output          string `json:"output"`
			} `json:"result"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode >= 300 || out.Error != "" {
			fatalf("upgrade %s failed: %s\n%s", target, out.Error, out.Result.Output)
		}
		fmt.Printf("%s: %s (%s -> %s)\n%s\n", target, out.Result.Status, out.Result.PreviousVersion, out.Result.CurrentVersion, out.Result.Output)
	default:
		fatalf("unknown engines subcommand %q (expected: list | scan | upgrade <name|--all>)", sub)
	}
}

func sendPrompt(sessionID, text string) error {
	body, _ := json.Marshal(map[string]string{
		"text":    text,
		"surface": "tui",
	})
	resp, err := http.Post(baseAddr()+"/api/v1/sessions/"+sessionID+"/prompt", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func printEvent(ev core.CanonicalEvent) {
	fmt.Printf("[#%d %s (%s)] %s\n", ev.Seq, ev.Type, ev.Worker, string(ev.Payload))
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

func printUsage() {
	fmt.Println(`Axon — Personal Super Agent CLI

Usage:
  axon [--addr URL] <command> [args...]

Commands:
  axon version                          Print binary version
  axon config [show | set addr URL | set host H | unset addr|host]
                                        Manage saved client config (~/.axon/client.json)
  axon status                           Check axond daemon health
  axon ls                               List active and historical sessions
  axon new [--title T] [--repo R] [--worker W]
  axon prompt <id> <text...>            Send one prompt to a session
  axon attach <id>                      Attach live SSE stream & interactive prompt
  axon diff <id>                        Show working tree diff for a session
  axon native <id>                      Handoff session to native CLI TUI
  axon mcp-serve [--data-dir D]         Run OneContext MCP stdio server for any Agent CLI
  axon engines [list|scan|upgrade <name|--all>]
                                        Inspect, scan, and upgrade hosted CLI engines
  axon providers [list|targets|import|test|sync|restore]
                                        Manage model providers & safely sync local agent configs
  axon cron [ls|create|run|pause|resume|rm|runs]
                                        Manage recurring & one-shot scheduled Agent tasks
  axon feishu [status|setup|register-status|test]
                                        Initialize Feishu bot (one-click QR or App ID/Secret) & verify delivery
  axon node [join|status|restart|logs|stop|ls|token]
                                        Connect this machine via yamux reverse tunnel & auto-sync sessions
  axon super [spawn|status|send|reply|handover]
                                        Chief-of-Staff Super Router control plane commands
  axon world [overview|cases|case|link|merge|resolve|ask]
                                        Canonical World Model case graph & cross-session control plane
  axon upgrade [--binary P]             Upgrade local axon CLI (alias: update) and restart node daemon smoothly
  axon backup [export|import|target|push|snapshots|restore|verify|prune]
                                        Full primary migration & decoupled incremental cloud/local backups
  axon system [upgrade|status]          Manage cloud axond zero-loss self-upgrade & drain lifecycle`)
}
