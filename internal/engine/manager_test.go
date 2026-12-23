package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/surface"
	"github.com/TyrantLucifer/axon/internal/worker"
	"github.com/TyrantLucifer/axon/internal/worker/importer"
	"github.com/TyrantLucifer/axon/internal/worker/mock"
)

type namedMock struct {
	*mock.Adapter
	name string
}

func (n *namedMock) Name() string { return n.name }

func TestManagerLifecycleAndCrossWorkerSwitch(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	st, err := store.Open(filepath.Join(dataDir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	bus := core.NewEventBus()
	router := core.NewRouter("mock-a", "mock-a")
	mgr := NewManager(Options{
		DataDir:     dataDir,
		DefaultZone: "default",
		Store:       st,
		Bus:         bus,
		Router:      router,
	})
	defer mgr.Close()

	var a worker.WorkerAdapter = &namedMock{Adapter: mock.New(), name: "mock-a"}
	var b worker.WorkerAdapter = &namedMock{Adapter: mock.New(), name: "mock-b"}
	mgr.RegisterWorker(a)
	mgr.RegisterWorker(b)

	sess, err := mgr.CreateSession(ctx, "Test cross-surface flow", "", "")
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	subCh, cancel := bus.Subscribe(sess.ID, 32)
	defer cancel()

	// Step 1: start on Feishu surface with mock-a.
	if err := mgr.SendPrompt(ctx, sess.ID, "feishu", "investigate bug"); err != nil {
		t.Fatalf("SendPrompt failed: %v", err)
	}

	waitForType := func(want core.EventType) core.CanonicalEvent {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case ev := <-subCh:
				if ev.Type == want {
					return ev
				}
			case <-deadline:
				t.Fatalf("timed out waiting for event %s", want)
			}
		}
	}

	waitForType(core.EventUserMessage)
	delta1 := waitForType(core.EventWorkerDelta)
	if delta1.Worker != "mock-a" {
		t.Fatalf("expected worker mock-a, got %q", delta1.Worker)
	}

	// Step 2: takeover from TUI and switch inline to mock-b.
	if err := mgr.SendPrompt(ctx, sess.ID, "tui", "/switch mock-b write fix"); err != nil {
		t.Fatalf("inline /switch failed: %v", err)
	}

	switched := waitForType(core.EventWorkerSwitched)
	if switched.Worker != "mock-b" {
		t.Fatalf("expected switched worker mock-b, got %q", switched.Worker)
	}
	delta2 := waitForType(core.EventWorkerDelta)
	if delta2.Worker != "mock-b" {
		t.Fatalf("expected second delta from mock-b, got %q", delta2.Worker)
	}

	// Step 3: verify full durable replay across restarts.
	replayed, err := mgr.ReplayEvents(ctx, sess.ID, 0)
	if err != nil {
		t.Fatalf("ReplayEvents failed: %v", err)
	}
	if len(replayed) < 5 {
		t.Fatalf("expected >=5 persisted events, got %d", len(replayed))
	}

	// Step 4: verify session summary hydration and deletion.
	listed, err := mgr.ListSessions(ctx)
	if err != nil || len(listed) != 1 || !strings.Contains(listed[0].Summary, "investigate bug") {
		t.Fatalf("expected hydrated summary in ListSessions, got %+v err=%v", listed, err)
	}
	if err := mgr.DeleteSession(ctx, sess.ID); err != nil {
		t.Fatalf("DeleteSession failed: %v", err)
	}
	listedAfter, err := mgr.ListSessions(ctx)
	if err != nil || len(listedAfter) != 0 {
		t.Fatalf("expected 0 sessions after delete, got %d err=%v", len(listedAfter), err)
	}
}

