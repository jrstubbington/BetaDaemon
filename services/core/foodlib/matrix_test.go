package foodlib

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func setupFoodlibTestStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open in-memory sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := EnsureSchema(conn); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return NewStore(conn), conn
}

func tinyTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 240, G: 240, B: 240, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestClampFoodMatrix(t *testing.T) {
	lag, coup, visc := ClampFoodMatrix(-5.0, 1.8, 0.3456)
	if lag != 0.0 || coup != 1.0 || visc != 0.35 {
		t.Fatalf("unexpected clamped values: lag=%.2f coup=%.2f visc=%.2f", lag, coup, visc)
	}
	lag2, coup2, visc2 := ClampFoodMatrix(99.9, -0.2, math.NaN())
	if lag2 != 60.0 || coup2 != 0.0 || visc2 != 0.0 {
		t.Fatalf("unexpected clamped edge values: lag=%.2f coup=%.2f visc=%.2f", lag2, coup2, visc2)
	}
}

func TestClampFoodMatrixForMacros(t *testing.T) {
	// Fat-free sugar gel (Fruit Snacks: 17C, 0F, 1P) -> coup capped at 0.15
	lag1, coup1, visc1 := ClampFoodMatrixForMacros(5.0, 0.75, 0.25, FoodMatrixInput{
		Name: "Fruit Snacks", CarbsG: 17, FatG: 0, ProteinG: 1,
	})
	if lag1 != 5.0 || coup1 != 0.15 || visc1 != 0.25 {
		t.Fatalf("Fruit Snacks clamp = (%.1f, %.2f, %.2f), want (5.0, 0.15, 0.25)", lag1, coup1, visc1)
	}

	// Low-fat grain (Cheerios: 30C, 2F, 3P -> fat/total = 5.7% < 10%) -> coup capped at 0.25
	lag2, coup2, visc2 := ClampFoodMatrixForMacros(5.0, 0.65, 0.25, FoodMatrixInput{
		Name: "Cheerios", CarbsG: 30, FatG: 2, ProteinG: 3,
	})
	if lag2 != 5.0 || coup2 != 0.25 || visc2 != 0.25 {
		t.Fatalf("Cheerios clamp = (%.1f, %.2f, %.2f), want (5.0, 0.25, 0.25)", lag2, coup2, visc2)
	}

	// High-fat meal (Pizza: 44C, 11F, 15P -> fat/total = 15.7%) -> unchanged
	lag3, coup3, visc3 := ClampFoodMatrixForMacros(30.0, 0.75, 0.60, FoodMatrixInput{
		Name: "Pizza", CarbsG: 44, FatG: 11, ProteinG: 15,
	})
	if lag3 != 30.0 || coup3 != 0.75 || visc3 != 0.60 {
		t.Fatalf("Pizza clamp = (%.1f, %.2f, %.2f), want (30.0, 0.75, 0.60)", lag3, coup3, visc3)
	}

	// Liquid drink -> solid_lag_min capped at 5.0m
	lag4, coup4, visc4 := ClampFoodMatrixForMacros(25.0, 0.10, 0.10, FoodMatrixInput{
		Name: "Iced Tea", PhysicalForm: "liquid", CarbsG: 20, FatG: 0, ProteinG: 0,
	})
	if lag4 != 5.0 || coup4 != 0.10 || visc4 != 0.10 {
		t.Fatalf("Liquid clamp = (%.1f, %.2f, %.2f), want (5.0, 0.10, 0.10)", lag4, coup4, visc4)
	}
}

