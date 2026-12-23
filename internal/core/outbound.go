package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

type OutboundIdentity string

const (
	OutboundIdentityBot  OutboundIdentity = "bot"
	OutboundIdentityUser OutboundIdentity = "user"
)

type OutboundFormat string

const (
	OutboundFormatText     OutboundFormat = "text"
	OutboundFormatMarkdown OutboundFormat = "markdown"
	OutboundFormatCard     OutboundFormat = "card"
)

type OutboundCallerType string

const (
	OutboundCallerCLI    OutboundCallerType = "cli"
	OutboundCallerMCP    OutboundCallerType = "mcp"
	OutboundCallerWeb    OutboundCallerType = "web"
	OutboundCallerSlash  OutboundCallerType = "slash"
	OutboundCallerSystem OutboundCallerType = "system"
)

const (
	OutboundPolicyWhitelistOrApproval = "whitelist_or_approval"
	OutboundPolicyApprovalAlways      = "approval_always"

	OutboundStatusSent            = "sent"
	OutboundStatusDeduplicated    = "deduplicated"
	OutboundStatusPendingApproval = "pending_approval"
	OutboundStatusDryRun          = "dry_run"
	OutboundStatusBlocked         = "blocked"
	OutboundStatusRejected        = "rejected"
	OutboundStatusExpired         = "expired"
	OutboundStatusFailed          = "failed"
	OutboundStatusSending         = "sending"
	OutboundStatusPatched         = "patched"

	DefaultOutboundRateLimitPerMin = 10
	DefaultOutboundApprovalTTL     = 15 * time.Minute
	DefaultOutboundIdempotencyTTL  = time.Hour
)

var (
	feishuChatIDRe    = regexp.MustCompile(`^oc_[A-Za-z0-9_-]{4,128}$`)
	feishuOpenIDRe    = regexp.MustCompile(`^ou_[A-Za-z0-9_-]{4,128}$`)
	feishuUnionIDRe   = regexp.MustCompile(`^on_[A-Za-z0-9_-]{4,128}$`)
	feishuMessageIDRe = regexp.MustCompile(`^om_[A-Za-z0-9_-]{4,128}$`)
	atAllTagRe        = regexp.MustCompile(`(?i)<at\s+[^>]*(?:id|user_id|open_id)\s*=\s*["']?all["']?[^>]*>`)
	atAllTokenRe      = regexp.MustCompile(`(?i)(^|[\s\p{P}])(@all|@所有人)($|[\s\p{P}])`)
)

// FeishuOutboundConfig controls unified outbound Feishu delivery guardrails.
type FeishuOutboundConfig struct {
	Enabled         *bool    `json:"enabled,omitempty"`            // default: true when Feishu bot is configured
	BotPolicyMode   string   `json:"bot_policy_mode,omitempty"`    // "whitelist_or_approval" (default) | "approval_always"
	BotAllowChats   []string `json:"bot_allow_chats,omitempty"`    // exact oc_... chats where bot may send without approval
	ExcludeChats    []string `json:"exclude_chats,omitempty"`      // highest-priority blacklist (hard veto)
	RateLimitPerMin int      `json:"rate_limit_per_min,omitempty"` // per-(identity,target) limit, default 10
}

func (c FeishuOutboundConfig) EffectiveEnabled() bool {
	if c.Enabled == nil {
		return true
	}
	return *c.Enabled
}

func (c FeishuOutboundConfig) EffectiveBotPolicyMode() string {
	switch strings.ToLower(strings.TrimSpace(c.BotPolicyMode)) {
	case OutboundPolicyApprovalAlways:
		return OutboundPolicyApprovalAlways
	default:
		return OutboundPolicyWhitelistOrApproval
	}
}

func (c FeishuOutboundConfig) EffectiveRateLimitPerMin() int {
	if c.RateLimitPerMin <= 0 {
		return DefaultOutboundRateLimitPerMin
	}
	return c.RateLimitPerMin
}

// OutboundMention specifies an explicit @mention on a Feishu outbound message.
type OutboundMention struct {
	OpenID  string `json:"open_id,omitempty"`
	UnionID string `json:"union_id,omitempty"`
	Name    string `json:"name,omitempty"`
}

