package providers

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
)

var (
	validEnvVarRe     = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	validProviderIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

// NormalizeAuthType canonicalizes provider auth type.
func NormalizeAuthType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case core.ProviderAuthTypeXAPIKey:
		return core.ProviderAuthTypeXAPIKey
	case core.ProviderAuthTypeNone:
		return core.ProviderAuthTypeNone
	default:
		return core.ProviderAuthTypeBearer
	}
}

// NormalizeProtocol canonicalizes a provider API protocol.
func NormalizeProtocol(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case core.ProtocolAnthropicMessages, "anthropic":
		return core.ProtocolAnthropicMessages
	case core.ProtocolOpenAIResponses, "responses":
		return core.ProtocolOpenAIResponses
	case core.ProtocolOpenAICompletions, "openai", "openai-chat":
		return core.ProtocolOpenAICompletions
	case core.ProtocolGoogleGenerativeAI, "gemini", "google":
		return core.ProtocolGoogleGenerativeAI
	default:
		return ""
	}
}

// NormalizeTrustTier canonicalizes provider trust tier ("corp" | "general").
func NormalizeTrustTier(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), core.ProviderTrustCorp) {
		return core.ProviderTrustCorp
	}
	return core.ProviderTrustGeneral
}

// NormalizeProviderID validates and normalizes a provider slug ID.
func NormalizeProviderID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, " ", "-")
	return s
}

// ValidateProviderID verifies that id is a safe slug for config keys and filenames.
func ValidateProviderID(id string) error {
	if !validProviderIDRe.MatchString(id) {
		return fmt.Errorf("provider id %q 无效：仅支持小写字母、数字、点、短横线和下划线（且以字母或数字开头）", id)
	}
	return nil
}

// EffectiveEnvVarName returns the env var name associated with a provider (e.g. OPENAI_API_KEY
// or AXON_PROVIDER_<ID>_API_KEY).
func EffectiveEnvVarName(p core.ModelProvider) string {
	if env := strings.TrimSpace(p.Auth.APIKeyEnv); validEnvVarRe.MatchString(env) {
		return env
	}
	ref := strings.TrimSpace(p.Auth.APIKeyRef)
	if strings.HasPrefix(strings.ToLower(ref), "env:") {
		env := strings.TrimSpace(ref[4:])
		if validEnvVarRe.MatchString(env) {
			return env
		}
	}
	var b strings.Builder
	b.WriteString("AXON_PROVIDER_")
	for _, r := range strings.ToUpper(p.ID) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	b.WriteString("_API_KEY")
	out := b.String()
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}

// ResolveProviderSecret resolves the runtime secret from inline APIKey, file:<path>, or env:<VAR>.
// Returns the resolved secret and its source ("inline" | "file" | "env" | "none").
func ResolveProviderSecret(auth core.ProviderAuthConfig, homeDir string) (string, string) {
	if strings.EqualFold(strings.TrimSpace(auth.Type), core.ProviderAuthTypeNone) {
		return "", "none"
	}
	if key := strings.TrimSpace(auth.APIKey); key != "" {
		return key, "inline"
	}
	ref := strings.TrimSpace(auth.APIKeyRef)
	if strings.HasPrefix(strings.ToLower(ref), "file:") {
		p := expandUserPath(strings.TrimSpace(ref[5:]), homeDir)
		if p != "" {
			if raw, err := os.ReadFile(p); err == nil {
				if key := strings.TrimSpace(string(raw)); key != "" {
					return key, "file"
				}
			}
		}
	}
	if strings.HasPrefix(strings.ToLower(ref), "env:") {
		envName := strings.TrimSpace(ref[4:])
		if envName != "" {
			if key := strings.TrimSpace(os.Getenv(envName)); key != "" {
				return key, "env"
			}
		}
	}
	if envName := strings.TrimSpace(auth.APIKeyEnv); envName != "" {
		if key := strings.TrimSpace(os.Getenv(envName)); key != "" {
			return key, "env"
		}
	}
	return "", "none"
}

// MaskSecret redacts a secret for safe display in UI, API responses, and dry-run diffs.
func MaskSecret(secret string) string {
	s := strings.TrimSpace(secret)
	if s == "" {
		return ""
	}
	if len(s) <= 8 {
		return "****"
	}
	return s[:4] + "****" + s[len(s)-4:]
}

