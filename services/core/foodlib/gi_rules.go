package foodlib

import (
	"fmt"
	"math"
	"strings"
)

// Canonical glycemic tiers matching BetaDaemon's physiological GI model.
const (
	TierVerySlow = "very_slow"
	TierSlow     = "slow"
	TierMedium   = "medium"
	TierFast     = "fast"
	TierRapid    = "rapid"
)

// Canonical numeric GI values corresponding to each glycemic tier.
const (
	GIVerySlow = 22
	GISlow     = 37
	GIMedium   = 55
	GIFast     = 75
	GIRapid    = 90
)

// NormalizeGITier normalizes a tier string into one of the 5 canonical tiers,
// or returns "" if empty or unrecognized.
func NormalizeGITier(tier string) string {
	norm := strings.ToLower(strings.TrimSpace(tier))
	norm = strings.ReplaceAll(norm, "-", "_")
	norm = strings.ReplaceAll(norm, " ", "_")
	switch norm {
	case TierVerySlow, TierSlow, TierMedium, TierFast, TierRapid:
		return norm
	default:
		return ""
	}
}

// CanonicalGI returns the canonical numeric glycemic index for a tier,
// or 0 for empty/unknown tiers.
func CanonicalGI(tier string) int {
	switch NormalizeGITier(tier) {
	case TierRapid:
		return GIRapid
	case TierFast:
		return GIFast
	case TierMedium:
		return GIMedium
	case TierSlow:
		return GISlow
	case TierVerySlow:
		return GIVerySlow
	default:
		return 0
	}
}

// TierFromGI maps a numeric glycemic index to the matching canonical tier,
// or returns "" when gi <= 0.
func TierFromGI(gi int) string {
	switch {
	case gi <= 0:
		return ""
	case gi >= 85:
		return TierRapid
	case gi >= 65:
		return TierFast
	case gi >= 45:
		return TierMedium
	case gi >= 30:
		return TierSlow
	default:
		return TierVerySlow
	}
}

// AppendRationale appends addition to existing if non-empty and not already present.
func AppendRationale(existing, addition string) string {
	existing = strings.TrimSpace(existing)
	addition = strings.TrimSpace(addition)
	if addition == "" {
		return existing
	}
	if existing == "" {
		return addition
	}
	if strings.Contains(existing, addition) {
		return existing
	}
	return existing + " " + addition
}

var liquidRescueTerms = []string{
	"gatorade",
	"powerade",
	"pedialyte",
	"red bull",
	"energy drink",
	"sports drink",
	"juice",
	"soda",
	"cola",
	"sprite",
	"fanta",
	"lemonade",
	"glucose gel",
	"glucose liquid",
	"fruit punch",
	"sweet tea",
}

// IsLikelyLiquidRescue returns true when a food item looks like a low-fat,
// low-fiber, high-sugar liquid or rescue beverage where rapid gastric emptying
// should not be capped down.
func IsLikelyLiquidRescue(name, category string, carbsG, sugarG, fatG, fiberG float64) bool {
	if fatG >= 3.0 || fiberG >= 2.0 || sugarG < 10.0 {
		return false
	}
	cat := strings.ToLower(strings.TrimSpace(category))
	if cat == "rescue/fast sugar" || cat == "beverages" {
		return true
	}
	lowerName := strings.ToLower(name)
	for _, term := range liquidRescueTerms {
		if strings.Contains(lowerName, term) {
			return true
		}
	}
	return false
}

// ClampGIForMacros prevents GIToGastricBoost from fighting the physiological fat/protein
// brake modeled in gut.go on mixed, fatty, or very-low-carb foods.
func ClampGIForMacros(tier string, gi int, carbsG, sugarG, fatG, proteinG, fiberG float64, isLiquidRescue bool) (clampedTier string, clampedGI int, wasClamped bool, rationale string) {
	normTier := NormalizeGITier(tier)
	if normTier == "" && gi > 0 {
		normTier = TierFromGI(gi)
	}
	if normTier != "" && gi <= 0 {
		gi = CanonicalGI(normTier)
	}
	if normTier == "" && gi <= 0 {
		return "", 0, false, ""
	}

	origTier := normTier

	if !isLiquidRescue && carbsG <= 5.0 && (fatG+proteinG) >= 10.0 {
		if normTier == TierRapid || normTier == TierFast || normTier == TierMedium {
			if carbsG <= 2.0 && (fatG+proteinG) >= 15.0 {
				return TierVerySlow, GIVerySlow, true, fmt.Sprintf(
					"Capped from %s to very_slow: minimal carbs (%.1fg) with high fat+protein load (%.1fg).",
					origTier, carbsG, fatG+proteinG,
				)
			}
			return TierSlow, GISlow, true, fmt.Sprintf(
				"Capped from %s to slow: low carbs (%.1fg) with substantial fat+protein load (%.1fg).",
				origTier, carbsG, fatG+proteinG,
			)
		}
	}

	if !isLiquidRescue && (normTier == TierFast || normTier == TierRapid) {
		fatRatioTriggered := carbsG > 0 && (fatG/carbsG) >= 0.20
		if fatG >= 8.0 || fatRatioTriggered {
			if fatG >= 8.0 {
				return TierMedium, GIMedium, true, fmt.Sprintf(
					"Capped from %s to medium: high fat load (%.1fg) already slows gastric emptying.",
					origTier, fatG,
				)
			}
			pct := (fatG / carbsG) * 100.0
			return TierMedium, GIMedium, true, fmt.Sprintf(
				"Capped from %s to medium: high fat-to-carb ratio (%.0f%%, %.1fg fat / %.1fg carbs) already slows gastric emptying.",
				origTier, pct, fatG, carbsG,
			)
		}
	}

	return normTier, gi, false, ""
}

