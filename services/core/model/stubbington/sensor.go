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

import "betadaemon/pkg/glucose"

// biofoulSpanHours is the window over which biofouling ramps in, and
// legacyBiofoulOnsetHours is its onset for the default 10-day Dexcom sensor
// (240 h life - 72 h span). Both are frozen physics constants.
const (
	biofoulSpanHours        = 72.0
	legacyBiofoulOnsetHours = 168.0
)

// SensorSubsystem models CGM sensor kinetics.
type SensorSubsystem struct {
	TauCGM float64 // Time constant for plasma→ISF glucose equilibration (minutes)

	// LifeHours and WarmupMin come from an optional SensorPreset (plan step
	// 3.6). 0 = unset: the legacy 168 h biofouling onset applies.
	LifeHours float64
	WarmupMin float64
}

// SensorPreset is an additive, opt-in per-sensor preset. Zero fields mean
// "leave the default untouched".
type SensorPreset struct {
	Name      string
	TauMin    float64
	LifeHours float64
	WarmupMin float64
}

// SensorPresetFromMetadata converts glucose.SensorMetadata into a preset.
func SensorPresetFromMetadata(meta glucose.SensorMetadata) SensorPreset {
	return SensorPreset{Name: meta.Provider, TauMin: meta.TauMin, LifeHours: meta.LifeHours, WarmupMin: meta.WarmupMin}
}

// InWarmup reports whether a sensor of the given age (hours) is still inside
// its warm-up window. Always false when WarmupMin is unset or age is unknown (<=0).
func (s *SensorSubsystem) InWarmup(sensorAgeHours float64) bool {
	return s.WarmupMin > 0 && sensorAgeHours > 0 && sensorAgeHours*60.0 < s.WarmupMin
}

// biofoulOnsetHours returns the sensor age at which biofouling begins.
// LifeHours 240 reproduces the legacy 168 h exactly.
func (s *SensorSubsystem) biofoulOnsetHours() float64 {
	if s.LifeHours > 0 {
		return s.LifeHours - biofoulSpanHours
	}
	return legacyBiofoulOnsetHours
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
	onset := s.biofoulOnsetHours()
	if sensorAge > onset { // default 7 days (168 hours)
		foulFactor := (sensorAge - onset) / biofoulSpanHours // 0.0 to 1.0+ over the last 3 days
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
