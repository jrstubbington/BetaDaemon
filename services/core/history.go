package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"betadaemon/core/foodlib"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/pkg/dbschema"
	"betadaemon/pkg/delivery"

	_ "github.com/mattn/go-sqlite3"
)

var (
	db     *sql.DB
	dbMu   sync.Mutex
	dbPath string
)

func init() {
	dbPath = dbschema.GetDBPath()
}

func InitDB() {
	var err error
	db, err = sql.Open("sqlite3", dbPath)
	if err != nil {
		log.Printf("Failed to open database: %v. Running without real history.", err)
		db = nil
		return
	}

	configureDB(db)
	if _, err := foodlib.SeedBarDrinkPresets(db); err != nil {
		log.Printf("Failed to seed bar drink presets: %v", err)
	}

	// Start periodic health check
	go dbHealthLoop()
}

// configureDB applies standard PRAGMA settings to a fresh connection.
func configureDB(conn *sql.DB) {
	// Enable Write-Ahead Logging (WAL) mode for multi-process safety and concurrency
	_, err := conn.Exec("PRAGMA journal_mode=WAL;")
	if err != nil {
		log.Printf("Failed to enable WAL mode: %v", err)
	}

	// Wait up to 5s for the database lock instead of failing immediately
	_, err = conn.Exec("PRAGMA busy_timeout=5000;")
	if err != nil {
		log.Printf("Failed to set busy_timeout: %v", err)
	}

	// Ensure the bg_readings table exists and supports source ('cgm' vs 'fingerstick')
	_, err = conn.Exec(`CREATE TABLE IF NOT EXISTS bg_readings (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		value_mgdl REAL NOT NULL,
		trend TEXT NOT NULL DEFAULT '',
		source TEXT NOT NULL DEFAULT 'cgm'
	)`)
	if err != nil {
		log.Printf("Failed to initialize bg_readings table: %v", err)
	}
	_, _ = conn.Exec(`ALTER TABLE bg_readings ADD COLUMN source TEXT NOT NULL DEFAULT 'cgm'`)

	// Ensure core input tables exist on fresh DBs (e.g. unit tests)
	_, _ = conn.Exec(`CREATE TABLE IF NOT EXISTS meals (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		carbs_g REAL NOT NULL DEFAULT 0,
		fat_g REAL NOT NULL DEFAULT 0,
		protein_g REAL NOT NULL DEFAULT 0,
		sugar_g REAL NOT NULL DEFAULT 0,
		name TEXT NOT NULL DEFAULT '',
		fiber_g REAL NOT NULL DEFAULT 0,
		glycemic_index INTEGER NOT NULL DEFAULT 0,
		caffeine_mg REAL NOT NULL DEFAULT 0.0,
		alcohol_grams REAL NOT NULL DEFAULT 0.0,
		source_confidence TEXT NOT NULL DEFAULT 'verified_weighed'
	)`)
	_, _ = conn.Exec(`CREATE TABLE IF NOT EXISTS insulin_doses (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		units REAL NOT NULL DEFAULT 0,
		type TEXT NOT NULL DEFAULT 'rapid',
		duration_min INTEGER NOT NULL DEFAULT 0,
		decision_id INTEGER
	)`)
	_, _ = conn.Exec(`ALTER TABLE insulin_doses ADD COLUMN duration_min INTEGER NOT NULL DEFAULT 0`)
	_, _ = conn.Exec(`ALTER TABLE insulin_doses ADD COLUMN decision_id INTEGER`)
	_, _ = conn.Exec(`CREATE TABLE IF NOT EXISTS basal_rates (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		rate_u_hr REAL NOT NULL DEFAULT 1.0
	)`)
	_, _ = conn.Exec(`CREATE TABLE IF NOT EXISTS activity_data (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		steps INTEGER NOT NULL DEFAULT 0,
		heart_rate_bpm REAL
	)`)

	// Ensure the predictions table exists
	_, err = conn.Exec(`CREATE TABLE IF NOT EXISTS predictions (
		id INTEGER PRIMARY KEY AUTOINCREMENT, 
		created_at DATETIME NOT NULL, 
		curve_json TEXT NOT NULL
	)`)
	if err != nil {
		log.Printf("Failed to initialize predictions table: %v", err)
	}

	// Ensure the foods table, additive scanner columns, barcode index, and OFF cache exist
	if err := foodlib.EnsureSchema(conn); err != nil {
		log.Printf("Failed to initialize foodlib schema: %v", err)
	}

	// Add migration for "name" column in meals if it doesn't exist
	_, err = conn.Exec(`ALTER TABLE meals ADD COLUMN name TEXT NOT NULL DEFAULT ''`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	// Add migration for "fiber_g" column in meals if it doesn't exist
	_, err = conn.Exec(`ALTER TABLE meals ADD COLUMN fiber_g REAL NOT NULL DEFAULT 0.0`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	// Add migration for "glycemic_index" column in meals if it doesn't exist
	_, err = conn.Exec(`ALTER TABLE meals ADD COLUMN glycemic_index INTEGER NOT NULL DEFAULT 0`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}
	_, _ = conn.Exec(`ALTER TABLE meals ADD COLUMN caffeine_mg REAL NOT NULL DEFAULT 0.0`)
	if err := dbschema.EnsureAlcoholColumns(conn); err != nil {
		log.Printf("Failed to ensure alcohol_grams columns: %v", err)
	}
	if err := dbschema.EnsureMealSourceConfidenceColumn(conn); err != nil {
		log.Printf("Failed to ensure meals.source_confidence column: %v", err)
	}

	_, err = conn.Exec(`CREATE TABLE IF NOT EXISTS patient_parameters (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		created_at DATETIME NOT NULL,
		is_champion BOOLEAN NOT NULL DEFAULT 0,
		p_is REAL NOT NULL DEFAULT 1.0,
		p_ger REAL NOT NULL DEFAULT 1.0,
		p_egp REAL NOT NULL DEFAULT 1.0,
		p_ia REAL NOT NULL DEFAULT 1.0,
		p_meal REAL NOT NULL DEFAULT 1.0,
		eval_rmse REAL NOT NULL DEFAULT 0.0
	)`)
	if err != nil {
		log.Printf("Failed to initialize patient_parameters table: %v", err)
	}

	// Add migration for "p_decay" column in patient_parameters if it doesn't exist
	_, err = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_decay REAL NOT NULL DEFAULT 0.0`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	// Add migration for "p_ia" column in patient_parameters if it doesn't exist
	_, err = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_ia REAL NOT NULL DEFAULT 1.0`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	// Add migration for "p_meal" column in patient_parameters if it doesn't exist
	_, err = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_meal REAL NOT NULL DEFAULT 1.0`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	// Add migration for "p_fat" column in patient_parameters if it doesn't exist
	_, err = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_fat REAL NOT NULL DEFAULT 1.0`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	// Add migration for "p_protein" column in patient_parameters if it doesn't exist
	_, err = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_protein REAL NOT NULL DEFAULT 1.0`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	// Add migration for "p_autobasal" column — Omnipod 5 auto-mode phantom insulin multiplier
	_, err = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_autobasal REAL NOT NULL DEFAULT 1.0`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	// Add migration for "p_vg" column — VG multiplier (Volume of Distribution of Glucose)
	_, err = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_vg REAL NOT NULL DEFAULT 1.0`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	// Add migration for glucagon counter-regulatory parameters (Stubbington extension)
	_, err = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_glucagon_sens REAL NOT NULL DEFAULT 0.01`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}
	_, err = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_glucagon_rate REAL NOT NULL DEFAULT 0.02`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}
	_, _ = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_kg4 REAL NOT NULL DEFAULT 0.02`)

	// Add migration for CGM Sensor Lag Time Constant
	_, err = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_tau_cgm REAL NOT NULL DEFAULT 1.0`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	// Add migration for Symp Gain
	_, err = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_symp_gain REAL NOT NULL DEFAULT 0.30`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	// Add migration for Km0 Multiplier
	_, err = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_km0 REAL NOT NULL DEFAULT 0.60`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	_, _ = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_ktr_mult REAL NOT NULL DEFAULT 1.0`)
	_, _ = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_renal_mult REAL NOT NULL DEFAULT 1.0`)
	_, _ = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_symp_withdraw REAL NOT NULL DEFAULT 0.0`)
	_, _ = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_symp_nhgu_inhib REAL NOT NULL DEFAULT 0.0`)
	_, _ = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_a_dawn REAL NOT NULL DEFAULT 0.20`)
	_, _ = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_a_fotf REAL NOT NULL DEFAULT 0.40`)
	_, _ = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_a_fotf_ir REAL NOT NULL DEFAULT 0.0`)
	_, _ = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN model_version TEXT NOT NULL DEFAULT 'legacy'`)
	_, _ = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN calibration_tier TEXT NOT NULL DEFAULT 'tier1_metabolic'`)
	_, _ = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN was_promoted INTEGER NOT NULL DEFAULT 0`)
	_, _ = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN calibration_weight_kg REAL NOT NULL DEFAULT 0.0`)
	applyMorningForcingDefaultsMigration(conn)

	// Additive anthropometric profile & weight history tables (Phase 2).
	_, _ = conn.Exec(`CREATE TABLE IF NOT EXISTS patient_anthropometrics (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		height_cm REAL,
		sex TEXT,
		default_body_fat_pct REAL,
		updated_at_utc TEXT NOT NULL
	)`)
	_, _ = conn.Exec(`CREATE TABLE IF NOT EXISTS weight_measurements (
		timestamp TEXT PRIMARY KEY,
		weight_kg REAL NOT NULL,
		body_fat_pct REAL,
		source TEXT NOT NULL DEFAULT 'manual',
		created_at_utc TEXT NOT NULL
	)`)

	// Recommendation logbook — tracks what the model suggested vs what the user did
	_, err = conn.Exec(`CREATE TABLE IF NOT EXISTS recommendation_log (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		created_at DATETIME NOT NULL,
		starting_bg REAL NOT NULL,
		model_name TEXT NOT NULL DEFAULT 'Stubbington-Padova',
		lstm_enabled BOOLEAN NOT NULL DEFAULT 0,
		meal_carbs_g REAL NOT NULL DEFAULT 0,
		meal_fat_g REAL NOT NULL DEFAULT 0,
		meal_protein_g REAL NOT NULL DEFAULT 0,
		recommended_immediate REAL NOT NULL DEFAULT 0,
		recommended_delayed REAL NOT NULL DEFAULT 0,
		recommended_delay_min INTEGER NOT NULL DEFAULT 0,
		recommended_prebolus_min INTEGER NOT NULL DEFAULT 0,
		recommended_extended REAL NOT NULL DEFAULT 0,
		recommended_extended_duration_min INTEGER NOT NULL DEFAULT 0,
		recommended_extended_start_min INTEGER NOT NULL DEFAULT 0,
		recommended_followup REAL NOT NULL DEFAULT 0,
		recommended_followup_min INTEGER NOT NULL DEFAULT 0,
		delivery_mode TEXT NOT NULL DEFAULT '',
		actual_dose REAL,
		user_notes TEXT,
		p_is REAL NOT NULL DEFAULT 1.0,
		p_ia REAL NOT NULL DEFAULT 1.0,
		p_abg REAL NOT NULL DEFAULT 1.0,
		outcome_2hr_bg REAL,
		outcome_notes TEXT,
		predicted_trajectory TEXT,
		user_action TEXT
	)`)
	if err != nil {
		log.Printf("Failed to create recommendation_log table: %v", err)
	}
	// Additive migrations for existing recommendation_log tables
	_, _ = conn.Exec(`ALTER TABLE recommendation_log ADD COLUMN predicted_trajectory TEXT`)
	_, _ = conn.Exec(`ALTER TABLE recommendation_log ADD COLUMN user_action TEXT`)
	_, _ = conn.Exec(`ALTER TABLE recommendation_log ADD COLUMN recommended_extended REAL NOT NULL DEFAULT 0`)
	_, _ = conn.Exec(`ALTER TABLE recommendation_log ADD COLUMN recommended_extended_duration_min INTEGER NOT NULL DEFAULT 0`)
	_, _ = conn.Exec(`ALTER TABLE recommendation_log ADD COLUMN recommended_extended_start_min INTEGER NOT NULL DEFAULT 0`)
	_, _ = conn.Exec(`ALTER TABLE recommendation_log ADD COLUMN recommended_followup REAL NOT NULL DEFAULT 0`)
	_, _ = conn.Exec(`ALTER TABLE recommendation_log ADD COLUMN recommended_followup_min INTEGER NOT NULL DEFAULT 0`)
	_, _ = conn.Exec(`ALTER TABLE recommendation_log ADD COLUMN delivery_mode TEXT NOT NULL DEFAULT ''`)

	// Medication doses table — tracks stimulant and other medication doses
	// that affect glucose metabolism via sympathetic drive, cortisol, etc.
	_, err = conn.Exec(`CREATE TABLE IF NOT EXISTS medication_doses (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		medication TEXT NOT NULL,
		dose_mg REAL NOT NULL,
		notes TEXT
	)`)
	if err != nil {
		log.Printf("Failed to create medication_doses table: %v", err)
	}

	// Pinned case studies — event-anchored evaluation windows
	_, err = conn.Exec(`CREATE TABLE IF NOT EXISTS case_studies (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		created_at TEXT NOT NULL,
		event_timestamp TEXT NOT NULL,
		event_type TEXT NOT NULL,
		label TEXT NOT NULL,
		starred INTEGER DEFAULT 0,
		notes TEXT DEFAULT '',
		carbs_g REAL DEFAULT 0,
		insulin_u REAL DEFAULT 0,
		starting_bg REAL DEFAULT 0
	)`)
	if err != nil {
		log.Printf("Failed to create case_studies table: %v", err)
	}
	_, _ = conn.Exec(`ALTER TABLE case_studies ADD COLUMN data_quality_override TEXT DEFAULT ''`)

	// User clinical settings — known ICR, correction factor, target BG from lived experience
	_, err = conn.Exec(`CREATE TABLE IF NOT EXISTS user_settings (
		key TEXT PRIMARY KEY,
		value REAL NOT NULL
	)`)
	if err != nil {
		log.Printf("Failed to create user_settings table: %v", err)
	}

	// Seed defaults if not already set
	for k, v := range map[string]float64{
		"icr":                 10.0,  // 1U per 10g carbs
		"cf":                  40.0,  // 1U per 40 mg/dL above target
		"target_bg":           110.0, // Target BG in mg/dL
		"max_auto_basal_rate": 6.0,   // Omnipod 5 SmartAdjust max basal ceiling (U/hr)
		"body_weight_kg":      81.87, // Patient body weight in kg (scales glucose distribution volume V_G)
	} {
		conn.Exec(`INSERT OR IGNORE INTO user_settings (key, value) VALUES (?, ?)`, k, v)
	}

	// Omnipod 5 Automated Mode state intervals & daily insulin totals from Glooko
	// (additive, idempotent; matches services/collector/db.go).
	_, _ = conn.Exec(`CREATE TABLE IF NOT EXISTS op5_basal_states (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		start_ts DATETIME NOT NULL,
		end_ts DATETIME NOT NULL,
		state TEXT NOT NULL CHECK (state IN ('automated', 'automated_max', 'automated_suspend', 'limited', 'manual')),
		source TEXT NOT NULL DEFAULT 'glooko',
		UNIQUE(start_ts, end_ts, state)
	)`)
	_, _ = conn.Exec(`CREATE INDEX IF NOT EXISTS idx_op5_basal_states_range ON op5_basal_states(start_ts, end_ts)`)
	_, _ = conn.Exec(`CREATE TABLE IF NOT EXISTS glooko_daily_insulin (
		day_date TEXT PRIMARY KEY,
		basal_units REAL NOT NULL DEFAULT 0,
		bolus_units REAL NOT NULL DEFAULT 0,
		total_units REAL NOT NULL DEFAULT 0,
		auto_mode_pct REAL NOT NULL DEFAULT 0,
		manual_mode_pct REAL NOT NULL DEFAULT 0,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`)
	_, _ = conn.Exec(`CREATE TABLE IF NOT EXISTS daily_resting_heart_rate (
		date_local TEXT PRIMARY KEY,
		resting_hr_bpm REAL NOT NULL,
		data_source TEXT NOT NULL DEFAULT '',
		updated_at_utc TEXT NOT NULL
	)`)

	// Ablation study results — stores per-config learned parameters and RMSE
	// for leave-one-out feature ablation studies (paper defense)
	_, err = conn.Exec(`CREATE TABLE IF NOT EXISTS ablation_results (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		created_at DATETIME NOT NULL,
		config_name TEXT NOT NULL,
		config_description TEXT NOT NULL DEFAULT '',
		ext_ref TEXT NOT NULL DEFAULT '',
		eval_rmse REAL NOT NULL DEFAULT 0.0,
		params_json TEXT NOT NULL DEFAULT '[]',
		divergence_json TEXT NOT NULL DEFAULT '{}',
		predictions_json TEXT NOT NULL DEFAULT '[]'
	)`)
	if err != nil {
		log.Printf("Failed to create ablation_results table: %v", err)
	}

	// Site Changes - tracks when the infusion site was changed and where
	_, err = conn.Exec(`CREATE TABLE IF NOT EXISTS site_changes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		location TEXT NOT NULL DEFAULT '',
		notes TEXT NOT NULL DEFAULT ''
	)`)
	if err != nil {
		log.Printf("Failed to create site_changes table: %v", err)
	}

	// Sensor Changes - tracks when the CGM sensor was changed
	_, err = conn.Exec(`CREATE TABLE IF NOT EXISTS sensor_changes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		location TEXT NOT NULL DEFAULT '',
		notes TEXT NOT NULL DEFAULT ''
	)`)
	if err != nil {
		log.Printf("Failed to create sensor_changes table: %v", err)
	}

	// Exclusion Windows - tracks site leaks, occlusions, bad sensor windows, and illness
	_, err = conn.Exec(`CREATE TABLE IF NOT EXISTS exclusion_windows (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		start_ts DATETIME NOT NULL,
		end_ts DATETIME NOT NULL,
		reason TEXT NOT NULL DEFAULT 'site_leak',
		notes TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`)
	if err != nil {
		log.Printf("Failed to create exclusion_windows table: %v", err)
	}
	_, _ = conn.Exec(`CREATE INDEX IF NOT EXISTS idx_exclusion_windows_range ON exclusion_windows(start_ts, end_ts)`)

	// Meal-to-Food join table for attributing post-meal metabolic insights back to Food Library items
	_, err = conn.Exec(`CREATE TABLE IF NOT EXISTS meal_food_links (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		meal_id INTEGER NOT NULL,
		food_id INTEGER NOT NULL,
		servings REAL NOT NULL DEFAULT 1.0,
		FOREIGN KEY (meal_id) REFERENCES meals(id) ON DELETE CASCADE,
		FOREIGN KEY (food_id) REFERENCES foods(id) ON DELETE CASCADE
	)`)
	if err != nil {
		log.Printf("Failed to create meal_food_links table: %v", err)
	}
	_, _ = conn.Exec(`CREATE INDEX IF NOT EXISTS idx_meal_food_links_meal_id ON meal_food_links(meal_id)`)
	_, _ = conn.Exec(`CREATE INDEX IF NOT EXISTS idx_meal_food_links_food_id ON meal_food_links(food_id)`)

	if err := foodlib.EnsureMealMatrixSchema(conn); err != nil {
		log.Printf("Failed to initialize food matrix snapshot columns on meals/links: %v", err)
	}
	applyStaleLowGIBackfillMigration(conn)
	applyStaleLowViscosityBackfillMigration(conn)

	// Track A: additive, versioned, reversible basal telemetry schema (shadow
	// collection). Unlike the legacy statements above, this migration is checked:
	// a readiness failure must surface as an error alert, never silently "no data".
	if err := dbschema.ApplyBasalTelemetrySchema(conn); err != nil {
		log.Printf("[TrackA] basal telemetry schema migration failed (strict telemetry readers unavailable): %v", err)
	}

	// Sleep + daily-context telemetry: additive, versioned schema shared with
	// the collector (sleep_context_001). Same checked-migration idiom: a
	// failure is logged and leaves only the new sleep/context endpoints
	// unavailable (they report 503); it must never masquerade as empty
	// telemetry or disable existing clinical endpoints.
	if err := dbschema.ApplySleepContextTelemetrySchema(conn); err != nil {
		log.Printf("[SleepContext] sleep/context schema migration failed (sleep/context endpoints unavailable): %v", err)
	}

	// Web Push subscriptions + scheduled bolus alerts (additive, idempotent).
	if err := dbschema.ApplyPushSchema(conn); err != nil {
		log.Printf("[Push] push schema migration failed (push alerts unavailable): %v", err)
	}

	// Additive glucose-provider and insulin-delivery metadata columns shared
	// with the collector. Failure is logged, NOT fatal, so existing clinical
	// endpoints and ingestion remain unblocked.
	if err := dbschema.ApplyProviderColumns(conn); err != nil {
		log.Printf("Failed to apply provider schema columns: %v", err)
	}

	// Active pump profile (additive pump_profile table); falls back to
	// delivery.DefaultProfile() when nothing is stored or it cannot be read.
	LoadActivePumpProfile(conn)

	// Dated device/insulin/CGM-sensor history (additive device_history table);
	// activates the devices in force now, incl. the CGM sensor preset.
	initDeviceHistory(conn)
}

// UserSettings holds the user's clinical ratios
type UserSettings struct {
	ICR              float64 `json:"icr"`                 // Insulin-to-carb ratio (grams per unit)
	CF               float64 `json:"cf"`                  // Correction factor (mg/dL per unit)
	TargetBG         float64 `json:"target_bg"`           // Target blood glucose
	MaxAutoBasalRate float64 `json:"max_auto_basal_rate"` // Omnipod 5 SmartAdjust max basal ceiling (U/hr)
	BodyWeightKg     float64 `json:"body_weight_kg"`      // Patient body weight in kg (used for V_G)
}

func getUserSettingsFromConn(conn *sql.DB) UserSettings {
	settings := UserSettings{ICR: 10.0, CF: 40.0, TargetBG: 110.0, MaxAutoBasalRate: 6.0, BodyWeightKg: 81.87}
	if conn == nil {
		return settings
	}
	rows, err := conn.Query(`SELECT key, value FROM user_settings`)
	if err != nil {
		return settings
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var value float64
		if err := rows.Scan(&key, &value); err != nil {
			continue
		}
		if math.IsNaN(value) || math.IsInf(value, 0) {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "icr":
			if value >= 1.0 && value <= 100.0 {
				settings.ICR = value
			}
		case "cf":
			if value >= 1.0 && value <= 400.0 {
				settings.CF = value
			}
		case "target_bg":
			if value >= 70.0 && value <= 180.0 {
				settings.TargetBG = value
			}
		case "max_auto_basal_rate":
			if value >= 0.5 && value <= 15.0 {
				settings.MaxAutoBasalRate = value
			}
		case "body_weight_kg":
			if value >= 30.0 && value <= 250.0 {
				settings.BodyWeightKg = value
			}
		}
	}
	return settings
}

// ComputeRollingAdaptiveBasalUHr estimates the Omnipod 5 adaptive basal baseline
// from the most recent 14 days of TDI: (rolling_tdi * 0.50) / 24.0.
// Falls back to insulin_doses + basal_rates, then fallbackBasal (or 1.0 U/hr).
func ComputeRollingAdaptiveBasalUHr(conn *sql.DB, fallbackBasal float64) float64 {
	return ComputeRollingAdaptiveBasalUHrAt(conn, time.Now().UTC(), fallbackBasal)
}

// ComputeRollingAdaptiveBasalUHrAt is the strictly causal form of
// ComputeRollingAdaptiveBasalUHr, bounding all queries to strictly before asOf.
func ComputeRollingAdaptiveBasalUHrAt(conn *sql.DB, asOf time.Time, fallbackBasal float64) float64 {
	clampAdaptive := func(v float64) float64 {
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			if fallbackBasal > 0 {
				v = fallbackBasal
			} else {
				v = 1.0
			}
		} else if fallbackBasal > 0 {
			lo := 0.80 * fallbackBasal
			hi := 1.20 * fallbackBasal
			if v < lo {
				v = lo
			} else if v > hi {
				v = hi
			}
		}
		if v < 0.2 {
			return 0.2
		}
		if v > 15.0 {
			return 15.0
		}
		return v
	}
	if conn == nil {
		return clampAdaptive(fallbackBasal)
	}
	if asOf.IsZero() {
		asOf = time.Now().UTC()
	} else {
		asOf = asOf.UTC()
	}

	// 1. Prefer Glooko authoritative daily insulin totals strictly before asOf's UTC date.
	// Use Omnipod 5's (total_units * 0.50) / 24.0 rather than basal_units / 24.0 so
	// automated_max correction surges are never double-counted into the euglycemic baseline.
	asOfDate := asOf.Format("2006-01-02")
	rows, err := conn.Query(`SELECT total_units FROM glooko_daily_insulin WHERE total_units > 0 AND day_date < ? ORDER BY day_date DESC LIMIT 14`, asOfDate)
	if err == nil {
		var sum float64
		var count int
		for rows.Next() {
			var u float64
			if scanErr := rows.Scan(&u); scanErr == nil && u > 0 {
				sum += u
				count++
			}
		}
		rows.Close()
		if count > 0 {
			avgTDI := sum / float64(count)
			return clampAdaptive((avgTDI * 0.50) / 24.0)
		}
	}

	// 2. Fallback: estimate 14d rolling TDI from logged boluses + average programmed basal
	// strictly inside [asOf-14d, asOf). Require >= 3 active days so sparse/synthetic
	// windows cleanly preserve fallbackBasal.
	var bolusSum float64
	var activeDays int
	cutoffStart := asOf.Add(-14 * 24 * time.Hour).Format("2006-01-02 15:04:05")
	cutoffEnd := asOf.Format("2006-01-02 15:04:05")
	if err := conn.QueryRow(`
		SELECT COALESCE(SUM(units), 0), COUNT(DISTINCT substr(timestamp, 1, 10))
		FROM insulin_doses
		WHERE units > 0 AND LOWER(COALESCE(type,'')) != 'basal'
		  AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
	`, cutoffStart, cutoffEnd).Scan(&bolusSum, &activeDays); err == nil && activeDays >= 3 {
		var avgBasal float64
		_ = conn.QueryRow(`
			SELECT COALESCE(AVG(rate_u_hr), 0) FROM basal_rates
			WHERE rate_u_hr > 0 AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		`, cutoffStart, cutoffEnd).Scan(&avgBasal)
		if avgBasal <= 0 {
			if fallbackBasal > 0 {
				avgBasal = fallbackBasal
			} else {
				avgBasal = 1.0
			}
		}
		estTDI := (bolusSum / float64(activeDays)) + (24.0 * avgBasal)
		if estTDI > 0 {
			return clampAdaptive((estTDI * 0.50) / 24.0)
		}
	}

	return clampAdaptive(fallbackBasal)
}

// configureAutoBasalModel applies the persisted UserSettings (max_auto_basal_rate, target_bg)
// and rolling 14-day TDI adaptive baseline to a Stubbington model instance.
func configureAutoBasalModel(sm *stubbington.StubbingtonModel, conn *sql.DB) {
	configureAutoBasalModelAt(sm, conn, time.Now().UTC())
}

// configureAutoBasalModelAt is the strictly causal form of configureAutoBasalModel.
func configureAutoBasalModelAt(sm *stubbington.StubbingtonModel, conn *sql.DB, asOf time.Time) {
	if sm == nil {
		return
	}
	settings := getUserSettingsFromConn(conn)
	sm.SetAutoBasalConfig(ComputeRollingAdaptiveBasalUHrAt(conn, asOf, sm.BasalRateUHr), settings.MaxAutoBasalRate, settings.TargetBG)
}

func GetUserSettings() UserSettings {
	return getUserSettingsFromConn(getDB())
}

func getActiveClinicalICR(conn *sql.DB) float64 {
	if conn == nil {
		conn = getDB()
	}
	return getUserSettingsFromConn(conn).ICR
}

func formatICRValue(icr float64) string {
	if icr <= 0 || math.IsNaN(icr) || math.IsInf(icr, 0) {
		icr = 10.0
	}
	return strconv.FormatFloat(math.Round(icr*10.0)/10.0, 'f', -1, 64)
}

// getPatientWeightKgFromConn returns the user's configured weight (kg), checking
// user_settings.body_weight_kg first, then patient_profile.weight_kg, and falling
// back to 81.87 kg if neither is available or in range.
func getPatientWeightKgFromConn(conn *sql.DB) float64 {
	const fallbackWeight = 81.87
	if conn == nil {
		return fallbackWeight
	}
	var w float64
	if err := conn.QueryRow(`SELECT value FROM user_settings WHERE key = 'body_weight_kg'`).Scan(&w); err == nil && !math.IsNaN(w) && !math.IsInf(w, 0) && w >= 30.0 && w <= 250.0 {
		return w
	}
	if err := conn.QueryRow(`SELECT weight_kg FROM patient_profile LIMIT 1`).Scan(&w); err == nil && !math.IsNaN(w) && !math.IsInf(w, 0) && w > 30.0 && w < 250.0 {
		return w
	}
	return fallbackWeight
}

// GetPatientWeightKg returns the user's configured weight (kg) from user_settings
// (falling back to patient_profile, then 81.87 kg).
func GetPatientWeightKg() float64 {
	return getPatientWeightKgFromConn(getDB())
}

// GetCurrentBasalRateUHr returns the most recently recorded basal rate (U/hr),
// falling back to 1.0 U/hr ONLY when the latest basal data is unknown/missing
// or out of the plausible modeling range.
//
// Known-zero vs unknown (defect fix): an explicitly recorded 0.0 U/hr is a
// REAL pump suspension in the legacy `basal_rates` compatibility table — it is
// a KNOWN value and passes through unchanged (return 0.0). The 1.0 U/hr
// fallback applies ONLY to unknown/missing data (no row, unreadable row) or
// implausible values (negative/corrupt, or > 10.0 U/hr). The >0.1 floor
// survives only as a fallback trigger for sub-threshold POSITIVE rates, not
// as a suppression of the explicit zero.
//
// Track A (A6) legacy adapter: this function remains the legacy scalar adapter
// that feeds frozen clinical-ratio discovery / calibration inputs
// (report.go:DiscoverEmergentClinicalRatiosWithBasal, main.go calibration
// handlers). Strict validity-aware reads use GetCurrentBasalRateTelemetry
// (basal_telemetry.go), which never conflates unknown with zero.
func GetCurrentBasalRateUHr() float64 {
	const fallbackBasal = 1.0
	conn := getDB()
	if conn == nil {
		return fallbackBasal
	}
	var r sql.NullFloat64
	if err := conn.QueryRow(`SELECT rate_u_hr FROM basal_rates ORDER BY datetime(timestamp) DESC LIMIT 1`).Scan(&r); err == nil && r.Valid {
		if r.Float64 == 0.0 {
			return 0.0 // explicit known suspension: never substituted by the fallback
		}
		if r.Float64 > 0.1 && r.Float64 < 10.0 {
			return r.Float64
		}
	}
	return fallbackBasal // unknown/missing/implausible data only
}

