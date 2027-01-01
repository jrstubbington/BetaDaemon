package foodlib

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png"
	"io"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultVLMURL      = "http://localhost:11434/v1"
	defaultVLMModel    = "qwen2.5vl:7b"
	defaultVLMAPIKey   = "ollama"
	defaultMaxImageDim = 1280

	// defaultVLMTimeoutSec covers a cold iGPU model load plus generation for
	// one photo label. FOODLIB_VLM_TIMEOUT_SEC may override it; non-positive
	// or unparseable overrides fall back to this default.
	defaultVLMTimeoutSec = 180
	// defaultVLMMaxTokens bounds generation so a runaway completion cannot
	// outlive the client timeout.
	defaultVLMMaxTokens = 1024
)

// VLMConfig configures the OpenAI-compatible local Vision LLM client.
type VLMConfig struct {
	BaseURL     string
	Model       string
	APIKey      string
	Timeout     time.Duration
	MaxImageDim int
}

// VLMError represents a structured, actionable failure from the VLM endpoint.
type VLMError struct {
	Code       string
	HTTPStatus int
	Message    string
	Err        error
}

func (e *VLMError) Error() string {
	return e.Message
}

func (e *VLMError) Unwrap() error {
	return e.Err
}

// ScannedFoodPreview is returned by barcode lookup and label scanner endpoints.
// It is never auto-persisted to SQLite.
type ScannedFoodPreview struct {
	Name               string    `json:"name"`
	Brand              string    `json:"brand"`
	Category           string    `json:"category"`
	ServingDesc        string    `json:"serving_desc"`
	ServingDescription string    `json:"serving_description"`
	ServingWeightG     *float64  `json:"serving_weight_g,omitempty"`
	CarbsG             float64   `json:"carbs_g"`
	SugarG             float64   `json:"sugar_g"`
	FiberG             float64   `json:"fiber_g"`
	FatG               float64   `json:"fat_g"`
	SaturatedFatG      *float64  `json:"saturated_fat_g,omitempty"`
	SodiumMg           *float64  `json:"sodium_mg,omitempty"`
	CaffeineMg         float64   `json:"caffeine_mg,omitempty"`
	AlcoholGrams       float64   `json:"alcohol_grams,omitempty"`
	ProteinG           float64   `json:"protein_g"`
	Kcal               *float64  `json:"kcal,omitempty"`
	IngredientsText    string    `json:"ingredients_text"`
	Barcode            string    `json:"barcode,omitempty"`
	GiTier             string    `json:"gi_tier"`
	GlycemicIndex      int       `json:"glycemic_index"`
	GiRationale        string    `json:"gi_rationale"`
	GiClamped          bool      `json:"gi_clamped"`
	IsLiquidRescue     bool      `json:"is_liquid_rescue"`
	Confidence         float64   `json:"confidence"`
	Source             string    `json:"source"`
	Cached             bool      `json:"cached,omitempty"`
	ExistingFood       *FoodItem `json:"existing_food,omitempty"`
	NovaGroup          *int      `json:"nova_group,omitempty"`
	NutriscoreGrade    string    `json:"nutriscore_grade,omitempty"`
	NutriscoreSource   string    `json:"nutriscore_source,omitempty"`
	NovaSource         string    `json:"nova_source,omitempty"`
	AdditivesCount     *int      `json:"additives_count,omitempty"`
	PhysicalForm       string    `json:"physical_form,omitempty"`
	SolidLagMin        *float64  `json:"solid_lag_min,omitempty"`
	MatrixCoupling     *float64  `json:"matrix_coupling,omitempty"`
	Viscosity          *float64  `json:"viscosity,omitempty"`
	MatrixSource       string    `json:"matrix_source,omitempty"`
	MatrixRationale    string    `json:"matrix_rationale,omitempty"`
	// SanityIssues lists deterministic OFF payload problems that made this
	// lookup suspect (suspect payloads should prompt a label scan in the UI).
	SanityIssues []OFFSanityIssue `json:"sanity_issues,omitempty"`
	// VLMFallbackRequired is true when the UI should prompt a label scan:
	// either OFF reported the payload suspect or the barcode was not found.
	VLMFallbackRequired bool `json:"vlm_fallback_required"`
	// VLMVerificationUsed is true only when the VLM text classifier actually
	// verified this lookup (suspect OFF payloads only).
	VLMVerificationUsed bool `json:"vlm_verification_used"`
}

