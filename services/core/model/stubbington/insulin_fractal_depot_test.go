package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestFractalDepotSlowdownIsOneSidedAndExact(t *testing.T) {
	ctx := &StepContext{BW: 81.87}

	evalOutflowRate := func(units float64, enableLegacyDepot bool) (kDiffEff, kDissocEff float64) {
		m := NewStubbingtonModel(ctx.BW, 110.0, 1.1, 360.0)
		m.Insulin.EnableDepotPenalty = enableLegacyDepot
		m.Insulin.Kdeg = 0.0
		// Zero SC states so totalDepot equals the exact test payload with niaRatio=1.0.
		for _, idx := range []int{StateT1, StateT2, StateT3, StateT4, StateT5, StateTLymph, StateNia} {
			m.State[idx] = 0.0
		}
		m.AddInsulin(units)
		_, derivs := m.Insulin.ComputeDerivatives(m.State, ctx, 0.0)
		kDiffEff = -derivs[StateT4] / m.State[StateT4]
		kDissocEff = -derivs[StateT1] / m.State[StateT1]
		return kDiffEff, kDissocEff
	}

	// Below or at 3.0U (18,000 pmol): exact 1.0x parity with FiaspKtr.
	for _, u := range []float64{1.0, 1.5, 2.5, 3.0} {
		kDiff, kDissoc := evalOutflowRate(u, false)
		if math.Abs(kDiff-0.040545) > 1e-9 || math.Abs(kDissoc-0.040545) > 1e-9 {
			t.Errorf("%.1fU: expected unpenalized k=0.040545, got kDiff=%.8f kDissoc=%.8f", u, kDiff, kDissoc)
		}
	}

	// Above 3.0U: exact power-law scaling (depot / 3.0)^(alpha - 1).
	for _, tc := range []struct {
		units float64
		want  float64
	}{
		{5.0, math.Pow(5.0/3.0, -(1.0 - FractalDepotAlpha))},
		{10.0, math.Pow(10.0/3.0, -(1.0 - FractalDepotAlpha))},
	} {
		kDiff, kDissoc := evalOutflowRate(tc.units, false)
		wantRate := 0.040545 * tc.want
		if math.Abs(kDiff-wantRate) > 1e-9 || math.Abs(kDissoc-wantRate) > 1e-9 {
			t.Errorf("%.1fU: expected rate=%.8f (factor=%.4f), got kDiff=%.8f kDissoc=%.8f",
				tc.units, wantRate, tc.want, kDiff, kDissoc)
		}
	}

	// Legacy EnableDepotPenalty=true must NOT double-penalize with fractal scaling.
	kDiffLeg, _ := evalOutflowRate(10.0, true)
	excessU := (10.0*6000.0 - 18000.0) / 6000.0
	wantLegacy := 0.040545 / (1.0 + 0.11*excessU)
	if math.Abs(kDiffLeg-wantLegacy) > 1e-9 {
		t.Errorf("EnableDepotPenalty=true at 10U: expected pure legacy rate=%.8f, got %.8f (double-penalized?)",
			wantLegacy, kDiffLeg)
	}
}

func TestFractalDepotConservesSCMassUnderLargeBolus(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	m.Insulin.Kdeg = 0.0
	// Zero SC compartments and basal so all delivered insulin must exit via RaI.
	for _, idx := range []int{StateT1, StateT2, StateT3, StateT4, StateT5, StateTLymph, StateNia} {
		m.State[idx] = 0.0
	}
	m.BasalRateUHr = 0.0
	m.EnableAutoBasal = false
	m.AddInsulin(10.0)
	const initialPmol = 60000.0

	scr := solver.NewScratchBuffer(NumStates)
	var absorbedPmol float64
	ctx := &StepContext{BW: m.Params.BW}
	for min := 0; min < 720; min++ {
		out, _ := m.Insulin.ComputeDerivatives(m.State, ctx, 0.0)
		absorbedPmol += out.RaI * m.Params.BW
		next := solver.IntegrateFast(0, m.State, 1.0, m.EquationsInto, scr)
		copy(m.State, next)
	}
	remaining := m.State[StateT1] + m.State[StateT2] + m.State[StateT3] +
		m.State[StateT4] + m.State[StateT5] + m.State[StateTLymph]
	total := absorbedPmol + remaining
	if math.Abs(total-initialPmol) > 0.02*initialPmol {
		t.Errorf("SC mass balance drift: absorbed=%.1f + remaining=%.1f = %.1f (want %.1f)",
			absorbedPmol, remaining, total, initialPmol)
	}
	if remaining > 0.02*initialPmol {
		t.Errorf("expected >98%% of 10U bolus absorbed within 12h, remaining=%.1f pmol", remaining)
	}
}
