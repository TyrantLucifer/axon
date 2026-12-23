package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

type persistedRegistry struct {
	Version   int                           `json:"version"`
	Providers []core.ModelProvider          `json:"providers"`
	Bindings  map[string]core.TargetBinding `json:"bindings,omitempty"`
	UpdatedAt string                        `json:"updated_at,omitempty"`
}

type persistedSyncState struct {
	Targets map[string]TargetSyncState `json:"targets,omitempty"`
}

// SyncRequest describes a dry-run preview or apply request for one or more local agent targets.
type SyncRequest struct {
	Targets                   []string `json:"targets,omitempty"`
	AllowSubscriptionOverride bool     `json:"allow_subscription_override,omitempty"`
}

// Manager is the central control plane for managed ModelProviders and safe local agent config sync.
type Manager struct {
	mu          sync.Mutex
	homeDir     string
	dataDir     string
	resolver    EndpointResolver
	targets     []TargetSynchronizer
	targetByKey map[string]TargetSynchronizer
	httpClient  *http.Client
	onSynced    func()

	registry  persistedRegistry
	syncState persistedSyncState
}

func NewManager(homeDir, dataDir string) *Manager {
	if strings.TrimSpace(homeDir) == "" {
		homeDir, _ = os.UserHomeDir()
	}
	if strings.TrimSpace(dataDir) == "" {
		dataDir = filepath.Join(homeDir, ".axon")
	}
	resolver := DirectEndpointResolver{HomeDir: homeDir}
	m := &Manager{
		homeDir:     homeDir,
		dataDir:     dataDir,
		resolver:    resolver,
		targetByKey: make(map[string]TargetSynchronizer),
		registry: persistedRegistry{
			Version:  1,
			Bindings: make(map[string]core.TargetBinding),
		},
		syncState: persistedSyncState{
			Targets: make(map[string]TargetSyncState),
		},
	}
	m.registerTargets(resolver)
	m.loadLocked()
	return m
}

func (m *Manager) registerTargets(resolver EndpointResolver) {
	targets := []TargetSynchronizer{
		NewPiTarget(m.homeDir, m.dataDir, resolver),
		NewDSHTarget(m.homeDir, m.dataDir, resolver),
		NewClaudeTarget(m.homeDir, m.dataDir, resolver),
		NewCodexTarget(m.homeDir, m.dataDir, resolver),
		NewGeminiTarget(m.homeDir, m.dataDir, resolver),
		NewAgyTarget(m.homeDir),
	}
	m.targets = targets
	m.targetByKey = make(map[string]TargetSynchronizer, len(targets))
	for _, t := range targets {
		m.targetByKey[t.Name()] = t
	}
}

// SetEndpointResolver swaps the EndpointResolver (Phase 2 transparent metering proxy seam).
func (m *Manager) SetEndpointResolver(r EndpointResolver) {
	if r == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.resolver = r
	m.registerTargets(r)
}

// SetOnSynced registers an optional callback invoked after ApplySync or RestoreTarget writes configs.
func (m *Manager) SetOnSynced(fn func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onSynced = fn
}

// effectiveModelContextWindow returns a model's explicit context_window, falling back to provider default.
func effectiveModelContextWindow(p core.ModelProvider, m core.ProviderModelSpec) int {
	if m.ContextWindow > 0 {
		return m.ContextWindow
	}
	if p.DefaultContextWindow > 0 {
		return p.DefaultContextWindow
	}
	return 0
}

// effectiveModelMaxTokens returns a model's explicit max_tokens, falling back to provider default.
func effectiveModelMaxTokens(p core.ModelProvider, m core.ProviderModelSpec) int {
	if m.MaxTokens > 0 {
		return m.MaxTokens
	}
	if p.DefaultMaxTokens > 0 {
		return p.DefaultMaxTokens
	}
	return 0
}

