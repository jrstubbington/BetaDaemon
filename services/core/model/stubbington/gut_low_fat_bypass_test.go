package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestLowFatMealAfterHighFatMealBypassesFatBrake(t *testing.T) {
	champParams := []float64{
		1.009, 0.762, 1.008, 1.0, 1.0,
		0.0, 1.0, 1.0, 1.5, 1.0,
		0.01, 0.02, 0.0, 1.0, 0.15,
		1.0, 0.990, 1.0, 0.0, 0.0,
	}

	buildPostHighFatState := func(withBolus bool) *StubbingtonModel {
		m := NewStubbingtonModel(81.87, 110.0, 0.75, 360.0)
		m.ApplyTuning(champParams)
		m.SetWallClockHour(18.0)
		if withBolus {
			m.AddInsulin(3.5)
		}
		m.AddMeal(37.0, 5.0, 44.0, 41.0, 3.0, 55.0)
		for min := 0; min < 87; min++ {
			next := solver.Integrate(float64(min%5), m.GetStateVector(), 1.0, m.Equations)
			m.SetStateVector(next)
			m.AdvanceWallClock(1.0)
		}
		m.InjectBG(92.0)
		return m
	}

	for _, tc := range []struct {
		name      string
		withBolus bool
		gi        float64
		chunked   bool
	}{
		{name: "single_shot_no_prior_bolus", withBolus: false, gi: 75.0, chunked: false},
		{name: "single_shot_with_prior_bolus", withBolus: true, gi: 75.0, chunked: false},
		{name: "chunked_4min_zero_gi_with_prior_bolus", withBolus: true, gi: 0.0, chunked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildPostHighFatState(tc.withBolus)
			lipidBefore := m.State[StateQsto_LipidBound]
			qstoFatAt87 := m.State[StateQstoFat] / 1000.0
			if qstoFatAt87 <= 10.0 {
				t.Fatalf("expected substantial residual prior gastric fat at +87m, got %.2fg", qstoFatAt87)
			}

			const (
				carbs2   = 68.0
				sugars2  = 0.0
				fat2     = 4.0
				protein2 = 4.0
				fiber2   = 0.0
			)
			totalCarbBeforeMg := m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] +
				m.State[StateQsto_LipidBound] + m.State[StateQsto2Carb] +
				m.State[StateQgutCarb] + m.State[StateGPortal]/m.Gut.F

			if !tc.chunked {
				m.AddMeal(carbs2, sugars2, fat2, protein2, fiber2, tc.gi)
				if math.Abs(m.State[StateQsto_LipidBound]-lipidBefore) > 1e-6 {
					t.Fatalf("low-fat second meal carbs trapped into StateQsto_LipidBound: before=%.2f after=%.2f",
						lipidBefore, m.State[StateQsto_LipidBound])
				}
			}

			if m.Gut.LowFatCarbConstraintFloor != 0.0 {
				t.Fatalf("expected LowFatCarbConstraintFloor == 0.0 (no retroactive rewrite of prior Q2), got %.4f", m.Gut.LowFatCarbConstraintFloor)
			}

			var bgAt30, bgAt45, bgAt60 float64
			for min := 0; min < 120; min++ {
				if tc.chunked && min < 4 {
					f := 0.25
					m.AddMealChunk(carbs2*f, sugars2*f, fat2*f, protein2*f, fiber2*f, tc.gi, fat2, carbs2+protein2+fiber2)
				}

				ctx := &StepContext{
					T:                0,
					TimeSinceMeal:    float64(min),
					WallClockHour:    m.WallClockHour,
					BW:               m.Params.BW,
					BasalInsulinRate: m.BasalRateUHr * 100.0,
				}
				gutOut, derivs := m.Gut.ComputeDerivatives(m.State, ctx, m.State[StateId], m.State[StateGp]/m.Params.VG)
				sumCarbStomachGutDeriv := derivs[StateQsto_LipidBound] + derivs[StateQsto1Carb] +
					derivs[StateQsto1_Antrum] + derivs[StateQsto2Carb] +
					derivs[StateQstoLiqCarb] + derivs[StateQstoLiq2Carb] + derivs[StateQgutCarb]
				expectedOutflow := -gutOut.Ra * m.Params.BW / m.Gut.F
				if math.Abs(sumCarbStomachGutDeriv-expectedOutflow) > 1e-6 {
					t.Fatalf("min %d: carb conservation violated: dSum=%.6f vs -flux=%.6f",
						min, sumCarbStomachGutDeriv, expectedOutflow)
				}

				next := solver.Integrate(float64(min%5), m.GetStateVector(), 1.0, m.Equations)
				m.SetStateVector(next)
				m.AdvanceWallClock(1.0)

				if min+1 == 30 {
					bgAt30 = m.GetPlasmaBG()
				} else if min+1 == 45 {
					bgAt45 = m.GetPlasmaBG()
				} else if min+1 == 60 {
					bgAt60 = m.GetPlasmaBG()
				}
			}

			t.Logf("Post-high-fat + 68C/4F/4P BG: start=92.0 -> 30m=%.1f -> 45m=%.1f -> 60m=%.1f (floor=%.3f, remBeforeMg=%.0f)",
				bgAt30, bgAt45, bgAt60, m.Gut.LowFatCarbConstraintFloor, totalCarbBeforeMg)

			if bgAt30 <= 94.0 {
				t.Fatalf("expected BG to begin rising within 30m after 68g low-fat carbs (start=92), got %.1f", bgAt30)
			}
			if bgAt45 <= 105.0 {
				t.Fatalf("expected clear BG rise by +45m (>105 mg/dL, not flat), got %.1f", bgAt45)
			}
			if bgAt60 <= bgAt45 {
				t.Fatalf("expected continued rise at +60m (60m=%.1f vs 45m=%.1f)", bgAt60, bgAt45)
			}
		})
	}
}