func SaveUserSettings(s UserSettings) error {
	conn := getDB()
	if conn == nil {
		return fmt.Errorf("database not available")
	}
	bodyWeight := s.BodyWeightKg
	if bodyWeight <= 0 {
		bodyWeight = getPatientWeightKgFromConn(conn)
	}
	tx, err := conn.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	maxAutoBasal := s.MaxAutoBasalRate
	if maxAutoBasal <= 0 {
		maxAutoBasal = 6.0
	}
	for k, v := range map[string]float64{
		"icr":                 s.ICR,
		"cf":                  s.CF,
		"target_bg":           s.TargetBG,
		"max_auto_basal_rate": maxAutoBasal,
		"body_weight_kg":      bodyWeight,
	} {
		if _, err = tx.Exec(`INSERT OR REPLACE INTO user_settings (key, value) VALUES (?, ?)`, k, v); err != nil {
			return err
		}
	}
	err = tx.Commit()
	return err
}

// LogbookBolusEvent describes an actual logged bolus associated with a logbook decision.
type LogbookBolusEvent struct {
	ID          int64   `json:"id"`
	Timestamp   string  `json:"timestamp"`
	OffsetMin   float64 `json:"offset_min"`
	Units       float64 `json:"units"`
	Type        string  `json:"type"`
	DurationMin int     `json:"duration_min"`
	DecisionID  *int64  `json:"decision_id,omitempty"`
	IsFuture    bool    `json:"is_future"`
}

// LogbookAccuracy summarizes predicted vs actual BG accuracy inside a decision window.
type LogbookAccuracy struct {
	Count            int     `json:"count"`
	FingerstickCount int     `json:"fingerstick_count"`
	CGMCount         int     `json:"cgm_count"`
	MAE              float64 `json:"mae"`
	Bias             float64 `json:"bias"`
}

// RecommendationLogEntry represents a single logbook entry
type RecommendationLogEntry struct {
	ID                             int                 `json:"id"`
	CreatedAt                      string              `json:"created_at"`
	StartingBG                     float64             `json:"starting_bg"`
	ModelName                      string              `json:"model_name"`
	LSTMEnabled                    bool                `json:"lstm_enabled"`
	MealCarbsG                     float64             `json:"meal_carbs_g"`
	MealFatG                       float64             `json:"meal_fat_g"`
	MealProteinG                   float64             `json:"meal_protein_g"`
	RecommendedImmediate           float64             `json:"recommended_immediate"`
	RecommendedDelayed             float64             `json:"recommended_delayed"`
	RecommendedDelayMin            int                 `json:"recommended_delay_min"`
	RecommendedPrebolus            int                 `json:"recommended_prebolus_min"`
	RecommendedExtended            float64             `json:"recommended_extended"`
	RecommendedExtendedDurationMin int                 `json:"recommended_extended_duration_min"`
	RecommendedExtendedStartMin    int                 `json:"recommended_extended_start_min"`
	RecommendedFollowUp            float64             `json:"recommended_followup"`
	RecommendedFollowUpMin         int                 `json:"recommended_followup_min"`
	DeliveryMode                   string              `json:"delivery_mode,omitempty"`
	ActualDose                     *float64            `json:"actual_dose"`
	UserNotes                      *string             `json:"user_notes"`
	PIS                            float64             `json:"p_is"`
	PIA                            float64             `json:"p_ia"`
	PABG                           float64             `json:"p_abg"`
	Outcome2hrBG                   *float64            `json:"outcome_2hr_bg"`
	OutcomeNotes                   *string             `json:"outcome_notes"`
	PredictedTrajectory            []float64           `json:"predicted_trajectory"`
	UserAction                     *string             `json:"user_action"`
	MatchedBoluses                 []LogbookBolusEvent `json:"matched_boluses,omitempty"`
	AutoActualDose                 *float64            `json:"auto_actual_dose,omitempty"`
	AutoUserAction                 string              `json:"auto_user_action,omitempty"`
	Accuracy                       *LogbookAccuracy    `json:"accuracy,omitempty"`
}

// SaveRecommendationLog inserts a new logbook entry
func SaveRecommendationLog(entry RecommendationLogEntry) (int64, error) {
	if db == nil {
		return 0, nil
	}
	champParams := FetchChampionParameters()
	pIS, pIA, pABG := champParams[0], champParams[3], champParams[8]

	// Keep legacy collapsed fields populated when structured schedule fields are provided.
	if (entry.RecommendedExtended > 0 || entry.RecommendedFollowUp > 0) && entry.RecommendedDelayed == 0 {
		entry.RecommendedDelayed = math.Round((entry.RecommendedExtended+entry.RecommendedFollowUp)*10.0) / 10.0
		if entry.RecommendedExtended > 0 {
			entry.RecommendedDelayMin = entry.RecommendedExtendedStartMin
		} else {
			entry.RecommendedDelayMin = entry.RecommendedFollowUpMin
		}
	}

	// Serialize the predicted trajectory as JSON
	var trajJSON *string
	if len(entry.PredictedTrajectory) > 0 {
		b, _ := json.Marshal(entry.PredictedTrajectory)
		s := string(b)
		trajJSON = &s
	}

	createdAt := nowUTC().UTC().Format("2006-01-02 15:04:05")
	result, err := db.Exec(`INSERT INTO recommendation_log 
		(created_at, starting_bg, model_name, lstm_enabled, meal_carbs_g, meal_fat_g, meal_protein_g,
		 recommended_immediate, recommended_delayed, recommended_delay_min, recommended_prebolus_min,
		 recommended_extended, recommended_extended_duration_min, recommended_extended_start_min,
		 recommended_followup, recommended_followup_min, delivery_mode,
		 actual_dose, user_notes, p_is, p_ia, p_abg, predicted_trajectory)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		createdAt, entry.StartingBG, entry.ModelName, entry.LSTMEnabled,
		entry.MealCarbsG, entry.MealFatG, entry.MealProteinG,
		entry.RecommendedImmediate, entry.RecommendedDelayed,
		entry.RecommendedDelayMin, entry.RecommendedPrebolus,
		entry.RecommendedExtended, entry.RecommendedExtendedDurationMin, entry.RecommendedExtendedStartMin,
		entry.RecommendedFollowUp, entry.RecommendedFollowUpMin, entry.DeliveryMode,
		entry.ActualDose, entry.UserNotes,
		pIS, pIA, pABG, trajJSON,
	)
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

// LinkInsulinDosesToDecision associates inserted insulin_doses rows with a saved recommendation_log entry.
func LinkInsulinDosesToDecision(doseIDs []int64, decisionID int64) error {
	if db == nil || decisionID <= 0 || len(doseIDs) == 0 {
		return nil
	}
	for _, doseID := range doseIDs {
		if doseID <= 0 {
			continue
		}
		if _, err := db.Exec(`UPDATE insulin_doses SET decision_id = ? WHERE id = ?`, decisionID, doseID); err != nil {
			return err
		}
	}
	return nil
}

// FetchRecommendationLog retrieves recent logbook entries (newest first)
func FetchRecommendationLog(limit int) []RecommendationLogEntry {
	if db == nil {
		return nil
	}
	if limit <= 0 {
		limit = 50
	}
	rows, err := db.Query(`SELECT id, created_at, starting_bg, model_name, lstm_enabled,
		meal_carbs_g, meal_fat_g, meal_protein_g,
		recommended_immediate, recommended_delayed, recommended_delay_min, recommended_prebolus_min,
		COALESCE(recommended_extended, 0), COALESCE(recommended_extended_duration_min, 0), COALESCE(recommended_extended_start_min, 0),
		COALESCE(recommended_followup, 0), COALESCE(recommended_followup_min, 0), COALESCE(delivery_mode, ''),
		actual_dose, user_notes, p_is, p_ia, p_abg, outcome_2hr_bg, outcome_notes, predicted_trajectory, user_action
		FROM recommendation_log ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		log.Printf("Failed to fetch recommendation log: %v", err)
		return nil
	}
	defer rows.Close()

	var entries []RecommendationLogEntry
	for rows.Next() {
		var e RecommendationLogEntry
		var trajJSON *string
		err := rows.Scan(&e.ID, &e.CreatedAt, &e.StartingBG, &e.ModelName, &e.LSTMEnabled,
			&e.MealCarbsG, &e.MealFatG, &e.MealProteinG,
			&e.RecommendedImmediate, &e.RecommendedDelayed, &e.RecommendedDelayMin, &e.RecommendedPrebolus,
			&e.RecommendedExtended, &e.RecommendedExtendedDurationMin, &e.RecommendedExtendedStartMin,
			&e.RecommendedFollowUp, &e.RecommendedFollowUpMin, &e.DeliveryMode,
			&e.ActualDose, &e.UserNotes, &e.PIS, &e.PIA, &e.PABG, &e.Outcome2hrBG, &e.OutcomeNotes, &trajJSON, &e.UserAction)
		if err != nil {
			log.Printf("Failed to scan recommendation log row: %v", err)
			continue
		}
		if trajJSON != nil {
			json.Unmarshal([]byte(*trajJSON), &e.PredictedTrajectory)
		}
		entries = append(entries, e)
	}
	enrichRecommendationLogEntries(entries)
	return entries
}

func decisionBolusWindowEnd(e RecommendationLogEntry) time.Duration {
	pre := e.RecommendedPrebolus
	if pre < 0 {
		pre = 0
	}
	fuWindowMin := e.RecommendedFollowUpMin + pre + 30
	if fuWindowMin < 240 {
		fuWindowMin = 240
	}
	if fuWindowMin > 360 {
		fuWindowMin = 360
	}
	return time.Duration(fuWindowMin) * time.Minute
}

func recommendedTotalUnits(e RecommendationLogEntry) float64 {
	if e.RecommendedExtended > 0 || e.RecommendedFollowUp > 0 {
		return e.RecommendedImmediate + e.RecommendedExtended + e.RecommendedFollowUp
	}
	return e.RecommendedImmediate + e.RecommendedDelayed
}

func interpolateTrajectoryAtMinute(traj []float64, offsetMin float64) float64 {
	if len(traj) == 0 {
		return 0
	}
	exactStep := offsetMin / 5.0
	lo := int(math.Floor(exactStep))
	if lo < 0 {
		lo = 0
	}
	if lo >= len(traj)-1 {
		return traj[len(traj)-1]
	}
	hi := lo + 1
	frac := exactStep - float64(lo)
	return traj[lo]*(1.0-frac) + traj[hi]*frac
}

func enrichRecommendationLogEntries(entries []RecommendationLogEntry) {
	enrichRecommendationLogEntriesWithConn(db, nowUTC().UTC(), entries)
}

func enrichRecommendationLogEntriesWithConn(conn *sql.DB, now time.Time, entries []RecommendationLogEntry) {
	if conn == nil || len(entries) == 0 {
		return
	}

	now = now.UTC()
	createdTS := make([]time.Time, len(entries))
	validCreated := make([]bool, len(entries))
	entryByID := make(map[int64]int, len(entries))
	idPlaceholders := make([]string, 0, len(entries))
	args := make([]any, 0, len(entries)+2)

	var minTS, maxTS time.Time
	hasValid := false
	for i := range entries {
		entryByID[int64(entries[i].ID)] = i
		idPlaceholders = append(idPlaceholders, "?")
		args = append(args, int64(entries[i].ID))
		if ts, err := parseFlexibleTimestamp(entries[i].CreatedAt); err == nil {
			createdTS[i] = ts
			validCreated[i] = true
			if !hasValid || ts.Before(minTS) {
				minTS = ts
			}
			if !hasValid || ts.After(maxTS) {
				maxTS = ts
			}
			hasValid = true
		}
	}
	if !hasValid {
		return
	}

	// 1. Batch-fetch boluses overlapping any decision window or explicitly linked via decision_id.
	windowStart := minTS.Add(-10 * time.Minute).UTC().Format("2006-01-02 15:04:05")
	windowEnd := maxTS.Add(360 * time.Minute).UTC().Format("2006-01-02 15:04:05")
	args = append(args, windowStart, windowEnd)

	type rawBolus struct {
		event LogbookBolusEvent
		ts    time.Time
	}
	matchedByEntry := make([][]rawBolus, len(entries))

	insulinQuery := fmt.Sprintf(`SELECT id, timestamp, units, type, COALESCE(duration_min, 0), decision_id
		FROM insulin_doses
		WHERE units > 0 AND type != 'basal'
		  AND (decision_id IN (%s) OR (datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?)))
		ORDER BY datetime(timestamp) ASC`, strings.Join(idPlaceholders, ","))
	if dRows, err := conn.Query(insulinQuery, args...); err == nil {
		defer dRows.Close()
		for dRows.Next() {
			var id int64
			var tsStr, typ string
			var units float64
			var durMin int
			var decID sql.NullInt64
			if err := dRows.Scan(&id, &tsStr, &units, &typ, &durMin, &decID); err != nil {
				continue
			}
			ts, err := parseFlexibleTimestamp(tsStr)
			if err != nil {
				continue
			}

			var decPtr *int64
			if decID.Valid {
				v := decID.Int64
				decPtr = &v
			}

			targetIdx := -1
			if decPtr != nil {
				if idx, ok := entryByID[*decPtr]; ok && validCreated[idx] {
					targetIdx = idx
				}
			}
			// Fallback for unlinked boluses: assign to the single latest decision whose window contains it
			// (preferring decisions created at or before ts+30s over later ones) so consecutive decisions
			// do not double-count or steal earlier boluses.
			if targetIdx < 0 {
				var bestTS time.Time
				bestID := -1
				bestAtOrBefore := false
				for i := range entries {
					if !validCreated[i] {
						continue
					}
					wStart := createdTS[i].Add(-10 * time.Minute)
					wEnd := createdTS[i].Add(decisionBolusWindowEnd(entries[i]))
					if ts.Before(wStart) || ts.After(wEnd) {
						continue
					}
					atOrBefore := !createdTS[i].After(ts.Add(30 * time.Second))
					if targetIdx < 0 ||
						(atOrBefore && !bestAtOrBefore) ||
						(atOrBefore == bestAtOrBefore && (createdTS[i].After(bestTS) || (createdTS[i].Equal(bestTS) && entries[i].ID > bestID))) {
						targetIdx = i
						bestTS = createdTS[i]
						bestID = entries[i].ID
						bestAtOrBefore = atOrBefore
					}
				}
			}
			if targetIdx < 0 {
				continue
			}

			ev := LogbookBolusEvent{
				ID:          id,
				Timestamp:   ts.UTC().Format(time.RFC3339),
				OffsetMin:   math.Round(ts.Sub(createdTS[targetIdx]).Minutes()*10.0) / 10.0,
				Units:       math.Round(units*100.0) / 100.0,
				Type:        typ,
				DurationMin: durMin,
				DecisionID:  decPtr,
				IsFuture:    ts.After(now),
			}
			matchedByEntry[targetIdx] = append(matchedByEntry[targetIdx], rawBolus{event: ev, ts: ts})
		}
	}

	for i := range entries {
		if !validCreated[i] {
			continue
		}
		rawList := matchedByEntry[i]
		// Suppress Glooko deliveredBolus duplicates when a matching manual/rapid bolus is within ±2m.
		filtered := make([]rawBolus, 0, len(rawList))
		for _, item := range rawList {
			if strings.EqualFold(item.event.Type, "deliveredBolus") {
				isDup := false
				for _, other := range rawList {
					if strings.EqualFold(other.event.Type, "deliveredBolus") {
						continue
					}
					if math.Abs(other.event.Units-item.event.Units) <= 0.05 && math.Abs(other.ts.Sub(item.ts).Minutes()) <= 2.0 {
						isDup = true
						break
					}
				}
				if isDup {
					continue
				}
			}
			filtered = append(filtered, item)
		}

		sort.Slice(filtered, func(a, b int) bool {
			if !filtered[a].ts.Equal(filtered[b].ts) {
				return filtered[a].ts.Before(filtered[b].ts)
			}
			return filtered[a].event.ID < filtered[b].event.ID
		})

		recTotal := recommendedTotalUnits(entries[i])
		if len(filtered) > 0 {
			events := make([]LogbookBolusEvent, 0, len(filtered))
			actualTotal := 0.0
			hasFuture := false
			actHasExt := false
			for _, item := range filtered {
				events = append(events, item.event)
				actualTotal += item.event.Units
				if item.event.IsFuture {
					hasFuture = true
				}
				if strings.EqualFold(item.event.Type, "extended") || item.event.DurationMin > 0 {
					actHasExt = true
				}
			}
			entries[i].MatchedBoluses = events
			roundedActual := math.Round(actualTotal*100.0) / 100.0
			entries[i].AutoActualDose = &roundedActual

			if hasFuture {
				entries[i].AutoUserAction = "pending"
			} else {
				doseMatches := math.Abs(actualTotal-recTotal) <= math.Max(0.25, 0.10*recTotal)
				hasStructuredType := entries[i].RecommendedExtended > 0 || entries[i].RecommendedFollowUp > 0 || entries[i].DeliveryMode != "" || entries[i].RecommendedDelayed == 0
				recHasExt := entries[i].RecommendedExtended > 0
				typeMatches := !hasStructuredType || (recHasExt == actHasExt)
				if doseMatches && typeMatches {
					entries[i].AutoUserAction = "followed"
				} else {
					entries[i].AutoUserAction = "deviated"
				}
			}
		} else {
			elapsed := now.Sub(createdTS[i])
			if recTotal > 0 && elapsed >= 0 && elapsed < 30*time.Minute {
				entries[i].AutoUserAction = "pending"
			} else if recTotal == 0 {
				entries[i].AutoUserAction = "followed"
			}
		}
	}

	// 2. Batch-fetch BG readings across [minTS, maxTS + 600m] for post-mortem accuracy metrics.
	hasAnyPredTraj := false
	for i := range entries {
		if validCreated[i] && len(entries[i].PredictedTrajectory) >= 2 {
			hasAnyPredTraj = true
			break
		}
	}
	if !hasAnyPredTraj {
		return
	}

	bgStart := minTS.UTC().Format("2006-01-02 15:04:05")
	bgEnd := maxTS.Add(600 * time.Minute).UTC().Format("2006-01-02 15:04:05")
	type bgSample struct {
		ts     time.Time
		val    float64
		source string
	}
	var bgSamples []bgSample
	if bRows, err := conn.Query(`SELECT timestamp, value_mgdl, COALESCE(source, 'cgm')
		FROM bg_readings
		WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?)
		ORDER BY datetime(timestamp) ASC`, bgStart, bgEnd); err == nil {
		defer bRows.Close()
		for bRows.Next() {
			var tsStr, src string
			var val float64
			if err := bRows.Scan(&tsStr, &val, &src); err != nil {
				continue
			}
			ts, err := parseFlexibleTimestamp(tsStr)
			if err != nil {
				continue
			}
			bgSamples = append(bgSamples, bgSample{ts: ts, val: val, source: src})
		}
	}

	for i := range entries {
		if !validCreated[i] || len(entries[i].PredictedTrajectory) < 2 {
			continue
		}
		maxTrajMin := math.Min(600.0, float64((len(entries[i].PredictedTrajectory)-1)*5))
		var count, fsCount, cgmCount int
		var sumAbs, sumSigned float64
		for _, r := range bgSamples {
			offsetMin := r.ts.Sub(createdTS[i]).Minutes()
			if offsetMin < 0 || offsetMin > maxTrajMin {
				continue
			}
			pred := interpolateTrajectoryAtMinute(entries[i].PredictedTrajectory, offsetMin)
			residual := r.val - pred // actual - predicted
			count++
			if isBGM(strings.ToLower(r.source)) {
				fsCount++
			} else {
				cgmCount++
			}
			sumAbs += math.Abs(residual)
			sumSigned += residual
		}
		if count > 0 {
			nf := float64(count)
			entries[i].Accuracy = &LogbookAccuracy{
				Count:            count,
				FingerstickCount: fsCount,
				CGMCount:         cgmCount,
				MAE:              round1Clean(sumAbs / nf),
				Bias:             round1Clean(sumSigned / nf),
			}
		}
	}
}

// UpdateRecommendationLog updates outcome fields on an existing entry
func UpdateRecommendationLog(id int, actualDose *float64, userNotes *string, outcome2hr *float64, outcomeNotes *string, userAction *string) error {
	if db == nil {
		return nil
	}
	_, err := db.Exec(`UPDATE recommendation_log 
		SET actual_dose = COALESCE(?, actual_dose),
			user_notes = COALESCE(?, user_notes),
			outcome_2hr_bg = COALESCE(?, outcome_2hr_bg),
			outcome_notes = COALESCE(?, outcome_notes),
			user_action = COALESCE(?, user_action)
		WHERE id = ?`,
		actualDose, userNotes, outcome2hr, outcomeNotes, userAction, id)
	return err
}

// ── Medication Doses ────────────────────────────────────────────────

// MedicationDose represents a logged medication dose (stimulants, etc.)
type MedicationDose struct {
	ID         int     `json:"id"`
	Timestamp  string  `json:"timestamp"`
	Medication string  `json:"medication"`
	DoseMg     float64 `json:"dose_mg"`
	Notes      string  `json:"notes,omitempty"`
}

// LogMedicationDose inserts a new medication dose into the database.
func LogMedicationDose(timestamp time.Time, medication string, doseMg float64, notes string) error {
	if db == nil {
		return fmt.Errorf("database not initialized")
	}
	_, err := db.Exec(
		`INSERT INTO medication_doses (timestamp, medication, dose_mg, notes) VALUES (?, ?, ?, ?)`,
		timestamp.UTC().Format(time.RFC3339), medication, doseMg, notes,
	)
	if err != nil {
		log.Printf("[MedicationDose] Failed to insert: %v", err)
	} else {
		log.Printf("[MedicationDose] Logged: %s %.0fmg at %s", medication, doseMg, timestamp.Format("15:04"))
	}
	return err
}

// GetRecentMedicationDoses returns medication doses from the last N hours.
func GetRecentMedicationDoses(hours int) ([]MedicationDose, error) {
	if db == nil {
		return nil, nil
	}
	now := time.Now().UTC()
	return GetMedicationDosesInRange(now.Add(-time.Duration(hours)*time.Hour), now.Add(5*time.Minute))
}

