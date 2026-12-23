package feishubridge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/config"
	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
	"github.com/TyrantLucifer/axon/internal/outbound"
	feishuSurface "github.com/TyrantLucifer/axon/internal/surface/feishu"
)

// FeishuBotSender implements outbound.OutboundSender and outbound.CardPatcher
// backed by Axon's native Feishu Bot OpenAPI client.
type FeishuBotSender struct {
	client *lark.Client
}

func NewFeishuBotSender(client *lark.Client) *FeishuBotSender {
	return &FeishuBotSender{client: client}
}

func (s *FeishuBotSender) Name() string { return "feishu_bot" }

func (s *FeishuBotSender) Identity() core.OutboundIdentity { return core.OutboundIdentityBot }

func (s *FeishuBotSender) Capabilities() core.OutboundSenderCaps {
	return core.OutboundSenderCaps{
		Formats: []core.OutboundFormat{
			core.OutboundFormatText,
			core.OutboundFormatMarkdown,
			core.OutboundFormatCard,
		},
		SupportsReply:       true,
		SupportsThreadReply: true,
		SupportsMentions:    true,
		SupportsCardPatch:   true,
		AddsOfficialFooter:  false,
	}
}

func (s *FeishuBotSender) Health(ctx context.Context) core.OutboundSenderHealth {
	h := core.OutboundSenderHealth{
		Name:         s.Name(),
		Identity:     s.Identity(),
		Capabilities: s.Capabilities(),
	}
	if s.client == nil {
		h.Message = "feishu client not initialized"
		return h
	}
	creds := s.client.Credentials()
	if strings.TrimSpace(creds.AppID) == "" || strings.TrimSpace(creds.AppSecret) == "" {
		h.Message = "feishu bot app_id / app_secret not configured"
		return h
	}
	st := s.client.GetAuthAndBotStatus(ctx)
	h.Ready = st.BotReady
	h.AccountID = st.BotOpenID
	h.AccountName = st.BotName
	if !st.BotReady {
		h.Message = "feishu bot token or bot info probe failed; verify bot credentials and IM permissions"
	}
	return h
}

func (s *FeishuBotSender) Send(ctx context.Context, req core.OutboundSendReq) (core.OutboundTransportResult, error) {
	if s.client == nil {
		return core.OutboundTransportResult{}, errors.New("feishu client not initialized")
	}
	mentions := make([]lark.PostMention, 0, len(req.Mentions))
	for _, m := range req.Mentions {
		mentions = append(mentions, lark.PostMention{
			OpenID:  m.OpenID,
			UnionID: m.UnionID,
			Name:    m.Name,
		})
	}

	var (
		msgID string
		err   error
	)
	if req.ReplyToMsgID != "" {
		switch req.Format {
		case core.OutboundFormatCard:
			msgID, err = s.client.ReplyCard(ctx, "bot", req.ReplyToMsgID, req.Card, req.ReplyInThread)
		case core.OutboundFormatMarkdown:
			msgID, err = s.client.ReplyPost(ctx, "bot", req.ReplyToMsgID, req.Title, req.Text, mentions, req.ReplyInThread)
		default:
			if len(mentions) > 0 {
				msgID, err = s.client.ReplyPost(ctx, "bot", req.ReplyToMsgID, req.Title, req.Text, mentions, req.ReplyInThread)
			} else {
				msgID, err = s.client.ReplyText(ctx, "bot", req.ReplyToMsgID, req.Text, req.ReplyInThread)
			}
		}
	} else {
		switch req.Format {
		case core.OutboundFormatCard:
			msgID, err = s.client.SendCard(ctx, "bot", req.TargetType, req.TargetID, req.Card)
		case core.OutboundFormatMarkdown:
			msgID, err = s.client.SendPost(ctx, "bot", req.TargetType, req.TargetID, req.Title, req.Text, mentions)
		default:
			if len(mentions) > 0 {
				msgID, err = s.client.SendPost(ctx, "bot", req.TargetType, req.TargetID, req.Title, req.Text, mentions)
			} else {
				msgID, err = s.client.SendText(ctx, "bot", req.TargetType, req.TargetID, req.Text)
			}
		}
	}
	if err != nil {
		return core.OutboundTransportResult{}, err
	}
	return core.OutboundTransportResult{
		MessageID: msgID,
		ChatID:    req.TargetID,
	}, nil
}

func (s *FeishuBotSender) PatchCard(ctx context.Context, messageID string, card map[string]any) error {
	if s.client == nil {
		return errors.New("feishu client not initialized")
	}
	return s.client.PatchCard(ctx, messageID, card)
}

