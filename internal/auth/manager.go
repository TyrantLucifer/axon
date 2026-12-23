package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	SessionCookieName    = "axon_session"
	OAuthStateCookieName = "axon_oauth_state"
	DefaultSessionTTL    = 7 * 24 * time.Hour
)

// NodeTokenValidator validates a node Bearer secret and returns (tokenID, valid).
type NodeTokenValidator func(ctx context.Context, token string) (string, bool)

// ManagerConfig configures an auth Manager.
type ManagerConfig struct {
	Mode               string
	SessionTTL         time.Duration
	Store              SessionStore
	NodeTokenValidator NodeTokenValidator
	AllowedWSOrigins   []string
	Now                func() time.Time
}

// Manager coordinates pluggable auth providers, hashed sessions, node tokens, and HTTP middleware.
type Manager struct {
	mu               sync.RWMutex
	mode             string
	sessionTTL       time.Duration
	store            SessionStore
	memSessions      map[string]Session
	providers        map[string]Provider
	providerOrder    []string
	nodeValidator    NodeTokenValidator
	allowedWSOrigins []string
	now              func() time.Time
}

// NewManager creates an auth Manager. An empty Mode defaults to ModeNone ("none").
func NewManager(cfg ManagerConfig) *Manager {
	mode := normalizeAuthMode(cfg.Mode)
	ttl := cfg.SessionTTL
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Manager{
		mode:             mode,
		sessionTTL:       ttl,
		store:            cfg.Store,
		memSessions:      make(map[string]Session),
		providers:        make(map[string]Provider),
		nodeValidator:    cfg.NodeTokenValidator,
		allowedWSOrigins: cloneStrings(cfg.AllowedWSOrigins),
		now:              nowFn,
	}
}

func normalizeAuthMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", ModeNone:
		return ModeNone
	case ModeToken, "admin_token":
		return ModeToken
	case ModeFeishuSSO, "feishu":
		return ModeFeishuSSO
	case ModeMulti:
		return ModeMulti
	default:
		return strings.ToLower(strings.TrimSpace(mode))
	}
}

// Mode returns the active authentication mode ("none", "token", "feishu_sso", or "multi").
func (m *Manager) Mode() string {
	if m == nil {
		return ModeNone
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.mode
}

// SetMode updates the active authentication mode at runtime.
func (m *Manager) SetMode(mode string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.mode = normalizeAuthMode(mode)
	m.mu.Unlock()
}

// SessionTTL returns the configured session lifetime.
func (m *Manager) SessionTTL() time.Duration {
	if m == nil {
		return DefaultSessionTTL
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sessionTTL
}

// SetNodeTokenValidator sets or replaces the callback used to validate node Bearer tokens.
func (m *Manager) SetNodeTokenValidator(fn NodeTokenValidator) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.nodeValidator = fn
	m.mu.Unlock()
}

// AllowedWSOrigins returns a copy of configured WebSocket origins.
func (m *Manager) AllowedWSOrigins() []string {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return cloneStrings(m.allowedWSOrigins)
}

// RegisterProvider registers a pluggable auth provider by name.
func (m *Manager) RegisterProvider(p Provider) {
	if m == nil || p == nil {
		return
	}
	name := strings.TrimSpace(p.Name())
	if name == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.providers[name]; !exists {
		m.providerOrder = append(m.providerOrder, name)
	}
	m.providers[name] = p
}

// Provider returns a registered provider by name.
func (m *Manager) Provider(name string) (Provider, bool) {
	if m == nil {
		return nil, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.providers[strings.TrimSpace(name)]
	return p, ok
}

// InteractiveProvider returns a registered InteractiveProvider by name.
func (m *Manager) InteractiveProvider(name string) (InteractiveProvider, bool) {
	p, ok := m.Provider(name)
	if !ok {
		return nil, false
	}
	ip, ok := p.(InteractiveProvider)
	return ip, ok
}

// Providers returns public metadata for all registered providers in registration order.
func (m *Manager) Providers() []ProviderInfo {
	if m == nil {
		return []ProviderInfo{}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]ProviderInfo, 0, len(m.providerOrder))
	for _, name := range m.providerOrder {
		p, ok := m.providers[name]
		if !ok {
			continue
		}
		_, interactive := p.(InteractiveProvider)
		info := ProviderInfo{
			Name:        p.Name(),
			Mode:        p.Mode(),
			Label:       p.Label(),
			Interactive: interactive,
		}
		if interactive {
			info.LoginURL = "/api/v1/auth/oauth/" + p.Name() + "/start"
		}
		out = append(out, info)
	}
	return out
}

// CreateSession generates a cryptographically random session token, stores ONLY its SHA-256
// hash in the configured SessionStore (or in-memory fallback), and returns the raw token
// along with the persisted Session metadata.
func (m *Manager) CreateSession(ctx context.Context, p Principal) (string, Session, error) {
	if m == nil {
		return "", Session{}, ErrUnauthenticated
	}
	rawToken, err := generateRandomToken("axs_", 32)
	if err != nil {
		return "", Session{}, fmt.Errorf("generate session token: %w", err)
	}

	m.mu.RLock()
	now := m.now().UTC()
	ttl := m.sessionTTL
	st := m.store
	m.mu.RUnlock()

	sess := Session{
		TokenHash:   HashSessionToken(rawToken),
		Subject:     strings.TrimSpace(p.Subject),
		DisplayName: strings.TrimSpace(p.DisplayName),
		AvatarURL:   strings.TrimSpace(p.AvatarURL),
		Provider:    strings.TrimSpace(p.Provider),
		Roles:       cloneStrings(p.Roles),
		CreatedAt:   now,
		ExpiresAt:   now.Add(ttl),
	}

	if st != nil {
		if err := st.CreateAuthSession(ctx, sess); err != nil {
			return "", Session{}, err
		}
	} else {
		m.mu.Lock()
		m.memSessions[sess.TokenHash] = sess
		m.mu.Unlock()
	}
	return rawToken, sess, nil
}

// AuthenticateSessionToken validates a raw session token by hashing it and checking the store.
func (m *Manager) AuthenticateSessionToken(ctx context.Context, rawToken string) (Principal, bool) {
	if m == nil {
		return Principal{}, false
	}
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return Principal{}, false
	}
	tokenHash := HashSessionToken(rawToken)

	m.mu.RLock()
	st := m.store
	now := m.now().UTC()
	m.mu.RUnlock()

	var (
		sess Session
		err  error
	)
	if st != nil {
		sess, err = st.GetAuthSession(ctx, tokenHash)
		if err != nil {
			return Principal{}, false
		}
	} else {
		m.mu.RLock()
		var ok bool
		sess, ok = m.memSessions[tokenHash]
		m.mu.RUnlock()
		if !ok {
			return Principal{}, false
		}
	}

	if !sess.ExpiresAt.IsZero() && now.After(sess.ExpiresAt) {
		_ = m.deleteSessionByHash(ctx, tokenHash)
		return Principal{}, false
	}
	return sess.Principal(), true
}

