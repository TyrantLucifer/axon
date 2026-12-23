package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

// PiTarget synchronizes managed providers into ~/.pi/agent/models.json and optionally
// updates defaultProvider/defaultModel/defaultThinkingLevel in ~/.pi/agent/settings.json.
// Never touches ~/.pi/agent/auth.json.
type PiTarget struct {
	homeDir  string
	dataDir  string
	resolver EndpointResolver
}

func NewPiTarget(homeDir, dataDir string, resolver EndpointResolver) *PiTarget {
	return &PiTarget{homeDir: homeDir, dataDir: dataDir, resolver: resolver}
}

func (t *PiTarget) Name() string { return "pi" }

func (t *PiTarget) modelsPath() string {
	return filepath.Join(t.homeDir, ".pi", "agent", "models.json")
}

func (t *PiTarget) settingsPath() string {
	return filepath.Join(t.homeDir, ".pi", "agent", "settings.json")
}

func (t *PiTarget) Capabilities() core.ProviderTargetCaps {
	return core.ProviderTargetCaps{
		Name:        "pi",
		Label:       "Pi Coding Agent",
		Description: "主力多模型编程引擎 · 原生多 Provider 共存，导入后由 Axon 统一托管 models.json（绝不触碰 auth.json）",
		ConfigPaths: []string{
			t.modelsPath(),
			t.settingsPath(),
		},
		SupportedProtocols: []string{
			core.ProtocolAnthropicMessages,
			core.ProtocolOpenAIResponses,
			core.ProtocolOpenAICompletions,
			core.ProtocolGoogleGenerativeAI,
		},
		Strategy:              core.TargetStrategyManagedReplace,
		SupportsMultiProvider: true,
		SupportsRestore:       false,
		DefaultSkipped:        false,
		SubscriptionOnly:      false,
	}
}

func (t *PiTarget) Inspect(_ context.Context, managedIDs map[string]bool, state TargetSyncState, binding core.TargetBinding) core.ProviderTargetStatus {
	caps := t.Capabilities()
	auth := inspectPiAuth(t.homeDir)
	localIDs := readPiProviderIDs(t.modelsPath())
	var synced, unmanaged []string
	for _, id := range localIDs {
		if managedIDs[id] {
			synced = append(synced, id)
		} else {
			unmanaged = append(unmanaged, id)
		}
	}
	defProv, defModel, _ := readPiSettingsDefaults(t.settingsPath())
	installed := detectBinaryInstalled("pi")
	if !installed {
		if _, err := os.Stat(filepath.Join(t.homeDir, ".pi")); err == nil {
			installed = true
		}
	}
	return core.ProviderTargetStatus{
		ProviderTargetCaps:      caps,
		Installed:               installed,
		AuthState:               auth.AuthState,
		AuthDetail:              auth.AuthDetail,
		ProtectedBySubscription: false,
		SyncedProviderIDs:       synced,
		LocalProviderIDs:        localIDs,
		UnmanagedProviderIDs:    unmanaged,
		ActiveProviderID:        defProv,
		ActiveModel:             defModel,
		HasBackup:               hasTargetBackup(t.dataDir, t.Name()),
		LastSyncedAt:            state.LastSyncedAt,
		Binding:                 binding,
	}
}

