package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/auth"
)

// Fixed-width UTC RFC3339Nano format guarantees strict lexicographical chronological ordering in SQLite.
const authTimeFormat = "2006-01-02T15:04:05.000000000Z"

var _ auth.SessionStore = (*Store)(nil)

// MigrateAuthTables creates the auth_sessions table and indexes.
// Only SHA-256 session token hashes are ever persisted; raw session tokens are never stored.
func (s *Store) MigrateAuthTables() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS auth_sessions (
			token_hash   TEXT PRIMARY KEY,
			subject      TEXT NOT NULL,
			display_name TEXT NOT NULL DEFAULT '',
			avatar_url   TEXT NOT NULL DEFAULT '',
			provider     TEXT NOT NULL DEFAULT '',
			roles_json   TEXT NOT NULL DEFAULT '[]',
			created_at   TEXT NOT NULL,
			expires_at   TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_auth_sessions_expires_at ON auth_sessions(expires_at);`,
		`CREATE INDEX IF NOT EXISTS idx_auth_sessions_subject ON auth_sessions(subject);`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate auth tables: %w", err)
		}
	}
	return nil
}

// CreateAuthSession inserts or replaces a hashed auth session record.
func (s *Store) CreateAuthSession(ctx context.Context, sess auth.Session) error {
	tokenHash := strings.TrimSpace(sess.TokenHash)
	if tokenHash == "" {
		return errors.New("token_hash is required")
	}
	subject := strings.TrimSpace(sess.Subject)
	if subject == "" {
		return errors.New("subject is required")
	}
	createdAt := sess.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	expiresAt := sess.ExpiresAt
	if expiresAt.IsZero() {
		expiresAt = createdAt.Add(auth.DefaultSessionTTL)
	}
	roles := sess.Roles
	if roles == nil {
		roles = []string{}
	}
	rolesJSON, err := json.Marshal(roles)
	if err != nil {
		return fmt.Errorf("marshal auth session roles: %w", err)
	}

	_, err = s.db.ExecContext(ctx, `
INSERT INTO auth_sessions (
	token_hash, subject, display_name, avatar_url, provider, roles_json, created_at, expires_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(token_hash) DO UPDATE SET
	subject      = excluded.subject,
	display_name = excluded.display_name,
	avatar_url   = excluded.avatar_url,
	provider     = excluded.provider,
	roles_json   = excluded.roles_json,
	created_at   = excluded.created_at,
	expires_at   = excluded.expires_at`,
		tokenHash,
		subject,
		strings.TrimSpace(sess.DisplayName),
		strings.TrimSpace(sess.AvatarURL),
		strings.TrimSpace(sess.Provider),
		string(rolesJSON),
		createdAt.UTC().Format(authTimeFormat),
		expiresAt.UTC().Format(authTimeFormat),
	)
	return err
}

// GetAuthSession fetches an auth session by its SHA-256 token hash.
func (s *Store) GetAuthSession(ctx context.Context, tokenHash string) (auth.Session, error) {
	tokenHash = strings.TrimSpace(tokenHash)
	if tokenHash == "" {
		return auth.Session{}, auth.ErrSessionNotFound
	}
	var (
		sess      auth.Session
		rolesJSON string
		createdS  string
		expiresS  string
	)
	err := s.rdb().QueryRowContext(ctx, `
SELECT token_hash, subject, display_name, avatar_url, provider, roles_json, created_at, expires_at
FROM auth_sessions
WHERE token_hash = ?
LIMIT 1`, tokenHash).Scan(
		&sess.TokenHash,
		&sess.Subject,
		&sess.DisplayName,
		&sess.AvatarURL,
		&sess.Provider,
		&rolesJSON,
		&createdS,
		&expiresS,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return auth.Session{}, auth.ErrSessionNotFound
		}
		return auth.Session{}, err
	}
	if rolesJSON != "" {
		_ = json.Unmarshal([]byte(rolesJSON), &sess.Roles)
	}
	sess.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdS)
	sess.ExpiresAt, _ = time.Parse(time.RFC3339Nano, expiresS)
	return sess, nil
}

// DeleteAuthSession revokes an auth session by its SHA-256 token hash.
func (s *Store) DeleteAuthSession(ctx context.Context, tokenHash string) error {
	tokenHash = strings.TrimSpace(tokenHash)
	if tokenHash == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// PruneExpiredAuthSessions deletes all sessions whose expires_at is at or before now.
func (s *Store) PruneExpiredAuthSessions(ctx context.Context, now time.Time) (int64, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE expires_at <= ?`, now.UTC().Format(authTimeFormat))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}
