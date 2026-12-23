package mpc

import (
	"math"
	"testing"

	"betadaemon/core/model/stubbington"
	"betadaemon/core/solver"
	"betadaemon/pkg/delivery"
)

func buildPostHighFatLowBGModel() *stubbington.StubbingtonModel {
	m := tunedChampionModel(81.87, 0.75, 360.0, 115.0)
	m.SetWallClockHour(18.0)
	m.AddInsulin(3.5)
	m.AddMeal(37.0, 5.0, 44.0, 41.0, 3.0, 55.0)
	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	for min := 0; min < 87; min++ {
		next := solver.IntegrateFast(float64(min%5), m.GetStateVector(), 1.0, m.EquationsInto, scratch)
		m.SetStateVector(next)
		m.AdvanceWallClock(1.0)
	}
	m.InjectBG(92.0)
	return m
}

func assertScheduleLowFatBounds(t *testing.T, label string, totalDose, immUnits float64, sched DoseSchedule, plan BolusPlan) {
	t.Helper()
	if totalDose <= 0 {
		t.Fatalf("%s: expected positive bolus for 68g carb meal at BG 92, got %.2fU", label, totalDose)
	}
	upfrontFrac := immUnits / totalDose
	if upfrontFrac < LowFatMinUpfrontFraction-1e-9 {
		t.Fatalf("%s: upfront fraction %.3f (Imm %.2fU / Total %.2fU) < %.2f (plan=%+v sched=%+v)",
			label, upfrontFrac, immUnits, totalDose, LowFatMinUpfrontFraction, plan, sched)
	}
	if plan.PreBolusMin < 0 {
		t.Fatalf("%s: post-meal delaying of upfront bolus forbidden (PreBolusMin=%d)", label, plan.PreBolusMin)
	}
	if plan.DelayMin > LowFatMaxDelayMin {
		t.Fatalf("%s: DelayMin=%d exceeded max %d min (plan=%+v)", label, plan.DelayMin, LowFatMaxDelayMin, plan)
	}
	if lastDel := sched.LastDeliveryMin(); lastDel > LowFatMaxDelayMin {
		t.Fatalf("%s: schedule LastDeliveryMin=%d exceeded max %d min (sched=%+v)", label, lastDel, LowFatMaxDelayMin, sched)
	}
}