// VLMClient communicates with an OpenAI-compatible /chat/completions server.
type VLMClient struct {
	cfg        VLMConfig
	httpClient *http.Client
}

// NewVLMClientFromEnv constructs a VLMClient from FOODLIB_VLM_* environment variables.
func NewVLMClientFromEnv() *VLMClient {
	baseURL := strings.TrimSpace(os.Getenv("FOODLIB_VLM_URL"))
	if baseURL == "" {
		baseURL = defaultVLMURL
	}
	model := strings.TrimSpace(os.Getenv("FOODLIB_VLM_MODEL"))
	if model == "" {
		model = defaultVLMModel
	}
	apiKey := strings.TrimSpace(os.Getenv("FOODLIB_VLM_API_KEY"))
	if apiKey == "" {
		apiKey = defaultVLMAPIKey
	}
	// 180s default covers cold iGPU model load plus generation for one photo
	// label; nonsensical overrides (non-positive or unparseable) fall back
	// to the default rather than disabling the timeout.
	timeoutSec := defaultVLMTimeoutSec
	if rawTimeout := strings.TrimSpace(os.Getenv("FOODLIB_VLM_TIMEOUT_SEC")); rawTimeout != "" {
		if parsed, err := strconv.Atoi(rawTimeout); err == nil && parsed > 0 {
			timeoutSec = parsed
		}
	}
	return NewVLMClient(VLMConfig{
		BaseURL:     baseURL,
		Model:       model,
		APIKey:      apiKey,
		Timeout:     time.Duration(timeoutSec) * time.Second,
		MaxImageDim: defaultMaxImageDim,
	})
}

// NewVLMClient constructs a VLMClient with explicit configuration.
func NewVLMClient(cfg VLMConfig) *VLMClient {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		cfg.BaseURL = defaultVLMURL
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	if strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = defaultVLMModel
	}
	if strings.TrimSpace(cfg.APIKey) == "" {
		cfg.APIKey = defaultVLMAPIKey
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = time.Duration(defaultVLMTimeoutSec) * time.Second
	}
	if cfg.MaxImageDim <= 0 {
		cfg.MaxImageDim = defaultMaxImageDim
	}
	return &VLMClient{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: cfg.Timeout},
	}
}

// Config returns the active VLM configuration.
func (c *VLMClient) Config() VLMConfig {
	return c.cfg
}

// CheckHealth performs a quick, non-blocking reachability check against {BaseURL}/models.
func (c *VLMClient) CheckHealth(ctx context.Context) (reachable bool, modelAvailable bool) {
	healthCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(healthCtx, http.MethodGet, c.cfg.BaseURL+"/models", nil)
	if err != nil {
		return false, false
	}
	if c.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, false
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return true, false
	}

	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return true, false
	}

	want := strings.ToLower(strings.TrimSpace(c.cfg.Model))
	wantBase := strings.TrimSuffix(want, ":latest")
	for _, m := range parsed.Data {
		got := strings.ToLower(strings.TrimSpace(m.ID))
		if got == want || strings.TrimSuffix(got, ":latest") == wantBase {
			return true, true
		}
	}
	return true, false
}

