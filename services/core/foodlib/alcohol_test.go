package foodlib

import (
	"math"
	"testing"
)

func TestStoreAlcoholPersistenceValidationAndPresets(t *testing.T) {
	store, db := newTestStore(t)

	// Explicit alcohol_grams persists; omitted stays 0.
	martini, err := store.AddFood(FoodUpsertRequest{
		Name:          "Custom Martini",
		Category:      "Drinks",
		ServingDesc:   "1 glass",
		CarbsG:        12,
		SugarG:        10,
		GiTier:        "fast",
		GlycemicIndex: 65,
		AlcoholGrams:  ptrFloat(21.5),
	})
	if err != nil {
		t.Fatalf("AddFood Custom Martini: %v", err)
	}
	if martini.AlcoholGrams != 21.5 {
		t.Fatalf("AddFood AlcoholGrams = %.1f, want 21.5", martini.AlcoholGrams)
	}

	// UpdateFood with nil AlcoholGrams preserves existing 21.5g.
	updated, err := store.UpdateFood(martini.ID, FoodUpsertRequest{
		Name:          "Custom Martini",
		Category:      "Drinks",
		ServingDesc:   "1 glass",
		CarbsG:        12,
		SugarG:        10,
		GiTier:        "fast",
		GlycemicIndex: 65,
	})
	if err != nil {
		t.Fatalf("UpdateFood preserving alcohol: %v", err)
	}
	if updated.AlcoholGrams != 21.5 {
		t.Fatalf("UpdateFood preserved AlcoholGrams = %.1f, want 21.5", updated.AlcoholGrams)
	}

	// Reject negative and NaN alcohol_grams.
	if _, err := store.AddFood(FoodUpsertRequest{
		Name:         "Bad Alc",
		Category:     "Drinks",
		ServingDesc:  "1 drink",
		AlcoholGrams: ptrFloat(-5),
	}); err == nil {
		t.Fatalf("expected error for negative alcohol_grams on AddFood")
	}
	if _, err := store.UpdateFood(martini.ID, FoodUpsertRequest{
		Name:         "Custom Martini",
		Category:     "Drinks",
		ServingDesc:  "1 glass",
		AlcoholGrams: ptrFloat(math.NaN()),
	}); err == nil {
		t.Fatalf("expected error for NaN alcohol_grams on UpdateFood")
	}

	// SeedBarDrinkPresets inserts the 5 bar drinks idempotently and never overwrites user edits.
	n1, err := SeedBarDrinkPresets(db)
	if err != nil {
		t.Fatalf("SeedBarDrinkPresets #1: %v", err)
	}
	if n1 != 5 {
		t.Fatalf("SeedBarDrinkPresets #1 inserted %d, want 5", n1)
	}

	// Edit Old Fashioned to 18g alcohol; re-seeding must insert 0 and preserve 18g.
	items, err := store.ListFoods()
	if err != nil {
		t.Fatalf("ListFoods: %v", err)
	}
	var oldFashioned *FoodItem
	for i := range items {
		if items[i].Name == "Old Fashioned" {
			oldFashioned = &items[i]
			break
		}
	}
	if oldFashioned == nil {
		t.Fatalf("expected Old Fashioned preset to be seeded")
	}
	if oldFashioned.AlcoholGrams != 21 || oldFashioned.CarbsG != 10 {
		t.Fatalf("unexpected Old Fashioned preset values: %+v", oldFashioned)
	}
	if _, err := store.UpdateFood(oldFashioned.ID, FoodUpsertRequest{
		Name:          oldFashioned.Name,
		Category:      oldFashioned.Category,
		ServingDesc:   oldFashioned.ServingDesc,
		CarbsG:        oldFashioned.CarbsG,
		GiTier:        oldFashioned.GiTier,
		GlycemicIndex: oldFashioned.GlycemicIndex,
		AlcoholGrams:  ptrFloat(18),
	}); err != nil {
		t.Fatalf("UpdateFood Old Fashioned: %v", err)
	}

	n2, err := SeedBarDrinkPresets(db)
	if err != nil {
		t.Fatalf("SeedBarDrinkPresets #2: %v", err)
	}
	if n2 != 0 {
		t.Fatalf("SeedBarDrinkPresets #2 inserted %d, want 0", n2)
	}
	after, err := store.GetFoodByID(oldFashioned.ID)
	if err != nil {
		t.Fatalf("GetFoodByID Old Fashioned: %v", err)
	}
	if after.AlcoholGrams != 18 {
		t.Fatalf("SeedBarDrinkPresets overwrote user edit: got %.1f, want 18", after.AlcoholGrams)
	}
}
