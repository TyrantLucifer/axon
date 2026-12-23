package outbound

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

// Gateway is the single vendor-neutral outbound delivery control plane enforcing:
//  1. Caller trust & mechanical delegated/read-only worker redline
//  2. Strict payload validation, sender capability negotiation, canonical SHA-256 & 1h idempotency
//  3. Policy gate (Blacklist hard-veto > Dry-Run > Approval Card > Whitelist / CLI --yes)
//  4. Per-(identity,target) sliding-window rate limit + transport dispatch
//  5. Append-only audit persistence
type Gateway struct {
	store       Store
	policy      PolicyProvider
	sessions    SessionInspector
	resolver    TargetResolver
	msgResolver MessageChatResolver
	notifier    ApprovalNotifier
	nowFn       func() time.Time

	mu      sync.RWMutex
	senders []OutboundSender

	rateMu    sync.Mutex
	rateHits  map[string][]time.Time
	idemMu    sync.Mutex
	idemLocks map[string]*idemLockEntry
	waitersMu sync.Mutex
	waiters   map[string][]chan core.OutboundApproval
}

type idemLockEntry struct {
	mu   sync.Mutex
	refs int
}

type Options struct {
	Store       Store
	Policy      PolicyProvider
	Sessions    SessionInspector
	Resolver    TargetResolver
	MsgResolver MessageChatResolver
	Notifier    ApprovalNotifier
	NowFn       func() time.Time
}

func NewGateway(opts Options) *Gateway {
	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Gateway{
		store:       opts.Store,
		policy:      opts.Policy,
		sessions:    opts.Sessions,
		resolver:    opts.Resolver,
		msgResolver: opts.MsgResolver,
		notifier:    opts.Notifier,
		nowFn:       nowFn,
		rateHits:    make(map[string][]time.Time),
		idemLocks:   make(map[string]*idemLockEntry),
		waiters:     make(map[string][]chan core.OutboundApproval),
	}
}

func (g *Gateway) lockIdempotencyKey(key string) func() {
	if key == "" {
		return func() {}
	}
	g.idemMu.Lock()
	ent := g.idemLocks[key]
	if ent == nil {
		ent = &idemLockEntry{}
		g.idemLocks[key] = ent
	}
	ent.refs++
	g.idemMu.Unlock()

	ent.mu.Lock()
	return func() {
		ent.mu.Unlock()
		g.idemMu.Lock()
		ent.refs--
		if ent.refs <= 0 {
			delete(g.idemLocks, key)
		}
		g.idemMu.Unlock()
	}
}

func (g *Gateway) SetNotifier(n ApprovalNotifier) {
	g.mu.Lock()
	g.notifier = n
	g.mu.Unlock()
}

func (g *Gateway) RegisterSender(sender OutboundSender) {
	if sender == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, existing := range g.senders {
		if existing.Name() == sender.Name() {
			g.senders[i] = sender
			return
		}
	}
	g.senders = append(g.senders, sender)
}

func (g *Gateway) resolveSender(ctx context.Context, identity core.OutboundIdentity, adapterName string) (OutboundSender, error) {
	g.mu.RLock()
	senders := append([]OutboundSender(nil), g.senders...)
	g.mu.RUnlock()

	adapterName = strings.TrimSpace(adapterName)
	if adapterName != "" {
		for _, s := range senders {
			if s.Name() == adapterName {
				if s.Identity() != identity {
					return nil, fmt.Errorf("adapter %q serves identity %q, not %q", adapterName, s.Identity(), identity)
				}
				return s, nil
			}
		}
		return nil, fmt.Errorf("outbound adapter %q is not registered", adapterName)
	}

	var fallback OutboundSender
	for _, s := range senders {
		if s.Identity() != identity {
			continue
		}
		if fallback == nil {
			fallback = s
		}
		if s.Health(ctx).Ready {
			return s, nil
		}
	}
	if fallback != nil {
		return fallback, nil
	}
	if identity == core.OutboundIdentityUser {
		return nil, errors.New("user-identity web sender is not available")
	}
	return nil, errors.New("feishu bot outbound sender is not registered")
}

func (g *Gateway) Status(ctx context.Context) core.OutboundStatusView {
	cfg := g.currentConfig()
	g.mu.RLock()
	senders := append([]OutboundSender(nil), g.senders...)
	g.mu.RUnlock()

	healthList := make([]core.OutboundSenderHealth, 0, len(senders))
	for _, s := range senders {
		healthList = append(healthList, s.Health(ctx))
	}

	pending := 0
	if g.store != nil {
		pending, _ = g.store.CountPendingOutboundApprovals(ctx, g.nowFn())
	}
	ownerID := ""
	if g.policy != nil {
		ownerID = strings.TrimSpace(g.policy.OwnerOpenID(ctx))
	}
	return core.OutboundStatusView{
		Enabled:         cfg.EffectiveEnabled(),
		BotPolicyMode:   cfg.EffectiveBotPolicyMode(),
		BotAllowChats:   nonNilSlice(cfg.BotAllowChats),
		ExcludeChats:    nonNilSlice(cfg.ExcludeChats),
		RateLimitPerMin: cfg.EffectiveRateLimitPerMin(),
		OwnerOpenID:     ownerID,
		PendingCount:    pending,
		Senders:         healthList,
	}
}