// LookupModelContextWindow resolves a model's configured context window (in tokens) from
// managed providers (providers.json) first, then local Pi configs if not yet imported.
// Supports both "provider/model" (e.g. "deepseek/deepseek-chat") and bare "model" forms.
func (m *Manager) LookupModelContextWindow(_ string, model string) int64 {
	raw := strings.TrimSpace(model)
	if raw == "" {
		return 0
	}
	provHint := ""
	bare := raw
	if idx := strings.Index(raw, "/"); idx > 0 {
		provHint = strings.ToLower(strings.TrimSpace(raw[:idx]))
		bare = strings.TrimSpace(raw[idx+1:])
	}
	rawLower := strings.ToLower(raw)
	bareLower := strings.ToLower(bare)

	m.mu.Lock()
	homeDir := m.homeDir
	// Pass 1: exact provider hint match while holding lock so slice elements cannot race with imports/upserts.
	if provHint != "" {
		for _, p := range m.registry.Providers {
			if strings.ToLower(p.ID) != provHint {
				continue
			}
			for _, ms := range p.Models {
				if strings.ToLower(strings.TrimSpace(ms.ID)) == bareLower {
					if win := effectiveModelContextWindow(p, ms); win > 0 {
						m.mu.Unlock()
						return int64(win)
					}
				}
			}
			if p.DefaultContextWindow > 0 {
				win := int64(p.DefaultContextWindow)
				m.mu.Unlock()
				return win
			}
		}
	}

	// Pass 2: match full model ID or bare ID across managed providers.
	for _, p := range m.registry.Providers {
		for _, ms := range p.Models {
			idLower := strings.ToLower(strings.TrimSpace(ms.ID))
			if idLower == rawLower || (bareLower != "" && idLower == bareLower) {
				if win := effectiveModelContextWindow(p, ms); win > 0 {
					m.mu.Unlock()
					return int64(win)
				}
			}
		}
	}
	m.mu.Unlock()

	// Pass 3: lightweight fallback to local Pi models.json in case the user hasn't imported yet.
	if homeDir != "" {
		if rawPi, err := os.ReadFile(filepath.Join(homeDir, ".pi", "agent", "models.json")); err == nil && len(rawPi) > 0 {
			var doc struct {
				Providers map[string]struct {
					Models []struct {
						ID            string `json:"id"`
						ContextWindow int    `json:"contextWindow"`
					} `json:"models"`
				} `json:"providers"`
			}
			if json.Unmarshal(rawPi, &doc) == nil {
				for pk, pv := range doc.Providers {
					if provHint != "" && strings.ToLower(pk) != provHint {
						continue
					}
					for _, ms := range pv.Models {
						idLower := strings.ToLower(strings.TrimSpace(ms.ID))
						if (idLower == rawLower || idLower == bareLower) && ms.ContextWindow > 0 {
							return int64(ms.ContextWindow)
						}
					}
				}
			}
		}
	}
	return 0
}

func (m *Manager) registryPath() string {
	return filepath.Join(m.dataDir, "providers.json")
}

func (m *Manager) statePath() string {
	return filepath.Join(m.dataDir, "providers_state.json")
}

func (m *Manager) loadLocked() {
	if raw, err := os.ReadFile(m.registryPath()); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		var reg persistedRegistry
		if json.Unmarshal(raw, &reg) == nil {
			if reg.Bindings == nil {
				reg.Bindings = make(map[string]core.TargetBinding)
			}
			if reg.Version == 0 {
				reg.Version = 1
			}
			m.registry = reg
		}
	}
	if raw, err := os.ReadFile(m.statePath()); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		var st persistedSyncState
		if json.Unmarshal(raw, &st) == nil {
			if st.Targets == nil {
				st.Targets = make(map[string]TargetSyncState)
			}
			m.syncState = st
		}
	}
	m.ensureDefaultBindingsLocked()
}

func (m *Manager) ensureDefaultBindingsLocked() {
	if m.registry.Bindings == nil {
		m.registry.Bindings = make(map[string]core.TargetBinding)
	}
	for _, t := range m.targets {
		if _, ok := m.registry.Bindings[t.Name()]; !ok {
			caps := t.Capabilities()
			m.registry.Bindings[t.Name()] = core.TargetBinding{
				Target:  t.Name(),
				Enabled: !caps.DefaultSkipped && !caps.SubscriptionOnly,
			}
		}
	}
}

