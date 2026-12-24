package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/upgrade"
	"github.com/TyrantLucifer/axon/internal/version"
)

const (
	defaultAxonCLIPackage  = "@tyrantlucifer/axon-cli@latest"
	defaultAxonNPMRegistry = ""
)

type daemonArgsFlag []string

func (d *daemonArgsFlag) String() string { return strings.Join(*d, " ") }
func (d *daemonArgsFlag) Set(v string) error {
	*d = append(*d, v)
	return nil
}

func buildNpmUpgradeArgs(pkgSpec, registry string) []string {
	pkg := strings.TrimSpace(pkgSpec)
	if pkg == "" {
		pkg = defaultAxonCLIPackage
	}
	args := []string{"i", "-g", pkg, "--prefer-online", "--force"}
	if reg := strings.TrimSpace(registry); reg != "" {
		args = append(args, "--registry="+reg)
	}
	return args
}

// runUpgrade upgrades the local `axon` CLI binary via npm (`@tyrantlucifer/axon-cli@latest`)
// or a local/RSI build (`--binary <path>`), and seamlessly restarts a running `node_agent` daemon.
func runUpgrade(args []string) {
	fs := flag.NewFlagSet("upgrade", flag.ExitOnError)
	binaryPath := fs.String("binary", "", "path to a local/RSI axon binary to install atomically instead of npm")
	pkgSpec := fs.String("package", defaultAxonCLIPackage, "npm package spec to install")
	registry := fs.String("registry", defaultAxonNPMRegistry, "npm registry URL")
	noRestart := fs.Bool("no-restart", false, "skip restarting a running local node_agent daemon after upgrade")
	_ = fs.Parse(args)

	nodePID, nodeRunning := isNodeDaemonRunning()
	fmt.Printf("Current version : %s\n", version.String())

	var updatedBin string
	if src := strings.TrimSpace(*binaryPath); src != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		verOut, err := upgrade.ValidateBinary(ctx, src)
		cancel()
		if err != nil {
			fatalf("validate --binary %q: %v", src, err)
		}

		exe, err := os.Executable()
		if err != nil {
			fatalf("resolve current axon binary path: %v", err)
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
			exe = resolved
		}
		if err := upgrade.AtomicInstallBinary(src, exe); err != nil {
			fatalf("install binary %q -> %q: %v", src, exe, err)
		}
		updatedBin = exe
		fmt.Printf("Upgraded axon   : %s (%s)\n", exe, verOut)
	} else {
		npmBin, err := exec.LookPath("npm")
		if err != nil {
			fatalf("npm not found in PATH (pass --binary <path> for local/RSI binary upgrades): %v", err)
		}
		npmArgs := buildNpmUpgradeArgs(*pkgSpec, *registry)
		fmt.Printf("Running         : %s %s\n", npmBin, strings.Join(npmArgs, " "))
		cmd := exec.Command(npmBin, npmArgs...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			fatalf("npm upgrade failed: %v", err)
		}
		if found, err := exec.LookPath("axon"); err == nil && found != "" {
			updatedBin = found
		}
		if updatedBin != "" {
			if out, err := exec.Command(updatedBin, "--version").CombinedOutput(); err == nil {
				fmt.Printf("Upgraded version: %s\n", strings.TrimSpace(string(out)))
			}
		}
	}

	if nodeRunning && !*noRestart {
		fmt.Printf("Detected running local node_agent daemon (PID %d) — restarting with upgraded binary...\n", nodePID)
		if updatedBin == "" {
			if found, err := exec.LookPath("axon"); err == nil && found != "" {
				updatedBin = found
			}
		}
		if updatedBin != "" {
			restartCmd := exec.Command(updatedBin, "node", "restart")
			restartCmd.Stdin = os.Stdin
			restartCmd.Stdout = os.Stdout
			restartCmd.Stderr = os.Stderr
			if err := restartCmd.Run(); err != nil {
				fatalf("axon node restart failed after upgrade: %v", err)
			}
		} else {
			runNodeRestart()
		}
	}
}

