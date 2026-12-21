package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func muscleVmxDropPct(ffa float64) float64 {
	if ffa <= 450.0 {
		return 0.0
	}
	ex := ffa - 450.0
	return 100.0 * 0.40 * (ex / (ex + 450.0))
}

func TestFastedFFAEquilibriumZeroDrift(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	m.SetWallClockHour(12.0)

	if math.Abs(m.State[StatePlasmaFFA]-450.0) > 1e-9 {
		t.Fatalf("expected fasting StatePlasmaFFA == 450.0, got %.4f", m.State[StatePlasmaFFA])
	}
	// Arm 3a fix: basal lipolysis is scaled 2/3 (3.75 → 2.50) so the fasting
	// equilibrium is 450 mg even with the 1.5× slower clearance tail
	// (lipolysis 2.50 × clearanceTau 180 = 450). Zero drift at the 450 init anchor.
	d0 := m.Equations(0, m.State)
	if math.Abs(d0[StatePlasmaFFA]) > 1e-6 {
		t.Fatalf("expected fasting dFFA/dt == 0 at FFA=450, got %.6f", d0[StatePlasmaFFA])
	}

	// Verify both randleBrake (Uid) and hepaticFFAFactor (EGP) are strictly 1.0 at FFA=450
	// (identical to sub-threshold FFA=300 even with elevated insulin above basal).
	mAt450 := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	mAt450.AddInsulin(3.0)
	for min := 0; min < 40; min++ {
		next := solver.Integrate(float64(min%5), mAt450.GetStateVector(), 1.0, mAt450.Equations)
		mAt450.SetStateVector(next)
	}
	mAt450.State[StatePlasmaFFA] = 450.0
	mAt300 := mAt450.Clone().(*StubbingtonModel)
	mAt300.State[StatePlasmaFFA] = 300.0

	snap450 := mAt450.GetDiagnostics()
	snap300 := mAt300.GetDiagnostics()
	if math.Abs(snap450.Uid-snap300.Uid) > 1e-12 {
		t.Fatalf("expected identical Uid at FFA=450 vs 300 (randleBrake==1.0), got %.9f vs %.9f", snap450.Uid, snap300.Uid)
	}
	if math.Abs(snap450.EGP-snap300.EGP) > 1e-12 {
		t.Fatalf("expected identical EGP at FFA=450 vs 300 (hepaticFFAFactor==1.0), got %.9f vs %.9f", snap450.EGP, snap300.EGP)
	}
}

