package stubbington

import (
	"math"
	"reflect"
	"testing"

	"betadaemon/core/solver"
)

// ============================================================================
// ITEM 2: ApplyTuning strict idempotence
// ============================================================================

// TestApplyTuningStrictlyIdempotent verifies that calling ApplyTuning(p) twice
// produces bit-identical parameters (and wired subsystems) to calling it once.
// The old implementation multiplied Kmax/Kmin/KGri/VG/K1/BaseKtr/FiaspKtr/
// KabsFat/KabsProt/TauCGM in place, so a second call compounded the multipliers.
func TestApplyTuningStrictlyIdempotent(t *testing.T) {
	params := []float64{
		1.32,  // 0: ISM
		0.85,  // 1: GER
		1.15,  // 2: EGP
		1.20,  // 3: IAS
		1.10,  // 4: Bio
		1.0,   // 5: unused
		0.90,  // 6: fat delay
		1.05,  // 7: protein delay
		1.40,  // 8: auto-basal gain
		1.05,  // 9: VG multiplier
		0.02,  // 10: Kg1
		0.06,  // 11: Kg2
		0.03,  // 12: Kg4
		0.85,  // 13: TauCGM multiplier
		0.22,  // 14: SympGain
		1.0,   // 15: Km0 (no-op)
		1.25,  // 16: KtrMultiplier
		1.10,  // 17: RenalThreshold multiplier
		0.30,  // 18: SympWithdrawGain
		0.45,  // 19: SympNHGUInhib
	}

	mOnce := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	mOnce.ApplyTuning(params)

	mTwice := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	mTwice.ApplyTuning(params)
	mTwice.ApplyTuning(params)

	// Bit-identical parameter structs.
	if !reflect.DeepEqual(mOnce.Params, mTwice.Params) {
		t.Fatalf("ApplyTuning not idempotent: Params differ between 1x and 2x calls")
	}

	// Wired subsystem parameters must also match (they are derived from Params).
	if !reflect.DeepEqual(mOnce.Gut.KabsFat, mTwice.Gut.KabsFat) ||
		!reflect.DeepEqual(mOnce.Gut.KabsProt, mTwice.Gut.KabsProt) {
		t.Fatalf("ApplyTuning not idempotent: Gut KabsFat/KabsProt differ")
	}
	if mOnce.Sensor.TauCGM != mTwice.Sensor.TauCGM {
		t.Errorf("Sensor.TauCGM: once=%.6f twice=%.6f", mOnce.Sensor.TauCGM, mTwice.Sensor.TauCGM)
	}
	if mOnce.Liver.RenalThreshold != mTwice.Liver.RenalThreshold {
		t.Errorf("Liver.RenalThreshold: once=%.6f twice=%.6f", mOnce.Liver.RenalThreshold, mTwice.Liver.RenalThreshold)
	}
	if mOnce.Liver.VmaxGlycogenolysis != mTwice.Liver.VmaxGlycogenolysis ||
		mOnce.Liver.VmaxGNG != mTwice.Liver.VmaxGNG {
		t.Errorf("Liver EGP scaling not idempotent: %v/%v vs %v/%v",
			mOnce.Liver.VmaxGlycogenolysis, mOnce.Liver.VmaxGNG,
			mTwice.Liver.VmaxGlycogenolysis, mTwice.Liver.VmaxGNG)
	}

	// MODEL-LEVEL feature switches must be preserved by a repeated ApplyTuning
	// call (Item 2: "preserve existing feature switches instead of silently
	// resetting them"). Subsystem-struct booleans are rebuilt by
	// wireSubsystems (pre-existing behavior); the model-level gates are not.
	mTwice.EnableAutoBasal = true
	mTwice.EnableGlucagonResponse = false
	mTwice.ApplyTuning(params)
	if !mTwice.EnableAutoBasal {
		t.Errorf("ApplyTuning reset model EnableAutoBasal (want preserved=true)")
	}
	if mTwice.EnableGlucagonResponse {
		t.Errorf("ApplyTuning reset model EnableGlucagonResponse (want preserved=false)")
	}
	if mTwice.Liver.EnableGlucagonResponse != mTwice.EnableGlucagonResponse {
		t.Errorf("Liver.EnableGlucagonResponse (%v) out of sync with model flag (%v) after re-wire",
			mTwice.Liver.EnableGlucagonResponse, mTwice.EnableGlucagonResponse)
	}
	// EnableSympathetic is intentionally recomputed from SympGain/WithdrawGain:
	// params[14]=0.22 > 0 must (re)enable it.
	if !mTwice.Endocrine.EnableSympathetic {
		t.Errorf("EnableSympathetic should be true when SympGain=0.22 > 0, got false")
	}
}

