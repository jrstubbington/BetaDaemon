package foodlib

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

var (
	// ErrFoodNotFound is returned when a requested food record does not exist.
	ErrFoodNotFound = errors.New("food not found")
	// ErrDuplicateFood is returned when a food name violates the unique constraint.
	ErrDuplicateFood = errors.New("food with this name already exists")
	// ErrDatabaseUnavailable is returned when no SQLite handle is available.
	ErrDatabaseUnavailable = errors.New("database unavailable")
)

// FoodItem represents a saved Food Library item.
// All legacy fields preserve exact JSON tags for UI backward compatibility.
type FoodItem struct {
	ID               int      `json:"id"`
	Name             string   `json:"name"`
	Category         string   `json:"category"`
	ServingDesc      string   `json:"serving_desc"`
	CarbsG           float64  `json:"carbs_g"`
	FatG             float64  `json:"fat_g"`
	ProteinG         float64  `json:"protein_g"`
	SugarG           float64  `json:"sugar_g"`
	FiberG           float64  `json:"fiber_g"`
	GiTier           string   `json:"gi_tier"`
	GlycemicIndex    int      `json:"glycemic_index"`
	Barcode          string   `json:"barcode,omitempty"`
	Brand            string   `json:"brand,omitempty"`
	IngredientsText  string   `json:"ingredients_text,omitempty"`
	ServingWeightG   *float64 `json:"serving_weight_g,omitempty"`
	GiRationale      string   `json:"gi_rationale,omitempty"`
	Source           string   `json:"source,omitempty"`
	GiClamped        bool     `json:"gi_clamped,omitempty"`
	UpdatedAt        string   `json:"updated_at,omitempty"`
	NovaGroup        *int     `json:"nova_group,omitempty"`
	NutriscoreGrade  string   `json:"nutriscore_grade,omitempty"`
	SaturatedFatG    *float64 `json:"saturated_fat_g,omitempty"`
	AdditivesCount   *int     `json:"additives_count,omitempty"`
	SodiumMg         *float64 `json:"sodium_mg,omitempty"`
	CaffeineMg       float64  `json:"caffeine_mg"`
	AlcoholGrams     float64  `json:"alcohol_grams"`
	PhysicalForm     string   `json:"physical_form"`
	NutriscoreSource string   `json:"nutriscore_source,omitempty"`
	NovaSource       string   `json:"nova_source,omitempty"`
	SolidLagMin      *float64 `json:"solid_lag_min,omitempty"`
	MatrixCoupling   *float64 `json:"matrix_coupling,omitempty"`
	Viscosity        *float64 `json:"viscosity,omitempty"`
	MatrixSource     string   `json:"matrix_source,omitempty"`
	MatrixRationale  string   `json:"matrix_rationale,omitempty"`
	// ServingCount/ServingUnit are the effective item count per base serving
	// and its count-unit label. They are JSON null when unresolved. Values
	// may be read-time projections inferred from ServingDesc; explicit
	// stored values always win and are never overwritten by inference.
	ServingCount *float64     `json:"serving_count"`
	ServingUnit  *string      `json:"serving_unit"`
	// Portions are the food's named portions ordered by sort_order then id.
	// Successful responses always carry a non-nil (possibly empty) slice.
	Portions []FoodPortion `json:"portions"`
}

// FoodUpsertRequest accepts both legacy /api/foods payloads and extended scanner metadata.
// Pointer fields allow PUT updates from legacy clients to preserve existing metadata
// when those fields are omitted from the request JSON.
type FoodUpsertRequest struct {
	ID                 int      `json:"id,omitempty"`
	Name               string   `json:"name"`
	Category           string   `json:"category"`
	ServingDesc        string   `json:"serving_desc"`
	ServingDescription string   `json:"serving_description,omitempty"`
	CarbsG             float64  `json:"carbs_g"`
	FatG               float64  `json:"fat_g"`
	ProteinG           float64  `json:"protein_g"`
	SugarG             float64  `json:"sugar_g"`
	FiberG             float64  `json:"fiber_g"`
	GiTier             string   `json:"gi_tier"`
	GlycemicIndex      int      `json:"glycemic_index"`
	Barcode            *string  `json:"barcode,omitempty"`
	Brand              *string  `json:"brand,omitempty"`
	IngredientsText    *string  `json:"ingredients_text,omitempty"`
	ServingWeightG     *float64 `json:"serving_weight_g,omitempty"`
	GiRationale        *string  `json:"gi_rationale,omitempty"`
	Source             *string  `json:"source,omitempty"`
	GiClamped          *bool    `json:"gi_clamped,omitempty"`
	NovaGroup          *int     `json:"nova_group,omitempty"`
	NutriscoreGrade    *string  `json:"nutriscore_grade,omitempty"`
	SaturatedFatG      *float64 `json:"saturated_fat_g,omitempty"`
	AdditivesCount     *int     `json:"additives_count,omitempty"`
	SodiumMg           *float64 `json:"sodium_mg,omitempty"`
	CaffeineMg         *float64 `json:"caffeine_mg,omitempty"`
	AlcoholGrams       *float64 `json:"alcohol_grams,omitempty"`
	PhysicalForm       *string  `json:"physical_form,omitempty"`
	NutriscoreSource   *string  `json:"nutriscore_source,omitempty"`
	NovaSource         *string  `json:"nova_source,omitempty"`
	SolidLagMin        *float64 `json:"solid_lag_min,omitempty"`
	MatrixCoupling     *float64 `json:"matrix_coupling,omitempty"`
	Viscosity          *float64 `json:"viscosity,omitempty"`
	MatrixSource       *string  `json:"matrix_source,omitempty"`
	MatrixRationale    *string  `json:"matrix_rationale,omitempty"`
	// ServingCount/ServingUnit use presence-aware decoding: omitted preserves
	// the stored value on PUT (NULL on POST), explicit null clears it, and a
	// value must be finite/positive (count) or a short nonblank label (unit).
	ServingCount OptionalNullable[float64] `json:"serving_count"`
	ServingUnit  OptionalNullable[string]  `json:"serving_unit"`
	// Portions, when non-nil, is a replacement document for the food's named
	// portions: retained IDs update in place, new rows insert, and rows
	// omitted from the array are deleted. Omitted/null preserves the
	// current collection; an explicit empty array removes all portions.
	Portions *[]FoodPortionUpsertRequest `json:"portions,omitempty"`
}

