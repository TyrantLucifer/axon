package routing

import (
	"fmt"
	"sort"
	"strings"
)

// EvalRequest describes the runtime context for evaluating a routing policy.
type EvalRequest struct {
	Surface           string   `json:"surface,omitempty"`
	ProjectID         string   `json:"project_id,omitempty"`
	ProjectZone       string   `json:"project_zone,omitempty"`
	ProjectStrictLock bool     `json:"project_strict_lock,omitempty"`
	ExplicitEngine    string   `json:"explicit_engine,omitempty"`
	CurrentZone       string   `json:"current_zone,omitempty"`
	PromptText        string   `json:"prompt_text,omitempty"`
	AvailableEngines  []string `json:"available_engines,omitempty"`
}

// EvalResult represents the compliance-aware routing decision and optional guardrail guidance.
type EvalResult struct {
	EffectiveZone     string `json:"effective_zone"` // "corp" | "personal" | "general"
	RecommendedEngine string `json:"recommended_engine,omitempty"`
	Reason            string `json:"reason"`
	MatchedRuleID     string `json:"matched_rule_id,omitempty"`
	MatchedRuleName   string `json:"matched_rule_name,omitempty"`
	GuardAction       string `json:"guard_action"` // "allow" | "warn" | "block"
	GuardMessage      string `json:"guard_message,omitempty"`
}

// Evaluate applies compliance-aware routing rules with precedence:
//
//	ExplicitEngine > QuickRules (source/project/keywords) > ProjectZone / Surface default (Feishu defaults to corp).
func Evaluate(policy Policy, req EvalRequest) EvalResult {
	p := policy.Normalized()

	matchedRule := matchQuickRules(p.QuickRules, req)

	// 1. Resolve effective zone and context reason.
	effectiveZone := ""
	contextReason := ""
	switch {
	case req.ProjectStrictLock:
		effectiveZone = ZoneCorp
		contextReason = "命中项目企业严格锁定"
	case matchedRule != nil && matchedRule.TargetZone != "":
		effectiveZone = matchedRule.TargetZone
		contextReason = formatRuleReason(matchedRule)
	case NormalizeZone(req.ProjectZone) != "":
		effectiveZone = NormalizeZone(req.ProjectZone)
		contextReason = formatProjectZoneReason(effectiveZone)
	case isFeishuSurface(req.Surface):
		effectiveZone = ZoneCorp
		contextReason = "命中飞书企业上下文"
	case NormalizeZone(req.CurrentZone) != "":
		effectiveZone = NormalizeZone(req.CurrentZone)
		contextReason = formatCurrentZoneReason(effectiveZone)
	default:
		effectiveZone = ZoneGeneral
	}

	if matchedRule != nil && matchedRule.StrictLock && effectiveZone == ZoneGeneral {
		effectiveZone = ZoneCorp
		if contextReason == "" {
			contextReason = formatRuleReason(matchedRule)
		}
	}

	strictLockReason := ""
	switch {
	case req.ProjectStrictLock:
		strictLockReason = "当前项目已开启严格合规锁定"
	case matchedRule != nil && matchedRule.StrictLock:
		strictLockReason = fmt.Sprintf("命中的规则「%s」已开启严格合规锁定", ruleDisplayName(matchedRule))
	case p.GuardrailMode == GuardrailStrict:
		strictLockReason = "全局护栏已设为严格模式（strict）"
	}
	isStrictLocked := strictLockReason != ""

	res := EvalResult{
		EffectiveZone: effectiveZone,
		GuardAction:   GuardAllow,
	}
	if matchedRule != nil {
		res.MatchedRuleID = matchedRule.ID
		res.MatchedRuleName = ruleDisplayName(matchedRule)
	}

	// 2. Precedence 1: Explicit user engine choice.
	if explicit := strings.TrimSpace(req.ExplicitEngine); explicit != "" {
		chosen := canonicalEngineName(p, explicit, req.AvailableEngines)
		res.Reason = fmt.Sprintf("用户显式指定引擎 %s", chosen)
		applyCorpGuardrail(&res, p, chosen, effectiveZone, contextReason, isStrictLocked, strictLockReason, req.AvailableEngines)
		return res
	}

	// 3. Precedence 2: Matched QuickRule.
	if matchedRule != nil {
		res.Reason = formatRuleReason(matchedRule)
		chosen := ""
		if matchedRule.PreferredEngine != "" {
			pref := canonicalEngineName(p, matchedRule.PreferredEngine, req.AvailableEngines)
			if isEngineUsable(p, pref, req.AvailableEngines) {
				chosen = pref
			}
		}
		if chosen == "" {
			chosen = pickEngineForZone(p, effectiveZone, req.AvailableEngines)
		}
		applyCorpGuardrail(&res, p, chosen, effectiveZone, contextReason, isStrictLocked, strictLockReason, req.AvailableEngines)
		return res
	}

	// 4. Precedence 3: ProjectZone / Surface default / Natural language routing.
	res.RecommendedEngine = pickEngineForZone(p, effectiveZone, req.AvailableEngines)
	switch {
	case contextReason != "":
		res.Reason = contextReason
	case p.NaturalRules != "":
		res.Reason = "由主脑按自然语言准则路由"
	default:
		res.Reason = "默认通用路由"
	}
	return res
}

