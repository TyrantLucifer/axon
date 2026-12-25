package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxHandoffEvents = 40
	// HandoffHeading is the canonical Markdown heading emitted by CompileHandoff.
	HandoffHeading = "# Axon Session Handoff"
)

// CompileHandoff builds a concise Markdown handoff briefing from a session's event history and diff.
func CompileHandoff(sess Session, events []CanonicalEvent, diff DiffSnapshot, fromWorker, toWorker string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n", HandoffHeading)
	fmt.Fprintf(&b, "- **Session ID**: `%s`\n", sess.ID)
	fmt.Fprintf(&b, "- **Title**: %s\n", sess.Title)
	fmt.Fprintf(&b, "- **Transition**: `%s` -> `%s`\n", fromWorker, toWorker)
	fmt.Fprintf(&b, "- **Timestamp**: %s\n", time.Now().UTC().Format(time.RFC3339))
	mounts := sess.EffectiveMounts()
	if len(mounts) > 1 {
		b.WriteString("- **Multi-Root Workspace**:\n")
		for _, m := range mounts {
			tag := ""
			if m.Primary {
				tag = "primary"
			}
			if m.Role != "" {
				if tag != "" {
					tag += ", " + m.Role
				} else {
					tag = m.Role
				}
			}
			if tag != "" {
				fmt.Fprintf(&b, "  - `%s` (%s): `%s`\n", m.Name, tag, m.EffectivePath())
			} else {
				fmt.Fprintf(&b, "  - `%s`: `%s`\n", m.Name, m.EffectivePath())
			}
		}
	} else if sess.WorktreePath != "" {
		fmt.Fprintf(&b, "- **Workdir**: `%s` (branch: `%s`)\n", sess.WorktreePath, sess.Branch)
	}

	b.WriteString("\n## Recent Timeline\n\n")
	start := 0
	if len(events) > maxHandoffEvents {
		start = len(events) - maxHandoffEvents
		fmt.Fprintf(&b, "_(Truncated earlier %d events; full history remains in events.jsonl)_\n\n", start)
	}

	for _, ev := range events[start:] {
		summary := summarizeEventPayload(ev)
		if summary == "" {
			continue
		}
		fmt.Fprintf(&b, "- `[#%d %s]` %s\n", ev.Seq, ev.Type, summary)
	}

	if diff.Status != "" || diff.Stat != "" {
		b.WriteString("\n## Working Tree Changes\n\n```text\n")
		if diff.Status != "" {
			b.WriteString(diff.Status)
			b.WriteString("\n")
		}
		if diff.Stat != "" {
			b.WriteString("\n")
			b.WriteString(diff.Stat)
			b.WriteString("\n")
		}
		b.WriteString("```\n")
	}

	b.WriteString("\nContinue seamlessly from the context above without repeating already completed steps.\n")
	return b.String()
}

// WriteHandoffFile persists handoff Markdown into sessionDir/handoff.md.
func WriteHandoffFile(sessionDir, content string) (string, error) {
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		return "", fmt.Errorf("create session dir: %w", err)
	}
	path := filepath.Join(sessionDir, "handoff.md")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return "", fmt.Errorf("write handoff file: %w", err)
	}
	return path, nil
}

// WritePendingHandoffFile persists a one-shot handoff prompt in sessionDir/pending_handoff.md
// so forked sessions retain their conversation context even if axond restarts before the first turn.
func WritePendingHandoffFile(sessionDir, content string) (string, error) {
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		return "", fmt.Errorf("create session dir: %w", err)
	}
	path := filepath.Join(sessionDir, "pending_handoff.md")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return "", fmt.Errorf("write pending handoff file: %w", err)
	}
	return path, nil
}

// ReadPendingHandoffFile reads sessionDir/pending_handoff.md if present and non-empty.
func ReadPendingHandoffFile(sessionDir string) (string, bool) {
	path := filepath.Join(sessionDir, "pending_handoff.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return "", false
	}
	return s, true
}

// ClearPendingHandoffFile removes sessionDir/pending_handoff.md after it has been delivered to a worker.
func ClearPendingHandoffFile(sessionDir string) {
	_ = os.Remove(filepath.Join(sessionDir, "pending_handoff.md"))
}

