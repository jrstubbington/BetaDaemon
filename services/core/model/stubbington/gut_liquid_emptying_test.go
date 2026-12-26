package stubbington

import (
	"math"
	"testing"
)

func TestPureLiquidEmptyingSmoothRamps(t *testing.T) {
	t.Run("pure_liquid_enters_qsto1_without_instant_qsto2_jump", func(t *testing.T) {
		m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
		m.AddMealWithViscosity(89.0, 69.0, 0.0, 8.0, 4.0, 75.0, 0.20, "llm_off")

		q1 := (m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] + m.State[StateQsto_LipidBound]) / 1000.0
		q2 := m.State[StateQsto2Carb] / 1000.0
		if math.Abs((q1+q2)-89.0) > 1e-6 {
			t.Fatalf("carb mass not conserved: q1=%.6f + q2=%.6f = %.6f != 89.0", q1, q2, q1+q2)
		}
		if q2 != 0.0 {
			t.Fatalf("expected zero instant Qsto2 jump for finite liquid transit, got q2=%.4fg (q1=%.2fg)", q2, q1)
		}
	})

	t.Run("transit_boost_2_5x_and_monotonic_across_viscosity_and_fat_ramps", func(t *testing.T) {
		transitFluxes := func(visc float64, src string, fatG float64) (fundusOut, grinding float64) {
			m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
			m.Gut.EnableCircadianGastric = false
			m.Gut.ActiveMatrixValid = src != ""
			m.Gut.ActiveViscosity = visc
			m.State[StateQsto1Carb] = 30000.0
			m.State[StateQsto1_Antrum] = 20000.0
			m.State[StateQsto2Carb] = 0.0
			m.State[StateQstoFat] = fatG * 1000.0
			m.InjectBG(100.0)
			ctx := &StepContext{BW: m.Params.BW, WallClockHour: -1}
			_, derivs := m.Gut.ComputeDerivatives(m.State, ctx, 0, 100.0)
			return -derivs[StateQsto1Carb], derivs[StateQsto2Carb]
		}

		baseF, baseG := transitFluxes(0.0, "", 0.0)
		liqF, liqG := transitFluxes(0.20, "llm_off", 0.0)
		if math.Abs(liqF/baseF-2.5) > 1e-6 {
			t.Errorf("expected 2.5x fundus transit boost at visc=0.20, fat=0g; got %.6f (liq=%.2f base=%.2f)", liqF/baseF, liqF, baseF)
		}
		if math.Abs(liqG/baseG-2.5) > 1e-6 {
			t.Errorf("expected 2.5x grinding boost at visc=0.20, fat=0g; got %.6f (liq=%.2f base=%.2f)", liqG/baseG, liqG, baseG)
		}

		// Strictly monotonic smoothstep across visc in [0.20, 0.26]
		_, g20 := transitFluxes(0.20, "llm_off", 0.0)
		_, g23 := transitFluxes(0.23, "llm_off", 0.0)
		_, g26 := transitFluxes(0.26, "llm_off", 0.0)
		if !(g20 > g23 && g23 > g26) {
			t.Errorf("viscosity ramp not strictly monotonic: g20=%.2f g23=%.2f g26=%.2f", g20, g23, g26)
		}
		if math.Abs(g26-baseG) > 1e-6 {
			t.Errorf("expected zero boost at visc=0.26, got %.4f vs base %.4f", g26, baseG)
		}

		// Strictly monotonic smoothstep across QstoFat in [3, 8]g
		f3, g3 := transitFluxes(0.20, "llm_off", 3.0)
		f55, g55 := transitFluxes(0.20, "llm_off", 5.5)
		f8, g8 := transitFluxes(0.20, "llm_off", 8.0)
		if !(f3 > f55 && f55 > f8 && g3 > g55 && g55 > g8) {
			t.Errorf("fat ramp not strictly monotonic: f=[%.2f,%.2f,%.2f] g=[%.2f,%.2f,%.2f]", f3, f55, f8, g3, g55, g8)
		}
		if math.Abs(f8-baseF) > 1e-6 || math.Abs(g8-baseG) > 1e-6 {
			t.Errorf("expected zero boost at QstoFat=8g, got f=%.4f/%.4f g=%.4f/%.4f", f8, baseF, g8, baseG)
		}
	})

	t.Run("kempt_boost_1_75x_only_for_tagged_low_fat_liquid", func(t *testing.T) {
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

		// At BG=110 with relaxed carbBrake + 1.75x kempt, liquid flux must be substantially higher than untagged.
		base := emptyingFlux(0.0, "", 0.0, 110.0)
		liq := emptyingFlux(0.20, "llm_off", 0.0, 110.0)
		if liq < base*1.75 {
			t.Errorf("expected liquid emptying >= 1.75x untagged baseline, got liq=%.1f base=%.1f (ratio=%.3f)", liq, base, liq/base)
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
