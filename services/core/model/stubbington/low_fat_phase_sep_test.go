package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestLowFatPhaseSepEmptyStomachUnchanged(t *testing.T) {
	m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	// Low-fat/low-protein solid meal (68g C, 32g sugar, 4g F, 4g P) on an empty stomach.
	m.AddMeal(68.0, 32.0, 4.0, 4.0, 2.0, 75.0)

	if got := m.State[StateQsto2Carb]; got != 0.0 {
		t.Fatalf("empty-stomach low-fat solid meal routed %.2f mg into StateQsto2Carb, want 0.0", got)
	}
	wantLiq := expectedSolidSugarLiqMg(68.0, 32.0, 4.0, 4.0, 2.0, 0.0, false)
	if got := m.State[StateQstoLiqCarb]; math.Abs(got-wantLiq) > 1e-6 {
		t.Fatalf("empty-stomach low-fat solid meal routed %.2f mg into StateQstoLiqCarb, want P2b_Sug45 %.2f mg", got, wantLiq)
	}
	mZero := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	mZero.AddMeal(68.0, 0.0, 4.0, 4.0, 2.0, 75.0)
	if got := mZero.State[StateQstoLiqCarb]; got != 0.0 {
		t.Fatalf("empty-stomach zero-sugar solid meal routed %.2f mg into StateQstoLiqCarb, want 0.0", got)
	}
	totMg := m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] + m.State[StateQsto2Carb] +
		m.State[StateQstoLiqCarb] + m.State[StateQstoLiq2Carb] + m.State[StateQsto_LipidBound]
	if math.Abs(totMg-68000.0) > 1e-6 {
		t.Fatalf("carb mass not conserved: got %.4f mg, want 68000.0", totMg)
	}
}

func TestLowFatPhaseSepOverPriorGastricFat(t *testing.T) {
	// Pre-load 50g of residual gastric fat (no carbs remaining).
	m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	m.State[StateQstoFat] = 50000.0

	const (
		carbs  = 68.0
		sugars = 32.0
		fat    = 4.0
		prot   = 4.0
		fiber  = 2.0
	)
	m.AddMeal(carbs, sugars, fat, prot, fiber, 75.0)

	// Recompute exact expected unentrained sugar mass using the same formula as AddMealWithMealContext.
	complexCarbs := carbs - sugars
	solidG := math.Max(0.0, complexCarbs+fat+prot+fiber)
	entrainFrac := 0.65 * (solidG / (solidG + 25.0)) * (0.40 + 0.60*(fat/(fat+15.0)))
	unentrainedSugar := sugars * (1.0 - entrainFrac)
	wantLiqMg := unentrainedSugar * LowFatPriorFatLiquidSugarFrac * 1000.0

	if got := m.State[StateQsto2Carb]; got != 0.0 {
		t.Fatalf("prior-fat low-fat meal teleported %.4f mg into StateQsto2Carb, want 0.0", got)
	}
	if math.Abs(m.State[StateQstoLiqCarb]-wantLiqMg) > 1e-6 {
		t.Fatalf("prior-fat low-fat meal StateQstoLiqCarb = %.4f mg, want %.4f mg (50%% of unentrained sugar)",
			m.State[StateQstoLiqCarb], wantLiqMg)
	}
	if m.Gut.LowFatCarbConstraintFloor != 0.0 {
		t.Fatalf("expected LowFatCarbConstraintFloor == 0.0 (no rewrite of prior Q2), got %.4f",
			m.Gut.LowFatCarbConstraintFloor)
	}
	totMg := m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] + m.State[StateQsto2Carb] +
		m.State[StateQstoLiqCarb] + m.State[StateQstoLiq2Carb] + m.State[StateQsto_LipidBound]
	if math.Abs(totMg-carbs*1000.0) > 1e-6 {
		t.Fatalf("carb mass not conserved: got %.4f mg, want %.4f mg", totMg, carbs*1000.0)
	}

	// Verify 0-60m BG rise is accelerated relative to an identical meal with 0% bypass.
	mNoBypass := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	mNoBypass.State[StateQstoFat] = 50000.0
	mNoBypass.AddMeal(carbs, sugars, fat, prot, fiber, 75.0)
	mNoBypass.State[StateQsto1Carb] += mNoBypass.State[StateQstoLiqCarb]
	mNoBypass.State[StateQstoLiqCarb] = 0.0

	runSteps(m, 45)
	runSteps(mNoBypass, 45)
	if m.GetBG() <= mNoBypass.GetBG() {
		t.Fatalf("expected 2-stage Magenstrasse bypass to accelerate 45m BG rise over prior fat: bypass=%.2f noBypass=%.2f",
			m.GetBG(), mNoBypass.GetBG())
	}
}

