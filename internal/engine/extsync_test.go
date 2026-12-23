package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/surface"
	"github.com/TyrantLucifer/axon/internal/worker/importer"
	"github.com/TyrantLucifer/axon/internal/worker/mock"
)

func TestExternalUploadAndAdoptPreservesRealTimestamps(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir:     dataDir,
		DefaultZone: "default",
		Store:       st,
		Bus:         core.NewEventBus(),
		Router:      core.NewRouter("mock", "mock"),
		Importers:   importer.NewRegistry(importer.SourceRoots{ImportedDir: filepath.Join(dataDir, "imported")}),
	})
	defer mgr.Close()
	mgr.RegisterWorker(mock.New())

	proj, err := mgr.CreateProject(ctx, core.Project{Name: "AcmeService", RepoPath: "/tmp/acme-service"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// Simulate an active cloud session created right now.
	activeSess, err := mgr.CreateSession(ctx, "Live Cloud Session", "", "mock")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Upload an old Codex session from 9 days ago WITHOUT ModTimeUnix (e.g., legacy/web client)
	// with autoAdopt=true and targetProjectID set.
	oldStart := time.Date(2026, 12, 12, 2, 45, 3, 506000000, time.UTC)
	oldEnd := time.Date(2026, 12, 12, 2, 45, 6, 179000000, time.UTC)
	codexV1 := strings.Join([]string{
		`{"timestamp":"` + oldStart.Format(time.RFC3339Nano) + `","type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"历史问题：uid 全局唯一吗？"}]}}`,
		`{"timestamp":"` + oldEnd.Format(time.RFC3339Nano) + `","type":"response_item","payload":{"role":"assistant","content":[{"type":"output_text","text":"是的，全局唯一。"}]}}`,
	}, "\n") + "\n"

	fileName := "rollout-2026-12-12T10-45-00-01a26823-b42d-7f53-8a32-47872723bdd0.jsonl"
	upRes, err := mgr.UploadExternalSessions(ctx, "macbook", "codex", []surface.UploadedExternalFile{
		{FileName: fileName, Data: []byte(codexV1)},
	}, true, proj.ID)
	if err != nil {
		t.Fatalf("UploadExternalSessions failed: %v", err)
	}
	if len(upRes.Adopted) != 1 {
		t.Fatalf("expected 1 adopted session, got %+v", upRes)
	}
	adopted := upRes.Adopted[0]
	if adopted.ProjectID != proj.ID {
		t.Fatalf("expected project %q, got %q", proj.ID, adopted.ProjectID)
	}
	if !adopted.CreatedAt.Equal(oldStart) || !adopted.UpdatedAt.Equal(oldEnd) {
		t.Fatalf("adopted session used upload time instead of conversation time: created=%v updated=%v want=[%v, %v]",
			adopted.CreatedAt, adopted.UpdatedAt, oldStart, oldEnd)
	}

	// External history file mtime on disk must also reflect oldEnd (even without ModTimeUnix).
	destPath := filepath.Join(dataDir, "imported", "macbook", "codex", fileName)
	fi, err := os.Stat(destPath)
	if err != nil {
		t.Fatalf("stat uploaded file: %v", err)
	}
	if fi.ModTime().UTC().Sub(oldEnd).Abs() > time.Second {
		t.Fatalf("expected uploaded file mtime ~%v, got %v", oldEnd, fi.ModTime().UTC())
	}

	// Sidebar ordering: live cloud session MUST stay above the newly uploaded historical session!
	listed, err := mgr.ListSessions(ctx)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(listed) < 2 || listed[0].ID != activeSess.ID {
		t.Fatalf("historical upload pushed live session down! order=%v (want %s first)", []string{listed[0].ID, listed[1].ID}, activeSess.ID)
	}

	// Re-uploading the exact same historical session (incremental refresh) must NOT bump updated_at to now.
	upRes2, err := mgr.UploadExternalSessions(ctx, "macbook", "codex", []surface.UploadedExternalFile{
		{FileName: fileName, Data: []byte(codexV1)},
	}, true, proj.ID)
	if err != nil {
		t.Fatalf("second UploadExternalSessions failed: %v", err)
	}
	if len(upRes2.Adopted) != 1 || !upRes2.Adopted[0].UpdatedAt.Equal(oldEnd) {
		t.Fatalf("re-sync bumped updated_at: got %+v want %v", upRes2.Adopted, oldEnd)
	}

	// When the remote session gets a genuinely newer turn, updated_at advances to that turn's time.
	newerRemoteEnd := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	codexV2 := codexV1 + `{"timestamp":"` + newerRemoteEnd.Format(time.RFC3339Nano) + `","type":"response_item","payload":{"role":"assistant","content":[{"type":"output_text","text":"补充说明。"}]}}` + "\n"
	upRes3, err := mgr.UploadExternalSessions(ctx, "macbook", "codex", []surface.UploadedExternalFile{
		{FileName: fileName, Data: []byte(codexV2)},
	}, false, "")
	if err != nil {
		t.Fatalf("third UploadExternalSessions failed: %v", err)
	}
	if len(upRes3.Adopted) != 1 || !upRes3.Adopted[0].UpdatedAt.Equal(newerRemoteEnd) || !upRes3.Adopted[0].CreatedAt.Equal(oldStart) {
		t.Fatalf("incremental update timestamps wrong: got created=%v updated=%v want=[%v, %v]",
			upRes3.Adopted[0].CreatedAt, upRes3.Adopted[0].UpdatedAt, oldStart, newerRemoteEnd)
	}

	// If the user has an even newer Axon-native follow-up turn in this adopted session,
	// re-syncing the remote file must preserve the newer Axon-native timestamp.
	nativeTurnTS := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	slot, err := mgr.getOrCreateSlot(adopted.ID)
	if err != nil {
		t.Fatalf("getOrCreateSlot: %v", err)
	}
	rawPayload, _ := json.Marshal(map[string]string{"text": "在云端继续追问"})
	if _, err := slot.log.Append(core.CanonicalEvent{
		SessionID:     adopted.ID,
		Type:          core.EventUserMessage,
		SourceSurface: "web",
		Timestamp:     nativeTurnTS,
		Payload:       rawPayload,
	}); err != nil {
		t.Fatalf("append native event: %v", err)
	}

	upRes4, err := mgr.UploadExternalSessions(ctx, "macbook", "codex", []surface.UploadedExternalFile{
		{FileName: fileName, Data: []byte(codexV2)},
	}, false, "")
	if err != nil {
		t.Fatalf("fourth UploadExternalSessions failed: %v", err)
	}
	if len(upRes4.Adopted) != 1 || !upRes4.Adopted[0].UpdatedAt.Equal(nativeTurnTS) {
		t.Fatalf("expected native follow-up timestamp %v preserved on re-sync, got %v", nativeTurnTS, upRes4.Adopted[0].UpdatedAt)
	}
}

func TestBackfillExternalSessionTimestamps(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir:     dataDir,
		DefaultZone: "default",
		Store:       st,
		Bus:         core.NewEventBus(),
		Router:      core.NewRouter("mock", "mock"),
	})
	defer mgr.Close()

	uploadNow := time.Date(2026, 12, 21, 9, 30, 57, 0, time.UTC)
	realFirst := time.Date(2026, 12, 12, 2, 45, 3, 0, time.UTC)
	realLast := time.Date(2026, 12, 12, 2, 45, 6, 0, time.UTC)

	// 1. Stale idle external session (wrongly stamped with uploadNow).
	if err := st.CreateSession(ctx, core.Session{
		ID:          "sess_ext_broken",
		ExternalKey: "codex:01a26823",
		Title:       "Broken Upload Time",
		Status:      core.SessionIdle,
		CreatedAt:   uploadNow,
		UpdatedAt:   uploadNow,
	}); err != nil {
		t.Fatal(err)
	}
	logBroken, err := core.OpenEventLog(filepath.Join(dataDir, "sessions", "sess_ext_broken", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = logBroken.AppendBatch([]core.CanonicalEvent{
		{SessionID: "sess_ext_broken", Type: core.EventUserMessage, SourceSurface: "imported:codex", Timestamp: realFirst, Payload: []byte(`{"text":"hi"}`)},
		{SessionID: "sess_ext_broken", Type: core.EventWorkerDelta, SourceSurface: "imported:codex", Timestamp: realLast, Payload: []byte(`{"delta":"hello"}`)},
	})
	_ = logBroken.Close()

	// 2. Running external session (must NOT be touched).
	if err := st.CreateSession(ctx, core.Session{
		ID:          "sess_ext_running",
		ExternalKey: "codex:running",
		Title:       "Running External",
		Status:      core.SessionRunning,
		CreatedAt:   uploadNow,
		UpdatedAt:   uploadNow,
	}); err != nil {
		t.Fatal(err)
	}
	logRun, _ := core.OpenEventLog(filepath.Join(dataDir, "sessions", "sess_ext_running", "events.jsonl"))
	_, _ = logRun.AppendBatch([]core.CanonicalEvent{
		{SessionID: "sess_ext_running", Type: core.EventUserMessage, SourceSurface: "imported:codex", Timestamp: realFirst, Payload: []byte(`{"text":"hi"}`)},
	})
	_ = logRun.Close()

	// 3. Normal native session (external_key == "", must NOT be touched).
	if err := st.CreateSession(ctx, core.Session{
		ID:        "sess_native",
		Title:     "Native Cloud Session",
		Status:    core.SessionIdle,
		CreatedAt: uploadNow,
		UpdatedAt: uploadNow,
	}); err != nil {
		t.Fatal(err)
	}
	logNative, _ := core.OpenEventLog(filepath.Join(dataDir, "sessions", "sess_native", "events.jsonl"))
	_, _ = logNative.AppendBatch([]core.CanonicalEvent{
		{SessionID: "sess_native", Type: core.EventUserMessage, SourceSurface: "web", Timestamp: realFirst, Payload: []byte(`{"text":"hi"}`)},
	})
	_ = logNative.Close()

	repaired := mgr.BackfillExternalSessionTimestamps(ctx)
	if repaired != 1 {
		t.Fatalf("expected 1 repaired session, got %d", repaired)
	}

	gotBroken, _ := st.GetSession(ctx, "sess_ext_broken")
	if !gotBroken.CreatedAt.Equal(realFirst) || !gotBroken.UpdatedAt.Equal(realLast) {
		t.Fatalf("broken session not repaired properly: created=%v updated=%v want=[%v, %v]",
			gotBroken.CreatedAt, gotBroken.UpdatedAt, realFirst, realLast)
	}
	gotRun, _ := st.GetSession(ctx, "sess_ext_running")
	if !gotRun.UpdatedAt.Equal(uploadNow) {
		t.Fatalf("running session should not have been repaired, got updated=%v", gotRun.UpdatedAt)
	}
	gotNative, _ := st.GetSession(ctx, "sess_native")
	if !gotNative.UpdatedAt.Equal(uploadNow) {
		t.Fatalf("native session should not have been repaired, got updated=%v", gotNative.UpdatedAt)
	}

	// Idempotent on second run.
	if second := mgr.BackfillExternalSessionTimestamps(ctx); second != 0 {
		t.Fatalf("expected 0 repairs on second idempotent run, got %d", second)
	}
}

func TestBackfillExternalSessionTimestampsDSHAndTrailingNonDisplayRecords(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	importedRoot := filepath.Join(dataDir, "imported")
	mgr := NewManager(Options{
		DataDir:     dataDir,
		DefaultZone: "default",
		Store:       st,
		Bus:         core.NewEventBus(),
		Router:      core.NewRouter("mock", "mock"),
		Importers:   importer.NewRegistry(importer.SourceRoots{ImportedDir: importedRoot}),
	})
	defer mgr.Close()
	mgr.RegisterWorker(mock.New())

	// Case A (P1-1): Legacy imported Codex session whose DB timestamps were stamped with upload time,
	// while events.jsonl and the raw imported file carry true timestamps from months earlier.
	legacyDir := filepath.Join(importedRoot, "macbook", "codex")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyStart := time.Date(2026, 8, 14, 6, 0, 53, 0, time.UTC)
	legacyEnd := time.Date(2026, 9, 9, 3, 35, 13, 0, time.UTC)
	legacyFile := filepath.Join(legacyDir, "rollout-2026-08-14T06-00-53-aaaa1111-bbbb-2222-cccc-333344445555.jsonl")
	legacyRaw := strings.Join([]string{
		`{"timestamp":"` + legacyStart.Format(time.RFC3339) + `","type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"查一下日志"}]}}`,
		`{"timestamp":"` + legacyEnd.Format(time.RFC3339) + `","type":"event_msg","payload":{"type":"turn_completed"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(legacyFile, []byte(legacyRaw), 0o644); err != nil {
		t.Fatal(err)
	}

	uploadTime := time.Date(2026, 12, 17, 15, 12, 55, 0, time.UTC)
	if err := st.CreateSession(ctx, core.Session{
		ID:          "sess_codex_legacy",
		ExternalKey: "codex:rollout-2026-08-14T06-00-53-aaaa1111-bbbb-2222-cccc-333344445555",
		Title:       "Legacy Codex",
		Status:      core.SessionIdle,
		CreatedAt:   uploadTime,
		UpdatedAt:   uploadTime,
	}); err != nil {
		t.Fatal(err)
	}
	legacyLog, err := core.OpenEventLog(filepath.Join(dataDir, "sessions", "sess_codex_legacy", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = legacyLog.AppendBatch([]core.CanonicalEvent{
		{SessionID: "sess_codex_legacy", Type: core.EventUserMessage, SourceSurface: "imported:codex", Timestamp: legacyStart, Payload: []byte(`{"text":"查一下日志"}`)},
	})
	_ = legacyLog.Close()

	// Case B (P1-2): Newly adopted Codex session with trailing non-display records > 1 min after
	// the last display message. Restart backfill must NOT roll back its accurate updated_at.
	msgTS := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	tailMetaTS := time.Date(2026, 12, 18, 10, 3, 30, 0, time.UTC)
	codexRaw := strings.Join([]string{
		`{"timestamp":"` + msgTS.Format(time.RFC3339) + `","type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"执行长工具任务"}]}}`,
		`{"timestamp":"` + tailMetaTS.Format(time.RFC3339) + `","type":"event_msg","payload":{"type":"turn_completed"}}`,
	}, "\n") + "\n"
	upRes, err := mgr.UploadExternalSessions(ctx, "macbook", "codex", []surface.UploadedExternalFile{
		{FileName: "rollout-2026-12-18T18-00-00-11111111-2222-3333-4444-555555555555.jsonl", Data: []byte(codexRaw)},
	}, true, "")
	if err != nil || len(upRes.Adopted) != 1 {
		t.Fatalf("UploadExternalSessions failed: %+v err=%v", upRes, err)
	}
	adoptedID := upRes.Adopted[0].ID
	if !upRes.Adopted[0].UpdatedAt.Equal(tailMetaTS) {
		t.Fatalf("expected adopted updated_at=%v (including trailing non-display record), got %v", tailMetaTS, upRes.Adopted[0].UpdatedAt)
	}

	repaired := mgr.BackfillExternalSessionTimestamps(ctx)
	if repaired != 1 {
		t.Fatalf("expected exactly 1 repaired session (legacy Codex), got %d", repaired)
	}

	gotLegacy, _ := st.GetSession(ctx, "sess_codex_legacy")
	if !gotLegacy.CreatedAt.Equal(legacyStart) || !gotLegacy.UpdatedAt.Equal(legacyEnd) {
		t.Fatalf("legacy Codex not repaired from raw file: created=%v updated=%v want=[%v, %v]",
			gotLegacy.CreatedAt, gotLegacy.UpdatedAt, legacyStart, legacyEnd)
	}

	gotCodex, _ := st.GetSession(ctx, adoptedID)
	if !gotCodex.UpdatedAt.Equal(tailMetaTS) {
		t.Fatalf("backfill rolled back valid updated_at with trailing non-display records: got %v want %v",
			gotCodex.UpdatedAt, tailMetaTS)
	}

	// Second run must be completely idempotent (0 repairs).
	if second := mgr.BackfillExternalSessionTimestamps(ctx); second != 0 {
		t.Fatalf("expected 0 repairs on second run, got %d", second)
	}
}