// InitOutbound initializes the unified Outbound Gateway and registers FeishuBotSender.
func (b *Bridge) InitOutbound(st outbound.Store) *outbound.Gateway {
	gw := outbound.NewGateway(outbound.Options{
		Store:       st,
		Policy:      b,
		Sessions:    b,
		Resolver:    b,
		MsgResolver: b,
		Notifier:    b,
	})
	gw.RegisterSender(NewFeishuBotSender(b.client))

	b.mu.Lock()
	b.outboundGateway = gw
	surf := b.botSurface
	b.mu.Unlock()
	if surf != nil {
		surf.SetOutboundApprover(b)
		surf.SetSourceThreadReplier(b)
	}
	return gw
}

func (b *Bridge) OutboundGateway() *outbound.Gateway {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.outboundGateway
}

// --- outbound.PolicyProvider ---

func (b *Bridge) OutboundConfig() core.FeishuOutboundConfig {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cfg.Feishu.Outbound
}

func (b *Bridge) OwnerOpenID(ctx context.Context) string {
	b.mu.Lock()
	ownerID := strings.TrimSpace(b.cfg.Feishu.Bot.OwnerOpenID)
	b.mu.Unlock()
	if ownerID != "" {
		return ownerID
	}
	if b.client != nil {
		if st := b.client.GetAuthAndBotStatus(ctx); st.UserOpenID != "" {
			return strings.TrimSpace(st.UserOpenID)
		}
	}
	return ""
}

func (b *Bridge) IsWorkspaceChat(ctx context.Context, chatID string) bool {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return false
	}
	b.mu.Lock()
	bs := b.bindingStore
	b.mu.Unlock()
	if bs == nil {
		return false
	}
	_, ok, err := bs.GetFeishuWorkspace(ctx, chatID)
	return err == nil && ok
}

// IsOwnerDMChat verifies whether chatID (oc_...) is the 1:1 P2P DM chat between the Axon Bot
// and the owner. Fails closed on any lookup error or non-P2P/multi-member chat.
func (b *Bridge) IsOwnerDMChat(ctx context.Context, chatID string) bool {
	chatID = strings.TrimSpace(chatID)
	if !strings.HasPrefix(chatID, "oc_") {
		return false
	}
	b.mu.Lock()
	if b.ownerDMChats != nil && b.ownerDMChats[chatID] {
		b.mu.Unlock()
		return true
	}
	b.mu.Unlock()

	ownerID := b.OwnerOpenID(ctx)
	if ownerID == "" || b.client == nil {
		return false
	}
	info, err := b.client.GetChatInfo(ctx, chatID)
	if err != nil {
		return false
	}
	isP2P := strings.EqualFold(strings.TrimSpace(info.ChatType), "p2p") ||
		strings.EqualFold(strings.TrimSpace(info.ChatMode), "p2p")
	if !isP2P {
		return false
	}
	verified := false
	if strings.TrimSpace(info.OwnerID) == ownerID && info.UserCount <= 1 {
		verified = true
	} else if members, hasMore, mErr := b.client.ListChatMemberOpenIDs(ctx, chatID); mErr == nil && !hasMore && len(members) == 1 && members[0] == ownerID {
		verified = true
	}
	if verified {
		b.mu.Lock()
		if b.ownerDMChats == nil {
			b.ownerDMChats = make(map[string]bool)
		}
		b.ownerDMChats[chatID] = true
		b.mu.Unlock()
	}
	return verified
}

// --- outbound.SessionInspector ---

func (b *Bridge) InspectSession(ctx context.Context, sessionID string) (outbound.SessionInfo, error) {
	if b.mgr == nil || strings.TrimSpace(sessionID) == "" {
		return outbound.SessionInfo{}, errors.New("session manager unavailable or empty session_id")
	}
	sess, err := b.mgr.GetSession(ctx, sessionID)
	if err != nil {
		return outbound.SessionInfo{}, fmt.Errorf("lookup session %s: %w", sessionID, err)
	}
	info := outbound.SessionInfo{
		SessionID:     sess.ID,
		Title:         sess.Title,
		IsDelegated:   strings.TrimSpace(sess.ParentSessionID) != "",
		AgentPresetID: strings.TrimSpace(sess.AgentPresetID),
	}
	if info.AgentPresetID != "" {
		preset, pErr := b.mgr.GetAgentPreset(info.AgentPresetID)
		if pErr != nil {
			return outbound.SessionInfo{}, fmt.Errorf("lookup preset %s: %w", info.AgentPresetID, pErr)
		}
		if strings.EqualFold(strings.TrimSpace(preset.PermissionMode), core.PermissionReadOnly) {
			info.IsReadOnly = true
		}
	}
	return info, nil
}

