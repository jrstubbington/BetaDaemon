package main

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/pkg/dbschema"

	_ "github.com/mattn/go-sqlite3"
)

const (
	vgFFMCoeff             = 1.78
	vgPriorRawMin          = 1.12
	vgPriorRawMax          = 1.72
	weightEWMALookbackDays = 14
	weightEWMATauDays      = 7.0
	defaultWeightKg        = 75.0
	defaultTargetBG        = 110.0
)

// EffectiveBodyComposition mirrors services/core/body_composition.go so the
// standalone CLI computes identical BW_eff, FFM, and VG_prior values from the
// isolated per-subject SQLite database.
type EffectiveBodyComposition struct {
	EffectiveWeightKg float64
	WeightSource      string
	WeightSamples14d  int
	BodyFatPct        float64
	FFMKg             float64
	FFMFrac           float64
	FFMSource         string
	VGPriorRaw        float64
	VGPriorMult       float64
}

func sanitizeSubjectFilename(subjectID string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(subjectID) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		case r == ' ' || r == '.':
			b.WriteByte('_')
		}
	}
	s := strings.Trim(b.String(), "_")
	if s == "" {
		return "subject"
	}
	return s
}

// OpenIsolatedSubjectDB creates an isolated WAL-enabled SQLite database for a
// single AZT1D subject and initializes BetaDaemon's real schema.
func OpenIsolatedSubjectDB(tmpDir, subjectID string) (*sql.DB, string, error) {
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return nil, "", fmt.Errorf("create temp db dir: %w", err)
	}
	dbPath := filepath.Join(tmpDir, sanitizeSubjectFilename(subjectID)+".db")
	// Ensure fresh isolation if reusing a directory path.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(dbPath + suffix)
	}
	dsn := fmt.Sprintf("file:%s?_journal_mode=WAL&_synchronous=NORMAL&_busy_timeout=5000", dbPath)
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, "", fmt.Errorf("open sqlite %s: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA busy_timeout=5000;`); err != nil {
		_ = db.Close()
		return nil, "", fmt.Errorf("configure sqlite pragmas: %w", err)
	}
	if err := InitBetaDaemonSchema(db); err != nil {
		_ = db.Close()
		return nil, "", fmt.Errorf("init schema for %s: %w", subjectID, err)
	}
	return db, dbPath, nil
}

