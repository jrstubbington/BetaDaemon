package foodlib

import (
	"database/sql"
	"math"
	"strings"
)

func sanitizeAlcoholGrams(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	if v > 500.0 {
		v = 500.0
	}
	return math.Round(v*10.0) / 10.0
}

func ptrFloatVal(v float64) *float64 {
	return &v
}

func ptrStrVal(v string) *string {
	return &v
}

// BarDrinkPresets returns the canonical preset bar drink entries for food_library/foods.
func BarDrinkPresets() []FoodUpsertRequest {
	return []FoodUpsertRequest{
		{
			Name:          "Old Fashioned",
			Category:      "Drinks",
			ServingDesc:   "1 cocktail (~1.5 std drinks)",
			CarbsG:        10,
			FatG:          0,
			ProteinG:      0,
			SugarG:        10,
			FiberG:        0,
			GiTier:        "fast",
			GlycemicIndex: 65,
			CaffeineMg:    ptrFloatVal(0),
			AlcoholGrams:  ptrFloatVal(21),
			PhysicalForm:  ptrStrVal("liquid"),
			Source:        ptrStrVal("preset"),
		},
		{
			Name:          "Espresso Martini",
			Category:      "Drinks",
			ServingDesc:   "1 cocktail (~1.5 std drinks)",
			CarbsG:        18,
			FatG:          0,
			ProteinG:      0,
			SugarG:        15,
			FiberG:        0,
			GiTier:        "fast",
			GlycemicIndex: 65,
			CaffeineMg:    ptrFloatVal(65),
			AlcoholGrams:  ptrFloatVal(21),
			PhysicalForm:  ptrStrVal("liquid"),
			Source:        ptrStrVal("preset"),
		},
		{
			Name:          "Margarita",
			Category:      "Drinks",
			ServingDesc:   "1 cocktail (~1.5 std drinks)",
			CarbsG:        18,
			FatG:          0,
			ProteinG:      0,
			SugarG:        15,
			FiberG:        0,
			GiTier:        "fast",
			GlycemicIndex: 65,
			CaffeineMg:    ptrFloatVal(0),
			AlcoholGrams:  ptrFloatVal(21),
			PhysicalForm:  ptrStrVal("liquid"),
			Source:        ptrStrVal("preset"),
		},
		{
			Name:          "Neat Spirit / Diet Mixer",
			Category:      "Drinks",
			ServingDesc:   "1 drink (1 std drink)",
			CarbsG:        0,
			FatG:          0,
			ProteinG:      0,
			SugarG:        0,
			FiberG:        0,
			GiTier:        "low",
			GlycemicIndex: 0,
			CaffeineMg:    ptrFloatVal(0),
			AlcoholGrams:  ptrFloatVal(14),
			PhysicalForm:  ptrStrVal("liquid"),
			Source:        ptrStrVal("preset"),
		},
		{
			Name:          "Craft Beer (12 oz)",
			Category:      "Drinks",
			ServingDesc:   "12 oz (1 std drink)",
			CarbsG:        15,
			FatG:          0,
			ProteinG:      1,
			SugarG:        0,
			FiberG:        0,
			GiTier:        "fast",
			GlycemicIndex: 66,
			CaffeineMg:    ptrFloatVal(0),
			AlcoholGrams:  ptrFloatVal(14),
			PhysicalForm:  ptrStrVal("liquid"),
			Source:        ptrStrVal("preset"),
		},
	}
}

// SeedBarDrinkPresets idempotently inserts any missing preset bar drinks by
// case-insensitive name match without overwriting existing user-edited entries.
func SeedBarDrinkPresets(db *sql.DB) (int, error) {
	if db == nil {
		return 0, ErrDatabaseUnavailable
	}
	store := NewStore(db)
	inserted := 0
	for _, preset := range BarDrinkPresets() {
		var count int
		if err := db.QueryRow(
			`SELECT COUNT(*) FROM foods WHERE LOWER(TRIM(name)) = LOWER(TRIM(?))`,
			strings.TrimSpace(preset.Name),
		).Scan(&count); err != nil {
			return inserted, err
		}
		if count > 0 {
			continue
		}
		if _, err := store.AddFood(preset); err != nil {
			if err == ErrDuplicateFood {
				continue
			}
			return inserted, err
		}
		inserted++
	}
	return inserted, nil
}
