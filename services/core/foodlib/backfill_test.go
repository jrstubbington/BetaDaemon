package foodlib

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func floatPtr(f float64) *float64 { return &f }

// seedScoringRows inserts rows representing the four provenance scenarios the
// backfill must distinguish: official OFF values, user-edited values, legacy
// values with no recorded source, and fully missing values.
func seedScoringRows(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`
		INSERT INTO foods (
			name, category, serving_desc, carbs_g, fat_g, protein_g, sugar_g, fiber_g,
			gi_tier, glycemic_index, serving_weight_g, nutriscore_grade, nutriscore_source,
			nova_group, nova_source, source, ingredients_text
		) VALUES
			('Official Cola', 'Beverages', '1 can', 40, 0, 0, 40, 0, 'rapid', 90, 355, 'e', 'off', 4, 'off', 'openfoodfacts', 'carbonated water, aspartame'),
			('Grandma Cookies', 'Snacks', '2 cookies', 22, 6, 2, 10, 1, 'medium', 55, 30, 'b', 'manual', NULL, NULL, 'manual', 'wheat flour, sugar, butter'),
			('Legacy Jasmine Rice', 'Uncategorized', '1 cup', 45, 0.5, 4, 0, 0, 'fast', 75, 158, 'c', NULL, NULL, NULL, 'manual', 'rice'),
			('Plain Oats', 'Breakfast', '1/2 cup', 28, 3, 5, 1, 4, 'medium', 55, 40, NULL, NULL, NULL, NULL, 'manual', 'rolled oats')`)
	if err != nil {
		t.Fatalf("seed scoring rows: %v", err)
	}
}

func TestEnsureSchema_AddsScoringColumnsToLegacyTable(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	_, err = db.Exec(`CREATE TABLE foods (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL UNIQUE,
		category TEXT NOT NULL DEFAULT 'Uncategorized',
		serving_desc TEXT NOT NULL,
		carbs_g REAL NOT NULL,
		fat_g REAL NOT NULL,
		protein_g REAL NOT NULL,
		sugar_g REAL NOT NULL,
		fiber_g REAL NOT NULL DEFAULT 0.0,
		gi_tier TEXT NOT NULL DEFAULT '',
		glycemic_index INTEGER NOT NULL DEFAULT 0
	)`)
	if err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	_, err = db.Exec(`INSERT INTO foods (name, category, serving_desc, carbs_g, fat_g, protein_g, sugar_g, fiber_g, gi_tier, glycemic_index)
		VALUES ('White Jasmine Rice', 'Uncategorized', '1 Cup', 45, 0.5, 4, 0, 0, 'fast', 75)`)
	if err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}

	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema (idempotent re-run): %v", err)
	}

	store := NewStore(db)
	items, err := store.ListFoods()
	if err != nil {
		t.Fatalf("ListFoods: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 item, got %d", len(items))
	}
	// Existing rows get physical_form='solid' via the column default and
	// both provenance columns stay NULL.
	if items[0].PhysicalForm != PhysicalFormSolid {
		t.Fatalf("legacy row physical_form = %q, want %q", items[0].PhysicalForm, PhysicalFormSolid)
	}
	if items[0].NutriscoreSource != "" || items[0].NovaSource != "" {
		t.Fatalf("legacy row sources must be NULL, got (%q, %q)", items[0].NutriscoreSource, items[0].NovaSource)
	}
}

