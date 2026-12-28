package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func expectedSolidSugarLiqMg(totalCarbs, sugars, fat, protein, fiber, visc float64, matrixValid bool) float64 {
	complexCarbs := math.Max(0.0, totalCarbs-sugars)
	solidG := math.Max(0.0, complexCarbs+fat+protein+fiber)
	if solidG <= 5.0 && fat <= 2.0 {
		return sugars * 1000.0
	}
	entrainFrac := 0.65 * (solidG / (solidG + 25.0)) * (0.40 + 0.60*(fat/(fat+15.0)))
	if entrainFrac < 0 {
		entrainFrac = 0
	} else if entrainFrac > 0.65 {
		entrainFrac = 0.65
	}
	unentrained := sugars * (1.0 - entrainFrac)
	v := visc
	if !matrixValid || v <= 0 {
		v = SolidSugarLiquidDefaultVisc
	}
	viscScale := math.Max(SolidSugarLiquidViscFloor, 1.0-SolidSugarLiquidViscSlope*v)
	fatScale := 1.0 / (1.0 + fat/SolidSugarLiquidFatHalfSatG)
	return unentrained * (SolidSugarLiquidBaseFrac * viscScale * fatScale) * 1000.0
}

func TestSolidSugarAqueousRoutingZeroSugarInvariance(t *testing.T) {
	mUntagged := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mUntagged.AddMeal(60.0, 0.0, 10.0, 10.0, 3.0, 55.0)
	if mUntagged.State[StateQstoLiqCarb] != 0.0 || mUntagged.State[StateQstoLiq2Carb] != 0.0 {
		t.Fatalf("untagged zero-sugar solid entered liquid pools: liq1=%.4f liq2=%.4f",
			mUntagged.State[StateQstoLiqCarb], mUntagged.State[StateQstoLiq2Carb])
	}

	mTagged := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mTagged.AddMealWithViscosity(60.0, 0.0, 10.0, 10.0, 3.0, 55.0, 0.45, "llm_off")
	if mTagged.State[StateQstoLiqCarb] != 0.0 || mTagged.State[StateQstoLiq2Carb] != 0.0 {
		t.Fatalf("tagged zero-sugar solid entered liquid pools: liq1=%.4f liq2=%.4f",
			mTagged.State[StateQstoLiqCarb], mTagged.State[StateQstoLiq2Carb])
	}
}

func TestSolidSugarAqueousRoutingCrunchBerriesAndCookies(t *testing.T) {
	cases := []struct {
		name        string
		c, s, f, p  float64
		fib, gi     float64
		visc        float64
		matrixValid bool
	}{
		{"crunch_berries_untagged", 68.0, 34.0, 4.0, 4.0, 2.0, 75.0, 0.0, false},
		{"sugar_cookies_055", 50.0, 25.0, 16.0, 3.0, 1.0, 70.0, 0.55, true},
		{"pizza_060", 132.0, 10.0, 53.0, 45.0, 6.0, 60.0, 0.60, true},
	}

	fracs := make([]float64, len(cases))
	for i, tc := range cases {
		m := NewStubbingtonModel(83.90, 110.0, 1.1, 360.0)
		if tc.matrixValid {
			m.AddMealWithViscosity(tc.c, tc.s, tc.f, tc.p, tc.fib, tc.gi, tc.visc, "llm_off")
		} else {
			m.AddMeal(tc.c, tc.s, tc.f, tc.p, tc.fib, tc.gi)
		}
		wantLiq := expectedSolidSugarLiqMg(tc.c, tc.s, tc.f, tc.p, tc.fib, tc.visc, tc.matrixValid)
		gotLiq := m.State[StateQstoLiqCarb]
		if math.Abs(gotLiq-wantLiq) > 1e-6 {
			t.Errorf("%s: StateQstoLiqCarb=%.4f mg, want %.4f mg", tc.name, gotLiq, wantLiq)
		}
		if gotLiq <= 0 {
			t.Errorf("%s: expected non-zero aqueous sugar routing, got %.4f mg", tc.name, gotLiq)
		}
		if m.State[StateQstoLiq2Carb] != 0.0 || m.State[StateQsto2Carb] != 0.0 {
			t.Errorf("%s: expected zero instantaneous Q2/Liq2 bypass, got Q2=%.4f Liq2=%.4f",
				tc.name, m.State[StateQsto2Carb], m.State[StateQstoLiq2Carb])
		}
		totMg := m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] + m.State[StateQsto_LipidBound] +
			m.State[StateQsto2Carb] + m.State[StateQstoLiqCarb] + m.State[StateQstoLiq2Carb]
		if math.Abs(totMg-tc.c*1000.0) > 1e-6 {
			t.Errorf("%s: carb mass not conserved: got %.4f mg, want %.4f mg", tc.name, totMg, tc.c*1000.0)
		}
		fracs[i] = gotLiq / (tc.s * 1000.0)
	}
	if !(fracs[0] > fracs[1] && fracs[1] > fracs[2]) {
		t.Fatalf("expected aqueous sugar share CrunchBerries > Cookies > Pizza, got %.4f, %.4f, %.4f",
			fracs[0], fracs[1], fracs[2])
	}

	// Strict monotonic decrease with viscosity across [0.30, 0.55, 0.80].
	liqAt := func(visc float64) float64 {
		m := NewStubbingtonModel(83.90, 110.0, 1.1, 360.0)
		m.AddMealWithViscosity(50.0, 25.0, 10.0, 4.0, 1.0, 70.0, visc, "llm_off")
		return m.State[StateQstoLiqCarb]
	}
	l30, l55, l80 := liqAt(0.30), liqAt(0.55), liqAt(0.80)
	if !(l30 > l55 && l55 > l80 && l80 > 0) {
		t.Fatalf("viscosity attenuation not strictly monotonic: v0.30=%.2f v0.55=%.2f v0.80=%.2f", l30, l55, l80)
	}
}

