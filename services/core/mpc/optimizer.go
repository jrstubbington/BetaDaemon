package mpc

import (
	"math"

	"betadaemon/core/solver"
)

// ConfidenceMetrics provides statistical boundaries for the recommended bolus calculation.
type ConfidenceMetrics struct {
	MinTotalDose     float64 `json:"min_total_dose"`
	MaxTotalDose     float64 `json:"max_total_dose"`
	MinImmediateDose float64 `json:"min_immediate_dose"`
	MaxImmediateDose float64 `json:"max_immediate_dose"`
	MinDelayedDose   float64 `json:"min_delayed_dose"`
	MaxDelayedDose   float64 `json:"max_delayed_dose"`
}

type EvaluatedPlan struct {
	Plan BolusPlan
	Cost float64
}

// OptimizeBolus runs a 3D grid search to find the optimal split bolus plan
// that minimizes the clinical cost function over the prediction horizon.
func OptimizeBolus(
	physModel solver.Model,
	history []TimeStep,
	horizonMin int,
	maxBolus float64,
	mealCarbsG float64,
	mealSugarsG float64,
	mealFatG float64,
	mealProteinG float64,
	mealFiberG float64,
	enableLSTM bool,
) (BolusPlan, []float64, ConfidenceMetrics) {
	
	// Pre-fetch the ML predictions (they only depend on historical state)
	expectedMLPoints := horizonMin / 5
	var residuals []float64
	if enableLSTM {
		lstmContext := history
		if len(history) > 24 {
			lstmContext = history[len(history)-24:]
		}
		residuals = FetchResiduals(lstmContext, expectedMLPoints)
	}

	var bestPlan BolusPlan
	minCost := math.MaxFloat64
	var bestTrajectory []float64

	var allPlans []EvaluatedPlan

	// Granular delay times (in minutes) for the second wave of the bolus
	// Checking every 15 minutes up to 5 hours (300 minutes)
	delays := []int{15, 30, 45, 60, 75, 90, 105, 120, 135, 150, 165, 180, 195, 210, 225, 240, 255, 270, 285, 300}
	
	// Clinically safe pre-bolus limits based on starting blood glucose.
	// At low BG, even a short pre-bolus risks hypoglycemia before carbs absorb.
	// At moderate BG, a 5-10 min head start meaningfully blunts the postprandial spike.
	// Fiasp PK reference: ~2-4 min onset, peak at ~15-20 min.
	currentBG := physModel.GetBG()
	var maxPreBolus int
	if currentBG < 80.0 {
		maxPreBolus = 0   // genuinely risky — no pre-bolus
	} else if currentBG < 90.0 {
		maxPreBolus = 5   // minimal headroom — only ultra-short pre-bolus
	} else if currentBG < 100.0 {
		maxPreBolus = 10  // moderate headroom — short pre-bolus safe
	} else if currentBG < 130.0 {
		maxPreBolus = 20  // comfortable range — standard pre-bolus
	} else if currentBG < 180.0 {
		maxPreBolus = 30  // elevated — full pre-bolus beneficial
	} else if currentBG < 220.0 {
		maxPreBolus = 40  // high — extended pre-bolus
	} else {
		maxPreBolus = 45  // very high — max pre-bolus to counteract inertia
	}

	var preBoluses []int
	for _, pb := range []int{0, 2, 3, 5, 7, 10, 15, 20, 25, 30, 35, 40, 45} {
		if pb <= maxPreBolus {
			preBoluses = append(preBoluses, pb)
		}
	}

	// Search Total Bolus from 0.0 to maxBolus in 0.1U increments
	maxBolusSteps := int(maxBolus * 10.0)
	for bIdx := 0; bIdx <= maxBolusSteps; bIdx++ {
		totalBolus := float64(bIdx) / 10.0
		
		for rIdx := 0; rIdx <= 10; rIdx++ {
			ratio := float64(rIdx) / 10.0

			immediate := totalBolus * ratio
			delayed := totalBolus - immediate

			for _, preBolus := range preBoluses {
				if rIdx == 10 {
					plan := BolusPlan{ImmediateUnits: immediate, DelayedUnits: 0, DelayMin: 0, PreBolusMin: preBolus}
					cost, traj := evaluatePlan(plan, physModel, horizonMin, residuals, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG)
					allPlans = append(allPlans, EvaluatedPlan{Plan: plan, Cost: cost})
					if cost < minCost {
						minCost = cost
						bestPlan = plan
						bestTrajectory = traj
					}
					continue
				}

				for _, delay := range delays {
					if delay <= preBolus {
						continue
					}
					if delay > horizonMin-180 {
						continue
					}
					plan := BolusPlan{ImmediateUnits: immediate, DelayedUnits: delayed, DelayMin: delay, PreBolusMin: preBolus}
					cost, traj := evaluatePlan(plan, physModel, horizonMin, residuals, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG)
					allPlans = append(allPlans, EvaluatedPlan{Plan: plan, Cost: cost})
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

	// Calculate Confidence Metrics
	// A plan is considered "near optimal" if its cost is within an acceptable margin of the minimum cost.
	// Since evaluateCost heavily penalizes hypoglycemia, a small absolute margin (e.g., +50.0) safely bounds the curve.
	margin := 50.0
	minTotal := maxBolus
	maxTotal := 0.0
	minImmediate := maxBolus
	maxImmediate := 0.0
	minDelayed := maxBolus
	maxDelayed := 0.0

	for _, ep := range allPlans {
		if ep.Cost <= minCost+margin {
			totalDose := ep.Plan.ImmediateUnits + ep.Plan.DelayedUnits
			
			if totalDose < minTotal { minTotal = totalDose }
			if totalDose > maxTotal { maxTotal = totalDose }
			
			if ep.Plan.ImmediateUnits < minImmediate { minImmediate = ep.Plan.ImmediateUnits }
			if ep.Plan.ImmediateUnits > maxImmediate { maxImmediate = ep.Plan.ImmediateUnits }
			
			if ep.Plan.DelayedUnits < minDelayed { minDelayed = ep.Plan.DelayedUnits }
			if ep.Plan.DelayedUnits > maxDelayed { maxDelayed = ep.Plan.DelayedUnits }
		}
	}

	metrics := ConfidenceMetrics{
		MinTotalDose:     minTotal,
		MaxTotalDose:     maxTotal,
		MinImmediateDose: minImmediate,
		MaxImmediateDose: maxImmediate,
		MinDelayedDose:   minDelayed,
		MaxDelayedDose:   maxDelayed,
	}

	return bestPlan, bestTrajectory, metrics
}

func evaluatePlan(plan BolusPlan, physModel solver.Model, horizonMin int, residuals []float64, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG float64) (float64, []float64) {
	// Generate the deterministic physics trajectory for this specific plan
	modelCopy := physModel.Clone()
	physicsTrajectory, _ := PredictTrajectory(modelCopy, plan, horizonMin, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG)

	// Merge with the learned ML residuals
	predictedTrajectory := MergePredictions(physicsTrajectory, residuals)

	// Evaluate the clinical safety and target accuracy cost
	totalDose := plan.ImmediateUnits + plan.DelayedUnits
	cost := EvaluateCost(physicsTrajectory, predictedTrajectory, totalDose)
	return cost, predictedTrajectory
}

// EvaluateCost computes a penalty for a given glucose trajectory and insulin dose.
// Cost parameters:
// - Target range: 90-120 mg/dL
// - Lows (< 90) are heavily penalized (multiplier: 100-500x).
// - Highs (> 120) are moderately penalized (multiplier: 3x).
// - Insulin dose is penalized quadratically (R-term) to prefer minimum effective dosing.
// Safety rule: Hypoglycemia is penalized if it occurs in EITHER the physics or merged trajectory.
func EvaluateCost(physicsTrajectory []float64, mergedTrajectory []float64, totalDoseUnits float64) float64 {
	cost := 0.0
	for i := 0; i < len(mergedTrajectory); i++ {
		bg := mergedTrajectory[i]
		physBg := physicsTrajectory[i]
		
		// Take the worst-case (lowest) BG for safety checks
		lowestBg := bg
		if physBg < bg {
			lowestBg = physBg
		}

		if lowestBg < 70.0 {
			// Severe Hypoglycemia penalty: Extreme weight to force optimizer to 0 bolus
			diff := 90.0 - lowestBg
			cost += (diff * diff) * 500.0
		} else if lowestBg < 90.0 {
			// Hypoglycemia penalty: Scales quadratically, heavily weighted
			diff := 90.0 - lowestBg
			cost += (diff * diff) * 100.0
		} else if bg > 120.0 {
			// Hyperglycemia penalty: moderate weight to discourage over-correction.
			// The 3x multiplier balances against the 100-500x hypo penalties
			// so the optimizer doesn't recommend dangerously large boluses.
			diff := bg - 120.0
			cost += (diff * diff) * 3.0
		}
	}

	// R-term: Insulin dose penalty (control effort regularization).
	// Without this, the optimizer has no cost for using insulin — it will always
	// prefer more insulin to shave marginal time above 120, even when BG is
	// already heading toward target. This quadratic penalty ensures the optimizer
	// chooses the MINIMUM dose needed for good glycemic control.
	// Scaling: 200 × dose² means 1U costs 200, 5U costs 5000, 15U costs 45000.
	// This makes a 1U correction "cheap" but a 15U correction very expensive
	// unless the glucose trajectory justifies it.
	cost += 200.0 * totalDoseUnits * totalDoseUnits

	return cost
}