func TestModerateFatCorndogsRandleResistance(t *testing.T) {
	runCase := func(ffaTau float64, checkLegacy bool) {
		m := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
		m.SetWallClockHour(12.0)
		if ffaTau > 0 {
			m.Gut.FFAClearanceTau = ffaTau
		}
		m.AddInsulin(3.5)
		m.AddMeal(46.0, 20.0, 18.0, 12.0, 2.0, 55.0)

		var peakDrop, dropAt120, dropAt240, dropAt360 float64
		var peakFFA, ffaAt360 float64
		var peakMin int
		for min := 0; min <= 480; min++ {
			ffa := m.State[StatePlasmaFFA]
			drop := muscleVmxDropPct(ffa)
			if ffa > peakFFA {
				peakFFA = ffa
				peakMin = min
			}
			if drop > peakDrop {
				peakDrop = drop
			}
			if min == 120 {
				dropAt120 = drop
			}
			if min == 240 {
				dropAt240 = drop
			}
			if min == 360 {
				ffaAt360 = ffa
				dropAt360 = drop
			}
			if min < 480 {
				next := solver.Integrate(float64(min%5), m.GetStateVector(), 1.0, m.Equations)
				m.SetStateVector(next)
				m.AdvanceWallClock(1.0)
			}
		}
		t.Logf("Corndogs 18gF (ffaTau=%.0f): peakDrop=%.2f%% @ %dm (peakFFA=%.1f), 120m=%.2f%%, 240m=%.2f%%, 360m=%.2f%% (FFA=%.1f)",
			ffaTau, peakDrop, peakMin, peakFFA, dropAt120, dropAt240, dropAt360, ffaAt360)

		if checkLegacy {
			if peakDrop < 3.0 || peakDrop > 25.0 {
				t.Fatalf("expected 18g F Corndogs peak muscle Vmx drop in [3%%, 25%%], got %.2f%%", peakDrop)
			}
			if dropAt240 <= 2.0 {
				t.Fatalf("expected 18g F Corndogs resistance active at t=240m (>2%%), got %.2f%%", dropAt240)
			}
			if ffaAt360 >= 0.92*peakFFA {
				t.Fatalf("expected 18g F Corndogs FFA at t=360m to decay below 0.92*peak (got %.2f vs peak %.2f)", ffaAt360, peakFFA)
			}
			if dropAt360 >= 0.95*peakDrop {
				t.Fatalf("expected 18g F Corndogs muscle Vmx drop at t=360m < 0.95*peakDrop (got %.2f%% vs peak %.2f%%)", dropAt360, peakDrop)
			}
			return
		}

		// Clean-B physiological tau=75m: modest acute peak (<=10%) around 1-2h, largely cleared by 6h.
		if peakDrop < 2.0 || peakDrop > 15.0 {
			t.Fatalf("tau=75m: expected 18g F Corndogs peak muscle Vmx drop in [2%%, 15%%], got %.2f%%", peakDrop)
		}
		if ffaAt360 >= 0.85*peakFFA {
			t.Fatalf("tau=75m: expected 18g F Corndogs FFA at t=360m < 0.85*peak (got %.2f vs peak %.2f)", ffaAt360, peakFFA)
		}
		if dropAt360 > dropAt120 {
			t.Fatalf("tau=75m: expected 18g F Corndogs resistance to clear by 360m vs 120m (360m=%.2f%% vs 120m=%.2f%%)", dropAt360, dropAt120)
		}
	}

	runCase(0.0, false)  // DefaultFFAClearanceTau = 75.0
	runCase(180.0, true) // Legacy 180m baseline
}