// RedactProvider returns a copy of p safe to serialize over HTTP/CLI logs (no plaintext APIKey or sensitive headers).
func RedactProvider(p core.ModelProvider, homeDir string) core.ModelProvider {
	cp := p
	if len(p.Headers) > 0 {
		cp.Headers = RedactHeaders(p.Headers)
	}
	if len(p.ClaudeModelMap) > 0 {
		cp.ClaudeModelMap = make(map[string]string, len(p.ClaudeModelMap))
		for k, v := range p.ClaudeModelMap {
			cp.ClaudeModelMap[k] = v
		}
	}
	if len(p.Models) > 0 {
		cp.Models = append([]core.ProviderModelSpec(nil), p.Models...)
	}
	secret, source := ResolveProviderSecret(p.Auth, homeDir)
	cp.Auth.APIKey = ""
	cp.Auth.ClearSecret = false
	cp.Auth.HasSecret = secret != "" || strings.EqualFold(strings.TrimSpace(p.Auth.Type), core.ProviderAuthTypeNone)
	cp.Auth.SecretSource = source
	if secret != "" {
		cp.Auth.APIKeyMasked = MaskSecret(secret)
	} else {
		cp.Auth.APIKeyMasked = ""
	}
	if cp.Auth.APIKeyEnv == "" {
		cp.Auth.APIKeyEnv = EffectiveEnvVarName(p)
	}
	return cp
}

// isSensitiveHeaderName returns true if a custom HTTP header key likely carries credentials.
func isSensitiveHeaderName(key string) bool {
	lk := strings.ToLower(strings.TrimSpace(key))
	for _, needle := range []string{"authorization", "api-key", "apikey", "token", "secret", "cookie", "password", "credential"} {
		if strings.Contains(lk, needle) {
			return true
		}
	}
	return false
}

// RedactHeaders masks values of sensitive custom HTTP headers while keeping benign metadata headers readable.
func RedactHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		if isSensitiveHeaderName(k) {
			out[k] = MaskSecret(v)
		} else {
			out[k] = v
		}
	}
	return out
}

// validateManagedEnvConflicts checks whether two enabled providers share the same env var name with different secrets.
func validateManagedEnvConflicts(homeDir string, providers []core.ModelProvider) error {
	envMap := map[string]string{}
	envOwner := map[string]string{}
	for _, p := range providers {
		if !p.Enabled {
			continue
		}
		key, _ := ResolveProviderSecret(p.Auth, homeDir)
		if key == "" {
			continue
		}
		envName := EffectiveEnvVarName(p)
		if validEnvVarRe.MatchString(envName) {
			if prev, exists := envMap[envName]; exists && prev != key {
				return fmt.Errorf("环境变量 %s 在供应商 %q 与 %q 之间存在不同密钥冲突，请为其中一方指定独立的 api_key_env", envName, envOwner[envName], p.ID)
			}
			envMap[envName] = key
			envOwner[envName] = p.ID
		}
	}
	return nil
}

// writeManagedEnvFile writes 0600 `<dataDir>/providers.env` containing resolved KEY=VALUE pairs
// for enabled providers so CLI drivers launched by axond resolve apiKeyEnv automatically.
// Returns an error if two enabled providers claim the same env var name with conflicting secrets.
func writeManagedEnvFile(dataDir, homeDir string, providers []core.ModelProvider) error {
	if strings.TrimSpace(dataDir) == "" {
		return nil
	}
	if err := validateManagedEnvConflicts(homeDir, providers); err != nil {
		return err
	}
	envMap := map[string]string{}
	for _, p := range providers {
		if !p.Enabled {
			continue
		}
		key, _ := ResolveProviderSecret(p.Auth, homeDir)
		if key == "" {
			continue
		}
		envName := EffectiveEnvVarName(p)
		if validEnvVarRe.MatchString(envName) {
			envMap[envName] = key
		}
	}
	keys := make([]string, 0, len(envMap))
	for k := range envMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	b.WriteString("# Managed by Axon Model Providers (0600). Do not commit.\n")
	for _, k := range keys {
		// Strip newlines to keep env file strictly one KEY=VALUE per line.
		val := strings.ReplaceAll(strings.ReplaceAll(envMap[k], "\r", ""), "\n", "")
		fmt.Fprintf(&b, "%s=%s\n", k, val)
	}
	return writeFileAtomic(filepath.Join(dataDir, "providers.env"), []byte(b.String()), 0o600)
}

func expandUserPath(p, homeDir string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" {
		return homeDir
	}
	if strings.HasPrefix(p, "~/") && homeDir != "" {
		return filepath.Join(homeDir, p[2:])
	}
	return p
}
