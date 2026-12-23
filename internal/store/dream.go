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

func (s *Store) migrateDreamTables() error {
	schema := `
CREATE TABLE IF NOT EXISTS dream_runs (
	id                TEXT PRIMARY KEY,
	trigger_source    TEXT NOT NULL DEFAULT 'manual',
	status            TEXT NOT NULL DEFAULT 'running',
	lookback_hours    INTEGER NOT NULL DEFAULT 24,
	sessions_reviewed INTEGER NOT NULL DEFAULT 0,
	memories_written  INTEGER NOT NULL DEFAULT 0,
	proposals_created INTEGER NOT NULL DEFAULT 0,
	summary           TEXT NOT NULL DEFAULT '',
	highlights_json   TEXT NOT NULL DEFAULT '[]',
	error_text        TEXT NOT NULL DEFAULT '',
	duration_ms       INTEGER NOT NULL DEFAULT 0,
	started_at        TEXT NOT NULL,
	finished_at       TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_dream_runs_started ON dream_runs(started_at DESC);

CREATE TABLE IF NOT EXISTS skill_proposals (
	id                TEXT PRIMARY KEY,
	dream_run_id      TEXT NOT NULL DEFAULT '',
	skill_name        TEXT NOT NULL,
	action            TEXT NOT NULL DEFAULT 'create',
	title             TEXT NOT NULL,
	rationale         TEXT NOT NULL DEFAULT '',
	description       TEXT NOT NULL DEFAULT '',
	content           TEXT NOT NULL DEFAULT '',
	evidence_json     TEXT NOT NULL DEFAULT '[]',
	status            TEXT NOT NULL DEFAULT 'pending',
	created_at        TEXT NOT NULL,
	resolved_at       TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_skill_proposals_status ON skill_proposals(status, created_at DESC);

CREATE TABLE IF NOT EXISTS dream_state (
	key        TEXT PRIMARY KEY,
	value      TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS dream_session_cursors (
	session_id      TEXT PRIMARY KEY,
	last_turn_count INTEGER NOT NULL DEFAULT 0,
	last_event_seq  INTEGER NOT NULL DEFAULT 0,
	processed_at    TEXT NOT NULL
);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate dream tables: %w", err)
	}
	if err := s.ensureColumn("dream_runs", "mode", "TEXT NOT NULL DEFAULT 'dream'"); err != nil {
		return err
	}
	if err := s.ensureColumn("dream_runs", "memories_merged", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("dream_runs", "memories_archived", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("dream_runs", "memories_dropped", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	return nil
}

// DreamSessionCursor tracks how far Dream has incrementally processed a session's event log.
type DreamSessionCursor struct {
	SessionID     string
	LastTurnCount int
	LastEventSeq  uint64
	ProcessedAt   time.Time
}

func (s *Store) GetDreamState(ctx context.Context, key string) (string, error) {
	var val string
	err := s.rdb().QueryRowContext(ctx, `SELECT value FROM dream_state WHERE key = ?`, strings.TrimSpace(key)).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

func (s *Store) SetDreamState(ctx context.Context, key, value string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
INSERT INTO dream_state (key, value, updated_at)
VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		strings.TrimSpace(key), value, now,
	)
	return err
}

func (s *Store) ListDreamSessionCursors(ctx context.Context, sessionIDs []string) (map[string]DreamSessionCursor, error) {
	out := make(map[string]DreamSessionCursor, len(sessionIDs))
	if len(sessionIDs) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(sessionIDs))
	args := make([]any, len(sessionIDs))
	for i, id := range sessionIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := s.rdb().QueryContext(ctx,
		`SELECT session_id, last_turn_count, last_event_seq, processed_at FROM dream_session_cursors WHERE session_id IN (`+strings.Join(placeholders, ",")+`)`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			c   DreamSessionCursor
			seq int64
			raw string
		)
		if err := rows.Scan(&c.SessionID, &c.LastTurnCount, &seq, &raw); err != nil {
			return nil, err
		}
		if seq > 0 {
			c.LastEventSeq = uint64(seq)
		}
		c.ProcessedAt, _ = time.Parse(time.RFC3339Nano, raw)
		out[c.SessionID] = c
	}
	return out, rows.Err()
}

func (s *Store) UpsertDreamSessionCursor(ctx context.Context, sessionID string, lastTurnCount int, lastEventSeq uint64) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
INSERT INTO dream_session_cursors (session_id, last_turn_count, last_event_seq, processed_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(session_id) DO UPDATE SET
	last_turn_count = MAX(dream_session_cursors.last_turn_count, excluded.last_turn_count),
	last_event_seq  = MAX(dream_session_cursors.last_event_seq, excluded.last_event_seq),
	processed_at    = excluded.processed_at`,
		sessionID, lastTurnCount, int64(lastEventSeq), now,
	)
	return err
}

