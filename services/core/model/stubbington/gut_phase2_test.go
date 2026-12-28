package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestGISingleResponsibilityKabsOnly(t *testing.T) {
	mLo := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	mHi := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	mLo.SetWallClockHour(12.0)
	mHi.SetWallClockHour(12.0)

	mLo.AddMeal(60.0, 15.0, 15.0, 15.0, 3.0, 30.0)
	mHi.AddMeal(60.0, 15.0, 15.0, 15.0, 3.0, 95.0)

	if mHi.Gut.Kabs <= mLo.Gut.Kabs {
		t.Fatalf("expected higher Kabs for GI=95 (%.5f) than GI=30 (%.5f)", mHi.Gut.Kabs, mLo.Gut.Kabs)
	}

	// Pre-charge antrum and gut equally to verify gastric derivatives are bit-identical.
	mLo.State[StateQsto1_Antrum] = 20000.0
	mHi.State[StateQsto1_Antrum] = 20000.0
	mLo.State[StateQgutCarb] = 10000.0
	mHi.State[StateQgutCarb] = 10000.0

	dLo := mLo.Equations(0, mLo.State)
	dHi := mHi.Equations(0, mHi.State)

	if dLo[StatePyloricBrake] != dHi[StatePyloricBrake] {
		t.Fatalf("GI affected pyloric brake derivative: lo=%.9f vs hi=%.9f", dLo[StatePyloricBrake], dHi[StatePyloricBrake])
	}
	if dLo[StateQsto1_Antrum] != dHi[StateQsto1_Antrum] {
		t.Fatalf("GI affected antral grinding derivative: lo=%.9f vs hi=%.9f", dLo[StateQsto1_Antrum], dHi[StateQsto1_Antrum])
	}
	if dLo[StateQsto2Carb] != dHi[StateQsto2Carb] {
		t.Fatalf("GI affected k_empt / dQsto2Carb/dt: lo=%.9f vs hi=%.9f", dLo[StateQsto2Carb], dHi[StateQsto2Carb])
	}
	// Intestinal outflow must be faster for GI=95 (dQgutCarb/dt more negative).
	if dHi[StateQgutCarb] >= dLo[StateQgutCarb] {
		t.Fatalf("expected faster intestinal absorption for GI=95: dQgut_hi=%.3f >= dQgut_lo=%.3f", dHi[StateQgutCarb], dLo[StateQgutCarb])
	}
}

func TestFreeLiquidSievingVsSolidMatrixSugar(t *testing.T) {
	// 1. Free-liquid soda (40C / 40S / 0F / 0P / 0Fi) routes 100% into StateQstoLiqCarb
	// (the 12-min FIFO transport dead-time mirror), skipping Qsto1Carb/Qsto2Carb/LipidBound.
	mSoda := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	mSoda.AddMeal(40.0, 40.0, 0.0, 0.0, 0.0, 90.0)
	if math.Abs(mSoda.State[StateQstoLiqCarb]-40000.0) > 1e-6 {
		t.Fatalf("expected soda 100%% in QstoLiqCarb (40000 mg), got %.2f mg", mSoda.State[StateQstoLiqCarb])
	}
	if mSoda.State[StateQsto1Carb] != 0 || mSoda.State[StateQsto2Carb] != 0 || mSoda.State[StateQsto_LipidBound] != 0 {
		t.Fatalf("expected zero solid/Q2/lipid carbs for soda, got fundus=%.2f q2=%.2f lipid=%.2f",
			mSoda.State[StateQsto1Carb], mSoda.State[StateQsto2Carb], mSoda.State[StateQsto_LipidBound])
	}

	// 2. Fried corndogs (46C / 20S / 18F / 12P / 2Fi) route all solid-meal sugars into fundus
	// (StateQsto2Carb == 0) while preserving smooth Hill LipidBound trapping on entrained carbs.
	mCorndogs := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	mCorndogs.AddMeal(46.0, 20.0, 18.0, 12.0, 2.0, 55.0)
	if mCorndogs.State[StateQsto2Carb] != 0.0 {
		t.Fatalf("expected solid-meal corndogs to put 0 mg in Qsto2Carb, got %.2f mg", mCorndogs.State[StateQsto2Carb])
	}
	if mCorndogs.State[StateQsto1Carb] <= 26000.0 {
		t.Fatalf("expected unentrained & entrained sugar added to fundus (Qsto1Carb > 26000 mg), got %.2f mg", mCorndogs.State[StateQsto1Carb])
	}
	if mCorndogs.State[StateQsto_LipidBound] <= 1500.0 {
		t.Fatalf("expected smooth Hill LipidBound trapping > 1500 mg on 18g fat, got %.2f mg", mCorndogs.State[StateQsto_LipidBound])
	}
	totalCarbMg := mCorndogs.State[StateQsto1Carb] + mCorndogs.State[StateQsto2Carb] +
		mCorndogs.State[StateQstoLiqCarb] + mCorndogs.State[StateQstoLiq2Carb] + mCorndogs.State[StateQsto_LipidBound]
	if math.Abs(totalCarbMg-46000.0) > 1e-6 {
		t.Fatalf("expected carb conservation (46000 mg), got %.2f mg", totalCarbMg)
	}
}