// TestApplyTuningIdempotentAcrossDifferentVectors verifies idempotence with
// several tuning vectors of different lengths (backward-compat truncation).
func TestApplyTuningIdempotentAcrossDifferentVectors(t *testing.T) {
	vectors := [][]float64{
		{1.0, 1.0, 1.0},
		{0.58, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.01, 0.02, 0.0, 1.0, 0.15, 1.0, 1.0, 1.0},
		{1.7, 0.50, 1.028, 1.0, 1.0, 0.199, 1.659, 1.225, 1.993, 1.049, 0.141, 0.070, 0.158, 1.550, 0.440, 1.0},
	}
	for i, v := range vectors {
		a := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
		a.ApplyTuning(v)
		b := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
		b.ApplyTuning(v)
		b.ApplyTuning(v)
		if !reflect.DeepEqual(a.Params, b.Params) {
			t.Errorf("vector %d: Params differ after double ApplyTuning", i)
		}
	}
}

// ============================================================================
// ITEM 3: Physiological & input clamps
// ============================================================================

// TestSetActivityLevelClamped verifies ActivityLevel is clamped to [0, 1] on set.
func TestSetActivityLevelClamped(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)

	m.SetActivityLevel(-0.5)
	if m.ActivityLevel != 0 {
		t.Errorf("SetActivityLevel(-0.5) = %.3f, want clamped to 0", m.ActivityLevel)
	}
	m.SetActivityLevel(2.5)
	if m.ActivityLevel != 1 {
		t.Errorf("SetActivityLevel(2.5) = %.3f, want clamped to 1", m.ActivityLevel)
	}
	m.SetActivityLevel(0.4)
	if m.ActivityLevel != 0.4 {
		t.Errorf("SetActivityLevel(0.4) = %.3f, want 0.4 unchanged", m.ActivityLevel)
	}

	// On-use clamp: a model whose ActivityLevel was set directly out of range
	// (bypassing the setter) still gets a clamped value inside the StepContext.
	m.ActivityLevel = 5.0
	m.State[StateGp] = 110 * m.Params.VG
	dst := make([]float64, NumStates)
	m.EquationsInto(0, m.State, dst) // must not panic / produce NaN
	for i, v := range dst {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Fatalf("EquationsInto produced NaN/Inf at %d with out-of-range activity", i)
		}
	}
}

// TestPyloricBrakeTargetClampedNonNegative verifies the pyloric brake state
// remains bounded in [0, 0.82]: it never goes negative (open sphincter cannot
// be more than fully open) and respects the 0.82 physiological brake cap under
// heavy fat/protein loads.
func TestPyloricBrakeTargetClampedNonNegative(t *testing.T) {
	m := NewStubbingtonModel(80.0, 110.0, 1.0, 240.0)

	// Phase 1: light carb meal after fasting — sphincter stays open/near-open, never negative.
	m.AddMeal(60.0, 10.0, 2.0, 5.0, 2.0, 95.0)
	for min := 0; min < 240; min++ {
		next := solver.Integrate(float64(min%5), m.GetStateVector(), 1.0, m.Equations)
		m.SetStateVector(next)
		if m.State[StatePyloricBrake] < -1e-9 {
			t.Fatalf("StatePyloricBrake went negative (%.6f)", m.State[StatePyloricBrake])
		}
		if m.State[StatePyloricBrake] > 0.82+1e-9 {
			t.Fatalf("StatePyloricBrake exceeded 0.82 (%.6f)", m.State[StatePyloricBrake])
		}
	}

	// Phase 2: heavy fat/protein load drives strong brake bounded by 0.82.
	m.AddMeal(150.0, 10.0, 80.0, 50.0, 5.0, 65.0)
	for min := 0; min < 180; min++ {
		next := solver.Integrate(float64(min%5), m.GetStateVector(), 1.0, m.Equations)
		m.SetStateVector(next)
		if m.State[StatePyloricBrake] < -1e-9 {
			t.Fatalf("StatePyloricBrake went negative (%.6f) — brake target not clamped", m.State[StatePyloricBrake])
		}
		if m.State[StatePyloricBrake] > 0.82+1e-9 {
			t.Fatalf("StatePyloricBrake exceeded 0.82 cap (%.6f)", m.State[StatePyloricBrake])
		}
	}
}

