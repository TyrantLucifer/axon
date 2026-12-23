package providers

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

const (
	codexExtraManagedCtxWin = "managed_context_window"
	codexExtraHadPrevCtxWin = "had_prev_context_window"
	codexExtraPrevCtxWin    = "prev_context_window"
)

// CodexTarget manages [model_providers.<id>] in ~/.codex/config.toml with strict manual-only
// default skip and zero modification to ~/.codex/auth.json (protecting ChatGPT Plus/Pro OAuth).
type CodexTarget struct {
	homeDir  string
	dataDir  string
	resolver EndpointResolver
}

func NewCodexTarget(homeDir, dataDir string, resolver EndpointResolver) *CodexTarget {
	return &CodexTarget{homeDir: homeDir, dataDir: dataDir, resolver: resolver}
}

func (t *CodexTarget) Name() string { return "codex" }

func (t *CodexTarget) configPath() string {
	return filepath.Join(t.homeDir, ".codex", "config.toml")
}

func (t *CodexTarget) Capabilities() core.ProviderTargetCaps {
	return core.ProviderTargetCaps{
		Name:        "codex",
		Label:       "Codex CLI",
		Description: "OpenAI 官方编程 Agent · 默认跳过批量同步以保护 ChatGPT 个人订阅，仅支持手动操作并永不改动 auth.json",
		ConfigPaths: []string{t.configPath()},
		SupportedProtocols: []string{
			core.ProtocolOpenAIResponses,
			core.ProtocolOpenAICompletions,
		},
		Strategy:              core.TargetStrategyManualOnly,
		SupportsMultiProvider: true,
		SupportsRestore:       true,
		DefaultSkipped:        true,
		SubscriptionOnly:      false,
	}
}

func (t *CodexTarget) Inspect(_ context.Context, managedIDs map[string]bool, state TargetSyncState, binding core.TargetBinding) core.ProviderTargetStatus {
	caps := t.Capabilities()
	auth := inspectCodexAuth(t.homeDir)
	topProvider, topModel := readCodexTopLevelKeys(t.configPath())
	localIDs := readCodexProviderIDs(t.configPath())
	var synced, unmanaged []string
	for _, id := range localIDs {
		if managedIDs[id] {
			synced = append(synced, id)
		} else {
			unmanaged = append(unmanaged, id)
		}
	}
	installed := detectBinaryInstalled("codex")
	if !installed {
		if _, err := os.Stat(filepath.Join(t.homeDir, ".codex")); err == nil {
			installed = true
		}
	}
	return core.ProviderTargetStatus{
		ProviderTargetCaps:      caps,
		Installed:               installed,
		AuthState:               auth.AuthState,
		AuthDetail:              auth.AuthDetail,
		ProtectedBySubscription: auth.ProtectedBySubscription,
		SyncedProviderIDs:       synced,
		LocalProviderIDs:        localIDs,
		UnmanagedProviderIDs:    unmanaged,
		ActiveProviderID:        topProvider,
		ActiveModel:             topModel,
		HasBackup:               hasTargetBackup(t.dataDir, t.Name()),
		LastSyncedAt:            state.LastSyncedAt,
		Binding:                 binding,
	}
}

