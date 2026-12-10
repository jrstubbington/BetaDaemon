// Package glucose defines provider-agnostic glucose observation types shared
// by the collector (ingestion) and core (state estimation) services.
//
// Phase 1 of the provider/pump abstraction (docs/PROVIDER_PUMP_ABSTRACTION_PLAN.md,
// steps 1.1-1.2) is types-only: nothing here changes existing behavior, and the
// package is not yet wired into any dosing or filter path.
package glucose

import (
	"math"
	"time"
)

// Kind classifies the origin hardware of a glucose reading.
type Kind string

const (
	// KindCGM is a continuous interstitial glucose reading.
	KindCGM Kind = "cgm"
	// KindBGM is a capillary blood glucose measurement (fingerstick meter).
	KindBGM Kind = "bgm"
)

// CensorSide reports whether a reading's reported value is censored at a
// meter measurement limit ("HI" / "LO").
type CensorSide int

const (
	// CensorNone means the value is a direct measurement.
	CensorNone CensorSide = iota
	// CensorHigh means the value reads "HI" at the upper meter limit.
	CensorHigh
	// CensorLow means the value reads "LO" at the lower meter limit.
	CensorLow
)

// Stored bg_readings.source strings. These values are part of the persisted
// data contract and must be preserved verbatim.
const (
	SourceCGM           = "cgm"
	SourceFingerstick   = "fingerstick"
	SourceFingerstickHI = "fingerstick_hi"
)

// Reading is a single glucose observation from a provider.
type Reading struct {
	// Timestamp is the observation time (UTC).
	Timestamp time.Time
	// ValueMGDL is the measured glucose in mg/dL.
	ValueMGDL float64
	// Trend is the provider-reported trend annotation ("Flat", "DoubleUp",
	// ...) persisted by the collector; empty when unknown. Additive
	// (provider/pump plan step 1.9); core does not read it.
	Trend string
	// Source is the stored source string ("cgm", "fingerstick",
	// "fingerstick_hi"). Empty is treated as CGM, matching the DB default.
	Source string
	// Provider identifies the originating system ("dexcom", "manual", ...).
	Provider string
	// ExternalID is the provider-native identifier, if any.
	ExternalID string
}

// Normalized maps the reading's stored source string to a Kind and censor
// side.
func (r Reading) Normalized() (Kind, CensorSide) {
	return NormalizeSource(r.Source)
}

// SensorMetadata describes the observation characteristics of a glucose
// sensor. A nil *SensorMetadata means "use the service defaults".
type SensorMetadata struct {
	// Kind is the sensor hardware class (CGM or BGM).
	Kind Kind
	// Provider identifies the originating system.
	Provider string
	// NoiseFloor is the minimum observation noise sigma in mg/dL.
	NoiseFloor float64
	// NoiseRel is the proportional noise coefficient: sigma = NoiseRel * y.
	NoiseRel float64
	// CadenceMin is the nominal sampling interval in minutes; 0 = unknown.
	CadenceMin float64
	// LifeHours is the sensor wear lifetime in hours; 0 = unknown.
	LifeHours float64
	// WarmupMin is the warmup period after insertion in minutes; 0 = unknown.
	WarmupMin float64
}

// NoiseSigma returns the observation noise standard deviation (mg/dL) for a
// glucose value y: sigma = max(NoiseFloor, NoiseRel*y).
func (m SensorMetadata) NoiseSigma(y float64) float64 {
	return math.Max(m.NoiseFloor, m.NoiseRel*y)
}

// DefaultCGM returns sensor metadata reproducing the current CGM observation
// noise model: sigma = max(10, 0.09*y) mg/dL (services/core/filter/enkf.go).
// The 5-minute cadence matches the Dexcom sampling interval implicitly
// assumed by today's sparse-gating thresholds.
func DefaultCGM() SensorMetadata {
	return SensorMetadata{
		Kind:       KindCGM,
		NoiseFloor: 10.0,
		NoiseRel:   0.09,
		CadenceMin: 5.0,
	}
}

// DefaultBGM returns sensor metadata reproducing the current fingerstick
// observation noise model: sigma = max(4, 0.025*y) mg/dL
// (services/core/filter/enkf.go). Fingerstick cadence is user-driven and
// left unknown (0).
func DefaultBGM() SensorMetadata {
	return SensorMetadata{
		Kind:       KindBGM,
		NoiseFloor: 4.0,
		NoiseRel:   0.025,
	}
}

// Provider is a source of glucose readings (e.g. a CGM platform API).
type Provider interface {
	// Name returns a stable, lowercase provider identifier ("dexcom").
	Name() string
	// Fetch retrieves the most recent readings from the provider.
	Fetch() ([]Reading, error)
}
