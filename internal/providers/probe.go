package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

const probeTimeout = 10 * time.Second

// ProbeProvider executes a strictly on-demand connectivity check and optional /models discovery.
// There is intentionally NO background polling loop.
func ProbeProvider(ctx context.Context, p core.ModelProvider, resolver EndpointResolver, client *http.Client) core.ProviderProbeResult {
	now := time.Now().UTC()
	res := core.ProviderProbeResult{
		ProviderID: p.ID,
		CheckedAt:  now.Format(time.RFC3339),
	}
	ep := resolver.Resolve(p)
	if err := validateProviderBaseURL(ep.BaseURL); err != nil {
		res.Error = err.Error()
		return res
	}

	probeURL := buildModelsProbeURL(ep.BaseURL, p.Protocol)
	res.Endpoint = probeURL

	if client == nil {
		client = &http.Client{Timeout: probeTimeout}
	}
	reqCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, probeURL, nil)
	if err != nil {
		res.Error = fmt.Sprintf("构造探测请求失败: %v", err)
		return res
	}
	req.Header.Set("Accept", "application/json")
	if p.Protocol == core.ProtocolAnthropicMessages {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	for k, v := range ep.Headers {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}
	if ep.APIKey != "" {
		if ep.AuthType == core.ProviderAuthTypeXAPIKey {
			req.Header.Set("x-api-key", ep.APIKey)
		} else {
			req.Header.Set("Authorization", "Bearer "+ep.APIKey)
		}
	}

	start := time.Now()
	resp, err := client.Do(req)
	res.LatencyMs = time.Since(start).Milliseconds()
	if err != nil {
		res.Error = fmt.Sprintf("连接失败: %v", err)
		return res
	}
	defer resp.Body.Close()

	res.StatusCode = resp.StatusCode
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 10*1024*1024))

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		res.OK = true
		specs := parseDiscoveredModelSpecs(body)
		res.DiscoveredSpecs = specs
		if len(specs) > 0 {
			ids := make([]string, 0, len(specs))
			withCtx := 0
			for _, sp := range specs {
				ids = append(ids, sp.ID)
				if sp.ContextWindow > 0 {
					withCtx++
				}
			}
			res.DiscoveredModels = ids
			if withCtx > 0 {
				res.Message = fmt.Sprintf("连接正常（HTTP %d · %dms），发现 %d 个可用模型（%d 个含上下文长度）", resp.StatusCode, res.LatencyMs, len(specs), withCtx)
			} else {
				res.Message = fmt.Sprintf("连接正常（HTTP %d · %dms），发现 %d 个可用模型（网关未返回上下文长度，可手动指定）", resp.StatusCode, res.LatencyMs, len(specs))
			}
		} else {
			res.Message = fmt.Sprintf("连接正常（HTTP %d · %dms）", resp.StatusCode, res.LatencyMs)
		}
		return res
	}

	// Many enterprise gateways disable GET /v1/models (returning 404/405) while accepting POST /v1/messages.
	// Surface clear status distinction between auth failures (401/403) and endpoint-not-implemented (404/405).
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		res.Error = fmt.Sprintf("认证失败（HTTP %d）：请检查 API Key / 凭据文件与自定义 Headers", resp.StatusCode)
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		res.OK = true
		res.Message = fmt.Sprintf("网关可达（HTTP %d · %dms），该端点未开放 /models 列表接口，请手动维护模型列表", resp.StatusCode, res.LatencyMs)
	default:
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > 180 {
			snippet = snippet[:180] + "..."
		}
		res.Error = fmt.Sprintf("探测返回 HTTP %d: %s", resp.StatusCode, snippet)
	}
	return res
}

func validateProviderBaseURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("base_url 不能为空")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("base_url 格式无效: %w", err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("base_url 必须以 http:// 或 https:// 开头")
	}
	if strings.TrimSpace(u.Host) == "" {
		return fmt.Errorf("base_url 缺少有效主机名")
	}
	return nil
}

func buildModelsProbeURL(baseURL, protocol string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(base, "/v1") || strings.HasSuffix(base, "/v1beta") {
		return base + "/models"
	}
	if protocol == core.ProtocolGoogleGenerativeAI {
		return base + "/v1beta/models"
	}
	return base + "/v1/models"
}

