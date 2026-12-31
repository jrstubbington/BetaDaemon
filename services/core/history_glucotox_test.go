package main

import (
	"database/sql"
	"math"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func TestQueryTrailingMeanBGCausalAndMinSamples(t *testing.T) {
	if got := QueryTrailingMeanBG(nil, time.Now().UTC(), 72*time.Hour, 12); got != 0 {
		t.Fatalf("nil conn: got %.2f, want 0", got)
	}

	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.Exec(`CREATE TABLE bg_readings (timestamp TEXT NOT NULL, value_mgdl REAL NOT NULL)`); err != nil {
		t.Fatalf("create table: %v", err)
	}

	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	// 15 valid readings strictly inside [t0-72h, t0) averaging 210.0 mg/dL.
	for i := 1; i <= 15; i++ {
		ts := t0.Add(-time.Duration(i*30) * time.Minute).Format(time.RFC3339)
		if _, err := conn.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl) VALUES (?, ?)`, ts, 210.0); err != nil {
			t.Fatalf("insert in-window: %v", err)
		}
	}
	// Out-of-window / non-causal sentinels that MUST be excluded.
	excluded := []struct {
		ts  time.Time
		val float64
	}{
		{t0, 500.0},
		{t0.Add(5 * time.Minute), 500.0},
		{t0.Add(-73 * time.Hour), 500.0},
		{t0.Add(-2 * time.Hour), 0.0},
	}
	for _, ex := range excluded {
		if _, err := conn.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl) VALUES (?, ?)`, ex.ts.Format(time.RFC3339), ex.val); err != nil {
			t.Fatalf("insert excluded: %v", err)
		}
	}

	got := QueryTrailingMeanBG(conn, t0, 72*time.Hour, 12)
	if math.Abs(got-210.0) > 1e-6 {
		t.Fatalf("QueryTrailingMeanBG = %.6f, want 210.0", got)
	}
	if belowMin := QueryTrailingMeanBG(conn, t0, 72*time.Hour, 20); belowMin != 0 {
		t.Fatalf("below minSamples: got %.6f, want 0", belowMin)
	}
	if zeroTime := QueryTrailingMeanBG(conn, time.Time{}, 72*time.Hour, 12); zeroTime != 0 {
		t.Fatalf("zero time: got %.6f, want 0", zeroTime)
	}
}
