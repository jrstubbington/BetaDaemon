package main

// Track A — Reliable 5-Minute Basal Telemetry: additive, versioned, reversible schema.
//
// GUARDRAILS (see scratch/kinetic_sweep/basal_telemetry_gap_audit/TRACK_A_PLAN.md §6 A1):
//   - The legacy `basal_rates` table, its rows, identifiers, timestamps and rates are
//     NOT modified, copied, shifted or dropped. All storage below is new and additive.
//   - Delivered-basal verdict: NO verified delivered-basal series is available to the
//     current Glooko integration (only programmed `scheduledBasal` plus delivered
//     *boluses*). Five-minute buckets derived from the programmed schedule MUST be
//     labeled `derived_schedule`, never `delivered`. Nothing in this package writes a
//     `delivered` basal row; that data kind exists so a future, *verified* delivered/
//     temp-basal/suspension series can be stored under an explicit capability gate.
//   - Explicit 0.0 U/hr (suspension) is a known numeric zero. Missing/unknown rate is
//     SQL NULL. They are never conflated (no sentinel values, no omitted-field defaults).
//   - Rollback: `ApplyBasalTelemetrySchema` is idempotent and additive. Readers can roll
//     back to the legacy compatibility path by configuration alone (the new tables keep
//     their rows). The optional destructive downgrade is `DropBasalTelemetrySchema`
//     (operator-invoked only, never automatic; export new data first).
//
// This file intentionally duplicates services/core/basal_schema.go (same DDL/checksum):
// collector and core are separate main-package modules, so neither can import the other,
// and Track A adds no shared module (see plan §6 A1). Tests in both packages assert the
// two initializers produce an identical object set.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// basalTelemetryMigrationID identifies the single Track A V1 migration.
const basalTelemetryMigrationID = "track_a_001"

// basalTelemetryCanonicalTimeLayout is fixed-width UTC with nine fractional digits.
const basalTelemetryCanonicalTimeLayout = "2006-01-02T15:04:05.000000000"

// BasalBucketNs is the width of one derived 5-minute bucket in nanoseconds.
const BasalBucketNs int64 = 300000000000

// CanonicalUTC renders a fixed-width canonical UTC timestamp (trailing 'Z').
func CanonicalUTC(t time.Time) string {
	return t.UTC().Format(basalTelemetryCanonicalTimeLayout) + "Z"
}

