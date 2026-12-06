package foodlib

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

// newSingleConnTestStore returns a store over an in-memory SQLite database
// restricted to one pooled connection. A single-connection pool surfaces the
// nested-read/transaction deadlocks that a multi-connection pool can hide.
func newSingleConnTestStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open in-memory sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return NewStore(db), db
}

// newFileTestStore returns a store over a file-backed database with an
// unrestricted connection pool, for multi-connection coverage.
func newFileTestStore(t *testing.T) (*Store, *sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "foods_test.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open file-backed sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return NewStore(db), db, path
}

func countPortions(t *testing.T, db *sql.DB, foodID int) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM food_portions WHERE food_id = ?`, foodID).Scan(&n); err != nil {
		t.Fatalf("count portions for food %d: %v", foodID, err)
	}
	return n
}

func countFoods(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM foods`).Scan(&n); err != nil {
		t.Fatalf("count foods: %v", err)
	}
	return n
}

// rawServingMetadata reads the stored serving_count/serving_unit columns
// directly, bypassing all store read paths, to prove inference is a
// projection that never persists.
func rawServingMetadata(t *testing.T, db *sql.DB, foodID int) (sql.NullFloat64, sql.NullString) {
	t.Helper()
	var c sql.NullFloat64
	var u sql.NullString
	if err := db.QueryRow(`SELECT serving_count, serving_unit FROM foods WHERE id = ?`, foodID).Scan(&c, &u); err != nil {
		t.Fatalf("raw serving metadata for food %d: %v", foodID, err)
	}
	return c, u
}

func foodColumnInfo(t *testing.T, db *sql.DB, table, column string) (found, notNull, hasDefault bool) {
	t.Helper()
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		t.Fatalf("pragma table_info(%s): %v", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, colType string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notnull, &dflt, &pk); err != nil {
			t.Fatalf("scan table_info row: %v", err)
		}
		if strings.EqualFold(name, column) {
			return true, notnull != 0, dflt.Valid
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate table_info: %v", err)
	}
	return false, false, false
}

