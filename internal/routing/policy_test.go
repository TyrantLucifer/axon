package routing

import (
	"encoding/json"
	"strings"
	"testing"
)

func samplePolicy() Policy {
	return Policy{
		GuardrailMode:         GuardrailWarn,
		DefaultCorpEngine:     "pi",
		DefaultPersonalEngine: "codex",
		NaturalRules:          "遇到复杂架构设计与深度重构优先派给 codex；飞书群内排障与内部数据查询优先派给 pi。",
		Engines: map[string]EngineProfile{
			"pi": {
				Name:      "pi",
				TrustTier: TrustTierCorp,
				Specialty: "内部排障、飞书文档与企业数据检索",
				Enabled:   true,
			},
			"deepseek": {
				Name:      "deepseek",
				TrustTier: TrustTierCorp,
				Specialty: "企业内部代码分析与长文本推理",
				Enabled:   true,
			},
			"codex": {
				Name:      "codex",
				TrustTier: TrustTierPersonal,
				Specialty: "深度写码与重构",
				Enabled:   true,
			},
			"claude": {
				Name:      "claude",
				TrustTier: TrustTierPersonal,
				Specialty: "复杂调试与架构设计",
				Enabled:   false,
			},
		},
		QuickRules: []QuickRule{
			{
				ID:              "rule_alert",
				Name:            "内部排障",
				MatchSource:     "feishu_alert",
				MatchKeywords:   []string{"告警", "panic", "超时"},
				TargetZone:      ZoneCorp,
				PreferredEngine: "deepseek",
				StrictLock:      true,
			},
			{
				ID:              "rule_oss",
				Name:            "开源项目写码",
				MatchProjectID:  "proj_oss",
				TargetZone:      ZonePersonal,
				PreferredEngine: "codex",
			},
			{
				ID:              "rule_feishu_group",
				Name:            "群聊总结",
				MatchSource:     "feishu_group",
				TargetZone:      ZoneCorp,
				PreferredEngine: "pi",
			},
		},
	}
}

func TestNormalizeDefaultsToWarn(t *testing.T) {
	var empty Policy
	norm := empty.Normalized()
	if norm.GuardrailMode != GuardrailWarn {
		t.Fatalf("expected empty Policy.GuardrailMode to default to %q, got %q", GuardrailWarn, norm.GuardrailMode)
	}
	if NormalizeGuardrailMode("unknown") != GuardrailWarn {
		t.Fatalf("expected unknown guardrail mode to default to warn")
	}
	if NormalizeGuardrailMode("OFF") != GuardrailOff {
		t.Fatalf("expected OFF to normalize to off")
	}
	if NormalizeGuardrailMode(" strict ") != GuardrailStrict {
		t.Fatalf("expected strict to normalize to strict")
	}
}

func TestEvaluateFeishuDefaultsToCorp(t *testing.T) {
	pol := samplePolicy()
	res := Evaluate(pol, EvalRequest{
		Surface:          "feishu_dm",
		PromptText:       "帮我看一下今天的日程",
		AvailableEngines: []string{"pi", "codex", "deepseek"},
	})
	if res.EffectiveZone != ZoneCorp {
		t.Fatalf("expected Feishu surface to default to corp zone, got %q", res.EffectiveZone)
	}
	if res.RecommendedEngine != "pi" {
		t.Fatalf("expected default corp engine pi, got %q", res.RecommendedEngine)
	}
	if res.GuardAction != GuardAllow {
		t.Fatalf("expected allow, got %q (%s)", res.GuardAction, res.GuardMessage)
	}
	if !strings.Contains(res.Reason, "飞书企业上下文") {
		t.Fatalf("expected Chinese Feishu context reason, got %q", res.Reason)
	}
}