// Send runs the full 5-stage outbound guardrail pipeline.
func (g *Gateway) Send(ctx context.Context, caller core.OutboundCaller, rawReq core.OutboundSendReq) (core.OutboundSendResult, error) {
	req := core.NormalizeOutboundReq(rawReq)
	res := core.OutboundSendResult{
		Identity:   req.Identity,
		TargetType: req.TargetType,
		TargetID:   req.TargetID,
		Format:     req.Format,
	}

	// Stage 1: Caller trust & delegated / read-only worker guardrail.
	if caller.Type == "" {
		caller.Type = core.OutboundCallerSystem
	}
	if caller.Type == core.OutboundCallerMCP || caller.HasWorkerCtx {
		// MCP / worker-scoped callers can never use CLI --yes bypass.
		caller.BypassApproval = false
		if caller.HasWorkerCtx {
			sid := strings.TrimSpace(caller.SessionID)
			if sid == "" || g.sessions == nil {
				return g.recordBlocked(ctx, caller, req, res, "", "OUTBOUND_DENIED_FOR_DELEGATED_WORKER", "unverified worker session context cannot send outbound messages"), nil
			}
			info, inspectErr := g.sessions.InspectSession(ctx, sid)
			if inspectErr != nil || strings.TrimSpace(info.SessionID) == "" {
				return g.recordBlocked(ctx, caller, req, res, "", "OUTBOUND_DENIED_FOR_DELEGATED_WORKER", "failed to verify worker session privileges (fail-closed)"), nil
			}
			if caller.SessionTitle == "" {
				caller.SessionTitle = info.Title
			}
			if info.IsDelegated || info.IsReadOnly {
				reason := "delegated background/read-only worker sessions are strictly prohibited from sending outbound Feishu messages"
				return g.recordBlocked(ctx, caller, req, res, "", "OUTBOUND_DENIED_FOR_DELEGATED_WORKER", reason), nil
			}
		} else if sid := strings.TrimSpace(caller.SessionID); sid != "" && g.sessions != nil {
			info, inspectErr := g.sessions.InspectSession(ctx, sid)
			if inspectErr != nil {
				return g.recordBlocked(ctx, caller, req, res, "", "OUTBOUND_DENIED_FOR_DELEGATED_WORKER", "failed to verify caller session privileges (fail-closed)"), nil
			}
			if caller.SessionTitle == "" {
				caller.SessionTitle = info.Title
			}
			if info.IsDelegated || info.IsReadOnly {
				reason := "delegated background/read-only worker sessions are strictly prohibited from sending outbound Feishu messages"
				return g.recordBlocked(ctx, caller, req, res, "", "OUTBOUND_DENIED_FOR_DELEGATED_WORKER", reason), nil
			}
		}
	} else if caller.Type != core.OutboundCallerCLI && caller.Type != core.OutboundCallerSlash {
		caller.BypassApproval = false
	}

	// Stage 2: Strict validation, authoritative reply target resolution, capability negotiation, canonical digest, idempotency.
	if err := core.ValidateOutboundReq(req); err != nil {
		return g.recordBlocked(ctx, caller, req, res, "", "INVALID_REQUEST", err.Error()), nil
	}

	// Authoritatively resolve parent target for reply requests so callers cannot spoof a whitelisted target_id
	// while actually replying into a blacklisted or non-whitelisted chat.
	// Resolved target is either an oc_... group/DM chat_id or (for verified owner P2P self-chat) owner's ou_... open_id.
	if req.ReplyToMsgID != "" && g.msgResolver != nil {
		resolvedTarget, rErr := g.msgResolver.ResolveMessageChatID(ctx, req.ReplyToMsgID)
		resolvedTarget = strings.TrimSpace(resolvedTarget)
		resolvedType := ""
		switch {
		case strings.HasPrefix(resolvedTarget, "oc_"):
			resolvedType = "chat_id"
		case strings.HasPrefix(resolvedTarget, "ou_"):
			resolvedType = "open_id"
		}
		if rErr != nil || resolvedType == "" {
			return g.recordBlocked(ctx, caller, req, res, "", "REPLY_TARGET_UNRESOLVED",
				fmt.Sprintf("cannot verify parent chat_id for reply_to %s: %v", req.ReplyToMsgID, rErr)), nil
		}
		if req.TargetID != "" && (req.TargetType != resolvedType || req.TargetID != resolvedTarget) {
			return g.recordBlocked(ctx, caller, req, res, "", "REPLY_TARGET_MISMATCH",
				fmt.Sprintf("declared target %s does not match parent target %s of reply_to %s", req.TargetID, resolvedTarget, req.ReplyToMsgID)), nil
		}
		req.TargetType = resolvedType
		req.TargetID = resolvedTarget
		res.TargetType = resolvedType
		res.TargetID = resolvedTarget
	}

	sender, err := g.resolveSender(ctx, req.Identity, req.Adapter)
	if err != nil {
		code := "SENDER_UNAVAILABLE"
		if req.Identity == core.OutboundIdentityUser {
			code = "USER_SENDER_NOT_CONFIGURED"
		}
		return g.recordBlocked(ctx, caller, req, res, "", code, err.Error()), nil
	}
	res.Adapter = sender.Name()
	req.Adapter = sender.Name()

	caps := sender.Capabilities()
	if !caps.SupportsFormat(req.Format) {
		if req.Identity == core.OutboundIdentityUser && req.Format == core.OutboundFormatCard {
			return g.recordBlocked(ctx, caller, req, res, "", "USER_IDENTITY_CARD_UNSUPPORTED",
				"Feishu interactive cards are bot-only; user identity supports text/reply only. Switch identity to \"bot\" or format to \"text\"."), nil
		}
		return g.recordBlocked(ctx, caller, req, res, "", "FORMAT_UNSUPPORTED",
			fmt.Sprintf("adapter %q does not support format %q", sender.Name(), req.Format)), nil
	}
	if req.ReplyToMsgID != "" && !caps.SupportsReply {
		return g.recordBlocked(ctx, caller, req, res, "", "REPLY_UNSUPPORTED",
			fmt.Sprintf("adapter %q does not support replying to messages", sender.Name())), nil
	}
	if req.ReplyInThread && !caps.SupportsThreadReply {
		return g.recordBlocked(ctx, caller, req, res, "", "THREAD_REPLY_UNSUPPORTED",
			fmt.Sprintf("adapter %q does not support reply_in_thread", sender.Name())), nil
	}
	if len(req.Mentions) > 0 && !caps.SupportsMentions {
		return g.recordBlocked(ctx, caller, req, res, "", "MENTIONS_UNSUPPORTED",
			fmt.Sprintf("adapter %q does not support explicit @mentions", sender.Name())), nil
	}

	if g.resolver != nil && req.TargetID != "" {
		res.TargetName = strings.TrimSpace(g.resolver.ResolveTargetName(ctx, req.TargetType, req.TargetID))
	}

	digest, err := core.ComputeOutboundPayloadSHA256(req)
	if err != nil {
		return res, err
	}
	res.PayloadSHA256 = digest

	if req.IdempotencyKey != "" && !req.DryRun && g.store != nil {
		unlockIdem := g.lockIdempotencyKey(req.IdempotencyKey)
		defer unlockIdem()

		since := g.nowFn().Add(-core.DefaultOutboundIdempotencyTTL)
		if prev, ok, lErr := g.store.FindRecentSentAuditByIdempotencyKey(ctx, req.IdempotencyKey, since); lErr == nil && ok {
			if prev.PayloadSHA256 != "" && prev.PayloadSHA256 != digest {
				return g.recordBlocked(ctx, caller, req, res, digest, "IDEMPOTENCY_PAYLOAD_MISMATCH",
					"idempotency_key was already used with a different message payload"), nil
			}
			res.Status = core.OutboundStatusDeduplicated
			res.Deduplicated = true
			res.MessageID = prev.SentMessageID
			res.Message = "duplicate idempotency_key within 1h window; returning original message_id"
			return res, nil
		}
		if existingApv, ok, aErr := g.store.FindActiveApprovalByIdempotencyKey(ctx, req.IdempotencyKey, g.nowFn()); aErr == nil && ok {
			if existingApv.PayloadSHA256 != "" && existingApv.PayloadSHA256 != digest {
				return g.recordBlocked(ctx, caller, req, res, digest, "IDEMPOTENCY_PAYLOAD_MISMATCH",
					"idempotency_key already has a pending approval with a different message payload"), nil
			}
			exp := existingApv.ExpiresAt
			res.Status = existingApv.Status
			res.ApprovalID = existingApv.ID
			res.Deduplicated = true
			res.ExpiresAt = &exp
			res.Message = "duplicate idempotency_key; returning existing active approval"
			return res, nil
		}
	}

	// Stage 3: Policy gate (Blacklist > Enabled > Dry-Run > Approval > Whitelist).
	cfg := g.currentConfig()
	if !cfg.EffectiveEnabled() {
		return g.recordBlocked(ctx, caller, req, res, digest, "OUTBOUND_DISABLED", "feishu outbound messaging is disabled in configuration"), nil
	}

	if req.TargetID != "" && containsExact(cfg.ExcludeChats, req.TargetID) {
		res.PolicyAction = "deny"
		res.PolicyReason = "exclude_chats_blacklist"
		return g.recordBlocked(ctx, caller, req, res, digest, "TARGET_BLACKLISTED",
			fmt.Sprintf("target %s is in exclude_chats blacklist (hard veto)", req.TargetID)), nil
	}

	action, reason := g.evaluatePolicy(ctx, cfg, caller, req)
	res.PolicyAction = action
	res.PolicyReason = reason

	if req.DryRun {
		res.Status = core.OutboundStatusDryRun
		res.Message = "dry-run validated; no message was sent"
		return res, nil
	}

	health := sender.Health(ctx)
	if !health.Ready {
		msg := health.Message
		if msg == "" {
			msg = fmt.Sprintf("outbound adapter %q is not ready", sender.Name())
		}
		return g.recordFailed(ctx, caller, req, res, "", digest, "SENDER_NOT_READY", msg, 0), nil
	}

	if action == "require_approval" {
		if g.store == nil {
			return res, errors.New("outbound store is required for approval workflow")
		}
		now := g.nowFn()
		expiresAt := now.Add(core.DefaultOutboundApprovalTTL)
		apv := core.OutboundApproval{
			ID:                 newOutboundID("apv"),
			PayloadSHA256:      digest,
			IdempotencyKey:     req.IdempotencyKey,
			Request:            req,
			CallerType:         string(caller.Type),
			CallerSessionID:    caller.SessionID,
			CallerSessionTitle: caller.SessionTitle,
			Identity:           req.Identity,
			Adapter:            sender.Name(),
			TargetType:         req.TargetType,
			TargetID:           req.TargetID,
			TargetName:         res.TargetName,
			Reason:             req.Reason,
			Status:             core.OutboundStatusPendingApproval,
			ExpiresAt:          expiresAt,
			CreatedAt:          now,
			UpdatedAt:          now,
		}
		if err := g.store.CreateOutboundApproval(ctx, apv); err != nil {
			return res, err
		}

		g.mu.RLock()
		notifier := g.notifier
		g.mu.RUnlock()
		var notifyErr error
		if notifier != nil {
			cardMsgID, nErr := notifier.NotifyOutboundApproval(ctx, apv)
			if nErr != nil {
				notifyErr = nErr
			} else if strings.TrimSpace(cardMsgID) != "" {
				_ = g.store.SetOutboundApprovalCardMsgID(ctx, apv.ID, cardMsgID)
			}
		} else {
			notifyErr = errors.New("approval notifier not configured")
		}

		res.Status = core.OutboundStatusPendingApproval
		res.ApprovalID = apv.ID
		res.ExpiresAt = &expiresAt
		if notifyErr != nil {
			res.NotificationError = notifyErr.Error()
			res.Message = fmt.Sprintf("approval created (%s), but failed to deliver Feishu confirmation card (%v); approve manually via CLI/Web", apv.ID, notifyErr)
		} else {
			res.Message = "approval required: confirmation card sent to owner"
		}
		g.appendAudit(ctx, caller, req, res, apv.ID, digest, res.NotificationError, 0)
		return res, nil
	}

	// Stage 4 & 5: Rate limit + transport send + append-only audit.
	return g.executeTransport(ctx, cfg, caller, sender, req, res, "", digest), nil
}

