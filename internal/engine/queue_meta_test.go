package engine

import (
	"context"
	"testing"

	"github.com/TyrantLucifer/axon/internal/core"
)

func TestQueuedPromptEntryPreservesPublicGroupAndExecutionMeta(t *testing.T) {
	meta := core.ExecutionMeta{
		RequestID: "req_queue_1",
		Principal: core.Principal{
			ActorID:  "ou_owner",
			Origin:   core.OriginFeishuBotGroup,
			Verified: true,
			IsOwner:  true,
		},
		Zone:           "corp",
		SourceChatID:   "oc_shared_1",
		InputAudience:  core.AudienceSharedGroup,
		OutputAudience: core.AudienceSharedGroup,
	}
	srcCtx := core.WithExecutionMeta(context.Background(), meta)

	var metaCopy *core.ExecutionMeta
	if m, ok := core.ExecutionMetaFromContext(srcCtx); ok {
		cp := m
		metaCopy = &cp
	}
	entry := queuedPromptEntry{
		ID:          "q_1",
		requestID:   core.PromptRequestIDFromContext(srcCtx),
		publicGroup: core.PromptIsPublicGroupFromContext(srcCtx),
		execMeta:    metaCopy,
		Text:        "queued follow-up",
		Surface:     "feishu",
	}

	// Simulate dequeue using a clean context.Background() as done in pumpWorkerEvents / super_rollover.
	dequeuedCtx := entry.contextFrom(context.Background())

	if got := core.PromptRequestIDFromContext(dequeuedCtx); got != "req_queue_1" {
		t.Fatalf("dequeued request_id = %q, want req_queue_1", got)
	}
	if !core.PromptIsPublicGroupFromContext(dequeuedCtx) {
		t.Fatal("expected dequeued context to preserve PromptIsPublicGroup=true")
	}
	gotMeta, ok := core.ExecutionMetaFromContext(dequeuedCtx)
	if !ok {
		t.Fatal("expected ExecutionMeta preserved on dequeued context")
	}
	if gotMeta.SourceChatID != "oc_shared_1" || gotMeta.InputAudience != core.AudienceSharedGroup {
		t.Fatalf("unexpected dequeued meta: %+v", gotMeta)
	}
}
