package model

import (
	"math"
	"testing"
	"betadaemon/core/solver"
)

func TestHovorkaSteadyState(t *testing.T) {
	weight := 75.0
	params := InitializePatient(weight)
	
	// Apply constant basal insulin to maintain fasting state
	fastingBG := 5.0
	fastingInsulin := 10.0
	basalRate := params.Ke * fastingInsulin * params.VI * params.Weight
	
	params.InsulinInput = func(time float64) float64 {
		return basalRate
	}
	params.MealInput = func(time float64) float64 {
		return 0.0 // No meals
	}

	state := GetFastingState(&params, fastingBG, fastingInsulin)

	// Run for 120 minutes
	dt := 1.0
	for time := 0.0; time <= 120.0; time += dt {
		state = solver.Integrate(time, state, params, dt, HovorkaEquations)
	}

	finalBG := state.Q1 / (params.VG * params.Weight)
	
	if math.Abs(finalBG - fastingBG) > 0.5 {
		t.Errorf("Expected steady state BG around %.2f, but got %.2f", fastingBG, finalBG)
	}
}
