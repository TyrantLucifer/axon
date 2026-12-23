package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func TestCountActiveDelegationsByParentAndCancelDelegation(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	seed := []core.DelegationTask{
		{ID: "dlg_pending", ParentSessionID: "sess_p1", ChildSessionID: "sess_c1", Worker: "codex", Task: "t1", Status: "pending", CreatedAt: now},
		{ID: "dlg_dispatching", ParentSessionID: "sess_p1", ChildSessionID: "sess_c2", Worker: "codex", Task: "t2", Status: "dispatching", CreatedAt: now},
		{ID: "dlg_running", ParentSessionID: "sess_p1", ChildSessionID: "sess_c3", Worker: "codex", Task: "t3", Status: "running", CreatedAt: now},
		{ID: "dlg_deferred", ParentSessionID: "sess_p1", ChildSessionID: "sess_c4", Worker: "codex", Task: "t4", Status: "deferred", CreatedAt: now},
		{ID: "dlg_retry", ParentSessionID: "sess_p1", ChildSessionID: "sess_c5", Worker: "codex", Task: "t5", Status: "retry_wait", CreatedAt: now},
		{ID: "dlg_done", ParentSessionID: "sess_p1", ChildSessionID: "sess_c6", Worker: "codex", Task: "t6", Status: "completed", ResultSummary: "ok", CreatedAt: now},
		{ID: "dlg_failed", ParentSessionID: "sess_p1", ChildSessionID: "sess_c7", Worker: "codex", Task: "t7", Status: "failed", Error: "boom", CreatedAt: now},
		{ID: "dlg_other_parent", ParentSessionID: "sess_p2", ChildSessionID: "sess_c8", Worker: "codex", Task: "t8", Status: "running", CreatedAt: now},
	}
	for _, d := range seed {
		if err := st.CreateDelegation(ctx, d); err != nil {
			t.Fatalf("CreateDelegation %s: %v", d.ID, err)
		}
	}

	cnt, err := st.CountActiveDelegationsByParent(ctx, "sess_p1")
	if err != nil {
		t.Fatalf("CountActiveDelegationsByParent: %v", err)
	}
	if cnt != 5 {
		t.Fatalf("expected 5 active delegations for sess_p1, got %d", cnt)
	}

	// Cancel every non-terminal status cleanly.
	for _, id := range []string{"dlg_pending", "dlg_dispatching", "dlg_running", "dlg_deferred", "dlg_retry"} {
		ok, err := st.CancelDelegation(ctx, id, "parent stopped")
		if err != nil || !ok {
			t.Fatalf("CancelDelegation(%s): ok=%v err=%v", id, ok, err)
		}
		got, err := st.GetDelegationByID(ctx, id)
		if err != nil {
			t.Fatalf("GetDelegationByID(%s): %v", id, err)
		}
		if got.Status != "cancelled" || got.Error != "parent stopped" || got.CompletedAt == nil {
			t.Fatalf("unexpected cancelled delegation state for %s: %+v", id, got)
		}
	}

	// Active count should now be 0.
	cntAfter, err := st.CountActiveDelegationsByParent(ctx, "sess_p1")
	if err != nil || cntAfter != 0 {
		t.Fatalf("expected 0 active delegations after cancel, got %d err=%v", cntAfter, err)
	}

	// Terminal delegations (completed / failed) MUST NOT be overwritten by CancelDelegation.
	for _, id := range []string{"dlg_done", "dlg_failed"} {
		ok, err := st.CancelDelegation(ctx, id, "late cancel")
		if err != nil {
			t.Fatalf("CancelDelegation(%s) err=%v", id, err)
		}
		if ok {
			t.Fatalf("expected CancelDelegation(%s) to return false on terminal status", id)
		}
	}
	doneGot, _ := st.GetDelegationByID(ctx, "dlg_done")
	if doneGot.Status != "completed" || doneGot.ResultSummary != "ok" {
		t.Fatalf("completed delegation was mutated: %+v", doneGot)
	}
	failGot, _ := st.GetDelegationByID(ctx, "dlg_failed")
	if failGot.Status != "failed" || failGot.Error != "boom" {
		t.Fatalf("failed delegation was mutated: %+v", failGot)
	}
}
