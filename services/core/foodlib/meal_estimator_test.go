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
			_, err := parseMealEstimateJSON(tc.raw, false)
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

func TestParseMealEstimateJSON_SugarMatrixGIAndBackwardCompat(t *testing.T) {
	// 1. Rich payload with sugar, GI, physical_form, food matrix, caffeine, and non-liquid viscosity guard.
	richRaw := `{
		"meal_name": "Cookies and Coffee",
		"components": [
			{
				"name": "Oatmeal Raisin Cookie",
				"portion_desc": "3 cookies",
				"carbs_g": 72.0,
				"sugar_g": 36.0,
				"fat_g": 15.0,
				"protein_g": 6.0,
				"fiber_g": 3.6,
				"gi_tier": "rapid",
				"physical_form": "solid",
				"solid_lag_min": 14.0,
				"matrix_coupling": 0.42,
				"viscosity": 0.15,
				"source_tool": "search_usda"
			},
			{
				"name": "Latte",
				"portion_desc": "1 cup",
				"carbs_g": 12.0,
				"sugar_g": 10.0,
				"fat_g": 4.0,
				"protein_g": 6.0,
				"fiber_g": 0.0,
				"caffeine_mg": 130.0,
				"gi_tier": "medium",
				"physical_form": "liquid",
				"solid_lag_min": 12.0,
				"matrix_coupling": 0.12,
				"viscosity": 0.12,
				"source_tool": "search_local_library"
			}
		],
		"matrix_rationale": "Baked cookie matrix paired with liquid latte.",
		"confidence": "medium"
	}`

	resp, err := parseMealEstimateJSON(richRaw, true)
	if err != nil {
		t.Fatalf("parseMealEstimateJSON rich failed: %v", err)
	}
	if resp.Totals.SugarG != 46.0 || resp.Totals.CarbsG != 84.0 || resp.Totals.CaffeineMg != 130.0 {
		t.Fatalf("unexpected Totals: %+v", resp.Totals)
	}
	if resp.Components[0].GiTier != TierMedium || resp.Components[0].GlycemicIndex != GIMedium {
		t.Errorf("cookie rapid should clamp via starch+fat safety clamp to medium/55, got %q (gi=%d)", resp.Components[0].GiTier, resp.Components[0].GlycemicIndex)
	}
	if resp.Components[0].Viscosity == nil || *resp.Components[0].Viscosity <= 0.26 {
		t.Errorf("solid cookie viscosity should be guarded above 0.26, got %v", resp.Components[0].Viscosity)
	}
	if resp.Components[1].SolidLagMin == nil || *resp.Components[1].SolidLagMin > 5.0 {
		t.Errorf("liquid latte lag should be clamped <= 5.0, got %v", resp.Components[1].SolidLagMin)
	}
	if resp.PhysicalForm != PhysicalFormSolid {
		t.Errorf("mixed cookie+latte form = %q, want solid", resp.PhysicalForm)
	}
	if resp.MatrixSource != MatrixSourceLLMScan {
		t.Errorf("hasImage=true matrix_source = %q, want %q", resp.MatrixSource, MatrixSourceLLMScan)
	}
	if resp.MatrixRationale == "" {
		t.Errorf("expected matrix_rationale preserved")
	}

	// 2. Minimal legacy JSON omitting all new optional fields still parses cleanly.
	minimalRaw := `{"meal_name":"Mystery Bowl","components":[{"name":"Rice","portion_desc":"1 cup","carbs_g":40,"fat_g":1,"protein_g":3,"fiber_g":1}],"confidence":"ok"}`
	minResp, err := parseMealEstimateJSON(minimalRaw, false)
	if err != nil {
		t.Fatalf("parseMealEstimateJSON minimal failed: %v", err)
	}
	if minResp.Totals.SugarG != 0 || minResp.SolidLagMin != nil || minResp.Viscosity != nil || minResp.MatrixSource != "" {
		t.Fatalf("unexpected defaults for minimal JSON: %+v", minResp)
	}
	if minResp.GlycemicIndex <= 0 || minResp.PhysicalForm != PhysicalFormSolid {
		t.Fatalf("expected inferred GI and physical_form for minimal JSON: gi=%d form=%q", minResp.GlycemicIndex, minResp.PhysicalForm)
	}

	// 3. Sugar clamped to carbs; negative sugar rejected.
	sugarClampRaw := `{"meal_name":"Candy","components":[{"name":"Gummies","portion_desc":"1 pack","carbs_g":20,"sugar_g":30,"fat_g":0,"protein_g":0,"fiber_g":0,"physical_form":"solid","solid_lag_min":10,"matrix_coupling":0.8,"viscosity":0.32}]}`
	clampResp, err := parseMealEstimateJSON(sugarClampRaw, false)
	if err != nil {
		t.Fatalf("sugar clamp parse failed: %v", err)
	}
	if clampResp.Totals.SugarG != 20.0 {
		t.Errorf("sugar should clamp to carbs (20.0), got %.1f", clampResp.Totals.SugarG)
	}
	if clampResp.Components[0].MatrixCoupling == nil || *clampResp.Components[0].MatrixCoupling > 0.15 {
		t.Errorf("fat-free coupling should clamp <= 0.15, got %v", clampResp.Components[0].MatrixCoupling)
	}
	if clampResp.MatrixSource != MatrixSourceLLMNameOnly {
		t.Errorf("hasImage=false matrix_source = %q, want %q", clampResp.MatrixSource, MatrixSourceLLMNameOnly)
	}
}

func TestMealEstimator_LocalLibraryForwardsMetadata(t *testing.T) {
	store, _ := newTestStore(t)
	lag, coup, visc := 12.0, 0.40, 0.52
	src := MatrixSourceLLMScan
	if _, err := store.AddFood(FoodUpsertRequest{
		Name:           "Saved Cookie",
		Category:       "Snacks",
		ServingDesc:    "1 cookie",
		CarbsG:         24,
		SugarG:         12,
		FatG:           6,
		ProteinG:       2,
		FiberG:         1,
		GiTier:         TierMedium,
		GlycemicIndex:  55,
		SolidLagMin:    &lag,
		MatrixCoupling: &coup,
		Viscosity:      &visc,
		MatrixSource:   &src,
	}); err != nil {
		t.Fatalf("seed food: %v", err)
	}
	est := NewMealEstimator(OpenRouterConfig{APIKey: "k"}, store, nil, nil)
	tc := openRouterToolCall{ID: "tc1", Type: "function"}
	tc.Function.Name = "search_local_library"
	tc.Function.Arguments = `{"query":"Saved Cookie"}`
	out := est.executeToolCall(context.Background(), tc)
	for _, want := range []string{`"sugar_g":12`, `"gi_tier":"medium"`, `"glycemic_index":55`, `"solid_lag_min":12`, `"matrix_coupling":0.4`, `"viscosity":0.52`, `"physical_form":"solid"`} {
		if !strings.Contains(out, want) {
			t.Errorf("local library tool output missing %s: %s", want, out)
		}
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
