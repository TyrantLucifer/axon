package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

// ErrVersionConflict indicates an optimistic locking conflict when updating a Case or Rollover generation.
var ErrVersionConflict = errors.New("version conflict")

func newWorldID(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s_%s_%s", prefix, time.Now().UTC().Format("20060102"), hex.EncodeToString(b[:]))
}

func (s *Store) migrateWorldTables() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS cases (
			id TEXT PRIMARY KEY,
			zone TEXT NOT NULL DEFAULT 'corp',
			kind TEXT NOT NULL DEFAULT 'general',
			status TEXT NOT NULL DEFAULT 'open',
			priority TEXT NOT NULL DEFAULT 'P2',
			title TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL DEFAULT '',
			next_action TEXT NOT NULL DEFAULT '',
			fingerprint TEXT NOT NULL DEFAULT '',
			entities_json TEXT NOT NULL DEFAULT '[]',
			primary_session_id TEXT NOT NULL DEFAULT '',
			source_surface TEXT NOT NULL DEFAULT '',
			source_chat_id TEXT NOT NULL DEFAULT '',
			audience TEXT NOT NULL DEFAULT 'private',
			version INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			last_event_at TEXT NOT NULL,
			resolved_at TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE INDEX IF NOT EXISTS idx_cases_zone_status ON cases(zone, status, last_event_at DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_cases_session ON cases(primary_session_id) WHERE primary_session_id != '';`,
		`CREATE INDEX IF NOT EXISTS idx_cases_fingerprint ON cases(zone, fingerprint) WHERE fingerprint != '';`,
		`CREATE INDEX IF NOT EXISTS idx_cases_audience_chat ON cases(zone, audience, source_chat_id, last_event_at DESC);`,

		`CREATE TABLE IF NOT EXISTS case_events (
			id TEXT PRIMARY KEY,
			case_id TEXT NOT NULL,
			session_id TEXT NOT NULL DEFAULT '',
			event_seq INTEGER NOT NULL DEFAULT 0,
			dedupe_key TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT '',
			kind TEXT NOT NULL DEFAULT 'progress',
			fact TEXT NOT NULL DEFAULT '',
			occurred_at TEXT NOT NULL
		);`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_case_events_session_seq
			ON case_events(session_id, event_seq, kind)
			WHERE session_id != '' AND event_seq > 0;`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_case_events_dedupe
			ON case_events(dedupe_key)
			WHERE dedupe_key != '';`,
		`CREATE INDEX IF NOT EXISTS idx_case_events_case ON case_events(case_id, occurred_at DESC);`,

		`CREATE TABLE IF NOT EXISTS case_relations (
			id TEXT PRIMARY KEY,
			case_id TEXT NOT NULL,
			target_case_id TEXT NOT NULL,
			relation TEXT NOT NULL,
			confidence REAL NOT NULL DEFAULT 0.8,
			evidence TEXT NOT NULL DEFAULT '',
			confirmed INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			UNIQUE(case_id, target_case_id, relation)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_case_relations_case ON case_relations(case_id);`,
		`CREATE INDEX IF NOT EXISTS idx_case_relations_target ON case_relations(target_case_id);`,

		`CREATE TABLE IF NOT EXISTS observer_cursors (
			session_id TEXT PRIMARY KEY,
			last_event_seq INTEGER NOT NULL DEFAULT 0,
			case_id TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		);`,

		`CREATE TABLE IF NOT EXISTS world_meta (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		);`,

		`CREATE TABLE IF NOT EXISTS world_pending_events (
			id TEXT PRIMARY KEY,
			dedupe_key TEXT NOT NULL UNIQUE,
			zone TEXT NOT NULL DEFAULT 'corp',
			audience TEXT NOT NULL DEFAULT 'private',
			source_chat_id TEXT NOT NULL DEFAULT '',
			session_id TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT '',
			kind TEXT NOT NULL DEFAULT '',
			payload_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_world_pending_created ON world_pending_events(created_at ASC);`,

		`CREATE TABLE IF NOT EXISTS super_rollovers (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			zone TEXT NOT NULL DEFAULT 'corp',
			generation INTEGER NOT NULL DEFAULT 1,
			trigger TEXT NOT NULL DEFAULT 'auto',
			context_percent REAL NOT NULL DEFAULT 0,
			prev_native_session_id TEXT NOT NULL DEFAULT '',
			active_case_ids_json TEXT NOT NULL DEFAULT '[]',
			world_snapshot TEXT NOT NULL DEFAULT '',
			dialogue_horizon TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'active',
			created_at TEXT NOT NULL,
			UNIQUE(session_id, generation)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_super_rollovers_sess ON super_rollovers(session_id, generation DESC);`,

		`CREATE VIRTUAL TABLE IF NOT EXISTS cases_fts USING fts5(
			case_id UNINDEXED,
			zone UNINDEXED,
			title,
			summary,
			entities,
			facts
		);`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate world tables: %w", err)
		}
	}
	return nil
}

func normalizeCaseForWrite(c core.Case) core.Case {
	now := time.Now().UTC()
	if strings.TrimSpace(c.ID) == "" {
		c.ID = newWorldID("case")
	}
	c.Zone = core.NormalizeWorldZone(c.Zone)
	c.Kind = core.NormalizeCaseKind(string(c.Kind))
	c.Status = core.NormalizeCaseStatus(string(c.Status))
	c.Priority = core.NormalizePriority(c.Priority)
	c.Audience = core.NormalizeWorldAudience(c.Audience)
	c.Title = strings.TrimSpace(c.Title)
	c.Summary = strings.TrimSpace(c.Summary)
	c.NextAction = strings.TrimSpace(c.NextAction)
	c.Fingerprint = strings.TrimSpace(c.Fingerprint)
	c.PrimarySessionID = strings.TrimSpace(c.PrimarySessionID)
	c.SourceSurface = strings.TrimSpace(c.SourceSurface)
	c.SourceChatID = strings.TrimSpace(c.SourceChatID)
	c.Entities = dedupeStrings(c.Entities, 12)
	if c.Version <= 0 {
		c.Version = 1
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = now
	}
	if c.LastEventAt.IsZero() {
		c.LastEventAt = c.UpdatedAt
	}
	if (c.Status == core.CaseStatusResolved || c.Status == core.CaseStatusArchived) && c.ResolvedAt == nil {
		t := c.UpdatedAt
		c.ResolvedAt = &t
	}
	return c
}

func dedupeStrings(in []string, max int) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		key := strings.ToLower(s)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
		if max > 0 && len(out) >= max {
			break
		}
	}
	return out
}

func refreshCaseFTSTx(ctx context.Context, tx *sql.Tx, caseID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM cases_fts WHERE case_id = ?`, caseID); err != nil {
		return err
	}
	var zone, title, summary, entitiesJSON string
	err := tx.QueryRowContext(ctx, `SELECT zone, title, summary, entities_json FROM cases WHERE id = ?`, caseID).
		Scan(&zone, &title, &summary, &entitiesJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var entities []string
	if entitiesJSON != "" && entitiesJSON != "[]" {
		_ = json.Unmarshal([]byte(entitiesJSON), &entities)
	}
	rows, err := tx.QueryContext(ctx, `SELECT fact FROM case_events WHERE case_id = ? ORDER BY occurred_at DESC LIMIT 20`, caseID)
	if err != nil {
		return err
	}
	var facts []string
	for rows.Next() {
		var f string
		if rows.Scan(&f) == nil && strings.TrimSpace(f) != "" {
			facts = append(facts, strings.TrimSpace(f))
		}
	}
	_ = rows.Close()
	_, err = tx.ExecContext(ctx,
		`INSERT INTO cases_fts (case_id, zone, title, summary, entities, facts) VALUES (?, ?, ?, ?, ?, ?)`,
		caseID, zone, title, summary, strings.Join(entities, " "), strings.Join(facts, "\n"),
	)
	return err
}

// CreateCase inserts a new Case and indexes it into cases_fts in one transaction.
func (s *Store) CreateCase(ctx context.Context, c core.Case) (core.Case, error) {
	c = normalizeCaseForWrite(c)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return core.Case{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := insertCaseTx(ctx, tx, c); err != nil {
		return core.Case{}, err
	}
	if err := refreshCaseFTSTx(ctx, tx, c.ID); err != nil {
		return core.Case{}, err
	}
	if err := tx.Commit(); err != nil {
		return core.Case{}, err
	}
	return c, nil
}

func insertCaseTx(ctx context.Context, tx *sql.Tx, c core.Case) error {
	entJSON, _ := json.Marshal(c.Entities)
	if len(c.Entities) == 0 {
		entJSON = []byte("[]")
	}
	resolved := ""
	if c.ResolvedAt != nil {
		resolved = c.ResolvedAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO cases (
	id, zone, kind, status, priority, title, summary, next_action, fingerprint,
	entities_json, primary_session_id, source_surface, source_chat_id, audience,
	version, created_at, updated_at, last_event_at, resolved_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Zone, string(c.Kind), string(c.Status), c.Priority, c.Title, c.Summary, c.NextAction, c.Fingerprint,
		string(entJSON), c.PrimarySessionID, c.SourceSurface, c.SourceChatID, c.Audience,
		c.Version, c.CreatedAt.UTC().Format(time.RFC3339Nano), c.UpdatedAt.UTC().Format(time.RFC3339Nano),
		c.LastEventAt.UTC().Format(time.RFC3339Nano), resolved,
	)
	return err
}

// UpdateCase updates a Case using optimistic locking on c.Version (increments version by 1) and refreshes FTS5 atomically.
func (s *Store) UpdateCase(ctx context.Context, c core.Case) (core.Case, error) {
	expectedVersion := c.Version
	c.UpdatedAt = time.Now().UTC()
	if c.LastEventAt.IsZero() {
		c.LastEventAt = c.UpdatedAt
	}
	c = normalizeCaseForWrite(c)
	c.Version = expectedVersion + 1

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return core.Case{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := updateCaseOptimisticTx(ctx, tx, c, expectedVersion); err != nil {
		return core.Case{}, err
	}
	if err := refreshCaseFTSTx(ctx, tx, c.ID); err != nil {
		return core.Case{}, err
	}
	if err := tx.Commit(); err != nil {
		return core.Case{}, err
	}
	return c, nil
}

func updateCaseOptimisticTx(ctx context.Context, tx *sql.Tx, c core.Case, expectedVersion int64) error {
	entJSON, _ := json.Marshal(c.Entities)
	if len(c.Entities) == 0 {
		entJSON = []byte("[]")
	}
	resolved := ""
	if c.ResolvedAt != nil {
		resolved = c.ResolvedAt.UTC().Format(time.RFC3339Nano)
	}
	res, err := tx.ExecContext(ctx, `
UPDATE cases SET
	kind = ?, status = ?, priority = ?, title = ?, summary = ?, next_action = ?,
	fingerprint = ?, entities_json = ?, primary_session_id = ?, source_surface = ?,
	source_chat_id = ?, audience = ?, version = ?, updated_at = ?, last_event_at = ?, resolved_at = ?
WHERE id = ? AND version = ?`,
		string(c.Kind), string(c.Status), c.Priority, c.Title, c.Summary, c.NextAction,
		c.Fingerprint, string(entJSON), c.PrimarySessionID, c.SourceSurface,
		c.SourceChatID, c.Audience, c.Version, c.UpdatedAt.UTC().Format(time.RFC3339Nano),
		c.LastEventAt.UTC().Format(time.RFC3339Nano), resolved, c.ID, expectedVersion,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		var exists int
		if qErr := tx.QueryRowContext(ctx, `SELECT 1 FROM cases WHERE id = ?`, c.ID).Scan(&exists); errors.Is(qErr, sql.ErrNoRows) {
			return ErrNotFound
		}
		return ErrVersionConflict
	}
	return nil
}

const caseSelectCols = `id, zone, kind, status, priority, title, summary, next_action, fingerprint,
	entities_json, primary_session_id, source_surface, source_chat_id, audience,
	version, created_at, updated_at, last_event_at, resolved_at`

func scanCase(rs rowScanner) (core.Case, error) {
	var (
		c         core.Case
		kindS     string
		statusS   string
		entJSON   string
		createdS  string
		updatedS  string
		lastEvtS  string
		resolvedS string
	)
	err := rs.Scan(
		&c.ID, &c.Zone, &kindS, &statusS, &c.Priority, &c.Title, &c.Summary, &c.NextAction, &c.Fingerprint,
		&entJSON, &c.PrimarySessionID, &c.SourceSurface, &c.SourceChatID, &c.Audience,
		&c.Version, &createdS, &updatedS, &lastEvtS, &resolvedS,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return core.Case{}, ErrNotFound
		}
		return core.Case{}, err
	}
	c.Kind = core.CaseKind(kindS)
	c.Status = core.CaseStatus(statusS)
	if entJSON != "" && entJSON != "[]" && entJSON != "null" {
		_ = json.Unmarshal([]byte(entJSON), &c.Entities)
	}
	c.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdS)
	c.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedS)
	c.LastEventAt, _ = time.Parse(time.RFC3339Nano, lastEvtS)
	if resolvedS != "" {
		if t, err := time.Parse(time.RFC3339Nano, resolvedS); err == nil {
			c.ResolvedAt = &t
		}
	}
	return c, nil
}

func (s *Store) GetCase(ctx context.Context, id string) (core.Case, error) {
	row := s.rdb().QueryRowContext(ctx, `SELECT `+caseSelectCols+` FROM cases WHERE id = ? LIMIT 1`, strings.TrimSpace(id))
	return scanCase(row)
}

func (s *Store) GetCaseBySession(ctx context.Context, sessionID string) (core.Case, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return core.Case{}, ErrNotFound
	}
	row := s.rdb().QueryRowContext(ctx, `SELECT `+caseSelectCols+` FROM cases WHERE primary_session_id = ? ORDER BY last_event_at DESC LIMIT 1`, sessionID)
	return scanCase(row)
}

func (s *Store) GetCaseByFingerprint(ctx context.Context, zone, audience, sourceChatID, fingerprint string) (core.Case, error) {
	fingerprint = strings.TrimSpace(fingerprint)
	if fingerprint == "" {
		return core.Case{}, ErrNotFound
	}
	normZone := core.NormalizeWorldZone(zone)
	normAud := core.NormalizeWorldAudience(audience)
	if normAud == core.WorldAudiencePublicGroup {
		if strings.TrimSpace(sourceChatID) == "" {
			return core.Case{}, ErrNotFound
		}
		row := s.rdb().QueryRowContext(ctx,
			`SELECT `+caseSelectCols+` FROM cases WHERE zone = ? AND audience = ? AND source_chat_id = ? AND fingerprint = ? ORDER BY last_event_at DESC LIMIT 1`,
			normZone, normAud, strings.TrimSpace(sourceChatID), fingerprint)
		return scanCase(row)
	}
	row := s.rdb().QueryRowContext(ctx,
		`SELECT `+caseSelectCols+` FROM cases WHERE zone = ? AND audience = ? AND fingerprint = ? ORDER BY last_event_at DESC LIMIT 1`,
		normZone, normAud, fingerprint)
	return scanCase(row)
}

// ListCases returns zone- and audience-filtered Cases ordered by urgency and recency.
// If filter.Audience == "public_group", filter.SourceChatID MUST be non-empty (fail-closed cross-group isolation).
func (s *Store) ListCases(ctx context.Context, filter core.CaseFilter) ([]core.Case, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	normZone := core.NormalizeWorldZone(filter.Zone)
	clauses := []string{"zone = ?"}
	args := []any{normZone}

	if filter.Audience != "" {
		aud := core.NormalizeWorldAudience(filter.Audience)
		clauses = append(clauses, "audience = ?")
		args = append(args, aud)
		if aud == core.WorldAudiencePublicGroup {
			chatID := strings.TrimSpace(filter.SourceChatID)
			if chatID == "" {
				return []core.Case{}, nil
			}
			clauses = append(clauses, "source_chat_id = ?")
			args = append(args, chatID)
		}
	} else if strings.TrimSpace(filter.SourceChatID) != "" {
		clauses = append(clauses, "source_chat_id = ?")
		args = append(args, strings.TrimSpace(filter.SourceChatID))
	}

	if filter.Kind != "" {
		clauses = append(clauses, "kind = ?")
		args = append(args, string(core.NormalizeCaseKind(string(filter.Kind))))
	}
	if len(filter.Statuses) > 0 {
		ph := make([]string, len(filter.Statuses))
		for i, st := range filter.Statuses {
			ph[i] = "?"
			args = append(args, string(core.NormalizeCaseStatus(st)))
		}
		clauses = append(clauses, fmt.Sprintf("status IN (%s)", strings.Join(ph, ",")))
	} else if !filter.IncludeClosed {
		clauses = append(clauses, "status IN ('open','investigating','waiting_user')")
	} else if filter.ClosedSinceHrs > 0 {
		cutoff := time.Now().UTC().Add(-time.Duration(filter.ClosedSinceHrs) * time.Hour).Format(time.RFC3339Nano)
		clauses = append(clauses, "(status IN ('open','investigating','waiting_user') OR last_event_at >= ?)")
		args = append(args, cutoff)
	}

	if q := strings.TrimSpace(filter.Query); q != "" {
		like := "%" + q + "%"
		clauses = append(clauses, "(title LIKE ? OR summary LIKE ? OR entities_json LIKE ? OR next_action LIKE ?)")
		args = append(args, like, like, like, like)
	}

	query := `SELECT ` + caseSelectCols + ` FROM cases WHERE ` + strings.Join(clauses, " AND ") + `
ORDER BY
	CASE WHEN status IN ('waiting_user','investigating','open') THEN 0 ELSE 1 END ASC,
	CASE priority WHEN 'P0' THEN 0 WHEN 'P1' THEN 1 WHEN 'P2' THEN 2 ELSE 3 END ASC,
	CASE status WHEN 'waiting_user' THEN 0 WHEN 'investigating' THEN 1 WHEN 'open' THEN 2 ELSE 3 END ASC,
	last_event_at DESC
LIMIT ?`
	args = append(args, limit)

	rows, err := s.rdb().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]core.Case, 0)
	for rows.Next() {
		c, err := scanCase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SearchCasesFTS searches the FTS5 index with strict zone & audience boundaries.
func (s *Store) SearchCasesFTS(ctx context.Context, filter core.CaseFilter) ([]core.Case, error) {
	q := strings.TrimSpace(filter.Query)
	if q == "" {
		return s.ListCases(ctx, filter)
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 20
	}
	normZone := core.NormalizeWorldZone(filter.Zone)
	if filter.Audience == core.WorldAudiencePublicGroup && strings.TrimSpace(filter.SourceChatID) == "" {
		return []core.Case{}, nil
	}

	ftsQ := buildWorldFTSQuery(q)
	if ftsQ == "" {
		return s.ListCases(ctx, filter)
	}

	clauses := []string{"cases_fts MATCH ?", "c.zone = ?"}
	args := []any{ftsQ, normZone}
	if filter.Audience != "" {
		aud := core.NormalizeWorldAudience(filter.Audience)
		clauses = append(clauses, "c.audience = ?")
		args = append(args, aud)
		if aud == core.WorldAudiencePublicGroup {
			clauses = append(clauses, "c.source_chat_id = ?")
			args = append(args, strings.TrimSpace(filter.SourceChatID))
		}
	}
	if !filter.IncludeClosed {
		clauses = append(clauses, "c.status IN ('open','investigating','waiting_user')")
	} else if filter.ClosedSinceHrs > 0 {
		cutoff := time.Now().UTC().Add(-time.Duration(filter.ClosedSinceHrs) * time.Hour).Format(time.RFC3339Nano)
		clauses = append(clauses, "(c.status IN ('open','investigating','waiting_user') OR c.last_event_at >= ?)")
		args = append(args, cutoff)
	}
	args = append(args, limit)

	sqlQ := `SELECT c.id, c.zone, c.kind, c.status, c.priority, c.title, c.summary, c.next_action, c.fingerprint,
	c.entities_json, c.primary_session_id, c.source_surface, c.source_chat_id, c.audience,
	c.version, c.created_at, c.updated_at, c.last_event_at, c.resolved_at
FROM cases_fts
JOIN cases c ON c.id = cases_fts.case_id
WHERE ` + strings.Join(clauses, " AND ") + `
ORDER BY bm25(cases_fts) ASC, c.last_event_at DESC
LIMIT ?`

	rows, err := s.rdb().QueryContext(ctx, sqlQ, args...)
	if err != nil {
		// Fall back cleanly to LIKE query if FTS syntax is unusual (e.g., pure CJK punctuation).
		return s.ListCases(ctx, filter)
	}
	defer rows.Close()
	out := make([]core.Case, 0)
	for rows.Next() {
		c, err := scanCase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		// CJK substring queries may miss unicode61 token boundaries; fall back to LIKE.
		return s.ListCases(ctx, filter)
	}
	return out, rows.Err()
}

func buildWorldFTSQuery(raw string) string {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return ""
	}
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		clean := strings.ReplaceAll(strings.TrimSpace(f), `"`, "")
		if clean == "" {
			continue
		}
		parts = append(parts, `"`+clean+`"`)
		if len(parts) >= 8 {
			break
		}
	}
	return strings.Join(parts, " OR ")
}

// AppendCaseEvent inserts a CaseEvent idempotently and updates the parent Case's last_event_at + cases_fts atomically.
func (s *Store) AppendCaseEvent(ctx context.Context, ev core.CaseEvent) (bool, error) {
	if strings.TrimSpace(ev.CaseID) == "" {
		return false, fmt.Errorf("case_id is required")
	}
	if strings.TrimSpace(ev.ID) == "" {
		ev.ID = newWorldID("cevt")
	}
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = time.Now().UTC()
	}
	if strings.TrimSpace(ev.Kind) == "" {
		ev.Kind = "progress"
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	inserted, err := appendCaseEventTx(ctx, tx, ev)
	if err != nil {
		return false, err
	}
	if inserted {
		ts := ev.OccurredAt.UTC().Format(time.RFC3339Nano)
		_, _ = tx.ExecContext(ctx, `UPDATE cases SET last_event_at = CASE WHEN last_event_at < ? THEN ? ELSE last_event_at END, updated_at = ? WHERE id = ?`,
			ts, ts, time.Now().UTC().Format(time.RFC3339Nano), ev.CaseID)
		if err := refreshCaseFTSTx(ctx, tx, ev.CaseID); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return inserted, nil
}

func appendCaseEventTx(ctx context.Context, tx *sql.Tx, ev core.CaseEvent) (bool, error) {
	if strings.TrimSpace(ev.ID) == "" {
		ev.ID = newWorldID("cevt")
	}
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = time.Now().UTC()
	}
	if strings.TrimSpace(ev.Kind) == "" {
		ev.Kind = "progress"
	}
	res, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO case_events (id, case_id, session_id, event_seq, dedupe_key, source, kind, fact, occurred_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.ID, strings.TrimSpace(ev.CaseID), strings.TrimSpace(ev.SessionID), ev.EventSeq,
		strings.TrimSpace(ev.DedupeKey), strings.TrimSpace(ev.Source), strings.TrimSpace(ev.Kind),
		strings.TrimSpace(ev.Fact), ev.OccurredAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) ListCaseEvents(ctx context.Context, caseID string, limit int) ([]core.CaseEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, case_id, session_id, event_seq, dedupe_key, source, kind, fact, occurred_at
FROM case_events WHERE case_id = ? ORDER BY occurred_at DESC LIMIT ?`, strings.TrimSpace(caseID), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]core.CaseEvent, 0)
	for rows.Next() {
		var (
			ev  core.CaseEvent
			tsS string
		)
		if err := rows.Scan(&ev.ID, &ev.CaseID, &ev.SessionID, &ev.EventSeq, &ev.DedupeKey, &ev.Source, &ev.Kind, &ev.Fact, &tsS); err != nil {
			return nil, err
		}
		ev.OccurredAt, _ = time.Parse(time.RFC3339Nano, tsS)
		out = append(out, ev)
	}
	return out, rows.Err()
}

// UpsertCaseRelation creates or updates a typed relation between two Cases in the same zone and compatible audience.
func (s *Store) UpsertCaseRelation(ctx context.Context, rel core.CaseRelation) (core.CaseRelation, error) {
	rel.CaseID = strings.TrimSpace(rel.CaseID)
	rel.TargetCaseID = strings.TrimSpace(rel.TargetCaseID)
	if rel.CaseID == "" || rel.TargetCaseID == "" || rel.CaseID == rel.TargetCaseID {
		return core.CaseRelation{}, fmt.Errorf("invalid case relation endpoints")
	}
	src, err := s.GetCase(ctx, rel.CaseID)
	if err != nil {
		return core.CaseRelation{}, fmt.Errorf("source case: %w", err)
	}
	dst, err := s.GetCase(ctx, rel.TargetCaseID)
	if err != nil {
		return core.CaseRelation{}, fmt.Errorf("target case: %w", err)
	}
	// Enforce strict compliance zone + public_group audience isolation!
	if src.Zone != dst.Zone {
		return core.CaseRelation{}, fmt.Errorf("cross-zone relation forbidden (%s vs %s)", src.Zone, dst.Zone)
	}
	if (src.Audience == core.WorldAudiencePublicGroup || dst.Audience == core.WorldAudiencePublicGroup) &&
		(src.Audience != dst.Audience || src.SourceChatID == "" || src.SourceChatID != dst.SourceChatID) {
		return core.CaseRelation{}, fmt.Errorf("cross-audience relation forbidden")
	}

	if strings.TrimSpace(rel.ID) == "" {
		rel.ID = newWorldID("crel")
	}
	rel.Relation = core.NormalizeCaseRelationType(string(rel.Relation))
	if rel.Confidence <= 0 {
		rel.Confidence = 0.8
	}
	if rel.CreatedAt.IsZero() {
		rel.CreatedAt = time.Now().UTC()
	}
	confInt := 0
	if rel.Confirmed {
		confInt = 1
	}
	_, err = s.db.ExecContext(ctx, `
INSERT INTO case_relations (id, case_id, target_case_id, relation, confidence, evidence, confirmed, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(case_id, target_case_id, relation) DO UPDATE SET
	confidence = MAX(case_relations.confidence, excluded.confidence),
	evidence = CASE WHEN excluded.evidence != '' THEN excluded.evidence ELSE case_relations.evidence END,
	confirmed = MAX(case_relations.confirmed, excluded.confirmed)`,
		rel.ID, rel.CaseID, rel.TargetCaseID, string(rel.Relation), rel.Confidence, strings.TrimSpace(rel.Evidence), confInt,
		rel.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	return rel, err
}

func (s *Store) ListCaseRelations(ctx context.Context, caseID string) ([]core.CaseRelation, error) {
	caseID = strings.TrimSpace(caseID)
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, case_id, target_case_id, relation, confidence, evidence, confirmed, created_at
FROM case_relations
WHERE case_id = ? OR target_case_id = ?
ORDER BY created_at DESC LIMIT 50`, caseID, caseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCaseRelations(rows)
}

func (s *Store) ListZoneRelations(ctx context.Context, zone string, limit int) ([]core.CaseRelation, error) {
	if limit <= 0 {
		limit = 60
	}
	normZone := core.NormalizeWorldZone(zone)
	rows, err := s.rdb().QueryContext(ctx, `
SELECT r.id, r.case_id, r.target_case_id, r.relation, r.confidence, r.evidence, r.confirmed, r.created_at
FROM case_relations r
JOIN cases c1 ON c1.id = r.case_id
JOIN cases c2 ON c2.id = r.target_case_id
WHERE c1.zone = ? AND c2.zone = ?
ORDER BY r.created_at DESC LIMIT ?`, normZone, normZone, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCaseRelations(rows)
}

func scanCaseRelations(rows *sql.Rows) ([]core.CaseRelation, error) {
	out := make([]core.CaseRelation, 0)
	for rows.Next() {
		var (
			r    core.CaseRelation
			relS string
			conf int
			tsS  string
		)
		if err := rows.Scan(&r.ID, &r.CaseID, &r.TargetCaseID, &relS, &r.Confidence, &r.Evidence, &conf, &tsS); err != nil {
			return nil, err
		}
		r.Relation = core.CaseRelationType(relS)
		r.Confirmed = conf != 0
		r.CreatedAt, _ = time.Parse(time.RFC3339Nano, tsS)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetCaseDetail(ctx context.Context, caseID string) (core.CaseDetail, error) {
	c, err := s.GetCase(ctx, caseID)
	if err != nil {
		return core.CaseDetail{}, err
	}
	events, err := s.ListCaseEvents(ctx, c.ID, 60)
	if err != nil {
		return core.CaseDetail{}, err
	}
	rels, err := s.ListCaseRelations(ctx, c.ID)
	if err != nil {
		return core.CaseDetail{}, err
	}
	return core.CaseDetail{Case: c, Events: events, Relations: rels}, nil
}

// MergeCases records a reversible merge relation from sourceCaseID into targetCaseID,
// marks sourceCaseID archived, logs a merged event on targetCaseID, and refreshes both FTS rows atomically.
func (s *Store) MergeCases(ctx context.Context, sourceCaseID, targetCaseID string, relType core.CaseRelationType, evidence string) error {
	src, err := s.GetCase(ctx, sourceCaseID)
	if err != nil {
		return err
	}
	dst, err := s.GetCase(ctx, targetCaseID)
	if err != nil {
		return err
	}
	if src.ID == dst.ID {
		return nil
	}
	if src.Zone != dst.Zone {
		return fmt.Errorf("cannot merge cases across zones (%s vs %s)", src.Zone, dst.Zone)
	}
	if (src.Audience == core.WorldAudiencePublicGroup || dst.Audience == core.WorldAudiencePublicGroup) &&
		(src.Audience != dst.Audience || src.SourceChatID == "" || src.SourceChatID != dst.SourceChatID) {
		return fmt.Errorf("cannot merge cases across audiences")
	}
	if relType != core.CaseRelSameIncident && relType != core.CaseRelSameRootCause {
		relType = core.CaseRelSameIncident
	}

	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
INSERT INTO case_relations (id, case_id, target_case_id, relation, confidence, evidence, confirmed, created_at)
VALUES (?, ?, ?, ?, 0.95, ?, 1, ?)
ON CONFLICT(case_id, target_case_id, relation) DO UPDATE SET confirmed = 1, evidence = excluded.evidence`,
		newWorldID("crel"), src.ID, dst.ID, string(relType), strings.TrimSpace(evidence), now.Format(time.RFC3339Nano))
	if err != nil {
		return err
	}

	src.Status = core.CaseStatusArchived
	src.ResolvedAt = &now
	src.UpdatedAt = now
	if err := updateCaseOptimisticTx(ctx, tx, core.Case{
		ID: src.ID, Zone: src.Zone, Kind: src.Kind, Status: src.Status, Priority: src.Priority,
		Title: src.Title, Summary: src.Summary, NextAction: "已并入 " + dst.ID,
		Fingerprint: src.Fingerprint, Entities: src.Entities, PrimarySessionID: src.PrimarySessionID,
		SourceSurface: src.SourceSurface, SourceChatID: src.SourceChatID, Audience: src.Audience,
		Version: src.Version + 1, CreatedAt: src.CreatedAt, UpdatedAt: now, LastEventAt: src.LastEventAt, ResolvedAt: &now,
	}, src.Version); err != nil {
		return err
	}

	mergedEntities := dedupeStrings(append(append([]string(nil), dst.Entities...), src.Entities...), 16)
	dstNext := dst
	dstNext.Entities = mergedEntities
	dstNext.Version = dst.Version + 1
	dstNext.UpdatedAt = now
	dstNext.LastEventAt = now
	if err := updateCaseOptimisticTx(ctx, tx, dstNext, dst.Version); err != nil {
		return err
	}

	fact := fmt.Sprintf("并入关联事项 %s（%s）：%s", src.ID, src.Title, strings.TrimSpace(evidence))
	_, err = appendCaseEventTx(ctx, tx, core.CaseEvent{
		CaseID:     dst.ID,
		DedupeKey:  "merge:" + src.ID + ":" + dst.ID,
		Source:     "world_merge",
		Kind:       "merged",
		Fact:       fact,
		OccurredAt: now,
	})
	if err != nil {
		return err
	}
	if err := refreshCaseFTSTx(ctx, tx, src.ID); err != nil {
		return err
	}
	if err := refreshCaseFTSTx(ctx, tx, dst.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// Observer cursor helpers.
func (s *Store) GetObserverCursor(ctx context.Context, sessionID string) (core.ObserverCursor, error) {
	var (
		c   core.ObserverCursor
		tsS string
	)
	err := s.rdb().QueryRowContext(ctx,
		`SELECT session_id, last_event_seq, case_id, updated_at FROM observer_cursors WHERE session_id = ? LIMIT 1`,
		strings.TrimSpace(sessionID),
	).Scan(&c.SessionID, &c.LastEventSeq, &c.CaseID, &tsS)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return core.ObserverCursor{}, ErrNotFound
		}
		return core.ObserverCursor{}, err
	}
	c.UpdatedAt, _ = time.Parse(time.RFC3339Nano, tsS)
	return c, nil
}

func (s *Store) UpsertObserverCursor(ctx context.Context, cur core.ObserverCursor) error {
	if strings.TrimSpace(cur.SessionID) == "" {
		return fmt.Errorf("session_id is required")
	}
	if cur.UpdatedAt.IsZero() {
		cur.UpdatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO observer_cursors (session_id, last_event_seq, case_id, updated_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(session_id) DO UPDATE SET
	last_event_seq = MAX(observer_cursors.last_event_seq, excluded.last_event_seq),
	case_id = CASE WHEN excluded.case_id != '' THEN excluded.case_id ELSE observer_cursors.case_id END,
	updated_at = excluded.updated_at`,
		strings.TrimSpace(cur.SessionID), cur.LastEventSeq, strings.TrimSpace(cur.CaseID), cur.UpdatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

// ApplySessionObservationTx atomically creates/updates a Case, appends CaseEvents, refreshes FTS5,
// and advances observer_cursors inside one SQLite transaction.
func (s *Store) ApplySessionObservationTx(ctx context.Context, c core.Case, isNew bool, events []core.CaseEvent, cursor core.ObserverCursor) (core.Case, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return core.Case{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if isNew {
		c = normalizeCaseForWrite(c)
		if err := insertCaseTx(ctx, tx, c); err != nil {
			return core.Case{}, err
		}
	} else {
		expected := c.Version
		c.UpdatedAt = time.Now().UTC()
		if c.LastEventAt.IsZero() {
			c.LastEventAt = c.UpdatedAt
		}
		c = normalizeCaseForWrite(c)
		c.Version = expected + 1
		if err := updateCaseOptimisticTx(ctx, tx, c, expected); err != nil {
			return core.Case{}, err
		}
	}

	for _, ev := range events {
		ev.CaseID = c.ID
		if _, err := appendCaseEventTx(ctx, tx, ev); err != nil {
			return core.Case{}, err
		}
	}

	if strings.TrimSpace(cursor.SessionID) != "" {
		if cursor.UpdatedAt.IsZero() {
			cursor.UpdatedAt = time.Now().UTC()
		}
		if cursor.CaseID == "" {
			cursor.CaseID = c.ID
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO observer_cursors (session_id, last_event_seq, case_id, updated_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(session_id) DO UPDATE SET
	last_event_seq = MAX(observer_cursors.last_event_seq, excluded.last_event_seq),
	case_id = CASE WHEN excluded.case_id != '' THEN excluded.case_id ELSE observer_cursors.case_id END,
	updated_at = excluded.updated_at`,
			strings.TrimSpace(cursor.SessionID), cursor.LastEventSeq, strings.TrimSpace(cursor.CaseID), cursor.UpdatedAt.UTC().Format(time.RFC3339Nano),
		)
		if err != nil {
			return core.Case{}, err
		}
	}

	if err := refreshCaseFTSTx(ctx, tx, c.ID); err != nil {
		return core.Case{}, err
	}
	if err := tx.Commit(); err != nil {
		return core.Case{}, err
	}
	return c, nil
}

// Durable non-JSONL pending event queue for SemanticObserver (alerts, decisions, external signals).
func (s *Store) EnqueueWorldPendingEvent(ctx context.Context, ev core.WorldPendingEvent) (bool, error) {
	if strings.TrimSpace(ev.DedupeKey) == "" {
		return false, fmt.Errorf("dedupe_key is required")
	}
	if strings.TrimSpace(ev.ID) == "" {
		ev.ID = newWorldID("wpe")
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	ev.Zone = core.NormalizeWorldZone(ev.Zone)
	ev.Audience = core.NormalizeWorldAudience(ev.Audience)
	if strings.TrimSpace(ev.PayloadJSON) == "" {
		ev.PayloadJSON = "{}"
	}
	res, err := s.db.ExecContext(ctx, `
INSERT OR IGNORE INTO world_pending_events (id, dedupe_key, zone, audience, source_chat_id, session_id, source, kind, payload_json, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.ID, strings.TrimSpace(ev.DedupeKey), ev.Zone, ev.Audience, strings.TrimSpace(ev.SourceChatID),
		strings.TrimSpace(ev.SessionID), strings.TrimSpace(ev.Source), strings.TrimSpace(ev.Kind),
		ev.PayloadJSON, ev.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) ListWorldPendingEvents(ctx context.Context, limit int) ([]core.WorldPendingEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, dedupe_key, zone, audience, source_chat_id, session_id, source, kind, payload_json, created_at
FROM world_pending_events ORDER BY created_at ASC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]core.WorldPendingEvent, 0)
	for rows.Next() {
		var (
			ev  core.WorldPendingEvent
			tsS string
		)
		if err := rows.Scan(&ev.ID, &ev.DedupeKey, &ev.Zone, &ev.Audience, &ev.SourceChatID, &ev.SessionID, &ev.Source, &ev.Kind, &ev.PayloadJSON, &tsS); err != nil {
			return nil, err
		}
		ev.CreatedAt, _ = time.Parse(time.RFC3339Nano, tsS)
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Store) DeleteWorldPendingEvent(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM world_pending_events WHERE id = ?`, strings.TrimSpace(id))
	return err
}

// CommitSuperRolloverTx atomically persists a new generation rollover snapshot AND clears the session's native_session_id.
// If another writer already committed that generation, the transaction fails with ErrVersionConflict and leaves native_session_id intact.
func (s *Store) CommitSuperRolloverTx(ctx context.Context, snap core.SuperRolloverSnapshot) (core.SuperRolloverSnapshot, error) {
	if strings.TrimSpace(snap.SessionID) == "" {
		return core.SuperRolloverSnapshot{}, fmt.Errorf("session_id is required")
	}
	if strings.TrimSpace(snap.ID) == "" {
		snap.ID = newWorldID("rov")
	}
	snap.Zone = core.NormalizeWorldZone(snap.Zone)
	if snap.Trigger == "" {
		snap.Trigger = "auto"
	}
	if snap.Status == "" {
		snap.Status = "active"
	}
	if snap.CreatedAt.IsZero() {
		snap.CreatedAt = time.Now().UTC()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return core.SuperRolloverSnapshot{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var curMaxGen int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(generation), 0) FROM super_rollovers WHERE session_id = ?`, snap.SessionID).Scan(&curMaxGen); err != nil {
		return core.SuperRolloverSnapshot{}, err
	}
	if snap.Generation <= 0 {
		snap.Generation = curMaxGen + 1
	} else if snap.Generation != curMaxGen+1 {
		return core.SuperRolloverSnapshot{}, ErrVersionConflict
	}

	idsJSON, _ := json.Marshal(snap.ActiveCaseIDs)
	if len(snap.ActiveCaseIDs) == 0 {
		idsJSON = []byte("[]")
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO super_rollovers (
	id, session_id, zone, generation, trigger, context_percent,
	prev_native_session_id, active_case_ids_json, world_snapshot, dialogue_horizon, status, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		snap.ID, snap.SessionID, snap.Zone, snap.Generation, snap.Trigger, snap.ContextPercent,
		snap.PrevNativeSessionID, string(idsJSON), snap.WorldSnapshot, snap.DialogueHorizon,
		snap.Status, snap.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return core.SuperRolloverSnapshot{}, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE sessions SET native_session_id = '', updated_at = ? WHERE id = ?`,
		snap.CreatedAt.UTC().Format(time.RFC3339Nano), snap.SessionID)
	if err != nil {
		return core.SuperRolloverSnapshot{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return core.SuperRolloverSnapshot{}, ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return core.SuperRolloverSnapshot{}, err
	}
	return snap, nil
}

func (s *Store) GetLatestSuperRollover(ctx context.Context, sessionID string) (core.SuperRolloverSnapshot, error) {
	items, err := s.ListSuperRollovers(ctx, sessionID, 1)
	if err != nil {
		return core.SuperRolloverSnapshot{}, err
	}
	if len(items) == 0 {
		return core.SuperRolloverSnapshot{}, ErrNotFound
	}
	return items[0], nil
}

func (s *Store) ListSuperRollovers(ctx context.Context, sessionID string, limit int) ([]core.SuperRolloverSnapshot, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, session_id, zone, generation, trigger, context_percent,
       prev_native_session_id, active_case_ids_json, world_snapshot, dialogue_horizon, status, created_at
FROM super_rollovers
WHERE session_id = ?
ORDER BY generation DESC
LIMIT ?`, strings.TrimSpace(sessionID), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]core.SuperRolloverSnapshot, 0)
	for rows.Next() {
		var (
			r       core.SuperRolloverSnapshot
			idsJSON string
			tsS     string
		)
		if err := rows.Scan(&r.ID, &r.SessionID, &r.Zone, &r.Generation, &r.Trigger, &r.ContextPercent,
			&r.PrevNativeSessionID, &idsJSON, &r.WorldSnapshot, &r.DialogueHorizon, &r.Status, &tsS); err != nil {
			return nil, err
		}
		if idsJSON != "" && idsJSON != "[]" {
			_ = json.Unmarshal([]byte(idsJSON), &r.ActiveCaseIDs)
		}
		r.CreatedAt, _ = time.Parse(time.RFC3339Nano, tsS)
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetWorldMeta / SetWorldMeta manage idempotent migration markers.
func (s *Store) GetWorldMeta(ctx context.Context, key string) (string, error) {
	var val string
	err := s.rdb().QueryRowContext(ctx, `SELECT value FROM world_meta WHERE key = ? LIMIT 1`, strings.TrimSpace(key)).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return val, err
}

func (s *Store) SetWorldMeta(ctx context.Context, key, val string) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO world_meta (key, value, updated_at) VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		strings.TrimSpace(key), val, time.Now().UTC().Format(time.RFC3339Nano),
	)
	return err
}

// BackfillWorldModel idempotently migrates recent legacy sessions, inbox alerts, decision cards (including all pending),
// and delegations into the Canonical World Model so existing users immediately have a populated Live World Board.
func (s *Store) BackfillWorldModel(ctx context.Context) (int, error) {
	const markerKey = "backfill_v2_done"
	if v, err := s.GetWorldMeta(ctx, markerKey); err == nil && v == "1" {
		return 0, nil
	}

	now := time.Now().UTC()
	cutoff := now.Add(-14 * 24 * time.Hour).Format(time.RFC3339Nano)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	// Re-check marker inside transaction.
	var existingMarker string
	if err := tx.QueryRowContext(ctx, `SELECT value FROM world_meta WHERE key = ?`, markerKey).Scan(&existingMarker); err == nil && existingMarker == "1" {
		return 0, nil
	}

	createdCount := 0
	touchedCaseIDs := make(map[string]bool)
	sessionToCase := make(map[string]string)
	sessionZoneMap := make(map[string]string)
	if zRows, zErr := tx.QueryContext(ctx, `SELECT id, zone FROM sessions`); zErr == nil {
		for zRows.Next() {
			var sid, z string
			if zRows.Scan(&sid, &z) == nil {
				sessionZoneMap[sid] = core.NormalizeWorldZone(z)
			}
		}
		_ = zRows.Close()
	}
	resolveSessionZone := func(sid string) string {
		if z, ok := sessionZoneMap[strings.TrimSpace(sid)]; ok && z != "" {
			return z
		}
		return core.WorldZoneCorp
	}

	// 1. Backfill recent 14d native non-super root sessions (and child delegations linked later).
	sRows, err := tx.QueryContext(ctx, `
SELECT id, title, zone, status, category, agent_preset_id, project_id, parent_session_id, created_at, updated_at
FROM sessions
WHERE is_super = 0
  AND (external_key IS NULL OR external_key = '')
  AND updated_at >= ?
ORDER BY updated_at DESC
LIMIT 200`, cutoff)
	if err != nil {
		return 0, err
	}
	type legacySess struct {
		id, title, zone, status, category, preset, projectID, parentID, createdS, updatedS string
	}
	var sessions []legacySess
	for sRows.Next() {
		var ls legacySess
		if sRows.Scan(&ls.id, &ls.title, &ls.zone, &ls.status, &ls.category, &ls.preset, &ls.projectID, &ls.parentID, &ls.createdS, &ls.updatedS) == nil {
			sessions = append(sessions, ls)
		}
	}
	_ = sRows.Close()

	// Load latest summaries for those sessions if available.
	summaryMap := make(map[string]string)
	if sumRows, sErr := tx.QueryContext(ctx, `SELECT session_id, summary FROM session_summaries WHERE updated_at >= ?`, cutoff); sErr == nil {
		for sumRows.Next() {
			var sid, sm string
			if sumRows.Scan(&sid, &sm) == nil && strings.TrimSpace(sm) != "" {
				summaryMap[sid] = strings.TrimSpace(sm)
			}
		}
		_ = sumRows.Close()
	}

	for _, ls := range sessions {
		// Skip child sessions from delegations in pass 1; pass 4 links them to their batch/case.
		if strings.TrimSpace(ls.parentID) != "" {
			continue
		}
		kind := inferCaseKindFromLegacy(ls.preset, ls.category, ls.title)
		st := core.CaseStatusOpen
		if ls.status == string(core.SessionRunning) {
			st = core.CaseStatusInvestigating
		} else if ls.status == string(core.SessionArchived) {
			st = core.CaseStatusArchived
		}
		updT, _ := time.Parse(time.RFC3339Nano, ls.updatedS)
		creT, _ := time.Parse(time.RFC3339Nano, ls.createdS)
		if updT.IsZero() {
			updT = now
		}
		if creT.IsZero() {
			creT = updT
		}
		// Mark older idle non-running sessions (>72h) resolved so hot board stays clean.
		if st == core.CaseStatusOpen && now.Sub(updT) > 72*time.Hour {
			st = core.CaseStatusResolved
		}
		var entities []string
		if ls.projectID != "" {
			entities = append(entities, ls.projectID)
		}
		if ls.preset != "" {
			entities = append(entities, ls.preset)
		}
		sum := summaryMap[ls.id]
		if sum == "" {
			sum = ls.title
		}
		c := normalizeCaseForWrite(core.Case{
			ID:               "case_bf_" + sanitizeIDPart(ls.id),
			Zone:             core.NormalizeWorldZone(ls.zone),
			Kind:             kind,
			Status:           st,
			Priority:         "P2",
			Title:            truncateStrSimple(ls.title, 90),
			Summary:          truncateStrSimple(sum, 400),
			Fingerprint:      "session:" + ls.id,
			Entities:         entities,
			PrimarySessionID: ls.id,
			SourceSurface:    "backfill",
			Audience:         core.WorldAudiencePrivate,
			CreatedAt:        creT,
			UpdatedAt:        updT,
			LastEventAt:      updT,
		})
		if err := insertCaseOrIgnoreTx(ctx, tx, c); err != nil {
			return 0, err
		}
		_, _ = appendCaseEventTx(ctx, tx, core.CaseEvent{
			CaseID:     c.ID,
			SessionID:  ls.id,
			DedupeKey:  "backfill:session:" + ls.id,
			Source:     "backfill",
			Kind:       "created",
			Fact:       truncateStrSimple(sum, 300),
			OccurredAt: updT,
		})
		sessionToCase[ls.id] = c.ID
		touchedCaseIDs[c.ID] = true
		createdCount++
	}

	// 2. Backfill recent 14d inbox_items (alerts / signals).
	if iRows, iErr := tx.QueryContext(ctx, `
SELECT id, zone, level, title, summary, linked_session_id, created_at
FROM inbox_items
WHERE created_at >= ?
ORDER BY created_at DESC
LIMIT 120`, cutoff); iErr == nil {
		type legacyInbox struct {
			id, zone, level, title, summary, linkedSess, createdS string
		}
		var inboxes []legacyInbox
		for iRows.Next() {
			var li legacyInbox
			if iRows.Scan(&li.id, &li.zone, &li.level, &li.title, &li.summary, &li.linkedSess, &li.createdS) == nil {
				inboxes = append(inboxes, li)
			}
		}
		_ = iRows.Close()
		for _, li := range inboxes {
			if strings.EqualFold(li.level, "ignore") || strings.EqualFold(li.level, "p3") {
				continue
			}
			creT, _ := time.Parse(time.RFC3339Nano, li.createdS)
			if creT.IsZero() {
				creT = now
			}
			cid := sessionToCase[li.linkedSess]
			if cid == "" {
				st := core.CaseStatusOpen
				if now.Sub(creT) > 48*time.Hour {
					st = core.CaseStatusResolved
				}
				c := normalizeCaseForWrite(core.Case{
					ID:               "case_ib_" + sanitizeIDPart(li.id),
					Zone:             core.NormalizeWorldZone(li.zone),
					Kind:             core.CaseKindIncident,
					Status:           st,
					Priority:         core.NormalizePriority(li.level),
					Title:            truncateStrSimple(li.title, 90),
					Summary:          truncateStrSimple(li.summary, 400),
					Fingerprint:      "inbox:" + li.id,
					PrimarySessionID: li.linkedSess,
					SourceSurface:    "feishu-auto-alert",
					Audience:         core.WorldAudiencePrivate,
					CreatedAt:        creT,
					UpdatedAt:        creT,
					LastEventAt:      creT,
				})
				if err := insertCaseOrIgnoreTx(ctx, tx, c); err == nil {
					cid = c.ID
					createdCount++
				}
			}
			if cid != "" {
				_, _ = appendCaseEventTx(ctx, tx, core.CaseEvent{
					CaseID:     cid,
					SessionID:  li.linkedSess,
					DedupeKey:  "backfill:inbox:" + li.id,
					Source:     "inbox",
					Kind:       "alert",
					Fact:       truncateStrSimple(li.title+" — "+li.summary, 320),
					OccurredAt: creT,
				})
				touchedCaseIDs[cid] = true
			}
		}
	}

	// 3. Backfill ALL pending decision cards (even older than 14d) + recent 14d resolved cards.
	if dRows, dErr := tx.QueryContext(ctx, `
SELECT id, session_id, title, summary, state, picked_option, created_at
FROM decision_cards
WHERE state = 'pending' OR created_at >= ?
ORDER BY created_at DESC
LIMIT 100`, cutoff); dErr == nil {
		type legacyDec struct {
			id, sessID, title, summary, state, picked, createdS string
		}
		var decs []legacyDec
		for dRows.Next() {
			var ld legacyDec
			if dRows.Scan(&ld.id, &ld.sessID, &ld.title, &ld.summary, &ld.state, &ld.picked, &ld.createdS) == nil {
				decs = append(decs, ld)
			}
		}
		_ = dRows.Close()
		for _, ld := range decs {
			creT, _ := time.Parse(time.RFC3339Nano, ld.createdS)
			if creT.IsZero() {
				creT = now
			}
			cid := sessionToCase[ld.sessID]
			if cid == "" {
				st := core.CaseStatusResolved
				if ld.state == core.DecisionStatePending {
					st = core.CaseStatusWaitingUser
				}
				c := normalizeCaseForWrite(core.Case{
					ID:               "case_dc_" + sanitizeIDPart(ld.id),
					Zone:             resolveSessionZone(ld.sessID),
					Kind:             core.CaseKindIncident,
					Status:           st,
					Priority:         "P1",
					Title:            truncateStrSimple(ld.title, 90),
					Summary:          truncateStrSimple(ld.summary, 400),
					NextAction:       ld.picked,
					Fingerprint:      "decision:" + ld.id,
					PrimarySessionID: ld.sessID,
					SourceSurface:    "super_router",
					Audience:         core.WorldAudiencePrivate,
					CreatedAt:        creT,
					UpdatedAt:        creT,
					LastEventAt:      creT,
				})
				if err := insertCaseOrIgnoreTx(ctx, tx, c); err == nil {
					cid = c.ID
					createdCount++
				}
			}
			if cid != "" {
				_, _ = tx.ExecContext(ctx, `UPDATE decision_cards SET case_id = ? WHERE id = ? AND case_id = ''`, cid, ld.id)
				if ld.state == core.DecisionStatePending {
					_, _ = tx.ExecContext(ctx, `UPDATE cases SET status = 'waiting_user', updated_at = ? WHERE id = ?`, now.Format(time.RFC3339Nano), cid)
				}
				_, _ = appendCaseEventTx(ctx, tx, core.CaseEvent{
					CaseID:     cid,
					SessionID:  ld.sessID,
					DedupeKey:  "backfill:decision:" + ld.id,
					Source:     "decision_card",
					Kind:       "decision_created",
					Fact:       truncateStrSimple(ld.title+" ["+ld.state+"] "+ld.picked, 320),
					OccurredAt: creT,
				})
				touchedCaseIDs[cid] = true
			}
		}
	}

	// 4. Backfill recent 14d delegations (batch_id groups together; empty batch_id gets per-delegation Case).
	if gRows, gErr := tx.QueryContext(ctx, `
SELECT id, batch_id, parent_session_id, child_session_id, preset_id, preset_name, task, status, result_summary, created_at
FROM delegations
WHERE created_at >= ?
ORDER BY created_at DESC
LIMIT 150`, cutoff); gErr == nil {
		type legacyDlg struct {
			id, batchID, parentID, childID, presetID, presetName, task, status, summary, createdS string
		}
		var dlgs []legacyDlg
		for gRows.Next() {
			var ld legacyDlg
			if gRows.Scan(&ld.id, &ld.batchID, &ld.parentID, &ld.childID, &ld.presetID, &ld.presetName, &ld.task, &ld.status, &ld.summary, &ld.createdS) == nil {
				dlgs = append(dlgs, ld)
			}
		}
		_ = gRows.Close()
		batchToCase := make(map[string]string)
		for _, ld := range dlgs {
			creT, _ := time.Parse(time.RFC3339Nano, ld.createdS)
			if creT.IsZero() {
				creT = now
			}
			cid := sessionToCase[ld.parentID]
			if cid == "" && ld.batchID != "" {
				cid = batchToCase[ld.batchID]
			}
			if cid == "" {
				groupKey := ld.batchID
				if groupKey == "" {
					groupKey = ld.id
				}
				st := core.CaseStatusResolved
				if ld.status == "running" || ld.status == "deferred" || ld.status == "dispatching" {
					st = core.CaseStatusInvestigating
				}
				dlgZone := resolveSessionZone(ld.parentID)
				if _, ok := sessionZoneMap[strings.TrimSpace(ld.parentID)]; !ok {
					dlgZone = resolveSessionZone(ld.childID)
				}
				c := normalizeCaseForWrite(core.Case{
					ID:               "case_dg_" + sanitizeIDPart(groupKey),
					Zone:             dlgZone,
					Kind:             inferCaseKindFromLegacy(ld.presetID, "", ld.task),
					Status:           st,
					Priority:         "P2",
					Title:            truncateStrSimple(ld.task, 90),
					Summary:          truncateStrSimple(firstNonEmpty(ld.summary, ld.task), 400),
					Fingerprint:      "delegation:" + groupKey,
					Entities:         dedupeStrings([]string{ld.presetID, ld.presetName}, 4),
					PrimarySessionID: ld.childID,
					SourceSurface:    "delegation",
					Audience:         core.WorldAudiencePrivate,
					CreatedAt:        creT,
					UpdatedAt:        creT,
					LastEventAt:      creT,
				})
				if err := insertCaseOrIgnoreTx(ctx, tx, c); err == nil {
					cid = c.ID
					createdCount++
					if ld.batchID != "" {
						batchToCase[ld.batchID] = cid
					}
				}
			}
			if cid != "" {
				_, _ = appendCaseEventTx(ctx, tx, core.CaseEvent{
					CaseID:     cid,
					SessionID:  ld.childID,
					DedupeKey:  "backfill:delegation:" + ld.id,
					Source:     "delegation",
					Kind:       "delegation_done",
					Fact:       truncateStrSimple(fmt.Sprintf("%s [%s]: %s", ld.presetName, ld.status, firstNonEmpty(ld.summary, ld.task)), 320),
					OccurredAt: creT,
				})
				touchedCaseIDs[cid] = true
			}
		}
	}

	// 5. Refresh FTS5 for all touched cases inside the same transaction.
	for cid := range touchedCaseIDs {
		if err := refreshCaseFTSTx(ctx, tx, cid); err != nil {
			return 0, err
		}
	}

	_, err = tx.ExecContext(ctx, `
INSERT INTO world_meta (key, value, updated_at) VALUES (?, '1', ?)
ON CONFLICT(key) DO UPDATE SET value = '1', updated_at = excluded.updated_at`,
		markerKey, now.Format(time.RFC3339Nano))
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return createdCount, nil
}

func insertCaseOrIgnoreTx(ctx context.Context, tx *sql.Tx, c core.Case) error {
	entJSON, _ := json.Marshal(c.Entities)
	if len(c.Entities) == 0 {
		entJSON = []byte("[]")
	}
	resolved := ""
	if c.ResolvedAt != nil {
		resolved = c.ResolvedAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO cases (
	id, zone, kind, status, priority, title, summary, next_action, fingerprint,
	entities_json, primary_session_id, source_surface, source_chat_id, audience,
	version, created_at, updated_at, last_event_at, resolved_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Zone, string(c.Kind), string(c.Status), c.Priority, c.Title, c.Summary, c.NextAction, c.Fingerprint,
		string(entJSON), c.PrimarySessionID, c.SourceSurface, c.SourceChatID, c.Audience,
		c.Version, c.CreatedAt.UTC().Format(time.RFC3339Nano), c.UpdatedAt.UTC().Format(time.RFC3339Nano),
		c.LastEventAt.UTC().Format(time.RFC3339Nano), resolved,
	)
	return err
}

func inferCaseKindFromLegacy(preset, category, title string) core.CaseKind {
	p := strings.ToLower(strings.TrimSpace(preset))
	c := strings.ToLower(strings.TrimSpace(category))
	t := strings.ToLower(strings.TrimSpace(title))
	switch {
	case p == "rsi" || strings.Contains(t, "rsi"):
		return core.CaseKindRSI
	case p == "incident-triage" || c == "ops" || strings.Contains(t, "告警") || strings.Contains(t, "[p0") || strings.Contains(t, "[p1"):
		return core.CaseKindIncident
	case strings.HasPrefix(t, "[群·"):
		return core.CaseKindGroupTopic
	case c == "coding" || c == "debug" || p == "mr-reviewer":
		return core.CaseKindCoding
	case c == "research" || p == "architect":
		return core.CaseKindResearch
	default:
		return core.CaseKindGeneral
	}
}

func sanitizeIDPart(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		}
		if b.Len() >= 28 {
			break
		}
	}
	if b.Len() == 0 {
		return "legacy"
	}
	return b.String()
}

func truncateStrSimple(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "..."
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
