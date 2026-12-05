package stubbington

import (
	"fmt"
	"math"
	"testing"

	"betadaemon/core/solver"
)

func stepModel(m *StubbingtonModel, minutes int) {
	for min := 0; min < minutes; min++ {
		next := solver.Integrate(float64(min), m.GetStateVector(), 1.0, m.Equations)
		m.SetStateVector(next)
	}
}

func TestFastingSteadyState(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)

	derivs0 := m.Equations(0, m.GetStateVector())
	// All pools are exactly balanced at init: glucose, plasma/hepatic insulin,
	// and FFA. The SubQ basal depot is seeded at the niaRatio-blended runtime
	// transit rate (kFast = FiaspKtr under the clinical Fiasp calibration,
	// FiaspKtr 0.03432 < BaseKtr 0.073), so there is no delayed-insulin
	// re-equilibration transient anymore: dIp/dt == 0 and dFFA/dt == 0 both at
	// t = 0 and across a 12h fast (asserted below and in
	// TestArm3aSubQBasalSteadyStateInit).
	checks := []struct {
		name string
		val  float64
		tol  float64
	}{
		{"dGp/dt", derivs0[StateGp], 0.02},
		{"dGt/dt", derivs0[StateGt], 0.02},
		{"dIp/dt", derivs0[StateIp], 1e-4},
		{"dIl/dt", derivs0[StateIl], 1e-4},
		{"dFFA/dt", derivs0[StatePlasmaFFA], 1e-6},
	}
	for _, c := range checks {
		if math.Abs(c.val) > c.tol {
			t.Errorf("t=0 %s = %.6f, want |val| <= %.6f", c.name, c.val, c.tol)
		}
	}

	// Integrate 6 hours (360 min)
	stepModel(m, 360)
	bg6h := m.GetBG()
	if bg6h < 95.0 || bg6h > 125.0 {
		t.Errorf("6h fasting BG = %.2f mg/dL, want in [95, 125]", bg6h)
	}

	// Integrate another 6 hours (total 12h)
	stepModel(m, 360)
	bg12h := m.GetBG()
	if math.IsNaN(bg12h) || math.IsInf(bg12h, 0) || bg12h < 70.0 || bg12h > 140.0 {
		t.Errorf("12h fasting BG = %.2f mg/dL, want finite and stable near 110", bg12h)
	}

	// After 12h the fasting state must still be in exact equilibrium: the SubQ
	// basal depot is seeded at the same niaRatio-blended kFast the runtime
	// ODEs use, so no delayed-insulin sag develops and FFA stays at the 450 mg
	// anchor (2.50 × 180) instead of drifting to the old ≈ 545 mg undershoot.
	derivs12 := m.Equations(720, m.GetStateVector())
	if math.Abs(derivs12[StateIp]) > 1e-3 {
		t.Errorf("t=12h dIp/dt = %.6f, want |val| <= 0.001 (steady state must hold)", derivs12[StateIp])
	}
	if math.Abs(m.State[StatePlasmaFFA]-450.0) > 5.0 {
		t.Errorf("t=12h fasting FFA = %.4f, want |FFA-450| <= 5.0 (no low-insulin lipolysis drift)", m.State[StatePlasmaFFA])
	}
	if math.Abs(derivs12[StatePlasmaFFA]) > 0.01 {
		t.Errorf("t=12h dFFA/dt = %.6f, want |val| <= 0.01 (steady state must hold)", derivs12[StatePlasmaFFA])
	}

	for i, v := range m.GetStateVector() {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Fatalf("state[%d] became NaN/Inf after 12h fasting", i)
		}
		if v < -1e-6 {
			t.Errorf("state[%d] became negative: %.6f", i, v)
		}
	}
}

