package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"sync"
	"time"

	"betadaemon/core/mpc"

	_ "github.com/mattn/go-sqlite3"
)

var (
	db     *sql.DB
	dbMu   sync.Mutex
	dbPath string
)

func init() {
	dbPath = getDBPath()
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

	// Ensure the predictions table exists
	_, err = conn.Exec(`CREATE TABLE IF NOT EXISTS predictions (
		id INTEGER PRIMARY KEY AUTOINCREMENT, 
		created_at DATETIME NOT NULL, 
		curve_json TEXT NOT NULL
	)`)
	if err != nil {
		log.Printf("Failed to initialize predictions table: %v", err)
	}

	// Ensure the foods table exists
	_, err = conn.Exec(`CREATE TABLE IF NOT EXISTS foods (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL UNIQUE,
		category TEXT NOT NULL DEFAULT 'Uncategorized',
		serving_desc TEXT NOT NULL,
		carbs_g REAL NOT NULL,
		fat_g REAL NOT NULL,
		protein_g REAL NOT NULL,
		sugar_g REAL NOT NULL
	)`)
	if err != nil {
		log.Printf("Failed to initialize foods table: %v", err)
	}

	// Add migration for "category" column in foods if it doesn't exist
	_, err = conn.Exec(`ALTER TABLE foods ADD COLUMN category TEXT NOT NULL DEFAULT 'Uncategorized'`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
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

	// Add migration for "fiber_g" column in foods if it doesn't exist
	_, err = conn.Exec(`ALTER TABLE foods ADD COLUMN fiber_g REAL NOT NULL DEFAULT 0.0`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	// Add migration for "gi_tier" column in foods if it doesn't exist
	_, err = conn.Exec(`ALTER TABLE foods ADD COLUMN gi_tier TEXT NOT NULL DEFAULT ''`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	// Add migration for "glycemic_index" column in foods if it doesn't exist
	_, err = conn.Exec(`ALTER TABLE foods ADD COLUMN glycemic_index INTEGER NOT NULL DEFAULT 0`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	// Add migration for "glycemic_index" column in meals if it doesn't exist
	_, err = conn.Exec(`ALTER TABLE meals ADD COLUMN glycemic_index INTEGER NOT NULL DEFAULT 0`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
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
	_, err = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_vg REAL NOT NULL DEFAULT 0.90`)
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

	// Add migration for CGM Sensor Lag Time Constant
	_, err = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_tau_cgm REAL NOT NULL DEFAULT 1.0`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	// Add migration for Symp Gain
	_, err = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_symp_gain REAL NOT NULL DEFAULT 0.15`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

	// Add migration for Km0 Multiplier
	_, err = conn.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_km0 REAL NOT NULL DEFAULT 0.60`)
	if err != nil {
		// This will commonly error if the column already exists, which is fine
	}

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
		actual_dose REAL,
		user_notes TEXT,
		p_is REAL NOT NULL DEFAULT 1.0,
		p_ia REAL NOT NULL DEFAULT 1.0,
		p_abg REAL NOT NULL DEFAULT 1.0,
		outcome_2hr_bg REAL,
		outcome_notes TEXT,
		predicted_trajectory TEXT
	)`)
	if err != nil {
		log.Printf("Failed to create recommendation_log table: %v", err)
	}
	// Migration for predicted_trajectory if table already existed
	_, _ = conn.Exec(`ALTER TABLE recommendation_log ADD COLUMN predicted_trajectory TEXT`)
	// Migration for user_action label
	_, _ = conn.Exec(`ALTER TABLE recommendation_log ADD COLUMN user_action TEXT`)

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
		"icr":       10.0,  // 1U per 10g carbs
		"cf":        40.0,  // 1U per 40 mg/dL above target
		"target_bg": 110.0, // Target BG in mg/dL
	} {
		conn.Exec(`INSERT OR IGNORE INTO user_settings (key, value) VALUES (?, ?)`, k, v)
	}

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
}

// UserSettings holds the user's clinical ratios
type UserSettings struct {
	ICR      float64 `json:"icr"`       // Insulin-to-carb ratio (grams per unit)
	CF       float64 `json:"cf"`        // Correction factor (mg/dL per unit)
	TargetBG float64 `json:"target_bg"` // Target blood glucose
}

func GetUserSettings() UserSettings {
	settings := UserSettings{ICR: 10.0, CF: 40.0, TargetBG: 110.0}
	conn := getDB()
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
		if err := rows.Scan(&key, &value); err == nil {
			switch key {
			case "icr":
				settings.ICR = value
			case "cf":
				settings.CF = value
			case "target_bg":
				settings.TargetBG = value
			}
		}
	}
	return settings
}

func SaveUserSettings(s UserSettings) error {
	conn := getDB()
	if conn == nil {
		return fmt.Errorf("database not available")
	}
	for k, v := range map[string]float64{
		"icr":       s.ICR,
		"cf":        s.CF,
		"target_bg": s.TargetBG,
	} {
		_, err := conn.Exec(`INSERT OR REPLACE INTO user_settings (key, value) VALUES (?, ?)`, k, v)
		if err != nil {
			return err
		}
	}
	return nil
}

// RecommendationLogEntry represents a single logbook entry
type RecommendationLogEntry struct {
	ID                   int       `json:"id"`
	CreatedAt            string    `json:"created_at"`
	StartingBG           float64   `json:"starting_bg"`
	ModelName            string    `json:"model_name"`
	LSTMEnabled          bool      `json:"lstm_enabled"`
	MealCarbsG           float64   `json:"meal_carbs_g"`
	MealFatG             float64   `json:"meal_fat_g"`
	MealProteinG         float64   `json:"meal_protein_g"`
	RecommendedImmediate float64   `json:"recommended_immediate"`
	RecommendedDelayed   float64   `json:"recommended_delayed"`
	RecommendedDelayMin  int       `json:"recommended_delay_min"`
	RecommendedPrebolus  int       `json:"recommended_prebolus_min"`
	ActualDose           *float64  `json:"actual_dose"`
	UserNotes            *string   `json:"user_notes"`
	PIS                  float64   `json:"p_is"`
	PIA                  float64   `json:"p_ia"`
	PABG                 float64   `json:"p_abg"`
	Outcome2hrBG         *float64  `json:"outcome_2hr_bg"`
	OutcomeNotes         *string   `json:"outcome_notes"`
	PredictedTrajectory  []float64 `json:"predicted_trajectory"`
	UserAction           *string   `json:"user_action"`
}

// SaveRecommendationLog inserts a new logbook entry
func SaveRecommendationLog(entry RecommendationLogEntry) (int64, error) {
	if db == nil {
		return 0, nil
	}
	champParams := FetchChampionParameters()
	pIS, pIA, pABG := champParams[0], champParams[3], champParams[8]

	// Serialize the predicted trajectory as JSON
	var trajJSON *string
	if len(entry.PredictedTrajectory) > 0 {
		b, _ := json.Marshal(entry.PredictedTrajectory)
		s := string(b)
		trajJSON = &s
	}

	result, err := db.Exec(`INSERT INTO recommendation_log 
		(created_at, starting_bg, model_name, lstm_enabled, meal_carbs_g, meal_fat_g, meal_protein_g,
		 recommended_immediate, recommended_delayed, recommended_delay_min, recommended_prebolus_min,
		 actual_dose, user_notes, p_is, p_ia, p_abg, predicted_trajectory)
		VALUES (datetime('now'), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		entry.StartingBG, entry.ModelName, entry.LSTMEnabled,
		entry.MealCarbsG, entry.MealFatG, entry.MealProteinG,
		entry.RecommendedImmediate, entry.RecommendedDelayed,
		entry.RecommendedDelayMin, entry.RecommendedPrebolus,
		entry.ActualDose, entry.UserNotes,
		pIS, pIA, pABG, trajJSON,
	)
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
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
	return entries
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
	cutoff := time.Now().UTC().Add(-time.Duration(hours) * time.Hour).Format(time.RFC3339)
	rows, err := db.Query(
		`SELECT id, timestamp, medication, dose_mg, COALESCE(notes, '') 
		 FROM medication_doses WHERE timestamp > ? ORDER BY timestamp ASC`, cutoff,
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
	ID             int     `json:"id"`
	CreatedAt      string  `json:"created_at"`
	EventTimestamp string  `json:"event_timestamp"`
	EventType      string  `json:"event_type"`
	Label          string  `json:"label"`
	Starred        bool    `json:"starred"`
	Notes          string  `json:"notes"`
	CarbsG         float64 `json:"carbs_g"`
	InsulinU       float64 `json:"insulin_u"`
	StartingBG     float64 `json:"starting_bg"`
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
		`SELECT id, created_at, event_timestamp, event_type, label, starred, COALESCE(notes, ''), carbs_g, insulin_u, starting_bg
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
		if err := rows.Scan(&cs.ID, &cs.CreatedAt, &cs.EventTimestamp, &cs.EventType, &cs.Label, &starred, &cs.Notes, &cs.CarbsG, &cs.InsulinU, &cs.StartingBG); err != nil {
			continue
		}
		cs.Starred = starred == 1
		studies = append(studies, cs)
	}
	return studies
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

// AutoDetectCaseStudies scans the last N hours of history for interesting events
// (meals, corrections, hypos) and pins them. Events within 30 minutes are merged.
func AutoDetectCaseStudies(scanHours int) (int, error) {
	if db == nil {
		return 0, fmt.Errorf("database not initialized")
	}

	cutoff := time.Now().UTC().Add(-time.Duration(scanHours) * time.Hour)
	may24th := time.Date(2026, time.May, 24, 0, 0, 0, 0, time.UTC)
	if cutoff.Before(may24th) {
		cutoff = may24th
	}

	// Fetch existing pinned event timestamps to avoid duplicates
	existing := make(map[string]bool)
	rows, err := db.Query(`SELECT event_timestamp FROM case_studies`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var ts string
			rows.Scan(&ts)
			existing[ts] = true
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
		`SELECT timestamp, SUM(carbs_g), SUM(fat_g), SUM(protein_g) FROM meals
		 WHERE timestamp > ? AND carbs_g >= 10 GROUP BY strftime('%Y-%m-%d %H:%M', timestamp, '-2 minutes')
		 ORDER BY timestamp ASC`, cutoff.Format(time.RFC3339))
	if err == nil {
		defer mealRows.Close()
		for mealRows.Next() {
			var tsStr string
			var carbs, fat, protein float64
			mealRows.Scan(&tsStr, &carbs, &fat, &protein)
			ts, _ := time.Parse("2006-01-02 15:04:05.999999999Z07:00", tsStr)
			if ts.IsZero() {
				ts, _ = time.Parse(time.RFC3339, tsStr)
			}
			if ts.IsZero() {
				continue
			}
			label := fmt.Sprintf("%.0fg carbs", carbs)
			if fat > 5 {
				label += fmt.Sprintf(" + %.0fg fat", fat)
			}
			candidates = append(candidates, candidateEvent{
				timestamp: ts, eventType: "meal", label: label,
				carbsG: carbs, startingBG: 0,
			})
		}
	}

	// Detect correction boluses ≥1.0U (insulin without a meal within ±15 min)
	bolusRows, err := db.Query(
		`SELECT i.timestamp, i.units FROM insulin_doses i
		 WHERE i.timestamp > ? AND i.units >= 1.0
		 AND NOT EXISTS (
			SELECT 1 FROM meals m WHERE m.carbs_g >= 5
			AND m.timestamp BETWEEN datetime(i.timestamp, '-15 minutes') AND datetime(i.timestamp, '+15 minutes')
		 )
		 ORDER BY i.timestamp ASC`, cutoff.Format(time.RFC3339))
	if err == nil {
		defer bolusRows.Close()
		for bolusRows.Next() {
			var tsStr string
			var units float64
			bolusRows.Scan(&tsStr, &units)
			ts, _ := time.Parse("2006-01-02 15:04:05.999999999Z07:00", tsStr)
			if ts.IsZero() {
				ts, _ = time.Parse(time.RFC3339, tsStr)
			}
			if ts.IsZero() {
				continue
			}
			candidates = append(candidates, candidateEvent{
				timestamp: ts, eventType: "correction",
				label:    fmt.Sprintf("%.1fU correction", units),
				insulinU: units,
			})
		}
	}

	// Detect hypo episodes (BG ≤ 65)
	hypoRows, err := db.Query(
		`SELECT MIN(timestamp), MIN(value_mgdl) FROM bg_readings
		 WHERE timestamp > ? AND value_mgdl <= 65
		 GROUP BY strftime('%Y-%m-%d %H', timestamp)
		 ORDER BY timestamp ASC`, cutoff.Format(time.RFC3339))
	if err == nil {
		defer hypoRows.Close()
		for hypoRows.Next() {
			var tsStr string
			var minBG float64
			hypoRows.Scan(&tsStr, &minBG)
			ts, _ := time.Parse("2006-01-02 15:04:05.999999999Z07:00", tsStr)
			if ts.IsZero() {
				ts, _ = time.Parse(time.RFC3339, tsStr)
			}
			if ts.IsZero() {
				continue
			}
			candidates = append(candidates, candidateEvent{
				timestamp: ts, eventType: "hypo",
				label:      fmt.Sprintf("Hypo (%.0f mg/dL)", minBG),
				startingBG: minBG,
			})
		}
	}

	// Merge events within 30 minutes and save
	pinned := 0
	var lastPinned time.Time
	for _, c := range candidates {
		// Skip if too close to last pinned event
		if !lastPinned.IsZero() && c.timestamp.Sub(lastPinned) < 30*time.Minute {
			continue
		}
		// Skip if already pinned (by timestamp)
		eventTS := c.timestamp.UTC().Format(time.RFC3339)
		if existing[eventTS] {
			continue
		}
		// Look up the BG at event time
		if c.startingBG == 0 {
			var bg sql.NullFloat64
			db.QueryRow(`SELECT value_mgdl FROM bg_readings WHERE timestamp <= ? ORDER BY timestamp DESC LIMIT 1`,
				c.timestamp.Format(time.RFC3339)).Scan(&bg)
			if bg.Valid {
				c.startingBG = bg.Float64
			}
		}
		// Look up any insulin near meals
		if c.eventType == "meal" && c.insulinU == 0 {
			var ins sql.NullFloat64
			db.QueryRow(`SELECT SUM(units) FROM insulin_doses WHERE timestamp BETWEEN datetime(?, '-15 minutes') AND datetime(?, '+15 minutes')`,
				c.timestamp.Format(time.RFC3339), c.timestamp.Format(time.RFC3339)).Scan(&ins)
			if ins.Valid {
				c.insulinU = ins.Float64
				if c.insulinU > 0 {
					c.label += fmt.Sprintf(" + %.1fU", c.insulinU)
				}
			}
		}

		_, err := SaveCaseStudy(eventTS, c.eventType, c.label, c.carbsG, c.insulinU, c.startingBG)
		if err == nil {
			pinned++
			lastPinned = c.timestamp
		}
	}

	log.Printf("[CaseStudy] Auto-detected %d events from last %d hours", pinned, scanHours)
	return pinned, nil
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

type Meal struct {
	ID        int       `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Name      string    `json:"name"`
	CarbsG    float64   `json:"carbs_g"`
	FatG      float64   `json:"fat_g"`
	ProteinG  float64   `json:"protein_g"`
	SugarG    float64   `json:"sugar_g"`
	FiberG    float64   `json:"fiber_g"`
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

// FetchHistoryIntervals retrieves history data starting from startBucket for numSteps intervals.
func FetchHistoryIntervals(startBucket time.Time, numSteps int) []mpc.TimeStep {
	history := make([]mpc.TimeStep, numSteps)
	if db == nil {
		return history // Return dummy history if DB is unavailable
	}

	var lastValidBG float64 = 100.0 // Default fallback
	lastMealTime := getLastMealTimeBefore(startBucket)

	for i := 0; i < numSteps; i++ {
		bucketTime := startBucket.Add(time.Duration(i*5) * time.Minute)
		bucketEnd := bucketTime.Add(5 * time.Minute)

		// CRITICAL: Use datetime() to normalize stored timestamps before comparison.
		// The DB has mixed formats: BG readings use space-separated timestamps from
		// the go-sqlite3 driver ("2006-01-02 15:04:05+00:00"), while manually-edited
		// meals use RFC3339 ("2006-01-02T15:04:05Z"). datetime() normalizes both to
		// canonical "YYYY-MM-DD HH:MM:SS" for correct string comparison.
		bucketTimeStr := bucketTime.UTC().Format("2006-01-02 15:04:05")
		bucketEndStr := bucketEnd.UTC().Format("2006-01-02 15:04:05")

		var avgBg sql.NullFloat64
		_ = db.QueryRow(`SELECT AVG(value_mgdl) FROM bg_readings WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`, bucketTimeStr, bucketEndStr).Scan(&avgBg)

		var sumCarbs, sumFat, sumProtein, sumSugars, sumFiber, weightedGI sql.NullFloat64
		_ = db.QueryRow(`SELECT SUM(carbs_g), SUM(fat_g), SUM(protein_g), SUM(sugar_g), SUM(fiber_g), CASE WHEN SUM(carbs_g) > 0 THEN SUM(carbs_g * glycemic_index) / SUM(carbs_g) ELSE 0 END FROM meals WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`, bucketTimeStr, bucketEndStr).Scan(&sumCarbs, &sumFat, &sumProtein, &sumSugars, &sumFiber, &weightedGI)

		var sumInsulin sql.NullFloat64
		_ = db.QueryRow(`SELECT SUM(units) FROM insulin_doses WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`,
			bucketTimeStr, bucketEndStr).Scan(&sumInsulin)

		var activeBasalRate sql.NullFloat64
		_ = db.QueryRow(`SELECT rate_u_hr FROM basal_rates WHERE datetime(timestamp) <= datetime(?) ORDER BY datetime(timestamp) DESC LIMIT 1`, bucketEndStr).Scan(&activeBasalRate)

		// Fetch activity data (steps in this 5-min bucket)
		var sumSteps sql.NullFloat64
		_ = db.QueryRow(`SELECT SUM(steps) FROM activity_data WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`, bucketTimeStr, bucketEndStr).Scan(&sumSteps)

		bg := lastValidBG
		if avgBg.Valid && avgBg.Float64 > 0 {
			bg = avgBg.Float64
			lastValidBG = bg
		}

		// Time encoding for LSTM
		hour := float64(bucketTime.Hour()) + float64(bucketTime.Minute())/60.0
		timeSin := math.Sin(2.0 * math.Pi * hour / 24.0)
		timeCos := math.Cos(2.0 * math.Pi * hour / 24.0)

		if sumCarbs.Valid && sumCarbs.Float64 > 0 {
			lastMealTime = bucketTime
		}
		timeSinceMeal := bucketTime.Sub(lastMealTime).Minutes()
		if timeSinceMeal < 0 {
			timeSinceMeal = 0
		}

		history[i] = mpc.TimeStep{
			Timestamp:     bucketTime.Format(time.RFC3339),
			BGError:       bg, // Will be diffed against model prediction in ML layer
			CarbsG:        0.0,
			FatG:          0.0,
			ProteinG:      0.0,
			SugarsG:       0.0,
			FiberG:        0.0,
			ActiveInsulin: 0.0,
			BasalRateUHr:  0.0, // Glooko micro-boluses ARE the basal — don't double-count
			TimeSin:       timeSin,
			TimeCos:       timeCos,
			TimeSinceMeal: timeSinceMeal,
		}

		if sumCarbs.Valid {
			history[i].CarbsG = sumCarbs.Float64
		}
		if sumFat.Valid {
			history[i].FatG = sumFat.Float64
		}
		if sumProtein.Valid {
			history[i].ProteinG = sumProtein.Float64
		}
		if sumSugars.Valid {
			history[i].SugarsG = sumSugars.Float64
		}
		if sumFiber.Valid {
			history[i].FiberG = sumFiber.Float64
		}
		if weightedGI.Valid {
			history[i].GlycemicIndex = weightedGI.Float64
		}
		if sumInsulin.Valid {
			history[i].ActiveInsulin = sumInsulin.Float64
		}
		if activeBasalRate.Valid {
			history[i].BasalRateUHr = activeBasalRate.Float64
		}
		if sumSteps.Valid && sumSteps.Float64 > 0 {
			history[i].StepRate = sumSteps.Float64 / 5.0 // steps/min
		}
	}

	return history
}

// FetchExtendedHistoryFromDB retrieves history for a specific number of hours.
func FetchExtendedHistoryFromDB(hours int) []mpc.TimeStep {
	if db == nil {
		return make([]mpc.TimeStep, 0) // Return empty if DB is unavailable
	}

	now := time.Now().UTC()
	startBucket := now.Add(-time.Duration(hours) * time.Hour)

	var firstBGStr sql.NullString
	err := db.QueryRow(`SELECT MIN(timestamp) FROM bg_readings`).Scan(&firstBGStr)

	if err == nil && firstBGStr.Valid {
		if firstBG, err := time.Parse("2006-01-02 15:04:05.999999999Z07:00", firstBGStr.String); err == nil {
			if firstBG.After(startBucket) {
				startBucket = firstBG
			}
		} else if firstBG, err := time.Parse(time.RFC3339, firstBGStr.String); err == nil {
			if firstBG.After(startBucket) {
				startBucket = firstBG
			}
		}
	}

	startBucket = startBucket.Truncate(5 * time.Minute)

	totalDuration := now.Sub(startBucket)
	// Ceil ensures the final partial bucket (covering the current moment) is always included.
	// Without this, insulin/meals logged in the last few minutes are invisible until
	// the next 5-minute boundary rolls over.
	numSteps := int(math.Ceil(totalDuration.Minutes() / 5))

	if numSteps <= 0 {
		return make([]mpc.TimeStep, 0)
	}

	history := make([]mpc.TimeStep, numSteps)

	var lastValidBG float64 = 100.0 // Default fallback
	lastMealTime := getLastMealTimeBefore(startBucket)

	for i := 0; i < numSteps; i++ {
		bucketTime := startBucket.Add(time.Duration(i*5) * time.Minute)
		bucketEnd := bucketTime.Add(5 * time.Minute)

		// CRITICAL: Use datetime() to normalize stored timestamps before comparison.
		// See FetchHistoryIntervals comment for full explanation.
		bucketTimeStr := bucketTime.UTC().Format("2006-01-02 15:04:05")
		bucketEndStr := bucketEnd.UTC().Format("2006-01-02 15:04:05")

		var avgBg sql.NullFloat64
		_ = db.QueryRow(`SELECT AVG(value_mgdl) FROM bg_readings WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`, bucketTimeStr, bucketEndStr).Scan(&avgBg)

		var sumCarbs, sumFat, sumProtein, sumSugars, sumFiber, weightedGIExt sql.NullFloat64
		_ = db.QueryRow(`SELECT SUM(carbs_g), SUM(fat_g), SUM(protein_g), SUM(sugar_g), SUM(fiber_g), CASE WHEN SUM(carbs_g) > 0 THEN SUM(carbs_g * glycemic_index) / SUM(carbs_g) ELSE 0 END FROM meals WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`, bucketTimeStr, bucketEndStr).Scan(&sumCarbs, &sumFat, &sumProtein, &sumSugars, &sumFiber, &weightedGIExt)

		var sumInsulin sql.NullFloat64
		_ = db.QueryRow(`SELECT SUM(units) FROM insulin_doses WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`,
			bucketTimeStr, bucketEndStr).Scan(&sumInsulin)

		var activeBasalRate sql.NullFloat64
		_ = db.QueryRow(`SELECT rate_u_hr FROM basal_rates WHERE datetime(timestamp) <= datetime(?) ORDER BY datetime(timestamp) DESC LIMIT 1`, bucketEndStr).Scan(&activeBasalRate)

		// Fetch activity data (steps in this 5-min bucket)
		var sumStepsExt sql.NullFloat64
		_ = db.QueryRow(`SELECT SUM(steps) FROM activity_data WHERE datetime(timestamp) >= datetime(?) AND datetime(timestamp) < datetime(?)`, bucketTimeStr, bucketEndStr).Scan(&sumStepsExt)

		bg := lastValidBG
		if avgBg.Valid && avgBg.Float64 > 0 {
			bg = avgBg.Float64
			lastValidBG = bg
		}

		hour := float64(bucketTime.Hour()) + float64(bucketTime.Minute())/60.0
		timeSin := math.Sin(2.0 * math.Pi * hour / 24.0)
		timeCos := math.Cos(2.0 * math.Pi * hour / 24.0)

		if sumCarbs.Valid && sumCarbs.Float64 > 0 {
			lastMealTime = bucketTime
		}
		timeSinceMeal := bucketTime.Sub(lastMealTime).Minutes()
		if timeSinceMeal < 0 {
			timeSinceMeal = 0
		}

		history[i] = mpc.TimeStep{
			Timestamp:     bucketTime.Format(time.RFC3339),
			BGError:       bg,
			CarbsG:        0.0,
			FatG:          0.0,
			ProteinG:      0.0,
			SugarsG:       0.0,
			FiberG:        0.0,
			ActiveInsulin: 0.0,
			BasalRateUHr:  0.0, // Glooko micro-boluses ARE the basal — don't double-count
			TimeSin:       timeSin,
			TimeCos:       timeCos,
			TimeSinceMeal: timeSinceMeal,
		}

		if sumCarbs.Valid {
			history[i].CarbsG = sumCarbs.Float64
		}
		if sumFat.Valid {
			history[i].FatG = sumFat.Float64
		}
		if sumProtein.Valid {
			history[i].ProteinG = sumProtein.Float64
		}
		if sumSugars.Valid {
			history[i].SugarsG = sumSugars.Float64
		}
		if sumFiber.Valid {
			history[i].FiberG = sumFiber.Float64
		}
		if weightedGIExt.Valid {
			history[i].GlycemicIndex = weightedGIExt.Float64
		}
		if sumInsulin.Valid {
			history[i].ActiveInsulin = sumInsulin.Float64
		}
		if activeBasalRate.Valid {
			history[i].BasalRateUHr = activeBasalRate.Float64
		}
		if sumStepsExt.Valid && sumStepsExt.Float64 > 0 {
			history[i].StepRate = sumStepsExt.Float64 / 5.0 // steps/min
		}
	}

	// Second pass: Spread out macros to mirror real-world eating duration
	// This ensures historical evaluation and SystemID do not teleport massive meals instantly.
	historyWithSpread := make([]mpc.TimeStep, numSteps)
	copy(historyWithSpread, history)

	// Clear macros in the target array so we can re-distribute them
	for i := 0; i < numSteps; i++ {
		historyWithSpread[i].CarbsG = 0.0
		historyWithSpread[i].FatG = 0.0
		historyWithSpread[i].ProteinG = 0.0
		historyWithSpread[i].SugarsG = 0.0
		historyWithSpread[i].FiberG = 0.0
	}

	for i := 0; i < numSteps; i++ {
		totalMacroMass := history[i].CarbsG + history[i].FatG + history[i].ProteinG + history[i].FiberG
		if totalMacroMass > 0 {
			mealDurationMin := int(math.Max(1.0, math.Ceil(totalMacroMass/22.0)))
			steps := int(math.Ceil(float64(mealDurationMin) / 5.0))
			if steps < 1 {
				steps = 1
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
			}
		}
	}

	return historyWithSpread
}

func LogMealWithTime(ts time.Time, name string, carbs, fat, protein, sugar, fiber float64, glycemicIndex int) error {
	conn := getDB()
	if conn == nil {
		return fmt.Errorf("database unavailable")
	}

	for attempt := 0; attempt < 2; attempt++ {
		result, err := conn.Exec(`INSERT INTO meals (timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			ts, name, carbs, fat, protein, sugar, fiber, glycemicIndex)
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
			return err
		}

		// Verify the write actually persisted
		insertedID, _ := result.LastInsertId()
		var verifyID int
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
			return fmt.Errorf("meal write verification failed: %w", verifyErr)
		}

		log.Printf("[LogMeal] Recorded %s (%.0fg carbs, %.0fg fat, %.0fg protein) [verified id=%d] at %s", name, carbs, fat, protein, verifyID, ts.Format(time.RFC3339))
		return nil
	}
	return fmt.Errorf("meal write failed after retry")
}

func LogMeal(name string, carbs, fat, protein, sugar, fiber float64, glycemicIndex int) error {
	return LogMealWithTime(time.Now().UTC(), name, carbs, fat, protein, sugar, fiber, glycemicIndex)
}

func GetMeals() ([]Meal, error) {
	if db == nil {
		return nil, nil
	}

	rows, err := db.Query(`SELECT id, timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g FROM meals ORDER BY timestamp DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var meals []Meal
	for rows.Next() {
		var m Meal
		if err := rows.Scan(&m.ID, &m.Timestamp, &m.Name, &m.CarbsG, &m.FatG, &m.ProteinG, &m.SugarG, &m.FiberG); err != nil {
			return nil, err
		}
		meals = append(meals, m)
	}
	return meals, nil
}

func UpdateMeal(id int, timestamp time.Time, name string, carbs, fat, protein, sugar, fiber float64) error {
	if db == nil {
		return nil
	}
	_, err := db.Exec(`UPDATE meals SET timestamp=?, name=?, carbs_g=?, fat_g=?, protein_g=?, sugar_g=?, fiber_g=? WHERE id=?`,
		timestamp.UTC(), name, carbs, fat, protein, sugar, fiber, id)
	return err
}

func DeleteMeal(id int) error {
	if db == nil {
		return nil
	}
	_, err := db.Exec(`DELETE FROM meals WHERE id=?`, id)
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

func LogInsulinWithTime(ts time.Time, units float64, insulinType string) error {
	conn := getDB()
	if conn == nil {
		return fmt.Errorf("database unavailable")
	}

	for attempt := 0; attempt < 2; attempt++ {
		result, err := conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?)`,
			ts, units, insulinType)
		if err != nil {
			log.Printf("[LogInsulin] FAILED to insert %.2fU %s: %v", units, insulinType, err)
			if attempt == 0 {
				log.Printf("[LogInsulin] Attempting DB reconnect and retry...")
				dbMu.Lock()
				reconnectDB()
				conn = db
				dbMu.Unlock()
				continue
			}
			return err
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
			return fmt.Errorf("insulin write verification failed: %w", verifyErr)
		}

		log.Printf("[LogInsulin] Recorded %.2fU %s [verified id=%d] at %s", units, insulinType, verifyID, ts.Format(time.RFC3339))
		return nil
	}
	return fmt.Errorf("insulin write failed after retry")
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
	Timestamp string  `json:"timestamp"`
	Value     float64 `json:"value"`
}

type MealEvent struct {
	Timestamp string  `json:"timestamp"`
	CarbsG    float64 `json:"carbs_g"`
	FatG      float64 `json:"fat_g"`
	ProteinG  float64 `json:"protein_g"`
}

type InsulinEvent struct {
	Timestamp string  `json:"timestamp"`
	Units     float64 `json:"units"`
	Type      string  `json:"type"`
}

type ActivityEvent struct {
	Timestamp string `json:"timestamp"`
	Steps     int    `json:"steps"`
}

type HistoricalData struct {
	StartTime    string           `json:"start_time"`
	BGReadings   []BGReading      `json:"bg_readings"`
	Meals        []MealEvent      `json:"meals"`
	Insulin      []InsulinEvent   `json:"insulin"`
	Activity     []ActivityEvent  `json:"activity"`
	ForecastBand []ForecastBucket `json:"forecast_band"`
}

func GetHistoricalData(hours int) (*HistoricalData, error) {
	if db == nil {
		return &HistoricalData{}, nil
	}

	startTime := time.Now().UTC().Add(time.Duration(-hours) * time.Hour)

	data := &HistoricalData{
		StartTime:  startTime.Format(time.RFC3339),
		BGReadings: []BGReading{},
		Meals:      []MealEvent{},
		Insulin:    []InsulinEvent{},
		Activity:   []ActivityEvent{},
	}

	// Fetch BG Readings
	bgRows, err := db.Query(`SELECT timestamp, value_mgdl FROM bg_readings WHERE timestamp >= ? ORDER BY timestamp ASC`, startTime)
	if err != nil {
		return nil, err
	}
	defer bgRows.Close()
	for bgRows.Next() {
		var ts time.Time
		var val float64
		if err := bgRows.Scan(&ts, &val); err == nil {
			data.BGReadings = append(data.BGReadings, BGReading{Timestamp: ts.Format(time.RFC3339), Value: val})
		}
	}

	// Fetch Meals
	mealRows, err := db.Query(`SELECT timestamp, carbs_g, fat_g, protein_g FROM meals WHERE timestamp >= ? ORDER BY timestamp ASC`, startTime)
	if err != nil {
		return nil, err
	}
	defer mealRows.Close()
	for mealRows.Next() {
		var ts time.Time
		var carbs, fat, protein float64
		if err := mealRows.Scan(&ts, &carbs, &fat, &protein); err == nil {
			data.Meals = append(data.Meals, MealEvent{Timestamp: ts.Format(time.RFC3339), CarbsG: carbs, FatG: fat, ProteinG: protein})
		}
	}

	// Fetch Insulin
	insRows, err := db.Query(`SELECT timestamp, units, type FROM insulin_doses WHERE timestamp >= ? ORDER BY timestamp ASC`, startTime)
	if err != nil {
		return nil, err
	}
	defer insRows.Close()
	for insRows.Next() {
		var ts time.Time
		var units float64
		var insType string
		if err := insRows.Scan(&ts, &units, &insType); err == nil {
			data.Insulin = append(data.Insulin, InsulinEvent{Timestamp: ts.Format(time.RFC3339), Units: units, Type: insType})
		}
	}

	// Fetch Activity (step counts)
	actRows, err := db.Query(`SELECT timestamp, steps FROM activity_data WHERE timestamp >= ? AND steps > 0 ORDER BY timestamp ASC`, startTime)
	if err == nil {
		defer actRows.Close()
		for actRows.Next() {
			var ts time.Time
			var steps int
			if err := actRows.Scan(&ts, &steps); err == nil {
				data.Activity = append(data.Activity, ActivityEvent{Timestamp: ts.Format(time.RFC3339), Steps: steps})
			}
		}
	}

	// Calculate 24-hour historical prediction band
	// Fetch all predictions that could overlap with the 24 hour window
	predRows, err := db.Query(`
		SELECT created_at, curve_json FROM predictions 
		WHERE created_at >= ? AND created_at <= ?
		ORDER BY created_at ASC`, startTime.Add(-6*time.Hour), time.Now().UTC())

	if err == nil {
		defer predRows.Close()

		// Our timeline covers `hours` (e.g. 24) * 60 / 5 steps
		numSteps := (hours * 60) / 5
		band := make([]ForecastBucket, numSteps)
		for i := range band {
			band[i].Min = math.MaxFloat64
			band[i].Max = -math.MaxFloat64
			band[i].Mean = 0
			band[i].Count = 0
		}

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

			// Calculate index offset relative to startTime
			diffMinutes := createdAt.Sub(startTime).Minutes()
			offsetIntervals := int(math.Round(diffMinutes / 5.0))

			for i, val := range rawCurve {
				targetIdx := i + offsetIntervals
				targetTime := createdAt.Add(time.Duration(i*5) * time.Minute)

				// Terminate this prediction line if a disruptive event occurred between its creation and this target time
				invalidated := false
				for _, evtTime := range disruptiveEvents {
					if evtTime.After(createdAt) && !evtTime.After(targetTime) {
						invalidated = true
						break
					}
				}
				if invalidated {
					break // Stop processing this prediction curve entirely
				}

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

		for i := range band {
			if band[i].Count > 0 {
				band[i].Mean /= float64(band[i].Count)
			} else {
				band[i].Min = -1.0
				band[i].Max = -1.0
				band[i].Mean = -1.0
			}
		}

		data.ForecastBand = band
	}

	return data, nil
}

// FetchChampionParameters fetches the current champion tuning parameters from the database.
func FetchChampionParameters() []float64 {
	// HARDCODED for diagnostic pure-physics testing:
	return []float64{0.58, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.01, 0.02, 0.0, 1.0, 0.15, 1.00, 1.0, 1.5}

	defaultParams := []float64{1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.0, 0.90, 0.01, 0.02, 0.02, 1.0, 0.15, 0.60}
	if db == nil {
		return defaultParams
	}

	var pIS, pGER, pEGP, pIA, pMeal, pDecay, pFat, pProtein, pAutoBasal, pVG, pGlucagonSens, pGlucagonRate, pKg4, pTauCGM, pSympGain, pKm0 float64
	err := db.QueryRow(`
		SELECT p_is, p_ger, p_egp, p_ia, p_meal, p_decay, p_fat, p_protein, p_autobasal, p_vg, p_glucagon_sens, p_glucagon_rate, p_kg4, p_tau_cgm, p_symp_gain, p_km0
		FROM patient_parameters 
		WHERE is_champion = 1 
		ORDER BY created_at DESC LIMIT 1
	`).Scan(&pIS, &pGER, &pEGP, &pIA, &pMeal, &pDecay, &pFat, &pProtein, &pAutoBasal, &pVG, &pGlucagonSens, &pGlucagonRate, &pKg4, &pTauCGM, &pSympGain, &pKm0)

	if err != nil {
		// Fallback for previous schema (15 columns, no p_km0)
		errFallback0d := db.QueryRow(`
			SELECT p_is, p_ger, p_egp, p_ia, p_meal, p_decay, p_fat, p_protein, p_autobasal, p_vg, p_glucagon_sens, p_glucagon_rate, p_kg4, p_tau_cgm, p_symp_gain
			FROM patient_parameters 
			WHERE is_champion = 1 
			ORDER BY created_at DESC LIMIT 1
		`).Scan(&pIS, &pGER, &pEGP, &pIA, &pMeal, &pDecay, &pFat, &pProtein, &pAutoBasal, &pVG, &pGlucagonSens, &pGlucagonRate, &pKg4, &pTauCGM, &pSympGain)
		if errFallback0d == nil {
			return []float64{pIS, pGER, pEGP, pIA, pMeal, pDecay, pFat, pProtein, pAutoBasal, pVG, pGlucagonSens, pGlucagonRate, pKg4, pTauCGM, pSympGain, 0.60}
		}

		// Fallback for previous schema (14 columns, no p_symp_gain)
		errFallback0c := db.QueryRow(`
			SELECT p_is, p_ger, p_egp, p_ia, p_meal, p_decay, p_fat, p_protein, p_autobasal, p_vg, p_glucagon_sens, p_glucagon_rate, p_kg4, p_tau_cgm
			FROM patient_parameters 
			WHERE is_champion = 1 
			ORDER BY created_at DESC LIMIT 1
		`).Scan(&pIS, &pGER, &pEGP, &pIA, &pMeal, &pDecay, &pFat, &pProtein, &pAutoBasal, &pVG, &pGlucagonSens, &pGlucagonRate, &pKg4, &pTauCGM)
		if errFallback0c == nil {
			return []float64{pIS, pGER, pEGP, pIA, pMeal, pDecay, pFat, pProtein, pAutoBasal, pVG, pGlucagonSens, pGlucagonRate, pKg4, pTauCGM, 0.15, 0.60}
		}

		// Fallback for previous schema (13 columns, no p_tau_cgm)
		errFallback0b := db.QueryRow(`
			SELECT p_is, p_ger, p_egp, p_ia, p_meal, p_decay, p_fat, p_protein, p_autobasal, p_vg, p_glucagon_sens, p_glucagon_rate, p_kg4
			FROM patient_parameters 
			WHERE is_champion = 1 
			ORDER BY created_at DESC LIMIT 1
		`).Scan(&pIS, &pGER, &pEGP, &pIA, &pMeal, &pDecay, &pFat, &pProtein, &pAutoBasal, &pVG, &pGlucagonSens, &pGlucagonRate, &pKg4)
		if errFallback0b == nil {
			return []float64{pIS, pGER, pEGP, pIA, pMeal, pDecay, pFat, pProtein, pAutoBasal, pVG, pGlucagonSens, pGlucagonRate, pKg4, 1.0, 0.15, 0.60}
		}

		// Fallback for previous schema (12 columns, no p_kg4)
		errFallback0a := db.QueryRow(`
			SELECT p_is, p_ger, p_egp, p_ia, p_meal, p_decay, p_fat, p_protein, p_autobasal, p_vg, p_glucagon_sens, p_glucagon_rate
			FROM patient_parameters 
			WHERE is_champion = 1 
			ORDER BY created_at DESC LIMIT 1
		`).Scan(&pIS, &pGER, &pEGP, &pIA, &pMeal, &pDecay, &pFat, &pProtein, &pAutoBasal, &pVG, &pGlucagonSens, &pGlucagonRate)
		if errFallback0a == nil {
			return []float64{pIS, pGER, pEGP, pIA, pMeal, pDecay, pFat, pProtein, pAutoBasal, pVG, pGlucagonSens, pGlucagonRate, 0.02, 1.0, 0.15, 0.60}
		}

		// Fallback for previous schema (10 columns, no glucagon)
		errFallback0 := db.QueryRow(`
			SELECT p_is, p_ger, p_egp, p_ia, p_meal, p_decay, p_fat, p_protein, p_autobasal, p_vg
			FROM patient_parameters 
			WHERE is_champion = 1 
			ORDER BY created_at DESC LIMIT 1
		`).Scan(&pIS, &pGER, &pEGP, &pIA, &pMeal, &pDecay, &pFat, &pProtein, &pAutoBasal, &pVG)
		if errFallback0 == nil {
			return []float64{pIS, pGER, pEGP, pIA, pMeal, pDecay, pFat, pProtein, pAutoBasal, pVG, 0.01, 0.02, 0.02, 1.0, 0.15, 0.60}
		}

		// Fallback for even older schema (8 columns, no p_autobasal)
		errFallbackA := db.QueryRow(`
			SELECT p_is, p_ger, p_egp, p_ia, p_meal, p_decay, p_fat, p_protein
			FROM patient_parameters 
			WHERE is_champion = 1 
			ORDER BY created_at DESC LIMIT 1
		`).Scan(&pIS, &pGER, &pEGP, &pIA, &pMeal, &pDecay, &pFat, &pProtein)
		if errFallbackA == nil {
			return []float64{pIS, pGER, pEGP, pIA, pMeal, pDecay, pFat, pProtein, 1.0, 0.90, 0.01, 0.02, 0.02, 1.0, 0.15, 0.60}
		}

		// Fallback for even older schema (6 columns)
		errFallback1 := db.QueryRow(`
			SELECT p_is, p_ger, p_egp, p_ia, p_meal, p_decay
			FROM patient_parameters 
			WHERE is_champion = 1 
			ORDER BY created_at DESC LIMIT 1
		`).Scan(&pIS, &pGER, &pEGP, &pIA, &pMeal, &pDecay)
		if errFallback1 == nil {
			return []float64{pIS, pGER, pEGP, pIA, pMeal, pDecay, 1.0, 1.0, 1.0, 0.90, 0.01, 0.02, 0.02, 1.0, 0.15, 0.60}
		}

		// Fallback for 4-column schema
		errFallback2 := db.QueryRow(`
			SELECT p_is, p_ger, p_egp, p_ia
			FROM patient_parameters 
			WHERE is_champion = 1 
			ORDER BY created_at DESC LIMIT 1
		`).Scan(&pIS, &pGER, &pEGP, &pIA)
		if errFallback2 == nil {
			return []float64{pIS, pGER, pEGP, pIA, 1.0, 0.0, 1.0, 1.0, 1.0, 0.90, 0.01, 0.02, 0.02, 1.0, 0.15, 0.60}
		}
		// Fallback for 3-column schema
		errOlder := db.QueryRow(`
			SELECT p_is, p_ger, p_egp 
			FROM patient_parameters 
			WHERE is_champion = 1 
			ORDER BY created_at DESC LIMIT 1
		`).Scan(&pIS, &pGER, &pEGP)
		if errOlder == nil {
			return []float64{pIS, pGER, pEGP, 1.0, 1.0, 0.0, 1.0, 1.0, 1.0, 0.90, 0.01, 0.02, 0.02, 1.0, 0.15, 0.60}
		}
		return defaultParams
	}

	return []float64{pIS, pGER, pEGP, pIA, pMeal, pDecay, pFat, pProtein, pAutoBasal, pVG, pGlucagonSens, pGlucagonRate, pKg4, pTauCGM, pSympGain, pKm0}
}

// SaveChallengerParameters saves a new parameter set and promotes it to champion if requested.
func SaveChallengerParameters(params []float64, rmse float64, promote bool) error {
	if db == nil {
		return fmt.Errorf("database unavailable")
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
	var pVG float64 = 0.90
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
	var pSympGain float64 = 0.15
	if len(params) > 14 {
		pSympGain = params[14]
	}
	var pKm0 float64 = 0.60
	if len(params) > 15 {
		pKm0 = params[15]
	}

	// Auto-migrate: add new columns if they don't exist
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_kg4 REAL DEFAULT 0.02`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_tau_cgm REAL DEFAULT 1.0`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_symp_gain REAL DEFAULT 0.15`)
	db.Exec(`ALTER TABLE patient_parameters ADD COLUMN p_km0 REAL DEFAULT 0.60`)

	_, err := db.Exec(`
		INSERT INTO patient_parameters (created_at, is_champion, p_is, p_ger, p_egp, p_ia, p_meal, p_decay, p_fat, p_protein, p_autobasal, p_vg, p_glucagon_sens, p_glucagon_rate, p_kg4, p_tau_cgm, p_symp_gain, p_km0, eval_rmse)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, time.Now().UTC(), champInt, params[0], params[1], params[2], pIA, pMeal, pDecay, pFat, pProtein, pAutoBasal, pVG, pGlucagonSens, pGlucagonRate, pKg4, pTauCGM, pSympGain, pKm0, rmse)

	if err != nil {
		log.Printf("[DB] Error inserting new parameters: %v", err)
		return err
	}

	return nil
}

type FoodItem struct {
	ID            int     `json:"id"`
	Name          string  `json:"name"`
	Category      string  `json:"category"`
	ServingDesc   string  `json:"serving_desc"`
	CarbsG        float64 `json:"carbs_g"`
	FatG          float64 `json:"fat_g"`
	ProteinG      float64 `json:"protein_g"`
	SugarG        float64 `json:"sugar_g"`
	FiberG        float64 `json:"fiber_g"`
	GiTier        string  `json:"gi_tier"`
	GlycemicIndex int     `json:"glycemic_index"`
}

func FetchFoods() ([]FoodItem, error) {
	dbMu.Lock()
	defer dbMu.Unlock()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	rows, err := db.Query(`SELECT id, name, category, serving_desc, carbs_g, fat_g, protein_g, sugar_g, fiber_g, gi_tier, glycemic_index FROM foods ORDER BY category ASC, name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var foods []FoodItem
	for rows.Next() {
		var f FoodItem
		if err := rows.Scan(&f.ID, &f.Name, &f.Category, &f.ServingDesc, &f.CarbsG, &f.FatG, &f.ProteinG, &f.SugarG, &f.FiberG, &f.GiTier, &f.GlycemicIndex); err != nil {
			log.Printf("[DB] Error scanning food row: %v", err)
			continue
		}
		foods = append(foods, f)
	}
	return foods, nil
}

func AddFood(f FoodItem) error {
	dbMu.Lock()
	defer dbMu.Unlock()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	if f.Category == "" {
		f.Category = "Uncategorized"
	}

	_, err := db.Exec(`
		INSERT INTO foods (name, category, serving_desc, carbs_g, fat_g, protein_g, sugar_g, fiber_g, gi_tier, glycemic_index)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, f.Name, f.Category, f.ServingDesc, f.CarbsG, f.FatG, f.ProteinG, f.SugarG, f.FiberG, f.GiTier, f.GlycemicIndex)
	return err
}

func DeleteFood(id int) error {
	dbMu.Lock()
	defer dbMu.Unlock()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	_, err := db.Exec(`DELETE FROM foods WHERE id = ?`, id)
	return err
}

func EditFood(id int, f FoodItem) error {
	dbMu.Lock()
	defer dbMu.Unlock()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	if f.Category == "" {
		f.Category = "Uncategorized"
	}

	_, err := db.Exec(`
		UPDATE foods
		SET name = ?, category = ?, serving_desc = ?, carbs_g = ?, fat_g = ?, protein_g = ?, sugar_g = ?, fiber_g = ?, gi_tier = ?, glycemic_index = ?
		WHERE id = ?
	`, f.Name, f.Category, f.ServingDesc, f.CarbsG, f.FatG, f.ProteinG, f.SugarG, f.FiberG, f.GiTier, f.GlycemicIndex, id)
	return err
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
