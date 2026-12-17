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

type tableColInfo struct {
	colType string
	notNull int
	dflt    sql.NullString
}

func inspectTableColumns(t *testing.T, db *sql.DB, table string) map[string]tableColInfo {
	t.Helper()
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		t.Fatalf("PRAGMA table_info(%s): %v", table, err)
	}
	defer rows.Close()
	cols := make(map[string]tableColInfo)
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			t.Fatalf("scan table_info(%s): %v", table, err)
		}
		cols[name] = tableColInfo{colType: colType, notNull: notNull, dflt: dflt}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows err table_info(%s): %v", table, err)
	}
	return cols
}

func sqliteIndexExists(t *testing.T, db *sql.DB, indexName string) bool {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, indexName).Scan(&count); err != nil {
		t.Fatalf("query sqlite_master for index %s: %v", indexName, err)
	}
	return count > 0
}

func assertProviderColumnsOnBGAndInsulin(t *testing.T, db *sql.DB) {
	t.Helper()
	bgCols := inspectTableColumns(t, db, "bg_readings")
	for _, want := range []struct {
		name    string
		notNull int
		dflt    sql.NullString
	}{
		{name: "source", notNull: 1, dflt: sql.NullString{String: "'cgm'", Valid: true}},
		{name: "provider", notNull: 1, dflt: sql.NullString{String: "''", Valid: true}},
		{name: "external_id", notNull: 0, dflt: sql.NullString{Valid: false}},
	} {
		got, ok := bgCols[want.name]
		if !ok {
			t.Errorf("bg_readings missing column %q", want.name)
			continue
		}
		if got.colType != "TEXT" || got.notNull != want.notNull || got.dflt != want.dflt {
			t.Errorf("bg_readings.%s = %+v, want type=TEXT notNull=%d dflt=%+v", want.name, got, want.notNull, want.dflt)
		}
	}

	if !sqliteIndexExists(t, db, "idx_bg_readings_provider_external_id") {
		t.Errorf("missing partial unique index idx_bg_readings_provider_external_id")
	}

	insCols := inspectTableColumns(t, db, "insulin_doses")
	for _, colName := range []string{"formulation", "delivery_mode"} {
		got, ok := insCols[colName]
		if !ok {
			t.Errorf("insulin_doses missing column %q", colName)
			continue
		}
		wantDflt := sql.NullString{String: "''", Valid: true}
		if got.colType != "TEXT" || got.notNull != 1 || got.dflt != wantDflt {
			t.Errorf("insulin_doses.%s = %+v, want type=TEXT notNull=1 dflt=%+v", colName, got, wantDflt)
		}
	}
}

func assertProviderColumnsOnDeviceChanges(t *testing.T, db *sql.DB) {
	t.Helper()
	sensorCols := inspectTableColumns(t, db, "sensor_changes")
	if got, ok := sensorCols["provider"]; !ok {
		t.Errorf("sensor_changes missing column provider")
	} else if got.colType != "TEXT" || got.notNull != 0 || got.dflt.Valid {
		t.Errorf("sensor_changes.provider = %+v, want nullable TEXT without default", got)
	}

	siteCols := inspectTableColumns(t, db, "site_changes")
	if got, ok := siteCols["site_kind"]; !ok {
		t.Errorf("site_changes missing column site_kind")
	} else if got.colType != "TEXT" || got.notNull != 0 || got.dflt.Valid {
		t.Errorf("site_changes.site_kind = %+v, want nullable TEXT without default", got)
	}
}

func TestApplyProviderColumnsNilAndFreshDB(t *testing.T) {
	if err := ApplyProviderColumns(nil); err == nil {
		t.Fatal("ApplyProviderColumns(nil) = nil, want error")
	}

	db := openTestDB(t)
	if err := ApplyProviderColumns(db); err != nil {
		t.Fatalf("ApplyProviderColumns on fresh empty db #1: %v", err)
	}
	if err := ApplyProviderColumns(db); err != nil {
		t.Fatalf("ApplyProviderColumns on fresh empty db #2 (idempotent): %v", err)
	}
	if sqliteIndexExists(t, db, "idx_bg_readings_provider_external_id") {
		t.Errorf("index should not exist when bg_readings table does not exist")
	}
}

