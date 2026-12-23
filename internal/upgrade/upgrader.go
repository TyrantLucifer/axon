package upgrade

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	PhaseIdle       = "idle"
	PhaseDraining   = "draining"
	PhaseSwapping   = "swapping"
	PhaseVerifying  = "verifying"
	PhaseRolledBack = "rolled_back"
	PhaseCompleted  = "completed"

	defaultHealthURL               = "http://127.0.0.1:7788/healthz"
	defaultDrainTimeout            = 10 * time.Minute
	maxDrainTimeout                = 1 * time.Hour
	defaultDrainPollInterval       = 1 * time.Second
	defaultStopTimeout             = 5 * time.Second
	defaultCanaryTimeout           = 15 * time.Second
	defaultCanaryPollInterval      = 500 * time.Millisecond
	defaultCanarySuccesses         = 3
	defaultPendingRetryMaxWait     = 2 * time.Hour
	defaultPendingRetryMaxAttempts = 6
	defaultPendingIdlePollInterval = 2 * time.Second
	coalesceAbortWaitTimeout       = 2 * time.Second
	ExitCodeDrainTimeout           = 75
)

// allowScriptBinariesForTest relaxes the native ELF/Mach-O executable header check strictly
// inside package upgrade unit tests so lightweight mock shell scripts can be exercised.
// Production binaries always enforce native executable magic bytes.
var allowScriptBinariesForTest bool

// ErrUpgradeInProgress is returned when a self-upgrade is already draining or executing.
var ErrUpgradeInProgress = errors.New("self-upgrade already in progress")

// ErrDrainTimeout is returned by ApplyUpgrade when active sessions or deliveries do not drain before the deadline.
var ErrDrainTimeout = errors.New("drain timed out")

// ActiveSessionInfo describes an active session currently blocking upgrade drain.
type ActiveSessionInfo struct {
	ID         string `json:"id"`
	Title      string `json:"title,omitempty"`
	Adapter    string `json:"adapter,omitempty"`
	ElapsedSec int64  `json:"elapsed_sec,omitempty"`
}

// UpgradeStatus captures the live phase and progress of a self-hosting upgrade.
type UpgradeStatus struct {
	Phase              string              `json:"phase"`
	CurrentVersion     string              `json:"current_version,omitempty"`
	Generation         string              `json:"generation,omitempty"`
	TargetVersion      string              `json:"target_version,omitempty"`
	TargetBinary       string              `json:"target_binary,omitempty"`
	RunningSessions    int                 `json:"running_sessions"`
	InFlightDeliveries int                 `json:"in_flight_deliveries,omitempty"`
	ActiveSessions     []ActiveSessionInfo `json:"active_sessions,omitempty"`
	Coalesced          bool                `json:"coalesced,omitempty"`
	DrainDeadline      time.Time           `json:"drain_deadline,omitempty"`
	DrainTimedOut      bool                `json:"drain_timed_out,omitempty"`
	PendingVersion     string              `json:"pending_version,omitempty"`
	PendingBinary      string              `json:"pending_binary,omitempty"`
	Message            string              `json:"message,omitempty"`
	StartedAt          time.Time           `json:"started_at,omitempty"`
	UpdatedAt          time.Time           `json:"updated_at,omitempty"`
}

