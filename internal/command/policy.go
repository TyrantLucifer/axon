package command

import (
	"fmt"

	"github.com/TyrantLucifer/axon/internal/core"
)

// EvaluateAccess checks origin allowlist, verified owner policy, and delegated/read-only boundaries.
func EvaluateAccess(spec Spec, req Request, inv Invocation) (allowed bool, errCode string, reason string) {
	origin := req.Meta.Principal.Origin

	// 1. Check origin allowlist.
	if len(spec.AllowedOrigins) > 0 && origin != "" {
		found := false
		for _, o := range spec.AllowedOrigins {
			if o == origin {
				found = true
				break
			}
		}
		if !found {
			return false, "ORIGIN_NOT_ALLOWED", fmt.Sprintf("命令 /%s 不允许在当前入口（%s）触发", spec.Name, origin)
		}
	}

	// 2. Check /axon <subcmd> envelope permission.
	if inv.ViaAxonPrefix && !spec.AllowInAxonPrefix {
		return false, "AXON_PREFIX_NOT_ALLOWED", fmt.Sprintf("命令 /%s 不支持通过 /axon 前缀触发", spec.Name)
	}

	// 3. Enforce verified owner auth (fail-closed).
	if spec.Auth == AuthVerifiedOwner && !req.Meta.Principal.IsVerifiedOwner() {
		return false, "OWNER_REQUIRED", fmt.Sprintf("命令 /%s 仅限已验证本人身份的 Owner 执行", spec.Name)
	}

	// 4. Delegated background workers cannot invoke owner control commands.
	if req.Meta.Principal.IsDelegated && spec.Auth == AuthVerifiedOwner {
		return false, "DELEGATED_FORBIDDEN", fmt.Sprintf("后台委派子会话禁止执行特权命令 /%s", spec.Name)
	}

	return true, "", ""
}

// ComputeOutputAudience computes the effective output audience for a command,
// guaranteeing that visibility policy can only narrow (never widen) privacy boundaries.
func ComputeOutputAudience(spec Spec, req Request, inv Invocation) core.Audience {
	inputAud := req.Meta.InputAudience
	if inputAud == "" {
		switch {
		case req.Meta.Principal.Origin.IsSharedGroup():
			inputAud = core.AudienceSharedGroup
		case req.Meta.Principal.Origin == core.OriginFeishuWorkspace:
			inputAud = core.AudienceWorkspace
		default:
			inputAud = core.AudiencePrivateOwner
		}
	}

	if inv.ReplyOverride == "private" {
		return core.AudiencePrivateOwner
	}

	switch spec.Visibility {
	case VisibilityDMOnly:
		return core.AudiencePrivateOwner
	case VisibilityWorkspaceOrDM:
		return core.NarrowAudience(inputAud, core.AudienceWorkspace)
	case VisibilityConfigurable:
		if inv.ReplyOverride == "private" {
			return core.AudiencePrivateOwner
		}
		if inv.ReplyOverride == "thread" && req.Meta.OutputAudience != "" {
			return core.NarrowAudience(req.Meta.OutputAudience, inputAud)
		}
		if req.Meta.OutputAudience != "" {
			return req.Meta.OutputAudience
		}
		return inputAud
	default: // VisibilityInPlace
		if req.Meta.OutputAudience != "" {
			return core.NarrowAudience(req.Meta.OutputAudience, inputAud)
		}
		return inputAud
	}
}