func TestInsulinMassConservation(t *testing.T) {
	doses := []float64{1.0, 2.0, 5.0, 12.0}
	for _, units := range doses {
		t.Run(fmt.Sprintf("%.1fU", units), func(t *testing.T) {
			m := NewStubbingtonModel(80.0, 110.0, 0.0, 360.0)
			m.Params.Kdeg = 0.0
			m.Insulin.Kdeg = 0.0
			m.InitializeFastingState()

			m.AddInsulin(units)
			expectedPmol := units * 6000.0

			totalAppearedPmol := 0.0
			for min := 0; min < 720; min++ {
				snap := m.GetDiagnostics()
				// Trapezoidal-ish midpoint check via 1-min Euler on RaI or RK4 check:
				// Integrate RaI*BW using midpoint state for tight conservation.
				s0 := make([]float64, len(m.State))
				copy(s0, m.State)
				d1 := m.Equations(float64(min), s0)
				_ = d1

				insMid := func(st []float64) float64 {
					ctx := &StepContext{
						T: 0, TimeSinceMeal: m.CurrentTimeSinceMeal,
						WallClockHour: m.WallClockHour, ActivityLevel: m.ActivityLevel,
						BW: m.Params.BW, BasalInsulinRate: 0,
					}
					insOut, _ := m.Insulin.ComputeDerivatives(st, ctx, 0)
					return insOut.RaI * m.Params.BW
				}

				rateStart := insMid(s0)
				s1 := solver.Integrate(float64(min), s0, 1.0, m.Equations)
				m.SetStateVector(s1)
				rateEnd := insMid(s1)
				totalAppearedPmol += 0.5 * (rateStart + rateEnd) * 1.0

				if m.State[StateTLymph] < -1e-9 {
					t.Fatalf("min %d: StateTLymph went negative (%.6f)", min, m.State[StateTLymph])
				}
				_ = snap
			}

			remainingDepot := m.State[StateT1] + m.State[StateT2] + m.State[StateT3] +
				m.State[StateT4] + m.State[StateT5] + m.State[StateTLymph]
			accounted := totalAppearedPmol + remainingDepot
			relErr := math.Abs(accounted-expectedPmol) / expectedPmol
			if relErr > 0.005 {
				t.Errorf("insulin mass conservation error = %.3f%% (accounted=%.1f, expected=%.1f, appeared=%.1f, rem=%.1f)",
					relErr*100.0, accounted, expectedPmol, totalAppearedPmol, remainingDepot)
			}
		})
	}
}

func TestEquationsPurityAndEquationsInto(t *testing.T) {
	m := NewStubbingtonModel(81.87, 145.0, 1.125, 60.0)
	m.AddMeal(45.0, 15.0, 12.0, 15.0, 3.0, 65.0)
	m.AddInsulin(4.0)
	stepModel(m, 15)

	origPrevBG := m.PrevBG
	origState := make([]float64, len(m.State))
	copy(origState, m.State)

	d1 := m.Equations(0.0, m.State)
	d2 := m.Equations(0.0, m.State)
	dst := make([]float64, NumStates)
	m.EquationsInto(0.0, m.State, dst)

	if m.PrevBG != origPrevBG {
		t.Errorf("Equations mutated m.PrevBG: got %.6f, want %.6f", m.PrevBG, origPrevBG)
	}
	for i := range m.State {
		if m.State[i] != origState[i] {
			t.Errorf("Equations mutated state[%d]: got %.6f, want %.6f", i, m.State[i], origState[i])
		}
		if d1[i] != d2[i] {
			t.Errorf("Equations not deterministic at index %d: %.12f vs %.12f", i, d1[i], d2[i])
		}
		if d1[i] != dst[i] {
			t.Errorf("EquationsInto differs from Equations at index %d: %.12f vs %.12f", i, dst[i], d1[i])
		}
	}
}