// UpgradeTargetSpec stores the latest coalesced target binary specification on disk
// so concurrent upgrades submitted while draining merge into a single zero-loss cutover.
type UpgradeTargetSpec struct {
	Generation        string    `json:"generation,omitempty"`
	TargetBinary      string    `json:"target_binary"`
	TargetVersion     string    `json:"target_version,omitempty"`
	TargetInstallPath string    `json:"target_install_path,omitempty"`
	DaemonArgs        []string  `json:"daemon_args,omitempty"`
	DrainDeadline     time.Time `json:"drain_deadline,omitempty"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// UpgradeRequest specifies parameters for TriggerSelfUpgrade.
type UpgradeRequest struct {
	TargetBinary       string        `json:"target_binary"`
	TargetVersion      string        `json:"target_version,omitempty"`
	TargetInstallPath  string        `json:"target_install_path,omitempty"`
	DrainTimeout       time.Duration `json:"-"`
	DrainTimeoutSec    int           `json:"drain_timeout_sec,omitempty"`
	HealthURL          string        `json:"health_url,omitempty"`
	SessionsURL        string        `json:"sessions_url,omitempty"`
	DaemonArgs         []string      `json:"daemon_args,omitempty"`
	CoalesceIfDraining bool          `json:"coalesce_if_draining,omitempty"`
}

// ManagerOptions configures the in-process upgrade coordinator hosted inside axond.
type ManagerOptions struct {
	DataDir                 string
	CurrentVersion          string
	TargetInstallPath       string
	HelperBinary            string
	AllowedBinaryDirs       []string
	HealthURL               string
	SessionsURL             string
	DaemonArgs              []string
	DrainTimeout            time.Duration
	PendingRetryMaxWait     time.Duration
	PendingRetryMaxAttempts int
	PendingIdlePollInterval time.Duration
	RunningSessionsFn       func() int
	InFlightDeliveriesFn    func() int
	ActiveSessionsFn        func() []ActiveSessionInfo
}

type pendingUpgradeRetry struct {
	TargetBinary      string
	TargetVersion     string
	TargetInstallPath string
	DrainTimeout      time.Duration
	EnqueuedAt        time.Time
	ExpiresAt         time.Time
	AttemptsLeft      int
}

// Manager tracks atomic drain state and spawns the detached self-upgrade helper.
type Manager struct {
	opts     ManagerOptions
	draining atomic.Bool
	closed   atomic.Bool

	mu                           sync.RWMutex
	status                       UpgradeStatus
	activeGeneration             string
	activeHelperCanCoalesce      bool
	activeHelperSupportsDeadline bool
	activeDrainTimeout           time.Duration
	activeRetryAttemptsLeft      int
	activeRetryExpiresAt         time.Time
	pendingRetry                 *pendingUpgradeRetry
	idleWatcherActive            bool
	runningSessionsFn            func() int
	inFlightDeliveriesFn         func() int
	activeSessionsFn             func() []ActiveSessionInfo
	onDrainClearedFn             func()

	closeOnce sync.Once
	closeCh   chan struct{}
}

// NewManager creates an upgrade Manager in the idle phase.
func NewManager(opts ManagerOptions) *Manager {
	if opts.DataDir == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			opts.DataDir = filepath.Join(home, ".axon")
		}
	}
	if opts.HealthURL == "" {
		opts.HealthURL = defaultHealthURL
	}
	if opts.DrainTimeout <= 0 {
		opts.DrainTimeout = defaultDrainTimeout
	}
	if opts.PendingRetryMaxWait <= 0 {
		opts.PendingRetryMaxWait = defaultPendingRetryMaxWait
	}
	if opts.PendingRetryMaxAttempts <= 0 {
		opts.PendingRetryMaxAttempts = defaultPendingRetryMaxAttempts
	}
	if opts.PendingIdlePollInterval <= 0 {
		opts.PendingIdlePollInterval = defaultPendingIdlePollInterval
	}
	return &Manager{
		opts:                 opts,
		status:               UpgradeStatus{Phase: PhaseIdle},
		runningSessionsFn:    opts.RunningSessionsFn,
		inFlightDeliveriesFn: opts.InFlightDeliveriesFn,
		activeSessionsFn:     opts.ActiveSessionsFn,
		closeCh:              make(chan struct{}),
	}
}

// Close stops any background pending-upgrade idle watcher goroutine cleanly.
func (m *Manager) Close() {
	m.closed.Store(true)
	m.closeOnce.Do(func() {
		if m.closeCh != nil {
			close(m.closeCh)
		}
	})
}

// SetRunningSessionsFn installs or updates the callback used to report active session count.
func (m *Manager) SetRunningSessionsFn(fn func() int) {
	m.mu.Lock()
	m.runningSessionsFn = fn
	m.mu.Unlock()
}

// SetInFlightDeliveriesFn installs or updates the callback used to report in-flight surface deliveries.
func (m *Manager) SetInFlightDeliveriesFn(fn func() int) {
	m.mu.Lock()
	m.inFlightDeliveriesFn = fn
	m.mu.Unlock()
}

// SetActiveSessionsFn installs or updates the callback returning detailed active session snapshots.
func (m *Manager) SetActiveSessionsFn(fn func() []ActiveSessionInfo) {
	m.mu.Lock()
	m.activeSessionsFn = fn
	m.mu.Unlock()
}

// SetOnDrainClearedFn installs a callback invoked whenever draining transitions back to false
// without replacing axond (e.g. helper failure or drain timeout), allowing deferred prompts to replay.
func (m *Manager) SetOnDrainClearedFn(fn func()) {
	m.mu.Lock()
	m.onDrainClearedFn = fn
	m.mu.Unlock()
}

// IsDraining reports whether axond has entered drain mode for a pending self-upgrade.
func (m *Manager) IsDraining() bool {
	return m.draining.Load()
}

// IsApplyLockHeld reports whether an external upgrade helper still holds the cross-process
// cutover/canary verification lock (meaning startup canary verification is not yet finalized).
func (m *Manager) IsApplyLockHeld() bool {
	busy, err := isFileLockHeld(filepath.Join(m.resolvedDataDir(), "upgrade_apply.lock"))
	return err == nil && busy
}

// Status returns a snapshot of the current upgrade status.
func (m *Manager) Status() UpgradeStatus {
	m.mu.RLock()
	st := m.status
	fn := m.runningSessionsFn
	delivFn := m.inFlightDeliveriesFn
	activeFn := m.activeSessionsFn
	m.mu.RUnlock()
	if st.CurrentVersion == "" {
		st.CurrentVersion = strings.TrimSpace(m.opts.CurrentVersion)
	}
	if fn != nil {
		st.RunningSessions = fn()
	}
	if delivFn != nil {
		st.InFlightDeliveries = delivFn()
	}
	if activeFn != nil {
		st.ActiveSessions = activeFn()
	}
	return st
}

// ValidateBinary verifies that binaryPath is a safe regular executable file matching the
// axon/axond naming convention, passes ownership/permission/format checks, and returns a
// valid `axon`/`axond` `--version` line. Returns the first non-empty trimmed output line.
func ValidateBinary(ctx context.Context, binaryPath string) (string, error) {
	return validateBinary(ctx, binaryPath, isAllowedBinaryName)
}

func validateBinary(ctx context.Context, binaryPath string, nameCheck func(string) bool) (string, error) {
	ver, _, err := validateBinaryWithDigest(ctx, binaryPath, nameCheck)
	return ver, err
}

func validateBinaryWithDigest(ctx context.Context, binaryPath string, nameCheck func(string) bool) (string, string, error) {
	binaryPath = strings.TrimSpace(binaryPath)
	if binaryPath == "" {
		return "", "", errors.New("target_binary is required")
	}
	absPath, err := filepath.Abs(binaryPath)
	if err != nil {
		return "", "", fmt.Errorf("resolve target_binary path: %w", err)
	}
	absPath = filepath.Clean(absPath)

	info, err := validateExecutableFileMeta(absPath, false, true, nameCheck)
	if err != nil {
		return "", "", err
	}
	if info.Mode().Perm()&0o111 == 0 {
		if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) != os.Geteuid() {
			return "", "", fmt.Errorf("target_binary %q is not executable and not owned by current user", absPath)
		}
		if err := os.Chmod(absPath, 0o755); err != nil {
			return "", "", fmt.Errorf("chmod 0755 %q: %w", absPath, err)
		}
	}

	preDigest, err := hashRegularFileSHA256(absPath)
	if err != nil {
		return "", "", fmt.Errorf("hash target_binary %q: %w", absPath, err)
	}

	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(checkCtx, absPath, "--version")
	cmd.Env = sanitizedDaemonEnv(nil)
	out, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(string(out))
	if err != nil {
		return "", "", fmt.Errorf("target_binary %q failed --version sanity check: %w (output: %q)", absPath, err, truncateStr(trimmed, 240))
	}
	if trimmed == "" {
		return "", "", fmt.Errorf("target_binary %q returned empty --version output", absPath)
	}
	if idx := strings.IndexByte(trimmed, '\n'); idx >= 0 {
		trimmed = strings.TrimSpace(trimmed[:idx])
	}
	if !isValidAxonVersionOutput(trimmed) {
		return "", "", fmt.Errorf("target_binary %q returned unexpected --version output %q (expected axon/axond)", absPath, truncateStr(trimmed, 120))
	}
	postDigest, err := hashRegularFileSHA256(absPath)
	if err != nil {
		return "", "", fmt.Errorf("re-hash target_binary %q: %w", absPath, err)
	}
	if postDigest != preDigest {
		return "", "", fmt.Errorf("target_binary %q changed during validation", absPath)
	}
	return trimmed, preDigest, nil
}

// TriggerSelfUpgrade validates the candidate binary, switches the daemon into draining mode,
// spawns a detached `axon system _apply-upgrade` process, and returns immediately with Phase="draining".
// When req.CoalesceIfDraining is true and an upgrade is already in PhaseDraining (not yet swapping),
// the pending target binary is atomically replaced in place and the drain deadline is extended so
// concurrent releases share a single cutover without blocking or deadlocking the caller's session.
func (m *Manager) TriggerSelfUpgrade(req UpgradeRequest) (UpgradeStatus, error) {
	return m.triggerSelfUpgrade(req, false, 0, time.Time{})
}

func (m *Manager) triggerSelfUpgrade(req UpgradeRequest, isAutoRetry bool, retryAttemptsLeft int, retryExpiresAt time.Time) (UpgradeStatus, error) {
	acquired := false
	for attempt := 0; attempt < 3; attempt++ {
		if m.draining.CompareAndSwap(false, true) {
			acquired = true
			break
		}
		if !req.CoalesceIfDraining {
			return m.Status(), ErrUpgradeInProgress
		}
		st, retryFresh, err := m.coalescePendingUpgrade(req)
		if retryFresh {
			continue
		}
		return st, err
	}
	if !acquired {
		return m.Status(), ErrUpgradeInProgress
	}

	rollbackFlag := true
	defer func() {
		if rollbackFlag {
			m.draining.Store(false)
			m.notifyDrainCleared()
		}
	}()

	dataDir := m.resolvedDataDir()
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return m.Status(), fmt.Errorf("create data dir %q: %w", dataDir, err)
	}
	// Reject fresh upgrade if a preceding helper is still executing swap/canary/rollback across processes.
	applyLockPath := filepath.Join(dataDir, "upgrade_apply.lock")
	if busy, lErr := isFileLockHeld(applyLockPath); lErr != nil {
		return m.Status(), fmt.Errorf("check active upgrade lock: %w", lErr)
	} else if busy {
		return m.Status(), ErrUpgradeInProgress
	}

	if len(req.DaemonArgs) > 0 {
		return m.Status(), errors.New("daemon_args override is not permitted via upgrade request")
	}

	installPath, err := m.resolveTrustedInstallPath()
	if err != nil {
		return m.Status(), err
	}
	if reqInstall := strings.TrimSpace(req.TargetInstallPath); reqInstall != "" {
		if !sameResolvedPath(reqInstall, installPath) {
			return m.Status(), fmt.Errorf("target_install_path override %q is not permitted (trusted install path: %q)", reqInstall, installPath)
		}
	}

	targetBinary, err := resolveTrustedBinaryInDirs(req.TargetBinary, m.allowedBinaryDirs(installPath), isAllowedDaemonBinaryName)
	if err != nil {
		return m.Status(), err
	}
	detectedVer, err := validateBinary(context.Background(), targetBinary, isAllowedDaemonBinaryName)
	if err != nil {
		return m.Status(), err
	}
	targetVersion := strings.TrimSpace(req.TargetVersion)
	if targetVersion == "" {
		targetVersion = detectedVer
	}

	// Prevent a stale coalescing caller from downgrading a newer pending auto-retry target.
	if req.CoalesceIfDraining && !isAutoRetry {
		m.mu.RLock()
		pr := m.pendingRetry
		m.mu.RUnlock()
		if pr != nil && pr.TargetVersion != "" && targetVersion != "" {
			if cmp, ok := compareSemverStrings(targetVersion, pr.TargetVersion); ok && cmp < 0 {
				return m.Status(), fmt.Errorf("refusing to coalesce older version %q over newer pending target %q", targetVersion, pr.TargetVersion)
			}
		}
	}

	helperBin, err := m.resolveHelperBinary(installPath)
	if err != nil {
		return m.Status(), err
	}
	helperCanCoalesce := binarySupportsTargetFileCoalescing(helperBin)
	helperSupportsDeadline := binarySupportsDrainDeadline(helperBin)
	drainTimeout := m.resolveDrainTimeout(req)

	healthURL := strings.TrimSpace(m.opts.HealthURL)
	if healthURL == "" {
		healthURL = defaultHealthURL
	}
	if err := validateLoopbackURL(healthURL); err != nil {
		return m.Status(), fmt.Errorf("invalid health_url: %w", err)
	}
	sessionsURL := strings.TrimSpace(m.opts.SessionsURL)
	if sessionsURL == "" {
		sessionsURL = deriveSessionsURL(healthURL)
	}
	if sessionsURL != "" {
		if err := validateLoopbackURL(sessionsURL); err != nil {
			return m.Status(), fmt.Errorf("invalid sessions_url: %w", err)
		}
	}

	rollbackArgs := append([]string(nil), m.opts.DaemonArgs...)
	if len(rollbackArgs) == 0 && len(os.Args) > 1 {
		rollbackArgs = append([]string(nil), os.Args[1:]...)
	}
	daemonArgs := append([]string(nil), rollbackArgs...)

	upgradeLogPath := filepath.Join(dataDir, "upgrade.log")
	daemonLogPath := filepath.Join(dataDir, "axond.log")
	statusFilePath := filepath.Join(dataDir, "upgrade_status.json")
	targetFilePath := filepath.Join(dataDir, "upgrade_target.json")

	now := time.Now().UTC()
	drainDeadline := now.Add(drainTimeout)
	generation := fmt.Sprintf("%d-%d", os.Getpid(), now.UnixNano())
	initialSpec := UpgradeTargetSpec{
		Generation:        generation,
		TargetBinary:      targetBinary,
		TargetVersion:     targetVersion,
		TargetInstallPath: installPath,
		DaemonArgs:        daemonArgs,
		DrainDeadline:     drainDeadline,
		UpdatedAt:         now,
	}

	if !isAutoRetry {
		retryAttemptsLeft = m.opts.PendingRetryMaxAttempts
		retryExpiresAt = now.Add(m.opts.PendingRetryMaxWait)
	}

	m.mu.Lock()
	running := 0
	if m.runningSessionsFn != nil {
		running = m.runningSessionsFn()
	}
	inFlight := 0
	if m.inFlightDeliveriesFn != nil {
		inFlight = m.inFlightDeliveriesFn()
	}
	var active []ActiveSessionInfo
	if m.activeSessionsFn != nil {
		active = m.activeSessionsFn()
	}
	prevPending := m.pendingRetry
	m.pendingRetry = nil
	st := UpgradeStatus{
		Phase:              PhaseDraining,
		Generation:         generation,
		TargetVersion:      targetVersion,
		TargetBinary:       targetBinary,
		RunningSessions:    running,
		InFlightDeliveries: inFlight,
		ActiveSessions:     active,
		DrainDeadline:      drainDeadline,
		Message:            fmt.Sprintf("Draining active sessions before swapping to %s (log: %s)", targetVersion, upgradeLogPath),
		StartedAt:          now,
		UpdatedAt:          now,
	}
	m.status = st
	m.activeGeneration = generation
	m.activeHelperCanCoalesce = helperCanCoalesce
	m.activeHelperSupportsDeadline = helperSupportsDeadline
	m.activeDrainTimeout = drainTimeout
	m.activeRetryAttemptsLeft = retryAttemptsLeft
	m.activeRetryExpiresAt = retryExpiresAt
	m.mu.Unlock()

	rollbackStatus := func() {
		restoreWatcher := false
		_ = withTargetFileLock(targetFilePath+".lock", func() error {
			if spec, ok := readTargetSpecFile(targetFilePath); ok && spec.Generation == generation {
				_ = os.Remove(targetFilePath)
			}
			m.mu.Lock()
			if m.activeGeneration == generation {
				m.activeGeneration = ""
				m.activeHelperCanCoalesce = false
				m.activeHelperSupportsDeadline = false
				m.status.Phase = PhaseIdle
				m.status.Coalesced = false
				m.status.UpdatedAt = time.Now().UTC()
				if prevPending != nil && m.pendingRetry == nil {
					m.pendingRetry = prevPending
					m.status.PendingVersion = prevPending.TargetVersion
					m.status.PendingBinary = prevPending.TargetBinary
					restoreWatcher = true
				}
			}
			m.mu.Unlock()
			return nil
		})
		if restoreWatcher {
			m.ensureIdleRetryWatcher()
		}
	}

	// Publish PhaseDraining + initial target spec under the lock BEFORE spawning the helper so a
	// fast helper transitioning to PhaseSwapping can never be overwritten back to PhaseDraining.
	if err := withTargetFileLock(targetFilePath+".lock", func() error {
		if err := writeTargetSpecFile(targetFilePath, initialSpec); err != nil {
			return err
		}
		writeStatusFile(statusFilePath, st)
		return nil
	}); err != nil {
		rollbackStatus()
		return m.Status(), fmt.Errorf("write upgrade target file: %w", err)
	}

	logFile, err := os.OpenFile(upgradeLogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		rollbackStatus()
		return m.Status(), fmt.Errorf("open upgrade log %q: %w", upgradeLogPath, err)
	}
	devNull, err := os.OpenFile(os.DevNull, os.O_RDONLY, 0)
	if err != nil {
		_ = logFile.Close()
		rollbackStatus()
		return m.Status(), fmt.Errorf("open %s: %w", os.DevNull, err)
	}

	args := []string{
		"system", "_apply-upgrade",
		"--old-pid", strconv.Itoa(os.Getpid()),
		"--target-binary", targetBinary,
		"--install-path", installPath,
		"--health-url", healthURL,
		"--sessions-url", sessionsURL,
		"--drain-timeout", strconv.Itoa(int(drainTimeout.Seconds())),
		"--daemon-log", daemonLogPath,
		"--status-file", statusFilePath,
	}
	for _, da := range daemonArgs {
		args = append(args, "--daemon-arg", da)
	}

	_, _ = fmt.Fprintf(logFile, "\n===== axon self-upgrade triggered at %s (pid=%d gen=%s target=%s version=%s auto_retry=%v) =====\n",
		now.Format(time.RFC3339), os.Getpid(), generation, targetBinary, targetVersion, isAutoRetry)

	cmd := exec.Command(helperBin, args...)
	cmd.Stdin = devNull
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	rbSlice := rollbackArgs
	if rbSlice == nil {
		rbSlice = []string{}
	}
	extraHelperEnv := []string{"AXON_UPGRADE_TARGET_FILE=" + targetFilePath}
	if rbJSON, jErr := json.Marshal(rbSlice); jErr == nil {
		extraHelperEnv = append(extraHelperEnv, "AXON_UPGRADE_ROLLBACK_ARGS="+string(rbJSON))
	}
	cmd.Env = sanitizedDaemonEnv(extraHelperEnv)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := cmd.Start(); err != nil {
		_ = devNull.Close()
		_ = logFile.Close()
		rollbackStatus()
		return m.Status(), fmt.Errorf("spawn detached upgrader (%s): %w", helperBin, err)
	}
	_ = devNull.Close()
	_ = logFile.Close()

	rollbackFlag = false

	// Reap the helper asynchronously if this process outlives it (e.g. drain timeout or helper failure).
	// Acquire targetFilePath.lock once to atomically clean up target spec, write idle status, clear
	// draining, and optionally queue an auto-retry when active sessions drop to 0 after a drain timeout.
	go func(gen, instPath string, helperHasDeadline bool) {
		waitErr := cmd.Wait()
		var exitErr *exec.ExitError
		isDrainTimeoutExit := errors.As(waitErr, &exitErr) && exitErr.ExitCode() == ExitCodeDrainTimeout
		doneAt := time.Now().UTC()
		startWatcher := false
		queuedVersion := ""

		finalizeInMemory := func(hasSpec bool, latestSpec UpgradeTargetSpec, drainTimedOut bool, msg string) (UpgradeStatus, bool) {
			m.mu.Lock()
			if m.activeGeneration != gen {
				m.mu.Unlock()
				return UpgradeStatus{}, false
			}
			latestBinary := m.status.TargetBinary
			latestVersion := m.status.TargetVersion
			latestInstall := instPath
			if hasSpec {
				if strings.TrimSpace(latestSpec.TargetBinary) != "" {
					latestBinary = latestSpec.TargetBinary
				}
				if strings.TrimSpace(latestSpec.TargetVersion) != "" {
					latestVersion = latestSpec.TargetVersion
				}
				if strings.TrimSpace(latestSpec.TargetInstallPath) != "" {
					latestInstall = latestSpec.TargetInstallPath
				}
			}
			drainTO := m.activeDrainTimeout
			if drainTO <= 0 {
				drainTO = defaultDrainTimeout
			}
			attemptsLeft := m.activeRetryAttemptsLeft
			expiresAt := m.activeRetryExpiresAt
			hasSessionProbe := m.runningSessionsFn != nil

			m.activeGeneration = ""
			m.activeHelperCanCoalesce = false
			m.activeHelperSupportsDeadline = false
			m.status.Phase = PhaseIdle
			m.status.Coalesced = false
			m.status.DrainTimedOut = drainTimedOut
			m.status.UpdatedAt = doneAt
			m.status.PendingVersion = ""
			m.status.PendingBinary = ""

			if drainTimedOut && !m.closed.Load() && hasSessionProbe && latestBinary != "" && attemptsLeft > 0 && doneAt.Before(expiresAt) {
				m.pendingRetry = &pendingUpgradeRetry{
					TargetBinary:      latestBinary,
					TargetVersion:     latestVersion,
					TargetInstallPath: latestInstall,
					DrainTimeout:      drainTO,
					EnqueuedAt:        doneAt,
					ExpiresAt:         expiresAt,
					AttemptsLeft:      attemptsLeft,
				}
				m.status.PendingVersion = latestVersion
				m.status.PendingBinary = latestBinary
				queuedVersion = latestVersion
				msg = fmt.Sprintf("drain timed out; upgrade to %s queued and will auto-retry once active sessions finish (%d attempt(s) remaining)", latestVersion, attemptsLeft)
				startWatcher = true
			}
			m.status.Message = msg
			stCopy := m.status
			m.mu.Unlock()
			return stCopy, true
		}

		defaultMsg := "self-upgrade helper exited before replacing axond; drain cancelled"
		if waitErr != nil {
			defaultMsg = fmt.Sprintf("self-upgrade helper failed: %v", waitErr)
		}

		lockErr := withTargetFileLock(targetFilePath+".lock", func() error {
			var latestSpec UpgradeTargetSpec
			var hasSpec bool
			if spec, ok := readTargetSpecFile(targetFilePath); ok && spec.Generation == gen {
				latestSpec = spec
				hasSpec = true
				_ = os.Remove(targetFilePath)
			}
			diskSt, hasDiskSt := readStatusFile(statusFilePath)
			drainTimedOut := isDrainTimeoutExit || (hasDiskSt && diskSt.DrainTimedOut && (diskSt.Generation == "" || diskSt.Generation == gen))
			if !drainTimedOut && waitErr != nil && !helperHasDeadline && (!hasDiskSt || diskSt.Phase == PhaseDraining) {
				drainTimedOut = hasLegacyDrainTimeoutLog(upgradeLogPath)
			}

			stCopy, owned := finalizeInMemory(hasSpec, latestSpec, drainTimedOut, defaultMsg)
			if !owned {
				return nil
			}
			writeStatusFile(statusFilePath, stCopy)
			m.draining.Store(false)
			return nil
		})
		if lockErr != nil {
			// Never leave m.draining permanently wedged if targetFilePath.lock cannot be acquired.
			drainTimedOut := isDrainTimeoutExit || (!helperHasDeadline && waitErr != nil && hasLegacyDrainTimeoutLog(upgradeLogPath))
			if stCopy, owned := finalizeInMemory(false, UpgradeTargetSpec{}, drainTimedOut, defaultMsg); owned {
				writeStatusFile(statusFilePath, stCopy)
				m.draining.Store(false)
			}
		}

		m.notifyDrainCleared()
		if startWatcher {
			if logFile, oErr := os.OpenFile(upgradeLogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); oErr == nil {
				_, _ = fmt.Fprintf(logFile, "[axon-upgrade] %s drain timed out; queued auto-retry for %s once active sessions reach 0\n",
					time.Now().Format("2006/01/02 15:04:05"), queuedVersion)
				_ = logFile.Close()
			}
			m.ensureIdleRetryWatcher()
		}
	}(generation, installPath, helperSupportsDeadline)

	return st, nil
}

func (m *Manager) resolveDrainTimeout(req UpgradeRequest) time.Duration {
	drainTimeout := req.DrainTimeout
	if drainTimeout <= 0 && req.DrainTimeoutSec > 0 {
		drainTimeout = time.Duration(req.DrainTimeoutSec) * time.Second
	}
	if drainTimeout <= 0 {
		drainTimeout = m.opts.DrainTimeout
	}
	if drainTimeout <= 0 {
		drainTimeout = defaultDrainTimeout
	}
	if drainTimeout > maxDrainTimeout {
		drainTimeout = maxDrainTimeout
	}
	return drainTimeout
}

func (m *Manager) ensureIdleRetryWatcher() {
	if m.closed.Load() {
		return
	}
	m.mu.Lock()
	if m.idleWatcherActive || m.pendingRetry == nil {
		m.mu.Unlock()
		return
	}
	m.idleWatcherActive = true
	pollInterval := m.opts.PendingIdlePollInterval
	if pollInterval <= 0 {
		pollInterval = defaultPendingIdlePollInterval
	}
	closeCh := m.closeCh
	m.mu.Unlock()

	go func() {
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		defer func() {
			m.mu.Lock()
			m.idleWatcherActive = false
			m.mu.Unlock()
		}()

		upgradeLogPath := filepath.Join(m.resolvedDataDir(), "upgrade.log")
		appendLog := func(format string, args ...any) {
			if f, err := os.OpenFile(upgradeLogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
				_, _ = fmt.Fprintf(f, "[axon-upgrade] %s "+format+"\n", append([]any{time.Now().Format("2006/01/02 15:04:05")}, args...)...)
				_ = f.Close()
			}
		}

		for {
			select {
			case <-closeCh:
				return
			case <-ticker.C:
			}
			if m.closed.Load() {
				return
			}

			m.mu.RLock()
			pr := m.pendingRetry
			runFn := m.runningSessionsFn
			delivFn := m.inFlightDeliveriesFn
			m.mu.RUnlock()

			if pr == nil || runFn == nil {
				return
			}
			now := time.Now().UTC()
			if now.After(pr.ExpiresAt) || pr.AttemptsLeft <= 0 {
				m.mu.Lock()
				if m.pendingRetry == pr {
					m.pendingRetry = nil
					m.status.PendingVersion = ""
					m.status.PendingBinary = ""
					m.status.Message = fmt.Sprintf("queued auto-retry for %s expired before sessions became idle", pr.TargetVersion)
					m.status.UpdatedAt = now
				}
				m.mu.Unlock()
				appendLog("queued auto-retry for %s expired", pr.TargetVersion)
				return
			}

			if m.draining.Load() || m.IsApplyLockHeld() {
				continue
			}
			running := runFn()
			inFlight := 0
			if delivFn != nil {
				inFlight = delivFn()
			}
			if running > 0 || inFlight > 0 {
				continue
			}

			appendLog("active sessions reached 0; auto-retrying queued upgrade to %s (%s, attempts_left=%d)", pr.TargetVersion, pr.TargetBinary, pr.AttemptsLeft)
			_, err := m.triggerSelfUpgrade(UpgradeRequest{
				TargetBinary:       pr.TargetBinary,
				TargetVersion:      pr.TargetVersion,
				TargetInstallPath:  pr.TargetInstallPath,
				DrainTimeout:       pr.DrainTimeout,
				CoalesceIfDraining: true,
			}, true, pr.AttemptsLeft-1, pr.ExpiresAt)
			if err == nil {
				return
			}
			if errors.Is(err, ErrUpgradeInProgress) {
				continue
			}
			m.mu.Lock()
			if m.pendingRetry == pr {
				m.pendingRetry = nil
				m.status.PendingVersion = ""
				m.status.PendingBinary = ""
				m.status.Message = fmt.Sprintf("queued auto-retry for %s aborted: %v", pr.TargetVersion, err)
				m.status.UpdatedAt = time.Now().UTC()
			}
			m.mu.Unlock()
			appendLog("queued auto-retry for %s aborted: %v", pr.TargetVersion, err)
			return
		}
	}()
}

func (m *Manager) notifyDrainCleared() {
	m.mu.RLock()
	cb := m.onDrainClearedFn
	m.mu.RUnlock()
	if cb != nil {
		cb()
	}
}

func (m *Manager) resolvedDataDir() string {
	dataDir := m.opts.DataDir
	if dataDir == "" {
		home, _ := os.UserHomeDir()
		dataDir = filepath.Join(home, ".axon")
	}
	return dataDir
}

func (m *Manager) coalescePendingUpgrade(req UpgradeRequest) (st UpgradeStatus, retryFresh bool, err error) {
	if len(req.DaemonArgs) > 0 {
		return m.Status(), false, errors.New("daemon_args override is not permitted via upgrade request")
	}
	installPath, err := m.resolveTrustedInstallPath()
	if err != nil {
		return m.Status(), false, err
	}
	if reqInstall := strings.TrimSpace(req.TargetInstallPath); reqInstall != "" {
		if !sameResolvedPath(reqInstall, installPath) {
			return m.Status(), false, fmt.Errorf("target_install_path override %q is not permitted (trusted install path: %q)", reqInstall, installPath)
		}
	}

	targetBinary, err := resolveTrustedBinaryInDirs(req.TargetBinary, m.allowedBinaryDirs(installPath), isAllowedDaemonBinaryName)
	if err != nil {
		return m.Status(), false, err
	}
	detectedVer, err := validateBinary(context.Background(), targetBinary, isAllowedDaemonBinaryName)
	if err != nil {
		return m.Status(), false, err
	}
	targetVersion := strings.TrimSpace(req.TargetVersion)
	if targetVersion == "" {
		targetVersion = detectedVer
	}
	reqDrainTimeout := m.resolveDrainTimeout(req)

	dataDir := m.resolvedDataDir()
	upgradeLogPath := filepath.Join(dataDir, "upgrade.log")
	statusFilePath := filepath.Join(dataDir, "upgrade_status.json")
	targetFilePath := filepath.Join(dataDir, "upgrade_target.json")

	waitForDrainClear := false
	lockErr := withTargetFileLock(targetFilePath+".lock", func() error {
		if !m.draining.Load() {
			retryFresh = true
			return nil
		}
		m.mu.RLock()
		memPhase := m.status.Phase
		activeGen := m.activeGeneration
		canCoalesce := m.activeHelperCanCoalesce
		helperHasDeadline := m.activeHelperSupportsDeadline
		m.mu.RUnlock()

		// Reject coalescing once the helper has transitioned past draining into swapping/verifying.
		// If the helper already aborted due to drain timeout (PhaseIdle / DrainTimedOut) and is
		// milliseconds away from being reaped, wait briefly for m.draining to clear and retry fresh.
		diskSt, hasDiskSt := readStatusFile(statusFilePath)
		if hasDiskSt {
			switch diskSt.Phase {
			case PhaseSwapping, PhaseVerifying, PhaseCompleted, PhaseRolledBack:
				return ErrUpgradeInProgress
			case PhaseIdle:
				if diskSt.DrainTimedOut && (diskSt.Generation == "" || diskSt.Generation == activeGen) {
					waitForDrainClear = true
					return nil
				}
			}
		}
		if memPhase != PhaseDraining || activeGen == "" || !canCoalesce {
			return ErrUpgradeInProgress
		}

		// Require an existing unconsumed target spec matching this active generation so we can
		// never recreate a target file that the helper already consumed into PhaseSwapping.
		existingSpec, ok := readTargetSpecFile(targetFilePath)
		if !ok || existingSpec.Generation != activeGen {
			if hasDiskSt && diskSt.Phase == PhaseIdle {
				waitForDrainClear = true
				return nil
			}
			return ErrUpgradeInProgress
		}
		if existingSpec.TargetVersion != "" && targetVersion != "" {
			if cmp, ok := compareSemverStrings(targetVersion, existingSpec.TargetVersion); ok && cmp < 0 {
				return fmt.Errorf("refusing to coalesce older version %q over newer pending target %q", targetVersion, existingSpec.TargetVersion)
			}
		}
		if existingSpec.TargetInstallPath != "" && !sameResolvedPath(installPath, existingSpec.TargetInstallPath) {
			return fmt.Errorf("cannot coalesce incompatible install_path %q onto active target %q", installPath, existingSpec.TargetInstallPath)
		}
		effectiveInstallPath := existingSpec.TargetInstallPath
		if effectiveInstallPath == "" {
			effectiveInstallPath = installPath
		}

		now := time.Now().UTC()
		// A legacy helper without drain_deadline support cannot extend its drain window; if it is
		// nearing timeout (<2m left), refuse coalescing so the caller cleanly hands off after it exits.
		if !helperHasDeadline && !existingSpec.DrainDeadline.IsZero() && existingSpec.DrainDeadline.Sub(now) < 2*time.Minute {
			return ErrUpgradeInProgress
		}
		newDeadline := now.Add(reqDrainTimeout)
		effectiveDeadline := existingSpec.DrainDeadline
		if helperHasDeadline && newDeadline.After(effectiveDeadline) {
			effectiveDeadline = newDeadline
		}

		spec := UpgradeTargetSpec{
			Generation:        activeGen,
			TargetBinary:      targetBinary,
			TargetVersion:     targetVersion,
			TargetInstallPath: effectiveInstallPath,
			DaemonArgs:        existingSpec.DaemonArgs,
			DrainDeadline:     effectiveDeadline,
			UpdatedAt:         now,
		}
		if wErr := writeTargetSpecFile(targetFilePath, spec); wErr != nil {
			return fmt.Errorf("write coalesced upgrade target: %w", wErr)
		}

		m.mu.Lock()
		prevVer := m.status.TargetVersion
		m.status.TargetBinary = targetBinary
		m.status.TargetVersion = targetVersion
		m.status.Coalesced = true
		m.status.DrainDeadline = effectiveDeadline
		m.status.PendingVersion = ""
		m.status.PendingBinary = ""
		m.status.UpdatedAt = now
		m.status.Message = fmt.Sprintf("Coalesced pending upgrade target (%s -> %s) into active draining window (log: %s)", prevVer, targetVersion, upgradeLogPath)
		m.activeDrainTimeout = reqDrainTimeout
		m.activeRetryAttemptsLeft = m.opts.PendingRetryMaxAttempts
		m.activeRetryExpiresAt = now.Add(m.opts.PendingRetryMaxWait)
		if m.runningSessionsFn != nil {
			m.status.RunningSessions = m.runningSessionsFn()
		}
		if m.inFlightDeliveriesFn != nil {
			m.status.InFlightDeliveries = m.inFlightDeliveriesFn()
		}
		if m.activeSessionsFn != nil {
			m.status.ActiveSessions = m.activeSessionsFn()
		}
		st = m.status
		m.mu.Unlock()

		writeStatusFile(statusFilePath, st)
		if logFile, oErr := os.OpenFile(upgradeLogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); oErr == nil {
			_, _ = fmt.Fprintf(logFile, "[axon-upgrade] %s coalesced pending target while draining: %s -> %s (%s, drain_deadline=%s)\n",
				time.Now().Format("2006/01/02 15:04:05"), prevVer, targetVersion, targetBinary, effectiveDeadline.Format(time.RFC3339))
			_ = logFile.Close()
		}
		return nil
	})
	if waitForDrainClear {
		deadline := time.Now().Add(coalesceAbortWaitTimeout)
		for time.Now().Before(deadline) {
			if !m.draining.Load() {
				return UpgradeStatus{}, true, nil
			}
			time.Sleep(25 * time.Millisecond)
		}
		if !m.draining.Load() {
			return UpgradeStatus{}, true, nil
		}
		return m.Status(), false, ErrUpgradeInProgress
	}
	if retryFresh {
		return UpgradeStatus{}, true, nil
	}
	if lockErr != nil {
		return m.Status(), false, lockErr
	}
	return st, false, nil
}

func (m *Manager) resolveTrustedInstallPath() (string, error) {
	if p := strings.TrimSpace(m.opts.TargetInstallPath); p != "" {
		absPath, err := filepath.Abs(p)
		if err != nil {
			return "", fmt.Errorf("resolve configured target_install_path: %w", err)
		}
		return filepath.Clean(absPath), nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve current axond executable: %w", err)
	}
	if resolved, symErr := filepath.EvalSymlinks(exe); symErr == nil && resolved != "" {
		exe = resolved
	}
	return filepath.Clean(exe), nil
}

func (m *Manager) allowedBinaryDirs(installPath string) []string {
	var raw []string
	if dataDir := strings.TrimSpace(m.resolvedDataDir()); dataDir != "" {
		raw = append(raw, filepath.Join(dataDir, "upgrades"))
	}
	if strings.TrimSpace(installPath) != "" {
		raw = append(raw, filepath.Dir(installPath))
	}
	raw = append(raw, m.opts.AllowedBinaryDirs...)
	if envDirs := strings.TrimSpace(os.Getenv("AXON_UPGRADE_ALLOWED_DIRS")); envDirs != "" {
		raw = append(raw, filepath.SplitList(envDirs)...)
	}
	return dedupeCleanDirs(raw)
}

func (m *Manager) resolveHelperBinary(installPath string) (string, error) {
	if p := strings.TrimSpace(m.opts.HelperBinary); p != "" {
		absPath, err := filepath.Abs(p)
		if err != nil {
			return "", fmt.Errorf("resolve configured helper binary %q: %w", p, err)
		}
		if resolved, symErr := filepath.EvalSymlinks(absPath); symErr == nil && resolved != "" {
			absPath = resolved
		}
		if _, err := validateExecutableFileMeta(filepath.Clean(absPath), false, true, nil); err != nil {
			return "", fmt.Errorf("configured helper binary %q invalid: %w", p, err)
		}
		return filepath.Clean(absPath), nil
	}
	if installPath != "" {
		installDir := filepath.Dir(installPath)
		if evalDir, err := filepath.EvalSymlinks(installDir); err == nil && evalDir != "" {
			installDir = evalDir
		}
		// Prefer plain `axon` sibling, then native npm platform sibling `axon-<os>-<arch>`.
		preferredNames := []string{"axon", fmt.Sprintf("axon-%s-%s", runtime.GOOS, runtime.GOARCH)}
		if entries, err := os.ReadDir(installDir); err == nil {
			entrySet := make(map[string]struct{}, len(entries))
			for _, entry := range entries {
				entrySet[entry.Name()] = struct{}{}
			}
			for _, wantName := range preferredNames {
				if _, ok := entrySet[wantName]; !ok {
					continue
				}
				candidate := filepath.Join(installDir, wantName)
				if resolved, symErr := filepath.EvalSymlinks(candidate); symErr == nil && resolved != "" {
					candidate = resolved
				}
				if _, vErr := validateExecutableFileMeta(filepath.Clean(candidate), false, true, isAllowedHelperBinaryName); vErr == nil {
					return filepath.Clean(candidate), nil
				}
			}
		}
	}
	if found, err := exec.LookPath("axon"); err == nil && found != "" {
		absFound, aErr := filepath.Abs(found)
		if aErr == nil {
			if resolved, symErr := filepath.EvalSymlinks(absFound); symErr == nil && resolved != "" {
				absFound = resolved
			}
			if _, vErr := validateExecutableFileMeta(filepath.Clean(absFound), false, true, isAllowedHelperBinaryName); vErr == nil {
				return filepath.Clean(absFound), nil
			}
		}
	}
	return "", errors.New("could not locate trusted `axon` CLI helper binary next to axond or in PATH")
}

// ApplyConfig configures the detached upgrade workflow executed by `axon system _apply-upgrade`.
type ApplyConfig struct {
	OldPID             int
	TargetBinary       string
	TargetInstallPath  string
	BackupPath         string
	HealthURL          string
	SessionsURL        string
	DaemonArgs         []string
	RollbackArgs       []string
	DaemonEnv          []string
	DaemonLogPath      string
	StatusFilePath     string
	TargetFilePath     string
	DrainTimeout       time.Duration
	DrainPollInterval  time.Duration
	DrainSettleDelay   time.Duration
	StopTimeout        time.Duration
	CanaryTimeout      time.Duration
	CanaryPollInterval time.Duration
	CanarySuccesses    int
	Logger             *log.Logger
}

// RollbackError reports that the new binary failed canary verification and an automatic rollback was attempted.
type RollbackError struct {
	CanaryErr         error
	RollbackSucceeded bool
	RecoveryErr       error
	RestoredPath      string
	FailedPID         int
	RecoveredPID      int
}

func (e *RollbackError) Error() string {
	if e.RollbackSucceeded {
		return fmt.Sprintf("canary health check failed (%v); automatically rolled back %s and restored previous axond (pid %d)",
			e.CanaryErr, e.RestoredPath, e.RecoveredPID)
	}
	return fmt.Sprintf("canary health check failed (%v); rollback of %s FAILED (%v)",
		e.CanaryErr, e.RestoredPath, e.RecoveryErr)
}

func (e *RollbackError) Unwrap() error {
	return e.CanaryErr
}

// ApplyUpgrade executes the zero-loss drain -> atomic backup -> stop -> atomic swap -> start -> canary verify
// sequence, with automatic atomic rollback to axond.prev if the new binary fails verification.
func ApplyUpgrade(ctx context.Context, cfg ApplyConfig) error {
	if strings.TrimSpace(cfg.TargetBinary) == "" {
		return errors.New("ApplyUpgrade: TargetBinary is required")
	}
	if strings.TrimSpace(cfg.TargetInstallPath) == "" {
		return errors.New("ApplyUpgrade: TargetInstallPath is required")
	}
	absInstall, err := filepath.Abs(strings.TrimSpace(cfg.TargetInstallPath))
	if err != nil {
		return fmt.Errorf("ApplyUpgrade: resolve TargetInstallPath: %w", err)
	}
	cfg.TargetInstallPath = filepath.Clean(absInstall)
	if !isAllowedDaemonBinaryName(filepath.Base(cfg.TargetInstallPath)) {
		return fmt.Errorf("ApplyUpgrade: TargetInstallPath %q must point to an axond binary", cfg.TargetInstallPath)
	}
	if cfg.BackupPath == "" {
		cfg.BackupPath = cfg.TargetInstallPath + ".prev"
	}
	if cfg.HealthURL == "" {
		cfg.HealthURL = defaultHealthURL
	}
	if err := validateLoopbackURL(cfg.HealthURL); err != nil {
		return fmt.Errorf("ApplyUpgrade: invalid HealthURL: %w", err)
	}
	if cfg.SessionsURL == "" {
		cfg.SessionsURL = deriveSessionsURL(cfg.HealthURL)
	}
	if cfg.SessionsURL != "" {
		if err := validateLoopbackURL(cfg.SessionsURL); err != nil {
			return fmt.Errorf("ApplyUpgrade: invalid SessionsURL: %w", err)
		}
	}
	if cfg.DrainTimeout <= 0 {
		cfg.DrainTimeout = defaultDrainTimeout
	}
	if cfg.DrainPollInterval <= 0 {
		cfg.DrainPollInterval = defaultDrainPollInterval
	}
	if cfg.StopTimeout <= 0 {
		cfg.StopTimeout = defaultStopTimeout
	}
	if cfg.CanaryTimeout <= 0 {
		cfg.CanaryTimeout = defaultCanaryTimeout
	}
	if cfg.CanaryPollInterval <= 0 {
		cfg.CanaryPollInterval = defaultCanaryPollInterval
	}
	if cfg.CanarySuccesses <= 0 {
		cfg.CanarySuccesses = defaultCanarySuccesses
	}
	if cfg.TargetFilePath == "" {
		cfg.TargetFilePath = strings.TrimSpace(os.Getenv("AXON_UPGRADE_TARGET_FILE"))
	}
	if cfg.DaemonLogPath == "" {
		home, _ := os.UserHomeDir()
		cfg.DaemonLogPath = filepath.Join(home, ".axon", "axond.log")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = log.New(os.Stderr, "[axon-upgrade] ", log.LstdFlags)
	}

	startedAt := time.Now().UTC()

	// Ensure candidate binary and current install target are valid, trusted axond binaries before touching the running daemon.
	if _, err := validateExecutableFileMeta(cfg.TargetInstallPath, false, true, isAllowedDaemonBinaryName); err != nil {
		return fmt.Errorf("validate target install path: %w", err)
	}
	targetVer, targetDigest, err := validateBinaryWithDigest(ctx, cfg.TargetBinary, isAllowedDaemonBinaryName)
	if err != nil {
		return fmt.Errorf("validate target binary: %w", err)
	}
	logger.Printf("validated target binary %s (%s, sha256=%s)", cfg.TargetBinary, targetVer, truncateStr(targetDigest, 12))

	tracker := &drainTracker{
		deadline:      time.Now().Add(cfg.DrainTimeout),
		targetBinary:  cfg.TargetBinary,
		targetVersion: targetVer,
		startedAt:     startedAt,
	}

	updateStatus := func(phase string, running int, msg string) {
		if cfg.StatusFilePath == "" {
			return
		}
		writeStatusFile(cfg.StatusFilePath, UpgradeStatus{
			Phase:           phase,
			Generation:      tracker.generation,
			TargetVersion:   tracker.targetVersion,
			TargetBinary:    tracker.targetBinary,
			RunningSessions: running,
			Coalesced:       tracker.coalesced,
			DrainDeadline:   tracker.deadline,
			Message:         msg,
			StartedAt:       startedAt,
			UpdatedAt:       time.Now().UTC(),
		})
	}

	syncTrackerFromDiskLocked := func() {
		if cfg.TargetFilePath == "" {
			return
		}
		if validateTrustedSpecFile(cfg.TargetFilePath) != nil {
			return
		}
		if spec, ok := readTargetSpecFile(cfg.TargetFilePath); ok {
			tracker.applySpec(spec, cfg.TargetBinary, logger)
		}
	}

	// Step 1: Graceful drain — poll HealthURL / SessionsURL until running_sessions + in_flight_deliveries == 0,
	// dynamically extending tracker.deadline whenever a concurrent release coalesces into upgrade_target.json.
	if cfg.TargetFilePath != "" {
		_ = withTargetFileLock(cfg.TargetFilePath+".lock", func() error {
			syncTrackerFromDiskLocked()
			updateStatus(PhaseDraining, -1, "waiting for active sessions to finish")
			return nil
		})
	} else {
		updateStatus(PhaseDraining, -1, "waiting for active sessions to finish")
	}
	if err := waitForDrainUntil(ctx, cfg, tracker, logger); err != nil {
		return err
	}
	logger.Printf("drain complete: 0 running sessions")

	// Give async surface callbacks (e.g. Feishu final card PatchCard & deliverable uploads)
	// a brief settle window to spawn, then re-verify drain under the same tracker so uploads never get canceled.
	if cfg.DrainSettleDelay > 0 && cfg.OldPID > 0 && isPIDAlive(cfg.OldPID) {
		settleMsg := fmt.Sprintf("drain complete; settling surface callbacks (%s)", cfg.DrainSettleDelay)
		if cfg.TargetFilePath != "" {
			_ = withTargetFileLock(cfg.TargetFilePath+".lock", func() error {
				syncTrackerFromDiskLocked()
				updateStatus(PhaseDraining, 0, settleMsg)
				return nil
			})
		} else {
			updateStatus(PhaseDraining, 0, settleMsg)
		}
		logger.Printf("drain settle grace: waiting %s for surface callbacks to flush...", cfg.DrainSettleDelay)
		select {
		case <-ctx.Done():
			return fmt.Errorf("drain settle cancelled: %w", ctx.Err())
		case <-time.After(cfg.DrainSettleDelay):
		}
		if err := waitForDrainUntil(ctx, cfg, tracker, logger); err != nil {
			return err
		}
	}

	// Step 2: Acquire cross-process apply lock through cutover, canary verification, and any rollback
	// so the newly started daemon cannot launch an overlapping helper while verification is in flight.
	applyLockDir := filepath.Dir(cfg.DaemonLogPath)
	if cfg.TargetFilePath != "" {
		applyLockDir = filepath.Dir(cfg.TargetFilePath)
	} else if cfg.StatusFilePath != "" {
		applyLockDir = filepath.Dir(cfg.StatusFilePath)
	}
	applyLockFile, err := acquireFileLock(filepath.Join(applyLockDir, "upgrade_apply.lock"))
	if err != nil {
		return fmt.Errorf("acquire upgrade apply lock: %w", err)
	}
	defer releaseFileLock(applyLockFile)

	// Linearize transition from draining -> swapping under target-file lock so any coalesced target
	// binary submitted during drain/settle is atomically adopted or fails cleanly before stopping axond.
	if cfg.TargetFilePath != "" {
		if err := withTargetFileLock(cfg.TargetFilePath+".lock", func() error {
			updateStatus(PhaseSwapping, 0, "backing up current axond binary")
			if err := validateTrustedSpecFile(cfg.TargetFilePath); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				return fmt.Errorf("validate coalesced target spec %q: %w", cfg.TargetFilePath, err)
			}
			rawSpec, readErr := os.ReadFile(cfg.TargetFilePath)
			if readErr != nil {
				if errors.Is(readErr, os.ErrNotExist) {
					return nil
				}
				return fmt.Errorf("read coalesced target spec %q: %w", cfg.TargetFilePath, readErr)
			}
			var spec UpgradeTargetSpec
			if err := json.Unmarshal(rawSpec, &spec); err != nil {
				return fmt.Errorf("decode coalesced target spec %q: %w", cfg.TargetFilePath, err)
			}
			if strings.TrimSpace(spec.TargetBinary) != "" {
				if !sameResolvedPath(spec.TargetBinary, cfg.TargetBinary) {
					applyAllowedDirs := dedupeCleanDirs(append([]string{
						filepath.Join(filepath.Dir(cfg.TargetFilePath), "upgrades"),
						filepath.Dir(cfg.TargetInstallPath),
						filepath.Dir(cfg.TargetBinary),
					}, filepath.SplitList(strings.TrimSpace(os.Getenv("AXON_UPGRADE_ALLOWED_DIRS")))...))
					trustedSpecBinary, rErr := resolveTrustedBinaryInDirs(spec.TargetBinary, applyAllowedDirs, isAllowedDaemonBinaryName)
					if rErr != nil {
						return fmt.Errorf("validate coalesced target binary %q: %w", spec.TargetBinary, rErr)
					}
					newVer, newDigest, vErr := validateBinaryWithDigest(ctx, trustedSpecBinary, isAllowedDaemonBinaryName)
					if vErr != nil {
						return fmt.Errorf("validate coalesced target binary %q: %w", trustedSpecBinary, vErr)
					}
					logger.Printf("adopted coalesced target binary %s -> %s (%s, sha256=%s) — skipping intermediate restart",
						cfg.TargetBinary, trustedSpecBinary, newVer, truncateStr(newDigest, 12))
					cfg.TargetBinary = trustedSpecBinary
					targetVer = newVer
					targetDigest = newDigest
					tracker.targetBinary = trustedSpecBinary
					tracker.targetVersion = newVer
					if strings.TrimSpace(spec.TargetVersion) != "" {
						tracker.targetVersion = spec.TargetVersion
					}
					tracker.coalesced = true
					updateStatus(PhaseSwapping, 0, "backing up current axond binary")
				}
				if len(spec.DaemonArgs) > 0 {
					if cfg.RollbackArgs == nil {
						if _, hasEnv := os.LookupEnv("AXON_UPGRADE_ROLLBACK_ARGS"); !hasEnv {
							if cfg.DaemonArgs != nil {
								cfg.RollbackArgs = append([]string(nil), cfg.DaemonArgs...)
							} else {
								cfg.RollbackArgs = []string{}
							}
						}
					}
					cfg.DaemonArgs = append([]string(nil), spec.DaemonArgs...)
				}
			}
			_ = os.Remove(cfg.TargetFilePath)
			return nil
		}); err != nil {
			return err
		}
	} else {
		updateStatus(PhaseSwapping, 0, "backing up current axond binary")
	}
	if _, statErr := os.Stat(cfg.TargetInstallPath); statErr != nil {
		return fmt.Errorf("stat current install path %q: %w", cfg.TargetInstallPath, statErr)
	}

	// Stage the validated candidate into a private temp file in the install directory BEFORE backing up
	// TargetInstallPath -> BackupPath. This simultaneously:
	//   1) verifies the copied bytes match targetDigest (eliminating drain-window TOCTOU replacement), and
	//   2) preserves the candidate bytes even when TargetBinary == BackupPath (e.g. rolling back via axond.prev).
	stagedTmpPath := ""
	needInstall := !sameResolvedPath(cfg.TargetBinary, cfg.TargetInstallPath)
	if needInstall {
		var stageErr error
		stagedTmpPath, stageErr = stageVerifiedBinary(cfg.TargetBinary, filepath.Dir(cfg.TargetInstallPath), filepath.Base(cfg.TargetInstallPath), targetDigest, 0o755)
		if stageErr != nil {
			return fmt.Errorf("stage verified binary %q: %w", cfg.TargetBinary, stageErr)
		}
		defer func() {
			if stagedTmpPath != "" {
				_ = os.Remove(stagedTmpPath)
			}
		}()
	} else {
		curDigest, hErr := hashRegularFileSHA256(cfg.TargetBinary)
		if hErr != nil {
			return fmt.Errorf("re-verify in-place target binary %q: %w", cfg.TargetBinary, hErr)
		}
		if curDigest != targetDigest {
			return fmt.Errorf("target binary %q digest changed during drain (expected %s, got %s)", cfg.TargetBinary, truncateStr(targetDigest, 12), truncateStr(curDigest, 12))
		}
	}

	if err := atomicCopyFile(cfg.TargetInstallPath, cfg.BackupPath, 0o755); err != nil {
		return fmt.Errorf("backup current binary %q -> %q: %w", cfg.TargetInstallPath, cfg.BackupPath, err)
	}
	logger.Printf("backed up %s -> %s", cfg.TargetInstallPath, cfg.BackupPath)

	// Step 3: Stop old axond gracefully (SIGTERM, wait up to StopTimeout, fallback SIGKILL).
	if cfg.OldPID > 0 {
		logger.Printf("stopping old axond (pid %d)", cfg.OldPID)
		stopProcessGracefully(cfg.OldPID, cfg.StopTimeout, logger)
	}

	// Step 4: Atomically install verified staged binary over TargetInstallPath.
	if needInstall {
		if err := os.Rename(stagedTmpPath, cfg.TargetInstallPath); err != nil {
			// Restore old daemon if swap failed before starting new binary.
			_ = atomicRestoreBackup(cfg.BackupPath, cfg.TargetInstallPath)
			_, _, _ = startDetachedDaemon(cfg.TargetInstallPath, effectiveRollbackArgs(cfg), cfg.DaemonEnv, cfg.DaemonLogPath)
			return fmt.Errorf("install new binary %q -> %q: %w", cfg.TargetBinary, cfg.TargetInstallPath, err)
		}
		stagedTmpPath = ""
		logger.Printf("atomically installed %s -> %s", cfg.TargetBinary, cfg.TargetInstallPath)
	}

	// Step 5: Start new axond detached (Setsid: true, logs to axond.log).
	updateStatus(PhaseVerifying, 0, "starting new axond and running canary health check")
	newPID, exitCh, startErr := startDetachedDaemon(cfg.TargetInstallPath, cfg.DaemonArgs, cfg.DaemonEnv, cfg.DaemonLogPath)
	if startErr != nil {
		return performRollback(ctx, cfg, logger, updateStatus, fmt.Errorf("start new axond: %w", startErr), 0, nil)
	}
	logger.Printf("started new axond (pid %d); verifying %d consecutive HTTP 200 checks on %s",
		newPID, cfg.CanarySuccesses, cfg.HealthURL)

	// Step 6: Canary health check (up to CanaryTimeout, requiring CanarySuccesses consecutive HTTP 200 responses).
	canaryErr := verifyCanaryHealth(ctx, cfg.HealthURL, cfg.CanaryTimeout, cfg.CanaryPollInterval, cfg.CanarySuccesses, exitCh)
	if canaryErr == nil {
		logger.Printf("upgrade verified successfully! new axond pid=%d is healthy (%s)", newPID, targetVer)
		updateStatus(PhaseCompleted, 0, fmt.Sprintf("upgraded to %s (pid %d)", targetVer, newPID))
		return nil
	}

	logger.Printf("CRITICAL: canary verification failed for pid %d: %v — initiating automatic rollback!", newPID, canaryErr)
	return performRollback(ctx, cfg, logger, updateStatus, canaryErr, newPID, exitCh)
}

func performRollback(
	ctx context.Context,
	cfg ApplyConfig,
	logger *log.Logger,
	updateStatus func(phase string, running int, msg string),
	canaryErr error,
	failedPID int,
	failedExitCh <-chan error,
) error {
	rbErr := &RollbackError{
		CanaryErr:    canaryErr,
		RestoredPath: cfg.TargetInstallPath,
		FailedPID:    failedPID,
	}

	// 1. Kill broken new process if still alive.
	if failedPID > 0 && isPIDAlive(failedPID) {
		stopProcessGracefully(failedPID, 2*time.Second, logger)
		if failedExitCh != nil && isPIDAlive(failedPID) {
			select {
			case <-failedExitCh:
			case <-time.After(250 * time.Millisecond):
			}
		}
	}

	// 2. Restore axond.prev via atomic rename.
	if err := atomicRestoreBackup(cfg.BackupPath, cfg.TargetInstallPath); err != nil {
		rbErr.RecoveryErr = fmt.Errorf("restore backup %q -> %q: %w", cfg.BackupPath, cfg.TargetInstallPath, err)
		updateStatus(PhaseRolledBack, 0, rbErr.Error())
		return rbErr
	}
	logger.Printf("restored previous binary %s -> %s", cfg.BackupPath, cfg.TargetInstallPath)

	// 3. Restart old axond using preserved RollbackArgs (falling back to DaemonArgs if empty).
	recPID, recExitCh, err := startDetachedDaemon(cfg.TargetInstallPath, effectiveRollbackArgs(cfg), cfg.DaemonEnv, cfg.DaemonLogPath)
	if err != nil {
		rbErr.RecoveryErr = fmt.Errorf("restart previous axond: %w", err)
		updateStatus(PhaseRolledBack, 0, rbErr.Error())
		return rbErr
	}
	rbErr.RecoveredPID = recPID
	logger.Printf("restarted previous axond (pid %d); verifying recovery...", recPID)

	// 4. Verify recovery on HealthURL.
	if err := verifyCanaryHealth(ctx, cfg.HealthURL, cfg.CanaryTimeout, cfg.CanaryPollInterval, cfg.CanarySuccesses, recExitCh); err != nil {
		rbErr.RecoveryErr = fmt.Errorf("previous axond recovery health check failed: %w", err)
		updateStatus(PhaseRolledBack, 0, rbErr.Error())
		return rbErr
	}

	rbErr.RollbackSucceeded = true
	logger.Printf("rollback verified: previous axond (pid %d) is healthy again", recPID)
	updateStatus(PhaseRolledBack, 0, rbErr.Error())
	return rbErr
}

type drainTracker struct {
	deadline      time.Time
	generation    string
	targetBinary  string
	targetVersion string
	coalesced     bool
	startedAt     time.Time
}

func (t *drainTracker) applySpec(spec UpgradeTargetSpec, initialBinary string, logger *log.Logger) {
	if t == nil {
		return
	}
	if t.generation != "" && spec.Generation != "" && spec.Generation != t.generation {
		return
	}
	if t.generation == "" && spec.Generation != "" {
		t.generation = spec.Generation
	}
	if strings.TrimSpace(spec.TargetBinary) != "" && !sameResolvedPath(spec.TargetBinary, t.targetBinary) {
		t.targetBinary = spec.TargetBinary
		if !sameResolvedPath(spec.TargetBinary, initialBinary) {
			t.coalesced = true
		}
	}
	if strings.TrimSpace(spec.TargetVersion) != "" {
		t.targetVersion = spec.TargetVersion
	}
	if !spec.DrainDeadline.IsZero() {
		candidate := spec.DrainDeadline
		maxAllowed := time.Now().Add(maxDrainTimeout)
		if candidate.After(maxAllowed) {
			candidate = maxAllowed
		}
		if candidate.After(t.deadline) {
			if logger != nil && candidate.Sub(t.deadline) > time.Second {
				logger.Printf("extended drain deadline to %s (coalesced target %s)",
					candidate.UTC().Format(time.RFC3339), t.targetVersion)
			}
			t.deadline = candidate
		}
	}
}

func waitForDrainUntil(
	ctx context.Context,
	cfg ApplyConfig,
	tracker *drainTracker,
	logger *log.Logger,
) error {
	client := &http.Client{Timeout: 2 * time.Second}

	for {
		if ctx.Err() != nil {
			return fmt.Errorf("drain cancelled: %w", ctx.Err())
		}
		if cfg.OldPID > 0 && !isPIDAlive(cfg.OldPID) {
			logger.Printf("old axond pid %d already exited; treating drain as complete", cfg.OldPID)
			return nil
		}

		probe, reachable, err := probeRunningSessions(ctx, client, cfg.HealthURL, cfg.SessionsURL)
		progressMsg := ""
		if reachable && err == nil {
			totalPending := probe.RunningSessions + probe.InFlightDeliveries
			if totalPending == 0 {
				return nil
			}
			progressMsg = formatDrainProgress(probe)
			logger.Printf("%s", progressMsg)
		} else if !reachable && cfg.OldPID <= 0 {
			// No old PID provided and server unreachable -> nothing running to drain.
			return nil
		} else if err != nil {
			logger.Printf("drain probe warning: %v", err)
		}

		var timeoutErr error
		handleTick := func() error {
			if cfg.TargetFilePath != "" {
				if vErr := validateTrustedSpecFile(cfg.TargetFilePath); vErr == nil {
					if spec, ok := readTargetSpecFile(cfg.TargetFilePath); ok {
						tracker.applySpec(spec, cfg.TargetBinary, logger)
					}
				}
			}
			now := time.Now()
			if now.After(tracker.deadline) {
				timeoutErr = fmt.Errorf("%w after %s while %d session(s) and %d delivery(ies) still active",
					ErrDrainTimeout, cfg.DrainTimeout, probe.RunningSessions, probe.InFlightDeliveries)
				if cfg.TargetFilePath != "" {
					if spec, ok := readTargetSpecFile(cfg.TargetFilePath); !ok || tracker.generation == "" || spec.Generation == tracker.generation {
						_ = os.Remove(cfg.TargetFilePath)
					}
				}
				if cfg.StatusFilePath != "" {
					writeStatusFile(cfg.StatusFilePath, UpgradeStatus{
						Phase:              PhaseIdle,
						Generation:         tracker.generation,
						TargetVersion:      tracker.targetVersion,
						TargetBinary:       tracker.targetBinary,
						RunningSessions:    probe.RunningSessions,
						InFlightDeliveries: probe.InFlightDeliveries,
						ActiveSessions:     probe.ActiveSessions,
						Coalesced:          tracker.coalesced,
						DrainDeadline:      tracker.deadline,
						DrainTimedOut:      true,
						Message:            timeoutErr.Error(),
						StartedAt:          tracker.startedAt,
						UpdatedAt:          now.UTC(),
					})
				}
				return nil
			}
			if cfg.StatusFilePath != "" && progressMsg != "" {
				writeStatusFile(cfg.StatusFilePath, UpgradeStatus{
					Phase:              PhaseDraining,
					Generation:         tracker.generation,
					TargetVersion:      tracker.targetVersion,
					TargetBinary:       tracker.targetBinary,
					RunningSessions:    probe.RunningSessions,
					InFlightDeliveries: probe.InFlightDeliveries,
					ActiveSessions:     probe.ActiveSessions,
					Coalesced:          tracker.coalesced,
					DrainDeadline:      tracker.deadline,
					Message:            progressMsg,
					StartedAt:          tracker.startedAt,
					UpdatedAt:          now.UTC(),
				})
			}
			return nil
		}

		if cfg.TargetFilePath != "" {
			if lockErr := withTargetFileLock(cfg.TargetFilePath+".lock", handleTick); lockErr != nil {
				logger.Printf("drain lock warning: %v", lockErr)
				if time.Now().After(tracker.deadline) {
					timeoutErr = fmt.Errorf("%w after %s while %d session(s) and %d delivery(ies) still active",
						ErrDrainTimeout, cfg.DrainTimeout, probe.RunningSessions, probe.InFlightDeliveries)
					if cfg.StatusFilePath != "" {
						writeStatusFile(cfg.StatusFilePath, UpgradeStatus{
							Phase:              PhaseIdle,
							Generation:         tracker.generation,
							TargetVersion:      tracker.targetVersion,
							TargetBinary:       tracker.targetBinary,
							RunningSessions:    probe.RunningSessions,
							InFlightDeliveries: probe.InFlightDeliveries,
							ActiveSessions:     probe.ActiveSessions,
							Coalesced:          tracker.coalesced,
							DrainDeadline:      tracker.deadline,
							DrainTimedOut:      true,
							Message:            timeoutErr.Error(),
							StartedAt:          tracker.startedAt,
							UpdatedAt:          time.Now().UTC(),
						})
					}
				}
			}
		} else {
			_ = handleTick()
		}
		if timeoutErr != nil {
			return timeoutErr
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("drain cancelled: %w", ctx.Err())
		case <-time.After(cfg.DrainPollInterval):
		}
	}
}

type drainProbeResult struct {
	RunningSessions    int
	InFlightDeliveries int
	ActiveSessions     []ActiveSessionInfo
}

func formatDrainProgress(p drainProbeResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "draining: %d running session(s)", p.RunningSessions)
	if len(p.ActiveSessions) > 0 {
		b.WriteString(" [")
		limit := len(p.ActiveSessions)
		if limit > 3 {
			limit = 3
		}
		for i := 0; i < limit; i++ {
			if i > 0 {
				b.WriteString(", ")
			}
			s := p.ActiveSessions[i]
			label := s.ID
			if strings.TrimSpace(s.Title) != "" {
				label += ":" + truncateStr(strings.TrimSpace(s.Title), 28)
			}
			if s.ElapsedSec > 0 {
				fmt.Fprintf(&b, "%s(%ds)", label, s.ElapsedSec)
			} else {
				b.WriteString(label)
			}
		}
		if len(p.ActiveSessions) > limit {
			fmt.Fprintf(&b, ", +%d more", len(p.ActiveSessions)-limit)
		}
		b.WriteString("]")
	}
	if p.InFlightDeliveries > 0 {
		fmt.Fprintf(&b, " + %d in-flight delivery(ies)", p.InFlightDeliveries)
	}
	b.WriteString(" remaining...")
	return b.String()
}

func probeRunningSessions(ctx context.Context, client *http.Client, healthURL, sessionsURL string) (res drainProbeResult, reachable bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
	if err != nil {
		return drainProbeResult{}, false, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return drainProbeResult{}, false, err
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	if readErr != nil {
		return drainProbeResult{}, true, readErr
	}
	if resp.StatusCode != http.StatusOK {
		return drainProbeResult{}, true, fmt.Errorf("healthz status %d", resp.StatusCode)
	}

	var healthPayload map[string]any
	if json.Unmarshal(body, &healthPayload) == nil {
		if raw, exists := healthPayload["running_sessions"]; exists {
			if n, ok := jsonNumberToInt(raw); ok {
				res.RunningSessions = n
				if rawDeliv, hasDeliv := healthPayload["in_flight_deliveries"]; hasDeliv {
					if d, ok := jsonNumberToInt(rawDeliv); ok && d > 0 {
						res.InFlightDeliveries = d
					}
				}
				if rawActive, hasActive := healthPayload["active_sessions"]; hasActive {
					if encoded, mErr := json.Marshal(rawActive); mErr == nil {
						var active []ActiveSessionInfo
						if json.Unmarshal(encoded, &active) == nil {
							res.ActiveSessions = active
						}
					}
				}
				return res, true, nil
			}
		}
	}

	// Fallback: query /api/v1/sessions when /healthz does not expose running_sessions.
	if sessionsURL == "" {
		return drainProbeResult{}, true, nil
	}
	sReq, err := http.NewRequestWithContext(ctx, http.MethodGet, sessionsURL, nil)
	if err != nil {
		return drainProbeResult{}, true, err
	}
	sResp, err := client.Do(sReq)
	if err != nil {
		return drainProbeResult{}, true, err
	}
	sBody, sReadErr := io.ReadAll(io.LimitReader(sResp.Body, 4<<20))
	_ = sResp.Body.Close()
	if sReadErr != nil {
		return drainProbeResult{}, true, sReadErr
	}
	if sResp.StatusCode != http.StatusOK {
		return drainProbeResult{}, true, fmt.Errorf("sessions endpoint status %d", sResp.StatusCode)
	}
	var sessionsPayload struct {
		Sessions []struct {
			ID     string `json:"id"`
			Title  string `json:"title"`
			Status string `json:"status"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(sBody, &sessionsPayload); err != nil {
		return drainProbeResult{}, true, fmt.Errorf("decode sessions payload: %w", err)
	}
	for _, s := range sessionsPayload.Sessions {
		if strings.EqualFold(strings.TrimSpace(s.Status), "running") {
			res.RunningSessions++
			if s.ID != "" {
				res.ActiveSessions = append(res.ActiveSessions, ActiveSessionInfo{ID: s.ID, Title: s.Title})
			}
		}
	}
	return res, true, nil
}