// ApproveAndSend atomically claims a pending approval, re-verifies blacklist & rate limits,
// dispatches the immutable payload, and notifies any blocking waiters.
func (g *Gateway) ApproveAndSend(ctx context.Context, approvalID, actor string) (core.OutboundSendResult, core.OutboundApproval, error) {
	if g.store == nil {
		return core.OutboundSendResult{}, core.OutboundApproval{}, errors.New("outbound store not configured")
	}
	approvalID = strings.TrimSpace(approvalID)
	now := g.nowFn()
	apv, err := g.store.ClaimOutboundApproval(ctx, approvalID, "", now)
	if err != nil {
		return core.OutboundSendResult{
			Status:     apv.Status,
			ApprovalID: approvalID,
			ErrorCode:  approvalErrorCode(err),
			Message:    err.Error(),
		}, apv, err
	}

	req := core.NormalizeOutboundReq(apv.Request)
	res := core.OutboundSendResult{
		ApprovalID:    apv.ID,
		PayloadSHA256: apv.PayloadSHA256,
		Identity:      apv.Identity,
		Adapter:       apv.Adapter,
		TargetType:    apv.TargetType,
		TargetID:      apv.TargetID,
		TargetName:    apv.TargetName,
		Format:        req.Format,
		PolicyAction:  "approved",
		PolicyReason:  "owner_approved:" + strings.TrimSpace(actor),
	}
	caller := core.OutboundCaller{
		Type:         core.OutboundCallerType(apv.CallerType),
		SessionID:    apv.CallerSessionID,
		SessionTitle: apv.CallerSessionTitle,
		ActorID:      actor,
	}

	persistTerminal := func(status, sentID, errMsg string) {
		pCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = g.store.FinishOutboundApproval(pCtx, apv.ID, status, sentID, errMsg)
	}

	// Re-check blacklist in case exclude_chats changed while approval was pending.
	cfg := g.currentConfig()
	if !cfg.EffectiveEnabled() {
		persistTerminal(core.OutboundStatusFailed, "", "outbound disabled")
		apv.Status = core.OutboundStatusFailed
		apv.ErrorMessage = "outbound disabled"
		g.broadcastApproval(apv)
		return g.recordBlocked(ctx, caller, req, res, apv.PayloadSHA256, "OUTBOUND_DISABLED", "feishu outbound messaging is disabled"), apv, nil
	}
	if req.TargetID != "" && containsExact(cfg.ExcludeChats, req.TargetID) {
		msg := fmt.Sprintf("target %s is in exclude_chats blacklist (hard veto)", req.TargetID)
		persistTerminal(core.OutboundStatusBlocked, "", msg)
		apv.Status = core.OutboundStatusBlocked
		apv.ErrorMessage = msg
		g.broadcastApproval(apv)
		return g.recordBlocked(ctx, caller, req, res, apv.PayloadSHA256, "TARGET_BLACKLISTED", msg), apv, nil
	}

	sender, sErr := g.resolveSender(ctx, req.Identity, apv.Adapter)
	if sErr != nil {
		persistTerminal(core.OutboundStatusFailed, "", sErr.Error())
		apv.Status = core.OutboundStatusFailed
		apv.ErrorMessage = sErr.Error()
		g.broadcastApproval(apv)
		return g.recordFailed(ctx, caller, req, res, apv.ID, apv.PayloadSHA256, "SENDER_UNAVAILABLE", sErr.Error(), 0), apv, sErr
	}

	out := g.executeTransport(ctx, cfg, caller, sender, req, res, apv.ID, apv.PayloadSHA256)
	if out.Status == core.OutboundStatusSent {
		persistTerminal(core.OutboundStatusSent, out.MessageID, "")
		apv.Status = core.OutboundStatusSent
		apv.SentMessageID = out.MessageID
		apv.ErrorMessage = ""
	} else {
		persistTerminal(out.Status, "", out.Message)
		apv.Status = out.Status
		apv.ErrorMessage = out.Message
	}
	apv.UpdatedAt = g.nowFn()
	g.broadcastApproval(apv)
	return out, apv, nil
}

