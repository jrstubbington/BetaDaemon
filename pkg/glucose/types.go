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
	// TauMin is the plasma→interstitial equilibration time constant in
	// minutes; 0 = unknown (the model default applies).
	TauMin float64
}

// DefaultCadenceMin is the nominal Dexcom sampling interval (minutes) that
// the legacy 20/30-minute gating thresholds implicitly assume.
const DefaultCadenceMin = 5.0

// EffectiveCadenceMin returns the cadence used to scale gating thresholds:
// never below DefaultCadenceMin, so unknown (0) and faster (e.g. 1-min)
// feeds keep today's bit-identical 5-minute behavior and only slower feeds
// (e.g. LibreLinkUp's 15-minute graph) widen the windows.
func (m SensorMetadata) EffectiveCadenceMin() float64 {
	if m.CadenceMin > DefaultCadenceMin {
		return m.CadenceMin
	}
	return DefaultCadenceMin
}

// CadenceScale is EffectiveCadenceMin()/DefaultCadenceMin; exactly 1.0 for
// the default cadence.
func (m SensorMetadata) CadenceScale() float64 {
	return m.EffectiveCadenceMin() / DefaultCadenceMin
}

// CadenceScaleOf is CadenceScale for an optional pointer; nil yields 1.0.
func CadenceScaleOf(m *SensorMetadata) float64 {
	if m == nil {
		return 1.0
	}
	return m.CadenceScale()
}

// Per-sensor presets (provider/pump plan step 3.6). Values are approximate
// manufacturer wear/warm-up figures and literature-typical lag; they are
// opt-in and never applied by default.

// PresetDexcomG6: 10-day wear, 2 h warm-up, tau 8 min (the model default).
func PresetDexcomG6() SensorMetadata {
	m := DefaultCGM()
	m.Provider, m.LifeHours, m.WarmupMin, m.TauMin = "dexcom", 240, 120, 8
	return m
}

// PresetDexcomG7: 10.5-day wear (+12 h grace excluded), 30 min warm-up.
func PresetDexcomG7() SensorMetadata {
	m := DefaultCGM()
	m.Provider, m.LifeHours, m.WarmupMin, m.TauMin = "dexcom", 252, 30, 6
	return m
}

// PresetDexcomG715Day: Dexcom G7 15-day wear (15.5 days including 12 h grace), 30 min warm-up.
func PresetDexcomG715Day() SensorMetadata {
	m := DefaultCGM()
	m.Provider, m.LifeHours, m.WarmupMin, m.TauMin = "dexcom", 372, 30, 6
	return m
}

// PresetLibre2: 14-day wear, 1 h warm-up.
func PresetLibre2() SensorMetadata {
	m := DefaultCGM()
	m.Provider, m.LifeHours, m.WarmupMin, m.TauMin = "libre", 336, 60, 9
	return m
}

// PresetLibre3: 14-day wear, 1 h warm-up, 1-min native sampling.
func PresetLibre3() SensorMetadata {
	m := DefaultCGM()
	m.Provider, m.LifeHours, m.WarmupMin, m.TauMin = "libre", 336, 60, 7
	m.CadenceMin = 1
	return m
}

// PresetMedtronicGuardian: 7-day wear, 2 h warm-up.
func PresetMedtronicGuardian() SensorMetadata {
	m := DefaultCGM()
	m.Provider, m.LifeHours, m.WarmupMin, m.TauMin = "medtronic", 168, 120, 12
	return m
}

// NoiseSigma returns the observation noise standard deviation (mg/dL) for a
// glucose value y: sigma = max(NoiseFloor, NoiseRel*y).
func (m SensorMetadata) NoiseSigma(y float64) float64 {
	return math.Max(m.NoiseFloor, m.NoiseRel*y)
}

// DefaultCGM returns sensor metadata for the default CGM observation noise
// model: sigma = max(8, 0.08*y) mg/dL (8% MARD, matching Dexcom G7 ~8.2% MARD).
// The 5-minute cadence matches the Dexcom sampling interval implicitly
// assumed by today's sparse-gating thresholds.
func DefaultCGM() SensorMetadata {
	return SensorMetadata{
		Kind:       KindCGM,
		NoiseFloor: 8.0,
		NoiseRel:   0.08,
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

// Sensor preset identifiers used by the Profile → Devices selector and the
// device_history table. "" means "unset" (service default CGM).
const (
	SensorPresetDexcomG6      = "dexcom_g6"
	SensorPresetDexcomG7      = "dexcom_g7"
	SensorPresetDexcomG715Day = "dexcom_g7_15d"
	SensorPresetLibre2        = "libre_2"
	SensorPresetLibre3        = "libre_3"
	SensorPresetGuardian      = "medtronic_guardian"
	SensorPresetNoCGM         = "none"
	libreLinkUpCadenceMin     = 15.0
)

// SensorPresetIDs lists the selectable sensor preset identifiers in UI order.
func SensorPresetIDs() []string {
	return []string{
		SensorPresetDexcomG6, SensorPresetDexcomG7, SensorPresetDexcomG715Day, SensorPresetLibre2,
		SensorPresetLibre3, SensorPresetGuardian, SensorPresetNoCGM,
	}
}

// SensorPresetByID resolves a preset id to SensorMetadata. ok is false for
// unknown ids. "" yields DefaultCGM() (ok = true). Libre 2 is given the
// 15-minute LibreLinkUp graph cadence so sparse-update gating widens
// automatically; "none" (fingerstick only) yields DefaultBGM().
func SensorPresetByID(id string) (SensorMetadata, bool) {
	switch id {
	case "":
		return DefaultCGM(), true
	case SensorPresetDexcomG6:
		return PresetDexcomG6(), true
	case SensorPresetDexcomG7:
		return PresetDexcomG7(), true
	case SensorPresetDexcomG715Day:
		return PresetDexcomG715Day(), true
	case SensorPresetLibre2:
		m := PresetLibre2()
		m.CadenceMin = libreLinkUpCadenceMin
		return m, true
	case SensorPresetLibre3:
		return PresetLibre3(), true
	case SensorPresetGuardian:
		return PresetMedtronicGuardian(), true
	case SensorPresetNoCGM:
		return DefaultBGM(), true
	}
	return SensorMetadata{}, false
}
