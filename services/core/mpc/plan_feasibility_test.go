package mpc

import (
	"math"
	"testing"

	"betadaemon/core/model/stubbington"
)

func TestSplitAndExtendedWaveConvergeNearClinicalICR(t *testing.T) {
	const (
		weight  = 81.87
		basal   = 1.1
		startBG = 115.0
		carbs   = 70.0
		sugars  = 34.0
		fat     = 4.0
		protein = 4.0
		fiber   = 2.0
		gi      = 75.0
		icr     = 6.5
		cf      = 32.0
		target  = 110.0
	)

	makeModel := func(autoBasal bool) *stubbington.StubbingtonModel {
		m := stubbington.NewStubbingtonModel(weight, 110.0, basal, 360.0)
		m.EnableAutoBasal = autoBasal
		m.AutoBasalGain = 1.5
		m.InjectBG(startBG)
		return m
	}

	splitCtx := &OptimizationContext{
		ActiveIOB:       0.0,
		AutoBasalActive: true,
		ClinicalICR:     icr,
		ClinicalCF:      cf,
		TargetBG:        target,
	}
	mwCtx := &OptimizationContext{
		ActiveIOB:       0.0,
		AutoBasalActive: false,
		ClinicalICR:     icr,
		ClinicalCF:      cf,
		TargetBG:        target,
	}

	splitRes := OptimizeBolusSplitCMAESWithContext(
		makeModel(true), nil, 600, 30.0, carbs, sugars, fat, protein, fiber, gi, false, nil, splitCtx,
	)
	splitManualRes := OptimizeBolusSplitCMAESWithContext(
		makeModel(false), nil, 600, 30.0, carbs, sugars, fat, protein, fiber, gi, false, nil, mwCtx,
	)
	mwRes := OptimizeBolusMultiWaveCMAESWithContext(
		makeModel(false), nil, 600, 30.0, carbs, sugars, fat, protein, fiber, gi, false, nil, mwCtx,
	)

	t.Logf("70g fast-carb @115mg/dL (ICR ref ~10.8U): Split(Auto)=%.1fU (%s) | Split(Manual)=%.1fU | ExtWave=%.1fU (%s)",
		splitRes.TotalDose, splitRes.Breakdown, splitManualRes.TotalDose, mwRes.TotalDose, mwRes.Breakdown)

	if splitRes.TotalDose < 8.5 || splitRes.TotalDose > 12.5 {
		t.Errorf("Auto-Safe Split total = %.1fU, want in [8.5, 12.5]U", splitRes.TotalDose)
	}
	if mwRes.TotalDose < 8.5 || mwRes.TotalDose > 12.5 {
		t.Errorf("Extended Wave total = %.1fU, want in [8.5, 12.5]U", mwRes.TotalDose)
	}
	if math.Abs(splitManualRes.TotalDose-mwRes.TotalDose) > 1.5 {
		t.Errorf("Matched manual Split (%.1fU) and Extended Wave (%.1fU) diverged by > 1.5U",
			splitManualRes.TotalDose, mwRes.TotalDose)
	}
	if math.Abs(splitRes.TotalDose-mwRes.TotalDose) > 2.0 {
		t.Errorf("Auto-Safe Split (%.1fU) and Extended Wave (%.1fU) diverged by > 2.0U",
			splitRes.TotalDose, mwRes.TotalDose)
	}
	if splitRes.Feasibility == nil || splitRes.Feasibility.Infeasible {
		t.Errorf("expected feasible Auto-Safe Split result, got %+v", splitRes.Feasibility)
	}
	if mwRes.Feasibility == nil || mwRes.Feasibility.Infeasible {
		t.Errorf("expected feasible Extended Wave result, got %+v", mwRes.Feasibility)
	}
}