func TestFormatNormalizedMacrosForPrompt_PortionInvariant(t *testing.T) {
	sat1 := 6.0
	w1 := 100.0
	p1 := formatNormalizedMacrosForPrompt(FoodMatrixInput{
		Name:           "Pizza Slice",
		CarbsG:         36.0,
		SugarG:         4.0,
		FiberG:         2.0,
		FatG:           12.0,
		SaturatedFatG:  &sat1,
		ProteinG:       12.0,
		ServingWeightG: &w1,
	})

	sat2 := 12.0
	w2 := 200.0
	p2 := formatNormalizedMacrosForPrompt(FoodMatrixInput{
		Name:           "Pizza Slice",
		CarbsG:         72.0,
		SugarG:         8.0,
		FiberG:         4.0,
		FatG:           24.0,
		SaturatedFatG:  &sat2,
		ProteinG:       24.0,
		ServingWeightG: &w2,
	})
	if p1 != p2 {
		t.Fatalf("expected 2x scaled macros+weight to be portion-invariant:\np1=%s\np2=%s", p1, p2)
	}
	if !strings.Contains(p1, "Per-100g composition:") || !strings.Contains(p1, "saturated=6.0g") {
		t.Fatalf("expected Per-100g composition and saturated=6.0g, got:\n%s", p1)
	}

	satA := 3.0
	r1 := formatNormalizedMacrosForPrompt(FoodMatrixInput{
		Name:          "Mystery Curry",
		CarbsG:        20.0,
		SugarG:        2.0,
		FiberG:        4.0,
		FatG:          10.0,
		SaturatedFatG: &satA,
		ProteinG:      10.0,
	})
	satB := 9.0
	r2 := formatNormalizedMacrosForPrompt(FoodMatrixInput{
		Name:          "Mystery Curry",
		CarbsG:        60.0,
		SugarG:        6.0,
		FiberG:        12.0,
		FatG:          30.0,
		SaturatedFatG: &satB,
		ProteinG:      30.0,
	})
	if r1 != r2 {
		t.Fatalf("expected 3x scaled macros without weight to be portion-invariant:\nr1=%s\nr2=%s", r1, r2)
	}
	if strings.Contains(r1, "Per-100g composition:") {
		t.Fatalf("did not expect Per-100g composition when serving weight is nil, got:\n%s", r1)
	}

	nilSat := formatNormalizedMacrosForPrompt(FoodMatrixInput{
		Name:     "Chips",
		CarbsG:   15.0,
		FatG:     10.0,
		ProteinG: 2.0,
	})
	if !strings.Contains(nilSat, "saturated_fat=unknown") {
		t.Fatalf("expected nil SaturatedFatG to print saturated_fat=unknown, got:\n%s", nilSat)
	}

	zeroMacro := formatNormalizedMacrosForPrompt(FoodMatrixInput{Name: "Black Coffee"})
	if !strings.Contains(zeroMacro, "zero/trace macros") {
		t.Fatalf("expected zero/trace macros for 0g input, got:\n%s", zeroMacro)
	}
}