func TestLowFatMealAfterHighFatMealOptimizerGuardrails(t *testing.T) {
	const (
		horizonMin = 600
		maxBolus   = 30.0
		carbs2     = 68.0
		sugars2    = 0.0
		fat2       = 4.0
		protein2   = 4.0
		fiber2     = 0.0
		gi2        = 75.0
	)
	history := testPumpHistory(92.0)
	baseModel := buildPostHighFatLowBGModel()

	// 1. Predicted zero-bolus curve must rise within the first 30-45 minutes (not flat for 60m).
	scratch := solver.NewScratchBuffer(stubbington.NumStates)
	zeroTraj := PredictScheduleFastPlasma(
		baseModel.Clone(), DoseSchedule{}, horizonMin,
		carbs2, sugars2, fat2, protein2, fiber2, gi2, scratch,
	)
	if zeroTraj[6] <= 94.0 || zeroTraj[9] <= 105.0 {
		t.Fatalf("expected 68C/4F/4P after 37C/44F/41P to rise within 30-45m: t=0:%.1f t=30:%.1f t=45:%.1f t=60:%.1f",
			zeroTraj[0], zeroTraj[6], zeroTraj[9], zeroTraj[12])
	}

	// 2. Test both default pump profile and Omnipod 5 AutoMode (the profile that triggered +150m FU)
	// with EstLowBG=78 < 80, where naive clampImmediate would have forced 0U upfront.
	o5 := NewPumpConstraints(delivery.Omnipod5())
	contexts := []struct {
		name      string
		autoBasal bool
		ctx       *OptimizationContext
	}{
		{
			name:      "default_profile_borderline_p10",
			autoBasal: false,
			ctx: &OptimizationContext{
				EstLowBG:           78.0,
				ActiveIOB:          1.5,
				BGSlopeMgDlMin:     0.0,
				MinutesSinceLastBG: 2.0,
			},
		},
		{
			name:      "omnipod5_automode_borderline_p10",
			autoBasal: true,
			ctx: &OptimizationContext{
				EstLowBG:           78.0,
				ActiveIOB:          1.5,
				BGSlopeMgDlMin:     0.0,
				MinutesSinceLastBG: 2.0,
				Constraints:        &o5,
				AutoBasalActive:    true,
			},
		},
	}

	for _, tc := range contexts {
		t.Run(tc.name, func(t *testing.T) {
			mSplit := baseModel.Clone().(*stubbington.StubbingtonModel)
			mSplit.EnableAutoBasal = tc.autoBasal
			splitRes := OptimizeBolusSplitCMAESWithContext(
				mSplit, history, horizonMin, maxBolus,
				carbs2, sugars2, fat2, protein2, fiber2, gi2, false, nil, tc.ctx,
			)
			t.Logf("%s split_cmaes: %s (total=%.2fU imm=%.2fU del=%.2fU @ %dm)",
				tc.name, splitRes.Breakdown, splitRes.TotalDose, splitRes.Plan.ImmediateUnits, splitRes.Plan.DelayedUnits, splitRes.Plan.DelayMin)
			assertScheduleLowFatBounds(t, tc.name+"/split_cmaes", splitRes.TotalDose, splitRes.Plan.ImmediateUnits, splitRes.Schedule, splitRes.Plan)

			mMW := baseModel.Clone().(*stubbington.StubbingtonModel)
			mMW.EnableAutoBasal = tc.autoBasal
			mwRes := OptimizeBolusMultiWaveCMAESWithContext(
				mMW, history, horizonMin, maxBolus,
				carbs2, sugars2, fat2, protein2, fiber2, gi2, false, nil, tc.ctx,
			)
			t.Logf("%s multiwave_cmaes: %s (total=%.2fU imm=%.2fU del=%.2fU @ %dm)",
				tc.name, mwRes.Breakdown, mwRes.TotalDose, mwRes.Plan.ImmediateUnits, mwRes.Plan.DelayedUnits, mwRes.Plan.DelayMin)
			assertScheduleLowFatBounds(t, tc.name+"/multiwave_cmaes", mwRes.TotalDose, mwRes.Plan.ImmediateUnits, mwRes.Schedule, mwRes.Plan)

			mBk := baseModel.Clone().(*stubbington.StubbingtonModel)
			mBk.EnableAutoBasal = tc.autoBasal
			bkRes := OptimizeBolusBucketsCMAESWithContext(
				mBk, history, horizonMin, maxBolus,
				carbs2, sugars2, fat2, protein2, fiber2, gi2, false, tc.ctx,
			)
			bkImm := bkRes.Schedule.ImmediateUnits()
			t.Logf("%s buckets_cmaes: %s (total=%.2fU imm=%.2fU last=%dm)",
				tc.name, bkRes.Breakdown, bkRes.TotalDose, bkImm, bkRes.Schedule.LastDeliveryMin())
			assertScheduleLowFatBounds(t, tc.name+"/buckets_cmaes", bkRes.TotalDose, bkImm, bkRes.Schedule, BolusPlan{ImmediateUnits: bkImm})
		})
	}

	// 3. Grid search optimizer (OptimizeBolusWithConfig) must also enforce >= 70% upfront and <= 60m delay.
	gridPlan, _, _ := OptimizeBolusWithConfig(
		baseModel.Clone(), history, horizonMin, maxBolus,
		carbs2, sugars2, fat2, protein2, fiber2, gi2, false,
		GridSearchConfig{Constraints: &o5},
	)
	gridTotal := gridPlan.ImmediateUnits + gridPlan.DelayedUnits
	gridSched := ScheduleFromBolusPlan(gridPlan)
	t.Logf("grid_search: Imm %.2fU (pb=%dm) + Del %.2fU @ %dm (total=%.2fU)",
		gridPlan.ImmediateUnits, gridPlan.PreBolusMin, gridPlan.DelayedUnits, gridPlan.DelayMin, gridTotal)
	assertScheduleLowFatBounds(t, "grid_search", gridTotal, gridPlan.ImmediateUnits, gridSched, gridPlan)
}

