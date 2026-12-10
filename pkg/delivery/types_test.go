package delivery

import (
	"math"
	"testing"
)

// round01U is a verbatim copy of mpc.round01U
// (services/core/mpc/cmaes_optimizer.go) used as the oracle for SnapUnits.
func round01U(v float64) float64 {
	r := math.Round(v*10.0) / 10.0
	if r < 0.05 {
		return 0
	}
	return r
}

// snapStep is a verbatim copy of mpc.snapStep
// (services/core/mpc/cmaes_optimizer.go) used as the oracle for
// ClampExtendedDuration.
func snapStep(val, minVal, maxVal, step float64) int {
	if val < minVal {
		val = minVal
	}
	if val > maxVal {
		val = maxVal
	}
	snapped := math.Round(val/step) * step
	if snapped < minVal {
		snapped = minVal
	}
	if snapped > maxVal {
		snapped = maxVal
	}
	return int(math.Round(snapped))
}

// TestDefaultProfileConstants pins DefaultProfile to the exact constants
// used by the current dosing stack.
func TestDefaultProfileConstants(t *testing.T) {
	want := PumpProfile{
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
		ImmediateWindowMin:      20,
		AllowRapidDuringExtended: true,
		SupportsAutoBasal:        true,
		AutoModeDisablesExtended: false,
		SiteLifeHours:            168,
		Formulation:              Formulation{Name: "fiasp", PeakMin: 60, DIAMin: 300},
	}
	if got := DefaultProfile(); got != want {
		t.Errorf("DefaultProfile() = %+v, want %+v", got, want)
	}
}

// TestFiaspFormulation pins the IOB curve parameters used by
// ComputeClinicalIOB call sites today.
func TestFiaspFormulation(t *testing.T) {
	f := Fiasp()
	if f.Name != "fiasp" || f.PeakMin != 60 || f.DIAMin != 300 {
		t.Errorf("Fiasp() = %+v, want {Name:fiasp PeakMin:60 DIAMin:300}", f)
	}
}

// TestSnapUnitsReproducesRound01U pins SnapUnits to the existing round01U
// behavior, including the <0.05 -> 0 floor and the 0.15 -> 0.2 tie. The
// explicit cases mirror the golden vectors in
// services/core/mpc/golden_constraints_test.go; the sweep then verifies
// bit-identity across a dense range.
func TestSnapUnitsReproducesRound01U(t *testing.T) {
	p := DefaultProfile()
	for _, u := range []float64{
		0, 0.049, 0.05, 0.14, 0.15, 1.04, 1.06, 29.96, 6.7, 12.5, 23.9,
		-0.3, -1.5, 0.31, 0.35, 2.675,
	} {
		want := round01U(u)
		if got := p.SnapUnits(u); got != want {
			t.Errorf("SnapUnits(%v) = %v, want round01U(%v) = %v", u, got, u, want)
		}
	}
	for i := -1000; i <= 31000; i++ {
		u := float64(i) * 0.0037 // odd step to hit non-round values
		want := round01U(u)
		if got := p.SnapUnits(u); got != want {
			t.Fatalf("SnapUnits(%v) = %v, want round01U(%v) = %v", u, got, u, want)
		}
	}
}

// TestSnapUnitsFloor verifies sub-half-step doses snap to zero.
func TestSnapUnitsFloor(t *testing.T) {
	p := DefaultProfile()
	for _, u := range []float64{0, 0.01, 0.04, 0.049, 0.0499999} {
		if got := p.SnapUnits(u); got != 0 {
			t.Errorf("SnapUnits(%v) = %v, want 0", u, got)
		}
	}
}

// TestSnapUnitsCoarseStep verifies snapping generalizes to the MDI 0.5 U
// pen step.
func TestSnapUnitsCoarseStep(t *testing.T) {
	mdi := MDI()
	cases := []struct{ in, want float64 }{
		{0.2, 0}, {0.3, 0.5}, {0.7, 0.5}, {0.8, 1}, {1.2, 1}, {2.3, 2.5},
	}
	for _, c := range cases {
		if got := mdi.SnapUnits(c.in); got != c.want {
			t.Errorf("MDI().SnapUnits(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

// TestClampExtendedDuration pins ClampExtendedDuration to the existing
// snapStep(val, 60, 240, 15) behavior for the default profile. The explicit
// cases mirror the golden vectors in
// services/core/mpc/golden_constraints_test.go; the sweep then verifies
// identity across a dense range.
func TestClampExtendedDuration(t *testing.T) {
	p := DefaultProfile()
	cases := []struct{ in, want int }{
		{0, 60}, {10, 60}, {59, 60}, {60, 60}, {67, 60}, {75, 75}, {82, 75},
		{100, 105}, {107, 105}, {108, 105}, {112, 105}, {113, 120},
		{150, 150}, {232, 225}, {240, 240}, {300, 240}, {999, 240},
	}
	for _, c := range cases {
		if got := p.ClampExtendedDuration(c.in); got != c.want {
			t.Errorf("ClampExtendedDuration(%d) = %d, want %d", c.in, got, c.want)
		}
	}
	for d := -100; d <= 400; d++ {
		want := snapStep(float64(d), 60, 240, 15)
		if got := p.ClampExtendedDuration(d); got != want {
			t.Fatalf("ClampExtendedDuration(%d) = %d, want snapStep(%d, 60, 240, 15) = %d", d, got, d, want)
		}
	}
}
