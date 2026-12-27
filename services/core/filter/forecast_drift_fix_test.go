package filter

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
)

func TestForecastDecaysEGPOffsetOver6Hours(t *testing.T) {
	const (
		weightKg      = 83.91
		basalUHr      = 1.0
		startBG       = 120.0
		initialOffset = 0.35
		horizonSteps  = 72 // 72 * 5 min = 6 hours
	)

	// 1. Verify ForecastStep decays EGPOffset across all ensemble members and
	// prevents the +40 mg/dL fasting upward drift caused by a frozen offset.
	enkf := NewEnKF(weightKg, basalUHr, 600.0, startBG, nil, false)
	for _, sm := range enkf.Models {
		sm.SetEGPOffset(initialOffset)
		sm.SetWallClockHour(14.0)
	}

	for step := 0; step < horizonSteps; step++ {
		enkf.ForecastStep(5)
	}

	meanOffset := enkf.MeanEGPOffset()
	if meanOffset >= 0.06 {
		t.Fatalf("expected EGPOffset to decay below 0.06 (<20%% of %.2f) after 6h ForecastStep, got %.6f", initialOffset, meanOffset)
	}
	expectedOffset := initialOffset * math.Exp(-360.0/stubbington.EGPOffsetDecayTauMin)
	if math.Abs(meanOffset-expectedOffset) > 1e-4 {
		t.Fatalf("expected EGPOffset ~%.6f after 6h ForecastStep, got %.6f", expectedOffset, meanOffset)
	}

	fMean, _, _, _, _ := enkf.Summary("cgm")
	if fMean-startBG >= 40.0 {
		t.Fatalf("expected bounded 6h fasting drift (< 40 mg/dL at tau=180m), got start=%.2f end=%.2f (delta=%+.2f)", startBG, fMean, fMean-startBG)
	}

	// 2. Verify RolloutModelWithSchedule decays EGPOffset identically without
	// mutating the caller's source model.
	src := stubbington.NewStubbingtonModel(weightKg, startBG, basalUHr, 600.0)
	src.SetEGPOffset(initialOffset)
	src.SetWallClockHour(14.0)
	src.EnableAutoBasal = false

	curve := RolloutModelWithSchedule(src, horizonSteps, nil, "cgm")
	if len(curve) != horizonSteps+1 {
		t.Fatalf("expected %d curve points, got %d", horizonSteps+1, len(curve))
	}
	if src.GetEGPOffset() != initialOffset {
		t.Fatalf("RolloutModelWithSchedule mutated source EGPOffset: got %.6f want %.6f", src.GetEGPOffset(), initialOffset)
	}
	endBG := curve[len(curve)-1]
	if endBG-startBG >= 40.0 {
		t.Fatalf("expected bounded 6h RolloutModelWithSchedule fasting drift (< 40 mg/dL at tau=180m), got start=%.2f end=%.2f (delta=%+.2f)", startBG, endBG, endBG-startBG)
	}

	// Verify with an empty (non-nil) schedule exercising stepModelWithSchedule directly.
	emptySched := &mpc.FutureSchedule{}
	curveSched := RolloutModelWithSchedule(src, horizonSteps, emptySched, "cgm")
	if math.Abs(curveSched[len(curveSched)-1]-endBG) > 1e-6 {
		t.Fatalf("expected nil and empty FutureSchedule rollouts to match, got %.4f vs %.4f", endBG, curveSched[len(curveSched)-1])
	}
}

