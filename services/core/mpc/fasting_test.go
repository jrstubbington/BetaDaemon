package mpc

import (
	"math"
	"testing"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/solver"
)

// buildFastingModelWithIOB constructs a tuned Stubbington model with 0g COB,
// exact startBG, and ComputeIOB() ≈ targetIOB via a small prior bolus.
func buildFastingModelWithIOB(startBG, targetIOB, basalRate float64) *stubbington.StubbingtonModel {
	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	lo, hi := 0.1, 3.0
	var best *stubbington.StubbingtonModel
	for iter := 0; iter < 20; iter++ {
		mid := 0.5 * (lo + hi)
		sm := tunedChampionModel(81.87, basalRate, 360.0, 110.0)
		sm.AddInsulin(mid)
		for m := 0; m < 15; m++ {
			next := solver.IntegrateFast(float64(m), sm.GetStateVector(), 1.0, sm.EquationsInto, scratch)
			sm.SetStateVector(next)
			sm.AdvanceWallClock(1.0)
		}
		best = sm
		if sm.ComputeIOB() < targetIOB {
			lo = mid
		} else {
			hi = mid
		}
	}
	best.InjectBG(startBG)
	return best
}

func assertZeroBolusSchedule(t *testing.T, label string, res CMAESBolusResult) {
	t.Helper()
	if res.TotalDose != 0 || res.Schedule.TotalUnits() != 0 {
		t.Fatalf("%s: expected 0.0U total dose, got TotalDose=%.2f Schedule.TotalUnits=%.2f (%s)",
			label, res.TotalDose, res.Schedule.TotalUnits(), res.Breakdown)
	}
	if res.Plan.ImmediateUnits != 0 || res.Plan.DelayedUnits != 0 {
		t.Fatalf("%s: expected 0.0U plan, got %+v", label, res.Plan)
	}
	if len(res.Schedule.Boluses) != 0 {
		t.Fatalf("%s: expected no discrete boluses, got %+v", label, res.Schedule.Boluses)
	}
	if len(res.Schedule.ExtendedWaves) != 0 {
		t.Fatalf("%s: expected no extended waves, got %+v", label, res.Schedule.ExtendedWaves)
	}
	if res.Metrics.MinTotalDose != 0 {
		t.Fatalf("%s: expected Safe Total lower bound 0.0U, got MinTotalDose=%.2f", label, res.Metrics.MinTotalDose)
	}
	if res.Metrics.MinImmediateDose != 0 || res.Metrics.MinDelayedDose != 0 {
		t.Fatalf("%s: expected zero min immediate/delayed bounds, got %+v", label, res.Metrics)
	}
}

func TestFastingNormalBGZeroBolus(t *testing.T) {
	const (
		horizonMin = 600
		maxBolus   = 30.0
	)
	history := make([]TimeStep, 24)
	for i := range history {
		history[i] = TimeStep{Timestamp: "2026-12-01T12:00:00Z", BGError: 87.0}
	}

	cases := []struct {
		name      string
		basalRate float64
		egpOffset float64
	}{
		{name: "baseline_fasting_0.33U_IOB", basalRate: 0.75, egpOffset: 0.0},
		{name: "mild_late_drift_0.33U_IOB", basalRate: 0.75, egpOffset: 0.12},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			baseModel := buildFastingModelWithIOB(87.0, 0.33, tc.basalRate)
			baseModel.SetEGPOffset(tc.egpOffset)

			if math.Abs(baseModel.GetBG()-87.0) > 1e-6 {
				t.Fatalf("starting BG = %.2f, want 87.0", baseModel.GetBG())
			}
			if cob := ModelCOBG(baseModel); cob > 1e-6 {
				t.Fatalf("starting COB = %.4fg, want 0g", cob)
			}
			if iob := baseModel.ComputeIOB(); math.Abs(iob-0.33) > 0.03 {
				t.Fatalf("starting IOB = %.3fU, want ~0.33U", iob)
			}

			// 1. Auto-Safe Split (4D CMA-ES)
			splitRes := OptimizeBolusSplitCMAES(baseModel.Clone(), history, horizonMin, maxBolus, 0, 0, 0, 0, 0, 0, false)
			assertZeroBolusSchedule(t, "SplitCMAES", splitRes)

			// 2. Extended Wave (7D MultiWave CMA-ES)
			mwRes := OptimizeBolusMultiWaveCMAES(baseModel.Clone(), history, horizonMin, maxBolus, 0, 0, 0, 0, 0, 0, false)
			assertZeroBolusSchedule(t, "MultiWaveCMAES", mwRes)

			// 3. 30-Minute MPC Buckets (11D CMA-ES)
			bkRes := OptimizeBolusBucketsCMAES(baseModel.Clone(), history, horizonMin, maxBolus, 0, 0, 0, 0, 0, 0, false)
			assertZeroBolusSchedule(t, "BucketsCMAES", bkRes)

			// 4. Legacy 2-Pass Grid Search
			gridPlan, _, gridMetrics := OptimizeBolus(baseModel.Clone(), history, horizonMin, maxBolus, 0, 0, 0, 0, 0, 0, false)
			if gridPlan.ImmediateUnits != 0 || gridPlan.DelayedUnits != 0 {
				t.Fatalf("Grid OptimizeBolus: expected 0.0U, got %+v", gridPlan)
			}
			if gridMetrics.MinTotalDose != 0 || gridMetrics.MinImmediateDose != 0 || gridMetrics.MinDelayedDose != 0 {
				t.Fatalf("Grid OptimizeBolus: expected zero min bounds, got %+v", gridMetrics)
			}
		})
	}
}

