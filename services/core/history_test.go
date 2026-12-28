package main

import (
	"database/sql"
	"encoding/json"
	"math"
	"testing"
	"time"
)

func setupForecastBandTestDB(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	configureDB(conn)
	return conn
}

func makeUniformCurve(n int, val float64) []float64 {
	c := make([]float64, n)
	for i := range c {
		c[i] = val
	}
	return c
}

func insertPredictionRow(t *testing.T, conn *sql.DB, createdAt time.Time, curve []float64) {
	t.Helper()
	raw, err := json.Marshal(curve)
	if err != nil {
		t.Fatalf("marshal curve: %v", err)
	}
	if _, err := conn.Exec(
		`INSERT INTO predictions (created_at, curve_json) VALUES (?, ?)`,
		createdAt.UTC(), string(raw),
	); err != nil {
		t.Fatalf("insert prediction at %s: %v", createdAt, err)
	}
}

func almostEq(a, b, tol float64) bool {
	return math.Abs(a-b) <= tol
}

// TestGetHistoricalDataForecastBandExcludesStaleForecasts verifies that
// actionable 30-60m lead forecasts are not dragged by stale 4h-old curves
// or contaminated by the 5m lead nowcast.
func TestGetHistoricalDataForecastBandExcludesStaleForecasts(t *testing.T) {
	conn := setupForecastBandTestDB(t)
	defer conn.Close()
	oldDB := db
	db = conn
	defer func() { db = oldDB }()

	now := time.Now().UTC().Truncate(5 * time.Minute)
	target := now.Add(-1 * time.Hour)

	// 4h-old stale curve predicting 220 mg/dL at target (48 steps ahead).
	insertPredictionRow(t, conn, target.Add(-240*time.Minute), makeUniformCurve(72, 220.0))
	// 5m lead nowcast predicting 95 mg/dL at target.
	insertPredictionRow(t, conn, target.Add(-5*time.Minute), makeUniformCurve(72, 95.0))
	// Actionable 30m, 45m, 60m lead forecasts predicting 118, 120, 122 mg/dL at target.
	insertPredictionRow(t, conn, target.Add(-30*time.Minute), makeUniformCurve(72, 118.0))
	insertPredictionRow(t, conn, target.Add(-45*time.Minute), makeUniformCurve(72, 120.0))
	insertPredictionRow(t, conn, target.Add(-60*time.Minute), makeUniformCurve(72, 122.0))

	data, err := GetHistoricalData(24)
	if err != nil {
		t.Fatalf("GetHistoricalData failed: %v", err)
	}
	startTime, err := time.Parse(time.RFC3339, data.StartTime)
	if err != nil {
		t.Fatalf("parse start_time %q: %v", data.StartTime, err)
	}
	targetIdx := int(math.Round(target.Sub(startTime).Minutes() / 5.0))
	if targetIdx < 0 || targetIdx >= len(data.ForecastBand) {
		t.Fatalf("targetIdx %d out of range [0, %d)", targetIdx, len(data.ForecastBand))
	}

	b := data.ForecastBand[targetIdx]
	if !almostEq(b.Mean, 120.0, 1e-6) || !almostEq(b.Min, 118.0, 1e-6) || !almostEq(b.Max, 122.0, 1e-6) {
		t.Fatalf("forecast_band[%d] = {min:%.2f max:%.2f mean:%.2f}, want {min:118 max:122 mean:120}",
			targetIdx, b.Min, b.Max, b.Mean)
	}
}

