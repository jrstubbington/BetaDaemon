package mpc

import (
	"math"

	"betadaemon/core/solver"
)

// OptimizeBolus runs a 3D grid search to find the optimal split bolus plan
// that minimizes the clinical cost function over the prediction horizon.
func OptimizeBolus(
	initialState solver.BodyState,
	params solver.Parameters,
	history []TimeStep,
	horizonMin int,
	maxBolus float64,
	mealCarbsG float64,
) (BolusPlan, []float64) {
	
	// Pre-fetch the ML predictions (they only depend on historical state)
	expectedMLPoints := horizonMin / 5
	residuals := FetchResiduals(history, expectedMLPoints)

	var bestPlan BolusPlan
	minCost := math.MaxFloat64
	var bestTrajectory []float64

	// Granular delay times (in minutes) for the second wave of the bolus
	// Checking every 15 minutes up to 5 hours (300 minutes)
	delays := []int{15, 30, 45, 60, 75, 90, 105, 120, 135, 150, 165, 180, 195, 210, 225, 240, 255, 270, 285, 300}
	
	// Pre-bolus wait times (in minutes) before eating
	preBoluses := []int{0, 5, 10, 15, 20, 25, 30, 35, 40, 45}

	// Search Total Bolus from 0.0 to maxBolus in 0.1U increments
	for totalBolus := 0.0; totalBolus <= maxBolus; totalBolus += 0.1 {
		
		// Search Split Ratios (Immediate vs Delayed)
		// ratio=1.0 is 100% immediate. ratio=0.5 is 50/50 split.
		for ratio := 0.0; ratio <= 1.0; ratio += 0.1 {
			immediate := totalBolus * ratio
			delayed := totalBolus - immediate

			for _, preBolus := range preBoluses {
				// If it's a 100% immediate bolus, the delay time is irrelevant.
				if ratio == 1.0 {
					plan := BolusPlan{ImmediateUnits: immediate, DelayedUnits: 0, DelayMin: 0, PreBolusMin: preBolus}
					cost, traj := evaluatePlan(plan, initialState, params, horizonMin, residuals, mealCarbsG)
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
					plan := BolusPlan{ImmediateUnits: immediate, DelayedUnits: delayed, DelayMin: delay, PreBolusMin: preBolus}
					cost, traj := evaluatePlan(plan, initialState, params, horizonMin, residuals, mealCarbsG)
					if cost < minCost {
						minCost = cost
						bestPlan = plan
						bestTrajectory = traj
					}
				}
			}
		}
	}

	return bestPlan, bestTrajectory
}

func evaluatePlan(plan BolusPlan, state solver.BodyState, params solver.Parameters, horizonMin int, residuals []float64, mealCarbsG float64) (float64, []float64) {
	// Generate the deterministic physics trajectory for this specific plan
	physicsTrajectory, _ := PredictTrajectory(state, params, plan, horizonMin, mealCarbsG)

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