// NormalizeNovaGroup returns a pointer to v when v is in [1, 4], or nil otherwise.
func NormalizeNovaGroup(v int) *int {
	if v < 1 || v > 4 {
		return nil
	}
	n := v
	return &n
}

// NormalizeNutriscoreGrade trims, lowercases, and validates a Nutri-Score grade ('a'-'e').
func NormalizeNutriscoreGrade(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "a", "b", "c", "d", "e":
		return s
	default:
		return ""
	}
}

// NormalizeBarcode strips whitespace, dashes, and underscores from a UPC/EAN code.
func NormalizeBarcode(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.ReplaceAll(s, " ", "")
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, "_", "")
	return s
}

// NormalizeSource restricts food source values to the canonical enum.
func NormalizeSource(src string) string {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case "openfoodfacts":
		return "openfoodfacts"
	case "usda_fdc", "usda", "usda fdc":
		return "usda_fdc"
	case "vlm_scan":
		return "vlm_scan"
	default:
		return "manual"
	}
}

// EnsureSchema performs idempotent, additive SQLite migrations for the foods table
// and creates the barcode index and off_barcode_cache table.
func EnsureSchema(db *sql.DB) error {
	if db == nil {
		return ErrDatabaseUnavailable
	}

	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS foods (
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
		return fmt.Errorf("create foods table: %w", err)
	}

	existingCols, err := tableColumns(db, "foods")
	if err != nil {
		return fmt.Errorf("inspect foods columns: %w", err)
	}

	migrations := []struct {
		column string
		ddl    string
	}{
		{"category", `ALTER TABLE foods ADD COLUMN category TEXT NOT NULL DEFAULT 'Uncategorized'`},
		{"fiber_g", `ALTER TABLE foods ADD COLUMN fiber_g REAL NOT NULL DEFAULT 0.0`},
		{"gi_tier", `ALTER TABLE foods ADD COLUMN gi_tier TEXT NOT NULL DEFAULT ''`},
		{"glycemic_index", `ALTER TABLE foods ADD COLUMN glycemic_index INTEGER NOT NULL DEFAULT 0`},
		{"barcode", `ALTER TABLE foods ADD COLUMN barcode TEXT`},
		{"brand", `ALTER TABLE foods ADD COLUMN brand TEXT`},
		{"ingredients_text", `ALTER TABLE foods ADD COLUMN ingredients_text TEXT`},
		{"serving_weight_g", `ALTER TABLE foods ADD COLUMN serving_weight_g REAL`},
		{"gi_rationale", `ALTER TABLE foods ADD COLUMN gi_rationale TEXT`},
		{"source", `ALTER TABLE foods ADD COLUMN source TEXT DEFAULT 'manual'`},
		{"gi_clamped", `ALTER TABLE foods ADD COLUMN gi_clamped INTEGER DEFAULT 0`},
		{"updated_at", `ALTER TABLE foods ADD COLUMN updated_at TEXT`},
		{"nova_group", `ALTER TABLE foods ADD COLUMN nova_group INTEGER`},
		{"nutriscore_grade", `ALTER TABLE foods ADD COLUMN nutriscore_grade TEXT`},
		{"saturated_fat_g", `ALTER TABLE foods ADD COLUMN saturated_fat_g REAL`},
		{"additives_count", `ALTER TABLE foods ADD COLUMN additives_count INTEGER`},
		{"sodium_mg", `ALTER TABLE foods ADD COLUMN sodium_mg REAL`},
		{"physical_form", `ALTER TABLE foods ADD COLUMN physical_form TEXT NOT NULL DEFAULT 'solid'`},
		{"nutriscore_source", `ALTER TABLE foods ADD COLUMN nutriscore_source TEXT`},
		{"nova_source", `ALTER TABLE foods ADD COLUMN nova_source TEXT`},
		{"serving_count", `ALTER TABLE foods ADD COLUMN serving_count REAL`},
		{"serving_unit", `ALTER TABLE foods ADD COLUMN serving_unit TEXT`},
		{"solid_lag_min", `ALTER TABLE foods ADD COLUMN solid_lag_min REAL`},
		{"matrix_coupling", `ALTER TABLE foods ADD COLUMN matrix_coupling REAL`},
		{"viscosity", `ALTER TABLE foods ADD COLUMN viscosity REAL`},
		{"matrix_source", `ALTER TABLE foods ADD COLUMN matrix_source TEXT`},
		{"matrix_rationale", `ALTER TABLE foods ADD COLUMN matrix_rationale TEXT`},
		{"caffeine_mg", `ALTER TABLE foods ADD COLUMN caffeine_mg REAL NOT NULL DEFAULT 0.0`},
		{"alcohol_grams", `ALTER TABLE foods ADD COLUMN alcohol_grams REAL NOT NULL DEFAULT 0.0`},
	}

	for _, m := range migrations {
		if existingCols[m.column] {
			continue
		}
		if _, err := db.Exec(m.ddl); err != nil {
			return fmt.Errorf("add foods.%s column: %w", m.column, err)
		}
	}

	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_foods_barcode ON foods(barcode) WHERE barcode IS NOT NULL AND barcode != ''`)
	if err != nil {
		return fmt.Errorf("create idx_foods_barcode: %w", err)
	}

	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS off_barcode_cache (
		barcode TEXT PRIMARY KEY,
		payload_json TEXT NOT NULL,
		fetched_at TEXT NOT NULL
	)`)
	if err != nil {
		return fmt.Errorf("create off_barcode_cache table: %w", err)
	}

	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS usda_barcode_cache (
		barcode TEXT PRIMARY KEY,
		payload_json TEXT NOT NULL,
		fetched_at TEXT NOT NULL
	)`)
	if err != nil {
		return fmt.Errorf("create usda_barcode_cache table: %w", err)
	}

	// Named portions child table, sort index, and the narrowly scoped delete
	// trigger that keeps cleanup working without enabling connection-wide
	// foreign-key enforcement (see portions.go).
	if err := ensurePortionsSchema(db); err != nil {
		return err
	}

	return nil
}

func tableColumns(db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cols := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[strings.ToLower(name)] = true
	}
	return cols, rows.Err()
}

// Store encapsulates SQLite access for the Food Library and OFF barcode cache.
type Store struct {
	dbProvider func() *sql.DB
}

// NewStore creates a Store backed by a static *sql.DB handle.
func NewStore(db *sql.DB) *Store {
	return &Store{
		dbProvider: func() *sql.DB { return db },
	}
}

// NewStoreWithProvider creates a Store using a dynamic DB handle provider.
func NewStoreWithProvider(provider func() *sql.DB) *Store {
	return &Store{dbProvider: provider}
}

func (s *Store) db() (*sql.DB, error) {
	if s == nil || s.dbProvider == nil {
		return nil, ErrDatabaseUnavailable
	}
	conn := s.dbProvider()
	if conn == nil {
		return nil, ErrDatabaseUnavailable
	}
	return conn, nil
}

const foodSelectCols = `id, name, category, serving_desc, carbs_g, fat_g, protein_g, sugar_g, fiber_g, gi_tier, glycemic_index,
	barcode, brand, ingredients_text, serving_weight_g, gi_rationale, source, gi_clamped, updated_at,
	nova_group, nutriscore_grade, saturated_fat_g, additives_count, sodium_mg,
	physical_form, nutriscore_source, nova_source, serving_count, serving_unit,
	solid_lag_min, matrix_coupling, viscosity, matrix_source, matrix_rationale,
	COALESCE(caffeine_mg, 0.0), COALESCE(alcohol_grams, 0.0)`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanFoodRow(scanner rowScanner) (FoodItem, error) {
	var f FoodItem
	var barcode, brand, ingredients, rationale, source, updatedAt, nutriscore sql.NullString
	var physicalForm, nutriSource, novaSource, servingUnit, matrixSource, matrixRationale sql.NullString
	var servingWeight, satFat, sodium, servingCount, solidLagMin, matrixCoupling, viscosity sql.NullFloat64
	var giClamped, novaGroup, additivesCount sql.NullInt64

	err := scanner.Scan(
		&f.ID, &f.Name, &f.Category, &f.ServingDesc,
		&f.CarbsG, &f.FatG, &f.ProteinG, &f.SugarG, &f.FiberG,
		&f.GiTier, &f.GlycemicIndex,
		&barcode, &brand, &ingredients, &servingWeight,
		&rationale, &source, &giClamped, &updatedAt,
		&novaGroup, &nutriscore, &satFat, &additivesCount, &sodium,
		&physicalForm, &nutriSource, &novaSource,
		&servingCount, &servingUnit,
		&solidLagMin, &matrixCoupling, &viscosity, &matrixSource, &matrixRationale,
		&f.CaffeineMg, &f.AlcoholGrams,
	)
	if err != nil {
		return FoodItem{}, err
	}

	// Raw stored serving metadata only. Read-time inference is applied by
	// applyEffectiveServing on response copies, never here: this scanner also
	// feeds UPDATE preparation, which must not persist inferred defaults.
	if servingCount.Valid {
		c := servingCount.Float64
		f.ServingCount = &c
	}
	if servingUnit.Valid {
		u := servingUnit.String
		f.ServingUnit = &u
	}

	if barcode.Valid {
		f.Barcode = barcode.String
	}
	if brand.Valid {
		f.Brand = brand.String
	}
	if ingredients.Valid {
		f.IngredientsText = ingredients.String
	}
	if servingWeight.Valid {
		w := servingWeight.Float64
		f.ServingWeightG = &w
	}
	if rationale.Valid {
		f.GiRationale = rationale.String
	}
	if source.Valid && strings.TrimSpace(source.String) != "" {
		f.Source = source.String
	} else {
		f.Source = "manual"
	}
	if giClamped.Valid {
		f.GiClamped = giClamped.Int64 != 0
	}
	if updatedAt.Valid {
		f.UpdatedAt = updatedAt.String
	}
	if novaGroup.Valid {
		f.NovaGroup = NormalizeNovaGroup(int(novaGroup.Int64))
	}
	if nutriscore.Valid {
		f.NutriscoreGrade = NormalizeNutriscoreGrade(nutriscore.String)
	}
	if satFat.Valid && satFat.Float64 >= 0 {
		sf := round1(satFat.Float64)
		f.SaturatedFatG = &sf
	}
	if additivesCount.Valid && additivesCount.Int64 >= 0 {
		ac := int(additivesCount.Int64)
		f.AdditivesCount = &ac
	}
	if sodium.Valid && sodium.Float64 >= 0 {
		so := round1(sodium.Float64)
		f.SodiumMg = &so
	}
	if physicalForm.Valid {
		f.PhysicalForm = NormalizePhysicalForm(physicalForm.String)
	}
	if f.PhysicalForm == "" {
		f.PhysicalForm = PhysicalFormSolid
	}
	if nutriSource.Valid {
		f.NutriscoreSource = NormalizeNutriscoreSource(nutriSource.String)
	}
	if novaSource.Valid {
		f.NovaSource = NormalizeNovaSource(novaSource.String)
	}
	if solidLagMin.Valid {
		v := clampFiniteRange(solidLagMin.Float64, 0.0, 60.0, 10.0)
		f.SolidLagMin = &v
	}
	if matrixCoupling.Valid {
		v := clampFiniteRange(matrixCoupling.Float64, 0.0, 1.0, 100.0)
		f.MatrixCoupling = &v
	}
	if viscosity.Valid {
		v := clampFiniteRange(viscosity.Float64, 0.0, 1.0, 100.0)
		f.Viscosity = &v
	}
	if matrixSource.Valid {
		f.MatrixSource = NormalizeMatrixSource(matrixSource.String)
	}
	if matrixRationale.Valid {
		f.MatrixRationale = strings.TrimSpace(matrixRationale.String)
	}
	return f, nil
}

// ListFoods returns all foods ordered by category and name, each hydrated
// with its named portions and effective serving metadata.
func (s *Store) ListFoods() ([]FoodItem, error) {
	conn, err := s.db()
	if err != nil {
		return nil, err
	}

	// Read transaction for a consistent parent/child snapshot. Parent rows
	// are drained, error-checked, and explicitly closed before the child
	// query so this is safe even on a single-connection pool.
	tx, err := conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	rows, err := tx.Query(`SELECT ` + foodSelectCols + ` FROM foods ORDER BY category ASC, name ASC`)
	if err != nil {
		return nil, err
	}
	foods := make([]FoodItem, 0)
	for rows.Next() {
		f, scanErr := scanFoodRow(rows)
		if scanErr != nil {
			rows.Close()
			return nil, scanErr
		}
		foods = append(foods, f)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// One batched child query ordered by food id, sort order, id; attach by
	// parent. Avoids N+1 lookups and SQLite parameter-count limits.
	byFood, err := listAllPortions(tx)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	for i := range foods {
		applyEffectiveServing(&foods[i], byFood[foods[i].ID])
	}
	return foods, nil
}

// SearchFoods searches the user's saved Food Library by tokenized match against
// name, brand, and category, returning up to limit (default 8, max 20) best matches.
func (s *Store) SearchFoods(query string, limit int) ([]FoodItem, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return []FoodItem{}, nil
	}
	if limit <= 0 {
		limit = 8
	} else if limit > 20 {
		limit = 20
	}

	foods, err := s.ListFoods()
	if err != nil {
		return nil, err
	}

	tokens := strings.Fields(q)
	type scoredFood struct {
		item  FoodItem
		score int
	}
	var matches []scoredFood
	for _, f := range foods {
		nameLower := strings.ToLower(strings.TrimSpace(f.Name))
		brandLower := strings.ToLower(strings.TrimSpace(f.Brand))
		catLower := strings.ToLower(strings.TrimSpace(f.Category))
		haystack := strings.TrimSpace(nameLower + " " + brandLower + " " + catLower)

		score := 0
		if nameLower == q {
			score += 100
		} else if strings.HasPrefix(nameLower, q) {
			score += 60
		} else if strings.Contains(nameLower, q) {
			score += 40
		}

		matchedTokens := 0
		for _, tok := range tokens {
			if strings.Contains(nameLower, tok) {
				matchedTokens++
				score += 15
			} else if strings.Contains(haystack, tok) {
				matchedTokens++
				score += 8
			}
		}
		if matchedTokens == 0 {
			continue
		}
		if matchedTokens == len(tokens) {
			score += 25
		}
		matches = append(matches, scoredFood{item: f, score: score})
	}

	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		return strings.ToLower(matches[i].item.Name) < strings.ToLower(matches[j].item.Name)
	})

	if len(matches) > limit {
		matches = matches[:limit]
	}
	out := make([]FoodItem, len(matches))
	for i, m := range matches {
		out[i] = m.item
	}
	return out, nil
}

// GetFoodByID returns a single food item by primary key.
func (s *Store) GetFoodByID(id int) (*FoodItem, error) {
	conn, err := s.db()
	if err != nil {
		return nil, err
	}

	f, err := scanFoodByID(conn, id)
	if err != nil {
		return nil, err
	}
	if err := s.hydrateFood(f); err != nil {
		return nil, err
	}
	return f, nil
}

// scanFoodByID reads one raw food row without portion hydration or serving
// inference. It is the shared primitive for public reads and for UPDATE
// preparation, which must never persist inferred defaults.
func scanFoodByID(q dbQuerier, id int) (*FoodItem, error) {
	row := q.QueryRow(`SELECT ` + foodSelectCols + ` FROM foods WHERE id = ?`, id)
	f, err := scanFoodRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrFoodNotFound
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// hydrateFood loads a food's named portions and applies read-time effective
// serving resolution to the response copy. Inferred values are projections
// only; nothing is written back to the database.
func (s *Store) hydrateFood(f *FoodItem) error {
	conn, err := s.db()
	if err != nil {
		return err
	}
	portions, err := listPortionsByFood(conn, f.ID)
	if err != nil {
		return err
	}
	applyEffectiveServing(f, portions)
	return nil
}

// applyEffectiveServing attaches hydrated portions (never nil in successful
// responses) and resolves effective serving metadata in place. Explicit
// stored values win; description inference only fills NULL fields.
func applyEffectiveServing(f *FoodItem, portions []FoodPortion) {
	if portions == nil {
		portions = make([]FoodPortion, 0)
	}
	f.Portions = portions
	f.ServingCount, f.ServingUnit = ResolveServingMetadata(f.ServingDesc, f.ServingCount, f.ServingUnit)
}

// FindByBarcode looks up an existing Food Library entry matching the normalized barcode.
func (s *Store) FindByBarcode(rawBarcode string) (*FoodItem, error) {
	barcode := NormalizeBarcode(rawBarcode)
	if barcode == "" {
		return nil, nil
	}
	conn, err := s.db()
	if err != nil {
		return nil, err
	}

	row := conn.QueryRow(`SELECT `+foodSelectCols+` FROM foods WHERE barcode = ? ORDER BY id ASC LIMIT 1`, barcode)
	f, err := scanFoodRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := s.hydrateFood(&f); err != nil {
		return nil, err
	}
	return &f, nil
}

// AddFood inserts a new food item into SQLite and returns the created record.
func (s *Store) AddFood(req FoodUpsertRequest) (*FoodItem, error) {
	conn, err := s.db()
	if err != nil {
		return nil, err
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, fmt.Errorf("food name is required")
	}

	category := strings.TrimSpace(req.Category)
	if category == "" {
		category = "Uncategorized"
	}

	servingDesc := strings.TrimSpace(req.ServingDesc)
	if servingDesc == "" {
		servingDesc = strings.TrimSpace(req.ServingDescription)
	}

	giTier := NormalizeGITier(req.GiTier)
	gi := req.GlycemicIndex
	if giTier != "" && gi <= 0 {
		gi = CanonicalGI(giTier)
	} else if giTier == "" && gi > 0 {
		giTier = TierFromGI(gi)
	}

	var barcodeVal sql.NullString
	if req.Barcode != nil {
		if norm := NormalizeBarcode(*req.Barcode); norm != "" {
			barcodeVal = sql.NullString{String: norm, Valid: true}
		}
	}

	var brandVal sql.NullString
	if req.Brand != nil && strings.TrimSpace(*req.Brand) != "" {
		brandVal = sql.NullString{String: strings.TrimSpace(*req.Brand), Valid: true}
	}

	var ingredientsVal sql.NullString
	if req.IngredientsText != nil && strings.TrimSpace(*req.IngredientsText) != "" {
		ingredientsVal = sql.NullString{String: strings.TrimSpace(*req.IngredientsText), Valid: true}
	}

	var weightVal sql.NullFloat64
	if req.ServingWeightG != nil && *req.ServingWeightG > 0 {
		weightVal = sql.NullFloat64{Float64: *req.ServingWeightG, Valid: true}
	}

	var rationaleVal sql.NullString
	if req.GiRationale != nil && strings.TrimSpace(*req.GiRationale) != "" {
		rationaleVal = sql.NullString{String: strings.TrimSpace(*req.GiRationale), Valid: true}
	}

	source := "manual"
	if req.Source != nil {
		source = NormalizeSource(*req.Source)
	}

	giClamped := 0
	if req.GiClamped != nil && *req.GiClamped {
		giClamped = 1
	}

	// Physical form: explicit value wins; otherwise classify deterministically
	// from the name/category so beverages are scored in the beverage category.
	physicalForm := ""
	if req.PhysicalForm != nil {
		physicalForm = NormalizePhysicalForm(*req.PhysicalForm)
	}
	if physicalForm == "" {
		physicalForm = ClassifyPhysicalForm(name, category)
	}

	// Effective serving weight used to scale per-serving macros to a 100 g basis.
	var servingWeight *float64
	if weightVal.Valid {
		w := weightVal.Float64
		servingWeight = &w
	}

	// Nutri-Score: a provided grade keeps explicit or inferred provenance
	// ('off' when saving an Open Food Facts scan, 'manual' otherwise); a
	// missing grade is filled by the deterministic computed fallback, which
	// never fabricates a grade over 'off'/'manual' provenance.
	computeNutri := func() string {
		input, ok := BuildNutriScoreInput(servingWeight, req.CarbsG, req.FatG, req.ProteinG, req.SugarG, req.FiberG, req.SaturatedFatG, req.SodiumMg, physicalForm)
		if !ok {
			return ""
		}
		return ComputeNutriScore(input)
	}
	grade, gradeSrc := resolveNutriScoreWithFallback(stringValue(req.NutriscoreGrade), stringValue(req.NutriscoreSource), source, computeNutri)
	nutriscoreVal := nullStr(grade)
	nutriSourceVal := nullStr(gradeSrc)

	// NOVA: same provenance rules, computed from the ingredients list.
	computeNova := func() *int {
		return ComputeNOVAGroupFromIngredients(ingredientsVal.String)
	}
	novaPtr, novaSrc := resolveNovaWithFallback(req.NovaGroup, stringValue(req.NovaSource), source, computeNova)
	novaVal := nullInt(novaPtr)
	novaSourceVal := nullStr(novaSrc)

	var satFatVal sql.NullFloat64
	if req.SaturatedFatG != nil && *req.SaturatedFatG >= 0 {
		sf := round1(*req.SaturatedFatG)
		satFatVal = sql.NullFloat64{Float64: sf, Valid: true}
	}

	var additivesVal sql.NullInt64
	if req.AdditivesCount != nil && *req.AdditivesCount >= 0 {
		additivesVal = sql.NullInt64{Int64: int64(*req.AdditivesCount), Valid: true}
	}

	var sodiumVal sql.NullFloat64
	if req.SodiumMg != nil && *req.SodiumMg >= 0 {
		so := round1(*req.SodiumMg)
		sodiumVal = sql.NullFloat64{Float64: so, Valid: true}
	}

	caffeineMg := 0.0
	if req.CaffeineMg != nil {
		if *req.CaffeineMg < 0 || math.IsNaN(*req.CaffeineMg) || math.IsInf(*req.CaffeineMg, 0) {
			return nil, invalidFoodInput("caffeine_mg", "must be finite and non-negative")
		}
		caffeineMg = sanitizeCaffeineMg(*req.CaffeineMg)
	}

	alcoholGrams := 0.0
	if req.AlcoholGrams != nil {
		if *req.AlcoholGrams < 0 || math.IsNaN(*req.AlcoholGrams) || math.IsInf(*req.AlcoholGrams, 0) {
			return nil, invalidFoodInput("alcohol_grams", "must be finite and non-negative")
		}
		alcoholGrams = sanitizeAlcoholGrams(*req.AlcoholGrams)
	}

	// Explicit serving metadata: presence-aware semantics. Omitted or null
	// stores SQL NULL on create; a value must be finite/positive (count) or
	// a short nonblank label (unit).
	var servingCountVal sql.NullFloat64
	if req.ServingCount.HasValue() {
		if err := validateServingCount(*req.ServingCount.Value); err != nil {
			return nil, err
		}
		servingCountVal = sql.NullFloat64{Float64: *req.ServingCount.Value, Valid: true}
	}
	var servingUnitVal sql.NullString
	if req.ServingUnit.HasValue() {
		unit, err := normalizeServingUnit(*req.ServingUnit.Value)
		if err != nil {
			return nil, err
		}
		servingUnitVal = nullStr(unit)
	}

	var solidLagVal, couplingVal, viscosityVal sql.NullFloat64
	hasMatrixNum := req.SolidLagMin != nil || req.MatrixCoupling != nil || req.Viscosity != nil
	if req.SolidLagMin != nil {
		v := clampFiniteRange(*req.SolidLagMin, 0.0, 60.0, 10.0)
		solidLagVal = sql.NullFloat64{Float64: v, Valid: true}
	}
	if req.MatrixCoupling != nil {
		v := clampFiniteRange(*req.MatrixCoupling, 0.0, 1.0, 100.0)
		couplingVal = sql.NullFloat64{Float64: v, Valid: true}
	}
	if req.Viscosity != nil {
		v := clampFiniteRange(*req.Viscosity, 0.0, 1.0, 100.0)
		viscosityVal = sql.NullFloat64{Float64: v, Valid: true}
	}
	var matrixSourceVal, matrixRationaleVal sql.NullString
	if req.MatrixSource != nil {
		matrixSourceVal = nullStr(NormalizeMatrixSource(*req.MatrixSource))
	} else if hasMatrixNum {
		matrixSourceVal = nullStr(MatrixSourceManual)
	}
	if req.MatrixRationale != nil {
		matrixRationaleVal = nullStr(strings.TrimSpace(*req.MatrixRationale))
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)

	// One transaction for the parent write and any child portion creation so
	// a failed child write rolls back the whole food.
	tx, err := conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	res, err := tx.Exec(`
		INSERT INTO foods (
			name, category, serving_desc, carbs_g, fat_g, protein_g, sugar_g, fiber_g,
			gi_tier, glycemic_index, barcode, brand, ingredients_text, serving_weight_g,
			gi_rationale, source, gi_clamped, updated_at,
			nova_group, nutriscore_grade, saturated_fat_g, additives_count, sodium_mg,
			physical_form, nutriscore_source, nova_source,
			serving_count, serving_unit,
			solid_lag_min, matrix_coupling, viscosity, matrix_source, matrix_rationale,
			caffeine_mg, alcohol_grams
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		name, category, servingDesc,
		round1(req.CarbsG), round1(req.FatG), round1(req.ProteinG), round1(req.SugarG), round1(req.FiberG),
		giTier, gi,
		barcodeVal, brandVal, ingredientsVal, weightVal,
		rationaleVal, source, giClamped, nowStr,
		novaVal, nutriscoreVal, satFatVal, additivesVal, sodiumVal,
		physicalForm, nutriSourceVal, novaSourceVal,
		servingCountVal, servingUnitVal,
		solidLagVal, couplingVal, viscosityVal, matrixSourceVal, matrixRationaleVal,
		caffeineMg, alcoholGrams,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, ErrDuplicateFood
		}
		return nil, err
	}

	id64, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}

	// Atomically create the submitted portion collection with the parent.
	if req.Portions != nil {
		if err := reconcileFoodPortions(tx, int(id64), *req.Portions); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetFoodByID(int(id64))
}