// InferGIFromMacrosAndName provides a deterministic offline heuristic to classify
// glycemic tier and rationale when a local LLM is offline or unreachable.
func InferGIFromMacrosAndName(name, brand, ingredientsText string, carbsG, sugarG, fatG, proteinG, fiberG float64) (tier string, gi int, isLiquidRescue bool, rationale string) {
	combined := strings.ToLower(strings.TrimSpace(name + " " + brand + " " + ingredientsText))

	if IsLikelyLiquidRescue(name, "", carbsG, sugarG, fatG, fiberG) {
		return TierRapid, GIRapid, true, "Liquid high-sugar rescue beverage with minimal fat/fiber."
	}

	pureSugarTerms := []string{
		"glucose tab", "fruit snacks", "gummy", "gummies", "skittles",
		"jelly bean", "candy", "dextrose", "marshmallows", "honey", "maple syrup",
	}
	if fatG < 3.0 && fiberG < 2.0 {
		for _, term := range pureSugarTerms {
			if strings.Contains(combined, term) {
				return TierRapid, GIRapid, false, "Pure fast-acting sugar item with minimal fat and fiber."
			}
		}
	}

	if carbsG <= 5.0 {
		if fatG+proteinG >= 10.0 || sugarG < 3.5 {
			return TierVerySlow, GIVerySlow, false, fmt.Sprintf("Minimal carbohydrates (%.1fg) with slow-digesting macro profile.", carbsG)
		}
		return TierSlow, GISlow, false, fmt.Sprintf("Low carbohydrate load (%.1fg).", carbsG)
	}

	if carbsG > 0 && (fiberG/carbsG >= 0.25 || fiberG >= 8.0) {
		if fiberG/carbsG >= 0.40 && sugarG/carbsG < 0.20 {
			return TierVerySlow, GIVerySlow, false, fmt.Sprintf("Very high fiber ratio (%.1fg fiber / %.1fg carbs) strongly slows absorption.", fiberG, carbsG)
		}
		return TierSlow, GISlow, false, fmt.Sprintf("High fiber content (%.1fg) slows carbohydrate absorption.", fiberG)
	}

	if fatG >= 8.0 || (carbsG > 0 && fatG/carbsG >= 0.20) {
		if fatG >= 15.0 && (fiberG >= 8.0 || (carbsG > 0 && fiberG/carbsG >= 0.15)) {
			return TierSlow, GISlow, false, fmt.Sprintf("Substantial fat (%.1fg) and fiber (%.1fg) slow gastric emptying.", fatG, fiberG)
		}
		return TierMedium, GIMedium, false, fmt.Sprintf("Mixed meal fat load (%.1fg) moderates glycemic absorption.", fatG)
	}

	slowTerms := []string{
		"lentil", "black bean", "chickpea", "kidney bean", "milk", "yogurt",
		"apple", "pear", "orange", "berry", "berries", "strawberry", "blueberry", "carrot",
	}
	for _, term := range slowTerms {
		if strings.Contains(combined, term) {
			return TierSlow, GISlow, false, "Whole fruit, dairy, or legume profile with slower glycemic release."
		}
	}

	rapidStarchTerms := []string{"instant rice", "rice cake", "glucose", "maltodextrin"}
	for _, term := range rapidStarchTerms {
		if strings.Contains(combined, term) {
			return TierRapid, GIRapid, false, "Rapidly gelatinized/simple carbohydrate source with minimal fat/fiber."
		}
	}

	fastStarchTerms := []string{
		"white rice", "jasmine rice", "white bread", "bagel", "pretzel", "cracker",
		"cornflakes", "cheerios", "potato", "fries", "bun", "waffle", "pancake",
	}
	for _, term := range fastStarchTerms {
		if strings.Contains(combined, term) {
			return TierFast, GIFast, false, "Low-fat refined starch with fast glucose absorption."
		}
	}

	if carbsG > 0 {
		sugarRatio := sugarG / carbsG
		if sugarRatio >= 0.60 && fiberG < 2.0 && fatG < 3.0 && proteinG < 5.0 {
			return TierRapid, GIRapid, false, fmt.Sprintf("Sugar-dominated carbohydrate profile (%.0f%% sugar) with minimal fat/fiber/protein.", sugarRatio*100)
		}
		if sugarRatio >= 0.35 && fiberG < 2.0 && fatG < 5.0 {
			return TierFast, GIFast, false, fmt.Sprintf("High sugar fraction (%.0f%% sugar) with low fat and fiber.", sugarRatio*100)
		}
	}

	return TierMedium, GIMedium, false, "Balanced carbohydrate profile defaulting to medium glycemic speed."
}

func round1(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return math.Round(v*10) / 10
}
