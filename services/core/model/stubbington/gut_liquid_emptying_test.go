package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestTwoStageLiquidStomachMassConservationAndZeroT0Flux(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	m.Gut.EnableCircadianGastric = false
	m.AddMealWithViscosity(89.0, 69.0, 0.0, 0.0, 4.0, 75.0, 0.20, "llm_off")

	if math.Abs(m.State[StateQstoLiqCarb]-89000.0) > 1e-6 {
		t.Fatalf("expected 89g in StateQstoLiqCarb, got %.4f mg", m.State[StateQstoLiqCarb])
	}
	if m.State[StateQstoLiq2Carb] != 0.0 {
		t.Fatalf("expected zero instant jump into StateQstoLiq2Carb, got %.4f mg", m.State[StateQstoLiq2Carb])
	}
	if m.State[StateQsto1Carb] != 0.0 || m.State[StateQsto2Carb] != 0.0 {
		t.Fatalf("expected pure liquid to skip solid pools, got Qsto1=%.2f Qsto2=%.2f",
			m.State[StateQsto1Carb], m.State[StateQsto2Carb])
	}
	// Check zero instantaneous duodenal flux at t=0+ and exact derivative conservation.
	ctx := &StepContext{BW: m.Params.BW, WallClockHour: -1}
	_, d0 := m.Gut.ComputeDerivatives(m.State, ctx, 0, 110.0)
	if d0[StateQgutCarb] != 0.0 {
		t.Fatalf("expected zero duodenal flux at t=0+, got dQgut/dt=%.6f", d0[StateQgutCarb])
	}
	if math.Abs(d0[StateQstoLiqCarb]+d0[StateQstoLiq2Carb]) > 1e-9 {
		t.Fatalf("liquid cascade derivative mismatch: d1=%.6f d2=%.6f", d0[StateQstoLiqCarb], d0[StateQstoLiq2Carb])
	}

	// Integrate 360 min and verify carb mass conservation:
	// QstoLiq1 + QstoLiq2 + Qgut + GPortal/F + ∫(kPortal*GPortal/F) == 89g.
	fBio := m.Gut.F
	if fBio <= 0 {
		fBio = 0.90
	}
	sc := solver.NewScratchBuffer(NumStates)
	var absorbedCarbG float64
	const dt = 0.5
	for i := 0; i < int(360.0/dt); i++ {
		portalOutMgPerMin := m.Gut.KPortal * m.State[StateGPortal]
		absorbedCarbG += (portalOutMgPerMin / fBio) * dt / 1000.0
		next := solver.IntegrateFast(0, m.State, dt, m.EquationsInto, sc)
		copy(m.State, next)
		m.AdvanceForcingClocks(dt)
	}
	remG := (m.State[StateQstoLiqCarb] + m.State[StateQstoLiq2Carb] + m.State[StateQgutCarb] + m.State[StateGPortal]/fBio) / 1000.0
	totalG := remG + absorbedCarbG
	if math.Abs(totalG-89.0) > 0.25 {
		t.Fatalf("2-stage liquid carb mass not conserved: rem=%.4f + absorbed=%.4f = %.4f != 89.0", remG, absorbedCarbG, totalG)
	}
}

