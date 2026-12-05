package main

// Track B (backend) — observational heart-rate tests.
//
// These tests verify the strictly-observational HR contract:
//   - Missing/absent HR stays null (never 0, never summed, never interpolated).
//   - Zero-step HR rows survive the /api/history activity query.
//   - Case-study HR aligns stepIndex to the window's explicit UTC chart
//     origin, including negative context indices, preserving nulls.
//
// All tests use in-memory databases; data/betadaemon.db is never touched.

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func setupHeartRateTestDB(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	configureDB(conn)
	return conn
}

func insertActivityRow(t *testing.T, conn *sql.DB, ts time.Time, steps int, hr any) {
	t.Helper()
	if _, err := conn.Exec(
		`INSERT INTO activity_data (timestamp, steps, heart_rate_bpm) VALUES (?, ?, ?)`,
		ts.UTC().Format(time.RFC3339), steps, hr,
	); err != nil {
		t.Fatalf("insert activity_data row at %s: %v", ts, err)
	}
}

// TestHistoryActivityHeartRateSerialization covers B1: the /api/history
// activity query keeps zero-step HR rows, keeps steps-only rows with null HR,
// drops empty placeholder rows, preserves ordering, and stays
// backward-compatible in JSON shape.
func TestHistoryActivityHeartRateSerialization(t *testing.T) {
	conn := setupHeartRateTestDB(t)
	defer conn.Close()
	oldDB := db
	db = conn
	defer func() { db = oldDB }()

	// Same-hour UTC timestamps so the query window (now-24h .. now)
	// deterministically includes them regardless of wall-clock midnight.
	base := time.Now().UTC().Truncate(time.Hour)

	stepsOnly := base.Add(5 * time.Minute)  // steps, no HR -> HR must be null
	zeroStepHR := base.Add(10 * time.Minute) // zero steps but HR present -> must survive
	placeholder := base.Add(15 * time.Minute) // no steps, no HR -> must stay excluded
	both := base.Add(20 * time.Minute)        // steps + HR

	insertActivityRow(t, conn, stepsOnly, 500, nil)
	insertActivityRow(t, conn, zeroStepHR, 0, 72.5)
	insertActivityRow(t, conn, placeholder, 0, nil)
	insertActivityRow(t, conn, both, 120, 88.0)

	data, err := GetHistoricalData(24)
	if err != nil {
		t.Fatalf("GetHistoricalData failed: %v", err)
	}
	if len(data.Activity) != 3 {
		t.Fatalf("expected 3 activity rows (steps-only, zero-step HR, both), got %d: %+v", len(data.Activity), data.Activity)
	}

	byTS := map[string]ActivityEvent{}
	var order []string
	for _, ev := range data.Activity {
		byTS[ev.Timestamp] = ev
		order = append(order, ev.Timestamp)
	}
	for i := 1; i < len(order); i++ {
		if order[i-1] >= order[i] {
			t.Errorf("activity rows not ordered ascending: %v", order)
		}
	}

	ev, ok := byTS[stepsOnly.Format(time.RFC3339)]
	if !ok {
		t.Fatalf("steps-only row missing from activity: %+v", data.Activity)
	}
	if ev.Steps != 500 {
		t.Errorf("steps-only row steps = %d, want 500", ev.Steps)
	}
	if ev.HeartRateBPM != nil {
		t.Errorf("steps-only row heart_rate_bpm = %v, want nil (JSON null, never 0)", *ev.HeartRateBPM)
	}

	ev, ok = byTS[zeroStepHR.Format(time.RFC3339)]
	if !ok {
		t.Fatalf("zero-step HR row was dropped from activity (must survive): %+v", data.Activity)
	}
	if ev.Steps != 0 {
		t.Errorf("zero-step HR row steps = %d, want 0 (steps behavior preserved)", ev.Steps)
	}
	if ev.HeartRateBPM == nil || *ev.HeartRateBPM != 72.5 {
		t.Errorf("zero-step HR row heart_rate_bpm = %v, want 72.5", ev.HeartRateBPM)
	}

	if _, ok := byTS[placeholder.Format(time.RFC3339)]; ok {
		t.Errorf("empty placeholder row (0 steps, NULL HR) must not appear in activity")
	}

	ev, ok = byTS[both.Format(time.RFC3339)]
	if !ok {
		t.Fatalf("steps+HR row missing from activity: %+v", data.Activity)
	}
	if ev.Steps != 120 || ev.HeartRateBPM == nil || *ev.HeartRateBPM != 88.0 {
		t.Errorf("steps+HR row = %+v, want steps=120 hr=88", ev)
	}

	// JSON contract: heart_rate_bpm key always present, null when absent,
	// and existing timestamp/steps keys unchanged.
	raw, err := json.Marshal(data.Activity)
	if err != nil {
		t.Fatalf("marshal activity: %v", err)
	}
	var arr []map[string]any
	if err := json.Unmarshal(raw, &arr); err != nil {
		t.Fatalf("unmarshal activity JSON: %v", err)
	}
	if len(arr) != 3 {
		t.Fatalf("JSON activity array length = %d, want 3", len(arr))
	}
	for _, m := range arr {
		if _, ok := m["timestamp"]; !ok {
			t.Errorf("activity JSON missing backward-compatible key %q: %s", "timestamp", raw)
		}
		if _, ok := m["steps"]; !ok {
			t.Errorf("activity JSON missing backward-compatible key %q: %s", "steps", raw)
		}
		if _, ok := m["heart_rate_bpm"]; !ok {
			t.Errorf("activity JSON missing key %q (must be present, null when absent): %s", "heart_rate_bpm", raw)
		}
	}
	if !strings.Contains(string(raw), `"heart_rate_bpm":null`) {
		t.Errorf("steps-only row must serialize heart_rate_bpm as null, got: %s", raw)
	}
	if !strings.Contains(string(raw), `"heart_rate_bpm":72.5`) {
		t.Errorf("zero-step HR row must serialize heart_rate_bpm as 72.5, got: %s", raw)
	}
}

