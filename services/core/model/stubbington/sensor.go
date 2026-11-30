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

	// Phase 3: Biofouling (Days 7-10+)
	// As the sensor ages, fibrous encapsulation builds up and enzymes degrade.
	// This physically elongates the diffusion phase delay (Tau).
	if sensorAge > 168.0 { // 7 days (168 hours)
		foulFactor := (sensorAge - 168.0) / 72.0 // 0.0 to 1.0+ over the last 3 days
		if foulFactor > 1.5 {
			foulFactor = 1.5
		}

		// The fibrous wall increases the diffusion phase delay
		effectiveTau += 10.0 * foulFactor // Tau increases from 15m up to 30m max
	}

	if effectiveTau < 1.0 {
		effectiveTau = 1.0 // Prevent division by zero
	}

	currentSensorBG := state[StateGcgm]
	
	// Calculate the clean, delayed interstitial measurement
	return (plasmaBG - currentSensorBG) / effectiveTau
}
