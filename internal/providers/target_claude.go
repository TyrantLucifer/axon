package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

var claudeManagedEnvKeys = []string{
	"ANTHROPIC_BASE_URL",
	"ANTHROPIC_AUTH_TOKEN",
	"ANTHROPIC_API_KEY",
	"ANTHROPIC_MODEL",
	"ANTHROPIC_DEFAULT_OPUS_MODEL",
	"ANTHROPIC_DEFAULT_SONNET_MODEL",
	"ANTHROPIC_DEFAULT_HAIKU_MODEL",
	"ANTHROPIC_CUSTOM_HEADERS",
}

const (
	claudeExtraManagedMaxOut = "managed_max_output_tokens"
	claudeExtraPrevMaxOut    = "prev_max_output_tokens"
	claudeExtraHadPrevMaxOut = "had_prev_max_output_tokens"
)

// ClaudeTarget manages ~/.claude/settings.json env keys for Anthropic-compatible providers
// with strict Claude Pro/Max OAuth subscription protection and 1-click official restore.
type ClaudeTarget struct {
	homeDir  string
	dataDir  string
	resolver EndpointResolver
}

func NewClaudeTarget(homeDir, dataDir string, resolver EndpointResolver) *ClaudeTarget {
	return &ClaudeTarget{homeDir: homeDir, dataDir: dataDir, resolver: resolver}
}

func (t *ClaudeTarget) Name() string { return "claude" }

func (t *ClaudeTarget) settingsPath() string {
	return filepath.Join(t.homeDir, ".claude", "settings.json")
}

func (t *ClaudeTarget) Capabilities() core.ProviderTargetCaps {
	return core.ProviderTargetCaps{
		Name:        "claude",
		Label:       "Claude Code",
		Description: "Anthropic 命令行编程 Agent · 检测到 Claude 个人订阅时自动跳过，未订阅可直接写入并支持一键恢复官方模式",
		ConfigPaths: []string{t.settingsPath()},
		SupportedProtocols: []string{
			core.ProtocolAnthropicMessages,
		},
		Strategy:              core.TargetStrategySingleSlot,
		SupportsMultiProvider: false,
		SupportsRestore:       true,
		DefaultSkipped:        false,
		SubscriptionOnly:      false,
	}
}

func (t *ClaudeTarget) Inspect(_ context.Context, _ map[string]bool, state TargetSyncState, binding core.TargetBinding) core.ProviderTargetStatus {
	caps := t.Capabilities()
	auth := inspectClaudeAuth(t.homeDir)
	installed := detectBinaryInstalled("claude")
	if !installed {
		if _, err := os.Stat(filepath.Join(t.homeDir, ".claude")); err == nil {
			installed = true
		}
	}
	activeModel := readClaudeActiveModel(t.settingsPath())
	var synced []string
	if state.ActiveProviderID != "" && auth.AuthState == core.TargetAuthAPIProvider {
		synced = []string{state.ActiveProviderID}
	}
	return core.ProviderTargetStatus{
		ProviderTargetCaps:      caps,
		Installed:               installed,
		AuthState:               auth.AuthState,
		AuthDetail:              auth.AuthDetail,
		ProtectedBySubscription: auth.ProtectedBySubscription,
		SyncedProviderIDs:       synced,
		ActiveProviderID:        state.ActiveProviderID,
		ActiveModel:             activeModel,
		HasBackup:               hasTargetBackup(t.dataDir, t.Name()),
		LastSyncedAt:            state.LastSyncedAt,
		Binding:                 binding,
	}
}

func (t *ClaudeTarget) pickProvider(providers []core.ModelProvider, binding core.TargetBinding) (core.ModelProvider, bool, []string) {
	caps := t.Capabilities()
	selected, warnings := selectCompatibleProviders(caps, providers, binding)
	if len(selected) > 0 {
		return selected[0], true, warnings
	}
	// If single-slot binding has DefaultProviderID empty, check if binding.ProviderIDs had one.
	return core.ModelProvider{}, false, warnings
}

