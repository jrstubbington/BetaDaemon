package foodlib

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func TestEnsureSchema_MigratesLegacyFoodsTableIdempotently(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	// Simulate an old BetaDaemon foods table prior to scanner migration.
	_, err = db.Exec(`CREATE TABLE foods (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL UNIQUE,
		category TEXT NOT NULL DEFAULT 'Uncategorized',
		serving_desc TEXT NOT NULL,
		carbs_g REAL NOT NULL,
		fat_g REAL NOT NULL,
		protein_g REAL NOT NULL,
		sugar_g REAL NOT NULL,
		fiber_g REAL NOT NULL DEFAULT 0.0,
		gi_tier TEXT NOT NULL DEFAULT '',
		glycemic_index INTEGER NOT NULL DEFAULT 0
	)`)
	if err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	_, err = db.Exec(`INSERT INTO foods (name, category, serving_desc, carbs_g, fat_g, protein_g, sugar_g, fiber_g, gi_tier, glycemic_index)
		VALUES ('White Jasmine Rice', 'Uncategorized', '1 Cup', 45, 0.5, 4, 0, 0, 'fast', 75)`)
	if err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}

	// Run EnsureSchema twice to prove idempotency.
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema #1: %v", err)
	}
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema #2: %v", err)
	}

	store := NewStore(db)
	items, err := store.ListFoods()
	if err != nil {
		t.Fatalf("ListFoods after migration: %v", err)
	}
	if len(items) != 1 || items[0].Name != "White Jasmine Rice" || items[0].Source != "manual" {
		t.Fatalf("unexpected migrated row: %+v", items)
	}
}

func TestHandlers_LegacyAndExtendedFoodsCRUD(t *testing.T) {
	store, _ := newTestStore(t)
	h := NewHandler(store, nil, nil)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	// 1. Legacy POST omitting all new metadata fields.
	legacyBody := `{"name":"Oatmeal","category":"Breakfast","serving_desc":"1 pkg","carbs_g":33,"fat_g":2,"protein_g":4,"sugar_g":12,"fiber_g":3,"gi_tier":"medium","glycemic_index":55}`
	req := httptest.NewRequest(http.MethodPost, "/api/foods", strings.NewReader(legacyBody))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy POST status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Extended POST with barcode, brand, ingredients_text, source, and OFF quality metadata.
	extBody := `{"name":"PB Crackers","category":"Snacks","serving_desc":"1 pack","serving_weight_g":39,"carbs_g":25,"fat_g":8,"saturated_fat_g":2.5,"protein_g":4,"sugar_g":2,"fiber_g":1,"gi_tier":"medium","glycemic_index":55,"barcode":"04122069123","brand":"H-E-B","ingredients_text":"Wheat flour, peanuts","source":"openfoodfacts","gi_clamped":true,"gi_rationale":"Capped from fast to medium.","nova_group":4,"nutriscore_grade":"d","additives_count":3}`
	req2 := httptest.NewRequest(http.MethodPost, "/api/foods", strings.NewReader(extBody))
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("extended POST status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	var created FoodItem
	if err := json.Unmarshal(rec2.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created food: %v", err)
	}
	if created.NovaGroup == nil || *created.NovaGroup != 4 || created.NutriscoreGrade != "d" ||
		created.SaturatedFatG == nil || *created.SaturatedFatG != 2.5 ||
		created.AdditivesCount == nil || *created.AdditivesCount != 3 {
		t.Fatalf("expected persisted food quality metadata, got %+v", created)
	}

	// 3. Legacy PUT editing carbs_g on the scanned item must preserve barcode/brand/source and OFF metadata.
	legacyPut := `{"name":"PB Crackers","category":"Snacks","serving_desc":"1 pack","carbs_g":26,"fat_g":8,"protein_g":4,"sugar_g":2,"fiber_g":1,"gi_tier":"medium","glycemic_index":55}`
	req3 := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/foods?id=%d", created.ID), strings.NewReader(legacyPut))
	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("legacy PUT status=%d body=%s", rec3.Code, rec3.Body.String())
	}
	var updated FoodItem
	if err := json.Unmarshal(rec3.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated food: %v", err)
	}
	if updated.CarbsG != 26 || updated.Barcode != "04122069123" || updated.Brand != "H-E-B" || updated.Source != "openfoodfacts" || !updated.GiClamped {
		t.Fatalf("legacy PUT did not preserve metadata cleanly: %+v", updated)
	}
	if updated.NovaGroup == nil || *updated.NovaGroup != 4 || updated.NutriscoreGrade != "d" ||
		updated.SaturatedFatG == nil || *updated.SaturatedFatG != 2.5 ||
		updated.AdditivesCount == nil || *updated.AdditivesCount != 3 {
		t.Fatalf("legacy PUT did not preserve OFF quality metadata: %+v", updated)
	}
}

