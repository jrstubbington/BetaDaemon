package mpc

import (
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/solver"
)

func tunedChampionModel(weight, basal, tsm, startBG float64) *stubbington.StubbingtonModel {
	champParams := []float64{
		1.009, 0.762, 1.008, 1.0, 1.0,
		0.0, 1.0, 1.0, 1.5, 1.0,
		0.01, 0.02, 0.0, 1.0, 0.15,
		1.0, 0.990, 1.0, 0.0, 0.0,
	}
	sm := stubbington.NewStubbingtonModel(weight, 110.0, basal, tsm)
	sm.ApplyTuning(champParams)
	sm.InjectBG(startBG)
	return sm
}

func stubbingtonCOB(sm *stubbington.StubbingtonModel) float64 {
	s := sm.State
	return (s[stubbington.StateQsto1Carb] + s[stubbington.StateQsto1_Antrum] +
		s[stubbington.StateQsto_LipidBound] + s[stubbington.StateQsto2Carb] +
		s[stubbington.StateQstoLiqCarb] + s[stubbington.StateQstoLiq2Carb] +
		s[stubbington.StateQgutCarb]) / 1000.0
}

func TestPredictScheduleFastMatchesPredictTrajectoryFastBitForBit(t *testing.T) {
	cases := []struct {
		name string
		plan BolusPlan
	}{
		{
			name: "prebolus_split",
			plan: BolusPlan{ImmediateUnits: 4.5, DelayedUnits: 3.2, DelayMin: 75, PreBolusMin: 15},
		},
		{
			name: "postbolus_split",
			plan: BolusPlan{ImmediateUnits: 3.0, DelayedUnits: 5.0, DelayMin: 90, PreBolusMin: -10},
		},
		{
			name: "immediate_only",
			plan: BolusPlan{ImmediateUnits: 6.0, DelayedUnits: 0.0, DelayMin: 0, PreBolusMin: 10},
		},
		{
			name: "delayed_only",
			plan: BolusPlan{ImmediateUnits: 0.0, DelayedUnits: 4.0, DelayMin: 120, PreBolusMin: 0},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m1 := tunedChampionModel(81.87, 0.75, 240.0, 130.0)
			m2 := m1.Clone()

			s1 := solver.NewScratchBuffer(stubbington.NumStates)
			s2 := solver.NewScratchBuffer(stubbington.NumStates)

			planTraj := PredictTrajectoryFast(m1, tc.plan, 600, 75.0, 12.0, 25.0, 35.0, 5.0, 60.0, s1)
			schedTraj := PredictScheduleFast(m2, ScheduleFromBolusPlan(tc.plan), 600, 75.0, 12.0, 25.0, 35.0, 5.0, 60.0, s2)

			if len(schedTraj) != len(planTraj) {
				t.Fatalf("length mismatch: got %d, want %d", len(schedTraj), len(planTraj))
			}
			for i := range planTraj {
				if math.Float64bits(schedTraj[i]) != math.Float64bits(planTraj[i]) {
					t.Fatalf("point %d (t=%dm) mismatch: got %.17g (%016x), want %.17g (%016x)",
						i, i*5, schedTraj[i], math.Float64bits(schedTraj[i]), planTraj[i], math.Float64bits(planTraj[i]))
				}
			}
		})
	}
}

