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

func (s *Store) migrateSuperTables() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS decision_cards (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			case_id TEXT NOT NULL DEFAULT '',
			event_seq INTEGER NOT NULL DEFAULT 0,
			kind TEXT NOT NULL DEFAULT 'opt',
			title TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL DEFAULT '',
			options_json TEXT NOT NULL DEFAULT '[]',
			state TEXT NOT NULL DEFAULT 'pending',
			picked_option TEXT NOT NULL DEFAULT '',
			picked_note TEXT NOT NULL DEFAULT '',
			topic TEXT NOT NULL DEFAULT '',
			source_worker TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			resolved_at TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE INDEX IF NOT EXISTS idx_decision_cards_session ON decision_cards(session_id, created_at DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_decision_cards_state ON decision_cards(state, created_at DESC);`,
		`CREATE TABLE IF NOT EXISTS super_handovers (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			trigger TEXT NOT NULL DEFAULT 'manual',
			context_percent REAL NOT NULL DEFAULT 0,
			summary TEXT NOT NULL DEFAULT '',
			saved_memory_topic TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_super_handovers_session ON super_handovers(session_id, created_at DESC);`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate super tables: %w", err)
		}
	}
	if err := s.ensureColumn("decision_cards", "case_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_decision_cards_case ON decision_cards(case_id, state) WHERE case_id != '';`); err != nil {
		return fmt.Errorf("migrate decision_cards case index: %w", err)
	}
	return nil
}

func (s *Store) CreateDecisionCard(ctx context.Context, card core.DecisionCard) error {
	if card.CreatedAt.IsZero() {
		card.CreatedAt = time.Now().UTC()
	}
	if card.Kind == "" {
		card.Kind = core.DecisionKindOpt
	}
	if card.State == "" {
		card.State = core.DecisionStatePending
	}
	optsJSON, _ := json.Marshal(card.Options)
	resolved := ""
	if card.ResolvedAt != nil {
		resolved = card.ResolvedAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO decision_cards (
	id, session_id, case_id, event_seq, kind, title, summary, options_json, state,
	picked_option, picked_note, topic, source_worker, created_at, resolved_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		card.ID, card.SessionID, strings.TrimSpace(card.CaseID), card.EventSeq, card.Kind, card.Title, card.Summary,
		string(optsJSON), card.State, card.PickedOption, card.PickedNote, card.Topic,
		card.SourceWorker, card.CreatedAt.UTC().Format(time.RFC3339Nano), resolved,
	)
	return err
}

func (s *Store) GetDecisionCard(ctx context.Context, id string) (core.DecisionCard, error) {
	row := s.rdb().QueryRowContext(ctx, `
SELECT id, session_id, case_id, event_seq, kind, title, summary, options_json, state,
       picked_option, picked_note, topic, source_worker, created_at, resolved_at
FROM decision_cards WHERE id = ? LIMIT 1`, id)
	return scanDecisionCard(row)
}

func (s *Store) UpdateDecisionCard(ctx context.Context, card core.DecisionCard) error {
	resolved := ""
	if card.ResolvedAt != nil {
		resolved = card.ResolvedAt.UTC().Format(time.RFC3339Nano)
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE decision_cards SET
	case_id = ?, event_seq = ?, state = ?, picked_option = ?, picked_note = ?, resolved_at = ?
WHERE id = ?`,
		strings.TrimSpace(card.CaseID), card.EventSeq, card.State, card.PickedOption, card.PickedNote, resolved, card.ID,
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

// UpdateDecisionCardIfState performs an atomic conditional state transition on a decision card.
// Returns won=true only for the caller whose transition succeeded (eliminating duplicate-click races).
func (s *Store) UpdateDecisionCardIfState(ctx context.Context, card core.DecisionCard, allowedStates []string) (bool, error) {
	if len(allowedStates) == 0 {
		return false, fmt.Errorf("allowedStates is required")
	}
	resolved := ""
	if card.ResolvedAt != nil {
		resolved = card.ResolvedAt.UTC().Format(time.RFC3339Nano)
	}
	placeholders := make([]string, len(allowedStates))
	args := make([]any, 0, 7+len(allowedStates))
	args = append(args, strings.TrimSpace(card.CaseID), card.EventSeq, card.State, card.PickedOption, card.PickedNote, resolved, card.ID)
	for i, st := range allowedStates {
		placeholders[i] = "?"
		args = append(args, st)
	}
	q := fmt.Sprintf(`
UPDATE decision_cards SET
	case_id = ?, event_seq = ?, state = ?, picked_option = ?, picked_note = ?, resolved_at = ?
WHERE id = ? AND state IN (%s)`, strings.Join(placeholders, ","))
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// CountPendingDecisionsForCase returns how many decision cards linked to caseID remain in pending state.
func (s *Store) CountPendingDecisionsForCase(ctx context.Context, caseID string) (int, error) {
	caseID = strings.TrimSpace(caseID)
	if caseID == "" {
		return 0, nil
	}
	var cnt int
	err := s.rdb().QueryRowContext(ctx, `SELECT COUNT(*) FROM decision_cards WHERE case_id = ? AND state = 'pending'`, caseID).Scan(&cnt)
	return cnt, err
}

func (s *Store) ListDecisionCards(ctx context.Context, sessionID string, onlyPending bool, limit int) ([]core.DecisionCard, error) {
	if limit <= 0 {
		limit = 50
	}
	query := `
SELECT id, session_id, case_id, event_seq, kind, title, summary, options_json, state,
       picked_option, picked_note, topic, source_worker, created_at, resolved_at
FROM decision_cards WHERE session_id = ?`
	args := []any{sessionID}
	if onlyPending {
		query += ` AND state = 'pending'`
	}
	query += ` ORDER BY created_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.rdb().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.DecisionCard
	for rows.Next() {
		c, err := scanDecisionCard(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) ListAllPendingDecisions(ctx context.Context, limit int) ([]core.DecisionCard, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, session_id, case_id, event_seq, kind, title, summary, options_json, state,
       picked_option, picked_note, topic, source_worker, created_at, resolved_at
FROM decision_cards
WHERE state = 'pending'
ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.DecisionCard
	for rows.Next() {
		c, err := scanDecisionCard(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) CreateHandoverRecord(ctx context.Context, h core.SuperHandoverRecord) error {
	if h.CreatedAt.IsZero() {
		h.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO super_handovers (id, session_id, trigger, context_percent, summary, saved_memory_topic, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)`,
		h.ID, h.SessionID, h.Trigger, h.ContextPercent, h.Summary, h.SavedMemoryTopic,
		h.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) ListHandoverRecords(ctx context.Context, sessionID string, limit int) ([]core.SuperHandoverRecord, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, session_id, trigger, context_percent, summary, saved_memory_topic, created_at
FROM super_handovers WHERE session_id = ? ORDER BY created_at DESC LIMIT ?`, sessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.SuperHandoverRecord
	for rows.Next() {
		var (
			rec      core.SuperHandoverRecord
			createdS string
		)
		if err := rows.Scan(&rec.ID, &rec.SessionID, &rec.Trigger, &rec.ContextPercent, &rec.Summary, &rec.SavedMemoryTopic, &createdS); err != nil {
			return nil, err
		}
		rec.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdS)
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *Store) FindSuperSession(ctx context.Context) (core.Session, error) {
	return s.FindSuperSessionByZone(ctx, core.WorldZoneCorp)
}

// FindSuperSessionByZone looks up the zone-partitioned SuperBrain session (physically separating corp vs personal).
func (s *Store) FindSuperSessionByZone(ctx context.Context, zone string) (core.Session, error) {
	norm := core.NormalizeWorldZone(zone)
	var row *sql.Row
	if norm == core.WorldZonePersonal {
		row = s.rdb().QueryRowContext(ctx, `SELECT `+sessionSelectColumns+` FROM sessions WHERE is_super = 1 AND lower(zone) IN ('personal','general') ORDER BY updated_at DESC LIMIT 1`)
	} else {
		row = s.rdb().QueryRowContext(ctx, `SELECT `+sessionSelectColumns+` FROM sessions WHERE is_super = 1 AND lower(zone) NOT IN ('personal','general') ORDER BY updated_at DESC LIMIT 1`)
	}
	return scanSession(row)
}

func scanDecisionCard(rs rowScanner) (core.DecisionCard, error) {
	var (
		c         core.DecisionCard
		optsJSON  string
		createdS  string
		resolvedS string
	)
	err := rs.Scan(
		&c.ID, &c.SessionID, &c.CaseID, &c.EventSeq, &c.Kind, &c.Title, &c.Summary,
		&optsJSON, &c.State, &c.PickedOption, &c.PickedNote, &c.Topic,
		&c.SourceWorker, &createdS, &resolvedS,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return core.DecisionCard{}, ErrNotFound
		}
		return core.DecisionCard{}, err
	}
	if optsJSON != "" && optsJSON != "[]" && optsJSON != "null" {
		_ = json.Unmarshal([]byte(optsJSON), &c.Options)
	}
	c.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdS)
	if resolvedS != "" {
		if t, err := time.Parse(time.RFC3339Nano, resolvedS); err == nil {
			c.ResolvedAt = &t
		}
	}
	return c, nil
}