func (t *CodexTarget) PlanSync(_ context.Context, providers []core.ModelProvider, opts SyncOptions) (core.ProviderSyncPlan, error) {
	caps := t.Capabilities()
	auth := inspectCodexAuth(t.homeDir)
	plan := core.ProviderSyncPlan{
		Target:                  t.Name(),
		Label:                   caps.Label,
		AuthState:               auth.AuthState,
		ProtectedBySubscription: auth.ProtectedBySubscription,
	}

	// Codex is strictly skipped during bulk sync; requires deliberate manual action by user.
	if opts.BulkSync {
		plan.Action = "skip"
		plan.Reason = "Codex 默认跳过批量同步（保护个人 ChatGPT 订阅），如需配置请在 Codex 卡片中手动操作"
		return plan, nil
	}
	if auth.ProtectedBySubscription && !opts.AllowSubscriptionOverride {
		plan.Action = "blocked"
		plan.Reason = "检测到 Codex 已登录个人 ChatGPT OAuth 订阅，需要显式确认后才允许手动修改 config.toml（不会改动 auth.json）"
		return plan, nil
	}

	selected, warnings := selectCompatibleProviders(caps, providers, opts.Binding)
	plan.Warnings = warnings
	if len(selected) == 0 {
		plan.Action = "noop"
		plan.Reason = "没有为 Codex 选择兼容的 OpenAI Responses/Completions Provider"
		return plan, nil
	}
	redactedToml := t.renderManagedPreviewToml(selected, opts.Binding)
	for _, p := range selected {
		plan.ProvidersToWrite = append(plan.ProvidersToWrite, p.ID)
	}
	plan.DefaultProviderID = opts.Binding.DefaultProviderID
	plan.DefaultModel = opts.Binding.DefaultModel
	if opts.Binding.ApplyDefault && auth.ProtectedBySubscription {
		plan.Warnings = append(plan.Warnings, "开启「切换默认 Provider」会修改 config.toml 顶层 model_provider（不触碰 auth.json），随时可一键恢复官方订阅")
	}
	act := "update"
	if _, err := os.Stat(t.configPath()); os.IsNotExist(err) {
		act = "create"
	}
	plan.Action = "sync"
	plan.Reason = fmt.Sprintf("手动同步 %d 个 Provider 到 Codex config.toml（绝不修改 auth.json）", len(selected))
	plan.Files = []core.ProviderFileChange{{
		Path:        t.configPath(),
		Action:      act,
		Summary:     "仅段级更新 [model_providers.<id>]（完整保留 projects / hooks / mcp_servers 与 auth.json）",
		DiffPreview: truncatePreview(redactedToml, 1800),
	}}
	return plan, nil
}

