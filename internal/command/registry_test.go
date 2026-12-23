package command

import (
	"context"
	"testing"

	"github.com/TyrantLucifer/axon/internal/core"
)

func ownerReq(origin core.Origin) Request {
	aud := core.AudiencePrivateOwner
	if origin.IsSharedGroup() {
		aud = core.AudienceSharedGroup
	} else if origin == core.OriginFeishuWorkspace {
		aud = core.AudienceWorkspace
	}
	return Request{
		Meta: core.ExecutionMeta{
			RequestID: "req_test",
			Principal: core.Principal{
				ActorID:  "ou_owner",
				Origin:   origin,
				Verified: true,
				IsOwner:  true,
			},
			InputAudience:  aud,
			OutputAudience: aud,
		},
	}
}

func nonOwnerReq(origin core.Origin) Request {
	req := ownerReq(origin)
	req.Meta.Principal.ActorID = "ou_other"
	req.Meta.Principal.IsOwner = false
	return req
}

func TestRegistryFourStateMatchingAndAxonEnvelope(t *testing.T) {
	reg := NewRegistry()
	err := reg.RegisterQuery(Spec{
		Name:                "case",
		Subcommands:         []string{"list", "brief"},
		Group:               "world",
		Summary:             "查询 World Case",
		AllowInAxonPrefix:   true,
		RequireStructInAxon: true,
		Auth:                AuthVerifiedOwner,
		Visibility:          VisibilityWorkspaceOrDM,
	}, func(_ context.Context, _ Request, inv Invocation) (Result, error) {
		return Result{Text: "sub=" + inv.Subcommand + " args=" + inv.Args}, nil
	})
	if err != nil {
		t.Fatalf("RegisterQuery: %v", err)
	}

	// 1. Natural language under `/axon case ...` must NOT be hijacked -> NoMatch!
	res := reg.Resolve(ownerReq(core.OriginFeishuBotGroup), "/axon case 分析一下刚才的问题")
	if res.Status != MatchNoMatch {
		t.Fatalf("expected natural language /axon case to be NoMatch, got %s (%s)", res.Status, res.Message)
	}

	// 2. Structured subcommand `/axon case list` matches cleanly!
	res = reg.Resolve(ownerReq(core.OriginFeishuBotGroup), "/axon case list P1")
	if res.Status != MatchMatched || res.Invocation.Subcommand != "list" || res.Invocation.Args != "P1" || !res.Invocation.ViaAxonPrefix {
		t.Fatalf("expected /axon case list to match, got %+v", res)
	}
	// Output audience must be narrowed to workspace (never shared_group)!
	if res.Plan.TargetAudience != core.AudienceWorkspace {
		t.Fatalf("expected TargetAudience=workspace, got %q", res.Plan.TargetAudience)
	}

	// 3. Non-owner denied -> MatchDenied (must NEVER fall back to NoMatch/Prompt).
	res = reg.Resolve(nonOwnerReq(core.OriginFeishuBotGroup), "/axon case list")
	if res.Status != MatchDenied || res.ErrorCode != "OWNER_REQUIRED" {
		t.Fatalf("expected MatchDenied/OWNER_REQUIRED, got %+v", res)
	}

	// 4. Escaped `\/case list` -> NoMatch with Escaped=true and CleanText="/case list".
	res = reg.Resolve(ownerReq(core.OriginFeishuDM), `\/case list`)
	if res.Status != MatchNoMatch || !res.Invocation.Escaped || res.Invocation.CleanText != "/case list" {
		t.Fatalf("expected escaped NoMatch, got %+v", res)
	}

	// 4b. Escaped `\@rsi` must remain untouched for ParseInlinePresetDirective (Escaped=false).
	res = reg.Resolve(ownerReq(core.OriginFeishuDM), `\@rsi check`)
	if res.Status != MatchNoMatch || res.Invocation.Escaped {
		t.Fatalf("expected \\@rsi not stripped by command kernel, got %+v", res)
	}

	// 5. Filesystem paths never match.
	res = reg.Resolve(ownerReq(core.OriginFeishuDM), "/case/foo/bar")
	if res.Status != MatchNoMatch {
		t.Fatalf("expected path /case/foo/bar to be NoMatch, got %+v", res)
	}
}