// GetMedicationDosesInRange returns medication doses overlapping [start, end) in chronological order.
func GetMedicationDosesInRange(start, end time.Time) ([]MedicationDose, error) {
	if db == nil {
		return nil, nil
	}
	startStr := start.UTC().Format("2006-01-02 15:04:05")
	endStr := end.UTC().Format("2006-01-02 15:04:05")
	rows, err := db.Query(
		`SELECT id, timestamp, medication, dose_mg, COALESCE(notes, '')
		 FROM medication_doses
		 WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		 ORDER BY datetime(timestamp) ASC`, startStr, endStr,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var doses []MedicationDose
	for rows.Next() {
		var d MedicationDose
		if err := rows.Scan(&d.ID, &d.Timestamp, &d.Medication, &d.DoseMg, &d.Notes); err != nil {
			continue
		}
		doses = append(doses, d)
	}
	return doses, nil
}

// GetSiteChangeTimesUpTo returns chronologically sorted infusion site change timestamps up to end.
func GetSiteChangeTimesUpTo(end time.Time) ([]time.Time, error) {
	return getChangeTimesUpTo("site_changes", end)
}

// GetSensorChangeTimesUpTo returns chronologically sorted CGM sensor change timestamps up to end.
func GetSensorChangeTimesUpTo(end time.Time) ([]time.Time, error) {
	return getChangeTimesUpTo("sensor_changes", end)
}

func getChangeTimesUpTo(table string, end time.Time) ([]time.Time, error) {
	if db == nil {
		return nil, nil
	}
	endStr := end.UTC().Format("2006-01-02 15:04:05")
	rows, err := db.Query(
		`SELECT timestamp FROM `+table+` WHERE datetime(timestamp) <= datetime(?) ORDER BY datetime(timestamp) ASC`,
		endStr,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var times []time.Time
	for rows.Next() {
		var tsStr string
		if err := rows.Scan(&tsStr); err != nil {
			continue
		}
		if t, err := parseFlexibleTimestamp(tsStr); err == nil {
			times = append(times, t.UTC())
		}
	}
	return times, nil
}

// DeleteMedicationDose removes a medication dose by ID.
func DeleteMedicationDose(id int) error {
	if db == nil {
		return fmt.Errorf("database not initialized")
	}
	_, err := db.Exec(`DELETE FROM medication_doses WHERE id = ?`, id)
	if err != nil {
		log.Printf("[MedicationDose] Failed to delete id=%d: %v", id, err)
	} else {
		log.Printf("[MedicationDose] Deleted id=%d", id)
	}
	return err
}

// ── Pinned Case Studies ────────────────────────────────────────────

// PinnedCaseStudy represents a saved, event-anchored case study.
type PinnedCaseStudy struct {
	ID                  int     `json:"id"`
	CreatedAt           string  `json:"created_at"`
	EventTimestamp      string  `json:"event_timestamp"`
	EventType           string  `json:"event_type"`
	Label               string  `json:"label"`
	Starred             bool    `json:"starred"`
	Notes               string  `json:"notes"`
	CarbsG              float64 `json:"carbs_g"`
	InsulinU            float64 `json:"insulin_u"`
	StartingBG          float64 `json:"starting_bg"`
	DataQualityOverride string  `json:"data_quality_override,omitempty"`
}

// SaveCaseStudy inserts a new pinned case study.
func SaveCaseStudy(eventTimestamp, eventType, label string, carbsG, insulinU, startingBG float64) (int64, error) {
	if db == nil {
		return 0, fmt.Errorf("database not initialized")
	}
	result, err := db.Exec(
		`INSERT INTO case_studies (created_at, event_timestamp, event_type, label, carbs_g, insulin_u, starting_bg)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		time.Now().UTC().Format(time.RFC3339), eventTimestamp, eventType, label, carbsG, insulinU, startingBG,
	)
	if err != nil {
		return 0, err
	}
	id, _ := result.LastInsertId()
	log.Printf("[CaseStudy] Pinned: %s — %s (%.0fg carbs, %.1fU)", eventType, label, carbsG, insulinU)
	return id, nil
}

// FetchCaseStudies returns all pinned case studies, newest first.
func FetchCaseStudies() []PinnedCaseStudy {
	if db == nil {
		return nil
	}
	rows, err := db.Query(
		`SELECT id, created_at, event_timestamp, event_type, label, starred, COALESCE(notes, ''), carbs_g, insulin_u, starting_bg, COALESCE(data_quality_override, '')
		 FROM case_studies ORDER BY event_timestamp DESC`)
	if err != nil {
		log.Printf("[CaseStudy] Fetch failed: %v", err)
		return nil
	}
	defer rows.Close()

	var studies []PinnedCaseStudy
	for rows.Next() {
		var cs PinnedCaseStudy
		var starred int
		if err := rows.Scan(&cs.ID, &cs.CreatedAt, &cs.EventTimestamp, &cs.EventType, &cs.Label, &starred, &cs.Notes, &cs.CarbsG, &cs.InsulinU, &cs.StartingBG, &cs.DataQualityOverride); err != nil {
			continue
		}
		cs.Starred = starred == 1
		studies = append(studies, cs)
	}
	return studies
}

// NormalizeCaseStudyQualityOverride validates a user-supplied case-study data-quality
// override. Allowed values are "" (auto), "incomplete_log", and "data_anomaly".
func NormalizeCaseStudyQualityOverride(raw string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	switch norm {
	case "", "incomplete_log", "data_anomaly":
		return norm, nil
	default:
		return "", fmt.Errorf("invalid data_quality_override %q: must be empty, incomplete_log, or data_anomaly", raw)
	}
}

// UpdateCaseStudyQuality persists a user-supplied data-quality override for a pinned case study.
func UpdateCaseStudyQuality(id int, override string) error {
	if db == nil {
		return fmt.Errorf("database not initialized")
	}
	norm, err := NormalizeCaseStudyQualityOverride(override)
	if err != nil {
		return err
	}
	_, err = db.Exec(`UPDATE case_studies SET data_quality_override = ? WHERE id = ?`, norm, id)
	return err
}

// ToggleCaseStudyStar toggles the starred state.
func ToggleCaseStudyStar(id int) error {
	if db == nil {
		return fmt.Errorf("database not initialized")
	}
	_, err := db.Exec(`UPDATE case_studies SET starred = CASE WHEN starred = 1 THEN 0 ELSE 1 END WHERE id = ?`, id)
	return err
}

// UpdateCaseStudyNotes sets the notes field on a case study.
func UpdateCaseStudyNotes(id int, notes string) error {
	if db == nil {
		return fmt.Errorf("database not initialized")
	}
	_, err := db.Exec(`UPDATE case_studies SET notes = ? WHERE id = ?`, notes, id)
	return err
}

// DeleteCaseStudy removes a pinned case study by ID.
func DeleteCaseStudy(id int) error {
	if db == nil {
		return fmt.Errorf("database not initialized")
	}
	_, err := db.Exec(`DELETE FROM case_studies WHERE id = ?`, id)
	return err
}

// AutoDetectSummary reports counts and reasons from smart Case Study auto-detection.
type AutoDetectSummary struct {
	Pinned         int      `json:"pinned"`
	Skipped        int      `json:"skipped"`
	SkippedReasons []string `json:"skipped_reasons,omitempty"`
}

// CheckDayDataCoherence verifies that the local calendar day containing eventTime has
// no unlogged-bolus substantial non-rescue meals and plausible carb-to-bolus ratios
// relative to clinicalICR (preventing partial-sync days like missing pump boluses from
// corrupting Case Studies or System ID calibration while not false-flagging hypo rescues).
func CheckDayDataCoherence(eventTime time.Time, clinicalICR float64) (ok bool, reason string, carbsG float64, bolusU float64) {
	conn := getDB()
	if conn == nil {
		return true, "", 0, 0
	}
	if clinicalICR < 1.0 || clinicalICR > 100.0 || math.IsNaN(clinicalICR) || math.IsInf(clinicalICR, 0) {
		clinicalICR = getActiveClinicalICR(conn)
	}
	localT := eventTime.Local()
	dayStartLocal := time.Date(localT.Year(), localT.Month(), localT.Day(), 0, 0, 0, 0, localT.Location())
	dayEndLocal := dayStartLocal.AddDate(0, 0, 1)
	dayStartUTC := dayStartLocal.UTC()
	dayEndUTC := dayEndLocal.UTC()
	dayLabel := dayStartLocal.Format("2006-01-02")

	suspects, nonRescueCarbsG := detectMissingBolusMeals(conn, dayStartUTC, dayEndUTC, time.Now().UTC(), false)
	bolusU = queryDeduplicatedBolusSum(conn, dayStartUTC, dayEndUTC)

	if len(suspects) > 0 {
		first := suspects[0]
		return false, fmt.Sprintf("likely missing bolus log on %s: %.0fg meal at %s had no bolus within [-45m, +90m] (%s; configured 1:%sg ICR)",
			dayLabel, first.CarbsG, first.Time.Local().Format("15:04"), first.SignalDetail, formatICRValue(clinicalICR)), nonRescueCarbsG, bolusU
	}

	if nonRescueCarbsG >= 60.0 && bolusU > 0 {
		impliedRatio := nonRescueCarbsG / bolusU
		if impliedRatio < 0.35*clinicalICR {
			return false, fmt.Sprintf("implied day ratio 1:%.1fg on %s below 0.35x clinical ICR (1:%sg) — likely missing meal logs",
				impliedRatio, dayLabel, formatICRValue(clinicalICR)), nonRescueCarbsG, bolusU
		}
	}
	return true, "", nonRescueCarbsG, bolusU
}

// CheckEventWindowCoherence validates that a candidate Case Study window has sufficient
// CGM coverage and passes day-level missing-bolus / missing-meal coherence checks.
func CheckEventWindowCoherence(eventTime time.Time, eventType string, carbsG, nearbyBolusU, startingBG, clinicalICR float64) (bool, string) {
	conn := getDB()
	if conn == nil {
		return true, ""
	}
	evUTC := eventTime.UTC()
	ctxStart := evUTC.Add(-6 * time.Hour).Format("2006-01-02 15:04:05")
	evStr := evUTC.Format("2006-01-02 15:04:05")
	evalEnd := evUTC.Add(6 * time.Hour).Format("2006-01-02 15:04:05")

	var ctxCGM, evalCGM int
	_ = conn.QueryRow(`SELECT COUNT(*) FROM bg_readings WHERE value_mgdl > 0 AND COALESCE(NULLIF(source,''),'cgm') = 'cgm' AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`,
		ctxStart, evStr).Scan(&ctxCGM)
	_ = conn.QueryRow(`SELECT COUNT(*) FROM bg_readings WHERE value_mgdl > 0 AND COALESCE(NULLIF(source,''),'cgm') = 'cgm' AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?)`,
		evStr, evalEnd).Scan(&evalCGM)
	if ctxCGM < 50 || evalCGM < 50 {
		return false, fmt.Sprintf("insufficient CGM coverage around %s (context=%d, eval=%d; need >=50)",
			eventTime.Local().Format("Jan 02 15:04"), ctxCGM, evalCGM)
	}

	if ok, reason, _, _ := CheckDayDataCoherence(eventTime, clinicalICR); !ok {
		return false, reason
	}

	return true, ""
}

// AutoDetectCaseStudies scans the last N hours of history for coherent events
// (meals, corrections, hypos) and pins them.
func AutoDetectCaseStudies(scanHours int) (int, error) {
	summary, err := AutoDetectCaseStudiesWithSummary(scanHours)
	return summary.Pinned, err
}

// AutoDetectCaseStudiesWithSummary scans the last N hours of history for coherent events
// (meals, corrections, hypos), enforcing CGM coverage, implied carb/bolus ratio sanity,
// unbolused-meal checks, and >=90 min spacing so partial-sync days are skipped.
func AutoDetectCaseStudiesWithSummary(scanHours int) (AutoDetectSummary, error) {
	var summary AutoDetectSummary
	if db == nil {
		return summary, fmt.Errorf("database not initialized")
	}

	cutoff := time.Now().UTC().Add(-time.Duration(scanHours) * time.Hour)
	may24th := time.Date(2026, time.May, 24, 0, 0, 0, 0, time.UTC)
	if cutoff.Before(may24th) {
		cutoff = may24th
	}
	cutoffSQL := cutoff.UTC().Format("2006-01-02 15:04:05")

	// Fetch existing pinned event timestamps to avoid duplicates & overlapping windows
	existing := make(map[string]bool)
	var existingTimes []time.Time
	rows, err := db.Query(`SELECT event_timestamp FROM case_studies`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var tsStr string
			if scanErr := rows.Scan(&tsStr); scanErr == nil {
				existing[tsStr] = true
				if parsed, parseErr := parseFlexibleTimestamp(tsStr); parseErr == nil {
					existingTimes = append(existingTimes, parsed.UTC())
				}
			}
		}
	}

	type candidateEvent struct {
		timestamp  time.Time
		eventType  string
		label      string
		carbsG     float64
		insulinU   float64
		startingBG float64
	}

	var candidates []candidateEvent

	// Detect meals ≥10g carbs
	mealRows, err := db.Query(
		`SELECT MIN(timestamp), SUM(carbs_g), SUM(fat_g), SUM(protein_g) FROM meals
		 WHERE datetime(timestamp) > datetime(?) AND carbs_g >= 10
		 GROUP BY strftime('%Y-%m-%d %H:%M', timestamp, '-2 minutes')
		 ORDER BY datetime(MIN(timestamp)) ASC`, cutoffSQL)
	if err == nil {
		defer mealRows.Close()
		for mealRows.Next() {
			var tsStr string
			var carbs, fat, protein float64
			if scanErr := mealRows.Scan(&tsStr, &carbs, &fat, &protein); scanErr != nil {
				continue
			}
			ts, parseErr := parseFlexibleTimestamp(tsStr)
			if parseErr != nil {
				continue
			}
			label := fmt.Sprintf("%.0fg carbs", carbs)
			if fat > 5 {
				label += fmt.Sprintf(" + %.0fg fat", fat)
			}
			candidates = append(candidates, candidateEvent{
				timestamp: ts.UTC(), eventType: "meal", label: label,
				carbsG: carbs, startingBG: 0,
			})
		}
	}

	// Detect correction boluses ≥1.0U (non-basal insulin without a meal within ±15 min)
	bolusRows, err := db.Query(
		`SELECT i.timestamp, i.units FROM insulin_doses i
		 WHERE datetime(i.timestamp) > datetime(?) AND i.units >= 1.0
		 AND LOWER(COALESCE(i.type, '')) != 'basal'
		 AND NOT EXISTS (
			SELECT 1 FROM meals m WHERE m.carbs_g >= 5
			AND datetime(m.timestamp) BETWEEN datetime(i.timestamp, '-15 minutes') AND datetime(i.timestamp, '+15 minutes')
		 )
		 ORDER BY datetime(i.timestamp) ASC`, cutoffSQL)
	if err == nil {
		defer bolusRows.Close()
		for bolusRows.Next() {
			var tsStr string
			var units float64
			if scanErr := bolusRows.Scan(&tsStr, &units); scanErr != nil {
				continue
			}
			ts, parseErr := parseFlexibleTimestamp(tsStr)
			if parseErr != nil {
				continue
			}
			candidates = append(candidates, candidateEvent{
				timestamp: ts.UTC(), eventType: "correction",
				label:    fmt.Sprintf("%.1fU correction", units),
				insulinU: units,
			})
		}
	}

	// Detect hypo episodes (BG ≤ 65)
	hypoRows, err := db.Query(
		`SELECT MIN(timestamp), MIN(value_mgdl) FROM bg_readings
		 WHERE datetime(timestamp) > datetime(?) AND value_mgdl > 0 AND value_mgdl <= 65
		 GROUP BY strftime('%Y-%m-%d %H', timestamp)
		 ORDER BY datetime(MIN(timestamp)) ASC`, cutoffSQL)
	if err == nil {
		defer hypoRows.Close()
		for hypoRows.Next() {
			var tsStr string
			var minBG float64
			if scanErr := hypoRows.Scan(&tsStr, &minBG); scanErr != nil {
				continue
			}
			ts, parseErr := parseFlexibleTimestamp(tsStr)
			if parseErr != nil {
				continue
			}
			candidates = append(candidates, candidateEvent{
				timestamp: ts.UTC(), eventType: "hypo",
				label:      fmt.Sprintf("Hypo (%.0f mg/dL)", minBG),
				startingBG: minBG,
			})
		}
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].timestamp.Before(candidates[j].timestamp)
	})

	clinicalICR := GetUserSettings().ICR
	seenReason := make(map[string]bool)
	const minCaseSpacing = 90 * time.Minute

	for _, c := range candidates {
		eventTS := c.timestamp.UTC().Format(time.RFC3339)
		if existing[eventTS] {
			continue
		}

		// Enforce >=90 min separation from both existing pinned events and earlier candidates pinned in this pass
		tooClose := false
		for _, prev := range existingTimes {
			diff := c.timestamp.Sub(prev)
			if diff < 0 {
				diff = -diff
			}
			if diff < minCaseSpacing {
				tooClose = true
				break
			}
		}
		if tooClose {
			continue
		}

		if c.startingBG == 0 {
			var bg sql.NullFloat64
			_ = db.QueryRow(`SELECT value_mgdl FROM bg_readings WHERE value_mgdl > 0 AND datetime(timestamp) <= datetime(?) ORDER BY datetime(timestamp) DESC LIMIT 1`,
				c.timestamp.UTC().Format("2006-01-02 15:04:05")).Scan(&bg)
			if bg.Valid {
				c.startingBG = bg.Float64
			}
		}

		nearbyBolusU := c.insulinU
		if c.eventType == "meal" {
			nearbyBolusU = queryDeduplicatedBolusSum(db, c.timestamp.Add(-45*time.Minute), c.timestamp.Add(90*time.Minute))
			if c.insulinU == 0 {
				labelBolus := queryDeduplicatedBolusSum(db, c.timestamp.Add(-15*time.Minute), c.timestamp.Add(15*time.Minute))
				if labelBolus > 0 {
					c.insulinU = labelBolus
					c.label += fmt.Sprintf(" + %.1fU", c.insulinU)
				}
			}
		}

		if ok, reason := CheckEventWindowCoherence(c.timestamp, c.eventType, c.carbsG, nearbyBolusU, c.startingBG, clinicalICR); !ok {
			summary.Skipped++
			if !seenReason[reason] && len(summary.SkippedReasons) < 5 {
				seenReason[reason] = true
				summary.SkippedReasons = append(summary.SkippedReasons, reason)
			}
			log.Printf("[CaseStudy] Skipped incoherent %s (%s at %s): %s",
				c.eventType, c.label, c.timestamp.Local().Format("2006-01-02 15:04"), reason)
			continue
		}

		if _, saveErr := SaveCaseStudy(eventTS, c.eventType, c.label, c.carbsG, c.insulinU, c.startingBG); saveErr == nil {
			summary.Pinned++
			existing[eventTS] = true
			existingTimes = append(existingTimes, c.timestamp)
		}
	}

	log.Printf("[CaseStudy] Auto-detected %d coherent events (%d skipped) from last %d hours",
		summary.Pinned, summary.Skipped, scanHours)
	return summary, nil
}

// reconnectDB closes the existing handle and opens a fresh one.
// Caller must hold dbMu.
func reconnectDB() error {
	if db != nil {
		db.Close()
	}
	var err error
	db, err = sql.Open("sqlite3", dbPath)
	if err != nil {
		db = nil
		return fmt.Errorf("reconnect failed: %w", err)
	}
	configureDB(db)
	log.Printf("[DB] Reconnected successfully")
	return nil
}

// dbHealthCheck verifies the DB connection can read and write to the critical tables.
// Returns nil if healthy, an error describing what's broken otherwise.
func dbHealthCheck() error {
	if db == nil {
		return fmt.Errorf("db handle is nil")
	}

	// Verify we can read from the critical tables
	for _, table := range []string{"insulin_doses", "meals", "bg_readings"} {
		var count int
		err := db.QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM %s", table)).Scan(&count)
		if err != nil {
			return fmt.Errorf("read check failed on %s: %w", table, err)
		}
	}

	return nil
}

// dbHealthLoop runs a periodic health check and auto-reconnects if needed.
func dbHealthLoop() {
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	for range ticker.C {
		if err := dbHealthCheck(); err != nil {
			log.Printf("[DB] Health check FAILED: %v — attempting reconnect...", err)
			dbMu.Lock()
			if reconnErr := reconnectDB(); reconnErr != nil {
				log.Printf("[DB] Reconnect FAILED: %v", reconnErr)
			}
			dbMu.Unlock()
		}
	}
}

// getDB returns the current DB handle, reconnecting if necessary.
func getDB() *sql.DB {
	dbMu.Lock()
	defer dbMu.Unlock()
	if db == nil && dbPath != "" {
		reconnectDB()
	}
	return db
}

type MealFoodLink struct {
	FoodID   int     `json:"food_id"`
	Servings float64 `json:"servings"`
}

type Meal struct {
	ID              int       `json:"id"`
	Timestamp       time.Time `json:"timestamp"`
	Name            string    `json:"name"`
	CarbsG          float64   `json:"carbs_g"`
	FatG            float64   `json:"fat_g"`
	ProteinG        float64   `json:"protein_g"`
	SugarG          float64   `json:"sugar_g"`
	FiberG          float64   `json:"fiber_g"`
	GlycemicIndex   int       `json:"glycemic_index"`
	CaffeineMg       float64   `json:"caffeine_mg"`
	AlcoholGrams     float64   `json:"alcohol_grams"`
	SourceConfidence string    `json:"source_confidence"`
	FoodIDs          []int     `json:"food_ids,omitempty"`
	SolidLagMin      *float64  `json:"solid_lag_min,omitempty"`
	MatrixCoupling   *float64  `json:"matrix_coupling,omitempty"`
	Viscosity        *float64  `json:"viscosity,omitempty"`
	IngredientsText  string    `json:"ingredients_text,omitempty"`
	MatrixSource     string    `json:"matrix_source,omitempty"`
}

const mealSelectCols = `id, timestamp, COALESCE(name,''), carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index,
	COALESCE(caffeine_mg, 0.0), COALESCE(alcohol_grams, 0.0), COALESCE(NULLIF(source_confidence, ''), 'verified_weighed'),
	solid_lag_min, matrix_coupling, viscosity, ingredients_text, matrix_source`

func scanMealRow(scanner interface{ Scan(dest ...any) error }, m *Meal) error {
	var tsStr string
	var srcConf string
	var lag, coup, visc sql.NullFloat64
	var ing, src sql.NullString
	if err := scanner.Scan(
		&m.ID, &tsStr, &m.Name, &m.CarbsG, &m.FatG, &m.ProteinG, &m.SugarG, &m.FiberG, &m.GlycemicIndex,
		&m.CaffeineMg, &m.AlcoholGrams, &srcConf, &lag, &coup, &visc, &ing, &src,
	); err != nil {
		return err
	}
	m.SourceConfidence = dbschema.NormalizeMealSourceConfidence(srcConf)
	if ts, err := parseFlexibleTimestamp(tsStr); err == nil {
		m.Timestamp = ts
	}
	if lag.Valid {
		v := lag.Float64
		m.SolidLagMin = &v
	}
	if coup.Valid {
		v := coup.Float64
		m.MatrixCoupling = &v
	}
	if visc.Valid {
		v := visc.Float64
		m.Viscosity = &v
	}
	if ing.Valid {
		m.IngredientsText = ing.String
	}
	if src.Valid {
		m.MatrixSource = src.String
	}
	return nil
}

// FetchHistoryFromDB retrieves the last 120 minutes (24 intervals of 5 mins) of data.
// If there isn't enough data, it returns a padded/dummy history so the ML model still gets 24 steps.
func FetchHistoryFromDB() []mpc.TimeStep {
	return FetchHistoryIntervals(time.Now().UTC().Add(-120*time.Minute), 24)
}

func getLastMealTimeBefore(t time.Time) time.Time {
	if db == nil {
		return t.Add(-12 * time.Hour)
	}
	var lastMealStr sql.NullString
	_ = db.QueryRow(`SELECT timestamp FROM meals WHERE datetime(timestamp) <= datetime(?) AND carbs_g > 0 ORDER BY datetime(timestamp) DESC LIMIT 1`, t.UTC().Format("2006-01-02 15:04:05")).Scan(&lastMealStr)

	if lastMealStr.Valid {
		if pt, err := time.Parse("2006-01-02 15:04:05.999999999Z07:00", lastMealStr.String); err == nil {
			return pt
		} else if pt, err := time.Parse(time.RFC3339, lastMealStr.String); err == nil {
			return pt
		}
	}
	return t.Add(-12 * time.Hour)
}

// parseFlexibleTimestamp parses mixed SQLite timestamp formats into UTC time.Time.
func parseFlexibleTimestamp(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized timestamp %q", s)
}

// LatestBGReading describes the most recent stored CGM or fingerstick reading.
type LatestBGReading struct {
	Timestamp time.Time `json:"timestamp"`
	ValueMgDl float64   `json:"value_mgdl"`
	Source    string    `json:"source"`
	Trend     string    `json:"trend"`
}

// LogBGReading inserts a blood glucose reading (fingerstick or CGM) into bg_readings.
func LogBGReading(ts time.Time, valueMgDl float64, source string, trend string) error {
	conn := getDB()
	if conn == nil {
		return fmt.Errorf("database unavailable")
	}
	if source == "" {
		source = "fingerstick"
	}
	if trend == "" {
		trend = "Manual"
	}
	_, err := conn.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, trend, source) VALUES (?, ?, ?, ?)`,
		ts.UTC().Format("2006-01-02 15:04:05"), valueMgDl, trend, source)
	return err
}

// GetLatestBGReading returns the newest blood glucose reading ordered by normalized timestamp.
func GetLatestBGReading() (*LatestBGReading, error) {
	conn := getDB()
	if conn == nil {
		return nil, fmt.Errorf("database unavailable")
	}
	var tsStr, source, trend string
	var val float64
	err := conn.QueryRow(`SELECT timestamp, value_mgdl, COALESCE(NULLIF(source,''), 'cgm'), COALESCE(trend, '')
		FROM bg_readings WHERE value_mgdl > 0 ORDER BY datetime(timestamp) DESC LIMIT 1`).Scan(&tsStr, &val, &source, &trend)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ts, err := parseFlexibleTimestamp(tsStr)
	if err != nil {
		return nil, err
	}
	return &LatestBGReading{
		Timestamp: ts,
		ValueMgDl: val,
		Source:    source,
		Trend:     trend,
	}, nil
}

// GetLatestCGMReading returns the newest non-fingerstick CGM reading ordered by
// normalized timestamp, or nil when no CGM reading exists.
func GetLatestCGMReading() (*LatestBGReading, error) {
	conn := getDB()
	if conn == nil {
		return nil, fmt.Errorf("database unavailable")
	}
	var tsStr, source, trend string
	var val float64
	err := conn.QueryRow(`SELECT timestamp, value_mgdl, COALESCE(NULLIF(source,''), 'cgm'), COALESCE(trend, '')
		FROM bg_readings
		WHERE value_mgdl > 0 AND LOWER(COALESCE(NULLIF(source,''), 'cgm')) NOT IN ('fingerstick', 'fingerstick_hi')
		ORDER BY datetime(timestamp) DESC LIMIT 1`).Scan(&tsStr, &val, &source, &trend)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ts, err := parseFlexibleTimestamp(tsStr)
	if err != nil {
		return nil, err
	}
	return &LatestBGReading{
		Timestamp: ts,
		ValueMgDl: val,
		Source:    source,
		Trend:     trend,
	}, nil
}

// hasFreshFingerstick reports whether a non-censored capillary meter reading
// (BGM kind via glucose.NormalizeSource) was logged within the given window
// ending at now. This backs the coherence-gate re-anchor: the RMSE hard-lock
// message tells the user to "log a new fingerstick", so a fresh meter reading
// must actually restore usability even when newer CGM ticks exist.
func hasFreshFingerstick(now time.Time, withinMin float64) bool {
	conn := getDB()
	if conn == nil {
		return false
	}
	startStr := now.Add(-time.Duration(withinMin * float64(time.Minute))).UTC().Format("2006-01-02 15:04:05")
	endStr := now.UTC().Format("2006-01-02 15:04:05")
	rows, err := conn.Query(
		`SELECT COALESCE(NULLIF(source,''), 'cgm') FROM bg_readings
		WHERE value_mgdl > 0 AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?)`,
		startStr, endStr,
	)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var source string
		if err := rows.Scan(&source); err != nil {
			return false
		}
		if isBGM(source) && !isCensoredHigh(source) {
			return true
		}
	}
	return false
}

type bolusRow struct {
	ts           time.Time
	units        float64
	bolusType    string
	deliveryMode string
	decisionID   int64
	durationMin  int
}

func isGlookoBolusType(bolusType string) bool {
	t := strings.ToLower(strings.TrimSpace(bolusType))
	return t == "manual" || t == "deliveredbolus"
}

func isMDIBolusMode(mode string) bool {
	return mode == string(delivery.ModalityMDI)
}

func isDecisionPatchPumpBolus(r bolusRow) bool {
	return r.decisionID > 0 && r.deliveryMode == string(delivery.ModalityPatchPump)
}

func isBlankGlookoManualBolus(r bolusRow) bool {
	return isGlookoBolusType(r.bolusType) && strings.TrimSpace(r.deliveryMode) == "" && r.decisionID == 0
}

// deduplicateBolusRows collapses sync-duplicate boluses while always preserving
// MDI pen injections and distinct same-source boluses:
//   - Rule 1 (same-dose): dt <= 5m and |Δu| <= 0.15U -> drop later row.
//   - Rule 2 (cross-source near-simultaneous): Glooko (manual/deliveredBolus)
//     vs. App (rapid, etc.) with dt <= 2m -> keep Glooko ground-truth row.
//   - Rule 3 (cross-source clock-skew): Glooko vs. App with dt <= 15m and
//     |Δu| <= 0.10U -> keep Glooko ground-truth row.
// suppressGlookoSplitExtendedBoluses drops blank-metadata Glooko manual/delivered
// boluses (duration_min = 0, decision_id = 0, non-MDI) that fall inside an active
// non-MDI extended bolus window [ext.ts - 2m, ext.ts + duration_min + 10m] when
// units <= ext.units + 0.15 and cumulative matched units stay <= ext.units + 0.20.
func suppressGlookoSplitExtendedBoluses(discrete, extended []bolusRow) []bolusRow {
	if len(discrete) == 0 || len(extended) == 0 {
		return discrete
	}
	discSorted := make([]bolusRow, len(discrete))
	copy(discSorted, discrete)
	sort.SliceStable(discSorted, func(i, j int) bool {
		return discSorted[i].ts.Before(discSorted[j].ts)
	})
	extSorted := make([]bolusRow, 0, len(extended))
	for _, e := range extended {
		if e.durationMin > 0 && e.units > 0 && !isMDIBolusMode(e.deliveryMode) {
			extSorted = append(extSorted, e)
		}
	}
	if len(extSorted) == 0 {
		return discSorted
	}
	sort.SliceStable(extSorted, func(i, j int) bool {
		return extSorted[i].ts.Before(extSorted[j].ts)
	})
	matchedSum := make([]float64, len(extSorted))
	kept := make([]bolusRow, 0, len(discSorted))
	for _, cand := range discSorted {
		suppressed := false
		if isGlookoBolusType(cand.bolusType) && !isMDIBolusMode(cand.deliveryMode) && cand.decisionID == 0 {
			for j, ext := range extSorted {
				winStart := ext.ts.Add(-2 * time.Minute)
				winEnd := ext.ts.Add(time.Duration(ext.durationMin)*time.Minute + 10*time.Minute)
				if cand.ts.Before(winStart) || cand.ts.After(winEnd) {
					continue
				}
				if cand.units <= ext.units+0.15 && matchedSum[j]+cand.units <= ext.units+0.20 {
					matchedSum[j] += cand.units
					suppressed = true
					break
				}
			}
		}
		if !suppressed {
			kept = append(kept, cand)
		}
	}
	return kept
}

func deduplicateBolusRows(rows []bolusRow) []bolusRow {
	if len(rows) == 0 {
		return nil
	}
	var discrete, extended []bolusRow
	for _, r := range rows {
		if r.durationMin > 0 {
			extended = append(extended, r)
		} else {
			discrete = append(discrete, r)
		}
	}
	if len(extended) > 0 {
		discrete = suppressGlookoSplitExtendedBoluses(discrete, extended)
	}
	sorted := make([]bolusRow, len(discrete))
	copy(sorted, discrete)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].ts.Before(sorted[j].ts)
	})

	kept := make([]bolusRow, 0, len(sorted))
	for _, cand := range sorted {
		candMDI := isMDIBolusMode(cand.deliveryMode)
		candGlooko := isGlookoBolusType(cand.bolusType)
		skip := false
		for i := len(kept) - 1; i >= 0; i-- {
			prev := kept[i]
			dt := cand.ts.Sub(prev.ts)
			if dt > 15*time.Minute {
				break
			}
			// MDI pen injections are never cross-source duplicates and are always preserved.
			if candMDI || isMDIBolusMode(prev.deliveryMode) {
				continue
			}
			prevGlooko := isGlookoBolusType(prev.bolusType)
			crossSource := candGlooko != prevGlooko
			du := math.Abs(cand.units - prev.units)

			// Rule 2 & Rule 3: cross-source reconciliation — Glooko wins, except
			// do not let a blank-metadata Glooko/manual row overwrite a
			// decision_id-backed patch_pump bolus within 2 min when |Δu| > 0.15U.
			if crossSource && (dt <= 2*time.Minute || (dt <= 15*time.Minute && du <= 0.10)) {
				if dt <= 2*time.Minute && du > 0.15 {
					if isDecisionPatchPumpBolus(prev) && isBlankGlookoManualBolus(cand) {
						skip = true
						break
					}
					if isBlankGlookoManualBolus(prev) && isDecisionPatchPumpBolus(cand) {
						kept[i] = cand
						skip = true
						break
					}
				}
				if candGlooko {
					// Replace earlier App row with Glooko ground-truth delivery.
					kept[i] = cand
				}
				skip = true
				break
			}
			// Rule 1: existing near-identical sync-duplicate suppression.
			if dt <= 5*time.Minute && du <= 0.15 {
				skip = true
				break
			}
		}
		if !skip {
			kept = append(kept, cand)
		}
	}
	return kept
}

func queryBolusRowsInRange(conn *sql.DB, startUTC, endUTC time.Time) []bolusRow {
	if conn == nil {
		return nil
	}
	startStr := startUTC.UTC().Format("2006-01-02 15:04:05")
	endStr := endUTC.UTC().Format("2006-01-02 15:04:05")
	hasMode := true
	hasDecision := true
	insRows, insErr := conn.Query(
		`SELECT timestamp, units, COALESCE(type, ''), COALESCE(delivery_mode, ''), COALESCE(decision_id, 0) FROM insulin_doses WHERE units > 0 AND COALESCE(duration_min, 0) = 0 AND LOWER(COALESCE(type,'')) != 'basal' AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`,
		startStr, endStr,
	)
	if insErr != nil && strings.Contains(insErr.Error(), "no such column") {
		hasDecision = false
		insRows, insErr = conn.Query(
			`SELECT timestamp, units, COALESCE(type, ''), COALESCE(delivery_mode, '') FROM insulin_doses WHERE units > 0 AND COALESCE(duration_min, 0) = 0 AND LOWER(COALESCE(type,'')) != 'basal' AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`,
			startStr, endStr,
		)
	}
	if insErr != nil && strings.Contains(insErr.Error(), "no such column") {
		hasMode = false
		insRows, insErr = conn.Query(
			`SELECT timestamp, units, COALESCE(type, '') FROM insulin_doses WHERE units > 0 AND COALESCE(duration_min, 0) = 0 AND LOWER(COALESCE(type,'')) != 'basal' AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?) ORDER BY datetime(timestamp) ASC`,
			startStr, endStr,
		)
	}
	if insErr != nil {
		return nil
	}
	defer insRows.Close()

	var out []bolusRow
	for insRows.Next() {
		var tsStr, bolusType, deliveryMode string
		var u float64
		var decisionID int64
		var scanErr error
		if hasDecision {
			scanErr = insRows.Scan(&tsStr, &u, &bolusType, &deliveryMode, &decisionID)
		} else if hasMode {
			scanErr = insRows.Scan(&tsStr, &u, &bolusType, &deliveryMode)
		} else {
			scanErr = insRows.Scan(&tsStr, &u, &bolusType)
		}
		if scanErr != nil {
			continue
		}
		ts, parseErr := parseFlexibleTimestamp(tsStr)
		if parseErr != nil {
			continue
		}
		out = append(out, bolusRow{
			ts:           ts.UTC(),
			units:        u,
			bolusType:    bolusType,
			deliveryMode: deliveryMode,
			decisionID:   decisionID,
		})
	}
	return out
}

