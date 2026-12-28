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

	// Omnipod 5 Automated Mode state intervals & daily insulin totals from Glooko
	// (additive, idempotent; matches services/core/history.go).
	_, _ = db.Exec(`CREATE TABLE IF NOT EXISTS op5_basal_states (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		start_ts DATETIME NOT NULL,
		end_ts DATETIME NOT NULL,
		state TEXT NOT NULL CHECK (state IN ('automated', 'automated_max', 'automated_suspend', 'limited', 'manual')),
		source TEXT NOT NULL DEFAULT 'glooko',
		UNIQUE(start_ts, end_ts, state)
	)`)
	_, _ = db.Exec(`CREATE INDEX IF NOT EXISTS idx_op5_basal_states_range ON op5_basal_states(start_ts, end_ts)`)
	_, _ = db.Exec(`CREATE TABLE IF NOT EXISTS glooko_daily_insulin (
		day_date TEXT PRIMARY KEY,
		basal_units REAL NOT NULL DEFAULT 0,
		bolus_units REAL NOT NULL DEFAULT 0,
		total_units REAL NOT NULL DEFAULT 0,
		auto_mode_pct REAL NOT NULL DEFAULT 0,
		manual_mode_pct REAL NOT NULL DEFAULT 0,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`)
	_, _ = db.Exec(`CREATE TABLE IF NOT EXISTS daily_resting_heart_rate (
		date_local TEXT PRIMARY KEY,
		resting_hr_bpm REAL NOT NULL,
		data_source TEXT NOT NULL DEFAULT '',
		updated_at_utc TEXT NOT NULL
	)`)

	// Anthropometric profile & weight measurements + Tier 2 calibration metadata
	// (additive, idempotent; matches services/core/history.go).
	_, _ = db.Exec(`CREATE TABLE IF NOT EXISTS patient_anthropometrics (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		height_cm REAL,
		sex TEXT,
		default_body_fat_pct REAL,
		updated_at_utc TEXT NOT NULL
	)`)
	_, _ = db.Exec(`CREATE TABLE IF NOT EXISTS weight_measurements (
		timestamp TEXT PRIMARY KEY,
		weight_kg REAL NOT NULL,
		body_fat_pct REAL,
		source TEXT NOT NULL DEFAULT 'manual',
		created_at_utc TEXT NOT NULL
	)`)
	_, _ = db.Exec(`ALTER TABLE patient_parameters ADD COLUMN calibration_tier TEXT NOT NULL DEFAULT 'tier1_metabolic'`)
	_, _ = db.Exec(`ALTER TABLE patient_parameters ADD COLUMN was_promoted INTEGER NOT NULL DEFAULT 0`)
	_, _ = db.Exec(`ALTER TABLE patient_parameters ADD COLUMN calibration_weight_kg REAL NOT NULL DEFAULT 0.0`)

	return db
}
