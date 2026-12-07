package foodlib

import (
	"math"
	"testing"
)

func intPtr(v int) *int { return &v }

func TestComputeNutriScore_GeneralVsBeverage(t *testing.T) {
	// Identical per-100ml macros must score differently by category: the
	// beverage tables are far stricter on energy and sugars.
	base := NutriScoreInput{
		EnergyKJPer100:      500,
		SugarsGPer100:       12,
		SaturatedFatGPer100: 1,
		SodiumMgPer100:      50,
		FiberGPer100:        1,
		ProteinGPer100:      2,
		FVLPct:              0,
		ServingWeightG:      250,
	}

	general := base
	if got := ComputeNutriScore(general); got != "b" {
		t.Fatalf("general category grade = %q, want %q", got, "b")
	}

	beverage := base
	beverage.IsBeverage = true
	if got := ComputeNutriScore(beverage); got != "e" {
		t.Fatalf("beverage category grade = %q, want %q", got, "e")
	}

	// The beverage grade must be strictly worse than the general grade here.
	if general.IsBeverage == beverage.IsBeverage {
		t.Fatalf("expected category flag to differ between the two inputs")
	}
}

func TestComputeNutriScore_RequiresServingWeight(t *testing.T) {
	input := NutriScoreInput{
		EnergyKJPer100:      500,
		SugarsGPer100:       12,
		SaturatedFatGPer100: 1,
		SodiumMgPer100:      50,
		FiberGPer100:        1,
		ProteinGPer100:      2,
		ServingWeightG:      250,
	}
	if got := ComputeNutriScore(input); got == "" {
		t.Fatalf("expected a grade with a valid serving weight")
	}

	for _, w := range []float64{0, -10, math.NaN(), math.Inf(1)} {
		input.ServingWeightG = w
		if got := ComputeNutriScore(input); got != "" {
			t.Fatalf("serving weight %v: grade = %q, want empty string", w, got)
		}
	}
}

func TestComputeNutriScore_GradeAnchors(t *testing.T) {
	// Vegetable-forward, low-energy, high-fiber profile with 100% FVL -> A.
	veg := NutriScoreInput{
		EnergyKJPer100:      140,
		SugarsGPer100:       2,
		SaturatedFatGPer100: 0.1,
		SodiumMgPer100:      20,
		FiberGPer100:        3,
		ProteinGPer100:      3,
		FVLPct:              100,
		ServingWeightG:      100,
	}
	if got := ComputeNutriScore(veg); got != "a" {
		t.Fatalf("vegetable profile grade = %q, want %q", got, "a")
	}

	// Energy-dense, high-sugar, high-SFA, salty snack -> E.
	bad := NutriScoreInput{
		EnergyKJPer100:      2000,
		SugarsGPer100:       30,
		SaturatedFatGPer100: 12,
		SodiumMgPer100:      700,
		FiberGPer100:        2,
		ProteinGPer100:      5,
		FVLPct:              0,
		ServingWeightG:      100,
	}
	if got := ComputeNutriScore(bad); got != "e" {
		t.Fatalf("indulgent snack grade = %q, want %q", got, "e")
	}

	// Unknown FVL% must default to 0: the same profile with FVL 100% scores
	// one grade better than with FVL 0% (5 positive FVL points).
	withFVL := NutriScoreInput{
		EnergyKJPer100:      500,
		SugarsGPer100:       12,
		SaturatedFatGPer100: 1,
		SodiumMgPer100:      50,
		FiberGPer100:        1,
		ProteinGPer100:      2,
		FVLPct:              100,
		ServingWeightG:      250,
	}
	if got := ComputeNutriScore(withFVL); got != "a" {
		t.Fatalf("FVL=100%% profile grade = %q, want %q", got, "a")
	}
	withoutFVL := withFVL
	withoutFVL.FVLPct = 0
	if got := ComputeNutriScore(withoutFVL); got != "b" {
		t.Fatalf("FVL=0%% (default) profile grade = %q, want %q", got, "b")
	}
}