// RejectApproval atomically cancels a pending approval and wakes waiters.
func (g *Gateway) RejectApproval(ctx context.Context, approvalID, actor, reason string) (core.OutboundApproval, error) {
	if g.store == nil {
		return core.OutboundApproval{}, errors.New("outbound store not configured")
	}
	if strings.TrimSpace(reason) == "" {
		reason = "rejected by owner"
		if strings.TrimSpace(actor) != "" {
			reason = "rejected by " + strings.TrimSpace(actor)
		}
	}
	apv, err := g.store.RejectOutboundApproval(ctx, approvalID, reason, g.nowFn())
	if err != nil {
		return apv, err
	}
	req := core.NormalizeOutboundReq(apv.Request)
	caller := core.OutboundCaller{
		Type:         core.OutboundCallerType(apv.CallerType),
		SessionID:    apv.CallerSessionID,
		SessionTitle: apv.CallerSessionTitle,
		ActorID:      actor,
	}
	g.appendAudit(ctx, caller, req, core.OutboundSendResult{
		Status:     core.OutboundStatusRejected,
		ApprovalID: apv.ID,
		Identity:   apv.Identity,
		Adapter:    apv.Adapter,
		TargetType: apv.TargetType,
		TargetID:   apv.TargetID,
		TargetName: apv.TargetName,
		Format:     req.Format,
		Message:    reason,
	}, apv.ID, apv.PayloadSHA256, reason, 0)
	g.broadcastApproval(apv)
	return apv, nil
}