// basalTelemetryDDL is the exact V1 DDL. Checksummed by basalTelemetryChecksum.
// Time integers are signed Unix nanoseconds in UTC; canonical text uses
// CanonicalUTC. All comparisons/identities use integers so SQLite second-level
// string truncation can never merge distinct events.
// basalTelemetryDDL is the exact V1 DDL. Checksummed by basalTelemetryChecksum.
// Time integers are signed Unix nanoseconds in UTC; canonical text uses
// CanonicalUTC. All comparisons/identities use integers so SQLite second-level
// string truncation can never merge distinct events.
// The data tables are CREATE IF NOT EXISTS so an interrupted first apply can be
// resumed; the ledger itself is guarded by the migration pre-check above.
const basalTelemetryDDL = `
CREATE TABLE IF NOT EXISTS basal_telemetry (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    record_type TEXT NOT NULL CHECK (record_type IN ('event','bucket')),
    source TEXT NOT NULL,
    subject_key TEXT NOT NULL,
    device_key TEXT NOT NULL,
    stream TEXT NOT NULL,
    data_kind TEXT NOT NULL CHECK (data_kind IN ('scheduled','delivered','derived_schedule')),
    identity_key TEXT NOT NULL,
    source_event_id TEXT,
    event_type TEXT NOT NULL,
    ts_utc_ns INTEGER NOT NULL,
    timestamp_utc TEXT NOT NULL,
    raw_timestamp TEXT,
    timezone_name TEXT,
    normalizer_version TEXT NOT NULL,
    valid_until_utc_ns INTEGER,
    rate_u_hr REAL CHECK (rate_u_hr IS NULL OR rate_u_hr >= 0),
    delivered_units REAL CHECK (delivered_units IS NULL OR delivered_units >= 0),
    is_suspension INTEGER CHECK (is_suspension IN (0,1) OR is_suspension IS NULL),
    quality TEXT NOT NULL CHECK (quality IN ('known','missing','invalid','ambiguous_time','stale','partial')),
    coverage_ns INTEGER NOT NULL DEFAULT 0 CHECK (coverage_ns BETWEEN 0 AND 300000000000),
    provenance_json TEXT NOT NULL,
    payload_hash TEXT NOT NULL,
    source_updated_utc_ns INTEGER,
    first_seen_utc_ns INTEGER NOT NULL,
    last_seen_utc_ns INTEGER NOT NULL,
    CHECK (valid_until_utc_ns IS NULL OR valid_until_utc_ns > ts_utc_ns),
    CHECK (record_type != 'bucket' OR ts_utc_ns % 300000000000 = 0),
    CHECK (record_type != 'bucket' OR data_kind != 'scheduled'),
    CHECK (record_type != 'bucket' OR
           (valid_until_utc_ns IS NOT NULL AND valid_until_utc_ns = ts_utc_ns + 300000000000)),
    CHECK (record_type != 'bucket' OR quality != 'known' OR
           (rate_u_hr IS NOT NULL AND coverage_ns = 300000000000)),
    CHECK (quality != 'known' OR rate_u_hr IS NOT NULL OR delivered_units IS NOT NULL),
    CHECK (data_kind = 'delivered' OR (delivered_units IS NULL AND is_suspension IS NULL)),
    UNIQUE (source, subject_key, device_key, stream, record_type, data_kind, identity_key)
);
CREATE INDEX IF NOT EXISTS idx_basal_telemetry_range
    ON basal_telemetry(source, subject_key, device_key, stream, record_type, data_kind, ts_utc_ns);
CREATE INDEX IF NOT EXISTS idx_basal_telemetry_quality
    ON basal_telemetry(record_type, data_kind, quality, ts_utc_ns);

CREATE TABLE IF NOT EXISTS sync_stream_state (
    source TEXT NOT NULL,
    subject_key TEXT NOT NULL,
    device_key TEXT NOT NULL,
    stream TEXT NOT NULL,
    mode TEXT NOT NULL CHECK (mode IN ('live','backfill','reconcile')),
    range_floor_utc_ns INTEGER NOT NULL,
    committed_until_utc_ns INTEGER NOT NULL,
    target_until_utc_ns INTEGER,
    pending_start_utc_ns INTEGER,
    pending_end_utc_ns INTEGER,
    last_attempt_utc_ns INTEGER,
    last_success_utc_ns INTEGER,
    last_error_code TEXT,
    last_error_message TEXT,
    version INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (source, subject_key, device_key, stream, mode),
    CHECK (committed_until_utc_ns >= range_floor_utc_ns),
    CHECK ((pending_start_utc_ns IS NULL AND pending_end_utc_ns IS NULL) OR
           (pending_start_utc_ns IS NOT NULL AND pending_end_utc_ns IS NOT NULL AND
            pending_end_utc_ns > pending_start_utc_ns))
);

CREATE TABLE IF NOT EXISTS sync_range_attempts (
    attempt_id TEXT PRIMARY KEY,
    source TEXT NOT NULL,
    subject_key TEXT NOT NULL,
    device_key TEXT NOT NULL,
    stream TEXT NOT NULL,
    mode TEXT NOT NULL CHECK (mode IN ('live','backfill','reconcile')),
    range_start_utc_ns INTEGER NOT NULL,
    range_end_utc_ns INTEGER NOT NULL,
    started_at_utc_ns INTEGER NOT NULL,
    finished_at_utc_ns INTEGER,
    status TEXT NOT NULL CHECK (status IN ('running','succeeded','failed','abandoned')),
    stage TEXT NOT NULL,
    http_status INTEGER,
    page_count INTEGER NOT NULL DEFAULT 0,
    raw_rows INTEGER NOT NULL DEFAULT 0,
    parsed_rows INTEGER NOT NULL DEFAULT 0,
    invalid_rows INTEGER NOT NULL DEFAULT 0,
    inserted_rows INTEGER NOT NULL DEFAULT 0,
    updated_rows INTEGER NOT NULL DEFAULT 0,
    unchanged_rows INTEGER NOT NULL DEFAULT 0,
    explicit_zero_rows INTEGER NOT NULL DEFAULT 0,
    known_buckets INTEGER NOT NULL DEFAULT 0,
    missing_buckets INTEGER NOT NULL DEFAULT 0,
    newest_event_utc_ns INTEGER,
    error_code TEXT,
    error_message TEXT,
    CHECK (range_end_utc_ns > range_start_utc_ns)
);
CREATE INDEX IF NOT EXISTS idx_sync_attempts_stream
    ON sync_range_attempts(source, subject_key, device_key, stream, started_at_utc_ns);
`

