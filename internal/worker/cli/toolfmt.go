package cli

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

// ToolEventData is the normalized payload emitted for worker.tool_call and worker.tool_result
// across all CLI drivers (claude, codex, pi, gemini).
type ToolEventData struct {
	CallID     string         `json:"call_id,omitempty"`
	Tool       string         `json:"tool"`
	Category   string         `json:"category,omitempty"`
	Title      string         `json:"title,omitempty"`
	Summary    string         `json:"summary,omitempty"`
	Command    string         `json:"command,omitempty"`
	Path       string         `json:"path,omitempty"`
	Args       map[string]any `json:"args,omitempty"`
	Output     string         `json:"output,omitempty"`
	Status     string         `json:"status,omitempty"`
	ExitCode   *int           `json:"exit_code,omitempty"`
	DurationMs int64          `json:"duration_ms,omitempty"`
	IsPartial  bool           `json:"is_partial,omitempty"`
}

func isAskQuestionToolName(lower string) bool {
	switch lower {
	case "ask_question", "ask_user_question", "askuserquestion", "request_user_input":
		return true
	default:
		return false
	}
}

func isGenericQuestionSummary(summary, toolName string) bool {
	s := strings.ToLower(strings.TrimSpace(summary))
	if s == "" {
		return true
	}
	t := strings.ToLower(strings.TrimSpace(toolName))
	return s == t || s == "run "+t || s == "call "+t || s == "调用工具"
}

func summarizeAskQuestionArgs(args map[string]any) string {
	if args == nil {
		return ""
	}
	rawQs, ok := args["questions"].([]any)
	if !ok || len(rawQs) == 0 {
		return ""
	}
	var firstQ string
	count := 0
	for _, item := range rawQs {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		q := firstStringArg(m, "question", "prompt", "text", "title")
		if q == "" {
			continue
		}
		count++
		if firstQ == "" {
			firstQ = strings.ReplaceAll(q, "\n", " ")
		}
	}
	if count == 0 {
		return ""
	}
	if count == 1 {
		return truncateMsg(firstQ, 100)
	}
	return fmt.Sprintf("%d 个待确认问题 · %s", count, truncateMsg(firstQ, 80))
}

func classifyTool(toolName string) (category, title string) {
	lower := strings.ToLower(strings.TrimSpace(toolName))
	switch {
	case isAskQuestionToolName(lower):
		return "question", "向用户确认"
	case lower == "bash" || lower == "shell" || lower == "command_execution" || lower == "run_command" || lower == "exec_command" || lower == "terminal" || strings.Contains(lower, "bash") || strings.Contains(lower, "shell"):
		return "shell", "执行命令"
	case lower == "read" || lower == "read_file" || lower == "view_file" || lower == "view_file_outline" || lower == "view_code_item" || lower == "cat":
		return "read", "读取文件"
	case lower == "edit" || lower == "edit_file" || lower == "write" || lower == "write_file" || lower == "apply_patch" || lower == "file_change" || lower == "replace_file_content" || lower == "multi_replace_file_content":
		if strings.Contains(lower, "write") {
			return "edit", "写入文件"
		}
		return "edit", "编辑文件"
	case lower == "grep" || lower == "grep_search" || lower == "find" || lower == "find_by_name" || lower == "glob" || lower == "ls" || lower == "list_dir" || lower == "search":
		if lower == "ls" || lower == "list_dir" {
			return "search", "浏览目录"
		}
		return "search", "搜索代码"
	case strings.Contains(lower, "web") || lower == "fetch" || lower == "read_url":
		return "web", "联网检索"
	case strings.Contains(lower, "mcp") || strings.HasPrefix(lower, "memory_") || lower == "session_recall":
		return "mcp", "调用 MCP"
	default:
		return "other", "调用工具"
	}
}

