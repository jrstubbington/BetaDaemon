package dbschema

import (
	"database/sql"
	"fmt"
	"time"
)

// DeviceHistoryDDL creates the append-only dated device/insulin/CGM-sensor
// transition table. Rows are never updated or deleted by BetaDaemon; the
// device active at time t is the row with the greatest effective_from <= t.
// effective_from is written through CanonicalUTC (fixed width, trailing Z) so
// lexicographic order is chronological. The very first row is a seed
// (is_seed = 1, effective_from at the Unix epoch) carrying the pre-existing
// pump profile so earlier history keeps resolving to it.
const DeviceHistoryDDL = `
CREATE TABLE IF NOT EXISTS device_history (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    effective_from TEXT NOT NULL,
    pump_profile_json TEXT NOT NULL,
    formulation TEXT NOT NULL DEFAULT '',
    sensor_preset_id TEXT NOT NULL DEFAULT '',
    notes TEXT NOT NULL DEFAULT '',
    is_seed INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_device_history_effective
    ON device_history(effective_from, id);
`

// DeviceHistoryRow is one stored device transition.
type DeviceHistoryRow struct {
	ID              int64
	EffectiveFrom   time.Time
	PumpProfileJSON string
	Formulation     string
	SensorPresetID  string
	Notes           string
	IsSeed          bool
	CreatedAt       time.Time
}

// ApplyDeviceHistorySchema idempotently creates the device_history table.
func ApplyDeviceHistorySchema(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("nil database handle")
	}
	if _, err := db.Exec(DeviceHistoryDDL); err != nil {
		return fmt.Errorf("apply device_history schema: %w", err)
	}
	return nil
}

// InsertDeviceHistory appends a transition row and returns its id.
func InsertDeviceHistory(db *sql.DB, row DeviceHistoryRow) (int64, error) {
	if db == nil {
		return 0, fmt.Errorf("nil database handle")
	}
	created := row.CreatedAt
	if created.IsZero() {
		created = time.Now()
	}
	seed := 0
	if row.IsSeed {
		seed = 1
	}
	res, err := db.Exec(`INSERT INTO device_history
		(effective_from, pump_profile_json, formulation, sensor_preset_id, notes, is_seed, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		CanonicalUTC(row.EffectiveFrom), row.PumpProfileJSON, row.Formulation,
		row.SensorPresetID, row.Notes, seed, CanonicalUTC(created))
	if err != nil {
		return 0, fmt.Errorf("insert device_history: %w", err)
	}
	return res.LastInsertId()
}

// ListDeviceHistory returns all rows in chronological order
// (effective_from ascending, then insertion order).
func ListDeviceHistory(db *sql.DB) ([]DeviceHistoryRow, error) {
	if db == nil {
		return nil, fmt.Errorf("nil database handle")
	}
	rows, err := db.Query(`SELECT id, effective_from, pump_profile_json, formulation,
		sensor_preset_id, notes, is_seed, created_at FROM device_history
		ORDER BY effective_from ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("query device_history: %w", err)
	}
	defer rows.Close()
	var out []DeviceHistoryRow
	for rows.Next() {
		var r DeviceHistoryRow
		var eff, created string
		var seed int
		if err := rows.Scan(&r.ID, &eff, &r.PumpProfileJSON, &r.Formulation,
			&r.SensorPresetID, &r.Notes, &seed, &created); err != nil {
			return nil, err
		}
		r.IsSeed = seed != 0
		r.EffectiveFrom = parseCanonical(eff)
		r.CreatedAt = parseCanonical(created)
		out = append(out, r)
	}
	return out, rows.Err()
}

func parseCanonical(s string) time.Time {
	for _, layout := range []string{basalTelemetryCanonicalTimeLayout + "Z", time.RFC3339Nano} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
