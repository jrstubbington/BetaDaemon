package filter

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
)

func newRetroTestEnKF(startBG float64) *EnKF {
	params := make([]float64, len(sparseUpdateTestParams))
	copy(params, sparseUpdateTestParams)
	params[0] = 1.0
	f := NewEnKF(80.0, 1.0, 240.0, startBG, params, false)
	for _, sm := range f.Models {
		sm.AddInsulin(2.0)
	}
	return f
}

func TestEnKFRetroactiveBackfillDeterminism(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 17, 30, 0, 0, time.UTC)

	live := newRetroTestEnKF(115.0)
	// Warm up one dense observation before the 60m buffer so dense updates are active.
	warmStep := mpc.TimeStep{Timestamp: t0.Format(time.RFC3339), BasalRateUHr: 1.0, TimeSinceMeal: 300.0}
	live.PredictStep(warmStep, t0, 0.0)
	live.AssimilateObservationWithContext(live.PosteriorMeanModel().GetBG(), "cgm", ObservationContext{ObsTime: t0.Add(5 * time.Minute)})
	live.retroBuf = nil

	// Snapshot exact start of the 60m meal-onset sequence with active COB > 10g.
	for _, sm := range live.Models {
		sm.State[stubbington.StateQsto1Carb] = 25000.0
	}
	fresh := live.Clone()
	fresh.mealDisturbanceActive = true
	fresh.inRetroReplay = true

	// Build 6 ticks (30m) inside a meal window with rising BG & positive innovation.
	obsSeq := []float64{122, 134, 148, 165, 184, 205}
	for k, obs := range obsSeq {
		ts := t0.Add(time.Duration((k+1)*5) * time.Minute)
		step := mpc.TimeStep{
			Timestamp:     ts.Format(time.RFC3339),
			BasalRateUHr:  1.0,
			TimeSinceMeal: float64(k * 5),
		}
		if k == 0 {
			step.ActiveInsulin = 0.5
		}
		octx := ObservationContext{ObsTime: ts.Add(5 * time.Minute)}
		live.PredictStep(step, ts, 0.0)
		live.AssimilateObservationWithContext(obs, "cgm", octx)

		fresh.PredictStep(step, ts, 0.0)
		fresh.AssimilateObservationWithContext(obs, "cgm", octx)
	}

	if !live.MealDisturbanceActive() {
		t.Fatalf("expected live filter to flip into meal-disturbance mode (p=1)")
	}
	if math.Abs(live.MeanISM()-fresh.MeanISM()) > 1e-12 {
		t.Fatalf("retroactive replay MeanISM=%.12f != fresh p=1 run %.12f", live.MeanISM(), fresh.MeanISM())
	}
	if math.Abs(live.PosteriorMeanModel().GetBG()-fresh.PosteriorMeanModel().GetBG()) > 1e-10 {
		t.Fatalf("retroactive replay BG=%.10f != fresh p=1 run %.10f",
			live.PosteriorMeanModel().GetBG(), fresh.PosteriorMeanModel().GetBG())
	}
	if math.Abs(live.MeanEGPOffset()-fresh.MeanEGPOffset()) > 1e-12 {
		t.Fatalf("retroactive replay EGPOffset=%.12f != fresh p=1 run %.12f",
			live.MeanEGPOffset(), fresh.MeanEGPOffset())
	}
}

func TestEnKFRetroactivePureFreezeZeroPhantomCarbs(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 17, 30, 0, 0, time.UTC)
	live := newRetroTestEnKF(115.0)
	warmStep := mpc.TimeStep{Timestamp: t0.Format(time.RFC3339), BasalRateUHr: 1.0, TimeSinceMeal: 60.0}
	live.PredictStep(warmStep, t0, 0.0)
	live.AssimilateObservationWithContext(live.PosteriorMeanModel().GetBG(), "cgm", ObservationContext{ObsTime: t0.Add(5 * time.Minute)})
	live.retroBuf = nil
	// Seed active COB > 10g so strict COB gating activates p=1, then verify zero phantom-carb
	// drift by comparing live retroactive replay against a clean p=1 fresh reference.
	for _, sm := range live.Models {
		sm.State[stubbington.StateQsto1Carb] = 25000.0
	}
	fresh := live.Clone()
	fresh.mealDisturbanceActive = true
	fresh.inRetroReplay = true

	obsSeq := []float64{125, 140, 158, 178, 200, 222}
	for k, obs := range obsSeq {
		ts := t0.Add(time.Duration((k+1)*5) * time.Minute)
		step := mpc.TimeStep{Timestamp: ts.Format(time.RFC3339), BasalRateUHr: 1.0, TimeSinceMeal: 30.0 + float64(k*5)}
		octx := ObservationContext{ObsTime: ts.Add(5 * time.Minute)}
		live.PredictStep(step, ts, 0.0)
		live.AssimilateObservationWithContext(obs, "cgm", octx)
		fresh.PredictStep(step, ts, 0.0)
		fresh.AssimilateObservationWithContext(obs, "cgm", octx)
	}
	if !live.MealDisturbanceActive() {
		t.Fatalf("expected p=1 activation with active COB > 10g")
	}
	if math.Abs(live.MeanISM()-fresh.MeanISM()) > 1e-12 {
		t.Fatalf("retroactive MeanISM=%.12f != fresh p=1 %.12f", live.MeanISM(), fresh.MeanISM())
	}
	for i := range live.Models {
		if math.Abs(live.Models[i].State[stubbington.StateQgutCarb]-fresh.Models[i].State[stubbington.StateQgutCarb]) > 1e-9 {
			t.Fatalf("member %d StateQgutCarb drifted: live=%.6f fresh=%.6f",
				i, live.Models[i].State[stubbington.StateQgutCarb], fresh.Models[i].State[stubbington.StateQgutCarb])
		}
	}
}

