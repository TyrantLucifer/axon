package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

func TestGeminiDriverCapabilitiesAndBuildTurn(t *testing.T) {
	d := &GeminiDriver{Binary: "gemini"}
	if d.Name() != "gemini" {
		t.Fatalf("expected name=gemini, got %q", d.Name())
	}
	caps := d.Capabilities()
	if !caps.SupportsACP || !caps.SupportsResume || !caps.SupportsMCP || !caps.SupportsNativeHandoff || !caps.SupportsHistoryImport || caps.AllowBackground {
		t.Fatalf("unexpected gemini capabilities: %+v", caps)
	}

	req := worker.StartWorkerReq{
		Workdir:   "/repo/demo",
		Model:     "gemini-2.5-pro",
		ExtraDirs: []string{"/repo/shared"},
	}
	spec := d.BuildTurn(req, "gem-sess-42", "explain main.go")
	if spec.Command != "gemini" || spec.Workdir != "/repo/demo" {
		t.Fatalf("unexpected spec command/workdir: %+v", spec)
	}
	joined := strings.Join(spec.Args, " ")
	for _, want := range []string{
		"--output-format stream-json",
		"--yolo",
		"--resume gem-sess-42",
		"--model gemini-2.5-pro",
		"--include-directories /repo/shared",
		"-p explain main.go",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in gemini BuildTurn args, got: %v", want, spec.Args)
		}
	}

	// Default protocol is stream-json (PreferACP == false); opt-in via AXON_GEMINI_PROTOCOL=acp.
	t.Setenv("AXON_GEMINI_PROTOCOL", "")
	if d.PreferACP() {
		t.Fatalf("expected PreferACP()==false by default")
	}
	t.Setenv("AXON_GEMINI_PROTOCOL", "acp")
	if !d.PreferACP() {
		t.Fatalf("expected PreferACP()==true when AXON_GEMINI_PROTOCOL=acp")
	}

	dirA := t.TempDir()
	acpCfg := d.BuildACPConfig(worker.StartWorkerReq{Workdir: dirA})
	if acpCfg.Command != "gemini" || strings.Join(acpCfg.Args, " ") != "--acp --yolo" || !acpCfg.AutoApprove || acpCfg.SharedDaemon || acpCfg.Workdir != dirA {
		t.Fatalf("unexpected BuildACPConfig: %+v", acpCfg)
	}
}

