package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

// AgyStepDetail holds rich per-step tool invocation and execution output recovered from
// agy's native `~/.gemini/antigravity-cli/brain/<cid>/.system_generated/logs/transcript.jsonl`.
type AgyStepDetail struct {
	ToolName   string
	Command    string
	Path       string
	Summary    string
	Args       map[string]any
	Output     string
	Error      string
	ExitCode   *int
	DurationMs int64
}

type agyTranscriptCacheEntry struct {
	path  string
	modNs int64
	size  int64
	steps map[int]AgyStepDetail
}

var (
	agyCacheMu sync.Mutex
	agyCache   = make(map[string]*agyTranscriptCacheEntry)
)

// LookupAgyStepDetail returns cached per-step tool args & output for an agy conversation step.
func LookupAgyStepDetail(conversationID string, stepIndex int) (AgyStepDetail, bool) {
	if conversationID == "" || stepIndex <= 0 {
		return AgyStepDetail{}, false
	}
	steps := LoadAgyTranscriptSteps(conversationID)
	if len(steps) == 0 {
		return AgyStepDetail{}, false
	}
	det, ok := steps[stepIndex]
	return det, ok
}

// LoadAgyTranscriptSteps loads (with mtime+size caching) all tool calls and execution results
// indexed by step_index from agy's native transcript.jsonl.
func LoadAgyTranscriptSteps(conversationID string) map[int]AgyStepDetail {
	if strings.TrimSpace(conversationID) == "" {
		return nil
	}
	path := findAgyTranscriptPath(conversationID)
	if path == "" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return nil
	}
	modNs := info.ModTime().UnixNano()
	size := info.Size()

	agyCacheMu.Lock()
	if ent, ok := agyCache[conversationID]; ok && ent.path == path && ent.modNs == modNs && ent.size == size {
		steps := ent.steps
		agyCacheMu.Unlock()
		return steps
	}
	agyCacheMu.Unlock()

	steps := parseAgyTranscriptStepsFile(path)
	agyCacheMu.Lock()
	if len(agyCache) > 64 {
		agyCache = make(map[string]*agyTranscriptCacheEntry)
	}
	agyCache[conversationID] = &agyTranscriptCacheEntry{
		path:  path,
		modNs: modNs,
		size:  size,
		steps: steps,
	}
	agyCacheMu.Unlock()
	return steps
}

func findAgyTranscriptPath(conversationID string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	candidates := []string{
		filepath.Join(home, ".gemini", "antigravity-cli", "brain", conversationID, ".system_generated", "logs", "transcript.jsonl"),
		filepath.Join(home, ".gemini", "antigravity", "brain", conversationID, ".system_generated", "logs", "transcript.jsonl"),
	}
	var best string
	var bestMod int64
	for _, cand := range candidates {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() && info.Size() > 0 {
			if best == "" || info.ModTime().UnixNano() > bestMod {
				best = cand
				bestMod = info.ModTime().UnixNano()
			}
		}
	}
	return best
}

func parseAgyTranscriptStepsFile(path string) map[int]AgyStepDetail {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	steps := make(map[int]AgyStepDetail)
	reader := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && trimmed[0] == '{' {
				if bytes.Contains(trimmed, []byte(`"PLANNER_RESPONSE"`)) || bytes.Contains(trimmed, []byte(`"GENERIC"`)) {
					var row struct {
						StepIndex int    `json:"step_index"`
						Type      string `json:"type"`
						Status    string `json:"status"`
						Content   string `json:"content"`
						Error     string `json:"error"`
						ExitCode  *int   `json:"exit_code"`
						ToolCalls []struct {
							Name string         `json:"name"`
							Args map[string]any `json:"args"`
						} `json:"tool_calls"`
					}
					if json.Unmarshal(trimmed, &row) == nil {
						switch row.Type {
						case "PLANNER_RESPONSE":
							for i, tc := range row.ToolCalls {
								targetStep := row.StepIndex + 1 + i
								det := steps[targetStep]
								det.ToolName = tc.Name
								normArgs := unquoteAgyArgs(tc.Args)
								det.Args = normArgs
								if cmd := firstStringArg(normArgs, "CommandLine", "command_line", "command", "cmd"); cmd != "" {
									det.Command = cmd
								}
								if p := firstStringArg(normArgs, "Path", "TargetFile", "AbsolutePath", "path", "file_path", "SearchPath", "DirectoryPath"); p != "" {
									det.Path = p
								}
								if s := firstStringArg(normArgs, "toolSummary", "summary", "Query", "query", "focus", "Description"); s != "" {
									det.Summary = s
								}
								steps[targetStep] = det
							}
						case "GENERIC":
							if row.StepIndex > 0 {
								det := steps[row.StepIndex]
								if row.ExitCode != nil {
									ec := *row.ExitCode
									det.ExitCode = &ec
								}
								if strings.TrimSpace(row.Error) != "" {
									det.Error = strings.TrimSpace(row.Error)
								}
								cleaned, durMs := parseAgyGenericContent(row.Content)
								if durMs > 0 {
									det.DurationMs = durMs
								}
								if cleaned != "" {
									det.Output = cleaned
								} else if det.Error != "" {
									det.Output = det.Error
								}
								steps[row.StepIndex] = det
							}
						}
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			break
		}
	}
	return steps
}

// unquoteAgyArgs decodes double-JSON-encoded string values found in agy transcript tool_calls args
// (e.g. `"\"git status\""` -> `"git status"`).
func unquoteAgyArgs(raw map[string]any) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		if s, ok := v.(string); ok {
			trimmed := strings.TrimSpace(s)
			if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
				var unquoted string
				if json.Unmarshal([]byte(trimmed), &unquoted) == nil {
					out[k] = unquoted
					continue
				}
			}
		}
		out[k] = v
	}
	return out
}

