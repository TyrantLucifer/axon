package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUploadAndPreviewImportFlow(t *testing.T) {
	ctx := context.Background()
	srcDir := filepath.Join(t.TempDir(), "src-axon")
	liveDB := createSampleAxonDataDir(t, srcDir)
	defer liveDB.Close()

	archivePath := filepath.Join(t.TempDir(), "export.tar.zst.enc")
	_, err := ExportArchive(ctx, ExportOptions{
		DataDir:    srcDir,
		OutputPath: archivePath,
		Encrypt:    true,
		Passphrase: "导入主密码🔐",
	})
	if err != nil {
		t.Fatalf("ExportArchive: %v", err)
	}
	raw, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}

	targetDir := filepath.Join(t.TempDir(), "target-axon")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	svc := NewService(targetDir)

	up, err := svc.SaveUploadedImport("../../evil/export.tar.zst.enc", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("SaveUploadedImport: %v", err)
	}
	if up.Filename != "export.tar.zst.enc" || up.Size != int64(len(raw)) {
		t.Fatalf("unexpected upload info: %+v", up)
	}

	// Wrong passphrase fails cleanly without modifying targetDir.
	if _, err := svc.PreviewImport(ctx, WebImportRequest{
		UploadID:   up.ID,
		Passphrase: "wrong",
	}); !errors.Is(err, ErrInvalidPassphrase) {
		t.Fatalf("expected ErrInvalidPassphrase, got %v", err)
	}

	// Correct Unicode passphrase previews cleanly and leaves targetDir untouched.
	rep, err := svc.PreviewImport(ctx, WebImportRequest{
		UploadID:   up.ID,
		Passphrase: "导入主密码🔐",
		PathRemaps: []PathRemap{{OldPrefix: "/home/olduser", NewPrefix: "/home/newuser"}},
	})
	if err != nil {
		t.Fatalf("PreviewImport: %v", err)
	}
	if !rep.DryRun || rep.FilesRestored < 8 {
		t.Fatalf("unexpected preview report: %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(targetDir, "axon.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("PreviewImport must not modify targetDir")
	}
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

// writeMockDaemonScript writes a tiny Python HTTP /healthz server script that acts like axond:
// reads <dataDir>/marker.txt, fails to boot if <dataDir>/fail_canary exists, and exits cleanly on SIGTERM.
func writeMockDaemonScript(t *testing.T, scriptPath string) {
	t.Helper()
	script := `#!/usr/bin/env python3
import http.server, json, os, signal, sys

data_dir = sys.argv[1]
port = int(sys.argv[2])

if os.path.exists(os.path.join(data_dir, "fail_canary")):
    sys.exit(1)

marker_path = os.path.join(data_dir, "marker.txt")
marker = open(marker_path).read().strip() if os.path.exists(marker_path) else "unknown"

class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps({"status": "ok", "marker": marker, "data_dir": data_dir}).encode())
    def log_message(self, *args):
        pass

srv = http.server.HTTPServer(("127.0.0.1", port), H)
def on_term(*_):
    raise SystemExit(0)
signal.signal(signal.SIGTERM, on_term)
try:
    srv.serve_forever()
except SystemExit:
    srv.server_close()
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock daemon: %v", err)
	}
}

func TestApplyStagedRestoreCutoverSuccessAndCanaryRollback(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	mockBin := filepath.Join(tmp, "mock-axond")
	writeMockDaemonScript(t, mockBin)

	// --- Case 1: Successful stop -> swap -> restart -> canary healthy ---
	port1 := freeLocalPort(t)
	target1 := filepath.Join(tmp, "data1")
	_ = os.MkdirAll(target1, 0o755)
	_ = os.WriteFile(filepath.Join(target1, "marker.txt"), []byte("old-state"), 0o600)

	staging1, err := os.MkdirTemp(tmp, ".axon-restore-staging-")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(staging1, "marker.txt"), []byte("restored-state"), 0o600)

	oldCmd := exec.Command(mockBin, target1, fmt.Sprintf("%d", port1))
	if err := oldCmd.Start(); err != nil {
		t.Fatalf("start old mock daemon: %v", err)
	}
	healthURL1 := fmt.Sprintf("http://127.0.0.1:%d/healthz", port1)
	if err := waitCanaryHealthy(ctx, healthURL1, target1, 5*time.Second, 1, nil); err != nil {
		_ = oldCmd.Process.Kill()
		t.Fatalf("old mock daemon did not become healthy: %v", err)
	}
	go func() { _ = oldCmd.Wait() }()

	var logBuf bytes.Buffer
	err = ApplyStagedRestoreCutover(ctx, RestoreCutoverSpec{
		RestoreID:     "rst_success_1",
		OldPID:        oldCmd.Process.Pid,
		DaemonBin:     mockBin,
		DaemonArgs:    []string{target1, fmt.Sprintf("%d", port1)},
		TargetDataDir: target1,
		StagingDir:    staging1,
		HealthURL:     healthURL1,
		StatusFile:    RestoreStatusFilePath(target1),
		LockFile:      RestoreCutoverLockPath(target1),
		StopTimeout:   5,
		CanaryTimeout: 8,
	}, log.New(&logBuf, "", 0))
	if err != nil {
		t.Fatalf("ApplyStagedRestoreCutover failed: %v\nlog:\n%s", err, logBuf.String())
	}

	gotMarker, _ := os.ReadFile(filepath.Join(target1, "marker.txt"))
	if strings.TrimSpace(string(gotMarker)) != "restored-state" {
		t.Fatalf("expected restored-state, got %q", string(gotMarker))
	}
	st1, err := ReadRestoreCutoverStatus(target1)
	if err != nil || st1 == nil || st1.RestoreID != "rst_success_1" || st1.Phase != "succeeded" {
		t.Fatalf("expected persisted succeeded status, got %+v (err=%v)", st1, err)
	}

	// --- Case 2: Canary failure automatically rolls back .pre-restore-* and restarts healthy original daemon ---
	port2 := freeLocalPort(t)
	target2 := filepath.Join(tmp, "data2")
	_ = os.MkdirAll(target2, 0o755)
	_ = os.WriteFile(filepath.Join(target2, "marker.txt"), []byte("healthy-original"), 0o600)

	staging2, err := os.MkdirTemp(tmp, ".axon-restore-staging-")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(staging2, "marker.txt"), []byte("broken-restore"), 0o600)
	_ = os.WriteFile(filepath.Join(staging2, "fail_canary"), []byte("1"), 0o600)

	oldCmd2 := exec.Command(mockBin, target2, fmt.Sprintf("%d", port2))
	if err := oldCmd2.Start(); err != nil {
		t.Fatalf("start old mock daemon 2: %v", err)
	}
	healthURL2 := fmt.Sprintf("http://127.0.0.1:%d/healthz", port2)
	if err := waitCanaryHealthy(ctx, healthURL2, target2, 5*time.Second, 1, nil); err != nil {
		_ = oldCmd2.Process.Kill()
		t.Fatalf("old mock daemon 2 did not become healthy: %v", err)
	}
	go func() { _ = oldCmd2.Wait() }()

	err = ApplyStagedRestoreCutover(ctx, RestoreCutoverSpec{
		RestoreID:     "rst_rollback_2",
		OldPID:        oldCmd2.Process.Pid,
		DaemonBin:     mockBin,
		DaemonArgs:    []string{target2, fmt.Sprintf("%d", port2)},
		TargetDataDir: target2,
		StagingDir:    staging2,
		HealthURL:     healthURL2,
		StatusFile:    RestoreStatusFilePath(target2),
		LockFile:      RestoreCutoverLockPath(target2),
		StopTimeout:   5,
		CanaryTimeout: 3,
	}, log.New(io.Discard, "", 0))
	if err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("expected rollback error on canary failure, got %v", err)
	}
	// Original healthy state must be restored AND healthy again!
	rolledMarker, _ := os.ReadFile(filepath.Join(target2, "marker.txt"))
	if strings.TrimSpace(string(rolledMarker)) != "healthy-original" {
		t.Fatalf("expected rollback to healthy-original, got %q", string(rolledMarker))
	}
	st2, err := ReadRestoreCutoverStatus(target2)
	if err != nil || st2 == nil || st2.RestoreID != "rst_rollback_2" || st2.Phase != "rolled_back" {
		t.Fatalf("expected persisted rolled_back status, got %+v (err=%v)", st2, err)
	}
	if err := waitCanaryHealthy(ctx, healthURL2, target2, 5*time.Second, 1, nil); err != nil {
		t.Fatalf("expected rolled-back daemon to be healthy again: %v", err)
	}

	// Clean up spawned detached mock daemons after test finishes.
	t.Cleanup(func() {
		_ = exec.Command("pkill", "-f", mockBin).Run()
	})
}

func TestApplyStagedRestoreRejectsActiveUpgradeLock(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	target := filepath.Join(tmp, "data-locked")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(target, "marker.txt"), []byte("untouched"), 0o600)

	staging, err := os.MkdirTemp(tmp, ".axon-restore-staging-")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(staging, "marker.txt"), []byte("should-not-apply"), 0o600)

	// Simulate an active axond self-upgrade holding upgrade_apply.lock.
	upgLock, err := acquireExclusiveFlock(filepath.Join(target, "upgrade_apply.lock"), time.Second)
	if err != nil {
		t.Fatalf("acquire upgrade_apply.lock: %v", err)
	}
	defer upgLock.Close()

	err = ApplyStagedRestoreCutover(ctx, RestoreCutoverSpec{
		RestoreID:     "rst_upgrade_conflict",
		DaemonBin:     "/bin/true",
		TargetDataDir: target,
		StagingDir:    staging,
		HealthURL:     "http://127.0.0.1:17788/healthz",
		StatusFile:    RestoreStatusFilePath(target),
		LockFile:      RestoreCutoverLockPath(target),
	}, log.New(io.Discard, "", 0))
	if err == nil || !strings.Contains(err.Error(), "upgrade_apply.lock") {
		t.Fatalf("expected upgrade_apply.lock conflict error, got %v", err)
	}
	gotMarker, _ := os.ReadFile(filepath.Join(target, "marker.txt"))
	if strings.TrimSpace(string(gotMarker)) != "untouched" {
		t.Fatalf("target dir should remain untouched, got %q", string(gotMarker))
	}
	st, err := ReadRestoreCutoverStatus(target)
	if err != nil || st == nil || st.RestoreID != "rst_upgrade_conflict" || st.Phase != "failed" {
		t.Fatalf("expected failed status recorded, got %+v (err=%v)", st, err)
	}
}
