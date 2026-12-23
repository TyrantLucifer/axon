package core

import "time"

const (
	ProtocolAnthropicMessages  = "anthropic-messages"
	ProtocolOpenAIResponses    = "openai-responses"
	ProtocolOpenAICompletions  = "openai-completions"
	ProtocolGoogleGenerativeAI = "google-generative-ai"

	ProviderTrustCorp    = "corp"
	ProviderTrustGeneral = "general"

	ProviderMeterDirect           = "direct"
	ProviderMeterTransparentProxy = "transparent_proxy"

	ProviderAuthTypeBearer  = "bearer"
	ProviderAuthTypeXAPIKey = "x-api-key"
	ProviderAuthTypeNone    = "none"

	TargetAuthPersonalOAuth    = "personal_oauth"
	TargetAuthAPIProvider      = "api_provider"
	TargetAuthUnconfigured     = "unconfigured"
	TargetAuthSubscriptionOnly = "subscription_only"

	TargetStrategyManagedReplace   = "managed_replace"
	TargetStrategySingleSlot       = "single_slot"
	TargetStrategyManualOnly       = "manual_only"
	TargetStrategySubscriptionOnly = "subscription_only"
)

// ProviderAuthConfig holds non-OAuth API authentication settings for a managed model provider.
// Secrets can come from a local credential file ("file:~/.config/provider/api-key"),
// an environment variable ("OPENAI_API_KEY" / "env:DEEPSEEK_API_KEY"), or an Axon-managed
// secret stored in 0600 providers.json. Plaintext APIKey is always stripped by Redacted().
type ProviderAuthConfig struct {
	Type         string `json:"type,omitempty"`           // "bearer" (default) | "x-api-key" | "none"
	AuthHeader   *bool  `json:"auth_header,omitempty"`    // Pi-specific: true uses Authorization Bearer, false uses x-api-key
	APIKeyRef    string `json:"api_key_ref,omitempty"`    // e.g. "file:~/.config/provider/api-key" or "env:DEEPSEEK_API_KEY"
	APIKeyEnv    string `json:"api_key_env,omitempty"`    // Preferred env var name for agents like Codex / Gemini (e.g. "OPENAI_API_KEY")
	APIKey       string `json:"api_key,omitempty"`        // Managed inline secret (never returned on read APIs)
	APIKeyMasked string `json:"api_key_masked,omitempty"` // Read-only masked preview for UI (e.g. "sk-ab...89ef")
	HasSecret    bool   `json:"has_secret,omitempty"`     // Read-only indicator that a usable credential is configured
	SecretSource string `json:"secret_source,omitempty"`  // Read-only: "inline" | "file" | "env" | "none"
	ClearSecret  bool   `json:"clear_secret,omitempty"`   // Write-only flag to explicitly wipe a stored inline secret
}

// ProviderModelSpec describes one model exposed by a managed ModelProvider.
type ProviderModelSpec struct {
	ID               string         `json:"id"`
	Name             string         `json:"name,omitempty"`
	API              string         `json:"api,omitempty"` // Optional per-model protocol override
	ContextWindow    int            `json:"context_window,omitempty"`
	MaxTokens        int            `json:"max_tokens,omitempty"`
	Reasoning        bool           `json:"reasoning,omitempty"`
	ThinkingLevels   []string       `json:"thinking_levels,omitempty"`
	ThinkingLevelMap map[string]any `json:"thinking_level_map,omitempty"`
	Compat           map[string]any `json:"compat,omitempty"`
	MetaSource       string         `json:"meta_source,omitempty"` // "manual" | "api" | "imported"
}

