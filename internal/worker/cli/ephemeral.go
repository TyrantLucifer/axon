package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

const (
	defaultEphemeralTimeout  = 75 * time.Second
	maxEphemeralStdoutBytes  = 4 * 1024 * 1024 // 4 MiB
	maxEphemeralStderrBytes  = 16 * 1024       // 16 KiB
	maxEphemeralScannerBytes = 2 * 1024 * 1024 // 2 MiB per JSONL line
)

// ResolveBinary locates an executable in $PATH or standard user/nvm/bun/homebrew install directories
// so background daemons and LaunchAgents reliably find CLIs like claude, codex, pi, gemini, agy, dsh.
func ResolveBinary(name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", false
	}
	if p, err := exec.LookPath(name); err == nil && p != "" {
		return p, true
	}
	home, _ := os.UserHomeDir()
	var extraDirs []string
	if home != "" {
		extraDirs = append(extraDirs,
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, ".npm-global", "bin"),
			filepath.Join(home, ".bun", "bin"),
			filepath.Join(home, ".volta", "bin"),
		)
		// Scan nvm / fnm Node version bins (newest version first) because non-interactive
		// background daemons do not load shell rc nvm/fnm PATH hooks.
		if envNvm := strings.TrimSpace(os.Getenv("NVM_DIR")); envNvm != "" && envNvm != filepath.Join(home, ".nvm") {
			extraDirs = append(extraDirs, collectVersionedNodeBins(filepath.Join(envNvm, "versions", "node"), "bin")...)
		}
		extraDirs = append(extraDirs, collectVersionedNodeBins(filepath.Join(home, ".nvm", "versions", "node"), "bin")...)

		var fnmRoots []string
		if envFnm := strings.TrimSpace(os.Getenv("FNM_DIR")); envFnm != "" {
			fnmRoots = append(fnmRoots, envFnm)
		}
		if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
			fnmRoots = append(fnmRoots, filepath.Join(xdg, "fnm"))
		} else {
			fnmRoots = append(fnmRoots, filepath.Join(home, ".local", "share", "fnm"))
		}
		fnmRoots = append(fnmRoots, filepath.Join(home, ".fnm"))
		for _, fnmRoot := range fnmRoots {
			extraDirs = append(extraDirs, collectVersionedNodeBins(filepath.Join(fnmRoot, "node-versions"), filepath.Join("installation", "bin"))...)
		}
	}
	extraDirs = append(extraDirs,
		"/opt/homebrew/bin",
		"/usr/local/bin",
	)
	for _, d := range extraDirs {
		cand := filepath.Join(d, name)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return cand, true
		}
	}
	return "", false
}

func collectVersionedNodeBins(root, subPath string) []string {
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) == 0 {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Slice(names, func(i, j int) bool {
		return compareVersionDesc(names[i], names[j])
	})
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, filepath.Join(root, n, subPath))
	}
	return out
}

func compareVersionDesc(a, b string) bool {
	pa := parseNumericVersion(a)
	pb := parseNumericVersion(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return a > b
}

func parseNumericVersion(v string) [3]int {
	var out [3]int
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	parts := strings.Split(v, ".")
	for i := 0; i < len(parts) && i < 3; i++ {
		n := 0
		for j := 0; j < len(parts[i]); j++ {
			c := parts[i][j]
			if c < '0' || c > '9' {
				break
			}
			n = n*10 + int(c-'0')
		}
		out[i] = n
	}
	return out
}

// buildCommandEnv constructs cmd.Env with extra env slices and ensures that when command is a
// resolved binary path (e.g. ~/.nvm/versions/node/v22.21.1/bin/pi), its directory is prepended
// to PATH so `#!/usr/bin/env node` shebangs resolve the matching sibling interpreter under headless daemons.
func buildCommandEnv(command string, extraSlices ...[]string) []string {
	hasExtra := false
	for _, s := range extraSlices {
		if len(s) > 0 {
			hasExtra = true
			break
		}
	}
	cmdDir := ""
	if strings.ContainsRune(command, os.PathSeparator) {
		if d := filepath.Dir(command); d != "" && d != "." {
			cmdDir = d
		}
	}
	if !hasExtra && cmdDir == "" {
		return nil
	}
	env := append([]string(nil), os.Environ()...)
	for _, s := range extraSlices {
		env = append(env, s...)
	}
	if cmdDir == "" {
		return env
	}
	sep := string(os.PathListSeparator)
	pathIdx := -1
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], "PATH=") {
			pathIdx = i
			break
		}
	}
	if pathIdx >= 0 {
		cur := strings.TrimPrefix(env[pathIdx], "PATH=")
		if cur == "" {
			env[pathIdx] = "PATH=" + cmdDir
		} else if cur != cmdDir && !strings.HasPrefix(cur, cmdDir+sep) {
			env[pathIdx] = "PATH=" + cmdDir + sep + cur
		}
	} else {
		env = append(env, "PATH="+cmdDir)
	}
	return env
}

