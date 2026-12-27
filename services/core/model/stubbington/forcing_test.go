package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestNumStatesUnchanged(t *testing.T) {
	if NumStates != 53 {
		t.Fatalf("NumStates = %d, want 53 (two-stage liquid stomach + StateHepaticGKAct + StateCapillaryPerf + StateNEATSens + StateEndoFFA)", NumStates)
	}
	if DefaultADawn != 0.20 || DefaultAFotf != 0.40 || DefaultAFotfIR != 0.0 || DefaultSympGain != 0.30 {
		t.Fatalf("unexpected validated defaults: ADawn=%.2f AFotf=%.2f AFotfIR=%.2f SympGain=%.2f",
			DefaultADawn, DefaultAFotf, DefaultAFotfIR, DefaultSympGain)
	}
	m := NewStubbingtonModel(81.87, 110.0, 1.0, 360.0)
	if m.Params.ADawn != 0.20 || m.Params.AFotf != 0.40 || m.Params.AFotfIR != 0.0 || m.Endocrine.SympGain != 0.30 {
		t.Fatalf("model init defaults mismatch: ADawn=%.2f AFotf=%.2f AFotfIR=%.2f SympGain=%.2f",
			m.Params.ADawn, m.Params.AFotf, m.Params.AFotfIR, m.Endocrine.SympGain)
	}
}

func TestZeroForcingMatchesBaseline(t *testing.T) {
	base := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	base.SetDawnAndFOTF(0, 0)
	base.WallClockHour = 6.5
	base.ClearWakeTime()

	withWake := base.Clone().(*StubbingtonModel)
	withWake.SetMinutesSinceWake(45.0) // AFotf=0 must still keep FOTFMult == 1.0

	dBase := base.Equations(0, base.GetStateVector())
	dWake := withWake.Equations(0, withWake.GetStateVector())
	for i := 0; i < NumStates; i++ {
		if dBase[i] != dWake[i] {
			t.Fatalf("state[%d] derivative mismatch with zero forcing: base=%.12f wake=%.12f", i, dBase[i], dWake[i])
		}
	}

	diag := withWake.GetDiagnostics()
	if diag.DawnMult != 1.0 || diag.FOTFMult != 1.0 || diag.CaffeineEGPMult != 1.0 || diag.CaffeineISFactor != 1.0 {
		t.Fatalf("expected all zero-forcing multipliers == 1.0, got dawn=%.6f fotf=%.6f caffEGP=%.6f caffIS=%.6f",
			diag.DawnMult, diag.FOTFMult, diag.CaffeineEGPMult, diag.CaffeineISFactor)
	}

	// Verify 12h fasting stability holds when all forcing terms are zero.
	stepModel(base, 720)
	bg := base.GetBG()
	if math.IsNaN(bg) || math.IsInf(bg, 0) || bg < 75.0 || bg > 135.0 {
		t.Fatalf("12h zero-forcing fasting BG = %.2f mg/dL, want in [75, 135]", bg)
	}
}

func TestCircadianDawnCurve(t *testing.T) {
	if got := ClampADawn(-0.1); got != MinADawn {
		t.Fatalf("ClampADawn(-0.1) = %.3f, want %.3f", got, MinADawn)
	}
	if got := ClampADawn(0.9); got != MaxADawn {
		t.Fatalf("ClampADawn(0.9) = %.3f, want %.3f", got, MaxADawn)
	}

	// Peak at 06:30 local
	peak := CircadianDawnEGPFactor(DawnCenterHour, 0.20)
	if math.Abs(peak-1.20) > 1e-12 {
		t.Fatalf("CircadianDawnEGPFactor(6.5, 0.20) = %.12f, want 1.20", peak)
	}

	// Symmetric at +/- 1.5h around 06:30 (05:00 and 08:00)
	m5 := CircadianDawnEGPFactor(5.0, 0.20)
	m8 := CircadianDawnEGPFactor(8.0, 0.20)
	if math.Abs(m5-m8) > 1e-12 {
		t.Fatalf("dawn symmetry failed: 05:00=%.12f vs 08:00=%.12f", m5, m8)
	}

	// Midnight wraparound: 23:30 and 00:30 are equidistant (~7h and ~6h? Let's compare 18:30 vs 18:30-12h=06:30+12h)
	// Specifically 00:00 and 13:00 are both 6.5h away from 06:30.
	m0 := CircadianDawnEGPFactor(0.0, 0.20)
	m13 := CircadianDawnEGPFactor(13.0, 0.20)
	if math.Abs(m0-m13) > 1e-12 {
		t.Fatalf("midnight wraparound symmetry failed: 00:00=%.12f vs 13:00=%.12f", m0, m13)
	}
	// Evening baseline near 1.0 at 18:30 (12h away = 8 sigma)
	m1830 := CircadianDawnEGPFactor(18.5, 0.20)
	if math.Abs(m1830-1.0) > 1e-6 {
		t.Fatalf("18:30 dawn factor = %.9f, want ~1.0", m1830)
	}
}

