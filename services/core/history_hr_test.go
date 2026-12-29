package main

import (
	"database/sql"
	"math"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	_ "github.com/mattn/go-sqlite3"
)

func newHRTestDB(t *testing.T, withDailyRHR bool) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	stmts := []string{
		`CREATE TABLE bg_readings (timestamp TEXT, value_mgdl REAL, source TEXT)`,
		`CREATE TABLE meals (id INTEGER PRIMARY KEY, timestamp TEXT, carbs_g REAL, fat_g REAL, protein_g REAL, sugar_g REAL, fiber_g REAL, glycemic_index REAL, caffeine_mg REAL, alcohol_grams REAL, source_confidence TEXT, viscosity REAL, matrix_source TEXT, name TEXT)`,
		`CREATE TABLE insulin_doses (timestamp TEXT, units REAL, type TEXT, delivery_mode TEXT, decision_id TEXT, duration_min INTEGER)`,
		`CREATE TABLE basal_rates (timestamp TEXT, rate_u_hr REAL)`,
		`CREATE TABLE activity_data (id INTEGER PRIMARY KEY, timestamp TEXT NOT NULL, steps INTEGER NOT NULL DEFAULT 0, heart_rate_bpm REAL, UNIQUE(timestamp))`,
	}
	if withDailyRHR {
		stmts = append(stmts, `CREATE TABLE daily_resting_heart_rate (date_local TEXT PRIMARY KEY, resting_hr_bpm REAL NOT NULL, data_source TEXT, updated_at_utc TEXT)`)
	}
	for _, s := range stmts {
		if _, err := conn.Exec(s); err != nil {
			t.Fatalf("exec %q: %v", s, err)
		}
	}
	return conn
}

func TestQueryHistoryBucketNoStaleHRForwardFill(t *testing.T) {
	conn := newHRTestDB(t, false)
	t0 := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)

	_, err := conn.Exec(`INSERT INTO activity_data (timestamp, steps, heart_rate_bpm) VALUES (?, 120, 102.0), (?, 60, 108.0)`,
		t0.Format("2006-01-02 15:04:05"),
		t0.Add(2*time.Minute).Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		t.Fatalf("insert hr: %v", err)
	}
	// Null/zero HR bucket at +5m, empty bucket at +10m.
	_, err = conn.Exec(`INSERT INTO activity_data (timestamp, steps, heart_rate_bpm) VALUES (?, 50, NULL), (?, 20, 0.0)`,
		t0.Add(5*time.Minute).Format("2006-01-02 15:04:05"),
		t0.Add(7*time.Minute).Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		t.Fatalf("insert null hr: %v", err)
	}

	lastMeal := t0.Add(-6 * time.Hour)
	b0 := queryHistoryBucket(conn, t0, &lastMeal)
	if math.Abs(b0.HeartRateBPM-105.0) > 1e-9 {
		t.Fatalf("b0 HeartRateBPM = %.4f, want 105.0", b0.HeartRateBPM)
	}
	if math.Abs(b0.StepRate-36.0) > 1e-9 {
		t.Fatalf("b0 StepRate = %.4f, want 36.0", b0.StepRate)
	}

	b1 := queryHistoryBucket(conn, t0.Add(5*time.Minute), &lastMeal)
	if b1.HeartRateBPM != 0 {
		t.Fatalf("b1 HeartRateBPM = %.4f, want 0 (null/zero must not leak)", b1.HeartRateBPM)
	}
	b2 := queryHistoryBucket(conn, t0.Add(10*time.Minute), &lastMeal)
	if b2.HeartRateBPM != 0 {
		t.Fatalf("b2 HeartRateBPM = %.4f, want 0 (must not forward-fill stale HR)", b2.HeartRateBPM)
	}
}

func TestResolveCausalRestingHR(t *testing.T) {
	loc := time.FixedZone("CST", -6*3600)

	t.Run("prefers_daily_rhr_strictly_causal", func(t *testing.T) {
		conn := newHRTestDB(t, true)
		_, _ = conn.Exec(`INSERT INTO daily_resting_heart_rate (date_local, resting_hr_bpm) VALUES ('2026-12-26', 64.0), ('2026-12-28', 78.0)`)
		// Overnight samples should lose to daily_resting_heart_rate.
		_, _ = conn.Exec(`INSERT INTO activity_data (timestamp, steps, heart_rate_bpm) VALUES (?, 0, 58.0)`,
			time.Date(2026, 12, 27, 2, 0, 0, 0, loc).UTC().Format("2006-01-02 15:04:05"))

		at := time.Date(2026, 12, 27, 12, 0, 0, 0, loc).UTC()
		if got := ResolveCausalRestingHR(conn, at, loc); got != 64.0 {
			t.Fatalf("got %.2f, want 64.0 (must ignore future 2026-12-28)", got)
		}
	})

	t.Run("overnight_median_fallback_ignores_daytime_and_future", func(t *testing.T) {
		conn := newHRTestDB(t, false)
		samples := []struct {
			local time.Time
			hr    float64
		}{
			{time.Date(2026, 12, 27, 1, 30, 0, 0, loc), 60.0},
			{time.Date(2026, 12, 27, 2, 30, 0, 0, loc), 66.0},
			{time.Date(2026, 12, 27, 4, 0, 0, 0, loc), 70.0},
			{time.Date(2026, 12, 27, 10, 0, 0, 0, loc), 120.0}, // daytime ignored
			{time.Date(2026, 12, 28, 2, 0, 0, 0, loc), 88.0},   // future overnight ignored
		}
		for _, s := range samples {
			if _, err := conn.Exec(`INSERT INTO activity_data (timestamp, steps, heart_rate_bpm) VALUES (?, 0, ?)`,
				s.local.UTC().Format("2006-01-02 15:04:05"), s.hr); err != nil {
				t.Fatalf("insert sample: %v", err)
			}
		}

		at := time.Date(2026, 12, 27, 12, 0, 0, 0, loc).UTC()
		if got := ResolveCausalRestingHR(conn, at, loc); got != 66.0 {
			t.Fatalf("got %.2f, want 66.0", got)
		}
	})

	t.Run("clamps_and_defaults", func(t *testing.T) {
		conn := newHRTestDB(t, true)
		at := time.Date(2026, 12, 27, 12, 0, 0, 0, loc).UTC()
		if got := ResolveCausalRestingHR(conn, at, loc); got != stubbington.DefaultRestingHRBPM {
			t.Fatalf("empty got %.2f, want %.2f", got, stubbington.DefaultRestingHRBPM)
		}

		_, _ = conn.Exec(`INSERT INTO daily_resting_heart_rate (date_local, resting_hr_bpm) VALUES ('2026-12-27', 42.0)`)
		if got := ResolveCausalRestingHR(conn, at, loc); got != stubbington.MinRestingHRBPM {
			t.Fatalf("low got %.2f, want %.2f", got, stubbington.MinRestingHRBPM)
		}

		_, _ = conn.Exec(`UPDATE daily_resting_heart_rate SET resting_hr_bpm = 98.0 WHERE date_local = '2026-12-27'`)
		if got := ResolveCausalRestingHR(conn, at, loc); got != stubbington.MaxRestingHRBPM {
			t.Fatalf("high got %.2f, want %.2f", got, stubbington.MaxRestingHRBPM)
		}
	})
}