func TestPhysiologicalResponses(t *testing.T) {
	// 1. Meal raises BG
	mMeal := NewStubbingtonModel(80.0, 110.0, 1.0, 240.0)
	mMeal.AddMeal(50.0, 15.0, 5.0, 10.0, 2.0, 65.0)
	peakMeal := 110.0
	for min := 0; min < 360; min++ {
		stepModel(mMeal, 1)
		bg := mMeal.GetBG()
		if math.IsNaN(bg) || bg < 0 {
			t.Fatalf("invalid BG during meal sim at min %d: %v", min, bg)
		}
		if bg > peakMeal {
			peakMeal = bg
		}
	}
	if peakMeal < 150.0 || peakMeal > 360.0 {
		t.Errorf("50g unbolused meal peak = %.1f mg/dL, want in [150, 360]", peakMeal)
	}

	// 2. Bolus lowers high BG
	mBolus := NewStubbingtonModel(80.0, 110.0, 1.0, 240.0)
	mBolus.InjectBG(220.0)
	mBolus.AddInsulin(5.0)
	nadirBolus := 220.0
	for min := 0; min < 360; min++ {
		stepModel(mBolus, 1)
		bg := mBolus.GetBG()
		if math.IsNaN(bg) || bg < 20.0 {
			t.Fatalf("invalid BG during bolus sim at min %d: %v", min, bg)
		}
		if bg < nadirBolus {
			nadirBolus = bg
		}
	}
	if nadirBolus >= 170.0 {
		t.Errorf("5U bolus from 220 mg/dL nadir = %.1f mg/dL, expected meaningful drop < 170", nadirBolus)
	}

	// 3. High-fat meal peaks later than low-fat meal
	runMealPeakTime := func(fatG float64) int {
		m := NewStubbingtonModel(80.0, 110.0, 1.0, 240.0)
		m.AddMeal(50.0, 10.0, fatG, 5.0, 2.0, 65.0)
		maxBG := 0.0
		maxMin := 0
		for min := 1; min <= 360; min++ {
			stepModel(m, 1)
			if bg := m.GetBG(); bg > maxBG {
				maxBG = bg
				maxMin = min
			}
		}
		return maxMin
	}
	lowFatPeak := runMealPeakTime(0.0)
	highFatPeak := runMealPeakTime(40.0)
	if highFatPeak <= lowFatPeak {
		t.Errorf("expected high-fat peak (%d min) > low-fat peak (%d min)", highFatPeak, lowFatPeak)
	}

	// 4. Pump suspension triggers cortisol response (proves Ipb reference works)
	mSusp := NewStubbingtonModel(80.0, 110.0, 1.0, 360.0)
	mSusp.SetBasalRate(0.0)
	stepModel(mSusp, 240)
	if mSusp.State[StateCortisol] <= 0.05 {
		t.Errorf("expected StateCortisol > 0.05 after 4h pump suspension, got %.4f", mSusp.State[StateCortisol])
	}

	// 5. T1D dawn-phenomenon circadian sensitivity: higher in evening (20:00) than morning nadir (08:00)
	amSens := CircadianInsulinSensFactor(8.0, 20.0, 0.10)
	pmSens := CircadianInsulinSensFactor(20.0, 20.0, 0.10)
	if pmSens <= amSens {
		t.Errorf("expected T1D PM sensitivity (%.3f) > AM sensitivity (%.3f)", pmSens, amSens)
	}
}

func TestComputeIOB(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	if iob0 := m.ComputeIOB(); iob0 > 0.02 {
		t.Errorf("fasting steady-state IOB = %.4f U, want <= 0.02 U", iob0)
	}

	m.AddInsulin(5.0)
	iobAfter := m.ComputeIOB()
	if math.Abs(iobAfter-5.0) > 0.1 {
		t.Errorf("IOB right after 5.0U bolus = %.3f U, want ~5.0 U", iobAfter)
	}

	stepModel(m, 180)
	iob3h := m.ComputeIOB()
	stepModel(m, 180)
	iob6h := m.ComputeIOB()
	if iob3h >= iobAfter || iob6h >= iob3h {
		t.Errorf("expected monotonic IOB decay: t0=%.2f -> t3h=%.2f -> t6h=%.2f", iobAfter, iob3h, iob6h)
	}
}

