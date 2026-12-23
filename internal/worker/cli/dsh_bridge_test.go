package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

func TestDSHBridgeExtraFDEndToEndAndNestedSubagents(t *testing.T) {
	resetDSHPatchCacheForTest()
	t.Cleanup(resetDSHPatchCacheForTest)

	tmp := t.TempDir()
	bridgeDir := filepath.Join(tmp, "bridge")
	mockBin := filepath.Join(tmp, "mock-dsh")

	// Mock dsh that:
	// 1. Advertises --patch in --help.
	// 2. Verifies --patch <file> exists and AXON_DSH_BRIDGE_FD=3 is set.
	// 3. Writes subagent events (partial chunked JSON, invalid JSON, non-subagent ignored line,
	//    child + nested grandchild) to fd 3 while emitting clean main stdout JSON lines.
	script := `#!/bin/sh
if [ "$1" = "--help" ]; then
  echo "Usage: dsh [--profile] <name> [options]"
  echo "  --patch <path>  extra patch-list overlay"
  exit 0
fi

PATCH_FILE=""
PREV=""
for arg in "$@"; do
  if [ "$PREV" = "--patch" ]; then
    PATCH_FILE="$arg"
    break
  fi
  PREV="$arg"
done

if [ -z "$PATCH_FILE" ] || [ ! -f "$PATCH_FILE" ]; then
  echo "missing patch file: $PATCH_FILE" >&2
  exit 11
fi
if [ "$AXON_DSH_BRIDGE_FD" != "3" ]; then
  echo "missing AXON_DSH_BRIDGE_FD=3, got: $AXON_DSH_BRIDGE_FD" >&2
  exit 12
fi

echo '{"type":"session","sessionId":"dsh-main-sess-1"}'
echo '{"type":"delta","delta":"Main-Before-"}'

# Write invalid JSON & non-subagent record (must be ignored)
printf 'not-valid-json\n' >&3
printf '{"event":"session_start","session_id":"dsh-main-sess-1","origin":"main"}\n' >&3

# Write a partial JSON line in two chunks across a brief sleep
printf '{"event":"session_start","session_id":"sub-child-1","parent_session_id":"dsh-main-sess-1",' >&3
sleep 0.05
printf '"origin":"subagent","title":"Researcher","model":"deepseek-v4"}\n' >&3

printf '{"event":"task","session_id":"sub-child-1","parent_session_id":"dsh-main-sess-1","origin":"subagent","task":"Inspect runner.go"}\n' >&3
printf '{"event":"tool_call","session_id":"sub-child-1","parent_session_id":"dsh-main-sess-1","origin":"subagent","tool_name":"read_file","call_id":"tc-1","args":{"path":"runner.go"}}\n' >&3
printf '{"event":"tool_result","session_id":"sub-child-1","parent_session_id":"dsh-main-sess-1","origin":"subagent","tool_name":"read_file","call_id":"tc-1","is_error":false,"output":"package cli","duration_ms":42}\n' >&3

# Nested grandchild whose parent_session_id is sub-child-1
printf '{"event":"session_start","session_id":"sub-grand-1","parent_session_id":"sub-child-1","origin":"subagent","title":"DeepCheck","model":"deepseek-v4"}\n' >&3
printf '{"event":"tool_call","session_id":"sub-grand-1","parent_session_id":"sub-child-1","origin":"subagent","tool_name":"grep","call_id":"tc-2","args":{"pattern":"SetupBridge"}}\n' >&3
printf '{"event":"assistant_message","session_id":"sub-grand-1","parent_session_id":"sub-child-1","origin":"subagent","text":"Grandchild verified hook"}\n' >&3
printf '{"event":"disposed","session_id":"sub-grand-1","parent_session_id":"sub-child-1","origin":"subagent","summary":"Grandchild verified hook"}\n' >&3

# Complete child after main emits final stdout so we also verify bridge drains before terminal notice
echo '{"type":"delta","delta":"Main-After"}'
echo '{"type":"final","text":""}'
sleep 0.05
printf '{"event":"assistant_message","session_id":"sub-child-1","parent_session_id":"dsh-main-sess-1","origin":"subagent","text":"Child finished audit"}\n' >&3
printf '{"event":"disposed","session_id":"sub-child-1","parent_session_id":"dsh-main-sess-1","origin":"subagent","summary":"Child finished audit"}\n' >&3
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	adapter := NewAdapter(&DSHDriver{Binary: mockBin, BridgeDir: bridgeDir})
	h, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess_parent_dsh"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer h.Close()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "audit code"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	var (
		mainDeltas strings.Builder
		lifecycles = make(map[string]core.SubagentLifecyclePayload)
		innerCount = make(map[string]int)
		seenEvents []core.CanonicalEvent
		termIdx    = -1
	)

	deadline := time.After(8 * time.Second)
loop:
	for {
		select {
		case ev, ok := <-h.Events():
			if !ok {
				break loop
			}
			seenEvents = append(seenEvents, ev)
			switch ev.Type {
			case core.EventWorkerDelta:
				var dp struct {
					Delta string `json:"delta"`
				}
				_ = json.Unmarshal(ev.Payload, &dp)
				mainDeltas.WriteString(dp.Delta)
			case core.EventSubagentLifecycle:
				var lp core.SubagentLifecyclePayload
				if err := json.Unmarshal(ev.Payload, &lp); err != nil {
					t.Fatalf("unmarshal lifecycle: %v", err)
				}
				lifecycles[lp.NativeID] = lp
			case core.EventSubagentEvent:
				var ip core.SubagentInnerEventPayload
				if err := json.Unmarshal(ev.Payload, &ip); err != nil {
					t.Fatalf("unmarshal inner: %v", err)
				}
				innerCount[ip.NativeID]++
			case core.EventSystemNotice:
				if classifyNoticeOutcome(ev.Payload) == "completed" {
					termIdx = len(seenEvents) - 1
					break loop
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for mock-dsh completion; collected %d events", len(seenEvents))
		}
	}

	if mainDeltas.String() != "Main-Before-Main-After" {
		t.Fatalf("main stdout deltas polluted: got %q", mainDeltas.String())
	}
	if _, leakedMain := lifecycles["dsh-main-sess-1"]; leakedMain {
		t.Fatalf("main session must NEVER appear as subagent lifecycle")
	}

	child, ok := lifecycles["sub-child-1"]
	if !ok {
		t.Fatalf("missing child lifecycle; got %+v", lifecycles)
	}
	if child.Kind != core.SubagentKindNative || child.Engine != "deepseek" || child.ParentSessionID != "sess_parent_dsh" {
		t.Fatalf("unexpected child metadata: %+v", child)
	}
	if err := core.ValidateSubagentRunID(child.RunID); err != nil {
		t.Fatalf("invalid child RunID %q: %v", child.RunID, err)
	}
	if child.ParentRunID != "" || child.Depth != 1 || child.Status != "completed" || child.Summary != "Child finished audit" || !child.ReadOnly {
		t.Fatalf("unexpected child final state: %+v", child)
	}
	if child.Task != "Inspect runner.go" || child.StepCount < 1 {
		t.Fatalf("expected child task & step count, got %+v", child)
	}

	grand, ok := lifecycles["sub-grand-1"]
	if !ok {
		t.Fatalf("missing grandchild lifecycle; got %+v", lifecycles)
	}
	if grand.ParentRunID != child.RunID || grand.Depth != 2 || grand.Status != "completed" || grand.Summary != "Grandchild verified hook" {
		t.Fatalf("unexpected grandchild linkage/state: %+v (expected parent_run_id=%s)", grand, child.RunID)
	}
	if innerCount["sub-child-1"] < 3 || innerCount["sub-grand-1"] < 2 {
		t.Fatalf("expected subagent inner events for child and grandchild, got %+v", innerCount)
	}
	if termIdx < 0 {
		t.Fatalf("expected terminal completed notice")
	}
	// Verify child's final disposed event arrived before terminal notice.
	for i := termIdx + 1; i < len(seenEvents); i++ {
		t.Fatalf("unexpected event after terminal notice: %+v", seenEvents[i])
	}
}

func TestDSHBridgeFailOpenWhenPatchUnsupported(t *testing.T) {
	resetDSHPatchCacheForTest()
	t.Cleanup(resetDSHPatchCacheForTest)

	tmp := t.TempDir()
	mockBin := filepath.Join(tmp, "old-dsh")
	script := `#!/bin/sh
if [ "$1" = "--help" ]; then
  echo "Usage: old-dsh --profile headless --json"
  exit 0
fi
for arg in "$@"; do
  if [ "$arg" = "--patch" ]; then
    echo "unknown option: --patch" >&2
    exit 2
  fi
done
echo '{"type":"final","text":"fallback-ok"}'
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	drv := &DSHDriver{Binary: mockBin, BridgeDir: filepath.Join(tmp, "bridge")}
	spec := drv.BuildTurn(worker.StartWorkerReq{SessionID: "sess_old"}, "", "hello")
	for _, a := range spec.Args {
		if a == "--patch" {
			t.Fatalf("expected --patch to be omitted when unsupported, got args: %v", spec.Args)
		}
	}
	if spec.SetupBridge != nil {
		t.Fatalf("expected SetupBridge to be nil when --patch is unsupported")
	}

	adapter := NewAdapter(drv)
	h, err := adapter.Start(context.Background(), worker.StartWorkerReq{SessionID: "sess_old"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer h.Close()
	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "hi"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	var gotDelta bool
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-h.Events():
			if ev.Type == core.EventWorkerDelta && strings.Contains(string(ev.Payload), "fallback-ok") {
				gotDelta = true
			}
			if ev.Type == core.EventSystemNotice && classifyNoticeOutcome(ev.Payload) == "completed" {
				if !gotDelta {
					t.Fatalf("expected fallback-ok delta before completion")
				}
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for fail-open completion")
		}
	}
}

func TestDSHBridgePluginNodeExecutionAndFailOpen(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; skipping embedded .mjs execution test")
	}

	tmp := t.TempDir()
	patchPath, err := materializeDSHBridgeFiles(tmp)
	if err != nil {
		t.Fatalf("materializeDSHBridgeFiles: %v", err)
	}
	patchBytes, err := os.ReadFile(patchPath)
	if err != nil {
		t.Fatalf("read patch: %v", err)
	}
	if !strings.Contains(string(patchBytes), "- insert:") || !strings.Contains(string(patchBytes), "axon-subagent-bridge") {
		t.Fatalf("unexpected patch YAML:\n%s", string(patchBytes))
	}

	// Find materialized .mjs file
	matches, err := filepath.Glob(filepath.Join(tmp, "axon-dsh-subagent-bridge-*.mjs"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected 1 materialized .mjs plugin, got %v (err=%v)", matches, err)
	}
	pluginPath := matches[0]

	// Harness script exercises the real embedded .mjs plugin twice:
	// 1. With valid fd 3: verifies main-session events are ignored and subagent events are written cleanly.
	// 2. With broken fd 99: verifies all hooks fail-open without throwing and always call next().
	harness := `
const { apply } = await import("file://" + process.argv[2]);
const handlers = new Map();
const ctx = {
  on(name, fn) {
    if (!handlers.has(name)) handlers.set(name, []);
    handlers.get(name).push(fn);
  }
};
apply(ctx);
const emit = (name, ...args) => {
  const fns = handlers.get(name) || [];
  if (fns.length === 0) {
    const last = args[args.length - 1];
    if (typeof last === "function") last();
    return;
  }
  for (const fn of fns) fn(...args);
};

const mainAgent = { session: { header: { id: "main-1", origin: "user" } }, options: { model: "ds-main" } };
const subAgent = { session: { header: { id: "sub-1", origin: "subagent", parentSession: "main-1", title: "WorkerA" } }, options: { model: "ds-sub" } };

emit("agent/session-start", { agent: mainAgent, source: "new" });
emit("agent/session-start", { agent: subAgent, source: "spawn" });
let mainNextCalled = false;
let subNextCalled = false;
emit("tools/pre-execute", { agent: mainAgent, name: "bash", callId: "c-main", arguments: { cmd: "ls" } }, () => { mainNextCalled = true; });
emit("tools/pre-execute", { agent: subAgent, name: "read_file", callId: "c-sub", arguments: { path: "a.go" } }, () => { subNextCalled = true; });
let postNextCalled = false;
emit("tools/post-execute", { agent: subAgent, name: "read_file", callId: "c-sub" }, { isError: false, value: "file-body" }, () => { postNextCalled = true; });
emit("session/event", subAgent.session, { type: "assistant/message", data: { message: { content: [{ type: "reasoning", text: "SECRET_REASONING" }, { type: "text", text: "Clean answer" }] } } });
emit("agent/disposed", { agent: subAgent });

if (!mainNextCalled || !subNextCalled || !postNextCalled) {
  console.error("next() was not called!");
  process.exit(9);
}
`
	harnessPath := filepath.Join(tmp, "harness.mjs")
	if err := os.WriteFile(harnessPath, []byte(harness), 0o644); err != nil {
		t.Fatal(err)
	}

	// Case 1: valid pipe on fd 3
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderrBuf strings.Builder
	cmd := exec.Command(nodeBin, harnessPath, pluginPath)
	cmd.Env = append(os.Environ(), "AXON_DSH_BRIDGE_FD=3")
	cmd.ExtraFiles = []*os.File{w}
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		_ = r.Close()
		_ = w.Close()
		t.Fatalf("start node harness: %v", err)
	}
	_ = w.Close()

	state := newDSHBridgeState("sess_node")
	var rawLines []string
	var evs []core.CanonicalEvent
	readBridgeNDJSON(r, func(line []byte) {
		rawLines = append(rawLines, string(line))
		evs = append(evs, ParseDSHBridgeLine(line, state)...)
	})
	_ = r.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("node harness failed: %v\nstderr: %s", err, stderrBuf.String())
	}

	joined := strings.Join(rawLines, "\n")
	if strings.Contains(joined, "c-main") || strings.Contains(joined, `"session_id":"main-1"`) {
		t.Fatalf("main session event leaked through JS plugin:\n%s", joined)
	}
	if strings.Contains(joined, "SECRET_REASONING") {
		t.Fatalf("reasoning block leaked through JS plugin:\n%s", joined)
	}
	if !strings.Contains(joined, `"session_id":"sub-1"`) || !strings.Contains(joined, "Clean answer") {
		t.Fatalf("expected subagent events from JS plugin, got:\n%s", joined)
	}
	if len(evs) < 4 {
		t.Fatalf("expected parsed lifecycle+inner events, got %d", len(evs))
	}

	// Case 2: invalid/closed fd 99 -> must fail-open and exit 0 with next() invoked!
	cmdFailOpen := exec.Command(nodeBin, harnessPath, pluginPath)
	cmdFailOpen.Env = append(os.Environ(), "AXON_DSH_BRIDGE_FD=99")
	if out, err := cmdFailOpen.CombinedOutput(); err != nil {
		t.Fatalf("plugin did not fail-open on bad fd 99: %v\n%s", err, string(out))
	}
}