// DeleteSession revokes a session by raw token.
func (m *Manager) DeleteSession(ctx context.Context, rawToken string) error {
	if m == nil {
		return nil
	}
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil
	}
	return m.deleteSessionByHash(ctx, HashSessionToken(rawToken))
}

func (m *Manager) deleteSessionByHash(ctx context.Context, tokenHash string) error {
	m.mu.RLock()
	st := m.store
	m.mu.RUnlock()
	if st != nil {
		return st.DeleteAuthSession(ctx, tokenHash)
	}
	m.mu.Lock()
	delete(m.memSessions, tokenHash)
	m.mu.Unlock()
	return nil
}

// PruneExpiredSessions removes all expired sessions from the backing store.
func (m *Manager) PruneExpiredSessions(ctx context.Context) (int64, error) {
	if m == nil {
		return 0, nil
	}
	m.mu.RLock()
	st := m.store
	now := m.now().UTC()
	m.mu.RUnlock()
	if st != nil {
		return st.PruneExpiredAuthSessions(ctx, now)
	}
	m.mu.Lock()
	var pruned int64
	for hash, sess := range m.memSessions {
		if !sess.ExpiresAt.IsZero() && now.After(sess.ExpiresAt) {
			delete(m.memSessions, hash)
			pruned++
		}
	}
	m.mu.Unlock()
	return pruned, nil
}

// AuthenticateToken authenticates a raw token against all registered providers.
func (m *Manager) AuthenticateToken(ctx context.Context, rawToken string) (Principal, error) {
	if m == nil {
		return Principal{}, ErrInvalidCredentials
	}
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return Principal{}, ErrInvalidCredentials
	}

	m.mu.RLock()
	providers := make([]Provider, 0, len(m.providerOrder))
	for _, name := range m.providerOrder {
		if p, ok := m.providers[name]; ok {
			providers = append(providers, p)
		}
	}
	m.mu.RUnlock()

	for _, p := range providers {
		if principal, err := p.AuthenticateToken(ctx, rawToken); err == nil {
			return principal, nil
		}
	}
	return Principal{}, ErrInvalidCredentials
}

// ValidateNodeToken validates a node mesh Bearer token using the configured NodeTokenValidator.
func (m *Manager) ValidateNodeToken(ctx context.Context, rawToken string) (string, bool) {
	if m == nil {
		return "", false
	}
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return "", false
	}
	m.mu.RLock()
	fn := m.nodeValidator
	m.mu.RUnlock()
	if fn == nil {
		return "", false
	}
	return fn(ctx, rawToken)
}

// AuthenticateRequest resolves the caller Principal from an HTTP request.
// Checks axon_session cookie first, then Authorization: Bearer <token> (session token or provider token).
func (m *Manager) AuthenticateRequest(ctx context.Context, r *http.Request) (Principal, bool) {
	if m == nil || m.Mode() == ModeNone {
		return LocalOwnerPrincipal(), true
	}
	if r == nil {
		return Principal{}, false
	}

	// 1. Check HttpOnly session cookie first.
	if c, err := r.Cookie(SessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		if p, ok := m.AuthenticateSessionToken(ctx, c.Value); ok {
			return p, true
		}
	}

	// 2. Fall back to Authorization: Bearer <token> (either a session token or provider token).
	if bearer := ExtractBearerToken(r); bearer != "" {
		if p, ok := m.AuthenticateSessionToken(ctx, bearer); ok {
			return p, true
		}
		if p, err := m.AuthenticateToken(ctx, bearer); err == nil {
			return p, true
		}
	}

	return Principal{}, false
}

func generateRandomToken(prefix string, numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(buf), nil
}