func TestEnrichFoodMatrixAndExtractIngredients(t *testing.T) {
	var capturedTextSystemPrompt string
	var capturedTextUserPrompt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		contentStr := `{"solid_lag_min": 75.0, "matrix_coupling": 0.91, "viscosity": 0.62, "rationale": "Melted cheese over baked crust."}`
		if len(req.Messages) > 1 {
			if _, isArr := req.Messages[1].Content.([]any); isArr {
				contentStr = `{"ingredients_text": "Ingredients: Enriched wheat flour, mozzarella cheese, olive oil"}`
			} else if userStr, isStr := req.Messages[1].Content.(string); isStr && len(req.Messages) > 0 {
				capturedTextUserPrompt = userStr
				if sysStr, ok := req.Messages[0].Content.(string); ok {
					capturedTextSystemPrompt = sysStr
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": contentStr}}},
		})
	}))
	defer srv.Close()

	vlm := NewVLMClient(VLMConfig{BaseURL: srv.URL, Model: "test-vlm", APIKey: "k"})

	ingText, err := vlm.ExtractIngredients(context.Background(), tinyTestPNG(t))
	if err != nil {
		t.Fatalf("ExtractIngredients: %v", err)
	}
	wantIng := "Enriched wheat flour, mozzarella cheese, olive oil"
	if ingText != wantIng {
		t.Fatalf("ExtractIngredients = %q, want %q", ingText, wantIng)
	}

	satFat := 6.0
	servingWeight := 140.0
	meta, err := vlm.EnrichFoodMatrix(context.Background(), FoodMatrixInput{
		Name:            "Cheese Pizza",
		CarbsG:          38,
		SugarG:          4,
		FiberG:          2,
		FatG:            12,
		SaturatedFatG:   &satFat,
		ProteinG:        14,
		ServingWeightG:  &servingWeight,
		IngredientsText: ingText,
	}, MatrixSourceLLMScan)
	if err != nil {
		t.Fatalf("EnrichFoodMatrix: %v", err)
	}
	if !strings.Contains(capturedTextSystemPrompt, "Calibration anchors") ||
		!strings.Contains(capturedTextSystemPrompt, "Crisp / extruded dry snack") ||
		!strings.Contains(capturedTextSystemPrompt, "independent of portion size") {
		t.Fatalf("expected calibration anchors and portion-size guardrail in system prompt, got:\n%s", capturedTextSystemPrompt)
	}
	for _, band := range []string{"0.05-0.20", "0.28-0.35", "0.30-0.38", "0.50-0.65", `physical_form="liquid"`, `physical_form="solid"`} {
		if !strings.Contains(capturedTextSystemPrompt, band) {
			t.Fatalf("expected tightened viscosity/form band %q in system prompt, got:\n%s", band, capturedTextSystemPrompt)
		}
	}
	if strings.Contains(capturedTextSystemPrompt, "0.15-0.25") {
		t.Fatalf("stale crisp-snack viscosity band 0.15-0.25 still present in system prompt:\n%s", capturedTextSystemPrompt)
	}
	if !strings.Contains(capturedTextUserPrompt, "Per-100g composition:") ||
		!strings.Contains(capturedTextUserPrompt, "saturated=") ||
		strings.Contains(capturedTextUserPrompt, "Per serving macros:") {
		t.Fatalf("expected normalized Per-100g macro summary in user prompt, got:\n%s", capturedTextUserPrompt)
	}
	if meta.SolidLagMin != 60.0 || meta.MatrixCoupling != 0.91 || meta.Viscosity != 0.62 || meta.MatrixSource != MatrixSourceLLMScan {
		t.Fatalf("unexpected enriched metadata: %+v", meta)
	}

	// Verify EnrichFoodMatrix enforces the deterministic low-fat safety clamp even
	// when the mock LLM returns high coupling for a 0g-fat item.
	zeroFatMeta, err := vlm.EnrichFoodMatrix(context.Background(), FoodMatrixInput{
		Name:     "Fruit Snacks",
		CarbsG:   17,
		SugarG:   10,
		FatG:     0,
		ProteinG: 1,
	}, MatrixSourceLLMNameOnly)
	if err != nil {
		t.Fatalf("EnrichFoodMatrix (0g fat): %v", err)
	}
	if zeroFatMeta.MatrixCoupling != 0.15 {
		t.Fatalf("expected EnrichFoodMatrix to cap 0g-fat coupling at 0.15, got %.2f", zeroFatMeta.MatrixCoupling)
	}
}