func (m *Manager) saveRegistryLocked() error {
	m.registry.Version = 1
	m.registry.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	raw, err := json.MarshalIndent(m.registry, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := writeFileAtomic(m.registryPath(), raw, 0o600); err != nil {
		return err
	}
	return writeManagedEnvFile(m.dataDir, m.homeDir, m.registry.Providers)
}

func (m *Manager) saveStateLocked() error {
	raw, err := json.MarshalIndent(m.syncState, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeFileAtomic(m.statePath(), raw, 0o600)
}

// Overview returns redacted providers, live inspected targets, and built-in starter presets.
func (m *Manager) Overview(ctx context.Context) core.ProvidersOverview {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.overviewLocked(ctx)
}

func (m *Manager) overviewLocked(ctx context.Context) core.ProvidersOverview {
	managedIDs := make(map[string]bool, len(m.registry.Providers))
	redacted := make([]core.ModelProvider, 0, len(m.registry.Providers))
	for _, p := range m.registry.Providers {
		managedIDs[p.ID] = true
		redacted = append(redacted, RedactProvider(p, m.homeDir))
	}
	targets := make([]core.ProviderTargetStatus, 0, len(m.targets))
	for _, t := range m.targets {
		st := m.syncState.Targets[t.Name()]
		bd := m.registry.Bindings[t.Name()]
		bd.Target = t.Name()
		targets = append(targets, t.Inspect(ctx, managedIDs, st, bd))
	}
	return core.ProvidersOverview{
		Providers: redacted,
		Targets:   targets,
		Presets:   BuiltinPresets(),
		UpdatedAt: m.registry.UpdatedAt,
	}
}

// UpsertProvider creates or updates a managed ModelProvider, preserving an existing inline secret
// when the update payload leaves api_key blank and clear_secret is false.
func (m *Manager) UpsertProvider(ctx context.Context, incoming core.ModelProvider) (core.ModelProvider, core.ProvidersOverview, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	p, err := normalizeAndValidateProvider(incoming)
	if err != nil {
		return core.ModelProvider{}, core.ProvidersOverview{}, err
	}

	now := time.Now().UTC()
	idx := -1
	for i, existing := range m.registry.Providers {
		if existing.ID == p.ID {
			idx = i
			break
		}
	}
	nextProviders := append([]core.ModelProvider(nil), m.registry.Providers...)
	if idx >= 0 {
		prev := nextProviders[idx]
		p.CreatedAt = prev.CreatedAt
		if p.CreatedAt.IsZero() {
			p.CreatedAt = now
		}
		if p.Source == "" {
			p.Source = prev.Source
		}
		// Preserve existing inline secret unless explicitly replaced or cleared.
		if p.Auth.APIKey == "" && !p.Auth.ClearSecret {
			p.Auth.APIKey = prev.Auth.APIKey
		}
		p.Auth.ClearSecret = false
		p.UpdatedAt = now
		nextProviders[idx] = p
	} else {
		p.CreatedAt = now
		p.UpdatedAt = now
		p.Auth.ClearSecret = false
		if p.Source == "" {
			p.Source = "manual"
		}
		nextProviders = append(nextProviders, p)
		sort.Slice(nextProviders, func(i, j int) bool {
			return nextProviders[i].ID < nextProviders[j].ID
		})
	}
	if err := validateManagedEnvConflicts(m.homeDir, nextProviders); err != nil {
		return core.ModelProvider{}, core.ProvidersOverview{}, err
	}
	m.registry.Providers = nextProviders

	if err := m.saveRegistryLocked(); err != nil {
		return core.ModelProvider{}, core.ProvidersOverview{}, err
	}
	return RedactProvider(p, m.homeDir), m.overviewLocked(ctx), nil
}

// DeleteProvider removes a managed provider from the registry and cleans it from target bindings.
func (m *Manager) DeleteProvider(ctx context.Context, id string) (core.ProvidersOverview, error) {
	id = NormalizeProviderID(id)
	m.mu.Lock()
	defer m.mu.Unlock()

	idx := -1
	for i, p := range m.registry.Providers {
		if p.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return core.ProvidersOverview{}, fmt.Errorf("provider %q 不存在", id)
	}
	m.registry.Providers = append(m.registry.Providers[:idx], m.registry.Providers[idx+1:]...)

	for tName, bd := range m.registry.Bindings {
		if len(bd.ProviderIDs) > 0 {
			filtered := make([]string, 0, len(bd.ProviderIDs))
			for _, pid := range bd.ProviderIDs {
				if pid != id {
					filtered = append(filtered, pid)
				}
			}
			bd.ProviderIDs = filtered
			// If deleting this provider emptied an explicit binding, keep it explicitly empty rather than falling back to all providers.
			if len(filtered) == 0 {
				bd.ExplicitSelection = true
			}
		}
		if bd.DefaultProviderID == id {
			bd.DefaultProviderID = ""
		}
		m.registry.Bindings[tName] = bd
	}

	if err := m.saveRegistryLocked(); err != nil {
		return core.ProvidersOverview{}, err
	}
	return m.overviewLocked(ctx), nil
}

// UpdateTargetBinding saves the user's desired provider selection and defaults for a specific agent target.
func (m *Manager) UpdateTargetBinding(ctx context.Context, target string, binding core.TargetBinding) (core.ProvidersOverview, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := m.targetByKey[target]
	if !ok {
		return core.ProvidersOverview{}, fmt.Errorf("未知同步目标 %q", target)
	}
	if t.Capabilities().SubscriptionOnly {
		return core.ProvidersOverview{}, fmt.Errorf("%s 为纯个人订阅引擎，不支持配置绑定", t.Capabilities().Label)
	}
	binding.Target = target
	binding.ProviderIDs = uniqueStrings(binding.ProviderIDs)
	binding.ExplicitSelection = true
	binding.DefaultProviderID = NormalizeProviderID(binding.DefaultProviderID)
	binding.DefaultModel = strings.TrimSpace(binding.DefaultModel)
	binding.DefaultThinking = strings.TrimSpace(binding.DefaultThinking)
	binding.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	m.registry.Bindings[target] = binding
	if err := m.saveRegistryLocked(); err != nil {
		return core.ProvidersOverview{}, err
	}
	return m.overviewLocked(ctx), nil
}

// ImportFromLocal discovers and losslessly imports providers from existing local agent configs
// (Pi, DeepSeek Harness, Gemini CLI, and un-subscribed Claude settings). Never reads or imports personal OAuth credentials.
func (m *Manager) ImportFromLocal(ctx context.Context) (core.ProviderImportResult, core.ProvidersOverview, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	res := core.ProviderImportResult{}
	existingByID := make(map[string]int, len(m.registry.Providers))
	for i, p := range m.registry.Providers {
		existingByID[p.ID] = i
	}

	for _, t := range m.targets {
		imp, ok := t.(TargetImporter)
		if !ok {
			continue
		}
		data, err := imp.ImportLocal(ctx)
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("导入 %s 失败: %v", t.Name(), err))
			continue
		}
		if len(data.Warnings) > 0 {
			res.Warnings = append(res.Warnings, data.Warnings...)
		}
		if len(data.Providers) == 0 {
			continue
		}
		if data.Source != "" {
			res.Sources = append(res.Sources, data.Source)
		}
		for _, p := range data.Providers {
			norm, err := normalizeAndValidateProvider(p)
			if err != nil {
				res.Skipped = append(res.Skipped, p.ID)
				continue
			}
			if idx, exists := existingByID[norm.ID]; exists {
				existing := m.registry.Providers[idx]
				if existing.BaseURL != "" && norm.BaseURL != "" && !strings.EqualFold(existing.BaseURL, norm.BaseURL) {
					res.Warnings = append(res.Warnings, fmt.Sprintf("跳过合并冲突的本地 Provider %q（已有地址 %s 与新来源 %s 不同，防止密钥串用）", norm.ID, existing.BaseURL, norm.BaseURL))
					res.Skipped = append(res.Skipped, norm.ID)
					continue
				}
				merged := mergeImportedProvider(existing, norm, m.homeDir)
				m.registry.Providers[idx] = merged
				res.Updated = append(res.Updated, norm.ID)
			} else {
				m.registry.Providers = append(m.registry.Providers, norm)
				existingByID[norm.ID] = len(m.registry.Providers) - 1
				res.Imported = append(res.Imported, RedactProvider(norm, m.homeDir))
			}
		}

		// Populate target binding for managed multi-provider targets (Pi) so 1-click full sync works right away.
		if t.Capabilities().SupportsMultiProvider && len(data.Binding.ProviderIDs) > 0 {
			cur := m.registry.Bindings[t.Name()]
			cur.Target = t.Name()
			cur.Enabled = true
			cur.ProviderIDs = uniqueStrings(append(cur.ProviderIDs, data.Binding.ProviderIDs...))
			if cur.DefaultProviderID == "" && data.Binding.DefaultProviderID != "" {
				cur.DefaultProviderID = data.Binding.DefaultProviderID
			}
			if cur.DefaultModel == "" && data.Binding.DefaultModel != "" {
				cur.DefaultModel = data.Binding.DefaultModel
			}
			if cur.DefaultThinking == "" && data.Binding.DefaultThinking != "" {
				cur.DefaultThinking = data.Binding.DefaultThinking
			}
			if data.Binding.ApplyDefault {
				cur.ApplyDefault = true
			}
			cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			m.registry.Bindings[t.Name()] = cur
		}
	}

	sort.Slice(m.registry.Providers, func(i, j int) bool {
		return m.registry.Providers[i].ID < m.registry.Providers[j].ID
	})
	// If two imported providers ended up referencing the same api_key_env with different secrets,
	// auto-assign an isolated AXON_PROVIDER_<ID>_API_KEY to the conflicting entry instead of failing import.
	if conflictWarns := autoResolveImportEnvConflicts(m.homeDir, m.registry.Providers); len(conflictWarns) > 0 {
		res.Warnings = append(res.Warnings, conflictWarns...)
	}
	res.Updated = uniqueStrings(res.Updated)
	res.Skipped = uniqueStrings(res.Skipped)
	res.Sources = uniqueStrings(res.Sources)

	if err := m.saveRegistryLocked(); err != nil {
		return res, core.ProvidersOverview{}, err
	}
	return res, m.overviewLocked(ctx), nil
}

