package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func TestOutboundApprovalLifecycleAndIdempotency(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	now := time.Now().UTC()
	apv := core.OutboundApproval{
		ID:            "apv_1",
		PayloadSHA256: "sha_abc",
		Request: core.OutboundSendReq{
			Identity:   core.OutboundIdentityBot,
			TargetType: "chat_id",
			TargetID:   "oc_test_1",
			Format:     core.OutboundFormatText,
			Text:       "hello world",
		},
		CallerType: "mcp",
		Identity:   core.OutboundIdentityBot,
		Adapter:    "feishu_bot",
		TargetType: "chat_id",
		TargetID:   "oc_test_1",
		TargetName: "测试群",
		Status:     core.OutboundStatusPendingApproval,
		ExpiresAt:  now.Add(15 * time.Minute),
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := st.CreateOutboundApproval(ctx, apv); err != nil {
		t.Fatalf("CreateOutboundApproval: %v", err)
	}

	// Digest mismatch must fail without consuming.
	if _, err := st.ClaimOutboundApproval(ctx, "apv_1", "sha_wrong", now); !errors.Is(err, ErrApprovalMismatch) {
		t.Fatalf("expected ErrApprovalMismatch, got %v", err)
	}

	// First claim succeeds.
	claimed, err := st.ClaimOutboundApproval(ctx, "apv_1", "sha_abc", now)
	if err != nil {
		t.Fatalf("ClaimOutboundApproval: %v", err)
	}
	if claimed.Status != core.OutboundStatusSending {
		t.Fatalf("expected status sending, got %s", claimed.Status)
	}

	// Second claim fails atomically.
	if _, err := st.ClaimOutboundApproval(ctx, "apv_1", "sha_abc", now); !errors.Is(err, ErrApprovalNotPending) {
		t.Fatalf("expected ErrApprovalNotPending on second claim, got %v", err)
	}

	if err := st.FinishOutboundApproval(ctx, "apv_1", core.OutboundStatusSent, "om_sent_99", ""); err != nil {
		t.Fatalf("FinishOutboundApproval: %v", err)
	}
	got, err := st.GetOutboundApproval(ctx, "apv_1")
	if err != nil {
		t.Fatalf("GetOutboundApproval: %v", err)
	}
	if got.Status != core.OutboundStatusSent || got.SentMessageID != "om_sent_99" {
		t.Fatalf("unexpected finished approval: %+v", got)
	}

	// Test audit append and idempotency lookup.
	rec := core.OutboundAuditRecord{
		ID:             "aud_1",
		ApprovalID:     "apv_1",
		IdempotencyKey: "idem_k1",
		CallerType:     "mcp",
		Identity:       core.OutboundIdentityBot,
		Adapter:        "feishu_bot",
		TargetType:     "chat_id",
		TargetID:       "oc_test_1",
		Format:         core.OutboundFormatText,
		PayloadSHA256:  "sha_abc",
		ContentPreview: "hello world",
		Status:         core.OutboundStatusSent,
		SentMessageID:  "om_sent_99",
		CreatedAt:      now,
	}
	if err := st.AppendOutboundAudit(ctx, rec); err != nil {
		t.Fatalf("AppendOutboundAudit: %v", err)
	}
	found, ok, err := st.FindRecentSentAuditByIdempotencyKey(ctx, "idem_k1", now.Add(-time.Minute))
	if err != nil || !ok {
		t.Fatalf("expected idempotency hit, ok=%v err=%v", ok, err)
	}
	if found.SentMessageID != "om_sent_99" {
		t.Fatalf("unexpected found msg id: %s", found.SentMessageID)
	}
}
