package delivery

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
