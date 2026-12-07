package foodlib

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestUSDAClient_EnvConfigAndDisabled(t *testing.T) {
	t.Run("defaults gracefully to DEMO_KEY when unset", func(t *testing.T) {
		t.Setenv("FOODLIB_USDA_API_KEY", "")
		t.Setenv("FOODLIB_USDA_BASE_URL", "")
		t.Setenv("FOODLIB_USDA_TIMEOUT_SEC", "")

		client := NewUSDAClientFromEnv(nil)
		if !client.Enabled() {
			t.Fatalf("expected client to be enabled with DEMO_KEY fallback")
		}
		st := client.Status()
		if !st.Enabled || st.Status != "demo_key" || !st.UsingDemoKey {
			t.Fatalf("unexpected status: %+v", st)
		}
	})

	t.Run("explicit key marks configured and sends X-Api-Key header", func(t *testing.T) {
		var gotHeader string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotHeader = r.Header.Get("X-Api-Key")
			_, _ = w.Write([]byte(`{"totalHits":0,"foods":[]}`))
		}))
		defer srv.Close()

		t.Setenv("FOODLIB_USDA_API_KEY", "my-real-usda-key")
		t.Setenv("FOODLIB_USDA_BASE_URL", srv.URL)
		t.Setenv("FOODLIB_USDA_TIMEOUT_SEC", "5")

		client := NewUSDAClientFromEnv(nil)
		st := client.Status()
		if !st.Enabled || st.Status != "configured" || st.UsingDemoKey {
			t.Fatalf("unexpected configured status: %+v", st)
		}
		_, _, err := client.LookupBarcode(context.Background(), "012345678905")
		if !errors.Is(err, ErrProductNotFound) {
			t.Fatalf("expected ErrProductNotFound, got %v", err)
		}
		if gotHeader != "my-real-usda-key" {
			t.Fatalf("expected X-Api-Key header my-real-usda-key, got %q", gotHeader)
		}
	})

	for _, disableVal := range []string{"disabled", "NONE", "off", "false"} {
		t.Run("disables cleanly when set to "+disableVal, func(t *testing.T) {
			t.Setenv("FOODLIB_USDA_API_KEY", disableVal)
			client := NewUSDAClientFromEnv(nil)
			if client.Enabled() {
				t.Fatalf("expected client to be disabled for %q", disableVal)
			}
			st := client.Status()
			if st.Enabled || st.Status != "disabled" || st.UsingDemoKey {
				t.Fatalf("unexpected disabled status: %+v", st)
			}
			if _, _, err := client.LookupBarcode(context.Background(), "012345678905"); !errors.Is(err, ErrUSDADisabled) {
				t.Fatalf("expected ErrUSDADisabled on LookupBarcode, got %v", err)
			}
			if _, _, err := client.SearchFoods(context.Background(), "oats", nil, 10); !errors.Is(err, ErrUSDADisabled) {
				t.Fatalf("expected ErrUSDADisabled on SearchFoods, got %v", err)
			}
		})
	}

	t.Run("enforces configured HTTP timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(250 * time.Millisecond)
			_, _ = w.Write([]byte(`{"totalHits":0,"foods":[]}`))
		}))
		defer srv.Close()

		client := NewUSDAClient(USDAConfig{
			BaseURL: srv.URL,
			APIKey:  "DEMO_KEY",
			Timeout: 60 * time.Millisecond,
		}, nil)

		_, _, err := client.SearchFoods(context.Background(), "apple", nil, 5)
		if err == nil {
			t.Fatalf("expected timeout error from slow server")
		}
	})
}

