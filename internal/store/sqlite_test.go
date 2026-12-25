package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func TestSQLiteSessionsAndFTS5Recall(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "axon.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open sqlite failed: %v", err)
	}
	defer st.Close()

	sess := core.Session{
		ID:     "sess_sql1",
		Title:  "Order callback timeout",
		Status: core.SessionIdle,
		Zone:   "default",
		ActiveWorker: core.WorkerBinding{
			AdapterName:     "deepseek",
			NativeSessionID: "dsh_123",
		},
		FeishuBinding: &core.FeishuBinding{
			ChatID:        "oc_abc",
			RootMessageID: "om_root",
		},
	}
	if err := st.CreateSession(ctx, sess); err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	got, err := st.GetSession(ctx, "sess_sql1")
	if err != nil {
		t.Fatalf("GetSession failed: %v", err)
	}
	if got.ActiveWorker.NativeSessionID != "dsh_123" || got.FeishuBinding == nil || got.FeishuBinding.RootMessageID != "om_root" {
		t.Fatalf("unexpected session roundtrip: %+v", got)
	}

	got.ActiveWorker.AdapterName = "codex"
	got.Status = core.SessionRunning
	if err := st.UpdateSession(ctx, got); err != nil {
		t.Fatalf("UpdateSession failed: %v", err)
	}

	list, err := st.ListSessions(ctx, 10)
	if err != nil || len(list) != 1 || list[0].ActiveWorker.AdapterName != "codex" {
		t.Fatalf("unexpected list: %+v, err=%v", list, err)
	}

	if err := st.UpsertSummary(ctx, "sess_sql1", "Order callback timeout", "default", "Fixed mutex deadlock in payment retry lock"); err != nil {
		t.Fatalf("UpsertSummary failed: %v", err)
	}
	hits, err := st.SearchSummaries(ctx, "deadlock", 5)
	if err != nil || len(hits) != 1 || hits[0].SessionID != "sess_sql1" {
		t.Fatalf("unexpected FTS5 hits: %+v, err=%v", hits, err)
	}

	// CJK / LIKE fallback search + batch lookup + DeleteSession
	if err := st.UpsertSummary(ctx, "ext:codex:abc", "飞书机器人白名单排查", "default", "排查飞书群聊拉取失败的问题"); err != nil {
		t.Fatalf("UpsertSummary ext failed: %v", err)
	}
	cjkHits, err := st.SearchSummaries(ctx, "白名单", 5)
	if err != nil || len(cjkHits) != 1 || cjkHits[0].SessionID != "ext:codex:abc" {
		t.Fatalf("unexpected CJK hits: %+v, err=%v", cjkHits, err)
	}
	batch, err := st.GetSummariesByIDs(ctx, []string{"sess_sql1", "ext:codex:abc"})
	if err != nil || len(batch) != 2 {
		t.Fatalf("unexpected GetSummariesByIDs: %+v, err=%v", batch, err)
	}
	if err := st.DeleteSession(ctx, "sess_sql1"); err != nil {
		t.Fatalf("DeleteSession failed: %v", err)
	}
	if _, err := st.GetSession(ctx, "sess_sql1"); err == nil {
		t.Fatalf("expected ErrNotFound after DeleteSession")
	}

	// Project CRUD + AssignSessionProject + safe DeleteProject (moves sessions to scratch)
	proj := core.Project{
		ID:            "proj_axon",
		Name:          "Axon",
		Description:   "Personal Super Agent",
		RepoPath:      "/home/u/projects/axon",
		DefaultWorker: "pi",
		Instructions:  "Always run make verify remotely.",
	}
	if err := st.CreateProject(ctx, proj); err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}
	sess2 := core.Session{
		ID:           "sess_sql2",
		ProjectID:    proj.ID,
		Title:        "Add projects",
		Status:       core.SessionIdle,
		Zone:         "default",
		ActiveWorker: core.WorkerBinding{AdapterName: "pi"},
	}
	if err := st.CreateSession(ctx, sess2); err != nil {
		t.Fatalf("CreateSession in project failed: %v", err)
	}
	projs, err := st.ListProjects(ctx)
	if err != nil || len(projs) != 1 || projs[0].SessionCount != 1 {
		t.Fatalf("unexpected ListProjects: %+v err=%v", projs, err)
	}
	if err := st.DeleteProject(ctx, proj.ID); err != nil {
		t.Fatalf("DeleteProject failed: %v", err)
	}
	moved, err := st.GetSession(ctx, "sess_sql2")
	if err != nil || moved.ProjectID != "" {
		t.Fatalf("expected child session moved to scratch on DeleteProject, got %+v err=%v", moved, err)
	}
}

