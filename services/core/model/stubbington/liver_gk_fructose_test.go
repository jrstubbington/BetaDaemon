package stubbington

import (
	"math"
	"testing"
)

func TestHepaticGKFructoseLagAndDecay(t *testing.T) {
	m := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	m.SetNextMealFructoseShare(0.55)
	m.AddMealWithViscosity(60.0, 50.0, 0.0, 0.0, 0.0, 70.0, 0.18, "llm_off")
	m.AddInsulin(6.0)

	stepModel(m, 10)
	gk10 := m.State[StateHepaticGKAct]
	stepModel(m, 20)
	gk30 := m.State[StateHepaticGKAct]
	stepModel(m, 30)
	gk60 := m.State[StateHepaticGKAct]
	stepModel(m, 30)
	gk90 := m.State[StateHepaticGKAct]

	if gk10 >= gk30 || gk30 >= gk60 {
		t.Fatalf("expected catalytic GKAct lag rising from t=10..60m, got gk10=%.4f gk30=%.4f gk60=%.4f gk90=%.4f",
			gk10, gk30, gk60, gk90)
	}
	if gk30 > 0.45 {
		t.Fatalf("expected GKAct at t=30m to remain moderately lagged (<=0.45), got %.4f", gk30)
	}
	if gk90 < 0.45 {
		t.Fatalf("expected GKAct primed by t=90m (>=0.45), got %.4f", gk90)
	}

	// Once fructose clears, GKAct must decay monotonically toward 0.
	m.State[StateQstoLiqCarb] = 0
	m.State[StateQstoLiq2Carb] = 0
	m.Gut.ResetDeadTime()
	m.State[StateQgutCarb] = 0
	m.State[StateGPortal] = 0
	m.Gut.ActiveFructoseFrac = 0
	stepModel(m, 60)
	gkDecay := m.State[StateHepaticGKAct]
	if gkDecay >= gk90 {
		t.Fatalf("expected GKAct to decay after fructose clearance: gk90=%.4f after60m=%.4f", gk90, gkDecay)
	}
}

func TestHepaticGKEuglycemicNHGULift(t *testing.T) {
	ctx := &StepContext{
		BW:               81.87,
		BasalInsulinRate: 110.0,
		WallClockHour:    12.0,
	}
	ins := InsulinOutput{I: 220.0, Id: 220.0, Il: 180.0}
	endo := EndocrineOutput{}
	gut := GutOutput{Ra: 4.0, PortalFructoseFluxGh: 0.0}

	base := NewStubbingtonModel(81.87, 110.0, 1.1, 30.0)
	base.State[StateGPortal] = 800.0
	base.State[StateSigma] = 3.0
	base.State[StateGlycogen] = 900.0
	gp90 := 90.0 * base.Params.VG
	gt90 := base.State[StateGt]

	base.State[StateHepaticGKAct] = 0.0
	outUnprimed, derivUnprimed := base.Liver.ComputeDerivatives(base.State, ctx, ins, endo, gut, gp90, gt90, 80.0, 0.0, 0.0)
	if outUnprimed.NHGUDisposal != 0.0 {
		t.Fatalf("expected unprimed NHGU == 0 at BG=90 mg/dL (floor=105), got %.6f", outUnprimed.NHGUDisposal)
	}

	primed := base.Clone().(*StubbingtonModel)
	primed.State[StateHepaticGKAct] = 0.85
	outPrimed, derivPrimed := primed.Liver.ComputeDerivatives(primed.State, ctx, ins, endo, gut, gp90, gt90, 80.0, 0.0, 0.0)
	if outPrimed.NHGUDisposal <= 0.0 {
		t.Fatalf("expected primed GKAct=0.85 NHGU > 0 at BG=90 mg/dL (floor=%.1f), got %.6f",
			HepaticGKBaseFloorMgDl-(HepaticGKBaseFloorMgDl-HepaticGKPrimedFloorMgDl)*0.85, outPrimed.NHGUDisposal)
	}

	// Glycogen mass conservation: every gram of added NHGU must enter dGlycogen/dt.
	addedNHGU := outPrimed.NHGUDisposal - outUnprimed.NHGUDisposal
	addedDGlyc := derivPrimed[StateGlycogen] - derivUnprimed[StateGlycogen]
	if math.Abs(addedDGlyc-addedNHGU) > 1e-12 {
		t.Fatalf("glycogen mass conservation broken: addedNHGU=%.12f addedDGlyc=%.12f", addedNHGU, addedDGlyc)
	}
}

func TestHepaticGKZeroOnStarchDairyAndFasting(t *testing.T) {
	// Pure starch (sugars=0)
	mStarch := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mStarch.AddMeal(60.0, 0.0, 2.0, 4.0, 2.0, 75.0)
	stepModel(mStarch, 90)
	if mStarch.State[StateHepaticGKAct] != 0.0 {
		t.Fatalf("expected zero GKAct for zero-sugar starch, got %.8f", mStarch.State[StateHepaticGKAct])
	}

	// Dairy-only sugar (lactose, fructose share = 0.00)
	mDairy := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mDairy.SetNextMealFructoseShare(0.0)
	mDairy.AddMealWithViscosity(25.0, 24.0, 6.0, 12.0, 0.0, 35.0, 0.15, "llm_off")
	stepModel(mDairy, 90)
	if mDairy.State[StateHepaticGKAct] != 0.0 {
		t.Fatalf("expected zero GKAct for dairy-only lactose meal, got %.8f", mDairy.State[StateHepaticGKAct])
	}

	// Pure zero-carb correction bolus & fasting equilibrium
	mCorr := NewStubbingtonModel(81.87, 110.0, 1.1, 360.0)
	mCorr.InjectBG(220.0)
	d0 := mCorr.Equations(0, mCorr.GetStateVector())
	if d0[StateHepaticGKAct] != 0.0 {
		t.Fatalf("expected d(GKAct)/dt == 0 at fasting/zero-carb, got %.12f", d0[StateHepaticGKAct])
	}
	mCorr.AddInsulin(3.0)
	stepModel(mCorr, 180)
	if mCorr.State[StateHepaticGKAct] != 0.0 {
		t.Fatalf("expected GKAct == 0 throughout pure correction bolus, got %.12f", mCorr.State[StateHepaticGKAct])
	}
}
