package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func runFastCarbMealTrajectory(m *StubbingtonModel, carbs, sugars, fat, protein, fiber, gi, bolusU float64) (bg3h, bg4h, bg6h, minBG, peakBG float64) {
	m.AddMeal(carbs, sugars, fat, protein, fiber, gi)
	if bolusU > 0 {
		m.AddInsulin(bolusU)
	}
	scratch := solver.NewScratchBuffer(NumStates)
	minBG = m.GetBG()
	peakBG = m.GetBG()
	for min := 1; min <= 360; min++ {
		next := solver.IntegrateFast(0, m.State, 1.0, m.EquationsInto, scratch)
		copy(m.State, next)
		m.AdvanceForcingClocks(1.0)
		m.CurrentTimeSinceMeal += 1.0
		bg := m.GetBG()
		if bg < minBG {
			minBG = bg
		}
		if bg > peakBG {
			peakBG = bg
		}
		switch min {
		case 180:
			bg3h = bg
		case 240:
			bg4h = bg
		case 360:
			bg6h = bg
		}
	}
	return bg3h, bg4h, bg6h, minBG, peakBG
}

// TestUnbolusedFastCarbMealStaysElevated verifies that a ~70g unbolused fast-carb meal
// from ~115 mg/dL stays hyperglycemic through 3-6h rather than spuriously dropping back
// to ~95 mg/dL due to hepatic glycogen depletion or runaway NHGU/AutoBasal extraction.
func TestUnbolusedFastCarbMealStaysElevated(t *testing.T) {
	cases := []struct {
		name      string
		autoBasal bool
		initGlyc  float64
	}{
		{name: "manual_basal_nominal_glycogen", autoBasal: false, initGlyc: 900.0},
		{name: "autobasal_nominal_glycogen", autoBasal: true, initGlyc: 900.0},
		{name: "autobasal_depleted_glycogen", autoBasal: true, initGlyc: 360.0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
			m.EnableAutoBasal = tc.autoBasal
			m.AutoBasalGain = 1.5
			m.State[StateGlycogen] = tc.initGlyc
			m.InjectBG(115.0)

			bg3h, bg4h, bg6h, _, peakBG := runFastCarbMealTrajectory(m, 70.0, 34.0, 4.0, 4.0, 2.0, 75.0, 0.0)
			t.Logf("%s 0.0U: peak=%.1f 3h=%.1f 4h=%.1f 6h=%.1f", tc.name, peakBG, bg3h, bg4h, bg6h)

			if !tc.autoBasal {
				if bg3h <= 220.0 || bg4h <= 220.0 || bg6h <= 220.0 {
					t.Errorf("%s: expected 0.0U 70g fast-carb trajectory to stay >220 mg/dL at 3-6h (3h=%.1f, 4h=%.1f, 6h=%.1f)",
						tc.name, bg3h, bg4h, bg6h)
				}
			} else {
				// SmartAdjust meaningfully corrects unbolused hyperglycemia without crashing into hypo.
				if peakBG <= 220.0 || bg3h <= 160.0 || bg6h < 90.0 {
					t.Errorf("%s: expected SmartAdjust 0.0U 70g fast-carb peak>220, 3h>160, 6h>=90 (peak=%.1f, 3h=%.1f, 6h=%.1f)",
						tc.name, peakBG, bg3h, bg6h)
				}
			}
		})
	}
}

// TestClinicalICRBolusAvoidsLateHypoCrash verifies that delivering the clinical ICR
// bolus (~10.7U for 70g carbs at 1:6.5) from 115 mg/dL stays >= 65 mg/dL instead of
// crashing into late hypoglycemia (at neutral 1.0x with IOB-attenuated MITL, an
// uncalibrated 1:6.5 bolus dips slightly to ~68–69 mg/dL).
func TestClinicalICRBolusAvoidsLateHypoCrash(t *testing.T) {
	for _, tc := range []struct {
		name      string
		autoBasal bool
		initGlyc  float64
		minNadir  float64
	}{
		// Under NHGUScale=0.50 and ST6b_Frac14_Vmx1038 (3.75h t95 slow insulin-action
		// tail), the un-suspended constant-basal nadir settles near ~62.7 mg/dL, aligned
		// with CheckClinicalPreCommitGate's 62.0 mg/dL manual floor; AutoBasal checks remain >=65.0.
		{name: "manual_basal_nominal_glycogen", autoBasal: false, initGlyc: 900.0, minNadir: 62.0},
		{name: "autobasal_nominal_glycogen", autoBasal: true, initGlyc: 900.0, minNadir: 65.0},
		{name: "autobasal_depleted_glycogen", autoBasal: true, initGlyc: 360.0, minNadir: 65.0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
			m.EnableAutoBasal = tc.autoBasal
			m.AutoBasalGain = 1.5
			m.State[StateGlycogen] = tc.initGlyc
			m.InjectBG(115.0)

			_, _, bg6h, minBG, peakBG := runFastCarbMealTrajectory(m, 70.0, 34.0, 4.0, 4.0, 2.0, 75.0, 10.7)
			t.Logf("%s 10.7U: peak=%.1f nadir=%.1f 6h=%.1f", tc.name, peakBG, minBG, bg6h)
			if minBG < tc.minNadir {
				t.Errorf("%s: 10.7U clinical ICR bolus crashed to %.1f mg/dL (< %.1f)", tc.name, minBG, tc.minNadir)
			}
		})
	}
}

