package main

// Track A tests: additive migration, idempotence, reversibility, legacy
// preservation, and collector/core schema equivalence. Disposable DBs only
// (t.TempDir()); no production data, no live network.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func newTrackATestFileDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "track_a.db"))
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// seedLegacyBasalRows seeds the legacy compatibility table exactly as the
// archived production shape: mixed timestamp spellings, a duplicate timestamp,
// and an explicit 0.0 row.
func seedLegacyBasalRows(t *testing.T, db *sql.DB) {
	t.Helper()
	must := func(query string, args ...interface{}) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	must(`CREATE TABLE IF NOT EXISTS basal_rates (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		rate_u_hr REAL NOT NULL
	)`)
	must(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		"2026-07-26 08:00:00", 1.05)
	must(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		"2026-12-02 22:15:00+00:00", 1.10)
	must(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		"2026-12-03 18:24:24", 0.0) // explicit suspension row
	must(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		"2026-12-03 18:24:24", 0.0) // duplicate timestamp on purpose
}

func legacyBasalTuples(t *testing.T, db *sql.DB) [][2]string {
	t.Helper()
	rows, err := db.Query(`SELECT timestamp, CAST(rate_u_hr AS TEXT) FROM basal_rates ORDER BY id ASC`)
	if err != nil {
		t.Fatalf("read legacy tuples: %v", err)
	}
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var ts, rate string
		if err := rows.Scan(&ts, &rate); err != nil {
			t.Fatalf("scan legacy: %v", err)
		}
		out = append(out, [2]string{ts, rate})
	}
	return out
}

func TestTrackAMigrationIsAdditiveIdempotentAndPreservesLegacy(t *testing.T) {
	db := newTrackATestFileDB(t)
	seedLegacyBasalRows(t, db)
	before := legacyBasalTuples(t, db)

	// First apply creates everything.
	if err := ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	// Re-apply is a strict no-op.
	if err := ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatalf("re-apply: %v", err)
	}

	// Expected Track A objects exist.
	for _, name := range expectedBasalTelemetryObjects() {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, name).Scan(&count); err != nil {
			t.Fatalf("check %s: %v", name, err)
		}
		if count != 1 {
			t.Errorf("object %s count = %d, want 1", name, count)
		}
	}

	// Ledger row records this binary's checksum.
	var checksum string
	if err := db.QueryRow(`SELECT checksum FROM telemetry_schema_migrations WHERE migration_id = ?`, basalTelemetryMigrationID).Scan(&checksum); err != nil {
		t.Fatalf("ledger read: %v", err)
	}
	if checksum != basalTelemetryChecksum() {
		t.Errorf("ledger checksum = %s, want %s", checksum, basalTelemetryChecksum())
	}

	// Legacy rows byte-identical.
	after := legacyBasalTuples(t, db)
	if len(before) != len(after) {
		t.Fatalf("legacy row count changed: %d -> %d", len(before), len(after))
	}
	for i := range before {
		if before[i] != after[i] {
			t.Errorf("legacy row %d changed: %v -> %v", i, before[i], after[i])
		}
	}
}

func TestTrackAMigrationRefusesIncompatibleExistingTable(t *testing.T) {
	db := newTrackATestFileDB(t)
	// A pre-existing, incompatible basal_telemetry without a ledger row must be
	// refused loudly, never adopted.
	if _, err := db.Exec(`CREATE TABLE basal_telemetry (id INTEGER PRIMARY KEY, rate REAL)`); err != nil {
		t.Fatalf("seed incompatible table: %v", err)
	}
	err := ApplyBasalTelemetrySchema(db)
	if err == nil {
		t.Fatal("expected adoption refusal for incompatible basal_telemetry, got nil")
	}
}

