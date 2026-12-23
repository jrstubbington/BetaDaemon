package stubbington

import (
	"math"
	"testing"
)

func TestLowFatPhaseSepEmptyStomachUnchanged(t *testing.T) {
	m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	// Low-fat/low-protein solid meal (68g C, 32g sugar, 4g F, 4g P) on an empty stomach.
	m.AddMeal(68.0, 32.0, 4.0, 4.0, 2.0, 75.0)

	if got := m.State[StateQsto2Carb]; got != 0.0 {
		t.Fatalf("empty-stomach low-fat solid meal routed %.2f mg into StateQsto2Carb, want 0.0", got)
	}
	totMg := m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] + m.State[StateQsto2Carb] + m.State[StateQsto_LipidBound]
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
	wantQsto2Mg := unentrainedSugar * LowFatPriorFatLiquidSugarFrac * 1000.0

	if math.Abs(m.State[StateQsto2Carb]-wantQsto2Mg) > 1e-6 {
		t.Fatalf("prior-fat low-fat meal StateQsto2Carb = %.4f mg, want %.4f mg (50%% of unentrained sugar)",
			m.State[StateQsto2Carb], wantQsto2Mg)
	}
	totMg := m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] + m.State[StateQsto2Carb] + m.State[StateQsto_LipidBound]
	if math.Abs(totMg-carbs*1000.0) > 1e-6 {
		t.Fatalf("carb mass not conserved: got %.4f mg, want %.4f mg", totMg, carbs*1000.0)
	}

	// Verify 0-60m BG rise and Ra are accelerated relative to an identical meal with 0% bypass.
	mNoBypass := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	mNoBypass.State[StateQstoFat] = 50000.0
	mNoBypass.AddMeal(carbs, sugars, fat, prot, fiber, 75.0)
	mNoBypass.State[StateQsto1Carb] += mNoBypass.State[StateQsto2Carb]
	mNoBypass.State[StateQsto2Carb] = 0.0

	runSteps(m, 45)
	runSteps(mNoBypass, 45)
	if m.GetBG() <= mNoBypass.GetBG() {
		t.Fatalf("expected Magenstrasse bypass to accelerate 45m BG rise over prior fat: bypass=%.2f noBypass=%.2f",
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
}