func verifyCanaryHealth(
	ctx context.Context,
	healthURL string,
	timeout time.Duration,
	pollInterval time.Duration,
	requiredSuccesses int,
	exitCh <-chan error,
) error {
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 2 * time.Second}
	consecutiveOK := 0
	var lastErr error

	for {
		// Fail fast if the child process already crashed or exited early.
		if exitCh != nil {
			select {
			case exitErr := <-exitCh:
				if exitErr != nil {
					return fmt.Errorf("new axond exited early: %w", exitErr)
				}
				return errors.New("new axond exited unexpectedly with code 0 during canary check")
			default:
			}
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
		if err != nil {
			return fmt.Errorf("build canary request: %w", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			consecutiveOK = 0
			lastErr = err
		} else {
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
			_ = resp.Body.Close()
			if readErr != nil {
				consecutiveOK = 0
				lastErr = fmt.Errorf("read health response from %s: %w", healthURL, readErr)
			} else if resp.StatusCode != http.StatusOK {
				consecutiveOK = 0
				lastErr = fmt.Errorf("unexpected HTTP status %d from %s", resp.StatusCode, healthURL)
			} else {
				var healthPayload struct {
					Status string `json:"status"`
				}
				if uErr := json.Unmarshal(body, &healthPayload); uErr != nil {
					consecutiveOK = 0
					lastErr = fmt.Errorf("invalid JSON health response from %s: %w", healthURL, uErr)
				} else if !strings.EqualFold(strings.TrimSpace(healthPayload.Status), "ok") {
					consecutiveOK = 0
					lastErr = fmt.Errorf("unhealthy status %q from %s", healthPayload.Status, healthURL)
				} else {
					consecutiveOK++
					if consecutiveOK >= requiredSuccesses {
						return nil
					}
				}
			}
		}

		if time.Now().After(deadline) {
			if lastErr != nil {
				return fmt.Errorf("canary did not reach %d consecutive HTTP 200s within %s (last error: %w)",
					requiredSuccesses, timeout, lastErr)
			}
			return fmt.Errorf("canary did not reach %d consecutive HTTP 200s within %s (got %d)",
				requiredSuccesses, timeout, consecutiveOK)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("canary verification cancelled: %w", ctx.Err())
		case exitErr := <-exitCh:
			if exitErr != nil {
				return fmt.Errorf("new axond exited early: %w", exitErr)
			}
			return errors.New("new axond exited unexpectedly with code 0 during canary check")
		case <-time.After(pollInterval):
		}
	}
}

func startDetachedDaemon(binaryPath string, args, extraEnv []string, logPath string) (int, <-chan error, error) {
	absBin, err := filepath.Abs(strings.TrimSpace(binaryPath))
	if err != nil {
		return 0, nil, fmt.Errorf("resolve daemon binary: %w", err)
	}
	absBin = filepath.Clean(absBin)
	if _, err := validateExecutableFileMeta(absBin, false, true, isAllowedDaemonBinaryName); err != nil {
		return 0, nil, fmt.Errorf("validate daemon binary %q: %w", absBin, err)
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return 0, nil, fmt.Errorf("create daemon log dir: %w", err)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, nil, fmt.Errorf("open daemon log %q: %w", logPath, err)
	}
	devNull, err := os.OpenFile(os.DevNull, os.O_RDONLY, 0)
	if err != nil {
		_ = logFile.Close()
		return 0, nil, fmt.Errorf("open %s: %w", os.DevNull, err)
	}

	_, _ = fmt.Fprintf(logFile, "\n===== axond started by upgrader at %s (binary=%s) =====\n",
		time.Now().UTC().Format(time.RFC3339), absBin)

	cmd := exec.Command(absBin, args...)
	cmd.Stdin = devNull
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = sanitizedDaemonEnv(extraEnv)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := cmd.Start(); err != nil {
		_ = devNull.Close()
		_ = logFile.Close()
		return 0, nil, err
	}
	pid := cmd.Process.Pid
	_ = devNull.Close()
	_ = logFile.Close()

	exitCh := make(chan error, 1)
	go func() {
		exitCh <- cmd.Wait()
	}()
	return pid, exitCh, nil
}

func stopProcessGracefully(pid int, timeout time.Duration, logger *log.Logger) {
	if pid <= 0 || !isPIDAlive(pid) {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !isPIDAlive(pid) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	if isPIDAlive(pid) {
		if logger != nil {
			logger.Printf("pid %d did not exit after %s on SIGTERM; sending SIGKILL", pid, timeout)
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
		killDeadline := time.Now().Add(1 * time.Second)
		for time.Now().Before(killDeadline) {
			if !isPIDAlive(pid) {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func isPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// AtomicInstallBinary copies src to a temporary file in dst's directory, sets mode 0755,
// syncs to disk, and atomically renames it over dst.
func AtomicInstallBinary(src, dst string) error {
	return atomicCopyFile(src, dst, 0o755)
}

func atomicCopyFile(src, dst string, perm os.FileMode) error {
	srcInfo, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !srcInfo.Mode().IsRegular() {
		return fmt.Errorf("source %q must be a regular file", src)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmpFile, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmpFile, in); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Chmod(perm); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func atomicRestoreBackup(backupPath, targetPath string) error {
	if err := os.Rename(backupPath, targetPath); err == nil {
		return os.Chmod(targetPath, 0o755)
	}
	return atomicCopyFile(backupPath, targetPath, 0o755)
}

func deriveSessionsURL(healthURL string) string {
	u, err := url.Parse(strings.TrimSpace(healthURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	u.Path = "/api/v1/sessions"
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func writeStatusFile(path string, st UpgradeStatus) {
	if path == "" {
		return
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	_ = os.MkdirAll(dir, 0o755)
	f, err := os.CreateTemp(dir, ".upgrade_status.tmp-*")
	if err != nil {
		return
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return
	}
	_ = f.Chmod(0o600)
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
	}
}

func readStatusFile(path string) (UpgradeStatus, bool) {
	if path == "" {
		return UpgradeStatus{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return UpgradeStatus{}, false
	}
	var st UpgradeStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return UpgradeStatus{}, false
	}
	return st, true
}

func writeTargetSpecFile(path string, spec UpgradeTargetSpec) error {
	if path == "" {
		return nil
	}
	data, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".upgrade_target.tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func readTargetSpecFile(path string) (UpgradeTargetSpec, bool) {
	if path == "" {
		return UpgradeTargetSpec{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return UpgradeTargetSpec{}, false
	}
	var spec UpgradeTargetSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return UpgradeTargetSpec{}, false
	}
	return spec, true
}

func withTargetFileLock(lockPath string, fn func() error) error {
	if lockPath == "" {
		return fn()
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	return fn()
}

func acquireFileLock(lockPath string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func releaseFileLock(f *os.File) {
	if f == nil {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}

func isFileLockHeld(lockPath string) (bool, error) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return false, err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return true, nil
		}
		return false, err
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false, nil
}

// sanitizedDaemonEnv strips internal upgrade-helper handoff variables and dangerous
// dynamic-loader/shell-injection environment variables before executing helper or daemon processes.
func sanitizedDaemonEnv(extraEnv []string) []string {
	base := os.Environ()
	out := make([]string, 0, len(base)+len(extraEnv))
	for _, kv := range base {
		if isBlockedExecEnvVar(kv) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, extraEnv...)
}

func isBlockedExecEnvVar(kv string) bool {
	prefixes := []string{
		"AXON_UPGRADE_TARGET_FILE=",
		"AXON_UPGRADE_ROLLBACK_ARGS=",
		"LD_PRELOAD=",
		"LD_LIBRARY_PATH=",
		"LD_AUDIT=",
		"LD_DEBUG=",
		"DYLD_INSERT_LIBRARIES=",
		"DYLD_LIBRARY_PATH=",
		"DYLD_FRAMEWORK_PATH=",
		"BASH_ENV=",
		"ENV=",
		"CDPATH=",
		"IFS=",
		"SHELLOPTS=",
		"PS4=",
	}
	for _, p := range prefixes {
		if strings.HasPrefix(kv, p) {
			return true
		}
	}
	return false
}

// binarySupportsTargetFileCoalescing inspects the helper binary without executing it to confirm
// it understands AXON_UPGRADE_TARGET_FILE (preventing silent loss when running against a legacy CLI).
func binarySupportsTargetFileCoalescing(helperBin string) bool {
	data, err := os.ReadFile(helperBin)
	if err != nil || len(data) == 0 {
		return false
	}
	return bytes.Contains(data, []byte("AXON_UPGRADE_TARGET_FILE"))
}

// binarySupportsDrainDeadline inspects the helper binary to confirm it refreshes DrainDeadline
// from upgrade_target.json during drain and exits with ExitCodeDrainTimeout on timeout.
func binarySupportsDrainDeadline(helperBin string) bool {
	data, err := os.ReadFile(helperBin)
	if err != nil || len(data) == 0 {
		return false
	}
	return bytes.Contains(data, []byte("drain_deadline"))
}

func hasLegacyDrainTimeoutLog(logPath string) bool {
	if logPath == "" {
		return false
	}
	f, err := os.Open(logPath)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return false
	}
	const tailBytes = 1024
	offset := info.Size() - tailBytes
	if offset < 0 {
		offset = 0
	}
	buf := make([]byte, info.Size()-offset)
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	return strings.Contains(string(buf[:n]), "apply-upgrade failed: drain timed out")
}

func effectiveRollbackArgs(cfg ApplyConfig) []string {
	if cfg.RollbackArgs != nil {
		return cfg.RollbackArgs
	}
	if raw, ok := os.LookupEnv("AXON_UPGRADE_ROLLBACK_ARGS"); ok {
		raw = strings.TrimSpace(raw)
		if raw != "" {
			var envArgs []string
			if err := json.Unmarshal([]byte(raw), &envArgs); err == nil {
				return envArgs
			}
		}
	}
	return cfg.DaemonArgs
}

func compareSemverStrings(a, b string) (int, bool) {
	pa, okA := parseSemverTriple(a)
	pb, okB := parseSemverTriple(b)
	if !okA || !okB {
		return 0, false
	}
	for i := 0; i < 3; i++ {
		if pa[i] < pb[i] {
			return -1, true
		}
		if pa[i] > pb[i] {
			return 1, true
		}
	}
	return 0, true
}

func parseSemverTriple(raw string) ([3]int, bool) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(s), "axon ") {
		s = strings.TrimSpace(s[len("axon "):])
	}
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if idx := strings.IndexAny(s, "-+ ("); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return [3]int{}, false
	}
	var out [3]int
	for i := 0; i < 3; i++ {
		v, err := strconv.Atoi(parts[i])
		if err != nil || v < 0 {
			return [3]int{}, false
		}
		out[i] = v
	}
	return out, true
}

func sameCleanPath(a, b string) bool {
	return sameResolvedPath(a, b)
}

func canonicalPathForCompare(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return filepath.Clean(trimmed)
	}
	abs = filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil && resolved != "" {
		return filepath.Clean(resolved)
	}
	if resolvedDir, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil && resolvedDir != "" {
		return filepath.Clean(filepath.Join(resolvedDir, filepath.Base(abs)))
	}
	return abs
}

func sameResolvedPath(a, b string) bool {
	return canonicalPathForCompare(a) == canonicalPathForCompare(b)
}

func dedupeCleanDirs(dirs []string) []string {
	seen := make(map[string]struct{}, len(dirs))
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		abs, err := filepath.Abs(d)
		if err != nil {
			continue
		}
		clean := filepath.Clean(abs)
		key := canonicalPathForCompare(clean)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, clean)
	}
	return out
}

// resolveTrustedBinaryInDirs validates rawPath against an explicit list of trusted directories
// and resolves the final executable path exclusively from os.ReadDir entries of a matching
// trusted directory so no untrusted path components can flow into exec.Command.
func resolveTrustedBinaryInDirs(rawPath string, allowedDirs []string, nameCheck func(string) bool) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", errors.New("target_binary is required")
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", errors.New("target_binary contains invalid control characters")
	}
	absReq, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("resolve target_binary: %w", err)
	}
	absReq = filepath.Clean(absReq)
	reqBase := filepath.Base(absReq)
	if nameCheck != nil && !nameCheck(reqBase) {
		return "", fmt.Errorf("target_binary filename %q is not an allowed axon binary name", reqBase)
	}
	reqParent, err := filepath.EvalSymlinks(filepath.Dir(absReq))
	if err != nil {
		return "", fmt.Errorf("resolve target_binary directory: %w", err)
	}
	reqParent = filepath.Clean(reqParent)

	for _, dir := range allowedDirs {
		evalDir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			continue
		}
		evalDir = filepath.Clean(evalDir)
		if evalDir != reqParent {
			continue
		}
		dirInfo, err := os.Stat(evalDir)
		if err != nil || !dirInfo.IsDir() {
			continue
		}
		if dirInfo.Mode().Perm()&0o022 != 0 {
			return "", fmt.Errorf("upgrade directory %q must not be group/world-writable", evalDir)
		}
		entries, err := os.ReadDir(evalDir)
		if err != nil {
			return "", fmt.Errorf("read upgrade directory %q: %w", evalDir, err)
		}
		for _, entry := range entries {
			if entry.Name() != reqBase {
				continue
			}
			if !entry.Type().IsRegular() {
				return "", fmt.Errorf("target_binary %q must be a regular file (symlinks and special files are rejected)", filepath.Join(evalDir, entry.Name()))
			}
			if nameCheck != nil && !nameCheck(entry.Name()) {
				return "", fmt.Errorf("target_binary filename %q is not an allowed axon binary name", entry.Name())
			}
			return filepath.Join(evalDir, entry.Name()), nil
		}
		return "", fmt.Errorf("stat target_binary %q: %w", absReq, os.ErrNotExist)
	}
	return "", fmt.Errorf("target_binary %q is outside allowed upgrade directories (%s); stage binary under ~/.axon/upgrades/ or configure AXON_UPGRADE_ALLOWED_DIRS",
		absReq, strings.Join(allowedDirs, ", "))
}

func validateExecutableFileMeta(absPath string, allowSymlink bool, requireNative bool, nameCheck func(string) bool) (os.FileInfo, error) {
	if strings.TrimSpace(absPath) == "" {
		return nil, errors.New("binary path is required")
	}
	if strings.ContainsAny(absPath, "\x00\r\n") {
		return nil, errors.New("binary path contains invalid control characters")
	}
	if !filepath.IsAbs(absPath) {
		return nil, fmt.Errorf("binary path %q must be absolute", absPath)
	}
	cleanPath := filepath.Clean(absPath)
	base := filepath.Base(cleanPath)
	if nameCheck != nil && !nameCheck(base) {
		return nil, fmt.Errorf("binary filename %q is not allowed", base)
	}
	parentDir := filepath.Dir(cleanPath)
	dirInfo, err := os.Stat(parentDir)
	if err != nil {
		return nil, fmt.Errorf("stat binary parent directory %q: %w", parentDir, err)
	}
	if !dirInfo.IsDir() {
		return nil, fmt.Errorf("binary parent %q is not a directory", parentDir)
	}
	if dirInfo.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("binary parent directory %q must not be group/world-writable", parentDir)
	}

	var info os.FileInfo
	if allowSymlink {
		info, err = os.Stat(cleanPath)
	} else {
		info, err = os.Lstat(cleanPath)
	}
	if err != nil {
		return nil, fmt.Errorf("stat target_binary %q: %w", cleanPath, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("target_binary %q is a directory", cleanPath)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("target_binary %q must be a regular file (symlinks and special files are rejected)", cleanPath)
	}
	if info.Size() == 0 {
		return nil, fmt.Errorf("target_binary %q is empty", cleanPath)
	}
	if info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return nil, fmt.Errorf("target_binary %q must not have setuid/setgid bits", cleanPath)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("target_binary %q must not be group/world-writable", cleanPath)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		euid := os.Geteuid()
		if int(stat.Uid) != euid && stat.Uid != 0 {
			return nil, fmt.Errorf("target_binary %q owner uid %d does not match current euid %d", cleanPath, stat.Uid, euid)
		}
	}
	if requireNative {
		if err := verifyExecutableHeader(cleanPath); err != nil {
			return nil, err
		}
	}
	return info, nil
}

