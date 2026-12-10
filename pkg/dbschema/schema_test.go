package dbschema

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

const (
	pinnedBasalTelemetrySHA256        = "32446a779562f5b7576602c2dac3b862cd5b81c9f29b943242f14e8a3c480c18"
	pinnedSleepContextTelemetrySHA256 = "b25479bbacce7e23a14885c2b08a22b40692df9168a202f431ca224dbe34e895"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "dbschema_test.db"))
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestPinnedDDLChecksumsUnchanged(t *testing.T) {
	if got := BasalTelemetryChecksum(); got != pinnedBasalTelemetrySHA256 {
		t.Fatalf("BasalTelemetryChecksum() = %s, want %s (DDL byte change breaks production migration ledger)", got, pinnedBasalTelemetrySHA256)
	}
	if got := SleepContextTelemetryChecksum(); got != pinnedSleepContextTelemetrySHA256 {
		t.Fatalf("SleepContextTelemetryChecksum() = %s, want %s (DDL byte change breaks production migration ledger)", got, pinnedSleepContextTelemetrySHA256)
	}
}

func TestGetDBPath(t *testing.T) {
	t.Setenv("BETADAEMON_DB_PATH", "/custom/path/test.db")
	if got := GetDBPath(); got != "/custom/path/test.db" {
		t.Errorf("GetDBPath() with env = %q, want /custom/path/test.db", got)
	}

	t.Setenv("BETADAEMON_DB_PATH", "")
	got := GetDBPath()
	wantSuffix := filepath.Join("data", "betadaemon.db")
	if len(got) < len(wantSuffix) || got[len(got)-len(wantSuffix):] != wantSuffix {
		t.Errorf("GetDBPath() default = %q, want suffix %q", got, wantSuffix)
	}
}

func TestBasalAndSleepSchemasApplyIdempotentAndDowngrade(t *testing.T) {
	db := openTestDB(t)

	if err := ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatalf("ApplyBasalTelemetrySchema first: %v", err)
	}
	if err := ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatalf("ApplyBasalTelemetrySchema second: %v", err)
	}
	ready, err := BasalTelemetrySchemaReady(db)
	if err != nil || !ready {
		t.Fatalf("BasalTelemetrySchemaReady = (%v, %v), want (true, nil)", ready, err)
	}

	if err := ApplySleepContextTelemetrySchema(db); err != nil {
		t.Fatalf("ApplySleepContextTelemetrySchema first: %v", err)
	}
	if err := ApplySleepContextTelemetrySchema(db); err != nil {
		t.Fatalf("ApplySleepContextTelemetrySchema second: %v", err)
	}
	ready, err = SleepContextTelemetrySchemaReady(db)
	if err != nil || !ready {
		t.Fatalf("SleepContextTelemetrySchemaReady = (%v, %v), want (true, nil)", ready, err)
	}

	if err := DropBasalTelemetrySchema(db); err != nil {
		t.Fatalf("DropBasalTelemetrySchema: %v", err)
	}
	ready, err = BasalTelemetrySchemaReady(db)
	if err != nil || ready {
		t.Fatalf("BasalTelemetrySchemaReady after drop = (%v, %v), want (false, nil)", ready, err)
	}
	// Sleep schema must survive basal downgrade untouched.
	ready, err = SleepContextTelemetrySchemaReady(db)
	if err != nil || !ready {
		t.Fatalf("SleepContextTelemetrySchemaReady after basal drop = (%v, %v), want (true, nil)", ready, err)
	}
}

func TestSchemasRefuseIncompatiblePreexistingTables(t *testing.T) {
	db1 := openTestDB(t)
	if _, err := db1.Exec(`CREATE TABLE basal_telemetry (id INTEGER PRIMARY KEY, rate REAL)`); err != nil {
		t.Fatal(err)
	}
	if err := ApplyBasalTelemetrySchema(db1); err == nil {
		t.Error("expected error adopting incompatible basal_telemetry, got nil")
	}

	db2 := openTestDB(t)
	if _, err := db2.Exec(`CREATE TABLE sleep_sessions (id INTEGER PRIMARY KEY, rate REAL)`); err != nil {
		t.Fatal(err)
	}
	if err := ApplySleepContextTelemetrySchema(db2); err == nil {
		t.Error("expected error adopting incompatible sleep_sessions, got nil")
	}
}

func TestEnsureAlcoholColumnsIdempotentAndPreservesRows(t *testing.T) {
	db := openTestDB(t)

	// Missing tables should be skipped without error.
	if err := EnsureAlcoholColumns(db); err != nil {
		t.Fatalf("EnsureAlcoholColumns on empty db: %v", err)
	}

	// Legacy meals and foods tables without alcohol_grams.
	if _, err := db.Exec(`
		CREATE TABLE meals (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			carbs_g REAL NOT NULL DEFAULT 0,
			caffeine_mg REAL NOT NULL DEFAULT 0.0
		);
		CREATE TABLE foods (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL UNIQUE,
			carbs_g REAL NOT NULL DEFAULT 0,
			caffeine_mg REAL NOT NULL DEFAULT 0.0
		);
		INSERT INTO meals (timestamp, name, carbs_g, caffeine_mg) VALUES ('2026-12-05 12:00:00', 'Coffee', 0, 130);
		INSERT INTO foods (name, carbs_g, caffeine_mg) VALUES ('Espresso', 0, 65);
	`); err != nil {
		t.Fatalf("seed legacy tables: %v", err)
	}

	if err := EnsureAlcoholColumns(db); err != nil {
		t.Fatalf("EnsureAlcoholColumns #1: %v", err)
	}
	if err := EnsureAlcoholColumns(db); err != nil {
		t.Fatalf("EnsureAlcoholColumns #2 (idempotent): %v", err)
	}

	var mealAlc, foodAlc float64
	if err := db.QueryRow(`SELECT alcohol_grams FROM meals WHERE name = 'Coffee'`).Scan(&mealAlc); err != nil {
		t.Fatalf("query meals.alcohol_grams: %v", err)
	}
	if mealAlc != 0.0 {
		t.Errorf("legacy meal alcohol_grams = %v, want 0.0", mealAlc)
	}
	if err := db.QueryRow(`SELECT alcohol_grams FROM foods WHERE name = 'Espresso'`).Scan(&foodAlc); err != nil {
		t.Fatalf("query foods.alcohol_grams: %v", err)
	}
	if foodAlc != 0.0 {
		t.Errorf("legacy food alcohol_grams = %v, want 0.0", foodAlc)
	}
}