func (t *CodexTarget) ApplySync(_ context.Context, providers []core.ModelProvider, opts SyncOptions) (core.ProviderSyncResult, TargetSyncState, error) {
	caps := t.Capabilities()
	state := opts.PrevState
	auth := inspectCodexAuth(t.homeDir)

	if opts.BulkSync {
		return core.ProviderSyncResult{
			Target:                  t.Name(),
			Label:                   caps.Label,
			Status:                  "skipped",
			ProtectedBySubscription: auth.ProtectedBySubscription,
			Message:                 "Codex 默认跳过批量同步，需在 Codex 卡片中手动操作",
		}, state, nil
	}
	if auth.ProtectedBySubscription && !opts.AllowSubscriptionOverride {
		return core.ProviderSyncResult{
			Target:                  t.Name(),
			Label:                   caps.Label,
			Status:                  "blocked",
			ProtectedBySubscription: true,
			Message:                 "检测到 ChatGPT 个人订阅，需显式确认后方可手动同步 Codex config.toml",
		}, state, nil
	}

	selected, warnings := selectCompatibleProviders(caps, providers, opts.Binding)
	if len(selected) == 0 {
		return core.ProviderSyncResult{
			Target:   t.Name(),
			Label:    caps.Label,
			Status:   "skipped",
			Message:  "没有为 Codex 选择兼容的 OpenAI 协议 Provider",
			Warnings: warnings,
		}, state, nil
	}

	// Record original top-level defaults once before switching default so RestoreOfficial can revert cleanly.
	if opts.Binding.ApplyDefault && state.PrevDefaultModel == "" {
		prevProv, prevModel := readCodexTopLevelKeys(t.configPath())
		state.PrevModelProvider = prevProv
		state.PrevDefaultModel = prevModel
	}

	rendered, err := t.renderConfigToml(selected, opts.Binding, &state, false)
	if err != nil {
		return core.ProviderSyncResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}
	backupPath, err := backupTargetFiles(t.dataDir, t.Name(), []string{t.configPath()})
	if err != nil {
		return core.ProviderSyncResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}
	if err := writeFileAtomic(t.configPath(), []byte(rendered), 0o600); err != nil {
		return core.ProviderSyncResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	ids := make([]string, 0, len(selected))
	for _, p := range selected {
		ids = append(ids, p.ID)
	}
	state.ManagedProviderIDs = ids
	if opts.Binding.ApplyDefault && opts.Binding.DefaultProviderID != "" {
		state.ActiveProviderID = opts.Binding.DefaultProviderID
	}
	state.LastSyncedAt = now
	if backupPath != "" {
		state.LastBackupPath = backupPath
	}

	return core.ProviderSyncResult{
		Target:                  t.Name(),
		Label:                   caps.Label,
		Status:                  "synced",
		ProtectedBySubscription: auth.ProtectedBySubscription,
		Message:                 fmt.Sprintf("已手动同步 %d 个 Provider 到 Codex config.toml（auth.json 未受影响）", len(ids)),
		BackupPath:              backupPath,
		FilesWritten:            []string{t.configPath()},
		Warnings:                warnings,
		WrittenProviders:        ids,
		SyncedAt:                now,
	}, state, nil
}

func (t *CodexTarget) RestoreOfficial(_ context.Context, state TargetSyncState) (core.ProviderRestoreResult, TargetSyncState, error) {
	caps := t.Capabilities()
	raw, err := os.ReadFile(t.configPath())
	if err != nil {
		if os.IsNotExist(err) {
			state.ActiveProviderID = ""
			state.ManagedProviderIDs = nil
			return core.ProviderRestoreResult{
				Target:     t.Name(),
				Label:      caps.Label,
				Status:     "noop",
				Message:    "~/.codex/config.toml 不存在，Codex 已处于默认官方模式",
				RestoredAt: time.Now().UTC().Format(time.RFC3339),
			}, state, nil
		}
		return core.ProviderRestoreResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}
	content := string(raw)
	// Remove top-level model_provider override and restore previous model/context window if managed by Axon.
	updated := removeCodexTopLevelKey(content, "model_provider")
	if state.Extra[codexExtraManagedCtxWin] == "1" {
		if state.Extra[codexExtraHadPrevCtxWin] == "1" && strings.TrimSpace(state.Extra[codexExtraPrevCtxWin]) != "" {
			updated = upsertCodexTopLevelRaw(updated, "model_context_window", strings.TrimSpace(state.Extra[codexExtraPrevCtxWin]))
		} else {
			updated = removeCodexTopLevelKey(updated, "model_context_window")
		}
		delete(state.Extra, codexExtraManagedCtxWin)
		delete(state.Extra, codexExtraHadPrevCtxWin)
		delete(state.Extra, codexExtraPrevCtxWin)
	}
	if state.PrevDefaultModel != "" {
		updated = upsertCodexTopLevelKey(updated, "model", state.PrevDefaultModel)
	}
	for _, id := range state.ManagedProviderIDs {
		updated = stripCodexProviderSection(updated, id)
	}
	updated = strings.TrimRight(updated, "\n") + "\n"
	if updated == content {
		state.ActiveProviderID = ""
		state.ManagedProviderIDs = nil
		return core.ProviderRestoreResult{
			Target:     t.Name(),
			Label:      caps.Label,
			Status:     "noop",
			Message:    "Codex config.toml 中无受管覆盖项，已处于官方订阅模式",
			RestoredAt: time.Now().UTC().Format(time.RFC3339),
		}, state, nil
	}
	backupPath, _ := backupTargetFiles(t.dataDir, t.Name(), []string{t.configPath()})
	if err := writeFileAtomic(t.configPath(), []byte(updated), 0o600); err != nil {
		return core.ProviderRestoreResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	state.ActiveProviderID = ""
	state.ManagedProviderIDs = nil
	state.PrevDefaultModel = ""
	state.PrevModelProvider = ""
	return core.ProviderRestoreResult{
		Target:     t.Name(),
		Label:      caps.Label,
		Status:     "restored",
		Message:    "已移除 Codex config.toml 中的受管 model_provider 覆盖，恢复官方 ChatGPT 订阅（auth.json 与项目/hooks 配置完整保留）",
		BackupPath: backupPath,
		Files:      []string{t.configPath()},
		RestoredAt: now,
	}, state, nil
}

func (t *CodexTarget) renderConfigToml(selected []core.ModelProvider, binding core.TargetBinding, state *TargetSyncState, redactSecrets bool) (string, error) {
	existing := ""
	if raw, err := os.ReadFile(t.configPath()); err == nil {
		existing = string(raw)
	}
	// Strip previously Axon-managed sections and any sections we are about to write.
	var prevManaged []string
	if state != nil {
		prevManaged = state.ManagedProviderIDs
	}
	toStrip := append([]string(nil), prevManaged...)
	for _, p := range selected {
		toStrip = append(toStrip, p.ID)
	}
	content := existing
	for _, id := range uniqueStrings(toStrip) {
		content = stripCodexProviderSection(content, id)
	}

	if binding.ApplyDefault && binding.DefaultProviderID != "" {
		content = upsertCodexTopLevelKey(content, "model_provider", binding.DefaultProviderID)
		defModel := strings.TrimSpace(binding.DefaultModel)
		var defProvider core.ModelProvider
		for _, p := range selected {
			if p.ID == binding.DefaultProviderID {
				defProvider = p
				if defModel == "" {
					if p.DefaultModel != "" {
						defModel = p.DefaultModel
					} else if len(p.Models) > 0 {
						defModel = p.Models[0].ID
					}
				}
				break
			}
		}
		if defModel != "" {
			content = upsertCodexTopLevelKey(content, "model", defModel)
		}
		var chosenSpec core.ProviderModelSpec
		for _, ms := range defProvider.Models {
			if strings.TrimSpace(ms.ID) == defModel {
				chosenSpec = ms
				break
			}
		}
		prevManagedCtx := state != nil && state.Extra[codexExtraManagedCtxWin] == "1"
		if ctxWin := effectiveModelContextWindow(defProvider, chosenSpec); ctxWin > 0 {
			if !redactSecrets && state != nil && !prevManagedCtx {
				if state.Extra == nil {
					state.Extra = map[string]string{}
				}
				if origRaw, ok := readCodexTopLevelRawKey(existing, "model_context_window"); ok {
					state.Extra[codexExtraHadPrevCtxWin] = "1"
					state.Extra[codexExtraPrevCtxWin] = origRaw
				} else {
					state.Extra[codexExtraHadPrevCtxWin] = "0"
					delete(state.Extra, codexExtraPrevCtxWin)
				}
				state.Extra[codexExtraManagedCtxWin] = "1"
			}
			content = upsertCodexTopLevelIntKey(content, "model_context_window", ctxWin)
		} else if prevManagedCtx {
			if state.Extra[codexExtraHadPrevCtxWin] == "1" && strings.TrimSpace(state.Extra[codexExtraPrevCtxWin]) != "" {
				content = upsertCodexTopLevelRaw(content, "model_context_window", strings.TrimSpace(state.Extra[codexExtraPrevCtxWin]))
			} else {
				content = removeCodexTopLevelKey(content, "model_context_window")
			}
			if !redactSecrets && state != nil {
				delete(state.Extra, codexExtraManagedCtxWin)
				delete(state.Extra, codexExtraHadPrevCtxWin)
				delete(state.Extra, codexExtraPrevCtxWin)
			}
		}
	}

	var b strings.Builder
	trimmed := strings.TrimRight(content, "\n")
	if trimmed != "" {
		b.WriteString(trimmed)
		b.WriteString("\n\n")
	}
	for i, p := range selected {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(t.formatProviderBlock(p, redactSecrets))
	}
	return b.String(), nil
}

func (t *CodexTarget) renderManagedPreviewToml(selected []core.ModelProvider, binding core.TargetBinding) string {
	var b strings.Builder
	if binding.ApplyDefault && binding.DefaultProviderID != "" {
		fmt.Fprintf(&b, "model_provider = %s\n", strconv.Quote(binding.DefaultProviderID))
		defModel := strings.TrimSpace(binding.DefaultModel)
		var defProvider core.ModelProvider
		for _, p := range selected {
			if p.ID == binding.DefaultProviderID {
				defProvider = p
				if defModel == "" {
					if p.DefaultModel != "" {
						defModel = p.DefaultModel
					} else if len(p.Models) > 0 {
						defModel = p.Models[0].ID
					}
				}
				break
			}
		}
		if defModel != "" {
			fmt.Fprintf(&b, "model = %s\n", strconv.Quote(defModel))
		}
		var chosenSpec core.ProviderModelSpec
		for _, ms := range defProvider.Models {
			if strings.TrimSpace(ms.ID) == defModel {
				chosenSpec = ms
				break
			}
		}
		if ctxWin := effectiveModelContextWindow(defProvider, chosenSpec); ctxWin > 0 {
			fmt.Fprintf(&b, "model_context_window = %d\n", ctxWin)
		}
		b.WriteString("\n")
	}
	for i, p := range selected {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(t.formatProviderBlock(p, true))
	}
	return b.String()
}

func (t *CodexTarget) formatProviderBlock(p core.ModelProvider, redactSecrets bool) string {
	ep := t.resolver.Resolve(p)
	key := p.ID
	if strings.ContainsAny(key, ". ") {
		key = strconv.Quote(key)
	}
	wireAPI := "responses"
	if p.Protocol == core.ProtocolOpenAICompletions {
		wireAPI = "chat"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[model_providers.%s]\n", key)
	fmt.Fprintf(&b, "name = %s\n", strconv.Quote(p.Name))
	fmt.Fprintf(&b, "base_url = %s\n", strconv.Quote(ep.BaseURL))
	fmt.Fprintf(&b, "wire_api = %s\n", strconv.Quote(wireAPI))
	fmt.Fprintf(&b, "requires_openai_auth = false\n")
	if ep.APIKey != "" {
		val := ep.APIKey
		if redactSecrets {
			val = MaskSecret(val)
		}
		fmt.Fprintf(&b, "experimental_bearer_token = %s\n", strconv.Quote(val))
	} else if ep.APIKeyEnv != "" {
		fmt.Fprintf(&b, "env_key = %s\n", strconv.Quote(ep.APIKeyEnv))
	}
	headersOut := ep.Headers
	if redactSecrets && len(headersOut) > 0 {
		headersOut = RedactHeaders(headersOut)
	}
	if len(headersOut) > 0 {
		hKeys := make([]string, 0, len(headersOut))
		for k := range headersOut {
			hKeys = append(hKeys, k)
		}
		sort.Strings(hKeys)
		var pairs []string
		for _, k := range hKeys {
			pairs = append(pairs, fmt.Sprintf("%s = %s", strconv.Quote(k), strconv.Quote(headersOut[k])))
		}
		fmt.Fprintf(&b, "http_headers = { %s }\n", strings.Join(pairs, ", "))
	}
	return b.String()
}

// --- Surgical Codex TOML helpers ---

// stripTomlInlineComment strips trailing `# ...` comments outside quoted strings.
func stripTomlInlineComment(line string) string {
	inDouble := false
	inSingle := false
	escaped := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && inDouble {
			escaped = true
			continue
		}
		if c == '"' && !inSingle {
			inDouble = !inDouble
		} else if c == '\'' && !inDouble {
			inSingle = !inSingle
		} else if c == '#' && !inDouble && !inSingle {
			return strings.TrimSpace(line[:i])
		}
	}
	return strings.TrimSpace(line)
}

func parseCodexProviderHeader(line string) (string, bool) {
	trimmed := stripTomlInlineComment(line)
	if !strings.HasPrefix(trimmed, "[model_providers.") || !strings.HasSuffix(trimmed, "]") {
		return "", false
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(trimmed, "[model_providers."), "]")
	inner = strings.TrimSpace(inner)
	// Sub-tables like [model_providers.foo.http_headers] belong to provider "foo".
	if dot := strings.Index(inner, "."); dot > 0 && !strings.HasPrefix(inner, `"`) {
		inner = inner[:dot]
	}
	return strings.Trim(inner, `"'`), true
}

func readCodexProviderIDs(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var ids []string
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	for sc.Scan() {
		if id, ok := parseCodexProviderHeader(sc.Text()); ok && id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func readCodexTopLevelKeys(path string) (modelProvider, model string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", ""
	}
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			break
		}
		idx := strings.Index(line, "=")
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.Trim(strings.TrimSpace(line[idx+1:]), `"'`)
		switch k {
		case "model_provider":
			modelProvider = v
		case "model":
			model = v
		}
	}
	return modelProvider, model
}

func readCodexTopLevelRawKey(content, key string) (string, bool) {
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			break
		}
		cleaned := stripTomlInlineComment(line)
		idx := strings.Index(cleaned, "=")
		if idx <= 0 {
			continue
		}
		if strings.TrimSpace(cleaned[:idx]) == key {
			return strings.TrimSpace(cleaned[idx+1:]), true
		}
	}
	return "", false
}