// PlanSync performs a zero-write dry-run preview across selected targets (or all targets when empty).
func (m *Manager) PlanSync(ctx context.Context, req SyncRequest) ([]core.ProviderSyncPlan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	targets, bulk, err := m.resolveTargetsLocked(req.Targets)
	if err != nil {
		return nil, err
	}
	plans := make([]core.ProviderSyncPlan, 0, len(targets))
	for _, t := range targets {
		bd := m.registry.Bindings[t.Name()]
		bd.Target = t.Name()
		plan, err := t.PlanSync(ctx, m.registry.Providers, SyncOptions{
			BulkSync:                  bulk,
			AllowSubscriptionOverride: req.AllowSubscriptionOverride,
			Binding:                   bd,
			PrevState:                 m.syncState.Targets[t.Name()],
		})
		if err != nil {
			return nil, err
		}
		plans = append(plans, plan)
	}
	return plans, nil
}

// ApplySync executes atomic, backed-up provider synchronization to selected targets (or all safe targets).
func (m *Manager) ApplySync(ctx context.Context, req SyncRequest) ([]core.ProviderSyncResult, core.ProvidersOverview, error) {
	m.mu.Lock()
	targets, bulk, err := m.resolveTargetsLocked(req.Targets)
	if err != nil {
		m.mu.Unlock()
		return nil, core.ProvidersOverview{}, err
	}

	// Ensure ~/.axon/providers.env is up-to-date before writing agent configs.
	if err := writeManagedEnvFile(m.dataDir, m.homeDir, m.registry.Providers); err != nil {
		m.mu.Unlock()
		return nil, core.ProvidersOverview{}, fmt.Errorf("更新受管凭据环境文件失败: %w", err)
	}

	results := make([]core.ProviderSyncResult, 0, len(targets))
	anySynced := false
	for _, t := range targets {
		bd := m.registry.Bindings[t.Name()]
		bd.Target = t.Name()
		res, nextState, applyErr := t.ApplySync(ctx, m.registry.Providers, SyncOptions{
			BulkSync:                  bulk,
			AllowSubscriptionOverride: req.AllowSubscriptionOverride,
			Binding:                   bd,
			PrevState:                 m.syncState.Targets[t.Name()],
		})
		if applyErr != nil && res.Status == "" {
			res = core.ProviderSyncResult{
				Target:  t.Name(),
				Label:   t.Capabilities().Label,
				Status:  "failed",
				Message: applyErr.Error(),
			}
		}
		if res.Status == "synced" {
			anySynced = true
		}
		m.syncState.Targets[t.Name()] = nextState
		results = append(results, res)
	}
	_ = m.saveStateLocked()
	ov := m.overviewLocked(ctx)
	cb := m.onSynced
	m.mu.Unlock()

	if anySynced && cb != nil {
		cb()
	}
	return results, ov, nil
}