func (t *PiTarget) buildModelsDoc(selected []core.ModelProvider, redactSecrets bool) ([]byte, []string, error) {
	doc := map[string]any{}
	var existingProviders map[string]any
	if raw, err := os.ReadFile(t.modelsPath()); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, nil, fmt.Errorf("解析现有 %s 失败: %w", t.modelsPath(), err)
		}
		existingProviders, _ = doc["providers"].(map[string]any)
	}
	provMap := make(map[string]any, len(selected))
	var warnings []string
	auth := inspectPiAuth(t.homeDir)

	// Preserve any pre-existing providers in models.json whose key collides with active Pi auth.json OAuth entries.
	for k, v := range existingProviders {
		if auth.OAuthKeys[strings.ToLower(strings.TrimSpace(k))] {
			if redactSecrets {
				provMap[k] = map[string]any{"_preserved_oauth_entry": true}
			} else {
				provMap[k] = v
			}
		}
	}

	for _, p := range selected {
		if auth.OAuthKeys[strings.ToLower(p.ID)] {
			warnings = append(warnings, fmt.Sprintf("Provider ID %q 与 Pi auth.json 中的 OAuth 条目同名，已跳过并保留原有条目以保护个人登录", p.ID))
			continue
		}
		ep := t.resolver.Resolve(p)
		apiKeyVal := ep.APIKey
		if redactSecrets && apiKeyVal != "" {
			apiKeyVal = MaskSecret(apiKeyVal)
		}
		headersOut := ep.Headers
		if redactSecrets && len(headersOut) > 0 {
			headersOut = RedactHeaders(headersOut)
		}
		entry := map[string]any{
			"name":    p.Name,
			"baseUrl": ep.BaseURL,
		}
		if p.Protocol != "" {
			entry["api"] = p.Protocol
		}
		if apiKeyVal != "" {
			entry["apiKey"] = apiKeyVal
		}
		if p.Auth.AuthHeader != nil {
			entry["authHeader"] = *p.Auth.AuthHeader
		} else {
			entry["authHeader"] = ep.AuthHeader
		}
		if len(headersOut) > 0 {
			entry["headers"] = headersOut
		}
		modelsArr := make([]map[string]any, 0, len(p.Models))
		for _, m := range p.Models {
			if strings.TrimSpace(m.ID) == "" {
				continue
			}
			mObj := map[string]any{
				"id": m.ID,
			}
			if m.Name != "" && m.Name != m.ID {
				mObj["name"] = m.Name
			}
			mAPI := m.API
			if mAPI == "" {
				mAPI = p.Protocol
			}
			if mAPI != "" {
				mObj["api"] = mAPI
			}
			if ctxWin := effectiveModelContextWindow(p, m); ctxWin > 0 {
				mObj["contextWindow"] = ctxWin
			}
			if maxTok := effectiveModelMaxTokens(p, m); maxTok > 0 {
				mObj["maxTokens"] = maxTok
			}
			if m.Reasoning {
				mObj["reasoning"] = true
			}
			if len(m.ThinkingLevelMap) > 0 {
				mObj["thinkingLevelMap"] = m.ThinkingLevelMap
			} else if len(m.ThinkingLevels) > 0 {
				tMap := map[string]any{}
				for _, lv := range m.ThinkingLevels {
					tMap[lv] = lv
				}
				mObj["thinkingLevelMap"] = tMap
			}
			if len(m.Compat) > 0 {
				mObj["compat"] = m.Compat
			}
			modelsArr = append(modelsArr, mObj)
		}
		entry["models"] = modelsArr
		provMap[p.ID] = entry
	}
	if redactSecrets {
		previewDoc := map[string]any{"providers": provMap}
		out, err := json.MarshalIndent(previewDoc, "", "  ")
		if err != nil {
			return nil, warnings, err
		}
		out = append(out, '\n')
		return out, warnings, nil
	}
	doc["providers"] = provMap
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, warnings, err
	}
	out = append(out, '\n')
	return out, warnings, nil
}

