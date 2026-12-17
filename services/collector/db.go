package main

import (
	"database/sql"
	"log"

	"betadaemon/pkg/dbschema"
	_ "github.com/mattn/go-sqlite3"
)

func InitDB(filepath string) *sql.DB {
	db, err := sql.Open("sqlite3", filepath)
	if err != nil {
		log.Fatalf("Failed to open database: %v", err)
	}

	// Enable Write-Ahead Logging (WAL) mode for multi-process safety and concurrency
	_, err = db.Exec("PRAGMA journal_mode=WAL;")
	if err != nil {
		log.Printf("Failed to enable WAL mode: %v", err)
	}

	createTablesSQL := `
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

	CREATE TABLE IF NOT EXISTS basal_rates (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		rate_u_hr REAL NOT NULL
	);

	CREATE TABLE IF NOT EXISTS meals (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		name TEXT NOT NULL DEFAULT '',
		carbs_g REAL NOT NULL,
		fat_g REAL NOT NULL,
		protein_g REAL NOT NULL,
		sugar_g REAL NOT NULL,
		caffeine_mg REAL NOT NULL DEFAULT 0.0,
		alcohol_grams REAL NOT NULL DEFAULT 0.0,
		source_confidence TEXT NOT NULL DEFAULT 'verified_weighed'
	);

	CREATE TABLE IF NOT EXISTS foods (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL UNIQUE,
		category TEXT NOT NULL DEFAULT 'Uncategorized',
		serving_desc TEXT NOT NULL,
		carbs_g REAL NOT NULL,
		fat_g REAL NOT NULL,
		protein_g REAL NOT NULL,
		sugar_g REAL NOT NULL,
		caffeine_mg REAL NOT NULL DEFAULT 0.0,
		alcohol_grams REAL NOT NULL DEFAULT 0.0,
		source_confidence TEXT NOT NULL DEFAULT 'verified_weighed'
	);

	CREATE TABLE IF NOT EXISTS activity_data (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		steps INTEGER NOT NULL DEFAULT 0,
		heart_rate_bpm REAL,
		UNIQUE(timestamp)
	);

	CREATE TABLE IF NOT EXISTS patient_parameters (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		created_at DATETIME NOT NULL,
		is_champion BOOLEAN NOT NULL DEFAULT 0,
		p_is REAL NOT NULL DEFAULT 1.0,
		p_ger REAL NOT NULL DEFAULT 1.0,
		p_egp REAL NOT NULL DEFAULT 1.0,
		eval_rmse REAL NOT NULL DEFAULT 0.0
	);

	CREATE TABLE IF NOT EXISTS oauth_tokens (
		provider TEXT PRIMARY KEY,
		access_token TEXT NOT NULL,
		refresh_token TEXT NOT NULL,
		token_type TEXT NOT NULL DEFAULT 'Bearer',
		expiry DATETIME NOT NULL
	);
	`

	_, err = db.Exec(createTablesSQL)
	if err != nil {
		log.Fatalf("Failed to create tables: %v", err)
	}

	_, _ = db.Exec(`ALTER TABLE meals ADD COLUMN caffeine_mg REAL NOT NULL DEFAULT 0.0`)
	_, _ = db.Exec(`ALTER TABLE foods ADD COLUMN caffeine_mg REAL NOT NULL DEFAULT 0.0`)
	if err := dbschema.EnsureAlcoholColumns(db); err != nil {
		log.Printf("Failed to ensure alcohol_grams columns: %v", err)
	}
	if err := dbschema.EnsureMealSourceConfidenceColumn(db); err != nil {
		log.Printf("Failed to ensure meals.source_confidence column: %v", err)
	}
	if err := dbschema.ApplyProviderColumns(db); err != nil {
		log.Printf("Failed to apply provider schema columns: %v", err)
	}

	// Track A: additive, versioned, reversible basal telemetry schema.
	// Failure is fatal: the collector must not ingest into an uninitialized
	// Track A schema, and an ignored migration error must never become healthy sync.
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		log.Fatalf("[TrackA] basal telemetry schema migration failed: %v", err)
	}

	// Sleep + daily-context telemetry: additive schema (sleep_context_001).
	// Failure is logged, NOT fatal — existing HR/steps/clinical collection
	// must keep running; only the new sleep/context feature stays unavailable
	// until the migration succeeds (design doc §4.2).
	if err := dbschema.ApplySleepContextTelemetrySchema(db); err != nil {
		log.Printf("[SleepContext] sleep/context telemetry schema migration failed (sleep collection unavailable): %v", err)
	}

	return db
}
