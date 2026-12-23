package core

import "time"

// TimelineSearchHit is one row returned by GET /api/v1/search.
type TimelineSearchHit struct {
	Kind         string    `json:"kind"` // "message" | "session"
	SessionID    string    `json:"session_id"`
	SessionTitle string    `json:"session_title"`
	ProjectID    string    `json:"project_id,omitempty"`
	ProjectName  string    `json:"project_name,omitempty"`
	Seq          uint64    `json:"seq,omitempty"`
	Role         string    `json:"role,omitempty"` // "user" | "assistant"
	Worker       string    `json:"worker,omitempty"`
	Surface      string    `json:"surface,omitempty"`
	Snippet      string    `json:"snippet"`
	CreatedAt    time.Time `json:"created_at"`
}

// TimelineSearchResult wraps paginated search / personal timeline results.
type TimelineSearchResult struct {
	Query   string              `json:"query"`
	Scope   string              `json:"scope"`
	Hits    []TimelineSearchHit `json:"hits"`
	Offset  int                 `json:"offset"`
	Limit   int                 `json:"limit"`
	HasMore bool                `json:"has_more"`
}

// DeliverableItem represents a recent artifact (generated media or key file) for the Notebook.
type DeliverableItem struct {
	ID           string    `json:"id"`
	Kind         string    `json:"kind"` // "image" | "video" | "audio" | "file"
	Title        string    `json:"title"`
	Path         string    `json:"path"`
	SessionID    string    `json:"session_id"`
	SessionTitle string    `json:"session_title"`
	ProjectName  string    `json:"project_name,omitempty"`
	Worker       string    `json:"worker,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

// NotebookActiveSession summarizes a currently running or recently active session.
type NotebookActiveSession struct {
	SessionID   string    `json:"session_id"`
	Title       string    `json:"title"`
	ProjectID   string    `json:"project_id,omitempty"`
	ProjectName string    `json:"project_name,omitempty"`
	Worker      string    `json:"worker"`
	Model       string    `json:"model,omitempty"`
	Status      string    `json:"status"`
	Phase       string    `json:"phase,omitempty"`
	ActiveTool  string    `json:"active_tool,omitempty"`
	StartedAt   string    `json:"started_at,omitempty"`
	QueueCount  int       `json:"queue_count,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// NotebookScheduleItem is a compact upcoming timer preview for the Notebook.
type NotebookScheduleItem struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Worker       string     `json:"worker"`
	ScheduleDesc string     `json:"schedule_desc"`
	NextRunAt    *time.Time `json:"next_run_at,omitempty"`
	LastStatus   string     `json:"last_status,omitempty"`
}

// NotebookSnapshot is the read-only projection powering the right-side Notebook card.
type NotebookSnapshot struct {
	GeneratedAt        time.Time               `json:"generated_at"`
	ActiveSessions     []NotebookActiveSession `json:"active_sessions"`
	RecentSessions     []NotebookActiveSession `json:"recent_sessions"`
	PendingAlerts      []InboxItem             `json:"pending_alerts"`
	StalledAlerts      []StalledSessionAlert   `json:"stalled_alerts"`
	PendingDecisions   []DecisionCard          `json:"pending_decisions,omitempty"`
	ActiveDelegations  []DelegationTask        `json:"active_delegations,omitempty"`
	PendingTodos       []TodoItem              `json:"pending_todos,omitempty"`
	RecentDeliverables []DeliverableItem       `json:"recent_deliverables"`
	UpcomingSchedules  []NotebookScheduleItem  `json:"upcoming_schedules"`
}

// UtilityModelOverride optionally overrides the engine/model/thinking for a specific background tier
// (e.g. low-frequency consolidation tasks such as tag merging, dynamic category induction, and Dream).
type UtilityModelOverride struct {
	Engine   string `json:"engine,omitempty"`
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
}

// UtilityPromptsConfig holds user-defined classification/tagging guidance, protected entities,
// optional fixed categories, and optional advanced raw System Prompt overrides.
type UtilityPromptsConfig struct {
	ClassifyGuidance string   `json:"classify_guidance,omitempty"`
	ProtectedTags    []string `json:"protected_tags,omitempty"`
	LockedCategories []string `json:"locked_categories,omitempty"`
	SummaryOverride  string   `json:"summary_override,omitempty"`
	ClassifyOverride string   `json:"classify_override,omitempty"`
	TagMergeOverride string   `json:"tag_merge_override,omitempty"`
	CategoryOverride string   `json:"category_override,omitempty"`
}

