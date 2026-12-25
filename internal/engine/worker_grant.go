package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

const defaultWorkerGrantTTL = 24 * time.Hour

var defaultWorkerGrantScopes = []string{
	"agent:invoke",
	"agent:read",
	"memory:read",
	"memory:write",
}

// WorkerGrant represents a server-issued, revocable, session-bound credential
// passed to a worker runtime so it can invoke the restricted /api/v1/worker-mcp endpoint.
type WorkerGrant struct {
	TokenID    string
	SessionID  string
	Worker     string
	Zone       string
	TrustTier  string
	Generation uint64
	Scopes     []string
	ExpiresAt  time.Time
}

// WorkerGrantManager manages in-memory WorkerGrants with O(1) validation and session-level revocation.
type WorkerGrantManager struct {
	mu        sync.RWMutex
	ttl       time.Duration
	nowFn     func() time.Time
	byToken   map[string]WorkerGrant
	bySession map[string]map[string]struct{}
	genBySess map[string]uint64
}

func NewWorkerGrantManager(ttl time.Duration) *WorkerGrantManager {
	if ttl <= 0 {
		ttl = defaultWorkerGrantTTL
	}
	return &WorkerGrantManager{
		ttl:       ttl,
		nowFn:     func() time.Time { return time.Now().UTC() },
		byToken:   make(map[string]WorkerGrant),
		bySession: make(map[string]map[string]struct{}),
		genBySess: make(map[string]uint64),
	}
}

func generateWorkerGrantToken() string {
	var buf [32]byte
	_, _ = rand.Read(buf[:])
	return hex.EncodeToString(buf[:])
}

// Issue creates and registers a new 32-byte random WorkerGrant bound to sessionID and workerName.
func (g *WorkerGrantManager) Issue(sessionID, workerName, zone, trustTier string, scopes []string) WorkerGrant {
	sessionID = strings.TrimSpace(sessionID)
	workerName = strings.TrimSpace(workerName)
	zone = strings.TrimSpace(zone)
	trustTier = strings.TrimSpace(trustTier)
	if len(scopes) == 0 {
		scopes = append([]string(nil), defaultWorkerGrantScopes...)
	} else {
		scopes = append([]string(nil), scopes...)
	}

	tok := generateWorkerGrantToken()

	g.mu.Lock()
	defer g.mu.Unlock()
	g.genBySess[sessionID]++
	gen := g.genBySess[sessionID]
	now := g.nowFn()
	grant := WorkerGrant{
		TokenID:    tok,
		SessionID:  sessionID,
		Worker:     workerName,
		Zone:       zone,
		TrustTier:  trustTier,
		Generation: gen,
		Scopes:     scopes,
		ExpiresAt:  now.Add(g.ttl),
	}
	g.byToken[tok] = grant
	if g.bySession[sessionID] == nil {
		g.bySession[sessionID] = make(map[string]struct{})
	}
	g.bySession[sessionID][tok] = struct{}{}
	return grant
}

// Validate verifies a bearer token, checks its expiration, and ensures it matches the latest
// generation for the session so pre-rollover or pre-switch credentials cannot be replayed.
func (g *WorkerGrantManager) Validate(token string) (WorkerGrant, bool) {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return WorkerGrant{}, false
	}
	g.mu.RLock()
	grant, ok := g.byToken[tok]
	latestGen := g.genBySess[grant.SessionID]
	now := g.nowFn()
	g.mu.RUnlock()
	if !ok {
		return WorkerGrant{}, false
	}
	if latestGen > 0 && grant.Generation != latestGen {
		g.RevokeToken(tok)
		return WorkerGrant{}, false
	}
	if !now.Before(grant.ExpiresAt) {
		g.RevokeToken(tok)
		return WorkerGrant{}, false
	}
	grant.Scopes = append([]string(nil), grant.Scopes...)
	return grant, true
}

