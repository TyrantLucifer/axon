package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

func TestCodexParserRealTranscript(t *testing.T) {
	d := &CodexDriver{Binary: "codex"}

	_, tid := d.ParseLine([]byte(`{"type":"thread.started","thread_id":"01a24fd4-a173-75f1-9158-d5cf77d15975"}`))
	if tid != "01a24fd4-a173-75f1-9158-d5cf77d15975" {
		t.Fatalf("expected thread_id, got %q", tid)
	}

	evs, _ := d.ParseLine([]byte(`{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"OK"}}`))
	if len(evs) != 1 || evs[0].Type != core.EventWorkerDelta || !strings.Contains(string(evs[0].Payload), "OK") {
		t.Fatalf("unexpected codex delta event: %+v", evs)
	}
}

func TestGeminiParserRealTranscript(t *testing.T) {
	d := &GeminiDriver{Binary: "gemini"}

	_, sid := d.ParseLine([]byte(`{"type":"init","session_id":"gem-sess-1234"}`))
	if sid != "gem-sess-1234" {
		t.Fatalf("expected session_id, got %q", sid)
	}

	evs, _ := d.ParseLine([]byte(`{"type":"message","role":"assistant","content":"OK","delta":true}`))
	if len(evs) != 1 || evs[0].Type != core.EventWorkerDelta || !strings.Contains(string(evs[0].Payload), "OK") {
		t.Fatalf("unexpected gemini delta event: %+v", evs)
	}
}

func TestAgyParserRealTranscript(t *testing.T) {
	d := &AgyDriver{Binary: "agy"}

	_, cid := d.ParseLine([]byte(`{"event":"init","conversation_id":"dfe2a5f9-71dc-4201-b45e-b4b570de3755"}`))
	if cid != "dfe2a5f9-71dc-4201-b45e-b4b570de3755" {
		t.Fatalf("expected conversation_id, got %q", cid)
	}

	evs, _ := d.ParseLine([]byte(`{"event":"step_update","step_update":{"conversation_id":"dfe2a5f9-71dc-4201-b45e-b4b570de3755","step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"OK"}}`))
	if len(evs) != 1 || evs[0].Type != core.EventWorkerDelta || !strings.Contains(string(evs[0].Payload), "OK") {
		t.Fatalf("unexpected agy delta event: %+v", evs)
	}
}

func TestDSHParserRealTranscript(t *testing.T) {
	d := &DSHDriver{Binary: "dsh"}

	_, sid := d.ParseLine([]byte(`{"type":"session","sessionId":"session-070bbb9f-f0e1-49d5-bc6d-88ae7d607d91"}`))
	if sid != "session-070bbb9f-f0e1-49d5-bc6d-88ae7d607d91" {
		t.Fatalf("expected dsh sessionId, got %q", sid)
	}

	evs, _ := d.ParseLine([]byte(`{"type":"final","text":"Done!"}`))
	if len(evs) != 2 || evs[0].Type != core.EventWorkerDelta || evs[1].Type != core.EventSystemNotice {
		t.Fatalf("unexpected dsh final events: %+v", evs)
	}

	// Empty final after an error status must NOT emit a misleading "turn completed".
	errEvs, _ := d.ParseLine([]byte(`{"type":"status","phase":"turn_end","reason":{"kind":"error","error":{"code":"RATE_LIMIT","message":"quota exceeded"}}}`))
	if len(errEvs) != 1 || errEvs[0].Type != core.EventSystemNotice || !strings.Contains(string(errEvs[0].Payload), "RATE_LIMIT") {
		t.Fatalf("expected dsh error notice, got %+v", errEvs)
	}
	emptyFinal, _ := d.ParseLine([]byte(`{"type":"final","text":""}`))
	if len(emptyFinal) != 0 {
		t.Fatalf("expected empty final to emit 0 events, got %+v", emptyFinal)
	}
}

func TestPiParserRealTranscript(t *testing.T) {
	d := &PiDriver{Binary: "pi"}

	_, sid := d.ParseLine([]byte(`{"type":"session","version":3,"id":"01a24fd4-f1f5-75ae-b06f-cb77442e1470"}`))
	if sid != "01a24fd4-f1f5-75ae-b06f-cb77442e1470" {
		t.Fatalf("expected pi session id, got %q", sid)
	}

	evs, _ := d.ParseLine([]byte(`{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"OK"}]}}`))
	if len(evs) != 1 || evs[0].Type != core.EventWorkerDelta || !strings.Contains(string(evs[0].Payload), "OK") {
		t.Fatalf("unexpected pi turn_end event: %+v", evs)
	}

	// Ensure agent_end does not duplicate the reply already emitted on turn_end.
	dup, _ := d.ParseLine([]byte(`{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"OK"}]}]}`))
	if len(dup) != 0 {
		t.Fatalf("expected agent_end to emit 0 events to avoid duplicates, got %+v", dup)
	}

	if got := normalizePiSessionID("2026-12-07T09-38-02-630Z_01a24fde-0f05-72ab-bbdc-a31c86860f3a"); got != "01a24fde-0f05-72ab-bbdc-a31c86860f3a" {
		t.Fatalf("expected stripped Pi UUID, got %q", got)
	}
}