func TestBuildNutriScoreInput_ScalesPerServingMacros(t *testing.T) {
	// Missing / non-positive serving weight -> not computable.
	if _, ok := BuildNutriScoreInput(nil, 30, 5, 5, 10, 4, nil, nil, PhysicalFormSolid); ok {
		t.Fatalf("nil serving weight should not be computable")
	}
	zero := 0.0
	if _, ok := BuildNutriScoreInput(&zero, 30, 5, 5, 10, 4, nil, nil, PhysicalFormSolid); ok {
		t.Fatalf("zero serving weight should not be computable")
	}

	// 50 g serving -> scale factor 2 to a 100 g basis.
	w := 50.0
	sat := 2.0
	sod := 300.0
	input, ok := BuildNutriScoreInput(&w, 30, 5, 5, 10, 4, &sat, &sod, PhysicalFormSolid)
	if !ok {
		t.Fatalf("expected computable input")
	}
	// Energy: 17*30 + 17*5 + 37*5 = 780 kJ per serving -> 1560 kJ per 100 g.
	if input.EnergyKJPer100 != 1560 {
		t.Fatalf("energy per 100g = %v, want 1560", input.EnergyKJPer100)
	}
	if input.SugarsGPer100 != 20 {
		t.Fatalf("sugars per 100g = %v, want 20", input.SugarsGPer100)
	}
	if input.SaturatedFatGPer100 != 4 {
		t.Fatalf("saturated fat per 100g = %v, want 4", input.SaturatedFatGPer100)
	}
	if input.FiberGPer100 != 8 {
		t.Fatalf("fiber per 100g = %v, want 8", input.FiberGPer100)
	}
	if input.ProteinGPer100 != 10 {
		t.Fatalf("protein per 100g = %v, want 10", input.ProteinGPer100)
	}
	if input.SodiumMgPer100 != 600 {
		t.Fatalf("sodium per 100g = %v, want 600", input.SodiumMgPer100)
	}
	if input.IsBeverage {
		t.Fatalf("solid physical form must not use the beverage category")
	}

	// Unknown sodium (nil) defaults to 0 mg.
	noSodium, ok := BuildNutriScoreInput(&w, 30, 5, 5, 10, 4, &sat, nil, PhysicalFormSolid)
	if !ok || noSodium.SodiumMgPer100 != 0 {
		t.Fatalf("nil sodium must default to 0 mg per 100g, got %+v", noSodium)
	}

	// Liquid physical form must select the beverage category.
	liquidInput, ok := BuildNutriScoreInput(&w, 30, 5, 5, 10, 4, &sat, &sod, PhysicalFormLiquid)
	if !ok || !liquidInput.IsBeverage {
		t.Fatalf("liquid physical form must map to the beverage category")
	}
}

func TestComputeNOVAGroup_Markers(t *testing.T) {
	cases := []struct {
		ingredients string
		want        *int
	}{
		{"", nil},
		{"   \t\n  ", nil},
		// NOVA 4 markers.
		{"maltodextrin, salt, chicken", intPtr(4)},
		{"water, high fructose corn syrup, natural flavor", intPtr(4)},
		{"whey protein isolate, cocoa", intPtr(4)},
		{"hydrogenated palm oil, sugar", intPtr(4)},
		{"soy lecithin, cocoa mass", intPtr(4)},
		{"mono- and diglycerides, wheat flour", intPtr(4)},
		{"polysorbate 80, milk", intPtr(4)},
		{"modified starch, beef, water", intPtr(4)},
		{"carbonated water, aspartame", intPtr(4)},
		{"emulsifier, whole grain oats", intPtr(4)},
		// NOVA 3 markers.
		{"smoked salmon, salt", intPtr(3)},
		{"pork, salt, sodium nitrite", intPtr(3)},
		{"cured ham", intPtr(3)},
		// NOVA 2 culinary ingredients.
		{"tomatoes, salt", intPtr(2)},
		{"peanuts, salt", intPtr(2)},
		{"wheat flour, sugar, butter", intPtr(2)},
		// NOVA 1 defaults.
		{"milk", intPtr(1)},
		{"apples, bananas, strawberries", intPtr(1)},
		{"wheat flour, water, yeast", intPtr(1)},
		{"rice", intPtr(1)},
	}

	for _, tc := range cases {
		got := ComputeNOVAGroupFromIngredients(tc.ingredients)
		if !intPtrEqual(got, tc.want) {
			t.Fatalf("ComputeNOVAGroupFromIngredients(%q) = %v, want %v", tc.ingredients, got, tc.want)
		}
	}
}

