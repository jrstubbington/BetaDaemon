package main

// Collector-side Glooko bolus robustness regressions:
//   - insulinDelivered accepted as float64, json.Number, integer types, or a
//     numeric string; NaN/Inf/non-numeric/<= 0 rejected;
//   - tooltipData children tried first, parent graph point used as fallback
//     ONLY when no child parsed (never double-count deduped children);
//   - inserted counter honors INSERT ... ON CONFLICT DO NOTHING RowsAffected;
//   - aggregate PII-free per-poll diagnostics (counts only);
//   - deduped boluses record an idempotent "observed" marker in
//     sync_stream_state (constant key, no patient data);
//   - root dotenv is loaded before GLOOKO_BASAL_TELEMETRY is read.
//
// Synthetic fixtures, in-memory SQLite, and httptest servers only — no live
// network, no credentials, no production data.

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- units parser -------------------------------------------------------------

func TestParseBolusUnits(t *testing.T) {
	for _, tt := range []struct {
		name  string
		raw   interface{}
		want  float64
		valid bool
	}{
		{"float64", 1.25, 1.25, true},
		{"float64 integer-valued", 3.0, 3.0, true},
		{"json.Number", json.Number("1.25"), 1.25, true},
		{"int", 2, 2, true},
		{"int64", int64(4), 4, true},
		{"int32", int32(5), 5, true},
		{"numeric string", "1.25", 1.25, true},
		{"numeric string with spaces", " 1.25 ", 1.25, true},
		{"string zero", "0", 0, false},
		{"string negative", "-1.25", 0, false},
		{"string NaN", "NaN", 0, false},
		{"string Inf", "Inf", 0, false},
		{"string -Inf", "-Inf", 0, false},
		{"non-numeric string", "1.25U", 0, false},
		{"empty string", "", 0, false},
		{"nil", nil, 0, false},
		{"bool", true, 0, false},
		{"object", map[string]interface{}{"insulinDelivered": 1.0}, 0, false},
		{"float64 zero", 0.0, 0, false},
		{"float64 negative", -0.5, 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseBolusUnits(tt.raw)
			if ok != tt.valid {
				t.Fatalf("parseBolusUnits(%v) valid = %v, want %v", tt.raw, ok, tt.valid)
			}
			if ok && got != tt.want {
				t.Errorf("parseBolusUnits(%v) = %v, want %v", tt.raw, got, tt.want)
			}
		})
	}
}

// --- flat bolus acceptance ------------------------------------------------------

func TestGlookoFlatBolusNumericUnitsInserted(t *testing.T) {
	db := newGlookoTestDB(t)
	c := NewGlookoClient()
	res := c.parseAndInsertBolus(db, map[string]interface{}{
		"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": 1.25,
	}, "deliveredBolus", nil)
	if !res.Parsed || !res.Inserted {
		t.Fatalf("result = %+v, want parsed+inserted", res)
	}
	var units float64
	if err := db.QueryRow("SELECT units FROM insulin_doses").Scan(&units); err != nil {
		t.Fatal(err)
	}
	if units != 1.25 {
		t.Errorf("stored units = %v, want 1.25", units)
	}
}

func TestGlookoFlatBolusStringUnitsInserted(t *testing.T) {
	db := newGlookoTestDB(t)
	c := NewGlookoClient()
	// A JSON string dose previously asserted to 0 and was silently dropped.
	res := c.parseAndInsertBolus(db, map[string]interface{}{
		"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": "1.25",
	}, "deliveredBolus", nil)
	if !res.Parsed || !res.Inserted {
		t.Fatalf("result = %+v, want parsed+inserted (string units must be accepted)", res)
	}
	var units float64
	if err := db.QueryRow("SELECT units FROM insulin_doses").Scan(&units); err != nil {
		t.Fatal(err)
	}
	if units != 1.25 {
		t.Errorf("stored units = %v, want 1.25", units)
	}
}

func TestGlookoFlatBolusJSONNumberUnitsInserted(t *testing.T) {
	db := newGlookoTestDB(t)
	c := NewGlookoClient()
	res := c.parseAndInsertBolus(db, map[string]interface{}{
		"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": json.Number("2.5"),
	}, "deliveredBolus", nil)
	if !res.Parsed || !res.Inserted {
		t.Fatalf("result = %+v, want parsed+inserted (json.Number units must be accepted)", res)
	}
}