func TestLowFatHypoProtectionExceptionWhenLowAndFalling(t *testing.T) {
	const (
		horizonMin = 600
		maxBolus   = 30.0
	)
	history := testPumpHistory(70.0)
	fallingCtx := &OptimizationContext{
		EstLowBG:           65.0,
		BGSlopeMgDlMin:     -0.8,
		MinutesSinceLastBG: 2.0,
	}

	g := ResolveMealSplitGuardrails(68.0, 4.0, 4.0, 70.0, fallingCtx)
	if !g.HypoDelayException || g.EnforceLowFat {
		t.Fatalf("expected HypoDelayException=true, EnforceLowFat=false at BG=70 falling (-0.8), got %+v", g)
	}

	// Borderline non-falling (slope=-0.2 at BG=70) or BG >= 75 falling still enforces low-fat guardrail.
	gFlat := ResolveMealSplitGuardrails(68.0, 4.0, 4.0, 70.0, &OptimizationContext{BGSlopeMgDlMin: -0.2})
	if !gFlat.EnforceLowFat || gFlat.HypoDelayException {
		t.Fatalf("expected EnforceLowFat=true when slope=-0.2 (not actively falling < -0.5), got %+v", gFlat)
	}
	gHigherBG := ResolveMealSplitGuardrails(68.0, 4.0, 4.0, 78.0, &OptimizationContext{BGSlopeMgDlMin: -0.8})
	if !gHigherBG.EnforceLowFat || gHigherBG.HypoDelayException {
		t.Fatalf("expected EnforceLowFat=true at BG=78 (>=75), got %+v", gHigherBG)
	}

	splitRes := OptimizeBolusSplitCMAESWithContext(
		testPumpModel(70.0, false), history, horizonMin, maxBolus,
		68.0, 0.0, 4.0, 4.0, 0.0, 75.0, false, nil, fallingCtx,
	)
	if splitRes.Plan.ImmediateUnits != 0 {
		t.Fatalf("expected hypo-protection exception at BG=70 falling to clamp immediate bolus to 0U, got Imm=%.2fU (%s)",
			splitRes.Plan.ImmediateUnits, splitRes.Breakdown)
	}
	if splitRes.Plan.DelayedUnits <= 0 || splitRes.Plan.DelayMin < ImmediateBolusWindowMin {
		t.Fatalf("expected delayed bolus >= %dm for recovering low-BG meal, got Del=%.2fU @ %dm",
			ImmediateBolusWindowMin, splitRes.Plan.DelayedUnits, splitRes.Plan.DelayMin)
	}

	mwRes := OptimizeBolusMultiWaveCMAESWithContext(
		testPumpModel(70.0, false), history, horizonMin, maxBolus,
		68.0, 0.0, 4.0, 4.0, 0.0, 75.0, false, nil, fallingCtx,
	)
	if mwRes.Plan.ImmediateUnits != 0 {
		t.Fatalf("expected multi-wave hypo-protection exception at BG=70 falling to clamp immediate bolus to 0U, got Imm=%.2fU (%s)",
			mwRes.Plan.ImmediateUnits, mwRes.Breakdown)
	}
}

func TestHighFatMealRetainsSplitAndExtendedFlexibility(t *testing.T) {
	const (
		horizonMin = 600
		maxBolus   = 30.0
	)
	g := ResolveMealSplitGuardrails(75.0, 45.0, 40.0, 115.0, nil)
	if g.EnforceLowFat || g.HypoDelayException {
		t.Fatalf("expected no low-fat guardrail on 75C/45F/40P meal, got %+v", g)
	}

	history := testPumpHistory(115.0)
	mwRes := OptimizeBolusMultiWaveCMAESWithContext(
		testPumpModel(115.0, false), history, horizonMin, maxBolus,
		75.0, 5.0, 45.0, 40.0, 3.0, 55.0, false, nil, nil,
	)
	t.Logf("high_fat 75C/45F/40P multiwave: %s (imm=%.2fU del=%.2fU last=%dm)",
		mwRes.Breakdown, mwRes.Plan.ImmediateUnits, mwRes.Plan.DelayedUnits, mwRes.Schedule.LastDeliveryMin())
	if mwRes.TotalDose <= 0 {
		t.Fatalf("expected positive bolus for 75C/45F/40P meal")
	}
	hasFlexTail := mwRes.Schedule.LastDeliveryMin() > LowFatMaxDelayMin || (mwRes.Plan.ImmediateUnits/mwRes.TotalDose) < LowFatMinUpfrontFraction
	if !hasFlexTail {
		t.Fatalf("expected high-fat meal multiwave to preserve >60m or <70%% upfront flexibility, got %s", mwRes.Breakdown)
	}

	splitRes := OptimizeBolusSplitCMAESWithContext(
		testPumpModel(115.0, false), history, horizonMin, maxBolus,
		75.0, 5.0, 45.0, 40.0, 3.0, 55.0, false, nil, nil,
	)
	t.Logf("high_fat 75C/45F/40P split: %s (imm=%.2fU del=%.2fU delay=%dm)",
		splitRes.Breakdown, splitRes.Plan.ImmediateUnits, splitRes.Plan.DelayedUnits, splitRes.Plan.DelayMin)
	if splitRes.TotalDose <= 0 {
		t.Fatalf("expected positive bolus for 75C/45F/40P split meal")
	}
	hasSplitFlex := splitRes.Schedule.LastDeliveryMin() > LowFatMaxDelayMin || (splitRes.Plan.ImmediateUnits/splitRes.TotalDose) < LowFatMinUpfrontFraction
	if !hasSplitFlex {
		t.Fatalf("expected high-fat meal split optimizer to preserve >60m or <70%% upfront flexibility, got %s", splitRes.Breakdown)
	}
}

