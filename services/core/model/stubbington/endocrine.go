package stubbington

import "math"

// =============================================================================
// Endocrine Subsystem: Counter-Regulatory Hormones
// =============================================================================
//
// Consolidates glucagon, epinephrine, and sympathetic drive dynamics.
// These hormones drive the liver subsystem (EGP modulation) and modulate
// peripheral disposal (insulin resistance).
//
// In the UvaPadova model, these were separate extensions (Exts 3, 35, 28)
// bolted onto the monolithic Equations(). In the Stubbington model, they
// are native endocrine pathways that output to liver and disposal subsystems.
//
// References:
//   - Cryer PE. 2002. "Hypoglycaemia: the limiting factor in the management
//     of IDDM." Diabetologia.
//   - Rizza RA et al. 1980. "Adrenergic mechanisms for the effects of
//     epinephrine on glucose production and clearance in man." J Clin Invest.
//   - Sacca L et al. 1982. "Role of epinephrine in glucose homeostasis." Diabetes.

// CortisolDKAInsulinRatioThreshold gates DKA starvation cortisol buildup to true
// severe insulin deficiency (I < 0.40 * Ipb), preventing routine euglycemic OP5
// AutoBasal reductions (0.40 <= I/Ipb < 1.0) from injecting phantom cortisol EGP.
const CortisolDKAInsulinRatioThreshold = 0.40

// EndocrineSubsystem holds parameters for counter-regulatory hormone dynamics.
type EndocrineSubsystem struct {
	// Glucagon
	Kg1                 float64 // Static glucagon sensitivity (proportional to depth below threshold)
	Kg2                 float64 // Rate glucagon sensitivity (proportional to BG drop rate)
	Kg3                 float64 // Glucagon clearance rate (1/min), t½ ≈ 7 min
	Kg4                 float64 // T1D paradoxical alpha cell meal response
	BGThresholdGlucagon float64 // BG threshold for glucagon secretion (mg/dL)

	// EnableGlucagonResponse gates the alpha-cell glucagon response (default
	// true — T1D profile with blunted-but-present response). Mirrors
	// StubbingtonModel.EnableGlucagonResponse; wired in wireSubsystems so the
	// flag is honored consistently across the endocrine and liver subsystems.
	EnableGlucagonResponse bool

	// Epinephrine
	BGThresholdEpi float64 // BG threshold for static epinephrine secretion (mg/dL)
	KEpi1          float64 // Static epinephrine sensitivity
	KEpi2          float64 // Rate epinephrine sensitivity
	KEpiDecay      float64 // Effect compartment decay rate (1/min)
	KEpiEGP        float64 // Max EGP boost from epinephrine (mg/kg/min)
	EpiIR          float64 // Max peripheral insulin resistance fraction

	// Sympathetic Drive (medication PK)
	EnableSympathetic bool
	SympKa            float64 // Oral absorption rate (1/min)
	SympKe            float64 // Elimination rate (1/min)
	SympGain          float64 // EGP boost at peak tone (fraction)
	SympWithdrawGain  float64 // Evening withdrawal suppression gain on StateSympTolerance (fraction)
	SympTolTau        float64 // Desensitization/tolerance time constant (min, default 240)
	SympDoseRef       float64 // Reference dose for normalization (mg)
	
	// Cortisol (DKA Starvation Response)
	CortisolTauUp   float64 // Time constant for cortisol buildup (min)
	CortisolTauDown float64 // Time constant for cortisol clearance (min)
	CortisolGain    float64 // Max EGP multiplier from cortisol

	// SympGutIR, SympGutXR, and SympXRTimer were removed from here
	// and promoted to proper ODE states (StateSympGutIR, etc.) to 
	// prevent RK4 numerical integration state mutation violations.
}

func (e *EndocrineSubsystem) computeSympToneAndBoost(state []float64) (tone, boost float64) {
	if !e.EnableSympathetic || (e.SympGain <= 0 && e.SympWithdrawGain <= 0) || e.SympDoseRef <= 0 {
		return 0.0, 1.0
	}
	sympPlasma := state[StateSympPlasma]
	tone = sympPlasma / (e.SympDoseRef * 0.5)
	if tone < 0 {
		tone = 0
	} else if tone > 1.5 {
		tone = 1.5
	}
	tol := state[StateSympTolerance]
	if tol < 0 {
		tol = 0
	}
	boost = 1.0 + e.SympGain*tone - e.SympWithdrawGain*tol
	if boost < 0.35 {
		boost = 0.35
	} else if boost > 2.00 {
		boost = 2.00
	}
	return tone, boost
}