func TestParseFlagsQuotedAndEndDelimiter(t *testing.T) {
	spec := Spec{
		Name: "send",
		Flags: []FlagSpec{
			{Name: "as", Type: FlagString, Enum: []string{"bot", "user"}},
			{Name: "to", Type: FlagString, Required: true},
			{Name: "dry-run", Type: FlagBool},
		},
	}

	_, flags, pos, err := ParseFlags(spec, `--as user --to "线上排障群" --dry-run -- --keep-this hello world`)
	if err != nil {
		t.Fatalf("ParseFlags error: %v", err)
	}
	if flags["as"] != "user" || flags["to"] != "线上排障群" || flags["dry-run"] != "true" {
		t.Fatalf("unexpected flags: %+v", flags)
	}
	if pos != "--keep-this hello world" {
		t.Fatalf("unexpected positional: %q", pos)
	}

	// Invalid enum fails deterministically.
	if _, _, _, err := ParseFlags(spec, `--as admin --to oc_1 hi`); err == nil {
		t.Fatal("expected error for invalid --as enum")
	}
	// Missing required flag fails deterministically.
	if _, _, _, err := ParseFlags(spec, `--as bot hi`); err == nil {
		t.Fatal("expected error for missing required --to")
	}
}

func TestStripTransportFlagsBoundarySafe(t *testing.T) {
	rest, override := stripLeadingTransportFlags("--replying about something")
	if override != "" || rest != "--replying about something" {
		t.Fatalf("should not consume --replying prefix, got override=%q rest=%q", override, rest)
	}
	rest, override = stripLeadingTransportFlags("--private   check logs")
	if override != "private" || rest != "check logs" {
		t.Fatalf("expected --private stripped, got override=%q rest=%q", override, rest)
	}
}

func TestCatalogFiltersUnauthorizedAndOutOfScope(t *testing.T) {
	reg := NewRegistry()
	_ = reg.RegisterQuery(Spec{
		Name:           "publiccmd",
		Group:          "general",
		Summary:        "public",
		AllowedOrigins: []core.Origin{core.OriginWeb, core.OriginFeishuDM},
		Auth:           AuthAny,
	}, func(_ context.Context, _ Request, _ Invocation) (Result, error) { return Result{}, nil })
	_ = reg.RegisterQuery(Spec{
		Name:           "ownercmd",
		Group:          "admin",
		Summary:        "owner only",
		AllowedOrigins: []core.Origin{core.OriginWeb},
		Auth:           AuthVerifiedOwner,
	}, func(_ context.Context, _ Request, _ Invocation) (Result, error) { return Result{}, nil })

	webOwner := reg.Catalog(ownerReq(core.OriginWeb).Meta.Principal)
	if len(webOwner) != 2 {
		t.Fatalf("expected 2 commands for web owner, got %d", len(webOwner))
	}
	webGuest := reg.Catalog(nonOwnerReq(core.OriginWeb).Meta.Principal)
	if len(webGuest) != 1 || webGuest[0].Name != "publiccmd" {
		t.Fatalf("expected only publiccmd for web non-owner, got %+v", webGuest)
	}
	dmOwner := reg.Catalog(ownerReq(core.OriginFeishuDM).Meta.Principal)
	if len(dmOwner) != 1 || dmOwner[0].Name != "publiccmd" {
		t.Fatalf("expected only publiccmd for feishu_dm, got %+v", dmOwner)
	}
}

func TestPrivateFlagNarrowsInPlaceVisibility(t *testing.T) {
	req := ownerReq(core.OriginFeishuBotGroup)
	req.Meta.InputAudience = core.AudienceSharedGroup
	req.Meta.OutputAudience = core.AudienceSharedGroup

	aud := ComputeOutputAudience(Spec{Visibility: VisibilityInPlace}, req, Invocation{ReplyOverride: "private"})
	if aud != core.AudiencePrivateOwner {
		t.Fatalf("expected --private to narrow VisibilityInPlace to AudiencePrivateOwner, got %q", aud)
	}
}
