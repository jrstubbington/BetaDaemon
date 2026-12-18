package main

import (
	"database/sql"
	"math"
	"testing"
	"time"
)

func TestQueryHistoryBucketRangeLegacyMealsSchemaFallback(t *testing.T) {
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer conn.Close()

	// Legacy schema missing caffeine_mg, alcohol_grams, and source_confidence.
	stmts := []string{
		`CREATE TABLE bg_readings (id INTEGER PRIMARY KEY, timestamp DATETIME NOT NULL, value_mgdl REAL NOT NULL, trend TEXT, source TEXT NOT NULL DEFAULT 'cgm')`,
		`CREATE TABLE meals (id INTEGER PRIMARY KEY, timestamp DATETIME NOT NULL, carbs_g REAL NOT NULL, fat_g REAL NOT NULL, protein_g REAL NOT NULL, sugar_g REAL NOT NULL, name TEXT NOT NULL DEFAULT '', fiber_g REAL NOT NULL DEFAULT 0, glycemic_index INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE insulin_doses (id INTEGER PRIMARY KEY, timestamp DATETIME NOT NULL, units REAL NOT NULL, type TEXT NOT NULL DEFAULT 'rapid', duration_minutes INTEGER NOT NULL DEFAULT 0, extended_group_id TEXT, source TEXT)`,
		`CREATE TABLE basal_rates (id INTEGER PRIMARY KEY, timestamp DATETIME NOT NULL, rate_u_hr REAL NOT NULL)`,
		`CREATE TABLE activity_data (id INTEGER PRIMARY KEY, timestamp DATETIME NOT NULL, steps INTEGER NOT NULL DEFAULT 0)`,
	}
	for _, s := range stmts {
		if _, err := conn.Exec(s); err != nil {
			t.Fatalf("exec %q: %v", s, err)
		}
	}

	bStart := time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC)
	bEnd := bStart.Add(5 * time.Minute)
	if _, err := conn.Exec(
		`INSERT INTO meals (timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g, glycemic_index) VALUES (?, 'Legacy Donut', 44, 22, 6, 20, 2, 75)`,
		bStart.Add(2*time.Minute).Format(time.RFC3339),
	); err != nil {
		t.Fatalf("insert meal: %v", err)
	}

	lastMeal := bStart.Add(-6 * time.Hour)
	step := queryHistoryBucketRange(conn, bStart, bEnd, &lastMeal)
	if math.Abs(step.CarbsG-44.0) > 1e-6 || math.Abs(step.FatG-22.0) > 1e-6 ||
		math.Abs(step.ProteinG-6.0) > 1e-6 || math.Abs(step.SugarsG-20.0) > 1e-6 ||
		math.Abs(step.FiberG-2.0) > 1e-6 || math.Abs(step.GlycemicIndex-75.0) > 1e-6 {
		t.Fatalf("unexpected macros from legacy schema fallback: %+v", step)
	}
}
