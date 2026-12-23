package providers

import (
	"context"
	"os"
	"path/filepath"

	"github.com/TyrantLucifer/axon/internal/core"
)

// AgyTarget represents Google Antigravity CLI, which is strictly a personal OAuth subscription
// engine with no third-party provider override. It is read-only and always skipped cleanly.
type AgyTarget struct {
	homeDir string
}

func NewAgyTarget(homeDir string) *AgyTarget {
	return &AgyTarget{homeDir: homeDir}
}

func (t *AgyTarget) Name() string { return "agy" }

func (t *AgyTarget) Capabilities() core.ProviderTargetCaps {
	return core.ProviderTargetCaps{
		Name:                  "agy",
		Label:                 "Antigravity CLI",
		Description:           "Google Antigravity 个人订阅引擎 · 纯 OAuth 认证，不支持第三方 Provider 注入，始终安全跳过",
		ConfigPaths:           []string{filepath.Join(t.homeDir, ".gemini", "antigravity")},
		SupportedProtocols:    nil,
		Strategy:              core.TargetStrategySubscriptionOnly,
		SupportsMultiProvider: false,
		SupportsRestore:       false,
		DefaultSkipped:        true,
		SubscriptionOnly:      true,
	}
}

func (t *AgyTarget) Inspect(_ context.Context, _ map[string]bool, state TargetSyncState, binding core.TargetBinding) core.ProviderTargetStatus {
	caps := t.Capabilities()
	auth := inspectAgyAuth(t.homeDir)
	installed := detectBinaryInstalled("agy")
	if !installed {
		if _, err := os.Stat(filepath.Join(t.homeDir, ".gemini", "antigravity")); err == nil {
			installed = true
		}
	}
	return core.ProviderTargetStatus{
		ProviderTargetCaps:      caps,
		Installed:               installed,
		AuthState:               auth.AuthState,
		AuthDetail:              auth.AuthDetail,
		ProtectedBySubscription: true,
		LastSyncedAt:            state.LastSyncedAt,
		Binding:                 binding,
	}
}

func (t *AgyTarget) PlanSync(_ context.Context, _ []core.ModelProvider, _ SyncOptions) (core.ProviderSyncPlan, error) {
	caps := t.Capabilities()
	return core.ProviderSyncPlan{
		Target:                  t.Name(),
		Label:                   caps.Label,
		Action:                  "skip",
		Reason:                  "Antigravity CLI 为纯个人订阅引擎，不参与第三方 Model Provider 托管",
		ProtectedBySubscription: true,
		AuthState:               core.TargetAuthSubscriptionOnly,
	}, nil
}

func (t *AgyTarget) ApplySync(_ context.Context, _ []core.ModelProvider, opts SyncOptions) (core.ProviderSyncResult, TargetSyncState, error) {
	caps := t.Capabilities()
	return core.ProviderSyncResult{
		Target:                  t.Name(),
		Label:                   caps.Label,
		Status:                  "skipped",
		ProtectedBySubscription: true,
		Message:                 "Antigravity CLI 为纯个人订阅引擎，已自动跳过",
	}, opts.PrevState, nil
}

func (t *AgyTarget) RestoreOfficial(_ context.Context, state TargetSyncState) (core.ProviderRestoreResult, TargetSyncState, error) {
	caps := t.Capabilities()
	return core.ProviderRestoreResult{
		Target:  t.Name(),
		Label:   caps.Label,
		Status:  "unsupported",
		Message: "Antigravity CLI 始终使用官方个人订阅，未被修改",
	}, state, nil
}