func queryExtendedBolusRowsInRange(conn *sql.DB, startUTC, endUTC time.Time) []bolusRow {
	if conn == nil {
		return nil
	}
	// Look back 6h so an extended wave started prior to startUTC can still
	// suppress split Glooko manual rows inside [startUTC, endUTC).
	qStart := startUTC.UTC().Add(-6 * time.Hour).Format("2006-01-02 15:04:05")
	qEnd := endUTC.UTC().Add(2 * time.Minute).Format("2006-01-02 15:04:05")
	hasMode := true
	hasDecision := true
	rows, err := conn.Query(
		`SELECT timestamp, units, COALESCE(type, ''), COALESCE(delivery_mode, ''), COALESCE(decision_id, 0), COALESCE(duration_min, 0) FROM insulin_doses WHERE units > 0 AND COALESCE(duration_min, 0) > 0 AND LOWER(COALESCE(type,'')) != 'basal' AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?) ORDER BY datetime(timestamp) ASC`,
		qStart, qEnd,
	)
	if err != nil && strings.Contains(err.Error(), "no such column") {
		hasDecision = false
		rows, err = conn.Query(
			`SELECT timestamp, units, COALESCE(type, ''), COALESCE(delivery_mode, ''), COALESCE(duration_min, 0) FROM insulin_doses WHERE units > 0 AND COALESCE(duration_min, 0) > 0 AND LOWER(COALESCE(type,'')) != 'basal' AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?) ORDER BY datetime(timestamp) ASC`,
			qStart, qEnd,
		)
	}
	if err != nil && strings.Contains(err.Error(), "no such column") {
		hasMode = false
		rows, err = conn.Query(
			`SELECT timestamp, units, COALESCE(type, ''), COALESCE(duration_min, 0) FROM insulin_doses WHERE units > 0 AND COALESCE(duration_min, 0) > 0 AND LOWER(COALESCE(type,'')) != 'basal' AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?) ORDER BY datetime(timestamp) ASC`,
			qStart, qEnd,
		)
	}
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []bolusRow
	for rows.Next() {
		var tsStr, bolusType, deliveryMode string
		var u float64
		var decisionID int64
		var durMin int
		var scanErr error
		if hasDecision {
			scanErr = rows.Scan(&tsStr, &u, &bolusType, &deliveryMode, &decisionID, &durMin)
		} else if hasMode {
			scanErr = rows.Scan(&tsStr, &u, &bolusType, &deliveryMode, &durMin)
		} else {
			scanErr = rows.Scan(&tsStr, &u, &bolusType, &durMin)
		}
		if scanErr != nil {
			continue
		}
		ts, parseErr := parseFlexibleTimestamp(tsStr)
		if parseErr != nil {
			continue
		}
		out = append(out, bolusRow{
			ts:           ts.UTC(),
			units:        u,
			bolusType:    bolusType,
			deliveryMode: deliveryMode,
			decisionID:   decisionID,
			durationMin:  durMin,
		})
	}
	return out
}

func queryDeduplicatedBolusSum(conn *sql.DB, startUTC, endUTC time.Time) float64 {
	if conn == nil {
		return 0
	}
	raw := queryBolusRowsInRange(conn, startUTC, endUTC)
	ext := queryExtendedBolusRowsInRange(conn, startUTC, endUTC)
	rows := deduplicateBolusRows(suppressGlookoSplitExtendedBoluses(raw, ext))
	var total float64
	for _, r := range rows {
		total += r.units
	}
	return total
}

// reconcileCrossSourceBolusesInHistory deduplicates discrete (duration_min = 0)
// boluses across the entire history window — including cross-source pairs up to
// 15 minutes apart that span different 5-minute buckets — and re-buckets them
// into history[i].ActiveInsulin.
func reconcileCrossSourceBolusesInHistory(conn *sql.DB, startBucket time.Time, history []mpc.TimeStep, maxEnd time.Time) {
	if conn == nil || len(history) == 0 {
		return
	}
	startUTC := startBucket.UTC()
	endUTC := startUTC.Add(time.Duration(len(history)*5) * time.Minute)
	if !maxEnd.IsZero() && maxEnd.UTC().Before(endUTC) {
		endUTC = maxEnd.UTC()
	}
	if !endUTC.After(startUTC) {
		return
	}
	// Query 15 minutes before startUTC so a bolus right before the window can
	// suppress a duplicate just inside the window start without itself being added.
	raw := queryBolusRowsInRange(conn, startUTC.Add(-15*time.Minute), endUTC)
	ext := queryExtendedBolusRowsInRange(conn, startUTC.Add(-15*time.Minute), endUTC)
	deduped := deduplicateBolusRows(suppressGlookoSplitExtendedBoluses(raw, ext))

	for i := range history {
		history[i].ActiveInsulin = 0
	}
	for _, r := range deduped {
		if r.ts.Before(startUTC) || !r.ts.Before(endUTC) {
			continue
		}
		idx := int(r.ts.Sub(startUTC) / (5 * time.Minute))
		if idx >= 0 && idx < len(history) {
			history[idx].ActiveInsulin += r.units
		}
	}
}

func queryHistoryBucket(conn *sql.DB, bucketTime time.Time, lastMealTime *time.Time) mpc.TimeStep {
	return queryHistoryBucketRange(conn, bucketTime, bucketTime.Add(5*time.Minute), lastMealTime)
}

func queryHistoryBucketRange(conn *sql.DB, bucketTime, bucketEnd time.Time, lastMealTime *time.Time) mpc.TimeStep {
	if !bucketEnd.After(bucketTime) {
		bucketEnd = bucketTime.Add(time.Second)
	}
	bucketTimeStr := bucketTime.UTC().Format("2006-01-02 15:04:05")
	bucketEndStr := bucketEnd.UTC().Format("2006-01-02 15:04:05")

	var avgBg sql.NullFloat64
	var bgSrc sql.NullString
	_ = conn.QueryRow(`SELECT AVG(value_mgdl), MAX(CASE WHEN COALESCE(source,'cgm') = 'fingerstick_hi' THEN 'fingerstick_hi' WHEN COALESCE(source,'cgm') = 'fingerstick' THEN 'fingerstick' ELSE 'cgm' END)
		FROM bg_readings WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`,
		bucketTimeStr, bucketEndStr).Scan(&avgBg, &bgSrc)

	var sumCarbs, sumFat, sumProtein, sumSugars, sumFiber, weightedGI, weightedVisc, sumCaffeine, sumAlcohol sql.NullFloat64
	var matrixSource sql.NullString
	var maxConfRank sql.NullInt64
	mealAggErr := conn.QueryRow(`SELECT SUM(carbs_g), SUM(fat_g), SUM(protein_g), SUM(sugar_g), SUM(fiber_g),
		CASE WHEN SUM(carbs_g) > 0 THEN SUM(carbs_g * glycemic_index) / SUM(carbs_g) ELSE 0 END,
		SUM(COALESCE(caffeine_mg, 0.0)), SUM(COALESCE(alcohol_grams, 0.0)),
		MAX(CASE
			WHEN LOWER(COALESCE(NULLIF(source_confidence,''), 'verified_weighed')) = 'ai_estimate' THEN 2
			WHEN LOWER(COALESCE(NULLIF(source_confidence,''), 'verified_weighed')) = 'chain_menu_api' THEN 1
			ELSE 0
		END),
		CASE WHEN SUM(CASE WHEN COALESCE(matrix_source,'') != '' AND COALESCE(viscosity,0) > 0 AND carbs_g > 0 THEN carbs_g ELSE 0 END) > 0
			THEN (SUM(CASE WHEN COALESCE(matrix_source,'') != '' AND COALESCE(viscosity,0) > 0 AND carbs_g > 0 THEN carbs_g * viscosity ELSE 0 END)
				+ SUM(CASE WHEN (COALESCE(matrix_source,'') = '' OR COALESCE(viscosity,0) <= 0) AND carbs_g > 0 THEN carbs_g * 0.55 ELSE 0 END))
				/ SUM(CASE WHEN carbs_g > 0 THEN carbs_g ELSE 0 END)
			ELSE 0 END,
		MAX(CASE WHEN COALESCE(matrix_source,'') != '' AND COALESCE(viscosity,0) > 0 THEN matrix_source ELSE '' END)
		FROM meals WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`,
		bucketTimeStr, bucketEndStr).Scan(&sumCarbs, &sumFat, &sumProtein, &sumSugars, &sumFiber, &weightedGI, &sumCaffeine, &sumAlcohol, &maxConfRank, &weightedVisc, &matrixSource)
	if mealAggErr != nil && strings.Contains(mealAggErr.Error(), "no such column") {
		weightedVisc = sql.NullFloat64{}
		matrixSource = sql.NullString{}
		mealAggErr = conn.QueryRow(`SELECT SUM(carbs_g), SUM(fat_g), SUM(protein_g), SUM(sugar_g), SUM(fiber_g),
			CASE WHEN SUM(carbs_g) > 0 THEN SUM(carbs_g * glycemic_index) / SUM(carbs_g) ELSE 0 END,
			SUM(COALESCE(caffeine_mg, 0.0)), SUM(COALESCE(alcohol_grams, 0.0)),
			MAX(CASE
				WHEN LOWER(COALESCE(NULLIF(source_confidence,''), 'verified_weighed')) = 'ai_estimate' THEN 2
				WHEN LOWER(COALESCE(NULLIF(source_confidence,''), 'verified_weighed')) = 'chain_menu_api' THEN 1
				ELSE 0
			END)
			FROM meals WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`,
			bucketTimeStr, bucketEndStr).Scan(&sumCarbs, &sumFat, &sumProtein, &sumSugars, &sumFiber, &weightedGI, &sumCaffeine, &sumAlcohol, &maxConfRank)
		if mealAggErr != nil && strings.Contains(mealAggErr.Error(), "no such column") {
			mealAggErr = conn.QueryRow(`SELECT SUM(carbs_g), SUM(fat_g), SUM(protein_g), SUM(sugar_g), SUM(fiber_g),
				CASE WHEN SUM(carbs_g) > 0 THEN SUM(carbs_g * glycemic_index) / SUM(carbs_g) ELSE 0 END,
				SUM(COALESCE(caffeine_mg, 0.0)), SUM(COALESCE(alcohol_grams, 0.0))
				FROM meals WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`,
				bucketTimeStr, bucketEndStr).Scan(&sumCarbs, &sumFat, &sumProtein, &sumSugars, &sumFiber, &weightedGI, &sumCaffeine, &sumAlcohol)
			if mealAggErr != nil && strings.Contains(mealAggErr.Error(), "no such column") {
				_ = conn.QueryRow(`SELECT SUM(carbs_g), SUM(fat_g), SUM(protein_g), SUM(sugar_g), SUM(fiber_g),
					CASE WHEN SUM(carbs_g) > 0 THEN SUM(carbs_g * glycemic_index) / SUM(carbs_g) ELSE 0 END
					FROM meals WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`,
					bucketTimeStr, bucketEndStr).Scan(&sumCarbs, &sumFat, &sumProtein, &sumSugars, &sumFiber, &weightedGI)
			}
		}
	}

	sumInsulinVal := queryDeduplicatedBolusSum(conn, bucketTime, bucketEnd)
	var sumInsulin sql.NullFloat64
	if sumInsulinVal > 0 {
		sumInsulin = sql.NullFloat64{Float64: sumInsulinVal, Valid: true}
	}

	var activeBasalRate sql.NullFloat64
	_ = conn.QueryRow(`SELECT rate_u_hr FROM basal_rates WHERE datetime(timestamp) <= datetime(?) ORDER BY datetime(timestamp) DESC LIMIT 1`,
		bucketEndStr).Scan(&activeBasalRate)
	// A stored 0.0 U/hr is a real pump suspension — keep it. Only fall back to
	// the oldest positive basal rate when the latest entry is missing or negative.
	if !activeBasalRate.Valid || activeBasalRate.Float64 < 0 {
		_ = conn.QueryRow(`SELECT rate_u_hr FROM basal_rates WHERE rate_u_hr > 0 ORDER BY datetime(timestamp) ASC LIMIT 1`).Scan(&activeBasalRate)
	}

	var sumSteps, avgHR sql.NullFloat64
	actErr := conn.QueryRow(`SELECT SUM(steps), AVG(CASE WHEN heart_rate_bpm > 0 THEN heart_rate_bpm END) FROM activity_data WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`,
		bucketTimeStr, bucketEndStr).Scan(&sumSteps, &avgHR)
	if actErr != nil && strings.Contains(actErr.Error(), "no such column") {
		avgHR = sql.NullFloat64{}
		_ = conn.QueryRow(`SELECT SUM(steps) FROM activity_data WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`,
			bucketTimeStr, bucketEndStr).Scan(&sumSteps)
	}

	hour := float64(bucketTime.Hour()) + float64(bucketTime.Minute())/60.0
	timeSin := math.Sin(2.0 * math.Pi * hour / 24.0)
	timeCos := math.Cos(2.0 * math.Pi * hour / 24.0)

	if sumCarbs.Valid && sumCarbs.Float64 > 0 {
		*lastMealTime = bucketTime
	}
	timeSinceMeal := bucketTime.Sub(*lastMealTime).Minutes()
	if timeSinceMeal < 0 {
		timeSinceMeal = 0
	}

	step := mpc.TimeStep{
		Timestamp:     bucketTime.Format(time.RFC3339),
		TimeSin:       timeSin,
		TimeCos:       timeCos,
		TimeSinceMeal: timeSinceMeal,
	}

	if avgBg.Valid && avgBg.Float64 > 0 {
		step.HasBG = true
		step.BGError = avgBg.Float64
		if bgSrc.Valid && bgSrc.String != "" {
			step.BGSource = bgSrc.String
		} else {
			step.BGSource = "cgm"
		}
	}
	if sumCarbs.Valid {
		step.CarbsG = sumCarbs.Float64
	}
	if sumFat.Valid {
		step.FatG = sumFat.Float64
	}
	if sumProtein.Valid {
		step.ProteinG = sumProtein.Float64
	}
	if sumSugars.Valid {
		step.SugarsG = sumSugars.Float64
	}
	if sumFiber.Valid {
		step.FiberG = sumFiber.Float64
	}
	if weightedGI.Valid {
		step.GlycemicIndex = weightedGI.Float64
	}
	if matrixSource.Valid && matrixSource.String != "" && weightedVisc.Valid && weightedVisc.Float64 > 0 {
		step.MealViscosity = weightedVisc.Float64
		step.MealMatrixSource = matrixSource.String
	}
	// Liquid-form fallback: if an untagged meal in this bucket is exclusively linked
	// to physical_form='liquid' foods, assign DefaultLiquidViscosity so drinks do
	// not fall through to solid+P2b routing.
	if step.CarbsG > 0 && (step.MealMatrixSource == "" || step.MealViscosity <= 0) {
		var linkedTotal, liquidCount int
		liqErr := conn.QueryRow(`
			SELECT COUNT(*),
			       COALESCE(SUM(CASE WHEN LOWER(COALESCE(f.physical_form,'')) = 'liquid' THEN 1 ELSE 0 END), 0)
			FROM meals m
			JOIN meal_food_links l ON l.meal_id = m.id
			JOIN foods f ON f.id = l.food_id
			WHERE datetime(m.timestamp) >= datetime(?) AND datetime(m.timestamp) < datetime(?)`,
			bucketTimeStr, bucketEndStr).Scan(&linkedTotal, &liquidCount)
		if liqErr == nil && linkedTotal > 0 && liquidCount == linkedTotal {
			step.MealViscosity = foodlib.DefaultLiquidViscosity
			step.MealMatrixSource = foodlib.MatrixSourceFormDefault
		}
	}
	if sumCaffeine.Valid && sumCaffeine.Float64 > 0 {
		step.CaffeineMg = sumCaffeine.Float64
	}
	if sumAlcohol.Valid && sumAlcohol.Float64 > 0 {
		step.AlcoholGrams = sumAlcohol.Float64
	}
	if maxConfRank.Valid && (step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 || step.FiberG > 0) {
		switch maxConfRank.Int64 {
		case 2:
			step.MealSourceConfidence = dbschema.MealSourceAIEstimate
		case 1:
			step.MealSourceConfidence = dbschema.MealSourceChainMenuAPI
		default:
			step.MealSourceConfidence = dbschema.MealSourceVerifiedWeighed
		}
	}
	if sumInsulin.Valid {
		step.ActiveInsulin = sumInsulin.Float64
	}
	if activeBasalRate.Valid {
		step.BasalRateUHr = activeBasalRate.Float64
	}
	if sumSteps.Valid && sumSteps.Float64 > 0 {
		step.StepRate = sumSteps.Float64 / 5.0 // steps/min
	}
	if avgHR.Valid && avgHR.Float64 > 0 {
		step.HeartRateBPM = avgHR.Float64
	}
	return step
}

// DeduplicateBolusesInHistory removes near-identical sync-duplicate boluses across
// adjacent 5-minute buckets (e.g. two logs <=5 min apart differing by <=0.15U).
func DeduplicateBolusesInHistory(history []mpc.TimeStep) []mpc.TimeStep {
	if len(history) < 2 {
		return history
	}
	out := make([]mpc.TimeStep, len(history))
	copy(out, history)
	for i := 1; i < len(out); i++ {
		if out[i].ActiveInsulin > 0 && out[i-1].ActiveInsulin > 0 {
			if math.Abs(out[i].ActiveInsulin-out[i-1].ActiveInsulin) <= 0.15 {
				out[i].ActiveInsulin = 0
			}
		}
	}
	return out
}

func mealSourceConfidenceRank(src string) int {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case dbschema.MealSourceAIEstimate:
		return 3
	case dbschema.MealSourceChainMenuAPI:
		return 2
	case dbschema.MealSourceVerifiedWeighed:
		return 1
	default:
		return 0
	}
}

func mergeMealSourceConfidence(a, b string) string {
	if mealSourceConfidenceRank(b) > mealSourceConfidenceRank(a) {
		return dbschema.NormalizeMealSourceConfidence(b)
	}
	if strings.TrimSpace(a) == "" {
		return ""
	}
	return dbschema.NormalizeMealSourceConfidence(a)
}

func spreadMealMacros(history []mpc.TimeStep) []mpc.TimeStep {
	numSteps := len(history)
	if numSteps == 0 {
		return history
	}
	historyWithSpread := make([]mpc.TimeStep, numSteps)
	copy(historyWithSpread, history)

	giWeightedSum := make([]float64, numSteps)
	giCarbWeight := make([]float64, numSteps)
	viscWeightedSum := make([]float64, numSteps)
	viscCarbWeight := make([]float64, numSteps)
	viscMatrixSource := make([]string, numSteps)
	fructWeightedSum := make([]float64, numSteps)
	fructCarbWeight := make([]float64, numSteps)

	for i := 0; i < numSteps; i++ {
		historyWithSpread[i].CarbsG = 0.0
		historyWithSpread[i].FatG = 0.0
		historyWithSpread[i].ProteinG = 0.0
		historyWithSpread[i].SugarsG = 0.0
		historyWithSpread[i].FiberG = 0.0
		historyWithSpread[i].GlycemicIndex = 0.0
		historyWithSpread[i].MealViscosity = 0.0
		historyWithSpread[i].MealMatrixSource = ""
		historyWithSpread[i].MealFructoseShare = 0.0
		historyWithSpread[i].HasMealFructoseShare = false
		historyWithSpread[i].MealSourceConfidence = ""
	}

	for i := 0; i < numSteps; i++ {
		totalMacroMass := history[i].CarbsG + history[i].FatG + history[i].ProteinG + history[i].FiberG
		if totalMacroMass > 0 {
			mealDurationMin := int(math.Max(1.0, math.Ceil(totalMacroMass/22.0)))
			steps := int(math.Ceil(float64(mealDurationMin) / 5.0))
			if steps < 1 {
				steps = 1
			}
			// Cap to remaining buckets so recent large meals conserve 100% of their macros
			// instead of silently losing trailing fractions past the end of the history slice.
			if availSteps := numSteps - i; steps > availSteps {
				steps = availSteps
			}

			carbPerStep := history[i].CarbsG / float64(steps)
			fatPerStep := history[i].FatG / float64(steps)
			proteinPerStep := history[i].ProteinG / float64(steps)
			sugarPerStep := history[i].SugarsG / float64(steps)
			fiberPerStep := history[i].FiberG / float64(steps)

			for j := 0; j < steps && (i+j) < numSteps; j++ {
				historyWithSpread[i+j].CarbsG += carbPerStep
				historyWithSpread[i+j].FatG += fatPerStep
				historyWithSpread[i+j].ProteinG += proteinPerStep
				historyWithSpread[i+j].SugarsG += sugarPerStep
				historyWithSpread[i+j].FiberG += fiberPerStep
				if history[i].GlycemicIndex > 0 && carbPerStep > 0 {
					giWeightedSum[i+j] += history[i].GlycemicIndex * carbPerStep
					giCarbWeight[i+j] += carbPerStep
				}
				if history[i].MealMatrixSource != "" && history[i].MealViscosity > 0 && carbPerStep > 0 {
					viscWeightedSum[i+j] += history[i].MealViscosity * carbPerStep
					viscCarbWeight[i+j] += carbPerStep
					if viscMatrixSource[i+j] == "" {
						viscMatrixSource[i+j] = history[i].MealMatrixSource
					}
				}
				if history[i].HasMealFructoseShare && carbPerStep > 0 {
					fructWeightedSum[i+j] += history[i].MealFructoseShare * carbPerStep
					fructCarbWeight[i+j] += carbPerStep
				}
				historyWithSpread[i+j].MealSourceConfidence = mergeMealSourceConfidence(
					historyWithSpread[i+j].MealSourceConfidence,
					history[i].MealSourceConfidence,
				)
			}
		}
	}

	for k := 0; k < numSteps; k++ {
		if giCarbWeight[k] > 0 {
			historyWithSpread[k].GlycemicIndex = giWeightedSum[k] / giCarbWeight[k]
		}
		if viscCarbWeight[k] > 0 && viscMatrixSource[k] != "" {
			historyWithSpread[k].MealViscosity = viscWeightedSum[k] / viscCarbWeight[k]
			historyWithSpread[k].MealMatrixSource = viscMatrixSource[k]
		}
		if fructCarbWeight[k] > 0 {
			historyWithSpread[k].MealFructoseShare = fructWeightedSum[k] / fructCarbWeight[k]
			historyWithSpread[k].HasMealFructoseShare = true
		}
	}
	return historyWithSpread
}

// EstimateFoodFructoseShare estimates the fructose share of a meal's logged sugars_g
// from its name and ingredients text for catalytic hepatic GK/GKRP activation:
//   - 0.00 for dairy-only items (lactose = glucose + galactose, zero fructose)
//   - 0.55 for fruit/honey/HFCS-heavy items
//   - 0.50 default (sucrose / general sugars)
func EstimateFoodFructoseShare(name, ingredients string) float64 {
	txt := strings.ToLower(name + " " + ingredients)
	isFructHeavy := strings.Contains(txt, "smoothie") ||
		strings.Contains(txt, "powerade") ||
		strings.Contains(txt, "high fructose") ||
		strings.Contains(txt, "honey") ||
		strings.Contains(txt, "fruit") ||
		strings.Contains(txt, "juice") ||
		strings.Contains(txt, "pineapple") ||
		strings.Contains(txt, "berry") ||
		strings.Contains(txt, "banana") ||
		strings.Contains(txt, "apple") ||
		strings.Contains(txt, "grape") ||
		strings.Contains(txt, "soda") ||
		strings.Contains(txt, "corn syrup")
	isDairyOnly := (strings.Contains(txt, "milk") ||
		strings.Contains(txt, "coffee") ||
		strings.Contains(txt, "latte") ||
		strings.Contains(txt, "cheese") ||
		strings.Contains(txt, "yogurt") ||
		strings.Contains(txt, "cream")) &&
		!strings.Contains(txt, "sugar") &&
		!strings.Contains(txt, "syrup") &&
		!isFructHeavy
	if isDairyOnly {
		return 0.00
	}
	if isFructHeavy {
		return 0.55
	}
	return stubbington.DefaultSugarFructoseShare
}

// applyMealFructoseSharesToHistory computes carb-weighted MealFructoseShare per
// 5-minute bucket using a single bulk query over meals (+ optional linked foods).
func applyMealFructoseSharesToHistory(conn *sql.DB, startBucket time.Time, history []mpc.TimeStep, maxEnd time.Time) {
	if conn == nil || len(history) == 0 {
		return
	}
	winEnd := startBucket.UTC().Add(time.Duration(len(history)*5) * time.Minute)
	if !maxEnd.IsZero() && maxEnd.UTC().Before(winEnd) {
		winEnd = maxEnd.UTC()
	}
	wsStr := startBucket.UTC().Format(time.RFC3339)
	weStr := winEnd.UTC().Format(time.RFC3339)

	rows, err := conn.Query(`
		SELECT m.timestamp, m.carbs_g, COALESCE(m.name,''), COALESCE(GROUP_CONCAT(COALESCE(f.ingredients_text,''), ' '), '')
		FROM meals m
		LEFT JOIN meal_food_links l ON l.meal_id = m.id
		LEFT JOIN foods f ON f.id = l.food_id
		WHERE julianday(m.timestamp) >= julianday(?) AND julianday(m.timestamp) < julianday(?)
		GROUP BY m.id`, wsStr, weStr)
	if err != nil {
		// Fallback for minimal unit-test schemas lacking foods / meal_food_links tables.
		rows, err = conn.Query(`
			SELECT timestamp, carbs_g, COALESCE(name,''), ''
			FROM meals
			WHERE julianday(timestamp) >= julianday(?) AND julianday(timestamp) < julianday(?)`, wsStr, weStr)
		if err != nil {
			return
		}
	}
	defer rows.Close()

	type acc struct{ num, den float64 }
	buckets := make([]acc, len(history))
	for rows.Next() {
		var tsStr, name, ingr string
		var carbs float64
		if rows.Scan(&tsStr, &carbs, &name, &ingr) != nil || carbs <= 0 {
			continue
		}
		dt, err := parseFlexibleTimestamp(tsStr)
		if err != nil {
			continue
		}
		idx := int(math.Floor(dt.UTC().Sub(startBucket.UTC()).Minutes() / 5.0))
		if idx < 0 || idx >= len(history) {
			continue
		}
		sh := EstimateFoodFructoseShare(name, ingr)
		buckets[idx].num += sh * carbs
		buckets[idx].den += carbs
	}
	for i, a := range buckets {
		if a.den > 0 {
			history[i].MealFructoseShare = a.num / a.den
			history[i].HasMealFructoseShare = true
		}
	}
}

// applyExtendedBolusesToHistory spreads logged extended-wave boluses (duration_min > 0)
// evenly across overlapping 5-minute buckets as continuous SC infusion (ExtendedInsulinUHr).
// Must run AFTER DeduplicateBolusesInHistory so equal consecutive 5-min wave rates are preserved.
func applyExtendedBolusesToHistory(conn *sql.DB, startBucket time.Time, history []mpc.TimeStep) {
	applyExtendedBolusesToHistoryUntil(conn, startBucket, history, time.Time{})
}