func resolveBinaryOrDefault(names ...string) string {
	for _, n := range names {
		if p, ok := ResolveBinary(n); ok {
			return p
		}
	}
	if len(names) > 0 {
		return names[0]
	}
	return ""
}

// NewDriverByName instantiates the authoritative CLI Driver for a canonical adapter name or alias.
// Supported names: "claude", "codex", "pi", "gemini", "agy", "deepseek" (alias "dsh").
func NewDriverByName(name string) (Driver, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "pi":
		return &PiDriver{Binary: resolveBinaryOrDefault("pi")}, nil
	case "codex":
		return &CodexDriver{Binary: resolveBinaryOrDefault("codex")}, nil
	case "gemini":
		return &GeminiDriver{Binary: resolveBinaryOrDefault("gemini")}, nil
	case "agy":
		return &AgyDriver{Binary: resolveBinaryOrDefault("agy")}, nil
	case "claude":
		return &ClaudeDriver{Binary: resolveBinaryOrDefault("claude")}, nil
	case "deepseek", "dsh":
		return &DSHDriver{Binary: resolveBinaryOrDefault("dsh", "deepseek")}, nil
	default:
		return nil, fmt.Errorf("unsupported worker adapter %q", name)
	}
}

// RunEphemeral executes an isolated, non-persistent one-shot completion using the real CLI driver,
// process-group isolation (Setpgid + SIGKILL), drained stderr, and bounded stdout without polluting
// native session histories.
func RunEphemeral(ctx context.Context, adapterName, model, thinking, sysPrompt, userPrompt string) (string, error) {
	eng := strings.ToLower(strings.TrimSpace(adapterName))
	if eng == "" {
		eng = "pi"
	}
	driver, err := NewDriverByName(eng)
	if err != nil {
		return "", err
	}
	spec := buildEphemeralSpec(driver, strings.TrimSpace(model), strings.TrimSpace(thinking), sysPrompt, userPrompt)
	return runEphemeralSpec(ctx, driver, spec)
}

func combineEphemeralPrompt(sysPrompt, userPrompt string) string {
	sys := strings.TrimSpace(sysPrompt)
	if sys == "" {
		return userPrompt
	}
	return sys + "\n\n" + userPrompt
}

