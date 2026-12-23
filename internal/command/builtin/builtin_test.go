package builtin

import (
	"context"
	"testing"

	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/core"
)

type fakeTodoSvc struct {
	items   []core.TodoItem
	lastReq core.TodoExtractRequest
}

func (f *fakeTodoSvc) ListTodos(context.Context, string, string) ([]core.TodoItem, error) {
	return f.items, nil
}
func (f *fakeTodoSvc) ExtractAndCreateTodos(_ context.Context, req core.TodoExtractRequest) ([]core.TodoItem, error) {
	f.lastReq = req
	return []core.TodoItem{{ID: "td_1", Title: req.Text, Status: core.TodoStatusTodo}}, nil
}

type fakeOutboundSvc struct {
	chats      []core.OutboundChatOption
	lastCaller core.OutboundCaller
	lastReq    core.OutboundSendReq
	sendCalls  int
}

func (f *fakeOutboundSvc) SendOutbound(_ context.Context, caller core.OutboundCaller, req core.OutboundSendReq) (core.OutboundSendResult, error) {
	f.sendCalls++
	f.lastCaller = caller
	f.lastReq = req
	status := core.OutboundStatusSent
	if req.DryRun {
		status = core.OutboundStatusDryRun
	} else if caller.Constraints.RequireApproval {
		status = core.OutboundStatusPendingApproval
	}
	return core.OutboundSendResult{
		Status:       status,
		Identity:     req.Identity,
		TargetType:   req.TargetType,
		TargetID:     req.TargetID,
		ApprovalID:   "apv_test_1",
		MessageID:    "om_test_1",
		PolicyAction: "require_approval",
		PolicyReason: "caller_constraint_require_approval",
	}, nil
}

func (f *fakeOutboundSvc) ListOutboundChats(context.Context, string) ([]core.OutboundChatOption, string, error) {
	return f.chats, "", nil
}

func mkReq(origin core.Origin, verifiedOwner bool) command.Request {
	aud := core.AudiencePrivateOwner
	if origin.IsSharedGroup() {
		aud = core.AudienceSharedGroup
	} else if origin == core.OriginFeishuWorkspace {
		aud = core.AudienceWorkspace
	}
	return command.Request{
		Meta: core.ExecutionMeta{
			RequestID: "req_1",
			Principal: core.Principal{
				ActorID:  "ou_owner",
				Origin:   origin,
				Verified: verifiedOwner,
				IsOwner:  verifiedOwner,
			},
			InputAudience:  aud,
			OutputAudience: aud,
		},
	}
}

func TestBuiltinTodoUnifiedTriggersAndURLPreservation(t *testing.T) {
	reg := command.NewRegistry()
	svc := &fakeTodoSvc{items: []core.TodoItem{{ID: "td_0", Title: "已有待办"}}}
	if err := RegisterTodo(reg, svc); err != nil {
		t.Fatalf("RegisterTodo: %v", err)
	}

	// 1. DM empty `/todo` & `/todos` & `我的待办` -> todo.list (Sync, DMOnly)
	for _, in := range []string{"/todo", "/todos", "/待办", "待办", "我的待办", "/axon todos"} {
		res := reg.Execute(context.Background(), mkReq(core.OriginFeishuDM, true), in)
		if res.Status != command.MatchMatched || res.ViewKind != ViewKindTodoList || res.OutputAudience != core.AudiencePrivateOwner {
			t.Fatalf("input %q: expected todo.list DMOnly, got %+v", in, res)
		}
	}

	// 2. Punctuation + URL preservation `/todo:https://example.com/a/b` & `/axon，待办，检查上线`
	res := reg.Execute(context.Background(), mkReq(core.OriginFeishuDM, true), "/todo:https://example.com/a/b")
	if res.Status != command.MatchMatched || res.ViewKind != ViewKindTodoCreated {
		t.Fatalf("expected URL todo created, got %+v", res)
	}
	if svc.lastReq.Text != "https://example.com/a/b" {
		t.Fatalf("URL mangled: got %q", svc.lastReq.Text)
	}

	res = reg.Execute(context.Background(), mkReq(core.OriginFeishuGlobalSearch, true), "/axon，待办，检查上线")
	if res.Status != command.MatchMatched || res.ViewKind != ViewKindTodoCreated || res.OutputAudience != core.AudiencePrivateOwner {
		t.Fatalf("expected /axon todo created with DMOnly, got %+v", res)
	}
	if svc.lastReq.Text != "检查上线" {
		t.Fatalf("unexpected text: %q", svc.lastReq.Text)
	}

	// 3. Shared group bare `待办：xxx` (no leading slash) must NOT fire!
	bareGrp := reg.Resolve(mkReq(core.OriginFeishuBotGroup, true), "待办：大家填一下表格")
	if bareGrp.Status != command.MatchNoMatch {
		t.Fatalf("bare Chinese todo in shared group must be NoMatch, got %+v", bareGrp)
	}

	// 4. Shared group empty `/todo` extracts from group context (not list).
	grpEmpty := reg.Resolve(mkReq(core.OriginFeishuBotGroup, true), "/todo")
	if grpEmpty.Status != command.MatchMatched || grpEmpty.Plan.Action != "todo.extract" || !grpEmpty.Plan.NeedsGroupContext {
		t.Fatalf("expected shared group /todo -> todo.extract with NeedsGroupContext, got %+v", grpEmpty)
	}

	// 5. Non-owner rejected with MatchDenied (fail-closed).
	denied := reg.Resolve(mkReq(core.OriginFeishuDM, false), "/todos")
	if denied.Status != command.MatchDenied || denied.ErrorCode != "OWNER_REQUIRED" {
		t.Fatalf("expected MatchDenied for unverified caller, got %+v", denied)
	}
}

