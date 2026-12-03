package mpc

import (
	"math"
	"testing"
	"time"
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
		t.Errorf("Stochastic CVaR-MPC took %dms, expected < 3000ms", elapsed.Milliseconds())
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
