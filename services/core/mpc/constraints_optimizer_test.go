package mpc

import (
	"math"
	"strings"
	"testing"

	"betadaemon/core/model/stubbington"
	"betadaemon/pkg/delivery"
)

func assertDoseStep(t *testing.T, label string, dose, step float64) {
	t.Helper()
	if dose < 0 {
		t.Errorf("%s: negative dose %.6f", label, dose)
		return
	}
	scaled := dose / step
	if math.Abs(scaled-math.Round(scaled)) > 1e-6 {
		t.Errorf("%s: dose %.6f U is not a multiple of %.4f U", label, dose, step)
	}
}

func assertNoRapidDuringExtended(t *testing.T, label string, sched DoseSchedule) {
	t.Helper()
	mealStart := sched.EffectiveMealStartMin()
	for _, w := range sched.ExtendedWaves {
		if w.TotalUnits <= 0 || w.DurationMin <= 0 {
			continue
		}
		wStart := w.StartMin + mealStart
		wEnd := wStart + w.DurationMin
		for _, b := range sched.Boluses {
			if b.Units <= 0 {
				continue
			}
			bSim := b.AtMin + mealStart
			if bSim > wStart && bSim < wEnd {
				t.Errorf("%s: discrete bolus %.3fU at simT=%d falls strictly inside extended wave [%d, %d)",
					label, b.Units, bSim, wStart, wEnd)
			}
		}
	}
}

func TestResolveConstraintsNilAndZeroFallback(t *testing.T) {
	def := DefaultConstraints()
	if got := resolveConstraints(nil); got != def {
		t.Errorf("resolveConstraints(nil) = %+v, want DefaultConstraints", got)
	}
	zero := PumpConstraints{}
	if !zero.IsZero() {
		t.Error("PumpConstraints{}.IsZero() = false, want true")
	}
	if got := resolveConstraints(&zero); got != def {
		t.Errorf("resolveConstraints(&zero) = %+v, want DefaultConstraints", got)
	}
	if got := (*OptimizationContext)(nil).effectiveConstraints(); got != def {
		t.Errorf("nil OptimizationContext.effectiveConstraints() = %+v, want DefaultConstraints", got)
	}
	if got := (&OptimizationContext{}).effectiveConstraints(); got != def {
		t.Errorf("empty OptimizationContext.effectiveConstraints() = %+v, want DefaultConstraints", got)
	}
	if got := (&OptimizationContext{Constraints: &zero}).effectiveConstraints(); got != def {
		t.Errorf("zero-Constraints OptimizationContext.effectiveConstraints() = %+v, want DefaultConstraints", got)
	}
}

func TestExtendedAllowedGating(t *testing.T) {
	cases := []struct {
		name      string
		profile   delivery.PumpProfile
		autoBasal bool
		want      bool
	}{
		{"default_manual", delivery.DefaultProfile(), false, true},
		{"default_auto", delivery.DefaultProfile(), true, true},
		{"mdi_manual", delivery.MDI(), false, false},
		{"mdi_auto", delivery.MDI(), true, false},
		{"omnipod5_manual", delivery.Omnipod5(), false, true},
		{"omnipod5_auto", delivery.Omnipod5(), true, false},
		{"tandem_manual", delivery.TandemTSlim(), false, true},
		{"tandem_auto", delivery.TandemTSlim(), true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := NewPumpConstraints(tc.profile)
			if got := c.ExtendedAllowed(tc.autoBasal); got != tc.want {
				t.Errorf("%s: ExtendedAllowed(%v) = %v, want %v", tc.name, tc.autoBasal, got, tc.want)
			}
		})
	}
}

