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

func TestHovorkaLowBGDisposalScaling(t *testing.T) {
	weight := 75.0
	// 2.0 mmol/L is < 4.5 mmol/L
	model := NewHovorkaModel(weight, 2.0, 10.0)
	
	// Set state to BG = 2.0 mmol/L (Q1 = 2.0 * VG * Weight)
	// Insulin actions = 0 to isolate F01 and EGP
	model.State = []float64{
		2.0 * (model.Params.VG * model.Params.Weight), // Q1
		0.0, // Q2
		0.0, // S1
		0.0, // S2
		0.0, // I
		0.0, // X1
		0.0, // X2
		0.0, // X3
		0.0, // D1
		0.0, // D2
	}
	
	derivatives := model.Equations(0.0, model.State)
	dQ1dt := derivatives[0]
	
	// Since X1=0, X2=0, X3=0, and F_R=0 (bg=2.0 < 9.0),
	// dQ1dt should be: -f01 + K12*Q2 + EGP = -f01 + EGP
	// EGP = EGP0 * Weight * (1 - X3) = EGP0 * Weight
	// f01 = F01c * (2.0 / 4.5)
	expectedF01 := model.Params.F01c * (2.0 / 4.5)
	expectedEGP := model.Params.EGP0 * model.Params.Weight
	expectedDQ1dt := -expectedF01 + expectedEGP
	
	if math.Abs(dQ1dt - expectedDQ1dt) > 1e-6 {
		t.Errorf("Expected dQ1dt to be %.6f, but got %.6f", expectedDQ1dt, dQ1dt)
	}
}

