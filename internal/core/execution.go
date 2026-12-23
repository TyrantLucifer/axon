package core

import (
	"context"
	"strings"
)

// Origin identifies the authoritative transport/channel through which a user command or prompt entered Axon.
type Origin string

const (
	OriginFeishuDM           Origin = "feishu_dm"
	OriginFeishuWorkspace    Origin = "feishu_workspace"
	OriginFeishuBotGroup     Origin = "feishu_bot_group"
	OriginFeishuWatchlist    Origin = "feishu_watchlist"
	OriginFeishuGlobalSearch Origin = "feishu_global_search"
	OriginWeb                Origin = "web"
	OriginCLI                Origin = "cli"
	OriginSystem             Origin = "system"
)

// IsSharedGroup reports whether the origin represents a non-workspace shared coworker group chat.
func (o Origin) IsSharedGroup() bool {
	switch o {
	case OriginFeishuBotGroup, OriginFeishuWatchlist, OriginFeishuGlobalSearch:
		return true
	default:
		return false
	}
}

// Audience classifies the visibility/privacy boundary of inputs and outputs.
type Audience string

const (
	AudiencePrivateOwner Audience = "private_owner"
	AudienceWorkspace    Audience = "workspace"
	AudienceSharedGroup  Audience = "shared_group"
)

// AudienceStrictness returns a monotonic strictness rank where higher is more private/restricted.
func AudienceStrictness(a Audience) int {
	switch a {
	case AudiencePrivateOwner:
		return 3
	case AudienceWorkspace:
		return 2
	case AudienceSharedGroup:
		return 1
	default:
		return 0
	}
}

// NarrowAudience returns the stricter (more private) of two audiences so delivery policy
// can only tighten visibility and never widen private data into a shared group.
func NarrowAudience(a, b Audience) Audience {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	if AudienceStrictness(a) >= AudienceStrictness(b) {
		return a
	}
	return b
}

// Principal captures the server-verified identity and execution constraints of the caller.
// Channel (Origin), verified identity (Verified/IsOwner), and delegation constraints are modeled separately.
type Principal struct {
	ActorID     string `json:"actor_id,omitempty"`
	Origin      Origin `json:"origin,omitempty"`
	Verified    bool   `json:"verified,omitempty"`
	IsOwner     bool   `json:"is_owner,omitempty"`
	IsDelegated bool   `json:"is_delegated,omitempty"`
	ReadOnly    bool   `json:"read_only,omitempty"`
}

// IsVerifiedOwner reports whether the caller passed strict non-empty identity verification as the Axon owner.
func (p Principal) IsVerifiedOwner() bool {
	return p.Verified && p.IsOwner
}

// ExecutionMeta carries immutable request/audience/principal metadata across command dispatch,
// in-memory prompt queues, super rollovers, and upgrade drain replays.
type ExecutionMeta struct {
	RequestID      string    `json:"request_id,omitempty"`
	Principal      Principal `json:"principal"`
	Zone           string    `json:"zone,omitempty"`
	SourceChatID   string    `json:"source_chat_id,omitempty"`
	InputAudience  Audience  `json:"input_audience,omitempty"`
	OutputAudience Audience  `json:"output_audience,omitempty"`
}

// IsPublicGroup reports whether either input or output audience crosses a shared coworker group.
func (m ExecutionMeta) IsPublicGroup() bool {
	return m.InputAudience == AudienceSharedGroup || m.OutputAudience == AudienceSharedGroup
}

type executionMetaKey struct{}

// WithExecutionMeta attaches an immutable ExecutionMeta copy to ctx and synchronizes legacy
// request_id / public_group context flags for full backward compatibility.
func WithExecutionMeta(ctx context.Context, meta ExecutionMeta) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	meta.RequestID = strings.TrimSpace(meta.RequestID)
	meta.Zone = strings.TrimSpace(meta.Zone)
	meta.SourceChatID = strings.TrimSpace(meta.SourceChatID)
	if meta.RequestID != "" {
		ctx = WithPromptRequestID(ctx, meta.RequestID)
	}
	if meta.IsPublicGroup() {
		ctx = WithPromptPublicGroup(ctx, true)
	}
	return context.WithValue(ctx, executionMetaKey{}, meta)
}

// ExecutionMetaFromContext retrieves ExecutionMeta attached via WithExecutionMeta.
func ExecutionMetaFromContext(ctx context.Context) (ExecutionMeta, bool) {
	if ctx == nil {
		return ExecutionMeta{}, false
	}
	meta, ok := ctx.Value(executionMetaKey{}).(ExecutionMeta)
	return meta, ok
}
