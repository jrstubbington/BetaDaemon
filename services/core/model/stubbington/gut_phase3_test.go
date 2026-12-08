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
	m := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	m.SetWallClockHour(12.0)
	m.AddInsulin(3.5)
	m.AddMeal(46.0, 20.0, 18.0, 12.0, 2.0, 55.0)

	var peakDrop, dropAt240, dropAt360 float64
	var peakFFA, ffaAt360 float64
	for min := 0; min <= 480; min++ {
		ffa := m.State[StatePlasmaFFA]
		drop := muscleVmxDropPct(ffa)
		if ffa > peakFFA {
			peakFFA = ffa
		}
		if drop > peakDrop {
			peakDrop = drop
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

	// Arm 3a (1.5× FFA clearance tail): slower clearance raises peak FFA exposure,
	// so an 18g fat meal now peaks near ~19% muscle Vmx attenuation.
	if peakDrop < 3.0 || peakDrop > 25.0 {
		t.Fatalf("expected 18g F Corndogs peak muscle Vmx drop in [3%%, 25%%], got %.2f%%", peakDrop)
	}
	if dropAt240 <= 2.0 {
		t.Fatalf("expected 18g F Corndogs resistance active at t=240m (>2%%), got %.2f%%", dropAt240)
	}
	if ffaAt360 >= 0.92*peakFFA {
		t.Fatalf("expected 18g F Corndogs FFA at t=360m to decay below 0.92*peak (got %.2f vs peak %.2f)", ffaAt360, peakFFA)
	}
	// Arm 3a (1.5× FFA clearance tail): FFA-driven resistance decays much slower,
	// so at t=360m the drop may still be near ~90% of peak (was < 65% pre-Arm-3a).
	if dropAt360 >= 0.95*peakDrop {
		t.Fatalf("expected 18g F Corndogs muscle Vmx drop at t=360m < 0.95*peakDrop (got %.2f%% vs peak %.2f%%)", dropAt360, peakDrop)
	}
}

func TestHeavyFatTacoBellRandleAndHepaticResistance(t *testing.T) {
	runCase := func(fatBrakeScale, maxDecayRatioAt360 float64) {
		m := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
		m.SetWallClockHour(12.0)
		if fatBrakeScale > 0 {
			m.Gut.FatBrakeScale = fatBrakeScale
		}
		m.AddInsulin(10.1)
		m.AddMeal(204.0, 13.0, 81.0, 56.0, 8.0, 71.0)

		var peakDrop, dropAt300 float64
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

		if peakDrop < 20.0 || peakDrop > 38.0 {
			t.Fatalf("scale=%.2f: expected 81g F Taco Bell peak muscle Vmx drop in [20%%, 38%%], got %.2f%% @ t=%dm",
				fatBrakeScale, peakDrop, peakMin)
		}
		if peakMin < 150 || peakMin > 360 {
			t.Fatalf("scale=%.2f: expected 81g F Taco Bell FFA resistance peak in [150, 360] min, got t=%dm",
				fatBrakeScale, peakMin)
		}
		if dropAt300 <= 10.0 {
			t.Fatalf("scale=%.2f: expected sustained 81g F resistance at t=300m (>10%%), got %.2f%%",
				fatBrakeScale, dropAt300)
		}
		if ffaAt360 >= maxDecayRatioAt360*peakFFA {
			t.Fatalf("scale=%.2f: expected 81g F Taco Bell FFA at t=360m to decay below %.2f*peak (got %.2f vs peak %.2f)",
				fatBrakeScale, maxDecayRatioAt360, ffaAt360, peakFFA)
		}

		// Verify active hepatic EGP resistance at peak FFA against neutral FFA=450 with identical insulin/glycogen.
		mHigh := m.Clone().(*StubbingtonModel)
		mHigh.SetStateVector(peakSnap)
		mNeutral := mHigh.Clone().(*StubbingtonModel)
		mNeutral.State[StatePlasmaFFA] = 450.0

		egpHigh := mHigh.GetDiagnostics().EGP
		egpNeutral := mNeutral.GetDiagnostics().EGP
		if egpHigh <= egpNeutral {
			t.Fatalf("scale=%.2f: expected hepatic FFA resistance to raise EGP at peak FFA (%.4f <= neutral %.4f)",
				fatBrakeScale, egpHigh, egpNeutral)
		}
	}

	// DefaultFatBrakeScale = 1.50 slightly delays heavy-fat gastric emptying, so t=360m FFA decays to ~0.853x peak
	// (vs < 0.85x under legacy FatBrakeScale=1.0).
	runCase(0.0, 0.88)
	runCase(1.0, 0.85)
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