// TestFetchHeartRateSamplesSharedQuery covers the B5 shared, bounded
// activity_data query: HR rows survive with zero steps, steps-only rows keep
// null HR, empty placeholders are skipped, and the range is respected.
func TestFetchHeartRateSamplesSharedQuery(t *testing.T) {
	conn := setupHeartRateTestDB(t)
	defer conn.Close()
	oldDB := db
	db = conn
	defer func() { db = oldDB }()

	from := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	to := from.Add(2 * time.Hour)

	insertActivityRow(t, conn, from.Add(10*time.Minute), 0, 61.0)  // zero-step HR
	insertActivityRow(t, conn, from.Add(20*time.Minute), 300, nil)  // steps-only
	insertActivityRow(t, conn, from.Add(30*time.Minute), 0, nil)    // placeholder
	insertActivityRow(t, conn, from.Add(40*time.Minute), 250, 95.0) // steps + HR
	insertActivityRow(t, conn, to.Add(10*time.Minute), 100, 70.0)    // after range
	insertActivityRow(t, conn, from.Add(-10*time.Minute), 100, 65.0) // before range

	samples := fetchHeartRateSamples(from, to)
	if len(samples) != 3 {
		t.Fatalf("expected 3 in-range samples, got %d: %+v", len(samples), samples)
	}
	wantIdx0BPM := 61.0
	if samples[0].bpm == nil || *samples[0].bpm != wantIdx0BPM {
		t.Errorf("first sample (zero-step HR row) bpm = %v, want 61.0", samples[0].bpm)
	}
	if samples[1].bpm != nil {
		t.Errorf("steps-only sample bpm = %v, want nil (null preserved, never 0)", samples[1].bpm)
	}
	wantIdx2BPM := 95.0
	if samples[2].bpm == nil || *samples[2].bpm != wantIdx2BPM {
		t.Errorf("third sample bpm = %v, want 95.0", samples[2].bpm)
	}
}

