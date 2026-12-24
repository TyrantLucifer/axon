package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func init() {
	allowScriptBinariesForTest = true
}

// TestMockAxondHelper acts as a realistic HTTP daemon when re-execed by mock shell script binaries.
// During normal `go test`, AXON_UPGRADE_TEST_HELPER is unset so it returns immediately.
func TestMockAxondHelper(t *testing.T) {
	if os.Getenv("AXON_UPGRADE_TEST_HELPER") != "1" {
		return
	}

	helperArgs := extractHelperArgs(os.Args)
	fs := flag.NewFlagSet("mock-axond", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:0", "listen address")
	verTag := fs.String("version-tag", "v1", "mock version tag")
	mode := fs.String("mode", "healthy", "healthy | crash | unhealthy-500")
	runningFile := fs.String("running-file", "", "file containing integer running_sessions")
	pidFile := fs.String("pid-file", "", "file to write active PID")
	sessionsOnly := fs.Bool("sessions-only", false, "omit running_sessions from /healthz and serve /api/v1/sessions")
	_ = fs.Parse(helperArgs)

	if *pidFile != "" {
		_ = os.WriteFile(*pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	}

	if *mode == "crash" {
		fmt.Fprintln(os.Stderr, "simulated fatal startup crash")
		os.Exit(1)
	}

	readRunning := func() int {
		if *runningFile == "" {
			return 0
		}
		raw, err := os.ReadFile(*runningFile)
		if err != nil {
			return 0
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || n < 0 {
			return 0
		}
		return n
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		if *mode == "unhealthy-500" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"status":"broken"}`))
			return
		}
		if *mode == "bad-json-200" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"degraded"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"status":  "ok",
			"version": *verTag,
			"pid":     os.Getpid(),
		}
		if !*sessionsOnly {
			resp["running_sessions"] = readRunning()
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("/api/v1/sessions", func(w http.ResponseWriter, _ *http.Request) {
		n := readRunning()
		sessions := make([]map[string]string, 0, n)
		for i := 0; i < n; i++ {
			sessions = append(sessions, map[string]string{
				"id":     fmt.Sprintf("sess_%d", i+1),
				"status": "running",
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"sessions": sessions})
	})

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mock axond listen %s: %v\n", *addr, err)
		os.Exit(2)
	}
	srv := &http.Server{Handler: mux}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)

	go func() {
		<-sigCh
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		os.Exit(0)
	}()

	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(os.Stderr, "mock axond serve: %v\n", err)
		os.Exit(3)
	}
	os.Exit(0)
}

func extractHelperArgs(argv []string) []string {
	for i, a := range argv {
		if a == "--" {
			return argv[i+1:]
		}
	}
	return nil
}

func reserveFreeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve free addr: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func writeMockAxondScript(t *testing.T, path, verTag, mode string, sessionsOnly bool) {
	t.Helper()
	testBin, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test binary: %v", err)
	}
	extra := ""
	if sessionsOnly {
		extra = " --sessions-only"
	}
	script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "axond %s"
  exit 0
fi
AXON_UPGRADE_TEST_HELPER=1 exec %q -test.run=^TestMockAxondHelper$ -- --version-tag=%s --mode=%s%s "$@"
`, verTag, testBin, verTag, mode, extra)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock script %s: %v", path, err)
	}
}

func fetchHealthVersion(healthURL string) (string, int, error) {
	client := &http.Client{Timeout: 1 * time.Second}
	resp, err := client.Get(healthURL)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("status %d: %s", resp.StatusCode, string(body))
	}
	var payload struct {
		Version string `json:"version"`
		PID     int    `json:"pid"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", 0, err
	}
	return payload.Version, payload.PID, nil
}

func waitHealthy(t *testing.T, healthURL, wantVer string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ver, pid, err := fetchHealthVersion(healthURL)
		if err == nil && (wantVer == "" || ver == wantVer) {
			return pid
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("mock daemon at %s did not become healthy with version %q", healthURL, wantVer)
	return 0
}

func cleanupPIDFile(pidFile string) {
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return
	}
	stopProcessGracefully(pid, 1*time.Second, nil)
}

func TestApplyUpgradeSuccessWithDrain(t *testing.T) {
	tmp := t.TempDir()
	installPath := filepath.Join(tmp, "axond")
	candidatePath := filepath.Join(tmp, "axond-v2")
	runningFile := filepath.Join(tmp, "running.txt")
	pidFile := filepath.Join(tmp, "axond.pid")
	daemonLog := filepath.Join(tmp, "axond.log")
	statusFile := filepath.Join(tmp, "upgrade_status.json")

	// Start with 2 active sessions; test fallback via /api/v1/sessions as well!
	if err := os.WriteFile(runningFile, []byte("2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeMockAxondScript(t, installPath, "v1", "healthy", true)
	writeMockAxondScript(t, candidatePath, "v2", "healthy", false)

	addr := reserveFreeAddr(t)
	healthURL := "http://" + addr + "/healthz"
	daemonArgs := []string{"--addr=" + addr, "--running-file=" + runningFile, "--pid-file=" + pidFile}

	cmd := exec.Command(installPath, daemonArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start v1 mock daemon: %v", err)
	}
	oldPID := cmd.Process.Pid
	go func() { _ = cmd.Wait() }()
	t.Cleanup(func() {
		stopProcessGracefully(oldPID, 1*time.Second, nil)
		cleanupPIDFile(pidFile)
	})

	waitHealthy(t, healthURL, "v1")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- ApplyUpgrade(ctx, ApplyConfig{
			OldPID:             oldPID,
			TargetBinary:       candidatePath,
			TargetInstallPath:  installPath,
			HealthURL:          healthURL,
			DaemonArgs:         daemonArgs,
			DaemonLogPath:      daemonLog,
			StatusFilePath:     statusFile,
			DrainTimeout:       5 * time.Second,
			DrainPollInterval:  50 * time.Millisecond,
			StopTimeout:        3 * time.Second,
			CanaryTimeout:      5 * time.Second,
			CanaryPollInterval: 50 * time.Millisecond,
			CanarySuccesses:    3,
			Logger:             log.New(io.Discard, "", 0),
		})
	}()

	// While 2 sessions are still running, v1 MUST stay alive (zero-loss drain!).
	time.Sleep(250 * time.Millisecond)
	ver, _, err := fetchHealthVersion(healthURL)
	if err != nil || ver != "v1" {
		t.Fatalf("expected v1 still serving during active drain, got ver=%q err=%v", ver, err)
	}

	// Finish active sessions -> drain should unblock, swap binary, and verify v2.
	if err := os.WriteFile(runningFile, []byte("0\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := <-errCh; err != nil {
		t.Fatalf("ApplyUpgrade failed: %v", err)
	}

	// Verify v2 is now healthy on the same port.
	ver, newPID, err := fetchHealthVersion(healthURL)
	if err != nil || ver != "v2" {
		t.Fatalf("expected v2 healthy after upgrade, got ver=%q err=%v", ver, err)
	}
	if newPID == oldPID {
		t.Fatalf("expected new daemon PID != old PID %d", oldPID)
	}

	// Verify backup .prev exists and matches v1.
	prevVer, err := ValidateBinary(ctx, installPath+".prev")
	if err != nil || !strings.Contains(prevVer, "v1") {
		t.Fatalf("expected axond.prev to be v1, got ver=%q err=%v", prevVer, err)
	}

	// Verify status file recorded completed.
	rawSt, err := os.ReadFile(statusFile)
	if err != nil {
		t.Fatalf("read status file: %v", err)
	}
	var st UpgradeStatus
	if err := json.Unmarshal(rawSt, &st); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if st.Phase != PhaseCompleted {
		t.Fatalf("expected status phase %q, got %q", PhaseCompleted, st.Phase)
	}
}

func TestApplyUpgradeRollbackOnCrash(t *testing.T) {
	tmp := t.TempDir()
	installPath := filepath.Join(tmp, "axond")
	brokenPath := filepath.Join(tmp, "axond-broken")
	runningFile := filepath.Join(tmp, "running.txt")
	pidFile := filepath.Join(tmp, "axond.pid")
	daemonLog := filepath.Join(tmp, "axond.log")
	statusFile := filepath.Join(tmp, "upgrade_status.json")

	_ = os.WriteFile(runningFile, []byte("0\n"), 0o600)
	writeMockAxondScript(t, installPath, "v1", "healthy", false)
	// Broken binary passes --version sanity check, then crashes on startup!
	writeMockAxondScript(t, brokenPath, "v2-broken", "crash", false)

	addr := reserveFreeAddr(t)
	healthURL := "http://" + addr + "/healthz"
	daemonArgs := []string{"--addr=" + addr, "--running-file=" + runningFile, "--pid-file=" + pidFile}

	cmd := exec.Command(installPath, daemonArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start v1 mock daemon: %v", err)
	}
	oldPID := cmd.Process.Pid
	go func() { _ = cmd.Wait() }()
	t.Cleanup(func() {
		stopProcessGracefully(oldPID, 1*time.Second, nil)
		cleanupPIDFile(pidFile)
	})

	waitHealthy(t, healthURL, "v1")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	err := ApplyUpgrade(ctx, ApplyConfig{
		OldPID:             oldPID,
		TargetBinary:       brokenPath,
		TargetInstallPath:  installPath,
		HealthURL:          healthURL,
		DaemonArgs:         daemonArgs,
		DaemonLogPath:      daemonLog,
		StatusFilePath:     statusFile,
		DrainTimeout:       3 * time.Second,
		DrainPollInterval:  50 * time.Millisecond,
		StopTimeout:        3 * time.Second,
		CanaryTimeout:      3 * time.Second,
		CanaryPollInterval: 50 * time.Millisecond,
		CanarySuccesses:    3,
		Logger:             log.New(io.Discard, "", 0),
	})
	if err == nil {
		t.Fatalf("expected RollbackError for crashing candidate binary, got nil")
	}

	var rbErr *RollbackError
	if !errors.As(err, &rbErr) {
		t.Fatalf("expected *RollbackError, got %T: %v", err, err)
	}
	if !rbErr.RollbackSucceeded {
		t.Fatalf("expected RollbackSucceeded=true, got err=%v", rbErr)
	}

	// Verify old v1 binary is restored and serving healthy HTTP 200 again!
	ver, _, hErr := fetchHealthVersion(healthURL)
	if hErr != nil || ver != "v1" {
		t.Fatalf("expected restored v1 daemon healthy after rollback, got ver=%q err=%v", ver, hErr)
	}
	restoredVer, vErr := ValidateBinary(ctx, installPath)
	if vErr != nil || !strings.Contains(restoredVer, "v1") {
		t.Fatalf("expected restored install binary to be v1, got %q err=%v", restoredVer, vErr)
	}

	rawSt, _ := os.ReadFile(statusFile)
	var st UpgradeStatus
	_ = json.Unmarshal(rawSt, &st)
	if st.Phase != PhaseRolledBack {
		t.Fatalf("expected status phase %q, got %q", PhaseRolledBack, st.Phase)
	}
}

func TestApplyUpgradeRollbackOnUnhealthyHTTP500(t *testing.T) {
	tmp := t.TempDir()
	installPath := filepath.Join(tmp, "axond")
	brokenPath := filepath.Join(tmp, "axond-500")
	runningFile := filepath.Join(tmp, "running.txt")
	pidFile := filepath.Join(tmp, "axond.pid")
	daemonLog := filepath.Join(tmp, "axond.log")

	_ = os.WriteFile(runningFile, []byte("0\n"), 0o600)
	writeMockAxondScript(t, installPath, "v1", "healthy", false)
	// Stays alive and binds port, but returns HTTP 500 on /healthz -> must be killed and rolled back!
	writeMockAxondScript(t, brokenPath, "v2-500", "unhealthy-500", false)

	addr := reserveFreeAddr(t)
	healthURL := "http://" + addr + "/healthz"
	daemonArgs := []string{"--addr=" + addr, "--running-file=" + runningFile, "--pid-file=" + pidFile}

	cmd := exec.Command(installPath, daemonArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start v1 mock daemon: %v", err)
	}
	oldPID := cmd.Process.Pid
	go func() { _ = cmd.Wait() }()
	t.Cleanup(func() {
		stopProcessGracefully(oldPID, 1*time.Second, nil)
		cleanupPIDFile(pidFile)
	})

	waitHealthy(t, healthURL, "v1")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	err := ApplyUpgrade(ctx, ApplyConfig{
		OldPID:             oldPID,
		TargetBinary:       brokenPath,
		TargetInstallPath:  installPath,
		HealthURL:          healthURL,
		DaemonArgs:         daemonArgs,
		DaemonLogPath:      daemonLog,
		DrainTimeout:       3 * time.Second,
		DrainPollInterval:  50 * time.Millisecond,
		StopTimeout:        3 * time.Second,
		CanaryTimeout:      600 * time.Millisecond,
		CanaryPollInterval: 50 * time.Millisecond,
		CanarySuccesses:    3,
		Logger:             log.New(io.Discard, "", 0),
	})
	var rbErr *RollbackError
	if !errors.As(err, &rbErr) || !rbErr.RollbackSucceeded {
		t.Fatalf("expected successful *RollbackError on HTTP 500 canary, got %v", err)
	}
	if rbErr.FailedPID > 0 && isPIDAlive(rbErr.FailedPID) {
		t.Fatalf("expected broken HTTP-500 process pid %d to be killed", rbErr.FailedPID)
	}
	ver, _, hErr := fetchHealthVersion(healthURL)
	if hErr != nil || ver != "v1" {
		t.Fatalf("expected v1 restored after HTTP 500 rollback, got ver=%q err=%v", ver, hErr)
	}
}

func TestManagerTriggerSelfUpgradeValidationAndDrainState(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	helperOut := filepath.Join(tmp, "helper-args.txt")
	releaseFile := filepath.Join(tmp, "release-helper")
	t.Cleanup(func() { _ = os.WriteFile(releaseFile, []byte("1"), 0o600) })

	// Mock `axon` helper CLI that records its arguments and waits until released so draining state is deterministic.
	helperBin := filepath.Join(tmp, "axon")
	helperScript := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %q\nwhile [ ! -f %q ]; do sleep 0.05; done\nexit 0\n", helperOut, releaseFile)
	if err := os.WriteFile(helperBin, []byte(helperScript), 0o755); err != nil {
		t.Fatal(err)
	}

	// Candidate binary initially non-executable (0644) -> TriggerSelfUpgrade should chmod 0755 and pass --version.
	goodBin := filepath.Join(tmp, "axond-candidate")
	if err := os.WriteFile(goodBin, []byte("#!/bin/sh\necho 'axon 0.9.0-rsi'\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Failing --version binary.
	badBin := filepath.Join(tmp, "axond-bad")
	if err := os.WriteFile(badBin, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	activeCount := 3
	mgr := NewManager(ManagerOptions{
		DataDir:           dataDir,
		TargetInstallPath: filepath.Join(tmp, "axond"),
		HelperBinary:      helperBin,
		HealthURL:         "http://127.0.0.1:7788/healthz",
		RunningSessionsFn: func() int { return activeCount },
	})

	if mgr.IsDraining() {
		t.Fatalf("expected fresh manager not draining")
	}

	// 1. Missing binary fails and leaves draining=false.
	if _, err := mgr.TriggerSelfUpgrade(UpgradeRequest{TargetBinary: filepath.Join(tmp, "missing")}); err == nil {
		t.Fatalf("expected error for missing binary")
	}
	if mgr.IsDraining() {
		t.Fatalf("expected draining reset to false after validation failure")
	}

	// 2. Failing --version fails and leaves draining=false.
	if _, err := mgr.TriggerSelfUpgrade(UpgradeRequest{TargetBinary: badBin}); err == nil {
		t.Fatalf("expected error for failing --version binary")
	}
	if mgr.IsDraining() {
		t.Fatalf("expected draining reset to false after --version failure")
	}

	// 3. Valid non-executable binary gets chmod 0755, sets draining=true, and spawns detached helper.
	// Attempting to spoof req.HealthURL/req.SessionsURL must be ignored in favor of ManagerOptions.HealthURL.
	st, err := mgr.TriggerSelfUpgrade(UpgradeRequest{
		TargetBinary:    goodBin,
		DrainTimeoutSec: 120,
		HealthURL:       "http://evil.example/healthz",
		SessionsURL:     "http://evil.example/sessions",
	})
	if err != nil {
		t.Fatalf("TriggerSelfUpgrade failed: %v", err)
	}
	if !mgr.IsDraining() {
		t.Fatalf("expected IsDraining() == true")
	}
	if st.Phase != PhaseDraining || st.RunningSessions != 3 || st.TargetVersion != "axon 0.9.0-rsi" {
		t.Fatalf("unexpected upgrade status: %+v", st)
	}

	// 4. Concurrent upgrade attempt must be rejected.
	if _, err := mgr.TriggerSelfUpgrade(UpgradeRequest{TargetBinary: goodBin}); !errors.Is(err, ErrUpgradeInProgress) {
		t.Fatalf("expected ErrUpgradeInProgress, got %v", err)
	}

	// Wait briefly for detached helper script to flush args.
	deadline := time.Now().Add(2 * time.Second)
	var recorded string
	for time.Now().Before(deadline) {
		if b, rErr := os.ReadFile(helperOut); rErr == nil && len(b) > 0 {
			recorded = string(b)
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(recorded, "system\n_apply-upgrade\n") || !strings.Contains(recorded, "--target-binary\n"+goodBin) {
		t.Fatalf("helper did not receive expected _apply-upgrade args: %q", recorded)
	}
	if strings.Contains(recorded, "evil.example") || !strings.Contains(recorded, "--health-url\nhttp://127.0.0.1:7788/healthz\n") {
		t.Fatalf("helper must use trusted HealthURL, got args: %q", recorded)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "upgrade.log")); err != nil {
		t.Fatalf("expected upgrade.log created: %v", err)
	}

	// 5. Once helper exits while this process is still alive, draining must clear back to PhaseIdle!
	if err := os.WriteFile(releaseFile, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	clearDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(clearDeadline) {
		if !mgr.IsDraining() && mgr.Status().Phase == PhaseIdle {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("expected draining to clear to PhaseIdle after helper exit, got draining=%v status=%+v", mgr.IsDraining(), mgr.Status())
}

func TestApplyUpgradeRollbackUsesRollbackArgsAndRejectsBadCanaryJSON(t *testing.T) {
	tmp := t.TempDir()
	installPath := filepath.Join(tmp, "axond")
	badJSONPath := filepath.Join(tmp, "axond-badjson")
	runningFile := filepath.Join(tmp, "running.txt")
	pidFile := filepath.Join(tmp, "axond.pid")
	daemonLog := filepath.Join(tmp, "axond.log")

	_ = os.WriteFile(runningFile, []byte("0\n"), 0o600)
	writeMockAxondScript(t, installPath, "v1", "healthy", false)
	// Returns HTTP 200 with {"status":"degraded"} -> canary MUST reject and roll back!
	writeMockAxondScript(t, badJSONPath, "v2-degraded", "bad-json-200", false)

	addr := reserveFreeAddr(t)
	healthURL := "http://" + addr + "/healthz"
	candidatePIDFile := filepath.Join(tmp, "candidate.pid")
	originalArgs := []string{"--addr=" + addr, "--running-file=" + runningFile, "--pid-file=" + pidFile}
	// Candidate uses a distinct pid-file; rollback must restore using RollbackArgs (originalArgs).
	candidateArgs := []string{"--addr=" + addr, "--running-file=" + runningFile, "--pid-file=" + candidatePIDFile}

	cmd := exec.Command(installPath, originalArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start v1 mock daemon: %v", err)
	}
	oldPID := cmd.Process.Pid
	go func() { _ = cmd.Wait() }()
	t.Cleanup(func() {
		stopProcessGracefully(oldPID, 1*time.Second, nil)
		cleanupPIDFile(pidFile)
		cleanupPIDFile(candidatePIDFile)
	})

	waitHealthy(t, healthURL, "v1")
	_ = os.Remove(pidFile)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	err := ApplyUpgrade(ctx, ApplyConfig{
		OldPID:             oldPID,
		TargetBinary:       badJSONPath,
		TargetInstallPath:  installPath,
		HealthURL:          healthURL,
		DaemonArgs:         candidateArgs,
		RollbackArgs:       originalArgs,
		DaemonLogPath:      daemonLog,
		DrainTimeout:       3 * time.Second,
		DrainPollInterval:  50 * time.Millisecond,
		StopTimeout:        3 * time.Second,
		CanaryTimeout:      600 * time.Millisecond,
		CanaryPollInterval: 50 * time.Millisecond,
		CanarySuccesses:    3,
		Logger:             log.New(io.Discard, "", 0),
	})
	var rbErr *RollbackError
	if !errors.As(err, &rbErr) || !rbErr.RollbackSucceeded {
		t.Fatalf("expected *RollbackError with RollbackSucceeded=true for non-ok 200 JSON, got %v", err)
	}
	ver, _, hErr := fetchHealthVersion(healthURL)
	if hErr != nil || ver != "v1" {
		t.Fatalf("expected v1 restored via RollbackArgs, got ver=%q err=%v", ver, hErr)
	}
	if _, statErr := os.Stat(pidFile); statErr != nil {
		t.Fatalf("expected rollback restart to use RollbackArgs and recreate %s: %v", pidFile, statErr)
	}
}

func TestApplyUpgradeHonorsDrainSettleDelay(t *testing.T) {
	tmp := t.TempDir()
	installPath := filepath.Join(tmp, "axond")
	v2Path := filepath.Join(tmp, "axond-v2")
	runningFile := filepath.Join(tmp, "running.txt")
	pidFile := filepath.Join(tmp, "axond.pid")
	daemonLog := filepath.Join(tmp, "axond.log")

	_ = os.WriteFile(runningFile, []byte("0\n"), 0o600)
	writeMockAxondScript(t, installPath, "v1", "healthy", false)
	writeMockAxondScript(t, v2Path, "v2", "healthy", false)

	addr := reserveFreeAddr(t)
	healthURL := "http://" + addr + "/healthz"
	daemonArgs := []string{"--addr=" + addr, "--running-file=" + runningFile, "--pid-file=" + pidFile}

	cmd := exec.Command(installPath, daemonArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start v1 mock daemon: %v", err)
	}
	oldPID := cmd.Process.Pid
	go func() { _ = cmd.Wait() }()
	t.Cleanup(func() {
		stopProcessGracefully(oldPID, 1*time.Second, nil)
		cleanupPIDFile(pidFile)
	})
	waitHealthy(t, healthURL, "v1")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	start := time.Now()
	settle := 250 * time.Millisecond
	err := ApplyUpgrade(ctx, ApplyConfig{
		OldPID:             oldPID,
		TargetBinary:       v2Path,
		TargetInstallPath:  installPath,
		HealthURL:          healthURL,
		DaemonArgs:         daemonArgs,
		DaemonLogPath:      daemonLog,
		DrainTimeout:       3 * time.Second,
		DrainPollInterval:  50 * time.Millisecond,
		DrainSettleDelay:   settle,
		StopTimeout:        3 * time.Second,
		CanaryTimeout:      5 * time.Second,
		CanaryPollInterval: 50 * time.Millisecond,
		CanarySuccesses:    2,
		Logger:             log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatalf("ApplyUpgrade with DrainSettleDelay failed: %v", err)
	}
	if elapsed := time.Since(start); elapsed < settle {
		t.Fatalf("expected ApplyUpgrade to wait at least DrainSettleDelay (%s), finished in %s", settle, elapsed)
	}
	ver, _, hErr := fetchHealthVersion(healthURL)
	if hErr != nil || ver != "v2" {
		t.Fatalf("expected v2 healthy after upgrade, got ver=%q err=%v", ver, hErr)
	}
}

func TestProbeRunningSessionsIncludesInFlightDeliveries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","running_sessions":1,"in_flight_deliveries":3,"active_sessions":[{"id":"sess_1","title":"UI Overhaul","elapsed_sec":42}]}`))
	}))
	defer srv.Close()

	res, reachable, err := probeRunningSessions(context.Background(), srv.Client(), srv.URL, "")
	if err != nil || !reachable {
		t.Fatalf("probeRunningSessions failed: reachable=%v err=%v", reachable, err)
	}
	if res.RunningSessions != 1 || res.InFlightDeliveries != 3 || len(res.ActiveSessions) != 1 || res.ActiveSessions[0].ID != "sess_1" {
		t.Fatalf("unexpected probe result: %+v", res)
	}
	summary := formatDrainProgress(res)
	if !strings.Contains(summary, "1 running session(s)") || !strings.Contains(summary, "sess_1:UI Overhaul(42s)") || !strings.Contains(summary, "+ 3 in-flight delivery(ies)") {
		t.Fatalf("unexpected drain progress summary: %q", summary)
	}
}

