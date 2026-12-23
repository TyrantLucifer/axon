package providers

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"gopkg.in/yaml.v3"
)

// DSHTarget synchronizes managed providers losslessly into ~/.dsh/profiles/headless/cordis.patch.yml
// using yaml.v3 AST editing so comments and sibling Cordis plugins remain intact.
// Never writes plaintext API keys into YAML; writes apiKeyEnv backed by ~/.axon/providers.env.
type DSHTarget struct {
	homeDir  string
	dataDir  string
	resolver EndpointResolver
}

func NewDSHTarget(homeDir, dataDir string, resolver EndpointResolver) *DSHTarget {
	return &DSHTarget{homeDir: homeDir, dataDir: dataDir, resolver: resolver}
}

func (t *DSHTarget) Name() string { return "deepseek" }

func (t *DSHTarget) patchPath() string {
	return filepath.Join(t.homeDir, ".dsh", "profiles", "headless", "cordis.patch.yml")
}

func (t *DSHTarget) Capabilities() core.ProviderTargetCaps {
	return core.ProviderTargetCaps{
		Name:        "deepseek",
		Label:       "DeepSeek Harness (dsh)",
		Description: "无头 API-first 引擎 · AST 无损同步 cordis.patch.yml（保留注释与其他插件，凭据走 apiKeyEnv 不落盘明文）",
		ConfigPaths: []string{t.patchPath()},
		SupportedProtocols: []string{
			core.ProtocolAnthropicMessages,
			core.ProtocolOpenAIResponses,
			core.ProtocolOpenAICompletions,
		},
		Strategy:              core.TargetStrategyManagedReplace,
		SupportsMultiProvider: true,
		SupportsRestore:       false,
		DefaultSkipped:        false,
		SubscriptionOnly:      false,
	}
}

func (t *DSHTarget) Inspect(_ context.Context, managedIDs map[string]bool, state TargetSyncState, binding core.TargetBinding) core.ProviderTargetStatus {
	caps := t.Capabilities()
	localIDs, defProv, defModel := inspectDSHPatch(t.patchPath())
	var synced, unmanaged []string
	for _, id := range localIDs {
		if managedIDs[id] {
			synced = append(synced, id)
		} else {
			unmanaged = append(unmanaged, id)
		}
	}
	installed := detectBinaryInstalled("dsh")
	if !installed {
		if _, err := os.Stat(filepath.Join(t.homeDir, ".dsh")); err == nil {
			installed = true
		}
	}
	authState := core.TargetAuthUnconfigured
	authDetail := "未检测到 DSH headless provider 配置，可直接同步"
	if len(localIDs) > 0 {
		authState = core.TargetAuthAPIProvider
		authDetail = fmt.Sprintf("原生多 Provider 共存（当前 %d 个 Provider，凭据走 apiKeyEnv）", len(localIDs))
	}
	return core.ProviderTargetStatus{
		ProviderTargetCaps:      caps,
		Installed:               installed,
		AuthState:               authState,
		AuthDetail:              authDetail,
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

func (t *DSHTarget) renderPatchYAML(selected []core.ModelProvider, binding core.TargetBinding) ([]byte, error) {
	var doc yaml.Node
	raw, err := os.ReadFile(t.patchPath())
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("解析现有 %s 失败: %w", t.patchPath(), err)
		}
	}
	var seq *yaml.Node
	if doc.Kind == yaml.DocumentNode && len(doc.Content) > 0 && doc.Content[0].Kind == yaml.SequenceNode {
		seq = doc.Content[0]
	} else {
		seq = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{seq}}
	}

	providersMapNode := t.buildProvidersYAMLNode(selected, false)

	// Find or create the `id: llm-pi-ai` patch entry and replace only its `config.providers` node.
	llmEntry := findPatchEntryByID(seq, "llm-pi-ai")
	if llmEntry == nil {
		llmEntry = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setMapField(llmEntry, "id", scalarStrNode("llm-pi-ai"))
		cfgNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setMapField(cfgNode, "providers", providersMapNode)
		setMapField(llmEntry, "config", cfgNode)
		seq.Content = append([]*yaml.Node{llmEntry}, seq.Content...)
	} else {
		cfgNode := getMapField(llmEntry, "config")
		if cfgNode == nil || cfgNode.Kind != yaml.MappingNode {
			cfgNode = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			setMapField(llmEntry, "config", cfgNode)
		}
		setMapField(cfgNode, "providers", providersMapNode)
	}

	// Optionally update `id: agent-default-model` while keeping all other patch entries untouched.
	if binding.ApplyDefault && (binding.DefaultProviderID != "" || binding.DefaultModel != "") {
		defEntry := findPatchEntryByID(seq, "agent-default-model")
		if defEntry == nil {
			defEntry = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			setMapField(defEntry, "id", scalarStrNode("agent-default-model"))
			setMapField(defEntry, "config", &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"})
			seq.Content = append(seq.Content, defEntry)
		}
		cfgNode := getMapField(defEntry, "config")
		if cfgNode == nil || cfgNode.Kind != yaml.MappingNode {
			cfgNode = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			setMapField(defEntry, "config", cfgNode)
		}
		if binding.DefaultProviderID != "" {
			setMapField(cfgNode, "provider", scalarStrNode(binding.DefaultProviderID))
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
			setMapField(cfgNode, "model", scalarStrNode(defModel))
		}
		if strings.TrimSpace(binding.DefaultThinking) != "" {
			setMapField(cfgNode, "reasoningEffort", scalarStrNode(strings.TrimSpace(binding.DefaultThinking)))
		}
	}

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	_ = enc.Close()
	return buf.Bytes(), nil
}