func TestTwoStageLiquidIsolatesSolidViscosityAndPreservesDownstreamMods(t *testing.T) {
	// 1. Solid meal (0.60) followed by thin drink (0.20) must NOT dilute solid ActiveViscosity.
	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	m.AddMealWithViscosity(60.0, 0.0, 20.0, 15.0, 2.0, 55.0, 0.60, "llm_name_only")
	if !m.Gut.ActiveMatrixValid || math.Abs(m.Gut.ActiveViscosity-0.60) > 1e-9 {
		t.Fatalf("solid meal viscosity setup failed: valid=%v visc=%.4f", m.Gut.ActiveMatrixValid, m.Gut.ActiveViscosity)
	}
	tefDrink := m.Gut.AddMealWithViscosity(m.State, 40.0, 35.0, 0.0, 0.0, 2.0, 80.0, 0.20, "llm_off")
	if !m.Gut.ActiveMatrixValid || math.Abs(m.Gut.ActiveViscosity-0.60) > 1e-9 {
		t.Fatalf("thin liquid diluted solid ActiveViscosity: got valid=%v visc=%.6f want 0.60", m.Gut.ActiveMatrixValid, m.Gut.ActiveViscosity)
	}
	wantCarbTEF := 40.0 * 4.0 * 0.075
	if math.Abs(tefDrink-wantCarbTEF) > 1e-6 {
		t.Fatalf("liquid carb TEF lost: got %.4f want %.4f", tefDrink, wantCarbTEF)
	}

	// 2. Pure liquid on empty stomach must preserve dynamic GI (Kabs), FiberSlowing, and carb TEF.
	mLiq := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mLiq.Gut.AddMealWithViscosity(mLiq.State, 89.0, 69.0, 0.0, 8.0, 4.0, 75.0, 0.20, "llm_off")
	wantKabs := mLiq.Gut.BaseKabs * GIToKabsMultiplier(75.0)
	if math.Abs(mLiq.Gut.Kabs-wantKabs) > 1e-9 {
		t.Fatalf("pure liquid Kabs not updated for GI=75: got %.6f want %.6f", mLiq.Gut.Kabs, wantKabs)
	}
	if mLiq.Gut.FiberSlowing <= 0.0 {
		t.Fatalf("pure liquid FiberSlowing not updated for 4g fiber: got %.6f", mLiq.Gut.FiberSlowing)
	}
	if mLiq.Gut.ActiveMatrixValid {
		t.Fatalf("pure liquid should leave solid ActiveMatrixValid=false")
	}

	// 3. GetDiagnostics().Qsto and GetActiveFood() must include StateQstoLiqCarb + StateQstoLiq2Carb.
	if math.Abs(mLiq.GetDiagnostics().Qsto-89000.0) > 1e-6 {
		t.Fatalf("GetDiagnostics().Qsto missing liquid carbs: got %.2f want 89000", mLiq.GetDiagnostics().Qsto)
	}
	if mLiq.GetActiveFood() < 89000.0 {
		t.Fatalf("GetActiveFood() missing liquid carbs: got %.2f", mLiq.GetActiveFood())
	}
}

func TestTwoStageLiquidFatBrakeAndViscosityRamp(t *testing.T) {
	runLiq := func(fatG float64) (liq1, liq2, qgut float64) {
		m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
		m.Gut.EnableCircadianGastric = false
		m.AddMealWithViscosity(60.0, 50.0, fatG, 0.0, 0.0, 75.0, 0.20, "llm_off")
		runSteps(m, 30)
		return m.State[StateQstoLiqCarb] / 1000.0, m.State[StateQstoLiq2Carb] / 1000.0, m.State[StateQgutCarb] / 1000.0
	}

	_, l2Zero, qgZero := runLiq(0.0)
	_, l2Fat, qgFat := runLiq(20.0)
	if l2Fat <= l2Zero {
		t.Fatalf("expected 20g fat to slow liquid emptying (retaining more QstoLiq2): fat=%.2fg zero=%.2fg", l2Fat, l2Zero)
	}
	if qgFat >= qgZero {
		t.Fatalf("expected 20g fat to reduce duodenal liquid delivery (lower Qgut): fat=%.2fg zero=%.2fg", qgFat, qgZero)
	}

	// Smooth monotonic routing ramp across visc in [0.20, 0.26].
	routed := func(visc float64) float64 {
		m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
		m.AddMealWithViscosity(60.0, 40.0, 0.0, 0.0, 0.0, 75.0, visc, "llm_off")
		return m.State[StateQstoLiqCarb] / 1000.0
	}
	r20, r23, r26 := routed(0.20), routed(0.23), routed(0.26)
	if !(math.Abs(r20-60.0) < 1e-6 && r20 > r23 && r23 > r26) {
		t.Fatalf("liquid routing ramp not smooth/monotonic: r20=%.2f r23=%.2f r26=%.2f", r20, r23, r26)
	}
	mZeroSug := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mZeroSug.AddMealWithViscosity(60.0, 0.0, 0.0, 0.0, 0.0, 75.0, 0.26, "llm_off")
	if mZeroSug.State[StateQstoLiqCarb] != 0.0 {
		t.Fatalf("zero-sugar meal at visc=0.26 must stay out of StateQstoLiqCarb, got %.4f mg", mZeroSug.State[StateQstoLiqCarb])
	}
}