// basalTelemetryChecksum returns the hex sha256 of the exact DDL above.
func basalTelemetryChecksum() string {
	sum := sha256.Sum256([]byte(basalTelemetryDDL))
	return hex.EncodeToString(sum[:])
}

// expectedBasalTelemetryObjects is the object set (tables + indexes) V1 must create.
func expectedBasalTelemetryObjects() []string {
	return []string{
		"telemetry_schema_migrations",
		"basal_telemetry",
		"sync_stream_state",
		"sync_range_attempts",
		"idx_basal_telemetry_range",
		"idx_basal_telemetry_quality",
		"idx_sync_attempts_stream",
	}
}

// expectedBasalTelemetryColumns guards adoption of a pre-existing basal_telemetry
// table that lacks a ledger row (plan §6 A1 protocol step 2).
func expectedBasalTelemetryColumns() []string {
	return []string{
		"id", "record_type", "source", "subject_key", "device_key", "stream",
		"data_kind", "identity_key", "source_event_id", "event_type", "ts_utc_ns",
		"timestamp_utc", "raw_timestamp", "timezone_name", "normalizer_version",
		"valid_until_utc_ns", "rate_u_hr", "delivered_units", "is_suspension",
		"quality", "coverage_ns", "provenance_json", "payload_hash",
		"source_updated_utc_ns", "first_seen_utc_ns", "last_seen_utc_ns",
	}
}

func sqliteObjectsExist(ctx context.Context, conn *sql.Conn) (map[string]bool, error) {
	rows, err := conn.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type IN ('table','index')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		found[name] = true
	}
	return found, rows.Err()
}

func basalTelemetryColumnsMatch(ctx context.Context, conn *sql.Conn) (bool, error) {
	rows, err := conn.QueryContext(ctx, `PRAGMA table_info(basal_telemetry)`)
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
	if len(got) != len(expectedBasalTelemetryColumns()) {
		return false, nil
	}
	for _, c := range expectedBasalTelemetryColumns() {
		if !got[c] {
			return false, nil
		}
	}
	return true, nil
}