func TestGeminiDriverParseLineStreamJSON(t *testing.T) {
	d := &GeminiDriver{Binary: "gemini"}

	// 1. init -> nativeSessionID
	evs, sid := d.ParseLine([]byte(`{"type":"init","session_id":"gem-abc-123","model":"gemini-2.5-pro"}`))
	if len(evs) != 0 || sid != "gem-abc-123" {
		t.Fatalf("expected init session_id gem-abc-123, got evs=%+v sid=%q", evs, sid)
	}

	// 2. user message -> ignored
	userEvs, _ := d.ParseLine([]byte(`{"type":"message","role":"user","content":"hello"}`))
	if len(userEvs) != 0 {
		t.Fatalf("expected user message ignored, got %+v", userEvs)
	}

	// 3. assistant message -> EventWorkerDelta
	deltaEvs, _ := d.ParseLine([]byte(`{"type":"message","role":"assistant","content":"Hello from Gemini!","delta":true}`))
	if len(deltaEvs) != 1 || deltaEvs[0].Type != core.EventWorkerDelta || !strings.Contains(string(deltaEvs[0].Payload), "Hello from Gemini!") {
		t.Fatalf("unexpected assistant delta: %+v", deltaEvs)
	}

	// 4. tool_use -> EventWorkerToolCall
	toolCallEvs, _ := d.ParseLine([]byte(`{"type":"tool_use","tool_id":"call_1","tool_name":"read_file","parameters":{"file_path":"/repo/main.go"}}`))
	if len(toolCallEvs) != 1 || toolCallEvs[0].Type != core.EventWorkerToolCall {
		t.Fatalf("expected EventWorkerToolCall, got %+v", toolCallEvs)
	}
	var tc ToolEventData
	if err := json.Unmarshal(toolCallEvs[0].Payload, &tc); err != nil {
		t.Fatal(err)
	}
	if tc.CallID != "call_1" || tc.Tool != "read_file" || tc.Category != "read" || tc.Path != "/repo/main.go" {
		t.Fatalf("unexpected tool_call payload: %+v", tc)
	}

	// 5. tool_result -> EventWorkerToolResult
	toolResEvs, _ := d.ParseLine([]byte(`{"type":"tool_result","tool_id":"call_1","tool_name":"read_file","status":"success","output":"package main"}`))
	if len(toolResEvs) != 1 || toolResEvs[0].Type != core.EventWorkerToolResult {
		t.Fatalf("expected EventWorkerToolResult, got %+v", toolResEvs)
	}
	var tr ToolEventData
	if err := json.Unmarshal(toolResEvs[0].Payload, &tr); err != nil {
		t.Fatal(err)
	}
	if tr.CallID != "call_1" || tr.Status != "success" || tr.Output != "package main" {
		t.Fatalf("unexpected tool_result payload: %+v", tr)
	}

	// 6. error event -> EventSystemNotice with failed outcome
	errEvs, _ := d.ParseLine([]byte(`{"type":"error","severity":"error","message":"quota exceeded"}`))
	if len(errEvs) != 1 || errEvs[0].Type != core.EventSystemNotice || classifyNoticeOutcome(errEvs[0].Payload) != "failed" || !strings.Contains(string(errEvs[0].Payload), "quota exceeded") {
		t.Fatalf("unexpected error event: %+v", errEvs)
	}

	// Warning severity error -> non-terminal notice
	warnEvs, _ := d.ParseLine([]byte(`{"type":"error","severity":"warning","message":"retrying request"}`))
	if len(warnEvs) != 1 || warnEvs[0].Type != core.EventSystemNotice || classifyNoticeOutcome(warnEvs[0].Payload) != "" {
		t.Fatalf("expected non-terminal warning notice, got %+v", warnEvs)
	}

	// 7. result (success) with stats -> usage event + completed terminal notice
	resEvs, _ := d.ParseLine([]byte(`{"type":"result","status":"success","model":"gemini-2.5-pro","stats":{"total_tokens":15500,"input_tokens":15000,"output_tokens":500,"cached":10000}}`))
	if len(resEvs) != 2 || resEvs[0].Type != core.EventWorkerUsage || resEvs[1].Type != core.EventSystemNotice {
		t.Fatalf("expected usage + terminal notice on result, got %+v", resEvs)
	}
	var u usageEventPayload
	if err := json.Unmarshal(resEvs[0].Payload, &u); err != nil {
		t.Fatal(err)
	}
	if u.UncachedInput != 5000 || u.CacheRead != 10000 || u.Output != 500 || u.TotalTokens != 15500 || u.ContextWindow != 1_000_000 {
		t.Fatalf("unexpected gemini usage payload: %+v", u)
	}
	if classifyNoticeOutcome(resEvs[1].Payload) != "completed" {
		t.Fatalf("expected completed outcome, got %s", string(resEvs[1].Payload))
	}

	// 8. result (error) -> failed terminal notice
	failResEvs, _ := d.ParseLine([]byte(`{"type":"result","status":"error","error":{"type":"APIError","message":"invalid api key"}}`))
	if len(failResEvs) != 1 || failResEvs[0].Type != core.EventSystemNotice || classifyNoticeOutcome(failResEvs[0].Payload) != "failed" || !strings.Contains(string(failResEvs[0].Payload), "invalid api key") {
		t.Fatalf("unexpected failed result: %+v", failResEvs)
	}
}

