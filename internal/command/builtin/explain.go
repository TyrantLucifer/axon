package builtin

import (
	"context"
	"strings"

	"github.com/TyrantLucifer/axon/internal/command"
)

const ViewKindExplain = "command.explain"

// RegisterExplain registers the zero-side-effect `/explain <command>` diagnostic command.
func RegisterExplain(reg *command.Registry) error {
	spec := command.Spec{
		Name:              "explain",
		Group:             "diagnostic",
		Summary:           "零副作用诊断命令的路由、权限、上下文与投递边界",
		Usage:             "/explain <命令文本>",
		Examples:          []string{"/explain /todo 明天跟进", "/explain /send --as user --to oc_xxx hi"},
		AllowInAxonPrefix: true,
		Auth:              command.AuthAny,
		Visibility:        command.VisibilityInPlace,
		Hidden:            true,
	}
	return reg.RegisterPlanner(spec,
		func(req command.Request, inv command.Invocation) (command.Plan, command.MatchStatus, string, string) {
			if strings.TrimSpace(inv.Args) == "" {
				return command.Plan{}, command.MatchInvalid, "MISSING_TARGET", "用法：`/explain <待诊断命令>`，例如 `/explain /send --as user --to oc_xxx 你好`"
			}
			return command.Plan{
				Mode:              command.ModeSync,
				Command:           spec.Name,
				Action:            "command.explain",
				TargetAudience:    command.ComputeOutputAudience(spec, req, inv),
				NeedsGroupContext: false,
				Summary:           "纯内存计算目标命令的匹配、鉴权与投递计划（零网络、零落库、零审计）",
			}, command.MatchMatched, "", ""
		},
		func(_ context.Context, req command.Request, inv command.Invocation, plan command.Plan) (command.Result, error) {
			// Ensure Explain never triggers any GroupContextLoader or external I/O.
			pureReq := req
			pureReq.GroupContextLoader = nil
			exp := reg.Explain(pureReq, inv.Args)
			return command.Result{
				Status:         command.MatchMatched,
				Command:        spec.Name,
				Plan:           &plan,
				OutputAudience: plan.TargetAudience,
				ViewKind:       ViewKindExplain,
				ViewData:       exp,
				Text:           command.FormatExplanation(exp),
			}, nil
		},
	)
}