func TestHandlers_ScannerAndAuditGI(t *testing.T) {
	store, _ := newTestStore(t)

	// Seed foods for GI audit: 2 traps + 2 genuine fast/rapid + 1 already-clamped/safe.
	_, _ = store.AddFood(FoodUpsertRequest{Name: "HEB Mushroom Pizza", ServingDesc: "1 Pizza", CarbsG: 120, FatG: 32, ProteinG: 40, SugarG: 6, FiberG: 5, GiTier: "fast", GlycemicIndex: 75})
	_, _ = store.AddFood(FoodUpsertRequest{Name: "Uncured Hot Dog", ServingDesc: "1 Link", CarbsG: 1, FatG: 11, ProteinG: 6, SugarG: 1, FiberG: 0, GiTier: "rapid", GlycemicIndex: 90})
	_, _ = store.AddFood(FoodUpsertRequest{Name: "White Jasmine Rice", ServingDesc: "1 Cup", CarbsG: 45, FatG: 0.5, ProteinG: 4, SugarG: 0, FiberG: 0, GiTier: "fast", GlycemicIndex: 75})
	_, _ = store.AddFood(FoodUpsertRequest{Name: "Gatorade Powder", Category: "Rescue/Fast Sugar", ServingDesc: "1 Pkg", CarbsG: 20, FatG: 0, ProteinG: 0, SugarG: 19, FiberG: 0, GiTier: "rapid", GlycemicIndex: 90})

	offSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"status": "success",
			"product": {
				"product_name_en": "Chili Cheese Crackers",
				"brands": "SnackCo",
				"serving_size": "35g",
				"serving_quantity": 35,
				"ingredients_text_en": "Enriched flour, vegetable oil, cheddar cheese",
				"nutriments": {
					"carbohydrates_serving": 22,
					"sugars_serving": 3,
					"fat_serving": 10,
					"proteins_serving": 3,
					"fiber_serving": 1
				}
			}
		}`))
	}))
	defer offSrv.Close()

	vlmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"qwen3-vl:8b"}]}`))
		case "/chat/completions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": `{"name":"Label Snack","brand":"TestBrand","serving_description":"1 bar (40g)","serving_weight_g":40,"carbs_g":24,"sugar_g":8,"fiber_g":2,"fat_g":9,"protein_g":5,"ingredients_text":"oats, almonds","gi_tier":"fast","gi_rationale":"Processed oat bar.","is_liquid_rescue":false,"confidence":0.9}`}},
				},
			})
		}
	}))
	defer vlmSrv.Close()

	offClient := NewOFFClient(OFFConfig{BaseURL: offSrv.URL, Timeout: 5 * time.Second}, store)
	vlmClient := NewVLMClient(VLMConfig{BaseURL: vlmSrv.URL, Model: "qwen3-vl:8b", Timeout: 5 * time.Second})

	h := NewHandler(store, offClient, vlmClient)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	// 1. /api/scanner/health
	healthRec := httptest.NewRecorder()
	mux.ServeHTTP(healthRec, httptest.NewRequest(http.MethodGet, "/api/scanner/health", nil))
	if healthRec.Code != http.StatusOK {
		t.Fatalf("health status=%d", healthRec.Code)
	}
	var healthResp map[string]any
	_ = json.Unmarshal(healthRec.Body.Bytes(), &healthResp)
	if healthResp["vlm_reachable"] != true || healthResp["off_enabled"] != true {
		t.Fatalf("unexpected health response: %+v", healthResp)
	}

	// 2. /api/scanner/barcode/{code} with offline/unreachable VLM fallback -> still works via heuristic + clamp.
	closedVLM := NewVLMClient(VLMConfig{BaseURL: "http://127.0.0.1:1", Model: "qwen3-vl:8b", Timeout: 200 * time.Millisecond})
	hOfflineVLM := NewHandler(store, offClient, closedVLM)
	muxOffline := http.NewServeMux()
	hOfflineVLM.RegisterRoutes(muxOffline)

	bcRec := httptest.NewRecorder()
	muxOffline.ServeHTTP(bcRec, httptest.NewRequest(http.MethodGet, "/api/scanner/barcode/99887766", nil))
	if bcRec.Code != http.StatusOK {
		t.Fatalf("barcode lookup failed: status=%d body=%s", bcRec.Code, bcRec.Body.String())
	}
	var bcPreview ScannedFoodPreview
	_ = json.Unmarshal(bcRec.Body.Bytes(), &bcPreview)
	if bcPreview.Source != "openfoodfacts" || bcPreview.GiTier != TierMedium || bcPreview.Barcode != "99887766" {
		t.Fatalf("unexpected barcode preview: %+v", bcPreview)
	}

	// 3. /api/scanner/label multipart upload (never auto-saves).
	jpgBytes := makeTestJPEG(t, 120, 120)
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, _ := mw.CreateFormFile("label_image", "label.jpg")
	_, _ = fw.Write(jpgBytes)
	_ = mw.WriteField("barcode", "11223344")
	_ = mw.Close()

	mpReq := httptest.NewRequest(http.MethodPost, "/api/scanner/label", &mpBuf)
	mpReq.Header.Set("Content-Type", mw.FormDataContentType())
	mpRec := httptest.NewRecorder()
	mux.ServeHTTP(mpRec, mpReq)
	if mpRec.Code != http.StatusOK {
		t.Fatalf("multipart label scan failed: status=%d body=%s", mpRec.Code, mpRec.Body.String())
	}
	var labelPreview ScannedFoodPreview
	_ = json.Unmarshal(mpRec.Body.Bytes(), &labelPreview)
	if labelPreview.Source != "vlm_scan" || !labelPreview.GiClamped || labelPreview.GiTier != TierMedium || labelPreview.Barcode != "11223344" {
		t.Fatalf("unexpected label scan preview: %+v", labelPreview)
	}

	// Also verify JSON base64 label scan works and did not persist to SQLite.
	jsonScanBody, _ := json.Marshal(map[string]string{
		"label_image": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpgBytes),
	})
	jsonReq := httptest.NewRequest(http.MethodPost, "/api/scanner/label", bytes.NewReader(jsonScanBody))
	jsonReq.Header.Set("Content-Type", "application/json")
	jsonRec := httptest.NewRecorder()
	mux.ServeHTTP(jsonRec, jsonReq)
	if jsonRec.Code != http.StatusOK {
		t.Fatalf("json label scan failed: status=%d body=%s", jsonRec.Code, jsonRec.Body.String())
	}
	foodsBeforeAudit, _ := store.ListFoods()
	if len(foodsBeforeAudit) != 4 {
		t.Fatalf("expected 4 foods in store (scans must not auto-save), got %d", len(foodsBeforeAudit))
	}

	// 4. POST /api/foods/audit-gi dry_run=true -> flags 2 items without modifying DB.
	dryRec := httptest.NewRecorder()
	mux.ServeHTTP(dryRec, httptest.NewRequest(http.MethodPost, "/api/foods/audit-gi", strings.NewReader(`{"dry_run":true}`)))
	if dryRec.Code != http.StatusOK {
		t.Fatalf("audit dry_run failed: status=%d body=%s", dryRec.Code, dryRec.Body.String())
	}
	var dryResp GIAuditResponse
	_ = json.Unmarshal(dryRec.Body.Bytes(), &dryResp)
	if !dryResp.DryRun || dryResp.TotalScanned != 4 || dryResp.FlaggedCount != 2 || dryResp.UpdatedCount != 0 {
		t.Fatalf("unexpected dry_run audit response: %+v", dryResp)
	}

	// 5. POST /api/foods/audit-gi dry_run=false -> applies the 2 updates.
	applyRec := httptest.NewRecorder()
	mux.ServeHTTP(applyRec, httptest.NewRequest(http.MethodPost, "/api/foods/audit-gi", strings.NewReader(`{"dry_run":false}`)))
	if applyRec.Code != http.StatusOK {
		t.Fatalf("audit apply failed: status=%d body=%s", applyRec.Code, applyRec.Body.String())
	}
	var applyResp GIAuditResponse
	_ = json.Unmarshal(applyRec.Body.Bytes(), &applyResp)
	if applyResp.DryRun || applyResp.FlaggedCount != 2 || applyResp.UpdatedCount != 2 {
		t.Fatalf("unexpected apply audit response: %+v", applyResp)
	}

	// Second dry_run should now report 0 flagged items.
	dryRec2 := httptest.NewRecorder()
	mux.ServeHTTP(dryRec2, httptest.NewRequest(http.MethodPost, "/api/foods/audit-gi", strings.NewReader(`{"dry_run":true}`)))
	var dryResp2 GIAuditResponse
	_ = json.Unmarshal(dryRec2.Body.Bytes(), &dryResp2)
	if dryResp2.FlaggedCount != 0 {
		t.Fatalf("expected 0 flagged items after apply, got %+v", dryResp2)
	}

	// Confirm barcode lookup returns existing_food when barcode is saved locally.
	_, _ = store.AddFood(FoodUpsertRequest{
		Name:        "Saved Barcode Item",
		ServingDesc: "1 unit",
		CarbsG:      15,
		Barcode:     strPtr("555666777"),
	})
	existingRec := httptest.NewRecorder()
	mux.ServeHTTP(existingRec, httptest.NewRequest(http.MethodGet, "/api/scanner/barcode/555666777", nil))
	if existingRec.Code != http.StatusOK {
		t.Fatalf("existing barcode lookup failed: status=%d", existingRec.Code)
	}
	var existingPreview ScannedFoodPreview
	_ = json.Unmarshal(existingRec.Body.Bytes(), &existingPreview)
	if existingPreview.ExistingFood == nil || existingPreview.ExistingFood.Name != "Saved Barcode Item" {
		t.Fatalf("expected existing_food populated, got %+v", existingPreview)
	}
}

