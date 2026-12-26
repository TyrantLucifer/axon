package feishu

import (
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/TyrantLucifer/axon/internal/core"
)

// SelfCommand represents a recognized owner-sent slash command inside a monitored Feishu group
// (e.g. "/super 帮我看下这个报错", "/review MR #55", "/triage", "/codex 查下性能").
type SelfCommand struct {
	Command       string // normalized e.g. "/triage", "/super", "/codex"
	TargetKind    string // "super" | "preset" | "worker"
	TargetID      string // "super", preset.ID, or worker name
	TargetName    string // human-friendly label
	Task          string // clean task text (defaults to contextual instruction if omitted)
	ReplyOverride string // "" (follow config) | "thread" (/axon! or --reply) | "private" (--private / -p)
	ReplyIdentity string // "" (auto) | "user" (--as-user) | "bot" (--as-bot)
	ReplyFormat   string // "" (default) | "text" (--text / -t) | "card" (--card / -c)
	ConfirmReply  bool   // true when --confirm is explicitly specified
	UnknownFlag   string // non-empty when an unrecognized leading flag forced fail-closed private delivery
}

var threadSessionCommandAliases = map[string]bool{
	"a": true,
}

var todoCommandAliases = map[string]bool{
	"todo": true,
	"待办":   true,
}

const todoCommandSeparators = " \t\r\n:：,，、;；—"

func hasTodoSeparatorPrefix(s string) bool {
	r, size := utf8.DecodeRuneInString(s)
	return size > 0 && strings.ContainsRune(todoCommandSeparators, r)
}

func extractTodoCommand(body string) (prefix, task string, ok bool) {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return "", "", false
	}
	lower := strings.ToLower(trimmed)
	for _, p := range []string{"todo", "待办"} {
		if lower == p {
			return p, "", true
		}
		if strings.HasPrefix(lower, p) {
			rest := trimmed[len(p):]
			if hasTodoSeparatorPrefix(rest) {
				return p, strings.TrimSpace(strings.TrimLeft(rest, todoCommandSeparators)), true
			}
		}
	}
	return "", "", false
}

func extractTodoSubcommandBody(body string) (string, bool) {
	_, task, ok := extractTodoCommand(body)
	return task, ok
}

var superCommandAliases = map[string]bool{
	"super": true,
}

var workerCommandAliases = map[string]string{
	"pi":       "pi",
	"codex":    "codex",
	"claude":   "claude",
	"gemini":   "gemini",
	"agy":      "agy",
	"deepseek": "deepseek",
	"dsh":      "deepseek",
}

