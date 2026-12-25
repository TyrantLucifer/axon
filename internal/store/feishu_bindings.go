package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func (s *Store) migrateFeishuTables() error {
	schema := `
CREATE TABLE IF NOT EXISTS feishu_workspaces (
	chat_id       TEXT PRIMARY KEY,
	name          TEXT NOT NULL,
	project_id    TEXT NOT NULL DEFAULT '',
	chat_mode     TEXT NOT NULL DEFAULT 'topic',
	owner_open_id TEXT NOT NULL DEFAULT '',
	created_at    TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_feishu_workspaces_project ON feishu_workspaces(project_id);

CREATE TABLE IF NOT EXISTS feishu_thread_bindings (
	bind_key    TEXT PRIMARY KEY,
	session_id  TEXT NOT NULL DEFAULT '',
	chat_id     TEXT NOT NULL DEFAULT '',
	root_msg_id TEXT NOT NULL DEFAULT '',
	thread_id   TEXT NOT NULL DEFAULT '',
	inbox_id    TEXT NOT NULL DEFAULT '',
	updated_at  TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_feishu_bindings_session ON feishu_thread_bindings(session_id);

CREATE TABLE IF NOT EXISTS feishu_session_bindings (
	kind        TEXT NOT NULL,
	binding_key TEXT NOT NULL,
	session_id  TEXT NOT NULL DEFAULT '',
	public_mode INTEGER NOT NULL DEFAULT 0,
	updated_at  TEXT NOT NULL,
	PRIMARY KEY (kind, binding_key)
);

CREATE INDEX IF NOT EXISTS idx_feishu_session_bindings_session ON feishu_session_bindings(session_id);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate feishu tables: %w", err)
	}
	return nil
}

func (s *Store) UpsertFeishuWorkspace(ctx context.Context, ws core.FeishuWorkspace) (core.FeishuWorkspace, error) {
	ws.ChatID = strings.TrimSpace(ws.ChatID)
	if ws.ChatID == "" {
		return core.FeishuWorkspace{}, fmt.Errorf("chat_id is required")
	}
	if strings.TrimSpace(ws.Name) == "" {
		ws.Name = "Axon · 并发工作台"
	}
	if strings.TrimSpace(ws.ChatMode) == "" {
		ws.ChatMode = "topic"
	}
	if ws.CreatedAt.IsZero() {
		ws.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO feishu_workspaces (chat_id, name, project_id, chat_mode, owner_open_id, created_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(chat_id) DO UPDATE SET
	name = excluded.name,
	project_id = excluded.project_id,
	chat_mode = excluded.chat_mode,
	owner_open_id = CASE WHEN excluded.owner_open_id != '' THEN excluded.owner_open_id ELSE feishu_workspaces.owner_open_id END
`, ws.ChatID, ws.Name, ws.ProjectID, ws.ChatMode, ws.OwnerOpenID, ws.CreatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return core.FeishuWorkspace{}, err
	}
	return ws, nil
}

func (s *Store) ListFeishuWorkspaces(ctx context.Context) ([]core.FeishuWorkspace, error) {
	rows, err := s.rdb().QueryContext(ctx, `
SELECT chat_id, name, project_id, chat_mode, owner_open_id, created_at
FROM feishu_workspaces
ORDER BY CASE WHEN project_id = '' THEN 0 ELSE 1 END, created_at ASC
`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]core.FeishuWorkspace, 0)
	for rows.Next() {
		var ws core.FeishuWorkspace
		var createdStr string
		if err := rows.Scan(&ws.ChatID, &ws.Name, &ws.ProjectID, &ws.ChatMode, &ws.OwnerOpenID, &createdStr); err != nil {
			return nil, err
		}
		ws.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
		out = append(out, ws)
	}
	return out, rows.Err()
}

func (s *Store) GetFeishuWorkspace(ctx context.Context, chatID string) (core.FeishuWorkspace, bool, error) {
	var ws core.FeishuWorkspace
	var createdStr string
	err := s.rdb().QueryRowContext(ctx, `
SELECT chat_id, name, project_id, chat_mode, owner_open_id, created_at
FROM feishu_workspaces WHERE chat_id = ?
`, strings.TrimSpace(chatID)).Scan(&ws.ChatID, &ws.Name, &ws.ProjectID, &ws.ChatMode, &ws.OwnerOpenID, &createdStr)
	if err == sql.ErrNoRows {
		return core.FeishuWorkspace{}, false, nil
	}
	if err != nil {
		return core.FeishuWorkspace{}, false, err
	}
	ws.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	return ws, true, nil
}

func (s *Store) GetFeishuWorkspaceByProject(ctx context.Context, projectID string) (core.FeishuWorkspace, bool, error) {
	var ws core.FeishuWorkspace
	var createdStr string
	err := s.rdb().QueryRowContext(ctx, `
SELECT chat_id, name, project_id, chat_mode, owner_open_id, created_at
FROM feishu_workspaces WHERE project_id = ?
ORDER BY created_at ASC LIMIT 1
`, strings.TrimSpace(projectID)).Scan(&ws.ChatID, &ws.Name, &ws.ProjectID, &ws.ChatMode, &ws.OwnerOpenID, &createdStr)
	if err == sql.ErrNoRows {
		return core.FeishuWorkspace{}, false, nil
	}
	if err != nil {
		return core.FeishuWorkspace{}, false, err
	}
	ws.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	return ws, true, nil
}

