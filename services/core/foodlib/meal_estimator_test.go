package foodlib

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func makeTinyPNGBase64(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 120, B: 60, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestMealEstimator_MultiRoundToolCallingAndStrictJSON(t *testing.T) {
	store, _ := newTestStore(t)

	// Seed local food library
	if _, err := store.AddFood(FoodUpsertRequest{
		Name:        "Jasmine Rice",
		Category:    "Grain",
		ServingDesc: "150g cooked",
		CarbsG:      42.0,
		FatG:        0.5,
		ProteinG:    4.0,
		SugarG:      0.0,
		FiberG:      0.6,
		GiTier:      "fast",
	}); err != nil {
		t.Fatalf("seed local food: %v", err)
	}

	// Mock USDA server
	usdaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"totalHits": 1,
			"foods": [{
				"fdcId": 171477,
				"description": "Chicken, broilers or fryers, breast, grilled",
				"dataType": "SR Legacy",
				"servingSize": 100,
				"servingSizeUnit": "g",
				"foodNutrients": [
					{"nutrientId": 1005, "nutrientName": "Carbohydrate, by difference", "unitName": "G", "value": 0.0},
					{"nutrientId": 1004, "nutrientName": "Total lipid (fat)", "unitName": "G", "value": 3.6},
					{"nutrientId": 1003, "nutrientName": "Protein", "unitName": "G", "value": 31.0},
					{"nutrientId": 1079, "nutrientName": "Fiber, total dietary", "unitName": "G", "value": 0.0}
				]
			}]
		}`))
	}))
	defer usdaSrv.Close()

	// Mock Open Food Facts server
	offSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"products": [{
				"code": "004400001234",
				"product_name_en": "Salsa Verde",
				"brands": "Herdez",
				"serving_size": "30g",
				"serving_quantity": 30,
				"nutriments": {
					"carbohydrates_serving": 2.0,
					"sugars_serving": 1.0,
					"fat_serving": 0.0,
					"proteins_serving": 0.3,
					"fiber_serving": 0.5
				}
			}]
		}`))
	}))
	defer offSrv.Close()

	var mu sync.Mutex
	var rounds int
	var sawToolMessages []openRouterMessage
	var sawImageURL bool
	var sawAuthHeader string

	// Mock OpenRouter server: Round 1 asks for all 3 tools; Round 2 verifies tool responses and emits strict JSON.
	openRouterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		rounds++
		sawAuthHeader = r.Header.Get("Authorization")

		var req openRouterChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode openrouter req: %v", err)
		}

		// Check multimodal user payload
		if rounds == 1 {
			if parts, ok := req.Messages[1].Content.([]any); ok {
				for _, p := range parts {
					if m, ok := p.(map[string]any); ok && m["type"] == "image_url" {
						sawImageURL = true
					}
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"choices": [{
					"message": {
						"role": "assistant",
						"tool_calls": [
							{"id": "tc_1", "type": "function", "function": {"name": "search_local_library", "arguments": "{\"query\":\"jasmine rice\"}"}},
							{"id": "tc_2", "type": "function", "function": {"name": "search_usda", "arguments": "{\"query\":\"grilled chicken breast\"}"}},
							{"id": "tc_3", "type": "function", "function": {"name": "search_open_food_facts", "arguments": "{\"query\":\"salsa verde\"}"}}
						]
					}
				}]
			}`))
			return
		}

		for _, m := range req.Messages {
			if m.Role == "tool" {
				sawToolMessages = append(sawToolMessages, m)
			}
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"choices": [{
				"message": {
					"role": "assistant",
					"content": "{\"meal_name\":\"Chicken & Rice Bowl\",\"components\":[{\"name\":\"Jasmine Rice\",\"portion_desc\":\"150g cooked (user said full scoop)\",\"carbs_g\":42.0,\"fat_g\":0.5,\"protein_g\":4.0,\"fiber_g\":0.6,\"source_tool\":\"search_local_library\"},{\"name\":\"Grilled Chicken Breast\",\"portion_desc\":\"150g\",\"carbs_g\":0.0,\"fat_g\":5.4,\"protein_g\":46.5,\"fiber_g\":0.0,\"source_tool\":\"search_usda\"},{\"name\":\"Herdez Salsa Verde\",\"portion_desc\":\"30g\",\"carbs_g\":2.0,\"fat_g\":0.0,\"protein_g\":0.3,\"fiber_g\":0.5,\"source_tool\":\"search_open_food_facts\"}],\"totals\":{\"carbs_g\":999,\"fat_g\":0,\"protein_g\":0,\"fiber_g\":0},\"confidence\":\"High confidence: fork anchor + all 3 items grounded\"}"
				}
			}]
		}`))
	}))
	defer openRouterSrv.Close()

	usda := NewUSDAClient(USDAConfig{BaseURL: usdaSrv.URL, APIKey: "test-usda-key", Timeout: 5 * time.Second}, store)
	off := NewOFFClient(OFFConfig{BaseURL: offSrv.URL, Timeout: 5 * time.Second}, store)
	est := NewMealEstimator(OpenRouterConfig{
		BaseURL:     openRouterSrv.URL,
		Model:       "google/gemini-3.8-flash",
		APIKey:      "or-test-key",
		Timeout:     5 * time.Second,
		MaxImageDim: 1280,
	}, store, usda, off)

	resp, err := est.Estimate(context.Background(), MealEstimateRequest{
		Text:        "chicken rice bowl with salsa verde, full scoop rice",
		ImageBase64: makeTinyPNGBase64(t),
	})
	if err != nil {
		t.Fatalf("Estimate failed: %v", err)
	}

	if sawAuthHeader != "Bearer or-test-key" {
		t.Errorf("Authorization header = %q, want Bearer or-test-key", sawAuthHeader)
	}
	if !sawImageURL {
		t.Errorf("expected image_url content part to be sent to OpenRouter")
	}
	if rounds != 2 {
		t.Errorf("expected 2 OpenRouter rounds, got %d", rounds)
	}
	if len(sawToolMessages) != 3 {
		t.Fatalf("expected 3 tool messages returned to OpenRouter, got %d", len(sawToolMessages))
	}

	// Verify tool output contents were forwarded to OpenRouter
	toolText := sawToolMessages[0].Content.(string) + sawToolMessages[1].Content.(string) + sawToolMessages[2].Content.(string)
	if !strings.Contains(toolText, "Jasmine Rice") || !strings.Contains(toolText, "broilers or fryers") || !strings.Contains(toolText, "Salsa Verde") {
		t.Errorf("expected all 3 tool lookup results in tool messages, got %s", toolText)
	}

	if resp.SourceConfidence != "ai_estimate" {
		t.Errorf("SourceConfidence = %q, want ai_estimate", resp.SourceConfidence)
	}
	if resp.ToolCallsMade != 3 {
		t.Errorf("ToolCallsMade = %d, want 3", resp.ToolCallsMade)
	}
	if len(resp.Components) != 3 {
		t.Fatalf("len(Components) = %d, want 3", len(resp.Components))
	}
	// Totals must be deterministically recomputed from components (ignoring bogus 999 in model output)
	if resp.Totals.CarbsG != 44.0 || resp.Totals.FatG != 5.9 || resp.Totals.ProteinG != 50.8 || resp.Totals.FiberG != 1.1 {
		t.Errorf("unexpected recomputed Totals: %+v", resp.Totals)
	}
}

