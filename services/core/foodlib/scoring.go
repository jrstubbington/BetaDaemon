package foodlib

import (
	"math"
	"strconv"
	"strings"
)

// Physical form values for the foods.physical_form column.
const (
	PhysicalFormSolid     = "solid"
	PhysicalFormSemiSolid = "semi_solid"
	PhysicalFormLiquid    = "liquid"
)

// Provenance values for the foods.nutriscore_source column.
const (
	NutriScoreSourceOff      = "off"      // official Open Food Facts grade
	NutriScoreSourceComputed = "computed" // deterministic local fallback
	NutriScoreSourceManual   = "manual"   // user-entered / user-edited grade
)

// Provenance values for the foods.nova_source column.
const (
	NovaSourceOff                 = "off"                  // official Open Food Facts group
	NovaSourceComputedIngredients = "computed_ingredients" // deterministic local fallback from the ingredients list
	NovaSourceManual              = "manual"               // user-entered / user-edited group
)

// NormalizePhysicalForm validates a physical form value, returning "" for
// anything that is not one of the three canonical forms. Dash and space
// variants ("semi-solid", "semi solid") normalize to the canonical
// underscore form, mirroring NormalizeGITier.
func NormalizePhysicalForm(form string) string {
	norm := strings.ToLower(strings.TrimSpace(form))
	norm = strings.ReplaceAll(norm, "-", "_")
	norm = strings.ReplaceAll(norm, " ", "_")
	switch norm {
	case PhysicalFormSolid:
		return PhysicalFormSolid
	case PhysicalFormSemiSolid:
		return PhysicalFormSemiSolid
	case PhysicalFormLiquid:
		return PhysicalFormLiquid
	default:
		return ""
	}
}

// NormalizeNutriscoreSource validates a Nutri-Score provenance value,
// returning "" for unrecognized inputs.
func NormalizeNutriscoreSource(src string) string {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case NutriScoreSourceOff:
		return NutriScoreSourceOff
	case NutriScoreSourceComputed:
		return NutriScoreSourceComputed
	case NutriScoreSourceManual:
		return NutriScoreSourceManual
	default:
		return ""
	}
}

// NormalizeNovaSource validates a NOVA provenance value, returning "" for
// unrecognized inputs.
func NormalizeNovaSource(src string) string {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case NovaSourceOff:
		return NovaSourceOff
	case NovaSourceComputedIngredients:
		return NovaSourceComputedIngredients
	case NovaSourceManual:
		return NovaSourceManual
	default:
		return ""
	}
}

// ---------------------------------------------------------------------------
// Nutri-Score (updated 2025/2026 rules) — pure calculator
// ---------------------------------------------------------------------------
//
// This implements the updated Nutri-Score algorithm (the 2023 revision enforced
// across participating EU countries in 2025/2026) as a deterministic, pure
// function. It is used ONLY as a fallback with provenance 'computed'; official
// Open Food Facts grades ('off') and user-edited grades ('manual') always take
// precedence and are never overwritten.
//
// Documented assumptions:
//   - Inputs are per 100 g / 100 ml. Callers scale per-serving macros using
//     BuildNutriScoreInput, which requires a positive serving weight; a missing
//     or non-positive serving weight makes the score uncomputable ("").
//   - Sodium is expected in mg per 100 g/100 ml. Callers holding salt in grams
//     must convert: sodium_mg = salt_g * 400 (salt is sodium * 2.5).
//   - The 2023 saturated-fat refinement (scoring the SFA share of total fat in
//     addition to the absolute value) is approximated by the absolute SFA
//     thresholds below, because total fat is not part of the required input
//     contract and the ratio table is category-specific.
//   - FVL% (fruits/vegetables/legumes) is unknown in the Food Library and
//     defaults to 0 (per spec); the FVL table is still implemented so callers
//     with FVL data can use it.
//   - Threshold tables are encoded from the published updated Nutri-Score
//     tables; each point component counts how many thresholds the value
//     strictly exceeds.