func TestDualPoolAndListAdoptedExternalKeys(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "dual.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open sqlite failed: %v", err)
	}
	defer st.Close()

	if st.readDB == nil || st.readDB == st.db {
		t.Fatalf("expected separate readDB pool for file-backed sqlite")
	}

	if err := st.CreateSession(ctx, core.Session{
		ID:          "sess_ext_1",
		ExternalKey: "codex:/tmp/1.jsonl",
		Title:       "Ext 1",
		Status:      core.SessionIdle,
		ActiveWorker: core.WorkerBinding{
			AdapterName:     "codex",
			NativeSessionID: "native_1",
		},
	}); err != nil {
		t.Fatalf("CreateSession 1: %v", err)
	}
	if err := st.CreateSession(ctx, core.Session{
		ID:     "sess_ext_2",
		Title:  "Ext 2",
		Status: core.SessionIdle,
		ActiveWorker: core.WorkerBinding{
			AdapterName:     "claude",
			NativeSessionID: "native_2",
		},
	}); err != nil {
		t.Fatalf("CreateSession 2: %v", err)
	}

	extKeys, nativeIDs, err := st.ListAdoptedExternalKeys(ctx)
	if err != nil {
		t.Fatalf("ListAdoptedExternalKeys: %v", err)
	}
	if !extKeys["codex:/tmp/1.jsonl"] || len(extKeys) != 1 {
		t.Fatalf("unexpected extKeys: %+v", extKeys)
	}
	if !nativeIDs["native_1"] || !nativeIDs["native_2"] || len(nativeIDs) != 2 {
		t.Fatalf("unexpected nativeIDs: %+v", nativeIDs)
	}

	// Verify rolled-over Super native session IDs are also reported in nativeIDs
	// so cloud external session scans never re-import prior Super generations.
	if _, err := st.CommitSuperRolloverTx(ctx, core.SuperRolloverSnapshot{
		SessionID:           "sess_ext_1",
		Zone:                "default",
		Generation:          1,
		Trigger:             "context_limit",
		PrevNativeSessionID: "super_prev_native_1",
		Status:              "active",
	}); err != nil {
		t.Fatalf("CommitSuperRolloverTx: %v", err)
	}
	_, nativeIDsAfterRollover, err := st.ListAdoptedExternalKeys(ctx)
	if err != nil {
		t.Fatalf("ListAdoptedExternalKeys after rollover: %v", err)
	}
	if !nativeIDsAfterRollover["super_prev_native_1"] {
		t.Fatalf("expected rolled-over prev_native_session_id in nativeIDs, got %+v", nativeIDsAfterRollover)
	}

	// Verify :memory: uses shared single pool safely.
	memSt, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open :memory: failed: %v", err)
	}
	defer memSt.Close()
	if memSt.readDB != memSt.db {
		t.Fatalf("expected :memory: to share db and readDB")
	}
	if err := memSt.CreateSession(ctx, core.Session{ID: "mem_1", Title: "Mem", Status: core.SessionIdle}); err != nil {
		t.Fatalf("mem CreateSession: %v", err)
	}
	if got, err := memSt.GetSession(ctx, "mem_1"); err != nil || got.ID != "mem_1" {
		t.Fatalf("mem GetSession: got=%+v err=%v", got, err)
	}
}

