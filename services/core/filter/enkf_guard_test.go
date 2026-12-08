package filter

import (
	"testing"
	"time"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

func TestEnKFGuardCatchesLateDelayedWaveNadir(t *testing.T) {
	champParams := []float64{
		1.009, 0.762, 1.008, 1.0, 1.0,
		0.0, 1.0, 1.0, 1.5, 1.0,
		0.01, 0.02, 0.0, 1.0, 0.15,
		1.0, 0.990, 1.0, 0.0, 0.0,
	}
	enkf := NewEnKF(81.87, 0.75, 360.0, 150.0, champParams, false)

	// Delayed bolus at t=340m with 0g carbs: nadir occurs AFTER the 360m cutoff.
	plan := mpc.BolusPlan{
		ImmediateUnits: 0.0,
		DelayedUnits:   8.0,
		DelayMin:       340,
		PreBolusMin:    0,
	}

	// Verify the blind spot: rolling the nominal member to only 360m misses the late hypo nadir.
	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	shortTraj := mpc.PredictScheduleFast(
		enkf.Models[0].Clone(), mpc.ScheduleFromBolusPlan(plan), 360,
		0, 0, 0, 0, 0, 0, scratch,
	)
	shortMin := 999.0
	for _, bg := range shortTraj {
		if bg < shortMin {
			shortMin = bg
		}
	}
	if shortMin <= 80.0 {
		t.Fatalf("expected truncated 360m trajectory to remain >80 mg/dL before late wave peaks, got %.1f", shortMin)
	}

	// Verify GuardHorizonMin extends past lastDeliveryMin + 240 (340 + 240 = 580).
	if got := mpc.GuardHorizonMin(360, mpc.BolusPlanLastDeliveryMin(plan)); got != 580 {
		t.Fatalf("GuardHorizonMin(360, 340) = %d, want 580", got)
	}
	if got := mpc.GuardHorizonMin(600, mpc.BolusPlanLastDeliveryMin(plan)); got != 600 {
		t.Fatalf("GuardHorizonMin(600, 340) = %d, want 600", got)
	}

	// Check where the actual nadir occurs on the full 600m trajectory.
	fullTraj := mpc.PredictScheduleFast(
		enkf.Models[0].Clone(), mpc.ScheduleFromBolusPlan(plan), 600,
		0, 0, 0, 0, 0, 0, scratch,
	)
	fullMin := 999.0
	nadirMin := 0
	for i, bg := range fullTraj {
		if bg < fullMin {
			fullMin = bg
			nadirMin = i * 5
		}
	}
	if nadirMin <= 360 {
		t.Fatalf("expected delayed-wave nadir after 360m (around 450m), got t=%dm (BG=%.1f)", nadirMin, fullMin)
	}

	// Even if a caller passes 360, PredictBolusLowerBound extends via GuardHorizonMin and catches the hypo.
	p10ShortArg, _ := enkf.PredictBolusLowerBound(plan, 360, 0, 0, 0, 0, 0, 0)
	if p10ShortArg >= 70.0 {
		t.Fatalf("expected PredictBolusLowerBound(..., 360) to extend horizon and catch late hypo (<70), got p10=%.1f", p10ShortArg)
	}

	p10FullArg, _ := enkf.PredictBolusLowerBound(plan, 600, 0, 0, 0, 0, 0, 0)
	if p10FullArg >= 70.0 {
		t.Fatalf("expected PredictBolusLowerBound(..., 600) to catch late hypo (<70), got p10=%.1f", p10FullArg)
	}
	t.Logf("360m-truncated nominal min=%.1f | full nadir=%.1f at t=%dm | EnKF p10(360)=%.1f p10(600)=%.1f",
		shortMin, fullMin, nadirMin, p10ShortArg, p10FullArg)
}

func TestEnKFGuardDecoupledBaselineEvaluation(t *testing.T) {
	champParams := []float64{
		1.009, 0.762, 1.008, 1.0, 1.0,
		0.0, 1.0, 1.0, 1.5, 1.0,
		0.01, 0.02, 0.0, 1.0, 0.15,
		1.0, 0.990, 1.0, 0.0, 0.0,
	}

	// 1. Recovering low BG (67 mg/dL) with 22g recent rescue carbs + 77C/19.3F/13P dinner.
	enkfRec := NewEnKF(81.87, 0.75, 360.0, 67.0, champParams, false)
	t0 := time.Date(2026, 12, 7, 20, 0, 0, 0, time.UTC)
	enkfRec.PredictStep(mpc.TimeStep{
		CarbsG:        22.0,
		SugarsG:       22.0,
		GlycemicIndex: 85.0,
		BasalRateUHr:  0.75,
		TimeSinceMeal: 0.0,
	}, t0, 0)
	enkfRec.PredictStep(mpc.TimeStep{
		BasalRateUHr:  0.75,
		TimeSinceMeal: 5.0,
	}, t0.Add(5*time.Minute), 0)
	enkfRec.AssimilateObservation(67.0, "fingerstick")

	zeroRec := enkfRec.ComputeZeroBaseline(nil, 600, 77.0, 0.0, 19.3, 13.0, 0.0, 0.0)
	if !zeroRec.Recovering {
		t.Fatalf("expected 0.0U baseline with 22g rescue carbs + 77g dinner at 67 mg/dL to be Recovering=true (p10Start=%.1f, p10Curve[0..12]=%.1f..%.1f)",
			zeroRec.P10StartBG, zeroRec.P10Curve[0], zeroRec.P10Curve[12])
	}

	safeDelayed := mpc.DoseSchedule{
		Boluses: []mpc.DiscreteBolus{{AtMin: 30, Units: 6.0}},
	}
	safeEval := enkfRec.EvaluateScheduleAgainstBaseline(safeDelayed, zeroRec, 600, 77.0, 0.0, 19.3, 13.0, 0.0, 0.0)
	if safeEval.P10PreRecoveryMaxDrop > 0.5 {
		t.Fatalf("expected moderate delayed 6.0U @ +30m pre-recovery max drop <= 0.5 mg/dL, got %.2f", safeEval.P10PreRecoveryMaxDrop)
	}
	if safeEval.P10PostRecoveryMinBG < 70.0 {
		t.Fatalf("expected moderate delayed 6.0U @ +30m post-recovery p10 >= 70.0 mg/dL, got %.1f", safeEval.P10PostRecoveryMinBG)
	}

	excessDelayed := mpc.DoseSchedule{
		Boluses: []mpc.DiscreteBolus{{AtMin: 30, Units: 18.0}},
	}
	excessEval := enkfRec.EvaluateScheduleAgainstBaseline(excessDelayed, zeroRec, 600, 77.0, 0.0, 19.3, 13.0, 0.0, 0.0)
	if excessEval.P10PostRecoveryMinBG >= 70.0 {
		t.Fatalf("expected excessive delayed 18.0U @ +30m to violate post-recovery floor (<70), got %.1f", excessEval.P10PostRecoveryMinBG)
	}

	// 2. Low BG (67 mg/dL) with 0g carbs: not recovering -> Recovering must be false.
	enkfNoMeal := NewEnKF(81.87, 0.75, 360.0, 67.0, champParams, false)
	enkfNoMeal.AssimilateObservation(67.0, "fingerstick")
	zeroNoMeal := enkfNoMeal.ComputeZeroBaseline(nil, 600, 0, 0, 0, 0, 0, 0)
	if zeroNoMeal.Recovering {
		t.Fatalf("expected Recovering=false at 67 mg/dL with 0g carbs")
	}
	if zeroNoMeal.P10MinBG >= 70.0 {
		t.Fatalf("expected P10MinBG < 70.0 at 67 mg/dL with 0g carbs, got %.1f", zeroNoMeal.P10MinBG)
	}

	// 3. Falling BG with high IOB: 8.0U rapid bolus 25m prior, BG=72 mg/dL, small 15g meal -> still falling (<70), Recovering must be false.
	enkfFalling := NewEnKF(81.87, 0.75, 360.0, 110.0, champParams, false)
	for step := 0; step < 5; step++ {
		activeIns := 0.0
		if step == 0 {
			activeIns = 8.0
		}
		enkfFalling.PredictStep(mpc.TimeStep{
			ActiveInsulin: activeIns,
			BasalRateUHr:  0.75,
			TimeSinceMeal: 360.0,
		}, t0.Add(time.Duration(step*5)*time.Minute), 0)
	}
	enkfFalling.AssimilateObservation(72.0, "fingerstick")
	zeroFalling := enkfFalling.ComputeZeroBaseline(nil, 600, 15.0, 0, 0, 0, 0, 0)
	if zeroFalling.Recovering {
		t.Fatalf("expected Recovering=false under 8.0U high IOB at 72 mg/dL (p10Start=%.1f, p10Curve[12]=%.1f)",
			zeroFalling.P10StartBG, zeroFalling.P10Curve[12])
	}
	if zeroFalling.P10MinBG >= 70.0 {
		t.Fatalf("expected falling high-IOB baseline P10MinBG < 70.0, got %.1f", zeroFalling.P10MinBG)
	}
}
