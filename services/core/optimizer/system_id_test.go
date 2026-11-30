package optimizer

import (
	"testing"
)

func TestSystemIdPipeline(t *testing.T) {
	// Generate a physically consistent high-sensitivity CGM timeline (ISM=1.45, EGP=0.90)
	// and verify RunSystemIdPipeline discovers high IS on walk-forward holdout.
	history := generateSyntheticTimeline(72, []float64{1.45, 1.0, 0.90, 1.0}, false, 3.0, 303)

	weight := 81.87
	currentChampion := DefaultStubbingtonParams()

	// Run Pipeline
	promoted, newParams, champRMSE, chalRMSE := RunSystemIdPipeline(weight, history, currentChampion, nil)

	if !promoted {
		t.Errorf("Expected Challenger to be promoted! (champ=%.2f, chal=%.2f)", champRMSE, chalRMSE)
	}

	if chalRMSE >= champRMSE {
		t.Errorf("Expected Challenger RMSE (%.2f) to be lower than Champion RMSE (%.2f)", chalRMSE, champRMSE)
	}

	// We expect IS (p[0]) to increase above 1.0
	if newParams[0] <= 1.0 {
		t.Errorf("Expected Insulin Sensitivity parameter to increase above 1.0, got %.2f", newParams[0])
	}

	// We expect EGP (p[2]) to stay stable or decrease
	if newParams[2] > 1.15 {
		t.Errorf("Expected EGP parameter to stay stable or decrease, got %.2f", newParams[2])
	}
}

func TestDiscoverEmergentClinicalRatios(t *testing.T) {
	base := DefaultStubbingtonParams()
	r1 := DiscoverEmergentClinicalRatios(81.87, base)
	t.Logf("Neutral (ISM=1.00x) discovered ratios: CF=%.1f mg/dL/U, ICR=1:%.1fg, PeakAction=%d min",
		r1.DiscoveredCF, r1.DiscoveredICR, r1.PeakActionMin)

	if r1.DiscoveredCF < 28.0 || r1.DiscoveredCF > 48.0 {
		t.Errorf("expected neutral DiscoveredCF in [28, 48] mg/dL/U, got %.1f", r1.DiscoveredCF)
	}
	if r1.DiscoveredICR < 7.0 || r1.DiscoveredICR > 12.0 {
		t.Errorf("expected neutral DiscoveredICR in [7.0, 12.0] g/U, got 1:%.1fg", r1.DiscoveredICR)
	}
	ratio := r1.DiscoveredCF / r1.DiscoveredICR
	if ratio < 3.0 || ratio > 5.0 {
		t.Errorf("expected CF/ICR ratio in [3.0, 5.0] mg/dL/g, got %.2f (CF=%.1f, ICR=1:%.1f)",
			ratio, r1.DiscoveredCF, r1.DiscoveredICR)
	}

	highISM := DefaultStubbingtonParams()
	highISM[0] = 2.0
	r2 := DiscoverEmergentClinicalRatios(81.87, highISM)

	if r2.DiscoveredCF <= r1.DiscoveredCF {
		t.Errorf("expected ISM=2.0 to yield higher DiscoveredCF than ISM=1.0: r2=%.1f vs r1=%.1f",
			r2.DiscoveredCF, r1.DiscoveredCF)
	}
	if r2.DiscoveredICR <= r1.DiscoveredICR {
		t.Errorf("expected ISM=2.0 to yield higher DiscoveredICR than ISM=1.0: r2=%.1f vs r1=%.1f",
			r2.DiscoveredICR, r1.DiscoveredICR)
	}
	if r1.PeakActionMin < 25 || r1.PeakActionMin > 120 {
		t.Errorf("expected PeakActionMin in [25, 120], got %d min", r1.PeakActionMin)
	}
}

func TestMultiWindowSystemIdPipelineAndMAPFloor(t *testing.T) {
	// Even with thousands of CGM points, lambda stays anchored >= 0.50
	extreme := []float64{2.5, 1.0, 1.5, 1.0}
	penSparse := ComputeMAPPenalty(extreme, 20)
	penDense := ComputeMAPPenalty(extreme, 2000)
	if penDense < 0.50*10.0 {
		t.Errorf("expected MAP penalty floor >= 0.50 on dense obs, got %.2f (sparse=%.2f)", penDense, penSparse)
	}

	// Build 9 synthetic 12h windows (6h context + 6h eval) from true ISM=1.40, EGP=0.88
	full := generateSyntheticTimeline(108, []float64{1.40, 1.0, 0.88, 1.0}, false, 2.0, 77)
	var windows []CalibrationWindow
	for i := 0; i < 9; i++ {
		start := i * 144
		if start+144 > len(full) {
			break
		}
		windows = append(windows, CalibrationWindow{
			Context: full[start : start+72],
			Eval:    full[start+72 : start+144],
		})
	}
	if len(windows) < 6 {
		t.Fatalf("expected >=6 synthetic windows, got %d", len(windows))
	}

	promoted, fitted, champRMSE, chalRMSE := RunMultiWindowSystemIdPipeline(81.87, windows, DefaultStubbingtonParams(), nil)
	if !promoted {
		t.Errorf("expected multi-window promotion: champ=%.2f, chal=%.2f", champRMSE, chalRMSE)
	}
	if chalRMSE >= champRMSE {
		t.Errorf("expected challenger RMSE (%.2f) < champion RMSE (%.2f)", chalRMSE, champRMSE)
	}
	if fitted[0] <= 1.10 || fitted[0] > 2.0 {
		t.Errorf("expected recovered ISM in (1.10, 2.00], got %.2f", fitted[0])
	}
}