func TestAddFood_AppliesComputedFallbackWithProvenance(t *testing.T) {
	store, _ := newTestStore(t)

	w := 250.0
	sat := 2.0
	sod := 800.0
	created, err := store.AddFood(FoodUpsertRequest{
		Name:            "Test Crackers",
		Category:        "Snacks",
		ServingDesc:     "1 pack",
		ServingWeightG:  &w,
		CarbsG:          50,
		FatG:            5,
		ProteinG:        5,
		SugarG:          10,
		FiberG:          2,
		SaturatedFatG:   &sat,
		SodiumMg:        &sod,
		GiTier:          "medium",
		GlycemicIndex:   55,
		IngredientsText: strPtr("wheat flour, maltodextrin, salt"),
	})
	if err != nil {
		t.Fatalf("AddFood: %v", err)
	}

	// Physical form classified from the name (head noun "crackers" -> solid).
	if created.PhysicalForm != PhysicalFormSolid {
		t.Fatalf("physical_form = %q, want solid", created.PhysicalForm)
	}
	// Nutri-Score computed from scaled macros INCLUDING sodium (320 mg/100g
	// -> 3 sodium points) with 'computed' provenance.
	if created.NutriscoreGrade != "c" || created.NutriscoreSource != NutriScoreSourceComputed {
		t.Fatalf("nutriscore = (%q, %q), want (c, computed)", created.NutriscoreGrade, created.NutriscoreSource)
	}
	if created.SodiumMg == nil || *created.SodiumMg != 800 {
		t.Fatalf("sodium_mg did not round-trip: %v", created.SodiumMg)
	}
	// NOVA computed from ingredients with 'computed_ingredients' provenance.
	if created.NovaGroup == nil || *created.NovaGroup != 4 || created.NovaSource != NovaSourceComputedIngredients {
		t.Fatalf("nova = (%v, %q), want (4, computed_ingredients)", created.NovaGroup, created.NovaSource)
	}

	// Round-trip through SQLite.
	fetched, err := store.GetFoodByID(created.ID)
	if err != nil {
		t.Fatalf("GetFoodByID: %v", err)
	}
	if fetched.PhysicalForm != PhysicalFormSolid ||
		fetched.NutriscoreGrade != "c" || fetched.NutriscoreSource != NutriScoreSourceComputed ||
		fetched.NovaGroup == nil || *fetched.NovaGroup != 4 || fetched.NovaSource != NovaSourceComputedIngredients ||
		fetched.SodiumMg == nil || *fetched.SodiumMg != 800 {
		t.Fatalf("scoring fields did not round-trip: %+v", fetched)
	}

	// A provided grade on an Open Food Facts scan save is recorded as 'off'.
	offFood, err := store.AddFood(FoodUpsertRequest{
		Name:            "Scanned Soda",
		Category:        "Beverages",
		ServingDesc:     "1 can",
		ServingWeightG:  floatPtr(355),
		CarbsG:          40,
		SugarG:          40,
		GiTier:          "rapid",
		GlycemicIndex:   90,
		Source:          strPtr("openfoodfacts"),
		NutriscoreGrade: strPtr("e"),
		NovaGroup:       intPtr(4),
	})
	if err != nil {
		t.Fatalf("AddFood (OFF): %v", err)
	}
	if offFood.NutriscoreGrade != "e" || offFood.NutriscoreSource != NutriScoreSourceOff {
		t.Fatalf("OFF grade provenance = (%q, %q), want (e, off)", offFood.NutriscoreGrade, offFood.NutriscoreSource)
	}
	if offFood.NovaGroup == nil || *offFood.NovaGroup != 4 || offFood.NovaSource != NovaSourceOff {
		t.Fatalf("OFF nova provenance = (%v, %q), want (4, off)", offFood.NovaGroup, offFood.NovaSource)
	}
	if offFood.PhysicalForm != PhysicalFormLiquid {
		t.Fatalf("scanned soda physical_form = %q, want liquid", offFood.PhysicalForm)
	}
}