func applyExtendedBolusesToHistoryUntil(conn *sql.DB, startBucket time.Time, history []mpc.TimeStep, maxEnd time.Time) {
	if conn == nil || len(history) == 0 {
		return
	}
	endBucket := startBucket.Add(time.Duration(len(history)*5) * time.Minute)
	if !maxEnd.IsZero() && maxEnd.Before(endBucket) {
		endBucket = maxEnd
	}
	queryStart := startBucket.Add(-12 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	queryEnd := endBucket.UTC().Format("2006-01-02 15:04:05")

	rows, err := conn.Query(
		`SELECT timestamp, units, COALESCE(duration_min, 0)
		 FROM insulin_doses
		 WHERE units > 0 AND COALESCE(duration_min, 0) > 0 AND LOWER(COALESCE(type,'')) != 'basal'
		 AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		queryStart, queryEnd,
	)
	if err != nil {
		return
	}
	defer rows.Close()

	for rows.Next() {
		var tsStr string
		var units float64
		var durMin int
		if scanErr := rows.Scan(&tsStr, &units, &durMin); scanErr != nil {
			continue
		}
		if units <= 0 || durMin <= 0 {
			continue
		}
		ts, parseErr := parseFlexibleTimestamp(tsStr)
		if parseErr != nil {
			continue
		}
		ts = ts.UTC()
		waveEnd := ts.Add(time.Duration(durMin) * time.Minute)
		rateUHr := (units / float64(durMin)) * 60.0

		for i := range history {
			bStart := startBucket.Add(time.Duration(i*5) * time.Minute)
			bEnd := bStart.Add(5 * time.Minute)
			if !maxEnd.IsZero() && bEnd.After(maxEnd) {
				bEnd = maxEnd
			}
			if !bEnd.After(bStart) {
				continue
			}
			if !bEnd.After(ts) || !bStart.Before(waveEnd) {
				continue
			}
			overlapStart := bStart
			if ts.After(overlapStart) {
				overlapStart = ts
			}
			overlapEnd := bEnd
			if waveEnd.Before(overlapEnd) {
				overlapEnd = waveEnd
			}
			overlapMin := overlapEnd.Sub(overlapStart).Minutes()
			if overlapMin > 0 {
				history[i].ExtendedInsulinUHr += rateUHr * (overlapMin / 5.0)
			}
		}
	}
}

// FetchHistoryIntervals retrieves history data starting from startBucket for numSteps intervals.
func FetchHistoryIntervals(startBucket time.Time, numSteps int) []mpc.TimeStep {
	history := make([]mpc.TimeStep, numSteps)
	if db == nil {
		return history
	}

	lastMealTime := getLastMealTimeBefore(startBucket)
	for i := 0; i < numSteps; i++ {
		bucketTime := startBucket.Add(time.Duration(i*5) * time.Minute)
		history[i] = queryHistoryBucket(db, bucketTime, &lastMealTime)
	}
	reconcileCrossSourceBolusesInHistory(db, startBucket, history, time.Time{})
	applyMealFructoseSharesToHistory(db, startBucket, history, time.Time{})
	deduped := DeduplicateBolusesInHistory(history)
	applyExtendedBolusesToHistory(db, startBucket, deduped)
	applyOP5BasalStatesToHistory(db, startBucket, deduped, time.Time{})
	applyWakeTimesToHistory(db, startBucket, deduped, time.Time{})
	applyRestingHRToHistory(db, startBucket, deduped, time.Time{})
	return deduped
}

// FetchExtendedHistoryFromDB retrieves history for a specific number of hours up to now.
func FetchExtendedHistoryFromDB(hours int) []mpc.TimeStep {
	return FetchExtendedHistoryFromDBAt(hours, time.Now().UTC())
}

// FetchExtendedHistoryFromDBAt retrieves history for a specific number of hours up to the given UTC timestamp.
func FetchExtendedHistoryFromDBAt(hours int, now time.Time) []mpc.TimeStep {
	if db == nil {
		return make([]mpc.TimeStep, 0)
	}

	now = now.UTC()
	startBucket := now.Add(-time.Duration(hours) * time.Hour)

	var firstEventStr sql.NullString
	err := db.QueryRow(`SELECT ts FROM (
		SELECT timestamp AS ts FROM bg_readings
		UNION ALL
		SELECT timestamp AS ts FROM insulin_doses
		UNION ALL
		SELECT timestamp AS ts FROM meals
	) ORDER BY datetime(ts) ASC LIMIT 1`).Scan(&firstEventStr)
	if err == nil && firstEventStr.Valid {
		if firstEvent, err := parseFlexibleTimestamp(firstEventStr.String); err == nil && firstEvent.After(startBucket) {
			startBucket = firstEvent
		}
	}

	startBucket = startBucket.Truncate(5 * time.Minute)

	totalDuration := now.Sub(startBucket)
	numSteps := int(math.Ceil(totalDuration.Minutes() / 5))
	if numSteps <= 0 {
		return make([]mpc.TimeStep, 0)
	}

	// Enforce a strict upper bound just past now (at SQLite 1s datetime granularity)
	// so future-scheduled events (e.g. a +20m pre-bolus meal or delayed split) are never
	// swallowed into a partial trailing 5-minute history bucket.
	nowCutoff := now.UTC().Truncate(time.Second).Add(time.Second)

	history := make([]mpc.TimeStep, numSteps)
	lastMealTime := getLastMealTimeBefore(startBucket)
	for i := 0; i < numSteps; i++ {
		bucketTime := startBucket.Add(time.Duration(i*5) * time.Minute)
		bucketEnd := bucketTime.Add(5 * time.Minute)
		if bucketEnd.After(nowCutoff) {
			bucketEnd = nowCutoff
		}
		history[i] = queryHistoryBucketRange(db, bucketTime, bucketEnd, &lastMealTime)
	}

	// Second pass: Reconcile cross-source boluses across bucket boundaries, deduplicate
	// adjacent discrete sync-duplicate boluses, spread macros, then spread extended-wave
	// boluses so equal 5-min wave buckets are preserved intact.
	reconcileCrossSourceBolusesInHistory(db, startBucket, history, nowCutoff)
	applyMealFructoseSharesToHistory(db, startBucket, history, nowCutoff)
	out := spreadMealMacros(DeduplicateBolusesInHistory(history))
	applyExtendedBolusesToHistoryUntil(db, startBucket, out, nowCutoff)
	applyOP5BasalStatesToHistory(db, startBucket, out, nowCutoff)
	applyWakeTimesToHistory(db, startBucket, out, nowCutoff)
	applyRestingHRToHistory(db, startBucket, out, nowCutoff)
	return out
}

// op5BasalStatePriority ranks overlapping OP5 basal state intervals when
// mapping them onto a 5-minute replay bucket (automated_max > automated_suspend > automated > manual).
func op5BasalStatePriority(state string) int {
	switch state {
	case "automated_max":
		return 4
	case "automated_suspend":
		return 3
	case "automated":
		return 2
	case "limited":
		return 1
	case "manual":
		return 1
	default:
		return 0
	}
}

func applyOP5BasalStatesToHistory(conn *sql.DB, startBucket time.Time, history []mpc.TimeStep, maxEnd time.Time) {
	if conn == nil || len(history) == 0 {
		return
	}
	endBucket := startBucket.Add(time.Duration(len(history)*5) * time.Minute)
	if !maxEnd.IsZero() && maxEnd.Before(endBucket) {
		endBucket = maxEnd
	}
	queryStart := startBucket.UTC().Format("2006-01-02 15:04:05")
	queryEnd := endBucket.UTC().Format("2006-01-02 15:04:05")
	rows, err := conn.Query(
		`SELECT start_ts, end_ts, state FROM op5_basal_states
		 WHERE datetime(end_ts) > datetime(?) AND datetime(start_ts) < datetime(?)
		 ORDER BY datetime(start_ts) ASC`,
		queryStart, queryEnd,
	)
	if err != nil {
		return
	}
	defer rows.Close()

	priorities := make([]int, len(history))
	daysWithOP5Data := make(map[string]bool)
	for rows.Next() {
		var startStr, endStr, state string
		if scanErr := rows.Scan(&startStr, &endStr, &state); scanErr != nil {
			continue
		}
		prio := op5BasalStatePriority(state)
		if prio == 0 {
			continue
		}
		sTS, err1 := parseFlexibleTimestamp(startStr)
		eTS, err2 := parseFlexibleTimestamp(endStr)
		if err1 != nil || err2 != nil || !eTS.After(sTS) {
			continue
		}
		sTS, eTS = sTS.UTC(), eTS.UTC()
		firstDay := time.Date(sTS.Year(), sTS.Month(), sTS.Day(), 0, 0, 0, 0, time.UTC)
		lastDay := time.Date(eTS.Add(-time.Nanosecond).Year(), eTS.Add(-time.Nanosecond).Month(), eTS.Add(-time.Nanosecond).Day(), 0, 0, 0, 0, time.UTC)
		for d := firstDay; !d.After(lastDay); d = d.AddDate(0, 0, 1) {
			daysWithOP5Data[d.Format("2006-01-02")] = true
		}
		firstIdx := int(math.Floor(sTS.Sub(startBucket).Minutes() / 5.0))
		if firstIdx < 0 {
			firstIdx = 0
		}
		lastIdx := int(math.Ceil(eTS.Sub(startBucket).Minutes() / 5.0))
		if lastIdx > len(history) {
			lastIdx = len(history)
		}
		for i := firstIdx; i < lastIdx; i++ {
			bStart := startBucket.Add(time.Duration(i*5) * time.Minute)
			bEnd := bStart.Add(5 * time.Minute)
			if !bEnd.After(sTS) || !bStart.Before(eTS) {
				continue
			}
			if prio > priorities[i] {
				priorities[i] = prio
				history[i].OP5BasalState = state
			}
		}
	}

	// Also mark days where Glooko reports essentially pure Manual Mode (>=95% manual,
	// <=5% auto) so days without basalBarAutomated* rows fall back to flat programmed
	// basal. Mixed days only backfill interior gaps before MAX(end_ts) — unsynced
	// tails past the last synced OP5 bar stay "" for SmartAdjust estimation.
	pureManualDays := make(map[string]bool)
	if dayRows, dErr := conn.Query(
		`SELECT day_date FROM glooko_daily_insulin WHERE manual_mode_pct >= 95.0 AND auto_mode_pct <= 5.0 AND day_date >= ? AND day_date <= ?`,
		startBucket.UTC().Format("2006-01-02"),
		endBucket.UTC().Format("2006-01-02"),
	); dErr == nil {
		for dayRows.Next() {
			var d string
			if dayRows.Scan(&d) == nil && d != "" {
				pureManualDays[d] = true
			}
		}
		dayRows.Close()
	}

	var maxSyncedOP5End time.Time
	if len(daysWithOP5Data) > 0 {
		var maxEndStr sql.NullString
		if err := conn.QueryRow(`SELECT MAX(end_ts) FROM op5_basal_states`).Scan(&maxEndStr); err == nil && maxEndStr.Valid && maxEndStr.String != "" {
			if t, perr := parseFlexibleTimestamp(maxEndStr.String); perr == nil {
				maxSyncedOP5End = t.UTC()
			}
		}
	}

	if len(daysWithOP5Data) > 0 || len(pureManualDays) > 0 {
		for i := range history {
			if history[i].OP5BasalState != "" {
				continue
			}
			bStart := startBucket.Add(time.Duration(i*5) * time.Minute).UTC()
			dayStr := bStart.Format("2006-01-02")
			if pureManualDays[dayStr] {
				history[i].OP5BasalState = "manual"
			} else if daysWithOP5Data[dayStr] && !maxSyncedOP5End.IsZero() && bStart.Before(maxSyncedOP5End) {
				history[i].OP5BasalState = "manual"
			}
		}
	}
}

// applyWakeTimesToHistory populates HasWakeTime and MinutesSinceWake on each
// 5-minute replay bucket from sleep_sessions so MAP calibration and trainer
// receive Feet-on-the-Floor forcing identically to EnKF and Case Studies.
func applyWakeTimesToHistory(conn *sql.DB, startBucket time.Time, history []mpc.TimeStep, maxEnd time.Time) {
	if conn == nil || len(history) == 0 {
		return
	}
	endBucket := startBucket.Add(time.Duration(len(history)*5) * time.Minute)
	if !maxEnd.IsZero() && maxEnd.Before(endBucket) {
		endBucket = maxEnd
	}
	sleepSessions := QuerySleepSessionsForReplay(conn, startBucket, endBucket)
	if len(sleepSessions) == 0 {
		return
	}
	localLoc := defaultResidualLocation()
	for i := range history {
		bStart := startBucket.Add(time.Duration(i*5) * time.Minute).UTC()
		if wakeTS := ResolveDailyWakeTimeFromSessions(sleepSessions, bStart, localLoc); wakeTS != nil {
			history[i].HasWakeTime = true
			history[i].MinutesSinceWake = bStart.Sub(*wakeTS).Minutes()
		}
	}
}

const restingHRLookbackDays = 14

type dailyRHRRow struct {
	dateLocal string
	rhrBPM    float64
}

type overnightHRSample struct {
	tsUTC time.Time
	hrBPM float64
}

func medianFloat64Slice(vals []float64) float64 {
	n := len(vals)
	if n == 0 {
		return 0
	}
	cp := make([]float64, n)
	copy(cp, vals)
	sort.Float64s(cp)
	if n%2 == 1 {
		return cp[n/2]
	}
	return 0.5 * (cp[n/2-1] + cp[n/2])
}

func queryDailyRHRRows(conn *sql.DB, startDateLocal, endDateLocal string) []dailyRHRRow {
	if conn == nil {
		return nil
	}
	rows, err := conn.Query(
		`SELECT date_local, resting_hr_bpm FROM daily_resting_heart_rate
		 WHERE resting_hr_bpm > 0 AND date_local >= ? AND date_local <= ?
		 ORDER BY date_local ASC`,
		startDateLocal, endDateLocal,
	)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []dailyRHRRow
	for rows.Next() {
		var d string
		var v float64
		if rows.Scan(&d, &v) == nil && v > 0 && d != "" {
			out = append(out, dailyRHRRow{dateLocal: d, rhrBPM: v})
		}
	}
	return out
}

func queryOvernightHRSamples(conn *sql.DB, startUTC, endUTC time.Time, loc *time.Location) []overnightHRSample {
	if conn == nil {
		return nil
	}
	rows, err := conn.Query(
		`SELECT timestamp, heart_rate_bpm FROM activity_data
		 WHERE heart_rate_bpm > 0 AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) <= datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		startUTC.UTC().Format("2006-01-02 15:04:05"),
		endUTC.UTC().Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []overnightHRSample
	for rows.Next() {
		var tsStr string
		var v float64
		if rows.Scan(&tsStr, &v) != nil || v <= 0 {
			continue
		}
		ts, parseErr := parseFlexibleTimestamp(tsStr)
		if parseErr != nil {
			continue
		}
		h := ts.In(loc).Hour()
		if h >= 1 && h < 5 {
			out = append(out, overnightHRSample{tsUTC: ts.UTC(), hrBPM: v})
		}
	}
	return out
}

func causalRestingHRAt(bStartUTC time.Time, loc *time.Location, dailyRows []dailyRHRRow, dailyIdx *int, overnight []overnightHRSample, overnightEnd *int, overnightStart *int) float64 {
	bLocal := bStartUTC.In(loc)
	bDate := bLocal.Format("2006-01-02")
	minDate := bLocal.AddDate(0, 0, -restingHRLookbackDays).Format("2006-01-02")

	for *dailyIdx < len(dailyRows) && dailyRows[*dailyIdx].dateLocal <= bDate {
		*dailyIdx++
	}
	if *dailyIdx > 0 {
		cand := dailyRows[*dailyIdx-1]
		if cand.dateLocal >= minDate && cand.rhrBPM > 0 {
			return stubbington.ClampRestingHRBPM(cand.rhrBPM)
		}
	}

	windowStart := bStartUTC.Add(-restingHRLookbackDays * 24 * time.Hour)
	for *overnightEnd < len(overnight) && !overnight[*overnightEnd].tsUTC.After(bStartUTC) {
		*overnightEnd++
	}
	for *overnightStart < *overnightEnd && overnight[*overnightStart].tsUTC.Before(windowStart) {
		*overnightStart++
	}
	if *overnightEnd > *overnightStart {
		vals := make([]float64, 0, *overnightEnd-*overnightStart)
		for k := *overnightStart; k < *overnightEnd; k++ {
			vals = append(vals, overnight[k].hrBPM)
		}
		if med := medianFloat64Slice(vals); med > 0 {
			return stubbington.ClampRestingHRBPM(med)
		}
	}
	return stubbington.DefaultRestingHRBPM
}

// ResolveCausalRestingHR computes the strictly causal resting HR baseline (bpm) at atUTC
// using only data on or before atUTC: prefers daily_resting_heart_rate within the prior
// 14 local days, then falls back to the 14-day overnight (01:00–05:00 local) median from
// activity_data, clamped to [50, 90] bpm, defaulting to 68.0 bpm.
func ResolveCausalRestingHR(conn *sql.DB, atUTC time.Time, loc *time.Location) float64 {
	if loc == nil {
		loc = defaultResidualLocation()
	}
	if conn == nil {
		return stubbington.DefaultRestingHRBPM
	}
	at := atUTC.UTC()
	atLocal := at.In(loc)
	startDate := atLocal.AddDate(0, 0, -restingHRLookbackDays).Format("2006-01-02")
	endDate := atLocal.Format("2006-01-02")
	dailyRows := queryDailyRHRRows(conn, startDate, endDate)
	overnight := queryOvernightHRSamples(conn, at.Add(-restingHRLookbackDays*24*time.Hour), at, loc)
	di, os, oe := 0, 0, 0
	return causalRestingHRAt(at, loc, dailyRows, &di, overnight, &oe, &os)
}

func applyRestingHRToHistory(conn *sql.DB, startBucket time.Time, history []mpc.TimeStep, maxEnd time.Time) {
	if conn == nil || len(history) == 0 {
		return
	}
	localLoc := defaultResidualLocation()
	startUTC := startBucket.UTC()
	endUTC := startUTC.Add(time.Duration(len(history)*5) * time.Minute)
	if !maxEnd.IsZero() && maxEnd.UTC().Before(endUTC) {
		endUTC = maxEnd.UTC()
	}
	startDate := startUTC.In(localLoc).AddDate(0, 0, -restingHRLookbackDays).Format("2006-01-02")
	endDate := endUTC.In(localLoc).Format("2006-01-02")
	dailyRows := queryDailyRHRRows(conn, startDate, endDate)
	overnight := queryOvernightHRSamples(conn, startUTC.Add(-restingHRLookbackDays*24*time.Hour), endUTC, localLoc)
	di, os, oe := 0, 0, 0
	for i := range history {
		bStart := startUTC.Add(time.Duration(i*5) * time.Minute)
		history[i].RestingHRBPM = causalRestingHRAt(bStart, localLoc, dailyRows, &di, overnight, &oe, &os)
	}
}

// UpcomingEventsSummary summarizes future-scheduled meals/boluses and active extended
// waves not yet delivered at `now`, for UI display and clinical sanity checks.
type UpcomingEventsSummary struct {
	UpcomingCarbsG float64
	NextMealInMin  int
	UpcomingBolusU float64
	NextBolusInMin int
}

// historyCoverageEnd returns the exact exclusive UTC boundary [start, coveredUntil)
// already ingested by FetchExtendedHistoryFromDBAt, preventing any gap or double-counting
// between historical replay and forward future-schedule injection.
func historyCoverageEnd(history []mpc.TimeStep, now time.Time) time.Time {
	nowCutoff := now.UTC().Truncate(time.Second).Add(time.Second)
	if len(history) == 0 {
		return nowCutoff
	}
	lastTS, err := parseFlexibleTimestamp(history[len(history)-1].Timestamp)
	if err != nil {
		return nowCutoff
	}
	lastEnd := lastTS.UTC().Add(5 * time.Minute)
	if lastEnd.Before(nowCutoff) {
		return lastEnd
	}
	return nowCutoff
}

// QueryFutureSchedule queries SQLite for all future-scheduled meals, discrete boluses,
// and future or in-progress extended square waves falling in [historyCoveredUntil, now+horizonMin).
func QueryFutureSchedule(conn *sql.DB, historyCoveredUntil, now time.Time, horizonMin int) (*mpc.FutureSchedule, UpcomingEventsSummary) {
	sched := &mpc.FutureSchedule{}
	var summary UpcomingEventsSummary
	if conn == nil || horizonMin <= 0 {
		return sched, summary
	}

	now = now.UTC()
	if historyCoveredUntil.IsZero() {
		historyCoveredUntil = now.Truncate(time.Second).Add(time.Second)
	}
	horizonEnd := now.Add(time.Duration(horizonMin) * time.Minute)
	startStr := historyCoveredUntil.UTC().Format("2006-01-02 15:04:05")
	endStr := horizonEnd.UTC().Format("2006-01-02 15:04:05")

	// 1. Scheduled meals
	mealRows, err := conn.Query(
		`SELECT timestamp, carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index, COALESCE(caffeine_mg, 0.0), COALESCE(alcohol_grams, 0.0)
		 FROM meals
		 WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		startStr, endStr,
	)
	if err == nil {
		defer mealRows.Close()
		for mealRows.Next() {
			var tsStr string
			var carbs, fat, protein, sugar, fiber, gi, caffeineMg, alcoholGrams float64
			if scanErr := mealRows.Scan(&tsStr, &carbs, &fat, &protein, &sugar, &fiber, &gi, &caffeineMg, &alcoholGrams); scanErr != nil {
				continue
			}
			if carbs+fat+protein+fiber+caffeineMg+alcoholGrams <= 0 {
				continue
			}
			ts, parseErr := parseFlexibleTimestamp(tsStr)
			if parseErr != nil {
				continue
			}
			ts = ts.UTC()
			offsetMin := int(math.Round(ts.Sub(now).Minutes()))
			if offsetMin < 0 {
				offsetMin = 0
			}
			sched.Meals = append(sched.Meals, mpc.ScheduledMeal{
				OffsetMin:     offsetMin,
				CarbsG:        carbs,
				SugarsG:       sugar,
				FatG:          fat,
				ProteinG:      protein,
				FiberG:        fiber,
				GlycemicIndex: gi,
				CaffeineMg:    caffeineMg,
				AlcoholGrams:  alcoholGrams,
			})
			if ts.After(now) {
				summary.UpcomingCarbsG += carbs
				if carbs > 0 {
					inMin := int(math.Round(ts.Sub(now).Minutes()))
					if inMin < 1 {
						inMin = 1
					}
					if summary.NextMealInMin == 0 || inMin < summary.NextMealInMin {
						summary.NextMealInMin = inMin
					}
				}
			}
		}
	}

	// 2. Scheduled discrete rapid boluses (with same adjacent-5m/0.15U sync-duplicate guard;
	// MDI rows are never collapsed since they have no cross-source Glooko echo).
	hasMode := true
	insRows, err := conn.Query(
		`SELECT timestamp, units, COALESCE(delivery_mode, '')
		 FROM insulin_doses
		 WHERE units > 0 AND COALESCE(duration_min, 0) = 0 AND LOWER(COALESCE(type,'')) != 'basal'
		 AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		startStr, endStr,
	)
	if err != nil && strings.Contains(err.Error(), "no such column") {
		hasMode = false
		insRows, err = conn.Query(
			`SELECT timestamp, units
			 FROM insulin_doses
			 WHERE units > 0 AND COALESCE(duration_min, 0) = 0 AND LOWER(COALESCE(type,'')) != 'basal'
			 AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
			 ORDER BY datetime(timestamp) ASC`,
			startStr, endStr,
		)
	}
	if err == nil {
		defer insRows.Close()
		var prevTS time.Time
		var prevUnits float64
		var prevMode string
		hasPrev := false
		for insRows.Next() {
			var tsStr, deliveryMode string
			var units float64
			var scanErr error
			if hasMode {
				scanErr = insRows.Scan(&tsStr, &units, &deliveryMode)
			} else {
				scanErr = insRows.Scan(&tsStr, &units)
			}
			if scanErr != nil {
				continue
			}
			ts, parseErr := parseFlexibleTimestamp(tsStr)
			if parseErr != nil {
				continue
			}
			ts = ts.UTC()
			isMDI := deliveryMode == string(delivery.ModalityMDI) || prevMode == string(delivery.ModalityMDI)
			if !isMDI && hasPrev && ts.Sub(prevTS) <= 5*time.Minute && math.Abs(units-prevUnits) <= 0.15 {
				continue
			}
			prevTS = ts
			prevUnits = units
			prevMode = deliveryMode
			hasPrev = true

			offsetMin := int(math.Round(ts.Sub(now).Minutes()))
			if offsetMin < 0 {
				offsetMin = 0
			}
			sched.Boluses = append(sched.Boluses, mpc.ScheduledBolus{
				OffsetMin:   offsetMin,
				DurationMin: 0,
				Units:       units,
			})
			if ts.After(now) {
				summary.UpcomingBolusU += units
				inMin := int(math.Round(ts.Sub(now).Minutes()))
				if inMin < 1 {
					inMin = 1
				}
				if summary.NextBolusInMin == 0 || inMin < summary.NextBolusInMin {
					summary.NextBolusInMin = inMin
				}
			}
		}
	}

	// 3. Future or in-progress extended square waves (remaining portion >= historyCoveredUntil)
	waveStartStr := now.Add(-12 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	waveRows, err := conn.Query(
		`SELECT timestamp, units, COALESCE(duration_min, 0)
		 FROM insulin_doses
		 WHERE units > 0 AND COALESCE(duration_min, 0) > 0 AND LOWER(COALESCE(type,'')) != 'basal'
		 AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		waveStartStr, endStr,
	)
	if err == nil {
		defer waveRows.Close()
		for waveRows.Next() {
			var tsStr string
			var units float64
			var durMin int
			if scanErr := waveRows.Scan(&tsStr, &units, &durMin); scanErr != nil {
				continue
			}
			if units <= 0 || durMin <= 0 {
				continue
			}
			ts, parseErr := parseFlexibleTimestamp(tsStr)
			if parseErr != nil {
				continue
			}
			ts = ts.UTC()
			waveEnd := ts.Add(time.Duration(durMin) * time.Minute)
			if !waveEnd.After(historyCoveredUntil) {
				continue
			}

			effStart := ts
			if historyCoveredUntil.After(effStart) {
				effStart = historyCoveredUntil
			}
			remDur := waveEnd.Sub(effStart).Minutes()
			remMin := int(math.Round(remDur))
			if remMin <= 0 {
				continue
			}
			remUnits := units * (remDur / float64(durMin))
			offsetMin := int(math.Round(effStart.Sub(now).Minutes()))
			if offsetMin < 0 {
				offsetMin = 0
			}
			sched.Boluses = append(sched.Boluses, mpc.ScheduledBolus{
				OffsetMin:   offsetMin,
				DurationMin: remMin,
				Units:       remUnits,
			})

			if ts.After(now) {
				summary.UpcomingBolusU += units
				inMin := int(math.Round(ts.Sub(now).Minutes()))
				if inMin < 1 {
					inMin = 1
				}
				if summary.NextBolusInMin == 0 || inMin < summary.NextBolusInMin {
					summary.NextBolusInMin = inMin
				}
			} else if waveEnd.After(now) {
				summary.UpcomingBolusU += units * (waveEnd.Sub(now).Minutes() / float64(durMin))
			}
		}
	}

	summary.UpcomingCarbsG = math.Round(summary.UpcomingCarbsG*10.0) / 10.0
	summary.UpcomingBolusU = math.Round(summary.UpcomingBolusU*100.0) / 100.0
	if summary.UpcomingBolusU < 0.05 {
		summary.UpcomingBolusU = 0
	}
	return sched, summary
}

func normalizeMealFoodLinks(links []MealFoodLink, foodIDs []int) []MealFoodLink {
	if len(links) > 0 {
		out := make([]MealFoodLink, 0, len(links))
		for _, l := range links {
			if l.FoodID <= 0 {
				continue
			}
			srv := l.Servings
			if srv <= 0 || math.IsNaN(srv) || math.IsInf(srv, 0) {
				srv = 1.0
			}
			out = append(out, MealFoodLink{FoodID: l.FoodID, Servings: srv})
		}
		return out
	}
	if len(foodIDs) == 0 {
		return nil
	}
	out := make([]MealFoodLink, 0, len(foodIDs))
	for _, id := range foodIDs {
		if id > 0 {
			out = append(out, MealFoodLink{FoodID: id, Servings: 1.0})
		}
	}
	return out
}

func nullFloat64Ptr(v *float64) sql.NullFloat64 {
	if v == nil {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: *v, Valid: true}
}

func nullTrimmedString(s string) sql.NullString {
	t := strings.TrimSpace(s)
	if t == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: t, Valid: true}
}

func LogMealWithFoods(ts time.Time, name string, carbs, fat, protein, sugar, fiber float64, glycemicIndex int, links []MealFoodLink) (int64, error) {
	return LogMealWithFoodsAndForcing(ts, name, carbs, fat, protein, sugar, fiber, glycemicIndex, 0.0, 0.0, links)
}

func LogMealWithFoodsAndCaffeine(ts time.Time, name string, carbs, fat, protein, sugar, fiber float64, glycemicIndex int, caffeineMg float64, links []MealFoodLink) (int64, error) {
	return LogMealWithFoodsAndForcing(ts, name, carbs, fat, protein, sugar, fiber, glycemicIndex, caffeineMg, 0.0, links)
}

func LogMealWithFoodsAndForcing(ts time.Time, name string, carbs, fat, protein, sugar, fiber float64, glycemicIndex int, caffeineMg, alcoholGrams float64, links []MealFoodLink) (int64, error) {
	return LogMealWithFoodsForcingAndConfidence(ts, name, carbs, fat, protein, sugar, fiber, glycemicIndex, caffeineMg, alcoholGrams, dbschema.MealSourceVerifiedWeighed, links)
}

func LogMealWithFoodsForcingAndConfidence(ts time.Time, name string, carbs, fat, protein, sugar, fiber float64, glycemicIndex int, caffeineMg, alcoholGrams float64, sourceConfidence string, links []MealFoodLink) (int64, error) {
	return LogMealWithFoodsForcingConfidenceAndMatrix(ts, name, carbs, fat, protein, sugar, fiber, glycemicIndex, caffeineMg, alcoholGrams, sourceConfidence, links, nil)
}

func LogMealWithFoodsForcingConfidenceAndMatrix(ts time.Time, name string, carbs, fat, protein, sugar, fiber float64, glycemicIndex int, caffeineMg, alcoholGrams float64, sourceConfidence string, links []MealFoodLink, matrixOverride *foodlib.FoodMatrixSnapshot) (int64, error) {
	sourceConfidence = dbschema.NormalizeMealSourceConfidence(sourceConfidence)
	conn := getDB()
	if conn == nil {
		return 0, fmt.Errorf("database unavailable")
	}
	if math.IsNaN(caffeineMg) || math.IsInf(caffeineMg, 0) || caffeineMg < 0 {
		caffeineMg = 0
	}
	if math.IsNaN(alcoholGrams) || math.IsInf(alcoholGrams, 0) || alcoholGrams < 0 {
		alcoholGrams = 0
	}

	// Snapshot Food Matrix fields from linked Food Library items before inserting
	// so logged meals and meal_food_links remain immutable if foods are edited later.
	type linkedSnap struct {
		foodlib.MealMatrixComponent
		snap foodlib.FoodMatrixSnapshot
	}
	linkSnapshots := make(map[int]linkedSnap)
	var components []foodlib.MealMatrixComponent
	for _, link := range links {
		if link.FoodID <= 0 {
			continue
		}
		servings := link.Servings
		if servings <= 0 || math.IsNaN(servings) || math.IsInf(servings, 0) {
			servings = 1.0
		}
		cached, seen := linkSnapshots[link.FoodID]
		if !seen {
			var lag, coup, visc sql.NullFloat64
			var ing, msrc, physForm sql.NullString
			var fc, ff, fp float64
			qErr := conn.QueryRow(`
				SELECT carbs_g, fat_g, protein_g, COALESCE(physical_form,''), solid_lag_min, matrix_coupling, viscosity, ingredients_text, matrix_source
				FROM foods WHERE id = ?`, link.FoodID,
			).Scan(&fc, &ff, &fp, &physForm, &lag, &coup, &visc, &ing, &msrc)
			if qErr == nil {
				comp := foodlib.MealMatrixComponent{
					CarbsG:       fc,
					FatG:         ff,
					ProteinG:     fp,
					PhysicalForm: strings.TrimSpace(physForm.String),
				}
				var fs foodlib.FoodMatrixSnapshot
				if lag.Valid {
					v := lag.Float64
					comp.SolidLagMin = &v
					fs.SolidLagMin = &v
				}
				if coup.Valid {
					v := coup.Float64
					comp.MatrixCoupling = &v
					fs.MatrixCoupling = &v
				}
				if visc.Valid {
					v := visc.Float64
					comp.Viscosity = &v
					fs.Viscosity = &v
				}
				if ing.Valid {
					comp.IngredientsText = strings.TrimSpace(ing.String)
					fs.IngredientsText = comp.IngredientsText
				}
				if msrc.Valid {
					comp.MatrixSource = strings.TrimSpace(msrc.String)
					fs.MatrixSource = comp.MatrixSource
				}
				cached = linkedSnap{MealMatrixComponent: comp, snap: fs}
				linkSnapshots[link.FoodID] = cached
			}
		}
		if cached.CarbsG > 0 || cached.FatG > 0 || cached.ProteinG > 0 ||
			cached.SolidLagMin != nil || cached.MatrixCoupling != nil || cached.Viscosity != nil ||
			cached.IngredientsText != "" || cached.MatrixSource != "" {
			c := cached.MealMatrixComponent
			c.Servings = servings
			components = append(components, c)
		}
	}
	mealSnap := foodlib.ComputeWeightedMealMatrixSnapshot(components)
	if mealSnap.SolidLagMin == nil && mealSnap.MatrixCoupling == nil && mealSnap.Viscosity == nil &&
		matrixOverride != nil &&
		(matrixOverride.SolidLagMin != nil || matrixOverride.MatrixCoupling != nil || matrixOverride.Viscosity != nil) {
		var lagIn, coupIn, viscIn float64
		if matrixOverride.SolidLagMin != nil {
			lagIn = *matrixOverride.SolidLagMin
		}
		if matrixOverride.MatrixCoupling != nil {
			coupIn = *matrixOverride.MatrixCoupling
		}
		if matrixOverride.Viscosity != nil {
			viscIn = *matrixOverride.Viscosity
		}
		lag, coup, visc := foodlib.ClampFoodMatrixForMacros(lagIn, coupIn, viscIn, foodlib.FoodMatrixInput{
			Name:     name,
			CarbsG:   carbs,
			SugarG:   sugar,
			FatG:     fat,
			ProteinG: protein,
			FiberG:   fiber,
		})
		if matrixOverride.SolidLagMin != nil {
			v := lag
			mealSnap.SolidLagMin = &v
		}
		if matrixOverride.MatrixCoupling != nil {
			v := coup
			mealSnap.MatrixCoupling = &v
		}
		if matrixOverride.Viscosity != nil {
			v := visc
			mealSnap.Viscosity = &v
		}
		src := foodlib.NormalizeMatrixSource(matrixOverride.MatrixSource)
		if src == "" {
			src = foodlib.MatrixSourceLLMNameOnly
		}
		mealSnap.MatrixSource = src
	}

	for attempt := 0; attempt < 2; attempt++ {
		result, err := conn.Exec(`
			INSERT INTO meals (
				timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index, caffeine_mg, alcohol_grams, source_confidence,
				solid_lag_min, matrix_coupling, viscosity, ingredients_text, matrix_source
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			ts, name, carbs, fat, protein, sugar, fiber, glycemicIndex, caffeineMg, alcoholGrams, sourceConfidence,
			nullFloat64Ptr(mealSnap.SolidLagMin),
			nullFloat64Ptr(mealSnap.MatrixCoupling),
			nullFloat64Ptr(mealSnap.Viscosity),
			nullTrimmedString(mealSnap.IngredientsText),
			nullTrimmedString(mealSnap.MatrixSource),
		)
		if err != nil {
			log.Printf("[LogMeal] FAILED to insert %s (%.0fg carbs): %v", name, carbs, err)
			if attempt == 0 {
				log.Printf("[LogMeal] Attempting DB reconnect and retry...")
				dbMu.Lock()
				reconnectDB()
				conn = db
				dbMu.Unlock()
				continue
			}
			return 0, err
		}

		// Verify the write actually persisted
		insertedID, _ := result.LastInsertId()
		var verifyID int64
		verifyErr := conn.QueryRow(`SELECT id FROM meals WHERE id = ?`, insertedID).Scan(&verifyID)
		if verifyErr != nil {
			log.Printf("[LogMeal] CRITICAL: Write appeared to succeed (id=%d) but verification read failed: %v", insertedID, verifyErr)
			if attempt == 0 {
				log.Printf("[LogMeal] Attempting DB reconnect and retry...")
				dbMu.Lock()
				reconnectDB()
				conn = db
				dbMu.Unlock()
				continue
			}
			return 0, fmt.Errorf("meal write verification failed: %w", verifyErr)
		}

		for _, link := range links {
			if link.FoodID <= 0 {
				continue
			}
			servings := link.Servings
			if servings <= 0 || math.IsNaN(servings) || math.IsInf(servings, 0) {
				servings = 1.0
			}
			ls := linkSnapshots[link.FoodID].snap
			if _, linkErr := conn.Exec(`
				INSERT INTO meal_food_links (
					meal_id, food_id, servings,
					solid_lag_min, matrix_coupling, viscosity, ingredients_text, matrix_source
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				verifyID, link.FoodID, servings,
				nullFloat64Ptr(ls.SolidLagMin),
				nullFloat64Ptr(ls.MatrixCoupling),
				nullFloat64Ptr(ls.Viscosity),
				nullTrimmedString(ls.IngredientsText),
				nullTrimmedString(ls.MatrixSource),
			); linkErr != nil {
				log.Printf("[LogMeal] Warning: failed inserting meal_food_links (meal=%d, food=%d): %v", verifyID, link.FoodID, linkErr)
			}
		}

		log.Printf("[LogMeal] Recorded %s (%.0fg carbs, %.0fg fat, %.0fg protein) [verified id=%d] at %s", name, carbs, fat, protein, verifyID, ts.Format(time.RFC3339))
		return verifyID, nil
	}
	return 0, fmt.Errorf("meal write failed after retry")
}

func LogMealWithTime(ts time.Time, name string, carbs, fat, protein, sugar, fiber float64, glycemicIndex int) error {
	_, err := LogMealWithFoods(ts, name, carbs, fat, protein, sugar, fiber, glycemicIndex, nil)
	return err
}

func LogMeal(name string, carbs, fat, protein, sugar, fiber float64, glycemicIndex int) error {
	return LogMealWithTime(time.Now().UTC(), name, carbs, fat, protein, sugar, fiber, glycemicIndex)
}

func GetMeals() ([]Meal, error) {
	conn := getDB()
	if conn == nil {
		return nil, nil
	}

	rows, err := conn.Query(`SELECT ` + mealSelectCols + ` FROM meals ORDER BY datetime(timestamp) DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var meals []Meal
	for rows.Next() {
		var m Meal
		if err := scanMealRow(rows, &m); err != nil {
			return nil, err
		}
		meals = append(meals, m)
	}
	return meals, nil
}

func UpdateMeal(id int, timestamp time.Time, name string, carbs, fat, protein, sugar, fiber float64) error {
	existing, err := GetMealByID(id)
	if err != nil {
		return err
	}
	_, _, err = UpdateMealFull(id, timestamp, name, carbs, fat, protein, sugar, fiber, existing.GlycemicIndex)
	return err
}

func DeleteMeal(id int) error {
	_, err := DeleteMealByID(id)
	return err
}

type SiteChangeRecord struct {
	ID        int       `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Location  string    `json:"location"`
	Notes     string    `json:"notes"`
}

func LogSiteChange(timestamp time.Time, location string, notes string) error {
	dbMu.Lock()
	defer dbMu.Unlock()

	if db == nil {
		return fmt.Errorf("database not available")
	}

	_, err := db.Exec(`INSERT INTO site_changes (timestamp, location, notes) VALUES (?, ?, ?)`,
		timestamp.UTC().Format("2006-01-02 15:04:05"), location, notes)
	return err
}

func GetLatestSiteChange() (*SiteChangeRecord, error) {
	if db == nil {
		return nil, fmt.Errorf("database not available")
	}

	var rec SiteChangeRecord
	var tsStr string
	err := db.QueryRow(`SELECT id, timestamp, location, notes FROM site_changes ORDER BY datetime(timestamp) DESC LIMIT 1`).
		Scan(&rec.ID, &tsStr, &rec.Location, &rec.Notes)

	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil // No site changes recorded
		}
		return nil, err
	}

	// Parse timestamp
	if pt, err := time.Parse("2006-01-02 15:04:05.999999999Z07:00", tsStr); err == nil {
		rec.Timestamp = pt
	} else if pt, err := time.Parse(time.RFC3339, tsStr); err == nil {
		rec.Timestamp = pt
	} else if pt, err := time.Parse("2006-01-02 15:04:05", tsStr); err == nil {
		rec.Timestamp = pt
	}

	return &rec, nil
}

type SensorChangeRecord struct {
	ID        int       `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Location  string    `json:"location"`
	Notes     string    `json:"notes"`
}

func LogSensorChange(timestamp time.Time, location string, notes string) error {
	dbMu.Lock()
	defer dbMu.Unlock()

	if db == nil {
		return fmt.Errorf("database not available")
	}

	_, err := db.Exec(`INSERT INTO sensor_changes (timestamp, location, notes) VALUES (?, ?, ?)`,
		timestamp.UTC().Format("2006-01-02 15:04:05"), location, notes)
	return err
}

func GetLatestSensorChange() (*SensorChangeRecord, error) {
	if db == nil {
		return nil, fmt.Errorf("database not available")
	}

	var rec SensorChangeRecord
	var tsStr string
	err := db.QueryRow(`SELECT id, timestamp, location, notes FROM sensor_changes ORDER BY datetime(timestamp) DESC LIMIT 1`).
		Scan(&rec.ID, &tsStr, &rec.Location, &rec.Notes)

	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil // No sensor changes recorded
		}
		return nil, err
	}

	// Parse timestamp
	if pt, err := time.Parse("2006-01-02 15:04:05.999999999Z07:00", tsStr); err == nil {
		rec.Timestamp = pt
	} else if pt, err := time.Parse(time.RFC3339, tsStr); err == nil {
		rec.Timestamp = pt
	} else if pt, err := time.Parse("2006-01-02 15:04:05", tsStr); err == nil {
		rec.Timestamp = pt
	}

	return &rec, nil
}

// insulinRowMetadata returns the formulation and delivery_mode stamped on newly
// logged insulin rows (step 2.7): the active profile's formulation name and
// modality (patch_pump, tube_pump, mdi). Legacy rows keep the empty string.
func insulinRowMetadata() (formulation, deliveryMode string) {
	p := getActivePumpProfile()
	return p.Formulation.Name, string(p.Modality)
}

// insertInsulinDoseRow inserts a new insulin_doses row stamped with the active
// profile's formulation and delivery_mode (step 2.7).
func insertInsulinDoseRow(conn *sql.DB, ts time.Time, units float64, insulinType string, durationMin int) (sql.Result, error) {
	return insertInsulinDoseRowWithMetadata(conn, ts, units, insulinType, durationMin, "", "")
}

// insertInsulinDoseRowWithMetadata inserts a new insulin_doses row including
// formulation and delivery_mode. Empty values default to the active pump
// profile's metadata. If the additive columns do not exist yet (database
// created by an older schema, before ApplyProviderColumns ran), it falls back
// to the legacy column set so logging is never blocked.
// isMissingColumnError matches SQLite's missing-column errors across both
// SELECT/UPDATE ("no such column: ...") and INSERT ("has no column named ...").
func isMissingColumnError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such column") || strings.Contains(msg, "has no column named")
}

func insertInsulinDoseRowWithMetadata(conn *sql.DB, ts time.Time, units float64, insulinType string, durationMin int, formulation, deliveryMode string) (sql.Result, error) {
	defForm, defMode := insulinRowMetadata()
	formulation = strings.TrimSpace(formulation)
	if formulation == "" {
		formulation = defForm
	}
	deliveryMode = strings.TrimSpace(deliveryMode)
	if deliveryMode == "" {
		deliveryMode = defMode
	}
	res, err := conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type, duration_min, formulation, delivery_mode) VALUES (?, ?, ?, ?, ?, ?)`,
		ts, units, insulinType, durationMin, formulation, deliveryMode)
	if isMissingColumnError(err) {
		return conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type, duration_min) VALUES (?, ?, ?, ?)`,
			ts, units, insulinType, durationMin)
	}
	return res, err
}

