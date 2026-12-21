package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"betadaemon/pkg/dbschema"
)

var (
	// ErrEventNotFound is returned when an edit/delete targets a missing record ID.
	ErrEventNotFound = errors.New("event not found")
	// ErrImmutableCGMReading is returned when a caller tries to mutate an automated CGM reading via fingerstick CRUD.
	ErrImmutableCGMReading = errors.New("cannot modify automated CGM reading")

	replayMu sync.Mutex
)

// InsulinDoseRecord represents a persisted insulin dose row from insulin_doses.
type InsulinDoseRecord struct {
	ID           int       `json:"id"`
	Timestamp    time.Time `json:"timestamp"`
	Units        float64   `json:"units"`
	Type         string    `json:"type"`
	DurationMin  int       `json:"duration_min"`
	Formulation  string    `json:"formulation,omitempty"`
	DeliveryMode string    `json:"delivery_mode,omitempty"`
}

// BGReadingRecord represents a persisted blood glucose reading row from bg_readings.
type BGReadingRecord struct {
	ID        int       `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	ValueMgDl float64   `json:"value_mgdl"`
	Trend     string    `json:"trend"`
	Source    string    `json:"source"`
}

func earliestTime(a, b time.Time) time.Time {
	a = a.UTC()
	b = b.UTC()
	if a.Before(b) {
		return a
	}
	return b
}

func isFiniteNonNeg(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0
}

// ── Meal CRUD ────────────────────────────────────────────────────────

// GetMealByID returns a single meal by ID or ErrEventNotFound.
func GetMealByID(id int) (*Meal, error) {
	conn := getDB()
	if conn == nil {
		return nil, fmt.Errorf("database unavailable")
	}
	var m Meal
	err := scanMealRow(conn.QueryRow(`SELECT `+mealSelectCols+` FROM meals WHERE id = ?`, id), &m)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrEventNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// UpdateMealFull updates all editable fields of a meal and returns the updated record
// along with min(old_timestamp, new_timestamp) for deterministic EnKF re-replay.
func UpdateMealFull(id int, ts time.Time, name string, carbs, fat, protein, sugar, fiber float64, glycemicIndex int) (*Meal, time.Time, error) {
	existing, err := GetMealByID(id)
	if err != nil {
		return nil, time.Time{}, err
	}
	return UpdateMealFullWithCaffeine(id, ts, name, carbs, fat, protein, sugar, fiber, glycemicIndex, existing.CaffeineMg)
}

// UpdateMealFullWithCaffeine updates all editable fields of a meal including caffeine_mg,
// preserving existing alcohol_grams.
func UpdateMealFullWithCaffeine(id int, ts time.Time, name string, carbs, fat, protein, sugar, fiber float64, glycemicIndex int, caffeineMg float64) (*Meal, time.Time, error) {
	existing, err := GetMealByID(id)
	if err != nil {
		return nil, time.Time{}, err
	}
	return UpdateMealFullWithForcing(id, ts, name, carbs, fat, protein, sugar, fiber, glycemicIndex, caffeineMg, existing.AlcoholGrams)
}

// UpdateMealFullWithForcing updates all editable fields of a meal including caffeine_mg and alcohol_grams,
// preserving existing source_confidence.
func UpdateMealFullWithForcing(id int, ts time.Time, name string, carbs, fat, protein, sugar, fiber float64, glycemicIndex int, caffeineMg, alcoholGrams float64) (*Meal, time.Time, error) {
	existing, err := GetMealByID(id)
	if err != nil {
		return nil, time.Time{}, err
	}
	return UpdateMealFullWithConfidence(id, ts, name, carbs, fat, protein, sugar, fiber, glycemicIndex, caffeineMg, alcoholGrams, existing.SourceConfidence)
}

// UpdateMealFullWithConfidence updates all editable fields of a meal including caffeine_mg, alcohol_grams, and source_confidence.
func UpdateMealFullWithConfidence(id int, ts time.Time, name string, carbs, fat, protein, sugar, fiber float64, glycemicIndex int, caffeineMg, alcoholGrams float64, sourceConfidence string) (*Meal, time.Time, error) {
	conn := getDB()
	if conn == nil {
		return nil, time.Time{}, fmt.Errorf("database unavailable")
	}
	existing, err := GetMealByID(id)
	if err != nil {
		return nil, time.Time{}, err
	}
	if !isFiniteNonNeg(caffeineMg) {
		caffeineMg = 0
	}
	if !isFiniteNonNeg(alcoholGrams) {
		alcoholGrams = 0
	}
	sourceConfidence = dbschema.NormalizeMealSourceConfidence(sourceConfidence)
	tsUTC := ts.UTC()
	tsStr := tsUTC.Format("2006-01-02 15:04:05")
	res, err := conn.Exec(
		`UPDATE meals SET timestamp = ?, name = ?, carbs_g = ?, fat_g = ?, protein_g = ?, sugar_g = ?, fiber_g = ?, glycemic_index = ?, caffeine_mg = ?, alcohol_grams = ?, source_confidence = ? WHERE id = ?`,
		tsStr, name, carbs, fat, protein, sugar, fiber, glycemicIndex, caffeineMg, alcoholGrams, sourceConfidence, id,
	)
	if err != nil {
		return nil, time.Time{}, err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return nil, time.Time{}, ErrEventNotFound
	}
	updated, err := GetMealByID(id)
	if err != nil {
		return nil, time.Time{}, err
	}
	return updated, earliestTime(existing.Timestamp, tsUTC), nil
}

// DeleteMealByID removes a meal by ID and returns its prior timestamp for re-replay.
func DeleteMealByID(id int) (time.Time, error) {
	conn := getDB()
	if conn == nil {
		return time.Time{}, fmt.Errorf("database unavailable")
	}
	existing, err := GetMealByID(id)
	if err != nil {
		return time.Time{}, err
	}
	res, err := conn.Exec(`DELETE FROM meals WHERE id = ?`, id)
	if err != nil {
		return time.Time{}, err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return time.Time{}, ErrEventNotFound
	}
	_, _ = conn.Exec(`DELETE FROM meal_food_links WHERE meal_id = ?`, id)
	return existing.Timestamp.UTC(), nil
}

// ── Insulin Bolus CRUD ───────────────────────────────────────────────

// GetBoluses returns insulin doses within the last `hours` hours (default 168), newest first.
func GetBoluses(hours int) ([]InsulinDoseRecord, error) {
	conn := getDB()
	if conn == nil {
		return nil, fmt.Errorf("database unavailable")
	}
	if hours <= 0 {
		hours = 168
	}
	cutoffStr := time.Now().UTC().Add(-time.Duration(hours) * time.Hour).Format("2006-01-02 15:04:05")
	hasMeta := true
	rows, err := conn.Query(
		`SELECT id, timestamp, units, COALESCE(NULLIF(type,''), 'rapid'), COALESCE(duration_min, 0),
		        COALESCE(formulation, ''), COALESCE(delivery_mode, '')
		 FROM insulin_doses
		 WHERE datetime(timestamp) >= datetime(?)
		 ORDER BY datetime(timestamp) DESC LIMIT 200`, cutoffStr,
	)
	if err != nil && strings.Contains(err.Error(), "no such column") {
		hasMeta = false
		rows, err = conn.Query(
			`SELECT id, timestamp, units, COALESCE(NULLIF(type,''), 'rapid'), COALESCE(duration_min, 0)
			 FROM insulin_doses
			 WHERE datetime(timestamp) >= datetime(?)
			 ORDER BY datetime(timestamp) DESC LIMIT 200`, cutoffStr,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []InsulinDoseRecord
	for rows.Next() {
		var rec InsulinDoseRecord
		var tsStr string
		var scanErr error
		if hasMeta {
			scanErr = rows.Scan(&rec.ID, &tsStr, &rec.Units, &rec.Type, &rec.DurationMin, &rec.Formulation, &rec.DeliveryMode)
		} else {
			scanErr = rows.Scan(&rec.ID, &tsStr, &rec.Units, &rec.Type, &rec.DurationMin)
		}
		if scanErr != nil {
			continue
		}
		if ts, parseErr := parseFlexibleTimestamp(tsStr); parseErr == nil {
			rec.Timestamp = ts
		}
		list = append(list, rec)
	}
	return list, nil
}

// GetBolusByID returns a single insulin dose by ID or ErrEventNotFound.
func GetBolusByID(id int) (*InsulinDoseRecord, error) {
	conn := getDB()
	if conn == nil {
		return nil, fmt.Errorf("database unavailable")
	}
	var rec InsulinDoseRecord
	var tsStr string
	err := conn.QueryRow(
		`SELECT id, timestamp, units, COALESCE(NULLIF(type,''), 'rapid'), COALESCE(duration_min, 0),
		        COALESCE(formulation, ''), COALESCE(delivery_mode, '')
		 FROM insulin_doses WHERE id = ?`, id,
	).Scan(&rec.ID, &tsStr, &rec.Units, &rec.Type, &rec.DurationMin, &rec.Formulation, &rec.DeliveryMode)
	if err != nil && !errors.Is(err, sql.ErrNoRows) && strings.Contains(err.Error(), "no such column") {
		err = conn.QueryRow(
			`SELECT id, timestamp, units, COALESCE(NULLIF(type,''), 'rapid'), COALESCE(duration_min, 0) FROM insulin_doses WHERE id = ?`, id,
		).Scan(&rec.ID, &tsStr, &rec.Units, &rec.Type, &rec.DurationMin)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrEventNotFound
	}
	if err != nil {
		return nil, err
	}
	if ts, parseErr := parseFlexibleTimestamp(tsStr); parseErr == nil {
		rec.Timestamp = ts
	}
	return &rec, nil
}

// UpdateBolusByID updates an insulin dose record and returns (updated, min(oldTS, newTS), err).
func UpdateBolusByID(id int, ts time.Time, units float64, insulinType string, durationMin int) (*InsulinDoseRecord, time.Time, error) {
	return UpdateBolusWithMetadataByID(id, ts, units, insulinType, durationMin, nil, nil)
}

// UpdateBolusWithMetadataByID updates an insulin dose record, optionally updating
// formulation and delivery_mode when non-nil (nil preserves existing values).
func UpdateBolusWithMetadataByID(id int, ts time.Time, units float64, insulinType string, durationMin int, formulation, deliveryMode *string) (*InsulinDoseRecord, time.Time, error) {
	conn := getDB()
	if conn == nil {
		return nil, time.Time{}, fmt.Errorf("database unavailable")
	}
	existing, err := GetBolusByID(id)
	if err != nil {
		return nil, time.Time{}, err
	}
	if strings.TrimSpace(insulinType) == "" {
		insulinType = existing.Type
	}
	if strings.TrimSpace(insulinType) == "" {
		insulinType = "rapid"
	}
	if durationMin < 0 {
		durationMin = 0
	}
	formVal := existing.Formulation
	if formulation != nil {
		formVal = strings.TrimSpace(*formulation)
	}
	modeVal := existing.DeliveryMode
	if deliveryMode != nil {
		modeVal = strings.TrimSpace(*deliveryMode)
	}
	tsUTC := ts.UTC()
	tsStr := tsUTC.Format("2006-01-02 15:04:05")
	res, err := conn.Exec(
		`UPDATE insulin_doses SET timestamp = ?, units = ?, type = ?, duration_min = ?, formulation = ?, delivery_mode = ? WHERE id = ?`,
		tsStr, units, insulinType, durationMin, formVal, modeVal, id,
	)
	if err != nil && strings.Contains(err.Error(), "no such column") {
		res, err = conn.Exec(
			`UPDATE insulin_doses SET timestamp = ?, units = ?, type = ?, duration_min = ? WHERE id = ?`,
			tsStr, units, insulinType, durationMin, id,
		)
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return nil, time.Time{}, ErrEventNotFound
	}
	updated, err := GetBolusByID(id)
	if err != nil {
		return nil, time.Time{}, err
	}
	return updated, earliestTime(existing.Timestamp, tsUTC), nil
}

// DeleteBolusByID deletes an insulin dose by ID and returns its prior timestamp.
func DeleteBolusByID(id int) (time.Time, error) {
	conn := getDB()
	if conn == nil {
		return time.Time{}, fmt.Errorf("database unavailable")
	}
	existing, err := GetBolusByID(id)
	if err != nil {
		return time.Time{}, err
	}
	res, err := conn.Exec(`DELETE FROM insulin_doses WHERE id = ?`, id)
	if err != nil {
		return time.Time{}, err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return time.Time{}, ErrEventNotFound
	}
	return existing.Timestamp.UTC(), nil
}

// ── Fingerstick BG CRUD ──────────────────────────────────────────────

// GetFingersticks returns manual fingerstick BG checks within the last `hours` hours, newest first.
func GetFingersticks(hours int) ([]BGReadingRecord, error) {
	conn := getDB()
	if conn == nil {
		return nil, fmt.Errorf("database unavailable")
	}
	if hours <= 0 {
		hours = 168
	}
	cutoffStr := time.Now().UTC().Add(-time.Duration(hours) * time.Hour).Format("2006-01-02 15:04:05")
	rows, err := conn.Query(
		`SELECT id, timestamp, value_mgdl, COALESCE(trend, ''), COALESCE(NULLIF(source,''), 'cgm')
		 FROM bg_readings
		 WHERE source IN ('fingerstick', 'fingerstick_hi') AND datetime(timestamp) >= datetime(?)
		 ORDER BY datetime(timestamp) DESC LIMIT 200`, cutoffStr,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []BGReadingRecord
	for rows.Next() {
		var rec BGReadingRecord
		var tsStr string
		if err := rows.Scan(&rec.ID, &tsStr, &rec.ValueMgDl, &rec.Trend, &rec.Source); err != nil {
			continue
		}
		if ts, parseErr := parseFlexibleTimestamp(tsStr); parseErr == nil {
			rec.Timestamp = ts
		}
		list = append(list, rec)
	}
	return list, nil
}

// GetBGReadingByID returns a single bg_readings row by ID or ErrEventNotFound.
func GetBGReadingByID(id int) (*BGReadingRecord, error) {
	conn := getDB()
	if conn == nil {
		return nil, fmt.Errorf("database unavailable")
	}
	var rec BGReadingRecord
	var tsStr string
	err := conn.QueryRow(
		`SELECT id, timestamp, value_mgdl, COALESCE(trend, ''), COALESCE(NULLIF(source,''), 'cgm')
		 FROM bg_readings WHERE id = ?`, id,
	).Scan(&rec.ID, &tsStr, &rec.ValueMgDl, &rec.Trend, &rec.Source)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrEventNotFound
	}
	if err != nil {
		return nil, err
	}
	if ts, parseErr := parseFlexibleTimestamp(tsStr); parseErr == nil {
		rec.Timestamp = ts
	}
	return &rec, nil
}

// UpdateFingerstickByID updates a fingerstick BG check and returns (updated, min(oldTS, newTS), err).
func UpdateFingerstickByID(id int, ts time.Time, valueMgDl float64, source, trend string) (*BGReadingRecord, time.Time, error) {
	conn := getDB()
	if conn == nil {
		return nil, time.Time{}, fmt.Errorf("database unavailable")
	}
	existing, err := GetBGReadingByID(id)
	if err != nil {
		return nil, time.Time{}, err
	}
	if existing.Source != "fingerstick" && existing.Source != "fingerstick_hi" {
		return nil, time.Time{}, ErrImmutableCGMReading
	}
	if source == "" {
		source = existing.Source
	}
	if trend == "" {
		if source == "fingerstick_hi" {
			trend = "HI"
		} else {
			trend = "Manual"
		}
	}
	tsUTC := ts.UTC()
	tsStr := tsUTC.Format("2006-01-02 15:04:05")
	res, err := conn.Exec(
		`UPDATE bg_readings SET timestamp = ?, value_mgdl = ?, source = ?, trend = ? WHERE id = ?`,
		tsStr, valueMgDl, source, trend, id,
	)
	if err != nil {
		return nil, time.Time{}, err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return nil, time.Time{}, ErrEventNotFound
	}
	updated, err := GetBGReadingByID(id)
	if err != nil {
		return nil, time.Time{}, err
	}
	return updated, earliestTime(existing.Timestamp, tsUTC), nil
}

// DeleteFingerstickByID removes a fingerstick BG check and returns its prior timestamp.
func DeleteFingerstickByID(id int) (time.Time, error) {
	conn := getDB()
	if conn == nil {
		return time.Time{}, fmt.Errorf("database unavailable")
	}
	existing, err := GetBGReadingByID(id)
	if err != nil {
		return time.Time{}, err
	}
	if existing.Source != "fingerstick" && existing.Source != "fingerstick_hi" {
		return time.Time{}, ErrImmutableCGMReading
	}
	res, err := conn.Exec(`DELETE FROM bg_readings WHERE id = ?`, id)
	if err != nil {
		return time.Time{}, err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return time.Time{}, ErrEventNotFound
	}
	return existing.Timestamp.UTC(), nil
}

// ── Site & Sensor Change CRUD ────────────────────────────────────────

type deviceChangeRow struct {
	ID        int
	Timestamp time.Time
	Location  string
	Notes     string
}

func getDeviceChanges(table string, hours int) ([]deviceChangeRow, error) {
	conn := getDB()
	if conn == nil {
		return nil, fmt.Errorf("database unavailable")
	}
	if hours <= 0 {
		hours = 168
	}
	cutoffStr := time.Now().UTC().Add(-time.Duration(hours) * time.Hour).Format("2006-01-02 15:04:05")
	rows, err := conn.Query(
		fmt.Sprintf(`SELECT id, timestamp, COALESCE(location,''), COALESCE(notes,'')
		 FROM %s
		 WHERE datetime(timestamp) >= datetime(?)
		 ORDER BY datetime(timestamp) DESC LIMIT 200`, table),
		cutoffStr,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []deviceChangeRow
	for rows.Next() {
		var rec deviceChangeRow
		var tsStr string
		if err := rows.Scan(&rec.ID, &tsStr, &rec.Location, &rec.Notes); err != nil {
			continue
		}
		if ts, parseErr := parseFlexibleTimestamp(tsStr); parseErr == nil {
			rec.Timestamp = ts
		}
		list = append(list, rec)
	}
	return list, nil
}

func getDeviceChangeByID(table string, id int) (*deviceChangeRow, error) {
	conn := getDB()
	if conn == nil {
		return nil, fmt.Errorf("database unavailable")
	}
	var rec deviceChangeRow
	var tsStr string
	err := conn.QueryRow(
		fmt.Sprintf(`SELECT id, timestamp, COALESCE(location,''), COALESCE(notes,'') FROM %s WHERE id = ?`, table),
		id,
	).Scan(&rec.ID, &tsStr, &rec.Location, &rec.Notes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrEventNotFound
	}
	if err != nil {
		return nil, err
	}
	if ts, parseErr := parseFlexibleTimestamp(tsStr); parseErr == nil {
		rec.Timestamp = ts
	}
	return &rec, nil
}

func updateDeviceChangeByID(table string, id int, ts time.Time, location, notes string) (*deviceChangeRow, time.Time, error) {
	conn := getDB()
	if conn == nil {
		return nil, time.Time{}, fmt.Errorf("database unavailable")
	}
	existing, err := getDeviceChangeByID(table, id)
	if err != nil {
		return nil, time.Time{}, err
	}
	tsUTC := ts.UTC()
	tsStr := tsUTC.Format("2006-01-02 15:04:05")
	res, err := conn.Exec(
		fmt.Sprintf(`UPDATE %s SET timestamp = ?, location = ?, notes = ? WHERE id = ?`, table),
		tsStr, location, notes, id,
	)
	if err != nil {
		return nil, time.Time{}, err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return nil, time.Time{}, ErrEventNotFound
	}
	updated, err := getDeviceChangeByID(table, id)
	if err != nil {
		return nil, time.Time{}, err
	}
	return updated, earliestTime(existing.Timestamp, tsUTC), nil
}

func deleteDeviceChangeByID(table string, id int) (time.Time, error) {
	conn := getDB()
	if conn == nil {
		return time.Time{}, fmt.Errorf("database unavailable")
	}
	existing, err := getDeviceChangeByID(table, id)
	if err != nil {
		return time.Time{}, err
	}
	res, err := conn.Exec(fmt.Sprintf(`DELETE FROM %s WHERE id = ?`, table), id)
	if err != nil {
		return time.Time{}, err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return time.Time{}, ErrEventNotFound
	}
	return existing.Timestamp.UTC(), nil
}

// GetSiteChanges returns site changes within the last `hours` hours, newest first.
func GetSiteChanges(hours int) ([]SiteChangeRecord, error) {
	rows, err := getDeviceChanges("site_changes", hours)
	if err != nil {
		return nil, err
	}
	out := make([]SiteChangeRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, SiteChangeRecord{ID: r.ID, Timestamp: r.Timestamp, Location: r.Location, Notes: r.Notes})
	}
	return out, nil
}

// GetSiteChangeByID returns a single site_changes row by ID or ErrEventNotFound.
func GetSiteChangeByID(id int) (*SiteChangeRecord, error) {
	r, err := getDeviceChangeByID("site_changes", id)
	if err != nil {
		return nil, err
	}
	return &SiteChangeRecord{ID: r.ID, Timestamp: r.Timestamp, Location: r.Location, Notes: r.Notes}, nil
}

// UpdateSiteChangeByID updates a site change and returns (updated, min(oldTS, newTS), err).
func UpdateSiteChangeByID(id int, ts time.Time, location, notes string) (*SiteChangeRecord, time.Time, error) {
	r, earliestTS, err := updateDeviceChangeByID("site_changes", id, ts, location, notes)
	if err != nil {
		return nil, time.Time{}, err
	}
	return &SiteChangeRecord{ID: r.ID, Timestamp: r.Timestamp, Location: r.Location, Notes: r.Notes}, earliestTS, nil
}

// DeleteSiteChangeByID removes a site change and returns its prior timestamp.
func DeleteSiteChangeByID(id int) (time.Time, error) {
	return deleteDeviceChangeByID("site_changes", id)
}

// GetSensorChanges returns sensor changes within the last `hours` hours, newest first.
func GetSensorChanges(hours int) ([]SensorChangeRecord, error) {
	rows, err := getDeviceChanges("sensor_changes", hours)
	if err != nil {
		return nil, err
	}
	out := make([]SensorChangeRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, SensorChangeRecord{ID: r.ID, Timestamp: r.Timestamp, Location: r.Location, Notes: r.Notes})
	}
	return out, nil
}

// GetSensorChangeByID returns a single sensor_changes row by ID or ErrEventNotFound.
func GetSensorChangeByID(id int) (*SensorChangeRecord, error) {
	r, err := getDeviceChangeByID("sensor_changes", id)
	if err != nil {
		return nil, err
	}
	return &SensorChangeRecord{ID: r.ID, Timestamp: r.Timestamp, Location: r.Location, Notes: r.Notes}, nil
}

// UpdateSensorChangeByID updates a sensor change and returns (updated, min(oldTS, newTS), err).
func UpdateSensorChangeByID(id int, ts time.Time, location, notes string) (*SensorChangeRecord, time.Time, error) {
	r, earliestTS, err := updateDeviceChangeByID("sensor_changes", id, ts, location, notes)
	if err != nil {
		return nil, time.Time{}, err
	}
	return &SensorChangeRecord{ID: r.ID, Timestamp: r.Timestamp, Location: r.Location, Notes: r.Notes}, earliestTS, nil
}

// DeleteSensorChangeByID removes a sensor change and returns its prior timestamp.
func DeleteSensorChangeByID(id int) (time.Time, error) {
	return deleteDeviceChangeByID("sensor_changes", id)
}

// ── Mandatory Deterministic EnKF Re-Replay Consistency Hook ──────────

// ReplayFromAffectedTimestamp invalidates cached optimizer/prediction state, removes
// stale cached open-loop predictions generated at or after earliestAffected, and runs
// a deterministic EnKF re-replay from prior to earliestAffected forward to now.
func ReplayFromAffectedTimestamp(earliestAffected time.Time) (*CurrentStateResponse, error) {
	replayMu.Lock()
	defer replayMu.Unlock()

	invalidateOptCache()

	if conn := getDB(); conn != nil && !earliestAffected.IsZero() {
		cutoffStr := earliestAffected.UTC().Format("2006-01-02 15:04:05")
		if _, err := conn.Exec(`DELETE FROM predictions WHERE datetime(created_at) >= datetime(?)`, cutoffStr); err != nil {
			log.Printf("[Replay] Failed pruning stale predictions >= %s: %v", cutoffStr, err)
		}
	}

	var ptr *time.Time
	if !earliestAffected.IsZero() {
		t := earliestAffected.UTC()
		ptr = &t
	}
	state, err := ComputeCurrentStateFrom(GetPatientWeightKg(), ptr)
	if err != nil {
		return nil, err
	}
	log.Printf("[Replay] Re-replayed EnKF from %s -> mode=%s iob=%.2fU cob=%.1fg",
		earliestAffected.UTC().Format(time.RFC3339), state.Mode, state.IOB, state.COB)
	return state, nil
}

// ── HTTP Helpers & Request Payloads ──────────────────────────────────

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func extractRecordID(r *http.Request, prefix string) (int, error) {
	idStr := r.PathValue("id")
	if idStr == "" {
		idStr = strings.TrimPrefix(r.URL.Path, prefix)
	}
	if idStr == "" {
		idStr = r.URL.Query().Get("id")
	}
	idStr = strings.Trim(idStr, "/")
	if idStr == "" || strings.Contains(idStr, "/") {
		return 0, fmt.Errorf("invalid or missing id")
	}
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("id must be a positive integer")
	}
	return id, nil
}

func mapCRUDErrorStatus(err error) int {
	switch {
	case errors.Is(err, ErrEventNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrImmutableCGMReading):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

type UpdateMealRequest struct {
	ID            int      `json:"id"`
	Timestamp     *string  `json:"timestamp"`
	Name          *string  `json:"name"`
	CarbsG        *float64 `json:"carbs_g"`
	FatG          *float64 `json:"fat_g"`
	ProteinG      *float64 `json:"protein_g"`
	SugarG        *float64 `json:"sugar_g"`
	FiberG        *float64 `json:"fiber_g"`
	GlycemicIndex *int     `json:"glycemic_index"`
	CaffeineMg       *float64 `json:"caffeine_mg"`
	AlcoholGrams     *float64 `json:"alcohol_grams"`
	SourceConfidence *string  `json:"source_confidence"`
}

type UpdateBolusRequest struct {
	ID           int      `json:"id"`
	Timestamp    *string  `json:"timestamp"`
	Units        *float64 `json:"units"`
	Type         *string  `json:"type"`
	DurationMin  *int     `json:"duration_min"`
	Formulation  *string  `json:"formulation"`
	DeliveryMode *string  `json:"delivery_mode"`
}

type UpdateFingerstickRequest struct {
	ID           int      `json:"id"`
	Timestamp    *string  `json:"timestamp"`
	ValueMgDl    *float64 `json:"value_mgdl"`
	Source       *string  `json:"source"`
	Trend        *string  `json:"trend"`
	CensoredHigh *bool    `json:"censored_high"`
}

type UpdateDeviceChangeRequest struct {
	ID                   int      `json:"id"`
	Timestamp            *string  `json:"timestamp"`
	Location             *string  `json:"location"`
	Notes                *string  `json:"notes"`
	PreviousSiteFailed   *bool    `json:"previous_site_failed"`
	FailureLookbackHours *float64 `json:"failure_lookback_hours"`
}

// ── Meal Handlers ────────────────────────────────────────────────────

func handleMealByID(w http.ResponseWriter, r *http.Request) {
	id, err := extractRecordID(r, "/api/meals/")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	switch r.Method {
	case http.MethodPut, http.MethodPatch:
		var req UpdateMealRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}
		updateMealAndReplay(w, id, req)
	case http.MethodDelete:
		deleteMealAndReplay(w, id)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func updateMealAndReplay(w http.ResponseWriter, id int, req UpdateMealRequest) {
	existing, err := GetMealByID(id)
	if err != nil {
		writeJSONError(w, mapCRUDErrorStatus(err), err.Error())
		return
	}

	ts := existing.Timestamp
	if req.Timestamp != nil {
		if strings.TrimSpace(*req.Timestamp) == "" {
			writeJSONError(w, http.StatusBadRequest, "timestamp cannot be empty")
			return
		}
		parsed, parseErr := parseFlexibleTimestamp(*req.Timestamp)
		if parseErr != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid timestamp: "+parseErr.Error())
			return
		}
		ts = parsed
	}

	name := existing.Name
	if req.Name != nil {
		name = *req.Name
	}
	carbs := existing.CarbsG
	if req.CarbsG != nil {
		carbs = *req.CarbsG
	}
	fat := existing.FatG
	if req.FatG != nil {
		fat = *req.FatG
	}
	protein := existing.ProteinG
	if req.ProteinG != nil {
		protein = *req.ProteinG
	}
	sugar := existing.SugarG
	if req.SugarG != nil {
		sugar = *req.SugarG
	}
	fiber := existing.FiberG
	if req.FiberG != nil {
		fiber = *req.FiberG
	}
	gi := existing.GlycemicIndex
	if req.GlycemicIndex != nil {
		gi = *req.GlycemicIndex
	}
	caffeineMg := existing.CaffeineMg
	if req.CaffeineMg != nil {
		caffeineMg = *req.CaffeineMg
	}
	alcoholGrams := existing.AlcoholGrams
	if req.AlcoholGrams != nil {
		alcoholGrams = *req.AlcoholGrams
	}
	sourceConfidence := existing.SourceConfidence
	if req.SourceConfidence != nil {
		if !dbschema.IsValidMealSourceConfidence(*req.SourceConfidence) {
			writeJSONError(w, http.StatusBadRequest, "invalid source_confidence: must be verified_weighed, chain_menu_api, or ai_estimate")
			return
		}
		sourceConfidence = dbschema.NormalizeMealSourceConfidence(*req.SourceConfidence)
	}

	if !isFiniteNonNeg(carbs) || !isFiniteNonNeg(fat) || !isFiniteNonNeg(protein) || !isFiniteNonNeg(sugar) || !isFiniteNonNeg(fiber) {
		writeJSONError(w, http.StatusBadRequest, "meal macronutrients must be finite and non-negative")
		return
	}
	if !isFiniteNonNeg(caffeineMg) {
		writeJSONError(w, http.StatusBadRequest, "caffeine_mg must be finite and non-negative")
		return
	}
	if !isFiniteNonNeg(alcoholGrams) {
		writeJSONError(w, http.StatusBadRequest, "alcohol_grams must be finite and non-negative")
		return
	}
	if gi < 0 || gi > 150 {
		writeJSONError(w, http.StatusBadRequest, "glycemic_index must be between 0 and 150")
		return
	}

	updated, earliestTS, err := UpdateMealFullWithConfidence(id, ts, name, carbs, fat, protein, sugar, fiber, gi, caffeineMg, alcoholGrams, sourceConfidence)
	if err != nil {
		writeJSONError(w, mapCRUDErrorStatus(err), err.Error())
		return
	}

	state, err := ReplayFromAffectedTimestamp(earliestTS)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "meal updated but replay failed: "+err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":        "updated",
		"id":            id,
		"meal":          updated,
		"replayed_from": earliestTS.Format(time.RFC3339),
		"state":         state,
	})
}

func deleteMealAndReplay(w http.ResponseWriter, id int) {
	if id <= 0 {
		writeJSONError(w, http.StatusBadRequest, "id must be a positive integer")
		return
	}
	oldTS, err := DeleteMealByID(id)
	if err != nil {
		writeJSONError(w, mapCRUDErrorStatus(err), err.Error())
		return
	}
	state, err := ReplayFromAffectedTimestamp(oldTS)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "meal deleted but replay failed: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":        "deleted",
		"id":            id,
		"replayed_from": oldTS.Format(time.RFC3339),
		"state":         state,
	})
}

// ── Bolus Handlers ───────────────────────────────────────────────────

func handleBolusesCollection(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		hours := 168
		if hStr := r.URL.Query().Get("hours"); hStr != "" {
			if h, err := strconv.Atoi(hStr); err == nil && h > 0 {
				hours = h
			}
		}
		list, err := GetBoluses(hours)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if list == nil {
			list = []InsulinDoseRecord{}
		}
		writeJSON(w, http.StatusOK, list)
	case http.MethodPost:
		var req struct {
			Timestamp    *string `json:"timestamp"`
			Units        float64 `json:"units"`
			Type         string  `json:"type"`
			DurationMin  int     `json:"duration_min"`
			Formulation  string  `json:"formulation"`
			DeliveryMode string  `json:"delivery_mode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}
		if math.IsNaN(req.Units) || math.IsInf(req.Units, 0) || req.Units <= 0 || req.Units > 100.0 {
			writeJSONError(w, http.StatusBadRequest, "units must be > 0 and <= 100")
			return
		}
		if req.DurationMin < 0 || req.DurationMin > 480 {
			writeJSONError(w, http.StatusBadRequest, "duration_min must be between 0 and 480")
			return
		}
		ts := time.Now().UTC()
		if req.Timestamp != nil && strings.TrimSpace(*req.Timestamp) != "" {
			parsed, parseErr := parseFlexibleTimestamp(*req.Timestamp)
			if parseErr != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid timestamp: "+parseErr.Error())
				return
			}
			ts = parsed.UTC()
		}
		insType := strings.TrimSpace(req.Type)
		if insType == "" {
			if req.DurationMin > 0 {
				insType = "extended"
			} else {
				insType = "rapid"
			}
		}
		id, err := LogInsulinWithMetadataID(ts, req.Units, insType, req.DurationMin, req.Formulation, req.DeliveryMode)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		created, _ := GetBolusByID(int(id))
		state, err := ReplayFromAffectedTimestamp(ts)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "bolus created but replay failed: "+err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]interface{}{
			"status":        "created",
			"id":            id,
			"bolus":         created,
			"replayed_from": ts.Format(time.RFC3339),
			"state":         state,
		})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func handleBolusByID(w http.ResponseWriter, r *http.Request) {
	prefix := "/api/boluses/"
	if strings.HasPrefix(r.URL.Path, "/api/insulin/") {
		prefix = "/api/insulin/"
	}
	id, err := extractRecordID(r, prefix)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	switch r.Method {
	case http.MethodPut, http.MethodPatch:
		var req UpdateBolusRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}
		existing, err := GetBolusByID(id)
		if err != nil {
			writeJSONError(w, mapCRUDErrorStatus(err), err.Error())
			return
		}
		ts := existing.Timestamp
		if req.Timestamp != nil {
			if strings.TrimSpace(*req.Timestamp) == "" {
				writeJSONError(w, http.StatusBadRequest, "timestamp cannot be empty")
				return
			}
			parsed, parseErr := parseFlexibleTimestamp(*req.Timestamp)
			if parseErr != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid timestamp: "+parseErr.Error())
				return
			}
			ts = parsed
		}
		units := existing.Units
		if req.Units != nil {
			units = *req.Units
		}
		if math.IsNaN(units) || math.IsInf(units, 0) || units <= 0 || units > 100.0 {
			writeJSONError(w, http.StatusBadRequest, "units must be > 0 and <= 100")
			return
		}
		insType := existing.Type
		if req.Type != nil {
			insType = strings.TrimSpace(*req.Type)
		}
		if insType == "" {
			insType = "rapid"
		}
		durationMin := existing.DurationMin
		if req.DurationMin != nil {
			durationMin = *req.DurationMin
		}
		if durationMin < 0 || durationMin > 480 {
			writeJSONError(w, http.StatusBadRequest, "duration_min must be between 0 and 480")
			return
		}

		updated, earliestTS, err := UpdateBolusWithMetadataByID(id, ts, units, insType, durationMin, req.Formulation, req.DeliveryMode)
		if err != nil {
			writeJSONError(w, mapCRUDErrorStatus(err), err.Error())
			return
		}
		state, err := ReplayFromAffectedTimestamp(earliestTS)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "bolus updated but replay failed: "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":        "updated",
			"id":            id,
			"bolus":         updated,
			"replayed_from": earliestTS.Format(time.RFC3339),
			"state":         state,
		})
	case http.MethodDelete:
		oldTS, err := DeleteBolusByID(id)
		if err != nil {
			writeJSONError(w, mapCRUDErrorStatus(err), err.Error())
			return
		}
		state, err := ReplayFromAffectedTimestamp(oldTS)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "bolus deleted but replay failed: "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":        "deleted",
			"id":            id,
			"replayed_from": oldTS.Format(time.RFC3339),
			"state":         state,
		})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// ── Fingerstick Handlers ─────────────────────────────────────────────