func TestBackfillScores_PreservesProtectedValuesAndIsIdempotent(t *testing.T) {
	store, db := newTestStore(t)
	seedScoringRows(t, db)

	res1, err := store.BackfillScores()
	if err != nil {
		t.Fatalf("BackfillScores #1: %v", err)
	}

	// Plain Oats: missing grade computed (fiber-heavy profile -> a) and NOVA
	// derived from "rolled oats" (no markers -> 1).
	// Grandma Cookies: manual grade untouched; missing NOVA computed (sugar -> 2).
	// Legacy Jasmine Rice: legacy grade with NULL source untouched (never
	// overwrite existing grades); missing NOVA computed (rice -> 1).
	// Official Cola: fully protected (off/off), zero changes.
	if res1.TotalScanned != 4 {
		t.Fatalf("total_scanned = %d, want 4", res1.TotalScanned)
	}
	if res1.NutriScoresComputed != 1 {
		t.Fatalf("nutriscores_computed = %d, want 1 (only Plain Oats)", res1.NutriScoresComputed)
	}
	if res1.NovaGroupsComputed != 3 {
		t.Fatalf("nova_groups_computed = %d, want 3", res1.NovaGroupsComputed)
	}
	if res1.UpdatedCount != 3 {
		t.Fatalf("updated_count = %d, want 3", res1.UpdatedCount)
	}
	if res1.ProtectedCount != 2 {
		t.Fatalf("protected_count = %d, want 2 (Official Cola + Grandma Cookies)", res1.ProtectedCount)
	}

	foods, err := store.ListFoods()
	if err != nil {
		t.Fatalf("ListFoods: %v", err)
	}
	byName := map[string]FoodItem{}
	for _, f := range foods {
		byName[f.Name] = f
	}

	cola := byName["Official Cola"]
	if cola.NutriscoreGrade != "e" || cola.NutriscoreSource != NutriScoreSourceOff ||
		cola.NovaGroup == nil || *cola.NovaGroup != 4 || cola.NovaSource != NovaSourceOff {
		t.Fatalf("backfill must not touch official OFF values: %+v", cola)
	}
	cookies := byName["Grandma Cookies"]
	if cookies.NutriscoreGrade != "b" || cookies.NutriscoreSource != NutriScoreSourceManual {
		t.Fatalf("backfill must not touch manual grades: %+v", cookies)
	}
	if cookies.NovaGroup == nil || *cookies.NovaGroup != 2 || cookies.NovaSource != NovaSourceComputedIngredients {
		t.Fatalf("missing NOVA should be computed (sugar -> 2): %+v", cookies)
	}
	rice := byName["Legacy Jasmine Rice"]
	if rice.NutriscoreGrade != "c" || rice.NutriscoreSource != "" {
		t.Fatalf("backfill must not overwrite existing legacy grades: %+v", rice)
	}
	if rice.NovaGroup == nil || *rice.NovaGroup != 1 || rice.NovaSource != NovaSourceComputedIngredients {
		t.Fatalf("missing NOVA should be computed (rice -> 1): %+v", rice)
	}
	oats := byName["Plain Oats"]
	if oats.NutriscoreGrade != "a" || oats.NutriscoreSource != NutriScoreSourceComputed {
		t.Fatalf("missing grade should be computed with provenance: %+v", oats)
	}
	if oats.NovaGroup == nil || *oats.NovaGroup != 1 || oats.NovaSource != NovaSourceComputedIngredients {
		t.Fatalf("missing NOVA should be computed (rolled oats -> 1): %+v", oats)
	}

	// Second run must be a complete no-op.
	res2, err := store.BackfillScores()
	if err != nil {
		t.Fatalf("BackfillScores #2: %v", err)
	}
	if res2.UpdatedCount != 0 || len(res2.Diffs) != 0 {
		t.Fatalf("backfill is not idempotent: %+v", res2)
	}
}