// --- outbound.MessageChatResolver ---

func (b *Bridge) ResolveMessageChatID(ctx context.Context, messageID string) (string, error) {
	messageID = strings.TrimSpace(messageID)
	if b.client == nil {
		return "", errors.New("feishu client not initialized")
	}
	msg, err := b.client.GetMessageByID(ctx, "bot", messageID)
	if err != nil {
		// Fallback to user token for non-bot groups where only the owner is a member.
		if userMsg, uErr := b.client.GetMessageByID(ctx, "user", messageID); uErr == nil {
			msg = userMsg
			err = nil
		}
	}
	if err != nil {
		return "", err
	}
	chatID := strings.TrimSpace(msg.ChatID)
	if chatID == "" {
		return "", fmt.Errorf("message %s has empty chat_id", messageID)
	}
	return chatID, nil
}

// --- outbound.TargetResolver ---

func (b *Bridge) ResolveTargetName(ctx context.Context, targetType, targetID string) string {
	if b.client == nil || strings.TrimSpace(targetID) == "" {
		return ""
	}
	switch targetType {
	case "chat_id":
		return strings.TrimSpace(b.client.ResolveChatName(ctx, targetID))
	case "open_id":
		return strings.TrimSpace(b.client.ResolveUserName(targetID))
	default:
		return ""
	}
}

// --- outbound.ApprovalNotifier ---

func (b *Bridge) NotifyOutboundApproval(ctx context.Context, apv core.OutboundApproval) (string, error) {
	b.mu.Lock()
	surf := b.botSurface
	b.mu.Unlock()
	if surf != nil {
		return surf.NotifyOutboundApproval(ctx, apv)
	}
	ownerID := b.OwnerOpenID(ctx)
	if ownerID == "" || b.client == nil {
		return "", errors.New("feishu owner_open_id or bot client not configured for approval notification")
	}
	preview := core.OutboundContentPreview(apv.Request, 180)
	text := fmt.Sprintf("[Axon 外发审批 %s]\n身份: %s\n目标: %s (%s)\n内容: %s\n执行 `axon feishu outbound approve %s` 确认发送。",
		apv.ID, apv.Identity, apv.TargetName, apv.TargetID, preview, apv.ID)
	return b.client.SendText(ctx, "bot", "open_id", ownerID, text)
}

// --- Facade methods used by httpapi.FeishuOutboundService, surface/feishu, and onecontext.OutboundMessenger ---

func (b *Bridge) SendOutbound(ctx context.Context, caller core.OutboundCaller, req core.OutboundSendReq) (core.OutboundSendResult, error) {
	gw := b.OutboundGateway()
	if gw == nil {
		return core.OutboundSendResult{}, errors.New("outbound gateway is not initialized")
	}
	return gw.Send(ctx, caller, req)
}

func (b *Bridge) PatchOutboundCard(ctx context.Context, caller core.OutboundCaller, req core.OutboundCardPatchReq) (core.OutboundSendResult, error) {
	gw := b.OutboundGateway()
	if gw == nil {
		return core.OutboundSendResult{}, errors.New("outbound gateway is not initialized")
	}
	return gw.PatchCard(ctx, caller, req)
}

func (b *Bridge) ApproveOutbound(ctx context.Context, approvalID, actor string) (core.OutboundSendResult, core.OutboundApproval, error) {
	gw := b.OutboundGateway()
	if gw == nil {
		return core.OutboundSendResult{}, core.OutboundApproval{}, errors.New("outbound gateway is not initialized")
	}
	return gw.ApproveAndSend(ctx, approvalID, actor)
}

// --- feishuSurface.SourceThreadReplier (A2 decoupled thread delivery) ---

// UserThreadReplyReady reports whether a user-identity thread sender is available.
func (b *Bridge) UserThreadReplyReady() bool {
	return false
}

// addTriggerReaction posts a best-effort 👀 ("EYES") reaction on a group `/a` trigger message
// so the owner gets immediate feedback without posting placeholder spam in coworker groups.
func (b *Bridge) addTriggerReaction(ctx context.Context, messageID string) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" || b.client == nil {
		return
	}
	go func() {
		rCtx, cancel := context.WithTimeout(b.rootCtx, 5*time.Second)
		defer cancel()
		rid, err := b.client.AddReaction(rCtx, "bot", messageID, "EYES")
		if err != nil || rid == "" {
			return
		}
		b.mu.Lock()
		if b.triggerReactions == nil {
			b.triggerReactions = make(map[string]string)
		}
		if len(b.triggerReactions) > 256 {
			b.triggerReactions = make(map[string]string)
		}
		b.triggerReactions[messageID] = rid
		b.mu.Unlock()
	}()
}