// UtilityConfig configures the fast/cheap auxiliary LLM used for session auto-title,
// summarization, auto-tagging/classification, tag consolidation, and external session ingestion.
type UtilityConfig struct {
	AutoSummarize       bool                  `json:"auto_summarize"`
	Engine              string                `json:"engine"`             // e.g. "pi" | "deepseek" | "codex" | "agy" | "claude"
	Model               string                `json:"model,omitempty"`    // empty = engine default model
	Thinking            string                `json:"thinking,omitempty"` // default "off"
	ConsolidateModel    *UtilityModelOverride `json:"consolidate_model,omitempty"`
	AutoAdoptUploads    *bool                 `json:"auto_adopt_uploads,omitempty"`     // default true
	AutoAdoptCloudLocal *bool                 `json:"auto_adopt_cloud_local,omitempty"` // default true
	AutoClassifyAdopted *bool                 `json:"auto_classify_adopted,omitempty"`  // default true
	AutoArchiveNoise    *bool                 `json:"auto_archive_noise,omitempty"`     // default true
	AutoConsolidateTags *bool                 `json:"auto_consolidate_tags,omitempty"`  // default true
	TagMergeThreshold   int                   `json:"tag_merge_threshold,omitempty"`    // default 15
	Prompts             UtilityPromptsConfig  `json:"prompts,omitempty"`
}

func (u UtilityConfig) EffectiveAutoAdoptUploads() bool {
	if u.AutoAdoptUploads == nil {
		return true
	}
	return *u.AutoAdoptUploads
}

func (u UtilityConfig) EffectiveAutoAdoptCloudLocal() bool {
	if u.AutoAdoptCloudLocal == nil {
		return true
	}
	return *u.AutoAdoptCloudLocal
}

func (u UtilityConfig) EffectiveAutoClassifyAdopted() bool {
	if u.AutoClassifyAdopted == nil {
		return true
	}
	return *u.AutoClassifyAdopted
}

func (u UtilityConfig) EffectiveAutoArchiveNoise() bool {
	if u.AutoArchiveNoise == nil {
		return true
	}
	return *u.AutoArchiveNoise
}

func (u UtilityConfig) EffectiveAutoConsolidateTags() bool {
	if u.AutoConsolidateTags == nil {
		return true
	}
	return *u.AutoConsolidateTags
}

func (u UtilityConfig) EffectiveTagMergeThreshold() int {
	if u.TagMergeThreshold <= 0 {
		return 15
	}
	if u.TagMergeThreshold < 3 {
		return 3
	}
	if u.TagMergeThreshold > 200 {
		return 200
	}
	return u.TagMergeThreshold
}

// ResolveConsolidateConfig returns the effective UtilityConfig for low-frequency heavy
// consolidation tasks (tag merging, dynamic category induction, Dream & OneMemory consolidation).
func (u UtilityConfig) ResolveConsolidateConfig() UtilityConfig {
	out := u
	if trimSpaceSimple(out.Engine) == "" {
		out.Engine = "pi"
	}
	if trimSpaceSimple(out.Thinking) == "" {
		out.Thinking = "off"
	}
	if u.ConsolidateModel != nil {
		if eng := trimSpaceSimple(u.ConsolidateModel.Engine); eng != "" {
			out.Engine = asciiLowerSimple(eng)
			out.Model = trimSpaceSimple(u.ConsolidateModel.Model)
		} else if mdl := trimSpaceSimple(u.ConsolidateModel.Model); mdl != "" {
			out.Model = mdl
		}
		if th := trimSpaceSimple(u.ConsolidateModel.Thinking); th != "" {
			out.Thinking = th
		}
	}
	return out
}

// UtilityPromptEntry describes one background organizer System Prompt for UI inspection & override.
type UtilityPromptEntry struct {
	Key        string `json:"key"` // "classify" | "summary" | "tag_merge" | "category"
	Name       string `json:"name"`
	Purpose    string `json:"purpose"`
	Tier       string `json:"tier"` // "realtime" | "consolidate"
	Engine     string `json:"engine"`
	Model      string `json:"model,omitempty"`
	Thinking   string `json:"thinking,omitempty"`
	Builtin    string `json:"builtin"`
	Effective  string `json:"effective"`
	Overridden bool   `json:"overridden,omitempty"`
}

// UtilityPromptsInfo provides full transparency into active organizer prompts, models, and live taxonomy.
type UtilityPromptsInfo struct {
	Config            UtilityConfig        `json:"config"`
	Prompts           []UtilityPromptEntry `json:"prompts"`
	ActiveCategories  []string             `json:"active_categories"`
	TopCanonicalTags  []string             `json:"top_canonical_tags"`
	ProtectedEntities []string             `json:"protected_entities"`
	Pipeline          IngestPipelineStatus `json:"pipeline"`
}