// NutriScoreInput carries per-100g/100ml nutrient values for ComputeNutriScore.
type NutriScoreInput struct {
	EnergyKJPer100      float64 // energy, kJ per 100 g / 100 ml
	SugarsGPer100       float64 // sugars, g per 100 g / 100 ml
	SaturatedFatGPer100 float64 // saturated fat, g per 100 g / 100 ml
	SodiumMgPer100      float64 // sodium, mg per 100 g / 100 ml (salt_g * 400)
	FiberGPer100        float64 // dietary fiber, g per 100 g / 100 ml
	ProteinGPer100      float64 // protein, g per 100 g / 100 ml
	FVLPct              float64 // fruits/vegetables/legumes percentage [0,100]; unknown = 0
	IsBeverage          bool    // beverage category (physical_form == liquid)
	ServingWeightG      float64 // serving weight in g/ml; must be > 0 to score
}

// Negative-point thresholds (points = number of thresholds strictly exceeded).
// Energy (kJ/100g or kJ/100ml): general foods use 335 kJ steps; beverages use
// the much stricter drinker table starting at 0 kJ.
var (
	nutriScoreEnergyGeneral  = []float64{335, 670, 1005, 1340, 1675, 2010, 2345, 2680, 3015, 3350}
	nutriScoreEnergyBeverage = []float64{0, 30, 60, 90, 120, 150, 180, 210, 240, 270}

	nutriScoreSugarsGeneral  = []float64{4.5, 9, 13.5, 18, 22.5, 27, 31, 36, 40, 45}
	nutriScoreSugarsBeverage = []float64{0, 1.5, 3, 4.5, 6, 7.5, 9, 10.5, 12, 13.5}

	// Saturated fat (g/100g or g/100ml) — applied identically to both categories.
	nutriScoreSaturatedFat = []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}

	// Sodium (mg/100g or mg/100ml) — identical for both categories.
	nutriScoreSodium = []float64{90, 180, 270, 360, 450, 540, 630, 720, 810, 900}
)

// Positive-point thresholds (0-5 points each).
var (
	nutriScoreFiber = []float64{0.9, 1.9, 2.8, 3.7, 4.7}

	nutriScoreProteinGeneral  = []float64{1.6, 3.2, 4.8, 6.4, 8.0}
	nutriScoreProteinBeverage = []float64{1.5, 3.0, 4.5, 6.0, 7.5}
)

// ComputeNutriScore returns the lowercase Nutri-Score grade ("a"-"e") for the
// given per-100g/100ml inputs, or "" when the score is uncomputable (missing or
// non-positive serving weight). Pure and deterministic: no DB, no globals.
func ComputeNutriScore(input NutriScoreInput) string {
	// A serving weight is required to trust per-100g scaling upstream; without
	// it the caller cannot have produced valid per-100g values.
	if input.ServingWeightG <= 0 || math.IsNaN(input.ServingWeightG) || math.IsInf(input.ServingWeightG, 0) {
		return ""
	}

	fvl := clampNonNeg(input.FVLPct)
	if fvl > 100 {
		fvl = 100
	}

	energy := clampNonNeg(input.EnergyKJPer100)
	sugars := clampNonNeg(input.SugarsGPer100)
	satFat := clampNonNeg(input.SaturatedFatGPer100)
	sodium := clampNonNeg(input.SodiumMgPer100)
	fiber := clampNonNeg(input.FiberGPer100)
	protein := clampNonNeg(input.ProteinGPer100)

	energyTable := nutriScoreEnergyGeneral
	sugarsTable := nutriScoreSugarsGeneral
	proteinTable := nutriScoreProteinGeneral
	if input.IsBeverage {
		energyTable = nutriScoreEnergyBeverage
		sugarsTable = nutriScoreSugarsBeverage
		proteinTable = nutriScoreProteinBeverage
	}

	// Negative points (N): energy + sugars + saturated fat + sodium.
	nPoints := thresholdPoints(energyTable, energy) +
		thresholdPoints(sugarsTable, sugars) +
		thresholdPoints(nutriScoreSaturatedFat, satFat) +
		thresholdPoints(nutriScoreSodium, sodium)

	// Positive points (P): fruits/vegetables/legumes + fiber + protein.
	fvlPoints := 0
	switch {
	case fvl >= 80:
		fvlPoints = 5
	case fvl >= 60:
		fvlPoints = 2
	case fvl >= 40:
		fvlPoints = 1
	}

	proteinPoints := thresholdPoints(proteinTable, protein)
	// Standard protein cap: when the negative score is high (N >= 11), protein
	// points only count for foods that are predominantly fruits/vegetables/legumes.
	if nPoints >= 11 && fvlPoints < 5 {
		proteinPoints = 0
	}

	pPoints := fvlPoints + thresholdPoints(nutriScoreFiber, fiber) + proteinPoints

	score := nPoints - pPoints

	// Final grade boundaries. General foods keep the classic boundaries; the
	// updated beverage boundaries reserve A for water-like drinks (score <= 0).
	if input.IsBeverage {
		switch {
		case score <= 0:
			return "a"
		case score <= 2:
			return "b"
		case score <= 5:
			return "c"
		case score <= 9:
			return "d"
		default:
			return "e"
		}
	}
	switch {
	case score <= -1:
		return "a"
	case score <= 2:
		return "b"
	case score <= 10:
		return "c"
	case score <= 18:
		return "d"
	default:
		return "e"
	}
}

