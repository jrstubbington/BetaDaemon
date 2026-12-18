package foodlib

import (
	"strings"
	"testing"
)

func TestClampGIForMacros_HighFatTraps(t *testing.T) {
	tests := []struct {
		name           string
		tier           string
		gi             int
		carbsG         float64
		sugarG         float64
		fatG           float64
		proteinG       float64
		fiberG         float64
		isLiquidRescue bool
		wantTier       string
		wantGI         int
		wantClamped    bool
		wantRationale  string
	}{
		{
			name:          "Pancake and Sausage Corndogs 23C/9F fast -> medium",
			tier:          TierFast,
			gi:            GIFast,
			carbsG:        23,
			sugarG:        10,
			fatG:          9,
			proteinG:      6,
			fiberG:        1,
			wantTier:      TierMedium,
			wantGI:        GIMedium,
			wantClamped:   true,
			wantRationale: "high fat load",
		},
		{
			name:          "HEB Mushroom Pizza 120C/32F fast -> medium",
			tier:          TierFast,
			gi:            GIFast,
			carbsG:        120,
			sugarG:        6,
			fatG:          32,
			proteinG:      40,
			fiberG:        5,
			wantTier:      TierMedium,
			wantGI:        GIMedium,
			wantClamped:   true,
			wantRationale: "high fat load (32.0g)",
		},
		{
			name:          "PB Cheese Crackers 25C/8F fast -> medium",
			tier:          TierFast,
			gi:            GIFast,
			carbsG:        25,
			sugarG:        2,
			fatG:          8,
			proteinG:      4,
			fiberG:        1,
			wantTier:      TierMedium,
			wantGI:        GIMedium,
			wantClamped:   true,
			wantRationale: "high fat load (8.0g)",
		},
		{
			name:          "Ratio-only trap 18C/7F (39% fat/carb) fast -> medium",
			tier:          TierFast,
			gi:            GIFast,
			carbsG:        18,
			sugarG:        0.5,
			fatG:          7,
			proteinG:      2,
			fiberG:        0,
			wantTier:      TierMedium,
			wantGI:        GIMedium,
			wantClamped:   true,
			wantRationale: "fat-to-carb ratio",
		},
		{
			name:          "Low-carb high fat+protein Uncured Hot Dog 1C/11F/6P rapid -> very_slow",
			tier:          TierRapid,
			gi:            GIRapid,
			carbsG:        1,
			sugarG:        1,
			fatG:          11,
			proteinG:      6,
			fiberG:        0,
			wantTier:      TierVerySlow,
			wantGI:        GIVerySlow,
			wantClamped:   true,
			wantRationale: "minimal carbs",
		},
		{
			name:          "Low-carb high fat+protein 4C/6F/6P fast -> slow",
			tier:          TierFast,
			gi:            GIFast,
			carbsG:        4,
			sugarG:        2,
			fatG:          6,
			proteinG:      6,
			fiberG:        0,
			wantTier:      TierSlow,
			wantGI:        GISlow,
			wantClamped:   true,
			wantRationale: "low carbs",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotTier, gotGI, gotClamped, rationale := ClampGIForMacros(
				tc.tier, tc.gi, tc.carbsG, tc.sugarG, tc.fatG, tc.proteinG, tc.fiberG, tc.isLiquidRescue,
			)
			if gotTier != tc.wantTier || gotGI != tc.wantGI || gotClamped != tc.wantClamped {
				t.Fatalf("got (%q, %d, %v), want (%q, %d, %v)", gotTier, gotGI, gotClamped, tc.wantTier, tc.wantGI, tc.wantClamped)
			}
			if !strings.Contains(strings.ToLower(rationale), strings.ToLower(tc.wantRationale)) {
				t.Fatalf("expected rationale containing %q, got %q", tc.wantRationale, rationale)
			}
		})
	}
}

