package stubbington

import (
	"math"
	"testing"
)

// TestW3BaseGastricFatBrakeUniform verifies that the redundant FatFracBrake and
// DenseStarch extra brakes are removed (W3_NoFatFracDenseStarch), leaving base
// gastricFatBrake to govern uniformly across fatFrac and high viscosity/protein.
func TestW3BaseGastricFatBrakeUniform(t *testing.T) {
	evalBrakeDeriv := func(valid bool, visc, qsto1, qsto2, qstoFat, qstoProt float64) float64 {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		m.Gut.FatBrakeScale = 1.0
		m.Gut.ActiveMatrixValid = valid
		m.Gut.ActiveViscosity = visc
		m.State[StateQsto1Carb] = qsto1
		m.State[StateQsto2Carb] = qsto2
		m.State[StateQstoFat] = qstoFat
		m.State[StateQstoProt] = qstoProt
		m.State[StatePyloricBrake] = 0
		m.State[StateGhrelin] = 0
		ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0, TimeSinceMeal: 10.0}
		_, derivs := m.Gut.ComputeDerivatives(m.State, ctx, m.Params.Ipb, 110.0)
		return derivs[StatePyloricBrake]
	}

	expectedBaseFatOnly := func(fatG float64) float64 {
		satFatG := SaturatedGastricFatGrams(fatG)
		fatFactor := satFatG / (satFatG + 30.0)
		gastricFatBrake := 1.0 - 0.50*fatFactor
		return (1.0 - gastricFatBrake) / 12.0
	}

	// 1. High fatFrac (24F / 12C = 0.67) matches base gastricFatBrake with zero extra restraint.
	gotHF := evalBrakeDeriv(false, 0, 12000.0, 0, 24000.0, 0)
	wantHF := expectedBaseFatOnly(24.0)
	if math.Abs(gotHF-wantHF) > 1e-9 {
		t.Fatalf("high fatFrac should match base gastricFatBrake: got %.9f want %.9f", gotHF, wantHF)
	}

	// 2. Dense high-viscosity starch meal (visc=0.55, 24F, 24P) matches invalid-matrix baseline identically.
	gotDense := evalBrakeDeriv(true, 0.55, 120000.0, 0, 24000.0, 24000.0)
	wantDense := evalBrakeDeriv(false, 0.0, 120000.0, 0, 24000.0, 24000.0)
	if math.Abs(gotDense-wantDense) > 1e-9 {
		t.Fatalf("dense starch viscosity should not add extra brake beyond base gastricFat/protein brake: got %.9f want %.9f", gotDense, wantDense)
	}

	// 3. Zero-fat invariance: zero gastric fat/protein yields zero pyloric brake target.
	gotZF := evalBrakeDeriv(true, 0.55, 50000.0, 0, 0, 0)
	if math.Abs(gotZF) > 1e-12 {
		t.Fatalf("expected zero pyloric brake derivative at zero fat/protein, got %.12f", gotZF)
	}
}

// TestW3TwelveHourCarbMassConservation verifies exact 12h carb mass conservation
// on both a high-fat-fraction snack (15C/18F/0P) and a dense starch meal (132C/33F/0P, visc=0.55).
func TestW3TwelveHourCarbMassConservation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		carbs    float64
		sugars   float64
		fat      float64
		visc     float64
		matrixSr string
	}{
		{"high_fat_frac_snack", 15.0, 10.0, 18.0, 0.45, "llm_off"},
		{"dense_starch_pizza", 132.0, 12.0, 33.0, 0.55, "llm_off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
			m.SetWallClockHour(12.0)
			m.AddMealWithViscosity(tc.carbs, tc.sugars, tc.fat, 0.0, 0.0, 55.0, tc.visc, tc.matrixSr)
			fBio := m.Gut.F
			if fBio <= 0 {
				fBio = 0.90
			}
			absorbedG := 0.0
			for i := 0; i < 720; i++ {
				d := m.GetDiagnostics()
				absorbedG += (d.Ra / fBio) * m.Params.BW / 1000.0
				runSteps(m, 1)
			}
			remainG := (m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] +
				m.State[StateQsto2Carb] + m.State[StateQstoLiqCarb] +
				m.State[StateQstoLiq2Carb] + m.State[StateQsto_LipidBound] +
				m.State[StateQgutCarb] + m.State[StateGPortal]/fBio) / 1000.0
			if math.Abs((remainG+absorbedG)-tc.carbs) > 0.50 {
				t.Fatalf("12h carb mass conservation violated: remain=%.3fg + absorbed=%.3fg = %.3fg (want %.3fg)",
					remainG, absorbedG, remainG+absorbedG, tc.carbs)
			}
		})
	}
}