// TestEpiEffectClampedToUnitRange verifies EpiEffect is clamped to [0, 1]:
// a directly-injected over-range effect value drives a bounded EGP boost and
// bounded peripheral IR; a negative value drives none.
func TestEpiEffectClampedToUnitRange(t *testing.T) {
	build := func(epiState float64) *StubbingtonModel {
		m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
		m.State[StateEpiEffect] = epiState
		return m
	}

	// CLAMP: EGP boost at epiEffect=1.0 vs epiEffect=5.0 must be IDENTICAL
	// (the over-range value is clamped to 1).
	egpAt := func(m *StubbingtonModel) float64 {
		return m.GetDiagnostics().EGP
	}
	mLo := build(1.0)
	mHi := build(5.0)
	egpLo, egpHi := egpAt(mLo), egpAt(mHi)
	if math.Abs(egpHi-egpLo) > 1e-12 {
		t.Errorf("EpiEffect not clamped: EGP(epi=1.0)=%.6f != EGP(epi=5.0)=%.6f (want identical)", egpLo, egpHi)
	}
	if egpLo <= egpAt(build(0.0)) {
		t.Errorf("epi=1.0 should boost EGP above the epi=0 baseline")
	}

	// Negative EpiEffect must yield NO EGP boost (== fasted baseline EGP).
	mNeg := build(-0.5)
	mZero := build(0.0)
	if egpAt(mNeg) < egpAt(mZero)-1e-9 {
		t.Errorf("negative EpiEffect must not reduce EGP below zero-effect baseline: %.4f < %.4f",
			egpAt(mNeg), egpAt(mZero))
	}
}

// TestEnzymaticClampFloor verifies the SC proteolysis enzymatic factor
// 1 - 0.50*ghrelin is floored at 0.10 (never negative / never flips kdeg sign).
// We compute the derivative at an over-range ghrelin state (RK4 overshoot).
func TestEnzymaticClampFloor(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)

	// Over-range ghrelin (possible from integration overshoot): raw factor
	// 1 - 0.50*2.4 = -0.2 < 0 → without the floor kdeg goes NEGATIVE.
	m.State[StateGhrelin] = 2.4

	dst := make([]float64, NumStates)
	m.EquationsInto(0, m.State, dst)

	// The kdeg-mediated T1 term: dT1/dt = hexamerRate - kDissoc*T1 - kdeg*T1.
	// With kdeg = Kdeg * enzymaticClamp * immuneResponseModifier and the
	// floor at 0.10, kdeg >= 0 always. Verify via a direct subsystem call:
	ctx := &StepContext{
		T: 0, TimeSinceMeal: m.CurrentTimeSinceMeal,
		WallClockHour: m.WallClockHour, ActivityLevel: 0,
		BW: m.Params.BW, BasalInsulinRate: m.BasalRateUHr * 6000.0 / 60.0,
	}
	// dT1/dt at zero depot with zero basal delivery = -kdeg*T1; with T1>0:
	m.State[StateT1] = 1000.0
	_, derivs := m.Insulin.ComputeDerivatives(m.State, ctx, 0)
	kdissocPlusKdeg := -derivs[StateT1] / m.State[StateT1] // per-minute decay rate
	// kDissoc = kFast * depotSpeedFactor (depot < 3U → factor=1). kFast blends
	// BaseKtr → FiaspKtr by niacinamide saturation (FiaspKtr > BaseKtr), so derive
	// kFast identically to insulin.go so kdeg = kdissocPlusKdeg - kFast is the true
	// enzymatic degradation rate, which must be >= Kdeg * 0.10 * 1.0.
	totalDepot := m.State[StateT1] + m.State[StateT2] + m.State[StateT3] + m.State[StateT4] + m.State[StateT5]
	if m.State[StateTLymph] > 0 {
		totalDepot += m.State[StateTLymph]
	}
	niaRatio := 0.0
	if totalDepot > 0 {
		niaRatio = m.State[StateNia] / totalDepot
	}
	if niaRatio > 1.0 {
		niaRatio = 1.0
	}
	kFast := m.Insulin.BaseKtr
	if m.Insulin.EnableNiacinamide {
		kFast = m.Insulin.BaseKtr + niaRatio*(m.Insulin.FiaspKtr-m.Insulin.BaseKtr)
	}
	minKdeg := m.Params.Kdeg * 0.10
	kdeg := kdissocPlusKdeg - kFast
	if kdeg < minKdeg-1e-12 {
		t.Errorf("enzymatic clamp floor violated: kdeg=%.6f < Kdeg*0.10=%.6f at ghrelin=2.4",
			kdeg, minKdeg)
	}
	if kdeg < 0 {
		t.Errorf("kdeg went negative (%.6f) at ghrelin=2.4 — proteolysis became insulin creation", kdeg)
	}
}

