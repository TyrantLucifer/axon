package core

import (
	"strings"
	"time"
)

const (
	DecisionKindOpt   = "opt"   // Choice/decision card with clickable option buttons (subject to 5m adjacent auto-recede)
	DecisionKindCheck = "check" // Mandatory confirmation/checklist item (never auto-receded by unquoted text)
)

const (
	DecisionStatePending   = "pending"
	DecisionStatePicked    = "picked"
	DecisionStateCustom    = "custom"
	DecisionStateReceded   = "receded"
	DecisionStateDismissed = "dismissed"
)

const (
	DecisionEffectAck     = "ack"     // State-only acknowledgement/archival (no LLM wake-up)
	DecisionEffectExecute = "execute" // Actionable choice that wakes the coordinator to execute
)

// DecisionOption represents one clickable action pill on a Super Chat decision card.
type DecisionOption struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Style       string `json:"style,omitempty"`  // "primary" | "default" | "danger"
	Effect      string `json:"effect,omitempty"` // "ack" | "execute" (empty defaults to execute unless archive-only)
}

// ResolveDecisionOptionEffect returns "ack" or "execute" for an option.
// Explicit Effect wins; legacy cards without Effect fall back to conservative archive-only phrase detection.
func ResolveDecisionOptionEffect(opt DecisionOption) string {
	switch strings.ToLower(strings.TrimSpace(opt.Effect)) {
	case DecisionEffectAck:
		return DecisionEffectAck
	case DecisionEffectExecute:
		return DecisionEffectExecute
	}
	lbl := strings.TrimSpace(opt.Label)
	if lbl == "" {
		return DecisionEffectExecute
	}
	for _, pat := range []string{"确认知悉并归档", "确认已拿到", "仅归档", "已知悉并归档", "归档关闭", "确认并归档"} {
		if strings.Contains(lbl, pat) {
			return DecisionEffectAck
		}
	}
	return DecisionEffectExecute
}

// DecisionCard represents a structured decision or confirmation card emitted by the Super Router.
type DecisionCard struct {
	ID           string           `json:"id"`
	SessionID    string           `json:"session_id"`
	CaseID       string           `json:"case_id,omitempty"`
	EventSeq     uint64           `json:"event_seq,omitempty"`
	Kind         string           `json:"kind"` // "opt" | "check"
	Title        string           `json:"title,omitempty"`
	Summary      string           `json:"summary"`
	Options      []DecisionOption `json:"options,omitempty"`
	State        string           `json:"state"` // "pending" | "picked" | "custom" | "receded" | "dismissed"
	PickedOption string           `json:"picked_option,omitempty"`
	PickedNote   string           `json:"picked_note,omitempty"`
	Topic        string           `json:"topic,omitempty"`
	SourceWorker string           `json:"source_worker,omitempty"`
	CreatedAt    time.Time        `json:"created_at"`
	ResolvedAt   *time.Time       `json:"resolved_at,omitempty"`
}

// SuperHandoverRecord logs a manual or automatic context compaction/handover of the Super Chat Router.
type SuperHandoverRecord struct {
	ID               string    `json:"id"`
	SessionID        string    `json:"session_id"`
	Trigger          string    `json:"trigger"` // "auto" | "manual"
	ContextPercent   float64   `json:"context_percent"`
	Summary          string    `json:"summary"`
	SavedMemoryTopic string    `json:"saved_memory_topic,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
}

// SuperOverview aggregates the Super Chat singleton session, pending decision cards, active delegations, and handover state.
type SuperOverview struct {
	Session              Session               `json:"session"`
	PendingDecisions     []DecisionCard        `json:"pending_decisions"`
	ActiveDelegations    []DelegationTask      `json:"active_delegations"`
	RecentHandovers      []SuperHandoverRecord `json:"recent_handovers,omitempty"`
	ContextPercent       float64               `json:"context_percent"`
	HandoverThresholdPct float64               `json:"handover_threshold_pct"`
}
