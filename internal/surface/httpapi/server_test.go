package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/surface"
)

type fakeController struct {
	bus            *core.EventBus
	sessions       map[string]core.Session
	events         map[string][]core.CanonicalEvent
	classifyStatus core.BatchClassifyStatus
}

func (f *fakeController) ListProjects(_ context.Context) ([]core.Project, error) { return nil, nil }
func (f *fakeController) GetProject(_ context.Context, _ string) (core.Project, error) {
	return core.Project{}, nil
}
func (f *fakeController) CreateProject(_ context.Context, p core.Project) (core.Project, error) {
	return p, nil
}
func (f *fakeController) UpdateProject(_ context.Context, p core.Project) (core.Project, error) {
	return p, nil
}
func (f *fakeController) DeleteProject(_ context.Context, _ string) error { return nil }
func (f *fakeController) ImportProjectContext(_ context.Context, _ string) (surface.ProjectContextDraft, error) {
	return surface.ProjectContextDraft{}, nil
}
func (f *fakeController) ListSessions(_ context.Context) ([]core.Session, error) {
	var out []core.Session
	for _, s := range f.sessions {
		out = append(out, s)
	}
	return out, nil
}
func (f *fakeController) GetSession(_ context.Context, id string) (core.Session, error) {
	return f.sessions[id], nil
}
func (f *fakeController) CreateSession(ctx context.Context, title, repoPath, workerName string) (core.Session, error) {
	return f.CreateSessionInProject(ctx, "", title, repoPath, workerName)
}
func (f *fakeController) CreateSessionInProject(_ context.Context, projectID, title, repoPath, workerName string) (core.Session, error) {
	s := core.Session{
		ID:           "sess_http1",
		ProjectID:    projectID,
		Title:        title,
		Status:       core.SessionIdle,
		Zone:         "default",
		RepoPath:     repoPath,
		ActiveWorker: core.WorkerBinding{AdapterName: workerName},
	}
	f.sessions[s.ID] = s
	return s, nil
}
func (f *fakeController) AssignSessionProject(_ context.Context, sessionID, projectID string) (core.Session, error) {
	s := f.sessions[sessionID]
	s.ProjectID = projectID
	f.sessions[sessionID] = s
	return s, nil
}
func (f *fakeController) DeleteSession(_ context.Context, sessionID string) error {
	delete(f.sessions, sessionID)
	delete(f.events, sessionID)
	return nil
}
func (f *fakeController) PatchSession(_ context.Context, sessionID string, patch core.SessionPatch) (core.Session, error) {
	s, ok := f.sessions[sessionID]
	if !ok {
		return core.Session{}, os.ErrNotExist
	}
	if patch.Title != nil {
		s.Title = *patch.Title
		s.TitleLocked = true
	}
	if patch.Category != nil {
		s.Category = core.NormalizeSessionCategory(*patch.Category)
		s.CategoryLocked = s.Category != ""
	}
	if patch.Tags != nil {
		s.Tags = core.NormalizeSessionTags(*patch.Tags)
	}
	if patch.Archived != nil {
		if *patch.Archived {
			s.Status = core.SessionArchived
		} else {
			s.Status = core.SessionIdle
		}
	}
	f.sessions[sessionID] = s
	return s, nil
}
func (f *fakeController) BatchManageSessions(_ context.Context, action string, sessionIDs []string, category string, _ string) (int, []string, error) {
	n := 0
	var deleted []string
	for _, id := range sessionIDs {
		s, ok := f.sessions[id]
		if !ok {
			continue
		}
		switch action {
		case "archive":
			s.Status = core.SessionArchived
			f.sessions[id] = s
			n++
		case "set_category":
			s.Category = core.NormalizeSessionCategory(category)
			f.sessions[id] = s
			n++
		case "delete":
			delete(f.sessions, id)
			deleted = append(deleted, id)
			n++
		}
	}
	return n, deleted, nil
}
func (f *fakeController) StartBatchClassify(_ context.Context, mode string, _ bool, _ int) (core.BatchClassifyStatus, error) {
	f.classifyStatus = core.BatchClassifyStatus{
		Running:        false,
		Mode:           mode,
		Total:          len(f.sessions),
		Done:           len(f.sessions),
		RuleClassified: len(f.sessions),
	}
	return f.classifyStatus, nil
}
func (f *fakeController) GetBatchClassifyStatus() core.BatchClassifyStatus {
	return f.classifyStatus
}
func (f *fakeController) SendPrompt(_ context.Context, sessionID, surfaceName, text string) error {
	ev := core.CanonicalEvent{
		Seq:           uint64(len(f.events[sessionID]) + 1),
		SessionID:     sessionID,
		Type:          core.EventUserMessage,
		SourceSurface: surfaceName,
		Payload:       json.RawMessage(`{"text":"` + text + `"}`),
	}
	f.events[sessionID] = append(f.events[sessionID], ev)
	f.bus.Publish(ev)
	return nil
}
func (f *fakeController) SendPromptWithMode(ctx context.Context, sessionID, surfaceName, text, _ string) (bool, error) {
	return false, f.SendPrompt(ctx, sessionID, surfaceName, text)
}
func (f *fakeController) CancelTurn(_ context.Context, _ string) error             { return nil }
func (f *fakeController) RemoveQueuedPrompt(_ context.Context, _, _ string) error  { return nil }
func (f *fakeController) PromoteQueuedPrompt(_ context.Context, _, _ string) error { return nil }
func (f *fakeController) GetSessionRuntime(_ context.Context, _ string) surface.SessionRuntimeState {
	return surface.SessionRuntimeState{Queue: []surface.QueuedPrompt{}}
}
func (f *fakeController) UpdateSessionWorkerConfig(_ context.Context, sessionID, model, thinking string) (core.Session, error) {
	s := f.sessions[sessionID]
	s.ActiveWorker.Model = model
	s.ActiveWorker.ThinkingLevel = thinking
	f.sessions[sessionID] = s
	return s, nil
}
func (f *fakeController) SwitchWorker(_ context.Context, sessionID, targetWorker string) error {
	s := f.sessions[sessionID]
	s.ActiveWorker.AdapterName = targetWorker
	f.sessions[sessionID] = s
	return nil
}
func (f *fakeController) ResolveApproval(_ context.Context, _, _ string, _ core.ApprovalDecision) error {
	return nil
}
func (f *fakeController) ReplayEvents(_ context.Context, sessionID string, afterSeq uint64) ([]core.CanonicalEvent, error) {
	var out []core.CanonicalEvent
	for _, ev := range f.events[sessionID] {
		if ev.Seq > afterSeq {
			out = append(out, ev)
		}
	}
	return out, nil
}
func (f *fakeController) EditSessionEvent(_ context.Context, sessionID string, seq uint64, _ []uint64, text string) (core.CanonicalEvent, error) {
	list := f.events[sessionID]
	for i := range list {
		if list[i].Seq == seq {
			raw, _ := json.Marshal(map[string]any{"text": text, "edited": true})
			list[i].Payload = raw
			f.events[sessionID] = list
			return list[i], nil
		}
	}
	return core.CanonicalEvent{}, os.ErrNotExist
}
func (f *fakeController) GetDiff(_ context.Context, _ string) (core.DiffSnapshot, error) {
	return core.DiffSnapshot{Status: "M main.go"}, nil
}
func (f *fakeController) PrepareNativeHandoff(_ context.Context, _ string) (surface.NativeHandoff, error) {
	return surface.NativeHandoff{Adapter: "codex", Command: "codex", Args: []string{"resume", "t1"}}, nil
}
func (f *fakeController) ListInbox(_ context.Context) ([]core.InboxItem, error) { return nil, nil }
func (f *fakeController) DismissInbox(_ context.Context, _ string) error        { return nil }
func (f *fakeController) DispatchInbox(_ context.Context, _, _, _ string) (core.Session, error) {
	return core.Session{}, nil
}
func (f *fakeController) ListExternalSessions(_ context.Context, _ int, _ string) ([]surface.ExternalSession, error) {
	return nil, nil
}
func (f *fakeController) AdoptExternalSession(_ context.Context, _, _, _ string) (core.Session, error) {
	return core.Session{}, nil
}
func (f *fakeController) AdoptExternalSessionsBatch(_ context.Context, _ []surface.AdoptExternalItem, _ string) (surface.BatchAdoptResult, error) {
	return surface.BatchAdoptResult{}, nil
}
func (f *fakeController) UploadExternalSessions(_ context.Context, _, _ string, _ []surface.UploadedExternalFile, _ bool, _ string) (surface.UploadExternalResult, error) {
	return surface.UploadExternalResult{}, nil
}
func (f *fakeController) ExternalManifest(_ context.Context, _ string) (map[string]int64, error) {
	return map[string]int64{}, nil
}
func (f *fakeController) IndexExternalHistory(_ context.Context, _ int) (int, error) { return 0, nil }
func (f *fakeController) ListMemory(_ context.Context, _ string) ([]surface.MemoryNote, error) {
	return nil, nil
}
func (f *fakeController) UpsertMemory(_ context.Context, _, _ string) error { return nil }
func (f *fakeController) ListWorkers() []surface.WorkerInfo {
	return []surface.WorkerInfo{{Name: "mock", AllowBackground: true}}
}

