package main

import (
	"math"
	"testing"
)

// ===========================================================================
// R-EGA Zone Tests
// ===========================================================================

func TestRateZone_Accurate(t *testing.T) {
	// Rates within ±1 mg/dL/min should be Zone AR
	cases := []struct {
		ratePred, rateActual float64
	}{
		{0.0, 0.0},     // both flat
		{0.5, 0.5},     // matching rise
		{-0.5, -0.5},   // matching fall
		{1.0, 0.0},     // within 1.0
		{-0.5, 0.5},    // within 1.0
		{2.0, 1.5},     // within 1.0
	}
	for _, c := range cases {
		zone := RateZone(c.ratePred, c.rateActual)
		if zone != "AR" {
			t.Errorf("RateZone(%.1f, %.1f) = %s, want AR", c.ratePred, c.rateActual, zone)
		}
	}
}

func TestRateZone_Benign(t *testing.T) {
	// Same direction, difference 1–2 mg/dL/min
	zone := RateZone(3.0, 1.5)
	if zone != "BR" {
		t.Errorf("RateZone(3.0, 1.5) = %s, want BR", zone)
	}
	zone = RateZone(-3.0, -1.5)
	if zone != "BR" {
		t.Errorf("RateZone(-3.0, -1.5) = %s, want BR", zone)
	}
}

func TestRateZone_Overcorrection(t *testing.T) {
	// Predicted significant change, actual is flat
	zone := RateZone(2.5, 0.0)
	if zone != "CR" {
		t.Errorf("RateZone(2.5, 0.0) = %s, want CR", zone)
	}
	zone = RateZone(-2.5, 0.0)
	if zone != "CR" {
		t.Errorf("RateZone(-2.5, 0.0) = %s, want CR", zone)
	}
}

func TestRateZone_FailureToDetect(t *testing.T) {
	// Actual is changing fast, predicted is flat
	zone := RateZone(0.0, 3.0)
	if zone != "DR" {
		t.Errorf("RateZone(0.0, 3.0) = %s, want DR", zone)
	}
	zone = RateZone(0.5, -2.0)
	if zone != "DR" {
		t.Errorf("RateZone(0.5, -2.0) = %s, want DR", zone)
	}
}

func TestRateZone_Erroneous(t *testing.T) {
	// Opposite directions with significant magnitude
	zone := RateZone(2.0, -2.0)
	if zone != "ER" {
		t.Errorf("RateZone(2.0, -2.0) = %s, want ER", zone)
	}
	zone = RateZone(-3.0, 2.0)
	if zone != "ER" {
		t.Errorf("RateZone(-3.0, 2.0) = %s, want ER", zone)
	}
}

// ===========================================================================
// CG-EGA Combined Classification Tests
// ===========================================================================

func TestClassifyCGEGA_HypoPointAccurate(t *testing.T) {
	// In hypo, point accuracy alone is sufficient for "Accurate"
	result := classifyCGEGA("A", "DR", RegionHypo)
	if result != CGEGAAccurate {
		t.Errorf("Hypo with P-EGA=A, R-EGA=DR should be Accurate, got %d", result)
	}
	result = classifyCGEGA("B", "ER", RegionHypo)
	if result != CGEGAAccurate {
		t.Errorf("Hypo with P-EGA=B, R-EGA=ER should be Accurate, got %d", result)
	}
}

func TestClassifyCGEGA_HypoPointInaccurate(t *testing.T) {
	// In hypo, bad point but good rate = benign
	result := classifyCGEGA("C", "AR", RegionHypo)
	if result != CGEGABenignError {
		t.Errorf("Hypo with P-EGA=C, R-EGA=AR should be Benign, got %d", result)
	}
	// Bad point AND bad rate = significant
	result = classifyCGEGA("D", "DR", RegionHypo)
	if result != CGEGASignificantError {
		t.Errorf("Hypo with P-EGA=D, R-EGA=DR should be Significant, got %d", result)
	}
}

func TestClassifyCGEGA_EuBothAccurate(t *testing.T) {
	// In euglycemia, both must be accurate
	result := classifyCGEGA("A", "AR", RegionEu)
	if result != CGEGAAccurate {
		t.Errorf("Eu with P-EGA=A, R-EGA=AR should be Accurate, got %d", result)
	}
}

func TestClassifyCGEGA_EuPointOnlyAccurate(t *testing.T) {
	// Good point but bad rate in eu = benign
	result := classifyCGEGA("A", "DR", RegionEu)
	if result != CGEGABenignError {
		t.Errorf("Eu with P-EGA=A, R-EGA=DR should be Benign, got %d", result)
	}
}