func TestSolidSugarAqueousRouting12hMassConservation(t *testing.T) {
	meals := []struct {
		name               string
		c, s, f, p, fib    float64
		gi, visc           float64
		matrixValid        bool
	}{
		{"crunch_berries", 68.0, 34.0, 4.0, 4.0, 2.0, 75.0, 0.0, false},
		{"sugar_cookies", 50.0, 25.0, 16.0, 3.0, 1.0, 70.0, 0.55, true},
	}
	for _, ml := range meals {
		m := NewStubbingtonModel(83.90, 110.0, 1.1, 360.0)
		m.SetWallClockHour(13.0)
		if ml.matrixValid {
			m.AddMealWithViscosity(ml.c, ml.s, ml.f, ml.p, ml.fib, ml.gi, ml.visc, "llm_off")
		} else {
			m.AddMeal(ml.c, ml.s, ml.f, ml.p, ml.fib, ml.gi)
		}
		scratch := solver.NewScratchBuffer(NumStates)
		absorbedG := 0.0
		fBio := m.Gut.F
		if fBio <= 0 {
			fBio = 0.90
		}
		const dt = 0.5
		for i := 0; i < int(720.0/dt); i++ {
			portalOutMgPerMin := m.Gut.KPortal * m.State[StateGPortal]
			absorbedG += (portalOutMgPerMin / fBio) * dt / 1000.0
			next := solver.IntegrateFast(0, m.State, dt, m.EquationsInto, scratch)
			copy(m.State, next)
			m.AdvanceForcingClocks(dt)
		}
		remG := (m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] + m.State[StateQsto_LipidBound] +
			m.State[StateQsto2Carb] + m.State[StateQstoLiqCarb] + m.State[StateQstoLiq2Carb] +
			m.State[StateQgutCarb] + m.State[StateGPortal]/fBio) / 1000.0
		totG := absorbedG + remG
		if math.Abs(totG-ml.c) > 0.1 {
			t.Errorf("%s: 12h carb mass mismatch: absorbed=%.3fg rem=%.3fg total=%.3fg want=%.3fg",
				ml.name, absorbedG, remG, totG, ml.c)
		}
	}
}