func TestParseMealEstimateJSON_ValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{name: "non-json", raw: "Here is your meal breakdown without json."},
		{name: "empty components", raw: `{"meal_name":"Empty","components":[],"totals":{},"confidence":"low"}`},
		{name: "missing name", raw: `{"meal_name":"Bad","components":[{"name":"","portion_desc":"100g","carbs_g":10,"fat_g":1,"protein_g":2,"fiber_g":1}]}`},
		{name: "missing portion", raw: `{"meal_name":"Bad","components":[{"name":"Rice","portion_desc":"","carbs_g":10,"fat_g":1,"protein_g":2,"fiber_g":1}]}`},
		{name: "negative macro", raw: `{"meal_name":"Bad","components":[{"name":"Rice","portion_desc":"100g","carbs_g":-5,"fat_g":1,"protein_g":2,"fiber_g":1}]}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseMealEstimateJSON(tc.raw)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			var estErr *EstimatorError
			if !errors.As(err, &estErr) || estErr.HTTPStatus != http.StatusBadGateway {
				t.Fatalf("expected 502 EstimatorError, got %v", err)
			}
		})
	}
}

func TestMealEstimateHandler_HTTPAndRoutePrecedence(t *testing.T) {
	store, _ := newTestStore(t)
	off := NewOFFClient(OFFConfig{}, store)

	// Unconfigured estimator (no OPENROUTER_API_KEY) -> 503
	hUnconfigured := NewHandler(store, off, nil).WithMealEstimator(NewMealEstimator(OpenRouterConfig{}, store, nil, off))
	mux := http.NewServeMux()
	// Register wildcard /api/meals/{id} alongside /api/meals/estimate to verify route precedence
	mux.HandleFunc("/api/meals/{id}", func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("/api/meals/{id} unexpectedly matched %s", r.URL.Path)
	})
	hUnconfigured.RegisterRoutes(mux)

	// 1. Empty payload -> 400
	req := httptest.NewRequest(http.MethodPost, "/api/meals/estimate", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty payload status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}

	// 2. Unconfigured API key -> 503
	req = httptest.NewRequest(http.MethodPost, "/api/meals/estimate", strings.NewReader(`{"text":"2 eggs and toast"}`))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured status = %d, want 503 (body=%s)", rec.Code, rec.Body.String())
	}
}
