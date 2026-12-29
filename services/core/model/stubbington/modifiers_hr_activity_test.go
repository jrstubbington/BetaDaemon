package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestClampRestingHRBPM(t *testing.T) {
	cases := []struct {
		name string
		in   float64
		want float64
	}{
		{"zero_default", 0, DefaultRestingHRBPM},
		{"negative_default", -5, DefaultRestingHRBPM},
		{"nan_default", math.NaN(), DefaultRestingHRBPM},
		{"inf_default", math.Inf(1), DefaultRestingHRBPM},
		{"below_min_clamped", 40, MinRestingHRBPM},
		{"at_min", 50, 50},
		{"interior", 66, 66},
		{"at_max", 90, 90},
		{"above_max_clamped", 110, MaxRestingHRBPM},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClampRestingHRBPM(tc.in); got != tc.want {
				t.Fatalf("ClampRestingHRBPM(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestEffectiveActivityLevelHRBridge(t *testing.T) {
	cases := []struct {
		name     string
		stepRate float64
		hrBPM    float64
		rHR      float64
		want     float64
		tol      float64
	}{
		{"hr_zero_rest", 0, 0, 68, 0, 0},
		{"hr_zero_steps_only", 60, 0, 68, 0.5, 0},
		{"hr_zero_steps_capped", 180, 0, 68, 1.0, 0},
		{"hr_negative_ignored", 30, -10, 68, 0.25, 0},
		{"hr_nan_ignored", 30, math.NaN(), 68, 0.25, 0},
		{"deadband_exact", 0, 68 + 15, 68, 0, 1e-12},
		{"deadband_below", 0, 79, 68, 0, 1e-12},
		{"half_scale", 0, 68 + 15 + 20, 68, 0.75 * 0.5, 1e-12},
		{"full_scale_weighted", 0, 68 + 15 + 40, 68, 0.75, 1e-12},
		{"extreme_hr_caps_at_weight", 0, 200, 68, 0.75, 1e-12},
		{"step_dominant_no_double_count", 100, 95, 68, 100.0 / 120.0, 1e-12},
		{"hr_dominant_no_double_count", 12, 115, 68, 0.75 * (115.0 - 68.0 - 15.0) / 40.0, 1e-12},
		{"default_rhr_when_zero", 0, 68 + 15 + 20, 0, 0.75 * 0.5, 1e-12},
		{"clamped_low_rhr", 0, 50 + 15 + 20, 40, 0.75 * 0.5, 1e-12},
		{"clamped_high_rhr", 0, 90 + 15 + 20, 110, 0.75 * 0.5, 1e-12},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EffectiveActivityLevel(tc.stepRate, tc.hrBPM, tc.rHR)
			if math.Abs(got-tc.want) > tc.tol {
				t.Fatalf("EffectiveActivityLevel(%v, %v, %v) = %.12f, want %.12f (tol %.1e)",
					tc.stepRate, tc.hrBPM, tc.rHR, got, tc.want, tc.tol)
			}
		})
	}
}

func TestHRZeroParityAndFastingEquilibrium(t *testing.T) {
	if NumStates != 53 {
		t.Fatalf("NumStates = %d, want 53", NumStates)
	}

	// Verify exact bit-identical 6h ODE trajectory parity for hrBPM == 0 vs stepRate/120.
	run6h := func(act float64) float64 {
		m := NewStubbingtonModel(80.0, 110.0, 1.0, 360.0)
		m.SetActivityLevel(act)
		m.AddMeal(50.0, 15.0, 10.0, 15.0, 3.0, 65.0)
		m.AddInsulin(4.0)
		sc := solver.NewScratchBuffer(NumStates)
		for min := 0; min < 360; min++ {
			next := solver.IntegrateFast(float64(min), m.GetStateVector(), 1.0, m.EquationsInto, sc)
			m.SetStateVector(next)
			m.AdvanceForcingClocks(1.0)
		}
		return m.GetPlasmaBG()
	}
	if got, want := run6h(EffectiveActivityLevel(24.0, 0.0, 68.0)), run6h(24.0/120.0); got != want {
		t.Fatalf("hr==0 trajectory diverged: got %.12f want %.12f", got, want)
	}

	// Verify exact fasting equilibrium invariance at hr == 0 and at the deadband edge.
	for _, hr := range []float64{0.0, DefaultRestingHRBPM + HRActivityDeadbandBPM} {
		m := NewStubbingtonModel(80.0, 110.0, 1.0, 360.0)
		m.WallClockHour = -1
		m.SetActivityLevel(EffectiveActivityLevel(0.0, hr, DefaultRestingHRBPM))
		derivs := m.Equations(0, m.GetStateVector())
		if math.Abs(derivs[StateGp]) > 1e-9 {
			t.Fatalf("fasting |dGp/dt| at hr=%v = %.3e, want <= 1e-9", hr, math.Abs(derivs[StateGp]))
		}
	}
}

func TestHRSpikeGuardSuppressesSingleBucketZeroStepSpike(t *testing.T) {
	runSeq := func(guarded bool, hrs []float64, stepRates []float64) (maxAMPK float64, lastAct float64) {
		m := NewStubbingtonModel(80.0, 110.0, 1.0, 360.0)
		m.WallClockHour = -1
		var guard HRSpikeGuard
		sc := solver.NewScratchBuffer(NumStates)
		tMin := 0.0
		for i, hr := range hrs {
			sr := stepRates[i]
			var act float64
			if guarded {
				act = guard.EffectiveActivityLevel(sr, hr, DefaultRestingHRBPM)
			} else {
				act = EffectiveActivityLevel(sr, hr, DefaultRestingHRBPM)
			}
			lastAct = act
			m.SetActivityLevel(act)
			for k := 0; k < 5; k++ {
				next := solver.IntegrateFast(tMin, m.GetStateVector(), 1.0, m.EquationsInto, sc)
				m.SetStateVector(next)
				m.AdvanceForcingClocks(1.0)
				tMin += 1.0
			}
			if m.State[StateAMPK] > maxAMPK {
				maxAMPK = m.State[StateAMPK]
			}
		}
		return maxAMPK, lastAct
	}

	// 1. Single-bucket 65 -> 147 -> 66 bpm spike at stepRate == 0 must NOT spike StateAMPK.
	spikeHRs := []float64{65, 147, 66}
	zeroSteps := []float64{0, 0, 0}
	guardedAMPK, _ := runSeq(true, spikeHRs, zeroSteps)
	if guardedAMPK != 0.0 {
		t.Fatalf("guarded 65->147->66 zero-step spike charged StateAMPK = %.6f, want 0.0", guardedAMPK)
	}
	rawAMPK, _ := runSeq(false, spikeHRs, zeroSteps)
	if rawAMPK <= 0.35 {
		t.Fatalf("expected unguarded 65->147->66 spike to charge StateAMPK > 0.35, got %.6f", rawAMPK)
	}

	// 2. Sustained elevated HR (115 -> 118 -> 120 bpm at stepRate == 0) MUST pass through.
	sustainedAMPK, _ := runSeq(true, []float64{115, 118, 120}, zeroSteps)
	if sustainedAMPK <= 0.0 {
		t.Fatalf("guarded sustained 115->118->120 zero-step HR should charge StateAMPK > 0, got %.6f", sustainedAMPK)
	}

	// 3. Missing HR (115 -> 118 -> 0 bpm) must return 0.0 activity (never forward-fill).
	var g HRSpikeGuard
	_ = g.EffectiveActivityLevel(0, 115, DefaultRestingHRBPM)
	_ = g.EffectiveActivityLevel(0, 118, DefaultRestingHRBPM)
	if got := g.EffectiveActivityLevel(0, 0, DefaultRestingHRBPM); got != 0.0 {
		t.Fatalf("missing HR after elevated history = %.6f, want 0.0", got)
	}

	// 4. Non-zero stepRate > 0 passes hrBPM through unchanged even right after low HR.
	g.Reset()
	_ = g.FilterHR(65, 0)
	_ = g.FilterHR(66, 0)
	if got := g.FilterHR(147, 10); got != 147.0 {
		t.Fatalf("non-zero stepRate FilterHR(147, 10) = %.2f, want 147.0", got)
	}
}
