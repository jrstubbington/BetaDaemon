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
		if p < 0.6 {
			penalty += (0.6 - p) * 10000.0
		} else if p > 1.4 {
			penalty += (p - 1.4) * 10000.0
		}
	}

	if len(history) < 2 {
		return math.MaxFloat64
	}

	// Initialize baseline adult model at the starting BG
	fastingBG := history[0].BGError
	fastingInsulin := 10.0 // Default assumption for fasting pmol/L
	m := model.NewUvaPadovaModel(weight, fastingBG, fastingInsulin)

	// Apply Scaling Parameters
	m.ApplyTuning(params)

	// Run integration
	var sumSE float64
	validSteps := 0

	for i := 0; i < len(history)-1; i++ {
		step := history[i]

		m.BasalRateUHr = step.BasalRateUHr

		// Apply discrete events for this 5-minute bucket
		if step.CarbsG > 0 { m.AddMeal(step.CarbsG) }
		if step.ActiveInsulin > 0 { m.AddInsulin(step.ActiveInsulin) }

		dt := 1.0
		for t := 0.0; t < 5.0; t += dt {
			newState := solver.Integrate(t, m.GetStateVector(), dt, m.Equations)
			m.SetStateVector(newState)
		}

		nextActual := history[i+1].BGError
		if nextActual > 0 { // Ignore gaps if BG is 0
			pred := m.GetBG()
			err := pred - nextActual
			sumSE += err * err
			validSteps++
		}
	}

	if validSteps == 0 {
		return math.MaxFloat64
	}

	rmse := math.Sqrt(sumSE / float64(validSteps))
	return rmse + penalty
}
