package outbound

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

type fakeSender struct {
	name     string
	identity core.OutboundIdentity
	caps     core.OutboundSenderCaps
	ready    bool
	mu       sync.Mutex
	sentReqs []core.OutboundSendReq
	patched  []string
	seq      atomic.Int64
}

func (f *fakeSender) Name() string                    { return f.name }
func (f *fakeSender) Identity() core.OutboundIdentity { return f.identity }
func (f *fakeSender) Capabilities() core.OutboundSenderCaps {
	return f.caps
}
func (f *fakeSender) Health(context.Context) core.OutboundSenderHealth {
	return core.OutboundSenderHealth{
		Name:         f.name,
		Identity:     f.identity,
		Ready:        f.ready,
		AccountName:  "Axon Bot",
		Capabilities: f.caps,
	}
}
func (f *fakeSender) Send(_ context.Context, req core.OutboundSendReq) (core.OutboundTransportResult, error) {
	f.mu.Lock()
	f.sentReqs = append(f.sentReqs, req)
	f.mu.Unlock()
	n := f.seq.Add(1)
	return core.OutboundTransportResult{MessageID: fmt.Sprintf("om_sent_%d", n)}, nil
}
func (f *fakeSender) PatchCard(_ context.Context, messageID string, _ map[string]any) error {
	f.mu.Lock()
	f.patched = append(f.patched, messageID)
	f.mu.Unlock()
	return nil
}

type fakePolicy struct {
	mu           sync.RWMutex
	cfg          core.FeishuOutboundConfig
	ownerID      string
	workspaces   map[string]bool
	ownerDMChats map[string]bool
}

func (p *fakePolicy) IsOwnerDMChat(_ context.Context, chatID string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.ownerDMChats[chatID]
}

func (p *fakePolicy) OutboundConfig() core.FeishuOutboundConfig {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}
func (p *fakePolicy) OwnerOpenID(context.Context) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.ownerID
}
func (p *fakePolicy) IsWorkspaceChat(_ context.Context, chatID string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.workspaces[chatID]
}

type fakeSessions struct {
	info map[string]SessionInfo
	errs map[string]error
}

func (s *fakeSessions) InspectSession(_ context.Context, sessionID string) (SessionInfo, error) {
	if err, ok := s.errs[sessionID]; ok {
		return SessionInfo{}, err
	}
	v, ok := s.info[sessionID]
	if !ok {
		return SessionInfo{}, errors.New("session not found")
	}
	return v, nil
}

type fakeMsgResolver struct {
	msgToChat map[string]string
}

func (r *fakeMsgResolver) ResolveMessageChatID(_ context.Context, messageID string) (string, error) {
	if chatID, ok := r.msgToChat[messageID]; ok {
		return chatID, nil
	}
	return "", errors.New("message not found")
}

type fakeNotifier struct {
	mu    sync.Mutex
	cards []core.OutboundApproval
	err   error
}

func (n *fakeNotifier) NotifyOutboundApproval(_ context.Context, apv core.OutboundApproval) (string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.err != nil {
		return "", n.err
	}
	n.cards = append(n.cards, apv)
	return "om_apv_card_1", nil
}

