package stubbington

import (
	"math"
	"testing"
)

func TestEndoFFANHGUScalingAndClamping(t *testing.T) {
	if NumStates != 53 {
		t.Fatalf("NumStates = %d, want 53 (zero new ODE states)", NumStates)
	}
	if math.Abs(EndoFFANHGUGain-0.50) > 1e-12 {
		t.Fatalf("EndoFFANHGUGain = %.4f, want 0.50", EndoFFANHGUGain)
	}

	// Verify exact fasting equilibrium invariance at StateEndoFFA == 1.0.
	eq := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	if eq.State[StateEndoFFA] != 1.0 {
		t.Fatalf("fasting StateEndoFFA = %.4f, want 1.0", eq.State[StateEndoFFA])
	}
	eqD := eq.Equations(0, eq.GetStateVector())
	if math.IsNaN(eqD[StateGp]) || math.Abs(eqD[StateGp]) > 1e-6 {
		t.Fatalf("fasting dGp/dt = %.6e, want |dGp/dt| <= 1e-6", eqD[StateGp])
	}
	if iob := eq.ComputeIOB(); math.Abs(iob) > 1e-6 {
		t.Fatalf("fasting IOB = %.6e, want |IOB| <= 1e-6", iob)
	}
	if diag := eq.GetDiagnostics(); diag.NHGU != 0.0 {
		t.Fatalf("fasting NHGU = %.6f, want 0.0", diag.NHGU)
	}

	eval := func(endoFFA float64) (nhgu, dGlyc float64) {
		m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
		m.State[StateEndoFFA] = endoFFA
		m.State[StateGPortal] = 30000.0
		m.State[StateGlycogen] = 500.0
		m.State[StateSigma] = 5.5
		gp := 220.0 * m.Params.VG
		gt := 220.0 * m.Params.VG * (m.Params.K1 / m.Params.K2)
		ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0}
		ins := InsulinOutput{I: m.Params.Ipb * 10.0, Id: m.Params.Ipb * 6.0}
		gut := GutOutput{Ra: 6.0}
		endo := EndocrineOutput{}
		out, deriv := m.Liver.ComputeDerivatives(m.State, ctx, ins, endo, gut, gp, gt, 30.0, 10.0, 0.0)
		return out.NHGUDisposal, deriv[StateGlycogen]
	}

	baseNHGU, baseDGlyc := eval(1.0)
	if baseNHGU <= 0.05 {
		t.Fatalf("expected non-trivial baseline NHGU, got %.6f", baseNHGU)
	}

	cases := []struct {
		name    string
		endoFFA float64
		wantMul float64
	}{
		{"unprimed_1.0", 1.0, 1.00},
		{"half_primed_0.5", 0.5, 1.25},
		{"fully_primed_0.0", 0.0, 1.50},
		{"clamp_low_-0.5", -0.5, 1.50},
		{"clamp_high_1.5", 1.5, 1.00},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nhgu, dGlyc := eval(tc.endoFFA)
			gotMul := nhgu / baseNHGU
			if math.Abs(gotMul-tc.wantMul) > 1e-12 {
				t.Fatalf("EndoFFA=%.2f: NHGU ratio = %.12f, want %.12f (nhgu=%.6f, base=%.6f)",
					tc.endoFFA, gotMul, tc.wantMul, nhgu, baseNHGU)
			}
			// Hepatic glycogen mass conservation: every unit of added NHGU enters dGlycogen/dt.
			if math.Abs((dGlyc-baseDGlyc)-(nhgu-baseNHGU)) > 1e-12 {
				t.Fatalf("glycogen mass conservation broken at EndoFFA=%.2f: dGlycDiff=%.12f nhguDiff=%.12f",
					tc.endoFFA, dGlyc-baseDGlyc, nhgu-baseNHGU)
			}
		})
	}
}