// PrepareImageDataURL validates an encoded JPEG or PNG image, proportionally downscales it
// in full natural color if either dimension exceeds maxDim, and returns a base64 data URL.
func PrepareImageDataURL(raw []byte, maxDim int) (string, error) {
	if len(raw) == 0 {
		return "", fmt.Errorf("empty image payload")
	}
	if maxDim <= 0 {
		maxDim = defaultMaxImageDim
	}

	img, format, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", fmt.Errorf("decode image (JPEG/PNG required): %w", err)
	}

	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return "", fmt.Errorf("invalid image dimensions %dx%d", w, h)
	}

	if w <= maxDim && h <= maxDim {
		mime := "image/jpeg"
		if strings.EqualFold(format, "png") {
			mime = "image/png"
		}
		return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(raw), nil
	}

	var newW, newH int
	if w >= h {
		newW = maxDim
		newH = int(math.Round(float64(h) * float64(maxDim) / float64(w)))
	} else {
		newH = maxDim
		newW = int(math.Round(float64(w) * float64(maxDim) / float64(h)))
	}
	if newW < 1 {
		newW = 1
	}
	if newH < 1 {
		newH = 1
	}

	resized := resizeBilinearRGBA(img, newW, newH)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, resized, &jpeg.Options{Quality: 88}); err != nil {
		return "", fmt.Errorf("encode resized JPEG: %w", err)
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(out.Bytes()), nil
}

