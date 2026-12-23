package core

import (
	"strings"
	"time"
)

const (
	WorldZoneCorp     = "corp"
	WorldZonePersonal = "personal"
)

const (
	WorldAudiencePrivate     = "private"
	WorldAudiencePublicGroup = "public_group"
)

// NormalizeWorldZone maps arbitrary session/config zones onto strict physical compliance partitions.
// Unknown or default zones conservatively stay in "corp" so corporate context never leaks into personal engines.
func NormalizeWorldZone(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case WorldZonePersonal, "general":
		return WorldZonePersonal
	default:
		return WorldZoneCorp
	}
}

// NormalizeWorldAudience normalizes case visibility audience ("private" or "public_group").
func NormalizeWorldAudience(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case WorldAudiencePublicGroup, "public":
		return WorldAudiencePublicGroup
	default:
		return WorldAudiencePrivate
	}
}

type CaseKind string

const (
	CaseKindIncident   CaseKind = "incident"
	CaseKindCoding     CaseKind = "coding"
	CaseKindRSI        CaseKind = "rsi"
	CaseKindGroupTopic CaseKind = "group_topic"
	CaseKindResearch   CaseKind = "research"
	CaseKindGeneral    CaseKind = "general"
)

func NormalizeCaseKind(raw string) CaseKind {
	switch CaseKind(strings.ToLower(strings.TrimSpace(raw))) {
	case CaseKindIncident,
		CaseKindCoding,
		CaseKindRSI,
		CaseKindGroupTopic,
		CaseKindResearch,
		CaseKindGeneral:
		return CaseKind(strings.ToLower(strings.TrimSpace(raw)))
	default:
		return CaseKindGeneral
	}
}

type CaseStatus string

const (
	CaseStatusOpen          CaseStatus = "open"
	CaseStatusInvestigating CaseStatus = "investigating"
	CaseStatusWaitingUser   CaseStatus = "waiting_user"
	CaseStatusResolved      CaseStatus = "resolved"
	CaseStatusArchived      CaseStatus = "archived"
)

func NormalizeCaseStatus(raw string) CaseStatus {
	switch CaseStatus(strings.ToLower(strings.TrimSpace(raw))) {
	case CaseStatusOpen,
		CaseStatusInvestigating,
		CaseStatusWaitingUser,
		CaseStatusResolved,
		CaseStatusArchived:
		return CaseStatus(strings.ToLower(strings.TrimSpace(raw)))
	default:
		return CaseStatusOpen
	}
}

func (s CaseStatus) IsActive() bool {
	return s == CaseStatusOpen || s == CaseStatusInvestigating || s == CaseStatusWaitingUser
}

type CaseRelationType string

const (
	CaseRelSameIncident  CaseRelationType = "same_incident"
	CaseRelSameRootCause CaseRelationType = "same_root_cause"
	CaseRelRiskCluster   CaseRelationType = "risk_cluster"
	CaseRelFollowUpOf    CaseRelationType = "follow_up_of"
	CaseRelBlocks        CaseRelationType = "blocks"
	CaseRelRelated       CaseRelationType = "related"
)

func NormalizeCaseRelationType(raw string) CaseRelationType {
	switch CaseRelationType(strings.ToLower(strings.TrimSpace(raw))) {
	case CaseRelSameIncident,
		CaseRelSameRootCause,
		CaseRelRiskCluster,
		CaseRelFollowUpOf,
		CaseRelBlocks,
		CaseRelRelated:
		return CaseRelationType(strings.ToLower(strings.TrimSpace(raw)))
	default:
		return CaseRelRelated
	}
}

