package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func TestDismissInboxItemsAndAll(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "axon.db"))
	if err != nil {
		t.Fatalf("Open sqlite failed: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	seed := []core.InboxItem{
		{ID: "inb_1", SignalID: "sig_1", Zone: "corp", Level: core.TriageP0, Title: "P0 alert", Summary: "s1", CreatedAt: now},
		{ID: "inb_2", SignalID: "sig_2", Zone: "corp", Level: core.TriageP1, Title: "P1 alert", Summary: "s2", CreatedAt: now.Add(time.Second)},
		{ID: "inb_3", SignalID: "sig_3", Zone: "corp", Level: core.TriageP2, Title: "P2 info", Summary: "s3", CreatedAt: now.Add(2 * time.Second)},
		{ID: "inb_4", SignalID: "sig_4", Zone: "corp", Level: core.TriageP2, Title: "P2 info 2", Summary: "s4", CreatedAt: now.Add(3 * time.Second)},
	}
	for _, it := range seed {
		if inserted, err := st.InsertInboxItemIfNew(ctx, it); err != nil || !inserted {
			t.Fatalf("InsertInboxItemIfNew(%s) failed: inserted=%v err=%v", it.ID, inserted, err)
		}
	}

	// Batch dismiss selected IDs (including duplicates, whitespace, and non-existent ID).
	n, err := st.DismissInboxItems(ctx, []string{" inb_1 ", "inb_2", "inb_1", "", "inb_missing"})
	if err != nil {
		t.Fatalf("DismissInboxItems failed: %v", err)
	}
	if n != 2 {
		t.Fatalf("expected 2 dismissed, got %d", n)
	}

	// Re-dismissing the same IDs is idempotent and returns 0 newly dismissed.
	n, err = st.DismissInboxItems(ctx, []string{"inb_1", "inb_2"})
	if err != nil {
		t.Fatalf("second DismissInboxItems failed: %v", err)
	}
	if n != 0 {
		t.Fatalf("expected 0 newly dismissed on repeat, got %d", n)
	}

	// Remaining visible items should be inb_3 and inb_4.
	remaining, err := st.ListInboxItems(ctx, 20)
	if err != nil {
		t.Fatalf("ListInboxItems failed: %v", err)
	}
	if len(remaining) != 2 {
		t.Fatalf("expected 2 remaining items, got %d", len(remaining))
	}

	// Dismiss all remaining items.
	n, err = st.DismissAllInboxItems(ctx)
	if err != nil {
		t.Fatalf("DismissAllInboxItems failed: %v", err)
	}
	if n != 2 {
		t.Fatalf("expected 2 dismissed by DismissAllInboxItems, got %d", n)
	}

	remaining, err = st.ListInboxItems(ctx, 20)
	if err != nil {
		t.Fatalf("ListInboxItems after dismiss all failed: %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("expected 0 remaining items, got %d", len(remaining))
	}

	// Subsequent poll with same signal_id must not re-insert ignored items.
	inserted, err := st.InsertInboxItemIfNew(ctx, seed[0])
	if err != nil {
		t.Fatalf("re-insert check failed: %v", err)
	}
	if inserted {
		t.Fatalf("expected previously ignored signal_id not to be re-inserted")
	}
}
