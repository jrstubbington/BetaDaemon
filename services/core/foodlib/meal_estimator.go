package foodlib

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"betadaemon/pkg/dbschema"
)

const (
	defaultOpenRouterBaseURL    = "https://openrouter.ai/api/v1"
	defaultOpenRouterModel      = "google/gemini-3.8-flash"
	defaultOpenRouterTimeoutSec = 45
	defaultOpenRouterMaxTokens  = 2048
	maxEstimateToolRounds       = 6
)

// OpenRouterConfig configures the OpenRouter meal estimation client.
type OpenRouterConfig struct {
	BaseURL     string
	Model       string
	APIKey      string
	Timeout     time.Duration
	MaxImageDim int
}

// EstimatorError represents a structured HTTP error from the Quick Estimate pipeline.
type EstimatorError struct {
	Code       string
	HTTPStatus int
	Message    string
	Err        error
}

func (e *EstimatorError) Error() string {
	return e.Message
}

func (e *EstimatorError) Unwrap() error {
	return e.Err
}

// MealEstimateRequest is the input payload for POST /api/meals/estimate.
type MealEstimateRequest struct {
	Text        string `json:"text,omitempty"`
	ImageBase64 string `json:"image_base64,omitempty"`
}

// MealEstimateComponent represents one grounded food component in an estimate.
type MealEstimateComponent struct {
	Name           string   `json:"name"`
	PortionDesc    string   `json:"portion_desc"`
	CarbsG         float64  `json:"carbs_g"`
	SugarG         float64  `json:"sugar_g"`
	FatG           float64  `json:"fat_g"`
	ProteinG       float64  `json:"protein_g"`
	FiberG         float64  `json:"fiber_g"`
	CaffeineMg     float64  `json:"caffeine_mg,omitempty"`
	AlcoholGrams   float64  `json:"alcohol_grams,omitempty"`
	GiTier         string   `json:"gi_tier,omitempty"`
	GlycemicIndex  int      `json:"glycemic_index,omitempty"`
	PhysicalForm   string   `json:"physical_form,omitempty"`
	SolidLagMin    *float64 `json:"solid_lag_min,omitempty"`
	MatrixCoupling *float64 `json:"matrix_coupling,omitempty"`
	Viscosity      *float64 `json:"viscosity,omitempty"`
	SourceTool     string   `json:"source_tool"`
}

// MealEstimateTotals holds the deterministic sum of component macros.
type MealEstimateTotals struct {
	CarbsG       float64 `json:"carbs_g"`
	SugarG       float64 `json:"sugar_g"`
	FatG         float64 `json:"fat_g"`
	ProteinG     float64 `json:"protein_g"`
	FiberG       float64 `json:"fiber_g"`
	CaffeineMg   float64 `json:"caffeine_mg,omitempty"`
	AlcoholGrams float64 `json:"alcohol_grams,omitempty"`
}

// MealEstimateResponse is the strict JSON response returned by POST /api/meals/estimate.
type MealEstimateResponse struct {
	MealName         string                  `json:"meal_name"`
	Components       []MealEstimateComponent `json:"components"`
	Totals           MealEstimateTotals      `json:"totals"`
	GiTier           string                  `json:"gi_tier,omitempty"`
	GlycemicIndex    int                     `json:"glycemic_index,omitempty"`
	PhysicalForm     string                  `json:"physical_form,omitempty"`
	SolidLagMin      *float64                `json:"solid_lag_min,omitempty"`
	MatrixCoupling   *float64                `json:"matrix_coupling,omitempty"`
	Viscosity        *float64                `json:"viscosity,omitempty"`
	MatrixSource     string                  `json:"matrix_source,omitempty"`
	MatrixRationale  string                  `json:"matrix_rationale,omitempty"`
	Confidence       string                  `json:"confidence"`
	SourceConfidence string                  `json:"source_confidence"`
	Model            string                  `json:"model"`
	ToolCallsMade    int                     `json:"tool_calls_made"`
}

// MealEstimator orchestrates OpenRouter vision/text meal decomposition with tool-grounded nutrition lookups.
type MealEstimator struct {
	cfg        OpenRouterConfig
	httpClient *http.Client
	store      *Store
	usda       *USDAClient
	off        *OFFClient
}

// NewMealEstimatorFromEnv constructs a MealEstimator using OPENROUTER_* environment variables.
func NewMealEstimatorFromEnv(store *Store, usda *USDAClient, off *OFFClient) *MealEstimator {
	baseURL := strings.TrimSpace(os.Getenv("OPENROUTER_BASE_URL"))
	if baseURL == "" {
		baseURL = defaultOpenRouterBaseURL
	}
	model := strings.TrimSpace(os.Getenv("OPENROUTER_MODEL"))
	if model == "" {
		model = defaultOpenRouterModel
	}
	apiKey := strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY"))

	timeoutSec := defaultOpenRouterTimeoutSec
	if rawTimeout := strings.TrimSpace(os.Getenv("OPENROUTER_TIMEOUT_SEC")); rawTimeout != "" {
		if parsed, err := strconv.Atoi(rawTimeout); err == nil && parsed > 0 {
			timeoutSec = parsed
		}
	}

	return NewMealEstimator(OpenRouterConfig{
		BaseURL:     baseURL,
		Model:       model,
		APIKey:      apiKey,
		Timeout:     time.Duration(timeoutSec) * time.Second,
		MaxImageDim: defaultMaxImageDim,
	}, store, usda, off)
}

