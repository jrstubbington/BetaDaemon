package stubbington

// =============================================================================
// Sensor Subsystem: CGM Lag Filter
// =============================================================================
//
// The continuous glucose monitor (CGM) measures interstitial fluid (ISF)
// glucose, which lags plasma glucose by the time constant TauCGM.
// This is modeled as a simple first-order filter:
//
//   dGcgm/dt = (plasmaBG - Gcgm) / TauCGM
//
// At TauCGM = 15 min (standard literature value), the CGM reaches 63% of a
// step change in plasma glucose after 15 minutes and 95% after 45 minutes.
//
// References:
//   - Basu et al. 2013: CGM sensor lag characterization (~10-15 min)
//   - Keenan et al. 2009: ISF glucose dynamics and sensor delay

import "math"

// SensorSubsystem models CGM sensor kinetics.
type SensorSubsystem struct {
	TauCGM float64 // Time constant for plasma→ISF glucose equilibration (minutes)
}

// SensorOutput carries the CGM reading for external consumers.
type SensorOutput struct {
	Gcgm float64 // CGM sensor glucose reading (mg/dL)
}

// ComputeDerivatives calculates the CGM sensor lag derivative.
//
// Parameters:
//   - state: full ODE state vector
//   - plasmaBG: current plasma blood glucose (mg/dL)
//   - ctx: step context containing SensorAgeHours
//
// Returns: derivative for StateGcgm
func (s *SensorSubsystem) ComputeDerivatives(state []float64, plasmaBG float64, ctx *StepContext) float64 {
	sensorAge := ctx.SensorAgeHours
	effectiveTau := s.TauCGM
	noiseMultiplier := 0.0

	// Phase 1: Trauma (Hours 0-24)
	if sensorAge < 24.0 {
		// High initial noise that decays as the site settles
		noiseMultiplier = 2.0 * (24.0 - sensorAge) / 24.0
	}

	// Phase 3: Biofouling (Days 7-10+)
	if sensorAge > 168.0 { // 7 days (168 hours)
		foulFactor := (sensorAge - 168.0) / 72.0 // 0.0 to 1.0+ over the last 3 days
		
		// The fibrous wall increases the diffusion phase delay
		effectiveTau += 10.0 * foulFactor // Tau increases from 15m up to 25m+
		
		// The dying enzyme requires signal amplification, increasing noise
		noiseMultiplier = 1.5 * foulFactor
	}

	if effectiveTau < 1.0 {
		effectiveTau = 1.0 // Prevent division by zero
	}

	currentSensorBG := state[StateGcgm]
	
	// 1. Calculate the clean, delayed interstitial measurement
	cleanDerivative := (plasmaBG - currentSensorBG) / effectiveTau

	// 2. Inject structural noise based on the aging profile
	// We use a deterministic pseudo-random noise generator (sum of sine waves) 
	// seeded by the wall clock hour to ensure RK4 solver continuity and stability,
	// while simulating sensor jitter to the Nelder-Mead optimizer.
	// WallClockHour has fractional components, so this continuously oscillates.
	deterministicNoise := math.Sin(ctx.WallClockHour*50.0) + math.Sin(ctx.WallClockHour*123.4)*0.5
	signalNoise := noiseMultiplier * deterministicNoise

	return cleanDerivative + signalNoise
}
