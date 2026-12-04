package mpc

import (
	"math"
	"testing"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/solver"
)

// TestPredictScheduleTrajectoryPlasmaSampling verifies the fingerstick-mode
// (plasma) trajectory variant: identical dynamics and state vectors as the
// interstitial variant, but the BG curve samples StateGp/VG (GetPlasmaBG)
// instead of the lagged interstitial StateGcgm (GetBG).
func TestPredictScheduleTrajectoryPlasmaSampling(t *testing.T) {
	base := stubbington.NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	base.InjectBG(150.0)

	sched := ScheduleFromBolusPlan(BolusPlan{ImmediateUnits: 4.0})

	interstitial, interStates := PredictScheduleTrajectory(base.Clone(), sched, 180, 40.0, 8.0, 12.0, 30.0, 0.0, 55.0)
	plasma, plasmaStates := PredictScheduleTrajectoryPlasma(base.Clone(), sched, 180, 40.0, 8.0, 12.0, 30.0, 0.0, 55.0)

	if len(interstitial) == 0 || len(plasma) != len(interstitial) {
		t.Fatalf("trajectory length mismatch: interstitial=%d plasma=%d", len(interstitial), len(plasma))
	}
	if len(plasmaStates) != len(interStates) {
		t.Fatalf("state vector count mismatch: interstitial=%d plasma=%d", len(interStates), len(plasmaStates))
	}

	vg := base.Params.VG
	diverged := false
	for i := range plasma {
		// Identical dynamics: both sampling variants must return identical states.
		for j := range plasmaStates[i] {
			if math.Abs(plasmaStates[i][j]-interStates[i][j]) > 1e-9 {
				t.Fatalf("step %d: state %d diverged between sampling variants (%g vs %g)", i, j, plasmaStates[i][j], interStates[i][j])
			}
		}
		// Plasma curve samples StateGp/VG; interstitial curve samples StateGcgm.
		if math.Abs(plasma[i]-plasmaStates[i][stubbington.StateGp]/vg) > 1e-9 {
			t.Errorf("step %d: plasma curve %.6f != StateGp/VG %.6f", i, plasma[i], plasmaStates[i][stubbington.StateGp]/vg)
		}
		if math.Abs(interstitial[i]-interStates[i][stubbington.StateGcgm]) > 1e-9 {
			t.Errorf("step %d: interstitial curve %.6f != StateGcgm %.6f", i, interstitial[i], interStates[i][stubbington.StateGcgm])
		}
		if math.Abs(plasma[i]-interstitial[i]) > 0.1 {
			diverged = true
		}
	}
	if !diverged {
		t.Errorf("expected plasma and interstitial sampling to diverge under TauCGM lag during a meal+bolus transition")
	}
}

// TestCMAESFingerstickModeTrajectorySamplesPlasma verifies that with
// OptimizationContext.UsePlasmaBG (fingerstick mode), the returned
// CMAESBolusResult.Trajectory is a plasma-sampled rollout of the winning
// schedule rather than an interstitial GetBG() rollout.
func TestCMAESFingerstickModeTrajectorySamplesPlasma(t *testing.T) {
	base := stubbington.NewStubbingtonModel(81.87, 110.0, 1.05, 360.0)
	base.InjectBG(145.0)

	history := make([]TimeStep, 24) // only feeds LSTM residuals, disabled here
	optCtx := &OptimizationContext{
		EstLowBG:           125.0,
		ActiveIOB:          0.0,
		BGSlopeMgDlMin:      0.0,
		MinutesSinceLastBG: 5.0,
		UsePlasmaBG:        true,
		CVaRLambda:         0.65,
	}

	res := OptimizeBolusSplitCMAESWithContext(
		base.Clone(), history, 600, 15.0, 60.0, 8.0, 20.0, 0.0, 0.0, 55.0,
		false, nil, optCtx,
	)

	scratch := solver.NewScratchBuffer(len(base.GetStateVector()))
	wantTraj := PredictScheduleFastPlasma(
		base.Clone(), res.Schedule, 600, 60.0, 8.0, 20.0, 0.0, 0.0, 55.0, scratch,
	)
	if len(res.Trajectory) != len(wantTraj) {
		t.Fatalf("trajectory length %d != plasma rollout %d", len(res.Trajectory), len(wantTraj))
	}
	maxDelta := 0.0
	for i := range wantTraj {
		if d := math.Abs(res.Trajectory[i] - wantTraj[i]); d > maxDelta {
			maxDelta = d
		}
	}
	if maxDelta > 1e-9 {
		t.Errorf("CMAESBolusResult.Trajectory does not match plasma sampling (max delta %.6f mg/dL); interstitial GetBG was used in fingerstick mode", maxDelta)
	}
}
