package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

// ============================================================================
// FIASP CLINICAL KINETICS & BASAL STEADY-STATE REGRESSION TESTS
//
// Locks in the physiological Fiasp physics baseline at neutral KtrMult = 1.00:
//   1. Fiasp niacinamide acceleration: FiaspKtr (0.03825/min) > BaseKtr (0.0323/min)
//      with Kn = 0.05/min (t½ ≈ 13.9 min) and SubQ-2b 60% fast-monomer / 40%
//      hexamer split, hitting 5U clamp targets t_max(I) ≈ 36.8 min and
//      t_max(Uid) ≈ 58.7 min (0.85× SC timing calibrated with T1 trituration
//      gate and FracSlow=0.08; closer to clinical Fiasp 40–45 / 55–65 min).
//   2. Variant C IpbAdapt coupling: the fast disposal pathway blends the
//      adaptive zero-point 50/50 with fasting ipb, while the slow pathway
//      keeps the pure IpbAdapt zero-point and the τ = 1440 min adaptation
//      update is unchanged.
// ============================================================================

// neutralClinicalParams returns a neutral tuning vector (KtrMultiplier = 1.00).
func neutralClinicalParams() []float64 {
	params := make([]float64, 20)
	for i := range params {
		params[i] = 1.0
	}
	return params
}

// TestArm3aClinicalFiaspClampTiming verifies the neutral KtrMult=1.00 Fiasp
// Clean-B + SubQ-2b parameterization (60% fast monomer, site-age penalty and
// fasting receptor up-regulation default off): 5.0U bolus at clamped 110 mg/dL
// peaks around t_max(I) ≈ 36.8 min and t_max(Uid) ≈ 58.7 min, while conventional
// aspart (niacinamide disabled) peaks substantially later.
func TestArm3aClinicalFiaspClampTiming(t *testing.T) {
	runClamp := func(enableNia bool) (tMaxI, peakI, tMaxUid, peakUid float64, m *StubbingtonModel) {
		m = NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
		m.ApplyTuning(neutralClinicalParams())
		if !enableNia {
			m.Insulin.EnableNiacinamide = false
			m.InitializeFastingState()
		}
		m.AddInsulin(5.0)

		for step := 1; step <= 3000; step++ {
			ts := float64(step-1) * 0.1
			next := solver.Integrate(ts, m.GetStateVector(), 0.1, m.Equations)
			m.SetStateVector(next)
			m.InjectBG(110.0)

			if i := m.State[StateIp] / m.Insulin.VI; i > peakI {
				peakI = i
				tMaxI = ts + 0.1
			}
			if uid := m.GetDiagnostics().Uid; uid > peakUid {
				peakUid = uid
				tMaxUid = ts + 0.1
			}
		}
		return tMaxI, peakI, tMaxUid, peakUid, m
	}

	tMaxI, peakI, tMaxUid, peakUid, m := runClamp(true)
	if m.Insulin.EnableSiteAgePenalty {
		t.Fatalf("expected Clean-B default EnableSiteAgePenalty = false")
	}
	if d := m.Equations(0, m.GetStateVector()); d[StateRup] != 0.0 {
		t.Fatalf("expected reserved legacy StateRup derivative == 0, got %.9f", d[StateRup])
	}
	if m.Insulin.FiaspKtr <= m.Insulin.BaseKtr {
		t.Fatalf("expected FiaspKtr (%.5f) > BaseKtr (%.5f) so niacinamide accelerates absorption",
			m.Insulin.FiaspKtr, m.Insulin.BaseKtr)
	}
	if math.Abs(m.Insulin.Kn-0.05) > 1e-9 {
		t.Fatalf("expected Kn = 0.05/min (t½≈13.9m), got %.5f", m.Insulin.Kn)
	}

	t.Logf("Clinical Fiasp clamp (KtrMult=1.00, SubQ-2b): t_max(I) = %.1f min (peak %.1f pmol/L), t_max(Uid) = %.1f min (peak %.4f mg/kg/min)",
		tMaxI, peakI, tMaxUid, peakUid)

	if tMaxI < 32.0 || tMaxI > 42.0 {
		t.Errorf("SubQ-2b Fiasp clamp t_max(I) = %.1f min, want in [32.0, 42.0]", tMaxI)
	}
	if tMaxUid < 52.0 || tMaxUid > 65.0 {
		t.Errorf("SubQ-2b Fiasp clamp t_max(Uid) = %.1f min, want in [52.0, 65.0]", tMaxUid)
	}

	tMaxIAsp, _, tMaxUidAsp, _, _ := runClamp(false)
	t.Logf("Conventional aspart clamp (no niacinamide): t_max(I) = %.1f min, t_max(Uid) = %.1f min", tMaxIAsp, tMaxUidAsp)
	if tMaxIAsp <= tMaxI+15.0 || tMaxUidAsp <= tMaxUid+15.0 {
		t.Errorf("expected niacinamide to accelerate Fiasp >15m ahead of aspart: Fiasp (%.1f/%.1f) vs Aspart (%.1f/%.1f)",
			tMaxI, tMaxUid, tMaxIAsp, tMaxUidAsp)
	}
}