func buildEphemeralSpec(driver Driver, model, thinking, sysPrompt, userPrompt string) TurnSpec {
	if thinking == "" {
		thinking = "off"
	}
	tmpDir := os.TempDir()

	switch d := driver.(type) {
	case *PiDriver:
		args := []string{
			"--mode", "json",
			"--no-session",
			"--no-tools",
			"--no-prompt-templates",
			"--thinking", thinking,
		}
		if strings.TrimSpace(sysPrompt) != "" {
			args = append(args, "--system-prompt", sysPrompt)
		}
		if model != "" {
			args = append(args, "--model", model)
		}
		args = append(args, "-p", "--", userPrompt)
		return TurnSpec{
			Command: d.Binary,
			Args:    args,
			Workdir: tmpDir,
		}

	case *DSHDriver:
		return TurnSpec{
			Command:  d.Binary,
			Args:     []string{"--profile", "headless", "--json", "-"},
			Stdin:    combineEphemeralPrompt(sysPrompt, userPrompt),
			Workdir:  tmpDir,
			ExtraEnv: resolveDSHEnv(),
		}

	case *CodexDriver:
		effort := thinking
		if effort == "" || effort == "off" || effort == "none" || effort == "minimal" {
			effort = "low"
		}
		args := []string{
			"exec", "--json", "--skip-git-repo-check",
			"-c", fmt.Sprintf("model_reasoning_effort=%q", effort),
		}
		if model != "" {
			args = append(args, "-m", model)
		}
		args = append(args, "-")
		return TurnSpec{
			Command: d.Binary,
			Args:    args,
			Stdin:   combineEphemeralPrompt(sysPrompt, userPrompt),
			Workdir: tmpDir,
		}

	case *GeminiDriver:
		args := []string{"--output-format", "stream-json", "--yolo"}
		if model != "" {
			args = append(args, "--model", model)
		}
		args = append(args, "-p", combineEphemeralPrompt(sysPrompt, userPrompt))
		return TurnSpec{
			Command: d.Binary,
			Args:    args,
			Workdir: tmpDir,
		}

	case *AgyDriver:
		args := []string{"--output-format", "stream-json", "--dangerously-skip-permissions"}
		if model != "" {
			args = append(args, "--model="+model)
		}
		// Bind prompt via `-p=<prompt>` so leading dashes or flags are never misparsed.
		args = append(args, "-p="+combineEphemeralPrompt(sysPrompt, userPrompt))
		return TurnSpec{
			Command: d.Binary,
			Args:    args,
			Workdir: tmpDir,
		}

	case *ClaudeDriver:
		args := []string{"-p", "--output-format", "stream-json", "--verbose", "--no-session-persistence"}
		if model != "" {
			args = append(args, "--model", model)
		}
		args = append(args, combineEphemeralPrompt(sysPrompt, userPrompt))
		return TurnSpec{
			Command: d.Binary,
			Args:    args,
			Workdir: tmpDir,
		}

	default:
		return driver.BuildTurn(worker.StartWorkerReq{
			Workdir:       tmpDir,
			Model:         model,
			ThinkingLevel: thinking,
		}, "", combineEphemeralPrompt(sysPrompt, userPrompt))
	}
}

func runEphemeralSpec(ctx context.Context, driver Driver, spec TurnSpec) (string, error) {
	runCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		runCtx, cancel = context.WithTimeout(ctx, defaultEphemeralTimeout)
		defer cancel()
	}

	cmd := exec.CommandContext(runCtx, spec.Command, spec.Args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second

	if spec.Workdir != "" {
		cmd.Dir = spec.Workdir
	} else {
		cmd.Dir = os.TempDir()
	}
	if env := buildCommandEnv(spec.Command, spec.ExtraEnv); env != nil {
		cmd.Env = env
	}
	if spec.Stdin != "" {
		cmd.Stdin = strings.NewReader(spec.Stdin)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("%s stdout pipe: %w", driver.Name(), err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return "", fmt.Errorf("%s stderr pipe: %w", driver.Name(), err)
	}

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("%s start failed: %w", driver.Name(), err)
	}

	var stderrBuf strings.Builder
	var errWg sync.WaitGroup
	errWg.Add(1)
	go func() {
		defer errWg.Done()
		raw, _ := io.ReadAll(io.LimitReader(stderr, maxEphemeralStderrBytes))
		stderrBuf.Write(raw)
		_, _ = io.Copy(io.Discard, stderr)
	}()

	rawStdout, _ := io.ReadAll(io.LimitReader(stdout, maxEphemeralStdoutBytes))
	_, _ = io.Copy(io.Discard, stdout)

	errWg.Wait()
	waitErr := cmd.Wait()

	if runCtx.Err() != nil {
		return "", fmt.Errorf("%s: %w", driver.Name(), runCtx.Err())
	}
	if waitErr != nil {
		errDetail := strings.TrimSpace(stderrBuf.String())
		if errDetail == "" {
			errDetail = waitErr.Error()
		}
		return "", fmt.Errorf("%s: %s", driver.Name(), truncateMsg(errDetail, 180))
	}

	if text := extractEphemeralText(driver, rawStdout); text != "" {
		return text, nil
	}
	return strings.TrimSpace(string(rawStdout)), nil
}

