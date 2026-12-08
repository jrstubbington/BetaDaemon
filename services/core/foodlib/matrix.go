package foodlib

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
)

const (
	MatrixSourceLLMOff      = "llm_off"
	MatrixSourceLLMScan     = "llm_scan"
	MatrixSourceLLMNameOnly = "llm_name_only"
	MatrixSourceManual      = "manual"
)

// FoodMatrixInput carries the name, macros, and optional ingredients used to
// estimate physical food-matrix digestion parameters.
type FoodMatrixInput struct {
	Name            string  `json:"name"`
	Brand           string  `json:"brand,omitempty"`
	Category        string  `json:"category,omitempty"`
	PhysicalForm    string  `json:"physical_form,omitempty"`
	CarbsG          float64 `json:"carbs_g"`
	FatG            float64 `json:"fat_g"`
	ProteinG        float64 `json:"protein_g"`
	FiberG          float64 `json:"fiber_g"`
	IngredientsText string  `json:"ingredients_text,omitempty"`
}

// FoodMatrixMetadata stores the three food-matrix descriptors, their source,
// and an optional brief rationale from LLM/user input.
type FoodMatrixMetadata struct {
	SolidLagMin     float64 `json:"solid_lag_min"`
	MatrixCoupling  float64 `json:"matrix_coupling"`
	Viscosity       float64 `json:"viscosity"`
	MatrixSource    string  `json:"matrix_source"`
	MatrixRationale string  `json:"matrix_rationale,omitempty"`
}

// FoodMatrixSnapshot mirrors optional food-matrix metadata captured on a
// saved meal or meal_food_links row.
type FoodMatrixSnapshot struct {
	SolidLagMin     *float64 `json:"solid_lag_min,omitempty"`
	MatrixCoupling  *float64 `json:"matrix_coupling,omitempty"`
	Viscosity       *float64 `json:"viscosity,omitempty"`
	IngredientsText string   `json:"ingredients_text,omitempty"`
	MatrixSource    string   `json:"matrix_source,omitempty"`
}

// MealMatrixComponent pairs one linked food's matrix snapshot and macros with
// its logged serving count so LogMealWithFoods and historical backfill compute
// identical macro-weighted meal snapshots.
type MealMatrixComponent struct {
	Servings        float64
	CarbsG          float64
	FatG            float64
	ProteinG        float64
	SolidLagMin     *float64
	MatrixCoupling  *float64
	Viscosity       *float64
	IngredientsText string
	MatrixSource    string
}

// NormalizeMatrixSource restricts matrix_source values to canonical tags.
func NormalizeMatrixSource(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case MatrixSourceLLMOff:
		return MatrixSourceLLMOff
	case MatrixSourceLLMScan:
		return MatrixSourceLLMScan
	case MatrixSourceLLMNameOnly:
		return MatrixSourceLLMNameOnly
	case MatrixSourceManual:
		return MatrixSourceManual
	case "mixed":
		return "mixed"
	default:
		return ""
	}
}

func clampFiniteRange(v, minVal, maxVal, precision float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return minVal
	}
	if v < minVal {
		v = minVal
	} else if v > maxVal {
		v = maxVal
	}
	return math.Round(v*precision) / precision
}

// ClampFoodMatrix clamps solid_lag_min to [0, 60] (0.1 min), matrix_coupling to
// [0, 1] (0.01), and viscosity to [0, 1] (0.01), mapping NaN/Inf to 0.
func ClampFoodMatrix(lagMin, coupling, viscosity float64) (float64, float64, float64) {
	return clampFiniteRange(lagMin, 0.0, 60.0, 10.0),
		clampFiniteRange(coupling, 0.0, 1.0, 100.0),
		clampFiniteRange(viscosity, 0.0, 1.0, 100.0)
}

// DefaultMatrixSourceForFood resolves default provenance from the underlying food
// source and whether an ingredients list is present.
func DefaultMatrixSourceForFood(foodSource, ingredientsText string) string {
	if strings.TrimSpace(ingredientsText) == "" {
		return MatrixSourceLLMNameOnly
	}
	if strings.EqualFold(strings.TrimSpace(foodSource), "vlm_scan") {
		return MatrixSourceLLMScan
	}
	return MatrixSourceLLMOff
}

// EnsureMealMatrixSchema applies idempotent, additive nullable Food Matrix
// snapshot columns onto meals and meal_food_links when those tables exist.
func EnsureMealMatrixSchema(db *sql.DB) error {
	if db == nil {
		return ErrDatabaseUnavailable
	}
	matrixCols := []struct {
		col string
		ddl string
	}{
		{"solid_lag_min", "REAL"},
		{"matrix_coupling", "REAL"},
		{"viscosity", "REAL"},
		{"ingredients_text", "TEXT"},
		{"matrix_source", "TEXT"},
	}
	for _, table := range []string{"meals", "meal_food_links"} {
		cols, err := tableColumns(db, table)
		if err != nil {
			return fmt.Errorf("inspect %s columns: %w", table, err)
		}
		if len(cols) == 0 {
			continue // Table does not exist yet in this partial DB.
		}
		for _, mc := range matrixCols {
			if cols[mc.col] {
				continue
			}
			stmt := fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, mc.col, mc.ddl)
			if _, err := db.Exec(stmt); err != nil {
				return fmt.Errorf("add %s.%s: %w", table, mc.col, err)
			}
		}
	}
	return nil
}

