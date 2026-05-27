package stubbington

import "math"

// =============================================================================
// Disposal Subsystem: Peripheral Glucose Utilization
// =============================================================================
//
// Models all pathways by which glucose leaves the blood/tissue pools:
//   1. Insulin-dependent disposal (Uid) — muscle GLUT4 translocation
//   2. Insulin-independent disposal (Uii) — brain GLUT1/GLUT3 (Fcns)
//   3. Non-insulin-mediated glucose uptake (NIMGU) — concentration-dependent
//   4. Exercise contraction uptake — AMPK-mediated GLUT4, insulin-independent
//   5. Thermic effect of food (TEF) — metabolic processing boost
//
// Phase 3 will decompose Uid into tissue-specific pathways (muscle, adipose).
// This Phase 1 implementation faithfully reproduces the current UvaPadova Uid
// equations with GLUT4 saturation (Kx), dual-compartment insulin action (X, Xs),
// and fasting receptor up-regulation (Rup).
//
// References:
//   - Dalla Man C et al. 2007. "Meal Simulation Model." IEEE Trans BME.
//   - Bergman RN et al. 1981. "Quantitative estimation of insulin sensitivity."
//   - Ziel FH et al. 1988. "Glucose disposal saturation."

// DisposalSubsystem holds parameters for peripheral glucose disposal.
type DisposalSubsystem struct {
	// Core disposal parameters
	Vm0  float64 // Insulin-independent disposal Vmax (mg/kg/min)
	Vmx  float64 // Insulin-dependent disposal Vmax coefficient (mg/kg/min per pmol/L)
	Km0  float64 // Michaelis-Menten Km (mg/kg)
	Fcns float64 // CNS glucose uptake — fixed (mg/kg/min)
	Kx   float64 // GLUT4 half-saturation for insulin action X (pmol/L)

	// Insulin action dynamics
	P2U      float64 // Fast insulin action rate (1/min), τ = 1/P2U
	P2U_slow float64 // Slow insulin action rate (1/min), τ ≈ 67 min
	FracSlow float64 // Fraction of disposal via slow pathway [0.0–1.0]

	// Glucose effectiveness (Bergman SG)
	SG float64 // Concentration-dependent NIMGU rate (1/min)

	// Fasting receptor up-regulation
	EnableFastingReceptorUpReg bool

	// Exercise
	EnableExerciseContractionUptake bool
	EnableExerciseInsulinSens       bool

	// Circadian
	EnableCircadianInsulinSens bool

	// Glucose toxicity
	EnableGlucoseToxicity bool

	// Insulin-enhanced Vm0
	EnableInsulinEnhancedVm0 bool

	// TEF
	TEFGain float64 // Max glucose utilization boost from TEF (mg/kg/min per normalized TEF)
	TEFRef  float64 // Reference thermic load for normalization (kcal)
}