func TestFastingResidualCOBWithinThreshold(t *testing.T) {
	const (
		horizonMin = 600
		maxBolus   = 30.0
	)
	history := make([]TimeStep, 24)
	for i := range history {
		history[i] = TimeStep{Timestamp: "2026-12-01T12:00:00Z", BGError: 95.0}
	}

	sm := tunedChampionModel(81.87, 0.75, 360.0, 95.0)
	sm.AddMeal(4.0, 0.0, 0.0, 0.0, 0.0, 0.0) // 4.0g COB <= 5.0g fasting threshold
	sm.InjectBG(95.0)

	if cob := ModelCOBG(sm); cob <= 3.5 || cob > FastingCOBThresholdG {
		t.Fatalf("unexpected residual COB = %.2fg", cob)
	}

	splitRes := OptimizeBolusSplitCMAES(sm.Clone(), history, horizonMin, maxBolus, 0, 0, 0, 0, 0, 0, false)
	assertZeroBolusSchedule(t, "ResidualCOB SplitCMAES", splitRes)

	mwRes := OptimizeBolusMultiWaveCMAES(sm.Clone(), history, horizonMin, maxBolus, 0, 0, 0, 0, 0, 0, false)
	assertZeroBolusSchedule(t, "ResidualCOB MultiWaveCMAES", mwRes)
}

func TestFastingHyperglycemiaCorrection(t *testing.T) {
	const (
		horizonMin = 600
		maxBolus   = 30.0
	)
	history := make([]TimeStep, 24)
	for i := range history {
		history[i] = TimeStep{Timestamp: "2026-12-01T12:00:00Z", BGError: 260.0}
	}

	baseModel := tunedChampionModel(81.87, 0.75, 360.0, 260.0)
	if cob := ModelCOBG(baseModel); cob > 1e-6 {
		t.Fatalf("starting COB = %.4fg, want 0g", cob)
	}

	checkCorrection := func(label string, total float64, traj []float64, metrics ConfidenceMetrics) {
		t.Helper()
		if total < 1.0 || total > 15.0 {
			t.Fatalf("%s: expected correction bolus in [1.0, 15.0]U for BG=260, got %.2fU", label, total)
		}
		if metrics.MinTotalDose != 0 {
			t.Fatalf("%s: expected Safe Total lower bound 0.0U during fasting run, got %.2fU", label, metrics.MinTotalDose)
		}
		if len(traj) == 0 {
			t.Fatalf("%s: empty trajectory", label)
		}
		nadir := math.MaxFloat64
		for _, bg := range traj {
			if bg < nadir {
				nadir = bg
			}
		}
		endBG := traj[len(traj)-1]
		if nadir < 65.0 {
			t.Fatalf("%s: correction caused severe hypo nadir=%.1f mg/dL", label, nadir)
		}
		if endBG >= 180.0 {
			t.Fatalf("%s: correction failed to bring end BG below 180 mg/dL (got %.1f)", label, endBG)
		}
	}

	splitRes := OptimizeBolusSplitCMAES(baseModel.Clone(), history, horizonMin, maxBolus, 0, 0, 0, 0, 0, 0, false)
	checkCorrection("SplitCMAES", splitRes.TotalDose, splitRes.Trajectory, splitRes.Metrics)

	mwRes := OptimizeBolusMultiWaveCMAES(baseModel.Clone(), history, horizonMin, maxBolus, 0, 0, 0, 0, 0, 0, false)
	checkCorrection("MultiWaveCMAES", mwRes.TotalDose, mwRes.Trajectory, mwRes.Metrics)

	gridPlan, gridTraj, gridMetrics := OptimizeBolus(baseModel.Clone(), history, horizonMin, maxBolus, 0, 0, 0, 0, 0, 0, false)
	checkCorrection("Grid", gridPlan.ImmediateUnits+gridPlan.DelayedUnits, gridTraj, gridMetrics)
}

func TestShouldSkipFastingBolusEdgeCases(t *testing.T) {
	makeLinearTraj := func(start, end float64, steps int) []float64 {
		traj := make([]float64, steps)
		for i := 0; i < steps; i++ {
			frac := float64(i) / float64(steps-1)
			traj[i] = start + frac*(end-start)
		}
		return traj
	}

	cases := []struct {
		name      string
		currentBG float64
		traj      []float64
		wantSkip  bool
	}{
		{
			name:      "in_range_band_87_to_135",
			currentBG: 87.0,
			traj:      makeLinearTraj(87.0, 135.0, 121),
			wantSkip:  true,
		},
		{
			name:      "low_nadir_below_75_with_peak_under_140",
			currentBG: 85.0,
			traj:      makeLinearTraj(85.0, 68.0, 121),
			wantSkip:  true,
		},
		{
			name:      "low_normal_87_with_late_drift_above_140",
			currentBG: 87.0,
			traj:      makeLinearTraj(87.0, 152.0, 121), // +0.108 mg/dL/min, nearPeak ~106.5
			wantSkip:  true,
		},
		{
			name:      "low_normal_95_with_steep_near_term_spike",
			currentBG: 95.0,
			traj:      makeLinearTraj(95.0, 220.0, 37), // +3.47 mg/dL over 5m -> >= 1.0 mg/dL/min & nearPeak 220
			wantSkip:  false,
		},
		{
			name:      "hyperglycemia_260_flat",
			currentBG: 260.0,
			traj:      makeLinearTraj(260.0, 250.0, 121),
			wantSkip:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldSkipFastingBolus(tc.currentBG, tc.traj); got != tc.wantSkip {
				t.Fatalf("shouldSkipFastingBolus(%.1f, ...) = %v, want %v", tc.currentBG, got, tc.wantSkip)
			}
		})
	}
}
