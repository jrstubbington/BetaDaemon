package filter

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
)

func newCOBGateTestEnsemble(t *testing.T, cobGrams float64, t0 time.Time) *EnKF {
	t.Helper()
	params := make([]float64, len(sparseUpdateTestParams))
	copy(params, sparseUpdateTestParams)
	params[0] = 1.0

	f := NewEnKF(75.0, 1.0, 240.0, 120.0, params, false)
	// Warm up one continuous CGM observation so dense updates are active.
	step := mpc.TimeStep{
		Timestamp:     t0.Format(time.RFC3339),
		BasalRateUHr:  1.0,
		TimeSinceMeal: 240.0,
	}
	f.PredictStep(step, t0, 0.0)
	obs0 := f.PosteriorMeanModel().GetBG()
	f.AssimilateObservationWithContext(obs0, "cgm", ObservationContext{ObsTime: t0})

	// Supply observable bolus IOB (1.5U: well above ismIOBGateHalfSatU=0.75U,
	// at/below ismCOBRelaxIOBStartU=1.50U) and active X so COBGate is tested at full strength.
	for _, sm := range f.Models {
		sm.AddInsulin(1.5)
		sm.State[stubbington.StateX] = 60.0
	}
	// Seed uniform carb load across stomach/gut compartments if requested.
	if cobGrams > 0 {
		for _, sm := range f.Models {
			sm.State[stubbington.StateQsto1Carb] = cobGrams * 1000.0 * 0.5
			sm.State[stubbington.StateQgutCarb] = cobGrams * 1000.0 * 0.5
		}
	}
	// Reset BG/ISM correlation symmetrically so both fasting and high-COB runs
	// start from identical ensemble ISM mean/spread before the test innovation.
	setConvergedOldPodISM(f, 1.0, 0.15)
	return f
}

func applyTestInnovation(f *EnKF, obsTime time.Time, deltaBG float64) float64 {
	pre := f.MeanISM()
	// Give the ensemble positive BG-ISM cross-covariance via a slight spread so
	// the EnSRF update produces a non-zero ISM shift on a positive innovation.
	for i, sm := range f.Models {
		dev := f.Specs[i].ISMScale - 1.0
		sm.State[stubbington.StateGcgm] += -dev * 30.0
		sm.State[stubbington.StateGp] += -dev * 30.0 * sm.Params.VG
	}
	targetObs := f.PosteriorMeanModel().GetBG() + deltaBG
	f.AssimilateObservationWithContext(targetObs, "cgm", ObservationContext{ObsTime: obsTime})
	return f.MeanISM() - pre
}

func TestEnKFCOBGateAttenuatesHighCOBUpdates(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	obsTime := t0.Add(5 * time.Minute)

	fasting := newCOBGateTestEnsemble(t, 0.0, t0)
	highCOB := newCOBGateTestEnsemble(t, 180.0, t0)

	deltaFasting := applyTestInnovation(fasting, obsTime, 25.0)
	deltaHighCOB := applyTestInnovation(highCOB, obsTime, 25.0)

	if math.Abs(deltaFasting) < 1e-4 {
		t.Fatalf("expected non-zero fasting ISM shift, got %.6f", deltaFasting)
	}
	// At COB=180g with half-saturation 90g: gate = 1 / (1 + 2^2) = 0.20.
	expectedRatio := 1.0 / (1.0 + math.Pow(180.0/ismCOBGateHalfSatG, 2))
	gotRatio := deltaHighCOB / deltaFasting
	if math.Abs(gotRatio-expectedRatio) > 0.05 {
		t.Fatalf("high-COB attenuation ratio = %.3f, want ~%.3f (deltaFasting=%.5f, deltaHighCOB=%.5f)",
			gotRatio, expectedRatio, deltaFasting, deltaHighCOB)
	}
	if math.Abs(deltaHighCOB) >= 0.30*math.Abs(deltaFasting) {
		t.Fatalf("expected high COB (180g) to strongly attenuate ISM shift: highCOB=%.5f fasting=%.5f",
			deltaHighCOB, deltaFasting)
	}
}

func TestEnKFCOBGateFastingMatchesUnattenuated(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	obsTime := t0.Add(5 * time.Minute)

	established := newCOBGateTestEnsemble(t, 0.0, t0)
	inGrace := established.Clone()
	inGrace.siteChangeISMGraceSteps = siteChangeISMGraceLen

	dEst := applyTestInnovation(established, obsTime, 25.0)
	dGrace := applyTestInnovation(inGrace, obsTime, 25.0)

	if math.Abs(dEst) < 1e-4 {
		t.Fatalf("expected non-zero fasting ISM shift, got %.6f", dEst)
	}
	if math.Abs(dEst-dGrace) > 1e-9 {
		t.Fatalf("expected COB=0g shift (%.8f) to match unattenuated grace shift (%.8f)", dEst, dGrace)
	}
}

