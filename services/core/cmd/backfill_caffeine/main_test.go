package main

import (
	"bytes"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func seedTestDB(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	conn, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open temp db: %v", err)
	}
	defer conn.Close()

	_, err = conn.Exec(`
		CREATE TABLE foods (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			caffeine_mg REAL NOT NULL DEFAULT 0.0
		);
		CREATE TABLE meals (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME NOT NULL,
			name TEXT NOT NULL,
			carbs_g REAL NOT NULL DEFAULT 0.0,
			caffeine_mg REAL NOT NULL DEFAULT 0.0
		);
		CREATE TABLE meal_food_links (
			meal_id INTEGER NOT NULL,
			food_id INTEGER NOT NULL,
			servings REAL NOT NULL DEFAULT 1.0
		);
	`)
	if err != nil {
		t.Fatalf("create tables: %v", err)
	}

	nowStr := time.Now().UTC().Format("2006-01-02 15:04:05")
	oldStr := time.Now().UTC().AddDate(0, 0, -45).Format("2006-01-02 15:04:05")

	_, err = conn.Exec(`
		INSERT INTO foods (id, name, caffeine_mg) VALUES
			(1, 'Coffee', 0.0),
			(2, 'Grande Iced Shaken Espresso', 0.0),
			(3, 'Diet Coke', 0.0),
			(4, 'Decaf Coffee', 0.0),
			(5, 'Custom Espresso', 95.0);
		INSERT INTO meals (id, timestamp, name, carbs_g, caffeine_mg) VALUES
			(10, ?, 'Coffee (1 serving)', 4.8, 0.0),
			(11, ?, 'Diet Coke 12oz', 0.0, 0.0),
			(12, ?, 'Custom Coffee', 0.0, 80.0),
			(13, ?, 'Turkey Sandwich', 35.0, 0.0),
			(14, ?, 'Coffee (1 serving)', 4.8, 0.0);
		INSERT INTO meal_food_links (meal_id, food_id, servings) VALUES (10, 1, 1.0);
	`, nowStr, nowStr, nowStr, nowStr, oldStr)
	if err != nil {
		t.Fatalf("seed rows: %v", err)
	}
	return dbPath
}

func TestBackfillCaffeineDryRunAndApply(t *testing.T) {
	dbPath := seedTestDB(t)

	// 1. Dry-run must report updates without mutating the DB.
	var dryOut bytes.Buffer
	repDry, err := run(cliOptions{DBPath: dbPath, DryRun: true, Days: 30}, &dryOut)
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if repDry.FoodsUpdated != 3 || repDry.MealsUpdated != 2 {
		t.Fatalf("dry-run counts = %+v, want FoodsUpdated=3 MealsUpdated=2", repDry)
	}

	conn, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer conn.Close()

	var foodCaff float64
	if err := conn.QueryRow(`SELECT caffeine_mg FROM foods WHERE id = 1`).Scan(&foodCaff); err != nil || foodCaff != 0 {
		t.Fatalf("dry-run mutated food 1 caffeine_mg to %.1f (err=%v)", foodCaff, err)
	}

	// 2. Apply mode updates matching foods and recent meals while preserving custom & decaf values.
	var applyOut bytes.Buffer
	repApply, err := run(cliOptions{DBPath: dbPath, DryRun: false, Days: 30}, &applyOut)
	if err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	if repApply.FoodsUpdated != 3 || repApply.MealsUpdated != 2 {
		t.Fatalf("apply counts = %+v, want FoodsUpdated=3 MealsUpdated=2", repApply)
	}

	checkFood := func(id int, want float64) {
		var got float64
		if err := conn.QueryRow(`SELECT caffeine_mg FROM foods WHERE id = ?`, id).Scan(&got); err != nil {
			t.Fatalf("query food %d: %v", id, err)
		}
		if got != want {
			t.Fatalf("food %d caffeine_mg = %.1f, want %.1f", id, got, want)
		}
	}
	checkMeal := func(id int, want float64) {
		var got float64
		if err := conn.QueryRow(`SELECT caffeine_mg FROM meals WHERE id = ?`, id).Scan(&got); err != nil {
			t.Fatalf("query meal %d: %v", id, err)
		}
		if got != want {
			t.Fatalf("meal %d caffeine_mg = %.1f, want %.1f", id, got, want)
		}
	}

	checkFood(1, 130) // Coffee -> 130 mg
	checkFood(2, 130) // Espresso -> 130 mg
	checkFood(3, 46)  // Diet Coke -> 46 mg
	checkFood(4, 0)   // Decaf -> stays 0
	checkFood(5, 95)  // Explicit custom value preserved

	checkMeal(10, 130) // Recent Coffee -> 130 mg
	checkMeal(11, 46)  // Recent Diet Coke -> 46 mg
	checkMeal(12, 80)  // Explicit custom meal value preserved
	checkMeal(13, 0)   // Non-caffeinated meal stays 0
	checkMeal(14, 0)   // Older than 30 days untouched
}
