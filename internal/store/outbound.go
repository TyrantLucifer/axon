package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

var (
	ErrApprovalNotPending = errors.New("outbound approval is not pending or already consumed")
	ErrApprovalExpired    = errors.New("outbound approval has expired")
	ErrApprovalMismatch   = errors.New("outbound approval payload digest mismatch")
)

func (s *Store) migrateOutboundTables() error {
	schema := `
CREATE TABLE IF NOT EXISTS outbound_approvals (
	id                   TEXT PRIMARY KEY,
	payload_sha256       TEXT NOT NULL,
	idempotency_key      TEXT NOT NULL DEFAULT '',
	request_json         TEXT NOT NULL,
	caller_type          TEXT NOT NULL DEFAULT '',
	caller_session_id    TEXT NOT NULL DEFAULT '',
	caller_session_title TEXT NOT NULL DEFAULT '',
	identity             TEXT NOT NULL,
	adapter              TEXT NOT NULL DEFAULT '',
	target_type          TEXT NOT NULL DEFAULT '',
	target_id            TEXT NOT NULL DEFAULT '',
	target_name          TEXT NOT NULL DEFAULT '',
	reason               TEXT NOT NULL DEFAULT '',
	status               TEXT NOT NULL,
	approval_card_msg_id TEXT NOT NULL DEFAULT '',
	sent_message_id      TEXT NOT NULL DEFAULT '',
	error_message        TEXT NOT NULL DEFAULT '',
	expires_at           TEXT NOT NULL,
	created_at           TEXT NOT NULL,
	updated_at           TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_outbound_approvals_status_created ON outbound_approvals(status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_outbound_approvals_expires ON outbound_approvals(expires_at);

CREATE TABLE IF NOT EXISTS outbound_audit (
	id                TEXT PRIMARY KEY,
	approval_id       TEXT NOT NULL DEFAULT '',
	idempotency_key   TEXT NOT NULL DEFAULT '',
	caller_type       TEXT NOT NULL DEFAULT '',
	caller_session_id TEXT NOT NULL DEFAULT '',
	identity          TEXT NOT NULL,
	adapter           TEXT NOT NULL DEFAULT '',
	target_type       TEXT NOT NULL DEFAULT '',
	target_id         TEXT NOT NULL DEFAULT '',
	target_name       TEXT NOT NULL DEFAULT '',
	reply_to          TEXT NOT NULL DEFAULT '',
	format            TEXT NOT NULL DEFAULT '',
	payload_sha256    TEXT NOT NULL DEFAULT '',
	content_preview   TEXT NOT NULL DEFAULT '',
	status            TEXT NOT NULL,
	sent_message_id   TEXT NOT NULL DEFAULT '',
	error_message     TEXT NOT NULL DEFAULT '',
	duration_ms       INTEGER NOT NULL DEFAULT 0,
	created_at        TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_outbound_audit_created ON outbound_audit(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_outbound_audit_idem ON outbound_audit(idempotency_key, status, created_at DESC);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate outbound tables: %w", err)
	}
	if err := s.ensureColumn("outbound_approvals", "idempotency_key", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_outbound_approvals_idem ON outbound_approvals(idempotency_key, status, expires_at)`); err != nil {
		return fmt.Errorf("create idx_outbound_approvals_idem: %w", err)
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_outbound_approvals_card_msg ON outbound_approvals(approval_card_msg_id)`); err != nil {
		return fmt.Errorf("create idx_outbound_approvals_card_msg: %w", err)
	}
	return nil
}

func (s *Store) CreateOutboundApproval(ctx context.Context, a core.OutboundApproval) error {
	now := time.Now().UTC()
	if a.CreatedAt.IsZero() {
		a.CreatedAt = now
	}
	if a.UpdatedAt.IsZero() {
		a.UpdatedAt = a.CreatedAt
	}
	if a.Status == "" {
		a.Status = core.OutboundStatusPendingApproval
	}
	reqRaw, err := json.Marshal(a.Request)
	if err != nil {
		return fmt.Errorf("marshal approval request: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
INSERT INTO outbound_approvals (
	id, payload_sha256, idempotency_key, request_json, caller_type, caller_session_id, caller_session_title,
	identity, adapter, target_type, target_id, target_name, reason,
	status, approval_card_msg_id, sent_message_id, error_message, expires_at, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.PayloadSHA256, strings.TrimSpace(a.IdempotencyKey), string(reqRaw), a.CallerType, a.CallerSessionID, a.CallerSessionTitle,
		string(a.Identity), a.Adapter, a.TargetType, a.TargetID, a.TargetName, a.Reason,
		a.Status, a.ApprovalCardMsgID, a.SentMessageID, a.ErrorMessage,
		a.ExpiresAt.UTC().Format(time.RFC3339Nano),
		a.CreatedAt.UTC().Format(time.RFC3339Nano),
		a.UpdatedAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("insert outbound approval: %w", err)
	}
	return nil
}

func (s *Store) SetOutboundApprovalCardMsgID(ctx context.Context, id, cardMsgID string) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE outbound_approvals SET approval_card_msg_id = ?, updated_at = ? WHERE id = ?`,
		strings.TrimSpace(cardMsgID), time.Now().UTC().Format(time.RFC3339Nano), strings.TrimSpace(id))
	return err
}

