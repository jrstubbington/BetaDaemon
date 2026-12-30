package main

import (
	"math"
	"testing"
	"time"

	"betadaemon/core/foodlib"
)

func TestQueryHistoryBucketRange_MatrixHygiene(t *testing.T) {
	setupTestDB(t)

	t1 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	tsStr := t1.Format("2006-01-02 15:04:05")

	// 1. Same-bucket untagged solid meal (70C) + tagged liquid meal (14C, v=0.05) must dilute toward 0.55.
	if _, err := db.Exec(`INSERT INTO meals (timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index, source_confidence)
		VALUES (?, 'Crunch Berries', 70, 6, 6, 40, 2, 75, 'verified_weighed')`, tsStr); err != nil {
		t.Fatalf("insert untagged solid: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO meals (timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index, source_confidence, viscosity, matrix_source)
		VALUES (?, 'Reduced Fat Milk', 14, 5, 9, 12, 0, 55, 'verified_weighed', 0.05, 'llm_off')`, tsStr); err != nil {
		t.Fatalf("insert tagged milk: %v", err)
	}
	lastMeal := t1
	stepMixed := queryHistoryBucketRange(db, t1, t1.Add(5*time.Minute), &lastMeal)
	wantMixed := (14.0*0.05 + 70.0*foodlib.NeutralSolidViscosity) / 84.0
	if math.Abs(stepMixed.MealViscosity-wantMixed) > 1e-6 {
		t.Fatalf("same-bucket mixed viscosity = %.6f, want %.6f", stepMixed.MealViscosity, wantMixed)
	}
	if stepMixed.MealMatrixSource != "llm_off" {
		t.Fatalf("same-bucket mixed source = %q, want llm_off", stepMixed.MealMatrixSource)
	}

	// 2. Untagged meal linked exclusively to physical_form='liquid' resolves form_default 0.15.
	t2 := t1.Add(2 * time.Hour)
	ts2 := t2.Format("2006-01-02 15:04:05")
	resF, err := db.Exec(`INSERT INTO foods (name, serving_desc, carbs_g, fat_g, protein_g, sugar_g, category, physical_form, glycemic_index)
		VALUES ('Old Fashioned', '1 drink', 10, 0, 0, 10, 'Drink', 'liquid', 65)`)
	if err != nil {
		t.Fatalf("insert liquid food: %v", err)
	}
	foodID, _ := resF.LastInsertId()
	resM, err := db.Exec(`INSERT INTO meals (timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index, source_confidence)
		VALUES (?, 'Old Fashioned', 10, 0, 0, 10, 0, 65, 'verified_weighed')`, ts2)
	if err != nil {
		t.Fatalf("insert untagged liquid meal: %v", err)
	}
	mealID, _ := resM.LastInsertId()
	if _, err := db.Exec(`INSERT INTO meal_food_links (meal_id, food_id, servings) VALUES (?, ?, 1.0)`, mealID, foodID); err != nil {
		t.Fatalf("insert link: %v", err)
	}

	stepLiq := queryHistoryBucketRange(db, t2, t2.Add(5*time.Minute), &lastMeal)
	if math.Abs(stepLiq.MealViscosity-foodlib.DefaultLiquidViscosity) > 1e-9 {
		t.Fatalf("untagged liquid meal viscosity = %.4f, want %.2f", stepLiq.MealViscosity, foodlib.DefaultLiquidViscosity)
	}
	if stepLiq.MealMatrixSource != foodlib.MatrixSourceFormDefault {
		t.Fatalf("untagged liquid meal source = %q, want %q", stepLiq.MealMatrixSource, foodlib.MatrixSourceFormDefault)
	}
}