// ComputeWeightedMealMatrixSnapshot aggregates linked food matrix snapshots by
// macro mass (servings * max(1, carbs + fat + protein)) and joins unique
// non-empty ingredients strings. Returns a snapshot with nil numeric pointers
// when none of the linked foods carry matrix values.
func ComputeWeightedMealMatrixSnapshot(components []MealMatrixComponent) FoodMatrixSnapshot {
	var snap FoodMatrixSnapshot
	var lagSum, lagW float64
	var coupSum, coupW float64
	var viscSum, viscW float64

	ingSeen := make(map[string]bool)
	var ingList []string
	srcSeen := make(map[string]bool)
	var srcList []string

	for _, c := range components {
		servings := c.Servings
		if servings <= 0 || math.IsNaN(servings) || math.IsInf(servings, 0) {
			servings = 1.0
		}
		macroMass := math.Max(1.0, math.Max(0, c.CarbsG)+math.Max(0, c.FatG)+math.Max(0, c.ProteinG))
		w := servings * macroMass

		if c.SolidLagMin != nil {
			lagSum += (*c.SolidLagMin) * w
			lagW += w
		}
		if c.MatrixCoupling != nil {
			coupSum += (*c.MatrixCoupling) * w
			coupW += w
		}
		if c.Viscosity != nil {
			viscSum += (*c.Viscosity) * w
			viscW += w
		}
		if ing := strings.TrimSpace(c.IngredientsText); ing != "" && !ingSeen[ing] {
			ingSeen[ing] = true
			ingList = append(ingList, ing)
		}
		if src := strings.TrimSpace(c.MatrixSource); src != "" && !srcSeen[src] {
			srcSeen[src] = true
			srcList = append(srcList, src)
		}
	}

	if lagW > 0 {
		v := clampFiniteRange(lagSum/lagW, 0.0, 60.0, 10.0)
		snap.SolidLagMin = &v
	}
	if coupW > 0 {
		v := clampFiniteRange(coupSum/coupW, 0.0, 1.0, 100.0)
		snap.MatrixCoupling = &v
	}
	if viscW > 0 {
		v := clampFiniteRange(viscSum/viscW, 0.0, 1.0, 100.0)
		snap.Viscosity = &v
	}
	if len(ingList) > 0 {
		snap.IngredientsText = strings.Join(ingList, "; ")
	}
	if len(srcList) == 1 {
		snap.MatrixSource = srcList[0]
	} else if len(srcList) > 1 {
		snap.MatrixSource = "mixed"
	}
	return snap
}

