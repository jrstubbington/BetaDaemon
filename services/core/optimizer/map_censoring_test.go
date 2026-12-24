package optimizer

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/mpc"
)

func TestCensorDexcomPred(t *testing.T) {
	tests := []struct {
		name     string
		pred     float64
		obs      float64
		wantDiff float64
	}{
		{"right_censored_400_exact", 400.0, 400.0, 0.0},
		{"right_censored_400_above", 650.0, 400.0, 0.0},
		{"right_censored_401_exact", 401.0, 401.0, 0.0},
		{"right_censored_401_above", 740.0, 401.0, 0.0},
		{"right_censored_401_pred_400", 400.0, 401.0, 0.0},
		{"right_censored_400_under", 350.0, 400.0, -50.0},
		{"right_censored_401_under", 350.0, 401.0, -51.0},
		{"left_censored_40_exact", 40.0, 40.0, 0.0},
		{"left_censored_40_below", 25.0, 40.0, 0.0},
		{"left_censored_40_over", 65.0, 40.0, 25.0},
		{"interior_high_over", 420.0, 399.0, 21.0},
		{"interior_high_under", 360.0, 399.0, -39.0},
		{"interior_mid_over", 175.0, 150.0, 25.0},
		{"interior_low_under", 35.0, 41.0, -6.0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scored := CensorDexcomPred(tc.pred, tc.obs)
			gotDiff := scored - tc.obs
			if math.Abs(gotDiff-tc.wantDiff) > 1e-9 {
				t.Errorf("CensorDexcomPred(pred=%v, obs=%v) - obs = %v, want %v", tc.pred, tc.obs, gotDiff, tc.wantDiff)
			}
		})
	}
}

func TestComputeMAPObjectiveLossDexcomCensoring(t *testing.T) {
	t.Run("all_clipped_zero_error", func(t *testing.T) {
		actuals := []float64{400.0, 401.0, 401.0, 40.0, 38.0}
		preds := []float64{520.0, 680.0, 400.0, 25.0, 20.0}
		totalLoss, rmse, rateMAE, obsCount := ComputeMAPObjectiveLoss(preds, actuals, DerivativeLossWeight)
		if obsCount != len(actuals) {
			t.Fatalf("obsCount = %d, want %d", obsCount, len(actuals))
		}
		if rmse != 0.0 || totalLoss != 0.0 || rateMAE != 0.0 {
			t.Errorf("expected zero loss/rmse/rateMAE on censored points, got totalLoss=%v rmse=%v rateMAE=%v", totalLoss, rmse, rateMAE)
		}
	})

	t.Run("crossing_boundary_retains_full_error", func(t *testing.T) {
		actuals := []float64{401.0, 40.0}
		preds := []float64{340.0, 90.0}
		_, rmse, _, obsCount := ComputeMAPObjectiveLoss(preds, actuals, 0.0)
		wantRMSE := math.Sqrt(((340.0-401.0)*(340.0-401.0) + (90.0-40.0)*(90.0-40.0)) / 2.0)
		if obsCount != 2 {
			t.Fatalf("obsCount = %d, want 2", obsCount)
		}
		if math.Abs(rmse-wantRMSE) > 1e-9 {
			t.Errorf("rmse = %.6f, want %.6f", rmse, wantRMSE)
		}
	})
}

func TestEvaluateStubbingtonWindowsLossDexcomCensoring(t *testing.T) {
	baseTime := time.Date(2026, 12, 22, 22, 0, 0, 0, time.UTC)
	makeSteps := func(start time.Time, n int, bg float64, carbsPerStep float64) []mpc.TimeStep {
		steps := make([]mpc.TimeStep, n)
		for i := range steps {
			ts := start.Add(time.Duration(i*5) * time.Minute).Format(time.RFC3339)
			steps[i] = mpc.TimeStep{
				Timestamp:     ts,
				BGError:       bg,
				HasBG:         true,
				BGSource:      "cgm",
				BasalRateUHr:  0.8,
				TimeSinceMeal: float64(i * 5),
				CarbsG:        carbsPerStep,
				GlycemicIndex: 75,
			}
		}
		return steps
	}

	params := DefaultStubbingtonParams()
	weight := 80.0

	// Context ends pegged at 401 after a large unbolused carb load so model BG rises > 450.
	ctx := makeSteps(baseTime, 24, 401.0, 12.0)
	evalClipped := makeSteps(baseTime.Add(24*5*time.Minute), 12, 401.0, 8.0)
	evalInterior := makeSteps(baseTime.Add(24*5*time.Minute), 12, 350.0, 8.0)

	lossClipped, rmseClipped, _, obsClipped := evaluateStubbingtonWindowsLossWithConfig(
		weight, params, []CalibrationWindow{{Context: ctx, Eval: evalClipped}}, nil, false, nil, DerivativeLossWeight, 0, AutoBasalConfig{},
	)
	if obsClipped != 12 {
		t.Fatalf("obsClipped = %d, want 12", obsClipped)
	}
	if rmseClipped != 0.0 || lossClipped != 0.0 {
		t.Errorf("expected zero loss/rmse when pred >= 400 against 401 actuals, got loss=%v rmse=%v", lossClipped, rmseClipped)
	}

	// Verify interior actuals (350) are fully penalized when pred stays well above 400.
	lossInterior, rmseInterior, _, obsInterior := evaluateStubbingtonWindowsLossWithConfig(
		weight, params, []CalibrationWindow{{Context: ctx, Eval: evalInterior}}, nil, false, nil, DerivativeLossWeight, 0, AutoBasalConfig{},
	)
	if obsInterior != 12 {
		t.Fatalf("obsInterior = %d, want 12", obsInterior)
	}
	if rmseInterior < 50.0 || lossInterior <= 0.0 {
		t.Errorf("expected substantial error when pred > 400 against 350 actuals, got loss=%v rmse=%v", lossInterior, rmseInterior)
	}
}