func TestHighFatMealOverPriorFatDoesNotChannel(t *testing.T) {
	m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	m.State[StateQstoFat] = 50000.0

	// High-fat / high-protein mixed meal must NOT trigger Magenstrasse channeling.
	m.AddMeal(68.0, 32.0, 25.0, 20.0, 2.0, 55.0)

	if got := m.State[StateQsto2Carb]; got != 0.0 {
		t.Fatalf("high-fat mixed meal over prior fat routed %.2f mg into StateQsto2Carb, want 0.0", got)
	}
	const (
		carbs    = 68.0
		sugars   = 32.0
		fat      = 25.0
		prot     = 20.0
		fiber    = 2.0
		priorFat = 50.0
	)
	complexCarbs := carbs - sugars
	solidG := math.Max(0.0, complexCarbs+fat+prot+fiber)
	effectiveFatG := priorFat + fat
	entrainFrac := 0.65 * (solidG / (solidG + 25.0)) * (0.40 + 0.60*(effectiveFatG/(effectiveFatG+15.0)))
	unentrained := sugars * (1.0 - entrainFrac)
	viscScale := math.Max(SolidSugarLiquidViscFloor, 1.0-SolidSugarLiquidViscSlope*SolidSugarLiquidDefaultVisc)
	fatScale := 1.0 / (1.0 + fat/SolidSugarLiquidFatHalfSatG)
	wantLiq := unentrained * (SolidSugarLiquidBaseFrac * viscScale * fatScale) * 1000.0
	if got := m.State[StateQstoLiqCarb]; math.Abs(got-wantLiq) > 1e-6 {
		t.Fatalf("high-fat mixed meal over prior fat routed %.2f mg into StateQstoLiqCarb, want fat-attenuated P2b_Sug45 %.2f mg", got, wantLiq)
	}
	mZero := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	mZero.State[StateQstoFat] = 50000.0
	mZero.AddMeal(68.0, 0.0, 25.0, 20.0, 2.0, 55.0)
	if got := mZero.State[StateQstoLiqCarb]; got != 0.0 {
		t.Fatalf("zero-sugar high-fat mixed meal routed %.2f mg into StateQstoLiqCarb, want 0.0", got)
	}
}

