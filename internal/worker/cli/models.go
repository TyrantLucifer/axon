package cli

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/TyrantLucifer/axon/internal/core"
	"gopkg.in/yaml.v3"
)

var (
	codexCatalogMu   sync.Mutex
	codexBestVersion string
	codexBestModels  []core.ModelOption
)

// parseSimpleSemver parses "0.177.4" -> [0, 177, 4] for monotonic cache comparisons.
func parseSimpleSemver(v string) [3]int {
	var out [3]int
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if idx := strings.IndexAny(v, "-+"); idx >= 0 {
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	for i := 0; i < len(parts) && i < 3; i++ {
		out[i], _ = strconv.Atoi(parts[i])
	}
	return out
}

func semverGreaterOrEqual(a, b string) bool {
	if b == "" {
		return true
	}
	pa, pb := parseSimpleSemver(a), parseSimpleSemver(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return true
}

func mergeModelOptions(primary, secondary []core.ModelOption) []core.ModelOption {
	seen := make(map[string]bool, len(primary)+len(secondary))
	out := make([]core.ModelOption, 0, len(primary)+len(secondary))
	for _, m := range primary {
		if m.ID == "" || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		out = append(out, m)
	}
	for _, m := range secondary {
		if m.ID == "" || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		out = append(out, m)
	}
	return out
}

func discoverCodexCatalog() core.WorkerModelCatalog {
	home, _ := os.UserHomeDir()
	cat := core.WorkerModelCatalog{
		ThinkingLevels: []string{"low", "medium", "high", "xhigh", "max", "ultra"},
	}

	// Read defaults from ~/.codex/config.toml
	if f, err := os.Open(filepath.Join(home, ".codex", "config.toml")); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if strings.HasPrefix(line, "[") {
				break
			}
			if k, v, ok := parseSimpleTomlKV(line); ok {
				switch k {
				case "model":
					cat.DefaultModel = v
				case "model_reasoning_effort":
					cat.DefaultThinking = v
				}
			}
		}
		_ = f.Close()
	}

	// Read real available models & per-model reasoning levels from ~/.codex/models_cache.json
	var fileClientVersion string
	var fileModels []core.ModelOption
	if raw, err := os.ReadFile(filepath.Join(home, ".codex", "models_cache.json")); err == nil {
		var cache struct {
			ClientVersion string `json:"client_version"`
			Models        []struct {
				Slug                    string `json:"slug"`
				DisplayName             string `json:"display_name"`
				SupportedReasoningLevel []any  `json:"supported_reasoning_levels"`
			} `json:"models"`
		}
		if json.Unmarshal(raw, &cache) == nil {
			fileClientVersion = strings.TrimSpace(cache.ClientVersion)
			for _, m := range cache.Models {
				if m.Slug == "" {
					continue
				}
				label := m.DisplayName
				if label == "" {
					label = m.Slug
				}
				var levels []string
				for _, lv := range m.SupportedReasoningLevel {
					switch x := lv.(type) {
					case string:
						if x != "" {
							levels = append(levels, x)
						}
					case map[string]any:
						if e, ok := x["effort"].(string); ok && e != "" {
							levels = append(levels, e)
						}
					}
				}
				fileModels = append(fileModels, core.ModelOption{
					ID:             m.Slug,
					Label:          label,
					Provider:       "openai",
					ThinkingLevels: levels,
				})
			}
		}
	}

	// Guard against older background `codex app-server` processes clobbering ~/.codex/models_cache.json
	// with an older client_version.
	codexCatalogMu.Lock()
	if len(fileModels) > 0 {
		if semverGreaterOrEqual(fileClientVersion, codexBestVersion) {
			codexBestVersion = fileClientVersion
			codexBestModels = mergeModelOptions(fileModels, codexBestModels)
		} else {
			codexBestModels = mergeModelOptions(codexBestModels, fileModels)
		}
	}
	merged := append([]core.ModelOption(nil), codexBestModels...)
	codexCatalogMu.Unlock()

	fallbackModels := []core.ModelOption{
		{ID: "gpt-5.4", Label: "GPT-5.4", Provider: "openai", ThinkingLevels: cat.ThinkingLevels},
		{ID: "gpt-5.4-mini", Label: "GPT-5.4 Mini", Provider: "openai", ThinkingLevels: cat.ThinkingLevels},
		{ID: "o3", Label: "o3", Provider: "openai", ThinkingLevels: cat.ThinkingLevels},
		{ID: "o4-mini", Label: "o4-mini", Provider: "openai", ThinkingLevels: cat.ThinkingLevels},
	}
	if len(merged) == 0 {
		cat.Models = fallbackModels
	} else {
		cat.Models = merged
	}
	return cat
}

