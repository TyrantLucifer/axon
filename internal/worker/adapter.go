package worker

import (
	"context"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

type WorkerCaps struct {
	SupportsACP           bool
	SupportsResume        bool
	SupportsMCP           bool
	SupportsNativeHandoff bool
	SupportsHistoryImport bool
	SupportsQuota         bool
	AllowBackground       bool
}

type StartWorkerReq struct {
	SessionID         string
	Workdir           string
	ExtraDirs         []string
	Model             string
	ThinkingLevel     string
	NativeSessionID   string
	HandoffContext    string
	MCPServerAddr     string
	WorkerMCPURL      string
	WorkerGrantToken  string
	ExtraEnv          []string
	TurnImagePaths    []string
	OnNativeSessionID func(nativeID string)
}

type NativeCommand struct {
	Workdir         string   `json:"workdir"`
	Adapter         string   `json:"adapter"`
	NativeSessionID string   `json:"native_session_id"`
	Command         string   `json:"command"`
	Args            []string `json:"args"`
}

type PromptInput struct {
	Text          string
	SourceSurface string
	Attachments   []core.Attachment
}

// WorkerAdapter abstracts heterogeneous agent runtimes (Claude Code, Codex, Pi, Gemini CLI).
type WorkerAdapter interface {
	Name() string
	Capabilities() WorkerCaps
	Start(ctx context.Context, req StartWorkerReq) (WorkerHandle, error)
}

// NativeResumer is an optional interface implemented by adapters that support `axon native <id>`.
type NativeResumer interface {
	NativeResumeCommand(workdir, nativeSessionID string) (NativeCommand, error)
}

// ModelCatalogProvider is an optional interface implemented by adapters that expose available models and thinking levels.
type ModelCatalogProvider interface {
	ModelCatalog() core.WorkerModelCatalog
}

// QuotaProvider is an optional interface implemented by adapters that can query
// subscription quota / rate-limit status via official protocol RPCs or CLI subcommands.
type QuotaProvider interface {
	FetchQuota(ctx context.Context) (core.SubscriptionQuotaSnapshot, error)
}

type WorkerHandle interface {
	Prompt(ctx context.Context, input PromptInput) error
	RespondApproval(ctx context.Context, approvalID string, decision core.ApprovalDecision) error
	Cancel(ctx context.Context) error
	NativeSessionID() string
	Events() <-chan core.CanonicalEvent
	Close() error
}

type ExternalSessionMeta struct {
	AdapterName string    `json:"adapter_name"`
	ExternalID  string    `json:"external_id"`
	Title       string    `json:"title"`
	Workdir     string    `json:"workdir,omitempty"`
	SourceHost  string    `json:"source_host,omitempty"`
	SourcePath  string    `json:"source_path"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// SessionImporter is an optional interface implemented by adapters that can index & adopt
// pre-existing local session history (e.g. ~/.codex/sessions, ~/.gemini/tmp/*/chats).
type SessionImporter interface {
	Discover(ctx context.Context) ([]ExternalSessionMeta, error)
	Parse(ctx context.Context, externalID string) ([]core.CanonicalEvent, error)
}
