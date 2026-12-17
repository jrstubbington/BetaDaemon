package main

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"betadaemon/pkg/dbschema"
)

func TestMealSourceConfidencePersistenceAndValidation(t *testing.T) {
	setupTestDB(t)
	handler := enableCORS(buildAPIMux())

	// 1. Default omitted source_confidence -> verified_weighed
	rec := doJSONRequest(t, handler, http.MethodPost, "/api/log/meal", map[string]any{
		"name":     "Weighed Oatmeal",
		"carbs_g":  45,
		"fat_g":    5,
		"protein_g": 8,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/log/meal default status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// 2. Explicit ai_estimate via /api/log/meal
	rec = doJSONRequest(t, handler, http.MethodPost, "/api/log/meal", map[string]any{
		"name":              "Restaurant Burrito Bowl",
		"carbs_g":           68,
		"fat_g":             22,
		"protein_g":         35,
		"fiber_g":           9,
		"source_confidence": dbschema.MealSourceAIEstimate,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/log/meal ai_estimate status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// 3. Explicit chain_menu_api via /api/log/execute
	rec = doJSONRequest(t, handler, http.MethodPost, "/api/log/execute", map[string]any{
		"name":              "Chipotle Salad",
		"carbs_g":           40,
		"fat_g":             18,
		"protein_g":         32,
		"source_confidence": dbschema.MealSourceChainMenuAPI,
		"delivery_mode":     "split_bolus",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/log/execute chain_menu_api status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// 4. Reject invalid source_confidence
	rec = doJSONRequest(t, handler, http.MethodPost, "/api/log/meal", map[string]any{
		"name":              "Bad Confidence",
		"carbs_g":           30,
		"source_confidence": "random_guess",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid source_confidence, got %d", rec.Code)
	}

	meals, err := GetMeals()
	if err != nil {
		t.Fatalf("GetMeals: %v", err)
	}
	byName := make(map[string]Meal)
	for _, m := range meals {
		byName[m.Name] = m
	}
	if byName["Weighed Oatmeal"].SourceConfidence != dbschema.MealSourceVerifiedWeighed {
		t.Errorf("Weighed Oatmeal source_confidence = %q, want %q", byName["Weighed Oatmeal"].SourceConfidence, dbschema.MealSourceVerifiedWeighed)
	}
	if byName["Restaurant Burrito Bowl"].SourceConfidence != dbschema.MealSourceAIEstimate {
		t.Errorf("Restaurant Burrito Bowl source_confidence = %q, want %q", byName["Restaurant Burrito Bowl"].SourceConfidence, dbschema.MealSourceAIEstimate)
	}
	if byName["Chipotle Salad"].SourceConfidence != dbschema.MealSourceChainMenuAPI {
		t.Errorf("Chipotle Salad source_confidence = %q, want %q", byName["Chipotle Salad"].SourceConfidence, dbschema.MealSourceChainMenuAPI)
	}

	// 5. Update source_confidence via PATCH /api/meals/{id}
	aiMeal := byName["Restaurant Burrito Bowl"]
	rec = doJSONRequest(t, handler, http.MethodPatch, fmt.Sprintf("/api/meals/%d", aiMeal.ID), map[string]any{
		"source_confidence": dbschema.MealSourceVerifiedWeighed,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/meals/%d status = %d, body = %s", aiMeal.ID, rec.Code, rec.Body.String())
	}
	updated, err := GetMealByID(aiMeal.ID)
	if err != nil {
		t.Fatalf("GetMealByID: %v", err)
	}
	if updated.SourceConfidence != dbschema.MealSourceVerifiedWeighed {
		t.Errorf("updated source_confidence = %q, want %q", updated.SourceConfidence, dbschema.MealSourceVerifiedWeighed)
	}
}

func TestFetchCalibrationHistoryExcludesAIEstimateMeals(t *testing.T) {
	setupTestDB(t)
	now := time.Now().UTC().Truncate(5 * time.Minute)

	// Seed recent 5d window with dense CGM + boluses, but ONLY ai_estimate meals.
	for i := 0; i < 150; i++ {
		ts := now.Add(-time.Duration(i*5) * time.Minute)
		if err := LogBGReading(ts, 115.0, "cgm", "Flat"); err != nil {
			t.Fatalf("LogBGReading recent: %v", err)
		}
	}
	for i := 1; i <= 6; i++ {
		ts := now.Add(-time.Duration(i*120) * time.Minute)
		if _, err := LogInsulinWithDurationID(ts, 4.0, "rapid", 0); err != nil {
			t.Fatalf("LogInsulin recent: %v", err)
		}
		if _, err := LogMealWithFoodsForcingAndConfidence(ts, "AI Lunch", 50, 15, 20, 5, 3, 55, 0, 0, dbschema.MealSourceAIEstimate, nil); err != nil {
			t.Fatalf("LogMeal ai_estimate recent: %v", err)
		}
	}

	// Seed an older historical window (20d ago) with verified_weighed meals.
	histEnd := now.Add(-20 * 24 * time.Hour)
	for i := 0; i < 240; i++ {
		ts := histEnd.Add(-time.Duration(i*5) * time.Minute)
		if err := LogBGReading(ts, 120.0, "cgm", "Flat"); err != nil {
			t.Fatalf("LogBGReading historical: %v", err)
		}
	}
	for day := 0; day < 4; day++ {
		dayBase := histEnd.Add(-time.Duration(day*24+2) * time.Hour)
		for m := 0; m < 3; m++ {
			ts := dayBase.Add(-time.Duration(m*4) * time.Hour)
			if _, err := LogInsulinWithDurationID(ts, 4.5, "rapid", 0); err != nil {
				t.Fatalf("LogInsulin historical: %v", err)
			}
			if _, err := LogMealWithFoodsForcingAndConfidence(ts, "Weighed Meal", 55, 10, 22, 4, 5, 50, 0, 0, dbschema.MealSourceVerifiedWeighed, nil); err != nil {
				t.Fatalf("LogMeal verified historical: %v", err)
			}
		}
	}

	_, label, isRecent, err := FetchCalibrationHistory(5)
	if err != nil {
		t.Fatalf("FetchCalibrationHistory: %v", err)
	}
	if isRecent {
		t.Fatalf("expected recent window containing only ai_estimate meals to be rejected; got isRecent=true label=%q", label)
	}
}