func TestClassifyPhysicalForm(t *testing.T) {
	cases := []struct {
		name     string
		category string
		want     string
	}{
		{"Orange Juice", "", PhysicalFormLiquid},
		{"Sparkling Water", "", PhysicalFormLiquid},
		{"Chicken Soup", "", PhysicalFormLiquid},
		{"Whole Milk", "", PhysicalFormLiquid},
		{"Chocolate Milk", "", PhysicalFormLiquid},
		{"Hot Chocolate", "", PhysicalFormLiquid},
		{"Iced Coffee", "", PhysicalFormLiquid},
		{"Green Tea", "", PhysicalFormLiquid},
		{"Maple Syrup", "", PhysicalFormLiquid},
		{"Cola", "", PhysicalFormLiquid},
		{"Energy Drink", "", PhysicalFormLiquid},
		{"Red Bull", "", PhysicalFormLiquid},
		{"Coconut Water", "", PhysicalFormLiquid},
		{"Apple Cider", "", PhysicalFormLiquid},
		{"Olive Oil", "", PhysicalFormLiquid},
		{"Heavy Cream", "", PhysicalFormLiquid},
		{"Anything", "Beverages", PhysicalFormLiquid},

		{"Greek Yogurt", "", PhysicalFormSemiSolid},
		{"Peanut Butter", "", PhysicalFormSemiSolid},
		{"Ice Cream", "", PhysicalFormSemiSolid},
		{"Sour Cream", "", PhysicalFormSemiSolid},
		{"Tomato Sauce", "", PhysicalFormSemiSolid},
		{"Mashed Potatoes", "", PhysicalFormSemiSolid},
		{"Hummus", "", PhysicalFormSemiSolid},
		{"Honey", "", PhysicalFormSemiSolid},
		{"Glucose Gel", "", PhysicalFormSemiSolid},
		{"Beef Stew", "", PhysicalFormSemiSolid},

		{"Milk Chocolate", "", PhysicalFormSolid},
		{"Coffee Cake", "", PhysicalFormSolid},
		{"Chocolate Chip Cookie", "", PhysicalFormSolid},
		{"Grilled Chicken Breast", "", PhysicalFormSolid},
		{"Soup Crackers", "", PhysicalFormSolid},
		{"Water Crackers", "", PhysicalFormSolid},
		{"Buttermilk Pancakes", "", PhysicalFormSolid},
		{"Plain Oats", "", PhysicalFormSolid},
		{"Banana", "", PhysicalFormSolid},
		{"", "", PhysicalFormSolid},
	}

	for _, tc := range cases {
		if got := ClassifyPhysicalForm(tc.name, tc.category); got != tc.want {
			t.Fatalf("ClassifyPhysicalForm(%q, %q) = %q, want %q", tc.name, tc.category, got, tc.want)
		}
	}
}

func TestNormalizeScoringFields(t *testing.T) {
	if got := NormalizePhysicalForm("LIQUID"); got != PhysicalFormLiquid {
		t.Fatalf("NormalizePhysicalForm(LIQUID) = %q", got)
	}
	if got := NormalizePhysicalForm("semi-solid"); got != PhysicalFormSemiSolid {
		t.Fatalf("NormalizePhysicalForm(semi-solid) = %q", got)
	}
	if got := NormalizePhysicalForm("gas"); got != "" {
		t.Fatalf("NormalizePhysicalForm(gas) = %q, want empty", got)
	}
	if got := NormalizeNutriscoreSource("OFF"); got != NutriScoreSourceOff {
		t.Fatalf("NormalizeNutriscoreSource(OFF) = %q", got)
	}
	if got := NormalizeNutriscoreSource("bogus"); got != "" {
		t.Fatalf("NormalizeNutriscoreSource(bogus) = %q, want empty", got)
	}
	if got := NormalizeNovaSource("Computed_Ingredients"); got != NovaSourceComputedIngredients {
		t.Fatalf("NormalizeNovaSource(Computed_Ingredients) = %q", got)
	}
	if got := NormalizeNovaSource("bogus"); got != "" {
		t.Fatalf("NormalizeNovaSource(bogus) = %q, want empty", got)
	}
}

func TestMissingScoreDetectionHelpers(t *testing.T) {
	// Nutri-Score: NULL/empty, whitespace, and "unknown" (any casing) are
	// missing — these are exactly the values the UI/API submit for unscored
	// foods and must never be treated as "already present".
	for _, grade := range []string{"", "   ", "unknown", "Unknown", "UNKNOWN", " unknown "} {
		if !isMissingNutriScore(grade) {
			t.Fatalf("isMissingNutriScore(%q) = false, want true", grade)
		}
	}
	for _, grade := range []string{"a", "b", "c", "d", "e", "A", " C "} {
		if isMissingNutriScore(grade) {
			t.Fatalf("isMissingNutriScore(%q) = true, want false", grade)
		}
	}

	// NOVA: NULL and <= 0 (the UI submits 0 for "Unknown") are missing.
	if !isMissingNovaGroup(nil) {
		t.Fatalf("isMissingNovaGroup(nil) = false, want true")
	}
	for _, g := range []int{0, -1, -4} {
		if !isMissingNovaGroup(&g) {
			t.Fatalf("isMissingNovaGroup(%d) = false, want true", g)
		}
	}
	for _, g := range []int{1, 2, 3, 4} {
		if isMissingNovaGroup(&g) {
			t.Fatalf("isMissingNovaGroup(%d) = true, want false", g)
		}
	}
}

