package foodlib

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func newTestStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open in-memory sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return NewStore(db), db
}

func TestOFFClient_PerServingAndCacheHit(t *testing.T) {
	store, _ := newTestStore(t)

	var hits int32
	var gotUA string
	var gotPath string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		gotUA = r.Header.Get("User-Agent")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"status": "success",
			"product": {
				"product_name_en": "Peanut Butter Sandwich Crackers",
				"brands": "H-E-B",
				"serving_size": "1 pack (39g)",
				"serving_quantity": 39,
				"nova_group": 4,
				"nutriscore_grade": "D",
				"additives_n": 3,
				"ingredients_text_en": "Enriched wheat flour, peanut butter, palm oil",
				"nutriments": {
					"carbohydrates_serving": 25.0,
					"sugars_serving": 2.0,
					"fat_serving": 8.0,
					"saturated-fat_serving": 2.5,
					"salt_serving": 0.35,
					"proteins_serving": 4.0,
					"fiber_serving": 1.0,
					"carbohydrates_100g": 64.1
				}
			}
		}`))
	}))
	defer srv.Close()

	client := NewOFFClient(OFFConfig{
		BaseURL:      srv.URL,
		UserAgent:    "BetaDaemon-Test/1.0",
		CacheTTL:     30 * 24 * time.Hour,
		Timeout:      5 * time.Second,
		MaxReqPerMin: 12,
	}, store)

	prod, cached, err := client.LookupBarcode(context.Background(), "00412-2069 123")
	if err != nil {
		t.Fatalf("LookupBarcode failed: %v", err)
	}
	if cached {
		t.Fatalf("expected cache miss on first lookup")
	}
	if gotPath != "/api/v3/product/004122069123.json" {
		t.Fatalf("unexpected request path: %q", gotPath)
	}
	if gotUA != "BetaDaemon-Test/1.0" {
		t.Fatalf("unexpected User-Agent: %q", gotUA)
	}
	if prod.Name != "Peanut Butter Sandwich Crackers" || prod.Brand != "H-E-B" {
		t.Fatalf("unexpected product metadata: %+v", prod)
	}
	if prod.ServingWeightG == nil || *prod.ServingWeightG != 39 {
		t.Fatalf("expected serving_weight_g=39, got %v", prod.ServingWeightG)
	}
	if prod.CarbsG != 25 || prod.SugarG != 2 || prod.FatG != 8 || prod.ProteinG != 4 || prod.FiberG != 1 {
		t.Fatalf("unexpected per-serving macros: %+v", prod)
	}
	if prod.NovaGroup == nil || *prod.NovaGroup != 4 {
		t.Fatalf("expected nova_group=4, got %v", prod.NovaGroup)
	}
	if prod.NutriscoreGrade != "d" {
		t.Fatalf("expected nutriscore_grade='d', got %q", prod.NutriscoreGrade)
	}
	if prod.SaturatedFatG == nil || *prod.SaturatedFatG != 2.5 {
		t.Fatalf("expected saturated_fat_g=2.5, got %v", prod.SaturatedFatG)
	}
	if prod.SodiumMg == nil || *prod.SodiumMg != 140 {
		t.Fatalf("expected sodium_mg=140 (0.35g salt * 400), got %v", prod.SodiumMg)
	}
	if prod.AdditivesCount == nil || *prod.AdditivesCount != 3 {
		t.Fatalf("expected additives_count=3, got %v", prod.AdditivesCount)
	}

	// Second lookup must hit SQLite cache and NOT contact upstream.
	prod2, cached2, err := client.LookupBarcode(context.Background(), "004122069123")
	if err != nil {
		t.Fatalf("second LookupBarcode failed: %v", err)
	}
	if !cached2 {
		t.Fatalf("expected cache hit on second lookup")
	}
	if prod2.CarbsG != 25 || atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("expected exactly 1 upstream hit, got %d", atomic.LoadInt32(&hits))
	}
}

func TestOFFClient_Per100gFallback(t *testing.T) {
	store, _ := newTestStore(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"status": 1,
			"product": {
				"product_name": "White Jasmine Rice",
				"serving_size": "40g dry",
				"serving_quantity": "40",
				"nova_group": 1,
				"nutriscore_grade": "unknown",
				"nutrition_grades": "A",
				"additives_n": 0,
				"ingredients_text": "Jasmine rice",
				"nutriments": {
					"carbohydrates_100g": 80.0,
					"sugars_100g": 0.0,
					"fat_100g": 2.5,
					"saturated-fat_100g": 1.0,
					"proteins_100g": 7.0,
					"fiber_100g": 0.5
				}
			}
		}`))
	}))
	defer srv.Close()

	client := NewOFFClient(OFFConfig{BaseURL: srv.URL}, store)
	prod, _, err := client.LookupBarcode(context.Background(), "12345678")
	if err != nil {
		t.Fatalf("LookupBarcode failed: %v", err)
	}
	// 80 * 0.4 = 32g carbs; 7 * 0.4 = 2.8g protein; 2.5 * 0.4 = 1.0g fat; 1.0 * 0.4 = 0.4g sat fat; 0.5 * 0.4 = 0.2g fiber
	if prod.CarbsG != 32 || prod.ProteinG != 2.8 || prod.FatG != 1.0 || prod.FiberG != 0.2 {
		t.Fatalf("unexpected scaled macros from 100g: %+v", prod)
	}
	if prod.SaturatedFatG == nil || *prod.SaturatedFatG != 0.4 {
		t.Fatalf("expected scaled saturated_fat_g=0.4, got %v", prod.SaturatedFatG)
	}
	if prod.NovaGroup == nil || *prod.NovaGroup != 1 {
		t.Fatalf("expected nova_group=1, got %v", prod.NovaGroup)
	}
	if prod.NutriscoreGrade != "a" {
		t.Fatalf("expected fallback nutriscore_grade='a' when nutriscore_grade='unknown', got %q", prod.NutriscoreGrade)
	}
	if prod.AdditivesCount == nil || *prod.AdditivesCount != 0 {
		t.Fatalf("expected additives_count=0, got %v", prod.AdditivesCount)
	}
}

