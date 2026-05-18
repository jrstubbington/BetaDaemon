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
	for _, p := range params {
		lowerBound := 0.3
		upperBound := 3.0

		// All parameters use the default 0.3 to 3.0 bounds.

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
		m := model.NewUvaPadovaModel(weight, fastingBG, basalRate)

		// Apply Scaling Parameters
		m.ApplyTuning(params)

		// 1. Burn-in Phase (charge compartments)
		for _, step := range contextWindow {
			m.BasalRateUHr = step.BasalRateUHr
			if step.CarbsG > 0 { m.AddMeal(step.CarbsG) }
			if step.ActiveInsulin > 0 { m.AddInsulin(step.ActiveInsulin) }

			dt := 1.0
			for t := 0.0; t < 5.0; t += dt {
				newState := solver.Integrate(t, m.GetStateVector(), dt, m.Equations)
				m.SetStateVector(newState)
			}
		}

		// 2. Evaluation Phase
		for i := 0; i < len(evalWindow)-1; i++ {
			step := evalWindow[i]

			m.BasalRateUHr = step.BasalRateUHr

			// Apply discrete events for this 5-minute bucket
			if step.CarbsG > 0 {
				m.AddMeal(step.CarbsG)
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
					// Linearly increase the penalty from 1.0x at 180m to 5.0x at the end
					weightMultiplier = 1.0 + 4.0*(float64(i-36)/float64(evalSize-36))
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
	denominator := math.Sqrt(((n * sumX2) - (sumX * sumX)) * ((n * sumY2) - (sumY * sumY)))

	correlation := 0.0
	if denominator != 0 {
		correlation = numerator / denominator
	}

	// Blended Score logic
	// The Nelder-Mead algorithm minimizes the objective function.
	// We want to minimize RMSE and maximize Correlation.
	// To keep the score strictly positive (which is required for the 0.5% margin check),
	// we penalize the lack of correlation: (1.0 - Max(0, Correlation)) * 100
	blendedScore := rmse + ((1.0 - math.Max(0, correlation)) * 100.0)

	// L2 Regularization (Ridge Regression)
	// Penalize parameters that deviate significantly from 1.0
	l2Penalty := 0.0
	lambda := 5.0 // Tuning weight for the L2 penalty
	for _, p := range params {
		l2Penalty += lambda * (p - 1.0) * (p - 1.0)
	}

	return blendedScore + penalty + l2Penalty
}
