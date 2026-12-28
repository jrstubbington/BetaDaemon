package stubbington

import (
	"math"
	"testing"
)

func TestKmMuscleMatchedAtBG110AndSharpensHighBG(t *testing.T) {
	if math.Abs(KmMuscleScale-(0.65*0.62*0.60)) > 1e-12 {
		t.Fatalf("KmMuscleScale = %.6f, want %.6f", KmMuscleScale, 0.65*0.62*0.60)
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
