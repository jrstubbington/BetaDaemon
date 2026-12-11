// Package delivery defines pump-capability types shared by the dosing stack:
// bolus resolution, extended-wave constraints, and insulin formulations.
//
// Phase 1 of the provider/pump abstraction (docs/PROVIDER_PUMP_ABSTRACTION_PLAN.md,
// steps 1.3-1.4) is types-only: DefaultProfile reproduces today's constants
// exactly, the named presets are data-only design defaults, and nothing is
// wired into the optimizers yet.
package delivery

import "math"

// Modality describes the insulin delivery hardware category.
type Modality string

const (
	// ModalityPatchPump is a tubeless patch pump (e.g. Omnipod 5).
	ModalityPatchPump Modality = "patch_pump"
	// ModalityTubePump is a tethered infusion pump (e.g. Tandem t:slim).
	ModalityTubePump Modality = "tube_pump"
	// ModalityMDI is multiple daily injections (no pump).
	ModalityMDI Modality = "mdi"
)

// Formulation describes a rapid-acting insulin analogue for IOB computation
// via the exponential insulin action model (ComputeClinicalIOB).
type Formulation struct {
	// Name is the canonical formulation name.
	Name string `json:"name"`
	// PeakMin is the time-to-peak of the IOB curve in minutes.
	PeakMin float64 `json:"peak_min"`
	// DIAMin is the duration of insulin action in minutes.
	DIAMin float64 `json:"dia_min"`
}

// Fiasp returns the formulation assumed by the current dosing stack:
// exponential IOB with a 60-minute peak and 300-minute DIA, matching the
// ComputeClinicalIOB(..., 60.0, 300.0) call sites in services/core.
func Fiasp() Formulation {
	return Formulation{Name: "fiasp", PeakMin: 60, DIAMin: 300}
}

// PumpProfile describes the deliverable dosing capabilities of an insulin
// delivery setup. The zero value is not meaningful; use DefaultProfile or a
// named preset.
type PumpProfile struct {
	// Name identifies the profile.
	Name string `json:"name"`
	// Modality is the hardware category.
	Modality Modality `json:"modality"`

	// Bolus resolution and bounds (Units).
	BolusStepU float64 `json:"bolus_step_u"`
	MinBolusU  float64 `json:"min_bolus_u"`
	MaxBolusU  float64 `json:"max_bolus_u"`

	// SupportsExtended reports whether square-wave (extended) boluses are
	// available.
	SupportsExtended bool `json:"supports_extended"`
	// Extended-wave duration bounds and snapping step, in minutes.
	ExtendedDurMin  int `json:"extended_dur_min"`  // lower bound
	ExtendedDurMax  int `json:"extended_dur_max"`  // upper bound
	ExtendedStepMin int `json:"extended_step_min"` // snapping step

	// Extended-wave start delay relative to the immediate bolus, in minutes.
	StartDelayMin     int `json:"start_delay_min"`      // lower bound
	StartDelayMax     int `json:"start_delay_max"`      // upper bound
	StartDelayStepMin int `json:"start_delay_step_min"` // snapping step

	// ImmediateWindowMin is the simulation-clock window [0, ImmediateWindowMin)
	// treated as immediate bolus delivery (mpc.ImmediateBolusWindowMin).
	ImmediateWindowMin int `json:"immediate_window_min"`

	// AllowRapidDuringExtended reports whether a rapid bolus may overlap an
	// active extended wave.
	AllowRapidDuringExtended bool `json:"allow_rapid_during_extended"`

	// SupportsAutoBasal reports whether automated basal is available.
	SupportsAutoBasal bool `json:"supports_auto_basal"`
	// AutoModeDisablesExtended reports whether automated mode turns off
	// extended boluses.
	AutoModeDisablesExtended bool `json:"auto_mode_disables_extended"`

	// SiteLifeHours caps infusion-site age tracking in hours; 0 disables
	// site tracking (MDI).
	SiteLifeHours float64 `json:"site_life_hours"`

	// Formulation used for IOB computation.
	Formulation Formulation `json:"formulation"`
}

// SnapUnits rounds a bolus dose to the profile's deliverable step.
// Sub-half-step results (e.g. < 0.05 U for a 0.1 U step) snap to zero.
//
// For the default 0.1 U step this reproduces mpc.round01U
// (services/core/mpc/cmaes_optimizer.go) bit-for-bit: the reciprocal form
// u*(1/step) equals round01U's u*10.0 exactly (1/0.1 == 10.0 in IEEE 754),
// including the 0.15 -> 0.2 rounding tie, and step/2 equals the 0.05
// threshold literal. A non-positive step disables snapping.
func (p PumpProfile) SnapUnits(u float64) float64 {
	step := p.BolusStepU
	if step <= 0 {
		return u
	}
	inv := 1 / step
	r := math.Round(u*inv) / inv
	if r < step/2 {
		return 0
	}
	return r
}

// ClampExtendedDuration clamps an extended-wave duration (in minutes) to the
// profile's supported range, snapped to the profile's duration step. For the
// default profile this reproduces mpc.snapStep(val, 60, 240, 15)
// (services/core/mpc/cmaes_optimizer.go). Callers are responsible for
// checking SupportsExtended first.
func (p PumpProfile) ClampExtendedDuration(durMin int) int {
	lo, hi := float64(p.ExtendedDurMin), float64(p.ExtendedDurMax)
	step := float64(p.ExtendedStepMin)
	if step <= 0 {
		step = 1
	}
	v := float64(durMin)
	if v < lo {
		v = lo
	}
	if v > hi {
		v = hi
	}
	snapped := math.Round(v/step) * step
	if snapped < lo {
		snapped = lo
	}
	if snapped > hi {
		snapped = hi
	}
	return int(math.Round(snapped))
}

// DefaultProfile returns the pump capabilities implicitly assumed by the
// current dosing stack. Every value reproduces an existing constant exactly:
//
//	bolus step 0.1 U (mpc.round01U), min 0 U, max 30 U (maxBolus literals)
//	extended duration 60-240 min in 15-min steps (snapStep(rawExtDur, 60, 240, 15))
//	start delay 5-min steps in [0, 60] (snapStep(rawExtStart, minExtStart, 60, 5))
//	immediate window 20 min (mpc.ImmediateBolusWindowMin)
//	site life cap 168 h (maxTrackedSiteAgeHours)
//	Fiasp IOB peak 60 min / DIA 300 min (ComputeClinicalIOB(..., 60.0, 300.0))
//	SupportsAutoBasal: true (EnableAutoBasal tied to CGM mode)
//
// The modality is a patch pump because the current occlusion copy references
// pods. Changing any value here changes dosing behavior; see the Phase 1
// gate in docs/PROVIDER_PUMP_ABSTRACTION_PLAN.md.
func DefaultProfile() PumpProfile {
	return PumpProfile{
		Name:                     "default",
		Modality:                 ModalityPatchPump,
		BolusStepU:               0.1,
		MinBolusU:                0,
		MaxBolusU:                30,
		SupportsExtended:         true,
		ExtendedDurMin:           60,
		ExtendedDurMax:           240,
		ExtendedStepMin:          15,
		StartDelayMin:            0,
		StartDelayMax:            60,
		StartDelayStepMin:        5,
		ImmediateWindowMin:       20,
		AllowRapidDuringExtended: true,
		SupportsAutoBasal:        true,
		AutoModeDisablesExtended: false,
		SiteLifeHours:            168,
		Formulation:              Fiasp(),
	}
}
