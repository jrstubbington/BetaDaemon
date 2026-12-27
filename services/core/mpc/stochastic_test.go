package mpc

import (
	"math"
	"os"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
)

func TestBGRIRiskSmoothnessAndAsymmetry(t *testing.T) {
	// Zero risk inside target range [90, 120]
	for _, bg := range []float64{90.0, 100.0, 110.0, 120.0} {
		hypo, hyper := EvaluateRiskComponents([]float64{bg})
		if hypo != 0 || hyper != 0 {
			t.Errorf("BG=%.1f should incur zero risk, got hypo=%.6f hyper=%.6f", bg, hypo, hyper)
		}
	}

	// C0 continuity across 70.0 mg/dL (no discontinuous step jump)
	hBelow, _ := EvaluateRiskComponents([]float64{69.99})
	hAbove, _ := EvaluateRiskComponents([]float64{70.01})
	if math.Abs(hBelow-hAbove) > 0.01*hAbove {
		t.Errorf("discontinuous jump across 70 mg/dL: 69.99=%.2f vs 70.01=%.2f", hBelow, hAbove)
	}

	// Steep nonlinear escalation below 70 mg/dL and strong asymmetry vs hyperglycemia
	c70, _ := EvaluateRiskComponents([]float64{70.0})
	c60, _ := EvaluateRiskComponents([]float64{60.0})
	c50, _ := EvaluateRiskComponents([]float64{50.0})
	if c60 <= 3.0*c70 || c50 <= 3.0*c60 {
		t.Errorf("expected steep hypo escalation: c70=%.1f c60=%.1f c50=%.1f", c70, c60, c50)
	}
	_, c140 := EvaluateRiskComponents([]float64{140.0})
	if c70 <= 10.0*c140 {
		t.Errorf("expected strong hypo asymmetry: risk(70)=%.1f vs risk(140)=%.1f", c70, c140)
	}

	// Finite down to extreme low BG = 5 mg/dL
	c5, _ := EvaluateRiskComponents([]float64{5.0})
	if math.IsNaN(c5) || math.IsInf(c5, 0) || c5 <= c50 {
		t.Errorf("invalid extreme hypo risk at BG=5: %.2f", c5)
	}
}

func TestStateAwarePreBolusLimits(t *testing.T) {
	// Baseline BG=145 without context allows 30 min
	if base := MaxSafePreBolusMin(145.0); base != 30 {
		t.Fatalf("MaxSafePreBolusMin(145) = %d, want 30", base)
	}

	// Uncertain, falling, active IOB, stale fingerstick, high-fat soup (29C/21F)
	ctxRisky := &OptimizationContext{
		EstLowBG:           134.0,
		ActiveIOB:          0.96,
		BGSlopeMgDlMin:     -0.25,
		MinutesSinceLastBG: 31.0,
	}
	riskyPB := MaxSafePreBolusForContext(145.0, ctxRisky, 29.0, 21.0, 55.0)
	if riskyPB >= 20 {
		t.Errorf("expected state-aware pre-bolus for risky high-fat meal to drop < 20m, got %dm", riskyPB)
	}

	// High BG (195), steady, 0 IOB, fresh reading, low-fat fast meal stays generous (20-40m)
	ctxCleanHigh := &OptimizationContext{
		EstLowBG:           185.0,
		ActiveIOB:          0.0,
		BGSlopeMgDlMin:     0.1,
		MinutesSinceLastBG: 3.0,
	}
	highPB := MaxSafePreBolusForContext(195.0, ctxCleanHigh, 45.0, 3.0, 70.0)
	if highPB < 25 || highPB > 40 {
		t.Errorf("expected generous pre-bolus [25, 40]m for steady high BG low-fat meal, got %dm", highPB)
	}
}