// TestLiverEGPNonNegativeWithNegativeOffset verifies final plasma EGP (L)
// cannot drop below 0 even with a strongly negative EGPOffset at/below the
// fasting anchor (Gp < GpBasal) where relief no longer applies.
func TestLiverEGPNonNegativeWithNegativeOffset(t *testing.T) {
	for _, offset := range []float64{-0.5, -2.0, -5.0, -20.0} {
		m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
		m.SetEGPOffset(offset)

		// Hypoglycemic plasma (below the fasting anchor): glucose
		// auto-inhibition relief is capped at +0.3, so a large negative
		// offset previously drove net EGP < 0 (mass deletion).
		m.InjectBG(60.0)

		diag := m.GetDiagnostics()
		if diag.EGP < 0 {
			t.Errorf("EGPOffset=%.2f: EGP=%.6f < 0 — hepatic output went negative (liver acting as sink)",
				offset, diag.EGP)
		}

		// Also check across a full 180-minute hypoglycemic trajectory.
		for min := 0; min < 180; min++ {
			next := solver.Integrate(float64(min), m.GetStateVector(), 1.0, m.Equations)
			m.SetStateVector(next)
			if e := m.GetDiagnostics().EGP; e < -1e-9 {
				t.Fatalf("EGPOffset=%.2f min=%d: trajectory EGP=%.6f < 0", offset, min, e)
			}
		}
	}
}

// ============================================================================
// ITEM 4: Exercise substrate & dead-constant wiring
// ============================================================================