func TestLowFatDecoderAndPostScaleGuardrailRounding(t *testing.T) {
	c := DefaultConstraints()
	g := ResolveMealSplitGuardrails(68.0, 4.0, 4.0, 92.0, nil)

	// Decoder must convert 0U upfront + 5.1U @ +150m into >= 70% upfront and <= 60m delay.
	uSplit := []float64{0.0, 0.0, 5.1 / 30.0, 0.9}
	sched, plan, _, _ := decodeSplitBolusWithGuardrails(uSplit, 600, 30.0, 10, true, c, g)
	if math.Abs(sched.TotalUnits()-5.1) > 1e-9 {
		t.Fatalf("expected preserved total 5.1U, got %.2fU", sched.TotalUnits())
	}
	if plan.ImmediateUnits < 3.6-1e-9 {
		t.Fatalf("expected 5.1U low-fat split to ceiling-snap >= 3.6U upfront (70.6%%), got %.2fU", plan.ImmediateUnits)
	}
	if plan.DelayMin > LowFatMaxDelayMin || sched.LastDeliveryMin() > LowFatMaxDelayMin {
		t.Fatalf("expected delay <= %dm, got DelayMin=%d LastDeliveryMin=%d", LowFatMaxDelayMin, plan.DelayMin, sched.LastDeliveryMin())
	}

	// Post-scaling schedule guardrail must repair rounding that dips below 70% and clamp delays > 60m.
	postSched := DoseSchedule{
		MealStartMin: 0,
		Boluses: []DiscreteBolus{
			{AtMin: 0, Units: 3.5},
			{AtMin: 150, Units: 1.6},
		},
	}
	EnforceLowFatScheduleGuardrails(&postSched, g, c)
	if math.Abs(postSched.TotalUnits()-5.1) > 1e-9 {
		t.Fatalf("expected post-guardrail total 5.1U, got %.2fU", postSched.TotalUnits())
	}
	if postSched.ImmediateUnits()/postSched.TotalUnits() < LowFatMinUpfrontFraction-1e-9 {
		t.Fatalf("expected >= 70%% immediate after EnforceLowFatScheduleGuardrails, got %.2f/%.2f",
			postSched.ImmediateUnits(), postSched.TotalUnits())
	}
	if postSched.LastDeliveryMin() > LowFatMaxDelayMin {
		t.Fatalf("expected LastDeliveryMin <= %dm after EnforceLowFatScheduleGuardrails, got %d",
			LowFatMaxDelayMin, postSched.LastDeliveryMin())
	}

	// Omnipod 5 0.05U step works cleanly in MultiWave AutoMode (no extended wave, <=60m FU).
	o5 := NewPumpConstraints(delivery.Omnipod5())
	uMW := []float64{0.9, 0.0, 0.5, 0.8, 0.17, 1.0, 0.9}
	mwSched, mwPlan, _, _ := decodeMultiWaveWithGuardrails(uMW, 30.0, 10, true, 0, o5, true, g)
	if len(mwSched.ExtendedWaves) != 0 {
		t.Fatalf("expected 0 extended waves in Omnipod 5 AutoMode, got %+v", mwSched.ExtendedWaves)
	}
	if mwSched.TotalUnits() <= 0 || mwPlan.ImmediateUnits/mwSched.TotalUnits() < LowFatMinUpfrontFraction-1e-9 {
		t.Fatalf("expected >= 70%% immediate in Omnipod 5 multiwave, got imm=%.2f total=%.2f (%+v)",
			mwPlan.ImmediateUnits, mwSched.TotalUnits(), mwSched)
	}
	if mwSched.LastDeliveryMin() > LowFatMaxDelayMin {
		t.Fatalf("expected LastDeliveryMin <= %dm in Omnipod 5 multiwave, got %d", LowFatMaxDelayMin, mwSched.LastDeliveryMin())
	}
}
