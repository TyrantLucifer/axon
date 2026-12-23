package upgrade

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func rsiReleaseScriptPath(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatalf("resolve test file path")
	}
	script := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "scripts", "rsi_release.sh"))
	if _, err := os.Stat(script); err != nil {
		t.Fatalf("stat rsi_release.sh at %s: %v", script, err)
	}
	return script
}

func filteredRSIEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "RSI_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"GIT_AUTHOR_NAME=Axon RSI Test",
		"GIT_AUTHOR_EMAIL=rsi-test@example.com",
		"GIT_COMMITTER_NAME=Axon RSI Test",
		"GIT_COMMITTER_EMAIL=rsi-test@example.com",
	)
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = filteredRSIEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func setupRSITestRepo(t *testing.T) (originDir, mainDir string) {
	t.Helper()
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("flock not available in PATH")
	}

	root := t.TempDir()
	originDir = filepath.Join(root, "origin.git")
	mainDir = filepath.Join(root, "main")

	if err := os.MkdirAll(originDir, 0o755); err != nil {
		t.Fatalf("mkdir origin: %v", err)
	}
	runGit(t, originDir, "init", "--bare", "--initial-branch=main")

	if err := os.MkdirAll(mainDir, 0o755); err != nil {
		t.Fatalf("mkdir main: %v", err)
	}
	runGit(t, mainDir, "init", "--initial-branch=main")
	runGit(t, mainDir, "config", "user.name", "Axon RSI Test")
	runGit(t, mainDir, "config", "user.email", "rsi-test@example.com")
	runGit(t, mainDir, "remote", "add", "origin", originDir)

	if err := os.WriteFile(filepath.Join(mainDir, "CHANGELOG.md"), []byte("# Changelog\n\n## [v1.0.0] - 2026-12-17\n\n- Initial v1.0.0\n"), 0o644); err != nil {
		t.Fatalf("write CHANGELOG.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(mainDir, "shared.txt"), []byte("line1=base\nline2=keep\n"), 0o644); err != nil {
		t.Fatalf("write shared.txt: %v", err)
	}
	runGit(t, mainDir, "add", ".")
	runGit(t, mainDir, "commit", "-m", "chore: init v1.0.0")
	runGit(t, mainDir, "tag", "-a", "v1.0.0", "-m", "Release v1.0.0")
	runGit(t, mainDir, "push", "origin", "main", "refs/tags/v1.0.0")
	return originDir, mainDir
}

func addRSIWorktree(t *testing.T, mainDir, branch, fileName, content, commitMsg string) string {
	t.Helper()
	wtDir := filepath.Join(filepath.Dir(mainDir), strings.ReplaceAll(branch, "/", "-"))
	runGit(t, mainDir, "worktree", "add", "-b", branch, wtDir, "main")
	if err := os.WriteFile(filepath.Join(wtDir, fileName), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", fileName, err)
	}
	runGit(t, wtDir, "add", fileName)
	runGit(t, wtDir, "commit", "-m", commitMsg)
	return wtDir
}