func (t *DSHTarget) renderManagedPreviewYAML(selected []core.ModelProvider) (string, error) {
	wrapper := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	setMapField(wrapper, "providers", t.buildProvidersYAMLNode(selected, true))
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(wrapper); err != nil {
		return "", err
	}
	_ = enc.Close()
	return buf.String(), nil
}

func (t *DSHTarget) buildProvidersYAMLNode(selected []core.ModelProvider, redactSecrets bool) *yaml.Node {
	root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, p := range selected {
		ep := t.resolver.Resolve(p)
		pvNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setMapField(pvNode, "displayName", scalarStrNode(p.Name))
		if ep.APIKeyEnv != "" && ep.AuthType != core.ProviderAuthTypeNone {
			setMapField(pvNode, "apiKeyEnv", scalarStrNode(ep.APIKeyEnv))
		}
		if p.Protocol != "" {
			setMapField(pvNode, "api", scalarStrNode(p.Protocol))
		}
		setMapField(pvNode, "baseURL", scalarStrNode(ep.BaseURL))

		headersOut := ep.Headers
		if redactSecrets && len(headersOut) > 0 {
			headersOut = RedactHeaders(headersOut)
		}
		if len(headersOut) > 0 {
			hdrNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			hKeys := make([]string, 0, len(headersOut))
			for hk := range headersOut {
				hKeys = append(hKeys, hk)
			}
			sort.Strings(hKeys)
			for _, hk := range hKeys {
				setMapField(hdrNode, hk, scalarStrNode(headersOut[hk]))
			}
			setMapField(pvNode, "headers", hdrNode)
		}

		modelsSeq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, m := range p.Models {
			if strings.TrimSpace(m.ID) == "" {
				continue
			}
			mNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			setMapField(mNode, "id", scalarStrNode(m.ID))
			if m.Name != "" && m.Name != m.ID {
				setMapField(mNode, "name", scalarStrNode(m.Name))
			}
			if ctxWin := effectiveModelContextWindow(p, m); ctxWin > 0 {
				setMapField(mNode, "contextWindow", scalarIntNode(ctxWin))
			}
			if maxTok := effectiveModelMaxTokens(p, m); maxTok > 0 {
				setMapField(mNode, "maxTokens", scalarIntNode(maxTok))
			}
			effortMap := extractDSHEffortMap(m)
			if len(effortMap) > 0 {
				effNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
				for _, kv := range effortMap {
					setMapField(effNode, kv[0], scalarStrNode(kv[1]))
				}
				setMapField(mNode, "reasoningEfforts", effNode)
			}
			if len(m.Compat) > 0 {
				var cNode yaml.Node
				if err := cNode.Encode(m.Compat); err == nil {
					setMapField(mNode, "compat", &cNode)
				}
			}
			modelsSeq.Content = append(modelsSeq.Content, mNode)
		}
		setMapField(pvNode, "models", modelsSeq)
		setMapField(root, p.ID, pvNode)
	}
	return root
}

