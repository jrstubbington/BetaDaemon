package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseGlookoTimestamp(t *testing.T) {
	c := NewGlookoClient()
	for _, tt := range []struct {
		name, input, want string
	}{
		{"December 7.6U live payload", "2026-12-03T10:38:20.000Z", "2026-12-03T16:38:20Z"},
		{"July wall clock with Z", "2026-07-03T10:38:20.000Z", "2026-07-03T15:38:20Z"},
		{"December 5.7U live payload", "2026-12-03T12:24:24.000Z", "2026-12-03T18:24:24Z"},
		{"December naive", "2026-12-03T10:38:20", "2026-12-03T16:38:20Z"},
		{"July naive", "2026-07-03T10:38:20", "2026-07-03T15:38:20Z"},
		{"no fractional seconds", "2026-12-03T10:38:20Z", "2026-12-03T16:38:20Z"},
		{"nanoseconds", "2026-12-03T10:38:20.123456789Z", "2026-12-03T16:38:20.123456789Z"},
		{"UTC date rollover", "2026-12-03T23:38:20.000Z", "2026-12-04T05:38:20Z"},
		{"explicit CST", "2026-12-03T10:38:20.000-06:00", "2026-12-03T16:38:20Z"},
		{"explicit CDT", "2026-07-03T10:38:20-05:00", "2026-07-03T15:38:20Z"},
		{"numeric UTC is authoritative", "2026-12-03T16:38:20+00:00", "2026-12-03T16:38:20Z"},
		{"explicit non Chicago offset", "2026-12-03T10:38:20+01:00", "2026-12-03T09:38:20Z"},
		{"before spring transition", "2026-03-08T01:30:00Z", "2026-03-08T07:30:00Z"},
		{"after spring transition", "2026-03-08T03:30:00Z", "2026-03-08T08:30:00Z"},
		{"before fall transition", "2026-11-01T00:30:00Z", "2026-11-01T05:30:00Z"},
		{"after fall transition", "2026-11-01T02:30:00Z", "2026-11-01T08:30:00Z"},
		{"empty", "", ""},
		{"invalid", "not a timestamp", ""},
		{"invalid date", "2026-02-30T10:38:20Z", ""},
		{"invalid numeric offset", "2026-12-03T10:38:20-25:00", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := c.parseGlookoTimestamp(tt.input)
			if tt.want == "" {
				if !got.IsZero() {
					t.Fatalf("parse(%q) = %s, want zero time", tt.input, got)
				}
				return
			}
			want := mustGlookoTestTime(t, tt.want)
			if !got.Equal(want) || got.Location() != time.UTC {
				t.Errorf("parse(%q) = %s (%s), want %s (UTC)", tt.input, got.Format(time.RFC3339Nano), got.Location(), tt.want)
			}
		})
	}
}

func TestGlookoBolusDeduplicationAcrossDST(t *testing.T) {
	for _, tt := range []struct {
		name, raw, manual string
		units             float64
	}{
		{"December 7.6U", "2026-12-03T10:38:20.000Z", "2026-12-03T16:39:14.106547413Z", 7.6},
		{"December 5.7U", "2026-12-03T12:24:24.000Z", "2026-12-03T18:24:27.504693962Z", 5.7},
		{"July 7.6U", "2026-07-03T10:38:20.000Z", "2026-07-03T15:39:14.106547413Z", 7.6},
		{"July 5.7U", "2026-07-03T12:24:24.000Z", "2026-07-03T17:24:27.504693962Z", 5.7},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := newGlookoTestDB(t)
			manual := mustGlookoTestTime(t, tt.manual)
			if _, err := db.Exec("INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, 'rapid')", manual, tt.units); err != nil {
				t.Fatal(err)
			}
			c := NewGlookoClient()
			if res := c.parseAndInsertBolus(db, map[string]interface{}{"timestamp": tt.raw, "insulinDelivered": tt.units}, "deliveredBolus", nil); res.Parsed && res.Inserted {
				t.Error("synced bolus duplicated an existing manual dose")
			}
			assertGlookoRowCount(t, db, "insulin_doses", 1)
			assertGlookoStoredTime(t, db, "insulin_doses", "units", tt.units, manual)
		})
	}
}

