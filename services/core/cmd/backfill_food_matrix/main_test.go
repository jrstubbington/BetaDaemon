package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"betadaemon/core/foodlib"
)

func setupLegacyTestDB(t *testing.T, withAdhocDuplicate bool) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	conn, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	defer conn.Close()

	if err := foodlib.EnsureSchema(conn); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	_, err = conn.Exec(`CREATE TABLE meals (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		name TEXT NOT NULL DEFAULT '',
		carbs_g REAL NOT NULL DEFAULT 0,
		fat_g REAL NOT NULL DEFAULT 0,
		protein_g REAL NOT NULL DEFAULT 0,
		sugar_g REAL NOT NULL DEFAULT 0,
		fiber_g REAL NOT NULL DEFAULT 0,
		glycemic_index INTEGER NOT NULL DEFAULT 0
	)`)
	if err != nil {
		t.Fatalf("create meals: %v", err)
	}
	_, err = conn.Exec(`CREATE TABLE meal_food_links (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		meal_id INTEGER NOT NULL,
		food_id INTEGER NOT NULL,
		servings REAL NOT NULL DEFAULT 1.0
	)`)
	if err != nil {
		t.Fatalf("create meal_food_links: %v", err)
	}
	if err := foodlib.EnsureMealMatrixSchema(conn); err != nil {
		t.Fatalf("EnsureMealMatrixSchema: %v", err)
	}

	// Food 1: has OFF ingredients, missing matrix -> should enrich as llm_off
	_, err = conn.Exec(`INSERT INTO foods (id, name, category, serving_desc, carbs_g, fat_g, protein_g, sugar_g, fiber_g, source, ingredients_text)
		VALUES (1, 'Cheese Pizza', 'Dinner', '1 slice', 38, 12, 14, 4, 2, 'openfoodfacts', 'Enriched flour, mozzarella cheese, tomato sauce')`)
	if err != nil {
		t.Fatalf("insert food 1: %v", err)
	}
	// Food 2: manual override already present -> must never be overwritten
	_, err = conn.Exec(`INSERT INTO foods (id, name, category, serving_desc, carbs_g, fat_g, protein_g, sugar_g, fiber_g, solid_lag_min, matrix_coupling, viscosity, matrix_source)
		VALUES (2, 'Orange Juice', 'Drink', '1 cup', 26, 0, 1, 22, 0, 0, 0.05, 0.05, 'manual')`)
	if err != nil {
		t.Fatalf("insert food 2: %v", err)
	}
	// Food 3: no ingredients -> should enrich as llm_name_only
	_, err = conn.Exec(`INSERT INTO foods (id, name, category, serving_desc, carbs_g, fat_g, protein_g, sugar_g, fiber_g, source)
		VALUES (3, 'Peanut Butter Crackers', 'Snack', '1 pack', 25, 8, 5, 4, 1, 'manual')`)
	if err != nil {
		t.Fatalf("insert food 3: %v", err)
	}

	// Meal 1: linked to Food 1 + Food 2 (1 slice pizza + 1 cup OJ)
	_, err = conn.Exec(`INSERT INTO meals (id, timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g)
		VALUES (1, '2026-12-07T20:48:00Z', 'Pizza + OJ', 64, 12, 15, 26, 2)`)
	if err != nil {
		t.Fatalf("insert meal 1: %v", err)
	}
	_, err = conn.Exec(`INSERT INTO meal_food_links (meal_id, food_id, servings) VALUES (1, 1, 1.0), (1, 2, 1.0)`)
	if err != nil {
		t.Fatalf("insert links: %v", err)
	}

	// Meal 2 (+ optional duplicate Meal 3): unlinked ad-hoc meal
	_, err = conn.Exec(`INSERT INTO meals (id, timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g)
		VALUES (2, '2026-12-06T12:00:00Z', 'Homemade Burrito', 55, 18, 22, 3, 6)`)
	if err != nil {
		t.Fatalf("insert meal 2: %v", err)
	}
	if withAdhocDuplicate {
		_, err = conn.Exec(`INSERT INTO meals (id, timestamp, name, carbs_g, fat_g, protein_g, sugar_g, fiber_g)
			VALUES (3, '2026-12-07T12:00:00Z', 'Homemade Burrito', 55, 18, 22, 3, 6)`)
		if err != nil {
			t.Fatalf("insert meal 3: %v", err)
		}
	}

	return dbPath
}

