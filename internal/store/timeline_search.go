package store

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

// TimelineMessage is a single searchable entry indexed from a session's event log.
type TimelineMessage struct {
	SessionID string
	Seq       uint64
	Role      string // "user" | "assistant" | "media"
	Worker    string
	Surface   string
	Content   string
	MediaPath string
	MediaKind string
	CreatedAt time.Time
}

func (s *Store) migrateTimelineTables() error {
	schema := `
CREATE TABLE IF NOT EXISTS session_messages (
	session_id TEXT NOT NULL,
	seq        INTEGER NOT NULL,
	role       TEXT NOT NULL,
	worker     TEXT NOT NULL DEFAULT '',
	surface    TEXT NOT NULL DEFAULT '',
	content    TEXT NOT NULL,
	media_path TEXT NOT NULL DEFAULT '',
	media_kind TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	PRIMARY KEY (session_id, seq)
);

CREATE INDEX IF NOT EXISTS idx_session_messages_created ON session_messages(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_session_messages_role_created ON session_messages(role, created_at DESC);

CREATE VIRTUAL TABLE IF NOT EXISTS session_messages_fts USING fts5(
	session_id UNINDEXED,
	seq UNINDEXED,
	role UNINDEXED,
	content
);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate timeline search tables: %w", err)
	}
	return nil
}

// ReplaceSessionTimeline atomically replaces all indexed messages for a session.
func (s *Store) ReplaceSessionTimeline(ctx context.Context, sessionID string, msgs []TimelineMessage) error {
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin timeline tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM session_messages WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("delete session_messages: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM session_messages_fts WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("delete session_messages_fts: %w", err)
	}

	if len(msgs) > 0 {
		insRow, err := tx.PrepareContext(ctx, `
INSERT INTO session_messages (session_id, seq, role, worker, surface, content, media_path, media_kind, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("prepare insert session_messages: %w", err)
		}
		defer insRow.Close()

		insFTS, err := tx.PrepareContext(ctx, `
INSERT INTO session_messages_fts (session_id, seq, role, content)
VALUES (?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("prepare insert session_messages_fts: %w", err)
		}
		defer insFTS.Close()

		for _, m := range msgs {
			ts := m.CreatedAt.UTC()
			if ts.IsZero() {
				ts = time.Now().UTC()
			}
			tsStr := ts.Format(time.RFC3339Nano)
			content := truncateRunes(m.Content, 8000)
			if _, err := insRow.ExecContext(ctx, sessionID, m.Seq, m.Role, m.Worker, m.Surface, content, m.MediaPath, m.MediaKind, tsStr); err != nil {
				return fmt.Errorf("insert session_messages seq=%d: %w", m.Seq, err)
			}
			if m.Role == "user" || m.Role == "assistant" {
				if strings.TrimSpace(content) != "" {
					if _, err := insFTS.ExecContext(ctx, sessionID, m.Seq, m.Role, content); err != nil {
						return fmt.Errorf("insert session_messages_fts seq=%d: %w", m.Seq, err)
					}
				}
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit timeline tx: %w", err)
	}
	return nil
}

// DeleteSessionTimeline removes indexed messages for a deleted session.
func (s *Store) DeleteSessionTimeline(ctx context.Context, sessionID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM session_messages WHERE session_id = ?`, sessionID)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM session_messages_fts WHERE session_id = ?`, sessionID)
	return nil
}

// IndexedSessionCounts returns the number of indexed rows per session_id.
func (s *Store) IndexedSessionCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.rdb().QueryContext(ctx, `SELECT session_id, COUNT(*) FROM session_messages GROUP BY session_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var sid string
		var cnt int
		if err := rows.Scan(&sid, &cnt); err != nil {
			return nil, err
		}
		out[sid] = cnt
	}
	return out, rows.Err()
}