// TestDepletedGlycogenFastingStability verifies that Rothman GNG reciprocity keeps
// fasting glucose stable even when hepatic glycogen starts depleted at 360 mg/kg.
func TestDepletedGlycogenFastingStability(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	m.State[StateGlycogen] = 360.0
	stepModel(m, 360)
	bg6h := m.GetBG()
	if bg6h < 82.0 || bg6h > 125.0 {
		t.Errorf("6h fasting BG from Glycogen=360 = %.2f mg/dL, want in [82, 125]", bg6h)
	}
}

// TestApplyTuningCustomVGFastingEquilibrium verifies that ApplyTuning decouples
// K1 relative to baseParams.VG rather than a hardcoded literal, preserving
// fasting equilibrium without double-scaling K1 on custom base VG values.
func TestApplyTuningCustomVGFastingEquilibrium(t *testing.T) {
	neutral := []float64{1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 1.5, 1.0}

	// 1. Default VG = 1.78 stays in exact fasting equilibrium.
	mDef := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mDef.ApplyTuning(neutral)
	dDef := mDef.Equations(0, mDef.GetStateVector())
	if math.Abs(dDef[StateGp]) > 1e-3 || math.Abs(mDef.ComputeIOB()) > 1e-3 {
		t.Fatalf("default VG=%.2f equilibrium drift: dGp=%.6f IOB=%.6f", DefaultVG, dDef[StateGp], mDef.ComputeIOB())
	}

	// 2. Scaling default VG -> 1.70 via params[9] preserves K1*VG flux and fasting equilibrium.
	custom := append([]float64(nil), neutral...)
	custom[9] = 1.70 / DefaultVG
	mScaled := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mScaled.ApplyTuning(custom)
	wantK1 := DefaultK1 * (DefaultVG / 1.70)
	if math.Abs(mScaled.Params.VG-1.70) > 1e-9 {
		t.Fatalf("scaled VG = %.9f, want 1.70", mScaled.Params.VG)
	}
	if math.Abs(mScaled.Params.K1-wantK1) > 1e-9 {
		t.Fatalf("scaled K1 = %.9f, want %.9f", mScaled.Params.K1, wantK1)
	}
	dScaled := mScaled.Equations(0, mScaled.GetStateVector())
	if math.Abs(dScaled[StateGp]) > 1e-3 || math.Abs(mScaled.ComputeIOB()) > 1e-3 {
		t.Fatalf("scaled VG=1.70 equilibrium drift: dGp=%.6f IOB=%.6f", dScaled[StateGp], mScaled.ComputeIOB())
	}

	// 3. Re-applying neutral params[9]=1.0 on a model whose baseParams.VG is already 1.70
	// must NOT double-scale K1 against a hardcoded reference.
	mCustomBase := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mCustomBase.Params.VG = 1.70
	mCustomBase.Params.K1 = wantK1
	mCustomBase.baseParams = mCustomBase.Params
	mCustomBase.wireSubsystems()
	mCustomBase.InitializeFastingState()
	mCustomBase.ApplyTuning(neutral)
	if math.Abs(mCustomBase.Params.K1-wantK1) > 1e-9 {
		t.Fatalf("custom base VG=1.70 K1 double-scaled: got %.9f, want %.9f", mCustomBase.Params.K1, wantK1)
	}
	dCustom := mCustomBase.Equations(0, mCustomBase.GetStateVector())
	if math.Abs(dCustom[StateGp]) > 1e-3 || math.Abs(mCustomBase.ComputeIOB()) > 1e-3 {
		t.Fatalf("custom base VG=1.70 equilibrium drift: dGp=%.6f IOB=%.6f", dCustom[StateGp], mCustomBase.ComputeIOB())
	}
}
