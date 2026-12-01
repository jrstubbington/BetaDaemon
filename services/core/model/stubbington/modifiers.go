package stubbington

import "math"

// =============================================================================
// Shared Physiological Modifiers
// =============================================================================
//
// These are cross-cutting physiological effects (circadian rhythms, exercise)
// that multiple organ subsystems need. Each function computes a dimensionless
// multiplier that the calling subsystem applies to its own rate constants.
//
// Design: The user requested a shared utility package with application in each
// organ file. These functions are pure (no state mutation) and documented with
// their literature sources, so each organ file can call them without coupling.

// CircadianGastricFactor returns a multiplier for gastric emptying rate based
// on the circadian rhythm of GI motility.
//
// Gastric emptying slows 40-60% during sleep due to reduced contraction
// frequency/amplitude and parasympathetic dominance. The cosine function
// gives a smooth transition: full speed at ~3 PM, 50% reduction at 3 AM nadir.
//
// References:
//   - Goo et al. 1987: Gastric emptying significantly slower at night
//   - Rao et al. 2004: Circadian variation in gastric motility indices
//
// Parameters:
//   - wallClockHour: current hour (0.0–24.0)
//   - amplitude: maximum fractional reduction (0.50 = 50% reduction at nadir)
//   - nadirHour: hour of minimum motility (default 3.0 = 3 AM)
//
// Returns: multiplier in [1-amplitude, 1.0]
func CircadianGastricFactor(wallClockHour, amplitude, nadirHour float64) float64 {
	if wallClockHour < 0 || amplitude <= 0 {
		return 1.0
	}
	hourDiff := wallClockHour - nadirHour
	// When hourDiff = 0 (nadir), math.Cos(0) = 1.0. We want the multiplier to be (1.0 - amplitude).
	// When hourDiff = 12 (peak), math.Cos(Pi) = -1.0. We want the multiplier to be 1.0.
	// So: 1.0 - amplitude * (1.0 + math.Cos(2.0*math.Pi*hourDiff/24.0)) / 2.0
	return 1.0 - amplitude*(1.0+math.Cos(2.0*math.Pi*hourDiff/24.0))/2.0
}

// CircadianInsulinSensFactor returns a multiplier for peripheral insulin
// sensitivity (Vmx) based on the diurnal cortisol/GH rhythm.
//
// Insulin sensitivity follows a diurnal rhythm: peaks in the morning when
// cortisol-driven GLUT4 translocation priming is highest, nadirs in evening.
//
// References:
//   - Saad et al. 2012: Insulin sensitivity 20-30% higher in AM
//   - Porcellati et al. 2013: SC insulin absorption varies with skin blood flow
//
// Parameters:
//   - wallClockHour: current hour (0.0–24.0)
//   - peakHour: hour of peak sensitivity (default 10.0 = 10 AM)
//   - amplitude: ±modulation fraction (0.15 = ±15%)
//
// Returns: multiplier in [1-amplitude, 1+amplitude]
func CircadianInsulinSensFactor(wallClockHour, peakHour, amplitude float64) float64 {
	if wallClockHour < 0 || amplitude <= 0 {
		return 1.0
	}
	hourDiff := wallClockHour - peakHour
	return 1.0 + amplitude*math.Cos(2.0*math.Pi*hourDiff/24.0)
}

// FastingReceptorUpregulationFactor returns a multiplier for insulin sensitivity
// based on the duration since the last meal.
//
// Prolonged fasting (e.g., overnight) drops basal insulin levels, which causes
// insulin receptors to upregulate (return to cell surface from internal pools).
// This makes the tissue more sensitive to the next bolus of insulin.
// We model this as a smooth ramp starting at 4 hours post-meal, capping at 12 hours.
//
// Parameters:
//   - timeSinceMealMin: minutes since the last meal
//
// Returns: multiplier in [1.0, 1.25]
func FastingReceptorUpregulationFactor(timeSinceMealMin float64) float64 {
	const startUpregulationMin = 240.0 // 4 hours
	const maxUpregulationMin = 720.0   // 12 hours
	const maxBoost = 0.25              // +25% max sensitivity

	if timeSinceMealMin <= startUpregulationMin {
		return 1.0
	}
	
	if timeSinceMealMin >= maxUpregulationMin {
		return 1.0 + maxBoost
	}
	
	// Linear interpolation
	fraction := (timeSinceMealMin - startUpregulationMin) / (maxUpregulationMin - startUpregulationMin)
	return 1.0 + (maxBoost * fraction)
}


// ExerciseSCBloodFlowFactor returns a multiplier for subcutaneous insulin
// transit rate based on exercise-induced blood flow increase.
//
// Muscle contraction increases SC blood flow via sympathetic vasodilation,
// accelerating insulin absorption from the depot. At maximal exercise,
// SC transit rate approximately doubles.
//
// References:
//   - Koivisto 1980: Exercise accelerates insulin absorption by 50-100%
//   - Ferrannini et al. 1982: SC blood flow correlates with absorption rate
//
// Parameters:
//   - activityLevel: normalized exercise intensity [0.0–1.0]
//
// Returns: multiplier in [1.0, 2.0]
func ExerciseSCBloodFlowFactor(activityLevel float64) float64 {
	if activityLevel <= 0 {
		return 1.0
	}
	return 1.0 + 1.0*activityLevel // Up to 2× at max exercise
}

