package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestLiverSubIpbFastingEquilibriumInvariance(t *testing.T) {
	m := NewStubbingtonModel(83.90, 110.0, 1.50, 360.0)
	m.EnableAutoBasal = false
	m.InjectBG(110.0)

	derivs := m.Equations(0, m.GetStateVector())
	dgdt := derivs[StateGp] / m.Params.VG
	if math.Abs(dgdt) >= 1e-3 {
		t.Fatalf("expected flat fasting equilibrium |dG/dt(0)| < 1e-3, got %+.6f mg/dL/min", dgdt)
	}

	// Verify I == Ipb and I > Ipb remain strictly identical (no lift above basal).
	egpAt := func(iRatio float64) float64 {
		mc := NewStubbingtonModel(83.90, 110.0, 1.50, 360.0)
		mc.InjectBG(110.0)
		ipb := mc.Liver.Ipb
		ins := InsulinOutput{I: iRatio * ipb, Id: ipb}
		endo := mc.Endocrine.GetCurrentOutputs(mc.State)
		gut := GutOutput{FFA: 450.0}
		ctx := &StepContext{BW: mc.Params.BW, WallClockHour: 12.0}
		out, _ := mc.Liver.ComputeDerivatives(mc.State, ctx, ins, endo, gut, mc.State[StateGp], mc.State[StateGt], 0, 0, 0)
		return out.EGP
	}
	// Verify I > Ipb has zero sub-Ipb lift while engaging direct plasma-I
	// glycogenolysis suppression (L3b_DirectI50) matching the analytical formula.
	mc := NewStubbingtonModel(83.90, 110.0, 1.50, 360.0)
	mc.InjectBG(110.0)
	ipb := mc.Liver.Ipb
	e10 := egpAt(1.0)
	e15 := egpAt(1.5)
	if !(e15 < e10) {
		t.Fatalf("expected direct plasma-I suppression EGP(1.5*Ipb) < EGP(1.0*Ipb): %.15f vs %.15f", e15, e10)
	}
	hepISM := mc.Liver.ISM
	if hepISM <= 0 {
		hepISM = 1.0
	}
	glycFrac := mc.State[StateGlycogen] / (mc.State[StateGlycogen] + mc.Liver.KmGlycogen)
	glyc10 := mc.Liver.VmaxGlycogenolysis * glycFrac * CircadianDawnEGPFactor(12.0, mc.Liver.ADawn)
	expectedSupp := 1.0 / (1.0 + mc.Liver.KGlycInsulin*hepISM*HepaticDirectInsulinFrac*(0.5*ipb))
	wantE15 := glyc10*expectedSupp + mc.Liver.VmaxGNG
	if math.Abs(e15-wantE15) > 1e-9 {
		t.Fatalf("expected EGP(1.5*Ipb)=%.12f (no sub-Ipb lift, direct-I suppression only), got %.12f", wantE15, e15)
	}
}

