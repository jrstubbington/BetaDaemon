package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestLiverDirectInsulinFastingEquilibriumInvariance(t *testing.T) {
	m := NewStubbingtonModel(83.90, 110.0, 1.50, 360.0)
	m.EnableAutoBasal = false
	m.InjectBG(110.0)

	derivs := m.Equations(0, m.GetStateVector())
	if math.Abs(derivs[StateGp]) > 1e-3 {
		t.Fatalf("expected flat fasting equilibrium |dGp/dt(0)| <= 1e-3, got %+.6f mg/kg/min", derivs[StateGp])
	}
	if dgdt := derivs[StateGp] / m.Params.VG; math.Abs(dgdt) >= 1e-3 {
		t.Fatalf("expected flat fasting equilibrium |dG/dt(0)| < 1e-3, got %+.6f mg/dL/min", dgdt)
	}
	if iob := m.ComputeIOB(); math.Abs(iob) > 1e-3 {
		t.Fatalf("expected |IOB| <= 1e-3 at fasting equilibrium, got %+.6f U", iob)
	}

	// Verify zero direct-I suppression contribution when I == Id == Ipb.
	ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0}
	endo := m.Endocrine.GetCurrentOutputs(m.State)
	gut := GutOutput{FFA: 450.0}
	ipb := m.Liver.Ipb
	outAtBasal, _ := m.Liver.ComputeDerivatives(m.State, ctx, InsulinOutput{I: ipb, Id: ipb}, endo, gut, m.State[StateGp], m.State[StateGt], 0, 0, 0)
	outZero := outAtBasal.EGP
	// Check I = 0.0? No, sub-Ipb lift fires for I < Ipb. Verify instead against Id = Ipb with I = Ipb.
	glycFrac := m.State[StateGlycogen] / (m.State[StateGlycogen] + m.Liver.KmGlycogen)
	want := m.Liver.VmaxGlycogenolysis*glycFrac*CircadianDawnEGPFactor(12.0, m.Liver.ADawn) + m.Liver.VmaxGNG
	if math.Abs(outZero-want) > 1e-9 {
		t.Fatalf("expected EGP(I=Id=Ipb)=%.12f with zero direct-I suppression, got %.12f", want, outZero)
	}
}

func TestLiverDirectInsulinPromptBolusSuppressionVsPureId(t *testing.T) {
	// Clamped BG (110 mg/dL) step bolus (5.0U): compare actual EGP (L3b_DirectI50)
	// against pure Id-only suppression evaluated at the same state & Id (I = Ipb).
	m := NewStubbingtonModel(83.90, 110.0, 1.50, 360.0)
	m.EnableAutoBasal = false
	m.InjectBG(110.0)
	gp0, gt0 := m.State[StateGp], m.State[StateGt]
	toGh := m.Params.BW * 60.0 / 1000.0
	m.AddInsulin(5.0)

	var dEGPs [61]float64
	for min := 1; min <= 60; min++ {
		ns := solver.Integrate(0, m.GetStateVector(), 1.0, m.Equations)
		m.SetStateVector(ns)
		m.State[StateGp] = gp0
		m.State[StateGt] = gt0
		m.State[StateGcgm] = 110.0
		m.AdvanceForcingClocks(1.0)

		ctx := &StepContext{
			BW:                 m.Params.BW,
			WallClockHour:      m.WallClockHour,
			BasalInsulinRate:   m.BasalRateUHr * 6000.0 / 60.0,
			CaffeineNorm:       NormalizedCaffeineLoad(m.ActiveCaffeineLoadMg()),
			ActiveAlcoholGrams: m.ActiveAlcoholLoadGrams(),
		}
		insOut, _ := m.Insulin.ComputeDerivatives(m.State, ctx, ctx.BasalInsulinRate)
		gutOut, _ := m.Gut.ComputeDerivatives(m.State, ctx, insOut.Id, 110.0)
		endoOut := m.Endocrine.GetCurrentOutputs(m.State)
		dispOut, _ := m.Disposal.ComputeDerivatives(m.State, ctx, insOut, gp0, gt0, m.Params.Gpb, m.Params.VG, m.DisposalIpb, gutOut.Ra, endoOut.EpiEffect, gutOut.FFA)

		egpDirect, _ := m.Liver.ComputeDerivatives(m.State, ctx, insOut, endoOut, gutOut, gp0, gt0, dispOut.EffectiveX, m.State[StateXs], 0)
		// Reference pure-Id evaluation: keep Id identical, clamp I = max(Ipb, ...) -> Ipb so iDeviation == 0.
		insPureId := insOut
		insPureId.I = m.Liver.Ipb
		egpPureId, _ := m.Liver.ComputeDerivatives(m.State, ctx, insPureId, endoOut, gutOut, gp0, gt0, dispOut.EffectiveX, m.State[StateXs], 0)
		dEGPs[min] = (egpDirect.EGP - egpPureId.EGP) * toGh
	}

	if dEGPs[15] >= -0.1 {
		t.Fatalf("expected prompt direct-I EGP suppression at t=15m, got ΔEGP=%+.3f g/h", dEGPs[15])
	}
	if dEGPs[30] >= -0.5 || dEGPs[45] >= -0.5 {
		t.Fatalf("expected ΔEGP < -0.5 g/h vs pure Id at t=30m/45m, got %+.3f / %+.3f g/h", dEGPs[30], dEGPs[45])
	}
	if dEGPs[60] >= -0.5 {
		t.Fatalf("expected sustained direct-I EGP advantage at t=60m, got ΔEGP=%+.3f g/h", dEGPs[60])
	}
}

func TestLiverDirectInsulinSmoothRecoveryToBasal(t *testing.T) {
	m := NewStubbingtonModel(83.90, 110.0, 1.50, 360.0)
	m.InjectBG(110.0)
	ipb := m.Liver.Ipb
	endo := m.Endocrine.GetCurrentOutputs(m.State)
	gut := GutOutput{FFA: 450.0}
	ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0}

	egpAt := func(iMult float64) float64 {
		out, _ := m.Liver.ComputeDerivatives(m.State, ctx, InsulinOutput{I: iMult * ipb, Id: ipb}, endo, gut, m.State[StateGp], m.State[StateGt], 0, 0, 0)
		return out.EGP
	}

	e4 := egpAt(4.0)
	e2 := egpAt(2.0)
	e15 := egpAt(1.5)
	e1 := egpAt(1.0)
	if !(e4 < e2 && e2 < e15 && e15 < e1) {
		t.Fatalf("expected smooth monotonic EGP recovery as I returns to Ipb: EGP(4)=%.6f EGP(2)=%.6f EGP(1.5)=%.6f EGP(1)=%.6f",
			e4, e2, e15, e1)
	}
	// Exact convergence back to basal EGP when I == Ipb.
	wantBase := egpAt(1.0)
	if math.Abs(e1-wantBase) > 1e-12 {
		t.Fatalf("expected exact convergence at I==Ipb: %.15f vs %.15f", e1, wantBase)
	}
}
