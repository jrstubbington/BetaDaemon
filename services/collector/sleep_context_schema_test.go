package main

// Sleep + context telemetry schema tests: additive migration, idempotence,
// legacy preservation, adoption refusal, readiness. Disposable DBs only
// (t.TempDir()); no production data, no network. Mirrors the Track A schema
// test style in basal_schema_test.go.

import (
	"database/sql"
	"testing"

	"betadaemon/pkg/dbschema"
)

func TestSleepContextSchemaAdditiveIdempotentPreservesLegacy(t *testing.T) {
	db := newTrackATestFileDB(t)
	seedLegacyBasalRows(t, db)
	before := legacyBasalTuples(t, db)
	// A legacy clinical table + row must also survive untouched. The raw
	// file DB has no InitDB side effects, so create the legacy shape first.
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS bg_readings (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		value_mgdl REAL NOT NULL,
		trend TEXT
	)`); err != nil {
		t.Fatalf("create bg_readings: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, trend) VALUES (?, ?, ?)`,
		"2026-12-01 08:00:00", 120.0, "Flat"); err != nil {
		t.Fatalf("seed bg_readings: %v", err)
	}

	// First apply creates everything; re-apply is a strict no-op.
	if err := dbschema.ApplySleepContextTelemetrySchema(db); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	if err := dbschema.ApplySleepContextTelemetrySchema(db); err != nil {
		t.Fatalf("re-apply: %v", err)
	}

	// Expected objects exist exactly once.
	for _, name := range dbschema.ExpectedSleepContextObjects() {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, name).Scan(&count); err != nil {
			t.Fatalf("check %s: %v", name, err)
		}
		if count != 1 {
			t.Errorf("object %s count = %d, want 1", name, count)
		}
	}

	// Ledger row records this binary's checksum, and the basal ledger row is
	// untouched.
	var checksum string
	if err := db.QueryRow(`SELECT checksum FROM telemetry_schema_migrations WHERE migration_id = ?`,
		dbschema.SleepContextMigrationID).Scan(&checksum); err != nil {
		t.Fatalf("ledger read: %v", err)
	}
	if checksum != dbschema.SleepContextTelemetryChecksum() {
		t.Errorf("ledger checksum = %s, want %s", checksum, dbschema.SleepContextTelemetryChecksum())
	}
	var basalLedgerRows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM telemetry_schema_migrations WHERE migration_id = ?`,
		dbschema.BasalTelemetryMigrationID).Scan(&basalLedgerRows); err != nil {
		t.Fatalf("basal ledger read: %v", err)
	}
	if basalLedgerRows != 0 {
		t.Errorf("basal ledger rows = %d, want 0 (sleep migration must not fabricate basal state)", basalLedgerRows)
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
	var bgCount int
	var bgValue float64
	if err := db.QueryRow(`SELECT COUNT(*), MAX(value_mgdl) FROM bg_readings`).Scan(&bgCount, &bgValue); err != nil {
		t.Fatalf("bg_readings read: %v", err)
	}
	if bgCount != 1 || bgValue != 120.0 {
		t.Errorf("bg_readings changed: count=%d max=%v, want count=1 max=120", bgCount, bgValue)
	}

	// The new table accepts NULL stage totals / NULL nap, and enforces the
	// required UNIQUE(source, start_utc, end_utc) key.
	if _, err := db.Exec(`INSERT INTO sleep_sessions
		(source, external_id, start_utc, end_utc, duration_min, payload_hash, created_at, updated_at)
		VALUES ('google_health', NULL, '2026-12-05T04:00:00.000000000Z', '2026-12-05T07:00:00.000000000Z', 180.0,
		'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', '2026-12-05T12:00:00.000000000Z', '2026-12-05T12:00:00.000000000Z')`); err != nil {
		t.Fatalf("insert sleep session with NULL stages: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO sleep_sessions
		(source, external_id, start_utc, end_utc, duration_min, payload_hash, created_at, updated_at)
		VALUES ('google_health', NULL, '2026-12-05T04:00:00.000000000Z', '2026-12-05T07:00:00.000000000Z', 180.0,
		'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', '2026-12-05T12:00:00.000000000Z', '2026-12-05T12:00:00.000000000Z')`); err == nil {
		t.Error("duplicate (source, start_utc, end_utc) insert was accepted; want UNIQUE constraint violation")
	}
}

func TestSleepContextSchemaRefusesIncompatibleExistingTable(t *testing.T) {
	db := newTrackATestFileDB(t)
	// A pre-existing, incompatible sleep_sessions without a ledger row must
	// be refused loudly, never adopted or repaired.
	if _, err := db.Exec(`CREATE TABLE sleep_sessions (id INTEGER PRIMARY KEY, rate REAL)`); err != nil {
		t.Fatalf("seed incompatible table: %v", err)
	}
	if err := dbschema.ApplySleepContextTelemetrySchema(db); err == nil {
		t.Fatal("expected adoption refusal for incompatible sleep_sessions, got nil")
	}
}

func TestSleepContextSchemaNilHandle(t *testing.T) {
	if err := dbschema.ApplySleepContextTelemetrySchema(nil); err == nil {
		t.Error("ApplySleepContextTelemetrySchema(nil) = nil error, want error")
	}
	if ready, err := dbschema.SleepContextTelemetrySchemaReady(nil); err == nil || ready {
		t.Errorf("SleepContextTelemetrySchemaReady(nil) = (%v, %v), want (false, error)", ready, err)
	}
}

func TestSleepContextSchemaReadyHelper(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplySleepContextTelemetrySchema(db); err != nil {
		t.Fatalf("apply: %v", err)
	}
	ready, err := dbschema.SleepContextTelemetrySchemaReady(db)
	if err != nil || !ready {
		t.Errorf("ready = %v, err = %v after apply; want true, nil", ready, err)
	}
}

// TestSleepContextSchemaInitDBIntegration proves the production InitDB path
// applies the sleep/context migration alongside the basal migration.
func TestSleepContextSchemaInitDBIntegration(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	init := InitDB(":memory:")
	defer init.Close()
	ready, err := dbschema.SleepContextTelemetrySchemaReady(init)
	if err != nil || !ready {
		t.Fatalf("sleep schema ready after InitDB = %v, err = %v; want true, nil", ready, err)
	}
	basalReady, err := dbschema.BasalTelemetrySchemaReady(init)
	if err != nil || !basalReady {
		t.Errorf("basal schema ready after InitDB = %v, err = %v; want true, nil", basalReady, err)
	}
}