func TestApplyFallbacks_RespectProvenance(t *testing.T) {
	// Valid grades owned by OFF or the user are never overwritten.
	for _, src := range []string{NutriScoreSourceOff, NutriScoreSourceManual} {
		grade, gradeSrc := applyNutriScoreFallback("c", src, func() string { return "a" })
		if grade != "c" || gradeSrc != src {
			t.Fatalf("applyNutriScoreFallback(c, %q) = (%q, %q); want untouched", src, grade, gradeSrc)
		}
	}
	// Existing grades (legacy rows with no source) are never overwritten.
	grade, gradeSrc := applyNutriScoreFallback("c", "", func() string { return "a" })
	if grade != "c" || gradeSrc != "" {
		t.Fatalf("applyNutriScoreFallback(c, empty) = (%q, %q); want untouched", grade, gradeSrc)
	}
	// Missing grades get the computed fallback regardless of provenance —
	// including the blank 'manual'-provenanced grades that used to make the
	// backfill report "No missing scores found" for Manual Entry foods.
	for _, src := range []string{"", NutriScoreSourceOff, NutriScoreSourceManual} {
		grade, gradeSrc = applyNutriScoreFallback("", src, func() string { return "d" })
		if grade != "d" || gradeSrc != NutriScoreSourceComputed {
			t.Fatalf("applyNutriScoreFallback(empty, %q) = (%q, %q); want (d, computed)", src, grade, gradeSrc)
		}
	}
	// "Unknown" submissions from the API/UI are missing too.
	grade, gradeSrc = applyNutriScoreFallback(" Unknown ", NutriScoreSourceManual, func() string { return "d" })
	if grade != "d" || gradeSrc != NutriScoreSourceComputed {
		t.Fatalf("applyNutriScoreFallback(Unknown, manual) = (%q, %q); want (d, computed)", grade, gradeSrc)
	}
	// Uncomputable fallback leaves the row alone (provenance preserved).
	grade, gradeSrc = applyNutriScoreFallback("", NutriScoreSourceManual, func() string { return "" })
	if grade != "" || gradeSrc != NutriScoreSourceManual {
		t.Fatalf("applyNutriScoreFallback with uncomputable input should preserve (%q, manual), got (%q, %q)", grade, gradeSrc, gradeSrc)
	}

	// NOVA mirror: valid groups are kept, missing groups are computed.
	for _, src := range []string{NovaSourceOff, NovaSourceManual} {
		group, novaSrc := applyNovaFallback(intPtr(2), src, func() *int { return intPtr(4) })
		if group == nil || *group != 2 || novaSrc != src {
			t.Fatalf("applyNovaFallback(2, %q) must be untouched, got (%v, %q)", src, group, novaSrc)
		}
	}
	group, novaSrc := applyNovaFallback(nil, "", func() *int { return intPtr(3) })
	if group == nil || *group != 3 || novaSrc != NovaSourceComputedIngredients {
		t.Fatalf("applyNovaFallback(nil, empty) = (%v, %q); want (3, computed_ingredients)", group, novaSrc)
	}
	// Blank/zero groups with 'off'/'manual' provenance are missing and scored.
	zero := 0
	for _, src := range []string{"", NovaSourceOff, NovaSourceManual} {
		group, novaSrc = applyNovaFallback(&zero, src, func() *int { return intPtr(3) })
		if group == nil || *group != 3 || novaSrc != NovaSourceComputedIngredients {
			t.Fatalf("applyNovaFallback(0, %q) = (%v, %q); want (3, computed_ingredients)", src, group, novaSrc)
		}
	}

	// resolveNutriScoreWithFallback refreshes 'computed' grades against new macros
	// while keeping 'off' and 'manual' grades untouched.
	grade, gradeSrc = resolveNutriScoreWithFallback("b", NutriScoreSourceComputed, "vlm_scan", func() string { return "d" })
	if grade != "d" || gradeSrc != NutriScoreSourceComputed {
		t.Fatalf("resolveNutriScoreWithFallback(b, computed) = (%q, %q); want (d, computed)", grade, gradeSrc)
	}
	for _, src := range []string{NutriScoreSourceOff, NutriScoreSourceManual} {
		grade, gradeSrc = resolveNutriScoreWithFallback("b", src, "vlm_scan", func() string { return "d" })
		if grade != "b" || gradeSrc != src {
			t.Fatalf("resolveNutriScoreWithFallback(b, %q) = (%q, %q); want untouched", src, grade, gradeSrc)
		}
	}
}