func TestLiverSubIpbAutoSuspendStepResponse(t *testing.T) {
	// BG-clamped (110 mg/dL) 30-min AutoSuspend step:
	// 1.50 -> 0.00 [0..30m] -> 2.50 [30..60m] -> 1.50 U/h.
	mc := NewStubbingtonModel(83.90, 110.0, 1.50, 360.0)
	mc.EnableAutoBasal = false
	mc.InjectBG(110.0)
	gp0, gt0 := mc.State[StateGp], mc.State[StateGt]
	toGh := mc.Params.BW * 60.0 / 1000.0
	egp0 := mc.GetDiagnostics().EGP * toGh

	maxDEGP := 0.0
	peakMin := 0
	for min := 1; min <= 180; min++ {
		switch {
		case min <= 30:
			mc.SetBasalRate(0.0)
		case min <= 60:
			mc.SetBasalRate(2.50)
		default:
			mc.SetBasalRate(1.50)
		}
		ns := solver.Integrate(0, mc.GetStateVector(), 1.0, mc.Equations)
		mc.SetStateVector(ns)
		mc.State[StateGp] = gp0
		mc.State[StateGt] = gt0
		mc.State[StateGcgm] = 110.0
		mc.AdvanceForcingClocks(1.0)
		if de := mc.GetDiagnostics().EGP*toGh - egp0; de > maxDEGP {
			maxDEGP = de
			peakMin = min
		}
	}
	if maxDEGP < 1.70 || maxDEGP > 2.30 {
		t.Fatalf("expected max dEGP in [1.70, 2.30] g/h, got %+.3f g/h @ %dm", maxDEGP, peakMin)
	}
	if peakMin < 35 || peakMin > 55 {
		t.Fatalf("expected max dEGP peak in [35, 55] min, got %dm (%+.3f g/h)", peakMin, maxDEGP)
	}

	// Free-BG 30-min AutoSuspend bite.
	mf := NewStubbingtonModel(83.90, 110.0, 1.50, 360.0)
	mf.EnableAutoBasal = false
	mf.InjectBG(110.0)
	maxBG := 110.0
	for min := 1; min <= 180; min++ {
		switch {
		case min <= 30:
			mf.SetBasalRate(0.0)
		case min <= 60:
			mf.SetBasalRate(2.50)
		default:
			mf.SetBasalRate(1.50)
		}
		ns := solver.Integrate(0, mf.GetStateVector(), 1.0, mf.Equations)
		mf.SetStateVector(ns)
		mf.AdvanceForcingClocks(1.0)
		if bg := mf.GetBG(); bg > maxBG {
			maxBG = bg
		}
	}
	bite := maxBG - 110.0
	// Lower bound widened from 5.5 -> 4.5 after gating cortisol at IR < 0.40 (removing phantom cortisol boost during 30m suspend).
	if bite < 4.5 || bite > 7.5 {
		t.Fatalf("expected free-BG suspend bite in [4.5, 7.5] mg/dL, got %.2f mg/dL (maxBG=%.2f)", bite, maxBG)
	}
}

func TestLiverSubIpbMonotonicAndSafeCeiling(t *testing.T) {
	egpAt := func(iRatio float64) float64 {
		m := NewStubbingtonModel(83.90, 110.0, 1.50, 360.0)
		m.InjectBG(110.0)
		ipb := m.Liver.Ipb
		ins := InsulinOutput{I: iRatio * ipb, Id: ipb}
		endo := m.Endocrine.GetCurrentOutputs(m.State)
		gut := GutOutput{FFA: 450.0}
		ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0}
		out, _ := m.Liver.ComputeDerivatives(m.State, ctx, ins, endo, gut, m.State[StateGp], m.State[StateGt], 0, 0, 0)
		return out.EGP
	}

	e100 := egpAt(1.00)
	e075 := egpAt(0.75)
	e050 := egpAt(0.50)
	e025 := egpAt(0.25)
	e000 := egpAt(0.00)
	eNeg := egpAt(-0.50)

	if !(e100 < e075 && e075 < e050 && e050 < e025 && e025 < e000) {
		t.Fatalf("expected strictly monotonic EGP rise as I drops below Ipb: %.6f / %.6f / %.6f / %.6f / %.6f",
			e100, e075, e050, e025, e000)
	}
	if math.Abs(e050/e100-1.50) > 1e-6 {
		t.Fatalf("expected EGP(0.5*Ipb)/EGP(Ipb) = 1.50, got %.9f", e050/e100)
	}
	if math.Abs(e000/e100-1.75) > 1e-6 {
		t.Fatalf("expected EGP(0)/EGP(Ipb) = 1.75, got %.9f", e000/e100)
	}
	if eNeg != e000 {
		t.Fatalf("expected clamped ceiling for I < 0: EGP(-0.5*Ipb)=%.15f != EGP(0)=%.15f", eNeg, e000)
	}
	if e000 >= 5.0 {
		t.Fatalf("expected EGP(0) < 5.0 mg/kg/min safety ceiling, got %.6f", e000)
	}
}
