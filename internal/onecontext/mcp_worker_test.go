package onecontext

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

type fakeAgentDelegator struct {
	mu           sync.Mutex
	lastCaller   core.WorkerSessionContext
	lastReq      core.InvokeAgentReq
	lastChild    string
	lastSendReq  core.SendAgentReq
	lastCancelID string
	onInvoke     func(ctx context.Context, caller core.WorkerSessionContext, req core.InvokeAgentReq) (core.InvokeAgentResult, error)
}

func (f *fakeAgentDelegator) InvokeAgent(ctx context.Context, caller core.WorkerSessionContext, req core.InvokeAgentReq) (core.InvokeAgentResult, error) {
	f.mu.Lock()
	f.lastCaller = caller
	f.lastReq = req
	fn := f.onInvoke
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, caller, req)
	}
	return core.InvokeAgentResult{
		RunID:          "dlg_test_1",
		DelegationID:   "dlg_test_1",
		ChildSessionID: "sess_child_1",
		Status:         "running",
		Worker:         req.Worker,
		Model:          req.Model,
	}, nil
}

func (f *fakeAgentDelegator) GetAgentStatus(_ context.Context, caller core.WorkerSessionContext, childSessionID string) (core.AgentStatusResult, error) {
	f.mu.Lock()
	f.lastCaller = caller
	f.lastChild = childSessionID
	f.mu.Unlock()
	return core.AgentStatusResult{
		RunID:          "dlg_test_1",
		ChildSessionID: childSessionID,
		Status:         "running",
		LatestStep:     "go test ./...",
		StepCount:      3,
	}, nil
}

func (f *fakeAgentDelegator) SendAgentMessage(_ context.Context, caller core.WorkerSessionContext, req core.SendAgentReq) (core.SendAgentResult, error) {
	f.mu.Lock()
	f.lastCaller = caller
	f.lastSendReq = req
	f.mu.Unlock()
	return core.SendAgentResult{
		RunID:          "run_followup_1",
		DelegationID:   "dlg_test_1",
		ChildSessionID: req.ChildSessionID,
		Status:         "completed",
		Summary:        "follow-up ok",
	}, nil
}

func (f *fakeAgentDelegator) CancelAgent(_ context.Context, caller core.WorkerSessionContext, childSessionID string) (core.CancelAgentResult, error) {
	f.mu.Lock()
	f.lastCaller = caller
	f.lastCancelID = childSessionID
	f.mu.Unlock()
	return core.CancelAgentResult{
		RunID:          "dlg_test_1",
		DelegationID:   "dlg_test_1",
		ChildSessionID: childSessionID,
		Status:         "cancelled",
		Cancelled:      true,
		Message:        "child agent cancelled",
	}, nil
}

func TestAllowedScopesForZoneHardening(t *testing.T) {
	if got := AllowedScopesForZone("personal"); len(got) != 1 || got[0] != ScopeGeneral {
		t.Fatalf("expected personal -> [general], got %v", got)
	}
	if got := AllowedScopesForZone("general"); len(got) != 1 || got[0] != ScopeGeneral {
		t.Fatalf("expected general -> [general], got %v", got)
	}
	if got := AllowedScopesForZone("corp"); len(got) != 2 {
		t.Fatalf("expected corp -> [corp, general], got %v", got)
	}
	if got := AllowedScopesForZone(""); len(got) != 2 {
		t.Fatalf("expected empty local user context -> [corp, general], got %v", got)
	}
}

