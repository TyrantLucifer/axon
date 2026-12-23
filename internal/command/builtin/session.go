package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/core"
)

const (
	ViewKindCommandsCatalog = "command.catalog"
	ViewKindSessionDiff     = "session.diff"
	ViewKindSessionForked   = "session.forked"
	ViewKindAgentsList      = "agent.list"
)

// SessionOpsService is the narrow interface for cross-surface session control commands.
type SessionOpsService interface {
	GetDiff(ctx context.Context, sessionID string) (core.DiffSnapshot, error)
	CancelTurn(ctx context.Context, sessionID string) error
	ForkSession(ctx context.Context, sourceSessionID string, opts core.ForkSessionOptions) (core.Session, error)
	ListAgentPresets() ([]core.AgentPreset, error)
}

// RegisterCommandsCatalog registers `/commands` (alias `/cmds`) to render the live
// self-describing command list filtered for the caller's origin and identity.
func RegisterCommandsCatalog(reg *command.Registry) error {
	spec := command.Spec{
		Name:              "commands",
		Aliases:           []string{"cmds"},
		Group:             "diagnostic",
		Summary:           "查看当前入口与权限下全部可用命令",
		Usage:             "/commands [关键词]",
		AllowInAxonPrefix: true,
		Auth:              command.AuthAny,
		Visibility:        command.VisibilityInPlace,
	}
	return reg.RegisterQuery(spec, func(_ context.Context, req command.Request, inv command.Invocation) (command.Result, error) {
		entries := reg.Catalog(req.Meta.Principal)
		q := strings.ToLower(strings.TrimSpace(inv.Args))
		var filtered []command.CatalogEntry
		for _, e := range entries {
			if q == "" || strings.Contains(strings.ToLower(e.Name+" "+e.Summary+" "+e.Group), q) {
				filtered = append(filtered, e)
			}
		}
		var b strings.Builder
		fmt.Fprintf(&b, "📚 **Axon 可用命令（共 %d 个）**\n", len(filtered))
		for _, e := range filtered {
			fmt.Fprintf(&b, "- `/%s`：%s\n", e.Name, e.Summary)
		}
		if len(filtered) == 0 {
			b.WriteString("未匹配到命令。")
		}
		return command.Result{
			Status:         command.MatchMatched,
			Command:        spec.Name,
			OutputAudience: command.ComputeOutputAudience(spec, req, inv),
			ViewKind:       ViewKindCommandsCatalog,
			ViewData:       filtered,
			Text:           strings.TrimSpace(b.String()),
		}, nil
	})
}

