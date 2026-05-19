package optimizer

import (
	"math"

	"betadaemon/core/model"
	"betadaemon/core/mpc"
	"betadaemon/core/solver"
)

// EvaluateSystemId calculates the RMSE of the UVA/Padova model over a historical
// window using the provided scaling parameters: [IS_scalar, GER_scalar, EGP_scalar]
func EvaluateSystemId(weight float64, params []float64, history []mpc.TimeStep) float64 {
	// Boundary Constraint: If parameters deviate more than 40% (i.e. < 0.6 or > 1.4),
	// apply a heavy penalty to ensure physiological feasibility.
	penalty := 0.0
	for i, p := range params {
		lowerBound := 0.6
		upperBound := 1.4

		// Allow wider bounds for Gastric Emptying (p[1]) and Insulin Action Speed (p[3])
		// since digestion and site absorption can vary more significantly.
		if i == 1 || i == 3 {
			lowerBound = 0.5
			upperBound = 2.0
		}

		if p < lowerBound {
			penalty += (lowerBound - p) * 10000.0
		} else if p > upperBound {
			penalty += (p - upperBound) * 10000.0
		}
	}

	if len(history) < 2 {
		return math.MaxFloat64
	}

	evalSize := 72 // 6 hours
	contextSize := 72 // 6 hours burn-in
	stepSize := 36   // 3 hours overlap

	if len(history) <= contextSize+evalSize {
		return math.MaxFloat64
	}

	var sumSE float64
	var sumX, sumY, sumXY, sumX2, sumY2 float64
	validSteps := 0

	for startIdx := 0; startIdx <= len(history)-(contextSize+evalSize); startIdx += stepSize {
		evalStartIdx := startIdx + contextSize
		evalEndIdx := evalStartIdx + evalSize

		contextWindow := history[startIdx:evalStartIdx]
		evalWindow := history[evalStartIdx:evalEndIdx]

		// Initialize baseline adult model at the starting BG for the context window
		fastingBG := contextWindow[0].BGError
		basalRate := contextWindow[0].BasalRateUHr
		initialTimeSinceMeal := contextWindow[len(contextWindow)-1].TimeSinceMeal
		m := model.NewUvaPadovaModel(weight, fastingBG, basalRate, initialTimeSinceMeal)

		// Apply Scaling Parameters
		m.ApplyTuning(params)

		// 1. Burn-in Phase (charge compartments)
		for _, step := range contextWindow {
			m.SetBasalRate(step.BasalRateUHr)
			m.SetTimeSinceMeal(step.TimeSinceMeal)
			if step.CarbsG > 0 { m.AddMeal(step.CarbsG, step.FatG, step.ProteinG) }
			if step.ActiveInsulin > 0 { m.AddInsulin(step.ActiveInsulin) }

			dt := 1.0
			for t := 0.0; t < 5.0; t += dt {
				newState := solver.Integrate(t, m.GetStateVector(), dt, m.Equations)
				m.SetStateVector(newState)
			}
		}

		// Apply state shock override for prediction to match the start of the evaluation window exactly
		latestContextBG := contextWindow[len(contextWindow)-1].BGError
		state := m.GetStateVector()
		oldGp := state[0]
		newGp := latestContextBG * m.Params.VG
		state[0] = newGp
		if oldGp > 0 {
			state[1] = state[1] * (newGp / oldGp)
		} else {
			state[1] = newGp
		}

		m.SetStateVector(state)

		// 2. Evaluation Phase
		for i := 0; i < len(evalWindow)-1; i++ {
			step := evalWindow[i]

			m.SetBasalRate(step.BasalRateUHr)
			m.SetTimeSinceMeal(step.TimeSinceMeal)

			// Apply discrete events for this 5-minute bucket
			if step.CarbsG > 0 {
				m.AddMeal(step.CarbsG, step.FatG, step.ProteinG)
			}
			if step.ActiveInsulin > 0 {
				m.AddInsulin(step.ActiveInsulin)
			}

			dt := 1.0
			for t := 0.0; t < 5.0; t += dt {
				newState := solver.Integrate(t, m.GetStateVector(), dt, m.Equations)
				m.SetStateVector(newState)
			}

			nextActual := evalWindow[i+1].BGError
			if nextActual > 0 { // Ignore gaps if BG is 0
				pred := m.GetBG()
				err := pred - nextActual

				// Temporal Weighting Penalty: penalize tail-end errors to force
				// the model to stabilize and prevent artificial crashes.
				// After 180 minutes (step 36), multiply the squared error.
				weightMultiplier := 1.0
				if i >= 36 {
					// Linearly increase the penalty from 1.0x at 180m to 1.5x at the end
					weightMultiplier = 1.0 + 0.5*(float64(i-36)/float64(evalSize-36))
				}

				sumSE += (err * err) * weightMultiplier

				sumX += pred
				sumY += nextActual
				sumXY += pred * nextActual
				sumX2 += pred * pred
				sumY2 += nextActual * nextActual

				validSteps++
			}
		}
	}

	if validSteps < 2 {
		return math.MaxFloat64
	}

	n := float64(validSteps)
	rmse := math.Sqrt(sumSE / n)

	// Pearson Correlation Coefficient
	numerator := (n * sumXY) - (sumX * sumY)
	varX := (n * sumX2) - (sumX * sumX)
	varY := (n * sumY2) - (sumY * sumY)
	if varX < 0 {
		varX = 0
	}
	if varY < 0 {
		varY = 0
	}
	denominator := math.Sqrt(varX * varY)

	correlation := 0.0
	if denominator != 0 {
		correlation = numerator / denominator
	}

	// Blended Score logic
	// The Nelder-Mead algorithm minimizes the objective function.
	// We want to minimize RMSE and maximize Correlation.
	// To keep the score strictly positive (which is required for the 0.5% margin check),
	// we penalize the lack of correlation: (1.0 - Correlation) * 100.
	// This ensures negative correlation (where the model goes the wrong way) is heavily punished.
	blendedScore := rmse + ((1.0 - correlation) * 100.0)

	// L2 Regularization (Ridge Regression)
	// Penalize parameters that deviate significantly from 1.0
	l2Penalty := 0.0
	lambda := 1.0 // Reduced tuning weight for L2 penalty to let the optimizer focus on RMSE
	for _, p := range params {
		l2Penalty += lambda * (p - 1.0) * (p - 1.0)
	}

	return blendedScore + penalty + l2Penalty
}