func TestStochasticCVaRMPCReducesRiskUnderUncertainty(t *testing.T) {
	history := make([]TimeStep, 24)
	for i := range history {
		history[i] = TimeStep{Timestamp: "2026-12-02T22:00:00Z", BGError: 145.0}
	}

	nominal := tunedChampionModel(81.87, 1.05, 360.0, 145.0)

	// Build a 5-member ensemble with wide ±20 mg/dL BG spread and ISM diversity
	specs := []struct {
		bgOffset  float64
		ismScale  float64
		carbScale float64
	}{
		{-20.0, 1.18, 0.85},
		{-10.0, 1.10, 0.92},
		{0.0, 1.00, 1.00},
		{+10.0, 0.90, 1.08},
		{+20.0, 0.82, 1.15},
	}
	ensemble := make([]EnsembleMember, len(specs))
	for i, sp := range specs {
		m := tunedChampionModel(81.87, 1.05, 360.0, 145.0+sp.bgOffset)
		m.SetOnlineISM(m.Params.ISM * sp.ismScale)
		ensemble[i] = EnsembleMember{
			Model:     m,
			CarbScale: sp.carbScale,
		}
	}

	// Deterministic optimization (optCtx = nil)
	detRes := OptimizeBolusMultiWaveCMAESWithContext(
		nominal.Clone(), history, 600, 30.0, 29.0, 4.0, 21.0, 16.0, 3.0, 55.0, false, nil, nil,
	)

	// Stochastic CVaR-MPC optimization with wide uncertainty
	optCtx := &OptimizationContext{
		Ensemble:           ensemble,
		EstLowBG:           125.0,
		ActiveIOB:          0.95,
		BGSlopeMgDlMin:     -0.30,
		MinutesSinceLastBG: 30.0,
		UsePlasmaBG:        true,
		CVaRLambda:         0.65,
	}
	t0 := time.Now()
	stochRes := OptimizeBolusMultiWaveCMAESWithContext(
		nominal.Clone(), history, 600, 30.0, 29.0, 4.0, 21.0, 16.0, 3.0, 55.0, false, nil, optCtx,
	)
	elapsed := time.Since(t0)

	if elapsed.Milliseconds() >= 3000 {
		if os.Getenv("CI") == "" {
			t.Errorf("Stochastic CVaR-MPC took %dms, expected < 3000ms", elapsed.Milliseconds())
		} else {
			t.Logf("CI: skipping strict latency check (elapsed %v, threshold %v)", elapsed, 3000*time.Millisecond)
		}
	}
	if stochRes.Plan.PreBolusMin > detRes.Plan.PreBolusMin && stochRes.Plan.ImmediateUnits >= detRes.Plan.ImmediateUnits {
		t.Errorf("expected Stochastic CVaR-MPC to shorten pre-bolus or reduce immediate dose under uncertainty: stoch=%+v vs det=%+v",
			stochRes.Plan, detRes.Plan)
	}
	if stochRes.Plan.PreBolusMin >= 20 {
		t.Errorf("expected Stochastic CVaR-MPC pre-bolus < 20m under wide uncertainty & fat, got %dm", stochRes.Plan.PreBolusMin)
	}
	if stochRes.TotalDose <= 0 {
		t.Errorf("expected positive bolus recommendation, got %.2fU", stochRes.TotalDose)
	}
}