func TestFOTFPulseCurve(t *testing.T) {
	if got := ClampAFotf(-0.1); got != MinAFotf {
		t.Fatalf("ClampAFotf(-0.1) = %.3f, want %.3f", got, MinAFotf)
	}
	if got := ClampAFotf(0.9); got != MaxAFotf {
		t.Fatalf("ClampAFotf(0.9) = %.3f, want %.3f", got, MaxAFotf)
	}

	if got := FOTFPulse(-5); got != 0 {
		t.Fatalf("FOTFPulse(-5) = %.6f, want 0", got)
	}
	if got := FOTFPulse(0); got != 0 {
		t.Fatalf("FOTFPulse(0) = %.6f, want 0", got)
	}
	if got := FOTFPulse(240.1); got != 0 {
		t.Fatalf("FOTFPulse(240.1) = %.6f, want 0", got)
	}
	if got := FOTFPulse(FOTFPeakMin); math.Abs(got-1.0) > 1e-12 {
		t.Fatalf("FOTFPulse(45) = %.12f, want 1.0", got)
	}
	if got := FOTFEGPFactor(45.0, 0.20); math.Abs(got-1.20) > 1e-12 {
		t.Fatalf("FOTFEGPFactor(45, 0.20) = %.12f, want 1.20", got)
	}
	if got := FOTFEGPFactor(250.0, 0.20); got != 1.0 {
		t.Fatalf("FOTFEGPFactor(250, 0.20) = %.6f, want 1.0", got)
	}
}

func TestDawnAndFOTFMorningFastingDrift(t *testing.T) {
	// Compare 04:00 -> 10:00 fasting trajectory with Dawn=0.20 + FOTF=0.20 (wake 07:00)
	// against zero-forcing baseline.
	base := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	base.SetDawnAndFOTF(0, 0)
	base.WallClockHour = 4.0
	base.ClearWakeTime()

	morning := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	morning.SetDawnAndFOTF(DefaultADawn, DefaultAFotf)
	morning.WallClockHour = 4.0
	morning.ClearWakeTime()

	maxMorningBG := 0.0
	for m := 0; m < 360; m++ {
		if m == 180 {
			// Wake at 07:00 local time
			morning.SetMinutesSinceWake(0)
		}
		bNext := solver.Integrate(float64(m), base.GetStateVector(), 1.0, base.Equations)
		base.SetStateVector(bNext)
		base.AdvanceWallClock(1.0)

		mNext := solver.Integrate(float64(m), morning.GetStateVector(), 1.0, morning.Equations)
		morning.SetStateVector(mNext)
		morning.AdvanceWallClock(1.0)

		if bg := morning.GetBG(); bg > maxMorningBG {
			maxMorningBG = bg
		}
	}

	drift := morning.GetBG() - base.GetBG()
	if drift <= 5.0 {
		t.Fatalf("expected realistic positive morning BG drift (>5 mg/dL) from Dawn+FOTF, got %.2f (morning=%.2f base=%.2f)",
			drift, morning.GetBG(), base.GetBG())
	}
	if maxMorningBG >= 200.0 {
		t.Fatalf("Dawn+FOTF caused runaway hyperglycemia: peak BG = %.2f mg/dL, want < 200", maxMorningBG)
	}
	for i, v := range morning.GetStateVector() {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < -1e-6 {
			t.Fatalf("morning state[%d] invalid after 6h integration: %v", i, v)
		}
	}
}