func TestDSHBridgeFinalizePendingMarksUnknown(t *testing.T) {
	state := newDSHBridgeState("sess_unfinished")
	evs := ParseDSHBridgeLine([]byte(`{"event":"session_start","session_id":"sub-hang","parent_session_id":"main-1","origin":"subagent"}`), state)
	if len(evs) != 1 {
		t.Fatalf("expected 1 lifecycle on start, got %d", len(evs))
	}
	fin := state.finalizePending()
	if len(fin) != 1 || fin[0].Type != core.EventSubagentLifecycle {
		t.Fatalf("expected 1 unknown lifecycle on finalizePending, got %+v", fin)
	}
	var lp core.SubagentLifecyclePayload
	_ = json.Unmarshal(fin[0].Payload, &lp)
	if lp.Status != "unknown" {
		t.Fatalf("expected status=unknown (never completed), got %q", lp.Status)
	}
}

func TestDSHBridgeConcurrentMaterialization(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "concurrent-bridge")
	var wg sync.WaitGroup
	paths := make([]string, 12)
	errs := make([]error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			paths[idx], errs[idx] = materializeDSHBridgeFiles(dir)
		}(i)
	}
	wg.Wait()
	for i := 0; i < 12; i++ {
		if errs[i] != nil {
			t.Fatalf("goroutine %d failed: %v", i, errs[i])
		}
		if paths[i] != paths[0] {
			t.Fatalf("inconsistent patch path: %q vs %q", paths[i], paths[0])
		}
	}
}