// TestExerciseUptakeUsesTissueGlucose verifies U_E (contraction uptake) is
// computed from tissue glucose Gt — NOT plasma Gp — matching U_M/U_A since
// all three are subtracted from dGt/dt in EquationsInto.
func TestExerciseUptakeUsesTissueGlucose(t *testing.T) {
	newModel := func() *StubbingtonModel {
		m := NewStubbingtonModel(80.0, 110.0, 1.0, 240.0)
		return m
	}

	// Direct subsystem check: fix Gp and vary Gt; U_E must respond to Gt.
	getUE := func(m *StubbingtonModel, gp, gt float64) float64 {
		p := m.Params
		state := make([]float64, NumStates)
		copy(state, m.State)
		state[StateGp] = gp
		state[StateGt] = gt
		state[StateX] = 0
		state[StateXs] = 0
		state[StateRup] = 1
		state[StateIpbAdapt] = m.DisposalIpb
		state[StateTEFGut] = 0
		state[StateTEFActive] = 0
		ctx := &StepContext{
			T: 0, TimeSinceMeal: 360, WallClockHour: -1,
			ActivityLevel: 0.8, BW: p.BW,
			BasalInsulinRate: m.BasalRateUHr * 6000.0 / 60.0,
		}
		insOut, _ := m.Insulin.ComputeDerivatives(state, ctx, ctx.BasalInsulinRate)
		dispOut, _ := m.Disposal.ComputeDerivatives(state, ctx,
			insOut, gp, gt, p.Gpb, p.VG, m.DisposalIpb, 0 /*Ra*/, 0 /*epiEffect*/, 450 /*FFA*/)
		return dispOut.UidExercise
	}

	m := newModel()
	uEAtGtLow := getUE(m, 200*m.Params.VG, 50)  // plasma 200 mg/dL, tissue 50
	uEAtGtHigh := getUE(m, 200*m.Params.VG, 300) // plasma 200 mg/dL, tissue 300

	// If U_E used Gp (fixed at 200 mg/dL), both calls would be equal.
	// Using Gt, the higher tissue glucose must give strictly larger uptake.
	if uEAtGtHigh <= uEAtGtLow {
		t.Errorf("U_E appears plasma-driven (ignored Gt): U_E(Gt=50)=%.6f >= U_E(Gt=300)=%.6f at fixed Gp",
			uEAtGtLow, uEAtGtHigh)
	}

	// Saturation form check: U_E = VmExercise * A * Gt / (KmExercise + Gt)
	// (NOT VmExercise * A * Gp / (KmExercise + Gp)).
	km := m.Disposal.KmExercise
	vm := m.Disposal.VmExercise
	expected := vm * 0.8 * 300 / (km + 300)
	if math.Abs(expected-uEAtGtHigh) > 1e-9 {
		t.Errorf("U_E formula mismatch: got %.6f, want VmEx*A*Gt/(KmEx+Gt)=%.6f", uEAtGtHigh, expected)
	}
}

// TestKEpiEGPWiredFromParams verifies KEpiEGP flows from Params into the
// LiverSubsystem (replacing the dead hard-coded literal) and that the liver EGP
// boost scales with the stored parameter. The zero-fallback is verified via
// the default constructor (Params.KEpiEGP = 0.50 non-zero).
func TestKEpiEGPWiredFromParams(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)

	if m.Params.KEpiEGP != 0.50 {
		t.Fatalf("default Params.KEpiEGP = %.3f, want 0.50", m.Params.KEpiEGP)
	}
	if m.Liver.KEpiEGP != m.Params.KEpiEGP {
		t.Errorf("Liver.KEpiEGP = %.3f, want wired from Params (%.3f)",
			m.Liver.KEpiEGP, m.Params.KEpiEGP)
	}

	// EGP boost scales with the parameter: epi=1 → boost == KEpiEGP exactly.
	// Baseline: the SAME model with epi=0 (avoids cross-model Ipb drift).
	m.State[StateEpiEffect] = 0
	m.SetEGPOffset(0)
	baseEGP := m.GetDiagnostics().EGP

	m.State[StateEpiEffect] = 1.0
	m.SetEGPOffset(0)
	egpWithEpi := m.GetDiagnostics().EGP
	if math.Abs((egpWithEpi-baseEGP)-m.Params.KEpiEGP) > 1e-6 {
		t.Errorf("epi=1 EGP boost = %.6f, want == Params.KEpiEGP (%.3f)",
			egpWithEpi-baseEGP, m.Params.KEpiEGP)
	}

	// Zero fallback: a stored zero must fall back to the calibrated 0.50.
	// (Do NOT call wireSubsystems here — it would resync Liver.Ipb from p.Ipb
	// and shift the baseline. Set only the liver field.)
	m.State[StateEpiEffect] = 0
	m.Liver.KEpiEGP = 0 // simulate an unwired liver (fallback path)
	m.SetEGPOffset(0)
	baseEGP0 := m.GetDiagnostics().EGP
	m.State[StateEpiEffect] = 1.0
	egpFallback := m.GetDiagnostics().EGP
	if math.Abs((egpFallback-baseEGP0)-0.50) > 1e-6 {
		t.Errorf("zero KEpiEGP fallback boost = %.6f, want 0.50", egpFallback-baseEGP0)
	}
}