func TestRichToolCallAndResultParsing(t *testing.T) {
	// 1. Pi: tool_execution_start + tool_execution_update + tool_execution_end
	pi := &PiDriver{Binary: "pi"}
	startEvs, _ := pi.ParseLine([]byte(`{"type":"tool_execution_start","toolCallId":"tc_1","toolName":"bash","args":{"command":"git status -s"}}`))
	if len(startEvs) != 1 || startEvs[0].Type != core.EventWorkerToolCall {
		t.Fatalf("expected pi tool call, got %+v", startEvs)
	}
	var startData ToolEventData
	_ = json.Unmarshal(startEvs[0].Payload, &startData)
	if startData.CallID != "tc_1" || startData.Command != "git status -s" || startData.Category != "shell" || startData.Status != "running" {
		t.Fatalf("unexpected pi start payload: %+v", startData)
	}

	updEvs, _ := pi.ParseLine([]byte(`{"type":"tool_execution_update","toolCallId":"tc_1","toolName":"bash","args":{"command":"git status -s"},"partialResult":{"content":[{"type":"text","text":"M web/src/App.tsx"}]}}`))
	if len(updEvs) != 1 || updEvs[0].Type != core.EventWorkerToolResult {
		t.Fatalf("expected pi partial result, got %+v", updEvs)
	}
	var updData ToolEventData
	_ = json.Unmarshal(updEvs[0].Payload, &updData)
	if !updData.IsPartial || updData.Status != "running" || updData.Output != "M web/src/App.tsx" {
		t.Fatalf("unexpected pi partial payload: %+v", updData)
	}

	endEvs, _ := pi.ParseLine([]byte(`{"type":"tool_execution_end","toolCallId":"tc_1","toolName":"bash","result":{"content":[{"type":"text","text":"M web/src/App.tsx\nM internal/worker/cli/pi.go"}],"details":{"exitCode":0}},"isError":false,"durationMs":142}`))
	if len(endEvs) != 1 || endEvs[0].Type != core.EventWorkerToolResult {
		t.Fatalf("expected pi tool end, got %+v", endEvs)
	}
	var endData ToolEventData
	_ = json.Unmarshal(endEvs[0].Payload, &endData)
	if endData.CallID != "tc_1" || endData.Status != "success" || endData.DurationMs != 142 || endData.ExitCode == nil || *endData.ExitCode != 0 || !strings.Contains(endData.Output, "pi.go") {
		t.Fatalf("unexpected pi end payload: %+v", endData)
	}

	// 2. Codex: command_execution started + completed with exit_code & stripped summary
	codex := &CodexDriver{Binary: "codex"}
	cxStart, _ := codex.ParseLine([]byte(`{"type":"item.started","item":{"id":"item_2","type":"command_execution","command":"/bin/zsh -lc 'echo AXON_TOOL_PROBE'","aggregated_output":"","exit_code":null,"status":"in_progress"}}`))
	var cxStartData ToolEventData
	_ = json.Unmarshal(cxStart[0].Payload, &cxStartData)
	if cxStartData.CallID != "item_2" || cxStartData.Summary != "echo AXON_TOOL_PROBE" {
		t.Fatalf("unexpected codex start payload: %+v", cxStartData)
	}
	cxEnd, _ := codex.ParseLine([]byte(`{"type":"item.completed","item":{"id":"item_2","type":"command_execution","command":"/bin/zsh -lc 'echo AXON_TOOL_PROBE'","aggregated_output":"AXON_TOOL_PROBE\n","exit_code":0,"status":"completed"}}`))
	var cxEndData ToolEventData
	_ = json.Unmarshal(cxEnd[0].Payload, &cxEndData)
	if cxEndData.CallID != "item_2" || cxEndData.Status != "success" || cxEndData.ExitCode == nil || *cxEndData.ExitCode != 0 || cxEndData.Output != "AXON_TOOL_PROBE\n" {
		t.Fatalf("unexpected codex end payload: %+v", cxEndData)
	}

	// 3. Gemini: tool_use + tool_result
	gem := &GeminiDriver{Binary: "gemini"}
	gemStart, _ := gem.ParseLine([]byte(`{"type":"tool_use","tool_id":"s1","tool_name":"read_file","parameters":{"path":"/home/u/repo/main.go"}}`))
	var gemStartData ToolEventData
	_ = json.Unmarshal(gemStart[0].Payload, &gemStartData)
	if gemStartData.CallID != "s1" || gemStartData.Category != "read" || gemStartData.Path != "/home/u/repo/main.go" {
		t.Fatalf("unexpected gemini start payload: %+v", gemStartData)
	}
	gemEnd, _ := gem.ParseLine([]byte(`{"type":"tool_result","tool_id":"s1","tool_name":"read_file","status":"success","output":"package main"}`))
	var gemEndData ToolEventData
	_ = json.Unmarshal(gemEnd[0].Payload, &gemEndData)
	if gemEndData.CallID != "s1" || gemEndData.Status != "success" || gemEndData.Output != "package main" {
		t.Fatalf("unexpected gemini end payload: %+v", gemEndData)
	}
}