// TestArm3aVariantCFastPathBlend verifies the fast disposal pathway uses the
// 50/50 IpbAdapt/ipb blend while the slow pathway keeps the pure IpbAdapt
// zero-point, and that the τ = 1440 min adaptation update is intact.
func TestArm3aVariantCFastPathBlend(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)

	ipb := m.DisposalIpb
	if ipb <= 0 {
		t.Fatalf("fasting DisposalIpb must be positive, got %.4f", ipb)
	}

	// Chronic hyperinsulinemia scenario: plasma insulin at 2× fasting basal,
	// adaptive zero-point settled at 1.15× fasting ipb (interior to 1.25× cap).
	I := 2.0 * ipb
	IpbAdapt := 1.15 * ipb

	state := make([]float64, NumStates)
	copy(state, m.State)
	state[StateIp] = I * m.Insulin.VI
	state[StateIpbAdapt] = IpbAdapt
	state[StateX] = 0
	state[StateXs] = 0
	state[StateRup] = 1

	ctx := &StepContext{
		T: 0, TimeSinceMeal: 360, WallClockHour: -1,
		ActivityLevel: 0, BW: m.Params.BW,
		BasalInsulinRate: m.BasalRateUHr * 6000.0 / 60.0,
	}
	insOut, _ := m.Insulin.ComputeDerivatives(state, ctx, ctx.BasalInsulinRate)
	if math.Abs(insOut.I-I) > 1e-9 {
		t.Fatalf("insOut.I = %.6f, want %.6f", insOut.I, I)
	}

	gp := m.Params.Gpb * m.Params.VG
	gt := m.State[StateGt]
	_, dispDerivs := m.Disposal.ComputeDerivatives(state, ctx,
		insOut, gp, gt, m.Params.Gpb, m.Params.VG, ipb, 0 /*Ra*/, 0 /*epiEffect*/, 450 /*FFA*/)

	// Fast pathway (Variant C) feeds the 2-stage Erlang cascade (kStage = 2*KReceptor):
	// zero-point = 0.5*IpbAdapt + 0.5*ipb = 1.075*ipb, so the cascade input is I - 1.075*ipb = 0.925*ipb.
	effIpb := 0.5*IpbAdapt + 0.5*ipb
	kStage := 2.0 * m.Disposal.KReceptor
	expectedFast := kStage * (I - effIpb)
	if math.Abs(dispDerivs[StateXReceptor]-expectedFast) > 1e-9 {
		t.Errorf("fast pathway dXReceptor/dt = %.9f, want %.9f (Variant C 50/50 blend: I - (0.5*IpbAdapt + 0.5*ipb))",
			dispDerivs[StateXReceptor], expectedFast)
	}
	if math.Abs(dispDerivs[StateX]) > 1e-12 {
		t.Errorf("2-stage Erlang cascade must have zero initial dX/dt, got %.12f", dispDerivs[StateX])
	}
	unblendedFast := kStage * (I - IpbAdapt)
	if math.Abs(dispDerivs[StateXReceptor]-unblendedFast) < 1e-9 {
		t.Errorf("fast pathway matches the unblended I - IpbAdapt input (%.9f); Variant C blend is not applied",
			unblendedFast)
	}

	// Slow pathway: unchanged pure IpbAdapt zero-point.
	if m.Disposal.P2U_slow <= 0 {
		t.Fatalf("P2U_slow must be positive, got %.6f", m.Disposal.P2U_slow)
	}
	expectedSlow := m.Disposal.P2U_slow * (I - IpbAdapt)
	if math.Abs(dispDerivs[StateXs]-expectedSlow) > 1e-9 {
		t.Errorf("slow pathway dXs/dt = %.9f, want %.9f (pure I - IpbAdapt zero-point)",
			dispDerivs[StateXs], expectedSlow)
	}

	// IpbAdapt adaptation update: τ = 1440 min, unchanged.
	expectedAdapt := (1.0 / 1440.0) * (I - IpbAdapt)
	if math.Abs(dispDerivs[StateIpbAdapt]-expectedAdapt) > 1e-12 {
		t.Errorf("dIpbAdapt/dt = %.12f, want %.12f (τ = 1440 min update)",
			dispDerivs[StateIpbAdapt], expectedAdapt)
	}
}