func applyCorpGuardrail(
	res *EvalResult,
	p Policy,
	chosenEngine string,
	effectiveZone string,
	contextReason string,
	isStrictLocked bool,
	strictLockReason string,
	available []string,
) {
	if effectiveZone != ZoneCorp || p.EngineTrustTier(chosenEngine) != TrustTierPersonal {
		res.RecommendedEngine = chosenEngine
		res.GuardAction = GuardAllow
		return
	}

	ctxNote := contextReason
	if ctxNote == "" {
		ctxNote = "企业合规上下文"
	}

	if isStrictLocked {
		fallback := pickEngineForZone(p, ZoneCorp, available)
		res.GuardAction = GuardBlock
		res.RecommendedEngine = fallback
		if fallback != "" {
			res.GuardMessage = fmt.Sprintf(
				"已拦截：%s，禁止在企业合规上下文（%s）中使用个人订阅引擎 %s；请改用企业合规引擎（推荐：%s）。",
				strictLockReason, ctxNote, chosenEngine, fallback,
			)
		} else {
			res.GuardMessage = fmt.Sprintf(
				"已拦截：%s，禁止在企业合规上下文（%s）中使用个人订阅引擎 %s；请配置或切换到企业合规引擎。",
				strictLockReason, ctxNote, chosenEngine,
			)
		}
		return
	}

	if p.GuardrailMode == GuardrailOff {
		res.GuardAction = GuardAllow
		res.RecommendedEngine = chosenEngine
		return
	}

	// Default pragmatic "warn" mode: respect user's manual choice with a clear friendly Chinese reminder.
	res.GuardAction = GuardWarn
	res.RecommendedEngine = chosenEngine
	fallback := pickEngineForZone(p, ZoneCorp, available)
	if fallback != "" {
		res.GuardMessage = fmt.Sprintf(
			"合规提醒：当前处于企业上下文（%s），你选择了个人订阅引擎 %s；已按你的选择继续执行，请注意避免发送敏感内部数据（如需企业合规通道可切至 %s）。",
			ctxNote, chosenEngine, fallback,
		)
	} else {
		res.GuardMessage = fmt.Sprintf(
			"合规提醒：当前处于企业上下文（%s），你选择了个人订阅引擎 %s；已按你的选择继续执行，请注意避免发送敏感内部数据。",
			ctxNote, chosenEngine,
		)
	}
}

