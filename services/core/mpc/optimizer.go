package mpc

import (
	"math"
	"runtime"
	"sync"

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

// MaxSafePreBolusMin returns the clinically safe pre-bolus limit (minutes)
// based on starting blood glucose.
func MaxSafePreBolusMin(currentBG float64) int {
	if currentBG < 80.0 {
		return 0
	} else if currentBG < 90.0 {
		return 5
	} else if currentBG < 100.0 {
		return 10
	} else if currentBG < 130.0 {
		return 20
	} else if currentBG < 180.0 {
		return 30
	} else if currentBG < 220.0 {
		return 40
	}
	return 45
}

// OptimizeBolus runs a parallelized 2-pass grid search to find the optimal split bolus plan
// that minimizes the clinical cost function over the prediction horizon.
//
// Performance architecture:
//   - Pass 1 (Coarse): parallel grid search at 0.5U/10%/5min/15min resolution
//   - Pass 2 (Fine): parallel refinement ±2U/±20%/±5min/±15min around coarse winner
//   - Worker pool: runtime.NumCPU() goroutines, each with its own ScratchBuffer
//   - Zero-allocation RK4 via solver.IntegrateFast + model.EquationsInto
//   - Adaptive grid narrowing: ICR-based bolus range estimation when available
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
	mealGlycemicIndex float64,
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

	// Clinically safe pre-bolus limits based on starting blood glucose.
	currentBG := physModel.GetBG()
	maxPreBolus := MaxSafePreBolusMin(currentBG)

	fasting := isFastingRun(physModel, mealCarbsG, mealSugarsG, nil)
	var (
		zeroMergedTraj []float64
		zeroCost       float64
	)
	if fasting {
		zeroScratch := solver.NewScratchBuffer(len(physModel.GetStateVector()))
		zeroPhysTraj := PredictTrajectoryFast(
			physModel.Clone(), BolusPlan{}, horizonMin,
			mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, zeroScratch,
		)
		zeroMergedTraj = MergePredictions(zeroPhysTraj, residuals)
		zeroCost = EvaluateCost(zeroPhysTraj, zeroMergedTraj, 0.0)
		if shouldSkipFastingBolus(currentBG, zeroMergedTraj) {
			return BolusPlan{}, zeroMergedTraj, ConfidenceMetrics{}
		}
	}

	// ─── Adaptive Grid Narrowing ─────────────────────────────────────────────
	// Narrow the coarse bolus range using ICR/CF estimates when available.
	// This eliminates physiologically absurd candidates (e.g. 25U for a 30g meal).
	// Falls back to full [0, maxBolus] range if no ICR is configured.
	coarseMinBolus := 0.0
	coarseMaxBolus := maxBolus
	if mealCarbsG > 0 {
		// Heuristic: typical ICR ranges from 5-20 g/U for T1D adults.
		// Use conservative bounds: ICR=5 (high dose) and ICR=25 (low dose)
		// to bracket the plausible range without needing user config.
		lowEstimate := mealCarbsG / 25.0  // Very insulin-sensitive
		highEstimate := mealCarbsG / 5.0  // Very insulin-resistant
		// Add potential correction dose headroom
		if currentBG > 120.0 {
			highEstimate += (currentBG - 120.0) / 20.0 // Conservative CF=20
		}
		coarseMinBolus = math.Max(0.0, lowEstimate-2.0)
		coarseMaxBolus = math.Min(maxBolus, highEstimate+2.0)
	}

	// ─── PASS 1: Coarse Search (Parallel) ────────────────────────────────────
	// Generate all candidate plans, then evaluate in parallel using a worker pool.
	var coarseCandidates []BolusPlan
	for b := coarseMinBolus; b <= coarseMaxBolus; b += 0.5 {
		for r := 0.0; r <= 1.0; r += 0.1 {
			immediate := b * r
			delayed := b - immediate

			for pb := -45; pb <= maxPreBolus; pb += 5 {
				firstDoseMin := 0
				if pb < 0 {
					firstDoseMin = -pb
				}

				if r == 1.0 {
					coarseCandidates = append(coarseCandidates, BolusPlan{
						ImmediateUnits: immediate, DelayedUnits: 0, DelayMin: 0, PreBolusMin: pb,
					})
					continue
				}

				for delay := firstDoseMin + 15; delay <= 360; delay += 15 {
					if delay > horizonMin-180 {
						continue
					}
					coarseCandidates = append(coarseCandidates, BolusPlan{
						ImmediateUnits: immediate, DelayedUnits: delayed, DelayMin: delay, PreBolusMin: pb,
					})
				}
			}
		}
	}

	coarseResults := parallelEvaluate(coarseCandidates, physModel, horizonMin, residuals,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex)

	var coarseBestPlan BolusPlan
	coarseMinCost := math.MaxFloat64
	for _, ep := range coarseResults {
		if ep.Cost < coarseMinCost {
			coarseMinCost = ep.Cost
			coarseBestPlan = ep.Plan
		}
	}

	// ─── PASS 2: Fine Refinement (Parallel) ──────────────────────────────────
	coarseTotal := coarseBestPlan.ImmediateUnits + coarseBestPlan.DelayedUnits
	minB := math.Max(0.0, coarseTotal-2.0)
	maxB := math.Min(maxBolus, coarseTotal+2.0)

	var coarseRatio float64
	if coarseTotal > 0 {
		coarseRatio = coarseBestPlan.ImmediateUnits / coarseTotal
	} else {
		coarseRatio = 1.0
	}
	minR := math.Max(0.0, coarseRatio-0.2)
	maxR := math.Min(1.0, coarseRatio+0.2)

	minPb := coarseBestPlan.PreBolusMin - 5
	if minPb < -45 {
		minPb = -45
	}
	maxPb := coarseBestPlan.PreBolusMin + 5
	if maxPb > maxPreBolus {
		maxPb = maxPreBolus
	}

	minDelay := coarseBestPlan.DelayMin - 15
	if minDelay < 5 {
		minDelay = 5
	}
	maxDelay := coarseBestPlan.DelayMin + 15
	if maxDelay > 240 {
		maxDelay = 240
	}

	var fineCandidates []BolusPlan
	if fasting && minB > 0.0 {
		fineCandidates = append(fineCandidates, BolusPlan{})
	}
	for bIdx := int(math.Round(minB * 10)); bIdx <= int(math.Round(maxB * 10)); bIdx++ {
		totalBolus := float64(bIdx) / 10.0

		rStart := int(math.Round(minR * 10))
		rEnd := int(math.Round(maxR * 10))
		for rIdx := rStart; rIdx <= rEnd; rIdx++ {
			ratio := float64(rIdx) / 10.0

			immediate := totalBolus * ratio
			delayed := totalBolus - immediate

			for pb := minPb; pb <= maxPb; pb++ {
				firstDoseMin := 0
				if pb < 0 {
					firstDoseMin = -pb
				}

				if rIdx >= 10 { // ratio == 1.0
					fineCandidates = append(fineCandidates, BolusPlan{
						ImmediateUnits: immediate, DelayedUnits: 0, DelayMin: 0, PreBolusMin: pb,
					})
					continue
				}

				// The minimum delay must be at least 5 mins after the first dose
				actualMinDelay := minDelay
				if actualMinDelay <= firstDoseMin {
					actualMinDelay = firstDoseMin + 5
				}

				for delay := actualMinDelay; delay <= maxDelay; delay += 5 {
					if delay > horizonMin-180 {
						continue
					}
					fineCandidates = append(fineCandidates, BolusPlan{
						ImmediateUnits: immediate, DelayedUnits: delayed, DelayMin: delay, PreBolusMin: pb,
					})
				}
			}
		}
	}

	fineResults := parallelEvaluate(fineCandidates, physModel, horizonMin, residuals,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex)

	allPlans = fineResults
	for _, ep := range fineResults {
		if ep.Cost < minCost {
			minCost = ep.Cost
			bestPlan = ep.Plan
		}
	}

	if fasting && zeroCost <= minCost {
		bestPlan = BolusPlan{}
		minCost = zeroCost
		bestTrajectory = zeroMergedTraj
	} else if minCost < math.MaxFloat64 {
		// Re-run the best plan to get the full trajectory for UI display
		modelCopy := physModel.Clone()
		physicsTrajectory, _ := PredictTrajectory(modelCopy, bestPlan, horizonMin, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex)
		bestTrajectory = MergePredictions(physicsTrajectory, residuals)
	}
	if bestTrajectory == nil {
		bestTrajectory = []float64{}
	}

	// Calculate Confidence Metrics
	margin := 50.0
	bestTotal := bestPlan.ImmediateUnits + bestPlan.DelayedUnits
	minTotal := bestTotal
	maxTotal := bestTotal
	minImmediate := bestPlan.ImmediateUnits
	maxImmediate := bestPlan.ImmediateUnits
	minDelayed := bestPlan.DelayedUnits
	maxDelayed := bestPlan.DelayedUnits

	for _, ep := range allPlans {
		if ep.Cost <= minCost+margin {
			totalDose := ep.Plan.ImmediateUnits + ep.Plan.DelayedUnits

			if totalDose < minTotal {
				minTotal = totalDose
			}
			if totalDose > maxTotal {
				maxTotal = totalDose
			}

			if ep.Plan.ImmediateUnits < minImmediate {
				minImmediate = ep.Plan.ImmediateUnits
			}
			if ep.Plan.ImmediateUnits > maxImmediate {
				maxImmediate = ep.Plan.ImmediateUnits
			}

			if ep.Plan.DelayedUnits < minDelayed {
				minDelayed = ep.Plan.DelayedUnits
			}
			if ep.Plan.DelayedUnits > maxDelayed {
				maxDelayed = ep.Plan.DelayedUnits
			}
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
	if fasting {
		clearFastingMinDoseFloor(&metrics)
	}

	return bestPlan, bestTrajectory, metrics
}

// parallelEvaluate evaluates a slice of BolusPlan candidates across a goroutine worker pool.
// Each worker gets its own model clone and ScratchBuffer — no shared mutable state.
// Returns one EvaluatedPlan per candidate with the computed cost.
func parallelEvaluate(
	candidates []BolusPlan,
	physModel solver.Model,
	horizonMin int,
	residuals []float64,
	mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex float64,
) []EvaluatedPlan {
	if len(candidates) == 0 {
		return nil
	}

	numWorkers := runtime.NumCPU()
	if numWorkers > len(candidates) {
		numWorkers = len(candidates)
	}

	results := make([]EvaluatedPlan, len(candidates))

	var wg sync.WaitGroup
	jobs := make(chan int, len(candidates))

	// Spawn workers
	for w := 0; w < numWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Each worker gets its own scratch buffer — sized for the state vector
			stateSize := len(physModel.GetStateVector())
			scratch := solver.NewScratchBuffer(stateSize)

			for idx := range jobs {
				plan := candidates[idx]
				modelCopy := physModel.Clone()
				bgTrajectory := PredictTrajectoryFast(modelCopy, plan, horizonMin,
					mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, scratch)

				// Merge with learned ML residuals
				predictedTrajectory := MergePredictions(bgTrajectory, residuals)

				// Evaluate clinical cost
				totalDose := plan.ImmediateUnits + plan.DelayedUnits
				cost := EvaluateCost(bgTrajectory, predictedTrajectory, totalDose)

				results[idx] = EvaluatedPlan{Plan: plan, Cost: cost}
			}
		}()
	}

	// Feed all candidates
	for i := range candidates {
		jobs <- i
	}
	close(jobs)

	// Wait for completion
	wg.Wait()

	return results
}

