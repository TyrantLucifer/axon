package core

import "time"

// TurnOutcome is the canonical, deterministic terminal record produced once a session turn closes.
// It is the single factual upstream consumed by UI summaries, World Model updates, Dream reflection,
// SuperBrain rollovers, and cross-session recall.
type TurnOutcome struct {
	ID            string    `json:"id"`
	SessionID     string    `json:"session_id"`
	Zone          string    `json:"zone"`
	Audience      string    `json:"audience"` // private | public_group
	SourceChatID  string    `json:"source_chat_id,omitempty"`
	RequestID     string    `json:"request_id,omitempty"`
	TaskID        string    `json:"task_id,omitempty"`
	BatchID       string    `json:"batch_id,omitempty"`
	StartSeq      uint64    `json:"start_seq"`
	TerminalSeq   uint64    `json:"terminal_seq"`
	Origin        string    `json:"origin"` // user | auto_alert | delegation | decision_pick | super_callback
	Status        string    `json:"status"` // completed | failed | interrupted
	Empty         bool      `json:"empty"`  // true when the turn carries no durable entities or conclusion
	UserIntent    string    `json:"user_intent"`
	Deliverable   string    `json:"deliverable"`
	Entities      []string  `json:"entities,omitempty"`
	DecisionIDs   []string  `json:"decision_ids,omitempty"`
	DelegationIDs []string  `json:"delegation_ids,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

// MemoryProposal captures a Dream-proposed modification/merge/archive against an existing
// authoritative OneMemory topic so high-value knowledge is never silently overwritten from truncated views.
type MemoryProposal struct {
	ID              string     `json:"id"`
	DreamRunID      string     `json:"dream_run_id,omitempty"`
	Op              string     `json:"op"` // update | merge_rewrite | archive
	TargetTopic     string     `json:"target_topic"`
	SourceTopics    []string   `json:"source_topics,omitempty"`
	Scope           string     `json:"scope"`
	Kind            string     `json:"kind"`
	Aliases         []string   `json:"aliases,omitempty"`
	Rationale       string     `json:"rationale"`
	ProposedBody    string     `json:"proposed_body,omitempty"`
	BaseContentHash string     `json:"base_content_hash,omitempty"`
	Status          string     `json:"status"` // pending | accepted | dismissed
	CreatedAt       time.Time  `json:"created_at"`
	ResolvedAt      *time.Time `json:"resolved_at,omitempty"`
}

// SessionSummaryMetaPatch updates only display/classification metadata for a session
// without touching live runtime fields (status, worker_adapter, native_session_id, etc.).
type SessionSummaryMetaPatch struct {
	Title            *string
	TitleLocked      *bool
	Category         *SessionCategory
	Tags             *[]string
	ProjectID        *string
	SummaryTurnCount *int
}
