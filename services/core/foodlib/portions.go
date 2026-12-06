package foodlib

import (
	"database/sql"
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits for submitted portion collections and serving metadata. These bound
// request size and label abuse without rewriting any historical data.
const (
	maxPortionsPerFood   = 50
	maxPortionLabelRunes = 80
	maxServingUnitRunes  = 40
)

// ErrInvalidFoodInput reports a typed validation failure for the extended
// food contract (portions, serving metadata). The HTTP layer maps it to a
// 400 invalid_request envelope instead of a generic database error.
type ErrInvalidFoodInput struct {
	Field  string
	Reason string
}

func (e *ErrInvalidFoodInput) Error() string {
	return fmt.Sprintf("invalid food input: %s: %s", e.Field, e.Reason)
}

func invalidFoodInput(field, reason string) error {
	return &ErrInvalidFoodInput{Field: field, Reason: reason}
}

// FoodPortion is a saved named portion: a multiplier of the food's base
// serving, never a second nutrition basis. weight_g is descriptive only.
type FoodPortion struct {
	ID         int      `json:"id"`
	FoodID     int      `json:"food_id"`
	Label      string   `json:"label"`
	Multiplier float64  `json:"multiplier"`
	WeightG    *float64 `json:"weight_g"`
	SortOrder  int      `json:"sort_order"`
}

// FoodPortionUpsertRequest is one row of the replacement portions document
// submitted on food create/update. ID is optional: omitted/zero means a new
// row; a supplied ID must already belong to the same parent food. Omitted or
// null weight means SQL NULL; omitted sort order means zero.
type FoodPortionUpsertRequest struct {
	ID         int      `json:"id,omitempty"`
	Label      string   `json:"label"`
	Multiplier float64  `json:"multiplier"`
	WeightG    *float64 `json:"weight_g"`
	SortOrder  int      `json:"sort_order"`
}

// ensurePortionsSchema creates the additive child table, its sort index, and
// the narrowly scoped delete trigger. All statements are IF NOT EXISTS and
// safe to rerun on every startup. The trigger is compatibility support for
// connections without foreign-key enforcement; it is harmless when the
// declared ON DELETE CASCADE is enforced instead.
func ensurePortionsSchema(db *sql.DB) error {
	if db == nil {
		return ErrDatabaseUnavailable
	}
	ddl := []struct {
		name string
		stmt string
	}{
		{
			"food_portions table",
			`CREATE TABLE IF NOT EXISTS food_portions (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				food_id INTEGER NOT NULL REFERENCES foods(id) ON DELETE CASCADE,
				label TEXT NOT NULL CHECK (length(trim(label)) > 0),
				multiplier REAL NOT NULL CHECK (multiplier > 0),
				weight_g REAL CHECK (weight_g IS NULL OR weight_g > 0),
				sort_order INTEGER NOT NULL DEFAULT 0
			)`,
		},
		{
			"idx_food_portions_food_sort",
			`CREATE INDEX IF NOT EXISTS idx_food_portions_food_sort
				ON food_portions(food_id, sort_order, id)`,
		},
		{
			"trg_foods_delete_portions",
			`CREATE TRIGGER IF NOT EXISTS trg_foods_delete_portions
			AFTER DELETE ON foods
			BEGIN
				DELETE FROM food_portions WHERE food_id = OLD.id;
			END`,
		},
	}
	for _, d := range ddl {
		if _, err := db.Exec(d.stmt); err != nil {
			return fmt.Errorf("create %s: %w", d.name, err)
		}
	}
	return nil
}

// dbQuerier is the read capability shared by *sql.DB and *sql.Tx so portion
// hydration can run inside a transaction without nested pool calls.
type dbQuerier interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

const portionSelectCols = `id, food_id, label, multiplier, weight_g, sort_order`

func scanPortionRow(scanner rowScanner) (FoodPortion, error) {
	var p FoodPortion
	var weight sql.NullFloat64
	if err := scanner.Scan(&p.ID, &p.FoodID, &p.Label, &p.Multiplier, &weight, &p.SortOrder); err != nil {
		return FoodPortion{}, err
	}
	if weight.Valid {
		w := weight.Float64
		p.WeightG = &w
	}
	return p, nil
}

// listPortionsByFood returns one food's portions ordered by sort order then ID.
func listPortionsByFood(q dbQuerier, foodID int) ([]FoodPortion, error) {
	rows, err := q.Query(`SELECT `+portionSelectCols+` FROM food_portions WHERE food_id = ? ORDER BY sort_order ASC, id ASC`, foodID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	portions := make([]FoodPortion, 0)
	for rows.Next() {
		p, scanErr := scanPortionRow(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		portions = append(portions, p)
	}
	return portions, rows.Err()
}

// listAllPortions returns every portion grouped by parent food ID, ordered
// by food ID, sort order, then ID. It exists so food-list hydration can use
// one batched child query instead of N+1 per-parent lookups.
func listAllPortions(q dbQuerier) (map[int][]FoodPortion, error) {
	rows, err := q.Query(`SELECT ` + portionSelectCols + ` FROM food_portions ORDER BY food_id ASC, sort_order ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byFood := make(map[int][]FoodPortion)
	for rows.Next() {
		p, scanErr := scanPortionRow(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		byFood[p.FoodID] = append(byFood[p.FoodID], p)
	}
	return byFood, rows.Err()
}

// validatePortionCollection normalizes and validates a submitted replacement
// collection before any database change. Labels are trimmed in place; invalid
// rows abort the whole write.
func validatePortionCollection(reqs []FoodPortionUpsertRequest) error {
	if len(reqs) > maxPortionsPerFood {
		return invalidFoodInput("portions", fmt.Sprintf("a food may have at most %d named portions", maxPortionsPerFood))
	}
	labels := make([]string, 0, len(reqs))
	for i := range reqs {
		p := &reqs[i]
		label := strings.TrimSpace(p.Label)
		if label == "" {
			return invalidFoodInput("portions.label", "label is required")
		}
		if utf8.RuneCountInString(label) > maxPortionLabelRunes {
			return invalidFoodInput("portions.label", fmt.Sprintf("label must be at most %d characters", maxPortionLabelRunes))
		}
		if hasControlChars(label) {
			return invalidFoodInput("portions.label", "label must not contain control characters")
		}
		for _, existing := range labels {
			if strings.EqualFold(existing, label) {
				return invalidFoodInput("portions.label", fmt.Sprintf("duplicate portion label %q", label))
			}
		}
		labels = append(labels, label)
		p.Label = label

		if math.IsNaN(p.Multiplier) || math.IsInf(p.Multiplier, 0) || p.Multiplier <= 0 {
			return invalidFoodInput("portions.multiplier", "multiplier must be a finite number greater than zero")
		}
		if p.WeightG != nil {
			if math.IsNaN(*p.WeightG) || math.IsInf(*p.WeightG, 0) || *p.WeightG <= 0 {
				return invalidFoodInput("portions.weight_g", "weight_g must be null or a finite number greater than zero")
			}
		}
		if p.SortOrder < 0 {
			return invalidFoodInput("portions.sort_order", "sort_order must be an integer of at least zero")
		}
	}
	return nil
}

// reconcileFoodPortions applies a submitted replacement collection to one
// parent food inside the caller's transaction. Retained IDs are updated in
// place, new rows are inserted, and rows omitted from an explicitly provided
// collection are deleted. Any failure must roll back the parent write too.
func reconcileFoodPortions(tx *sql.Tx, foodID int, reqs []FoodPortionUpsertRequest) error {
	if err := validatePortionCollection(reqs); err != nil {
		return err
	}

	// Snapshot the parent's current child IDs inside the same transaction.
	existingIDs := make(map[int]bool)
	rows, err := tx.Query(`SELECT id FROM food_portions WHERE food_id = ?`, foodID)
	if err != nil {
		return fmt.Errorf("load existing portions: %w", err)
	}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("scan existing portion id: %w", err)
		}
		existingIDs[id] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate existing portions: %w", err)
	}
	rows.Close()

	// Supplied IDs must be unique within the request and belong to this food.
	submittedIDs := make([]int, 0, len(reqs))
	seen := make(map[int]bool, len(reqs))
	for i := range reqs {
		p := &reqs[i]
		if p.ID <= 0 {
			continue
		}
		if seen[p.ID] {
			return invalidFoodInput("portions.id", fmt.Sprintf("portion id %d supplied more than once", p.ID))
		}
		if !existingIDs[p.ID] {
			return invalidFoodInput("portions.id", fmt.Sprintf("portion id %d does not belong to food %d", p.ID, foodID))
		}
		seen[p.ID] = true
		submittedIDs = append(submittedIDs, p.ID)
	}

	// Delete children omitted from the replacement document.
	if len(submittedIDs) == 0 {
		if _, err := tx.Exec(`DELETE FROM food_portions WHERE food_id = ?`, foodID); err != nil {
			return fmt.Errorf("delete removed portions: %w", err)
		}
	} else {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(submittedIDs)), ",")
		args := make([]any, 0, len(submittedIDs)+1)
		args = append(args, foodID)
		for _, id := range submittedIDs {
			args = append(args, id)
		}
		if _, err := tx.Exec(`DELETE FROM food_portions WHERE food_id = ? AND id NOT IN (`+placeholders+`)`, args...); err != nil {
			return fmt.Errorf("delete removed portions: %w", err)
		}
	}

	// Update retained rows in place; insert new rows. Never delete/reinsert
	// a retained child, so its ID stays stable across edits.
	for i := range reqs {
		p := &reqs[i]
		var weightVal sql.NullFloat64
		if p.WeightG != nil {
			weightVal = sql.NullFloat64{Float64: *p.WeightG, Valid: true}
		}
		if p.ID > 0 {
			res, err := tx.Exec(`
				UPDATE food_portions
				SET label = ?, multiplier = ?, weight_g = ?, sort_order = ?
				WHERE id = ? AND food_id = ?`,
				p.Label, p.Multiplier, weightVal, p.SortOrder, p.ID, foodID,
			)
			if err != nil {
				return fmt.Errorf("update portion %d: %w", p.ID, err)
			}
			if affected, err := res.RowsAffected(); err == nil && affected == 0 {
				return invalidFoodInput("portions.id", fmt.Sprintf("portion id %d does not belong to food %d", p.ID, foodID))
			}
			continue
		}
		if _, err := tx.Exec(`
			INSERT INTO food_portions (food_id, label, multiplier, weight_g, sort_order)
			VALUES (?, ?, ?, ?, ?)`,
			foodID, p.Label, p.Multiplier, weightVal, p.SortOrder,
		); err != nil {
			return fmt.Errorf("insert portion: %w", err)
		}
	}
	return nil
}

// hasControlChars reports whether s contains Unicode control characters.
func hasControlChars(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// validateServingCount checks an explicitly submitted serving count. It must
// be finite and strictly positive; NaN and infinities are rejected here in
// the store so direct callers cannot smuggle them into SQLite.
func validateServingCount(v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return invalidFoodInput("serving_count", "must be a finite number greater than zero")
	}
	return nil
}

// normalizeServingUnit trims a submitted unit label and enforces length and
// character sanity. A trimmed empty string is a clear (SQL NULL), not an
// error; arbitrary nonblank manual unit labels are permitted.
func normalizeServingUnit(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	if u == "" {
		return "", nil
	}
	if utf8.RuneCountInString(u) > maxServingUnitRunes {
		return "", invalidFoodInput("serving_unit", fmt.Sprintf("must be at most %d characters", maxServingUnitRunes))
	}
	if hasControlChars(u) {
		return "", invalidFoodInput("serving_unit", "must not contain control characters")
	}
	return u, nil
}