func TestEvaluateQuickRulesPrecedenceAndMatching(t *testing.T) {
	pol := samplePolicy()

	// 1. Source + Keyword match (including alias "feishu-auto-alert" -> "feishu_alert")
	res := Evaluate(pol, EvalRequest{
		Surface:          "feishu-auto-alert",
		PromptText:       "线上服务出现 PANIC 异常",
		AvailableEngines: []string{"pi", "deepseek", "codex"},
	})
	if res.MatchedRuleID != "rule_alert" || res.EffectiveZone != ZoneCorp || res.RecommendedEngine != "deepseek" {
		t.Fatalf("expected rule_alert to match and pick deepseek, got %+v", res)
	}
	if res.Reason != "命中规则「内部排障」" {
		t.Fatalf("unexpected reason: %q", res.Reason)
	}

	// 2. Source matches feishu_alert, but keyword does NOT match -> rule_alert skipped, falls back to Feishu default.
	resNoKw := Evaluate(pol, EvalRequest{
		Surface:          "feishu_alert",
		PromptText:       "一切正常运行中",
		AvailableEngines: []string{"pi", "deepseek", "codex"},
	})
	if resNoKw.MatchedRuleID != "" {
		t.Fatalf("expected rule_alert NOT to match without keyword, got %+v", resNoKw)
	}
	if resNoKw.EffectiveZone != ZoneCorp || resNoKw.RecommendedEngine != "pi" {
		t.Fatalf("expected Feishu default corp engine pi, got %+v", resNoKw)
	}

	// 3. ProjectID match overrides Web general default.
	resProj := Evaluate(pol, EvalRequest{
		Surface:          "web",
		ProjectID:        "proj_oss",
		AvailableEngines: []string{"pi", "codex"},
	})
	if resProj.MatchedRuleID != "rule_oss" || resProj.EffectiveZone != ZonePersonal || resProj.RecommendedEngine != "codex" {
		t.Fatalf("expected rule_oss to match proj_oss -> personal/codex, got %+v", resProj)
	}
}

func TestEvaluateGuardrailWarnStrictOffAndLocks(t *testing.T) {
	pol := samplePolicy()

	// A. Default "warn" mode: explicit personal engine in corp context warns cleanly & keeps user's choice.
	resWarn := Evaluate(pol, EvalRequest{
		Surface:          "feishu_group",
		ExplicitEngine:   "codex",
		AvailableEngines: []string{"pi", "codex"},
	})
	if resWarn.EffectiveZone != ZoneCorp {
		t.Fatalf("expected corp zone, got %q", resWarn.EffectiveZone)
	}
	if resWarn.GuardAction != GuardWarn {
		t.Fatalf("expected warn in default mode, got %+v", resWarn)
	}
	if resWarn.RecommendedEngine != "codex" {
		t.Fatalf("warn mode must respect user's manual choice codex, got %q", resWarn.RecommendedEngine)
	}
	if !strings.Contains(resWarn.GuardMessage, "codex") || !strings.Contains(resWarn.GuardMessage, "合规提醒") {
		t.Fatalf("expected friendly Chinese warning mentioning codex, got %q", resWarn.GuardMessage)
	}

	// B. Matched QuickRule with StrictLock=true blocks personal engine even when policy GuardrailMode=="warn".
	resRuleLock := Evaluate(pol, EvalRequest{
		Surface:          "feishu_alert",
		PromptText:       "触发告警排查",
		ExplicitEngine:   "codex",
		AvailableEngines: []string{"pi", "deepseek", "codex"},
	})
	if resRuleLock.GuardAction != GuardBlock {
		t.Fatalf("expected block when matched QuickRule.StrictLock=true, got %+v", resRuleLock)
	}
	if resRuleLock.RecommendedEngine != "pi" {
		t.Fatalf("expected corp fallback pi when blocked, got %q", resRuleLock.RecommendedEngine)
	}
	if !strings.Contains(resRuleLock.GuardMessage, "严格合规锁定") {
		t.Fatalf("expected strict lock block message, got %q", resRuleLock.GuardMessage)
	}

	// C. ProjectStrictLock=true blocks personal engine even when GuardrailMode=="off".
	polOff := samplePolicy()
	polOff.GuardrailMode = GuardrailOff
	resProjLock := Evaluate(polOff, EvalRequest{
		Surface:           "web",
		ProjectID:         "proj_internal",
		ProjectZone:       ZoneCorp,
		ProjectStrictLock: true,
		ExplicitEngine:    "codex",
		AvailableEngines:  []string{"pi", "codex"},
	})
	if resProjLock.GuardAction != GuardBlock {
		t.Fatalf("expected block when ProjectStrictLock=true, got %+v", resProjLock)
	}

	// D. GuardrailMode=="off" without any strict lock allows personal engine in corp context silently.
	resOff := Evaluate(polOff, EvalRequest{
		Surface:          "feishu_dm",
		ExplicitEngine:   "codex",
		AvailableEngines: []string{"pi", "codex"},
	})
	if resOff.GuardAction != GuardAllow || resOff.RecommendedEngine != "codex" || resOff.GuardMessage != "" {
		t.Fatalf("expected silent allow in off mode, got %+v", resOff)
	}

	// E. Global GuardrailMode=="strict" blocks personal engine in any corp context.
	polStrict := samplePolicy()
	polStrict.GuardrailMode = GuardrailStrict
	resStrict := Evaluate(polStrict, EvalRequest{
		Surface:          "feishu_dm",
		ExplicitEngine:   "codex",
		AvailableEngines: []string{"deepseek", "codex"},
	})
	if resStrict.GuardAction != GuardBlock || resStrict.RecommendedEngine != "deepseek" {
		t.Fatalf("expected block with available corp fallback deepseek, got %+v", resStrict)
	}

	// F. Explicit corp engine in corp context is always allowed.
	resCorpOK := Evaluate(polStrict, EvalRequest{
		Surface:          "feishu_dm",
		ExplicitEngine:   "pi",
		AvailableEngines: []string{"pi", "codex"},
	})
	if resCorpOK.GuardAction != GuardAllow || resCorpOK.RecommendedEngine != "pi" {
		t.Fatalf("expected corp engine pi to be allowed in strict corp context, got %+v", resCorpOK)
	}

	// G. ProjectStrictLock cannot be overridden by a personal QuickRule.
	resLockOverRule := Evaluate(pol, EvalRequest{
		Surface:           "web",
		ProjectID:         "proj_oss",
		ProjectStrictLock: true,
		AvailableEngines:  []string{"pi", "codex"},
	})
	if resLockOverRule.EffectiveZone != ZoneCorp || resLockOverRule.GuardAction != GuardBlock || resLockOverRule.RecommendedEngine != "pi" {
		t.Fatalf("expected ProjectStrictLock to override personal QuickRule and block codex, got %+v", resLockOverRule)
	}

	resLockOverRuleExplicit := Evaluate(pol, EvalRequest{
		Surface:           "web",
		ProjectID:         "proj_oss",
		ProjectStrictLock: true,
		ExplicitEngine:    "codex",
		AvailableEngines:  []string{"pi", "codex"},
	})
	if resLockOverRuleExplicit.EffectiveZone != ZoneCorp || resLockOverRuleExplicit.GuardAction != GuardBlock {
		t.Fatalf("expected ProjectStrictLock to block explicit personal engine even when personal QuickRule matches, got %+v", resLockOverRuleExplicit)
	}
}

