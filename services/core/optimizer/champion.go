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

	// Split data: train history is the oldest portion, eval history is the most recent.
	// Note: FetchExtendedHistoryFromDB returns oldest-first.
	trainHistory := fullHistory[:totalSteps-evalSteps]
	evalHistory := fullHistory[totalSteps-evalSteps:]

	log.Printf("[SystemID] Starting Parameter Estimation. Train Size: %d steps, Eval Size: %d steps", len(trainHistory), len(evalHistory))

	// 1. Train Challenger using Nelder-Mead
	f := func(p []float64) float64 {
		return EvaluateSystemId(weight, p, trainHistory)
	}

	opts := DefaultNelderMeadOptions()
	opts.MaxIter = 100 // Cap iterations to limit background CPU load

	// Initialize search near the current champion
	challengerParams, _ := Optimize(f, currentChampion, opts)

	// 2. Evaluate both on Eval Set
	champRmse = EvaluateSystemId(weight, currentChampion, evalHistory)
	chalRmse = EvaluateSystemId(weight, challengerParams, evalHistory)

	log.Printf("[SystemID] Eval Set Results - Champion RMSE: %.2f | Challenger RMSE: %.2f", champRmse, chalRmse)

	// 3. Promote if Challenger is at least 0.5% better
	// 2% is extremely aggressive for a 2-day open loop integration on human metabolism.
	// 0.5% prevents thrashing while allowing the model to adapt to daily drift.
	if chalRmse < champRmse*0.995 {
		log.Printf("[SystemID] PROMOTION! Challenger outperformed champion by a >0.5%% margin.")
		return true, challengerParams, champRmse, chalRmse
	}

	log.Printf("[SystemID] Champion retained (Challenger did not pass 0.5%% margin threshold).")
	return false, currentChampion, champRmse, chalRmse
}
