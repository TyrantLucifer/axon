package builtin

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/core"
)

const (
	ViewKindMemoryList  = "memory.list"
	ViewKindMemorySaved = "memory.saved"
)

// MemoryEntry is the domain-neutral memory summary used by `/memo` and `/capture memo`.
type MemoryEntry struct {
	Topic     string `json:"topic"`
	Scope     string `json:"scope,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Content   string `json:"content"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// MemoryUpsertInput is the narrow input passed to MemoryService.
type MemoryUpsertInput struct {
	Topic         string
	Content       string
	Scope         string
	Kind          string
	SourceSession string
	Append        bool
}

// MemoryService is the narrow domain interface required by `/memo` and `/capture memo`.
type MemoryService interface {
	ListMemory(ctx context.Context, query string) ([]MemoryEntry, error)
	UpsertMemory(ctx context.Context, req MemoryUpsertInput) error
}

// RegisterMemo registers the `/memo` OneMemory command (`list`, `search`, and quick capture/append).
func RegisterMemo(reg *command.Registry, svc MemoryService) error {
	spec := command.Spec{
		Name:                "memo",
		Aliases:             []string{"记忆"},
		Subcommands:         []string{"list", "search"},
		Group:               "memory",
		Summary:             "检索或沉淀长期记忆到 OneMemory（支持 corp/general 分区）",
		Usage:               "/memo [--scope corp|general] [--topic <主题>] [--kind pitfall|rule|decision|fact] <内容> | /memo search <关键词>",
		Examples:            []string{"/memo --topic axon-notes 这条排查结论记一下", "/memo search 灰度", "/a memo 把刚才的结论记下来"},
		AllowInAxonPrefix:   true,
		AllowPunctuationSep: true,
		Auth:                command.AuthVerifiedOwner,
		Visibility:          command.VisibilityDMOnly,
		NeedsGroupContext:   true,
		Flags: []command.FlagSpec{
			{Name: "scope", Type: command.FlagString, Enum: []string{"corp", "general"}, Description: "合规作用域：corp 或 general"},
			{Name: "topic", Type: command.FlagString, Description: "目标主题文件名（默认 quick-notes）"},
			{Name: "kind", Type: command.FlagString, Enum: []string{"pitfall", "rule", "decision", "fact", "preference"}, Description: "记忆类型"},
		},
	}

	return reg.RegisterPlanner(spec,
		func(req command.Request, inv command.Invocation) (command.Plan, command.MatchStatus, string, string) {
			if inv.Subcommand == "list" || inv.Subcommand == "search" {
				return command.Plan{
					Mode:              command.ModeSync,
					Command:           spec.Name,
					Action:            "memory.search",
					TargetAudience:    core.AudiencePrivateOwner,
					NeedsGroupContext: false,
					Summary:           "检索 OneMemory 长期记忆（仅私密返回给 Owner）",
				}, command.MatchMatched, "", ""
			}
			body := strings.TrimSpace(inv.Args)
			if body == "" && !req.Meta.Principal.Origin.IsSharedGroup() && !req.HasQuote && strings.TrimSpace(req.QuotedText) == "" {
				return command.Plan{}, command.MatchInvalid, "MISSING_CONTENT", "用法：`/memo [--topic 主题] <要记住的内容>` 或 `/memo search <关键词>`"
			}
			return command.Plan{
				Mode:              command.ModeSync,
				Command:           spec.Name,
				Action:            "memory.save",
				TargetAudience:    core.AudiencePrivateOwner,
				NeedsGroupContext: req.Meta.Principal.Origin.IsSharedGroup(),
				Summary:           "沉淀关键信息到 OneMemory 长期记忆库",
			}, command.MatchMatched, "", ""
		},
		func(ctx context.Context, req command.Request, inv command.Invocation, plan command.Plan) (command.Result, error) {
			if svc == nil {
				return command.Result{}, fmt.Errorf("OneMemory 服务未就绪")
			}
			if plan.Action == "memory.search" {
				notes, err := svc.ListMemory(ctx, strings.TrimSpace(inv.Args))
				if err != nil {
					return command.Result{}, fmt.Errorf("检索记忆失败: %w", err)
				}
				return command.Result{
					Status:         command.MatchMatched,
					Command:        spec.Name,
					Plan:           &plan,
					OutputAudience: core.AudiencePrivateOwner,
					ViewKind:       ViewKindMemoryList,
					ViewData:       notes,
					Text:           formatMemoryListMarkdown(strings.TrimSpace(inv.Args), notes),
					Receipt:        &command.Receipt{RequestID: req.Meta.RequestID, Status: "completed"},
				}, nil
			}

			return saveMemoEntry(ctx, svc, req, inv.StringFlag("topic"), inv.StringFlag("scope"), inv.StringFlag("kind"), inv.Args, plan)
		},
	)
}

func saveMemoEntry(
	ctx context.Context,
	svc MemoryService,
	req command.Request,
	topic, scope, kind, body string,
	plan command.Plan,
) (command.Result, error) {
	topic = strings.TrimSpace(topic)
	if topic == "" {
		topic = "quick-notes"
	}
	// Preserve empty scope when caller did not pass `--scope`, allowing Vault.AppendNote
	// to retain an existing topic's scope (and fail closed if explicit scope conflicts).
	scope = strings.ToLower(strings.TrimSpace(scope))
	kind = strings.ToLower(strings.TrimSpace(kind))

	var parts []string
	if strings.TrimSpace(body) != "" {
		parts = append(parts, strings.TrimSpace(body))
	}
	if strings.TrimSpace(req.QuotedText) != "" {
		parts = append(parts, "> 引用："+strings.TrimSpace(req.QuotedText))
	}
	if plan.NeedsGroupContext && req.GroupContextLoader != nil {
		if gc, err := req.GroupContextLoader(ctx); err == nil {
			if gc.QuotedText != "" {
				parts = append(parts, "> 引用："+gc.QuotedText)
			}
			if gc.Context != "" {
				parts = append(parts, "群上下文摘录：\n"+truncateRunesCmd(gc.Context, 800))
			}
		}
	}
	if len(parts) == 0 {
		return command.Result{}, fmt.Errorf("没有可写入的记忆内容")
	}

	source := strings.TrimSpace(req.SourceLabel)
	if source == "" {
		source = string(req.Meta.Principal.Origin)
	}
	entryBlock := fmt.Sprintf("- [%s · %s] %s", time.Now().Format("2006-01-02 15:04"), source, strings.Join(parts, "\n  "))

	if err := svc.UpsertMemory(ctx, MemoryUpsertInput{
		Topic:         topic,
		Content:       entryBlock,
		Scope:         scope,
		Kind:          kind,
		SourceSession: req.SessionID,
		Append:        true,
	}); err != nil {
		return command.Result{}, fmt.Errorf("写入记忆失败: %w", err)
	}

	displayScope := scope
	if displayScope == "" {
		displayScope = "auto"
	}
	displayKind := kind
	if displayKind == "" {
		displayKind = "auto"
	}
	saved := MemoryEntry{
		Topic:   topic,
		Scope:   displayScope,
		Kind:    displayKind,
		Content: entryBlock,
	}
	text := fmt.Sprintf("🧠 **已沉淀至 OneMemory**\n- 主题：`%s`（`%s` / `%s`）\n- 内容：%s", topic, displayScope, displayKind, truncateRunesCmd(strings.Join(parts, " "), 220))
	return command.Result{
		Status:         command.MatchMatched,
		Command:        plan.Command,
		Plan:           &plan,
		OutputAudience: core.AudiencePrivateOwner,
		ViewKind:       ViewKindMemorySaved,
		ViewData:       saved,
		Text:           text,
		Receipt:        &command.Receipt{RequestID: req.Meta.RequestID, Status: "completed"},
	}, nil
}

func formatMemoryListMarkdown(query string, notes []MemoryEntry) string {
	heading := "🧠 **OneMemory 长期记忆**"
	if query != "" {
		heading = fmt.Sprintf("🧠 **OneMemory 检索：`%s`**", query)
	}
	if len(notes) == 0 {
		return heading + "\n暂无匹配记忆条目。"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s（共 %d 条）\n", heading, len(notes))
	limit := len(notes)
	if limit > 10 {
		limit = 10
	}
	for _, n := range notes[:limit] {
		meta := n.Scope
		if n.Kind != "" {
			if meta != "" {
				meta += "/" + n.Kind
			} else {
				meta = n.Kind
			}
		}
		if meta != "" {
			fmt.Fprintf(&b, "- `%s` [%s] %s\n", n.Topic, meta, truncateRunesCmd(strings.ReplaceAll(n.Content, "\n", " "), 90))
		} else {
			fmt.Fprintf(&b, "- `%s` %s\n", n.Topic, truncateRunesCmd(strings.ReplaceAll(n.Content, "\n", " "), 90))
		}
	}
	return strings.TrimSpace(b.String())
}

func truncateRunesCmd(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return string(r[:max]) + "..."
}