func TestSolidMealSugarRoutesThroughFundus(t *testing.T) {
	mSolid := NewStubbingtonModel(83.91, 110.0, 1.10, 360.0)
	mSolid.SetWallClockHour(12.0)
	mSolid.AddMeal(60.0, 20.0, 10.0, 15.0, 3.0, 65.0)

	if mSolid.State[StateQsto2Carb] != 0.0 {
		t.Fatalf("expected solid meal to put 0 mg in Qsto2Carb, got %.2f mg", mSolid.State[StateQsto2Carb])
	}
	wantLiq := expectedSolidSugarLiqMg(60.0, 20.0, 10.0, 15.0, 3.0, 0.0, false)
	if math.Abs(mSolid.State[StateQstoLiqCarb]-wantLiq) > 1e-6 {
		t.Fatalf("expected aqueous sugar in StateQstoLiqCarb: got %.2f want %.2f", mSolid.State[StateQstoLiqCarb], wantLiq)
	}
	expectedFundus := 60000.0 - mSolid.State[StateQsto_LipidBound] - mSolid.State[StateQstoLiqCarb]
	if math.Abs(mSolid.State[StateQsto1Carb]-expectedFundus) > 1e-6 {
		t.Fatalf("expected all non-lipid-bound, non-aqueous carbs in Qsto1Carb: got %.2f want %.2f (lipid=%.2f liq=%.2f)",
			mSolid.State[StateQsto1Carb], expectedFundus, mSolid.State[StateQsto_LipidBound], mSolid.State[StateQstoLiqCarb])
	}
	if math.Abs(mSolid.State[StateQsto1Carb]+mSolid.State[StateQsto2Carb]+mSolid.State[StateQstoLiqCarb]+mSolid.State[StateQstoLiq2Carb]+mSolid.State[StateQsto_LipidBound]-60000.0) > 1e-6 {
		t.Fatalf("carb mass conservation violated for solid meal")
	}

	// Compare early 0-15m Ra against a free-liquid sugar drink of the same 20g sugar load.
	mLiquid := NewStubbingtonModel(83.91, 110.0, 1.10, 360.0)
	mLiquid.SetWallClockHour(12.0)
	mLiquid.AddMeal(20.0, 20.0, 0.0, 0.0, 0.0, 70.0)

	getRa := func(m *StubbingtonModel, minute int) float64 {
		ctx := &StepContext{
			T:                0,
			TimeSinceMeal:    float64(minute),
			WallClockHour:    m.WallClockHour,
			BW:               m.Params.BW,
			BasalInsulinRate: m.BasalRateUHr * 100.0,
		}
		gutOut, _ := m.Gut.ComputeDerivatives(m.State, ctx, m.State[StateId], m.State[StateGp]/m.Params.VG)
		return gutOut.Ra
	}

	var solidRaAt15, liquidRaAt15, solidPeakRa25, liquidPeakRa25 float64
	for min := 1; min <= 25; min++ {
		mSolid.State = solver.Integrate(float64((min-1)%5), mSolid.State, 1.0, mSolid.Equations)
		mSolid.AdvanceWallClock(1.0)
		mLiquid.State = solver.Integrate(float64((min-1)%5), mLiquid.State, 1.0, mLiquid.Equations)
		mLiquid.AdvanceWallClock(1.0)
		sr := getRa(mSolid, min)
		lr := getRa(mLiquid, min)
		if min == 15 {
			solidRaAt15 = sr
			liquidRaAt15 = lr
		}
		if sr > solidPeakRa25 {
			solidPeakRa25 = sr
		}
		if lr > liquidPeakRa25 {
			liquidPeakRa25 = lr
		}
	}
	if solidRaAt15 >= liquidRaAt15*0.75 {
		t.Fatalf("expected solid-meal sugar to stay well below liquid drink Ra after 12m dead-time (15m): solidRaAt15=%.3f vs liquidRaAt15=%.3f",
			solidRaAt15, liquidRaAt15)
	}
	if solidPeakRa25 >= liquidPeakRa25 {
		t.Fatalf("expected solid-meal 0-25m peak Ra < liquid drink: solidPeakRa25=%.3f vs liquidPeakRa25=%.3f",
			solidPeakRa25, liquidPeakRa25)
	}
	t.Logf("Ra solid(60C/20S/10F/15P) vs liquid(20C/20S): 15m=%.3f vs %.3f | 0-25m peak=%.3f vs %.3f mg/kg/min",
		solidRaAt15, liquidRaAt15, solidPeakRa25, liquidPeakRa25)
}