// NewMealEstimator constructs a MealEstimator with explicit configuration.
func NewMealEstimator(cfg OpenRouterConfig, store *Store, usda *USDAClient, off *OFFClient) *MealEstimator {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		cfg.BaseURL = defaultOpenRouterBaseURL
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	if strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = defaultOpenRouterModel
	}
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	if cfg.Timeout <= 0 {
		cfg.Timeout = time.Duration(defaultOpenRouterTimeoutSec) * time.Second
	}
	if cfg.MaxImageDim <= 0 {
		cfg.MaxImageDim = defaultMaxImageDim
	}
	return &MealEstimator{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: cfg.Timeout},
		store:      store,
		usda:       usda,
		off:        off,
	}
}

// Estimate decomposes a meal description and/or plate photo into tool-grounded macronutrients.
func (e *MealEstimator) Estimate(ctx context.Context, req MealEstimateRequest) (*MealEstimateResponse, error) {
	if e == nil || strings.TrimSpace(e.cfg.APIKey) == "" {
		return nil, &EstimatorError{
			Code:       "estimator_unconfigured",
			HTTPStatus: http.StatusServiceUnavailable,
			Message:    "Quick Estimate requires OPENROUTER_API_KEY to be configured on the core service.",
		}
	}

	text := strings.TrimSpace(req.Text)
	rawImageB64 := strings.TrimSpace(req.ImageBase64)
	if text == "" && rawImageB64 == "" {
		return nil, &EstimatorError{
			Code:       "invalid_request",
			HTTPStatus: http.StatusBadRequest,
			Message:    "Provide a meal description, a plate photo, or both.",
		}
	}

	var imageDataURL string
	if rawImageB64 != "" {
		imgBytes, err := decodeBase64Image(rawImageB64)
		if err != nil || len(imgBytes) == 0 {
			return nil, &EstimatorError{
				Code:       "invalid_image",
				HTTPStatus: http.StatusBadRequest,
				Message:    fmt.Sprintf("Invalid image payload: %v", err),
				Err:        err,
			}
		}
		prepared, err := PrepareImageDataURL(imgBytes, e.cfg.MaxImageDim)
		if err != nil {
			return nil, &EstimatorError{
				Code:       "invalid_image",
				HTTPStatus: http.StatusBadRequest,
				Message:    fmt.Sprintf("Unsupported or corrupted image (JPEG/PNG required): %v", err),
				Err:        err,
			}
		}
		imageDataURL = prepared
	}

	userContent := buildEstimateUserContent(text, imageDataURL)
	messages := []openRouterMessage{
		{
			Role:    "system",
			Content: mealEstimatorSystemPrompt,
		},
		{
			Role:    "user",
			Content: userContent,
		},
	}

	tools := openRouterToolsSchema()
	toolCallsMade := 0

	hasImage := imageDataURL != ""
	for round := 0; round < maxEstimateToolRounds; round++ {
		msg, err := e.callOpenRouter(ctx, messages, tools)
		if err != nil {
			return nil, err
		}
		if len(msg.ToolCalls) == 0 {
			parsed, parseErr := parseMealEstimateJSON(extractMessageText(msg.Content), hasImage)
			if parseErr != nil {
				return nil, parseErr
			}
			parsed.SourceConfidence = dbschema.MealSourceAIEstimate
			parsed.Model = e.cfg.Model
			parsed.ToolCallsMade = toolCallsMade
			return parsed, nil
		}

		messages = append(messages, *msg)
		for _, tc := range msg.ToolCalls {
			toolCallsMade++
			resultJSON := e.executeToolCall(ctx, tc)
			messages = append(messages, openRouterMessage{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       tc.Function.Name,
				Content:    resultJSON,
			})
		}
	}

	// Final synthesis turn without tools if the model spent all rounds calling tools.
	msg, err := e.callOpenRouter(ctx, messages, nil)
	if err != nil {
		return nil, err
	}
	parsed, parseErr := parseMealEstimateJSON(extractMessageText(msg.Content), hasImage)
	if parseErr != nil {
		return nil, parseErr
	}
	parsed.SourceConfidence = dbschema.MealSourceAIEstimate
	parsed.Model = e.cfg.Model
	parsed.ToolCallsMade = toolCallsMade
	return parsed, nil
}

