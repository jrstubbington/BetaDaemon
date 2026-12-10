package mpc

// Constraint-literal reproduction tests for PumpConstraints
// (provider/pump plan step 1.19, Phase 1E).
//
// Phase 1E gate: DefaultConstraints() is built from
// delivery.DefaultProfile() and every accessor must equal today's
// hardcoded constant EXACTLY. The SnapUnits/ClampExtendedDuration tables
// below mirror the Phase 0 golden tables in golden_constraints_test.go
// row-for-row so any divergence between the profile helpers and the
// live optimizer literals fails loudly. No dosing behavior may change
// in Phase 1E.

import (
	"math"
	"testing"

	"betadaemon/pkg/delivery"
)

func TestDefaultConstraintsReproduceExistingLiterals(t *testing.T) {
	c := DefaultConstraints()
	p := c.Profile()

	if got := c.BolusStepU(); got != 0.1 {
		t.Errorf("BolusStepU() = %v, want 0.1 (round01U step)", got)
	}
	if got := c.MinBolusU(); got != 0 {
		t.Errorf("MinBolusU() = %v, want 0", got)
	}
	if got := c.MaxBolusU(); got != 30.0 {
		t.Errorf("MaxBolusU() = %v, want 30 (maxBolus literals)", got)
	}
	if !c.SupportsExtended() {
		t.Error("SupportsExtended() = false, want true (decodeMultiWave always offers the wave)")
	}
	if got := c.ExtendedDurMin(); got != 60 {
		t.Errorf("ExtendedDurMin() = %d, want 60", got)
	}
	if got := c.ExtendedDurMax(); got != 240 {
		t.Errorf("ExtendedDurMax() = %d, want 240", got)
	}
	if got := c.ExtendedStepMin(); got != 15 {
		t.Errorf("ExtendedStepMin() = %d, want 15", got)
	}
	if got := c.StartDelayMin(); got != 0 {
		t.Errorf("StartDelayMin() = %d, want 0", got)
	}
	if got := c.StartDelayMax(); got != 60 {
		t.Errorf("StartDelayMax() = %d, want 60", got)
	}
	if got := c.StartDelayStepMin(); got != 5 {
		t.Errorf("StartDelayStepMin() = %d, want 5", got)
	}
	if got := c.ImmediateWindowMin(); got != ImmediateBolusWindowMin || ImmediateBolusWindowMin != 20 {
		t.Errorf("ImmediateWindowMin() = %d, want %d (mpc.ImmediateBolusWindowMin)", got, ImmediateBolusWindowMin)
	}
	if !c.AllowRapidDuringExtended() {
		t.Error("AllowRapidDuringExtended() = false, want true (today's overlap is unpenalized)")
	}
	if !c.SupportsAutoBasal() {
		t.Error("SupportsAutoBasal() = false, want true (EnableAutoBasal tied to CGM mode today)")
	}
	if c.AutoModeDisablesExtended() {
		t.Error("AutoModeDisablesExtended() = true, want false")
	}
	if got := c.SiteLifeHours(); got != 168.0 {
		t.Errorf("SiteLifeHours() = %v, want 168 (maxTrackedSiteAgeHours)", got)
	}
	if got := c.IOBPeakMin(); got != 60.0 {
		t.Errorf("IOBPeakMin() = %v, want 60 (ComputeClinicalIOB Fiasp peak)", got)
	}
	if got := c.IOBDIAMin(); got != 300.0 {
		t.Errorf("IOBDIAMin() = %v, want 300 (ComputeClinicalIOB Fiasp DIA)", got)
	}
	if got := c.Formulation(); got != delivery.Fiasp() {
		t.Errorf("Formulation() = %+v, want delivery.Fiasp()", got)
	}

	// The constraints wrap the default profile verbatim.
	if p != delivery.DefaultProfile() {
		t.Errorf("Profile() = %+v, want delivery.DefaultProfile()", p)
	}
}

// TestDefaultConstraintsSnapUnitsMirrorsGoldenRound01U runs the exact
// Phase 0 round01U table (golden_constraints_test.go) through the profile
// helper AND the live literal: both must agree on every row.
func TestDefaultConstraintsSnapUnitsMirrorsGoldenRound01U(t *testing.T) {
	c := DefaultConstraints()
	for _, tc := range []struct{ in, want float64 }{
		{0, 0}, {0.049, 0}, {0.05, 0.1}, {0.14, 0.1}, {0.15, 0.2}, {1.04, 1.0}, {1.06, 1.1}, {29.96, 30.0},
	} {
		if got := c.SnapUnits(tc.in); math.Abs(got-tc.want) > 1e-12 {
			t.Errorf("SnapUnits(%v) = %v, want %v", tc.in, got, tc.want)
		}
		if got := round01U(tc.in); math.Abs(got-tc.want) > 1e-12 {
			t.Errorf("round01U(%v) = %v, want %v (implementation unchanged)", tc.in, got, tc.want)
		}
	}
}

// TestDefaultConstraintsClampExtendedDurationMirrorsGoldenSnapStep runs the
// extended-duration rows of the Phase 0 snapStep table (60-240, 15-min
// steps) through the profile helper AND the live literal: both must agree.
// The mirror uses integer-valued rows because ClampExtendedDuration takes an
// int (its only production callers already hold int durations); the 112.5
// tie row in the golden table only applies to snapStep's float64 contract.
func TestDefaultConstraintsClampExtendedDurationMirrorsGoldenSnapStep(t *testing.T) {
	c := DefaultConstraints()
	for _, tc := range []struct {
		val  float64
		want int
	}{
		{100, 105}, {107, 105}, {108, 105},
		{10, 60}, {999, 240},
	} {
		if got := c.ClampExtendedDuration(int(tc.val)); got != tc.want {
			t.Errorf("ClampExtendedDuration(%v) = %d, want %d", tc.val, got, tc.want)
		}
		if got := snapStep(tc.val, 60, 240, 15); got != tc.want {
			t.Errorf("snapStep(%v,60,240,15) = %d, want %d (implementation unchanged)", tc.val, got, tc.want)
		}
	}
}

func TestNewPumpConstraintsWrapsArbitraryProfile(t *testing.T) {
	// Omnipod 5 design defaults (delivery.Omnipod5, plan step 1.4) are
	// data-only: wrapping them must change the accessors but nothing global.
	c := NewPumpConstraints(delivery.Omnipod5())
	if got := c.BolusStepU(); got != 0.05 {
		t.Errorf("BolusStepU() = %v, want 0.05", got)
	}
	if c.AllowRapidDuringExtended() {
		t.Error("AllowRapidDuringExtended() = true for Omnipod5, want false")
	}
	if !c.AutoModeDisablesExtended() {
		t.Error("AutoModeDisablesExtended() = false for Omnipod5, want true")
	}
	if got := c.SiteLifeHours(); got != 72 {
		t.Errorf("SiteLifeHours() = %v, want 72", got)
	}
	if got := c.ExtendedStepMin(); got != 30 {
		t.Errorf("ExtendedStepMin() = %d, want 30", got)
	}
	// DefaultConstraints must be unaffected by wrapping another profile.
	if d := DefaultConstraints(); d.BolusStepU() != 0.1 || d.MaxBolusU() != 30.0 {
		t.Errorf("DefaultConstraints changed after wrapping another profile: %+v", d)
	}
}
