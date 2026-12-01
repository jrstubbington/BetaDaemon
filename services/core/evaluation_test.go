package main

import (
	"math"
	"testing"
)

// TestSparseFingerstickScoring verifies that sparse fingerstick observations
// (e.g., 3 readings across 6 hours / 72 five-minute steps) score models strictly
// at the observed timestamps with zero penalty from unmeasured (0 mg/dL) slots.
func TestSparseFingerstickScoring(t *testing.T) {
	const steps = 72 // 6 hours at 5-minute intervals

	actuals := make([]float64, steps)
	// Three sparse fingerstick checks across 6 hours: T+60m, T+180m, T+300m
	obsIndices := []int{12, 36, 60}
	obsValues := []float64{120.0, 165.0, 115.0}
	for k, idx := range obsIndices {
		actuals[idx] = obsValues[k]
	}

	// Realistic prediction curve smoothly passing through/near those 3 readings
	realisticPred := make([]float64, steps)
	// Near-zero prediction curve (which previously "won" when missing slots were treated as 0 mg/dL)
	nearZeroPred := make([]float64, steps)
	for i := 0; i < steps; i++ {
		if i < 36 {
			frac := float64(i-12) / 24.0
			realisticPred[i] = 120.0 + frac*45.0
		} else {
			frac := float64(i-36) / 24.0
			realisticPred[i] = 165.0 - frac*50.0
		}
		nearZeroPred[i] = 5.0
	}

	// Verify observed count and nullable serialization helper
	if got := countObservedActuals(actuals); got != 3 {
		t.Fatalf("expected 3 observed actuals, got %d", got)
	}
	nullable := toNullableBGs(actuals)
	if len(nullable) != steps {
		t.Fatalf("expected %d nullable entries, got %d", steps, len(nullable))
	}
	for i := 0; i < steps; i++ {
		isObs := i == 12 || i == 36 || i == 60
		if isObs && nullable[i] == nil {
			t.Fatalf("expected non-nil actual BG at index %d", i)
		}
		if !isObs && nullable[i] != nil {
			t.Fatalf("expected nil actual BG at unmeasured index %d, got %v", i, *nullable[i])
		}
	}

	maeR, rmseR, corrR := calculateMetrics(realisticPred, actuals)
	zoneAR, penaltyR, countsR := ClarkeEGA(realisticPred, actuals)
	cgegaR := CGEGA(realisticPred, actuals, 5.0)

	maeZ, rmseZ, _ := calculateMetrics(nearZeroPred, actuals)
	zoneAZ, penaltyZ, _ := ClarkeEGA(nearZeroPred, actuals)
	cgegaZ := CGEGA(nearZeroPred, actuals, 5.0)

	// Realistic trajectory matches all 3 sparse fingersticks exactly
	if maeR > 0.01 || rmseR > 0.01 {
		t.Fatalf("expected near-zero MAE/RMSE for realistic curve at observed timestamps, got MAE=%.4f RMSE=%.4f", maeR, rmseR)
	}
	if corrR < 0.999 {
		t.Fatalf("expected correlation ~1.0, got %.4f", corrR)
	}
	if zoneAR != 100.0 || penaltyR != 0.0 {
		t.Fatalf("expected 100%% Clarke Zone A and 0 penalty, got ZoneA=%.1f%% penalty=%.2f counts=%v", zoneAR, penaltyR, countsR)
	}
	if cgegaR.OverallAccurate != 100.0 || cgegaR.OverallBenign != 100.0 {
		t.Fatalf("expected 100%% CG-EGA Accurate/Benign across sparse fingersticks, got Acc=%.1f%% Benign=%.1f%%",
			cgegaR.OverallAccurate, cgegaR.OverallBenign)
	}

	// Near-zero model must score terribly (high RMSE, 0% Zone A, 0% CG-EGA accurate)
	if rmseZ < 100.0 || maeZ < 100.0 {
		t.Fatalf("expected near-zero model to have large RMSE/MAE, got MAE=%.2f RMSE=%.2f", maeZ, rmseZ)
	}
	if zoneAZ >= zoneAR || penaltyZ <= penaltyR || cgegaZ.OverallAccurate >= cgegaR.OverallAccurate {
		t.Fatalf("expected realistic model to cleanly beat near-zero model: realistic=(ZoneA=%.1f%%, CGEGA=%.1f%%) vs zero=(ZoneA=%.1f%%, CGEGA=%.1f%%)",
			zoneAR, cgegaR.OverallAccurate, zoneAZ, cgegaZ.OverallAccurate)
	}

	// Perturbing predictions at ALL 69 unmeasured slots must change every metric by exactly 0.0
	perturbedPred := make([]float64, steps)
	copy(perturbedPred, realisticPred)
	for i := 0; i < steps; i++ {
		if actuals[i] == 0 {
			perturbedPred[i] = 350.0 // Extreme prediction on unmeasured slot
		}
	}
	maeP, rmseP, corrP := calculateMetrics(perturbedPred, actuals)
	zoneAP, penaltyP, _ := ClarkeEGA(perturbedPred, actuals)
	cgegaP := CGEGA(perturbedPred, actuals, 5.0)

	if math.Abs(maeP-maeR) > 1e-12 || math.Abs(rmseP-rmseR) > 1e-12 || math.Abs(corrP-corrR) > 1e-12 {
		t.Fatalf("unmeasured slots affected metrics: base=(%.4f,%.4f,%.4f) perturbed=(%.4f,%.4f,%.4f)",
			maeR, rmseR, corrR, maeP, rmseP, corrP)
	}
	if math.Abs(zoneAP-zoneAR) > 1e-12 || math.Abs(penaltyP-penaltyR) > 1e-12 {
		t.Fatalf("unmeasured slots affected ClarkeEGA: base=(%.2f,%.2f) perturbed=(%.2f,%.2f)",
			zoneAR, penaltyR, zoneAP, penaltyP)
	}
	if math.Abs(cgegaP.OverallAccurate-cgegaR.OverallAccurate) > 1e-12 || math.Abs(cgegaP.OverallBenign-cgegaR.OverallBenign) > 1e-12 {
		t.Fatalf("unmeasured slots affected CGEGA: base=(%.2f,%.2f) perturbed=(%.2f,%.2f)",
			cgegaR.OverallAccurate, cgegaR.OverallBenign, cgegaP.OverallAccurate, cgegaP.OverallBenign)
	}
}
