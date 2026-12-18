package mpc

import (
	"fmt"
	"math"
)

// Clinical sanity thresholds guarding against silent 0.0U or extreme
// model-ICR divergence on substantial carbohydrate meals at normal glucose.
const (
	FeasibilityMinCarbsG           = 20.0
	FeasibilityNormalStartBG       = 90.0
	FeasibilityCrashSlopeMgDlMin   = -1.0
	FeasibilityMaxICRReductionFrac = 0.65
	FeasibilityMinRefBolusU        = 2.0
)

// PlanFeasibility describes whether an optimized bolus plan exhibits severe
// model-clinical divergence or a collapsed feasible range (e.g. 0.0-0.0U on
// a substantial meal at normal starting glucose).
type PlanFeasibility struct {
	Infeasible       bool    `json:"infeasible"`
	ModelMismatch    bool    `json:"model_mismatch"`
	Code             string  `json:"code,omitempty"`
	RecommendedTotal float64 `json:"recommended_total_u"`
	ClinicalRefTotal float64 `json:"clinical_ref_u"`
	ReductionFrac    float64 `json:"reduction_frac"`
	Reason           string  `json:"reason,omitempty"`
}

// PlanFeasibilityInput supplies the post-guard schedule, clinical reference,
// and starting glucose context for feasibility evaluation.
type PlanFeasibilityInput struct {
	CarbsG            float64
	StartBG           float64
	BGSlopeMgDlMin    float64
	RecommendedTotalU float64
	SafeMinTotalU     float64
	SafeMaxTotalU     float64
	ClinicalRefU      float64
	PostHypoActive    bool
}

// ComputeIOBAdjustedClinicalRef returns the IOB-adjusted standard bolus
// reference: max(0, carbsG/icr + (currentBG - targetBG)/cf - activeIOB).
func ComputeIOBAdjustedClinicalRef(carbsG, currentBG, targetBG, icr, cf, activeIOB float64) (float64, bool) {
	if !(icr > 0) || !(currentBG > 0) || math.IsNaN(carbsG) || math.IsNaN(currentBG) {
		return 0, false
	}
	if carbsG < 0 {
		return 0, false
	}
	if activeIOB < 0 || math.IsNaN(activeIOB) {
		activeIOB = 0
	}
	corr := 0.0
	if cf > 0 && targetBG > 0 {
		corr = (currentBG - targetBG) / cf
	}
	ref := carbsG/icr + corr - activeIOB
	if math.IsNaN(ref) || math.IsInf(ref, 0) {
		return 0, false
	}
	if ref < 0 {
		ref = 0
	}
	return ref, true
}

// EvaluatePlanFeasibility checks whether a recommended plan collapsed to 0.0U
// or diverges excessively from the IOB-adjusted clinical ICR reference on a
// substantial carb meal starting at normal, non-crashing glucose.
func EvaluatePlanFeasibility(in PlanFeasibilityInput) PlanFeasibility {
	if in.PostHypoActive ||
		in.CarbsG < FeasibilityMinCarbsG ||
		in.StartBG < FeasibilityNormalStartBG ||
		in.BGSlopeMgDlMin < FeasibilityCrashSlopeMgDlMin ||
		in.ClinicalRefU < FeasibilityMinRefBolusU {
		return PlanFeasibility{}
	}

	reductionFrac := (in.ClinicalRefU - in.RecommendedTotalU) / in.ClinicalRefU
	if reductionFrac < 0 {
		reductionFrac = 0
	} else if reductionFrac > 1 {
		reductionFrac = 1
	}

	if in.RecommendedTotalU <= 0.05 && in.SafeMinTotalU <= 0.05 && in.SafeMaxTotalU <= 0.05 {
		return PlanFeasibility{
			Infeasible:       true,
			ModelMismatch:    true,
			Code:             "zero_feasible_range",
			RecommendedTotal: in.RecommendedTotalU,
			ClinicalRefTotal: in.ClinicalRefU,
			ReductionFrac:    reductionFrac,
			Reason: fmt.Sprintf(
				"Model mismatch: safe dose range collapsed to 0.0-0.0U on a %.0fg carb meal at %.0f mg/dL (IOB-adjusted ICR ref %.1fU). Verify recent meals, IOB, or CGM trend before dosing.",
				in.CarbsG, in.StartBG, in.ClinicalRefU,
			),
		}
	}

	if in.RecommendedTotalU <= 0.05 {
		return PlanFeasibility{
			Infeasible:       true,
			ModelMismatch:    true,
			Code:             "zero_bolus_large_meal",
			RecommendedTotal: in.RecommendedTotalU,
			ClinicalRefTotal: in.ClinicalRefU,
			ReductionFrac:    reductionFrac,
			Reason: fmt.Sprintf(
				"Model mismatch: optimizer recommended 0.0U on a %.0fg carb meal at %.0f mg/dL (IOB-adjusted ICR ref %.1fU). Verify logged events or model state before dosing.",
				in.CarbsG, in.StartBG, in.ClinicalRefU,
			),
		}
	}

	if reductionFrac > FeasibilityMaxICRReductionFrac {
		return PlanFeasibility{
			Infeasible:       true,
			ModelMismatch:    true,
			Code:             "extreme_icr_divergence",
			RecommendedTotal: in.RecommendedTotalU,
			ClinicalRefTotal: in.ClinicalRefU,
			ReductionFrac:    reductionFrac,
			Reason: fmt.Sprintf(
				"Model mismatch: recommended %.1fU is %.0f%% below your IOB-adjusted ICR reference (%.1fU) on a %.0fg carb meal at %.0f mg/dL. Review model sensitivity and IOB before dosing.",
				in.RecommendedTotalU, reductionFrac*100.0, in.ClinicalRefU, in.CarbsG, in.StartBG,
			),
		}
	}

	return PlanFeasibility{}
}

func evaluateCMAESFeasibility(mealCarbsG, startBG, totalDose float64, metrics ConfidenceMetrics, optCtx *OptimizationContext) *PlanFeasibility {
	if optCtx == nil || optCtx.ClinicalICR <= 0 {
		return nil
	}
	refU, ok := ComputeIOBAdjustedClinicalRef(mealCarbsG, startBG, optCtx.TargetBG, optCtx.ClinicalICR, optCtx.ClinicalCF, optCtx.ActiveIOB)
	if !ok {
		return nil
	}
	feas := EvaluatePlanFeasibility(PlanFeasibilityInput{
		CarbsG:            mealCarbsG,
		StartBG:           startBG,
		BGSlopeMgDlMin:    optCtx.BGSlopeMgDlMin,
		RecommendedTotalU: totalDose,
		SafeMinTotalU:     metrics.MinTotalDose,
		SafeMaxTotalU:     metrics.MaxTotalDose,
		ClinicalRefU:      refU,
	})
	return &feas
}
