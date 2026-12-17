package foodlib

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

const maxLabelUploadBytes = 20 << 20 // 20 MiB

// Handler exposes the Food Library CRUD, scanner, and GI audit HTTP endpoints.
type Handler struct {
	store      *Store
	off        *OFFClient
	usda       *USDAClient
	vlm        *VLMClient
	estimator  *MealEstimator
	syncEnrich bool
}

// NewHandler wires together the food store, OFF v3 client, and local VLM client.
func NewHandler(store *Store, off *OFFClient, vlm *VLMClient) *Handler {
	return &Handler{
		store: store,
		off:   off,
		vlm:   vlm,
	}
}

// WithUSDA attaches a USDA FoodData Central client for barcode fallback and text search.
func (h *Handler) WithUSDA(usda *USDAClient) *Handler {
	h.usda = usda
	return h
}

// WithMealEstimator attaches an OpenRouter meal estimator for /api/meals/estimate.
func (h *Handler) WithMealEstimator(estimator *MealEstimator) *Handler {
	h.estimator = estimator
	return h
}

// RegisterRoutes mounts all food library and scanner endpoints onto mux.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/foods", h.handleFoods)
	mux.HandleFunc("/api/foods/audit-gi", h.handleAuditGI)
	mux.HandleFunc("/api/foodlib/backfill-scores", h.handleBackfillScores)
	mux.HandleFunc("/api/meals/estimate", h.handleMealEstimate)
	mux.HandleFunc("/api/scanner/health", h.handleScannerHealth)
	mux.HandleFunc("/api/scanner/barcode/{code}", h.handleBarcodeLookup)
	mux.HandleFunc("/api/scanner/usda/search", h.handleUSDASearch)
	mux.HandleFunc("/api/scanner/label", h.handleLabelScan)
	mux.HandleFunc("/api/scanner/ingredients", h.handleIngredientsScan)
}

func (h *Handler) handleFoods(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		foods, err := h.store.ListFoods()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "database_error", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, foods)

	case http.MethodPost:
		var req FoodUpsertRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_request", "Invalid JSON payload")
			return
		}
		created, err := h.store.AddFood(req)
		if err != nil {
			switch {
			case errors.Is(err, ErrDuplicateFood):
				writeJSONError(w, http.StatusConflict, "duplicate_food", err.Error())
			case isInvalidFoodInput(err):
				writeJSONError(w, http.StatusBadRequest, "invalid_request", err.Error())
			case strings.Contains(err.Error(), "required"):
				writeJSONError(w, http.StatusBadRequest, "invalid_request", err.Error())
			default:
				writeJSONError(w, http.StatusInternalServerError, "database_error", "Failed to add food")
			}
			return
		}
		if h.vlm != nil && req.SolidLagMin == nil && req.MatrixCoupling == nil && req.Viscosity == nil {
			h.triggerMatrixEnrichment(created, DefaultMatrixSourceForFood(created.Source, created.IngredientsText))
		}
		if h.syncEnrich && h.store != nil {
			if refreshed, refreshErr := h.store.GetFoodByID(created.ID); refreshErr == nil && refreshed != nil {
				created = refreshed
			}
		}
		writeJSON(w, http.StatusOK, created)

	case http.MethodPut:
		var req FoodUpsertRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_request", "Invalid JSON payload")
			return
		}
		id, err := parseFoodID(r, req.ID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_id", err.Error())
			return
		}
		var prevIngredients string
		if prev, prevErr := h.store.GetFoodByID(id); prevErr == nil && prev != nil {
			prevIngredients = strings.TrimSpace(prev.IngredientsText)
		}
		updated, err := h.store.UpdateFood(id, req)
		if err != nil {
			switch {
			case errors.Is(err, ErrFoodNotFound):
				writeJSONError(w, http.StatusNotFound, "not_found", err.Error())
			case errors.Is(err, ErrDuplicateFood):
				writeJSONError(w, http.StatusConflict, "duplicate_food", err.Error())
			case isInvalidFoodInput(err):
				writeJSONError(w, http.StatusBadRequest, "invalid_request", err.Error())
			case strings.Contains(err.Error(), "required"):
				writeJSONError(w, http.StatusBadRequest, "invalid_request", err.Error())
			default:
				writeJSONError(w, http.StatusInternalServerError, "database_error", "Failed to update food")
			}
			return
		}
		nextIngredients := strings.TrimSpace(updated.IngredientsText)
		if h.vlm != nil && req.IngredientsText != nil && nextIngredients != "" && nextIngredients != prevIngredients &&
			req.SolidLagMin == nil && req.MatrixCoupling == nil && req.Viscosity == nil {
			h.triggerMatrixEnrichment(updated, DefaultMatrixSourceForFood(updated.Source, nextIngredients))
		}
		if h.syncEnrich && h.store != nil {
			if refreshed, refreshErr := h.store.GetFoodByID(updated.ID); refreshErr == nil && refreshed != nil {
				updated = refreshed
			}
		}
		writeJSON(w, http.StatusOK, updated)

	case http.MethodDelete:
		idStr := strings.TrimSpace(r.URL.Query().Get("id"))
		if idStr == "" {
			http.Error(w, "Missing ID", http.StatusBadRequest)
			return
		}
		id, err := strconv.Atoi(idStr)
		if err != nil || id <= 0 {
			http.Error(w, "Invalid ID", http.StatusBadRequest)
			return
		}
		if err := h.store.DeleteFood(id); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "database_error", "Failed to delete food")
			return
		}
		w.WriteHeader(http.StatusOK)

	case http.MethodOptions:
		w.WriteHeader(http.StatusOK)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *Handler) handleScannerHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	vlmURL := ""
	vlmModel := ""
	reachable := false
	modelAvailable := false
	if h.vlm != nil {
		cfg := h.vlm.Config()
		vlmURL = cfg.BaseURL
		vlmModel = cfg.Model
		reachable, modelAvailable = h.vlm.CheckHealth(r.Context())
	}

	usdaStatus := USDAStatus{
		Enabled:      false,
		Status:       "disabled",
		UsingDemoKey: false,
	}
	if h.usda != nil {
		usdaStatus = h.usda.Status()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"vlm_reachable":       reachable,
		"vlm_url":             vlmURL,
		"vlm_model":           vlmModel,
		"vlm_model_available": modelAvailable,
		"off_enabled":         h.off != nil,
		"usda_enabled":        usdaStatus.Enabled,
		"usda_status":         usdaStatus.Status,
		"usda_using_demo_key": usdaStatus.UsingDemoKey,
	})
}