// thresholdPoints returns how many thresholds the value strictly exceeds
// (0..len(thresholds)), clamping negative/NaN values to 0 points.
func thresholdPoints(thresholds []float64, value float64) int {
	points := 0
	for _, t := range thresholds {
		if value > t {
			points++
		}
	}
	return points
}

func clampNonNeg(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return v
}

// BuildNutriScoreInput converts per-serving Food Library macros into the
// per-100g/100ml NutriScoreInput. It returns ok=false when the serving weight
// is missing or non-positive (macros cannot be scaled to the 100 g reference).
//
// Documented assumptions:
//   - Energy is derived with standard Atwater factors: 17 kJ/g carbohydrates,
//     17 kJ/g protein, 37 kJ/g fat (alcohol is not modeled).
//   - Sodium is expected in mg per serving; when unknown (nil) it defaults to
//     0 mg, which makes computed grades optimistic on the sodium axis.
//   - FVL% is unknown and defaults to 0.
func BuildNutriScoreInput(servingWeightG *float64, carbsG, fatG, proteinG, sugarG, fiberG float64, saturatedFatG, sodiumMg *float64, physicalForm string) (NutriScoreInput, bool) {
	if servingWeightG == nil || *servingWeightG <= 0 ||
		math.IsNaN(*servingWeightG) || math.IsInf(*servingWeightG, 0) {
		return NutriScoreInput{}, false
	}

	scale := 100.0 / *servingWeightG

	satFat := 0.0
	if saturatedFatG != nil && *saturatedFatG > 0 &&
		!math.IsNaN(*saturatedFatG) && !math.IsInf(*saturatedFatG, 0) {
		satFat = *saturatedFatG
	}

	sodium := 0.0
	if sodiumMg != nil && *sodiumMg > 0 &&
		!math.IsNaN(*sodiumMg) && !math.IsInf(*sodiumMg, 0) {
		sodium = *sodiumMg
	}

	energyPerServing := 17*clampNonNeg(carbsG) + 17*clampNonNeg(proteinG) + 37*clampNonNeg(fatG)

	return NutriScoreInput{
		EnergyKJPer100:      energyPerServing * scale,
		SugarsGPer100:       clampNonNeg(sugarG) * scale,
		SaturatedFatGPer100: satFat * scale,
		SodiumMgPer100:      sodium * scale,
		FiberGPer100:        clampNonNeg(fiberG) * scale,
		ProteinGPer100:      clampNonNeg(proteinG) * scale,
		FVLPct:              0,
		IsBeverage:          NormalizePhysicalForm(physicalForm) == PhysicalFormLiquid,
		ServingWeightG:      *servingWeightG,
	}, true
}

// ---------------------------------------------------------------------------
// NOVA (ingredients-based) — pure calculator
// ---------------------------------------------------------------------------
//
// Heuristic (documented): the NOVA group is derived purely from the ingredient
// list using keyword markers, checked in strict priority order:
//
//  1. NOVA 4 (ultra-processed) markers: high-fructose/corn/glucose syrups,
//     modified starches, isolated or hydrolyzed proteins, hydrogenated fats,
//     artificial flavors/sweeteners (aspartame, sucralose, saccharin,
//     acesulfame, neotame), emulsifiers (lecithins, mono- and diglycerides,
//     polysorbates), and maltodextrin.
//  2. NOVA 3 (processed) markers: nitrites/nitrates, preservatives, smoked,
//     cured, or pickled preparations.
//  3. NOVA 2 (processed culinary ingredients) markers: salt, sugar, oils,
//     butter, vinegar, lard, molasses, plain starches.
//  4. Otherwise NOVA 1 (unprocessed or minimally processed).
//
// This is a conservative keyword approximation of the NOVA taxonomy, not the
// full classification; it is only used as a fallback with provenance
// 'computed_ingredients' and never overwrites 'off' or 'manual' values.