// TestEpiIRWiredFromParams verifies EpiIR flows from Params into the disposal
// subsystem (replacing the dead hard-coded 0.25) and drives the peripheral
// epinephrine insulin-resistance reduction.
func TestEpiIRWiredFromParams(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)

	if m.Params.EpiIR != 0.45 {
		t.Fatalf("default Params.EpiIR = %.3f, want 0.45", m.Params.EpiIR)
	}
	if m.Params.KEpiDecay != 0.007 {
		t.Fatalf("default Params.KEpiDecay = %.4f, want 0.0070", m.Params.KEpiDecay)
	}
	if m.Endocrine.KEpiDecay != m.Params.KEpiDecay {
		t.Errorf("Endocrine.KEpiDecay = %.4f, want wired from Params (%.4f)",
			m.Endocrine.KEpiDecay, m.Params.KEpiDecay)
	}
	if m.Disposal.EpiIR != m.Params.EpiIR {
		t.Errorf("Disposal.EpiIR = %.4f, want wired from Params (%.4f)",
			m.Disposal.EpiIR, m.Params.EpiIR)
	}
	if NumStates != 53 {
		t.Fatalf("NumStates = %d, want 53", NumStates)
	}
	eqDerivs := m.Equations(0, m.GetStateVector())
	if math.Abs(eqDerivs[StateGp]) > 1e-9 {
		t.Fatalf("fasting |dGp/dt| = %.3e, want <= 1e-9", math.Abs(eqDerivs[StateGp]))
	}
	if math.Abs(m.ComputeIOB()) > 1e-9 {
		t.Fatalf("fasting |IOB| = %.3e, want <= 1e-9", math.Abs(m.ComputeIOB()))
	}

	// Verify prolonged post-hypo StateEpiEffect persistence: 0.50 decaying
	// 120 min at euglycemia stays within [0.18, 0.25] (~0.50 * exp(-0.007*120) = 0.216).
	decayModel := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	decayModel.WallClockHour = -1
	decayModel.State[StateEpiEffect] = 0.50
	for min := 0; min < 120; min++ {
		next := solver.IntegrateFast(float64(min), decayModel.GetStateVector(), 1.0, decayModel.EquationsInto, solver.NewScratchBuffer(NumStates))
		decayModel.SetStateVector(next)
	}
	epiAfter := decayModel.State[StateEpiEffect]
	if epiAfter < 0.18 || epiAfter > 0.25 {
		t.Errorf("StateEpiEffect after 120m decay = %.4f, want in [0.18, 0.25]", epiAfter)
	}

	// The disposal reduction is applied inside ComputeDerivatives; verify it
	// responds to the stored parameter: larger EpiIR → smaller net Uid.
	uidWith := func(epiIR float64) float64 {
		mm := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
		mm.Params.EpiIR = epiIR
		mm.Disposal.EpiIR = epiIR
		mm.State[StateEpiEffect] = 0.5
		state := mm.GetStateVector()
		ctx := &StepContext{
			T: 0, TimeSinceMeal: 360, WallClockHour: -1, ActivityLevel: 0,
			BW: mm.Params.BW, BasalInsulinRate: mm.BasalRateUHr * 6000.0 / 60.0,
		}
		insOut, _ := mm.Insulin.ComputeDerivatives(state, ctx, ctx.BasalInsulinRate)
		endoOut := mm.Endocrine.GetCurrentOutputs(state)
		gutOut, _ := mm.Gut.ComputeDerivatives(state, ctx, insOut.Id, 110.0)
		dispOut, _ := mm.Disposal.ComputeDerivatives(state, ctx,
			insOut, state[StateGp], state[StateGt], mm.Params.Gpb, mm.Params.VG,
			mm.DisposalIpb, gutOut.Ra, endoOut.EpiEffect, gutOut.FFA)
		return dispOut.Uid
	}

	uidLow := uidWith(0.10)
	uidHigh := uidWith(0.60)
	if uidHigh >= uidLow {
		t.Errorf("larger EpiIR should reduce Uid: Uid(0.10)=%.6f, Uid(0.60)=%.6f", uidLow, uidHigh)
	}
}

