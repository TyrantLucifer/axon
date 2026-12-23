package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

type UsageScanState struct {
	FilePath      string
	ModTimeNs     int64
	FileSize      int64
	LastScannedAt time.Time
}

func (s *Store) migrateUsageTables() error {
	schema := `
CREATE TABLE IF NOT EXISTS usage_records (
	record_key       TEXT PRIMARY KEY,
	session_id       TEXT NOT NULL DEFAULT '',
	external_key     TEXT NOT NULL DEFAULT '',
	project_id       TEXT NOT NULL DEFAULT '',
	source           TEXT NOT NULL DEFAULT 'live',
	adapter          TEXT NOT NULL DEFAULT '',
	model            TEXT NOT NULL DEFAULT '',
	title            TEXT NOT NULL DEFAULT '',
	workdir          TEXT NOT NULL DEFAULT '',
	uncached_input   INTEGER NOT NULL DEFAULT 0,
	cache_read       INTEGER NOT NULL DEFAULT 0,
	cache_write      INTEGER NOT NULL DEFAULT 0,
	output_tokens    INTEGER NOT NULL DEFAULT 0,
	reasoning_tokens INTEGER NOT NULL DEFAULT 0,
	total_tokens     INTEGER NOT NULL DEFAULT 0,
	context_tokens   INTEGER NOT NULL DEFAULT 0,
	context_window   INTEGER NOT NULL DEFAULT 0,
	cost_usd         REAL NOT NULL DEFAULT 0,
	recorded_at      TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_usage_recorded_at ON usage_records(recorded_at DESC);
CREATE INDEX IF NOT EXISTS idx_usage_session ON usage_records(session_id);
CREATE INDEX IF NOT EXISTS idx_usage_external ON usage_records(external_key);
CREATE INDEX IF NOT EXISTS idx_usage_adapter ON usage_records(adapter);

CREATE TABLE IF NOT EXISTS usage_scan_state (
	file_path       TEXT PRIMARY KEY,
	mod_time_ns     INTEGER NOT NULL DEFAULT 0,
	file_size       INTEGER NOT NULL DEFAULT 0,
	last_scanned_at TEXT NOT NULL
);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate usage tables: %w", err)
	}
	if err := s.ensureColumn("usage_records", "ttft_ms", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("usage_records", "duration_ms", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("usage_records", "tps", "REAL NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("usage_records", "trust_tier", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_usage_trust_tier ON usage_records(trust_tier)`); err != nil {
		return fmt.Errorf("create idx_usage_trust_tier: %w", err)
	}
	return nil
}

func (s *Store) UpsertUsageRecord(ctx context.Context, r core.UsageRecord) error {
	return s.UpsertUsageRecordsBatch(ctx, []core.UsageRecord{r})
}