func (t *PiTarget) buildSettingsDoc(binding core.TargetBinding, selected []core.ModelProvider) ([]byte, bool, error) {
	if !binding.ApplyDefault || (binding.DefaultProviderID == "" && binding.DefaultModel == "") {
		return nil, false, nil
	}
	doc := map[string]any{}
	if raw, err := os.ReadFile(t.settingsPath()); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, false, fmt.Errorf("解析现有 %s 失败: %w", t.settingsPath(), err)
		}
	}
	changed := false
	if binding.DefaultProviderID != "" {
		if prev, _ := doc["defaultProvider"].(string); prev != binding.DefaultProviderID {
			doc["defaultProvider"] = binding.DefaultProviderID
			changed = true
		}
	}
	defModel := strings.TrimSpace(binding.DefaultModel)
	if defModel == "" && binding.DefaultProviderID != "" {
		for _, p := range selected {
			if p.ID == binding.DefaultProviderID {
				if p.DefaultModel != "" {
					defModel = p.DefaultModel
				} else if len(p.Models) > 0 {
					defModel = p.Models[0].ID
				}
				break
			}
		}
	}
	if defModel != "" {
		if prev, _ := doc["defaultModel"].(string); prev != defModel {
			doc["defaultModel"] = defModel
			changed = true
		}
	}
	if strings.TrimSpace(binding.DefaultThinking) != "" {
		if prev, _ := doc["defaultThinkingLevel"].(string); prev != strings.TrimSpace(binding.DefaultThinking) {
			doc["defaultThinkingLevel"] = strings.TrimSpace(binding.DefaultThinking)
			changed = true
		}
	}
	if !changed {
		return nil, false, nil
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, false, err
	}
	out = append(out, '\n')
	return out, true, nil
}

func (t *PiTarget) PlanSync(_ context.Context, providers []core.ModelProvider, opts SyncOptions) (core.ProviderSyncPlan, error) {
	caps := t.Capabilities()
	selected, warnings := selectCompatibleProviders(caps, providers, opts.Binding)
	plan := core.ProviderSyncPlan{
		Target:            t.Name(),
		Label:             caps.Label,
		AuthState:         core.TargetAuthAPIProvider,
		Warnings:          warnings,
		DefaultProviderID: opts.Binding.DefaultProviderID,
		DefaultModel:      opts.Binding.DefaultModel,
	}
	if len(selected) == 0 && len(opts.PrevState.ManagedProviderIDs) == 0 {
		plan.Action = "noop"
		plan.Reason = "没有可同步到 Pi 的已启用兼容 Provider"
		return plan, nil
	}
	redactedModels, w2, err := t.buildModelsDoc(selected, true)
	if err != nil {
		return plan, err
	}
	plan.Warnings = append(plan.Warnings, w2...)
	for _, p := range selected {
		plan.ProvidersToWrite = append(plan.ProvidersToWrite, p.ID)
	}
	action := "update"
	if _, err := os.Stat(t.modelsPath()); os.IsNotExist(err) {
		action = "create"
	}
	plan.Files = append(plan.Files, core.ProviderFileChange{
		Path:        t.modelsPath(),
		Action:      action,
		Summary:     fmt.Sprintf("全托管写入 %d 个 Provider（保留 auth.json 与其他配置）", len(selected)),
		DiffPreview: truncatePreview(string(redactedModels), 2000),
	})
	if settingsRaw, changed, err := t.buildSettingsDoc(opts.Binding, selected); err == nil && changed {
		sAct := "update"
		if _, err := os.Stat(t.settingsPath()); os.IsNotExist(err) {
			sAct = "create"
		}
		plan.Files = append(plan.Files, core.ProviderFileChange{
			Path:        t.settingsPath(),
			Action:      sAct,
			Summary:     fmt.Sprintf("更新默认 Provider=%s / Model=%s", opts.Binding.DefaultProviderID, opts.Binding.DefaultModel),
			DiffPreview: truncatePreview(string(settingsRaw), 800),
		})
	}
	plan.Action = "sync"
	plan.Reason = fmt.Sprintf("将同步 %d 个 Provider 到 Pi", len(selected))
	return plan, nil
}