func summarizeEventPayload(ev CanonicalEvent) string {
	if len(ev.Payload) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(ev.Payload, &m); err != nil {
		return truncate(string(ev.Payload), 240)
	}
	for _, key := range []string{"text", "delta", "summary", "command", "message", "to"} {
		if v, ok := m[key]; ok {
			return truncate(fmt.Sprintf("%v", v), 240)
		}
	}
	return truncate(string(ev.Payload), 240)
}

func truncate(s string, maxLen int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen]) + "..."
}

func truncatePreserveNewlines(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen]) + "..."
}

// ParseInlinePresetDirective parses a leading `@<preset> [task]` or `/delegate <target> [task]`
// directive inside an existing session. Leading `\@...` is treated as an explicit escape so users
// can send literal `@rsi` to the active session without triggering delegation.
func ParseInlinePresetDirective(raw string) (InlinePresetDirective, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return InlinePresetDirective{}, false
	}
	if strings.HasPrefix(trimmed, `\@`) {
		return InlinePresetDirective{
			Escaped:   true,
			CleanText: trimmed[1:],
		}, false
	}

	// 1. Explicit `/delegate <target> [task]`
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "/delegate") {
		rest := trimmed[len("/delegate"):]
		if rest != "" && strings.IndexAny(rest[:1], " \t\r\n") == 0 {
			rest = strings.TrimSpace(rest)
			if rest != "" {
				tok, body := splitFirstToken(rest)
				target := strings.TrimLeft(strings.TrimSpace(tok), "@/")
				target = strings.TrimRight(target, ",，:：")
				if target != "" && !strings.ContainsAny(target, `/\@`) {
					return InlinePresetDirective{
						Kind:   "delegate",
						Target: target,
						Task:   strings.TrimSpace(body),
					}, true
				}
			}
		}
	}

	// 2. Leading `@<preset> [task]`
	if strings.HasPrefix(trimmed, "@") {
		afterAt := trimmed[1:]
		if afterAt == "" {
			return InlinePresetDirective{}, false
		}
		tok, body := splitFirstToken(afterAt)
		// Allow immediate punctuation right after `@rsi` like `@rsi，帮我看下` or `@rsi: 排查问题`.
		cleanTok := tok
		if idx := strings.IndexAny(tok, ",，:："); idx > 0 {
			cleanTok = tok[:idx]
			tail := strings.TrimLeft(tok[idx:], ",，:：")
			if tail != "" {
				if body != "" {
					body = tail + " " + body
				} else {
					body = tail
				}
			}
		}
		cleanTok = strings.TrimSpace(cleanTok)
		if cleanTok == "" || strings.ContainsAny(cleanTok, `/\@`) {
			return InlinePresetDirective{}, false
		}
		return InlinePresetDirective{
			Kind:   "mention",
			Target: cleanTok,
			Task:   strings.TrimSpace(body),
		}, true
	}

	return InlinePresetDirective{}, false
}

func splitFirstToken(s string) (string, string) {
	idx := strings.IndexAny(s, " \t\r\n")
	if idx == -1 {
		return s, ""
	}
	return s[:idx], strings.TrimSpace(s[idx+1:])
}

type delegationTurnDigest struct {
	UserText      string
	Attachments   []string
	AssistantText string
	Notices       []string
}

