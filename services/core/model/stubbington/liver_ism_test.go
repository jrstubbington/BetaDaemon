package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestLiverISMInvarianceAndFallback(t *testing.T) {
	runEGPAt := func(ism float64) float64 {
		m := NewStubbingtonModel(81.87, 150.0, 1.1, 360.0)
		m.Liver.ISM = ism
		m.State[StateId] = m.Liver.Ipb + 80.0
		m.State[StateXs] = 40.0
		ins := InsulinOutput{I: m.Liver.Ipb + 80.0, Id: m.Liver.Ipb + 80.0}
		endo := m.Endocrine.GetCurrentOutputs(m.State)
		gut := GutOutput{FFA: 450.0}
		ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0}
		out, _ := m.Liver.ComputeDerivatives(m.State, ctx, ins, endo, gut, m.State[StateGp], m.State[StateGt], 0, m.State[StateXs], 0)
		return out.EGP
	}

	egpZero := runEGPAt(0.0)
	egpOne := runEGPAt(1.0)
	if egpZero != egpOne {
		t.Fatalf("zero-ISM fallback mismatch: EGP(0.0)=%.15f != EGP(1.0)=%.15f", egpZero, egpOne)
	}

	sim := func(applyOnline bool) (bg, sumEGP float64) {
		m := NewStubbingtonModel(81.87, 150.0, 1.1, 360.0)
		if applyOnline {
			m.SetOnlineISM(1.0)
		}
		m.AddMeal(50.0, 20.0, 10.0, 15.0, 3.0, 65.0)
		m.AddInsulin(6.0)
		for i := 0; i < 36; i++ {
			for s := 0; s < 20; s++ {
				m.SetStateVector(solver.Integrate(0.0, m.GetStateVector(), 0.25, m.Equations))
			}
			sumEGP += m.GetDiagnostics().EGP * m.Gut.BW * 5.0 / 1000.0
		}
		return m.GetBG(), sumEGP
	}

	b0, e0 := sim(false)
	b1, e1 := sim(true)
	if b0 != b1 || e0 != e1 {
		t.Fatalf("SetOnlineISM(1.0) not bit-for-bit identical: default(BG=%.15f, EGP=%.15f) vs online(BG=%.15f, EGP=%.15f)", b0, e0, b1, e1)
	}
}

func TestLiverISMMonotonicEGPResponse(t *testing.T) {
	// Direct derivative monotonicity at fixed Id > Ipb and Xs > 0.
	derivEGP := func(ism float64) float64 {
		m := NewStubbingtonModel(81.87, 150.0, 1.1, 360.0)
		m.Liver.ISM = ism
		m.State[StateId] = m.Liver.Ipb + 80.0
		m.State[StateXs] = 40.0
		ins := InsulinOutput{I: m.Liver.Ipb + 80.0, Id: m.Liver.Ipb + 80.0}
		endo := m.Endocrine.GetCurrentOutputs(m.State)
		gut := GutOutput{FFA: 450.0}
		ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0}
		out, _ := m.Liver.ComputeDerivatives(m.State, ctx, ins, endo, gut, m.State[StateGp], m.State[StateGt], 0, m.State[StateXs], 0)
		return out.EGP
	}

	d075, d100, d125 := derivEGP(0.75), derivEGP(1.00), derivEGP(1.25)
	if !(d075 > d100 && d100 > d125) {
		t.Fatalf("expected strictly decreasing EGP as l.ISM rises: EGP(0.75)=%.6f EGP(1.00)=%.6f EGP(1.25)=%.6f", d075, d100, d125)
	}

	// Full 3h post-meal simulation under SetOnlineISM(0.75 / 1.00 / 1.25).
	sim := func(ism float64) float64 {
		m := NewStubbingtonModel(81.87, 150.0, 1.1, 360.0)
		m.SetOnlineISM(ism)
		m.AddMeal(50.0, 20.0, 10.0, 15.0, 3.0, 65.0)
		m.AddInsulin(6.0)
		sumEGP := 0.0
		for i := 0; i < 36; i++ {
			for s := 0; s < 20; s++ {
				m.SetStateVector(solver.Integrate(0.0, m.GetStateVector(), 0.25, m.Equations))
			}
			sumEGP += m.GetDiagnostics().EGP * m.Gut.BW * 5.0 / 1000.0
		}
		if math.IsNaN(sumEGP) {
			t.Fatalf("NaN EGP at ISM=%.2f", ism)
		}
		return sumEGP
	}

	e075, e100, e125 := sim(0.75), sim(1.00), sim(1.25)
	if !(e075 > e100 && e100 > e125) {
		t.Fatalf("expected ∫EGP(0.75) > ∫EGP(1.00) > ∫EGP(1.25), got %.4f / %.4f / %.4f g", e075, e100, e125)
	}
}
