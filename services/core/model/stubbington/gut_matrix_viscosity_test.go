package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func runSteps(m *StubbingtonModel, mins int) {
	sc := solver.NewScratchBuffer(NumStates)
	for i := 0; i < mins; i++ {
		next := solver.IntegrateFast(0, m.State, 1.0, m.EquationsInto, sc)
		copy(m.State, next)
		m.AdvanceForcingClocks(1.0)
	}
}

func TestMatrixViscosityStrictFallbackParity(t *testing.T) {
	cases := []struct {
		name string
		visc float64
		src  string
	}{
		{name: "empty_source", visc: 0.20, src: ""},
		{name: "zero_viscosity", visc: 0.0, src: "llm_scan"},
		{name: "negative_viscosity", visc: -0.25, src: "llm_scan"},
		{name: "nan_viscosity", visc: math.NaN(), src: "llm_scan"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mBase := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
			mBase.AddMeal(70.0, 10.0, 32.0, 12.0, 3.0, 55.0)
			runSteps(mBase, 180)

			mTest := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
			mTest.AddMealWithViscosity(70.0, 10.0, 32.0, 12.0, 3.0, 55.0, tc.visc, tc.src)
			runSteps(mTest, 180)

			if mTest.Gut.ActiveMatrixValid {
				t.Fatalf("expected ActiveMatrixValid=false for fallback case %s", tc.name)
			}
			if math.Abs(mTest.GetBG()-mBase.GetBG()) > 1e-12 {
				t.Fatalf("fallback BG diverged: got %.12f want %.12f", mTest.GetBG(), mBase.GetBG())
			}
			if math.Abs(mTest.State[StateQsto2Carb]-mBase.State[StateQsto2Carb]) > 1e-12 {
				t.Fatalf("fallback Qsto2Carb diverged: got %.12f want %.12f", mTest.State[StateQsto2Carb], mBase.State[StateQsto2Carb])
			}
		})
	}
}