func discoverPiCatalog() core.WorkerModelCatalog {
	home, _ := os.UserHomeDir()
	cat := core.WorkerModelCatalog{
		ThinkingLevels: []string{"off", "low", "medium", "high", "max"},
	}

	// Read default model & thinking level from ~/.pi/agent/settings.json
	if raw, err := os.ReadFile(filepath.Join(home, ".pi", "agent", "settings.json")); err == nil {
		var settings struct {
			DefaultProvider      string `json:"defaultProvider"`
			DefaultModel         string `json:"defaultModel"`
			DefaultThinkingLevel string `json:"defaultThinkingLevel"`
		}
		if json.Unmarshal(raw, &settings) == nil {
			if settings.DefaultProvider != "" && settings.DefaultModel != "" {
				cat.DefaultModel = settings.DefaultProvider + "/" + settings.DefaultModel
			} else if settings.DefaultModel != "" {
				cat.DefaultModel = settings.DefaultModel
			}
			cat.DefaultThinking = settings.DefaultThinkingLevel
		}
	}

	// Read real configured providers & models from ~/.pi/agent/models.json
	if raw, err := os.ReadFile(filepath.Join(home, ".pi", "agent", "models.json")); err == nil {
		var cfg struct {
			Providers map[string]struct {
				Name   string `json:"name"`
				Models []struct {
					ID               string         `json:"id"`
					Reasoning        bool           `json:"reasoning"`
					ThinkingLevelMap map[string]any `json:"thinkingLevelMap"`
					Name             string         `json:"name"`
				} `json:"models"`
			} `json:"providers"`
		}
		if json.Unmarshal(raw, &cfg) == nil {
			for provKey, prov := range cfg.Providers {
				for _, m := range prov.Models {
					if m.ID == "" {
						continue
					}
					fullID := provKey + "/" + m.ID
					label := m.Name
					if label == "" {
						label = m.ID
					}
					var levels []string
					if len(m.ThinkingLevelMap) > 0 {
						levels = append(levels, "off")
						for _, candidate := range []string{"minimal", "low", "medium", "high", "xhigh", "max"} {
							if val, ok := m.ThinkingLevelMap[candidate]; ok && val != nil {
								levels = append(levels, candidate)
							}
						}
					} else if m.Reasoning {
						levels = []string{"off", "low", "medium", "high", "max"}
					}
					cat.Models = append(cat.Models, core.ModelOption{
						ID:             fullID,
						Label:          label,
						Provider:       prov.Name,
						ThinkingLevels: levels,
					})
				}
			}
		}
	}

	if len(cat.Models) == 0 {
		cat.Models = []core.ModelOption{
			{ID: "anthropic/claude-sonnet-4-5", Label: "Claude Sonnet 4.5", Provider: "Anthropic", ThinkingLevels: []string{"off", "low", "medium", "high", "max"}},
			{ID: "deepseek/deepseek-chat", Label: "DeepSeek Chat", Provider: "DeepSeek", ThinkingLevels: []string{"off", "low", "high", "max"}},
			{ID: "openai/gpt-5.4", Label: "GPT-5.4", Provider: "OpenAI", ThinkingLevels: []string{"off", "low", "medium", "high"}},
		}
	}
	return cat
}