func runRSIRelease(script, worktreeDir string, extraArgs ...string) (string, error) {
	args := append([]string{script}, extraArgs...)
	cmd := exec.Command("bash", args...)
	cmd.Dir = worktreeDir
	cmd.Env = filteredRSIEnv()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestRSIReleaseParallelFIFOQueueAndRemotePush(t *testing.T) {
	script := rsiReleaseScriptPath(t)
	originDir, mainDir := setupRSITestRepo(t)

	wtA := addRSIWorktree(t, mainDir, "rsi/task-a", "a.txt", "feature A\n", "feat: add feature A")
	wtB := addRSIWorktree(t, mainDir, "rsi/task-b", "b.txt", "feature B\n", "feat: add feature B")
	wtC := addRSIWorktree(t, mainDir, "rsi/task-c", "c.txt", "feature C\n", "feat: add feature C")

	reverifyMarker := filepath.Join(t.TempDir(), "reverify.log")
	verifyCmd := "printf '%s\\n' \"$(git rev-parse --abbrev-ref HEAD)\" >> " + reverifyMarker

	type res struct {
		name string
		out  string
		err  error
	}
	results := make(chan res, 3)
	var wg sync.WaitGroup

	launch := func(name, wt, summary string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := runRSIRelease(script, wt,
				"--skip-build",
				"--summary", summary,
				"--verify-cmd", verifyCmd,
				"--lock-timeout", "60",
			)
			results <- res{name: name, out: out, err: err}
		}()
	}

	// Launch three parallel RSI releases with slight stagger to exercise FIFO queueing + auto-rebase + re-verify.
	launch("task-a", wtA, "deliver feature A")
	time.Sleep(150 * time.Millisecond)
	launch("task-b", wtB, "deliver feature B")
	time.Sleep(150 * time.Millisecond)
	launch("task-c", wtC, "deliver feature C")

	wg.Wait()
	close(results)

	for r := range results {
		if r.err != nil {
			t.Fatalf("%s failed: %v\nOutput:\n%s", r.name, r.err, r.out)
		}
	}

	// Verify origin received main + all three sequential semver tags v1.0.1, v1.0.2, v1.0.3.
	tags := runGit(t, originDir, "tag", "-l", "v*", "--sort=v:refname")
	for _, want := range []string{"v1.0.0", "v1.0.1", "v1.0.2", "v1.0.3"} {
		if !strings.Contains(tags, want) {
			t.Fatalf("expected tag %s on origin, got:\n%s", want, tags)
		}
	}

	// Verify origin/main contains all three files and cleanly ordered CHANGELOG entries.
	originMainTree := runGit(t, originDir, "ls-tree", "--name-only", "main")
	for _, fname := range []string{"a.txt", "b.txt", "c.txt", "CHANGELOG.md"} {
		if !strings.Contains(originMainTree, fname) {
			t.Fatalf("expected %s on origin main, got:\n%s", fname, originMainTree)
		}
	}
	clBytes, err := os.ReadFile(filepath.Join(mainDir, "CHANGELOG.md"))
	if err != nil {
		t.Fatalf("read CHANGELOG.md: %v", err)
	}
	cl := string(clBytes)
	for _, heading := range []string{"## [v1.0.3]", "## [v1.0.2]", "## [v1.0.1]", "## [v1.0.0]"} {
		if !strings.Contains(cl, heading) {
			t.Fatalf("expected %q in CHANGELOG.md, got:\n%s", heading, cl)
		}
	}
	if strings.Index(cl, "## [v1.0.3]") > strings.Index(cl, "## [v1.0.2]") ||
		strings.Index(cl, "## [v1.0.2]") > strings.Index(cl, "## [v1.0.1]") {
		t.Fatalf("expected CHANGELOG.md headings in descending version order, got:\n%s", cl)
	}

	// Verify the second and third parallel tasks both ran the post-rebase verification gate.
	markerBytes, err := os.ReadFile(reverifyMarker)
	if err != nil {
		t.Fatalf("expected post-rebase re-verify marker to exist: %v", err)
	}
	reverified := strings.Split(strings.TrimSpace(string(markerBytes)), "\n")
	if len(reverified) != 2 {
		t.Fatalf("expected exactly 2 rebased tasks to trigger re-verify, got %d (%v)", len(reverified), reverified)
	}

	// Verify --status works and queue is empty after all tasks complete.
	statusOut, err := runRSIRelease(script, mainDir, "--status")
	if err != nil {
		t.Fatalf("--status failed: %v\n%s", err, statusOut)
	}
	if !strings.Contains(statusOut, "(empty)") {
		t.Fatalf("expected empty queue in --status output, got:\n%s", statusOut)
	}
}

