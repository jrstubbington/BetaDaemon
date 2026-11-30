package optimizer

import (
	"math"
	"time"

	"betadaemon/core/model"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

func applyDallaMan4D(m *model.UvaPadovaModel, active4 []float64) {
	if len(active4) < 4 {
		return
	}
	m.Params.Vmx *= active4[0]
	m.Params.Kmax *= active4[1]
	m.Params.Kd *= active4[3]
	m.Params.Ka1 *= active4[3]
	m.Params.Ka2 *= active4[3]
	m.InitializeFastingState()
	m.Params.Kp1 *= active4[2]
}

func evaluateDallaManSpanSE(weight float64, active4 []float64, history []mpc.TimeStep) (float64, int) {
	if len(history) < 2 {
		return 0, 0
	}

	useHasBG := false
	for _, step := range history {
		if step.HasBG {
			useHasBG = true
			break
		}
	}

	startIdx := -1
	for i, step := range history {
		if hasObservation(step, useHasBG) {
			startIdx = i
			break
		}
	}
	if startIdx < 0 || startIdx >= len(history)-1 {
		return 0, 0
	}

	basalRate := history[startIdx].BasalRateUHr
	if basalRate <= 0 {
		basalRate = 0.75
	}
	m := model.NewBaselineUvaPadovaModel(weight, 110.0, basalRate, history[startIdx].TimeSinceMeal)
	applyDallaMan4D(m, active4)
	m.InjectBG(history[startIdx].BGError)

	scratch := solver.NewScratchBuffer(len(m.GetStateVector()))
	stepsSinceAnchor := 0
	var sumSE float64
	obsCount := 0

	for i := startIdx; i < len(history); i++ {
		step := history[i]
		if step.BasalRateUHr > 0 {
			m.SetBasalRate(step.BasalRateUHr)
		}
		m.SetTimeSinceMeal(step.TimeSinceMeal)
		if ts, err := time.Parse(time.RFC3339, step.Timestamp); err == nil {
			m.SetWallClockHour(float64(ts.Hour()) + float64(ts.Minute())/60.0)
		}
		activityLevel := step.StepRate / 120.0
		if activityLevel > 1.0 {
			activityLevel = 1.0
		}
		m.SetActivityLevel(activityLevel)

		if step.CarbsG > 0 || step.FatG > 0 || step.ProteinG > 0 {
			m.AddMeal(step.CarbsG, step.SugarsG, step.FatG, step.ProteinG, step.FiberG, step.GlycemicIndex)
		}
		if step.ActiveInsulin > 0 {
			m.AddInsulin(step.ActiveInsulin)
		}

		if i > startIdx && hasObservation(step, useHasBG) {
			pred := m.GetBG()
			diff := pred - step.BGError
			sumSE += diff * diff
			obsCount++

			elapsedMin := stepsSinceAnchor * 5
			if elapsedMin >= 360 || (step.BGSource == "fingerstick" && elapsedMin >= 120) {
				m.InjectBG(step.BGError)
				stepsSinceAnchor = 0
			}
		}

		for t := 0.0; t < 5.0; t += 1.0 {
			next := solver.IntegrateFast(t, m.GetStateVector(), 1.0, m.EquationsInto, scratch)
			m.SetStateVector(next)
		}
		stepsSinceAnchor++
	}

	return sumSE, obsCount
}

// EvaluateDallaManReplayRMSE evaluates the baseline Dalla Man 2014 UVA/Padova model
// under the same 4-parameter personal subspace and replay/re-anchor cadence as StubbingtonModel.
func EvaluateDallaManReplayRMSE(weight float64, active4 []float64, history []mpc.TimeStep) (float64, int) {
	sumSE, obsCount := evaluateDallaManSpanSE(weight, active4, history)
	if obsCount == 0 {
		return math.MaxFloat64, 0
	}
	return math.Sqrt(sumSE / float64(obsCount)), obsCount
}

// EvaluateDallaManSpansRMSE evaluates pooled open-loop Dalla Man 2014 replay RMSE across multiple spans.
func EvaluateDallaManSpansRMSE(weight float64, active4 []float64, spans [][]mpc.TimeStep) (float64, int) {
	var totalSE float64
	totalObs := 0
	for _, span := range spans {
		sumSE, obs := evaluateDallaManSpanSE(weight, active4, span)
		if obs > 0 {
			totalSE += sumSE
			totalObs += obs
		}
	}
	if totalObs == 0 {
		return math.MaxFloat64, 0
	}
	return math.Sqrt(totalSE / float64(totalObs)), totalObs
}

func optimizeMAP4DDallaManWithEval(opts MAPOptimizeOptions, evalFn func([]float64) (float64, int)) ([]float64, float64) {
	if opts.MaxGenerations <= 0 {
		opts = DefaultMAPOptimizeOptions()
	}
	specs := MAPParamSpecs[:]
	objU := func(u []float64) float64 {
		active4 := fromNormalizedCoords(u, specs)
		rmse, obs := evalFn(active4)
		if obs == 0 || math.IsInf(rmse, 0) || math.IsNaN(rmse) {
			return math.MaxFloat64
		}
		return rmse + ComputeMAPPenalty(active4, obs)
	}
	cmaOpts := CMAESOptions{
		MaxGenerations: opts.MaxGenerations,
		PopulationSize: opts.PopulationSize,
		Sigma0:         normalizedSigma0(opts.Sigma0),
		Bounds:         normalizedBounds(specs),
		Seed:           opts.Seed,
	}
	bestU, bestLoss := OptimizeCMAES(objU, make([]float64, len(specs)), cmaOpts)
	return fromNormalizedCoords(bestU, specs), bestLoss
}

// OptimizeMAP4DDallaMan fits the same 4 personal parameters (ISM, GER, EGP, Ktr)
// for the baseline Dalla Man 2014 model under identical Gaussian MAP priors and CMA-ES budget.
func OptimizeMAP4DDallaMan(weight float64, trainHistory []mpc.TimeStep, opts MAPOptimizeOptions) ([]float64, float64) {
	return optimizeMAP4DDallaManWithEval(opts, func(active4 []float64) (float64, int) {
		return EvaluateDallaManReplayRMSE(weight, active4, trainHistory)
	})
}

// OptimizeMAP4DDallaManSpans fits the 4 personal parameters for Dalla Man 2014 across multiple spans.
func OptimizeMAP4DDallaManSpans(weight float64, trainSpans [][]mpc.TimeStep, opts MAPOptimizeOptions) ([]float64, float64) {
	return optimizeMAP4DDallaManWithEval(opts, func(active4 []float64) (float64, int) {
		return EvaluateDallaManSpansRMSE(weight, active4, trainSpans)
	})
}