// ApplyBasalTelemetrySchema applies the Track A V1 migration.
//
// It is additive (never touches legacy objects), idempotent (re-running is a no-op),
// and serialized against concurrent initializers via BEGIN IMMEDIATE on a pinned
// connection. A pre-existing object set without a ledger row is adopted only after an
// exact column check; an incompatible partial schema fails readiness loudly instead of
// being silently reused.
func ApplyBasalTelemetrySchema(db *sql.DB) error {
	if db == nil {
		return errors.New("basal telemetry schema: nil database handle")
	}
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("basal telemetry schema: acquire connection: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("basal telemetry schema: begin immediate: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
		}
	}()

	wantChecksum := basalTelemetryChecksum()

	// Ledger table itself is created-if-absent; everything else is gated on the ledger.
	if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS telemetry_schema_migrations (
		migration_id TEXT PRIMARY KEY,
		checksum TEXT NOT NULL,
		applied_at_utc_ns INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("basal telemetry schema: create ledger: %w", err)
	}

	var ledgerChecksum string
	err = conn.QueryRowContext(ctx,
		`SELECT checksum FROM telemetry_schema_migrations WHERE migration_id = ?`,
		basalTelemetryMigrationID).Scan(&ledgerChecksum)

	needCreate := false
	switch {
	case err == nil:
		// Already applied: verify the recorded checksum matches this binary's DDL.
		if ledgerChecksum != wantChecksum {
			return fmt.Errorf("basal telemetry schema: migration %s recorded checksum %s does not match this binary (%s); refusing to run against an incompatible schema",
				basalTelemetryMigrationID, ledgerChecksum, wantChecksum)
		}
	case errors.Is(err, sql.ErrNoRows):
		needCreate = true
	default:
		return fmt.Errorf("basal telemetry schema: read ledger: %w", err)
	}

	if needCreate {
		// Objects may already exist without a ledger row (e.g. interrupted first apply).
		// Adopt only an exactly-matching schema; never create-if-absent over a partial.
		objects, err := sqliteObjectsExist(ctx, conn)
		if err != nil {
			return fmt.Errorf("basal telemetry schema: inspect sqlite_master: %w", err)
		}
		anyDataObject := false
		for _, name := range expectedBasalTelemetryObjects()[1:] { // skip the ledger itself
			if objects[name] {
				anyDataObject = true
				break
			}
		}
		if anyDataObject {
			ok, err := basalTelemetryColumnsMatch(ctx, conn)
			if err != nil {
				return fmt.Errorf("basal telemetry schema: verify existing basal_telemetry: %w", err)
			}
			if !ok {
				return errors.New("basal telemetry schema: basal_telemetry exists without a matching ledger row and does not match the V1 column set; refusing adoption")
			}
		}
		if _, err := conn.ExecContext(ctx, basalTelemetryDDL); err != nil {
			return fmt.Errorf("basal telemetry schema: apply track_a_001 DDL: %w", err)
		}
		if _, err := conn.ExecContext(ctx,
			`INSERT INTO telemetry_schema_migrations (migration_id, checksum, applied_at_utc_ns) VALUES (?, ?, ?)`,
			basalTelemetryMigrationID, wantChecksum, time.Now().UTC().UnixNano()); err != nil {
			return fmt.Errorf("basal telemetry schema: record ledger row: %w", err)
		}
	}

	// Final verification: the full expected object set must exist before we report success.
	objects, err := sqliteObjectsExist(ctx, conn)
	if err != nil {
		return fmt.Errorf("basal telemetry schema: verify objects: %w", err)
	}
	for _, name := range expectedBasalTelemetryObjects() {
		if !objects[name] {
			return fmt.Errorf("basal telemetry schema: expected object %q missing after migration", name)
		}
	}

	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("basal telemetry schema: commit: %w", err)
	}
	committed = true
	return nil
}

// BasalTelemetrySchemaReady reports whether the Track A V1 schema has been applied.
func BasalTelemetrySchemaReady(db *sql.DB) (bool, error) {
	if db == nil {
		return false, errors.New("basal telemetry schema: nil database handle")
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM telemetry_schema_migrations WHERE migration_id = ?`,
		basalTelemetryMigrationID).Scan(&count); err != nil {
		return false, err
	}
	return count == 1, nil
}

// DropBasalTelemetrySchema is the OPTIONAL destructive downgrade (plan §6 A1 step 6).
//
// NEVER called automatically. Operator-invoked only, after exporting all new telemetry
// data and with explicit authorization. It drops only Track A objects:
//   telemetry indexes, sync_range_attempts, sync_stream_state, basal_telemetry,
//   and the track_a_001 ledger row. The legacy `basal_rates` table and every legacy row
//   are untouched. Re-running ApplyBasalTelemetrySchema afterwards re-creates the schema.
func DropBasalTelemetrySchema(db *sql.DB) error {
	if db == nil {
		return errors.New("basal telemetry schema downgrade: nil database handle")
	}
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("basal telemetry schema downgrade: acquire connection: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("basal telemetry schema downgrade: begin immediate: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
		}
	}()

	// Downgrade only objects this migration owns. Legacy DDL is never touched.
	drop := []string{
		`DROP INDEX IF EXISTS idx_basal_telemetry_range`,
		`DROP INDEX IF EXISTS idx_basal_telemetry_quality`,
		`DROP INDEX IF EXISTS idx_sync_attempts_stream`,
		`DROP TABLE IF EXISTS sync_range_attempts`,
		`DROP TABLE IF EXISTS sync_stream_state`,
		`DROP TABLE IF EXISTS basal_telemetry`,
	}
	for _, stmt := range drop {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("basal telemetry schema downgrade: %q: %w", stmt, err)
		}
	}
	if _, err := conn.ExecContext(ctx,
		`DELETE FROM telemetry_schema_migrations WHERE migration_id = ?`, basalTelemetryMigrationID); err != nil {
		return fmt.Errorf("basal telemetry schema downgrade: remove ledger row: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("basal telemetry schema downgrade: commit: %w", err)
	}
	committed = true
	return nil
}