// TestMapHeartRateToWindowAlignment covers the B5 stepIndex mapping: indices
// derive from the explicit chart origin (not the pinned event), context
// samples get negative indices, out-of-window samples are dropped (never
// clamped or projected), and nulls are preserved.
func TestMapHeartRateToWindowAlignment(t *testing.T) {
	origin := time.Date(2026, 11, 29, 15, 0, 0, 0, time.UTC)

	hr := func(v float64) *float64 { return &v }

	samples := []heartRateSample{
		{ts: origin.Add(-35 * time.Minute), bpm: hr(55)}, // -7 -> outside context
		{ts: origin.Add(-30 * time.Minute), bpm: hr(60)},  // -> -6 (first context idx)
		{ts: origin.Add(-12 * time.Minute), bpm: hr(62)},  // -> -2
		{ts: origin.Add(-1 * time.Minute), bpm: hr(63)},   // -> 0 (nearest)
		{ts: origin.Add(2 * time.Minute), bpm: hr(64)},   // -> 0 (nearest)
		{ts: origin.Add(12 * time.Minute), bpm: nil},     // -> 2, null preserved
		{ts: origin.Add(57 * time.Minute), bpm: hr(78)}, // -> 11 (last eval idx)
		{ts: origin.Add(62 * time.Minute), bpm: hr(80)}, // 12 -> beyond window
	}

	mapped := mapHeartRateToWindow(samples, origin, -6, 11)
	want := []struct {
		idx int
		bpm *float64
	}{
		{-6, hr(60)},
		{-2, hr(62)},
		{0, hr(63)},
		{0, hr(64)},
		{2, nil},
		{11, hr(78)},
	}
	if len(mapped) != len(want) {
		t.Fatalf("expected %d mapped samples, got %d: %+v", len(want), len(mapped), mapped)
	}
	for i, w := range want {
		if mapped[i].StepIndex != w.idx {
			t.Errorf("sample %d stepIndex = %d, want %d", i, mapped[i].StepIndex, w.idx)
		}
		if (mapped[i].BPM == nil) != (w.bpm == nil) {
			t.Errorf("sample %d bpm nullness mismatch: got %v, want %v", i, mapped[i].BPM, w.bpm)
		}
		if w.bpm != nil && *mapped[i].BPM != *w.bpm {
			t.Errorf("sample %d bpm = %v, want %v", i, *mapped[i].BPM, *w.bpm)
		}
	}

	// Null bpm must serialize as JSON null, not 0.
	raw, err := json.Marshal(mapped[4])
	if err != nil {
		t.Fatalf("marshal heart rate sample: %v", err)
	}
	if string(raw) != `{"stepIndex":2,"bpm":null}` {
		t.Errorf("null bpm sample JSON = %s, want {\"stepIndex\":2,\"bpm\":null}", raw)
	}

	// Window payload carries the explicit origin plus the heartRate array
	// alongside the existing backward-compatible fields.
	win := CaseStudyWindow{
		MealEvents:  []CaseStudyMealEvent{{StepIndex: 0, CarbsG: 45}},
		ChartOrigin: origin.Format(time.RFC3339),
		HeartRate:   mapped,
	}
	winRaw, err := json.Marshal(win)
	if err != nil {
		t.Fatalf("marshal case study window: %v", err)
	}
	winMap := map[string]any{}
	if err := json.Unmarshal(winRaw, &winMap); err != nil {
		t.Fatalf("unmarshal case study window: %v", err)
	}
	for _, key := range []string{"mealEvents", "chartOrigin", "heartRate"} {
		if _, ok := winMap[key]; !ok {
			t.Errorf("case study window JSON missing key %q: %s", key, winRaw)
		}
	}
}

// TestMapHeartRateToWindowDropsFarSamples verifies samples from other
// windows in the shared cache cannot leak into this window's payload.
func TestMapHeartRateToWindowDropsFarSamples(t *testing.T) {
	origin := time.Date(2026, 11, 29, 15, 0, 0, 0, time.UTC)
	hr := func(v float64) *float64 { return &v }
	// Shared cache spans several windows; only one belongs here.
	samples := []heartRateSample{
		{ts: origin.Add(-8 * time.Hour), bpm: hr(50)},
		{ts: origin.Add(6 * time.Hour), bpm: hr(70)},
		{ts: origin.Add(10 * time.Minute), bpm: hr(75)},
	}
	mapped := mapHeartRateToWindow(samples, origin, -6, 11)
	if len(mapped) != 1 {
		t.Fatalf("expected 1 mapped sample, got %d: %+v", len(mapped), mapped)
	}
	if mapped[0].StepIndex != 2 || *mapped[0].BPM != 75.0 {
		t.Errorf("mapped sample = %+v, want stepIndex=2 bpm=75", mapped[0])
	}
}