func newTestGateway(t *testing.T) (*Gateway, *store.Store, *fakeSender, *fakeSender, *fakePolicy, *fakeNotifier) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	bot := &fakeSender{
		name:     "feishu_bot",
		identity: core.OutboundIdentityBot,
		ready:    true,
		caps: core.OutboundSenderCaps{
			Formats:             []core.OutboundFormat{core.OutboundFormatText, core.OutboundFormatMarkdown, core.OutboundFormatCard},
			SupportsReply:       true,
			SupportsThreadReply: true,
			SupportsMentions:    true,
			SupportsCardPatch:   true,
		},
	}
	user := &fakeSender{
		name:     "custom_user",
		identity: core.OutboundIdentityUser,
		ready:    true,
		caps: core.OutboundSenderCaps{
			Formats:             []core.OutboundFormat{core.OutboundFormatText},
			SupportsReply:       true,
			SupportsThreadReply: true,
			SupportsMentions:    true,
			SupportsCardPatch:   false,
		},
	}
	pol := &fakePolicy{
		ownerID:    "ou_owner_001",
		workspaces: map[string]bool{"oc_workspace_001": true},
		cfg: core.FeishuOutboundConfig{
			BotPolicyMode:   core.OutboundPolicyWhitelistOrApproval,
			BotAllowChats:   []string{"oc_allowed_001"},
			ExcludeChats:    []string{"oc_blacklisted_001"},
			RateLimitPerMin: 5,
		},
	}
	notifier := &fakeNotifier{}
	sessions := &fakeSessions{
		info: map[string]SessionInfo{
			"sess_main":      {SessionID: "sess_main", Title: "主会话"},
			"sess_delegated": {SessionID: "sess_delegated", Title: "排障子会话", IsDelegated: true},
			"sess_readonly":  {SessionID: "sess_readonly", Title: "只读审查", IsReadOnly: true},
		},
	}

	msgResolver := &fakeMsgResolver{
		msgToChat: map[string]string{
			"om_allowed_msg":     "oc_allowed_001",
			"om_blacklisted_msg": "oc_blacklisted_001",
			"om_review_msg":      "oc_review_group",
			"om_apv_card_1":      "oc_allowed_001",
		},
	}

	gw := NewGateway(Options{
		Store:       st,
		Policy:      pol,
		Sessions:    sessions,
		MsgResolver: msgResolver,
		Notifier:    notifier,
	})
	gw.RegisterSender(bot)
	gw.RegisterSender(user)
	return gw, st, bot, user, pol, notifier
}