func coalesceConversationTurns(events []CanonicalEvent, maxUserRunes, maxAssistantRunes int) []delegationTurnDigest {
	var turns []delegationTurnDigest
	var cur *delegationTurnDigest
	var deltaBuf strings.Builder
	var segments []string

	flushSegment := func() {
		if txt := strings.TrimSpace(deltaBuf.String()); txt != "" {
			segments = append(segments, txt)
		}
		deltaBuf.Reset()
	}
	finalizeTurn := func() {
		if cur == nil {
			return
		}
		flushSegment()
		if len(segments) > 0 {
			// Prefer the final substantial assistant segment, falling back to joined text.
			chosen := segments[len(segments)-1]
			if len([]rune(chosen)) < 20 && len(segments) > 1 {
				chosen = strings.Join(segments, "\n")
			}
			cur.AssistantText = truncatePreserveNewlines(chosen, maxAssistantRunes)
		}
		if cur.UserText != "" || len(cur.Attachments) > 0 || cur.AssistantText != "" || len(cur.Notices) > 0 {
			turns = append(turns, *cur)
		}
		cur = nil
		segments = nil
	}

	for _, ev := range events {
		switch ev.Type {
		case EventUserMessage:
			finalizeTurn()
			var p struct {
				Text        string       `json:"text"`
				Attachments []Attachment `json:"attachments"`
			}
			_ = json.Unmarshal(ev.Payload, &p)
			t := &delegationTurnDigest{
				UserText: truncatePreserveNewlines(p.Text, maxUserRunes),
			}
			for _, att := range p.Attachments {
				label := strings.TrimSpace(att.Name)
				if label == "" {
					label = filepath.Base(att.Path)
				}
				if att.Path != "" {
					t.Attachments = append(t.Attachments, fmt.Sprintf("%s (`%s`)", label, att.Path))
				} else if label != "" {
					t.Attachments = append(t.Attachments, label)
				}
			}
			cur = t

		case EventWorkerDelta:
			if cur == nil {
				cur = &delegationTurnDigest{}
			}
			var p struct {
				Delta string `json:"delta"`
			}
			if json.Unmarshal(ev.Payload, &p) == nil && p.Delta != "" {
				deltaBuf.WriteString(p.Delta)
			}

		case EventWorkerToolCall:
			flushSegment()

		case EventSystemNotice:
			if cur == nil {
				continue
			}
			var p struct {
				Message string `json:"message"`
				Outcome string `json:"outcome"`
			}
			if json.Unmarshal(ev.Payload, &p) == nil {
				msg := strings.TrimSpace(p.Message)
				low := strings.ToLower(msg)
				// Keep only meaningful error/interruption/warning notices; drop routine turn-end chatter.
				if msg == "" || low == "turn completed" || strings.HasPrefix(low, "session created") {
					continue
				}
				if p.Outcome == "failed" || p.Outcome == "interrupted" ||
					strings.Contains(low, "error") || strings.Contains(low, "fail") ||
					strings.Contains(msg, "失败") || strings.Contains(msg, "异常") ||
					strings.Contains(msg, "超时") || strings.Contains(msg, "卡住") {
					if len(cur.Notices) < 2 {
						cur.Notices = append(cur.Notices, truncate(msg, 240))
					}
				}
			}
		}
	}
	finalizeTurn()
	return turns
}

func renderTurnsDigest(turns []delegationTurnDigest, maxTurns, maxTotalRunes int) []string {
	var renderedTurns []string
	usedRunes := 0
	for i := len(turns) - 1; i >= 0 && len(renderedTurns) < maxTurns; i-- {
		t := turns[i]
		var tb strings.Builder
		if t.UserText != "" {
			fmt.Fprintf(&tb, "- **用户**: %s\n", t.UserText)
		} else if len(t.Attachments) > 0 {
			tb.WriteString("- **用户**: （发送了附件）\n")
		}
		if len(t.Attachments) > 0 {
			fmt.Fprintf(&tb, "  - 附件: %s\n", strings.Join(t.Attachments, ", "))
		}
		if t.AssistantText != "" {
			fmt.Fprintf(&tb, "- **助手**: %s\n", t.AssistantText)
		}
		for _, n := range t.Notices {
			fmt.Fprintf(&tb, "- **系统提示**: %s\n", n)
		}
		block := strings.TrimSpace(tb.String())
		blockRunes := len([]rune(block))
		if len(renderedTurns) > 0 && usedRunes+blockRunes > maxTotalRunes {
			break
		}
		renderedTurns = append(renderedTurns, block)
		usedRunes += blockRunes
	}
	for i, j := 0, len(renderedTurns)-1; i < j; i, j = i+1, j-1 {
		renderedTurns[i], renderedTurns[j] = renderedTurns[j], renderedTurns[i]
	}
	return renderedTurns
}

