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

// Parallel slow insulin-action pathway defaults (ST6b_Frac14_Vmx1038):
// extends 1U euglycemic clamp t95 to ~224.8m (3.75h) while preserving peak action
// at 57m and CF = 28.0 via DefaultSlowTailVmxMult (leaving Ktr, fast KReceptor,
// and all pre-commit safety floors untouched).
const (
	DefaultP2USlow         = 0.006 // τ ≈ 166.7 min slow glycogen-synthase tail
	DefaultFracSlow        = 0.14  // 14% parallel slow pathway fraction
	DefaultSlowTailVmxMult = 1.038 // CF=28.0 multiplier for VmxMuscle/VmxAdipose
)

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

	// ─── Exercise ────────────────────────────────────────────────────────

	EnableExerciseContractionUptake bool
	EnableExerciseInsulinSens       bool

	// Exercise contraction parameters
	VmExercise float64 // Max exercise disposal rate (mg/kg/min)
	KmExercise float64 // Exercise half-saturation (mg/kg)

	// ─── Circadian ──────────────────────────────────────────────────────

	EnableCircadianInsulinSens bool

	// ─── Epinephrine Peripheral IR ──────────────────────────────────────
	// Max peripheral insulin-resistance fraction from β₂-adrenergic activation.
	// Wired from Params.EpiIR in wireSubsystems (was a dead hard-coded 0.25).
	EpiIR float64

	// ─── Wake-Triggered FOTF Peripheral IR ──────────────────────────────
	AFotfIR float64 // [0.0, 0.50] transient morning peripheral insulin sensitivity reduction

	// ─── Glucose Toxicity ───────────────────────────────────────────────

	EnableGlucoseToxicity bool

	// ─── Pod / Site-Age Efficacy (P3 centered curve) ────────────────────
	// Centered around ~48h: 1.20x Day 1-2 (0..40h), linearly tapering to 0.85x
	// at 72h+, and neutral 1.0x when SiteAgeHours <= 0 (unknown/untracked).
	// Legacy EnableSiteAgePenalty in insulin.go stays off to avoid double-counting.
	EnableSiteAgeEfficacy bool

	// ─── TEF ─────────────────────────────────────────────────────────────

	TEFGain float64 // Max utilization boost from TEF (mg/kg/min per normalized TEF)
	TEFRef  float64 // Reference thermic load for normalization (kcal)

	// ─── MIIR ────────────────────────────────────────────────────────────

	EnableMIIR bool

	// ─── Endogenous Lipolysis / Second-Meal Priming (FFA_C28_120_H30) ───
	// Tracks insulin-suppressed endogenous FFA tone (1.0 = unprimed fasting,
	// 0.0 = fully suppressed/primed), scaling insulin-stimulated muscle and
	// adipose disposal from 0.82x (cold-start) to 1.10x (primed) while
	// leaving fasting basal uptake strictly invariant.
	EnableEndoFFAPriming bool

	// Opt-in IpbAdapt zero-point mode for A/B testing (0 = default Variant C:
	// 50/50 blend on fast path & IpbAdapt on slow path; 1 = pre-Arm-3a pure
	// IpbAdapt on both; 2 = no IpbAdapt / pure fasting ipb on both).
	FastPathIpbAdaptMode int
}

// Slow low-intensity walking / NEAT insulin-sensitivity integrator constants (P3B_16_8h, Duvivier 2017).
// Sustained non-exercise ambulation (~180 steps/hr = 3 steps/min -> ActivityLevel=0.025 half-sat)
// slowly raises peripheral muscle/adipose insulin sensitivity (tau = 8h, capped at +16%).
const (
	NEATSensMaxLift         = 0.16
	NEATSensTauMin          = 480.0
	NEATSensActivityHalfSat = 0.025
)

// CircadianInsulinSensPeakHour and CircadianInsulinSensAmp define the peripheral
// insulin sensitivity circadian rhythm (peak at 22:00 local, nadir at 10:00, ±10%).
const (
	CircadianInsulinSensPeakHour = 22.0
	CircadianInsulinSensAmp      = 0.10
)

// IpbAdaptMaxMult caps the adaptive disposal zero-point (StateIpbAdapt) at
// 1.25x fasting basal Ipb with anti-windup (A3_Vmx_0.94: effFast <= 1.125x),
// preventing multi-day IpbAdapt wind-up and EnKF MeanISM tug-of-war while
// leaving fasting equilibrium and NumStates = 53 invariant.
const (
	IpbAdaptMaxMult        = 1.25
	DefaultIpbAdaptVmxMult = 0.94
)