func (h *Handler) handleBarcodeLookup(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	rawCode := r.PathValue("code")
	code := NormalizeBarcode(rawCode)
	if code == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid_barcode", "Barcode is required")
		return
	}

	if h.store != nil {
		existing, err := h.store.FindByBarcode(code)
		if err == nil && existing != nil {
			preview := previewFromExistingFood(existing)
			writeJSON(w, http.StatusOK, preview)
			return
		}
	}

	usdaEnabled := h.usda != nil && h.usda.Enabled()
	if h.off == nil && !usdaEnabled {
		writeJSONError(w, http.StatusServiceUnavailable, "off_disabled", "Open Food Facts and USDA FDC clients are not configured")
		return
	}

	var offProd *OFFProduct
	var offCached bool
	var offErr error
	if h.off != nil {
		offProd, offCached, offErr = h.off.LookupBarcode(r.Context(), code)
		if errors.Is(offErr, ErrInvalidBarcode) {
			writeJSONError(w, http.StatusBadRequest, "invalid_barcode", offErr.Error())
			return
		}
		if offErr == nil && offProd != nil && len(SanityCheckOFFProduct(*offProd)) == 0 {
			preview, _ := h.buildProductPreview(r.Context(), *offProd, "openfoodfacts", "Uncategorized", offCached, true)
			writeJSON(w, http.StatusOK, preview)
			return
		}
	}

	// Fallback to USDA FoodData Central when OFF misses, errors, is disabled,
	// or returns a payload that fails deterministic macro sanity gates.
	var usdaErr error
	if usdaEnabled {
		var usdaRec *USDAFoodRecord
		var usdaCached bool
		usdaRec, usdaCached, usdaErr = h.usda.LookupBarcode(r.Context(), code)
		if usdaErr == nil && usdaRec != nil {
			usdaIssues := SanityCheckOFFProduct(usdaRec.Product)
			if len(usdaIssues) == 0 {
				preview, _ := h.buildProductPreview(r.Context(), usdaRec.Product, "usda_fdc", usdaRec.Category, usdaCached, false)
				writeJSON(w, http.StatusOK, preview)
				return
			}
			if offProd == nil {
				preview, _ := h.buildProductPreview(r.Context(), usdaRec.Product, "usda_fdc", usdaRec.Category, usdaCached, true)
				writeJSON(w, http.StatusOK, preview)
				return
			}
		}
	}

	// If OFF returned a suspect hit and USDA could not supply a clean replacement,
	// preserve the suspect OFF preview + VLM text verification behavior.
	if offProd != nil {
		preview, _ := h.buildProductPreview(r.Context(), *offProd, "openfoodfacts", "Uncategorized", offCached, true)
		writeJSON(w, http.StatusOK, preview)
		return
	}

	if h.off == nil {
		switch {
		case errors.Is(usdaErr, ErrInvalidBarcode):
			writeJSONError(w, http.StatusBadRequest, "invalid_barcode", usdaErr.Error())
		case errors.Is(usdaErr, ErrProductNotFound):
			writeNotFoundPayload(w, code, true, false)
		case errors.Is(usdaErr, ErrUSDARateLimited):
			writeJSONError(w, http.StatusTooManyRequests, "rate_limited", usdaErr.Error())
		case errors.Is(usdaErr, ErrUSDAAuthFailed):
			writeJSONError(w, http.StatusBadGateway, "usda_auth_error", usdaErr.Error())
		default:
			writeJSONError(w, http.StatusBadGateway, "usda_upstream_error", usdaErr.Error())
		}
		return
	}

	switch {
	case errors.Is(offErr, ErrInvalidBarcode):
		writeJSONError(w, http.StatusBadRequest, "invalid_barcode", offErr.Error())
	case errors.Is(offErr, ErrProductNotFound):
		// 404 keeps a JSON contract beyond error/message: the UI uses
		// vlm_fallback_required to prompt a label scan (no image is
		// available here, so the VLM must not be called automatically).
		writeNotFoundPayload(w, code, usdaEnabled, errors.Is(usdaErr, ErrUSDARateLimited))
	case errors.Is(offErr, ErrRateLimited):
		writeJSONError(w, http.StatusTooManyRequests, "rate_limited", offErr.Error())
	default:
		writeJSONError(w, http.StatusBadGateway, "off_upstream_error", offErr.Error())
	}
}