func TestHighBGFastingAndRenalPhysiology(t *testing.T) {
	// Below T1D SGLT2-upregulated threshold (200 mg/dL), renal excretion should be 0.
	m180 := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	m180.InjectBG(180.0)
	if snap := m180.GetDiagnostics(); snap.E != 0.0 {
		t.Errorf("RenalExcretion at BG=180 = %.4f, want 0.0", snap.E)
	}

	// At BG=300 mg/dL, renal excretion should match Dalla Man ke1=0.0005*VG (~0.094 mg/kg/min)
	m300 := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	m300.InjectBG(300.0)
	snap := m300.GetDiagnostics()
	if snap.E < 0.05 || snap.E > 0.20 {
		t.Errorf("RenalExcretion at BG=300 = %.4f mg/kg/min, want in [0.05, 0.20]", snap.E)
	}

	// 2h fasting from BG=300 should drop realistically (5-45 mg/dL), not crash >100 mg/dL.
	// Arm 3a: the lower bound accommodates the clinical-Fiasp init transient (basal
	// insulin re-equilibrates downward over the first ~1h, softening early disposal).
	stepModel(m300, 120)
	drop2h := 300.0 - m300.GetBG()
	if drop2h < 5.0 || drop2h > 45.0 {
		t.Errorf("2h fasting drop from BG=300 = %.1f mg/dL (BG=%.1f), want in [5, 45]", drop2h, m300.GetBG())
	}
}

func TestCorrectionBolusTimeCourse(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	m.InjectBG(300.0)
	m.AddInsulin(5.0)

	stepModel(m, 60)
	bg1h := m.GetBG()
	stepModel(m, 120)
	bg3h := m.GetBG()
	stepModel(m, 60)
	bg4h := m.GetBG()

	totalDrop := 300.0 - bg4h
	drop1h := 300.0 - bg1h
	drop1to4h := bg1h - bg4h

	if totalDrop <= 40.0 {
		t.Fatalf("5U correction bolus total 4h drop = %.1f mg/dL, expected > 40", totalDrop)
	}
	if drop1to4h < 0.15*totalDrop {
		t.Errorf("expected >=15%% of total 4h drop to occur after hour 1 (drop1h=%.1f, drop1to4h=%.1f, total=%.1f)",
			drop1h, drop1to4h, totalDrop)
	}

	isf3h := (300.0 - bg3h) / 5.0
	if isf3h < 15.0 || isf3h > 40.0 {
		t.Errorf("implied 3h ISF = %.1f mg/dL/U, want in [15, 40]", isf3h)
	}
}

func TestLargeBolusBinderSlowing(t *testing.T) {
	runNetDrop := func(units float64) (bg1h, bg5h float64) {
		m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
		m.Insulin.EnableDepotPenalty = true
		m.InjectBG(420.0)
		if units > 0 {
			m.AddInsulin(units)
		}
		stepModel(m, 60)
		bg1h = m.GetBG()
		stepModel(m, 240)
		bg5h = m.GetBG()
		return bg1h, bg5h
	}

	base1h, base5h := runNetDrop(0.0)
	s1h, s5h := runNetDrop(2.0)
	l1h, l5h := runNetDrop(8.4)

	eff1hSmall, eff5hSmall := base1h-s1h, base5h-s5h
	eff1hLarge, eff5hLarge := base1h-l1h, base5h-l5h
	if eff5hSmall <= 10.0 || eff5hLarge <= 40.0 {
		t.Fatalf("unexpected insulin-attributable 5h effects: small=%.1f large=%.1f", eff5hSmall, eff5hLarge)
	}
	tailSmall := (eff5hSmall - eff1hSmall) / eff5hSmall
	tailLarge := (eff5hLarge - eff1hLarge) / eff5hLarge
	if tailLarge <= tailSmall {
		t.Errorf("expected 8.4U bolus to deliver a larger tail fraction (>1h) than 2.0U due to Binder depot slowing: tail8.4=%.3f vs tail2.0=%.3f",
			tailLarge, tailSmall)
	}
}