func verifyExecutableHeader(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open binary header %q: %w", path, err)
	}
	defer f.Close()
	var hdr [4]byte
	n, err := io.ReadFull(f, hdr[:])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("read binary header %q: %w", path, err)
	}
	if n >= 4 {
		// Linux ELF
		if hdr[0] == 0x7f && hdr[1] == 'E' && hdr[2] == 'L' && hdr[3] == 'F' {
			return nil
		}
		// Mach-O 32/64 (big/little endian) and Universal/Fat binary
		if (hdr[0] == 0xfe && hdr[1] == 0xed && hdr[2] == 0xfa && (hdr[3] == 0xce || hdr[3] == 0xcf)) ||
			((hdr[0] == 0xce || hdr[0] == 0xcf) && hdr[1] == 0xfa && hdr[2] == 0xed && hdr[3] == 0xfe) ||
			(hdr[0] == 0xca && hdr[1] == 0xfe && hdr[2] == 0xba && hdr[3] == 0xbe) ||
			(hdr[0] == 0xbe && hdr[1] == 0xba && hdr[2] == 0xfe && hdr[3] == 0xca) {
			return nil
		}
	}
	if allowScriptBinariesForTest && n >= 2 && hdr[0] == '#' && hdr[1] == '!' {
		return nil
	}
	return fmt.Errorf("target_binary %q is not a valid native executable (ELF/Mach-O required)", path)
}