func (t *ClaudeTarget) buildSettingsDoc(p core.ModelProvider, binding core.TargetBinding, state *TargetSyncState, redactSecrets bool) ([]byte, []string, error) {
	doc := map[string]any{}
	if raw, err := os.ReadFile(t.settingsPath()); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, nil, fmt.Errorf("解析现有 %s 失败: %w", t.settingsPath(), err)
		}
	}
	envMap, _ := doc["env"].(map[string]any)
	if envMap == nil {
		envMap = map[string]any{}
	}
	// Clear prior managed Anthropic override keys so bearer/x-api-key never collide.
	for _, k := range claudeManagedEnvKeys {
		delete(envMap, k)
	}

	ep := t.resolver.Resolve(p)
	envMap["ANTHROPIC_BASE_URL"] = ep.BaseURL
	writtenKeys := []string{"ANTHROPIC_BASE_URL"}

	if ep.APIKey != "" {
		val := ep.APIKey
		if redactSecrets {
			val = MaskSecret(val)
		}
		if ep.AuthType == core.ProviderAuthTypeXAPIKey {
			envMap["ANTHROPIC_API_KEY"] = val
			writtenKeys = append(writtenKeys, "ANTHROPIC_API_KEY")
		} else {
			envMap["ANTHROPIC_AUTH_TOKEN"] = val
			writtenKeys = append(writtenKeys, "ANTHROPIC_AUTH_TOKEN")
		}
	}

	activeModel := strings.TrimSpace(binding.DefaultModel)
	if activeModel == "" {
		activeModel = strings.TrimSpace(p.DefaultModel)
	}
	if activeModel == "" && len(p.Models) > 0 {
		activeModel = strings.TrimSpace(p.Models[0].ID)
	}
	if activeModel != "" {
		envMap["ANTHROPIC_MODEL"] = activeModel
		writtenKeys = append(writtenKeys, "ANTHROPIC_MODEL")
	}

	// Resolve effective model spec (for CLAUDE_CODE_MAX_OUTPUT_TOKENS) while preserving user-owned values.
	var activeSpec core.ProviderModelSpec
	for _, m := range p.Models {
		if strings.TrimSpace(m.ID) == activeModel {
			activeSpec = m
			break
		}
	}
	prevManagedMaxOut := state != nil && state.Extra[claudeExtraManagedMaxOut] == "1"
	if maxTok := effectiveModelMaxTokens(p, activeSpec); maxTok > 0 {
		if !redactSecrets && state != nil && !prevManagedMaxOut {
			if state.Extra == nil {
				state.Extra = map[string]string{}
			}
			if orig, exists := envMap["CLAUDE_CODE_MAX_OUTPUT_TOKENS"]; exists {
				state.Extra[claudeExtraHadPrevMaxOut] = "1"
				state.Extra[claudeExtraPrevMaxOut] = fmt.Sprint(orig)
			} else {
				state.Extra[claudeExtraHadPrevMaxOut] = "0"
				delete(state.Extra, claudeExtraPrevMaxOut)
			}
			state.Extra[claudeExtraManagedMaxOut] = "1"
		}
		envMap["CLAUDE_CODE_MAX_OUTPUT_TOKENS"] = strconv.Itoa(maxTok)
		writtenKeys = append(writtenKeys, "CLAUDE_CODE_MAX_OUTPUT_TOKENS")
	} else if prevManagedMaxOut {
		if state.Extra[claudeExtraHadPrevMaxOut] == "1" {
			envMap["CLAUDE_CODE_MAX_OUTPUT_TOKENS"] = state.Extra[claudeExtraPrevMaxOut]
		} else {
			delete(envMap, "CLAUDE_CODE_MAX_OUTPUT_TOKENS")
		}
		if !redactSecrets && state != nil {
			delete(state.Extra, claudeExtraManagedMaxOut)
			delete(state.Extra, claudeExtraHadPrevMaxOut)
			delete(state.Extra, claudeExtraPrevMaxOut)
		}
	}

	// For non-official custom Anthropic gateways, default opus/sonnet/haiku tier aliases to
	// activeModel when not explicitly mapped so internal Claude Code calls never hit the gateway
	// with unknown stock Claude model IDs.
	isOfficialAnthropic := strings.Contains(strings.ToLower(ep.BaseURL), "api.anthropic.com")
	opus := strings.TrimSpace(p.ClaudeModelMap["opus"])
	sonnet := strings.TrimSpace(p.ClaudeModelMap["sonnet"])
	haiku := strings.TrimSpace(p.ClaudeModelMap["haiku"])
	if !isOfficialAnthropic && activeModel != "" {
		if opus == "" {
			opus = activeModel
		}
		if sonnet == "" {
			sonnet = activeModel
		}
		if haiku == "" {
			haiku = activeModel
		}
	}
	if opus != "" {
		envMap["ANTHROPIC_DEFAULT_OPUS_MODEL"] = opus
		writtenKeys = append(writtenKeys, "ANTHROPIC_DEFAULT_OPUS_MODEL")
	}
	if sonnet != "" {
		envMap["ANTHROPIC_DEFAULT_SONNET_MODEL"] = sonnet
		writtenKeys = append(writtenKeys, "ANTHROPIC_DEFAULT_SONNET_MODEL")
	}
	if haiku != "" {
		envMap["ANTHROPIC_DEFAULT_HAIKU_MODEL"] = haiku
		writtenKeys = append(writtenKeys, "ANTHROPIC_DEFAULT_HAIKU_MODEL")
	}
	if len(ep.Headers) > 0 {
		headersOut := ep.Headers
		if redactSecrets {
			headersOut = RedactHeaders(headersOut)
		}
		hKeys := make([]string, 0, len(headersOut))
		for k := range headersOut {
			hKeys = append(hKeys, k)
		}
		sort.Strings(hKeys)
		var lines []string
		for _, k := range hKeys {
			lines = append(lines, fmt.Sprintf("%s: %s", k, headersOut[k]))
		}
		envMap["ANTHROPIC_CUSTOM_HEADERS"] = strings.Join(lines, "\n")
		writtenKeys = append(writtenKeys, "ANTHROPIC_CUSTOM_HEADERS")
	}

	if redactSecrets {
		// Dry-run preview shows ONLY Axon-managed env keys, never exposing unrelated user env/hooks/secrets.
		managedPreview := map[string]any{}
		for _, k := range writtenKeys {
			managedPreview[k] = envMap[k]
		}
		out, err := json.MarshalIndent(map[string]any{"env": managedPreview}, "", "  ")
		if err != nil {
			return nil, nil, err
		}
		out = append(out, '\n')
		return out, writtenKeys, nil
	}

	doc["env"] = envMap
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	out = append(out, '\n')
	return out, writtenKeys, nil
}