func TestFreeLiquidRescueJuiceFastHypoRecovery(t *testing.T) {
	m := NewStubbingtonModel(83.91, 65.0, 1.10, 360.0)
	m.SetWallClockHour(14.0)
	m.AddMeal(25.0, 25.0, 0.0, 0.0, 0.0, 70.0)

	if math.Abs(m.State[StateQstoLiqCarb]-25000.0) > 1e-6 {
		t.Fatalf("expected free-liquid rescue juice 100%% in QstoLiqCarb (25000 mg), got %.2f mg", m.State[StateQstoLiqCarb])
	}
	if m.State[StateQsto1Carb] != 0 || m.State[StateQsto2Carb] != 0 || m.State[StateQsto_LipidBound] != 0 {
		t.Fatalf("expected zero solid/Q2/lipid carbs for rescue juice, got fundus=%.2f q2=%.2f lipid=%.2f",
			m.State[StateQsto1Carb], m.State[StateQsto2Carb], m.State[StateQsto_LipidBound])
	}

	var bg25 float64
	for min := 1; min <= 25; min++ {
		m.State = solver.Integrate(float64((min-1)%5), m.State, 1.0, m.Equations)
		m.AdvanceWallClock(1.0)
		bg25 = m.GetPlasmaBG()
	}
	if bg25-65.0 < 20.0 {
		t.Fatalf("expected rescue juice to raise plasma BG by >= +20 mg/dL within 25m after 12m dead-time (start=65.0, 25m=%.1f)", bg25)
	}
	t.Logf("Rescue juice (25g liquid, start=65.0): plasma BG at +25m = %.1f (+%.1f mg/dL)", bg25, bg25-65.0)
}