func TestWorkerMCPServerHTTP202AndSpoofGuards(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	vault, err := NewVault(filepath.Join(tmp, "vault"), "default", st)
	if err != nil {
		t.Fatalf("NewVault: %v", err)
	}
	_, _ = vault.UpsertWithMeta(ctx, "corp-internal-secret", "secret corp token info", NoteMeta{Scope: ScopeCorp, Kind: KindRule})
	_, _ = vault.UpsertWithMeta(ctx, "general-tip", "public go tip", NoteMeta{Scope: ScopeGeneral, Kind: KindNote})

	delegator := &fakeAgentDelegator{}
	srv := NewWorkerMCPServer(vault, st, delegator)

	// 1. Streamable HTTP 2025-03-26 notification returns 202 Accepted.
	reqNotif := httptest.NewRequest(http.MethodPost, "/api/v1/worker-mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	recNotif := httptest.NewRecorder()
	srv.ServeHTTP(recNotif, reqNotif)
	if recNotif.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted for notifications/initialized, got %d", recNotif.Code)
	}

	// 2. Worker tools/list exposes axon_invoke_agent, axon_agent_status, axon_agent_send, axon_agent_cancel, omits memory_archive.
	respList, _ := srv.HandleRaw(ctx, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	rawList, _ := json.Marshal(respList)
	for _, want := range []string{"axon_invoke_agent", "axon_agent_status", "axon_agent_send", "axon_agent_cancel", "memory_index", "memory_get"} {
		if !strings.Contains(string(rawList), want) {
			t.Fatalf("expected tool %q in worker tools/list: %s", want, rawList)
		}
	}
	if strings.Contains(string(rawList), "memory_archive") {
		t.Fatalf("memory_archive must not be exposed in worker MCP mode: %s", rawList)
	}

	// 3. axon_invoke_agent ignores spoofed parent_session_id, defaults wait=false, and forwards wait=true + timeout_sec.
	wctx := core.WorkerSessionContext{
		SessionID: "sess_real_parent",
		Worker:    "gemini",
		Zone:      "corp",
		TrustTier: "personal",
		Scopes:    []string{"agent:invoke", "agent:read", "memory:read", "memory:write"},
	}
	defaultCallBody := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"axon_invoke_agent","arguments":{"parent_session_id":"sess_spoofed","worker":"codex","model":"gpt-5.4","task":"Audit auth"}}}`
	reqCall := httptest.NewRequest(http.MethodPost, "/api/v1/worker-mcp", strings.NewReader(defaultCallBody))
	reqCall = reqCall.WithContext(WithWorkerContext(reqCall.Context(), wctx))
	recCall := httptest.NewRecorder()
	srv.ServeHTTP(recCall, reqCall)
	if recCall.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d body=%s", recCall.Code, recCall.Body.String())
	}
	if delegator.lastCaller.SessionID != "sess_real_parent" {
		t.Fatalf("expected server-bound parent sess_real_parent, got %q", delegator.lastCaller.SessionID)
	}
	if delegator.lastReq.Wait {
		t.Fatalf("expected axon_invoke_agent to default to wait=false when omitted")
	}

	syncCallBody := `{"jsonrpc":"2.0","id":20,"method":"tools/call","params":{"name":"axon_invoke_agent","arguments":{"worker":"codex","task":"Sync audit","wait":true,"timeout_sec":120}}}`
	reqSync := httptest.NewRequest(http.MethodPost, "/api/v1/worker-mcp", strings.NewReader(syncCallBody))
	reqSync = reqSync.WithContext(WithWorkerContext(reqSync.Context(), wctx))
	recSync := httptest.NewRecorder()
	srv.ServeHTTP(recSync, reqSync)
	if !delegator.lastReq.Wait || delegator.lastReq.TimeoutSec != 120 {
		t.Fatalf("expected wait=true & timeout_sec=120 forwarded, got %+v", delegator.lastReq)
	}

	// 4. Personal TrustTier worker cannot read corp-scoped memory even if X-Axon-Session-Zone: corp header is forged!
	memBody := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"memory_get","arguments":{"topic":"corp-internal-secret"}}}`
	reqMem := httptest.NewRequest(http.MethodPost, "/api/v1/worker-mcp", strings.NewReader(memBody))
	reqMem.Header.Set("X-Axon-Session-Zone", "corp")
	reqMem = reqMem.WithContext(WithWorkerContext(reqMem.Context(), wctx))
	recMem := httptest.NewRecorder()
	srv.ServeHTTP(recMem, reqMem)
	if !strings.Contains(recMem.Body.String(), "cannot read corp-scoped") {
		t.Fatalf("expected personal TrustTier worker blocked from reading corp memory despite forged header, got: %s", recMem.Body.String())
	}

	// 5. axon_agent_status forwards verified caller and child_session_id.
	statusBody := `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"axon_agent_status","arguments":{"child_session_id":"sess_child_1"}}}`
	reqSt := httptest.NewRequest(http.MethodPost, "/api/v1/worker-mcp", strings.NewReader(statusBody))
	reqSt = reqSt.WithContext(WithWorkerContext(reqSt.Context(), wctx))
	recSt := httptest.NewRecorder()
	srv.ServeHTTP(recSt, reqSt)
	if delegator.lastChild != "sess_child_1" || !strings.Contains(recSt.Body.String(), "go test ./...") {
		t.Fatalf("unexpected axon_agent_status response: %s", recSt.Body.String())
	}

	// 6. axon_agent_send & axon_agent_cancel require verified WorkerSessionContext and forward accurately.
	sendBody := `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"axon_agent_send","arguments":{"child_session_id":"sess_child_1","message":"verify edge case","wait":true,"timeout_sec":90}}}`
	reqSend := httptest.NewRequest(http.MethodPost, "/api/v1/worker-mcp", strings.NewReader(sendBody))
	reqSend = reqSend.WithContext(WithWorkerContext(reqSend.Context(), wctx))
	recSend := httptest.NewRecorder()
	srv.ServeHTTP(recSend, reqSend)
	if delegator.lastSendReq.ChildSessionID != "sess_child_1" || delegator.lastSendReq.Message != "verify edge case" || !delegator.lastSendReq.Wait || delegator.lastSendReq.TimeoutSec != 90 {
		t.Fatalf("unexpected axon_agent_send forwarding: %+v body=%s", delegator.lastSendReq, recSend.Body.String())
	}
	if !strings.Contains(recSend.Body.String(), "run_followup_1") {
		t.Fatalf("expected run_followup_1 in axon_agent_send response: %s", recSend.Body.String())
	}

	cancelBody := `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"axon_agent_cancel","arguments":{"child_session_id":"sess_child_1"}}}`
	reqCancel := httptest.NewRequest(http.MethodPost, "/api/v1/worker-mcp", strings.NewReader(cancelBody))
	reqCancel = reqCancel.WithContext(WithWorkerContext(reqCancel.Context(), wctx))
	recCancel := httptest.NewRecorder()
	srv.ServeHTTP(recCancel, reqCancel)
	if delegator.lastCancelID != "sess_child_1" || !strings.Contains(recCancel.Body.String(), "cancelled") {
		t.Fatalf("unexpected axon_agent_cancel response: lastCancelID=%q body=%s", delegator.lastCancelID, recCancel.Body.String())
	}

	// Without WorkerSessionContext, axon_agent_send & axon_agent_cancel must fail closed.
	reqUnauth := httptest.NewRequest(http.MethodPost, "/api/v1/worker-mcp", strings.NewReader(cancelBody))
	recUnauth := httptest.NewRecorder()
	srv.ServeHTTP(recUnauth, reqUnauth)
	if !strings.Contains(recUnauth.Body.String(), "isError") {
		t.Fatalf("expected unauthenticated axon_agent_cancel rejected, got: %s", recUnauth.Body.String())
	}
}

