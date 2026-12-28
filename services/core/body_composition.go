package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"betadaemon/core/model/stubbington"
)

const (
	vgFFMCoeff             = 1.78
	vgPriorRawMin          = 1.12
	vgPriorRawMax          = 1.72
	weightEWMALookbackDays = 14
	weightEWMATauDays      = 7.0
)

// PatientAnthropometrics stores the singleton anthropometric profile (id = 1).
type PatientAnthropometrics struct {
	HeightCm          *float64 `json:"height_cm,omitempty"`
	Sex               string   `json:"sex,omitempty"`
	DefaultBodyFatPct *float64 `json:"default_body_fat_pct,omitempty"`
	UpdatedAtUTC      string   `json:"updated_at_utc,omitempty"`
}

// WeightMeasurement stores a single body-weight (and optional body-fat %) observation.
type WeightMeasurement struct {
	Timestamp    string   `json:"timestamp"`
	WeightKg     float64  `json:"weight_kg"`
	BodyFatPct   *float64 `json:"body_fat_pct,omitempty"`
	Source       string   `json:"source"`
	CreatedAtUTC string   `json:"created_at_utc,omitempty"`
}

// EffectiveBodyComposition captures the smoothed BW_eff, estimated FFM, and
// derived VG prior multiplier relative to stubbington.DefaultVG.
type EffectiveBodyComposition struct {
	EffectiveWeightKg float64 `json:"effective_weight_kg"`
	WeightSource      string  `json:"weight_source"`
	WeightSamples14d  int     `json:"weight_samples_14d"`
	BodyFatPct        float64 `json:"body_fat_pct,omitempty"`
	FFMKg             float64 `json:"ffm_kg,omitempty"`
	FFMFrac           float64 `json:"ffm_frac,omitempty"`
	FFMSource         string  `json:"ffm_source"`
	VGPriorRaw        float64 `json:"vg_prior_raw"`
	VGPriorMult       float64 `json:"vg_prior_mult"`
}

