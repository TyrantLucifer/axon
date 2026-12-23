package store

import (
	"context"
	"time"

	"github.com/TyrantLucifer/axon/internal/auth"
	"github.com/TyrantLucifer/axon/internal/core"
)

// Domain repository views over *Store.
// Each view is a lightweight wrapper delegating to *Store so callers can progressively
// narrow their persistence dependencies to a single domain without breaking existing *Store callers.

// Sessions returns a session-scoped repository view over *Store.
func (s *Store) Sessions() *SessionRepo { return &SessionRepo{s: s} }

// Projects returns a project-scoped repository view over *Store.
func (s *Store) Projects() *ProjectRepo { return &ProjectRepo{s: s} }

// Nodes returns a node-mesh-scoped repository view over *Store.
func (s *Store) Nodes() *NodeRepo { return &NodeRepo{s: s} }

// Auth returns an auth-session-scoped repository view over *Store.
func (s *Store) Auth() *AuthRepo { return &AuthRepo{s: s} }

// SessionRepo provides session and session-summary persistence operations.
type SessionRepo struct {
	s *Store
}

func (r *SessionRepo) Create(ctx context.Context, sess core.Session) error {
	return r.s.CreateSession(ctx, sess)
}

func (r *SessionRepo) Update(ctx context.Context, sess core.Session) error {
	return r.s.UpdateSession(ctx, sess)
}

func (r *SessionRepo) Get(ctx context.Context, id string) (core.Session, error) {
	return r.s.GetSession(ctx, id)
}

func (r *SessionRepo) List(ctx context.Context, limit int) ([]core.Session, error) {
	return r.s.ListSessions(ctx, limit)
}

func (r *SessionRepo) Delete(ctx context.Context, id string) error {
	return r.s.DeleteSession(ctx, id)
}

func (r *SessionRepo) AssignProject(ctx context.Context, sessionID, projectID string) error {
	return r.s.AssignSessionProject(ctx, sessionID, projectID)
}

func (r *SessionRepo) FindByExternal(ctx context.Context, externalKey, nativeSessionID string) (core.Session, error) {
	return r.s.FindSessionByExternal(ctx, externalKey, nativeSessionID)
}

func (r *SessionRepo) ListAdoptedExternalKeys(ctx context.Context) (extKeys map[string]bool, nativeIDs map[string]bool, err error) {
	return r.s.ListAdoptedExternalKeys(ctx)
}

func (r *SessionRepo) UpdateStatusIf(ctx context.Context, sessionID string, fromStatus, toStatus core.SessionStatus) error {
	return r.s.UpdateSessionStatusIf(ctx, sessionID, fromStatus, toStatus)
}

func (r *SessionRepo) ResetStaleRunning(ctx context.Context) error {
	return r.s.ResetStaleRunningSessions(ctx)
}

func (r *SessionRepo) GetSummariesByIDs(ctx context.Context, ids []string) (map[string]SummaryHit, error) {
	return r.s.GetSummariesByIDs(ctx, ids)
}

func (r *SessionRepo) UpsertSummary(ctx context.Context, sessionID, title, zone, summary string) error {
	return r.s.UpsertSummary(ctx, sessionID, title, zone, summary)
}

func (r *SessionRepo) UpsertSummaryWithWorkdir(ctx context.Context, sessionID, title, zone, summary, workdir string) error {
	return r.s.UpsertSummaryWithWorkdir(ctx, sessionID, title, zone, summary, workdir)
}

func (r *SessionRepo) SearchSummaries(ctx context.Context, query string, limit int) ([]SummaryHit, error) {
	return r.s.SearchSummaries(ctx, query, limit)
}

// ProjectRepo provides project workspace persistence operations.
type ProjectRepo struct {
	s *Store
}

func (r *ProjectRepo) Create(ctx context.Context, proj core.Project) error {
	return r.s.CreateProject(ctx, proj)
}

func (r *ProjectRepo) Update(ctx context.Context, proj core.Project) error {
	return r.s.UpdateProject(ctx, proj)
}

func (r *ProjectRepo) Get(ctx context.Context, id string) (core.Project, error) {
	return r.s.GetProject(ctx, id)
}

func (r *ProjectRepo) List(ctx context.Context) ([]core.Project, error) {
	return r.s.ListProjects(ctx)
}

func (r *ProjectRepo) Delete(ctx context.Context, id string) error {
	return r.s.DeleteProject(ctx, id)
}

func (r *ProjectRepo) AssignSession(ctx context.Context, sessionID, projectID string) error {
	return r.s.AssignSessionProject(ctx, sessionID, projectID)
}

// NodeRepo provides node enrollment token and remote node persistence operations.
type NodeRepo struct {
	s *Store
}

func (r *NodeRepo) CreateToken(ctx context.Context, tok core.NodeToken) error {
	return r.s.CreateNodeToken(ctx, tok)
}

func (r *NodeRepo) ListTokens(ctx context.Context) ([]core.NodeToken, error) {
	return r.s.ListNodeTokens(ctx)
}

func (r *NodeRepo) FindTokenBySecret(ctx context.Context, secret string) (core.NodeToken, error) {
	return r.s.FindNodeTokenBySecret(ctx, secret)
}

func (r *NodeRepo) TouchToken(ctx context.Context, id string) error {
	return r.s.TouchNodeToken(ctx, id)
}

func (r *NodeRepo) DeleteToken(ctx context.Context, id string) error {
	return r.s.DeleteNodeToken(ctx, id)
}

func (r *NodeRepo) Upsert(ctx context.Context, n core.NodeInfo) error {
	return r.s.UpsertNode(ctx, n)
}

func (r *NodeRepo) List(ctx context.Context) ([]core.NodeInfo, error) {
	return r.s.ListNodes(ctx)
}

func (r *NodeRepo) Delete(ctx context.Context, id string) error {
	return r.s.DeleteNode(ctx, id)
}

// AuthRepo provides hashed auth session persistence and satisfies auth.SessionStore.
type AuthRepo struct {
	s *Store
}

var _ auth.SessionStore = (*AuthRepo)(nil)

func (r *AuthRepo) CreateAuthSession(ctx context.Context, sess auth.Session) error {
	return r.s.CreateAuthSession(ctx, sess)
}

func (r *AuthRepo) GetAuthSession(ctx context.Context, tokenHash string) (auth.Session, error) {
	return r.s.GetAuthSession(ctx, tokenHash)
}

func (r *AuthRepo) DeleteAuthSession(ctx context.Context, tokenHash string) error {
	return r.s.DeleteAuthSession(ctx, tokenHash)
}

func (r *AuthRepo) PruneExpiredAuthSessions(ctx context.Context, now time.Time) (int64, error) {
	return r.s.PruneExpiredAuthSessions(ctx, now)
}