// GetFirstUserMessagesByIDs returns the earliest non-empty user message snippet per session_id.
func (s *Store) GetFirstUserMessagesByIDs(ctx context.Context, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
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
		q := fmt.Sprintf(`
SELECT m.session_id, m.content
FROM session_messages m
INNER JOIN (
	SELECT session_id, MIN(seq) AS min_seq
	FROM session_messages
	WHERE role = 'user' AND TRIM(content) != '' AND session_id IN (%s)
	GROUP BY session_id
) first_u ON first_u.session_id = m.session_id AND first_u.min_seq = m.seq`,
			strings.Join(placeholders, ","),
		)
		rows, err := s.rdb().QueryContext(ctx, q, args...)
		if err != nil {
			return nil, fmt.Errorf("get first user messages: %w", err)
		}
		for rows.Next() {
			var sid, content string
			if err := rows.Scan(&sid, &content); err != nil {
				rows.Close()
				return nil, err
			}
			out[sid] = content
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// SearchTimeline provides both empty-state personal timeline browsing ("My recent messages")
// and fast full-text + CJK substring search across all / mine / sessions scopes.
func (s *Store) SearchTimeline(ctx context.Context, query, scope, sessionID string, limit, offset int) (core.TimelineSearchResult, error) {
	q := strings.TrimSpace(query)
	scope = strings.ToLower(strings.TrimSpace(scope))
	if scope != "all" && scope != "mine" && scope != "sessions" {
		if q == "" {
			scope = "mine"
		} else {
			scope = "all"
		}
	}
	if limit <= 0 || limit > 80 {
		limit = 30
	}
	if offset < 0 {
		offset = 0
	}
	fetchLimit := limit + 1

	res := core.TimelineSearchResult{
		Query:  q,
		Scope:  scope,
		Offset: offset,
		Limit:  limit,
		Hits:   []core.TimelineSearchHit{},
	}

	if scope == "sessions" {
		hits, hasMore, err := s.searchSessionsScope(ctx, q, fetchLimit, offset)
		if err != nil {
			return res, err
		}
		res.Hits = hits
		res.HasMore = hasMore
		return res, nil
	}

	// Message scopes: "mine" (role='user') or "all" (role IN ('user','assistant')).
	roleClause := `m.role IN ('user', 'assistant')`
	if scope == "mine" {
		roleClause = `m.role = 'user'`
	}

	var (
		args  []any
		where []string
	)
	where = append(where, roleClause)
	where = append(where, `TRIM(m.content) != ''`)
	if strings.TrimSpace(sessionID) != "" {
		where = append(where, `m.session_id = ?`)
		args = append(args, strings.TrimSpace(sessionID))
	}

	if q == "" {
		sqlStmt := fmt.Sprintf(`
SELECT m.session_id, COALESCE(se.title, m.session_id), COALESCE(se.project_id, ''), COALESCE(p.name, ''),
       m.seq, m.role, m.worker, m.surface, m.content, m.created_at
FROM session_messages m
LEFT JOIN sessions se ON se.id = m.session_id
LEFT JOIN projects p ON p.id = se.project_id
WHERE %s
ORDER BY m.created_at DESC, m.seq DESC
LIMIT ? OFFSET ?`, strings.Join(where, " AND "))
		args = append(args, fetchLimit, offset)
		return s.scanTimelineHits(ctx, res, sqlStmt, args, "")
	}

	// Non-empty query: for pure ASCII terms try FTS5 first; for CJK queries use LIKE directly
	// because SQLite's unicode61 FTS5 tokenizer does not segment Chinese substrings without spaces.
	if !containsCJK(q) {
		ftsQuery := buildSafeFTSQuery(q)
		if ftsQuery != "" {
			ftsWhere := append([]string{`session_messages_fts MATCH ?`}, where...)
			ftsArgs := append([]any{ftsQuery}, args...)
			ftsArgs = append(ftsArgs, fetchLimit, offset)
			ftsSQL := fmt.Sprintf(`
SELECT m.session_id, COALESCE(se.title, m.session_id), COALESCE(se.project_id, ''), COALESCE(p.name, ''),
       m.seq, m.role, m.worker, m.surface, m.content, m.created_at
FROM session_messages_fts
JOIN session_messages m ON m.session_id = session_messages_fts.session_id AND m.seq = session_messages_fts.seq
LEFT JOIN sessions se ON se.id = m.session_id
LEFT JOIN projects p ON p.id = se.project_id
WHERE %s
ORDER BY m.created_at DESC, m.seq DESC
LIMIT ? OFFSET ?`, strings.Join(ftsWhere, " AND "))
			if out, err := s.scanTimelineHits(ctx, res, ftsSQL, ftsArgs, q); err == nil && len(out.Hits) > 0 {
				return out, nil
			}
		}
	}

	// Case-insensitive substring LIKE fallback (handles CJK substrings, URLs, flags, partial IDs cleanly).
	terms := strings.Fields(strings.ToLower(q))
	likeWhere := append([]string{}, where...)
	likeArgs := append([]any{}, args...)
	for _, t := range terms {
		pat := "%" + t + "%"
		likeWhere = append(likeWhere, `(LOWER(m.content) LIKE ? OR LOWER(COALESCE(se.title, '')) LIKE ? OR LOWER(COALESCE(p.name, '')) LIKE ?)`)
		likeArgs = append(likeArgs, pat, pat, pat)
	}
	likeArgs = append(likeArgs, fetchLimit, offset)
	likeSQL := fmt.Sprintf(`
SELECT m.session_id, COALESCE(se.title, m.session_id), COALESCE(se.project_id, ''), COALESCE(p.name, ''),
       m.seq, m.role, m.worker, m.surface, m.content, m.created_at
FROM session_messages m
LEFT JOIN sessions se ON se.id = m.session_id
LEFT JOIN projects p ON p.id = se.project_id
WHERE %s
ORDER BY m.created_at DESC, m.seq DESC
LIMIT ? OFFSET ?`, strings.Join(likeWhere, " AND "))
	return s.scanTimelineHits(ctx, res, likeSQL, likeArgs, q)
}

func (s *Store) scanTimelineHits(ctx context.Context, res core.TimelineSearchResult, querySQL string, args []any, query string) (core.TimelineSearchResult, error) {
	rows, err := s.rdb().QueryContext(ctx, querySQL, args...)
	if err != nil {
		return res, fmt.Errorf("search timeline: %w", err)
	}
	defer rows.Close()

	var hits []core.TimelineSearchHit
	for rows.Next() {
		var (
			h       core.TimelineSearchHit
			content string
			tsRaw   string
		)
		h.Kind = "message"
		if err := rows.Scan(
			&h.SessionID, &h.SessionTitle, &h.ProjectID, &h.ProjectName,
			&h.Seq, &h.Role, &h.Worker, &h.Surface, &content, &tsRaw,
		); err != nil {
			return res, err
		}
		h.Snippet = buildSearchSnippet(content, query, 140)
		h.CreatedAt, _ = time.Parse(time.RFC3339Nano, tsRaw)
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return res, err
	}
	if len(hits) > res.Limit {
		res.HasMore = true
		hits = hits[:res.Limit]
	}
	res.Hits = hits
	return res, nil
}

func (s *Store) searchSessionsScope(ctx context.Context, q string, fetchLimit, offset int) ([]core.TimelineSearchHit, bool, error) {
	var (
		where []string
		args  []any
	)
	if q != "" {
		for _, t := range strings.Fields(strings.ToLower(q)) {
			pat := "%" + t + "%"
			where = append(where, `(LOWER(se.title) LIKE ? OR LOWER(se.id) LIKE ? OR LOWER(COALESCE(p.name, '')) LIKE ? OR LOWER(COALESCE(ss.summary, '')) LIKE ?)`)
			args = append(args, pat, pat, pat, pat)
		}
	}
	whereSQL := ""
	if len(where) > 0 {
		whereSQL = "WHERE " + strings.Join(where, " AND ")
	}
	sqlStmt := fmt.Sprintf(`
SELECT se.id, se.title, se.project_id, COALESCE(p.name, ''), se.worker_adapter,
       COALESCE(ss.summary, ''), se.updated_at
FROM sessions se
LEFT JOIN projects p ON p.id = se.project_id
LEFT JOIN session_summaries ss ON ss.session_id = se.id
%s
ORDER BY se.updated_at DESC
LIMIT ? OFFSET ?`, whereSQL)
	args = append(args, fetchLimit, offset)

	rows, err := s.rdb().QueryContext(ctx, sqlStmt, args...)
	if err != nil {
		return nil, false, fmt.Errorf("search sessions scope: %w", err)
	}
	defer rows.Close()

	var hits []core.TimelineSearchHit
	for rows.Next() {
		var (
			h       core.TimelineSearchHit
			summary string
			tsRaw   string
		)
		h.Kind = "session"
		if err := rows.Scan(&h.SessionID, &h.SessionTitle, &h.ProjectID, &h.ProjectName, &h.Worker, &summary, &tsRaw); err != nil {
			return nil, false, err
		}
		h.Snippet = buildSearchSnippet(summary, q, 120)
		h.CreatedAt, _ = time.Parse(time.RFC3339Nano, tsRaw)
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := false
	if len(hits) > fetchLimit-1 {
		hasMore = true
		hits = hits[:fetchLimit-1]
	}
	return hits, hasMore, nil
}

var deliverableFileRe = regexp.MustCompile("`((?:[A-Za-z0-9_~./-]+/)?[A-Za-z0-9_.-]+\\.(?:go|ts|tsx|js|jsx|py|rs|java|md|pdf|png|jpg|jpeg|webp|mp4|json|yaml|yml|sql|sh|css|html))`")

// ListRecentDeliverables returns recent generated media and key file deliverables mentioned in assistant turns.
func (s *Store) ListRecentDeliverables(ctx context.Context, since time.Time, limit int) ([]core.DeliverableItem, error) {
	if limit <= 0 {
		limit = 10
	}
	sinceStr := since.UTC().Format(time.RFC3339Nano)
	rows, err := s.rdb().QueryContext(ctx, `
SELECT m.session_id, COALESCE(se.title, m.session_id), COALESCE(p.name, ''),
       m.seq, m.role, m.worker, m.content, m.media_path, m.media_kind, m.created_at
FROM session_messages m
LEFT JOIN sessions se ON se.id = m.session_id
LEFT JOIN projects p ON p.id = se.project_id
WHERE m.role IN ('media', 'assistant') AND m.created_at >= ?
ORDER BY m.created_at DESC
LIMIT 60`, sinceStr)
	if err != nil {
		return nil, fmt.Errorf("list deliverables: %w", err)
	}
	defer rows.Close()

	seen := map[string]struct{}{}
	out := make([]core.DeliverableItem, 0, limit)
	for rows.Next() {
		var (
			sid, title, projName string
			seq                  uint64
			role, worker         string
			content, mPath       string
			mKind, tsRaw         string
		)
		if err := rows.Scan(&sid, &title, &projName, &seq, &role, &worker, &content, &mPath, &mKind, &tsRaw); err != nil {
			return nil, err
		}
		ts, _ := time.Parse(time.RFC3339Nano, tsRaw)

		if role == "media" && strings.TrimSpace(mPath) != "" {
			key := sid + ":" + mPath
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			kind := mKind
			if kind == "" {
				kind = "image"
			}
			label := strings.TrimSpace(content)
			if label == "" {
				label = filepath.Base(mPath)
			}
			out = append(out, core.DeliverableItem{
				ID:           fmt.Sprintf("media-%s-%d", sid, seq),
				Kind:         kind,
				Title:        truncateRunes(label, 48),
				Path:         mPath,
				SessionID:    sid,
				SessionTitle: title,
				ProjectName:  projName,
				Worker:       worker,
				CreatedAt:    ts,
			})
			if len(out) >= limit {
				break
			}
			continue
		}

		if role == "assistant" {
			matches := deliverableFileRe.FindAllStringSubmatch(content, 4)
			for _, m := range matches {
				if len(m) < 2 {
					continue
				}
				p := strings.TrimSpace(m[1])
				if p == "" || strings.HasPrefix(p, "http") || len(p) > 180 {
					continue
				}
				key := sid + ":" + strings.ToLower(filepath.Base(p))
				if _, dup := seen[key]; dup {
					continue
				}
				seen[key] = struct{}{}
				out = append(out, core.DeliverableItem{
					ID:           fmt.Sprintf("file-%s-%d-%s", sid, seq, filepath.Base(p)),
					Kind:         "file",
					Title:        filepath.Base(p),
					Path:         p,
					SessionID:    sid,
					SessionTitle: title,
					ProjectName:  projName,
					Worker:       worker,
					CreatedAt:    ts,
				})
				if len(out) >= limit {
					break
				}
			}
			if len(out) >= limit {
				break
			}
		}
	}
	return out, rows.Err()
}

func buildSafeFTSQuery(q string) string {
	fields := strings.Fields(q)
	if len(fields) == 0 {
		return ""
	}
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		clean := strings.ReplaceAll(f, `"`, `""`)
		if clean != "" {
			parts = append(parts, `"`+clean+`"`)
		}
	}
	return strings.Join(parts, " AND ")
}

func buildSearchSnippet(raw, query string, maxRunes int) string {
	oneLine := strings.Join(strings.Fields(raw), " ")
	if oneLine == "" {
		return ""
	}
	runes := []rune(oneLine)
	if len(runes) <= maxRunes {
		return oneLine
	}
	if query != "" {
		lower := strings.ToLower(oneLine)
		firstTerm := strings.ToLower(strings.Fields(query)[0])
		if idx := strings.Index(lower, firstTerm); idx >= 0 {
			runeIdx := len([]rune(oneLine[:idx]))
			start := runeIdx - maxRunes/3
			if start < 0 {
				start = 0
			}
			end := start + maxRunes
			if end > len(runes) {
				end = len(runes)
				start = end - maxRunes
				if start < 0 {
					start = 0
				}
			}
			prefix := ""
			suffix := ""
			if start > 0 {
				prefix = "…"
			}
			if end < len(runes) {
				suffix = "…"
			}
			return prefix + string(runes[start:end]) + suffix
		}
	}
	return string(runes[:maxRunes]) + "…"
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func containsCJK(s string) bool {
	for _, r := range s {
		if (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF) || (r >= 0xF900 && r <= 0xFAFF) {
			return true
		}
	}
	return false
}