func TestListExternalSessionsEnrichedAndSearch(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	piDir := filepath.Join(dataDir, "pi_sessions")
	if err := os.MkdirAll(piDir, 0o755); err != nil {
		t.Fatalf("mkdir pi_sessions: %v", err)
	}
	f1 := filepath.Join(piDir, "2026-12-10T10-00-00-000Z_11111111-1111-1111-1111-111111111111.jsonl")
	f2 := filepath.Join(piDir, "2026-12-10T11-00-00-000Z_22222222-2222-2222-2222-222222222222.jsonl")
	_ = os.WriteFile(f1, []byte(`{"type":"message","message":{"role":"user","content":"排查飞书白名单超时问题"}}`+"\n"+
		`{"type":"message","message":{"role":"assistant","content":"已定位到环境变量代理导致 EOF"}}`+"\n"), 0o644)
	_ = os.WriteFile(f2, []byte(`{"type":"message","message":{"role":"user","content":"优化前端亮色主题样式"}}`+"\n"+
		`{"type":"message","message":{"role":"assistant","content":"已切换为 Warm Paper 浅色方案"}}`+"\n"), 0o644)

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
		Importers:   importer.NewRegistry(importer.SourceRoots{PiDir: piDir}),
	})
	defer mgr.Close()

	all, err := mgr.ListExternalSessions(ctx, 20, "")
	if err != nil || len(all) != 2 {
		t.Fatalf("expected 2 external sessions, got %+v err=%v", all, err)
	}
	if all[0].Title == "" || !strings.Contains(all[0].Title+all[1].Title, "飞书白名单") {
		t.Fatalf("expected real parsed titles, got %+v", all)
	}

	filtered, err := mgr.ListExternalSessions(ctx, 20, "白名单")
	if err != nil || len(filtered) != 1 || !strings.Contains(filtered[0].Summary, "代理") {
		t.Fatalf("expected 1 filtered match with summary, got %+v err=%v", filtered, err)
	}

	// Verify per-device filtering and source aggregation across cloud + imported remote host.
	macCodexDir := filepath.Join(dataDir, "imported", "macbook", "codex")
	_ = os.MkdirAll(macCodexDir, 0o755)
	_ = os.WriteFile(filepath.Join(macCodexDir, "rollout-2026-12-17T10-00-00-conv-mac-1.jsonl"),
		[]byte(`{"timestamp":"2026-12-17T10:00:00Z","type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"Mac桌面端测试会话"}]}}`+"\n"), 0o644)

	mgrWithImport := NewManager(Options{
		DataDir:     dataDir,
		DefaultZone: "default",
		Store:       st,
		Bus:         core.NewEventBus(),
		Router:      core.NewRouter("mock", "mock"),
		Importers: importer.NewRegistry(importer.SourceRoots{
			PiDir:       piDir,
			ImportedDir: filepath.Join(dataDir, "imported"),
		}),
	})
	defer mgrWithImport.Close()

	resAll, err := mgrWithImport.ListExternalSessionsFiltered(ctx, 1, 0, "", "", "")
	if err != nil {
		t.Fatalf("ListExternalSessionsFiltered all failed: %v", err)
	}
	if len(resAll.Sources) != 2 || resAll.Total != 3 {
		t.Fatalf("expected 2 device sources and total=3 even with limit=1, got sources=%+v total=%d", resAll.Sources, resAll.Total)
	}
	resUnlimited, err := mgrWithImport.ListExternalSessionsFiltered(ctx, 0, 0, "", "", "")
	if err != nil || len(resUnlimited.Sessions) != 3 {
		t.Fatalf("expected limit=0 to return all 3 sessions without truncation, got %d err=%v", len(resUnlimited.Sessions), err)
	}
	resMacCodex, err := mgrWithImport.ListExternalSessionsFiltered(ctx, 20, 0, "", "codex", "macbook")
	if err != nil || len(resMacCodex.Sessions) != 1 || resMacCodex.Sessions[0].SourceHost != "macbook" {
		t.Fatalf("expected 1 macbook codex session, got %+v err=%v", resMacCodex, err)
	}
}