func handleFingersticksCollection(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	hours := 168
	if hStr := r.URL.Query().Get("hours"); hStr != "" {
		if h, err := strconv.Atoi(hStr); err == nil && h > 0 {
			hours = h
		}
	}
	list, err := GetFingersticks(hours)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if list == nil {
		list = []BGReadingRecord{}
	}
	writeJSON(w, http.StatusOK, list)
}

func handleFingerstickByID(w http.ResponseWriter, r *http.Request) {
	prefix := "/api/fingersticks/"
	if strings.HasPrefix(r.URL.Path, "/api/bg/") {
		prefix = "/api/bg/"
	}
	id, err := extractRecordID(r, prefix)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	switch r.Method {
	case http.MethodPut, http.MethodPatch:
		var req UpdateFingerstickRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}
		existing, err := GetBGReadingByID(id)
		if err != nil {
			writeJSONError(w, mapCRUDErrorStatus(err), err.Error())
			return
		}
		if existing.Source != "fingerstick" && existing.Source != "fingerstick_hi" {
			writeJSONError(w, http.StatusBadRequest, ErrImmutableCGMReading.Error())
			return
		}

		ts := existing.Timestamp
		if req.Timestamp != nil {
			if strings.TrimSpace(*req.Timestamp) == "" {
				writeJSONError(w, http.StatusBadRequest, "timestamp cannot be empty")
				return
			}
			parsed, parseErr := parseFlexibleTimestamp(*req.Timestamp)
			if parseErr != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid timestamp: "+parseErr.Error())
				return
			}
			ts = parsed
		}

		val := existing.ValueMgDl
		if req.ValueMgDl != nil {
			val = *req.ValueMgDl
		}
		src := existing.Source
		if req.Source != nil {
			src = strings.TrimSpace(*req.Source)
		}
		trend := existing.Trend
		if req.Trend != nil {
			trend = strings.TrimSpace(*req.Trend)
		}

		if req.CensoredHigh != nil {
			if *req.CensoredHigh {
				val = 600.0
				src = "fingerstick_hi"
				trend = "HI"
			} else if src == "fingerstick_hi" {
				src = "fingerstick"
				if trend == "HI" || trend == "" {
					trend = "Manual"
				}
			}
		} else if src == "fingerstick_hi" {
			val = 600.0
			trend = "HI"
		}

		if src != "fingerstick" && src != "fingerstick_hi" {
			writeJSONError(w, http.StatusBadRequest, "source must be 'fingerstick' or 'fingerstick_hi'")
			return
		}
		if math.IsNaN(val) || math.IsInf(val, 0) || val < 20.0 || val > 600.0 {
			writeJSONError(w, http.StatusBadRequest, "value_mgdl must be between 20 and 600")
			return
		}

		updated, earliestTS, err := UpdateFingerstickByID(id, ts, val, src, trend)
		if err != nil {
			writeJSONError(w, mapCRUDErrorStatus(err), err.Error())
			return
		}
		state, err := ReplayFromAffectedTimestamp(earliestTS)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "fingerstick updated but replay failed: "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":        "updated",
			"id":            id,
			"fingerstick":   updated,
			"replayed_from": earliestTS.Format(time.RFC3339),
			"state":         state,
		})
	case http.MethodDelete:
		oldTS, err := DeleteFingerstickByID(id)
		if err != nil {
			writeJSONError(w, mapCRUDErrorStatus(err), err.Error())
			return
		}
		state, err := ReplayFromAffectedTimestamp(oldTS)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "fingerstick deleted but replay failed: "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":        "deleted",
			"id":            id,
			"replayed_from": oldTS.Format(time.RFC3339),
			"state":         state,
		})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// ── Site & Sensor Change Handlers ────────────────────────────────────