func (t *PiTarget) ApplySync(_ context.Context, providers []core.ModelProvider, opts SyncOptions) (core.ProviderSyncResult, TargetSyncState, error) {
	caps := t.Capabilities()
	state := opts.PrevState
	selected, warnings := selectCompatibleProviders(caps, providers, opts.Binding)
	if len(selected) == 0 && len(opts.PrevState.ManagedProviderIDs) == 0 {
		return core.ProviderSyncResult{
			Target:   t.Name(),
			Label:    caps.Label,
			Status:   "skipped",
			Message:  "没有可同步到 Pi 的已启用兼容 Provider",
			Warnings: warnings,
		}, state, nil
	}
	modelsRaw, w2, err := t.buildModelsDoc(selected, false)
	if err != nil {
		return core.ProviderSyncResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}
	warnings = append(warnings, w2...)

	settingsRaw, settingsChanged, err := t.buildSettingsDoc(opts.Binding, selected)
	if err != nil {
		return core.ProviderSyncResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}

	toBackup := []string{t.modelsPath()}
	if settingsChanged {
		toBackup = append(toBackup, t.settingsPath())
	}
	backupPath, err := backupTargetFiles(t.dataDir, t.Name(), toBackup)
	if err != nil {
		return core.ProviderSyncResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}
	if err := writeFileAtomic(t.modelsPath(), modelsRaw, 0o600); err != nil {
		return core.ProviderSyncResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}
	writtenFiles := []string{t.modelsPath()}
	if settingsChanged {
		if err := writeFileAtomic(t.settingsPath(), settingsRaw, 0o600); err != nil {
			return core.ProviderSyncResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
		}
		writtenFiles = append(writtenFiles, t.settingsPath())
	}

	now := time.Now().UTC().Format(time.RFC3339)
	ids := make([]string, 0, len(selected))
	for _, p := range selected {
		ids = append(ids, p.ID)
	}
	state.ManagedProviderIDs = ids
	state.LastSyncedAt = now
	if backupPath != "" {
		state.LastBackupPath = backupPath
	}

	return core.ProviderSyncResult{
		Target:           t.Name(),
		Label:            caps.Label,
		Status:           "synced",
		Message:          fmt.Sprintf("已将 %d 个 Provider 同步至 Pi（models.json）", len(ids)),
		BackupPath:       backupPath,
		FilesWritten:     writtenFiles,
		Warnings:         warnings,
		WrittenProviders: ids,
		SyncedAt:         now,
	}, state, nil
}

func (t *PiTarget) RestoreOfficial(_ context.Context, state TargetSyncState) (core.ProviderRestoreResult, TargetSyncState, error) {
	return core.ProviderRestoreResult{
		Target:  t.Name(),
		Label:   t.Capabilities().Label,
		Status:  "unsupported",
		Message: "Pi 为原生多 Provider 共存架构，未修改 auth.json，无需恢复官方订阅",
	}, state, nil
}