func isSafeBinaryChars(name string) bool {
	if len(name) == 0 || len(name) > 128 || strings.Contains(name, "..") {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func isAllowedDaemonBinaryName(name string) bool {
	if !isSafeBinaryChars(name) {
		return false
	}
	return name == "axond" || name == "axond.prev" || strings.HasPrefix(name, "axond-")
}

func isAllowedHelperBinaryName(name string) bool {
	if !isSafeBinaryChars(name) {
		return false
	}
	return name == "axon" || strings.HasPrefix(name, "axon-")
}

func isAllowedBinaryName(name string) bool {
	if !isSafeBinaryChars(name) {
		return false
	}
	return name == "axond" || name == "axond.prev" || strings.HasPrefix(name, "axond-") ||
		name == "axon" || name == "axon.prev" || strings.HasPrefix(name, "axon-")
}

func isValidAxonVersionOutput(line string) bool {
	lower := strings.ToLower(strings.TrimSpace(line))
	return lower == "axon" || lower == "axond" ||
		strings.HasPrefix(lower, "axon ") || strings.HasPrefix(lower, "axond ")
}

func validateLoopbackURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errors.New("url is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("parse url %q: %w", raw, err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("url %q must use http or https scheme", raw)
	}
	if u.User != nil {
		return fmt.Errorf("url %q must not contain userinfo", raw)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return fmt.Errorf("url %q must contain a host", raw)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("url %q must target a loopback address", raw)
}

func validateTrustedSpecFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("spec file %q must be a regular file", path)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("spec file %q must not be group/world-writable", path)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		euid := os.Geteuid()
		if int(stat.Uid) != euid && stat.Uid != 0 {
			return fmt.Errorf("spec file %q owner uid %d does not match current euid %d", path, stat.Uid, euid)
		}
	}
	return nil
}

