package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestGlookoScheduledBasalZeroRateStored verifies that a 0.0 U/hr scheduled
// basal (a real pump suspension) is stored by the Glooko sync, while negative
// (corrupt) rates are still rejected.
func TestGlookoScheduledBasalZeroRateStored(t *testing.T) {
	db := newGlookoTestDB(t)

	payload := `{"series":{
		"scheduledBasal":[
			{"timestamp":"2026-12-03T10:38:20.000Z","rate":1.05},
			{"timestamp":"2026-12-03T12:24:24.000Z","rate":0.0},
			{"timestamp":"2026-12-03T13:24:24.000Z","rate":-0.5}
		]
	}}`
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
		// Positive rate + the 0.0 U/hr suspension are stored; the negative rate is rejected.
		assertGlookoRowCount(t, db, "basal_rates", 2)
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM basal_rates WHERE rate_u_hr = 0.0`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("stored 0.0 U/hr suspension rows = %d, want 1 (suspension must be preserved)", count)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM basal_rates WHERE rate_u_hr < 0`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("stored negative basal rows = %d, want 0 (negative rates must be rejected)", count)
	}

	// Sanity: the suspension timestamp is stored exactly (pump-local 12:24 CST -> 18:24 UTC).
	var epoch int64
	if err := db.QueryRow(`SELECT CAST(strftime('%s', timestamp) AS INTEGER) FROM basal_rates WHERE rate_u_hr = 0.0`).Scan(&epoch); err != nil {
		t.Fatal(err)
	}
	want := mustGlookoTestTime(t, "2026-12-03T18:24:24Z")
	if epoch != want.Unix() {
		t.Errorf("suspension stored epoch %d, want %d (%s)", epoch, want.Unix(), want.Format(time.RFC3339))
	}
}