// --- invalid entries are counted, not silently lost -----------------------------

func TestGlookoBolusInvalidEntriesCounted(t *testing.T) {
	db := newGlookoTestDB(t)
	c := NewGlookoClient()

	cases := []struct {
		name string
		raw  interface{}
	}{
		{"missing timestamp", map[string]interface{}{"insulinDelivered": 1.0}},
		{"null timestamp", map[string]interface{}{"timestamp": nil, "insulinDelivered": 1.0}},
		{"non-string timestamp", map[string]interface{}{"timestamp": 123, "insulinDelivered": 1.0}},
		{"unparseable timestamp", map[string]interface{}{"timestamp": "not a timestamp", "insulinDelivered": 1.0}},
		{"missing units", map[string]interface{}{"timestamp": "2026-12-03T10:38:20.000Z"}},
		{"null units", map[string]interface{}{"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": nil}},
		{"string non-numeric units", map[string]interface{}{"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": "abc"}},
		{"bool units", map[string]interface{}{"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": true}},
		{"zero units", map[string]interface{}{"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": 0.0}},
		{"negative units", map[string]interface{}{"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": -1.0}},
		{"non-object entry", "not a bolus"},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			diag := bolusDiagnostics{}
			res := c.parseAndInsertBolus(db, tt.raw, "deliveredBolus", &diag)
			if res.Parsed || res.Inserted {
				t.Errorf("result = %+v, want rejected", res)
			}
			if diag.Parsed != 0 || diag.Inserted != 0 {
				t.Errorf("diag parsed=%d inserted=%d, want 0/0", diag.Parsed, diag.Inserted)
			}
			if diag.InvalidTimestamp+diag.InvalidUnits != 1 {
				t.Errorf("diag invalid_timestamp=%d invalid_units=%d, want exactly one invalid counter",
					diag.InvalidTimestamp, diag.InvalidUnits)
			}
		})
	}
	assertGlookoRowCount(t, db, "insulin_doses", 0)
}

func TestGlookoBolusExplicitZeroCancelledRejected(t *testing.T) {
	db := newGlookoTestDB(t)
	c := NewGlookoClient()
	diag := bolusDiagnostics{}
	// A cancelled bolus is reported as an explicit zero delivery: rejected
	// (never stored as insulin) but counted, not silently lost.
	res := c.parseAndInsertBolus(db, map[string]interface{}{
		"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": 0,
	}, "deliveredBolus", &diag)
	if res.Parsed || res.Inserted {
		t.Errorf("result = %+v, want rejected explicit zero", res)
	}
	if diag.InvalidUnits != 1 {
		t.Errorf("diag invalid_units = %d, want 1", diag.InvalidUnits)
	}
	assertGlookoRowCount(t, db, "insulin_doses", 0)
}

// --- tooltip children vs parent fallback ----------------------------------------

