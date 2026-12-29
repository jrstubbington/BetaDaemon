package stubbington

import (
	"math"
	"sort"
)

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
// on the circadian rhythm of GI motility using a daytime plateau with smooth
// nocturnal slowing (M2b_20_22):
//   - Flat 1.00× daytime plateau across [mornEndHour, eveStartHour] (08:00–20:00)
//   - C¹ smoothstep ramp down across [eveStartHour, eveEndHour] (20:00–22:00)
//   - Flat (1 - amplitude) nocturnal trough across [eveEndHour, mornStartHour]
//     wrapping continuously across midnight (22:00–03:30 at 0.65×)
//   - C¹ smoothstep recovery across [mornStartHour, mornEndHour] (03:30–08:00)
//
// References:
//   - Goo et al. 1987: Gastric emptying significantly slower at night
//   - Rao et al. 2004: Circadian variation in gastric motility indices
//
// Returns: multiplier in [1-amplitude, 1.0] (1.0 when wallClockHour < 0 or amplitude <= 0).
func CircadianGastricFactor(wallClockHour, amplitude, eveStartHour, eveEndHour, mornStartHour, mornEndHour float64) float64 {
	if wallClockHour < 0 || amplitude <= 0 {
		return 1.0
	}
	if amplitude > 1.0 {
		amplitude = 1.0
	}
	h := math.Mod(wallClockHour, 24.0)
	if h < 0 {
		h += 24.0
	}
	switch {
	case h >= eveStartHour && h < eveEndHour && eveEndHour > eveStartHour:
		return 1.0 - amplitude*smoothstep01((h-eveStartHour)/(eveEndHour-eveStartHour))
	case h >= eveEndHour || h < mornStartHour:
		return 1.0 - amplitude
	case h >= mornStartHour && h < mornEndHour && mornEndHour > mornStartHour:
		return (1.0 - amplitude) + amplitude*smoothstep01((h-mornStartHour)/(mornEndHour-mornStartHour))
	default:
		return 1.0
	}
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
// intestinal carb hydrolysis/absorption speed multiplier (Kabs only) using
// piecewise linear interpolation across 7 literature-backed anchors.
// Gastric emptying and antral grinding are independent of GI.
//
// References:
//   - Foster-Powell et al. 2002: International table of GI values
//   - Atkinson et al. 2008: International tables of GI and GL values
//
// Anchors:
//
//	GI <= 15:  0.20× (Very Slow floor — nuts, seeds, non-starchy veg)
//	GI = 30:   0.25× (Very Slow ceiling)
//	GI = 45:   0.55× (Slow — legumes, lentils, most fruits)
//	GI = 55:   1.00× (Medium baseline — pasta, oatmeal, banana)
//	GI = 65:   1.60× (Fast — white rice, potato, cornflakes)
//	GI = 85:   2.50× (Rapid — white bread, juice, glucose tabs)
//	GI >= 100: 3.50× (Extreme — pure glucose solution)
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

// =============================================================================
// Dawn Phenomenon, Feet-on-the-Floor (FOTF), and Caffeine PK/PD Forcing
// =============================================================================
//
// Zero-state analytical forcing functions that modulate hepatic glycogenolysis
// (EGP_glyc) and peripheral muscle insulin sensitivity (U_mus) without adding
// ODE state variables (keeping NumStates = 53 unchanged).

const (
	// Dawn Phenomenon parameters: Gaussian EGP surge centered at 06:30 local.
	DefaultADawn   = 0.20
	MinADawn       = 0.0
	MaxADawn       = 0.50
	DawnCenterHour = 6.5
	DawnSigmaHours = 1.5

	// Feet-on-the-Floor (FOTF) parameters: wake-triggered alpha pulse peaking at 45 min.
	DefaultAFotf       = 0.40
	MinAFotf           = 0.0
	MaxAFotf           = 0.45
	DefaultAFotfIR     = 0.0
	MinAFotfIR         = 0.0
	MaxAFotfIR         = 0.50
	DefaultSympGain    = 0.30
	FOTFPeakMin        = 45.0
	FOTFMaxDurationMin = 240.0

	// Caffeine 1-compartment Bateman PK/PD parameters (peaking ~45 min, t_1/2 ~4.6h).
	CaffeineKa        = 0.045
	CaffeineKe        = 0.0025
	CaffeineRefDoseMg = 150.0
	CaffeineWindowMin = 1080.0 // 18 hours

	// Ethanol zero-order hepatic clearance & EGP suppression parameters.
	AlcoholAbsorptionMin           = 25.0   // 25-min linear absorption ramp to peak
	AlcoholClearanceRatePerKgHr    = 0.10   // Zero-order hepatic ADH clearance (g/kg/hr)
	AlcoholDefaultClearanceRateGHr = 9.0    // Fallback clearance (g/hr) when BW <= 0
	AlcoholActiveThresholdG        = 1.0    // Active ethanol threshold (g) for EGP suppression & guards
	DefaultAAlcohol                = 0.35   // Michaelis-Menten EGP suppression amplitude
	DefaultKAlcohol                = 7.0    // Half-saturation constant (g)
	MinAlcoholEGPFactor            = 0.50   // Lower safety bound on [0.50, 1.0]
	AlcoholWindowMin               = 1440.0 // 24-hour causal lookback window
)

// CaffeineDose represents a logged caffeine intake with elapsed time since ingestion.
type CaffeineDose struct {
	ElapsedMin float64
	DoseMg     float64
}

// AlcoholDose represents a logged ethanol intake (grams) with elapsed time since ingestion.
type AlcoholDose struct {
	ElapsedMin float64
	DoseGrams  float64
}

func clampForcingParam(val, minVal, maxVal float64) float64 {
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return 0.0
	}
	if val < minVal {
		return minVal
	}
	if val > maxVal {
		return maxVal
	}
	return val
}