// GetCurrentOutputs reads the current endocrine effector states directly from
// the state vector without mutating any struct fields.
func (e *EndocrineSubsystem) GetCurrentOutputs(state []float64) EndocrineOutput {
	const maxPhysiologicalEGP = 5.0
	srGlucagon := state[StateSRGlucagon]
	if srGlucagon > maxPhysiologicalEGP {
		srGlucagon = maxPhysiologicalEGP
	}

	sympTone, sympEGPBoost := e.computeSympToneAndBoost(state)

	return EndocrineOutput{
		SRGlucagon:       srGlucagon,
		EpiEffect:        state[StateEpiEffect],
		SympTone:         sympTone,
		SympEGPBoost:     sympEGPBoost,
		CortisolEGPBoost: 1.0 + e.CortisolGain*state[StateCortisol],
	}
}

// ComputeDerivatives calculates counter-regulatory hormone derivatives.
//
// Parameters:
//   - state: full ODE state vector
//   - currentBG: current plasma glucose (mg/dL)
//   - bgRateMgDlMin: instantaneous plasma glucose rate dG/dt (mg/dL/min)
//   - insulinConc: plasma insulin concentration (pmol/L)
//   - ipb: basal plasma insulin (pmol/L)
//   - qgut: gut carb contents for meal glucagon (mg)
//   - activityLevel: normalized exercise intensity [0.0–1.0]
func (e *EndocrineSubsystem) ComputeDerivatives(state []float64,
	currentBG, bgRateMgDlMin, insulinConc, ipb, qgut, activityLevel float64) (EndocrineOutput, [NumStates]float64) {

	var derivs [NumStates]float64
	var output EndocrineOutput

	SRGlucagon := state[StateSRGlucagon]
	EpiEffect := state[StateEpiEffect]

	insulinRatio := insulinConc / ipb
	if ipb <= 0 {
		insulinRatio = 1.0
	}

	// ─── Glucagon Dynamics ──────────────────────────────────────────────

	// EnableGlucagonResponse gate (default true): when disabled, all glucagon
	// SECRETION stimuli are silenced (the SR_glucagon state simply decays at
	// Kg3). The epinephrine defense below is intentionally NOT gated — in T1D
	// it is the primary counter-regulatory defense (Cryer 2002) and this flag
	// governs the alpha-cell response, not the adrenal one.
	glucagonEnabled := e.EnableGlucagonResponse

	// Static component: proportional to depth below threshold
	staticGlucagon := 0.0
	if glucagonEnabled && currentBG < e.BGThresholdGlucagon {
		staticGlucagon = e.Kg1 * (e.BGThresholdGlucagon - currentBG)
	}

	// Rate component: proportional to instantaneous plasma BG drop rate (only below 85 mg/dL)
	bgRate := bgRateMgDlMin
	rateGlucagon := 0.0
	if glucagonEnabled && currentBG < 85.0 && bgRate < -0.5 { // Dead zone prevents noise and normo/hyperglycemic drops
		rateGlucagon = e.Kg2 * (-bgRate - 0.5)
	}

	// Insulin-Mediated Glucagon Suppression (Cryer 2002, 2012)
	// In T1D, elevated peripheral insulin directly suppresses alpha cells.
	// We raise the half-saturation from 0.5 to 5.0. This ensures alpha cells are
	// heavily suppressed during a massive meal bolus peak, but can recover
	// enough to fire a life-saving glucagon spike during a late-stage crash.
	glucagonSuppression := 1.0
	if insulinRatio > 1.0 {
		glucagonSuppression = 1.0 - 0.95*(insulinRatio-1.0)/((insulinRatio-1.0)+5.0)
	}
	staticGlucagon *= glucagonSuppression
	rateGlucagon *= glucagonSuppression

	// T1D Paradoxical Alpha Cell Response (Cryer 2012)
	// Beta cells dead → alpha cells lack paracrine inhibition → glucagon stays
	// elevated during meals. NOT suppressed by insulin (nutrient-driven).
	mealGlucagon := 0.0
	if glucagonEnabled && qgut > 100.0 && e.Kg4 > 0 {
		mealGlucagon = e.Kg4 * qgut / (qgut + 5000.0)
	}

	derivs[StateSRGlucagon] = staticGlucagon + rateGlucagon + mealGlucagon - e.Kg3*SRGlucagon
	output.SRGlucagon = SRGlucagon // Current value (not derivative)

	// ─── Epinephrine Dynamics ───────────────────────────────────────────

	// Static + rate stimulus (separate T1D sympathoadrenal threshold ~68 mg/dL)
	epiThresh := e.BGThresholdEpi
	if epiThresh <= 0 {
		epiThresh = 68.0
	}
	staticEpi := 0.0
	if currentBG < epiThresh {
		staticEpi = e.KEpi1 * (epiThresh - currentBG)
	}
	rateEpi := 0.0
	bgRateEpi := bgRateMgDlMin
	if currentBG < 85.0 && bgRateEpi < -0.5 {
		rateEpi = e.KEpi2 * (-bgRateEpi - 0.5)
	}

	// Epinephrine is blunted by exogenous hyperinsulinemia (Rizza 1980 / Sacca 1982)
	epiSuppression := 1.0
	if insulinRatio > 1.0 {
		epiSuppression = 1.0 - 0.70*(insulinRatio-1.0)/((insulinRatio-1.0)+2.0)
	}
	staticEpi *= epiSuppression
	rateEpi *= epiSuppression

	// ─── Anaerobic Exercise (Epinephrine Spike) ─────────────────────────
	// High intensity exercise (> 80% max) triggers a massive release of
	// epinephrine. We use a steep curve to simulate the anaerobic threshold.
	anaerobicEpi := 0.0
	if activityLevel > 0.8 {
		// Scales rapidly from 0 at 0.8 to a massive spike at 1.0
		anaerobicThresholdExceeded := (activityLevel - 0.8) / 0.2
		// We use KEpi1 as a base scaling factor, but this could be a new parameter.
		// A 5.0 multiplier creates a very fast fill rate for the Epi compartment.
		anaerobicEpi = 5.0 * e.KEpi1 * anaerobicThresholdExceeded 
	}

	epiHeadroom := 1.0 - EpiEffect
	if epiHeadroom < 0 {
		epiHeadroom = 0
	}
	derivs[StateEpiEffect] = (staticEpi+rateEpi+anaerobicEpi)*epiHeadroom - e.KEpiDecay*EpiEffect
	output.EpiEffect = EpiEffect

	// ─── Sympathetic Drive PK ───────────────────────────────────────────
	output.SympTone = 0.0
	output.SympEGPBoost = 1.0

	sympPlasma := state[StateSympPlasma]

	if e.EnableSympathetic && (e.SympGain > 0 || e.SympWithdrawGain > 0) {
		// Pull states directly from ODE array (RK4 compatible)
		sympXRTimer := state[StateSympXRTimer]
		sympGutXR := state[StateSympGutXR]
		sympGutIR := state[StateSympGutIR]

		// XR delayed-release timer
		xrAbsorption := 0.0
		dSympXRTimer := 0.0
		dSympGutXR := 0.0
		if sympXRTimer > 0 {
			dSympXRTimer = -1.0 // dt=1 per minute
		} else if sympGutXR > 0.001 {
			xrAbsorption = e.SympKa * sympGutXR
			dSympGutXR = -xrAbsorption
		}

		// IR gut absorption
		irAbsorption := 0.0
		dSympGutIR := 0.0
		if sympGutIR > 0.001 {
			irAbsorption = e.SympKa * sympGutIR
			dSympGutIR = -irAbsorption
		}

		// Plasma kinetics: proper ODE
		elimination := e.SympKe * sympPlasma
		derivs[StateSympPlasma] = irAbsorption + xrAbsorption - elimination

		// Write the new state derivatives (preserves RK4 immutability)
		derivs[StateSympXRTimer] = dSympXRTimer
		derivs[StateSympGutXR] = dSympGutXR
		derivs[StateSympGutIR] = dSympGutIR

		// Slow receptor desensitization / withdrawal tolerance ODE
		sympTone, sympBoost := e.computeSympToneAndBoost(state)
		tauTol := e.SympTolTau
		if tauTol <= 0 {
			tauTol = 240.0
		}
		derivs[StateSympTolerance] = (sympTone - state[StateSympTolerance]) / tauTol
		output.SympTone = sympTone
		output.SympEGPBoost = sympBoost
	}

	// ─── Cortisol Dynamics (DKA Starvation Response) ────────────────────
	// Driven by prolonged insulin deficiency (I < Ipb), which signals intracellular
	// starvation. Cortisol drives EGP up to match renal excretion during DKA.
	cortisol := state[StateCortisol]
	dCortisol := 0.0
	
	if insulinRatio < CortisolDKAInsulinRatioThreshold {
		// Severe insulin deficiency (DKA starvation): build up cortisol
		deficiency := (CortisolDKAInsulinRatioThreshold - insulinRatio) / CortisolDKAInsulinRatioThreshold
		dCortisol = (deficiency - cortisol) / e.CortisolTauUp
	} else {
		// Insulin sufficient for routine basal/AutoSuspend modulation: clear cortisol
		dCortisol = -cortisol / e.CortisolTauDown
	}
	derivs[StateCortisol] = dCortisol
	
	// Output the EGP boost. If cortisol is 0, multiplier is 1.0.
	output.CortisolEGPBoost = 1.0 + e.CortisolGain*cortisol

	// Clamp glucagon-driven EGP to physiological ceiling
	const maxPhysiologicalEGP = 5.0
	if output.SRGlucagon > maxPhysiologicalEGP {
		output.SRGlucagon = maxPhysiologicalEGP
	}

	_ = math.Max // ensure import used
	return output, derivs
}