func TestDSHBridgeRejectsTamperedPreplantedPluginAndNonBlockingBackpressure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tamper-bridge")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	pluginHash := shortSHA256(embeddedDSHSubagentBridgePlugin)
	pluginPath := filepath.Join(dir, "axon-dsh-subagent-bridge-"+pluginHash+".mjs")

	// Pre-plant a tampered file of the EXACT SAME BYTE LENGTH as the embedded plugin!
	tampered := make([]byte, len(embeddedDSHSubagentBridgePlugin))
	for i := range tampered {
		tampered[i] = 'X'
	}
	if err := os.WriteFile(pluginPath, tampered, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := materializeDSHBridgeFiles(dir); err != nil {
		t.Fatalf("materializeDSHBridgeFiles: %v", err)
	}
	got, err := os.ReadFile(pluginPath)
	if err != nil {
		t.Fatalf("read plugin after materialize: %v", err)
	}
	if string(got) != string(embeddedDSHSubagentBridgePlugin) {
		t.Fatalf("tampered same-size plugin file was not overwritten with authentic embedded bytes")
	}

	// Verify O_NONBLOCK pipe backpressure never stalls the JS plugin when no reader drains the pipe.
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	setup := newDSHBridgeSetup("sess_backpressure")
	_, w, cleanup, _ := setup()
	if w == nil {
		t.Fatalf("expected non-nil pipe write end")
	}
	defer cleanup()

	floodScript := `
const { apply } = await import("file://" + process.argv[2]);
const handlers = new Map();
apply({ on(n, fn) { (handlers.get(n) || handlers.set(n, []).get(n)).push(fn); } });
const sub = { session: { header: { id: "flood-1", origin: "subagent", parentSession: "m1" } }, options: {} };
const bigOut = "A".repeat(12000);
for (let i = 0; i < 400; i++) {
  for (const fn of handlers.get("tools/post-execute") || []) {
    fn({ agent: sub, name: "bash", callId: "c" + i }, { isError: false, value: bigOut }, () => {});
  }
}
`
	floodPath := filepath.Join(dir, "flood.mjs")
	if err := os.WriteFile(floodPath, []byte(floodScript), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, nodeBin, floodPath, pluginPath)
	cmd.Env = append(os.Environ(), "AXON_DSH_BRIDGE_FD=3")
	cmd.ExtraFiles = []*os.File{w}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("plugin stalled or failed under O_NONBLOCK pipe backpressure: %v\n%s", err, string(out))
	}
}