// InitBetaDaemonSchema creates BetaDaemon's real core tables (matching
// services/core/history.go) and applies shared pkg/dbschema migrations.
func InitBetaDaemonSchema(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("nil database handle")
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS bg_readings (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			value_mgdl REAL NOT NULL,
			trend TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT 'cgm'
		)`,
		`CREATE TABLE IF NOT EXISTS meals (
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
		)`,
		`CREATE TABLE IF NOT EXISTS insulin_doses (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			units REAL NOT NULL DEFAULT 0,
			type TEXT NOT NULL DEFAULT 'rapid',
			duration_min INTEGER NOT NULL DEFAULT 0,
			decision_id INTEGER
		)`,
		`CREATE TABLE IF NOT EXISTS basal_rates (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			rate_u_hr REAL NOT NULL DEFAULT 1.0
		)`,
		`CREATE TABLE IF NOT EXISTS activity_data (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			steps INTEGER NOT NULL DEFAULT 0,
			heart_rate_bpm REAL
		)`,
		`CREATE TABLE IF NOT EXISTS patient_parameters (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			created_at DATETIME NOT NULL,
			is_champion BOOLEAN NOT NULL DEFAULT 0,
			p_is REAL NOT NULL DEFAULT 1.0,
			p_ger REAL NOT NULL DEFAULT 1.0,
			p_egp REAL NOT NULL DEFAULT 1.0,
			p_ia REAL NOT NULL DEFAULT 1.0,
			p_meal REAL NOT NULL DEFAULT 1.0,
			p_decay REAL NOT NULL DEFAULT 0.0,
			p_fat REAL NOT NULL DEFAULT 1.0,
			p_protein REAL NOT NULL DEFAULT 1.0,
			p_autobasal REAL NOT NULL DEFAULT 1.0,
			p_vg REAL NOT NULL DEFAULT 1.0,
			p_glucagon_sens REAL NOT NULL DEFAULT 0.002,
			p_glucagon_rate REAL NOT NULL DEFAULT 0.005,
			p_kg4 REAL NOT NULL DEFAULT 0.0,
			p_tau_cgm REAL NOT NULL DEFAULT 1.0,
			p_symp_gain REAL NOT NULL DEFAULT 0.30,
			p_km0 REAL NOT NULL DEFAULT 1.0,
			p_ktr_mult REAL NOT NULL DEFAULT 1.0,
			p_renal_mult REAL NOT NULL DEFAULT 1.0,
			p_symp_withdraw REAL NOT NULL DEFAULT 0.0,
			p_symp_nhgu_inhib REAL NOT NULL DEFAULT 0.0,
			p_a_dawn REAL NOT NULL DEFAULT 0.20,
			p_a_fotf REAL NOT NULL DEFAULT 0.40,
			p_a_fotf_ir REAL NOT NULL DEFAULT 0.0,
			model_version TEXT NOT NULL DEFAULT 'stubbington_map_v4',
			calibration_tier TEXT NOT NULL DEFAULT 'tier1_metabolic',
			was_promoted INTEGER NOT NULL DEFAULT 0,
			calibration_weight_kg REAL NOT NULL DEFAULT 0.0,
			eval_rmse REAL NOT NULL DEFAULT 0.0
		)`,
		`CREATE TABLE IF NOT EXISTS patient_anthropometrics (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			height_cm REAL,
			sex TEXT,
			default_body_fat_pct REAL,
			updated_at_utc TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS weight_measurements (
			timestamp TEXT PRIMARY KEY,
			weight_kg REAL NOT NULL,
			body_fat_pct REAL,
			source TEXT NOT NULL DEFAULT 'manual',
			created_at_utc TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS user_settings (
			key TEXT PRIMARY KEY,
			value REAL NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS op5_basal_states (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			start_ts DATETIME NOT NULL,
			end_ts DATETIME NOT NULL,
			state TEXT NOT NULL CHECK (state IN ('automated', 'automated_max', 'automated_suspend', 'limited', 'manual')),
			source TEXT NOT NULL DEFAULT 'glooko',
			UNIQUE(start_ts, end_ts, state)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_op5_basal_states_range ON op5_basal_states(start_ts, end_ts)`,
		`CREATE TABLE IF NOT EXISTS exclusion_windows (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			start_ts DATETIME NOT NULL,
			end_ts DATETIME NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT 'manual',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("exec DDL: %w", err)
		}
	}
	if err := dbschema.EnsureMealSourceConfidenceColumn(db); err != nil {
		return fmt.Errorf("ensure source_confidence: %w", err)
	}
	if err := dbschema.EnsureAlcoholColumns(db); err != nil {
		return fmt.Errorf("ensure alcohol columns: %w", err)
	}
	if err := dbschema.ApplyProviderColumns(db); err != nil {
		return fmt.Errorf("apply provider columns: %w", err)
	}
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		return fmt.Errorf("apply basal telemetry schema: %w", err)
	}
	if err := dbschema.ApplySleepContextTelemetrySchema(db); err != nil {
		return fmt.Errorf("apply sleep/context schema: %w", err)
	}
	if err := dbschema.ApplyDeviceHistorySchema(db); err != nil {
		return fmt.Errorf("apply device history schema: %w", err)
	}
	return nil
}

func normalizeSex(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", true
	case "male", "m":
		return "male", true
	case "female", "f":
		return "female", true
	default:
		return "", false
	}
}

// ComputeBoerFFM matches services/core/body_composition.go (Boer 1984).
func ComputeBoerFFM(weightKg, heightCm float64, sex string) (float64, bool) {
	if math.IsNaN(weightKg) || math.IsInf(weightKg, 0) || weightKg < 30.0 || weightKg > 250.0 {
		return 0, false
	}
	if math.IsNaN(heightCm) || math.IsInf(heightCm, 0) || heightCm < 100.0 || heightCm > 240.0 {
		return 0, false
	}
	normSex, ok := normalizeSex(sex)
	if !ok || normSex == "" {
		return 0, false
	}
	var ffm float64
	if normSex == "male" {
		ffm = 0.407*weightKg + 0.267*heightCm - 19.2
	} else {
		ffm = 0.252*weightKg + 0.473*heightCm - 48.3
	}
	if math.IsNaN(ffm) || math.IsInf(ffm, 0) {
		return 0, false
	}
	if minFFM := 0.35 * weightKg; ffm < minFFM {
		ffm = minFFM
	} else if maxFFM := 0.97 * weightKg; ffm > maxFFM {
		ffm = maxFFM
	}
	return ffm, true
}

func clampVGPriorRaw(raw float64) float64 {
	if math.IsNaN(raw) || math.IsInf(raw, 0) {
		return stubbington.DefaultVG
	}
	if raw < vgPriorRawMin {
		return vgPriorRawMin
	}
	if raw > vgPriorRawMax {
		return vgPriorRawMax
	}
	return raw
}

// ComputeEffectiveBodyComposition computes smoothed BW_eff, FFM, and VGPriorMult
// strictly from the isolated subject SQLite database (matching core/body_composition.go).
func ComputeEffectiveBodyComposition(db *sql.DB, now time.Time) EffectiveBodyComposition {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	weightKg := defaultWeightKg
	if db != nil {
		var w float64
		if err := db.QueryRow(`SELECT value FROM user_settings WHERE key = 'body_weight_kg'`).Scan(&w); err == nil && w >= 30.0 && w <= 250.0 {
			weightKg = w
		}
	}
	res := EffectiveBodyComposition{
		EffectiveWeightKg: weightKg,
		WeightSource:      "settings",
		FFMSource:         "none",
		VGPriorRaw:        stubbington.DefaultVG,
		VGPriorMult:       1.0,
	}
	if db == nil {
		return res
	}

	windowStart := now.Add(-time.Duration(weightEWMALookbackDays) * 24 * time.Hour)
	var (
		wNum, wDen     float64
		bfNum, bfDen   float64
		latestTS       time.Time
		latestWeightKg float64
		hasLatest      bool
	)
	if rows, err := db.Query(`SELECT timestamp, weight_kg, body_fat_pct FROM weight_measurements ORDER BY julianday(timestamp) DESC`); err == nil {
		for rows.Next() {
			var tsStr string
			var wKg float64
			var bf sql.NullFloat64
			if scanErr := rows.Scan(&tsStr, &wKg, &bf); scanErr != nil {
				continue
			}
			if math.IsNaN(wKg) || math.IsInf(wKg, 0) || wKg < 30.0 || wKg > 250.0 {
				continue
			}
			ts, parseErr := parseFlexibleTime(tsStr)
			if parseErr != nil || ts.After(now) {
				continue
			}
			if !hasLatest || ts.After(latestTS) {
				latestTS = ts
				latestWeightKg = wKg
				hasLatest = true
			}
			if !ts.Before(windowStart) {
				ageDays := now.Sub(ts).Hours() / 24.0
				wt := math.Exp(-ageDays / weightEWMATauDays)
				wNum += wt * wKg
				wDen += wt
				res.WeightSamples14d++
				if bf.Valid && !math.IsNaN(bf.Float64) && !math.IsInf(bf.Float64, 0) && bf.Float64 >= 3.0 && bf.Float64 <= 65.0 {
					bfNum += wt * bf.Float64
					bfDen += wt
				}
			}
		}
		_ = rows.Close()
	}

	if wDen > 0 {
		res.EffectiveWeightKg = wNum / wDen
		res.WeightSource = "ewma_14d"
	} else if hasLatest {
		res.EffectiveWeightKg = latestWeightKg
		res.WeightSource = "latest_measurement"
	}

	var h, defaultBF sql.NullFloat64
	var sex sql.NullString
	hasAnthro := true
	err := db.QueryRow(`SELECT height_cm, sex, default_body_fat_pct FROM patient_anthropometrics WHERE id = 1`).
		Scan(&h, &sex, &defaultBF)
	if errors.Is(err, sql.ErrNoRows) || err != nil {
		hasAnthro = false
	}

	if bfDen > 0 {
		bf := bfNum / bfDen
		res.BodyFatPct = bf
		res.FFMKg = res.EffectiveWeightKg * (1.0 - bf/100.0)
		res.FFMSource = "measured_bf"
	} else if hasAnthro && defaultBF.Valid && defaultBF.Float64 >= 3.0 && defaultBF.Float64 <= 65.0 {
		bf := defaultBF.Float64
		res.BodyFatPct = bf
		res.FFMKg = res.EffectiveWeightKg * (1.0 - bf/100.0)
		res.FFMSource = "default_bf"
	} else if hasAnthro && h.Valid {
		if ffm, ok := ComputeBoerFFM(res.EffectiveWeightKg, h.Float64, sex.String); ok {
			res.FFMKg = ffm
			res.BodyFatPct = (1.0 - ffm/res.EffectiveWeightKg) * 100.0
			res.FFMSource = "boer"
		}
	}

	if res.FFMKg > 0 && res.EffectiveWeightKg > 0 {
		ffmFrac := res.FFMKg / res.EffectiveWeightKg
		vgRaw := clampVGPriorRaw(vgFFMCoeff * ffmFrac)
		res.FFMFrac = ffmFrac
		res.VGPriorRaw = vgRaw
		res.VGPriorMult = vgRaw / stubbington.DefaultVG
	}
	return res
}

// SaveChampionToDB persists Arm C's winning champion into patient_parameters.
func SaveChampionToDB(db *sql.DB, params []float64, evalRMSE float64, tier string, wasPromoted bool, weightKg float64) error {
	if db == nil {
		return fmt.Errorf("nil database handle")
	}
	get := func(i int, def float64) float64 {
		if i < len(params) {
			return params[i]
		}
		return def
	}
	if _, err := db.Exec(`UPDATE patient_parameters SET is_champion = 0`); err != nil {
		return err
	}
	promo := 0
	if wasPromoted {
		promo = 1
	}
	if strings.TrimSpace(tier) == "" {
		tier = "tier1_metabolic"
	}
	_, err := db.Exec(`INSERT INTO patient_parameters (
		created_at, is_champion,
		p_is, p_ger, p_egp, p_ia, p_meal, p_decay, p_fat, p_protein, p_autobasal, p_vg,
		p_glucagon_sens, p_glucagon_rate, p_kg4, p_tau_cgm, p_symp_gain, p_km0,
		p_ktr_mult, p_renal_mult, p_symp_withdraw, p_symp_nhgu_inhib,
		p_a_dawn, p_a_fotf, p_a_fotf_ir,
		model_version, calibration_tier, was_promoted, calibration_weight_kg, eval_rmse
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		time.Now().UTC().Format(time.RFC3339), 1,
		get(0, 1.0), get(1, 1.0), get(2, 1.0), get(3, 1.0), get(4, 1.0),
		get(5, 0.0), get(6, 1.0), get(7, 1.0), get(8, 1.5), get(9, 1.0),
		get(10, 0.002), get(11, 0.005), get(12, 0.0), get(13, 1.0), get(14, stubbington.DefaultSympGain), get(15, 1.0),
		get(16, 1.0), get(17, 1.0), get(18, 0.0), get(19, 0.0),
		get(20, stubbington.DefaultADawn), get(21, stubbington.DefaultAFotf), get(22, stubbington.DefaultAFotfIR),
		"stubbington_map_v4", tier, promo, weightKg, evalRMSE,
	)
	return err
}
