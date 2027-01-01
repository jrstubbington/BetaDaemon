package main

import (
	"database/sql"
	"math"
	"testing"
	"time"

	"betadaemon/core/foodlib"
)

func TestLogMealSnapshotsImmutableFoodMatrix(t *testing.T) {
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer conn.Close()

	dbMu.Lock()
	origDB := db
	db = conn
	dbMu.Unlock()
	defer func() {
		dbMu.Lock()
		db = origDB
		dbMu.Unlock()
	}()

	configureDB(conn)

	store := foodlib.NewStore(conn)
	lag1, coup1, visc1 := 40.0, 0.90, 0.60
	src1 := foodlib.MatrixSourceLLMScan
	ing1 := "Flour, mozzarella cheese, olive oil"
	f1, err := store.AddFood(foodlib.FoodUpsertRequest{
		Name:            "Wood-Fired Pizza",
		Category:        "Dinner",
		ServingDesc:     "1 slice",
		CarbsG:          40,
		FatG:            15,
		ProteinG:        15,
		SugarG:          3,
		FiberG:          2,
		IngredientsText: &ing1,
		SolidLagMin:     &lag1,
		MatrixCoupling:  &coup1,
		Viscosity:       &visc1,
		MatrixSource:    &src1,
	})
	if err != nil {
		t.Fatalf("add food 1: %v", err)
	}

	lag2, coup2, visc2 := 0.0, 0.10, 0.10
	src2 := foodlib.MatrixSourceLLMOff
	ing2 := "Orange juice from concentrate"
	f2, err := store.AddFood(foodlib.FoodUpsertRequest{
		Name:            "Orange Juice",
		Category:        "Drink",
		ServingDesc:     "1 cup",
		CarbsG:          28,
		FatG:            0,
		ProteinG:        2,
		SugarG:          24,
		FiberG:          0,
		IngredientsText: &ing2,
		SolidLagMin:     &lag2,
		MatrixCoupling:  &coup2,
		Viscosity:       &visc2,
		MatrixSource:    &src2,
	})
	if err != nil {
		t.Fatalf("add food 2: %v", err)
	}

	ts := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)
	mealID, err := LogMealWithFoods(ts, "Pizza + OJ", 110, 30, 32, 30, 4, 65, []MealFoodLink{
		{FoodID: f1.ID, Servings: 2.0}, // macro mass weight = 2 * 70 = 140
		{FoodID: f2.ID, Servings: 1.0}, // macro mass weight = 1 * 30 = 30
	})
	if err != nil {
		t.Fatalf("LogMealWithFoods: %v", err)
	}

	// Verify meal row holds macro-weighted snapshot:
	// lag = (40*140 + 0*30) / 170 = 32.9 min
	// coupling = (0.90*140 + 0.10*30) / 170 = 0.76
	// viscosity = (0.60*140 + 0.10*30) / 170 = 0.51
	meal, err := GetMealByID(int(mealID))
	if err != nil {
		t.Fatalf("GetMealByID: %v", err)
	}
	if meal.SolidLagMin == nil || math.Abs(*meal.SolidLagMin-32.9) > 0.15 {
		t.Fatalf("meal SolidLagMin = %v, want ~32.9", meal.SolidLagMin)
	}
	if meal.MatrixCoupling == nil || math.Abs(*meal.MatrixCoupling-0.76) > 0.02 {
		t.Fatalf("meal MatrixCoupling = %v, want ~0.76", meal.MatrixCoupling)
	}
	if meal.Viscosity == nil || math.Abs(*meal.Viscosity-0.51) > 0.02 {
		t.Fatalf("meal Viscosity = %v, want ~0.51", meal.Viscosity)
	}
	if meal.MatrixSource != "mixed" {
		t.Fatalf("meal MatrixSource = %q, want 'mixed'", meal.MatrixSource)
	}
	if meal.IngredientsText != ing1+"; "+ing2 {
		t.Fatalf("meal IngredientsText = %q", meal.IngredientsText)
	}

	// Verify meal_food_links captured individual food snapshots.
	var linkLag float64
	var linkSrc, linkIng string
	if err := conn.QueryRow(`SELECT solid_lag_min, matrix_source, ingredients_text FROM meal_food_links WHERE meal_id = ? AND food_id = ?`, mealID, f1.ID).
		Scan(&linkLag, &linkSrc, &linkIng); err != nil {
		t.Fatalf("query meal_food_links: %v", err)
	}
	if linkLag != 40.0 || linkSrc != foodlib.MatrixSourceLLMScan || linkIng != ing1 {
		t.Fatalf("unexpected link snapshot: lag=%.1f src=%q ing=%q", linkLag, linkSrc, linkIng)
	}

	// Mutate Food 1 heavily afterward and confirm the logged meal & link stay immutable.
	newLag := 5.0
	if _, err := store.UpdateFood(f1.ID, foodlib.FoodUpsertRequest{
		Name:        f1.Name,
		Category:    f1.Category,
		ServingDesc: f1.ServingDesc,
		CarbsG:      f1.CarbsG,
		FatG:        f1.FatG,
		ProteinG:    f1.ProteinG,
		SugarG:      f1.SugarG,
		FiberG:      f1.FiberG,
		SolidLagMin: &newLag,
	}); err != nil {
		t.Fatalf("update food 1: %v", err)
	}

	mealAfter, err := GetMealByID(int(mealID))
	if err != nil {
		t.Fatalf("GetMealByID after edit: %v", err)
	}
	if mealAfter.SolidLagMin == nil || math.Abs(*mealAfter.SolidLagMin-32.9) > 0.15 {
		t.Fatalf("logged meal mutated after food edit! got lag=%v, want ~32.9", mealAfter.SolidLagMin)
	}
	var linkLagAfter float64
	_ = conn.QueryRow(`SELECT solid_lag_min FROM meal_food_links WHERE meal_id = ? AND food_id = ?`, mealID, f1.ID).Scan(&linkLagAfter)
	if linkLagAfter != 40.0 {
		t.Fatalf("meal_food_links mutated after food edit! got %.1f, want 40.0", linkLagAfter)
	}
}

