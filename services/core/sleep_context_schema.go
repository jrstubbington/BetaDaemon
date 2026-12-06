package main

// Sleep + daily-context telemetry: additive, versioned schema (core half).
//
// This migration (sleep_context_001) mirrors the collector's
// sleep_context_schema.go byte-identically: collector and core are separate
// main-package modules that cannot import each other, so the DDL contract is
// intentionally duplicated (the same idiom Track A uses for basal_schema.go).
// Both services share one SQLite file, so the DDL constant, migration ID, and
// checksum MUST stay identical; core tests assert parity against the
// collector's source file.
//
// GUARDRAILS (docs/SLEEP_CONTEXT_TELEMETRY_DESIGN.md §1/§4):
//   - Additive only: CREATE TABLE IF NOT EXISTS / CREATE INDEX IF NOT EXISTS.
//     No existing table, index, row, or ledger entry is ever dropped or
//     altered. The track_a_001 ledger row and the basal objects are untouched.
//   - All new TEXT timestamps are written exclusively through CanonicalUTC
//     (fixed nine fractional digits, trailing Z), never SQLite datetime
//     functions or local/offset spellings.
//   - There is deliberately no destructive downgrade helper for this
//     migration: operational rollback is disabling the additive endpoints and
//     reverting the code, retaining all new tables and rows.
//
// The migration follows the checked Track A basal idiom in basal_schema.go:
// pinned connection, BEGIN IMMEDIATE, rollback on failure, exact-DDL SHA-256
// recorded in the shared telemetry_schema_migrations ledger, adoption of an
// interrupted-but-compatible prior apply, and full object verification before
// commit. Reuses sqliteObjectsExist from basal_schema.go.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// sleepContextMigrationID identifies the single sleep/context V1 migration.
const sleepContextMigrationID = "sleep_context_001"

// sleepContextTelemetryDDL is the exact V1 DDL (design doc §4.1), byte-identical
// to services/collector/sleep_context_schema.go. Checksummed by
// sleepContextTelemetryChecksum and recorded in the shared migration ledger.
// Objects are CREATE IF NOT EXISTS so an interrupted first apply (by either
// service) can be resumed; the ledger row itself is guarded by the migration
// pre-check.
const sleepContextTelemetryDDL = `
CREATE TABLE IF NOT EXISTS sleep_sessions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    source TEXT NOT NULL CHECK (source IN ('google_health','manual')),
    external_id TEXT,
    start_utc TEXT NOT NULL,
    end_utc TEXT NOT NULL,
    duration_min REAL NOT NULL CHECK (duration_min > 0),
    deep_min REAL CHECK (deep_min IS NULL OR deep_min >= 0),
    light_min REAL CHECK (light_min IS NULL OR light_min >= 0),
    rem_min REAL CHECK (rem_min IS NULL OR rem_min >= 0),
    awake_min REAL CHECK (awake_min IS NULL OR awake_min >= 0),
    is_nap INTEGER CHECK (is_nap IS NULL OR is_nap IN (0,1)),
    payload_hash TEXT NOT NULL CHECK (length(payload_hash) = 64),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    CHECK (end_utc > start_utc),
    UNIQUE (source, start_utc, end_utc)
);
CREATE INDEX IF NOT EXISTS idx_sleep_sessions_range
    ON sleep_sessions(start_utc, end_utc);
CREATE UNIQUE INDEX IF NOT EXISTS idx_sleep_sessions_external_id
    ON sleep_sessions(source, external_id)
    WHERE external_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS context_tags (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tag TEXT NOT NULL CHECK (tag IN
        ('illness','high_stress','poor_sleep','travel','alcohol','custom')),
    severity INTEGER CHECK (severity IS NULL OR severity IN (1,2,3)),
    start_utc TEXT NOT NULL,
    end_utc TEXT,
    notes TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    CHECK (end_utc IS NULL OR end_utc > start_utc)
);
CREATE INDEX IF NOT EXISTS idx_context_tags_range
    ON context_tags(start_utc, end_utc);
CREATE INDEX IF NOT EXISTS idx_context_tags_tag_range
    ON context_tags(tag, start_utc, end_utc);
`

// sleepContextTelemetryChecksum returns the hex sha256 of the exact DDL above.
func sleepContextTelemetryChecksum() string {
	sum := sha256.Sum256([]byte(sleepContextTelemetryDDL))
	return hex.EncodeToString(sum[:])
}

// expectedSleepContextObjects is the object set (tables + indexes) V1 creates.
func expectedSleepContextObjects() []string {
	return []string{
		"sleep_sessions",
		"context_tags",
		"idx_sleep_sessions_range",
		"idx_sleep_sessions_external_id",
		"idx_context_tags_range",
		"idx_context_tags_tag_range",
	}
}

// expectedSleepSessionsColumns guards adoption of a pre-existing
// sleep_sessions table that lacks a ledger row (interrupted first apply).
func expectedSleepSessionsColumns() []string {
	return []string{
		"id", "source", "external_id", "start_utc", "end_utc", "duration_min",
		"deep_min", "light_min", "rem_min", "awake_min", "is_nap",
		"payload_hash", "created_at", "updated_at",
	}
}

// expectedContextTagsColumns guards adoption of a pre-existing context_tags
// table that lacks a ledger row (interrupted first apply).
func expectedContextTagsColumns() []string {
	return []string{
		"id", "tag", "severity", "start_utc", "end_utc", "notes",
		"created_at", "updated_at",
	}
}

