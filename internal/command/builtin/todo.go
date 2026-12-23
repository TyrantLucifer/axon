package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/core"
)

const (
	ViewKindTodoList    = "todo.list"
	ViewKindTodoCreated = "todo.created"
)

// TodoService is the narrow domain interface required by the `/todo` command family.
type TodoService interface {
	ListTodos(ctx context.Context, statusFilter, projectID string) ([]core.TodoItem, error)
	ExtractAndCreateTodos(ctx context.Context, req core.TodoExtractRequest) ([]core.TodoItem, error)
}

// TodoCreatedView is the presenter-friendly payload returned after extracting/creating personal todos.
type TodoCreatedView struct {
	Items       []core.TodoItem `json:"items"`
	SourceLabel string          `json:"source_label"`
}

// TodoListView is the presenter-friendly payload returned when listing personal todos.
type TodoListView struct {
	Items []core.TodoItem `json:"items"`
	Title string          `json:"title"`
}

// RegisterTodo registers the unified `/todo` / `/todos` / `待办` command family.
// It unifies DM, Workspace, Web, CLI, and shared-group `/axon todo` parsing while enforcing
// strict verified-owner auth and DMOnly output privacy.
func RegisterTodo(reg *command.Registry, svc TodoService) error {
	spec := command.Spec{
		Name:                "todo",
		Aliases:             []string{"todos", "待办"},
		BareAliases:         []string{"待办", "我的待办"},
		Group:               "todo",
		Summary:             "查看或记录个人待办（严格仅 Owner 可用，群内触发私发 DM）",
		Usage:               "/todo [待办内容] | /todos",
		Examples:            []string{"/todos", "/todo 明天下午提醒同步灰度进展", "/a 待办 跟进这个报错"},
		AllowInAxonPrefix:   true,
		AllowPunctuationSep: true,
		Auth:                command.AuthVerifiedOwner,
		Visibility:          command.VisibilityDMOnly,
		NeedsGroupContext:   true,
	}

	isListTrigger := func(req command.Request, inv command.Invocation) bool {
		tok := strings.ToLower(strings.TrimLeft(strings.TrimSpace(inv.RawToken), "/"))
		switch tok {
		case "todos", "我的待办", "待办清单":
			return true
		}
		// Empty body in DM / workspace / web / cli shows the personal todo list.
		// In shared groups, empty `/todo` or `/axon todo` extracts todos from the quoted/thread context.
		return strings.TrimSpace(inv.Args) == "" && !req.Meta.Principal.Origin.IsSharedGroup()
	}

	return reg.RegisterPlanner(spec,
		func(req command.Request, inv command.Invocation) (command.Plan, command.MatchStatus, string, string) {
			if isListTrigger(req, inv) {
				return command.Plan{
					Mode:              command.ModeSync,
					Command:           spec.Name,
					Action:            "todo.list",
					TargetAudience:    core.AudiencePrivateOwner,
					NeedsGroupContext: false,
					Summary:           "查询个人未完成待办清单（仅私密展示给 Owner）",
				}, command.MatchMatched, "", ""
			}
			needsGroup := req.Meta.Principal.Origin.IsSharedGroup()
			return command.Plan{
				Mode:              command.ModeAsyncOrchestrated,
				Command:           spec.Name,
				Action:            "todo.extract",
				TargetAudience:    core.AudiencePrivateOwner,
				NeedsGroupContext: needsGroup,
				ProgressHint:      "正在提取并记录个人待办...",
				Summary:           "结合当前上下文提取并创建个人待办，结果仅私发 Owner DM",
			}, command.MatchMatched, "", ""
		},
		func(ctx context.Context, req command.Request, inv command.Invocation, plan command.Plan) (command.Result, error) {
			if svc == nil {
				return command.Result{}, fmt.Errorf("待办服务未就绪")
			}
			if plan.Action == "todo.list" {
				items, err := svc.ListTodos(ctx, "open", "")
				if err != nil {
					return command.Result{}, fmt.Errorf("查询待办失败: %w", err)
				}
				return command.Result{
					Status:         command.MatchMatched,
					Command:        spec.Name,
					Plan:           &plan,
					OutputAudience: core.AudiencePrivateOwner,
					ViewKind:       ViewKindTodoList,
					ViewData: TodoListView{
						Items: items,
						Title: "我的待办",
					},
					Text: formatTodoListMarkdown("我的待办", items),
					Receipt: &command.Receipt{
						RequestID: req.Meta.RequestID,
						Status:    "completed",
					},
				}, nil
			}

			// Extract & create todo.
			quoteCtx := strings.TrimSpace(req.QuotedText)
			sourceLabel := strings.TrimSpace(req.SourceLabel)
			sourceRef := strings.TrimSpace(req.SourceRef)
			projectID := strings.TrimSpace(req.ProjectID)
			sourceType := string(req.Meta.Principal.Origin)
			if strings.HasPrefix(sourceType, "feishu_") {
				sourceType = "feishu"
			} else if sourceType == "" {
				sourceType = "web"
			}

			if plan.NeedsGroupContext && req.GroupContextLoader != nil {
				if gc, err := req.GroupContextLoader(ctx); err == nil {
					var parts []string
					if strings.TrimSpace(gc.QuotedText) != "" {
						parts = append(parts, "引用消息："+strings.TrimSpace(gc.QuotedText))
					}
					if strings.TrimSpace(gc.Context) != "" {
						parts = append(parts, strings.TrimSpace(gc.Context))
					}
					if len(parts) > 0 {
						quoteCtx = strings.Join(parts, "\n")
					}
					if gc.ChatName != "" {
						sourceLabel = "飞书 · " + gc.ChatName
					}
					if gc.SourceRef != "" {
						sourceRef = gc.SourceRef
					}
					if gc.ProjectID != "" && projectID == "" {
						projectID = gc.ProjectID
					}
				}
			}

			if sourceLabel == "" {
				switch req.Meta.Principal.Origin {
				case core.OriginFeishuDM:
					sourceLabel = "飞书私聊"
				case core.OriginWeb:
					sourceLabel = "Web 控制台"
				case core.OriginCLI:
					sourceLabel = "终端 CLI"
				default:
					sourceLabel = "飞书群聊"
				}
			}

			created, err := svc.ExtractAndCreateTodos(ctx, core.TodoExtractRequest{
				Text:        strings.TrimSpace(inv.Args),
				Context:     quoteCtx,
				SourceType:  sourceType,
				SourceRef:   sourceRef,
				SourceLabel: sourceLabel,
				ProjectID:   projectID,
			})
			if err != nil {
				return command.Result{}, fmt.Errorf("添加待办失败: %w", err)
			}
			return command.Result{
				Status:         command.MatchMatched,
				Command:        spec.Name,
				Plan:           &plan,
				OutputAudience: core.AudiencePrivateOwner,
				ViewKind:       ViewKindTodoCreated,
				ViewData: TodoCreatedView{
					Items:       created,
					SourceLabel: sourceLabel,
				},
				Text: formatTodoListMarkdown("已加入我的待办", created),
				Receipt: &command.Receipt{
					RequestID: req.Meta.RequestID,
					Status:    "completed",
				},
			}, nil
		},
	)
}

func formatTodoListMarkdown(heading string, items []core.TodoItem) string {
	if len(items) == 0 {
		return fmt.Sprintf("**%s**\n暂无未完成待办。", heading)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**%s**（共 %d 条）\n", heading, len(items))
	for _, it := range items {
		status := "待处理"
		if it.Status == core.TodoStatusDoing {
			status = "进行中"
		} else if it.Status == core.TodoStatusDone {
			status = "已完成"
		}
		fmt.Fprintf(&b, "- [%s] %s", status, it.Title)
		if it.ProjectName != "" {
			fmt.Fprintf(&b, "（%s）", it.ProjectName)
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}