func TestProjectsPrecisionMatchingAndContextImport(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	repoA := filepath.Join(dataDir, "repo-alpha")
	repoB := filepath.Join(dataDir, "repo-beta")
	_ = os.MkdirAll(repoA, 0o755)
	_ = os.MkdirAll(repoB, 0o755)
	_ = os.WriteFile(filepath.Join(repoA, "AGENTS.md"), []byte("# Alpha Rules\nAlways write tests."), 0o644)

	piDir := filepath.Join(dataDir, "pi_sessions")
	_ = os.MkdirAll(piDir, 0o755)
	fA := filepath.Join(piDir, "2026-12-12T10-00-00-000Z_aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa.jsonl")
	fB := filepath.Join(piDir, "2026-12-12T10-01-00-000Z_bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb.jsonl")
	_ = os.WriteFile(fA, []byte(`{"type":"session","cwd":"`+repoA+`"}`+"\n"+`{"type":"message","message":{"role":"user","content":"fix alpha"}}`+"\n"), 0o644)
	_ = os.WriteFile(fB, []byte(`{"type":"session","cwd":"`+repoB+`"}`+"\n"+`{"type":"message","message":{"role":"user","content":"fix beta"}}`+"\n"), 0o644)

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
		Importers:   importer.NewRegistry(importer.SourceRoots{PiDir: piDir}),
	})
	defer mgr.Close()
	mgr.RegisterWorker(mock.New())

	proj, err := mgr.CreateProject(ctx, core.Project{
		Name:          "Alpha",
		RepoPath:      repoA,
		DefaultWorker: "mock",
		Instructions:  "Use Go 1.23.",
	})
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}

	draft, err := mgr.ImportProjectContext(ctx, proj.ID)
	if err != nil || len(draft.Sources) != 1 || !strings.Contains(draft.Content, "Alpha Rules") {
		t.Fatalf("unexpected ImportProjectContext: %+v err=%v", draft, err)
	}

	// Adopted session from repoA matches Alpha; repoB stays in scratch ("").
	sA, err := mgr.AdoptExternalSession(ctx, "pi", "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", fA)
	if err != nil || sA.ProjectID != proj.ID {
		t.Fatalf("expected repoA session matched to %q, got %+v err=%v", proj.ID, sA, err)
	}
	sB, err := mgr.AdoptExternalSession(ctx, "pi", "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", fB)
	if err != nil || sB.ProjectID != "" {
		t.Fatalf("expected unregistered repoB session in scratch, got %+v err=%v", sB, err)
	}

	// Reassign scratch session sB into Alpha via drag/move API.
	moved, err := mgr.AssignSessionProject(ctx, sB.ID, proj.ID)
	if err != nil || moved.ProjectID != proj.ID {
		t.Fatalf("AssignSessionProject failed: %+v err=%v", moved, err)
	}

	// Fuzzy project name search ("ralpha" -> "repo-alpha" / "Alpha") & batch adopt.
	fuzzyHits, err := mgr.ListExternalSessions(ctx, 20, "ralpha")
	if err != nil || len(fuzzyHits) != 1 || fuzzyHits[0].MatchedProjectID != proj.ID {
		t.Fatalf("expected fuzzy project match for 'ralpha', got %+v err=%v", fuzzyHits, err)
	}
	batchRes, err := mgr.AdoptExternalSessionsBatch(ctx, []surface.AdoptExternalItem{
		{AdapterName: "pi", ExternalID: "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", SourcePath: fB},
	}, proj.ID)
	if err != nil || len(batchRes.Adopted) != 1 || batchRes.Adopted[0].ProjectID != proj.ID {
		t.Fatalf("expected batch adopt into target project %q, got %+v err=%v", proj.ID, batchRes, err)
	}
}

type slowMockAdapter struct {
	started chan string
	release chan struct{}
	cancelC chan struct{}
}