const mealEstimatorSystemPrompt = `You are a clinical nutrition estimation assistant for BetaDaemon (a type-1 diabetes glycemic modeling tool).
Your job is to decompose a meal description and/or plate photo into individual food components with realistic portions, ground every component's macros and food-matrix digestion properties using the provided nutrition database tools, and return ONLY strict JSON.

Rules:
1. Decompose the meal into discrete components (e.g., protein, starch/rice, sauce/dressing, vegetables, beverage) with realistic portions.
2. When a photo is provided, use visible utensils (fork, spoon, knife), plates, bowls, cups, or packaging as scale anchors to estimate portion weights/volumes.
3. ALWAYS prioritize the user's explicit text hints for portion size, cooking method, or modifications (e.g. "half rice", "no dressing", "200g chicken", "diet soda").
4. Ground EVERY component's macros (including sugar_g) by calling the tools rather than guessing from memory:
   - Check search_local_library first for the user's saved foods (reuse its gi_tier, physical_form, food matrix, caffeine_mg, and alcohol_grams when present).
   - Use search_usda for generic/whole foods and restaurant-style base ingredients.
   - Use search_open_food_facts for packaged or restaurant-branded foods.
   Scale returned tool nutrition values proportionally to the estimated portion.
5. ALWAYS estimate sugar_g (total sugars, not just added sugars) on every component. NEVER leave sugar_g as 0 for cookies, baked goods, desserts, syrups, cereals, fruits, sauces, or sweetened drinks unless the nutrition source explicitly says 0g sugar.
6. Estimate physical digestion properties for each component (intrinsic structure, independent of portion size):
   - gi_tier: "very_slow" | "slow" | "medium" | "fast" | "rapid" (rapid is reserved for liquids/pure sugars; baked/refined starches max out at fast)
   - physical_form: "solid" | "semi_solid" | "liquid"
   - solid_lag_min (0 to 60 min): mechanical trituration lag before gastric emptying begins
   - matrix_coupling (0.0 to 1.0): physical fat-starch/protein entanglement (low-fat foods with fat < 10% of macros stay <= 0.25)
   - viscosity (0.0 to 1.0): gastric chyme bulk/viscosity. Non-liquid items MUST keep viscosity > 0.26 so they never trigger liquid gastric emptying.
   Calibration bands:
   - Thin/blended liquids (coffee, soda, juice, milk, smoothie; physical_form="liquid"): solid_lag_min=0-5, matrix_coupling=0.05-0.20, viscosity=0.05-0.20
   - Crisp/extruded dry snacks (chips, crackers, pretzels, cereal; physical_form="solid"): solid_lag_min=5-10, matrix_coupling=0.15-0.75 (<=0.25 if low-fat), viscosity=0.28-0.35
   - Chewy candy/gummies (physical_form="solid"): solid_lag_min=8-15, matrix_coupling=0.05-0.20, viscosity=0.30-0.38
   - Solid baked goods/cookies/bread/oatmeal/rice/pasta (physical_form="solid"): solid_lag_min=10-20, matrix_coupling=0.15-0.55, viscosity=0.45-0.65
   - Dense cheesy/fatty mixed solids (pizza, burger, brisket, steak; physical_form="solid"): solid_lag_min=25-45, matrix_coupling=0.70-0.90, viscosity=0.50-0.75
   Also estimate caffeine_mg and alcohol_grams when applicable (0 if none).
7. Return ONLY a valid JSON object (no markdown fences, no commentary) with this exact schema:
{
  "meal_name": "short descriptive meal title",
  "components": [
    {
      "name": "component name",
      "portion_desc": "estimated portion (e.g. 150g or 1 cup)",
      "carbs_g": 0.0,
      "sugar_g": 0.0,
      "fat_g": 0.0,
      "protein_g": 0.0,
      "fiber_g": 0.0,
      "caffeine_mg": 0.0,
      "alcohol_grams": 0.0,
      "gi_tier": "medium",
      "physical_form": "solid",
      "solid_lag_min": 15.0,
      "matrix_coupling": 0.35,
      "viscosity": 0.50,
      "source_tool": "search_local_library | search_usda | search_open_food_facts"
    }
  ],
  "totals": {
    "carbs_g": 0.0,
    "sugar_g": 0.0,
    "fat_g": 0.0,
    "protein_g": 0.0,
    "fiber_g": 0.0,
    "caffeine_mg": 0.0,
    "alcohol_grams": 0.0
  },
  "matrix_rationale": "1 concise sentence citing physical matrix and sugar cues",
  "confidence": "brief note on portion certainty, visual anchors used, or assumptions"
}`

func buildEstimateUserContent(text, imageDataURL string) any {
	if imageDataURL == "" {
		return text
	}
	parts := []map[string]any{}
	if text != "" {
		parts = append(parts, map[string]any{
			"type": "text",
			"text": "User meal description / portion hints (prioritize these): " + text,
		})
	} else {
		parts = append(parts, map[string]any{
			"type": "text",
			"text": "Analyze this plate photo, use visible plates/utensils as scale anchors, look up each component with the nutrition tools, and return strict JSON.",
		})
	}
	parts = append(parts, map[string]any{
		"type": "image_url",
		"image_url": map[string]any{
			"url": imageDataURL,
		},
	})
	return parts
}