// ClampADawn clamps the Dawn Phenomenon amplitude to [MinADawn, MaxADawn] ([0.0, 0.50]).
func ClampADawn(a float64) float64 {
	return clampForcingParam(a, MinADawn, MaxADawn)
}

// ClampAFotf clamps the Feet-on-the-Floor amplitude to [MinAFotf, MaxAFotf] ([0.0, 0.45]).
func ClampAFotf(a float64) float64 {
	return clampForcingParam(a, MinAFotf, MaxAFotf)
}

// ClampAFotfIR clamps the FOTF peripheral IR amplitude to [MinAFotfIR, MaxAFotfIR] ([0.0, 0.50]).
func ClampAFotfIR(a float64) float64 {
	return clampForcingParam(a, MinAFotfIR, MaxAFotfIR)
}

// CircadianDawnEGPFactor returns the smooth Gaussian circadian multiplier
// m_dawn(h) = 1.0 + A_dawn * exp(-0.5 * ((h - 6.5) / 1.5)^2) for EGP_glyc.
// Returns 1.0 when wallClockHour < 0 (unknown clock) or aDawn <= 0.
func CircadianDawnEGPFactor(wallClockHour, aDawn float64) float64 {
	if math.IsNaN(wallClockHour) || math.IsInf(wallClockHour, 0) || wallClockHour < 0 {
		return 1.0
	}
	amp := ClampADawn(aDawn)
	if amp <= 0 {
		return 1.0
	}
	h := math.Mod(wallClockHour, 24.0)
	if h < 0 {
		h += 24.0
	}
	dh := h - DawnCenterHour
	if dh > 12.0 {
		dh -= 24.0
	} else if dh < -12.0 {
		dh += 24.0
	}
	z := dh / DawnSigmaHours
	return 1.0 + amp*math.Exp(-0.5*z*z)
}

// FOTFPulse evaluates the normalized alpha-function wake pulse
// f_fotf(dt) = (dt / 45.0) * exp(1.0 - dt / 45.0) for 0 < dt <= 240 min.
func FOTFPulse(minutesSinceWake float64) float64 {
	if math.IsNaN(minutesSinceWake) || math.IsInf(minutesSinceWake, 0) ||
		minutesSinceWake <= 0 || minutesSinceWake > FOTFMaxDurationMin {
		return 0.0
	}
	r := minutesSinceWake / FOTFPeakMin
	return r * math.Exp(1.0-r)
}