func (a *slowMockAdapter) Name() string { return "slow" }
func (a *slowMockAdapter) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{AllowBackground: true}
}
func (a *slowMockAdapter) Start(_ context.Context, req worker.StartWorkerReq) (worker.WorkerHandle, error) {
	return &slowMockHandle{
		sessionID: req.SessionID,
		started:   a.started,
		release:   a.release,
		cancelC:   a.cancelC,
		events:    make(chan core.CanonicalEvent, 32),
	}, nil
}

type slowMockHandle struct {
	sessionID string
	started   chan string
	release   chan struct{}
	cancelC   chan struct{}
	events    chan core.CanonicalEvent
}

func (h *slowMockHandle) Prompt(_ context.Context, input worker.PromptInput) error {
	go func() {
		h.started <- input.Text
		select {
		case <-h.release:
			h.events <- core.CanonicalEvent{Type: core.EventWorkerDelta, Payload: []byte(`{"delta":"done:` + input.Text + `"}`)}
			h.events <- core.CanonicalEvent{Type: core.EventSystemNotice, Payload: []byte(`{"message":"turn completed"}`)}
		case <-h.cancelC:
			h.events <- core.CanonicalEvent{Type: core.EventSystemNotice, Payload: []byte(`{"message":"turn interrupted"}`)}
		}
	}()
	return nil
}
func (h *slowMockHandle) RespondApproval(_ context.Context, _ string, _ core.ApprovalDecision) error {
	return nil
}
func (h *slowMockHandle) Cancel(_ context.Context) error {
	select {
	case h.cancelC <- struct{}{}:
	default:
	}
	return nil
}
func (h *slowMockHandle) NativeSessionID() string            { return "slow_1" }
func (h *slowMockHandle) Events() <-chan core.CanonicalEvent { return h.events }
func (h *slowMockHandle) Close() error                       { close(h.events); return nil }

func TestManagerQueueAndInterrupt(t *testing.T) {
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
		Router:      core.NewRouter("slow", "slow"),
	})
	defer mgr.Close()

	slow := &slowMockAdapter{
		started: make(chan string, 4),
		release: make(chan struct{}, 4),
		cancelC: make(chan struct{}, 4),
	}
	mgr.RegisterWorker(slow)

	sess, err := mgr.CreateSession(ctx, "Queue test", "", "slow")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// 1. Start first prompt -> running=true
	queued, err := mgr.SendPromptWithMode(ctx, sess.ID, "web", "first", "auto")
	if err != nil || queued {
		t.Fatalf("expected immediate first run, queued=%v err=%v", queued, err)
	}
	if got := <-slow.started; got != "first" {
		t.Fatalf("expected first, got %q", got)
	}
	rt := mgr.GetSessionRuntime(ctx, sess.ID)
	if !rt.Running || len(rt.Queue) != 0 {
		t.Fatalf("expected running with empty queue, got %+v", rt)
	}

	// 2. Enqueue second prompt while first is running
	queued, err = mgr.SendPromptWithMode(ctx, sess.ID, "web", "second", "queue")
	if err != nil || !queued {
		t.Fatalf("expected second prompt queued, queued=%v err=%v", queued, err)
	}
	rt = mgr.GetSessionRuntime(ctx, sess.ID)
	if len(rt.Queue) != 1 || rt.Queue[0].Text != "second" {
		t.Fatalf("expected 1 queued item, got %+v", rt.Queue)
	}

	// 3. Interrupt with urgent third prompt -> cancels first, runs third BEFORE second!
	queued, err = mgr.SendPromptWithMode(ctx, sess.ID, "web", "urgent", "interrupt")
	if err != nil || queued {
		t.Fatalf("expected interrupt accepted, queued=%v err=%v", queued, err)
	}
	if got := <-slow.started; got != "urgent" {
		t.Fatalf("expected urgent to run next after interrupt, got %q", got)
	}

	// 4. Release urgent -> second automatically dequeues and runs!
	slow.release <- struct{}{}
	if got := <-slow.started; got != "second" {
		t.Fatalf("expected second to auto-dequeue after urgent, got %q", got)
	}
	slow.release <- struct{}{}

	// Wait for idle
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !mgr.GetSessionRuntime(ctx, sess.ID).Running {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if mgr.GetSessionRuntime(ctx, sess.ID).Running {
		t.Fatalf("expected session idle after all queued items finished")
	}
}