func TestDecodeMultiWaveAllowRapidDuringExtended(t *testing.T) {
	// Vector where preBolusMin = +15 (immSimMin = 15) and extendedStartMin = 0,
	// extendedDurMin = 60 ([0, 60)), creating a direct overlap when allowed.
	u := []float64{0.5, 1.0, 1.0, 0.0, 1.0, 0.5, 0.0}

	// Default profile: AllowRapidDuringExtended == true preserves overlap.
	defSched, _, _, _ := decodeMultiWaveWithConstraints(u, 10, 15, false, 0, DefaultConstraints(), false)
	if len(defSched.ExtendedWaves) != 1 || len(defSched.Boluses) < 1 {
		t.Fatalf("expected immediate + extended wave on default profile, got %+v", defSched)
	}
	defMealStart := defSched.EffectiveMealStartMin()
	defImmSim := defSched.Boluses[0].AtMin + defMealStart
	defWaveStart := defSched.ExtendedWaves[0].StartMin + defMealStart
	defWaveEnd := defWaveStart + defSched.ExtendedWaves[0].DurationMin
	if !(defImmSim > defWaveStart && defImmSim < defWaveEnd) {
		t.Fatalf("test fixture expected overlap on default profile: immSim=%d wave=[%d,%d)", defImmSim, defWaveStart, defWaveEnd)
	}

	// Omnipod 5 Manual Mode: AllowRapidDuringExtended == false eliminates overlap
	// by advancing extendedStartMin >= immSimMin.
	o5 := NewPumpConstraints(delivery.Omnipod5())
	o5Sched, _, _, _ := decodeMultiWaveWithConstraints(u, 10, 15, false, 0, o5, false)
	if len(o5Sched.ExtendedWaves) != 1 {
		t.Fatalf("Omnipod5 manual mode should still emit extended wave, got %+v", o5Sched)
	}
	assertNoRapidDuringExtended(t, "Omnipod5 manual decodeMultiWave", o5Sched)
	if o5Sched.ExtendedWaves[0].StartMin+o5Sched.EffectiveMealStartMin() < 15 {
		t.Errorf("expected Omnipod5 wave start >= 15 to avoid imm overlap, got %d",
			o5Sched.ExtendedWaves[0].StartMin+o5Sched.EffectiveMealStartMin())
	}

	// Edge case: AllowRapidDuringExtended == false AND StartDelayMax == 0
	// (wave cannot be delayed past t=0), so preBolusMin must be pulled back <= 0.
	noDelayProf := delivery.Omnipod5()
	noDelayProf.StartDelayMax = 0
	noDelaySched, _, _, _ := decodeMultiWaveWithConstraints(u, 10, 15, false, 0, NewPumpConstraints(noDelayProf), false)
	if len(noDelaySched.ExtendedWaves) != 1 {
		t.Fatalf("expected extended wave with StartDelayMax=0, got %+v", noDelaySched)
	}
	assertNoRapidDuringExtended(t, "AllowRapidDuringExtended=false StartDelayMax=0", noDelaySched)
}

