package main

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/mpc"
)

func TestFastingOptimizeNormalBGAndHyperglycemia(t *testing.T) {
	t.Run("fasting_normal_BG_87_with_0.33U_IOB_returns_0U_and_zero_safe_min", func(t *testing.T) {
		setupTestDB(t)
		invalidateOptCache()
		t.Cleanup(invalidateOptCache)

		seedChampionParamsForSyncTest(t)
		handler := enableCORS(buildAPIMux())

		fixedNow := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
		origNowUTC := nowUTC
		nowUTC = func() time.Time { return fixedNow }
		t.Cleanup(func() { nowUTC = origNowUTC })

		// 0.65U rapid bolus 60m prior produces ~0.67U bolus-attributable model
		// IOB with 0g COB under Arm 3a clinical Fiasp transit (t_max(I) ≈ 44.5
		// min). With the SubQ basal steady-state initializer fix, the EnKF
		// construction-time basal depot is seeded at the true slow effective
		// transit and drains slower under the test-DB pump-suspension history,
		// adding ~0.25U residual that ComputeIOB counts (basal estimate is 0
		// under suspension), so the total reads ~0.92U.
		if err := LogInsulinWithTime(fixedNow.Add(-60*time.Minute), 0.65, "rapid"); err != nil {
			t.Fatalf("LogInsulinWithTime: %v", err)
		}
		if err := LogBGReading(fixedNow.Add(-1*time.Minute), 87.0, "fingerstick", "Manual"); err != nil {
			t.Fatalf("LogBGReading: %v", err)
		}

		for _, mode := range []string{"split_bolus", "extended_wave"} {
			resp := runOptimizeHTTP(t, handler, OptimizeRequest{
				Weight:       81.87,
				CarbsG:       0.0,
				InfusionSite: "Abdomen",
				ModelType:    "stubbington",
				DeliveryMode: mode,
				EnableLSTM:   false,
			})

			if !resp.IsCoherent {
				t.Fatalf("[%s] expected IsCoherent=true, got false (%s)", mode, resp.CoherenceReason)
			}
			if math.Abs(resp.StartingState.BG-87.0) > 2.5 {
				t.Fatalf("[%s] StartingState.BG = %.2f, want ~87.0", mode, resp.StartingState.BG)
			}
			if resp.StartingState.COB > mpc.FastingCOBThresholdG {
				t.Fatalf("[%s] StartingState.COB = %.2fg, want <= %.1fg", mode, resp.StartingState.COB, mpc.FastingCOBThresholdG)
			}
			if resp.StartingState.IOB < 0.55 || resp.StartingState.IOB > 1.05 {
				t.Fatalf("[%s] StartingState.IOB = %.2fU, want ~0.92U (≈0.67U bolus + basal-suspension residual)", mode, resp.StartingState.IOB)
			}
			if resp.DoseSchedule.TotalUnits() != 0 {
				t.Fatalf("[%s] expected 0.0U DoseSchedule, got %.2fU (%s)", mode, resp.DoseSchedule.TotalUnits(), resp.ScheduleBreakdown)
			}
			if resp.BolusPlan.ImmediateUnits != 0 || resp.BolusPlan.DelayedUnits != 0 {
				t.Fatalf("[%s] expected 0.0U BolusPlan, got %+v", mode, resp.BolusPlan)
			}
			if len(resp.DoseSchedule.Boluses) != 0 || len(resp.DoseSchedule.ExtendedWaves) != 0 {
				t.Fatalf("[%s] expected empty boluses/waves, got boluses=%+v waves=%+v",
					mode, resp.DoseSchedule.Boluses, resp.DoseSchedule.ExtendedWaves)
			}
			if resp.ConfidenceMetrics.MinTotalDose != 0 {
				t.Fatalf("[%s] expected Safe Total lower bound 0.0U, got %.2fU", mode, resp.ConfidenceMetrics.MinTotalDose)
			}
			if resp.Stability.SmoothedDose != 0 {
				t.Fatalf("[%s] expected SmoothedDose 0.0U, got %.2fU", mode, resp.Stability.SmoothedDose)
			}
		}
	})

	t.Run("fasting_hyperglycemia_BG_260_produces_correction_bolus", func(t *testing.T) {
		setupTestDB(t)
		invalidateOptCache()
		t.Cleanup(invalidateOptCache)

		seedChampionParamsForSyncTest(t)
		handler := enableCORS(buildAPIMux())

		fixedNow := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
		origNowUTC := nowUTC
		nowUTC = func() time.Time { return fixedNow }
		t.Cleanup(func() { nowUTC = origNowUTC })

		if err := LogBGReading(fixedNow.Add(-2*time.Minute), 260.0, "fingerstick", "Manual"); err != nil {
			t.Fatalf("LogBGReading: %v", err)
		}

		for _, mode := range []string{"split_bolus", "extended_wave"} {
			resp := runOptimizeHTTP(t, handler, OptimizeRequest{
				Weight:       81.87,
				CarbsG:       0.0,
				InfusionSite: "Abdomen",
				ModelType:    "stubbington",
				DeliveryMode: mode,
				EnableLSTM:   false,
			})

			if !resp.IsCoherent {
				t.Fatalf("[%s] expected IsCoherent=true, got false (%s)", mode, resp.CoherenceReason)
			}
			total := resp.DoseSchedule.TotalUnits()
			if total < 1.0 || total > 15.0 {
				t.Fatalf("[%s] expected correction bolus in [1.0, 15.0]U at BG=260, got %.2fU (%s)",
					mode, total, resp.ScheduleBreakdown)
			}
			if resp.ConfidenceMetrics.MinTotalDose != 0 {
				t.Fatalf("[%s] expected Safe Total lower bound 0.0U for fasting correction, got %.2fU",
					mode, resp.ConfidenceMetrics.MinTotalDose)
			}
		}
	})
}