// clearTriggerReaction removes the best-effort 👀 reaction once the reply has landed or failed.
func (b *Bridge) clearTriggerReaction(ctx context.Context, messageID string) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" || b.client == nil {
		return
	}
	b.mu.Lock()
	rid := b.triggerReactions[messageID]
	delete(b.triggerReactions, messageID)
	b.mu.Unlock()
	if rid == "" {
		return
	}
	go func() {
		rCtx, cancel := context.WithTimeout(b.rootCtx, 5*time.Second)
		defer cancel()
		_ = b.client.DeleteReaction(rCtx, "bot", messageID, rid)
	}()
}

// ReplyToSourceThread delivers a command conclusion into its originating Feishu thread via
// outbound.Gateway (inheriting blacklist hard-veto, @all rejection, rate limiting,
// idempotency, echo guard, and audit logs).
func (b *Bridge) ReplyToSourceThread(ctx context.Context, req feishuSurface.SourceThreadReplyReq) (feishuSurface.SourceThreadReplyResult, error) {
	defer b.clearTriggerReaction(ctx, req.MessageID)
	gw := b.OutboundGateway()
	if gw == nil {
		return feishuSurface.SourceThreadReplyResult{Status: "failed", Identity: "bot", Reason: "outbound gateway not initialized"}, errors.New("outbound gateway not initialized")
	}
	targetMsgID := strings.TrimSpace(req.MessageID)
	if targetMsgID == "" {
		targetMsgID = strings.TrimSpace(req.RootMessageID)
	}
	if targetMsgID == "" {
		return feishuSurface.SourceThreadReplyResult{Status: "failed", Identity: "bot", Reason: "missing source message_id"}, errors.New("missing source message_id")
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return feishuSurface.SourceThreadReplyResult{}, nil
	}

	identity := core.OutboundIdentityBot
	switch strings.ToLower(strings.TrimSpace(req.Identity)) {
	case "bot":
		identity = core.OutboundIdentityBot
	case "user":
		identity = core.OutboundIdentityUser
	default:
		if b.UserThreadReplyReady() {
			identity = core.OutboundIdentityUser
		}
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	caller := core.OutboundCaller{
		Type:      core.OutboundCallerSlash,
		SessionID: strings.TrimSpace(req.SessionID),
		ActorID:   b.OwnerOpenID(ctx),
	}
	switch mode {
	case "thread_confirm":
		caller.Constraints.RequireApproval = true
	case "thread_auto":
		caller.BypassApproval = true
	}

	idemKey := ""
	if strings.TrimSpace(req.RequestID) != "" {
		idemKey = "thread-reply:" + strings.TrimSpace(req.RequestID)
	}
	reason := "响应群指令"
	if strings.TrimSpace(req.Trigger) != "" {
		reason = "响应群指令 " + strings.TrimSpace(req.Trigger)
	}

	sendOne := func(replyTo string) (core.OutboundSendResult, error) {
		return gw.Send(ctx, caller, core.OutboundSendReq{
			Identity:       identity,
			TargetType:     "chat_id",
			TargetID:       strings.TrimSpace(req.ChatID),
			ReplyToMsgID:   replyTo,
			ReplyInThread:  true,
			Format:         core.OutboundFormatMarkdown,
			Text:           text,
			IdempotencyKey: idemKey,
			Reason:         reason,
		})
	}

	out, err := sendOne(targetMsgID)
	// If the exact reply message could not be replied to, retry once against the thread's
	// root message so the conclusion still lands inside the same thread.
	rootID := strings.TrimSpace(req.RootMessageID)
	if err == nil && out.Status == core.OutboundStatusFailed && out.ErrorCode == "TRANSPORT_ERROR" &&
		rootID != "" && rootID != targetMsgID {
		if retryOut, rErr := sendOne(rootID); rErr == nil && (retryOut.Status == core.OutboundStatusSent || retryOut.Status == core.OutboundStatusPendingApproval || retryOut.Status == core.OutboundStatusDeduplicated) {
			out = retryOut
		}
	}
	if err != nil {
		return feishuSurface.SourceThreadReplyResult{
			Status:   "failed",
			Identity: string(identity),
			Reason:   err.Error(),
		}, err
	}

	res := feishuSurface.SourceThreadReplyResult{
		Status:     out.Status,
		Identity:   string(out.Identity),
		MessageID:  out.MessageID,
		ApprovalID: out.ApprovalID,
		Reason:     out.Message,
	}
	if out.Status == core.OutboundStatusDeduplicated {
		res.Status = "sent"
	}
	if res.Status == "sent" || res.Status == "pending_approval" {
		return res, nil
	}
	msg := strings.TrimSpace(out.Message)
	if msg == "" {
		msg = out.ErrorCode
	}
	return res, errors.New(msg)
}

func (b *Bridge) RejectOutbound(ctx context.Context, approvalID, actor, reason string) (core.OutboundApproval, error) {
	gw := b.OutboundGateway()
	if gw == nil {
		return core.OutboundApproval{}, errors.New("outbound gateway is not initialized")
	}
	return gw.RejectApproval(ctx, approvalID, actor, reason)
}

func (b *Bridge) WaitOutboundApproval(ctx context.Context, approvalID string) (core.OutboundApproval, error) {
	gw := b.OutboundGateway()
	if gw == nil {
		return core.OutboundApproval{}, errors.New("outbound gateway is not initialized")
	}
	return gw.WaitApproval(ctx, approvalID)
}

func (b *Bridge) GetOutboundApproval(ctx context.Context, approvalID string) (core.OutboundApproval, error) {
	gw := b.OutboundGateway()
	if gw == nil {
		return core.OutboundApproval{}, errors.New("outbound gateway is not initialized")
	}
	return gw.GetApproval(ctx, approvalID)
}

func (b *Bridge) ListOutboundApprovals(ctx context.Context, statusFilter string, limit int) ([]core.OutboundApproval, error) {
	gw := b.OutboundGateway()
	if gw == nil {
		return []core.OutboundApproval{}, nil
	}
	return gw.ListApprovals(ctx, statusFilter, limit)
}

func (b *Bridge) ListOutboundAudit(ctx context.Context, limit int) ([]core.OutboundAuditRecord, error) {
	gw := b.OutboundGateway()
	if gw == nil {
		return []core.OutboundAuditRecord{}, nil
	}
	return gw.ListAudit(ctx, limit)
}

func (b *Bridge) OutboundStatus(ctx context.Context) core.OutboundStatusView {
	gw := b.OutboundGateway()
	if gw == nil {
		return core.OutboundStatusView{
			Enabled:       false,
			BotAllowChats: []string{},
			ExcludeChats:  []string{},
			Senders:       []core.OutboundSenderHealth{},
		}
	}
	return gw.Status(ctx)
}

func (b *Bridge) UpdateOutboundConfig(ctx context.Context, cfg core.FeishuOutboundConfig) (core.OutboundStatusView, error) {
	b.mu.Lock()
	next, err := b.updateConfigLocked(func(c *config.Config) error {
		c.Feishu.Outbound = cfg
		return nil
	})
	if err == nil {
		*b.cfg = next
	}
	b.mu.Unlock()
	if err != nil {
		return core.OutboundStatusView{}, err
	}
	return b.OutboundStatus(ctx), nil
}

// ListOutboundChats searches visible Feishu chats and annotates each with outbound allowlist/blacklist/workspace flags.
func (b *Bridge) ListOutboundChats(ctx context.Context, query string) ([]core.OutboundChatOption, string, error) {
	res, err := b.SearchChats(ctx, query)
	if err != nil {
		return nil, "", err
	}
	cfg := b.OutboundConfig()
	allowSet := make(map[string]bool, len(cfg.BotAllowChats))
	for _, id := range cfg.BotAllowChats {
		allowSet[strings.TrimSpace(id)] = true
	}
	denySet := make(map[string]bool, len(cfg.ExcludeChats))
	for _, id := range cfg.ExcludeChats {
		denySet[strings.TrimSpace(id)] = true
	}
	wsSet := make(map[string]bool)
	if list, wErr := b.ListWorkspaces(ctx); wErr == nil {
		for _, ws := range list {
			wsSet[strings.TrimSpace(ws.ChatID)] = true
		}
	}

	out := make([]core.OutboundChatOption, 0, len(res.Chats))
	for _, c := range res.Chats {
		out = append(out, core.OutboundChatOption{
			ChatID:      c.ChatID,
			Name:        c.Name,
			ChatType:    c.ChatType,
			ChatMode:    c.ChatMode,
			IsWorkspace: wsSet[c.ChatID],
			InAllowlist: allowSet[c.ChatID],
			InBlacklist: denySet[c.ChatID],
		})
	}
	return out, res.Identity, nil
}