func glookoBolusTestServer(t *testing.T, payload string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v3/graph/data" {
			t.Errorf("unexpected graph request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, payload)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestGlookoTooltipChildrenInsertedParentNotDoubleCounted(t *testing.T) {
	db := newGlookoTestDB(t)
	payload := `{"series":{"deliveredBolus":[
		{"timestamp":"2026-12-03T09:00:00.000Z","insulinDelivered":13.3,"tooltipData":[
			{"timestamp":"2026-12-03T10:38:20.000Z","insulinDelivered":7.6},
			{"timestamp":"2026-12-03T12:24:24.000Z","insulinDelivered":5.7}
		]}
	]}}`
	server := glookoBolusTestServer(t, payload)
	c := &GlookoClient{Client: server.Client(), PatientID: "test-patient", APIBase: server.URL, DashboardOrigin: server.URL}

	if err := c.FetchInsulinData(db); err != nil {
		t.Fatal(err)
	}
	// Both children stored; the 13.3U parent aggregate must never become a dose.
	assertGlookoRowCount(t, db, "insulin_doses", 2)
	var parentRows int
	if err := db.QueryRow("SELECT COUNT(*) FROM insulin_doses WHERE units = 13.3").Scan(&parentRows); err != nil {
		t.Fatal(err)
	}
	if parentRows != 0 {
		t.Errorf("parent aggregate rows = %d, want 0 (children must replace the parent)", parentRows)
	}
}

func TestGlookoTooltipAllChildrenInvalidParentFallbackInsertsOnce(t *testing.T) {
	db := newGlookoTestDB(t)
	// Every tooltip child fails the contract; the parent graph point is valid
	// and must be inserted exactly once as the fallback.
	payload := `{"series":{"deliveredBolus":[
		{"timestamp":"2026-12-03T10:38:20.000Z","insulinDelivered":4.2,"tooltipData":[
			{"timestamp":"2026-12-03T10:40:00.000Z","insulinDelivered":"not-a-number"},
			{"insulinDelivered":1.0}
		]}
	]}}`
	server := glookoBolusTestServer(t, payload)
	c := &GlookoClient{Client: server.Client(), PatientID: "test-patient", APIBase: server.URL, DashboardOrigin: server.URL}

	if err := c.FetchInsulinData(db); err != nil {
		t.Fatal(err)
	}
	assertGlookoRowCount(t, db, "insulin_doses", 1)
	var units float64
	if err := db.QueryRow("SELECT units FROM insulin_doses").Scan(&units); err != nil {
		t.Fatal(err)
	}
	if units != 4.2 {
		t.Errorf("fallback stored units = %v, want 4.2 (parent graph point)", units)
	}
}

func TestGlookoTooltipChildrenDedupedNoParentFallback(t *testing.T) {
	db := newGlookoTestDB(t)
	// Both children are valid but deduped against pre-existing rows: they
	// PARSED, so the parent must NOT be used as a fallback (no double count).
	existing := []struct {
		ts    string
		units float64
	}{
		{"2026-12-03T16:38:20Z", 7.6},
		{"2026-12-03T18:24:24Z", 5.7},
	}
	for _, e := range existing {
		if _, err := db.Exec("INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, 'rapid')", mustGlookoTestTime(t, e.ts), e.units); err != nil {
			t.Fatal(err)
		}
	}
	payload := `{"series":{"deliveredBolus":[
		{"timestamp":"2026-12-03T09:00:00.000Z","insulinDelivered":13.3,"tooltipData":[
			{"timestamp":"2026-12-03T10:38:20.000Z","insulinDelivered":7.6},
			{"timestamp":"2026-12-03T12:24:24.000Z","insulinDelivered":5.7}
		]}
	]}}`
	server := glookoBolusTestServer(t, payload)
	c := &GlookoClient{Client: server.Client(), PatientID: "test-patient", APIBase: server.URL, DashboardOrigin: server.URL}

	if err := c.FetchInsulinData(db); err != nil {
		t.Fatal(err)
	}
	// Still exactly the two pre-existing rows: deduped children suppressed,
	// parent not double-counted as a third dose.
	assertGlookoRowCount(t, db, "insulin_doses", 2)
	var parentRows int
	if err := db.QueryRow("SELECT COUNT(*) FROM insulin_doses WHERE units = 13.3").Scan(&parentRows); err != nil {
		t.Fatal(err)
	}
	if parentRows != 0 {
		t.Errorf("parent aggregate rows = %d, want 0 (deduped children must block parent fallback)", parentRows)
	}
}

func TestGlookoTooltipMixedChildrenPartialFallback(t *testing.T) {
	db := newGlookoTestDB(t)
	// One child valid+inserted, one child invalid: a child parsed, so the
	// parent is still not a fallback — only the valid child is stored.
	payload := `{"series":{"deliveredBolus":[
		{"timestamp":"2026-12-03T10:38:20.000Z","insulinDelivered":9.9,"tooltipData":[
			{"timestamp":"2026-12-03T10:40:00.000Z","insulinDelivered":2.0},
			{"timestamp":"2026-12-03T10:45:00.000Z","insulinDelivered":"oops"}
		]}
	]}}`
	server := glookoBolusTestServer(t, payload)
	c := &GlookoClient{Client: server.Client(), PatientID: "test-patient", APIBase: server.URL, DashboardOrigin: server.URL}

	if err := c.FetchInsulinData(db); err != nil {
		t.Fatal(err)
	}
	assertGlookoRowCount(t, db, "insulin_doses", 1)
	var units float64
	if err := db.QueryRow("SELECT units FROM insulin_doses").Scan(&units); err != nil {
		t.Fatal(err)
	}
	if units != 2.0 {
		t.Errorf("stored units = %v, want 2.0 (valid child only)", units)
	}
}

// --- dedupe boundaries -----------------------------------------------------------

func TestGlookoBolusDedupeUnitBoundary(t *testing.T) {
	for _, tt := range []struct {
		name    string
		units   float64
		deduped bool
	}{
		{"delta exactly 0.2 U", 7.4, true},
		{"delta 0.21 U", 7.39, false},
		{"delta 0.21 U upward", 7.81, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := newGlookoTestDB(t)
			want := mustGlookoTestTime(t, "2026-12-03T16:38:20Z")
			if _, err := db.Exec("INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 7.6, 'rapid')", want); err != nil {
				t.Fatal(err)
			}
			c := NewGlookoClient()
			res := c.parseAndInsertBolus(db, map[string]interface{}{
				"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": tt.units,
			}, "deliveredBolus", nil)
			if res.Inserted == tt.deduped {
				t.Errorf("units %v: inserted = %v, want deduped = %v", tt.units, res.Inserted, tt.deduped)
			}
			wantCount := 1
			if !tt.deduped {
				wantCount = 2
			}
			assertGlookoRowCount(t, db, "insulin_doses", wantCount)
		})
	}
}

