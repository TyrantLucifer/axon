package auth

import (
	"context"
	"strings"
)

// AdminTokenProvider authenticates callers with a configured static or sha256-hashed admin token.
type AdminTokenProvider struct {
	configuredToken string
	label           string
	subject         string
	displayName     string
}

// AdminTokenOption configures an AdminTokenProvider.
type AdminTokenOption func(*AdminTokenProvider)

// WithAdminLabel overrides the provider display label.
func WithAdminLabel(label string) AdminTokenOption {
	return func(p *AdminTokenProvider) {
		if l := strings.TrimSpace(label); l != "" {
			p.label = l
		}
	}
}

// WithAdminIdentity customizes the Principal subject and display name for admin token logins.
func WithAdminIdentity(subject, displayName string) AdminTokenOption {
	return func(p *AdminTokenProvider) {
		if s := strings.TrimSpace(subject); s != "" {
			p.subject = s
		}
		if d := strings.TrimSpace(displayName); d != "" {
			p.displayName = d
		}
	}
}

// NewAdminTokenProvider creates a Provider validating against configuredToken.
// configuredToken may be either a raw secret or a "sha256:<hex>" digest.
func NewAdminTokenProvider(configuredToken string, opts ...AdminTokenOption) *AdminTokenProvider {
	p := &AdminTokenProvider{
		configuredToken: strings.TrimSpace(configuredToken),
		label:           "Admin Token",
		subject:         "admin",
		displayName:     "Administrator",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

func (p *AdminTokenProvider) Name() string {
	return "admin_token"
}

func (p *AdminTokenProvider) Mode() string {
	return ProviderModeToken
}

func (p *AdminTokenProvider) Label() string {
	return p.label
}

// AuthenticateToken validates token in constant time against the configured token.
func (p *AdminTokenProvider) AuthenticateToken(_ context.Context, token string) (Principal, error) {
	if p == nil || p.configuredToken == "" {
		return Principal{}, ErrInvalidCredentials
	}
	candidate := strings.TrimSpace(token)
	if !VerifyNodeToken(p.configuredToken, candidate) {
		return Principal{}, ErrInvalidCredentials
	}
	return Principal{
		Subject:     p.subject,
		DisplayName: p.displayName,
		Provider:    p.Name(),
		Roles:       []string{"owner", "admin"},
	}, nil
}
