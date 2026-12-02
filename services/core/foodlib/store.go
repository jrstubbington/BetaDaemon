package foodlib

import (
	"database/sql"
	"errors"
	"fmt"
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
	ID              int      `json:"id"`
	Name            string   `json:"name"`
	Category        string   `json:"category"`
	ServingDesc     string   `json:"serving_desc"`
	CarbsG          float64  `json:"carbs_g"`
	FatG            float64  `json:"fat_g"`
	ProteinG        float64  `json:"protein_g"`
	SugarG          float64  `json:"sugar_g"`
	FiberG          float64  `json:"fiber_g"`
	GiTier          string   `json:"gi_tier"`
	GlycemicIndex   int      `json:"glycemic_index"`
	Barcode         string   `json:"barcode,omitempty"`
	Brand           string   `json:"brand,omitempty"`
	IngredientsText string   `json:"ingredients_text,omitempty"`
	ServingWeightG  *float64 `json:"serving_weight_g,omitempty"`
	GiRationale     string   `json:"gi_rationale,omitempty"`
	Source          string   `json:"source,omitempty"`
	GiClamped       bool     `json:"gi_clamped,omitempty"`
	UpdatedAt       string   `json:"updated_at,omitempty"`
	NovaGroup       *int     `json:"nova_group,omitempty"`
	NutriscoreGrade string   `json:"nutriscore_grade,omitempty"`
	SaturatedFatG   *float64 `json:"saturated_fat_g,omitempty"`
	AdditivesCount  *int     `json:"additives_count,omitempty"`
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
	nova_group, nutriscore_grade, saturated_fat_g, additives_count`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanFoodRow(scanner rowScanner) (FoodItem, error) {
	var f FoodItem
	var barcode, brand, ingredients, rationale, source, updatedAt, nutriscore sql.NullString
	var servingWeight, satFat sql.NullFloat64
	var giClamped, novaGroup, additivesCount sql.NullInt64

	err := scanner.Scan(
		&f.ID, &f.Name, &f.Category, &f.ServingDesc,
		&f.CarbsG, &f.FatG, &f.ProteinG, &f.SugarG, &f.FiberG,
		&f.GiTier, &f.GlycemicIndex,
		&barcode, &brand, &ingredients, &servingWeight,
		&rationale, &source, &giClamped, &updatedAt,
		&novaGroup, &nutriscore, &satFat, &additivesCount,
	)
	if err != nil {
		return FoodItem{}, err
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
	return f, nil
}

// ListFoods returns all foods ordered by category and name.
func (s *Store) ListFoods() ([]FoodItem, error) {
	conn, err := s.db()
	if err != nil {
		return nil, err
	}

	rows, err := conn.Query(`SELECT ` + foodSelectCols + ` FROM foods ORDER BY category ASC, name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	foods := make([]FoodItem, 0)
	for rows.Next() {
		f, scanErr := scanFoodRow(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		foods = append(foods, f)
	}
	return foods, rows.Err()
}

// GetFoodByID returns a single food item by primary key.
func (s *Store) GetFoodByID(id int) (*FoodItem, error) {
	conn, err := s.db()
	if err != nil {
		return nil, err
	}

	row := conn.QueryRow(`SELECT `+foodSelectCols+` FROM foods WHERE id = ?`, id)
	f, err := scanFoodRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrFoodNotFound
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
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

	var novaVal sql.NullInt64
	if req.NovaGroup != nil {
		novaVal = nullInt(NormalizeNovaGroup(*req.NovaGroup))
	}

	var nutriscoreVal sql.NullString
	if req.NutriscoreGrade != nil {
		if norm := NormalizeNutriscoreGrade(*req.NutriscoreGrade); norm != "" {
			nutriscoreVal = sql.NullString{String: norm, Valid: true}
		}
	}

	var satFatVal sql.NullFloat64
	if req.SaturatedFatG != nil && *req.SaturatedFatG >= 0 {
		sf := round1(*req.SaturatedFatG)
		satFatVal = sql.NullFloat64{Float64: sf, Valid: true}
	}

	var additivesVal sql.NullInt64
	if req.AdditivesCount != nil && *req.AdditivesCount >= 0 {
		additivesVal = sql.NullInt64{Int64: int64(*req.AdditivesCount), Valid: true}
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)

	res, err := conn.Exec(`
		INSERT INTO foods (
			name, category, serving_desc, carbs_g, fat_g, protein_g, sugar_g, fiber_g,
			gi_tier, glycemic_index, barcode, brand, ingredients_text, serving_weight_g,
			gi_rationale, source, gi_clamped, updated_at,
			nova_group, nutriscore_grade, saturated_fat_g, additives_count
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		name, category, servingDesc,
		round1(req.CarbsG), round1(req.FatG), round1(req.ProteinG), round1(req.SugarG), round1(req.FiberG),
		giTier, gi,
		barcodeVal, brandVal, ingredientsVal, weightVal,
		rationaleVal, source, giClamped, nowStr,
		novaVal, nutriscoreVal, satFatVal, additivesVal,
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
	return s.GetFoodByID(int(id64))
}

// UpdateFood updates an existing food item while preserving omitted optional metadata.
func (s *Store) UpdateFood(id int, req FoodUpsertRequest) (*FoodItem, error) {
	conn, err := s.db()
	if err != nil {
		return nil, err
	}

	existing, err := s.GetFoodByID(id)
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
	novaGroup := existing.NovaGroup
	if req.NovaGroup != nil {
		novaGroup = NormalizeNovaGroup(*req.NovaGroup)
	}
	nutriscore := existing.NutriscoreGrade
	if req.NutriscoreGrade != nil {
		nutriscore = NormalizeNutriscoreGrade(*req.NutriscoreGrade)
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
	additivesCount := existing.AdditivesCount
	if req.AdditivesCount != nil {
		if *req.AdditivesCount >= 0 {
			ac := *req.AdditivesCount
			additivesCount = &ac
		} else {
			additivesCount = nil
		}
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)

	_, err = conn.Exec(`
		UPDATE foods SET
			name = ?, category = ?, serving_desc = ?,
			carbs_g = ?, fat_g = ?, protein_g = ?, sugar_g = ?, fiber_g = ?,
			gi_tier = ?, glycemic_index = ?,
			barcode = ?, brand = ?, ingredients_text = ?, serving_weight_g = ?,
			gi_rationale = ?, source = ?, gi_clamped = ?, updated_at = ?,
			nova_group = ?, nutriscore_grade = ?, saturated_fat_g = ?, additives_count = ?
		WHERE id = ?`,
		name, category, servingDesc,
		round1(req.CarbsG), round1(req.FatG), round1(req.ProteinG), round1(req.SugarG), round1(req.FiberG),
		giTier, gi,
		nullStr(barcode), nullStr(brand), nullStr(ingredients), nullFloat(servingWeight),
		nullStr(rationale), source, boolToInt(clamped), nowStr,
		nullInt(novaGroup), nullStr(nutriscore), nullFloat(satFat), nullInt(additivesCount),
		id,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, ErrDuplicateFood
		}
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
	barcode := NormalizeBarcode(rawBarcode)
	if barcode == "" {
		return "", false, nil
	}
	conn, err := s.db()
	if err != nil {
		return "", false, err
	}

	var payload, fetchedAtStr string
	err = conn.QueryRow(`SELECT payload_json, fetched_at FROM off_barcode_cache WHERE barcode = ?`, barcode).Scan(&payload, &fetchedAtStr)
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

// PutOFFCache upserts a raw Open Food Facts JSON response for the given barcode.
func (s *Store) PutOFFCache(rawBarcode, payloadJSON string, fetchedAt time.Time) error {
	barcode := NormalizeBarcode(rawBarcode)
	if barcode == "" {
		return fmt.Errorf("barcode is required")
	}
	conn, err := s.db()
	if err != nil {
		return err
	}
	ts := fetchedAt.UTC().Format(time.RFC3339)
	_, err = conn.Exec(`
		INSERT INTO off_barcode_cache (barcode, payload_json, fetched_at)
		VALUES (?, ?, ?)
		ON CONFLICT(barcode) DO UPDATE SET
			payload_json = excluded.payload_json,
			fetched_at = excluded.fetched_at`,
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
