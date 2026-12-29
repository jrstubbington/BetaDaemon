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