// FOTFEGPFactor returns the wake-triggered EGP_glyc multiplier 1.0 + A_fotf * f_fotf(dt).
func FOTFEGPFactor(minutesSinceWake, aFotf float64) float64 {
	amp := ClampAFotf(aFotf)
	if amp <= 0 {
		return 1.0
	}
	pulse := FOTFPulse(minutesSinceWake)
	if pulse <= 0 {
		return 1.0
	}
	return 1.0 + amp*pulse
}

// FOTFPeripheralISFactor returns the wake-triggered transient peripheral insulin
// sensitivity multiplier b_fotf(dt) = 1.0 - min(0.50, A_fotf_ir * f_fotf(dt)) applied to U_mus.
func FOTFPeripheralISFactor(minutesSinceWake, aFotfIR float64) float64 {
	amp := ClampAFotfIR(aFotfIR)
	if amp <= 0 {
		return 1.0
	}
	pulse := FOTFPulse(minutesSinceWake)
	if pulse <= 0 {
		return 1.0
	}
	reduction := amp * pulse
	if reduction > MaxAFotfIR {
		reduction = MaxAFotfIR
	}
	return 1.0 - reduction
}

// CaffeineBatemanMg returns the analytical 1-compartment Bateman plasma-equivalent
// caffeine load (mg) at elapsedMin minutes after a doseMg intake.
func CaffeineBatemanMg(doseMg, elapsedMin float64) float64 {
	if math.IsNaN(doseMg) || math.IsInf(doseMg, 0) ||
		math.IsNaN(elapsedMin) || math.IsInf(elapsedMin, 0) ||
		doseMg <= 0 || elapsedMin <= 0 || elapsedMin > CaffeineWindowMin {
		return 0.0
	}
	scale := CaffeineKa / (CaffeineKa - CaffeineKe)
	load := doseMg * scale * (math.Exp(-CaffeineKe*elapsedMin) - math.Exp(-CaffeineKa*elapsedMin))
	if load < 0 || math.IsNaN(load) || math.IsInf(load, 0) {
		return 0.0
	}
	return load
}

// ActiveCaffeineLoadMg sums the analytical Bateman curves over all recent caffeine doses.
func ActiveCaffeineLoadMg(doses []CaffeineDose) float64 {
	total := 0.0
	for _, d := range doses {
		total += CaffeineBatemanMg(d.DoseMg, d.ElapsedMin)
	}
	return total
}

// NormalizedCaffeineLoad normalizes an active caffeine load (mg) to the 150 mg reference dose.
func NormalizedCaffeineLoad(activeMg float64) float64 {
	if math.IsNaN(activeMg) || math.IsInf(activeMg, 0) || activeMg <= 0 || CaffeineRefDoseMg <= 0 {
		return 0.0
	}
	return activeMg / CaffeineRefDoseMg
}

// CaffeinePeripheralISFactor returns the transient peripheral insulin-sensitivity
// multiplier b_caff = 1.0 - min(0.25, 0.12 * c_norm) applied to muscle GLUT4 disposal.
func CaffeinePeripheralISFactor(cNorm float64) float64 {
	if math.IsNaN(cNorm) || math.IsInf(cNorm, 0) || cNorm <= 0 {
		return 1.0
	}
	reduction := 0.12 * cNorm
	if reduction > 0.25 {
		reduction = 0.25
	}
	return 1.0 - reduction
}

// CaffeineHepaticEGPFactor returns the mild catecholamine hepatic EGP_glyc boost
// 1.0 + min(0.15, 0.06 * c_norm).
func CaffeineHepaticEGPFactor(cNorm float64) float64 {
	if math.IsNaN(cNorm) || math.IsInf(cNorm, 0) || cNorm <= 0 {
		return 1.0
	}
	boost := 0.06 * cNorm
	if boost > 0.15 {
		boost = 0.15
	}
	return 1.0 + boost
}

// AlcoholClearanceRateGMin returns the zero-order hepatic ethanol clearance rate
// in grams/min (~0.10 g/kg/hr, or 9.0 g/hr default when body weight is unknown).
func AlcoholClearanceRateGMin(bwKg float64) float64 {
	if !math.IsNaN(bwKg) && !math.IsInf(bwKg, 0) && bwKg > 0 {
		return (AlcoholClearanceRatePerKgHr * bwKg) / 60.0
	}
	return AlcoholDefaultClearanceRateGHr / 60.0
}

