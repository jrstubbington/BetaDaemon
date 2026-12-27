package main

import (
	"testing"
)

func TestInitDBCreatesDailyRestingHeartRateTable(t *testing.T) {
	setupTestDB(t)

	cols := map[string]bool{}
	rows, err := db.Query(`PRAGMA table_info(daily_resting_heart_rate)`)
	if err != nil {
		t.Fatalf("table_info daily_resting_heart_rate: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var name, colType string
		var dflt interface{}
		if err := rows.Scan(&cid, &name, &colType, &notnull, &dflt, &pk); err != nil {
			t.Fatalf("scan table_info: %v", err)
		}
		cols[name] = true
	}
	for _, want := range []string{"date_local", "resting_hr_bpm", "data_source", "updated_at_utc"} {
		if !cols[want] {
			t.Errorf("daily_resting_heart_rate missing column %q (got %v)", want, cols)
		}
	}

	if _, err := db.Exec(`INSERT INTO daily_resting_heart_rate (date_local, resting_hr_bpm, data_source, updated_at_utc)
		VALUES ('2026-12-25', 75, 'com.google.android.apps.fitness', '2026-12-27T12:00:00Z')
		ON CONFLICT(date_local) DO UPDATE SET resting_hr_bpm = excluded.resting_hr_bpm, data_source = excluded.data_source, updated_at_utc = excluded.updated_at_utc`); err != nil {
		t.Fatalf("initial insert: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO daily_resting_heart_rate (date_local, resting_hr_bpm, data_source, updated_at_utc)
		VALUES ('2026-12-25', 69, 'com.google.android.apps.fitness', '2026-12-27T13:00:00Z')
		ON CONFLICT(date_local) DO UPDATE SET resting_hr_bpm = excluded.resting_hr_bpm, data_source = excluded.data_source, updated_at_utc = excluded.updated_at_utc`); err != nil {
		t.Fatalf("idempotent upsert: %v", err)
	}

	var count int
	var bpm float64
	if err := db.QueryRow(`SELECT COUNT(*), MIN(resting_hr_bpm) FROM daily_resting_heart_rate WHERE date_local = '2026-12-25'`).Scan(&count, &bpm); err != nil {
		t.Fatalf("verify upsert: %v", err)
	}
	if count != 1 || bpm != 69 {
		t.Fatalf("got count=%d bpm=%v, want count=1 bpm=69", count, bpm)
	}
}