// Endogenous insulin-suppressed lipolysis / second-meal priming constants (FFA_C28_120_H30).
const (
	EndoFFAColdPenalty = 0.18  // Unprimed fasting peripheral IS = 0.82x
	EndoFFAPrimedLift  = 0.10  // Fully primed peripheral IS = 1.10x (1.34x span)
	EndoFFATauDownMin  = 120.0 // Suppression time constant under I > Ipb (min)
	EndoFFATauUpMin    = 240.0 // Recovery time constant back toward fasting 1.0 (min)
	EndoFFAIHalfPmolL  = 30.0  // Hill-2 half-saturation on excess plasma insulin (pmol/L)
)

const (
	// HighXRecruitmentGain and HighXRecruitmentHalfSat implement a quadratic Hill
	// GLUT4 recruitment boost at large bolus insulin action (X >> basal).
	// Reduced from 0.35 to 0.25 with fractal SC depot slowing (α=0.88) carrying
	// more of the nonlinear large-bolus kinetics.
	HighXRecruitmentGain    = 0.25
	HighXRecruitmentHalfSat = 150.0

	// KmMuscleScale and KmAdiposeScale lower GLUT4 Michaelis-Menten half-saturation
	// (0.60x H2_C3_Hep84 refinement on top of S3's 0.62x scale, matched identically at
	// BG=110) to sharpen low-BG clearance and soften extreme hyperglycemic uptake.
	KmMuscleScale    = 0.65 * 0.62 * 0.60
	KmAdiposeScale   = 0.62 * 0.60
	kmMuscleRefGt110 = 110.0 * 1.88 * (0.065 / 0.079)

	// Hill-2 Randle cycle / MIIR constants (R1 SteepFFA): neutral below 450 mg/dL,
	// steeper high-FFA insulin resistance (0.926@600, 0.837@700, 0.757@800, 0.650@1000).
	RandleBaselineFFA      = 450.0
	RandleMaxReduction     = 0.50
	RandleHalfSatExcessFFA = 360.0
)

// RandleBrakeFactor returns the muscle/adipose insulin-sensitivity multiplier
// from plasma FFA via a Hill-2 curve above RandleBaselineFFA (450 mg/dL).
func RandleBrakeFactor(ffa float64) float64 {
	if ffa <= RandleBaselineFFA {
		return 1.0
	}
	ex := ffa - RandleBaselineFFA
	ex2 := ex * ex
	return 1.0 - RandleMaxReduction*(ex2/(ex2+RandleHalfSatExcessFFA*RandleHalfSatExcessFFA))
}

// PodAgeEfficacyFactor returns the centered infusion-site insulin efficacy
// multiplier (P3) as a function of cannula/pod age in hours:
//   - <= 0 (unknown/untracked): 1.00 (neutral)
//   - (0, 40h] (Day 1–2): 1.20
//   - (40h, 72h): linear taper from 1.20 down to 0.85
//   - >= 72h (Day 3+): 0.85
func PodAgeEfficacyFactor(siteAgeHours float64) float64 {
	if siteAgeHours <= 0 {
		return 1.0
	}
	if siteAgeHours <= 40.0 {
		return 1.20
	}
	frac := (siteAgeHours - 40.0) / 32.0
	if frac > 1.0 {
		frac = 1.0
	}
	return 1.20 - 0.35*frac
}

// Causal 72-hour slow glucotoxicity constants (GT2_OneSided_35):
// One-sided peripheral muscle insulin-sensitivity attenuation driven by
// multi-day hyperglycemia (Trailing72hBG > 160 mg/dL, tau = 72h).
// Strictly neutral (1.0) at <= 160 mg/dL or when unseeded (0), leaving
// fasting equilibrium (110 mg/dL), well-controlled cohorts, and all
// clinical guardrails invariant.
const (
	SlowGlucotoxThresholdMgDl = 160.0
	SlowGlucotoxMaxDrop       = 0.35
	SlowGlucotoxHalfSatMgDl   = 80.0
	SlowGlucotoxTauMin        = 4320.0
)