func scanOutboundApproval(row interface{ Scan(...any) error }) (core.OutboundApproval, error) {
	var (
		a                                 core.OutboundApproval
		reqJSON, identity                 string
		expiresStr, createdStr, updatedAt string
	)
	if err := row.Scan(
		&a.ID, &a.PayloadSHA256, &a.IdempotencyKey, &reqJSON, &a.CallerType, &a.CallerSessionID, &a.CallerSessionTitle,
		&identity, &a.Adapter, &a.TargetType, &a.TargetID, &a.TargetName, &a.Reason,
		&a.Status, &a.ApprovalCardMsgID, &a.SentMessageID, &a.ErrorMessage,
		&expiresStr, &createdStr, &updatedAt,
	); err != nil {
		return core.OutboundApproval{}, err
	}
	a.Identity = core.OutboundIdentity(identity)
	_ = json.Unmarshal([]byte(reqJSON), &a.Request)
	a.ExpiresAt, _ = time.Parse(time.RFC3339Nano, expiresStr)
	a.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	a.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedAt)
	return a, nil
}

const outboundApprovalSelectCols = `
id, payload_sha256, idempotency_key, request_json, caller_type, caller_session_id, caller_session_title,
identity, adapter, target_type, target_id, target_name, reason,
status, approval_card_msg_id, sent_message_id, error_message, expires_at, created_at, updated_at`

func (s *Store) FindActiveApprovalByIdempotencyKey(ctx context.Context, idempotencyKey string, now time.Time) (core.OutboundApproval, bool, error) {
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if idempotencyKey == "" {
		return core.OutboundApproval{}, false, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	row := s.rdb().QueryRowContext(ctx,
		`SELECT `+outboundApprovalSelectCols+` FROM outbound_approvals
		 WHERE idempotency_key = ? AND status IN (?, ?) AND expires_at > ?
		 ORDER BY created_at DESC LIMIT 1`,
		idempotencyKey, core.OutboundStatusPendingApproval, core.OutboundStatusSending, now.UTC().Format(time.RFC3339Nano))
	a, err := scanOutboundApproval(row)
	if errors.Is(err, sql.ErrNoRows) {
		return core.OutboundApproval{}, false, nil
	}
	if err != nil {
		return core.OutboundApproval{}, false, err
	}
	return a, true, nil
}

func (s *Store) IsOutboundApprovalCardMessage(ctx context.Context, messageID string) (bool, error) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return false, nil
	}
	var count int
	err := s.rdb().QueryRowContext(ctx,
		`SELECT COUNT(1) FROM outbound_approvals WHERE approval_card_msg_id = ?`, messageID).Scan(&count)
	return count > 0, err
}

func (s *Store) GetOutboundApproval(ctx context.Context, id string) (core.OutboundApproval, error) {
	row := s.rdb().QueryRowContext(ctx, `SELECT `+outboundApprovalSelectCols+` FROM outbound_approvals WHERE id = ?`, strings.TrimSpace(id))
	a, err := scanOutboundApproval(row)
	if errors.Is(err, sql.ErrNoRows) {
		return core.OutboundApproval{}, ErrNotFound
	}
	if err != nil {
		return core.OutboundApproval{}, fmt.Errorf("get outbound approval: %w", err)
	}
	return a, nil
}