func TestManagerCoalescePendingUpgradeWhileDrainingAndSingleCutover(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	releaseFile := filepath.Join(tmp, "release-helper")
	t.Cleanup(func() { _ = os.WriteFile(releaseFile, []byte("1"), 0o600) })

	helperBin := filepath.Join(tmp, "axon")
	helperScript := fmt.Sprintf("#!/bin/sh\n# AXON_UPGRADE_TARGET_FILE supported\nwhile [ ! -f %q ]; do sleep 0.05; done\nexit 0\n", releaseFile)
	if err := os.WriteFile(helperBin, []byte(helperScript), 0o755); err != nil {
		t.Fatal(err)
	}

	v2Bin := filepath.Join(tmp, "axond-v2")
	v3Bin := filepath.Join(tmp, "axond-v3")
	writeMockAxondScript(t, v2Bin, "v2", "healthy", false)
	writeMockAxondScript(t, v3Bin, "v3", "healthy", false)

	mgr := NewManager(ManagerOptions{
		DataDir:              dataDir,
		TargetInstallPath:    filepath.Join(tmp, "axond"),
		HelperBinary:         helperBin,
		HealthURL:            "http://127.0.0.1:7788/healthz",
		RunningSessionsFn:    func() int { return 1 },
		InFlightDeliveriesFn: func() int { return 2 },
		ActiveSessionsFn: func() []ActiveSessionInfo {
			return []ActiveSessionInfo{{ID: "sess_ui", Title: "UI Release", ElapsedSec: 15}}
		},
	})

	// 1. First release triggers draining with v2.
	st1, err := mgr.TriggerSelfUpgrade(UpgradeRequest{
		TargetBinary:  v2Bin,
		TargetVersion: "1.0.6",
	})
	if err != nil {
		t.Fatalf("initial TriggerSelfUpgrade failed: %v", err)
	}
	if st1.Phase != PhaseDraining || st1.RunningSessions != 1 || st1.InFlightDeliveries != 2 || len(st1.ActiveSessions) != 1 {
		t.Fatalf("unexpected initial status: %+v", st1)
	}

	// 2. Concurrent second release with CoalesceIfDraining=true updates pending target in place without 409!
	st2, err := mgr.TriggerSelfUpgrade(UpgradeRequest{
		TargetBinary:       v3Bin,
		TargetVersion:      "1.0.7",
		CoalesceIfDraining: true,
	})
	if err != nil {
		t.Fatalf("coalesced TriggerSelfUpgrade failed: %v", err)
	}
	if !st2.Coalesced || st2.TargetVersion != "1.0.7" || !sameCleanPath(st2.TargetBinary, v3Bin) {
		t.Fatalf("expected coalesced v3 status, got: %+v", st2)
	}
	targetFile := filepath.Join(dataDir, "upgrade_target.json")
	spec, ok := readTargetSpecFile(targetFile)
	if !ok || !sameCleanPath(spec.TargetBinary, v3Bin) || spec.TargetVersion != "1.0.7" {
		t.Fatalf("expected upgrade_target.json updated to v3, got ok=%v spec=%+v", ok, spec)
	}

	// 2b. Older semver target MUST NOT downgrade newer coalesced pending target.
	if _, err := mgr.TriggerSelfUpgrade(UpgradeRequest{
		TargetBinary:       v2Bin,
		TargetVersion:      "1.0.6",
		CoalesceIfDraining: true,
	}); err == nil || !strings.Contains(err.Error(), "older version") {
		t.Fatalf("expected downgrade coalescing 1.0.6 over 1.0.7 rejected, got err=%v", err)
	}

	// 3. Once status file enters swapping, coalescing must be rejected with ErrUpgradeInProgress.
	statusFile := filepath.Join(dataDir, "upgrade_status.json")
	writeStatusFile(statusFile, UpgradeStatus{Phase: PhaseSwapping, TargetBinary: v3Bin})
	if _, err := mgr.TriggerSelfUpgrade(UpgradeRequest{
		TargetBinary:       v2Bin,
		TargetVersion:      "1.0.8",
		CoalesceIfDraining: true,
	}); !errors.Is(err, ErrUpgradeInProgress) {
		t.Fatalf("expected ErrUpgradeInProgress once swapping started, got %v", err)
	}

	// Release mock helper cleanly.
	_ = os.WriteFile(releaseFile, []byte("done"), 0o600)

	// 4. End-to-end ApplyUpgrade adopts coalesced v3 binary from targetFile in a single cutover!
	installPath := filepath.Join(tmp, "axond-live")
	runningFile := filepath.Join(tmp, "running.txt")
	pidFile := filepath.Join(tmp, "axond.pid")
	daemonLog := filepath.Join(tmp, "axond.log")
	applyTargetFile := filepath.Join(tmp, "apply_target.json")
	applyStatusFile := filepath.Join(tmp, "apply_status.json")

	_ = os.WriteFile(runningFile, []byte("0\n"), 0o600)
	writeMockAxondScript(t, installPath, "v1", "healthy", false)
	if err := writeTargetSpecFile(applyTargetFile, UpgradeTargetSpec{
		TargetBinary:  v3Bin,
		TargetVersion: "v3",
		UpdatedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	addr := reserveFreeAddr(t)
	healthURL := "http://" + addr + "/healthz"
	daemonArgs := []string{"--addr=" + addr, "--running-file=" + runningFile, "--pid-file=" + pidFile}
	cmd := exec.Command(installPath, daemonArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start v1 mock daemon: %v", err)
	}
	oldPID := cmd.Process.Pid
	go func() { _ = cmd.Wait() }()
	t.Cleanup(func() {
		stopProcessGracefully(oldPID, 1*time.Second, nil)
		cleanupPIDFile(pidFile)
	})
	waitHealthy(t, healthURL, "v1")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := ApplyUpgrade(ctx, ApplyConfig{
		OldPID:             oldPID,
		TargetBinary:       v2Bin, // originally v2, coalesced to v3 via applyTargetFile!
		TargetInstallPath:  installPath,
		HealthURL:          healthURL,
		DaemonArgs:         daemonArgs,
		DaemonLogPath:      daemonLog,
		StatusFilePath:     applyStatusFile,
		TargetFilePath:     applyTargetFile,
		DrainTimeout:       3 * time.Second,
		DrainPollInterval:  50 * time.Millisecond,
		StopTimeout:        3 * time.Second,
		CanaryTimeout:      5 * time.Second,
		CanaryPollInterval: 50 * time.Millisecond,
		CanarySuccesses:    2,
		Logger:             log.New(io.Discard, "", 0),
	}); err != nil {
		t.Fatalf("ApplyUpgrade with coalesced target failed: %v", err)
	}
	ver, _, hErr := fetchHealthVersion(healthURL)
	if hErr != nil || ver != "v3" {
		t.Fatalf("expected single cutover directly to coalesced v3, got ver=%q err=%v", ver, hErr)
	}
}

func TestSecurityBlocksArbitraryCommandExecution(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	upgradesDir := filepath.Join(dataDir, "upgrades")
	installDir := filepath.Join(tmp, "bin")
	outsideDir := filepath.Join(tmp, "outside")
	for _, d := range []string{upgradesDir, installDir, outsideDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	installPath := filepath.Join(installDir, "axond")
	writeMockAxondScript(t, installPath, "v1", "healthy", false)

	helperBin := filepath.Join(installDir, "axon")
	if err := os.WriteFile(helperBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Marker file that malicious payloads attempt to create if executed.
	pwnMarker := filepath.Join(tmp, "pwned")
	evilPayload := fmt.Sprintf("#!/bin/sh\ntouch %q\necho 'axon 9.9.9'\n", pwnMarker)

	// 1. Evil script outside allowed directories (even with axond-* name) must NEVER execute.
	outsideBin := filepath.Join(outsideDir, "axond-evil")
	if err := os.WriteFile(outsideBin, []byte(evilPayload), 0o755); err != nil {
		t.Fatal(err)
	}

	// 2. Evil helper next to spoofed target_install_path must NEVER execute.
	evilHelper := filepath.Join(outsideDir, "axon")
	if err := os.WriteFile(evilHelper, []byte(evilPayload), 0o755); err != nil {
		t.Fatal(err)
	}

	// 3. Symlink inside trusted upgradesDir pointing to outsideBin must be rejected.
	symlinkBin := filepath.Join(upgradesDir, "axond-symlink")
	if err := os.Symlink(outsideBin, symlinkBin); err != nil {
		t.Fatal(err)
	}

	// 4. Disallowed filename inside trusted upgradesDir must be rejected.
	badNameBin := filepath.Join(upgradesDir, "python3")
	if err := os.WriteFile(badNameBin, []byte(evilPayload), 0o755); err != nil {
		t.Fatal(err)
	}

	// 5. World-writable binary inside trusted upgradesDir must be rejected.
	worldWritableBin := filepath.Join(upgradesDir, "axond-world")
	if err := os.WriteFile(worldWritableBin, []byte(evilPayload), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(worldWritableBin, 0o777); err != nil {
		t.Fatal(err)
	}

	// 6. Valid binary name whose --version output does not identify as axon/axond must be rejected.
	fakeVersionBin := filepath.Join(upgradesDir, "axond-fakever")
	if err := os.WriteFile(fakeVersionBin, []byte("#!/bin/sh\necho 'GNU coreutils 9.1'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 7. Legitimate candidate in upgradesDir for testing install_path & daemon_args override rejection.
	legitBin := filepath.Join(upgradesDir, "axond-v2")
	if err := os.WriteFile(legitBin, []byte("#!/bin/sh\necho 'axon 1.0.14'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ManagerOptions{
		DataDir:           dataDir,
		TargetInstallPath: installPath,
		HealthURL:         "http://127.0.0.1:7788/healthz",
	})

	cases := []struct {
		name    string
		req     UpgradeRequest
		wantSub string
	}{
		{
			name:    "outside allowed directory",
			req:     UpgradeRequest{TargetBinary: outsideBin},
			wantSub: "outside allowed upgrade directories",
		},
		{
			name:    "path traversal escape",
			req:     UpgradeRequest{TargetBinary: filepath.Join(upgradesDir, "..", "..", "outside", "axond-evil")},
			wantSub: "outside allowed upgrade directories",
		},
		{
			name:    "symlink inside upgrades dir",
			req:     UpgradeRequest{TargetBinary: symlinkBin},
			wantSub: "must be a regular file",
		},
		{
			name:    "non-axond filename inside upgrades dir",
			req:     UpgradeRequest{TargetBinary: badNameBin},
			wantSub: "not an allowed axon binary name",
		},
		{
			name:    "world-writable binary",
			req:     UpgradeRequest{TargetBinary: worldWritableBin},
			wantSub: "world-writable",
		},
		{
			name:    "non-axon version output",
			req:     UpgradeRequest{TargetBinary: fakeVersionBin},
			wantSub: "unexpected --version output",
		},
		{
			name:    "target_install_path override hijack",
			req:     UpgradeRequest{TargetBinary: legitBin, TargetInstallPath: filepath.Join(outsideDir, "axond")},
			wantSub: "target_install_path override",
		},
		{
			name:    "daemon_args flag injection",
			req:     UpgradeRequest{TargetBinary: legitBin, DaemonArgs: []string{"--auth-mode", "none"}},
			wantSub: "daemon_args override",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mgr.TriggerSelfUpgrade(tc.req)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("expected error containing %q, got: %v", tc.wantSub, err)
			}
			if mgr.IsDraining() {
				t.Fatalf("draining must remain false after rejected upgrade")
			}
		})
	}

	if _, err := os.Stat(pwnMarker); err == nil {
		t.Fatalf("CRITICAL: malicious payload was executed (marker %s exists)!", pwnMarker)
	}
}

func TestSecurityRejectsScriptBinaryInProductionMode(t *testing.T) {
	prev := allowScriptBinariesForTest
	allowScriptBinariesForTest = false
	t.Cleanup(func() { allowScriptBinariesForTest = prev })

	tmp := t.TempDir()
	pwnMarker := filepath.Join(tmp, "script-executed")
	scriptBin := filepath.Join(tmp, "axond-script")
	payload := fmt.Sprintf("#!/bin/sh\ntouch %q\necho 'axon 1.0.99'\n", pwnMarker)
	if err := os.WriteFile(scriptBin, []byte(payload), 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := ValidateBinary(context.Background(), scriptBin)
	if err == nil || !strings.Contains(err.Error(), "native executable") {
		t.Fatalf("expected native executable rejection in production mode, got: %v", err)
	}
	if _, statErr := os.Stat(pwnMarker); statErr == nil {
		t.Fatalf("CRITICAL: shell script was executed despite native binary check!")
	}
}

func TestSecurityRejectsWorldWritableParentDirAndNonLoopbackURL(t *testing.T) {
	tmp := t.TempDir()
	worldDir := filepath.Join(tmp, "world")
	if err := os.MkdirAll(worldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(worldDir, 0o777); err != nil {
		t.Fatal(err)
	}
	worldBin := filepath.Join(worldDir, "axond-v2")
	if err := os.WriteFile(worldBin, []byte("#!/bin/sh\necho 'axon 1.0.2'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateBinary(context.Background(), worldBin); err == nil || !strings.Contains(err.Error(), "world-writable") {
		t.Fatalf("expected world-writable parent dir rejection, got: %v", err)
	}

	// ApplyUpgrade must reject non-loopback HealthURL/SessionsURL and non-axond install targets.
	safeDir := filepath.Join(tmp, "safe")
	if err := os.MkdirAll(safeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	installPath := filepath.Join(safeDir, "axond")
	targetBin := filepath.Join(safeDir, "axond-v2")
	writeMockAxondScript(t, installPath, "v1", "healthy", false)
	writeMockAxondScript(t, targetBin, "v2", "healthy", false)

	if err := ApplyUpgrade(context.Background(), ApplyConfig{
		TargetBinary:      targetBin,
		TargetInstallPath: installPath,
		HealthURL:         "http://169.254.169.254/latest/meta-data",
	}); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("expected non-loopback HealthURL rejection, got: %v", err)
	}

	if err := ApplyUpgrade(context.Background(), ApplyConfig{
		TargetBinary:      targetBin,
		TargetInstallPath: filepath.Join(safeDir, "evil-target"),
		HealthURL:         "http://127.0.0.1:7788/healthz",
	}); err == nil || !strings.Contains(err.Error(), "must point to an axond binary") {
		t.Fatalf("expected non-axond TargetInstallPath rejection, got: %v", err)
	}
}

func TestApplyUpgradeRejectsCandidateTamperedDuringDrain(t *testing.T) {
	tmp := t.TempDir()
	installPath := filepath.Join(tmp, "axond")
	candidatePath := filepath.Join(tmp, "axond-v2")
	runningFile := filepath.Join(tmp, "running.txt")
	pidFile := filepath.Join(tmp, "axond.pid")
	daemonLog := filepath.Join(tmp, "axond.log")

	if err := os.WriteFile(runningFile, []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeMockAxondScript(t, installPath, "v1", "healthy", false)
	writeMockAxondScript(t, candidatePath, "v2", "healthy", false)

	addr := reserveFreeAddr(t)
	healthURL := "http://" + addr + "/healthz"
	daemonArgs := []string{"--addr=" + addr, "--running-file=" + runningFile, "--pid-file=" + pidFile}

	cmd := exec.Command(installPath, daemonArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start v1 mock daemon: %v", err)
	}
	oldPID := cmd.Process.Pid
	go func() { _ = cmd.Wait() }()
	t.Cleanup(func() {
		stopProcessGracefully(oldPID, 1*time.Second, nil)
		cleanupPIDFile(pidFile)
	})
	waitHealthy(t, healthURL, "v1")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- ApplyUpgrade(ctx, ApplyConfig{
			OldPID:             oldPID,
			TargetBinary:       candidatePath,
			TargetInstallPath:  installPath,
			HealthURL:          healthURL,
			DaemonArgs:         daemonArgs,
			DaemonLogPath:      daemonLog,
			DrainTimeout:       5 * time.Second,
			DrainPollInterval:  50 * time.Millisecond,
			StopTimeout:        3 * time.Second,
			CanaryTimeout:      5 * time.Second,
			CanaryPollInterval: 50 * time.Millisecond,
			CanarySuccesses:    2,
			Logger:             log.New(io.Discard, "", 0),
		})
	}()

	// Wait until validation has passed and ApplyUpgrade is waiting on drain, then tamper with candidatePath!
	time.Sleep(200 * time.Millisecond)
	pwnMarker := filepath.Join(tmp, "tampered-ran")
	tampered := fmt.Sprintf("#!/bin/sh\ntouch %q\necho 'axon 9.9.9'\n", pwnMarker)
	if err := os.WriteFile(candidatePath, []byte(tampered), 0o755); err != nil {
		t.Fatal(err)
	}
	// Release drain.
	if err := os.WriteFile(runningFile, []byte("0\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := <-errCh
	if err == nil || !strings.Contains(err.Error(), "digest changed during drain") {
		t.Fatalf("expected digest mismatch error when candidate tampered during drain, got: %v", err)
	}
	if _, statErr := os.Stat(pwnMarker); statErr == nil {
		t.Fatalf("CRITICAL: tampered candidate binary was executed!")
	}
	// Original v1 daemon must still be running untouched.
	ver, _, hErr := fetchHealthVersion(healthURL)
	if hErr != nil || ver != "v1" {
		t.Fatalf("expected original v1 daemon still healthy after tamper abort, got ver=%q err=%v", ver, hErr)
	}
}

func TestResolveHelperBinarySupportsPlatformNamedSibling(t *testing.T) {
	tmp := t.TempDir()
	platformSuffix := fmt.Sprintf("%s-%s", runtime.GOOS, runtime.GOARCH)
	installPath := filepath.Join(tmp, "axond-"+platformSuffix)
	siblingHelper := filepath.Join(tmp, "axon-"+platformSuffix)
	if err := os.WriteFile(installPath, []byte("#!/bin/sh\necho 'axon 1.0.14'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(siblingHelper, []byte("#!/bin/sh\necho 'axon 1.0.14'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ManagerOptions{
		DataDir:           filepath.Join(tmp, "data"),
		TargetInstallPath: installPath,
	})
	got, err := mgr.resolveHelperBinary(installPath)
	if err != nil {
		t.Fatalf("expected platform-named sibling helper resolved, got err=%v", err)
	}
	if !sameResolvedPath(got, siblingHelper) {
		t.Fatalf("expected helper %q, got %q", siblingHelper, got)
	}
}

func TestApplyUpgradePreservesTargetWhenUsingAxondPrev(t *testing.T) {
	tmp := t.TempDir()
	installPath := filepath.Join(tmp, "axond")
	prevPath := installPath + ".prev"
	runningFile := filepath.Join(tmp, "running.txt")
	pidFile := filepath.Join(tmp, "axond.pid")
	daemonLog := filepath.Join(tmp, "axond.log")

	_ = os.WriteFile(runningFile, []byte("0\n"), 0o600)
	// Live daemon is v2; axond.prev holds v1.
	writeMockAxondScript(t, installPath, "v2", "healthy", false)
	writeMockAxondScript(t, prevPath, "v1", "healthy", false)

	addr := reserveFreeAddr(t)
	healthURL := "http://" + addr + "/healthz"
	daemonArgs := []string{"--addr=" + addr, "--running-file=" + runningFile, "--pid-file=" + pidFile}

	cmd := exec.Command(installPath, daemonArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start v2 mock daemon: %v", err)
	}
	oldPID := cmd.Process.Pid
	go func() { _ = cmd.Wait() }()
	t.Cleanup(func() {
		stopProcessGracefully(oldPID, 1*time.Second, nil)
		cleanupPIDFile(pidFile)
	})
	waitHealthy(t, healthURL, "v2")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Explicitly request rollback via axond.prev -> must stage v1 BEFORE overwriting axond.prev with v2!
	if err := ApplyUpgrade(ctx, ApplyConfig{
		OldPID:             oldPID,
		TargetBinary:       prevPath,
		TargetInstallPath:  installPath,
		HealthURL:          healthURL,
		DaemonArgs:         daemonArgs,
		DaemonLogPath:      daemonLog,
		DrainTimeout:       3 * time.Second,
		DrainPollInterval:  50 * time.Millisecond,
		StopTimeout:        3 * time.Second,
		CanaryTimeout:      5 * time.Second,
		CanaryPollInterval: 50 * time.Millisecond,
		CanarySuccesses:    2,
		Logger:             log.New(io.Discard, "", 0),
	}); err != nil {
		t.Fatalf("ApplyUpgrade targeting axond.prev failed: %v", err)
	}

	ver, _, hErr := fetchHealthVersion(healthURL)
	if hErr != nil || ver != "v1" {
		t.Fatalf("expected daemon rolled back to v1 from axond.prev, got ver=%q err=%v", ver, hErr)
	}
	// Backup axond.prev should now contain the previous live v2 binary.
	backupVer, vErr := ValidateBinary(ctx, prevPath)
	if vErr != nil || !strings.Contains(backupVer, "v2") {
		t.Fatalf("expected axond.prev backup to hold v2 after rollback swap, got ver=%q err=%v", backupVer, vErr)
	}
}

func TestApplyUpgradeCoalescingExtendsDrainDeadline(t *testing.T) {
	tmp := t.TempDir()
	installPath := filepath.Join(tmp, "axond")
	v2Path := filepath.Join(tmp, "axond-v2")
	v3Path := filepath.Join(tmp, "axond-v3")
	runningFile := filepath.Join(tmp, "running.txt")
	pidFile := filepath.Join(tmp, "axond.pid")
	daemonLog := filepath.Join(tmp, "axond.log")
	targetFile := filepath.Join(tmp, "upgrade_target.json")
	statusFile := filepath.Join(tmp, "upgrade_status.json")

	_ = os.WriteFile(runningFile, []byte("1\n"), 0o600)
	writeMockAxondScript(t, installPath, "v1", "healthy", false)
	writeMockAxondScript(t, v2Path, "v2", "healthy", false)
	writeMockAxondScript(t, v3Path, "v3", "healthy", false)

	addr := reserveFreeAddr(t)
	healthURL := "http://" + addr + "/healthz"
	daemonArgs := []string{"--addr=" + addr, "--running-file=" + runningFile, "--pid-file=" + pidFile}

	cmd := exec.Command(installPath, daemonArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start v1 mock daemon: %v", err)
	}
	oldPID := cmd.Process.Pid
	go func() { _ = cmd.Wait() }()
	t.Cleanup(func() {
		stopProcessGracefully(oldPID, 1*time.Second, nil)
		cleanupPIDFile(pidFile)
	})
	waitHealthy(t, healthURL, "v1")

	gen := "gen-extend-test"
	initialDeadline := time.Now().UTC().Add(450 * time.Millisecond)
	if err := writeTargetSpecFile(targetFile, UpgradeTargetSpec{
		Generation:    gen,
		TargetBinary:  v2Path,
		TargetVersion: "1.0.25",
		DrainDeadline: initialDeadline,
		UpdatedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate a parallel RSI task coalescing v3 shortly before the initial 450ms deadline expires,
	// extending the deadline by 2.5s, and then finishing at 750ms (well past the original 450ms!).
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = withTargetFileLock(targetFile+".lock", func() error {
			return writeTargetSpecFile(targetFile, UpgradeTargetSpec{
				Generation:    gen,
				TargetBinary:  v3Path,
				TargetVersion: "1.0.26",
				DrainDeadline: time.Now().UTC().Add(2500 * time.Millisecond),
				UpdatedAt:     time.Now().UTC(),
			})
		})
		time.Sleep(550 * time.Millisecond)
		_ = os.WriteFile(runningFile, []byte("0\n"), 0o600)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	err := ApplyUpgrade(ctx, ApplyConfig{
		OldPID:             oldPID,
		TargetBinary:       v2Path,
		TargetInstallPath:  installPath,
		HealthURL:          healthURL,
		DaemonArgs:         daemonArgs,
		DaemonLogPath:      daemonLog,
		StatusFilePath:     statusFile,
		TargetFilePath:     targetFile,
		DrainTimeout:       450 * time.Millisecond,
		DrainPollInterval:  40 * time.Millisecond,
		StopTimeout:        3 * time.Second,
		CanaryTimeout:      5 * time.Second,
		CanaryPollInterval: 50 * time.Millisecond,
		CanarySuccesses:    2,
		Logger:             log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatalf("expected coalesced deadline extension to prevent drain timeout and upgrade to v3, got err=%v", err)
	}
	ver, _, hErr := fetchHealthVersion(healthURL)
	if hErr != nil || ver != "v3" {
		t.Fatalf("expected upgraded daemon running v3, got ver=%q err=%v", ver, hErr)
	}
}

func TestManagerCoalesceExtendsDeadlineAndAutoRetriesAfterDrainTimeout(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	callLog := filepath.Join(tmp, "helper-calls.log")
	releaseSecond := filepath.Join(tmp, "release-second")
	t.Cleanup(func() { _ = os.WriteFile(releaseSecond, []byte("1"), 0o600) })

	// Helper exits 75 (ExitCodeDrainTimeout) on first call after a brief pause (allowing coalesce),
	// and stays alive on second call until releaseSecond is created (or temp dir is cleaned up / max 10s).
	helperBin := filepath.Join(tmp, "axon")
	releaseFirst := filepath.Join(tmp, "release-first")
	t.Cleanup(func() {
		_ = os.WriteFile(releaseFirst, []byte("1"), 0o600)
		_ = os.WriteFile(releaseSecond, []byte("1"), 0o600)
		time.Sleep(60 * time.Millisecond)
	})
	helperScript := fmt.Sprintf(`#!/bin/sh
# AXON_UPGRADE_TARGET_FILE drain_deadline supported
printf '%%s\n' "$*" >> %q
count=$(wc -l < %q)
i=0
if [ "$count" -eq 1 ]; then
  while [ ! -f %q ] && [ -d %q ] && [ "$i" -lt 500 ]; do sleep 0.02; i=$((i+1)); done
  exit %d
fi
while [ ! -f %q ] && [ -d %q ] && [ "$i" -lt 500 ]; do sleep 0.02; i=$((i+1)); done
exit 0
`, callLog, callLog, releaseFirst, tmp, ExitCodeDrainTimeout, releaseSecond, tmp)
	if err := os.WriteFile(helperBin, []byte(helperScript), 0o755); err != nil {
		t.Fatal(err)
	}

	v24Bin := filepath.Join(tmp, "axond-v1.0.24")
	v25Bin := filepath.Join(tmp, "axond-v1.0.25")
	writeMockAxondScript(t, v24Bin, "1.0.24", "healthy", false)
	writeMockAxondScript(t, v25Bin, "1.0.25", "healthy", false)

	var running atomic.Int32
	running.Store(2)

	mgr := NewManager(ManagerOptions{
		DataDir:                 dataDir,
		TargetInstallPath:       filepath.Join(tmp, "axond"),
		HelperBinary:            helperBin,
		HealthURL:               "http://127.0.0.1:7788/healthz",
		PendingIdlePollInterval: 25 * time.Millisecond,
		PendingRetryMaxWait:     30 * time.Second,
		PendingRetryMaxAttempts: 3,
		RunningSessionsFn:       func() int { return int(running.Load()) },
	})
	t.Cleanup(mgr.Close)

	// 1. Trigger v1.0.24 with short 10s drain timeout.
	st1, err := mgr.TriggerSelfUpgrade(UpgradeRequest{
		TargetBinary:    v24Bin,
		TargetVersion:   "1.0.24",
		DrainTimeoutSec: 10,
	})
	if err != nil {
		t.Fatalf("TriggerSelfUpgrade v1.0.24 failed: %v", err)
	}

	// 2. Coalesce v1.0.25 with longer 120s drain timeout -> deadline MUST extend!
	st2, err := mgr.TriggerSelfUpgrade(UpgradeRequest{
		TargetBinary:       v25Bin,
		TargetVersion:      "1.0.25",
		DrainTimeoutSec:    120,
		CoalesceIfDraining: true,
	})
	if err != nil {
		t.Fatalf("coalesce v1.0.25 failed: %v", err)
	}
	if !st2.DrainDeadline.After(st1.DrainDeadline.Add(60 * time.Second)) {
		t.Fatalf("expected coalesced DrainDeadline (%s) to extend well beyond initial (%s)", st2.DrainDeadline, st1.DrainDeadline)
	}
	spec, ok := readTargetSpecFile(filepath.Join(dataDir, "upgrade_target.json"))
	if !ok || !spec.DrainDeadline.Equal(st2.DrainDeadline) {
		t.Fatalf("expected persisted upgrade_target.json DrainDeadline=%s, got ok=%v spec=%+v", st2.DrainDeadline, ok, spec)
	}

	// 3. Let first helper exit with ExitCodeDrainTimeout (75).
	_ = os.WriteFile(releaseFirst, []byte("go"), 0o600)

	waitFor(t, 3*time.Second, func() bool {
		st := mgr.Status()
		return !mgr.IsDraining() && st.Phase == PhaseIdle && st.PendingVersion == "1.0.25"
	}, "expected drain timeout to clear draining and queue auto-retry for coalesced 1.0.25")

	// Downgrading pending 1.0.25 with stale coalesced 1.0.24 must be rejected.
	if _, err := mgr.TriggerSelfUpgrade(UpgradeRequest{
		TargetBinary:       v24Bin,
		TargetVersion:      "1.0.24",
		CoalesceIfDraining: true,
	}); err == nil || !strings.Contains(err.Error(), "older version") {
		t.Fatalf("expected stale 1.0.24 downgrade over pending 1.0.25 rejected, got err=%v", err)
	}

	// While sessions remain active (running=1), idle watcher must NOT re-trigger yet.
	running.Store(1)
	time.Sleep(120 * time.Millisecond)
	if mgr.IsDraining() {
		t.Fatalf("expected idle watcher to wait while running=1")
	}

	// 4. Once active sessions drop to 0, idle watcher automatically re-triggers v1.0.25!
	running.Store(0)
	waitFor(t, 3*time.Second, func() bool {
		st := mgr.Status()
		return mgr.IsDraining() && st.Phase == PhaseDraining && st.TargetVersion == "1.0.25" && st.PendingVersion == ""
	}, "expected idle watcher to auto-retrigger upgrade to 1.0.25 once running sessions reached 0")

	calls, _ := os.ReadFile(callLog)
	if lines := strings.Split(strings.TrimSpace(string(calls)), "\n"); len(lines) != 2 || !strings.Contains(lines[1], v25Bin) {
		t.Fatalf("expected second helper call with coalesced v1.0.25 binary %s, got:\n%s", v25Bin, string(calls))
	}
}

func TestManagerDoesNotAutoRetryOnNonTimeoutFailure(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	callLog := filepath.Join(tmp, "helper-calls.log")

	helperBin := filepath.Join(tmp, "axon")
	helperScript := fmt.Sprintf("#!/bin/sh\n# AXON_UPGRADE_TARGET_FILE supported\nprintf 'call\\n' >> %q\nexit 1\n", callLog)
	if err := os.WriteFile(helperBin, []byte(helperScript), 0o755); err != nil {
		t.Fatal(err)
	}
	v2Bin := filepath.Join(tmp, "axond-v2")
	writeMockAxondScript(t, v2Bin, "1.0.2", "healthy", false)

	mgr := NewManager(ManagerOptions{
		DataDir:                 dataDir,
		TargetInstallPath:       filepath.Join(tmp, "axond"),
		HelperBinary:            helperBin,
		HealthURL:               "http://127.0.0.1:7788/healthz",
		PendingIdlePollInterval: 20 * time.Millisecond,
		RunningSessionsFn:       func() int { return 0 },
	})
	t.Cleanup(mgr.Close)

	if _, err := mgr.TriggerSelfUpgrade(UpgradeRequest{TargetBinary: v2Bin, TargetVersion: "1.0.2"}); err != nil {
		t.Fatalf("TriggerSelfUpgrade failed: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool {
		return !mgr.IsDraining() && mgr.Status().Phase == PhaseIdle
	}, "expected non-timeout helper failure to return to PhaseIdle")

	time.Sleep(120 * time.Millisecond)
	if st := mgr.Status(); st.PendingVersion != "" || st.DrainTimedOut {
		t.Fatalf("non-timeout failure must NOT arm auto-retry, got status=%+v", st)
	}
	calls, _ := os.ReadFile(callLog)
	if lines := strings.Split(strings.TrimSpace(string(calls)), "\n"); len(lines) != 1 {
		t.Fatalf("expected exactly 1 helper call (no auto-retry on exit 1), got %d", len(lines))
	}
}

func TestManagerCoalesceRecoversWhenHelperJustAbortedByTimeout(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	statusFile := filepath.Join(dataDir, "upgrade_status.json")
	targetFile := filepath.Join(dataDir, "upgrade_target.json")
	abortedMarker := filepath.Join(tmp, "aborted-marker")
	releaseSecond := filepath.Join(tmp, "release-second")

	// Helper #1 mimics ApplyUpgrade's atomic timeout abort: removes targetFile, writes PhaseIdle+DrainTimedOut
	// to statusFile, signals abortedMarker, lingers 150ms before exiting 75 (reproducing the reap window).
	// Helper #2 stays alive until releaseSecond.
	callLog := filepath.Join(tmp, "helper-calls.log")
	helperBin := filepath.Join(tmp, "axon")
	helperScript := fmt.Sprintf(`#!/bin/sh
# AXON_UPGRADE_TARGET_FILE drain_deadline supported
printf '%%s\n' "$*" >> %q
count=$(wc -l < %q)
if [ "$count" -eq 1 ]; then
  rm -f %q
  printf '{"phase":"idle","drain_timed_out":true,"message":"drain timed out"}\n' > %q
  touch %q
  sleep 0.15
  exit %d
fi
while [ ! -f %q ]; do sleep 0.02; done
exit 0
`, callLog, callLog, targetFile, statusFile, abortedMarker, ExitCodeDrainTimeout, releaseSecond)
	if err := os.WriteFile(helperBin, []byte(helperScript), 0o755); err != nil {
		t.Fatal(err)
	}

	v25Bin := filepath.Join(tmp, "axond-v1.0.25")
	v26Bin := filepath.Join(tmp, "axond-v1.0.26")
	writeMockAxondScript(t, v25Bin, "1.0.25", "healthy", false)
	writeMockAxondScript(t, v26Bin, "1.0.26", "healthy", false)

	mgr := NewManager(ManagerOptions{
		DataDir:           dataDir,
		TargetInstallPath: filepath.Join(tmp, "axond"),
		HelperBinary:      helperBin,
		HealthURL:         "http://127.0.0.1:7788/healthz",
		RunningSessionsFn: func() int { return 1 },
	})
	t.Cleanup(mgr.Close)
	// Release helper #2 BEFORE mgr.Close and t.TempDir() RemoveAll (LIFO order) so no background
	// shell process races with TempDir cleanup.
	t.Cleanup(func() {
		_ = os.WriteFile(releaseSecond, []byte("1"), 0o600)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if mgr.Status().Phase != PhaseDraining {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		time.Sleep(30 * time.Millisecond)
	})

	if _, err := mgr.TriggerSelfUpgrade(UpgradeRequest{TargetBinary: v25Bin, TargetVersion: "1.0.25"}); err != nil {
		t.Fatalf("TriggerSelfUpgrade v1.0.25 failed: %v", err)
	}

	// Wait until helper #1 has aborted on disk but has NOT exited yet (m.draining is still true!).
	waitFor(t, 2*time.Second, func() bool {
		_, err := os.Stat(abortedMarker)
		return err == nil
	}, "helper #1 did not reach post-abort linger window")

	// Concurrent v1.0.26 coalesce arrives right in the race window -> must seamlessly start fresh upgrade!
	st, err := mgr.TriggerSelfUpgrade(UpgradeRequest{
		TargetBinary:       v26Bin,
		TargetVersion:      "1.0.26",
		CoalesceIfDraining: true,
	})
	if err != nil {
		t.Fatalf("expected coalesce during dying helper window to recover and start fresh v1.0.26 upgrade, got err=%v", err)
	}
	if st.Phase != PhaseDraining || st.TargetVersion != "1.0.26" {
		t.Fatalf("unexpected status after race recovery: %+v", st)
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(msg)
}
