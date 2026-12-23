package surface

import (
	"context"

	"github.com/TyrantLucifer/axon/internal/core"
)

type WorkerInfo struct {
	Name                  string             `json:"name"`
	SupportsACP           bool               `json:"supports_acp"`
	SupportsResume        bool               `json:"supports_resume"`
	SupportsNativeHandoff bool               `json:"supports_native_handoff"`
	AllowBackground       bool               `json:"allow_background"`
	InstalledVersion      string             `json:"installed_version,omitempty"`
	LatestVersion         string             `json:"latest_version,omitempty"`
	UpdateAvailable       bool               `json:"update_available,omitempty"`
	IsDefault             bool               `json:"is_default,omitempty"`
	DefaultModel          string             `json:"default_model,omitempty"`
	DefaultThinking       string             `json:"default_thinking,omitempty"`
	Models                []core.ModelOption `json:"models,omitempty"`
	ThinkingLevels        []string           `json:"thinking_levels,omitempty"`
}

type NativeHandoff struct {
	Workdir         string   `json:"workdir"`
	Adapter         string   `json:"adapter"`
	NativeSessionID string   `json:"native_session_id"`
	Command         string   `json:"command"`
	Args            []string `json:"args"`
}

type ExternalSession struct {
	AdapterName        string `json:"adapter_name"`
	ExternalID         string `json:"external_id"`
	Title              string `json:"title"`
	Summary            string `json:"summary,omitempty"`
	Workdir            string `json:"workdir,omitempty"`
	ProjectHint        string `json:"project_hint,omitempty"`
	MatchedProjectID   string `json:"matched_project_id,omitempty"`
	MatchedProjectName string `json:"matched_project_name,omitempty"`
	SourceHost         string `json:"source_host,omitempty"`
	SourceLabel        string `json:"source_label,omitempty"`
	SourceNodeID       string `json:"source_node_id,omitempty"`
	AlreadyAdopted     bool   `json:"already_adopted,omitempty"`
	SourcePath         string `json:"source_path"`
	UpdatedAt          string `json:"updated_at"`
}

type ExternalSessionSource struct {
	Host    string `json:"host"`
	Label   string `json:"label"`
	NodeID  string `json:"node_id,omitempty"`
	IsLocal bool   `json:"is_local,omitempty"`
	Count   int    `json:"count"`
}

type ExternalSessionListResult struct {
	Sessions []ExternalSession       `json:"sessions"`
	Sources  []ExternalSessionSource `json:"sources"`
	Total    int                     `json:"total"`
}

type UploadedExternalFile struct {
	FileName    string
	Data        []byte
	TempPath    string
	Size        int64
	ModTimeUnix int64
}

type UploadExternalResult struct {
	Uploaded int            `json:"uploaded"`
	Indexed  int            `json:"indexed"`
	Adopted  []core.Session `json:"adopted,omitempty"`
	Failed   []string       `json:"failed,omitempty"`
}

type AdoptExternalItem struct {
	AdapterName string `json:"adapter_name"`
	ExternalID  string `json:"external_id"`
	SourcePath  string `json:"source_path"`
}

type BatchAdoptResult struct {
	Adopted []core.Session `json:"adopted"`
	Failed  []string       `json:"failed,omitempty"`
}

type ProjectContextDraft struct {
	Content string   `json:"content"`
	Sources []string `json:"sources"`
}

type MemoryNote struct {
	Topic         string   `json:"topic"`
	Content       string   `json:"content"`
	Body          string   `json:"body,omitempty"`
	Scope         string   `json:"scope,omitempty"`
	Kind          string   `json:"kind,omitempty"`
	Pinned        bool     `json:"pinned,omitempty"`
	ExpiresAt     string   `json:"expires_at,omitempty"`
	SourceSession string   `json:"source_session,omitempty"`
	Status        string   `json:"status,omitempty"` // "active" | "archived"
	ArchivedAt    string   `json:"archived_at,omitempty"`
	ArchiveReason string   `json:"archive_reason,omitempty"`
	SupersededBy  string   `json:"superseded_by,omitempty"`
	Supersedes    []string `json:"supersedes,omitempty"`
	UpdatedAt     string   `json:"updated_at"`
}

type UpsertMemoryRequest struct {
	Topic         string `json:"topic"`
	Content       string `json:"content"`
	Scope         string `json:"scope,omitempty"`
	Kind          string `json:"kind,omitempty"`
	Pinned        *bool  `json:"pinned,omitempty"`
	ExpiresAt     string `json:"expires_at,omitempty"`
	ClearExpiry   bool   `json:"clear_expiry,omitempty"`
	SourceSession string `json:"source_session,omitempty"`
}

