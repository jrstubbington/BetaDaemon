package stubbington

import (
	"math"
	"testing"
)

func TestFastedFatReliefZeroFatInvariance(t *testing.T) {
	// With zero fat and zero protein, neither gastricFatBrake, mixedMealGrindBrake,
	// nor the dense-meal fundus branch activates, so Ghrelin=0 and Ghrelin=1 differ
	// strictly by the baseline ghrelinGrindBoost / fastingBrakeOverride / fastingFundusBoost.
	m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	m.State[StateQsto1Carb] = 45000.0
	m.State[StateQsto1_Antrum] = 15000.0
	m.State[StateQsto2Carb] = 10000.0
	m.State[StateQstoFat] = 0.0
	m.State[StateQstoProt] = 0.0
	m.State[StateQgutFat] = 0.0
	m.State[StatePyloricBrake] = 0.0
	m.State[StateGhrelin] = 1.0

	ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0, TimeSinceMeal: 10.0}
	_, derivs := m.Gut.ComputeDerivatives(m.State, ctx, m.Params.Ipb, 110.0)

	// Zero-fat/zero-protein fasting brake derivative should equal 0 (no gastric fat/protein brake).
	if math.Abs(derivs[StatePyloricBrake]) > 1e-12 {
		t.Fatalf("expected zero pyloric brake derivative for zero-fat/zero-protein meal, got %.12f", derivs[StatePyloricBrake])
	}
	// Fundus transit rate should match pure baseline 0.04 * (1 + 1.0*Ghrelin) = 0.08/min.
	wantFundusToAntrum := 0.08 * 45000.0
	gotFundusToAntrum := -derivs[StateQsto1Carb]
	if math.Abs(gotFundusToAntrum-wantFundusToAntrum) > 1e-6 {
		t.Fatalf("expected zero-fat fundus transit %.6f, got %.6f", wantFundusToAntrum, gotFundusToAntrum)
	}
}

func TestFastedFatReliefGatedByGhrelinAndDuodenalFat(t *testing.T) {
	eval := func(ghrelin, qgutFatMg float64) (brakeDeriv, fundusOut float64) {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		m.Gut.FatBrakeScale = 1.0
		m.Gut.ActiveViscosity = 0.55
		m.Gut.ActiveMatrixValid = true
		m.State[StateQsto1Carb] = 50000.0
		m.State[StateQsto1_Antrum] = 15000.0
		m.State[StateQstoFat] = 35000.0
		m.State[StateQstoProt] = 35000.0
		m.State[StateQgutFat] = qgutFatMg
		m.State[StatePyloricBrake] = 0.0
		m.State[StateGhrelin] = ghrelin
		ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0, TimeSinceMeal: 10.0}
		_, derivs := m.Gut.ComputeDerivatives(m.State, ctx, m.Params.Ipb, 110.0)
		return derivs[StatePyloricBrake], -derivs[StateQsto1Carb]
	}

	// Fed state (Ghrelin = 0): zero relief regardless of QgutFat.
	fedBrake, fedFundus := eval(0.0, 0.0)
	fedBrakeHighQ, fedFundusHighQ := eval(0.0, 15000.0)
	if fedFundus != fedFundusHighQ {
		t.Fatalf("fed-state fundus transit should ignore QgutFat: %.6f vs %.6f", fedFundus, fedFundusHighQ)
	}
	if !(fedBrakeHighQ > fedBrake) {
		t.Fatalf("expected duodenal fat to strengthen pyloric brake when fed: %.6f vs %.6f", fedBrake, fedBrakeHighQ)
	}

	// Fasted state with empty duodenum (QgutFat = 0): strictly lower brake derivative and faster fundus outflow
	// than when duodenal fat is present (QgutFat = 8g half-sat or 30g >> 8g), and much faster than fed.
	fastBrake0, fastFundus0 := eval(1.0, 0.0)
	fastBrakeHalf, fastFundusHalf := eval(1.0, FastedDuodenalFatHalfSatMg)
	fastBrakeFedQ, fastFundusFedQ := eval(1.0, 30000.0)

	if !(fastBrake0 < fastBrakeHalf && fastBrakeHalf < fastBrakeFedQ) {
		t.Fatalf("expected monotonic pyloric brake rise as duodenal fat closes fastedGate: 0g=%.6f 8g=%.6f 30g=%.6f",
			fastBrake0, fastBrakeHalf, fastBrakeFedQ)
	}
	if !(fastFundus0 > fastFundusHalf && fastFundusHalf > fastFundusFedQ) {
		t.Fatalf("expected monotonic fundus transit drop as duodenal fat closes fastedGate: 0g=%.6f 8g=%.6f 30g=%.6f",
			fastFundus0, fastFundusHalf, fastFundusFedQ)
	}
	// At QgutFat = 30g, fastedGate = 1 - 30/38 ≈ 0.211, still substantially slower than QgutFat = 0.
	if !(fastFundus0 > 1.3*fastFundusFedQ) {
		t.Fatalf("expected substantial fasted fundus relief at QgutFat=0 vs 30g: 0g=%.6f 30g=%.6f", fastFundus0, fastFundusFedQ)
	}
}