// ModelProvider is the single source of truth for a managed LLM API provider in Axon.
// It is deliberately scoped to API providers (never consumer OAuth subscriptions).
type ModelProvider struct {
	ID                   string              `json:"id"`
	Name                 string              `json:"name"`
	Preset               string              `json:"preset,omitempty"`
	Protocol             string              `json:"protocol"` // "anthropic-messages" | "openai-responses" | "openai-completions" | "google-generative-ai"
	BaseURL              string              `json:"base_url"`
	Auth                 ProviderAuthConfig  `json:"auth"`
	Headers              map[string]string   `json:"headers,omitempty"`
	TrustTier            string              `json:"trust_tier"` // "corp" | "general"
	Enabled              bool                `json:"enabled"`
	Models               []ProviderModelSpec `json:"models,omitempty"`
	DefaultModel         string              `json:"default_model,omitempty"`
	DefaultContextWindow int                 `json:"default_context_window,omitempty"`
	DefaultMaxTokens     int                 `json:"default_max_tokens,omitempty"`
	ClaudeModelMap       map[string]string   `json:"claude_model_map,omitempty"` // optional mapping for opus/sonnet/haiku
	MeterMode            string              `json:"meter_mode,omitempty"`       // Phase 1: "direct"; Phase 2 seam: "transparent_proxy"
	Notes                string              `json:"notes,omitempty"`
	Source               string              `json:"source,omitempty"` // "manual" | "imported:<target>"
	CreatedAt            time.Time           `json:"created_at,omitempty"`
	UpdatedAt            time.Time           `json:"updated_at,omitempty"`
}

// TargetBinding records the user's desired provider synchronization configuration for one local agent.
type TargetBinding struct {
	Target            string   `json:"target"`
	Enabled           bool     `json:"enabled"`
	ProviderIDs       []string `json:"provider_ids,omitempty"`
	ExplicitSelection bool     `json:"explicit_selection,omitempty"` // True when ProviderIDs (even if empty) was explicitly chosen
	DefaultProviderID string   `json:"default_provider_id,omitempty"`
	DefaultModel      string   `json:"default_model,omitempty"`
	DefaultThinking   string   `json:"default_thinking,omitempty"`
	ApplyDefault      bool     `json:"apply_default,omitempty"` // Whether to update the agent's default provider/model pointer
	UpdatedAt         string   `json:"updated_at,omitempty"`
}

// ProviderTargetCaps declares static capabilities and subscription safety rules of a local CLI agent.
type ProviderTargetCaps struct {
	Name                  string   `json:"name"`
	Label                 string   `json:"label"`
	Description           string   `json:"description"`
	ConfigPaths           []string `json:"config_paths"`
	SupportedProtocols    []string `json:"supported_protocols"`
	Strategy              string   `json:"strategy"` // managed_replace | single_slot | manual_only | subscription_only
	SupportsMultiProvider bool     `json:"supports_multi_provider"`
	SupportsRestore       bool     `json:"supports_restore"`
	DefaultSkipped        bool     `json:"default_skipped"`
	SubscriptionOnly      bool     `json:"subscription_only"`
}

// ProviderTargetStatus captures real-time inspected state of a local CLI agent on disk.
type ProviderTargetStatus struct {
	ProviderTargetCaps
	Installed               bool          `json:"installed"`
	AuthState               string        `json:"auth_state"` // personal_oauth | api_provider | unconfigured | subscription_only
	AuthDetail              string        `json:"auth_detail,omitempty"`
	ProtectedBySubscription bool          `json:"protected_by_subscription"`
	SyncedProviderIDs       []string      `json:"synced_provider_ids,omitempty"`
	LocalProviderIDs        []string      `json:"local_provider_ids,omitempty"`
	UnmanagedProviderIDs    []string      `json:"unmanaged_provider_ids,omitempty"`
	ActiveProviderID        string        `json:"active_provider_id,omitempty"`
	ActiveModel             string        `json:"active_model,omitempty"`
	HasBackup               bool          `json:"has_backup"`
	LastSyncedAt            string        `json:"last_synced_at,omitempty"`
	Binding                 TargetBinding `json:"binding"`
}

// ProviderFileChange represents a redacted preview of a file write during dry-run or sync.
type ProviderFileChange struct {
	Path        string `json:"path"`
	Action      string `json:"action"` // "create" | "update" | "unchanged"
	Summary     string `json:"summary"`
	DiffPreview string `json:"diff_preview,omitempty"`
}