func TestOFFClient_KcalParsing(t *testing.T) {
	tests := []struct {
		name          string
		nutriments    string
		servingQty    string
		wantKcal      *float64
	}{
		{
			name:       "energy-kcal_serving preferred directly",
			nutriments: `"energy-kcal_serving": 210.44, "carbohydrates_serving": 30`,
			servingQty: `39`,
			wantKcal:   f64Ptr(210.4),
		},
		{
			name:       "energy-kcal_100g scaled by serving weight",
			nutriments: `"energy-kcal_100g": 400, "carbohydrates_serving": 30`,
			servingQty: `50`,
			wantKcal:   f64Ptr(200),
		},
		{
			name:       "energy_serving kJ converted via 4.184",
			nutriments: `"energy_serving": 836.8, "carbohydrates_serving": 30`,
			servingQty: `40`,
			wantKcal:   f64Ptr(200),
		},
		{
			name:       "energy_100g kJ scaled then converted",
			nutriments: `"energy_100g": 836.8, "carbohydrates_serving": 30`,
			servingQty: `50`,
			wantKcal:   f64Ptr(100), // 836.8 * (50/100) / 4.184 = 100
		},
		{
			name:       "no energy nutriments leaves kcal nil",
			nutriments: `"carbohydrates_serving": 30`,
			servingQty: `40`,
			wantKcal:   nil,
		},
		{
			name:       "invalid negative energy ignored",
			nutriments: `"energy-kcal_serving": -5, "carbohydrates_serving": 30`,
			servingQty: `40`,
			wantKcal:   f64Ptr(0),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{
					"status": "success",
					"product": {
						"product_name": "Test Snack",
						"serving_quantity": ` + tc.servingQty + `,
						"nutriments": {` + tc.nutriments + `}
					}
				}`))
			}))
			defer srv.Close()

			client := NewOFFClient(OFFConfig{BaseURL: srv.URL}, nil)
			prod, _, err := client.LookupBarcode(context.Background(), "11112222")
			if err != nil {
				t.Fatalf("LookupBarcode failed: %v", err)
			}
			if tc.wantKcal == nil {
				if prod.Kcal != nil {
					t.Fatalf("expected kcal nil, got %v", *prod.Kcal)
				}
				return
			}
			if prod.Kcal == nil {
				t.Fatalf("expected kcal %v, got nil", *tc.wantKcal)
			}
			if diff := *prod.Kcal - *tc.wantKcal; diff > 0.05 || diff < -0.05 {
				t.Fatalf("kcal mismatch: got %v, want %v", *prod.Kcal, *tc.wantKcal)
			}
		})
	}
}

func TestOFFClient_NotFoundAndRateLimit(t *testing.T) {
	store, _ := newTestStore(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"status": "failure"}`))
	}))
	defer srv.Close()

	client := NewOFFClient(OFFConfig{
		BaseURL:      srv.URL,
		MaxReqPerMin: 2,
	}, store)

	_, _, err := client.LookupBarcode(context.Background(), "00000000")
	if !errors.Is(err, ErrProductNotFound) {
		t.Fatalf("expected ErrProductNotFound, got %v", err)
	}

	_, _, err = client.LookupBarcode(context.Background(), "00000001")
	if !errors.Is(err, ErrProductNotFound) {
		t.Fatalf("expected ErrProductNotFound on 2nd request, got %v", err)
	}

	// 3rd request within 1 minute exceeds MaxReqPerMin=2 (wait ~60s > 2s maxWait).
	_, _, err = client.LookupBarcode(context.Background(), "00000002")
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited on 3rd request, got %v", err)
	}
}

func TestOFFClient_SearchProducts(t *testing.T) {
	store, _ := newTestStore(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cgi/search.pl" {
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
		if got := r.URL.Query().Get("search_terms"); got != "greek yogurt" {
			t.Fatalf("search_terms = %q, want 'greek yogurt'", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"products": [
				{
					"code": "0012345678905",
					"product_name_en": "Plain Greek Yogurt",
					"brands": "Fage",
					"serving_size": "170g",
					"serving_quantity": 170,
					"nutriments": {
						"carbohydrates_serving": 5.0,
						"sugars_serving": 5.0,
						"fat_serving": 0.0,
						"proteins_serving": 18.0,
						"fiber_serving": 0.0
					}
				},
				{
					"code": "00999",
					"product_name_en": "Empty No Macros",
					"nutriments": {}
				}
			]
		}`))
	}))
	defer srv.Close()

	client := NewOFFClient(OFFConfig{
		BaseURL:      srv.URL,
		MaxReqPerMin: 12,
	}, store)

	results, err := client.SearchProducts(context.Background(), "greek yogurt", 6)
	if err != nil {
		t.Fatalf("SearchProducts: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 valid product, got %d", len(results))
	}
	if results[0].Name != "Plain Greek Yogurt" || results[0].CarbsG != 5.0 || results[0].ProteinG != 18.0 {
		t.Fatalf("unexpected product: %+v", results[0])
	}
}