func TestUSDAClient_NutrientNormalizationAndCache(t *testing.T) {
	store, _ := newTestStore(t)

	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		var req usdaSearchRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode USDA search request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"totalHits": 2,
			"foods": [
				{
					"fdcId": 1001,
					"description": "Wrong Product",
					"dataType": "Branded",
					"gtinUpc": "999999999999",
					"servingSize": 30,
					"servingSizeUnit": "g"
				},
				{
					"fdcId": 2002,
					"description": "ROLLED OATS, OLD FASHIONED",
					"dataType": "Branded",
					"gtinUpc": "041220691234",
					"brandOwner": "H-E-B Grocery",
					"brandName": "H-E-B",
					"ingredients": "WHOLE GRAIN ROLLED OATS.",
					"foodCategory": "Breakfast",
					"servingSize": 40,
					"servingSizeUnit": "g",
					"householdServingFullText": "1/2 cup",
					"foodNutrients": [
						{"nutrientId": 1008, "nutrientNumber": "208", "unitName": "KCAL", "value": 375},
						{"nutrientId": 1005, "nutrientNumber": "205", "unitName": "G", "value": 67.5},
						{"nutrientId": 2000, "nutrientNumber": "269", "unitName": "G", "value": 2.5},
						{"nutrientId": 1079, "nutrientNumber": "291", "unitName": "G", "value": 10.0},
						{"nutrientId": 1004, "nutrientNumber": "204", "unitName": "G", "value": 7.5},
						{"nutrientId": 1258, "nutrientNumber": "606", "unitName": "G", "value": 1.25},
						{"nutrientId": 1003, "nutrientNumber": "203", "unitName": "G", "value": 12.5},
						{"nutrientId": 1093, "nutrientNumber": "307", "unitName": "MG", "value": 125}
					]
				}
			]
		}`))
	}))
	defer srv.Close()

	client := NewUSDAClient(USDAConfig{
		BaseURL:      srv.URL,
		APIKey:       "DEMO_KEY",
		CacheTTL:     30 * 24 * time.Hour,
		Timeout:      5 * time.Second,
		MaxReqPerMin: 10,
	}, store)

	// Query with 13-digit EAN-13 leading zero for a 12-digit gtinUpc.
	rec, cached, err := client.LookupBarcode(context.Background(), "0041220691234")
	if err != nil {
		t.Fatalf("LookupBarcode failed: %v", err)
	}
	if cached {
		t.Fatalf("expected cache miss on first lookup")
	}
	if rec.FdcID != 2002 || rec.Category != "Breakfast" {
		t.Fatalf("unexpected record metadata: %+v", rec)
	}
	p := rec.Product
	if p.Name != "ROLLED OATS, OLD FASHIONED" || p.Brand != "H-E-B" {
		t.Fatalf("unexpected name/brand: %+v", p)
	}
	if p.ServingDescription != "1/2 cup (40g)" || p.ServingWeightG == nil || *p.ServingWeightG != 40 {
		t.Fatalf("unexpected serving info: desc=%q weight=%v", p.ServingDescription, p.ServingWeightG)
	}
	// 40g / 100g = 0.4 scale: carbs 27, sugar 1, fiber 4, fat 3, satFat 0.5, protein 5, kcal 150, sodium_mg 50.
	if p.CarbsG != 27 || p.SugarG != 1 || p.FiberG != 4 || p.FatG != 3 || p.ProteinG != 5 {
		t.Fatalf("unexpected scaled macros: %+v", p)
	}
	if p.SaturatedFatG == nil || *p.SaturatedFatG != 0.5 {
		t.Fatalf("expected saturated_fat_g=0.5, got %v", p.SaturatedFatG)
	}
	if p.SodiumMg == nil || *p.SodiumMg != 50 {
		t.Fatalf("expected sodium_mg=50, got %v", p.SodiumMg)
	}
	if p.Kcal == nil || *p.Kcal != 150 {
		t.Fatalf("expected kcal=150, got %v", p.Kcal)
	}
	if len(SanityCheckOFFProduct(p)) != 0 {
		t.Fatalf("expected clean sanity check, got %+v", SanityCheckOFFProduct(p))
	}

	// Second lookup must hit SQLite usda_barcode_cache without hitting upstream.
	rec2, cached2, err := client.LookupBarcode(context.Background(), "0041220691234")
	if err != nil {
		t.Fatalf("cached LookupBarcode failed: %v", err)
	}
	if !cached2 || rec2.FdcID != 2002 || atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("expected cache hit with 1 upstream hit, got cached=%v hits=%d", cached2, atomic.LoadInt32(&hits))
	}
}

func TestUSDAClient_FoundationFoodMeasuresAndUnits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"totalHits": 2,
			"foods": [
				{
					"fdcId": 3001,
					"description": "Apples, fuji, with skin, raw",
					"dataType": "Foundation",
					"foodCategory": "Fruits and Fruit Juices",
					"foodMeasures": [
						{"disseminationText": "Quantity not specified", "gramWeight": 100, "rank": 2},
						{"disseminationText": "1 medium", "gramWeight": 180, "rank": 1}
					],
					"foodNutrients": [
						{"nutrientId": 2047, "nutrientNumber": "957", "unitName": "KCAL", "value": 63},
						{"nutrientId": 1005, "nutrientNumber": "205", "unitName": "G", "value": 15.0},
						{"nutrientId": 2000, "nutrientNumber": "269", "unitName": "G", "value": 11.0},
						{"nutrientId": 1079, "nutrientNumber": "291", "unitName": "G", "value": 2.1},
						{"nutrientId": 1004, "nutrientNumber": "204", "unitName": "G", "value": 0.2},
						{"nutrientId": 1003, "nutrientNumber": "203", "unitName": "G", "value": 0.3},
						{"nutrientId": 1093, "nutrientNumber": "307", "unitName": "G", "value": 0.002}
					]
				},
				{
					"fdcId": 3002,
					"description": "Chicken breast, raw",
					"dataType": "SR Legacy",
					"foodCategory": "Poultry Products",
					"foodNutrients": [
						{"nutrientId": 1008, "nutrientNumber": "208", "unitName": "KJ", "value": 502.08},
						{"nutrientId": 1005, "nutrientNumber": "205", "unitName": "G", "value": 0},
						{"nutrientId": 1004, "nutrientNumber": "204", "unitName": "G", "value": 2.6},
						{"nutrientId": 1258, "nutrientNumber": "606", "unitName": "G", "value": 0.6},
						{"nutrientId": 1003, "nutrientNumber": "203", "unitName": "G", "value": 22.5},
						{"nutrientId": 1093, "nutrientNumber": "307", "unitName": "MG", "value": 45}
					]
				}
			]
		}`))
	}))
	defer srv.Close()

	client := NewUSDAClient(USDAConfig{BaseURL: srv.URL, APIKey: "test-key"}, nil)
	records, total, err := client.SearchFoods(context.Background(), "apple chicken", []string{"Foundation", "SR Legacy"}, 10)
	if err != nil {
		t.Fatalf("SearchFoods failed: %v", err)
	}
	if total != 2 || len(records) != 2 {
		t.Fatalf("expected 2 records, got total=%d len=%d", total, len(records))
	}

	apple := records[0].Product
	if apple.ServingDescription != "1 medium (180g)" || apple.ServingWeightG == nil || *apple.ServingWeightG != 180 {
		t.Fatalf("unexpected apple serving: desc=%q weight=%v", apple.ServingDescription, apple.ServingWeightG)
	}
	// 15.0 * 1.8 = 27g carbs; sodium 0.002 g * 1000 * 1.8 = 3.6 mg; Atwater kcal 63 * 1.8 = 113.4 kcal.
	if apple.CarbsG != 27 || apple.SodiumMg == nil || *apple.SodiumMg != 3.6 || apple.Kcal == nil || *apple.Kcal != 113.4 {
		t.Fatalf("unexpected apple normalization: %+v", apple)
	}

	chicken := records[1].Product
	if chicken.ServingDescription != "100g" || chicken.ServingWeightG == nil || *chicken.ServingWeightG != 100 {
		t.Fatalf("expected 100g default serving, got desc=%q weight=%v", chicken.ServingDescription, chicken.ServingWeightG)
	}
	// 502.08 kJ / 4.184 = 120 kcal; sodium 45 mg.
	if chicken.Kcal == nil || *chicken.Kcal != 120 || chicken.SodiumMg == nil || *chicken.SodiumMg != 45 {
		t.Fatalf("unexpected chicken normalization: %+v", chicken)
	}
}