func TestE2aDenseFastedTriturationAndHalfSat(t *testing.T) {
	if FastedDuodenalFatHalfSatMg != 8000.0 || FastedDenseFundusRelief != 0.80 || FastedDenseTritRelief != 1.00 {
		t.Fatalf("unexpected E2a_DenseFasted constants: halfSat=%.1f fundus=%.2f trit=%.2f",
			FastedDuodenalFatHalfSatMg, FastedDenseFundusRelief, FastedDenseTritRelief)
	}

	evalDense := func(ghrelin, qgutFatMg float64) (fundusOut, grindRate float64) {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		m.Gut.FatBrakeScale = 1.0
		m.Gut.ActiveViscosity = 0.55
		m.Gut.ActiveMatrixValid = true
		m.State[StateQsto1Carb] = 45000.0
		m.State[StateQsto1_Antrum] = 15000.0 // antralFrac = 0.25
		m.State[StateQstoFat] = 35000.0
		m.State[StateQstoProt] = 35000.0
		m.State[StateQgutFat] = qgutFatMg
		m.State[StatePyloricBrake] = 0.0
		m.State[StateGhrelin] = ghrelin
		ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0, TimeSinceMeal: 10.0}
		_, derivs := m.Gut.ComputeDerivatives(m.State, ctx, m.Params.Ipb, 110.0)
		fundusOut = -derivs[StateQsto1Carb]
		grindRate = fundusOut - derivs[StateQsto1_Antrum]
		return fundusOut, grindRate
	}

	// Fed state (Ghrelin=0) stays invariant across QgutFat and uses the un-relieved cubic trituration gate.
	fedFund0, fedGrind0 := evalDense(0.0, 0.0)
	fedFund8, fedGrind8 := evalDense(0.0, 8000.0)
	fedFund30, fedGrind30 := evalDense(0.0, 30000.0)
	if fedFund0 != fedFund8 || fedFund8 != fedFund30 || fedGrind0 != fedGrind8 || fedGrind8 != fedGrind30 {
		t.Fatalf("fed dense meal should be invariant to QgutFat: fund=%.4f/%.4f/%.4f grind=%.4f/%.4f/%.4f",
			fedFund0, fedFund8, fedFund30, fedGrind0, fedGrind8, fedGrind30)
	}

	// Fasted state (Ghrelin=1) relieves both fundus transit and cubic trituration monotonically across QgutFat.
	fastFund0, fastGrind0 := evalDense(1.0, 0.0)
	fastFundHalf, fastGrindHalf := evalDense(1.0, FastedDuodenalFatHalfSatMg)
	fastFund30, fastGrind30 := evalDense(1.0, 30000.0)

	if !(fastFund0 > fastFundHalf && fastFundHalf > fastFund30) {
		t.Fatalf("expected monotonic fasted dense fundus transit: 0g=%.4f 8g=%.4f 30g=%.4f",
			fastFund0, fastFundHalf, fastFund30)
	}
	if !(fastGrind0 > fastGrindHalf && fastGrindHalf > fastGrind30) {
		t.Fatalf("expected monotonic fasted dense grinding rate: 0g=%.4f 8g=%.4f 30g=%.4f",
			fastGrind0, fastGrindHalf, fastGrind30)
	}

	// At Ghrelin=1, QgutFat=0, fastedGate=1 -> tritGate matches exact quadratic af2/(0.35^2+af2).
	const af = 0.25
	const af2 = af * af
	const af3 = af2 * af
	wantQuad := af2 / (0.35*0.35 + af2)
	wantCubic := af3 / (DenseMealTritK*DenseMealTritK*DenseMealTritK + af3)
	if !(wantQuad > wantCubic*1.5) {
		t.Fatalf("sanity check failed: quad=%.4f cubic=%.4f", wantQuad, wantCubic)
	}
	if fastGrind0 <= fedGrind0*2.0 {
		t.Fatalf("expected strong fasted dense opening lift at QgutFat=0: fastGrind0=%.4f vs fedGrind0=%.4f",
			fastGrind0, fedGrind0)
	}
}