// RestoreTarget reverts a target (e.g. claude or codex) back to official subscription mode.
func (m *Manager) RestoreTarget(ctx context.Context, targetName string) (core.ProviderRestoreResult, core.ProvidersOverview, error) {
	m.mu.Lock()
	t, ok := m.targetByKey[targetName]
	if !ok {
		m.mu.Unlock()
		return core.ProviderRestoreResult{}, core.ProvidersOverview{}, fmt.Errorf("未知同步目标 %q", targetName)
	}
	res, nextState, err := t.RestoreOfficial(ctx, m.syncState.Targets[targetName])
	m.syncState.Targets[targetName] = nextState
	_ = m.saveStateLocked()
	ov := m.overviewLocked(ctx)
	cb := m.onSynced
	m.mu.Unlock()

	if err == nil && res.Status == "restored" && cb != nil {
		cb()
	}
	return res, ov, err
}

// TestProvider runs an on-demand connectivity & /models probe for an existing managed provider.
func (m *Manager) TestProvider(ctx context.Context, id string) (core.ProviderProbeResult, error) {
	id = NormalizeProviderID(id)
	m.mu.Lock()
	var found *core.ModelProvider
	for _, p := range m.registry.Providers {
		if p.ID == id {
			cp := p
			found = &cp
			break
		}
	}
	resolver := m.resolver
	client := m.httpClient
	m.mu.Unlock()

	if found == nil {
		return core.ProviderProbeResult{}, fmt.Errorf("provider %q 不存在", id)
	}
	return ProbeProvider(ctx, *found, resolver, client), nil
}