func TestCaffeinePKPD(t *testing.T) {
	// Bateman curve should rise from 0 at t=0, peak near 45-60 min, and drop to 0 past 1080 min.
	if got := CaffeineBatemanMg(150.0, 0); got != 0 {
		t.Fatalf("CaffeineBatemanMg(0) = %.6f, want 0", got)
	}
	if got := CaffeineBatemanMg(150.0, CaffeineWindowMin+1); got != 0 {
		t.Fatalf("CaffeineBatemanMg(>18h) = %.6f, want 0", got)
	}
	c45 := CaffeineBatemanMg(150.0, 45.0)
	c60 := CaffeineBatemanMg(150.0, 60.0)
	c240 := CaffeineBatemanMg(150.0, 240.0)
	if c60 <= 0 || c45 <= 0 || c240 >= c60 {
		t.Fatalf("unexpected Bateman profile: c45=%.2f c60=%.2f c240=%.2f", c45, c60, c240)
	}

	// Saturation caps under extreme dose (1000 mg).
	hugeNorm := NormalizedCaffeineLoad(1000.0)
	if is := CaffeinePeripheralISFactor(hugeNorm); math.Abs(is-0.75) > 1e-12 {
		t.Fatalf("saturated CaffeinePeripheralISFactor = %.6f, want 0.75", is)
	}
	if egp := CaffeineHepaticEGPFactor(hugeNorm); math.Abs(egp-1.15) > 1e-12 {
		t.Fatalf("saturated CaffeineHepaticEGPFactor = %.6f, want 1.15", egp)
	}

	// Compare baseline vs 46 mg (Diet Coke) vs 130 mg (Espresso) at t=60m post-ingestion
	// with circulating plasma insulin (give a 1U bolus so U_mus > 0).
	makeModelWithInsulin := func(caffMg, carbsG float64) *StubbingtonModel {
		m := NewStubbingtonModel(81.87, 130.0, 1.125, 360.0)
		m.SetDawnAndFOTF(0, 0)
		m.AddInsulin(1.0)
		if carbsG > 0 {
			m.AddMeal(carbsG, 0, 0, 0, 0, 60)
		}
		if caffMg > 0 {
			m.AddCaffeineDoseAtOffset(60.0, caffMg)
		}
		// Step 10m so insulin reaches interstitial/GLUT4 cascade
		for min := 0; min < 10; min++ {
			next := solver.Integrate(float64(min), m.GetStateVector(), 1.0, m.Equations)
			m.SetStateVector(next)
			m.AdvanceWallClock(1.0)
		}
		return m
	}

	mBase := makeModelWithInsulin(0, 0)
	mDietCoke := makeModelWithInsulin(46.0, 0)
	mEspresso := makeModelWithInsulin(130.0, 5.0)

	dBase := mBase.GetDiagnostics()
	dCoke := mDietCoke.GetDiagnostics()
	dEsp := mEspresso.GetDiagnostics()

	if dCoke.ActiveCaffeineMg <= 0 || dCoke.CaffeineISFactor >= 1.0 || dCoke.CaffeineEGPMult <= 1.0 {
		t.Fatalf("Diet Coke 46mg diagnostics unexpected: %+v", dCoke)
	}
	if dEsp.ActiveCaffeineMg <= dCoke.ActiveCaffeineMg {
		t.Fatalf("Espresso 130mg active caffeine (%.2f) should exceed Diet Coke 46mg (%.2f)", dEsp.ActiveCaffeineMg, dCoke.ActiveCaffeineMg)
	}
	if dCoke.Uid >= dBase.Uid {
		t.Fatalf("expected Diet Coke peripheral IR to lower Uid: base=%.4f dietCoke=%.4f", dBase.Uid, dCoke.Uid)
	}
	if dCoke.EGP <= dBase.EGP {
		t.Fatalf("expected Diet Coke catecholamine nudge to raise EGP: base=%.4f dietCoke=%.4f", dBase.EGP, dCoke.EGP)
	}
	if dEsp.CaffeineISFactor >= dCoke.CaffeineISFactor || dEsp.CaffeineEGPMult <= dCoke.CaffeineEGPMult {
		t.Fatalf("expected Espresso forcing stronger than Diet Coke: esp=(IS %.4f EGP %.4f) coke=(IS %.4f EGP %.4f)",
			dEsp.CaffeineISFactor, dEsp.CaffeineEGPMult, dCoke.CaffeineISFactor, dCoke.CaffeineEGPMult)
	}

	// Verify Clone deep-copies CaffeineDoses and Equations(0, s) == Equations(4, s) clock invariance holds.
	clone := mEspresso.Clone().(*StubbingtonModel)
	clone.AddCaffeineDose(200.0)
	if len(clone.CaffeineDoses) == len(mEspresso.CaffeineDoses) {
		t.Fatalf("Clone() aliased CaffeineDoses slice")
	}

	mInv := NewStubbingtonModel(81.87, 130.0, 1.125, 360.0)
	mInv.SetDawnAndFOTF(0.20, 0.20)
	mInv.WallClockHour = 6.5
	mInv.SetMinutesSinceWake(45.0)
	mInv.AddCaffeineDoseAtOffset(45.0, 150.0)
	sInv := mInv.GetStateVector()
	d0 := mInv.Equations(0.0, sInv)
	d4 := mInv.Equations(4.0, sInv)
	for i := 0; i < NumStates; i++ {
		if d0[i] != d4[i] {
			t.Fatalf("clock invariance broken at state[%d]: Equations(0)=%.12f vs Equations(4)=%.12f", i, d0[i], d4[i])
		}
	}
}