func TestClampGIForMacros_GenuineFastAndRapid(t *testing.T) {
	tests := []struct {
		name           string
		tier           string
		gi             int
		carbsG         float64
		sugarG         float64
		fatG           float64
		proteinG       float64
		fiberG         float64
		isLiquidRescue bool
		wantTier       string
		wantGI         int
	}{
		{
			name:     "White Jasmine Rice 45C/0.5F stays fast",
			tier:     TierFast,
			gi:       GIFast,
			carbsG:   45,
			sugarG:   0,
			fatG:     0.5,
			proteinG: 4,
			fiberG:   0,
			wantTier: TierFast,
			wantGI:   GIFast,
		},
		{
			name:           "Gatorade Powder 20C/0F stays rapid",
			tier:           TierRapid,
			gi:             GIRapid,
			carbsG:         20,
			sugarG:         19,
			fatG:           0,
			proteinG:       0,
			fiberG:         0,
			isLiquidRescue: true,
			wantTier:       TierRapid,
			wantGI:         GIRapid,
		},
		{
			name:     "Welch's Fruit Snacks 19C/0F stays rapid",
			tier:     TierRapid,
			gi:       GIRapid,
			carbsG:   19,
			sugarG:   11,
			fatG:     0,
			proteinG: 1,
			fiberG:   0,
			wantTier: TierRapid,
			wantGI:   GIRapid,
		},
		{
			name:           "Liquid rescue flag bypasses clamp even if fat edge case",
			tier:           TierRapid,
			gi:             GIRapid,
			carbsG:         25,
			sugarG:         24,
			fatG:           8,
			proteinG:       0,
			fiberG:         0,
			isLiquidRescue: true,
			wantTier:       TierRapid,
			wantGI:         GIRapid,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotTier, gotGI, gotClamped, rationale := ClampGIForMacros(
				tc.tier, tc.gi, tc.carbsG, tc.sugarG, tc.fatG, tc.proteinG, tc.fiberG, tc.isLiquidRescue,
			)
			if gotClamped {
				t.Fatalf("did not expect clamp, got tier=%q gi=%d rationale=%q", gotTier, gotGI, rationale)
			}
			if gotTier != tc.wantTier || gotGI != tc.wantGI {
				t.Fatalf("got (%q, %d), want (%q, %d)", gotTier, gotGI, tc.wantTier, tc.wantGI)
			}
		})
	}
}

func TestInferGIFromMacrosAndName(t *testing.T) {
	tier, gi, rescue, _ := InferGIFromMacrosAndName("Gatorade Powder", "Gatorade", "Sugar, Dextrose, Citric Acid", 20, 19, 0, 0, 0)
	if tier != TierRapid || gi != GIRapid || !rescue {
		t.Fatalf("Gatorade Powder: got tier=%s gi=%d rescue=%v", tier, gi, rescue)
	}

	tier, gi, rescue, _ = InferGIFromMacrosAndName("White Jasmine Rice", "", "Enriched long grain jasmine rice", 45, 0, 0.5, 4, 0)
	if tier != TierFast || gi != GIFast || rescue {
		t.Fatalf("White Jasmine Rice: got tier=%s gi=%d rescue=%v", tier, gi, rescue)
	}

	tier, gi, _, _ = InferGIFromMacrosAndName("Mushroom Pizza", "HEB", "Wheat flour, mozzarella, mushrooms", 120, 6, 32, 40, 5)
	if tier != TierMedium || gi != GIMedium {
		t.Fatalf("Mushroom Pizza: got tier=%s gi=%d, want medium", tier, gi)
	}

	tier, gi, _, _ = InferGIFromMacrosAndName("Uncured Beef Hot Dog", "", "Beef, water, salt", 1, 1, 11, 6, 0)
	if tier != TierVerySlow || gi != GIVerySlow {
		t.Fatalf("Hot Dog: got tier=%s gi=%d, want very_slow", tier, gi)
	}
}