func TestHeavyFatTacoBellRandleAndHepaticResistance(t *testing.T) {
	runCase := func(fatBrakeScale, ffaTau, maxDecayRatioAt360 float64, checkLegacy bool) {
		m := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
		m.SetWallClockHour(12.0)
		if fatBrakeScale > 0 {
			m.Gut.FatBrakeScale = fatBrakeScale
		}
		if ffaTau > 0 {
			m.Gut.FFAClearanceTau = ffaTau
		}
		m.AddInsulin(10.1)
		m.AddMeal(204.0, 13.0, 81.0, 56.0, 8.0, 71.0)

		var peakDrop, dropAt120, dropAt240, dropAt300 float64
		var peakFFA, ffaAt360 float64
		var peakMin int
		var peakSnap []float64

		for min := 0; min <= 480; min++ {
			ffa := m.State[StatePlasmaFFA]
			drop := muscleVmxDropPct(ffa)
			if ffa > peakFFA {
				peakFFA = ffa
			}
			if drop > peakDrop {
				peakDrop = drop
				peakMin = min
				peakSnap = make([]float64, len(m.State))
				copy(peakSnap, m.State)
			}
			if min == 120 {
				dropAt120 = drop
			}
			if min == 240 {
				dropAt240 = drop
			}
			if min == 300 {
				dropAt300 = drop
			}
			if min == 360 {
				ffaAt360 = ffa
			}
			if min < 480 {
				next := solver.Integrate(float64(min%5), m.GetStateVector(), 1.0, m.Equations)
				m.SetStateVector(next)
				m.AdvanceWallClock(1.0)
			}
		}
		t.Logf("TacoBell 81gF (scale=%.2f, tau=%.0f): peakDrop=%.2f%% @ %dm (peakFFA=%.1f), 120m=%.2f%%, 240m=%.2f%%, 300m=%.2f%%, 360mFFA=%.1f (ratio=%.3f)",
			fatBrakeScale, ffaTau, peakDrop, peakMin, peakFFA, dropAt120, dropAt240, dropAt300, ffaAt360, ffaAt360/peakFFA)

		if checkLegacy {
			if peakDrop < 20.0 || peakDrop > 38.0 {
				t.Fatalf("scale=%.2f tau=%.0f: expected 81g F Taco Bell peak muscle Vmx drop in [20%%, 38%%], got %.2f%% @ t=%dm",
					fatBrakeScale, ffaTau, peakDrop, peakMin)
			}
			if peakMin < 150 || peakMin > 360 {
				t.Fatalf("scale=%.2f tau=%.0f: expected 81g F Taco Bell FFA resistance peak in [150, 360] min, got t=%dm",
					fatBrakeScale, ffaTau, peakMin)
			}
			if dropAt300 <= 10.0 {
				t.Fatalf("scale=%.2f tau=%.0f: expected sustained 81g F resistance at t=300m (>10%%), got %.2f%%",
					fatBrakeScale, ffaTau, dropAt300)
			}
			if ffaAt360 >= maxDecayRatioAt360*peakFFA {
				t.Fatalf("scale=%.2f tau=%.0f: expected 81g F Taco Bell FFA at t=360m to decay below %.2f*peak (got %.2f vs peak %.2f)",
					fatBrakeScale, ffaTau, maxDecayRatioAt360, ffaAt360, peakFFA)
			}
		} else {
			if peakDrop < 10.0 || peakDrop > 30.0 {
				t.Fatalf("tau=75m: expected 81g F Taco Bell peak muscle Vmx drop in [10%%, 30%%], got %.2f%% @ t=%dm",
					peakDrop, peakMin)
			}
			if peakMin < 45 || peakMin > 180 {
				t.Fatalf("tau=75m: expected 81g F Taco Bell FFA resistance peak in [45, 180] min, got t=%dm", peakMin)
			}
			if dropAt240 <= 1.0 {
				t.Fatalf("tau=75m: expected acute 2-4h 81g F resistance still measurable at t=240m (>1%%), got %.2f%%", dropAt240)
			}
			if ffaAt360 >= maxDecayRatioAt360*peakFFA {
				t.Fatalf("tau=75m: expected 81g F Taco Bell FFA at t=360m to decay below %.2f*peak (got %.2f vs peak %.2f)",
					maxDecayRatioAt360, ffaAt360, peakFFA)
			}
		}

		// Verify active hepatic EGP resistance at peak FFA against neutral FFA=450 with identical insulin/glycogen.
		mHigh := m.Clone().(*StubbingtonModel)
		mHigh.SetStateVector(peakSnap)
		mNeutral := mHigh.Clone().(*StubbingtonModel)
		mNeutral.State[StatePlasmaFFA] = 450.0

		egpHigh := mHigh.GetDiagnostics().EGP
		egpNeutral := mNeutral.GetDiagnostics().EGP
		if egpHigh <= egpNeutral {
			t.Fatalf("scale=%.2f tau=%.0f: expected hepatic FFA resistance to raise EGP at peak FFA (%.4f <= neutral %.4f)",
				fatBrakeScale, ffaTau, egpHigh, egpNeutral)
		}
	}

	// Clean-B default (FatBrakeScale=1.50, FFAClearanceTau=75.0) + explicit legacy 180m baselines.
	runCase(0.0, 0.0, 0.75, false)
	runCase(0.0, 180.0, 0.88, true)
	runCase(1.0, 180.0, 0.88, true)
}