// OutboundSendReq is the unified transport-agnostic outbound message request.
type OutboundSendReq struct {
	Identity       OutboundIdentity  `json:"identity,omitempty"`
	Adapter        string            `json:"adapter,omitempty"`
	TargetType     string            `json:"target_type,omitempty"` // "chat_id" | "open_id"
	TargetID       string            `json:"target_id,omitempty"`   // oc_... | ou_...
	ReplyToMsgID   string            `json:"reply_to,omitempty"`    // om_...
	ReplyInThread  bool              `json:"reply_in_thread,omitempty"`
	Format         OutboundFormat    `json:"format,omitempty"` // text | markdown | card
	Title          string            `json:"title,omitempty"`
	Text           string            `json:"text,omitempty"`
	Card           map[string]any    `json:"card,omitempty"`
	Mentions       []OutboundMention `json:"mentions,omitempty"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
	ApprovalID     string            `json:"approval_id,omitempty"`
	DryRun         bool              `json:"dry_run,omitempty"`
	Reason         string            `json:"reason,omitempty"`
}

// OutboundCardPatchReq updates an already-sent Bot interactive card in place.
type OutboundCardPatchReq struct {
	MessageID string         `json:"message_id"`
	Card      map[string]any `json:"card"`
	Reason    string         `json:"reason,omitempty"`
}

// OutboundConstraints lets trusted server-side entrypoints (such as slash commands)
// apply stricter one-way guardrails on top of Gateway policy. Constraints may only tighten
// policy (never weaken blacklist, delegation, or existing approval rules).
type OutboundConstraints struct {
	RequireApproval bool `json:"require_approval,omitempty"`
}

// OutboundCaller captures the authenticated caller origin entering Outbound Gateway.
type OutboundCaller struct {
	Type           OutboundCallerType  `json:"type"`
	SessionID      string              `json:"session_id,omitempty"`
	SessionTitle   string              `json:"session_title,omitempty"`
	ActorID        string              `json:"actor_id,omitempty"`
	BypassApproval bool                `json:"bypass_approval,omitempty"` // honored strictly for local CLI (--yes); blacklist still vetoes
	HasWorkerCtx   bool                `json:"has_worker_ctx,omitempty"`
	Constraints    OutboundConstraints `json:"constraints,omitempty"`
}

// OutboundSenderCaps declares what a registered OutboundSender adapter supports.
type OutboundSenderCaps struct {
	Formats             []OutboundFormat `json:"formats"`
	SupportsReply       bool             `json:"supports_reply"`
	SupportsThreadReply bool             `json:"supports_thread_reply"`
	SupportsMentions    bool             `json:"supports_mentions"`
	SupportsCardPatch   bool             `json:"supports_card_patch"`
	AddsOfficialFooter  bool             `json:"adds_official_footer"`
}

func (c OutboundSenderCaps) SupportsFormat(format OutboundFormat) bool {
	for _, f := range c.Formats {
		if f == format {
			return true
		}
	}
	return false
}

// OutboundSenderHealth reports live readiness for a registered sender adapter.
type OutboundSenderHealth struct {
	Name         string             `json:"name"`
	Identity     OutboundIdentity   `json:"identity"`
	Ready        bool               `json:"ready"`
	AccountID    string             `json:"account_id,omitempty"`
	AccountName  string             `json:"account_name,omitempty"`
	Message      string             `json:"message,omitempty"`
	Capabilities OutboundSenderCaps `json:"capabilities"`
}

// OutboundTransportResult is returned by an OutboundSender on successful delivery.
type OutboundTransportResult struct {
	MessageID string `json:"message_id"`
	ChatID    string `json:"chat_id,omitempty"`
}

// OutboundSendResult is the unified response from Gateway.Send / ApproveAndSend.
type OutboundSendResult struct {
	Status            string           `json:"status"` // sent | deduplicated | pending_approval | dry_run | blocked | rejected | failed
	ErrorCode         string           `json:"error_code,omitempty"`
	Message           string           `json:"message,omitempty"`
	MessageID         string           `json:"message_id,omitempty"`
	ApprovalID        string           `json:"approval_id,omitempty"`
	PayloadSHA256     string           `json:"payload_sha256,omitempty"`
	Identity          OutboundIdentity `json:"identity"`
	Adapter           string           `json:"adapter,omitempty"`
	TargetType        string           `json:"target_type,omitempty"`
	TargetID          string           `json:"target_id,omitempty"`
	TargetName        string           `json:"target_name,omitempty"`
	Format            OutboundFormat   `json:"format,omitempty"`
	PolicyAction      string           `json:"policy_action,omitempty"` // allow | require_approval | deny
	PolicyReason      string           `json:"policy_reason,omitempty"`
	NotificationError string           `json:"notification_error,omitempty"`
	Deduplicated      bool             `json:"deduplicated,omitempty"`
	ExpiresAt         *time.Time       `json:"expires_at,omitempty"`
}

// OutboundApproval persists a payload-bound approval draft awaiting owner confirmation.
type OutboundApproval struct {
	ID                 string           `json:"id"`
	PayloadSHA256      string           `json:"payload_sha256"`
	IdempotencyKey     string           `json:"idempotency_key,omitempty"`
	Request            OutboundSendReq  `json:"request"`
	CallerType         string           `json:"caller_type"`
	CallerSessionID    string           `json:"caller_session_id,omitempty"`
	CallerSessionTitle string           `json:"caller_session_title,omitempty"`
	Identity           OutboundIdentity `json:"identity"`
	Adapter            string           `json:"adapter"`
	TargetType         string           `json:"target_type"`
	TargetID           string           `json:"target_id"`
	TargetName         string           `json:"target_name,omitempty"`
	Reason             string           `json:"reason,omitempty"`
	Status             string           `json:"status"` // pending | sending | sent | rejected | expired | failed
	ApprovalCardMsgID  string           `json:"approval_card_msg_id,omitempty"`
	SentMessageID      string           `json:"sent_message_id,omitempty"`
	ErrorMessage       string           `json:"error_message,omitempty"`
	ExpiresAt          time.Time        `json:"expires_at"`
	CreatedAt          time.Time        `json:"created_at"`
	UpdatedAt          time.Time        `json:"updated_at"`
}

// OutboundAuditRecord is an append-only audit entry for every outbound attempt.
type OutboundAuditRecord struct {
	ID              string           `json:"id"`
	ApprovalID      string           `json:"approval_id,omitempty"`
	IdempotencyKey  string           `json:"idempotency_key,omitempty"`
	CallerType      string           `json:"caller_type"`
	CallerSessionID string           `json:"caller_session_id,omitempty"`
	Identity        OutboundIdentity `json:"identity"`
	Adapter         string           `json:"adapter,omitempty"`
	TargetType      string           `json:"target_type,omitempty"`
	TargetID        string           `json:"target_id,omitempty"`
	TargetName      string           `json:"target_name,omitempty"`
	ReplyTo         string           `json:"reply_to,omitempty"`
	Format          OutboundFormat   `json:"format,omitempty"`
	PayloadSHA256   string           `json:"payload_sha256,omitempty"`
	ContentPreview  string           `json:"content_preview,omitempty"`
	Status          string           `json:"status"`
	SentMessageID   string           `json:"sent_message_id,omitempty"`
	ErrorMessage    string           `json:"error_message,omitempty"`
	DurationMs      int64            `json:"duration_ms,omitempty"`
	CreatedAt       time.Time        `json:"created_at"`
}

// OutboundStatusView summarizes outbound gateway configuration, senders, and pending queue count.
type OutboundStatusView struct {
	Enabled         bool                   `json:"enabled"`
	BotPolicyMode   string                 `json:"bot_policy_mode"`
	BotAllowChats   []string               `json:"bot_allow_chats"`
	ExcludeChats    []string               `json:"exclude_chats"`
	RateLimitPerMin int                    `json:"rate_limit_per_min"`
	OwnerOpenID     string                 `json:"owner_open_id,omitempty"`
	PendingCount    int                    `json:"pending_count"`
	Senders         []OutboundSenderHealth `json:"senders"`
}

// OutboundChatOption describes a visible Feishu chat annotated with outbound policy hints.
type OutboundChatOption struct {
	ChatID      string `json:"chat_id"`
	Name        string `json:"name"`
	ChatType    string `json:"chat_type,omitempty"`
	ChatMode    string `json:"chat_mode,omitempty"`
	IsWorkspace bool   `json:"is_workspace,omitempty"`
	InAllowlist bool   `json:"in_allowlist,omitempty"`
	InBlacklist bool   `json:"in_blacklist,omitempty"`
}

// NormalizeOutboundReq fills safe defaults without mutating caller slices/maps.
func NormalizeOutboundReq(req OutboundSendReq) OutboundSendReq {
	req.Identity = OutboundIdentity(strings.ToLower(strings.TrimSpace(string(req.Identity))))
	if req.Identity == "" {
		req.Identity = OutboundIdentityBot
	}
	req.Adapter = strings.TrimSpace(req.Adapter)
	req.TargetType = strings.ToLower(strings.TrimSpace(req.TargetType))
	req.TargetID = strings.TrimSpace(req.TargetID)
	req.ReplyToMsgID = strings.TrimSpace(req.ReplyToMsgID)
	req.Format = OutboundFormat(strings.ToLower(strings.TrimSpace(string(req.Format))))
	req.Title = strings.TrimSpace(req.Title)
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	req.ApprovalID = strings.TrimSpace(req.ApprovalID)
	req.Reason = strings.TrimSpace(req.Reason)

	if req.TargetType == "" && req.TargetID != "" {
		switch {
		case strings.HasPrefix(req.TargetID, "oc_"):
			req.TargetType = "chat_id"
		case strings.HasPrefix(req.TargetID, "ou_"):
			req.TargetType = "open_id"
		}
	}
	if req.Format == "" {
		if len(req.Card) > 0 {
			req.Format = OutboundFormatCard
		} else {
			req.Format = OutboundFormatText
		}
	}
	if len(req.Mentions) > 0 {
		cleaned := make([]OutboundMention, 0, len(req.Mentions))
		for _, m := range req.Mentions {
			m.OpenID = strings.TrimSpace(m.OpenID)
			m.UnionID = strings.TrimSpace(m.UnionID)
			m.Name = strings.TrimSpace(m.Name)
			if m.OpenID == "" && m.UnionID == "" && m.Name == "" {
				continue
			}
			cleaned = append(cleaned, m)
		}
		req.Mentions = cleaned
	}
	return req
}

// ValidateOutboundReq performs strict format & safety validation (ID formats, content presence, @all rejection).
func ValidateOutboundReq(req OutboundSendReq) error {
	switch req.Identity {
	case OutboundIdentityBot, OutboundIdentityUser:
	default:
		return fmt.Errorf("invalid identity %q (expected bot or user)", req.Identity)
	}

	if req.ReplyToMsgID == "" && req.TargetID == "" {
		return errors.New("either target_id or reply_to is required")
	}
	if req.TargetID != "" {
		if err := ValidateOutboundTargetID(req.TargetType, req.TargetID); err != nil {
			return err
		}
	}
	if req.ReplyToMsgID != "" {
		if err := ValidateOutboundMessageID(req.ReplyToMsgID); err != nil {
			return err
		}
	}
	if req.ReplyInThread && req.ReplyToMsgID == "" {
		return errors.New("reply_in_thread requires reply_to message_id")
	}

	switch req.Format {
	case OutboundFormatText, OutboundFormatMarkdown:
		if strings.TrimSpace(req.Text) == "" {
			return fmt.Errorf("text is required for format %q", req.Format)
		}
		if len(req.Card) > 0 {
			return fmt.Errorf("card payload is not allowed for format %q", req.Format)
		}
	case OutboundFormatCard:
		if len(req.Card) == 0 {
			return errors.New("card payload is required for format \"card\"")
		}
	default:
		return fmt.Errorf("invalid format %q (expected text, markdown, or card)", req.Format)
	}

	for _, m := range req.Mentions {
		if strings.EqualFold(m.OpenID, "all") || strings.EqualFold(m.UnionID, "all") {
			return errors.New("@all mentions are prohibited")
		}
		if m.OpenID != "" && !feishuOpenIDRe.MatchString(m.OpenID) {
			return fmt.Errorf("invalid mention open_id %q (expected ou_...)", m.OpenID)
		}
		if m.UnionID != "" && !feishuUnionIDRe.MatchString(m.UnionID) {
			return fmt.Errorf("invalid mention union_id %q (expected on_...)", m.UnionID)
		}
		if m.OpenID == "" && m.UnionID == "" {
			return errors.New("mention must specify open_id or union_id")
		}
	}

	if ContainsAtAll(req.Text, req.Mentions) || ContainsAtAll(req.Title, nil) {
		return errors.New("@all / @所有人 mentions are prohibited")
	}
	if req.Format == OutboundFormatCard && cardContainsAtAll(req.Card) {
		return errors.New("@all / @所有人 mentions inside card are prohibited")
	}
	return nil
}

// ValidateOutboundTargetID validates target_type and target_id strictly against Feishu ID patterns.
func ValidateOutboundTargetID(targetType, targetID string) error {
	targetType = strings.ToLower(strings.TrimSpace(targetType))
	targetID = strings.TrimSpace(targetID)
	switch targetType {
	case "chat_id":
		if !feishuChatIDRe.MatchString(targetID) {
			return fmt.Errorf("invalid chat_id %q (expected oc_...)", targetID)
		}
		return nil
	case "open_id":
		if !feishuOpenIDRe.MatchString(targetID) {
			return fmt.Errorf("invalid open_id %q (expected ou_...)", targetID)
		}
		return nil
	default:
		return fmt.Errorf("invalid target_type %q (expected chat_id or open_id)", targetType)
	}
}

// ValidateOutboundMessageID validates a Feishu om_... message ID.
func ValidateOutboundMessageID(msgID string) error {
	msgID = strings.TrimSpace(msgID)
	if !feishuMessageIDRe.MatchString(msgID) {
		return fmt.Errorf("invalid message_id %q (expected om_...)", msgID)
	}
	return nil
}

// ContainsAtAll detects explicit or embedded @all / @所有人 mentions.
func ContainsAtAll(text string, mentions []OutboundMention) bool {
	for _, m := range mentions {
		if strings.EqualFold(strings.TrimSpace(m.OpenID), "all") ||
			strings.EqualFold(strings.TrimSpace(m.UnionID), "all") ||
			strings.EqualFold(strings.TrimSpace(m.Name), "all") ||
			strings.TrimSpace(m.Name) == "所有人" {
			return true
		}
	}
	if text == "" {
		return false
	}
	if atAllTagRe.MatchString(text) {
		return true
	}
	return atAllTokenRe.MatchString(text)
}

func cardContainsAtAll(card map[string]any) bool {
	if len(card) == 0 {
		return false
	}
	return anyValueContainsAtAll(card)
}

func anyValueContainsAtAll(v any) bool {
	switch x := v.(type) {
	case string:
		return atAllTagRe.MatchString(x) || atAllTokenRe.MatchString(x)
	case map[string]any:
		for _, val := range x {
			if anyValueContainsAtAll(val) {
				return true
			}
		}
	case []any:
		for _, item := range x {
			if anyValueContainsAtAll(item) {
				return true
			}
		}
	}
	return false
}

type canonicalOutboundDigest struct {
	Identity      OutboundIdentity  `json:"identity"`
	Adapter       string            `json:"adapter"`
	TargetType    string            `json:"target_type"`
	TargetID      string            `json:"target_id"`
	ReplyToMsgID  string            `json:"reply_to"`
	ReplyInThread bool              `json:"reply_in_thread"`
	Format        OutboundFormat    `json:"format"`
	Title         string            `json:"title"`
	Text          string            `json:"text"`
	Card          map[string]any    `json:"card,omitempty"`
	Mentions      []OutboundMention `json:"mentions,omitempty"`
}

// ComputeOutboundPayloadSHA256 computes a deterministic SHA-256 fingerprint over the normalized
// immutable message payload so approvals cannot be replayed or tampered with.
func ComputeOutboundPayloadSHA256(req OutboundSendReq) (string, error) {
	n := NormalizeOutboundReq(req)
	mentions := append([]OutboundMention(nil), n.Mentions...)
	sort.Slice(mentions, func(i, j int) bool {
		if mentions[i].OpenID != mentions[j].OpenID {
			return mentions[i].OpenID < mentions[j].OpenID
		}
		if mentions[i].UnionID != mentions[j].UnionID {
			return mentions[i].UnionID < mentions[j].UnionID
		}
		return mentions[i].Name < mentions[j].Name
	})

	payload := canonicalOutboundDigest{
		Identity:      n.Identity,
		Adapter:       n.Adapter,
		TargetType:    n.TargetType,
		TargetID:      n.TargetID,
		ReplyToMsgID:  n.ReplyToMsgID,
		ReplyInThread: n.ReplyInThread,
		Format:        n.Format,
		Title:         n.Title,
		Text:          n.Text,
		Card:          n.Card,
		Mentions:      mentions,
	}
	// Go's encoding/json deterministically sorts map keys recursively.
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal canonical outbound payload: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// OutboundContentPreview produces a safe, bounded preview string for audit logs and approval cards.
func OutboundContentPreview(req OutboundSendReq, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 240
	}
	var raw string
	switch req.Format {
	case OutboundFormatCard:
		if title := extractCardHeaderTitle(req.Card); title != "" {
			raw = "[Card] " + title
		} else {
			b, _ := json.Marshal(req.Card)
			raw = "[Card] " + string(b)
		}
	default:
		if strings.TrimSpace(req.Title) != "" {
			raw = req.Title + "\n" + req.Text
		} else {
			raw = req.Text
		}
	}
	raw = strings.TrimSpace(raw)
	if utf8.RuneCountInString(raw) <= maxRunes {
		return raw
	}
	runes := []rune(raw)
	return string(runes[:maxRunes]) + "…"
}

func extractCardHeaderTitle(card map[string]any) string {
	if len(card) == 0 {
		return ""
	}
	header, ok := card["header"].(map[string]any)
	if !ok {
		return ""
	}
	title, ok := header["title"].(map[string]any)
	if !ok {
		return ""
	}
	content, _ := title["content"].(string)
	return strings.TrimSpace(content)
}
