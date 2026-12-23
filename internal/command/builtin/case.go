package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/core"
)

const (
	ViewKindCaseList   = "world.case_list"
	ViewKindCaseDetail = "world.case_detail"
)

// WorldCaseService is the narrow domain interface required by `/case` and `/capture case`.
type WorldCaseService interface {
	ListWorldCases(ctx context.Context, filter core.CaseFilter) ([]core.Case, error)
	GetWorldCaseDetail(ctx context.Context, caseID string) (core.CaseDetail, error)
	CreateWorldCase(ctx context.Context, c core.Case) (core.Case, error)
	ResolveWorldCase(ctx context.Context, caseID string, status core.CaseStatus, note string) (core.Case, error)
}

// RegisterCase registers the `/case` World Model command (`list`, `brief`, `new`, `resolve`).
// Uses RequireStructInAxon=true so natural language `/axon case 分析下问题` falls through cleanly.
func RegisterCase(reg *command.Registry, svc WorldCaseService) error {
	spec := command.Spec{
		Name:                "case",
		Subcommands:         []string{"list", "brief", "new", "resolve"},
		Group:               "world",
		Summary:             "查询、创建或闭环 World Model 活跃事项（Case）",
		Usage:               "/case <list|brief <id>|new <标题>|resolve <id> [备注]> [--zone corp|personal] [--priority P0..P3]",
		Examples:            []string{"/case list", "/case brief case_xxx", "/case new P1 清洗超时排查", "/axon case list"},
		AllowInAxonPrefix:   true,
		RequireStructInAxon: true,
		Auth:                command.AuthVerifiedOwner,
		Visibility:          command.VisibilityWorkspaceOrDM,
		Flags: []command.FlagSpec{
			{Name: "zone", Type: command.FlagString, Enum: []string{"corp", "personal", "general"}, Description: "合规分区"},
			{Name: "priority", Type: command.FlagString, Enum: []string{"P0", "P1", "P2", "P3"}, Description: "优先级"},
			{Name: "all", Type: command.FlagBool, Description: "list 时包含已闭环事项"},
		},
	}

	return reg.RegisterPlanner(spec,
		func(req command.Request, inv command.Invocation) (command.Plan, command.MatchStatus, string, string) {
			sub := inv.Subcommand
			if sub == "" {
				if strings.TrimSpace(inv.Args) == "" {
					sub = "list"
				} else {
					return command.Plan{}, command.MatchInvalid, "INVALID_SUBCOMMAND", "用法：`/case list`、`/case brief <id>`、`/case new <标题>` 或 `/case resolve <id> [备注]`"
				}
			}
			switch sub {
			case "brief":
				if strings.TrimSpace(inv.Args) == "" {
					return command.Plan{}, command.MatchInvalid, "MISSING_CASE_ID", "用法：`/case brief <case_id>`"
				}
			case "new":
				if strings.TrimSpace(inv.Args) == "" {
					return command.Plan{}, command.MatchInvalid, "MISSING_TITLE", "用法：`/case new [--priority P1] <事项标题>`"
				}
			case "resolve":
				if strings.TrimSpace(inv.Args) == "" {
					return command.Plan{}, command.MatchInvalid, "MISSING_CASE_ID", "用法：`/case resolve <case_id> [闭环说明]`"
				}
			}

			aud := core.AudienceWorkspace
			if req.Meta.Principal.Origin.IsSharedGroup() || req.Meta.InputAudience == core.AudiencePrivateOwner {
				aud = core.AudiencePrivateOwner
			}
			return command.Plan{
				Mode:              command.ModeSync,
				Command:           spec.Name,
				Action:            "world.case." + sub,
				TargetAudience:    aud,
				NeedsGroupContext: false,
				Summary:           fmt.Sprintf("执行 World Model Case 操作：%s", sub),
				Data:              sub,
			}, command.MatchMatched, "", ""
		},
		func(ctx context.Context, req command.Request, inv command.Invocation, plan command.Plan) (command.Result, error) {
			if svc == nil {
				return command.Result{}, fmt.Errorf("World Model 服务未就绪")
			}
			sub, _ := plan.Data.(string)
			zone := core.NormalizeWorldZone(firstNonEmpty(inv.StringFlag("zone"), req.Meta.Zone))

			switch sub {
			case "list":
				filter := core.CaseFilter{
					Zone:          zone,
					Query:         strings.TrimSpace(inv.Args),
					IncludeClosed: inv.BoolFlag("all"),
					Limit:         12,
				}
				// Shared group lookups strictly filter to cases belonging to this exact chat to prevent cross-group leakage.
				if req.Meta.Principal.Origin.IsSharedGroup() && req.Meta.SourceChatID != "" {
					filter.Audience = core.WorldAudiencePublicGroup
					filter.SourceChatID = req.Meta.SourceChatID
				}
				cases, err := svc.ListWorldCases(ctx, filter)
				if err != nil {
					return command.Result{}, fmt.Errorf("查询事项失败: %w", err)
				}
				return command.Result{
					Status:         command.MatchMatched,
					Command:        spec.Name,
					Plan:           &plan,
					OutputAudience: plan.TargetAudience,
					ViewKind:       ViewKindCaseList,
					ViewData:       cases,
					Text:           formatCaseListMarkdown(zone, cases),
					Receipt:        &command.Receipt{RequestID: req.Meta.RequestID, Status: "completed"},
				}, nil

			case "brief":
				caseID := strings.Fields(strings.TrimSpace(inv.Args))[0]
				det, err := svc.GetWorldCaseDetail(ctx, caseID)
				if err != nil {
					return command.Result{}, fmt.Errorf("查询事项详情失败: %w", err)
				}
				// Audience + SourceChatID isolation check when invoked from a shared group.
				if denied := checkSharedGroupCaseAccess(req, spec.Name, plan, det.Case); denied != nil {
					return *denied, nil
				}
				return command.Result{
					Status:         command.MatchMatched,
					Command:        spec.Name,
					Plan:           &plan,
					OutputAudience: plan.TargetAudience,
					ViewKind:       ViewKindCaseDetail,
					ViewData:       det,
					Text:           formatCaseDetailMarkdown(det),
					Receipt:        &command.Receipt{RequestID: req.Meta.RequestID, Status: "completed"},
				}, nil

			case "new":
				priority := strings.ToUpper(strings.TrimSpace(inv.StringFlag("priority")))
				if priority == "" {
					priority = "P2"
				}
				caseAud := core.WorldAudiencePrivate
				if req.Meta.Principal.Origin.IsSharedGroup() {
					caseAud = core.WorldAudiencePublicGroup
				}
				created, err := svc.CreateWorldCase(ctx, core.Case{
					Zone:             zone,
					Kind:             core.CaseKindGeneral,
					Status:           core.CaseStatusOpen,
					Priority:         priority,
					Title:            strings.TrimSpace(inv.Args),
					PrimarySessionID: req.SessionID,
					SourceSurface:    string(req.Meta.Principal.Origin),
					SourceChatID:     req.Meta.SourceChatID,
					Audience:         caseAud,
				})
				if err != nil {
					return command.Result{}, fmt.Errorf("创建事项失败: %w", err)
				}
				return command.Result{
					Status:         command.MatchMatched,
					Command:        spec.Name,
					Plan:           &plan,
					OutputAudience: plan.TargetAudience,
					ViewKind:       ViewKindCaseDetail,
					ViewData:       core.CaseDetail{Case: created},
					Text:           fmt.Sprintf("📌 **已创建 World Case** `%s`（`%s` · `%s`）\n- %s", created.ID, created.Priority, created.Zone, created.Title),
					Receipt:        &command.Receipt{RequestID: req.Meta.RequestID, Status: "completed"},
				}, nil

			case "resolve":
				parts := strings.SplitN(strings.TrimSpace(inv.Args), " ", 2)
				caseID := strings.TrimSpace(parts[0])
				note := ""
				if len(parts) > 1 {
					note = strings.TrimSpace(parts[1])
				}
				// Enforce identical audience + SourceChatID isolation before mutating from a shared group.
				if req.Meta.Principal.Origin.IsSharedGroup() {
					det, gErr := svc.GetWorldCaseDetail(ctx, caseID)
					if gErr != nil {
						return command.Result{}, fmt.Errorf("校验事项权限失败: %w", gErr)
					}
					if denied := checkSharedGroupCaseAccess(req, spec.Name, plan, det.Case); denied != nil {
						return *denied, nil
					}
				}
				updated, err := svc.ResolveWorldCase(ctx, caseID, core.CaseStatusResolved, note)
				if err != nil {
					return command.Result{}, fmt.Errorf("闭环事项失败: %w", err)
				}
				return command.Result{
					Status:         command.MatchMatched,
					Command:        spec.Name,
					Plan:           &plan,
					OutputAudience: plan.TargetAudience,
					ViewKind:       ViewKindCaseDetail,
					ViewData:       core.CaseDetail{Case: updated},
					Text:           fmt.Sprintf("✅ **已闭环 World Case** `%s`：%s", updated.ID, updated.Title),
					Receipt:        &command.Receipt{RequestID: req.Meta.RequestID, Status: "completed"},
				}, nil
			}
			return command.Result{}, fmt.Errorf("未知 /case 子命令 %q", sub)
		},
	)
}