func sqliteObjectExists(t *testing.T, db *sql.DB, typ, name string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = ? AND name = ?`, typ, name).Scan(&n); err != nil {
		t.Fatalf("sqlite_master lookup %s/%s: %v", typ, name, err)
	}
	return n > 0
}

func TestEnsureSchema_PortionsMigrationIdempotent(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	// Simulate a pre-feature foods table (same shape as the legacy fixture
	// in handlers_test.go) and seed a row that must survive byte-for-byte.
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

	// Run twice to prove idempotency and partial-application recovery.
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema #1: %v", err)
	}
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema #2: %v", err)
	}

	// New foods columns: present, nullable, and without defaults.
	for _, col := range []string{"serving_count", "serving_unit"} {
		found, notNull, hasDefault := foodColumnInfo(t, db, "foods", col)
		if !found {
			t.Fatalf("foods.%s column missing after migration", col)
		}
		if notNull {
			t.Fatalf("foods.%s must be nullable", col)
		}
		if hasDefault {
			t.Fatalf("foods.%s must have no default", col)
		}
	}

	// Child table FK must reference foods with ON DELETE CASCADE.
	fkRows, err := db.Query(`PRAGMA foreign_key_list(food_portions)`)
	if err != nil {
		t.Fatalf("foreign_key_list: %v", err)
	}
	var sawCascade bool
	for fkRows.Next() {
		var id, seq int
		var table, from, to, onUpdate, onDelete, match string
		if err := fkRows.Scan(&id, &seq, &table, &from, &to, &onUpdate, &onDelete, &match); err != nil {
			t.Fatalf("scan foreign_key_list row: %v", err)
		}
		if table == "foods" && strings.EqualFold(onDelete, "CASCADE") {
			sawCascade = true
		}
	}
	if err := fkRows.Err(); err != nil {
		t.Fatalf("iterate foreign_key_list: %v", err)
	}
	fkRows.Close()
	if !sawCascade {
		t.Fatalf("food_portions FK to foods must declare ON DELETE CASCADE")
	}

	// Index and trigger exist.
	if !sqliteObjectExists(t, db, "index", "idx_food_portions_food_sort") {
		t.Fatalf("idx_food_portions_food_sort missing")
	}
	if !sqliteObjectExists(t, db, "trigger", "trg_foods_delete_portions") {
		t.Fatalf("trg_foods_delete_portions missing")
	}

	// The migration must not flip connection-wide foreign-key enforcement.
	var fkEnabled int
	if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&fkEnabled); err != nil {
		t.Fatalf("read pragma foreign_keys: %v", err)
	}
	if fkEnabled != 0 {
		t.Fatalf("migration must not enable shared foreign_keys enforcement, got %d", fkEnabled)
	}

	// Legacy row preserved: same ID, macros, and metadata.
	var id int
	var name, category, servingDesc, giTier string
	var carbs, fat, protein, sugar, fiber float64
	var gi int
	err = db.QueryRow(`SELECT id, name, category, serving_desc, carbs_g, fat_g, protein_g, sugar_g, fiber_g, gi_tier, glycemic_index
		FROM foods WHERE name = 'White Jasmine Rice'`).Scan(&id, &name, &category, &servingDesc, &carbs, &fat, &protein, &sugar, &fiber, &giTier, &gi)
	if err != nil {
		t.Fatalf("load legacy row: %v", err)
	}
	if id != 1 || name != "White Jasmine Rice" || category != "Uncategorized" || servingDesc != "1 Cup" ||
		carbs != 45 || fat != 0.5 || protein != 4 || sugar != 0 || fiber != 0 || giTier != "fast" || gi != 75 {
		t.Fatalf("legacy row mutated by migration: id=%d name=%q carbs=%v gi=%d", id, name, carbs, gi)
	}

	// Fresh databases (no pre-existing foods table) install everything too.
	fresh, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open fresh sqlite: %v", err)
	}
	defer fresh.Close()
	if err := EnsureSchema(fresh); err != nil {
		t.Fatalf("EnsureSchema fresh: %v", err)
	}
	if !sqliteObjectExists(t, fresh, "table", "food_portions") {
		t.Fatalf("food_portions missing on fresh DB")
	}
}

func fullRollsRequest() FoodUpsertRequest {
	return FoodUpsertRequest{
		Name:          "Dinner rolls",
		Category:      "Bread",
		ServingDesc:   "6 rolls (90g)",
		CarbsG:        30,
		FatG:          3,
		ProteinG:      6,
		SugarG:        2,
		FiberG:        1,
		GiTier:        "medium",
		GlycemicIndex: 55,
	}
}

func TestFoodPortions_StoreCRUD(t *testing.T) {
	store, db := newSingleConnTestStore(t)

	w45 := 45.0
	w135 := 135.0
	req := fullRollsRequest()
	req.Barcode = strPtr("1234567890")
	req.Portions = &[]FoodPortionUpsertRequest{
		{Label: "Small", Multiplier: 0.5, WeightG: &w45, SortOrder: 0},
		{Label: "Large", Multiplier: 1.5, WeightG: &w135, SortOrder: 1},
	}

	created, err := store.AddFood(req)
	if err != nil {
		t.Fatalf("AddFood with portions: %v", err)
	}
	if len(created.Portions) != 2 {
		t.Fatalf("expected 2 created portions, got %+v", created.Portions)
	}
	small, large := created.Portions[0], created.Portions[1]
	if small.Label != "Small" || small.Multiplier != 0.5 || small.WeightG == nil || *small.WeightG != 45 || small.SortOrder != 0 {
		t.Fatalf("unexpected Small portion: %+v", small)
	}
	if large.Label != "Large" || large.Multiplier != 1.5 || large.WeightG == nil || *large.WeightG != 135 {
		t.Fatalf("unexpected Large portion: %+v", large)
	}
	if small.ID == 0 || large.ID == 0 || small.FoodID != created.ID || large.FoodID != created.ID {
		t.Fatalf("portion IDs/food_id not populated: %+v", created.Portions)
	}

	// Single-food read hydration.
	fetched, err := store.GetFoodByID(created.ID)
	if err != nil {
		t.Fatalf("GetFoodByID: %v", err)
	}
	if len(fetched.Portions) != 2 || fetched.Portions[0].ID != small.ID || fetched.Portions[1].ID != large.ID {
		t.Fatalf("GetFoodByID portions not hydrated in order: %+v", fetched.Portions)
	}

	// List read hydration (batched child query).
	list, err := store.ListFoods()
	if err != nil {
		t.Fatalf("ListFoods: %v", err)
	}
	if len(list) != 1 || len(list[0].Portions) != 2 || list[0].Portions[0].ID != small.ID {
		t.Fatalf("ListFoods portions not hydrated: %+v", list)
	}

	// Barcode read hydration.
	bc, err := store.FindByBarcode("123-456 7890") // normalization strips separators
	if err != nil || bc == nil {
		t.Fatalf("FindByBarcode: %v %v", bc, err)
	}
	if len(bc.Portions) != 2 || bc.Portions[1].ID != large.ID {
		t.Fatalf("FindByBarcode portions not hydrated: %+v", bc.Portions)
	}

	// Replacement document: retain Large (ID stable, weight cleared to
	// NULL), drop Small, add Medium. Order derives from sort_order.
	update := fullRollsRequest()
	update.Portions = &[]FoodPortionUpsertRequest{
		{ID: large.ID, Label: "Large", Multiplier: 2, SortOrder: 1},
		{Label: "Medium", Multiplier: 1, SortOrder: 0},
	}
	updated, err := store.UpdateFood(created.ID, update)
	if err != nil {
		t.Fatalf("UpdateFood replacement: %v", err)
	}
	if len(updated.Portions) != 2 {
		t.Fatalf("expected 2 portions after replacement, got %+v", updated.Portions)
	}
	medium, largeAfter := updated.Portions[0], updated.Portions[1]
	if medium.Label != "Medium" || medium.ID == 0 || medium.Multiplier != 1 {
		t.Fatalf("unexpected Medium portion: %+v", medium)
	}
	if largeAfter.ID != large.ID {
		t.Fatalf("retained portion ID changed: old=%d new=%d", large.ID, largeAfter.ID)
	}
	if largeAfter.Multiplier != 2 || largeAfter.WeightG != nil {
		t.Fatalf("retained portion not updated in place: %+v", largeAfter)
	}
	if countPortions(t, db, created.ID) != 2 {
		t.Fatalf("expected 2 stored portions after replacement")
	}

	// Legacy PUT omitting portions preserves the collection.
	legacy := fullRollsRequest()
	legacy.CarbsG = 31
	preserved, err := store.UpdateFood(created.ID, legacy)
	if err != nil {
		t.Fatalf("legacy UpdateFood: %v", err)
	}
	if preserved.CarbsG != 31 || len(preserved.Portions) != 2 || preserved.Portions[0].ID != medium.ID {
		t.Fatalf("omitted portions not preserved: %+v", preserved.Portions)
	}

	// Explicit null portions also preserves the collection.
	nullPortions := fullRollsRequest()
	nullPortions.CarbsG = 32
	preserved2, err := store.UpdateFood(created.ID, nullPortions)
	if err != nil {
		t.Fatalf("null portions UpdateFood: %v", err)
	}
	if len(preserved2.Portions) != 2 {
		t.Fatalf("null portions not preserved: %+v", preserved2.Portions)
	}

	// Explicit empty array removes all portions.
	empty := []FoodPortionUpsertRequest{}
	clearReq := fullRollsRequest()
	clearReq.Portions = &empty
	cleared, err := store.UpdateFood(created.ID, clearReq)
	if err != nil {
		t.Fatalf("clear portions UpdateFood: %v", err)
	}
	if cleared.Portions == nil || len(cleared.Portions) != 0 {
		t.Fatalf("expected non-nil empty portions, got %+v", cleared.Portions)
	}
	if countPortions(t, db, created.ID) != 0 {
		t.Fatalf("portions not deleted by empty array")
	}

	// JSON contract: portions is always a non-null array.
	blob, err := json.Marshal(cleared)
	if err != nil {
		t.Fatalf("marshal cleared food: %v", err)
	}
	if !strings.Contains(string(blob), `"portions":[]`) {
		t.Fatalf("expected \"portions\":[] in JSON, got %s", blob)
	}

	// Default sort order is zero; ties resolve deterministically by ID.
	tieReq := fullRollsRequest()
	tieReq.Name = "Tied rolls"
	tieReq.Portions = &[]FoodPortionUpsertRequest{
		{Label: "First", Multiplier: 1},
		{Label: "Second", Multiplier: 2},
	}
	tied, err := store.AddFood(tieReq)
	if err != nil {
		t.Fatalf("AddFood tie: %v", err)
	}
	if tied.Portions[0].SortOrder != 0 || tied.Portions[1].SortOrder != 0 {
		t.Fatalf("default sort order must be zero: %+v", tied.Portions)
	}
	if tied.Portions[0].Label != "First" || tied.Portions[1].Label != "Second" {
		t.Fatalf("same sort_order must tie-break by ID: %+v", tied.Portions)
	}
}

func TestFoodPortions_ValidationAndRollback(t *testing.T) {
	store, db := newSingleConnTestStore(t)

	foodA, err := store.AddFood(func() FoodUpsertRequest {
		r := fullRollsRequest()
		r.Name = "Food A"
		r.Portions = &[]FoodPortionUpsertRequest{{Label: "A portion", Multiplier: 1}}
		return r
	}())
	if err != nil {
		t.Fatalf("seed food A: %v", err)
	}
	portionA := foodA.Portions[0]

	foodB, err := store.AddFood(func() FoodUpsertRequest {
		r := fullRollsRequest()
		r.Name = "Food B"
		r.CarbsG = 10
		r.Portions = &[]FoodPortionUpsertRequest{{Label: "B portion", Multiplier: 1}}
		return r
	}())
	if err != nil {
		t.Fatalf("seed food B: %v", err)
	}
	portionB := foodB.Portions[0]

	zero := 0.0
	neg := -1.0
	invalidCollections := []struct {
		name     string
		portions []FoodPortionUpsertRequest
	}{
		{"zero multiplier", []FoodPortionUpsertRequest{{Label: "X", Multiplier: 0}}},
		{"negative multiplier", []FoodPortionUpsertRequest{{Label: "X", Multiplier: -1}}},
		{"NaN multiplier", []FoodPortionUpsertRequest{{Label: "X", Multiplier: math.NaN()}}},
		{"infinite multiplier", []FoodPortionUpsertRequest{{Label: "X", Multiplier: math.Inf(1)}}},
		{"zero weight", []FoodPortionUpsertRequest{{Label: "X", Multiplier: 1, WeightG: &zero}}},
		{"negative weight", []FoodPortionUpsertRequest{{Label: "X", Multiplier: 1, WeightG: &neg}}},
		{"NaN weight", []FoodPortionUpsertRequest{{Label: "X", Multiplier: 1, WeightG: ptrFloat(math.NaN())}}},
		{"empty label", []FoodPortionUpsertRequest{{Label: "   ", Multiplier: 1}}},
		{"overlong label", []FoodPortionUpsertRequest{{Label: strings.Repeat("a", 81), Multiplier: 1}}},
		{"control character label", []FoodPortionUpsertRequest{{Label: "bad\x00label", Multiplier: 1}}},
		{"duplicate case-folded labels", []FoodPortionUpsertRequest{{Label: "Small", Multiplier: 1}, {Label: "sMaLL", Multiplier: 2}}},
		{"negative sort order", []FoodPortionUpsertRequest{{Label: "X", Multiplier: 1, SortOrder: -1}}},
		{"cross-food portion id", []FoodPortionUpsertRequest{{ID: portionA.ID, Label: "Stolen", Multiplier: 1}}},
		{"nonexistent portion id", []FoodPortionUpsertRequest{{ID: 999999, Label: "Ghost", Multiplier: 1}}},
		{"repeated portion id", []FoodPortionUpsertRequest{{ID: portionB.ID, Label: "One", Multiplier: 1}, {ID: portionB.ID, Label: "Two", Multiplier: 2}}},
	}
	for _, tc := range invalidCollections {
		req := fullRollsRequest()
		req.Name = "Food B renamed"
		req.CarbsG = 99
		req.Portions = &tc.portions
		_, err := store.UpdateFood(foodB.ID, req)
		var invErr *ErrInvalidFoodInput
		if err == nil || !errors.As(err, &invErr) {
			t.Fatalf("%s: expected ErrInvalidFoodInput, got %v", tc.name, err)
		}
		// Rollback: parent and children unchanged.
		after, err := store.GetFoodByID(foodB.ID)
		if err != nil {
			t.Fatalf("%s: reload food B: %v", tc.name, err)
		}
		if after.Name != "Food B" || after.CarbsG != 10 {
			t.Fatalf("%s: parent edit not rolled back: %+v", tc.name, after)
		}
		if len(after.Portions) != 1 || after.Portions[0].ID != portionB.ID {
			t.Fatalf("%s: children not rolled back: %+v", tc.name, after.Portions)
		}
	}

	// Row limit: 51 rows rejected, 50 accepted.
	var tooMany []FoodPortionUpsertRequest
	for i := 0; i < 51; i++ {
		tooMany = append(tooMany, FoodPortionUpsertRequest{Label: fmt.Sprintf("P%d", i), Multiplier: 1})
	}
	req := fullRollsRequest()
	req.Name = "Food B renamed"
	req.Portions = &tooMany
	if _, err := store.UpdateFood(foodB.ID, req); err == nil {
		t.Fatalf("expected row-limit rejection")
	}

	var limit []FoodPortionUpsertRequest
	for i := 0; i < 50; i++ {
		limit = append(limit, FoodPortionUpsertRequest{Label: fmt.Sprintf("P%d", i), Multiplier: 1})
	}
	req = fullRollsRequest()
	req.Portions = &limit
	if _, err := store.UpdateFood(foodB.ID, req); err != nil {
		t.Fatalf("50 portions must be accepted: %v", err)
	}

	// AddFood validation: invalid portions abort the whole create.
	badCreate := fullRollsRequest()
	badCreate.Name = "Never created"
	badCreate.Portions = &[]FoodPortionUpsertRequest{{Label: "X", Multiplier: 0}}
	if _, err := store.AddFood(badCreate); err == nil {
		t.Fatalf("expected AddFood portion validation failure")
	}
	if countFoods(t, db) != 2 {
		t.Fatalf("invalid AddFood must not leave a parent row behind")
	}

	// Serving metadata validation on create and update.
	badCount := fullRollsRequest()
	badCount.Name = "Bad count"
	badCount.ServingCount = OptionalNullable[float64]{Present: true, Value: ptrFloat(0)}
	if _, err := store.AddFood(badCount); err == nil {
		t.Fatalf("expected serving_count validation failure on create")
	}
	badUnit := fullRollsRequest()
	badUnit.Name = "Bad unit"
	badUnit.ServingUnit = OptionalNullable[string]{Present: true, Value: strPtr(strings.Repeat("u", 41))}
	if _, err := store.AddFood(badUnit); err == nil {
		t.Fatalf("expected serving_unit validation failure on create")
	}
	upd := fullRollsRequest()
	upd.ServingCount = OptionalNullable[float64]{Present: true, Value: ptrFloat(-3)}
	if _, err := store.UpdateFood(foodB.ID, upd); err == nil {
		t.Fatalf("expected serving_count validation failure on update")
	}
}

func TestFoodPortions_CascadeDelete(t *testing.T) {
	store, db := newSingleConnTestStore(t)

	foodA, err := store.AddFood(func() FoodUpsertRequest {
		r := fullRollsRequest()
		r.Name = "Food A"
		r.Portions = &[]FoodPortionUpsertRequest{
			{Label: "Small", Multiplier: 0.5},
			{Label: "Large", Multiplier: 1.5},
		}
		return r
	}())
	if err != nil {
		t.Fatalf("seed food A: %v", err)
	}
	foodB, err := store.AddFood(func() FoodUpsertRequest {
		r := fullRollsRequest()
		r.Name = "Food B"
		r.Portions = &[]FoodPortionUpsertRequest{{Label: "Only", Multiplier: 1}}
		return r
	}())
	if err != nil {
		t.Fatalf("seed food B: %v", err)
	}

	// Store deletion (FK enforcement off by default): the trigger cleans the
	// deleted food's portions while the other food's portions survive.
	if err := store.DeleteFood(foodA.ID); err != nil {
		t.Fatalf("DeleteFood: %v", err)
	}
	if countPortions(t, db, foodA.ID) != 0 {
		t.Fatalf("deleted food's portions not cleaned")
	}
	if countPortions(t, db, foodB.ID) != 1 {
		t.Fatalf("other food's portions must survive")
	}

	// Direct SQL deletion (as an older binary would do) also triggers cleanup.
	if _, err := db.Exec(`DELETE FROM foods WHERE id = ?`, foodB.ID); err != nil {
		t.Fatalf("direct delete: %v", err)
	}
	if countPortions(t, db, foodB.ID) != 0 {
		t.Fatalf("trigger did not clean portions on direct SQL delete")
	}
}

func TestFoodPortions_FKEnforcement(t *testing.T) {
	_, _, path := newFileTestStore(t)

	// Seed a food with portions through the normal store.
	seedDB, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open seed connection: %v", err)
	}
	defer seedDB.Close()
	food, err := NewStore(seedDB).AddFood(func() FoodUpsertRequest {
		r := fullRollsRequest()
		r.Name = "FK food"
		r.Portions = &[]FoodPortionUpsertRequest{{Label: "Small", Multiplier: 0.5}}
		return r
	}())
	if err != nil {
		t.Fatalf("seed FK food: %v", err)
	}

	// A dedicated connection with FK enforcement on.
	fkDB, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open FK connection: %v", err)
	}
	defer fkDB.Close()
	fkDB.SetMaxOpenConns(1)
	if _, err := fkDB.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		t.Fatalf("enable foreign_keys: %v", err)
	}
	var enabled int
	if err := fkDB.QueryRow(`PRAGMA foreign_keys`).Scan(&enabled); err != nil || enabled != 1 {
		t.Fatalf("foreign_keys not enabled: %v %v", enabled, err)
	}

	// Orphan inserts are rejected under enforcement.
	if _, err := fkDB.Exec(`INSERT INTO food_portions (food_id, label, multiplier, sort_order) VALUES (999999, 'Ghost', 1, 0)`); err == nil {
		t.Fatalf("orphan portion insert must be rejected with FK enforcement on")
	}

	// Deleting the parent cascades portions with enforcement on; the
	// trigger's second cleanup is harmless.
	if _, err := fkDB.Exec(`DELETE FROM foods WHERE id = ?`, food.ID); err != nil {
		t.Fatalf("delete parent with FK on: %v", err)
	}
	var n int
	if err := fkDB.QueryRow(`SELECT COUNT(*) FROM food_portions WHERE food_id = ?`, food.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("portions must cascade with FK on: n=%d err=%v", n, err)
	}
}

func TestFoodPortions_FileBackedMultiConnection(t *testing.T) {
	store, db, _ := newFileTestStore(t)

	// Multi-connection pool: list hydration and transactional writes must
	// not deadlock or read from a stale snapshot.
	w := 30.0
	created, err := store.AddFood(func() FoodUpsertRequest {
		r := fullRollsRequest()
		r.Portions = &[]FoodPortionUpsertRequest{
			{Label: "Small", Multiplier: 0.5, WeightG: &w},
			{Label: "Large", Multiplier: 1.5},
		}
		return r
	}())
	if err != nil {
		t.Fatalf("AddFood: %v", err)
	}
	list, err := store.ListFoods()
	if err != nil {
		t.Fatalf("ListFoods: %v", err)
	}
	if len(list) != 1 || len(list[0].Portions) != 2 {
		t.Fatalf("file-backed hydration failed: %+v", list)
	}
	if err := store.DeleteFood(created.ID); err != nil {
		t.Fatalf("DeleteFood: %v", err)
	}
	if countPortions(t, db, created.ID) != 0 {
		t.Fatalf("file-backed cascade delete failed")
	}
}

func TestHandlers_FoodPortionsLifecycle(t *testing.T) {
	store, _ := newTestStore(t)
	h := NewHandler(store, nil, nil)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	do := func(method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// POST with serving metadata and portions.
	postBody := `{
		"name": "Dinner rolls",
		"category": "Bread",
		"serving_desc": "6 rolls (90g)",
		"serving_weight_g": 90,
		"serving_count": 6,
		"serving_unit": "rolls",
		"carbs_g": 30, "fat_g": 3, "protein_g": 6, "sugar_g": 2, "fiber_g": 1,
		"gi_tier": "medium", "glycemic_index": 55,
		"portions": [
			{"label": "Small", "multiplier": 0.5, "weight_g": 45, "sort_order": 0},
			{"label": "Large", "multiplier": 1.5, "weight_g": 135, "sort_order": 1}
		]
	}`
	rec := do(http.MethodPost, "/api/foods", postBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created FoodItem
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	if created.ServingCount == nil || *created.ServingCount != 6 || created.ServingUnit == nil || *created.ServingUnit != "rolls" {
		t.Fatalf("serving metadata missing from POST response: %+v", created)
	}
	if len(created.Portions) != 2 || created.Portions[0].ID == 0 || created.Portions[1].ID == 0 {
		t.Fatalf("portion IDs not generated: %+v", created.Portions)
	}
	smallID := created.Portions[0].ID
	largeID := created.Portions[1].ID

	// GET list exposes the same shape.
	getRec := do(http.MethodGet, "/api/foods", "")
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status=%d", getRec.Code)
	}
	var foods []FoodItem
	if err := json.Unmarshal(getRec.Body.Bytes(), &foods); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(foods) != 1 || len(foods[0].Portions) != 2 || foods[0].Portions[0].ID != smallID {
		t.Fatalf("GET list portions wrong: %+v", foods)
	}

	// PUT replacement: retain Large, drop Small, add Medium.
	putBody := fmt.Sprintf(`{
		"name": "Dinner rolls",
		"category": "Bread",
		"serving_desc": "6 rolls (90g)",
		"carbs_g": 30, "fat_g": 3, "protein_g": 6, "sugar_g": 2, "fiber_g": 1,
		"gi_tier": "medium", "glycemic_index": 55,
		"portions": [
			{"id": %d, "label": "Large", "multiplier": 2, "sort_order": 1},
			{"label": "Medium", "multiplier": 1, "sort_order": 0}
		]
	}`, largeID)
	putRec := do(http.MethodPut, fmt.Sprintf("/api/foods?id=%d", created.ID), putBody)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT status=%d body=%s", putRec.Code, putBody)
	}
	var updated FoodItem
	if err := json.Unmarshal(putRec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated: %v", err)
	}
	if len(updated.Portions) != 2 || updated.Portions[0].Label != "Medium" || updated.Portions[1].ID != largeID || updated.Portions[1].Multiplier != 2 {
		t.Fatalf("PUT replacement wrong: %+v", updated.Portions)
	}

	// Legacy PUT omitting portions preserves the collection.
	legacyPut := `{
		"name": "Dinner rolls",
		"category": "Bread",
		"serving_desc": "6 rolls (90g)",
		"carbs_g": 31, "fat_g": 3, "protein_g": 6, "sugar_g": 2, "fiber_g": 1,
		"gi_tier": "medium", "glycemic_index": 55
	}`
	legacyRec := do(http.MethodPut, fmt.Sprintf("/api/foods?id=%d", created.ID), legacyPut)
	if legacyRec.Code != http.StatusOK {
		t.Fatalf("legacy PUT status=%d body=%s", legacyRec.Code, legacyRec.Body.String())
	}
	var legacyUpdated FoodItem
	_ = json.Unmarshal(legacyRec.Body.Bytes(), &legacyUpdated)
	if len(legacyUpdated.Portions) != 2 {
		t.Fatalf("legacy PUT erased portions: %+v", legacyUpdated.Portions)
	}

	// Typed validation failure maps to 400 invalid_request.
	badPut := `{
		"name": "Dinner rolls",
		"category": "Bread",
		"serving_desc": "6 rolls (90g)",
		"carbs_g": 30, "fat_g": 3, "protein_g": 6, "sugar_g": 2, "fiber_g": 1,
		"gi_tier": "medium", "glycemic_index": 55,
		"portions": [{"label": "Broken", "multiplier": 0}]
	}`
	badRec := do(http.MethodPut, fmt.Sprintf("/api/foods?id=%d", created.ID), badPut)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid portion PUT status=%d body=%s", badRec.Code, badRec.Body.String())
	}
	var errResp map[string]string
	_ = json.Unmarshal(badRec.Body.Bytes(), &errResp)
	if errResp["error"] != "invalid_request" {
		t.Fatalf("expected invalid_request error envelope, got %v", errResp)
	}

	// Missing parent on PUT is 404.
	missingRec := do(http.MethodPut, "/api/foods?id=999999", legacyPut)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("missing parent PUT status=%d", missingRec.Code)
	}

	// Duplicate name on POST is 409.
	dupRec := do(http.MethodPost, "/api/foods", postBody)
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("duplicate POST status=%d", dupRec.Code)
	}

	// Explicit null serving_count clears the manual entry; the read path
	// then falls back to description-based inference.
	clearRec := do(http.MethodPut, fmt.Sprintf("/api/foods?id=%d", created.ID), `{
		"name": "Dinner rolls",
		"category": "Bread",
		"serving_desc": "6 rolls (90g)",
		"serving_count": null,
		"carbs_g": 30, "fat_g": 3, "protein_g": 6, "sugar_g": 2, "fiber_g": 1,
		"gi_tier": "medium", "glycemic_index": 55
	}`)
	if clearRec.Code != http.StatusOK {
		t.Fatalf("clear serving_count PUT status=%d body=%s", clearRec.Code, clearRec.Body.String())
	}
	var cleared FoodItem
	_ = json.Unmarshal(clearRec.Body.Bytes(), &cleared)
	if cleared.ServingCount == nil || *cleared.ServingCount != 6 || cleared.ServingUnit == nil || *cleared.ServingUnit != "rolls" {
		t.Fatalf("clearing must restore description-based inference: %+v", cleared)
	}

	// A food without portions still reports a non-null empty array.
	plainRec := do(http.MethodPost, "/api/foods", `{
		"name": "Plain food",
		"category": "Bread",
		"serving_desc": "1 slice",
		"carbs_g": 15, "fat_g": 1, "protein_g": 2, "sugar_g": 1, "fiber_g": 0,
		"gi_tier": "medium", "glycemic_index": 55
	}`)
	if plainRec.Code != http.StatusOK {
		t.Fatalf("plain POST status=%d body=%s", plainRec.Code, plainRec.Body.String())
	}
	if !strings.Contains(plainRec.Body.String(), `"portions":[]`) {
		t.Fatalf("expected \"portions\":[] for portionless food, got %s", plainRec.Body.String())
	}
	if !strings.Contains(plainRec.Body.String(), `"serving_count":1`) {
		t.Fatalf("expected inferred serving_count for \"1 slice\", got %s", plainRec.Body.String())
	}
}

// ptrFloat is a small helper for building test float pointers.
func ptrFloat(v float64) *float64 { return &v }
