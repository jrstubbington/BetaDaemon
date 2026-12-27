package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestEmptyGutModifierReset(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	m.SetWallClockHour(12.0)

	// High-GI (90) + high-fiber (15g / 50g carbs) meal elevates Kabs and FiberSlowing.
	m.AddMeal(50.0, 10.0, 5.0, 10.0, 15.0, 90.0)
	if m.Gut.Kabs <= m.Gut.BaseKabs {
		t.Fatalf("expected elevated Kabs for GI=90, got %.5f <= BaseKabs %.5f", m.Gut.Kabs, m.Gut.BaseKabs)
	}
	if m.Gut.FiberSlowing <= 0 {
		t.Fatalf("expected positive FiberSlowing for 15g fiber, got %.5f", m.Gut.FiberSlowing)
	}

	// Digest for 8 hours so stomach and gut empty completely (existingCarbG <= 1.0g).
	for min := 0; min < 480; min++ {
		next := solver.Integrate(float64(min%5), m.GetStateVector(), 1.0, m.Equations)
		m.SetStateVector(next)
		m.AdvanceWallClock(1.0)
	}

	remainingCarbG := (m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] +
		m.State[StateQsto_LipidBound] + m.State[StateQsto2Carb] + m.State[StateQgutCarb]) / 1000.0
	if remainingCarbG > 1.0 {
		t.Fatalf("expected empty gut/stomach (<=1g carbs) after 8h, got %.4fg", remainingCarbG)
	}

	// Subsequent neutral meal (GI=0, fiber=0) must cleanly reset Kabs and FiberSlowing.
	m.AddMeal(40.0, 10.0, 5.0, 10.0, 0.0, 0.0)
	if math.Abs(m.Gut.Kabs-m.Gut.BaseKabs) > 1e-9 {
		t.Fatalf("expected Kabs reset to BaseKabs (%.5f), got %.5f", m.Gut.BaseKabs, m.Gut.Kabs)
	}
	if m.Gut.FiberSlowing != 0.0 {
		t.Fatalf("expected FiberSlowing reset to 0.0, got %.6f", m.Gut.FiberSlowing)
	}

	// Verify EnableDynamicGI == false keeps Kabs = BaseKabs.
	mOff := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	mOff.Gut.EnableDynamicGI = false
	mOff.AddMeal(50.0, 10.0, 5.0, 10.0, 0.0, 95.0)
	if math.Abs(mOff.Gut.Kabs-mOff.Gut.BaseKabs) > 1e-9 {
		t.Fatalf("expected Kabs == BaseKabs when EnableDynamicGI=false, got %.5f", mOff.Gut.Kabs)
	}
}

func TestOverlappingMealMassWeighting(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	m.SetWallClockHour(12.0)

	// Meal 1: slow-GI (35), high-fiber (15g / 50g carbs)
	m.AddMeal(50.0, 5.0, 4.0, 8.0, 15.0, 35.0)
	for min := 0; min < 20; min++ {
		next := solver.Integrate(float64(min%5), m.GetStateVector(), 1.0, m.Equations)
		m.SetStateVector(next)
		m.AdvanceWallClock(1.0)
	}

	existingCarbG := (m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] +
		m.State[StateQsto_LipidBound] + m.State[StateQsto2Carb] +
		m.State[StateQstoLiqCarb] + m.State[StateQstoLiq2Carb] + m.State[StateQgutCarb]) / 1000.0
	if existingCarbG <= 1.0 {
		t.Fatalf("expected substantial active carb mass at t=20m, got %.2fg", existingCarbG)
	}

	oldKabs := m.Gut.Kabs
	oldFiber := m.Gut.FiberSlowing

	// Meal 2: fast-GI (90), zero-fiber snack
	const newCarbs = 40.0
	const newGI = 90.0
	m.AddMeal(newCarbs, 20.0, 2.0, 2.0, 0.0, newGI)

	targetKabs := m.Gut.BaseKabs * GIToKabsMultiplier(newGI)
	// Weight Kabs against total active carb mass (existingCarbG) so a small
	// snack cannot retroactively rewrite Kabs on pre-existing Qgut chyme.
	wantKabs := (oldKabs*existingCarbG + targetKabs*newCarbs) / (existingCarbG + newCarbs)
	if math.Abs(m.Gut.Kabs-wantKabs) > 1e-9 {
		t.Fatalf("Kabs mismatch: got %.6f, want %.6f", m.Gut.Kabs, wantKabs)
	}
	if !(m.Gut.Kabs > oldKabs && m.Gut.Kabs < targetKabs) {
		t.Fatalf("expected blended Kabs strictly between %.5f and %.5f, got %.5f", oldKabs, targetKabs, m.Gut.Kabs)
	}

	wantFiber := (oldFiber*existingCarbG + 0.0*newCarbs) / (existingCarbG + newCarbs)
	if math.Abs(m.Gut.FiberSlowing-wantFiber) > 1e-9 {
		t.Fatalf("FiberSlowing mismatch: got %.6f, want %.6f", m.Gut.FiberSlowing, wantFiber)
	}
	if !(m.Gut.FiberSlowing > 0 && m.Gut.FiberSlowing < oldFiber) {
		t.Fatalf("expected blended FiberSlowing strictly between 0 and %.5f, got %.5f", oldFiber, m.Gut.FiberSlowing)
	}
}