func TestRSIReleaseAutoRebaseConflictAbortsCleanly(t *testing.T) {
	script := rsiReleaseScriptPath(t)
	originDir, mainDir := setupRSITestRepo(t)

	wtA := addRSIWorktree(t, mainDir, "rsi/conflict-a", "shared.txt", "line1=from-A\nline2=keep\n", "fix: update shared from A")
	wtB := addRSIWorktree(t, mainDir, "rsi/conflict-b", "shared.txt", "line1=from-B\nline2=keep\n", "fix: update shared from B")
	wtC := addRSIWorktree(t, mainDir, "rsi/after-conflict", "c.txt", "clean change\n", "feat: clean follow-up")

	if out, err := runRSIRelease(script, wtA, "--skip-build", "--summary", "land A"); err != nil {
		t.Fatalf("task A failed: %v\n%s", err, out)
	}
	mainAfterA := runGit(t, mainDir, "rev-parse", "main")

	// Task B conflicts on shared.txt and must exit 42, abort rebase, and release queue lock.
	outB, errB := runRSIRelease(script, wtB, "--skip-build", "--summary", "land B")
	if errB == nil {
		t.Fatalf("expected conflict-b to fail with conflict, succeeded:\n%s", outB)
	}
	var exitErr *exec.ExitError
	if !errors.As(errB, &exitErr) || exitErr.ExitCode() != 42 {
		t.Fatalf("expected exit code 42 on rebase conflict, got err=%v\nOutput:\n%s", errB, outB)
	}
	if !strings.Contains(outB, "shared.txt") {
		t.Fatalf("expected conflicting file 'shared.txt' in error output, got:\n%s", outB)
	}
	// Ensure main & origin are untouched and wtB has no lingering rebase state.
	if got := runGit(t, mainDir, "rev-parse", "main"); got != mainAfterA {
		t.Fatalf("main moved during failed conflict release: got %s, want %s", got, mainAfterA)
	}
	if got := runGit(t, originDir, "rev-parse", "main"); got != mainAfterA {
		t.Fatalf("origin main moved during failed conflict release: got %s, want %s", got, mainAfterA)
	}
	if statusB := runGit(t, wtB, "status", "--porcelain"); statusB != "" {
		t.Fatalf("expected wtB clean after rebase --abort, got:\n%s", statusB)
	}

	// Ensure lock was cleanly released so a subsequent clean task C lands as v1.0.2.
	if outC, errC := runRSIRelease(script, wtC, "--skip-build", "--summary", "land C", "--verify-cmd", "true"); errC != nil {
		t.Fatalf("task C after conflict should succeed cleanly: %v\n%s", errC, outC)
	}
	if tags := runGit(t, originDir, "tag", "-l", "v1.0.2"); tags != "v1.0.2" {
		t.Fatalf("expected v1.0.2 on origin after task C, got %q", tags)
	}
}