func (t *ClaudeTarget) PlanSync(_ context.Context, providers []core.ModelProvider, opts SyncOptions) (core.ProviderSyncPlan, error) {
	caps := t.Capabilities()
	auth := inspectClaudeAuth(t.homeDir)
	plan := core.ProviderSyncPlan{
		Target:                  t.Name(),
		Label:                   caps.Label,
		AuthState:               auth.AuthState,
		ProtectedBySubscription: auth.ProtectedBySubscription,
	}

	// Strictly skip Claude Code whenever personal OAuth subscription is detected unless explicitly overridden.
	if auth.ProtectedBySubscription && !opts.AllowSubscriptionOverride {
		plan.Action = "skip"
		plan.Reason = "检测到 Claude Code 已登录个人 OAuth 订阅，已自动跳过全局写入（保护个人订阅不被劫持）"
		return plan, nil
	}

	chosen, ok, warnings := t.pickProvider(providers, opts.Binding)
	plan.Warnings = warnings
	if !ok {
		plan.Action = "noop"
		plan.Reason = "未为 Claude Code 选定兼容的 Anthropic 协议 Provider"
		return plan, nil
	}

	prevSt := opts.PrevState
	redactedDoc, _, err := t.buildSettingsDoc(chosen, opts.Binding, &prevSt, true)
	if err != nil {
		return plan, err
	}
	if auth.ProtectedBySubscription {
		plan.Warnings = append(plan.Warnings, "当前处于显式覆盖模式：写入 settings.json.env 后会暂停个人 OAuth 路由，但不删 .credentials.json，随时可一键恢复官方订阅")
	}
	act := "update"
	if _, err := os.Stat(t.settingsPath()); os.IsNotExist(err) {
		act = "create"
	}
	plan.Action = "sync"
	plan.ProvidersToWrite = []string{chosen.ID}
	plan.DefaultProviderID = chosen.ID
	plan.DefaultModel = chosen.DefaultModel
	plan.Reason = fmt.Sprintf("将绑定 Provider %q 到 Claude Code（settings.json）", chosen.Name)
	plan.Files = []core.ProviderFileChange{{
		Path:        t.settingsPath(),
		Action:      act,
		Summary:     fmt.Sprintf("仅更新 env 中的 Anthropic 接入键（保留 hooks/plugins 与 .credentials.json）"),
		DiffPreview: truncatePreview(string(redactedDoc), 1600),
	}}
	return plan, nil
}