func TestInferGIFromMacrosAndName_TightenedRapid(t *testing.T) {
	tests := []struct {
		name      string
		foodName  string
		carbs     float64
		sugar     float64
		fat       float64
		protein   float64
		fiber     float64
		wantTier  string
	}{
		{name: "white bread caps at fast", foodName: "White Bread", carbs: 24, sugar: 3, fat: 1.5, protein: 4, fiber: 1, wantTier: TierFast},
		{name: "stuffing caps at fast", foodName: "Herb Stuffing", carbs: 22, sugar: 2, fat: 2, protein: 3, fiber: 1.5, wantTier: TierFast},
		{name: "crackers cap at fast", foodName: "Saltine Crackers", carbs: 20, sugar: 1, fat: 2, protein: 2, fiber: 0.5, wantTier: TierFast},
		{name: "potato caps at fast", foodName: "Mashed Potato", carbs: 30, sugar: 1, fat: 1, protein: 3, fiber: 2, wantTier: TierFast},
		{name: "pastry caps at fast", foodName: "Danish Pastry", carbs: 35, sugar: 15, fat: 2, protein: 4, fiber: 1, wantTier: TierFast},
		{name: "instant rice is fast not rapid", foodName: "Instant Rice", carbs: 40, sugar: 0, fat: 0.5, protein: 3, fiber: 0.5, wantTier: TierFast},
		{name: "glucose tablets stay rapid", foodName: "Glucose Tablets", carbs: 15, sugar: 14, fat: 0, protein: 0, fiber: 0, wantTier: TierRapid},
		{name: "orange juice stays rapid", foodName: "Orange Juice", carbs: 26, sugar: 22, fat: 0.5, protein: 1.5, fiber: 0.5, wantTier: TierRapid},
		{name: "candy stays rapid", foodName: "Gummy Candy", carbs: 30, sugar: 28, fat: 0.5, protein: 1, fiber: 0, wantTier: TierRapid},
		{name: "soda stays rapid", foodName: "Cola Soda", carbs: 39, sugar: 39, fat: 0, protein: 0, fiber: 0, wantTier: TierRapid},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tier, gi, _, _ := InferGIFromMacrosAndName(tc.foodName, "", "", tc.carbs, tc.sugar, tc.fat, tc.protein, tc.fiber)
			if tier != tc.wantTier {
				t.Fatalf("%s: got tier=%s gi=%d, want %s", tc.foodName, tier, gi, tc.wantTier)
			}
		})
	}
}

func TestCapStarchGI(t *testing.T) {
	tests := []struct {
		name     string
		tier     string
		gi       int
		foodName string
		wantTier string
		wantGI   int
	}{
		{name: "rapid white bread caps to fast", tier: TierRapid, gi: 90, foodName: "White Bread", wantTier: TierFast, wantGI: GIFast},
		{name: "rapid instant rice caps to fast", tier: TierRapid, gi: 90, foodName: "Instant Rice", wantTier: TierFast, wantGI: GIFast},
		{name: "rapid rice cake caps to fast", tier: TierRapid, gi: 90, foodName: "Rice Cake", wantTier: TierFast, wantGI: GIFast},
		{name: "rapid candy stays rapid", tier: TierRapid, gi: 90, foodName: "Gummy Candy", wantTier: TierRapid, wantGI: 90},
		{name: "rapid orange juice stays rapid", tier: TierRapid, gi: 90, foodName: "Orange Juice", wantTier: TierRapid, wantGI: 90},
		{name: "fast bread stays fast unchanged", tier: TierFast, gi: GIFast, foodName: "White Bread", wantTier: TierFast, wantGI: GIFast},
		{name: "rapid glucose tabs stay rapid", tier: TierRapid, gi: 90, foodName: "Glucose Tablets", wantTier: TierRapid, wantGI: 90},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotTier, gotGI := CapStarchGI(tc.tier, tc.gi, tc.foodName)
			if gotTier != tc.wantTier || gotGI != tc.wantGI {
				t.Fatalf("got (%q, %d), want (%q, %d)", gotTier, gotGI, tc.wantTier, tc.wantGI)
			}
		})
	}
}