func TestEvaluatePlanFeasibilityGuardrail(t *testing.T) {
	cases := []struct {
		name           string
		in             PlanFeasibilityInput
		wantInfeasible bool
		wantCode       string
	}{
		{
			name: "zero_feasible_range_on_70g_meal",
			in: PlanFeasibilityInput{
				CarbsG: 70, StartBG: 115, BGSlopeMgDlMin: 0.0,
				RecommendedTotalU: 0.0, SafeMinTotalU: 0.0, SafeMaxTotalU: 0.0,
				ClinicalRefU: 10.7,
			},
			wantInfeasible: true,
			wantCode:       "zero_feasible_range",
		},
		{
			name: "zero_bolus_even_if_safe_max_nonzero",
			in: PlanFeasibilityInput{
				CarbsG: 50, StartBG: 120, BGSlopeMgDlMin: 0.1,
				RecommendedTotalU: 0.0, SafeMinTotalU: 0.0, SafeMaxTotalU: 2.0,
				ClinicalRefU: 7.7,
			},
			wantInfeasible: true,
			wantCode:       "zero_bolus_large_meal",
		},
		{
			name: "extreme_icr_divergence_over_65pct_reduction",
			in: PlanFeasibilityInput{
				CarbsG: 70, StartBG: 115, BGSlopeMgDlMin: 0.0,
				RecommendedTotalU: 3.0, SafeMinTotalU: 2.5, SafeMaxTotalU: 3.5,
				ClinicalRefU: 10.7,
			},
			wantInfeasible: true,
			wantCode:       "extreme_icr_divergence",
		},
		{
			name: "reasonable_dose_within_tolerance_is_feasible",
			in: PlanFeasibilityInput{
				CarbsG: 70, StartBG: 115, BGSlopeMgDlMin: 0.0,
				RecommendedTotalU: 9.3, SafeMinTotalU: 8.5, SafeMaxTotalU: 10.8,
				ClinicalRefU: 10.7,
			},
			wantInfeasible: false,
		},
		{
			name: "low_starting_bg_exempt_from_mismatch",
			in: PlanFeasibilityInput{
				CarbsG: 30, StartBG: 78, BGSlopeMgDlMin: 0.0,
				RecommendedTotalU: 0.0, SafeMinTotalU: 0.0, SafeMaxTotalU: 0.0,
				ClinicalRefU: 4.0,
			},
			wantInfeasible: false,
		},
		{
			name: "actively_crashing_bg_exempt_from_mismatch",
			in: PlanFeasibilityInput{
				CarbsG: 45, StartBG: 105, BGSlopeMgDlMin: -1.5,
				RecommendedTotalU: 0.0, SafeMinTotalU: 0.0, SafeMaxTotalU: 0.0,
				ClinicalRefU: 6.9,
			},
			wantInfeasible: false,
		},
		{
			name: "small_snack_below_20g_exempt",
			in: PlanFeasibilityInput{
				CarbsG: 15, StartBG: 100, BGSlopeMgDlMin: 0.0,
				RecommendedTotalU: 0.0, SafeMinTotalU: 0.0, SafeMaxTotalU: 0.0,
				ClinicalRefU: 2.3,
			},
			wantInfeasible: false,
		},
		{
			name: "high_iob_making_ref_small_exempt",
			in: PlanFeasibilityInput{
				CarbsG: 40, StartBG: 110, BGSlopeMgDlMin: 0.0,
				RecommendedTotalU: 0.0, SafeMinTotalU: 0.0, SafeMaxTotalU: 0.0,
				ClinicalRefU: 1.5,
			},
			wantInfeasible: false,
		},
		{
			name: "post_hypo_guard_active_exempt",
			in: PlanFeasibilityInput{
				CarbsG: 30, StartBG: 95, BGSlopeMgDlMin: 0.0,
				RecommendedTotalU: 0.0, SafeMinTotalU: 0.0, SafeMaxTotalU: 0.0,
				ClinicalRefU: 4.6, PostHypoActive: true,
			},
			wantInfeasible: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluatePlanFeasibility(tc.in)
			if got.Infeasible != tc.wantInfeasible {
				t.Fatalf("Infeasible = %v, want %v (got=%+v)", got.Infeasible, tc.wantInfeasible, got)
			}
			if tc.wantInfeasible && got.Code != tc.wantCode {
				t.Errorf("Code = %q, want %q", got.Code, tc.wantCode)
			}
			if tc.wantInfeasible && (!got.ModelMismatch || got.Reason == "") {
				t.Errorf("expected ModelMismatch=true and non-empty Reason, got %+v", got)
			}
		})
	}
}