func TestEnKFCOBGateSiteChangeGraceWindowAndClone(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	obsTime := t0.Add(5 * time.Minute)

	f := newCOBGateTestEnsemble(t, 180.0, t0)
	f.HandleSiteChange()
	if f.siteChangeISMGraceSteps != siteChangeISMGraceLen {
		t.Fatalf("expected grace steps = %d after HandleSiteChange, got %d",
			siteChangeISMGraceLen, f.siteChangeISMGraceSteps)
	}

	// Clone must preserve the grace window counter independently.
	cloned := f.Clone()
	if cloned.siteChangeISMGraceSteps != siteChangeISMGraceLen {
		t.Fatalf("expected cloned grace steps = %d, got %d",
			siteChangeISMGraceLen, cloned.siteChangeISMGraceSteps)
	}

	// During grace window, high COB (180g) update is unattenuated compared to
	// an identical ensemble with grace expired (0).
	graceActive := cloned.Clone()
	graceExpired := cloned.Clone()
	graceExpired.siteChangeISMGraceSteps = 0

	dGrace := applyTestInnovation(graceActive, obsTime, 25.0)
	dExpired := applyTestInnovation(graceExpired, obsTime, 25.0)

	if math.Abs(dGrace) < 1e-4 {
		t.Fatalf("expected non-zero grace-window ISM shift, got %.6f", dGrace)
	}
	expectedRatio := 1.0 / (1.0 + math.Pow(180.0/ismCOBGateHalfSatG, 2))
	gotRatio := dExpired / dGrace
	if math.Abs(gotRatio-expectedRatio) > 0.05 {
		t.Fatalf("expired grace ratio = %.3f, want ~%.3f (dGrace=%.5f, dExpired=%.5f)",
			gotRatio, expectedRatio, dGrace, dExpired)
	}

	// Advancing PredictStep by siteChangeISMGraceLen steps must expire the window.
	step := mpc.TimeStep{
		Timestamp:     t0.Format(time.RFC3339),
		BasalRateUHr:  1.0,
		TimeSinceMeal: 240.0,
	}
	for i := 0; i < siteChangeISMGraceLen-1; i++ {
		f.PredictStep(step, t0.Add(time.Duration(i*5)*time.Minute), 0.0)
	}
	if f.siteChangeISMGraceSteps != 1 {
		t.Fatalf("expected 1 grace step remaining, got %d", f.siteChangeISMGraceSteps)
	}
	f.PredictStep(step, t0.Add(time.Duration(siteChangeISMGraceLen*5)*time.Minute), 0.0)
	if f.siteChangeISMGraceSteps != 0 {
		t.Fatalf("expected grace window expired (0), got %d", f.siteChangeISMGraceSteps)
	}
	// Additional steps must clamp at 0.
	f.PredictStep(step, t0.Add(time.Duration((siteChangeISMGraceLen+1)*5)*time.Minute), 0.0)
	if f.siteChangeISMGraceSteps != 0 {
		t.Fatalf("expected grace steps clamped at 0, got %d", f.siteChangeISMGraceSteps)
	}
}

func TestEnKFCOBGateAndComputeCOBIncludeLiquidPools(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	obsTime := t0.Add(5 * time.Minute)

	fasting := newCOBGateTestEnsemble(t, 0.0, t0)
	liqCOB := newCOBGateTestEnsemble(t, 0.0, t0)
	for _, sm := range liqCOB.Models {
		sm.State[stubbington.StateQstoLiqCarb] = 35000.0
		sm.State[stubbington.StateQstoLiq2Carb] = 25000.0
		if got := ComputeStubbingtonCOB(sm.State); math.Abs(got-60.0) > 1e-6 {
			t.Fatalf("ComputeStubbingtonCOB(liquid 35+25g) = %.4f, want 60.0", got)
		}
	}

	deltaFasting := applyTestInnovation(fasting, obsTime, 25.0)
	deltaLiq := applyTestInnovation(liqCOB, obsTime, 25.0)
	if math.Abs(deltaFasting) < 1e-4 {
		t.Fatalf("expected non-zero fasting ISM shift, got %.6f", deltaFasting)
	}
	expectedRatio := 1.0 / (1.0 + math.Pow(60.0/ismCOBGateHalfSatG, 2))
	gotRatio := deltaLiq / deltaFasting
	if math.Abs(gotRatio-expectedRatio) > 0.05 {
		t.Fatalf("liquid high-COB attenuation ratio = %.3f, want ~%.3f (fasting=%.5f, liq=%.5f)",
			gotRatio, expectedRatio, deltaFasting, deltaLiq)
	}
}
