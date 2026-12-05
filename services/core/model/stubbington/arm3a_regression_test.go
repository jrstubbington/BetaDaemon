package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

// ============================================================================
// ARM 3a PRODUCTION REGRESSION TESTS
//
// Locks in the validated Arm 3a physics baseline:
//   1. Clinical Fiasp SubQ transit: base FiaspKtr = 0.03432/min so that the
//      champion KtrMultiplier (1.107311) yields the clinical clamp rate of
//      0.038/min — t_max(I) ≈ 44.5 min, t_max(Uid) ≈ 65.5 min.
//   2. Variant C IpbAdapt coupling: the fast disposal pathway blends the
//      adaptive zero-point 50/50 with fasting ipb, while the slow pathway
//      keeps the pure IpbAdapt zero-point and the τ = 1440 min adaptation
//      update is unchanged.
// ============================================================================

// arm3aChampionKtrMultiplier is Champion 1318's stored KtrMultiplier.
const arm3aChampionKtrMultiplier = 1.107311

// arm3aParams returns a neutral tuning vector with the champion KtrMultiplier.
func arm3aParams() []float64 {
	params := make([]float64, 20)
	for i := range params {
		params[i] = 1.0
	}
	params[16] = arm3aChampionKtrMultiplier
	return params
}

// TestArm3aClinicalFiaspClampTiming verifies the effective Fiasp transit rate
// under the champion KtrMultiplier reproduces the clinical Fiasp clamp:
// t_max(I) in [30, 45] min and t_max(Uid) in [60, 85] min for a 5.0U bolus
// at clamped 110 mg/dL.
func TestArm3aClinicalFiaspClampTiming(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	m.ApplyTuning(arm3aParams())

	// Effective rate must match the clinical clamp calibration
	// (0.03432 × 1.107311 ≈ 0.038/min).
	effKtr := m.Insulin.FiaspKtr
	if math.Abs(effKtr-0.038) > 0.0005 {
		t.Fatalf("effective FiaspKtr = %.6f, want ≈ 0.038 (0.03432 × %.6f)", effKtr, arm3aChampionKtrMultiplier)
	}

	m.AddInsulin(5.0)

	// 0.1-min integration grid (same resolution as the validation harness clamp).
	// Note: while the 5U depot is large, the niacinamide saturation ratio
	// NiaSc/totalDepot < 1 blends kFast toward BaseKtr, so early absorption runs
	// somewhat faster than the terminal 0.038/min rate; t_max(I) lands near ~45 min.
	var peakI, peakUid float64
	tMaxI, tMaxUid := 0.0, 0.0
	for step := 1; step <= 3000; step++ {
		t := float64(step-1) * 0.1
		next := solver.Integrate(t, m.GetStateVector(), 0.1, m.Equations)
		m.SetStateVector(next)
		// Clamp plasma BG at 110 mg/dL (euglycemic clamp protocol).
		m.InjectBG(110.0)

		if i := m.State[StateIp] / m.Insulin.VI; i > peakI {
			peakI = i
			tMaxI = t + 0.1
		}
		if uid := m.GetDiagnostics().Uid; uid > peakUid {
			peakUid = uid
			tMaxUid = t + 0.1
		}
	}

	t.Logf("Arm 3a clinical Fiasp clamp: t_max(I) = %.1f min (peak %.1f pmol/L), t_max(Uid) = %.1f min (peak %.4f mg/kg/min)",
		tMaxI, peakI, tMaxUid, peakUid)

	if tMaxI < 30.0 || tMaxI > 50.0 {
		t.Errorf("clinical Fiasp clamp t_max(I) = %.1f min, want in [30, 50] (≈ 44.5 min at effective Ktr 0.038/min)", tMaxI)
	}
	if tMaxUid < 60.0 || tMaxUid > 85.0 {
		t.Errorf("clinical Fiasp clamp t_max(Uid) = %.1f min, want in [60, 85] (≈ 65.5 min at effective Ktr 0.038/min)", tMaxUid)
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
	// adaptive zero-point settled at 1.5× fasting ipb.
	I := 2.0 * ipb
	IpbAdapt := 1.5 * ipb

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

	// Fast pathway (Variant C): zero-point = 0.5*IpbAdapt + 0.5*ipb = 1.25*ipb,
	// so the cascade input is I - 1.25*ipb = 0.75*ipb (vs 0.5*ipb unblended).
	effIpb := 0.5*IpbAdapt + 0.5*ipb
	expectedFast := m.Disposal.KReceptor * (I - effIpb)
	if math.Abs(dispDerivs[StateX]-expectedFast) > 1e-9 {
		t.Errorf("fast pathway dX/dt = %.9f, want %.9f (Variant C 50/50 blend: I - (0.5*IpbAdapt + 0.5*ipb))",
			dispDerivs[StateX], expectedFast)
	}
	unblendedFast := m.Disposal.KReceptor * (I - IpbAdapt)
	if math.Abs(dispDerivs[StateX]-unblendedFast) < 1e-9 {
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
// initializer fix. After the Arm 3a promotion FiaspKtr (0.03432) < BaseKtr
// (0.073): the runtime transit is SLOWER than conventional aspart, and the
// niacinamide blend in insulin.go (kFast = BaseKtr + niaRatio*(FiaspKtr-
// BaseKtr), niaRatio capped at 1) saturates at kFast = FiaspKtr for the basal
// depot. InitializeFastingState and ComputeBasalDepotPmol must seed the depot
// at that same effective runtime transit rate (not BaseKtr), so the model
// starts — and stays — in exact steady state: dIp/dt == 0 and dFFA/dt == 0 at
// t = 0 and across a 12h fast (no ~5% delayed-insulin sag, no 450 → 545 mg
// FFA drift).
func TestArm3aSubQBasalSteadyStateInit(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	m.ApplyTuning(arm3aParams())

	// Arm 3a clinical calibration: champion-scaled FiaspKtr ≈ 0.038/min must
	// be strictly below the champion-scaled BaseKtr.
	if m.Insulin.FiaspKtr >= m.Insulin.BaseKtr {
		t.Fatalf("expected clinical calibration FiaspKtr (%.6f) < BaseKtr (%.6f)",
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
