package main

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/mpc"
)

func maxSlice(vals []float64) float64 {
	m := -math.MaxFloat64
	for _, v := range vals {
		if v > m {
			m = v
		}
	}
	return m
}

func TestHypoGuardrailDecouplesImmediateVsDelayedSplit(t *testing.T) {
	t.Run("recovering_67_with_rescue_carbs_and_77C_dinner_allows_delayed_split", func(t *testing.T) {
		for _, streamMode := range []string{"fingerstick", "cgm"} {
			t.Run(streamMode, func(t *testing.T) {
				setupTestDB(t)
				invalidateOptCache()
				t.Cleanup(invalidateOptCache)
				seedChampionParamsForSyncTest(t)

				fixedNow := time.Date(2026, 12, 7, 19, 30, 0, 0, time.UTC)
				origNowUTC := nowUTC
				nowUTC = func() time.Time { return fixedNow }
				t.Cleanup(func() { nowUTC = origNowUTC })

				// Recent 22g fast rescue carbs 10m prior.
				if err := LogMealWithTime(fixedNow.Add(-10*time.Minute), "Rescue Carbs", 22.0, 0.0, 0.0, 22.0, 0.0, 85); err != nil {
					t.Fatalf("LogMealWithTime(rescue): %v", err)
				}
				if streamMode == "fingerstick" {
					if err := LogBGReading(fixedNow.Add(-1*time.Minute), 67.0, "fingerstick", "Manual"); err != nil {
						t.Fatalf("LogBGReading(fingerstick): %v", err)
					}
				} else {
					for i := 12; i >= 1; i-- {
						ts := fixedNow.Add(-time.Duration(i*5) * time.Minute)
						bg := 78.0 - float64(12-i)*1.0
						if i <= 2 {
							bg = 67.0
						}
						if err := LogBGReading(ts, bg, "cgm", "FortyFiveDown"); err != nil {
							t.Fatalf("LogBGReading(cgm i=%d): %v", i, err)
						}
					}
				}

				// 0.0U baseline trajectory for comparison.
				zeroResp, err := RunOptimization(OptimizeRequest{
					Weight:       81.87,
					CarbsG:       77.0,
					FatG:         19.3,
					ProteinG:     13.0,
					InfusionSite: "Abdomen",
					ModelType:    "stubbington",
					DeliveryMode: "split_bolus",
					SimulateOnly: true,
					ManualBolus:  0.0,
					EnableLSTM:   false,
				})
				if err != nil {
					t.Fatalf("RunOptimization(0U baseline): %v", err)
				}
				zeroPeak := maxSlice(zeroResp.BgCurve)

				// Auto-Safe Split recommendation.
				invalidateOptCache()
				resp, err := RunOptimization(OptimizeRequest{
					Weight:       81.87,
					CarbsG:       77.0,
					FatG:         19.3,
					ProteinG:     13.0,
					InfusionSite: "Abdomen",
					ModelType:    "stubbington",
					DeliveryMode: "split_bolus",
					EnableLSTM:   false,
				})
				if err != nil {
					t.Fatalf("RunOptimization(split_bolus): %v", err)
				}
				if !resp.IsCoherent {
					t.Fatalf("[%s] expected IsCoherent=true, got false (%s)", streamMode, resp.CoherenceReason)
				}

				// Post-hypo hard floor (supersedes the older delayed-split expectation):
				// a <70 mg/dL reading within 180 min with BG <100 holds the bolus at 0 U.
				if g := resp.PostHypoGuard; g != nil && g.Active && g.Held {
					if resp.DoseSchedule.TotalUnits() != 0 {
						t.Errorf("[%s] post-hypo hold must recommend 0 U, got %.2f", streamMode, resp.DoseSchedule.TotalUnits())
					}
					return
				}

				// (a) Immediate bolus remains strictly guarded; no pre-recovery drop or early crash vs 0U baseline.
				if resp.BolusPlan.ImmediateUnits != 0 || resp.DoseSchedule.ImmediateUnits() != 0 {
					t.Errorf("[%s] expected immediate bolus clamped to 0.0U at BG=67, got plan=%+v sched=%+v (%s)",
						streamMode, resp.BolusPlan, resp.DoseSchedule, resp.ScheduleBreakdown)
				}
				for i := 0; i <= 6 && i < len(resp.BgCurve) && i < len(zeroResp.BgCurve); i++ {
					drop := zeroResp.BgCurve[i] - resp.BgCurve[i]
					if (i <= 4 || zeroResp.BgCurve[i] < 80.0) && drop > 0.5 {
						t.Errorf("[%s] early pre-recovery drop at t=%dm: opt=%.1f vs 0U=%.1f (drop=%.2f > 0.5)",
							streamMode, i*5, resp.BgCurve[i], zeroResp.BgCurve[i], drop)
					}
					if resp.BgCurve[i] < resp.BgCurve[0]-1.0 {
						t.Errorf("[%s] early crash below start at t=%dm: opt=%.1f < start=%.1f",
							streamMode, i*5, resp.BgCurve[i], resp.BgCurve[0])
					}
				}

				// (b) Delayed split is non-zero and prevents post-meal >300 runaway.
				if resp.BolusPlan.DelayedUnits < 2.0 {
					t.Errorf("[%s] expected substantial non-zero delayed split (>=2.0U) for 77g dinner, got %.2fU (plan=%+v, breakdown=%s)",
						streamMode, resp.BolusPlan.DelayedUnits, resp.BolusPlan, resp.ScheduleBreakdown)
				}
				if resp.BolusPlan.DelayMin < mpc.ImmediateBolusWindowMin {
					t.Errorf("[%s] expected delayed split DelayMin >= %dm, got %dm",
						streamMode, mpc.ImmediateBolusWindowMin, resp.BolusPlan.DelayMin)
				}
				optPeak := maxSlice(resp.BgCurve)
				if optPeak >= 280.0 {
					t.Errorf("[%s] expected predicted peak < 280 mg/dL, got %.1f (0U peak=%.1f, plan=%+v)",
						streamMode, optPeak, zeroPeak, resp.BolusPlan)
				}
				if zeroPeak-optPeak < 50.0 {
					t.Errorf("[%s] expected delayed split to cut post-meal peak by >=50 mg/dL (0U=%.1f -> opt=%.1f)",
						streamMode, zeroPeak, optPeak)
				}
				if resp.ConfidenceMetrics.MaxTotalDose < resp.DoseSchedule.TotalUnits()-0.05 {
					t.Errorf("[%s] Safe Total max (%.2fU) crushed below recommended total (%.2fU)",
						streamMode, resp.ConfidenceMetrics.MaxTotalDose, resp.DoseSchedule.TotalUnits())
				}

				// (c) Post-recovery trajectory stays >= 70 mg/dL.
				recIdx := -1
				for i, bg := range zeroResp.BgCurve {
					if bg >= 75.0 {
						recIdx = i
						break
					}
				}
				if recIdx < 0 {
					t.Fatalf("[%s] 0U baseline never recovered >= 75 mg/dL (peak=%.1f)", streamMode, zeroPeak)
				}
				postRecMin := math.MaxFloat64
				for i := recIdx; i < len(resp.BgCurve); i++ {
					if resp.BgCurve[i] < postRecMin {
						postRecMin = resp.BgCurve[i]
					}
				}
				if postRecMin < 70.0 {
					t.Errorf("[%s] post-recovery trajectory dropped below hypo floor (<70): min=%.1f", streamMode, postRecMin)
				}

				t.Logf("[%s] 0U peak=%.1f | opt peak=%.1f | postRecMin=%.1f | plan Imm=%.1fU Del=%.1fU @ +%dm | SafeTotal=%.1f-%.1fU (%s)",
					streamMode, zeroPeak, optPeak, postRecMin,
					resp.BolusPlan.ImmediateUnits, resp.BolusPlan.DelayedUnits, resp.BolusPlan.DelayMin,
					resp.ConfidenceMetrics.MinTotalDose, resp.ConfidenceMetrics.MaxTotalDose, resp.ScheduleBreakdown)
			})
		}
	})

	t.Run("low_bg_67_with_no_meal_or_small_snack_clamps_to_zero", func(t *testing.T) {
		for _, carbs := range []float64{0.0, 10.0} {
			setupTestDB(t)
			invalidateOptCache()
			t.Cleanup(invalidateOptCache)
			seedChampionParamsForSyncTest(t)

			fixedNow := time.Date(2026, 12, 7, 19, 30, 0, 0, time.UTC)
			origNowUTC := nowUTC
			nowUTC = func() time.Time { return fixedNow }
			t.Cleanup(func() { nowUTC = origNowUTC })

			if err := LogBGReading(fixedNow.Add(-1*time.Minute), 67.0, "fingerstick", "Manual"); err != nil {
				t.Fatalf("LogBGReading: %v", err)
			}

			resp, err := RunOptimization(OptimizeRequest{
				Weight:       81.87,
				CarbsG:       carbs,
				InfusionSite: "Abdomen",
				ModelType:    "stubbington",
				DeliveryMode: "split_bolus",
				EnableLSTM:   false,
			})
			if err != nil {
				t.Fatalf("RunOptimization(carbs=%.0f): %v", carbs, err)
			}
			if resp.DoseSchedule.TotalUnits() != 0 || resp.BolusPlan.ImmediateUnits != 0 || resp.BolusPlan.DelayedUnits != 0 {
				t.Errorf("carbs=%.0fg at BG=67: expected 0.0U total bolus, got sched=%.2fU plan=%+v (%s)",
					carbs, resp.DoseSchedule.TotalUnits(), resp.BolusPlan, resp.ScheduleBreakdown)
			}
		}
	})

	t.Run("falling_bg_with_high_iob_clamps_safely", func(t *testing.T) {
		setupTestDB(t)
		invalidateOptCache()
		t.Cleanup(invalidateOptCache)
		seedChampionParamsForSyncTest(t)

		fixedNow := time.Date(2026, 12, 7, 19, 30, 0, 0, time.UTC)
		origNowUTC := nowUTC
		nowUTC = func() time.Time { return fixedNow }
		t.Cleanup(func() { nowUTC = origNowUTC })

		if err := LogInsulinWithTime(fixedNow.Add(-25*time.Minute), 6.0, "rapid"); err != nil {
			t.Fatalf("LogInsulinWithTime: %v", err)
		}
		if err := LogBGReading(fixedNow.Add(-1*time.Minute), 72.0, "fingerstick", "Manual"); err != nil {
			t.Fatalf("LogBGReading: %v", err)
		}

		resp, err := RunOptimization(OptimizeRequest{
			Weight:       81.87,
			CarbsG:       30.0,
			InfusionSite: "Abdomen",
			ModelType:    "stubbington",
			DeliveryMode: "split_bolus",
			EnableLSTM:   false,
		})
		if err != nil {
			t.Fatalf("RunOptimization: %v", err)
		}
		if resp.DoseSchedule.TotalUnits() > 0.1 {
			t.Errorf("falling BG=72 with 6.0U recent bolus + 30g meal: expected clamped <=0.1U, got %.2fU (%s)",
				resp.DoseSchedule.TotalUnits(), resp.ScheduleBreakdown)
		}
	})

	t.Run("summarizeScheduleToBolusPlan_delayed_only_roundtrip", func(t *testing.T) {
		sched := mpc.DoseSchedule{
			MealStartMin: 0,
			Boluses:      []mpc.DiscreteBolus{{AtMin: 30, Units: 6.0}},
		}
		plan := summarizeScheduleToBolusPlan(sched, "split_bolus")
		if plan.ImmediateUnits != 0 || math.Abs(plan.DelayedUnits-6.0) > 1e-9 || plan.DelayMin != 30 || plan.PreBolusMin != 0 {
			t.Fatalf("summarizeScheduleToBolusPlan = %+v, want Imm=0 Del=6.0 Delay=30 PreBolus=0", plan)
		}
	})
}