type QueuedPrompt struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	Surface   string `json:"surface"`
	CreatedAt string `json:"created_at"`
}

type SessionRuntimeState struct {
	Running        bool           `json:"running"`
	Phase          string         `json:"phase,omitempty"`
	ActiveTool     string         `json:"active_tool,omitempty"`
	StartedAt      string         `json:"started_at,omitempty"`
	LastActivity   string         `json:"last_activity,omitempty"`
	Stalled        bool           `json:"stalled,omitempty"`
	SilentSec      int64          `json:"silent_sec,omitempty"`
	StallDiagnosis string         `json:"stall_diagnosis,omitempty"`
	Queue          []QueuedPrompt `json:"queue"`
}

// SessionController is the narrow control surface exposed to Feishu, Web, and TUI clients.
type SessionController interface {
	ListProjects(ctx context.Context) ([]core.Project, error)
	GetProject(ctx context.Context, projectID string) (core.Project, error)
	CreateProject(ctx context.Context, proj core.Project) (core.Project, error)
	UpdateProject(ctx context.Context, proj core.Project) (core.Project, error)
	DeleteProject(ctx context.Context, projectID string) error
	ImportProjectContext(ctx context.Context, projectID string) (ProjectContextDraft, error)
	ListSessions(ctx context.Context) ([]core.Session, error)
	GetSession(ctx context.Context, sessionID string) (core.Session, error)
	CreateSession(ctx context.Context, title, repoPath, workerName string) (core.Session, error)
	CreateSessionInProject(ctx context.Context, projectID, title, repoPath, workerName string) (core.Session, error)
	AssignSessionProject(ctx context.Context, sessionID, projectID string) (core.Session, error)
	DeleteSession(ctx context.Context, sessionID string) error
	SendPrompt(ctx context.Context, sessionID, surfaceName, text string) error
	SendPromptWithMode(ctx context.Context, sessionID, surfaceName, text, mode string) (queued bool, err error)
	CancelTurn(ctx context.Context, sessionID string) error
	RemoveQueuedPrompt(ctx context.Context, sessionID, queueID string) error
	PromoteQueuedPrompt(ctx context.Context, sessionID, queueID string) error
	GetSessionRuntime(ctx context.Context, sessionID string) SessionRuntimeState
	UpdateSessionWorkerConfig(ctx context.Context, sessionID, model, thinkingLevel string) (core.Session, error)
	SwitchWorker(ctx context.Context, sessionID, targetWorker string) error
	ResolveApproval(ctx context.Context, sessionID, approvalID string, decision core.ApprovalDecision) error
	ReplayEvents(ctx context.Context, sessionID string, afterSeq uint64) ([]core.CanonicalEvent, error)
	GetDiff(ctx context.Context, sessionID string) (core.DiffSnapshot, error)
	PrepareNativeHandoff(ctx context.Context, sessionID string) (NativeHandoff, error)
	ListInbox(ctx context.Context) ([]core.InboxItem, error)
	DismissInbox(ctx context.Context, inboxID string) error
	DispatchInbox(ctx context.Context, inboxID, workerName, repoPath string) (core.Session, error)
	ListExternalSessions(ctx context.Context, limit int, query string) ([]ExternalSession, error)
	AdoptExternalSession(ctx context.Context, adapterName, externalID, sourcePath string) (core.Session, error)
	AdoptExternalSessionsBatch(ctx context.Context, items []AdoptExternalItem, targetProjectID string) (BatchAdoptResult, error)
	UploadExternalSessions(ctx context.Context, sourceHost, adapterHint string, files []UploadedExternalFile, autoAdopt bool, targetProjectID string) (UploadExternalResult, error)
	ExternalManifest(ctx context.Context, sourceHost string) (map[string]int64, error)
	IndexExternalHistory(ctx context.Context, limit int) (int, error)
	ListMemory(ctx context.Context, query string) ([]MemoryNote, error)
	UpsertMemory(ctx context.Context, topic, content string) error
	ListWorkers() []WorkerInfo
}

// SurfaceAdapter represents an interactive user-facing surface (Feishu Bot, Web UI, Terminal TUI).
type SurfaceAdapter interface {
	Name() string
	Start(ctx context.Context, bus *core.EventBus, ctrl SessionController) error
	NotifyInbox(ctx context.Context, item core.InboxItem) error
}