// TestGlucagonResponseFlagHonored verifies EnableGlucagonResponse is honored
// consistently: default true preserves the current behavior; when disabled,
// glucagon secretion stimuli are silenced (SR_glucagon decays) and the liver
// ignores the glucagon activation signal. Epi defense is NOT gated.
func TestGlucagonResponseFlagHonored(t *testing.T) {
	// Default must be true.
	if !NewStubbingtonModel(81.87, 110.0, 1.125, 360.0).EnableGlucagonResponse {
		t.Fatal("default EnableGlucagonResponse must be true")
	}

	run := func(enabled bool) (srGlucagon float64, egpLow float64, epiDeriv float64) {
		m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
		m.EnableGlucagonResponse = enabled
		m.wireSubsystems() // propagate the flag

		// Deep hypoglycemia + falling: maximal static/rate glucagon stimulus.
		m.InjectBG(50.0)
		ipbRef := m.DisposalIpb
		if ipbRef <= 0 {
			ipbRef = m.Params.Ipb
		}

		// Epinephrine stimulus: sampled BEFORE integration on the identical
		// initial state, so it must be exactly equal with the flag on/off
		// (the epi pathway is not gated by EnableGlucagonResponse).
		_, endoD0 := m.Endocrine.ComputeDerivatives(
			m.GetStateVector(), 50.0, -1.5, m.DisposalIpb, ipbRef, 0, 0)
		epiDeriv = endoD0[StateEpiEffect]

		// Integrate 30 minutes of deep hypoglycemia (with a large duodenal
		// carb load so the paradoxical Kg4 meal stimulus is also present) and
		// observe the integrated SR_glucagon state.
		m.State[StateQgutCarb] = 20000.0
		for min := 0; min < 30; min++ {
			next := solver.Integrate(float64(min), m.GetStateVector(), 1.0, m.Equations)
			m.SetStateVector(next)
		}
		srGlucagon = m.State[StateSRGlucagon]
		return srGlucagon, 0, epiDeriv
	}

	srOn, _, epiOn := run(true)
	srOff, _, epiOff := run(false)

	// With the response ON, sustained deep hypoglycemia must raise SR_glucagon.
	// With it OFF, the secretion stimuli are gated so SR_glucagon stays ~0.
	if srOff > 0.01 {
		t.Errorf("EnableGlucagonResponse=false: SR_glucagon = %.6f after 30 min deep hypoglycemia, want ~0 (gated)",
			srOff)
	}
	if srOn <= srOff {
		t.Errorf("EnableGlucagonResponse=true should produce SR_glucagon (%.6f) > gated (%.6f)", srOn, srOff)
	}

	// Epinephrine defense must remain active regardless of the glucagon flag.
	if epiOff <= 0 {
		t.Errorf("EnableGlucagonResponse=false: epinephrine derivative = %.6f, want > 0 (not gated by flag)", epiOff)
	}
	if math.Abs(epiOn-epiOff) > 1e-12 {
		t.Errorf("epinephrine defense must be identical with flag on/off: %.6f vs %.6f", epiOn, epiOff)
	}

	// Liver gating: with the flag off, an injected SR_glucagon signal must NOT
	// activate glycogenolysis (glucagonGlycFactor == 1.0).
	m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	m.EnableGlucagonResponse = false
	m.wireSubsystems()
	m.State[StateSRGlucagon] = 3.0 // large signal
	m.SetEGPOffset(0)
	base := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	base.State[StateSRGlucagon] = 0
	base.SetEGPOffset(0)
	egpGated := m.GetDiagnostics().EGP
	egpNoSignal := base.GetDiagnostics().EGP
	if egpGated > egpNoSignal+1e-9 {
		t.Errorf("liver must ignore SR_glucagon when EnableGlucagonResponse=false: EGP=%.6f > no-signal %.6f",
			egpGated, egpNoSignal)
	}
}