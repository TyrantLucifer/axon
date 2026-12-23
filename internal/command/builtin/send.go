package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/core"
)

const ViewKindOutboundResult = "outbound.result"

// OutboundService is the narrow domain interface required by `/send`.
type OutboundService interface {
	SendOutbound(ctx context.Context, caller core.OutboundCaller, req core.OutboundSendReq) (core.OutboundSendResult, error)
	ListOutboundChats(ctx context.Context, query string) ([]core.OutboundChatOption, string, error)
}

type sendPlanData struct {
	Identity        core.OutboundIdentity
	RawTarget       string
	ReplyToMsgID    string
	DryRun          bool
	RequireApproval bool
	Text            string
}

// RegisterSend registers the MVP `/send` outbound messaging command backed by Outbound Gateway.
// Phase 1 scope: single-target plain text, `--as bot|user`, `--to <target>`, `--reply-to <msg_id>`, `--dry-run`.
// - Shared groups & global search are denied by default (MatchDenied, never falls back to Prompt).
// - `--as user` imposes server-side OutboundConstraints{RequireApproval: true} for per-send approval.
// - Explicit user/bot identity is never silently downgraded.
func RegisterSend(reg *command.Registry, svc OutboundService) error {
	spec := command.Spec{
		Name:                "send",
		Group:               "messaging",
		Summary:             "通过 Outbound Gateway 以机器人或个人身份发送飞书纯文本消息（走审批/黑名单/审计）",
		Usage:               `/send [--as bot|user] --to <群名或oc_id/ou_id> [--reply-to <msg_id>] [--dry-run] <消息正文>`,
		Examples:            []string{`/send --as bot --to "Acme Engineering" 今天的巡检已完成`, `/send --as bot --to oc_example_001 --dry-run 确认一下发布时间`},
		AllowedOrigins:      []core.Origin{core.OriginFeishuDM, core.OriginFeishuWorkspace, core.OriginWeb, core.OriginCLI},
		AllowInAxonPrefix:   true,
		RequireStructInAxon: true, // `/axon send 是哪个模块实现的` -> NoMatch; `/axon send --to ...` -> Denied in shared group!
		Auth:                command.AuthVerifiedOwner,
		Visibility:          command.VisibilityDMOnly,
		Flags: []command.FlagSpec{
			{Name: "as", Type: command.FlagString, Enum: []string{"bot", "user"}, Description: "发送身份：bot（默认）或 user"},
			{Name: "to", Type: command.FlagString, Description: "目标群名、chat_id(oc_...) 或 open_id(ou_...)"},
			{Name: "reply-to", Type: command.FlagString, Description: "要回复的消息 ID"},
			{Name: "dry-run", Type: command.FlagBool, Description: "仅执行策略与能力预检，不发送"},
		},
	}

	return reg.RegisterPlanner(spec,
		func(req command.Request, inv command.Invocation) (command.Plan, command.MatchStatus, string, string) {
			rawTarget := strings.TrimSpace(inv.StringFlag("to"))
			replyTo := strings.TrimSpace(inv.StringFlag("reply-to"))
			body := strings.TrimSpace(inv.Args)
			if rawTarget == "" && replyTo == "" {
				return command.Plan{}, command.MatchInvalid, "MISSING_TARGET", "用法：`/send [--as bot|user] --to <群名/oc_id/ou_id> [--dry-run] <消息正文>`（至少指定 `--to` 或 `--reply-to`）"
			}
			if body == "" {
				return command.Plan{}, command.MatchInvalid, "MISSING_TEXT", "消息正文不能为空，例如：`/send --to oc_xxx 你好`"
			}

			identity := core.OutboundIdentityBot
			if strings.EqualFold(strings.TrimSpace(inv.StringFlag("as")), "user") {
				identity = core.OutboundIdentityUser
			}
			dryRun := inv.BoolFlag("dry-run")
			// Slash command entry enforces per-send approval for user identity via one-way Gateway constraint.
			requireApproval := identity == core.OutboundIdentityUser

			checks := []string{"outbound_gateway_policy", "exclude_chats_blacklist", "sender_capabilities"}
			if rawTarget != "" && !strings.HasPrefix(rawTarget, "oc_") && !strings.HasPrefix(rawTarget, "ou_") {
				checks = append(checks, "chat_name_resolution")
			}
			if requireApproval {
				checks = append(checks, "user_identity_per_send_approval")
			}

			mode := command.ModeAsyncOrchestrated
			action := "outbound.send"
			summary := fmt.Sprintf("以 %s 身份向 %s 发送纯文本消息（经 Outbound Gateway 策略/审批/审计）", identity, describeSendTarget(rawTarget, replyTo))
			if dryRun {
				mode = command.ModeSync
				action = "outbound.dry_run"
				summary = fmt.Sprintf("Dry-Run 预检：验证以 %s 身份向 %s 发送的策略与能力（绝不发送）", identity, describeSendTarget(rawTarget, replyTo))
			}

			return command.Plan{
				Mode:              mode,
				Command:           spec.Name,
				Action:            action,
				TargetAudience:    core.AudiencePrivateOwner,
				NeedsGroupContext: false,
				ProgressHint:      "正在校验外发策略并提交 Outbound Gateway...",
				Summary:           summary,
				RuntimeChecks:     checks,
				Data: sendPlanData{
					Identity:        identity,
					RawTarget:       rawTarget,
					ReplyToMsgID:    replyTo,
					DryRun:          dryRun,
					RequireApproval: requireApproval,
					Text:            body,
				},
			}, command.MatchMatched, "", ""
		},
		func(ctx context.Context, req command.Request, _ command.Invocation, plan command.Plan) (command.Result, error) {
			if svc == nil {
				return command.Result{}, fmt.Errorf("飞书外发服务未初始化")
			}
			pd, ok := plan.Data.(sendPlanData)
			if !ok {
				return command.Result{}, fmt.Errorf("invalid send plan payload")
			}

			targetType, targetID, targetName, err := resolveSendTarget(ctx, svc, pd.RawTarget)
			if err != nil {
				return command.Result{
					Status:         command.MatchInvalid,
					Command:        spec.Name,
					Plan:           &plan,
					OutputAudience: core.AudiencePrivateOwner,
					ErrorCode:      "TARGET_RESOLUTION_FAILED",
					Message:        err.Error(),
					Text:           err.Error(),
				}, nil
			}

			caller := core.OutboundCaller{
				Type:         core.OutboundCallerSlash,
				SessionID:    strings.TrimSpace(req.SessionID),
				ActorID:      strings.TrimSpace(req.Meta.Principal.ActorID),
				HasWorkerCtx: req.Meta.Principal.IsDelegated || req.Meta.Principal.ReadOnly,
				Constraints: core.OutboundConstraints{
					RequireApproval: pd.RequireApproval,
				},
			}
			outReq := core.OutboundSendReq{
				Identity:     pd.Identity,
				TargetType:   targetType,
				TargetID:     targetID,
				ReplyToMsgID: pd.ReplyToMsgID,
				Format:       core.OutboundFormatText,
				Text:         pd.Text,
				DryRun:       pd.DryRun,
				Reason:       "slash_command:/send",
			}

			res, err := svc.SendOutbound(ctx, caller, outReq)
			if err != nil {
				return command.Result{}, fmt.Errorf("外发调用失败: %w", err)
			}
			if res.TargetName == "" && targetName != "" {
				res.TargetName = targetName
			}

			return command.Result{
				Status:         command.MatchMatched,
				Command:        spec.Name,
				Plan:           &plan,
				OutputAudience: core.AudiencePrivateOwner,
				ViewKind:       ViewKindOutboundResult,
				ViewData:       res,
				Text:           formatOutboundResultText(res),
				Receipt: &command.Receipt{
					RequestID:  req.Meta.RequestID,
					Status:     res.Status,
					ApprovalID: res.ApprovalID,
					MessageID:  res.MessageID,
				},
			}, nil
		},
	)
}

