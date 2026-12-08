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

func TestEnrichFoodMatrixAndExtractIngredients(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content any `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		contentStr := `{"solid_lag_min": 75.0, "matrix_coupling": 0.91, "viscosity": 0.62, "rationale": "Melted cheese over baked crust."}`
		if len(req.Messages) > 1 {
			if _, isArr := req.Messages[1].Content.([]any); isArr {
				contentStr = `{"ingredients_text": "Ingredients: Enriched wheat flour, mozzarella cheese, olive oil"}`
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

	meta, err := vlm.EnrichFoodMatrix(context.Background(), FoodMatrixInput{
		Name:            "Cheese Pizza",
		CarbsG:          38,
		FatG:            12,
		ProteinG:        14,
		IngredientsText: ingText,
	}, MatrixSourceLLMScan)
	if err != nil {
		t.Fatalf("EnrichFoodMatrix: %v", err)
	}
	if meta.SolidLagMin != 60.0 || meta.MatrixCoupling != 0.91 || meta.Viscosity != 0.62 || meta.MatrixSource != MatrixSourceLLMScan {
		t.Fatalf("unexpected enriched metadata: %+v", meta)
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
