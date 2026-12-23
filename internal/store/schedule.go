package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func (s *Store) migrateScheduleTables() error {
	schema := `
CREATE TABLE IF NOT EXISTS scheduled_tasks (
	id              TEXT PRIMARY KEY,
	name            TEXT NOT NULL,
	prompt          TEXT NOT NULL,
	project_id      TEXT NOT NULL DEFAULT '',
	worker          TEXT NOT NULL DEFAULT 'pi',
	model           TEXT NOT NULL DEFAULT '',
	thinking        TEXT NOT NULL DEFAULT '',
	kind            TEXT NOT NULL DEFAULT 'cron',
	cron_expr       TEXT NOT NULL DEFAULT '',
	run_at          TEXT NOT NULL DEFAULT '',
	timezone        TEXT NOT NULL DEFAULT 'Asia/Shanghai',
	enabled         INTEGER NOT NULL DEFAULT 1,
	skip_if_running INTEGER NOT NULL DEFAULT 1,
	timeout_sec     INTEGER NOT NULL DEFAULT 900,
	notify_mode     TEXT NOT NULL DEFAULT 'always',
	notify_chat_id  TEXT NOT NULL DEFAULT '',
	notify_target   TEXT NOT NULL DEFAULT '',
	next_run_at     TEXT NOT NULL DEFAULT '',
	last_run_at     TEXT NOT NULL DEFAULT '',
	last_status     TEXT NOT NULL DEFAULT '',
	last_session_id TEXT NOT NULL DEFAULT '',
	last_error      TEXT NOT NULL DEFAULT '',
	run_count       INTEGER NOT NULL DEFAULT 0,
	created_at      TEXT NOT NULL,
	updated_at      TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_sched_tasks_enabled_next ON scheduled_tasks(enabled, next_run_at);

CREATE TABLE IF NOT EXISTS scheduled_task_runs (
	id          TEXT PRIMARY KEY,
	task_id     TEXT NOT NULL,
	task_name   TEXT NOT NULL DEFAULT '',
	trigger     TEXT NOT NULL DEFAULT 'cron',
	status      TEXT NOT NULL DEFAULT 'running',
	session_id  TEXT NOT NULL DEFAULT '',
	worker      TEXT NOT NULL DEFAULT '',
	summary     TEXT NOT NULL DEFAULT '',
	error       TEXT NOT NULL DEFAULT '',
	duration_ms INTEGER NOT NULL DEFAULT 0,
	started_at  TEXT NOT NULL,
	finished_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_sched_runs_task_started ON scheduled_task_runs(task_id, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_sched_runs_started ON scheduled_task_runs(started_at DESC);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate schedule tables: %w", err)
	}
	return nil
}

func (s *Store) UpsertScheduledTask(ctx context.Context, t core.ScheduledTask) error {
	now := time.Now().UTC()
	if t.CreatedAt.IsZero() {
		t.CreatedAt = now
	}
	t.UpdatedAt = now

	_, err := s.db.ExecContext(ctx, `
INSERT INTO scheduled_tasks (
	id, name, prompt, project_id, worker, model, thinking, kind, cron_expr, run_at,
	timezone, enabled, skip_if_running, timeout_sec, notify_mode, notify_chat_id, notify_target,
	next_run_at, last_run_at, last_status, last_session_id, last_error, run_count, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	name=excluded.name,
	prompt=excluded.prompt,
	project_id=excluded.project_id,
	worker=excluded.worker,
	model=excluded.model,
	thinking=excluded.thinking,
	kind=excluded.kind,
	cron_expr=excluded.cron_expr,
	run_at=excluded.run_at,
	timezone=excluded.timezone,
	enabled=excluded.enabled,
	skip_if_running=excluded.skip_if_running,
	timeout_sec=excluded.timeout_sec,
	notify_mode=excluded.notify_mode,
	notify_chat_id=excluded.notify_chat_id,
	notify_target=excluded.notify_target,
	next_run_at=excluded.next_run_at,
	last_run_at=excluded.last_run_at,
	last_status=excluded.last_status,
	last_session_id=excluded.last_session_id,
	last_error=excluded.last_error,
	run_count=excluded.run_count,
	updated_at=excluded.updated_at
`,
		t.ID, t.Name, t.Prompt, t.ProjectID, t.Worker, t.Model, t.Thinking,
		string(t.Kind), t.CronExpr, formatOptTime(t.RunAt),
		t.Timezone, boolToInt(t.Enabled), boolToInt(t.SkipIfRunning), t.TimeoutSec,
		string(t.NotifyMode), t.NotifyChatID, t.NotifyTarget,
		formatOptTime(t.NextRunAt), formatOptTime(t.LastRunAt), string(t.LastStatus),
		t.LastSessionID, t.LastError, t.RunCount,
		t.CreatedAt.UTC().Format(time.RFC3339Nano), t.UpdatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) GetScheduledTask(ctx context.Context, id string) (core.ScheduledTask, error) {
	row := s.rdb().QueryRowContext(ctx, `
SELECT id, name, prompt, project_id, worker, model, thinking, kind, cron_expr, run_at,
       timezone, enabled, skip_if_running, timeout_sec, notify_mode, notify_chat_id, notify_target,
       next_run_at, last_run_at, last_status, last_session_id, last_error, run_count, created_at, updated_at
FROM scheduled_tasks WHERE id = ?`, id)
	return scanScheduledTask(row)
}

func (s *Store) ListScheduledTasks(ctx context.Context) ([]core.ScheduledTask, error) {
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, name, prompt, project_id, worker, model, thinking, kind, cron_expr, run_at,
       timezone, enabled, skip_if_running, timeout_sec, notify_mode, notify_chat_id, notify_target,
       next_run_at, last_run_at, last_status, last_session_id, last_error, run_count, created_at, updated_at
FROM scheduled_tasks
ORDER BY enabled DESC, CASE WHEN next_run_at = '' THEN 1 ELSE 0 END ASC, next_run_at ASC, created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]core.ScheduledTask, 0)
	for rows.Next() {
		t, err := scanScheduledTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) DeleteScheduledTask(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM scheduled_task_runs WHERE task_id = ?`, id); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM scheduled_tasks WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) InsertScheduledTaskRun(ctx context.Context, r core.ScheduledTaskRun) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO scheduled_task_runs (
	id, task_id, task_name, trigger, status, session_id, worker, summary, error, duration_ms, started_at, finished_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	status=excluded.status,
	session_id=excluded.session_id,
	worker=excluded.worker,
	summary=excluded.summary,
	error=excluded.error,
	duration_ms=excluded.duration_ms,
	finished_at=excluded.finished_at
`,
		r.ID, r.TaskID, r.TaskName, r.Trigger, string(r.Status),
		r.SessionID, r.Worker, r.Summary, r.Error, r.DurationMs,
		r.StartedAt.UTC().Format(time.RFC3339Nano), formatOptTime(r.FinishedAt),
	)
	return err
}

func (s *Store) ListScheduledTaskRuns(ctx context.Context, taskID string, limit int) ([]core.ScheduledTaskRun, error) {
	if limit <= 0 {
		limit = 30
	}
	var (
		rows *sql.Rows
		err  error
	)
	if strings.TrimSpace(taskID) != "" {
		rows, err = s.rdb().QueryContext(ctx, `
SELECT id, task_id, task_name, trigger, status, session_id, worker, summary, error, duration_ms, started_at, finished_at
FROM scheduled_task_runs
WHERE task_id = ?
ORDER BY started_at DESC
LIMIT ?`, taskID, limit)
	} else {
		rows, err = s.rdb().QueryContext(ctx, `
SELECT id, task_id, task_name, trigger, status, session_id, worker, summary, error, duration_ms, started_at, finished_at
FROM scheduled_task_runs
ORDER BY started_at DESC
LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]core.ScheduledTaskRun, 0)
	for rows.Next() {
		r, err := scanScheduledTaskRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ResetStaleRunningScheduleRuns(ctx context.Context) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
UPDATE scheduled_task_runs
SET status = ?, error = CASE WHEN error = '' THEN 'axond 重启导致执行中断' ELSE error END, finished_at = ?
WHERE status = ?`, string(core.ScheduleRunFailed), now, string(core.ScheduleRunRunning))
	return err
}

func (s *Store) CountScheduleRunsSince(ctx context.Context, since time.Time) (total int, failed int, err error) {
	row := s.rdb().QueryRowContext(ctx, `
SELECT COUNT(*), COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0)
FROM scheduled_task_runs
WHERE started_at >= ?`, since.UTC().Format(time.RFC3339Nano))
	err = row.Scan(&total, &failed)
	return
}

func scanScheduledTask(sc interface{ Scan(dest ...any) error }) (core.ScheduledTask, error) {
	var (
		t          core.ScheduledTask
		kind       string
		notifyMode string
		lastStatus string
		runAtS     string
		nextRunS   string
		lastRunS   string
		createdS   string
		updatedS   string
		enabledInt int
		skipInt    int
	)
	if err := sc.Scan(
		&t.ID, &t.Name, &t.Prompt, &t.ProjectID, &t.Worker, &t.Model, &t.Thinking,
		&kind, &t.CronExpr, &runAtS, &t.Timezone, &enabledInt, &skipInt, &t.TimeoutSec,
		&notifyMode, &t.NotifyChatID, &t.NotifyTarget, &nextRunS, &lastRunS, &lastStatus,
		&t.LastSessionID, &t.LastError, &t.RunCount, &createdS, &updatedS,
	); err != nil {
		return core.ScheduledTask{}, err
	}
	t.Kind = core.ScheduleKind(kind)
	t.NotifyMode = core.ScheduleNotifyMode(notifyMode)
	t.LastStatus = core.ScheduleRunStatus(lastStatus)
	t.Enabled = enabledInt != 0
	t.SkipIfRunning = skipInt != 0
	t.RunAt = parseOptTime(runAtS)
	t.NextRunAt = parseOptTime(nextRunS)
	t.LastRunAt = parseOptTime(lastRunS)
	t.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdS)
	t.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedS)
	return t, nil
}

func scanScheduledTaskRun(sc interface{ Scan(dest ...any) error }) (core.ScheduledTaskRun, error) {
	var (
		r         core.ScheduledTaskRun
		status    string
		startedS  string
		finishedS string
	)
	if err := sc.Scan(
		&r.ID, &r.TaskID, &r.TaskName, &r.Trigger, &status,
		&r.SessionID, &r.Worker, &r.Summary, &r.Error, &r.DurationMs,
		&startedS, &finishedS,
	); err != nil {
		return core.ScheduledTaskRun{}, err
	}
	r.Status = core.ScheduleRunStatus(status)
	r.StartedAt, _ = time.Parse(time.RFC3339Nano, startedS)
	r.FinishedAt = parseOptTime(finishedS)
	return r, nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func formatOptTime(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func parseOptTime(s string) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if ts, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return &ts
	}
	if ts, err := time.Parse(time.RFC3339, s); err == nil {
		return &ts
	}
	return nil
}
