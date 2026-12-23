package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

const (
	maxNodeDaemonLogBytes = 10 << 20 // 10 MiB log rotation threshold
	launchAgentLabel      = "com.axon.node"
)

var nodeDaemonStartTime time.Time

type nodeDaemonMeta struct {
	PID         int       `json:"pid"`
	Generation  string    `json:"generation,omitempty"`
	NodeID      string    `json:"node_id"`
	Name        string    `json:"name"`
	ServerURL   string    `json:"server_url"`
	LogPath     string    `json:"log_path"`
	Args        []string  `json:"args,omitempty"`
	TunnelState string    `json:"tunnel_state,omitempty"`
	LastError   string    `json:"last_error,omitempty"`
	Workers     []string  `json:"workers,omitempty"`
	StartedAt   time.Time `json:"started_at"`
	UpdatedAt   time.Time `json:"updated_at,omitempty"`
}

func nodeDaemonPaths() (dir, pidPath, metaPath, logPath, syncStatePath, lockPath string) {
	home, _ := os.UserHomeDir()
	dir = filepath.Join(home, ".axon")
	return dir,
		filepath.Join(dir, "node_agent.pid"),
		filepath.Join(dir, "node_agent.json"),
		filepath.Join(dir, "node_agent.log"),
		filepath.Join(dir, "node_sync_state.json"),
		filepath.Join(dir, "node_agent.lock")
}

func nodeDaemonLogPath() string {
	_, _, _, logPath, _, _ := nodeDaemonPaths()
	return logPath
}

func acquireNodeDaemonLock() (*os.File, error) {
	dir, _, _, _, _, lockPath := nodeDaemonPaths()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock %s busy", lockPath)
	}
	_ = f.Truncate(0)
	_, _ = f.Seek(0, 0)
	_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
	return f, nil
}