// ParseSelfCommand checks whether a group message sent by the owner starts with
// one of the two clean coworker-group commands:
//   - `/a` (plus `/a!`, `/a?`, `/a @super`, `/a @<preset|worker>`, `/a todo ...`)
//   - `/super` (private dispatch to SuperBrain, never replies into coworker group)
//
// Unknown paths like "/usr/local/bin" or "/api/v1/foo" are strictly ignored.
func ParseSelfCommand(rawText string, presets []core.AgentPreset, workerNames []string) (SelfCommand, bool) {
	trimmed := strings.TrimSpace(rawText)
	if trimmed == "" {
		return SelfCommand{}, false
	}
	// Support both ASCII '/' and full-width Chinese '／'.
	if strings.HasPrefix(trimmed, "／") {
		trimmed = "/" + strings.TrimPrefix(trimmed, "／")
	}
	if !strings.HasPrefix(trimmed, "/") {
		return SelfCommand{}, false
	}

	// Split leading token from task body (supports space, tab, newline).
	rest := trimmed[1:]
	if rest == "" {
		return SelfCommand{}, false
	}
	stripFlags := func(s string) (clean, override, identity, format, unknownFlag string, confirm bool) {
		isFlagToken := func(tok string) bool {
			if len(tok) >= 3 && strings.HasPrefix(tok, "--") {
				c := tok[2]
				return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
			}
			if len(tok) >= 2 && tok[0] == '-' && tok[1] != '-' {
				for i := 1; i < len(tok); i++ {
					c := tok[i]
					isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
					if !isLetter && c != '-' {
						return false
					}
				}
				return true
			}
			return false
		}
		s = strings.TrimSpace(s)
		for s != "" {
			end := strings.IndexAny(s, " \t\r\n")
			var tok, restAfter string
			if end == -1 {
				tok = s
				restAfter = ""
			} else {
				tok = s[:end]
				restAfter = strings.TrimSpace(s[end+1:])
			}
			if tok == "--" {
				s = restAfter
				break
			}
			low := strings.ToLower(tok)
			switch low {
			case "--reply", "--thread":
				if override != "private" {
					override = "thread"
				}
				s = restAfter
			case "--private", "-p":
				override = "private"
				identity = ""
				format = ""
				confirm = false
				s = restAfter
			case "--text", "-t":
				if override != "private" {
					override = "thread"
				}
				identity = "user"
				format = "text"
				s = restAfter
			case "--card", "-c":
				if override != "private" {
					override = "thread"
				}
				format = "card"
				s = restAfter
			case "--as-user":
				if override != "private" {
					override = "thread"
				}
				identity = "user"
				s = restAfter
			case "--as-bot":
				if override != "private" {
					override = "thread"
				}
				identity = "bot"
				s = restAfter
			case "--confirm":
				if override != "private" {
					override = "thread"
				}
				confirm = true
				s = restAfter
			default:
				if isFlagToken(tok) {
					if unknownFlag == "" {
						unknownFlag = tok
					}
					override = "private"
					identity = ""
					format = ""
					confirm = false
					s = restAfter
					continue
				}
				return s, override, identity, format, unknownFlag, confirm
			}
		}
		return s, override, identity, format, unknownFlag, confirm
	}
	idx := strings.IndexAny(rest, " \t\r\n")
	var token, body string
	if idx == -1 {
		token = rest
		body = ""
	} else {
		token = rest[:idx]
		body = strings.TrimSpace(rest[idx+1:])
	}

	// Support punctuation-separated `/a：待办，xxx` or `/a, todo xxx`.
	lowerRest := strings.ToLower(rest)
	for _, root := range []string{"a"} {
		if strings.HasPrefix(lowerRest, root) {
			afterRoot := rest[len(root):]
			if hasTodoSeparatorPrefix(afterRoot) {
				sub := strings.TrimSpace(strings.TrimLeft(afterRoot, todoCommandSeparators))
				sub, extraOverride, _, _, _, _ := stripFlags(sub)
				if todoBody, isTodo := extractTodoSubcommandBody(sub); isTodo {
					return SelfCommand{
						Command:       "/" + root + " todo",
						TargetKind:    "todo",
						TargetID:      "todo",
						TargetName:    "个人待办",
						Task:          todoBody,
						ReplyOverride: extraOverride,
					}, true
				}
			}
		}
	}

	// Reject paths containing additional slashes (e.g. "/api/v1/sessions", "/home/user/a.go").
	if strings.Contains(token, "/") || strings.Contains(token, "\\") {
		return SelfCommand{}, false
	}
	replyOverride := ""
	replyIdentity := ""
	replyFormat := ""
	unknownFlag := ""
	confirmReply := false
	privateSuperShorthand := false
	key := strings.ToLower(strings.TrimSpace(token))
	if strings.HasSuffix(key, "!") || strings.HasSuffix(key, "！") {
		replyOverride = "thread"
		key = strings.TrimRight(key, "!！")
	} else if strings.HasSuffix(key, "?") || strings.HasSuffix(key, "？") {
		replyOverride = "private"
		privateSuperShorthand = true
		key = strings.TrimRight(key, "?？")
	}
	var flagOverride, flagIdentity, flagFormat, flagUnknown string
	var flagConfirm bool
	body, flagOverride, flagIdentity, flagFormat, flagUnknown, flagConfirm = stripFlags(body)
	if flagOverride != "" {
		replyOverride = flagOverride
	}
	if flagIdentity != "" {
		replyIdentity = flagIdentity
	}
	if flagFormat != "" {
		replyFormat = flagFormat
	}
	if flagUnknown != "" {
		unknownFlag = flagUnknown
	}
	if flagConfirm {
		confirmReply = true
	}
	if replyOverride == "private" {
		replyIdentity = ""
		replyFormat = ""
		confirmReply = false
	}
	if key == "" {
		return SelfCommand{}, false
	}

	defaultTask := func(b string) string {
		if strings.TrimSpace(b) != "" {
			return strings.TrimSpace(b)
		}
		return "请结合上方飞书群聊上下文，快速分析问题并给出排查/处理建议。"
	}

	allowedWorkers := make(map[string]bool, len(workerNames)+len(workerCommandAliases))
	for _, w := range workerNames {
		w = strings.ToLower(strings.TrimSpace(w))
		if w != "" {
			allowedWorkers[w] = true
		}
	}

	resolveExplicitTarget := func(targetKey string) (kind, id, name string, matched bool) {
		k := strings.ToLower(strings.TrimSpace(targetKey))
		if k == "" {
			return "", "", "", false
		}
		if superCommandAliases[k] {
			return "super", "super", "中枢主脑 · Axon Core", true
		}
		for _, p := range presets {
			if strings.EqualFold(p.ID, k) {
				return "preset", p.ID, strings.TrimSpace(p.Avatar + " " + p.Name), true
			}
			for _, a := range p.Aliases {
				cleanAlias := strings.ToLower(strings.TrimLeft(strings.TrimSpace(a), "@/"))
				if cleanAlias == k {
					return "preset", p.ID, strings.TrimSpace(p.Avatar + " " + p.Name), true
				}
			}
		}
		if mapped, ok := workerCommandAliases[k]; ok {
			if len(workerNames) == 0 || allowedWorkers[mapped] {
				return "worker", mapped, mapped, true
			}
		}
		if allowedWorkers[k] {
			return "worker", k, k, true
		}
		return "", "", "", false
	}

	// 1. Unified coworker-group `/a` command:
	//    - `/a? ...` -> private SuperBrain (never replies in coworker group)
	//    - `/a todo ...` / `/a 待办 ...` -> private personal todo
	//    - `/a @super ...` / `/a @<preset|worker> ...` -> targeted dispatch
	//    - `/a ...` -> isolated thread session, replying under personal identity by default
	//      (unless `--as-bot` for @Axon Bot cards, or `--private` for DM-only).
	if threadSessionCommandAliases[key] {
		if privateSuperShorthand {
			return SelfCommand{
				Command:       "/a?",
				TargetKind:    "super",
				TargetID:      "super",
				TargetName:    "中枢主脑 · Axon Core",
				Task:          defaultTask(body),
				ReplyOverride: "private",
			}, true
		}
		if todoBody, isTodo := extractTodoSubcommandBody(body); isTodo {
			return SelfCommand{
				Command:       "/a todo",
				TargetKind:    "todo",
				TargetID:      "todo",
				TargetName:    "个人待办",
				Task:          todoBody,
				ReplyOverride: "private",
			}, true
		}
		if strings.HasPrefix(body, "@") {
			sub := body[1:]
			subIdx := strings.IndexAny(sub, " \t\r\n")
			var subTok, subBody string
			if subIdx == -1 {
				subTok = sub
				subBody = ""
			} else {
				subTok = sub[:subIdx]
				subBody = strings.TrimSpace(sub[subIdx+1:])
			}
			if kind, id, name, matched := resolveExplicitTarget(subTok); matched {
				cleanSubBody, extraOverride, extraID, extraFormat, extraUnknown, extraConfirm := stripFlags(subBody)
				if extraOverride != "" {
					replyOverride = extraOverride
				}
				if extraID != "" {
					replyIdentity = extraID
				}
				if extraFormat != "" {
					replyFormat = extraFormat
				}
				if extraUnknown != "" && unknownFlag == "" {
					unknownFlag = extraUnknown
				}
				if extraConfirm {
					confirmReply = true
				}
				if kind == "super" || replyOverride == "private" {
					replyOverride = "private"
					replyIdentity = ""
					replyFormat = ""
					confirmReply = false
				} else {
					if replyOverride == "" {
						replyOverride = "thread"
					}
					if replyIdentity == "" {
						replyIdentity = "user"
					}
				}
				return SelfCommand{
					Command:       "/a @" + strings.ToLower(strings.TrimSpace(subTok)),
					TargetKind:    kind,
					TargetID:      id,
					TargetName:    name,
					Task:          defaultTask(cleanSubBody),
					ReplyOverride: replyOverride,
					ReplyIdentity: replyIdentity,
					ReplyFormat:   replyFormat,
					ConfirmReply:  confirmReply,
					UnknownFlag:   unknownFlag,
				}, true
			}
		}
		if replyOverride == "" {
			replyOverride = "thread"
		}
		if replyOverride == "private" {
			replyIdentity = ""
			replyFormat = ""
			confirmReply = false
		} else if replyIdentity == "" {
			replyIdentity = "user"
		}
		return SelfCommand{
			Command:       "/a",
			TargetKind:    "thread_session",
			TargetID:      "thread",
			TargetName:    "群话题独立会话",
			Task:          defaultTask(body),
			ReplyOverride: replyOverride,
			ReplyIdentity: replyIdentity,
			ReplyFormat:   replyFormat,
			ConfirmReply:  confirmReply,
			UnknownFlag:   unknownFlag,
		}, true
	}

	// 2. Direct `/super` command (always routes privately to SuperBrain, never replies to coworker group).
	if superCommandAliases[key] {
		return SelfCommand{
			Command:       "/super",
			TargetKind:    "super",
			TargetID:      "super",
			TargetName:    "中枢主脑 · Axon Core",
			Task:          defaultTask(body),
			ReplyOverride: "private",
		}, true
	}

	return SelfCommand{}, false
}