func TestGlookoBolusDedupeTimeBoundary(t *testing.T) {
	for _, tt := range []struct {
		name    string
		offset  time.Duration
		units   float64
		deduped bool
	}{
		{"delta exactly 300 s, same units", 300 * time.Second, 7.6, true},
		{"delta 301 s, 0.15 U apart (outside 0.05 U clock-skew rule)", 301 * time.Second, 7.45, false},
		{"delta 900 s, identical units vs rapid", 900 * time.Second, 7.6, true},
		{"delta 901 s, identical units vs rapid", 901 * time.Second, 7.6, false},
		{"delta 583 s, 0.05 U apart vs rapid", 583 * time.Second, 7.55, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := newGlookoTestDB(t)
			want := mustGlookoTestTime(t, "2026-12-03T16:38:20Z")
			if _, err := db.Exec("INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 7.6, 'rapid')", want.Add(tt.offset)); err != nil {
				t.Fatal(err)
			}
			c := NewGlookoClient()
			res := c.parseAndInsertBolus(db, map[string]interface{}{
				"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": tt.units,
			}, "deliveredBolus", nil)
			if res.Inserted == tt.deduped {
				t.Errorf("offset %v units %v: inserted = %v, want deduped = %v", tt.offset, tt.units, res.Inserted, tt.deduped)
			}
		})
	}
}

func TestGlookoBolusNearbyDistinctDosesBothStored(t *testing.T) {
	db := newGlookoTestDB(t)
	c := NewGlookoClient()
	// Genuinely distinct doses: within the 300s window but >0.2U apart, and
	// same units but >300s apart — all three must be stored. (Doses at the
	// exact same timestamp+type cannot coexist: UNIQUE(timestamp, type).)
	first := c.parseAndInsertBolus(db, map[string]interface{}{
		"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": 7.6,
	}, "deliveredBolus", nil)
	second := c.parseAndInsertBolus(db, map[string]interface{}{
		"timestamp": "2026-12-03T10:39:20.000Z", "insulinDelivered": 2.0,
	}, "deliveredBolus", nil)
	third := c.parseAndInsertBolus(db, map[string]interface{}{
		"timestamp": "2026-12-03T10:50:20.000Z", "insulinDelivered": 7.6,
	}, "deliveredBolus", nil)
	if !first.Inserted || !second.Inserted || !third.Inserted {
		t.Fatalf("inserted = %v/%v/%v, want all three distinct doses stored", first.Inserted, second.Inserted, third.Inserted)
	}
	assertGlookoRowCount(t, db, "insulin_doses", 3)
}

