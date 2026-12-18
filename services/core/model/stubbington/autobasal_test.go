package stubbington

import (
	"math"
	"testing"
)

func TestEffectiveBasalRateCurve(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.20, 360.0)
	m.AutoBasalGain = 1.5

	// Disabled or non-positive AutoBasalGain returns BasalRateUHr flat.
	m.EnableAutoBasal = false
	for _, g := range []float64{50, 82.5, 140, 290, 600} {
		if got := m.effectiveBasalRate(g); got != 1.20 {
			t.Fatalf("EnableAutoBasal=false @ G=%.1f: got %.4f, want 1.20", g, got)
		}
	}

	m.EnableAutoBasal = true
	m.AutoBasalGain = 0.0
	if got := m.effectiveBasalRate(300); got != 1.20 {
		t.Fatalf("AutoBasalGain=0 @ G=300: got %.4f, want 1.20", got)
	}

	m.AutoBasalGain = 1.5
	cases := []struct {
		bg   float64
		mult float64
	}{
		{50.0, 0.0},
		{70.0, 0.0},
		{92.5, 0.5},
		{115.0, 1.0},
		{140.0, 1.0},
		{180.0, 1.0},
		{290.0, 1.25}, // 1 + 1.5 * 110 / 660
		{400.0, 1.5},  // 1 + 1.5 * 220 / 660
		{700.0, 1.5},  // capped at 1.5x
	}
	for _, tc := range cases {
		want := 1.20 * tc.mult
		got := m.effectiveBasalRate(tc.bg)
		if math.Abs(got-want) > 1e-12 {
			t.Errorf("G=%.1f: got %.12f, want %.12f (mult %.3f)", tc.bg, got, want, tc.mult)
		}
	}
}