func TestSolidSugarAqueousRoutingStackedOverPriorFatUniform(t *testing.T) {
	cases := []struct {
		name        string
		c, s, f, p  float64
		fib, gi     float64
		visc        float64
		matrixValid bool
	}{
		{"fruit_snacks_032", 17.0, 10.0, 0.0, 1.0, 0.0, 80.0, 0.32, true},
		{"crunch_berries_untagged", 68.0, 34.0, 4.0, 4.0, 2.0, 75.0, 0.0, false},
	}

	for _, tc := range cases {
		// Empty stomach baseline.
		mEmpty := NewStubbingtonModel(83.90, 110.0, 1.1, 360.0)
		// Stacked on 50g prior gastric fat.
		mStack := NewStubbingtonModel(83.90, 110.0, 1.1, 360.0)
		mStack.State[StateQstoFat] = 50000.0
		if tc.matrixValid {
			mEmpty.AddMealWithViscosity(tc.c, tc.s, tc.f, tc.p, tc.fib, tc.gi, tc.visc, "llm_off")
			mStack.AddMealWithViscosity(tc.c, tc.s, tc.f, tc.p, tc.fib, tc.gi, tc.visc, "llm_off")
		} else {
			mEmpty.AddMeal(tc.c, tc.s, tc.f, tc.p, tc.fib, tc.gi)
			mStack.AddMeal(tc.c, tc.s, tc.f, tc.p, tc.fib, tc.gi)
		}

		wantLiq := expectedSolidSugarLiqMg(tc.c, tc.s, tc.f, tc.p, tc.fib, tc.visc, tc.matrixValid)
		if math.Abs(mStack.State[StateQstoLiqCarb]-wantLiq) > 1e-6 {
			t.Errorf("%s stacked: StateQstoLiqCarb=%.4f mg, want uniform P2b_Sug45 %.4f mg (no 50%% jump)",
				tc.name, mStack.State[StateQstoLiqCarb], wantLiq)
		}
		if math.Abs(mStack.State[StateQstoLiqCarb]-mEmpty.State[StateQstoLiqCarb]) > 1e-6 {
			t.Errorf("%s: stacked (%.4f) != empty-stomach (%.4f) aqueous sugar routing",
				tc.name, mStack.State[StateQstoLiqCarb], mEmpty.State[StateQstoLiqCarb])
		}
		if mStack.State[StateQsto2Carb] != 0.0 || mStack.State[StateQstoLiq2Carb] != 0.0 {
			t.Errorf("%s stacked: expected zero Q2/Liq2 teleportation, got Q2=%.4f Liq2=%.4f",
				tc.name, mStack.State[StateQsto2Carb], mStack.State[StateQstoLiq2Carb])
		}

		// Zero-sugar invariance on stacked meal.
		mZero := NewStubbingtonModel(83.90, 110.0, 1.1, 360.0)
		mZero.State[StateQstoFat] = 50000.0
		if tc.matrixValid {
			mZero.AddMealWithViscosity(tc.c, 0.0, tc.f, tc.p, tc.fib, tc.gi, tc.visc, "llm_off")
		} else {
			mZero.AddMeal(tc.c, 0.0, tc.f, tc.p, tc.fib, tc.gi)
		}
		if mZero.State[StateQstoLiqCarb] != 0.0 || mZero.State[StateQstoLiq2Carb] != 0.0 {
			t.Errorf("%s stacked zero-sugar entered liquid pools: liq1=%.4f liq2=%.4f",
				tc.name, mZero.State[StateQstoLiqCarb], mZero.State[StateQstoLiq2Carb])
		}

		// 12h carb mass conservation on stacked meal.
		scratch := solver.NewScratchBuffer(NumStates)
		absorbedG := 0.0
		fBio := mStack.Gut.F
		if fBio <= 0 {
			fBio = 0.90
		}
		const dt = 0.5
		for i := 0; i < int(720.0/dt); i++ {
			portalOutMgPerMin := mStack.Gut.KPortal * mStack.State[StateGPortal]
			absorbedG += (portalOutMgPerMin / fBio) * dt / 1000.0
			next := solver.IntegrateFast(0, mStack.State, dt, mStack.EquationsInto, scratch)
			copy(mStack.State, next)
			mStack.AdvanceForcingClocks(dt)
		}
		remG := (mStack.State[StateQsto1Carb] + mStack.State[StateQsto1_Antrum] + mStack.State[StateQsto_LipidBound] +
			mStack.State[StateQsto2Carb] + mStack.State[StateQstoLiqCarb] + mStack.State[StateQstoLiq2Carb] +
			mStack.State[StateQgutCarb] + mStack.State[StateGPortal]/fBio) / 1000.0
		totG := absorbedG + remG
		if math.Abs(totG-tc.c) > 0.1 {
			t.Errorf("%s stacked: 12h carb mass mismatch: absorbed=%.3fg rem=%.3fg total=%.3fg want=%.3fg",
				tc.name, absorbedG, remG, totG, tc.c)
		}
	}
}
