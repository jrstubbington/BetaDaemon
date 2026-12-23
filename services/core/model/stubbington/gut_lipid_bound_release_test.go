package stubbington

import (
	"math"
	"testing"
)

func TestLipidBoundReleaseHalfLife(t *testing.T) {
	if LipidBoundReleaseScale != 3.0 {
		t.Fatalf("LipidBoundReleaseScale = %.2f, want 3.00", LipidBoundReleaseScale)
	}

	measureRate := func(fatGrams, fatBrakeScale float64) (kEff, halfLifeMin float64) {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 30.0)
		m.Gut.FatBrakeScale = fatBrakeScale
		state := make([]float64, NumStates)
		state[StateQsto_LipidBound] = 30000.0 // 30g trapped carbs
		state[StateQstoFat] = fatGrams * 1000.0
		ctx := &StepContext{
			BW:            83.91,
			TimeSinceMeal: 30.0,
			WallClockHour: 12.0,
		}
		_, derivs := m.Gut.ComputeDerivatives(state, ctx, 0.0, 110.0)
		kEff = -derivs[StateQsto_LipidBound] / state[StateQsto_LipidBound]
		halfLifeMin = math.Ln2 / kEff
		return kEff, halfLifeMin
	}

	// Moderate (60g) and high (80g) gastric fat loads under live FatBrakeScale=1.25.
	k60, t60 := measureRate(60.0, 1.25)
	k80, t80 := measureRate(80.0, 1.25)
	if t60 <= 120.0 || t60 >= 200.0 {
		t.Errorf("60g fat (s=1.25): kEff=%.5f/min t1/2=%.1f min, want t1/2 in (120, 200) (~153 min)", k60, t60)
	}
	if t80 <= 220.0 || t80 >= 360.0 {
		t.Errorf("80g fat (s=1.25): kEff=%.5f/min t1/2=%.1f min, want t1/2 in (220, 360) (~290 min)", k80, t80)
	}
	if !(k80 < k60) {
		t.Errorf("expected fat occlusion to keep 80g release slower than 60g: k80=%.5f k60=%.5f", k80, k60)
	}

	// Default FatBrakeScale=1.0 should also be scaled 3.0x and stay ordered.
	k60Def, t60Def := measureRate(60.0, 1.0)
	k80Def, t80Def := measureRate(80.0, 1.0)
	if !(k60Def > k60 && k80Def > k80 && k80Def < k60Def) {
		t.Errorf("unexpected s=1.0 ordering: k60Def=%.5f (t1/2=%.1f) k80Def=%.5f (t1/2=%.1f) vs s=1.25 k60=%.5f k80=%.5f",
			k60Def, t60Def, k80Def, t80Def, k60, k80)
	}

	// Complete fat occlusion floor: never drops below 3.0 * 0.010 * 0.02 = 0.0006/min.
	kFloor, _ := measureRate(1000.0, 1.25)
	if kFloor < 0.0006 {
		t.Errorf("full-occlusion drain floor = %.6f/min, want >= 0.000600/min", kFloor)
	}
}
