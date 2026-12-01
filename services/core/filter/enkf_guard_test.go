package filter

import (
	"testing"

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

	// Delayed bolus at t=300m with 0g carbs: nadir occurs around t=450m, AFTER the old 360m cutoff.
	plan := mpc.BolusPlan{
		ImmediateUnits: 0.0,
		DelayedUnits:   8.0,
		DelayMin:       300,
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

	// Verify GuardHorizonMin extends past lastDeliveryMin + 240 (300 + 240 = 540).
	if got := mpc.GuardHorizonMin(360, mpc.BolusPlanLastDeliveryMin(plan)); got != 540 {
		t.Fatalf("GuardHorizonMin(360, 300) = %d, want 540", got)
	}
	if got := mpc.GuardHorizonMin(600, mpc.BolusPlanLastDeliveryMin(plan)); got != 600 {
		t.Fatalf("GuardHorizonMin(600, 300) = %d, want 600", got)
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