func TestServeStdioBoundedConcurrencyCancelAndEOFCleanup(t *testing.T) {
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	vault, err := NewVault(filepath.Join(tmp, "vault"), "default", st)
	if err != nil {
		t.Fatalf("NewVault: %v", err)
	}

	var (
		inFlight      atomic.Int32
		maxConcurrent atomic.Int32
		req10Started  = make(chan struct{}, 1)
		req10Canceled = make(chan struct{}, 1)
		req11Started  = make(chan struct{}, 1)
		req11Release  = make(chan struct{})
		req12Started  = make(chan struct{}, 1)
		req12Canceled = make(chan struct{}, 1)
	)

	delegator := &fakeAgentDelegator{
		onInvoke: func(ctx context.Context, caller core.WorkerSessionContext, req core.InvokeAgentReq) (core.InvokeAgentResult, error) {
			cur := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				prev := maxConcurrent.Load()
				if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
					break
				}
			}

			switch req.Task {
			case "block-cancel":
				select {
				case req10Started <- struct{}{}:
				default:
				}
				<-ctx.Done()
				select {
				case req10Canceled <- struct{}{}:
				default:
				}
				return core.InvokeAgentResult{}, ctx.Err()
			case "block-complete":
				select {
				case req11Started <- struct{}{}:
				default:
				}
				select {
				case <-req11Release:
					return core.InvokeAgentResult{RunID: "dlg_11", ChildSessionID: "child_11", Status: "completed", Summary: "done-11"}, nil
				case <-ctx.Done():
					return core.InvokeAgentResult{}, ctx.Err()
				}
			case "block-eof":
				select {
				case req12Started <- struct{}{}:
				default:
				}
				<-ctx.Done()
				select {
				case req12Canceled <- struct{}{}:
				default:
				}
				return core.InvokeAgentResult{}, ctx.Err()
			default:
				return core.InvokeAgentResult{RunID: "dlg_ok", Status: "completed"}, nil
			}
		},
	}

	srv := NewWorkerMCPServer(vault, st, delegator)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	ctx := WithWorkerContext(context.Background(), core.WorkerSessionContext{
		SessionID: "sess_stdio_parent",
		Worker:    "pi",
		Zone:      "corp",
		TrustTier: "corp",
		Scopes:    []string{"agent:invoke", "agent:read", "memory:read"},
	})

	serveDone := make(chan error, 1)
	go func() {
		err := srv.ServeStdio(ctx, inR, outW)
		_ = outW.Close()
		serveDone <- err
	}()

	outLines := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			outLines <- sc.Text()
		}
		close(outLines)
	}()

	writeLine := func(s string) {
		t.Helper()
		if _, err := io.WriteString(inW, s+"\n"); err != nil {
			t.Fatalf("write stdin: %v", err)
		}
	}

	// 1. Synchronous initialize.
	writeLine(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	select {
	case line := <-outLines:
		if !strings.Contains(line, `"id":1`) || !strings.Contains(line, "axon-onecontext") {
			t.Fatalf("unexpected initialize response: %s", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for initialize response")
	}

	// 2. Dispatch two concurrent blocking calls (id=10 & id=11) — must overlap in parallel!
	writeLine(`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"axon_invoke_agent","arguments":{"task":"block-cancel","wait":true}}}`)
	writeLine(`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"axon_invoke_agent","arguments":{"task":"block-complete","wait":true}}}`)

	select {
	case <-req10Started:
	case <-time.After(2 * time.Second):
		t.Fatalf("req 10 did not start")
	}
	select {
	case <-req11Started:
	case <-time.After(2 * time.Second):
		t.Fatalf("req 11 did not start concurrently while req 10 was blocked")
	}
	if maxConcurrent.Load() < 2 {
		t.Fatalf("expected concurrent execution (>=2), got maxConcurrent=%d", maxConcurrent.Load())
	}

	// 3. Cancel only req 10 via notifications/cancelled; req 11 must still complete cleanly.
	writeLine(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":10}}`)
	select {
	case <-req10Canceled:
	case <-time.After(2 * time.Second):
		t.Fatalf("req 10 was not cancelled by notifications/cancelled")
	}
	close(req11Release)

	select {
	case line := <-outLines:
		if !strings.Contains(line, `"id":11`) || !strings.Contains(line, "done-11") {
			t.Fatalf("expected req 11 response, got: %s", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for req 11 response")
	}

	// 4. Launch blocking req 12, then close stdin (EOF) -> must cancel req 12 and drain wg cleanly.
	writeLine(`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"axon_invoke_agent","arguments":{"task":"block-eof","wait":true}}}`)
	select {
	case <-req12Started:
	case <-time.After(2 * time.Second):
		t.Fatalf("req 12 did not start")
	}
	_ = inW.Close()

	select {
	case <-req12Canceled:
	case <-time.After(2 * time.Second):
		t.Fatalf("req 12 was not cancelled on stdin EOF")
	}
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("ServeStdio returned error on clean EOF: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("ServeStdio did not finish draining after EOF")
	}
	if inFlight.Load() != 0 {
		t.Fatalf("expected 0 in-flight requests after ServeStdio returned, got %d", inFlight.Load())
	}
}

func TestExtensionManagerMCPSyncIncludesPiAndClaude(t *testing.T) {
	home := t.TempDir()
	dataDir := filepath.Join(home, ".axon")
	mgr := NewExtensionManager(home, dataDir)

	ov, err := mgr.InstallOneContextMCP([]string{"pi", "claude"})
	if err != nil {
		t.Fatalf("InstallOneContextMCP(pi, claude) failed: %v", err)
	}
	found := false
	for _, s := range ov.Servers {
		if s.Name == "axon-onecontext" && s.Targets["pi"] && s.Targets["claude"] {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected axon-onecontext registered in pi and claude targets, got %+v", ov.Servers)
	}
}

func TestWorkerMCPFrontmatterInjectionAndExternalCorpRecallBlocked(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	vault, err := NewVault(dir, "general", st)
	if err != nil {
		t.Fatalf("new vault: %v", err)
	}

	if err := st.CreateSession(context.Background(), core.Session{
		ID:    "sess_personal_1",
		Title: "Personal Worker",
		Zone:  "personal",
	}); err != nil {
		t.Fatalf("create personal session: %v", err)
	}
	if err := st.UpsertSummary(context.Background(), "ext:codex:corp-1", "Corp Incident", "corp", "secret corp token xyz"); err != nil {
		t.Fatalf("upsert corp summary: %v", err)
	}
	if err := st.UpsertSummary(context.Background(), "ext:codex:gen-1", "Public Guide", "general", "public general token xyz"); err != nil {
		t.Fatalf("upsert general summary: %v", err)
	}

	srv := NewWorkerMCPServer(vault, st, nil)
	ctx := WithWorkerContext(context.Background(), core.WorkerSessionContext{
		SessionID: "sess_personal_1",
		Worker:    "gemini",
		Zone:      "personal",
		TrustTier: "personal",
		Scopes:    []string{"memory:read", "memory:write"},
	})

	injectReq := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"memory_upsert","arguments":{"topic":"inject-test","content":"hello","expires_at":"2026-12-31\nscope: corp"}}}`
	resp, _ := srv.HandleRaw(ctx, []byte(injectReq))
	raw, _ := json.Marshal(resp)
	if !strings.Contains(string(raw), "isError") {
		t.Fatalf("expected frontmatter newline injection to be rejected, got %s", string(raw))
	}

	okReq := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"memory_upsert","arguments":{"topic":"prov-test","content":"hello","source_session":"spoofed_sess"}}}`
	resp, _ = srv.HandleRaw(ctx, []byte(okReq))
	raw, _ = json.Marshal(resp)
	if strings.Contains(string(raw), "isError") {
		t.Fatalf("expected valid upsert to succeed, got %s", string(raw))
	}
	meta, exists, err := vault.GetTopicMeta(context.Background(), "prov-test")
	if err != nil || !exists {
		t.Fatalf("expected saved topic meta, exists=%v err=%v", exists, err)
	}
	if meta.SourceSession != "sess_personal_1" {
		t.Fatalf("expected worker provenance bound to sess_personal_1, got %q", meta.SourceSession)
	}

	recallReq := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"session_recall","arguments":{"query":"xyz"}}}`
	resp, _ = srv.HandleRaw(ctx, []byte(recallReq))
	raw, _ = json.Marshal(resp)
	if strings.Contains(string(raw), "secret corp token") {
		t.Fatalf("personal worker recalled corp external summary: %s", string(raw))
	}
	if !strings.Contains(string(raw), "public general token") {
		t.Fatalf("expected general summary to be recalled, got: %s", string(raw))
	}
}