func TestGlookoFetchInsulinDataDST(t *testing.T) {
	for _, tt := range []struct {
		name, date string
		utcHour    int
	}{
		{"CST", "2026-12-03", 16},
		{"CDT", "2026-07-03", 15},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := newGlookoTestDB(t)
			wantBolus := mustGlookoTestTime(t, fmt.Sprintf("%sT%02d:38:20Z", tt.date, tt.utcHour))
			wantSecondBolus := mustGlookoTestTime(t, fmt.Sprintf("%sT%02d:24:24Z", tt.date, tt.utcHour+2))
			// One known manual entry should deduplicate; the other tooltip bolus
			// must be inserted. The parent graph point must never become a dose.
			if _, err := db.Exec("INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 7.6, 'rapid')", wantBolus.Add(54*time.Second)); err != nil {
				t.Fatal(err)
			}
			payload := fmt.Sprintf(`{"series":{
				"deliveredBolus":[{"timestamp":"%[1]sT09:00:00.000Z","insulinDelivered":13.3,"tooltipData":[
					{"timestamp":"%[1]sT10:38:20.000Z","insulinDelivered":7.6},
					{"timestamp":"%[1]sT12:24:24.000Z","insulinDelivered":5.7}
				]}],
				"scheduledBasal":[
					{"timestamp":"%[1]sT10:38:20.000Z","rate":0.9},
					{"timestamp":"%[1]sT12:24:24.000Z","rate":1.1}
				]
			}}`, tt.date)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v3/graph/data" {
					t.Errorf("unexpected graph request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, payload)
			}))
			defer server.Close()
			c := &GlookoClient{Client: server.Client(), PatientID: "test-patient", APIBase: server.URL, DashboardOrigin: server.URL}
			for poll := 0; poll < 2; poll++ {
				if err := c.FetchInsulinData(db); err != nil {
					t.Fatal(err)
				}
				assertGlookoRowCount(t, db, "insulin_doses", 2)
				assertGlookoRowCount(t, db, "basal_rates", 2)
			}
			assertGlookoStoredTime(t, db, "insulin_doses", "units", 5.7, wantSecondBolus)
			assertGlookoStoredTime(t, db, "basal_rates", "rate_u_hr", 0.9, wantBolus)
			assertGlookoStoredTime(t, db, "basal_rates", "rate_u_hr", 1.1, wantSecondBolus)
		})
	}
}

func TestGlookoBolusDeduplicationWindow(t *testing.T) {
	for _, seconds := range []int{0, 150, 300, 600, 900, 901, 3600} {
		t.Run(fmt.Sprintf("%ds", seconds), func(t *testing.T) {
			db := newGlookoTestDB(t)
			want := mustGlookoTestTime(t, "2026-12-03T16:38:20Z")
			if _, err := db.Exec("INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 7.6, 'rapid')", want.Add(time.Duration(seconds)*time.Second)); err != nil {
				t.Fatal(err)
			}
			c := NewGlookoClient()
			res := c.parseAndInsertBolus(db, map[string]interface{}{"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": 7.6}, "deliveredBolus", nil)
			if res.Inserted != (seconds > 900) {
				t.Errorf("inserted = %v at %ds separation, want %v", res.Inserted, seconds, seconds > 900)
			}
			wantCount := 1
			if seconds > 900 {
				wantCount = 2
			}
			assertGlookoRowCount(t, db, "insulin_doses", wantCount)
		})
	}
}

func TestGlookoSyncLeavesExistingShiftedRowsUnchanged(t *testing.T) {
	db := newGlookoTestDB(t)
	manual := mustGlookoTestTime(t, "2026-12-03T16:39:14Z")
	legacy := mustGlookoTestTime(t, "2026-12-03T15:38:20Z")
	if _, err := db.Exec("INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 7.6, 'rapid'), (?, 7.6, 'deliveredBolus')", manual, legacy); err != nil {
		t.Fatal(err)
	}
	c := NewGlookoClient()
	if res := c.parseAndInsertBolus(db, map[string]interface{}{"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": 7.6}, "deliveredBolus", nil); res.Parsed && res.Inserted {
		t.Error("synced bolus duplicated the correct manual row")
	}
	assertGlookoRowCount(t, db, "insulin_doses", 2)
	var gotManual, gotLegacy time.Time
	if err := db.QueryRow("SELECT timestamp FROM insulin_doses WHERE type = 'rapid'").Scan(&gotManual); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT timestamp FROM insulin_doses WHERE type = 'deliveredBolus'").Scan(&gotLegacy); err != nil {
		t.Fatal(err)
	}
	if !gotManual.Equal(manual) || !gotLegacy.Equal(legacy) {
		t.Errorf("existing rows changed: manual=%s legacy=%s", gotManual, gotLegacy)
	}
}

func newGlookoTestDB(t *testing.T) *sql.DB {
	t.Helper()
	// Never resolve the configured database path: all writes stay in memory.
	db := InitDB(":memory:")
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func mustGlookoTestTime(t *testing.T, value string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

func assertGlookoRowCount(t *testing.T, db *sql.DB, table string, want int) {
	t.Helper()
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Errorf("%s count = %d, want %d", table, count, want)
	}
}

func assertGlookoStoredTime(t *testing.T, db *sql.DB, table, field string, value float64, want time.Time) {
	t.Helper()
	var stored time.Time
	var epoch int64
	query := fmt.Sprintf("SELECT timestamp, CAST(strftime('%%s', timestamp) AS INTEGER) FROM %s WHERE %s = ?", table, field)
	if err := db.QueryRow(query, value).Scan(&stored, &epoch); err != nil {
		t.Fatal(err)
	}
	_, offset := stored.Zone()
	if !stored.Equal(want) || offset != 0 || epoch != want.Unix() {
		t.Errorf("%s stored time = %s (epoch %d), want UTC %s (epoch %d)", table, stored.Format(time.RFC3339Nano), epoch, want.Format(time.RFC3339Nano), want.Unix())
	}
}
