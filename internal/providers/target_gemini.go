package providers

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

var geminiManagedEnvKeys = []string{
	"GEMINI_API_KEY",
	"GOOGLE_GEMINI_BASE_URL",
	"GEMINI_MODEL",
}

// GeminiTarget manages ~/.gemini/.env for Google Generative AI providers with strict
// personal Google OAuth protection and 1-click official restore.
type GeminiTarget struct {
	homeDir  string
	dataDir  string
	resolver EndpointResolver
}

func NewGeminiTarget(homeDir, dataDir string, resolver EndpointResolver) *GeminiTarget {
	return &GeminiTarget{homeDir: homeDir, dataDir: dataDir, resolver: resolver}
}

func (t *GeminiTarget) Name() string { return "gemini" }

func (t *GeminiTarget) envPath() string {
	return filepath.Join(t.homeDir, ".gemini", ".env")
}

func (t *GeminiTarget) settingsPath() string {
	return filepath.Join(t.homeDir, ".gemini", "settings.json")
}

func (t *GeminiTarget) Capabilities() core.ProviderTargetCaps {
	return core.ProviderTargetCaps{
		Name:        "gemini",
		Label:       "Gemini CLI",
		Description: "Google 官方命令行编程 Agent · 检测到 Google 个人 OAuth 时自动跳过，支持绑定 Gemini API Key 并一键恢复官方模式",
		ConfigPaths: []string{
			t.envPath(),
			t.settingsPath(),
		},
		SupportedProtocols: []string{
			core.ProtocolGoogleGenerativeAI,
		},
		Strategy:              core.TargetStrategySingleSlot,
		SupportsMultiProvider: false,
		SupportsRestore:       true,
		DefaultSkipped:        false,
		SubscriptionOnly:      false,
	}
}