func resizeBilinearRGBA(src image.Image, dstW, dstH int) *image.RGBA {
	bounds := src.Bounds()
	srcW, srcH := bounds.Dx(), bounds.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))

	if srcW == 1 && srcH == 1 {
		c := color.RGBAModel.Convert(src.At(bounds.Min.X, bounds.Min.Y)).(color.RGBA)
		for y := 0; y < dstH; y++ {
			for x := 0; x < dstW; x++ {
				dst.SetRGBA(x, y, c)
			}
		}
		return dst
	}

	scaleX := float64(srcW-1) / float64(maxInt(dstW-1, 1))
	scaleY := float64(srcH-1) / float64(maxInt(dstH-1, 1))

	for y := 0; y < dstH; y++ {
		sy := float64(y) * scaleY
		y0 := int(sy)
		y1 := y0 + 1
		if y1 >= srcH {
			y1 = srcH - 1
		}
		wy := sy - float64(y0)

		for x := 0; x < dstW; x++ {
			sx := float64(x) * scaleX
			x0 := int(sx)
			x1 := x0 + 1
			if x1 >= srcW {
				x1 = srcW - 1
			}
			wx := sx - float64(x0)

			c00 := color.RGBAModel.Convert(src.At(bounds.Min.X+x0, bounds.Min.Y+y0)).(color.RGBA)
			c10 := color.RGBAModel.Convert(src.At(bounds.Min.X+x1, bounds.Min.Y+y0)).(color.RGBA)
			c01 := color.RGBAModel.Convert(src.At(bounds.Min.X+x0, bounds.Min.Y+y1)).(color.RGBA)
			c11 := color.RGBAModel.Convert(src.At(bounds.Min.X+x1, bounds.Min.Y+y1)).(color.RGBA)

			w00 := (1 - wx) * (1 - wy)
			w10 := wx * (1 - wy)
			w01 := (1 - wx) * wy
			w11 := wx * wy

			r := uint8(math.Round(float64(c00.R)*w00 + float64(c10.R)*w10 + float64(c01.R)*w01 + float64(c11.R)*w11))
			g := uint8(math.Round(float64(c00.G)*w00 + float64(c10.G)*w10 + float64(c01.G)*w01 + float64(c11.G)*w11))
			b := uint8(math.Round(float64(c00.B)*w00 + float64(c10.B)*w10 + float64(c01.B)*w01 + float64(c11.B)*w11))
			a := uint8(math.Round(float64(c00.A)*w00 + float64(c10.A)*w10 + float64(c01.A)*w01 + float64(c11.A)*w11))

			dst.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: a})
		}
	}
	return dst
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// ScanLabel sends 1 or 2 full-color label images to the configured local VLM
// and returns a validated, GI-clamped ScannedFoodPreview.
func (c *VLMClient) ScanLabel(ctx context.Context, labelImg []byte, ingredientsImg []byte) (*ScannedFoodPreview, error) {
	labelURL, err := PrepareImageDataURL(labelImg, c.cfg.MaxImageDim)
	if err != nil {
		return nil, &VLMError{
			Code:       "invalid_image",
			HTTPStatus: http.StatusBadRequest,
			Message:    fmt.Sprintf("Invalid label image: %v", err),
			Err:        err,
		}
	}

	userParts := []any{
		map[string]any{
			"type": "text",
			"text": "Extract the nutrition facts and ingredients from the provided product label photo(s). Return strict JSON only.",
		},
		map[string]any{
			"type":      "image_url",
			"image_url": map[string]any{"url": labelURL},
		},
	}

	if len(ingredientsImg) > 0 {
		ingURL, err := PrepareImageDataURL(ingredientsImg, c.cfg.MaxImageDim)
		if err != nil {
			return nil, &VLMError{
				Code:       "invalid_image",
				HTTPStatus: http.StatusBadRequest,
				Message:    fmt.Sprintf("Invalid ingredients image: %v", err),
				Err:        err,
			}
		}
		userParts = append(userParts, map[string]any{
			"type":      "image_url",
			"image_url": map[string]any{"url": ingURL},
		})
	}

	systemPrompt := `You are a clinical nutrition label parser for a Type 1 Diabetes meal advisor.
Read the Nutrition Facts label (and optional Ingredients panel) and output ONLY one valid JSON object with NO markdown fences or commentary.
Required JSON keys:
{
  "name": string,
  "brand": string,
  "serving_description": string,
  "serving_weight_g": number or null,
  "carbs_g": number,
  "sugar_g": number,
  "fiber_g": number,
  "fat_g": number,
  "saturated_fat_g": number or null,
  "sodium_mg": number or null,
  "caffeine_mg": number or null,
  "alcohol_grams": number or null,
  "protein_g": number,
  "kcal_g": number or null,
  "ingredients_text": string,
  "gi_tier": "very_slow" | "slow" | "medium" | "fast" | "rapid",
  "gi_rationale": string,
  "physical_form": "solid" | "semi_solid" | "liquid",
  "solid_lag_min": number or null,
  "matrix_coupling": number or null,
  "viscosity": number or null,
  "matrix_rationale": string,
  "is_liquid_rescue": boolean,
  "confidence": number between 0 and 1
}
Extract per-serving values accurately (sodium_mg in milligrams per serving, or null if not visible on the label). For sugar_g, ALWAYS read Total Sugars (not just Added Sugars). Do not invent nutrition values not visible on the label; use 0 if a macro is 0g.
Food matrix guidance (intrinsic structure, independent of serving size):
- solid_lag_min (0-60 min): mechanical trituration lag (liquids 0-5, crisp/extruded 5-10, baked/cookies/oatmeal 10-20, dense/fatty/cheesy 25-45).
- matrix_coupling (0-1): fat-starch/protein entanglement (low-fat <10% of macros stay <=0.25; dense fatty/cheesy 0.70-0.90).
- viscosity (0-1): liquids 0.05-0.20, crisp/extruded 0.28-0.35, baked/cookies/oatmeal 0.50-0.65, dense/fatty/cheesy 0.50-0.75; non-liquids must stay > 0.26.`

	rawContent, err := c.chatCompletion(ctx, systemPrompt, userParts, c.cfg.Timeout)
	if err != nil {
		return nil, err
	}

	jsonBody := extractJSONObject(rawContent)
	if jsonBody == "" {
		return nil, &VLMError{
			Code:       "vlm_invalid_response",
			HTTPStatus: http.StatusBadGateway,
			Message:    "Local VLM returned non-JSON output while scanning label.",
		}
	}

	var parsed vlmLabelOutput
	if err := json.Unmarshal([]byte(jsonBody), &parsed); err != nil {
		return nil, &VLMError{
			Code:       "vlm_invalid_response",
			HTTPStatus: http.StatusBadGateway,
			Message:    fmt.Sprintf("Failed to parse JSON from local VLM: %v", err),
			Err:        err,
		}
	}

	carbs := sanitizeNonNeg(parsed.CarbsG.Value)
	sugars := sanitizeNonNeg(parsed.SugarG.Value)
	fiber := sanitizeNonNeg(parsed.FiberG.Value)
	fat := sanitizeNonNeg(parsed.FatG.Value)
	protein := sanitizeNonNeg(parsed.ProteinG.Value)

	if sugars > carbs {
		sugars = carbs
	}
	if fiber > carbs {
		fiber = carbs
	}

	carbs = round1(carbs)
	sugars = round1(sugars)
	fiber = round1(fiber)
	fat = round1(fat)
	protein = round1(protein)

	var saturatedFatG *float64
	if parsed.SaturatedFatG.Valid && parsed.SaturatedFatG.Value >= 0 {
		sf := sanitizeNonNeg(parsed.SaturatedFatG.Value)
		if fat > 0 && sf > fat {
			sf = fat
		}
		sf = round1(sf)
		saturatedFatG = &sf
	}

	var sodiumMg *float64
	if parsed.SodiumMg.Valid && parsed.SodiumMg.Value >= 0 {
		s := round1(sanitizeNonNeg(parsed.SodiumMg.Value))
		sodiumMg = &s
	}

	var servingWeight *float64
	if parsed.ServingWeightG.Valid && parsed.ServingWeightG.Value > 0 {
		w := round1(parsed.ServingWeightG.Value)
		servingWeight = &w
	}

	name := strings.TrimSpace(parsed.Name)
	if name == "" {
		name = "Scanned Food Item"
	}
	brand := strings.TrimSpace(parsed.Brand)
	servingDesc := strings.TrimSpace(parsed.ServingDescription)
	if servingDesc == "" {
		if servingWeight != nil {
			servingDesc = fmt.Sprintf("%.0fg", *servingWeight)
		} else {
			servingDesc = "1 serving"
		}
	}
	ingredients := strings.TrimSpace(parsed.IngredientsText)
	rationale := strings.TrimSpace(parsed.GIRationale)
	isRescue := parsed.IsLiquidRescue || IsLikelyLiquidRescue(name, "", carbs, sugars, fat, fiber)

	tier := NormalizeGITier(parsed.GITier)
	gi := CanonicalGI(tier)
	if tier == "" {
		inferredTier, inferredGI, inferredRescue, inferredRationale := InferGIFromMacrosAndName(name, brand, ingredients, carbs, sugars, fat, protein, fiber)
		tier = inferredTier
		gi = inferredGI
		isRescue = isRescue || inferredRescue
		rationale = AppendRationale(rationale, inferredRationale)
	}

	// Deterministic starch cap first (rapid is reserved for liquids/pure
	// sugars), then the macro clamp. Explicit user GI never passes here.
	finalTier, finalGI, changed := ClampGIForFood(tier, gi, name, carbs, sugars, fiber, fat, protein)
	if changed {
		clampRationale := fmt.Sprintf("Capped from %s to %s: refined/baked starch or macro safety clamp.", tier, finalTier)
		if finalTier != tier && NormalizeGITier(tier) == TierRapid && finalTier == TierFast {
			clampRationale = "Capped from rapid to fast: refined/baked starches max out at fast."
		}
		rationale = AppendRationale(rationale, clampRationale)
	}
	tier, gi = finalTier, finalGI
	wasClamped := changed

	var kcal *float64
	if parsed.KcalG.Valid {
		k := round1(sanitizeNonNeg(parsed.KcalG.Value))
		if !math.IsNaN(k) && !math.IsInf(k, 0) {
			kcal = &k
		}
	}

	conf := 0.8
	if parsed.Confidence.Valid {
		conf = parsed.Confidence.Value
		if math.IsNaN(conf) || math.IsInf(conf, 0) {
			conf = 0.8
		}
		if conf < 0 {
			conf = 0
		} else if conf > 1 {
			conf = 1
		}
	}

	physicalForm := NormalizePhysicalForm(parsed.PhysicalForm)
	if physicalForm == "" {
		physicalForm = ClassifyPhysicalForm(name, "")
	}
	var nutriscoreGrade, nutriscoreSource string
	if input, ok := BuildNutriScoreInput(servingWeight, carbs, fat, protein, sugars, fiber, saturatedFatG, sodiumMg, physicalForm); ok {
		if grade := ComputeNutriScore(input); grade != "" {
			nutriscoreGrade = grade
			nutriscoreSource = NutriScoreSourceComputed
		}
	}

	var caffeineMg float64
	if parsed.CaffeineMg.Valid && parsed.CaffeineMg.Value > 0 {
		caffeineMg = sanitizeCaffeineMg(parsed.CaffeineMg.Value)
	} else {
		caffeineMg = InferDefaultCaffeineMg(name)
	}
	var alcoholGrams float64
	if parsed.AlcoholGrams.Valid {
		alcoholGrams = sanitizeAlcoholGrams(parsed.AlcoholGrams.Value)
	}

	var solidLagPtr, matrixCouplingPtr, viscosityPtr *float64
	var matrixSource, matrixRationale string
	if parsed.SolidLagMin.Valid && parsed.MatrixCoupling.Valid && parsed.Viscosity.Valid {
		l, cp, v := clampFoodMatrixWithLiquidGuard(parsed.SolidLagMin.Value, parsed.MatrixCoupling.Value, parsed.Viscosity.Value, FoodMatrixInput{
			Name:            name,
			Brand:           brand,
			PhysicalForm:    physicalForm,
			CarbsG:          carbs,
			SugarG:          sugars,
			FatG:            fat,
			SaturatedFatG:   saturatedFatG,
			ProteinG:        protein,
			FiberG:          fiber,
			ServingWeightG:  servingWeight,
			IngredientsText: ingredients,
		})
		solidLagPtr = &l
		matrixCouplingPtr = &cp
		viscosityPtr = &v
		matrixSource = MatrixSourceLLMScan
		matrixRationale = strings.TrimSpace(parsed.MatrixRationale)
	}

	return &ScannedFoodPreview{
		Name:               name,
		Brand:              brand,
		Category:           "Uncategorized",
		ServingDesc:        servingDesc,
		ServingDescription: servingDesc,
		ServingWeightG:     servingWeight,
		CarbsG:             carbs,
		SugarG:             sugars,
		FiberG:             fiber,
		FatG:               fat,
		SaturatedFatG:      saturatedFatG,
		SodiumMg:           sodiumMg,
		CaffeineMg:         caffeineMg,
		AlcoholGrams:       alcoholGrams,
		ProteinG:           protein,
		Kcal:               kcal,
		IngredientsText:    ingredients,
		GiTier:             tier,
		GlycemicIndex:      gi,
		GiRationale:        rationale,
		GiClamped:          wasClamped,
		IsLiquidRescue:     isRescue,
		Confidence:         math.Round(conf*100) / 100,
		Source:             "vlm_scan",
		NutriscoreGrade:    nutriscoreGrade,
		NutriscoreSource:   nutriscoreSource,
		PhysicalForm:       physicalForm,
		SolidLagMin:        solidLagPtr,
		MatrixCoupling:     matrixCouplingPtr,
		Viscosity:          viscosityPtr,
		MatrixSource:       matrixSource,
		MatrixRationale:    matrixRationale,
	}, nil
}