func TestRSIReleaseRollbackOnRemotePushFailure(t *testing.T) {
	script := rsiReleaseScriptPath(t)
	originDir, mainDir := setupRSITestRepo(t)

	wt := addRSIWorktree(t, mainDir, "rsi/push-fail", "fail.txt", "will fail push\n", "feat: push fail test")
	preMain := runGit(t, mainDir, "rev-parse", "main")
	preBranch := runGit(t, wt, "rev-parse", "HEAD")

	// Install a rejecting pre-receive hook on bare origin to simulate push failure.
	hookPath := filepath.Join(originDir, "hooks", "pre-receive")
	if err := os.WriteFile(hookPath, []byte("#!/usr/bin/env bash\necho 'simulated remote rejection' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("write pre-receive hook: %v", err)
	}

	out, err := runRSIRelease(script, wt, "--skip-build", "--summary", "should rollback")
	if err == nil {
		t.Fatalf("expected push failure, succeeded:\n%s", out)
	}

	if got := runGit(t, mainDir, "rev-parse", "main"); got != preMain {
		t.Fatalf("expected main rolled back to %s, got %s", preMain, got)
	}
	if got := runGit(t, wt, "rev-parse", "HEAD"); got != preBranch {
		t.Fatalf("expected rsi branch rolled back to %s, got %s", preBranch, got)
	}
	if got := runGit(t, mainDir, "tag", "-l", "v1.0.1"); got != "" {
		t.Fatalf("expected local tag v1.0.1 rolled back, still exists: %q", got)
	}
}

func TestRSIReleaseNonAtomicPushFallback(t *testing.T) {
	script := rsiReleaseScriptPath(t)
	originDir, mainDir := setupRSITestRepo(t)

	// Disable atomic push capability on bare origin to test ordered fallback regex.
	runGit(t, originDir, "config", "receive.advertiseAtomic", "false")

	wt := addRSIWorktree(t, mainDir, "rsi/non-atomic", "na.txt", "non-atomic ok\n", "feat: non-atomic push fallback")
	out, err := runRSIRelease(script, wt, "--skip-build", "--summary", "fallback push")
	if err != nil {
		t.Fatalf("expected non-atomic fallback to succeed, got err=%v\n%s", err, out)
	}
	if !strings.Contains(out, "falling back to ordered push") {
		t.Fatalf("expected ordered push fallback log, got:\n%s", out)
	}
	if tags := runGit(t, originDir, "tag", "-l", "v1.0.1"); tags != "v1.0.1" {
		t.Fatalf("expected v1.0.1 pushed via fallback, got %q", tags)
	}
}

func TestRSIReleaseStalePIDReapingAndRemoteFastForward(t *testing.T) {
	script := rsiReleaseScriptPath(t)
	originDir, mainDir := setupRSITestRepo(t)

	// Simulate an external Mac push advancing origin/main ahead of devbox local main.
	macClone := filepath.Join(filepath.Dir(mainDir), "mac-clone")
	runGit(t, filepath.Dir(mainDir), "clone", originDir, macClone)
	runGit(t, macClone, "config", "user.name", "Mac User")
	runGit(t, macClone, "config", "user.email", "mac@example.com")
	if err := os.WriteFile(filepath.Join(macClone, "from_mac.txt"), []byte("mac change\n"), 0o644); err != nil {
		t.Fatalf("write from_mac.txt: %v", err)
	}
	runGit(t, macClone, "add", "from_mac.txt")
	runGit(t, macClone, "commit", "-m", "feat: mac commit")
	runGit(t, macClone, "push", "origin", "main")

	// Inject stale queue entries (PID=0 and dead PID=999999) before launching RSI release.
	queueDir := filepath.Join(mainDir, ".git", "rsi-release", "queue")
	if err := os.MkdirAll(queueDir, 0o755); err != nil {
		t.Fatalf("mkdir queueDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(queueDir, "000001.0.entry"), []byte("TICKET=000001\nPID=0\nBRANCH=rsi/corrupt\nSTATE=running\n"), 0o644); err != nil {
		t.Fatalf("write corrupt entry: %v", err)
	}
	if err := os.WriteFile(filepath.Join(queueDir, "000002.999999.entry"), []byte("TICKET=000002\nPID=999999\nBRANCH=rsi/crashed\nSTATE=running\n"), 0o644); err != nil {
		t.Fatalf("write dead entry: %v", err)
	}

	wt := addRSIWorktree(t, mainDir, "rsi/after-mac", "devbox.txt", "devbox change\n", "feat: devbox commit")
	out, err := runRSIRelease(script, wt, "--skip-build", "--summary", "sync after mac", "--verify-cmd", "true", "--lock-timeout", "15")
	if err != nil {
		t.Fatalf("expected release to reap stale entries, ff-sync origin/main, rebase and push: %v\n%s", err, out)
	}
	originTree := runGit(t, originDir, "ls-tree", "--name-only", "main")
	for _, want := range []string{"from_mac.txt", "devbox.txt"} {
		if !strings.Contains(originTree, want) {
			t.Fatalf("expected %s on origin/main, got:\n%s", want, originTree)
		}
	}
}

func TestRSIReleaseExpectedRemoteURLGuard(t *testing.T) {
	script := rsiReleaseScriptPath(t)
	_, mainDir := setupRSITestRepo(t)
	wt := addRSIWorktree(t, mainDir, "rsi/bad-remote", "x.txt", "x\n", "feat: guard test")

	out, err := runRSIRelease(script, wt, "--skip-build", "--expected-remote-url", "git@example.com:wrong/repo.git")
	if err == nil {
		t.Fatalf("expected remote URL mismatch error, succeeded:\n%s", out)
	}
	if !strings.Contains(out, "URL mismatch") {
		t.Fatalf("expected URL mismatch message, got:\n%s", out)
	}
}

func TestRSIReleaseCoalescesUpgradeDuringDrainingWithoutDeadlock(t *testing.T) {
	script := rsiReleaseScriptPath(t)
	_, mainDir := setupRSITestRepo(t)
	wt := addRSIWorktree(t, mainDir, "rsi/coalesce-no-deadlock", "c.txt", "coalesce ok\n", "feat: coalesce upgrade")

	// Prepare fake HOME with a mock `axon` CLI reporting Phase: draining and accepting --coalesce.
	fakeHome := t.TempDir()
	localBin := filepath.Join(fakeHome, ".local", "bin")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(fakeHome, ".axon")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "upgrade_status.json"), []byte(`{"phase":"draining","running_sessions":1}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Pre-create fake build targets in mainDir/bin via a minimal Makefile so --upgrade runs end-to-end without Go build.
	callLog := filepath.Join(fakeHome, "axon-calls.log")
	mockAxon := filepath.Join(localBin, "axon")
	mockAxonScript := `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "` + callLog + `"
case "${1:-} ${2:-}" in
  "system status")
    echo "Phase            : draining"
    echo "Running Sessions : 1"
    ;;
  "system upgrade")
    if [[ "$*" == *"--coalesce"* ]]; then
      echo "Phase            : draining"
      echo "Coalesced        : true"
      exit 0
    fi
    echo "system upgrade rejected (409): self-upgrade already in progress" >&2
    exit 1
    ;;
  *)
    echo "axon mock"
    ;;