func TestDecodersRespectNonDefaultProfiles(t *testing.T) {
	t.Run("MDI_decoders_0.5U_no_extended", func(t *testing.T) {
		mdi := NewPumpConstraints(delivery.MDI())
		uMW := []float64{0.5, 0.21, 0.45, 0.5, 0.13, 0.4, 0.3}
		sched, plan, _, breakdown := decodeMultiWaveWithConstraints(uMW, 30, 30, false, 0, mdi, false)
		if len(sched.ExtendedWaves) != 0 {
			t.Errorf("MDI decodeMultiWave produced extended waves: %+v", sched.ExtendedWaves)
		}
		if strings.Contains(breakdown, "Ext ") {
			t.Errorf("MDI breakdown should not contain extended wave: %q", breakdown)
		}
		for _, u := range allDoses(sched) {
			assertDoseStep(t, "MDI multiwave dose", u, 0.5)
		}
		assertDoseStep(t, "MDI multiwave plan imm", plan.ImmediateUnits, 0.5)
		assertDoseStep(t, "MDI multiwave plan del", plan.DelayedUnits, 0.5)

		uSplit := []float64{0.5, 0.21, 0.17, 0.3}
		sSched, sPlan, _, _ := decodeSplitBolusWithConstraints(uSplit, 600, 30, 30, false, mdi)
		if len(sSched.ExtendedWaves) != 0 {
			t.Errorf("MDI decodeSplitBolus produced extended waves: %+v", sSched.ExtendedWaves)
		}
		assertDoseStep(t, "MDI split imm", sPlan.ImmediateUnits, 0.5)
		assertDoseStep(t, "MDI split del", sPlan.DelayedUnits, 0.5)

		uBuckets := make([]float64, len(BucketTimes))
		for i := range uBuckets {
			uBuckets[i] = 0.043
		}
		bSched, _, _ := decodeBucketsWithConstraints(uBuckets, 30, 15, mdi)
		for _, b := range bSched.Boluses {
			assertDoseStep(t, "MDI bucket dose", b.Units, 0.5)
		}
	})

	t.Run("Omnipod5_0.05U_and_auto_mode_gating", func(t *testing.T) {
		o5 := NewPumpConstraints(delivery.Omnipod5())
		// Choose u[1] so 0.125 * 30 = 3.75 U (0.05 U step, not a 0.1 U multiple)
		// and u[2] so 0.002 * 30 = 0.06 -> snaps to 0.05 U (would be dropped by old <0.1 check).
		uSplit := []float64{0.5, 0.125, 0.002, 0.3}
		_, sPlan, _, sBreakdown := decodeSplitBolusWithConstraints(uSplit, 600, 30, 30, false, o5)
		if math.Abs(sPlan.ImmediateUnits-3.75) > 1e-9 {
			t.Errorf("Omnipod5 split imm = %.4f, want 3.75", sPlan.ImmediateUnits)
		}
		if math.Abs(sPlan.DelayedUnits-0.05) > 1e-9 {
			t.Errorf("Omnipod5 split del = %.4f, want 0.05 (sub-0.1U must not be dropped)", sPlan.DelayedUnits)
		}
		if !strings.Contains(sBreakdown, "3.75U") || !strings.Contains(sBreakdown, "0.05U") {
			t.Errorf("Omnipod5 split breakdown %q should preserve 0.05U precision", sBreakdown)
		}

		uMW := []float64{0.3, 0.125, 0.225, 0.42, 0.1, 0.5, 0.2}
		// Manual mode: extended wave allowed with 30-min duration step in [60, 240]
		manSched, _, _, _ := decodeMultiWaveWithConstraints(uMW, 30, 30, false, 0, o5, false)
		if len(manSched.ExtendedWaves) != 1 {
			t.Fatalf("Omnipod5 manual mode should emit 1 extended wave, got %+v", manSched.ExtendedWaves)
		}
		dur := manSched.ExtendedWaves[0].DurationMin
		if dur < 60 || dur > 240 || dur%30 != 0 {
			t.Errorf("Omnipod5 extended duration %d violates 30-min step in [60, 240]", dur)
		}
		for _, u := range allDoses(manSched) {
			assertDoseStep(t, "Omnipod5 manual dose", u, 0.05)
		}
		assertNoRapidDuringExtended(t, "Omnipod5 manual decode", manSched)

		// Auto mode: extended wave suppressed by AutoModeDisablesExtended
		autoSched, _, _, autoBreakdown := decodeMultiWaveWithConstraints(uMW, 30, 30, false, 0, o5, true)
		if len(autoSched.ExtendedWaves) != 0 {
			t.Errorf("Omnipod5 auto mode should suppress extended wave, got %+v", autoSched.ExtendedWaves)
		}
		if strings.Contains(autoBreakdown, "Ext ") {
			t.Errorf("Omnipod5 auto breakdown should not contain Ext: %q", autoBreakdown)
		}
		for _, u := range allDoses(autoSched) {
			assertDoseStep(t, "Omnipod5 auto dose", u, 0.05)
		}
	})

	t.Run("TandemTSlim_0.01U_and_15min_extended", func(t *testing.T) {
		ts := NewPumpConstraints(delivery.TandemTSlim())
		// 0.1243 * 30 = 3.729 -> 3.73 U; 0.0004 * 30 = 0.012 -> 0.01 U
		uSplit := []float64{0.5, 0.1243, 0.0004, 0.3}
		_, sPlan, _, sBreakdown := decodeSplitBolusWithConstraints(uSplit, 600, 30, 30, false, ts)
		if math.Abs(sPlan.ImmediateUnits-3.73) > 1e-9 {
			t.Errorf("Tandem split imm = %.4f, want 3.73", sPlan.ImmediateUnits)
		}
		if math.Abs(sPlan.DelayedUnits-0.01) > 1e-9 {
			t.Errorf("Tandem split del = %.4f, want 0.01", sPlan.DelayedUnits)
		}
		if !strings.Contains(sBreakdown, "3.73U") {
			t.Errorf("Tandem breakdown %q should preserve 0.01U precision", sBreakdown)
		}

		// Auto mode STILL allows extended waves on Tandem (AutoModeDisablesExtended == false).
		uMW := []float64{0.3, 0.1243, 0.2111, 0.42, 0.1, 0.5, 0.2}
		mwSched, _, _, _ := decodeMultiWaveWithConstraints(uMW, 30, 30, false, 0, ts, true)
		if len(mwSched.ExtendedWaves) != 1 {
			t.Fatalf("Tandem auto mode should allow extended wave, got %+v", mwSched.ExtendedWaves)
		}
		dur := mwSched.ExtendedWaves[0].DurationMin
		if dur < 60 || dur > 240 || dur%15 != 0 {
			t.Errorf("Tandem extended duration %d violates 15-min step in [60, 240]", dur)
		}
		for _, u := range allDoses(mwSched) {
			assertDoseStep(t, "Tandem multiwave dose", u, 0.01)
		}
	})

	t.Run("ProfileMaxBolusAndImmediateWindowEnforced", func(t *testing.T) {
		custom := delivery.DefaultProfile()
		custom.MaxBolusU = 8.0
		custom.ImmediateWindowMin = 30
		c := NewPumpConstraints(custom)

		uSplit := []float64{0.5, 1.0, 1.0, 0.0}
		sched, plan, _, _ := decodeSplitBolusWithConstraints(uSplit, 600, 30, 30, true, c)
		if sched.TotalUnits() > 8.0+1e-9 {
			t.Errorf("total dose %.2f exceeded profile MaxBolusU=8.0", sched.TotalUnits())
		}
		if plan.ImmediateUnits != 0 {
			t.Errorf("clampImmediate should force imm=0, got %.2f", plan.ImmediateUnits)
		}
		if plan.DelayMin < 30 {
			t.Errorf("clampImmediate should honor ImmediateWindowMin=30, got DelayMin=%d", plan.DelayMin)
		}
	})
}

