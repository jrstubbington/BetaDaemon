package main

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestConfigureDBAppliesProviderColumnsAndPreservesExistingRows(t *testing.T) {
	testDBPath := filepath.Join(t.TempDir(), "core_provider_schema.db")

	conn, err := sql.Open("sqlite3", testDBPath)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)

	// Seed a legacy DB without provider/delivery/device-metadata columns.
	if _, err := conn.Exec(`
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
		CREATE TABLE site_changes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			location TEXT NOT NULL DEFAULT '',
			notes TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE sensor_changes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			location TEXT NOT NULL DEFAULT '',
			notes TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO bg_readings (timestamp, value_mgdl, trend) VALUES ('2026-12-01 08:00:00', 124.0, 'Flat');
		INSERT INTO insulin_doses (timestamp, units, type) VALUES ('2026-12-01 08:05:00', 4.8, 'rapid');
		INSERT INTO site_changes (timestamp, location, notes) VALUES ('2026-12-01 07:00:00', 'Abdomen', 'Pod');
		INSERT INTO sensor_changes (timestamp, location, notes) VALUES ('2026-12-01 06:00:00', 'Left Arm', 'G7');
	`); err != nil {
		t.Fatalf("seed legacy core tables: %v", err)
	}

	// Run production core startup init twice to confirm idempotency.
	configureDB(conn)
	configureDB(conn)

	var bgVal float64
	var bgTrend, bgSource, bgProvider string
	var bgExtID sql.NullString
	if err := conn.QueryRow(`SELECT value_mgdl, trend, source, provider, external_id FROM bg_readings WHERE timestamp = '2026-12-01 08:00:00'`).
		Scan(&bgVal, &bgTrend, &bgSource, &bgProvider, &bgExtID); err != nil {
		t.Fatalf("query migrated bg_readings row: %v", err)
	}
	if bgVal != 124.0 || bgTrend != "Flat" || bgSource != "cgm" || bgProvider != "" || bgExtID.Valid {
		t.Errorf("bg_readings row = (%v, %q, %q, %q, %+v), want (124, Flat, cgm, '', NULL)", bgVal, bgTrend, bgSource, bgProvider, bgExtID)
	}

	var units float64
	var insType, formulation, deliveryMode string
	if err := conn.QueryRow(`SELECT units, type, formulation, delivery_mode FROM insulin_doses WHERE timestamp = '2026-12-01 08:05:00'`).
		Scan(&units, &insType, &formulation, &deliveryMode); err != nil {
		t.Fatalf("query migrated insulin_doses row: %v", err)
	}
	if units != 4.8 || insType != "rapid" || formulation != "" || deliveryMode != "" {
		t.Errorf("insulin_doses row = (%v, %q, %q, %q), want (4.8, rapid, '', '')", units, insType, formulation, deliveryMode)
	}

	var siteLoc, siteNotes string
	var siteKind sql.NullString
	if err := conn.QueryRow(`SELECT location, notes, site_kind FROM site_changes WHERE timestamp = '2026-12-01 07:00:00'`).
		Scan(&siteLoc, &siteNotes, &siteKind); err != nil {
		t.Fatalf("query migrated site_changes row: %v", err)
	}
	if siteLoc != "Abdomen" || siteNotes != "Pod" || siteKind.Valid {
		t.Errorf("site_changes row = (%q, %q, %+v), want ('Abdomen', 'Pod', NULL)", siteLoc, siteNotes, siteKind)
	}

	var sensorLoc, sensorNotes string
	var sensorProvider sql.NullString
	if err := conn.QueryRow(`SELECT location, notes, provider FROM sensor_changes WHERE timestamp = '2026-12-01 06:00:00'`).
		Scan(&sensorLoc, &sensorNotes, &sensorProvider); err != nil {
		t.Fatalf("query migrated sensor_changes row: %v", err)
	}
	if sensorLoc != "Left Arm" || sensorNotes != "G7" || sensorProvider.Valid {
		t.Errorf("sensor_changes row = (%q, %q, %+v), want ('Left Arm', 'G7', NULL)", sensorLoc, sensorNotes, sensorProvider)
	}

	var idxCount int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_bg_readings_provider_external_id'`).Scan(&idxCount); err != nil {
		t.Fatalf("check partial unique index: %v", err)
	}
	if idxCount != 1 {
		t.Errorf("idx_bg_readings_provider_external_id count = %d, want 1", idxCount)
	}
}
