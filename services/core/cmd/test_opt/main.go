package main

import (
	"fmt"
	"math"
	"betadaemon/core/model/stubbington"
	"betadaemon/core/solver"
)

func main() {
	// Initialize Stubbington
	m := stubbington.NewStubbingtonModel(70.0, 100.0, 1.0, 300.0)
	
	// ISM=1.70, VmxMuscle=0.068
	params := []float64{1.7, 0.50, 1.028, 1.0, 1, 0.199, 1.659, 1.225, 1.993, 1.049, 0.141, 0.070, 0.158, 1.550, 0.440, 1}
	m.ApplyTuning(params)
	m.InjectBG(300.0)

	fmt.Printf("Time\tCGM\tPlasma\tXGlut4\n")
	
	// Huge correction bolus at BG=300!
	m.AddInsulin(10.0)

	for t := 0.0; t <= 300.0; t += 1.0 {
		if math.Mod(t, 20.0) == 0 {
			bg := m.GetBG()
			plasma := m.GetPlasmaBG()
			state := m.GetStateVector()
			xglut4 := state[stubbington.StateX]
			fmt.Printf("%.0f\t%.1f\t%.1f\t%.2f\n", t, bg, plasma, xglut4)
		}
		newState := solver.Integrate(t, m.GetStateVector(), 1.0, m.Equations)
		m.SetStateVector(newState)
	}
}