func TestHighFatMealRetainsFullFatBrakeAndLipidTrapping(t *testing.T) {
	mFatty := NewStubbingtonModel(81.87, 110.0, 0.75, 360.0)
	mFatty.SetWallClockHour(18.0)
	mFatty.AddMeal(45.0, 5.0, 40.0, 35.0, 3.0, 55.0)

	if mFatty.Gut.LowFatCarbConstraintFloor != 0.0 {
		t.Fatalf("expected high-fat meal LowFatCarbConstraintFloor == 0, got %.4f", mFatty.Gut.LowFatCarbConstraintFloor)
	}
	if mFatty.State[StateQsto_LipidBound] <= 5000.0 {
		t.Fatalf("expected substantial LipidBound trapping on 40g-fat meal (>5000 mg), got %.1f mg", mFatty.State[StateQsto_LipidBound])
	}

	mLowFat := NewStubbingtonModel(81.87, 110.0, 0.75, 360.0)
	mLowFat.SetWallClockHour(18.0)
	mLowFat.AddMeal(45.0, 5.0, 4.0, 4.0, 3.0, 55.0)

	for min := 0; min < 45; min++ {
		nextFatty := solver.Integrate(float64(min%5), mFatty.GetStateVector(), 1.0, mFatty.Equations)
		mFatty.SetStateVector(nextFatty)
		nextLow := solver.Integrate(float64(min%5), mLowFat.GetStateVector(), 1.0, mLowFat.Equations)
		mLowFat.SetStateVector(nextLow)
	}

	if mFatty.GetPlasmaBG() >= mLowFat.GetPlasmaBG()-10.0 {
		t.Fatalf("expected 40g-fat meal BG at 45m (%.1f) to remain significantly slower/lower than 4g-fat meal (%.1f)",
			mFatty.GetPlasmaBG(), mLowFat.GetPlasmaBG())
	}
}

func TestLowFatBypassRemainsBoundedByFastedRise(t *testing.T) {
	champParams := []float64{
		1.009, 0.762, 1.008, 1.0, 1.0,
		0.0, 1.0, 1.0, 1.5, 1.0,
		0.01, 0.02, 0.0, 1.0, 0.15,
		1.0, 0.990, 1.0, 0.0, 0.0,
	}

	mFasted := NewStubbingtonModel(81.87, 110.0, 0.75, 360.0)
	mFasted.ApplyTuning(champParams)
	mFasted.SetWallClockHour(18.0)
	mFasted.InjectBG(92.0)
	mFasted.AddMeal(68.0, 34.0, 4.0, 4.0, 2.0, 75.0)

	mPriorFat := NewStubbingtonModel(81.87, 110.0, 0.75, 90.0)
	mPriorFat.ApplyTuning(champParams)
	mPriorFat.SetWallClockHour(18.0)
	mPriorFat.InjectBG(92.0)
	mPriorFat.State[StateQstoFat] = 33000.0
	mPriorFat.State[StateQgutFat] = 15000.0
	mPriorFat.State[StatePyloricBrake] = 0.85
	mPriorFat.AddMeal(68.0, 34.0, 4.0, 4.0, 2.0, 75.0)

	for min := 0; min < 60; min++ {
		nextF := solver.Integrate(float64(min%5), mFasted.GetStateVector(), 1.0, mFasted.Equations)
		mFasted.SetStateVector(nextF)
		mFasted.AdvanceWallClock(1.0)

		nextP := solver.Integrate(float64(min%5), mPriorFat.GetStateVector(), 1.0, mPriorFat.Equations)
		mPriorFat.SetStateVector(nextP)
		mPriorFat.AdvanceWallClock(1.0)

		if min+1 == 30 || min+1 == 45 {
			if mPriorFat.GetPlasmaBG() <= 110.0 {
				t.Fatalf("expected post-fat bypassed meal to rise strongly by +%dm, got %.1f", min+1, mPriorFat.GetPlasmaBG())
			}
			// Uniform P2b_Sug45 routes the viscosity/fat-attenuated aqueous fraction of
			// unentrained simple sugars into StateQstoLiqCarb (G1_NoStackBypass) over a
			// prior solid/fat bolus while leaving empty-stomach meals matched, allowing at
			// most a small transient +30m lead without runaway overshoot.
			const magenstrasseLeadTol = 5.0
			if mPriorFat.GetPlasmaBG() > mFasted.GetPlasmaBG()+magenstrasseLeadTol {
				t.Fatalf("post-fat bypassed meal at +%dm (%.1f) exceeded fasted meal (%.1f) by more than %.1f mg/dL",
					min+1, mPriorFat.GetPlasmaBG(), mFasted.GetPlasmaBG(), magenstrasseLeadTol)
			}
		}
	}
}
