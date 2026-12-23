package store

import (
	"context"
	"database/sql"
	"errors"
)

// The batch row is also the callback outbox. Results are immutable once all
// children are terminal, so the prompt can be rebuilt without duplicating tasks.
func (s *Store) migrateDelegationBatches() error {
	_, err := s.db.Exec(`
 CREATE TABLE IF NOT EXISTS delegation_batches (
 batch_id TEXT PRIMARY KEY,
 parent_session_id TEXT NOT NULL,
 sealed INTEGER NOT NULL DEFAULT 0,
 state TEXT NOT NULL DEFAULT 'waiting',
 owner TEXT NOT NULL DEFAULT '',
 attempts INTEGER NOT NULL DEFAULT 0,
 reported INTEGER NOT NULL DEFAULT 0,
 last_error TEXT NOT NULL DEFAULT ''
 );
 CREATE INDEX IF NOT EXISTS idx_batches_state ON delegation_batches(state);
 `)
	return err
}

type DelegationBatch struct {
	ID, ParentID, State, Owner string
	Reported                   int
}

func (s *Store) UnfinishedBatches(ctx context.Context) ([]DelegationBatch, error) {
	rows, err := s.rdb().QueryContext(ctx, `SELECT batch_id,parent_session_id,state,owner,reported
 FROM delegation_batches WHERE state IN ('waiting','ready','sending','accepted') ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batches []DelegationBatch
	for rows.Next() {
		var b DelegationBatch
		if err := rows.Scan(&b.ID, &b.ParentID, &b.State, &b.Owner, &b.Reported); err != nil {
			return nil, err
		}
		batches = append(batches, b)
	}
	return batches, rows.Err()
}

// Seal only after the parent released the batch. Unknown statuses are never
// treated as terminal. A duplicate check cannot reopen a delivered callback.
func (s *Store) SealDelegationBatch(ctx context.Context, id, parent string, super bool) (bool, error) {
	_, err := s.db.ExecContext(ctx, `INSERT INTO delegation_batches(batch_id,parent_session_id,sealed)
 VALUES(?,?,1) ON CONFLICT(batch_id) DO UPDATE SET sealed=1
 WHERE parent_session_id=excluded.parent_session_id AND sealed=0`, id, parent)
	if err != nil {
		return false, err
	}
	state := "ready"
	if !super {
		state = "done"
	}
	var ready string
	err = s.db.QueryRowContext(ctx, `UPDATE delegation_batches SET state=?
 WHERE batch_id=? AND parent_session_id=? AND sealed=1 AND state IN ('waiting','ready')
 AND EXISTS (SELECT 1 FROM delegations WHERE batch_id=?)
 AND NOT EXISTS (SELECT 1 FROM delegations WHERE batch_id=? AND status NOT IN ('completed','failed','cancelled'))
 RETURNING state`, state, id, parent, id, id).Scan(&ready)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return ready == "ready", err
}

// AdvanceCallback is a conditional transition, including the owner on which
// the decision was based. A stale worker cannot acknowledge a later attempt.
func (s *Store) AdvanceCallback(ctx context.Context, id, from, owner, to, nextOwner, detail string) (bool, error) {
	r, err := s.db.ExecContext(ctx, `UPDATE delegation_batches SET state=?,owner=?,last_error=?
 WHERE batch_id=? AND state=? AND owner=?`, to, nextOwner, detail, id, from, owner)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}

func (s *Store) RecordCallbackFailure(ctx context.Context, id, detail string) (bool, error) {
	var attempts int
	err := s.db.QueryRowContext(ctx, `UPDATE delegation_batches SET attempts=attempts+1,last_error=?
 WHERE batch_id=? AND state='ready' RETURNING attempts`, detail, id).Scan(&attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return attempts >= 3, err
}

func (s *Store) FinishCallback(ctx context.Context, id, owner string, success bool) error {
	state := "failed"
	if success {
		state = "done"
	}
	_, err := s.db.ExecContext(ctx, `UPDATE delegation_batches SET state=? WHERE batch_id=? AND owner=? AND state IN ('sending','accepted')`, state, id, owner)
	return err
}

// Remember how many terminal children the last persisted progress event covered.
func (s *Store) MarkBatchProgress(ctx context.Context, id string, done int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE delegation_batches SET reported=? WHERE batch_id=? AND reported<?`, done, id, done)
	return err
}