func TestPredictScheduleFastExtendedWaveDeliversInsulinSmoothly(t *testing.T) {
	base := tunedChampionModel(81.87, 0.75, 360.0, 140.0)
	scratch := solver.NewScratchBuffer(stubbington.NumStates)

	zeroTraj := PredictScheduleFast(base.Clone(), DoseSchedule{}, 360, 0, 0, 0, 0, 0, 0, scratch)
	waveSched := DoseSchedule{
		ExtendedWaves: []ExtendedWave{{StartMin: 0, DurationMin: 180, TotalUnits: 10.0}},
	}
	if math.Abs(waveSched.TotalUnits()-10.0) > 1e-9 {
		t.Fatalf("wave TotalUnits = %.2f, want 10.0", waveSched.TotalUnits())
	}
	if waveSched.LastDeliveryMin() != 180 {
		t.Fatalf("wave LastDeliveryMin = %d, want 180", waveSched.LastDeliveryMin())
	}

	waveModel := base.Clone().(*stubbington.StubbingtonModel)
	waveTraj := PredictScheduleFast(waveModel, waveSched, 360, 0, 0, 0, 0, 0, 0, scratch)
	if math.Abs(waveModel.BasalRateUHr-0.75) > 1e-9 {
		t.Fatalf("PredictScheduleFast mutated BasalRateUHr: got %.4f, want 0.75", waveModel.BasalRateUHr)
	}

	instantSched := DoseSchedule{Boluses: []DiscreteBolus{{AtMin: 0, Units: 10.0}}}
	instantTraj := PredictScheduleFast(base.Clone(), instantSched, 360, 0, 0, 0, 0, 0, 0, scratch)

	// Wave must lower BG relative to 0U, remain substantially higher in the early 60-min window,
	// reach its nadir strictly later (>30m), and have a gentler peak 5-min drop rate.
	minZero, minWave, minInstant := 999.0, 999.0, 999.0
	nadirIdxWave, nadirIdxInstant := 0, 0
	for i := range zeroTraj {
		if zeroTraj[i] < minZero {
			minZero = zeroTraj[i]
		}
		if waveTraj[i] < minWave {
			minWave = waveTraj[i]
			nadirIdxWave = i
		}
		if instantTraj[i] < minInstant {
			minInstant = instantTraj[i]
			nadirIdxInstant = i
		}
	}
	maxDropWave, maxDropInstant := 0.0, 0.0
	for i := 1; i < len(waveTraj); i++ {
		if d := waveTraj[i-1] - waveTraj[i]; d > maxDropWave {
			maxDropWave = d
		}
		if d := instantTraj[i-1] - instantTraj[i]; d > maxDropInstant {
			maxDropInstant = d
		}
	}
	if minWave >= minZero-20.0 {
		t.Fatalf("expected 10U extended wave to lower BG substantially vs 0U (minWave=%.1f, minZero=%.1f)", minWave, minZero)
	}
	if waveTraj[12] <= instantTraj[12]+30.0 {
		t.Fatalf("expected 180m extended wave at t=60m (%.1f) to stay >30 mg/dL above 10U instant bolus (%.1f)", waveTraj[12], instantTraj[12])
	}
	if nadirIdxWave <= nadirIdxInstant+6 {
		t.Fatalf("expected 180m extended wave nadir (%dm) >30m later than 10U instant bolus nadir (%dm)", nadirIdxWave*5, nadirIdxInstant*5)
	}
	if maxDropWave >= maxDropInstant {
		t.Fatalf("expected 180m extended wave peak 5-min drop (%.2f) to be gentler than 10U instant bolus (%.2f)", maxDropWave, maxDropInstant)
	}
}

type strategyMetrics struct {
	Strategy   string
	TotalDose  float64
	Breakdown  string
	PeakBG     float64
	NadirBG    float64
	TIRPct     float64
	TimeAbove  int
	TimeBelow  int
	RawCost    float64
	SolveMs    int64
}

func computeTrajectoryMetrics(name string, totalDose float64, breakdown string, traj []float64, rawCost float64, elapsed time.Duration) strategyMetrics {
	peak := -math.MaxFloat64
	nadir := math.MaxFloat64
	inRange := 0
	above := 0
	below := 0
	for _, bg := range traj {
		if bg > peak {
			peak = bg
		}
		if bg < nadir {
			nadir = bg
		}
		if bg >= 70.0 && bg <= 180.0 {
			inRange++
		}
		if bg > 180.0 {
			above += 5
		}
		if bg < 70.0 {
			below += 5
		}
	}
	tir := 0.0
	if len(traj) > 0 {
		tir = 100.0 * float64(inRange) / float64(len(traj))
	}
	return strategyMetrics{
		Strategy:  name,
		TotalDose: totalDose,
		Breakdown: breakdown,
		PeakBG:    peak,
		NadirBG:   nadir,
		TIRPct:    tir,
		TimeAbove: above,
		TimeBelow: below,
		RawCost:   rawCost,
		SolveMs:   elapsed.Milliseconds(),
	}
}

func buildScenarioAModel() *stubbington.StubbingtonModel {
	// Start from tuned baseline, inject a recent bolus 15m prior and tune its size via
	// binary search so ODE IOB == 4.28U at t=0, add 50g existing COB, and snap BG = 82 mg/dL.
	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	lo, hi := 4.0, 8.0
	var best *stubbington.StubbingtonModel
	for iter := 0; iter < 16; iter++ {
		mid := 0.5 * (lo + hi)
		sm := tunedChampionModel(81.87, 0.75, 360.0, 110.0)
		sm.AddInsulin(mid)
		for m := 0; m < 15; m++ {
			next := solver.IntegrateFast(float64(m), sm.GetStateVector(), 1.0, sm.EquationsInto, scratch)
			sm.SetStateVector(next)
			sm.AdvanceWallClock(1.0)
		}
		best = sm
		if sm.ComputeIOB() < 4.28 {
			lo = mid
		} else {
			hi = mid
		}
	}
	best.AddMeal(50.0, 4.0, 16.0, 8.0, 2.0, 0.0)
	best.InjectBG(82.0)
	return best
}

