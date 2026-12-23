package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func (s *Store) migrateTodoTables() error {
	schema := `
CREATE TABLE IF NOT EXISTS todos (
	id                TEXT PRIMARY KEY,
	title             TEXT NOT NULL,
	notes             TEXT NOT NULL DEFAULT '',
	status            TEXT NOT NULL DEFAULT 'todo',
	priority          TEXT NOT NULL DEFAULT 'normal',
	project_id        TEXT NOT NULL DEFAULT '',
	due_at            TEXT NOT NULL DEFAULT '',
	remind_at         TEXT NOT NULL DEFAULT '',
	reminded_at       TEXT NOT NULL DEFAULT '',
	source_type       TEXT NOT NULL DEFAULT '',
	source_ref        TEXT NOT NULL DEFAULT '',
	source_label      TEXT NOT NULL DEFAULT '',
	linked_session_id TEXT NOT NULL DEFAULT '',
	created_at        TEXT NOT NULL,
	updated_at        TEXT NOT NULL,
	completed_at      TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_todos_status ON todos(status, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_todos_project ON todos(project_id);
CREATE INDEX IF NOT EXISTS idx_todos_remind ON todos(status, remind_at);

CREATE TABLE IF NOT EXISTS todo_digest_log (
	slot_key TEXT PRIMARY KEY,
	sent_at  TEXT NOT NULL
);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate todo tables: %w", err)
	}
	return nil
}

const todoSelectColumns = `
	t.id, t.title, t.notes, t.status, t.priority, t.project_id,
	COALESCE(p.name, ''),
	t.due_at, t.remind_at, t.reminded_at,
	t.source_type, t.source_ref, t.source_label, t.linked_session_id,
	t.created_at, t.updated_at, t.completed_at`

func formatOptionalTime(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func parseOptionalTime(raw string) *time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return &t
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return &t
	}
	return nil
}

func scanTodo(rs rowScanner) (core.TodoItem, error) {
	var (
		it                        core.TodoItem
		statusS, priorityS        string
		dueS, remindS, remindedS  string
		createdS, updatedS, doneS string
	)
	err := rs.Scan(
		&it.ID, &it.Title, &it.Notes, &statusS, &priorityS, &it.ProjectID,
		&it.ProjectName,
		&dueS, &remindS, &remindedS,
		&it.SourceType, &it.SourceRef, &it.SourceLabel, &it.LinkedSessionID,
		&createdS, &updatedS, &doneS,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return core.TodoItem{}, ErrNotFound
		}
		return core.TodoItem{}, err
	}
	it.Status = core.NormalizeTodoStatus(statusS)
	it.Priority = core.NormalizeTodoPriority(priorityS)
	it.DueAt = parseOptionalTime(dueS)
	it.RemindAt = parseOptionalTime(remindS)
	it.RemindedAt = parseOptionalTime(remindedS)
	it.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdS)
	it.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedS)
	it.CompletedAt = parseOptionalTime(doneS)
	return it, nil
}

func (s *Store) CreateTodo(ctx context.Context, item core.TodoItem) error {
	now := time.Now().UTC()
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
	}
	if item.UpdatedAt.IsZero() {
		item.UpdatedAt = now
	}
	item.Status = core.NormalizeTodoStatus(string(item.Status))
	item.Priority = core.NormalizeTodoPriority(string(item.Priority))
	if item.Status == core.TodoStatusDone && item.CompletedAt == nil {
		t := now
		item.CompletedAt = &t
	}

	_, err := s.db.ExecContext(ctx, `
INSERT INTO todos (
	id, title, notes, status, priority, project_id,
	due_at, remind_at, reminded_at,
	source_type, source_ref, source_label, linked_session_id,
	created_at, updated_at, completed_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		item.ID, item.Title, item.Notes, string(item.Status), string(item.Priority), item.ProjectID,
		formatOptionalTime(item.DueAt), formatOptionalTime(item.RemindAt), formatOptionalTime(item.RemindedAt),
		item.SourceType, item.SourceRef, item.SourceLabel, item.LinkedSessionID,
		item.CreatedAt.UTC().Format(time.RFC3339Nano), item.UpdatedAt.UTC().Format(time.RFC3339Nano), formatOptionalTime(item.CompletedAt),
	)
	if err != nil {
		return fmt.Errorf("create todo %q: %w", item.ID, err)
	}
	return nil
}

func (s *Store) GetTodo(ctx context.Context, id string) (core.TodoItem, error) {
	row := s.rdb().QueryRowContext(ctx,
		`SELECT `+todoSelectColumns+` FROM todos t LEFT JOIN projects p ON t.project_id = p.id WHERE t.id = ?`,
		id,
	)
	return scanTodo(row)
}