func testPumpHistory(startBG float64) []TimeStep {
	history := make([]TimeStep, 24)
	for i := range history {
		history[i] = TimeStep{Timestamp: "2026-12-01T12:00:00Z", BGError: startBG}
	}
	return history
}

func testPumpModel(startBG float64, autoBasal bool) *stubbington.StubbingtonModel {
	m := tunedChampionModel(81.87, 0.75, 360.0, startBG)
	m.EnableAutoBasal = autoBasal
	return m
}

func TestOptimizersMDIProfile(t *testing.T) {
	const horizonMin = 600
	history := testPumpHistory(115)
	mdi := NewPumpConstraints(delivery.MDI())
	ctx := &OptimizationContext{Constraints: &mdi}

	// 1. Multi-wave CMA-ES: extended dimensions collapsed -> 0 extended dose, 0.5 U steps.
	mw := OptimizeBolusMultiWaveCMAESWithContext(
		testPumpModel(115, false), history, horizonMin, 30.0,
		75, 10, 25, 35, 5, 0, false, nil, ctx,
	)
	if len(mw.Schedule.ExtendedWaves) != 0 {
		t.Fatalf("MDI MultiWaveCMAES produced extended waves: %+v", mw.Schedule.ExtendedWaves)
	}
	if mw.TotalDose <= 0 {
		t.Fatalf("MDI MultiWaveCMAES expected positive dose for 75g meal, got %.2f", mw.TotalDose)
	}
	for _, b := range mw.Schedule.Boluses {
		assertDoseStep(t, "MDI MultiWaveCMAES bolus", b.Units, 0.5)
	}
	assertDoseStep(t, "MDI MultiWaveCMAES total", mw.TotalDose, 0.5)

	// 2. Split CMA-ES: 0 extended waves, 0.5 U stepped discrete boluses.
	split := OptimizeBolusSplitCMAESWithContext(
		testPumpModel(115, false), history, horizonMin, 30.0,
		75, 10, 25, 35, 5, 0, false, nil, ctx,
	)
	if len(split.Schedule.ExtendedWaves) != 0 {
		t.Fatalf("MDI SplitCMAES produced extended waves: %+v", split.Schedule.ExtendedWaves)
	}
	if split.TotalDose <= 0 {
		t.Fatalf("MDI SplitCMAES expected positive dose, got %.2f", split.TotalDose)
	}
	assertDoseStep(t, "MDI SplitCMAES imm", split.Plan.ImmediateUnits, 0.5)
	assertDoseStep(t, "MDI SplitCMAES del", split.Plan.DelayedUnits, 0.5)

	// 3. Buckets CMA-ES with MDI constraints: 0 extended waves, 0.5 U stepped buckets.
	bk := OptimizeBolusBucketsCMAESWithContext(
		testPumpModel(115, false), history, horizonMin, 30.0,
		75, 10, 25, 35, 5, 0, false, ctx,
	)
	if len(bk.Schedule.ExtendedWaves) != 0 {
		t.Fatalf("MDI BucketsCMAES produced extended waves: %+v", bk.Schedule.ExtendedWaves)
	}
	if bk.TotalDose <= 0 {
		t.Fatalf("MDI BucketsCMAES expected positive dose, got %.2f", bk.TotalDose)
	}
	for _, b := range bk.Schedule.Boluses {
		assertDoseStep(t, "MDI BucketsCMAES bolus", b.Units, 0.5)
	}

	// 4. Grid search with MDI constraints + tighter MaxBolusU cap.
	mdiCapped := delivery.MDI()
	mdiCapped.MaxBolusU = 8.0
	mdiCappedC := NewPumpConstraints(mdiCapped)
	gridPlan, _, _ := OptimizeBolusWithConfig(
		testPumpModel(115, false), history, horizonMin, 30.0,
		75, 10, 25, 35, 5, 0, false,
		GridSearchConfig{Constraints: &mdiCappedC},
	)
	gridTotal := gridPlan.ImmediateUnits + gridPlan.DelayedUnits
	if gridTotal <= 0 || gridTotal > 8.0+1e-9 {
		t.Errorf("MDI GridSearch total=%.2f out of (0, 8.0]", gridTotal)
	}
	assertDoseStep(t, "MDI GridSearch imm", gridPlan.ImmediateUnits, 0.5)
	assertDoseStep(t, "MDI GridSearch del", gridPlan.DelayedUnits, 0.5)
}

