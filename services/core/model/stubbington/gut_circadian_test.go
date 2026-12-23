package stubbington

import (
	"math"
	"testing"
)

func TestCircadianGastricFactorDefaults(t *testing.T) {
	tests := []struct {
		name string
		hour float64
		want float64
	}{
		{name: "nocturnal nadir 01:30", hour: 1.5, want: 0.70},
		{name: "daytime peak 13:30", hour: 13.5, want: 1.00},
		{name: "midpoint morning 07:30", hour: 7.5, want: 0.85},
		{name: "midpoint evening 19:30", hour: 19.5, want: 0.85},
		{name: "unknown negative wall clock", hour: -1.0, want: 1.00},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := CircadianGastricFactor(tc.hour, CircadianGastricAmp, CircadianGastricNadirHour)
			if math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("CircadianGastricFactor(%.2f, %.2f, %.2f) = %.9f, want %.9f",
					tc.hour, CircadianGastricAmp, CircadianGastricNadirHour, got, tc.want)
			}
		})
	}
}

func TestGutSubsystemCircadianEmptyingNadirVsPeak(t *testing.T) {
	m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	baseState := m.State
	baseState[StateQsto2Carb] = 25000.0 // 25 g liquid chyme ready to empty into duodenum

	evalAtHour := func(hour float64) (dQsto2, dQgut float64) {
		ctx := &StepContext{
			WallClockHour: hour,
			BW:            m.Params.BW,
		}
		_, derivs := m.Gut.ComputeDerivatives(baseState[:], ctx, m.Params.Ipb, 110.0)
		return derivs[StateQsto2Carb], derivs[StateQgutCarb]
	}

	nightDQsto2, nightDQgut := evalAtHour(1.5)
	dayDQsto2, dayDQgut := evalAtHour(13.5)

	nightEmptying := -nightDQsto2
	dayEmptying := -dayDQsto2
	if dayEmptying <= 0 || nightEmptying <= 0 {
		t.Fatalf("expected positive Qsto2 emptying at both hours, got night=%.4f day=%.4f", nightEmptying, dayEmptying)
	}

	ratio := nightEmptying / dayEmptying
	if math.Abs(ratio-0.70) > 0.02 {
		t.Fatalf("expected night/day Qsto2 emptying ratio ~0.70, got %.4f (night=%.4f day=%.4f)",
			ratio, nightEmptying, dayEmptying)
	}

	if nightDQgut >= dayDQgut {
		t.Fatalf("expected slower Qgut inflow at 01:30 than 13:30, got night=%.4f day=%.4f", nightDQgut, dayDQgut)
	}
}