// ActiveAlcoholLoadGrams evaluates the causal piecewise-linear zero-order hepatic
// ethanol pool E_active(t) (grams) from recent drinks with DoseGrams > 0.
// Each drink absorbs linearly over AlcoholAbsorptionMin (25 min) into a shared
// hepatic pool cleared at a zero-order rate AlcoholClearanceRateGMin(bwKg), floored at 0.
func ActiveAlcoholLoadGrams(doses []AlcoholDose, bwKg float64) float64 {
	if len(doses) == 0 {
		return 0.0
	}
	type drinkWindow struct {
		start float64
		end   float64
		rate  float64
	}
	windows := make([]drinkWindow, 0, len(doses))
	pts := make([]float64, 0, 2*len(doses)+1)
	for _, d := range doses {
		if math.IsNaN(d.DoseGrams) || math.IsInf(d.DoseGrams, 0) || d.DoseGrams <= 0 ||
			math.IsNaN(d.ElapsedMin) || math.IsInf(d.ElapsedMin, 0) ||
			d.ElapsedMin <= 0 || d.ElapsedMin > AlcoholWindowMin {
			continue
		}
		start := -d.ElapsedMin
		end := start + AlcoholAbsorptionMin
		windows = append(windows, drinkWindow{
			start: start,
			end:   end,
			rate:  d.DoseGrams / AlcoholAbsorptionMin,
		})
		pts = append(pts, start)
		if end < 0.0 {
			pts = append(pts, end)
		}
	}
	if len(windows) == 0 {
		return 0.0
	}
	pts = append(pts, 0.0)
	sort.Float64s(pts)

	// Deduplicate breakpoints within 1e-9 min.
	unique := pts[:0]
	for _, p := range pts {
		if len(unique) == 0 || p-unique[len(unique)-1] > 1e-9 {
			unique = append(unique, p)
		}
	}
	if len(unique) < 2 {
		return 0.0
	}

	clearRate := AlcoholClearanceRateGMin(bwKg)
	active := 0.0
	for i := 0; i < len(unique)-1; i++ {
		t0, t1 := unique[i], unique[i+1]
		dt := t1 - t0
		if dt <= 0 {
			continue
		}
		tm := 0.5 * (t0 + t1)
		inflow := 0.0
		for _, w := range windows {
			if tm >= w.start && tm <= w.end {
				inflow += w.rate
			}
		}
		active += (inflow - clearRate) * dt
		if active < 0.0 {
			active = 0.0
		}
	}
	if math.IsNaN(active) || math.IsInf(active, 0) || active < 0.0 {
		return 0.0
	}
	return active
}

// AlcoholEGPFactor returns the bounded Michaelis-Menten hepatic EGP suppression
// multiplier in [0.50, 1.0]. Returns 1.0 when activeGrams <= AlcoholActiveThresholdG (1.0 g).
func AlcoholEGPFactor(activeGrams float64) float64 {
	if math.IsNaN(activeGrams) || math.IsInf(activeGrams, 0) || activeGrams <= AlcoholActiveThresholdG {
		return 1.0
	}
	factor := 1.0 - DefaultAAlcohol*activeGrams/(activeGrams+DefaultKAlcohol)
	if factor < MinAlcoholEGPFactor {
		return MinAlcoholEGPFactor
	}
	if factor > 1.0 {
		return 1.0
	}
	return factor
}

// =============================================================================
// Causal Heart-Rate Excess Activity Bridge (HR2_Moderate)
// =============================================================================

const (
	// DefaultRestingHRBPM is the fallback resting heart rate (bpm) when neither
	// daily_resting_heart_rate nor overnight 01:00–05:00 local HR telemetry exists.
	DefaultRestingHRBPM = 68.0
	// MinRestingHRBPM clamps causal resting heart rate from below (bpm).
	MinRestingHRBPM = 50.0
	// MaxRestingHRBPM clamps causal resting heart rate from above (bpm).
	MaxRestingHRBPM = 90.0
	// HRActivityDeadbandBPM ignores mild resting jitter above rHR before activity engages.
	HRActivityDeadbandBPM = 15.0
	// HRActivityScaleBPM maps HR excess above (rHR + deadband) linearly to [0, 1].
	HRActivityScaleBPM = 40.0
	// HRActivityWeight scales normalized HR activity before max-combining with step activity.
	HRActivityWeight = 0.75
)

