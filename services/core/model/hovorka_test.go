package model

import (
	"math"
	"testing"
	"betadaemon/core/solver"
)

func TestHovorkaSteadyState(t *testing.T) {
	weight := 75.0
	fastingBG := 5.0
	fastingInsulin := 10.0
	
	model := NewHovorkaModel(weight, fastingBG, fastingInsulin)
	
	model.InsulinInput = func(time float64) float64 {
		return 0.0 // Basal is automatically handled inside HovorkaEquations
	}
	model.MealInput = func(time float64) float64 {
		return 0.0 // No meals
	}

	state := model.GetStateVector()

	// Run for 120 minutes
	dt := 1.0
	for time := 0.0; time <= 120.0; time += dt {
		state = solver.Integrate(time, state, dt, model.Equations)
	}

	model.SetStateVector(state)
	finalBG := state[0] / (model.Params.VG * model.Params.Weight)
	
	if math.Abs(finalBG - fastingBG) > 0.5 {
		t.Errorf("Expected steady state BG around %.2f, but got %.2f", fastingBG, finalBG)
	}
}