func (s *Store) ListTodos(ctx context.Context, statusFilter, projectID string) ([]core.TodoItem, error) {
	var (
		conds []string
		args  []any
	)
	if sf := strings.TrimSpace(statusFilter); sf != "" && sf != "all" {
		if sf == "open" {
			conds = append(conds, `t.status != 'done'`)
		} else {
			conds = append(conds, `t.status = ?`)
			args = append(args, string(core.NormalizeTodoStatus(sf)))
		}
	}
	if pid := strings.TrimSpace(projectID); pid != "" {
		if pid == "__unassigned__" {
			conds = append(conds, `t.project_id = ''`)
		} else {
			conds = append(conds, `t.project_id = ?`)
			args = append(args, pid)
		}
	}

	q := `SELECT ` + todoSelectColumns + ` FROM todos t LEFT JOIN projects p ON t.project_id = p.id`
	if len(conds) > 0 {
		q += ` WHERE ` + strings.Join(conds, " AND ")
	}
	q += ` ORDER BY
		CASE t.status WHEN 'doing' THEN 0 WHEN 'todo' THEN 1 ELSE 2 END ASC,
		CASE t.priority WHEN 'high' THEN 0 ELSE 1 END ASC,
		CASE WHEN t.due_at != '' THEN 0 ELSE 1 END ASC,
		t.due_at ASC,
		t.updated_at DESC`

	rows, err := s.rdb().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list todos: %w", err)
	}
	defer rows.Close()

	out := make([]core.TodoItem, 0)
	for rows.Next() {
		it, err := scanTodo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Store) UpdateTodo(ctx context.Context, item core.TodoItem) error {
	item.UpdatedAt = time.Now().UTC()
	item.Status = core.NormalizeTodoStatus(string(item.Status))
	item.Priority = core.NormalizeTodoPriority(string(item.Priority))
	res, err := s.db.ExecContext(ctx, `
UPDATE todos SET
	title = ?, notes = ?, status = ?, priority = ?, project_id = ?,
	due_at = ?, remind_at = ?, reminded_at = ?,
	source_type = ?, source_ref = ?, source_label = ?, linked_session_id = ?,
	updated_at = ?, completed_at = ?
WHERE id = ?`,
		item.Title, item.Notes, string(item.Status), string(item.Priority), item.ProjectID,
		formatOptionalTime(item.DueAt), formatOptionalTime(item.RemindAt), formatOptionalTime(item.RemindedAt),
		item.SourceType, item.SourceRef, item.SourceLabel, item.LinkedSessionID,
		item.UpdatedAt.Format(time.RFC3339Nano), formatOptionalTime(item.CompletedAt),
		item.ID,
	)
	if err != nil {
		return fmt.Errorf("update todo %q: %w", item.ID, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteTodo(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM todos WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete todo %q: %w", id, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListDueTodoReminders returns open todos whose remind_at is <= now and that have not yet been reminded for that remind_at.
func (s *Store) ListDueTodoReminders(ctx context.Context, now time.Time) ([]core.TodoItem, error) {
	nowS := now.UTC().Format(time.RFC3339Nano)
	rows, err := s.rdb().QueryContext(ctx,
		`SELECT `+todoSelectColumns+`
		FROM todos t LEFT JOIN projects p ON t.project_id = p.id
		WHERE t.status != 'done' AND t.remind_at != '' AND t.remind_at <= ?
		  AND (t.reminded_at = '' OR t.reminded_at < t.remind_at)
		ORDER BY t.remind_at ASC`,
		nowS,
	)
	if err != nil {
		return nil, fmt.Errorf("list due todo reminders: %w", err)
	}
	defer rows.Close()

	var out []core.TodoItem
	for rows.Next() {
		it, err := scanTodo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// MarkTodoReminded records reminded_at so a per-item reminder fires at most once per scheduled remind_at.
func (s *Store) MarkTodoReminded(ctx context.Context, id string, remindedAt time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE todos SET reminded_at = ? WHERE id = ?`,
		remindedAt.UTC().Format(time.RFC3339Nano), id,
	)
	return err
}

// TryClaimTodoDigestSlot atomically claims a daily digest slot (e.g. "2026-12-18@10:00") so each slot fires at most once.
func (s *Store) TryClaimTodoDigestSlot(ctx context.Context, slotKey string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO todo_digest_log (slot_key, sent_at) VALUES (?, ?)`,
		slotKey, now.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return false, fmt.Errorf("claim todo digest slot %q: %w", slotKey, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ReleaseTodoDigestSlot removes a previously claimed slot key when delivery fails so subsequent ticks can retry.
func (s *Store) ReleaseTodoDigestSlot(ctx context.Context, slotKey string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM todo_digest_log WHERE slot_key = ?`, slotKey)
	return err
}