func TestLogMealDirectMatrixOverrideAndLinkPrecedence(t *testing.T) {
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer conn.Close()

	dbMu.Lock()
	origDB := db
	db = conn
	dbMu.Unlock()
	defer func() {
		dbMu.Lock()
		db = origDB
		dbMu.Unlock()
	}()
	configureDB(conn)

	// 1. Direct matrix override (no food_links) persists clamped values.
	lag, coup, visc := 15.0, 0.85, 0.52
	ts := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	mealID, err := LogMealWithFoodsForcingConfidenceAndMatrix(
		ts, "Low-Fat Cookie", 50, 0, 4, 25, 2, 65, 0, 0, "ai_estimate", nil,
		&foodlib.FoodMatrixSnapshot{
			SolidLagMin:    &lag,
			MatrixCoupling: &coup,
			Viscosity:      &visc,
			MatrixSource:   foodlib.MatrixSourceLLMNameOnly,
		},
	)
	if err != nil {
		t.Fatalf("LogMeal direct override failed: %v", err)
	}
	meal, err := GetMealByID(int(mealID))
	if err != nil {
		t.Fatalf("GetMealByID: %v", err)
	}
	if meal.SolidLagMin == nil || *meal.SolidLagMin != 15.0 {
		t.Fatalf("SolidLagMin = %v, want 15.0", meal.SolidLagMin)
	}
	if meal.MatrixCoupling == nil || *meal.MatrixCoupling > 0.15 {
		t.Fatalf("fat-free MatrixCoupling should clamp <= 0.15, got %v", meal.MatrixCoupling)
	}
	if meal.Viscosity == nil || *meal.Viscosity != 0.52 {
		t.Fatalf("Viscosity = %v, want 0.52", meal.Viscosity)
	}
	if meal.MatrixSource != foodlib.MatrixSourceLLMNameOnly {
		t.Fatalf("MatrixSource = %q, want %q", meal.MatrixSource, foodlib.MatrixSourceLLMNameOnly)
	}

	// 2. When food_links already supply matrix values, the link snapshot wins over override.
	store := foodlib.NewStore(conn)
	fLag, fCoup, fVisc := 30.0, 0.70, 0.60
	fSrc := foodlib.MatrixSourceLLMScan
	f, err := store.AddFood(foodlib.FoodUpsertRequest{
		Name: "Linked Pizza", Category: "Dinner", ServingDesc: "1 slice",
		CarbsG: 40, FatG: 14, ProteinG: 14, SugarG: 4, FiberG: 2,
		SolidLagMin: &fLag, MatrixCoupling: &fCoup, Viscosity: &fVisc, MatrixSource: &fSrc,
	})
	if err != nil {
		t.Fatalf("add food: %v", err)
	}
	mealID2, err := LogMealWithFoodsForcingConfidenceAndMatrix(
		ts.Add(time.Hour), "Linked Pizza", 40, 14, 14, 4, 2, 55, 0, 0, "verified_weighed",
		[]MealFoodLink{{FoodID: f.ID, Servings: 1}},
		&foodlib.FoodMatrixSnapshot{
			SolidLagMin: &lag, MatrixCoupling: &coup, Viscosity: &visc, MatrixSource: foodlib.MatrixSourceLLMNameOnly,
		},
	)
	if err != nil {
		t.Fatalf("LogMeal linked+override failed: %v", err)
	}
	meal2, err := GetMealByID(int(mealID2))
	if err != nil {
		t.Fatalf("GetMealByID 2: %v", err)
	}
	if meal2.SolidLagMin == nil || *meal2.SolidLagMin != 30.0 || meal2.MatrixSource != foodlib.MatrixSourceLLMScan {
		t.Fatalf("expected linked matrix to win: lag=%v src=%q", meal2.SolidLagMin, meal2.MatrixSource)
	}
}