func TestHandlersAutoEnrichAndIngredientsScan(t *testing.T) {
	store, _ := setupFoodlibTestStore(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content any `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		contentStr := `{"solid_lag_min": 28.0, "matrix_coupling": 0.72, "viscosity": 0.45, "rationale": "Baked cracker and peanut butter emulsion."}`
		if len(req.Messages) > 1 {
			if _, isArr := req.Messages[1].Content.([]any); isArr {
				contentStr = `{"ingredients_text": "Roasted peanuts, enriched flour, palm oil, salt"}`
			} else if s, ok := req.Messages[1].Content.(string); ok && bytes.Contains([]byte(s), []byte("Roasted peanuts")) {
				contentStr = `{"solid_lag_min": 34.0, "matrix_coupling": 0.88, "viscosity": 0.58, "rationale": "High fat peanut emulsion + wheat starch matrix."}`
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": contentStr}}},
		})
	}))
	defer srv.Close()

	vlm := NewVLMClient(VLMConfig{BaseURL: srv.URL, Model: "test-vlm", APIKey: "k"})
	h := NewHandler(store, nil, vlm)
	h.syncEnrich = true

	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	// 1. POST /api/foods auto-enriches by name+macros (llm_name_only).
	createPayload := map[string]any{
		"name":         "PB Sandwich Crackers",
		"category":     "Snack",
		"serving_desc": "1 pack",
		"carbs_g":      24,
		"fat_g":        8,
		"protein_g":    5,
		"sugar_g":      4,
		"fiber_g":      1,
	}
	rawBody, _ := json.Marshal(createPayload)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/foods", bytes.NewReader(rawBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/foods status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created FoodItem
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created food: %v", err)
	}
	if created.SolidLagMin == nil || *created.SolidLagMin != 28.0 || created.MatrixSource != MatrixSourceLLMNameOnly {
		t.Fatalf("expected auto-enriched llm_name_only matrix, got %+v", created)
	}

	// 2. POST /api/scanner/ingredients with food_id upgrades ingredients_text + llm_scan matrix.
	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	_ = mw.WriteField("food_id", "1")
	fw, _ := mw.CreateFormFile("ingredients_image", "ing.png")
	_, _ = fw.Write(tinyTestPNG(t))
	_ = mw.Close()

	reqScan := httptest.NewRequest(http.MethodPost, "/api/scanner/ingredients", &mp)
	reqScan.Header.Set("Content-Type", mw.FormDataContentType())
	recScan := httptest.NewRecorder()
	mux.ServeHTTP(recScan, reqScan)
	if recScan.Code != http.StatusOK {
		t.Fatalf("POST /api/scanner/ingredients status=%d body=%s", recScan.Code, recScan.Body.String())
	}
	var scanResp struct {
		IngredientsText string              `json:"ingredients_text"`
		Matrix          *FoodMatrixMetadata `json:"matrix"`
		Food            *FoodItem           `json:"food"`
	}
	if err := json.Unmarshal(recScan.Body.Bytes(), &scanResp); err != nil {
		t.Fatalf("decode scanResp: %v", err)
	}
	if scanResp.Food == nil || scanResp.Food.MatrixSource != MatrixSourceLLMScan ||
		scanResp.Food.SolidLagMin == nil || *scanResp.Food.SolidLagMin != 34.0 {
		t.Fatalf("expected upgraded llm_scan food, got %+v", scanResp.Food)
	}

	// 3. Unsaved OFF preview scan (no food_id) extracts ingredients + returns matrix estimate.
	var mp2 bytes.Buffer
	mw2 := multipart.NewWriter(&mp2)
	_ = mw2.WriteField("name", "OFF Crackers")
	_ = mw2.WriteField("carbs_g", "20")
	_ = mw2.WriteField("fat_g", "7")
	fw2, _ := mw2.CreateFormFile("ingredients_image", "ing.png")
	_, _ = fw2.Write(tinyTestPNG(t))
	_ = mw2.Close()

	reqPreview := httptest.NewRequest(http.MethodPost, "/api/scanner/ingredients", &mp2)
	reqPreview.Header.Set("Content-Type", mw2.FormDataContentType())
	recPreview := httptest.NewRecorder()
	mux.ServeHTTP(recPreview, reqPreview)
	if recPreview.Code != http.StatusOK {
		t.Fatalf("POST /api/scanner/ingredients preview status=%d body=%s", recPreview.Code, recPreview.Body.String())
	}
	var prevResp struct {
		IngredientsText string              `json:"ingredients_text"`
		Matrix          *FoodMatrixMetadata `json:"matrix"`
	}
	if err := json.Unmarshal(recPreview.Body.Bytes(), &prevResp); err != nil {
		t.Fatalf("decode prevResp: %v", err)
	}
	if prevResp.IngredientsText == "" || prevResp.Matrix == nil || prevResp.Matrix.MatrixSource != MatrixSourceLLMScan {
		t.Fatalf("expected preview matrix with llm_scan, got %+v", prevResp)
	}

	// 4. PUT /api/foods omitted matrix preserves stored values; explicit matrix defaults to manual.
	updBody, _ := json.Marshal(map[string]any{
		"id":           created.ID,
		"name":         created.Name,
		"category":     created.Category,
		"serving_desc": created.ServingDesc,
		"carbs_g":      25,
		"fat_g":        9,
		"protein_g":    5,
		"sugar_g":      4,
		"fiber_g":      1,
	})
	recUpd := httptest.NewRecorder()
	mux.ServeHTTP(recUpd, httptest.NewRequest(http.MethodPut, "/api/foods?id=1", bytes.NewReader(updBody)))
	if recUpd.Code != http.StatusOK {
		t.Fatalf("PUT omitted matrix status=%d", recUpd.Code)
	}
	var afterOmit FoodItem
	_ = json.Unmarshal(recUpd.Body.Bytes(), &afterOmit)
	if afterOmit.SolidLagMin == nil || *afterOmit.SolidLagMin != 34.0 || afterOmit.MatrixSource != MatrixSourceLLMScan {
		t.Fatalf("expected omitted PUT to preserve llm_scan matrix, got %+v", afterOmit)
	}

	manualLag := 12.5
	manualUpd, _ := json.Marshal(map[string]any{
		"id":            created.ID,
		"name":          created.Name,
		"category":      created.Category,
		"serving_desc":  created.ServingDesc,
		"carbs_g":       25,
		"fat_g":         9,
		"protein_g":     5,
		"sugar_g":       4,
		"fiber_g":       1,
		"solid_lag_min": manualLag,
	})
	recMan := httptest.NewRecorder()
	mux.ServeHTTP(recMan, httptest.NewRequest(http.MethodPut, "/api/foods?id=1", bytes.NewReader(manualUpd)))
	if recMan.Code != http.StatusOK {
		t.Fatalf("PUT manual matrix status=%d", recMan.Code)
	}
	var afterManual FoodItem
	_ = json.Unmarshal(recMan.Body.Bytes(), &afterManual)
	if afterManual.SolidLagMin == nil || *afterManual.SolidLagMin != 12.5 || afterManual.MatrixSource != MatrixSourceManual {
		t.Fatalf("expected manual matrix edit to stamp MatrixSourceManual, got %+v", afterManual)
	}
}

func TestReclassifyStaleLowViscosity(t *testing.T) {
	cases := []struct {
		name      string
		category  string
		form      string
		serving   string
		ing       string
		src       string
		visc      float64
		wantVisc  float64
		wantForm  string
		wantChgd  bool
	}{
		{"Coffee", "Uncategorized", "liquid", "1 cup", "", "llm_name_only", 0.15, 0.15, PhysicalFormLiquid, false},
		{"Diet Coke", "Uncategorized", "solid", "1 can", "CARBONATED WATER, CARAMEL COLOR", "llm_off", 0.05, 0.05, PhysicalFormLiquid, true},
		{"Mighty Mango Machine", "Uncategorized", "solid", "450 ml", "MANGO PUREE, APPLE JUICE FROM CONCENTRATE", "llm_off", 0.15, 0.15, PhysicalFormLiquid, true},
		{"Blue Machine", "Uncategorized", "solid", "450 ml", "apple juice from concentrate, banana puree", "llm_off", 0.25, 0.25, PhysicalFormLiquid, true},
		{"Vanilla Frosted Soft Sugar Cookies", "Uncategorized", "solid", "1 cookie", "Sugar, wheat flour", "llm_off", 0.25, 0.55, PhysicalFormSolid, true},
		{"Hot Dog Buns", "Uncategorized", "solid", "1 bun", "", "llm_name_only", 0.25, 0.55, PhysicalFormSolid, true},
		{"Fruit Snacks", "Uncategorized", "solid", "1 pouch", "WHOLE FRUIT PUREE, APPLE JUICE FROM CONCENTRATE", "llm_off", 0.15, 0.32, PhysicalFormSolid, true},
		{"Blueberry Pomegranate Soft & Chewy", "Uncategorized", "solid", "3 pieces", "SUGAR, CORN SYRUP, FLOUR", "llm_scan", 0.15, 0.32, PhysicalFormSolid, true},
		{"Cheerios", "Uncategorized", "solid", "37g", "", "llm_name_only", 0.25, 0.32, PhysicalFormSolid, true},
		{"Mini Cheddar Cheese Sandwich Crackers", "Uncategorized", "solid", "13 crackers", "WHEAT FLOUR, OIL", "llm_scan", 0.20, 0.32, PhysicalFormSolid, true},
		{"Cool Ranch Chips", "Uncategorized", "solid", "1 bag", "CORN, OIL", "llm_off", 0.20, 0.32, PhysicalFormSolid, true},
		{"Fruit Snacks Manual", "Uncategorized", "solid", "1 pouch", "", MatrixSourceManual, 0.15, 0.15, "solid", false},
		{"Already Above Band", "Uncategorized", "solid", "1 cookie", "", "llm_off", 0.30, 0.30, "solid", false},
		{"Zero Viscosity", "Uncategorized", "solid", "1 serving", "", "llm_off", 0.0, 0.0, "solid", false},
	}
	for _, tc := range cases {
		gotV, gotF, gotC := ReclassifyStaleLowViscosity(tc.name, tc.category, tc.form, tc.serving, tc.ing, tc.src, tc.visc)
		if gotV != tc.wantVisc || gotF != tc.wantForm || gotC != tc.wantChgd {
			t.Errorf("%q: got (%.2f, %q, %v), want (%.2f, %q, %v)",
				tc.name, gotV, gotF, gotC, tc.wantVisc, tc.wantForm, tc.wantChgd)
		}
	}
}

func TestComputeWeightedMealMatrixSnapshotHygiene(t *testing.T) {
	milkVisc := 0.05
	// 1. Untagged solid (Crunch Berries: 70C/10F/10P = 90g mass) + tagged liquid (Milk: 16C/5F/8P = 29g mass, v=0.05)
	// Expected: (90 * 0.55 + 29 * 0.05) / 119 = 50.95 / 119 ≈ 0.43 (NOT 0.05!)
	snapMixed := ComputeWeightedMealMatrixSnapshot([]MealMatrixComponent{
		{Servings: 1.0, CarbsG: 70, FatG: 10, ProteinG: 10, PhysicalForm: PhysicalFormSolid},
		{Servings: 1.0, CarbsG: 16, FatG: 5, ProteinG: 8, PhysicalForm: PhysicalFormLiquid, Viscosity: &milkVisc, MatrixSource: MatrixSourceLLMOff},
	})
	if snapMixed.Viscosity == nil {
		t.Fatalf("expected non-nil viscosity for mixed meal")
	}
	wantMixed := math.Round(((90*NeutralSolidViscosity+29*milkVisc)/119)*100) / 100
	if math.Abs(*snapMixed.Viscosity-wantMixed) > 1e-9 {
		t.Fatalf("mixed meal viscosity = %.2f, want %.2f (untagged solid must dilute milk)", *snapMixed.Viscosity, wantMixed)
	}
	if snapMixed.MatrixSource != MatrixSourceLLMOff {
		t.Fatalf("mixed meal matrix_source = %q, want %q", snapMixed.MatrixSource, MatrixSourceLLMOff)
	}

	// 2. Untagged liquid (Old Fashioned: v=nil/0, src="") gets form_default 0.15.
	zeroV := 0.0
	snapLiq := ComputeWeightedMealMatrixSnapshot([]MealMatrixComponent{
		{Servings: 1.0, CarbsG: 10, PhysicalForm: PhysicalFormLiquid, Viscosity: &zeroV},
	})
	if snapLiq.Viscosity == nil || *snapLiq.Viscosity != DefaultLiquidViscosity {
		t.Fatalf("untagged liquid viscosity = %v, want %.2f", snapLiq.Viscosity, DefaultLiquidViscosity)
	}
	if snapLiq.MatrixSource != MatrixSourceFormDefault {
		t.Fatalf("untagged liquid source = %q, want %q", snapLiq.MatrixSource, MatrixSourceFormDefault)
	}

	// 3. Purely untagged solid remains nil / empty.
	snapSolid := ComputeWeightedMealMatrixSnapshot([]MealMatrixComponent{
		{Servings: 1.0, CarbsG: 40, FatG: 5, ProteinG: 4, PhysicalForm: PhysicalFormSolid},
	})
	if snapSolid.Viscosity != nil || snapSolid.MatrixSource != "" {
		t.Fatalf("pure untagged solid should stay nil/empty, got visc=%v src=%q", snapSolid.Viscosity, snapSolid.MatrixSource)
	}
}