func TestGeminiDriverNativeResumeCommand(t *testing.T) {
	d := &GeminiDriver{Binary: "gemini"}
	if _, err := d.NativeResumeCommand("/repo/app", ""); err == nil {
		t.Fatalf("expected error when nativeSessionID is empty")
	}
	cmd, err := d.NativeResumeCommand("/repo/app", "gem-42")
	if err != nil {
		t.Fatalf("NativeResumeCommand error: %v", err)
	}
	if cmd.Adapter != "gemini" || cmd.Command != "gemini" || cmd.Workdir != "/repo/app" || strings.Join(cmd.Args, " ") != "--resume gem-42" {
		t.Fatalf("unexpected native resume command: %+v", cmd)
	}
}

func TestGeminiAdapterEndToEndContractWithMockBinary(t *testing.T) {
	dir := t.TempDir()
	mockGemini := filepath.Join(dir, "gemini")
	script := `#!/bin/sh
echo '{"type":"init","session_id":"gem-live-99"}'
echo '{"type":"tool_use","tool_id":"t1","tool_name":"run_shell_command","parameters":{"command":"ls -la"}}'
echo '{"type":"tool_result","tool_id":"t1","tool_name":"run_shell_command","status":"success","output":"main.go"}'
echo '{"type":"message","role":"assistant","content":"All checks passed."}'
echo '{"type":"result","status":"success","stats":{"total_tokens":1200,"input_tokens":1000,"output_tokens":200,"cached":400}}'
`
	if err := os.WriteFile(mockGemini, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AXON_GEMINI_PROTOCOL", "")
	adapter := NewGeminiAdapter(mockGemini)
	defer func() { _ = adapter.Close() }()

	h, err := adapter.Start(context.Background(), worker.StartWorkerReq{
		SessionID: "sess_gem_e2e",
		Workdir:   dir,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = h.Close() }()

	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "check repo"}); err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}

	var gotDelta, gotToolCall, gotToolRes, gotUsage, gotCompleted bool
	deadline := time.After(5 * time.Second)
	for !gotCompleted {
		select {
		case ev, ok := <-h.Events():
			if !ok {
				t.Fatalf("Events closed before completion")
			}
			switch ev.Type {
			case core.EventWorkerDelta:
				if strings.Contains(string(ev.Payload), "All checks passed.") {
					gotDelta = true
				}
			case core.EventWorkerToolCall:
				gotToolCall = true
			case core.EventWorkerToolResult:
				gotToolRes = true
			case core.EventWorkerUsage:
				gotUsage = true
			case core.EventSystemNotice:
				if classifyNoticeOutcome(ev.Payload) == "completed" {
					gotCompleted = true
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for gemini turn completion")
		}
	}
	if !gotDelta || !gotToolCall || !gotToolRes || !gotUsage {
		t.Fatalf("missing expected events: delta=%v toolCall=%v toolRes=%v usage=%v", gotDelta, gotToolCall, gotToolRes, gotUsage)
	}
	if h.NativeSessionID() != "gem-live-99" {
		t.Fatalf("expected NativeSessionID=gem-live-99, got %q", h.NativeSessionID())
	}

	// Verify Close is idempotent and Prompt after Close returns error.
	if err := h.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
	if err := h.Prompt(context.Background(), worker.PromptInput{Text: "after close"}); err == nil {
		t.Fatalf("expected error on Prompt after Close")
	}
}

func TestDiscoverGeminiCatalogReadsSettingsAndFallsBack(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	// Without settings.json -> returns public Google Gemini models.
	cat := discoverGeminiCatalog()
	if cat.DefaultModel != "gemini-2.5-pro" || len(cat.Models) < 3 {
		t.Fatalf("unexpected fallback gemini catalog: %+v", cat)
	}

	// With ~/.gemini/settings.json configuring model.name -> overrides DefaultModel.
	if err := os.MkdirAll(filepath.Join(tmpHome, ".gemini"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpHome, ".gemini", "settings.json"), []byte(`{"model":{"name":"gemini-2.5-flash"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cat2 := discoverGeminiCatalog()
	if cat2.DefaultModel != "gemini-2.5-flash" {
		t.Fatalf("expected DefaultModel=gemini-2.5-flash from settings.json, got %q", cat2.DefaultModel)
	}
}