func TestOptimizersOmnipod5Profile(t *testing.T) {
	const horizonMin = 600
	history := testPumpHistory(115)
	o5 := NewPumpConstraints(delivery.Omnipod5())

	// 1. Automated mode via OptimizationContext.AutoBasalActive: extended suppressed, 0.05 U steps.
	autoCtx := &OptimizationContext{
		Constraints:     &o5,
		AutoBasalActive: true,
	}
	mwAuto := OptimizeBolusMultiWaveCMAESWithContext(
		testPumpModel(115, false), history, horizonMin, 30.0,
		204, 20, 81, 56, 5, 0, false, nil, autoCtx,
	)
	if len(mwAuto.Schedule.ExtendedWaves) != 0 {
		t.Errorf("Omnipod5 auto mode (optCtx.AutoBasalActive=true) must suppress extended waves, got %+v", mwAuto.Schedule.ExtendedWaves)
	}
	if mwAuto.TotalDose <= 0 {
		t.Fatalf("Omnipod5 auto mode expected positive dose, got %.2f", mwAuto.TotalDose)
	}
	for _, u := range allDoses(mwAuto.Schedule) {
		assertDoseStep(t, "Omnipod5 auto MultiWaveCMAES dose", u, 0.05)
	}

	// 2. Automated mode detected from StubbingtonModel.EnableAutoBasal == true.
	modelAutoCtx := &OptimizationContext{Constraints: &o5}
	mwModelAuto := OptimizeBolusMultiWaveCMAESWithContext(
		testPumpModel(115, true), history, horizonMin, 30.0,
		204, 20, 81, 56, 5, 0, false, nil, modelAutoCtx,
	)
	if len(mwModelAuto.Schedule.ExtendedWaves) != 0 {
		t.Errorf("Omnipod5 auto mode (model.EnableAutoBasal=true) must suppress extended waves, got %+v", mwModelAuto.Schedule.ExtendedWaves)
	}
	for _, u := range allDoses(mwModelAuto.Schedule) {
		assertDoseStep(t, "Omnipod5 model-auto MultiWaveCMAES dose", u, 0.05)
	}

	// 3. Manual mode (auto-basal off): extended waves allowed with 30-min steps,
	// 0.05 U dose steps, and no rapid bolus overlapping an active extended wave.
	manualCtx := &OptimizationContext{
		Constraints:     &o5,
		AutoBasalActive: false,
	}
	mwManual := OptimizeBolusMultiWaveCMAESWithContext(
		testPumpModel(115, false), history, horizonMin, 30.0,
		204, 20, 81, 56, 5, 0, false, nil, manualCtx,
	)
	if len(mwManual.Schedule.ExtendedWaves) == 0 {
		t.Errorf("Omnipod5 manual mode on high-fat/high-carb meal expected an extended wave, got %+v", mwManual.Schedule)
	}
	for _, w := range mwManual.Schedule.ExtendedWaves {
		if w.DurationMin < 60 || w.DurationMin > 240 || w.DurationMin%30 != 0 {
			t.Errorf("Omnipod5 manual extended duration %d violates 30-min step in [60, 240]", w.DurationMin)
		}
	}
	for _, u := range allDoses(mwManual.Schedule) {
		assertDoseStep(t, "Omnipod5 manual MultiWaveCMAES dose", u, 0.05)
	}
	assertNoRapidDuringExtended(t, "Omnipod5 manual MultiWaveCMAES", mwManual.Schedule)

	// 4. Split CMA-ES respects 0.05 U steps.
	splitO5 := OptimizeBolusSplitCMAESWithContext(
		testPumpModel(115, false), history, horizonMin, 30.0,
		75, 10, 25, 35, 5, 0, false, nil, autoCtx,
	)
	if splitO5.TotalDose <= 0 {
		t.Fatalf("Omnipod5 SplitCMAES expected positive dose, got %.2f", splitO5.TotalDose)
	}
	for _, u := range allDoses(splitO5.Schedule) {
		assertDoseStep(t, "Omnipod5 SplitCMAES dose", u, 0.05)
	}
}