// ClampRestingHRBPM returns DefaultRestingHRBPM when rHR is missing/non-finite/non-positive,
// otherwise clamps it to [MinRestingHRBPM, MaxRestingHRBPM].
func ClampRestingHRBPM(rHR float64) float64 {
	if rHR <= 0 || math.IsNaN(rHR) || math.IsInf(rHR, 0) {
		return DefaultRestingHRBPM
	}
	if rHR < MinRestingHRBPM {
		return MinRestingHRBPM
	}
	if rHR > MaxRestingHRBPM {
		return MaxRestingHRBPM
	}
	return rHR
}

// HRActivityLevel maps instantaneous heart rate (bpm) and causal resting heart rate (bpm)
// into a normalized activity intensity in [0, 1]. Missing/non-positive HR returns 0.0.
func HRActivityLevel(hrBPM, restingHRBPM float64) float64 {
	if hrBPM <= 0 || math.IsNaN(hrBPM) || math.IsInf(hrBPM, 0) {
		return 0.0
	}
	rHR := ClampRestingHRBPM(restingHRBPM)
	excess := hrBPM - rHR - HRActivityDeadbandBPM
	if excess <= 0 {
		return 0.0
	}
	return clampActivityLevel(excess / HRActivityScaleBPM)
}

// EffectiveActivityLevel combines step-derived and HR-derived activity without
// double-counting: max(clamp(stepRate/120, 0, 1), HRActivityWeight * HRActivityLevel).
// When hrBPM <= 0, this is bit-identical to clamp(stepRate/120, 0, 1).
func EffectiveActivityLevel(stepRate, hrBPM, restingHRBPM float64) float64 {
	stepAct := clampActivityLevel(stepRate / 120.0)
	hrAct := HRActivityLevel(hrBPM, restingHRBPM)
	return clampActivityLevel(math.Max(stepAct, HRActivityWeight*hrAct))
}

func sanitizeHRBPM(hr float64) float64 {
	if hr <= 0 || math.IsNaN(hr) || math.IsInf(hr, 0) {
		return 0.0
	}
	return hr
}

func median3(a, b, c float64) float64 {
	if a > b {
		a, b = b, a
	}
	if b > c {
		b, c = c, b
	}
	if a > b {
		a, b = b, a
	}
	return b
}

// FilteredZeroStepHRBPM applies a causal 3-sample median guard to reject
// isolated single-bucket HR sensor spikes when stepRate == 0.
// Missing/non-positive/non-finite current HR always returns 0.0 (never forward-filled).
// When stepRate > 0, hrCur is returned unchanged.
func FilteredZeroStepHRBPM(hrPrev2, hrPrev1, hrCur, stepRate float64) float64 {
	cur := sanitizeHRBPM(hrCur)
	if cur == 0.0 {
		return 0.0
	}
	if stepRate > 0 {
		return cur
	}
	return median3(sanitizeHRBPM(hrPrev2), sanitizeHRBPM(hrPrev1), cur)
}

// HRSpikeGuard tracks the previous two raw HR samples to apply the causal
// 3-sample median zero-step spike guard across sequential 5-minute steps.
type HRSpikeGuard struct {
	prev2 float64
	prev1 float64
}

// Reset clears the guard's rolling history.
func (g *HRSpikeGuard) Reset() {
	g.prev2 = 0.0
	g.prev1 = 0.0
}

// FilterHR returns the spike-guarded HR for the current step and advances the
// rolling 2-sample raw history.
func (g *HRSpikeGuard) FilterHR(hrBPM, stepRate float64) float64 {
	filtered := FilteredZeroStepHRBPM(g.prev2, g.prev1, hrBPM, stepRate)
	g.prev2 = g.prev1
	g.prev1 = sanitizeHRBPM(hrBPM)
	return filtered
}

// EffectiveActivityLevel combines step-derived and spike-guarded HR-derived
// activity without double-counting, advancing the guard's history by one step.
func (g *HRSpikeGuard) EffectiveActivityLevel(stepRate, hrBPM, restingHRBPM float64) float64 {
	hrUsed := g.FilterHR(hrBPM, stepRate)
	return EffectiveActivityLevel(stepRate, hrUsed, restingHRBPM)
}
