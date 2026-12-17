package main

import (
	"math"
	"testing"
	"time"
)

func TestComputeCurrentStateTrendReflectsObservedFallingCGMSlopeAfterMeal(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)
	seedChampionParamsForSyncTest(t)

	fixedNow := time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC)
	origNowUTC := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowUTC = origNowUTC })

	if _, err := db.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`,
		fixedNow.Add(-8*time.Hour).Format("2006-01-02 15:04:05"), 1.05); err != nil {
		t.Fatalf("seed basal: %v", err)
	}

	// Dense falling CGM at -3.0 mg/dL/min over the last 20 minutes (-20, -15, -10, -5, 0 min).
	cgms := []float64{185.0, 170.0, 155.0, 140.0, 125.0}
	for i, bg := range cgms {
		ts := fixedNow.Add(-time.Duration((len(cgms)-1-i)*5) * time.Minute)
		if err := LogBGReading(ts, bg, "cgm", "Dexcom"); err != nil {
			t.Fatalf("LogBGReading %.0f: %v", bg, err)
		}
	}

	// Fast high-carb unbolused meal logged 10 minutes ago so the forward 30m ODE forecast
	// rises strictly above current BG despite the active CGM drop.
	if _, err := db.Exec(
		`INSERT INTO meals (timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index) VALUES (?, 'High Carb Meal', 120, 0, 5, 60, 0, 85)`,
		fixedNow.Add(-10*time.Minute).Format(time.RFC3339),
	); err != nil {
		t.Fatalf("seed meal: %v", err)
	}

	resp, err := ComputeCurrentStateAt(81.87, nil, fixedNow)
	if err != nil {
		t.Fatalf("ComputeCurrentStateAt: %v", err)
	}
	if !resp.CGMActive {
		t.Fatalf("expected CGMActive=true")
	}
	if resp.ObservedSlopeMgDlMin == nil {
		t.Fatalf("expected ObservedSlopeMgDlMin to be populated")
	}
	if math.Abs(*resp.ObservedSlopeMgDlMin-(-3.0)) > 0.2 {
		t.Fatalf("ObservedSlopeMgDlMin = %.3f, want ~ -3.0", *resp.ObservedSlopeMgDlMin)
	}
	if len(resp.Forecast) <= 6 || resp.Forecast[6].Mean <= resp.Forecast[0].Mean {
		t.Fatalf("expected 30m forecast above NOW in post-meal fixture (got forecast[6]=%.1f vs forecast[0]=%.1f)",
			resp.Forecast[6].Mean, resp.Forecast[0].Mean)
	}
	if resp.Trend != "falling_fast" {
		t.Fatalf("Trend = %q, want \"falling_fast\" even when 30m forecast is higher (forecast[6]=%.1f vs forecast[0]=%.1f)",
			resp.Trend, resp.Forecast[6].Mean, resp.Forecast[0].Mean)
	}
}