// Case is a first-class live item in Axon's Canonical World Model.
type Case struct {
	ID               string     `json:"id"`
	Zone             string     `json:"zone"`
	Kind             CaseKind   `json:"kind"`
	Status           CaseStatus `json:"status"`
	Priority         string     `json:"priority"` // P0 | P1 | P2 | P3
	Title            string     `json:"title"`
	Summary          string     `json:"summary"`
	NextAction       string     `json:"next_action,omitempty"`
	Fingerprint      string     `json:"fingerprint,omitempty"`
	Entities         []string   `json:"entities,omitempty"`
	PrimarySessionID string     `json:"primary_session_id,omitempty"`
	SourceSurface    string     `json:"source_surface,omitempty"`
	SourceChatID     string     `json:"source_chat_id,omitempty"`
	Audience         string     `json:"audience"` // "private" | "public_group"
	Version          int64      `json:"version"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	LastEventAt      time.Time  `json:"last_event_at"`
	ResolvedAt       *time.Time `json:"resolved_at,omitempty"`
}

// CaseEvent is an append-only fact or milestone attached to a Case.
type CaseEvent struct {
	ID         string    `json:"id"`
	CaseID     string    `json:"case_id"`
	SessionID  string    `json:"session_id,omitempty"`
	EventSeq   uint64    `json:"event_seq,omitempty"`
	DedupeKey  string    `json:"dedupe_key,omitempty"`
	Source     string    `json:"source,omitempty"`
	Kind       string    `json:"kind"` // created | progress | alert | delegation_done | decision_created | decision_resolved | merged | resolved
	Fact       string    `json:"fact"`
	OccurredAt time.Time `json:"occurred_at"`
}

// CaseRelation captures an explicit directed or symmetric relationship between two Cases.
type CaseRelation struct {
	ID           string           `json:"id"`
	CaseID       string           `json:"case_id"`
	TargetCaseID string           `json:"target_case_id"`
	Relation     CaseRelationType `json:"relation"`
	Confidence   float64          `json:"confidence"`
	Evidence     string           `json:"evidence,omitempty"`
	Confirmed    bool             `json:"confirmed"`
	CreatedAt    time.Time        `json:"created_at"`
}

// CaseDetail bundles a Case with its full event timeline and graph relations.
type CaseDetail struct {
	Case      Case           `json:"case"`
	Events    []CaseEvent    `json:"events"`
	Relations []CaseRelation `json:"relations"`
}

// CaseFilter constrains queries against the World Model.
type CaseFilter struct {
	Zone           string   `json:"zone,omitempty"`
	Statuses       []string `json:"statuses,omitempty"`
	Kind           CaseKind `json:"kind,omitempty"`
	Query          string   `json:"query,omitempty"`
	Audience       string   `json:"audience,omitempty"`
	SourceChatID   string   `json:"source_chat_id,omitempty"`
	IncludeClosed  bool     `json:"include_closed,omitempty"`
	ClosedSinceHrs int      `json:"closed_since_hrs,omitempty"`
	Limit          int      `json:"limit,omitempty"`
}

// ObserverCursor durably tracks how far the SemanticObserver has consumed a session's EventLog.
type ObserverCursor struct {
	SessionID    string    `json:"session_id"`
	LastEventSeq uint64    `json:"last_event_seq"`
	CaseID       string    `json:"case_id,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// WorldPendingEvent durably queues non-JSONL domain signals (alerts, decision outcomes) for the SemanticObserver.
type WorldPendingEvent struct {
	ID           string    `json:"id"`
	DedupeKey    string    `json:"dedupe_key"`
	Zone         string    `json:"zone"`
	Audience     string    `json:"audience"`
	SourceChatID string    `json:"source_chat_id,omitempty"`
	SessionID    string    `json:"session_id,omitempty"`
	Source       string    `json:"source,omitempty"`
	Kind         string    `json:"kind"`
	PayloadJSON  string    `json:"payload_json"`
	CreatedAt    time.Time `json:"created_at"`
}

// SuperRolloverSnapshot records an atomic generation rollover of a SuperBrain physical segment.
type SuperRolloverSnapshot struct {
	ID                  string    `json:"id"`
	SessionID           string    `json:"session_id"`
	Zone                string    `json:"zone"`
	Generation          int       `json:"generation"`
	Trigger             string    `json:"trigger"` // "auto" | "manual"
	ContextPercent      float64   `json:"context_percent"`
	PrevNativeSessionID string    `json:"prev_native_session_id,omitempty"`
	ActiveCaseIDs       []string  `json:"active_case_ids,omitempty"`
	WorldSnapshot       string    `json:"world_snapshot"`
	DialogueHorizon     string    `json:"dialogue_horizon,omitempty"`
	Status              string    `json:"status"` // "active" | "rolled_back"
	CreatedAt           time.Time `json:"created_at"`
}

// WorldCounts summarizes active Case counts across buckets.
type WorldCounts struct {
	Active        int `json:"active"`
	WaitingUser   int `json:"waiting_user"`
	Investigating int `json:"investigating"`
	Open          int `json:"open"`
	Resolved24h   int `json:"resolved_24h"`
	Relations     int `json:"relations"`
}

// WorldOverview is the structured Live World Board payload served to Web/CLI/SuperBrain.
type WorldOverview struct {
	Zone             string                  `json:"zone"`
	Counts           WorldCounts             `json:"counts"`
	Cases            []Case                  `json:"cases"`
	Relations        []CaseRelation          `json:"relations"`
	PendingDecisions []DecisionCard          `json:"pending_decisions"`
	RecentRollovers  []SuperRolloverSnapshot `json:"recent_rollovers,omitempty"`
	GeneratedAt      time.Time               `json:"generated_at"`
}

// NormalizePriority ensures canonical P0..P3 priority strings.
func NormalizePriority(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "P0", "CRITICAL":
		return "P0"
	case "P1", "HIGH":
		return "P1"
	case "P3", "LOW":
		return "P3"
	default:
		return "P2"
	}
}