func TestListSessionsWindow(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "window.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	items := []core.Session{
		{ID: "s_old_pinned", Title: "Old Pinned", Status: core.SessionIdle, Pinned: true, CreatedAt: base, UpdatedAt: base},
		{ID: "s_old_running", Title: "Old Running", Status: core.SessionRunning, CreatedAt: base, UpdatedAt: base.Add(time.Minute)},
		{ID: "s_old_super", Title: "Old Super", Status: core.SessionIdle, IsSuper: true, CreatedAt: base, UpdatedAt: base.Add(2 * time.Minute)},
		{ID: "s_old_include", Title: "Old Included", Status: core.SessionIdle, CreatedAt: base, UpdatedAt: base.Add(3 * time.Minute)},
		{ID: "s_old_drop", Title: "Old Dropped", Status: core.SessionIdle, CreatedAt: base, UpdatedAt: base.Add(4 * time.Minute)},
		{ID: "s_new_1", Title: "New 1", Status: core.SessionIdle, CreatedAt: base, UpdatedAt: base.Add(5 * time.Minute)},
		{ID: "s_new_2", Title: "New 2", Status: core.SessionIdle, CreatedAt: base, UpdatedAt: base.Add(6 * time.Minute)},
	}
	for _, s := range items {
		if err := st.CreateSession(ctx, s); err != nil {
			t.Fatalf("CreateSession(%s): %v", s.ID, err)
		}
	}

	got, total, err := st.ListSessionsWindow(ctx, 2, "s_old_include")
	if err != nil {
		t.Fatalf("ListSessionsWindow failed: %v", err)
	}
	if total != len(items) {
		t.Fatalf("expected total=%d, got %d", len(items), total)
	}
	seen := map[string]bool{}
	for _, s := range got {
		seen[s.ID] = true
	}
	for _, want := range []string{"s_new_2", "s_new_1", "s_old_pinned", "s_old_running", "s_old_super", "s_old_include"} {
		if !seen[want] {
			t.Fatalf("expected session %q in window, got %+v", want, seen)
		}
	}
	if seen["s_old_drop"] {
		t.Fatalf("did not expect s_old_drop in limited window")
	}
	if got[0].ID != "s_new_2" || got[1].ID != "s_new_1" {
		t.Fatalf("expected descending updated_at order, got %s, %s", got[0].ID, got[1].ID)
	}
}

func TestListSessionsWindowIncludesAncestors(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "window_ancestors.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	items := []core.Session{
		{ID: "gp_old", Title: "Grandparent", Status: core.SessionIdle, CreatedAt: base, UpdatedAt: base},
		{ID: "p_old", ParentSessionID: "gp_old", Title: "Parent", Status: core.SessionIdle, CreatedAt: base, UpdatedAt: base.Add(time.Minute)},
		{ID: "unrelated_old", Title: "Unrelated Old", Status: core.SessionIdle, CreatedAt: base, UpdatedAt: base.Add(2 * time.Minute)},
		{ID: "cyc_a", ParentSessionID: "cyc_b", Title: "Cycle A", Status: core.SessionIdle, CreatedAt: base, UpdatedAt: base.Add(3 * time.Minute)},
		{ID: "cyc_b", ParentSessionID: "cyc_a", Title: "Cycle B", Status: core.SessionIdle, CreatedAt: base, UpdatedAt: base.Add(4 * time.Minute)},
		{ID: "orphan_new", ParentSessionID: "missing_parent", Title: "Orphan Child", Status: core.SessionIdle, CreatedAt: base, UpdatedAt: base.Add(5 * time.Minute)},
		{ID: "child_new", ParentSessionID: "p_old", Title: "Newest Child", Status: core.SessionIdle, CreatedAt: base, UpdatedAt: base.Add(6 * time.Minute)},
	}
	for _, s := range items {
		if err := st.CreateSession(ctx, s); err != nil {
			t.Fatalf("CreateSession(%s): %v", s.ID, err)
		}
	}

	got, total, err := st.ListSessionsWindow(ctx, 2, "cyc_a")
	if err != nil {
		t.Fatalf("ListSessionsWindow failed: %v", err)
	}
	if total != len(items) {
		t.Fatalf("expected total=%d, got %d", len(items), total)
	}
	seen := map[string]bool{}
	for _, s := range got {
		seen[s.ID] = true
	}
	for _, want := range []string{"child_new", "orphan_new", "p_old", "gp_old", "cyc_a", "cyc_b"} {
		if !seen[want] {
			t.Fatalf("expected session %q in ancestor-inclusive window, got %+v", want, seen)
		}
	}
	if seen["unrelated_old"] {
		t.Fatalf("did not expect unrelated_old in limited window")
	}
}