// NeedsWideContext returns true when a group command asks to summarize, recap, or digest
// the group conversation so Axon fetches a deeper history window (e.g. 50 messages vs 15).
func NeedsWideContext(task string) bool {
	low := strings.ToLower(strings.TrimSpace(task))
	if low == "" {
		return false
	}
	for _, kw := range []string{"总结", "汇总", "纪要", "整理", "回顾", "今天", "聊天记录", "摘要", "梳理", "summary", "recap", "digest"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

var msgCountRe = regexp.MustCompile(`(?i)(\d{1,6})\s*(?:条|messages?|msgs?)`)

// ResolveContextMessageLimit determines how many historical messages to paginate from the group.
// If the user explicitly asks for a number (e.g. "总结最近5000条消息"), honor it without an artificial 50-message cap.
func ResolveContextMessageLimit(task string) int {
	if m := msgCountRe.FindStringSubmatch(task); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return n
		}
	}
	low := strings.ToLower(strings.TrimSpace(task))
	for _, kw := range []string{"全部", "所有", "全量", "all messages", "all history"} {
		if strings.Contains(low, kw) {
			return 2000
		}
	}
	if NeedsWideContext(task) {
		return 300
	}
	return 30
}

// NormalizeAutoDispatchConfig ensures sane defaults and bounds.
func NormalizeAutoDispatchConfig(cfg core.FeishuAutoDispatchConfig) core.FeishuAutoDispatchConfig {
	lvl := strings.ToUpper(strings.TrimSpace(cfg.AutoAlertMinLevel))
	if lvl != "P0" && lvl != "P1" {
		lvl = "P0"
	}
	cfg.AutoAlertMinLevel = lvl

	target := strings.TrimSpace(cfg.AutoAlertTarget)
	if target == "" {
		target = "super"
	}
	cfg.AutoAlertTarget = target

	if cfg.MaxPerHour <= 0 {
		cfg.MaxPerHour = 12
	}
	if cfg.MaxPerHour > 100 {
		cfg.MaxPerHour = 100
	}

	var cleanKW []string
	seen := make(map[string]bool)
	for _, kw := range cfg.AutoAlertKeywords {
		kw = strings.TrimSpace(kw)
		low := strings.ToLower(kw)
		if kw != "" && !seen[low] {
			seen[low] = true
			cleanKW = append(cleanKW, kw)
		}
	}
	cfg.AutoAlertKeywords = cleanKW
	return cfg
}