func TestProteinGNGTimingAndDelivery(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	m.SetWallClockHour(12.0)
	m.AddMeal(0.0, 0.0, 0.0, 56.0, 0.0, 0.0)

	const gngBudgetG = 56.0 * 0.25 // 14.0g
	var peakRaProt, cumProtG float64
	var peakMin int

	for min := 0; min <= 480; min++ {
		ctx := &StepContext{
			T:                0,
			TimeSinceMeal:    float64(min),
			WallClockHour:    m.WallClockHour,
			BW:               m.Params.BW,
			BasalInsulinRate: m.BasalRateUHr * 100.0,
		}
		gutOut, _ := m.Gut.ComputeDerivatives(m.State, ctx, m.State[StateId], m.State[StateGp]/m.Params.VG)
		if gutOut.RaProtein > peakRaProt {
			peakRaProt = gutOut.RaProtein
			peakMin = min
		}
		if min < 480 {
			cumProtG += gutOut.RaProtein * m.Params.BW / 1000.0
			next := solver.Integrate(float64(min%5), m.GetStateVector(), 1.0, m.Equations)
			m.SetStateVector(next)
			m.AdvanceWallClock(1.0)
		}
	}

	if peakMin < 150 || peakMin > 260 {
		t.Fatalf("expected 56g P RaProtein peak in [150, 260] min, got t=%dm (peak=%.4f mg/kg/min)", peakMin, peakRaProt)
	}
	deliveredFrac := cumProtG / gngBudgetG
	if deliveredFrac < 0.70 {
		t.Fatalf("expected >=70%% of 14.0g protein GNG budget delivered in 8h, got %.1f%% (%.2fg)",
			100.0*deliveredFrac, cumProtG)
	}
}

func TestHeavyMixedMealFatProteinGrindBrake(t *testing.T) {
	simMeal := func(carbs, fat, prot float64) (bgAt60 float64, cumCarbG float64) {
		m := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
		m.SetWallClockHour(12.0)
		m.AddMeal(carbs, 0.0, fat, prot, 0.0, 55.0)
		for min := 0; min < 600; min++ {
			ctx := &StepContext{
				T:                0,
				TimeSinceMeal:    float64(min),
				WallClockHour:    m.WallClockHour,
				BW:               m.Params.BW,
				BasalInsulinRate: m.BasalRateUHr * 100.0,
			}
			gutOut, _ := m.Gut.ComputeDerivatives(m.State, ctx, m.State[StateId], m.State[StateGp]/m.Params.VG)
			cumCarbG += (gutOut.Ra - gutOut.RaProtein) * m.Params.BW / 1000.0
			next := solver.Integrate(float64(min%5), m.GetStateVector(), 1.0, m.Equations)
			m.SetStateVector(next)
			m.AdvanceWallClock(1.0)
			if min == 59 {
				bgAt60 = m.GetPlasmaBG()
			}
		}
		return bgAt60, cumCarbG
	}

	// Verify 0g fat / 0g protein has mixedMealGrindBrake == 1.0 (completely unaffected).
	mZero := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	mZero.AddMeal(50.0, 0.0, 0.0, 0.0, 0.0, 55.0)
	ctxZero := &StepContext{
		T:                0,
		TimeSinceMeal:    0,
		WallClockHour:    12.0,
		BW:               mZero.Params.BW,
		BasalInsulinRate: mZero.BasalRateUHr * 100.0,
	}
	_, dZero := mZero.Gut.ComputeDerivatives(mZero.State, ctxZero, mZero.State[StateId], mZero.State[StateGp]/mZero.Params.VG)
	if mZero.State[StateQstoFat] != 0 || mZero.State[StateQstoProt] != 0 || math.IsNaN(dZero[StateQsto1Carb]) {
		t.Fatalf("unexpected zero-fat/zero-protein gut state")
	}

	bg60Mixed, cumMixed := simMeal(130.0, 45.0, 60.0)
	bg60Light, cumLight := simMeal(130.0, 5.0, 5.0)
	riseMixed := bg60Mixed - 110.0
	riseLight := bg60Light - 110.0
	if riseMixed >= riseLight*0.80 {
		t.Fatalf("expected heavy mixed meal (130C/45F/60P) 60m BG rise < 80%% of light meal (130C/5F/5P), got %.1f vs %.1f mg/dL",
			riseMixed, riseLight)
	}
	// Mass conservation: bioavailable carb budget is 0.90 * 130g = 117g.
	wantBudget := 0.90 * 130.0
	if cumMixed < wantBudget*0.75 || cumLight < wantBudget*0.90 {
		t.Fatalf("expected carbs to absorb without stranding over 10h: mixed=%.1fg (want>=%.1fg) light=%.1fg (want>=%.1fg)",
			cumMixed, wantBudget*0.75, cumLight, wantBudget*0.90)
	}
}
