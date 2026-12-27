package stubbington

import (
	"math"
	"testing"
)

func TestKmMuscleMatchedAtBG110AndSharpensHighBG(t *testing.T) {
	if math.Abs(KmMuscleScale-0.65) > 1e-12 {
		t.Fatalf("KmMuscleScale = %.4f, want 0.65", KmMuscleScale)
	}

	evalAtGt := func(gt float64) (got, unscaled float64) {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		m.State[StateX] = 100.0
		m.State[StateXs] = 100.0
		m.State[StateRup] = 1.0
		m.State[StatePlasmaFFA] = 300.0
		m.SiteAgeHours = 0
		m.Disposal.EnableCircadianInsulinSens = false
		m.Disposal.EnableEndoFFAPriming = false // isolate KmMuscle scaling from fasting priming multiplier
		m.ClearWakeTime()

		Gp := 110.0 * m.Params.VG
		ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0}
		ins := InsulinOutput{I: m.Params.Ipb + 100.0}
		out, _ := m.Disposal.ComputeDerivatives(m.State, ctx, ins, Gp, gt, m.Params.Gpb, m.Params.VG, m.DisposalIpb, 0, 0, 300.0)
		basalMuscle := m.Disposal.VmMuscle * gt / (150.0 + gt)
		got = out.UidMuscle - basalMuscle

		// Compute equivalent unscaled UidMuscleInsulin at the same effectiveX / recruitment.
		satX := 100.0
		r := satX / HighXRecruitmentHalfSat
		satX *= 1.0 + HighXRecruitmentGain*(r*r/(1.0+r*r))
		muscleScale := (28.1 / m.Params.BW) / (28.0 / 70.0)
		unscaled = (m.Disposal.VmxMuscle * muscleScale) * satX * gt / (m.Disposal.KmMuscle + gt)
		return got, unscaled
	}

	// Exact match at BG = 110 (Gt = kmMuscleRefGt110).
	got110, ref110 := evalAtGt(kmMuscleRefGt110)
	if math.Abs(got110-ref110) > 1e-6 {
		t.Errorf("at BG=110 (Gt=%.2f): matched=%.6f, unscaled=%.6f", kmMuscleRefGt110, got110, ref110)
	}

	// Softer uptake above BG = 110 due to earlier Michaelis-Menten saturation.
	gt240 := 240.0 * 1.88 * (0.065 / 0.079)
	got240, ref240 := evalAtGt(gt240)
	if got240 >= ref240 {
		t.Errorf("at BG=240: expected matched (%.4f) < unscaled (%.4f)", got240, ref240)
	}

	// Stronger clearance below BG = 110 (matching Vmx upward at lower Km).
	gt75 := 75.0 * 1.88 * (0.065 / 0.079)
	got75, ref75 := evalAtGt(gt75)
	if got75 <= ref75 {
		t.Errorf("at BG=75: expected matched (%.4f) > unscaled (%.4f)", got75, ref75)
	}
}

func TestDenseMealOnsetLagThresholds(t *testing.T) {
	evalDerivs := func(visc, fatG float64) (fundusLoss, antrumToLiq float64) {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		m.Gut.ActiveViscosity = visc
		m.State[StateQsto1Carb] = 30000.0
		m.State[StateQsto1_Antrum] = 15000.0 // antralFrac = 1/3
		m.State[StateQstoFat] = fatG * 1000.0
		m.State[StateGhrelin] = 0.0
		ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0}
		_, d := m.Gut.ComputeDerivatives(m.State, ctx, m.Params.Ipb, 120.0)
		// -d[StateQsto1Carb] is fundusToAntrum; grindingRate = fundusToAntrum - d[StateQsto1_Antrum]
		fundusLoss = -d[StateQsto1Carb]
		antrumToLiq = fundusLoss - d[StateQsto1_Antrum]
		return fundusLoss, antrumToLiq
	}

	// Strict no-op when viscosity is 0 or below threshold (0.45), even with high fat (25g).
	fZero, gZero := evalDerivs(0.0, 25.0)
	fLowV, gLowV := evalDerivs(0.40, 25.0)
	if math.Abs(fZero-fLowV) > 1e-9 || math.Abs(gZero-gLowV) > 1e-9 {
		t.Errorf("expected no-op below viscosity threshold: (%.4f,%.4f) vs (%.4f,%.4f)", fZero, gZero, fLowV, gLowV)
	}

	// Strict no-op when fat < 10g, even with high viscosity (0.55).
	fLowF, gLowF := evalDerivs(0.55, 5.0)
	fBaseLowF, gBaseLowF := evalDerivs(0.0, 5.0)
	if math.Abs(fLowF-fBaseLowF) > 1e-9 || math.Abs(gLowF-gBaseLowF) > 1e-9 {
		t.Errorf("expected no-op below fat threshold: (%.4f,%.4f) vs (%.4f,%.4f)", fLowF, gLowF, fBaseLowF, gBaseLowF)
	}

	// Active when viscosity >= 0.45 AND fat >= 10g: fundus transit slows to exactly 0.60x.
	fActive, gActive := evalDerivs(0.55, 25.0)
	if ratio := fActive / fZero; math.Abs(ratio-DenseMealFundusMult) > 1e-6 {
		t.Errorf("dense meal fundus transit ratio = %.6f, want %.6f", ratio, DenseMealFundusMult)
	}
	// At antralFrac = 1/3, cubic (K=0.40, mult=2.0) slows early grinding vs quadratic (K=0.35, mult=1.8).
	if gActive >= gZero {
		t.Errorf("expected slower early grinding at antralFrac=1/3 under dense lag: active=%.4f base=%.4f", gActive, gZero)
	}
}

