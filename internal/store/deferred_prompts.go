package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func (s *Store) migrateDeferredPromptTables() error {
	const ddl = `
CREATE TABLE IF NOT EXISTS deferred_prompts (
	id TEXT PRIMARY KEY,
	session_id TEXT NOT NULL,
	surface TEXT NOT NULL DEFAULT 'web',
	text TEXT NOT NULL,
	mode TEXT NOT NULL DEFAULT 'auto',
	use_quote INTEGER NOT NULL DEFAULT 0,
	quote_decision_id TEXT NOT NULL DEFAULT '',
	attachments_json TEXT NOT NULL DEFAULT '[]',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_deferred_prompts_created ON deferred_prompts(created_at);
`
	if _, err := s.db.Exec(ddl); err != nil {
		return fmt.Errorf("migrate deferred_prompts table: %w", err)
	}
	if err := s.ensureColumn("deferred_prompts", "use_quote", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("deferred_prompts", "request_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("deferred_prompts", "public_group", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	return nil
}

// EnqueueDeferredPrompt durably persists a user prompt submitted during upgrade draining so
// axond automatically replays it without losing user input.
func (s *Store) EnqueueDeferredPrompt(ctx context.Context, p core.DeferredPrompt) error {
	p.ID = strings.TrimSpace(p.ID)
	p.SessionID = strings.TrimSpace(p.SessionID)
	if p.ID == "" || p.SessionID == "" {
		return fmt.Errorf("deferred prompt requires id and session_id")
	}
	if p.Surface == "" {
		p.Surface = "web"
	}
	if p.Mode == "" {
		p.Mode = "auto"
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	useQuote := 0
	if p.UseQuote || strings.TrimSpace(p.QuoteDecisionID) != "" {
		useQuote = 1
	}
	attJSON := "[]"
	if len(p.Attachments) > 0 {
		if raw, err := json.Marshal(p.Attachments); err == nil {
			attJSON = string(raw)
		}
	}
	pubGroup := 0
	if p.PublicGroup {
		pubGroup = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO deferred_prompts (id, request_id, public_group, session_id, surface, text, mode, use_quote, quote_decision_id, attachments_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, p.ID, strings.TrimSpace(p.RequestID), pubGroup, p.SessionID, p.Surface, p.Text, p.Mode, useQuote, p.QuoteDecisionID, attJSON, p.CreatedAt.UTC().Format(time.RFC3339Nano))
	return err
}

// ListDeferredPrompts returns all queued deferred prompts in FIFO order without deleting them,
// allowing the caller to acknowledge each row individually after durable dispatch.
func (s *Store) ListDeferredPrompts(ctx context.Context) ([]core.DeferredPrompt, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, request_id, public_group, session_id, surface, text, mode, use_quote, quote_decision_id, attachments_json, created_at
		FROM deferred_prompts
		ORDER BY created_at ASC, rowid ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []core.DeferredPrompt
	for rows.Next() {
		var (
			p        core.DeferredPrompt
			pubGroup int
			useQuote int
			attJSON  string
			tsStr    string
		)
		if err := rows.Scan(&p.ID, &p.RequestID, &pubGroup, &p.SessionID, &p.Surface, &p.Text, &p.Mode, &useQuote, &p.QuoteDecisionID, &attJSON, &tsStr); err != nil {
			return nil, err
		}
		p.PublicGroup = pubGroup != 0
		p.UseQuote = useQuote != 0
		if attJSON != "" && attJSON != "[]" && attJSON != "null" {
			_ = json.Unmarshal([]byte(attJSON), &p.Attachments)
		}
		p.CreatedAt, _ = time.Parse(time.RFC3339Nano, tsStr)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteDeferredPrompt acknowledges and removes a single deferred prompt after dispatch or expiry.
func (s *Store) DeleteDeferredPrompt(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM deferred_prompts WHERE id = ?`, strings.TrimSpace(id))
	return err
}
