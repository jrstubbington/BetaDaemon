package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestMITLTransportLimit(t *testing.T) {
	// Ra <= 0.5 always yields zero transport limitation regardless of M_perf.
	for _, ra := range []float64{-1.0, 0.0, 0.49, 0.5} {
		for _, mPerf := range []float64{-0.5, 0.0, 0.5, 1.0, 1.5} {
			if got := MITLTransportLimit(ra, mPerf); got != 0.0 {
				t.Errorf("MITLTransportLimit(%.2f, %.2f) = %.6f, want 0.0", ra, mPerf, got)
			}
		}
	}

	const ra = 4.0
	base := MITLTransportLimit(ra, 0.0)
	if base <= 0 {
		t.Fatalf("expected positive MITL limit at Ra=%.1f, got %.6f", ra, base)
	}
	if got := MITLTransportLimit(ra, -0.5); math.Abs(got-base) > 1e-12 {
		t.Errorf("negative mPerf changed limit: got %.9f, want %.9f", got, base)
	}
	if got := MITLTransportLimit(ra, 0.5); math.Abs(got-0.5*base) > 1e-12 {
		t.Errorf("mPerf=0.5 limit = %.9f, want %.9f", got, 0.5*base)
	}
	if got := MITLTransportLimit(ra, 1.0); got != 0.0 {
		t.Errorf("mPerf=1.0 limit = %.9f, want 0.0", got)
	}
	if got := MITLTransportLimit(ra, 1.5); got != 0.0 {
		t.Errorf("mPerf>1.0 limit = %.9f, want 0.0", got)
	}
}

func TestCapillaryPerfZeroCarbCFInvariance(t *testing.T) {
	run := func(enableMITL bool) float64 {
		m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
		m.EnableMITL = enableMITL
		m.EnableAutoBasal = false
		m.InjectBG(220.0)
		m.AddInsulin(2.0)
		stepModel(m, 240)
		return m.GetBG()
	}
	on := run(true)
	off := run(false)
	if on != off {
		t.Fatalf("zero-carb correction BG differed with MITL on/off: on=%.12f off=%.12f", on, off)
	}
}

func TestCapillaryPerfOpeningAndDecayHysteresis(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	m.EnableAutoBasal = false
	m.InjectBG(160.0)
	m.AddInsulin(6.0)

	// Fast luminal opening (tauOn = 8m): should recruit strongly within 20 min.
	stepModel(m, 20)
	mOpen20 := m.State[StateCapillaryPerf]
	if mOpen20 < 0.65 {
		t.Fatalf("expected rapid luminal opening (tauOn=8m) by t=20m, got M_perf=%.4f", mOpen20)
	}

	// Verify exact tauOff = 15m decay derivative once plasma insulin returns to Ib.
	s := append([]float64(nil), m.GetStateVector()...)
	s[StateCapillaryPerf] = 0.80
	s[StateIp] = m.DisposalIpb * m.Params.VI
	s[StateIl] = s[StateIp] * m.Params.M2 / (m.Params.M1 + m.Params.M6)
	d := m.Equations(0, s)
	wantDecay := -0.80 / CapillaryPerfTauOffMin
	if math.Abs(d[StateCapillaryPerf]-wantDecay) > 1e-9 {
		t.Fatalf("decay derivative mismatch: got %.9f, want %.9f (tauOff=%.1fm)", d[StateCapillaryPerf], wantDecay, CapillaryPerfTauOffMin)
	}

	// Check asymmetric hysteresis: opening rate from 0->target exceeds decay rate from target->0.
	sUp := append([]float64(nil), s...)
	sUp[StateCapillaryPerf] = 0.0
	sUp[StateIp] = (m.DisposalIpb + 50.0) * m.Params.VI // target = 0.5 at FFA=450
	dUp := m.Equations(0, sUp)
	sDn := append([]float64(nil), s...)
	sDn[StateCapillaryPerf] = 0.5
	sDn[StateIp] = m.DisposalIpb * m.Params.VI
	dDn := m.Equations(0, sDn)
	if math.Abs(dUp[StateCapillaryPerf]) <= math.Abs(dDn[StateCapillaryPerf]) {
		t.Fatalf("expected faster opening (tauOn=%.1f) than decay (tauOff=%.1f): dUp=%.6f dDn=%.6f",
			CapillaryPerfTauOnMin, CapillaryPerfTauOffMin, dUp[StateCapillaryPerf], dDn[StateCapillaryPerf])
	}
}

func TestCapillaryPerfHighFFABlunting(t *testing.T) {
	if got := CapillaryPerfFFAFactor(450.0); got != 1.0 {
		t.Fatalf("CapillaryPerfFFAFactor(450) = %.6f, want 1.0", got)
	}
	ffa1000 := CapillaryPerfFFAFactor(1000.0)
	if ffa1000 >= 0.35 {
		t.Fatalf("expected strong FFA blunting at 1000 uM (<0.35), got %.4f", ffa1000)
	}

	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	m.EnableAutoBasal = false
	m.InjectBG(160.0)
	m.State[StatePlasmaFFA] = 1000.0
	m.State[StateIp] = (m.DisposalIpb + 300.0) * m.Params.VI // I_ex = 300 pmol/L
	m.State[StateCapillaryPerf] = 0.0

	// Evaluate derivative at fixed high FFA=1000 uM and high I_ex=300 pmol/L.
	d := m.Equations(0, m.GetStateVector())
	targetExpected := (300.0 * 300.0 / (300.0*300.0 + CapillaryPerfIHalfPmolL*CapillaryPerfIHalfPmolL)) * ffa1000
	gotTarget := d[StateCapillaryPerf] * CapillaryPerfTauOnMin
	if math.Abs(gotTarget-targetExpected) > 1e-4 {
		t.Fatalf("high-FFA targetPerf mismatch: got %.4f, want %.4f", gotTarget, targetExpected)
	}
	if gotTarget >= 0.35 {
		t.Fatalf("expected FFA=1000 uM to retain microvascular resistance (targetPerf < 0.35), got %.4f", gotTarget)
	}
}