func normalizeAnthropometricSex(raw string) (string, bool) {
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

// ComputeBoerFFM estimates fat-free mass (kg) using the Boer (1984) equations.
func ComputeBoerFFM(weightKg, heightCm float64, sex string) (float64, bool) {
	if math.IsNaN(weightKg) || math.IsInf(weightKg, 0) || weightKg < 30.0 || weightKg > 250.0 {
		return 0, false
	}
	if math.IsNaN(heightCm) || math.IsInf(heightCm, 0) || heightCm < 100.0 || heightCm > 240.0 {
		return 0, false
	}
	normSex, ok := normalizeAnthropometricSex(sex)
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
	minFFM := 0.35 * weightKg
	maxFFM := 0.97 * weightKg
	if ffm < minFFM {
		ffm = minFFM
	} else if ffm > maxFFM {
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

// GetPatientAnthropometrics loads the singleton patient_anthropometrics row (id = 1).
func GetPatientAnthropometrics(conn *sql.DB) (PatientAnthropometrics, bool, error) {
	if conn == nil {
		return PatientAnthropometrics{}, false, fmt.Errorf("database unavailable")
	}
	var h, bf sql.NullFloat64
	var sex, updated sql.NullString
	err := conn.QueryRow(`SELECT height_cm, sex, default_body_fat_pct, updated_at_utc FROM patient_anthropometrics WHERE id = 1`).
		Scan(&h, &sex, &bf, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return PatientAnthropometrics{}, false, nil
	}
	if err != nil {
		return PatientAnthropometrics{}, false, err
	}
	out := PatientAnthropometrics{
		Sex:          sex.String,
		UpdatedAtUTC: updated.String,
	}
	if h.Valid {
		v := h.Float64
		out.HeightCm = &v
	}
	if bf.Valid {
		v := bf.Float64
		out.DefaultBodyFatPct = &v
	}
	return out, true, nil
}

// UpsertPatientAnthropometrics validates and persists the singleton profile (id = 1).
func UpsertPatientAnthropometrics(conn *sql.DB, a PatientAnthropometrics) (PatientAnthropometrics, error) {
	if conn == nil {
		return PatientAnthropometrics{}, fmt.Errorf("database unavailable")
	}
	normSex, ok := normalizeAnthropometricSex(a.Sex)
	if !ok {
		return PatientAnthropometrics{}, fmt.Errorf("invalid sex %q (must be male, female, or empty)", a.Sex)
	}
	var hVal interface{}
	if a.HeightCm != nil {
		h := *a.HeightCm
		if math.IsNaN(h) || math.IsInf(h, 0) || h < 100.0 || h > 240.0 {
			return PatientAnthropometrics{}, fmt.Errorf("height_cm %.2f out of valid range [100, 240]", h)
		}
		hVal = h
	}
	var bfVal interface{}
	if a.DefaultBodyFatPct != nil {
		bf := *a.DefaultBodyFatPct
		if math.IsNaN(bf) || math.IsInf(bf, 0) || bf < 3.0 || bf > 65.0 {
			return PatientAnthropometrics{}, fmt.Errorf("default_body_fat_pct %.2f out of valid range [3, 65]", bf)
		}
		bfVal = bf
	}
	var sexVal interface{}
	if normSex != "" {
		sexVal = normSex
	}
	updatedAt := time.Now().UTC().Format(time.RFC3339)
	_, err := conn.Exec(`INSERT INTO patient_anthropometrics (id, height_cm, sex, default_body_fat_pct, updated_at_utc)
		VALUES (1, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			height_cm = excluded.height_cm,
			sex = excluded.sex,
			default_body_fat_pct = excluded.default_body_fat_pct,
			updated_at_utc = excluded.updated_at_utc`,
		hVal, sexVal, bfVal, updatedAt)
	if err != nil {
		return PatientAnthropometrics{}, err
	}
	a.Sex = normSex
	a.UpdatedAtUTC = updatedAt
	return a, nil
}

// InsertWeightMeasurement validates and upserts a weight measurement by RFC3339 UTC timestamp.
func InsertWeightMeasurement(conn *sql.DB, m WeightMeasurement) (WeightMeasurement, error) {
	if conn == nil {
		return WeightMeasurement{}, fmt.Errorf("database unavailable")
	}
	if math.IsNaN(m.WeightKg) || math.IsInf(m.WeightKg, 0) || m.WeightKg < 30.0 || m.WeightKg > 250.0 {
		return WeightMeasurement{}, fmt.Errorf("weight_kg %.2f out of valid range [30, 250]", m.WeightKg)
	}
	var bfVal interface{}
	if m.BodyFatPct != nil {
		bf := *m.BodyFatPct
		if math.IsNaN(bf) || math.IsInf(bf, 0) || bf < 3.0 || bf > 65.0 {
			return WeightMeasurement{}, fmt.Errorf("body_fat_pct %.2f out of valid range [3, 65]", bf)
		}
		bfVal = bf
	}
	now := time.Now().UTC()
	tsStr := strings.TrimSpace(m.Timestamp)
	if tsStr == "" {
		tsStr = now.Format(time.RFC3339)
	} else {
		parsed, err := parseFlexibleTimestamp(tsStr)
		if err != nil {
			return WeightMeasurement{}, fmt.Errorf("invalid timestamp %q: %w", tsStr, err)
		}
		tsStr = parsed.UTC().Format(time.RFC3339)
	}
	src := strings.TrimSpace(m.Source)
	if src == "" {
		src = "manual"
	}
	createdAt := now.Format(time.RFC3339)
	_, err := conn.Exec(`INSERT INTO weight_measurements (timestamp, weight_kg, body_fat_pct, source, created_at_utc)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(timestamp) DO UPDATE SET
			weight_kg = excluded.weight_kg,
			body_fat_pct = excluded.body_fat_pct,
			source = excluded.source`,
		tsStr, m.WeightKg, bfVal, src, createdAt)
	if err != nil {
		return WeightMeasurement{}, err
	}
	m.Timestamp = tsStr
	m.Source = src
	m.CreatedAtUTC = createdAt
	return m, nil
}

// ListWeightMeasurements returns weight measurements ordered newest-first.
func ListWeightMeasurements(conn *sql.DB, days int) ([]WeightMeasurement, error) {
	if conn == nil {
		return nil, fmt.Errorf("database unavailable")
	}
	if days <= 0 {
		days = 90
	}
	cutoff := time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour).Format(time.RFC3339)
	rows, err := conn.Query(`SELECT timestamp, weight_kg, body_fat_pct, source, created_at_utc
		FROM weight_measurements
		WHERE julianday(timestamp) >= julianday(?)
		ORDER BY julianday(timestamp) DESC`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]WeightMeasurement, 0)
	for rows.Next() {
		var wm WeightMeasurement
		var bf sql.NullFloat64
		if err := rows.Scan(&wm.Timestamp, &wm.WeightKg, &bf, &wm.Source, &wm.CreatedAtUTC); err != nil {
			continue
		}
		if bf.Valid {
			v := bf.Float64
			wm.BodyFatPct = &v
		}
		out = append(out, wm)
	}
	return out, rows.Err()
}

// GetEffectiveBodyComposition computes a 14-day exponentially smoothed BW_eff,
// derives FFM (measured BF% EWMA -> default BF% -> Boer equation), and returns
// VGPriorRaw = clamp(1.78 * FFM / BW_eff, 1.12, 1.72) and VGPriorMult relative
// to stubbington.DefaultVG (falling back to 1.0 when anthropometrics are unset).
func GetEffectiveBodyComposition(conn *sql.DB, now time.Time) EffectiveBodyComposition {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	res := EffectiveBodyComposition{
		EffectiveWeightKg: getPatientWeightKgFromConn(conn),
		WeightSource:      "settings",
		FFMSource:         "none",
		VGPriorRaw:        stubbington.DefaultVG,
		VGPriorMult:       1.0,
	}
	if conn == nil {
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

	rows, err := conn.Query(`SELECT timestamp, weight_kg, body_fat_pct FROM weight_measurements ORDER BY julianday(timestamp) DESC`)
	if err == nil {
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
			ts, parseErr := parseFlexibleTimestamp(tsStr)
			if parseErr != nil {
				continue
			}
			ts = ts.UTC()
			if ts.After(now) {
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
		rows.Close()
	}

	if wDen > 0 {
		res.EffectiveWeightKg = wNum / wDen
		res.WeightSource = "ewma_14d"
	} else if hasLatest {
		res.EffectiveWeightKg = latestWeightKg
		res.WeightSource = "latest_measurement"
	}

	anthro, hasAnthro, _ := GetPatientAnthropometrics(conn)

	// Priority: 14d smoothed measured BF% -> default BF% -> Boer FFM equation -> unset (1.0x).
	if bfDen > 0 {
		bf := bfNum / bfDen
		res.BodyFatPct = bf
		res.FFMKg = res.EffectiveWeightKg * (1.0 - bf/100.0)
		res.FFMSource = "measured_bf"
	} else if hasAnthro && anthro.DefaultBodyFatPct != nil && *anthro.DefaultBodyFatPct >= 3.0 && *anthro.DefaultBodyFatPct <= 65.0 {
		bf := *anthro.DefaultBodyFatPct
		res.BodyFatPct = bf
		res.FFMKg = res.EffectiveWeightKg * (1.0 - bf/100.0)
		res.FFMSource = "default_bf"
	} else if hasAnthro && anthro.HeightCm != nil {
		if ffm, ok := ComputeBoerFFM(res.EffectiveWeightKg, *anthro.HeightCm, anthro.Sex); ok {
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

func handleAnthropometrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, PUT, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}

	conn := getDB()
	switch r.Method {
	case http.MethodGet:
		anthro, _, err := GetPatientAnthropometrics(conn)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		eff := GetEffectiveBodyComposition(conn, time.Now().UTC())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"anthropometrics": anthro,
			"effective":       eff,
		})
	case http.MethodPut:
		var body PatientAnthropometrics
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, fmt.Sprintf("invalid JSON: %v", err), http.StatusBadRequest)
			return
		}
		saved, err := UpsertPatientAnthropometrics(conn, body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		invalidateOptCache()
		eff := GetEffectiveBodyComposition(conn, time.Now().UTC())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"anthropometrics": saved,
			"effective":       eff,
		})
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func handleWeight(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}

	conn := getDB()
	switch r.Method {
	case http.MethodGet:
		days := 90
		if d := r.URL.Query().Get("days"); d != "" {
			parsed, err := strconv.Atoi(d)
			if err != nil || parsed <= 0 || parsed > 3650 {
				http.Error(w, "invalid days query param (must be 1..3650)", http.StatusBadRequest)
				return
			}
			days = parsed
		}
		list, err := ListWeightMeasurements(conn, days)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		eff := GetEffectiveBodyComposition(conn, time.Now().UTC())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"measurements": list,
			"effective":    eff,
		})
	case http.MethodPost:
		var body WeightMeasurement
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, fmt.Sprintf("invalid JSON: %v", err), http.StatusBadRequest)
			return
		}
		saved, err := InsertWeightMeasurement(conn, body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		invalidateOptCache()
		eff := GetEffectiveBodyComposition(conn, time.Now().UTC())
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"measurement": saved,
			"effective":   eff,
		})
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}