// TestUnsavedProvider probes an unsaved draft provider (e.g. from the Web UI editor form).
// For security, a saved inline API key is ONLY reused when draft.BaseURL matches the saved
// provider's BaseURL verbatim (preventing secret exfiltration to an altered endpoint).
func (m *Manager) TestUnsavedProvider(ctx context.Context, draft core.ModelProvider) core.ProviderProbeResult {
	m.mu.Lock()
	draftBase := strings.TrimRight(strings.TrimSpace(draft.BaseURL), "/")
	if draft.Auth.APIKey == "" && draft.ID != "" {
		nid := NormalizeProviderID(draft.ID)
		for _, p := range m.registry.Providers {
			if p.ID == nid {
				if strings.EqualFold(strings.TrimRight(strings.TrimSpace(p.BaseURL), "/"), draftBase) {
					draft.Auth.APIKey = p.Auth.APIKey
				}
				break
			}
		}
	}
	resolver := m.resolver
	client := m.httpClient
	m.mu.Unlock()
	draft.Protocol = NormalizeProtocol(draft.Protocol)
	return ProbeProvider(ctx, draft, resolver, client)
}

func (m *Manager) resolveTargetsLocked(names []string) ([]TargetSynchronizer, bool, error) {
	if len(names) == 0 {
		return m.targets, true, nil
	}
	seen := map[string]bool{}
	out := make([]TargetSynchronizer, 0, len(names))
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if n == "" || seen[n] {
			continue
		}
		t, ok := m.targetByKey[n]
		if !ok {
			return nil, false, fmt.Errorf("未知同步目标 %q", n)
		}
		seen[n] = true
		out = append(out, t)
	}
	if len(out) == 0 {
		return nil, false, errors.New("未指定任何有效同步目标")
	}
	return out, false, nil
}

