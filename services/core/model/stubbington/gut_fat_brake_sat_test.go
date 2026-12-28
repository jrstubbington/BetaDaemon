package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestGastricFatBrakeSaturation(t *testing.T) {
	// 1. Exact zero-fat invariance.
	if got := SaturatedGastricFatGrams(0); got != 0 {
		t.Fatalf("expected SaturatedGastricFatGrams(0) == 0, got %.12f", got)
	}
	if got := SaturatedGastricFatGrams(-5.0); got != 0 {
		t.Fatalf("expected SaturatedGastricFatGrams(-5) == 0, got %.12f", got)
	}
	mZero := NewStubbingtonModel(83.90, 110.0, 1.1, 360.0)
	mZero.AddMealWithViscosity(50.0, 5.0, 0.0, 10.0, 2.0, 55.0, 0.35, "test")
	ctx := &StepContext{BW: mZero.Params.BW, WallClockHour: 12.0}
	_, dZero := mZero.Gut.ComputeDerivatives(mZero.State, ctx, mZero.DisposalIpb, 110.0)
	if mZero.State[StateQstoFat] != 0 || dZero[StateQstoFat] != 0 {
		t.Fatalf("expected zero-fat invariance, got QstoFat=%.6f dQstoFat=%.6f", mZero.State[StateQstoFat], dZero[StateQstoFat])
	}

	// 2. Near-linear equivalence at low fat (<= 10gF).
	s5 := SaturatedGastricFatGrams(5.0)
	if math.Abs(s5-5.0)/5.0 > 0.005 {
		t.Fatalf("expected SaturatedGastricFatGrams(5) within 0.5%% of 5.0, got %.6f", s5)
	}
	s10 := SaturatedGastricFatGrams(10.0)
	if math.Abs(s10-10.0)/10.0 > 0.02 {
		t.Fatalf("expected SaturatedGastricFatGrams(10) within 2%% of 10.0, got %.6f", s10)
	}

	// 3. Smooth monotonic asymptotic saturation toward 45g on heavy-fat meals (80-160gF).
	s80 := SaturatedGastricFatGrams(80.0)
	s120 := SaturatedGastricFatGrams(120.0)
	s160 := SaturatedGastricFatGrams(160.0)
	if !(s10 < s80 && s80 < s120 && s120 < s160 && s160 < GastricFatBrakeSatG) {
		t.Fatalf("expected strictly monotonic saturation < 45g: 10=%.3f 80=%.3f 120=%.3f 160=%.3f", s10, s80, s120, s160)
	}
	if s80 < 41.5 || s160 < 44.8 {
		t.Fatalf("unexpected heavy-fat saturation values: s80=%.3f s160=%.3f", s80, s160)
	}

	// End-to-end pyloric brake check: 160gF vs 80gF differs by < 0.015 (smoothly capped).
	brakeAt := func(fatG float64) float64 {
		m := NewStubbingtonModel(83.90, 110.0, 1.1, 360.0)
		m.AddMealWithViscosity(80.0, 10.0, fatG, 30.0, 4.0, 55.0, 0.55, "test")
		_, derivs := m.Gut.ComputeDerivatives(m.State, &StepContext{BW: m.Params.BW, WallClockHour: 18.0}, m.DisposalIpb, 110.0)
		return derivs[StatePyloricBrake]
	}
	b80, b160 := brakeAt(80.0), brakeAt(160.0)
	if math.Abs(b160-b80) > 0.015 {
		t.Fatalf("expected saturated pyloric brake drive between 80gF (%.6f) and 160gF (%.6f)", b80, b160)
	}

	// 4. Exact 18h carb mass conservation (90.000g on 100C/70F/40P, F=0.90).
	m := NewStubbingtonModel(83.90, 110.0, 1.1, 360.0)
	m.SetWallClockHour(18.0)
	m.AddMealWithViscosity(100.0, 10.0, 70.0, 40.0, 5.0, 60.0, 0.55, "test")
	m.AddInsulin(12.0)
	sc := solver.NewScratchBuffer(NumStates)
	totalRaCarbG := 0.0
	for step := 1; step <= 1080; step++ {
		next := solver.IntegrateFast(float64(step-1), m.State, 1.0, m.EquationsInto, sc)
		copy(m.State, next)
		m.AdvanceForcingClocks(1.0)
		totalRaCarbG += m.Gut.KPortal * m.State[StateGPortal] / 1000.0
	}
	if math.Abs(totalRaCarbG-90.0) > 0.05 {
		t.Fatalf("expected 18h carb mass conservation ~90.000g, got %.4fg", totalRaCarbG)
	}
	if endLB := m.State[StateQsto_LipidBound] / 1000.0; endLB > 0.01 {
		t.Fatalf("expected empty Qsto_LipidBound at 18h, got %.4fg", endLB)
	}
}
