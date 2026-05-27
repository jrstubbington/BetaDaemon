package stubbington

import "math"

// =============================================================================
// Disposal Subsystem: Tissue-Specific Glucose Utilization
// =============================================================================
//
// PHASE 3 IMPLEMENTATION: Decomposes the monolithic UVA/Padova Uid into
// tissue-specific glucose disposal pathways:
//
//   1. MUSCLE (skeletal, ~70% of insulin-mediated disposal):
//      GLUT4 translocation driven by a 2-step insulin signaling cascade.
//      The cascade (receptor→Akt and Akt→GLUT4) replaces the single X
//      compartment, breaking the ISM×IAS degeneracy.
//
//   2. ADIPOSE (~10-15% of insulin-mediated disposal):
//      GLUT4 in adipocytes, slower time constants than muscle.
//      Smaller Vmax but same cascade architecture.
//
//   3. BRAIN/CNS (insulin-independent, fixed):
//      GLUT1/GLUT3 transporters — not insulin-responsive.
//      Fixed rate (Fcns ≈ 1.0 mg/kg/min).
//
//   4. EXERCISE (AMPK-mediated, insulin-independent):
//      Muscle contraction activates AMPK → GLUT4 translocation.
//      Completely independent of insulin signaling cascade.
//
//   5. NIMGU — Non-Insulin-Mediated Glucose Uptake:
//      Concentration-dependent GLUT1/GLUT2 passive transport.
//      Bergman's glucose effectiveness (SG).
//
//   6. TEF — Thermic Effect of Food:
//      Metabolic processing of nutrients increases basal utilization.
//
// THE 2-STEP INSULIN SIGNALING CASCADE:
//
// OLD (Phase 1 stub, same as UVA/Padova):
//   I → X (single compartment, τ = 1/P2U)
//   Uid = (Vm0 + Vmx×X) × Gt/(Km0+Gt)
//
//   PROBLEM: ISM scales Vmx, IAS scales P2U. A faster rise with lower
//   amplitude gives the same AUC, so the optimizer can't distinguish them.
//
// NEW (Phase 3):
//   I → X_receptor → X_glut4 (two sequential compartments)
//
//   dX_receptor/dt = -k_receptor × X_receptor + k_receptor × (I - Ipb)
//   dX_glut4/dt    = -k_glut4 × X_glut4 + k_glut4 × X_receptor
//
//   The convolution of two exponentials produces a bell-shaped response
//   (delayed peak, not monotonic rise). The peak timing depends on both
//   k_receptor and k_glut4, while the peak amplitude depends on the input
//   AND both rates. This makes ISM (amplitude) and IAS (shape) identifiable.
//
// PHYSIOLOGY:
//   Step 1 (k_receptor): Insulin binds receptor → autophosphorylation →
//     IRS1 → PI3K → PIP3 → Akt phosphorylation. τ ≈ 3-8 min (Saltiel 2001)
//   Step 2 (k_glut4): Akt → AS160 → GLUT4 vesicle exocytosis →
//     membrane insertion → glucose transport. τ ≈ 10-25 min (Bogan 2012)
//
// References:
//   - Saltiel AR, Kahn CR. 2001. "Insulin signalling and the regulation of
//     glucose and lipid metabolism." Nature.
//   - Bogan JS. 2012. "Regulation of glucose transporter translocation in
//     health and diabetes." Annu Rev Biochem.
//   - DeFronzo RA et al. 1985. "Effects of insulin on peripheral and
//     splanchnic glucose metabolism." J Clin Invest.
//   - Ziel FH et al. 1988. "Glucose transport is rate limiting for skeletal
//     muscle glucose metabolism in normal and STZ rats." Diabetes.
//   - Bergman RN et al. 1981. "Quantitative estimation of insulin sensitivity."
//     Am J Physiol.