func extractDSHEffortMap(m core.ProviderModelSpec) [][2]string {
	var out [][2]string
	order := []string{"minimal", "low", "medium", "high", "xhigh", "max"}
	if len(m.ThinkingLevelMap) > 0 {
		seen := map[string]bool{}
		for _, cand := range order {
			if val, ok := m.ThinkingLevelMap[cand]; ok && val != nil {
				if s, ok := val.(string); ok && strings.TrimSpace(s) != "" {
					out = append(out, [2]string{cand, strings.TrimSpace(s)})
					seen[cand] = true
				}
			}
		}
		// Preserve any extra custom keys deterministically.
		var extra []string
		for k, val := range m.ThinkingLevelMap {
			if seen[k] || val == nil {
				continue
			}
			if s, ok := val.(string); ok && strings.TrimSpace(s) != "" {
				extra = append(extra, k)
			}
		}
		sort.Strings(extra)
		for _, k := range extra {
			out = append(out, [2]string{k, strings.TrimSpace(m.ThinkingLevelMap[k].(string))})
		}
		if len(out) > 0 {
			return out
		}
	}
	for _, lv := range m.ThinkingLevels {
		lv = strings.TrimSpace(lv)
		if lv != "" {
			out = append(out, [2]string{lv, lv})
		}
	}
	return out
}

func (t *DSHTarget) PlanSync(_ context.Context, providers []core.ModelProvider, opts SyncOptions) (core.ProviderSyncPlan, error) {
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
		plan.Reason = "没有可同步到 DeepSeek Harness (dsh) 的已启用兼容 Provider"
		return plan, nil
	}
	previewYAML, err := t.renderManagedPreviewYAML(selected)
	if err != nil {
		return plan, err
	}
	for _, p := range selected {
		plan.ProvidersToWrite = append(plan.ProvidersToWrite, p.ID)
	}
	act := "update"
	if _, err := os.Stat(t.patchPath()); os.IsNotExist(err) {
		act = "create"
	}
	plan.Files = append(plan.Files, core.ProviderFileChange{
		Path:        t.patchPath(),
		Action:      act,
		Summary:     fmt.Sprintf("AST 无损更新 llm-pi-ai（%d 个 Provider），保留其他 Cordis 插件与注释", len(selected)),
		DiffPreview: truncatePreview(previewYAML, 2000),
	})
	plan.Action = "sync"
	plan.Reason = fmt.Sprintf("将同步 %d 个 Provider 到 DeepSeek Harness (dsh)", len(selected))
	return plan, nil
}

