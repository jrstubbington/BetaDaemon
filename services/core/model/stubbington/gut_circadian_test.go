package stubbington

import (
	"math"
	"testing"
)

func evalDefaultCircadian(hour float64) float64 {
	return CircadianGastricFactor(
		hour,
		CircadianGastricAmp,
		CircadianGastricEveStartHour,
		CircadianGastricEveEndHour,
		CircadianGastricMornStartHour,
		CircadianGastricMornEndHour,
	)
}

func TestCircadianGastricFactorDefaults(t *testing.T) {
	tests := []struct {
		name string
		hour float64
		want float64
	}{
		{name: "daytime plateau start 08:00", hour: 8.0, want: 1.00},
		{name: "daytime plateau 14:00", hour: 14.0, want: 1.00},
		{name: "daytime plateau end 20:00", hour: 20.0, want: 1.00},
		{name: "evening ramp midpoint 21:00", hour: 21.0, want: 0.825},
		{name: "nocturnal trough start 22:00", hour: 22.0, want: 0.65},
		{name: "midnight before 23:59", hour: 23.0 + 59.0/60.0, want: 0.65},
		{name: "midnight wrap 24:00", hour: 24.0, want: 0.65},
		{name: "midnight 00:00", hour: 0.0, want: 0.65},
		{name: "midnight after 00:01", hour: 1.0 / 60.0, want: 0.65},
		{name: "nocturnal trough 01:30", hour: 1.5, want: 0.65},
		{name: "nocturnal trough end 03:30", hour: 3.5, want: 0.65},
		{name: "morning ramp midpoint 05:45", hour: 5.75, want: 0.825},
		{name: "unknown negative wall clock", hour: -1.0, want: 1.00},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := evalDefaultCircadian(tc.hour)
			if math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("CircadianGastricFactor(%.4f) = %.9f, want %.9f", tc.hour, got, tc.want)
			}
		})
	}
}

func TestCircadianGastricFactorMonotonicTransitions(t *testing.T) {
	// Evening ramp 20:00 -> 22:00 must decrease monotonically from 1.00 to 0.65.
	prev := evalDefaultCircadian(20.0)
	for m := 5; m <= 120; m += 5 {
		h := 20.0 + float64(m)/60.0
		cur := evalDefaultCircadian(h)
		if cur >= prev {
			t.Fatalf("evening ramp not strictly decreasing at h=%.2f: cur=%.9f >= prev=%.9f", h, cur, prev)
		}
		prev = cur
	}
	if math.Abs(prev-0.65) > 1e-9 {
		t.Fatalf("evening ramp end = %.9f, want 0.65", prev)
	}

	// Morning ramp 03:30 -> 08:00 must increase monotonically from 0.65 to 1.00.
	prev = evalDefaultCircadian(3.5)
	for m := 5; m <= 270; m += 5 {
		h := 3.5 + float64(m)/60.0
		cur := evalDefaultCircadian(h)
		if cur <= prev {
			t.Fatalf("morning ramp not strictly increasing at h=%.2f: cur=%.9f <= prev=%.9f", h, cur, prev)
		}
		prev = cur
	}
	if math.Abs(prev-1.00) > 1e-9 {
		t.Fatalf("morning ramp end = %.9f, want 1.00", prev)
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
	dayDQsto2, dayDQgut := evalAtHour(14.0)

	nightEmptying := -nightDQsto2
	dayEmptying := -dayDQsto2
	if dayEmptying <= 0 || nightEmptying <= 0 {
		t.Fatalf("expected positive Qsto2 emptying at both hours, got night=%.4f day=%.4f", nightEmptying, dayEmptying)
	}

	ratio := nightEmptying / dayEmptying
	if math.Abs(ratio-0.65) > 0.02 {
		t.Fatalf("expected night/day Qsto2 emptying ratio ~0.65, got %.4f (night=%.4f day=%.4f)",
			ratio, nightEmptying, dayEmptying)
	}

	if nightDQgut >= dayDQgut {
		t.Fatalf("expected slower Qgut inflow at 01:30 than 14:00, got night=%.4f day=%.4f", nightDQgut, dayDQgut)
	}

	// Disabling EnableCircadianGastric must keep night and day emptying identical.
	m.Gut.EnableCircadianGastric = false
	nightOff, _ := evalAtHour(1.5)
	dayOff, _ := evalAtHour(14.0)
	if math.Abs(nightOff-dayOff) > 1e-9 {
		t.Fatalf("expected identical emptying with EnableCircadianGastric=false, got night=%.6f day=%.6f", nightOff, dayOff)
	}
}