// WaitApproval blocks until the approval leaves "pending_approval" state or ctx expires.
func (g *Gateway) WaitApproval(ctx context.Context, approvalID string) (core.OutboundApproval, error) {
	if g.store == nil {
		return core.OutboundApproval{}, errors.New("outbound store not configured")
	}
	approvalID = strings.TrimSpace(approvalID)
	ch := make(chan core.OutboundApproval, 1)
	g.waitersMu.Lock()
	g.waiters[approvalID] = append(g.waiters[approvalID], ch)
	g.waitersMu.Unlock()
	defer func() {
		g.waitersMu.Lock()
		list := g.waiters[approvalID]
		for i, c := range list {
			if c == ch {
				g.waiters[approvalID] = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(g.waiters[approvalID]) == 0 {
			delete(g.waiters, approvalID)
		}
		g.waitersMu.Unlock()
	}()

	// Check current DB state after registering waiter to eliminate race window.
	if cur, err := g.store.GetOutboundApproval(ctx, approvalID); err == nil {
		if cur.Status != core.OutboundStatusPendingApproval && cur.Status != core.OutboundStatusSending {
			return cur, nil
		}
	} else {
		return core.OutboundApproval{}, err
	}

	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			cur, _ := g.store.GetOutboundApproval(context.Background(), approvalID)
			return cur, ctx.Err()
		case apv := <-ch:
			return apv, nil
		case <-ticker.C:
			cur, err := g.store.GetOutboundApproval(ctx, approvalID)
			if err != nil {
				return core.OutboundApproval{}, err
			}
			if cur.Status == core.OutboundStatusPendingApproval && !cur.ExpiresAt.IsZero() && !g.nowFn().Before(cur.ExpiresAt) {
				cur.Status = core.OutboundStatusExpired
				return cur, nil
			}
			if cur.Status != core.OutboundStatusPendingApproval && cur.Status != core.OutboundStatusSending {
				return cur, nil
			}
		}
	}
}