func TestBuiltinSendGuardrailsAndExplainZeroSideEffects(t *testing.T) {
	reg := command.NewRegistry()
	outSvc := &fakeOutboundSvc{
		chats: []core.OutboundChatOption{
			{ChatID: "oc_review_1", Name: "Acme Code Review"},
		},
	}
	if err := RegisterSend(reg, outSvc); err != nil {
		t.Fatalf("RegisterSend: %v", err)
	}
	if err := RegisterExplain(reg); err != nil {
		t.Fatalf("RegisterExplain: %v", err)
	}

	// 1. `/explain /send --as bot --to "Acme Code Review" 辛苦看下` MUST NOT call OutboundService!
	expRes := reg.Execute(context.Background(), mkReq(core.OriginWeb, true), `/explain /send --as bot --to "Acme Code Review" 辛苦看下`)
	if expRes.Status != command.MatchMatched || expRes.ViewKind != ViewKindExplain {
		t.Fatalf("expected explain matched, got %+v", expRes)
	}
	if outSvc.sendCalls != 0 {
		t.Fatalf("expected /explain to have ZERO side effects, got sendCalls=%d", outSvc.sendCalls)
	}

	// 2. Natural language `/axon send 是哪个模块实现的？` in group -> NoMatch (NOT hijacked!).
	nl := reg.Resolve(mkReq(core.OriginFeishuBotGroup, true), "/axon send 是哪个模块实现的？")
	if nl.Status != command.MatchNoMatch {
		t.Fatalf("expected natural language /axon send to be NoMatch, got %+v", nl)
	}

	// 3. Explicit `/axon send --as bot --to oc_1 hi` in shared group -> MatchDenied (NEVER falls back to Prompt!).
	grpDenied := reg.Resolve(mkReq(core.OriginFeishuBotGroup, true), "/axon send --as bot --to oc_1 hi")
	if grpDenied.Status != command.MatchDenied || grpDenied.ErrorCode != "ORIGIN_NOT_ALLOWED" {
		t.Fatalf("expected MatchDenied in shared group, got %+v", grpDenied)
	}

	// 4. Web owner `/send --as bot --to "Acme Code Review" hi` -> resolves chat name cleanly!
	sendRes := reg.Execute(context.Background(), mkReq(core.OriginWeb, true), `/send --as bot --to "Acme Code Review" hi`)
	if sendRes.Status != command.MatchMatched || sendRes.ViewKind != ViewKindOutboundResult {
		t.Fatalf("expected send matched, got %+v", sendRes)
	}
	if outSvc.lastReq.TargetID != "oc_review_1" || outSvc.lastReq.Identity != core.OutboundIdentityBot || outSvc.lastReq.Text != "hi" {
		t.Fatalf("unexpected outbound req: %+v", outSvc.lastReq)
	}

	// 5. Missing text -> MatchInvalid (never falls back to Prompt!).
	bad := reg.Resolve(mkReq(core.OriginWeb, true), `/send --to oc_1`)
	if bad.Status != command.MatchInvalid || bad.ErrorCode != "MISSING_TEXT" {
		t.Fatalf("expected MatchInvalid/MISSING_TEXT, got %+v", bad)
	}

	// 6. P1-4: Invalid boolean value `--dry-run=yes` MUST return MatchInvalid and NEVER call OutboundService!
	callsBefore := outSvc.sendCalls
	badBool := reg.Execute(context.Background(), mkReq(core.OriginWeb, true), `/send --to oc_1 --dry-run=yes hi`)
	if badBool.Status != command.MatchInvalid || outSvc.sendCalls != callsBefore {
		t.Fatalf("expected MatchInvalid and zero outbound calls for --dry-run=yes, got res=%+v calls=%d", badBool, outSvc.sendCalls)
	}
}

type fakeMemorySvc struct {
	notes   []MemoryEntry
	upserts []MemoryUpsertInput
}

func (f *fakeMemorySvc) ListMemory(context.Context, string) ([]MemoryEntry, error) {
	return f.notes, nil
}
func (f *fakeMemorySvc) UpsertMemory(_ context.Context, req MemoryUpsertInput) error {
	f.upserts = append(f.upserts, req)
	return nil
}

type fakeWorldCaseSvc struct {
	cases []core.Case
	byID  map[string]core.CaseDetail
}

