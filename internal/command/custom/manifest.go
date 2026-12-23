package custom

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/core"
)

var slugRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// Canonical delivery modes for custom commands (replaces overlapping visibility/output/reply_mode/reply_identity).
const (
	DeliveryPrivate       = "private"        // 仅自己可见（私聊 / 工作台，默认）
	DeliveryThreadConfirm = "thread_confirm" // 私聊确认后，以本人身份回原话题
	DeliveryThreadAuto    = "thread_auto"    // 直接以本人身份回原话题
	DeliveryBotCard       = "bot_card"       // 有 Bot 群时以无按钮隐私卡片回原话题
)

// Manifest describes a declarative user-defined custom command stored in ~/.axon/commands/<name>.md.
type Manifest struct {
	Name              string    `json:"name"`
	Aliases           []string  `json:"aliases,omitempty"`
	Summary           string    `json:"summary"`
	Target            string    `json:"target,omitempty"` // "" (active/thread session) | "super" | "preset:<id>" | "worker:<name>"
	Skill             string    `json:"skill,omitempty"`  // optional OneContext skill bridge hint
	NeedsGroupContext bool      `json:"needs_group_context,omitempty"`
	Delivery          string    `json:"delivery,omitempty"` // "private" (default) | "thread_confirm" | "thread_auto" | "bot_card"
	Template          string    `json:"template"`
	FilePath          string    `json:"file_path,omitempty"`
	UpdatedAt         time.Time `json:"updated_at,omitempty"`
	TopLevelActive    bool      `json:"top_level_active"`
	ConflictWarning   string    `json:"conflict_warning,omitempty"`
}

// Validate checks manifest safety & schema constraints (no path traversal, no unsafe targets).
func (m *Manifest) Validate() error {
	m.Name = strings.ToLower(strings.TrimSpace(m.Name))
	if !slugRe.MatchString(m.Name) {
		return fmt.Errorf("命令名 %q 不合法（仅支持小写字母开头、a-z0-9_-、最长 32 字符）", m.Name)
	}
	m.Summary = strings.TrimSpace(m.Summary)
	if m.Summary == "" {
		m.Summary = "自定义命令 /" + m.Name
	}
	m.Template = strings.TrimSpace(m.Template)
	if m.Template == "" && strings.TrimSpace(m.Skill) == "" {
		return fmt.Errorf("自定义命令 %q 必须提供模板正文或 skill 字段", m.Name)
	}
	m.Target = strings.TrimSpace(m.Target)
	if m.Target != "" && m.Target != "super" &&
		!strings.HasPrefix(m.Target, "preset:") && !strings.HasPrefix(m.Target, "worker:") {
		return fmt.Errorf("不支持的 target %q（可选：super / preset:<id> / worker:<name>）", m.Target)
	}

	del := strings.ToLower(strings.TrimSpace(m.Delivery))
	switch del {
	case "", DeliveryPrivate:
		m.Delivery = DeliveryPrivate
	case DeliveryThreadConfirm, DeliveryThreadAuto, DeliveryBotCard:
		m.Delivery = del
	default:
		return fmt.Errorf("不支持的 delivery %q（可选：private / thread_confirm / thread_auto / bot_card）", m.Delivery)
	}
	// Hard privacy invariant: commands targeting SuperBrain must always remain private.
	if strings.EqualFold(m.Target, "super") {
		m.Delivery = DeliveryPrivate
	}

	cleanAliases := make([]string, 0, len(m.Aliases))
	for _, a := range m.Aliases {
		a = strings.TrimSpace(strings.TrimLeft(a, "/"))
		if a != "" && !strings.ContainsAny(a, `/\ `) {
			cleanAliases = append(cleanAliases, a)
		}
	}
	m.Aliases = cleanAliases
	return nil
}

// ParseMarkdown parses a Markdown + YAML-style frontmatter command file.
func ParseMarkdown(fallbackName, raw string) (Manifest, error) {
	m := Manifest{Name: fallbackName}
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	trimmed := strings.TrimSpace(s)

	body := trimmed
	if strings.HasPrefix(trimmed, "---\n") {
		rest := trimmed[4:]
		if idx := strings.Index(rest, "\n---"); idx >= 0 {
			fm := rest[:idx]
			body = strings.TrimSpace(rest[idx+4:])
			parseFrontmatterLines(fm, &m)
		}
	}
	m.Template = body
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// FormatMarkdown serializes a Manifest back into canonical Markdown + Frontmatter.
func FormatMarkdown(m Manifest) string {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "name: %s\n", m.Name)
	if len(m.Aliases) > 0 {
		fmt.Fprintf(&b, "aliases: [%s]\n", strings.Join(m.Aliases, ", "))
	}
	fmt.Fprintf(&b, "summary: %s\n", m.Summary)
	if m.Target != "" {
		fmt.Fprintf(&b, "target: %s\n", m.Target)
	}
	if m.Skill != "" {
		fmt.Fprintf(&b, "skill: %s\n", m.Skill)
	}
	if m.NeedsGroupContext {
		b.WriteString("needs_group_context: true\n")
	}
	del := strings.TrimSpace(m.Delivery)
	if del == "" {
		del = DeliveryPrivate
	}
	fmt.Fprintf(&b, "delivery: %s\n", del)
	b.WriteString("---\n")
	if m.Template != "" {
		b.WriteString(strings.TrimSpace(m.Template))
		b.WriteString("\n")
	}
	return b.String()
}

