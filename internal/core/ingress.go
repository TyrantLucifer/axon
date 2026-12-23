package core

import (
	"context"
	"strings"
)

type promptRequestIDKey struct{}
type promptPublicGroupKey struct{}
type callerSessionIDKey struct{}

// WithCallerSessionID attaches the calling Axon session ID (e.g. from X-Axon-Session-ID header)
// so World Model queries enforce caller compliance zone and TrustTier isolation.
func WithCallerSessionID(ctx context.Context, sessionID string) context.Context {
	id := strings.TrimSpace(sessionID)
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, callerSessionIDKey{}, id)
}

// CallerSessionIDFromContext retrieves the calling session ID attached via WithCallerSessionID.
func CallerSessionIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(callerSessionIDKey{}).(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// WithPromptRequestID attaches a unique request_id to ctx so Engine and Surfaces can correlate
// prompts, queued turns, EventUserMessage events, and Feishu reply cards deterministically.
func WithPromptRequestID(ctx context.Context, requestID string) context.Context {
	id := strings.TrimSpace(requestID)
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, promptRequestIDKey{}, id)
}

// PromptRequestIDFromContext retrieves the request_id attached via WithPromptRequestID.
func PromptRequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(promptRequestIDKey{}).(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// WithPromptPublicGroup marks whether the current prompt originates from a shared/public coworker group
// so Context Hydration enforces strict audience isolation.
func WithPromptPublicGroup(ctx context.Context, isPublic bool) context.Context {
	return context.WithValue(ctx, promptPublicGroupKey{}, isPublic)
}

// PromptIsPublicGroupFromContext returns true if the prompt is flagged as originating from a public group.
func PromptIsPublicGroupFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(promptPublicGroupKey{}).(bool)
	return v
}

// IngressChannelType classifies where an inbound message originated.
type IngressChannelType string

const (
	IngressChannelDM           IngressChannelType = "dm"
	IngressChannelPublicGroup  IngressChannelType = "public_group"
	IngressChannelTopicGroup   IngressChannelType = "topic_group"
	IngressChannelMonitorAlert IngressChannelType = "monitor_alert"
	IngressChannelWeb          IngressChannelType = "web"
	IngressChannelCLI          IngressChannelType = "cli"
)

// IngressAction specifies the deterministic routing target for an inbound message.
type IngressAction string

const (
	IngressActionRouteExisting   IngressAction = "route_existing"
	IngressActionCreateExecution IngressAction = "create_execution_session"
	IngressActionRouteSuperBrain IngressAction = "route_super_brain"
	IngressActionIgnore          IngressAction = "ignore"
)

// IngressEnvelope normalizes inbound interaction signals across all Surfaces (Feishu/Web/CLI).
type IngressEnvelope struct {
	RequestID      string             `json:"request_id"`
	Surface        string             `json:"surface"`
	ChannelType    IngressChannelType `json:"channel_type"`
	Zone           string             `json:"zone,omitempty"`
	ActorID        string             `json:"actor_id,omitempty"`
	IsOwner        bool               `json:"is_owner"`
	ChatID         string             `json:"chat_id,omitempty"`
	ChatName       string             `json:"chat_name,omitempty"`
	ThreadID       string             `json:"thread_id,omitempty"`
	RootMsgID      string             `json:"root_msg_id,omitempty"`
	MessageID      string             `json:"message_id,omitempty"`
	MessageType    string             `json:"message_type,omitempty"`
	Text           string             `json:"text"`
	BoundSessionID string             `json:"bound_session_id,omitempty"`
	ProjectID      string             `json:"project_id,omitempty"`
	IsTopicGroup   bool               `json:"is_topic_group,omitempty"`
	IsPublicGroup  bool               `json:"is_public_group,omitempty"`
	IsThreadReply  bool               `json:"is_thread_reply,omitempty"`
	MentionsBot    bool               `json:"mentions_bot,omitempty"`
	ExplicitSuper  bool               `json:"explicit_super,omitempty"`
}

// IngressDecision is the pure routing outcome returned by Engine's unified IngressRouter.
type IngressDecision struct {
	RequestID          string        `json:"request_id"`
	Action             IngressAction `json:"action"`
	TargetSessionID    string        `json:"target_session_id,omitempty"`
	Zone               string        `json:"zone"`
	Audience           string        `json:"audience"` // "private" | "public_group"
	ShouldBindDM       bool          `json:"should_bind_dm"`
	ReplyPrivatelyOnly bool          `json:"reply_privately_only"`
	PhaseText          string        `json:"phase_text,omitempty"`
	Reason             string        `json:"reason,omitempty"`
}