func TestLipidBoundDelayedWaveAndConservation(t *testing.T) {
	runCase := func(fatBrakeScale, maxRemainingMg float64) {
		m := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
		m.SetWallClockHour(12.0)
		if fatBrakeScale > 0 {
			m.Gut.FatBrakeScale = fatBrakeScale
		}
		m.AddInsulin(10.0)
		m.AddMeal(204.0, 13.0, 81.0, 56.0, 8.0, 71.0)

		const totalIngestedCarbMg = 204000.0
		var rateAt0, peakRate float64
		var peakMin int
		cumPortalRaMg := 0.0

		for min := 0; min <= 720; min++ {
			if min == 120 {
				m.AddInsulin(10.0)
			}
			ctx := &StepContext{
				T:                0,
				TimeSinceMeal:    float64(min),
				WallClockHour:    m.WallClockHour,
				BW:               m.Params.BW,
				BasalInsulinRate: m.BasalRateUHr * 100.0,
			}
			gutOut, derivs := m.Gut.ComputeDerivatives(m.State, ctx, m.State[StateId], m.State[StateGp]/m.Params.VG)
			relRate := -derivs[StateQsto_LipidBound]
			if min == 0 {
				rateAt0 = relRate
			}
			if relRate > peakRate {
				peakRate = relRate
				peakMin = min
			}

			// Verify strict gut-tract carb conservation instantaneously:
			// sum of carb stomach/gut derivatives == -actualAbsorptionFlux (= -Ra * BW / F).
			sumCarbStomachGutDeriv := derivs[StateQsto_LipidBound] + derivs[StateQsto1Carb] +
				derivs[StateQsto1_Antrum] + derivs[StateQsto2Carb] +
				derivs[StateQstoLiqCarb] + derivs[StateQstoLiq2Carb] + derivs[StateQgutCarb]
			expectedOutflow := -gutOut.Ra * m.Params.BW / m.Gut.F
			if math.Abs(sumCarbStomachGutDeriv-expectedOutflow) > 1e-6 {
				t.Fatalf("scale=%.2f min %d: gut carb mass conservation violated: dSum=%.6f vs -flux=%.6f",
					fatBrakeScale, min, sumCarbStomachGutDeriv, expectedOutflow)
			}

			if min < 720 {
				next := solver.Integrate(float64(min%5), m.GetStateVector(), 1.0, m.Equations)
				m.SetStateVector(next)
				m.AdvanceWallClock(1.0)
				// Midpoint-ish portal tracking for sanity
				cumPortalRaMg += gutOut.PortalRa * m.Params.BW
			}
		}

		if peakMin <= 30 || peakRate <= rateAt0 {
			t.Fatalf("scale=%.2f: expected delayed LipidBound release peak after t=30m (rate0=%.2f, peak=%.2f @ t=%dm)",
				fatBrakeScale, rateAt0, peakRate, peakMin)
		}
		if m.State[StateQsto_LipidBound] >= maxRemainingMg {
			t.Fatalf("scale=%.2f: expected LipidBound drained to < %.0f mg by 12h, got %.2f mg",
				fatBrakeScale, maxRemainingMg, m.State[StateQsto_LipidBound])
		}
		remainingStomachGut := m.State[StateQsto_LipidBound] + m.State[StateQsto1Carb] +
			m.State[StateQsto1_Antrum] + m.State[StateQsto2Carb] + m.State[StateQgutCarb] + m.State[StateGPortal]/m.Gut.F
		deliveredPct := 100.0 * (totalIngestedCarbMg - remainingStomachGut) / totalIngestedCarbMg
		if deliveredPct < 98.0 {
			t.Fatalf("scale=%.2f: expected >=98%% carb clearance over 12h, got %.2f%% (rem=%.1f mg, cumPortal=%.1f mg)",
				fatBrakeScale, deliveredPct, remainingStomachGut, cumPortalRaMg)
		}
	}

	// DefaultFatBrakeScale = 1.25 slightly extends the 81g-fat lipid-bound tail vs legacy FatBrakeScale=1.0.
	runCase(0.0, 800.0)
	runCase(1.0, 500.0)
}

func TestCoupledChymeFatProtSlowing(t *testing.T) {
	mLow := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	mHeavy := NewStubbingtonModel(81.87, 110.0, 0.85, 720.0)
	mLow.SetWallClockHour(12.0)
	mHeavy.SetWallClockHour(12.0)

	mLow.AddMeal(50.0, 10.0, 2.0, 20.0, 2.0, 65.0)
	mHeavy.AddMeal(204.0, 13.0, 81.0, 56.0, 2.0, 65.0)

	initFatLow, initProtLow := mLow.State[StateQstoFat], mLow.State[StateQstoProt]
	initFatHeavy, initProtHeavy := mHeavy.State[StateQstoFat], mHeavy.State[StateQstoProt]

	for min := 0; min < 90; min++ {
		nextLow := solver.Integrate(float64(min%5), mLow.GetStateVector(), 1.0, mLow.Equations)
		mLow.SetStateVector(nextLow)
		nextHeavy := solver.Integrate(float64(min%5), mHeavy.GetStateVector(), 1.0, mHeavy.Equations)
		mHeavy.SetStateVector(nextHeavy)
	}

	fracFatLow := mLow.State[StateQstoFat] / initFatLow
	fracFatHeavy := mHeavy.State[StateQstoFat] / initFatHeavy
	if fracFatHeavy <= fracFatLow+0.05 {
		t.Fatalf("expected QstoFat to empty significantly slower under heavy fat brake: heavy=%.3f vs low=%.3f",
			fracFatHeavy, fracFatLow)
	}

	fracProtLow := mLow.State[StateQstoProt] / initProtLow
	fracProtHeavy := mHeavy.State[StateQstoProt] / initProtHeavy
	if fracProtHeavy <= fracProtLow+0.05 {
		t.Fatalf("expected QstoProt to empty significantly slower under heavy fat brake: heavy=%.3f vs low=%.3f",
			fracProtHeavy, fracProtLow)
	}
}
