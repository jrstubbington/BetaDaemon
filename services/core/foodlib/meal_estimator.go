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
	defaultOpenRouterMaxTokens  = 1536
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
	Name        string  `json:"name"`
	PortionDesc string  `json:"portion_desc"`
	CarbsG      float64 `json:"carbs_g"`
	FatG        float64 `json:"fat_g"`
	ProteinG    float64 `json:"protein_g"`
	FiberG      float64 `json:"fiber_g"`
	SourceTool  string  `json:"source_tool"`
}

// MealEstimateTotals holds the deterministic sum of component macros.
type MealEstimateTotals struct {
	CarbsG   float64 `json:"carbs_g"`
	FatG     float64 `json:"fat_g"`
	ProteinG float64 `json:"protein_g"`
	FiberG   float64 `json:"fiber_g"`
}

// MealEstimateResponse is the strict JSON response returned by POST /api/meals/estimate.
type MealEstimateResponse struct {
	MealName         string                  `json:"meal_name"`
	Components       []MealEstimateComponent `json:"components"`
	Totals           MealEstimateTotals      `json:"totals"`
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

	for round := 0; round < maxEstimateToolRounds; round++ {
		msg, err := e.callOpenRouter(ctx, messages, tools)
		if err != nil {
			return nil, err
		}
		if len(msg.ToolCalls) == 0 {
			parsed, parseErr := parseMealEstimateJSON(extractMessageText(msg.Content))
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
	parsed, parseErr := parseMealEstimateJSON(extractMessageText(msg.Content))
	if parseErr != nil {
		return nil, parseErr
	}
	parsed.SourceConfidence = dbschema.MealSourceAIEstimate
	parsed.Model = e.cfg.Model
	parsed.ToolCallsMade = toolCallsMade
	return parsed, nil
}

const mealEstimatorSystemPrompt = `You are a clinical nutrition estimation assistant for BetaDaemon (a type-1 diabetes glycemic modeling tool).
Your job is to decompose a meal description and/or plate photo into individual food components with realistic portions, ground every component's macros using the provided nutrition database tools, and return ONLY strict JSON.

Rules:
1. Decompose the meal into discrete components (e.g., protein, starch/rice, sauce/dressing, vegetables, beverage) with realistic portions.
2. When a photo is provided, use visible utensils (fork, spoon, knife), plates, bowls, cups, or packaging as scale anchors to estimate portion weights/volumes.
3. ALWAYS prioritize the user's explicit text hints for portion size, cooking method, or modifications (e.g. "half rice", "no dressing", "200g chicken", "diet soda").
4. Ground EVERY component's macros by calling the tools rather than guessing from memory:
   - Check search_local_library first for the user's saved foods.
   - Use search_usda for generic/whole foods and restaurant-style base ingredients.
   - Use search_open_food_facts for branded or packaged foods.
   Scale the returned tool nutrition values proportionally to the estimated portion.
5. Return ONLY a valid JSON object (no markdown fences, no commentary) with this exact schema:
{
  "meal_name": "short descriptive meal title",
  "components": [
    {
      "name": "component name",
      "portion_desc": "estimated portion (e.g. 150g or 1 cup)",
      "carbs_g": 0.0,
      "fat_g": 0.0,
      "protein_g": 0.0,
      "fiber_g": 0.0,
      "source_tool": "search_local_library | search_usda | search_open_food_facts"
    }
  ],
  "totals": {
    "carbs_g": 0.0,
    "fat_g": 0.0,
    "protein_g": 0.0,
    "fiber_g": 0.0
  },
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
		Name        string  `json:"name"`
		PortionDesc string  `json:"portion_desc"`
		CarbsG      float64 `json:"carbs_g"`
		FatG        float64 `json:"fat_g"`
		ProteinG    float64 `json:"protein_g"`
		FiberG      float64 `json:"fiber_g"`
		SourceTool  string  `json:"source_tool"`
	} `json:"components"`
	Totals struct {
		CarbsG   float64 `json:"carbs_g"`
		FatG     float64 `json:"fat_g"`
		ProteinG float64 `json:"protein_g"`
		FiberG   float64 `json:"fiber_g"`
	} `json:"totals"`
	Confidence string `json:"confidence"`
}

func isValidMacroValue(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0
}

func parseMealEstimateJSON(raw string) (*MealEstimateResponse, error) {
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

	components := make([]MealEstimateComponent, 0, len(parsed.Components))
	var sumCarbs, sumFat, sumProtein, sumFiber float64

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
		if !isValidMacroValue(c.CarbsG) || !isValidMacroValue(c.FatG) || !isValidMacroValue(c.ProteinG) || !isValidMacroValue(c.FiberG) {
			return nil, &EstimatorError{
				Code:       "estimator_invalid_response",
				HTTPStatus: http.StatusBadGateway,
				Message:    fmt.Sprintf("Component %q contains invalid negative or non-finite macronutrients.", name),
			}
		}

		carbs := round1(c.CarbsG)
		fat := round1(c.FatG)
		protein := round1(c.ProteinG)
		fiber := round1(c.FiberG)
		sumCarbs += carbs
		sumFat += fat
		sumProtein += protein
		sumFiber += fiber

		srcTool := strings.TrimSpace(c.SourceTool)
		if srcTool == "" {
			srcTool = "ai_estimate"
		}

		components = append(components, MealEstimateComponent{
			Name:        name,
			PortionDesc: portion,
			CarbsG:      carbs,
			FatG:        fat,
			ProteinG:    protein,
			FiberG:      fiber,
			SourceTool:  srcTool,
		})
	}

	mealName := strings.TrimSpace(parsed.MealName)
	if mealName == "" {
		names := make([]string, 0, len(components))
		for _, c := range components {
			names = append(names, c.Name)
		}
		mealName = strings.Join(names, " + ")
	}

	return &MealEstimateResponse{
		MealName:   mealName,
		Components: components,
		Totals: MealEstimateTotals{
			CarbsG:   round1(sumCarbs),
			FatG:     round1(sumFat),
			ProteinG: round1(sumProtein),
			FiberG:   round1(sumFiber),
		},
		Confidence:       strings.TrimSpace(parsed.Confidence),
		SourceConfidence: dbschema.MealSourceAIEstimate,
	}, nil
}
