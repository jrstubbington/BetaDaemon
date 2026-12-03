package filter

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/mpc"
)

func TestAssimilateObservationWithDiagnostics(t *testing.T) {
	baseParams := []float64{0.855, 1.134, 0.880, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.002, 0.005, 0.0, 1.0, 0.15, 1.0, 1.107, 1.0, 0.20, 0.0}
	enkf := NewEnKF(81.87, 1.05, 360.0, 145.0, baseParams, false)

	// Step 90 min forward so ensemble develops organic prior spread.
	t0 := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	for step := 0; step < 18; step++ {
		enkf.PredictStep(mpc.TimeStep{TimeSinceMeal: 360.0}, t0.Add(time.Duration(step*5)*time.Minute), 0)
	}

	preMean, preP10, preP90, _, _ := enkf.Summary("fingerstick")
	// Large >2-sigma low surprise forces innovation-adaptive NIS inflation.
	obs := 75.0
	diag := enkf.AssimilateObservationWithDiagnostics(obs, "fingerstick")

	if diag.ObsBG != obs || diag.Source != "fingerstick" {
		t.Fatalf("unexpected header fields: %+v", diag)
	}
	if math.Abs(diag.PriorMean-preMean) > 1e-6 {
		t.Errorf("PriorMean = %.4f, want %.4f", diag.PriorMean, preMean)
	}
	if diag.PriorP10 > diag.PriorP90 {
		t.Errorf("PriorP10 (%.2f) > PriorP90 (%.2f)", diag.PriorP10, diag.PriorP90)
	}
	if math.Abs(diag.PriorP10-preP10) > 1e-6 || math.Abs(diag.PriorP90-preP90) > 1e-6 {
		t.Errorf("Prior percentiles (%.2f, %.2f) != Summary (%.2f, %.2f)", diag.PriorP10, diag.PriorP90, preP10, preP90)
	}
	wantTotalStd := math.Hypot(diag.PriorStd, diag.ObsSigma)
	if math.Abs(diag.TotalStd-wantTotalStd) > 1e-6 {
		t.Errorf("TotalStd = %.4f, want sqrt(PriorStd^2 + ObsSigma^2)=%.4f", diag.TotalStd, wantTotalStd)
	}
	wantNIS := (diag.Innovation * diag.Innovation) / (diag.TotalStd * diag.TotalStd)
	if math.Abs(diag.NIS-wantNIS) > 1e-6 {
		t.Errorf("NIS = %.4f, want %.4f", diag.NIS, wantNIS)
	}
	if !diag.Inflated {
		t.Errorf("expected Inflated=true for large fingerstick surprise (NIS=%.2f)", diag.NIS)
	}
	if !diag.BelowP10 || diag.InP10P90 || diag.AboveP90 || diag.InPred80 {
		t.Errorf("unexpected interval containment flags for large low surprise: %+v", diag)
	}
	if math.Abs(diag.PostMean-obs) >= math.Abs(diag.PriorMean-obs) {
		t.Errorf("expected PostMean (%.2f) closer to obs (%.2f) than PriorMean (%.2f)", diag.PostMean, obs, diag.PriorMean)
	}
	postMean, _, _, _, _ := enkf.Summary("fingerstick")
	if math.Abs(diag.PostMean-postMean) > 1e-6 {
		t.Errorf("PostMean (%.4f) != post Summary (%.4f)", diag.PostMean, postMean)
	}
}

func TestGaussianCRPSAndSummarizeCalibration(t *testing.T) {
	// CRPS increases with observation error and matches |obs-mean| as std -> 0.
	c0 := GaussianCRPS(100.0, 10.0, 100.0)
	c20 := GaussianCRPS(100.0, 10.0, 120.0)
	if !(c0 > 0 && c0 < c20) {
		t.Errorf("expected 0 < CRPS(0) < CRPS(20), got %.4f vs %.4f", c0, c20)
	}
	if cDet := GaussianCRPS(100.0, 0.0, 118.5); math.Abs(cDet-18.5) > 1e-9 {
		t.Errorf("zero-std CRPS = %.4f, want 18.5", cDet)
	}

	// Deterministic well-calibrated standard-normal z-scores (10 symmetric quantiles)
	zScores := []float64{-1.645, -1.036, -0.674, -0.385, -0.126, 0.126, 0.385, 0.674, 1.036, 1.645}
	wellCal := make([]ObservationDiagnostics, len(zScores))
	underDisp := make([]ObservationDiagnostics, len(zScores))
	for i, z := range zScores {
		std := 10.0
		obs := 120.0 + z*std
		wellCal[i] = ObservationDiagnostics{
			ObsBG:      obs,
			PriorMean:  120.0,
			PriorStd:   8.0,
			PriorP10:   120.0 - 1.28155*std,
			PriorP90:   120.0 + 1.28155*std,
			ObsSigma:   6.0,
			TotalStd:   std,
			Innovation: z * std,
			NIS:        z * z,
			InP10P90:   math.Abs(z) <= 1.28155,
			InPred80:   math.Abs(z) <= 1.28155,
			BelowP10:   z < -1.28155,
			AboveP90:   z > 1.28155,
		}
		underDisp[i] = ObservationDiagnostics{
			ObsBG:      120.0 + 2.5*z*std,
			PriorMean:  120.0,
			PriorStd:   4.0,
			PriorP10:   115.0,
			PriorP90:   125.0,
			ObsSigma:   4.0,
			TotalStd:   std,
			Innovation: 2.5 * z * std,
			NIS:        6.25 * z * z,
			InP10P90:   math.Abs(2.5*z*std) <= 5.0,
			InPred80:   math.Abs(2.5*z) <= 1.28155,
			BelowP10:   2.5*z*std < -5.0,
			AboveP90:   2.5*z*std > 5.0,
		}
	}
	// Inject one detected hypo and one missed hypo into wellCal
	wellCal = append(wellCal,
		ObservationDiagnostics{ObsBG: 62.0, PriorMean: 72.0, PriorP10: 60.0, PriorP90: 84.0, TotalStd: 10.0, Innovation: -10.0, NIS: 1.0, InP10P90: true, InPred80: true},
		ObservationDiagnostics{ObsBG: 58.0, PriorMean: 95.0, PriorP10: 85.0, PriorP90: 105.0, TotalStd: 10.0, Innovation: -37.0, NIS: 13.69, BelowP10: true},
	)

	sCal := SummarizeCalibration(wellCal)
	if sCal.Count != 12 {
		t.Fatalf("Count = %d, want 12", sCal.Count)
	}
	if math.Abs(sCal.CoveragePred80-9.0/12.0) > 1e-6 {
		t.Errorf("CoveragePred80 = %.4f, want %.4f", sCal.CoveragePred80, 9.0/12.0)
	}
	if sCal.HypoObsCount != 2 || sCal.HypoDetectedP10Count != 1 {
		t.Errorf("hypo counts = (%d, %d), want (2, 1)", sCal.HypoObsCount, sCal.HypoDetectedP10Count)
	}

	sUnder := SummarizeCalibration(underDisp)
	if sUnder.MeanNIS <= 2.5 || sUnder.CoveragePred80 >= 0.50 {
		t.Errorf("expected under-dispersed MeanNIS > 2.5 and CoveragePred80 < 0.50, got MeanNIS=%.2f Cov=%.2f",
			sUnder.MeanNIS, sUnder.CoveragePred80)
	}
}
