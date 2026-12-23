package providers

import "github.com/TyrantLucifer/axon/internal/core"

// BuiltinPresets returns clean, standard starter templates for mainstream LLM protocols & providers.
// Any custom enterprise gateways already configured on the host (e.g. in Pi or Claude settings) are
// discovered automatically via ImportFromLocal rather than hardcoded here.
func BuiltinPresets() []core.ProviderPresetTemplate {
	return []core.ProviderPresetTemplate{
		{
			ID:          "openai",
			Name:        "OpenAI",
			Description: "OpenAI 官方 Responses API（按量付费 API Key，不影响个人 ChatGPT 订阅）",
			Protocol:    core.ProtocolOpenAIResponses,
			BaseURL:     "https://api.openai.com/v1",
			TrustTier:   core.ProviderTrustGeneral,
			AuthType:    core.ProviderAuthTypeBearer,
			DefaultEnv:  "OPENAI_API_KEY",
			SampleModels: []core.ProviderModelSpec{
				{ID: "gpt-5.4", Name: "GPT-5.4", ContextWindow: 272000, Reasoning: true},
				{ID: "gpt-5.4-mini", Name: "GPT-5.4 Mini", ContextWindow: 272000, Reasoning: true},
			},
		},
		{
			ID:          "anthropic",
			Name:        "Anthropic",
			Description: "Anthropic 官方 Messages API（按量付费 API Key，不影响 Claude 个人订阅）",
			Protocol:    core.ProtocolAnthropicMessages,
			BaseURL:     "https://api.anthropic.com",
			TrustTier:   core.ProviderTrustGeneral,
			AuthType:    core.ProviderAuthTypeXAPIKey,
			DefaultEnv:  "ANTHROPIC_API_KEY",
			SampleModels: []core.ProviderModelSpec{
				{ID: "claude-sonnet-4-5", Name: "Claude Sonnet 4.5", ContextWindow: 200000, MaxTokens: 64000, Reasoning: true},
				{ID: "claude-opus-4-5", Name: "Claude Opus 4.5", ContextWindow: 200000, MaxTokens: 64000, Reasoning: true},
			},
		},
		{
			ID:          "deepseek",
			Name:        "DeepSeek",
			Description: "DeepSeek 官方 Anthropic 兼容端点（直接支持 Pi / DeepSeek Harness / Claude Code）",
			Protocol:    core.ProtocolAnthropicMessages,
			BaseURL:     "https://api.deepseek.com/anthropic",
			TrustTier:   core.ProviderTrustGeneral,
			AuthType:    core.ProviderAuthTypeBearer,
			DefaultEnv:  "DEEPSEEK_API_KEY",
			SampleModels: []core.ProviderModelSpec{
				{ID: "deepseek-chat", Name: "DeepSeek Chat", ContextWindow: 128000, MaxTokens: 8192},
				{ID: "deepseek-reasoner", Name: "DeepSeek Reasoner", ContextWindow: 128000, MaxTokens: 65536, Reasoning: true},
			},
		},
		{
			ID:          "gemini",
			Name:        "Google Gemini",
			Description: "Google Generative AI 官方 API（按量付费 API Key，不影响 Gemini CLI 个人 OAuth 登录）",
			Protocol:    core.ProtocolGoogleGenerativeAI,
			BaseURL:     "https://generativelanguage.googleapis.com",
			TrustTier:   core.ProviderTrustGeneral,
			AuthType:    core.ProviderAuthTypeBearer,
			DefaultEnv:  "GEMINI_API_KEY",
			SampleModels: []core.ProviderModelSpec{
				{ID: "gemini-2.5-pro", Name: "Gemini 2.5 Pro", ContextWindow: 1000000, Reasoning: true},
				{ID: "gemini-2.5-flash", Name: "Gemini 2.5 Flash", ContextWindow: 1000000, Reasoning: true},
			},
		},
		{
			ID:          "openrouter",
			Name:        "OpenRouter",
			Description: "OpenAI 兼容多模型聚合路由",
			Protocol:    core.ProtocolOpenAICompletions,
			BaseURL:     "https://openrouter.ai/api/v1",
			TrustTier:   core.ProviderTrustGeneral,
			AuthType:    core.ProviderAuthTypeBearer,
			DefaultEnv:  "OPENROUTER_API_KEY",
		},
		{
			ID:          "custom",
			Name:        "自定义兼容端点",
			Description: "任意 OpenAI / Anthropic / Gemini 协议的企业内部网关或自建服务",
			Protocol:    core.ProtocolAnthropicMessages,
			BaseURL:     "https://",
			TrustTier:   core.ProviderTrustGeneral,
			AuthType:    core.ProviderAuthTypeBearer,
		},
	}
}