// MatchesAutoAlertRule reports whether a triaged inbox item satisfies the configured
// autonomous alert auto-dispatch rule.
func MatchesAutoAlertRule(cfg core.FeishuAutoDispatchConfig, item core.InboxItem) bool {
	if !cfg.AutoAlertEnabled {
		return false
	}
	cfg = NormalizeAutoDispatchConfig(cfg)
	switch cfg.AutoAlertMinLevel {
	case "P0":
		if item.Level != core.TriageP0 {
			return false
		}
	case "P1":
		if item.Level != core.TriageP0 && item.Level != core.TriageP1 {
			return false
		}
	default:
		return false
	}

	if len(cfg.AutoAlertKeywords) == 0 {
		return true
	}
	hay := strings.ToLower(item.Title + "\n" + item.Summary)
	for _, kw := range cfg.AutoAlertKeywords {
		if kw != "" && strings.Contains(hay, strings.ToLower(kw)) {
			return true
		}
	}
	return false
}

// IsOwnerSignal checks whether a monitored-group signal was sent by the authenticated owner.
func IsOwnerSignal(sig core.Signal, ownerOpenID, ownerName string) bool {
	if sig.Metadata["sender_type"] == "app" {
		return false
	}
	ownerOpenID = strings.TrimSpace(ownerOpenID)
	if senderID := strings.TrimSpace(sig.Metadata["sender_id"]); senderID != "" && ownerOpenID != "" {
		if senderID == ownerOpenID {
			return true
		}
	}
	ownerName = strings.TrimSpace(ownerName)
	if ownerName != "" && strings.EqualFold(strings.TrimSpace(sig.Sender), ownerName) {
		return true
	}
	return false
}