// --- ON CONFLICT DO NOTHING: RowsAffected semantics ------------------------------

func TestGlookoBolusOnConflictZeroRowsAffectedNotCounted(t *testing.T) {
	db := newGlookoTestDB(t)
	// A pre-existing row with the SAME (timestamp, type) but units >0.2 away
	// passes the ±300s/±0.2U dedupe query, then hits the UNIQUE(timestamp,type)
	// constraint: ON CONFLICT DO NOTHING affects 0 rows and must NOT count as
	// an insert.
	want := mustGlookoTestTime(t, "2026-12-03T16:38:20Z")
	if _, err := db.Exec("INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 10.0, 'manual')", want); err != nil {
		t.Fatal(err)
	}
	c := NewGlookoClient()
	diag := bolusDiagnostics{}
	res := c.parseAndInsertBolus(db, map[string]interface{}{
		"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": 5.0, "isManual": true,
	}, "deliveredBolus", &diag)
	if res.Inserted {
		t.Error("0 affected rows reported as inserted")
	}
	if !res.Parsed {
		t.Error("unique-conflict bolus must still count as parsed (valid payload)")
	}
	if diag.Inserted != 0 {
		t.Errorf("diag inserted = %d, want 0 (conflict is a no-op)", diag.Inserted)
	}
	if diag.Duplicates != 1 {
		t.Errorf("diag duplicates = %d, want 1", diag.Duplicates)
	}
	// The pre-existing row is untouched.
	assertGlookoRowCount(t, db, "insulin_doses", 1)
	var units float64
	if err := db.QueryRow("SELECT units FROM insulin_doses").Scan(&units); err != nil {
		t.Fatal(err)
	}
	if units != 10.0 {
		t.Errorf("existing row units = %v, want 10.0 unchanged", units)
	}
}

// --- observed marker for deduped boluses -----------------------------------------

func TestGlookoDedupedBolusWritesObservedMarker(t *testing.T) {
	db := newGlookoTestDB(t)
	want := mustGlookoTestTime(t, "2026-12-03T16:38:20Z")
	if _, err := db.Exec("INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 7.6, 'rapid')", want); err != nil {
		t.Fatal(err)
	}
	c := NewGlookoClient()
	res := c.parseAndInsertBolus(db, map[string]interface{}{
		"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": 7.6,
	}, "deliveredBolus", nil)
	if res.Inserted {
		t.Fatal("deduped bolus reported as inserted")
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sync_stream_state
		WHERE source='glooko' AND subject_key='legacy-poll' AND device_key='legacy-poll'
		AND stream='deliveredBolus' AND mode='live'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("observed marker rows = %d, want 1", count)
	}
	var lastSuccess int64
	var lastErrCode string
	if err := db.QueryRow(`SELECT last_success_utc_ns, last_error_code FROM sync_stream_state
		WHERE source='glooko' AND stream='deliveredBolus' AND mode='live'`).Scan(&lastSuccess, &lastErrCode); err != nil {
		t.Fatal(err)
	}
	if lastSuccess <= 0 {
		t.Errorf("marker last_success_utc_ns = %d, want > 0", lastSuccess)
	}
	if lastErrCode != "" {
		t.Errorf("marker last_error_code = %q, want empty", lastErrCode)
	}

	// Idempotent: a second dedupe advances the marker, never duplicates it.
	before := lastSuccess
	time.Sleep(2 * time.Millisecond) // ensure a strictly later timestamp is observable
	if res := c.parseAndInsertBolus(db, map[string]interface{}{
		"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": 7.6,
	}, "deliveredBolus", nil); res.Inserted {
		t.Fatal("second deduped bolus reported as inserted")
	}
	if err := db.QueryRow(`SELECT COUNT(*), MAX(last_success_utc_ns) FROM sync_stream_state
		WHERE source='glooko' AND stream='deliveredBolus' AND mode='live'`).Scan(&count, &lastSuccess); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("observed marker rows after second dedupe = %d, want 1 (idempotent upsert)", count)
	}
	if lastSuccess < before {
		t.Errorf("marker last_success went backwards: %d < %d", lastSuccess, before)
	}
}