func stripCodexProviderSection(content, targetID string) string {
	lines := strings.Split(content, "\n")
	var kept []string
	skipping := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			if id, ok := parseCodexProviderHeader(trimmed); ok && id == targetID {
				skipping = true
				continue
			}
			skipping = false
		}
		if !skipping {
			kept = append(kept, line)
		}
	}
	return strings.TrimRight(strings.Join(kept, "\n"), "\n")
}

func removeCodexTopLevelKey(content, key string) string {
	lines := strings.Split(content, "\n")
	var out []string
	inTop := true
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			inTop = false
		}
		if inTop && !strings.HasPrefix(trimmed, "#") {
			if idx := strings.Index(trimmed, "="); idx > 0 && strings.TrimSpace(trimmed[:idx]) == key {
				continue
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func upsertCodexTopLevelKey(content, key, value string) string {
	return upsertCodexTopLevelRaw(content, key, strconv.Quote(value))
}

func upsertCodexTopLevelIntKey(content, key string, value int) string {
	return upsertCodexTopLevelRaw(content, key, strconv.Itoa(value))
}

func upsertCodexTopLevelRaw(content, key, rawVal string) string {
	lines := strings.Split(content, "\n")
	newLine := fmt.Sprintf("%s = %s", key, rawVal)
	inTop := true
	replaced := false
	firstSectionIdx := -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			if firstSectionIdx < 0 {
				firstSectionIdx = i
			}
			inTop = false
		}
		if inTop && !strings.HasPrefix(trimmed, "#") {
			if idx := strings.Index(trimmed, "="); idx > 0 && strings.TrimSpace(trimmed[:idx]) == key {
				lines[i] = newLine
				replaced = true
				break
			}
		}
	}
	if replaced {
		return strings.Join(lines, "\n")
	}
	if firstSectionIdx < 0 {
		if strings.TrimSpace(content) == "" {
			return newLine + "\n"
		}
		return strings.TrimRight(content, "\n") + "\n" + newLine + "\n"
	}
	out := make([]string, 0, len(lines)+1)
	out = append(out, lines[:firstSectionIdx]...)
	out = append(out, newLine)
	out = append(out, lines[firstSectionIdx:]...)
	return strings.Join(out, "\n")
}