// UpdateFood updates an existing food item while preserving omitted optional metadata.
func (s *Store) UpdateFood(id int, req FoodUpsertRequest) (*FoodItem, error) {
	conn, err := s.db()
	if err != nil {
		return nil, err
	}

	tx, err := conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Read the raw stored food inside the transaction for omitted-field
	// preservation. The public inferred accessor must not prepare an UPDATE,
	// or read-time inference would be persisted as manual entries.
	row := tx.QueryRow(`SELECT `+foodSelectCols+` FROM foods WHERE id = ?`, id)
	existing, err := scanFoodRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrFoodNotFound
	}
	if err != nil {
		return nil, err
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, fmt.Errorf("food name is required")
	}

	category := strings.TrimSpace(req.Category)
	if category == "" {
		category = "Uncategorized"
	}

	servingDesc := strings.TrimSpace(req.ServingDesc)
	if servingDesc == "" {
		servingDesc = strings.TrimSpace(req.ServingDescription)
	}

	giTier := NormalizeGITier(req.GiTier)
	gi := req.GlycemicIndex
	if giTier != "" && gi <= 0 {
		gi = CanonicalGI(giTier)
	} else if giTier == "" && gi > 0 {
		giTier = TierFromGI(gi)
	}

	barcode := existing.Barcode
	if req.Barcode != nil {
		barcode = NormalizeBarcode(*req.Barcode)
	}
	brand := existing.Brand
	if req.Brand != nil {
		brand = strings.TrimSpace(*req.Brand)
	}
	ingredients := existing.IngredientsText
	if req.IngredientsText != nil {
		ingredients = strings.TrimSpace(*req.IngredientsText)
	}
	servingWeight := existing.ServingWeightG
	if req.ServingWeightG != nil {
		if *req.ServingWeightG > 0 {
			w := *req.ServingWeightG
			servingWeight = &w
		} else {
			servingWeight = nil
		}
	}
	rationale := existing.GiRationale
	if req.GiRationale != nil {
		rationale = strings.TrimSpace(*req.GiRationale)
	}
	source := existing.Source
	if source == "" {
		source = "manual"
	}
	if req.Source != nil {
		source = NormalizeSource(*req.Source)
	}
	clamped := existing.GiClamped
	if req.GiClamped != nil {
		clamped = *req.GiClamped
	}
	satFat := existing.SaturatedFatG
	if req.SaturatedFatG != nil {
		if *req.SaturatedFatG >= 0 {
			sf := round1(*req.SaturatedFatG)
			satFat = &sf
		} else {
			satFat = nil
		}
	}
	sodium := existing.SodiumMg
	if req.SodiumMg != nil {
		if *req.SodiumMg >= 0 {
			so := round1(*req.SodiumMg)
			sodium = &so
		} else {
			sodium = nil
		}
	}
	additivesCount := existing.AdditivesCount
	if req.AdditivesCount != nil {
		if *req.AdditivesCount >= 0 {
			ac := *req.AdditivesCount
			additivesCount = &ac
		} else {
			additivesCount = nil
		}
	}

	// Physical form: an explicit value wins; otherwise preserve the existing
	// value (reclassifying only when the stored value is invalid/empty).
	physicalForm := NormalizePhysicalForm(existing.PhysicalForm)
	if req.PhysicalForm != nil {
		if pf := NormalizePhysicalForm(*req.PhysicalForm); pf != "" {
			physicalForm = pf
		}
	}
	if physicalForm == "" {
		physicalForm = ClassifyPhysicalForm(name, category)
	}

	// Nutri-Score resolution: omitted fields preserve existing values; a
	// provided grade is a user/OFF edit and is recorded with explicit or
	// inferred provenance ('off' for Open Food Facts rows, 'manual' otherwise);
	// a previously 'computed' grade is refreshed against the updated macros;
	// a missing grade (not owned by 'off'/'manual') gets the computed fallback.
	grade := existing.NutriscoreGrade
	gradeSrc := existing.NutriscoreSource
	if req.NutriscoreGrade != nil {
		grade = NormalizeNutriscoreGrade(*req.NutriscoreGrade)
		if src := NormalizeNutriscoreSource(stringValue(req.NutriscoreSource)); src != "" {
			gradeSrc = src
		} else if source == "openfoodfacts" && grade != "" {
			gradeSrc = NutriScoreSourceOff
		} else {
			gradeSrc = NutriScoreSourceManual
		}
	} else if src := NormalizeNutriscoreSource(stringValue(req.NutriscoreSource)); src != "" {
		gradeSrc = src
	}

	computeNutri := func() string {
		input, ok := BuildNutriScoreInput(servingWeight, req.CarbsG, req.FatG, req.ProteinG, req.SugarG, req.FiberG, satFat, sodium, physicalForm)
		if !ok {
			return ""
		}
		return ComputeNutriScore(input)
	}
	if grade != "" && gradeSrc == NutriScoreSourceComputed {
		// Refresh a previously computed grade against the new macros.
		if refreshed := computeNutri(); refreshed != "" {
			grade = refreshed
		}
	}
	grade, gradeSrc = applyNutriScoreFallback(grade, gradeSrc, computeNutri)

	// NOVA resolution: mirror of the Nutri-Score rules, computed from the
	// (possibly updated) ingredients list.
	novaGroup := existing.NovaGroup
	novaSrc := existing.NovaSource
	if req.NovaGroup != nil {
		novaGroup = NormalizeNovaGroup(*req.NovaGroup)
		if src := NormalizeNovaSource(stringValue(req.NovaSource)); src != "" {
			novaSrc = src
		} else if source == "openfoodfacts" && novaGroup != nil {
			novaSrc = NovaSourceOff
		} else {
			novaSrc = NovaSourceManual
		}
	} else if src := NormalizeNovaSource(stringValue(req.NovaSource)); src != "" {
		novaSrc = src
	}

	computeNova := func() *int {
		return ComputeNOVAGroupFromIngredients(ingredients)
	}
	if novaGroup != nil && novaSrc == NovaSourceComputedIngredients {
		if refreshed := computeNova(); refreshed != nil {
			novaGroup = refreshed
		}
	}
	novaGroup, novaSrc = applyNovaFallback(novaGroup, novaSrc, computeNova)

	// Explicit serving metadata: omitted preserves the stored value, explicit
	// null clears it (restoring description-based inference on read), and a
	// value must pass the same validation as create.
	servingCount := existing.ServingCount
	if req.ServingCount.Present {
		if req.ServingCount.Value == nil {
			servingCount = nil
		} else {
			if err := validateServingCount(*req.ServingCount.Value); err != nil {
				return nil, err
			}
			v := *req.ServingCount.Value
			servingCount = &v
		}
	}
	servingUnit := existing.ServingUnit
	if req.ServingUnit.Present {
		if req.ServingUnit.Value == nil {
			servingUnit = nil
		} else {
			unit, err := normalizeServingUnit(*req.ServingUnit.Value)
			if err != nil {
				return nil, err
			}
			if unit == "" {
				servingUnit = nil
			} else {
				servingUnit = &unit
			}
		}
	}

	solidLagMin := existing.SolidLagMin
	matrixCoupling := existing.MatrixCoupling
	viscosity := existing.Viscosity
	matrixSource := existing.MatrixSource
	matrixRationale := existing.MatrixRationale
	editedMatrixNums := false
	if req.SolidLagMin != nil {
		v := clampFiniteRange(*req.SolidLagMin, 0.0, 60.0, 10.0)
		solidLagMin = &v
		editedMatrixNums = true
	}
	if req.MatrixCoupling != nil {
		v := clampFiniteRange(*req.MatrixCoupling, 0.0, 1.0, 100.0)
		matrixCoupling = &v
		editedMatrixNums = true
	}
	if req.Viscosity != nil {
		v := clampFiniteRange(*req.Viscosity, 0.0, 1.0, 100.0)
		viscosity = &v
		editedMatrixNums = true
	}
	if req.MatrixSource != nil {
		if norm := NormalizeMatrixSource(*req.MatrixSource); norm != "" {
			matrixSource = norm
		}
	} else if editedMatrixNums {
		matrixSource = MatrixSourceManual
	}
	if req.MatrixRationale != nil {
		matrixRationale = strings.TrimSpace(*req.MatrixRationale)
	}

	caffeineMg := existing.CaffeineMg
	if req.CaffeineMg != nil {
		if *req.CaffeineMg < 0 || math.IsNaN(*req.CaffeineMg) || math.IsInf(*req.CaffeineMg, 0) {
			return nil, invalidFoodInput("caffeine_mg", "must be finite and non-negative")
		}
		caffeineMg = sanitizeCaffeineMg(*req.CaffeineMg)
	}

	alcoholGrams := existing.AlcoholGrams
	if req.AlcoholGrams != nil {
		if *req.AlcoholGrams < 0 || math.IsNaN(*req.AlcoholGrams) || math.IsInf(*req.AlcoholGrams, 0) {
			return nil, invalidFoodInput("alcohol_grams", "must be finite and non-negative")
		}
		alcoholGrams = sanitizeAlcoholGrams(*req.AlcoholGrams)
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)

	_, err = tx.Exec(`
		UPDATE foods SET
			name = ?, category = ?, serving_desc = ?,
			carbs_g = ?, fat_g = ?, protein_g = ?, sugar_g = ?, fiber_g = ?,
			gi_tier = ?, glycemic_index = ?,
			barcode = ?, brand = ?, ingredients_text = ?, serving_weight_g = ?,
			gi_rationale = ?, source = ?, gi_clamped = ?, updated_at = ?,
			nova_group = ?, nutriscore_grade = ?, saturated_fat_g = ?, additives_count = ?, sodium_mg = ?,
			physical_form = ?, nutriscore_source = ?, nova_source = ?,
			serving_count = ?, serving_unit = ?,
			solid_lag_min = ?, matrix_coupling = ?, viscosity = ?, matrix_source = ?, matrix_rationale = ?,
			caffeine_mg = ?, alcohol_grams = ?
		WHERE id = ?`,
		name, category, servingDesc,
		round1(req.CarbsG), round1(req.FatG), round1(req.ProteinG), round1(req.SugarG), round1(req.FiberG),
		giTier, gi,
		nullStr(barcode), nullStr(brand), nullStr(ingredients), nullFloat(servingWeight),
		nullStr(rationale), source, boolToInt(clamped), nowStr,
		nullInt(novaGroup), nullStr(grade), nullFloat(satFat), nullInt(additivesCount), nullFloat(sodium),
		physicalForm, nullStr(gradeSrc), nullStr(novaSrc),
		nullFloat(servingCount), nullStrPtr(servingUnit),
		nullFloat(solidLagMin), nullFloat(matrixCoupling), nullFloat(viscosity), nullStr(matrixSource), nullStr(matrixRationale),
		caffeineMg, alcoholGrams,
		id,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, ErrDuplicateFood
		}
		return nil, err
	}

	// An explicitly provided portions array is a replacement document; an
	// omitted or null field preserves the current collection.
	if req.Portions != nil {
		if err := reconcileFoodPortions(tx, id, *req.Portions); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return s.GetFoodByID(id)
}

