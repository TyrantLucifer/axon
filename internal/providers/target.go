package providers

import (
	"context"

	"github.com/TyrantLucifer/axon/internal/core"
)

// SyncOptions controls how a TargetSynchronizer plans or applies changes.
type SyncOptions struct {
	BulkSync                  bool               // True during one-click "sync all"; causes DefaultSkipped targets (e.g. codex) to skip
	AllowSubscriptionOverride bool               // Explicit user confirmation to override a single-slot or personal-OAuth target
	Binding                   core.TargetBinding // Desired provider list & default model settings for this target
	PrevState                 TargetSyncState    // Previously recorded Axon ownership/restore state for this target
}

// TargetSyncState persists Axon's per-target ownership manifest and restore metadata in providers_state.json.
type TargetSyncState struct {
	ManagedProviderIDs []string          `json:"managed_provider_ids,omitempty"`
	ManagedEnvKeys     []string          `json:"managed_env_keys,omitempty"`
	ActiveProviderID   string            `json:"active_provider_id,omitempty"`
	PrevDefaultModel   string            `json:"prev_default_model,omitempty"`
	PrevModelProvider  string            `json:"prev_model_provider,omitempty"`
	LastSyncedAt       string            `json:"last_synced_at,omitempty"`
	LastBackupPath     string            `json:"last_backup_path,omitempty"`
	Extra              map[string]string `json:"extra,omitempty"`
}

// ImportedTargetData is returned by TargetSynchronizer implementations that support lossless local import.
type ImportedTargetData struct {
	Providers []core.ModelProvider
	Binding   core.TargetBinding
	Source    string
	Warnings  []string
}

// TargetSynchronizer is the unified contract for syncing managed ModelProviders to a local CLI agent.
type TargetSynchronizer interface {
	Name() string
	Capabilities() core.ProviderTargetCaps
	Inspect(ctx context.Context, managedIDs map[string]bool, state TargetSyncState, binding core.TargetBinding) core.ProviderTargetStatus
	PlanSync(ctx context.Context, providers []core.ModelProvider, opts SyncOptions) (core.ProviderSyncPlan, error)
	ApplySync(ctx context.Context, providers []core.ModelProvider, opts SyncOptions) (core.ProviderSyncResult, TargetSyncState, error)
	RestoreOfficial(ctx context.Context, state TargetSyncState) (core.ProviderRestoreResult, TargetSyncState, error)
}

// TargetImporter is optionally implemented by targets whose local config can be imported losslessly.
type TargetImporter interface {
	ImportLocal(ctx context.Context) (ImportedTargetData, error)
}

func protocolSupported(caps core.ProviderTargetCaps, protocol string) bool {
	p := NormalizeProtocol(protocol)
	for _, s := range caps.SupportedProtocols {
		if s == p {
			return true
		}
	}
	return false
}

// selectCompatibleProviders filters providers for a target based on binding selection, enabled state, and protocol compatibility.
func selectCompatibleProviders(caps core.ProviderTargetCaps, all []core.ModelProvider, binding core.TargetBinding) ([]core.ModelProvider, []string) {
	byID := make(map[string]core.ModelProvider, len(all))
	for _, p := range all {
		byID[p.ID] = p
	}
	var selected []core.ModelProvider
	var warnings []string

	if len(binding.ProviderIDs) > 0 {
		seen := make(map[string]bool, len(binding.ProviderIDs))
		for _, id := range binding.ProviderIDs {
			if seen[id] {
				continue
			}
			seen[id] = true
			p, ok := byID[id]
			if !ok {
				warnings = append(warnings, "绑定中的 Provider "+id+" 不存在，已忽略")
				continue
			}
			if !p.Enabled {
				warnings = append(warnings, "Provider "+p.Name+" 已停用，跳过同步")
				continue
			}
			if !protocolSupported(caps, p.Protocol) {
				warnings = append(warnings, "Provider "+p.Name+" 协议 ("+p.Protocol+") 与 "+caps.Label+" 不兼容，已跳过")
				continue
			}
			selected = append(selected, p)
		}
		return selected, warnings
	}

	// If user explicitly saved a selection (including intentionally clearing it to empty), honor it strictly.
	if binding.ExplicitSelection {
		return selected, warnings
	}

	// Default selection for multi-provider targets when no explicit subset is pinned: all enabled compatible providers.
	if caps.SupportsMultiProvider {
		for _, p := range all {
			if !p.Enabled {
				continue
			}
			if protocolSupported(caps, p.Protocol) {
				selected = append(selected, p)
			}
		}
		return selected, warnings
	}

	// Single-slot targets: use explicit DefaultProviderID if configured.
	if binding.DefaultProviderID != "" {
		if p, ok := byID[binding.DefaultProviderID]; ok && p.Enabled && protocolSupported(caps, p.Protocol) {
			selected = append(selected, p)
		}
	}
	return selected, warnings
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