func (t *GeminiTarget) Inspect(_ context.Context, _ map[string]bool, state TargetSyncState, binding core.TargetBinding) core.ProviderTargetStatus {
	caps := t.Capabilities()
	auth := inspectGeminiAuth(t.homeDir)
	installed := detectBinaryInstalled("gemini")
	if !installed {
		if _, err := os.Stat(filepath.Join(t.homeDir, ".gemini")); err == nil {
			installed = true
		}
	}
	envVals := readDotEnvMap(t.envPath())
	activeModel := strings.TrimSpace(envVals["GEMINI_MODEL"])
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

func (t *GeminiTarget) pickProvider(providers []core.ModelProvider, binding core.TargetBinding) (core.ModelProvider, bool, []string) {
	caps := t.Capabilities()
	selected, warnings := selectCompatibleProviders(caps, providers, binding)
	if len(selected) > 0 {
		return selected[0], true, warnings
	}
	return core.ModelProvider{}, false, warnings
}

func (t *GeminiTarget) buildEnvDoc(p core.ModelProvider, binding core.TargetBinding, redactSecrets bool) (string, []string, error) {
	ep := t.resolver.Resolve(p)
	updates := map[string]string{}
	var writtenKeys []string

	if ep.APIKey != "" {
		val := ep.APIKey
		if redactSecrets {
			val = MaskSecret(val)
		}
		updates["GEMINI_API_KEY"] = sanitizeDotEnvValue(val)
		writtenKeys = append(writtenKeys, "GEMINI_API_KEY")
	}
	if ep.BaseURL != "" && !strings.EqualFold(strings.TrimRight(ep.BaseURL, "/"), "https://generativelanguage.googleapis.com") {
		updates["GOOGLE_GEMINI_BASE_URL"] = sanitizeDotEnvValue(ep.BaseURL)
		writtenKeys = append(writtenKeys, "GOOGLE_GEMINI_BASE_URL")
	}

	activeModel := strings.TrimSpace(binding.DefaultModel)
	if activeModel == "" {
		activeModel = strings.TrimSpace(p.DefaultModel)
	}
	if activeModel == "" && len(p.Models) > 0 {
		activeModel = strings.TrimSpace(p.Models[0].ID)
	}
	if activeModel != "" {
		updates["GEMINI_MODEL"] = sanitizeDotEnvValue(activeModel)
		writtenKeys = append(writtenKeys, "GEMINI_MODEL")
	}

	if redactSecrets {
		var b strings.Builder
		for _, k := range geminiManagedEnvKeys {
			if v, ok := updates[k]; ok {
				fmt.Fprintf(&b, "%s=%s\n", k, v)
			}
		}
		return b.String(), writtenKeys, nil
	}

	existingLines := readDotEnvLines(t.envPath())
	managedSet := map[string]bool{}
	for _, k := range geminiManagedEnvKeys {
		managedSet[k] = true
	}

	var kept []string
	for _, line := range existingLines {
		if k, _, ok := parseDotEnvLine(line); ok && managedSet[k] {
			continue
		}
		kept = append(kept, line)
	}
	for _, k := range geminiManagedEnvKeys {
		if v, ok := updates[k]; ok {
			kept = append(kept, fmt.Sprintf("%s=%s", k, v))
		}
	}
	out := strings.TrimRight(strings.Join(kept, "\n"), "\n")
	if out != "" {
		out += "\n"
	}
	return out, writtenKeys, nil
}

func (t *GeminiTarget) PlanSync(_ context.Context, providers []core.ModelProvider, opts SyncOptions) (core.ProviderSyncPlan, error) {
	caps := t.Capabilities()
	auth := inspectGeminiAuth(t.homeDir)
	plan := core.ProviderSyncPlan{
		Target:                  t.Name(),
		Label:                   caps.Label,
		AuthState:               auth.AuthState,
		ProtectedBySubscription: auth.ProtectedBySubscription,
	}

	if auth.ProtectedBySubscription && !opts.AllowSubscriptionOverride {
		plan.Action = "skip"
		plan.Reason = "检测到 Gemini CLI 已登录 Google 个人 OAuth，已自动跳过写入（保护个人订阅认证）"
		return plan, nil
	}

	chosen, ok, warnings := t.pickProvider(providers, opts.Binding)
	plan.Warnings = warnings
	if !ok {
		plan.Action = "noop"
		plan.Reason = "未为 Gemini CLI 选定兼容的 Google Generative AI 协议 Provider"
		return plan, nil
	}

	preview, _, err := t.buildEnvDoc(chosen, opts.Binding, true)
	if err != nil {
		return plan, err
	}
	if auth.ProtectedBySubscription {
		plan.Warnings = append(plan.Warnings, "当前处于显式覆盖模式：写入 ~/.gemini/.env 不会删除 oauth_creds.json，随时可一键恢复官方模式")
	}
	act := "update"
	if _, err := os.Stat(t.envPath()); os.IsNotExist(err) {
		act = "create"
	}
	plan.Action = "sync"
	plan.ProvidersToWrite = []string{chosen.ID}
	plan.DefaultProviderID = chosen.ID
	plan.DefaultModel = chosen.DefaultModel
	plan.Reason = fmt.Sprintf("将绑定 Provider %q 到 Gemini CLI（~/.gemini/.env）", chosen.Name)
	plan.Files = []core.ProviderFileChange{{
		Path:        t.envPath(),
		Action:      act,
		Summary:     "仅更新 GEMINI_API_KEY / GOOGLE_GEMINI_BASE_URL / GEMINI_MODEL（保留其他环境变量与 OAuth 凭据）",
		DiffPreview: truncatePreview(preview, 1200),
	}}
	return plan, nil
}

func (t *GeminiTarget) ApplySync(_ context.Context, providers []core.ModelProvider, opts SyncOptions) (core.ProviderSyncResult, TargetSyncState, error) {
	caps := t.Capabilities()
	state := opts.PrevState
	auth := inspectGeminiAuth(t.homeDir)

	if auth.ProtectedBySubscription && !opts.AllowSubscriptionOverride {
		return core.ProviderSyncResult{
			Target:                  t.Name(),
			Label:                   caps.Label,
			Status:                  "skipped",
			ProtectedBySubscription: true,
			Message:                 "检测到 Gemini CLI Google 个人 OAuth，已自动跳过写入",
		}, state, nil
	}

	chosen, ok, warnings := t.pickProvider(providers, opts.Binding)
	if !ok {
		return core.ProviderSyncResult{
			Target:   t.Name(),
			Label:    caps.Label,
			Status:   "skipped",
			Message:  "未为 Gemini CLI 选定兼容的 Google Generative AI 协议 Provider",
			Warnings: warnings,
		}, state, nil
	}

	rendered, writtenKeys, err := t.buildEnvDoc(chosen, opts.Binding, false)
	if err != nil {
		return core.ProviderSyncResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}
	backupPath, err := backupTargetFiles(t.dataDir, t.Name(), []string{t.envPath()})
	if err != nil {
		return core.ProviderSyncResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}
	if err := writeFileAtomic(t.envPath(), []byte(rendered), 0o600); err != nil {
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
		Message:                 fmt.Sprintf("已将 Provider %q 同步至 Gemini CLI（~/.gemini/.env）", chosen.Name),
		BackupPath:              backupPath,
		FilesWritten:            []string{t.envPath()},
		Warnings:                warnings,
		WrittenProviders:        []string{chosen.ID},
		SyncedAt:                now,
	}, state, nil
}

func (t *GeminiTarget) RestoreOfficial(_ context.Context, state TargetSyncState) (core.ProviderRestoreResult, TargetSyncState, error) {
	caps := t.Capabilities()
	raw, err := os.ReadFile(t.envPath())
	if err != nil {
		if os.IsNotExist(err) {
			state.ActiveProviderID = ""
			state.ManagedProviderIDs = nil
			state.ManagedEnvKeys = nil
			return core.ProviderRestoreResult{
				Target:     t.Name(),
				Label:      caps.Label,
				Status:     "noop",
				Message:    "~/.gemini/.env 不存在，Gemini CLI 已处于默认官方模式",
				RestoredAt: time.Now().UTC().Format(time.RFC3339),
			}, state, nil
		}
		return core.ProviderRestoreResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}

	managedSet := map[string]bool{}
	for _, k := range geminiManagedEnvKeys {
		managedSet[k] = true
	}
	for _, k := range state.ManagedEnvKeys {
		managedSet[k] = true
	}

	var kept []string
	removedAny := false
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	for sc.Scan() {
		line := sc.Text()
		if k, _, ok := parseDotEnvLine(line); ok && managedSet[k] {
			removedAny = true
			continue
		}
		kept = append(kept, line)
	}
	if !removedAny {
		state.ActiveProviderID = ""
		state.ManagedProviderIDs = nil
		state.ManagedEnvKeys = nil
		return core.ProviderRestoreResult{
			Target:     t.Name(),
			Label:      caps.Label,
			Status:     "noop",
			Message:    "~/.gemini/.env 中未检测到受管 Gemini API 覆盖键，已处于官方模式",
			RestoredAt: time.Now().UTC().Format(time.RFC3339),
		}, state, nil
	}

	backupPath, _ := backupTargetFiles(t.dataDir, t.Name(), []string{t.envPath()})
	out := strings.TrimRight(strings.Join(kept, "\n"), "\n")
	if out != "" {
		out += "\n"
	}
	if err := writeFileAtomic(t.envPath(), []byte(out), 0o600); err != nil {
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
		Message:    "已移除 ~/.gemini/.env 中的受管 API 覆盖键，Gemini CLI 已恢复官方模式（保留其他环境变量与 OAuth 凭据）",
		BackupPath: backupPath,
		Files:      []string{t.envPath()},
		RestoredAt: now,
	}, state, nil
}

// ImportLocal imports a Gemini API provider from ~/.gemini/.env when GEMINI_API_KEY is configured.
func (t *GeminiTarget) ImportLocal(_ context.Context) (ImportedTargetData, error) {
	envVals := readDotEnvMap(t.envPath())
	apiKey := strings.TrimSpace(envVals["GEMINI_API_KEY"])
	baseURL := strings.TrimRight(strings.TrimSpace(envVals["GOOGLE_GEMINI_BASE_URL"]), "/")
	if apiKey == "" && baseURL == "" {
		return ImportedTargetData{}, nil
	}
	if baseURL == "" {
		baseURL = "https://generativelanguage.googleapis.com"
	}
	model := strings.TrimSpace(envVals["GEMINI_MODEL"])
	var models []core.ProviderModelSpec
	if model != "" {
		models = append(models, core.ProviderModelSpec{ID: model, ContextWindow: 1000000})
	}
	now := time.Now().UTC()
	p := core.ModelProvider{
		ID:       "gemini-imported",
		Name:     "Gemini CLI Provider",
		Protocol: core.ProtocolGoogleGenerativeAI,
		BaseURL:  baseURL,
		Auth: core.ProviderAuthConfig{
			Type:      core.ProviderAuthTypeBearer,
			APIKey:    apiKey,
			APIKeyEnv: "GEMINI_API_KEY",
		},
		TrustTier:    core.ProviderTrustGeneral,
		Enabled:      true,
		Models:       models,
		DefaultModel: model,
		MeterMode:    core.ProviderMeterDirect,
		Source:       "imported:gemini",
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
			DefaultModel:      model,
		},
		Source: t.envPath(),
	}, nil
}

func readDotEnvLines(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var lines []string
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines
}

func readDotEnvMap(path string) map[string]string {
	out := map[string]string{}
	for _, line := range readDotEnvLines(path) {
		if k, v, ok := parseDotEnvLine(line); ok {
			out[k] = v
		}
	}
	return out
}

func parseDotEnvLine(line string) (string, string, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", "", false
	}
	trimmed = strings.TrimPrefix(trimmed, "export ")
	idx := strings.IndexByte(trimmed, '=')
	if idx <= 0 {
		return "", "", false
	}
	k := strings.TrimSpace(trimmed[:idx])
	v := strings.TrimSpace(trimmed[idx+1:])
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		v = v[1 : len(v)-1]
	}
	return k, v, k != ""
}

func sanitizeDotEnvValue(v string) string {
	v = strings.ReplaceAll(v, "\r", "")
	v = strings.ReplaceAll(v, "\n", "")
	return strings.TrimSpace(v)
}