esac
`
	if err := os.WriteFile(mockAxon, []byte(mockAxonScript), 0o755); err != nil {
		t.Fatal(err)
	}

	// Provide minimal staged binaries by placing a fake Makefile? Easier: create a fake build script via PATH?
	// Instead, add a tiny go.mod-free dummy web/dist + fake bin script? No: rsi_release.sh runs `go build` only if --skip-build=0.
	// Wait: test directly by supplying a tiny fake `go` binary in PATH that creates the requested `-o` binary!
	fakeGoBin := filepath.Join(fakeHome, "bin")
	if err := os.MkdirAll(fakeGoBin, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeGo := filepath.Join(fakeGoBin, "go")
	fakeGoScript := `#!/usr/bin/env bash
set -euo pipefail
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then out="$2"; shift 2; continue; fi
  shift
done
if [ -n "$out" ]; then
  mkdir -p "$(dirname "$out")"
  if [[ "$(basename "$out")" == axon-* ]]; then
    cp "` + mockAxon + `" "$out"
  else
    printf '#!/bin/sh\necho "axon mock"\n' > "$out"
  fi
  chmod 0755 "$out"
fi
`
	if err := os.WriteFile(fakeGo, []byte(fakeGoScript), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeNPM := filepath.Join(fakeGoBin, "npm")
	if err := os.WriteFile(fakeNPM, []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Create dummy web/dist so build_versioned_binaries succeeds offline.
	if err := os.MkdirAll(filepath.Join(mainDir, "web", "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainDir, "web", "dist", "index.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("bash", script,
		"--summary", "coalesce test",
		"--no-push",
		"--upgrade",
		"--verify-cmd", "true",
		"--lock-timeout", "10",
	)
	cmd.Dir = wt
	env := filteredRSIEnv()
	env = append(env,
		"HOME="+fakeHome,
		"AXON_DATA_DIR="+dataDir,
		"GO_BIN="+fakeGo,
		"PATH="+fakeGoBin+":"+localBin+":"+os.Getenv("PATH"),
	)
	cmd.Env = env

	start := time.Now()
	outBytes, err := cmd.CombinedOutput()
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("expected --upgrade during draining to coalesce immediately without deadlock, err=%v elapsed=%s\nOutput:\n%s", err, elapsed, string(outBytes))
	}
	if elapsed > 10*time.Second {
		t.Fatalf("expected immediate coalesced return (<10s), took %s\nOutput:\n%s", elapsed, string(outBytes))
	}
	calls, _ := os.ReadFile(callLog)
	if !strings.Contains(string(calls), "system upgrade") || !strings.Contains(string(calls), "--coalesce") {
		t.Fatalf("expected mock axon called with 'system upgrade ... --coalesce', got:\n%s", string(calls))
	}
	wantStaged := filepath.Join(dataDir, "upgrades", "axond-v1.0.1")
	if !strings.Contains(string(calls), wantStaged) {
		t.Fatalf("expected system upgrade binary staged inside trusted upgrades dir %q, got:\n%s", wantStaged, string(calls))
	}
	if _, err := os.Stat(wantStaged); err != nil {
		t.Fatalf("expected staged binary at %s: %v", wantStaged, err)
	}
}

func TestRSIReleaseRetriesTransientCutoverAndConnectionRefused(t *testing.T) {
	script := rsiReleaseScriptPath(t)
	_, mainDir := setupRSITestRepo(t)
	wt := addRSIWorktree(t, mainDir, "rsi/retry-transient-cutover", "r.txt", "retry ok\n", "feat: retry transient upgrade")

	fakeHome := t.TempDir()
	localBin := filepath.Join(fakeHome, ".local", "bin")
	dataDir := filepath.Join(fakeHome, ".axon")
	fakeGoBin := filepath.Join(fakeHome, "bin")
	for _, d := range []string{localBin, dataDir, fakeGoBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	callLog := filepath.Join(fakeHome, "axon-calls.log")
	attemptFile := filepath.Join(fakeHome, "upgrade-attempts")
	mockAxon := filepath.Join(localBin, "axon")
	mockAxonScript := `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "` + callLog + `"
