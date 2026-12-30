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
	MatrixSourceFormDefault = "form_default"

	// NeutralSolidViscosity prevents an untagged solid sibling from letting a
	// companion liquid (e.g., milk v=0.05) dictate the whole meal's viscosity.
	NeutralSolidViscosity = 0.55
	// DefaultLiquidViscosity is assigned when all linked items are liquids with
	// missing/zero viscosity so drinks do not fall through to solid+P2b.
	DefaultLiquidViscosity = 0.15
)

// FoodMatrixInput carries the name, macros, and optional ingredients used to
// estimate physical food-matrix digestion parameters.
type FoodMatrixInput struct {
	Name            string   `json:"name"`
	Brand           string   `json:"brand,omitempty"`
	Category        string   `json:"category,omitempty"`
	PhysicalForm    string   `json:"physical_form,omitempty"`
	CarbsG          float64  `json:"carbs_g"`
	SugarG          float64  `json:"sugar_g"`
	FatG            float64  `json:"fat_g"`
	SaturatedFatG   *float64 `json:"saturated_fat_g,omitempty"`
	ProteinG        float64  `json:"protein_g"`
	FiberG          float64  `json:"fiber_g"`
	ServingWeightG  *float64 `json:"serving_weight_g,omitempty"`
	IngredientsText string   `json:"ingredients_text,omitempty"`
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
	PhysicalForm    string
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
	case MatrixSourceFormDefault:
		return MatrixSourceFormDefault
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

// ClampFoodMatrixForMacros applies deterministic physical bounds on top of
// ClampFoodMatrix using macronutrient ratios and physical form so LLM outputs
// cannot assign high fat-starch coupling to fat-free/low-fat foods or multi-
// minute solid trituration lags to liquids.
func ClampFoodMatrixForMacros(lagMin, coupling, viscosity float64, in FoodMatrixInput) (float64, float64, float64) {
	lag, coup, visc := ClampFoodMatrix(lagMin, coupling, viscosity)

	carbs := cleanNonNegMacro(in.CarbsG)
	fat := cleanNonNegMacro(in.FatG)
	protein := cleanNonNegMacro(in.ProteinG)
	macroTotal := carbs + fat + protein

	if macroTotal <= 0 || fat <= 0.5 {
		if coup > 0.15 {
			coup = 0.15
		}
	} else if fat/macroTotal < 0.10 {
		if coup > 0.25 {
			coup = 0.25
		}
	}

	form := strings.TrimSpace(in.PhysicalForm)
	if form == "" {
		form = ClassifyPhysicalForm(in.Name, in.Category)
	}
	if strings.EqualFold(form, "liquid") && lag > 5.0 {
		lag = 5.0
	}

	return lag, coup, visc
}

var staleLowViscDrinkHeadTokens = map[string]bool{
	"coke": true, "pepsi": true, "sprite": true, "fanta": true, "shake": true,
}

var staleLowViscSolidSnackTokens = map[string]bool{
	"cookie": true, "cracker": true, "chip": true, "pretzel": true, "taco": true,
	"bun": true, "bread": true, "snack": true, "candy": true, "gummy": true,
	"gummies": true, "chew": true, "chewy": true, "bar": true, "cereal": true,
}

var staleLowViscBakedTokens = map[string]bool{
	"cookie": true, "bun": true, "bread": true, "pastry": true, "pastries": true,
	"cake": true, "muffin": true, "brownie": true, "donut": true, "doughnut": true,
	"croissant": true, "bagel": true, "scone": true, "biscuit": true, "roll": true,
	"pie": true,
}

// ReclassifyStaleLowViscosity repairs legacy food-matrix entries tagged with
// viscosity in (0, 0.25] before non-liquid viscosity bands were separated above
// PureLiquidViscZero (0.26). Manual overrides and values outside (0, 0.25] are
// left untouched.
func ReclassifyStaleLowViscosity(name, category, physicalForm, servingDesc, ingredientsText, matrixSource string, viscosity float64) (newVisc float64, newForm string, changed bool) {
	_ = servingDesc
	if viscosity <= 0 || viscosity > 0.25 || strings.EqualFold(strings.TrimSpace(matrixSource), MatrixSourceManual) {
		return viscosity, physicalForm, false
	}

	trimmedForm := strings.TrimSpace(physicalForm)
	lowerName := strings.ToLower(strings.TrimSpace(name))
	tokens := tokenizeFoodName(lowerName)

	hasSolidSnack := false
	hasBaked := false
	for _, tok := range tokens {
		sing := singularizeToken(tok)
		if staleLowViscSolidSnackTokens[tok] || staleLowViscSolidSnackTokens[sing] {
			hasSolidSnack = true
		}
		if staleLowViscBakedTokens[tok] || staleLowViscBakedTokens[sing] {
			hasBaked = true
		}
	}

	isDrinkHead := false
	if len(tokens) > 0 {
		head := tokens[len(tokens)-1]
		isDrinkHead = staleLowViscDrinkHeadTokens[head] || staleLowViscDrinkHeadTokens[singularizeToken(head)]
	}

	lowerIng := strings.ToLower(ingredientsText)
	hasLiquidIng := !hasSolidSnack && (strings.Contains(lowerIng, "carbonated water") ||
		strings.Contains(lowerIng, "sparkling water") ||
		strings.Contains(lowerIng, "juice from concentrate"))

	isLiquid := strings.EqualFold(trimmedForm, PhysicalFormLiquid) ||
		ClassifyPhysicalForm(name, category) == PhysicalFormLiquid ||
		isDrinkHead ||
		hasLiquidIng
	if isLiquid {
		return viscosity, PhysicalFormLiquid, !strings.EqualFold(trimmedForm, PhysicalFormLiquid)
	}

	targetVisc := 0.32
	if hasBaked {
		targetVisc = 0.55
	}
	return targetVisc, PhysicalFormSolid, viscosity != targetVisc || !strings.EqualFold(trimmedForm, PhysicalFormSolid)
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

	// First pass: determine whether any sibling carries explicit viscosity or
	// is an untagged liquid (so untagged solids only dilute existing tags with
	// NeutralSolidViscosity, and purely untagged solids remain nil/empty).
	hasAnyVisc := false
	for _, c := range components {
		if (c.Viscosity != nil && *c.Viscosity > 0) ||
			strings.EqualFold(strings.TrimSpace(c.PhysicalForm), PhysicalFormLiquid) {
			hasAnyVisc = true
			break
		}
	}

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
		if c.Viscosity != nil && *c.Viscosity > 0 {
			viscSum += (*c.Viscosity) * w
			viscW += w
			if src := strings.TrimSpace(c.MatrixSource); src != "" && !srcSeen[src] {
				srcSeen[src] = true
				srcList = append(srcList, src)
			}
		} else if strings.EqualFold(strings.TrimSpace(c.PhysicalForm), PhysicalFormLiquid) {
			viscSum += DefaultLiquidViscosity * w
			viscW += w
			if !srcSeen[MatrixSourceFormDefault] {
				srcSeen[MatrixSourceFormDefault] = true
				srcList = append(srcList, MatrixSourceFormDefault)
			}
		} else if hasAnyVisc {
			viscSum += NeutralSolidViscosity * w
			viscW += w
		}
		if ing := strings.TrimSpace(c.IngredientsText); ing != "" && !ingSeen[ing] {
			ingSeen[ing] = true
			ingList = append(ingList, ing)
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

func cleanNonNegMacro(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return v
}

func formatNormalizedMacrosForPrompt(in FoodMatrixInput) string {
	carbs := cleanNonNegMacro(in.CarbsG)
	sugar := cleanNonNegMacro(in.SugarG)
	fiber := cleanNonNegMacro(in.FiberG)
	fat := cleanNonNegMacro(in.FatG)
	protein := cleanNonNegMacro(in.ProteinG)

	hasSatFat := in.SaturatedFatG != nil && !math.IsNaN(*in.SaturatedFatG) && !math.IsInf(*in.SaturatedFatG, 0) && *in.SaturatedFatG >= 0
	var satFat float64
	if hasSatFat {
		satFat = *in.SaturatedFatG
	}

	var lines []string
	if in.ServingWeightG != nil && !math.IsNaN(*in.ServingWeightG) && !math.IsInf(*in.ServingWeightG, 0) && *in.ServingWeightG > 0 {
		scale := 100.0 / *in.ServingWeightG
		satDisplay := "unknown"
		if hasSatFat {
			satDisplay = fmt.Sprintf("%.1fg", satFat*scale)
		}
		lines = append(lines, fmt.Sprintf(
			"Per-100g composition: carbs=%.1fg (sugar=%.1fg, fiber=%.1fg), fat=%.1fg (saturated=%s), protein=%.1fg",
			carbs*scale, sugar*scale, fiber*scale, fat*scale, satDisplay, protein*scale,
		))
	}

	macroTotal := carbs + fat + protein
	if macroTotal <= 0 {
		lines = append(lines, "Normalized macro composition (portion-independent): zero/trace macros (0% carbs, 0% fat, 0% protein)")
		return strings.Join(lines, "\n")
	}

	carbsShare := 100.0 * carbs / macroTotal
	fatShare := 100.0 * fat / macroTotal
	proteinShare := 100.0 * protein / macroTotal

	sugarShare := "n/a"
	fiberShare := "n/a"
	if carbs > 0 {
		sugarShare = fmt.Sprintf("%.0f%% of carbs", 100.0*math.Min(sugar, carbs)/carbs)
		fiberShare = fmt.Sprintf("%.0f%% of carbs", 100.0*math.Min(fiber, carbs)/carbs)
	}

	satFatShare := "unknown"
	if fat == 0 {
		satFatShare = "n/a"
	} else if hasSatFat {
		satFatShare = fmt.Sprintf("%.0f%% of fat", 100.0*math.Min(satFat, fat)/fat)
	}

	fatCarbRatio := "0.00"
	if carbs > 0 {
		fatCarbRatio = fmt.Sprintf("%.2f", fat/carbs)
	} else if fat > 0 {
		fatCarbRatio = "fat-dominant"
	}

	lines = append(lines, fmt.Sprintf(
		"Normalized macro composition (portion-independent): %.0f%% carbs, %.0f%% fat, %.0f%% protein | sugar=%s | fiber=%s | saturated_fat=%s | fat:carb=%s",
		carbsShare, fatShare, proteinShare, sugarShare, fiberShare, satFatShare, fatCarbRatio,
	))
	return strings.Join(lines, "\n")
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
Scoring rules:
- Score the food's intrinsic physical structure independent of portion size; the downstream ODE already scales by total grams consumed.
- solid_lag_min (0 to 60 minutes): mechanical trituration lag before gastric emptying begins. Use fine-grained values (not just multiples of 15). Brittle, puffed, or extruded snacks dissolve rapidly once chewed (5-10m), NOT 30-45m. Melting desserts and custards (ice cream, gelato, flan, chocolate) soften/liquefy rapidly at 37°C body temperature (2-10m) even when fat coupling is high. High simple-sugar foods with low fiber dissolve faster unless trapped in dense saturated fat (e.g., chocolate truffle/fudge vs. soda/candy).
- matrix_coupling (0.0 to 1.0): physical fat-starch/protein entanglement. Higher fat:carb ratios and higher saturated-fat shares (cheese, butter, cream, fatty meat, chocolate) form a more solid/occlusive lipid coating at body temperature and raise matrix_coupling; low-fat foods (fat < 10% of macros or trace macros) should stay <= 0.25.
- viscosity (0.0 to 1.0): chyme bulk/viscosity in the stomach (keep non-liquid items strictly above 0.26 so they never trigger liquid gastric emptying). True thin/blended liquids (drinks, smoothies, juice, shakes, milk, coffee; physical_form="liquid") are 0.05-0.20 (thick custards/gelato 0.35-0.45); crisp/extruded dry snacks (chips, crackers, pretzels, cereal; physical_form="solid") are 0.28-0.35; chewy candies/gummies/fruit snacks (physical_form="solid") are 0.30-0.38; solid baked goods/cookies/buns/pastries/bread (physical_form="solid") are 0.50-0.65; higher fiber shares (fiber >= 15% of carbs, oatmeal, legumes), creamy sauces, and thick stews are 0.45-0.75.
- rationale: 1 concise sentence citing the structural matrix and macro cues (do not describe milk or dairy emulsions as a "clear liquid").

Calibration anchors (match the closest physical structure):
1. True thin/blended liquid / dairy drink / melting custard (Coffee, soda, milk, juice, shakes, smoothies, gelato, flan; physical_form="liquid" for drinks/smoothies/shakes): solid_lag_min=0-10, matrix_coupling=0.05-0.20 (higher 0.50-0.80 only if high-fat gelato/chocolate custard), viscosity=0.05-0.20 for thin/blended drinks or 0.35-0.45 for thick custard/gelato (e.g., black coffee: lag=0, coup=0.05, visc=0.05; milk/sports drink: lag=2, coup=0.15, visc=0.15; fruit smoothie: lag=2, coup=0.10, visc=0.20; gelato/flan: lag=5, coup=0.60, visc=0.40).
2. Crisp / extruded dry snack (Potato chips, Doritos, Cheetos, crackers, pretzels, cereal; physical_form="solid"): solid_lag_min=5-10, matrix_coupling=0.55-0.75 (<= 0.25 if low-fat cereal), viscosity=0.28-0.35 (e.g., Cheetos/chips/pretzels/cereal: lag=8, coup=0.65, visc=0.32).
3. Chewy candy / gummies / fruit snacks (Gummy bears, fruit snacks, soft chews; physical_form="solid"): solid_lag_min=8-15, matrix_coupling=0.05-0.20, viscosity=0.30-0.38 (e.g., fruit snacks: lag=10, coup=0.10, visc=0.32).
4. Solid baked goods / soft cooked starch / soluble fiber (Cookies, frosted sugar cookies, buns, pastries, cake, plain oatmeal, cooked rice, pasta; physical_form="solid"): solid_lag_min=10-20, matrix_coupling=0.15-0.55 (higher with butter/frosting fat), viscosity=0.50-0.65 for baked goods/cookies/buns/pastries and 0.45-0.65 for oatmeal/rice/pasta (e.g., frosted sugar cookie: lag=15, coup=0.45, visc=0.55; plain oatmeal: lag=12, coup=0.20, visc=0.55).
5. Dense solid / cheesy / chewy matrix (Pizza, smoked brisket bowl, fried/sauced wings, butter chicken): solid_lag_min=25-45, matrix_coupling=0.70-0.90, viscosity=0.50-0.75 (e.g., brisket bowl/pizza: lag=35-45, coup=0.80-0.90, visc=0.60-0.70; wings: lag=30, coup=0.70, visc=0.50).`

	ingDisplay := strings.TrimSpace(in.IngredientsText)
	if ingDisplay == "" {
		ingDisplay = "(not provided)"
	}
	formDisplay := strings.TrimSpace(in.PhysicalForm)
	if formDisplay == "" {
		formDisplay = ClassifyPhysicalForm(in.Name, in.Category)
	}
	macroDisplay := formatNormalizedMacrosForPrompt(in)
	userPrompt := fmt.Sprintf(
		"Food: %s\nBrand: %s\nCategory: %s\nPhysical Form: %s\n%s\nIngredients: %s",
		strings.TrimSpace(in.Name),
		strings.TrimSpace(in.Brand),
		strings.TrimSpace(in.Category),
		formDisplay,
		macroDisplay,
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

	lag, coup, visc := ClampFoodMatrixForMacros(*parsed.SolidLagMin, *parsed.MatrixCoupling, *parsed.Viscosity, in)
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