func TestGlookoInsertedBolusWritesNoObservedMarker(t *testing.T) {
	db := newGlookoTestDB(t)
	c := NewGlookoClient()
	res := c.parseAndInsertBolus(db, map[string]interface{}{
		"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": 1.0,
	}, "deliveredBolus", nil)
	if !res.Inserted {
		t.Fatal("fresh bolus not inserted")
	}
	// The marker is only for dedupe-suppressed observations: a plain insert
	// is already visible in insulin_doses and must not write it.
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sync_stream_state
		WHERE source='glooko' AND stream='deliveredBolus'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("observed marker rows = %d, want 0 for a plain insert", count)
	}
}

// --- aggregate per-poll diagnostics (counts only, no PII) -------------------------

func TestGlookoFetchBolusDiagnosticsSummary(t *testing.T) {
	db := newGlookoTestDB(t)
	payload := `{"series":{"deliveredBolus":[
		{"timestamp":"2026-12-03T10:38:20.000Z","insulinDelivered":2.5},
		{"timestamp":"2026-12-03T11:00:00.000Z","insulinDelivered":"not-a-number"},
		{"timestamp":"2026-12-03T12:00:00.000Z","insulinDelivered":1.0,"tooltipData":[
			{"timestamp":"2026-12-03T12:05:00.000Z","insulinDelivered":3.3},
			{"timestamp":"garbage","insulinDelivered":4.4}
		]}
	]}}`
	server := glookoBolusTestServer(t, payload)
	c := &GlookoClient{Client: server.Client(), PatientID: "test-patient", APIBase: server.URL, DashboardOrigin: server.URL}

	var buf bytes.Buffer
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetFlags(log.LstdFlags) })

	if err := c.FetchInsulinData(db); err != nil {
		t.Fatal(err)
	}

	var summary string
	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.Contains(line, "[Glooko] bolus diagnostics:") {
			if summary != "" {
				t.Fatal("more than one diagnostics summary line per poll")
			}
			summary = line
		}
	}
	if summary == "" {
		t.Fatal("no diagnostics summary line logged")
	}

	var seriesPresent, pointsSeen, tooltipChildren, parsed, invalidTS, invalidUnits, duplicates, inserted, dbErrors int
	n, err := fmt.Sscanf(summary,
		"[Glooko] bolus diagnostics: series_present=%d points_seen=%d tooltip_children=%d parsed=%d invalid_timestamp=%d invalid_units=%d duplicates=%d inserted=%d db_errors=%d",
		&seriesPresent, &pointsSeen, &tooltipChildren, &parsed, &invalidTS, &invalidUnits, &duplicates, &inserted, &dbErrors)
	if err != nil || n != 9 {
		t.Fatalf("could not parse diagnostics summary %q: n=%d err=%v", summary, n, err)
	}
	want := struct {
		seriesPresent, pointsSeen, tooltipChildren, parsed, invalidTS, invalidUnits, duplicates, inserted, dbErrors int
	}{1, 3, 2, 2, 1, 1, 0, 2, 0}
	if seriesPresent != want.seriesPresent || pointsSeen != want.pointsSeen || tooltipChildren != want.tooltipChildren ||
		parsed != want.parsed || invalidTS != want.invalidTS || invalidUnits != want.invalidUnits ||
		duplicates != want.duplicates || inserted != want.inserted || dbErrors != want.dbErrors {
		t.Errorf("diagnostics = series_present=%d points_seen=%d tooltip_children=%d parsed=%d invalid_timestamp=%d invalid_units=%d duplicates=%d inserted=%d db_errors=%d, want %+v",
			seriesPresent, pointsSeen, tooltipChildren, parsed, invalidTS, invalidUnits, duplicates, inserted, dbErrors, want)
	}
	// The summary must stay counts-only: no timestamps, units, or raw payload
	// fragments may leak into it.
	for _, forbidden := range []string{"2026-12-03", "2.5", "3.3", "not-a-number", "garbage", "test-patient"} {
		if strings.Contains(summary, forbidden) {
			t.Errorf("diagnostics summary leaks payload data %q: %s", forbidden, summary)
		}
	}
	// And the two valid doses were stored.
	assertGlookoRowCount(t, db, "insulin_doses", 2)
}