func TestCompareBolusStrategies(t *testing.T) {
	const (
		horizonMin = 600
		maxBolus   = 30.0
	)

	scenarios := []struct {
		title   string
		model   *stubbington.StubbingtonModel
		carbs   float64
		sugars  float64
		fat     float64
		protein float64
		fiber   float64
		gi      float64
	}{
		{
			title:   "Scenario A (Tough state — last night's Taco Bell: BG=82, IOB≈4.28U, COB=50g + 204C/81F/56P)",
			model:   buildScenarioAModel(),
			carbs:   204.0,
			fat:     81.0,
			protein: 56.0,
		},
		{
			title:   "Scenario B (Clean state — same Taco Bell: BG=115, IOB=0U, COB=0g + 204C/81F/56P)",
			model:   tunedChampionModel(81.87, 0.75, 360.0, 115.0),
			carbs:   204.0,
			fat:     81.0,
			protein: 56.0,
		},
		{
			title:   "Scenario C (Standard mixed dinner: BG=115, IOB=0U, COB=0g + 75C/25F/35P)",
			model:   tunedChampionModel(81.87, 0.75, 360.0, 115.0),
			carbs:   75.0,
			fat:     25.0,
			protein: 35.0,
		},
	}

	// Verify Scenario A initial conditions match specification closely.
	scenA := scenarios[0].model
	if math.Abs(scenA.GetBG()-82.0) > 1e-6 {
		t.Fatalf("Scenario A starting BG = %.2f, want 82.0", scenA.GetBG())
	}
	if iobA := scenA.ComputeIOB(); math.Abs(iobA-4.28) > 0.15 {
		t.Fatalf("Scenario A starting ODE IOB = %.2fU, want ~4.28U", iobA)
	}
	if cobA := stubbingtonCOB(scenA); math.Abs(cobA-50.0) > 0.5 {
		t.Fatalf("Scenario A starting COB = %.2fg, want 50.0g", cobA)
	}

	history := make([]TimeStep, 24)
	for i := range history {
		history[i] = TimeStep{Timestamp: "2026-12-01T12:00:00Z", BGError: 115.0}
	}

	var report strings.Builder
	for _, sc := range scenarios {
		startBG := sc.model.GetBG()
		startIOB := sc.model.ComputeIOB()
		startCOB := stubbingtonCOB(sc.model)

		// 1. Grid Search (2-Bolus)
		t0 := time.Now()
		gridPlan, gridTraj, _ := OptimizeBolus(sc.model.Clone(), history, horizonMin, maxBolus, sc.carbs, sc.sugars, sc.fat, sc.protein, sc.fiber, sc.gi, false)
		gridElapsed := time.Since(t0)
		gridTotal := gridPlan.ImmediateUnits + gridPlan.DelayedUnits
		gridCost := EvaluateCost(gridTraj, gridTraj, gridTotal)
		gridBreak := fmt.Sprintf("Imm %.1fU (pb=%dm) + Del %.1fU @ +%dm", gridPlan.ImmediateUnits, gridPlan.PreBolusMin, gridPlan.DelayedUnits, gridPlan.DelayMin)
		if gridPlan.DelayedUnits == 0 {
			gridBreak = fmt.Sprintf("Imm %.1fU (pb=%dm)", gridPlan.ImmediateUnits, gridPlan.PreBolusMin)
		}

		// 2. CMA-ES Auto-Safe Split Bolus (4D)
		tSplit := time.Now()
		splitRes := OptimizeBolusSplitCMAES(sc.model.Clone(), history, horizonMin, maxBolus, sc.carbs, sc.sugars, sc.fat, sc.protein, sc.fiber, sc.gi, false)
		splitElapsed := time.Since(tSplit)

		// 3. CMA-ES Pump-Friendly Multi-Wave (7D)
		t1 := time.Now()
		mwRes := OptimizeBolusMultiWaveCMAES(sc.model.Clone(), history, horizonMin, maxBolus, sc.carbs, sc.sugars, sc.fat, sc.protein, sc.fiber, sc.gi, false)
		mwElapsed := time.Since(t1)

		// 4. CMA-ES Full 30-Minute MPC Buckets (11D)
		t2 := time.Now()
		bkRes := OptimizeBolusBucketsCMAES(sc.model.Clone(), history, horizonMin, maxBolus, sc.carbs, sc.sugars, sc.fat, sc.protein, sc.fiber, sc.gi, false)
		bkElapsed := time.Since(t2)

		rows := []strategyMetrics{
			computeTrajectoryMetrics("1. Grid Search (2-Bolus)", gridTotal, gridBreak, gridTraj, gridCost, gridElapsed),
			computeTrajectoryMetrics("2. CMA-ES Split (4D)", splitRes.TotalDose, splitRes.Breakdown, splitRes.Trajectory, splitRes.RawCost, splitElapsed),
			computeTrajectoryMetrics("3. CMA-ES Multi-Wave (7D)", mwRes.TotalDose, mwRes.Breakdown, mwRes.Trajectory, mwRes.RawCost, mwElapsed),
			computeTrajectoryMetrics("4. CMA-ES 30m MPC (11D)", bkRes.TotalDose, bkRes.Breakdown, bkRes.Trajectory, bkRes.RawCost, bkElapsed),
		}

		for _, r := range rows {
			if r.TotalDose < 0 || r.TotalDose > maxBolus+1e-6 {
				t.Fatalf("%s %s exceeded [0, %.1f]: %.2fU", sc.title, r.Strategy, maxBolus, r.TotalDose)
			}
			if math.IsNaN(r.RawCost) || math.IsInf(r.RawCost, 0) {
				t.Fatalf("%s %s produced invalid cost: %v", sc.title, r.Strategy, r.RawCost)
			}
		}
		if len(gridTraj) != 121 || len(splitRes.Trajectory) != 121 || len(mwRes.Trajectory) != 121 || len(bkRes.Trajectory) != 121 {
			t.Fatalf("unexpected trajectory lengths: grid=%d split=%d mw=%d bk=%d (want 121)",
				len(gridTraj), len(splitRes.Trajectory), len(mwRes.Trajectory), len(bkRes.Trajectory))
		}
		if splitElapsed.Milliseconds() >= 1000 {
			if os.Getenv("CI") == "" {
				t.Fatalf("%s 4D Split CMA-ES took %dms (want < 1000ms)", sc.title, splitElapsed.Milliseconds())
			} else {
				t.Logf("CI: skipping strict latency check (elapsed %v, threshold %v)", splitElapsed, 1000*time.Millisecond)
			}
		}
		if len(splitRes.Schedule.ExtendedWaves) != 0 {
			t.Fatalf("%s 4D Split CMA-ES must not emit extended waves", sc.title)
		}
		if strings.HasPrefix(sc.title, "Scenario A") && mwRes.RawCost >= 3673289 {
			t.Fatalf("Scenario A 7D Multi-Wave did not beat 6D baseline (got %.0f, want < 3673289)", mwRes.RawCost)
		}
		if strings.HasPrefix(sc.title, "Scenario B") && mwRes.RawCost > 2190000 {
			t.Fatalf("Scenario B 7D Multi-Wave regressed (got %.0f, want <= 2190000)", mwRes.RawCost)
		}
		// Arm 3a clinical Fiasp timing shifts absolute scenario costs by ~1.5%.
		if strings.HasPrefix(sc.title, "Scenario C") && mwRes.RawCost > 180000 {
			t.Fatalf("Scenario C 7D Multi-Wave regressed (got %.0f, want <= 180000)", mwRes.RawCost)
		}

		fmt.Fprintf(&report, "\n=== %s ===\n", sc.title)
		fmt.Fprintf(&report, "Initial State: BG=%.1f mg/dL | ODE IOB=%.2fU | COB=%.1fg | Meal: %.0fg C, %.0fg F, %.0fg P\n",
			startBG, startIOB, startCOB, sc.carbs, sc.fat, sc.protein)
		fmt.Fprintf(&report, "| %-25s | %-14s | %-55s | %-7s | %-15s | %-12s | %-15s | %-14s | %-12s | %-14s |\n",
			"Strategy", "Total Dose (U)", "Schedule Breakdown", "Peak BG", "Nadir BG (600m)", "TIR 70-180%", "Time >180 (min)", "Time <70 (min)", "Raw Cost", "Solve Time (ms)")
		fmt.Fprintf(&report, "|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|\n",
			strings.Repeat("-", 27), strings.Repeat("-", 16), strings.Repeat("-", 57),
			strings.Repeat("-", 9), strings.Repeat("-", 17), strings.Repeat("-", 14),
			strings.Repeat("-", 17), strings.Repeat("-", 16), strings.Repeat("-", 14), strings.Repeat("-", 16))
		for _, r := range rows {
			fmt.Fprintf(&report, "| %-25s | %14.1f | %-55s | %7.1f | %15.1f | %11.1f%% | %15d | %14d | %12.0f | %14d |\n",
				r.Strategy, r.TotalDose, r.Breakdown, r.PeakBG, r.NadirBG, r.TIRPct, r.TimeAbove, r.TimeBelow, r.RawCost, r.SolveMs)
		}
	}

	t.Log(report.String())
}
