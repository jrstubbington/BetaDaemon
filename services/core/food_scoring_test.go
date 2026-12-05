package main

import (
	"database/sql"
	"testing"

	"betadaemon/core/foodlib"

	_ "github.com/mattn/go-sqlite3"
)

// TestFoodScoring_WrappersDelegateToFoodlib verifies the main-package pure
// calculator delegates match the canonical foodlib implementations.
func TestFoodScoring_WrappersDelegateToFoodlib(t *testing.T) {
	input := NutriScoreInput{
		EnergyKJPer100:      500,
		SugarsGPer100:       12,
		SaturatedFatGPer100: 1,
		SodiumMgPer100:      50,
		FiberGPer100:        1,
		ProteinGPer100:      2,
		FVLPct:              0,
		ServingWeightG:      250,
	}

	// General vs beverage categories must diverge through the wrapper.
	if got := ComputeNutriScore(input); got != "b" {
		t.Fatalf("ComputeNutriScore(general) = %q, want b", got)
	}
	input.IsBeverage = true
	if got := ComputeNutriScore(input); got != "e" {
		t.Fatalf("ComputeNutriScore(beverage) = %q, want e", got)
	}

	// Missing/zero serving weight returns "" through the wrapper.
	input.ServingWeightG = 0
	if got := ComputeNutriScore(input); got != "" {
		t.Fatalf("ComputeNutriScore(zero serving weight) = %q, want empty", got)
	}

	// NOVA marker detection vs empty ingredients.
	if got := ComputeNOVAGroup("water, maltodextrin, salt"); got == nil || *got != 4 {
		t.Fatalf("ComputeNOVAGroup(maltodextrin) = %v, want 4", got)
	}
	if got := ComputeNOVAGroup("   "); got != nil {
		t.Fatalf("ComputeNOVAGroup(whitespace) = %v, want nil", got)
	}

	// Physical form classifier.
	if got := ClassifyPhysicalForm("Orange Juice", ""); got != foodlib.PhysicalFormLiquid {
		t.Fatalf("ClassifyPhysicalForm(Orange Juice) = %q, want liquid", got)
	}
	if got := ClassifyPhysicalForm("Greek Yogurt", ""); got != foodlib.PhysicalFormSemiSolid {
		t.Fatalf("ClassifyPhysicalForm(Greek Yogurt) = %q, want semi_solid", got)
	}
	if got := ClassifyPhysicalForm("Chocolate Chip Cookie", ""); got != foodlib.PhysicalFormSolid {
		t.Fatalf("ClassifyPhysicalForm(Chocolate Chip Cookie) = %q, want solid", got)
	}
}

// TestBackfillFoodScoresOnStartup smoke-tests the startup wiring helper against
// an in-memory Food Library.
func TestBackfillFoodScoresOnStartup(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	if err := foodlib.EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	w := 250.0
	store := foodlib.NewStore(db)
	created, err := store.AddFood(foodlib.FoodUpsertRequest{
		Name:           "Startup Crackers",
		Category:       "Snacks",
		ServingDesc:    "1 pack",
		ServingWeightG: &w,
		CarbsG:         50,
		FatG:           5,
		ProteinG:       5,
		SugarG:         10,
		FiberG:         2,
		GiTier:         "medium",
		GlycemicIndex:  55,
	})
	if err != nil {
		t.Fatalf("AddFood: %v", err)
	}
	if created.NutriscoreGrade == "" || created.NutriscoreSource != foodlib.NutriScoreSourceComputed {
		t.Fatalf("create hook should compute the grade, got (%q, %q)", created.NutriscoreGrade, created.NutriscoreSource)
	}

	// The startup helper must not panic and must leave the store consistent.
	backfillFoodScoresOnStartup(store)
	backfillFoodScoresOnStartup(nil) // nil-safe

	fetched, err := store.GetFoodByID(created.ID)
	if err != nil {
		t.Fatalf("GetFoodByID: %v", err)
	}
	if fetched.NutriscoreGrade != created.NutriscoreGrade || fetched.NutriscoreSource != foodlib.NutriScoreSourceComputed {
		t.Fatalf("startup backfill must not clobber computed values: %+v", fetched)
	}
}
