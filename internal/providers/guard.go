package providers

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
)

type authInspection struct {
	AuthState               string
	AuthDetail              string
	ProtectedBySubscription bool
	OAuthKeys               map[string]bool
}

func detectBinaryInstalled(binary string) bool {
	if _, err := exec.LookPath(binary); err == nil {
		return true
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		return false
	}
	for _, dir := range []string{
		filepath.Join(home, ".local", "bin"),
		"/usr/local/bin",
	} {
		if st, err := os.Stat(filepath.Join(dir, binary)); err == nil && !st.IsDir() {
			return true
		}
	}
	return false
}

func inspectClaudeAuth(homeDir string) authInspection {
	hasOAuth := false
	oauthReason := ""

	// 1. Check ~/.claude/.credentials.json for Claude Pro/Max OAuth credentials.
	if raw, err := os.ReadFile(filepath.Join(homeDir, ".claude", ".credentials.json")); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		var creds map[string]any
		if json.Unmarshal(raw, &creds) == nil {
			if oauthObj, ok := creds["claudeAiOauth"].(map[string]any); ok && len(oauthObj) > 0 {
				hasOAuth = true
				oauthReason = "检测到 ~/.claude/.credentials.json 中的 Claude 个人订阅 OAuth 凭据"
			} else if tok, ok := creds["accessToken"].(string); ok && strings.TrimSpace(tok) != "" {
				hasOAuth = true
				oauthReason = "检测到 ~/.claude/.credentials.json 中的个人登录令牌"
			}
		}
	}

	// 2. Check ~/.claude.json for oauthAccount login metadata.
	if !hasOAuth {
		if raw, err := os.ReadFile(filepath.Join(homeDir, ".claude.json")); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			var doc map[string]any
			if json.Unmarshal(raw, &doc) == nil {
				if acct, ok := doc["oauthAccount"].(map[string]any); ok && len(acct) > 0 {
					hasOAuth = true
					oauthReason = "检测到 ~/.claude.json 中的 Claude 个人订阅账号（oauthAccount）"
				}
			}
		}
	}

	// 3. Check ~/.claude/settings.json for active custom API env overrides.
	hasCustomAPI := false
	customBaseURL := ""
	if raw, err := os.ReadFile(filepath.Join(homeDir, ".claude", "settings.json")); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		var doc map[string]any
		if json.Unmarshal(raw, &doc) == nil {
			if envMap, ok := doc["env"].(map[string]any); ok {
				if u, ok := envMap["ANTHROPIC_BASE_URL"].(string); ok && strings.TrimSpace(u) != "" {
					hasCustomAPI = true
					customBaseURL = strings.TrimSpace(u)
				}
				if tok, ok := envMap["ANTHROPIC_AUTH_TOKEN"].(string); ok && strings.TrimSpace(tok) != "" {
					hasCustomAPI = true
				}
				if key, ok := envMap["ANTHROPIC_API_KEY"].(string); ok && strings.TrimSpace(key) != "" {
					hasCustomAPI = true
				}
			}
		}
	}

	if hasOAuth && !hasCustomAPI {
		return authInspection{
			AuthState:               core.TargetAuthPersonalOAuth,
			AuthDetail:              oauthReason,
			ProtectedBySubscription: true,
		}
	}
	if hasOAuth && hasCustomAPI {
		return authInspection{
			AuthState:               core.TargetAuthAPIProvider,
			AuthDetail:              "已配置自定义 API（" + customBaseURL + "），本地仍保留 Claude 个人 OAuth 凭据，可一键恢复官方订阅",
			ProtectedBySubscription: true,
		}
	}
	if hasCustomAPI {
		detail := "已配置自定义 Anthropic 兼容 API"
		if customBaseURL != "" {
			detail += "（" + customBaseURL + "）"
		}
		return authInspection{
			AuthState:               core.TargetAuthAPIProvider,
			AuthDetail:              detail,
			ProtectedBySubscription: false,
		}
	}
	return authInspection{
		AuthState:               core.TargetAuthUnconfigured,
		AuthDetail:              "未检测到个人订阅或 API 配置，可安全直接绑定 Anthropic 协议 Provider",
		ProtectedBySubscription: false,
	}
}

