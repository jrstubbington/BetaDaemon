package stubbington

import (
	"math"
	"testing"
)

func TestPureLiquidEmptyingSmoothRamps(t *testing.T) {
	t.Run("pure_liquid_routes_90pct_to_qsto2_and_conserves_mass", func(t *testing.T) {
		m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
		m.AddMealWithViscosity(89.0, 69.0, 0.0, 8.0, 4.0, 75.0, 0.20, "llm_off")

		q1 := (m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] + m.State[StateQsto_LipidBound]) / 1000.0
		q2 := m.State[StateQsto2Carb] / 1000.0
		if math.Abs((q1+q2)-89.0) > 1e-6 {
			t.Fatalf("carb mass not conserved: q1=%.6f + q2=%.6f = %.6f != 89.0", q1, q2, q1+q2)
		}
		if q2 < 78.0 {
			t.Fatalf("expected ~90%% of pure-liquid carbs in StateQsto2Carb, got q2=%.2fg (q1=%.2fg)", q2, q1)
		}
	})

	t.Run("smooth_monotonic_across_viscosity_and_fat_ramps", func(t *testing.T) {
		q2At := func(visc, fat float64) float64 {
			m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
			m.AddMealWithViscosity(60.0, 30.0, fat, 2.0, 0.0, 75.0, visc, "llm_off")
			return m.State[StateQsto2Carb] / 1000.0
		}

		v20, v23, v26 := q2At(0.20, 0.0), q2At(0.23, 0.0), q2At(0.26, 0.0)
		if !(v20 > v23 && v23 > v26) {
			t.Errorf("viscosity ramp not strictly monotonic: v20=%.2f v23=%.2f v26=%.2f", v20, v23, v26)
		}
		f2, f35, f5 := q2At(0.20, 2.0), q2At(0.20, 3.5), q2At(0.20, 5.0)
		if !(f2 > f35 && f35 > f5) {
			t.Errorf("meal-fat ramp not strictly monotonic: f2=%.2f f3.5=%.2f f5=%.2f", f2, f35, f5)
		}
		// Midpoint of smoothstep(0.5) equals 0.5x full shift (within fat-entrainment baseline diff).
		if v26 != 0.0 {
			t.Errorf("at visc=0.26 expected zero bypass, got q2=%.4f", v26)
		}
	})

	t.Run("kempt_boost_1_5x_only_for_tagged_low_fat_liquid", func(t *testing.T) {
		emptyingFlux := func(visc float64, src string, fatG float64, bg float64) float64 {
			m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
			m.Gut.EnableCircadianGastric = false
			m.Gut.ActiveMatrixValid = src != ""
			m.Gut.ActiveViscosity = visc
			m.State[StateQsto2Carb] = 30000.0
			m.State[StateQstoFat] = fatG * 1000.0
			m.State[StateQgutCarb] = 20000.0
			m.State[StatePyloricBrake] = 0.0
			m.InjectBG(bg)
			ctx := &StepContext{BW: m.Params.BW, WallClockHour: -1}
			out, derivs := m.Gut.ComputeDerivatives(m.State, ctx, 0, bg)
			_ = out
			return -(derivs[StateQsto2Carb]) // -dQsto2/dt == kempt * Qsto2 when Qsto1_Antrum == 0
		}

		// At BG=110 with relaxed carbBrake + 1.50x kempt, liquid flux must be substantially higher than untagged.
		base := emptyingFlux(0.0, "", 0.0, 110.0)
		liq := emptyingFlux(0.20, "llm_off", 0.0, 110.0)
		if liq < base*1.50 {
			t.Errorf("expected liquid emptying >= 1.50x untagged baseline, got liq=%.1f base=%.1f (ratio=%.3f)", liq, base, liq/base)
		}

		// High viscosity (>=0.26) or high gastric fat (>=8g) must match untagged baseline (zero boost).
		hiFat := emptyingFlux(0.20, "llm_off", 8.0, 110.0)
		if math.Abs(hiFat-base) > 1e-6 {
			t.Errorf("expected zero liquid boost at QstoFat=8g, got %.4f vs base %.4f", hiFat, base)
		}
		hiVisc := emptyingFlux(0.26, "llm_off", 0.0, 110.0)
		if math.Abs(hiVisc-base) > 1e-6 {
			t.Errorf("expected zero liquid boost at visc=0.26, got %.4f vs base %.4f", hiVisc, base)
		}
	})

	t.Run("guardrail_and_solid_meals_unaffected", func(t *testing.T) {
		mUntagged := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
		mUntagged.AddMeal(70.0, 34.0, 4.0, 4.0, 2.0, 75.0)
		if mUntagged.State[StateQsto2Carb] != 0.0 {
			t.Fatalf("untagged guardrail meal must have zero Qsto2 bypass, got %.2f mg", mUntagged.State[StateQsto2Carb])
		}

		mHighFat := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
		mHighFat.AddMealWithViscosity(50.0, 30.0, 12.0, 2.0, 0.0, 55.0, 0.20, "llm_off")
		if mHighFat.State[StateQsto2Carb] != 0.0 {
			t.Fatalf("high-fat meal (12g fat) must have zero liquid bypass, got %.2f mg", mHighFat.State[StateQsto2Carb])
		}
	})
}