// DisposalSubsystem holds parameters for tissue-specific glucose disposal.
type DisposalSubsystem struct {
	// ─── Muscle Parameters (dominant insulin-dependent tissue) ────────────

	// VmMuscle is the maximum muscle glucose disposal rate. Skeletal muscle
	// is responsible for ~70% of insulin-mediated disposal (DeFronzo 1985).
	VmMuscle float64 // mg/kg/min at maximal GLUT4 translocation

	// VmxMuscle scales insulin action → muscle disposal. This is the
	// counterpart to the old Vmx, but now muscle-specific.
	VmxMuscle float64 // mg/kg/min per unit of X_glut4

	// KmMuscle is the Michaelis-Menten half-saturation for tissue glucose
	// concentration. Same role as Km0 in the old model.
	KmMuscle float64 // mg/kg

	// Kx is the GLUT4 half-saturation for insulin action. Limits maximal
	// GLUT4 translocation (Ziel 1988 — glucose transport is rate-limiting).
	Kx float64 // pmol/L

	// ─── Adipose Parameters (~10-15% of insulin-mediated disposal) ───────

	// VmAdipose is the basal adipose glucose disposal rate.
	VmAdipose float64 // mg/kg/min

	// VmxAdipose scales insulin action → adipose disposal. Adipose has
	// GLUT4 but much less tissue mass than muscle.
	VmxAdipose float64 // mg/kg/min per unit of X_glut4

	// KmAdipose is the adipose tissue Michaelis-Menten half-saturation.
	KmAdipose float64 // mg/kg

	// ─── Brain/CNS Parameters (insulin-independent) ──────────────────────

	// Fcns is the fixed CNS glucose consumption rate. GLUT1 and GLUT3
	// transporters are constitutively expressed, not insulin-responsive.
	Fcns float64 // mg/kg/min (typically ~1.0)

	// ─── 2-Step Insulin Signaling Cascade ─────────────────────────────────

	// KReceptor is the receptor/Akt activation rate (step 1).
	// τ = 1/KReceptor ≈ 5 min (Saltiel 2001).
	// This is where IAS acts — faster receptor activation means faster
	// onset of insulin action.
	KReceptor float64 // 1/min

	// KGlut4 is the GLUT4 translocation rate (step 2).
	// τ = 1/KGlut4 ≈ 20 min (Bogan 2012).
	// This is an intrinsic tissue property, NOT patient-specific.
	KGlut4 float64 // 1/min

	// P2U_slow is the slow insulin action rate for Xs (glycogen synthase).
	// τ ≈ 67 min. Affects disposal via muscle glycogen synthesis pathway.
	P2U_slow float64 // 1/min

	// FracSlow is the fraction of disposal via the slow Xs pathway.
	FracSlow float64

	// ─── NIMGU — Non-Insulin-Mediated Glucose Uptake ─────────────────────

	// SG is the Bergman glucose effectiveness — concentration-dependent
	// disposal via GLUT1/GLUT2. Acts on Gp (plasma), not Gt (tissue).
	SG float64 // 1/min

	// ─── Fasting Receptor Up-Regulation ──────────────────────────────────

	// During prolonged fasting, insulin receptors are upregulated (Roth 1975),
	// increasing sensitivity when insulin finally arrives.
	EnableFastingReceptorUpReg bool

	// ─── Exercise ────────────────────────────────────────────────────────

	EnableExerciseContractionUptake bool
	EnableExerciseInsulinSens       bool

	// Exercise contraction parameters
	VmExercise float64 // Max exercise disposal rate (mg/kg/min)
	KmExercise float64 // Exercise half-saturation (mg/kg)

	// ─── Circadian ──────────────────────────────────────────────────────

	EnableCircadianInsulinSens bool

	// ─── Glucose Toxicity ───────────────────────────────────────────────

	EnableGlucoseToxicity bool

	// ─── TEF ─────────────────────────────────────────────────────────────

	TEFGain float64 // Max utilization boost from TEF (mg/kg/min per normalized TEF)
	TEFRef  float64 // Reference thermic load for normalization (kcal)
}