func TestFOTFPeripheralIR(t *testing.T) {
	if NumStates != 53 {
		t.Fatalf("NumStates = %d, want 53", NumStates)
	}
	if got := ClampAFotfIR(-0.1); got != MinAFotfIR {
		t.Fatalf("ClampAFotfIR(-0.1) = %.3f, want %.3f", got, MinAFotfIR)
	}
	if got := ClampAFotfIR(0.9); got != MaxAFotfIR {
		t.Fatalf("ClampAFotfIR(0.9) = %.3f, want %.3f", got, MaxAFotfIR)
	}

	if got := FOTFPeripheralISFactor(45.0, 0.0); got != 1.0 {
		t.Fatalf("FOTFPeripheralISFactor(45, 0) = %.6f, want 1.0", got)
	}
	if got := FOTFPeripheralISFactor(-5.0, 0.30); got != 1.0 {
		t.Fatalf("FOTFPeripheralISFactor(-5, 0.30) = %.6f, want 1.0", got)
	}
	if got := FOTFPeripheralISFactor(245.0, 0.30); got != 1.0 {
		t.Fatalf("FOTFPeripheralISFactor(245, 0.30) = %.6f, want 1.0", got)
	}
	if got := FOTFPeripheralISFactor(45.0, 0.30); math.Abs(got-0.70) > 1e-12 {
		t.Fatalf("FOTFPeripheralISFactor(45, 0.30) = %.12f, want 0.70", got)
	}

	makeActive := func(aFotfIR float64) *StubbingtonModel {
		m := NewStubbingtonModel(81.87, 130.0, 1.125, 360.0)
		m.SetDawnAndFOTF(0, 0)
		m.SetFOTFPeripheralIR(aFotfIR)
		m.SetMinutesSinceWake(35.0)
		m.AddInsulin(1.0)
		for min := 0; min < 10; min++ {
			next := solver.Integrate(float64(min), m.GetStateVector(), 1.0, m.Equations)
			m.SetStateVector(next)
			m.AdvanceWallClock(1.0)
		}
		return m
	}

	mOff := makeActive(0.0)
	mIR := makeActive(0.30)
	dOff := mOff.GetDiagnostics()
	dIR := mIR.GetDiagnostics()
	if dOff.FOTFISFactor != 1.0 {
		t.Fatalf("expected neutral FOTFISFactor=1.0 when AFotfIR=0, got %.6f", dOff.FOTFISFactor)
	}
	if math.Abs(dIR.FOTFISFactor-0.70) > 1e-12 {
		t.Fatalf("expected peak FOTFISFactor=0.70 at dt=45m with AFotfIR=0.30, got %.6f", dIR.FOTFISFactor)
	}
	if dIR.Uid >= dOff.Uid {
		t.Fatalf("expected AFotfIR=0.30 to reduce Uid: off=%.4f ir=%.4f", dOff.Uid, dIR.Uid)
	}
}