func TestStimulantXRPkAndEGPModifier(t *testing.T) {
	// 1. G_symp = 0 disables sympathetic PK & leaves SympEGPBoost == 1.0
	mOff := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	paramsOff := []float64{1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.01, 0.02, 0.0, 1.0, 0.0, 1.0, 1.0, 1.0}
	mOff.ApplyTuning(paramsOff)
	if mOff.Endocrine.EnableSympathetic {
		t.Fatalf("expected EnableSympathetic=false when params[14]==0")
	}
	mOff.AddStimulantDose(20.0, true)
	stepModel(mOff, 360)
	endoOff := mOff.Endocrine.GetCurrentOutputs(mOff.GetStateVector())
	if endoOff.SympEGPBoost != 1.0 {
		t.Errorf("G_symp=0 SympEGPBoost = %.4f, want 1.0", endoOff.SympEGPBoost)
	}
	if mOff.State[StateSympPlasma] != 0.0 {
		t.Errorf("G_symp=0 StateSympPlasma = %.4f, want 0.0", mOff.State[StateSympPlasma])
	}

	// 2. G_symp = 0.15 with 20 mg XR shows dual-pulse release (IR + 240 min delayed XR),
	//    peaks ~6-8h post-dose, and declines substantially into evening withdrawal (10-16h).
	mOn := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	paramsOn := []float64{1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0, 0.01, 0.02, 0.0, 1.0, 0.15, 1.0, 1.0, 1.0}
	mOn.ApplyTuning(paramsOn)
	if !mOn.Endocrine.EnableSympathetic || mOn.Endocrine.SympGain != 0.15 {
		t.Fatalf("expected EnableSympathetic=true and SympGain=0.15, got %v / %.3f", mOn.Endocrine.EnableSympathetic, mOn.Endocrine.SympGain)
	}

	mOn.AddStimulantDose(20.0, true)
	stepModel(mOn, 180) // 3h (around IR peak before XR release)
	plasma3h := mOn.State[StateSympPlasma]
	gutXR3h := mOn.State[StateSympGutXR]
	if math.Abs(gutXR3h-10.0) > 1e-6 {
		t.Errorf("3h pre-XR StateSympGutXR = %.4f, want 10.0 mg still delayed", gutXR3h)
	}

	stepModel(mOn, 60) // 4h (240 min)
	plasma4h := mOn.State[StateSympPlasma]

	var peakPlasma float64
	var peakMin int
	for m := 241; m <= 960; m++ {
		stepModel(mOn, 1)
		if p := mOn.State[StateSympPlasma]; p > peakPlasma {
			peakPlasma = p
			peakMin = m
		}
	}
	plasma16h := mOn.State[StateSympPlasma]
	endo16h := mOn.Endocrine.GetCurrentOutputs(mOn.GetStateVector())

	if peakPlasma <= plasma4h || peakMin < 330 || peakMin > 480 {
		t.Errorf("expected second XR pulse peak in [330, 480] min above 4h level (%.3f mg), got peak %.3f mg at %d min (3h=%.3f mg)",
			plasma4h, peakPlasma, peakMin, plasma3h)
	}
	if plasma16h >= 0.70*peakPlasma {
		t.Errorf("expected substantial evening withdrawal decay by 16h: 16h=%.3f mg vs peak=%.3f mg", plasma16h, peakPlasma)
	}
	if endo16h.SympEGPBoost <= 1.0 {
		t.Errorf("expected residual SympEGPBoost > 1.0 at 16h, got %.4f", endo16h.SympEGPBoost)
	}
}