func discoverGeminiCatalog() core.WorkerModelCatalog {
	cat := core.WorkerModelCatalog{
		DefaultModel: "gemini-2.5-pro",
		Models: []core.ModelOption{
			{ID: "gemini-2.5-pro", Label: "Gemini 2.5 Pro", Provider: "google"},
			{ID: "gemini-2.5-flash", Label: "Gemini 2.5 Flash", Provider: "google"},
			{ID: "gemini-2.5-flash-lite", Label: "Gemini 2.5 Flash Lite", Provider: "google"},
		},
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return cat
	}
	if raw, err := os.ReadFile(filepath.Join(home, ".gemini", "settings.json")); err == nil && len(raw) > 0 {
		var settings map[string]any
		if json.Unmarshal(raw, &settings) == nil {
			configuredModel := ""
			switch mv := settings["model"].(type) {
			case string:
				configuredModel = strings.TrimSpace(mv)
			case map[string]any:
				if name, ok := mv["name"].(string); ok {
					configuredModel = strings.TrimSpace(name)
				}
			}
			if configuredModel != "" {
				cat.DefaultModel = configuredModel
				found := false
				for _, m := range cat.Models {
					if m.ID == configuredModel {
						found = true
						break
					}
				}
				if !found {
					cat.Models = append([]core.ModelOption{{
						ID:       configuredModel,
						Label:    configuredModel,
						Provider: "google",
					}}, cat.Models...)
				}
			}
		}
	}
	return cat
}

func discoverAgyCatalog() core.WorkerModelCatalog {
	efforts := []string{"low", "medium", "high"}
	return core.WorkerModelCatalog{
		DefaultModel:    "gemini-2.5-pro",
		DefaultThinking: "high",
		ThinkingLevels:  efforts,
		Models: []core.ModelOption{
			{ID: "gemini-2.5-pro", Label: "Gemini 2.5 Pro", Provider: "google", ThinkingLevels: efforts},
			{ID: "gemini-2.5-flash", Label: "Gemini 2.5 Flash", Provider: "google", ThinkingLevels: efforts},
			{ID: "claude-sonnet-4-5", Label: "Claude Sonnet 4.5", Provider: "anthropic", ThinkingLevels: efforts},
			{ID: "claude-opus-4-5", Label: "Claude Opus 4.5", Provider: "anthropic", ThinkingLevels: efforts},
		},
	}
}

func discoverDSHCatalog() core.WorkerModelCatalog {
	home, _ := os.UserHomeDir()
	cat := core.WorkerModelCatalog{
		ThinkingLevels: []string{"low", "high", "max"},
	}

	if home != "" {
		patchPath := filepath.Join(home, ".dsh", "profiles", "headless", "cordis.patch.yml")
		if raw, err := os.ReadFile(patchPath); err == nil && len(raw) > 0 {
			var entries []struct {
				ID     string `yaml:"id"`
				Config struct {
					Model           string `yaml:"model"`
					ReasoningEffort string `yaml:"reasoningEffort"`
					Providers       map[string]struct {
						DisplayName string `yaml:"displayName"`
						Models      []struct {
							ID               string            `yaml:"id"`
							Name             string            `yaml:"name"`
							ReasoningEfforts map[string]string `yaml:"reasoningEfforts"`
						} `yaml:"models"`
					} `yaml:"providers"`
				} `yaml:"config"`
			}
			if yaml.Unmarshal(raw, &entries) == nil {
				for _, ent := range entries {
					switch ent.ID {
					case "agent-default-model":
						if m := strings.TrimSpace(ent.Config.Model); m != "" {
							cat.DefaultModel = m
						}
						if eff := strings.TrimSpace(ent.Config.ReasoningEffort); eff != "" {
							cat.DefaultThinking = eff
						}
					case "llm-pi-ai":
						keys := make([]string, 0, len(ent.Config.Providers))
						for k := range ent.Config.Providers {
							keys = append(keys, k)
						}
						sort.Strings(keys)
						for _, k := range keys {
							pv := ent.Config.Providers[k]
							provLabel := strings.TrimSpace(pv.DisplayName)
							if provLabel == "" {
								provLabel = k
							}
							for _, m := range pv.Models {
								id := strings.TrimSpace(m.ID)
								if id == "" {
									continue
								}
								label := strings.TrimSpace(m.Name)
								if label == "" {
									label = id
								}
								var levels []string
								for _, cand := range []string{"low", "medium", "high", "xhigh", "max"} {
									if strings.TrimSpace(m.ReasoningEfforts[cand]) != "" {
										levels = append(levels, cand)
									}
								}
								cat.Models = append(cat.Models, core.ModelOption{
									ID:             id,
									Label:          label,
									Provider:       provLabel,
									ThinkingLevels: levels,
								})
							}
						}
					}
				}
			}
		}
	}

	if len(cat.Models) == 0 {
		cat.DefaultModel = "deepseek-chat"
		cat.Models = []core.ModelOption{
			{ID: "deepseek-chat", Label: "DeepSeek Chat", Provider: "DeepSeek", ThinkingLevels: []string{"low", "high", "max"}},
			{ID: "deepseek-reasoner", Label: "DeepSeek Reasoner", Provider: "DeepSeek", ThinkingLevels: []string{"low", "high", "max"}},
		}
	}
	return cat
}