// ComputeDerivatives calculates tissue-specific disposal derivatives.
func (d *DisposalSubsystem) ComputeDerivatives(state []float64, ctx *StepContext,
	ins InsulinOutput, Gp, Gt, Gpb, VG, ipb, Ra, epiEffect float64) (DisposalOutput, [NumStates]float64) {

	var derivs [NumStates]float64
	var output DisposalOutput

	XReceptor := state[StateXReceptor]
	XGlut4 := state[StateX]
	Xs := state[StateXs]
	Rup := state[StateRup]

	I := ins.I
	G := Gp / VG

	// =====================================================================
	// 2-STEP INSULIN SIGNALING CASCADE
	// =====================================================================
	//
	// Step 1: Receptor → Akt (fast, patient-variable via IAS)
	// Step 2: Akt → GLUT4 translocation (medium, tissue property)
	//
	// The convolution produces a bell-shaped GLUT4 response:
	//   - Peak time ≈ ln(k1/k2) / (k1-k2) (when k1≠k2)
	//   - Peak height ∝ (I-Ipb) × k1/(k1-k2) × [k2^(k2/(k1-k2)) - k1^(k2/(k1-k2))]
	//
	// ISM scales VmxMuscle (amplitude), IAS scales KReceptor (onset shape).
	// These produce DIFFERENT effects on the glucose response curve,
	// breaking the degeneracy that plagued the single-compartment model.

	// Step 1: Receptor/Akt activation
	effectiveKReceptor := d.KReceptor

	// Exercise boosts receptor sensitivity (AMPK primes IRS1, Wojtaszewski 2000)
	if d.EnableExerciseInsulinSens && ctx.ActivityLevel > 0 {
		effectiveKReceptor *= ExerciseP2UBoostFactor(ctx.ActivityLevel)
	}

	// Physics cap: receptor activation can't be faster than binding kinetics
	// (minimum ~2 min for receptor autophosphorylation, Saltiel 2001)
	if effectiveKReceptor > 0.50 {
		effectiveKReceptor = 0.50
	}

	// Step 1 ODE: receptor activation driven by plasma insulin above basal
	derivs[StateXReceptor] = -effectiveKReceptor*XReceptor + effectiveKReceptor*(I-ipb)

	// Step 2 ODE: GLUT4 translocation driven by receptor activation
	// Note: driven by XReceptor, NOT by (I-Ipb) — this is the cascade
	derivs[StateX] = -d.KGlut4*XGlut4 + d.KGlut4*XReceptor

	// Slow pathway (glycogen synthase): unchanged, direct from insulin
	if d.P2U_slow > 0 {
		derivs[StateXs] = -d.P2U_slow*Xs + d.P2U_slow*(I-ipb)
	}

	// ─── Fasting Receptor Up-Regulation ─────────────────────────────────
	if d.EnableFastingReceptorUpReg {
		targetRup := 1.0
		tauRup := 60.0
		if Ra < 0.1 {
			targetRup = 2.0
			tauRup = 180.0
		}
		derivs[StateRup] = (targetRup - Rup) / tauRup
	}

	// =====================================================================
	// TISSUE-SPECIFIC DISPOSAL
	// =====================================================================

	// ─── Combine Fast + Slow Pathways ───────────────────────────────────
	effectiveX := XGlut4
	if d.FracSlow > 0 {
		effectiveX = (1.0-d.FracSlow)*XGlut4 + d.FracSlow*Xs
	}
	output.EffectiveX = effectiveX

	// ─── Circadian Modulation of Insulin Sensitivity ────────────────────
	circadianFactor := 1.0
	if d.EnableCircadianInsulinSens && ctx.WallClockHour >= 0 {
		circadianFactor = CircadianInsulinSensFactor(ctx.WallClockHour, 10.0, 0.15)
	}

	// ─── GLUT4 Saturation (shared between muscle and adipose) ───────────
	// At high X, GLUT4 translocation saturates (limited vesicles).
	// Michaelis-Menten on X: prevents runaway at high insulin.
	saturatedX := effectiveX
	if d.Kx > 0 && effectiveX > 0 {
		saturatedX = d.Kx * effectiveX / (effectiveX + d.Kx)
	}

	// ─── MUSCLE DISPOSAL ────────────────────────────────────────────────
	// Uid_muscle = (Vm0_muscle + Vmx_muscle × X_saturated × Rup × circadian) × Gt/(Km+Gt)
	effectiveVmxMuscle := d.VmxMuscle * Rup * circadianFactor
	muscleDisposalRate := d.VmMuscle + effectiveVmxMuscle*saturatedX

	// Handle negative X (insulin below basal)
	if saturatedX < 0 && effectiveVmxMuscle*saturatedX < 0 {
		// Exponential floor: disposal can't drop below brain-obligate level
		maxDrop := d.VmMuscle * 0.5
		drop := maxDrop * (1.0 - math.Exp(effectiveVmxMuscle*saturatedX/maxDrop))
		muscleDisposalRate = d.VmMuscle - drop
	}

	UidMuscle := muscleDisposalRate * Gt / (d.KmMuscle + Gt)

	// ─── ADIPOSE DISPOSAL ───────────────────────────────────────────────
	// Same cascade (XGlut4) but smaller Vmax and different Km.
	// Adipose GLUT4 density is lower than muscle (Shepherd & Kahn 1999).
	adiposeDisposalRate := d.VmAdipose + d.VmxAdipose*saturatedX*circadianFactor
	if adiposeDisposalRate < 0 {
		adiposeDisposalRate = 0
	}
	UidAdipose := adiposeDisposalRate * Gt / (d.KmAdipose + Gt)

	// ─── BRAIN/CNS DISPOSAL ─────────────────────────────────────────────
	// Fixed rate — GLUT1/GLUT3 are constitutively expressed.
	// Not affected by insulin, exercise, or circadian modulation.
	UidBrain := d.Fcns

	// ─── EXERCISE CONTRACTION UPTAKE (AMPK) ─────────────────────────────
	// Completely independent of the insulin signaling cascade.
	// AMPK directly translocates GLUT4 via a separate signaling pathway.
	// Acts on Gp (plasma glucose), not Gt (tissue), because exercising
	// muscle has massively increased blood flow.
	UidExercise := 0.0
	if d.EnableExerciseContractionUptake && ctx.ActivityLevel > 0 {
		UidExercise = d.VmExercise * ctx.ActivityLevel * Gp / (d.KmExercise + Gp)
	}

	// ─── TEF DISPOSAL BOOST ─────────────────────────────────────────────
	tefGut := state[StateTEFGut]
	tefActive := state[StateTEFActive]

	UidTEF := 0.0
	if d.TEFGain > 0 && d.TEFRef > 0 && (tefGut > 0.01 || tefActive > 0.01) {
		tefKa := 0.012
		tefKe := 0.004
		derivs[StateTEFGut] = -tefKa * tefGut
		derivs[StateTEFActive] = tefKa*tefGut - tefKe*tefActive

		tefNorm := tefActive / d.TEFRef
		UidTEF = d.TEFGain * tefNorm * Gt / (d.KmMuscle + Gt)
	}

	// ─── TOTAL INSULIN-DEPENDENT DISPOSAL ───────────────────────────────
	Uid := UidMuscle + UidAdipose + UidExercise + UidTEF

	// ─── GLUCOSE TOXICITY (affects muscle GLUT4 only) ───────────────────
	// Chronic hyperglycemia impairs GLUT4 translocation and insulin
	// receptor substrate phosphorylation (Yki-Järvinen 1990).
	if d.EnableGlucoseToxicity && G > 180.0 {
		maxImpairment := 0.50
		excess := (G - 180.0) / 120.0
		if excess > 1.0 {
			excess = 1.0
		}
		// Only impairs insulin-dependent disposal, not brain or AMPK
		insulinDependentPortion := UidMuscle + UidAdipose
		toxicityReduction := insulinDependentPortion * maxImpairment * excess
		Uid -= toxicityReduction
	}

	// ─── EPINEPHRINE PERIPHERAL IR ──────────────────────────────────────
	// β₂-adrenergic activation suppresses muscle GLUT4 translocation
	if epiEffect > 0.01 {
		epiIR := 0.25
		insulinDependentPortion := UidMuscle + UidAdipose
		epiReduction := insulinDependentPortion * epiIR * epiEffect
		Uid -= epiReduction
	}

	if Uid < 0 {
		Uid = 0
	}

	// ─── NIMGU (Glucose Effectiveness) ──────────────────────────────────
	GpFasting := Gpb * VG
	UidNIMGU := 0.0
	if d.SG > 0 && Gp > GpFasting {
		UidNIMGU = d.SG * (Gp - GpFasting)
	}

	// ─── Output Assembly ────────────────────────────────────────────────
	output.Uid = Uid
	output.Uii = UidBrain
	output.UidNIMGU = UidNIMGU
	output.UidTEF = UidTEF
	output.UidMuscle = UidMuscle
	output.UidAdipose = UidAdipose
	output.UidExercise = UidExercise

	return output, derivs
}