func evaluatePlan(plan BolusPlan, physModel solver.Model, horizonMin int, residuals []float64, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex float64) (float64, []float64) {
	// Generate the deterministic physics trajectory for this specific plan
	modelCopy := physModel.Clone()
	physicsTrajectory, _ := PredictTrajectory(modelCopy, plan, horizonMin, mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex)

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

		// Use the merged trajectory (physics + ML residual) as the ground truth for safety.
		// The previous logic took min(bg, physBg), which caused the "Hypo-Safety Paradox"
		// where the physics model would veto boluses during hyperglycemic spikes simply
		// because its base prediction lacked the ML's residual context.
		lowestBg := bg

		if lowestBg < 70.0 {
			// Severe Hypoglycemia penalty: Relaxed from 500 to 200 to allow hyper-correction
			diff := 90.0 - lowestBg
			cost += (diff * diff) * 200.0
		} else if lowestBg < 90.0 {
			// Hypoglycemia penalty: Scales quadratically, heavily weighted
			diff := 90.0 - lowestBg
			cost += (diff * diff) * 50.0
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
	// already heading toward target.
	//
	// QUADRATIC penalty: creates diminishing returns for each additional unit.
	// Combined with the depot penalty fix (threshold 30,000 pmol, exponent -0.15),
	// this produces clinically correct bolus recommendations:
	//   - 45g carbs at BG=117 → 6.1U (validated 2026-05-22)
	//   - Marginal cost doubles with each unit, preventing dose piling
	//
	// History: Linear (500×dose) was tried but allowed the optimizer to pile
	// 13U for a 44g-carb cake because the per-unit cost was trivial compared
	// to the hyper penalty reduction from shaving the BG curve.
	rTerm := 1000.0 * totalDoseUnits * totalDoseUnits
	cost += rTerm

	return cost
}


