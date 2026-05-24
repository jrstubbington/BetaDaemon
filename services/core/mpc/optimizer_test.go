package mpc

import (
	"fmt"
	"testing"

	"betadaemon/core/model"
)

func TestOptimizeBolus(t *testing.T) {
	weight := 81.87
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

	bestPlan, trajectory, _ := OptimizeBolus(physModel, history, horizonMin, maxBolus, 100.0, 0.0, 0.0, 0.0, 0.0, 0.0, false)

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

// TestOptimizeBolusDeterminism verifies that the parallel optimizer produces
// identical results across multiple runs. This catches any race conditions
// from the goroutine worker pool.
func TestOptimizeBolusDeterminism(t *testing.T) {
	weight := 81.87
	physModel := model.NewHovorkaModel(weight, 5.5, 10.0)
	physModel.Params.TMaxG = 120.0

	history := make([]TimeStep, 24)
	for i := range history {
		history[i] = TimeStep{
			Timestamp: "2026-05-17T12:00:00Z",
			BGError:   99.0,
		}
	}

	horizonMin := 240
	maxBolus := 15.0

	// Run 5 times and verify identical results
	var firstPlan BolusPlan
	var firstCost float64
	for run := 0; run < 5; run++ {
		plan, traj, _ := OptimizeBolus(physModel, history, horizonMin, maxBolus, 100.0, 0.0, 0.0, 0.0, 0.0, 0.0, false)
		totalDose := plan.ImmediateUnits + plan.DelayedUnits

		// Compute cost from trajectory for comparison
		physicsModel := physModel.Clone()
		physicsTraj, _ := PredictTrajectory(physicsModel, plan, horizonMin, 100.0, 0.0, 0.0, 0.0, 0.0, 0.0)
		cost := EvaluateCost(physicsTraj, traj, totalDose)

		if run == 0 {
			firstPlan = plan
			firstCost = cost
		} else {
			if plan.ImmediateUnits != firstPlan.ImmediateUnits ||
				plan.DelayedUnits != firstPlan.DelayedUnits ||
				plan.DelayMin != firstPlan.DelayMin ||
				plan.PreBolusMin != firstPlan.PreBolusMin {
				t.Errorf("Run %d produced different plan: %+v vs %+v", run, plan, firstPlan)
			}
			if cost != firstCost {
				t.Errorf("Run %d produced different cost: %.4f vs %.4f", run, cost, firstCost)
			}
		}
	}
}

// TestClonePreservesFeatures verifies that UvaPadovaModel.Clone() correctly
// copies the Features (FeatureFlags) field. This was a bug where Clone()
// produced models with all-false flags, disabling all Stubbington extensions.
func TestClonePreservesFeatures(t *testing.T) {
	weight := 81.87
	uvaModel := model.NewUvaPadovaModel(weight, 110.0, 1.0, 180.0)

	features := uvaModel.Features
	if !features.NiacinamideVasodilation {
		t.Fatal("Original model should have NiacinamideVasodilation enabled")
	}
	if !features.GlucagonResponse {
		t.Fatal("Original model should have GlucagonResponse enabled")
	}
	if !features.CircadianInsulinSens {
		t.Fatal("Original model should have CircadianInsulinSens enabled")
	}

	cloned := uvaModel.Clone()
	clonedUva := cloned.(*model.UvaPadovaModel)

	// Verify ALL feature flags are preserved
	if clonedUva.Features != features {
		t.Errorf("Clone() did not preserve Features!\nOriginal: %+v\nCloned:   %+v", features, clonedUva.Features)
	}

	// Verify TEF state is preserved
	uvaModel.TEFGut = 42.0
	uvaModel.TEFActive = 7.5
	cloned2 := uvaModel.Clone()
	clonedUva2 := cloned2.(*model.UvaPadovaModel)
	if clonedUva2.TEFGut != 42.0 {
		t.Errorf("Clone() did not preserve TEFGut: got %.1f, want 42.0", clonedUva2.TEFGut)
	}
	if clonedUva2.TEFActive != 7.5 {
		t.Errorf("Clone() did not preserve TEFActive: got %.1f, want 7.5", clonedUva2.TEFActive)
	}

	// Verify CurrentMealKcal is preserved
	uvaModel.CurrentMealKcal = 500.0
	cloned3 := uvaModel.Clone()
	clonedUva3 := cloned3.(*model.UvaPadovaModel)
	if clonedUva3.CurrentMealKcal != 500.0 {
		t.Errorf("Clone() did not preserve CurrentMealKcal: got %.1f, want 500.0", clonedUva3.CurrentMealKcal)
	}
}

// BenchmarkOptimizeBolus measures the wall-clock time for a full MPC optimization.
// This is the primary performance metric — target is sub-2s on a Ryzen 9800X3D.
func BenchmarkOptimizeBolus(b *testing.B) {
	weight := 81.87
	physModel := model.NewHovorkaModel(weight, 5.5, 10.0)
	physModel.Params.TMaxG = 120.0

	history := make([]TimeStep, 24)
	for i := range history {
		history[i] = TimeStep{
			Timestamp: "2026-05-17T12:00:00Z",
			BGError:   99.0,
		}
	}

	horizonMin := 600
	maxBolus := 30.0

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		OptimizeBolus(physModel, history, horizonMin, maxBolus, 45.0, 10.0, 15.0, 20.0, 3.0, 0.0, false)
	}
}

// BenchmarkOptimizeBolusUVA measures wall-clock time for the full 26-state
// Stubbington-Padova model — the actual production model used for bolus decisions.
func BenchmarkOptimizeBolusUVA(b *testing.B) {
	weight := 81.87
	uvaModel := model.NewUvaPadovaModel(weight, 110.0, 1.0, 180.0)

	history := make([]TimeStep, 24)
	for i := range history {
		history[i] = TimeStep{
			Timestamp: "2026-05-17T12:00:00Z",
			BGError:   110.0,
		}
	}

	horizonMin := 600
	maxBolus := 30.0

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		OptimizeBolus(uvaModel, history, horizonMin, maxBolus, 45.0, 10.0, 15.0, 20.0, 3.0, 55.0, false)
	}
}