type openRouterChatRequest struct {
	Model       string               `json:"model"`
	Messages    []openRouterMessage  `json:"messages"`
	Tools       []openRouterToolSpec `json:"tools,omitempty"`
	ToolChoice  string               `json:"tool_choice,omitempty"`
	Temperature float64              `json:"temperature"`
	MaxTokens   int                  `json:"max_tokens"`
}

type openRouterMessage struct {
	Role       string               `json:"role"`
	Content    any                  `json:"content,omitempty"`
	ToolCalls  []openRouterToolCall `json:"tool_calls,omitempty"`
	ToolCallID string               `json:"tool_call_id,omitempty"`
	Name       string               `json:"name,omitempty"`
}

type openRouterToolSpec struct {
	Type     string                     `json:"type"`
	Function openRouterToolFunctionSpec `json:"function"`
}

type openRouterToolFunctionSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type openRouterToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type openRouterChatResponse struct {
	Choices []struct {
		Message openRouterMessage `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Code    any    `json:"code"`
	} `json:"error,omitempty"`
}

func openRouterToolsSchema() []openRouterToolSpec {
	queryParam := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "Concise food search query (e.g. 'grilled chicken breast', 'white basmati rice').",
			},
		},
		"required": []string{"query"},
	}
	return []openRouterToolSpec{
		{
			Type: "function",
			Function: openRouterToolFunctionSpec{
				Name:        "search_local_library",
				Description: "Search the user's saved BetaDaemon Food Library first for exact personal foods and portions.",
				Parameters:  queryParam,
			},
		},
		{
			Type: "function",
			Function: openRouterToolFunctionSpec{
				Name:        "search_usda",
				Description: "Query USDA FoodData Central for standard whole foods, cooked dishes, and branded items.",
				Parameters:  queryParam,
			},
		},
		{
			Type: "function",
			Function: openRouterToolFunctionSpec{
				Name:        "search_open_food_facts",
				Description: "Query Open Food Facts for packaged or restaurant-branded food nutrition.",
				Parameters:  queryParam,
			},
		},
	}
}

func (e *MealEstimator) callOpenRouter(ctx context.Context, messages []openRouterMessage, tools []openRouterToolSpec) (*openRouterMessage, error) {
	reqPayload := openRouterChatRequest{
		Model:       e.cfg.Model,
		Messages:    messages,
		Temperature: 0.1,
		MaxTokens:   defaultOpenRouterMaxTokens,
	}
	if len(tools) > 0 {
		reqPayload.Tools = tools
		reqPayload.ToolChoice = "auto"
	}

	rawBody, err := json.Marshal(reqPayload)
	if err != nil {
		return nil, &EstimatorError{
			Code:       "estimator_encode_error",
			HTTPStatus: http.StatusInternalServerError,
			Message:    fmt.Sprintf("Failed to encode OpenRouter request: %v", err),
			Err:        err,
		}
	}

	endpoint := e.cfg.BaseURL + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return nil, &EstimatorError{
			Code:       "estimator_request_error",
			HTTPStatus: http.StatusBadGateway,
			Message:    fmt.Sprintf("Failed to build OpenRouter request: %v", err),
			Err:        err,
		}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.cfg.APIKey)
	req.Header.Set("X-Title", "BetaDaemon")

	resp, err := e.httpClient.Do(req)
	if err != nil {
		return nil, &EstimatorError{
			Code:       "estimator_unreachable",
			HTTPStatus: http.StatusBadGateway,
			Message:    fmt.Sprintf("OpenRouter request failed: %v", err),
			Err:        err,
		}
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, &EstimatorError{
			Code:       "estimator_read_error",
			HTTPStatus: http.StatusBadGateway,
			Message:    fmt.Sprintf("Failed reading OpenRouter response: %v", err),
			Err:        err,
		}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := fmt.Sprintf("OpenRouter returned HTTP %d", resp.StatusCode)
		var errEnv openRouterChatResponse
		if json.Unmarshal(respBody, &errEnv) == nil && errEnv.Error != nil && strings.TrimSpace(errEnv.Error.Message) != "" {
			msg = fmt.Sprintf("OpenRouter returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(errEnv.Error.Message))
		}
		return nil, &EstimatorError{
			Code:       "estimator_upstream_error",
			HTTPStatus: http.StatusBadGateway,
			Message:    msg,
		}
	}

	var parsed openRouterChatResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, &EstimatorError{
			Code:       "estimator_invalid_response",
			HTTPStatus: http.StatusBadGateway,
			Message:    fmt.Sprintf("OpenRouter returned invalid JSON envelope: %v", err),
			Err:        err,
		}
	}
	if len(parsed.Choices) == 0 {
		return nil, &EstimatorError{
			Code:       "estimator_invalid_response",
			HTTPStatus: http.StatusBadGateway,
			Message:    "OpenRouter returned zero choices.",
		}
	}
	msg := parsed.Choices[0].Message
	return &msg, nil
}

func (e *MealEstimator) executeToolCall(ctx context.Context, tc openRouterToolCall) string {
	var args struct {
		Query string `json:"query"`
	}
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
		return marshalToolResult(map[string]any{
			"results": []any{},
			"error":   fmt.Sprintf("invalid tool arguments: %v", err),
		})
	}
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return marshalToolResult(map[string]any{
			"results": []any{},
			"note":    "empty query",
		})
	}

	switch tc.Function.Name {
	case "search_local_library":
		if e.store == nil {
			return marshalToolResult(map[string]any{"results": []any{}, "note": "local food library unavailable"})
		}
		items, err := e.store.SearchFoods(query, 8)
		if err != nil {
			return marshalToolResult(map[string]any{"results": []any{}, "note": err.Error()})
		}
		type localHit struct {
			ID             int      `json:"id"`
			Name           string   `json:"name"`
			Brand          string   `json:"brand,omitempty"`
			Category       string   `json:"category,omitempty"`
			ServingDesc    string   `json:"serving_desc"`
			ServingWeightG *float64 `json:"serving_weight_g,omitempty"`
			CarbsG         float64  `json:"carbs_g"`
			FatG           float64  `json:"fat_g"`
			ProteinG       float64  `json:"protein_g"`
			FiberG         float64  `json:"fiber_g"`
			SugarG         float64  `json:"sugar_g"`
			GiTier         string   `json:"gi_tier,omitempty"`
			GlycemicIndex  int      `json:"glycemic_index,omitempty"`
			PhysicalForm   string   `json:"physical_form,omitempty"`
			SolidLagMin    *float64 `json:"solid_lag_min,omitempty"`
			MatrixCoupling *float64 `json:"matrix_coupling,omitempty"`
			Viscosity      *float64 `json:"viscosity,omitempty"`
			CaffeineMg     float64  `json:"caffeine_mg,omitempty"`
			AlcoholGrams   float64  `json:"alcohol_grams,omitempty"`
		}
		hits := make([]localHit, 0, len(items))
		for _, f := range items {
			hits = append(hits, localHit{
				ID:             f.ID,
				Name:           f.Name,
				Brand:          f.Brand,
				Category:       f.Category,
				ServingDesc:    f.ServingDesc,
				ServingWeightG: f.ServingWeightG,
				CarbsG:         f.CarbsG,
				FatG:           f.FatG,
				ProteinG:       f.ProteinG,
				FiberG:         f.FiberG,
				SugarG:         f.SugarG,
				GiTier:         f.GiTier,
				GlycemicIndex:  f.GlycemicIndex,
				PhysicalForm:   f.PhysicalForm,
				SolidLagMin:    f.SolidLagMin,
				MatrixCoupling: f.MatrixCoupling,
				Viscosity:      f.Viscosity,
				CaffeineMg:     f.CaffeineMg,
				AlcoholGrams:   f.AlcoholGrams,
			})
		}
		return marshalToolResult(map[string]any{
			"tool":    "search_local_library",
			"query":   query,
			"results": hits,
		})

	case "search_usda":
		if e.usda == nil || !e.usda.Enabled() {
			return marshalToolResult(map[string]any{"results": []any{}, "note": "USDA FoodData Central client is disabled"})
		}
		records, _, err := e.usda.SearchFoods(ctx, query, nil, 6)
		if err != nil {
			return marshalToolResult(map[string]any{"results": []any{}, "note": err.Error()})
		}
		type usdaHit struct {
			FdcID          int      `json:"fdc_id"`
			DataType       string   `json:"data_type"`
			Name           string   `json:"name"`
			Brand          string   `json:"brand,omitempty"`
			ServingDesc    string   `json:"serving_description"`
			ServingWeightG *float64 `json:"serving_weight_g,omitempty"`
			CarbsG         float64  `json:"carbs_g"`
			FatG           float64  `json:"fat_g"`
			ProteinG       float64  `json:"protein_g"`
			FiberG         float64  `json:"fiber_g"`
			SugarG         float64  `json:"sugar_g"`
		}
		hits := make([]usdaHit, 0, len(records))
		for _, r := range records {
			hits = append(hits, usdaHit{
				FdcID:          r.FdcID,
				DataType:       r.DataType,
				Name:           r.Product.Name,
				Brand:          r.Product.Brand,
				ServingDesc:    r.Product.ServingDescription,
				ServingWeightG: r.Product.ServingWeightG,
				CarbsG:         r.Product.CarbsG,
				FatG:           r.Product.FatG,
				ProteinG:       r.Product.ProteinG,
				FiberG:         r.Product.FiberG,
				SugarG:         r.Product.SugarG,
			})
		}
		return marshalToolResult(map[string]any{
			"tool":    "search_usda",
			"query":   query,
			"results": hits,
		})

	case "search_open_food_facts":
		if e.off == nil {
			return marshalToolResult(map[string]any{"results": []any{}, "note": "Open Food Facts client unavailable"})
		}
		products, err := e.off.SearchProducts(ctx, query, 6)
		if err != nil {
			return marshalToolResult(map[string]any{"results": []any{}, "note": err.Error()})
		}
		type offHit struct {
			Name           string   `json:"name"`
			Brand          string   `json:"brand,omitempty"`
			ServingDesc    string   `json:"serving_description"`
			ServingWeightG *float64 `json:"serving_weight_g,omitempty"`
			CarbsG         float64  `json:"carbs_g"`
			FatG           float64  `json:"fat_g"`
			ProteinG       float64  `json:"protein_g"`
			FiberG         float64  `json:"fiber_g"`
			SugarG         float64  `json:"sugar_g"`
		}
		hits := make([]offHit, 0, len(products))
		for _, p := range products {
			hits = append(hits, offHit{
				Name:           p.Name,
				Brand:          p.Brand,
				ServingDesc:    p.ServingDescription,
				ServingWeightG: p.ServingWeightG,
				CarbsG:         p.CarbsG,
				FatG:           p.FatG,
				ProteinG:       p.ProteinG,
				FiberG:         p.FiberG,
				SugarG:         p.SugarG,
			})
		}
		return marshalToolResult(map[string]any{
			"tool":    "search_open_food_facts",
			"query":   query,
			"results": hits,
		})

	default:
		return marshalToolResult(map[string]any{
			"results": []any{},
			"error":   fmt.Sprintf("unknown tool %q", tc.Function.Name),
		})
	}
}

func marshalToolResult(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return `{"results":[],"error":"marshal failed"}`
	}
	return string(b)
}

func extractMessageText(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case []any:
		var sb strings.Builder
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if txt, ok := m["text"].(string); ok {
					sb.WriteString(txt)
				}
			}
		}
		return sb.String()
	default:
		return ""
	}
}

type rawMealEstimateOutput struct {
	MealName   string `json:"meal_name"`
	Components []struct {
		Name           string   `json:"name"`
		PortionDesc    string   `json:"portion_desc"`
		CarbsG         float64  `json:"carbs_g"`
		SugarG         float64  `json:"sugar_g"`
		FatG           float64  `json:"fat_g"`
		ProteinG       float64  `json:"protein_g"`
		FiberG         float64  `json:"fiber_g"`
		CaffeineMg     float64  `json:"caffeine_mg"`
		AlcoholGrams   float64  `json:"alcohol_grams"`
		GiTier         string   `json:"gi_tier"`
		GlycemicIndex  int      `json:"glycemic_index"`
		PhysicalForm   string   `json:"physical_form"`
		SolidLagMin    *float64 `json:"solid_lag_min"`
		MatrixCoupling *float64 `json:"matrix_coupling"`
		Viscosity      *float64 `json:"viscosity"`
		SourceTool     string   `json:"source_tool"`
	} `json:"components"`
	Totals struct {
		CarbsG       float64 `json:"carbs_g"`
		SugarG       float64 `json:"sugar_g"`
		FatG         float64 `json:"fat_g"`
		ProteinG     float64 `json:"protein_g"`
		FiberG       float64 `json:"fiber_g"`
		CaffeineMg   float64 `json:"caffeine_mg"`
		AlcoholGrams float64 `json:"alcohol_grams"`
	} `json:"totals"`
	GiTier          string   `json:"gi_tier"`
	GlycemicIndex   int      `json:"glycemic_index"`
	PhysicalForm    string   `json:"physical_form"`
	SolidLagMin     *float64 `json:"solid_lag_min"`
	MatrixCoupling  *float64 `json:"matrix_coupling"`
	Viscosity       *float64 `json:"viscosity"`
	MatrixRationale string   `json:"matrix_rationale"`
	Confidence      string   `json:"confidence"`
}

func isValidMacroValue(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0
}

func clampFoodMatrixWithLiquidGuard(lag, coup, visc float64, in FoodMatrixInput) (float64, float64, float64) {
	l, cp, v := ClampFoodMatrixForMacros(lag, coup, visc, in)
	if !strings.EqualFold(in.PhysicalForm, PhysicalFormLiquid) && v > 0 && v <= 0.26 {
		newV, _, changed := ReclassifyStaleLowViscosity(in.Name, in.Category, in.PhysicalForm, "", in.IngredientsText, "", v)
		if changed && newV > 0.26 {
			v = newV
		} else {
			v = 0.28
		}
	}
	return l, cp, v
}

func parseMealEstimateJSON(raw string, hasImage bool) (*MealEstimateResponse, error) {
	jsonBody := extractJSONObject(raw)
	if jsonBody == "" {
		return nil, &EstimatorError{
			Code:       "estimator_invalid_response",
			HTTPStatus: http.StatusBadGateway,
			Message:    "Model returned non-JSON output while estimating meal.",
		}
	}

	var parsed rawMealEstimateOutput
	if err := json.Unmarshal([]byte(jsonBody), &parsed); err != nil {
		return nil, &EstimatorError{
			Code:       "estimator_invalid_response",
			HTTPStatus: http.StatusBadGateway,
			Message:    fmt.Sprintf("Failed to parse meal estimate JSON: %v", err),
			Err:        err,
		}
	}

	if len(parsed.Components) == 0 {
		return nil, &EstimatorError{
			Code:       "estimator_invalid_response",
			HTTPStatus: http.StatusBadGateway,
			Message:    "Model returned zero food components.",
		}
	}

	matrixSrc := MatrixSourceLLMNameOnly
	if hasImage {
		matrixSrc = MatrixSourceLLMScan
	}

	components := make([]MealEstimateComponent, 0, len(parsed.Components))
	matrixComps := make([]MealMatrixComponent, 0, len(parsed.Components))
	var sumCarbs, sumSugar, sumFat, sumProtein, sumFiber, sumCaffeine, sumAlcohol float64
	var giWeightedSum, carbsForGI float64

	var macroFormCount, macroLiquidCount, macroSemiSolidCount, macroSolidCount int
	var allLiquidCount, allSemiSolidCount, allSolidCount int

	for i, c := range parsed.Components {
		name := strings.TrimSpace(c.Name)
		portion := strings.TrimSpace(c.PortionDesc)
		if name == "" || portion == "" {
			return nil, &EstimatorError{
				Code:       "estimator_invalid_response",
				HTTPStatus: http.StatusBadGateway,
				Message:    fmt.Sprintf("Component %d is missing name or portion_desc.", i+1),
			}
		}
		if !isValidMacroValue(c.CarbsG) || !isValidMacroValue(c.SugarG) ||
			!isValidMacroValue(c.FatG) || !isValidMacroValue(c.ProteinG) ||
			!isValidMacroValue(c.FiberG) || !isValidMacroValue(c.CaffeineMg) ||
			!isValidMacroValue(c.AlcoholGrams) {
			return nil, &EstimatorError{
				Code:       "estimator_invalid_response",
				HTTPStatus: http.StatusBadGateway,
				Message:    fmt.Sprintf("Component %q contains invalid negative or non-finite macronutrients.", name),
			}
		}

		carbs := round1(c.CarbsG)
		sugar := round1(math.Min(c.SugarG, c.CarbsG))
		fat := round1(c.FatG)
		protein := round1(c.ProteinG)
		fiber := round1(math.Min(c.FiberG, c.CarbsG))
		caff := sanitizeCaffeineMg(c.CaffeineMg)
		if caff == 0 {
			caff = InferDefaultCaffeineMg(name)
		}
		alc := sanitizeAlcoholGrams(c.AlcoholGrams)

		form := NormalizePhysicalForm(c.PhysicalForm)
		if form == "" {
			form = ClassifyPhysicalForm(name, "")
		}

		switch form {
		case PhysicalFormLiquid:
			allLiquidCount++
		case PhysicalFormSemiSolid:
			allSemiSolidCount++
		default:
			allSolidCount++
		}
		if carbs > 0 || fat > 0 || protein > 0 {
			macroFormCount++
			switch form {
			case PhysicalFormLiquid:
				macroLiquidCount++
			case PhysicalFormSemiSolid:
				macroSemiSolidCount++
			default:
				macroSolidCount++
			}
		}

		tier := NormalizeGITier(c.GiTier)
		gi := c.GlycemicIndex
		if tier == "" && gi > 0 {
			tier = TierFromGI(gi)
		}
		if tier == "" {
			tier, gi, _, _ = InferGIFromMacrosAndName(name, "", "", carbs, sugar, fat, protein, fiber)
		} else if gi <= 0 {
			gi = CanonicalGI(tier)
		}
		tier, gi, _ = ClampGIForFood(tier, gi, name, carbs, sugar, fiber, fat, protein)

		if carbs > 0 && gi > 0 {
			giWeightedSum += float64(gi) * carbs
			carbsForGI += carbs
		}

		var lagPtr, coupPtr, viscPtr *float64
		if c.SolidLagMin != nil && c.MatrixCoupling != nil && c.Viscosity != nil {
			l, cp, v := clampFoodMatrixWithLiquidGuard(*c.SolidLagMin, *c.MatrixCoupling, *c.Viscosity, FoodMatrixInput{
				Name:         name,
				PhysicalForm: form,
				CarbsG:       carbs,
				SugarG:       sugar,
				FatG:         fat,
				ProteinG:     protein,
				FiberG:       fiber,
			})
			lagPtr, coupPtr, viscPtr = &l, &cp, &v
		}

		sumCarbs += carbs
		sumSugar += sugar
		sumFat += fat
		sumProtein += protein
		sumFiber += fiber
		sumCaffeine += caff
		sumAlcohol += alc

		srcTool := strings.TrimSpace(c.SourceTool)
		if srcTool == "" {
			srcTool = "ai_estimate"
		}

		components = append(components, MealEstimateComponent{
			Name:           name,
			PortionDesc:    portion,
			CarbsG:         carbs,
			SugarG:         sugar,
			FatG:           fat,
			ProteinG:       protein,
			FiberG:         fiber,
			CaffeineMg:     caff,
			AlcoholGrams:   alc,
			GiTier:         tier,
			GlycemicIndex:  gi,
			PhysicalForm:   form,
			SolidLagMin:    lagPtr,
			MatrixCoupling: coupPtr,
			Viscosity:      viscPtr,
			SourceTool:     srcTool,
		})

		mc := MealMatrixComponent{
			Servings:       1.0,
			CarbsG:         carbs,
			FatG:           fat,
			ProteinG:       protein,
			PhysicalForm:   form,
			SolidLagMin:    lagPtr,
			MatrixCoupling: coupPtr,
			Viscosity:      viscPtr,
		}
		if lagPtr != nil && coupPtr != nil && viscPtr != nil {
			mc.MatrixSource = matrixSrc
		}
		matrixComps = append(matrixComps, mc)
	}

	mealName := strings.TrimSpace(parsed.MealName)
	if mealName == "" {
		names := make([]string, 0, len(components))
		for _, c := range components {
			names = append(names, c.Name)
		}
		mealName = strings.Join(names, " + ")
	}

	totals := MealEstimateTotals{
		CarbsG:       round1(sumCarbs),
		SugarG:       round1(sumSugar),
		FatG:         round1(sumFat),
		ProteinG:     round1(sumProtein),
		FiberG:       round1(sumFiber),
		CaffeineMg:   round1(sumCaffeine),
		AlcoholGrams: round1(sumAlcohol),
	}

	var mealForm string
	if macroFormCount > 0 {
		if macroLiquidCount == macroFormCount {
			mealForm = PhysicalFormLiquid
		} else if macroSolidCount == 0 && macroSemiSolidCount > 0 {
			mealForm = PhysicalFormSemiSolid
		} else {
			mealForm = PhysicalFormSolid
		}
	} else {
		if allLiquidCount == len(components) {
			mealForm = PhysicalFormLiquid
		} else if allSolidCount == 0 && allSemiSolidCount > 0 {
			mealForm = PhysicalFormSemiSolid
		} else {
			mealForm = PhysicalFormSolid
		}
	}

	var mealTier string
	var mealGI int
	if carbsForGI > 0 {
		mealGI = int(math.Round(giWeightedSum / carbsForGI))
		mealTier = TierFromGI(mealGI)
	} else if t := NormalizeGITier(parsed.GiTier); t != "" {
		mealTier = t
		mealGI = CanonicalGI(t)
	} else if parsed.GlycemicIndex > 0 {
		mealGI = parsed.GlycemicIndex
		mealTier = TierFromGI(mealGI)
	} else {
		mealTier, mealGI, _, _ = InferGIFromMacrosAndName(mealName, "", "", totals.CarbsG, totals.SugarG, totals.FatG, totals.ProteinG, totals.FiberG)
	}
	mealTier, mealGI, _ = ClampGIForFood(mealTier, mealGI, mealName, totals.CarbsG, totals.SugarG, totals.FiberG, totals.FatG, totals.ProteinG)

	snap := ComputeWeightedMealMatrixSnapshot(matrixComps)
	var outMatrixSource string
	if snap.SolidLagMin != nil || snap.MatrixCoupling != nil || snap.Viscosity != nil {
		outMatrixSource = matrixSrc
	} else if parsed.SolidLagMin != nil && parsed.MatrixCoupling != nil && parsed.Viscosity != nil {
		l, cp, v := clampFoodMatrixWithLiquidGuard(*parsed.SolidLagMin, *parsed.MatrixCoupling, *parsed.Viscosity, FoodMatrixInput{
			Name:         mealName,
			PhysicalForm: mealForm,
			CarbsG:       totals.CarbsG,
			SugarG:       totals.SugarG,
			FatG:         totals.FatG,
			ProteinG:     totals.ProteinG,
			FiberG:       totals.FiberG,
		})
		snap.SolidLagMin = &l
		snap.MatrixCoupling = &cp
		snap.Viscosity = &v
		outMatrixSource = matrixSrc
	}

	return &MealEstimateResponse{
		MealName:         mealName,
		Components:       components,
		Totals:           totals,
		GiTier:           mealTier,
		GlycemicIndex:    mealGI,
		PhysicalForm:     mealForm,
		SolidLagMin:      snap.SolidLagMin,
		MatrixCoupling:   snap.MatrixCoupling,
		Viscosity:        snap.Viscosity,
		MatrixSource:     outMatrixSource,
		MatrixRationale:  strings.TrimSpace(parsed.MatrixRationale),
		Confidence:       strings.TrimSpace(parsed.Confidence),
		SourceConfidence: dbschema.MealSourceAIEstimate,
	}, nil
}