func (t *DSHTarget) ApplySync(_ context.Context, providers []core.ModelProvider, opts SyncOptions) (core.ProviderSyncResult, TargetSyncState, error) {
	caps := t.Capabilities()
	state := opts.PrevState
	selected, warnings := selectCompatibleProviders(caps, providers, opts.Binding)
	if len(selected) == 0 && len(opts.PrevState.ManagedProviderIDs) == 0 {
		return core.ProviderSyncResult{
			Target:   t.Name(),
			Label:    caps.Label,
			Status:   "skipped",
			Message:  "没有可同步到 DeepSeek Harness (dsh) 的已启用兼容 Provider",
			Warnings: warnings,
		}, state, nil
	}
	rendered, err := t.renderPatchYAML(selected, opts.Binding)
	if err != nil {
		return core.ProviderSyncResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}
	backupPath, err := backupTargetFiles(t.dataDir, t.Name(), []string{t.patchPath()})
	if err != nil {
		return core.ProviderSyncResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
	}
	if err := writeFileAtomic(t.patchPath(), rendered, 0o600); err != nil {
		return core.ProviderSyncResult{Target: t.Name(), Label: caps.Label, Status: "failed", Message: err.Error()}, state, err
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
		Message:          fmt.Sprintf("已无损同步 %d 个 Provider 至 DSH（cordis.patch.yml）", len(ids)),
		BackupPath:       backupPath,
		FilesWritten:     []string{t.patchPath()},
		Warnings:         warnings,
		WrittenProviders: ids,
		SyncedAt:         now,
	}, state, nil
}

func (t *DSHTarget) RestoreOfficial(_ context.Context, state TargetSyncState) (core.ProviderRestoreResult, TargetSyncState, error) {
	return core.ProviderRestoreResult{
		Target:  t.Name(),
		Label:   t.Capabilities().Label,
		Status:  "unsupported",
		Message: "DeepSeek Harness (dsh) 为纯 API-first 引擎，无个人订阅模式",
	}, state, nil
}

// ImportLocal imports existing providers and default model from ~/.dsh/profiles/headless/cordis.patch.yml.
func (t *DSHTarget) ImportLocal(_ context.Context) (ImportedTargetData, error) {
	raw, err := os.ReadFile(t.patchPath())
	if err != nil {
		if os.IsNotExist(err) {
			return ImportedTargetData{}, nil
		}
		return ImportedTargetData{}, err
	}
	var entries []struct {
		ID     string `yaml:"id"`
		Config struct {
			Provider        string `yaml:"provider"`
			Model           string `yaml:"model"`
			ReasoningEffort string `yaml:"reasoningEffort"`
			Providers       map[string]struct {
				DisplayName string            `yaml:"displayName"`
				APIKeyEnv   string            `yaml:"apiKeyEnv"`
				API         string            `yaml:"api"`
				BaseURL     string            `yaml:"baseURL"`
				Headers     map[string]string `yaml:"headers"`
				Models      []struct {
					ID               string            `yaml:"id"`
					Name             string            `yaml:"name"`
					ContextWindow    int               `yaml:"contextWindow"`
					MaxTokens        int               `yaml:"maxTokens"`
					ReasoningEfforts map[string]string `yaml:"reasoningEfforts"`
					Compat           map[string]any    `yaml:"compat"`
				} `yaml:"models"`
			} `yaml:"providers"`
		} `yaml:"config"`
	}
	if err := yaml.Unmarshal(raw, &entries); err != nil {
		return ImportedTargetData{}, fmt.Errorf("解析 %s 失败: %w", t.patchPath(), err)
	}

	var out []core.ModelProvider
	var ids []string
	var defProv, defModel, defThink string
	now := time.Now().UTC()

	for _, ent := range entries {
		switch ent.ID {
		case "agent-default-model":
			defProv = NormalizeProviderID(ent.Config.Provider)
			defModel = strings.TrimSpace(ent.Config.Model)
			defThink = strings.TrimSpace(ent.Config.ReasoningEffort)
		case "llm-pi-ai":
			keys := make([]string, 0, len(ent.Config.Providers))
			for k := range ent.Config.Providers {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				pv := ent.Config.Providers[k]
				id := NormalizeProviderID(k)
				if err := ValidateProviderID(id); err != nil {
					continue
				}
				proto := NormalizeProtocol(pv.API)
				if proto == "" {
					proto = core.ProtocolAnthropicMessages
				}
				var models []core.ProviderModelSpec
				for _, m := range pv.Models {
					if strings.TrimSpace(m.ID) == "" {
						continue
					}
					var levels []string
					var levelMap map[string]any
					if len(m.ReasoningEfforts) > 0 {
						levelMap = make(map[string]any, len(m.ReasoningEfforts))
						for ek, ev := range m.ReasoningEfforts {
							if strings.TrimSpace(ev) != "" {
								levelMap[ek] = strings.TrimSpace(ev)
							}
						}
						for _, cand := range []string{"minimal", "low", "medium", "high", "xhigh", "max"} {
							if v := strings.TrimSpace(m.ReasoningEfforts[cand]); v != "" {
								levels = append(levels, cand)
							}
						}
					}
					models = append(models, core.ProviderModelSpec{
						ID:               m.ID,
						Name:             m.Name,
						ContextWindow:    m.ContextWindow,
						MaxTokens:        m.MaxTokens,
						Reasoning:        len(levelMap) > 0,
						ThinkingLevels:   levels,
						ThinkingLevelMap: levelMap,
						Compat:           m.Compat,
					})
				}
				authCfg := core.ProviderAuthConfig{
					Type:      core.ProviderAuthTypeBearer,
					APIKeyEnv: strings.TrimSpace(pv.APIKeyEnv),
				}
				name := strings.TrimSpace(pv.DisplayName)
				if name == "" {
					name = id
				}
				trust := core.ProviderTrustGeneral
				dm := ""
				if len(models) > 0 {
					dm = models[0].ID
				}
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
					DefaultModel: dm,
					MeterMode:    core.ProviderMeterDirect,
					Source:       "imported:deepseek",
					CreatedAt:    now,
					UpdatedAt:    now,
				})
				ids = append(ids, id)
			}
		}
	}

	return ImportedTargetData{
		Providers: out,
		Binding: core.TargetBinding{
			Target:            t.Name(),
			Enabled:           true,
			ProviderIDs:       ids,
			DefaultProviderID: defProv,
			DefaultModel:      defModel,
			DefaultThinking:   defThink,
			ApplyDefault:      defProv != "" || defModel != "",
		},
		Source: t.patchPath(),
	}, nil
}

