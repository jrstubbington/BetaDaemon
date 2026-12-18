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

// pureSugarTerms identify pure fast-acting sugar, syrup, and candy products
// where rapid absorption is physiologically appropriate. Bare "sugar" is
// deliberately avoided so "sugar-free" items are not misclassified as rapid.
var pureSugarTerms = []string{
	"sucrose", "fructose", "dextrose", "corn syrup", "high fructose", "agave",
	"molasses", "jam", "jelly", "preserves", "glucose tab", "glucose tablet",
	"glucose gel", "maltodextrin", "fruit snacks", "gummy", "gummies",
	"skittles", "jelly bean", "marshmallow", "marshmallows", "candy", "honey",
	"maple syrup",
}

// fastStarchTerms identify refined or baked starches whose glycemic index must
// be capped at fast (GI 75): starches digest quickly but are not pure sugars,
// so they must never be classified as rapid.
var fastStarchTerms = []string{
	"white rice", "jasmine rice", "instant rice", "rice cake", "white bread",
	"bread", "stuffing", "cracker", "potato", "pastry", "pastries", "croissant",
	"donut", "doughnut", "muffin", "cake", "cookie", "biscuit", "cereal",
	"pasta", "noodle", "tortilla", "pita", "naan", "roll", "bun", "waffle",
	"pancake", "pretzel", "bagel", "cornflakes", "cheerios", "fries",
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

// CapStarchGI caps a "rapid" tier down to "fast" (GI 75) when the food name
// matches a refined/baked starch term. Rapid is reserved strictly for liquids,
// pure sugars, glucose tabs, juice, and candy; starches are capped at fast.
// Non-rapid tiers and non-starch names are returned unchanged.
func CapStarchGI(tier string, gi int, name string) (string, int) {
	if NormalizeGITier(tier) != TierRapid {
		return tier, gi
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, term := range fastStarchTerms {
		if strings.Contains(lower, term) {
			if gi > GIFast || gi <= 0 {
				gi = GIFast
			}
			return TierFast, gi
		}
	}
	return tier, gi
}

// ClampGIForFood applies CapStarchGI first (refined/baked starches must cap
// at fast) and then ClampGIForMacros. It returns the final tier, GI, and
// whether anything changed. It is used for deterministic scan/classification
// paths; explicit user-provided GI in Store.AddFood/UpdateFood stays an
// override and must not pass through this function.
func ClampGIForFood(tier string, gi int, name string, carbsG, sugarG, fiberG, fatG, proteinG float64) (string, int, bool) {
	origTier, origGI := NormalizeGITier(tier), gi
	if origTier == "" {
		origTier = TierFromGI(gi)
	}
	if origTier != "" && origGI <= 0 {
		origGI = CanonicalGI(origTier)
	}

	tier, gi = CapStarchGI(tier, gi, name)

	// Liquid rescues and pure-sugar items legitimately keep rapid; infer the
	// rescue flag from name+macros so macro clamping does not fight them.
	isLiquidRescue := IsLikelyLiquidRescue(name, "", carbsG, sugarG, fatG, fiberG)

	clampedTier, clampedGI, wasClamped, _ := ClampGIForMacros(
		tier, gi, carbsG, sugarG, fatG, proteinG, fiberG, isLiquidRescue,
	)

	changed := wasClamped || clampedTier != origTier || clampedGI != origGI
	if clampedTier == "" {
		clampedTier = tier
	}
	return clampedTier, clampedGI, changed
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

func containsAnyTerm(text string, terms []string) bool {
	for _, term := range terms {
		if strings.Contains(text, term) {
			return true
		}
	}
	return false
}

// InferGIFromMacrosAndName provides a deterministic offline heuristic to classify
// glycemic tier and rationale when a local LLM is offline or unreachable.
func InferGIFromMacrosAndName(name, brand, ingredientsText string, carbsG, sugarG, fatG, proteinG, fiberG float64) (tier string, gi int, isLiquidRescue bool, rationale string) {
	lowerName := strings.ToLower(strings.TrimSpace(name))
	combined := strings.ToLower(strings.TrimSpace(name + " " + brand + " " + ingredientsText))
	sugarRatio := 0.0
	fiberRatio := 0.0
	if carbsG > 0 {
		sugarRatio = sugarG / carbsG
		fiberRatio = fiberG / carbsG
	}

	if IsLikelyLiquidRescue(name, "", carbsG, sugarG, fatG, fiberG) {
		return TierRapid, GIRapid, true, "Liquid high-sugar rescue beverage with minimal fat/fiber."
	}

	if fatG < 3.0 && fiberG < 2.0 && containsAnyTerm(combined, pureSugarTerms) {
		return TierRapid, GIRapid, false, "Pure fast-acting sugar item with minimal fat and fiber."
	}

	liquidFruitTerms := []string{"juice", "smoothie", "puree", "concentrate", "nectar", "punch", "drink", "beverage"}
	if carbsG >= 10.0 && fatG < 3.0 && proteinG < 8.0 && sugarRatio >= 0.65 && fiberRatio < 0.15 && containsAnyTerm(combined, liquidFruitTerms) {
		if fiberG < 2.0 {
			return TierRapid, GIRapid, false, "High-sugar liquid fruit beverage with minimal fat and fiber."
		}
		return TierFast, GIFast, false, fmt.Sprintf("High-sugar fruit smoothie or pulped juice (%.0f%% sugar, %.0f%% fiber) with fast absorption.", sugarRatio*100, fiberRatio*100)
	}

	if carbsG <= 5.0 {
		if fatG+proteinG >= 10.0 || sugarG < 3.5 {
			return TierVerySlow, GIVerySlow, false, fmt.Sprintf("Minimal carbohydrates (%.1fg) with slow-digesting macro profile.", carbsG)
		}
		return TierSlow, GISlow, false, fmt.Sprintf("Low carbohydrate load (%.1fg).", carbsG)
	}

	if carbsG > 0 && (fiberRatio >= 0.25 || (fiberG >= 8.0 && sugarRatio < 0.45)) {
		if fiberRatio >= 0.40 && sugarRatio < 0.20 {
			return TierVerySlow, GIVerySlow, false, fmt.Sprintf("Very high fiber ratio (%.1fg fiber / %.1fg carbs) strongly slows absorption.", fiberG, carbsG)
		}
		return TierSlow, GISlow, false, fmt.Sprintf("High fiber content (%.1fg) slows carbohydrate absorption.", fiberG)
	}

	if fatG >= 8.0 || (carbsG > 0 && fatG/carbsG >= 0.20) {
		if fatG >= 15.0 && (fiberG >= 8.0 || (carbsG > 0 && fiberRatio >= 0.15)) {
			return TierSlow, GISlow, false, fmt.Sprintf("Substantial fat (%.1fg) and fiber (%.1fg) slow gastric emptying.", fatG, fiberG)
		}
		return TierMedium, GIMedium, false, fmt.Sprintf("Mixed meal fat load (%.1fg) moderates glycemic absorption.", fatG)
	}

	// Refined starches and extruded grains digest fast even if flavored like fruit
	// (e.g. "Crunch Berries") or containing trace dairy/juice ingredients.
	if containsAnyTerm(lowerName, fastStarchTerms) {
		return TierFast, GIFast, false, "Low-fat refined starch with fast glucose absorption."
	}

	refinedGrainIngredientTerms := []string{
		"corn flour", "cornmeal", "enriched wheat flour", "enriched bleached flour",
		"enriched flour", "white flour", "rice flour", "potato starch", "tapioca starch",
		"puffed rice", "puffed corn",
	}
	if carbsG > 0 && fiberRatio < 0.12 && containsAnyTerm(combined, refinedGrainIngredientTerms) {
		return TierFast, GIFast, false, "Low-fat refined grain or extruded starch product with fast glucose absorption."
	}

	// Refined starches (instant rice, rice cakes, etc.) are deliberately NOT
	// rapid: they are starches and must stay capped at fast via fastStarchTerms.
	rapidSugarTerms := []string{"glucose", "maltodextrin"}
	if containsAnyTerm(combined, rapidSugarTerms) {
		return TierRapid, GIRapid, false, "Rapidly absorbing simple carbohydrate source with minimal fat/fiber."
	}

	legumeTerms := []string{"lentil", "black bean", "chickpea", "kidney bean", "pinto bean", "edamame", "hummus"}
	if containsAnyTerm(lowerName, legumeTerms) {
		return TierSlow, GISlow, false, "Legume profile with slower glycemic release."
	}

	dairyTerms := []string{"milk", "yogurt", "kefir", "cottage cheese"}
	if containsAnyTerm(lowerName, dairyTerms) && !(carbsG >= 20.0 && proteinG < 6.0 && sugarRatio >= 0.45) {
		return TierSlow, GISlow, false, "Dairy profile with slower glycemic release."
	}

	wholeProduceTerms := []string{
		"apple", "pear", "orange", "berry", "berries", "strawberry", "blueberry",
		"raspberry", "blackberry", "peach", "plum", "cherry", "cherries", "carrot",
	}
	processedProduceFormTerms := []string{
		"crunch", "pops", "flakes", "puffs", "loops", "bites", "bar", "tart", "crisp",
		"chips", "cobbler", "danish", "strudel", "pie", "smoothie", "juice", "punch",
		"sorbet", "syrup", "sauce",
	}
	looksLikeRefinedLowFiber := (carbsG >= 15.0 && fiberG > 0 && fiberRatio < 0.10) || (carbsG >= 20.0 && fiberG == 0 && sugarRatio >= 0.40)
	if containsAnyTerm(lowerName, wholeProduceTerms) && !containsAnyTerm(lowerName, processedProduceFormTerms) && !looksLikeRefinedLowFiber {
		return TierSlow, GISlow, false, "Whole fruit or vegetable profile with intact fiber and slower glycemic release."
	}

	if carbsG > 0 {
		lowFiber := fiberG < 2.0 || fiberRatio < 0.08
		if sugarRatio >= 0.60 && lowFiber && fatG < 3.0 && proteinG < 5.0 {
			// Pure sugars, candy, juice, and liquid rescues are already caught by
			// the earlier liquid/pure-sugar rules; remaining sugar-dominated foods
			// cap at fast instead of rapid.
			return TierFast, GIFast, false, fmt.Sprintf("Sugar-dominated carbohydrate profile (%.0f%% sugar) with minimal fat/fiber/protein capped at fast.", sugarRatio*100)
		}
		if sugarRatio >= 0.35 && lowFiber && fatG < 5.0 {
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