func (g *Gateway) broadcastApproval(apv core.OutboundApproval) {
	g.waitersMu.Lock()
	list := append([]chan core.OutboundApproval(nil), g.waiters[apv.ID]...)
	g.waitersMu.Unlock()
	for _, ch := range list {
		select {
		case ch <- apv:
		default:
		}
	}
}

// PatchCard updates an existing bot interactive card in place with caller trust,
// system-card protection, outbound enabled/blacklist/rate-limit enforcement, and audit guardrails.
func (g *Gateway) PatchCard(ctx context.Context, caller core.OutboundCaller, req core.OutboundCardPatchReq) (core.OutboundSendResult, error) {
	req.MessageID = strings.TrimSpace(req.MessageID)
	res := core.OutboundSendResult{
		Identity:  core.OutboundIdentityBot,
		Format:    core.OutboundFormatCard,
		MessageID: req.MessageID,
	}
	if caller.Type == "" {
		caller.Type = core.OutboundCallerSystem
	}
	if caller.Type == core.OutboundCallerMCP {
		if caller.HasWorkerCtx {
			sid := strings.TrimSpace(caller.SessionID)
			if sid == "" || g.sessions == nil {
				res.Status = core.OutboundStatusBlocked
				res.ErrorCode = "OUTBOUND_DENIED_FOR_DELEGATED_WORKER"
				res.Message = "unverified worker session context cannot patch Feishu cards"
				return res, nil
			}
			info, inspectErr := g.sessions.InspectSession(ctx, sid)
			if inspectErr != nil || info.IsDelegated || info.IsReadOnly {
				res.Status = core.OutboundStatusBlocked
				res.ErrorCode = "OUTBOUND_DENIED_FOR_DELEGATED_WORKER"
				res.Message = "delegated background/read-only worker sessions cannot patch Feishu cards"
				return res, nil
			}
		} else if sid := strings.TrimSpace(caller.SessionID); sid != "" && g.sessions != nil {
			info, inspectErr := g.sessions.InspectSession(ctx, sid)
			if inspectErr != nil || info.IsDelegated || info.IsReadOnly {
				res.Status = core.OutboundStatusBlocked
				res.ErrorCode = "OUTBOUND_DENIED_FOR_DELEGATED_WORKER"
				res.Message = "delegated background/read-only worker sessions cannot patch Feishu cards"
				return res, nil
			}
		}
	}
	if err := core.ValidateOutboundMessageID(req.MessageID); err != nil {
		res.Status = core.OutboundStatusBlocked
		res.ErrorCode = "INVALID_REQUEST"
		res.Message = err.Error()
		return res, nil
	}
	if len(req.Card) == 0 {
		res.Status = core.OutboundStatusBlocked
		res.ErrorCode = "INVALID_REQUEST"
		res.Message = "card payload is required"
		return res, nil
	}
	auditReq := core.OutboundSendReq{
		Identity:     core.OutboundIdentityBot,
		ReplyToMsgID: req.MessageID,
		Format:       core.OutboundFormatCard,
		Card:         req.Card,
	}
	if err := core.ValidateOutboundReq(auditReq); err != nil {
		res.Status = core.OutboundStatusBlocked
		res.ErrorCode = "INVALID_REQUEST"
		res.Message = err.Error()
		return res, nil
	}

	cfg := g.currentConfig()
	if !cfg.EffectiveEnabled() {
		return g.recordBlocked(ctx, caller, auditReq, res, "", "OUTBOUND_DISABLED", "feishu outbound messaging is disabled in configuration"), nil
	}

	// Never allow generic card patch endpoint to tamper with system outbound approval cards.
	if g.store != nil {
		if isApprovalCard, err := g.store.IsOutboundApprovalCardMessage(ctx, req.MessageID); err == nil && isApprovalCard {
			return g.recordBlocked(ctx, caller, auditReq, res, "", "PATCH_SYSTEM_CARD_FORBIDDEN", "cannot patch system outbound approval cards"), nil
		}
	}

	rateKey := "bot:patch:" + req.MessageID
	if g.msgResolver != nil {
		resolvedChatID, rErr := g.msgResolver.ResolveMessageChatID(ctx, req.MessageID)
		resolvedChatID = strings.TrimSpace(resolvedChatID)
		if rErr != nil || !strings.HasPrefix(resolvedChatID, "oc_") {
			return g.recordBlocked(ctx, caller, auditReq, res, "", "PATCH_TARGET_UNRESOLVED",
				fmt.Sprintf("cannot verify parent chat_id for message %s: %v", req.MessageID, rErr)), nil
		}
		auditReq.TargetType = "chat_id"
		auditReq.TargetID = resolvedChatID
		res.TargetType = "chat_id"
		res.TargetID = resolvedChatID
		rateKey = "bot:" + resolvedChatID
		if containsExact(cfg.ExcludeChats, resolvedChatID) {
			return g.recordBlocked(ctx, caller, auditReq, res, "", "TARGET_BLACKLISTED",
				fmt.Sprintf("target %s is in exclude_chats blacklist (hard veto)", resolvedChatID)), nil
		}
	}

	if !g.allowRate(rateKey, cfg.EffectiveRateLimitPerMin()) {
		return g.recordBlocked(ctx, caller, auditReq, res, "", "RATE_LIMITED",
			fmt.Sprintf("outbound rate limit exceeded (%d/min) for %s", cfg.EffectiveRateLimitPerMin(), rateKey)), nil
	}

	sender, err := g.resolveSender(ctx, core.OutboundIdentityBot, "")
	if err != nil {
		res.Status = core.OutboundStatusFailed
		res.ErrorCode = "SENDER_UNAVAILABLE"
		res.Message = err.Error()
		return res, err
	}
	patcher, ok := sender.(CardPatcher)
	if !ok || !sender.Capabilities().SupportsCardPatch {
		res.Status = core.OutboundStatusBlocked
		res.ErrorCode = "PATCH_UNSUPPORTED"
		res.Message = fmt.Sprintf("adapter %q does not support patching cards", sender.Name())
		return res, nil
	}
	res.Adapter = sender.Name()

	start := g.nowFn()
	if err := patcher.PatchCard(ctx, req.MessageID, req.Card); err != nil {
		dur := g.nowFn().Sub(start).Milliseconds()
		res.Status = core.OutboundStatusFailed
		res.ErrorCode = "TRANSPORT_ERROR"
		res.Message = err.Error()
		g.appendAudit(ctx, caller, auditReq, res, "", "", err.Error(), dur)
		return res, err
	}
	dur := g.nowFn().Sub(start).Milliseconds()
	res.Status = core.OutboundStatusPatched
	res.Message = "card updated in place"
	g.appendAudit(ctx, caller, auditReq, res, "", "", "", dur)
	return res, nil
}