// CompileDelegationContext compiles a turn-coalesced snapshot of a parent session's recent
// conversation so a delegated specialist child session receives rich, bounded context instead of
// raw streaming delta fragments.
func CompileDelegationContext(parent Session, events []CanonicalEvent, eventsLogPath string, maxTurns, maxTotalRunes int) string {
	if maxTurns <= 0 {
		maxTurns = 8
	}
	if maxTotalRunes <= 0 {
		maxTotalRunes = 6000
	}

	turns := coalesceConversationTurns(events, 1000, 1200)
	renderedTurns := renderTurnsDigest(turns, maxTurns, maxTotalRunes)

	var b strings.Builder
	b.WriteString("### 主会话上下文快照\n")
	fmt.Fprintf(&b, "- **主会话 ID**: `%s`\n", parent.ID)
	if title := strings.TrimSpace(parent.Title); title != "" {
		fmt.Fprintf(&b, "- **主会话标题**: %s\n", title)
	}
	if parent.ActiveWorker.AdapterName != "" {
		workerDesc := parent.ActiveWorker.AdapterName
		if parent.ActiveWorker.Model != "" {
			workerDesc += " / " + parent.ActiveWorker.Model
		}
		fmt.Fprintf(&b, "- **主会话引擎**: `%s`\n", workerDesc)
	}
	if wp := strings.TrimSpace(parent.WorktreePath); wp != "" {
		fmt.Fprintf(&b, "- **主会话工作区**: `%s`\n", wp)
	} else if rp := strings.TrimSpace(parent.RepoPath); rp != "" {
		fmt.Fprintf(&b, "- **主会话仓库**: `%s`\n", rp)
	}
	if strings.TrimSpace(eventsLogPath) != "" {
		fmt.Fprintf(&b, "- **主会话完整日志**: `%s`（如需回溯更早细节或精确时间戳，可直接读取）\n", eventsLogPath)
	}
	if len(renderedTurns) > 0 {
		fmt.Fprintf(&b, "\n#### 近期对话摘录（最近 %d 轮）\n", len(renderedTurns))
		for idx, block := range renderedTurns {
			if idx > 0 {
				b.WriteString("\n")
			}
			b.WriteString(block)
			b.WriteString("\n")
		}
	}
	return strings.TrimSpace(b.String())
}

// CompileForkContext compiles a turn-coalesced conversation history for a newly forked session
// so the fresh native worker thread continues seamlessly from the exact fork point.
func CompileForkContext(source, forked Session, events []CanonicalEvent, eventsLogPath string, forkedAtSeq uint64, maxTurns, maxTotalRunes int) string {
	if maxTurns <= 0 {
		maxTurns = 24
	}
	if maxTotalRunes <= 0 {
		maxTotalRunes = 16000
	}

	turns := coalesceConversationTurns(events, 2000, 2400)
	renderedTurns := renderTurnsDigest(turns, maxTurns, maxTotalRunes)

	var b strings.Builder
	b.WriteString("# Axon Forked Conversation Context\n\n")
	fmt.Fprintf(&b, "- **Current Session ID**: `%s`\n", forked.ID)
	fmt.Fprintf(&b, "- **Forked From Session**: `%s`", source.ID)
	if title := strings.TrimSpace(source.Title); title != "" {
		fmt.Fprintf(&b, " (%s)", title)
	}
	b.WriteString("\n")
	if forkedAtSeq > 0 {
		fmt.Fprintf(&b, "- **Forked At Event Seq**: `#%d`\n", forkedAtSeq)
	}
	if wp := strings.TrimSpace(forked.WorktreePath); wp != "" {
		if forked.Branch != "" {
			fmt.Fprintf(&b, "- **Workdir**: `%s` (branch: `%s`)\n", wp, forked.Branch)
		} else {
			fmt.Fprintf(&b, "- **Workdir**: `%s`\n", wp)
		}
	} else if rp := strings.TrimSpace(forked.RepoPath); rp != "" {
		fmt.Fprintf(&b, "- **Workdir**: `%s`\n", rp)
	}
	if strings.TrimSpace(eventsLogPath) != "" {
		fmt.Fprintf(&b, "- **Full Fork Event Log**: `%s`\n", eventsLogPath)
	}

	if len(renderedTurns) > 0 {
		if len(turns) > len(renderedTurns) {
			fmt.Fprintf(&b, "\n## Forked Conversation History (latest %d of %d turns; earlier history in events.jsonl)\n\n", len(renderedTurns), len(turns))
		} else {
			fmt.Fprintf(&b, "\n## Forked Conversation History (%d turns)\n\n", len(renderedTurns))
		}
		for idx, block := range renderedTurns {
			if idx > 0 {
				b.WriteString("\n")
			}
			b.WriteString(block)
			b.WriteString("\n")
		}
	}

	b.WriteString("\nThis is an independent forked branch of the conversation above. Continue seamlessly from this context without repeating already completed steps.\n")
	return strings.TrimSpace(b.String())
}