func TestClassifyCGEGA_EuPointBad(t *testing.T) {
	// Bad point in eu = significant regardless of rate
	result := classifyCGEGA("C", "AR", RegionEu)
	if result != CGEGASignificantError {
		t.Errorf("Eu with P-EGA=C, R-EGA=AR should be Significant, got %d", result)
	}
}

// ===========================================================================
// Full CG-EGA Integration Tests
// ===========================================================================

func TestCGEGA_PerfectPrediction(t *testing.T) {
	// Identical series — should score 100% across the board
	actuals := []float64{120, 130, 140, 150, 160, 170, 180, 190, 200}
	preds := make([]float64, len(actuals))
	copy(preds, actuals)

	scores := CGEGA(preds, actuals, 5.0)

	if scores.OverallAccurate < 99.9 {
		t.Errorf("Perfect prediction should have ~100%% accuracy, got %.1f%%", scores.OverallAccurate)
	}
	if scores.OverallBenign < 99.9 {
		t.Errorf("Perfect prediction should have ~100%% benign, got %.1f%%", scores.OverallBenign)
	}
}

func TestCGEGA_FlatPredictionRisingActual(t *testing.T) {
	// Model predicts flat 150, actual is rising steadily
	// This should have bad R-EGA (failure to detect) in euglycemia
	actuals := []float64{100, 110, 120, 130, 140, 150, 160, 170, 180}
	preds := []float64{150, 150, 150, 150, 150, 150, 150, 150, 150}

	scores := CGEGA(preds, actuals, 5.0)

	// Should have lots of Zone DR (failure to detect the rise)
	if scores.RateZoneD == 0 {
		t.Error("Flat prediction against rising actual should produce DR zones")
	}
	// Overall accuracy should be low (rate errors + point errors)
	if scores.OverallAccurate > 50.0 {
		t.Errorf("Flat vs rising should have low accuracy, got %.1f%%", scores.OverallAccurate)
	}
}

func TestCGEGA_HypoRegionCounting(t *testing.T) {
	// Test with hypo readings to verify region stratification
	actuals := []float64{60, 55, 50, 45, 50, 55, 60, 65, 70}
	preds := []float64{60, 55, 50, 45, 50, 55, 60, 65, 70}

	scores := CGEGA(preds, actuals, 5.0)

	if scores.HypoTotal == 0 {
		t.Error("Should have hypo points when actuals are below 70")
	}
	if scores.HypoAccurate < 99.9 {
		t.Errorf("Perfect hypo predictions should be accurate, got %.1f%%", scores.HypoAccurate)
	}
}

func TestCGEGA_TooFewPoints(t *testing.T) {
	// Need at least 2 points for rate computation
	scores := CGEGA([]float64{100}, []float64{100}, 5.0)
	if scores.OverallAccurate != 0 {
		t.Error("Should return zero scores for < 2 points")
	}
}

func TestCGEGA_OppositeDirection(t *testing.T) {
	// Model predicts rise, actual is falling — worst case for R-EGA
	actuals := []float64{200, 190, 180, 170, 160, 150}
	preds := []float64{150, 160, 170, 180, 190, 200}

	scores := CGEGA(preds, actuals, 5.0)

	// Should have ER zones (opposite direction)
	if scores.RateZoneE == 0 {
		t.Error("Opposite direction trends should produce ER zones")
	}
	// Should have low overall accuracy
	if scores.OverallAccurate > 30.0 {
		t.Errorf("Opposite trends should have very low accuracy, got %.1f%%", scores.OverallAccurate)
	}
}

func TestCGEGA_MixedRegions(t *testing.T) {
	// Cover all three glycemic regions
	actuals := []float64{50, 60, 100, 120, 150, 180, 200, 250, 300}
	preds := []float64{50, 60, 100, 120, 150, 180, 200, 250, 300}

	scores := CGEGA(preds, actuals, 5.0)

	if scores.HypoTotal == 0 {
		t.Error("Should have hypo points")
	}
	if scores.EuTotal == 0 {
		t.Error("Should have eu points")
	}
	if scores.HyperTotal == 0 {
		t.Error("Should have hyper points")
	}
	// All perfect, so should be near 100%
	if scores.OverallAccurate < 99.0 {
		t.Errorf("Perfect prediction should be ~100%% accurate, got %.1f%%", scores.OverallAccurate)
	}
}

// Silence unused import warning for math
var _ = math.Abs
