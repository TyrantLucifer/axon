package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func (s *Store) migrateDelegationTables() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS delegations (
			id TEXT PRIMARY KEY,
			parent_session_id TEXT NOT NULL,
			child_session_id TEXT NOT NULL,
			preset_id TEXT NOT NULL DEFAULT '',
			preset_name TEXT NOT NULL DEFAULT '',
			preset_avatar TEXT NOT NULL DEFAULT '',
			worker TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '',
			task TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'running',
			result_summary TEXT NOT NULL DEFAULT '',
			error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			completed_at TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE INDEX IF NOT EXISTS idx_delegations_parent ON delegations(parent_session_id, created_at DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_delegations_child ON delegations(child_session_id);`,
		`CREATE INDEX IF NOT EXISTS idx_delegations_status ON delegations(status, created_at DESC);`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate delegation tables: %w", err)
		}
	}
	if err := s.ensureColumn("delegations", "batch_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("delegations", "routing_reason", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	for _, col := range []string{"request_id", "request_fingerprint", "dispatch_boot"} {
		if err := s.ensureColumn("delegations", col, "TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	if err := s.ensureColumn("delegations", "dispatch_at", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_delegations_request
		ON delegations(parent_session_id,request_id) WHERE request_id <> ''`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_delegations_batch ON delegations(batch_id, created_at ASC)`); err != nil {
		return fmt.Errorf("create idx_delegations_batch: %w", err)
	}
	return nil
}

func (s *Store) CreateDelegation(ctx context.Context, d core.DelegationTask) error {
	return s.insertDelegation(ctx, s.db, d, "", "")
}

func (s *Store) insertDelegation(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, d core.DelegationTask, requestID, fingerprint string) error {
	if d.CreatedAt.IsZero() {
		d.CreatedAt = time.Now().UTC()
	}
	if d.Status == "" {
		d.Status = "running"
	}
	comp := ""
	if d.CompletedAt != nil {
		comp = d.CompletedAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := db.ExecContext(ctx, `
INSERT INTO delegations (
	id, batch_id, parent_session_id, child_session_id, preset_id, preset_name, preset_avatar,
	worker, model, routing_reason, task, status, result_summary, error, created_at, completed_at, request_id, request_fingerprint
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.BatchID, d.ParentSessionID, d.ChildSessionID, d.PresetID, d.PresetName, d.PresetAvatar,
		d.Worker, d.Model, d.RoutingReason, d.Task, d.Status, d.ResultSummary, d.Error,
		d.CreatedAt.UTC().Format(time.RFC3339Nano), comp, requestID, fingerprint,
	)
	return err
}

func (s *Store) UpdateDelegation(ctx context.Context, d core.DelegationTask) error {
	comp := ""
	if d.CompletedAt != nil {
		comp = d.CompletedAt.UTC().Format(time.RFC3339Nano)
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE delegations SET
	status = ?, result_summary = ?, error = ?, completed_at = ?
WHERE id = ?`,
		d.Status, d.ResultSummary, d.Error, comp, d.ID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) GetDelegationByID(ctx context.Context, id string) (core.DelegationTask, error) {
	row := s.rdb().QueryRowContext(ctx, `
SELECT id, batch_id, parent_session_id, child_session_id, preset_id, preset_name, preset_avatar,
       worker, model, routing_reason, task, status, result_summary, error, created_at, completed_at
FROM delegations WHERE id = ? LIMIT 1`, id)
	return scanDelegation(row)
}

func (s *Store) GetDelegationByChild(ctx context.Context, childSessionID string) (core.DelegationTask, error) {
	row := s.rdb().QueryRowContext(ctx, `
SELECT id, batch_id, parent_session_id, child_session_id, preset_id, preset_name, preset_avatar,
       worker, model, routing_reason, task, status, result_summary, error, created_at, completed_at
FROM delegations WHERE child_session_id = ? LIMIT 1`, childSessionID)
	return scanDelegation(row)
}

func (s *Store) CountActiveDelegationsByParent(ctx context.Context, parentSessionID string) (int, error) {
	var count int
	err := s.rdb().QueryRowContext(ctx, `
SELECT COUNT(*) FROM delegations
WHERE parent_session_id = ?
  AND status IN ('pending','dispatching','running','deferred','retry_wait')`, parentSessionID).Scan(&count)
	return count, err
}

func (s *Store) ListDelegationsByBatch(ctx context.Context, batchID string) ([]core.DelegationTask, error) {
	if batchID == "" {
		return nil, nil
	}
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, batch_id, parent_session_id, child_session_id, preset_id, preset_name, preset_avatar,
       worker, model, routing_reason, task, status, result_summary, error, created_at, completed_at
FROM delegations
WHERE batch_id = ?
ORDER BY created_at ASC`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.DelegationTask
	for rows.Next() {
		item, err := scanDelegation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) ListDelegationsByParent(ctx context.Context, parentSessionID string, limit int) ([]core.DelegationTask, error) {
	if limit <= 0 {
		limit = 30
	}
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, batch_id, parent_session_id, child_session_id, preset_id, preset_name, preset_avatar,
       worker, model, routing_reason, task, status, result_summary, error, created_at, completed_at
FROM delegations
WHERE parent_session_id = ?
ORDER BY created_at DESC LIMIT ?`, parentSessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.DelegationTask
	for rows.Next() {
		item, err := scanDelegation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) ListActiveDelegations(ctx context.Context, limit int) ([]core.DelegationTask, error) {
	if limit <= 0 {
		limit = 16
	}
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, batch_id, parent_session_id, child_session_id, preset_id, preset_name, preset_avatar,
       worker, model, routing_reason, task, status, result_summary, error, created_at, completed_at
FROM delegations
WHERE status IN ('running','pending','deferred','dispatching','retry_wait')
ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.DelegationTask
	for rows.Next() {
		item, err := scanDelegation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func scanDelegation(rs rowScanner) (core.DelegationTask, error) {
	var (
		d         core.DelegationTask
		createdS  string
		completeS string
	)
	err := rs.Scan(
		&d.ID, &d.BatchID, &d.ParentSessionID, &d.ChildSessionID, &d.PresetID, &d.PresetName, &d.PresetAvatar,
		&d.Worker, &d.Model, &d.RoutingReason, &d.Task, &d.Status, &d.ResultSummary, &d.Error,
		&createdS, &completeS,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return core.DelegationTask{}, ErrNotFound
		}
		return core.DelegationTask{}, err
	}
	d.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdS)
	if completeS != "" {
		if t, err := time.Parse(time.RFC3339Nano, completeS); err == nil {
			d.CompletedAt = &t
		}
	}
	return d, nil
}