func releaseNodeDaemonLock(f *os.File) {
	if f == nil {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}

// isDaemonLockHeld non-blockingly probes node_agent.lock to verify whether a live Axon node daemon
// holds the singleton lock (eliminating stale-PID / recycled-PID false positives).
func isDaemonLockHeld() bool {
	_, _, _, _, _, lockPath := nodeDaemonPaths()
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

func isPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func isNodeDaemonRunning() (int, bool) {
	pid := readNodeDaemonPID()
	if pid <= 0 || !isPIDAlive(pid) {
		return 0, false
	}
	_, _, _, _, _, lockPath := nodeDaemonPaths()
	if _, err := os.Stat(lockPath); err == nil {
		if !isDaemonLockHeld() {
			return 0, false
		}
	}
	return pid, true
}

func readNodeDaemonPID() int {
	_, pidPath, _, _, _, _ := nodeDaemonPaths()
	raw, err := os.ReadFile(pidPath)
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

func readNodeDaemonMeta() (nodeDaemonMeta, bool) {
	_, _, metaPath, _, _, _ := nodeDaemonPaths()
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return nodeDaemonMeta{}, false
	}
	var meta nodeDaemonMeta
	if json.Unmarshal(raw, &meta) != nil {
		return nodeDaemonMeta{}, false
	}
	return meta, true
}

func writeNodeDaemonState(meta nodeDaemonMeta) error {
	dir, pidPath, metaPath, _, _, _ := nodeDaemonPaths()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := atomicWriteFile(pidPath, []byte(strconv.Itoa(meta.PID)+"\n"), 0o600); err != nil {
		return err
	}
	data, _ := json.MarshalIndent(meta, "", "  ")
	return atomicWriteFile(metaPath, data, 0o600)
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	tmp := fmt.Sprintf("%s.tmp.%d", path, os.Getpid())
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func writeLocalNodeSyncState(st core.NodeSyncStatus) {
	dir, _, _, _, syncStatePath, _ := nodeDaemonPaths()
	_ = os.MkdirAll(dir, 0o755)
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(syncStatePath, data, 0o600)
}

func readLocalNodeSyncState() (core.NodeSyncStatus, bool) {
	_, _, _, _, syncStatePath, _ := nodeDaemonPaths()
	raw, err := os.ReadFile(syncStatePath)
	if err != nil {
		return core.NodeSyncStatus{}, false
	}
	var st core.NodeSyncStatus
	if json.Unmarshal(raw, &st) != nil {
		return core.NodeSyncStatus{}, false
	}
	return st, true
}

func rotateLogIfLarge(logPath string) {
	info, err := os.Stat(logPath)
	if err != nil || info.Size() < maxNodeDaemonLogBytes {
		return
	}
	_ = os.Rename(logPath, logPath+".1")
}

func stopExistingNodeDaemon(quiet bool) bool {
	pid, running := isNodeDaemonRunning()
	_, pidPath, _, _, _, _ := nodeDaemonPaths()
	if !running {
		_ = os.Remove(pidPath)
		return false
	}
	if !quiet {
		fmt.Printf("正在停止已运行的 Axon 节点守护进程 (PID %d)...\n", pid)
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !isPIDAlive(pid) || !isDaemonLockHeld() {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if isPIDAlive(pid) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		time.Sleep(150 * time.Millisecond)
	}
	_ = os.Remove(pidPath)
	return true
}

func stripDaemonFlags(rawArgs []string) []string {
	out := make([]string, 0, len(rawArgs))
	for _, a := range rawArgs {
		switch a {
		case "-d", "--daemon", "-d=true", "--daemon=true", "-d=false", "--daemon=false",
			"-f", "--foreground", "-f=true", "--foreground=true", "-f=false", "--foreground=false",
			"--install", "--install=true", "--install=false":
			continue
		default:
			out = append(out, a)
		}
	}
	return out
}

func launchNodeJoinDaemon(rawArgs []string, nodeID, name, serverURL string) {
	dir, _, _, logPath, _, _ := nodeDaemonPaths()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fatalf("create ~/.axon dir: %v", err)
	}

	stopExistingNodeDaemon(false)
	rotateLogIfLarge(logPath)

	exe, err := os.Executable()
	if err != nil {
		fatalf("resolve executable path: %v", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}

	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fatalf("open node daemon log %s: %v", logPath, err)
	}
	_, _ = fmt.Fprintf(logFile, "\n===== axon node join daemon started at %s (node=%s server=%s) =====\n",
		time.Now().Format(time.RFC3339), nodeID, serverURL)

	devNull, err := os.OpenFile(os.DevNull, os.O_RDONLY, 0)
	if err != nil {
		_ = logFile.Close()
		fatalf("open %s: %v", os.DevNull, err)
	}

	gen := strconv.FormatInt(time.Now().UnixNano(), 10)
	childArgs := append([]string{"node", "join"}, stripDaemonFlags(rawArgs)...)
	cmd := exec.Command(exe, childArgs...)
	cmd.Stdin = devNull
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = append(os.Environ(),
		"AXON_NODE_DAEMON_CHILD=1",
		"AXON_NODE_DAEMON_GEN="+gen,
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = devNull.Close()
		_ = logFile.Close()
		fatalf("start background node daemon: %v", err)
	}
	pid := cmd.Process.Pid
	_ = devNull.Close()
	_ = logFile.Close()

	// Real readiness handshake: poll Wait4(WNOHANG) so crashed children are reaped and caught
	// immediately (never fooled by zombie PIDs), and return as soon as the tunnel connects!
	deadline := time.Now().Add(6 * time.Second)
	var readyMeta nodeDaemonMeta
	connected := false
	for time.Now().Before(deadline) {
		var ws syscall.WaitStatus
		wpid, _ := syscall.Wait4(pid, &ws, syscall.WNOHANG, nil)
		if wpid == pid {
			fmt.Fprintf(os.Stderr, "❌ 节点守护进程启动失败并已退出 (exit=%d)，最近日志 (%s):\n", ws.ExitStatus(), logPath)
			printTailLines(logPath, 20)
			os.Exit(1)
		}
		if meta, ok := readNodeDaemonMeta(); ok && meta.Generation == gen && meta.PID == pid {
			readyMeta = meta
			switch meta.TunnelState {
			case "connected":
				connected = true
			case "auth_failed", "error":
				_ = syscall.Kill(pid, syscall.SIGTERM)
				_, _ = syscall.Wait4(pid, &ws, 0, nil)
				fmt.Fprintf(os.Stderr, "❌ 节点接入被主控拒绝: %s\n", meta.LastError)
				os.Exit(1)
			}
			if connected {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Detach cleanly from the child process so parent exit never touches it.
	_ = cmd.Process.Release()

	if connected {
		fmt.Printf("✅ Axon 节点已接入主控并在后台守护运行 (PID %d)\n", pid)
		if len(readyMeta.Workers) > 0 {
			fmt.Printf("   本机引擎 : %s\n", strings.Join(readyMeta.Workers, ", "))
		}
	} else {
		fmt.Printf("⚠️ Axon 节点守护进程已在后台启动 (PID %d)，正在持续重连主控...\n", pid)
		if readyMeta.LastError != "" {
			fmt.Printf("   当前状态 : %s\n", readyMeta.LastError)
		}
	}
	fmt.Printf("   节点 ID  : %s (%s)\n", nodeID, name)
	fmt.Printf("   主控地址 : %s\n", serverURL)
	fmt.Printf("   日志文件 : %s\n\n", logPath)
	fmt.Println("常用管理命令：")
	fmt.Println("  axon node status    查看隧道与历史会话同步实时进度")
	fmt.Println("  axon node logs -f   实时跟踪节点与同步日志")
	fmt.Println("  axon node restart   快速重启后台守护进程")
	fmt.Println("  axon node stop      停止后台节点进程")
}

func runNodeRestart() {
	meta, ok := readNodeDaemonMeta()
	if !ok || len(meta.Args) == 0 {
		fatalf("未找到历史节点启动参数，请重新执行 `axon node join --server ... --token ...`")
	}
	launchNodeJoinDaemon(meta.Args, meta.NodeID, meta.Name, meta.ServerURL)
}

func runNodeStatus() {
	pid, alive := isNodeDaemonRunning()
	meta, hasMeta := readNodeDaemonMeta()
	_, _, _, logPath, _, _ := nodeDaemonPaths()

	if alive {
		uptime := ""
		if hasMeta && !meta.StartedAt.IsZero() {
			uptime = fmt.Sprintf("，已运行 %s", time.Since(meta.StartedAt).Round(time.Second))
		}
		fmt.Printf("● Axon 节点守护进程: 运行中 (PID %d%s)\n", pid, uptime)
	} else {
		fmt.Println("○ Axon 节点守护进程: 未运行（运行 `axon node join --server ... --token ...` 即可后台启动）")
	}
	if hasMeta {
		fmt.Printf("  节点名称 : %s (%s)\n", meta.Name, meta.NodeID)
		fmt.Printf("  主控地址 : %s\n", meta.ServerURL)
		if meta.TunnelState != "" {
			stateLabel := meta.TunnelState
			switch meta.TunnelState {
			case "connected":
				stateLabel = "✅ yamux 隧道在线"
			case "connecting":
				stateLabel = "⏳ 正在连接主控..."
			case "reconnecting":
				stateLabel = "🔄 断线重连中"
			case "auth_failed":
				stateLabel = "❌ 令牌鉴权失败"
			case "stopped":
				stateLabel = "○ 已停止"
			}
			if meta.LastError != "" && meta.TunnelState != "connected" {
				stateLabel += " (" + meta.LastError + ")"
			}
			fmt.Printf("  隧道状态 : %s\n", stateLabel)
		}
		if len(meta.Workers) > 0 {
			fmt.Printf("  本机引擎 : %s\n", strings.Join(meta.Workers, ", "))
		}
		fmt.Printf("  日志文件 : %s\n", meta.LogPath)
	} else {
		fmt.Printf("  日志文件 : %s\n", logPath)
	}

	if st, ok := readLocalNodeSyncState(); ok {
		fmt.Println("\n历史会话同步状态：")
		switch st.Phase {
		case "scanning":
			fmt.Printf("  当前阶段 : 🔍 正在扫描本机历史会话...\n")
		case "uploading":
			pct := 0
			if st.TotalDelta > 0 {
				pct = (st.Uploaded + st.Failed) * 100 / st.TotalDelta
				if pct > 100 {
					pct = 100
				}
			}
			fmt.Printf("  当前阶段 : ⏳ 上传中 %d/%d (%d%%) · 批次 %d/%d (%s)\n",
				st.Uploaded, st.TotalDelta, pct, st.CurrentBatch, st.TotalBatches, st.CurrentAdapter)
		case "error":
			fmt.Printf("  当前阶段 : ⚠️ 异常 (%s)\n", st.LastError)
		default:
			fmt.Printf("  当前阶段 : ✅ 已同步（空闲监听中）\n")
		}
		fmt.Printf("  统计明细 : 本机共 %d 条 · 本轮上传 %d · 已索引 %d · 无变化跳过 %d · 失败 %d\n",
			st.Scanned, st.Uploaded, st.Indexed, st.Unchanged, st.Failed)
		if len(st.ByAdapter) > 0 {
			var parts []string
			for _, k := range []string{"codex", "agy", "claude", "pi", "deepseek"} {
				if cnt := st.ByAdapter[k]; cnt > 0 {
					parts = append(parts, fmt.Sprintf("%s=%d", k, cnt))
				}
			}
			if len(parts) > 0 {
				fmt.Printf("  引擎分布 : %s\n", strings.Join(parts, ", "))
			}
		}
		if !st.UpdatedAt.IsZero() {
			fmt.Printf("  最近更新 : %s\n", st.UpdatedAt.Local().Format("2006-01-02 15:04:05"))
		}
	}
}

func runNodeStop() {
	if stopExistingNodeDaemon(false) {
		fmt.Println("✅ Axon 节点守护进程已停止")
	} else {
		fmt.Println("当前没有运行中的 Axon 节点守护进程")
	}
}

func runNodeLogs(args []string) {
	fs := flag.NewFlagSet("node logs", flag.ExitOnError)
	follow := fs.Bool("f", false, "Follow log output in real time")
	lines := fs.Int("n", 60, "Number of trailing log lines to show")
	_ = fs.Parse(args)

	_, _, _, logPath, _, _ := nodeDaemonPaths()
	if _, err := os.Stat(logPath); err != nil {
		fmt.Printf("暂无节点日志（文件不存在: %s）\n", logPath)
		return
	}
	printTailLines(logPath, *lines)
	if !*follow {
		return
	}
	f, err := os.Open(logPath)
	if err != nil {
		fatalf("open log: %v", err)
	}
	defer f.Close()
	_, _ = f.Seek(0, io.SeekEnd)
	reader := bufio.NewReader(f)
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			fmt.Print(line)
		}
		if err != nil {
			time.Sleep(300 * time.Millisecond)
		}
	}
}

func printTailLines(path string, n int) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	all := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if n > 0 && len(all) > n {
		all = all[len(all)-n:]
	}
	for _, l := range all {
		fmt.Println(l)
	}
}

// installNodeService registers a native OS background service (macOS LaunchAgent / Linux systemd --user)
// so the Axon node daemon automatically restarts on crash and starts on login.
func installNodeService(rawArgs []string, nodeID, name, serverURL string) {
	exe, err := os.Executable()
	if err != nil {
		fatalf("resolve executable path: %v", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}
	stopExistingNodeDaemon(true)
	_, _, _, logPath, _, _ := nodeDaemonPaths()
	cleanArgs := append([]string{"node", "join"}, stripDaemonFlags(rawArgs)...)

	switch runtime.GOOS {
	case "darwin":
		home, _ := os.UserHomeDir()
		plistDir := filepath.Join(home, "Library", "LaunchAgents")
		if err := os.MkdirAll(plistDir, 0o755); err != nil {
			fatalf("create LaunchAgents dir: %v", err)
		}
		plistPath := filepath.Join(plistDir, launchAgentLabel+".plist")
		var argLines strings.Builder
		argLines.WriteString(fmt.Sprintf("    <string>%s</string>\n", xmlEscape(exe)))
		for _, a := range cleanArgs {
			argLines.WriteString(fmt.Sprintf("    <string>%s</string>\n", xmlEscape(a)))
		}
		pathEnv := os.Getenv("PATH")
		plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
%s  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>AXON_NODE_DAEMON_CHILD</key>
    <string>1</string>
    <key>PATH</key>
    <string>%s</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, launchAgentLabel, argLines.String(), xmlEscape(pathEnv), xmlEscape(logPath), xmlEscape(logPath))
		if err := os.WriteFile(plistPath, []byte(plist), 0o600); err != nil {
			fatalf("write LaunchAgent plist: %v", err)
		}
		uid := strconv.Itoa(os.Getuid())
		_ = exec.Command("launchctl", "bootout", "gui/"+uid, plistPath).Run()
		if out, err := exec.Command("launchctl", "bootstrap", "gui/"+uid, plistPath).CombinedOutput(); err != nil {
			fatalf("launchctl bootstrap failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		fmt.Printf("✅ 已注册 macOS LaunchAgent 常驻服务（开机自启 + 崩溃自动拉起）\n")
		fmt.Printf("   服务配置 : %s\n", plistPath)
		fmt.Printf("   节点名称 : %s (%s)\n", name, nodeID)
		fmt.Printf("   主控地址 : %s\n", serverURL)
		fmt.Printf("   日志文件 : %s\n", logPath)
		fmt.Printf("   卸载命令 : axon node uninstall\n")

	default:
		// Linux / fallback: launch as standard background daemon.
		fmt.Println("当前系统暂使用标准后台守护进程启动（Linux 可自行配置 systemd --user）...")
		launchNodeJoinDaemon(rawArgs, nodeID, name, serverURL)
	}
}

func runNodeUninstall() {
	if runtime.GOOS == "darwin" {
		home, _ := os.UserHomeDir()
		plistPath := filepath.Join(home, "Library", "LaunchAgents", launchAgentLabel+".plist")
		uid := strconv.Itoa(os.Getuid())
		_ = exec.Command("launchctl", "bootout", "gui/"+uid, plistPath).Run()
		if err := os.Remove(plistPath); err == nil {
			fmt.Printf("✅ 已卸载 macOS LaunchAgent (%s)\n", plistPath)
		}
	}
	stopExistingNodeDaemon(false)
}

func xmlEscape(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&apos;",
	)
	return r.Replace(s)
}
