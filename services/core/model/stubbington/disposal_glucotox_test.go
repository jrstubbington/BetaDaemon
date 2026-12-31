package stubbington

import (
	"math"
	"testing"
)

func TestSlowGlucotoxFactorCurve(t *testing.T) {
	cases := []struct {
		name string
		bg   float64
		want float64
	}{
		{"disabled_zero", 0.0, 1.0},
		{"negative", -50.0, 1.0},
		{"nan", math.NaN(), 1.0},
		{"inf", math.Inf(1), 1.0},
		{"fasting_110", 110.0, 1.0},
		{"threshold_160", 160.0, 1.0},
		{"elevated_200", 200.0, 1.0 - 0.35*(40.0/120.0)},
		{"high_240", 240.0, 1.0 - 0.35*(80.0/160.0)},
	}
	for _, tc := range cases {
		got := SlowGlucotoxFactor(tc.bg)
		if math.Abs(got-tc.want) > 1e-12 {
			t.Errorf("%s: SlowGlucotoxFactor(%v) = %.12f, want %.12f", tc.name, tc.bg, got, tc.want)
		}
	}

	prev := 1.0
	for bg := 165.0; bg <= 400.0; bg += 15.0 {
		f := SlowGlucotoxFactor(bg)
		if f >= prev {
			t.Fatalf("expected strictly decreasing factor at bg=%.0f: %.6f >= %.6f", bg, f, prev)
		}
		if f <= 1.0-SlowGlucotoxMaxDrop {
			t.Fatalf("expected asymptotic floor > %.2f at bg=%.0f, got %.6f", 1.0-SlowGlucotoxMaxDrop, bg, f)
		}
		prev = f
	}
}

func TestSlowGlucotoxFastingEquilibriumAndNumStates(t *testing.T) {
	if NumStates != 53 {
		t.Fatalf("NumStates = %d, want 53", NumStates)
	}
	ref := NewStubbingtonModel(80.0, 110.0, 1.0, 360.0)
	refDerivs := ref.Equations(0, ref.State)
	if math.Abs(refDerivs[StateGp]) > 1e-9 {
		t.Fatalf("ref fasting |dGp/dt| = %.3e, want <= 1e-9", math.Abs(refDerivs[StateGp]))
	}
	if math.Abs(ref.ComputeIOB()) > 1e-9 {
		t.Fatalf("ref fasting |IOB| = %.3e, want <= 1e-9", math.Abs(ref.ComputeIOB()))
	}

	for _, g72 := range []float64{0.0, 110.0, 160.0} {
		m := NewStubbingtonModel(80.0, 110.0, 1.0, 360.0)
		m.SetTrailing72hBG(g72)
		d := m.Equations(0, m.State)
		if math.Abs(d[StateGp]-refDerivs[StateGp]) > 1e-12 {
			t.Errorf("g72=%.0f: dGp/dt mismatch %.3e vs %.3e", g72, d[StateGp], refDerivs[StateGp])
		}
		if math.Abs(m.ComputeIOB()) > 1e-9 {
			t.Errorf("g72=%.0f: fasting |IOB| = %.3e, want <= 1e-9", g72, math.Abs(m.ComputeIOB()))
		}
	}
}

func TestSlowGlucotoxAttenuatesHighTrailingDisposalAndEvolvesCausally(t *testing.T) {
	simPeakDrop := func(g72 float64) float64 {
		m := NewStubbingtonModel(80.0, 110.0, 1.0, 360.0)
		m.SetWallClockHour(12.0)
		m.SetTrailing72hBG(g72)
		m.InjectBG(200.0)
		m.AddInsulin(2.0)
		startBG := m.GetPlasmaBG()
		minBG := startBG
		for i := 0; i < 180; i++ {
			m.Step(0, 1.0)
			if bg := m.GetPlasmaBG(); bg < minBG {
				minBG = bg
			}
		}
		return startBG - minBG
	}

	dropNeutral := simPeakDrop(110.0)
	dropHigh := simPeakDrop(240.0)
	if dropHigh >= dropNeutral-2.0 {
		t.Fatalf("expected attenuated drop under Trailing72hBG=240: high=%.2f vs neutral=%.2f", dropHigh, dropNeutral)
	}

	// Clone preserves Trailing72hBG.
	m := NewStubbingtonModel(80.0, 110.0, 1.0, 360.0)
	m.SetTrailing72hBG(220.0)
	cloned := m.Clone().(*StubbingtonModel)
	if cloned.Trailing72hBG != 220.0 {
		t.Fatalf("Clone lost Trailing72hBG: got %.2f, want 220.0", cloned.Trailing72hBG)
	}

	// Causal EWMA decay toward G = 110 with tau = 4320m over 60 minutes.
	m.AdvanceForcingClocks(60.0)
	want := 220.0 + (1.0-math.Exp(-60.0/SlowGlucotoxTauMin))*(110.0-220.0)
	if math.Abs(m.Trailing72hBG-want) > 1e-6 {
		t.Fatalf("AdvanceForcingClocks(60): got %.6f, want %.6f", m.Trailing72hBG, want)
	}

	// Disabled (0) stays strictly disabled.
	m.SetTrailing72hBG(0.0)
	m.AdvanceForcingClocks(60.0)
	if m.Trailing72hBG != 0.0 {
		t.Fatalf("disabled Trailing72hBG drifted to %.6f", m.Trailing72hBG)
	}
}