func mockMatrixVLMServer(t *testing.T, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		resp := map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": `{"solid_lag_min": 32.5, "matrix_coupling": 0.85, "viscosity": 0.55, "rationale": "Baked starch and melted fat matrix."}`,
				},
			}},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestBackfillDryRunDoesNotMutateDB(t *testing.T) {
	dbPath := setupLegacyTestDB(t, false)
	before, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat before: %v", err)
	}

	var calls atomic.Int32
	srv := mockMatrixVLMServer(t, &calls)
	vlm := foodlib.NewVLMClient(foodlib.VLMConfig{BaseURL: srv.URL, Model: "test-model", APIKey: "k"})

	var out bytes.Buffer
	sum, err := runBackfill(context.Background(), options{
		DBPath: dbPath,
		DryRun: true,
	}, vlm, &out)
	if err != nil {
		t.Fatalf("dry-run error: %v", err)
	}

	after, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat after: %v", err)
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("dry-run modified DB file")
	}
	if sum.FoodsEnriched != 2 || sum.LinksUpdated != 2 || sum.LinkedMealsUpdated != 1 || sum.AdhocMealsUpdated != 1 {
		t.Fatalf("unexpected dry-run counts: %+v\n%s", sum, out.String())
	}
	if calls.Load() != 3 {
		t.Fatalf("expected 3 LLM calls in dry-run (2 foods + 1 adhoc meal), got %d", calls.Load())
	}

	// Verify DB rows still have NULL matrix on Food 1 and Meal 1.
	conn, _ := sql.Open("sqlite3", dbPath)
	defer conn.Close()
	var lag sql.NullFloat64
	_ = conn.QueryRow(`SELECT solid_lag_min FROM foods WHERE id = 1`).Scan(&lag)
	if lag.Valid {
		t.Fatalf("dry-run mutated foods row 1")
	}
}

func TestBackfillApplyIdempotentAndDedupsAdhoc(t *testing.T) {
	dbPath := setupLegacyTestDB(t, true)
	var calls atomic.Int32
	srv := mockMatrixVLMServer(t, &calls)
	vlm := foodlib.NewVLMClient(foodlib.VLMConfig{BaseURL: srv.URL, Model: "test-model", APIKey: "k"})

	var out1 bytes.Buffer
	sum1, err := runBackfill(context.Background(), options{
		DBPath: dbPath,
		DryRun: false,
	}, vlm, &out1)
	if err != nil {
		t.Fatalf("apply run 1: %v", err)
	}
	// Food 1 (llm_off), Food 3 (llm_name_only), Meal 2 (adhoc) = 3 LLM calls; Meal 3 hits dedup cache!
	if sum1.LLMCalls != 3 || sum1.AdhocCacheHits != 1 || sum1.AdhocMealsUpdated != 2 || sum1.LinkedMealsUpdated != 1 || sum1.LinksUpdated != 2 {
		t.Fatalf("unexpected run 1 summary: %+v\n%s", sum1, out1.String())
	}

	conn, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer conn.Close()

	// Manual food 2 must remain 0 / 0.05 / 'manual'.
	var f2Lag float64
	var f2Src string
	if err := conn.QueryRow(`SELECT solid_lag_min, matrix_source FROM foods WHERE id = 2`).Scan(&f2Lag, &f2Src); err != nil {
		t.Fatalf("query food 2: %v", err)
	}
	if f2Lag != 0 || f2Src != "manual" {
		t.Fatalf("manual food 2 altered: lag=%.2f src=%q", f2Lag, f2Src)
	}

	// Linked meal 1 should hold macro-weighted aggregate of Food 1 (64g macro weight, lag=32.5)
	// and Food 2 (27g macro weight, lag=0.0) -> (32.5*64 + 0*27) / 91 = 22.857 -> 22.9 min, source 'mixed'.
	var m1Lag float64
	var m1Src string
	if err := conn.QueryRow(`SELECT solid_lag_min, matrix_source FROM meals WHERE id = 1`).Scan(&m1Lag, &m1Src); err != nil {
		t.Fatalf("query meal 1: %v", err)
	}
	if m1Lag < 22.5 || m1Lag > 23.2 || m1Src != "mixed" {
		t.Fatalf("unexpected linked meal 1 snapshot: lag=%.2f src=%q", m1Lag, m1Src)
	}

	// Run 2: completely idempotent, 0 LLM calls, 0 updates.
	calls.Store(0)
	var out2 bytes.Buffer
	sum2, err := runBackfill(context.Background(), options{
		DBPath: dbPath,
		DryRun: false,
	}, vlm, &out2)
	if err != nil {
		t.Fatalf("apply run 2: %v", err)
	}
	if sum2.LLMCalls != 0 || sum2.FoodsEnriched != 0 || sum2.LinksUpdated != 0 || sum2.LinkedMealsUpdated != 0 || sum2.AdhocMealsUpdated != 0 {
		t.Fatalf("second run not idempotent: %+v\n%s", sum2, out2.String())
	}
}