func discoverClaudeCatalog() core.WorkerModelCatalog {
	efforts := []string{"low", "medium", "high", "max"}
	stock := core.WorkerModelCatalog{
		DefaultModel:    "sonnet",
		DefaultThinking: "high",
		ThinkingLevels:  efforts,
		Models: []core.ModelOption{
			{ID: "opus", Label: "Claude Opus", Provider: "anthropic", ThinkingLevels: efforts},
			{ID: "sonnet", Label: "Claude Sonnet", Provider: "anthropic", ThinkingLevels: efforts},
			{ID: "haiku", Label: "Claude Haiku", Provider: "anthropic", ThinkingLevels: []string{"low", "medium", "high"}},
		},
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return stock
	}
	rawSettings, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil || len(rawSettings) == 0 {
		return stock
	}
	var settings struct {
		Env map[string]string `json:"env"`
	}
	if json.Unmarshal(rawSettings, &settings) != nil || len(settings.Env) == 0 {
		return stock
	}
	baseURL := strings.TrimRight(strings.TrimSpace(settings.Env["ANTHROPIC_BASE_URL"]), "/")
	activeModel := strings.TrimSpace(settings.Env["ANTHROPIC_MODEL"])
	if baseURL == "" && activeModel == "" {
		return stock
	}

	cat := core.WorkerModelCatalog{
		DefaultModel:    activeModel,
		DefaultThinking: "high",
		ThinkingLevels:  efforts,
	}
	seen := map[string]bool{}
	addModel := func(id, label, prov string, levels []string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		if label == "" {
			label = id
		}
		if len(levels) == 0 {
			levels = efforts
		}
		cat.Models = append(cat.Models, core.ModelOption{
			ID:             id,
			Label:          label,
			Provider:       prov,
			ThinkingLevels: levels,
		})
	}

	// If managed providers.json has a provider matching ANTHROPIC_BASE_URL, expose all its models.
	if baseURL != "" {
		if rawProv, err := os.ReadFile(filepath.Join(home, ".axon", "providers.json")); err == nil && len(rawProv) > 0 {
			var reg struct {
				Providers []struct {
					ID      string `json:"id"`
					Name    string `json:"name"`
					BaseURL string `json:"base_url"`
					Models  []struct {
						ID             string   `json:"id"`
						Name           string   `json:"name"`
						ThinkingLevels []string `json:"thinking_levels"`
					} `json:"models"`
				} `json:"providers"`
			}
			if json.Unmarshal(rawProv, &reg) == nil {
				for _, p := range reg.Providers {
					if strings.EqualFold(strings.TrimRight(strings.TrimSpace(p.BaseURL), "/"), baseURL) {
						provLabel := strings.TrimSpace(p.Name)
						if provLabel == "" {
							provLabel = p.ID
						}
						for _, m := range p.Models {
							addModel(m.ID, m.Name, provLabel, m.ThinkingLevels)
						}
					}
				}
			}
		}
	}

	// Ensure activeModel and tier overrides from settings.json are always selectable.
	for _, key := range []string{"ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL"} {
		if m := strings.TrimSpace(settings.Env[key]); m != "" {
			addModel(m, m, "custom", efforts)
		}
	}

	if cat.DefaultModel == "" && len(cat.Models) > 0 {
		cat.DefaultModel = cat.Models[0].ID
	}
	if len(cat.Models) == 0 {
		return stock
	}
	return cat
}

func parseSimpleTomlKV(line string) (string, string, bool) {
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}
	parts := strings.SplitN(line, "=", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	k := strings.TrimSpace(parts[0])
	v := strings.TrimSpace(parts[1])
	v = strings.Trim(v, `"'`)
	return k, v, k != "" && v != ""
}
