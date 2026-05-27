package stubbington

import "math"

// =============================================================================
// Liver Subsystem: Hepatic Glucose Production & Uptake
// =============================================================================
//
// Phase 1 implementation: faithfully reproduces the current UvaPadova linear
// EGP equation with all existing modifiers (fast suppression, slow Xs
// suppression, FPIA boost, dynamic floor/ceiling, NHGU).
//
// Phase 2 will replace the linear equation with a dual-pathway model
// (glycogenolysis + gluconeogenesis) with a depletable glycogen state.
//
// The key structural change in Phase 1 is that FPIA (First-Phase Insulin
// Absence) now lives here rather than in the gut — it's a liver mechanism
// (unsuppressed hepatic glucose output), not a gut mechanism.
//
// References:
//   - Dalla Man C et al. 2014. "UVA/PADOVA T1D Simulator." JDST.
//   - Cherrington AD. 1999. "Banting Lecture: Control of glucose uptake
//     and release by the liver in vivo." Diabetes.
//   - Edgerton DS et al. 2006. "Insulin's direct effects on the liver
//     dominate the control of hepatic glucose production." J Clin Invest.

// LiverSubsystem holds parameters for hepatic glucose regulation.
type LiverSubsystem struct {
	// Linear EGP parameters (Dalla Man 2014) — Phase 2 will replace these
	Kp1 float64 // Extrapolated EGP at zero insulin (mg/kg/min)
	Kp2 float64 // Liver glucose effectiveness (1/min)
	Kp3 float64 // Insulin action on liver (mg/kg/min per pmol/L)
	Kp4 float64 // Portal insulin action on liver (mg/kg/min per pmol/L)

	// EGP floor/ceiling
	EGPMin float64 // Minimum EGP (mg/kg/min) — T1D liver never fully shuts down

	// Fast EGP suppression (Extension 18)
	EnableFastEGPSuppression bool

	// Slow Xs→EGP suppression (Extension 41b)
	EnableSlowXsEGPSuppression bool
	ISM                        float64 // Insulin sensitivity multiplier (for Xs scaling)

	// Hepatic autoregulation (Extension 34)
	EnableHepaticAutoregulation bool
	KAutoreg                    float64

	// FPIA (Extension 15) — now native to liver
	EnableFPIA bool

	// NHGU (Extension 40/40b) — currently disabled but structurally present
	EnableNHGU bool

	// Dynamic Kp1 modifiers
	EGPOffset       float64 // Additive EGP adjustment from slope tracking
	FastingEGPDecay float64 // Decay rate during prolonged fasts

	// Fasting plasma glucose for reference
	Gpb float64 // Fasting plasma glucose (mg/dL)
	Ipb float64 // Fasting plasma insulin (pmol/L)
	VG  float64 // Volume of distribution of glucose (dL/kg)

	// Portal glucose parameters (for autoregulation)
	KPortal float64 // Portal transit rate (1/min)

	// Glycogen repletion signal (Extension 40b persistence)
	GlycogenRepletionSignal float64
}