func TestDenseStarchSmoothFatProteinBrake(t *testing.T) {
	evalPyloricTarget := func(valid bool, visc, fatG, protG float64) float64 {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		m.Gut.ActiveMatrixValid = valid
		m.Gut.ActiveViscosity = visc
		// Large carb pool keeps fatFrac (~0.17 at 24g fat) well below FatFracBrakeStart (0.35)
		// so only gastricFatBrake * DenseStarchBrake varies across inputs.
		m.State[StateQsto1Carb] = 120000.0
		m.State[StateQstoFat] = fatG * 1000.0
		m.State[StateQstoProt] = protG * 1000.0
		m.State[StateGhrelin] = 0.0
		m.State[StatePyloricBrake] = 0.0
		ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0}
		_, d := m.Gut.ComputeDerivatives(m.State, ctx, m.Params.Ipb, 120.0)
		// d[StatePyloricBrake] = (targetBrakeStrength - 0) / 12.0
		return d[StatePyloricBrake] * 12.0
	}

	// Strict no-op when ActiveMatrixValid is false, or at/below any start threshold.
	for _, tc := range []struct {
		name              string
		valid             bool
		visc, fatG, protG float64
	}{
		{"invalid_matrix", false, 0.60, 24.0, 24.0},
		{"visc_at_start", true, DenseStarchViscStart, 24.0, 24.0},
		{"fat_at_start", true, 0.60, 12.0, 24.0},
		{"prot_at_start", true, 0.60, 24.0, 12.0},
	} {
		got := evalPyloricTarget(tc.valid, tc.visc, tc.fatG, tc.protG)
		want := evalPyloricTarget(false, tc.visc, tc.fatG, tc.protG)
		if math.Abs(got-want) > 1e-9 {
			t.Errorf("%s: targetBrake=%.9f, want baseline=%.9f", tc.name, got, want)
		}
	}

	// Strictly monotonic and smooth extra brake across visc in (0.45, 0.55), fat in (12, 24), prot in (12, 24).
	prevDelta := 0.0
	for i := 1; i <= 10; i++ {
		f := float64(i) / 10.0
		v, fat, prot := DenseStarchViscStart+f*DenseStarchViscSpan, 12.0+f*12.0, 12.0+f*12.0
		curDelta := evalPyloricTarget(true, v, fat, prot) - evalPyloricTarget(false, v, fat, prot)
		if curDelta < prevDelta-1e-9 {
			t.Errorf("non-monotonic extra brake at step %d: cur=%.6f < prev=%.6f", i, curDelta, prevDelta)
		}
		if curDelta-prevDelta > 0.08 {
			t.Errorf("unexpected jump at step %d: cur=%.6f prev=%.6f", i, curDelta, prevDelta)
		}
		prevDelta = curDelta
	}

	// Full saturation (0.75x gastricFatBrake) matches exact analytical reduction.
	base := evalPyloricTarget(false, 0.55, 24.0, 24.0)
	sat := evalPyloricTarget(true, 0.55, 24.0, 24.0)
	if sat <= base+0.08 {
		t.Errorf("expected substantial dense-starch brake increase at saturation: sat=%.6f base=%.6f", sat, base)
	}
	if math.Abs(evalPyloricTarget(true, 0.70, 24.0, 24.0)-sat) > 1e-9 {
		t.Errorf("expected viscosity ramp to saturate flat above 0.55: got %.9f want %.9f",
			evalPyloricTarget(true, 0.70, 24.0, 24.0), sat)
	}
	if got := smoothstep01(0.5); math.Abs(got-0.5) > 1e-12 {
		t.Errorf("smoothstep01(0.5) = %.12f, want 0.5", got)
	}
	if math.Abs((1.0-sat)-0.75*(1.0-base)) > 1e-9 {
		t.Errorf("saturated remaining constraint = %.9f, want exact 0.75x baseline (%.9f)",
			1.0-sat, 0.75*(1.0-base))
	}
}