// RenderPromptSection generates a clean Markdown policy section injected into Super Agent's ROUTER.md.
func RenderPromptSection(policy Policy) string {
	p := policy.Normalized()

	var b strings.Builder
	b.WriteString("## 合规与智能路由策略（Routing Policy）\n\n")

	modeDesc := "提醒模式（warn）：飞书及企业项目默认优先企业合规引擎；用户手动选择个人订阅引擎时保留自主权并给出友好提醒。"
	switch p.GuardrailMode {
	case GuardrailStrict:
		modeDesc = "严格模式（strict）：飞书及企业合规上下文禁止路由或切换到个人订阅引擎。"
	case GuardrailOff:
		modeDesc = "自由模式（off）：不拦截跨区引擎选择，仅按默认偏好与自然语言准则路由。"
	}
	fmt.Fprintf(&b, "- **护栏模式**：%s\n", modeDesc)
	if p.DefaultCorpEngine != "" {
		fmt.Fprintf(&b, "- **默认企业合规引擎（corp）**：`%s`\n", p.DefaultCorpEngine)
	}
	if p.DefaultPersonalEngine != "" {
		fmt.Fprintf(&b, "- **默认个人订阅引擎（personal）**：`%s`\n", p.DefaultPersonalEngine)
	}

	// Engine trust tiers & specialties (deterministic sorted order for prompt cache stability).
	if len(p.Engines) > 0 {
		names := make([]string, 0, len(p.Engines))
		for k := range p.Engines {
			names = append(names, k)
		}
		sort.Strings(names)

		var enabledLines []string
		for _, k := range names {
			prof := p.Engines[k]
			if !prof.Enabled {
				continue
			}
			tierLabel := "通用"
			switch prof.TrustTier {
			case TrustTierCorp:
				tierLabel = "企业合规 · corp"
			case TrustTierPersonal:
				tierLabel = "个人订阅 · personal"
			}
			name := prof.Name
			if name == "" {
				name = k
			}
			if prof.Specialty != "" {
				enabledLines = append(enabledLines, fmt.Sprintf("- **%s**（%s）：%s", name, tierLabel, prof.Specialty))
			} else {
				enabledLines = append(enabledLines, fmt.Sprintf("- **%s**（%s）", name, tierLabel))
			}
		}
		if len(enabledLines) > 0 {
			b.WriteString("\n### 引擎合规分层与专长\n")
			for _, line := range enabledLines {
				b.WriteString(line + "\n")
			}
		}
	}

	// Quick Rules summary.
	if len(p.QuickRules) > 0 {
		b.WriteString("\n### 快捷路由规则（Quick Rules）\n")
		for _, r := range p.QuickRules {
			var conds []string
			if r.MatchSource != "" {
				conds = append(conds, "来源="+r.MatchSource)
			}
			if r.MatchProjectID != "" {
				conds = append(conds, "项目="+r.MatchProjectID)
			}
			if len(r.MatchKeywords) > 0 {
				conds = append(conds, "关键词=["+strings.Join(r.MatchKeywords, " / ")+"]")
			}
			var targets []string
			if r.TargetZone != "" {
				targets = append(targets, "分区="+r.TargetZone)
			}
			if r.PreferredEngine != "" {
				targets = append(targets, "首选引擎="+r.PreferredEngine)
			}
			if r.StrictLock {
				targets = append(targets, "严格锁定")
			}
			condStr := "任意上下文"
			if len(conds) > 0 {
				condStr = strings.Join(conds, " 且 ")
			}
			targetStr := strings.Join(targets, "，")
			if targetStr == "" {
				targetStr = "默认策略"
			}
			fmt.Fprintf(&b, "- **%s**：当 %s → %s\n", ruleDisplayName(&r), condStr, targetStr)
		}
	}

	// Free-form natural language routing guidelines.
	if p.NaturalRules != "" {
		b.WriteString("\n### 自然语言路由准则\n")
		b.WriteString(p.NaturalRules)
		b.WriteString("\n")
	}

	return strings.TrimSpace(b.String()) + "\n"
}

func matchQuickRules(rules []QuickRule, req EvalRequest) *QuickRule {
	for i := range rules {
		r := &rules[i]
		if !ruleHasCondition(r) {
			continue
		}
		if r.MatchSource != "" && !matchSource(r.MatchSource, req.Surface) {
			continue
		}
		if r.MatchProjectID != "" && !strings.EqualFold(r.MatchProjectID, strings.TrimSpace(req.ProjectID)) {
			continue
		}
		if len(r.MatchKeywords) > 0 && !matchAnyKeyword(r.MatchKeywords, req.PromptText) {
			continue
		}
		return r
	}
	return nil
}

func ruleHasCondition(r *QuickRule) bool {
	return r != nil && (r.MatchSource != "" || r.MatchProjectID != "" || len(r.MatchKeywords) > 0)
}

func matchSource(ruleSource, reqSurface string) bool {
	rs := strings.ToLower(strings.TrimSpace(ruleSource))
	sf := strings.ToLower(strings.TrimSpace(reqSurface))
	if rs == "" || sf == "" {
		return false
	}
	if rs == sf {
		return true
	}
	// Family match: "feishu" matches "feishu_group", "feishu_alert", "feishu_dm", "feishu-self-cmd", etc.
	if rs == "feishu" && isFeishuSurface(sf) {
		return true
	}
	// Alias normalization for internal Feishu auto-dispatch surfaces.
	if rs == "feishu_group" && (sf == "feishu-self-cmd" || sf == "feishu_self_cmd") {
		return true
	}
	if rs == "feishu_alert" && (sf == "feishu-auto-alert" || sf == "feishu_auto_alert") {
		return true
	}
	return false
}

func matchAnyKeyword(keywords []string, promptText string) bool {
	text := strings.ToLower(promptText)
	if strings.TrimSpace(text) == "" {
		return false
	}
	for _, kw := range keywords {
		k := strings.ToLower(strings.TrimSpace(kw))
		if k != "" && strings.Contains(text, k) {
			return true
		}
	}
	return false
}

func isFeishuSurface(surface string) bool {
	sf := strings.ToLower(strings.TrimSpace(surface))
	return sf == "feishu" || strings.HasPrefix(sf, "feishu_") || strings.HasPrefix(sf, "feishu-") || sf == "lark" || strings.HasPrefix(sf, "lark_")
}