func checkSharedGroupCaseAccess(req command.Request, cmdName string, plan command.Plan, c core.Case) *command.Result {
	if !req.Meta.Principal.Origin.IsSharedGroup() {
		return nil
	}
	if c.Audience != core.WorldAudiencePublicGroup || (req.Meta.SourceChatID != "" && c.SourceChatID != req.Meta.SourceChatID) {
		msg := "该事项属于私密或其他群聊上下文，已拦截跨群操作（请在私聊或 Web 控制台执行）。"
		return &command.Result{
			Status:         command.MatchDenied,
			Command:        cmdName,
			Plan:           &plan,
			OutputAudience: core.AudiencePrivateOwner,
			ErrorCode:      "CASE_AUDIENCE_ISOLATED",
			Message:        msg,
			Text:           msg,
		}
	}
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func formatCaseListMarkdown(zone string, cases []core.Case) string {
	if len(cases) == 0 {
		return fmt.Sprintf("🧭 **World Cases（%s）**\n当前没有符合条件的事项。", zone)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "🧭 **World Cases（%s · 共 %d 条）**\n", zone, len(cases))
	for _, c := range cases {
		fmt.Fprintf(&b, "- `%s` [`%s`|`%s`] **%s**", c.ID, c.Priority, c.Status, c.Title)
		if c.NextAction != "" {
			fmt.Fprintf(&b, " — %s", truncateRunesCmd(c.NextAction, 60))
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

func formatCaseDetailMarkdown(det core.CaseDetail) string {
	c := det.Case
	var b strings.Builder
	fmt.Fprintf(&b, "🧭 **%s**（`%s`）\n", c.Title, c.ID)
	fmt.Fprintf(&b, "- 状态：`%s` · 优先级：`%s` · 分区：`%s`\n", c.Status, c.Priority, c.Zone)
	if c.Summary != "" {
		fmt.Fprintf(&b, "- 摘要：%s\n", truncateRunesCmd(c.Summary, 280))
	}
	if c.NextAction != "" {
		fmt.Fprintf(&b, "- 下一步：%s\n", c.NextAction)
	}
	if len(det.Events) > 0 {
		b.WriteString("- 最近进展：\n")
		start := len(det.Events) - 4
		if start < 0 {
			start = 0
		}
		for _, ev := range det.Events[start:] {
			fmt.Fprintf(&b, "  - [%s] %s\n", ev.Kind, truncateRunesCmd(ev.Fact, 100))
		}
	}
	return strings.TrimSpace(b.String())
}