func TestHandlers_USDABarcodeFallbackAndSanityGate(t *testing.T) {
	t.Run("clean OFF hit does not query USDA", func(t *testing.T) {
		store, _ := newTestStore(t)
		offSrv, _ := newOFFPayloadServer(t, offCleanPayload)
		var usdaCalls int32
		usdaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&usdaCalls, 1)
			_, _ = w.Write([]byte(`{"totalHits":0,"foods":[]}`))
		}))
		defer usdaSrv.Close()

		h := NewHandler(
			store,
			NewOFFClient(OFFConfig{BaseURL: offSrv.URL}, store),
			nil,
		).WithUSDA(NewUSDAClient(USDAConfig{BaseURL: usdaSrv.URL, APIKey: "DEMO_KEY"}, store))

		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/scanner/barcode/041220691234", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if atomic.LoadInt32(&usdaCalls) != 0 {
			t.Fatalf("expected 0 USDA calls on clean OFF hit, got %d", usdaCalls)
		}
	})

	t.Run("OFF 404 falls back to USDA FDC cleanly", func(t *testing.T) {
		store, _ := newTestStore(t)
		offSrv, _ := newOFFPayloadServer(t, "404")
		usdaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{
				"totalHits": 1,
				"foods": [{
					"fdcId": 5501,
					"description": "Greek Yogurt Plain",
					"dataType": "Branded",
					"gtinUpc": "007047000301",
					"brandName": "Chobani",
					"ingredients": "Cultured pasteurized nonfat milk.",
					"foodCategory": "Dairy",
					"servingSize": 150,
					"servingSizeUnit": "g",
					"householdServingFullText": "1 container",
					"foodNutrients": [
						{"nutrientId": 1008, "nutrientNumber": "208", "unitName": "KCAL", "value": 60},
						{"nutrientId": 1005, "nutrientNumber": "205", "unitName": "G", "value": 4.0},
						{"nutrientId": 2000, "nutrientNumber": "269", "unitName": "G", "value": 4.0},
						{"nutrientId": 1079, "nutrientNumber": "291", "unitName": "G", "value": 0},
						{"nutrientId": 1004, "nutrientNumber": "204", "unitName": "G", "value": 0},
						{"nutrientId": 1258, "nutrientNumber": "606", "unitName": "G", "value": 0},
						{"nutrientId": 1003, "nutrientNumber": "203", "unitName": "G", "value": 10.0},
						{"nutrientId": 1093, "nutrientNumber": "307", "unitName": "MG", "value": 40}
					]
				}]
			}`))
		}))
		defer usdaSrv.Close()

		h := NewHandler(
			store,
			NewOFFClient(OFFConfig{BaseURL: offSrv.URL}, store),
			nil,
		).WithUSDA(NewUSDAClient(USDAConfig{BaseURL: usdaSrv.URL, APIKey: "test-key"}, store))

		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/scanner/barcode/007047000301", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var preview ScannedFoodPreview
		if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
			t.Fatalf("decode preview: %v", err)
		}
		if preview.Source != "usda_fdc" {
			t.Fatalf("expected source=usda_fdc, got %q", preview.Source)
		}
		if preview.SodiumMg == nil || *preview.SodiumMg != 60 {
			t.Fatalf("expected sodium_mg=60 (40mg/100g * 1.5), got %v", preview.SodiumMg)
		}
		if preview.NutriscoreSource != NutriScoreSourceComputed || preview.NutriscoreGrade == "" {
			t.Fatalf("expected computed nutriscore, got grade=%q source=%q", preview.NutriscoreGrade, preview.NutriscoreSource)
		}
		if preview.VLMFallbackRequired || len(preview.SanityIssues) != 0 {
			t.Fatalf("expected clean USDA fallback without VLM fallback, got %+v", preview)
		}
	})

	t.Run("suspect OFF hit rescued by clean USDA FDC skips VLM", func(t *testing.T) {
		store, _ := newTestStore(t)
		offSrv, _ := newOFFPayloadServer(t, offSuspectPayload)

		var vlmCalls int32
		vlmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&vlmCalls, 1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer vlmSrv.Close()

		usdaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{
				"totalHits": 1,
				"foods": [{
					"fdcId": 7701,
					"description": "Granola Bar",
					"dataType": "Branded",
					"gtinUpc": "44000002",
					"brandName": "NatureCo",
					"servingSize": 40,
					"servingSizeUnit": "g",
					"foodNutrients": [
						{"nutrientId": 1008, "nutrientNumber": "208", "unitName": "KCAL", "value": 425},
						{"nutrientId": 1005, "nutrientNumber": "205", "unitName": "G", "value": 65},
						{"nutrientId": 2000, "nutrientNumber": "269", "unitName": "G", "value": 20},
						{"nutrientId": 1079, "nutrientNumber": "291", "unitName": "G", "value": 5},
						{"nutrientId": 1004, "nutrientNumber": "204", "unitName": "G", "value": 15},
						{"nutrientId": 1003, "nutrientNumber": "203", "unitName": "G", "value": 8}
					]
				}]
			}`))
		}))
		defer usdaSrv.Close()

		h := NewHandler(
			store,
			NewOFFClient(OFFConfig{BaseURL: offSrv.URL}, store),
			NewVLMClient(VLMConfig{BaseURL: vlmSrv.URL, Model: "qwen3-vl:8b"}),
		).WithUSDA(NewUSDAClient(USDAConfig{BaseURL: usdaSrv.URL, APIKey: "DEMO_KEY"}, store))

		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/scanner/barcode/44000002", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var preview ScannedFoodPreview
		_ = json.Unmarshal(rec.Body.Bytes(), &preview)
		if preview.Source != "usda_fdc" || preview.VLMFallbackRequired || preview.VLMVerificationUsed {
			t.Fatalf("expected clean usda_fdc rescue without VLM, got %+v", preview)
		}
		if atomic.LoadInt32(&vlmCalls) != 0 {
			t.Fatalf("expected 0 VLM calls when USDA rescued suspect OFF, got %d", vlmCalls)
		}
	})

	t.Run("sanity-gate rejects corrupt USDA payload", func(t *testing.T) {
		store, _ := newTestStore(t)
		offSrv, _ := newOFFPayloadServer(t, "404")

		// USDA payload has sugars > carbs (30g > 10g) and saturated_fat > fat (8g > 2g).
		usdaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{
				"totalHits": 1,
				"foods": [{
					"fdcId": 8801,
					"description": "Corrupt Label Entry",
					"dataType": "Branded",
					"gtinUpc": "88001122",
					"servingSize": 100,
					"servingSizeUnit": "g",
					"foodNutrients": [
						{"nutrientId": 1008, "nutrientNumber": "208", "unitName": "KCAL", "value": 400},
						{"nutrientId": 1005, "nutrientNumber": "205", "unitName": "G", "value": 10},
						{"nutrientId": 2000, "nutrientNumber": "269", "unitName": "G", "value": 30},
						{"nutrientId": 1004, "nutrientNumber": "204", "unitName": "G", "value": 2},
						{"nutrientId": 1258, "nutrientNumber": "606", "unitName": "G", "value": 8},
						{"nutrientId": 1003, "nutrientNumber": "203", "unitName": "G", "value": 3}
					]
				}]
			}`))
		}))
		defer usdaSrv.Close()

		h := NewHandler(
			store,
			NewOFFClient(OFFConfig{BaseURL: offSrv.URL}, store),
			nil,
		).WithUSDA(NewUSDAClient(USDAConfig{BaseURL: usdaSrv.URL, APIKey: "DEMO_KEY"}, store))

		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/scanner/barcode/88001122", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var preview ScannedFoodPreview
		_ = json.Unmarshal(rec.Body.Bytes(), &preview)
		if preview.Source != "usda_fdc" || !preview.VLMFallbackRequired {
			t.Fatalf("expected suspect usda_fdc with vlm_fallback_required=true, got %+v", preview)
		}
		codes := OFFSanityIssueCodes(preview.SanityIssues)
		joined := strings.Join(codes, ",")
		if !strings.Contains(joined, SanityCodeSugarsExceedCarbs) ||
			!strings.Contains(joined, SanityCodeSaturatedFatExceedsFat) ||
			!strings.Contains(joined, SanityCodeAtwaterDrift) {
			t.Fatalf("expected sugars/satfat/atwater sanity issues, got %v", codes)
		}
	})

	t.Run("suspect OFF rejects suspect USDA fallback and preserves OFF verdict", func(t *testing.T) {
		store, _ := newTestStore(t)
		offSrv, _ := newOFFPayloadServer(t, offSuspectPayload)
		usdaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{
				"totalHits": 1,
				"foods": [{
					"fdcId": 8802,
					"description": "Also Corrupt USDA",
					"dataType": "Branded",
					"gtinUpc": "44000002",
					"servingSize": 100,
					"servingSizeUnit": "g",
					"foodNutrients": [
						{"nutrientId": 1005, "nutrientNumber": "205", "unitName": "G", "value": 5},
						{"nutrientId": 2000, "nutrientNumber": "269", "unitName": "G", "value": 15}
					]
				}]
			}`))
		}))
		defer usdaSrv.Close()

		h := NewHandler(
			store,
			NewOFFClient(OFFConfig{BaseURL: offSrv.URL}, store),
			nil,
		).WithUSDA(NewUSDAClient(USDAConfig{BaseURL: usdaSrv.URL, APIKey: "DEMO_KEY"}, store))

		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/scanner/barcode/44000002", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var preview ScannedFoodPreview
		_ = json.Unmarshal(rec.Body.Bytes(), &preview)
		if preview.Source != "openfoodfacts" || !preview.VLMFallbackRequired {
			t.Fatalf("expected suspect openfoodfacts fallback when USDA is also suspect, got %+v", preview)
		}
	})

	t.Run("OFF 404 and USDA miss returns structured barcode_not_found", func(t *testing.T) {
		store, _ := newTestStore(t)
		offSrv, _ := newOFFPayloadServer(t, "404")
		usdaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"totalHits":0,"foods":[]}`))
		}))
		defer usdaSrv.Close()

		h := NewHandler(
			store,
			NewOFFClient(OFFConfig{BaseURL: offSrv.URL}, store),
			nil,
		).WithUSDA(NewUSDAClient(USDAConfig{BaseURL: usdaSrv.URL, APIKey: "DEMO_KEY"}, store))

		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/scanner/barcode/999000111", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 when both OFF and USDA miss, got %d body=%s", rec.Code, rec.Body.String())
		}
		var body struct {
			Error               string           `json:"error"`
			VLMFallbackRequired bool             `json:"vlm_fallback_required"`
			SanityIssues        []OFFSanityIssue `json:"sanity_issues"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode 404 body: %v", err)
		}
		if body.Error != "product_not_found" || !body.VLMFallbackRequired || len(body.SanityIssues) != 1 || body.SanityIssues[0].Code != SanityCodeBarcodeNotFound {
			t.Fatalf("unexpected 404 payload: %+v", body)
		}
		if !strings.Contains(body.SanityIssues[0].Detail, "USDA FDC") {
			t.Fatalf("expected USDA FDC mention in barcode_not_found detail, got %q", body.SanityIssues[0].Detail)
		}
	})

	t.Run("USDA-only barcode lookup surfaces 429 on upstream rate limit", func(t *testing.T) {
		store, _ := newTestStore(t)
		usdaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer usdaSrv.Close()

		h := NewHandler(store, nil, nil).WithUSDA(NewUSDAClient(USDAConfig{BaseURL: usdaSrv.URL, APIKey: "DEMO_KEY"}, store))
		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/scanner/barcode/999000222", nil))
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429 on USDA-only barcode rate limit, got %d body=%s", rec.Code, rec.Body.String())
		}
	})
}

