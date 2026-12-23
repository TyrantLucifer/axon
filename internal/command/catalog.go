package command

import (
	"fmt"
	"sort"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
)

// CatalogEntry is the self-describing metadata exported via GET /api/v1/commands
// for Web `/` autocomplete and `/help` generation.
type CatalogEntry struct {
	Name              string        `json:"name"`
	Aliases           []string      `json:"aliases,omitempty"`
	BareAliases       []string      `json:"bare_aliases,omitempty"`
	Subcommands       []string      `json:"subcommands,omitempty"`
	Group             string        `json:"group"`
	Summary           string        `json:"summary"`
	Usage             string        `json:"usage,omitempty"`
	Examples          []string      `json:"examples,omitempty"`
	Auth              string        `json:"auth"`
	Visibility        string        `json:"visibility"`
	AllowInAxonPrefix bool          `json:"allow_in_axon_prefix,omitempty"`
	NeedsGroupContext bool          `json:"needs_group_context,omitempty"`
	Flags             []FlagSpec    `json:"flags,omitempty"`
	AllowedOrigins    []core.Origin `json:"allowed_origins,omitempty"`
	IsCustom          bool          `json:"is_custom,omitempty"`
}

// Catalog returns commands visible to the caller's principal and origin,
// strictly hiding unauthorized or out-of-scope entries.
func (r *Registry) Catalog(principal core.Principal) []CatalogEntry {
	snap := r.currentSnapshot()
	out := make([]CatalogEntry, 0, len(snap.entries))
	for _, e := range snap.entries {
		spec := e.Spec
		if spec.Hidden {
			continue
		}
		if spec.Auth == AuthVerifiedOwner && !principal.IsVerifiedOwner() {
			continue
		}
		if len(spec.AllowedOrigins) > 0 && principal.Origin != "" {
			allowed := false
			for _, o := range spec.AllowedOrigins {
				if o == principal.Origin {
					allowed = true
					break
				}
			}
			if !allowed {
				continue
			}
		}
		out = append(out, CatalogEntry{
			Name:              spec.Name,
			Aliases:           append([]string(nil), spec.Aliases...),
			BareAliases:       append([]string(nil), spec.BareAliases...),
			Subcommands:       append([]string(nil), spec.Subcommands...),
			Group:             spec.Group,
			Summary:           spec.Summary,
			Usage:             spec.Usage,
			Examples:          append([]string(nil), spec.Examples...),
			Auth:              spec.Auth.String(),
			Visibility:        spec.Visibility.String(),
			AllowInAxonPrefix: spec.AllowInAxonPrefix,
			NeedsGroupContext: spec.NeedsGroupContext,
			Flags:             append([]FlagSpec(nil), spec.Flags...),
			AllowedOrigins:    append([]core.Origin(nil), spec.AllowedOrigins...),
			IsCustom:          e.IsCustom,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Group != out[j].Group {
			return out[i].Group < out[j].Group
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Explanation is the structured, zero-side-effect diagnostic report returned by Explain / `/explain`.
type Explanation struct {
	Input             string        `json:"input"`
	Status            string        `json:"status"`
	Command           string        `json:"command,omitempty"`
	ViaAxonPrefix     bool          `json:"via_axon_prefix,omitempty"`
	Origin            core.Origin   `json:"origin,omitempty"`
	VerifiedOwner     bool          `json:"verified_owner"`
	Action            string        `json:"action,omitempty"`
	ExecutionMode     string        `json:"execution_mode,omitempty"`
	OutputAudience    core.Audience `json:"output_audience,omitempty"`
	NeedsGroupContext bool          `json:"needs_group_context,omitempty"`
	RuntimeChecks     []string      `json:"runtime_checks,omitempty"`
	ErrorCode         string        `json:"error_code,omitempty"`
	Message           string        `json:"message,omitempty"`
	Summary           string        `json:"summary,omitempty"`
}

// Explain runs pure Resolve + Plan calculation with zero network/DB/context/audit side effects.
func (r *Registry) Explain(req Request, targetInput string) Explanation {
	res := r.Resolve(req, targetInput)
	exp := Explanation{
		Input:         strings.TrimSpace(targetInput),
		Status:        res.Status.String(),
		Command:       res.Invocation.CommandName,
		ViaAxonPrefix: res.Invocation.ViaAxonPrefix,
		Origin:        req.Meta.Principal.Origin,
		VerifiedOwner: req.Meta.Principal.IsVerifiedOwner(),
		ErrorCode:     res.ErrorCode,
		Message:       res.Message,
	}
	if res.Plan != nil {
		exp.Action = res.Plan.Action
		exp.ExecutionMode = res.Plan.Mode.String()
		exp.OutputAudience = res.Plan.TargetAudience
		exp.NeedsGroupContext = res.Plan.NeedsGroupContext
		exp.RuntimeChecks = append([]string(nil), res.Plan.RuntimeChecks...)
		exp.Summary = res.Plan.Summary
	}
	if res.Status == MatchNoMatch {
		if res.Invocation.Escaped {
			exp.Summary = "已转义：将剥离前导反斜杠并按普通文本发送给当前会话。"
		} else {
			exp.Summary = "未命中命令内核：将按普通对话 / Ingress 路由处理。"
		}
	}
	return exp
}

// FormatExplanation renders an Explanation as concise human-readable Markdown text.
func FormatExplanation(exp Explanation) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**命令诊断 · `/explain`**\n")
	fmt.Fprintf(&b, "- 输入：`%s`\n", exp.Input)
	fmt.Fprintf(&b, "- 匹配结果：`%s`", exp.Status)
	if exp.Command != "" {
		fmt.Fprintf(&b, "（命令 `/%s`", exp.Command)
		if exp.ViaAxonPrefix {
			b.WriteString(" · 经由 `/axon` 外壳")
		}
		b.WriteString("）")
	}
	b.WriteString("\n")
	if exp.Origin != "" {
		fmt.Fprintf(&b, "- 入口与身份：`%s`（已验证 Owner=%v）\n", exp.Origin, exp.VerifiedOwner)
	}
	if exp.Action != "" {
		fmt.Fprintf(&b, "- 计划动作：`%s`（模式：`%s`）\n", exp.Action, exp.ExecutionMode)
	}
	if exp.OutputAudience != "" {
		fmt.Fprintf(&b, "- 结果投递边界：`%s`\n", exp.OutputAudience)
	}
	if exp.NeedsGroupContext {
		b.WriteString("- 群上下文：需要懒加载当前话题/群消息上下文\n")
	}
	if len(exp.RuntimeChecks) > 0 {
		fmt.Fprintf(&b, "- 运行时校验：`%s`\n", strings.Join(exp.RuntimeChecks, "`, `"))
	}
	if exp.ErrorCode != "" || exp.Message != "" {
		fmt.Fprintf(&b, "- 原因：`%s` %s\n", exp.ErrorCode, exp.Message)
	} else if exp.Summary != "" {
		fmt.Fprintf(&b, "- 说明：%s\n", exp.Summary)
	}
	return strings.TrimSpace(b.String())
}