func TestUpdateFood_ScoreHookRefreshesComputedAndProtectsOwned(t *testing.T) {
	store, db := newTestStore(t)
	seedScoringRows(t, db)

	// Run the backfill first so Plain Oats carries a computed grade.
	if _, err := store.BackfillScores(); err != nil {
		t.Fatalf("BackfillScores: %v", err)
	}
	foods, _ := store.ListFoods()
	byName := map[string]FoodItem{}
	for _, f := range foods {
		byName[f.Name] = f
	}
	oatsID := byName["Plain Oats"].ID
	colaID := byName["Official Cola"].ID
	cookiesID := byName["Grandma Cookies"].ID

	// 1. Legacy-style PUT with much worse macros on a 'computed' row: the
	//    grade must refresh against the new macros.
	sat := 5.0
	updated, err := store.UpdateFood(oatsID, FoodUpsertRequest{
		Name:          "Plain Oats",
		Category:      "Breakfast",
		ServingDesc:   "1/2 cup",
		CarbsG:        40,
		FatG:          10,
		ProteinG:      5,
		SugarG:        30,
		FiberG:        1,
		SaturatedFatG: &sat,
		GiTier:        "medium",
		GlycemicIndex: 55,
	})
	if err != nil {
		t.Fatalf("UpdateFood (oats): %v", err)
	}
	if updated.NutriscoreGrade != "e" || updated.NutriscoreSource != NutriScoreSourceComputed {
		t.Fatalf("computed grade should refresh to e, got (%q, %q)", updated.NutriscoreGrade, updated.NutriscoreSource)
	}

	// 2. Legacy-style PUT on an 'off' row: the official grade must survive.
	updated, err = store.UpdateFood(colaID, FoodUpsertRequest{
		Name:          "Official Cola",
		Category:      "Beverages",
		ServingDesc:   "1 can",
		CarbsG:        10,
		FatG:          0,
		ProteinG:      0,
		SugarG:        10,
		FiberG:        0,
		GiTier:        "rapid",
		GlycemicIndex: 90,
	})
	if err != nil {
		t.Fatalf("UpdateFood (cola): %v", err)
	}
	if updated.NutriscoreGrade != "e" || updated.NutriscoreSource != NutriScoreSourceOff {
		t.Fatalf("official OFF grade must survive updates, got (%q, %q)", updated.NutriscoreGrade, updated.NutriscoreSource)
	}
	if updated.NovaGroup == nil || *updated.NovaGroup != 4 || updated.NovaSource != NovaSourceOff {
		t.Fatalf("official OFF nova must survive updates: %+v", updated)
	}

	// 3. User edit supplying a new grade: recorded as 'manual'.
	updated, err = store.UpdateFood(cookiesID, FoodUpsertRequest{
		Name:            "Grandma Cookies",
		Category:        "Snacks",
		ServingDesc:     "2 cookies",
		CarbsG:          22,
		FatG:            6,
		ProteinG:        2,
		SugarG:          10,
		FiberG:          1,
		GiTier:          "medium",
		GlycemicIndex:   55,
		NutriscoreGrade: strPtr("a"),
	})
	if err != nil {
		t.Fatalf("UpdateFood (cookies): %v", err)
	}
	if updated.NutriscoreGrade != "a" || updated.NutriscoreSource != NutriScoreSourceManual {
		t.Fatalf("user-supplied grade should be recorded as manual, got (%q, %q)", updated.NutriscoreGrade, updated.NutriscoreSource)
	}
}

