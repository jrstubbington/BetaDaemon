package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestEffectiveBasalRateCurve(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.20, 360.0)
	m.AutoBasalGain = 1.5
	m.AdaptiveBasalRateUHr = 1.25
	m.MaxAutoBasalRateUHr = 6.0
	m.TargetBG = 110.0

	// Disabled or non-positive AutoBasalGain returns BasalRateUHr flat.
	m.EnableAutoBasal = false
	for _, g := range []float64{50, 82.5, 110, 250, 600} {
		if got := m.effectiveBasalRate(g); got != 1.20 {
			t.Fatalf("EnableAutoBasal=false @ G=%.1f: got %.4f, want 1.20", g, got)
		}
	}

	m.EnableAutoBasal = true
	m.AutoBasalGain = 0.0
	if got := m.effectiveBasalRate(300); got != 1.20 {
		t.Fatalf("AutoBasalGain=0 @ G=300: got %.4f, want 1.20", got)
	}

	// Explicit OP5 state overrides.
	m.AutoBasalGain = 1.5
	m.OP5StateOverride = "manual"
	if got := m.effectiveBasalRate(300); got != 1.20 {
		t.Errorf("OP5StateOverride=manual: got %.4f, want 1.20", got)
	}
	m.OP5StateOverride = "automated_suspend"
	if got := m.effectiveBasalRate(300); got != 0.0 {
		t.Errorf("OP5StateOverride=automated_suspend: got %.4f, want 0.0", got)
	}
	m.OP5StateOverride = "automated_max"
	// min(4 * 1.25, 6.0) = 5.0
	if got := m.effectiveBasalRate(110); math.Abs(got-5.0) > 1e-12 {
		t.Errorf("OP5StateOverride=automated_max (cap 6.0): got %.4f, want 5.0", got)
	}
	m.MaxAutoBasalRateUHr = 3.5
	if got := m.effectiveBasalRate(110); math.Abs(got-3.5) > 1e-12 {
		t.Errorf("OP5StateOverride=automated_max (cap 3.5): got %.4f, want 3.5", got)
	}

	// Reset to automated SmartAdjust curve (steady state: StateGcgm == G so dGdt == 0, IOB == 0).
	m.OP5StateOverride = ""
	m.MaxAutoBasalRateUHr = 6.0
	cases := []struct {
		bg   float64
		want float64
	}{
		{50.0, 0.0},
		{65.0, 0.0},
		{87.5, 1.25 * 0.5},  // halfway between 65 and 110
		{110.0, 1.25 * 1.0}, // at target
		{180.0, 1.25 * 2.5}, // 1 + 3*(70/140) = 2.5
		{250.0, 1.25 * 4.0}, // 1 + 3*(140/140) = 4.0 -> 5.0 <= 6.0
		{400.0, 5.0},        // capped at min(4*adaptive, maxCap) = 5.0
	}
	for _, tc := range cases {
		m.State[StateGcgm] = tc.bg
		got := m.effectiveBasalRate(tc.bg)
		if math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("G=%.1f (steady, IOB=0): got %.6f, want %.6f", tc.bg, got, tc.want)
		}
	}

	// Rising velocity increases delivery via 60-min predicted glucose.
	m.State[StateGcgm] = 132.0 // dGdt = (140-132)/tauCGM = +1.0 mg/dL/min -> gPred = 200
	steady := func(g float64) float64 {
		c := m.Clone().(*StubbingtonModel)
		c.State[StateGcgm] = g
		return c.effectiveBasalRate(g)
	}
	if rising := m.effectiveBasalRate(140.0); rising <= steady(140.0) {
		t.Errorf("expected rising dG/dt to increase SmartAdjust delivery: rising=%.4f steady=%.4f", rising, steady(140.0))
	}

	// Active IOB dampens the surge above 1.0x adaptive.
	m.State[StateGcgm] = 200.0
	noIOB := m.effectiveBasalRate(200.0)
	m.AddInsulin(4.0)
	withIOB := m.effectiveBasalRate(200.0)
	if withIOB >= noIOB || withIOB <= m.AdaptiveBasalRateUHr {
		t.Errorf("expected active IOB to dampen surge into (%.2f, %.2f), got %.2f", m.AdaptiveBasalRateUHr, noIOB, withIOB)
	}

	// automated_max also honors active IOB dampening (IOB=0 returns ceiling; IOB>0 drops strictly below ceiling).
	m.OP5StateOverride = "automated_max"
	dampMax := m.effectiveBasalRate(200.0)
	if dampMax >= 5.0 || dampMax <= m.AdaptiveBasalRateUHr {
		t.Errorf("expected automated_max with 4U IOB to dampen into (%.2f, 5.00), got %.2f", m.AdaptiveBasalRateUHr, dampMax)
	}
}

func TestAutoBasalFastingEquilibriumStaysFlat(t *testing.T) {
	m := NewStubbingtonModel(83.91, 110.0, 1.10, 360.0)
	m.EnableAutoBasal = true
	m.AutoBasalGain = 1.5
	m.SetAutoBasalConfig(1.50, 6.0, 110.0)
	scratch := solver.NewScratchBuffer(NumStates)
	for min := 0; min < 360; min++ {
		next := solver.IntegrateFast(0, m.GetStateVector(), 1.0, m.EquationsInto, scratch)
		m.SetStateVector(next)
	}
	bg6h := m.GetBG()
	if bg6h < 108.0 || bg6h > 112.0 {
		t.Fatalf("6h fasting BG with init=1.10 and SetAutoBasalConfig(1.50) = %.2f mg/dL, want in [108.0, 112.0]", bg6h)
	}
}
