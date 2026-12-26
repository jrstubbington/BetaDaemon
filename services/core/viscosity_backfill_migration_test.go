package main

import (
	"math"
	"testing"
)

func TestApplyStaleLowViscosityBackfillMigration(t *testing.T) {
	setupTestDB(t)

	// Clear the marker inserted by setupTestDB -> InitDB so we can seed stale rows.
	if _, err := db.Exec(`DELETE FROM core_migrations WHERE name = ?`, staleLowViscosityBackfillMigrationID); err != nil {
		t.Fatalf("clear migration marker: %v", err)
	}

	if _, err := db.Exec(`
		INSERT INTO foods (id, name, category, physical_form, serving_desc, carbs_g, fat_g, protein_g, sugar_g, fiber_g, viscosity, matrix_source, ingredients_text)
		VALUES
			(1, 'Fruit Snacks', 'Uncategorized', 'solid', '1 pouch', 17.0, 0.0, 1.0, 10.0, 0.0, 0.15, 'llm_off', 'WHOLE FRUIT PUREE, APPLE JUICE FROM CONCENTRATE'),
			(2, 'Frosted Soft Sugar Cookies', 'Uncategorized', 'solid', '1 cookie', 25.0, 6.0, 1.0, 15.0, 0.0, 0.25, 'llm_off', 'Sugar, wheat flour'),
			(3, 'Diet Coke', 'Uncategorized', 'solid', '1 can', 0.0, 0.0, 0.0, 0.0, 0.0, 0.05, 'llm_off', 'CARBONATED WATER, CARAMEL COLOR'),
			(4, 'Truffles', 'Uncategorized', 'solid', '1 piece', 15.0, 18.0, 2.0, 12.0, 0.0, 0.60, 'llm_off', 'Cocoa butter, sugar'),
			(5, 'Custom Gel', 'Uncategorized', 'solid', '1 pack', 20.0, 0.0, 0.0, 18.0, 0.0, 0.15, 'manual', ''),
			(6, 'Mini Crackers', 'Uncategorized', 'solid', '13 crackers', 18.0, 8.0, 2.0, 3.0, 1.0, 0.20, 'llm_scan', 'WHEAT FLOUR, OIL')
	`); err != nil {
		t.Fatalf("seed foods: %v", err)
	}

	if _, err := db.Exec(`
		INSERT INTO meals (id, timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g, viscosity, matrix_source)
		VALUES
			(10, '2026-12-24 19:55:00Z', '1x Fruit Snacks', 17.0, 0.0, 1.0, 10.0, 0.0, 0.15, 'llm_off'),
			(11, '2026-12-23 04:46:00Z', '2x Frosted Soft Sugar Cookies', 50.0, 12.0, 2.0, 30.0, 0.0, 0.25, 'llm_off'),
			(12, '2026-12-21 03:25:00Z', '1x Fruit Snacks + 1x Truffles', 32.0, 18.0, 3.0, 22.0, 0.0, 0.45, 'mixed'),
			(13, '2026-12-24 20:00:00Z', '1x Custom Gel', 20.0, 0.0, 0.0, 18.0, 0.0, 0.15, 'manual'),
			(14, '2026-12-20 19:35:00Z', '1x Mini Crackers', 18.0, 8.0, 2.0, 3.0, 1.0, 0.20, 'llm_scan')
	`); err != nil {
		t.Fatalf("seed meals: %v", err)
	}

	if _, err := db.Exec(`
		INSERT INTO meal_food_links (meal_id, food_id, servings, viscosity, matrix_source)
		VALUES
			(10, 1, 1.0, 0.15, 'llm_off'),
			(11, 2, 2.0, 0.25, 'llm_off'),
			(12, 1, 1.0, 0.15, 'llm_off'),
			(12, 4, 1.0, 0.60, 'llm_off'),
			(13, 5, 1.0, 0.15, 'manual'),
			(14, 6, 1.0, 0.20, 'llm_scan')
	`); err != nil {
		t.Fatalf("seed meal_food_links: %v", err)
	}

	applyStaleLowViscosityBackfillMigration(db)

	assertFood := func(id int, wantV float64, wantF string) {
		t.Helper()
		var gotV float64
		var gotF string
		if err := db.QueryRow(`SELECT viscosity, physical_form FROM foods WHERE id = ?`, id).Scan(&gotV, &gotF); err != nil {
			t.Fatalf("query food %d: %v", id, err)
		}
		if math.Abs(gotV-wantV) > 1e-6 || gotF != wantF {
			t.Errorf("food %d = (%.2f, %q), want (%.2f, %q)", id, gotV, gotF, wantV, wantF)
		}
	}
	assertMealV := func(id int, wantV float64) {
		t.Helper()
		var gotV float64
		if err := db.QueryRow(`SELECT viscosity FROM meals WHERE id = ?`, id).Scan(&gotV); err != nil {
			t.Fatalf("query meal %d: %v", id, err)
		}
		if math.Abs(gotV-wantV) > 1e-6 {
			t.Errorf("meal %d viscosity = %.2f, want %.2f", id, gotV, wantV)
		}
	}
	assertLinkV := func(mealID, foodID int, wantV float64) {
		t.Helper()
		var gotV float64
		if err := db.QueryRow(`SELECT viscosity FROM meal_food_links WHERE meal_id = ? AND food_id = ?`, mealID, foodID).Scan(&gotV); err != nil {
			t.Fatalf("query link (%d,%d): %v", mealID, foodID, err)
		}
		if math.Abs(gotV-wantV) > 1e-6 {
			t.Errorf("link (%d,%d) viscosity = %.2f, want %.2f", mealID, foodID, gotV, wantV)
		}
	}

	assertFood(1, 0.32, "solid")
	assertFood(2, 0.55, "solid")
	assertFood(3, 0.05, "liquid")
	assertFood(4, 0.60, "solid")
	assertFood(5, 0.15, "solid") // manual override preserved
	assertFood(6, 0.32, "solid")

	assertLinkV(10, 1, 0.32)
	assertLinkV(11, 2, 0.55)
	assertLinkV(12, 1, 0.32)
	assertLinkV(12, 4, 0.60)
	assertLinkV(13, 5, 0.15)
	assertLinkV(14, 6, 0.32)

	assertMealV(10, 0.32)
	assertMealV(11, 0.55)
	// Multi-food: (18*0.32 + 35*0.60) / (18 + 35) = 26.76 / 53 = 0.5049 -> 0.50
	assertMealV(12, 0.50)
	assertMealV(13, 0.15)
	assertMealV(14, 0.32)

	// Idempotency: reset a row back to 0.15 and re-run; marker must skip it.
	if _, err := db.Exec(`UPDATE meals SET viscosity = 0.15 WHERE id = 10`); err != nil {
		t.Fatalf("reset meal: %v", err)
	}
	applyStaleLowViscosityBackfillMigration(db)
	assertMealV(10, 0.15)
}
