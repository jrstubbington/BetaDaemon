package delivery

import "strings"

// Named device presets (step 1.4 of the provider/pump abstraction plan).
//
// These are DESIGN DEFAULTS captured while extracting the Phase 1
// interfaces: they are data-only, are NOT wired into any dosing path, and
// every value must be verified against the device documentation before use.

// Omnipod5 returns the design-default profile for the Insulet Omnipod 5
// patch pump: 0.05 U bolus increments, manual-mode extended boluses in
// 30-minute steps without rapid overlap, automated mode disables extended
// boluses, and 72 h pod wear.
func Omnipod5() PumpProfile {
	return PumpProfile{
		Name:                     "omnipod-5",
		Modality:                 ModalityPatchPump,
		BolusStepU:               0.05,
		MinBolusU:                0,
		MaxBolusU:                30,
		SupportsExtended:         true,
		ExtendedDurMin:           60,
		ExtendedDurMax:           240,
		ExtendedStepMin:          30,
		StartDelayMin:            0,
		StartDelayMax:            60,
		StartDelayStepMin:        5,
		ImmediateWindowMin:       20,
		AllowRapidDuringExtended: false,
		SupportsAutoBasal:        true,
		AutoModeDisablesExtended: true,
		SiteLifeHours:            72,
		Formulation:              Fiasp(),
	}
}

// TandemTSlim returns the design-default profile for the Tandem t:slim X2
// tube pump: 0.01 U bolus increments and Control-IQ automated basal.
func TandemTSlim() PumpProfile {
	return PumpProfile{
		Name:                     "tandem-t-slim",
		Modality:                 ModalityTubePump,
		BolusStepU:               0.01,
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
		SiteLifeHours:            72,
		Formulation:              Fiasp(),
	}
}

// MDI returns the design-default profile for multiple daily injections:
// coarse 0.5 U pen steps, no extended waves, no automated basal, and no
// infusion-site tracking (SiteLifeHours 0).
func MDI() PumpProfile {
	return PumpProfile{
		Name:                     "mdi",
		Modality:                 ModalityMDI,
		BolusStepU:               0.5,
		MinBolusU:                0,
		MaxBolusU:                30,
		SupportsExtended:         false,
		ExtendedDurMin:           0,
		ExtendedDurMax:           0,
		ExtendedStepMin:          0,
		StartDelayMin:            0,
		StartDelayMax:            0,
		StartDelayStepMin:        0,
		ImmediateWindowMin:       20,
		AllowRapidDuringExtended: true,
		SupportsAutoBasal:        false,
		AutoModeDisablesExtended: false,
		SiteLifeHours:            0,
		Formulation:              Fiasp(),
	}
}

// Rapid-acting formulation presets for the Profile → Devices selector. Like
// the device presets above these are DESIGN DEFAULTS for the exponential IOB
// model (time-to-peak / duration of action), not label-verified values.

// NovoLog returns insulin aspart (NovoLog): ~75 min peak, 300 min DIA.
func NovoLog() Formulation {
	return Formulation{Name: "novolog", PeakMin: 75, DIAMin: 300}
}

// Humalog returns insulin lispro (Humalog): ~75 min peak, 300 min DIA.
func Humalog() Formulation {
	return Formulation{Name: "humalog", PeakMin: 75, DIAMin: 300}
}

// FormulationByName resolves a canonical formulation name (case-insensitive).
// ok is false for unknown names.
func FormulationByName(name string) (Formulation, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "fiasp":
		return Fiasp(), true
	case "novolog":
		return NovoLog(), true
	case "humalog":
		return Humalog(), true
	}
	return Formulation{}, false
}

// ProfileByName resolves a canonical pump profile name ("default",
// "omnipod-5", "tandem-t-slim", "mdi"). ok is false for unknown names.
func ProfileByName(name string) (PumpProfile, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "default", "generic", "":
		return DefaultProfile(), true
	case "omnipod-5":
		return Omnipod5(), true
	case "tandem-t-slim":
		return TandemTSlim(), true
	case "mdi":
		return MDI(), true
	}
	return PumpProfile{}, false
}
