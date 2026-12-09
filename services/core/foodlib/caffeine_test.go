package foodlib

import (
	"math"
	"testing"
)

func TestInferDefaultCaffeineMg(t *testing.T) {
	cases := []struct {
		name string
		want float64
	}{
		{"Double Espresso", 130},
		{"Morning Coffee", 130},
		{"Cold Brew", 130},
		{"Single Espresso", 65},
		{"Diet Coke 12oz", 46},
		{"Coke Zero", 34},
		{"Green Tea", 28},
		{"Decaf Espresso", 0},
		{"Caffeine-Free Diet Coke", 0},
		{"Caffeine Free Soda", 0},
		{"Sparkling Water", 0},
		{"", 0},
	}
	for _, tc := range cases {
		if got := InferDefaultCaffeineMg(tc.name); got != tc.want {
			t.Errorf("InferDefaultCaffeineMg(%q) = %.1f, want %.1f", tc.name, got, tc.want)
		}
	}
}

func TestStoreCaffeinePersistenceValidation(t *testing.T) {
	store, _ := newTestStore(t)

	// Explicit caffeine_mg persists; omitted stays 0.
	dietCoke, err := store.AddFood(FoodUpsertRequest{
		Name:        "Diet Coke 12oz Can",
		Category:    "Beverages",
		ServingDesc: "1 can (355mL)",
		CarbsG:      0,
		FatG:        0,
		ProteinG:    0,
		SugarG:      0,
		FiberG:      0,
		CaffeineMg:  ptrFloat(46),
	})
	if err != nil {
		t.Fatalf("AddFood Diet Coke: %v", err)
	}
	if dietCoke.CaffeineMg != 46 {
		t.Fatalf("AddFood CaffeineMg = %.1f, want 46", dietCoke.CaffeineMg)
	}

	// UpdateFood with nil CaffeineMg must preserve existing 46mg.
	updated, err := store.UpdateFood(dietCoke.ID, FoodUpsertRequest{
		Name:        dietCoke.Name,
		Category:    dietCoke.Category,
		ServingDesc: dietCoke.ServingDesc,
		CarbsG:      0,
	})
	if err != nil {
		t.Fatalf("UpdateFood (preserve caffeine): %v", err)
	}
	if updated.CaffeineMg != 46 {
		t.Fatalf("UpdateFood preserved CaffeineMg = %.1f, want 46", updated.CaffeineMg)
	}

	// UpdateFood with explicit caffeine updates it.
	updated2, err := store.UpdateFood(dietCoke.ID, FoodUpsertRequest{
		Name:        dietCoke.Name,
		Category:    dietCoke.Category,
		ServingDesc: dietCoke.ServingDesc,
		CaffeineMg:  ptrFloat(92),
	})
	if err != nil {
		t.Fatalf("UpdateFood (set caffeine): %v", err)
	}
	if updated2.CaffeineMg != 92 {
		t.Fatalf("UpdateFood updated CaffeineMg = %.1f, want 92", updated2.CaffeineMg)
	}

	// Reject negative and NaN caffeine values.
	if _, err := store.AddFood(FoodUpsertRequest{
		Name:        "Bad Negative Drink",
		ServingDesc: "1 cup",
		CaffeineMg:  ptrFloat(-10),
	}); err == nil {
		t.Fatalf("expected error for negative caffeine_mg on AddFood")
	}
	if _, err := store.UpdateFood(dietCoke.ID, FoodUpsertRequest{
		Name:        dietCoke.Name,
		ServingDesc: dietCoke.ServingDesc,
		CaffeineMg:  ptrFloat(math.NaN()),
	}); err == nil {
		t.Fatalf("expected error for NaN caffeine_mg on UpdateFood")
	}
}
