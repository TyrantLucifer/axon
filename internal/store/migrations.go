package store

import "fmt"

// CurrentSchemaVersion tracks the latest SQLite schema revision persisted via PRAGMA user_version.
//
// Schema version history:
//   - v0: Legacy pre-versioned SQLite databases created before explicit schema versioning.
//   - v1: Baseline Axon tables (projects, sessions, inbox, summaries/FTS5, memory/FTS5, usage,
//     schedules, feishu bindings, timeline search, dream, delegations, nodes, super sessions).
//   - v2: Auth sessions table/indexes (`auth_sessions`), multi-node/preset/super session columns,
//     and explicit PRAGMA user_version tracking.
const CurrentSchemaVersion = 2

// SchemaVersion returns the current SQLite PRAGMA user_version stored in the database header.
func (s *Store) SchemaVersion() (int, error) {
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return 0, fmt.Errorf("read sqlite user_version: %w", err)
	}
	return version, nil
}

func (s *Store) setSchemaVersion(version int) error {
	if version < 0 {
		return fmt.Errorf("invalid sqlite schema version %d", version)
	}
	if _, err := s.db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, version)); err != nil {
		return fmt.Errorf("set sqlite user_version=%d: %w", version, err)
	}
	return nil
}

// recordSchemaVersion advances PRAGMA user_version to CurrentSchemaVersion after all idempotent
// table and column migrations succeed. It works identically for brand-new databases (0 -> 2),
// legacy pre-versioned databases (0 -> 2), and already-versioned upgrades, while never downgrading
// a database whose schema version is already newer than CurrentSchemaVersion.
func (s *Store) recordSchemaVersion() error {
	current, err := s.SchemaVersion()
	if err != nil {
		return err
	}
	if current < CurrentSchemaVersion {
		return s.setSchemaVersion(CurrentSchemaVersion)
	}
	return nil
}
