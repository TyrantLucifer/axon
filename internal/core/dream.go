package core

import "time"

// DreamConfig configures the nightly silent memory consolidation & skill evolution job.
type DreamConfig struct {
	Enabled                  bool `json:"enabled"`                              // default true
	Hour                     int  `json:"hour"`                                 // 0..23 (local time), default 3
	Minute                   int  `json:"minute"`                               // 0..59, default 30
	LookbackHrs              int  `json:"lookback_hours"`                       // default 24
	NotifyFeishu             bool `json:"notify_feishu"`                        // default true
	ConsolidateEveryDays     int  `json:"consolidate_every_days,omitempty"`     // default 7 (periodic full-vault semantic consolidation)
	AutoConsolidateThreshold int  `json:"auto_consolidate_threshold,omitempty"` // default 24 (auto consolidate when active semantic notes >= threshold)
}

// WatchdogConfig configures the background worker stall detector and recovery notifications.
type WatchdogConfig struct {
	Enabled      bool `json:"enabled"`       // default true
	StallMinutes int  `json:"stall_minutes"` // base threshold in minutes (backoff: 1x -> 2.5x -> 5x), default 12
	NotifyFeishu bool `json:"notify_feishu"` // default true
}

// DreamRun records one execution of the silent Dream reflection or consolidation pipeline.
type DreamRun struct {
	ID               string     `json:"id"`
	Trigger          string     `json:"trigger"`        // "nightly" | "manual"
	Mode             string     `json:"mode,omitempty"` // "dream" | "consolidate"
	Status           string     `json:"status"`         // "running" | "completed" | "skipped" | "failed"
	LookbackHrs      int        `json:"lookback_hours"`
	SessionsReviewed int        `json:"sessions_reviewed"`
	MemoriesWritten  int        `json:"memories_written"`
	MemoriesMerged   int        `json:"memories_merged,omitempty"`
	MemoriesArchived int        `json:"memories_archived,omitempty"`
	MemoriesDropped  int        `json:"memories_dropped,omitempty"`
	ProposalsCreated int        `json:"proposals_created"`
	Summary          string     `json:"summary,omitempty"`
	Highlights       []string   `json:"highlights,omitempty"`
	Error            string     `json:"error,omitempty"`
	DurationMs       int64      `json:"duration_ms"`
	StartedAt        time.Time  `json:"started_at"`
	FinishedAt       *time.Time `json:"finished_at,omitempty"`
}

// MemoryActionRecord describes one atomic memory lifecycle operation performed by Dream or Consolidator.
type MemoryActionRecord struct {
	Op           string   `json:"op"` // "create" | "merge_rewrite" | "archive" | "noop"
	Topic        string   `json:"topic"`
	SourceTopics []string `json:"source_topics,omitempty"` // source topics folded into Topic (and archived)
	Scope        string   `json:"scope,omitempty"`         // "corp" | "general"
	Kind         string   `json:"kind,omitempty"`          // "rule" | "decision" | "pitfall" | "preference" | "note"
	Reason       string   `json:"reason,omitempty"`
}

// MemoryConsolidationResult summarizes a full-vault semantic memory consolidation pass.
type MemoryConsolidationResult struct {
	RunID         string               `json:"run_id"`
	Trigger       string               `json:"trigger"` // "manual" | "nightly" | "dry_run"
	DryRun        bool                 `json:"dry_run,omitempty"`
	Status        string               `json:"status"` // "completed" | "skipped" | "failed"
	ScannedCount  int                  `json:"scanned_count"`
	CreatedCount  int                  `json:"created_count"`
	MergedCount   int                  `json:"merged_count"`
	ArchivedCount int                  `json:"archived_count"`
	DroppedCount  int                  `json:"dropped_count"`
	Summary       string               `json:"summary,omitempty"`
	Actions       []MemoryActionRecord `json:"actions,omitempty"`
	Error         string               `json:"error,omitempty"`
	DurationMs    int64                `json:"duration_ms"`
	StartedAt     time.Time            `json:"started_at"`
	FinishedAt    *time.Time           `json:"finished_at,omitempty"`
}

// MemoryStats captures live OneMemory health and Progressive Disclosure budget metrics.
type MemoryStats struct {
	ActiveSemanticCount int    `json:"active_semantic_count"`
	SystemCount         int    `json:"system_count"`
	ArchivedCount       int    `json:"archived_count"`
	IndexBytes          int    `json:"index_bytes"`
	IndexBudgetBytes    int    `json:"index_budget_bytes"`
	IndexEntryCount     int    `json:"index_entry_count"`
	LastDreamAt         string `json:"last_dream_at,omitempty"`
	LastConsolidatedAt  string `json:"last_consolidated_at,omitempty"`
}

// SkillProposal represents a Dream-drafted Skill creation or evolution suggestion awaiting user review.
type SkillProposal struct {
	ID               string     `json:"id"`
	DreamRunID       string     `json:"dream_run_id,omitempty"`
	SkillName        string     `json:"skill_name"`
	Action           string     `json:"action"` // "create" | "update"
	Title            string     `json:"title"`
	Rationale        string     `json:"rationale"`
	Description      string     `json:"description"`
	Content          string     `json:"content"`
	EvidenceSessions []string   `json:"evidence_sessions,omitempty"`
	Status           string     `json:"status"` // "pending" | "accepted" | "dismissed"
	CreatedAt        time.Time  `json:"created_at"`
	ResolvedAt       *time.Time `json:"resolved_at,omitempty"`
}

// DreamOverview aggregates Dream configuration, running state, pending skill proposals, and recent runs.
type DreamOverview struct {
	Config    DreamConfig     `json:"config"`
	Running   bool            `json:"running"`
	Proposals []SkillProposal `json:"proposals"`
	Runs      []DreamRun      `json:"runs"`
}

// StalledSessionAlert describes an active running session that has gone silent past the Watchdog threshold.
type StalledSessionAlert struct {
	SessionID    string    `json:"session_id"`
	SessionTitle string    `json:"session_title"`
	Worker       string    `json:"worker"`
	Phase        string    `json:"phase,omitempty"`
	ActiveTool   string    `json:"active_tool,omitempty"`
	SilentSec    int64     `json:"silent_sec"`
	AlertCount   int       `json:"alert_count"`
	Diagnosis    string    `json:"diagnosis"`
	DetectedAt   time.Time `json:"detected_at"`
}
