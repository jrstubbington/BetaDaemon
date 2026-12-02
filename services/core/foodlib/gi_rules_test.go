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
