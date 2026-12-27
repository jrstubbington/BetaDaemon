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
		{87.5, 0.0},         // below TargetBG (110) suspends to 0.0
		{109.9, 0.0},        // strictly below TargetBG (110) suspends to 0.0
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

	// Rising velocity increases delivery via 60-min predicted glucose from 15m CGM history.
	m.State[StateGcgm] = 140.0
	m.SeedCGMHistory(140.0, +1.0) // dGdt = +1.0 mg/dL/min -> gPred = 200
	steady := func(g float64) float64 {
		c := m.Clone().(*StubbingtonModel)
		c.State[StateGcgm] = g
		c.SeedCGMHistory(g, 0.0)
		return c.effectiveBasalRate(g)
	}
	if rising := m.effectiveBasalRate(140.0); rising <= steady(140.0) {
		t.Errorf("expected rising 15m G_cgm velocity to increase SmartAdjust delivery: rising=%.4f steady=%.4f", rising, steady(140.0))
	}

	// Active IOB dampens the surge above 1.0x adaptive.
	m.State[StateGcgm] = 200.0
	m.SeedCGMHistory(200.0, 0.0)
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
	// T2d_I50 plasma-I sub-Ib hepatic EGP disinhibition rebounds ~+3.0 mg/dL
	// (to ~112.98) when AutoBasal momentarily suspends at the 110.0 target cliff.
	if bg6h < 107.0 || bg6h > 114.0 {
		t.Fatalf("6h fasting BG with init=1.10 and SetAutoBasalConfig(1.50) = %.2f mg/dL, want in [107.0, 114.0]", bg6h)
	}
}

func TestEffectiveBasalSuspendsOnFalling15mCGMVelocity(t *testing.T) {
	m := NewStubbingtonModel(83.91, 110.0, 1.10, 360.0)
	m.EnableAutoBasal = true
	m.AutoBasalGain = 1.5
	m.AdaptiveBasalRateUHr = 1.25
	m.MaxAutoBasalRateUHr = 5.0
	m.AutoBasalUpsideCapMult = DefaultRolloutAutoBasalCapMult
	m.TargetBG = 110.0
	m.State[StateGcgm] = 115.0

	// Steady trajectory at BG=115 delivers above adaptive.
	m.SeedCGMHistory(115.0, 0.0)
	if steady := m.effectiveBasalRate(115.0); steady <= m.AdaptiveBasalRateUHr {
		t.Fatalf("expected steady BG=115 to deliver > %.2f U/hr, got %.4f", m.AdaptiveBasalRateUHr, steady)
	}

	// Incomplete history (< 4 samples / < 15m) falls back gracefully to dGdt = 0.0.
	m.CGMHistoryCount = 0
	m.CGMHistoryAccumMn = 0
	m.RecordCGMHistorySample(133.0)
	m.RecordCGMHistorySample(127.0)
	m.RecordCGMHistorySample(121.0)
	if partial := m.CGMVelocity15m(115.0); partial != 0.0 {
		t.Fatalf("expected 0.0 velocity with only 3 samples, got %.4f", partial)
	}

	// Completing the 4th 5-min sample (133, 127, 121, 115 => -1.2 mg/dL/min)
	// gives gPred = 115 + 60*(-1.2) = 43 <= 65 -> exact 0.0 U/hr suspend.
	m.RecordCGMHistorySample(115.0)
	if v := m.CGMVelocity15m(115.0); math.Abs(v-(-1.2)) > 1e-9 {
		t.Fatalf("expected 15m velocity -1.2, got %.6f", v)
	}
	if susp := m.effectiveBasalRate(115.0); susp != 0.0 {
		t.Fatalf("expected 0.0 U/hr suspend on falling 15m G_cgm (BG=115, slope=-1.2), got %.4f", susp)
	}

	// SeedCGMHistory(115.0, -1.2) produces the exact same 0.0 U/hr suspend.
	m.SeedCGMHistory(115.0, -1.2)
	if susp := m.effectiveBasalRate(115.0); susp != 0.0 {
		t.Fatalf("expected 0.0 U/hr suspend via SeedCGMHistory, got %.4f", susp)
	}

	// Even when G_plasma sits artificially +10 mg/dL above G_cgm (old EnKF bias),
	// causal 15m G_cgm velocity ignores (G_plasma - G_cgm)/TauCGM and still suspends.
	m.State[StateGcgm] = 115.0
	if susp := m.effectiveBasalRate(125.0); susp != 0.0 {
		t.Fatalf("expected 0.0 U/hr suspend even with +10 mg/dL G_plasma-G_cgm gap (gPred=53<=65), got %.4f", susp)
	}
}

