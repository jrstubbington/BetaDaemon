package stubbington

import (
	"math"
	"testing"
)

func TestHighXQuadraticRecruitmentGate(t *testing.T) {
	computeUidInsulin := func(x float64) float64 {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		m.State[StateX] = x
		m.State[StateXs] = x
		m.State[StateRup] = 1.0
		m.State[StatePlasmaFFA] = 300.0
		m.SetWallClockHour(12.0)
		m.ClearWakeTime()
		m.SiteAgeHours = 0 // neutral PodAgeEfficacyFactor = 1.0
		m.Disposal.EnableCircadianInsulinSens = false
		m.Disposal.EnableEndoFFAPriming = false // isolate HighX recruitment gate from fasting priming multiplier
		Gp := 150.0 * m.Params.VG
		Gt := 150.0 * m.Params.VG * (m.Params.K1 / m.Params.K2)
		ctx := &StepContext{
			BW:            m.Params.BW,
			WallClockHour: 12.0,
		}
		ins := InsulinOutput{I: m.Params.Ipb + x}
		out, _ := m.Disposal.ComputeDerivatives(m.State, ctx, ins, Gp, Gt, m.Params.Gpb, m.Params.VG, m.DisposalIpb, 0, 0, 300.0)
		basalMuscle := m.Disposal.VmMuscle * Gt / (150.0 + Gt)
		return out.UidMuscle - basalMuscle
	}

	// Compare actual insulin-dependent disposal against linear unboosted scaling at X=5, 150, 600.
	baseAt := func(x float64) float64 {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		Gp := 150.0 * m.Params.VG
		Gt := 150.0 * m.Params.VG * (m.Params.K1 / m.Params.K2)
		muscleScale := (28.1 / m.Params.BW) / (28.0 / 70.0)
		effKm := m.Disposal.KmMuscle * KmMuscleScale
		vmxMatched := (m.Disposal.VmxMuscle * muscleScale) * (effKm + kmMuscleRefGt110) / (m.Disposal.KmMuscle + kmMuscleRefGt110)
		return vmxMatched * x * Gt / (effKm + Gt) * (Gp / Gp)
	}

	lowRatio := computeUidInsulin(5.0) / baseAt(5.0)
	midRatio := computeUidInsulin(150.0) / baseAt(150.0)
	highRatio := computeUidInsulin(600.0) / baseAt(600.0)

	// At X=5 with X_half=150: r=1/30, boost = 0.35*(1/901) ≈ 0.00039 (<0.1%).
	if math.Abs(lowRatio-1.0) > 0.001 {
		t.Errorf("low X=5 recruitment ratio = %.6f, want ~1.000 (<0.1%% boost)", lowRatio)
	}
	// At X=150 (half-saturation): boost = 0.35 * 0.5 = +17.5%.
	wantMid := 1.0 + HighXRecruitmentGain*0.5
	if math.Abs(midRatio-wantMid) > 0.005 {
		t.Errorf("mid X=150 recruitment ratio = %.4f, want %.4f", midRatio, wantMid)
	}
	// At X=600 (r=4): boost = 0.35 * (16/17) ≈ +32.9%, approaching +35%.
	wantHigh := 1.0 + HighXRecruitmentGain*(16.0/17.0)
	if math.Abs(highRatio-wantHigh) > 0.005 {
		t.Errorf("high X=600 recruitment ratio = %.4f, want %.4f", highRatio, wantHigh)
	}
	if !(lowRatio < midRatio && midRatio < highRatio) {
		t.Errorf("expected monotonic recruitment ratios, got low=%.4f mid=%.4f high=%.4f", lowRatio, midRatio, highRatio)
	}
}

func TestNHGUScaleFastingAndHyperglycemia(t *testing.T) {
	if math.Abs(NHGUScale-0.50) > 1e-12 {
		t.Fatalf("NHGUScale = %.4f, want 0.50", NHGUScale)
	}

	evalNHGU := func(bg, ra, gPortal float64, scale float64) float64 {
		m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
		m.Liver.VmaxNHGU *= scale
		m.State[StateGPortal] = gPortal
		m.State[StateGlycogen] = 500.0
		m.State[StateSigma] = math.Max(0, ra-0.5)
		Gp := bg * m.Params.VG
		Gt := bg * m.Params.VG * (m.Params.K1 / m.Params.K2)
		ctx := &StepContext{BW: m.Params.BW, WallClockHour: 12.0}
		ins := InsulinOutput{I: m.Params.Ipb * 10.0, Id: m.Params.Ipb * 6.0}
		gut := GutOutput{Ra: ra}
		endo := EndocrineOutput{}
		out, _ := m.Liver.ComputeDerivatives(m.State, ctx, ins, endo, gut, Gp, Gt, 30.0, 10.0, 0.0)
		return out.NHGUDisposal
	}

	// Fasting normoglycemia (G <= 105, zero portal load): NHGU must stay 0.
	if got := evalNHGU(100.0, 0.0, 0.0, 1.0); got != 0.0 {
		t.Errorf("fasting NHGU = %.6f, want 0.0", got)
	}

	// Postprandial hyperglycemia (G = 220, strong portal drive): NHGU must be exactly 0.50x unscaled.
	scaled := evalNHGU(220.0, 6.0, 30000.0, 1.0)
	unscaled := evalNHGU(220.0, 6.0, 30000.0, 1.0/NHGUScale)
	if unscaled <= 0.05 {
		t.Fatalf("expected non-trivial unscaled hyperglycemic NHGU, got %.4f", unscaled)
	}
	if ratio := scaled / unscaled; math.Abs(ratio-NHGUScale) > 1e-6 {
		t.Errorf("postprandial NHGU ratio = %.6f, want %.6f (scaled=%.4f, unscaled=%.4f)",
			ratio, NHGUScale, scaled, unscaled)
	}
}