// --- dotenv load order -----------------------------------------------------------

func TestGlookoDotenvLoadedBeforeTelemetryFlagRead(t *testing.T) {
	writeTempEnv := func(t *testing.T, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), ".env")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("flag set only via dotenv is honored", func(t *testing.T) {
		// Remove the flag from the real environment so the synthetic dotenv
		// file is its ONLY possible source (restored on cleanup).
		orig, had := "", false
		if v, ok := os.LookupEnv("GLOOKO_BASAL_TELEMETRY"); ok {
			orig, had = v, true
			if err := os.Unsetenv("GLOOKO_BASAL_TELEMETRY"); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() {
			if had {
				if err := os.Setenv("GLOOKO_BASAL_TELEMETRY", orig); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Unsetenv("GLOOKO_BASAL_TELEMETRY"); err != nil {
				t.Fatal(err)
			}
		})

		if basalTelemetryEnabled() {
			t.Fatal("flag enabled before dotenv load with no environment source")
		}
		path := writeTempEnv(t, "GLOOKO_BASAL_TELEMETRY=1\n")
		loadDotenvFrom(path)
		if !basalTelemetryEnabled() {
			t.Error("GLOOKO_BASAL_TELEMETRY set only via dotenv was not honored after loadDotenvFrom")
		}
	})

	t.Run("real environment wins over dotenv", func(t *testing.T) {
		t.Setenv("GLOOKO_BASAL_TELEMETRY", "0")
		path := writeTempEnv(t, "GLOOKO_BASAL_TELEMETRY=1\n")
		loadDotenvFrom(path)
		if basalTelemetryEnabled() {
			t.Error("dotenv overrode an explicitly set environment variable")
		}
	})

	t.Run("missing dotenv file is a harmless no-op", func(t *testing.T) {
		loadDotenvFrom(filepath.Join(t.TempDir(), "does-not-exist.env"))
	})
}

// --- DB errors propagate into the diagnostics counter ------------------------------

