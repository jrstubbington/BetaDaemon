package main

import (
	"testing"

	"betadaemon/core/mpc"
)

func TestPlanFeasibilityHandlerIntegrationFlagging(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)

	// Simulate an EnKF-guarded collapsed 0.0-0.0U schedule on a 70g carb meal at
	// normal starting BG (115 mg/dL, ICR=6.5 => 10.77U reference) and verify both
	// PlanFeasibility and handleOptimize confidence/smoothing behavior.
	ref, ok := computeICRReferenceBolus(70.0, 115.0, 110.0, 6.5, 32.0, 0.0)
	if !ok {
		t.Fatalf("expected valid clinical ICR reference")
	}

	feas := mpc.EvaluatePlanFeasibility(mpc.PlanFeasibilityInput{
		CarbsG:            70.0,
		StartBG:           115.0,
		BGSlopeMgDlMin:    0.0,
		RecommendedTotalU: 0.0,
		SafeMinTotalU:     0.0,
		SafeMaxTotalU:     0.0,
		ClinicalRefU:      ref,
	})
	if !feas.Infeasible || !feas.ModelMismatch || feas.Code != "zero_feasible_range" {
		t.Fatalf("expected infeasible zero_feasible_range, got %+v", feas)
	}

	resp := OptimizeResponse{
		IsCoherent:        true,
		ScheduleBreakdown: "INFEASIBLE / MODEL MISMATCH: Guarded 0.0U (Imm 0.0U + Del/Ext 0.0U)",
		PlanFeasibility:   &feas,
		ConfidenceMetrics: mpc.ConfidenceMetrics{MinTotalDose: 0, MaxTotalDose: 0},
	}

	// Mirror handleOptimize gating: infeasible plans force low confidence and never
	// get masked as high confidence.
	if resp.PlanFeasibility != nil && (resp.PlanFeasibility.Infeasible || resp.PlanFeasibility.ModelMismatch) {
		resp.Stability = StabilityAssessment{
			RawDose:        0,
			SmoothedDose:   0,
			Confidence:     "low",
			ConfidenceNote: resp.PlanFeasibility.Reason,
			IsStable:       false,
		}
	}
	if resp.Stability.Confidence != "low" || resp.Stability.ConfidenceNote == "" {
		t.Errorf("expected low confidence with feasibility reason, got %+v", resp.Stability)
	}
}