var nova4Markers = []string{
	// Industrially processed sugars/syrups
	"high fructose corn syrup", "high-fructose corn syrup", "hfcs",
	"corn syrup", "glucose syrup", "fructose syrup",
	// Modified starches
	"modified starch", "modified corn starch", "modified food starch",
	// Isolated / hydrolyzed proteins
	"protein isolate", "isolated soy protein", "isolated whey protein",
	"hydrolyzed protein", "hydrolysed protein", "textured vegetable protein",
	// Hydrogenated fats
	"hydrogenated",
	// Artificial flavors / sweeteners
	"artificial flavor", "artificial flavour", "artificial sweetener",
	"aspartame", "sucralose", "saccharin", "acesulfame", "neotame",
	// Emulsifiers
	"emulsifier", "soy lecithin", "sunflower lecithin", "lecithin",
	"mono- and diglycerides", "monoglyceride", "diglyceride", "polysorbate",
	// Other classic ultra-processed markers
	"maltodextrin", "maltodextrine",
}

var nova3Markers = []string{
	"nitrite", "nitrate", "preservative", "smoked", "cured", "pickled",
}

var nova2Markers = []string{
	"salt", "sugar", "oil", "butter", "vinegar", "lard", "molasses", "starch",
}

// ComputeNOVAGroupFromIngredients returns a NOVA group (1-4) derived
// deterministically from the ingredient list, or nil when the ingredients
// string is empty/whitespace (the group is uncomputable without ingredients).
func ComputeNOVAGroupFromIngredients(ingredients string) *int {
	text := strings.ToLower(strings.TrimSpace(ingredients))
	if text == "" {
		return nil
	}

	group := 1
	switch {
	case containsAny(text, nova4Markers):
		group = 4
	case containsAny(text, nova3Markers):
		group = 3
	case containsAny(text, nova2Markers):
		group = 2
	}
	return &group
}