// UpdateFoodGI persists glycemic tier/index clamp updates during an audit run.
func (s *Store) UpdateFoodGI(id int, tier string, gi int, clamped bool, rationale string) error {
	conn, err := s.db()
	if err != nil {
		return err
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	res, err := conn.Exec(`
		UPDATE foods
		SET gi_tier = ?, glycemic_index = ?, gi_clamped = ?, gi_rationale = ?, updated_at = ?
		WHERE id = ?`,
		tier, gi, boolToInt(clamped), nullStr(strings.TrimSpace(rationale)), nowStr, id,
	)
	if err != nil {
		return err
	}
	if affected, err := res.RowsAffected(); err == nil && affected == 0 {
		return ErrFoodNotFound
	}
	return nil
}

// UpdateFoodMatrix writes Food Matrix metadata onto a food record. When
// onlyIfNotManual is true, records owned by 'manual' are preserved untouched.
func (s *Store) UpdateFoodMatrix(id int, m FoodMatrixMetadata, onlyIfNotManual bool) (*FoodItem, error) {
	conn, err := s.db()
	if err != nil {
		return nil, err
	}
	lag, coup, visc := ClampFoodMatrix(m.SolidLagMin, m.MatrixCoupling, m.Viscosity)
	src := NormalizeMatrixSource(m.MatrixSource)
	if src == "" {
		src = MatrixSourceLLMNameOnly
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)

	var whereExtra string
	if onlyIfNotManual {
		whereExtra = ` AND COALESCE(matrix_source, '') != 'manual'`
	}
	res, err := conn.Exec(`
		UPDATE foods
		SET solid_lag_min = ?, matrix_coupling = ?, viscosity = ?, matrix_source = ?, matrix_rationale = ?, updated_at = ?
		WHERE id = ?`+whereExtra,
		lag, coup, visc, src, nullStr(strings.TrimSpace(m.MatrixRationale)), nowStr, id,
	)
	if err != nil {
		return nil, err
	}
	if affected, err := res.RowsAffected(); err == nil && affected == 0 {
		if _, checkErr := s.GetFoodByID(id); checkErr != nil {
			return nil, checkErr
		}
		return s.GetFoodByID(id)
	}
	return s.GetFoodByID(id)
}

// UpdateFoodIngredientsAndMatrix updates ingredients_text (recomputing NOVA if
// computed) and optionally persists new Food Matrix metadata in a single write.
func (s *Store) UpdateFoodIngredientsAndMatrix(id int, ingredientsText string, m *FoodMatrixMetadata) (*FoodItem, error) {
	conn, err := s.db()
	if err != nil {
		return nil, err
	}
	existing, err := s.GetFoodByID(id)
	if err != nil {
		return nil, err
	}
	ing := strings.TrimSpace(ingredientsText)
	nowStr := time.Now().UTC().Format(time.RFC3339)

	novaGroup := existing.NovaGroup
	novaSrc := existing.NovaSource
	if ing != "" && (novaGroup == nil || novaSrc == "" || novaSrc == NovaSourceComputedIngredients) {
		if computed := ComputeNOVAGroupFromIngredients(ing); computed != nil {
			novaGroup = computed
			novaSrc = NovaSourceComputedIngredients
		}
	}

	if m != nil {
		lag, coup, visc := ClampFoodMatrix(m.SolidLagMin, m.MatrixCoupling, m.Viscosity)
		src := NormalizeMatrixSource(m.MatrixSource)
		if src == "" {
			src = MatrixSourceLLMScan
		}
		_, err = conn.Exec(`
			UPDATE foods
			SET ingredients_text = ?, nova_group = ?, nova_source = ?,
				solid_lag_min = ?, matrix_coupling = ?, viscosity = ?, matrix_source = ?, matrix_rationale = ?, updated_at = ?
			WHERE id = ?`,
			nullStr(ing), nullInt(novaGroup), nullStr(novaSrc),
			lag, coup, visc, src, nullStr(strings.TrimSpace(m.MatrixRationale)), nowStr, id,
		)
	} else {
		_, err = conn.Exec(`
			UPDATE foods
			SET ingredients_text = ?, nova_group = ?, nova_source = ?, updated_at = ?
			WHERE id = ?`,
			nullStr(ing), nullInt(novaGroup), nullStr(novaSrc), nowStr, id,
		)
	}
	if err != nil {
		return nil, err
	}
	return s.GetFoodByID(id)
}

// DeleteFood removes a food item by ID.
func (s *Store) DeleteFood(id int) error {
	conn, err := s.db()
	if err != nil {
		return err
	}
	_, err = conn.Exec(`DELETE FROM foods WHERE id = ?`, id)
	return err
}

// GetOFFCache returns a cached Open Food Facts JSON payload if it exists and is within ttl.
func (s *Store) GetOFFCache(rawBarcode string, ttl time.Duration) (string, bool, error) {
	return s.getBarcodeCache("off_barcode_cache", rawBarcode, ttl)
}

// PutOFFCache upserts a raw Open Food Facts JSON response for the given barcode.
func (s *Store) PutOFFCache(rawBarcode, payloadJSON string, fetchedAt time.Time) error {
	return s.putBarcodeCache("off_barcode_cache", rawBarcode, payloadJSON, fetchedAt)
}

// GetUSDACache returns a cached USDA FoodData Central JSON payload if it exists and is within ttl.
func (s *Store) GetUSDACache(rawBarcode string, ttl time.Duration) (string, bool, error) {
	return s.getBarcodeCache("usda_barcode_cache", rawBarcode, ttl)
}

// PutUSDACache upserts a raw USDA FoodData Central JSON response for the given barcode.
func (s *Store) PutUSDACache(rawBarcode, payloadJSON string, fetchedAt time.Time) error {
	return s.putBarcodeCache("usda_barcode_cache", rawBarcode, payloadJSON, fetchedAt)
}

func (s *Store) getBarcodeCache(table, rawBarcode string, ttl time.Duration) (string, bool, error) {
	barcode := NormalizeBarcode(rawBarcode)
	if barcode == "" {
		return "", false, nil
	}
	conn, err := s.db()
	if err != nil {
		return "", false, err
	}

	var payload, fetchedAtStr string
	err = conn.QueryRow(fmt.Sprintf(`SELECT payload_json, fetched_at FROM %s WHERE barcode = ?`, table), barcode).Scan(&payload, &fetchedAtStr)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}

	fetchedAt, err := time.Parse(time.RFC3339, fetchedAtStr)
	if err != nil {
		return "", false, nil
	}
	if ttl > 0 && time.Since(fetchedAt) > ttl {
		return "", false, nil
	}
	return payload, true, nil
}

func (s *Store) putBarcodeCache(table, rawBarcode, payloadJSON string, fetchedAt time.Time) error {
	barcode := NormalizeBarcode(rawBarcode)
	if barcode == "" {
		return fmt.Errorf("barcode is required")
	}
	conn, err := s.db()
	if err != nil {
		return err
	}
	ts := fetchedAt.UTC().Format(time.RFC3339)
	_, err = conn.Exec(fmt.Sprintf(`
		INSERT INTO %s (barcode, payload_json, fetched_at)
		VALUES (?, ?, ?)
		ON CONFLICT(barcode) DO UPDATE SET
			payload_json = excluded.payload_json,
			fetched_at = excluded.fetched_at`, table),
		barcode, payloadJSON, ts,
	)
	return err
}

func nullStr(s string) sql.NullString {
	if strings.TrimSpace(s) == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func nullStrPtr(s *string) sql.NullString {
	if s == nil {
		return sql.NullString{}
	}
	return nullStr(*s)
}

func nullFloat(f *float64) sql.NullFloat64 {
	if f == nil {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: *f, Valid: true}
}

func nullInt(i *int) sql.NullInt64 {
	if i == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: int64(*i), Valid: true}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
