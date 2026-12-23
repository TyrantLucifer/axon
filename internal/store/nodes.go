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
	"github.com/TyrantLucifer/axon/internal/core"
)

func (s *Store) migrateNodeTables() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS node_tokens (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL DEFAULT '',
			token TEXT NOT NULL UNIQUE,
			created_at TEXT NOT NULL,
			last_used_at TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE TABLE IF NOT EXISTS nodes (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			hostname TEXT NOT NULL DEFAULT '',
			os TEXT NOT NULL DEFAULT '',
			arch TEXT NOT NULL DEFAULT '',
			home_dir TEXT NOT NULL DEFAULT '',
			default_workdir TEXT NOT NULL DEFAULT '',
			workers_json TEXT NOT NULL DEFAULT '[]',
			tags_json TEXT NOT NULL DEFAULT '[]',
			remote_addr TEXT NOT NULL DEFAULT '',
			last_seen_at TEXT NOT NULL
		);`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate node tables: %w", err)
		}
	}
	return nil
}

func (s *Store) CreateNodeToken(ctx context.Context, tok core.NodeToken) error {
	if tok.CreatedAt.IsZero() {
		tok.CreatedAt = time.Now().UTC()
	}
	storedToken := tok.Token
	if storedToken != "" && !strings.HasPrefix(storedToken, "sha256:") {
		storedToken = auth.HashNodeToken(storedToken)
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO node_tokens (id, name, token, created_at, last_used_at)
VALUES (?, ?, ?, ?, '')`,
		tok.ID, tok.Name, storedToken, tok.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) ListNodeTokens(ctx context.Context) ([]core.NodeToken, error) {
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, name, token, created_at, last_used_at
FROM node_tokens ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.NodeToken
	for rows.Next() {
		var (
			t         core.NodeToken
			createdS  string
			lastUsedS string
		)
		if err := rows.Scan(&t.ID, &t.Name, &t.Token, &createdS, &lastUsedS); err != nil {
			return nil, err
		}
		t.Token = auth.MaskToken(t.Token)
		t.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdS)
		if lastUsedS != "" {
			if ts, err := time.Parse(time.RFC3339Nano, lastUsedS); err == nil {
				t.LastUsedAt = &ts
			}
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) FindNodeTokenBySecret(ctx context.Context, secret string) (core.NodeToken, error) {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return core.NodeToken{}, ErrNotFound
	}
	hashed := auth.HashNodeToken(secret)
	var (
		t         core.NodeToken
		createdS  string
		lastUsedS string
	)
	// Support both SHA-256 hashed tokens and legacy plaintext tokens (for zero-downtime migration).
	err := s.rdb().QueryRowContext(ctx, `
SELECT id, name, token, created_at, last_used_at
FROM node_tokens WHERE token = ? OR token = ? LIMIT 1`, hashed, secret).Scan(&t.ID, &t.Name, &t.Token, &createdS, &lastUsedS)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return core.NodeToken{}, ErrNotFound
		}
		return core.NodeToken{}, err
	}
	if !auth.VerifyNodeToken(t.Token, secret) {
		return core.NodeToken{}, ErrNotFound
	}
	t.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdS)
	if lastUsedS != "" {
		if ts, err := time.Parse(time.RFC3339Nano, lastUsedS); err == nil {
			t.LastUsedAt = &ts
		}
	}
	return t, nil
}

func (s *Store) TouchNodeToken(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE node_tokens SET last_used_at = ? WHERE id = ?`,
		time.Now().UTC().Format(time.RFC3339Nano), id)
	return err
}

func (s *Store) DeleteNodeToken(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM node_tokens WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) UpsertNode(ctx context.Context, n core.NodeInfo) error {
	if n.LastSeenAt.IsZero() {
		n.LastSeenAt = time.Now().UTC()
	}
	workersJSON, _ := json.Marshal(n.Workers)
	tagsJSON, _ := json.Marshal(n.Tags)
	_, err := s.db.ExecContext(ctx, `
INSERT INTO nodes (id, name, hostname, os, arch, home_dir, default_workdir, workers_json, tags_json, remote_addr, last_seen_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	name = excluded.name,
	hostname = excluded.hostname,
	os = excluded.os,
	arch = excluded.arch,
	home_dir = excluded.home_dir,
	default_workdir = excluded.default_workdir,
	workers_json = excluded.workers_json,
	tags_json = excluded.tags_json,
	remote_addr = excluded.remote_addr,
	last_seen_at = excluded.last_seen_at`,
		n.ID, n.Name, n.Hostname, n.OS, n.Arch, n.HomeDir, n.DefaultWorkdir,
		string(workersJSON), string(tagsJSON), n.RemoteAddr,
		n.LastSeenAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) ListNodes(ctx context.Context) ([]core.NodeInfo, error) {
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, name, hostname, os, arch, home_dir, default_workdir, workers_json, tags_json, remote_addr, last_seen_at
FROM nodes ORDER BY last_seen_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.NodeInfo
	for rows.Next() {
		var (
			n                     core.NodeInfo
			workersJSON, tagsJSON string
			lastSeenS             string
		)
		if err := rows.Scan(
			&n.ID, &n.Name, &n.Hostname, &n.OS, &n.Arch, &n.HomeDir, &n.DefaultWorkdir,
			&workersJSON, &tagsJSON, &n.RemoteAddr, &lastSeenS,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(workersJSON), &n.Workers)
		_ = json.Unmarshal([]byte(tagsJSON), &n.Tags)
		n.LastSeenAt, _ = time.Parse(time.RFC3339Nano, lastSeenS)
		n.Status = "offline"
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) DeleteNode(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM nodes WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