type usdaSearchResultItem struct {
	FdcID    int                `json:"fdc_id"`
	DataType string             `json:"data_type"`
	Preview  ScannedFoodPreview `json:"preview"`
}

func (h *Handler) handleUSDASearch(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if h.usda == nil || !h.usda.Enabled() {
		writeJSONError(w, http.StatusServiceUnavailable, "usda_disabled", "USDA FoodData Central lookup is disabled")
		return
	}

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid_query", "Search query parameter q is required")
		return
	}

	var dataTypes []string
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("data_type"))) {
	case "", "all":
		dataTypes = []string{"Foundation", "SR Legacy", "Branded"}
	case "foundation", "whole", "sr_legacy":
		dataTypes = []string{"Foundation", "SR Legacy"}
	case "branded":
		dataTypes = []string{"Branded"}
	default:
		writeJSONError(w, http.StatusBadRequest, "invalid_data_type", "data_type must be all, foundation, or branded")
		return
	}

	limit := defaultUSDASearchLimit
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid_limit", "limit must be a positive integer")
			return
		}
		limit = parsed
	}

	records, totalHits, err := h.usda.SearchFoods(r.Context(), q, dataTypes, limit)
	if err != nil {
		switch {
		case errors.Is(err, ErrUSDADisabled):
			writeJSONError(w, http.StatusServiceUnavailable, "usda_disabled", err.Error())
		case errors.Is(err, ErrUSDARateLimited):
			writeJSONError(w, http.StatusTooManyRequests, "rate_limited", err.Error())
		case errors.Is(err, ErrUSDAAuthFailed):
			writeJSONError(w, http.StatusBadGateway, "usda_auth_error", err.Error())
		default:
			writeJSONError(w, http.StatusBadGateway, "usda_upstream_error", err.Error())
		}
		return
	}

	results := make([]usdaSearchResultItem, 0, len(records))
	for _, rec := range records {
		preview, _ := h.buildProductPreview(r.Context(), rec.Product, "usda_fdc", rec.Category, false, false)
		results = append(results, usdaSearchResultItem{
			FdcID:    rec.FdcID,
			DataType: rec.DataType,
			Preview:  preview,
		})
	}

	// Surface clean records ahead of sanity-flagged ones while preserving FDC relevance order.
	sort.SliceStable(results, func(i, j int) bool {
		return len(results[i].Preview.SanityIssues) == 0 && len(results[j].Preview.SanityIssues) > 0
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"query":          q,
		"total_hits":     totalHits,
		"results":        results,
		"using_demo_key": h.usda.Status().UsingDemoKey,
	})
}