func (s *Store) UpsertUsageRecordsBatch(ctx context.Context, records []core.UsageRecord) error {
	if len(records) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO usage_records (
	record_key, session_id, external_key, project_id, source, adapter, model, title, workdir,
	uncached_input, cache_read, cache_write, output_tokens, reasoning_tokens, total_tokens,
	context_tokens, context_window, cost_usd, ttft_ms, duration_ms, tps, trust_tier, recorded_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(record_key) DO UPDATE SET
	session_id = CASE WHEN excluded.session_id != '' THEN excluded.session_id ELSE usage_records.session_id END,
	external_key = CASE WHEN excluded.external_key != '' THEN excluded.external_key ELSE usage_records.external_key END,
	project_id = CASE WHEN excluded.project_id != '' THEN excluded.project_id ELSE usage_records.project_id END,
	model = CASE WHEN excluded.model != '' THEN excluded.model ELSE usage_records.model END,
	title = CASE WHEN excluded.title != '' THEN excluded.title ELSE usage_records.title END,
	workdir = CASE WHEN excluded.workdir != '' THEN excluded.workdir ELSE usage_records.workdir END,
	uncached_input = excluded.uncached_input,
	cache_read = excluded.cache_read,
	cache_write = excluded.cache_write,
	output_tokens = excluded.output_tokens,
	reasoning_tokens = excluded.reasoning_tokens,
	total_tokens = excluded.total_tokens,
	context_tokens = excluded.context_tokens,
	context_window = excluded.context_window,
	cost_usd = excluded.cost_usd,
	ttft_ms = CASE WHEN excluded.ttft_ms > 0 THEN excluded.ttft_ms ELSE usage_records.ttft_ms END,
	duration_ms = CASE WHEN excluded.duration_ms > 0 THEN excluded.duration_ms ELSE usage_records.duration_ms END,
	tps = CASE WHEN excluded.tps > 0 THEN excluded.tps ELSE usage_records.tps END,
	trust_tier = CASE WHEN excluded.trust_tier != '' THEN excluded.trust_tier ELSE usage_records.trust_tier END,
	recorded_at = excluded.recorded_at`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, r := range records {
		if r.RecordKey == "" {
			continue
		}
		ts := r.RecordedAt
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		if _, err := stmt.ExecContext(ctx,
			r.RecordKey, r.SessionID, r.ExternalKey, r.ProjectID, r.Source, r.Adapter, r.Model, r.Title, r.Workdir,
			r.UncachedInput, r.CacheRead, r.CacheWrite, r.OutputTokens, r.Reasoning, r.TotalTokens,
			r.ContextTokens, r.ContextWindow, r.CostUSD, r.TTFTMs, r.DurationMs, r.TPS, r.TrustTier, ts.UTC().Format(time.RFC3339Nano),
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReplaceExternalUsageRecords replaces all external usage records for a given externalKey atomically.
func (s *Store) ReplaceExternalUsageRecords(ctx context.Context, externalKey string, records []core.UsageRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM usage_records WHERE source = 'external' AND external_key = ?`, externalKey); err != nil {
		return err
	}
	if len(records) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
INSERT INTO usage_records (
	record_key, session_id, external_key, project_id, source, adapter, model, title, workdir,
	uncached_input, cache_read, cache_write, output_tokens, reasoning_tokens, total_tokens,
	context_tokens, context_window, cost_usd, ttft_ms, duration_ms, tps, trust_tier, recorded_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(record_key) DO UPDATE SET
	model = excluded.model,
	title = excluded.title,
	workdir = excluded.workdir,
	uncached_input = excluded.uncached_input,
	cache_read = excluded.cache_read,
	cache_write = excluded.cache_write,
	output_tokens = excluded.output_tokens,
	reasoning_tokens = excluded.reasoning_tokens,
	total_tokens = excluded.total_tokens,
	context_tokens = excluded.context_tokens,
	context_window = excluded.context_window,
	cost_usd = excluded.cost_usd,
	ttft_ms = excluded.ttft_ms,
	duration_ms = excluded.duration_ms,
	tps = excluded.tps,
	trust_tier = excluded.trust_tier,
	recorded_at = excluded.recorded_at`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, r := range records {
			ts := r.RecordedAt
			if ts.IsZero() {
				ts = time.Now().UTC()
			}
			if _, err := stmt.ExecContext(ctx,
				r.RecordKey, r.SessionID, r.ExternalKey, r.ProjectID, "external", r.Adapter, r.Model, r.Title, r.Workdir,
				r.UncachedInput, r.CacheRead, r.CacheWrite, r.OutputTokens, r.Reasoning, r.TotalTokens,
				r.ContextTokens, r.ContextWindow, r.CostUSD, r.TTFTMs, r.DurationMs, r.TPS, r.TrustTier, ts.UTC().Format(time.RFC3339Nano),
			); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// GetUsageScanState fetches a single file's scan state via primary-key point lookup.
func (s *Store) GetUsageScanState(ctx context.Context, filePath string) (UsageScanState, bool, error) {
	var (
		st  UsageScanState
		tsS string
	)
	err := s.rdb().QueryRowContext(ctx,
		`SELECT file_path, mod_time_ns, file_size, last_scanned_at FROM usage_scan_state WHERE file_path = ?`,
		filePath,
	).Scan(&st.FilePath, &st.ModTimeNs, &st.FileSize, &tsS)
	if err == sql.ErrNoRows {
		return UsageScanState{}, false, nil
	}
	if err != nil {
		return UsageScanState{}, false, err
	}
	st.LastScannedAt, _ = time.Parse(time.RFC3339Nano, tsS)
	return st, true, nil
}

func (s *Store) GetUsageScanStates(ctx context.Context) (map[string]UsageScanState, error) {
	rows, err := s.rdb().QueryContext(ctx, `SELECT file_path, mod_time_ns, file_size, last_scanned_at FROM usage_scan_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]UsageScanState)
	for rows.Next() {
		var (
			st  UsageScanState
			tsS string
		)
		if err := rows.Scan(&st.FilePath, &st.ModTimeNs, &st.FileSize, &tsS); err != nil {
			return nil, err
		}
		st.LastScannedAt, _ = time.Parse(time.RFC3339Nano, tsS)
		out[st.FilePath] = st
	}
	return out, rows.Err()
}

