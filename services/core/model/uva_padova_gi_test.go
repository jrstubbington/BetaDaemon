package model

import (
	"betadaemon/core/solver"
	"math"
	"testing"
)

// TestGiToSpeedInterpolation verifies the piecewise linear GI→Kabs multiplier mapping.
func TestGiToSpeedInterpolation(t *testing.T) {
	tests := []struct {
		name     string
		gi       float64
		expected float64
	}{
		// Tier anchor points
		{"very slow floor (GI 10)", 10, 0.45},
		{"very slow ceiling (GI 30)", 30, 0.45},
		{"slow midpoint (GI 37)", 37, 0.65},
		{"medium floor (GI 45)", 45, 1.00},
		{"medium midpoint (GI 55)", 55, 1.00},
		{"fast floor (GI 65)", 65, 1.50},
		{"fast midpoint (GI 75)", 75, 1.50},
		{"rapid floor (GI 85)", 85, 2.20},
		{"rapid ceiling (GI 100)", 100, 2.20},

		// Edge cases
		{"below minimum (GI 0)", 0, 0.45},
		{"above maximum (GI 120)", 120, 2.20},

		// Interpolation points (between anchors)
		{"interpolation slow→medium (GI 41)", 41, 0.825}, // midpoint between 0.65 and 1.0
		{"interpolation medium→fast (GI 60)", 60, 1.25},  // midpoint between 1.0 and 1.5
		{"interpolation fast→rapid (GI 80)", 80, 1.85},   // midpoint between 1.5 and 2.2
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := giToSpeed(tt.gi)
			if math.Abs(got-tt.expected) > 0.01 {
				t.Errorf("giToSpeed(%.1f) = %.3f, want %.3f", tt.gi, got, tt.expected)
			}
		})
	}
}

// TestGiTierToIndex verifies the tier string → representative GI mapping.
func TestGiTierToIndex(t *testing.T) {
	tests := []struct {
		tier     string
		expected float64
	}{
		{"rapid", 90.0},
		{"fast", 75.0},
		{"medium", 55.0},
		{"slow", 37.0},
		{"very_slow", 22.0},
		{"", 0.0},      // empty → legacy fallback
		{"unknown", 0.0}, // unknown → legacy fallback
	}

	for _, tt := range tests {
		t.Run(tt.tier, func(t *testing.T) {
			got := GiTierToIndex(tt.tier)
			if got != tt.expected {
				t.Errorf("GiTierToIndex(%q) = %.1f, want %.1f", tt.tier, got, tt.expected)
			}
		})
	}
}

// TestAddMealGIModulatesKabs verifies that the GI parameter actually changes
// the intestinal absorption rate constant (Kabs), which is the whole point
// of the GI integration.
func TestAddMealGIModulatesKabs(t *testing.T) {
	baseKabs := 0.057 // Default BaseKabs

	tests := []struct {
		name        string
		gi          float64
		expectedMul float64 // Expected Kabs multiplier relative to BaseKabs
	}{
		{"rapid GI (90) → 2.2× Kabs", 90, 2.20},
		{"fast GI (75) → 1.5× Kabs", 75, 1.50},
		{"medium GI (55) → 1.0× Kabs", 55, 1.00},
		{"slow GI (37) → 0.65× Kabs", 37, 0.65},
		{"very slow GI (22) → 0.45× Kabs", 22, 0.45},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			model := NewUvaPadovaModel(82.0, 120.0, 1.4, 300.0)
			model.Features.DynamicGlycemicIndex = true
			model.AddMeal(50.0, 10.0, 5.0, 15.0, 3.0, tt.gi)

			expectedKabs := baseKabs * tt.expectedMul
			if math.Abs(model.Params.Kabs-expectedKabs) > 0.001 {
				t.Errorf("After AddMeal with GI=%.0f: Kabs=%.4f, want %.4f (%.2f× base)",
					tt.gi, model.Params.Kabs, expectedKabs, tt.expectedMul)
			}
		})
	}
}