func TestUpdateSessionPreservingTimesAndAssignProjectPreservesUpdatedAt(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "preserve_times.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	if err := st.CreateProject(ctx, core.Project{ID: "proj_1", Name: "Demo"}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	origCreated := time.Date(2026, 12, 10, 8, 0, 0, 123000000, time.UTC)
	origUpdated := time.Date(2026, 12, 10, 9, 30, 0, 456000000, time.UTC)
	sess := core.Session{
		ID:          "sess_ext_1",
		ExternalKey: "codex:abc",
		Title:       "Historical Session",
		Status:      core.SessionIdle,
		CreatedAt:   origCreated,
		UpdatedAt:   origUpdated,
	}
	if err := st.CreateSession(ctx, sess); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// AssignSessionProject must NOT bump updated_at to now.
	if err := st.AssignSessionProject(ctx, sess.ID, "proj_1"); err != nil {
		t.Fatalf("AssignSessionProject: %v", err)
	}
	got, err := st.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.ProjectID != "proj_1" || !got.UpdatedAt.Equal(origUpdated) {
		t.Fatalf("AssignSessionProject altered updated_at: got project=%q updated=%v want=%v", got.ProjectID, got.UpdatedAt, origUpdated)
	}

	// UpdateSessionPreservingTimes must persist caller-provided created_at & updated_at verbatim.
	newCreated := time.Date(2026, 12, 9, 7, 0, 0, 0, time.UTC)
	newUpdated := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	got.Title = "Updated Historical Session"
	got.CreatedAt = newCreated
	got.UpdatedAt = newUpdated
	if err := st.UpdateSessionPreservingTimes(ctx, got); err != nil {
		t.Fatalf("UpdateSessionPreservingTimes: %v", err)
	}
	got2, err := st.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetSession after preserve update: %v", err)
	}
	if got2.Title != "Updated Historical Session" || !got2.CreatedAt.Equal(newCreated) || !got2.UpdatedAt.Equal(newUpdated) {
		t.Fatalf("UpdateSessionPreservingTimes mismatch: got=%+v", got2)
	}

	// RepairSessionTimestampsIfUnchanged: rejects stale expectedUpdatedAt, succeeds on match, skips running.
	repairedAt := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	changed, err := st.RepairSessionTimestampsIfUnchanged(ctx, sess.ID, origUpdated, newCreated, repairedAt)
	if err != nil || changed {
		t.Fatalf("expected CAS reject on stale expectedUpdatedAt, got changed=%v err=%v", changed, err)
	}
	changed, err = st.RepairSessionTimestampsIfUnchanged(ctx, sess.ID, newUpdated, newCreated, repairedAt)
	if err != nil || !changed {
		t.Fatalf("expected CAS repair success, got changed=%v err=%v", changed, err)
	}
	got3, _ := st.GetSession(ctx, sess.ID)
	if !got3.UpdatedAt.Equal(repairedAt) {
		t.Fatalf("expected repaired updated_at=%v, got %v", repairedAt, got3.UpdatedAt)
	}

	// Running session must never be touched by RepairSessionTimestampsIfUnchanged.
	runningSess := core.Session{
		ID:          "sess_ext_running",
		ExternalKey: "codex:run",
		Title:       "Running Session",
		Status:      core.SessionRunning,
		CreatedAt:   origCreated,
		UpdatedAt:   newUpdated,
	}
	if err := st.CreateSession(ctx, runningSess); err != nil {
		t.Fatalf("CreateSession running: %v", err)
	}
	changed, err = st.RepairSessionTimestampsIfUnchanged(ctx, runningSess.ID, newUpdated, newCreated, repairedAt)
	if err != nil || changed {
		t.Fatalf("running session must not be repaired, got changed=%v err=%v", changed, err)
	}
}