func TestCGMHistoryPreservedAcrossClone(t *testing.T) {
	m := NewStubbingtonModel(83.91, 110.0, 1.10, 360.0)
	m.CGMHistoryCount = 0
	m.CGMHistoryAccumMn = 0
	for _, bg := range []float64{160.0, 154.0, 148.0, 142.0} {
		m.RecordCGMHistorySample(bg)
	}
	m.CGMHistoryAccumMn = 2.0

	clone := m.Clone().(*StubbingtonModel)
	if clone.CGMHistoryCount != m.CGMHistoryCount || clone.CGMHistory5m != m.CGMHistory5m || clone.CGMHistoryAccumMn != m.CGMHistoryAccumMn {
		t.Fatalf("clone did not preserve CGM history: orig=%v/%d/%.1f clone=%v/%d/%.1f",
			m.CGMHistory5m, m.CGMHistoryCount, m.CGMHistoryAccumMn,
			clone.CGMHistory5m, clone.CGMHistoryCount, clone.CGMHistoryAccumMn)
	}
	if math.Abs(clone.CGMVelocity15m(140.0)-m.CGMVelocity15m(140.0)) > 1e-12 {
		t.Fatalf("clone velocity diverged from original")
	}

	// Mutating the clone's history must not affect the original.
	clone.SeedCGMHistory(250.0, +2.0)
	if m.CGMHistory5m[0] != 160.0 || m.CGMHistory5m[3] != 142.0 || m.CGMHistoryAccumMn != 2.0 {
		t.Fatalf("mutating clone corrupted original CGM history: %v accum=%.1f", m.CGMHistory5m, m.CGMHistoryAccumMn)
	}
}

func TestEffectiveBasalSuspendsBelowDynamicTargetBG(t *testing.T) {
	m := NewStubbingtonModel(83.91, 110.0, 1.10, 360.0)
	m.EnableAutoBasal = true
	m.AutoBasalGain = 1.5
	m.AdaptiveBasalRateUHr = 1.25
	m.MaxAutoBasalRateUHr = 5.0
	m.AutoBasalUpsideCapMult = DefaultRolloutAutoBasalCapMult

	// TargetBG = 110: falling BG=120 at -0.25 mg/dL/min gives gPred=105 < 110 -> 0.0 U/hr.
	m.TargetBG = 110.0
	m.State[StateGcgm] = 120.0
	m.SeedCGMHistory(120.0, -0.25)
	if got := m.effectiveBasalRate(120.0); got != 0.0 {
		t.Fatalf("TargetBG=110 with gPred=105: got %.4f, want 0.0", got)
	}
	m.State[StateGcgm] = 110.0
	m.SeedCGMHistory(110.0, 0.0)
	if got := m.effectiveBasalRate(110.0); math.Abs(got-1.25) > 1e-9 {
		t.Fatalf("TargetBG=110 with flat gPred=110: got %.6f, want 1.25", got)
	}

	// Raising TargetBG to 130 moves the suspend cutoff dynamically to 130.
	m.TargetBG = 130.0
	m.State[StateGcgm] = 125.0
	m.SeedCGMHistory(125.0, 0.0)
	if got := m.effectiveBasalRate(125.0); got != 0.0 {
		t.Fatalf("TargetBG=130 with flat gPred=125: got %.4f, want 0.0", got)
	}
	m.State[StateGcgm] = 130.0
	m.SeedCGMHistory(130.0, 0.0)
	if got := m.effectiveBasalRate(130.0); math.Abs(got-1.25) > 1e-9 {
		t.Fatalf("TargetBG=130 with flat gPred=130: got %.6f, want 1.25", got)
	}

	// TargetBG <= 0 safely falls back to 110.0.
	m.TargetBG = 0.0
	m.State[StateGcgm] = 105.0
	m.SeedCGMHistory(105.0, 0.0)
	if got := m.effectiveBasalRate(105.0); got != 0.0 {
		t.Fatalf("TargetBG=0 fallback with flat gPred=105: got %.4f, want 0.0", got)
	}
	m.State[StateGcgm] = 110.0
	m.SeedCGMHistory(110.0, 0.0)
	if got := m.effectiveBasalRate(110.0); math.Abs(got-1.25) > 1e-9 {
		t.Fatalf("TargetBG=0 fallback with flat gPred=110: got %.6f, want 1.25", got)
	}
}