func TestAlcoholZeroGramsIdentity(t *testing.T) {
	if NumStates != 53 {
		t.Fatalf("NumStates = %d, want 53", NumStates)
	}
	base := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
	base.SetDawnAndFOTF(0, 0)

	zeroAlc := base.Clone().(*StubbingtonModel)
	zeroAlc.AddAlcoholDose(0)
	zeroAlc.AddAlcoholDose(-5)

	dBase := base.Equations(0, base.GetStateVector())
	dZero := zeroAlc.Equations(0, zeroAlc.GetStateVector())
	for i := 0; i < NumStates; i++ {
		if dBase[i] != dZero[i] {
			t.Fatalf("state[%d] derivative mismatch for alcohol_grams=0: base=%.12f zeroAlc=%.12f", i, dBase[i], dZero[i])
		}
	}

	diag := zeroAlc.GetDiagnostics()
	if diag.ActiveAlcoholGrams != 0.0 || diag.AlcoholEGPFactor != 1.0 {
		t.Fatalf("expected ActiveAlcoholGrams=0 and AlcoholEGPFactor=1.0, got active=%.6f factor=%.6f",
			diag.ActiveAlcoholGrams, diag.AlcoholEGPFactor)
	}
	if got := AlcoholEGPFactor(1.0); got != 1.0 {
		t.Fatalf("AlcoholEGPFactor(1.0) = %.6f, want 1.0 (threshold > 1.0g)", got)
	}
}

func TestAlcoholZeroOrderClearanceAndStacking(t *testing.T) {
	bw := 80.0 // 0.10 g/kg/hr * 80 kg = 8.0 g/hr = 2.0 g per 15 min
	// Single 14g drink: 25-min linear absorption ramp at 0.56 g/min minus 8/60 g/min clearance.
	at0 := ActiveAlcoholLoadGrams([]AlcoholDose{{ElapsedMin: 0, DoseGrams: 14.0}}, bw)
	if at0 != 0 {
		t.Fatalf("ActiveAlcoholLoadGrams(t=0) = %.6f, want 0 (causal)", at0)
	}
	at12 := ActiveAlcoholLoadGrams([]AlcoholDose{{ElapsedMin: 12.5, DoseGrams: 14.0}}, bw)
	at25 := ActiveAlcoholLoadGrams([]AlcoholDose{{ElapsedMin: 25.0, DoseGrams: 14.0}}, bw)
	if at12 <= 0 || at25 <= at12 {
		t.Fatalf("expected linear absorption rise to peak at 25m: at12=%.3f at25=%.3f", at12, at25)
	}
	wantPeak := 14.0 - (8.0/60.0)*25.0
	if math.Abs(at25-wantPeak) > 1e-9 {
		t.Fatalf("at25 = %.9f, want %.9f", at25, wantPeak)
	}

	// Zero-order clearance slope: between t=40m and t=100m (1 hour), load drops by exactly 8.0g?
	// Wait: at25 = 10.6667g; clearance takes 10.6667 / (8/60) = 80 min => hits 0 at t=105m.
	at55 := ActiveAlcoholLoadGrams([]AlcoholDose{{ElapsedMin: 55.0, DoseGrams: 14.0}}, bw)
	at85 := ActiveAlcoholLoadGrams([]AlcoholDose{{ElapsedMin: 85.0, DoseGrams: 14.0}}, bw)
	if math.Abs((at55-at85)-4.0) > 1e-9 {
		t.Fatalf("expected 4.0g zero-order clearance over 30m at 8g/hr, got %.9f (at55=%.4f at85=%.4f)", at55-at85, at55, at85)
	}
	at120 := ActiveAlcoholLoadGrams([]AlcoholDose{{ElapsedMin: 120.0, DoseGrams: 14.0}}, bw)
	if at120 != 0.0 {
		t.Fatalf("expected ethanol floored at 0 after clearance (t=120m), got %.6f", at120)
	}

	// Multi-drink stacking:
	// 1) Two simultaneous 14g drinks equal one 28g drink.
	simTwo := ActiveAlcoholLoadGrams([]AlcoholDose{
		{ElapsedMin: 40.0, DoseGrams: 14.0},
		{ElapsedMin: 40.0, DoseGrams: 14.0},
	}, bw)
	simOne28 := ActiveAlcoholLoadGrams([]AlcoholDose{
		{ElapsedMin: 40.0, DoseGrams: 28.0},
	}, bw)
	if math.Abs(simTwo-simOne28) > 1e-9 {
		t.Fatalf("simultaneous 2x14g (%.9f) != 1x28g (%.9f)", simTwo, simOne28)
	}

	// 2) Spaced drinks (14g at t=0, 14g at t=60m -> evaluated at t=85m, i.e., elapsed 85m & 25m):
	// First drink contributes residual (14 - 8/60*60 = 6g at t=60m), second adds 14g over [60,85],
	// cleared together at 8g/hr over 25m -> 6 + 14 - 8/60*25 = 16.6667g > single-drink peak (10.6667g).
	stacked := ActiveAlcoholLoadGrams([]AlcoholDose{
		{ElapsedMin: 85.0, DoseGrams: 14.0},
		{ElapsedMin: 25.0, DoseGrams: 14.0},
	}, bw)
	if stacked <= at25 {
		t.Fatalf("expected stacked multi-drink load (%.3f) > single-drink peak (%.3f)", stacked, at25)
	}
	wantStacked := 28.0 - (8.0/60.0)*85.0
	if math.Abs(stacked-wantStacked) > 1e-9 {
		t.Fatalf("stacked load = %.9f, want %.9f", stacked, wantStacked)
	}
}

