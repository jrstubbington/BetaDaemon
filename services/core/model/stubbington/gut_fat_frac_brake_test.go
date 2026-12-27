package stubbington

import (
	"math"
	"testing"
)

func TestFatFracBrakeZeroEffectBelowThresholds(t *testing.T) {
	evalBrakeDeriv := func(qsto1, qsto2, qstoFat float64) float64 {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		m.Gut.FatBrakeScale = 1.0
		m.State[StateQsto1Carb] = qsto1
		m.State[StateQsto2Carb] = qsto2
		m.State[StateQstoFat] = qstoFat
		m.State[StateQstoProt] = 0
		m.State[StatePyloricBrake] = 0
		m.State[StateGhrelin] = 0 // remove fasting override so targetBrakeStrength = 1 - gastricFatBrake
		ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0, TimeSinceMeal: 10.0}
		_, derivs := m.Gut.ComputeDerivatives(m.State, ctx, m.Params.Ipb, 110.0)
		return derivs[StatePyloricBrake]
	}

	// Expected baseline brake derivative with zero fat-fraction extra restraint (tauBrake = 12.0, FatBrakeScale = 1.0).
	expectedBase := func(fatG float64) float64 {
		fatFactor := fatG / (fatG + 30.0)
		gastricFatBrake := 1.0 - 0.50*fatFactor
		return (1.0 - gastricFatBrake) / 12.0
	}

	// 1. Low-fat meal (QstoFat = 4g < 12g, even at high fatFrac = 4/(4+2) = 0.67).
	gotLF := evalBrakeDeriv(2000.0, 0.0, 4000.0)
	wantLF := expectedBase(4.0)
	if math.Abs(gotLF-wantLF) > 1e-9 {
		t.Fatalf("low-fat meal (<12g) should bypass fatFrac brake: got %.9f want %.9f", gotLF, wantLF)
	}

	// 2. Carb-heavy 132C/33F Pizza (fatFrac = 33/(132+33) = 0.20 <= 0.35).
	gotPizza := evalBrakeDeriv(132000.0, 0.0, 33000.0)
	wantPizza := expectedBase(33.0)
	if math.Abs(gotPizza-wantPizza) > 1e-9 {
		t.Fatalf("132C/33F pizza (fatFrac=0.20) should bypass fatFrac brake: got %.9f want %.9f", gotPizza, wantPizza)
	}

	// 3. Exact boundary fatFrac = 0.35 (QstoFat = 35g, Qsto1 = 65g).
	gotEdge := evalBrakeDeriv(65000.0, 0.0, 35000.0)
	wantEdge := expectedBase(35.0)
	if math.Abs(gotEdge-wantEdge) > 1e-9 {
		t.Fatalf("boundary fatFrac=0.35 should produce zero extra brake: got %.9f want %.9f", gotEdge, wantEdge)
	}
}

func TestFatFracBrakeMonotonicRestraintAndMassConservation(t *testing.T) {
	evalAtFrac := func(fatFrac float64) float64 {
		// Hold QstoFat fixed at 24g and vary Qsto1 so only fatFrac changes.
		fatMg := 24000.0
		carbMg := fatMg*(1.0-fatFrac)/fatFrac
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		m.State[StateQsto1Carb] = carbMg
		m.State[StateQstoFat] = fatMg
		m.State[StatePyloricBrake] = 0
		m.State[StateGhrelin] = 0
		ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0, TimeSinceMeal: 10.0}
		_, derivs := m.Gut.ComputeDerivatives(m.State, ctx, m.Params.Ipb, 110.0)
		return derivs[StatePyloricBrake]
	}

	d35 := evalAtFrac(0.35)
	d45 := evalAtFrac(0.45)
	d55 := evalAtFrac(0.55)
	d60 := evalAtFrac(0.60)
	d75 := evalAtFrac(0.75)

	if !(d35 < d45 && d45 < d55 && d55 < d60) {
		t.Fatalf("expected strictly monotonic extra brake over fatFrac [0.35, 0.60]: d35=%.6f d45=%.6f d55=%.6f d60=%.6f",
			d35, d45, d55, d60)
	}
	if math.Abs(d75-d60) > 1e-9 {
		t.Fatalf("expected brake ramp to saturate at fatFrac=0.60: d60=%.6f d75=%.6f", d60, d75)
	}

	// Verify 60m carb mass conservation on a high-fatFrac snack (15C/18F/0P so Ra excludes protein GNG).
	m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	m.AddMeal(15.0, 10.0, 18.0, 0.0, 0.0, 55.0)
	initCarbG := 15.0
	fBio := m.Gut.F
	if fBio <= 0 {
		fBio = 0.90
	}
	absorbedG := 0.0
	for i := 0; i < 60; i++ {
		d := m.GetDiagnostics()
		absorbedG += (d.Ra / fBio) * m.Params.BW / 1000.0
		runSteps(m, 1)
	}
	remainG := (m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] + m.State[StateQsto2Carb] + m.State[StateQstoLiqCarb] + m.State[StateQstoLiq2Carb] + m.State[StateQsto_LipidBound] + m.State[StateQgutCarb] + m.State[StateGPortal]/fBio) / 1000.0
	if math.Abs((remainG+absorbedG)-initCarbG) > 0.25 {
		t.Fatalf("carb mass conservation violated over 60m: remain=%.3fg + absorbed=%.3fg = %.3fg (want %.3fg)",
			remainG, absorbedG, remainG+absorbedG, initCarbG)
	}
}