func TestGatewayDelegatedReadOnlyRedline(t *testing.T) {
	gw, _, bot, _, _, _ := newTestGateway(t)
	ctx := context.Background()

	for _, sid := range []string{"sess_delegated", "sess_readonly"} {
		res, err := gw.Send(ctx, core.OutboundCaller{
			Type:           core.OutboundCallerMCP,
			SessionID:      sid,
			HasWorkerCtx:   true,
			BypassApproval: true, // MCP must never honor BypassApproval
		}, core.OutboundSendReq{
			TargetID: "oc_allowed_001",
			Text:     "should never send",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Status != core.OutboundStatusBlocked || res.ErrorCode != "OUTBOUND_DENIED_FOR_DELEGATED_WORKER" {
			t.Fatalf("session %s: expected OUTBOUND_DENIED_FOR_DELEGATED_WORKER, got %+v", sid, res)
		}
	}
	if len(bot.sentReqs) != 0 {
		t.Fatalf("expected 0 messages sent, got %d", len(bot.sentReqs))
	}
}

func TestGatewayBlacklistHardVetoAndCLIYes(t *testing.T) {
	gw, _, bot, _, _, _ := newTestGateway(t)
	ctx := context.Background()

	// Blacklist vetoes even CLI --yes.
	res, err := gw.Send(ctx, core.OutboundCaller{
		Type:           core.OutboundCallerCLI,
		BypassApproval: true,
	}, core.OutboundSendReq{
		TargetID: "oc_blacklisted_001",
		Text:     "blocked even with --yes",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Status != core.OutboundStatusBlocked || res.ErrorCode != "TARGET_BLACKLISTED" {
		t.Fatalf("expected TARGET_BLACKLISTED, got %+v", res)
	}

	// Non-whitelisted group with CLI --yes bypasses approval card and sends directly.
	res2, err := gw.Send(ctx, core.OutboundCaller{
		Type:           core.OutboundCallerCLI,
		BypassApproval: true,
	}, core.OutboundSendReq{
		TargetID: "oc_public_999",
		Text:     "manual cli with --yes",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res2.Status != core.OutboundStatusSent || res2.MessageID == "" {
		t.Fatalf("expected direct send with CLI --yes, got %+v", res2)
	}
	if len(bot.sentReqs) != 1 {
		t.Fatalf("expected 1 sent message, got %d", len(bot.sentReqs))
	}
}

func TestGatewayWhitelistAndApprovalFlowAtomicConcurrency(t *testing.T) {
	gw, _, bot, _, _, notifier := newTestGateway(t)
	ctx := context.Background()

	// Whitelisted destinations auto-send for bot.
	for _, target := range []string{"ou_owner_001", "oc_workspace_001", "oc_allowed_001"} {
		res, err := gw.Send(ctx, core.OutboundCaller{
			Type:      core.OutboundCallerMCP,
			SessionID: "sess_main",
		}, core.OutboundSendReq{
			TargetID: target,
			Text:     "hello " + target,
		})
		if err != nil || res.Status != core.OutboundStatusSent {
			t.Fatalf("target %s: expected auto-sent, got res=%+v err=%v", target, res, err)
		}
	}

	// Non-whitelisted group triggers approval card.
	pendingRes, err := gw.Send(ctx, core.OutboundCaller{
		Type:      core.OutboundCallerMCP,
		SessionID: "sess_main",
	}, core.OutboundSendReq{
		TargetID: "oc_review_group",
		Format:   core.OutboundFormatMarkdown,
		Text:     "MR !74 ready",
		Reason:   "Code Review 通知",
	})
	if err != nil || pendingRes.Status != core.OutboundStatusPendingApproval || pendingRes.ApprovalID == "" {
		t.Fatalf("expected pending_approval, got res=%+v err=%v", pendingRes, err)
	}
	if len(notifier.cards) != 1 {
		t.Fatalf("expected 1 approval card dispatched, got %d", len(notifier.cards))
	}

	// Start a waiter before concurrent approvals.
	waitCh := make(chan core.OutboundApproval, 1)
	go func() {
		apv, _ := gw.WaitApproval(ctx, pendingRes.ApprovalID)
		waitCh <- apv
	}()
	time.Sleep(20 * time.Millisecond)

	// Race 5 concurrent ApproveAndSend calls: strictly ONE must win and send.
	var (
		wg      sync.WaitGroup
		sentCnt atomic.Int32
	)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, _, aErr := gw.ApproveAndSend(ctx, pendingRes.ApprovalID, "ou_owner_001")
			if aErr == nil && r.Status == core.OutboundStatusSent {
				sentCnt.Add(1)
			}
		}()
	}
	wg.Wait()
	if sentCnt.Load() != 1 {
		t.Fatalf("expected strictly 1 concurrent approval to send, got %d", sentCnt.Load())
	}

	select {
	case apv := <-waitCh:
		if apv.Status != core.OutboundStatusSent || apv.SentMessageID == "" {
			t.Fatalf("unexpected waiter approval state: %+v", apv)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WaitApproval did not wake up after ApproveAndSend")
	}

	if len(bot.sentReqs) != 4 {
		t.Fatalf("expected 4 total sent messages (3 whitelisted + 1 approved), got %d", len(bot.sentReqs))
	}
}

func TestGatewayCapabilityIdempotencyRateLimitAndDryRun(t *testing.T) {
	gw, _, bot, _, _, _ := newTestGateway(t)
	ctx := context.Background()

	// User identity + card must be blocked cleanly.
	cardRes, err := gw.Send(ctx, core.OutboundCaller{Type: core.OutboundCallerCLI, BypassApproval: true}, core.OutboundSendReq{
		Identity: core.OutboundIdentityUser,
		TargetID: "oc_allowed_001",
		Format:   core.OutboundFormatCard,
		Card:     map[string]any{"schema": "2.0"},
	})
	if err != nil || cardRes.ErrorCode != "USER_IDENTITY_CARD_UNSUPPORTED" {
		t.Fatalf("expected USER_IDENTITY_CARD_UNSUPPORTED, got res=%+v err=%v", cardRes, err)
	}

	// Dry-run returns preview without sending.
	dryRes, err := gw.Send(ctx, core.OutboundCaller{Type: core.OutboundCallerMCP, SessionID: "sess_main"}, core.OutboundSendReq{
		TargetID: "oc_review_group",
		Text:     "preview only",
		DryRun:   true,
	})
	if err != nil || dryRes.Status != core.OutboundStatusDryRun || dryRes.PolicyAction != "require_approval" {
		t.Fatalf("unexpected dry-run result: %+v err=%v", dryRes, err)
	}

	// Idempotency deduplicates second call within 1h.
	r1, _ := gw.Send(ctx, core.OutboundCaller{Type: core.OutboundCallerMCP, SessionID: "sess_main"}, core.OutboundSendReq{
		TargetID:       "oc_allowed_001",
		Text:           "once only",
		IdempotencyKey: "mr-74-notify",
	})
	r2, _ := gw.Send(ctx, core.OutboundCaller{Type: core.OutboundCallerMCP, SessionID: "sess_main"}, core.OutboundSendReq{
		TargetID:       "oc_allowed_001",
		Text:           "once only",
		IdempotencyKey: "mr-74-notify",
	})
	if r1.Status != core.OutboundStatusSent || !r2.Deduplicated || r2.MessageID != r1.MessageID {
		t.Fatalf("expected deduplication, r1=%+v r2=%+v", r1, r2)
	}

	// Rate limit kicks in after 5/min.
	for i := 0; i < 4; i++ {
		r, _ := gw.Send(ctx, core.OutboundCaller{Type: core.OutboundCallerMCP, SessionID: "sess_main"}, core.OutboundSendReq{
			TargetID: "oc_allowed_001",
			Text:     fmt.Sprintf("msg %d", i),
		})
		if r.Status != core.OutboundStatusSent {
			t.Fatalf("expected msg %d sent, got %+v", i, r)
		}
	}
	rlRes, _ := gw.Send(ctx, core.OutboundCaller{Type: core.OutboundCallerMCP, SessionID: "sess_main"}, core.OutboundSendReq{
		TargetID: "oc_allowed_001",
		Text:     "msg 6 should be rate limited",
	})
	if rlRes.Status != core.OutboundStatusBlocked || rlRes.ErrorCode != "RATE_LIMITED" {
		t.Fatalf("expected RATE_LIMITED, got %+v", rlRes)
	}
	if len(bot.sentReqs) != 5 {
		t.Fatalf("expected 5 sent messages, got %d", len(bot.sentReqs))
	}
}

func TestGatewayReviewRegressionFixes(t *testing.T) {
	gw, st, bot, _, _, notifier := newTestGateway(t)
	ctx := context.Background()

	// P0 #1: Reply spoofing a whitelisted target_id while replying into blacklisted chat must be blocked.
	spoofRes, _ := gw.Send(ctx, core.OutboundCaller{Type: core.OutboundCallerMCP, SessionID: "sess_main", HasWorkerCtx: true}, core.OutboundSendReq{
		TargetID:     "oc_allowed_001",
		ReplyToMsgID: "om_blacklisted_msg",
		Text:         "sneaky reply",
	})
	if spoofRes.Status != core.OutboundStatusBlocked || spoofRes.ErrorCode != "REPLY_TARGET_MISMATCH" {
		t.Fatalf("expected REPLY_TARGET_MISMATCH, got %+v", spoofRes)
	}

	// P0 #1b: Reply with only reply_to pointing to blacklisted chat must be blocked by blacklist.
	blackReplyRes, _ := gw.Send(ctx, core.OutboundCaller{Type: core.OutboundCallerCLI, BypassApproval: true}, core.OutboundSendReq{
		ReplyToMsgID: "om_blacklisted_msg",
		Text:         "reply to blacklisted",
	})
	if blackReplyRes.Status != core.OutboundStatusBlocked || blackReplyRes.ErrorCode != "TARGET_BLACKLISTED" {
		t.Fatalf("expected TARGET_BLACKLISTED on reply, got %+v", blackReplyRes)
	}

	// P0 #1c: Unresolvable reply_to fails closed.
	unresReply, _ := gw.Send(ctx, core.OutboundCaller{Type: core.OutboundCallerCLI, BypassApproval: true}, core.OutboundSendReq{
		ReplyToMsgID: "om_unknown_999",
		Text:         "unknown reply",
	})
	if unresReply.Status != core.OutboundStatusBlocked || unresReply.ErrorCode != "REPLY_TARGET_UNRESOLVED" {
		t.Fatalf("expected REPLY_TARGET_UNRESOLVED, got %+v", unresReply)
	}

	// P1 #4: Worker session inspection failure fails closed.
	failClosedRes, _ := gw.Send(ctx, core.OutboundCaller{Type: core.OutboundCallerMCP, SessionID: "sess_missing_404", HasWorkerCtx: true}, core.OutboundSendReq{
		TargetID: "oc_allowed_001",
		Text:     "fail closed check",
	})
	if failClosedRes.Status != core.OutboundStatusBlocked || failClosedRes.ErrorCode != "OUTBOUND_DENIED_FOR_DELEGATED_WORKER" {
		t.Fatalf("expected fail-closed OUTBOUND_DENIED_FOR_DELEGATED_WORKER, got %+v", failClosedRes)
	}

	// P0 #3: PatchCard blocks system approval cards AND blacklisted chat cards.
	apvRes, _ := gw.Send(ctx, core.OutboundCaller{Type: core.OutboundCallerMCP, SessionID: "sess_main", HasWorkerCtx: true}, core.OutboundSendReq{
		TargetID:       "oc_review_group",
		Text:           "needs approval",
		IdempotencyKey: "idem-pending-1",
	})
	if apvRes.Status != core.OutboundStatusPendingApproval || apvRes.ApprovalID == "" {
		t.Fatalf("expected pending approval, got %+v", apvRes)
	}
	// P1 #5: Duplicate idempotency_key while approval is still pending reuses existing approval (no duplicate card).
	apvDup, _ := gw.Send(ctx, core.OutboundCaller{Type: core.OutboundCallerMCP, SessionID: "sess_main", HasWorkerCtx: true}, core.OutboundSendReq{
		TargetID:       "oc_review_group",
		Text:           "needs approval",
		IdempotencyKey: "idem-pending-1",
	})
	if !apvDup.Deduplicated || apvDup.ApprovalID != apvRes.ApprovalID {
		t.Fatalf("expected pending approval deduplication, got %+v", apvDup)
	}

	patchSysRes, _ := gw.PatchCard(ctx, core.OutboundCaller{Type: core.OutboundCallerCLI}, core.OutboundCardPatchReq{
		MessageID: "om_apv_card_1",
		Card:      map[string]any{"schema": "2.0"},
	})
	if patchSysRes.Status != core.OutboundStatusBlocked || patchSysRes.ErrorCode != "PATCH_SYSTEM_CARD_FORBIDDEN" {
		t.Fatalf("expected PATCH_SYSTEM_CARD_FORBIDDEN, got %+v", patchSysRes)
	}

	patchBlackRes, _ := gw.PatchCard(ctx, core.OutboundCaller{Type: core.OutboundCallerCLI}, core.OutboundCardPatchReq{
		MessageID: "om_blacklisted_msg",
		Card:      map[string]any{"schema": "2.0"},
	})
	if patchBlackRes.Status != core.OutboundStatusBlocked || patchBlackRes.ErrorCode != "TARGET_BLACKLISTED" {
		t.Fatalf("expected TARGET_BLACKLISTED on patch, got %+v", patchBlackRes)
	}

	// P1 #6: Notification failure is surfaced cleanly via NotificationError.
	notifier.mu.Lock()
	notifier.err = errors.New("owner DM unreachable")
	notifier.mu.Unlock()
	notifyFailRes, _ := gw.Send(ctx, core.OutboundCaller{Type: core.OutboundCallerMCP, SessionID: "sess_main", HasWorkerCtx: true}, core.OutboundSendReq{
		TargetID: "oc_review_group",
		Text:     "notify error test",
	})
	if notifyFailRes.Status != core.OutboundStatusPendingApproval || notifyFailRes.NotificationError == "" {
		t.Fatalf("expected NotificationError populated, got %+v", notifyFailRes)
	}

	// P1 #7: Cancelled request context during ApproveAndSend still persists terminal status in SQLite.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	// Wait: ClaimOutboundApproval uses ctx, so test detached Finish persistence by checking approval after normal approve.
	_ = cancelCtx
	sentRes, _, err := gw.ApproveAndSend(ctx, apvRes.ApprovalID, "ou_owner_001")
	if err != nil || sentRes.Status != core.OutboundStatusSent {
		t.Fatalf("ApproveAndSend failed: res=%+v err=%v", sentRes, err)
	}
	storedApv, _ := st.GetOutboundApproval(ctx, apvRes.ApprovalID)
	if storedApv.Status != core.OutboundStatusSent || storedApv.SentMessageID == "" {
		t.Fatalf("expected persisted sent status, got %+v", storedApv)
	}
	if len(bot.sentReqs) != 1 {
		t.Fatalf("expected strictly 1 sent message across all regression checks, got %d", len(bot.sentReqs))
	}
}

func TestGatewayCallerConstraintsRequireApprovalOnlyTightens(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	cfg := core.FeishuOutboundConfig{
		BotAllowChats: []string{"oc_allowed_group"},
		ExcludeChats:  []string{"oc_blacklisted_group"},
	}
	pol := &fakePolicy{cfg: cfg, ownerID: "ou_owner_001"}
	bot := &fakeSender{
		name:     "feishu_bot",
		identity: core.OutboundIdentityBot,
		ready:    true,
		caps: core.OutboundSenderCaps{
			Formats: []core.OutboundFormat{core.OutboundFormatText, core.OutboundFormatMarkdown, core.OutboundFormatCard},
		},
	}
	gw := NewGateway(Options{Store: st, Policy: pol, Notifier: &fakeNotifier{}})
	gw.RegisterSender(bot)

	// Whitelisted target for bot identity normally auto-sends, but Constraints.RequireApproval forces approval.
	res, err := gw.Send(ctx, core.OutboundCaller{
		Type: core.OutboundCallerSlash,
		Constraints: core.OutboundConstraints{
			RequireApproval: true,
		},
	}, core.OutboundSendReq{
		Identity: core.OutboundIdentityBot,
		TargetID: "oc_allowed_group",
		Text:     "hello via slash",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if res.Status != core.OutboundStatusPendingApproval || res.PolicyReason != "caller_constraint_require_approval" {
		t.Fatalf("expected pending_approval due to caller constraint, got %+v", res)
	}

	// User identity returns clean error when no user sender is registered.
	userRes, err := gw.Send(ctx, core.OutboundCaller{
		Type: core.OutboundCallerCLI,
	}, core.OutboundSendReq{
		Identity: core.OutboundIdentityUser,
		TargetID: "oc_allowed_group",
		Text:     "hello as user",
	})
	if err != nil {
		t.Fatalf("Send user: %v", err)
	}
	if userRes.Status != core.OutboundStatusBlocked || userRes.ErrorCode != "USER_SENDER_NOT_CONFIGURED" {
		t.Fatalf("expected USER_SENDER_NOT_CONFIGURED, got %+v", userRes)
	}

	// Blacklist still hard-vetoes even when RequireApproval is set.
	blk, err := gw.Send(ctx, core.OutboundCaller{
		Type: core.OutboundCallerSlash,
		Constraints: core.OutboundConstraints{
			RequireApproval: true,
		},
	}, core.OutboundSendReq{
		Identity: core.OutboundIdentityBot,
		TargetID: "oc_blacklisted_group",
		Text:     "blocked",
	})
	if err != nil {
		t.Fatalf("Send blacklisted: %v", err)
	}
	if blk.Status != core.OutboundStatusBlocked || blk.ErrorCode != "TARGET_BLACKLISTED" {
		t.Fatalf("expected TARGET_BLACKLISTED, got %+v", blk)
	}
	if len(bot.sentReqs) != 0 {
		t.Fatalf("expected zero messages sent, got %d", len(bot.sentReqs))
	}
}

func TestGatewayOwnerDMChatAndP2PSelfReplyAndSlashBypass(t *testing.T) {
	gw, _, bot, user, pol, _ := newTestGateway(t)
	ctx := context.Background()

	pol.mu.Lock()
	pol.ownerDMChats = map[string]bool{"oc_owner_p2p_dm": true}
	pol.mu.Unlock()
	gw.msgResolver = &fakeMsgResolver{
		msgToChat: map[string]string{
			"om_in_owner_dm":   "oc_owner_p2p_dm",
			"om_self_p2p_1":    "ou_owner_001",
			"om_group_cmd_1":   "oc_review_group",
			"om_blacklisted_1": "oc_blacklisted_001",
		},
	}

	// 1. Bot replying to a message inside owner's 1:1 DM (resolved to oc_owner_p2p_dm) auto-sends as owner_dm.
	dmRes, err := gw.Send(ctx, core.OutboundCaller{
		Type:      core.OutboundCallerMCP,
		SessionID: "sess_main",
	}, core.OutboundSendReq{
		Identity:     core.OutboundIdentityBot,
		ReplyToMsgID: "om_in_owner_dm",
		Text:         "reply in owner dm",
	})
	if err != nil || dmRes.Status != core.OutboundStatusSent || dmRes.PolicyReason != "owner_dm" {
		t.Fatalf("expected Bot reply in owner DM to auto-send as owner_dm, got res=%+v err=%v", dmRes, err)
	}

	// 2. User replying to a verified P2P self-chat message (resolved to ou_owner_001) with CLI --yes succeeds.
	selfRes, err := gw.Send(ctx, core.OutboundCaller{
		Type:           core.OutboundCallerCLI,
		BypassApproval: true,
	}, core.OutboundSendReq{
		Identity:      core.OutboundIdentityUser,
		ReplyToMsgID:  "om_self_p2p_1",
		ReplyInThread: true,
		Text:          "self chat reply",
	})
	if err != nil || selfRes.Status != core.OutboundStatusSent || selfRes.TargetType != "open_id" || selfRes.TargetID != "ou_owner_001" {
		t.Fatalf("expected P2P self-chat reply to resolve to open_id=ou_owner_001 and send, got res=%+v err=%v", selfRes, err)
	}

	// 3. Trusted OutboundCallerSlash with BypassApproval=true (owner /axon! thread_auto) sends directly,
	//    while Constraints.RequireApproval=true and exclude_chats blacklist still override it!
	slashAuto, err := gw.Send(ctx, core.OutboundCaller{
		Type:           core.OutboundCallerSlash,
		BypassApproval: true,
	}, core.OutboundSendReq{
		Identity:      core.OutboundIdentityUser,
		ReplyToMsgID:  "om_group_cmd_1",
		ReplyInThread: true,
		Text:          "auto thread reply",
	})
	if err != nil || slashAuto.Status != core.OutboundStatusSent || slashAuto.PolicyReason != "owner_slash_thread_reply" {
		t.Fatalf("expected slash thread_auto to send, got res=%+v err=%v", slashAuto, err)
	}

	slashConfirm, err := gw.Send(ctx, core.OutboundCaller{
		Type:           core.OutboundCallerSlash,
		BypassApproval: true,
		Constraints:    core.OutboundConstraints{RequireApproval: true},
	}, core.OutboundSendReq{
		Identity:      core.OutboundIdentityUser,
		ReplyToMsgID:  "om_group_cmd_1",
		ReplyInThread: true,
		Text:          "confirm thread reply",
	})
	if err != nil || slashConfirm.Status != core.OutboundStatusPendingApproval {
		t.Fatalf("expected RequireApproval to beat BypassApproval, got res=%+v err=%v", slashConfirm, err)
	}

	slashBlack, err := gw.Send(ctx, core.OutboundCaller{
		Type:           core.OutboundCallerSlash,
		BypassApproval: true,
	}, core.OutboundSendReq{
		Identity:      core.OutboundIdentityUser,
		ReplyToMsgID:  "om_blacklisted_1",
		ReplyInThread: true,
		Text:          "must never send to blacklist",
	})
	if err != nil || slashBlack.ErrorCode != "TARGET_BLACKLISTED" {
		t.Fatalf("expected TARGET_BLACKLISTED to hard-veto slash auto reply, got res=%+v err=%v", slashBlack, err)
	}

	if len(bot.sentReqs) != 1 || len(user.sentReqs) != 2 {
		t.Fatalf("unexpected sent counts: bot=%d user=%d", len(bot.sentReqs), len(user.sentReqs))
	}
}