// ClassifyFoodText runs a fast text-only classification against the local LLM
// using product name, brand, ingredients, and macros.
func (c *VLMClient) ClassifyFoodText(ctx context.Context, name, brand, ingredientsText string, carbsG, sugarG, fatG, proteinG, fiberG float64) (tier string, rationale string, isLiquidRescue bool, err error) {
	timeout := c.cfg.Timeout
	if timeout > 12*time.Second {
		timeout = 12 * time.Second
	}

	systemPrompt := `You classify food glycemic absorption speed for a Type 1 Diabetes physiological model.
Return ONLY valid JSON with keys: {"gi_tier": "very_slow"|"slow"|"medium"|"fast"|"rapid", "gi_rationale": string, "is_liquid_rescue": boolean}.`

	userText := fmt.Sprintf(
		"Classify this food:\nName: %s\nBrand: %s\nIngredients: %s\nPer serving: carbs=%.1fg, sugar=%.1fg, fiber=%.1fg, fat=%.1fg, protein=%.1fg",
		name, brand, ingredientsText, carbsG, sugarG, fiberG, fatG, proteinG,
	)

	rawContent, err := c.chatCompletion(ctx, systemPrompt, userText, timeout)
	if err != nil {
		return "", "", false, err
	}

	jsonBody := extractJSONObject(rawContent)
	if jsonBody == "" {
		return "", "", false, fmt.Errorf("non-JSON classification response")
	}

	var out struct {
		GITier         string `json:"gi_tier"`
		GIRationale    string `json:"gi_rationale"`
		IsLiquidRescue bool   `json:"is_liquid_rescue"`
	}
	if err := json.Unmarshal([]byte(jsonBody), &out); err != nil {
		return "", "", false, err
	}

	normTier := NormalizeGITier(out.GITier)
	if normTier == "" {
		return "", "", false, fmt.Errorf("unrecognized gi_tier %q", out.GITier)
	}
	return normTier, strings.TrimSpace(out.GIRationale), out.IsLiquidRescue, nil
}