func LogInsulinWithDurationID(ts time.Time, units float64, insulinType string, durationMin int) (int64, error) {
	return LogInsulinWithMetadataID(ts, units, insulinType, durationMin, "", "")
}

// LogInsulinWithMetadataID logs an insulin dose with explicit formulation and
// delivery_mode metadata (empty strings default to the active pump profile).
func LogInsulinWithMetadataID(ts time.Time, units float64, insulinType string, durationMin int, formulation, deliveryMode string) (int64, error) {
	conn := getDB()
	if conn == nil {
		return 0, fmt.Errorf("database unavailable")
	}
	if durationMin < 0 {
		durationMin = 0
	}

	for attempt := 0; attempt < 2; attempt++ {
		result, err := insertInsulinDoseRowWithMetadata(conn, ts, units, insulinType, durationMin, formulation, deliveryMode)
		if err != nil {
			log.Printf("[LogInsulin] FAILED to insert %.2fU %s (dur=%dm): %v", units, insulinType, durationMin, err)
			if attempt == 0 {
				log.Printf("[LogInsulin] Attempting DB reconnect and retry...")
				dbMu.Lock()
				reconnectDB()
				conn = db
				dbMu.Unlock()
				continue
			}
			return 0, err
		}

		// Verify the write actually persisted
		insertedID, _ := result.LastInsertId()
		var verifyID int
		verifyErr := conn.QueryRow(`SELECT id FROM insulin_doses WHERE id = ?`, insertedID).Scan(&verifyID)
		if verifyErr != nil {
			log.Printf("[LogInsulin] CRITICAL: Write appeared to succeed (id=%d) but verification read failed: %v", insertedID, verifyErr)
			if attempt == 0 {
				log.Printf("[LogInsulin] Attempting DB reconnect and retry...")
				dbMu.Lock()
				reconnectDB()
				conn = db
				dbMu.Unlock()
				continue
			}
			return 0, fmt.Errorf("insulin write verification failed: %w", verifyErr)
		}

		log.Printf("[LogInsulin] Recorded %.2fU %s (dur=%dm) [verified id=%d] at %s", units, insulinType, durationMin, verifyID, ts.Format(time.RFC3339))
		return insertedID, nil
	}
	return 0, fmt.Errorf("insulin write failed after retry")
}

func LogInsulinWithDuration(ts time.Time, units float64, insulinType string, durationMin int) error {
	_, err := LogInsulinWithDurationID(ts, units, insulinType, durationMin)
	return err
}

func LogInsulinWithTime(ts time.Time, units float64, insulinType string) error {
	return LogInsulinWithDuration(ts, units, insulinType, 0)
}

func LogInsulin(units float64, insulinType string) error {
	return LogInsulinWithTime(time.Now().UTC(), units, insulinType)
}

func SavePrediction(curve []float64) error {
	if db == nil {
		return nil
	}

	curveJson, err := json.Marshal(curve)
	if err != nil {
		return err
	}

	_, err = db.Exec(`INSERT INTO predictions (created_at, curve_json) VALUES (?, ?)`,
		time.Now().UTC(), string(curveJson))
	return err
}

type ForecastBucket struct {
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Mean  float64 `json:"mean"`
	Count int     `json:"-"`
}

func GetHistoricalForecastBand() ([]ForecastBucket, error) {
	if db == nil {
		return nil, nil
	}

	now := time.Now().UTC()
	timelineStart := now.Add(-360 * time.Minute)

	// Fetch all predictions made in the last 12 hours
	rows, err := db.Query(`
		SELECT created_at, curve_json FROM predictions 
		WHERE created_at >= ?
		ORDER BY created_at ASC`, now.Add(-12*time.Hour))

	if err != nil {
		return nil, err
	}
	defer rows.Close()

	// Our timeline covers 6 hours of history + 6 hours of future = 12 hours (144 steps)
	band := make([]ForecastBucket, 144)
	for i := range band {
		band[i].Min = math.MaxFloat64
		band[i].Max = -math.MaxFloat64
		band[i].Mean = 0
		band[i].Count = 0
	}

	for rows.Next() {
		var createdAt time.Time
		var curveJson string
		if err := rows.Scan(&createdAt, &curveJson); err != nil {
			continue
		}

		var rawCurve []float64
		if err := json.Unmarshal([]byte(curveJson), &rawCurve); err != nil {
			continue
		}

		// Calculate index offset for this prediction relative to our timeline start (-120m)
		diffMinutes := createdAt.Sub(timelineStart).Minutes()
		offsetIntervals := int(math.Round(diffMinutes / 5.0))

		for i, val := range rawCurve {
			targetIdx := i + offsetIntervals
			if targetIdx >= 0 && targetIdx < len(band) {
				if val < 0 {
					val = 0 // Clamp negative BG
				}

				bucket := &band[targetIdx]
				if val < bucket.Min {
					bucket.Min = val
				}
				if val > bucket.Max {
					bucket.Max = val
				}
				bucket.Mean += val
				bucket.Count++
			}
		}
	}

	// Finalize means and null out empty buckets
	for i := range band {
		if band[i].Count > 0 {
			band[i].Mean /= float64(band[i].Count)
		} else {
			band[i].Min = -1.0
			band[i].Max = -1.0
			band[i].Mean = -1.0
		}
	}

	return band, nil
}

type LatestPredictionResponse struct {
	StartTime string    `json:"start_time"`
	Curve     []float64 `json:"curve"`
}

func GetLatestPrediction() (*LatestPredictionResponse, error) {
	if db == nil {
		return nil, nil
	}

	row := db.QueryRow(`
		SELECT created_at, curve_json FROM predictions 
		ORDER BY created_at DESC LIMIT 1`)

	var createdAt time.Time
	var curveJson string
	if err := row.Scan(&createdAt, &curveJson); err != nil {
		return nil, err
	}

	var curve []float64
	if err := json.Unmarshal([]byte(curveJson), &curve); err != nil {
		return nil, err
	}

	return &LatestPredictionResponse{
		StartTime: createdAt.Format(time.RFC3339),
		Curve:     curve,
	}, nil
}

type BGReading struct {
	ID        int     `json:"id"`
	Timestamp string  `json:"timestamp"`
	Value     float64 `json:"value"`
	Source    string  `json:"source"`
	Trend     string  `json:"trend,omitempty"`
}

type MealEvent struct {
	ID               int     `json:"id"`
	Timestamp        string  `json:"timestamp"`
	Name             string  `json:"name"`
	CarbsG           float64 `json:"carbs_g"`
	FatG             float64 `json:"fat_g"`
	ProteinG         float64 `json:"protein_g"`
	SugarG           float64 `json:"sugar_g"`
	FiberG           float64 `json:"fiber_g"`
	GlycemicIndex    int     `json:"glycemic_index"`
	CaffeineMg       float64 `json:"caffeine_mg"`
	AlcoholGrams     float64 `json:"alcohol_grams"`
	SourceConfidence string  `json:"source_confidence"`
}

type InsulinEvent struct {
	ID          int     `json:"id"`
	Timestamp   string  `json:"timestamp"`
	Units       float64 `json:"units"`
	Type        string  `json:"type"`
	DurationMin int     `json:"duration_min"`
}

type ActivityEvent struct {
	Timestamp string `json:"timestamp"`
	Steps     int    `json:"steps"`
	// HeartRateBPM is the observational heart rate for this bucket, if any.
	// It is a pointer so absent HR serializes as JSON null (never 0).
	HeartRateBPM *float64 `json:"heart_rate_bpm"`
}

type SiteChangeEvent struct {
	ID                   int     `json:"id"`
	Timestamp            string  `json:"timestamp"`
	Location             string  `json:"location"`
	Notes                string  `json:"notes"`
	PreviousSiteFailed   bool    `json:"previous_site_failed,omitempty"`
	FailureLookbackHours float64 `json:"failure_lookback_hours,omitempty"`
}

type SensorChangeEvent struct {
	ID        int    `json:"id"`
	Timestamp string `json:"timestamp"`
	Location  string `json:"location"`
	Notes     string `json:"notes"`
}

type HistoricalData struct {
	StartTime        string              `json:"start_time"`
	BGReadings       []BGReading         `json:"bg_readings"`
	Meals            []MealEvent         `json:"meals"`
	Insulin          []InsulinEvent      `json:"insulin"`
	Activity         []ActivityEvent     `json:"activity"`
	SiteChanges      []SiteChangeEvent   `json:"site_changes"`
	SensorChanges    []SensorChangeEvent `json:"sensor_changes"`
	ExclusionWindows []ExclusionWindow   `json:"exclusion_windows"`
	ForecastBand     []ForecastBucket    `json:"forecast_band"`
}

func GetHistoricalData(hours int) (*HistoricalData, error) {
	if db == nil {
		return &HistoricalData{}, nil
	}

	startTime := time.Now().UTC().Add(time.Duration(-hours) * time.Hour)

	data := &HistoricalData{
		StartTime:        startTime.Format(time.RFC3339),
		BGReadings:       []BGReading{},
		Meals:            []MealEvent{},
		Insulin:          []InsulinEvent{},
		Activity:         []ActivityEvent{},
		SiteChanges:      []SiteChangeEvent{},
		SensorChanges:    []SensorChangeEvent{},
		ExclusionWindows: []ExclusionWindow{},
	}

	// Fetch BG Readings
	startStr := startTime.UTC().Format("2006-01-02 15:04:05")
	bgRows, err := db.Query(`SELECT id, timestamp, value_mgdl, COALESCE(NULLIF(source,''), 'cgm'), COALESCE(trend, '') FROM bg_readings WHERE datetime(timestamp) >= datetime(?) ORDER BY datetime(timestamp) ASC`, startStr)
	if err != nil {
		return nil, err
	}
	defer bgRows.Close()
	for bgRows.Next() {
		var id int
		var tsStr string
		var val float64
		var src, trend string
		if err := bgRows.Scan(&id, &tsStr, &val, &src, &trend); err == nil {
			if ts, err := parseFlexibleTimestamp(tsStr); err == nil {
				data.BGReadings = append(data.BGReadings, BGReading{ID: id, Timestamp: ts.Format(time.RFC3339), Value: val, Source: src, Trend: trend})
			}
		}
	}

	// Fetch Meals
	mealRows, err := db.Query(`SELECT id, timestamp, COALESCE(name,''), carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index, COALESCE(caffeine_mg, 0.0), COALESCE(alcohol_grams, 0.0), COALESCE(NULLIF(source_confidence,''), 'verified_weighed') FROM meals WHERE datetime(timestamp) >= datetime(?) ORDER BY datetime(timestamp) ASC`, startStr)
	if err != nil {
		return nil, err
	}
	defer mealRows.Close()
	for mealRows.Next() {
		var id int
		var tsStr, name, srcConf string
		var carbs, fat, protein, sugar, fiber, caffeineMg, alcoholGrams float64
		var gi int
		if err := mealRows.Scan(&id, &tsStr, &name, &carbs, &fat, &protein, &sugar, &fiber, &gi, &caffeineMg, &alcoholGrams, &srcConf); err == nil {
			if ts, err := parseFlexibleTimestamp(tsStr); err == nil {
				data.Meals = append(data.Meals, MealEvent{
					ID:               id,
					Timestamp:        ts.Format(time.RFC3339),
					Name:             name,
					CarbsG:           carbs,
					FatG:             fat,
					ProteinG:         protein,
					SugarG:           sugar,
					FiberG:           fiber,
					GlycemicIndex:    gi,
					CaffeineMg:       caffeineMg,
					AlcoholGrams:     alcoholGrams,
					SourceConfidence: dbschema.NormalizeMealSourceConfidence(srcConf),
				})
			}
		}
	}

	// Fetch Insulin
	insRows, err := db.Query(`SELECT id, timestamp, units, COALESCE(NULLIF(type,''), 'rapid'), COALESCE(duration_min, 0) FROM insulin_doses WHERE datetime(timestamp) >= datetime(?) ORDER BY datetime(timestamp) ASC`, startStr)
	if err != nil {
		return nil, err
	}
	defer insRows.Close()
	for insRows.Next() {
		var id, durationMin int
		var tsStr, insType string
		var units float64
		if err := insRows.Scan(&id, &tsStr, &units, &insType, &durationMin); err == nil {
			if ts, err := parseFlexibleTimestamp(tsStr); err == nil {
				data.Insulin = append(data.Insulin, InsulinEvent{ID: id, Timestamp: ts.Format(time.RFC3339), Units: units, Type: insType, DurationMin: durationMin})
			}
		}
	}

	// Fetch Activity (step counts + observational heart rate).
	// Zero-step rows are kept when they carry heart rate so resting HR
	// buckets survive; NULL heart rate stays null (never coerced to 0).
	actRows, err := db.Query(`SELECT timestamp, steps, heart_rate_bpm FROM activity_data WHERE timestamp >= ? AND (steps > 0 OR heart_rate_bpm IS NOT NULL) ORDER BY timestamp ASC`, startTime)
	if err == nil {
		defer actRows.Close()
		for actRows.Next() {
			var ts time.Time
			var steps int
			var hr sql.NullFloat64
			if err := actRows.Scan(&ts, &steps, &hr); err == nil {
				ev := ActivityEvent{Timestamp: ts.Format(time.RFC3339), Steps: steps}
				if hr.Valid {
					v := hr.Float64
					ev.HeartRateBPM = &v
				}
				data.Activity = append(data.Activity, ev)
			}
		}
	}

	// Fetch Site Changes
	siteRows, err := db.Query(`SELECT id, timestamp, COALESCE(location,''), COALESCE(notes,'') FROM site_changes WHERE datetime(timestamp) >= datetime(?) ORDER BY datetime(timestamp) ASC`, startStr)
	if err != nil {
		return nil, err
	}
	defer siteRows.Close()
	for siteRows.Next() {
		var id int
		var tsStr, loc, notes string
		if err := siteRows.Scan(&id, &tsStr, &loc, &notes); err == nil {
			if ts, parseErr := parseFlexibleTimestamp(tsStr); parseErr == nil {
				data.SiteChanges = append(data.SiteChanges, SiteChangeEvent{
					ID:        id,
					Timestamp: ts.Format(time.RFC3339),
					Location:  loc,
					Notes:     notes,
				})
			}
		}
	}

	// Fetch Sensor Changes
	sensorRows, err := db.Query(`SELECT id, timestamp, COALESCE(location,''), COALESCE(notes,'') FROM sensor_changes WHERE datetime(timestamp) >= datetime(?) ORDER BY datetime(timestamp) ASC`, startStr)
	if err != nil {
		return nil, err
	}
	defer sensorRows.Close()
	for sensorRows.Next() {
		var id int
		var tsStr, loc, notes string
		if err := sensorRows.Scan(&id, &tsStr, &loc, &notes); err == nil {
			if ts, parseErr := parseFlexibleTimestamp(tsStr); parseErr == nil {
				data.SensorChanges = append(data.SensorChanges, SensorChangeEvent{
					ID:        id,
					Timestamp: ts.Format(time.RFC3339),
					Location:  loc,
					Notes:     notes,
				})
			}
		}
	}

	// Fetch Exclusion Windows overlapping [startTime, now+5m]
	if exclWins, exclErr := GetExclusionWindowsInRange(startTime, time.Now().UTC().Add(5*time.Minute)); exclErr == nil && exclWins != nil {
		data.ExclusionWindows = exclWins
	}
	for i := range data.SiteChanges {
		scTS, parseErr := parseFlexibleTimestamp(data.SiteChanges[i].Timestamp)
		if parseErr != nil {
			continue
		}
		for _, w := range data.ExclusionWindows {
			if w.Reason != "site_leak" {
				continue
			}
			if math.Abs(w.EndTS.UTC().Sub(scTS.UTC()).Seconds()) <= 90.0 {
				data.SiteChanges[i].PreviousSiteFailed = true
				data.SiteChanges[i].FailureLookbackHours = math.Round(w.EndTS.Sub(w.StartTS).Hours()*10.0) / 10.0
				break
			}
		}
	}

	// Calculate 24-hour historical prediction band using actionable 30-60m lead forecasts
	// so stale 3-6h curves do not introduce artificial phase lag.
	predRows, err := db.Query(`
		SELECT created_at, curve_json FROM predictions 
		WHERE created_at >= ? AND created_at <= ?
		ORDER BY created_at ASC`, startTime.Add(-6*time.Hour), time.Now().UTC())

	if err == nil {
		defer predRows.Close()

		// Our timeline covers `hours` (e.g. 24) * 60 / 5 steps
		numSteps := (hours * 60) / 5

		// Gather all disruptive events (meals and manual/rapid boluses) that should invalidate open-loop predictions
		var disruptiveEvents []time.Time
		for _, m := range data.Meals {
			t, _ := time.Parse(time.RFC3339, m.Timestamp)
			disruptiveEvents = append(disruptiveEvents, t)
		}
		for _, ins := range data.Insulin {
			if ins.Type != "micro_bolus" && ins.Type != "basal" {
				t, _ := time.Parse(time.RFC3339, ins.Timestamp)
				disruptiveEvents = append(disruptiveEvents, t)
			}
		}

		var curves []storedPredictionCurve
		for predRows.Next() {
			var createdAt time.Time
			var curveJson string
			if err := predRows.Scan(&createdAt, &curveJson); err != nil {
				continue
			}

			var rawCurve []float64
			if err := json.Unmarshal([]byte(curveJson), &rawCurve); err != nil {
				continue
			}
			curves = append(curves, storedPredictionCurve{
				CreatedAt: createdAt,
				Curve:     rawCurve,
			})
		}

		data.ForecastBand = buildActionableForecastBand(startTime, numSteps, curves, disruptiveEvents)
	}

	return data, nil
}

type storedPredictionCurve struct {
	CreatedAt time.Time
	Curve     []float64
}

func accumulateForecastBucket(b *ForecastBucket, val float64) {
	if val < b.Min {
		b.Min = val
	}
	if val > b.Max {
		b.Max = val
	}
	b.Mean += val
	b.Count++
}

func buildActionableForecastBand(startTime time.Time, numSteps int, curves []storedPredictionCurve, disruptiveEvents []time.Time) []ForecastBucket {
	const (
		primaryMinLeadMin  = 30
		primaryMaxLeadMin  = 60
		fallbackMinLeadMin = 15
		fallbackMaxLeadMin = 90
		targetLeadMin      = 45
	)

	newBuckets := func() []ForecastBucket {
		bs := make([]ForecastBucket, numSteps)
		for i := range bs {
			bs[i].Min = math.MaxFloat64
			bs[i].Max = -math.MaxFloat64
		}
		return bs
	}

	tier1 := newBuckets()
	tier2 := newBuckets()
	tier3 := newBuckets()
	tier3BestDist := make([]int, numSteps)
	for i := range tier3BestDist {
		tier3BestDist[i] = math.MaxInt
	}

	for _, c := range curves {
		diffMinutes := c.CreatedAt.Sub(startTime).Minutes()
		offsetIntervals := int(math.Round(diffMinutes / 5.0))

		for i, val := range c.Curve {
			targetIdx := i + offsetIntervals
			targetTime := c.CreatedAt.Add(time.Duration(i*5) * time.Minute)

			// Terminate this prediction line if a disruptive event occurred between its creation and this target time
			invalidated := false
			for _, evtTime := range disruptiveEvents {
				if evtTime.After(c.CreatedAt) && !evtTime.After(targetTime) {
					invalidated = true
					break
				}
			}
			if invalidated {
				break // Stop processing this prediction curve entirely
			}

			// Ignore i == 0 (starting anchor, not a forecast)
			if i == 0 || targetIdx < 0 || targetIdx >= numSteps {
				continue
			}

			if val < 0 {
				val = 0 // Clamp negative BG
			}

			leadMin := i * 5
			if leadMin >= primaryMinLeadMin && leadMin <= primaryMaxLeadMin {
				accumulateForecastBucket(&tier1[targetIdx], val)
			} else if leadMin >= fallbackMinLeadMin && leadMin <= fallbackMaxLeadMin {
				accumulateForecastBucket(&tier2[targetIdx], val)
			} else {
				dist := leadMin - targetLeadMin
				if dist < 0 {
					dist = -dist
				}
				if dist < tier3BestDist[targetIdx] {
					tier3BestDist[targetIdx] = dist
					tier3[targetIdx] = ForecastBucket{
						Min:   val,
						Max:   val,
						Mean:  val,
						Count: 1,
					}
				} else if dist == tier3BestDist[targetIdx] {
					accumulateForecastBucket(&tier3[targetIdx], val)
				}
			}
		}
	}

	band := make([]ForecastBucket, numSteps)
	for i := range band {
		var chosen ForecastBucket
		switch {
		case tier1[i].Count > 0:
			chosen = tier1[i]
		case tier2[i].Count > 0:
			chosen = tier2[i]
		case tier3[i].Count > 0:
			chosen = tier3[i]
		default:
			band[i] = ForecastBucket{Min: -1.0, Max: -1.0, Mean: -1.0}
			continue
		}
		chosen.Mean /= float64(chosen.Count)
		band[i] = chosen
	}

	return band
}