func extractEphemeralText(driver Driver, raw []byte) string {
	var driverDeltas strings.Builder
	var fallbackDeltas strings.Builder
	var finalText string
	var sawJSON bool

	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), maxEphemeralScannerBytes)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if line[0] == '{' {
			sawJSON = true
		}

		// Primary extraction through the authoritative CLI Driver.ParseLine.
		if driver != nil {
			events, _ := driver.ParseLine(line)
			for _, ev := range events {
				if ev.Type != core.EventWorkerDelta {
					continue
				}
				var p struct {
					Delta string `json:"delta"`
				}
				if json.Unmarshal(ev.Payload, &p) == nil && p.Delta != "" {
					driverDeltas.WriteString(p.Delta)
				}
			}
		}

		if line[0] != '{' {
			continue
		}
		var m map[string]any
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		typ, _ := m["type"].(string)
		evName, _ := m["event"].(string)

		// Capture full terminal text for drivers that may emit both incremental deltas and a full final block
		// (e.g. dsh `final.text`, agy `result.response`, claude `result`, pi `message_end`, gemini `message`).
		switch typ {
		case "final":
			if t, _ := m["text"].(string); strings.TrimSpace(t) != "" {
				finalText = t
			}
		case "result":
			isErr, _ := m["is_error"].(bool)
			if !isErr {
				if t, _ := m["result"].(string); strings.TrimSpace(t) != "" {
					finalText = t
				} else if t, _ := m["text"].(string); strings.TrimSpace(t) != "" {
					finalText = t
				}
			}
		case "message_end":
			if txt := extractMessageTextBlocks(m["message"]); txt != "" {
				finalText = txt
			}
		case "message_update":
			if ae, ok := m["assistantMessageEvent"].(map[string]any); ok {
				if ae["type"] == "text_delta" {
					if d, _ := ae["delta"].(string); d != "" {
						fallbackDeltas.WriteString(d)
					}
				}
			}
		}
		if evName == "result" {
			if res, ok := m["result"].(map[string]any); ok {
				if resp, _ := res["response"].(string); strings.TrimSpace(resp) != "" {
					finalText = resp
				}
			}
		}
	}

	// For deepseek, `final.text` is authoritative and avoids duplicating streamed `delta` + `final`.
	if driver != nil && driver.Name() == "deepseek" && strings.TrimSpace(finalText) != "" {
		return strings.TrimSpace(finalText)
	}
	if s := strings.TrimSpace(driverDeltas.String()); s != "" {
		return s
	}
	if s := strings.TrimSpace(finalText); s != "" {
		return s
	}
	if s := strings.TrimSpace(fallbackDeltas.String()); s != "" {
		return s
	}
	if !sawJSON {
		return strings.TrimSpace(string(raw))
	}
	return ""
}

func extractMessageTextBlocks(msg any) string {
	mm, ok := msg.(map[string]any)
	if !ok {
		return ""
	}
	content, ok := mm["content"].([]any)
	if !ok {
		return ""
	}
	var b strings.Builder
	for _, blk := range content {
		bm, ok := blk.(map[string]any)
		if !ok || bm["type"] != "text" {
			continue
		}
		if t, ok := bm["text"].(string); ok {
			b.WriteString(t)
		}
	}
	return b.String()
}