// parseAgyGenericContent strips the leading `Created At:` / `Completed At:` header lines
// from agy GENERIC step content and returns the clean body plus computed duration in ms.
func parseAgyGenericContent(content string) (string, int64) {
	if strings.TrimSpace(content) == "" {
		return "", 0
	}
	lines := strings.Split(content, "\n")
	var (
		createdAt   time.Time
		completedAt time.Time
		startIdx    int
	)
	for i := 0; i < len(lines) && i < 4; i++ {
		ln := strings.TrimSpace(lines[i])
		if strings.HasPrefix(ln, "Created At:") {
			if ts, err := time.Parse(time.RFC3339, strings.TrimSpace(strings.TrimPrefix(ln, "Created At:"))); err == nil {
				createdAt = ts
			}
			startIdx = i + 1
		} else if strings.HasPrefix(ln, "Completed At:") {
			if ts, err := time.Parse(time.RFC3339, strings.TrimSpace(strings.TrimPrefix(ln, "Completed At:"))); err == nil {
				completedAt = ts
			}
			startIdx = i + 1
		} else {
			break
		}
	}
	var durMs int64
	if !createdAt.IsZero() && !completedAt.IsZero() && !completedAt.Before(createdAt) {
		durMs = completedAt.Sub(createdAt).Milliseconds()
	}
	body := strings.TrimSpace(strings.Join(lines[startIdx:], "\n"))
	return body, durMs
}

// EnrichAgyReplayedEvents populates missing command/path/output/exit_code/duration on historical
// or live agy tool events using the native agy transcript.jsonl.
func EnrichAgyReplayedEvents(conversationID string, events []core.CanonicalEvent) []core.CanonicalEvent {
	if strings.TrimSpace(conversationID) == "" || len(events) == 0 {
		return events
	}
	// Quick check whether any event actually needs enrichment.
	needs := false
	for _, ev := range events {
		if ev.Worker == "agy" && (ev.Type == core.EventWorkerToolCall || ev.Type == core.EventWorkerToolResult) {
			needs = true
			break
		}
	}
	if !needs {
		return events
	}
	steps := LoadAgyTranscriptSteps(conversationID)
	if len(steps) == 0 {
		return events
	}

	out := make([]core.CanonicalEvent, len(events))
	copy(out, events)
	for i := range out {
		ev := &out[i]
		if ev.Worker != "agy" || (ev.Type != core.EventWorkerToolCall && ev.Type != core.EventWorkerToolResult) {
			continue
		}
		var data ToolEventData
		if json.Unmarshal(ev.Payload, &data) != nil {
			continue
		}
		stepIdx, ok := parseStepCallID(data.CallID)
		if !ok {
			continue
		}
		det, ok := steps[stepIdx]
		if !ok {
			continue
		}
		if ev.Type == core.EventWorkerToolCall {
			if data.Command == "" && data.Path == "" && data.Summary == "" {
				ev.Payload = buildToolCallPayload(data.CallID, firstNonEmpty(data.Tool, det.ToolName), det.Args, det.Command, det.Path, det.Summary)
			}
		} else if ev.Type == core.EventWorkerToolResult {
			if data.Output == "" || (data.Command == "" && data.Path == "") {
				outText := data.Output
				if outText == "" {
					outText = det.Output
				}
				cmd := firstNonEmpty(data.Command, det.Command)
				path := firstNonEmpty(data.Path, det.Path)
				sum := firstNonEmpty(data.Summary, det.Summary)
				ec := data.ExitCode
				if ec == nil {
					ec = det.ExitCode
				}
				dur := data.DurationMs
				if dur == 0 {
					dur = det.DurationMs
				}
				ev.Payload = buildToolResultPayload(data.CallID, firstNonEmpty(data.Tool, det.ToolName), cmd, path, sum, outText, data.Status, ec, dur, data.IsPartial)
			}
		}
	}
	return out
}

func parseStepCallID(callID string) (int, bool) {
	if !strings.HasPrefix(callID, "step_") {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(callID, "step_"))
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}