// runSystem manages control-plane daemon operations such as zero-loss self-upgrades.
func runSystem(args []string) {
	if len(args) == 0 {
		printSystemUsage()
		os.Exit(1)
	}
	switch args[0] {
	case "upgrade":
		runSystemUpgrade(args[1:])
	case "status":
		runSystemStatus(args[1:])
	case "_apply-upgrade":
		runSystemApplyUpgrade(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown system subcommand: %s\n\n", args[0])
		printSystemUsage()
		os.Exit(1)
	}
}

func printSystemUsage() {
	fmt.Println(`Usage:
  axon system upgrade --binary <path> [--server URL] [--drain-timeout 600] [--version VER] [--install-path PATH] [--coalesce]
      Trigger zero-loss graceful drain and atomic self-upgrade of axond via POST /api/v1/system/upgrade.
  axon system status [--server URL]
      Query current axond upgrade / drain status.`)
}

func runSystemUpgrade(args []string) {
	fs := flag.NewFlagSet("system upgrade", flag.ExitOnError)
	binaryPath := fs.String("binary", "", "path to new axond binary (required)")
	serverFlag := fs.String("server", "", "axond control plane URL (defaults to saved axon addr)")
	drainTimeout := fs.Int("drain-timeout", 600, "graceful drain timeout in seconds")
	targetVersion := fs.String("version", "", "optional explicit target version label")
	installPath := fs.String("install-path", "", "optional target install path override on axond host")
	coalesce := fs.Bool("coalesce", false, "coalesce target binary into an active draining upgrade instead of failing with 409")
	_ = fs.Parse(args)

	bin := strings.TrimSpace(*binaryPath)
	if bin == "" {
		fatalf("usage: axon system upgrade --binary <path> [--server URL] [--drain-timeout 600] [--coalesce]")
	}
	if abs, err := filepath.Abs(bin); err == nil {
		bin = abs
	}

	server := normalizeServerAddr(*serverFlag)
	if server == "" {
		server = baseAddr()
	}

	payload := upgrade.UpgradeRequest{
		TargetBinary:       bin,
		TargetVersion:      strings.TrimSpace(*targetVersion),
		TargetInstallPath:  strings.TrimSpace(*installPath),
		DrainTimeoutSec:    *drainTimeout,
		CoalesceIfDraining: *coalesce,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		fatalf("encode upgrade request: %v", err)
	}

	client := &http.Client{Timeout: 30 * time.Second}
	req, err := http.NewRequest(http.MethodPost, server+"/api/v1/system/upgrade", bytes.NewReader(body))
	if err != nil {
		fatalf("build system upgrade request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	attachCLIAuth(req)
	resp, err := client.Do(req)
	if err != nil {
		fatalf("POST %s/api/v1/system/upgrade: %v", server, err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fatalf("system upgrade rejected (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var st upgrade.UpgradeStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		fmt.Println(strings.TrimSpace(string(raw)))
		return
	}
	fmt.Printf("Phase            : %s\n", st.Phase)
	if st.CurrentVersion != "" {
		fmt.Printf("Current Version  : %s\n", st.CurrentVersion)
	}
	if st.TargetVersion != "" {
		fmt.Printf("Target Version   : %s\n", st.TargetVersion)
	}
	if st.TargetBinary != "" {
		fmt.Printf("Target Binary    : %s\n", st.TargetBinary)
	}
	fmt.Printf("Running Sessions : %d\n", st.RunningSessions)
	if st.InFlightDeliveries > 0 {
		fmt.Printf("In-Flight Deliveries: %d\n", st.InFlightDeliveries)
	}
	if st.Coalesced {
		fmt.Printf("Coalesced        : true\n")
	}
	if !st.DrainDeadline.IsZero() {
		fmt.Printf("Drain Deadline   : %s\n", st.DrainDeadline.UTC().Format(time.RFC3339))
	}
	if st.PendingVersion != "" {
		fmt.Printf("Pending Retry    : %s\n", st.PendingVersion)
	}
	for _, s := range st.ActiveSessions {
		fmt.Printf("Active Session   : %s (%s, %ds)\n", s.ID, s.Title, s.ElapsedSec)
	}
	if st.Message != "" {
		fmt.Printf("Message          : %s\n", st.Message)
	}
}

func runSystemStatus(args []string) {
	fs := flag.NewFlagSet("system status", flag.ExitOnError)
	serverFlag := fs.String("server", "", "axond control plane URL (defaults to saved axon addr)")
	_ = fs.Parse(args)

	server := normalizeServerAddr(*serverFlag)
	if server == "" {
		server = baseAddr()
	}
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequest(http.MethodGet, server+"/api/v1/system/upgrade", nil)
	if err != nil {
		fatalf("build system status request: %v", err)
	}
	attachCLIAuth(req)
	resp, err := client.Do(req)
	if err != nil {
		fatalf("GET %s/api/v1/system/upgrade: %v", server, err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fatalf("system status failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var st upgrade.UpgradeStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		fmt.Println(strings.TrimSpace(string(raw)))
		return
	}
	fmt.Printf("Phase            : %s\n", st.Phase)
	if st.CurrentVersion != "" {
		fmt.Printf("Current Version  : %s\n", st.CurrentVersion)
	}
	if st.TargetVersion != "" {
		fmt.Printf("Target Version   : %s\n", st.TargetVersion)
	}
	fmt.Printf("Running Sessions : %d\n", st.RunningSessions)
	if st.InFlightDeliveries > 0 {
		fmt.Printf("In-Flight Deliveries: %d\n", st.InFlightDeliveries)
	}
	if !st.DrainDeadline.IsZero() {
		fmt.Printf("Drain Deadline   : %s\n", st.DrainDeadline.UTC().Format(time.RFC3339))
	}
	if st.PendingVersion != "" {
		fmt.Printf("Pending Retry    : %s\n", st.PendingVersion)
	}
	for _, s := range st.ActiveSessions {
		fmt.Printf("Active Session   : %s (%s, %ds)\n", s.ID, s.Title, s.ElapsedSec)
	}
	if st.Message != "" {
		fmt.Printf("Message          : %s\n", st.Message)
	}
}

// runSystemApplyUpgrade is the internal detached helper entrypoint spawned by axond's upgrade.Manager.
func runSystemApplyUpgrade(args []string) {
	fs := flag.NewFlagSet("system _apply-upgrade", flag.ExitOnError)
	oldPID := fs.Int("old-pid", 0, "PID of currently running axond process")
	targetBinary := fs.String("target-binary", "", "path to validated candidate axond binary")
	installPath := fs.String("install-path", "", "path to installed axond binary to replace")
	backupPath := fs.String("backup-path", "", "optional backup path (defaults to <install-path>.prev)")
	healthURL := fs.String("health-url", "http://127.0.0.1:7788/healthz", "axond healthz URL")
	sessionsURL := fs.String("sessions-url", "", "optional axond sessions URL")
	drainTimeoutSec := fs.Int("drain-timeout", 600, "drain timeout in seconds")
	drainSettleSec := fs.Int("drain-settle", 5, "post-drain settle grace in seconds for Feishu/Web final callbacks")
	stopTimeoutSec := fs.Int("stop-timeout", 5, "graceful stop timeout in seconds")
	canaryTimeoutSec := fs.Int("canary-timeout", 15, "canary health verification timeout in seconds")
	daemonLog := fs.String("daemon-log", "", "path to axond log file")
	statusFile := fs.String("status-file", "", "optional path to write upgrade status JSON")
	targetFile := fs.String("target-file", "", "optional path to coalesced upgrade target spec JSON")
	var daemonArgs daemonArgsFlag
	fs.Var(&daemonArgs, "daemon-arg", "repeatable argument passed to restarted axond")
	_ = fs.Parse(args)

	cfg := upgrade.ApplyConfig{
		OldPID:            *oldPID,
		TargetBinary:      strings.TrimSpace(*targetBinary),
		TargetInstallPath: strings.TrimSpace(*installPath),
		BackupPath:        strings.TrimSpace(*backupPath),
		HealthURL:         strings.TrimSpace(*healthURL),
		SessionsURL:       strings.TrimSpace(*sessionsURL),
		DaemonArgs:        []string(daemonArgs),
		DaemonLogPath:     strings.TrimSpace(*daemonLog),
		StatusFilePath:    strings.TrimSpace(*statusFile),
		TargetFilePath:    strings.TrimSpace(*targetFile),
		DrainTimeout:      time.Duration(*drainTimeoutSec) * time.Second,
		DrainSettleDelay:  time.Duration(*drainSettleSec) * time.Second,
		StopTimeout:       time.Duration(*stopTimeoutSec) * time.Second,
		CanaryTimeout:     time.Duration(*canaryTimeoutSec) * time.Second,
		Logger:            log.New(os.Stderr, "[axon-upgrade] ", log.LstdFlags),
	}

	if err := upgrade.ApplyUpgrade(context.Background(), cfg); err != nil {
		if errors.Is(err, upgrade.ErrDrainTimeout) {
			fmt.Fprintf(os.Stderr, "apply-upgrade failed: %v\n", err)
			os.Exit(upgrade.ExitCodeDrainTimeout)
		}
		fatalf("apply-upgrade failed: %v", err)
	}
}

func cliAuthToken() string {
	if tok := strings.TrimSpace(os.Getenv("AXON_ADMIN_TOKEN")); tok != "" {
		return tok
	}
	return strings.TrimSpace(os.Getenv("AXON_TOKEN"))
}

func attachCLIAuth(req *http.Request) {
	if req == nil {
		return
	}
	if tok := cliAuthToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
}