func TestUploadLocalExternalSessionsAndAgyTranscript(t *testing.T) {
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

	codexLog := `{"timestamp":"2026-12-17T10:00:00Z","type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"帮我排查 pipeline 7780 超时"}]}}` + "\n" +
		`{"timestamp":"2026-12-17T10:00:05Z","type":"response_item","payload":{"role":"assistant","content":[{"type":"output_text","text":"已定位到队列积压导致超时"}]}}` + "\n"

	upRes, err := mgr.UploadExternalSessions(ctx, "mac", "auto", []surface.UploadedExternalFile{
		{FileName: "rollout-2026-12-17T10-00-00-11111111-2222-3333-4444-555555555555.jsonl", Data: []byte(codexLog)},
	}, true, "")
	if err != nil {
		t.Fatalf("UploadExternalSessions failed: %v", err)
	}
	if upRes.Uploaded != 1 || upRes.Indexed != 1 || len(upRes.Adopted) != 1 {
		t.Fatalf("unexpected upload result: %+v", upRes)
	}
	if !strings.Contains(upRes.Adopted[0].Title, "pipeline 7780") {
		t.Fatalf("unexpected adopted title: %q", upRes.Adopted[0].Title)
	}
	if upRes.Adopted[0].ActiveWorker.NativeSessionID != "" {
		t.Fatalf("local migrated session should clear NativeSessionID for clean cloud handoff, got %q", upRes.Adopted[0].ActiveWorker.NativeSessionID)
	}

	listed, err := mgr.ListExternalSessions(ctx, 20, "7780")
	if err != nil || len(listed) != 1 || listed[0].AdapterName != "codex" || listed[0].SourceHost != "mac" {
		t.Fatalf("expected listed mac codex session, got %+v err=%v", listed, err)
	}

	manifest, err := mgr.ExternalManifest(ctx, "mac")
	if err != nil {
		t.Fatalf("ExternalManifest failed: %v", err)
	}
	if manifest["codex/rollout-2026-12-17T10-00-00-11111111-2222-3333-4444-555555555555.jsonl"] != int64(len(codexLog)) {
		t.Fatalf("expected manifest size %d, got %+v", len(codexLog), manifest)
	}
}

func TestSaveSessionAttachmentSniffsMismatchedImageExtension(t *testing.T) {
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
	mgr.RegisterWorker(mock.New())

	sess, err := mgr.CreateSession(ctx, "Attachment sniff test", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	jpegBytes := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0x01, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0xFF, 0xD9}
	att, err := mgr.SaveSessionAttachment(ctx, sess.ID, "post_image_1.png", jpegBytes)
	if err != nil {
		t.Fatalf("SaveSessionAttachment jpeg: %v", err)
	}
	if att.Kind != "image" || att.MimeType != "image/jpeg" {
		t.Fatalf("expected kind=image mime=image/jpeg, got kind=%q mime=%q", att.Kind, att.MimeType)
	}
	if att.Name != "post_image_1.jpg" || !strings.HasSuffix(att.Path, ".jpg") {
		t.Fatalf("expected normalized .jpg filename and path, got name=%q path=%q", att.Name, att.Path)
	}

	pngBytes := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D, 'I', 'H', 'D', 'R'}
	attPNG, err := mgr.SaveSessionAttachment(ctx, sess.ID, "shot.png", pngBytes)
	if err != nil {
		t.Fatalf("SaveSessionAttachment png: %v", err)
	}
	if attPNG.Kind != "image" || attPNG.MimeType != "image/png" || attPNG.Name != "shot.png" {
		t.Fatalf("unexpected png attachment: %+v", attPNG)
	}
}