func TestApplyProviderColumnsLegacyDBPreservesRowsAndIndex(t *testing.T) {
	db := openTestDB(t)

	// Legacy schema predating source/provider/external_id/formulation/delivery_mode/provider/site_kind.
	if _, err := db.Exec(`
		CREATE TABLE bg_readings (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			value_mgdl REAL NOT NULL,
			trend TEXT
		);
		CREATE TABLE insulin_doses (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			units REAL NOT NULL,
			type TEXT NOT NULL
		);
		CREATE TABLE sensor_changes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			location TEXT NOT NULL DEFAULT '',
			notes TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE site_changes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			location TEXT NOT NULL DEFAULT '',
			notes TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO bg_readings (timestamp, value_mgdl, trend) VALUES
			('2026-12-01 08:00:00', 112.0, 'Flat'),
			('2026-12-01 08:05:00', 115.0, 'Flat');
		INSERT INTO insulin_doses (timestamp, units, type) VALUES ('2026-12-01 08:10:00', 4.5, 'rapid');
		INSERT INTO sensor_changes (timestamp, location, notes) VALUES ('2026-12-01 06:00:00', 'Left Arm', 'Fresh sensor');
		INSERT INTO site_changes (timestamp, location, notes) VALUES ('2026-12-01 07:00:00', 'Abdomen', 'Fresh pod');
	`); err != nil {
		t.Fatalf("seed legacy tables: %v", err)
	}

	if err := ApplyProviderColumns(db); err != nil {
		t.Fatalf("ApplyProviderColumns #1: %v", err)
	}
	if err := ApplyProviderColumns(db); err != nil {
		t.Fatalf("ApplyProviderColumns #2 (idempotent): %v", err)
	}

	assertProviderColumnsOnBGAndInsulin(t, db)
	assertProviderColumnsOnDeviceChanges(t, db)

	// Verify existing rows read back unchanged with expected defaults/NULLs.
	var bgVal float64
	var bgTrend, bgSource, bgProvider string
	var bgExtID sql.NullString
	if err := db.QueryRow(`SELECT value_mgdl, trend, source, provider, external_id FROM bg_readings WHERE timestamp = '2026-12-01 08:00:00'`).
		Scan(&bgVal, &bgTrend, &bgSource, &bgProvider, &bgExtID); err != nil {
		t.Fatalf("read legacy bg_readings row: %v", err)
	}
	if bgVal != 112.0 || bgTrend != "Flat" || bgSource != "cgm" || bgProvider != "" || bgExtID.Valid {
		t.Errorf("legacy bg_readings row = (%v, %q, %q, %q, %+v), want (112, Flat, cgm, '', NULL)", bgVal, bgTrend, bgSource, bgProvider, bgExtID)
	}

	var units float64
	var insType, formulation, deliveryMode string
	if err := db.QueryRow(`SELECT units, type, formulation, delivery_mode FROM insulin_doses`).
		Scan(&units, &insType, &formulation, &deliveryMode); err != nil {
		t.Fatalf("read legacy insulin_doses row: %v", err)
	}
	if units != 4.5 || insType != "rapid" || formulation != "" || deliveryMode != "" {
		t.Errorf("legacy insulin_doses row = (%v, %q, %q, %q), want (4.5, rapid, '', '')", units, insType, formulation, deliveryMode)
	}

	var sensorLoc string
	var sensorProvider sql.NullString
	if err := db.QueryRow(`SELECT location, provider FROM sensor_changes`).Scan(&sensorLoc, &sensorProvider); err != nil {
		t.Fatalf("read legacy sensor_changes row: %v", err)
	}
	if sensorLoc != "Left Arm" || sensorProvider.Valid {
		t.Errorf("legacy sensor_changes row = (%q, %+v), want ('Left Arm', NULL)", sensorLoc, sensorProvider)
	}

	var siteLoc string
	var siteKind sql.NullString
	if err := db.QueryRow(`SELECT location, site_kind FROM site_changes`).Scan(&siteLoc, &siteKind); err != nil {
		t.Fatalf("read legacy site_changes row: %v", err)
	}
	if siteLoc != "Abdomen" || siteKind.Valid {
		t.Errorf("legacy site_changes row = (%q, %+v), want ('Abdomen', NULL)", siteLoc, siteKind)
	}

	// Verify partial unique index semantics on (provider, external_id) WHERE external_id IS NOT NULL.
	// 1. Multiple NULL external_ids for the same provider must succeed.
	if _, err := db.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, provider, external_id) VALUES ('2026-12-01 08:15:00', 118.0, 'dexcom', NULL)`); err != nil {
		t.Fatalf("insert first NULL external_id: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, provider, external_id) VALUES ('2026-12-01 08:20:00', 119.0, 'dexcom', NULL)`); err != nil {
		t.Fatalf("insert second NULL external_id for same provider: %v", err)
	}
	// 2. Non-null (provider, external_id) inserts once, rejects duplicate, allows same external_id under another provider.
	if _, err := db.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, provider, external_id) VALUES ('2026-12-01 08:25:00', 120.0, 'dexcom', 'ext-1')`); err != nil {
		t.Fatalf("insert first non-null external_id: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, provider, external_id) VALUES ('2026-12-01 08:30:00', 121.0, 'dexcom', 'ext-1')`); err == nil {
		t.Errorf("expected unique constraint failure for duplicate (dexcom, ext-1), got nil")
	}
	if _, err := db.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, provider, external_id) VALUES ('2026-12-01 08:35:00', 122.0, 'nightscout', 'ext-1')`); err != nil {
		t.Fatalf("insert same external_id for distinct provider nightscout: %v", err)
	}
}

func TestApplyProviderColumnsCollectorFirstDB(t *testing.T) {
	db := openTestDB(t)

	// Collector initializes first: bg_readings has NO source column; sensor_changes and site_changes do NOT exist yet.
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS bg_readings (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			value_mgdl REAL NOT NULL,
			trend TEXT
		);
		CREATE TABLE IF NOT EXISTS insulin_doses (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			units REAL NOT NULL,
			type TEXT NOT NULL,
			UNIQUE(timestamp, type)
		);
		INSERT INTO bg_readings (timestamp, value_mgdl, trend) VALUES ('2026-12-02 10:00:00', 130.0, 'FortyFiveUp');
		INSERT INTO insulin_doses (timestamp, units, type) VALUES ('2026-12-02 10:05:00', 3.0, 'deliveredBolus');
	`); err != nil {
		t.Fatalf("seed collector-first tables: %v", err)
	}

	if err := ApplyProviderColumns(db); err != nil {
		t.Fatalf("ApplyProviderColumns collector-first #1: %v", err)
	}
	if err := ApplyProviderColumns(db); err != nil {
		t.Fatalf("ApplyProviderColumns collector-first #2: %v", err)
	}

	assertProviderColumnsOnBGAndInsulin(t, db)
	for _, missing := range []string{"sensor_changes", "site_changes"} {
		exists, err := sqliteTableExists(db, missing)
		if err != nil || exists {
			t.Errorf("table %s exists = (%v, %v), want (false, nil) on collector-first DB", missing, exists, err)
		}
	}

	// Core subsequently starts against the same DB, creates sensor_changes and site_changes, and runs ApplyProviderColumns.
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS bg_readings (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			value_mgdl REAL NOT NULL,
			trend TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT 'cgm'
		);
		CREATE TABLE IF NOT EXISTS site_changes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			location TEXT NOT NULL DEFAULT '',
			notes TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE IF NOT EXISTS sensor_changes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			location TEXT NOT NULL DEFAULT '',
			notes TEXT NOT NULL DEFAULT ''
		);
	`); err != nil {
		t.Fatalf("core follow-up DDL: %v", err)
	}

	if err := ApplyProviderColumns(db); err != nil {
		t.Fatalf("ApplyProviderColumns after core join #1: %v", err)
	}
	if err := ApplyProviderColumns(db); err != nil {
		t.Fatalf("ApplyProviderColumns after core join #2: %v", err)
	}

	assertProviderColumnsOnBGAndInsulin(t, db)
	assertProviderColumnsOnDeviceChanges(t, db)

	var bgVal float64
	var bgSrc string
	if err := db.QueryRow(`SELECT value_mgdl, source FROM bg_readings WHERE timestamp = '2026-12-02 10:00:00'`).Scan(&bgVal, &bgSrc); err != nil {
		t.Fatalf("read collector-first bg row: %v", err)
	}
	if bgVal != 130.0 || bgSrc != "cgm" {
		t.Errorf("collector-first bg row = (%v, %q), want (130, cgm)", bgVal, bgSrc)
	}
}

func TestApplyProviderColumnsCoreFirstDB(t *testing.T) {
	db := openTestDB(t)

	// Core initializes first: bg_readings already has source; insulin_doses has duration_min/decision_id; sensor_changes and site_changes exist.
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS bg_readings (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			value_mgdl REAL NOT NULL,
			trend TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT 'cgm'
		);
		CREATE TABLE IF NOT EXISTS insulin_doses (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			units REAL NOT NULL DEFAULT 0,
			type TEXT NOT NULL DEFAULT 'rapid',
			duration_min INTEGER NOT NULL DEFAULT 0,
			decision_id INTEGER
		);
		CREATE TABLE IF NOT EXISTS site_changes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			location TEXT NOT NULL DEFAULT '',
			notes TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE IF NOT EXISTS sensor_changes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			location TEXT NOT NULL DEFAULT '',
			notes TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO bg_readings (timestamp, value_mgdl, trend, source) VALUES ('2026-12-03 09:00:00', 142.0, 'Manual', 'fingerstick');
		INSERT INTO insulin_doses (timestamp, units, type, duration_min) VALUES ('2026-12-03 09:05:00', 6.0, 'rapid', 120);
		INSERT INTO site_changes (timestamp, location, notes) VALUES ('2026-12-03 08:00:00', 'Thigh', 'Changed');
		INSERT INTO sensor_changes (timestamp, location, notes) VALUES ('2026-12-03 08:30:00', 'Right Arm', 'New');
	`); err != nil {
		t.Fatalf("seed core-first tables: %v", err)
	}

	if err := ApplyProviderColumns(db); err != nil {
		t.Fatalf("ApplyProviderColumns core-first #1: %v", err)
	}
	if err := ApplyProviderColumns(db); err != nil {
		t.Fatalf("ApplyProviderColumns core-first #2: %v", err)
	}

	assertProviderColumnsOnBGAndInsulin(t, db)
	assertProviderColumnsOnDeviceChanges(t, db)

	// Collector subsequently starts against the same DB and runs ApplyProviderColumns.
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS bg_readings (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			value_mgdl REAL NOT NULL,
			trend TEXT
		);
		CREATE TABLE IF NOT EXISTS insulin_doses (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			units REAL NOT NULL,
			type TEXT NOT NULL,
			UNIQUE(timestamp, type)
		);
	`); err != nil {
		t.Fatalf("collector follow-up DDL: %v", err)
	}

	if err := ApplyProviderColumns(db); err != nil {
		t.Fatalf("ApplyProviderColumns after collector join #1: %v", err)
	}
	if err := ApplyProviderColumns(db); err != nil {
		t.Fatalf("ApplyProviderColumns after collector join #2: %v", err)
	}

	assertProviderColumnsOnBGAndInsulin(t, db)
	assertProviderColumnsOnDeviceChanges(t, db)

	// Verify pre-existing fingerstick source and extended bolus duration survived untouched.
	var bgVal float64
	var bgSrc, bgProvider string
	if err := db.QueryRow(`SELECT value_mgdl, source, provider FROM bg_readings WHERE timestamp = '2026-12-03 09:00:00'`).Scan(&bgVal, &bgSrc, &bgProvider); err != nil {
		t.Fatalf("read core-first bg row: %v", err)
	}
	if bgVal != 142.0 || bgSrc != "fingerstick" || bgProvider != "" {
		t.Errorf("core-first bg row = (%v, %q, %q), want (142, fingerstick, '')", bgVal, bgSrc, bgProvider)
	}

	var units float64
	var dur int
	var form, mode string
	if err := db.QueryRow(`SELECT units, duration_min, formulation, delivery_mode FROM insulin_doses WHERE timestamp = '2026-12-03 09:05:00'`).
		Scan(&units, &dur, &form, &mode); err != nil {
		t.Fatalf("read core-first insulin row: %v", err)
	}
	if units != 6.0 || dur != 120 || form != "" || mode != "" {
		t.Errorf("core-first insulin row = (%v, %d, %q, %q), want (6, 120, '', '')", units, dur, form, mode)
	}
}

func TestEnsureMealSourceConfidenceColumnIdempotentAndDefaults(t *testing.T) {
	db := openTestDB(t)

	// Missing meals table is a no-op.
	if err := EnsureMealSourceConfidenceColumn(db); err != nil {
		t.Fatalf("EnsureMealSourceConfidenceColumn on empty db: %v", err)
	}

	if _, err := db.Exec(`
		CREATE TABLE meals (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			carbs_g REAL NOT NULL DEFAULT 0
		);
		INSERT INTO meals (timestamp, name, carbs_g) VALUES ('2026-12-05 12:00:00', 'Weighed Oats', 45);
	`); err != nil {
		t.Fatalf("seed legacy meals: %v", err)
	}

	if err := EnsureMealSourceConfidenceColumn(db); err != nil {
		t.Fatalf("EnsureMealSourceConfidenceColumn #1: %v", err)
	}
	if err := EnsureMealSourceConfidenceColumn(db); err != nil {
		t.Fatalf("EnsureMealSourceConfidenceColumn #2: %v", err)
	}

	var srcConf string
	if err := db.QueryRow(`SELECT source_confidence FROM meals WHERE name = 'Weighed Oats'`).Scan(&srcConf); err != nil {
		t.Fatalf("query meals.source_confidence: %v", err)
	}
	if srcConf != MealSourceVerifiedWeighed {
		t.Errorf("legacy meal source_confidence = %q, want %q", srcConf, MealSourceVerifiedWeighed)
	}

	if !IsValidMealSourceConfidence("") || !IsValidMealSourceConfidence("verified_weighed") ||
		!IsValidMealSourceConfidence("chain_menu_api") || !IsValidMealSourceConfidence("AI_ESTIMATE") {
		t.Errorf("expected valid source_confidence values to pass validation")
	}
	if IsValidMealSourceConfidence("guessed") {
		t.Errorf("expected unknown source_confidence to fail validation")
	}
	if got := NormalizeMealSourceConfidence(" AI_Estimate "); got != MealSourceAIEstimate {
		t.Errorf("NormalizeMealSourceConfidence = %q, want %q", got, MealSourceAIEstimate)
	}
	if got := NormalizeMealSourceConfidence(""); got != MealSourceVerifiedWeighed {
		t.Errorf("NormalizeMealSourceConfidence(\"\") = %q, want %q", got, MealSourceVerifiedWeighed)
	}
}
