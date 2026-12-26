package mpc

import (
	"math"

	"betadaemon/core/model"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/solver"
)

const (
	// FastingCOBThresholdG is the maximum onboard carbohydrate mass (grams)
	// considered a fasting / zero-carb state.
	FastingCOBThresholdG = 5.0

	// FastingNoActionPeakMaxBG is the upper bound of the safe no-action BG band
	// when simulating a 0.0U baseline during a fasting run.
	FastingNoActionPeakMaxBG = 140.0

	// FastingNoActionNadirMinBG is the lower bound of the safe no-action BG band
	// when simulating a 0.0U baseline during a fasting run.
	FastingNoActionNadirMinBG = 75.0

	// FastingLowNormalCurrentBG is the current BG threshold below which a fasting
	// run returns 0.0U unless a strong near-term upward spike is predicted.
	FastingLowNormalCurrentBG = 110.0

	// FastingNearTermWindowMin defines the near-term horizon (minutes) used to
	// distinguish an active upward spike from late minor basal/EGP drift.
	FastingNearTermWindowMin = 180

	// FastingSpikePeakBG is the near-term peak threshold indicating a true spike
	// even when starting BG is below FastingLowNormalCurrentBG.
	FastingSpikePeakBG = 160.0

	// FastingSpikeRateMgDlPerMin is the 30-minute rate of rise threshold
	// (mg/dL per min) indicating a strong near-term upward spike.
	FastingSpikeRateMgDlPerMin = 1.0
)

// ModelCOBG returns the remaining carbohydrates on board (grams) in physModel.
func ModelCOBG(physModel solver.Model) float64 {
	if physModel == nil {
		return 0
	}
	s := physModel.GetStateVector()
	switch physModel.(type) {
	case *stubbington.StubbingtonModel:
		if len(s) <= stubbington.StateQsto_LipidBound {
			return 0
		}
		cobMg := s[stubbington.StateQsto1Carb] +
			s[stubbington.StateQsto1_Antrum] +
			s[stubbington.StateQsto_LipidBound] +
			s[stubbington.StateQsto2Carb] +
			s[stubbington.StateQgutCarb]
		if len(s) > stubbington.StateQstoLiq2Carb {
			cobMg += s[stubbington.StateQstoLiqCarb] + s[stubbington.StateQstoLiq2Carb]
		}
		cob := cobMg / 1000.0
		if cob < 0 {
			return 0
		}
		return cob
	case *model.UvaPadovaModel:
		if len(s) <= 6 {
			return 0
		}
		cob := (s[4] + s[5] + s[6]) / 1000.0
		if cob < 0 {
			return 0
		}
		return cob
	case *model.HovorkaModel:
		if len(s) <= 9 {
			return 0
		}
		cob := (s[8] + s[9]) / 5.55
		if cob < 0 {
			return 0
		}
		return cob
	default:
		return 0
	}
}

func isFastingRun(physModel solver.Model, mealCarbsG, mealSugarsG float64, background *FutureSchedule) bool {
	effectiveMealCarbs := math.Max(mealCarbsG, mealSugarsG)
	if effectiveMealCarbs > 0 {
		return false
	}
	return ModelCOBG(physModel)+background.TotalScheduledCarbsG() <= FastingCOBThresholdG
}

// shouldSkipFastingBolus checks the 0.0U baseline trajectory for a fasting run
// (meal_carbs == 0 and COB <= 5g). It returns true when 0.0U keeps predicted BG
// within a safe no-action band or when starting BG is normal/low (< 110 mg/dL)
// without a strong near-term upward spike.
func shouldSkipFastingBolus(currentBG float64, zeroMergedTraj []float64) bool {
	if len(zeroMergedTraj) == 0 {
		return currentBG < FastingLowNormalCurrentBG
	}

	peakBG := -math.MaxFloat64
	for _, bg := range zeroMergedTraj {
		if bg > peakBG {
			peakBG = bg
		}
	}

	// Safe no-action band: peak <= 140 mg/dL (covers both nadir >= 75 mg/dL in-range
	// trajectories and nadir < 75 mg/dL trajectories where adding bolus insulin is contraindicated).
	if peakBG <= FastingNoActionPeakMaxBG {
		return true
	}

	if currentBG < FastingLowNormalCurrentBG {
		nearMaxIdx := FastingNearTermWindowMin / 5
		if nearMaxIdx >= len(zeroMergedTraj) {
			nearMaxIdx = len(zeroMergedTraj) - 1
		}

		nearPeakBG := -math.MaxFloat64
		for i := 0; i <= nearMaxIdx; i++ {
			if zeroMergedTraj[i] > nearPeakBG {
				nearPeakBG = zeroMergedTraj[i]
			}
		}

		strongSpike := nearPeakBG > FastingSpikePeakBG
		if !strongSpike {
			for i := 0; i+6 <= nearMaxIdx; i++ {
				rate := (zeroMergedTraj[i+6] - zeroMergedTraj[i]) / 30.0
				if rate >= FastingSpikeRateMgDlPerMin {
					strongSpike = true
					break
				}
			}
		}
		if !strongSpike {
			return true
		}
	}

	return false
}

func evaluateZeroScheduleBaseline(
	physModel solver.Model,
	horizonMin int,
	residuals []float64,
	mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex float64,
	background *FutureSchedule,
) (DoseSchedule, []float64, float64) {
	zeroSched := DoseSchedule{Background: background}
	scratch := solver.NewScratchBuffer(len(physModel.GetStateVector()))
	zeroPhysTraj := PredictScheduleFast(
		physModel.Clone(), zeroSched, horizonMin,
		mealCarbsG, mealSugarsG, mealFatG, mealProteinG, mealFiberG, mealGlycemicIndex, scratch,
	)
	zeroMergedTraj := MergePredictions(zeroPhysTraj, residuals)
	zeroCost := EvaluateCost(zeroPhysTraj, zeroMergedTraj, 0.0)
	return zeroSched, zeroMergedTraj, zeroCost
}

func zeroFastingCMAESResult(zeroSched DoseSchedule, zeroMergedTraj []float64, zeroCost float64, evals int) CMAESBolusResult {
	return CMAESBolusResult{
		Schedule:    zeroSched,
		Plan:        BolusPlan{},
		Trajectory:  zeroMergedTraj,
		RawCost:     zeroCost,
		SearchCost:  zeroCost,
		TotalDose:   0,
		Breakdown:   "0.0U",
		Metrics:     ConfidenceMetrics{},
		Evaluations: evals,
	}
}

func clearFastingMinDoseFloor(metrics *ConfidenceMetrics) {
	if metrics == nil {
		return
	}
	metrics.MinTotalDose = 0
	metrics.MinImmediateDose = 0
	metrics.MinDelayedDose = 0
}
