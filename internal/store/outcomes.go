package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func (s *Store) migrateOutcomeTables() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS turn_outcomes (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			zone TEXT NOT NULL DEFAULT 'corp',
			audience TEXT NOT NULL DEFAULT 'private',
			source_chat_id TEXT NOT NULL DEFAULT '',
			request_id TEXT NOT NULL DEFAULT '',
			task_id TEXT NOT NULL DEFAULT '',
			batch_id TEXT NOT NULL DEFAULT '',
			start_seq INTEGER NOT NULL DEFAULT 0,
			terminal_seq INTEGER NOT NULL DEFAULT 0,
			origin TEXT NOT NULL DEFAULT 'user',
			status TEXT NOT NULL DEFAULT 'completed',
			empty INTEGER NOT NULL DEFAULT 0,
			user_intent TEXT NOT NULL DEFAULT '',
			deliverable TEXT NOT NULL DEFAULT '',
			entities_json TEXT NOT NULL DEFAULT '[]',
			decision_ids_json TEXT NOT NULL DEFAULT '[]',
			delegation_ids_json TEXT NOT NULL DEFAULT '[]',
			created_at TEXT NOT NULL,
			UNIQUE(session_id, terminal_seq)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_turn_outcomes_session ON turn_outcomes(session_id, terminal_seq DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_turn_outcomes_zone_time ON turn_outcomes(zone, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_turn_outcomes_task ON turn_outcomes(task_id) WHERE task_id != ''`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS turn_outcomes_fts USING fts5(
			outcome_id UNINDEXED,
			zone UNINDEXED,
			entities,
			user_intent,
			deliverable
		)`,
		`CREATE TABLE IF NOT EXISTS memory_proposals (
			id TEXT PRIMARY KEY,
			dream_run_id TEXT NOT NULL DEFAULT '',
			op TEXT NOT NULL,
			target_topic TEXT NOT NULL,
			source_topics_json TEXT NOT NULL DEFAULT '[]',
			scope TEXT NOT NULL DEFAULT 'general',
			kind TEXT NOT NULL DEFAULT 'note',
			aliases_json TEXT NOT NULL DEFAULT '[]',
			rationale TEXT NOT NULL DEFAULT '',
			proposed_body TEXT NOT NULL DEFAULT '',
			base_content_hash TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			created_at TEXT NOT NULL,
			resolved_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_memory_proposals_status ON memory_proposals(status, created_at DESC)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate outcome/proposal tables: %w", err)
		}
	}
	return nil
}

// UpsertTurnOutcome persists a deterministic TurnOutcome and atomically updates turn_outcomes_fts.
func (s *Store) UpsertTurnOutcome(ctx context.Context, o core.TurnOutcome) (core.TurnOutcome, error) {
	if strings.TrimSpace(o.SessionID) == "" {
		return o, fmt.Errorf("session_id is required")
	}
	if o.ID == "" {
		o.ID = fmt.Sprintf("out_%s_%d", o.SessionID, o.TerminalSeq)
	}
	o.Zone = core.NormalizeWorldZone(o.Zone)
	o.Audience = core.NormalizeWorldAudience(o.Audience)
	if o.CreatedAt.IsZero() {
		o.CreatedAt = time.Now().UTC()
	}
	entJSON, _ := json.Marshal(o.Entities)
	decJSON, _ := json.Marshal(o.DecisionIDs)
	dlgJSON, _ := json.Marshal(o.DelegationIDs)
	emptyInt := 0
	if o.Empty {
		emptyInt = 1
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return o, err
	}
	defer func() { _ = tx.Rollback() }()

	// Guard against async turn finalization recreating orphan outcomes after session deletion.
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id = ?`, o.SessionID).Scan(&exists); err != nil {
		if err == sql.ErrNoRows {
			return o, ErrNotFound
		}
		return o, err
	}

	// Preserve existing ID if (session_id, terminal_seq) already exists so FTS stays cleanly keyed.
	var existingID string
	if err := tx.QueryRowContext(ctx,
		`SELECT id FROM turn_outcomes WHERE session_id = ? AND terminal_seq = ?`,
		o.SessionID, int64(o.TerminalSeq),
	).Scan(&existingID); err == nil && existingID != "" {
		o.ID = existingID
	}

	_, err = tx.ExecContext(ctx, `
INSERT INTO turn_outcomes (
	id, session_id, zone, audience, source_chat_id, request_id, task_id, batch_id,
	start_seq, terminal_seq, origin, status, empty, user_intent, deliverable,
	entities_json, decision_ids_json, delegation_ids_json, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(session_id, terminal_seq) DO UPDATE SET
	zone = excluded.zone,
	audience = excluded.audience,
	source_chat_id = excluded.source_chat_id,
	request_id = excluded.request_id,
	task_id = CASE WHEN excluded.task_id != '' THEN excluded.task_id ELSE turn_outcomes.task_id END,
	batch_id = CASE WHEN excluded.batch_id != '' THEN excluded.batch_id ELSE turn_outcomes.batch_id END,
	start_seq = excluded.start_seq,
	origin = excluded.origin,
	status = excluded.status,
	empty = excluded.empty,
	user_intent = excluded.user_intent,
	deliverable = excluded.deliverable,
	entities_json = excluded.entities_json,
	decision_ids_json = excluded.decision_ids_json,
	delegation_ids_json = excluded.delegation_ids_json
`,
		o.ID, o.SessionID, o.Zone, o.Audience, strings.TrimSpace(o.SourceChatID),
		strings.TrimSpace(o.RequestID), strings.TrimSpace(o.TaskID), strings.TrimSpace(o.BatchID),
		int64(o.StartSeq), int64(o.TerminalSeq), strings.TrimSpace(o.Origin), strings.TrimSpace(o.Status),
		emptyInt, o.UserIntent, o.Deliverable, string(entJSON), string(decJSON), string(dlgJSON),
		o.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return o, fmt.Errorf("upsert turn outcome: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM turn_outcomes_fts WHERE outcome_id = ?`, o.ID); err != nil {
		return o, fmt.Errorf("delete turn_outcomes_fts: %w", err)
	}
	if !o.Empty && (strings.TrimSpace(o.Deliverable) != "" || strings.TrimSpace(o.UserIntent) != "" || len(o.Entities) > 0) {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO turn_outcomes_fts (outcome_id, zone, entities, user_intent, deliverable)
VALUES (?, ?, ?, ?, ?)`,
			o.ID, o.Zone, strings.Join(o.Entities, " "), o.UserIntent, o.Deliverable,
		); err != nil {
			return o, fmt.Errorf("insert turn_outcomes_fts: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return o, err
	}
	return o, nil
}

const turnOutcomeSelectCols = `id, session_id, zone, audience, source_chat_id, request_id, task_id, batch_id,
	start_seq, terminal_seq, origin, status, empty, user_intent, deliverable,
	entities_json, decision_ids_json, delegation_ids_json, created_at`

func scanTurnOutcome(scanner interface{ Scan(dest ...any) error }) (core.TurnOutcome, error) {
	var (
		o                                   core.TurnOutcome
		startSeq, termSeq                   int64
		emptyInt                            int
		entJSON, decJSON, dlgJSON, createdS string
	)
	if err := scanner.Scan(
		&o.ID, &o.SessionID, &o.Zone, &o.Audience, &o.SourceChatID, &o.RequestID, &o.TaskID, &o.BatchID,
		&startSeq, &termSeq, &o.Origin, &o.Status, &emptyInt, &o.UserIntent, &o.Deliverable,
		&entJSON, &decJSON, &dlgJSON, &createdS,
	); err != nil {
		return o, err
	}
	if startSeq > 0 {
		o.StartSeq = uint64(startSeq)
	}
	if termSeq > 0 {
		o.TerminalSeq = uint64(termSeq)
	}
	o.Empty = emptyInt != 0
	_ = json.Unmarshal([]byte(entJSON), &o.Entities)
	_ = json.Unmarshal([]byte(decJSON), &o.DecisionIDs)
	_ = json.Unmarshal([]byte(dlgJSON), &o.DelegationIDs)
	o.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdS)
	return o, nil
}

func (s *Store) ListTurnOutcomesForSession(ctx context.Context, sessionID string, limit int) ([]core.TurnOutcome, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.rdb().QueryContext(ctx,
		`SELECT `+turnOutcomeSelectCols+` FROM turn_outcomes WHERE session_id = ? ORDER BY terminal_seq DESC LIMIT ?`,
		sessionID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]core.TurnOutcome, 0)
	for rows.Next() {
		o, err := scanTurnOutcome(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Store) ListRecentTurnOutcomes(ctx context.Context, zone string, since time.Time, includeEmpty bool, limit int) ([]core.TurnOutcome, error) {
	if limit <= 0 {
		limit = 30
	}
	clauses := []string{"1=1"}
	args := []any{}
	if strings.TrimSpace(zone) != "" {
		clauses = append(clauses, "zone = ?")
		args = append(args, core.NormalizeWorldZone(zone))
	}
	if !since.IsZero() {
		clauses = append(clauses, "created_at >= ?")
		args = append(args, since.UTC().Format(time.RFC3339Nano))
	}
	if !includeEmpty {
		clauses = append(clauses, "empty = 0")
	}
	args = append(args, limit)
	rows, err := s.rdb().QueryContext(ctx,
		`SELECT `+turnOutcomeSelectCols+` FROM turn_outcomes WHERE `+strings.Join(clauses, " AND ")+` ORDER BY created_at DESC LIMIT ?`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]core.TurnOutcome, 0)
	for rows.Next() {
		o, err := scanTurnOutcome(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// ListTurnOutcomesSinceAsc returns non-empty TurnOutcomes strictly after since in chronological
// ascending order (created_at ASC, id ASC) so incremental cursors never skip intermediate items.
func (s *Store) ListTurnOutcomesSinceAsc(ctx context.Context, zone string, since time.Time, limit int) ([]core.TurnOutcome, error) {
	if limit <= 0 {
		limit = 10
	}
	clauses := []string{"empty = 0"}
	args := []any{}
	if strings.TrimSpace(zone) != "" {
		clauses = append(clauses, "zone = ?")
		args = append(args, core.NormalizeWorldZone(zone))
	}
	if !since.IsZero() {
		clauses = append(clauses, "created_at > ?")
		args = append(args, since.UTC().Format(time.RFC3339Nano))
	}
	args = append(args, limit)
	rows, err := s.rdb().QueryContext(ctx,
		`SELECT `+turnOutcomeSelectCols+` FROM turn_outcomes WHERE `+strings.Join(clauses, " AND ")+` ORDER BY created_at ASC, id ASC LIMIT ?`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]core.TurnOutcome, 0)
	for rows.Next() {
		o, err := scanTurnOutcome(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// AutoBindSessionProjectIfEmpty atomically binds a detected project and its prepared workspace
// directories ONLY when the session still has no project, is unlocked, and has no repo/worktree/mounts.
func (s *Store) AutoBindSessionProjectIfEmpty(
	ctx context.Context,
	sessionID, projectID, nodeID, repoPath, worktreePath, branch string,
	mounts []core.WorkspaceMount,
) (bool, error) {
	mountsJSON, _ := json.Marshal(mounts)
	res, err := s.db.ExecContext(ctx, `
UPDATE sessions
SET project_id = ?, node_id = ?, repo_path = ?, worktree_path = ?, branch = ?, mounts_json = ?
WHERE id = ?
  AND project_id = ''
  AND project_locked = 0
  AND repo_path = ''
  AND worktree_path = ''
  AND (mounts_json = '' OR mounts_json = '[]' OR mounts_json = 'null')`,
		strings.TrimSpace(projectID),
		strings.TrimSpace(nodeID),
		strings.TrimSpace(repoPath),
		strings.TrimSpace(worktreePath),
		strings.TrimSpace(branch),
		string(mountsJSON),
		strings.TrimSpace(sessionID),
	)
	if err != nil {
		return false, fmt.Errorf("auto-bind project for session %q: %w", sessionID, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// SearchTurnOutcomesFTS searches non-empty TurnOutcomes with strict zone & audience isolation.
func (s *Store) SearchTurnOutcomesFTS(ctx context.Context, query, zone string, limit int) ([]core.TurnOutcome, error) {
	return s.SearchTurnOutcomesScoped(ctx, query, zone, "", "", limit)
}

// SearchTurnOutcomesScoped searches non-empty TurnOutcomes with explicit zone, audience, and
// source_chat_id boundaries (fail-closed when audience == public_group without chat_id).
func (s *Store) SearchTurnOutcomesScoped(ctx context.Context, query, zone, audience, sourceChatID string, limit int) ([]core.TurnOutcome, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return []core.TurnOutcome{}, nil
	}
	if limit <= 0 {
		limit = 10
	}
	normZone := ""
	if strings.TrimSpace(zone) != "" {
		normZone = core.NormalizeWorldZone(zone)
	}
	normAud := strings.TrimSpace(audience)
	chatID := strings.TrimSpace(sourceChatID)
	if normAud == core.WorldAudiencePublicGroup || normAud == "group" {
		normAud = core.WorldAudiencePublicGroup
		if chatID == "" {
			return []core.TurnOutcome{}, nil
		}
	}

	ftsQ := buildWorldFTSQuery(q)
	if ftsQ != "" {
		clauses := []string{"turn_outcomes_fts MATCH ?", "o.empty = 0"}
		args := []any{ftsQ}
		if normZone != "" {
			clauses = append(clauses, "o.zone = ?")
			args = append(args, normZone)
		}
		if normAud == core.WorldAudiencePublicGroup {
			clauses = append(clauses, "o.audience = ?", "o.source_chat_id = ?")
			args = append(args, core.WorldAudiencePublicGroup, chatID)
		}
		args = append(args, limit)
		sqlQ := `SELECT o.id, o.session_id, o.zone, o.audience, o.source_chat_id, o.request_id, o.task_id, o.batch_id,
			o.start_seq, o.terminal_seq, o.origin, o.status, o.empty, o.user_intent, o.deliverable,
			o.entities_json, o.decision_ids_json, o.delegation_ids_json, o.created_at
		FROM turn_outcomes_fts
		JOIN turn_outcomes o ON o.id = turn_outcomes_fts.outcome_id
		WHERE ` + strings.Join(clauses, " AND ") + `
		ORDER BY bm25(turn_outcomes_fts) ASC, o.created_at DESC
		LIMIT ?`
		if rows, err := s.rdb().QueryContext(ctx, sqlQ, args...); err == nil {
			defer rows.Close()
			out := make([]core.TurnOutcome, 0)
			for rows.Next() {
				o, sErr := scanTurnOutcome(rows)
				if sErr == nil {
					out = append(out, o)
				}
			}
			if len(out) > 0 {
				return out, nil
			}
		}
	}

	// Substring LIKE fallback for CJK / exact ID queries.
	like := "%" + q + "%"
	clauses := []string{"empty = 0", "(entities_json LIKE ? OR user_intent LIKE ? OR deliverable LIKE ?)"}
	args := []any{like, like, like}
	if normZone != "" {
		clauses = append(clauses, "zone = ?")
		args = append(args, normZone)
	}
	if normAud == core.WorldAudiencePublicGroup {
		clauses = append(clauses, "audience = ?", "source_chat_id = ?")
		args = append(args, core.WorldAudiencePublicGroup, chatID)
	}
	args = append(args, limit)
	rows, err := s.rdb().QueryContext(ctx,
		`SELECT `+turnOutcomeSelectCols+` FROM turn_outcomes WHERE `+strings.Join(clauses, " AND ")+` ORDER BY created_at DESC LIMIT ?`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]core.TurnOutcome, 0)
	for rows.Next() {
		o, err := scanTurnOutcome(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// UpdateSessionSummaryMeta performs a targeted, field-level update of display/classification metadata
// without overwriting concurrent runtime fields (status, active worker, native_session_id, etc.).
func (s *Store) UpdateSessionSummaryMeta(ctx context.Context, sessionID string, patch core.SessionSummaryMetaPatch) error {
	sets := make([]string, 0, 7)
	args := make([]any, 0, 8)
	if patch.Title != nil {
		sets = append(sets, "title = ?")
		args = append(args, *patch.Title)
	}
	if patch.TitleLocked != nil {
		v := 0
		if *patch.TitleLocked {
			v = 1
		}
		sets = append(sets, "title_locked = ?")
		args = append(args, v)
	}
	if patch.Category != nil {
		sets = append(sets, "category = ?")
		args = append(args, string(*patch.Category))
	}
	if patch.Tags != nil {
		b, _ := json.Marshal(*patch.Tags)
		sets = append(sets, "tags_json = ?")
		args = append(args, string(b))
	}
	if patch.ProjectID != nil {
		sets = append(sets, "project_id = ?")
		args = append(args, *patch.ProjectID)
	}
	if patch.SummaryTurnCount != nil {
		sets = append(sets, "summary_turn_count = ?")
		args = append(args, *patch.SummaryTurnCount)
	}
	if len(sets) == 0 {
		return nil
	}
	args = append(args, sessionID)
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET `+strings.Join(sets, ", ")+` WHERE id = ?`,
		args...,
	)
	if err != nil {
		return fmt.Errorf("update session summary meta %q: %w", sessionID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Memory Proposals (Dream safe diff approval queue) ---

func (s *Store) InsertMemoryProposal(ctx context.Context, p core.MemoryProposal) error {
	if p.ID == "" {
		return fmt.Errorf("memory proposal id is required")
	}
	if p.Status == "" {
		p.Status = "pending"
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	srcJSON, _ := json.Marshal(p.SourceTopics)
	aliasJSON, _ := json.Marshal(p.Aliases)
	resAt := ""
	if p.ResolvedAt != nil && !p.ResolvedAt.IsZero() {
		resAt = p.ResolvedAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO memory_proposals (
	id, dream_run_id, op, target_topic, source_topics_json, scope, kind, aliases_json,
	rationale, proposed_body, base_content_hash, status, created_at, resolved_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.DreamRunID, p.Op, p.TargetTopic, string(srcJSON), p.Scope, p.Kind, string(aliasJSON),
		p.Rationale, p.ProposedBody, p.BaseContentHash, p.Status,
		p.CreatedAt.UTC().Format(time.RFC3339Nano), resAt,
	)
	return err
}

func (s *Store) HasPendingMemoryProposal(ctx context.Context, targetTopic string) (bool, error) {
	var cnt int
	err := s.rdb().QueryRowContext(ctx,
		`SELECT COUNT(1) FROM memory_proposals WHERE lower(target_topic) = lower(?) AND status = 'pending'`,
		strings.TrimSpace(targetTopic),
	).Scan(&cnt)
	return cnt > 0, err
}

const memoryProposalCols = `id, dream_run_id, op, target_topic, source_topics_json, scope, kind, aliases_json,
	rationale, proposed_body, base_content_hash, status, created_at, resolved_at`

func scanMemoryProposal(scanner interface{ Scan(dest ...any) error }) (core.MemoryProposal, error) {
	var (
		p                              core.MemoryProposal
		srcJSON, aliasJSON, creS, resS string
	)
	if err := scanner.Scan(
		&p.ID, &p.DreamRunID, &p.Op, &p.TargetTopic, &srcJSON, &p.Scope, &p.Kind, &aliasJSON,
		&p.Rationale, &p.ProposedBody, &p.BaseContentHash, &p.Status, &creS, &resS,
	); err != nil {
		return p, err
	}
	_ = json.Unmarshal([]byte(srcJSON), &p.SourceTopics)
	_ = json.Unmarshal([]byte(aliasJSON), &p.Aliases)
	p.CreatedAt, _ = time.Parse(time.RFC3339Nano, creS)
	if strings.TrimSpace(resS) != "" {
		if t, err := time.Parse(time.RFC3339Nano, resS); err == nil {
			p.ResolvedAt = &t
		}
	}
	return p, nil
}

func (s *Store) GetMemoryProposal(ctx context.Context, id string) (core.MemoryProposal, error) {
	row := s.rdb().QueryRowContext(ctx, `SELECT `+memoryProposalCols+` FROM memory_proposals WHERE id = ?`, id)
	p, err := scanMemoryProposal(row)
	if err == sql.ErrNoRows {
		return p, ErrNotFound
	}
	return p, err
}

func (s *Store) ListMemoryProposals(ctx context.Context, status string, limit int) ([]core.MemoryProposal, error) {
	if limit <= 0 {
		limit = 30
	}
	status = strings.ToLower(strings.TrimSpace(status))
	var (
		rows *sql.Rows
		err  error
	)
	if status == "" || status == "all" {
		rows, err = s.rdb().QueryContext(ctx,
			`SELECT `+memoryProposalCols+` FROM memory_proposals ORDER BY created_at DESC LIMIT ?`, limit)
	} else {
		rows, err = s.rdb().QueryContext(ctx,
			`SELECT `+memoryProposalCols+` FROM memory_proposals WHERE status = ? ORDER BY created_at DESC LIMIT ?`, status, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]core.MemoryProposal, 0)
	for rows.Next() {
		p, err := scanMemoryProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) ResolveMemoryProposal(ctx context.Context, id, status string) (core.MemoryProposal, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx,
		`UPDATE memory_proposals SET status = ?, resolved_at = ? WHERE id = ? AND status = 'pending'`,
		status, now, id,
	)
	if err != nil {
		return core.MemoryProposal{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return s.GetMemoryProposal(ctx, id)
	}
	return s.GetMemoryProposal(ctx, id)
}

// CleanupLegacyZombieCases deterministically repairs legacy cases corrupted by the old
// waiting_user absorbing-state bug and self-command P1 incident mislabeling.
func (s *Store) CleanupLegacyZombieCases(ctx context.Context, staleDays int) (unblockedWaiting int, demotedSelfCmd int, archivedStale int, err error) {
	if staleDays <= 0 {
		staleDays = 5
	}
	now := time.Now().UTC()
	staleCutoff := now.Add(-time.Duration(staleDays) * 24 * time.Hour).Format(time.RFC3339Nano)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, 0, err
	}
	defer func() { _ = tx.Rollback() }()

	// 1. Demote legacy self-command inbox items wrongly typed as P1 incident.
	if res, e := tx.ExecContext(ctx, `
UPDATE cases
SET kind = 'group_topic', priority = 'P2', version = version + 1, updated_at = ?
WHERE kind = 'incident' AND (fingerprint LIKE 'inbox:selfcmd:%' OR title LIKE '[群自发指令%')`,
		now.Format(time.RFC3339Nano),
	); e == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			demotedSelfCmd = int(n)
		}
	}

	// 2. Unstick waiting_user cases that have ZERO pending decision cards.
	if res, e := tx.ExecContext(ctx, `
UPDATE cases
SET status = CASE WHEN last_event_at < ? THEN 'archived' ELSE 'open' END,
    version = version + 1,
    updated_at = ?
WHERE status = 'waiting_user'
  AND NOT EXISTS (
    SELECT 1 FROM decision_cards dc
    WHERE dc.case_id = cases.id AND dc.state = 'pending'
  )`,
		staleCutoff, now.Format(time.RFC3339Nano),
	); e == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			unblockedWaiting = int(n)
		}
	}

	// 3. Archive ancient open/investigating cases inactive for > staleDays with no pending decisions.
	if res, e := tx.ExecContext(ctx, `
UPDATE cases
SET status = 'archived', version = version + 1, updated_at = ?
WHERE status IN ('open', 'investigating')
  AND last_event_at < ?
  AND NOT EXISTS (
    SELECT 1 FROM decision_cards dc
    WHERE dc.case_id = cases.id AND dc.state = 'pending'
  )`,
		now.Format(time.RFC3339Nano), staleCutoff,
	); e == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			archivedStale = int(n)
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, 0, 0, err
	}
	return unblockedWaiting, demotedSelfCmd, archivedStale, nil
}