func (s *Store) UpsertDreamRun(ctx context.Context, run core.DreamRun) error {
	if run.StartedAt.IsZero() {
		run.StartedAt = time.Now().UTC()
	}
	if strings.TrimSpace(run.Mode) == "" {
		run.Mode = "dream"
	}
	hlJSON, _ := json.Marshal(run.Highlights)
	finStr := ""
	if run.FinishedAt != nil && !run.FinishedAt.IsZero() {
		finStr = run.FinishedAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO dream_runs (
	id, trigger_source, mode, status, lookback_hours, sessions_reviewed,
	memories_written, memories_merged, memories_archived, memories_dropped,
	proposals_created, summary, highlights_json, error_text, duration_ms, started_at, finished_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	mode              = excluded.mode,
	status            = excluded.status,
	sessions_reviewed = excluded.sessions_reviewed,
	memories_written  = excluded.memories_written,
	memories_merged   = excluded.memories_merged,
	memories_archived = excluded.memories_archived,
	memories_dropped  = excluded.memories_dropped,
	proposals_created = excluded.proposals_created,
	summary           = excluded.summary,
	highlights_json   = excluded.highlights_json,
	error_text        = excluded.error_text,
	duration_ms       = excluded.duration_ms,
	finished_at       = excluded.finished_at`,
		run.ID, run.Trigger, run.Mode, run.Status, run.LookbackHrs, run.SessionsReviewed,
		run.MemoriesWritten, run.MemoriesMerged, run.MemoriesArchived, run.MemoriesDropped,
		run.ProposalsCreated, run.Summary, string(hlJSON), run.Error, run.DurationMs,
		run.StartedAt.UTC().Format(time.RFC3339Nano), finStr,
	)
	return err
}

func (s *Store) ListDreamRuns(ctx context.Context, limit int) ([]core.DreamRun, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, trigger_source, mode, status, lookback_hours, sessions_reviewed,
       memories_written, memories_merged, memories_archived, memories_dropped,
       proposals_created, summary, highlights_json, error_text, duration_ms, started_at, finished_at
FROM dream_runs ORDER BY started_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]core.DreamRun, 0)
	for rows.Next() {
		var (
			r        core.DreamRun
			hlRaw    string
			startRaw string
			finRaw   string
		)
		if err := rows.Scan(
			&r.ID, &r.Trigger, &r.Mode, &r.Status, &r.LookbackHrs, &r.SessionsReviewed,
			&r.MemoriesWritten, &r.MemoriesMerged, &r.MemoriesArchived, &r.MemoriesDropped,
			&r.ProposalsCreated, &r.Summary, &hlRaw, &r.Error, &r.DurationMs, &startRaw, &finRaw,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(hlRaw), &r.Highlights)
		r.StartedAt, _ = time.Parse(time.RFC3339Nano, startRaw)
		if finRaw != "" {
			if t, err := time.Parse(time.RFC3339Nano, finRaw); err == nil {
				r.FinishedAt = &t
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) InsertSkillProposal(ctx context.Context, p core.SkillProposal) error {
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	if p.Status == "" {
		p.Status = "pending"
	}
	evJSON, _ := json.Marshal(p.EvidenceSessions)
	_, err := s.db.ExecContext(ctx, `
INSERT INTO skill_proposals (
	id, dream_run_id, skill_name, action, title, rationale, description, content, evidence_json, status, created_at, resolved_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')`,
		p.ID, p.DreamRunID, p.SkillName, p.Action, p.Title, p.Rationale, p.Description, p.Content, string(evJSON), p.Status, p.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) GetSkillProposal(ctx context.Context, id string) (core.SkillProposal, error) {
	row := s.rdb().QueryRowContext(ctx, `
SELECT id, dream_run_id, skill_name, action, title, rationale, description, content, evidence_json, status, created_at, resolved_at
FROM skill_proposals WHERE id = ?`, id)
	return scanSkillProposal(row)
}

func (s *Store) ListSkillProposals(ctx context.Context, status string, limit int) ([]core.SkillProposal, error) {
	if limit <= 0 {
		limit = 50
	}
	var (
		rows *sql.Rows
		err  error
	)
	if strings.TrimSpace(status) != "" && status != "all" {
		rows, err = s.rdb().QueryContext(ctx, `
SELECT id, dream_run_id, skill_name, action, title, rationale, description, content, evidence_json, status, created_at, resolved_at
FROM skill_proposals WHERE status = ? ORDER BY created_at DESC LIMIT ?`, status, limit)
	} else {
		rows, err = s.rdb().QueryContext(ctx, `
SELECT id, dream_run_id, skill_name, action, title, rationale, description, content, evidence_json, status, created_at, resolved_at
FROM skill_proposals ORDER BY CASE WHEN status = 'pending' THEN 0 ELSE 1 END, created_at DESC LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]core.SkillProposal, 0)
	for rows.Next() {
		p, err := scanSkillProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) HasPendingSkillProposal(ctx context.Context, skillName string) (bool, error) {
	var cnt int
	err := s.rdb().QueryRowContext(ctx, `SELECT COUNT(*) FROM skill_proposals WHERE status = 'pending' AND LOWER(skill_name) = LOWER(?)`, strings.TrimSpace(skillName)).Scan(&cnt)
	return cnt > 0, err
}

func (s *Store) ResolveSkillProposal(ctx context.Context, id, status string) (core.SkillProposal, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE skill_proposals SET status = ?, resolved_at = ? WHERE id = ?`, status, now, id)
	if err != nil {
		return core.SkillProposal{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return core.SkillProposal{}, ErrNotFound
	}
	return s.GetSkillProposal(ctx, id)
}

func scanSkillProposal(rs rowScanner) (core.SkillProposal, error) {
	var (
		p      core.SkillProposal
		evRaw  string
		crtRaw string
		resRaw string
	)
	if err := rs.Scan(
		&p.ID, &p.DreamRunID, &p.SkillName, &p.Action, &p.Title, &p.Rationale, &p.Description, &p.Content, &evRaw, &p.Status, &crtRaw, &resRaw,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return core.SkillProposal{}, ErrNotFound
		}
		return core.SkillProposal{}, err
	}
	_ = json.Unmarshal([]byte(evRaw), &p.EvidenceSessions)
	p.CreatedAt, _ = time.Parse(time.RFC3339Nano, crtRaw)
	if resRaw != "" {
		if t, err := time.Parse(time.RFC3339Nano, resRaw); err == nil {
			p.ResolvedAt = &t
		}
	}
	return p, nil
}