func TestGlookoBolusDBErrorsCounted(t *testing.T) {
	// A closed database makes both the dedupe query and the insert fail:
	// the errors must surface in db_errors, never silently swallowed.
	db := newGlookoTestDB(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	c := NewGlookoClient()
	diag := bolusDiagnostics{}
	res := c.parseAndInsertBolus(db, map[string]interface{}{
		"timestamp": "2026-12-03T10:38:20.000Z", "insulinDelivered": 1.0,
	}, "deliveredBolus", &diag)
	if res.Inserted {
		t.Error("insert reported against a closed database")
	}
	if !res.Parsed {
		t.Error("valid payload must still count as parsed")
	}
	if diag.DBErrors == 0 {
		t.Error("database failure not counted in db_errors")
	}
	if diag.Inserted != 0 {
		t.Errorf("diag inserted = %d, want 0", diag.Inserted)
	}
}

func TestGlookoSplitExtendedBolusSuppression(t *testing.T) {
	newExtDB := func(t *testing.T) *sql.DB {
		t.Helper()
		db := newGlookoTestDB(t)
		for _, stmt := range []string{
			`ALTER TABLE insulin_doses ADD COLUMN duration_min INTEGER DEFAULT 0`,
			`ALTER TABLE insulin_doses ADD COLUMN decision_id INTEGER`,
		} {
			_, _ = db.Exec(stmt)
		}
		return db
	}

	t.Run("dec20_pattern_suppresses_both_split_manual_rows", func(t *testing.T) {
		db := newExtDB(t)
		// 2026-12-20 20:00:55Z = 14:00:55 CST
		if _, err := db.Exec(
			`INSERT INTO insulin_doses (timestamp, units, type, duration_min, delivery_mode, decision_id) VALUES
			 ('2026-12-20 20:00:55+00:00', 4.25, 'extended', 120, 'patch_pump', 164),
			 ('2026-12-20 20:14:57+00:00', 2.70, 'rapid', 0, 'patch_pump', 165)`,
		); err != nil {
			t.Fatal(err)
		}
		c := NewGlookoClient()
		diag := bolusDiagnostics{}
		// 0.35U manual @ 14:02:04 CST (20:02:04Z)
		r1 := c.parseAndInsertBolus(db, map[string]interface{}{
			"timestamp": "2026-12-20T14:02:04.000Z", "insulinDelivered": 0.35, "isManual": true,
		}, "deliveredBolus", &diag)
		// 3.20U manual @ 14:14:54 CST (20:14:54Z)
		r2 := c.parseAndInsertBolus(db, map[string]interface{}{
			"timestamp": "2026-12-20T14:14:54.000Z", "insulinDelivered": 3.20, "isManual": true,
		}, "deliveredBolus", &diag)
		if r1.Inserted || r2.Inserted {
			t.Fatalf("expected both Dec 20 split manual rows suppressed, got r1=%+v r2=%+v", r1, r2)
		}
		assertGlookoRowCount(t, db, "insulin_doses", 2)
		if diag.Duplicates != 2 {
			t.Fatalf("diag.Duplicates = %d, want 2", diag.Duplicates)
		}
	})

	t.Run("dec22_pattern_suppresses_both_split_manual_rows", func(t *testing.T) {
		db := newExtDB(t)
		// 2026-12-23 01:45:13Z = 2026-12-22 19:45:13 CST
		if _, err := db.Exec(
			`INSERT INTO insulin_doses (timestamp, units, type, duration_min, delivery_mode, decision_id) VALUES
			 ('2026-12-23 01:45:13+00:00', 4.40, 'extended', 150, 'patch_pump', 174)`,
		); err != nil {
			t.Fatal(err)
		}
		c := NewGlookoClient()
		diag := bolusDiagnostics{}
		r1 := c.parseAndInsertBolus(db, map[string]interface{}{
			"timestamp": "2026-12-22T19:45:59.000Z", "insulinDelivered": 2.45, "isManual": true,
		}, "deliveredBolus", &diag)
		r2 := c.parseAndInsertBolus(db, map[string]interface{}{
			"timestamp": "2026-12-22T21:17:08.000Z", "insulinDelivered": 2.00, "isManual": true,
		}, "deliveredBolus", &diag)
		if r1.Inserted || r2.Inserted {
			t.Fatalf("expected both Dec 22 split manual rows suppressed, got r1=%+v r2=%+v", r1, r2)
		}
		assertGlookoRowCount(t, db, "insulin_doses", 1)
	})

	t.Run("large_correction_and_over_budget_manual_preserved", func(t *testing.T) {
		db := newExtDB(t)
		if _, err := db.Exec(
			`INSERT INTO insulin_doses (timestamp, units, type, duration_min, delivery_mode, decision_id) VALUES
			 ('2026-12-20 20:00:55+00:00', 4.25, 'extended', 120, 'patch_pump', 164),
			 ('2026-12-20 20:02:04+00:00', 0.35, 'manual', 0, '', NULL),
			 ('2026-12-20 20:14:54+00:00', 3.20, 'manual', 0, '', NULL)`,
		); err != nil {
			t.Fatal(err)
		}
		c := NewGlookoClient()
		// 5.00U > 4.25 + 0.15 => preserved
		rLarge := c.parseAndInsertBolus(db, map[string]interface{}{
			"timestamp": "2026-12-20T14:40:00.000Z", "insulinDelivered": 5.00, "isManual": true,
		}, "deliveredBolus", nil)
		// 2.50U <= 4.40, but 3.55 + 2.50 = 6.05 > 4.45 => preserved
		rOver := c.parseAndInsertBolus(db, map[string]interface{}{
			"timestamp": "2026-12-20T15:05:00.000Z", "insulinDelivered": 2.50, "isManual": true,
		}, "deliveredBolus", nil)
		if !rLarge.Inserted || !rOver.Inserted {
			t.Fatalf("expected non-duplicate corrections preserved, got rLarge=%+v rOver=%+v", rLarge, rOver)
		}
		assertGlookoRowCount(t, db, "insulin_doses", 5)
	})
}