// IngestPipelineStatus reports live metrics for the automatic external session adopt + AI enrich pipeline.
type IngestPipelineStatus struct {
	Running               bool       `json:"running"`
	PendingCount          int        `json:"pending_count"`
	CurrentBatch          string     `json:"current_batch,omitempty"`
	CloudScanRunning      bool       `json:"cloud_scan_running,omitempty"`
	AutoAdoptedTotal      int        `json:"auto_adopted_total"`
	RuleClassifiedTotal   int        `json:"rule_classified_total"`
	AIClassifiedTotal     int        `json:"ai_classified_total"`
	TitlesPolishedTotal   int        `json:"titles_polished_total"`
	ProjectsAssignedTotal int        `json:"projects_assigned_total"`
	NoiseArchivedTotal    int        `json:"noise_archived_total"`
	AutoTagsMergedTotal   int        `json:"auto_tags_merged_total"`
	NewTagsSinceMerge     int        `json:"new_tags_since_merge"`
	LastCloudScanAt       *time.Time `json:"last_cloud_scan_at,omitempty"`
	LastEnrichAt          *time.Time `json:"last_enrich_at,omitempty"`
	LastAutoTagMergeAt    *time.Time `json:"last_auto_tag_merge_at,omitempty"`
	LastError             string     `json:"last_error,omitempty"`
}

// CloudSyncResult summarizes one cloud-local + legacy-imported auto-adopt & enrichment sweep.
type CloudSyncResult struct {
	Scanned    int `json:"scanned"`
	Adopted    int `json:"adopted"`
	Updated    int `json:"updated"`
	Skipped    int `json:"skipped"`
	EnqueuedAI int `json:"enqueued_ai"`
	Failed     int `json:"failed"`
}

// BatchSummarizeStatus reports progress for a background batch title/summary cleanup run.
type BatchSummarizeStatus struct {
	Running      bool       `json:"running"`
	Total        int        `json:"total"`
	Done         int        `json:"done"`
	Updated      int        `json:"updated"`
	Skipped      int        `json:"skipped"`
	Failed       int        `json:"failed"`
	CurrentTitle string     `json:"current_title,omitempty"`
	LastError    string     `json:"last_error,omitempty"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
}

// SessionPatch holds optional user-initiated metadata mutations for a single session.
type SessionPatch struct {
	Title     *string   `json:"title,omitempty"`
	Category  *string   `json:"category,omitempty"`
	Tags      *[]string `json:"tags,omitempty"`
	ProjectID *string   `json:"project_id,omitempty"`
	Pinned    *bool     `json:"pinned,omitempty"`
	Archived  *bool     `json:"archived,omitempty"`
}

// BatchClassifyOptions controls a batch classification, optional automatic project assignment,
// and optional semantic tag consolidation run.
type BatchClassifyOptions struct {
	Mode               string `json:"mode,omitempty"` // "rules" | "ai" | "tags" | "categories"
	Force              bool   `json:"force,omitempty"`
	Limit              int    `json:"limit,omitempty"`
	AutoAssignProject  bool   `json:"auto_assign_project,omitempty"`
	ConsolidateTags    bool   `json:"consolidate_tags,omitempty"`
	ReinduceCategories bool   `json:"reinduce_categories,omitempty"`
}

// BatchClassifyStatus reports progress for a rule-based, AI-powered, or tag-consolidation batch job.
type BatchClassifyStatus struct {
	Running                 bool       `json:"running"`
	Mode                    string     `json:"mode,omitempty"` // "rules" | "ai" | "tags"
	AutoAssignProject       bool       `json:"auto_assign_project,omitempty"`
	ConsolidateTags         bool       `json:"consolidate_tags,omitempty"`
	Total                   int        `json:"total"`
	Done                    int        `json:"done"`
	RuleClassified          int        `json:"rule_classified"`
	AIClassified            int        `json:"ai_classified"`
	NoiseDetected           int        `json:"noise_detected"`
	ProjectAssigned         int        `json:"project_assigned"`
	TagsMerged              int        `json:"tags_merged,omitempty"`
	TagSessionsUpdated      int        `json:"tag_sessions_updated,omitempty"`
	UniqueTagsBefore        int        `json:"unique_tags_before,omitempty"`
	UniqueTagsAfter         int        `json:"unique_tags_after,omitempty"`
	CategoriesConsolidated  int        `json:"categories_consolidated,omitempty"`
	CategorySessionsUpdated int        `json:"category_sessions_updated,omitempty"`
	ActiveCategories        []string   `json:"active_categories,omitempty"`
	CanUndoProjectAssign    bool       `json:"can_undo_project_assign,omitempty"`
	CanUndoTagConsolidation bool       `json:"can_undo_tag_consolidation,omitempty"`
	Skipped                 int        `json:"skipped"`
	Failed                  int        `json:"failed"`
	CurrentBatch            string     `json:"current_batch,omitempty"`
	LastError               string     `json:"last_error,omitempty"`
	StartedAt               *time.Time `json:"started_at,omitempty"`
	FinishedAt              *time.Time `json:"finished_at,omitempty"`
}
