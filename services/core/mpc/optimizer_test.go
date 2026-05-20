package mpc

import (
	"fmt"
	"testing"

	"betadaemon/core/model"
)

func TestOptimizeBolus(t *testing.T) {
	weight := 83.91
	// Fasting BG = 5.5 mmol/L (~99 mg/dL), Fasting Insulin = 10.0 mU/L
	physModel := model.NewHovorkaModel(weight, 5.5, 10.0)
	
	// Simulate a "Pizza Effect" by artificially slowing down carb absorption
	// Default TMaxG is ~40 mins. We'll stretch it to 120 mins.
	physModel.Params.TMaxG = 120.0

	// We'll mock the history. The predictor should fallback to zero residuals
	// since the python service isn't running in this unit test.
	history := make([]TimeStep, 24)
	for i := range history {
		history[i] = TimeStep{
			Timestamp: "2026-05-17T12:00:00Z",
			BGError:   99.0,
		}
	}

	horizonMin := 240 // 4 hours
	maxBolus := 15.0  // 15 Units max

	bestPlan, trajectory, _ := OptimizeBolus(physModel, history, horizonMin, maxBolus, 100.0, 0.0, 0.0, 0.0, 0.0, false)

	fmt.Printf("Optimal Plan found: %.1f U Now, %.1f U at %d mins\n", bestPlan.ImmediateUnits, bestPlan.DelayedUnits, bestPlan.DelayMin)
	fmt.Printf("Final BG at 4 hours: %.1f mg/dL\n", trajectory[len(trajectory)-1])

	if bestPlan.ImmediateUnits == 0.0 && bestPlan.DelayedUnits == 0.0 {
		t.Errorf("Optimizer failed to suggest a bolus for a 100g carb meal! Plan: %+v", bestPlan)
	}

	totalBolus := bestPlan.ImmediateUnits + bestPlan.DelayedUnits
	if totalBolus > maxBolus {
		t.Errorf("Optimizer exceeded safety constraint! Suggested %.1f U, max was %.1f U", totalBolus, maxBolus)
	}

	// The trajectory should end somewhat close to the target range or at least not be wildly hypoglycemic
	finalBG := trajectory[len(trajectory)-1]
	if finalBG < 50.0 {
		t.Errorf("Optimizer suggested a bolus that caused severe hypoglycemia: %.1f mg/dL", finalBG)
	}
}