func TestDoseScheduleWithMealDelayPreservesInsulinTiming(t *testing.T) {
	base := DoseSchedule{
		MealStartMin: 15,
		Boluses: []DiscreteBolus{
			{AtMin: -15, Units: 3.0},
			{AtMin: 30, Units: 1.0},
		},
		ExtendedWaves: []ExtendedWave{
			{StartMin: 0, DurationMin: 120, TotalUnits: 1.5},
		},
	}

	// Delaying meal onset by +10m preserves absolute simulation delivery clocks.
	late := base.WithMealDelay(10)
	if got := late.EffectiveMealStartMin(); got != 25 {
		t.Fatalf("late.EffectiveMealStartMin() = %d, want 25", got)
	}
	if b0 := late.Boluses[0].AtMin + late.EffectiveMealStartMin(); b0 != 0 {
		t.Errorf("late bolus 0 sim-time = %d, want 0", b0)
	}
	if b1 := late.Boluses[1].AtMin + late.EffectiveMealStartMin(); b1 != 45 {
		t.Errorf("late bolus 1 sim-time = %d, want 45", b1)
	}
	if w0 := late.ExtendedWaves[0].StartMin + late.EffectiveMealStartMin(); w0 != 15 {
		t.Errorf("late wave 0 sim-time = %d, want 15", w0)
	}
	// Original slices must not be mutated.
	if base.Boluses[0].AtMin != -15 || base.ExtendedWaves[0].StartMin != 0 {
		t.Fatalf("WithMealDelay mutated base schedule slices: boluses=%+v waves=%+v", base.Boluses, base.ExtendedWaves)
	}

	// Earlier meal (-5m) reduces meal start cleanly while preserving insulin sim-times.
	early := base.WithMealDelay(-5)
	if got := early.EffectiveMealStartMin(); got != 10 {
		t.Fatalf("early.EffectiveMealStartMin() = %d, want 10", got)
	}
	if b0 := early.Boluses[0].AtMin + early.EffectiveMealStartMin(); b0 != 0 {
		t.Errorf("early bolus 0 sim-time = %d, want 0", b0)
	}
	if b1 := early.Boluses[1].AtMin + early.EffectiveMealStartMin(); b1 != 45 {
		t.Errorf("early bolus 1 sim-time = %d, want 45", b1)
	}
	if w0 := early.ExtendedWaves[0].StartMin + early.EffectiveMealStartMin(); w0 != 15 {
		t.Errorf("early wave 0 sim-time = %d, want 15", w0)
	}

	// Negative jitter exceeding MealStartMin clamps EffectiveMealStartMin to 0.
	base10 := DoseSchedule{
		MealStartMin: 10,
		Boluses:      []DiscreteBolus{{AtMin: -10, Units: 2.0}},
	}
	clamped := base10.WithMealDelay(-20)
	if got := clamped.EffectiveMealStartMin(); got != 0 {
		t.Fatalf("clamped.EffectiveMealStartMin() = %d, want 0", got)
	}
	if clamped.Boluses[0].AtMin != 0 {
		t.Errorf("clamped bolus AtMin = %d, want 0", clamped.Boluses[0].AtMin)
	}

	// Zero pre-bolus delayed by +10m pushes bolus offset to -10 (sim-time 0).
	zeroPB := DoseSchedule{
		MealStartMin: 0,
		Boluses:      []DiscreteBolus{{AtMin: 0, Units: 2.0}},
	}
	delayedZero := zeroPB.WithMealDelay(10)
	if got := delayedZero.EffectiveMealStartMin(); got != 10 {
		t.Fatalf("delayedZero.EffectiveMealStartMin() = %d, want 10", got)
	}
	if delayedZero.Boluses[0].AtMin != -10 {
		t.Errorf("delayedZero bolus AtMin = %d, want -10", delayedZero.Boluses[0].AtMin)
	}
	if simT := delayedZero.Boluses[0].AtMin + delayedZero.EffectiveMealStartMin(); simT != 0 {
		t.Errorf("delayedZero bolus sim-time = %d, want 0", simT)
	}
}