func hashRegularFileSHA256(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("file %q must be a regular file", path)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func stageVerifiedBinary(src, dstDir, dstBase, expectedSHA256 string, perm os.FileMode) (string, error) {
	in, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer in.Close()
	srcInfo, err := in.Stat()
	if err != nil {
		return "", err
	}
	if !srcInfo.Mode().IsRegular() {
		return "", fmt.Errorf("source %q must be a regular file", src)
	}
	if srcInfo.Mode().Perm()&0o022 != 0 {
		return "", fmt.Errorf("source %q must not be group/world-writable", src)
	}
	if stat, ok := srcInfo.Sys().(*syscall.Stat_t); ok {
		euid := os.Geteuid()
		if int(stat.Uid) != euid && stat.Uid != 0 {
			return "", fmt.Errorf("source %q owner uid %d does not match current euid %d", src, stat.Uid, euid)
		}
	}

	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return "", err
	}
	tmpFile, err := os.CreateTemp(dstDir, "."+dstBase+".staged-*")
	if err != nil {
		return "", err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmpFile, h), in); err != nil {
		_ = tmpFile.Close()
		return "", err
	}
	gotSHA256 := hex.EncodeToString(h.Sum(nil))
	if expectedSHA256 != "" && gotSHA256 != expectedSHA256 {
		_ = tmpFile.Close()
		return "", fmt.Errorf("candidate binary %q digest changed during drain (expected %s, got %s)", src, truncateStr(expectedSHA256, 12), truncateStr(gotSHA256, 12))
	}
	if err := tmpFile.Chmod(perm); err != nil {
		_ = tmpFile.Close()
		return "", err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return "", err
	}
	if err := tmpFile.Close(); err != nil {
		return "", err
	}
	cleanup = false
	return tmpPath, nil
}

func jsonNumberToInt(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case int:
		return x, true
	case int64:
		return int(x), true
	case json.Number:
		n, err := x.Int64()
		return int(n), err == nil
	default:
		return 0, false
	}
}

func truncateStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	var buf bytes.Buffer
	buf.WriteString(s[:max])
	buf.WriteString("...")
	return buf.String()
}