func TestBackfillSkipsBlankNameAdhocAndDilutesUntaggedLinkedSolid(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hygiene.db")
	conn, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer conn.Close()
	if err := foodlib.EnsureSchema(conn); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	_, _ = conn.Exec(`CREATE TABLE meals (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL,
		name TEXT NOT NULL DEFAULT '',
		carbs_g REAL NOT NULL DEFAULT 0,
		fat_g REAL NOT NULL DEFAULT 0,
		protein_g REAL NOT NULL DEFAULT 0,
		sugar_g REAL NOT NULL DEFAULT 0,
		fiber_g REAL NOT NULL DEFAULT 0,
		glycemic_index INTEGER NOT NULL DEFAULT 0
	)`)
	_, _ = conn.Exec(`CREATE TABLE meal_food_links (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		meal_id INTEGER NOT NULL,
		food_id INTEGER NOT NULL,
		servings REAL NOT NULL DEFAULT 1.0
	)`)
	if err := foodlib.EnsureMealMatrixSchema(conn); err != nil {
		t.Fatalf("EnsureMealMatrixSchema: %v", err)
	}

	// Blank-name and "Unnamed Meal" ad-hoc meals with no ingredients -> must skip LLM.
	if _, err := conn.Exec(`INSERT INTO meals (id, timestamp, name, carbs_g, fat_g, protein_g) VALUES
		(1, '2026-05-25T15:38:00Z', '', 118, 63, 41),
		(2, '2026-05-26T12:00:00Z', 'Unnamed Meal', 50, 20, 15)`); err != nil {
		t.Fatalf("insert blank meals: %v", err)
	}

	// Food 1: manual with NULL matrix (untagged solid); Food 2: manual tagged liquid (v=0.05).
	if _, err := conn.Exec(`INSERT INTO foods (id, name, category, serving_desc, carbs_g, fat_g, protein_g, sugar_g, physical_form, matrix_source)
		VALUES (1, 'Crunch Berries', 'Breakfast', '1 cup', 70, 10, 10, 40, 'solid', 'manual')`); err != nil {
		t.Fatalf("insert food 1: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO foods (id, name, category, serving_desc, carbs_g, fat_g, protein_g, sugar_g, physical_form, solid_lag_min, matrix_coupling, viscosity, matrix_source)
		VALUES (2, 'Reduced Fat Milk', 'Drink', '1 cup', 16, 5, 8, 12, 'liquid', 0, 0.05, 0.05, 'manual')`); err != nil {
		t.Fatalf("insert food 2: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO meals (id, timestamp, name, carbs_g, fat_g, protein_g) VALUES
		(3, '2026-12-28T22:41:00Z', 'Crunch Berries + Milk', 86, 15, 18)`); err != nil {
		t.Fatalf("insert meal 3: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO meal_food_links (meal_id, food_id, servings) VALUES (3, 1, 1.0), (3, 2, 1.0)`); err != nil {
		t.Fatalf("insert links: %v", err)
	}

	var calls atomic.Int32
	srv := mockMatrixVLMServer(t, &calls)
	vlm := foodlib.NewVLMClient(foodlib.VLMConfig{BaseURL: srv.URL, Model: "test-model", APIKey: "k"})

	var out bytes.Buffer
	sum, err := runBackfill(context.Background(), options{DBPath: dbPath, DryRun: false}, vlm, &out)
	if err != nil {
		t.Fatalf("runBackfill: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 LLM calls (blank ad-hoc skipped, foods manual), got %d\n%s", calls.Load(), out.String())
	}
	if sum.LinkedMealsUpdated != 1 || sum.AdhocMealsUpdated != 0 {
		t.Fatalf("unexpected summary: %+v\n%s", sum, out.String())
	}

	// Blank meals remain NULL / ''.
	for _, id := range []int{1, 2} {
		var visc sql.NullFloat64
		var src sql.NullString
		_ = conn.QueryRow(`SELECT viscosity, matrix_source FROM meals WHERE id = ?`, id).Scan(&visc, &src)
		if visc.Valid || src.String != "" {
			t.Fatalf("blank ad-hoc meal #%d should remain NULL/'', got visc=%v src=%q", id, visc, src.String)
		}
	}

	// Linked meal 3 must dilute milk (29g * 0.05) with untagged solid (90g * 0.55) -> ~0.43, NOT 0.05.
	var m3Visc float64
	_ = conn.QueryRow(`SELECT viscosity FROM meals WHERE id = 3`).Scan(&m3Visc)
	if m3Visc < 0.40 || m3Visc > 0.46 {
		t.Fatalf("linked meal 3 viscosity = %.2f, want ~0.43 (diluted by untagged solid)", m3Visc)
	}
}
