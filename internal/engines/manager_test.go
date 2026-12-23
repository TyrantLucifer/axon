package engines

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/TyrantLucifer/axon/internal/worker"
)

type fakeWorkerHost struct {
	mu      sync.Mutex
	workers map[string]worker.WorkerAdapter
	defName string
	running map[string]int
}

func newFakeHost() *fakeWorkerHost {
	return &fakeWorkerHost{
		workers: make(map[string]worker.WorkerAdapter),
		running: make(map[string]int),
	}
}

func (f *fakeWorkerHost) RegisterWorker(a worker.WorkerAdapter) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.workers[a.Name()] = a
}

func (f *fakeWorkerHost) UnregisterWorker(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.workers, name)
}

func (f *fakeWorkerHost) HasWorker(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.workers[name]
	return ok
}

func (f *fakeWorkerHost) DefaultWorkerName() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.defName
}

func (f *fakeWorkerHost) SetDefaultWorker(name string, _ bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.defName = name
}

func (f *fakeWorkerHost) RunningSessionsForWorker(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running[name]
}

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.3.0-rc.1", "0.2.1-rc.2", 1},
		{"0.3.0", "0.3.0-rc.1", 1},
		{"0.3.0-rc.2", "0.3.0-rc.1", 1},
		{"0.3.0-rc.10", "0.3.0-rc.2", 1},
		{"0.177.4", "0.177.4", 0},
		{"v1.10.0", "1.9.9", 1},
		{"1.5.29", "1.5.30", -1},
	}
	for _, tc := range cases {
		got := CompareSemver(tc.a, tc.b)
		if got != tc.want {
			t.Errorf("CompareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestExtractSemver(t *testing.T) {
	if got := ExtractSemver("codex-cli 0.177.4\n"); got != "0.177.4" {
		t.Fatalf("got %q", got)
	}
	if got := ExtractSemver("0.2.1-rc.2\n"); got != "0.2.1-rc.2" {
		t.Fatalf("got %q", got)
	}
	if got := ExtractSemver("2.1.346 (Claude Code)"); got != "2.1.346" {
		t.Fatalf("got %q", got)
	}
}

func TestScanToggleUpgradeAndRunningGuard(t *testing.T) {
	host := newFakeHost()
	dataDir := t.TempDir()
	mgr := NewManager(host, t.TempDir(), dataDir)

	dshVer := "0.2.1-rc.2"
	installedBins := map[string]string{
		"npm":    "/usr/bin/npm",
		"pi":     "/usr/bin/pi",
		"codex":  "/usr/bin/codex",
		"gemini": "/usr/bin/gemini",
		"agy":    "/usr/bin/agy",
		"dsh":    "/usr/bin/dsh",
	}

	mgr.lookPath = func(file string, _ string) (string, error) {
		if p, ok := installedBins[file]; ok {
			return p, nil
		}
		return "", fmt.Errorf("not found")
	}
	mgr.runCmd = func(_ context.Context, _ []string, name string, args ...string) ([]byte, error) {
		switch name {
		case "/usr/bin/pi":
			return []byte("1.10.0\n"), nil
		case "/usr/bin/codex":
			return []byte("codex-cli 0.177.4\n"), nil
		case "/usr/bin/gemini":
			return []byte("0.20.0\n"), nil
		case "/usr/bin/agy":
			return []byte("1.5.29\n"), nil
		case "/usr/bin/dsh":
			return []byte(dshVer + "\n"), nil
		case "/usr/bin/npm":
			if len(args) >= 3 && args[0] == "config" {
				return []byte("https://registry.npmjs.org\n"), nil
			}
			if len(args) >= 3 && args[0] == "view" {
				switch args[1] {
				case "@earendil-works/pi-coding-agent":
					return []byte("1.10.0\n"), nil
				case "@openai/codex":
					return []byte("0.177.4\n"), nil
				case "@google/gemini-cli":
					return []byte("0.20.0\n"), nil
				case "@deepseek-ai/dsh":
					return []byte("0.3.0-rc.1\n"), nil
				case "@anthropic-ai/claude-code":
					return []byte("2.1.346\n"), nil
				}
			}
			if len(args) >= 3 && args[0] == "install" && strings.Contains(args[2], "@deepseek-ai/dsh") {
				dshVer = "0.3.0-rc.1"
				return []byte("changed 1 package in 2s\n"), nil
			}
		}
		return nil, fmt.Errorf("unexpected cmd: %s %v", name, args)
	}

	ov := mgr.Scan(context.Background(), true)
	if len(ov.Engines) != 6 {
		t.Fatalf("expected 6 engine specs, got %d", len(ov.Engines))
	}
	if ov.InstalledCount != 5 || ov.MountedCount != 5 {
		t.Fatalf("expected 5 installed & mounted, got installed=%d mounted=%d", ov.InstalledCount, ov.MountedCount)
	}
	if ov.UpdatesAvailable != 1 {
		t.Fatalf("expected 1 update available (deepseek), got %d", ov.UpdatesAvailable)
	}
	if ov.Registry != "https://registry.npmjs.org" {
		t.Fatalf("expected registry npmjs, got %q", ov.Registry)
	}
	if host.HasWorker("claude") {
		t.Fatalf("claude is not installed and must not be mounted")
	}
	if !host.HasWorker("gemini") || !host.HasWorker("agy") || !host.HasWorker("deepseek") {
		t.Fatalf("gemini, agy, and deepseek should be mounted")
	}

	// Toggle deepseek off -> dynamically unmounted.
	ov, err := mgr.ToggleManaged("deepseek", false)
	if err != nil {
		t.Fatalf("toggle off: %v", err)
	}
	if host.HasWorker("deepseek") {
		t.Fatalf("deepseek should be unmounted after toggle off")
	}
	if ov.MountedCount != 4 {
		t.Fatalf("expected 4 mounted, got %d", ov.MountedCount)
	}
	// Toggle back on.
	if _, err := mgr.ToggleManaged("deepseek", true); err != nil {
		t.Fatalf("toggle on: %v", err)
	}

	// Active running session must block upgrade.
	host.running["deepseek"] = 1
	if _, _, err := mgr.Upgrade(context.Background(), "deepseek"); err == nil || !strings.Contains(err.Error(), "正在运行") {
		t.Fatalf("expected active-session guard error, got: %v", err)
	}
	host.running["deepseek"] = 0

	// Upgrade deepseek -> succeeds and clears update_available.
	res, ov, err := mgr.Upgrade(context.Background(), "deepseek")
	if err != nil {
		t.Fatalf("upgrade deepseek: %v", err)
	}
	if res.Status != "upgraded" || res.PreviousVersion != "0.2.1-rc.2" || res.CurrentVersion != "0.3.0-rc.1" {
		t.Fatalf("unexpected upgrade result: %+v", res)
	}
	if ov.UpdatesAvailable != 0 {
		t.Fatalf("expected 0 updates remaining, got %d", ov.UpdatesAvailable)
	}
}

func TestScanPreservesLiveAdapterWhenBinaryUnchanged(t *testing.T) {
	host := newFakeHost()
	mgr := NewManager(host, t.TempDir(), t.TempDir())

	geminiVer := "1.6.0"
	mgr.lookPath = func(file string, _ string) (string, error) {
		if file == "gemini" {
			return "/usr/bin/gemini", nil
		}
		return "", fmt.Errorf("not found")
	}
	mgr.runCmd = func(_ context.Context, _ []string, name string, _ ...string) ([]byte, error) {
		if name == "/usr/bin/gemini" {
			return []byte(geminiVer + "\n"), nil
		}
		return nil, fmt.Errorf("unexpected cmd: %s", name)
	}

	mgr.Scan(context.Background(), false)
	first := host.workers["gemini"]
	if first == nil {
		t.Fatalf("expected gemini worker mounted on initial scan")
	}

	// Second scan with unchanged binary/version must preserve the exact same live adapter
	// instance so shared persistent ACP/app-server daemons are never torn down every 30m.
	mgr.Scan(context.Background(), false)
	second := host.workers["gemini"]
	if second != first {
		t.Fatalf("expected unchanged scan to preserve live adapter identity, got replacement %p != %p", second, first)
	}

	// When installed version genuinely changes (e.g. after CLI upgrade), a new adapter MUST be mounted.
	geminiVer = "1.7.0"
	mgr.Scan(context.Background(), false)
	third := host.workers["gemini"]
	if third == first {
		t.Fatalf("expected upgraded binary version to replace adapter instance")
	}
}