// TestGetHistoricalDataForecastBandFallbacksAndInvalidation verifies:
// (1) disruptive meal invalidation triggers Tier 2 (15-90m) post-meal fallback,
// (2) Tier 3 picks the single lead closest to 45m when 15-90m is absent,
// (3) empty buckets return -1 and i==0 anchor points are excluded.
func TestGetHistoricalDataForecastBandFallbacksAndInvalidation(t *testing.T) {
	conn := setupForecastBandTestDB(t)
	defer conn.Close()
	oldDB := db
	db = conn
	defer func() { db = oldDB }()

	startTime := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	numSteps := 288

	// Case 1: Meal at t-20m invalidates pre-meal 30-60m curves; Tier 2 picks valid 15m and 20m post-meal curves.
	tMealTarget := startTime.Add(10 * time.Hour)
	mealTime := tMealTarget.Add(-20 * time.Minute)
	curves := []storedPredictionCurve{
		{CreatedAt: tMealTarget.Add(-45 * time.Minute), Curve: makeUniformCurve(72, 250.0)}, // invalidated by meal
		{CreatedAt: tMealTarget.Add(-30 * time.Minute), Curve: makeUniformCurve(72, 240.0)}, // invalidated by meal
		{CreatedAt: mealTime, Curve: makeUniformCurve(72, 130.0)},                           // valid: created at mealTime (lead 20m)
		{CreatedAt: tMealTarget.Add(-15 * time.Minute), Curve: makeUniformCurve(72, 134.0)}, // valid: lead 15m
	}
	band := buildActionableForecastBand(startTime, numSteps, curves, []time.Time{mealTime})
	idxMeal := int(math.Round(tMealTarget.Sub(startTime).Minutes() / 5.0))
	bm := band[idxMeal]
	if !almostEq(bm.Mean, 132.0, 1e-6) || !almostEq(bm.Min, 130.0, 1e-6) || !almostEq(bm.Max, 134.0, 1e-6) {
		t.Fatalf("Tier 2 post-meal bucket = {min:%.2f max:%.2f mean:%.2f}, want {min:130 max:134 mean:132}",
			bm.Min, bm.Max, bm.Mean)
	}

	// Case 2: Only 120m and 240m leads exist -> Tier 3 picks 120m (dist 75 < 195) and ignores 240m.
	tSparse := startTime.Add(16 * time.Hour)
	sparseCurves := []storedPredictionCurve{
		{CreatedAt: tSparse.Add(-240 * time.Minute), Curve: makeUniformCurve(72, 210.0)},
		{CreatedAt: tSparse.Add(-120 * time.Minute), Curve: makeUniformCurve(72, 145.0)},
	}
	sparseBand := buildActionableForecastBand(startTime, numSteps, sparseCurves, nil)
	idxSparse := int(math.Round(tSparse.Sub(startTime).Minutes() / 5.0))
	bs := sparseBand[idxSparse]
	if !almostEq(bs.Mean, 145.0, 1e-6) || !almostEq(bs.Min, 145.0, 1e-6) || !almostEq(bs.Max, 145.0, 1e-6) {
		t.Fatalf("Tier 3 sparse bucket = {min:%.2f max:%.2f mean:%.2f}, want {min:145 max:145 mean:145}",
			bs.Min, bs.Max, bs.Mean)
	}

	// Case 3: i==0 anchor only is ignored and empty bucket returns -1.
	tAnchorOnly := startTime.Add(20 * time.Hour)
	anchorBand := buildActionableForecastBand(startTime, numSteps, []storedPredictionCurve{
		{CreatedAt: tAnchorOnly, Curve: []float64{111.0}},
	}, nil)
	idxAnchor := int(math.Round(tAnchorOnly.Sub(startTime).Minutes() / 5.0))
	ba := anchorBand[idxAnchor]
	if ba.Min != -1.0 || ba.Max != -1.0 || ba.Mean != -1.0 {
		t.Fatalf("anchor-only bucket = %+v, want {-1 -1 -1}", ba)
	}

	// End-to-end check with GetHistoricalData verifying meal invalidation via DB rows.
	now := time.Now().UTC().Truncate(5 * time.Minute)
	e2eTarget := now.Add(-2 * time.Hour)
	e2eMeal := e2eTarget.Add(-20 * time.Minute)
	if _, err := conn.Exec(`INSERT INTO meals (timestamp, carbs_g, name) VALUES (?, ?, ?)`,
		e2eMeal.Format(time.RFC3339), 40.0, "Test meal"); err != nil {
		t.Fatalf("insert meal: %v", err)
	}
	insertPredictionRow(t, conn, e2eTarget.Add(-45*time.Minute), makeUniformCurve(72, 260.0))
	insertPredictionRow(t, conn, e2eMeal, makeUniformCurve(72, 138.0))
	insertPredictionRow(t, conn, e2eTarget.Add(-15*time.Minute), makeUniformCurve(72, 142.0))

	data, err := GetHistoricalData(24)
	if err != nil {
		t.Fatalf("GetHistoricalData e2e failed: %v", err)
	}
	st, err := time.Parse(time.RFC3339, data.StartTime)
	if err != nil {
		t.Fatalf("parse start_time: %v", err)
	}
	e2eIdx := int(math.Round(e2eTarget.Sub(st).Minutes() / 5.0))
	be := data.ForecastBand[e2eIdx]
	if !almostEq(be.Mean, 140.0, 1e-6) || !almostEq(be.Min, 138.0, 1e-6) || !almostEq(be.Max, 142.0, 1e-6) {
		t.Fatalf("e2e post-meal bucket = {min:%.2f max:%.2f mean:%.2f}, want {min:138 max:142 mean:140}",
			be.Min, be.Max, be.Mean)
	}
}