// AutoDispatchGuard provides per-message_id idempotency, a rolling 1-hour storm-protection rate limit,
// and an in-memory ring buffer of recent autonomous dispatches.
type AutoDispatchGuard struct {
	mu         sync.Mutex
	seen       map[string]time.Time
	timestamps []time.Time
	recent     []core.AutoDispatchRecord
}

func NewAutoDispatchGuard() *AutoDispatchGuard {
	return &AutoDispatchGuard{
		seen: make(map[string]time.Time),
	}
}

// TryAcquire atomically checks idempotency and the rolling 1-hour limit, reserving a slot on success.
func (g *AutoDispatchGuard) TryAcquire(messageID string, maxPerHour int, now time.Time) (bool, string) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if maxPerHour <= 0 {
		maxPerHour = 12
	}
	g.mu.Lock()
	defer g.mu.Unlock()

	if messageID != "" {
		if _, dup := g.seen[messageID]; dup {
			return false, "duplicate"
		}
	}

	g.pruneTimestampsLocked(now)
	if len(g.timestamps) >= maxPerHour {
		return false, "rate_limited"
	}

	if messageID != "" {
		g.seen[messageID] = now
		if len(g.seen) > 4000 {
			cutoff := now.Add(-24 * time.Hour)
			for k, ts := range g.seen {
				if ts.Before(cutoff) {
					delete(g.seen, k)
				}
			}
		}
	}
	g.timestamps = append(g.timestamps, now)
	return true, ""
}

func (g *AutoDispatchGuard) Record(rec core.AutoDispatchRecord) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.recent = append([]core.AutoDispatchRecord{rec}, g.recent...)
	if len(g.recent) > 30 {
		g.recent = g.recent[:30]
	}
}

func (g *AutoDispatchGuard) CountLastHour(now time.Time) int {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pruneTimestampsLocked(now)
	return len(g.timestamps)
}

func (g *AutoDispatchGuard) Recent() []core.AutoDispatchRecord {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]core.AutoDispatchRecord, len(g.recent))
	copy(out, g.recent)
	return out
}

func (g *AutoDispatchGuard) pruneTimestampsLocked(now time.Time) {
	cutoff := now.Add(-1 * time.Hour)
	kept := g.timestamps[:0]
	for _, ts := range g.timestamps {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	g.timestamps = kept
}