func TestCapillaryPerfStaysOpenWhenIOBLowButIExElevated(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	m.EnableAutoBasal = false
	m.InjectBG(140.0)
	m.AddMeal(60.0, 20.0, 4.0, 4.0, 2.0, 65.0)
	m.AddInsulin(3.5)

	stepModel(m, 25)
	iob := m.ComputeIOB()
	if iob >= 4.0 {
		t.Fatalf("expected IOB < 4.0U for moderate stacked bolus test, got %.2fU", iob)
	}
	s := m.GetStateVector()
	ib := m.DisposalIpb
	iEx := s[StateIp]/m.Params.VI - ib
	if iEx <= 80.0 {
		t.Fatalf("expected elevated luminal I_ex > 80 pmol/L, got %.1f", iEx)
	}
	mPerf := s[StateCapillaryPerf]
	if mPerf <= 0.65 {
		t.Fatalf("expected StateCapillaryPerf > 0.65 while I_ex=%.1f (IOB=%.2fU), got %.4f", iEx, iob, mPerf)
	}
	k1Mult := 1.0 - MITLTransportLimit(4.0, mPerf)
	if k1Mult <= 0.80 {
		t.Fatalf("expected k1/K1 > 0.80 while capillaries recruited (M_perf=%.3f), got %.3f", mPerf, k1Mult)
	}
}

func TestMITLIntegrationAttenuatesWithRecruitment(t *testing.T) {
	setupMealModel := func(bolusU float64) *StubbingtonModel {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		m.EnableMITL = true
		m.EnableAutoBasal = false
		m.InjectBG(200.0)
		m.AddMeal(75.0, 20.0, 25.0, 35.0, 4.0, 65.0)
		if bolusU > 0 {
			m.AddInsulin(bolusU)
		}
		return m
	}

	measureMITL := func(m *StubbingtonModel) (ra, mPerf, effLimit, fullLimit float64) {
		for step := 0; step < 60; step++ {
			next := solver.Integrate(float64(step), m.GetStateVector(), 1.0, m.Equations)
			m.SetStateVector(next)
			m.CurrentTimeSinceMeal += 1.0
			s := m.GetStateVector()
			G := s[StateGp] / m.Params.VG
			ctx := &StepContext{
				T:                0,
				TimeSinceMeal:    m.CurrentTimeSinceMeal,
				WallClockHour:    m.WallClockHour,
				ActivityLevel:    clampActivityLevel(m.ActivityLevel),
				BW:               m.Params.BW,
				BasalInsulinRate: m.BasalRateUHr * 6000.0 / 60.0,
			}
			insOut, _ := m.Insulin.ComputeDerivatives(s, ctx, ctx.BasalInsulinRate)
			gutOut, _ := m.Gut.ComputeDerivatives(s, ctx, insOut.Id, G)
			if gutOut.Ra > 2.0 {
				ra = gutOut.Ra
				mPerf = s[StateCapillaryPerf]
				m.EnableMITL = true
				dOn := m.Equations(0, s)
				m.EnableMITL = false
				dOff := m.Equations(0, s)
				m.EnableMITL = true
				effLimit = (dOff[StateGt] - dOn[StateGt]) / (m.Params.K1 * s[StateGp])
				fullLimit = MITLTransportLimit(ra, 0.0)
				return ra, mPerf, effLimit, fullLimit
			}
		}
		t.Fatalf("failed to reach Ra > 2.0 within 60 minutes")
		return 0, 0, 0, 0
	}

	_, mPerf0, eff0, full0 := measureMITL(setupMealModel(0.0))
	if mPerf0 > 0.05 || math.Abs(eff0-full0) > 0.05 {
		t.Errorf("unbolused meal should retain near-full MITL limit: mPerf=%.4f eff=%.5f full=%.5f", mPerf0, eff0, full0)
	}
	ra10, mPerf10, eff10, full10 := measureMITL(setupMealModel(10.0))
	want10 := MITLTransportLimit(ra10, mPerf10)
	if math.Abs(eff10-want10) > 1e-5 {
		t.Errorf("bolused meal effLimit=%.5f, want %.5f", eff10, want10)
	}
	// Under V1_MildDepot (>6U entry-pool slowdown), the 10U bolus onset is slightly
	// delayed at the first Ra > 2.0 crossing (mPerf=0.693, eff/full=0.307), so assert
	// >65% attenuation (<0.35*full10).
	if eff10 >= 0.35*full10 {
		t.Errorf("expected 10U bolus to strongly attenuate MITL: eff=%.5f full=%.5f mPerf=%.3f", eff10, full10, mPerf10)
	}
}