func (h *Handler) buildProductPreview(ctx context.Context, prod OFFProduct, source, category string, cached, allowVLM bool) (ScannedFoodPreview, []OFFSanityIssue) {
	if strings.TrimSpace(category) == "" {
		category = "Uncategorized"
	}

	// Deterministic sanity gate: only suspect payloads justify spending a
	// VLM chat-completion; clean payloads classify deterministically offline.
	sanityIssues := SanityCheckOFFProduct(prod)
	suspect := len(sanityIssues) > 0

	var tier, rationale string
	var isRescue bool
	vlmUsed := false
	if suspect && allowVLM && h.vlm != nil {
		if t, rat, rescue, llmErr := h.vlm.ClassifyFoodText(
			ctx,
			prod.Name, prod.Brand, prod.IngredientsText,
			prod.CarbsG, prod.SugarG, prod.FatG, prod.ProteinG, prod.FiberG,
		); llmErr == nil {
			tier = t
			rationale = rat
			isRescue = rescue
			vlmUsed = true
		}
	}
	if !vlmUsed {
		// Clean payloads (or VLM errors/fallback) classify deterministically.
		var gi int
		tier, gi, isRescue, rationale = InferGIFromMacrosAndName(
			prod.Name, prod.Brand, prod.IngredientsText,
			prod.CarbsG, prod.SugarG, prod.FatG, prod.ProteinG, prod.FiberG,
		)
		_ = gi
	}

	isRescue = isRescue || IsLikelyLiquidRescue(prod.Name, category, prod.CarbsG, prod.SugarG, prod.FatG, prod.FiberG)
	// Deterministic starch cap first (rapid is reserved for liquids/pure
	// sugars), then the macro clamp. Explicit user-provided GI in the store
	// stays an override and never passes through here.
	tier, gi, wasClamped := ClampGIForFood(tier, CanonicalGI(tier), prod.Name, prod.CarbsG, prod.SugarG, prod.FiberG, prod.FatG, prod.ProteinG)
	if wasClamped && tier != TierRapid {
		rationale = AppendRationale(rationale, "GI safety clamps applied to scanned classification.")
	}

	physicalForm := ClassifyPhysicalForm(prod.Name, category)
	confidence := 0.9
	if source == "usda_fdc" {
		confidence = 0.95
		if suspect {
			confidence = 0.7
		}
	}

	preview := ScannedFoodPreview{
		Name:                prod.Name,
		Brand:               prod.Brand,
		Category:            category,
		ServingDesc:         prod.ServingDescription,
		ServingDescription:  prod.ServingDescription,
		ServingWeightG:      prod.ServingWeightG,
		CarbsG:              prod.CarbsG,
		SugarG:              prod.SugarG,
		FiberG:              prod.FiberG,
		FatG:                prod.FatG,
		SaturatedFatG:       prod.SaturatedFatG,
		SodiumMg:            prod.SodiumMg,
		CaffeineMg:          InferDefaultCaffeineMg(prod.Name),
		ProteinG:            prod.ProteinG,
		Kcal:                prod.Kcal,
		IngredientsText:     prod.IngredientsText,
		Barcode:             prod.Barcode,
		GiTier:              tier,
		GlycemicIndex:       gi,
		GiRationale:         rationale,
		GiClamped:           wasClamped,
		IsLiquidRescue:      isRescue,
		Confidence:          confidence,
		Source:              source,
		Cached:              cached,
		NovaGroup:           prod.NovaGroup,
		NutriscoreGrade:     prod.NutriscoreGrade,
		AdditivesCount:      prod.AdditivesCount,
		PhysicalForm:        physicalForm,
		SanityIssues:        sanityIssues,
		VLMFallbackRequired: suspect,
		VLMVerificationUsed: vlmUsed,
	}

	if source == "openfoodfacts" {
		// Official Open Food Facts scores take precedence and are labeled 'off'
		// so downstream saves never replace them with computed fallbacks.
		if prod.NutriscoreGrade != "" {
			preview.NutriscoreSource = NutriScoreSourceOff
		}
		if prod.NovaGroup != nil {
			preview.NovaSource = NovaSourceOff
		}
	} else if source == "usda_fdc" {
		if input, ok := BuildNutriScoreInput(prod.ServingWeightG, prod.CarbsG, prod.FatG, prod.ProteinG, prod.SugarG, prod.FiberG, prod.SaturatedFatG, prod.SodiumMg, physicalForm); ok {
			if grade := ComputeNutriScore(input); grade != "" {
				preview.NutriscoreGrade = grade
				preview.NutriscoreSource = NutriScoreSourceComputed
			}
		}
		if nova := ComputeNOVAGroupFromIngredients(prod.IngredientsText); nova != nil {
			preview.NovaGroup = nova
			preview.NovaSource = NovaSourceComputedIngredients
		}
	}

	return preview, sanityIssues
}

