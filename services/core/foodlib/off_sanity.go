package foodlib

import (
	"fmt"
	"math"
)

// OFFSanityIssue represents one deterministic plausibility failure found in an
// Open Food Facts payload (per-serving values). Codes are stable identifiers
// consumed by the UI to decide when a label-scan fallback is needed.
type OFFSanityIssue struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// Deterministic sanity issue codes in stable reporting order.
const (
	SanityCodeMissingServingSize      = "missing_serving_size"
	SanityCodeSugarsExceedCarbs       = "sugars_exceed_carbs"
	SanityCodeFiberExceedsCarbs       = "fiber_exceeds_carbs"
	SanityCodeSaturatedFatExceedsFat  = "saturated_fat_exceeds_fat"
	SanityCodeSuspiciousZeroMacros    = "suspicious_zero_macros"
	SanityCodeAtwaterDrift            = "atwater_drift"
	SanityCodeBarcodeNotFound         = "barcode_not_found"
)

const (
	// atwaterDriftTolerance is the relative Atwater-vs-reported energy drift
	// (20%) beyond which a payload is considered suspect.
	atwaterDriftTolerance = 0.20
	// lowCalorieFloor kcal below which label rounding makes the percentage
	// Atwater check unreliable, so the drift check is skipped.
	lowCalorieFloor = 20.0
)

// SanityCheckOFFProduct runs deterministic plausibility checks against a
// normalized OFF product (per-serving macros). It returns issues in a stable
// order so callers can treat any non-empty slice as "suspect" and gate
// expensive VLM verification behind it.
func SanityCheckOFFProduct(p OFFProduct) []OFFSanityIssue {
	issues := make([]OFFSanityIssue, 0)

	if p.ServingWeightG == nil || *p.ServingWeightG <= 0 {
		issues = append(issues, OFFSanityIssue{
			Code:   SanityCodeMissingServingSize,
			Detail: "Serving weight is missing or non-positive; macro scaling may be unreliable.",
		})
	}

	if p.SugarG > p.CarbsG+0.1 {
		issues = append(issues, OFFSanityIssue{
			Code:   SanityCodeSugarsExceedCarbs,
			Detail: fmt.Sprintf("Sugars (%.1fg) exceed total carbohydrates (%.1fg).", p.SugarG, p.CarbsG),
		})
	}

	if p.FiberG > p.CarbsG+0.1 {
		issues = append(issues, OFFSanityIssue{
			Code:   SanityCodeFiberExceedsCarbs,
			Detail: fmt.Sprintf("Fiber (%.1fg) exceeds total carbohydrates (%.1fg).", p.FiberG, p.CarbsG),
		})
	}

	if p.SaturatedFatG != nil && *p.SaturatedFatG > p.FatG+0.1 {
		issues = append(issues, OFFSanityIssue{
			Code:   SanityCodeSaturatedFatExceedsFat,
			Detail: fmt.Sprintf("Saturated fat (%.1fg) exceeds total fat (%.1fg).", *p.SaturatedFatG, p.FatG),
		})
	}

	if p.Kcal != nil && *p.Kcal > 50 && p.CarbsG <= 0 && p.ProteinG <= 0 && p.FatG <= 0 {
		issues = append(issues, OFFSanityIssue{
			Code:   SanityCodeSuspiciousZeroMacros,
			Detail: fmt.Sprintf("Reported energy (%.1f kcal) with zero carbs, protein, and fat.", *p.Kcal),
		})
	}

	if p.Kcal != nil {
		kcal := *p.Kcal
		atwater := p.CarbsG*4 + p.ProteinG*4 + p.FatG*9
		if kcal <= 0 && atwater >= 20 {
			issues = append(issues, OFFSanityIssue{
				Code:   SanityCodeAtwaterDrift,
				Detail: fmt.Sprintf("Reported energy is %.1f kcal but macros compute to %.1f kcal.", kcal, atwater),
			})
		} else if kcal >= lowCalorieFloor {
			drift := math.Abs(atwater-kcal) / kcal
			if math.IsNaN(drift) || math.IsInf(drift, 0) {
				drift = math.Inf(1)
			}
			if drift > atwaterDriftTolerance {
				issues = append(issues, OFFSanityIssue{
					Code: SanityCodeAtwaterDrift,
					Detail: fmt.Sprintf(
						"Reported energy (%.1f kcal) drifts more than 20%% from Atwater-computed energy (%.1f kcal).",
						kcal, atwater,
					),
				})
			}
		}
	}

	return issues
}

// OFFSanityIssueCodes extracts just the stable issue codes, in order, for
// logging or compact JSON summaries.
func OFFSanityIssueCodes(issues []OFFSanityIssue) []string {
	if len(issues) == 0 {
		return nil
	}
	codes := make([]string, 0, len(issues))
	for _, issue := range issues {
		codes = append(codes, issue.Code)
	}
	return codes
}