// TestArm3aSubQBasalSteadyStateInit locks in the SubQ basal steady-state
// initializer fix under FiaspKtr (0.03825) > BaseKtr (0.0323): InitializeFastingState
// and ComputeBasalDepotPmol seed the depot at the exact niaRatio-blended kFast
// used by ComputeDerivatives so dIp/dt == 0 and dFFA/dt == 0 at t = 0 and across 12h.
func TestArm3aSubQBasalSteadyStateInit(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	m.ApplyTuning(neutralClinicalParams())

	if m.Insulin.FiaspKtr <= m.Insulin.BaseKtr {
		t.Fatalf("expected clinical calibration FiaspKtr (%.6f) > BaseKtr (%.6f)",
			m.Insulin.FiaspKtr, m.Insulin.BaseKtr)
	}

	// t = 0: every SC depot compartment, plasma insulin, and FFA must be in
	// exact equilibrium — the initializer matched the runtime transit rate.
	derivs0 := m.Equations(0, m.GetStateVector())
	depotChecks := []struct {
		name string
		idx  int
	}{
		{"dT1/dt", StateT1}, {"dT2/dt", StateT2}, {"dT3/dt", StateT3},
		{"dT4/dt", StateT4}, {"dT5/dt", StateT5}, {"dTLymph/dt", StateTLymph},
	}
	for _, c := range depotChecks {
		if math.Abs(derivs0[c.idx]) > 1e-6 {
			t.Errorf("t=0 %s = %.9f, want |val| <= 1e-6 (depot seeded off the runtime transit rate)", c.name, derivs0[c.idx])
		}
	}
	if math.Abs(derivs0[StateIp]) > 1e-6 {
		t.Errorf("t=0 dIp/dt = %.9f, want |val| <= 1e-6 (plasma insulin must start at steady state)", derivs0[StateIp])
	}
	if math.Abs(derivs0[StatePlasmaFFA]) > 1e-6 {
		t.Errorf("t=0 dFFA/dt = %.9f, want |val| <= 1e-6 (FFA must start at the 450 mg anchor)", derivs0[StatePlasmaFFA])
	}

	// 12h fast: the equilibrium must hold across the whole fast, not just at
	// the initializer anchor point.
	for min := 0; min < 720; min++ {
		next := solver.Integrate(float64(min), m.GetStateVector(), 1.0, m.Equations)
		m.SetStateVector(next)
		if (min+1)%60 == 0 {
			if ffa := m.State[StatePlasmaFFA]; math.Abs(ffa-450.0) > 1.0 {
				t.Fatalf("t=%dh fasting FFA = %.4f, want |FFA-450| <= 1.0 (no low-insulin lipolysis drift)", (min+1)/60, ffa)
			}
		}
	}
	derivs12 := m.Equations(720, m.GetStateVector())
	if math.Abs(derivs12[StateIp]) > 1e-3 {
		t.Errorf("t=12h dIp/dt = %.9f, want |val| <= 0.001 (steady state must hold across the fast)", derivs12[StateIp])
	}
	if math.Abs(derivs12[StatePlasmaFFA]) > 0.01 {
		t.Errorf("t=12h dFFA/dt = %.9f, want |val| <= 0.01 (steady state must hold across the fast)", derivs12[StatePlasmaFFA])
	}
	t.Logf("Arm3a SubQ basal steady-state init: 12h FFA = %.4f mg (anchor 450), dIp/dt(12h) = %.2e, dFFA/dt(12h) = %.2e",
		m.State[StatePlasmaFFA], derivs12[StateIp], derivs12[StatePlasmaFFA])
}

// TestSiteAgePenaltyDefaultOffAndOptIn confirms SiteAgeHours=72 leaves depot
// absorption and SC degradation unchanged by default (Clean-B), while opting into
// EnableSiteAgePenalty applies the legacy -40% barrier slowdown and 2x kdeg.
func TestSiteAgePenaltyDefaultOffAndOptIn(t *testing.T) {
	runDeriv := func(siteAge float64, enablePenalty bool) []float64 {
		m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
		m.ApplyTuning(neutralClinicalParams())
		m.Insulin.EnableSiteAgePenalty = enablePenalty
		m.SiteAgeHours = siteAge
		m.AddInsulin(4.0)
		return m.Equations(0, m.GetStateVector())
	}

	dFresh := runDeriv(0.0, false)
	dDefault72 := runDeriv(72.0, false)
	dOptIn72 := runDeriv(72.0, true)

	if math.Abs(dDefault72[StateT1]-dFresh[StateT1]) > 1e-12 {
		t.Errorf("default SiteAgeHours=72 modified dT1/dt: %.9f vs fresh %.9f", dDefault72[StateT1], dFresh[StateT1])
	}
	if math.Abs(dDefault72[StateT4]-dFresh[StateT4]) > 1e-12 {
		t.Errorf("default SiteAgeHours=72 modified dT4/dt: %.9f vs fresh %.9f", dDefault72[StateT4], dFresh[StateT4])
	}
	// With legacy site-age penalty at 72h: barrierPenalty=0.40 reduces outflow from T1,
	// while immuneResponseModifier=2.0 doubles SC kdeg degradation -> more negative dT1/dt vs fresh.
	if math.Abs(dOptIn72[StateT1]-dFresh[StateT1]) <= 1.0 {
		t.Errorf("opt-in EnableSiteAgePenalty at 72h expected measurable T1 delta vs fresh: optIn=%.6f fresh=%.6f",
			dOptIn72[StateT1], dFresh[StateT1])
	}
	// Barrier penalty slows T4->T5->Ip transfer, so dT4/dt outflow shrinks (less negative dT4/dt).
	if dOptIn72[StateT4] <= dFresh[StateT4] {
		t.Errorf("opt-in EnableSiteAgePenalty at 72h expected slower T4 absorption (less negative dT4/dt): optIn=%.6f fresh=%.6f",
			dOptIn72[StateT4], dFresh[StateT4])
	}
}