func TestClampGIForFood(t *testing.T) {
	tests := []struct {
		name     string
		tier     string
		gi       int
		foodName string
		carbs    float64
		sugar    float64
		fiber    float64
		fat      float64
		protein  float64
		wantTier string
		wantGI   int
	}{
		{
			name: "rapid white bread clamps to fast 75", tier: TierRapid, gi: 90, foodName: "White Bread",
			carbs: 24, sugar: 3, fiber: 1, fat: 1.5, protein: 4,
			wantTier: TierFast, wantGI: GIFast,
		},
		{
			name: "rapid candy stays rapid", tier: TierRapid, gi: 90, foodName: "Gummy Candy",
			carbs: 30, sugar: 28, fiber: 0, fat: 0.5, protein: 1,
			wantTier: TierRapid, wantGI: GIRapid,
		},
		{
			name: "rapid orange juice stays rapid", tier: TierRapid, gi: 90, foodName: "Orange Juice",
			carbs: 26, sugar: 22, fiber: 0.5, fat: 0.5, protein: 1.5,
			wantTier: TierRapid, wantGI: GIRapid,
		},
		{
			name: "fast bread stays fast", tier: TierFast, gi: GIFast, foodName: "Sourdough Bread",
			carbs: 28, sugar: 1, fiber: 1.2, fat: 1.1, protein: 5,
			wantTier: TierFast, wantGI: GIFast,
		},
		{
			name: "rapid high-fat starch still clamps through macro path", tier: TierRapid, gi: 90, foodName: "Buttered Muffin",
			carbs: 30, sugar: 8, fiber: 1, fat: 12, protein: 4,
			wantTier: TierMedium, wantGI: GIMedium,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotTier, gotGI, _ := ClampGIForFood(tc.tier, tc.gi, tc.foodName, tc.carbs, tc.sugar, tc.fiber, tc.fat, tc.protein)
			if gotTier != tc.wantTier || gotGI != tc.wantGI {
				t.Fatalf("got (%q, %d), want (%q, %d)", gotTier, gotGI, tc.wantTier, tc.wantGI)
			}
		})
	}
}

func TestTierFromGI_Boundaries(t *testing.T) {
	if got := TierFromGI(84); got != TierFast {
		t.Fatalf("TierFromGI(84) = %q, want fast", got)
	}
	if got := TierFromGI(85); got != TierRapid {
		t.Fatalf("TierFromGI(85) = %q, want rapid", got)
	}
	// Even a GI 90 rapid input must cap to fast/75 for a refined starch name.
	gotTier, gotGI := CapStarchGI("rapid", 90, "White Bread")
	if gotTier != TierFast || gotGI != GIFast {
		t.Fatalf("CapStarchGI(rapid, 90, white bread) = (%q, %d), want (fast, 75)", gotTier, gotGI)
	}
}