func (s *Store) DeleteFeishuWorkspace(ctx context.Context, chatID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM feishu_workspaces WHERE chat_id = ?`, strings.TrimSpace(chatID))
	return err
}

func (s *Store) UpsertFeishuThreadBinding(ctx context.Context, b core.FeishuThreadBinding) error {
	b.BindKey = strings.TrimSpace(b.BindKey)
	if b.BindKey == "" {
		return nil
	}
	if b.UpdatedAt.IsZero() {
		b.UpdatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO feishu_thread_bindings (bind_key, session_id, chat_id, root_msg_id, thread_id, inbox_id, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(bind_key) DO UPDATE SET
	session_id  = CASE WHEN excluded.session_id  != '' THEN excluded.session_id  ELSE feishu_thread_bindings.session_id  END,
	chat_id     = CASE WHEN excluded.chat_id     != '' THEN excluded.chat_id     ELSE feishu_thread_bindings.chat_id     END,
	root_msg_id = CASE WHEN excluded.root_msg_id != '' THEN excluded.root_msg_id ELSE feishu_thread_bindings.root_msg_id END,
	thread_id   = CASE WHEN excluded.thread_id   != '' THEN excluded.thread_id   ELSE feishu_thread_bindings.thread_id   END,
	inbox_id    = CASE WHEN excluded.inbox_id    != '' THEN excluded.inbox_id    ELSE feishu_thread_bindings.inbox_id    END,
	updated_at  = excluded.updated_at
`, b.BindKey, b.SessionID, b.ChatID, b.RootMsgID, b.ThreadID, b.InboxID, b.UpdatedAt.Format(time.RFC3339Nano))
	return err
}

func (s *Store) GetFeishuThreadBinding(ctx context.Context, bindKey string) (core.FeishuThreadBinding, bool, error) {
	bindKey = strings.TrimSpace(bindKey)
	if bindKey == "" {
		return core.FeishuThreadBinding{}, false, nil
	}
	var b core.FeishuThreadBinding
	var updatedStr string
	err := s.rdb().QueryRowContext(ctx, `
SELECT bind_key, session_id, chat_id, root_msg_id, thread_id, inbox_id, updated_at
FROM feishu_thread_bindings WHERE bind_key = ?
`, bindKey).Scan(&b.BindKey, &b.SessionID, &b.ChatID, &b.RootMsgID, &b.ThreadID, &b.InboxID, &updatedStr)
	if err == sql.ErrNoRows {
		return core.FeishuThreadBinding{}, false, nil
	}
	if err != nil {
		return core.FeishuThreadBinding{}, false, err
	}
	b.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
	return b, true, nil
}

func (s *Store) SaveFeishuSessionBinding(ctx context.Context, kind, bindingKey, sessionID string, publicMode bool) error {
	kind = strings.TrimSpace(kind)
	bindingKey = strings.TrimSpace(bindingKey)
	if kind == "" || bindingKey == "" {
		return nil
	}
	pubInt := 0
	if publicMode {
		pubInt = 1
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO feishu_session_bindings (kind, binding_key, session_id, public_mode, updated_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(kind, binding_key) DO UPDATE SET
	session_id  = CASE WHEN excluded.session_id != '' THEN excluded.session_id ELSE feishu_session_bindings.session_id END,
	public_mode = CASE WHEN excluded.public_mode != 0 THEN 1 ELSE feishu_session_bindings.public_mode END,
	updated_at  = excluded.updated_at
`, kind, bindingKey, strings.TrimSpace(sessionID), pubInt, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func (s *Store) ListFeishuSessionBindings(ctx context.Context, fn func(kind, bindingKey, sessionID string, publicMode bool)) error {
	rows, err := s.rdb().QueryContext(ctx, `
SELECT kind, binding_key, session_id, public_mode
FROM feishu_session_bindings
ORDER BY updated_at ASC
`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, key, sid string
		var pubInt int
		if err := rows.Scan(&kind, &key, &sid, &pubInt); err != nil {
			return err
		}
		if fn != nil {
			fn(kind, key, sid, pubInt != 0)
		}
	}
	return rows.Err()
}

func (s *Store) DeleteFeishuSessionBindingsBySession(ctx context.Context, sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM feishu_session_bindings WHERE session_id = ?`, sessionID)
	return err
}

// ResolveSessionPublicGroup determines authoritatively from server-persisted session metadata,
// feishu_session_bindings.public_mode, and feishu_workspaces.chat_mode whether sessionID belongs
// to a shared public group chat, returning its verified source chat_id.
func (s *Store) ResolveSessionPublicGroup(ctx context.Context, sessionID string) (isPublic bool, chatID string, err error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false, "", ErrNotFound
	}
	sess, err := s.GetSession(ctx, sessionID)
	if err != nil {
		return false, "", err
	}
	if sess.FeishuBinding != nil {
		chatID = strings.TrimSpace(sess.FeishuBinding.ChatID)
	}
	// 1. Check authoritative public_mode persisted in feishu_session_bindings.
	var pubCount int
	if qErr := s.rdb().QueryRowContext(ctx,
		`SELECT COUNT(1) FROM feishu_session_bindings WHERE session_id = ? AND public_mode != 0`,
		sessionID,
	).Scan(&pubCount); qErr == nil && pubCount > 0 {
		isPublic = true
	}
	// 2. Check legacy group title prefix.
	if !isPublic && strings.HasPrefix(strings.TrimSpace(sess.Title), "[群·") {
		isPublic = true
	}
	// 3. Check feishu_workspaces chat_mode == "group".
	if !isPublic && chatID != "" {
		if ws, ok, wErr := s.GetFeishuWorkspace(ctx, chatID); wErr == nil && ok && strings.EqualFold(ws.ChatMode, "group") {
			isPublic = true
		}
	}
	return isPublic, chatID, nil
}