func TestTwoStageLiquidGuardrailAndSolidMealsUntouched(t *testing.T) {
	mUntagged := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mUntagged.AddMeal(70.0, 34.0, 4.0, 4.0, 2.0, 75.0)
	wantUntagged := expectedSolidSugarLiqMg(70.0, 34.0, 4.0, 4.0, 2.0, 0.0, false)
	if math.Abs(mUntagged.State[StateQstoLiqCarb]-wantUntagged) > 1e-6 || mUntagged.State[StateQstoLiq2Carb] != 0.0 {
		t.Fatalf("untagged guardrail meal unexpected liquid routing: liq1=%.2f (want %.2f) liq2=%.2f",
			mUntagged.State[StateQstoLiqCarb], wantUntagged, mUntagged.State[StateQstoLiq2Carb])
	}

	mSolidZero := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mSolidZero.AddMealWithViscosity(50.0, 0.0, 12.0, 2.0, 0.0, 55.0, 0.32, "llm_off")
	if mSolidZero.State[StateQstoLiqCarb] != 0.0 || mSolidZero.State[StateQstoLiq2Carb] != 0.0 {
		t.Fatalf("zero-sugar solid meal (visc=0.32) must stay out of liquid pools: liq1=%.2f liq2=%.2f",
			mSolidZero.State[StateQstoLiqCarb], mSolidZero.State[StateQstoLiq2Carb])
	}

	mSolid := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mSolid.AddMealWithViscosity(50.0, 30.0, 12.0, 2.0, 0.0, 55.0, 0.32, "llm_off")
	wantSolid := expectedSolidSugarLiqMg(50.0, 30.0, 12.0, 2.0, 0.0, 0.32, true)
	if math.Abs(mSolid.State[StateQstoLiqCarb]-wantSolid) > 1e-6 || mSolid.State[StateQstoLiq2Carb] != 0.0 {
		t.Fatalf("solid meal (visc=0.32) unexpected aqueous sugar routing: liq1=%.2f (want %.2f) liq2=%.2f",
			mSolid.State[StateQstoLiqCarb], wantSolid, mSolid.State[StateQstoLiq2Carb])
	}
}

func TestTwoStageLiquidDecoupledFromSolidGER(t *testing.T) {
	run := func(ger, visc float64) (bg60, ra60 float64) {
		m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
		m.ApplyTuning([]float64{1.0, ger, 1.0})
		m.SetWallClockHour(13.5)
		m.AddMealWithViscosity(60.0, 45.0, 0.0, 0.0, 0.0, 75.0, visc, "llm_off")
		stepModel(m, 60)
		ctx := &StepContext{WallClockHour: 13.5, BW: m.Params.BW}
		goOut, _ := m.Gut.ComputeDerivatives(m.State, ctx, m.Params.Ipb, m.GetPlasmaBG())
		return m.GetBG(), goOut.Ra
	}

	liqBG1, liqRa1 := run(1.00, 0.15)
	liqBG72, liqRa72 := run(0.72, 0.15)
	if liqBG1 != liqBG72 || liqRa1 != liqRa72 {
		t.Fatalf("pure liquid meal must be decoupled from solid GER: GER=1.00 (BG=%.6f Ra=%.6f) vs GER=0.72 (BG=%.6f Ra=%.6f)",
			liqBG1, liqRa1, liqBG72, liqRa72)
	}

	solBG1, _ := run(1.00, 0.55)
	solBG72, _ := run(0.72, 0.55)
	if solBG72 >= solBG1-2.0 {
		t.Fatalf("solid meal (visc=0.55) must still slow down under GER=0.72: GER=1.00 BG=%.2f vs GER=0.72 BG=%.2f",
			solBG1, solBG72)
	}
}
