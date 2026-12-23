package core

import "time"

// SuperMissionStep represents one chronological milestone inside a Mission's lineage timeline.
type SuperMissionStep struct {
	Time   time.Time `json:"time"`
	Kind   string    `json:"kind"` // "trigger" | "dispatch" | "expert_done" | "fanin" | "conclusion" | "decision" | "followup"
	Label  string    `json:"label"`
	Detail string    `json:"detail,omitempty"`
	Status string    `json:"status,omitempty"` // "running" | "completed" | "failed" | "pending" | "resolved"
	RefID  string    `json:"ref_id,omitempty"` // child_session_id / batch_id / decision_id
}

// SuperMissionDelegation is a lineage child node spawned by Axon Core inside a Mission.
type SuperMissionDelegation struct {
	ID             string     `json:"id"`
	BatchID        string     `json:"batch_id,omitempty"`
	ChildSessionID string     `json:"child_session_id"`
	PresetID       string     `json:"preset_id,omitempty"`
	PresetName     string     `json:"preset_name"`
	PresetAvatar   string     `json:"preset_avatar,omitempty"`
	Worker         string     `json:"worker"`
	Model          string     `json:"model,omitempty"`
	RoutingReason  string     `json:"routing_reason,omitempty"`
	Task           string     `json:"task"`
	Status         string     `json:"status"` // "running" | "completed" | "failed" | "cancelled"
	Conclusion     string     `json:"conclusion,omitempty"`
	Error          string     `json:"error,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	CompletedAt    *time.Time `json:"completed_at,omitempty"`
	DurationSec    int64      `json:"duration_sec,omitempty"`
}

// SuperMission aggregates one logical goal / incident handled by Axon Core across its full lineage:
// Trigger -> Parallel Expert Delegations -> Fan-in Conclusion -> Decision Cards & Follow-ups.
type SuperMission struct {
	ID            string                   `json:"id"`
	Title         string                   `json:"title"`
	Status        string                   `json:"status"` // "running" | "pending_decision" | "resolved" | "completed" | "failed"
	Source        string                   `json:"source"` // "feishu_cmd" | "feishu_alert" | "feishu" | "web" | "super"
	SourceLabel   string                   `json:"source_label"`
	TriggerText   string                   `json:"trigger_text"`
	TriggerSeq    uint64                   `json:"trigger_seq,omitempty"`
	StartedAt     time.Time                `json:"started_at"`
	UpdatedAt     time.Time                `json:"updated_at"`
	DurationSec   int64                    `json:"duration_sec,omitempty"`
	Conclusion    string                   `json:"conclusion,omitempty"`
	FollowUpCount int                      `json:"follow_up_count,omitempty"`
	Delegations   []SuperMissionDelegation `json:"delegations"`
	Decisions     []DecisionCard           `json:"decisions"`
	Steps         []SuperMissionStep       `json:"steps"`
}

// SuperMissionCounts summarizes Mission counts by lifecycle bucket for quick filtering.
type SuperMissionCounts struct {
	All             int `json:"all"`
	Running         int `json:"running"`
	PendingDecision int `json:"pending_decision"`
	Resolved        int `json:"resolved"`
}

// SuperMissionTimeline is the structured Mission Command Center view for Axon Core.
type SuperMissionTimeline struct {
	SessionID string             `json:"session_id"`
	Missions  []SuperMission     `json:"missions"`
	Counts    SuperMissionCounts `json:"counts"`
}