func TestMatrixViscosityDecoupledCarbEmptyingAndFatParity(t *testing.T) {
	// High viscosity (0.60, e.g., Wagyu/truffles) must match MatrixViscosityNeutralRef
	// (0.55) with zero viscosity relief above neutral ref, while activating G3 dense lag
	// relative to untagged viscosity=0 on a high-fat meal (32g). Use sugars=0 so the
	// assertion isolates solid viscosity relief from P2b_Sug45 aqueous sugar routing.
	mBase := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	mBase.Gut.FatBrakeScale = 1.25
	mBase.AddMeal(70.0, 0.0, 32.0, 12.0, 3.0, 55.0)
	runSteps(mBase, 180)

	mNeutralRef := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	mNeutralRef.Gut.FatBrakeScale = 1.25
	mNeutralRef.AddMealWithViscosity(70.0, 0.0, 32.0, 12.0, 3.0, 55.0, MatrixViscosityNeutralRef, "llm_name_only")
	runSteps(mNeutralRef, 180)

	mHigh := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	mHigh.Gut.FatBrakeScale = 1.25
	mHigh.AddMealWithViscosity(70.0, 0.0, 32.0, 12.0, 3.0, 55.0, 0.60, "llm_name_only")
	runSteps(mHigh, 180)

	if math.Abs(mHigh.GetBG()-mNeutralRef.GetBG()) > 1e-9 {
		t.Fatalf("high viscosity 0.60 should receive zero relief vs neutral ref %.2f: got %.6f want %.6f",
			MatrixViscosityNeutralRef, mHigh.GetBG(), mNeutralRef.GetBG())
	}
	if mHigh.GetBG() >= mBase.GetBG() {
		t.Fatalf("expected G3 dense lag on viscosity 0.60 (fat=32g) to slow onset vs untagged: high=%.6f base=%.6f",
			mHigh.GetBG(), mBase.GetBG())
	}

	// Low viscosity (0.30, crisp/extruded solid snacks above PureLiquidViscZero=0.26)
	// on a heavy-brake stomach (PyloricBrake=0.78, fat=60g) must accelerate carb emptying
	// while leaving QstoFat/QstoProt derivatives and LipidBound capture untouched.
	mLow := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	mLow.Gut.FatBrakeScale = 1.25
	mLow.State[StatePyloricBrake] = 0.78
	mLow.AddMealWithViscosity(70.0, 10.0, 60.0, 12.0, 3.0, 55.0, 0.30, "llm_scan")

	lbBaseModel := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	lbBaseModel.Gut.FatBrakeScale = 1.25
	lbBaseModel.State[StatePyloricBrake] = 0.78
	lbBaseModel.AddMeal(70.0, 10.0, 60.0, 12.0, 3.0, 55.0)
	if math.Abs(mLow.State[StateQsto_LipidBound]-lbBaseModel.State[StateQsto_LipidBound]) > 1e-9 {
		t.Fatalf("M7 ViscOnly must not alter LipidBound capture: got %.4f want %.4f", mLow.State[StateQsto_LipidBound], lbBaseModel.State[StateQsto_LipidBound])
	}

	// Compare exact instantaneous derivatives when Qsto2 holds liquid chyme (identical BG/glycemicMotility).
	mLowSnap := mLow.Clone().(*StubbingtonModel)
	mBaseSnap := lbBaseModel.Clone().(*StubbingtonModel)
	mLowSnap.State[StateQsto2Carb] = 20000.0
	mBaseSnap.State[StateQsto2Carb] = 20000.0
	dLow := mLowSnap.Equations(0, mLowSnap.State)
	dBase := mBaseSnap.Equations(0, mBaseSnap.State)
	if math.Abs(dLow[StateQstoFat]-dBase[StateQstoFat]) > 1e-12 {
		t.Fatalf("dQstoFat/dt must be untouched by decoupled carb floor: low=%.12f base=%.12f", dLow[StateQstoFat], dBase[StateQstoFat])
	}
	if math.Abs(dLow[StateQstoProt]-dBase[StateQstoProt]) > 1e-12 {
		t.Fatalf("dQstoProt/dt must be untouched by decoupled carb floor: low=%.12f base=%.12f", dLow[StateQstoProt], dBase[StateQstoProt])
	}
	if dLow[StateQsto2Carb] >= dBase[StateQsto2Carb] {
		t.Fatalf("expected low viscosity 0.20 to empty Qsto2 faster at t=0: dLow=%.4f dBase=%.4f", dLow[StateQsto2Carb], dBase[StateQsto2Carb])
	}

	runSteps(lbBaseModel, 120)
	runSteps(mLow, 120)
	if mLow.State[StateQsto2Carb] >= lbBaseModel.State[StateQsto2Carb]-1000.0 {
		t.Fatalf("expected low viscosity 0.20 to drain Qsto2 faster at 120m: low=%.1f base=%.1f", mLow.State[StateQsto2Carb], lbBaseModel.State[StateQsto2Carb])
	}
	if mLow.GetBG() <= lbBaseModel.GetBG()+5.0 {
		t.Fatalf("expected low viscosity 0.20 to produce higher BG at 120m: low=%.2f base=%.2f", mLow.GetBG(), lbBaseModel.GetBG())
	}
}

func TestMatrixViscosityStackedBlendingCloneAndPending(t *testing.T) {
	m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	m.AddMealWithViscosity(60.0, 0.0, 20.0, 10.0, 0.0, 55.0, 0.60, "llm_name_only")
	if !m.Gut.ActiveMatrixValid || math.Abs(m.Gut.ActiveViscosity-0.60) > 1e-9 {
		t.Fatalf("first meal active viscosity: got valid=%v visc=%.4f", m.Gut.ActiveMatrixValid, m.Gut.ActiveViscosity)
	}
	// Stack a 60g low-viscosity solid snack (0.30) immediately -> exact carb-weighted mean = 0.45.
	m.AddMealWithViscosity(60.0, 0.0, 20.0, 10.0, 0.0, 55.0, 0.30, "llm_scan")
	if math.Abs(m.Gut.ActiveViscosity-0.45) > 1e-6 {
		t.Fatalf("stacked carb-weighted viscosity: got %.6f want 0.450000", m.Gut.ActiveViscosity)
	}

	// Clone must preserve ActiveMatrixValid / ActiveViscosity.
	cl := m.Clone().(*StubbingtonModel)
	if !cl.Gut.ActiveMatrixValid || math.Abs(cl.Gut.ActiveViscosity-0.45) > 1e-6 {
		t.Fatalf("Clone did not preserve active viscosity: valid=%v visc=%.6f", cl.Gut.ActiveMatrixValid, cl.Gut.ActiveViscosity)
	}

	// Pending planned-meal viscosity applies across AddMealChunk (Log & Optimize path).
	mc := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	mc.SetPendingMealViscosity(0.30, "llm_scan")
	mc.AddMealChunk(30.0, 0.0, 15.0, 5.0, 0.0, 55.0, 30.0, 50.0)
	mc.AddMealChunk(30.0, 0.0, 15.0, 5.0, 0.0, 55.0, 30.0, 50.0)
	if !mc.Gut.ActiveMatrixValid || math.Abs(mc.Gut.ActiveViscosity-0.30) > 1e-6 {
		t.Fatalf("AddMealChunk did not apply pending viscosity: valid=%v visc=%.6f", mc.Gut.ActiveMatrixValid, mc.Gut.ActiveViscosity)
	}
	mc.SetPendingMealViscosity(0.0, "")
	if mc.Gut.PendingMealMatrixValid {
		t.Fatalf("expected SetPendingMealViscosity(0, \"\") to clear pending state")
	}
}