// newOFFPayloadServer returns a test OFF server serving payloadJSON for every
// barcode, plus a func to set the payload (e.g. to a 404).
func newOFFPayloadServer(t *testing.T, payloadJSON string) (*httptest.Server, *atomic.Value) {
	t.Helper()
	payload := &atomic.Value{}
	payload.Store(payloadJSON)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := payload.Load().(string)
		if body == "404" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"status": "failure"}`))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, payload
}

const offCleanPayload = `{
	"status": "success",
	"product": {
		"product_name_en": "Chili Cheese Crackers",
		"brands": "SnackCo",
		"serving_size": "35g",
		"serving_quantity": 35,
		"ingredients_text_en": "Enriched flour, vegetable oil, cheddar cheese",
		"nutriments": {
			"carbohydrates_serving": 22,
			"sugars_serving": 3,
			"fat_serving": 10,
			"proteins_serving": 3,
			"fiber_serving": 1,
			"energy-kcal_serving": 190
		}
	}
}`

// offSuspectPayload has sugars > carbs, which must trip the deterministic
// sanity gate and force VLM text verification.
const offSuspectPayload = `{
	"status": "success",
	"product": {
		"product_name_en": "Suspect Sugar Bombs",
		"brands": "SnackCo",
		"serving_size": "30g",
		"serving_quantity": 30,
		"ingredients_text_en": "Sugar, more sugar",
		"nutriments": {
			"carbohydrates_serving": 10,
			"sugars_serving": 25,
			"fat_serving": 1,
			"proteins_serving": 1,
			"fiber_serving": 0,
			"energy-kcal_serving": 150
		}
	}
}`

func TestHandlers_BarcodeSanityGate(t *testing.T) {
	store, _ := newTestStore(t)

	var chatCalls int32
	vlmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"qwen3-vl:8b"}]}`))
		case "/chat/completions":
			atomic.AddInt32(&chatCalls, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": `{"gi_tier":"fast","gi_rationale":"VLM check.","is_liquid_rescue":false}`}},
				},
			})
		}
	}))
	defer vlmSrv.Close()

	offSrv, offPayload := newOFFPayloadServer(t, offCleanPayload)
	offClient := NewOFFClient(OFFConfig{BaseURL: offSrv.URL, Timeout: 5 * time.Second}, store)
	vlmClient := NewVLMClient(VLMConfig{BaseURL: vlmSrv.URL, Model: "qwen3-vl:8b", Timeout: 5 * time.Second})
	h := NewHandler(store, offClient, vlmClient)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	t.Run("clean OFF hit skips VLM entirely", func(t *testing.T) {
		atomic.StoreInt32(&chatCalls, 0)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/scanner/barcode/44000001", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("clean lookup status=%d body=%s", rec.Code, rec.Body.String())
		}
		var preview ScannedFoodPreview
		if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
			t.Fatalf("decode preview: %v", err)
		}
		if got := atomic.LoadInt32(&chatCalls); got != 0 {
			t.Fatalf("VLM received %d chat-completion requests; expected 0", got)
		}
		if preview.VLMFallbackRequired {
			t.Fatalf("expected vlm_fallback_required=false, got %+v", preview.VLMFallbackRequired)
		}
		if preview.VLMVerificationUsed {
			t.Fatalf("expected vlm_verification_used=false")
		}
		if len(preview.SanityIssues) != 0 {
			t.Fatalf("expected empty sanity_issues, got %+v", preview.SanityIssues)
		}
		if preview.Kcal == nil || *preview.Kcal != 190 {
			t.Fatalf("expected kcal=190 from OFF, got %v", preview.Kcal)
		}
	})

	t.Run("suspect OFF hit triggers VLM verification", func(t *testing.T) {
		atomic.StoreInt32(&chatCalls, 0)
		offPayload.Store(offSuspectPayload)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/scanner/barcode/44000002", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("suspect lookup status=%d body=%s", rec.Code, rec.Body.String())
		}
		var preview ScannedFoodPreview
		if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
			t.Fatalf("decode preview: %v", err)
		}
		if got := atomic.LoadInt32(&chatCalls); got != 1 {
			t.Fatalf("VLM received %d chat-completion requests; expected exactly 1", got)
		}
		if !preview.VLMFallbackRequired {
			t.Fatalf("expected vlm_fallback_required=true")
		}
		if !preview.VLMVerificationUsed {
			t.Fatalf("expected vlm_verification_used=true")
		}
		if len(preview.SanityIssues) == 0 {
			t.Fatalf("expected non-empty sanity_issues")
		}
	})

	t.Run("OFF 404 returns structured fallback body", func(t *testing.T) {
		atomic.StoreInt32(&chatCalls, 0)
		offPayload.Store("404")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/scanner/barcode/44000003", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("404 lookup status=%d body=%s", rec.Code, rec.Body.String())
		}
		if got := atomic.LoadInt32(&chatCalls); got != 0 {
			t.Fatalf("VLM received %d chat-completion requests on 404; expected 0", got)
		}
		var body struct {
			Error              string          `json:"error"`
			Message            string          `json:"message"`
			VLMFallbackRequired bool           `json:"vlm_fallback_required"`
			SanityIssues       []OFFSanityIssue `json:"sanity_issues"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode 404 body: %v", err)
		}
		if body.Error != "product_not_found" {
			t.Fatalf("expected error=product_not_found, got %q", body.Error)
		}
		if !body.VLMFallbackRequired {
			t.Fatalf("expected vlm_fallback_required=true in 404 body")
		}
		if len(body.SanityIssues) != 1 || body.SanityIssues[0].Code != "barcode_not_found" {
			t.Fatalf("expected barcode_not_found sanity issue, got %+v", body.SanityIssues)
		}
	})

	t.Run("local DB short-circuit has no fallback signal", func(t *testing.T) {
		_, _ = store.AddFood(FoodUpsertRequest{
			Name:        "Local Item",
			ServingDesc: "1 unit",
			CarbsG:      15,
			Barcode:     strPtr("44000099"),
		})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/scanner/barcode/44000099", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("local lookup status=%d body=%s", rec.Code, rec.Body.String())
		}
		var preview ScannedFoodPreview
		if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
			t.Fatalf("decode preview: %v", err)
		}
		if preview.VLMFallbackRequired || preview.VLMVerificationUsed || len(preview.SanityIssues) != 0 {
			t.Fatalf("local DB short-circuit must not signal fallback: %+v", preview)
		}
	})
}

func strPtr(s string) *string { return &s }
