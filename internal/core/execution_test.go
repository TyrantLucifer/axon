package core

import (
	"context"
	"testing"
)

func TestExecutionMetaContextRoundTrip(t *testing.T) {
	meta := ExecutionMeta{
		RequestID: "req_123",
		Principal: Principal{
			ActorID:  "ou_owner",
			Origin:   OriginFeishuBotGroup,
			Verified: true,
			IsOwner:  true,
		},
		Zone:           "corp",
		SourceChatID:   "oc_chat_1",
		InputAudience:  AudienceSharedGroup,
		OutputAudience: AudiencePrivateOwner,
	}
	ctx := WithExecutionMeta(context.Background(), meta)

	if got := PromptRequestIDFromContext(ctx); got != "req_123" {
		t.Fatalf("PromptRequestIDFromContext = %q, want req_123", got)
	}
	if !PromptIsPublicGroupFromContext(ctx) {
		t.Fatal("expected PromptIsPublicGroupFromContext to be true when InputAudience is shared_group")
	}
	gotMeta, ok := ExecutionMetaFromContext(ctx)
	if !ok {
		t.Fatal("expected ExecutionMetaFromContext ok=true")
	}
	if gotMeta.Principal.ActorID != "ou_owner" || !gotMeta.Principal.IsVerifiedOwner() {
		t.Fatalf("unexpected principal: %+v", gotMeta.Principal)
	}
	if gotMeta.SourceChatID != "oc_chat_1" || gotMeta.Zone != "corp" {
		t.Fatalf("unexpected meta fields: %+v", gotMeta)
	}
}

func TestNarrowAudienceOnlyTightens(t *testing.T) {
	if got := NarrowAudience(AudienceSharedGroup, AudiencePrivateOwner); got != AudiencePrivateOwner {
		t.Fatalf("got %q, want private_owner", got)
	}
	if got := NarrowAudience(AudiencePrivateOwner, AudienceSharedGroup); got != AudiencePrivateOwner {
		t.Fatalf("got %q, want private_owner", got)
	}
	if got := NarrowAudience(AudienceWorkspace, AudienceSharedGroup); got != AudienceWorkspace {
		t.Fatalf("got %q, want workspace", got)
	}
}