func TestDriverBuildTurnModelAndThinkingFlags(t *testing.T) {
	req := worker.StartWorkerReq{Model: "gpt-5.4", ThinkingLevel: "xhigh"}
	codexSpec := (&CodexDriver{Binary: "codex"}).BuildTurn(req, "", "hi")
	joinedCodex := strings.Join(codexSpec.Args, " ")
	if !strings.Contains(joinedCodex, "-m gpt-5.4") || !strings.Contains(joinedCodex, `model_reasoning_effort="xhigh"`) {
		t.Fatalf("unexpected codex args: %v", codexSpec.Args)
	}

	piSpec := (&PiDriver{Binary: "pi"}).BuildTurn(worker.StartWorkerReq{Model: "deepseek/deepseek-chat", ThinkingLevel: "low"}, "sid1", "hi")
	joinedPi := strings.Join(piSpec.Args, " ")
	if !strings.Contains(joinedPi, "--model deepseek/deepseek-chat") || !strings.Contains(joinedPi, "--thinking low") {
		t.Fatalf("unexpected pi args: %v", piSpec.Args)
	}

	gemSpec := (&GeminiDriver{Binary: "gemini"}).BuildTurn(worker.StartWorkerReq{Model: "gemini-2.5-pro"}, "", "hi")
	joinedGem := strings.Join(gemSpec.Args, " ")
	if !strings.Contains(joinedGem, "--model gemini-2.5-pro") || !strings.Contains(joinedGem, "--yolo") || !strings.Contains(joinedGem, "--output-format stream-json") {
		t.Fatalf("unexpected gemini args: %v", gemSpec.Args)
	}

	claudeSpec := (&ClaudeDriver{Binary: "claude"}).BuildTurn(worker.StartWorkerReq{Model: "sonnet"}, "", "hi")
	joinedClaude := strings.Join(claudeSpec.Args, " ")
	if !strings.Contains(joinedClaude, "--dangerously-skip-permissions") || !strings.Contains(joinedClaude, "--model sonnet") {
		t.Fatalf("unexpected claude args: %v", claudeSpec.Args)
	}

	agySpec := (&AgyDriver{Binary: "agy"}).BuildTurn(worker.StartWorkerReq{Model: "gemini-2.5-pro", ThinkingLevel: "high"}, "", "hi")
	joinedAgy := strings.Join(agySpec.Args, " ")
	if !strings.Contains(joinedAgy, "--model=gemini-2.5-pro") || !strings.Contains(joinedAgy, "--effort=high") {
		t.Fatalf("unexpected agy args: %v", agySpec.Args)
	}

	dshSpec := (&DSHDriver{Binary: "dsh"}).BuildTurn(worker.StartWorkerReq{}, "sid-dsh", "hi")
	joinedDSH := strings.Join(dshSpec.Args, " ")
	if !strings.Contains(joinedDSH, "--profile headless") || !strings.Contains(joinedDSH, "--session-id sid-dsh") {
		t.Fatalf("unexpected dsh args: %v", dshSpec.Args)
	}
}