func TestMealDelayJitterPricesLateMealHypoRisk(t *testing.T) {
	history := make([]TimeStep, 24)
	for i := range history {
		history[i] = TimeStep{Timestamp: "2026-12-02T22:00:00Z", BGError: 135.0}
	}

	specs := []struct {
		bgOffset  float64
		ismScale  float64
		carbScale float64
		jitter    int
	}{
		{-15.0, 1.15, 0.88, 25},
		{-7.0, 1.08, 0.94, 15},
		{0.0, 1.00, 1.00, 0},
		{+7.0, 0.92, 1.06, 0},
		{+15.0, 0.85, 1.12, -5},
	}

	buildEnsemble := func(withJitter bool) []EnsembleMember {
		ens := make([]EnsembleMember, len(specs))
		for i, sp := range specs {
			m := tunedChampionModel(81.87, 1.05, 360.0, 135.0+sp.bgOffset)
			// 2026-12-02T22:00:00Z is 16:00 CST; set explicitly so AdvanceWallClock
			// does not wrap the unset -1 sentinel past 0.0 into the 01:30 AM sleep nadir.
			m.SetWallClockHour(16.0)
			// 16:00 CST represents a nominal daytime-primed state (primingMult ≈ 0.96x)
			// rather than a cold-start overnight fast.
			m.State[stubbington.StateEndoFFA] = 0.5
			m.SetOnlineISM(m.Params.ISM * sp.ismScale)
			j := 0
			if withJitter {
				j = sp.jitter
			}
			ens[i] = EnsembleMember{
				Model:              m,
				CarbScale:          sp.carbScale,
				MealDelayJitterMin: j,
			}
		}
		return ens
	}

	noJitterEns := buildEnsemble(false)
	jitterEns := buildEnsemble(true)

	nominal := tunedChampionModel(81.87, 1.05, 360.0, 135.0)
	nominal.SetWallClockHour(16.0)
	nominal.State[stubbington.StateEndoFFA] = 0.5
	residuals := make([]float64, 121)

	// SubQ-2b Fiasp timing (t_max(I) ≈ 31.4 min, t_max(Uid) ≈ 53.3 min):
	// with EstLowBG=130.0 (maxPre=30m) and a +25m late-meal delay (30m + 25m = 55m),
	// insulin action aligns right at peak Uid (53.3m) before carbs arrive, exposing pre-meal hypo risk.
	aggressiveSched := DoseSchedule{
		MealStartMin: 30,
		Boluses:      []DiscreteBolus{{AtMin: -30, Units: 6.0}},
	}

	noJitterCtx := &OptimizationContext{
		Ensemble:           noJitterEns,
		EstLowBG:           130.0,
		ActiveIOB:          0.0,
		BGSlopeMgDlMin:     0.0,
		MinutesSinceLastBG: 5.0,
		UsePlasmaBG:        true,
		CVaRLambda:         0.65,
	}
	jitterCtx := &OptimizationContext{
		Ensemble:           jitterEns,
		EstLowBG:           130.0,
		ActiveIOB:          0.0,
		BGSlopeMgDlMin:     0.0,
		MinutesSinceLastBG: 5.0,
		UsePlasmaBG:        true,
		CVaRLambda:         0.65,
	}

	costNoJitter := parallelEvaluateSchedulesWithContext(
		[]DoseSchedule{aggressiveSched}, nil, nominal.Clone(), 600, residuals,
		60.0, 15.0, 5.0, 10.0, 2.0, 70.0, noJitterCtx,
	)[0]
	costWithJitter := parallelEvaluateSchedulesWithContext(
		[]DoseSchedule{aggressiveSched}, nil, nominal.Clone(), 600, residuals,
		60.0, 15.0, 5.0, 10.0, 2.0, 70.0, jitterCtx,
	)[0]

	if costWithJitter <= costNoJitter {
		t.Errorf("expected meal-delay jitter to strictly raise cost of aggressive 30m pre-bolus: withJitter=%.1f <= noJitter=%.1f",
			costWithJitter, costNoJitter)
	}

	noJitterRes := OptimizeBolusMultiWaveCMAESWithContext(
		nominal.Clone(), history, 600, 30.0, 60.0, 15.0, 5.0, 10.0, 2.0, 70.0, false, nil, noJitterCtx,
	)
	jitterRes := OptimizeBolusMultiWaveCMAESWithContext(
		nominal.Clone(), history, 600, 30.0, 60.0, 15.0, 5.0, 10.0, 2.0, 70.0, false, nil, jitterCtx,
	)

	t.Logf("Meal-delay jitter test: costNoJitter=%.1f costWithJitter=%.1f | noJitter=%+v | jitter=%+v",
		costNoJitter, costWithJitter, noJitterRes.Plan, jitterRes.Plan)

	if jitterRes.TotalDose <= 0 {
		t.Errorf("expected positive bolus dose with jitter, got %.2fU", jitterRes.TotalDose)
	}
	if (jitterRes.Plan.PreBolusMin > noJitterRes.Plan.PreBolusMin && jitterRes.Plan.ImmediateUnits > noJitterRes.Plan.ImmediateUnits+0.1) ||
		(jitterRes.Plan.PreBolusMin == noJitterRes.Plan.PreBolusMin && jitterRes.Plan.ImmediateUnits > noJitterRes.Plan.ImmediateUnits+0.1) {
		t.Errorf("expected jittered CVaR-MPC to pick <= pre-bolus or <= immediate dose: jitter=%+v vs noJitter=%+v",
			jitterRes.Plan, noJitterRes.Plan)
	}
}
