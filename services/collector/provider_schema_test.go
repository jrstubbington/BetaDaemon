package main

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestInitDBAppliesProviderColumnsAndPreservesExistingRows(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "collector_provider_schema.db")

	// Seed a legacy collector DB without provider/source columns.
	seedDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open seed db: %v", err)
	}
	if _, err := seedDB.Exec(`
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
			type TEXT NOT NULL,
			UNIQUE(timestamp, type)
		);
		INSERT INTO bg_readings (timestamp, value_mgdl, trend) VALUES ('2026-12-01 08:00:00', 118.0, 'Flat');
		INSERT INTO insulin_doses (timestamp, units, type) VALUES ('2026-12-01 08:05:00', 5.2, 'deliveredBolus');
	`); err != nil {
		seedDB.Close()
		t.Fatalf("seed legacy collector tables: %v", err)
	}
	seedDB.Close()

	// Run production collector startup init.
	conn := InitDB(dbPath)
	defer conn.Close()

	var bgVal float64
	var bgTrend, bgSource, bgProvider string
	var bgExtID sql.NullString
	if err := conn.QueryRow(`SELECT value_mgdl, trend, source, provider, external_id FROM bg_readings WHERE timestamp = '2026-12-01 08:00:00'`).
		Scan(&bgVal, &bgTrend, &bgSource, &bgProvider, &bgExtID); err != nil {
		t.Fatalf("query migrated bg_readings row: %v", err)
	}
	if bgVal != 118.0 || bgTrend != "Flat" || bgSource != "cgm" || bgProvider != "" || bgExtID.Valid {
		t.Errorf("bg_readings row = (%v, %q, %q, %q, %+v), want (118, Flat, cgm, '', NULL)", bgVal, bgTrend, bgSource, bgProvider, bgExtID)
	}

	var units float64
	var insType, formulation, deliveryMode string
	if err := conn.QueryRow(`SELECT units, type, formulation, delivery_mode FROM insulin_doses WHERE timestamp = '2026-12-01 08:05:00'`).
		Scan(&units, &insType, &formulation, &deliveryMode); err != nil {
		t.Fatalf("query migrated insulin_doses row: %v", err)
	}
	if units != 5.2 || insType != "deliveredBolus" || formulation != "" || deliveryMode != "" {
		t.Errorf("insulin_doses row = (%v, %q, %q, %q), want (5.2, deliveredBolus, '', '')", units, insType, formulation, deliveryMode)
	}

	var idxCount int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_bg_readings_provider_external_id'`).Scan(&idxCount); err != nil {
		t.Fatalf("check partial unique index: %v", err)
	}
	if idxCount != 1 {
		t.Errorf("idx_bg_readings_provider_external_id count = %d, want 1", idxCount)
	}
}