case "${1:-} ${2:-}" in
  "system status")
    n="$(cat "` + attemptFile + `" 2>/dev/null || echo 0)"
    if [ "$n" -eq 0 ]; then
      echo "Phase            : idle"
    else
      echo "Phase            : idle"
    fi
    ;;
  "system upgrade")
    n="$(cat "` + attemptFile + `" 2>/dev/null || echo 0)"
    n=$((n + 1))
    printf '%s\n' "$n" > "` + attemptFile + `"
    if [ "$n" -eq 1 ]; then
      echo "POST http://127.0.0.1:7788/api/v1/system/upgrade: dial tcp 127.0.0.1:7788: connect: connection refused" >&2
      exit 1
    fi
    if [ "$n" -eq 2 ]; then
      echo "system upgrade rejected (409): self-upgrade already in progress" >&2
      exit 1
    fi
    echo "Phase            : draining"
    echo "Target Version   : 1.0.1"
    exit 0
    ;;
  *)
    echo "axon mock"
    ;;
esac
`
	if err := os.WriteFile(mockAxon, []byte(mockAxonScript), 0o755); err != nil {
		t.Fatal(err)
	}

	fakeGo := filepath.Join(fakeGoBin, "go")
	fakeGoScript := `#!/usr/bin/env bash
set -euo pipefail
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then out="$2"; shift 2; continue; fi
  shift
done
if [ -n "$out" ]; then
  mkdir -p "$(dirname "$out")"
  if [[ "$(basename "$out")" == axon-* ]]; then
    cp "` + mockAxon + `" "$out"
  else
    printf '#!/bin/sh\necho "axon mock"\n' > "$out"
  fi
  chmod 0755 "$out"
fi
`
	if err := os.WriteFile(fakeGo, []byte(fakeGoScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeGoBin, "npm"), []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mainDir, "web", "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainDir, "web", "dist", "index.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("bash", script,
		"--summary", "retry transient cutover",
		"--no-push",
		"--upgrade",
		"--verify-cmd", "true",
		"--lock-timeout", "10",
	)
	cmd.Dir = wt
	env := filteredRSIEnv()
	env = append(env,
		"HOME="+fakeHome,
		"AXON_DATA_DIR="+dataDir,
		"PATH="+fakeGoBin+":"+localBin+":"+os.Getenv("PATH"),
	)
	cmd.Env = env

	outBytes, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("expected --upgrade to recover from transient connection refused + 409 lock release, err=%v\nOutput:\n%s", err, string(outBytes))
	}
	attempts, _ := os.ReadFile(attemptFile)
	if strings.TrimSpace(string(attempts)) != "3" {
		t.Fatalf("expected exactly 3 upgrade submission attempts, got %q\nOutput:\n%s", strings.TrimSpace(string(attempts)), string(outBytes))
	}
}

func TestRSIReleaseSkipsDuplicateUpgradeWhenAmbiguousPOSTAlreadyApplied(t *testing.T) {
	script := rsiReleaseScriptPath(t)
	_, mainDir := setupRSITestRepo(t)
	wt := addRSIWorktree(t, mainDir, "rsi/skip-duplicate-after-eof", "d.txt", "dedup ok\n", "feat: skip duplicate upgrade after eof")

	fakeHome := t.TempDir()
	localBin := filepath.Join(fakeHome, ".local", "bin")
	dataDir := filepath.Join(fakeHome, ".axon")
	fakeGoBin := filepath.Join(fakeHome, "bin")
	for _, d := range []string{localBin, dataDir, fakeGoBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	attemptFile := filepath.Join(fakeHome, "upgrade-attempts")
	statusSeqFile := filepath.Join(fakeHome, "status-seq")
	mockAxon := filepath.Join(localBin, "axon")
	mockAxonScript := `#!/usr/bin/env bash
