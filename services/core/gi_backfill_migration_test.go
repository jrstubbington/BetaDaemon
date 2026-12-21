package main

import (
	"testing"
)

func TestApplyStaleLowGIBackfillMigration(t *testing.T) {
	setupTestDB(t)

	// Clear the migration marker written by setupTestDB -> InitDB so we can seed
	// stale pre-fix rows and verify the migration upgrades only the wrong ones.
	if _, err := db.Exec(`DELETE FROM core_migrations WHERE name = ?`, staleLowGIBackfillMigrationID); err != nil {
		t.Fatalf("clear migration marker: %v", err)
	}

	// Seed foods:
	// - Blue Machine (needs ingredients_text to classify as fast smoothie)
	// - Apple (genuine whole fruit -> stays 37)
	// - Black Beans (genuine legume -> stays 37)
	// - Simple Chicken Parmesan (high fat mixed meal -> upgrades 22 -> 55)
	if _, err := db.Exec(`
		INSERT INTO foods (name, serving_desc, carbs_g, fat_g, protein_g, sugar_g, fiber_g, gi_tier, glycemic_index, ingredients_text)
		VALUES
			('Blue Machine', '1 bottle', 62.0, 0.0, 1.0, 53.0, 6.0, 'slow', 37, 'apple juice from concentrate, banana puree, blueberry puree, blackberry puree, chicory root fiber'),
			('Apple', '1 medium', 25.0, 0.5, 0.5, 19.0, 4.0, 'slow', 37, 'apple'),
			('Black Beans', '1/2 cup', 20.0, 0.5, 7.0, 0.5, 7.0, 'slow', 37, 'black beans'),
			('Simple Chicken Parmesan', '1 entree', 59.0, 32.0, 48.0, 7.0, 2.0, 'very_slow', 22, '')
	`); err != nil {
		t.Fatalf("seed foods: %v", err)
	}

	// Seed meals (note Blue Machine has empty meal ingredients_text and must pull from foods via name match).
	if _, err := db.Exec(`
		INSERT INTO meals (timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index, ingredients_text)
		VALUES
			('2026-12-17 17:09:39Z', '2x Crunch Berries', 68.0, 4.0, 4.0, 34.0, 2.0, 37, ''),
			('2026-12-17 21:27:02Z', '1x Blue Machine', 62.0, 0.0, 1.0, 53.0, 6.0, 37, ''),
			('2026-12-21 01:33:39Z', '1x Simple Chicken Parmesan', 59.0, 32.0, 48.0, 7.0, 2.0, 22, ''),
			('2026-12-17 12:00:00Z', 'Apple', 25.0, 0.5, 0.5, 19.0, 4.0, 37, ''),
			('2026-12-17 13:00:00Z', 'Black Beans', 20.0, 0.5, 7.0, 0.5, 7.0, 37, '')
	`); err != nil {
		t.Fatalf("seed meals: %v", err)
	}

	applyStaleLowGIBackfillMigration(db)

	assertMealGI := func(name string, want int) {
		t.Helper()
		var got int
		if err := db.QueryRow(`SELECT glycemic_index FROM meals WHERE name = ?`, name).Scan(&got); err != nil {
			t.Fatalf("query meal %q: %v", name, err)
		}
		if got != want {
			t.Errorf("meal %q GI = %d, want %d", name, got, want)
		}
	}
	assertFoodGI := func(name string, wantGI int, wantTier string) {
		t.Helper()
		var gotGI int
		var gotTier string
		if err := db.QueryRow(`SELECT glycemic_index, gi_tier FROM foods WHERE name = ?`, name).Scan(&gotGI, &gotTier); err != nil {
			t.Fatalf("query food %q: %v", name, err)
		}
		if gotGI != wantGI || gotTier != wantTier {
			t.Errorf("food %q = (%d, %q), want (%d, %q)", name, gotGI, gotTier, wantGI, wantTier)
		}
	}

	assertFoodGI("Blue Machine", 75, "fast")
	assertFoodGI("Simple Chicken Parmesan", 55, "medium")
	assertFoodGI("Apple", 37, "slow")
	assertFoodGI("Black Beans", 37, "slow")

	assertMealGI("2x Crunch Berries", 75)
	assertMealGI("1x Blue Machine", 75)
	assertMealGI("1x Simple Chicken Parmesan", 55)
	assertMealGI("Apple", 37)
	assertMealGI("Black Beans", 37)

	// Idempotency: manually set a row back to 37 and re-run; marker must skip it.
	if _, err := db.Exec(`UPDATE meals SET glycemic_index = 37 WHERE name = '2x Crunch Berries'`); err != nil {
		t.Fatalf("reset test meal: %v", err)
	}
	applyStaleLowGIBackfillMigration(db)
	assertMealGI("2x Crunch Berries", 37)
}