func handleSiteChangesCollection(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	hours := 168
	if hStr := r.URL.Query().Get("hours"); hStr != "" {
		if h, err := strconv.Atoi(hStr); err == nil && h > 0 {
			hours = h
		}
	}
	list, err := GetSiteChanges(hours)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func handleSensorChangesCollection(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	hours := 168
	if hStr := r.URL.Query().Get("hours"); hStr != "" {
		if h, err := strconv.Atoi(hStr); err == nil && h > 0 {
			hours = h
		}
	}
	list, err := GetSensorChanges(hours)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func handleDeviceChangeByID(w http.ResponseWriter, r *http.Request, table, prefix, label, respKey string) {
	id, err := extractRecordID(r, prefix)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	switch r.Method {
	case http.MethodPut, http.MethodPatch:
		var req UpdateDeviceChangeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}
		existing, err := getDeviceChangeByID(table, id)
		if err != nil {
			writeJSONError(w, mapCRUDErrorStatus(err), err.Error())
			return
		}

		ts := existing.Timestamp
		if req.Timestamp != nil {
			if strings.TrimSpace(*req.Timestamp) == "" {
				writeJSONError(w, http.StatusBadRequest, "timestamp cannot be empty")
				return
			}
			parsed, parseErr := parseFlexibleTimestamp(*req.Timestamp)
			if parseErr != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid timestamp: "+parseErr.Error())
				return
			}
			ts = parsed
		}

		location := existing.Location
		if req.Location != nil {
			location = strings.TrimSpace(*req.Location)
		}
		if location == "" {
			location = "Abdomen"
		}

		notes := existing.Notes
		if req.Notes != nil {
			notes = strings.TrimSpace(*req.Notes)
		}

		lookbackHours := 8.0
		if table == "site_changes" && req.PreviousSiteFailed != nil && *req.PreviousSiteFailed {
			if req.FailureLookbackHours != nil {
				if math.IsNaN(*req.FailureLookbackHours) || math.IsInf(*req.FailureLookbackHours, 0) || *req.FailureLookbackHours < 0 {
					writeJSONError(w, http.StatusBadRequest, "failure_lookback_hours must be >= 0")
					return
				}
				if *req.FailureLookbackHours > 0 {
					lookbackHours = *req.FailureLookbackHours
				}
			}
		}

		updated, earliestTS, err := updateDeviceChangeByID(table, id, ts, location, notes)
		if err != nil {
			writeJSONError(w, mapCRUDErrorStatus(err), err.Error())
			return
		}

		var updatedExcl *ExclusionWindow
		if table == "site_changes" && req.PreviousSiteFailed != nil {
			excl, exclEarliest, exclErr := UpsertSiteLeakExclusion(existing.Timestamp, ts, *req.PreviousSiteFailed, lookbackHours, location, notes)
			if exclErr != nil {
				writeJSONError(w, http.StatusInternalServerError, "site change updated but exclusion update failed: "+exclErr.Error())
				return
			}
			updatedExcl = excl
			if !exclEarliest.IsZero() {
				earliestTS = earliestTime(earliestTS, exclEarliest)
			}
		}

		state, err := ReplayFromAffectedTimestamp(earliestTS)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, label+" updated but replay failed: "+err.Error())
			return
		}

		var rec interface{}
		if table == "site_changes" {
			rec = SiteChangeRecord{ID: updated.ID, Timestamp: updated.Timestamp, Location: updated.Location, Notes: updated.Notes}
		} else {
			rec = SensorChangeRecord{ID: updated.ID, Timestamp: updated.Timestamp, Location: updated.Location, Notes: updated.Notes}
		}
		respPayload := map[string]interface{}{
			"status":        "updated",
			"id":            id,
			respKey:         rec,
			"replayed_from": earliestTS.Format(time.RFC3339),
			"state":         state,
		}
		if updatedExcl != nil {
			respPayload["exclusion_window"] = updatedExcl
		}
		writeJSON(w, http.StatusOK, respPayload)
	case http.MethodDelete:
		oldTS, err := deleteDeviceChangeByID(table, id)
		if err != nil {
			writeJSONError(w, mapCRUDErrorStatus(err), err.Error())
			return
		}
		state, err := ReplayFromAffectedTimestamp(oldTS)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, label+" deleted but replay failed: "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":        "deleted",
			"id":            id,
			"replayed_from": oldTS.Format(time.RFC3339),
			"state":         state,
		})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func handleSiteChangeByID(w http.ResponseWriter, r *http.Request) {
	handleDeviceChangeByID(w, r, "site_changes", "/api/site_changes/", "site change", "site_change")
}

func handleSensorChangeByID(w http.ResponseWriter, r *http.Request) {
	handleDeviceChangeByID(w, r, "sensor_changes", "/api/sensor_changes/", "sensor change", "sensor_change")
}
