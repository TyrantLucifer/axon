package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

const (
	// ModeNone disables authentication and treats requests as the local owner (default for localhost).
	ModeNone = "none"
	// ModeToken authenticates requests via configured static/admin bearer token and login sessions.
	ModeToken = "token"
	// ModeFeishuSSO authenticates requests via Feishu/Lark OAuth SSO sessions.
	ModeFeishuSSO = "feishu_sso"
	// ModeMulti allows any registered provider (e.g. both Admin Token and Feishu SSO).
	ModeMulti = "multi"

	ProviderModeNone  = "none"
	ProviderModeToken = "token"
	ProviderModeOAuth = "oauth"
)

var (
	ErrUnauthenticated    = errors.New("authentication required")
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrProviderNotFound   = errors.New("auth provider not found")
	ErrNotInteractive     = errors.New("auth provider does not support interactive login")
	ErrSessionNotFound    = errors.New("auth session not found")
	ErrSessionExpired     = errors.New("auth session expired")
)

// Principal describes an authenticated caller attached to a request context.
type Principal struct {
	Subject     string   `json:"subject"`
	DisplayName string   `json:"display_name"`
	AvatarURL   string   `json:"avatar_url,omitempty"`
	Provider    string   `json:"provider"`
	Roles       []string `json:"roles,omitempty"`
}

// ProviderInfo exposes public metadata for UI login screens.
type ProviderInfo struct {
	Name        string `json:"name"`
	Mode        string `json:"mode"`
	Label       string `json:"label"`
	Interactive bool   `json:"interactive"`
	LoginURL    string `json:"login_url,omitempty"`
}

// Session represents a persisted browser/API session keyed only by SHA-256 token hash.
type Session struct {
	TokenHash   string    `json:"token_hash"`
	Subject     string    `json:"subject"`
	DisplayName string    `json:"display_name"`
	AvatarURL   string    `json:"avatar_url,omitempty"`
	Provider    string    `json:"provider"`
	Roles       []string  `json:"roles,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// Principal converts a persisted session into its runtime Principal identity.
func (s Session) Principal() Principal {
	return Principal{
		Subject:     s.Subject,
		DisplayName: s.DisplayName,
		AvatarURL:   s.AvatarURL,
		Provider:    s.Provider,
		Roles:       cloneStrings(s.Roles),
	}
}

// Provider is the pluggable authentication provider interface.
type Provider interface {
	Name() string
	Mode() string // "none" | "token" | "oauth"
	Label() string
	AuthenticateToken(ctx context.Context, token string) (Principal, error)
}

// InteractiveProvider extends Provider for OAuth/SSO redirect login flows.
type InteractiveProvider interface {
	Provider
	BeginLogin(ctx context.Context, state, redirectURI string) (authURL string, err error)
	HandleCallback(ctx context.Context, code, redirectURI string) (Principal, error)
}

// SessionStore persists hashed auth sessions (implemented by *store.Store).
type SessionStore interface {
	CreateAuthSession(ctx context.Context, sess Session) error
	GetAuthSession(ctx context.Context, tokenHash string) (Session, error)
	DeleteAuthSession(ctx context.Context, tokenHash string) error
	PruneExpiredAuthSessions(ctx context.Context, now time.Time) (int64, error)
}

type principalContextKey struct{}

// WithPrincipal attaches an authenticated Principal to ctx.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalContextKey{}, p)
}

// PrincipalFromContext retrieves the authenticated Principal from ctx, if any.
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	if ctx == nil {
		return Principal{}, false
	}
	p, ok := ctx.Value(principalContextKey{}).(Principal)
	return p, ok
}

// LocalOwnerPrincipal returns the implicit principal used when auth mode is "none".
func LocalOwnerPrincipal() Principal {
	return Principal{
		Subject:     "local-owner",
		DisplayName: "Local Owner",
		Provider:    ModeNone,
		Roles:       []string{"owner", "admin"},
	}
}

// HashSessionToken returns the lowercase hex SHA-256 digest of a raw session token.
func HashSessionToken(raw string) string {
	if raw == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// HashNodeToken hashes a raw token into the canonical "sha256:<hex>" format.
func HashNodeToken(raw string) string {
	if raw == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(raw))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// VerifyNodeToken compares a candidate token against a stored secret using constant-time
// comparison. Supports both hashed ("sha256:<hex>") and legacy plaintext stored tokens
// for zero-downtime migration.
func VerifyNodeToken(stored, candidate string) bool {
	if stored == "" || candidate == "" {
		return false
	}
	if strings.HasPrefix(stored, "sha256:") {
		expected := "sha256:" + strings.ToLower(strings.TrimPrefix(stored, "sha256:"))
		actual := HashNodeToken(candidate)
		return subtle.ConstantTimeCompare([]byte(expected), []byte(actual)) == 1
	}
	return subtle.ConstantTimeCompare([]byte(stored), []byte(candidate)) == 1
}

// MaskToken redacts a token for safe display in logs and API responses.
func MaskToken(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "sha256:") {
		digest := strings.TrimPrefix(raw, "sha256:")
		if len(digest) <= 8 {
			return "sha256:****"
		}
		return "sha256:" + digest[:4] + "..." + digest[len(digest)-4:]
	}
	if len(raw) <= 8 {
		return "****"
	}
	if len(raw) <= 12 {
		return raw[:2] + "****" + raw[len(raw)-2:]
	}
	return raw[:6] + "..." + raw[len(raw)-4:]
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}