func (f *fakeWorldCaseSvc) ListWorldCases(_ context.Context, filter core.CaseFilter) ([]core.Case, error) {
	var out []core.Case
	for _, c := range f.cases {
		if filter.SourceChatID != "" && c.SourceChatID != filter.SourceChatID {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}
func (f *fakeWorldCaseSvc) GetWorldCaseDetail(_ context.Context, id string) (core.CaseDetail, error) {
	return f.byID[id], nil
}
func (f *fakeWorldCaseSvc) CreateWorldCase(_ context.Context, c core.Case) (core.Case, error) {
	c.ID = "case_new_1"
	f.cases = append(f.cases, c)
	return c, nil
}
func (f *fakeWorldCaseSvc) ResolveWorldCase(_ context.Context, id string, st core.CaseStatus, _ string) (core.Case, error) {
	c := f.byID[id].Case
	c.Status = st
	return c, nil
}

func TestBuiltinMemoCaseAndCrossGroupIsolation(t *testing.T) {
	reg := command.NewRegistry()
	memSvc := &fakeMemorySvc{notes: []MemoryEntry{{Topic: "axon-rules", Scope: "corp", Content: "rule1"}}}
	worldSvc := &fakeWorldCaseSvc{
		cases: []core.Case{
			{ID: "case_priv", Title: "私密事项", Audience: core.WorldAudiencePrivate, SourceChatID: "oc_dm"},
			{ID: "case_grp_a", Title: "A群事项", Audience: core.WorldAudiencePublicGroup, SourceChatID: "oc_grp_a"},
		},
		byID: map[string]core.CaseDetail{
			"case_priv":  {Case: core.Case{ID: "case_priv", Title: "私密事项", Audience: core.WorldAudiencePrivate, SourceChatID: "oc_dm"}},
			"case_grp_a": {Case: core.Case{ID: "case_grp_a", Title: "A群事项", Audience: core.WorldAudiencePublicGroup, SourceChatID: "oc_grp_a"}},
		},
	}

	if err := RegisterMemo(reg, memSvc); err != nil {
		t.Fatalf("RegisterMemo: %v", err)
	}
	if err := RegisterCase(reg, worldSvc); err != nil {
		t.Fatalf("RegisterCase: %v", err)
	}

	// 1. /a memo save appends into OneMemory with DMOnly output audience.
	mRes := reg.Execute(context.Background(), mkReq(core.OriginFeishuBotGroup, true), "/a memo --topic my-notes 记住这个排查要点")
	if mRes.Status != command.MatchMatched || mRes.ViewKind != ViewKindMemorySaved || mRes.OutputAudience != core.AudiencePrivateOwner {
		t.Fatalf("expected /a memo saved DMOnly, got %+v", mRes)
	}
	if len(memSvc.upserts) != 1 || !memSvc.upserts[0].Append || memSvc.upserts[0].Topic != "my-notes" {
		t.Fatalf("unexpected memo upsert: %+v", memSvc.upserts)
	}

	// 2. Natural language `/a case 分析一下这个问题` -> NoMatch!
	nlCase := reg.Resolve(mkReq(core.OriginFeishuBotGroup, true), "/a case 分析一下这个问题")
	if nlCase.Status != command.MatchNoMatch {
		t.Fatalf("expected natural language /a case to be NoMatch, got %+v", nlCase)
	}

	// 3. Cross-group `/a case brief case_priv` from shared group -> MatchDenied (audience isolated)!
	grpReq := mkReq(core.OriginFeishuBotGroup, true)
	grpReq.Meta.SourceChatID = "oc_grp_a"
	privBrief := reg.Execute(context.Background(), grpReq, "/a case brief case_priv")
	if privBrief.Status != command.MatchDenied || privBrief.ErrorCode != "CASE_AUDIENCE_ISOLATED" {
		t.Fatalf("expected CASE_AUDIENCE_ISOLATED, got %+v", privBrief)
	}

	// 4. Same-group `/a case brief case_grp_a` succeeds!
	sameBrief := reg.Execute(context.Background(), grpReq, "/a case brief case_grp_a")
	if sameBrief.Status != command.MatchMatched || sameBrief.ViewKind != ViewKindCaseDetail {
		t.Fatalf("expected same-group brief matched, got %+v", sameBrief)
	}

	// 4b. Cross-group `/a case resolve case_priv` from shared group -> MatchDenied!
	privResolve := reg.Execute(context.Background(), grpReq, "/a case resolve case_priv 已修复")
	if privResolve.Status != command.MatchDenied || privResolve.ErrorCode != "CASE_AUDIENCE_ISOLATED" {
		t.Fatalf("expected CASE_AUDIENCE_ISOLATED on cross-group resolve, got %+v", privResolve)
	}

	// 5. Quote-only `/memo` with HasQuote=true passes Resolve before lazy quote fetch.
	quoteReq := mkReq(core.OriginFeishuDM, true)
	quoteReq.HasQuote = true
	if r := reg.Resolve(quoteReq, "/memo"); r.Status != command.MatchMatched {
		t.Fatalf("expected quote-only /memo to pass Resolve when HasQuote=true, got %+v", r)
	}
}