func (h *Handler) handleLabelScan(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if h.vlm == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "vlm_disabled", "Local VLM scanner is not configured")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxLabelUploadBytes)

	labelBytes, ingredientsBytes, barcode, err := parseLabelScanRequest(r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	preview, err := h.vlm.ScanLabel(r.Context(), labelBytes, ingredientsBytes)
	if err != nil {
		var vlmErr *VLMError
		if errors.As(err, &vlmErr) {
			writeJSONError(w, vlmErr.HTTPStatus, vlmErr.Code, vlmErr.Message)
			return
		}
		writeJSONError(w, http.StatusBadGateway, "vlm_error", err.Error())
		return
	}

	if barcode != "" {
		preview.Barcode = barcode
		if h.store != nil {
			if existing, lookupErr := h.store.FindByBarcode(barcode); lookupErr == nil && existing != nil {
				preview.ExistingFood = existing
			}
		}
	}

	writeJSON(w, http.StatusOK, preview)
}

func (h *Handler) triggerMatrixEnrichment(food *FoodItem, sourceHint string) {
	if h == nil || h.vlm == nil || h.store == nil || food == nil || food.ID <= 0 {
		return
	}
	snapshot := *food
	run := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		meta, err := h.vlm.EnrichFoodMatrix(ctx, FoodMatrixInput{
			Name:            snapshot.Name,
			Brand:           snapshot.Brand,
			Category:        snapshot.Category,
			PhysicalForm:    snapshot.PhysicalForm,
			CarbsG:          snapshot.CarbsG,
			SugarG:          snapshot.SugarG,
			FatG:            snapshot.FatG,
			SaturatedFatG:   snapshot.SaturatedFatG,
			ProteinG:        snapshot.ProteinG,
			FiberG:          snapshot.FiberG,
			ServingWeightG:  snapshot.ServingWeightG,
			IngredientsText: snapshot.IngredientsText,
		}, sourceHint)
		if err != nil || meta == nil {
			if err != nil {
				log.Printf("[FoodMatrix] Auto-enrichment skipped for food %d (%s): %v", snapshot.ID, snapshot.Name, err)
			}
			return
		}
		if _, err := h.store.UpdateFoodMatrix(snapshot.ID, *meta, true); err != nil {
			log.Printf("[FoodMatrix] Failed persisting auto-enriched matrix for food %d (%s): %v", snapshot.ID, snapshot.Name, err)
		}
	}
	if h.syncEnrich {
		run()
		return
	}
	go run()
}

