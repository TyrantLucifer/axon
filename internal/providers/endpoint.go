package providers

import (
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
)

// ResolvedEndpoint is the effective endpoint written into local agent configs.
// Phase 1 returns the upstream provider URL directly; Phase 2 can swap in a local
// transparent metering proxy URL without modifying any TargetSynchronizer.
type ResolvedEndpoint struct {
	BaseURL    string
	APIKey     string
	APIKeyEnv  string
	AuthType   string
	AuthHeader bool
	Headers    map[string]string
	MeterMode  string
}

// EndpointResolver resolves a managed ModelProvider into its effective target endpoint.
type EndpointResolver interface {
	Resolve(p core.ModelProvider) ResolvedEndpoint
}

// DirectEndpointResolver is the Phase 1 zero-proxy resolver that points agents directly
// at each managed provider's upstream BaseURL.
type DirectEndpointResolver struct {
	HomeDir string
}

func (r DirectEndpointResolver) Resolve(p core.ModelProvider) ResolvedEndpoint {
	apiKey, _ := ResolveProviderSecret(p.Auth, r.HomeDir)
	authType := NormalizeAuthType(p.Auth.Type)
	authHeader := true
	if p.Auth.AuthHeader != nil {
		authHeader = *p.Auth.AuthHeader
	} else if authType == core.ProviderAuthTypeXAPIKey {
		authHeader = false
	}
	headers := make(map[string]string, len(p.Headers))
	for k, v := range p.Headers {
		k = strings.TrimSpace(k)
		if k != "" {
			headers[k] = v
		}
	}
	envName := EffectiveEnvVarName(p)
	mode := strings.TrimSpace(p.MeterMode)
	if mode == "" {
		mode = core.ProviderMeterDirect
	}
	return ResolvedEndpoint{
		BaseURL:    strings.TrimRight(strings.TrimSpace(p.BaseURL), "/"),
		APIKey:     apiKey,
		APIKeyEnv:  envName,
		AuthType:   authType,
		AuthHeader: authHeader,
		Headers:    headers,
		MeterMode:  mode,
	}
}