func TestMatrixViscosityUntaggedDilutesActiveState(t *testing.T) {
	// 1. Empty stomach: untagged meal keeps strict fallback (ActiveMatrixValid=false).
	mEmpty := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	mEmpty.AddMealWithViscosity(50.0, 0.0, 5.0, 5.0, 0.0, 60.0, 0.0, "")
	if mEmpty.Gut.ActiveMatrixValid || mEmpty.Gut.ActiveViscosity != 0 {
		t.Fatalf("empty stomach untagged meal must stay inactive: valid=%v visc=%.4f", mEmpty.Gut.ActiveMatrixValid, mEmpty.Gut.ActiveViscosity)
	}

	// 2. Active low-viscosity solid snack (0.30, 20g in stomach) + untagged 80g meal ->
	//    carb-weighted blend toward MatrixViscosityNeutralRef (0.55): (0.30*20 + 0.55*80)/100 = 0.50.
	mLow := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	mLow.AddMealWithViscosity(20.0, 0.0, 5.0, 5.0, 0.0, 55.0, 0.30, "llm_scan")
	mLow.AddMealWithViscosity(80.0, 0.0, 5.0, 5.0, 0.0, 60.0, 0.0, "")
	if !mLow.Gut.ActiveMatrixValid {
		t.Fatalf("expected ActiveMatrixValid=true while stomach retains carbs")
	}
	wantLow := (0.30*20.0 + MatrixViscosityNeutralRef*80.0) / 100.0
	if math.Abs(mLow.Gut.ActiveViscosity-wantLow) > 1e-6 {
		t.Fatalf("untagged dilution of low-viscosity state: got %.6f want %.6f", mLow.Gut.ActiveViscosity, wantLow)
	}

	// 3. Active high viscosity (0.60, 10g in stomach) + untagged 90g meal (viscosity=0, source set) ->
	//    carb-weighted blend toward 0.55: (0.60*10 + 0.55*90)/100 = 0.555.
	mHigh := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	mHigh.AddMealWithViscosity(10.0, 0.0, 5.0, 5.0, 0.0, 55.0, 0.60, "llm_name_only")
	mHigh.AddMealWithViscosity(90.0, 0.0, 5.0, 5.0, 0.0, 60.0, 0.0, "llm_name_only")
	wantHigh := (0.60*10.0 + MatrixViscosityNeutralRef*90.0) / 100.0
	if math.Abs(mHigh.Gut.ActiveViscosity-wantHigh) > 1e-6 {
		t.Fatalf("untagged dilution of high-viscosity state: got %.6f want %.6f", mHigh.Gut.ActiveViscosity, wantHigh)
	}
}

func TestGutFloorDefaultsMC3bMC2a(t *testing.T) {
	if math.Abs(MatrixViscosityCarbFloorMax-0.80) > 1e-12 {
		t.Fatalf("expected MatrixViscosityCarbFloorMax=0.80, got %.6f", MatrixViscosityCarbFloorMax)
	}
	if math.Abs(LowFatCarbConstraintFloorMax-0.65) > 1e-12 {
		t.Fatalf("expected LowFatCarbConstraintFloorMax=0.65, got %.6f", LowFatCarbConstraintFloorMax)
	}
}