func TestBackfillScoresEndpoint(t *testing.T) {
	store, db := newTestStore(t)
	seedScoringRows(t, db)

	h := NewHandler(store, nil, nil)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	// POST runs the backfill and reports the summary.
	req := httptest.NewRequest(http.MethodPost, "/api/foodlib/backfill-scores", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST status=%d body=%s", rec.Code, rec.Body.String())
	}
	var res BackfillScoresResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode backfill response: %v", err)
	}
	if res.TotalScanned != 4 || res.UpdatedCount != 3 {
		t.Fatalf("unexpected backfill summary: %+v", res)
	}

	// Second POST is a no-op (idempotent).
	req2 := httptest.NewRequest(http.MethodPost, "/api/foodlib/backfill-scores", nil)
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("second POST status=%d", rec2.Code)
	}
	var res2 BackfillScoresResult
	if err := json.Unmarshal(rec2.Body.Bytes(), &res2); err != nil {
		t.Fatalf("decode second backfill response: %v", err)
	}
	if res2.UpdatedCount != 0 {
		t.Fatalf("second backfill run must update nothing, got %+v", res2)
	}

	// GET is not allowed.
	req3 := httptest.NewRequest(http.MethodGet, "/api/foodlib/backfill-scores", nil)
	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status=%d, want 405", rec3.Code)
	}

	// OPTIONS (CORS preflight) is allowed.
	req4 := httptest.NewRequest(http.MethodOptions, "/api/foodlib/backfill-scores", nil)
	rec4 := httptest.NewRecorder()
	mux.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusOK {
		t.Fatalf("OPTIONS status=%d, want 200", rec4.Code)
	}

	// Sanity: the route must not shadow or break the existing foods routes.
	req5 := httptest.NewRequest(http.MethodGet, "/api/foods", nil)
	rec5 := httptest.NewRecorder()
	mux.ServeHTTP(rec5, req5)
	if rec5.Code != http.StatusOK || !strings.Contains(rec5.Body.String(), "Official Cola") {
		t.Fatalf("GET /api/foods broken: status=%d", rec5.Code)
	}
}

func mustFoodByName(t *testing.T, store *Store, name string) FoodItem {
	t.Helper()
	foods, err := store.ListFoods()
	if err != nil {
		t.Fatalf("ListFoods: %v", err)
	}
	for _, f := range foods {
		if f.Name == name {
			return f
		}
	}
	t.Fatalf("food %q not found", name)
	return FoodItem{}
}