// ImportLocal losslessly imports existing providers & default model settings from ~/.pi/agent/models.json & settings.json.
func (t *PiTarget) ImportLocal(_ context.Context) (ImportedTargetData, error) {
	raw, err := os.ReadFile(t.modelsPath())
	if err != nil {
		if os.IsNotExist(err) {
			return ImportedTargetData{}, nil
		}
		return ImportedTargetData{}, err
	}
	var cfg struct {
		Providers map[string]struct {
			Name       string            `json:"name"`
			BaseURL    string            `json:"baseUrl"`
			API        string            `json:"api"`
			APIKey     string            `json:"apiKey"`
			AuthHeader *bool             `json:"authHeader"`
			Headers    map[string]string `json:"headers"`
			Models     []struct {
				ID               string         `json:"id"`
				Name             string         `json:"name"`
				API              string         `json:"api"`
				ContextWindow    int            `json:"contextWindow"`
				MaxTokens        int            `json:"maxTokens"`
				Reasoning        bool           `json:"reasoning"`
				ThinkingLevelMap map[string]any `json:"thinkingLevelMap"`
				Compat           map[string]any `json:"compat"`
			} `json:"models"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return ImportedTargetData{}, fmt.Errorf("解析 %s 失败: %w", t.modelsPath(), err)
	}

	keys := make([]string, 0, len(cfg.Providers))
	for k := range cfg.Providers {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var out []core.ModelProvider
	var ids []string
	now := time.Now().UTC()
	for _, k := range keys {
		pv := cfg.Providers[k]
		id := NormalizeProviderID(k)
		if err := ValidateProviderID(id); err != nil {
			continue
		}
		proto := NormalizeProtocol(pv.API)
		var models []core.ProviderModelSpec
		for _, m := range pv.Models {
			if strings.TrimSpace(m.ID) == "" {
				continue
			}
			if proto == "" && m.API != "" {
				proto = NormalizeProtocol(m.API)
			}
			var levels []string
			if len(m.ThinkingLevelMap) > 0 {
				for _, cand := range []string{"minimal", "low", "medium", "high", "xhigh", "max"} {
					if val, ok := m.ThinkingLevelMap[cand]; ok && val != nil {
						levels = append(levels, cand)
					}
				}
			}
			models = append(models, core.ProviderModelSpec{
				ID:               m.ID,
				Name:             m.Name,
				API:              NormalizeProtocol(m.API),
				ContextWindow:    m.ContextWindow,
				MaxTokens:        m.MaxTokens,
				Reasoning:        m.Reasoning,
				ThinkingLevels:   levels,
				ThinkingLevelMap: m.ThinkingLevelMap,
				Compat:           m.Compat,
			})
		}
		if proto == "" {
			proto = core.ProtocolAnthropicMessages
		}
		authCfg := core.ProviderAuthConfig{
			Type:       core.ProviderAuthTypeBearer,
			AuthHeader: pv.AuthHeader,
		}
		if pv.AuthHeader != nil && !*pv.AuthHeader {
			authCfg.Type = core.ProviderAuthTypeXAPIKey
		}
		if strings.TrimSpace(pv.APIKey) != "" {
			authCfg.APIKey = strings.TrimSpace(pv.APIKey)
		}
		name := strings.TrimSpace(pv.Name)
		if name == "" {
			name = id
		}
		defModel := ""
		if len(models) > 0 {
			defModel = models[0].ID
		}
		trust := core.ProviderTrustGeneral
		out = append(out, core.ModelProvider{
			ID:           id,
			Name:         name,
			Protocol:     proto,
			BaseURL:      strings.TrimRight(strings.TrimSpace(pv.BaseURL), "/"),
			Auth:         authCfg,
			Headers:      pv.Headers,
			TrustTier:    trust,
			Enabled:      true,
			Models:       models,
			DefaultModel: defModel,
			MeterMode:    core.ProviderMeterDirect,
			Source:       "imported:pi",
			CreatedAt:    now,
			UpdatedAt:    now,
		})
		ids = append(ids, id)
	}

	defProv, defModel, defThink := readPiSettingsDefaults(t.settingsPath())
	binding := core.TargetBinding{
		Target:            t.Name(),
		Enabled:           true,
		ProviderIDs:       ids,
		DefaultProviderID: NormalizeProviderID(defProv),
		DefaultModel:      defModel,
		DefaultThinking:   defThink,
		ApplyDefault:      defProv != "" || defModel != "",
	}
	return ImportedTargetData{
		Providers: out,
		Binding:   binding,
		Source:    t.modelsPath(),
	}, nil
}

func readPiProviderIDs(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc struct {
		Providers map[string]any `json:"providers"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	ids := make([]string, 0, len(doc.Providers))
	for k := range doc.Providers {
		ids = append(ids, k)
	}
	sort.Strings(ids)
	return ids
}

func readPiSettingsDefaults(path string) (provider, model, thinking string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", "", ""
	}
	var st struct {
		DefaultProvider      string `json:"defaultProvider"`
		DefaultModel         string `json:"defaultModel"`
		DefaultThinkingLevel string `json:"defaultThinkingLevel"`
	}
	if json.Unmarshal(raw, &st) == nil {
		return strings.TrimSpace(st.DefaultProvider), strings.TrimSpace(st.DefaultModel), strings.TrimSpace(st.DefaultThinkingLevel)
	}
	return "", "", ""
}

func truncatePreview(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "\n... (truncated)"
}