// TestAddMealGIZeroUsesBaseKabs verifies that GI=0 safely falls back to the
// base absorption rate, maintaining backward compatibility while avoiding the
// numerical instability of the former sugar/fiber heuristic.
func TestAddMealGIZeroUsesBaseKabs(t *testing.T) {
	model := NewUvaPadovaModel(82.0, 120.0, 1.4, 300.0)
	model.Features.DynamicGlycemicIndex = true

	// High sugar ratio meal: 50g carbs, 40g sugars
	// Legacy heuristic would have pushed this to 2.5x speed.
	// Now it should safely remain at BaseKabs.
	model.AddMeal(50.0, 40.0, 5.0, 10.0, 0.0, 0.0) // GI=0 → base Kabs

	expectedKabs := model.Params.BaseKabs
	if math.Abs(model.Params.Kabs-expectedKabs) > 0.001 {
		t.Errorf("GI=0 fallback: Kabs=%.4f, want %.4f (BaseKabs)", model.Params.Kabs, expectedKabs)
	}
}

// TestGIVsBaseKabsDifference demonstrates that the GI system produces
// meaningfully different absorption kinetics from the base rate (GI=0)
// for the same meal composition. This is a case-study test showing that
// the GI system is actually doing something.
func TestGIVsBaseKabsDifference(t *testing.T) {
	// A pizza meal: 50g carbs, 5g sugar, 20g fat, 15g protein, 2g fiber
	carbs, sugars, fat, protein, fiber := 50.0, 5.0, 20.0, 15.0, 2.0

	// Base (GI=0): Falls back to 1.0x BaseKabs
	baseModel := NewUvaPadovaModel(82.0, 120.0, 1.4, 300.0)
	baseModel.Features.DynamicGlycemicIndex = true
	baseModel.AddMeal(carbs, sugars, fat, protein, fiber, 0.0)
	baseKabs := baseModel.Params.Kabs

	// GI=75 (Fast tier, pizza): speed=1.5×
	giModel := NewUvaPadovaModel(82.0, 120.0, 1.4, 300.0)
	giModel.Features.DynamicGlycemicIndex = true
	giModel.AddMeal(carbs, sugars, fat, protein, fiber, 75.0)
	giKabs := giModel.Params.Kabs

	// The GI system should give pizza a FASTER absorption than the base rate
	if giKabs <= baseKabs {
		t.Errorf("GI system should give pizza (GI=75) faster absorption than base rate.\n"+
			"  GI Kabs=%.4f, Base Kabs=%.4f", giKabs, baseKabs)
	}

	t.Logf("Pizza absorption comparison:")
	t.Logf("  Base rate (GI=0):  Kabs=%.4f (%.2f× base)", baseKabs, baseKabs/giModel.Params.BaseKabs)
	t.Logf("  GI system (GI=75): Kabs=%.4f (%.2f× base)", giKabs, giKabs/giModel.Params.BaseKabs)
	t.Logf("  Difference: %.1f%% faster with GI system", (giKabs-baseKabs)/baseKabs*100)
}

// TestGIAffectsGlucoseTrajectory runs a short forward simulation to verify that
// different GI values produce meaningfully different glucose trajectories —
// the end-to-end validation that the GI system changes actual predictions.
func TestGIAffectsGlucoseTrajectory(t *testing.T) {
	simulateMeal := func(gi float64) float64 {
		model := NewUvaPadovaModel(82.0, 120.0, 1.4, 300.0)
		model.Features.DynamicGlycemicIndex = true
		model.AddMeal(50.0, 10.0, 5.0, 15.0, 2.0, gi)

		state := model.GetStateVector()
		dt := 1.0
		for time := 0.0; time < 60.0; time += dt { // 60-minute simulation
			state = solver.Integrate(time, state, dt, model.Equations)
			model.SetStateVector(state)
		}
		return model.GetBG()
	}

	rapidBG := simulateMeal(90.0)  // ⚡ Rapid (Gatorade)
	mediumBG := simulateMeal(55.0) // ⚖️ Medium (Oatmeal)
	slowBG := simulateMeal(37.0)   // 🐢 Slow (Lentils)

	// At 60 minutes, rapid GI food should have produced a higher glucose spike
	// than slow GI food because more carbs have been absorbed.
	t.Logf("BG at t=60min:")
	t.Logf("  Rapid  (GI=90): %.1f mg/dL", rapidBG)
	t.Logf("  Medium (GI=55): %.1f mg/dL", mediumBG)
	t.Logf("  Slow   (GI=37): %.1f mg/dL", slowBG)

	if rapidBG <= mediumBG {
		t.Errorf("Rapid GI (%.1f) should produce higher BG than Medium GI (%.1f) at t=60min",
			rapidBG, mediumBG)
	}
	if mediumBG <= slowBG {
		t.Errorf("Medium GI (%.1f) should produce higher BG than Slow GI (%.1f) at t=60min",
			mediumBG, slowBG)
	}

	// The spread should be clinically meaningful (>5 mg/dL difference)
	spread := rapidBG - slowBG
	if spread < 5.0 {
		t.Errorf("Expected clinically meaningful spread between rapid and slow GI (>5 mg/dL), got %.1f mg/dL", spread)
	}
	t.Logf("  Spread (rapid-slow): %.1f mg/dL", spread)
}