func TestHandlers_USDASearchAndErrorResponses(t *testing.T) {
	store, _ := newTestStore(t)

	var mode atomic.Value
	mode.Store("ok")
	var lastDataTypes []string

	usdaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load().(string) {
		case "429":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"OVER_RATE_LIMIT"}}`))
			return
		case "403":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"API_KEY_INVALID"}}`))
			return
		}
		var req usdaSearchRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		lastDataTypes = req.DataType
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"totalHits": 2,
			"foods": [
				{
					"fdcId": 9101,
					"description": "Suspect Oats",
					"dataType": "Branded",
					"servingSize": 40,
					"servingSizeUnit": "g",
					"foodNutrients": [
						{"nutrientId": 1005, "nutrientNumber": "205", "unitName": "G", "value": 20},
						{"nutrientId": 2000, "nutrientNumber": "269", "unitName": "G", "value": 40}
					]
				},
				{
					"fdcId": 9102,
					"description": "Oats, raw",
					"dataType": "Foundation",
					"foodCategory": "Cereal Grains and Pasta",
					"foodMeasures": [{"disseminationText": "1/2 cup", "gramWeight": 40, "rank": 1}],
					"foodNutrients": [
						{"nutrientId": 2047, "nutrientNumber": "957", "unitName": "KCAL", "value": 380},
						{"nutrientId": 1005, "nutrientNumber": "205", "unitName": "G", "value": 67.5},
						{"nutrientId": 2000, "nutrientNumber": "269", "unitName": "G", "value": 1.0},
						{"nutrientId": 1079, "nutrientNumber": "291", "unitName": "G", "value": 10.0},
						{"nutrientId": 1004, "nutrientNumber": "204", "unitName": "G", "value": 6.5},
						{"nutrientId": 1003, "nutrientNumber": "203", "unitName": "G", "value": 13.0},
						{"nutrientId": 1093, "nutrientNumber": "307", "unitName": "MG", "value": 5}
					]
				}
			]
		}`))
	}))
	defer usdaSrv.Close()

	h := NewHandler(store, nil, nil).WithUSDA(NewUSDAClient(USDAConfig{
		BaseURL:      usdaSrv.URL,
		APIKey:       "DEMO_KEY",
		MaxReqPerMin: 20,
	}, store))
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	// 1. Health endpoint reflects USDA DEMO_KEY status.
	healthRec := httptest.NewRecorder()
	mux.ServeHTTP(healthRec, httptest.NewRequest(http.MethodGet, "/api/scanner/health", nil))
	var health map[string]any
	_ = json.Unmarshal(healthRec.Body.Bytes(), &health)
	if health["usda_enabled"] != true || health["usda_status"] != "demo_key" || health["usda_using_demo_key"] != true {
		t.Fatalf("unexpected USDA health fields: %+v", health)
	}

	// 2. Search sorts clean Foundation item ahead of suspect Branded item.
	searchRec := httptest.NewRecorder()
	mux.ServeHTTP(searchRec, httptest.NewRequest(http.MethodGet, "/api/scanner/usda/search?q=oats&data_type=foundation&limit=5", nil))
	if searchRec.Code != http.StatusOK {
		t.Fatalf("search status=%d body=%s", searchRec.Code, searchRec.Body.String())
	}
	if strings.Join(lastDataTypes, ",") != "Foundation,SR Legacy" {
		t.Fatalf("expected Foundation,SR Legacy filter, got %v", lastDataTypes)
	}
	var searchResp struct {
		Query        string `json:"query"`
		TotalHits    int    `json:"total_hits"`
		UsingDemoKey bool   `json:"using_demo_key"`
		Results      []struct {
			FdcID    int                `json:"fdc_id"`
			DataType string             `json:"data_type"`
			Preview  ScannedFoodPreview `json:"preview"`
		} `json:"results"`
	}
	if err := json.Unmarshal(searchRec.Body.Bytes(), &searchResp); err != nil {
		t.Fatalf("decode search response: %v", err)
	}
	if len(searchResp.Results) != 2 || searchResp.Results[0].FdcID != 9102 {
		t.Fatalf("expected clean Foundation result 9102 sorted first, got %+v", searchResp.Results)
	}
	if searchResp.Results[0].Preview.Source != "usda_fdc" || !searchResp.UsingDemoKey {
		t.Fatalf("expected usda_fdc provenance and using_demo_key=true, got %+v", searchResp)
	}

	// 3. Persist usda_fdc item via POST /api/foods and confirm round-trip provenance.
	saveBytes, _ := json.Marshal(searchResp.Results[0].Preview)
	saveRec := httptest.NewRecorder()
	mux.ServeHTTP(saveRec, httptest.NewRequest(http.MethodPost, "/api/foods", strings.NewReader(string(saveBytes))))
	if saveRec.Code != http.StatusOK {
		t.Fatalf("save food status=%d body=%s", saveRec.Code, saveRec.Body.String())
	}
	var saved FoodItem
	_ = json.Unmarshal(saveRec.Body.Bytes(), &saved)
	if saved.Source != "usda_fdc" || saved.SodiumMg == nil || *saved.SodiumMg != 2 {
		t.Fatalf("expected saved usda_fdc source and sodium_mg=2, got %+v", saved)
	}

	// 4. Upstream 429 maps to HTTP 429 rate_limited.
	mode.Store("429")
	rateRec := httptest.NewRecorder()
	mux.ServeHTTP(rateRec, httptest.NewRequest(http.MethodGet, "/api/scanner/usda/search?q=oats", nil))
	if rateRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on USDA rate limit, got %d body=%s", rateRec.Code, rateRec.Body.String())
	}

	// 5. Upstream 403 maps to HTTP 502 usda_auth_error.
	mode.Store("403")
	authRec := httptest.NewRecorder()
	mux.ServeHTTP(authRec, httptest.NewRequest(http.MethodGet, "/api/scanner/usda/search?q=oats", nil))
	if authRec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on USDA auth error, got %d body=%s", authRec.Code, authRec.Body.String())
	}

	// 6. Disabled USDA returns 503 usda_disabled.
	hDisabled := NewHandler(store, nil, nil).WithUSDA(NewUSDAClient(USDAConfig{Disabled: true}, store))
	muxDisabled := http.NewServeMux()
	hDisabled.RegisterRoutes(muxDisabled)
	disRec := httptest.NewRecorder()
	muxDisabled.ServeHTTP(disRec, httptest.NewRequest(http.MethodGet, "/api/scanner/usda/search?q=oats", nil))
	if disRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when USDA disabled, got %d body=%s", disRec.Code, disRec.Body.String())
	}
}

func TestUSDAClient_SRLegacyAndFoundationPortionScaling(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"totalHits": 4,
			"foods": [
				{
					"fdcId": 4101,
					"description": "Fast foods, submarine sandwich, cold cut on white bread",
					"dataType": "SR Legacy",
					"foodCategory": "Fast Foods",
					"servingSize": 100,
					"servingSizeUnit": "g",
					"foodMeasures": [
						{"disseminationText": "100 g", "gramWeight": 100, "rank": 1},
						{"disseminationText": "1 sandwich", "gramWeight": 290, "rank": 2}
					],
					"foodNutrients": [
						{"nutrientId": 1008, "nutrientNumber": "208", "unitName": "KCAL", "value": 200},
						{"nutrientId": 1005, "nutrientNumber": "205", "unitName": "G", "value": 20.0},
						{"nutrientId": 2000, "nutrientNumber": "269", "unitName": "G", "value": 3.0},
						{"nutrientId": 1079, "nutrientNumber": "291", "unitName": "G", "value": 1.0},
						{"nutrientId": 1004, "nutrientNumber": "204", "unitName": "G", "value": 8.0},
						{"nutrientId": 1258, "nutrientNumber": "606", "unitName": "G", "value": 2.5},
						{"nutrientId": 1003, "nutrientNumber": "203", "unitName": "G", "value": 12.0},
						{"nutrientId": 1093, "nutrientNumber": "307", "unitName": "MG", "value": 500}
					]
				},
				{
					"fdcId": 4102,
					"description": "Baked muffin, blueberry",
					"dataType": "SR Legacy",
					"foodCategory": "Baked Products",
					"foodMeasures": [
						{"disseminationText": "1 cup", "gramWeight": 240, "rank": 2},
						{"disseminationText": "1 piece", "gramWeight": 85, "rank": 1}
					],
					"foodNutrients": [
						{"nutrientId": 1008, "nutrientNumber": "208", "unitName": "KCAL", "value": 300},
						{"nutrientId": 1005, "nutrientNumber": "205", "unitName": "G", "value": 50.0},
						{"nutrientId": 1004, "nutrientNumber": "204", "unitName": "G", "value": 10.0},
						{"nutrientId": 1003, "nutrientNumber": "203", "unitName": "G", "value": 5.0}
					]
				},
				{
					"fdcId": 4103,
					"description": "Oats, steel cut, empty measures",
					"dataType": "Foundation",
					"foodMeasures": [],
					"foodNutrients": [
						{"nutrientId": 1008, "nutrientNumber": "208", "unitName": "KCAL", "value": 370},
						{"nutrientId": 1005, "nutrientNumber": "205", "unitName": "G", "value": 66.0},
						{"nutrientId": 1004, "nutrientNumber": "204", "unitName": "G", "value": 7.0},
						{"nutrientId": 1003, "nutrientNumber": "203", "unitName": "G", "value": 13.0}
					]
				},
				{
					"fdcId": 4104,
					"description": "Plain grains, unusable measures only",
					"dataType": "SR Legacy",
					"foodMeasures": [
						{"disseminationText": "Quantity not specified", "gramWeight": 150, "rank": 1},
						{"disseminationText": "100 g", "gramWeight": 100, "rank": 2},
						{"disseminationText": "1 sandwich", "gramWeight": 0, "rank": 3}
					],
					"foodNutrients": [
						{"nutrientId": 1008, "nutrientNumber": "208", "unitName": "KCAL", "value": 350},
						{"nutrientId": 1005, "nutrientNumber": "205", "unitName": "G", "value": 70.0},
						{"nutrientId": 1004, "nutrientNumber": "204", "unitName": "G", "value": 2.0},
						{"nutrientId": 1003, "nutrientNumber": "203", "unitName": "G", "value": 10.0}
					]
				}
			]
		}`))
	}))
	defer srv.Close()

	client := NewUSDAClient(USDAConfig{BaseURL: srv.URL, APIKey: "test-key"}, nil)
	records, _, err := client.SearchFoods(context.Background(), "sandwich", []string{"Foundation", "SR Legacy"}, 10)
	if err != nil {
		t.Fatalf("SearchFoods failed: %v", err)
	}
	if len(records) != 4 {
		t.Fatalf("expected 4 records, got %d", len(records))
	}

	// 1. 290g sandwich beats generic "100 g" (rank 1) and scales all 100g nutrients by 2.9x.
	sandwich := records[0].Product
	if sandwich.ServingDescription != "1 sandwich (290g)" || sandwich.ServingWeightG == nil || *sandwich.ServingWeightG != 290 {
		t.Fatalf("expected 1 sandwich (290g), got desc=%q weight=%v", sandwich.ServingDescription, sandwich.ServingWeightG)
	}
	if sandwich.CarbsG != 58 || sandwich.SugarG != 8.7 || sandwich.FiberG != 2.9 || sandwich.FatG != 23.2 || sandwich.ProteinG != 34.8 {
		t.Fatalf("unexpected 2.9x scaled macros: %+v", sandwich)
	}
	if sandwich.SaturatedFatG == nil || *sandwich.SaturatedFatG != 7.3 {
		t.Fatalf("expected saturated_fat_g=7.3 (2.5*2.9=7.25 -> 7.3), got %v", sandwich.SaturatedFatG)
	}
	if sandwich.SodiumMg == nil || *sandwich.SodiumMg != 1450 {
		t.Fatalf("expected sodium_mg=1450 (500*2.9), got %v", sandwich.SodiumMg)
	}
	if sandwich.Kcal == nil || *sandwich.Kcal != 580 {
		t.Fatalf("expected kcal=580 (200*2.9), got %v", sandwich.Kcal)
	}
	if issues := SanityCheckOFFProduct(sandwich); len(issues) != 0 {
		t.Fatalf("expected clean sanity check for sandwich, got %+v", issues)
	}

	// 2. Rank 1 "1 piece" (85g) beats Rank 2 "1 cup" (240g) and scales by 0.85x.
	muffin := records[1].Product
	if muffin.ServingDescription != "1 piece (85g)" || muffin.ServingWeightG == nil || *muffin.ServingWeightG != 85 {
		t.Fatalf("expected 1 piece (85g), got desc=%q weight=%v", muffin.ServingDescription, muffin.ServingWeightG)
	}
	if muffin.CarbsG != 42.5 || muffin.FatG != 8.5 || muffin.ProteinG != 4.3 || muffin.Kcal == nil || *muffin.Kcal != 255 {
		t.Fatalf("unexpected 0.85x scaled muffin macros: %+v", muffin)
	}

	// 3. Empty foodMeasures falls back to 100g.
	empty := records[2].Product
	if empty.ServingDescription != "100g" || empty.ServingWeightG == nil || *empty.ServingWeightG != 100 {
		t.Fatalf("expected 100g fallback for empty foodMeasures, got desc=%q weight=%v", empty.ServingDescription, empty.ServingWeightG)
	}
	if empty.CarbsG != 66 || empty.FatG != 7 || empty.ProteinG != 13 || empty.Kcal == nil || *empty.Kcal != 370 {
		t.Fatalf("unexpected 1.0x macros for empty foodMeasures: %+v", empty)
	}

	// 4. Only unusable/generic measures falls back to 100g.
	unusable := records[3].Product
	if unusable.ServingDescription != "100g" || unusable.ServingWeightG == nil || *unusable.ServingWeightG != 100 {
		t.Fatalf("expected 100g fallback for unusable measures, got desc=%q weight=%v", unusable.ServingDescription, unusable.ServingWeightG)
	}
	if unusable.CarbsG != 70 || unusable.FatG != 2 || unusable.ProteinG != 10 || unusable.Kcal == nil || *unusable.Kcal != 350 {
		t.Fatalf("unexpected 1.0x macros for unusable measures: %+v", unusable)
	}
}