// ProviderSyncPlan describes what ApplySync will do for a single target without touching disk.
type ProviderSyncPlan struct {
	Target                  string               `json:"target"`
	Label                   string               `json:"label"`
	Action                  string               `json:"action"` // "sync" | "skip" | "blocked" | "noop"
	Reason                  string               `json:"reason,omitempty"`
	ProtectedBySubscription bool                 `json:"protected_by_subscription"`
	AuthState               string               `json:"auth_state,omitempty"`
	Warnings                []string             `json:"warnings,omitempty"`
	Files                   []ProviderFileChange `json:"files,omitempty"`
	ProvidersToWrite        []string             `json:"providers_to_write,omitempty"`
	DefaultProviderID       string               `json:"default_provider_id,omitempty"`
	DefaultModel            string               `json:"default_model,omitempty"`
}

// ProviderSyncResult reports the concrete outcome of applying a provider sync to one target.
type ProviderSyncResult struct {
	Target                  string               `json:"target"`
	Label                   string               `json:"label"`
	Status                  string               `json:"status"` // "synced" | "skipped" | "blocked" | "failed"
	Message                 string               `json:"message"`
	ProtectedBySubscription bool                 `json:"protected_by_subscription"`
	BackupPath              string               `json:"backup_path,omitempty"`
	FilesWritten            []string             `json:"files_written,omitempty"`
	Files                   []ProviderFileChange `json:"files,omitempty"`
	Warnings                []string             `json:"warnings,omitempty"`
	WrittenProviders        []string             `json:"written_providers,omitempty"`
	SyncedAt                string               `json:"synced_at,omitempty"`
}

// ProviderRestoreResult reports the outcome of restoring a target to its official subscription mode.
type ProviderRestoreResult struct {
	Target     string   `json:"target"`
	Label      string   `json:"label"`
	Status     string   `json:"status"` // "restored" | "noop" | "unsupported" | "failed"
	Message    string   `json:"message"`
	BackupPath string   `json:"backup_path,omitempty"`
	Files      []string `json:"files,omitempty"`
	RestoredAt string   `json:"restored_at,omitempty"`
}

// ProviderImportResult summarizes providers discovered and imported from local agent configs.
type ProviderImportResult struct {
	Imported []ModelProvider `json:"imported,omitempty"`
	Updated  []string        `json:"updated,omitempty"`
	Skipped  []string        `json:"skipped,omitempty"`
	Sources  []string        `json:"sources,omitempty"`
	Warnings []string        `json:"warnings,omitempty"`
}

// ProviderProbeResult captures an on-demand connectivity & model discovery check.
type ProviderProbeResult struct {
	ProviderID       string              `json:"provider_id"`
	OK               bool                `json:"ok"`
	StatusCode       int                 `json:"status_code,omitempty"`
	LatencyMs        int64               `json:"latency_ms"`
	Endpoint         string              `json:"endpoint,omitempty"`
	Message          string              `json:"message,omitempty"`
	Error            string              `json:"error,omitempty"`
	DiscoveredModels []string            `json:"discovered_models,omitempty"`
	DiscoveredSpecs  []ProviderModelSpec `json:"discovered_specs,omitempty"`
	CheckedAt        string              `json:"checked_at"`
}

// ProviderPresetTemplate provides curated one-click starter definitions in the Web UI.
type ProviderPresetTemplate struct {
	ID             string              `json:"id"`
	Name           string              `json:"name"`
	Description    string              `json:"description"`
	Protocol       string              `json:"protocol"`
	BaseURL        string              `json:"base_url"`
	TrustTier      string              `json:"trust_tier"`
	AuthType       string              `json:"auth_type"`
	DefaultEnv     string              `json:"default_env,omitempty"`
	DefaultHeaders map[string]string   `json:"default_headers,omitempty"`
	SampleModels   []ProviderModelSpec `json:"sample_models,omitempty"`
}

// ProvidersOverview is the top-level API response for GET /api/v1/providers.
type ProvidersOverview struct {
	Providers []ModelProvider          `json:"providers"`
	Targets   []ProviderTargetStatus   `json:"targets"`
	Presets   []ProviderPresetTemplate `json:"presets"`
	UpdatedAt string                   `json:"updated_at,omitempty"`
}