func inspectCodexAuth(homeDir string) authInspection {
	hasChatGPTOAuth := false
	hasAPIKeyAuth := false
	if raw, err := os.ReadFile(filepath.Join(homeDir, ".codex", "auth.json")); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		var doc map[string]any
		if json.Unmarshal(raw, &doc) == nil {
			mode, _ := doc["auth_mode"].(string)
			if strings.EqualFold(strings.TrimSpace(mode), "chatgpt") {
				hasChatGPTOAuth = true
			}
			if toks, ok := doc["tokens"].(map[string]any); ok && len(toks) > 0 {
				hasChatGPTOAuth = true
			}
			if apiKey, ok := doc["OPENAI_API_KEY"].(string); ok && strings.TrimSpace(apiKey) != "" {
				hasAPIKeyAuth = true
			}
		}
	}

	topProvider, _ := readCodexTopLevelKeys(filepath.Join(homeDir, ".codex", "config.toml"))
	if topProvider != "" && !strings.EqualFold(topProvider, "openai") {
		detail := "当前 config.toml 指向自定义 provider=" + topProvider
		if hasChatGPTOAuth {
			detail += "（本地保留 ChatGPT OAuth 订阅，可一键恢复）"
		}
		return authInspection{
			AuthState:               core.TargetAuthAPIProvider,
			AuthDetail:              detail,
			ProtectedBySubscription: hasChatGPTOAuth,
		}
	}
	if hasChatGPTOAuth {
		return authInspection{
			AuthState:               core.TargetAuthPersonalOAuth,
			AuthDetail:              "检测到 ~/.codex/auth.json 已登录 ChatGPT 个人订阅（默认跳过自动同步，需手动操作）",
			ProtectedBySubscription: true,
		}
	}
	if hasAPIKeyAuth {
		return authInspection{
			AuthState:               core.TargetAuthAPIProvider,
			AuthDetail:              "检测到 Codex API Key 认证（默认跳过自动同步，需手动操作）",
			ProtectedBySubscription: false,
		}
	}
	return authInspection{
		AuthState:               core.TargetAuthUnconfigured,
		AuthDetail:              "未检测到 Codex 登录凭据（默认跳过自动同步，需手动操作）",
		ProtectedBySubscription: false,
	}
}

func inspectPiAuth(homeDir string) authInspection {
	oauthKeys := map[string]bool{}
	if raw, err := os.ReadFile(filepath.Join(homeDir, ".pi", "agent", "auth.json")); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		var doc map[string]any
		if json.Unmarshal(raw, &doc) == nil {
			for k, v := range doc {
				if v != nil {
					oauthKeys[strings.ToLower(strings.TrimSpace(k))] = true
				}
			}
		}
	}
	detail := "多 Provider 原生共存（仅同步 models.json，不触碰 auth.json）"
	if len(oauthKeys) > 0 {
		detail = "检测到 Pi auth.json 含个人登录项，同步仅操作自定义 models.json，绝不覆写 auth.json"
	}
	return authInspection{
		AuthState:               core.TargetAuthAPIProvider,
		AuthDetail:              detail,
		ProtectedBySubscription: false,
		OAuthKeys:               oauthKeys,
	}
}

func inspectGeminiAuth(homeDir string) authInspection {
	hasOAuth := false
	if raw, err := os.ReadFile(filepath.Join(homeDir, ".gemini", "oauth_creds.json")); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		hasOAuth = true
	}

	envVals := readDotEnvMap(filepath.Join(homeDir, ".gemini", ".env"))
	hasAPIKey := strings.TrimSpace(envVals["GEMINI_API_KEY"]) != ""
	customBase := strings.TrimSpace(envVals["GOOGLE_GEMINI_BASE_URL"])

	if hasOAuth && !hasAPIKey {
		return authInspection{
			AuthState:               core.TargetAuthPersonalOAuth,
			AuthDetail:              "检测到 ~/.gemini/oauth_creds.json 中的 Google 个人 OAuth 登录凭据",
			ProtectedBySubscription: true,
		}
	}
	if hasOAuth && hasAPIKey {
		detail := "已配置 GEMINI_API_KEY"
		if customBase != "" {
			detail += "（" + customBase + "）"
		}
		detail += "，本地仍保留 Google 个人 OAuth 凭据，可一键恢复官方模式"
		return authInspection{
			AuthState:               core.TargetAuthAPIProvider,
			AuthDetail:              detail,
			ProtectedBySubscription: true,
		}
	}
	if hasAPIKey {
		detail := "已配置 Gemini API Key"
		if customBase != "" {
			detail += "（" + customBase + "）"
		}
		return authInspection{
			AuthState:               core.TargetAuthAPIProvider,
			AuthDetail:              detail,
			ProtectedBySubscription: false,
		}
	}
	return authInspection{
		AuthState:               core.TargetAuthUnconfigured,
		AuthDetail:              "未检测到 Gemini CLI 登录凭据或 API Key，可直接绑定 Google Generative AI Provider",
		ProtectedBySubscription: false,
	}
}

func inspectAgyAuth(homeDir string) authInspection {
	detail := "纯个人订阅引擎（Google Antigravity OAuth），无第三方 Provider 入口，自动跳过"
	if _, err := os.Stat(filepath.Join(homeDir, ".gemini", "jetski-standalone-oauth-token")); err == nil {
		detail = "已登录 Google Antigravity 个人 OAuth 订阅，不支持且永不写入第三方 Provider"
	}
	return authInspection{
		AuthState:               core.TargetAuthSubscriptionOnly,
		AuthDetail:              detail,
		ProtectedBySubscription: true,
	}
}