func TestOptimizersTandemTSlimProfile(t *testing.T) {
	const horizonMin = 600
	history := testPumpHistory(115)
	ts := NewPumpConstraints(delivery.TandemTSlim())

	// Tandem Control-IQ keeps extended boluses enabled even with AutoBasalActive == true.
	ctx := &OptimizationContext{
		Constraints:     &ts,
		AutoBasalActive: true,
	}
	mw := OptimizeBolusMultiWaveCMAESWithContext(
		testPumpModel(115, false), history, horizonMin, 30.0,
		204, 20, 81, 56, 5, 0, false, nil, ctx,
	)
	if len(mw.Schedule.ExtendedWaves) == 0 {
		t.Fatalf("TandemTSlim on high-fat/high-carb meal expected extended wave, got %+v", mw.Schedule)
	}
	for _, w := range mw.Schedule.ExtendedWaves {
		if w.DurationMin < ts.ExtendedDurMin() || w.DurationMin > ts.ExtendedDurMax() || w.DurationMin%ts.ExtendedStepMin() != 0 {
			t.Errorf("TandemTSlim extended duration %d violates %d-min step in [%d, %d]",
				w.DurationMin, ts.ExtendedStepMin(), ts.ExtendedDurMin(), ts.ExtendedDurMax())
		}
		simStart := w.StartMin + mw.Schedule.EffectiveMealStartMin()
		if simStart < ts.StartDelayMin() || simStart > ts.StartDelayMax() || simStart%ts.StartDelayStepMin() != 0 {
			t.Errorf("TandemTSlim extended start %d violates %d-min step in [%d, %d]",
				simStart, ts.StartDelayStepMin(), ts.StartDelayMin(), ts.StartDelayMax())
		}
	}
	for _, u := range allDoses(mw.Schedule) {
		assertDoseStep(t, "TandemTSlim MultiWaveCMAES dose", u, 0.01)
	}

	split := OptimizeBolusSplitCMAESWithContext(
		testPumpModel(115, false), history, horizonMin, 30.0,
		75, 10, 25, 35, 5, 0, false, nil, ctx,
	)
	if split.TotalDose <= 0 {
		t.Fatalf("TandemTSlim SplitCMAES expected positive dose, got %.2f", split.TotalDose)
	}
	for _, u := range allDoses(split.Schedule) {
		assertDoseStep(t, "TandemTSlim SplitCMAES dose", u, 0.01)
	}
}