func describeSendTarget(rawTarget, replyTo string) string {
	if rawTarget != "" {
		return rawTarget
	}
	return "reply:" + replyTo
}

func resolveSendTarget(ctx context.Context, svc OutboundService, rawTarget string) (targetType, targetID, targetName string, err error) {
	rawTarget = strings.TrimSpace(rawTarget)
	if rawTarget == "" {
		return "", "", "", nil
	}
	if strings.HasPrefix(rawTarget, "oc_") {
		return "chat_id", rawTarget, "", nil
	}
	if strings.HasPrefix(rawTarget, "ou_") {
		return "open_id", rawTarget, "", nil
	}
	chats, _, listErr := svc.ListOutboundChats(ctx, rawTarget)
	if listErr != nil {
		return "", "", "", fmt.Errorf("按群名检索 %q 失败：%v（可直接传 chat_id 如 `oc_...`）", rawTarget, listErr)
	}
	if len(chats) == 0 {
		return "", "", "", fmt.Errorf("未找到名称匹配 %q 的飞书群（请改用精确群名或 `oc_...`）", rawTarget)
	}
	// Prefer exact case-insensitive name match when multiple chats match by substring.
	var exact []core.OutboundChatOption
	for _, c := range chats {
		if strings.EqualFold(strings.TrimSpace(c.Name), rawTarget) {
			exact = append(exact, c)
		}
	}
	if len(exact) == 1 {
		return "chat_id", exact[0].ChatID, exact[0].Name, nil
	}
	if len(chats) == 1 {
		return "chat_id", chats[0].ChatID, chats[0].Name, nil
	}
	var names []string
	for i, c := range chats {
		if i >= 5 {
			break
		}
		names = append(names, fmt.Sprintf("%s (`%s`)", c.Name, c.ChatID))
	}
	return "", "", "", fmt.Errorf("群名 %q 匹配到多个群，请指定精确群名或 `oc_...`：\n- %s", rawTarget, strings.Join(names, "\n- "))
}