// RegisterSessionOps registers cross-surface `/diff`, `/stop`, `/fork`, and `/agents` commands
// so Web, CLI, and Feishu all share one consistent implementation.
func RegisterSessionOps(reg *command.Registry, svc SessionOpsService) error {
	privateSessionOrigins := []core.Origin{
		core.OriginFeishuDM,
		core.OriginFeishuWorkspace,
		core.OriginWeb,
		core.OriginCLI,
	}

	// 1. /diff
	if err := reg.RegisterQuery(command.Spec{
		Name:           "diff",
		Group:          "session",
		Summary:        "查看当前会话工作区的 Git 变更摘要",
		Usage:          "/diff",
		AllowedOrigins: privateSessionOrigins,
		Auth:           command.AuthVerifiedOwner,
		Visibility:     command.VisibilityWorkspaceOrDM,
	}, func(ctx context.Context, req command.Request, _ command.Invocation) (command.Result, error) {
		if svc == nil {
			return command.Result{}, fmt.Errorf("会话服务未就绪")
		}
		if strings.TrimSpace(req.SessionID) == "" {
			return command.Result{Status: command.MatchInvalid, ErrorCode: "NO_ACTIVE_SESSION", Message: "当前尚未绑定会话，请先选择或创建会话。"}, nil
		}
		snap, err := svc.GetDiff(ctx, req.SessionID)
		if err != nil {
			return command.Result{}, fmt.Errorf("无法获取变更: %w", err)
		}
		summary := strings.TrimSpace(snap.Stat)
		if summary == "" {
			summary = strings.TrimSpace(snap.Status)
		}
		if summary == "" {
			summary = "当前工作区无未提交的代码变更。"
		} else {
			summary = "```text\n" + truncateRunesCmd(summary, 3500) + "\n```"
		}
		return command.Result{
			Status:   command.MatchMatched,
			ViewKind: ViewKindSessionDiff,
			ViewData: snap,
			Text:     summary,
			Receipt:  &command.Receipt{RequestID: req.Meta.RequestID, Status: "completed", SessionID: req.SessionID},
		}, nil
	}); err != nil {
		return err
	}

	// 2. /stop
	if err := reg.RegisterQuery(command.Spec{
		Name:           "stop",
		Group:          "session",
		Summary:        "立即停止当前会话正在运行的 Agent 轮次",
		Usage:          "/stop",
		AllowedOrigins: privateSessionOrigins,
		Auth:           command.AuthVerifiedOwner,
		Visibility:     command.VisibilityInPlace,
	}, func(ctx context.Context, req command.Request, _ command.Invocation) (command.Result, error) {
		if svc == nil {
			return command.Result{}, fmt.Errorf("会话服务未就绪")
		}
		if strings.TrimSpace(req.SessionID) == "" {
			return command.Result{Status: command.MatchInvalid, ErrorCode: "NO_ACTIVE_SESSION", Message: "当前没有活跃会话可停止。"}, nil
		}
		if err := svc.CancelTurn(ctx, req.SessionID); err != nil {
			return command.Result{}, fmt.Errorf("停止失败: %w", err)
		}
		return command.Result{
			Status:  command.MatchMatched,
			Text:    "⏹️ 已发送停止指令。",
			Receipt: &command.Receipt{RequestID: req.Meta.RequestID, Status: "completed", SessionID: req.SessionID},
		}, nil
	}); err != nil {
		return err
	}

	// 3. /fork [新标题]
	if err := reg.RegisterQuery(command.Spec{
		Name:           "fork",
		Group:          "session",
		Summary:        "从当前会话分叉出一个独立新分支并自动切换",
		Usage:          "/fork [新会话标题]",
		AllowedOrigins: privateSessionOrigins,
		Auth:           command.AuthVerifiedOwner,
		Visibility:     command.VisibilityInPlace,
	}, func(ctx context.Context, req command.Request, inv command.Invocation) (command.Result, error) {
		if svc == nil {
			return command.Result{}, fmt.Errorf("会话服务未就绪")
		}
		if strings.TrimSpace(req.SessionID) == "" {
			return command.Result{Status: command.MatchInvalid, ErrorCode: "NO_ACTIVE_SESSION", Message: "当前尚未绑定会话，无法执行 /fork。"}, nil
		}
		forked, err := svc.ForkSession(ctx, req.SessionID, core.ForkSessionOptions{Title: strings.TrimSpace(inv.Args)})
		if err != nil {
			return command.Result{}, fmt.Errorf("分叉会话失败: %w", err)
		}
		return command.Result{
			Status:   command.MatchMatched,
			ViewKind: ViewKindSessionForked,
			ViewData: forked,
			Text:     fmt.Sprintf("🌿 已从 `%s` 分叉出新会话 `%s`（%s）。", req.SessionID, forked.ID, forked.Title),
			Receipt:  &command.Receipt{RequestID: req.Meta.RequestID, Status: "completed", SessionID: forked.ID},
		}, nil
	}); err != nil {
		return err
	}

	// 4. /agents
	return reg.RegisterQuery(command.Spec{
		Name:           "agents",
		BareAliases:    []string{"专家"},
		Group:          "agent",
		Summary:        "列出所有可用的专家预设及其 @别名",
		Usage:          "/agents",
		AllowedOrigins: privateSessionOrigins,
		Auth:           command.AuthAny,
		Visibility:     command.VisibilityInPlace,
	}, func(_ context.Context, req command.Request, _ command.Invocation) (command.Result, error) {
		if svc == nil {
			return command.Result{}, fmt.Errorf("专家预设服务未就绪")
		}
		presets, err := svc.ListAgentPresets()
		if err != nil {
			return command.Result{}, fmt.Errorf("读取专家预设失败: %w", err)
		}
		var b strings.Builder
		b.WriteString("可用专家预设（发新话题首句 `@别名 内容` 即可直接召唤，或在对话中发 `@别名 子任务` / `/delegate @别名 子任务` 后台委派）：\n")
		for _, p := range presets {
			aliases := "@" + p.ID
			for _, a := range p.Aliases {
				aliases += " / @" + a
			}
			fmt.Fprintf(&b, "- %s **%s**（%s · 引擎 `%s`）：%s\n", p.Avatar, p.Name, aliases, p.Worker, p.Description)
		}
		return command.Result{
			Status:   command.MatchMatched,
			ViewKind: ViewKindAgentsList,
			ViewData: presets,
			Text:     strings.TrimSpace(b.String()),
			Receipt:  &command.Receipt{RequestID: req.Meta.RequestID, Status: "completed"},
		}, nil
	})
}