func TestEnKFRetroactiveMealContextGating(t *testing.T) {
	runSurge := func(tsm float64, addCarbs bool) (bool, float64, float64) {
		t0 := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
		f := newRetroTestEnKF(115.0)
		warmStep := mpc.TimeStep{Timestamp: t0.Format(time.RFC3339), BasalRateUHr: 1.0, TimeSinceMeal: tsm}
		f.PredictStep(warmStep, t0, 0.0)
		f.AssimilateObservationWithContext(f.PosteriorMeanModel().GetBG(), "cgm", ObservationContext{ObsTime: t0.Add(5 * time.Minute)})
		if addCarbs {
			for _, sm := range f.Models {
				sm.State[stubbington.StateQsto1Carb] = 15000.0
			}
		}
		preISM := f.MeanISM()
		obsSeq := []float64{126, 142, 160, 182, 206, 230}
		for k, obs := range obsSeq {
			ts := t0.Add(time.Duration((k+1)*5) * time.Minute)
			step := mpc.TimeStep{Timestamp: ts.Format(time.RFC3339), BasalRateUHr: 1.0, TimeSinceMeal: tsm + float64(k*5)}
			f.PredictStep(step, ts, 0.0)
			f.AssimilateObservationWithContext(obs, "cgm", ObservationContext{ObsTime: ts.Add(5 * time.Minute)})
		}
		return f.MealDisturbanceActive(), preISM, f.MeanISM()
	}

	// Fasting resistance wall (COB=0, TSM=300m): must NOT trigger p=1; ISM drops downward.
	fastP1, fastPre, fastPost := runSurge(300.0, false)
	if fastP1 {
		t.Fatalf("expected fasting resistance surge (COB=0, TSM=300m) to stay p=0")
	}
	if fastPost >= fastPre-0.01 {
		t.Fatalf("expected fasting resistance surge to lower ISM: pre=%.4f post=%.4f", fastPre, fastPost)
	}

	// Active meal context via COB > 5g (even with old TSM): triggers p=1 and freezes ISM.
	cobP1, cobPre, cobPost := runSurge(300.0, true)
	if !cobP1 {
		t.Fatalf("expected COB=15g surge to trigger p=1")
	}
	if math.Abs(cobPost-cobPre) > 1e-9 {
		t.Fatalf("expected p=1 pure freeze to preserve ISM: pre=%.6f post=%.6f", cobPre, cobPost)
	}
}

func TestEnKFRetroactivePreventsSmoothieFalseDip(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 17, 35, 0, 0, time.UTC)
	withRetro := newRetroTestEnKF(110.0)
	warm := mpc.TimeStep{Timestamp: t0.Format(time.RFC3339), BasalRateUHr: 1.0, TimeSinceMeal: 240.0}
	withRetro.PredictStep(warm, t0, 0.0)
	withRetro.AssimilateObservationWithContext(withRetro.PosteriorMeanModel().GetBG(), "cgm", ObservationContext{ObsTime: t0.Add(5 * time.Minute)})
	preISM := withRetro.MeanISM()

	// Clone a control that keeps inRetroReplay=true with mealDisturbanceActive=false
	// (simulating pre-UVA recursive EnKF without retroactive meal-onset freeze).
	noRetro := withRetro.Clone()
	noRetro.inRetroReplay = true

	// Rapid smoothie onset spike (60g sugar liquid, sharp +105 mg/dL climb in 30m).
	obsSeq := []float64{122, 138, 158, 180, 200, 215}
	for k, obs := range obsSeq {
		ts := t0.Add(time.Duration((k+1)*5) * time.Minute)
		step := mpc.TimeStep{Timestamp: ts.Format(time.RFC3339), BasalRateUHr: 1.0, TimeSinceMeal: float64(k * 5)}
		if k == 0 {
			step.CarbsG = 60.0
			step.SugarsG = 55.0
			step.MealViscosity = 0.15
			step.MealMatrixSource = "test"
		}
		octx := ObservationContext{ObsTime: ts.Add(5 * time.Minute)}
		withRetro.PredictStep(step, ts, 0.0)
		withRetro.AssimilateObservationWithContext(obs, "cgm", octx)

		noRetro.PredictStep(step, ts, 0.0)
		noRetro.AssimilateObservationWithContext(obs, "cgm", octx)
	}

	if !withRetro.MealDisturbanceActive() {
		t.Fatalf("expected smoothie onset spike to trigger p=1 retroactive freeze")
	}
	if withRetro.MeanISM() < preISM-0.01 {
		t.Fatalf("expected retroactive freeze to prevent false ISM collapse: pre=%.4f retro=%.4f",
			preISM, withRetro.MeanISM())
	}
	if withRetro.MeanISM() <= noRetro.MeanISM() {
		t.Fatalf("expected retroactive freeze ISM (%.4f) > un-frozen recursive ISM (%.4f)",
			withRetro.MeanISM(), noRetro.MeanISM())
	}
}