func (t *ClaudeTarget) ApplySync(_ context.Context, providers []core.ModelProvider, opts SyncOptions) (core.ProviderSyncResult, TargetSyncState, error) {
	caps := t.Capabilities()
	state := opts.PrevState
	auth := inspectClaudeAuth(t.homeDir)

	if auth.ProtectedBySubscription && !opts.AllowSubscriptionOverride {
		return core.ProviderSyncResult{
			Target:                  t.Name(),
			Label:                   caps.Label,
			Status:                  "skipped",
			ProtectedBySubscription: true,
			Message:                 "检测到 Claude Code 个人 OAuth 订阅，已自动跳过写入（保护个人订阅）",
		}, state, nil
	}

	chosen, ok, warnings := t.pickProvider(providers, opts.Binding)
	if !ok {
		return core.ProviderSyncResult{
			Target:   t.Name(),
			Label:    caps.Label,
			Status:   "skipped",
			Message:  "未为 Claude Code 选定兼容的 Anthropic 协议 Provider",
			Warnings: warnings,
		}, state, nil
	}

	docBytes, writtenKeys, err := t.buildSettingsDoc(chosen, opts.Binding, &state, false)
	if err != nil {
		return core.ProviderSyncResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}
	backupPath, err := backupTargetFiles(t.dataDir, t.Name(), []string{t.settingsPath()})
	if err != nil {
		return core.ProviderSyncResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}
	if err := writeFileAtomic(t.settingsPath(), docBytes, 0o600); err != nil {
		return core.ProviderSyncResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	state.ManagedProviderIDs = []string{chosen.ID}
	state.ManagedEnvKeys = writtenKeys
	state.ActiveProviderID = chosen.ID
	state.LastSyncedAt = now
	if backupPath != "" {
		state.LastBackupPath = backupPath
	}

	return core.ProviderSyncResult{
		Target:                  t.Name(),
		Label:                   caps.Label,
		Status:                  "synced",
		ProtectedBySubscription: auth.ProtectedBySubscription,
		Message:                 fmt.Sprintf("已将 Provider %q 同步至 Claude Code（settings.json）", chosen.Name),
		BackupPath:              backupPath,
		FilesWritten:            []string{t.settingsPath()},
		Warnings:                warnings,
		WrittenProviders:        []string{chosen.ID},
		SyncedAt:                now,
	}, state, nil
}

// RestoreOfficial removes only Anthropic override env keys from ~/.claude/settings.json,
// keeping hooks/plugins/other env vars and ~/.claude/.credentials.json untouched.
func (t *ClaudeTarget) RestoreOfficial(_ context.Context, state TargetSyncState) (core.ProviderRestoreResult, TargetSyncState, error) {
	caps := t.Capabilities()
	raw, err := os.ReadFile(t.settingsPath())
	if err != nil {
		if os.IsNotExist(err) {
			state.ActiveProviderID = ""
			state.ManagedProviderIDs = nil
			state.ManagedEnvKeys = nil
			return core.ProviderRestoreResult{
				Target:     t.Name(),
				Label:      caps.Label,
				Status:     "noop",
				Message:    "~/.claude/settings.json 不存在，Claude Code 已处于默认官方模式",
				RestoredAt: time.Now().UTC().Format(time.RFC3339),
			}, state, nil
		}
		return core.ProviderRestoreResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return core.ProviderRestoreResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}
	envMap, ok := doc["env"].(map[string]any)
	if !ok || len(envMap) == 0 {
		state.ActiveProviderID = ""
		state.ManagedProviderIDs = nil
		state.ManagedEnvKeys = nil
		return core.ProviderRestoreResult{
			Target:     t.Name(),
			Label:      caps.Label,
			Status:     "noop",
			Message:    "settings.json 中未检测到受管 API 覆盖键，已处于官方模式",
			RestoredAt: time.Now().UTC().Format(time.RFC3339),
		}, state, nil
	}

	keysToRemove := append([]string(nil), claudeManagedEnvKeys...)
	for _, k := range state.ManagedEnvKeys {
		if k != "CLAUDE_CODE_MAX_OUTPUT_TOKENS" {
			keysToRemove = append(keysToRemove, k)
		}
	}
	removedAny := false
	for _, k := range uniqueStrings(keysToRemove) {
		if _, exists := envMap[k]; exists {
			delete(envMap, k)
			removedAny = true
		}
	}
	if state.Extra[claudeExtraManagedMaxOut] == "1" {
		if state.Extra[claudeExtraHadPrevMaxOut] == "1" {
			envMap["CLAUDE_CODE_MAX_OUTPUT_TOKENS"] = state.Extra[claudeExtraPrevMaxOut]
			removedAny = true
		} else if _, exists := envMap["CLAUDE_CODE_MAX_OUTPUT_TOKENS"]; exists {
			delete(envMap, "CLAUDE_CODE_MAX_OUTPUT_TOKENS")
			removedAny = true
		}
		delete(state.Extra, claudeExtraManagedMaxOut)
		delete(state.Extra, claudeExtraHadPrevMaxOut)
		delete(state.Extra, claudeExtraPrevMaxOut)
	}
	if !removedAny {
		state.ActiveProviderID = ""
		state.ManagedProviderIDs = nil
		state.ManagedEnvKeys = nil
		return core.ProviderRestoreResult{
			Target:     t.Name(),
			Label:      caps.Label,
			Status:     "noop",
			Message:    "settings.json 中未发现需要清理的 Anthropic 覆盖项",
			RestoredAt: time.Now().UTC().Format(time.RFC3339),
		}, state, nil
	}
	if len(envMap) == 0 {
		delete(doc, "env")
	} else {
		doc["env"] = envMap
	}

	backupPath, _ := backupTargetFiles(t.dataDir, t.Name(), []string{t.settingsPath()})
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return core.ProviderRestoreResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}
	out = append(out, '\n')
	if err := writeFileAtomic(t.settingsPath(), out, 0o600); err != nil {
		return core.ProviderRestoreResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	state.ActiveProviderID = ""
	state.ManagedProviderIDs = nil
	state.ManagedEnvKeys = nil
	return core.ProviderRestoreResult{
		Target:     t.Name(),
		Label:      caps.Label,
		Status:     "restored",
		Message:    "已清除 settings.json 中的自定义 API 覆盖键，Claude Code 已恢复官方订阅/默认模式（hooks 与 .credentials.json 完整保留）",
		BackupPath: backupPath,
		Files:      []string{t.settingsPath()},
		RestoredAt: now,
	}, state, nil
}

// ImportLocal imports a custom provider from ~/.claude/settings.json env if configured.
func (t *ClaudeTarget) ImportLocal(_ context.Context) (ImportedTargetData, error) {
	raw, err := os.ReadFile(t.settingsPath())
	if err != nil {
		if os.IsNotExist(err) {
			return ImportedTargetData{}, nil
		}
		return ImportedTargetData{}, err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ImportedTargetData{}, nil
	}
	envMap, ok := doc["env"].(map[string]any)
	if !ok {
		return ImportedTargetData{}, nil
	}
	baseURL, _ := envMap["ANTHROPIC_BASE_URL"].(string)
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return ImportedTargetData{}, nil
	}
	authTok, _ := envMap["ANTHROPIC_AUTH_TOKEN"].(string)
	apiKey, _ := envMap["ANTHROPIC_API_KEY"].(string)
	authCfg := core.ProviderAuthConfig{Type: core.ProviderAuthTypeBearer}
	if strings.TrimSpace(authTok) != "" {
		authCfg.APIKey = strings.TrimSpace(authTok)
	} else if strings.TrimSpace(apiKey) != "" {
		authCfg.Type = core.ProviderAuthTypeXAPIKey
		authCfg.APIKey = strings.TrimSpace(apiKey)
	}
	model, _ := envMap["ANTHROPIC_MODEL"].(string)
	var models []core.ProviderModelSpec
	if strings.TrimSpace(model) != "" {
		models = append(models, core.ProviderModelSpec{ID: strings.TrimSpace(model)})
	}
	now := time.Now().UTC()
	p := core.ModelProvider{
		ID:           "claude-imported",
		Name:         "Claude Settings Provider",
		Protocol:     core.ProtocolAnthropicMessages,
		BaseURL:      baseURL,
		Auth:         authCfg,
		TrustTier:    core.ProviderTrustGeneral,
		Enabled:      true,
		Models:       models,
		DefaultModel: strings.TrimSpace(model),
		MeterMode:    core.ProviderMeterDirect,
		Source:       "imported:claude",
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	return ImportedTargetData{
		Providers: []core.ModelProvider{p},
		Binding: core.TargetBinding{
			Target:            t.Name(),
			Enabled:           false,
			ProviderIDs:       []string{p.ID},
			DefaultProviderID: p.ID,
			DefaultModel:      strings.TrimSpace(model),
		},
		Source: t.settingsPath(),
	}, nil
}

func readClaudeActiveModel(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	if envMap, ok := doc["env"].(map[string]any); ok {
		if m, ok := envMap["ANTHROPIC_MODEL"].(string); ok && strings.TrimSpace(m) != "" {
			return strings.TrimSpace(m)
		}
		if m, ok := envMap["ANTHROPIC_DEFAULT_SONNET_MODEL"].(string); ok && strings.TrimSpace(m) != "" {
			return strings.TrimSpace(m)
		}
	}
	return ""
}