const validChampionWhere = `is_champion = 1 AND model_version = 'stubbington_map_v4' AND eval_rmse > 0 AND eval_rmse <= 250.0 AND p_is > 0.38 AND p_is < 2.95 AND p_egp > 0.52 AND p_egp < 1.78`

// HasCalibratedChampion reports whether a valid, non-boundary-pinned stubbington_map_v4
// champion exists in patient_parameters.
func HasCalibratedChampion() bool {
	if db == nil {
		return false
	}
	var count int
	err := db.QueryRow(`SELECT COUNT(*) FROM patient_parameters WHERE ` + validChampionWhere).Scan(&count)
	return err == nil && count > 0
}

func windowQuality(hist []mpc.TimeStep) (bgCount, mealCount, bolusCount int) {
	for _, s := range hist {
		if s.HasBG && s.BGError > 0 {
			bgCount++
		}
		if s.CarbsG > 0 && !strings.EqualFold(s.MealSourceConfidence, dbschema.MealSourceAIEstimate) {
			mealCount++
		}
		if s.ActiveInsulin > 0 {
			bolusCount++
		}
	}
	return bgCount, mealCount, bolusCount
}

func isWindowWellLogged(bgCount, mealCount, bolusCount int) bool {
	if bgCount < 100 {
		return false
	}
	if bolusCount < 4 {
		return true
	}
	reqMeals := int(math.Ceil(0.4 * float64(bolusCount)))
	if reqMeals < 3 {
		reqMeals = 3
	}
	return mealCount >= reqMeals
}

// FetchCalibrationHistory selects the most recent dense CGM window with well-logged meals
// (falling back to historical CGM+meal windows during sensor gaps or sparse/unlogged-meal weeks).
func FetchCalibrationHistory(windowDays int) ([]mpc.TimeStep, string, bool, error) {
	if db == nil {
		return nil, "", false, fmt.Errorf("database unavailable")
	}
	if windowDays < 3 {
		windowDays = 5
	} else if windowDays > 14 {
		windowDays = 14
	}

	recent := FetchExtendedHistoryFromDB(windowDays * 24)
	rBG, rMeals, rBolus := windowQuality(recent)
	if isWindowWellLogged(rBG, rMeals, rBolus) {
		return recent, fmt.Sprintf("Recent %dd", windowDays), true, nil
	}

	rows, err := db.Query(`SELECT substr(timestamp, 1, 10) AS d
		FROM meals
		WHERE COALESCE(NULLIF(source_confidence,''), 'verified_weighed') != 'ai_estimate'
		GROUP BY d
		HAVING COUNT(*) >= 2
		ORDER BY d DESC
		LIMIT 60`)
	if err == nil {
		var candDates []string
		for rows.Next() {
			var d string
			if scanErr := rows.Scan(&d); scanErr == nil && len(d) == 10 {
				candDates = append(candDates, d)
			}
		}
		rows.Close()

		now := time.Now().UTC()
		var fallbackStart time.Time
		hasFallback := false

		for _, d := range candDates {
			dayStart, parseErr := time.Parse("2006-01-02", d)
			if parseErr != nil {
				continue
			}
			endBucket := dayStart.Add(24 * time.Hour).Truncate(5 * time.Minute)
			if endBucket.After(now) {
				endBucket = now.Truncate(5 * time.Minute)
			}
			startBucket := endBucket.Add(-time.Duration(windowDays*24) * time.Hour)
			startStr := startBucket.Format("2006-01-02 15:04:05")
			endStr := endBucket.Format("2006-01-02 15:04:05")

			var cgmCount, mealCount, bolusCount, goodMealDays int
			_ = db.QueryRow(`SELECT COUNT(*) FROM bg_readings WHERE value_mgdl > 0 AND COALESCE(NULLIF(source,''), 'cgm') = 'cgm' AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`, startStr, endStr).Scan(&cgmCount)
			_ = db.QueryRow(`SELECT COUNT(*) FROM meals WHERE carbs_g > 0 AND COALESCE(NULLIF(source_confidence,''), 'verified_weighed') != 'ai_estimate' AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`, startStr, endStr).Scan(&mealCount)
			_ = db.QueryRow(`SELECT COUNT(*) FROM insulin_doses WHERE units > 0 AND LOWER(COALESCE(type,'')) != 'basal' AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`, startStr, endStr).Scan(&bolusCount)
			_ = db.QueryRow(`SELECT COUNT(*) FROM (SELECT substr(timestamp, 1, 10) AS md FROM meals WHERE carbs_g > 0 AND COALESCE(NULLIF(source_confidence,''), 'verified_weighed') != 'ai_estimate' AND datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?) GROUP BY md HAVING COUNT(*) >= 3)`, startStr, endStr).Scan(&goodMealDays)

			if cgmCount >= 200 && mealCount >= 6 && isWindowWellLogged(cgmCount, mealCount, bolusCount) {
				if goodMealDays >= windowDays-1 {
					hist := FetchHistoryIntervals(startBucket, windowDays*288)
					label := fmt.Sprintf("Historical CGM (%s to %s)", startBucket.Format("2006-01-02"), endBucket.Format("2006-01-02"))
					return hist, label, false, nil
				}
				if !hasFallback {
					fallbackStart = startBucket
					hasFallback = true
				}
			}
		}

		if hasFallback {
			fallbackEnd := fallbackStart.Add(time.Duration(windowDays*24) * time.Hour)
			hist := FetchHistoryIntervals(fallbackStart, windowDays*288)
			label := fmt.Sprintf("Historical CGM (%s to %s)", fallbackStart.Format("2006-01-02"), fallbackEnd.Format("2006-01-02"))
			return hist, label, false, nil
		}
	}

	var anchorStr sql.NullString
	_ = db.QueryRow(`SELECT timestamp FROM bg_readings
		WHERE value_mgdl > 0 AND COALESCE(NULLIF(source,''), 'cgm') = 'cgm'
		ORDER BY datetime(timestamp) DESC LIMIT 1`).Scan(&anchorStr)

	if anchorStr.Valid {
		if anchorTS, err := parseFlexibleTimestamp(anchorStr.String); err == nil {
			now := time.Now().UTC()
			endBucket := anchorTS.Add(6 * time.Hour).Truncate(5 * time.Minute)
			if endBucket.After(now) {
				endBucket = now.Truncate(5 * time.Minute)
			}
			startBucket := endBucket.Add(-time.Duration(windowDays*24) * time.Hour)
			hist := FetchHistoryIntervals(startBucket, windowDays*288)
			label := fmt.Sprintf("Historical CGM (%s to %s)", startBucket.Format("2006-01-02"), endBucket.Format("2006-01-02"))
			return hist, label, false, nil
		}
	}

	return recent, "Recent Sparse", false, nil
}

// FetchStructuralCalibrationHistory builds clean 30-60d rolling 3h+6h windows
// for monthly Tier 2 structural MAP calibration, respecting device-epoch
// clamping, exclusion windows, active alcohol (>1g), and ai_estimate meals.
// High-SNR verified meal/correction windows are preferred when >= 12 exist;
// otherwise it falls back cleanly to all clean rolling windows (capped at 24).
func FetchStructuralCalibrationHistory(windowDays int) ([]mpc.TimeStep, []optimizer.CalibrationWindow, string, float64, error) {
	if db == nil {
		return nil, nil, "", 0, fmt.Errorf("database unavailable")
	}
	if windowDays <= 0 {
		windowDays = 45
	} else if windowDays < 30 {
		windowDays = 30
	} else if windowDays > 60 {
		windowDays = 60
	}

	now := time.Now().UTC()
	hist := FetchExtendedHistoryFromDB(windowDays * 24)
	hist = filterHistoryToDeviceEpoch(hist, getDeviceTimeline(), now)

	var postSwitchDataDays float64
	for _, s := range hist {
		if s.HasBG && s.BGError > 0 {
			if ts, err := parseFlexibleTimestamp(s.Timestamp); err == nil {
				d := now.Sub(ts.UTC()).Hours() / 24.0
				if d > postSwitchDataDays {
					postSwitchDataDays = d
				}
				break
			}
		}
	}

	exclusions, _ := GetExclusionWindows(nil, nil)
	optExclusions := toOptimizerExclusions(exclusions)

	filtered := hist
	if len(exclusions) > 0 && len(hist) > 0 {
		filtered = make([]mpc.TimeStep, len(hist))
		copy(filtered, hist)
		for i := range filtered {
			if ts, err := parseFlexibleTimestamp(filtered[i].Timestamp); err == nil {
				if IsTimestampExcluded(ts, exclusions) {
					filtered[i].HasBG = false
				}
			}
		}
	}

	rolling := optimizer.BuildRollingCalibrationWindows(filtered, 36, 72, 72)
	if len(optExclusions) > 0 {
		rolling = optimizer.FilterExcludedCalibrationWindows(rolling, optExclusions)
	}
	weight := GetEffectiveBodyComposition(db, now).EffectiveWeightKg
	rolling = optimizer.FilterAlcoholCalibrationWindows(rolling, weight)
	rolling = optimizer.FilterAIEstimateCalibrationWindows(rolling)

	var highSNR []optimizer.CalibrationWindow
	for _, w := range rolling {
		if len(w.Eval) == 0 {
			continue
		}
		var (
			obsCount   int
			minBG      = math.Inf(1)
			maxBG      = math.Inf(-1)
			hasMeal    bool
			hasBolus   bool
			hasAIMeal  bool
		)
		for _, s := range w.Eval {
			if s.HasBG && s.BGError > 0 {
				obsCount++
				if s.BGError < minBG {
					minBG = s.BGError
				}
				if s.BGError > maxBG {
					maxBG = s.BGError
				}
			}
			if s.CarbsG >= 15.0 {
				if strings.EqualFold(strings.TrimSpace(s.MealSourceConfidence), "ai_estimate") {
					hasAIMeal = true
				} else {
					hasMeal = true
				}
			}
			if s.ActiveInsulin >= 1.0 {
				hasBolus = true
			}
		}
		coverage := float64(obsCount) / float64(len(w.Eval))
		bgSpan := maxBG - minBG
		if !hasAIMeal && (hasMeal || hasBolus) && coverage >= 0.75 && bgSpan >= 30.0 {
			highSNR = append(highSNR, w)
		}
	}

	selected := rolling
	label := fmt.Sprintf("Structural %dd (%d clean windows)", windowDays, len(selected))
	if len(highSNR) >= 12 {
		selected = highSNR
		label = fmt.Sprintf("Structural %dd (%d high-SNR windows)", windowDays, len(selected))
	}
	if len(selected) > 24 {
		selected = selected[len(selected)-24:]
		if len(highSNR) >= 12 {
			label = fmt.Sprintf("Structural %dd (24/%d high-SNR windows)", windowDays, len(highSNR))
		} else {
			label = fmt.Sprintf("Structural %dd (24/%d clean windows)", windowDays, len(rolling))
		}
	}

	return filtered, selected, label, postSwitchDataDays, nil
}

// FetchCaseStudyCalibrationWindows builds curated dynamic calibration windows
// centered on pinned case_studies events, ordered chronologically (oldest first),
// honoring active exclusion_windows.
func FetchCaseStudyCalibrationWindows() ([]optimizer.CalibrationWindow, string, error) {
	exclusions, _ := GetExclusionWindows(nil, nil)
	return FetchCaseStudyCalibrationWindowsWithConfig(optimizer.DefaultDynamicWindowConfig(), toOptimizerExclusions(exclusions)...)
}

// FetchCaseStudyCalibrationWindowsWithConfig builds curated calibration windows centered
// on pinned case_studies events using cfg (dynamic or legacy fixed bounds) and exclusions.
func FetchCaseStudyCalibrationWindowsWithConfig(cfg optimizer.DynamicWindowConfig, exclusions ...optimizer.ExclusionInterval) ([]optimizer.CalibrationWindow, string, error) {
	if db == nil {
		return nil, "", fmt.Errorf("database unavailable")
	}
	pinned := FetchCaseStudies()
	if len(pinned) == 0 {
		return nil, "", nil
	}

	maxWarmupSteps := cfg.DefaultWarmupSteps
	if maxWarmupSteps <= 0 {
		if cfg.UseDynamicBounds {
			maxWarmupSteps = optimizer.DefaultWarmupSteps
		} else {
			maxWarmupSteps = optimizer.LegacyFixedContextSteps
		}
	}
	if cfg.UseDynamicBounds {
		if cfg.MaxWarmupSteps > maxWarmupSteps {
			maxWarmupSteps = cfg.MaxWarmupSteps
		} else if cfg.MaxWarmupSteps <= 0 && optimizer.MaxWarmupSteps > maxWarmupSteps {
			maxWarmupSteps = optimizer.MaxWarmupSteps
		}
	}

	maxTailSteps := cfg.DefaultTailSteps
	if maxTailSteps <= 0 {
		if cfg.UseDynamicBounds {
			maxTailSteps = optimizer.DefaultTailSteps
		} else {
			maxTailSteps = optimizer.LegacyFixedEvalSteps
		}
	}
	if cfg.UseDynamicBounds {
		if cfg.MaxTailSteps > maxTailSteps {
			maxTailSteps = cfg.MaxTailSteps
		} else if cfg.MaxTailSteps <= 0 && optimizer.MaxTailSteps > maxTailSteps {
			maxTailSteps = optimizer.MaxTailSteps
		}
	}

	minEvalSteps := cfg.MinEvalSteps
	if minEvalSteps <= 0 {
		minEvalSteps = optimizer.DefaultMinEvalSteps
	}

	clinicalICR := GetUserSettings().ICR
	var eventTimes []time.Time
	for i := len(pinned) - 1; i >= 0; i-- {
		ts, parseErr := parseFlexibleTimestamp(pinned[i].EventTimestamp)
		if parseErr != nil {
			continue
		}
		evUTC := ts.UTC()
		if ok, reason, _, _ := CheckDayDataCoherence(evUTC, clinicalICR); !ok {
			log.Printf("[SystemID] Skipping incoherent pinned case study (%s at %s): %s",
				pinned[i].Label, evUTC.Local().Format("2006-01-02 15:04"), reason)
			continue
		}
		eventTimes = append(eventTimes, evUTC)
	}
	if len(eventTimes) == 0 {
		return nil, "", nil
	}

	minTime := eventTimes[0]
	maxTime := eventTimes[0]
	for _, ts := range eventTimes {
		if ts.Before(minTime) {
			minTime = ts
		}
		if ts.After(maxTime) {
			maxTime = ts
		}
	}

	spanStart := minTime.Add(-time.Duration(maxWarmupSteps)*5*time.Minute - 10*time.Minute).Truncate(5 * time.Minute)
	spanEnd := maxTime.Add(time.Duration(maxTailSteps)*5*time.Minute + 10*time.Minute).Truncate(5 * time.Minute)
	now := time.Now().UTC().Truncate(5 * time.Minute)
	if spanEnd.After(now) {
		spanEnd = now
	}
	numSteps := int(math.Ceil(spanEnd.Sub(spanStart).Minutes() / 5.0))
	if numSteps <= minEvalSteps+12 {
		return nil, "", nil
	}

	spanHistory := spreadMealMacros(FetchHistoryIntervals(spanStart, numSteps))
	var windows []optimizer.CalibrationWindow
	for _, evTime := range eventTimes {
		evalStartTime := evTime.Add(-5 * time.Minute).Truncate(5 * time.Minute)
		evalStartIdx := int(math.Round(evalStartTime.Sub(spanStart).Minutes() / 5.0))
		if evalStartIdx <= 0 || evalStartIdx >= len(spanHistory) {
			continue
		}
		win, _, ok := optimizer.BuildDynamicCalibrationWindow(spanHistory, evalStartIdx, cfg, exclusions...)
		if !ok {
			continue
		}
		windows = append(windows, win)
	}
	label := fmt.Sprintf("Pinned Case Studies (%d events)", len(windows))
	return windows, label, nil
}

type caffeineDoseEvent struct {
	ts time.Time
	mg float64
}

// QueryCaffeineDosesInRange returns all logged caffeinated meals/drinks in [startUTC, endUTC).
func QueryCaffeineDosesInRange(conn *sql.DB, startUTC, endUTC time.Time) []caffeineDoseEvent {
	if conn == nil || !endUTC.After(startUTC) {
		return nil
	}
	rows, err := conn.Query(
		`SELECT timestamp, COALESCE(caffeine_mg, 0.0)
		 FROM meals
		 WHERE COALESCE(caffeine_mg, 0.0) > 0
		   AND datetime(timestamp) >= datetime(?)
		   AND datetime(timestamp) < datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		startUTC.UTC().Format("2006-01-02 15:04:05"),
		endUTC.UTC().Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var out []caffeineDoseEvent
	for rows.Next() {
		var tsStr string
		var mg float64
		if scanErr := rows.Scan(&tsStr, &mg); scanErr != nil || mg <= 0 {
			continue
		}
		if ts, err := parseFlexibleTimestamp(tsStr); err == nil {
			out = append(out, caffeineDoseEvent{ts: ts.UTC(), mg: mg})
		}
	}
	return out
}

type alcoholDoseEvent struct {
	ts    time.Time
	grams float64
}

// QueryAlcoholDosesInRange returns all logged alcoholic meals/drinks in [startUTC, endUTC).
func QueryAlcoholDosesInRange(conn *sql.DB, startUTC, endUTC time.Time) []alcoholDoseEvent {
	if conn == nil || !endUTC.After(startUTC) {
		return nil
	}
	rows, err := conn.Query(
		`SELECT timestamp, COALESCE(alcohol_grams, 0.0)
		 FROM meals
		 WHERE COALESCE(alcohol_grams, 0.0) > 0
		   AND datetime(timestamp) >= datetime(?)
		   AND datetime(timestamp) < datetime(?)
		 ORDER BY datetime(timestamp) ASC`,
		startUTC.UTC().Format("2006-01-02 15:04:05"),
		endUTC.UTC().Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var out []alcoholDoseEvent
	for rows.Next() {
		var tsStr string
		var grams float64
		if scanErr := rows.Scan(&tsStr, &grams); scanErr != nil || grams <= 0 {
			continue
		}
		if ts, err := parseFlexibleTimestamp(tsStr); err == nil {
			out = append(out, alcoholDoseEvent{ts: ts.UTC(), grams: grams})
		}
	}
	return out
}

const morningForcingDefaultsMigrationID = "morning_forcing_v2_2026_12_09"

// applyMorningForcingDefaultsMigration runs once per SQLite DB to promote the
// validated morning-forcing and stimulant defaults (p_a_dawn=0.20, p_a_fotf=0.40,
// p_a_fotf_ir=0.00, p_symp_gain=0.30) onto any existing active champion row while
// leaving locked MAP parameters (p_is, p_ger, p_egp, p_ktr_mult) and withdrawal untouched.
func applyMorningForcingDefaultsMigration(conn *sql.DB) {
	if conn == nil {
		return
	}
	if _, err := conn.Exec(`CREATE TABLE IF NOT EXISTS core_migrations (
		name TEXT PRIMARY KEY,
		applied_at DATETIME NOT NULL
	)`); err != nil {
		return
	}
	var count int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM core_migrations WHERE name = ?`, morningForcingDefaultsMigrationID).Scan(&count); err != nil || count > 0 {
		return
	}
	tx, err := conn.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()

	_, _ = tx.Exec(`UPDATE patient_parameters
		SET p_a_dawn = ?, p_a_fotf = ?, p_a_fotf_ir = ?, p_symp_gain = ?
		WHERE is_champion = 1`,
		stubbington.DefaultADawn,
		stubbington.DefaultAFotf,
		stubbington.DefaultAFotfIR,
		stubbington.DefaultSympGain,
	)
	if _, err := tx.Exec(`INSERT INTO core_migrations (name, applied_at) VALUES (?, ?)`,
		morningForcingDefaultsMigrationID, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return
	}
	_ = tx.Commit()
}

const staleLowGIBackfillMigrationID = "stale_low_gi_backfill_v1_2026_12_21"

// applyStaleLowGIBackfillMigration runs once per SQLite DB to re-infer stale low-GI
// classifications (GI in (0, 45] with >=15g carbs) saved before the generalized GI
// rules in foodlib.InferGIFromMacrosAndName were deployed.
func applyStaleLowGIBackfillMigration(conn *sql.DB) {
	if conn == nil {
		return
	}
	if _, err := conn.Exec(`CREATE TABLE IF NOT EXISTS core_migrations (
		name TEXT PRIMARY KEY,
		applied_at DATETIME NOT NULL
	)`); err != nil {
		return
	}
	var count int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM core_migrations WHERE name = ?`, staleLowGIBackfillMigrationID).Scan(&count); err != nil || count > 0 {
		return
	}

	type foodMeta struct {
		brand string
		ing   string
	}
	type foodUpd struct {
		id   int
		tier string
		gi   int
	}
	type mealUpd struct {
		id int
		gi int
	}

	foodMetaByName := make(map[string]foodMeta)
	var foodUpds []foodUpd
	if fRows, err := conn.Query(`SELECT id, name, COALESCE(brand,''), COALESCE(ingredients_text,''), carbs_g, sugar_g, fat_g, protein_g, fiber_g, glycemic_index FROM foods`); err == nil {
		for fRows.Next() {
			var id, oldGI int
			var name, brand, ing string
			var c, s, f, p, fib float64
			if fRows.Scan(&id, &name, &brand, &ing, &c, &s, &f, &p, &fib, &oldGI) != nil {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(name))
			if key != "" {
				foodMetaByName[key] = foodMeta{brand: brand, ing: ing}
			}
			if oldGI > 0 && oldGI <= 45 && c >= 15.0 {
				tier, gi, _, _ := foodlib.InferGIFromMacrosAndName(name, brand, ing, c, s, f, p, fib)
				if gi > oldGI && gi >= 55 {
					foodUpds = append(foodUpds, foodUpd{id: id, tier: tier, gi: gi})
				}
			}
		}
		fRows.Close()
	}

	linkMetaByMeal := make(map[int]foodMeta)
	if lRows, err := conn.Query(`
		SELECT l.meal_id, COALESCE(f.brand,''), COALESCE(f.ingredients_text,'')
		FROM meal_food_links l
		JOIN foods f ON f.id = l.food_id
		ORDER BY l.id ASC`); err == nil {
		for lRows.Next() {
			var mealID int
			var brand, ing string
			if lRows.Scan(&mealID, &brand, &ing) != nil {
				continue
			}
			if _, exists := linkMetaByMeal[mealID]; !exists && (strings.TrimSpace(brand) != "" || strings.TrimSpace(ing) != "") {
				linkMetaByMeal[mealID] = foodMeta{brand: brand, ing: ing}
			}
		}
		lRows.Close()
	}

	var mealUpds []mealUpd
	if mRows, err := conn.Query(`SELECT id, name, COALESCE(ingredients_text,''), carbs_g, sugar_g, fat_g, protein_g, fiber_g, glycemic_index FROM meals WHERE glycemic_index > 0 AND glycemic_index <= 45 AND carbs_g >= 15.0`); err == nil {
		for mRows.Next() {
			var id, oldGI int
			var name, ing string
			var c, s, f, p, fib float64
			if mRows.Scan(&id, &name, &ing, &c, &s, &f, &p, &fib, &oldGI) != nil {
				continue
			}
			brand := ""
			if strings.TrimSpace(ing) == "" {
				if lm, ok := linkMetaByMeal[id]; ok {
					brand = lm.brand
					ing = lm.ing
				}
			}
			if strings.TrimSpace(ing) == "" {
				ln := strings.ToLower(strings.TrimSpace(name))
				if fm, ok := foodMetaByName[ln]; ok {
					brand = fm.brand
					ing = fm.ing
				} else {
					stripped := ln
					if idx := strings.Index(stripped, "x "); idx > 0 && idx < 8 {
						if v, pErr := strconv.ParseFloat(stripped[:idx], 64); pErr == nil && v > 0 {
							stripped = strings.TrimSpace(stripped[idx+2:])
						}
					}
					if idx := strings.Index(stripped, " ("); idx > 0 {
						stripped = strings.TrimSpace(stripped[:idx])
					}
					if fm, ok := foodMetaByName[stripped]; ok {
						brand = fm.brand
						ing = fm.ing
					}
				}
			}
			_, gi, _, _ := foodlib.InferGIFromMacrosAndName(name, brand, ing, c, s, f, p, fib)
			if gi > oldGI && gi >= 55 {
				mealUpds = append(mealUpds, mealUpd{id: id, gi: gi})
			}
		}
		mRows.Close()
	}

	tx, err := conn.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()

	for _, u := range foodUpds {
		if _, err := tx.Exec(`UPDATE foods SET glycemic_index = ?, gi_tier = ? WHERE id = ?`, u.gi, u.tier, u.id); err != nil {
			log.Printf("[Migration] stale low-GI food update failed (id=%d): %v", u.id, err)
			return
		}
	}
	for _, u := range mealUpds {
		if _, err := tx.Exec(`UPDATE meals SET glycemic_index = ? WHERE id = ?`, u.gi, u.id); err != nil {
			log.Printf("[Migration] stale low-GI meal update failed (id=%d): %v", u.id, err)
			return
		}
	}
	if _, err := tx.Exec(`INSERT INTO core_migrations (name, applied_at) VALUES (?, ?)`,
		staleLowGIBackfillMigrationID, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return
	}
	if err := tx.Commit(); err != nil {
		return
	}
	log.Printf("[Migration] Backfilled stale low-GI rows: foods=%d meals=%d", len(foodUpds), len(mealUpds))
}

const staleLowViscosityBackfillMigrationID = "stale_low_viscosity_backfill_v1_2026_12_26"

// applyStaleLowViscosityBackfillMigration runs once per SQLite DB to repair
// legacy food-matrix entries tagged with viscosity in (0, 0.25] before
// non-liquid viscosity bands were separated above PureLiquidViscZero (0.26).
// Manual overrides are preserved, matching meal_food_links rows are synced, and
// linked meals.viscosity snapshots are recomputed via macro-weighted aggregation.
func applyStaleLowViscosityBackfillMigration(conn *sql.DB) {
	if conn == nil {
		return
	}
	if _, err := conn.Exec(`CREATE TABLE IF NOT EXISTS core_migrations (
		name TEXT PRIMARY KEY,
		applied_at DATETIME NOT NULL
	)`); err != nil {
		return
	}
	var count int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM core_migrations WHERE name = ?`, staleLowViscosityBackfillMigrationID).Scan(&count); err != nil || count > 0 {
		return
	}

	type foodUpd struct {
		id          int
		newVisc     float64
		newForm     string
		viscChanged bool
	}

	var foodUpds []foodUpd
	fRows, err := conn.Query(`
		SELECT id, name, COALESCE(category,''), COALESCE(physical_form,''),
		       COALESCE(serving_desc,''), COALESCE(ingredients_text,''),
		       COALESCE(matrix_source,''), viscosity
		FROM foods
		WHERE viscosity IS NOT NULL AND viscosity > 0 AND viscosity <= 0.25`)
	if err != nil {
		return
	}
	for fRows.Next() {
		var id int
		var name, cat, form, srv, ing, src string
		var oldVisc float64
		if fRows.Scan(&id, &name, &cat, &form, &srv, &ing, &src, &oldVisc) != nil {
			continue
		}
		newVisc, newForm, changed := foodlib.ReclassifyStaleLowViscosity(name, cat, form, srv, ing, src, oldVisc)
		if !changed {
			continue
		}
		foodUpds = append(foodUpds, foodUpd{
			id:          id,
			newVisc:     newVisc,
			newForm:     newForm,
			viscChanged: newVisc != oldVisc,
		})
	}
	fRows.Close()

	tx, err := conn.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()

	affectedMealIDs := make(map[int]struct{})
	var linksUpdated int64
	for _, u := range foodUpds {
		if _, err := tx.Exec(`UPDATE foods SET viscosity = ?, physical_form = ? WHERE id = ?`, u.newVisc, u.newForm, u.id); err != nil {
			log.Printf("[Migration] stale low-viscosity food update failed (id=%d): %v", u.id, err)
			return
		}
		if !u.viscChanged {
			continue
		}
		res, err := tx.Exec(`UPDATE meal_food_links SET viscosity = ? WHERE food_id = ? AND COALESCE(viscosity, -1) != ?`, u.newVisc, u.id, u.newVisc)
		if err != nil {
			log.Printf("[Migration] stale low-viscosity link update failed (food_id=%d): %v", u.id, err)
			return
		}
		if n, err := res.RowsAffected(); err == nil {
			linksUpdated += n
		}
		mRows, err := tx.Query(`SELECT DISTINCT meal_id FROM meal_food_links WHERE food_id = ?`, u.id)
		if err != nil {
			log.Printf("[Migration] stale low-viscosity meal lookup failed (food_id=%d): %v", u.id, err)
			return
		}
		for mRows.Next() {
			var mid int
			if mRows.Scan(&mid) == nil {
				affectedMealIDs[mid] = struct{}{}
			}
		}
		mRows.Close()
	}

	var mealsUpdated int64
	for mealID := range affectedMealIDs {
		cRows, err := tx.Query(`
			SELECT l.servings, f.carbs_g, f.fat_g, f.protein_g, COALESCE(f.physical_form,''),
			       l.solid_lag_min, l.matrix_coupling, l.viscosity,
			       COALESCE(l.ingredients_text,''), COALESCE(l.matrix_source,'')
			FROM meal_food_links l
			JOIN foods f ON f.id = l.food_id
			WHERE l.meal_id = ?`, mealID)
		if err != nil {
			log.Printf("[Migration] stale low-viscosity component query failed (meal_id=%d): %v", mealID, err)
			return
		}
		var comps []foodlib.MealMatrixComponent
		for cRows.Next() {
			var c foodlib.MealMatrixComponent
			var lag, coup, visc sql.NullFloat64
			if cRows.Scan(&c.Servings, &c.CarbsG, &c.FatG, &c.ProteinG, &c.PhysicalForm, &lag, &coup, &visc, &c.IngredientsText, &c.MatrixSource) != nil {
				continue
			}
			if lag.Valid {
				v := lag.Float64
				c.SolidLagMin = &v
			}
			if coup.Valid {
				v := coup.Float64
				c.MatrixCoupling = &v
			}
			if visc.Valid {
				v := visc.Float64
				c.Viscosity = &v
			}
			comps = append(comps, c)
		}
		cRows.Close()

		snap := foodlib.ComputeWeightedMealMatrixSnapshot(comps)
		if snap.Viscosity == nil {
			continue
		}
		res, err := tx.Exec(`UPDATE meals SET viscosity = ? WHERE id = ? AND COALESCE(viscosity, -1) != ?`, *snap.Viscosity, mealID, *snap.Viscosity)
		if err != nil {
			log.Printf("[Migration] stale low-viscosity meal update failed (meal_id=%d): %v", mealID, err)
			return
		}
		if n, err := res.RowsAffected(); err == nil {
			mealsUpdated += n
		}
	}

	if _, err := tx.Exec(`INSERT INTO core_migrations (name, applied_at) VALUES (?, ?)`,
		staleLowViscosityBackfillMigrationID, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return
	}
	if err := tx.Commit(); err != nil {
		return
	}
	log.Printf("[Migration] Backfilled stale low-viscosity rows: foods=%d links=%d meals=%d", len(foodUpds), linksUpdated, mealsUpdated)
}