func (g *Gateway) GetApproval(ctx context.Context, id string) (core.OutboundApproval, error) {
	if g.store == nil {
		return core.OutboundApproval{}, errors.New("outbound store not configured")
	}
	return g.store.GetOutboundApproval(ctx, id)
}

func (g *Gateway) ListApprovals(ctx context.Context, statusFilter string, limit int) ([]core.OutboundApproval, error) {
	if g.store == nil {
		return nil, nil
	}
	return g.store.ListOutboundApprovals(ctx, statusFilter, limit)
}

func (g *Gateway) ListAudit(ctx context.Context, limit int) ([]core.OutboundAuditRecord, error) {
	if g.store == nil {
		return nil, nil
	}
	return g.store.ListOutboundAudit(ctx, limit)
}

func (g *Gateway) executeTransport(
	ctx context.Context,
	cfg core.FeishuOutboundConfig,
	caller core.OutboundCaller,
	sender OutboundSender,
	req core.OutboundSendReq,
	res core.OutboundSendResult,
	approvalID string,
	digest string,
) core.OutboundSendResult {
	rateKey := string(req.Identity) + ":" + req.TargetID
	if req.TargetID == "" {
		rateKey = string(req.Identity) + ":reply:" + req.ReplyToMsgID
	}
	if !g.allowRate(rateKey, cfg.EffectiveRateLimitPerMin()) {
		return g.recordBlocked(ctx, caller, req, res, digest, "RATE_LIMITED",
			fmt.Sprintf("outbound rate limit exceeded (%d/min) for %s", cfg.EffectiveRateLimitPerMin(), rateKey))
	}

	start := g.nowFn()
	tr, err := sender.Send(ctx, req)
	dur := g.nowFn().Sub(start).Milliseconds()
	if err != nil {
		return g.recordFailed(ctx, caller, req, res, approvalID, digest, "TRANSPORT_ERROR", err.Error(), dur)
	}
	res.Status = core.OutboundStatusSent
	res.MessageID = tr.MessageID
	res.Message = "sent"
	g.appendAudit(ctx, caller, req, res, approvalID, digest, "", dur)
	return res
}

