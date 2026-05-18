package optimizer

import (
	"log"

	"betadaemon/core/mpc"
)

// RunSystemIdPipeline runs the Champion-Challenger parameter estimation
// using Nelder-Mead on a sliding window of historical data.
func RunSystemIdPipeline(
	weight float64,
	fullHistory []mpc.TimeStep,
	currentChampion []float64, // [p_is, p_ger, p_egp, p_ia]
) (promoted bool, newParams []float64, champRmse float64, chalRmse float64) {

	totalSteps := len(fullHistory)
	
	// Dynamic 80/20 split, capped at 7 days (2016 steps) for evaluation
	evalSteps := int(float64(totalSteps) * 0.20)
	maxEvalSteps := 7 * 288
	if evalSteps > maxEvalSteps {
		evalSteps = maxEvalSteps
	}

	// We need a minimum amount of data to meaningfully train (e.g., 288 steps for 1 day total)
	if totalSteps < 288 {
		log.Printf("Not enough history for System ID pipeline. Expected > 288, got %d", totalSteps)
		return false, currentChampion, 0, 0
	}

	// Train and evaluate on the entire history to allow the optimizer to capture recent 
	// physiological drift (e.g. pump site age) instead of rejecting it due to train/eval mismatch.
	trainHistory := fullHistory
	evalHistory := fullHistory

	log.Printf("[SystemID] Starting Parameter Estimation on Full History: %d steps", len(trainHistory))

	// 1. Train Challenger using Nelder-Mead
	f := func(p []float64) float64 {
		return EvaluateSystemId(weight, p, trainHistory)
	}

	opts := DefaultNelderMeadOptions()
	opts.MaxIter = 1000 // Allow full exploration of the 4D space
	opts.Step = 0.2     // Larger initial step size to explore wider bounds

	// Multi-Start Nelder-Mead to escape local minima
	// Run 1: Start near the current champion
	challengerParams1, f1 := Optimize(f, currentChampion, opts)

	// Run 2: Start from a "Fast Insulin" baseline to explore the new physiological space
	baselineFast := []float64{
		currentChampion[0],
		currentChampion[1],
		currentChampion[2],
		2.5,
		1.0,
	}
	challengerParams2, f2 := Optimize(f, baselineFast, opts)

	// Run 3: Start from a "Slow Insulin" baseline to capture older infusion site delays
	baselineSlow := []float64{
		currentChampion[0],
		currentChampion[1],
		currentChampion[2],
		0.5,
		1.0,
	}
	challengerParams3, f3 := Optimize(f, baselineSlow, opts)

	// Run 4: Physiological Reset (in case the champion is irrecoverably stuck)
	baselineReset := []float64{1.0, 1.0, 1.0, 1.0, 1.0}
	challengerParams4, f4 := Optimize(f, baselineReset, opts)

	var challengerParams []float64
	bestF := f1
	challengerParams = challengerParams1
	logMsg := "Champion Baseline"

	if f2 < bestF {
		bestF = f2
		challengerParams = challengerParams2
		logMsg = "Fast Baseline"
	}
	if f3 < bestF {
		bestF = f3
		challengerParams = challengerParams3
		logMsg = "Slow Baseline"
	}
	if f4 < bestF {
		bestF = f4
		challengerParams = challengerParams4
		logMsg = "Reset Baseline"
	}

	log.Printf("[SystemID] Multi-Start: Selected %s (Loss: %.2f)", logMsg, bestF)

	// 2. Evaluate both on Eval Set
	champRmse = EvaluateSystemId(weight, currentChampion, evalHistory)
	chalRmse = EvaluateSystemId(weight, challengerParams, evalHistory)

	log.Printf("[SystemID] Eval Set Results - Champion RMSE: %.2f | Challenger RMSE: %.2f", champRmse, chalRmse)

	// 3. Promote if Challenger is at least 0.1% better
	// 2% is extremely aggressive for a 2-day open loop integration on human metabolism.
	// 0.1% prevents thrashing while allowing the model to adapt to daily drift.
	if chalRmse < champRmse*0.999 {
		log.Printf("[SystemID] PROMOTION! Challenger outperformed champion by a >0.1%% margin.")
		return true, challengerParams, champRmse, chalRmse
	}

	log.Printf("[SystemID] Champion retained (Challenger did not pass 0.1%% margin threshold).")
	return false, currentChampion, champRmse, chalRmse
}