func pickEngineForZone(p Policy, zone string, available []string) string {
	switch zone {
	case ZoneCorp:
		if p.DefaultCorpEngine != "" && p.EngineTrustTier(p.DefaultCorpEngine) != TrustTierPersonal {
			cand := canonicalEngineName(p, p.DefaultCorpEngine, available)
			if isEngineUsable(p, cand, available) {
				return cand
			}
		}
		if eng := pickFirstEngineByTier(p, TrustTierCorp, available); eng != "" {
			return eng
		}
		return ""

	case ZonePersonal:
		if p.DefaultPersonalEngine != "" {
			cand := canonicalEngineName(p, p.DefaultPersonalEngine, available)
			if isEngineUsable(p, cand, available) {
				return cand
			}
		}
		if eng := pickFirstEngineByTier(p, TrustTierPersonal, available); eng != "" {
			return eng
		}
		// Falling back to a corp engine in a personal zone is always safe.
		if p.DefaultCorpEngine != "" {
			cand := canonicalEngineName(p, p.DefaultCorpEngine, available)
			if isEngineUsable(p, cand, available) {
				return cand
			}
		}
		if eng := pickFirstEngineByTier(p, TrustTierCorp, available); eng != "" {
			return eng
		}
		return pickAnyAvailableEngine(p, available)

	default: // ZoneGeneral or empty
		if p.DefaultPersonalEngine != "" {
			cand := canonicalEngineName(p, p.DefaultPersonalEngine, available)
			if isEngineUsable(p, cand, available) {
				return cand
			}
		}
		if p.DefaultCorpEngine != "" {
			cand := canonicalEngineName(p, p.DefaultCorpEngine, available)
			if isEngineUsable(p, cand, available) {
				return cand
			}
		}
		return pickAnyAvailableEngine(p, available)
	}
}

func pickFirstEngineByTier(p Policy, tier string, available []string) string {
	if len(p.Engines) == 0 {
		return ""
	}
	names := make([]string, 0, len(p.Engines))
	for k := range p.Engines {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		prof := p.Engines[k]
		if !prof.Enabled || prof.TrustTier != tier {
			continue
		}
		cand := prof.Name
		if cand == "" {
			cand = k
		}
		if isInAvailable(cand, available) {
			return canonicalAvailableName(cand, available)
		}
	}
	return ""
}

func pickAnyAvailableEngine(p Policy, available []string) string {
	if len(p.Engines) > 0 {
		names := make([]string, 0, len(p.Engines))
		for k := range p.Engines {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			prof := p.Engines[k]
			if !prof.Enabled {
				continue
			}
			cand := prof.Name
			if cand == "" {
				cand = k
			}
			if isInAvailable(cand, available) {
				return canonicalAvailableName(cand, available)
			}
		}
	}
	for _, a := range available {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if prof, ok := p.LookupEngine(a); ok && !prof.Enabled {
			continue
		}
		return a
	}
	return ""
}

func isEngineUsable(p Policy, name string, available []string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	if prof, ok := p.LookupEngine(name); ok && !prof.Enabled {
		return false
	}
	return isInAvailable(name, available)
}

func isInAvailable(name string, available []string) bool {
	if len(available) == 0 {
		return true
	}
	for _, a := range available {
		if strings.EqualFold(strings.TrimSpace(a), name) {
			return true
		}
	}
	return false
}

func canonicalAvailableName(name string, available []string) string {
	for _, a := range available {
		if strings.EqualFold(strings.TrimSpace(a), name) {
			return strings.TrimSpace(a)
		}
	}
	return name
}

func canonicalEngineName(p Policy, name string, available []string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	if len(available) > 0 {
		for _, a := range available {
			if strings.EqualFold(strings.TrimSpace(a), trimmed) {
				return strings.TrimSpace(a)
			}
		}
	}
	if prof, ok := p.LookupEngine(trimmed); ok && prof.Name != "" {
		return prof.Name
	}
	return trimmed
}

func ruleDisplayName(r *QuickRule) string {
	if r == nil {
		return ""
	}
	if r.Name != "" {
		return r.Name
	}
	if r.ID != "" {
		return r.ID
	}
	return "未命名规则"
}

func formatRuleReason(r *QuickRule) string {
	return fmt.Sprintf("命中规则「%s」", ruleDisplayName(r))
}

func formatProjectZoneReason(zone string) string {
	switch zone {
	case ZoneCorp:
		return "命中项目企业合规分区"
	case ZonePersonal:
		return "命中项目个人分区"
	default:
		return "命中项目通用分区"
	}
}

func formatCurrentZoneReason(zone string) string {
	switch zone {
	case ZoneCorp:
		return "沿用当前会话企业合规分区"
	case ZonePersonal:
		return "沿用当前会话个人分区"
	default:
		return "沿用当前会话通用分区"
	}
}
