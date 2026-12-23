package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResolveBinaryAndNewDriverByName(t *testing.T) {
	// ResolveBinary finds a newly created executable inside ~/.local/bin even when not in PATH.
	fakeHome := t.TempDir()
	localBin := filepath.Join(fakeHome, ".local", "bin")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(localBin, "axon_test_cli_bin")
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	nonExec := filepath.Join(localBin, "axon_test_nonexec")
	if err := os.WriteFile(nonExec, []byte("plain"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", fakeHome)
	t.Setenv("PATH", "/nonexistent_axon_test_dir")

	got, ok := ResolveBinary("axon_test_cli_bin")
	if !ok || got != binPath {
		t.Fatalf("expected ResolveBinary to find %q, got (%q, %v)", binPath, got, ok)
	}
	if _, ok := ResolveBinary("axon_test_nonexec"); ok {
		t.Fatalf("expected non-executable file not to resolve")
	}
	if _, ok := ResolveBinary("definitely_missing_binary_xyz"); ok {
		t.Fatalf("expected missing binary not to resolve")
	}

	// ResolveBinary scans ~/.nvm/versions/node/*/bin (newest semver first) when not in PATH.
	nvmOld := filepath.Join(fakeHome, ".nvm", "versions", "node", "v18.19.0", "bin")
	nvmNew := filepath.Join(fakeHome, ".nvm", "versions", "node", "v22.21.1", "bin")
	if err := os.MkdirAll(nvmOld, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(nvmNew, 0o755); err != nil {
		t.Fatal(err)
	}
	oldPi := filepath.Join(nvmOld, "axon_nvm_pi_test")
	newPi := filepath.Join(nvmNew, "axon_nvm_pi_test")
	if err := os.WriteFile(oldPi, []byte("#!/bin/sh\necho old\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newPi, []byte("#!/bin/sh\necho new\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	gotNvm, okNvm := ResolveBinary("axon_nvm_pi_test")
	if !okNvm || gotNvm != newPi {
		t.Fatalf("expected ResolveBinary to prefer newest nvm bin %q, got (%q, %v)", newPi, gotNvm, okNvm)
	}

	// Verify buildCommandEnv prepends resolved binary dir to PATH so `#!/usr/bin/env <sibling>` works
	// even when daemon PATH does not include nvm.
	fakeInterp := filepath.Join(nvmNew, "axon_fake_node_interp")
	if err := os.WriteFile(fakeInterp, []byte("#!/bin/sh\necho '{\"type\":\"message_end\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"ok_from_nvm_node\"}]}}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	shebangCli := filepath.Join(nvmNew, "axon_shebang_pi")
	if err := os.WriteFile(shebangCli, []byte("#!/usr/bin/env axon_fake_node_interp\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	out, err := runEphemeralSpec(context.Background(), &PiDriver{Binary: shebangCli}, TurnSpec{
		Command: shebangCli,
		Workdir: fakeHome,
	})
	if err != nil || strings.TrimSpace(out) != "ok_from_nvm_node" {
		t.Fatalf("expected shebang script to find sibling interpreter via buildCommandEnv, got out=%q err=%v", out, err)
	}

	cases := map[string]string{
		"pi":       "pi",
		"codex":    "codex",
		"gemini":   "gemini",
		"agy":      "agy",
		"claude":   "claude",
		"deepseek": "deepseek",
		"dsh":      "deepseek",
	}
	for in, want := range cases {
		drv, err := NewDriverByName(in)
		if err != nil {
			t.Fatalf("NewDriverByName(%q) error: %v", in, err)
		}
		if drv.Name() != want {
			t.Fatalf("NewDriverByName(%q).Name() = %q, want %q", in, drv.Name(), want)
		}
	}
	if _, err := NewDriverByName("unknown-engine"); err == nil {
		t.Fatalf("expected error for unsupported adapter")
	}
}

func TestBuildEphemeralSpecFlagsAndEnv(t *testing.T) {
	// Pi: --no-session, --no-tools, --system-prompt, --model, --thinking
	piSpec := buildEphemeralSpec(&PiDriver{Binary: "pi"}, "deepseek/deepseek-chat", "low", "SYS", "USER")
	piArgs := strings.Join(piSpec.Args, " ")
	for _, want := range []string{"--mode json", "--no-session", "--no-tools", "--thinking low", "--system-prompt SYS", "--model deepseek/deepseek-chat", "-p -- USER"} {
		if !strings.Contains(piArgs, want) {
			t.Fatalf("pi spec missing %q in %v", want, piSpec.Args)
		}
	}

	// Codex: thinking="off" normalized to "low", prompt via stdin
	cxSpec := buildEphemeralSpec(&CodexDriver{Binary: "codex"}, "gpt-5.4", "off", "SYS", "USER")
	cxArgs := strings.Join(cxSpec.Args, " ")
	if !strings.Contains(cxArgs, `model_reasoning_effort="low"`) || !strings.Contains(cxArgs, "-m gpt-5.4") {
		t.Fatalf("unexpected codex ephemeral args: %v", cxSpec.Args)
	}
	if cxSpec.Stdin != "SYS\n\nUSER" {
		t.Fatalf("unexpected codex stdin: %q", cxSpec.Stdin)
	}

	// Gemini: --output-format stream-json --yolo --model <m> -p <prompt>
	gemSpec := buildEphemeralSpec(&GeminiDriver{Binary: "gemini"}, "gemini-2.5-pro", "high", "SYS", "USER")
	gemArgs := strings.Join(gemSpec.Args, " ")
	if !strings.Contains(gemArgs, "--output-format stream-json") || !strings.Contains(gemArgs, "--yolo") || !strings.Contains(gemArgs, "--model gemini-2.5-pro") || !strings.Contains(gemArgs, "-p SYS\n\nUSER") {
		t.Fatalf("unexpected gemini ephemeral args: %v", gemSpec.Args)
	}

	// Claude: --no-session-persistence
	clSpec := buildEphemeralSpec(&ClaudeDriver{Binary: "claude"}, "sonnet", "high", "SYS", "USER")
	clArgs := strings.Join(clSpec.Args, " ")
	if !strings.Contains(clArgs, "--no-session-persistence") || !strings.Contains(clArgs, "--model sonnet") {
		t.Fatalf("unexpected claude ephemeral args: %v", clSpec.Args)
	}

	// Agy: --output-format stream-json --dangerously-skip-permissions --model=<m> -p=<prompt>
	agySpec := buildEphemeralSpec(&AgyDriver{Binary: "agy"}, "gemini-2.5-pro", "high", "SYS", "USER")
	agyArgs := strings.Join(agySpec.Args, " ")
	if !strings.Contains(agyArgs, "--model=gemini-2.5-pro") || !strings.Contains(agyArgs, "-p=SYS\n\nUSER") {
		t.Fatalf("unexpected agy ephemeral args: %v", agySpec.Args)
	}

	// DeepSeek (dsh): --profile headless --json - with stdin
	dshSpec := buildEphemeralSpec(&DSHDriver{Binary: "dsh"}, "deepseek-chat", "low", "SYS", "USER")
	dshArgs := strings.Join(dshSpec.Args, " ")
	if !strings.Contains(dshArgs, "--profile headless --json -") || dshSpec.Stdin != "SYS\n\nUSER" {
		t.Fatalf("unexpected dsh ephemeral spec: %+v", dshSpec)
	}
}

func TestRunEphemeralSpecExtractsDriverJSONLAndDrainsLargeStderr(t *testing.T) {
	// Simulate a Gemini run that writes >128 KiB to stderr (must not deadlock) and emits stream-json.
	script := `dd if=/dev/zero bs=4096 count=40 2>/dev/null | tr '\0' 'e' >&2
printf '%s\n' '{"type":"message","role":"assistant","content":"{\"title\":\"A\"}"}'
printf '%s\n' '{"type":"result","status":"success"}'`
	got, err := runEphemeralSpec(context.Background(), &GeminiDriver{Binary: "gemini"}, TurnSpec{
		Command: "/bin/sh",
		Args:    []string{"-c", script},
	})
	if err != nil {
		t.Fatalf("runEphemeralSpec error: %v", err)
	}
	if got != `{"title":"A"}` {
		t.Fatalf("expected exact final text without duplication, got %q", got)
	}
}

func TestRunEphemeralSpecKillsProcessGroupOnCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := runEphemeralSpec(ctx, &CodexDriver{Binary: "codex"}, TurnSpec{
		Command: "/bin/sh",
		Args:    []string{"-c", "sleep 30 & wait"},
	})
	if err == nil {
		t.Fatalf("expected timeout error")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("process group kill took too long: %v", elapsed)
	}
}

func TestRunEphemeralSpecRejectsPartialStdoutOnFailureOrTimeout(t *testing.T) {
	// 1. Non-zero exit after emitting partial stdout delta MUST return an error, not truncated text.
	_, err := runEphemeralSpec(context.Background(), &GeminiDriver{Binary: "gemini"}, TurnSpec{
		Command: "/bin/sh",
		Args:    []string{"-c", `printf '%s\n' '{"type":"message","role":"assistant","content":"partial truncated"}'; echo "boom" >&2; exit 1`},
	})
	if err == nil {
		t.Fatalf("expected error when CLI exits non-zero after partial stdout")
	}

	// 2. Timeout after emitting partial stdout delta MUST return context deadline error, not partial text.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err = runEphemeralSpec(ctx, &GeminiDriver{Binary: "gemini"}, TurnSpec{
		Command: "/bin/sh",
		Args:    []string{"-c", `printf '%s\n' '{"type":"message","role":"assistant","content":"partial before timeout"}'; sleep 30`},
	})
	if err == nil {
		t.Fatalf("expected timeout error even when partial stdout was emitted")
	}
}
