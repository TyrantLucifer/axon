package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// FeishuSSOUser is the vendor-neutral user identity returned by a Feishu/Lark OAuth adapter.
type FeishuSSOUser struct {
	OpenID      string
	UnionID     string
	DisplayName string
	AvatarURL   string
	Email       string
}

// FeishuSSOAdapter is a narrow, vendor-neutral interface bridging FeishuSSOProvider to a
// Feishu/Lark OAuth client implementation without pulling any vendor SDK into internal/auth.
type FeishuSSOAdapter interface {
	BuildAuthURL(ctx context.Context, state, redirectURI string) (string, error)
	ExchangeCodeForUser(ctx context.Context, code, redirectURI string) (FeishuSSOUser, error)
}

// FeishuOAuthClient is an alias for FeishuSSOAdapter.
type FeishuOAuthClient = FeishuSSOAdapter

// FeishuSSOProvider implements InteractiveProvider using a FeishuSSOAdapter.
type FeishuSSOProvider struct {
	adapter        FeishuSSOAdapter
	label          string
	ownerOpenID    string
	allowedOpenIDs map[string]struct{}
}

// FeishuSSOOption configures a FeishuSSOProvider.
type FeishuSSOOption func(*FeishuSSOProvider)

// WithFeishuLabel overrides the display label shown on the login screen.
func WithFeishuLabel(label string) FeishuSSOOption {
	return func(p *FeishuSSOProvider) {
		if l := strings.TrimSpace(label); l != "" {
			p.label = l
		}
	}
}

// WithFeishuOwnerOpenID grants owner/admin roles to the matching open_id.
func WithFeishuOwnerOpenID(openID string) FeishuSSOOption {
	return func(p *FeishuSSOProvider) {
		p.ownerOpenID = strings.TrimSpace(openID)
	}
}

// WithFeishuAllowedOpenIDs restricts Feishu SSO login to the given open_ids when non-empty.
func WithFeishuAllowedOpenIDs(openIDs []string) FeishuSSOOption {
	return func(p *FeishuSSOProvider) {
		if len(openIDs) == 0 {
			p.allowedOpenIDs = nil
			return
		}
		allowed := make(map[string]struct{}, len(openIDs))
		for _, id := range openIDs {
			if id = strings.TrimSpace(id); id != "" {
				allowed[id] = struct{}{}
			}
		}
		if len(allowed) > 0 {
			p.allowedOpenIDs = allowed
		} else {
			p.allowedOpenIDs = nil
		}
	}
}

// NewFeishuSSOProvider constructs an interactive Feishu/Lark SSO provider.
func NewFeishuSSOProvider(adapter FeishuSSOAdapter, opts ...FeishuSSOOption) *FeishuSSOProvider {
	p := &FeishuSSOProvider{
		adapter: adapter,
		label:   "Feishu / Lark SSO",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

func (p *FeishuSSOProvider) Name() string {
	return "feishu"
}

func (p *FeishuSSOProvider) Mode() string {
	return ProviderModeOAuth
}

func (p *FeishuSSOProvider) Label() string {
	return p.label
}

// AuthenticateToken is not supported for interactive OAuth providers; callers authenticate
// via BeginLogin/HandleCallback which yields a server-backed session token.
func (p *FeishuSSOProvider) AuthenticateToken(_ context.Context, _ string) (Principal, error) {
	return Principal{}, ErrInvalidCredentials
}

// BeginLogin delegates authorization URL creation to the underlying FeishuSSOAdapter.
func (p *FeishuSSOProvider) BeginLogin(ctx context.Context, state, redirectURI string) (string, error) {
	if p == nil || p.adapter == nil {
		return "", errors.New("feishu SSO adapter is not configured")
	}
	state = strings.TrimSpace(state)
	redirectURI = strings.TrimSpace(redirectURI)
	if state == "" || redirectURI == "" {
		return "", errors.New("state and redirect_uri are required")
	}
	return p.adapter.BuildAuthURL(ctx, state, redirectURI)
}

// HandleCallback exchanges the OAuth authorization code for a Principal.
func (p *FeishuSSOProvider) HandleCallback(ctx context.Context, code, redirectURI string) (Principal, error) {
	if p == nil || p.adapter == nil {
		return Principal{}, errors.New("feishu SSO adapter is not configured")
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return Principal{}, errors.New("missing authorization code")
	}
	if p.ownerOpenID == "" && len(p.allowedOpenIDs) == 0 {
		return Principal{}, fmt.Errorf("%w: feishu SSO requires owner_open_id or allowed_open_ids", ErrInvalidCredentials)
	}
	user, err := p.adapter.ExchangeCodeForUser(ctx, code, strings.TrimSpace(redirectURI))
	if err != nil {
		return Principal{}, err
	}

	subject := strings.TrimSpace(user.OpenID)
	if subject == "" {
		subject = strings.TrimSpace(user.UnionID)
	}
	if subject == "" {
		return Principal{}, ErrInvalidCredentials
	}

	if len(p.allowedOpenIDs) > 0 {
		_, inAllowlist := p.allowedOpenIDs[subject]
		if !inAllowlist && (p.ownerOpenID == "" || subject != p.ownerOpenID) {
			return Principal{}, ErrInvalidCredentials
		}
	} else if subject != p.ownerOpenID {
		return Principal{}, ErrInvalidCredentials
	}

	displayName := strings.TrimSpace(user.DisplayName)
	if displayName == "" {
		displayName = strings.TrimSpace(user.Email)
	}
	if displayName == "" {
		displayName = subject
	}

	roles := []string{"member"}
	if p.ownerOpenID != "" && subject == p.ownerOpenID {
		roles = []string{"owner", "admin"}
	}

	return Principal{
		Subject:     subject,
		DisplayName: displayName,
		AvatarURL:   strings.TrimSpace(user.AvatarURL),
		Provider:    p.Name(),
		Roles:       roles,
	}, nil
}

var _ InteractiveProvider = (*FeishuSSOProvider)(nil)