// sleepContextTableColumnsMatch reports whether the named table's column set
// exactly matches the expected column names.
func sleepContextTableColumnsMatch(ctx context.Context, conn *sql.Conn, table string, expected []string) (bool, error) {
	rows, err := conn.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	got := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		got[name] = true
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if len(got) != len(expected) {
		return false, nil
	}
	for _, c := range expected {
		if !got[c] {
			return false, nil
		}
	}
	return true, nil
}

// ApplySleepContextTelemetrySchema applies the sleep/context V1 migration.
//
// It is additive (never touches legacy or Track A objects), idempotent
// (re-running is a no-op that preserves every existing row, ID, and audit
// time), and serialized against concurrent initializers via BEGIN IMMEDIATE
// on a pinned connection. A pre-existing object set without a ledger row (the
// collector may have created the tables first against the shared DB) is
// adopted only after an exact column check; an incompatible partial schema
// fails loudly instead of being silently reused or destructively repaired.
func ApplySleepContextTelemetrySchema(db *sql.DB) error {
	if db == nil {
		return errors.New("sleep context schema: nil database handle")
	}
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("sleep context schema: acquire connection: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("sleep context schema: begin immediate: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
		}
	}()

	wantChecksum := sleepContextTelemetryChecksum()

	// The ledger table is shared with the Track A migration and is created
	// if absent with its unchanged schema; only this migration's own row is
	// ever read or written here.
	if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS telemetry_schema_migrations (
		migration_id TEXT PRIMARY KEY,
		checksum TEXT NOT NULL,
		applied_at_utc_ns INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("sleep context schema: create ledger: %w", err)
	}

	var ledgerChecksum string
	err = conn.QueryRowContext(ctx,
		`SELECT checksum FROM telemetry_schema_migrations WHERE migration_id = ?`,
		sleepContextMigrationID).Scan(&ledgerChecksum)

	needCreate := false
	switch {
	case err == nil:
		// Already applied: verify the recorded checksum matches this binary's DDL.
		if ledgerChecksum != wantChecksum {
			return fmt.Errorf("sleep context schema: migration %s recorded checksum %s does not match this binary (%s); refusing to run against an incompatible schema",
				sleepContextMigrationID, ledgerChecksum, wantChecksum)
		}
	case errors.Is(err, sql.ErrNoRows):
		needCreate = true
	default:
		return fmt.Errorf("sleep context schema: read ledger: %w", err)
	}

	if needCreate {
		// Objects may already exist without a ledger row (e.g. the collector
		// created them first, or an interrupted first apply). Adopt only an
		// exactly-matching schema; never create-if-absent over a partial,
		// never repair destructively.
		objects, err := sqliteObjectsExist(ctx, conn)
		if err != nil {
			return fmt.Errorf("sleep context schema: inspect sqlite_master: %w", err)
		}
		anyDataObject := false
		for _, name := range expectedSleepContextObjects() {
			if objects[name] {
				anyDataObject = true
				break
			}
		}
		if anyDataObject {
			for _, table := range []struct {
				name     string
				expected []string
			}{
				{"sleep_sessions", expectedSleepSessionsColumns()},
				{"context_tags", expectedContextTagsColumns()},
			} {
				ok, err := sleepContextTableColumnsMatch(ctx, conn, table.name, table.expected)
				if err != nil {
					return fmt.Errorf("sleep context schema: verify existing %s: %w", table.name, err)
				}
				if !ok {
					return fmt.Errorf("sleep context schema: %s exists without a matching ledger row and does not match the V1 column set; refusing adoption", table.name)
				}
			}
		}
		if _, err := conn.ExecContext(ctx, sleepContextTelemetryDDL); err != nil {
			return fmt.Errorf("sleep context schema: apply %s DDL: %w", sleepContextMigrationID, err)
		}
		if _, err := conn.ExecContext(ctx,
			`INSERT INTO telemetry_schema_migrations (migration_id, checksum, applied_at_utc_ns) VALUES (?, ?, ?)`,
			sleepContextMigrationID, wantChecksum, time.Now().UTC().UnixNano()); err != nil {
			return fmt.Errorf("sleep context schema: record ledger row: %w", err)
		}
	}

	// Final verification: the full expected object set must exist before
	// reporting success.
	objects, err := sqliteObjectsExist(ctx, conn)
	if err != nil {
		return fmt.Errorf("sleep context schema: verify objects: %w", err)
	}
	for _, name := range expectedSleepContextObjects() {
		if !objects[name] {
			return fmt.Errorf("sleep context schema: expected object %q missing after migration", name)
		}
	}

	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("sleep context schema: commit: %w", err)
	}
	committed = true
	return nil
}

// SleepContextTelemetrySchemaReady reports whether the sleep/context V1
// migration has been applied, without writing. It is checked on the supplied
// current handle; readiness is never cached across reconnects.
func SleepContextTelemetrySchemaReady(db *sql.DB) (bool, error) {
	if db == nil {
		return false, errors.New("sleep context schema: nil database handle")
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM telemetry_schema_migrations WHERE migration_id = ?`,
		sleepContextMigrationID).Scan(&count); err != nil {
		return false, err
	}
	return count == 1, nil
}