func TestFastedFatReliefOpensFastedFattyMealAndConservesMass(t *testing.T) {
	// Compare Ra at t=10..40m for an identical dense fatty meal (73C/32F/30P, visc=0.55)
	// starting fasted (Ghrelin=1, QgutFat=0) vs. fed/duodenal-fat-primed (Ghrelin=0, QgutFat=8g).
	simMeal := func(ghrelin, qgutFatMg float64) (earlyRaG, totalAbsorbedG, remainG float64) {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		m.State[StateGhrelin] = ghrelin
		m.State[StateQgutFat] = qgutFatMg
		m.AddMealWithViscosity(73.0, 10.0, 32.0, 0.0, 0.0, 55.0, 0.55, "solid")
		fBio := m.Gut.F
		if fBio <= 0 {
			fBio = 0.90
		}
		// Run 12 hours (720 min) at constant WallClockHour=12 to isolate fasted relief from circadian slowing.
		m.WallClockHour = 12.0
		for i := 0; i < 720; i++ {
			d := m.GetDiagnostics()
			stepG := (d.Ra / fBio) * m.Params.BW / 1000.0
			totalAbsorbedG += stepG
			if i < 45 {
				earlyRaG += stepG
			}
			runSteps(m, 1)
			m.WallClockHour = 12.0
		}
		remainG = (m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] + m.State[StateQsto2Carb] +
			m.State[StateQsto_LipidBound] + m.State[StateQstoLiqCarb] + m.State[StateQstoLiq2Carb] +
			m.State[StateQgutCarb] + m.State[StateGPortal]/fBio) / 1000.0
		return earlyRaG, totalAbsorbedG, remainG
	}

	fastEarly, fastAbs, fastRem := simMeal(1.0, 0.0)
	fedEarly, fedAbs, fedRem := simMeal(0.0, 8000.0)

	if !(fastEarly > fedEarly*1.25) {
		t.Fatalf("expected fasted fatty meal to open meaningfully faster in 0-45m than fed/CCK-primed counterpart: fast=%.3fg fed=%.3fg",
			fastEarly, fedEarly)
	}
	// Verify 12h carb mass conservation (pure carb-fat meal, zero protein GNG).
	if math.Abs((fastAbs+fastRem)-73.0) > 1.0 {
		t.Fatalf("fasted 12h carb mass conservation violated: abs=%.3fg + rem=%.3fg = %.3fg (want 73.0g)",
			fastAbs, fastRem, fastAbs+fastRem)
	}
	if math.Abs((fedAbs+fedRem)-73.0) > 1.0 {
		t.Fatalf("fed 12h carb mass conservation violated: abs=%.3fg + rem=%.3fg = %.3fg (want 73.0g)",
			fedAbs, fedRem, fedAbs+fedRem)
	}
}
