package filter

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
)

func TestEnKFTrailing72hBGEvolutionAndDisabledNoOp(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	step := mpc.TimeStep{
		Timestamp:     t0.Format(time.RFC3339),
		BasalRateUHr:  1.0,
		TimeSinceMeal: 360.0,
	}

	// Unseeded (0) stays strictly disabled even after assimilating elevated CGM.
	unseeded := NewEnKF(80.0, 1.0, 360.0, 120.0, nil, false)
	for i := 1; i <= 5; i++ {
		ts := t0.Add(time.Duration(i*5) * time.Minute)
		unseeded.PredictStep(step, ts, 0)
		unseeded.AssimilateObservationWithContext(240.0, "cgm", ObservationContext{ObsTime: ts})
	}
	if got := unseeded.PosteriorMeanModel().Trailing72hBG; got != 0.0 {
		t.Fatalf("unseeded EnKF Trailing72hBG = %.6f, want 0.0", got)
	}

	// Seeded EnKF evolves causally on non-sparse CGM observations toward obsBG.
	seeded := NewEnKF(80.0, 1.0, 360.0, 120.0, nil, false)
	seeded.SetTrailing72hBG(220.0)
	cloned := seeded.Clone()
	if got := cloned.PosteriorMeanModel().Trailing72hBG; got != 220.0 {
		t.Fatalf("cloned EnKF Trailing72hBG = %.6f, want 220.0", got)
	}

	// Advance one non-sparse observation at 120 mg/dL.
	ts1 := t0.Add(5 * time.Minute)
	seeded.AssimilateObservationWithContext(120.0, "cgm", ObservationContext{ObsTime: ts1})
	after1 := seeded.PosteriorMeanModel().Trailing72hBG
	want1 := 220.0 + (1.0-math.Exp(-5.0/stubbington.SlowGlucotoxTauMin))*(120.0-220.0)
	if math.Abs(after1-want1) > 1e-6 {
		t.Fatalf("after 1 CGM obs: got %.6f, want %.6f", after1, want1)
	}

	// A sparse-gated update (> 30 min gap) must not apply updateTrailing72hBG.
	tsGap := ts1.Add(2 * time.Hour)
	diag := seeded.AssimilateObservationWithContext(350.0, "cgm", ObservationContext{ObsTime: tsGap})
	if !diag.SparseGated {
		t.Fatalf("expected 2h gap observation to be sparse-gated")
	}
	afterGap := seeded.PosteriorMeanModel().Trailing72hBG
	if math.Abs(afterGap-after1) > 1e-9 {
		t.Fatalf("sparse-gated obs mutated Trailing72hBG: %.6f -> %.6f", after1, afterGap)
	}
}