// pinnedCoreBasalTelemetryDDL is the byte-exact DDL from the CORE initializer
// (services/core/basal_schema.go basalTelemetryDDL). Core and collector are
// separate main-package modules that cannot import each other, so the core DDL
// is pinned here for the cross-module equivalence test (defect fix: the
// previous version invoked the COLLECTOR initializer for both sides, so the
// core DDL was never actually exercised). TestTrackACoreSchemaEquivalence in
// services/core/basal_telemetry_test.go performs the mirror-image check:
// the CORE initializer's output against the pinned collector DDL checksum.
const pinnedCoreBasalTelemetryDDL = `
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

func TestTrackASchemaEquivalenceCollectorAndCoreInit(t *testing.T) {
	// Defect fix: this test previously invoked the COLLECTOR initializer for
	// both fixtures, so the core DDL was never exercised. The core initializer
	// cannot be imported (separate main packages), so its DDL is pinned above
	// (pinnedCoreBasalTelemetryDDL) and applied verbatim as the core-side
	// fixture. The pinned DDL must be byte-identical to this module's DDL —
	// the two initializers must produce an identical object set; the collector
	// InitDB and the core configureDB DDL for LEGACY tables may differ (rate
	// default), but the Track A objects must match exactly.
	collectorDB := InitDB(":memory:")
	collectorDB.SetMaxOpenConns(1)
	defer collectorDB.Close()

	coreDB := newTrackATestFileDB(t)
	// Minimal legacy core-shaped schema (history.go configureDB subset).
	if _, err := coreDB.Exec(`CREATE TABLE IF NOT EXISTS basal_rates (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		rate_u_hr REAL NOT NULL DEFAULT 1.0
	)`); err != nil {
		t.Fatalf("core legacy: %v", err)
	}
	// Apply the pinned CORE DDL verbatim (the exact statements the core
	// initializer runs), so the core side of the equivalence is genuine. The
	// ledger table is created separately by the initializer (see
	// ApplyBasalTelemetrySchema); create it here too so the object sets match.
	if _, err := coreDB.Exec(`CREATE TABLE IF NOT EXISTS telemetry_schema_migrations (
		migration_id TEXT PRIMARY KEY,
		checksum TEXT NOT NULL,
		applied_at_utc_ns INTEGER NOT NULL
	)`); err != nil {
		t.Fatalf("core ledger table: %v", err)
	}
	if _, err := coreDB.Exec(pinnedCoreBasalTelemetryDDL); err != nil {
		t.Fatalf("core pinned DDL apply: %v", err)
	}

	// The pinned core DDL must be byte-identical to the collector DDL.
	if pinnedCoreBasalTelemetryDDL != basalTelemetryDDL {
		t.Fatalf("pinned core DDL differs from collector basalTelemetryDDL (checksums %s vs %s)",
			pinnedChecksum(t, pinnedCoreBasalTelemetryDDL), pinnedChecksum(t, basalTelemetryDDL))
	}

	listObjects := func(db *sql.DB) map[string]bool {
		t.Helper()
		rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type IN ('table','index') AND name LIKE '%basal_telemetry%' OR name IN ('telemetry_schema_migrations','sync_stream_state','sync_range_attempts','idx_sync_attempts_stream')`)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		defer rows.Close()
		out := map[string]bool{}
		for rows.Next() {
			var n string
			_ = rows.Scan(&n)
			out[n] = true
		}
		return out
	}
	a := listObjects(collectorDB)
	b := listObjects(coreDB)
	if len(a) != len(b) {
		t.Fatalf("object sets differ: collector=%v core=%v", a, b)
	}
	for name := range a {
		if !b[name] {
			t.Errorf("object %s missing in core initializer output", name)
		}
	}
}

// pinnedChecksum returns the hex sha256 of a pinned DDL string (test-only).
func pinnedChecksum(t *testing.T, ddl string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(ddl))
	return hex.EncodeToString(sum[:])
}

func TestTrackADowngradeDropsOnlyTrackAObjects(t *testing.T) {
	db := newTrackATestFileDB(t)
	seedLegacyBasalRows(t, db)
	before := legacyBasalTuples(t, db)

	if err := ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatalf("apply: %v", err)
	}
	// Insert some telemetry data to prove the drop is explicit, not incidental.
	now := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	sk := StreamKey{Source: "glooko", SubjectKey: "acct", DeviceKey: "urn:glooko:device:unknown:acct", Stream: "scheduledBasal"}
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	rate := 1.0
	_ = rate
	ev := BasalTelemetryEvent{Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey,
		Stream: sk.Stream, EventType: "basal_rate_change", Timestamp: now, RawTimestamp: "x", TimezoneName: "America/Chicago", RateUHr: &rate}
	if _, err := persistTestEvents(tx, sk, now.Add(-5*time.Minute), now.Add(5*time.Minute), []BasalTelemetryEvent{ev}, now.Add(time.Second)); err != nil {
		t.Fatalf("persist: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// Destructive downgrade (operator-invoked; export prerequisite documented).
	if err := DropBasalTelemetrySchema(db); err != nil {
		t.Fatalf("downgrade: %v", err)
	}
	// All data objects and indexes are dropped; the ledger ROW is removed.
	// The ledger TABLE itself may remain (plan A1 step 6: keep the ledger if
	// other migrations could use it), with zero track_a_001 rows.
	for _, name := range expectedBasalTelemetryObjects()[1:] { // skip ledger table
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, name).Scan(&count); err != nil {
			t.Fatalf("check %s: %v", name, err)
		}
		if count != 0 {
			t.Errorf("object %s survived downgrade", name)
		}
	}
	var ledgerRows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM telemetry_schema_migrations WHERE migration_id = ?`, basalTelemetryMigrationID).Scan(&ledgerRows); err != nil {
		t.Fatalf("ledger row check: %v", err)
	}
	if ledgerRows != 0 {
		t.Errorf("track_a_001 ledger rows after downgrade = %d, want 0", ledgerRows)
	}
	// Legacy untouched.
	after := legacyBasalTuples(t, db)
	if len(before) != len(after) {
		t.Fatalf("legacy rows changed by downgrade: %d -> %d", len(before), len(after))
	}
	// Re-apply works after rollback configuration is cleared.
	if err := ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatalf("re-apply after downgrade: %v", err)
	}
}

func TestTrackAReadyHelper(t *testing.T) {
	db := newTrackATestFileDB(t)
	ready, err := BasalTelemetrySchemaReady(db)
	if err == nil {
		// No schema yet: query fails because the ledger table is absent.
		_ = ready
	}
	if err := ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatalf("apply: %v", err)
	}
	ready, err = BasalTelemetrySchemaReady(db)
	if err != nil || !ready {
		t.Errorf("ready = %v, err = %v after apply; want true, nil", ready, err)
	}
}

// persistTestEvents persists a range inside a caller-managed transaction using the
// production code path (identity upserts + derived buckets).
func persistTestEvents(tx *sql.Tx, sk StreamKey, start, end time.Time, events []BasalTelemetryEvent, now time.Time) (TelemetryStats, error) {
	c := &GlookoClient{}
	return c.PersistBasalRange(context.Background(), tx, sk, start, end, events, now)
}
