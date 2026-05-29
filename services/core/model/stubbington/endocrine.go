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

// EndocrineSubsystem holds parameters for counter-regulatory hormone dynamics.
type EndocrineSubsystem struct {
	// Glucagon
	Kg1                 float64 // Static glucagon sensitivity (proportional to depth below threshold)
	Kg2                 float64 // Rate glucagon sensitivity (proportional to BG drop rate)
	Kg3                 float64 // Glucagon clearance rate (1/min), t½ ≈ 7 min
	Kg4                 float64 // T1D paradoxical alpha cell meal response
	BGThresholdGlucagon float64 // BG threshold for glucagon secretion (mg/dL)

	// Epinephrine
	KEpi1     float64 // Static epinephrine sensitivity
	KEpi2     float64 // Rate epinephrine sensitivity
	KEpiDecay float64 // Effect compartment decay rate (1/min)
	KEpiEGP   float64 // Max EGP boost from epinephrine (mg/kg/min)
	EpiIR     float64 // Max peripheral insulin resistance fraction

	// Sympathetic Drive (medication PK)
	EnableSympathetic bool
	SympKa            float64 // Oral absorption rate (1/min)
	SympKe            float64 // Elimination rate (1/min)
	SympGain          float64 // EGP boost at peak tone (fraction)
	SympDoseRef       float64 // Reference dose for normalization (mg)

	// Sympathetic gut state (side-channel, managed by model)
	SympGutIR   float64 // IR gut compartment (mg)
	SympGutXR   float64 // XR gut compartment (mg)
	SympXRTimer float64 // XR bead release countdown (minutes)
}

// ComputeDerivatives calculates counter-regulatory hormone derivatives.
//
// Parameters:
//   - state: full ODE state vector
//   - currentBG: current plasma glucose (mg/dL)
//   - prevBG: previous step's BG for rate calculation
//   - insulinConc: plasma insulin concentration (pmol/L)
//   - ipb: basal plasma insulin (pmol/L)
//   - qgut: gut carb contents for meal glucagon (mg)
//   - activityLevel: normalized exercise intensity [0.0–1.0]
func (e *EndocrineSubsystem) ComputeDerivatives(state []float64,
	currentBG, prevBG, insulinConc, ipb, qgut, activityLevel float64) (EndocrineOutput, [NumStates]float64) {

	var derivs [NumStates]float64
	var output EndocrineOutput

	SRGlucagon := state[StateSRGlucagon]
	EpiEffect := state[StateEpiEffect]

	insulinRatio := insulinConc / ipb
	if ipb <= 0 {
		insulinRatio = 1.0
	}

	// ─── Glucagon Dynamics ──────────────────────────────────────────────

	// Static component: proportional to depth below threshold
	staticGlucagon := 0.0
	if currentBG < e.BGThresholdGlucagon {
		staticGlucagon = e.Kg1 * (e.BGThresholdGlucagon - currentBG)
	}

	// Rate component: proportional to BG drop rate (actual BG change, not flux proxy)
	bgRate := 0.0
	if prevBG > 0 {
		bgRate = currentBG - prevBG // mg/dL per minute
	}
	rateGlucagon := 0.0
	if bgRate < -0.5 { // Dead zone prevents noise
		rateGlucagon = e.Kg2 * (-bgRate - 0.5)
	}

	// Insulin-Mediated Glucagon Suppression (Cryer 2002, 2012)
	// In T1D, elevated peripheral insulin directly suppresses alpha cells.
	// Max suppression 95% at high insulin — near-total alpha cell shutdown.
	glucagonSuppression := 1.0
	if insulinRatio > 1.0 {
		glucagonSuppression = 1.0 - 0.95*(insulinRatio-1.0)/((insulinRatio-1.0)+0.5)
	}
	staticGlucagon *= glucagonSuppression
	rateGlucagon *= glucagonSuppression

	// T1D Paradoxical Alpha Cell Response (Cryer 2012)
	// Beta cells dead → alpha cells lack paracrine inhibition → glucagon stays
	// elevated during meals. NOT suppressed by insulin (nutrient-driven).
	mealGlucagon := 0.0
	if qgut > 100.0 && e.Kg4 > 0 {
		mealGlucagon = e.Kg4 * qgut / (qgut + 5000.0)
	}

	derivs[StateSRGlucagon] = staticGlucagon + rateGlucagon + mealGlucagon - e.Kg3*SRGlucagon
	output.SRGlucagon = SRGlucagon // Current value (not derivative)

	// ─── Epinephrine Dynamics ───────────────────────────────────────────

	// Static + rate stimulus (same threshold as glucagon for co-activation)
	staticEpi := 0.0
	if currentBG < e.BGThresholdGlucagon {
		staticEpi = e.KEpi1 * (e.BGThresholdGlucagon - currentBG)
	}
	rateEpi := 0.0
	bgRateEpi := 0.0
	if prevBG > 0 {
		bgRateEpi = currentBG - prevBG
	}
	if bgRateEpi < -0.5 {
		rateEpi = e.KEpi2 * (-bgRateEpi - 0.5)
	}

	// Epinephrine is less insulin-suppressed than glucagon (adrenal vs alpha cell)
	epiSuppression := 1.0
	if insulinRatio > 1.0 {
		epiSuppression = 1.0 - 0.50*(insulinRatio-1.0)/((insulinRatio-1.0)+1.0)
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

	derivs[StateEpiEffect] = staticEpi + rateEpi + anaerobicEpi - e.KEpiDecay*EpiEffect
	output.EpiEffect = EpiEffect

	// ─── Sympathetic Drive PK ───────────────────────────────────────────
	output.SympEGPBoost = 1.0

	sympPlasma := state[StateSympPlasma]

	if e.EnableSympathetic && e.SympGain > 0 {
		// XR delayed-release timer
		xrAbsorption := 0.0
		if e.SympXRTimer > 0 {
			e.SympXRTimer -= 1.0 // dt=1 per minute
			if e.SympXRTimer < 0 {
				e.SympXRTimer = 0
			}
		} else if e.SympGutXR > 0.001 {
			xrAbsorption = e.SympKa * e.SympGutXR
			e.SympGutXR -= xrAbsorption
			if e.SympGutXR < 0 {
				e.SympGutXR = 0
			}
		}

		// IR gut absorption
		irAbsorption := 0.0
		if e.SympGutIR > 0.001 {
			irAbsorption = e.SympKa * e.SympGutIR
			e.SympGutIR -= irAbsorption
			if e.SympGutIR < 0 {
				e.SympGutIR = 0
			}
		}

		// Plasma kinetics: promoted to proper ODE
		elimination := e.SympKe * sympPlasma
		derivs[StateSympPlasma] = irAbsorption + xrAbsorption - elimination

		// Convert to EGP boost
		sympatheticTone := sympPlasma / (e.SympDoseRef * 0.5)
		if sympatheticTone > 1.5 {
			sympatheticTone = 1.5
		}
		output.SympEGPBoost = 1.0 + e.SympGain*sympatheticTone
	}

	// Clamp glucagon-driven EGP to physiological ceiling
	const maxPhysiologicalEGP = 5.0
	if output.SRGlucagon > maxPhysiologicalEGP {
		output.SRGlucagon = maxPhysiologicalEGP
	}

	_ = math.Max // ensure import used
	return output, derivs
}
