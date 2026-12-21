package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestParseGlookoBasalBarIntervalsCSTAndCDT(t *testing.T) {
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}

	// Winter (CST = UTC-6): 2026-12-20 18:00:00 naive -> 2026-12-21 00:00:00 UTC
	t1 := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC).Unix()
	t2 := time.Date(2026, 12, 20, 19, 30, 0, 0, time.UTC).Unix()
	// Second interval separated by null
	t3 := time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC).Unix()
	t4 := time.Date(2026, 12, 20, 21, 0, 0, 0, time.UTC).Unix()

	pts := []interface{}{
		map[string]interface{}{"x": float64(t1), "y": float64(0)},
		map[string]interface{}{"x": float64(t1), "y": float64(1)},
		map[string]interface{}{"x": float64(t2), "y": float64(1)},
		map[string]interface{}{"x": float64(t2), "y": float64(0)},
		map[string]interface{}{"x": float64(t2), "y": nil},
		map[string]interface{}{"x": float64(t3), "y": float64(0)},
		map[string]interface{}{"x": float64(t3), "y": float64(1)},
		map[string]interface{}{"x": float64(t4), "y": float64(1)},
		map[string]interface{}{"x": float64(t4), "y": nil},
	}

	got := parseGlookoBasalBarIntervals(pts, "automated_max", loc)
	if len(got) != 2 {
		t.Fatalf("got %d intervals, want 2: %+v", len(got), got)
	}
	wantStart0 := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	wantEnd0 := time.Date(2026, 12, 21, 1, 30, 0, 0, time.UTC)
	if !got[0].StartUTC.Equal(wantStart0) || !got[0].EndUTC.Equal(wantEnd0) || got[0].State != "automated_max" {
		t.Errorf("interval[0] = %+v, want [%s, %s) automated_max", got[0], wantStart0, wantEnd0)
	}
	wantStart1 := time.Date(2026, 12, 21, 2, 0, 0, 0, time.UTC)
	wantEnd1 := time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC)
	if !got[1].StartUTC.Equal(wantStart1) || !got[1].EndUTC.Equal(wantEnd1) {
		t.Errorf("interval[1] = %+v, want [%s, %s)", got[1], wantStart1, wantEnd1)
	}

	// Summer (CDT = UTC-5): 2026-07-10 12:00:00 naive -> 2026-07-10 17:00:00 UTC
	s1 := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC).Unix()
	s2 := time.Date(2026, 7, 10, 12, 30, 0, 0, time.UTC).Unix()
	summerGot := parseGlookoBasalBarIntervals([]interface{}{
		map[string]interface{}{"x": float64(s1), "y": float64(0)},
		map[string]interface{}{"x": float64(s1), "y": float64(1)},
		map[string]interface{}{"x": float64(s2), "y": float64(1)},
		map[string]interface{}{"x": float64(s2), "y": float64(0)},
	}, "automated_suspend", loc)
	if len(summerGot) != 1 || !summerGot[0].StartUTC.Equal(time.Date(2026, 7, 10, 17, 0, 0, 0, time.UTC)) {
		t.Fatalf("CDT conversion failed: %+v", summerGot)
	}
}

func TestFetchOP5AutoBasalDataEndToEnd(t *testing.T) {
	tmpDB := filepath.Join(t.TempDir(), "test.db")
	origDB := db
	conn := InitDB(tmpDB)
	defer func() {
		_ = conn.Close()
		db = origDB
	}()

	t1 := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC).Unix()
	t2 := time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC).Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/graph/data":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"series": map[string]interface{}{
					"basalBarAutomatedMax": []interface{}{
						map[string]interface{}{"x": float64(t1), "y": 0},
						map[string]interface{}{"x": float64(t1), "y": 1},
						map[string]interface{}{"x": float64(t2), "y": 1},
						map[string]interface{}{"x": float64(t2), "y": 0},
					},
					"basalBarAutomated":        []interface{}{},
					"basalBarAutomatedSuspend": []interface{}{},
				},
			})
		case "/api/v3/graph/statistics/overall":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"basalUnitsPerDay":               35.5,
				"bolusUnitsPerDay":               28.2,
				"totalPumpInsulinPerDay":         63.7,
				"op5PumpModeAutomaticPercentage": 63,
				"op5PumpModeManualPercentage":    37,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewGlookoClient()
	c.PatientID = "test-patient"
	c.APIBase = srv.URL
	c.DashboardOrigin = srv.URL

	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	if err := c.FetchOP5AutoBasalData(conn, start, end); err != nil {
		t.Fatalf("FetchOP5AutoBasalData: %v", err)
	}
	// Idempotent re-run
	if err := c.FetchOP5AutoBasalData(conn, start, end); err != nil {
		t.Fatalf("FetchOP5AutoBasalData second run: %v", err)
	}

	var stateCount int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM op5_basal_states`).Scan(&stateCount); err != nil {
		t.Fatal(err)
	}
	if stateCount != 1 {
		t.Fatalf("op5_basal_states count = %d, want 1", stateCount)
	}
	var basal, bolus, total, autoPct, manPct float64
	err := conn.QueryRow(`SELECT basal_units, bolus_units, total_units, auto_mode_pct, manual_mode_pct FROM glooko_daily_insulin WHERE day_date = '2026-12-20'`).
		Scan(&basal, &bolus, &total, &autoPct, &manPct)
	if err != nil {
		if err == sql.ErrNoRows {
			t.Fatalf("expected glooko_daily_insulin row for 2026-12-20")
		}
		t.Fatal(err)
	}
	if basal != 35.5 || bolus != 28.2 || total != 63.7 || autoPct != 63 || manPct != 37 {
		t.Fatalf("unexpected daily row: basal=%.1f bolus=%.1f total=%.1f auto=%.0f man=%.0f", basal, bolus, total, autoPct, manPct)
	}
}
