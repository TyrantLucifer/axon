package outbound

import (
	"context"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

// OutboundSender is Axon's unified outbound transport plugin contract
// (e.g. FeishuBotSender for official Feishu/Lark OpenAPI bot delivery).
type OutboundSender interface {
	Name() string
	Identity() core.OutboundIdentity
	Capabilities() core.OutboundSenderCaps
	Health(ctx context.Context) core.OutboundSenderHealth
	Send(ctx context.Context, req core.OutboundSendReq) (core.OutboundTransportResult, error)
}

// CardPatcher is an optional extension implemented by bot senders that can patch interactive cards in place.
type CardPatcher interface {
	PatchCard(ctx context.Context, messageID string, card map[string]any) error
}

// SessionInfo reports whether an originating MCP session is delegated or read-only.
type SessionInfo struct {
	SessionID     string
	Title         string
	IsDelegated   bool
	IsReadOnly    bool
	AgentPresetID string
}

// SessionInspector resolves session metadata so Gateway can mechanically enforce
// the read-only delegation guardrail on MCP callers. Lookup errors fail closed.
type SessionInspector interface {
	InspectSession(ctx context.Context, sessionID string) (SessionInfo, error)
}

// MessageChatResolver resolves the authoritative Feishu chat_id owning an existing message_id (om_...).
// Used to ensure reply and patch requests cannot bypass blacklist/whitelist/rate-limit policies.
type MessageChatResolver interface {
	ResolveMessageChatID(ctx context.Context, messageID string) (string, error)
}

// PolicyProvider supplies live outbound policy configuration, owner ID, and workspace membership.
type PolicyProvider interface {
	OutboundConfig() core.FeishuOutboundConfig
	OwnerOpenID(ctx context.Context) string
	IsWorkspaceChat(ctx context.Context, chatID string) bool
}

// OwnerDMChecker is an optional extension on PolicyProvider identifying whether an oc_... chat_id
// is the verified 1:1 P2P DM chat between the Axon Bot and the owner.
type OwnerDMChecker interface {
	IsOwnerDMChat(ctx context.Context, chatID string) bool
}

// TargetResolver resolves human-readable labels for target IDs (best-effort for cards & audit logs).
type TargetResolver interface {
	ResolveTargetName(ctx context.Context, targetType, targetID string) string
}

// ApprovalNotifier sends an interactive confirmation card to the owner when a request requires approval.
type ApprovalNotifier interface {
	NotifyOutboundApproval(ctx context.Context, approval core.OutboundApproval) (cardMsgID string, err error)
}

// Store defines the persistence contract required by Outbound Gateway (implemented by *store.Store).
type Store interface {
	CreateOutboundApproval(ctx context.Context, a core.OutboundApproval) error
	SetOutboundApprovalCardMsgID(ctx context.Context, id, cardMsgID string) error
	GetOutboundApproval(ctx context.Context, id string) (core.OutboundApproval, error)
	FindActiveApprovalByIdempotencyKey(ctx context.Context, idempotencyKey string, now time.Time) (core.OutboundApproval, bool, error)
	IsOutboundApprovalCardMessage(ctx context.Context, messageID string) (bool, error)
	ListOutboundApprovals(ctx context.Context, statusFilter string, limit int) ([]core.OutboundApproval, error)
	CountPendingOutboundApprovals(ctx context.Context, now time.Time) (int, error)
	ClaimOutboundApproval(ctx context.Context, id, expectedSHA256 string, now time.Time) (core.OutboundApproval, error)
	FinishOutboundApproval(ctx context.Context, id, status, sentMessageID, errMsg string) error
	RejectOutboundApproval(ctx context.Context, id, reason string, now time.Time) (core.OutboundApproval, error)
	AppendOutboundAudit(ctx context.Context, rec core.OutboundAuditRecord) error
	FindRecentSentAuditByIdempotencyKey(ctx context.Context, idempotencyKey string, since time.Time) (core.OutboundAuditRecord, bool, error)
	ListOutboundAudit(ctx context.Context, limit int) ([]core.OutboundAuditRecord, error)
}