func normalizeAndValidateProvider(in core.ModelProvider) (core.ModelProvider, error) {
	p := in
	p.ID = NormalizeProviderID(p.ID)
	if err := ValidateProviderID(p.ID); err != nil {
		return core.ModelProvider{}, err
	}
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		p.Name = p.ID
	}
	p.Protocol = NormalizeProtocol(p.Protocol)
	if p.Protocol == "" {
		return core.ModelProvider{}, fmt.Errorf("不支持的协议 %q（支持 anthropic-messages / openai-responses / openai-completions / google-generative-ai）", in.Protocol)
	}
	p.BaseURL = strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
	if err := validateProviderBaseURL(p.BaseURL); err != nil {
		return core.ModelProvider{}, err
	}
	p.TrustTier = NormalizeTrustTier(p.TrustTier)
	p.Auth.Type = NormalizeAuthType(p.Auth.Type)
	p.Auth.APIKeyRef = strings.TrimSpace(p.Auth.APIKeyRef)
	p.Auth.APIKeyEnv = strings.TrimSpace(p.Auth.APIKeyEnv)
	p.Auth.APIKey = strings.TrimSpace(p.Auth.APIKey)
	if p.Auth.APIKeyEnv == "" {
		p.Auth.APIKeyEnv = EffectiveEnvVarName(p)
	}
	if p.MeterMode == "" {
		p.MeterMode = core.ProviderMeterDirect
	}
	if len(p.Headers) > 0 {
		cleanH := make(map[string]string, len(p.Headers))
		for k, v := range p.Headers {
			k = strings.TrimSpace(k)
			if k != "" {
				cleanH[k] = strings.TrimSpace(v)
			}
		}
		p.Headers = cleanH
	}
	if p.DefaultContextWindow < 0 {
		p.DefaultContextWindow = 0
	}
	if p.DefaultMaxTokens < 0 {
		p.DefaultMaxTokens = 0
	}
	// Deduplicate models while preserving order.
	seenModels := map[string]bool{}
	cleanModels := make([]core.ProviderModelSpec, 0, len(p.Models))
	for _, m := range p.Models {
		m.ID = strings.TrimSpace(m.ID)
		if m.ID == "" || seenModels[m.ID] {
			continue
		}
		if m.ContextWindow < 0 {
			m.ContextWindow = 0
		}
		if m.MaxTokens < 0 {
			m.MaxTokens = 0
		}
		seenModels[m.ID] = true
		m.Name = strings.TrimSpace(m.Name)
		if m.API != "" {
			m.API = NormalizeProtocol(m.API)
		}
		cleanModels = append(cleanModels, m)
	}
	p.Models = cleanModels
	p.DefaultModel = strings.TrimSpace(p.DefaultModel)
	if p.DefaultModel == "" && len(p.Models) > 0 {
		p.DefaultModel = p.Models[0].ID
	}
	return p, nil
}