// TestInjectBGWithRate verifies that InjectBGWithRate correctly encodes the
// observed CGM derivative into the sensor compartment ODE, fixing the
// "flat tangent at t=0" bug where every prediction started with dBG/dt = 0.
//
// The CGM sensor ODE is: dGcgm/dt = (Gp/VG - Gcgm) / τ_cgm
// Without rate injection, InjectBG sets Gp/VG = Gcgm → dGcgm/dt = 0
// With rate injection, Gp is offset so dGcgm/dt matches the observed rate.
func TestInjectBGWithRate(t *testing.T) {
	tests := []struct {
		name            string
		bgMgDl          float64
		rateMgDlPerMin  float64 // +rising, -falling
		expectedSign    int     // +1 = rising, -1 = falling, 0 = flat
	}{
		{"rising +2 mg/dL/min", 150.0, 2.0, +1},
		{"falling -1.5 mg/dL/min", 100.0, -1.5, -1},
		{"flat (legacy behavior)", 120.0, 0.0, 0},
		{"steep rise +4 mg/dL/min", 180.0, 4.0, +1},
		{"steep fall -3 mg/dL/min", 80.0, -3.0, -1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewUvaPadovaModel(82.0, 110.0, 1.4, 300.0)
			m.InjectBGWithRate(tt.bgMgDl, tt.rateMgDlPerMin)

			// Verify the sensor reads the correct BG at t=0
			sensorBG := m.GetBG()
			if math.Abs(sensorBG-tt.bgMgDl) > 0.01 {
				t.Errorf("GetBG() = %.1f, want %.1f", sensorBG, tt.bgMgDl)
			}

			// Compute the actual dGcgm/dt from the ODE at t=0
			derivs := m.Equations(0, m.GetStateVector())
			dGcgm := derivs[13] // CGM sensor derivative

			// Verify the derivative has the correct sign and approximate magnitude
			expectedRate := tt.rateMgDlPerMin
			if math.Abs(expectedRate) < 0.001 {
				// Flat case: derivative should be near zero
				if math.Abs(dGcgm) > 0.1 {
					t.Errorf("Expected flat derivative (≈0), got dGcgm/dt = %.4f", dGcgm)
				}
			} else {
				// Verify the derivative matches the requested rate
				if math.Abs(dGcgm-expectedRate) > 0.01 {
					t.Errorf("dGcgm/dt = %.4f, want ≈%.4f (injected rate)", dGcgm, expectedRate)
				}

				// Verify sign matches
				actualSign := 0
				if dGcgm > 0.001 {
					actualSign = +1
				} else if dGcgm < -0.001 {
					actualSign = -1
				}
				if actualSign != tt.expectedSign {
					t.Errorf("derivative sign = %d, want %d", actualSign, tt.expectedSign)
				}
			}

			// Simulate 1 minute forward and verify the BG is moving in the right direction
			state := m.GetStateVector()
			newState := solver.Integrate(0, state, 1.0, m.Equations)
			m.SetStateVector(newState)
			bgAfter := m.GetBG()

			if tt.expectedSign == +1 && bgAfter <= tt.bgMgDl {
				t.Errorf("After 1 min with +rate: BG went from %.1f → %.1f (should increase)", tt.bgMgDl, bgAfter)
			}
			if tt.expectedSign == -1 && bgAfter >= tt.bgMgDl {
				t.Errorf("After 1 min with -rate: BG went from %.1f → %.1f (should decrease)", tt.bgMgDl, bgAfter)
			}

			t.Logf("BG: %.1f → %.1f (Δ%.2f), dGcgm/dt=%.4f, requested=%.4f",
				tt.bgMgDl, bgAfter, bgAfter-tt.bgMgDl, dGcgm, tt.rateMgDlPerMin)
		})
	}
}

