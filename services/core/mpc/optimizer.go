package mpc

import (
	"math"

	"betadaemon/core/solver"
)

// OptimizeBolus runs a 3D grid search to find the optimal split bolus plan
// that minimizes the clinical cost function over the prediction horizon.
func OptimizeBolus(
	physModel solver.Model,
	history []TimeStep,
	horizonMin int,
	maxBolus float64,
	mealCarbsG float64,
	enableLSTM bool,
) (BolusPlan, []float64) {
	
	// Pre-fetch the ML predictions (they only depend on historical state)
	expectedMLPoints := horizonMin / 5
	var residuals []float64
	if enableLSTM {
		residuals = FetchResiduals(history, expectedMLPoints)
	}

	var bestPlan BolusPlan
	minCost := math.MaxFloat64
	var bestTrajectory []float64

	// Granular delay times (in minutes) for the second wave of the bolus
	// Checking every 15 minutes up to 5 hours (300 minutes)
	delays := []int{15, 30, 45, 60, 75, 90, 105, 120, 135, 150, 165, 180, 195, 210, 225, 240, 255, 270, 285, 300}
	
	// Clinically safe pre-bolus limits based on starting blood glucose.
	// If starting glucose is low or near-normal, waiting 45 minutes after a large bolus
	// is extremely dangerous in the real world due to rapid-acting insulin onset,
	// even if the model's delayed subcutaneous absorption compartments don't fully capture it.
	currentBG := physModel.GetBG()
	var maxPreBolus int
	if currentBG < 100.0 {
		maxPreBolus = 0
	} else if currentBG < 130.0 {
		maxPreBolus = 15
	} else if currentBG < 180.0 {
		maxPreBolus = 30
	} else if currentBG < 220.0 {
		maxPreBolus = 40
	} else {
		maxPreBolus = 45
	}

	var preBoluses []int
	for _, pb := range []int{0, 5, 10, 15, 20, 25, 30, 35, 40, 45} {
		if pb <= maxPreBolus {
			preBoluses = append(preBoluses, pb)
		}
	}

	// Search Total Bolus from 0.0 to maxBolus in 0.1U increments using integer loop to avoid floating-point drift
	maxBolusSteps := int(maxBolus * 10.0)
	for bIdx := 0; bIdx <= maxBolusSteps; bIdx++ {
		totalBolus := float64(bIdx) / 10.0
		
		// Search Split Ratios (Immediate vs Delayed)
		// ratio=1.0 is 100% immediate. ratio=0.5 is 50/50 split.
		for rIdx := 0; rIdx <= 10; rIdx++ {
			ratio := float64(rIdx) / 10.0

			// We now allow split/delayed correction boluses even if mealCarbsG == 0.
			// This is critical when the LSTM predicts a large future rise (e.g., dawn phenomenon) 
			// but an immediate bolus would cause near-term hypoglycemia.

			immediate := totalBolus * ratio
			delayed := totalBolus - immediate

			for _, preBolus := range preBoluses {
				// If it's a 100% immediate bolus, the delay time is irrelevant.
				if rIdx == 10 {
					plan := BolusPlan{ImmediateUnits: immediate, DelayedUnits: 0, DelayMin: 0, PreBolusMin: preBolus}
					cost, traj := evaluatePlan(plan, physModel, horizonMin, residuals, mealCarbsG)
					if cost < minCost {
						minCost = cost
						bestPlan = plan
						bestTrajectory = traj
					}
					continue
				}

				// If it's a split bolus, evaluate across all granular delay times
				for _, delay := range delays {
					// Don't evaluate delay times that are shorter than the pre-bolus time
					// since the dual-wave is usually to cover the tail end of the meal
					if delay <= preBolus {
						continue
					}
					// Safety Horizon Constraint: Any scheduled delayed bolus must have at least 180 minutes (3 hours)
					// of prediction horizon remaining. This ensures the optimizer evaluates the full peak and tail
					// of the delayed dose within the horizon, preventing "horizon-gaming" exploits.
					if delay > horizonMin-180 {
						continue
					}
					plan := BolusPlan{ImmediateUnits: immediate, DelayedUnits: delayed, DelayMin: delay, PreBolusMin: preBolus}
					cost, traj := evaluatePlan(plan, physModel, horizonMin, residuals, mealCarbsG)
					if cost < minCost {
						minCost = cost
						bestPlan = plan
						bestTrajectory = traj
					}
				}
			}
		}
	}

	if bestTrajectory == nil {
		bestTrajectory = []float64{}
	}

	return bestPlan, bestTrajectory
}

func evaluatePlan(plan BolusPlan, physModel solver.Model, horizonMin int, residuals []float64, mealCarbsG float64) (float64, []float64) {
	// Generate the deterministic physics trajectory for this specific plan
	modelCopy := physModel.Clone()
	physicsTrajectory, _ := PredictTrajectory(modelCopy, plan, horizonMin, mealCarbsG)

	// Merge with the learned ML residuals
	predictedTrajectory := MergePredictions(physicsTrajectory, residuals)

	// Evaluate the clinical safety and target accuracy cost
	cost := EvaluateCost(predictedTrajectory)
	return cost, predictedTrajectory
}

// EvaluateCost computes a penalty for a given glucose trajectory.
// Cost parameters:
// - Target range: 90-120 mg/dL
// - Lows (< 90) are heavily penalized (multiplier: 20x).
// - Highs (> 120) are moderately penalized (multiplier: 1x).
func EvaluateCost(trajectory []float64) float64 {
	cost := 0.0
	for _, bg := range trajectory {
		if bg < 70.0 {
			// Severe Hypoglycemia penalty: Extreme weight to force optimizer to 0 bolus
			diff := 90.0 - bg
			cost += (diff * diff) * 500.0
		} else if bg < 90.0 {
			// Hypoglycemia penalty: Scales quadratically, heavily weighted
			diff := 90.0 - bg
			cost += (diff * diff) * 100.0
		} else if bg > 120.0 {
			// Hyperglycemia penalty: Scales quadratically, lightly weighted
			diff := bg - 120.0
			cost += (diff * diff) * 1.0
		}
	}
	return cost
}