func (s *Store) ListOutboundApprovals(ctx context.Context, statusFilter string, limit int) ([]core.OutboundApproval, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	statusFilter = strings.TrimSpace(statusFilter)
	var (
		rows *sql.Rows
		err  error
	)
	if statusFilter != "" && statusFilter != "all" {
		rows, err = s.rdb().QueryContext(ctx,
			`SELECT `+outboundApprovalSelectCols+` FROM outbound_approvals WHERE status = ? ORDER BY created_at DESC LIMIT ?`,
			statusFilter, limit)
	} else {
		rows, err = s.rdb().QueryContext(ctx,
			`SELECT `+outboundApprovalSelectCols+` FROM outbound_approvals ORDER BY created_at DESC LIMIT ?`,
			limit)
	}
	if err != nil {
		return nil, fmt.Errorf("list outbound approvals: %w", err)
	}
	defer rows.Close()
	out := make([]core.OutboundApproval, 0)
	for rows.Next() {
		a, scanErr := scanOutboundApproval(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CountPendingOutboundApprovals counts unexpired pending outbound approvals.
func (s *Store) CountPendingOutboundApprovals(ctx context.Context, now time.Time) (int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var n int
	err := s.rdb().QueryRowContext(ctx,
		`SELECT COUNT(1) FROM outbound_approvals WHERE status = ? AND expires_at > ?`,
		core.OutboundStatusPendingApproval, now.UTC().Format(time.RFC3339Nano)).Scan(&n)
	return n, err
}

// ClaimOutboundApproval atomically transitions a pending approval to "sending" only if it is
// still pending, unexpired, and matches expectedSHA256 (when non-empty).
func (s *Store) ClaimOutboundApproval(ctx context.Context, id, expectedSHA256 string, now time.Time) (core.OutboundApproval, error) {
	id = strings.TrimSpace(id)
	expectedSHA256 = strings.TrimSpace(expectedSHA256)
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := now.UTC().Format(time.RFC3339Nano)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return core.OutboundApproval{}, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx, `SELECT `+outboundApprovalSelectCols+` FROM outbound_approvals WHERE id = ?`, id)
	a, err := scanOutboundApproval(row)
	if errors.Is(err, sql.ErrNoRows) {
		return core.OutboundApproval{}, ErrNotFound
	}
	if err != nil {
		return core.OutboundApproval{}, err
	}
	if a.Status != core.OutboundStatusPendingApproval {
		return a, ErrApprovalNotPending
	}
	if !a.ExpiresAt.IsZero() && !now.Before(a.ExpiresAt) {
		_, _ = tx.ExecContext(ctx, `UPDATE outbound_approvals SET status = ?, updated_at = ? WHERE id = ? AND status = ?`,
			core.OutboundStatusExpired, nowStr, id, core.OutboundStatusPendingApproval)
		_ = tx.Commit()
		a.Status = core.OutboundStatusExpired
		return a, ErrApprovalExpired
	}
	if expectedSHA256 != "" && a.PayloadSHA256 != expectedSHA256 {
		return a, ErrApprovalMismatch
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE outbound_approvals SET status = ?, updated_at = ? WHERE id = ? AND status = ?`,
		core.OutboundStatusSending, nowStr, id, core.OutboundStatusPendingApproval)
	if err != nil {
		return core.OutboundApproval{}, err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return a, ErrApprovalNotPending
	}
	if err := tx.Commit(); err != nil {
		return core.OutboundApproval{}, err
	}
	a.Status = core.OutboundStatusSending
	a.UpdatedAt = now
	return a, nil
}

// FinishOutboundApproval records the terminal state of a claimed outbound approval.
func (s *Store) FinishOutboundApproval(ctx context.Context, id, status, sentMessageID, errMsg string) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE outbound_approvals
SET status = ?, sent_message_id = ?, error_message = ?, updated_at = ?
WHERE id = ?`,
		strings.TrimSpace(status),
		strings.TrimSpace(sentMessageID),
		strings.TrimSpace(errMsg),
		time.Now().UTC().Format(time.RFC3339Nano),
		strings.TrimSpace(id),
	)
	return err
}

// RejectOutboundApproval atomically transitions a pending approval to "rejected".
func (s *Store) RejectOutboundApproval(ctx context.Context, id, reason string, now time.Time) (core.OutboundApproval, error) {
	id = strings.TrimSpace(id)
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := now.UTC().Format(time.RFC3339Nano)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return core.OutboundApproval{}, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx, `SELECT `+outboundApprovalSelectCols+` FROM outbound_approvals WHERE id = ?`, id)
	a, err := scanOutboundApproval(row)
	if errors.Is(err, sql.ErrNoRows) {
		return core.OutboundApproval{}, ErrNotFound
	}
	if err != nil {
		return core.OutboundApproval{}, err
	}
	if a.Status != core.OutboundStatusPendingApproval {
		return a, ErrApprovalNotPending
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE outbound_approvals SET status = ?, error_message = ?, updated_at = ? WHERE id = ? AND status = ?`,
		core.OutboundStatusRejected, strings.TrimSpace(reason), nowStr, id, core.OutboundStatusPendingApproval)
	if err != nil {
		return core.OutboundApproval{}, err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return a, ErrApprovalNotPending
	}
	if err := tx.Commit(); err != nil {
		return core.OutboundApproval{}, err
	}
	a.Status = core.OutboundStatusRejected
	a.ErrorMessage = strings.TrimSpace(reason)
	a.UpdatedAt = now
	return a, nil
}

func (s *Store) AppendOutboundAudit(ctx context.Context, rec core.OutboundAuditRecord) error {
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO outbound_audit (
	id, approval_id, idempotency_key, caller_type, caller_session_id,
	identity, adapter, target_type, target_id, target_name,
	reply_to, format, payload_sha256, content_preview,
	status, sent_message_id, error_message, duration_ms, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.ID, rec.ApprovalID, rec.IdempotencyKey, rec.CallerType, rec.CallerSessionID,
		string(rec.Identity), rec.Adapter, rec.TargetType, rec.TargetID, rec.TargetName,
		rec.ReplyTo, string(rec.Format), rec.PayloadSHA256, rec.ContentPreview,
		rec.Status, rec.SentMessageID, rec.ErrorMessage, rec.DurationMs,
		rec.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("insert outbound audit: %w", err)
	}
	return nil
}

func (s *Store) FindRecentSentAuditByIdempotencyKey(ctx context.Context, idempotencyKey string, since time.Time) (core.OutboundAuditRecord, bool, error) {
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if idempotencyKey == "" {
		return core.OutboundAuditRecord{}, false, nil
	}
	row := s.rdb().QueryRowContext(ctx, `
SELECT id, approval_id, idempotency_key, caller_type, caller_session_id,
       identity, adapter, target_type, target_id, target_name,
       reply_to, format, payload_sha256, content_preview,
       status, sent_message_id, error_message, duration_ms, created_at
FROM outbound_audit
WHERE idempotency_key = ? AND status = ? AND created_at >= ?
ORDER BY created_at DESC LIMIT 1`,
		idempotencyKey, core.OutboundStatusSent, since.UTC().Format(time.RFC3339Nano))
	rec, err := scanOutboundAudit(row)
	if errors.Is(err, sql.ErrNoRows) {
		return core.OutboundAuditRecord{}, false, nil
	}
	if err != nil {
		return core.OutboundAuditRecord{}, false, err
	}
	return rec, true, nil
}

func (s *Store) ListOutboundAudit(ctx context.Context, limit int) ([]core.OutboundAuditRecord, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, approval_id, idempotency_key, caller_type, caller_session_id,
       identity, adapter, target_type, target_id, target_name,
       reply_to, format, payload_sha256, content_preview,
       status, sent_message_id, error_message, duration_ms, created_at
FROM outbound_audit
ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list outbound audit: %w", err)
	}
	defer rows.Close()
	out := make([]core.OutboundAuditRecord, 0)
	for rows.Next() {
		rec, scanErr := scanOutboundAudit(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func scanOutboundAudit(row interface{ Scan(...any) error }) (core.OutboundAuditRecord, error) {
	var (
		rec                    core.OutboundAuditRecord
		identity, format, tsAt string
	)
	if err := row.Scan(
		&rec.ID, &rec.ApprovalID, &rec.IdempotencyKey, &rec.CallerType, &rec.CallerSessionID,
		&identity, &rec.Adapter, &rec.TargetType, &rec.TargetID, &rec.TargetName,
		&rec.ReplyTo, &format, &rec.PayloadSHA256, &rec.ContentPreview,
		&rec.Status, &rec.SentMessageID, &rec.ErrorMessage, &rec.DurationMs, &tsAt,
	); err != nil {
		return core.OutboundAuditRecord{}, err
	}
	rec.Identity = core.OutboundIdentity(identity)
	rec.Format = core.OutboundFormat(format)
	rec.CreatedAt, _ = time.Parse(time.RFC3339Nano, tsAt)
	return rec, nil
}