func TestAlcoholBoundedEGPSuppressionAndClocks(t *testing.T) {
	// Michaelis-Menten formula check and [0.50, 1.0] bounds.
	f7 := AlcoholEGPFactor(7.0)
	want7 := 1.0 - 0.35*7.0/(7.0+7.0)
	if math.Abs(f7-want7) > 1e-12 {
		t.Fatalf("AlcoholEGPFactor(7.0) = %.12f, want %.12f", f7, want7)
	}
	fHuge := AlcoholEGPFactor(500.0)
	if fHuge < 0.50 || fHuge >= 1.0 {
		t.Fatalf("AlcoholEGPFactor(500) = %.6f outside [0.50, 1.0)", fHuge)
	}

	// Compare LiverSubsystem EGP_glyc and EGP_gng with active ethanol vs baseline.
	makeModel := func(alcGrams float64) *StubbingtonModel {
		m := NewStubbingtonModel(81.87, 110.0, 1.125, 360.0)
		m.SetDawnAndFOTF(0, 0)
		if alcGrams > 0 {
			m.AddAlcoholDoseAtOffset(25.0, alcGrams)
		}
		return m
	}

	mBase := makeModel(0)
	mDrink := makeModel(21.0)
	dBase := mBase.GetDiagnostics()
	dDrink := mDrink.GetDiagnostics()

	if dDrink.ActiveAlcoholGrams <= 1.0 {
		t.Fatalf("expected ActiveAlcoholGrams > 1.0g, got %.3f", dDrink.ActiveAlcoholGrams)
	}
	if dDrink.AlcoholEGPFactor >= 1.0 || dDrink.AlcoholEGPFactor < 0.50 {
		t.Fatalf("unexpected AlcoholEGPFactor = %.4f", dDrink.AlcoholEGPFactor)
	}
	if dDrink.EGP >= dBase.EGP {
		t.Fatalf("expected active ethanol to suppress total EGP: drink=%.4f >= base=%.4f", dDrink.EGP, dBase.EGP)
	}

	// Also verify GNG is suppressed when glycogen is depleted.
	mBaseNoGlyc := makeModel(0)
	mDrinkNoGlyc := makeModel(21.0)
	mBaseNoGlyc.State[StateGlycogen] = 0
	mDrinkNoGlyc.State[StateGlycogen] = 0
	if mDrinkNoGlyc.GetDiagnostics().EGP >= mBaseNoGlyc.GetDiagnostics().EGP {
		t.Fatalf("expected active ethanol to suppress EGP_gng when glycogen=0: drink=%.4f >= base=%.4f",
			mDrinkNoGlyc.GetDiagnostics().EGP, mBaseNoGlyc.GetDiagnostics().EGP)
	}

	// Clone deep-copies AlcoholDoses, AdvanceWallClock advances alcohol clock, and clock invariance holds.
	clone := mDrink.Clone().(*StubbingtonModel)
	clone.AddAlcoholDose(14.0)
	if len(clone.AlcoholDoses) == len(mDrink.AlcoholDoses) {
		t.Fatalf("Clone() aliased AlcoholDoses slice")
	}

	sDrink := mDrink.GetStateVector()
	d0 := mDrink.Equations(0.0, sDrink)
	d4 := mDrink.Equations(4.0, sDrink)
	for i := 0; i < NumStates; i++ {
		if d0[i] != d4[i] {
			t.Fatalf("clock invariance broken with alcohol at state[%d]: Equations(0)=%.12f vs Equations(4)=%.12f", i, d0[i], d4[i])
		}
	}

	before := mDrink.ActiveAlcoholLoadGrams()
	mDrink.AdvanceForcingClocks(30.0)
	after := mDrink.ActiveAlcoholLoadGrams()
	if after >= before {
		t.Fatalf("expected AdvanceForcingClocks(30m) to reduce active ethanol: before=%.3f after=%.3f", before, after)
	}
}
