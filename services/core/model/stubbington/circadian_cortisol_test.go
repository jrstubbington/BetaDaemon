package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestCircadianInsulinSensShift22PeakAndTrough(t *testing.T) {
	if got := CircadianInsulinSensFactor(22.0, CircadianInsulinSensPeakHour, CircadianInsulinSensAmp); math.Abs(got-1.10) > 1e-12 {
		t.Fatalf("expected peak 1.10 at 22:00, got %.12f", got)
	}
	if got := CircadianInsulinSensFactor(10.0, CircadianInsulinSensPeakHour, CircadianInsulinSensAmp); math.Abs(got-0.90) > 1e-12 {
		t.Fatalf("expected trough 0.90 at 10:00, got %.12f", got)
	}
	if got := CircadianInsulinSensFactor(-1.0, CircadianInsulinSensPeakHour, CircadianInsulinSensAmp); got != 1.0 {
		t.Fatalf("expected unknown hour (-1.0) to return 1.0, got %.12f", got)
	}
	preMid := CircadianInsulinSensFactor(23.999, CircadianInsulinSensPeakHour, CircadianInsulinSensAmp)
	postMid := CircadianInsulinSensFactor(0.001, CircadianInsulinSensPeakHour, CircadianInsulinSensAmp)
	if math.Abs(preMid-postMid) > 1e-4 {
		t.Fatalf("expected midnight continuity, got 23.999=%.6f vs 0.001=%.6f", preMid, postMid)
	}

	// End-to-end disposal subsystem check: higher insulin-mediated disposal at 22:00 than 10:00.
	uidAt := func(hour float64) float64 {
		m := NewStubbingtonModel(83.90, 140.0, 1.10, 360.0)
		m.SetWallClockHour(hour)
		state := m.GetStateVector()
		ipb := m.DisposalIpb
		state[StateX] = 80.0
		state[StateXReceptor] = 80.0
		ins := InsulinOutput{I: ipb + 80.0, Id: ipb + 80.0}
		ctx := &StepContext{BW: m.Params.BW, WallClockHour: hour}
		out, _ := m.Disposal.ComputeDerivatives(state, ctx, ins, state[StateGp], state[StateGt], m.Params.Gpb, m.Params.VG, ipb, 0.0, 0.0, 450.0)
		return out.Uid
	}
	u10, u22 := uidAt(10.0), uidAt(22.0)
	if !(u22 > u10) {
		t.Fatalf("expected higher disposal at 22:00 (%.6f) than 10:00 (%.6f)", u22, u10)
	}
}

func TestCortisolSoftDKAGateIgnoresRoutineBasalDips(t *testing.T) {
	// (a) Direct EndocrineSubsystem derivative check across routine vs severe insulin ratios.
	m := NewStubbingtonModel(83.90, 110.0, 1.10, 360.0)
	ipb := m.DisposalIpb
	for _, ratio := range []float64{0.40, 0.55, 0.75, 0.95, 1.00} {
		state := m.GetStateVector()
		state[StateCortisol] = 0.0
		out, derivs := m.Endocrine.ComputeDerivatives(state, 110.0, 0.0, ratio*ipb, ipb, 0.0, 0.0)
		if derivs[StateCortisol] != 0.0 {
			t.Fatalf("ratio=%.2f: expected dCortisol=0 at StateCortisol=0, got %.8f", ratio, derivs[StateCortisol])
		}
		if out.CortisolEGPBoost != 1.0 {
			t.Fatalf("ratio=%.2f: expected CortisolEGPBoost=1.0, got %.8f", ratio, out.CortisolEGPBoost)
		}
	}
	{
		state := m.GetStateVector()
		state[StateCortisol] = 0.0
		_, derivs := m.Endocrine.ComputeDerivatives(state, 110.0, 0.0, 0.20*ipb, ipb, 0.0, 0.0)
		want := 0.50 / m.Endocrine.CortisolTauUp
		if math.Abs(derivs[StateCortisol]-want) > 1e-12 {
			t.Fatalf("ratio=0.20: expected dCortisol=%.12f, got %.12f", want, derivs[StateCortisol])
		}
	}

	// (b) Routine 3h 50% OP5 AutoBasal dip (0.55 U/h on 1.10 U/h baseline) keeps StateCortisol ~= 0.
	mDip := NewStubbingtonModel(83.90, 110.0, 1.10, 360.0)
	mDip.EnableAutoBasal = false
	mDip.InjectBG(110.0)
	mDip.SetBasalRate(0.55)
	for min := 1; min <= 180; min++ {
		ns := solver.Integrate(0, mDip.GetStateVector(), 1.0, mDip.Equations)
		mDip.SetStateVector(ns)
		mDip.AdvanceForcingClocks(1.0)
	}
	if mDip.State[StateCortisol] > 1e-6 {
		t.Fatalf("expected StateCortisol <= 1e-6 during 3h 50%% basal dip, got %.8f", mDip.State[StateCortisol])
	}

	// (c) Prolonged 4h pump suspension (0.0 U/h) activates DKA cortisol cleanly and clears on resume.
	mSusp := NewStubbingtonModel(83.90, 110.0, 1.10, 360.0)
	mSusp.EnableAutoBasal = false
	mSusp.InjectBG(110.0)
	mSusp.SetBasalRate(0.0)
	for min := 1; min <= 240; min++ {
		ns := solver.Integrate(0, mSusp.GetStateVector(), 1.0, mSusp.Equations)
		mSusp.SetStateVector(ns)
		mSusp.AdvanceForcingClocks(1.0)
	}
	cort4h := mSusp.State[StateCortisol]
	if cort4h <= 0.05 {
		t.Fatalf("expected StateCortisol > 0.05 after 4h pump suspension, got %.6f", cort4h)
	}
	if boost := mSusp.Endocrine.GetCurrentOutputs(mSusp.State).CortisolEGPBoost; boost <= 1.05 {
		t.Fatalf("expected CortisolEGPBoost > 1.05 after 4h pump suspension, got %.6f", boost)
	}
	mSusp.SetBasalRate(1.10)
	prev := cort4h
	for min := 1; min <= 60; min++ {
		ns := solver.Integrate(0, mSusp.GetStateVector(), 1.0, mSusp.Equations)
		mSusp.SetStateVector(ns)
		mSusp.AdvanceForcingClocks(1.0)
	}
	if !(mSusp.State[StateCortisol] < prev) {
		t.Fatalf("expected StateCortisol to decay after resuming basal: %.6f -> %.6f", prev, mSusp.State[StateCortisol])
	}
}