func parseDiscoveredModelIDs(body []byte) []string {
	specs := parseDiscoveredModelSpecs(body)
	if len(specs) == 0 {
		return nil
	}
	ids := make([]string, 0, len(specs))
	for _, s := range specs {
		ids = append(ids, s.ID)
	}
	return ids
}

func parseDiscoveredModelSpecs(body []byte) []core.ProviderModelSpec {
	var envelope struct {
		Data   []map[string]any `json:"data"`
		Models []map[string]any `json:"models"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return nil
	}
	rawItems := make([]map[string]any, 0, len(envelope.Data)+len(envelope.Models))
	rawItems = append(rawItems, envelope.Data...)
	rawItems = append(rawItems, envelope.Models...)

	seen := map[string]bool{}
	specs := make([]core.ProviderModelSpec, 0, len(rawItems))
	for _, item := range rawItems {
		id := probeStr(item, "id")
		if id == "" {
			id = strings.TrimPrefix(probeStr(item, "name"), "models/")
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true

		name := probeStr(item, "display_name", "displayName", "name")
		name = strings.TrimPrefix(name, "models/")
		if name == id {
			name = ""
		}

		ctxWin := probeInt(item, "context_length", "context_window", "contextWindow", "max_context_length", "max_model_len", "input_token_limit", "inputTokenLimit")
		if ctxWin <= 0 {
			if tp, ok := item["top_provider"].(map[string]any); ok {
				ctxWin = probeInt(tp, "context_length", "context_window")
			}
		}
		if ctxWin <= 0 {
			if lim, ok := item["limits"].(map[string]any); ok {
				ctxWin = probeInt(lim, "context_window", "context_length", "context", "max_input_tokens")
			}
		}

		maxOut := probeInt(item, "max_output_tokens", "maxOutputTokens", "output_token_limit", "outputTokenLimit", "max_completion_tokens", "max_tokens", "maxTokens")
		if maxOut <= 0 {
			if tp, ok := item["top_provider"].(map[string]any); ok {
				maxOut = probeInt(tp, "max_completion_tokens", "max_output_tokens", "max_tokens")
			}
		}
		if maxOut <= 0 {
			if lim, ok := item["limits"].(map[string]any); ok {
				maxOut = probeInt(lim, "max_output_tokens", "max_tokens", "output")
			}
		}

		levels := probeStrSlice(item, "supported_reasoning_levels", "reasoning_levels", "thinking_levels")
		reasoning := len(levels) > 0
		if !reasoning {
			if b, ok := item["reasoning"].(bool); ok && b {
				reasoning = true
			}
		}

		apiProto := ""
		if rawProto := probeStr(item, "protocol", "api"); rawProto != "" {
			switch strings.ToLower(rawProto) {
			case core.ProtocolAnthropicMessages, core.ProtocolOpenAIResponses, core.ProtocolOpenAICompletions, core.ProtocolGoogleGenerativeAI:
				apiProto = strings.ToLower(rawProto)
			}
		}

		specs = append(specs, core.ProviderModelSpec{
			ID:             id,
			Name:           name,
			API:            apiProto,
			ContextWindow:  ctxWin,
			MaxTokens:      maxOut,
			Reasoning:      reasoning,
			ThinkingLevels: levels,
			MetaSource:     "api",
		})
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].ID < specs[j].ID })
	if len(specs) > 5000 {
		specs = specs[:5000]
	}
	return specs
}

func probeStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok {
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		}
	}
	return ""
}

func probeInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch n := v.(type) {
		case float64:
			if n > 0 {
				return int(n)
			}
		case int:
			if n > 0 {
				return n
			}
		case int64:
			if n > 0 {
				return int(n)
			}
		case json.Number:
			if parsed, err := n.Int64(); err == nil && parsed > 0 {
				return int(parsed)
			}
		}
	}
	return 0
}

func probeStrSlice(m map[string]any, keys ...string) []string {
	for _, k := range keys {
		raw, ok := m[k].([]any)
		if !ok || len(raw) == 0 {
			continue
		}
		seen := map[string]bool{}
		var out []string
		for _, el := range raw {
			if s, ok := el.(string); ok {
				s = strings.TrimSpace(s)
				if s != "" && !seen[s] {
					seen[s] = true
					out = append(out, s)
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}
