package custom

import (
	"context"
	"strings"
	"testing"

	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/core"
)

type fakeCustomRunner struct {
	last DispatchRequest
	runs int
}

func (f *fakeCustomRunner) DispatchCustomCommand(_ context.Context, _ command.Request, d DispatchRequest) (DispatchResult, error) {
	f.runs++
	f.last = d
	return DispatchResult{SessionID: "sess_custom_1", Summary: "ok"}, nil
}

func ownerRequest(origin core.Origin) command.Request {
	return command.Request{
		Meta: core.ExecutionMeta{
			RequestID: "req_c1",
			Principal: core.Principal{
				ActorID:  "ou_owner",
				Origin:   origin,
				Verified: true,
				IsOwner:  true,
			},
			InputAudience:  core.AudiencePrivateOwner,
			OutputAudience: core.AudiencePrivateOwner,
		},
		SessionID: "sess_parent",
	}
}

func TestCustomCommandSaveReloadDeliveryAndGroupSlashA(t *testing.T) {
	reg := command.NewRegistry()
	runner := &fakeCustomRunner{}
	mgr := NewManager(t.TempDir(), reg, runner, func() []string { return []string{"review", "rsi"} })
	if err := mgr.RegisterRunAndReload(); err != nil {
		t.Fatalf("RegisterRunAndReload: %v", err)
	}

	// 1. Save a conflict-free private custom command `postmortem`.
	saved, warnings, err := mgr.Save(Manifest{
		Name:              "postmortem",
		Aliases:           []string{"复盘"},
		Summary:           "生成故障复盘",
		Target:            "preset:tech-writer",
		NeedsGroupContext: true,
		Delivery:          DeliveryPrivate,
		Template:          "请输出复盘：{{args}}",
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if !saved.TopLevelActive || len(warnings) != 0 || saved.Delivery != DeliveryPrivate {
		t.Fatalf("expected active private shortcut, got saved=%+v warnings=%v", saved, warnings)
	}

	// 2. Direct top-level `/postmortem` works in DM/Web.
	res := reg.Execute(context.Background(), ownerRequest(core.OriginWeb), "/postmortem 排查超时")
	if res.Status != command.MatchMatched || runner.runs != 1 || !strings.Contains(runner.last.Prompt, "排查超时") {
		t.Fatalf("expected top-level /postmortem executed, got res=%+v last=%+v", res, runner.last)
	}

	// 3. In non-bot groups, `/a postmortem ...` directly invokes the custom command (no `/axon run` required),
	//    while natural language `/a run 一下单测` still falls through cleanly!
	nlRun := reg.Resolve(ownerRequest(core.OriginFeishuGlobalSearch), "/a run 一下单测")
	if nlRun.Status != command.MatchNoMatch {
		t.Fatalf("expected natural language /a run 一下单测 to be NoMatch, got %+v", nlRun)
	}
	directGrp := reg.Execute(context.Background(), ownerRequest(core.OriginFeishuGlobalSearch), "/a postmortem 线上报错")
	if directGrp.Status != command.MatchMatched || runner.runs != 2 || directGrp.OutputAudience != core.AudiencePrivateOwner {
		t.Fatalf("expected /a postmortem matched privately, got %+v", directGrp)
	}

	// 4. Conflicting custom command `review` disables top-level shortcut with a warning while staying callable via `/run review`.
	saved2, warnings2, err := mgr.Save(Manifest{
		Name:     "review",
		Summary:  "自定义审查",
		Template: "审查：{{args}}",
	})
	if err != nil {
		t.Fatalf("Save conflicting: %v", err)
	}
	if saved2.TopLevelActive || len(warnings2) == 0 {
		t.Fatalf("expected conflict warning and TopLevelActive=false, got saved=%+v warnings=%v", saved2, warnings2)
	}
	runRes := reg.Execute(context.Background(), ownerRequest(core.OriginWeb), "/run review PR #12")
	if runRes.Status != command.MatchMatched || runner.runs != 3 {
		t.Fatalf("expected /run review to still work despite shortcut conflict, got %+v", runRes)
	}

	// 5. Alias-only conflict preserves TopLevelActive=true while recording ConflictWarning.
	saved3, warnings3, err := mgr.Save(Manifest{
		Name:     "standup",
		Aliases:  []string{"rsi", "站会"},
		Summary:  "每日站会汇总",
		Template: "总结：{{args}}",
	})
	if err != nil {
		t.Fatalf("Save alias-conflicting: %v", err)
	}
	if !saved3.TopLevelActive || !strings.Contains(saved3.ConflictWarning, "别名 /rsi 冲突") {
		t.Fatalf("expected TopLevelActive=true with alias conflict warning, got saved=%+v warnings=%v", saved3, warnings3)
	}

	// 6. Single `delivery` field round-trip and privacy boundary enforcement.
	savedThread, _, err := mgr.Save(Manifest{
		Name:     "tldr",
		Summary:  "群话题精简总结",
		Target:   "worker:pi",
		Delivery: DeliveryThreadAuto,
		Template: "总结：{{args}}",
	})
	if err != nil {
		t.Fatalf("Save tldr: %v", err)
	}
	if savedThread.Delivery != DeliveryThreadAuto {
		t.Fatalf("unexpected saved delivery: %+v", savedThread)
	}
	grpReq := ownerRequest(core.OriginFeishuBotGroup)
	grpReq.Meta.InputAudience = core.AudienceSharedGroup
	grpReq.Meta.OutputAudience = core.AudienceSharedGroup
	tldrRes := reg.Execute(context.Background(), grpReq, "/a --confirm tldr 关键结论")
	if tldrRes.Status != command.MatchMatched || tldrRes.OutputAudience != core.AudienceSharedGroup {
		t.Fatalf("expected shared-group audience for /a tldr, got %+v", tldrRes)
	}
	if runner.last.Delivery != DeliveryThreadConfirm {
		t.Fatalf("expected --confirm to override delivery to thread_confirm, got %+v", runner.last)
	}

	// target:super must ALWAYS force DeliveryPrivate even if thread_auto was requested!
	savedSec, _, err := mgr.Save(Manifest{
		Name:     "secretbrief",
		Summary:  "私密总结",
		Target:   "super",
		Delivery: DeliveryThreadAuto,
		Template: "私密分析：{{args}}",
	})
	if err != nil {
		t.Fatalf("Save secretbrief: %v", err)
	}
	if savedSec.Delivery != DeliveryPrivate {
		t.Fatalf("expected target:super to force delivery=private, got %+v", savedSec)
	}
	secRes := reg.Execute(context.Background(), grpReq, "/a --as-user secretbrief 内部数据")
	if secRes.Status != command.MatchMatched || secRes.OutputAudience != core.AudiencePrivateOwner || runner.last.Delivery != DeliveryPrivate {
		t.Fatalf("super custom command must stay private, got res=%+v last=%+v", secRes, runner.last)
	}

	// 7. Legacy 4-field frontmatter files on disk are cleanly normalized into single Delivery.
	legacyMD := "---\nname: legacy_cmd\nsummary: Legacy\nvisibility: in_place\nreply_mode: thread_confirm\nreply_identity: user\n---\nBody {{args}}\n"
	parsedLegacy, err := ParseMarkdown("legacy_cmd", legacyMD)
	if err != nil {
		t.Fatalf("ParseMarkdown legacy: %v", err)
	}
	if parsedLegacy.Delivery != DeliveryThreadConfirm {
		t.Fatalf("expected legacy reply_mode=thread_confirm normalized to thread_confirm, got %q", parsedLegacy.Delivery)
	}
	formatted := FormatMarkdown(parsedLegacy)
	if !strings.Contains(formatted, "delivery: thread_confirm") || strings.Contains(formatted, "visibility:") || strings.Contains(formatted, "reply_mode:") {
		t.Fatalf("expected FormatMarkdown to emit only canonical delivery field, got:\n%s", formatted)
	}

	// 8. P0-1 regression: legacy `output: todo` / `output: memo` with `visibility: in_place` MUST normalize to private!
	for _, outKind := range []string{"todo", "memo"} {
		md := "---\nname: priv_" + outKind + "\nsummary: Legacy private\nvisibility: in_place\noutput: " + outKind + "\n---\nBody {{args}}\n"
		parsed, pErr := ParseMarkdown("priv_"+outKind, md)
		if pErr != nil {
			t.Fatalf("ParseMarkdown legacy %s: %v", outKind, pErr)
		}
		if parsed.Delivery != DeliveryPrivate {
			t.Fatalf("legacy output=%s must normalize to private (never public thread_auto), got %q", outKind, parsed.Delivery)
		}
	}

	// 9. P0-2 regression: `@Axon` (`--as-bot`) MUST NOT bypass `delivery: thread_confirm`!
	if _, _, err := mgr.Save(Manifest{
		Name:     "confirmcmd",
		Summary:  "需确认的自定义命令",
		Delivery: DeliveryThreadConfirm,
		Template: "确认发送：{{args}}",
	}); err != nil {
		t.Fatalf("Save confirmcmd: %v", err)
	}
	botBypassRes := reg.Execute(context.Background(), grpReq, "/a --as-bot confirmcmd 请确认")
	if botBypassRes.Status != command.MatchMatched || runner.last.Delivery != DeliveryThreadConfirm {
		t.Fatalf("expected --as-bot NOT to weaken delivery=thread_confirm, got res=%+v last=%+v", botBypassRes, runner.last)
	}
}