// SlowGlucotoxFactor returns the peripheral muscle insulin-sensitivity
// multiplier for causal 72-hour EWMA glucose (mg/dL). Returns 1.0 when
// trailing72hBG <= SlowGlucotoxThresholdMgDl (including 0 / disabled) or
// non-finite; otherwise 1.0 - 0.35 * (g - 160) / (g - 160 + 80).
func SlowGlucotoxFactor(trailing72hBG float64) float64 {
	if math.IsNaN(trailing72hBG) || math.IsInf(trailing72hBG, 0) || trailing72hBG <= SlowGlucotoxThresholdMgDl {
		return 1.0
	}
	ex := trailing72hBG - SlowGlucotoxThresholdMgDl
	return 1.0 - SlowGlucotoxMaxDrop*(ex/(ex+SlowGlucotoxHalfSatMgDl))
}

// ComputeDerivatives calculates tissue-specific disposal derivatives.
func (d *DisposalSubsystem) ComputeDerivatives(state []float64, ctx *StepContext,
	ins InsulinOutput, Gp, Gt, Gpb, VG, ipb, Ra, epiEffect, ffa float64) (DisposalOutput, [NumStates]float64) {

	var derivs [NumStates]float64
	var output DisposalOutput

	XGlut4 := state[StateX]
	Xs := state[StateXs]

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

	// ─── Adaptive Disposal Zero-Point (Receptor Desensitization) ────────
	// IpbAdapt slowly tracks chronic hyperinsulinemia with τ=24 hours (1440 min).
	// Previously τ=200 min stole 35-50% of active bolus tails and sustained basal changes.
	// Physiology: receptor internalization / tachyphylaxis (Gavin 1974).
	IpbAdapt := state[StateIpbAdapt]
	KAdaptDisposal := 1.0 / 1440.0 // 1/min → τ = 24h chronic receptor adaptation
	derivs[StateIpbAdapt] = KAdaptDisposal * (I - IpbAdapt)
	effectiveAdapt := IpbAdapt
	if ipb > 0 {
		maxAdapt := IpbAdaptMaxMult * ipb
		if IpbAdapt >= maxAdapt && derivs[StateIpbAdapt] > 0 {
			derivs[StateIpbAdapt] = 0
		}
		if effectiveAdapt > maxAdapt {
			effectiveAdapt = maxAdapt
		}
	}

	// Step 1: Receptor/Akt activation
	effectiveKReceptor := d.KReceptor

	// ─── AMPK Activity Flux (Exercise Persistence) ─────────────────────────
	// SMOOTH CHARGE/RELAX THRESHOLD (ODE audit, Bucket 2, Item 5): identical
	// continuous treatment as StateSigma in liver.go — charge when
	// ActivityLevel >= ampk (equality is stationary), relax toward
	// ActivityLevel when above it. The old strict `ActivityLevel > ampk`
	// flip-flop had a discontinuous derivative at the equilibrium
	// ampk == ActivityLevel and chattered under RK4; the fast charge
	// (tau = 2 min) and slow decay (tau = 6 h) are unchanged away from the
	// threshold, and the relaxation still decays through 0 exactly when
	// ActivityLevel == 0 (post-exercise persistence preserved).
	ampk := state[StateAMPK]
	derivs[StateAMPK] = smoothChargeDecayRate(ampk, ctx.ActivityLevel, 0.5, 360.0)

	// Exercise boosts receptor sensitivity (AMPK primes IRS1, Wojtaszewski 2000)
	// Now driven by the persistent AMPK state, not instantaneous ActivityLevel
	if d.EnableExerciseInsulinSens && ampk > 0 {
		effectiveKReceptor *= ExerciseP2UBoostFactor(ampk)
	}

	// Slow low-intensity walking / NEAT insulin-sensitivity integrator (P3B_16_8h).
	neatMult := 1.0
	if d.EnableExerciseInsulinSens {
		neat := state[StateNEATSens]
		if neat < 0 {
			neat = 0
		} else if neat > 1.0 {
			neat = 1.0
		}
		drive := 0.0
		if ctx.ActivityLevel > 0 {
			drive = ctx.ActivityLevel / (ctx.ActivityLevel + NEATSensActivityHalfSat)
		}
		derivs[StateNEATSens] = (drive - neat) / NEATSensTauMin
		if neat > 0 {
			neatMult = 1.0 + NEATSensMaxLift*neat
		}
	}

	// ─── MEAL-INDUCED INSULIN RESISTANCE (MIIR) / Randle Cycle ──────────────
	// FFA substrate competition slows muscle GLUT4 disposal capacity via randleBrake
	// below (Wolpert 2013); avoid double-penalizing receptor signaling speed here.

	// Physics cap: receptor activation can't be faster than binding kinetics
	// (minimum ~2 min for receptor autophosphorylation, Saltiel 2001)
	if effectiveKReceptor > 0.50 {
		effectiveKReceptor = 0.50
	}

	// Variant C (Arm 3a, default FastPathIpbAdaptMode == 0): blend the adaptive
	// zero-point 50/50 with fasting ipb for the fast pathway. Mode 1 uses pure
	// IpbAdapt (pre-Arm-3a); Mode 2 uses pure fasting ipb (no adaptive shift).
	effIpb := 0.5*effectiveAdapt + 0.5*ipb
	slowZero := effectiveAdapt
	switch d.FastPathIpbAdaptMode {
	case 1:
		effIpb = effectiveAdapt
	case 2:
		effIpb = ipb
		slowZero = ipb
	}
	cascadeInput := I - effIpb
	if cascadeInput < 0 {
		cascadeInput = 0
	}

	// 2-STAGE ERLANG CASCADE (P2a): StateXReceptor -> StateX with per-stage rate
	// kStage = 2 * effectiveKReceptor (0.110/min at nominal KReceptor=0.055/min).
	// Preserves exact mean transit time (2 / (2*p2) = 1/p2 ≈ 18.2 min) while giving
	// a sharper 0-20m S-curve onset dead-time and shorter 3-6h decay tail.
	kStage := 2.0 * effectiveKReceptor
	XRec := state[StateXReceptor]
	derivs[StateXReceptor] = kStage * (cascadeInput - XRec)
	derivs[StateX] = kStage * (XRec - XGlut4)

	// Slow pathway (glycogen synthase): also clamped at zero
	if d.P2U_slow > 0 {
		slowInput := I - slowZero
		if slowInput < 0 {
			slowInput = 0
		}
		derivs[StateXs] = -d.P2U_slow*Xs + d.P2U_slow*slowInput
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
		// T1D dawn-phenomenon profile (Circ_Shift22): -10% AM sensitivity nadir (~10 AM), +10% PM peak (~10 PM).
		circadianFactor = CircadianInsulinSensFactor(ctx.WallClockHour, CircadianInsulinSensPeakHour, CircadianInsulinSensAmp)
	}

	// ─── GLUT4 Saturation (shared between muscle and adipose) ───────────
	// At high X, GLUT4 translocation saturates (limited vesicles).
	// Michaelis-Menten on X: prevents runaway at high insulin.
	saturatedX := effectiveX
	if d.Kx > 0 && effectiveX > 0 {
		saturatedX = d.Kx * effectiveX / (effectiveX + d.Kx)
	}
	if saturatedX > 0 {
		r := saturatedX / HighXRecruitmentHalfSat
		saturatedX *= 1.0 + HighXRecruitmentGain*(r*r/(1.0+r*r))
	}

	// ─── TISSUE MASS PERSONALIZATION ────────────────────────────────────
	// User-specific physiology
	userMuscleKg := 28.1 // kg — actual skeletal muscle mass from body composition
	userAdiposeKg := ctx.BW * 0.26 // 21.29 kg

	// Standard reference human (70kg, 40% muscle, 20% fat)
	refMuscleKg := 70.0 * 0.40 // 28.0 kg
	refAdiposeKg := 70.0 * 0.20 // 14.0 kg

	// Calculate personalized scaling factors
	muscleScale := (userMuscleKg / ctx.BW) / (refMuscleKg / 70.0)
	adiposeScale := (userAdiposeKg / ctx.BW) / (refAdiposeKg / 70.0)

	personalizedVmxMuscle := d.VmxMuscle * muscleScale
	personalizedVmxAdipose := d.VmxAdipose * adiposeScale

	// ─── MUSCLE DISPOSAL ────────────────────────────────────────────────
	// Split into basal (GLUT1-driven, saturates at high BG) and
	// insulin-dependent (GLUT4-driven, higher capacity).
	// Also explicitly applying the Randle Cycle brake directly to Muscle capacity.
	// Randle Cycle / MIIR: normalized to 1.0 at fasting baseline (FFA <= 450 mg/dL).
	// Postprandial FFA surges from high-fat meals induce physiological insulin resistance
	// via a Hill-2 curve up to -50% (R1 SteepFFA, Wolpert 2013) without affecting fasting.
	randleBrake := 1.0
	if d.EnableMIIR {
		randleBrake = RandleBrakeFactor(ffa)
	}
	caffISFactor := CaffeinePeripheralISFactor(ctx.CaffeineNorm)
	fotfISFactor := 1.0
	if ctx.HasWakeTime {
		fotfISFactor = FOTFPeripheralISFactor(ctx.MinutesSinceWake, d.AFotfIR)
	}
	output.CaffeineISFactor = caffISFactor
	output.FOTFISFactor = fotfISFactor
	podEffMult := 1.0
	if d.EnableSiteAgeEfficacy {
		podEffMult = PodAgeEfficacyFactor(ctx.SiteAgeHours)
	}
	slowGlucotoxMult := SlowGlucotoxFactor(ctx.Trailing72hBG)
	effectiveVmxMuscle := personalizedVmxMuscle * circadianFactor * randleBrake * caffISFactor * fotfISFactor * podEffMult * neatMult * slowGlucotoxMult

	// Endogenous insulin-suppressed lipolysis / second-meal priming (StateEndoFFA in [0, 1]).
	primingMult := 1.0
	if d.EnableEndoFFAPriming {
		endoFFA := state[StateEndoFFA]
		if endoFFA < 0 {
			endoFFA = 0
		} else if endoFFA > 1 {
			endoFFA = 1
		}
		iEx := math.Max(0.0, I-ipb)
		i2 := iEx * iEx
		supp := i2 / (i2 + EndoFFAIHalfPmolL*EndoFFAIHalfPmolL)
		target := 1.0 - supp
		tau := EndoFFATauUpMin
		if target < endoFFA {
			tau = EndoFFATauDownMin
		}
		derivs[StateEndoFFA] = (target - endoFFA) / tau
		priming := 1.0 - endoFFA
		primingMult = (1.0 - EndoFFAColdPenalty) + (EndoFFAColdPenalty+EndoFFAPrimedLift)*priming
		effectiveVmxMuscle *= primingMult
	}

	// Basal muscle disposal: GLUT1 transport saturates at high Gt.
	// At Gt > KmGlut1 (≈150), additional glucose barely increases uptake.
	// This prevents CS#14 crash (BG=302→105 with old model).
	// Physiology: GLUT1 Km ≈ 5-7 mM (90-126 mg/dL), well below typical Gt.
	KmGlut1 := 150.0 // mg/kg — effective GLUT1 half-saturation for tissue glucose
	UidMuscleBasal := d.VmMuscle * Gt / (KmGlut1 + Gt)

	// Insulin-dependent disposal: GLUT4 vesicles have much higher capacity.
	// Uses KmMuscle scaled by KmMuscleScale (0.65*0.62x) with Vmx matched at BG=110
	// so normoglycemic disposal is unchanged (stronger clearance <110, softer >110).
	effKmMuscle := d.KmMuscle * KmMuscleScale
	vmxMatched := effectiveVmxMuscle * (effKmMuscle + kmMuscleRefGt110) / (d.KmMuscle + kmMuscleRefGt110)
	UidMuscleInsulin := vmxMatched * saturatedX * Gt / (effKmMuscle + Gt)

	// Handle negative X (insulin below basal)
	if saturatedX < 0 && effectiveVmxMuscle*saturatedX < 0 {
		maxDrop := d.VmMuscle * 0.5
		drop := maxDrop * (1.0 - math.Exp(effectiveVmxMuscle*saturatedX/maxDrop))
		UidMuscleInsulin = -drop * Gt / (d.KmMuscle + Gt)
	}

	UidMuscle := UidMuscleBasal + UidMuscleInsulin

	// ─── ADIPOSE DISPOSAL ───────────────────────────────────────────────
	// Same cascade (XGlut4) but smaller Vmax and different Km, scaled by
	// KmAdiposeScale with matching at BG=110 (Gt = kmMuscleRefGt110).
	effKmAdipose := d.KmAdipose * KmAdiposeScale
	adipMatch := (effKmAdipose + kmMuscleRefGt110) / (d.KmAdipose + kmMuscleRefGt110)
	adiposeDisposalRate := (d.VmAdipose + personalizedVmxAdipose*saturatedX*circadianFactor*randleBrake*podEffMult*neatMult*primingMult) * adipMatch
	if adiposeDisposalRate < 0 {
		adiposeDisposalRate = 0
	}
	UidAdipose := adiposeDisposalRate * Gt / (effKmAdipose + Gt)

	// ─── BRAIN/CNS DISPOSAL ─────────────────────────────────────────────
	// Fixed rate — GLUT1/GLUT3 are constitutively expressed.
	// Not affected by insulin, exercise, or circadian modulation.
	UidBrain := d.Fcns

	// ─── EXERCISE CONTRACTION UPTAKE (AMPK) ─────────────────────────────
	// Completely independent of the insulin signaling cascade.
	// AMPK directly translocates GLUT4 via a separate signaling pathway.
	//
	// SUBSTRATE FIX: U_E is subtracted from dGt/dt (tissue glucose) by
	// EquationsInto — the same pool as U_M (UidMuscle) and U_A (UidAdipose).
	// It therefore must consume TISSUE glucose Gt, not plasma Gp. Mixing
	// plasma-substrate uptake into a tissue-pool outflow violated
	// Conservation of Mass: the exercise flux drained the plasma pool (via
	// the missing Gp coupling) while the tissue pool went negative.
	UidExercise := 0.0
	if d.EnableExerciseContractionUptake && ctx.ActivityLevel > 0 {
		UidExercise = d.VmExercise * ctx.ActivityLevel * Gt / (d.KmExercise + Gt)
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

	// MIIR/Randle reduction is already applied via:
	//   1. randleBrake on effectiveVmxMuscle (muscle capacity)
	//   2. miirFactor on effectiveKReceptor (signaling speed)
	// Do NOT apply a third multiplicative tax here — that was double-counting.

	// ─── GLUCOSE TOXICITY (affects muscle GLUT4 only) ───────────────────
	// Chronic hyperglycemia impairs GLUT4 translocation and insulin
	// receptor substrate phosphorylation (Yki-Järvinen 1990).
	if d.EnableGlucoseToxicity && G > 180.0 {
		// Glucose toxicity is a CHRONIC condition (weeks/months of high A1c),
		// not an acute minute-by-minute reaction. A 98% impairment created a
		// runaway death spiral: high BG → weak insulin → higher BG → weaker insulin.
		// Cap at 15% to represent mild acute desensitization without the feedback loop.
		maxImpairment := 0.15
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
	// β₂-adrenergic activation suppresses muscle GLUT4 translocation.
	// Clamp epiEffect to [0, 1]: it is a dimensionless 0–1 effect compartment,
	// but the integration of dEpi/dt can overshoot during steep ramps.
	if epiEffect > 0.01 {
		if epiEffect > 1.0 {
			epiEffect = 1.0
		}
		// Use the STORED parameter (m.Params.EpiIR, wired in wireSubsystems)
		// instead of a dead hard-coded literal; fall back to the default
		// value only when the stored value is unset (zero).
		epiIR := d.EpiIR
		if epiIR <= 0 {
			epiIR = 0.45
		}
		insulinDependentPortion := UidMuscle + UidAdipose
		epiReduction := insulinDependentPortion * epiIR * epiEffect
		Uid -= epiReduction
	}

	if Uid < 0 {
		Uid = 0
	}

	// ─── NIMGU (Glucose Effectiveness) ──────────────────────────────────
	// Non-insulin mediated glucose uptake via GLUT1/GLUT2 transporters.
	// These transporters have FINITE capacity (Mueckler 1994), so NIMGU
	// SATURATES at high glucose. The old linear form (SG × ΔGp) produced
	// 2+ mg/kg/min at BG=300, crashing hyperglycemic windows unrealistically.
	// Michaelis-Menten: NIMGU = SG × Km_nimgu × ΔGp / (ΔGp + Km_nimgu)
	// At ΔGp << Km_nimgu: reduces to SG × ΔGp (linear, same as before)
	// At ΔGp >> Km_nimgu: saturates at SG × Km_nimgu ≈ 0.5 mg/kg/min
	GpFasting := Gpb * VG
	UidNIMGU := 0.0
	if d.SG > 0 && Gp > GpFasting {
		deltaGp := Gp - GpFasting
		KmNIMGU := 150.0 // mg/kg — half-saturation. At ΔGp=150 (~80 mg/dL above fasting): 50% of max.
		UidNIMGU = d.SG * KmNIMGU * deltaGp / (deltaGp + KmNIMGU)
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