func formatOutboundResultText(res core.OutboundSendResult) string {
	target := res.TargetID
	if res.TargetName != "" {
		target = fmt.Sprintf("%s（`%s`）", res.TargetName, res.TargetID)
	}
	identityLabel := "机器人 (bot)"
	if res.Identity == core.OutboundIdentityUser {
		identityLabel = "个人身份 (user)"
	}

	switch res.Status {
	case core.OutboundStatusDryRun:
		return fmt.Sprintf("🧪 **Dry-Run 预检通过（未发送）**\n- 身份：%s\n- 目标：%s\n- 策略判定：`%s`（`%s`）",
			identityLabel, target, res.PolicyAction, res.PolicyReason)
	case core.OutboundStatusPendingApproval:
		note := ""
		if res.NotificationError != "" {
			note = "\n- ⚠️ 审批卡推送异常：" + res.NotificationError
		}
		return fmt.Sprintf("🛂 **已生成外发审批单** `%s`\n- 身份：%s\n- 目标：%s\n- 请在飞书私聊或 Web 控制台确认批准后再发出。%s",
			res.ApprovalID, identityLabel, target, note)
	case core.OutboundStatusSent:
		return fmt.Sprintf("✅ **消息已发送**\n- 身份：%s\n- 目标：%s\n- 消息 ID：`%s`", identityLabel, target, res.MessageID)
	case core.OutboundStatusDeduplicated:
		return fmt.Sprintf("ℹ️ 命中幂等去重（消息 ID `%s` / 审批单 `%s`）。", res.MessageID, res.ApprovalID)
	case core.OutboundStatusBlocked:
		return fmt.Sprintf("⛔ **外发已被拦截**（`%s`）：%s", res.ErrorCode, res.Message)
	default:
		return fmt.Sprintf("⚠️ 外发状态 `%s`：%s", res.Status, res.Message)
	}
}
