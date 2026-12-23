package routing

import (
	"strings"
)

const (
	// Trust tiers for engines.
	TrustTierCorp     = "corp"
	TrustTierPersonal = "personal"

	// Guardrail modes controlling what happens when a personal engine is selected in a corp context.
	GuardrailOff    = "off"
	GuardrailWarn   = "warn"
	GuardrailStrict = "strict"

	// Effective routing zones.
	ZoneCorp     = "corp"
	ZonePersonal = "personal"
	ZoneGeneral  = "general"

	// Guardrail evaluation outcomes.
	GuardAllow = "allow"
	GuardWarn  = "warn"
	GuardBlock = "block"
)

// EngineProfile describes an agent engine's compliance trust tier and specialty.
type EngineProfile struct {
	Name      string `json:"name"`
	TrustTier string `json:"trust_tier"` // "corp" | "personal"
	Specialty string `json:"specialty,omitempty"`
	Enabled   bool   `json:"enabled"`
}

// QuickRule is a deterministic routing override matched by surface, project, or prompt keywords.
type QuickRule struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	MatchSource     string   `json:"match_source,omitempty"`     // e.g. "feishu_group", "feishu_alert", "feishu_dm", "web"
	MatchProjectID  string   `json:"match_project_id,omitempty"` // exact project ID match
	MatchKeywords   []string `json:"match_keywords,omitempty"`   // case-insensitive substring match (any keyword)
	TargetZone      string   `json:"target_zone,omitempty"`      // "corp" | "personal"
	PreferredEngine string   `json:"preferred_engine,omitempty"`
	StrictLock      bool     `json:"strict_lock,omitempty"`
}

// Policy configures user-sovereign, compliance-aware routing across engines and surfaces.
// Designed to embed cleanly inside config.Config.
type Policy struct {
	GuardrailMode         string                   `json:"guardrail_mode"` // "off" | "warn" (default) | "strict"
	DefaultCorpEngine     string                   `json:"default_corp_engine,omitempty"`
	DefaultPersonalEngine string                   `json:"default_personal_engine,omitempty"`
	NaturalRules          string                   `json:"natural_rules,omitempty"`
	Engines               map[string]EngineProfile `json:"engines,omitempty"`
	QuickRules            []QuickRule              `json:"quick_rules,omitempty"`
}

// DefaultPolicy returns a pragmatic default routing policy (warn-first guardrail, user-sovereign).
func DefaultPolicy() Policy {
	return Policy{
		GuardrailMode: GuardrailWarn,
	}
}

// NormalizeGuardrailMode canonicalizes guardrail mode, defaulting to "warn".
func NormalizeGuardrailMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case GuardrailOff:
		return GuardrailOff
	case GuardrailStrict:
		return GuardrailStrict
	default:
		return GuardrailWarn
	}
}

// NormalizeTrustTier canonicalizes an engine trust tier ("corp" | "personal" | "").
func NormalizeTrustTier(tier string) string {
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case TrustTierCorp:
		return TrustTierCorp
	case TrustTierPersonal:
		return TrustTierPersonal
	default:
		return ""
	}
}

// NormalizeZone canonicalizes a routing zone ("corp" | "personal" | "general" | "").
func NormalizeZone(zone string) string {
	switch strings.ToLower(strings.TrimSpace(zone)) {
	case ZoneCorp:
		return ZoneCorp
	case ZonePersonal:
		return ZonePersonal
	case ZoneGeneral:
		return ZoneGeneral
	default:
		return ""
	}
}

// Normalized returns a normalized copy of the policy with defaults applied.
func (p Policy) Normalized() Policy {
	out := Policy{
		GuardrailMode:         NormalizeGuardrailMode(p.GuardrailMode),
		DefaultCorpEngine:     strings.TrimSpace(p.DefaultCorpEngine),
		DefaultPersonalEngine: strings.TrimSpace(p.DefaultPersonalEngine),
		NaturalRules:          strings.TrimSpace(p.NaturalRules),
	}
	if len(p.Engines) > 0 {
		out.Engines = make(map[string]EngineProfile, len(p.Engines))
		for k, prof := range p.Engines {
			key := strings.TrimSpace(k)
			if key == "" {
				key = strings.TrimSpace(prof.Name)
			}
			if key == "" {
				continue
			}
			if strings.TrimSpace(prof.Name) == "" {
				prof.Name = key
			} else {
				prof.Name = strings.TrimSpace(prof.Name)
			}
			prof.TrustTier = NormalizeTrustTier(prof.TrustTier)
			prof.Specialty = strings.TrimSpace(prof.Specialty)
			out.Engines[key] = prof
		}
	}
	if len(p.QuickRules) > 0 {
		out.QuickRules = make([]QuickRule, len(p.QuickRules))
		for i, r := range p.QuickRules {
			r.ID = strings.TrimSpace(r.ID)
			r.Name = strings.TrimSpace(r.Name)
			r.MatchSource = strings.TrimSpace(r.MatchSource)
			r.MatchProjectID = strings.TrimSpace(r.MatchProjectID)
			r.TargetZone = NormalizeZone(r.TargetZone)
			r.PreferredEngine = strings.TrimSpace(r.PreferredEngine)
			if len(r.MatchKeywords) > 0 {
				kws := make([]string, 0, len(r.MatchKeywords))
				for _, kw := range r.MatchKeywords {
					if trimmed := strings.TrimSpace(kw); trimmed != "" {
						kws = append(kws, trimmed)
					}
				}
				r.MatchKeywords = kws
			}
			out.QuickRules[i] = r
		}
	}
	return out
}

// LookupEngine finds an EngineProfile by name (case-insensitive).
func (p Policy) LookupEngine(name string) (EngineProfile, bool) {
	want := strings.TrimSpace(name)
	if want == "" || len(p.Engines) == 0 {
		return EngineProfile{}, false
	}
	if prof, ok := p.Engines[want]; ok {
		return prof, true
	}
	lower := strings.ToLower(want)
	if prof, ok := p.Engines[lower]; ok {
		return prof, true
	}
	for k, prof := range p.Engines {
		if strings.EqualFold(strings.TrimSpace(k), want) || strings.EqualFold(strings.TrimSpace(prof.Name), want) {
			return prof, true
		}
	}
	return EngineProfile{}, false
}

// EngineTrustTier resolves the trust tier ("corp" | "personal" | "") of an engine.
func (p Policy) EngineTrustTier(name string) string {
	want := strings.TrimSpace(name)
	if want == "" {
		return ""
	}
	if prof, ok := p.LookupEngine(want); ok {
		if tier := NormalizeTrustTier(prof.TrustTier); tier != "" {
			return tier
		}
	}
	if p.DefaultCorpEngine != "" && strings.EqualFold(strings.TrimSpace(p.DefaultCorpEngine), want) {
		return TrustTierCorp
	}
	if p.DefaultPersonalEngine != "" && strings.EqualFold(strings.TrimSpace(p.DefaultPersonalEngine), want) {
		return TrustTierPersonal
	}
	return ""
}