set -euo pipefail
case "${1:-} ${2:-}" in
  "system status")
    s="$(cat "` + statusSeqFile + `" 2>/dev/null || echo 0)"
    s=$((s + 1))
    printf '%s\n' "$s" > "` + statusSeqFile + `"
    if [ "$s" -eq 1 ]; then
      echo "Phase            : draining"
      echo "Current Version  : 1.0.0"
      echo "Target Version   : 1.0.0"
    elif [ "$s" -le 3 ]; then
      echo "Phase            : verifying"
      echo "Current Version  : 1.0.0"
    else
      echo "Phase            : idle"
      echo "Current Version  : 1.0.1"
    fi
    ;;
  "system upgrade")
    n="$(cat "` + attemptFile + `" 2>/dev/null || echo 0)"
    n=$((n + 1))
    printf '%s\n' "$n" > "` + attemptFile + `"
    if [ "$n" -eq 1 ]; then
      echo "POST http://127.0.0.1:7788/api/v1/system/upgrade: unexpected EOF" >&2
      exit 1
    fi
    echo "ERROR: duplicate POST must NOT run once Current Version == 1.0.1" >&2
    exit 1
    ;;
  *)
    echo "axon mock"
    ;;
esac
`
	if err := os.WriteFile(mockAxon, []byte(mockAxonScript), 0o755); err != nil {
		t.Fatal(err)
	}

	fakeGo := filepath.Join(fakeGoBin, "go")
	fakeGoScript := `#!/usr/bin/env bash
set -euo pipefail
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then out="$2"; shift 2; continue; fi
  shift
done
if [ -n "$out" ]; then
  mkdir -p "$(dirname "$out")"
  if [[ "$(basename "$out")" == axon-* ]]; then
    cp "` + mockAxon + `" "$out"
  else
    printf '#!/bin/sh\necho "axon mock"\n' > "$out"
  fi
  chmod 0755 "$out"
fi
`
	if err := os.WriteFile(fakeGo, []byte(fakeGoScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeGoBin, "npm"), []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mainDir, "web", "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainDir, "web", "dist", "index.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("bash", script,
		"--summary", "dedup after eof",
		"--no-push",
		"--upgrade",
		"--verify-cmd", "true",
		"--lock-timeout", "10",
	)
	cmd.Dir = wt
	env := filteredRSIEnv()
	env = append(env,
		"HOME="+fakeHome,
		"AXON_DATA_DIR="+dataDir,
		"PATH="+fakeGoBin+":"+localBin+":"+os.Getenv("PATH"),
	)
	cmd.Env = env

	outBytes, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("expected ambiguous EOF retry to detect already-running 1.0.1 and skip duplicate POST, err=%v\nOutput:\n%s", err, string(outBytes))
	}
	attempts, _ := os.ReadFile(attemptFile)
	if strings.TrimSpace(string(attempts)) != "1" {
		t.Fatalf("expected exactly 1 POST (no duplicate resubmit overwriting axond.prev), got %q\nOutput:\n%s", strings.TrimSpace(string(attempts)), string(outBytes))
	}
}
