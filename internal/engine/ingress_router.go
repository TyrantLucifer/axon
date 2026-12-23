package engine

import (
	"context"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
)

const (
	phaseTextExecutionSession = "正在拉取群聊上下文并分析..."
	phaseTextSuperBrain       = "正在拉取群聊上下文并调度中枢主脑..."
)

// ResolveIngress implements the unified Layer 4 ingress router across all surfaces
// (Feishu DM, public group, topic group, monitor alert, Web, and CLI).
func (m *Manager) ResolveIngress(ctx context.Context, env core.IngressEnvelope) core.IngressDecision {
	reqID := strings.TrimSpace(env.RequestID)
	if reqID == "" {
		reqID = newPrefixedID("req")
	}

	zone := m.resolveIngressZone(ctx, env)
	chType := normalizeIngressChannel(env)
	audience := core.WorldAudiencePrivate
	if chType == core.IngressChannelPublicGroup || env.IsPublicGroup {
		audience = core.WorldAudiencePublicGroup
	}

	text := strings.TrimSpace(env.Text)
	boundSessionID := strings.TrimSpace(env.BoundSessionID)
	isMergeForward := strings.EqualFold(strings.TrimSpace(env.MessageType), "merge_forward")
	explicitSuper := env.ExplicitSuper || hasExplicitSuperPrefix(text)

	dec := core.IngressDecision{
		RequestID: reqID,
		Zone:      zone,
		Audience:  audience,
	}

	switch chType {
	case core.IngressChannelPublicGroup:
		dec.Audience = core.WorldAudiencePublicGroup
		if explicitSuper || isMergeForward {
			dec.Action = core.IngressActionRouteSuperBrain
			// Codex P0-2: never echo private SuperBrain context back into a shared coworker group.
			dec.ReplyPrivatelyOnly = true
			dec.PhaseText = phaseTextSuperBrain
			dec.Reason = "public group explicit super or merge_forward routes privately to super brain"
		} else if boundSessionID != "" {
			dec.Action = core.IngressActionRouteExisting
			dec.TargetSessionID = boundSessionID
			dec.PhaseText = phaseTextExecutionSession
			dec.Reason = "public group bound thread routes to existing execution session"
		} else if text == "" {
			dec.Action = core.IngressActionIgnore
			dec.Reason = "empty public group message without super intent or bound thread"
		} else {
			dec.Action = core.IngressActionCreateExecution
			dec.PhaseText = phaseTextExecutionSession
			dec.Reason = "public group request creates isolated group execution session"
		}

	case core.IngressChannelDM:
		if isMergeForward {
			dec.Action = core.IngressActionRouteSuperBrain
			// P2P DM merge_forward binds only this message/card without hijacking sticky DM binding.
			dec.ShouldBindDM = false
			dec.PhaseText = phaseTextSuperBrain
			dec.Reason = "dm merge_forward routes to super brain without sticky dm binding"
		} else if explicitSuper {
			dec.Action = core.IngressActionRouteSuperBrain
			dec.ShouldBindDM = false
			dec.PhaseText = phaseTextSuperBrain
			dec.Reason = "dm explicit /super routes to super brain"
		} else if boundSessionID != "" {
			dec.Action = core.IngressActionRouteExisting
			dec.TargetSessionID = boundSessionID
			dec.ShouldBindDM = true
			dec.PhaseText = phaseTextExecutionSession
			dec.Reason = "dm routes to currently bound session"
		} else {
			dec.Action = core.IngressActionRouteSuperBrain
			dec.ShouldBindDM = true
			dec.PhaseText = phaseTextSuperBrain
			dec.Reason = "unbound dm defaults to super brain"
		}

	case core.IngressChannelTopicGroup:
		if explicitSuper || isMergeForward {
			dec.Action = core.IngressActionRouteSuperBrain
			dec.PhaseText = phaseTextSuperBrain
			dec.Reason = "topic group explicit super or merge_forward routes to super brain"
		} else if boundSessionID != "" {
			dec.Action = core.IngressActionRouteExisting
			dec.TargetSessionID = boundSessionID
			dec.PhaseText = phaseTextExecutionSession
			dec.Reason = "topic group reply routes to bound thread session"
		} else if text == "" {
			dec.Action = core.IngressActionIgnore
			dec.Reason = "empty topic group message"
		} else {
			dec.Action = core.IngressActionCreateExecution
			dec.PhaseText = phaseTextExecutionSession
			dec.Reason = "topic group root message creates isolated execution session"
		}

	case core.IngressChannelMonitorAlert:
		if explicitSuper || boundSessionID == "" || strings.EqualFold(boundSessionID, "super") {
			dec.Action = core.IngressActionRouteSuperBrain
			dec.PhaseText = phaseTextSuperBrain
			dec.Reason = "monitor alert routes to super brain"
		} else {
			dec.Action = core.IngressActionRouteExisting
			dec.TargetSessionID = boundSessionID
			dec.PhaseText = phaseTextExecutionSession
			dec.Reason = "monitor alert routes to bound execution session"
		}

	case core.IngressChannelWeb, core.IngressChannelCLI:
		if explicitSuper || isMergeForward {
			dec.Action = core.IngressActionRouteSuperBrain
			dec.PhaseText = phaseTextSuperBrain
			dec.Reason = "explicit super request routes to super brain"
		} else if boundSessionID != "" {
			dec.Action = core.IngressActionRouteExisting
			dec.TargetSessionID = boundSessionID
			dec.PhaseText = phaseTextExecutionSession
			dec.Reason = "request routes to bound session"
		} else {
			dec.Action = core.IngressActionCreateExecution
			dec.PhaseText = phaseTextExecutionSession
			dec.Reason = "request creates new execution session"
		}

	default:
		if explicitSuper || isMergeForward {
			dec.Action = core.IngressActionRouteSuperBrain
			dec.PhaseText = phaseTextSuperBrain
			dec.Reason = "default explicit super routes to super brain"
		} else if boundSessionID != "" {
			dec.Action = core.IngressActionRouteExisting
			dec.TargetSessionID = boundSessionID
			dec.PhaseText = phaseTextExecutionSession
			dec.Reason = "default routes to bound session"
		} else {
			dec.Action = core.IngressActionCreateExecution
			dec.PhaseText = phaseTextExecutionSession
			dec.Reason = "default creates execution session"
		}
	}

	// Reconcile TargetSessionID / PhaseText / P0-2 privacy guard against existing session metadata.
	if dec.Action == core.IngressActionRouteSuperBrain {
		if chType == core.IngressChannelPublicGroup || env.IsPublicGroup {
			dec.ReplyPrivatelyOnly = true
		}
		if dec.TargetSessionID == "" && m != nil && m.store != nil {
			if superSess, err := m.store.FindSuperSessionByZone(ctx, dec.Zone); err == nil {
				dec.TargetSessionID = superSess.ID
			}
		}
	} else if dec.Action == core.IngressActionRouteExisting && dec.TargetSessionID != "" && m != nil && m.store != nil {
		if sess, err := m.store.GetSession(ctx, dec.TargetSessionID); err == nil && sess.IsSuper {
			dec.PhaseText = phaseTextSuperBrain
			if chType == core.IngressChannelPublicGroup || env.IsPublicGroup {
				dec.ReplyPrivatelyOnly = true
			}
		}
	}

	return dec
}