func (s *Store) UpsertUsageScanState(ctx context.Context, filePath string, modTimeNs, fileSize int64) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO usage_scan_state (file_path, mod_time_ns, file_size, last_scanned_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(file_path) DO UPDATE SET
	mod_time_ns = excluded.mod_time_ns,
	file_size = excluded.file_size,
	last_scanned_at = excluded.last_scanned_at`,
		filePath, modTimeNs, fileSize, time.Now().UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) ListUsageRecords(ctx context.Context, since time.Time) ([]core.UsageRecord, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if !since.IsZero() {
		rows, err = s.rdb().QueryContext(ctx, `
SELECT record_key, session_id, external_key, project_id, source, adapter, model, title, workdir,
       uncached_input, cache_read, cache_write, output_tokens, reasoning_tokens, total_tokens,
       context_tokens, context_window, cost_usd, ttft_ms, duration_ms, tps, trust_tier, recorded_at
FROM usage_records
WHERE recorded_at >= ?
ORDER BY recorded_at ASC`, since.UTC().Format(time.RFC3339Nano))
	} else {
		rows, err = s.rdb().QueryContext(ctx, `
SELECT record_key, session_id, external_key, project_id, source, adapter, model, title, workdir,
       uncached_input, cache_read, cache_write, output_tokens, reasoning_tokens, total_tokens,
       context_tokens, context_window, cost_usd, ttft_ms, duration_ms, tps, trust_tier, recorded_at
FROM usage_records
ORDER BY recorded_at ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanUsageRows(rows)
}

func (s *Store) ListUsageRecordsForSession(ctx context.Context, sessionID, externalKey string) ([]core.UsageRecord, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if externalKey != "" {
		rows, err = s.rdb().QueryContext(ctx, `
SELECT record_key, session_id, external_key, project_id, source, adapter, model, title, workdir,
       uncached_input, cache_read, cache_write, output_tokens, reasoning_tokens, total_tokens,
       context_tokens, context_window, cost_usd, ttft_ms, duration_ms, tps, trust_tier, recorded_at
FROM usage_records
WHERE session_id = ? OR external_key = ?
ORDER BY recorded_at ASC`, sessionID, externalKey)
	} else {
		rows, err = s.rdb().QueryContext(ctx, `
SELECT record_key, session_id, external_key, project_id, source, adapter, model, title, workdir,
       uncached_input, cache_read, cache_write, output_tokens, reasoning_tokens, total_tokens,
       context_tokens, context_window, cost_usd, ttft_ms, duration_ms, tps, trust_tier, recorded_at
FROM usage_records
WHERE session_id = ?
ORDER BY recorded_at ASC`, sessionID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanUsageRows(rows)
}

func scanUsageRows(rows *sql.Rows) ([]core.UsageRecord, error) {
	var out []core.UsageRecord
	for rows.Next() {
		var (
			r   core.UsageRecord
			tsS string
		)
		if err := rows.Scan(
			&r.RecordKey, &r.SessionID, &r.ExternalKey, &r.ProjectID, &r.Source, &r.Adapter, &r.Model, &r.Title, &r.Workdir,
			&r.UncachedInput, &r.CacheRead, &r.CacheWrite, &r.OutputTokens, &r.Reasoning, &r.TotalTokens,
			&r.ContextTokens, &r.ContextWindow, &r.CostUSD, &r.TTFTMs, &r.DurationMs, &r.TPS, &r.TrustTier, &tsS,
		); err != nil {
			return nil, err
		}
		r.RecordedAt, _ = time.Parse(time.RFC3339Nano, tsS)
		out = append(out, r)
	}
	return out, rows.Err()
}