func TestForecastClearsStaleOP5StateOverride(t *testing.T) {
	const (
		weightKg     = 83.91
		basalUHr     = 1.0
		highStartBG  = 240.0
		horizonSteps = 24 // 2 hours
	)

	newTestModel := func(override string) *stubbington.StubbingtonModel {
		m := stubbington.NewStubbingtonModel(weightKg, highStartBG, basalUHr, 600.0)
		m.EnableAutoBasal = true
		m.AutoBasalUpsideCapMult = stubbington.DefaultRolloutAutoBasalCapMult
		m.AdaptiveBasalRateUHr = basalUHr
		m.MaxAutoBasalRateUHr = 5.0
		m.TargetBG = 110.0
		m.SetWallClockHour(14.0)
		m.OP5StateOverride = override
		return m
	}

	// 1. RolloutModelWithSchedule must clear stale "manual" and "automated_suspend"
	// overrides so live SmartAdjust responds identically to a clean model.
	cleanCurve := RolloutModelWithSchedule(newTestModel(""), horizonSteps, nil, "cgm")
	cleanEnd := cleanCurve[len(cleanCurve)-1]

	for _, stale := range []string{"manual", "automated_suspend"} {
		staleCurve := RolloutModelWithSchedule(newTestModel(stale), horizonSteps, nil, "cgm")
		staleEnd := staleCurve[len(staleCurve)-1]
		if math.Abs(staleEnd-cleanEnd) > 0.01 {
			t.Fatalf("RolloutModelWithSchedule with stale OP5StateOverride=%q diverged from clean SmartAdjust rollout: got %.4f want %.4f", stale, staleEnd, cleanEnd)
		}
	}

	// 2. ForecastStep must clear OP5StateOverride across every ensemble member and
	// match a clean ensemble identically.
	newTestEnKF := func(override string) *EnKF {
		f := NewEnKF(weightKg, basalUHr, 600.0, highStartBG, nil, true)
		f.SetAutoBasalConfig(basalUHr, 5.0, 110.0)
		f.SetAutoBasalUpsideCapMult(stubbington.DefaultRolloutAutoBasalCapMult)
		for _, sm := range f.Models {
			sm.SetWallClockHour(14.0)
			sm.OP5StateOverride = override
		}
		return f
	}

	cleanEnKF := newTestEnKF("")
	for step := 0; step < horizonSteps; step++ {
		cleanEnKF.ForecastStep(5)
	}
	cleanMean, _, _, _, _ := cleanEnKF.Summary("cgm")

	for _, stale := range []string{"manual", "automated_suspend"} {
		staleEnKF := newTestEnKF(stale)
		for step := 0; step < horizonSteps; step++ {
			staleEnKF.ForecastStep(5)
		}
		for i, sm := range staleEnKF.Models {
			if sm.OP5StateOverride != "" {
				t.Fatalf("expected ensemble member %d OP5StateOverride cleared for stale=%q, got %q", i, stale, sm.OP5StateOverride)
			}
		}
		staleMean, _, _, _, _ := staleEnKF.Summary("cgm")
		if math.Abs(staleMean-cleanMean) > 0.01 {
			t.Fatalf("ForecastStep with stale OP5StateOverride=%q diverged from clean SmartAdjust ensemble: got %.4f want %.4f", stale, staleMean, cleanMean)
		}
	}

	// 3. Explicit ClearOP5StateOverride clears every ensemble member immediately.
	manualEnKF := newTestEnKF("manual")
	manualEnKF.ClearOP5StateOverride()
	for i, sm := range manualEnKF.Models {
		if sm.OP5StateOverride != "" {
			t.Fatalf("ClearOP5StateOverride left member %d with %q", i, sm.OP5StateOverride)
		}
	}
}

func TestEGPOffsetMealRetentionAnd180mDecay(t *testing.T) {
	// 1. Meal event in PredictStep retains 0.85 * prevEGP (P3b_EGP180).
	enkf := NewEnKF(83.91, 1.0, 240.0, 115.0, nil, false)
	const prevEGP = -0.40
	for _, sm := range enkf.Models {
		sm.SetEGPOffset(prevEGP)
		sm.SetWallClockHour(14.0)
	}
	mealStep := mpc.TimeStep{
		Timestamp:    "2026-12-23T18:00:00Z",
		BasalRateUHr: 1.0,
		CarbsG:       40.0,
	}
	enkf.PredictStep(mealStep, time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC), 0.0)
	wantRetained := prevEGP * egpMealRetainFactor
	if math.Abs(enkf.MeanEGPOffset()-wantRetained) > 0.05 {
		t.Fatalf("expected meal PredictStep EGPOffset ~%.4f (0.85x), got %.4f", wantRetained, enkf.MeanEGPOffset())
	}

	// 2. 180m ForecastStep decays EGPOffset by e^(-1) while open-loop EGPOffset==0 stays strictly 0.
	decayEnKF := NewEnKF(83.91, 1.0, 600.0, 120.0, nil, false)
	for _, sm := range decayEnKF.Models {
		sm.SetEGPOffset(0.50)
		sm.SetWallClockHour(14.0)
	}
	for step := 0; step < 36; step++ {
		decayEnKF.ForecastStep(5)
	}
	want180 := 0.50 * math.Exp(-1.0)
	if math.Abs(decayEnKF.MeanEGPOffset()-want180) > 1e-4 {
		t.Fatalf("expected EGPOffset ~%.6f after 180m ForecastStep, got %.6f", want180, decayEnKF.MeanEGPOffset())
	}

	zeroEnKF := NewEnKF(83.91, 1.0, 600.0, 120.0, nil, false)
	for _, sm := range zeroEnKF.Models {
		sm.SetEGPOffset(0.0)
		sm.SetWallClockHour(14.0)
	}
	zeroEnKF.ForecastStep(180)
	if zeroEnKF.MeanEGPOffset() != 0.0 {
		t.Fatalf("expected zero EGPOffset invariance across 180m ForecastStep, got %.12f", zeroEnKF.MeanEGPOffset())
	}
}