// TestBackfillScores_ScoresManualEntryFoodWithBlankScores is the production
// regression for the "No missing scores found (67 foods scanned)" symptom:
// a Manual Entry food (source='manual') with a full 287 g serving, complete
// macros + sodium, and NOVA-4 ingredients displayed "-" / "Unknown" for both
// Nutri-Score and NOVA because its blank scores carried 'manual' provenance
// and were treated as protected. Blank/"unknown"/zero scores must be treated
// as MISSING and scored, while valid 'off'/'manual' scores stay protected.
func TestBackfillScores_ScoresManualEntryFoodWithBlankScores(t *testing.T) {
	store, db := newTestStore(t)

	// Seed exactly the buggy production shape: a Manual Entry food with a
	// blank/"Unknown" grade and a zero NOVA group, both with 'manual'
	// provenance, despite full macros + sodium + a 287 g serving weight.
	_, err := db.Exec(`
		INSERT INTO foods (
			name, category, serving_desc, carbs_g, fat_g, protein_g, sugar_g, fiber_g,
			gi_tier, glycemic_index, serving_weight_g, saturated_fat_g, sodium_mg,
			ingredients_text, source, nutriscore_grade, nutriscore_source, nova_group, nova_source
		) VALUES (
			'Double-Double Burger', 'Uncategorized', '1 burger', 42, 31, 26, 9, 3,
			'medium', 55, 287, 12, 730,
			'beef, bun, Polysorbate 80, Sodium Stearoyl Lactylate', 'manual',
			'Unknown', 'manual', 0, 'manual')`)
	if err != nil {
		t.Fatalf("seed manual-entry row: %v", err)
	}
	// Protected control row: valid non-empty scores with 'manual'/'off'
	// provenance must never be touched.
	_, err = db.Exec(`
		INSERT INTO foods (
			name, category, serving_desc, carbs_g, fat_g, protein_g, sugar_g, fiber_g,
			gi_tier, glycemic_index, serving_weight_g, ingredients_text,
			source, nutriscore_grade, nutriscore_source, nova_group, nova_source
		) VALUES (
			'Grandma Cookies', 'Snacks', '2 cookies', 22, 6, 2, 10, 1,
			'medium', 55, 30, 'wheat flour, sugar, butter',
			'manual', 'b', 'manual', 2, 'off')`)
	if err != nil {
		t.Fatalf("seed protected row: %v", err)
	}

	// 1. Backfill must score the blank Manual Entry food.
	res, err := store.BackfillScores()
	if err != nil {
		t.Fatalf("BackfillScores: %v", err)
	}
	if res.TotalScanned != 2 {
		t.Fatalf("total_scanned = %d, want 2", res.TotalScanned)
	}
	if res.NutriScoresComputed != 1 || res.NovaGroupsComputed != 1 {
		t.Fatalf("expected the blank manual-entry food to be scored, got %+v", res)
	}
	if res.ProtectedCount != 1 {
		t.Fatalf("protected_count = %d, want 1 (only the valid-score control row)", res.ProtectedCount)
	}
	if res.UpdatedCount != 1 {
		t.Fatalf("updated_count = %d, want 1", res.UpdatedCount)
	}

	burger := mustFoodByName(t, store, "Double-Double Burger")
	if isMissingNutriScore(burger.NutriscoreGrade) {
		t.Fatalf("backfill must score the blank manual-entry grade: %+v", burger)
	}
	if burger.NutriscoreSource != NutriScoreSourceComputed {
		t.Fatalf("computed grade must carry 'computed' provenance, got %q", burger.NutriscoreSource)
	}
	if burger.NovaGroup == nil || *burger.NovaGroup != 4 {
		t.Fatalf("Polysorbate 80 / Sodium Stearoyl Lactylate must yield NOVA 4, got %v", burger.NovaGroup)
	}
	if burger.NovaSource != NovaSourceComputedIngredients {
		t.Fatalf("computed nova must carry 'computed_ingredients' provenance, got %q", burger.NovaSource)
	}

	// 2. Backfill is idempotent.
	res2, err := store.BackfillScores()
	if err != nil {
		t.Fatalf("BackfillScores #2: %v", err)
	}
	if res2.UpdatedCount != 0 || len(res2.Diffs) != 0 {
		t.Fatalf("second backfill run must update nothing, got %+v", res2)
	}

	// 3. The create/update hook must score blank "Unknown" submissions too.
	//    Reset the burger to the blank/manual state and re-save it through
	//    UpdateFood exactly like the edit form does (grade "Unknown",
	//    nova_group 0, both sources 'manual').
	_, err = db.Exec(`UPDATE foods SET nutriscore_grade = NULL, nutriscore_source = 'manual', nova_group = NULL, nova_source = 'manual' WHERE name = 'Double-Double Burger'`)
	if err != nil {
		t.Fatalf("reset manual-entry row: %v", err)
	}
	updated, err := store.UpdateFood(burger.ID, FoodUpsertRequest{
		Name:             "Double-Double Burger",
		Category:         "Uncategorized",
		ServingDesc:      "1 burger",
		ServingWeightG:   floatPtr(287),
		CarbsG:           42,
		FatG:             31,
		ProteinG:         26,
		SugarG:           9,
		FiberG:           3,
		SaturatedFatG:    floatPtr(12),
		SodiumMg:         floatPtr(730),
		IngredientsText:  strPtr("beef, bun, Polysorbate 80, Sodium Stearoyl Lactylate"),
		GiTier:           "medium",
		GlycemicIndex:    55,
		NutriscoreGrade:  strPtr("Unknown"),
		NovaGroup:        intPtr(0),
		NutriscoreSource: strPtr("manual"),
		NovaSource:       strPtr("manual"),
	})
	if err != nil {
		t.Fatalf("UpdateFood (manual-entry blank scores): %v", err)
	}
	if isMissingNutriScore(updated.NutriscoreGrade) || updated.NutriscoreSource != NutriScoreSourceComputed {
		t.Fatalf("update hook must score blank/Unknown grades, got (%q, %q)", updated.NutriscoreGrade, updated.NutriscoreSource)
	}
	if updated.NovaGroup == nil || *updated.NovaGroup != 4 || updated.NovaSource != NovaSourceComputedIngredients {
		t.Fatalf("update hook must compute NOVA 4, got (%v, %q)", updated.NovaGroup, updated.NovaSource)
	}

	// 3b. The create hook normalizes the same way: a Manual Entry save with
	//     "unknown"/blank grade and nova_group 0 is scored immediately.
	created, err := store.AddFood(FoodUpsertRequest{
		Name:             "Double-Double Burger Jr",
		Category:         "Uncategorized",
		ServingDesc:      "1 small burger",
		ServingWeightG:   floatPtr(287),
		CarbsG:           42,
		FatG:             31,
		ProteinG:         26,
		SugarG:           9,
		FiberG:           3,
		SaturatedFatG:    floatPtr(12),
		SodiumMg:         floatPtr(730),
		IngredientsText:  strPtr("beef, bun, Polysorbate 80, Sodium Stearoyl Lactylate"),
		GiTier:           "medium",
		GlycemicIndex:    55,
		Source:           strPtr("manual"),
		NutriscoreGrade:  strPtr("unknown"),
		NovaGroup:        intPtr(0),
		NutriscoreSource: strPtr("manual"),
		NovaSource:       strPtr("manual"),
	})
	if err != nil {
		t.Fatalf("AddFood (manual-entry blank scores): %v", err)
	}
	if isMissingNutriScore(created.NutriscoreGrade) || created.NutriscoreSource != NutriScoreSourceComputed {
		t.Fatalf("create hook must score blank/unknown grades, got (%q, %q)", created.NutriscoreGrade, created.NutriscoreSource)
	}
	if created.NovaGroup == nil || *created.NovaGroup != 4 || created.NovaSource != NovaSourceComputedIngredients {
		t.Fatalf("create hook must compute NOVA 4, got (%v, %q)", created.NovaGroup, created.NovaSource)
	}

	// 4. Valid 'off'/'manual' scores survive both the update hook and the
	//    backfill.
	cookies := mustFoodByName(t, store, "Grandma Cookies")
	updatedCookies, err := store.UpdateFood(cookies.ID, FoodUpsertRequest{
		Name:          "Grandma Cookies",
		Category:      "Snacks",
		ServingDesc:   "2 cookies",
		CarbsG:        22,
		FatG:          6,
		ProteinG:      2,
		SugarG:        10,
		FiberG:        1,
		GiTier:        "medium",
		GlycemicIndex: 55,
	})
	if err != nil {
		t.Fatalf("UpdateFood (cookies): %v", err)
	}
	if updatedCookies.NutriscoreGrade != "b" || updatedCookies.NutriscoreSource != NutriScoreSourceManual {
		t.Fatalf("valid manual grade must be preserved, got (%q, %q)", updatedCookies.NutriscoreGrade, updatedCookies.NutriscoreSource)
	}
	if updatedCookies.NovaGroup == nil || *updatedCookies.NovaGroup != 2 || updatedCookies.NovaSource != NovaSourceOff {
		t.Fatalf("valid OFF nova must be preserved, got (%v, %q)", updatedCookies.NovaGroup, updatedCookies.NovaSource)
	}
	if _, err := store.BackfillScores(); err != nil {
		t.Fatalf("BackfillScores #3: %v", err)
	}
	cookies = mustFoodByName(t, store, "Grandma Cookies")
	if cookies.NutriscoreGrade != "b" || cookies.NutriscoreSource != NutriScoreSourceManual ||
		cookies.NovaGroup == nil || *cookies.NovaGroup != 2 || cookies.NovaSource != NovaSourceOff {
		t.Fatalf("backfill must preserve valid off/manual scores: %+v", cookies)
	}
}