// FetchChampionParameters fetches the current valid champion tuning parameters from the database.
// Filters out legacy or rail-pinned / high-RMSE fits so corrupted calibrations fall back cleanly.
func FetchChampionParameters() []float64 {
	defaultParams := optimizer.DefaultStubbingtonParams()
	if db == nil {
		return defaultParams
	}

	var pIS, pGER, pEGP, pIA, pMeal, pDecay, pFat, pProtein, pAutoBasal, pVG float64
	var pGlucagonSens, pGlucagonRate, pKg4, pTauCGM, pSympGain, pKm0, pKtrMult, pRenalMult float64
	var pSympWithdraw, pSympNHGUInhib, pADawn, pAFotf, pAFotfIR float64
	err := db.QueryRow(`
		SELECT p_is, p_ger, p_egp, p_ia, p_meal, p_decay, p_fat, p_protein, p_autobasal, p_vg,
		       p_glucagon_sens, p_glucagon_rate, p_kg4, p_tau_cgm, p_symp_gain, p_km0, p_ktr_mult, p_renal_mult,
		       COALESCE(p_symp_withdraw, 0.0), COALESCE(p_symp_nhgu_inhib, 0.0),
		       COALESCE(p_a_dawn, 0.20), COALESCE(p_a_fotf, 0.40), COALESCE(p_a_fotf_ir, 0.0)
		FROM patient_parameters
		WHERE `+validChampionWhere+`
		ORDER BY created_at DESC LIMIT 1
	`).Scan(&pIS, &pGER, &pEGP, &pIA, &pMeal, &pDecay, &pFat, &pProtein, &pAutoBasal, &pVG,
		&pGlucagonSens, &pGlucagonRate, &pKg4, &pTauCGM, &pSympGain, &pKm0, &pKtrMult, &pRenalMult,
		&pSympWithdraw, &pSympNHGUInhib, &pADawn, &pAFotf, &pAFotfIR)
	if err != nil {
		return defaultParams
	}

	return []float64{
		pIS, pGER, pEGP, pIA, pMeal, pDecay, pFat, pProtein, pAutoBasal, pVG,
		pGlucagonSens, pGlucagonRate, pKg4, pTauCGM, pSympGain, pKm0, pKtrMult, pRenalMult,
		pSympWithdraw, pSympNHGUInhib, stubbington.ClampADawn(pADawn), stubbington.ClampAFotf(pAFotf), stubbington.ClampAFotfIR(pAFotfIR),
	}
}

// SaveChallengerParameters saves a new parameter set and promotes it to champion if requested.
func SaveChallengerParameters(params []float64, rmse float64, promote bool) error {
	return SaveChallengerParametersWithTier(params, rmse, promote, "tier1_metabolic", 0.0)
}

// SaveChallengerParametersWithTier saves a new parameter set tagged with its
// calibration tier and effective body weight (recording was_promoted=1 on
// promoted rows so Tier 2 cadence history survives later Tier 1 promotions).
func SaveChallengerParametersWithTier(params []float64, rmse float64, promote bool, tier string, weightKg float64) error {
	if db == nil {
		return fmt.Errorf("database unavailable")
	}
	tier = strings.TrimSpace(tier)
	if tier == "" {
		tier = "tier1_metabolic"
	}
	if math.IsNaN(weightKg) || math.IsInf(weightKg, 0) || weightKg < 0 {
		weightKg = 0.0
	}

	dbMu.Lock()
	defer dbMu.Unlock()

	if promote {
		// Demote existing champions
		_, err := db.Exec(`UPDATE patient_parameters SET is_champion = 0 WHERE is_champion = 1`)
		if err != nil {
			log.Printf("[DB] Error demoting champions: %v", err)
		}
	}

	champInt := 0
	if promote {
		champInt = 1
	}

	var pIA float64 = 1.0
	if len(params) > 3 {
		pIA = params[3]
	}
	var pMeal float64 = 1.0
	if len(params) > 4 {
		pMeal = params[4]
	}
	var pDecay float64 = 0.0
	if len(params) > 5 {
		pDecay = params[5]
	}
	var pFat float64 = 1.0
	if len(params) > 6 {
		pFat = params[6]
	}
	var pProtein float64 = 1.0
	if len(params) > 7 {
		pProtein = params[7]
	}
	var pAutoBasal float64 = 1.0
	if len(params) > 8 {
		pAutoBasal = params[8]
	}
	var pVG float64 = 1.0
	if len(params) > 9 {
		pVG = params[9]
	}
	var pGlucagonSens float64 = 0.01
	if len(params) > 10 {
		pGlucagonSens = params[10]
	}
	var pGlucagonRate float64 = 0.02
	if len(params) > 11 {
		pGlucagonRate = params[11]
	}
	var pKg4 float64 = 0.02
	if len(params) > 12 {
		pKg4 = params[12]
	}
	var pTauCGM float64 = 1.0
	if len(params) > 13 {
		pTauCGM = params[13]
	}
	var pSympGain float64 = stubbington.DefaultSympGain
	if len(params) > 14 {
		pSympGain = params[14]
	}
	var pKm0 float64 = 1.0
	if len(params) > 15 {
		pKm0 = params[15]
	}
	var pKtrMult float64 = 1.0
	if len(params) > 16 {
		pKtrMult = params[16]
	}
	var pRenalMult float64 = 1.0
	if len(params) > 17 {
		pRenalMult = params[17]
	}
	var pSympWithdraw float64 = 0.0
	if len(params) > 18 {
		pSympWithdraw = params[18]
	}
	var pSympNHGUInhib float64 = 0.0
	if len(params) > 19 {
		pSympNHGUInhib = params[19]
	}
	var pADawn float64 = stubbington.DefaultADawn
	if len(params) > 20 {
		pADawn = stubbington.ClampADawn(params[20])
	}
	var pAFotf float64 = stubbington.DefaultAFotf
	if len(params) > 21 {
		pAFotf = stubbington.ClampAFotf(params[21])
	}
	var pAFotfIR float64 = stubbington.DefaultAFotfIR
	if len(params) > 22 {
		pAFotfIR = stubbington.ClampAFotfIR(params[22])
	}

	// Auto-migrate columns if needed
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_kg4 REAL DEFAULT 0.02`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_tau_cgm REAL DEFAULT 1.0`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_symp_gain REAL DEFAULT 0.30`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_km0 REAL DEFAULT 1.0`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_ktr_mult REAL DEFAULT 1.0`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_renal_mult REAL DEFAULT 1.0`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_symp_withdraw REAL NOT NULL DEFAULT 0.0`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_symp_nhgu_inhib REAL NOT NULL DEFAULT 0.0`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_a_dawn REAL NOT NULL DEFAULT 0.20`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_a_fotf REAL NOT NULL DEFAULT 0.40`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_a_fotf_ir REAL NOT NULL DEFAULT 0.0`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN model_version TEXT DEFAULT 'legacy'`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN calibration_tier TEXT NOT NULL DEFAULT 'tier1_metabolic'`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN was_promoted INTEGER NOT NULL DEFAULT 0`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN calibration_weight_kg REAL NOT NULL DEFAULT 0.0`)

	_, err := db.Exec(`
		INSERT INTO patient_parameters (created_at, is_champion, p_is, p_ger, p_egp, p_ia, p_meal, p_decay, p_fat, p_protein, p_autobasal, p_vg, p_glucagon_sens, p_glucagon_rate, p_kg4, p_tau_cgm, p_symp_gain, p_km0, p_ktr_mult, p_renal_mult, p_symp_withdraw, p_symp_nhgu_inhib, p_a_dawn, p_a_fotf, p_a_fotf_ir, model_version, calibration_tier, was_promoted, calibration_weight_kg, eval_rmse)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, time.Now().UTC(), champInt, params[0], params[1], params[2], pIA, pMeal, pDecay, pFat, pProtein, pAutoBasal, pVG, pGlucagonSens, pGlucagonRate, pKg4, pTauCGM, pSympGain, pKm0, pKtrMult, pRenalMult, pSympWithdraw, pSympNHGUInhib, pADawn, pAFotf, pAFotfIR, "stubbington_map_v4", tier, champInt, weightKg, rmse)

	if err != nil {
		log.Printf("[DB] Error inserting new parameters: %v", err)
		return err
	}

	return nil
}

// GetLastTier2PromotionMeta returns the timestamp and effective weight of the
// most recent promoted tier2_structural calibration (surviving later Tier 1 promotions).
func GetLastTier2PromotionMeta(conn *sql.DB) (createdAt time.Time, weightKg float64, ok bool) {
	if conn == nil {
		return time.Time{}, 0, false
	}
	var tsStr string
	var wKg float64
	err := conn.QueryRow(`SELECT created_at, COALESCE(calibration_weight_kg, 0.0)
		FROM patient_parameters
		WHERE calibration_tier = 'tier2_structural'
		  AND model_version = 'stubbington_map_v4'
		  AND (is_champion = 1 OR was_promoted = 1)
		ORDER BY id DESC LIMIT 1`).Scan(&tsStr, &wKg)
	if err != nil {
		return time.Time{}, 0, false
	}
	ts, parseErr := parseFlexibleTimestamp(tsStr)
	if parseErr != nil {
		return time.Time{}, 0, false
	}
	return ts.UTC(), wKg, true
}

// ResetChampionToBaseline demotes active champion rows so the model returns to
// neutral 1.0x population baseline defaults while preserving historical rows.
func ResetChampionToBaseline() error {
	if db == nil {
		return fmt.Errorf("database unavailable")
	}

	dbMu.Lock()
	defer dbMu.Unlock()

	_, err := db.Exec(`UPDATE patient_parameters SET is_champion = 0 WHERE is_champion = 1`)
	if err != nil {
		log.Printf("[DB] Error resetting champion to baseline: %v", err)
		return err
	}
	return nil
}

// ─── Day-to-Day Overlay (AGP) ───────────────────────────────────────────────

// TrendBucket holds percentile statistics for a single 5-minute slot in the 24h overlay.
type TrendBucket struct {
	MinuteOfDay int     `json:"minute"` // 0–1435 (5-min resolution)
	TimeLabel   string  `json:"label"`  // e.g. "14:30"
	P10         float64 `json:"p10"`
	P25         float64 `json:"p25"`
	P50         float64 `json:"p50"` // median
	P75         float64 `json:"p75"`
	P90         float64 `json:"p90"`
	Count       int     `json:"count"` // number of readings in this bucket
}

// DayTrace holds one day's BG readings, normalized to minutes-since-midnight.
type DayTrace struct {
	Date   string          `json:"date"` // "2026-05-22"
	Points []DayTracePoint `json:"points"`
}

type DayTracePoint struct {
	Minute int     `json:"minute"`
	BG     float64 `json:"bg"`
}

// EventSummary aggregates meals/insulin by 6-hour time-of-day block.
type EventSummary struct {
	Block        string  `json:"block"` // "Overnight", "Morning", "Afternoon", "Evening"
	StartHour    int     `json:"start_hour"`
	EndHour      int     `json:"end_hour"`
	AvgCarbs     float64 `json:"avg_carbs"`
	AvgInsulin   float64 `json:"avg_insulin"`
	TotalCarbs   float64 `json:"total_carbs"`
	TotalInsulin float64 `json:"total_insulin"`
	MealCount    int     `json:"meal_count"`
	InsulinCount int     `json:"insulin_count"`
	DayCount     int     `json:"day_count"`
	TIR          float64 `json:"tir"` // Time in range for this block
	TBR          float64 `json:"tbr"` // Time below range
	TAR          float64 `json:"tar"` // Time above range
}

type TrendOverlayData struct {
	Days            int            `json:"days"`
	Bands           []TrendBucket  `json:"bands"` // 288 buckets (24h × 12/hr)
	DayTraces       []DayTrace     `json:"day_traces"`
	PredictionBands []TrendBucket  `json:"prediction_bands"` // Model predictions overlaid
	EventSummary    []EventSummary `json:"event_summary"`    // 4 blocks
}

func GetTrendOverlayData(days int) (*TrendOverlayData, error) {
	if db == nil {
		return &TrendOverlayData{}, nil
	}

	now := time.Now()
	startTime := now.AddDate(0, 0, -days)
	localZone := now.Location()

	data := &TrendOverlayData{
		Days:            days,
		Bands:           make([]TrendBucket, 288),
		DayTraces:       []DayTrace{},
		PredictionBands: make([]TrendBucket, 288),
		EventSummary:    make([]EventSummary, 4),
	}

	// Initialize band buckets
	for i := 0; i < 288; i++ {
		minute := i * 5
		h := minute / 60
		m := minute % 60
		label := fmt.Sprintf("%02d:%02d", h, m)
		data.Bands[i] = TrendBucket{MinuteOfDay: minute, TimeLabel: label}
		data.PredictionBands[i] = TrendBucket{MinuteOfDay: minute, TimeLabel: label}
	}

	// Initialize event summary blocks
	blocks := []struct {
		name       string
		start, end int
	}{
		{"Overnight", 0, 6}, {"Morning", 6, 12}, {"Afternoon", 12, 18}, {"Evening", 18, 24},
	}
	for i, b := range blocks {
		data.EventSummary[i] = EventSummary{Block: b.name, StartHour: b.start, EndHour: b.end, DayCount: days}
	}

	// ── 1. Fetch all BG readings and bucket them ──────────────────────────
	bgRows, err := db.Query(`SELECT timestamp, value_mgdl FROM bg_readings WHERE timestamp >= ? ORDER BY timestamp ASC`, startTime.UTC())
	if err != nil {
		return nil, err
	}
	defer bgRows.Close()

	// Collect readings per bucket AND per day
	bucketValues := make([][]float64, 288)
	for i := range bucketValues {
		bucketValues[i] = []float64{}
	}
	dayMap := make(map[string][]DayTracePoint)

	for bgRows.Next() {
		var ts time.Time
		var val float64
		if err := bgRows.Scan(&ts, &val); err != nil || val <= 0 {
			continue
		}

		// Convert to local time for time-of-day calculation
		localTs := ts.In(localZone)
		minuteOfDay := localTs.Hour()*60 + localTs.Minute()
		bucketIdx := minuteOfDay / 5
		if bucketIdx >= 288 {
			bucketIdx = 287
		}
		bucketValues[bucketIdx] = append(bucketValues[bucketIdx], val)

		// Track per-day traces
		dateKey := localTs.Format("2006-01-02")
		dayMap[dateKey] = append(dayMap[dateKey], DayTracePoint{Minute: minuteOfDay, BG: val})

		// TIR/TBR/TAR for event summary
		hour := localTs.Hour()
		blockIdx := hour / 6
		if blockIdx >= 4 {
			blockIdx = 3
		}
		total := &data.EventSummary[blockIdx]
		if val < 70 {
			total.TBR++
		} else if val > 180 {
			total.TAR++
		} else {
			total.TIR++
		}
	}

	// Compute percentiles for each bucket
	for i, vals := range bucketValues {
		if len(vals) == 0 {
			continue
		}
		sortedVals := make([]float64, len(vals))
		copy(sortedVals, vals)
		sortFloats(sortedVals)
		n := len(sortedVals)
		data.Bands[i].P10 = sortedVals[int(float64(n)*0.10)]
		data.Bands[i].P25 = sortedVals[int(float64(n)*0.25)]
		data.Bands[i].P50 = sortedVals[n/2]
		data.Bands[i].P75 = sortedVals[int(math.Min(float64(n-1), float64(n)*0.75))]
		data.Bands[i].P90 = sortedVals[int(math.Min(float64(n-1), float64(n)*0.90))]
		data.Bands[i].Count = n
	}

	// Build day traces
	for date, points := range dayMap {
		data.DayTraces = append(data.DayTraces, DayTrace{Date: date, Points: points})
	}

	// Finalize TIR/TBR/TAR as percentages
	for i := range data.EventSummary {
		s := &data.EventSummary[i]
		total := s.TIR + s.TBR + s.TAR
		if total > 0 {
			s.TIR = (s.TIR / total) * 100
			s.TBR = (s.TBR / total) * 100
			s.TAR = (s.TAR / total) * 100
		}
	}

	// ── 2. Fetch predictions and overlay ──────────────────────────────────
	predBucketValues := make([][]float64, 288)
	for i := range predBucketValues {
		predBucketValues[i] = []float64{}
	}

	predRows, err := db.Query(`SELECT created_at, curve_json FROM predictions WHERE created_at >= ?`, startTime.UTC())
	if err == nil {
		defer predRows.Close()
		for predRows.Next() {
			var createdAt time.Time
			var curveJson string
			if err := predRows.Scan(&createdAt, &curveJson); err != nil {
				continue
			}
			var curve []float64
			if err := json.Unmarshal([]byte(curveJson), &curve); err != nil {
				continue
			}
			// Each curve point is 5 minutes apart, starting from createdAt
			for i, val := range curve {
				if val <= 0 {
					continue
				}
				predTime := createdAt.Add(time.Duration(i*5) * time.Minute).In(localZone)
				minuteOfDay := predTime.Hour()*60 + predTime.Minute()
				bucketIdx := minuteOfDay / 5
				if bucketIdx >= 288 {
					bucketIdx = 287
				}
				predBucketValues[bucketIdx] = append(predBucketValues[bucketIdx], val)
			}
		}
	}

	for i, vals := range predBucketValues {
		if len(vals) == 0 {
			continue
		}
		sortedVals := make([]float64, len(vals))
		copy(sortedVals, vals)
		sortFloats(sortedVals)
		n := len(sortedVals)
		data.PredictionBands[i].P50 = sortedVals[n/2]
		data.PredictionBands[i].P25 = sortedVals[int(float64(n)*0.25)]
		data.PredictionBands[i].P75 = sortedVals[int(math.Min(float64(n-1), float64(n)*0.75))]
		data.PredictionBands[i].Count = n
	}

	// ── 3. Fetch meals and insulin events ─────────────────────────────────
	mealRows, err := db.Query(`SELECT timestamp, carbs_g FROM meals WHERE timestamp >= ?`, startTime.UTC())
	if err == nil {
		defer mealRows.Close()
		for mealRows.Next() {
			var ts time.Time
			var carbs float64
			if err := mealRows.Scan(&ts, &carbs); err != nil {
				continue
			}
			hour := ts.In(localZone).Hour()
			blockIdx := hour / 6
			if blockIdx >= 4 {
				blockIdx = 3
			}
			data.EventSummary[blockIdx].TotalCarbs += carbs
			data.EventSummary[blockIdx].MealCount++
		}
	}

	insulinRows, err := db.Query(`SELECT timestamp, units FROM insulin_doses WHERE timestamp >= ?`, startTime.UTC())
	if err == nil {
		defer insulinRows.Close()
		for insulinRows.Next() {
			var ts time.Time
			var units float64
			if err := insulinRows.Scan(&ts, &units); err != nil {
				continue
			}
			hour := ts.In(localZone).Hour()
			blockIdx := hour / 6
			if blockIdx >= 4 {
				blockIdx = 3
			}
			data.EventSummary[blockIdx].TotalInsulin += units
			data.EventSummary[blockIdx].InsulinCount++
		}
	}

	// Compute averages per day
	for i := range data.EventSummary {
		s := &data.EventSummary[i]
		if days > 0 {
			s.AvgCarbs = s.TotalCarbs / float64(days)
			s.AvgInsulin = s.TotalInsulin / float64(days)
		}
	}

	return data, nil
}

// sortFloats sorts a float64 slice in ascending order (insertion sort for small slices).
func sortFloats(a []float64) {
	for i := 1; i < len(a); i++ {
		key := a[i]
		j := i - 1
		for j >= 0 && a[j] > key {
			a[j+1] = a[j]
			j--
		}
		a[j+1] = key
	}
}

// AblationResult stores the outcome of a single ablation configuration run.
type AblationResult struct {
	ID           int                `json:"id"`
	StudyID      string             `json:"studyId"`
	CreatedAt    string             `json:"createdAt"`
	ConfigName   string             `json:"configName"`
	Description  string             `json:"description"`
	ExtRef       string             `json:"extRef"`
	EvalRMSE     float64            `json:"evalRmse"`
	Params       []float64          `json:"params"`
	Divergence   map[string]float64 `json:"divergence"`   // param_name → % change from production
	Predictions  []float64          `json:"predictions"`  // predicted BG trajectory for overlay
	Actuals      []float64          `json:"actuals"`      // actual CGM values for overlay
	CGEGAOverall float64            `json:"cgegaOverall"` // overall % clinically accurate
	CGEGABenign  float64            `json:"cgegaBenign"`  // % clinically acceptable
	CGEGAHypo    float64            `json:"cgegaHypo"`    // hypo region accuracy %
	CGEGAEu      float64            `json:"cgegaEu"`      // euglycemia region accuracy %
	CGEGAHyper   float64            `json:"cgegaHyper"`   // hyperglycemia region accuracy %
}

// SaveAblationResult stores a single ablation run result.
// Uses upsert: if a result for this study_id + config_name already exists, it's replaced.
func SaveAblationResult(result AblationResult) error {
	conn := getDB()
	if conn == nil {
		return fmt.Errorf("database unavailable")
	}

	dbMu.Lock()
	defer dbMu.Unlock()

	// Auto-migrate: add study_id column if it doesn't exist
	conn.Exec(`ALTER TABLE ablation_results ADD COLUMN study_id TEXT NOT NULL DEFAULT 'default'`)
	// Auto-migrate: add CG-EGA and actuals columns
	conn.Exec(`ALTER TABLE ablation_results ADD COLUMN actuals_json TEXT DEFAULT '[]'`)
	conn.Exec(`ALTER TABLE ablation_results ADD COLUMN cgega_overall REAL DEFAULT 0`)
	conn.Exec(`ALTER TABLE ablation_results ADD COLUMN cgega_benign REAL DEFAULT 0`)
	conn.Exec(`ALTER TABLE ablation_results ADD COLUMN cgega_hypo REAL DEFAULT 0`)
	conn.Exec(`ALTER TABLE ablation_results ADD COLUMN cgega_eu REAL DEFAULT 0`)
	conn.Exec(`ALTER TABLE ablation_results ADD COLUMN cgega_hyper REAL DEFAULT 0`)

	paramsJSON, _ := json.Marshal(result.Params)
	divJSON, _ := json.Marshal(result.Divergence)
	predsJSON, _ := json.Marshal(result.Predictions)
	actualsJSON, _ := json.Marshal(result.Actuals)

	studyID := result.StudyID
	if studyID == "" {
		studyID = "default"
	}

	// Delete any existing result for this study_id + config_name (upsert)
	conn.Exec(`DELETE FROM ablation_results WHERE study_id = ? AND config_name = ?`, studyID, result.ConfigName)

	_, err := conn.Exec(`
		INSERT INTO ablation_results (study_id, created_at, config_name, config_description, ext_ref, eval_rmse, params_json, divergence_json, predictions_json, actuals_json, cgega_overall, cgega_benign, cgega_hypo, cgega_eu, cgega_hyper)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, studyID, time.Now().UTC(), result.ConfigName, result.Description, result.ExtRef, result.EvalRMSE, string(paramsJSON), string(divJSON), string(predsJSON), string(actualsJSON), result.CGEGAOverall, result.CGEGABenign, result.CGEGAHypo, result.CGEGAEu, result.CGEGAHyper)

	if err != nil {
		log.Printf("[DB] Error saving ablation result: %v", err)
		return err
	}

	log.Printf("[Ablation] Checkpoint saved for '%s': RMSE=%.2f [study=%s]", result.ConfigName, result.EvalRMSE, studyID)
	return nil
}

// FetchAllAblationResults retrieves all stored ablation study results, ordered by config name.
func FetchAllAblationResults() ([]AblationResult, error) {
	conn := getDB()
	if conn == nil {
		return nil, fmt.Errorf("database unavailable")
	}

	// Try with CG-EGA columns first (latest schema)
	rows, err := conn.Query(`
		SELECT id, COALESCE(study_id, 'default'), created_at, config_name, config_description, ext_ref, eval_rmse,
		       params_json, divergence_json, predictions_json,
		       COALESCE(actuals_json, '[]'), COALESCE(cgega_overall, 0), COALESCE(cgega_benign, 0),
		       COALESCE(cgega_hypo, 0), COALESCE(cgega_eu, 0), COALESCE(cgega_hyper, 0)
		FROM ablation_results
		ORDER BY config_name ASC
	`)
	if err != nil {
		// Fallback: try without CG-EGA columns
		rows, err = conn.Query(`
			SELECT id, COALESCE(study_id, 'default'), created_at, config_name, config_description, ext_ref, eval_rmse, params_json, divergence_json, predictions_json
			FROM ablation_results
			ORDER BY config_name ASC
		`)
		if err != nil {
			// Final fallback: no study_id column
			rows, err = conn.Query(`
				SELECT id, created_at, config_name, config_description, ext_ref, eval_rmse, params_json, divergence_json, predictions_json
				FROM ablation_results
				ORDER BY config_name ASC
			`)
			if err != nil {
				return nil, err
			}
			defer rows.Close()

			var results []AblationResult
			for rows.Next() {
				var r AblationResult
				var paramsStr, divStr, predsStr string
				err := rows.Scan(&r.ID, &r.CreatedAt, &r.ConfigName, &r.Description, &r.ExtRef, &r.EvalRMSE, &paramsStr, &divStr, &predsStr)
				if err != nil {
					continue
				}
				r.StudyID = "default"
				json.Unmarshal([]byte(paramsStr), &r.Params)
				json.Unmarshal([]byte(divStr), &r.Divergence)
				json.Unmarshal([]byte(predsStr), &r.Predictions)
				results = append(results, r)
			}
			return results, nil
		}
		defer rows.Close()

		var results []AblationResult
		for rows.Next() {
			var r AblationResult
			var paramsStr, divStr, predsStr string
			err := rows.Scan(&r.ID, &r.StudyID, &r.CreatedAt, &r.ConfigName, &r.Description, &r.ExtRef, &r.EvalRMSE, &paramsStr, &divStr, &predsStr)
			if err != nil {
				continue
			}
			json.Unmarshal([]byte(paramsStr), &r.Params)
			json.Unmarshal([]byte(divStr), &r.Divergence)
			json.Unmarshal([]byte(predsStr), &r.Predictions)
			results = append(results, r)
		}
		return results, nil
	}
	defer rows.Close()

	var results []AblationResult
	for rows.Next() {
		var r AblationResult
		var paramsStr, divStr, predsStr, actualsStr string
		err := rows.Scan(&r.ID, &r.StudyID, &r.CreatedAt, &r.ConfigName, &r.Description, &r.ExtRef, &r.EvalRMSE,
			&paramsStr, &divStr, &predsStr, &actualsStr,
			&r.CGEGAOverall, &r.CGEGABenign, &r.CGEGAHypo, &r.CGEGAEu, &r.CGEGAHyper)
		if err != nil {
			log.Printf("[DB] Error scanning ablation result: %v", err)
			continue
		}
		json.Unmarshal([]byte(paramsStr), &r.Params)
		json.Unmarshal([]byte(divStr), &r.Divergence)
		json.Unmarshal([]byte(predsStr), &r.Predictions)
		json.Unmarshal([]byte(actualsStr), &r.Actuals)
		results = append(results, r)
	}

	return results, nil
}

// FetchCompletedAblationConfigs returns a set of config names that already have
// results for the given study_id. Used for resumability — the runner skips these.
func FetchCompletedAblationConfigs(studyID string) map[string]bool {
	conn := getDB()
	if conn == nil {
		return nil
	}

	if studyID == "" {
		studyID = "default"
	}

	completed := make(map[string]bool)

	rows, err := conn.Query(`SELECT config_name FROM ablation_results WHERE study_id = ?`, studyID)
	if err != nil {
		// Probably pre-migration, no study_id column yet
		return completed
	}
	defer rows.Close()

	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			completed[name] = true
		}
	}

	return completed
}

// ClearAblationResults removes all stored ablation results (for re-running studies).
func ClearAblationResults() error {
	conn := getDB()
	if conn == nil {
		return fmt.Errorf("database unavailable")
	}

	dbMu.Lock()
	defer dbMu.Unlock()

	_, err := conn.Exec(`DELETE FROM ablation_results`)
	if err != nil {
		log.Printf("[DB] Error clearing ablation results: %v", err)
		return err
	}

	log.Printf("[Ablation] Cleared all ablation results")
	return nil
}

// QueryTrailingMeanBG returns the causal mean glucose (mg/dL) from bg_readings
// strictly preceding beforeUTC over the lookback window. Returns 0 when conn is
// nil, beforeUTC is zero, window <= 0, or fewer than minSamples valid readings exist.
func QueryTrailingMeanBG(conn *sql.DB, beforeUTC time.Time, window time.Duration, minSamples int) float64 {
	if conn == nil || beforeUTC.IsZero() || window <= 0 {
		return 0
	}
	if minSamples < 1 {
		minSamples = 1
	}
	var cnt int
	var avg float64
	err := conn.QueryRow(
		`SELECT COUNT(*), COALESCE(AVG(value_mgdl), 0)
		 FROM bg_readings
		 WHERE value_mgdl > 0
		   AND julianday(timestamp) >= julianday(?)
		   AND julianday(timestamp) < julianday(?)`,
		beforeUTC.Add(-window).UTC().Format(time.RFC3339),
		beforeUTC.UTC().Format(time.RFC3339),
	).Scan(&cnt, &avg)
	if err != nil || cnt < minSamples || avg <= 0 || math.IsNaN(avg) || math.IsInf(avg, 0) {
		return 0
	}
	return avg
}
