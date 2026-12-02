package main

import (
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"betadaemon/core/foodlib"
)

func insertTestPredictionAt(t *testing.T, createdAt time.Time, curve []float64) {
	t.Helper()
	b, err := json.Marshal(curve)
	if err != nil {
		t.Fatalf("marshal prediction curve: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO predictions (created_at, curve_json) VALUES (?, ?)`,
		createdAt.UTC().Format("2006-01-02 15:04:05"),
		string(b),
	); err != nil {
		t.Fatalf("insert prediction: %v", err)
	}
}

func constantPredictionCurve(bg float64, steps int) []float64 {
	c := make([]float64, steps)
	for i := range c {
		c[i] = bg
	}
	return c
}

func TestFoodCorrelations_EndToEndAndMealLinks(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)

	store := foodlib.NewStore(db)
	nova1 := 1
	nova4 := 4
	satLow := 1.0
	satMod := 8.0
	satHigh := 16.0
	add0 := 0
	add5 := 5
	nsA := "a"
	nsD := "d"

	oatFood, err := store.AddFood(foodlib.FoodUpsertRequest{
		Name:            "Rolled Oats",
		ServingDesc:     "1 cup",
		CarbsG:          40,
		FatG:            4,
		ProteinG:        6,
		SugarG:          1,
		FiberG:          5,
		GiTier:          "medium",
		NovaGroup:       &nova1,
		NutriscoreGrade: &nsA,
		SaturatedFatG:   &satLow,
		AdditivesCount:  &add0,
	})
	if err != nil {
		t.Fatalf("AddFood oats: %v", err)
	}

	pizzaFood, err := store.AddFood(foodlib.FoodUpsertRequest{
		Name:            "Ultra Frozen Pizza",
		ServingDesc:     "1 pizza",
		CarbsG:          80,
		FatG:            24,
		ProteinG:        25,
		SugarG:          8,
		FiberG:          3,
		GiTier:          "medium",
		NovaGroup:       &nova4,
		NutriscoreGrade: &nsD,
		SaturatedFatG:   &satHigh,
		AdditivesCount:  &add5,
	})
	if err != nil {
		t.Fatalf("AddFood pizza: %v", err)
	}

	cheeseFood, err := store.AddFood(foodlib.FoodUpsertRequest{
		Name:            "Cheese Toastie",
		ServingDesc:     "1 sandwich",
		CarbsG:          35,
		FatG:            14,
		ProteinG:        12,
		SugarG:          3,
		FiberG:          2,
		GiTier:          "medium",
		NovaGroup:       &nova4,
		NutriscoreGrade: &nsD,
		SaturatedFatG:   &satMod,
		AdditivesCount:  &add5,
	})
	if err != nil {
		t.Fatalf("AddFood cheese: %v", err)
	}

	handler := enableCORS(buildAPIMux())
	now := nowUTC().Truncate(time.Minute)

	// 1. Verify POST /api/log/meal and POST /api/log/execute persist meal_food_links
	logMealRec := doJSONRequest(t, handler, http.MethodPost, "/api/log/meal", map[string]any{
		"name":           "Morning Oats",
		"carbs_g":        40,
		"fat_g":          4,
		"protein_g":      6,
		"sugar_g":        1,
		"fiber_g":        5,
		"glycemic_index": 55,
		"food_links":     []map[string]any{{"food_id": oatFood.ID, "servings": 1.0}},
	})
	if logMealRec.Code != http.StatusOK {
		t.Fatalf("POST /api/log/meal = %d: %s", logMealRec.Code, logMealRec.Body.String())
	}

	execRec := doJSONRequest(t, handler, http.MethodPost, "/api/log/execute", map[string]any{
		"name":            "Quick Toastie",
		"carbs_g":         35,
		"fat_g":           14,
		"protein_g":       12,
		"sugar_g":         3,
		"fiber_g":         2,
		"glycemic_index":  55,
		"immediate_units": 3.0,
		"food_ids":        []int{cheeseFood.ID},
		"logbook_entry": map[string]any{
			"starting_bg": 120,
			"model_name":  "Stubbington-Padova",
		},
	})
	if execRec.Code != http.StatusOK {
		t.Fatalf("POST /api/log/execute = %d: %s", execRec.Code, execRec.Body.String())
	}

	var linkCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM meal_food_links`).Scan(&linkCount); err != nil {
		t.Fatalf("count meal_food_links: %v", err)
	}
	if linkCount != 2 {
		t.Fatalf("expected 2 meal_food_links rows from /api/log/meal and /api/log/execute, got %d", linkCount)
	}

	// Clean meals for clean controlled residual assertions
	_, _ = db.Exec(`DELETE FROM meal_food_links`)
	_, _ = db.Exec(`DELETE FROM meals`)

	// Seed 3 historical meals across 2 weeks with stored prediction curves (flat 120 mg/dL)
	// Meal A (10d ago): Rolled Oats (NOVA 1, SatFat 1g) -> 0-4h residual -10 mg/dL, 3-6h residual 0 mg/dL
	m1TS := now.Add(-10 * 24 * time.Hour)
	if _, err := LogMealWithFoods(m1TS, "Rolled Oats", 40, 4, 6, 1, 5, 55, []MealFoodLink{{FoodID: oatFood.ID, Servings: 1}}); err != nil {
		t.Fatalf("LogMealWithFoods m1: %v", err)
	}
	insertTestPredictionAt(t, m1TS, constantPredictionCurve(120.0, 75))
	_ = LogBGReading(m1TS.Add(1*time.Hour), 110.0, "cgm", "Flat")
	_ = LogBGReading(m1TS.Add(2*time.Hour), 110.0, "cgm", "Flat")
	_ = LogBGReading(m1TS.Add(4*time.Hour), 120.0, "cgm", "Flat")
	_ = LogBGReading(m1TS.Add(5*time.Hour), 120.0, "cgm", "Flat")

	// Meal B (9d ago): Cheese Toastie (NOVA 4, SatFat 8g) -> 0-4h residual +20 mg/dL, 3-6h residual +25 mg/dL
	m2TS := now.Add(-9 * 24 * time.Hour)
	if _, err := LogMealWithFoods(m2TS, "Cheese Toastie", 35, 14, 12, 3, 2, 55, []MealFoodLink{{FoodID: cheeseFood.ID, Servings: 1}}); err != nil {
		t.Fatalf("LogMealWithFoods m2: %v", err)
	}
	insertTestPredictionAt(t, m2TS, constantPredictionCurve(120.0, 75))
	_ = LogBGReading(m2TS.Add(2*time.Hour), 140.0, "cgm", "SingleUp")
	_ = LogBGReading(m2TS.Add(4*time.Hour), 140.0, "cgm", "Flat")
	_ = LogBGReading(m2TS.Add(5*time.Hour), 150.0, "cgm", "Flat")

	// Meal C (2d ago): Ultra Frozen Pizza (NOVA 4, SatFat 16g) -> 0-4h residual +40 mg/dL, 3-6h residual +55 mg/dL
	m3TS := now.Add(-2 * 24 * time.Hour)
	if _, err := LogMealWithFoods(m3TS, "Ultra Frozen Pizza", 80, 24, 25, 8, 3, 55, []MealFoodLink{{FoodID: pizzaFood.ID, Servings: 1}}); err != nil {
		t.Fatalf("LogMealWithFoods m3: %v", err)
	}
	insertTestPredictionAt(t, m3TS, constantPredictionCurve(120.0, 75))
	_ = LogBGReading(m3TS.Add(1*time.Hour), 150.0, "cgm", "SingleUp")
	_ = LogBGReading(m3TS.Add(2*time.Hour), 170.0, "cgm", "SingleUp")
	_ = LogBGReading(m3TS.Add(4*time.Hour), 160.0, "cgm", "Flat")
	_ = LogBGReading(m3TS.Add(5*time.Hour), 190.0, "cgm", "SingleUp")

	rec := doJSONRequest(t, handler, http.MethodGet, "/api/insights/food-correlations?days=90", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/insights/food-correlations = %d: %s", rec.Code, rec.Body.String())
	}

	var out FoodCorrelationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}

	if out.TotalMealsInWindow != 3 || out.LinkedMealsCount != 3 || out.EvaluatedMealsCount != 3 || out.ExcludedMealsCount != 0 {
		t.Fatalf("unexpected meal counters: %+v", out)
	}
	if len(out.SurpriseLeaderboard) != 3 {
		t.Fatalf("expected 3 foods on leaderboard, got %d", len(out.SurpriseLeaderboard))
	}
	if out.SurpriseLeaderboard[0].FoodName != "Ultra Frozen Pizza" || out.SurpriseLeaderboard[0].Direction != "harder" {
		t.Fatalf("expected Ultra Frozen Pizza ranked #1 hardest surprise, got %+v", out.SurpriseLeaderboard[0])
	}
	if math.Abs(out.SurpriseLeaderboard[0].MeanSurpriseMgDl-40.0) > 0.5 {
		t.Fatalf("expected Pizza mean surprise +40.0, got %.2f", out.SurpriseLeaderboard[0].MeanSurpriseMgDl)
	}

	// NOVA matrix: NOVA 1 should be negative (~-6.7), NOVA 4 should be positive (~+30)
	if out.NovaMatrix[0].MealCount != 1 || out.NovaMatrix[0].MeanResidualMgDl >= 0 {
		t.Fatalf("unexpected NOVA 1 bucket: %+v", out.NovaMatrix[0])
	}
	if out.NovaMatrix[3].MealCount != 2 || out.NovaMatrix[3].MeanResidualMgDl <= 20 {
		t.Fatalf("unexpected NOVA 4 bucket: %+v", out.NovaMatrix[3])
	}

	// Saturated fat correlation: 3 meals (1g->0, 8g->25, 16g->55) -> strong positive r
	if out.SaturatedFatImpact.SampleMeals != 3 {
		t.Fatalf("expected 3 saturated fat sample meals, got %d", out.SaturatedFatImpact.SampleMeals)
	}
	if out.SaturatedFatImpact.SatFatGramsR == nil || *out.SaturatedFatImpact.SatFatGramsR < 0.9 {
		t.Fatalf("expected strong positive sat_fat_grams_r, got %v", out.SaturatedFatImpact.SatFatGramsR)
	}

	// Diet-quality drift: 2 NOVA 4 meals out of 3 = 66.7%
	if out.DietQualityDrift.TotalTaggedMeals != 3 || math.Abs(out.DietQualityDrift.OverallNova4MealPct-66.7) > 0.5 {
		t.Fatalf("unexpected diet quality drift: %+v", out.DietQualityDrift)
	}
	if len(out.DietQualityDrift.Weekly) < 1 {
		t.Fatalf("expected weekly drift buckets, got 0")
	}
}

func TestFoodCorrelations_ExcludesOverlappingExclusionWindows(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)

	store := foodlib.NewStore(db)
	nova4 := 4
	satHigh := 18.0
	add4 := 4
	badSitePizza, err := store.AddFood(foodlib.FoodUpsertRequest{
		Name:           "Leaked Site Pizza",
		ServingDesc:    "1 slice",
		CarbsG:         50,
		FatG:           20,
		ProteinG:       15,
		SugarG:         4,
		FiberG:         2,
		GiTier:         "medium",
		NovaGroup:      &nova4,
		SaturatedFatG:  &satHigh,
		AdditivesCount: &add4,
	})
	if err != nil {
		t.Fatalf("AddFood: %v", err)
	}

	nova1 := 1
	satLow := 0.5
	add0 := 0
	cleanApple, err := store.AddFood(foodlib.FoodUpsertRequest{
		Name:           "Clean Apple",
		ServingDesc:    "1 medium",
		CarbsG:         25,
		FatG:           0.5,
		ProteinG:       0.5,
		SugarG:         19,
		FiberG:         4,
		GiTier:         "slow",
		NovaGroup:      &nova1,
		SaturatedFatG:  &satLow,
		AdditivesCount: &add0,
	})
	if err != nil {
		t.Fatalf("AddFood cleanApple: %v", err)
	}

	now := nowUTC().Truncate(time.Minute)

	// Meal 1 (3d ago): overlaps a site_leak window starting 2h after meal -> MUST BE EXCLUDED
	leakMealTS := now.Add(-3 * 24 * time.Hour)
	if _, err := LogMealWithFoods(leakMealTS, "Leaked Site Pizza", 50, 20, 15, 4, 2, 55, []MealFoodLink{{FoodID: badSitePizza.ID, Servings: 1}}); err != nil {
		t.Fatalf("LogMealWithFoods leakMeal: %v", err)
	}
	insertTestPredictionAt(t, leakMealTS, constantPredictionCurve(110.0, 75))
	_ = LogBGReading(leakMealTS.Add(2*time.Hour), 340.0, "cgm", "DoubleUp")
	_ = LogBGReading(leakMealTS.Add(4*time.Hour), 360.0, "cgm", "Flat")

	if _, err := CreateExclusionWindow(leakMealTS.Add(2*time.Hour), leakMealTS.Add(7*time.Hour), "site_leak", "Cannula kinked"); err != nil {
		t.Fatalf("CreateExclusionWindow: %v", err)
	}

	// Meal 2 (1d ago): completely outside any exclusion window
	cleanMealTS := now.Add(-24 * time.Hour)
	if _, err := LogMealWithFoods(cleanMealTS, "Clean Apple", 25, 0.5, 0.5, 19, 4, 37, []MealFoodLink{{FoodID: cleanApple.ID, Servings: 1}}); err != nil {
		t.Fatalf("LogMealWithFoods cleanMeal: %v", err)
	}
	insertTestPredictionAt(t, cleanMealTS, constantPredictionCurve(115.0, 75))
	_ = LogBGReading(cleanMealTS.Add(90*time.Minute), 120.0, "cgm", "Flat")

	handler := enableCORS(buildAPIMux())
	rec := doJSONRequest(t, handler, http.MethodGet, "/api/insights/food-correlations?days=90", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/insights/food-correlations = %d: %s", rec.Code, rec.Body.String())
	}

	var out FoodCorrelationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if out.ExcludedMealsCount != 1 {
		t.Fatalf("expected excluded_meals_count=1, got %d", out.ExcludedMealsCount)
	}
	if out.EvaluatedMealsCount != 1 {
		t.Fatalf("expected evaluated_meals_count=1, got %d", out.EvaluatedMealsCount)
	}
	for _, entry := range out.SurpriseLeaderboard {
		if entry.FoodID == badSitePizza.ID {
			t.Fatalf("excluded meal food %q leaked into surprise_leaderboard: %+v", entry.FoodName, entry)
		}
	}
	if out.NovaMatrix[3].MealCount != 0 {
		t.Fatalf("expected NOVA 4 bucket meal_count=0 after excluding failed-site meal, got %d", out.NovaMatrix[3].MealCount)
	}
	if out.SaturatedFatImpact.SampleMeals != 0 {
		t.Fatalf("expected 0 saturated-fat late samples after exclusion, got %d", out.SaturatedFatImpact.SampleMeals)
	}
}

func TestFoodCorrelations_EmptyAndSparseDataSafety(t *testing.T) {
	setupTestDB(t)
	invalidateOptCache()
	t.Cleanup(invalidateOptCache)

	handler := enableCORS(buildAPIMux())

	// 1. Completely empty DB must return HTTP 200 and clean valid JSON without NaN/Inf
	recEmpty := doJSONRequest(t, handler, http.MethodGet, "/api/insights/food-correlations?days=90", nil)
	if recEmpty.Code != http.StatusOK {
		t.Fatalf("empty DB GET = %d: %s", recEmpty.Code, recEmpty.Body.String())
	}
	bodyStr := recEmpty.Body.String()
	if strings.Contains(bodyStr, "NaN") || strings.Contains(bodyStr, "Inf") {
		t.Fatalf("unexpected NaN/Inf in JSON: %s", bodyStr)
	}
	var emptyOut FoodCorrelationsResponse
	if err := json.Unmarshal(recEmpty.Body.Bytes(), &emptyOut); err != nil {
		t.Fatalf("unmarshal empty response: %v", err)
	}
	if !emptyOut.SparseData || len(emptyOut.NovaMatrix) != 4 || len(emptyOut.SaturatedFatImpact.Buckets) != 3 || len(emptyOut.DietQualityDrift.NutriscoreDistribution) != 5 {
		t.Fatalf("unexpected empty response structure: %+v", emptyOut)
	}

	// 2. Sparse single fingerstick + null-metadata food must serialize cleanly with low_sample=true
	store := foodlib.NewStore(db)
	plainFood, err := store.AddFood(foodlib.FoodUpsertRequest{
		Name:        "Mystery Crackers",
		ServingDesc: "1 pack",
		CarbsG:      20,
		FatG:        5,
		ProteinG:    2,
		SugarG:      1,
		FiberG:      1,
	})
	if err != nil {
		t.Fatalf("AddFood: %v", err)
	}

	now := nowUTC().Truncate(time.Minute)
	mealTS := now.Add(-6 * time.Hour)
	if _, err := LogMealWithFoods(mealTS, "Mystery Crackers", 20, 5, 2, 1, 1, 55, []MealFoodLink{{FoodID: plainFood.ID, Servings: 1}}); err != nil {
		t.Fatalf("LogMealWithFoods: %v", err)
	}
	insertTestPredictionAt(t, mealTS, constantPredictionCurve(110.0, 75))
	// Only 1 fingerstick inside 0-4h
	_ = LogBGReading(mealTS.Add(2*time.Hour), 125.0, "fingerstick", "Manual")

	recSparse := doJSONRequest(t, handler, http.MethodGet, "/api/insights/food-correlations?days=90", nil)
	if recSparse.Code != http.StatusOK {
		t.Fatalf("sparse DB GET = %d: %s", recSparse.Code, recSparse.Body.String())
	}
	var sparseOut FoodCorrelationsResponse
	if err := json.Unmarshal(recSparse.Body.Bytes(), &sparseOut); err != nil {
		t.Fatalf("unmarshal sparse response: %v", err)
	}
	if !sparseOut.SparseData {
		t.Fatalf("expected sparse_data=true for 1-meal sample")
	}
	if len(sparseOut.SurpriseLeaderboard) != 1 || !sparseOut.SurpriseLeaderboard[0].LowSample {
		t.Fatalf("expected 1 low-sample leaderboard entry, got %+v", sparseOut.SurpriseLeaderboard)
	}
	if sparseOut.SaturatedFatImpact.SatFatGramsR != nil || sparseOut.SaturatedFatImpact.SatFatRatioR != nil {
		t.Fatalf("expected nil Pearson r on sparse/untagged data, got %+v", sparseOut.SaturatedFatImpact)
	}

	// 3. Invalid days parameter must return 400
	badRec := doJSONRequest(t, handler, http.MethodGet, "/api/insights/food-correlations?days=-5", nil)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for negative days, got %d", badRec.Code)
	}
}