func (h *Handler) handleIngredientsScan(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.vlm == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "vlm_disabled", "Local VLM scanner is not configured")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxLabelUploadBytes)
	if err := r.ParseMultipartForm(maxLabelUploadBytes); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", fmt.Sprintf("parse multipart upload: %v", err))
		return
	}

	ingFile, _, err := r.FormFile("ingredients_image")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "ingredients_image file is required")
		return
	}
	defer ingFile.Close()
	imgBytes, err := io.ReadAll(ingFile)
	if err != nil || len(imgBytes) == 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "failed to read ingredients_image")
		return
	}

	ingredientsText, err := h.vlm.ExtractIngredients(r.Context(), imgBytes)
	if err != nil {
		var vlmErr *VLMError
		if errors.As(err, &vlmErr) {
			writeJSONError(w, vlmErr.HTTPStatus, vlmErr.Code, vlmErr.Message)
			return
		}
		writeJSONError(w, http.StatusBadGateway, "vlm_error", err.Error())
		return
	}

	parseFloatField := func(key string) float64 {
		raw := strings.TrimSpace(r.FormValue(key))
		if raw == "" {
			return 0
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return 0
		}
		return v
	}
	parseOptionalFloatField := func(key string, minAllowed float64, strictPositive bool) *float64 {
		raw := strings.TrimSpace(r.FormValue(key))
		if raw == "" {
			return nil
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
		if strictPositive {
			if v <= minAllowed {
				return nil
			}
		} else if v < minAllowed {
			return nil
		}
		return &v
	}

	var foodID int
	if rawID := strings.TrimSpace(r.FormValue("food_id")); rawID != "" {
		parsedID, idErr := strconv.Atoi(rawID)
		if idErr != nil || parsedID <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid_id", "food_id must be a positive integer")
			return
		}
		foodID = parsedID
	}

	resp := map[string]any{
		"ingredients_text": ingredientsText,
	}

	if foodID > 0 {
		if h.store == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "database_unavailable", "Food store is unavailable")
			return
		}
		existing, getErr := h.store.GetFoodByID(foodID)
		if getErr != nil {
			if errors.Is(getErr, ErrFoodNotFound) {
				writeJSONError(w, http.StatusNotFound, "not_found", getErr.Error())
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "database_error", getErr.Error())
			return
		}

		meta, enrichErr := h.vlm.EnrichFoodMatrix(r.Context(), FoodMatrixInput{
			Name:            existing.Name,
			Brand:           existing.Brand,
			Category:        existing.Category,
			PhysicalForm:    existing.PhysicalForm,
			CarbsG:          existing.CarbsG,
			SugarG:          existing.SugarG,
			FatG:            existing.FatG,
			SaturatedFatG:   existing.SaturatedFatG,
			ProteinG:        existing.ProteinG,
			FiberG:          existing.FiberG,
			ServingWeightG:  existing.ServingWeightG,
			IngredientsText: ingredientsText,
		}, MatrixSourceLLMScan)

		saved, saveErr := h.store.UpdateFoodIngredientsAndMatrix(foodID, ingredientsText, meta)
		if saveErr != nil {
			writeJSONError(w, http.StatusInternalServerError, "database_error", fmt.Sprintf("Failed to save scanned ingredients: %v", saveErr))
			return
		}
		resp["food"] = saved
		if meta != nil {
			resp["matrix"] = meta
		}
		if enrichErr != nil {
			resp["enrichment_error"] = enrichErr.Error()
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	carbs := parseFloatField("carbs_g")
	sugar := parseFloatField("sugar_g")
	fat := parseFloatField("fat_g")
	satFat := parseOptionalFloatField("saturated_fat_g", 0, false)
	protein := parseFloatField("protein_g")
	fiber := parseFloatField("fiber_g")
	servingWeight := parseOptionalFloatField("serving_weight_g", 0, true)
	if name != "" || carbs > 0 || fat > 0 || protein > 0 || fiber > 0 {
		meta, enrichErr := h.vlm.EnrichFoodMatrix(r.Context(), FoodMatrixInput{
			Name:            name,
			Brand:           strings.TrimSpace(r.FormValue("brand")),
			Category:        strings.TrimSpace(r.FormValue("category")),
			CarbsG:          carbs,
			SugarG:          sugar,
			FatG:            fat,
			SaturatedFatG:   satFat,
			ProteinG:        protein,
			FiberG:          fiber,
			ServingWeightG:  servingWeight,
			IngredientsText: ingredientsText,
		}, MatrixSourceLLMScan)
		if meta != nil {
			resp["matrix"] = meta
		}
		if enrichErr != nil {
			resp["enrichment_error"] = enrichErr.Error()
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

func parseLabelScanRequest(r *http.Request) (labelBytes []byte, ingredientsBytes []byte, barcode string, err error) {
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(maxLabelUploadBytes); err != nil {
			return nil, nil, "", fmt.Errorf("parse multipart upload: %w", err)
		}
		labelFile, _, err := r.FormFile("label_image")
		if err != nil {
			return nil, nil, "", fmt.Errorf("label_image file is required")
		}
		defer labelFile.Close()
		labelBytes, err = io.ReadAll(labelFile)
		if err != nil || len(labelBytes) == 0 {
			return nil, nil, "", fmt.Errorf("failed to read label_image")
		}

		if ingFile, _, ingErr := r.FormFile("ingredients_image"); ingErr == nil {
			defer ingFile.Close()
			ingredientsBytes, _ = io.ReadAll(ingFile)
		}
		barcode = NormalizeBarcode(r.FormValue("barcode"))
		return labelBytes, ingredientsBytes, barcode, nil
	}

	var body struct {
		LabelImage       string `json:"label_image"`
		IngredientsImage string `json:"ingredients_image"`
		Barcode          string `json:"barcode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, nil, "", fmt.Errorf("invalid JSON request body")
	}
	labelBytes, err = decodeBase64Image(body.LabelImage)
	if err != nil || len(labelBytes) == 0 {
		return nil, nil, "", fmt.Errorf("label_image base64 payload is required")
	}
	if strings.TrimSpace(body.IngredientsImage) != "" {
		ingredientsBytes, err = decodeBase64Image(body.IngredientsImage)
		if err != nil {
			return nil, nil, "", fmt.Errorf("invalid ingredients_image base64 payload: %w", err)
		}
	}
	barcode = NormalizeBarcode(body.Barcode)
	return labelBytes, ingredientsBytes, barcode, nil
}

func decodeBase64Image(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	if idx := strings.Index(s, ","); idx >= 0 && strings.HasPrefix(strings.ToLower(s[:idx]), "data:") {
		s = s[idx+1:]
	}
	decoded, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(s)
		if err != nil {
			return nil, err
		}
	}
	return decoded, nil
}

// GIAuditDiff represents one Food Library entry whose GI tier/index was flagged by ClampGIForMacros.
type GIAuditDiff struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	OldTier   string `json:"old_tier"`
	OldGI     int    `json:"old_gi"`
	NewTier   string `json:"new_tier"`
	NewGI     int    `json:"new_gi"`
	Rationale string `json:"rationale"`
}

// GIAuditResponse summarizes a dry-run or applied GI safety audit.
type GIAuditResponse struct {
	DryRun       bool          `json:"dry_run"`
	TotalScanned int           `json:"total_scanned"`
	FlaggedCount int           `json:"flagged_count"`
	UpdatedCount int           `json:"updated_count"`
	Diffs        []GIAuditDiff `json:"diffs"`
}

func (h *Handler) handleAuditGI(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	req := struct {
		DryRun *bool `json:"dry_run"`
	}{}
	if r.Body != nil {
		decErr := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)
		if decErr != nil && !errors.Is(decErr, io.EOF) {
			writeJSONError(w, http.StatusBadRequest, "invalid_request", "Invalid JSON payload")
			return
		}
	}
	dryRun := true
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}

	foods, err := h.store.ListFoods()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "database_error", err.Error())
		return
	}

	diffs := make([]GIAuditDiff, 0)
	updatedCount := 0

	for _, f := range foods {
		isRescue := IsLikelyLiquidRescue(f.Name, f.Category, f.CarbsG, f.SugarG, f.FatG, f.FiberG)
		newTier, newGI, wasClamped, clampRationale := ClampGIForMacros(
			f.GiTier, f.GlycemicIndex, f.CarbsG, f.SugarG, f.FatG, f.ProteinG, f.FiberG, isRescue,
		)
		if !wasClamped {
			continue
		}

		diffs = append(diffs, GIAuditDiff{
			ID:        f.ID,
			Name:      f.Name,
			OldTier:   f.GiTier,
			OldGI:     f.GlycemicIndex,
			NewTier:   newTier,
			NewGI:     newGI,
			Rationale: clampRationale,
		})

		if !dryRun {
			mergedRationale := AppendRationale(f.GiRationale, clampRationale)
			if err := h.store.UpdateFoodGI(f.ID, newTier, newGI, true, mergedRationale); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "database_error", err.Error())
				return
			}
			updatedCount++
		}
	}

	writeJSON(w, http.StatusOK, GIAuditResponse{
		DryRun:       dryRun,
		TotalScanned: len(foods),
		FlaggedCount: len(diffs),
		UpdatedCount: updatedCount,
		Diffs:        diffs,
	})
}

// handleBackfillScores runs the idempotent Food Library score backfill
// (missing physical_form / Nutri-Score / NOVA with explicit provenance).
// Valid official Open Food Facts ('off') and user-edited ('manual') values
// are never overwritten; blank/"unknown"/zero scores are treated as missing
// and scored even on Manual Entry foods.
func (h *Handler) handleBackfillScores(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	res, err := h.store.BackfillScores()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "database_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func previewFromExistingFood(f *FoodItem) ScannedFoodPreview {
	return ScannedFoodPreview{
		Name:               f.Name,
		Brand:              f.Brand,
		Category:           f.Category,
		ServingDesc:        f.ServingDesc,
		ServingDescription: f.ServingDesc,
		ServingWeightG:     f.ServingWeightG,
		CarbsG:             f.CarbsG,
		SugarG:             f.SugarG,
		FiberG:             f.FiberG,
		FatG:               f.FatG,
		SaturatedFatG:      f.SaturatedFatG,
		SodiumMg:           f.SodiumMg,
		CaffeineMg:         f.CaffeineMg,
		AlcoholGrams:       f.AlcoholGrams,
		ProteinG:           f.ProteinG,
		IngredientsText:    f.IngredientsText,
		Barcode:            f.Barcode,
		GiTier:             f.GiTier,
		GlycemicIndex:      f.GlycemicIndex,
		GiRationale:        f.GiRationale,
		GiClamped:          f.GiClamped,
		IsLiquidRescue:     IsLikelyLiquidRescue(f.Name, f.Category, f.CarbsG, f.SugarG, f.FatG, f.FiberG),
		Confidence:         1.0,
		Source:             f.Source,
		ExistingFood:       f,
		NovaGroup:          f.NovaGroup,
		NutriscoreGrade:    f.NutriscoreGrade,
		NutriscoreSource:   f.NutriscoreSource,
		NovaSource:         f.NovaSource,
		AdditivesCount:     f.AdditivesCount,
		PhysicalForm:       f.PhysicalForm,
	}
}

// isInvalidFoodInput reports whether err is a typed validation failure from
// the extended food contract (portions, serving metadata).
func isInvalidFoodInput(err error) bool {
	var invErr *ErrInvalidFoodInput
	return errors.As(err, &invErr)
}

func parseFoodID(r *http.Request, bodyID int) (int, error) {
	idStr := strings.TrimSpace(r.URL.Query().Get("id"))
	if idStr == "" {
		if bodyID > 0 {
			return bodyID, nil
		}
		return 0, fmt.Errorf("Missing ID")
	}
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("Invalid ID")
	}
	return id, nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// writeNotFoundPayload emits the structured barcode 404 body. Beyond the legacy
// error/message pair it carries vlm_fallback_required=true and a
// barcode_not_found sanity issue so the UI can prompt a label scan. No VLM
// call happens automatically here: no product image is available.
func writeNotFoundPayload(w http.ResponseWriter, barcode string, usdaChecked, usdaRateLimited bool) {
	detail := fmt.Sprintf("No Open Food Facts product exists for barcode %s; scan the label to add it.", barcode)
	if usdaChecked && usdaRateLimited {
		detail = fmt.Sprintf("No Open Food Facts product exists for barcode %s (USDA FDC rate limit reached); scan the label to add it.", barcode)
	} else if usdaChecked {
		detail = fmt.Sprintf("No Open Food Facts or USDA FDC product exists for barcode %s; scan the label to add it.", barcode)
	}
	writeJSON(w, http.StatusNotFound, map[string]any{
		"error":                 "product_not_found",
		"message":               fmt.Sprintf("No product found for barcode %s", barcode),
		"vlm_fallback_required": true,
		"sanity_issues": []OFFSanityIssue{{
			Code:   SanityCodeBarcodeNotFound,
			Detail: detail,
		}},
	})
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{
		"error":   code,
		"message": message,
	})
}

func (h *Handler) handleMealEstimate(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
	var req MealEstimateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "Invalid JSON payload: "+err.Error())
		return
	}

	if strings.TrimSpace(req.Text) == "" && strings.TrimSpace(req.ImageBase64) == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "Provide a meal description, a plate photo, or both.")
		return
	}

	if h.estimator == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "estimator_unconfigured", "Quick Estimate service is not configured")
		return
	}

	res, err := h.estimator.Estimate(r.Context(), req)
	if err != nil {
		var estErr *EstimatorError
		if errors.As(err, &estErr) {
			writeJSONError(w, estErr.HTTPStatus, estErr.Code, estErr.Message)
			return
		}
		writeJSONError(w, http.StatusBadGateway, "estimator_error", err.Error())
		return
	}

	writeJSON(w, http.StatusOK, res)
}