// TestLowFatHighGISnackOverFattyMealNoImmediateRaSpikeOrKabsRewrite reproduces
// the #93 (22:25 Fruit Snacks over Pot Pie + Hot Chocolate) scenario and verifies
// G2b_LiqNoFK invariants: zero Q2 teleportation, zero LowFatCarbConstraintFloor
// rewrite of prior fatty chyme, Kabs blended against total existingCarbG (not
// Qgut alone), no immediate t=0..5m Ra surge, and 100% carb mass conservation.
func TestLowFatHighGISnackOverFattyMealNoImmediateRaSpikeOrKabsRewrite(t *testing.T) {
	m := NewStubbingtonModel(83.90, 110.0, 1.25, 360.0)
	m.SetWallClockHour(19.5)
	m.AddMealWithViscosity(66.0, 10.0, 42.0, 19.0, 3.0, 55.0, 0.55, "llm_off")
	runSteps(m, 90)
	m.AddMealWithViscosity(41.0, 36.0, 15.6, 9.2, 0.0, 60.0, 0.40, "llm_off")
	runSteps(m, 70)

	preQ2 := m.State[StateQsto2Carb]
	preLiq1 := m.State[StateQstoLiqCarb]
	preKabs := m.Gut.Kabs
	preCarbG := (m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] +
		m.State[StateQsto_LipidBound] + m.State[StateQsto2Carb] +
		m.State[StateQstoLiqCarb] + m.State[StateQstoLiq2Carb] +
		m.State[StateQgutCarb]) / 1000.0
	preRa := m.GetDiagnostics().Ra * m.Params.BW * 60.0 / 1000.0

	if m.State[StateQstoFat]/1000.0 <= 10.0 || preQ2 <= 10000.0 {
		t.Fatalf("expected active prior fatty meal (fat=%.1fg, Q2=%.1fg)", m.State[StateQstoFat]/1000.0, preQ2/1000.0)
	}

	const (
		snackCarbs  = 34.0
		snackSugars = 20.0
		snackGI     = 90.0
	)
	m.AddMealWithViscosity(snackCarbs, snackSugars, 0.0, 2.0, 0.0, snackGI, 0.32, "llm_off")

	if m.Gut.LowFatCarbConstraintFloor != 0.0 {
		t.Fatalf("expected LowFatCarbConstraintFloor == 0.0, got %.4f", m.Gut.LowFatCarbConstraintFloor)
	}
	if math.Abs(m.State[StateQsto2Carb]-preQ2) > 1e-6 {
		t.Fatalf("snack teleported carbs into StateQsto2Carb: before=%.2f after=%.2f", preQ2, m.State[StateQsto2Carb])
	}
	if m.State[StateQstoLiqCarb] <= preLiq1 {
		t.Fatalf("expected unentrained snack sugar in StateQstoLiqCarb: before=%.2f after=%.2f", preLiq1, m.State[StateQstoLiqCarb])
	}

	targetKabs := m.Gut.BaseKabs * GIToKabsMultiplier(snackGI)
	wantKabs := (preKabs*preCarbG + targetKabs*snackCarbs) / (preCarbG + snackCarbs)
	if math.Abs(m.Gut.Kabs-wantKabs) > 1e-9 {
		t.Fatalf("Kabs not weighted by existingCarbG: got %.6f want %.6f (preKabs=%.6f preCarbG=%.2f)",
			m.Gut.Kabs, wantKabs, preKabs, preCarbG)
	}

	// Instantaneous t=0+ Ra must not jump (no rewrite of pre-existing Qgut/Q2).
	postRa0 := m.GetDiagnostics().Ra * m.Params.BW * 60.0 / 1000.0
	if postRa0 > preRa*1.35 {
		t.Fatalf("unexpected immediate t=0+ Ra jump on old chyme: pre=%.2f post=%.2f g/h", preRa, postRa0)
	}

	// Check 100% carb conservation through +5m and confirm modest Ra change (no +73% jump).
	for min := 0; min < 5; min++ {
		ctx := &StepContext{
			TimeSinceMeal:    float64(min),
			WallClockHour:    m.WallClockHour,
			BW:               m.Params.BW,
			BasalInsulinRate: m.BasalRateUHr * 100.0,
		}
		gutOut, derivs := m.Gut.ComputeDerivatives(m.State, ctx, m.State[StateId], m.State[StateGp]/m.Params.VG)
		dSum := derivs[StateQsto_LipidBound] + derivs[StateQsto1Carb] + derivs[StateQsto1_Antrum] +
			derivs[StateQsto2Carb] + derivs[StateQstoLiqCarb] + derivs[StateQstoLiq2Carb] + derivs[StateQgutCarb]
		wantOut := -gutOut.Ra * m.Params.BW / m.Gut.F
		if math.Abs(dSum-wantOut) > 1e-6 {
			t.Fatalf("min %d: carb conservation violated: dSum=%.6f want=%.6f", min, dSum, wantOut)
		}
		next := solver.Integrate(float64(min%5), m.GetStateVector(), 1.0, m.Equations)
		m.SetStateVector(next)
		m.AdvanceWallClock(1.0)
	}
	postRa5 := m.GetDiagnostics().Ra * m.Params.BW * 60.0 / 1000.0
	if postRa5 > preRa*1.45 {
		t.Fatalf("unexpected +5m Ra surge after stacked GI=90 snack: pre=%.2f +5m=%.2f g/h", preRa, postRa5)
	}
}

func TestG2bIsolatedMealsAndSmoothieInvariant(t *testing.T) {
	// 1. Isolated pure-liquid smoothie (visc=0.15) enters StateQstoLiqCarb directly, zero Q1/Q2.
	mLiq := NewStubbingtonModel(83.90, 110.0, 1.25, 360.0)
	mLiq.AddMealWithViscosity(89.0, 65.0, 0.0, 1.0, 0.0, 75.0, 0.15, "llm_off")
	if math.Abs(mLiq.State[StateQstoLiqCarb]-89000.0) > 1e-6 {
		t.Fatalf("smoothie StateQstoLiqCarb = %.2f, want 89000.0", mLiq.State[StateQstoLiqCarb])
	}
	if mLiq.State[StateQsto1Carb] != 0.0 || mLiq.State[StateQsto2Carb] != 0.0 {
		t.Fatalf("smoothie leaked into solid pools: Q1=%.2f Q2=%.2f", mLiq.State[StateQsto1Carb], mLiq.State[StateQsto2Carb])
	}

	// 2. Fasting zero-carb correction keeps all carb pools at 0 and LowFatCarbConstraintFloor at 0.
	mFast := NewStubbingtonModel(83.90, 220.0, 1.25, 480.0)
	mFast.AddInsulin(2.0)
	runSteps(mFast, 60)
	if mFast.Gut.LowFatCarbConstraintFloor != 0.0 {
		t.Fatalf("fasting LowFatCarbConstraintFloor = %.4f, want 0.0", mFast.Gut.LowFatCarbConstraintFloor)
	}
	if tot := mFast.State[StateQsto1Carb] + mFast.State[StateQsto2Carb] + mFast.State[StateQstoLiqCarb] + mFast.State[StateQstoLiq2Carb] + mFast.State[StateQgutCarb]; tot != 0.0 {
		t.Fatalf("fasting correction created carb mass: %.4f mg", tot)
	}
}
