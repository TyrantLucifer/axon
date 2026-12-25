package store

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func (s *Store) migrateKnowledgeChunks() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS knowledge_chunks (
    id TEXT PRIMARY KEY,
    source_kind TEXT NOT NULL,
    source_key TEXT NOT NULL,
    section_title TEXT NOT NULL DEFAULT '',
    scope TEXT NOT NULL DEFAULT 'general',
    audience TEXT NOT NULL DEFAULT 'private',
    aliases_json TEXT NOT NULL DEFAULT '[]',
    body TEXT NOT NULL DEFAULT '',
    content_hash TEXT NOT NULL DEFAULT '',
    embedding BLOB,
    embed_model TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_knowledge_chunks_source ON knowledge_chunks(source_kind, source_key);
CREATE VIRTUAL TABLE IF NOT EXISTS knowledge_chunks_fts USING fts5(
    chunk_id UNINDEXED, scope UNINDEXED, source_key, section_title, aliases, body
);`)
	return err
}

func EncodeFloat32s(vec []float32) []byte {
	if len(vec) == 0 {
		return nil
	}
	data := make([]byte, 4*len(vec))
	for i, x := range vec {
		binary.LittleEndian.PutUint32(data[4*i:], math.Float32bits(x))
	}
	return data
}

// DecodeFloat32s treats a partial vector as unavailable, never as fewer dimensions.
func DecodeFloat32s(data []byte) []float32 {
	if len(data) == 0 || len(data)%4 != 0 {
		return nil
	}
	vec := make([]float32, len(data)/4)
	for i := range vec {
		vec[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:]))
	}
	return vec
}

// ReplaceKnowledgeChunks replaces a single source atomically. An empty set removes it.
func (s *Store) ReplaceKnowledgeChunks(ctx context.Context, sourceKind, sourceKey string, chunks []core.KnowledgeChunk) error {
	if (sourceKind != "memory" && sourceKind != "project") || strings.TrimSpace(sourceKey) == "" {
		return fmt.Errorf("invalid knowledge source %q/%q", sourceKind, sourceKey)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	const sourceRows = "FROM knowledge_chunks WHERE source_kind=? AND source_key=?"
	if _, err = tx.ExecContext(ctx, "DELETE FROM knowledge_chunks_fts WHERE chunk_id IN (SELECT id "+sourceRows+")", sourceKind, sourceKey); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE "+sourceRows, sourceKind, sourceKey); err != nil {
		return err
	}
	now := time.Now().UTC()
	for i, c := range chunks {
		if (c.SourceKind != "" && c.SourceKind != sourceKind) || (c.SourceKey != "" && c.SourceKey != sourceKey) {
			return fmt.Errorf("knowledge chunk %d belongs to a different source", i)
		}
		if c.Scope == "" {
			c.Scope = "general"
		}
		if c.Audience == "" {
			c.Audience = "private"
		}
		if (c.Scope != "general" && c.Scope != "corp") || (c.Audience != "group" && c.Audience != "private") {
			return fmt.Errorf("invalid visibility for knowledge chunk %d", i)
		}
		if c.UpdatedAt.IsZero() {
			c.UpdatedAt = now
		}
		if c.ContentHash == "" {
			c.ContentHash = fmt.Sprintf("%x", sha256.Sum256([]byte(c.SectionTitle+"\x00"+c.Body)))
		}
		if c.ID == "" {
			// Bind asynchronous embedding updates to this revision, even with repeated headings.
			c.ID = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d\x00%s", sourceKind, sourceKey, i, c.ContentHash))))
		}
		if c.Aliases == nil {
			c.Aliases = []string{}
		}
		aliases, _ := json.Marshal(c.Aliases)
		_, err = tx.ExecContext(ctx, `INSERT INTO knowledge_chunks
(id,source_kind,source_key,section_title,scope,audience,aliases_json,body,content_hash,embedding,embed_model,updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, c.ID, sourceKind, sourceKey, c.SectionTitle, c.Scope, c.Audience, string(aliases), c.Body, c.ContentHash, EncodeFloat32s(c.Embedding), c.EmbedModel, c.UpdatedAt.UTC().Format(time.RFC3339Nano))
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO knowledge_chunks_fts
(chunk_id,scope,source_key,section_title,aliases,body) VALUES (?,?,?,?,?,?)`, c.ID, c.Scope, sourceKey, c.SectionTitle, strings.Join(c.Aliases, " "), c.Body)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

type KnowledgeChunkFilter struct {
	SourceKind string
	SourceKey  string
	Scopes     []string // Caller-supplied allowlist. Empty grants no access.
	Audience   string   // private can see group content too. group/public_group cannot see private.
	Limit      int
}

func (s *Store) ListKnowledgeChunks(ctx context.Context, filter KnowledgeChunkFilter) ([]core.KnowledgeChunk, error) {
	return s.queryKnowledgeChunks(ctx, filter, "")
}

func (s *Store) SearchKnowledgeChunksFTS(ctx context.Context, query string, scopes []string, audience string, limit int) ([]core.KnowledgeChunk, error) {
	match := buildSafeFTSQuery(query)
	if match == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	return s.queryKnowledgeChunks(ctx, KnowledgeChunkFilter{Scopes: scopes, Audience: audience, Limit: limit}, match)
}

func (s *Store) queryKnowledgeChunks(ctx context.Context, f KnowledgeChunkFilter, match string) ([]core.KnowledgeChunk, error) {
	if len(f.Scopes) == 0 {
		return nil, nil
	}
	q := `SELECT c.id,c.source_kind,c.source_key,c.section_title,c.scope,c.audience,
c.aliases_json,c.body,c.content_hash,c.embedding,c.embed_model,c.updated_at FROM knowledge_chunks c`
	var args []any
	if match != "" {
		q += " JOIN knowledge_chunks_fts ON knowledge_chunks_fts.chunk_id=c.id"
	}
	q += " WHERE c.scope IN (?" + strings.Repeat(",?", len(f.Scopes)-1) + ")"
	for _, scope := range f.Scopes {
		args = append(args, scope)
	}
	switch f.Audience {
	case "group", core.WorldAudiencePublicGroup:
		q += " AND c.audience='group'"
	case core.WorldAudiencePrivate:
		q += " AND c.audience IN ('private','group')"
	default:
		return nil, nil
	}
	if f.SourceKind != "" {
		q += " AND c.source_kind=?"
		args = append(args, f.SourceKind)
	}
	if f.SourceKey != "" {
		q += " AND c.source_key=?"
		args = append(args, f.SourceKey)
	}
	if match != "" {
		q += " AND knowledge_chunks_fts MATCH ? ORDER BY bm25(knowledge_chunks_fts), c.id"
		args = append(args, match)
	} else {
		q += " ORDER BY c.source_kind,c.source_key,c.rowid"
	}
	if f.Limit > 0 {
		q += " LIMIT ?"
		args = append(args, f.Limit)
	}
	rows, err := s.rdb().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var chunks []core.KnowledgeChunk
	for rows.Next() {
		var c core.KnowledgeChunk
		var aliases, updated string
		var vec []byte
		if err = rows.Scan(&c.ID, &c.SourceKind, &c.SourceKey, &c.SectionTitle, &c.Scope, &c.Audience, &aliases, &c.Body, &c.ContentHash, &vec, &c.EmbedModel, &updated); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(aliases), &c.Aliases); err != nil {
			return nil, err
		}
		if c.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated); err != nil {
			return nil, err
		}
		c.Embedding = DecodeFloat32s(vec)
		chunks = append(chunks, c)
	}
	return chunks, rows.Err()
}

func (s *Store) UpdateChunkEmbedding(ctx context.Context, chunkID string, vec []float32, model string) error {
	if len(vec) == 0 {
		model = ""
	}
	result, err := s.db.ExecContext(ctx, "UPDATE knowledge_chunks SET embedding=?, embed_model=? WHERE id=?", EncodeFloat32s(vec), model, chunkID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// PruneKnowledgeChunksExcept removes orphaned knowledge_chunks and FTS rows for a sourceKind
// whose source_key is no longer in keepKeys.
func (s *Store) PruneKnowledgeChunksExcept(ctx context.Context, sourceKind string, keepKeys []string) error {
	if sourceKind != "memory" && sourceKind != "project" {
		return fmt.Errorf("invalid sourceKind %q", sourceKind)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if len(keepKeys) == 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM knowledge_chunks_fts WHERE chunk_id IN (SELECT id FROM knowledge_chunks WHERE source_kind = ?)`, sourceKind); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM knowledge_chunks WHERE source_kind = ?`, sourceKind); err != nil {
			return err
		}
		return tx.Commit()
	}
	ph := "?" + strings.Repeat(",?", len(keepKeys)-1)
	args := make([]any, 0, len(keepKeys)+1)
	args = append(args, sourceKind)
	for _, k := range keepKeys {
		args = append(args, k)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM knowledge_chunks_fts WHERE chunk_id IN (SELECT id FROM knowledge_chunks WHERE source_kind = ? AND source_key NOT IN (`+ph+`))`,
		args...,
	); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM knowledge_chunks WHERE source_kind = ? AND source_key NOT IN (`+ph+`)`,
		args...,
	); err != nil {
		return err
	}
	return tx.Commit()
}