func mergeImportedProvider(base, incoming core.ModelProvider, homeDir string) core.ModelProvider {
	out := base
	if out.Name == "" || out.Name == out.ID {
		out.Name = incoming.Name
	}
	if out.BaseURL == "" {
		out.BaseURL = incoming.BaseURL
	}
	baseSecret, _ := ResolveProviderSecret(out.Auth, homeDir)
	incSecret, _ := ResolveProviderSecret(incoming.Auth, homeDir)
	differentSecrets := baseSecret != "" && incSecret != "" && baseSecret != incSecret

	if !differentSecrets {
		if out.Auth.APIKeyRef == "" && incoming.Auth.APIKeyRef != "" {
			out.Auth.APIKeyRef = incoming.Auth.APIKeyRef
		}
		if (out.Auth.APIKeyEnv == "" || strings.HasPrefix(out.Auth.APIKeyEnv, "AXON_PROVIDER_")) && incoming.Auth.APIKeyEnv != "" {
			out.Auth.APIKeyEnv = incoming.Auth.APIKeyEnv
		}
		if out.Auth.APIKey == "" && incoming.Auth.APIKey != "" {
			out.Auth.APIKey = incoming.Auth.APIKey
		}
	}
	if out.Auth.AuthHeader == nil && incoming.Auth.AuthHeader != nil {
		out.Auth.AuthHeader = incoming.Auth.AuthHeader
	}
	if len(incoming.Headers) > 0 {
		if out.Headers == nil {
			out.Headers = map[string]string{}
		}
		for k, v := range incoming.Headers {
			if _, exists := out.Headers[k]; !exists {
				out.Headers[k] = v
			}
		}
	}

	// Clone models slice before mutating so any published snapshot remains immutable.
	out.Models = append([]core.ProviderModelSpec(nil), base.Models...)
	// Merge models by ID, enriching missing fields from incoming.
	modelIdx := make(map[string]int, len(out.Models))
	for i, m := range out.Models {
		modelIdx[m.ID] = i
	}
	for _, m := range incoming.Models {
		if idx, exists := modelIdx[m.ID]; exists {
			cur := out.Models[idx]
			if cur.Name == "" && m.Name != "" {
				cur.Name = m.Name
			}
			if cur.ContextWindow == 0 && m.ContextWindow > 0 {
				cur.ContextWindow = m.ContextWindow
			}
			if cur.MaxTokens == 0 && m.MaxTokens > 0 {
				cur.MaxTokens = m.MaxTokens
			}
			if !cur.Reasoning && m.Reasoning {
				cur.Reasoning = true
			}
			if len(cur.ThinkingLevels) == 0 && len(m.ThinkingLevels) > 0 {
				cur.ThinkingLevels = m.ThinkingLevels
			}
			if len(cur.ThinkingLevelMap) == 0 && len(m.ThinkingLevelMap) > 0 {
				cur.ThinkingLevelMap = m.ThinkingLevelMap
			}
			if len(cur.Compat) == 0 && len(m.Compat) > 0 {
				cur.Compat = m.Compat
			}
			out.Models[idx] = cur
		} else {
			out.Models = append(out.Models, m)
			modelIdx[m.ID] = len(out.Models) - 1
		}
	}
	out.UpdatedAt = time.Now().UTC()
	return out
}

func autoResolveImportEnvConflicts(homeDir string, providers []core.ModelProvider) []string {
	envSecret := map[string]string{}
	envOwner := map[string]string{}
	var warnings []string
	for i := range providers {
		p := &providers[i]
		if !p.Enabled {
			continue
		}
		key, _ := ResolveProviderSecret(p.Auth, homeDir)
		if key == "" {
			continue
		}
		envName := EffectiveEnvVarName(*p)
		if prev, exists := envSecret[envName]; exists && prev != key {
			// Assign an isolated env var name derived from provider ID.
			isolated := EffectiveEnvVarName(core.ModelProvider{ID: p.ID})
			if isolated == envName {
				isolated = envName + "_ALT"
			}
			p.Auth.APIKeyEnv = isolated
			warnings = append(warnings, fmt.Sprintf("供应商 %q 与 %q 原共用环境变量 %s 但密钥不同，已自动为 %q 分配独立变量 %s", p.ID, envOwner[envName], envName, p.ID, isolated))
			envSecret[isolated] = key
			envOwner[isolated] = p.ID
			continue
		}
		envSecret[envName] = key
		envOwner[envName] = p.ID
	}
	return warnings
}