func (c *VLMClient) chatCompletion(ctx context.Context, systemPrompt string, userContent any, timeout time.Duration) (string, error) {
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	payload := map[string]any{
		"model":       c.cfg.Model,
		"temperature": 0.1,
		// `think` is a native /api/chat field that Ollama's
		// OpenAI-compatible /v1/chat/completions endpoint ignores, so
		// Qwen3-VL would still emit reasoning tokens that consume the
		// context and latency budget. The OpenAI-compatible control
		// Ollama does honour here is `reasoning_effort: "none"`, which
		// maps to disabled thinking; `response_format` additionally
		// guarantees the response body is a JSON object so label
		// extraction cannot ramble into prose.
		"reasoning_effort": "none",
		// Bound generation so a runaway completion cannot outlive the
		// configured client timeout.
		"max_tokens": defaultVLMMaxTokens,
		// Force a valid JSON object response rather than free-form text.
		"response_format": map[string]any{"type": "json_object"},
		"messages": []map[string]any{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userContent},
		},
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, c.cfg.BaseURL+"/chat/completions", bytes.NewReader(bodyBytes))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return "", &VLMError{
				Code:       "request_canceled",
				HTTPStatus: http.StatusRequestTimeout,
				Message:    "Label scan request canceled.",
				Err:        err,
			}
		}
		return "", &VLMError{
			Code:       "vlm_unreachable",
			HTTPStatus: http.StatusServiceUnavailable,
			Message:    fmt.Sprintf("Local VLM unreachable at %s — ensure Ollama is running and model %s is pulled.", c.cfg.BaseURL, c.cfg.Model),
			Err:        err,
		}
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", &VLMError{
			Code:       "vlm_upstream_error",
			HTTPStatus: http.StatusBadGateway,
			Message:    fmt.Sprintf("Failed to read response from local VLM: %v", err),
			Err:        err,
		}
	}

	if resp.StatusCode == http.StatusNotFound || isModelNotFoundResponse(resp.StatusCode, respBytes) {
		return "", &VLMError{
			Code:       "vlm_model_missing",
			HTTPStatus: http.StatusServiceUnavailable,
			Message:    fmt.Sprintf("Configured VLM model %q was not found at %s — pull it first (e.g., `ollama pull %s`).", c.cfg.Model, c.cfg.BaseURL, c.cfg.Model),
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &VLMError{
			Code:       "vlm_upstream_error",
			HTTPStatus: http.StatusBadGateway,
			Message:    fmt.Sprintf("Local VLM at %s returned HTTP %d: %s", c.cfg.BaseURL, resp.StatusCode, strings.TrimSpace(string(respBytes))),
		}
	}

	// OpenAI-compatible envelope. Some providers return model reasoning in a
	// separate `reasoning` field; it is deliberately ignored here — the
	// `content` string remains the returned label contract.
	var completion struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBytes, &completion); err != nil {
		return "", &VLMError{
			Code:       "vlm_invalid_response",
			HTTPStatus: http.StatusBadGateway,
			Message:    fmt.Sprintf("Failed to decode /chat/completions envelope: %v", err),
			Err:        err,
		}
	}
	if len(completion.Choices) == 0 {
		return "", &VLMError{
			Code:       "vlm_invalid_response",
			HTTPStatus: http.StatusBadGateway,
			Message:    "Local VLM returned zero choices.",
		}
	}
	return completion.Choices[0].Message.Content, nil
}