func buildToolCallPayload(callID, toolName string, args map[string]any, command, path, summary string) json.RawMessage {
	cat, title := classifyTool(toolName)
	if command == "" && args != nil {
		command = firstStringArg(args, "command", "cmd", "CommandLine", "script")
	}
	if path == "" && args != nil {
		path = firstStringArg(args, "path", "file_path", "filePath", "Path", "TargetFile", "AbsolutePath", "SearchPath", "DirectoryPath")
	}
	if cat == "question" && isGenericQuestionSummary(summary, toolName) {
		if qSummary := summarizeAskQuestionArgs(args); qSummary != "" {
			summary = qSummary
		}
	}
	if summary == "" {
		switch {
		case command != "":
			summary = cleanCommandSummary(command)
		case path != "":
			summary = compactPathSummary(path, args)
		case args != nil:
			if q := firstStringArg(args, "pattern", "query", "Query", "url", "Url", "topic"); q != "" {
				summary = truncateMsg(q, 100)
			} else if len(args) > 0 {
				if b, err := json.Marshal(args); err == nil {
					summary = truncateMsg(string(b), 100)
				}
			}
		}
	}

	ev := ToolEventData{
		CallID:   callID,
		Tool:     toolName,
		Category: cat,
		Title:    title,
		Summary:  truncateMsg(summary, 140),
		Command:  truncateMsg(command, 2000),
		Path:     path,
		Args:     trimArgsMap(args),
		Status:   "running",
	}
	return marshalPayload(ev)
}

func buildToolResultPayload(callID, toolName, command, path, summary, output, status string, exitCode *int, durationMs int64, isPartial bool) json.RawMessage {
	cat, title := classifyTool(toolName)
	if summary == "" {
		if command != "" {
			summary = cleanCommandSummary(command)
		} else if path != "" {
			summary = compactPathSummary(path, nil)
		}
	}
	if status == "" {
		if isPartial {
			status = "running"
		} else if exitCode != nil && *exitCode != 0 {
			status = "error"
		} else {
			status = "success"
		}
	}

	ev := ToolEventData{
		CallID:     callID,
		Tool:       toolName,
		Category:   cat,
		Title:      title,
		Summary:    truncateMsg(summary, 140),
		Command:    truncateMsg(command, 2000),
		Path:       path,
		Output:     truncateMsg(output, 8000),
		Status:     status,
		ExitCode:   exitCode,
		DurationMs: durationMs,
		IsPartial:  isPartial,
	}
	return marshalPayload(ev)
}

func firstStringArg(args map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := args[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func cleanCommandSummary(cmd string) string {
	s := strings.TrimSpace(cmd)
	// Strip shell wrapper like `/bin/zsh -lc '...'` or `/bin/bash -lc "..."` for a clean 1-line summary.
	for _, prefix := range []string{"/bin/zsh -lc ", "/bin/bash -lc ", "bash -lc ", "sh -c "} {
		if strings.HasPrefix(s, prefix) {
			inner := strings.TrimSpace(strings.TrimPrefix(s, prefix))
			if len(inner) >= 2 && ((inner[0] == '\'' && inner[len(inner)-1] == '\'') || (inner[0] == '"' && inner[len(inner)-1] == '"')) {
				s = inner[1 : len(inner)-1]
			} else {
				s = inner
			}
			break
		}
	}
	s = strings.ReplaceAll(s, "\n", " ; ")
	return truncateMsg(s, 120)
}

func compactPathSummary(path string, args map[string]any) string {
	p := strings.TrimSpace(path)
	if p == "" {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(p), "/")
	if len(parts) > 3 {
		p = strings.Join(parts[len(parts)-3:], "/")
	}
	if args != nil {
		if offset, ok := numberArg(args, "offset", "StartLine", "start_line"); ok {
			if limit, ok2 := numberArg(args, "limit", "EndLine", "end_line"); ok2 {
				return fmt.Sprintf("%s (L%d +%d)", p, offset, limit)
			}
			return fmt.Sprintf("%s (L%d)", p, offset)
		}
		if pat := firstStringArg(args, "pattern", "query", "Query"); pat != "" {
			return fmt.Sprintf("%s · %s", p, truncateMsg(pat, 48))
		}
	}
	return p
}

func numberArg(args map[string]any, keys ...string) (int, bool) {
	for _, k := range keys {
		if v, ok := args[k]; ok {
			switch n := v.(type) {
			case float64:
				return int(n), true
			case int:
				return n, true
			}
		}
	}
	return 0, false
}

func trimArgsMap(args map[string]any) map[string]any {
	if len(args) == 0 {
		return nil
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		if s, ok := v.(string); ok {
			out[k] = truncateMsg(s, 1500)
		} else {
			out[k] = v
		}
	}
	return out
}

func extractAnyText(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		if content, ok := x["content"]; ok {
			return extractAnyText(content)
		}
		for _, k := range []string{"text", "output", "stdout", "stderr", "message", "error"} {
			if s, ok := x[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		if b, err := json.MarshalIndent(x, "", "  "); err == nil {
			return string(b)
		}
	case []any:
		var parts []string
		for _, item := range x {
			if txt := extractAnyText(item); txt != "" {
				parts = append(parts, txt)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}