// EnrichFoodMatrix asks the configured LLM to estimate mechanical trituration lag,
// fat-starch matrix coupling, and chyme viscosity from food name, macros, and optional
// ingredients text, clamping outputs into valid bounds.
func (c *VLMClient) EnrichFoodMatrix(ctx context.Context, in FoodMatrixInput, sourceHint string) (*FoodMatrixMetadata, error) {
	if c == nil {
		return nil, &VLMError{
			Code:       "vlm_disabled",
			HTTPStatus: http.StatusServiceUnavailable,
			Message:    "Local VLM client is not configured.",
		}
	}
	timeout := c.cfg.Timeout
	if timeout <= 0 || timeout > 20*time.Second {
		timeout = 20 * time.Second
	}

	systemPrompt := `You estimate physical food-matrix gastric digestion properties for a Type 1 Diabetes research database.
Output ONLY one valid JSON object with NO markdown fences or extra text:
{
  "solid_lag_min": number,
  "matrix_coupling": number,
  "viscosity": number,
  "rationale": string
}
Scoring guide:
- solid_lag_min (0 to 60 minutes): 0 for clear liquids/gels/soda, 10-15 for soft starches/cooked grains, 30-45 for dense baked/chewy solids or pizza crust/meats.
- matrix_coupling (0.0 to 1.0): physical fat-starch/protein entanglement (0.1 for lean sugar or fat separate from starch, 0.8-0.95 for melted cheese/dough, peanut butter crackers, fried batter, chocolate truffles).
- viscosity (0.0 to 1.0): chyme bulk/viscosity (0.05 water/juice, 0.3-0.5 cooked grains/dairy, 0.65-0.9 viscous soups, soluble fiber, mushrooms, thick spreads).
- rationale: 1 concise sentence explaining the structural matrix cues.`

	ingDisplay := strings.TrimSpace(in.IngredientsText)
	if ingDisplay == "" {
		ingDisplay = "(not provided)"
	}
	formDisplay := strings.TrimSpace(in.PhysicalForm)
	if formDisplay == "" {
		formDisplay = ClassifyPhysicalForm(in.Name, in.Category)
	}
	userPrompt := fmt.Sprintf(
		"Food: %s\nBrand: %s\nCategory: %s\nPhysical Form: %s\nPer serving macros: carbs=%.1fg, fat=%.1fg, protein=%.1fg, fiber=%.1fg\nIngredients: %s",
		strings.TrimSpace(in.Name),
		strings.TrimSpace(in.Brand),
		strings.TrimSpace(in.Category),
		formDisplay,
		in.CarbsG, in.FatG, in.ProteinG, in.FiberG,
		ingDisplay,
	)

	rawContent, err := c.chatCompletion(ctx, systemPrompt, userPrompt, timeout)
	if err != nil {
		return nil, err
	}

	jsonBody := extractJSONObject(rawContent)
	if jsonBody == "" {
		return nil, &VLMError{
			Code:       "vlm_invalid_response",
			HTTPStatus: http.StatusBadGateway,
			Message:    "Local LLM returned non-JSON output while estimating food matrix.",
		}
	}

	var parsed struct {
		SolidLagMin    *float64 `json:"solid_lag_min"`
		MatrixCoupling *float64 `json:"matrix_coupling"`
		Viscosity      *float64 `json:"viscosity"`
		Rationale      string   `json:"rationale"`
	}
	if err := json.Unmarshal([]byte(jsonBody), &parsed); err != nil {
		return nil, &VLMError{
			Code:       "vlm_invalid_response",
			HTTPStatus: http.StatusBadGateway,
			Message:    fmt.Sprintf("Failed to parse food matrix JSON: %v", err),
			Err:        err,
		}
	}
	if parsed.SolidLagMin == nil || parsed.MatrixCoupling == nil || parsed.Viscosity == nil {
		return nil, &VLMError{
			Code:       "vlm_invalid_response",
			HTTPStatus: http.StatusBadGateway,
			Message:    "Food matrix LLM response omitted required numeric fields.",
		}
	}

	lag, coup, visc := ClampFoodMatrix(*parsed.SolidLagMin, *parsed.MatrixCoupling, *parsed.Viscosity)
	src := NormalizeMatrixSource(sourceHint)
	if src == "" {
		src = DefaultMatrixSourceForFood("", in.IngredientsText)
	}

	return &FoodMatrixMetadata{
		SolidLagMin:     lag,
		MatrixCoupling:  coup,
		Viscosity:       visc,
		MatrixSource:    src,
		MatrixRationale: strings.TrimSpace(parsed.Rationale),
	}, nil
}

// ExtractIngredients extracts raw ingredients text from a package photo via the
// configured Vision LLM.
func (c *VLMClient) ExtractIngredients(ctx context.Context, ingredientsImg []byte) (string, error) {
	if c == nil {
		return "", &VLMError{
			Code:       "vlm_disabled",
			HTTPStatus: http.StatusServiceUnavailable,
			Message:    "Local VLM scanner is not configured.",
		}
	}

	imgURL, err := PrepareImageDataURL(ingredientsImg, c.cfg.MaxImageDim)
	if err != nil {
		return "", &VLMError{
			Code:       "invalid_image",
			HTTPStatus: http.StatusBadRequest,
			Message:    fmt.Sprintf("Invalid ingredients image: %v", err),
			Err:        err,
		}
	}

	userParts := []any{
		map[string]any{
			"type": "text",
			"text": "Transcribe the complete Ingredients list from this package photo verbatim. Return strict JSON only.",
		},
		map[string]any{
			"type":      "image_url",
			"image_url": map[string]any{"url": imgURL},
		},
	}

	systemPrompt := `You transcribe product ingredients lists from photos.
Output ONLY one valid JSON object with NO markdown fences or commentary:
{"ingredients_text": string}
Preserve exact ingredient ordering and commas. Omit any leading "Ingredients:" heading and exclude allergen warnings if possible; return "" if no ingredients list is legible.`

	rawContent, err := c.chatCompletion(ctx, systemPrompt, userParts, c.cfg.Timeout)
	if err != nil {
		return "", err
	}

	jsonBody := extractJSONObject(rawContent)
	if jsonBody == "" {
		return "", &VLMError{
			Code:       "vlm_invalid_response",
			HTTPStatus: http.StatusBadGateway,
			Message:    "Local VLM returned non-JSON output while reading ingredients.",
		}
	}

	var parsed struct {
		IngredientsText string `json:"ingredients_text"`
	}
	if err := json.Unmarshal([]byte(jsonBody), &parsed); err != nil {
		return "", &VLMError{
			Code:       "vlm_invalid_response",
			HTTPStatus: http.StatusBadGateway,
			Message:    fmt.Sprintf("Failed to parse ingredients JSON from VLM: %v", err),
			Err:        err,
		}
	}

	text := strings.TrimSpace(parsed.IngredientsText)
	if len(text) >= 12 && strings.EqualFold(text[:12], "ingredients:") {
		text = strings.TrimSpace(text[12:])
	}
	if text == "" {
		return "", &VLMError{
			Code:       "ingredients_not_found",
			HTTPStatus: http.StatusUnprocessableEntity,
			Message:    "No legible ingredients list detected in photo.",
		}
	}
	return text, nil
}