// ComputeDerivatives calculates disposal subsystem derivatives and total disposal.
//
// Parameters:
//   - state: full ODE state vector
//   - ctx: shared step context
//   - ins: insulin subsystem output (I, Id, Ipb)
//   - Gp, Gt: plasma and tissue glucose pools (mg/kg)
//   - Gpb: fasting plasma glucose (mg/dL)
//   - VG: volume of distribution of glucose (dL/kg)
//   - ipb: basal plasma insulin (pmol/L)
//   - Ra: glucose appearance rate for meal resistance (mg/kg/min)
//   - epiEffect: epinephrine effect level (0–1) for peripheral IR
func (d *DisposalSubsystem) ComputeDerivatives(state []float64, ctx *StepContext,
	ins InsulinOutput, Gp, Gt, Gpb, VG, ipb, Ra, epiEffect float64) (DisposalOutput, [NumStates]float64) {

	var derivs [NumStates]float64
	var output DisposalOutput

	X := state[StateX]
	Xs := state[StateXs]
	Rup := state[StateRup]

	I := ins.I
	G := Gp / VG

	// ─── Insulin Action ODE ─────────────────────────────────────────────
	effectiveP2U := d.P2U

	// Exercise P2U boost (AMPK priming)
	if d.EnableExerciseInsulinSens && ctx.ActivityLevel > 0 {
		effectiveP2U *= ExerciseP2UBoostFactor(ctx.ActivityLevel)
	}

	// Physics cap: GLUT4 translocation minimum time (3-7 min, Bogan 2012)
	if effectiveP2U > 0.20 {
		effectiveP2U = 0.20
	}

	derivs[StateX] = -effectiveP2U*X + effectiveP2U*(I-ipb)

	// Slow insulin action (glycogen synthase pathway, τ=67 min)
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

	// ─── Effective Vmx with modifiers ───────────────────────────────────
	effectiveVmx := d.Vmx * Rup

	// Circadian insulin sensitivity
	if d.EnableCircadianInsulinSens && ctx.WallClockHour >= 0 {
		effectiveVmx *= CircadianInsulinSensFactor(ctx.WallClockHour, 10.0, 0.15)
	}

	// ─── Effective Vm0 ──────────────────────────────────────────────────
	effectiveVm0 := d.Vm0
	if d.EnableInsulinEnhancedVm0 {
		uidInsulinRatio := I / ipb
		if uidInsulinRatio > 1.0 {
			vm0Boost := 0.5 * (uidInsulinRatio - 1.0) / ((uidInsulinRatio - 1.0) + 3.0)
			effectiveVm0 *= (1.0 + vm0Boost)
		}
	}

	// ─── Combine Fast + Slow Insulin Action ─────────────────────────────
	effectiveX := X
	if d.FracSlow > 0 {
		effectiveX = (1.0-d.FracSlow)*X + d.FracSlow*Xs
	}

	// ─── GLUT4 Saturation (Kx) ──────────────────────────────────────────
	saturatedVmxX := effectiveVmx * effectiveX
	if d.Kx > 0 && effectiveX > 0 {
		saturatedVmxX = effectiveVmx * d.Kx * effectiveX / (effectiveX + d.Kx)
	}

	// ─── Disposal Rate with Exponential Floor ───────────────────────────
	disposalRate := effectiveVm0 + saturatedVmxX
	if saturatedVmxX < 0 {
		obligateBrain := 1.0
		basalInsulinDisposal := effectiveVm0 - obligateBrain
		if basalInsulinDisposal > 0 {
			drop := basalInsulinDisposal * (1.0 - math.Exp(saturatedVmxX/basalInsulinDisposal))
			disposalRate = effectiveVm0 - drop
		} else {
			disposalRate = effectiveVm0
		}
	}

	effectiveKm0 := d.Km0
	Uid := disposalRate * Gt / (effectiveKm0 + Gt)

	// ─── Exercise Contraction Uptake (AMPK) ─────────────────────────────
	if d.EnableExerciseContractionUptake && ctx.ActivityLevel > 0 {
		VmExercise := 2.5
		KmExercise := 200.0
		UidExercise := VmExercise * ctx.ActivityLevel * Gp / (KmExercise + Gp)
		Uid += UidExercise
	}

	// ─── TEF Disposal Boost ─────────────────────────────────────────────
	tefGut := state[StateTEFGut]
	tefActive := state[StateTEFActive]

	UidTEF := 0.0
	if d.TEFGain > 0 && d.TEFRef > 0 && (tefGut > 0.01 || tefActive > 0.01) {
		// TEF ODEs (promoted from forward Euler)
		tefKa := 0.012  // Activation half-life ~58 min
		tefKe := 0.004  // Completion half-life ~173 min
		derivs[StateTEFGut] = -tefKa * tefGut
		derivs[StateTEFActive] = tefKa*tefGut - tefKe*tefActive

		tefNorm := tefActive / d.TEFRef
		UidTEF = d.TEFGain * tefNorm * Gt / (effectiveKm0 + Gt)
		Uid += UidTEF
	}

	// ─── Glucose Toxicity ───────────────────────────────────────────────
	if d.EnableGlucoseToxicity && G > 180.0 {
		maxImpairment := 0.50
		excess := (G - 180.0) / 120.0
		if excess > 1.0 {
			excess = 1.0
		}
		Uid *= (1.0 - maxImpairment*excess)
	}

	// ─── Epinephrine Peripheral IR ──────────────────────────────────────
	if epiEffect > 0.01 {
		epiIR := 0.25 // Max 25% Uid reduction
		Uid *= (1.0 - epiIR*epiEffect)
	}

	// ─── NIMGU (Glucose Effectiveness) ──────────────────────────────────
	GpFasting := Gpb * VG
	UidNIMGU := 0.0
	if d.SG > 0 && Gp > GpFasting {
		UidNIMGU = d.SG * (Gp - GpFasting)
	}

	output.Uid = Uid
	output.Uii = d.Fcns
	output.UidNIMGU = UidNIMGU
	output.UidTEF = UidTEF

	return output, derivs
}