func containsAny(text string, markers []string) bool {
	for _, m := range markers {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Physical form classifier — pure heuristic
// ---------------------------------------------------------------------------
//
// Deterministic keyword heuristic over the item name (plus a beverage category
// override). The core idea is the English head noun: the last word of a food
// name usually names the food itself ("chocolate milk" is a milk = liquid,
// "milk chocolate" is a chocolate = solid). Multi-word phrase exceptions are
// checked first, then any-position marker tokens, then the head noun.
//
// Keyword lists (all lowercase, word-boundary matched unless noted):
//   - Beverage categories: beverage(s), drink(s), soup(s).
//   - Strong liquid phrases (substring): "hot chocolate", "red bull".
//   - Semi-solid phrases (substring): "ice cream", "sour cream", "cream
//     cheese", "whipped cream", "coconut cream", "apple sauce", "nut butter".
//   - Any-position semi-solid tokens: hummus, guacamole, salsa, mashed,
//     refried, applesauce.
//   - Liquid head nouns: water, soda, cola, juice, syrup, smoothie, milkshake,
//     buttermilk, milk, tea, coffee, oil, cream, soup, broth, stock, drink,
//     beverage, punch, nog, cider, wine, beer, ale, lager, seltzer, tonic,
//     lemonade, latte, espresso, cappuccino, macchiato, americano, mocha,
//     kombucha, kefir, vinegar, nectar, electrolyte, gatorade, powerade,
//     pedialyte.
//   - Semi-solid head nouns: yogurt, yoghurt, pudding, custard, butter, sauce,
//     gravy, dressing, mayo, mayonnaise, mustard, ketchup, honey, molasses,
//     jelly, jam, preserves, marmalade, compote, spread, dip, gel, paste,
//     stew, chili, curry, gelato, sorbet, sherbet, parfait, frosting, icing,
//     oatmeal, porridge, congee, grits, froyo.
//   - Anything else defaults to solid.

var physicalFormBeverageCategories = map[string]bool{
	"beverage": true, "beverages": true,
	"drink": true, "drinks": true,
	"soup": true, "soups": true,
}

var physicalFormStrongLiquidPhrases = []string{
	"hot chocolate", "red bull",
}

var physicalFormSemiSolidPhrases = []string{
	"ice cream", "sour cream", "cream cheese", "whipped cream", "coconut cream",
	"apple sauce", "nut butter",
}

var physicalFormAnyPositionSemiSolidTokens = map[string]bool{
	"hummus": true, "guacamole": true, "salsa": true,
	"mashed": true, "refried": true, "applesauce": true,
}

var physicalFormLiquidHeadTokens = map[string]bool{
	"water": true, "soda": true, "cola": true, "juice": true, "syrup": true,
	"smoothie": true, "milkshake": true, "buttermilk": true, "milk": true,
	"tea": true, "coffee": true, "oil": true, "cream": true, "soup": true,
	"broth": true, "stock": true, "drink": true, "beverage": true,
	"punch": true, "nog": true, "cider": true, "wine": true, "beer": true,
	"ale": true, "lager": true, "seltzer": true, "tonic": true,
	"lemonade": true, "latte": true, "espresso": true, "cappuccino": true,
	"macchiato": true, "americano": true, "mocha": true, "kombucha": true,
	"kefir": true, "vinegar": true, "nectar": true, "electrolyte": true,
	"gatorade": true, "powerade": true, "pedialyte": true,
}

var physicalFormSemiSolidHeadTokens = map[string]bool{
	"yogurt": true, "yoghurt": true, "pudding": true, "custard": true,
	"butter": true, "sauce": true, "gravy": true, "dressing": true,
	"mayo": true, "mayonnaise": true, "mustard": true, "ketchup": true,
	"honey": true, "molasses": true, "jelly": true, "jam": true,
	"preserves": true, "marmalade": true, "compote": true, "spread": true,
	"dip": true, "gel": true, "paste": true, "stew": true, "chili": true,
	"curry": true, "gelato": true, "sorbet": true, "sherbet": true,
	"parfait": true, "frosting": true, "icing": true, "oatmeal": true,
	"porridge": true, "congee": true, "grits": true, "froyo": true,
}

// ClassifyPhysicalForm deterministically classifies a food item as "liquid",
// "semi_solid", or "solid" from its name and category. Empty names default to
// solid.
func ClassifyPhysicalForm(name, category string) string {
	// 1. Explicit beverage-ish categories win immediately.
	if physicalFormBeverageCategories[strings.ToLower(strings.TrimSpace(category))] {
		return PhysicalFormLiquid
	}

	lowerName := strings.ToLower(strings.TrimSpace(name))
	if lowerName == "" {
		return PhysicalFormSolid
	}

	// 2. Multi-word phrase exceptions (substring match on the full name).
	if containsAny(lowerName, physicalFormStrongLiquidPhrases) {
		return PhysicalFormLiquid
	}
	if containsAny(lowerName, physicalFormSemiSolidPhrases) {
		return PhysicalFormSemiSolid
	}

	// 3. Any-position semi-solid marker tokens.
	tokens := tokenizeFoodName(lowerName)
	for _, tok := range tokens {
		if physicalFormAnyPositionSemiSolidTokens[tok] || physicalFormAnyPositionSemiSolidTokens[singularizeToken(tok)] {
			return PhysicalFormSemiSolid
		}
	}

	// 4. Head noun (last content word) decides liquid vs semi-solid vs solid.
	if len(tokens) > 0 {
		head := tokens[len(tokens)-1]
		if physicalFormLiquidHeadTokens[head] || physicalFormLiquidHeadTokens[singularizeToken(head)] {
			return PhysicalFormLiquid
		}
		if physicalFormSemiSolidHeadTokens[head] || physicalFormSemiSolidHeadTokens[singularizeToken(head)] {
			return PhysicalFormSemiSolid
		}
	}

	// 5. Default.
	return PhysicalFormSolid
}

// tokenizeFoodName splits a lowercased name into alphanumeric word tokens.
func tokenizeFoodName(lowerName string) []string {
	return strings.FieldsFunc(lowerName, func(r rune) bool {
		return !('a' <= r && r <= 'z') && !('0' <= r && r <= '9')
	})
}

// singularizeToken strips a trailing "s" from tokens longer than 3 characters
// so plural heads ("soups", "sauces", "cookies") still match keyword sets.
func singularizeToken(tok string) string {
	if len(tok) > 3 && strings.HasSuffix(tok, "s") {
		return tok[:len(tok)-1]
	}
	return tok
}

// ---------------------------------------------------------------------------
// Provenance-aware fallback resolution (pure helpers)
// ---------------------------------------------------------------------------

// isMissingNutriScore reports whether a Nutri-Score grade must be treated as
// MISSING: NULL/empty, whitespace, or the "unknown" placeholder submitted by
// legacy API clients and the UI edit form (case-insensitive, trimmed). A
// missing grade is always a candidate for the computed fallback — even when
// the row carries 'off'/'manual' provenance or the food is a Manual Entry.
func isMissingNutriScore(grade string) bool {
	norm := strings.ToLower(strings.TrimSpace(grade))
	return norm == "" || norm == "unknown"
}

// isMissingNovaGroup reports whether a NOVA group must be treated as MISSING:
// NULL or any value <= 0 (the UI edit form submits 0 for "Unknown").
func isMissingNovaGroup(group *int) bool {
	return group == nil || *group <= 0
}

// applyNutriScoreFallback applies the computed Nutri-Score fallback under the
// provenance rules:
//   - a VALID, non-empty grade owned by OFF ('off') or the user ('manual') is
//     never touched;
//   - any other valid grade (including legacy rows with no recorded source)
//     is kept as-is;
//   - a missing grade (empty/"unknown"/blank) is filled by compute() even
//     when it carries 'off'/'manual' provenance — a blank score is missing,
//     not protected.
func applyNutriScoreFallback(grade, source string, compute func() string) (string, string) {
	if !isMissingNutriScore(grade) {
		return grade, source
	}
	if computed := compute(); computed != "" {
		return computed, NutriScoreSourceComputed
	}
	return grade, source
}

// applyNovaFallback is the NOVA analogue of applyNutriScoreFallback: a valid
// group (1-4) is never overwritten; a missing group (NULL or <= 0) is filled
// by compute() even when it carries 'off'/'manual' provenance.
func applyNovaFallback(group *int, source string, compute func() *int) (*int, string) {
	if !isMissingNovaGroup(group) {
		return group, source
	}
	if computed := compute(); computed != nil {
		return computed, NovaSourceComputedIngredients
	}
	return group, source
}

// resolveNutriScoreWithFallback resolves the effective Nutri-Score grade and
// provenance for the create path: a provided grade keeps its explicit source,
// or infers 'off' (Open Food Facts scan save) vs 'manual' (everything else);
// a missing grade is filled by the deterministic computed fallback.
func resolveNutriScoreWithFallback(providedGrade, providedSource, foodSource string, compute func() string) (string, string) {
	grade := NormalizeNutriscoreGrade(providedGrade)
	source := NormalizeNutriscoreSource(providedSource)
	if grade != "" && source == "" {
		if foodSource == "openfoodfacts" {
			source = NutriScoreSourceOff
		} else {
			source = NutriScoreSourceManual
		}
	}
	if grade != "" && source == NutriScoreSourceComputed {
		if refreshed := compute(); refreshed != "" {
			grade = refreshed
		}
	}
	return applyNutriScoreFallback(grade, source, compute)
}

// resolveNovaWithFallback is the NOVA analogue of resolveNutriScoreWithFallback.
func resolveNovaWithFallback(providedGroup *int, providedSource, foodSource string, compute func() *int) (*int, string) {
	source := NormalizeNovaSource(providedSource)
	group := providedGroup
	if group != nil {
		group = NormalizeNovaGroup(*group)
	}
	if group != nil && source == "" {
		if foodSource == "openfoodfacts" {
			source = NovaSourceOff
		} else {
			source = NovaSourceManual
		}
	}
	return applyNovaFallback(group, source, compute)
}

func stringValue(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func intPtrEqual(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func intPtrString(v *int) string {
	if v == nil {
		return ""
	}
	return strconv.Itoa(*v)
}
