package main

import (
	"math"
	"testing"
	"time"
)

func TestFetchHistoryIntervalsAndSpreadPropagateMatrixViscosity(t *testing.T) {
	setupTestDB(t)

	t0 := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	// Meal 1: populated low viscosity (0.20), 60g carbs
	if _, err := db.Exec(`INSERT INTO meals (timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index, viscosity, matrix_source)
		VALUES (?, 'Doritos', 60.0, 25.0, 7.0, 2.0, 3.0, 55, 0.20, 'llm_off')`,
		t0.Add(2*time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatalf("insert meal 1: %v", err)
	}
	// Meal 2: unset matrix_source (dilutes bucket viscosity toward NeutralSolidViscosity=0.55
	// rather than being dropped and letting a tagged companion dictate the whole bucket)
	if _, err := db.Exec(`INSERT INTO meals (timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index, viscosity, matrix_source)
		VALUES (?, 'Legacy', 40.0, 10.0, 5.0, 0.0, 0.0, 55, 0.0, '')`,
		t0.Add(3*time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatalf("insert meal 2: %v", err)
	}
	// Meal 3: later bucket, populated high viscosity (0.60)
	if _, err := db.Exec(`INSERT INTO meals (timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index, viscosity, matrix_source)
		VALUES (?, 'Truffles', 15.0, 18.0, 2.0, 15.0, 0.0, 55, 0.60, 'llm_name_only')`,
		t0.Add(30*time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatalf("insert meal 3: %v", err)
	}

	raw := FetchHistoryIntervals(t0, 12)
	if len(raw) != 12 {
		t.Fatalf("expected 12 buckets, got %d", len(raw))
	}
	// (60*0.20 + 40*0.55) / 100 = 0.34
	const wantBucket0Visc = (60.0*0.20 + 40.0*0.55) / 100.0
	if math.Abs(raw[0].MealViscosity-wantBucket0Visc) > 1e-6 || raw[0].MealMatrixSource != "llm_off" {
		t.Fatalf("bucket 0 matrix mismatch: visc=%.4f src=%q (want %.4f)", raw[0].MealViscosity, raw[0].MealMatrixSource, wantBucket0Visc)
	}
	if math.Abs(raw[6].MealViscosity-0.60) > 1e-6 || raw[6].MealMatrixSource != "llm_name_only" {
		t.Fatalf("bucket 6 matrix mismatch: visc=%.4f src=%q", raw[6].MealViscosity, raw[6].MealMatrixSource)
	}

	spread := spreadMealMacros(raw)
	if math.Abs(spread[0].MealViscosity-wantBucket0Visc) > 1e-6 || spread[0].MealMatrixSource != "llm_off" {
		t.Fatalf("spread bucket 0 matrix mismatch: visc=%.4f src=%q", spread[0].MealViscosity, spread[0].MealMatrixSource)
	}
	if spread[1].CarbsG > 0 && (math.Abs(spread[1].MealViscosity-wantBucket0Visc) > 1e-6 || spread[1].MealMatrixSource == "") {
		t.Fatalf("spread bucket 1 should carry meal viscosity: carbs=%.1f visc=%.4f src=%q", spread[1].CarbsG, spread[1].MealViscosity, spread[1].MealMatrixSource)
	}
	if spread[11].CarbsG == 0 && (spread[11].MealViscosity != 0 || spread[11].MealMatrixSource != "") {
		t.Fatalf("empty spread bucket 11 should have zero matrix state: visc=%.4f src=%q", spread[11].MealViscosity, spread[11].MealMatrixSource)
	}
}