func inspectDSHPatch(path string) (ids []string, defProv, defModel string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", ""
	}
	var entries []struct {
		ID     string `yaml:"id"`
		Config struct {
			Provider  string         `yaml:"provider"`
			Model     string         `yaml:"model"`
			Providers map[string]any `yaml:"providers"`
		} `yaml:"config"`
	}
	if yaml.Unmarshal(raw, &entries) != nil {
		return nil, "", ""
	}
	for _, ent := range entries {
		switch ent.ID {
		case "llm-pi-ai":
			for k := range ent.Config.Providers {
				ids = append(ids, k)
			}
		case "agent-default-model":
			defProv = strings.TrimSpace(ent.Config.Provider)
			defModel = strings.TrimSpace(ent.Config.Model)
		}
	}
	sort.Strings(ids)
	return ids, defProv, defModel
}

// --- YAML AST helpers ---

func scalarStrNode(v string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v}
}

func scalarIntNode(v int) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprintf("%d", v)}
}

func findPatchEntryByID(seq *yaml.Node, targetID string) *yaml.Node {
	if seq == nil || seq.Kind != yaml.SequenceNode {
		return nil
	}
	for _, item := range seq.Content {
		if item.Kind != yaml.MappingNode {
			continue
		}
		if idNode := getMapField(item, "id"); idNode != nil && idNode.Value == targetID {
			return item
		}
	}
	return nil
}

func getMapField(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func setMapField(m *yaml.Node, key string, val *yaml.Node) {
	if m == nil || m.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = val
			return
		}
	}
	m.Content = append(m.Content, scalarStrNode(key), val)
}