func TestInferGIFromMacrosAndName_GeneralizedSlowVsProcessed(t *testing.T) {
	tests := []struct {
		name        string
		foodName    string
		brand       string
		ingredients string
		carbs       float64
		sugar       float64
		fat         float64
		protein     float64
		fiber       float64
		wantTier    string
		wantGI      int
	}{
		{
			name:        "Crunch Berries with corn flour and sugar ingredients is fast",
			foodName:    "Crunch Berries",
			ingredients: "corn flour, sugar, oat flour, brown sugar, palm and/or coconut oil, salt",
			carbs:       34, sugar: 17, fat: 2, protein: 2, fiber: 1,
			wantTier: TierFast, wantGI: GIFast,
		},
		{
			name:     "Crunch Berries 1x without ingredients is fast",
			foodName: "Crunch Berries",
			carbs:    34, sugar: 17, fat: 2, protein: 2, fiber: 1,
			wantTier: TierFast, wantGI: GIFast,
		},
		{
			name:     "Crunch Berries 2x without ingredients is fast",
			foodName: "Crunch Berries",
			carbs:    68, sugar: 34, fat: 4, protein: 4, fiber: 2,
			wantTier: TierFast, wantGI: GIFast,
		},
		{
			name:        "Blue Machine fruit smoothie is fast despite fruit keywords and 6g fiber",
			foodName:    "Blue Machine",
			ingredients: "apple juice from concentrate, banana puree, blueberry puree, blackberry puree, chicory root fiber",
			carbs:       62, sugar: 53, fat: 0, protein: 1, fiber: 6,
			wantTier: TierFast, wantGI: GIFast,
		},
		{
			name:        "Mighty Mango Machine fruit smoothie is fast",
			foodName:    "Mighty Mango Machine",
			ingredients: "mango puree, apple juice from concentrate, orange juice, banana puree, lemon juice",
			carbs:       67, sugar: 51, fat: 0, protein: 1, fiber: 6,
			wantTier: TierFast, wantGI: GIFast,
		},
		{
			name:     "Blueberry Muffin refined pastry is fast",
			foodName: "Blueberry Muffin",
			carbs:    45, sugar: 22, fat: 3, protein: 4, fiber: 1,
			wantTier: TierFast, wantGI: GIFast,
		},
		{
			name:     "Strawberry Pop-Tart toaster pastry is fast",
			foodName: "Strawberry Pop-Tart",
			carbs:    37, sugar: 17, fat: 4, protein: 2, fiber: 1,
			wantTier: TierFast, wantGI: GIFast,
		},
		{
			name:     "Apple Jacks fruit-named cereal is fast",
			foodName: "Apple Jacks",
			carbs:    34, sugar: 16, fat: 1, protein: 1, fiber: 1,
			wantTier: TierFast, wantGI: GIFast,
		},
		{
			name:        "Refined cracker with nonfat milk in ingredients stays fast",
			foodName:    "Golden Baked Bites",
			ingredients: "enriched wheat flour, vegetable oil, nonfat milk, salt",
			carbs:       25, sugar: 2, fat: 2, protein: 3, fiber: 0.5,
			wantTier: TierFast, wantGI: GIFast,
		},
		// Genuine whole fruit, vegetables, plain dairy, and legumes remain slow (37).
		{
			name:     "Whole Apple remains slow",
			foodName: "Apple",
			carbs:    25, sugar: 19, fat: 0.5, protein: 0.5, fiber: 4,
			wantTier: TierSlow, wantGI: GISlow,
		},
		{
			name:     "Fresh Blueberries remain slow",
			foodName: "Fresh Blueberries",
			carbs:    14, sugar: 10, fat: 0.3, protein: 0.7, fiber: 2.4,
			wantTier: TierSlow, wantGI: GISlow,
		},
		{
			name:     "Baby Carrots remain slow",
			foodName: "Baby Carrots",
			carbs:    10, sugar: 5, fat: 0.2, protein: 1, fiber: 2.8,
			wantTier: TierSlow, wantGI: GISlow,
		},
		{
			name:     "1% Milk remains slow",
			foodName: "1% Milk",
			carbs:    12, sugar: 12, fat: 2.0, protein: 8, fiber: 0,
			wantTier: TierSlow, wantGI: GISlow,
		},
		{
			name:     "Skim Milk remains slow",
			foodName: "Skim Milk",
			carbs:    12, sugar: 12, fat: 0.2, protein: 8, fiber: 0,
			wantTier: TierSlow, wantGI: GISlow,
		},
		{
			name:     "Plain Greek Yogurt remains slow",
			foodName: "Plain Greek Yogurt",
			carbs:    6, sugar: 4, fat: 0, protein: 17, fiber: 0,
			wantTier: TierSlow, wantGI: GISlow,
		},
		{
			name:     "Black Beans remain slow",
			foodName: "Black Beans",
			carbs:    20, sugar: 0.5, fat: 0.5, protein: 7, fiber: 7,
			wantTier: TierSlow, wantGI: GISlow,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tier, gi, _, rationale := InferGIFromMacrosAndName(
				tc.foodName, tc.brand, tc.ingredients,
				tc.carbs, tc.sugar, tc.fat, tc.protein, tc.fiber,
			)
			if tier != tc.wantTier || gi != tc.wantGI {
				t.Fatalf("%s: got (%s, %d, rationale=%q), want (%s, %d)",
					tc.foodName, tier, gi, rationale, tc.wantTier, tc.wantGI)
			}
		})
	}
}