// ComputeDerivatives calculates liver subsystem outputs.
//
// Parameters:
//   - state: full ODE state vector
//   - ctx: shared step context
//   - ins: insulin subsystem output
//   - endocrine: endocrine subsystem output
//   - gutOutput: gut subsystem output (Ra, portal glucose)
//   - Gp, Gt: glucose pools (mg/kg)
//   - effectiveX, Xs: insulin action values from disposal
func (l *LiverSubsystem) ComputeDerivatives(state []float64, ctx *StepContext,
	ins InsulinOutput, endocrine EndocrineOutput,
	gutOutput GutOutput, Gp, Gt float64,
	effectiveX, Xs float64) (LiverOutput, [NumStates]float64) {

	var derivs [NumStates]float64
	var output LiverOutput

	I := ins.I
	Id := ins.Id
	Il := ins.Il
	G := Gp / l.VG

	// ─── Dynamic Kp1 ────────────────────────────────────────────────────
	dynamicKp1 := l.Kp1 + l.EGPOffset

	// Fasting EGP decay (glycogen depletion proxy — Phase 2 replaces with real glycogen)
	if l.FastingEGPDecay > 0 && ctx.TimeSinceMeal > 240.0 {
		decayFactor := math.Exp(-l.FastingEGPDecay * (ctx.TimeSinceMeal - 240.0) / 1000.0)
		decayFactor = math.Max(0.5, decayFactor)
		dynamicKp1 *= decayFactor
	}

	// Sympathetic drive EGP boost
	dynamicKp1 *= endocrine.SympEGPBoost

	// Hepatic autoregulation (rate-dependent portal glucose sensing)
	if l.EnableHepaticAutoregulation && l.KAutoreg > 0 {
		GPortal := state[StateGPortal]
		portalGlucoseRate := (gutOutput.Ra*ctx.BW - l.KPortal*GPortal) / ctx.BW / l.VG
		if portalGlucoseRate < -0.3 {
			dropRate := -portalGlucoseRate - 0.3
			autoregBoost := l.KAutoreg * dropRate / (dropRate + 1.0)
			dynamicKp1 *= (1.0 + autoregBoost)
		}
	}

	// ─── Fast EGP Suppression (Extension 18) ────────────────────────────
	fastEGPSuppression := 0.0
	if l.EnableFastEGPSuppression {
		fastEGPSuppression = 0.008 * (I - l.Ipb)
		if fastEGPSuppression < 0 {
			fastEGPSuppression = 0
		}
	}

	// ─── Slow Xs→EGP Suppression (Extension 41b) ────────────────────────
	slowXsEGPSuppression := 0.0
	if l.EnableSlowXsEGPSuppression && l.ISM > 0 {
		const xsThreshold = 20.0
		excessXs := Xs - xsThreshold
		if excessXs > 0 {
			xsGating := excessXs / (excessXs + 30.0)
			slowXsEGPSuppression = 0.15 * l.ISM * excessXs * xsGating
		}
	}

	// ─── Linear EGP (Phase 1 stub — Phase 2 replaces with dual pathway) ─
	EGP_raw := dynamicKp1 - l.Kp2*Gp - l.Kp3*Id - l.Kp4*Il - fastEGPSuppression - slowXsEGPSuppression

	// Add glucagon-driven component
	EGP := EGP_raw + endocrine.SRGlucagon

	// Physiological EGP ceiling (Rizza 1979, Cryer 2003)
	const maxPhysiologicalEGP = 5.0
	if EGP > maxPhysiologicalEGP {
		EGP = maxPhysiologicalEGP
	}

	// ─── Dynamic EGP Floor ──────────────────────────────────────────────
	insulinRatio := I / l.Ipb
	if l.Ipb <= 0 {
		insulinRatio = 1.0
	}
	dynamicEGPMin := l.EGPMin
	if insulinRatio > 1.0 {
		floorReduction := 0.8 * (insulinRatio - 1.0) / ((insulinRatio - 1.0) + 1.0)
		dynamicEGPMin = l.EGPMin * (1.0 - floorReduction)
		if dynamicEGPMin < 0.2 {
			dynamicEGPMin = 0.2
		}
	}

	// Incretin-mediated meal-state floor reduction
	Ra := gutOutput.Ra
	if Ra > 0.5 {
		mealEGPReduction := 0.20 * Ra / (Ra + 2.0)
		dynamicEGPMin *= (1.0 - mealEGPReduction)
	}

	if EGP < dynamicEGPMin {
		EGP = dynamicEGPMin
	}

	// Epinephrine EGP boost (applied AFTER floor)
	if endocrine.EpiEffect > 0.01 {
		epiEGP := 1.5 // KEpiEGP
		EGP += epiEGP * endocrine.EpiEffect
	}

	output.EGP = EGP

	// ─── FPIA: First-Phase Insulin Absence (Stubbington Extension) ──────
	// In T1D, no first-phase insulin → liver continues producing glucose
	// during the early postprandial window. Now lives in liver (not gut).
	output.FPIABoost = 0.0
	if l.EnableFPIA && Ra > 0.5 {
		// BG gating: reduces FPIA at high BG, amplifies at low BG
		bgGating := 1.0
		if G < 100.0 {
			bgGating = 1.0 + 0.5*(100.0-G)/30.0
			if bgGating > 1.5 {
				bgGating = 1.5
			}
		} else if G > 130.0 {
			bgGating = 1.0 - (G-130.0)/70.0
			if bgGating < 0.0 {
				bgGating = 0.0
			}
		}

		if bgGating > 0 {
			liverResponse := 0.25 * Ra / (Ra + 3.0)
			clampedX := math.Max(0.0, effectiveX)
			insulinSuppression := 50.0 / (clampedX + 50.0)
			output.FPIABoost = liverResponse * insulinSuppression * bgGating
		}
	}

	// ─── Renal Glucose Excretion ────────────────────────────────────────
	output.RenalExcretion = 0.0
	if G > 180.0 {
		output.RenalExcretion = 0.02 * (G - 180.0)
		if output.RenalExcretion > 6.0 {
			output.RenalExcretion = 6.0
		}
	}

	// Legacy renal (Dalla Man formula)
	output.E = 0.0
	if G > 160.0 {
		output.E = 0.003 * (G - 160.0) * l.VG
	}

	// ─── NHGU (currently disabled in production, structurally present) ──
	output.NHGUDisposal = 0.0

	// Glycogen state derivative (stub for Phase 2 — zero for now)
	derivs[StateGlycogen] = 0.0

	return output, derivs
}
