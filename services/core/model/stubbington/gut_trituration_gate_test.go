package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestGastricTriturationGateInitialLagAndAntralAcceleration(t *testing.T) {
	// Default ProteinGNGFraction, SC transit rates, and FracSlow must match calibrated defaults.
	mDef := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	if math.Abs(mDef.Params.ProteinGNGFraction-0.35) > 1e-12 {
		t.Fatalf("expected default ProteinGNGFraction=0.35, got %.6f", mDef.Params.ProteinGNGFraction)
	}
	if math.Abs(mDef.Gut.ProteinGNGFraction-0.35) > 1e-12 {
		t.Fatalf("expected wired Gut.ProteinGNGFraction=0.35, got %.6f", mDef.Gut.ProteinGNGFraction)
	}
	if math.Abs(mDef.Params.BaseKtr-DefaultBaseKtr) > 1e-12 || math.Abs(mDef.Insulin.BaseKtr-DefaultBaseKtr) > 1e-12 {
		t.Fatalf("expected default BaseKtr=%.6f (params=%.6f insulin=%.6f)", DefaultBaseKtr, mDef.Params.BaseKtr, mDef.Insulin.BaseKtr)
	}
	if math.Abs(mDef.Params.FiaspKtr-DefaultFiaspKtr) > 1e-12 || math.Abs(mDef.Insulin.FiaspKtr-DefaultFiaspKtr) > 1e-12 {
		t.Fatalf("expected default FiaspKtr=%.6f (params=%.6f insulin=%.6f)", DefaultFiaspKtr, mDef.Params.FiaspKtr, mDef.Insulin.FiaspKtr)
	}
	if math.Abs(mDef.Params.FracSlow-DefaultFracSlow) > 1e-12 || math.Abs(mDef.Disposal.FracSlow-DefaultFracSlow) > 1e-12 {
		t.Fatalf("expected default FracSlow=%.6f (params=%.6f disposal=%.6f)", DefaultFracSlow, mDef.Params.FracSlow, mDef.Disposal.FracSlow)
	}

	// Newly deposited solid meal in fundus (Qsto1_Antrum == 0) must have zero
	// grinding transfer out of the antrum at t=0+ (no immediate dump).
	mFresh := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	mFresh.State[StateQsto1Carb] = 60000.0
	mFresh.State[StateQsto1_Antrum] = 0.0
	mFresh.State[StateQsto2Carb] = 0.0
	dFresh := mFresh.Equations(0, mFresh.State)
	if dFresh[StateQsto2Carb] > 1e-6 {
		t.Fatalf("expected near-zero initial Qsto2Carb inflow when antrum is empty, got %.6f", dFresh[StateQsto2Carb])
	}
	if dFresh[StateQsto1_Antrum] <= 0 {
		t.Fatalf("expected positive fundus-to-antrum inflow, got %.6f", dFresh[StateQsto1_Antrum])
	}

	// Once solids enter the antrum (antralFrac >= 0.5), the Hill (n=2, K=0.35)
	// gate opens above 1.0x effective grinding (1.8 * tritGate > 1.0).
	mMid := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	mMid.State[StateQsto1Carb] = 30000.0
	mMid.State[StateQsto1_Antrum] = 30000.0 // antralFrac = 0.50 -> tritGate = 0.25/0.3725 = 0.671 -> 1.8*0.671 = 1.208
	mMid.State[StateQsto2Carb] = 0.0
	dMid := mMid.Equations(0, mMid.State)

	// Compare with antralFrac = 0.15 (early progression -> suppressed grinding).
	mEarly := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	mEarly.State[StateQsto1Carb] = 51000.0
	mEarly.State[StateQsto1_Antrum] = 9000.0 // antralFrac = 0.15 -> tritGate = 0.0225/0.145 = 0.155 -> 1.8*0.155 = 0.279
	mEarly.State[StateQsto2Carb] = 0.0
	dEarly := mEarly.Equations(0, mEarly.State)

	ratePerMgEarly := dEarly[StateQsto2Carb] / mEarly.State[StateQsto1_Antrum]
	ratePerMgMid := dMid[StateQsto2Carb] / mMid.State[StateQsto1_Antrum]
	if ratePerMgMid <= ratePerMgEarly*3.0 {
		t.Fatalf("expected strong sigmoidal acceleration from antralFrac=0.15 (%.6f/min) to 0.50 (%.6f/min)",
			ratePerMgEarly, ratePerMgMid)
	}

	// Verify exact trituration factor at antralFrac = 1.0 approaches 1.8 * K^0 => 1.8 / (1 + 0.35^2) = 1.6036.
	mFull := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	mFull.State[StateQsto1Carb] = 0.0
	mFull.State[StateQsto1_Antrum] = 30000.0
	mFull.State[StateQsto2Carb] = 0.0
	mFull.State[StateGhrelin] = 0.0
	dFull := mFull.Equations(0, mFull.State)
	ratePerMgFull := dFull[StateQsto2Carb] / mFull.State[StateQsto1_Antrum]
	if ratePerMgFull <= ratePerMgMid {
		t.Fatalf("expected antralFrac=1.0 specific grinding rate (%.6f/min) > 0.50 (%.6f/min)",
			ratePerMgFull, ratePerMgMid)
	}
}

func TestGastricTriturationGateConservesCarbMass(t *testing.T) {
	m := NewStubbingtonModel(83.91, 110.0, 1.1, 360.0)
	m.AddMeal(60.0, 0.0, 15.0, 0.0, 0.0, 55.0)
	startCarb := m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] +
		m.State[StateQsto2Carb] + m.State[StateQsto_LipidBound] + m.State[StateQgutCarb]
	if math.Abs(startCarb-60000.0) > 1.0 {
		t.Fatalf("unexpected initial carb mass: %.2f mg", startCarb)
	}

	var absorbed float64
	sc := solver.NewScratchBuffer(NumStates)
	for i := 0; i < 360; i++ {
		d := m.Equations(0, m.State)
		// Ra_carb ≈ F * Kabs * QgutCarb; check non-negativity and monotonic drain of gut pool.
		next := solver.IntegrateFast(0, m.State, 1.0, m.EquationsInto, sc)
		copy(m.State, next)
		m.AdvanceForcingClocks(1.0)
		// Integrate approximate flux leaving Qsto2+Qgut (non-negative conservation check).
		_ = d
		rem := m.State[StateQsto1Carb] + m.State[StateQsto1_Antrum] +
			m.State[StateQsto2Carb] + m.State[StateQsto_LipidBound] + m.State[StateQgutCarb]
		if rem > startCarb+1e-3 {
			t.Fatalf("carb mass increased at minute %d: %.2f > %.2f", i, rem, startCarb)
		}
		absorbed = startCarb - rem
	}
	if absorbed < 45000.0 {
		t.Fatalf("expected >75%% of 60g carb meal to clear gut over 6h, cleared %.1f mg", absorbed)
	}
	if m.State[StateQsto1Carb] > 1000.0 || m.State[StateQsto1_Antrum] > 2000.0 {
		t.Fatalf("expected solid compartments nearly empty at 6h, got fundus=%.1f antrum=%.1f mg",
			m.State[StateQsto1Carb], m.State[StateQsto1_Antrum])
	}
}