func (m *Manager) resolveIngressZone(ctx context.Context, env core.IngressEnvelope) string {
	if strings.TrimSpace(env.Zone) != "" {
		return core.NormalizeWorldZone(env.Zone)
	}
	if pid := strings.TrimSpace(env.ProjectID); pid != "" && m != nil && m.store != nil {
		if proj, err := m.store.GetProject(ctx, pid); err == nil && strings.TrimSpace(proj.Zone) != "" {
			return core.NormalizeWorldZone(proj.Zone)
		}
	}
	if m != nil && strings.TrimSpace(m.defaultZone) != "" {
		return core.NormalizeWorldZone(m.defaultZone)
	}
	return core.WorldZoneCorp
}

func normalizeIngressChannel(env core.IngressEnvelope) core.IngressChannelType {
	if env.ChannelType != "" {
		return env.ChannelType
	}
	if env.IsPublicGroup {
		return core.IngressChannelPublicGroup
	}
	if env.IsTopicGroup {
		return core.IngressChannelTopicGroup
	}
	switch strings.ToLower(strings.TrimSpace(env.Surface)) {
	case "web":
		return core.IngressChannelWeb
	case "cli", "tui":
		return core.IngressChannelCLI
	default:
		return core.IngressChannelDM
	}
}

func hasExplicitSuperPrefix(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	for _, cmd := range []string{"/super", "/boss", "/core"} {
		if lower == cmd {
			return true
		}
		if strings.HasPrefix(lower, cmd) {
			next := lower[len(cmd)]
			if next == ' ' || next == '\t' || next == '\n' || next == '\r' || next == ':' {
				return true
			}
		}
	}
	return false
}
