package stubbington

import (
	"math"
	"testing"
)

func TestCompGNGReciprocityScaleAtDepletedAndFastingGlycogen(t *testing.T) {
	if math.Abs(CompGNGReciprocityScale-0.35) > 1e-12 {
		t.Fatalf("expected CompGNGReciprocityScale == 0.35, got %.6f", CompGNGReciprocityScale)
	}

	m := NewStubbingtonModel(83.90, 110.0, 1.1, 360.0)
	ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0, TimeSinceMeal: 360.0}
	ins := InsulinOutput{I: m.DisposalIpb, Id: m.DisposalIpb}
	endo := m.Endocrine.GetCurrentOutputs(m.State)
	gut := GutOutput{FFA: 400.0}

	// 1. At fasting equilibrium (Glycogen == GlycogenFasting = 900), compGNG is exactly 0.
	if math.Abs(m.State[StateGlycogen]-m.Liver.GlycogenFasting) > 1e-9 {
		t.Fatalf("expected fasting glycogen %.1f, got %.1f", m.Liver.GlycogenFasting, m.State[StateGlycogen])
	}
	dFast := m.Equations(0, m.GetStateVector())
	if math.Abs(dFast[StateGp]) > 1e-3 {
		t.Fatalf("expected fasting equilibrium |dGp/dt| <= 1e-3, got %.6f", dFast[StateGp])
	}

	// 2. At depleted glycogen (360 mg/kg), verify exact analytical 0.35x compGNG delta
	//    against the same depleted glycogenogenesis baseline (Glycogen=360, VmaxGNG shifted).
	sDepl := append([]float64(nil), m.State...)
	sDepl[StateGlycogen] = 360.0
	outDepl, _ := m.Liver.ComputeDerivatives(sDepl, ctx, ins, endo, gut, m.State[StateGp], m.State[StateGt], 0, 0, 0)

	lNoComp := m.Liver
	lNoComp.GlycogenFasting = 360.0 // sets fastingGlycFactor == glycogenFactor so compGNG == 0
	outNoComp, _ := lNoComp.ComputeDerivatives(sDepl, ctx, ins, endo, gut, m.State[StateGp], m.State[StateGt], 0, 0, 0)

	fastingGlycFactor := m.Liver.GlycogenFasting / (m.Liver.GlycogenFasting + m.Liver.KmGlycogen)
	glycFactor := 360.0 / (360.0 + m.Liver.KmGlycogen)
	rawComp := 0.90 * m.Liver.VmaxGlycogenolysis * (fastingGlycFactor - glycFactor)
	if rawComp > 0.75 {
		rawComp = 0.75
	}
	wantDelta := rawComp * CompGNGReciprocityScale
	gotDelta := outDepl.EGP - outNoComp.EGP
	if math.Abs(gotDelta-wantDelta) > 1e-9 {
		t.Fatalf("depleted glycogen compGNG EGP delta = %.9f mg/kg/min, want %.9f (0.35x of %.9f)",
			gotDelta, wantDelta, rawComp)
	}
}