func TestEnKFRetroactiveSmallSnackAndHighIOBExit(t *testing.T) {
	// 1. A tiny 4.8g snack (like coffee with TSM=15m) must NOT lock p=1 under strict COB > 10g gating.
	t0 := time.Date(2026, 12, 23, 19, 15, 0, 0, time.UTC)
	snack := newRetroTestEnKF(110.0)
	warm := mpc.TimeStep{Timestamp: t0.Format(time.RFC3339), BasalRateUHr: 1.0, TimeSinceMeal: 15.0}
	snack.PredictStep(warm, t0, 0.0)
	snack.AssimilateObservationWithContext(snack.PosteriorMeanModel().GetBG(), "cgm", ObservationContext{ObsTime: t0.Add(5 * time.Minute)})
	for _, sm := range snack.Models {
		sm.State[stubbington.StateQsto1Carb] = 4800.0
	}
	obsSeq := []float64{122, 138, 156, 176, 196, 218}
	for k, obs := range obsSeq {
		ts := t0.Add(time.Duration((k+1)*5) * time.Minute)
		step := mpc.TimeStep{Timestamp: ts.Format(time.RFC3339), BasalRateUHr: 1.0, TimeSinceMeal: 15.0 + float64(k*5)}
		snack.PredictStep(step, ts, 0.0)
		snack.AssimilateObservationWithContext(obs, "cgm", ObservationContext{ObsTime: ts.Add(5 * time.Minute)})
	}
	if snack.MealDisturbanceActive() {
		t.Fatalf("expected 4.8g snack with TSM<=180m to stay p=0 under strict COB > 10g gating")
	}

	// 2. When p=1 is active with high active IOB (>= 4.0U), a negative innovation (<= -2.0 mg/dL)
	// must exit p=1 immediately even while trailing 30m meanInn and dBG30 remain positive.
	hi := newRetroTestEnKF(115.0)
	hi.PredictStep(mpc.TimeStep{Timestamp: t0.Format(time.RFC3339), BasalRateUHr: 1.0, TimeSinceMeal: 30.0}, t0, 0.0)
	hi.AssimilateObservationWithContext(hi.PosteriorMeanModel().GetBG(), "cgm", ObservationContext{ObsTime: t0.Add(5 * time.Minute)})
	hi.retroBuf = nil
	for _, sm := range hi.Models {
		sm.State[stubbington.StateQsto1Carb] = 25000.0
	}
	for k, obs := range []float64{126, 144, 166, 190, 216, 244} {
		ts := t0.Add(time.Duration((k+1)*5) * time.Minute)
		step := mpc.TimeStep{Timestamp: ts.Format(time.RFC3339), BasalRateUHr: 1.0, TimeSinceMeal: float64(k * 5)}
		hi.PredictStep(step, ts, 0.0)
		hi.AssimilateObservationWithContext(obs, "cgm", ObservationContext{ObsTime: ts.Add(5 * time.Minute)})
	}
	if !hi.MealDisturbanceActive() {
		t.Fatalf("expected setup to enter p=1 before high-IOB negative innovation test")
	}
	for _, sm := range hi.Models {
		sm.AddInsulin(6.0)
	}
	tsNext := t0.Add(35 * time.Minute)
	hi.PredictStep(mpc.TimeStep{Timestamp: tsNext.Format(time.RFC3339), BasalRateUHr: 1.0, TimeSinceMeal: 35.0}, tsNext, 0.0)
	dropObs := hi.PosteriorMeanModel().GetBG() - 10.0
	d := hi.AssimilateObservationWithContext(dropObs, "cgm", ObservationContext{ObsTime: tsNext.Add(5 * time.Minute)})
	if d.Innovation > retroExitHighIOBInnov {
		t.Fatalf("expected negative innovation <= %.1f, got %.2f", retroExitHighIOBInnov, d.Innovation)
	}
	if hi.MealDisturbanceActive() {
		t.Fatalf("expected high-IOB negative innovation (%.2f mg/dL) to exit p=1 immediately", d.Innovation)
	}
}
