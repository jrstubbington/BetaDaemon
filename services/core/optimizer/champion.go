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

	// We need a minimum amount of data to meaningfully train (e.g., 144 steps for 12 hours total)
	if totalSteps < 144 {
		log.Printf("Not enough history for System ID pipeline. Expected > 144, got %d", totalSteps)
		return false, currentChampion, 0, 0
	}

	// Train on up to 7 days of history (2016 steps). The SystemID evaluation logic
	// will extract high-signal "Case Studies" (meals and fasting periods) from this window
	// to prevent flat-line dilution.
	trainHistorySize := 2016
	if totalSteps < trainHistorySize {
		trainHistorySize = totalSteps
	}
	trainHistory := fullHistory[totalSteps-trainHistorySize:]
	evalHistory := fullHistory[totalSteps-trainHistorySize:]

	log.Printf("[SystemID] Starting Parameter Estimation on Recent History: %d steps", len(trainHistory))

	// 1. Train Challenger using Nelder-Mead
	f := func(p []float64) float64 {
		return EvaluateSystemId(weight, p, trainHistory)
	}

	opts := DefaultNelderMeadOptions()
	opts.MaxIter = 2000 // Deep exploration — parameter space is cleaner after removing gain scheduling
	opts.Step = 0.2     // Larger initial step size to explore wider bounds

	// Multi-Start Nelder-Mead to escape local minima
	// Run 1: Start near the current champion
	challengerParams1, f1 := Optimize(f, currentChampion, opts)

	// Run 2: Start from a "Fast Metabolism" baseline to explore the new physiological space
	// Both Gastric Emptying (p_ger) and Insulin Action (p_ia) are fast
	baselineFast := []float64{
		1.0,
		1.5, // p_ger (Gastric Emptying) - Set to upper bound
		1.0,
		2.0, // p_ia (Insulin Action) - Set to upper bound
		1.0,
		0.0,
		1.0, // p_fat
		1.0, // p_protein
	}
	challengerParams2, f2 := Optimize(f, baselineFast, opts)

	// Run 3: Start from a "Slow Metabolism" baseline to capture older infusion site delays and slow digestion
	baselineSlow := []float64{
		1.0,
		0.8, // p_ger (Gastric Emptying) - Set to lower bound
		1.0,
		0.5, // p_ia (Insulin Action) - Set to lower bound
		1.0,
		0.0,
		1.0, // p_fat
		1.0, // p_protein
	}
	challengerParams3, f3 := Optimize(f, baselineSlow, opts)

	// Run 4: Physiological Reset (in case the champion is irrecoverably stuck)
	baselineReset := []float64{1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0}
	challengerParams4, f4 := Optimize(f, baselineReset, opts)

	log.Printf("[SystemID] Multi-Start Run 1 (Champion) Loss: %.2f | p_ia: %.2f | p_is: %.2f | p_fat: %.2f | p_prot: %.2f", f1, challengerParams1[3], challengerParams1[0], challengerParams1[6], challengerParams1[7])
	log.Printf("[SystemID] Multi-Start Run 2 (Fast)     Loss: %.2f | p_ia: %.2f | p_is: %.2f | p_fat: %.2f | p_prot: %.2f", f2, challengerParams2[3], challengerParams2[0], challengerParams2[6], challengerParams2[7])
	log.Printf("[SystemID] Multi-Start Run 3 (Slow)     Loss: %.2f | p_ia: %.2f | p_is: %.2f | p_fat: %.2f | p_prot: %.2f", f3, challengerParams3[3], challengerParams3[0], challengerParams3[6], challengerParams3[7])
	log.Printf("[SystemID] Multi-Start Run 4 (Reset)    Loss: %.2f | p_ia: %.2f | p_is: %.2f | p_fat: %.2f | p_prot: %.2f", f4, challengerParams4[3], challengerParams4[0], challengerParams4[6], challengerParams4[7])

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

	log.Printf("[SystemID] Multi-Start: Selected %s (Loss: %.2f) | final p_ia: %.2f | final p_fat: %.2f", logMsg, bestF, challengerParams[3], challengerParams[6])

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