// ExerciseP2UBoostFactor returns a multiplier for insulin action rate (P2U)
// based on exercise-induced AMPK activation.
//
// Muscle contraction activates AMPK → AS160/TBC1D4 phosphorylation, priming
// GLUT4 vesicles for faster translocation on insulin binding. Effect persists
// 2-24 hours post-exercise.
//
// References:
//   - Richter & Hargreaves 2013: Exercise and insulin sensitivity
//   - Wojtaszewski et al. 2000: AMPK activation primes GLUT4
//
// Parameters:
//   - activityLevel: normalized exercise intensity [0.0–1.0]
//
// Returns: multiplier in [1.0, 1.4]
func ExerciseP2UBoostFactor(activityLevel float64) float64 {
	if activityLevel <= 0 {
		return 1.0
	}
	return 1.0 + 0.4*activityLevel
}

// GIToKabsMultiplier converts a glycemic index value (0–100+) to an
// intestinal absorption speed multiplier using piecewise linear interpolation
// across 5 literature-backed tiers.
//
// References:
//   - Foster-Powell et al. 2002: International table of GI values
//   - Atkinson et al. 2008: International tables of GI and GL values
//
// GI Tiers:
//
//	⚡ Rapid    (GI 85+):  2.20× — glucose tabs, juice, white bread
//	🔥 Fast     (GI 65-84): 1.50× — white rice, potato, cornflakes
//	⚖️  Medium   (GI 45-64): 1.00× — pasta, oatmeal, banana (baseline)
//	🐢 Slow     (GI 30-44): 0.65× — legumes, lentils, most fruits
//	🪨 Very Slow (GI <30):  0.35× — nuts, seeds, non-starchy veg
func GIToKabsMultiplier(gi float64) float64 {
	type anchor struct {
		gi    float64
		speed float64
	}
	anchors := []anchor{
		{15, 0.20}, // Very Slow floor
		{30, 0.25}, // Very Slow ceiling
		{45, 0.55}, // Slow
		{55, 1.00}, // Medium (baseline)
		{65, 1.60}, // Fast
		{85, 2.50}, // Rapid
		{100, 3.50}, // Extreme (pure glucose solution)
	}

	if gi <= anchors[0].gi {
		return anchors[0].speed
	}
	for i := 1; i < len(anchors); i++ {
		if gi <= anchors[i].gi {
			frac := (gi - anchors[i-1].gi) / (anchors[i].gi - anchors[i-1].gi)
			return anchors[i-1].speed + frac*(anchors[i].speed-anchors[i-1].speed)
		}
	}
	return anchors[len(anchors)-1].speed
}

// GIToGastricBoost returns a gastric emptying multiplier for GI-dependent
// osmoreceptor feedback. High-GI liquids accelerate pyloric relaxation;
// low-GI foods form viscous chyme that slows gastric transit.
//
// References:
//   - Hunt & MacDonald 1968: Osmolality effects on gastric emptying
//   - Horowitz et al. 1993: Glucose load effects on emptying
func GIToGastricBoost(gi float64) float64 {
	if gi >= 75 {
		return 1.0 + 1.0*(gi-75.0)/25.0 // 1.0× at GI=75, 2.0× at GI=100
	}
	return 1.0 - 0.50*(75.0-gi)/75.0 // 1.0× at GI=75, 0.50× at GI=0
}

// smoothChargeDecayRate returns the derivative of a fast-charge /
// slow-relaxation tracker state driven toward a non-negative input, with a
// CONTINUOUS threshold transition (ODE audit, Bucket 2, Item 5):
//
//	d(state)/dt = kCharge * (input - state)       if state <= input (fast charge; == → 0)
//	            = -(state - input) / tauDecay     if state >  input (slow relaxation toward input)
//
// The legacy formulation (`if input > state {kCharge*(input-state)} else
// {-state/tauDecay}`) switched to pure decay exactly at equality, so the
// derivative was DISCONTINUOUS at the equilibrium state == input (left limit
// 0, right limit -input/tauDecay) and RK4 chattered around the threshold.
// Here both branches evaluate to exactly 0 at state == input: the fixed
// point is stationary under constant input and the left/right derivative
// limits agree. The relaxation branch preserves the legacy -state/tauDecay
// decay whenever input == 0 (e.g. fasting Ra excess, resting ActivityLevel)
// and shares the legacy attractor (state == input) otherwise. The slope is
// bounded by max(kCharge, 1/tauDecay), so the form is RK4-stable for the
// solver's step sizes (dt <= 5 min: |lambda*dt| <= 2.5 < 2.78 stability
// limit).
//
// Used by StateSigma (liver.go: kCharge=0.5/min, tauDecay=120 min) and
// StateAMPK (disposal.go: kCharge=0.5/min, tauDecay=360 min).
func smoothChargeDecayRate(state, input, kCharge, tauDecay float64) float64 {
	if state <= input {
		return kCharge * (input - state) // charge toward the input (== is stationary)
	}
	return -(state - input) / tauDecay // relax back toward the input
}
