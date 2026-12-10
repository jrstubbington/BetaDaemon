package mpc

// Pump constraints backed by the shared delivery.PumpProfile
// (provider/pump plan step 1.17, Phase 1E).
//
// Phase 1E is an interface EXTRACTION ONLY: DefaultConstraints() is
// constructed from delivery.DefaultProfile(), every accessor reproduces
// today's hardcoded constant bit-identically, and nothing here changes
// dosing behavior. The optimizers still use their own literals
// (round01U, snapStep, decodeMultiWave bounds) — threading constraints
// through them is deliberately deferred to Phase 2 (steps 2.1-2.4) so the
// Phase 0 golden tests must pass unmodified.

import "betadaemon/pkg/delivery"

// PumpConstraints exposes the dosing capability limits used by the MPC
// layer. It is a thin, behavior-preserving view over delivery.PumpProfile;
// the zero value is not meaningful — use DefaultConstraints().
type PumpConstraints struct {
	profile delivery.PumpProfile
}

// NewPumpConstraints wraps a delivery.PumpProfile.
func NewPumpConstraints(p delivery.PumpProfile) PumpConstraints {
	return PumpConstraints{profile: p}
}

// DefaultConstraints returns the constraints implicitly assumed by the
// current dosing stack, backed by delivery.DefaultProfile().
// Phase 1 gate: every value must equal today's hardcoded literal exactly
// (see TestDefaultConstraintsReproduceExistingLiterals).
func DefaultConstraints() PumpConstraints {
	return NewPumpConstraints(delivery.DefaultProfile())
}

// Profile returns the backing pump profile.
func (c PumpConstraints) Profile() delivery.PumpProfile { return c.profile }

// BolusStepU returns the deliverable bolus increment in Units.
// Default: 0.1 (mpc.round01U: round(v*10)/10, <0.05 -> 0).
func (c PumpConstraints) BolusStepU() float64 { return c.profile.BolusStepU }

// MinBolusU returns the lower bolus bound in Units. Default: 0.
func (c PumpConstraints) MinBolusU() float64 { return c.profile.MinBolusU }

// MaxBolusU returns the upper bolus bound in Units. Default: 30 (the
// maxBolus literals in services/core/main.go and replay_backtest.go).
func (c PumpConstraints) MaxBolusU() float64 { return c.profile.MaxBolusU }

// SnapUnits rounds a dose to the deliverable step. For the default 0.1 U
// step this reproduces round01U bit-for-bit (delivery.SnapUnits).
func (c PumpConstraints) SnapUnits(u float64) float64 { return c.profile.SnapUnits(u) }

// SupportsExtended reports whether extended (square-wave) boluses are
// available. Default: true (decodeMultiWave always offers the wave).
func (c PumpConstraints) SupportsExtended() bool { return c.profile.SupportsExtended }

// ExtendedDuration bounds and step, in minutes.
// Default: [60, 240] in 15-min steps (snapStep(rawExtDur, 60, 240, 15)).
func (c PumpConstraints) ExtendedDurMin() int  { return c.profile.ExtendedDurMin }
func (c PumpConstraints) ExtendedDurMax() int  { return c.profile.ExtendedDurMax }
func (c PumpConstraints) ExtendedStepMin() int { return c.profile.ExtendedStepMin }

// ClampExtendedDuration clamps an extended-wave duration to the supported
// range, snapped to the duration step. Default reproduces snapStep(_, 60,
// 240, 15).
func (c PumpConstraints) ClampExtendedDuration(durMin int) int {
	return c.profile.ClampExtendedDuration(durMin)
}

// Extended start-delay bounds and step, in minutes.
// Default: [0, 60] in 5-min steps (snapStep(rawExtStart, minExtStart, 60, 5)).
func (c PumpConstraints) StartDelayMin() int     { return c.profile.StartDelayMin }
func (c PumpConstraints) StartDelayMax() int     { return c.profile.StartDelayMax }
func (c PumpConstraints) StartDelayStepMin() int { return c.profile.StartDelayStepMin }

// ImmediateWindowMin is the simulation-clock window [0, ImmediateWindowMin)
// treated as immediate bolus delivery. Default: 20
// (mpc.ImmediateBolusWindowMin). Kept an int: predictor.go's const is int
// and every comparison site is integer arithmetic.
func (c PumpConstraints) ImmediateWindowMin() int { return c.profile.ImmediateWindowMin }

// AllowRapidDuringExtended reports whether a rapid bolus may overlap an
// active extended wave. Default: true (today's overlap is unpenalized).
func (c PumpConstraints) AllowRapidDuringExtended() bool {
	return c.profile.AllowRapidDuringExtended
}

// SupportsAutoBasal reports whether automated (closed-loop) basal is
// available. Default: true (EnableAutoBasal is tied to CGM mode today).
func (c PumpConstraints) SupportsAutoBasal() bool { return c.profile.SupportsAutoBasal }

// AutoModeDisablesExtended reports whether automated mode turns extended
// boluses off. Default: false.
func (c PumpConstraints) AutoModeDisablesExtended() bool {
	return c.profile.AutoModeDisablesExtended
}

// SiteLifeHours caps infusion-site age tracking in hours; 0 disables site
// tracking. Default: 168 (maxTrackedSiteAgeHours in services/core).
func (c PumpConstraints) SiteLifeHours() float64 { return c.profile.SiteLifeHours }

// IOBPeakMin and IOBDIAMin parameterize the exponential insulin action
// model (ComputeClinicalIOB). Default: 60 / 300 (Fiasp call-site literals).
func (c PumpConstraints) IOBPeakMin() float64 { return c.profile.Formulation.PeakMin }
func (c PumpConstraints) IOBDIAMin() float64  { return c.profile.Formulation.DIAMin }

// Formulation returns the insulin formulation used for IOB computation.
func (c PumpConstraints) Formulation() delivery.Formulation { return c.profile.Formulation }
