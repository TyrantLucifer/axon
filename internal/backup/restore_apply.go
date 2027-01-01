package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// RestoreCutoverSpec is written by axond to a 0600 temp file and executed by the detached
// `axon backup _apply-restore --spec <path>` helper so TargetDataDir is swapped ONLY after
// axond exits cleanly, then restarted with automatic canary verification & rollback.
type RestoreCutoverSpec struct {
	RestoreID     string    `json:"restore_id"`
	OldPID        int       `json:"old_pid"`
	DaemonBin     string    `json:"daemon_bin"`
	DaemonArgs    []string  `json:"daemon_args,omitempty"`
	TargetDataDir string    `json:"target_data_dir"`
	StagingDir    string    `json:"staging_dir"`
	HealthURL     string    `json:"health_url"`
	StatusFile    string    `json:"status_file,omitempty"`
	LockFile      string    `json:"lock_file,omitempty"`
	StopTimeout   int       `json:"stop_timeout_sec,omitempty"`
	CanaryTimeout int       `json:"canary_timeout_sec,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

// RestoreCutoverStatus is persisted outside TargetDataDir (so renames never displace it)
// and read by GET /api/v1/backup/restore/status so the Web UI distinguishes success vs rollback.
type RestoreCutoverStatus struct {
	RestoreID         string    `json:"restore_id"`
	Phase             string    `json:"phase"` // "restarting" | "succeeded" | "rolled_back" | "failed"
	Message           string    `json:"message"`
	PreviousBackupDir string    `json:"previous_backup_dir,omitempty"`
	Error             string    `json:"error,omitempty"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// RestoreStatusFilePath returns the sibling status file path outside targetDataDir.
func RestoreStatusFilePath(dataDir string) string {
	absDir, err := filepath.Abs(expandHomePath(dataDir))
	if err != nil {
		absDir = expandHomePath(dataDir)
	}
	return filepath.Join(filepath.Dir(absDir), ".axon-restore-status.json")
}

// RestoreCutoverLockPath returns the sibling cross-process flock path outside targetDataDir.
func RestoreCutoverLockPath(dataDir string) string {
	absDir, err := filepath.Abs(expandHomePath(dataDir))
	if err != nil {
		absDir = expandHomePath(dataDir)
	}
	return filepath.Join(filepath.Dir(absDir), ".axon-restore-cutover.lock")
}

// ReadRestoreCutoverStatus reads the latest persisted cutover status (if any).
func ReadRestoreCutoverStatus(dataDir string) (*RestoreCutoverStatus, error) {
	raw, err := os.ReadFile(RestoreStatusFilePath(dataDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var st RestoreCutoverStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func writeRestoreCutoverStatus(statusPath string, st RestoreCutoverStatus) {
	if strings.TrimSpace(statusPath) == "" {
		return
	}
	st.UpdatedAt = time.Now().UTC()
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_ = writeFileAtomic(statusPath, append(raw, '\n'), 0o600)
}

func isAdvisoryLockHeld(lockPath string) bool {
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

func acquireExclusiveFlock(lockPath string, waitTimeout time.Duration) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(waitTimeout)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			_ = f.Truncate(0)
			_, _ = f.Seek(0, 0)
			_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
			return f, nil
		}
		if waitTimeout <= 0 || time.Now().After(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("lock %q already held by another process", lockPath)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ReadRestoreCutoverSpec reads and validates a cutover spec JSON file.
func ReadRestoreCutoverSpec(specPath string) (RestoreCutoverSpec, error) {
	raw, err := os.ReadFile(specPath)
	if err != nil {
		return RestoreCutoverSpec{}, fmt.Errorf("read restore spec %q: %w", specPath, err)
	}
	var spec RestoreCutoverSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return RestoreCutoverSpec{}, fmt.Errorf("parse restore spec: %w", err)
	}
	return spec, nil
}

// ApplyStagedRestoreCutover runs inside the detached `axon backup _apply-restore` helper:
//  1. Acquire cross-process restore lock (sibling outside TargetDataDir) & verify no active upgrade lock
//  2. Brief grace (350ms) so the HTTP 202 response flushes to the Web UI
//  3. Send SIGTERM to OldPID and wait cleanly for daemon exit & axond.lock release (never kill -9)
//  4. Atomically swap TargetDataDir -> .pre-restore-<ts> and StagingDir -> TargetDataDir
//  5. Start DaemonBin (keeping child handle for deterministic Wait on rollback) and verify HealthURL canary
//  6. On canary failure, confirm child exited & lock released before rolling back .pre-restore-<ts> -> TargetDataDir
func ApplyStagedRestoreCutover(ctx context.Context, spec RestoreCutoverSpec, logger *log.Logger) error {
	if logger == nil {
		logger = log.New(os.Stderr, "[axon-restore] ", log.LstdFlags)
	}
	statusPath := spec.StatusFile
	recordStatus := func(phase, msg, preDir string, err error) {
		st := RestoreCutoverStatus{
			RestoreID:         spec.RestoreID,
			Phase:             phase,
			Message:           msg,
			PreviousBackupDir: preDir,
		}
		if err != nil {
			st.Error = err.Error()
		}
		writeRestoreCutoverStatus(statusPath, st)
	}

	if strings.TrimSpace(spec.TargetDataDir) == "" || strings.TrimSpace(spec.StagingDir) == "" {
		err := errors.New("restore spec missing target_data_dir or staging_dir")
		recordStatus("failed", "恢复参数缺失", "", err)
		return err
	}
	if strings.TrimSpace(spec.DaemonBin) == "" {
		err := errors.New("restore spec missing daemon_bin")
		recordStatus("failed", "恢复参数缺少 daemon_bin", "", err)
		return err
	}
	if err := validateLoopbackHealthURL(spec.HealthURL); err != nil {
		recordStatus("failed", "无效的健康探测地址", "", err)
		return fmt.Errorf("invalid health_url: %w", err)
	}
	targetDir, err := filepath.Abs(expandHomePath(spec.TargetDataDir))
	if err != nil {
		recordStatus("failed", "解析目标目录失败", "", err)
		return err
	}
	stagingDir, err := filepath.Abs(expandHomePath(spec.StagingDir))
	if err != nil {
		recordStatus("failed", "解析暂存目录失败", "", err)
		return err
	}
	if statusPath == "" {
		statusPath = RestoreStatusFilePath(targetDir)
	}
	if !strings.HasPrefix(filepath.Base(stagingDir), ".axon-restore-staging-") || filepath.Dir(stagingDir) != filepath.Dir(targetDir) {
		err := fmt.Errorf("untrusted staging_dir %q for target %q", stagingDir, targetDir)
		recordStatus("failed", "暂存目录路径校验失败", "", err)
		return err
	}
	if _, err := os.Stat(stagingDir); err != nil {
		recordStatus("failed", "暂存目录不存在", "", err)
		return fmt.Errorf("staging_dir missing: %w", err)
	}

	// Acquire cross-process restore mutex outside targetDir so renames never invalidate the lock.
	lockPath := spec.LockFile
	if lockPath == "" {
		lockPath = RestoreCutoverLockPath(targetDir)
	}
	lockFile, err := acquireExclusiveFlock(lockPath, 3*time.Second)
	if err != nil {
		_ = os.RemoveAll(stagingDir)
		recordStatus("failed", "已有另一个恢复任务正在执行", "", err)
		return fmt.Errorf("acquire restore cutover lock: %w", err)
	}
	defer func() {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
	}()

	// Do not interfere if an axond self-upgrade helper holds upgrade_apply.lock.
	if isAdvisoryLockHeld(filepath.Join(targetDir, "upgrade_apply.lock")) {
		err := errors.New("daemon self-upgrade is currently active (upgrade_apply.lock held)")
		_ = os.RemoveAll(stagingDir)
		recordStatus("failed", "检测到正在进行的系统自升级，已中止恢复", "", err)
		return err
	}

	stopTimeout := time.Duration(spec.StopTimeout) * time.Second
	if stopTimeout <= 0 {
		stopTimeout = 20 * time.Second
	}
	canaryTimeout := time.Duration(spec.CanaryTimeout) * time.Second
	if canaryTimeout <= 0 {
		canaryTimeout = 30 * time.Second
	}

	// Brief grace so the HTTP 202 response reaches the browser before SIGTERM.
	select {
	case <-ctx.Done():
		_ = os.RemoveAll(stagingDir)
		return ctx.Err()
	case <-time.After(350 * time.Millisecond):
	}

	// 1. Gracefully stop the currently running axond via SIGTERM.
	if spec.OldPID > 0 {
		logger.Printf("sending SIGTERM to axond (pid=%d)...", spec.OldPID)
		if err := syscall.Kill(spec.OldPID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			_ = os.RemoveAll(stagingDir)
			recordStatus("failed", "无法向旧 axond 发送停止信号", "", err)
			return fmt.Errorf("signal old axond pid=%d: %w", spec.OldPID, err)
		}
		if err := waitPIDExit(ctx, spec.OldPID, stopTimeout); err != nil {
			_ = os.RemoveAll(stagingDir)
			recordStatus("failed", "旧 axond 未在超时时间内退出，已取消切换（原数据未修改）", "", err)
			return fmt.Errorf("old axond pid=%d did not exit cleanly within %s (aborted without modifying data dir): %w",
				spec.OldPID, stopTimeout, err)
		}
	}

	// Wait briefly for OS advisory lock / socket cleanup.
	lockDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(lockDeadline) {
		if err := CheckDaemonNotRunning(targetDir); err == nil {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}

	// 2. Atomically swap stagingDir -> targetDir (preserving old targetDir at preRestoreDir).
	preRestoreDir, err := swapStagedRestore(stagingDir, targetDir, false)
	if err != nil {
		_ = os.RemoveAll(stagingDir)
		if spec.OldPID > 0 {
			logger.Printf("swap failed (%v); restarting original axond...", err)
			if d, rErr := startManagedDaemon(spec.DaemonBin, spec.DaemonArgs, filepath.Join(targetDir, "axond.log")); rErr == nil {
				_ = d.cmd.Process.Release()
			}
		}
		recordStatus("failed", "原子切换数据目录失败，已保持原数据目录运行", "", err)
		return fmt.Errorf("atomic swap failed: %w", err)
	}
	logger.Printf("swapped restored data dir into %s (previous preserved at %s)", targetDir, preRestoreDir)

	// 3. Start axond against the newly restored data directory, retaining managedDaemon so exit can be observed repeatedly without consuming a single-shot value.
	newDaemon, startErr := startManagedDaemon(spec.DaemonBin, spec.DaemonArgs, filepath.Join(targetDir, "axond.log"))
	var canaryErr error
	if startErr != nil {
		canaryErr = fmt.Errorf("start restored axond: %w", startErr)
	} else {
		logger.Printf("started restored axond (pid=%d); probing %s...", newDaemon.cmd.Process.Pid, spec.HealthURL)
		canaryErr = waitCanaryHealthy(ctx, spec.HealthURL, targetDir, canaryTimeout, 2, newDaemon)
	}
	if canaryErr == nil {
		if newDaemon != nil && newDaemon.cmd != nil && newDaemon.cmd.Process != nil {
			_ = newDaemon.cmd.Process.Release()
		}
		logger.Printf("restore cutover succeeded; axond healthy at %s", spec.HealthURL)
		recordStatus("succeeded", "数据目录已完成原子切换且新服务探活健康！", preRestoreDir, nil)
		return nil
	}

	// 4. Canary failed -> stop new daemon and CONFIRM exit + lock release BEFORE touching directories!
	logger.Printf("canary health check failed (%v); initiating safe rollback...", canaryErr)
	if newDaemon != nil && newDaemon.cmd != nil && newDaemon.cmd.Process != nil {
		select {
		case <-newDaemon.done:
			// Already exited during canary; safe to proceed.
		default:
			_ = syscall.Kill(newDaemon.cmd.Process.Pid, syscall.SIGTERM)
			select {
			case <-newDaemon.done:
			case <-time.After(15 * time.Second):
				err := fmt.Errorf("canary failed (%v) and restored axond pid=%d did not exit after SIGTERM; refusing unsafe directory rollback", canaryErr, newDaemon.cmd.Process.Pid)
				recordStatus("failed", "新服务探活失败且未及时退出，为防数据分裂已中止自动回滚，请人工排查", preRestoreDir, err)
				return err
			}
		}
	}
	if err := CheckDaemonNotRunning(targetDir); err != nil {
		rbErr := fmt.Errorf("canary failed (%v) and target dir still locked (%v); refusing unsafe rollback", canaryErr, err)
		recordStatus("failed", "目录锁未释放，已中止自动回滚以防数据损坏", preRestoreDir, rbErr)
		return rbErr
	}

	if preRestoreDir != "" {
		failedDir := fmt.Sprintf("%s.failed-restore-%s", targetDir, time.Now().UTC().Format("20060102-150405"))
		if mvErr := os.Rename(targetDir, failedDir); mvErr != nil {
			err := fmt.Errorf("canary failed (%v); failed to quarantine broken dir %q -> %q: %v", canaryErr, targetDir, failedDir, mvErr)
			recordStatus("failed", "回滚隔离失败，请人工检查数据目录", preRestoreDir, err)
			return err
		}
		if rbErr := os.Rename(preRestoreDir, targetDir); rbErr != nil {
			err := fmt.Errorf("canary failed (%v); rollback rename %q -> %q failed: %v", canaryErr, preRestoreDir, targetDir, rbErr)
			recordStatus("failed", "回滚切回原目录失败，原目录仍保留在 .pre-restore-*", preRestoreDir, err)
			return err
		}
		logger.Printf("rolled back %s -> %s; restarting original axond...", preRestoreDir, targetDir)
		if origDaemon, rErr := startManagedDaemon(spec.DaemonBin, spec.DaemonArgs, filepath.Join(targetDir, "axond.log")); rErr != nil {
			err := fmt.Errorf("canary failed (%v); rollback restored disk state but restart failed (%v)", canaryErr, rErr)
			recordStatus("failed", "已回滚原数据目录，但重启原服务失败，请手工启动 axond", "", err)
			return err
		} else {
			_ = origDaemon.cmd.Process.Release()
		}
		recordStatus("rolled_back", "恢复后的服务未能通过健康探测，已自动回滚至原数据目录并恢复原服务", "", canaryErr)
	} else {
		recordStatus("failed", "恢复后的服务未能通过健康探测", "", canaryErr)
	}
	return fmt.Errorf("restored axond failed canary health check (%v); automatically rolled back to previous data dir", canaryErr)
}

type managedDaemon struct {
	cmd     *exec.Cmd
	done    chan struct{}
	exitErr error
}

func startManagedDaemon(binPath string, args []string, logPath string) (*managedDaemon, error) {
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return nil, err
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(binPath, args...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, err
	}
	_ = logFile.Close()
	md := &managedDaemon{
		cmd:  cmd,
		done: make(chan struct{}),
	}
	go func() {
		md.exitErr = cmd.Wait()
		close(md.done)
	}()
	return md, nil
}

func waitPIDExit(ctx context.Context, pid int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("timeout waiting for pid %d to exit", pid)
}

func waitCanaryHealthy(ctx context.Context, healthURL, expectedDataDir string, timeout time.Duration, consecutive int, proc *managedDaemon) error {
	if consecutive <= 0 {
		consecutive = 2
	}
	canonExpected := ""
	if strings.TrimSpace(expectedDataDir) != "" {
		if abs, err := filepath.Abs(expandHomePath(expectedDataDir)); err == nil {
			canonExpected = abs
			if resolved, rErr := filepath.EvalSymlinks(abs); rErr == nil {
				canonExpected = resolved
			}
		}
	}
	client := &http.Client{
		Timeout: 2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	deadline := time.Now().Add(timeout)
	okCount := 0
	var lastErr error
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if proc != nil {
			select {
			case <-proc.done:
				return fmt.Errorf("restored daemon exited prematurely during canary: %v", proc.exitErr)
			default:
			}
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
		resp, err := client.Do(req)
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var payload struct {
					Status  string `json:"status"`
					DataDir string `json:"data_dir"`
				}
				if jErr := json.Unmarshal(body, &payload); jErr == nil && payload.Status == "ok" {
					dirMatch := true
					if canonExpected != "" && strings.TrimSpace(payload.DataDir) != "" {
						liveDir, _ := filepath.Abs(expandHomePath(payload.DataDir))
						if resolved, rErr := filepath.EvalSymlinks(liveDir); rErr == nil {
							liveDir = resolved
						}
						if liveDir != canonExpected {
							dirMatch = false
							lastErr = fmt.Errorf("healthz data_dir mismatch: got %q want %q", liveDir, canonExpected)
						}
					}
					if dirMatch {
						okCount++
						if okCount >= consecutive {
							return nil
						}
					} else {
						okCount = 0
					}
				} else {
					okCount = 0
					lastErr = fmt.Errorf("unexpected healthz payload: %s", strings.TrimSpace(string(body)))
				}
			} else {
				okCount = 0
				lastErr = fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			}
		} else {
			okCount = 0
			lastErr = err
		}
		time.Sleep(300 * time.Millisecond)
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("health check timed out after %s", timeout)
}

func deriveEffectiveHealthURL(stagingDir, fallbackHealthURL string, daemonArgs []string) string {
	// If CLI explicitly passed --listen / -listen, fallbackHealthURL already reflects it.
	for i := 0; i < len(daemonArgs); i++ {
		a := daemonArgs[i]
		if a == "--listen" || a == "-listen" || strings.HasPrefix(a, "--listen=") || strings.HasPrefix(a, "-listen=") {
			return fallbackHealthURL
		}
	}
	if listenAddr := readConfiguredListenAddr(stagingDir); listenAddr != "" {
		if host, port, err := net.SplitHostPort(listenAddr); err == nil && port != "" {
			if host == "" || host == "0.0.0.0" || host == "::" {
				host = "127.0.0.1"
			}
			return fmt.Sprintf("http://%s/healthz", net.JoinHostPort(host, port))
		}
	}
	return fallbackHealthURL
}

func ensureDataDirArg(daemonArgs []string, targetDataDir string) []string {
	for i := 0; i < len(daemonArgs); i++ {
		a := daemonArgs[i]
		if a == "--data-dir" || a == "-data-dir" || strings.HasPrefix(a, "--data-dir=") || strings.HasPrefix(a, "-data-dir=") {
			return daemonArgs
		}
	}
	out := make([]string, 0, len(daemonArgs)+2)
	out = append(out, daemonArgs...)
	out = append(out, "--data-dir", targetDataDir)
	return out
}

func validateLoopbackHealthURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return fmt.Errorf("health_url host %q must be loopback", host)
	}
	return nil
}