func isModelNotFoundResponse(statusCode int, body []byte) bool {
	if statusCode != http.StatusBadRequest && statusCode != http.StatusNotFound {
		return false
	}
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "model") && (strings.Contains(lower, "not found") || strings.Contains(lower, "does not exist"))
}

type vlmLabelOutput struct {
	Name               string    `json:"name"`
	Brand              string    `json:"brand"`
	ServingDescription string    `json:"serving_description"`
	ServingWeightG     flexFloat `json:"serving_weight_g"`
	CarbsG             flexFloat `json:"carbs_g"`
	SugarG             flexFloat `json:"sugar_g"`
	FiberG             flexFloat `json:"fiber_g"`
	FatG               flexFloat `json:"fat_g"`
	SaturatedFatG      flexFloat `json:"saturated_fat_g"`
	SodiumMg           flexFloat `json:"sodium_mg"`
	CaffeineMg         flexFloat `json:"caffeine_mg"`
	AlcoholGrams       flexFloat `json:"alcohol_grams"`
	ProteinG           flexFloat `json:"protein_g"`
	KcalG              flexFloat `json:"kcal_g"`
	IngredientsText    string    `json:"ingredients_text"`
	GITier             string    `json:"gi_tier"`
	GIRationale        string    `json:"gi_rationale"`
	PhysicalForm       string    `json:"physical_form"`
	SolidLagMin        flexFloat `json:"solid_lag_min"`
	MatrixCoupling     flexFloat `json:"matrix_coupling"`
	Viscosity          flexFloat `json:"viscosity"`
	MatrixRationale    string    `json:"matrix_rationale"`
	IsLiquidRescue     bool      `json:"is_liquid_rescue"`
	Confidence         flexFloat `json:"confidence"`
}

// extractJSONObject strips reasoning blocks and markdown code fences and isolates
// the outermost JSON object from a model response.
func extractJSONObject(raw string) string {
	s := strings.TrimSpace(raw)
	for {
		startThink := strings.Index(strings.ToLower(s), "<think>")
		endThink := strings.Index(strings.ToLower(s), "</think>")
		if startThink >= 0 && endThink > startThink {
			s = strings.TrimSpace(s[:startThink] + s[endThink+len("</think>"):])
			continue
		}
		break
	}

	if strings.Contains(s, "```") {
		lines := strings.Split(s, "\n")
		var kept []string
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "```") {
				continue
			}
			kept = append(kept, line)
		}
		s = strings.TrimSpace(strings.Join(kept, "\n"))
	}

	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start < 0 || end <= start {
		return ""
	}
	return s[start : end+1]
}