func (g *Gateway) evaluatePolicy(ctx context.Context, cfg core.FeishuOutboundConfig, caller core.OutboundCaller, req core.OutboundSendReq) (string, string) {
	if caller.Constraints.RequireApproval {
		return "require_approval", "caller_constraint_require_approval"
	}
	if caller.Type == core.OutboundCallerCLI && caller.BypassApproval {
		return "allow", "cli_yes_override"
	}
	if caller.Type == core.OutboundCallerSlash && caller.BypassApproval && !caller.HasWorkerCtx {
		return "allow", "owner_slash_thread_reply"
	}

	if req.Identity == core.OutboundIdentityBot {
		if cfg.EffectiveBotPolicyMode() == core.OutboundPolicyApprovalAlways {
			return "require_approval", "bot_policy_approval_always"
		}
		ownerID := ""
		if g.policy != nil {
			ownerID = strings.TrimSpace(g.policy.OwnerOpenID(ctx))
		}
		if req.TargetType == "open_id" && ownerID != "" && req.TargetID == ownerID {
			return "allow", "owner_dm"
		}
		if req.TargetType == "chat_id" && ownerID != "" && g.policy != nil {
			if dmChecker, ok := g.policy.(OwnerDMChecker); ok && dmChecker.IsOwnerDMChat(ctx, req.TargetID) {
				return "allow", "owner_dm"
			}
		}
		if req.TargetType == "chat_id" && g.policy != nil && g.policy.IsWorkspaceChat(ctx, req.TargetID) {
			return "allow", "axon_workspace"
		}
		if req.TargetID != "" && containsExact(cfg.BotAllowChats, req.TargetID) {
			return "allow", "bot_allow_chats"
		}
		return "require_approval", "non_whitelisted_target"
	}

	// User identity always requires approval when a custom user sender is registered.
	return "require_approval", "user_identity_requires_approval"
}

func (g *Gateway) allowRate(key string, limit int) bool {
	if limit <= 0 {
		limit = core.DefaultOutboundRateLimitPerMin
	}
	now := g.nowFn()
	cutoff := now.Add(-time.Minute)

	g.rateMu.Lock()
	defer g.rateMu.Unlock()
	hits := g.rateHits[key]
	kept := hits[:0]
	for _, ts := range hits {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= limit {
		g.rateHits[key] = kept
		return false
	}
	kept = append(kept, now)
	g.rateHits[key] = kept
	return true
}

func (g *Gateway) currentConfig() core.FeishuOutboundConfig {
	if g.policy != nil {
		return g.policy.OutboundConfig()
	}
	return core.FeishuOutboundConfig{}
}

func (g *Gateway) recordBlocked(
	ctx context.Context,
	caller core.OutboundCaller,
	req core.OutboundSendReq,
	res core.OutboundSendResult,
	digest, code, msg string,
) core.OutboundSendResult {
	res.Status = core.OutboundStatusBlocked
	res.ErrorCode = code
	res.Message = msg
	g.appendAudit(ctx, caller, req, res, res.ApprovalID, digest, msg, 0)
	return res
}

func (g *Gateway) recordFailed(
	ctx context.Context,
	caller core.OutboundCaller,
	req core.OutboundSendReq,
	res core.OutboundSendResult,
	approvalID, digest, code, msg string,
	durMs int64,
) core.OutboundSendResult {
	res.Status = core.OutboundStatusFailed
	res.ErrorCode = code
	res.Message = msg
	g.appendAudit(ctx, caller, req, res, approvalID, digest, msg, durMs)
	return res
}

func (g *Gateway) appendAudit(
	ctx context.Context,
	caller core.OutboundCaller,
	req core.OutboundSendReq,
	res core.OutboundSendResult,
	approvalID, digest, errMsg string,
	durMs int64,
) {
	if g.store == nil {
		return
	}
	rec := core.OutboundAuditRecord{
		ID:              newOutboundID("aud"),
		ApprovalID:      approvalID,
		IdempotencyKey:  req.IdempotencyKey,
		CallerType:      string(caller.Type),
		CallerSessionID: caller.SessionID,
		Identity:        req.Identity,
		Adapter:         res.Adapter,
		TargetType:      req.TargetType,
		TargetID:        req.TargetID,
		TargetName:      res.TargetName,
		ReplyTo:         req.ReplyToMsgID,
		Format:          req.Format,
		PayloadSHA256:   digest,
		ContentPreview:  core.OutboundContentPreview(req, 200),
		Status:          res.Status,
		SentMessageID:   res.MessageID,
		ErrorMessage:    errMsg,
		DurationMs:      durMs,
		CreatedAt:       g.nowFn(),
	}
	auditCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = g.store.AppendOutboundAudit(auditCtx, rec)
}

func approvalErrorCode(err error) string {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "APPROVAL_NOT_FOUND"
	case errors.Is(err, store.ErrApprovalExpired):
		return "APPROVAL_EXPIRED"
	case errors.Is(err, store.ErrApprovalMismatch):
		return "APPROVAL_DIGEST_MISMATCH"
	case errors.Is(err, store.ErrApprovalNotPending):
		return "APPROVAL_ALREADY_CONSUMED"
	default:
		return "APPROVAL_ERROR"
	}
}

func containsExact(list []string, target string) bool {
	target = strings.TrimSpace(target)
	for _, item := range list {
		if strings.TrimSpace(item) == target && target != "" {
			return true
		}
	}
	return false
}

func nonNilSlice(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func newOutboundID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s_%s", prefix, hex.EncodeToString(b[:]))
}
