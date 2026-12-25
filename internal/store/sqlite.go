package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/TyrantLucifer/axon/internal/core"
)

var ErrNotFound = errors.New("not found")

type Store struct {
	db     *sql.DB
	readDB *sql.DB
}

func Open(path string) (*Store, error) {
	isMemory := path == ":memory:" || strings.HasPrefix(path, "file::memory:")
	if !isMemory {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("create sqlite dir: %w", err)
		}
	}
	var dsn string
	if strings.HasPrefix(path, "file:") {
		dsn = path
	} else {
		dsn = fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)", path)
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}

	if isMemory {
		s.readDB = db
	} else {
		readDSN := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=query_only(ON)&_pragma=cache_size(-32000)", path)
		readDB, err := sql.Open("sqlite", readDSN)
		if err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("open sqlite reader: %w", err)
		}
		readDB.SetMaxOpenConns(8)
		readDB.SetMaxIdleConns(4)
		s.readDB = readDB
	}
	return s, nil
}

func (s *Store) rdb() *sql.DB {
	if s.readDB != nil {
		return s.readDB
	}
	return s.db
}

func (s *Store) Close() error {
	var firstErr error
	if s.readDB != nil && s.readDB != s.db {
		if err := s.readDB.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if s.db != nil {
		if err := s.db.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (s *Store) migrate() error {
	schema := `
CREATE TABLE IF NOT EXISTS projects (
	id             TEXT PRIMARY KEY,
	name           TEXT NOT NULL,
	description    TEXT NOT NULL DEFAULT '',
	repo_path      TEXT NOT NULL DEFAULT '',
	default_worker TEXT NOT NULL DEFAULT '',
	instructions   TEXT NOT NULL DEFAULT '',
	zone           TEXT NOT NULL DEFAULT 'default',
	created_at     TEXT NOT NULL,
	updated_at     TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
	id                 TEXT PRIMARY KEY,
	project_id         TEXT NOT NULL DEFAULT '',
	title              TEXT NOT NULL,
	status             TEXT NOT NULL,
	zone               TEXT NOT NULL DEFAULT 'default',
	repo_path          TEXT NOT NULL DEFAULT '',
	worktree_path      TEXT NOT NULL DEFAULT '',
	branch             TEXT NOT NULL DEFAULT '',
	worker_adapter     TEXT NOT NULL DEFAULT '',
	worker_model       TEXT NOT NULL DEFAULT '',
	worker_thinking    TEXT NOT NULL DEFAULT '',
	native_session_id  TEXT NOT NULL DEFAULT '',
	feishu_chat_id     TEXT NOT NULL DEFAULT '',
	feishu_root_msg_id TEXT NOT NULL DEFAULT '',
	feishu_card_msg_id TEXT NOT NULL DEFAULT '',
	created_at         TEXT NOT NULL,
	updated_at         TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_sessions_updated ON sessions(updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_sessions_feishu_root ON sessions(feishu_root_msg_id);

CREATE TABLE IF NOT EXISTS inbox_items (
	id                TEXT PRIMARY KEY,
	signal_id         TEXT NOT NULL UNIQUE,
	zone              TEXT NOT NULL DEFAULT 'default',
	level             TEXT NOT NULL,
	title             TEXT NOT NULL,
	summary           TEXT NOT NULL,
	suggested_actions TEXT NOT NULL DEFAULT '[]',
	linked_session_id TEXT NOT NULL DEFAULT '',
	created_at        TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS session_summaries (
	session_id TEXT PRIMARY KEY,
	title      TEXT NOT NULL,
	zone       TEXT NOT NULL DEFAULT 'default',
	summary    TEXT NOT NULL,
	workdir    TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);

CREATE VIRTUAL TABLE IF NOT EXISTS session_summaries_fts USING fts5(
	session_id UNINDEXED,
	title,
	summary
);

CREATE TABLE IF NOT EXISTS memory_entries (
	topic      TEXT PRIMARY KEY,
	zone       TEXT NOT NULL DEFAULT 'default',
	content    TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE VIRTUAL TABLE IF NOT EXISTS memory_entries_fts USING fts5(
	topic UNINDEXED,
	content
);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate sqlite schema: %w", err)
	}
	if err := s.ensureColumn("projects", "mounts_json", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	if err := s.ensureColumn("projects", "worktree_mode", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "project_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "mounts_json", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "worker_thinking", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "external_key", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "origin_host", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "title_locked", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "summary_turn_count", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("projects", "node_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "node_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "agent_preset_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "parent_session_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "forked_from_session_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "forked_at_seq", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "is_super", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "pinned", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "category", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "tags_json", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "category_locked", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("sessions", "project_locked", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("session_summaries", "workdir", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("inbox_items", "raw_content", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("inbox_items", "ai_summarized", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_sessions_project ON sessions(project_id)`); err != nil {
		return fmt.Errorf("create idx_sessions_project: %w", err)
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_sessions_external_key ON sessions(external_key)`); err != nil {
		return fmt.Errorf("create idx_sessions_external_key: %w", err)
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_sessions_native_session_id ON sessions(native_session_id)`); err != nil {
		return fmt.Errorf("create idx_sessions_native_session_id: %w", err)
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_sessions_category ON sessions(category)`); err != nil {
		return fmt.Errorf("create idx_sessions_category: %w", err)
	}
	if _, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS dismissed_external_sessions (
	external_key TEXT PRIMARY KEY,
	dismissed_at TEXT NOT NULL
)`); err != nil {
		return fmt.Errorf("create dismissed_external_sessions: %w", err)
	}
	if err := s.migrateUsageTables(); err != nil {
		return err
	}
	if err := s.migrateScheduleTables(); err != nil {
		return err
	}
	if err := s.migrateFeishuTables(); err != nil {
		return err
	}
	if err := s.migrateTimelineTables(); err != nil {
		return err
	}
	if err := s.migrateKnowledgeChunks(); err != nil {
		return err
	}
	if err := s.migrateDreamTables(); err != nil {
		return err
	}
	if err := s.migrateDelegationTables(); err != nil {
		return err
	}
	if err := s.migrateDelegationBatches(); err != nil {
		return err
	}
	if err := s.migrateTodoTables(); err != nil {
		return err
	}
	if err := s.migrateNodeTables(); err != nil {
		return err
	}
	if err := s.migrateSuperTables(); err != nil {
		return err
	}
	if err := s.MigrateAuthTables(); err != nil {
		return err
	}
	if err := s.migrateDeferredPromptTables(); err != nil {
		return err
	}
	if err := s.migrateWorldTables(); err != nil {
		return err
	}
	if err := s.migrateOutcomeTables(); err != nil {
		return err
	}
	if err := s.migrateOutboundTables(); err != nil {
		return err
	}
	if err := s.recordSchemaVersion(); err != nil {
		return err
	}
	return nil
}

func (s *Store) ensureColumn(table, column, colDef string) error {
	rows, err := s.db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return fmt.Errorf("pragma table_info(%s): %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid        int
			name, ctyp string
			notnull    int
			dflt       sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &ctyp, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if _, err := s.db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, column, colDef)); err != nil {
		return fmt.Errorf("add column %s.%s: %w", table, column, err)
	}
	return nil
}

func (s *Store) CreateProject(ctx context.Context, proj core.Project) error {
	if proj.Zone == "" {
		proj.Zone = "default"
	}
	now := time.Now().UTC()
	if proj.CreatedAt.IsZero() {
		proj.CreatedAt = now
	}
	if proj.UpdatedAt.IsZero() {
		proj.UpdatedAt = now
	}
	mounts := proj.EffectiveMounts()
	if len(mounts) > 0 && proj.RepoPath == "" {
		proj.RepoPath = mounts[0].Path
	}
	mountsJSON, _ := json.Marshal(mounts)
	_, err := s.db.ExecContext(ctx, `
INSERT INTO projects (id, name, description, node_id, repo_path, mounts_json, worktree_mode, default_worker, instructions, zone, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		proj.ID, proj.Name, proj.Description, proj.NodeID, proj.RepoPath, string(mountsJSON), proj.WorktreeMode, proj.DefaultWorker, proj.Instructions, proj.Zone,
		proj.CreatedAt.Format(time.RFC3339Nano), proj.UpdatedAt.Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("insert project %q: %w", proj.ID, err)
	}
	return nil
}

func (s *Store) UpdateProject(ctx context.Context, proj core.Project) error {
	proj.UpdatedAt = time.Now().UTC()
	if proj.Zone == "" {
		proj.Zone = "default"
	}
	mounts := proj.EffectiveMounts()
	if len(mounts) > 0 {
		proj.RepoPath = mounts[0].Path
	}
	mountsJSON, _ := json.Marshal(mounts)
	res, err := s.db.ExecContext(ctx, `
UPDATE projects SET
	name = ?, description = ?, node_id = ?, repo_path = ?, mounts_json = ?, worktree_mode = ?, default_worker = ?, instructions = ?, zone = ?, updated_at = ?
WHERE id = ?`,
		proj.Name, proj.Description, proj.NodeID, proj.RepoPath, string(mountsJSON), proj.WorktreeMode, proj.DefaultWorker, proj.Instructions, proj.Zone,
		proj.UpdatedAt.Format(time.RFC3339Nano), proj.ID,
	)
	if err != nil {
		return fmt.Errorf("update project %q: %w", proj.ID, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) GetProject(ctx context.Context, id string) (core.Project, error) {
	row := s.rdb().QueryRowContext(ctx, `
SELECT p.id, p.name, p.description, p.node_id, p.repo_path, p.mounts_json, p.worktree_mode, p.default_worker, p.instructions, p.zone,
       (SELECT COUNT(*) FROM sessions s WHERE s.project_id = p.id) AS session_count,
       p.created_at, p.updated_at
FROM projects p WHERE p.id = ?`, id)
	return scanProject(row)
}

func (s *Store) ListProjects(ctx context.Context) ([]core.Project, error) {
	rows, err := s.rdb().QueryContext(ctx, `
SELECT p.id, p.name, p.description, p.node_id, p.repo_path, p.mounts_json, p.worktree_mode, p.default_worker, p.instructions, p.zone,
       (SELECT COUNT(*) FROM sessions s WHERE s.project_id = p.id) AS session_count,
       p.created_at, p.updated_at
FROM projects p
ORDER BY p.updated_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	defer rows.Close()

	var out []core.Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) DeleteProject(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Move any child sessions and todos safely back to unassigned instead of deleting them.
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET project_id = '' WHERE project_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE todos SET project_id = '' WHERE project_id = ?`, id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete project %q: %w", id, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

func (s *Store) AssignSessionProject(ctx context.Context, sessionID, projectID string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE sessions SET project_id = ?, project_locked = 1 WHERE id = ?`,
		projectID, sessionID,
	)
	if err != nil {
		return fmt.Errorf("assign session %q to project %q: %w", sessionID, projectID, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateSessionProjectAuto assigns project_id ONLY when the session has no project and is not locked by the user.
func (s *Store) UpdateSessionProjectAuto(ctx context.Context, sessionID, projectID string) (bool, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return false, nil
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET project_id = ? WHERE id = ? AND project_id = '' AND project_locked = 0`,
		projectID, sessionID,
	)
	if err != nil {
		return false, fmt.Errorf("auto-assign session project %q: %w", sessionID, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// RevertAutoAssignedProject clears project_id ONLY if it still holds the auto-assigned project and was never locked by the user.
func (s *Store) RevertAutoAssignedProject(ctx context.Context, sessionID, expectedProjectID string) (bool, error) {
	expectedProjectID = strings.TrimSpace(expectedProjectID)
	if expectedProjectID == "" {
		return false, nil
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET project_id = '' WHERE id = ? AND project_id = ? AND project_locked = 0`,
		sessionID, expectedProjectID,
	)
	if err != nil {
		return false, fmt.Errorf("revert auto-assigned project %q: %w", sessionID, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func scanProject(rs rowScanner) (core.Project, error) {
	var (
		p              core.Project
		mountsJSON     string
		createdS, updS string
	)
	err := rs.Scan(
		&p.ID, &p.Name, &p.Description, &p.NodeID, &p.RepoPath, &mountsJSON, &p.WorktreeMode, &p.DefaultWorker, &p.Instructions, &p.Zone,
		&p.SessionCount, &createdS, &updS,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return core.Project{}, ErrNotFound
		}
		return core.Project{}, err
	}
	if mountsJSON != "" && mountsJSON != "[]" && mountsJSON != "null" {
		_ = json.Unmarshal([]byte(mountsJSON), &p.Mounts)
	}
	p.Mounts = p.EffectiveMounts()
	if len(p.Mounts) > 0 && p.RepoPath == "" {
		p.RepoPath = p.Mounts[0].Path
	}
	p.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdS)
	p.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updS)
	return p, nil
}

func (s *Store) CreateSession(ctx context.Context, sess core.Session) error {
	if sess.Zone == "" {
		sess.Zone = "default"
	}
	now := time.Now().UTC()
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = now
	}
	if sess.UpdatedAt.IsZero() {
		sess.UpdatedAt = now
	}

	var fChat, fRoot, fCard string
	if sess.FeishuBinding != nil {
		fChat = sess.FeishuBinding.ChatID
		fRoot = sess.FeishuBinding.RootMessageID
		fCard = sess.FeishuBinding.CardMessageID
	}

	mountsJSON, _ := json.Marshal(sess.Mounts)
	normTags := core.NormalizeSessionTags(sess.Tags)
	tagsJSON := []byte("[]")
	if len(normTags) > 0 {
		if b, mErr := json.Marshal(normTags); mErr == nil {
			tagsJSON = b
		}
	}
	titleLocked := 0
	if sess.TitleLocked {
		titleLocked = 1
	}
	catLocked := 0
	if sess.CategoryLocked {
		catLocked = 1
	}
	projLocked := 0
	if sess.ProjectLocked {
		projLocked = 1
	}
	isSuper := 0
	if sess.IsSuper {
		isSuper = 1
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO sessions (
	id, project_id, project_locked, node_id, agent_preset_id, parent_session_id, forked_from_session_id, forked_at_seq, is_super, external_key, origin_host, title, title_locked, summary_turn_count, category, tags_json, category_locked, pinned, status, zone, repo_path, worktree_path, branch, mounts_json,
	worker_adapter, worker_model, worker_thinking, native_session_id,
	feishu_chat_id, feishu_root_msg_id, feishu_card_msg_id,
	created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sess.ID, sess.ProjectID, projLocked, sess.NodeID, sess.AgentPresetID, sess.ParentSessionID, sess.ForkedFromSessionID, int64(sess.ForkedAtSeq), isSuper, sess.ExternalKey, sess.OriginHost, sess.Title, titleLocked, sess.SummaryTurnCount, string(sess.Category), string(tagsJSON), catLocked, sess.Pinned, string(sess.Status), sess.Zone,
		sess.RepoPath, sess.WorktreePath, sess.Branch, string(mountsJSON),
		sess.ActiveWorker.AdapterName, sess.ActiveWorker.Model, sess.ActiveWorker.ThinkingLevel, sess.ActiveWorker.NativeSessionID,
		fChat, fRoot, fCard,
		sess.CreatedAt.Format(time.RFC3339Nano), sess.UpdatedAt.Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("insert session %q: %w", sess.ID, err)
	}
	return nil
}

func (s *Store) UpdateSession(ctx context.Context, sess core.Session) error {
	return s.updateSession(ctx, sess, false)
}

// UpdateSessionPreservingTimes updates session fields while preserving the caller-supplied
// CreatedAt and UpdatedAt timestamps (defaulting to now only if zero). Used by external
// session sync/re-adoption so uploading historical logs never bumps updated_at to upload time.
func (s *Store) UpdateSessionPreservingTimes(ctx context.Context, sess core.Session) error {
	return s.updateSession(ctx, sess, true)
}

func (s *Store) updateSession(ctx context.Context, sess core.Session, preserveTimes bool) error {
	now := time.Now().UTC()
	if !preserveTimes || sess.UpdatedAt.IsZero() {
		sess.UpdatedAt = now
	} else {
		sess.UpdatedAt = sess.UpdatedAt.UTC()
	}
	var fChat, fRoot, fCard string
	if sess.FeishuBinding != nil {
		fChat = sess.FeishuBinding.ChatID
		fRoot = sess.FeishuBinding.RootMessageID
		fCard = sess.FeishuBinding.CardMessageID
	}

	mountsJSON, _ := json.Marshal(sess.Mounts)
	normTags := core.NormalizeSessionTags(sess.Tags)
	tagsJSON := []byte("[]")
	if len(normTags) > 0 {
		if b, mErr := json.Marshal(normTags); mErr == nil {
			tagsJSON = b
		}
	}
	titleLocked := 0
	if sess.TitleLocked {
		titleLocked = 1
	}
	catLocked := 0
	if sess.CategoryLocked {
		catLocked = 1
	}
	projLocked := 0
	if sess.ProjectLocked {
		projLocked = 1
	}
	isSuper := 0
	if sess.IsSuper {
		isSuper = 1
	}
	var (
		res sql.Result
		err error
	)
	if preserveTimes && !sess.CreatedAt.IsZero() {
		res, err = s.db.ExecContext(ctx, `
UPDATE sessions SET
	project_id = ?, project_locked = ?, node_id = ?, agent_preset_id = ?, parent_session_id = ?, forked_from_session_id = ?, forked_at_seq = ?, is_super = ?, external_key = ?, origin_host = ?, title = ?, title_locked = ?, summary_turn_count = ?, category = ?, tags_json = ?, category_locked = ?, status = ?, zone = ?, repo_path = ?, worktree_path = ?, branch = ?, mounts_json = ?,
	worker_adapter = ?, worker_model = ?, worker_thinking = ?, native_session_id = ?,
	feishu_chat_id = ?, feishu_root_msg_id = ?, feishu_card_msg_id = ?,
	created_at = ?, updated_at = ?
WHERE id = ?`,
			sess.ProjectID, projLocked, sess.NodeID, sess.AgentPresetID, sess.ParentSessionID, sess.ForkedFromSessionID, int64(sess.ForkedAtSeq), isSuper, sess.ExternalKey, sess.OriginHost, sess.Title, titleLocked, sess.SummaryTurnCount, string(sess.Category), string(tagsJSON), catLocked, string(sess.Status), sess.Zone,
			sess.RepoPath, sess.WorktreePath, sess.Branch, string(mountsJSON),
			sess.ActiveWorker.AdapterName, sess.ActiveWorker.Model, sess.ActiveWorker.ThinkingLevel, sess.ActiveWorker.NativeSessionID,
			fChat, fRoot, fCard,
			sess.CreatedAt.UTC().Format(time.RFC3339Nano),
			sess.UpdatedAt.Format(time.RFC3339Nano),
			sess.ID,
		)
	} else {
		res, err = s.db.ExecContext(ctx, `
UPDATE sessions SET
	project_id = ?, project_locked = ?, node_id = ?, agent_preset_id = ?, parent_session_id = ?, forked_from_session_id = ?, forked_at_seq = ?, is_super = ?, external_key = ?, origin_host = ?, title = ?, title_locked = ?, summary_turn_count = ?, category = ?, tags_json = ?, category_locked = ?, status = ?, zone = ?, repo_path = ?, worktree_path = ?, branch = ?, mounts_json = ?,
	worker_adapter = ?, worker_model = ?, worker_thinking = ?, native_session_id = ?,
	feishu_chat_id = ?, feishu_root_msg_id = ?, feishu_card_msg_id = ?,
	updated_at = ?
WHERE id = ?`,
			sess.ProjectID, projLocked, sess.NodeID, sess.AgentPresetID, sess.ParentSessionID, sess.ForkedFromSessionID, int64(sess.ForkedAtSeq), isSuper, sess.ExternalKey, sess.OriginHost, sess.Title, titleLocked, sess.SummaryTurnCount, string(sess.Category), string(tagsJSON), catLocked, string(sess.Status), sess.Zone,
			sess.RepoPath, sess.WorktreePath, sess.Branch, string(mountsJSON),
			sess.ActiveWorker.AdapterName, sess.ActiveWorker.Model, sess.ActiveWorker.ThinkingLevel, sess.ActiveWorker.NativeSessionID,
			fChat, fRoot, fCard,
			sess.UpdatedAt.Format(time.RFC3339Nano),
			sess.ID,
		)
	}
	if err != nil {
		return fmt.Errorf("update session %q: %w", sess.ID, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// RepairSessionTimestampsIfUnchanged atomically updates created_at/updated_at ONLY when the session
// is not currently running and its stored updated_at still matches expectedUpdatedAt.
func (s *Store) RepairSessionTimestampsIfUnchanged(ctx context.Context, sessionID string, expectedUpdatedAt, newCreatedAt, newUpdatedAt time.Time) (bool, error) {
	if newUpdatedAt.IsZero() {
		return false, nil
	}
	newUpdatedAt = newUpdatedAt.UTC()
	if newCreatedAt.IsZero() || newCreatedAt.After(newUpdatedAt) {
		newCreatedAt = newUpdatedAt
	} else {
		newCreatedAt = newCreatedAt.UTC()
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET created_at = ?, updated_at = ? WHERE id = ? AND status != ? AND updated_at = ?`,
		newCreatedAt.Format(time.RFC3339Nano),
		newUpdatedAt.Format(time.RFC3339Nano),
		sessionID,
		string(core.SessionRunning),
		expectedUpdatedAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return false, fmt.Errorf("repair session timestamps %q: %w", sessionID, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

const sessionSelectColumns = `id, project_id, project_locked, node_id, agent_preset_id, parent_session_id, forked_from_session_id, forked_at_seq, is_super, external_key, origin_host, title, title_locked, summary_turn_count, category, tags_json, category_locked, pinned, status, zone, repo_path, worktree_path, branch, mounts_json,
       worker_adapter, worker_model, worker_thinking, native_session_id,
       feishu_chat_id, feishu_root_msg_id, feishu_card_msg_id,
       created_at, updated_at`

// UpdateSessionClassification persists category/tags/category_locked without modifying updated_at
// so batch categorization does not scramble the chronological ordering of historical sessions.
func (s *Store) UpdateSessionClassification(ctx context.Context, sessionID string, category core.SessionCategory, tags []string, locked bool) error {
	normTags := core.NormalizeSessionTags(tags)
	tagsJSON := "[]"
	if len(normTags) > 0 {
		if b, err := json.Marshal(normTags); err == nil {
			tagsJSON = string(b)
		}
	}
	catLocked := 0
	if locked {
		catLocked = 1
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET category = ?, tags_json = ?, category_locked = ? WHERE id = ?`,
		string(category), tagsJSON, catLocked, sessionID,
	)
	if err != nil {
		return fmt.Errorf("update session classification %q: %w", sessionID, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateSessionTitleAuto updates a session's title and summary_turn_count ONLY when title_locked = 0,
// preserving updated_at, status, and all other metadata.
func (s *Store) UpdateSessionTitleAuto(ctx context.Context, sessionID, title string, summaryTurnCount int) (bool, error) {
	if strings.TrimSpace(title) == "" {
		return false, nil
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET title = ?, summary_turn_count = CASE WHEN ? > summary_turn_count THEN ? ELSE summary_turn_count END WHERE id = ? AND title_locked = 0`,
		title, summaryTurnCount, summaryTurnCount, sessionID,
	)
	if err != nil {
		return false, fmt.Errorf("auto-update session title %q: %w", sessionID, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// UpdateSessionArchiveNoiseAuto archives a noise session ONLY when it is still classified as noise,
// not super, not pinned, not running, and not category-locked by the user, preserving updated_at.
func (s *Store) UpdateSessionArchiveNoiseAuto(ctx context.Context, sessionID string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET status = ? WHERE id = ? AND is_super = 0 AND pinned = 0 AND category_locked = 0 AND category = ? AND status != ? AND status != ?`,
		string(core.SessionArchived), sessionID, string(core.SessionCategoryNoise), string(core.SessionRunning), string(core.SessionArchived),
	)
	if err != nil {
		return false, fmt.Errorf("auto-archive noise session %q: %w", sessionID, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// DismissExternalKey records an external_key as user-deleted so periodic auto-adopt does not resurrect it.
func (s *Store) DismissExternalKey(ctx context.Context, externalKey string) error {
	externalKey = strings.TrimSpace(externalKey)
	if externalKey == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO dismissed_external_sessions (external_key, dismissed_at) VALUES (?, ?)`,
		externalKey, time.Now().UTC().Format(time.RFC3339Nano),
	)
	return err
}

// ClearDismissedExternalKey removes a dismissal tombstone when the user manually re-adopts or forces resync.
func (s *Store) ClearDismissedExternalKey(ctx context.Context, externalKey string) error {
	externalKey = strings.TrimSpace(externalKey)
	if externalKey == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM dismissed_external_sessions WHERE external_key = ?`, externalKey)
	return err
}

// IsExternalKeyDismissed reports whether an external_key was explicitly deleted by the user.
func (s *Store) IsExternalKeyDismissed(ctx context.Context, externalKey string) bool {
	externalKey = strings.TrimSpace(externalKey)
	if externalKey == "" {
		return false
	}
	var found string
	err := s.rdb().QueryRowContext(ctx, `SELECT external_key FROM dismissed_external_sessions WHERE external_key = ?`, externalKey).Scan(&found)
	return err == nil && found != ""
}

// ListDismissedExternalKeys returns all user-deleted external keys.
func (s *Store) ListDismissedExternalKeys(ctx context.Context) (map[string]bool, error) {
	out := make(map[string]bool)
	rows, err := s.rdb().QueryContext(ctx, `SELECT external_key FROM dismissed_external_sessions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		if k != "" {
			out[k] = true
		}
	}
	return out, rows.Err()
}

// UpdateSessionClassificationAuto persists an automated (rule or AI) classification ONLY when
// category_locked = 0, guaranteeing manual user overrides are never clobbered or unlocked.
func (s *Store) UpdateSessionClassificationAuto(ctx context.Context, sessionID string, category core.SessionCategory, tags []string) (bool, error) {
	normTags := core.NormalizeSessionTags(tags)
	tagsJSON := marshalSessionTagsJSON(normTags)
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET category = ?, tags_json = ? WHERE id = ? AND category_locked = 0`,
		string(category), tagsJSON, sessionID,
	)
	if err != nil {
		return false, fmt.Errorf("auto-update session classification %q: %w", sessionID, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// UpdateSessionTagsAuto atomically updates tags_json ONLY when category_locked = 0 and the current
// normalized tags still match expectedOldTags, preserving category, status, and updated_at.
func (s *Store) UpdateSessionTagsAuto(ctx context.Context, sessionID string, expectedOldTags, newTags []string) (bool, error) {
	return s.compareAndSwapSessionTagsAuto(ctx, sessionID, expectedOldTags, newTags)
}

// RevertAutoConsolidatedTags restores previous tags ONLY when category_locked = 0 and the session's
// current normalized tags still match expectedNewTags (skipping any session manually edited since).
func (s *Store) RevertAutoConsolidatedTags(ctx context.Context, sessionID string, expectedNewTags, restoreOldTags []string) (bool, error) {
	return s.compareAndSwapSessionTagsAuto(ctx, sessionID, expectedNewTags, restoreOldTags)
}

// UpdateSessionCategoryAuto atomically updates category ONLY when category_locked = 0 and the current
// category still matches expectedOldCategory, preserving tags_json, status, pinned, and updated_at.
func (s *Store) UpdateSessionCategoryAuto(ctx context.Context, sessionID string, expectedOldCategory, newCategory core.SessionCategory) (bool, error) {
	return s.compareAndSwapSessionCategoryAuto(ctx, sessionID, expectedOldCategory, newCategory)
}

// RevertAutoConsolidatedCategory restores previous category ONLY when category_locked = 0 and the session's
// current category still matches expectedNewCategory (skipping any session manually changed since).
func (s *Store) RevertAutoConsolidatedCategory(ctx context.Context, sessionID string, expectedNewCategory, restoreOldCategory core.SessionCategory) (bool, error) {
	return s.compareAndSwapSessionCategoryAuto(ctx, sessionID, expectedNewCategory, restoreOldCategory)
}

func (s *Store) compareAndSwapSessionCategoryAuto(ctx context.Context, sessionID string, expectedCat, nextCat core.SessionCategory) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET category = ? WHERE id = ? AND category_locked = 0 AND category = ?`,
		string(nextCat), sessionID, string(expectedCat),
	)
	if err != nil {
		return false, fmt.Errorf("swap session category %q: %w", sessionID, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) compareAndSwapSessionTagsAuto(ctx context.Context, sessionID string, expectedTags, nextTags []string) (bool, error) {
	var (
		rawJSON   string
		catLocked int
	)
	if err := s.db.QueryRowContext(ctx,
		`SELECT tags_json, category_locked FROM sessions WHERE id = ?`,
		sessionID,
	).Scan(&rawJSON, &catLocked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("read session tags %q: %w", sessionID, err)
	}
	if catLocked != 0 {
		return false, nil
	}
	var curRaw []string
	if strings.TrimSpace(rawJSON) != "" && rawJSON != "[]" {
		_ = json.Unmarshal([]byte(rawJSON), &curRaw)
	}
	if !equalStringSlices(core.NormalizeSessionTags(curRaw), core.NormalizeSessionTags(expectedTags)) {
		return false, nil
	}
	nextJSON := marshalSessionTagsJSON(core.NormalizeSessionTags(nextTags))
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET tags_json = ? WHERE id = ? AND category_locked = 0 AND tags_json = ?`,
		nextJSON, sessionID, rawJSON,
	)
	if err != nil {
		return false, fmt.Errorf("swap session tags %q: %w", sessionID, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func marshalSessionTagsJSON(normTags []string) string {
	if len(normTags) == 0 {
		return "[]"
	}
	if b, err := json.Marshal(normTags); err == nil {
		return string(b)
	}
	return "[]"
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// UpdateSessionMetadata updates title/project/category/tags without touching status or updated_at,
// preventing lost-update races against concurrent turn start/completion.
func (s *Store) UpdateSessionMetadata(ctx context.Context, sess core.Session) error {
	normTags := core.NormalizeSessionTags(sess.Tags)
	tagsJSON := "[]"
	if len(normTags) > 0 {
		if b, err := json.Marshal(normTags); err == nil {
			tagsJSON = string(b)
		}
	}
	titleLocked := 0
	if sess.TitleLocked {
		titleLocked = 1
	}
	catLocked := 0
	if sess.CategoryLocked {
		catLocked = 1
	}
	projLocked := 0
	if sess.ProjectLocked {
		projLocked = 1
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET title = ?, title_locked = ?, project_id = ?, project_locked = ?, category = ?, tags_json = ?, category_locked = ? WHERE id = ?`,
		sess.Title, titleLocked, sess.ProjectID, projLocked, string(sess.Category), tagsJSON, catLocked, sess.ID,
	)
	if err != nil {
		return fmt.Errorf("update session metadata %q: %w", sess.ID, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetSessionPinned owns the pin independently of activity and classification.
// UpdateSession deliberately leaves it untouched when writing an older worker snapshot.
func (s *Store) SetSessionPinned(ctx context.Context, id string, pinned bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE sessions SET pinned = ? WHERE id = ?`, pinned, id)
	if err != nil {
		return fmt.Errorf("pin session %q: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateSessionArchiveState atomically archives or unarchives a session without overwriting a running status
// or bumping updated_at. Returns whether the row status actually changed.
func (s *Store) UpdateSessionArchiveState(ctx context.Context, sessionID string, archived bool) (bool, error) {
	var (
		res sql.Result
		err error
	)
	if archived {
		res, err = s.db.ExecContext(ctx,
			`UPDATE sessions SET status = ? WHERE id = ? AND is_super = 0 AND status != ? AND status != ?`,
			string(core.SessionArchived), sessionID, string(core.SessionRunning), string(core.SessionArchived),
		)
	} else {
		res, err = s.db.ExecContext(ctx,
			`UPDATE sessions SET status = ? WHERE id = ? AND status = ?`,
			string(core.SessionIdle), sessionID, string(core.SessionArchived),
		)
	}
	if err != nil {
		return false, fmt.Errorf("update archive state %q: %w", sessionID, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) GetSession(ctx context.Context, id string) (core.Session, error) {
	row := s.rdb().QueryRowContext(ctx, `SELECT `+sessionSelectColumns+` FROM sessions WHERE id = ?`, id)
	return scanSession(row)
}

func (s *Store) FindSessionByExternal(ctx context.Context, externalKey, nativeSessionID string) (core.Session, error) {
	if externalKey != "" {
		row := s.rdb().QueryRowContext(ctx, `SELECT `+sessionSelectColumns+` FROM sessions WHERE external_key = ? ORDER BY updated_at DESC LIMIT 1`, externalKey)
		if sess, err := scanSession(row); err == nil {
			return sess, nil
		} else if !errors.Is(err, ErrNotFound) {
			return core.Session{}, err
		}
	}
	if nativeSessionID != "" {
		row := s.rdb().QueryRowContext(ctx, `SELECT `+sessionSelectColumns+` FROM sessions WHERE native_session_id = ? ORDER BY updated_at DESC LIMIT 1`, nativeSessionID)
		return scanSession(row)
	}
	return core.Session{}, ErrNotFound
}

func (s *Store) ListAdoptedExternalKeys(ctx context.Context) (extKeys map[string]bool, nativeIDs map[string]bool, err error) {
	extKeys = make(map[string]bool)
	nativeIDs = make(map[string]bool)
	rows, err := s.rdb().QueryContext(ctx, `SELECT external_key, native_session_id FROM sessions WHERE external_key != '' OR native_session_id != ''`)
	if err != nil {
		return nil, nil, fmt.Errorf("list adopted external keys: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var extKey, nativeID string
		if err := rows.Scan(&extKey, &nativeID); err != nil {
			return nil, nil, err
		}
		if extKey != "" {
			extKeys[extKey] = true
		}
		if nativeID != "" {
			nativeIDs[nativeID] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	// Also treat historical rolled-over Super native sessions as already owned by Axon
	// so cloud external session scans never re-import a previous generation as a duplicate.
	rollRows, rErr := s.rdb().QueryContext(ctx, `SELECT prev_native_session_id FROM super_rollovers WHERE prev_native_session_id != ''`)
	if rErr == nil {
		defer rollRows.Close()
		for rollRows.Next() {
			var prevNativeID string
			if err := rollRows.Scan(&prevNativeID); err == nil && prevNativeID != "" {
				nativeIDs[prevNativeID] = true
			}
		}
	}
	return extKeys, nativeIDs, nil
}

func (s *Store) UpdateSessionStatusIf(ctx context.Context, sessionID string, fromStatus, toStatus core.SessionStatus) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET status = ?, updated_at = ? WHERE id = ? AND status = ?`,
		string(toStatus), now, sessionID, string(fromStatus),
	)
	if err != nil {
		return fmt.Errorf("update session status: %w", err)
	}
	return nil
}

func (s *Store) ListSessions(ctx context.Context, limit int) ([]core.Session, error) {
	var (
		rows *sql.Rows
		err  error
	)
	const baseQuery = `SELECT ` + sessionSelectColumns + ` FROM sessions ORDER BY updated_at DESC`
	if limit > 0 {
		rows, err = s.rdb().QueryContext(ctx, baseQuery+` LIMIT ?`, limit)
	} else {
		rows, err = s.rdb().QueryContext(ctx, baseQuery)
	}
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()

	var out []core.Session
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// CountSessions returns the total number of persisted sessions.
func (s *Store) CountSessions(ctx context.Context) (int, error) {
	var total int
	if err := s.rdb().QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions`).Scan(&total); err != nil {
		return 0, fmt.Errorf("count sessions: %w", err)
	}
	return total, nil
}

// ListSessionsWindow returns the latest `limit` sessions by updated_at DESC plus any pinned,
// running, super, explicitly requested session ID, and ancestor parent sessions of those rows
// so compact sidebar loads never drop active/pinned/selected sessions or orphan visible children.
func (s *Store) ListSessionsWindow(ctx context.Context, limit int, includeID string) ([]core.Session, int, error) {
	total, err := s.CountSessions(ctx)
	if err != nil {
		return nil, 0, err
	}
	if limit <= 0 || limit >= total {
		all, err := s.ListSessions(ctx, 0)
		return all, total, err
	}
	q := `
WITH RECURSIVE seed(id) AS (
	SELECT id FROM (SELECT id FROM sessions ORDER BY updated_at DESC LIMIT ?)
	UNION
	SELECT id FROM sessions WHERE status = 'running' OR pinned = 1 OR is_super = 1
	UNION
	SELECT id FROM sessions WHERE id = ?
),
with_ancestors(id) AS (
	SELECT id FROM seed
	UNION
	SELECT s.parent_session_id
	FROM sessions s
	JOIN with_ancestors a ON s.id = a.id
	WHERE s.parent_session_id <> ''
)
SELECT ` + sessionSelectColumns + ` FROM sessions
WHERE id IN (SELECT id FROM with_ancestors)
ORDER BY updated_at DESC`
	rows, err := s.rdb().QueryContext(ctx, q, limit, includeID)
	if err != nil {
		return nil, 0, fmt.Errorf("list sessions window: %w", err)
	}
	defer rows.Close()

	var out []core.Session
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, sess)
	}
	return out, total, rows.Err()
}

func (s *Store) ResetStaleRunningSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET status = ? WHERE status = ?`,
		string(core.SessionIdle), string(core.SessionRunning))
	return err
}

func (s *Store) DeleteSession(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var extKey, workerAdapter, nativeID string
	_ = tx.QueryRowContext(ctx, `SELECT external_key, worker_adapter, native_session_id FROM sessions WHERE id = ?`, id).Scan(&extKey, &workerAdapter, &nativeID)

	res, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete session %q: %w", id, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if strings.TrimSpace(extKey) != "" {
		_, _ = tx.ExecContext(ctx,
			`INSERT OR REPLACE INTO dismissed_external_sessions (external_key, dismissed_at) VALUES (?, ?)`,
			strings.TrimSpace(extKey), nowStr,
		)
	}
	if strings.TrimSpace(workerAdapter) != "" && strings.TrimSpace(nativeID) != "" {
		nativeExtKey := strings.TrimSpace(workerAdapter) + ":" + strings.TrimSpace(nativeID)
		if nativeExtKey != strings.TrimSpace(extKey) {
			_, _ = tx.ExecContext(ctx,
				`INSERT OR REPLACE INTO dismissed_external_sessions (external_key, dismissed_at) VALUES (?, ?)`,
				nativeExtKey, nowStr,
			)
		}
	}
	_, _ = tx.ExecContext(ctx, `DELETE FROM session_summaries WHERE session_id = ?`, id)
	_, _ = tx.ExecContext(ctx, `DELETE FROM session_summaries_fts WHERE session_id = ?`, id)
	if _, err := tx.ExecContext(ctx, `DELETE FROM turn_outcomes_fts WHERE outcome_id IN (SELECT id FROM turn_outcomes WHERE session_id = ?)`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM turn_outcomes WHERE session_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM deferred_prompts WHERE session_id = ?`, id); err != nil {
		return err
	}
	// A user deletion must also retract queued work before the next replay.
	if _, err := tx.ExecContext(ctx, `UPDATE delegations SET status='cancelled',completed_at=?,error='session deleted'
 WHERE (parent_session_id=? OR child_session_id=?) AND status IN ('pending','deferred','dispatching','retry_wait','running')`,
		time.Now().UTC().Format(time.RFC3339Nano), id, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM delegation_batches WHERE parent_session_id=?`, id); err != nil {
		return err
	}
	_, _ = tx.ExecContext(ctx, `UPDATE inbox_items SET linked_session_id = '' WHERE linked_session_id = ?`, id)
	return tx.Commit()
}

func (s *Store) GetSummariesByIDs(ctx context.Context, ids []string) (map[string]SummaryHit, error) {
	out := make(map[string]SummaryHit, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	const chunkSize = 400
	for start := 0; start < len(ids); start += chunkSize {
		end := start + chunkSize
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args[i] = id
		}
		q := fmt.Sprintf(
			`SELECT session_id, title, summary, workdir FROM session_summaries WHERE session_id IN (%s)`,
			strings.Join(placeholders, ","),
		)
		rows, err := s.rdb().QueryContext(ctx, q, args...)
		if err != nil {
			return nil, fmt.Errorf("get summaries by ids: %w", err)
		}
		for rows.Next() {
			var h SummaryHit
			if err := rows.Scan(&h.SessionID, &h.Title, &h.Summary, &h.Workdir); err != nil {
				rows.Close()
				return nil, err
			}
			out[h.SessionID] = h
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

func (s *Store) UpsertSummary(ctx context.Context, sessionID, title, zone, summary string) error {
	return s.UpsertSummaryWithWorkdir(ctx, sessionID, title, zone, summary, "")
}

func (s *Store) UpsertSummaryWithWorkdir(ctx context.Context, sessionID, title, zone, summary, workdir string) error {
	if zone == "" {
		zone = "default"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO session_summaries (session_id, title, zone, summary, workdir, updated_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(session_id) DO UPDATE SET
	title = excluded.title,
	zone = excluded.zone,
	summary = excluded.summary,
	workdir = CASE WHEN excluded.workdir != '' THEN excluded.workdir ELSE session_summaries.workdir END,
	updated_at = excluded.updated_at`,
		sessionID, title, zone, summary, workdir, now,
	); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM session_summaries_fts WHERE session_id = ?`, sessionID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO session_summaries_fts (session_id, title, summary) VALUES (?, ?, ?)`,
		sessionID, title, summary,
	); err != nil {
		return err
	}
	return tx.Commit()
}

type SummaryHit struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	Summary   string `json:"summary"`
	Zone      string `json:"zone,omitempty"`
	Workdir   string `json:"workdir,omitempty"`
}

func (s *Store) SearchSummaries(ctx context.Context, query string, limit int) ([]SummaryHit, error) {
	if limit <= 0 {
		limit = 10
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	var hits []SummaryHit
	rows, err := s.rdb().QueryContext(ctx, `
SELECT f.session_id, f.title, f.summary, COALESCE(ss.zone, '')
FROM session_summaries_fts f
LEFT JOIN session_summaries ss ON ss.session_id = f.session_id
WHERE session_summaries_fts MATCH ?
ORDER BY rank
LIMIT ?`, query, limit)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var h SummaryHit
			if err := rows.Scan(&h.SessionID, &h.Title, &h.Summary, &h.Zone); err != nil {
				return nil, err
			}
			hits = append(hits, h)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if len(hits) > 0 {
		return hits, nil
	}

	// Fallback to case-insensitive LIKE so CJK substrings and punctuation/UUID queries always work.
	pattern := "%" + strings.ToLower(query) + "%"
	likeRows, err := s.rdb().QueryContext(ctx, `
SELECT session_id, title, summary, COALESCE(zone, '')
FROM session_summaries
WHERE LOWER(title) LIKE ? OR LOWER(summary) LIKE ? OR LOWER(session_id) LIKE ?
ORDER BY updated_at DESC
LIMIT ?`, pattern, pattern, pattern, limit)
	if err != nil {
		return nil, fmt.Errorf("search summaries: %w", err)
	}
	defer likeRows.Close()

	for likeRows.Next() {
		var h SummaryHit
		if err := likeRows.Scan(&h.SessionID, &h.Title, &h.Summary, &h.Zone); err != nil {
			return nil, err
		}
		hits = append(hits, h)
	}
	return hits, likeRows.Err()
}

func (s *Store) UpsertInboxItem(ctx context.Context, item core.InboxItem) error {
	_, err := s.InsertInboxItemIfNew(ctx, item)
	return err
}

// InsertInboxItemIfNew inserts an inbox item if its signal_id is not yet present and reports whether a new row was created.
func (s *Store) InsertInboxItemIfNew(ctx context.Context, item core.InboxItem) (bool, error) {
	actionsJSON, _ := json.Marshal(item.SuggestedActions)
	if item.CreatedAt.IsZero() {
		item.CreatedAt = time.Now().UTC()
	}
	if item.Zone == "" {
		item.Zone = "default"
	}
	rawContent := item.RawContent
	if strings.TrimSpace(rawContent) == "" {
		rawContent = item.Summary
	}
	aiFlag := 0
	if item.AISummarized {
		aiFlag = 1
	}
	res, err := s.db.ExecContext(ctx, `
INSERT INTO inbox_items (id, signal_id, zone, level, title, summary, raw_content, ai_summarized, suggested_actions, linked_session_id, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(signal_id) DO NOTHING`,
		item.ID, item.SignalID, item.Zone, string(item.Level), item.Title, item.Summary,
		rawContent, aiFlag, string(actionsJSON), item.LinkedSessionID, item.CreatedAt.Format(time.RFC3339Nano),
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) ListInboxItems(ctx context.Context, limit int) ([]core.InboxItem, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, signal_id, zone, level, title, summary, raw_content, ai_summarized, suggested_actions, linked_session_id, created_at
FROM inbox_items WHERE level != 'ignore' ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list inbox items: %w", err)
	}
	defer rows.Close()

	var out []core.InboxItem
	for rows.Next() {
		var (
			it         core.InboxItem
			level      string
			aiFlag     int
			actionsRaw string
			createdRaw string
		)
		if err := rows.Scan(&it.ID, &it.SignalID, &it.Zone, &level, &it.Title, &it.Summary, &it.RawContent, &aiFlag, &actionsRaw, &it.LinkedSessionID, &createdRaw); err != nil {
			return nil, err
		}
		it.Level = core.TriageLevel(level)
		it.AISummarized = aiFlag != 0
		_ = json.Unmarshal([]byte(actionsRaw), &it.SuggestedActions)
		it.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
		out = append(out, it)
	}
	return out, rows.Err()
}

// DismissInboxItem soft-mutes an inbox item by marking level='ignore' so subsequent polls never re-add it.
func (s *Store) DismissInboxItem(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE inbox_items SET level = 'ignore' WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("dismiss inbox item %q: %w", id, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DismissInboxItems soft-mutes multiple inbox items in a single transaction, returning the number newly ignored.
func (s *Store) DismissInboxItems(ctx context.Context, ids []string) (int, error) {
	seen := make(map[string]struct{}, len(ids))
	clean := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		clean = append(clean, id)
	}
	if len(clean) == 0 {
		return 0, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin dismiss inbox batch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	const chunkSize = 400
	var total int64
	for start := 0; start < len(clean); start += chunkSize {
		end := start + chunkSize
		if end > len(clean) {
			end = len(clean)
		}
		chunk := clean[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args[i] = id
		}
		query := fmt.Sprintf(
			`UPDATE inbox_items SET level = 'ignore' WHERE level != 'ignore' AND id IN (%s)`,
			strings.Join(placeholders, ","),
		)
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return 0, fmt.Errorf("dismiss inbox batch: %w", err)
		}
		n, _ := res.RowsAffected()
		total += n
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit dismiss inbox batch: %w", err)
	}
	return int(total), nil
}

// DismissAllInboxItems soft-mutes every non-ignored inbox item so subsequent polls never re-add them.
func (s *Store) DismissAllInboxItems(ctx context.Context) (int, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE inbox_items SET level = 'ignore' WHERE level != 'ignore'`)
	if err != nil {
		return 0, fmt.Errorf("dismiss all inbox items: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (s *Store) GetInboxItem(ctx context.Context, id string) (core.InboxItem, error) {
	row := s.rdb().QueryRowContext(ctx, `
SELECT id, signal_id, zone, level, title, summary, raw_content, ai_summarized, suggested_actions, linked_session_id, created_at
FROM inbox_items WHERE id = ?`, id)
	var (
		it         core.InboxItem
		level      string
		aiFlag     int
		actionsRaw string
		createdRaw string
	)
	if err := row.Scan(&it.ID, &it.SignalID, &it.Zone, &level, &it.Title, &it.Summary, &it.RawContent, &aiFlag, &actionsRaw, &it.LinkedSessionID, &createdRaw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return core.InboxItem{}, ErrNotFound
		}
		return core.InboxItem{}, err
	}
	it.Level = core.TriageLevel(level)
	it.AISummarized = aiFlag != 0
	_ = json.Unmarshal([]byte(actionsRaw), &it.SuggestedActions)
	it.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
	return it, nil
}

func (s *Store) UpdateInboxSummary(ctx context.Context, id, title, summary string) error {
	res, err := s.db.ExecContext(ctx, `
UPDATE inbox_items
SET title = ?, summary = ?, raw_content = CASE WHEN raw_content = '' THEN summary ELSE raw_content END, ai_summarized = 1
WHERE id = ?`, title, summary, id)
	if err != nil {
		return fmt.Errorf("update inbox summary %q: %w", id, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) LinkInboxSession(ctx context.Context, inboxID, sessionID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE inbox_items SET linked_session_id = ? WHERE id = ?`, sessionID, inboxID)
	return err
}

type MemoryHit struct {
	Topic     string    `json:"topic"`
	Content   string    `json:"content"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (s *Store) UpsertMemory(ctx context.Context, topic, zone, content string) error {
	if zone == "" {
		zone = "default"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO memory_entries (topic, zone, content, updated_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(topic) DO UPDATE SET
	zone = excluded.zone,
	content = excluded.content,
	updated_at = excluded.updated_at`,
		topic, zone, content, now,
	); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM memory_entries_fts WHERE topic = ?`, topic); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO memory_entries_fts (topic, content) VALUES (?, ?)`, topic, content); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SearchMemory(ctx context.Context, query string, limit int) ([]MemoryHit, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := s.rdb().QueryContext(ctx, `
SELECT m.topic, m.content, m.updated_at
FROM memory_entries_fts f
JOIN memory_entries m ON m.topic = f.topic
WHERE memory_entries_fts MATCH ?
ORDER BY rank
LIMIT ?`, query, limit)
	if err != nil {
		return nil, fmt.Errorf("search memory: %w", err)
	}
	defer rows.Close()

	var out []MemoryHit
	for rows.Next() {
		var (
			h   MemoryHit
			upd string
		)
		if err := rows.Scan(&h.Topic, &h.Content, &upd); err != nil {
			return nil, err
		}
		h.UpdatedAt, _ = time.Parse(time.RFC3339Nano, upd)
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Store) ListMemory(ctx context.Context, limit int) ([]MemoryHit, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.rdb().QueryContext(ctx, `
SELECT topic, content, updated_at FROM memory_entries ORDER BY updated_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list memory: %w", err)
	}
	defer rows.Close()

	var out []MemoryHit
	for rows.Next() {
		var (
			h   MemoryHit
			upd string
		)
		if err := rows.Scan(&h.Topic, &h.Content, &upd); err != nil {
			return nil, err
		}
		h.UpdatedAt, _ = time.Parse(time.RFC3339Nano, upd)
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Store) DeleteMemory(ctx context.Context, topic string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM memory_entries WHERE topic = ?`, topic); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM memory_entries_fts WHERE topic = ?`, topic); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ListMemoryTopics(ctx context.Context) ([]string, error) {
	rows, err := s.rdb().QueryContext(ctx, `SELECT topic FROM memory_entries`)
	if err != nil {
		return nil, fmt.Errorf("list memory topics: %w", err)
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var topic string
		if err := rows.Scan(&topic); err != nil {
			return nil, err
		}
		out = append(out, topic)
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSession(rs rowScanner) (core.Session, error) {
	var (
		sess           core.Session
		projectLocked  int
		forkedAtSeq    int64
		isSuper        int
		titleLocked    int
		category       string
		tagsJSON       string
		categoryLocked int
		status         string
		mountsJSON     string
		fChat, fRoot   string
		fCard          string
		createdS, updS string
	)
	err := rs.Scan(
		&sess.ID, &sess.ProjectID, &projectLocked, &sess.NodeID, &sess.AgentPresetID, &sess.ParentSessionID, &sess.ForkedFromSessionID, &forkedAtSeq, &isSuper, &sess.ExternalKey, &sess.OriginHost, &sess.Title, &titleLocked, &sess.SummaryTurnCount, &category, &tagsJSON, &categoryLocked, &sess.Pinned, &status, &sess.Zone,
		&sess.RepoPath, &sess.WorktreePath, &sess.Branch, &mountsJSON,
		&sess.ActiveWorker.AdapterName, &sess.ActiveWorker.Model, &sess.ActiveWorker.ThinkingLevel, &sess.ActiveWorker.NativeSessionID,
		&fChat, &fRoot, &fCard,
		&createdS, &updS,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return core.Session{}, ErrNotFound
		}
		return core.Session{}, err
	}
	if forkedAtSeq > 0 {
		sess.ForkedAtSeq = uint64(forkedAtSeq)
	}
	sess.ProjectLocked = projectLocked != 0
	sess.IsSuper = isSuper != 0
	sess.TitleLocked = titleLocked != 0
	sess.Category = core.NormalizeSessionCategory(category)
	sess.CategoryLocked = categoryLocked != 0
	if tagsJSON != "" && tagsJSON != "[]" && tagsJSON != "null" {
		var tags []string
		if json.Unmarshal([]byte(tagsJSON), &tags) == nil {
			sess.Tags = core.NormalizeSessionTags(tags)
		}
	}
	if mountsJSON != "" && mountsJSON != "[]" && mountsJSON != "null" {
		_ = json.Unmarshal([]byte(mountsJSON), &sess.Mounts)
	}
	sess.Mounts = sess.EffectiveMounts()
	sess.Status = core.SessionStatus(status)
	if fChat != "" || fRoot != "" || fCard != "" {
		sess.FeishuBinding = &core.FeishuBinding{
			ChatID:        fChat,
			RootMessageID: fRoot,
			CardMessageID: fCard,
		}
	}
	sess.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdS)
	sess.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updS)
	return sess, nil
}