// TouchSession slides the expiration window forward for all active latest-generation grants
// bound to sessionID so long-lived persistent handles (>24h, e.g. SuperBrain) never lose MCP access.
func (g *WorkerGrantManager) TouchSession(sessionID string) int {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	set := g.bySession[sessionID]
	if len(set) == 0 {
		return 0
	}
	latestGen := g.genBySess[sessionID]
	now := g.nowFn()
	nextExpiry := now.Add(g.ttl)
	renewed := 0
	for tok := range set {
		grant, ok := g.byToken[tok]
		if !ok {
			delete(set, tok)
			continue
		}
		if latestGen > 0 && grant.Generation != latestGen {
			delete(g.byToken, tok)
			delete(set, tok)
			continue
		}
		grant.ExpiresAt = nextExpiry
		g.byToken[tok] = grant
		renewed++
	}
	return renewed
}

// RevokeToken invalidates a single WorkerGrant token immediately.
func (g *WorkerGrantManager) RevokeToken(token string) {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if grant, ok := g.byToken[tok]; ok {
		delete(g.byToken, tok)
		if set := g.bySession[grant.SessionID]; set != nil {
			delete(set, tok)
			if len(set) == 0 {
				delete(g.bySession, grant.SessionID)
			}
		}
	}
}

// RevokeSession invalidates all WorkerGrant tokens bound to sessionID.
func (g *WorkerGrantManager) RevokeSession(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if set := g.bySession[sessionID]; set != nil {
		for tok := range set {
			delete(g.byToken, tok)
		}
		delete(g.bySession, sessionID)
	}
}

// RevokeAll invalidates all issued WorkerGrant tokens (used on daemon shutdown).
func (g *WorkerGrantManager) RevokeAll() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.byToken = make(map[string]WorkerGrant)
	g.bySession = make(map[string]map[string]struct{})
}

// IssueWorkerGrant issues a session-scoped WorkerGrant for the session's active worker.
func (m *Manager) IssueWorkerGrant(sessionID, workerName, zone string) WorkerGrant {
	if m.workerGrants == nil {
		return WorkerGrant{}
	}
	tier := m.GetRoutingPolicy().EngineTrustTier(workerName)
	return m.workerGrants.Issue(sessionID, workerName, zone, tier, nil)
}

// TouchSessionWorkerGrants refreshes TTL for active latest-generation grants of a live session handle.
func (m *Manager) TouchSessionWorkerGrants(sessionID string) {
	if m.workerGrants == nil {
		return
	}
	m.workerGrants.TouchSession(sessionID)
}

// RevokeSessionWorkerGrants invalidates all WorkerGrants for sessionID.
func (m *Manager) RevokeSessionWorkerGrants(sessionID string) {
	if m.workerGrants != nil {
		m.workerGrants.RevokeSession(sessionID)
	}
}

// ValidateWorkerGrant validates a WorkerGrant bearer token, checks live session state,
// and returns the authoritative server-bound WorkerSessionContext.
func (m *Manager) ValidateWorkerGrant(ctx context.Context, token string) (core.WorkerSessionContext, bool) {
	if m.workerGrants == nil {
		return core.WorkerSessionContext{}, false
	}
	grant, ok := m.workerGrants.Validate(token)
	if !ok {
		return core.WorkerSessionContext{}, false
	}
	zone := grant.Zone
	trustTier := grant.TrustTier
	if m.store != nil {
		sess, err := m.store.GetSession(ctx, grant.SessionID)
		if err != nil || sess.Status == core.SessionArchived {
			m.workerGrants.RevokeToken(grant.TokenID)
			return core.WorkerSessionContext{}, false
		}
		if z := strings.TrimSpace(sess.Zone); z != "" {
			zone = z
		}
	}
	if liveTier := m.GetRoutingPolicy().EngineTrustTier(grant.Worker); liveTier != "" {
		trustTier = liveTier
	}
	return core.WorkerSessionContext{
		TokenID:    grant.TokenID,
		SessionID:  grant.SessionID,
		Worker:     grant.Worker,
		Zone:       zone,
		TrustTier:  trustTier,
		Generation: grant.Generation,
		Scopes:     grant.Scopes,
	}, true
}