func TestHTTPAPICreatePromptAndSSEStream(t *testing.T) {
	bus := core.NewEventBus()
	ctrl := &fakeController{
		bus:      bus,
		sessions: make(map[string]core.Session),
		events:   make(map[string][]core.CanonicalEvent),
	}

	mux := http.NewServeMux()
	NewServer(bus, ctrl).Register(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// 1. Create session
	res, err := http.Post(ts.URL+"/api/v1/sessions", "application/json",
		bytes.NewBufferString(`{"title":"hello","worker":"mock"}`))
	if err != nil || res.StatusCode != http.StatusCreated {
		t.Fatalf("create session failed: status=%d err=%v", res.StatusCode, err)
	}
	var sess core.Session
	_ = json.NewDecoder(res.Body).Decode(&sess)
	res.Body.Close()

	// 2. Open SSE stream and send prompt concurrently
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/sessions/"+sess.ID+"/stream", nil)
	streamRes, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open SSE failed: %v", err)
	}
	defer streamRes.Body.Close()

	go func() {
		time.Sleep(50 * time.Millisecond)
		_, _ = http.Post(ts.URL+"/api/v1/sessions/"+sess.ID+"/prompt", "application/json",
			bytes.NewBufferString(`{"text":"hello_sse","surface":"feishu"}`))
	}()

	scanner := bufio.NewScanner(streamRes.Body)
	found := false
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "hello_sse") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("did not receive live SSE prompt event")
	}

	// 2b. Edit message event via PATCH /api/v1/sessions/{id}/events/{seq}
	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/sessions/"+sess.ID+"/events/1",
		bytes.NewBufferString(`{"text":"hello_edited"}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchRes, err := http.DefaultClient.Do(patchReq)
	if err != nil || patchRes.StatusCode != http.StatusOK {
		t.Fatalf("patch event failed: status=%d err=%v", patchRes.StatusCode, err)
	}
	var patchBody struct {
		Event core.CanonicalEvent `json:"event"`
	}
	_ = json.NewDecoder(patchRes.Body).Decode(&patchBody)
	patchRes.Body.Close()
	if !strings.Contains(string(patchBody.Event.Payload), "hello_edited") {
		t.Fatalf("expected edited event payload, got %s", string(patchBody.Event.Payload))
	}

	// 2c. Patch session category/archive + batch manage + classify-batch
	metaPatchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/sessions/"+sess.ID,
		bytes.NewBufferString(`{"category":"coding","tags":["Axon"],"archived":true}`))
	metaPatchReq.Header.Set("Content-Type", "application/json")
	metaPatchRes, err := http.DefaultClient.Do(metaPatchReq)
	if err != nil || metaPatchRes.StatusCode != http.StatusOK {
		t.Fatalf("patch session metadata failed: status=%d err=%v", metaPatchRes.StatusCode, err)
	}
	var patchedSess core.Session
	_ = json.NewDecoder(metaPatchRes.Body).Decode(&patchedSess)
	metaPatchRes.Body.Close()
	if patchedSess.Category != core.SessionCategoryCoding || patchedSess.Status != core.SessionArchived || len(patchedSess.Tags) != 1 {
		t.Fatalf("unexpected patched session: %+v", patchedSess)
	}

	batchRes, err := http.Post(ts.URL+"/api/v1/sessions/batch", "application/json",
		bytes.NewBufferString(`{"action":"set_category","session_ids":["`+sess.ID+`"],"category":"debug"}`))
	if err != nil || batchRes.StatusCode != http.StatusOK {
		t.Fatalf("batch sessions failed: status=%d err=%v", batchRes.StatusCode, err)
	}
	var batchBody struct {
		Affected int `json:"affected"`
	}
	_ = json.NewDecoder(batchRes.Body).Decode(&batchBody)
	batchRes.Body.Close()
	if batchBody.Affected != 1 || ctrl.sessions[sess.ID].Category != core.SessionCategoryDebug {
		t.Fatalf("unexpected batch result: affected=%d sess=%+v", batchBody.Affected, ctrl.sessions[sess.ID])
	}

	clsRes, err := http.Post(ts.URL+"/api/v1/sessions/classify-batch", "application/json",
		bytes.NewBufferString(`{"mode":"rules"}`))
	if err != nil || clsRes.StatusCode != http.StatusOK {
		t.Fatalf("classify-batch failed: status=%d err=%v", clsRes.StatusCode, err)
	}
	var clsBody core.BatchClassifyStatus
	_ = json.NewDecoder(clsRes.Body).Decode(&clsBody)
	clsRes.Body.Close()
	if clsBody.Mode != "rules" || clsBody.RuleClassified != 1 {
		t.Fatalf("unexpected classify-batch body: %+v", clsBody)
	}

	// 3. Delete session
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/sessions/"+sess.ID, nil)
	delRes, err := http.DefaultClient.Do(delReq)
	if err != nil || delRes.StatusCode != http.StatusOK {
		t.Fatalf("delete session failed: status=%d err=%v", delRes.StatusCode, err)
	}
	delRes.Body.Close()
	if _, exists := ctrl.sessions[sess.ID]; exists {
		t.Fatalf("expected session %q to be deleted", sess.ID)
	}

	// 4. Browse directories via /api/v1/fs/dirs
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "demo-repo")
	_ = os.MkdirAll(filepath.Join(repo, ".git"), 0o755)
	_ = os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# demo"), 0o644)
	_ = os.MkdirAll(filepath.Join(tmp, "plain-dir"), 0o755)
	fsRes, err := http.Get(ts.URL + "/api/v1/fs/dirs?path=" + tmp)
	if err != nil || fsRes.StatusCode != http.StatusOK {
		t.Fatalf("fs/dirs failed: status=%d err=%v", fsRes.StatusCode, err)
	}
	var fsBody struct {
		Current string       `json:"current"`
		Entries []fsDirEntry `json:"entries"`
	}
	_ = json.NewDecoder(fsRes.Body).Decode(&fsBody)
	fsRes.Body.Close()
	if len(fsBody.Entries) != 2 || fsBody.Entries[0].Name != "demo-repo" || !fsBody.Entries[0].IsGit || !fsBody.Entries[0].HasDocs {
		t.Fatalf("unexpected fs/dirs entries: %+v", fsBody.Entries)
	}
}

type delegationRequestController struct {
	*fakeController
	agentPresetController
}

func (c *delegationRequestController) DelegateSubtaskDetailed(_ context.Context, parent, preset, worker, model, thinking, node, dir, reason, task string, requestID ...string) (core.DelegationTask, error) {
	return core.DelegationTask{ID: strings.Join(requestID, ","), ParentSessionID: parent, Task: task, Status: "deferred"}, nil
}

func TestDelegateAcceptsDeferredRequestID(t *testing.T) {
	mux := http.NewServeMux()
	ctrl := &delegationRequestController{fakeController: &fakeController{}}
	NewServer(core.NewEventBus(), ctrl).Register(mux)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/parent/delegate", strings.NewReader(`{"request_id":" req-123 ","task":"review"}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var got map[string]any
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &got) != nil ||
		got["status"] != "deferred" || got["parent_session_id"] != "parent" || got["task"] != "review" || got["id"] != "req-123" || got["message"] == nil {
		t.Fatalf("unexpected deferred response: %d %s", rec.Code, rec.Body.String())
	}
}

