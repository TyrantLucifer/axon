package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

// AdmitDelegation publishes the batch barrier and the pending work in a single commit.
func (s *Store) AdmitDelegation(ctx context.Context, d core.DelegationTask, requestID, fingerprint string, sealed bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO delegation_batches(batch_id,parent_session_id,sealed) VALUES(?,?,?)`, d.BatchID, d.ParentSessionID, sealed)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		var open bool
		if err = tx.QueryRowContext(ctx, `SELECT sealed=0 AND parent_session_id=? FROM delegation_batches WHERE batch_id=?`, d.ParentSessionID, d.BatchID).Scan(&open); err != nil {
			return err
		}
		if sealed || !open {
			return fmt.Errorf("delegation batch %s is already sealed", d.BatchID)
		}
	}
	if err = s.insertDelegation(ctx, tx, d, requestID, fingerprint); err != nil {
		return err
	}
	return tx.Commit()
}

// ExistingDelegation scopes caller keys to the parent. Without a key, only coalesce
// still-deferred duplicates inside the very same spawning turn.
func (s *Store) ExistingDelegation(ctx context.Context, parentID, batchID, requestID, fingerprint string) (core.DelegationTask, error) {
	var childID, stored string
	var err error
	if requestID != "" {
		err = s.rdb().QueryRowContext(ctx, `SELECT child_session_id, request_fingerprint FROM delegations WHERE parent_session_id=? AND request_id=?`, parentID, requestID).Scan(&childID, &stored)
	} else if batchID != "" {
		err = s.rdb().QueryRowContext(ctx, `SELECT child_session_id,request_fingerprint FROM delegations WHERE batch_id=? AND parent_session_id=? AND status='deferred' AND request_id='' AND request_fingerprint=? LIMIT 1`, batchID, parentID, fingerprint).Scan(&childID, &stored)
	} else {
		return core.DelegationTask{}, ErrNotFound
	}
	if errors.Is(err, sql.ErrNoRows) {
		return core.DelegationTask{}, ErrNotFound
	}
	if err != nil {
		return core.DelegationTask{}, err
	}
	if stored != fingerprint {
		return core.DelegationTask{}, fmt.Errorf("request_id already used for a different delegation")
	}
	return s.GetDelegationByChild(ctx, childID)
}

// ClaimDelegation reserves an unstarted task. Only BeginDelegation may
// cross the boundary after which external effects are possible.
func (s *Store) ClaimDelegation(ctx context.Context, id, bootID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE delegations SET status='dispatching',dispatch_boot=?,dispatch_at=?
        WHERE id=? AND (status IN ('pending','deferred','retry_wait') OR (status='dispatching' AND dispatch_boot<>?))`, bootID, time.Now().Unix(), id, bootID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) BeginDelegation(ctx context.Context, id, bootID string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE delegations SET status='running',dispatch_at=?
 WHERE id=? AND dispatch_boot=? AND status='dispatching'`, time.Now().Unix(), id, bootID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("lost delegation reservation %s", id)
	}
	return nil
}

// ResolveDelegation prevents a late callback or concurrent watchdog from
// replacing a terminal result. Only a proven pre-dispatch refusal can requeue.
func (s *Store) ResolveDelegation(ctx context.Context, d core.DelegationTask) (bool, error) {
	comp := ""
	if d.CompletedAt != nil {
		comp = d.CompletedAt.UTC().Format(time.RFC3339Nano)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE delegations SET status=?,result_summary=?,error=?,completed_at=? WHERE id=? AND status IN ('dispatching','running')`, d.Status, d.ResultSummary, d.Error, comp, d.ID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// CancelDelegation atomically transitions any non-terminal delegation to cancelled
// without overwriting an already completed or failed result.
func (s *Store) CancelDelegation(ctx context.Context, id, reason string) (bool, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `
UPDATE delegations
SET status = 'cancelled', error = ?, completed_at = ?
WHERE id = ? AND status IN ('pending','deferred','retry_wait','dispatching','running')`,
		reason, now, id,
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// DelegationsToReconcile includes all unclaimed work, old-process claims, and
// current-process claims past the startup grace interval. Check live slots before acting.
func (s *Store) DelegationsToReconcile(ctx context.Context, bootID string) ([]core.DelegationTask, error) {
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, batch_id, parent_session_id, child_session_id, preset_id, preset_name, preset_avatar,
       worker, model, routing_reason, task, status, result_summary, error, created_at, completed_at
FROM delegations WHERE status IN ('pending','deferred','retry_wait')
 OR (status='dispatching' AND dispatch_boot<>?) OR (status='running' AND (dispatch_boot<>? OR dispatch_at<?))
ORDER BY created_at ASC`, bootID, bootID, time.Now().Add(-time.Minute).Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.DelegationTask
	for rows.Next() {
		d, err := scanDelegation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