func TestBiphasicStimulantWithdrawalAndGlycogenCoupling(t *testing.T) {
	// Verify biphasic M_symp (daytime > 1.05, evening withdrawal < 0.98) and NHGU glycogen suppression
	runCase := func(nhguInhib float64) (boost5h, boost14h, glyc12h float64) {
		m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
		params := []float64{
			1.0, 1.0, 1.0, 1.0, 1.0, 0.0, 1.0, 1.0, 1.5, 1.0,
			0.01, 0.02, 0.0, 1.0, 0.25, 1.0, 1.0, 1.0,
			0.35, nhguInhib,
		}
		m.ApplyTuning(params)
		m.AddStimulantDose(20.0, true)

		for min := 1; min <= 16*60; min++ {
			if min == 5*60 {
				m.AddMeal(60.0, 15.0, 12.0, 20.0, 4.0, 60.0)
				m.AddInsulin(6.0)
			}
			stepModel(m, 1)
			if min == 5*60 {
				boost5h = m.Endocrine.GetCurrentOutputs(m.GetStateVector()).SympEGPBoost
			} else if min == 12*60 {
				glyc12h = m.State[StateGlycogen]
			} else if min == 14*60 {
				boost14h = m.Endocrine.GetCurrentOutputs(m.GetStateVector()).SympEGPBoost
			}
		}
		return boost5h, boost14h, glyc12h
	}

	b5NoInhib, b14NoInhib, glycNoInhib := runCase(0.0)
	b5WithInhib, b14WithInhib, glycWithInhib := runCase(0.50)

	if b5WithInhib <= 1.05 {
		t.Errorf("expected daytime (+5h) SympEGPBoost > 1.05, got %.4f", b5WithInhib)
	}
	if b14WithInhib >= 0.98 {
		t.Errorf("expected evening withdrawal (+14h) SympEGPBoost < 0.98, got %.4f (noInhib=%.4f)", b14WithInhib, b14NoInhib)
	}
	if glycWithInhib >= glycNoInhib {
		t.Errorf("expected SympNHGUInhib=0.50 to lower +12h StateGlycogen vs 0.0: %.2f >= %.2f", glycWithInhib, glycNoInhib)
	}
	_ = b5NoInhib
}

func TestT1DCounterRegulationImpulseNoTrampoline(t *testing.T) {
	// 1. 5U zero-carb bolus from BG=120 must predict realistic 30-58 mg/dL nadir
	//    instead of bouncing on an artificial ~63-70 mg/dL trampoline.
	m := NewStubbingtonModel(81.87, 110.0, 1.05, 360.0)
	m.SetWallClockHour(17.0)
	m.InjectBG(120.0)
	m.AddInsulin(5.0)
	minBG := 999.0
	for min := 0; min <= 360; min++ {
		if pbg := m.GetPlasmaBG(); pbg < minBG {
			minBG = pbg
		}
		stepModel(m, 1)
	}
	if minBG < 30.0 || minBG > 58.0 {
		t.Errorf("5U zero-carb bolus from BG=120 nadir = %.2f mg/dL, want in [30.0, 58.0]", minBG)
	}

	// 2. 8U crash from BG=120 must keep StateEpiEffect bounded within [0, 1.001]
	m8 := NewStubbingtonModel(81.87, 110.0, 1.05, 360.0)
	m8.SetWallClockHour(17.0)
	m8.InjectBG(120.0)
	m8.AddInsulin(8.0)
	for min := 0; min <= 360; min++ {
		epi := m8.State[StateEpiEffect]
		if epi < -1e-6 || epi > 1.001 {
			t.Fatalf("min %d: StateEpiEffect = %.6f out of [0, 1.001]", min, epi)
		}
		stepModel(m8, 1)
	}

	// 3. 2.5U correction bolus from BG=220 staying >90 mg/dL must not trigger counter-regulation
	m220 := NewStubbingtonModel(81.87, 110.0, 1.05, 360.0)
	m220.SetWallClockHour(17.0)
	m220.InjectBG(220.0)
	m220.AddInsulin(2.5)
	maxEpi, maxSRG, min220 := 0.0, 0.0, 999.0
	for min := 0; min <= 360; min++ {
		if pbg := m220.GetPlasmaBG(); pbg < min220 {
			min220 = pbg
		}
		if m220.State[StateEpiEffect] > maxEpi {
			maxEpi = m220.State[StateEpiEffect]
		}
		if m220.State[StateSRGlucagon] > maxSRG {
			maxSRG = m220.State[StateSRGlucagon]
		}
		stepModel(m220, 1)
	}
	if min220 <= 90.0 {
		t.Fatalf("expected 2.5U from BG=220 to stay >90 mg/dL, got %.1f", min220)
	}
	if maxEpi >= 0.01 || maxSRG >= 0.01 {
		t.Errorf("expected no counter-regulation while BG > 90 (min=%.1f), got maxEpi=%.4f maxSRG=%.4f", min220, maxEpi, maxSRG)
	}
}