func TestCodexMediaGenerationParsing(t *testing.T) {
	tmp := t.TempDir()
	imgPath := filepath.Join(tmp, "cat.png")
	if err := os.WriteFile(imgPath, []byte("fake-png-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	rolloutPath := filepath.Join(tmp, "rollout-test.jsonl")
	line := `{"timestamp":"2026-12-15T02:25:26Z","type":"event_msg","payload":{"type":"item_completed","completed_at_ms":1797301526649,"item":{"type":"Extension","kind":"image_gen.generation","id":"exec-1","status":"completed","revisedPrompt":"雨夜橘猫拉面摊","savedPath":` + string(marshalPayload(imgPath)) + `}}}`
	if err := os.WriteFile(rolloutPath, []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	items := parseCodexRolloutMediaFile(rolloutPath)
	if len(items) != 1 || items[0].Kind != "image" || items[0].Path != imgPath || items[0].Prompt != "雨夜橘猫拉面摊" {
		t.Fatalf("unexpected parsed codex media: %+v", items)
	}

	// Also verify direct codex exec --json Extension item parsing.
	d := &CodexDriver{Binary: "codex"}
	evs, _ := d.ParseLine([]byte(`{"type":"item.completed","item":{"id":"exec-2","type":"extension","kind":"video_gen.generation","saved_path":"/tmp/demo.mp4","revised_prompt":"cinematic rain"}}`))
	if len(evs) != 1 || evs[0].Type != core.EventWorkerMedia {
		t.Fatalf("expected EventWorkerMedia, got %+v", evs)
	}
	var md MediaEventData
	_ = json.Unmarshal(evs[0].Payload, &md)
	if md.Kind != "video" || md.Path != "/tmp/demo.mp4" || md.Prompt != "cinematic rain" {
		t.Fatalf("unexpected media payload: %+v", md)
	}
}

func TestCodexBuildTurnImageAttachments(t *testing.T) {
	req := worker.StartWorkerReq{
		TurnImagePaths: []string{"/tmp/a.png", "/tmp/b.jpg"},
	}
	d := &CodexDriver{Binary: "codex"}

	// Initial exec turn
	initSpec := d.BuildTurn(req, "", "describe these")
	initJoined := strings.Join(initSpec.Args, " ")
	if !strings.Contains(initJoined, "-i /tmp/a.png -i /tmp/b.jpg") {
		t.Fatalf("expected -i flags on initial codex exec, got: %v", initSpec.Args)
	}

	// Resume turn
	resumeSpec := d.BuildTurn(req, "thread-123", "compare them")
	resumeJoined := strings.Join(resumeSpec.Args, " ")
	if !strings.Contains(resumeJoined, "exec resume") || !strings.Contains(resumeJoined, "-i /tmp/a.png -i /tmp/b.jpg") {
		t.Fatalf("expected -i flags on codex exec resume, got: %v", resumeSpec.Args)
	}
}

func TestClaudeResultParsesModelUsageContextWindow(t *testing.T) {
	p := newClaudeTurnParser()
	line := []byte(`{"type":"result","subtype":"success","session_id":"s1","total_cost_usd":0.06,"usage":{"input_tokens":12207,"output_tokens":20,"cache_read_input_tokens":0,"cache_creation_input_tokens":0},"modelUsage":{"claude-sonnet-4-5":{"inputTokens":12207,"outputTokens":20,"contextWindow":1000000,"maxOutputTokens":32000,"canonicalModel":"claude-sonnet-4-5"}}}`)
	evs, sid := p.ParseLine(line)
	if sid != "s1" {
		t.Fatalf("expected session_id s1, got %q", sid)
	}
	var foundUsage bool
	for _, ev := range evs {
		if ev.Type == core.EventWorkerUsage {
			foundUsage = true
			var u struct {
				Model         string `json:"model"`
				ContextWindow int64  `json:"context_window"`
			}
			if err := json.Unmarshal(ev.Payload, &u); err != nil {
				t.Fatal(err)
			}
			if u.Model != "claude-sonnet-4-5" || u.ContextWindow != 1_000_000 {
				t.Fatalf("expected model=claude-sonnet-4-5 context_window=1000000, got %+v", u)
			}
		}
	}
	if !foundUsage {
		t.Fatalf("expected EventWorkerUsage from claude result line, got %+v", evs)
	}
}

func TestDiscoverClaudeCatalogCustomProvider(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	if err := os.MkdirAll(filepath.Join(tmpHome, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmpHome, ".axon"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpHome, ".claude", "settings.json"), []byte(`{
		"env": {
			"ANTHROPIC_BASE_URL": "https://anthropic.example.com",
			"ANTHROPIC_MODEL": "custom-sonnet"
		}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpHome, ".axon", "providers.json"), []byte(`{
		"providers": [{
			"id": "custom-anthropic",
			"name": "Custom Anthropic",
			"base_url": "https://anthropic.example.com",
			"models": [
				{"id": "deepseek-chat", "name": "DeepSeek Chat"},
				{"id": "custom-sonnet", "name": "Custom Sonnet"}
			]
		}]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cat := discoverClaudeCatalog()
	if cat.DefaultModel != "custom-sonnet" {
		t.Fatalf("expected default model custom-sonnet, got %q", cat.DefaultModel)
	}
	if len(cat.Models) != 2 {
		t.Fatalf("expected 2 models from matched provider, got %+v", cat.Models)
	}
}