type inlineDelegateFakeController struct {
	*fakeController
	lastPrompt string
}

func (c *inlineDelegateFakeController) TryInlinePresetDelegate(_ context.Context, parentID, surface, text string, _ []core.Attachment, _ string) (core.DelegationTask, bool, string, error) {
	dir, ok := core.ParseInlinePresetDirective(text)
	if dir.Escaped {
		return core.DelegationTask{}, false, dir.CleanText, nil
	}
	if !ok || dir.Target != "rsi" {
		return core.DelegationTask{}, false, text, nil
	}
	return core.DelegationTask{
		ID:              "dlg_inline_1",
		ParentSessionID: parentID,
		ChildSessionID:  "sess_child_rsi",
		PresetID:        "rsi",
		PresetName:      "RSI 自进化工程师",
		Status:          "running",
	}, true, "", nil
}

func (c *inlineDelegateFakeController) SendPromptWithMode(_ context.Context, _ string, _ string, text, _ string) (bool, error) {
	c.lastPrompt = text
	return false, nil
}

func TestPromptEndpointInlinePresetDelegation(t *testing.T) {
	mux := http.NewServeMux()
	ctrl := &inlineDelegateFakeController{fakeController: &fakeController{}}
	NewServer(core.NewEventBus(), ctrl).Register(mux)

	// 1. Bare `@rsi` triggers inline delegation and returns status=delegated.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/sess_p1/prompt", strings.NewReader(`{"text":"@rsi","surface":"web"}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var body map[string]any
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body["status"] != "delegated" {
		t.Fatalf("expected status=delegated for @rsi, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. Escaped `\@rsi` strips backslash and falls through to normal prompt.
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/sess_p1/prompt", strings.NewReader(`{"text":"\\@rsi literal","surface":"web"}`))
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusAccepted || ctrl.lastPrompt != "@rsi literal" {
		t.Fatalf("expected escaped prompt to reach session verbatim, status=%d lastPrompt=%q", rec2.Code, ctrl.lastPrompt)
	}
}

type forkFakeController struct {
	*fakeController
	lastSource string
	lastOpts   core.ForkSessionOptions
}

func (c *forkFakeController) ForkSession(_ context.Context, sessionID string, opts core.ForkSessionOptions) (core.Session, error) {
	c.lastSource = sessionID
	c.lastOpts = opts
	title := opts.Title
	if title == "" {
		title = "Demo (Fork)"
	}
	return core.Session{
		ID:                  "sess_fork_http_1",
		Title:               title,
		ForkedFromSessionID: sessionID,
		ForkedAtSeq:         opts.UpToSeq,
		Status:              core.SessionIdle,
		ActiveWorker:        core.WorkerBinding{AdapterName: "codex"},
	}, nil
}

func TestForkSessionEndpoint(t *testing.T) {
	mux := http.NewServeMux()
	ctrl := &forkFakeController{fakeController: &fakeController{}}
	NewServer(core.NewEventBus(), ctrl).Register(mux)

	// 1. Empty body forks the full conversation.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/sess_src_1/fork", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var got core.Session
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("expected 201 forked session, got %d %s", rec.Code, rec.Body.String())
	}
	if got.ID != "sess_fork_http_1" || got.ForkedFromSessionID != "sess_src_1" || ctrl.lastSource != "sess_src_1" {
		t.Fatalf("unexpected forked session response: %+v", got)
	}

	// 2. Partial fork with up_to_seq and custom title.
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/sess_src_1/fork", strings.NewReader(`{"up_to_seq":12,"title":"分支实验"}`))
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	var got2 core.Session
	if rec2.Code != http.StatusCreated || json.Unmarshal(rec2.Body.Bytes(), &got2) != nil {
		t.Fatalf("expected 201 partial fork, got %d %s", rec2.Code, rec2.Body.String())
	}
	if ctrl.lastOpts.UpToSeq != 12 || got2.Title != "分支实验" || got2.ForkedAtSeq != 12 {
		t.Fatalf("unexpected partial fork: opts=%+v got=%+v", ctrl.lastOpts, got2)
	}

	// 3. Invalid JSON rejected with 400.
	req3 := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/sess_src_1/fork", strings.NewReader(`{bad`))
	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid JSON, got %d", rec3.Code)
	}
}