func TestEvaluateNaturalRulesAndGeneralFallback(t *testing.T) {
	pol := samplePolicy()
	res := Evaluate(pol, EvalRequest{
		Surface:          "web",
		PromptText:       "帮我写一个小工具",
		AvailableEngines: []string{"pi", "codex"},
	})
	if res.EffectiveZone != ZoneGeneral {
		t.Fatalf("expected general zone for untagged web request, got %q", res.EffectiveZone)
	}
	if res.Reason != "由主脑按自然语言准则路由" {
		t.Fatalf("expected natural language routing reason, got %q", res.Reason)
	}
	if res.RecommendedEngine != "codex" {
		t.Fatalf("expected default personal engine codex in general zone, got %q", res.RecommendedEngine)
	}

	// Corp zone never falls back to a personal engine when no corp engine is available.
	resNoCorp := Evaluate(pol, EvalRequest{
		Surface:          "feishu_dm",
		AvailableEngines: []string{"codex"},
	})
	if resNoCorp.EffectiveZone != ZoneCorp || resNoCorp.RecommendedEngine != "" {
		t.Fatalf("corp zone must never auto-recommend personal engine, got %+v", resNoCorp)
	}
}

func TestRenderPromptSection(t *testing.T) {
	pol := samplePolicy()
	md := RenderPromptSection(pol)

	for _, want := range []string{
		"## 合规与智能路由策略（Routing Policy）",
		"提醒模式（warn）",
		"`pi`",
		"`codex`",
		"**pi**（企业合规 · corp）：内部排障、飞书文档与企业数据检索",
		"**codex**（个人订阅 · personal）：深度写码与重构",
		"**deepseek**（企业合规 · corp）：企业内部代码分析与长文本推理",
		"### 快捷路由规则（Quick Rules）",
		"内部排障",
		"严格锁定",
		"### 自然语言路由准则",
		"深度重构优先派给 codex",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("RenderPromptSection missing %q:\n%s", want, md)
		}
	}
	// Disabled engine (claude) should be excluded.
	if strings.Contains(md, "**claude**") {
		t.Fatalf("disabled engine claude should not appear in prompt section:\n%s", md)
	}
}

func TestPolicyJSONRoundTrip(t *testing.T) {
	pol := samplePolicy()
	raw, err := json.Marshal(pol)
	if err != nil {
		t.Fatalf("marshal policy: %v", err)
	}
	var decoded Policy
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal policy: %v", err)
	}
	if decoded.GuardrailMode != pol.GuardrailMode ||
		decoded.DefaultCorpEngine != pol.DefaultCorpEngine ||
		decoded.DefaultPersonalEngine != pol.DefaultPersonalEngine ||
		decoded.NaturalRules != pol.NaturalRules ||
		len(decoded.Engines) != len(pol.Engines) ||
		len(decoded.QuickRules) != len(pol.QuickRules) {
		t.Fatalf("round-trip mismatch: got %+v want %+v", decoded, pol)
	}
}