func parseFrontmatterLines(fm string, m *Manifest) {
	var legacyVis, legacyOut, legacyReplyMode, legacyReplyID string
	for _, line := range strings.Split(fm, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:colon]))
		val := stripQuotes(strings.TrimSpace(line[colon+1:]))
		switch key {
		case "name":
			if val != "" {
				m.Name = val
			}
		case "aliases":
			m.Aliases = parseInlineList(val)
		case "summary", "description":
			m.Summary = val
		case "target":
			m.Target = val
		case "skill":
			m.Skill = val
		case "needs_group_context":
			m.NeedsGroupContext = strings.EqualFold(val, "true") || val == "1"
		case "delivery":
			m.Delivery = val
		case "visibility":
			legacyVis = strings.ToLower(val)
		case "output":
			legacyOut = strings.ToLower(val)
		case "reply_mode":
			legacyReplyMode = strings.ToLower(val)
		case "reply_identity":
			legacyReplyID = strings.ToLower(val)
		}
	}
	// Transparently normalize legacy 4-field frontmatter files on disk into single Delivery.
	if strings.TrimSpace(m.Delivery) == "" {
		switch {
		case legacyVis == "dm_only" || legacyOut == "dm" || legacyOut == "todo" || legacyOut == "memo" || legacyReplyMode == "private":
			m.Delivery = DeliveryPrivate
		case legacyReplyMode == "thread_confirm":
			m.Delivery = DeliveryThreadConfirm
		case legacyReplyMode == "thread_auto" && legacyReplyID == "bot":
			m.Delivery = DeliveryBotCard
		case legacyReplyMode == "thread_auto":
			m.Delivery = DeliveryThreadAuto
		case legacyReplyID == "bot" && (legacyVis == "in_place" || legacyOut == "in_place"):
			m.Delivery = DeliveryBotCard
		case legacyVis == "in_place" || legacyOut == "in_place":
			m.Delivery = DeliveryThreadAuto
		default:
			m.Delivery = DeliveryPrivate
		}
	}
}

func parseInlineList(raw string) []string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "[")
	raw = strings.TrimSuffix(raw, "]")
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		v := stripQuotes(strings.TrimSpace(p))
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func stripQuotes(s string) string {
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}

func (m Manifest) visibilityPolicy() command.VisibilityPolicy {
	switch m.Delivery {
	case DeliveryThreadAuto, DeliveryThreadConfirm, DeliveryBotCard:
		return command.VisibilityInPlace
	default:
		return command.VisibilityDMOnly
	}
}

// RenderPrompt safely expands only explicit allowlisted variables ({{args}}, {{quoted}},
// {{group_context}}, {{source}}). Never executes shell or env lookups.
func (m Manifest) RenderPrompt(args, quoted, groupCtx, source string) string {
	var b strings.Builder
	if strings.TrimSpace(m.Skill) != "" {
		fmt.Fprintf(&b, "请优先遵循并加载 Skill `%s` 执行以下任务：\n\n", strings.TrimSpace(m.Skill))
	}
	tpl := m.Template
	if tpl == "" {
		tpl = "{{args}}"
	}
	repl := strings.NewReplacer(
		"{{args}}", strings.TrimSpace(args),
		"{{quoted}}", strings.TrimSpace(quoted),
		"{{group_context}}", strings.TrimSpace(groupCtx),
		"{{source}}", strings.TrimSpace(source),
	)
	rendered := strings.TrimSpace(repl.Replace(tpl))
	b.WriteString(rendered)

	// Append context automatically if the template did not reference {{group_context}} / {{quoted}} explicitly.
	if quoted != "" && !strings.Contains(tpl, "{{quoted}}") {
		fmt.Fprintf(&b, "\n\n【引用消息】\n%s", strings.TrimSpace(quoted))
	}
	if groupCtx != "" && !strings.Contains(tpl, "{{group_context}}") {
		fmt.Fprintf(&b, "\n\n【群聊上下文】\n%s", strings.TrimSpace(groupCtx))
	}
	return strings.TrimSpace(b.String())
}

// ReservedTopLevelNames lists built-in slash keywords that custom commands may never shadow.
var ReservedTopLevelNames = map[string]bool{
	"a": true, "axon": true, "run": true,
	"super": true,
	"menu":  true, "help": true,
	"new": true, "fork": true, "stop": true, "engine": true,
	"todo": true, "todos": true, "memo": true, "send": true,
	"tasks": true, "diff": true, "cron": true, "workspace": true,
	"history": true, "case": true, "status": true, "bind": true,
	"agents": true, "delegate": true, "switch": true, "explain": true,
}

func isPrivateDelivery(m Manifest) bool {
	return m.Delivery == "" || m.Delivery == DeliveryPrivate || strings.EqualFold(strings.TrimSpace(m.Target), "super")
}

func targetAudienceFor(m Manifest, req command.Request, inv command.Invocation) core.Audience {
	if isPrivateDelivery(m) || inv.ReplyOverride == "private" {
		return core.AudiencePrivateOwner
	}
	if req.Meta.Principal.Origin.IsSharedGroup() {
		return core.AudienceSharedGroup
	}
	return command.ComputeOutputAudience(command.Spec{Visibility: m.visibilityPolicy()}, req, inv)
}
