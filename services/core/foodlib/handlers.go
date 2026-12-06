package foodlib

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

const maxLabelUploadBytes = 20 << 20 // 20 MiB

// Handler exposes the Food Library CRUD, scanner, and GI audit HTTP endpoints.
type Handler struct {
	store *Store
	off   *OFFClient
	vlm   *VLMClient
}

// NewHandler wires together the food store, OFF v3 client, and local VLM client.
func NewHandler(store *Store, off *OFFClient, vlm *VLMClient) *Handler {
	return &Handler{
		store: store,
		off:   off,
		vlm:   vlm,
	}
}

// RegisterRoutes mounts all food library and scanner endpoints onto mux.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/foods", h.handleFoods)
	mux.HandleFunc("/api/foods/audit-gi", h.handleAuditGI)
	mux.HandleFunc("/api/foodlib/backfill-scores", h.handleBackfillScores)
	mux.HandleFunc("/api/scanner/health", h.handleScannerHealth)
	mux.HandleFunc("/api/scanner/barcode/{code}", h.handleBarcodeLookup)
	mux.HandleFunc("/api/scanner/label", h.handleLabelScan)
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

	writeJSON(w, http.StatusOK, map[string]any{
		"vlm_reachable":       reachable,
		"vlm_url":             vlmURL,
		"vlm_model":           vlmModel,
		"vlm_model_available": modelAvailable,
		"off_enabled":         h.off != nil,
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

	if h.off == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "off_disabled", "Open Food Facts client is not configured")
		return
	}

	prod, cached, err := h.off.LookupBarcode(r.Context(), code)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidBarcode):
			writeJSONError(w, http.StatusBadRequest, "invalid_barcode", err.Error())
		case errors.Is(err, ErrProductNotFound):
			// 404 keeps a JSON contract beyond error/message: the UI uses
			// vlm_fallback_required to prompt a label scan (no image is
			// available here, so the VLM must not be called automatically).
			writeNotFoundPayload(w, code)
		case errors.Is(err, ErrRateLimited):
			writeJSONError(w, http.StatusTooManyRequests, "rate_limited", err.Error())
		default:
			writeJSONError(w, http.StatusBadGateway, "off_upstream_error", err.Error())
		}
		return
	}

	// Deterministic OFF sanity gate: only suspect payloads justify spending a
	// VLM chat-completion; clean payloads classify deterministically offline.
	sanityIssues := SanityCheckOFFProduct(*prod)
	suspect := len(sanityIssues) > 0

	var tier, rationale string
	var isRescue bool
	vlmUsed := false
	if suspect && h.vlm != nil {
		if t, rat, rescue, llmErr := h.vlm.ClassifyFoodText(
			r.Context(),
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

	isRescue = isRescue || IsLikelyLiquidRescue(prod.Name, "", prod.CarbsG, prod.SugarG, prod.FatG, prod.FiberG)
	// Deterministic starch cap first (rapid is reserved for liquids/pure
	// sugars), then the macro clamp. Explicit user-provided GI in the store
	// stays an override and never passes through here.
	tier, gi, wasClamped := ClampGIForFood(tier, CanonicalGI(tier), prod.Name, prod.CarbsG, prod.SugarG, prod.FiberG, prod.FatG, prod.ProteinG)
	if wasClamped && tier != TierRapid {
		rationale = AppendRationale(rationale, "GI safety clamps applied to scanned classification.")
	}

	preview := ScannedFoodPreview{
		Name:               prod.Name,
		Brand:              prod.Brand,
		Category:           "Uncategorized",
		ServingDesc:        prod.ServingDescription,
		ServingDescription: prod.ServingDescription,
		ServingWeightG:     prod.ServingWeightG,
		CarbsG:             prod.CarbsG,
		SugarG:             prod.SugarG,
		FiberG:             prod.FiberG,
		FatG:               prod.FatG,
		SaturatedFatG:      prod.SaturatedFatG,
		SodiumMg:           prod.SodiumMg,
		ProteinG:           prod.ProteinG,
		Kcal:               prod.Kcal,
		IngredientsText:    prod.IngredientsText,
		Barcode:            prod.Barcode,
		GiTier:             tier,
		GlycemicIndex:      gi,
		GiRationale:        rationale,
		GiClamped:          wasClamped,
		IsLiquidRescue:     isRescue,
		Confidence:         0.9,
		Source:             "openfoodfacts",
		Cached:             cached,
		NovaGroup:          prod.NovaGroup,
		NutriscoreGrade:    prod.NutriscoreGrade,
		AdditivesCount:     prod.AdditivesCount,
		PhysicalForm:       ClassifyPhysicalForm(prod.Name, ""),
		SanityIssues:       sanityIssues,
		VLMFallbackRequired: suspect,
		VLMVerificationUsed: vlmUsed,
	}
	// Official Open Food Facts scores take precedence and are labeled 'off'
	// so downstream saves never replace them with computed fallbacks.
	if prod.NutriscoreGrade != "" {
		preview.NutriscoreSource = NutriScoreSourceOff
	}
	if prod.NovaGroup != nil {
		preview.NovaSource = NovaSourceOff
	}
	writeJSON(w, http.StatusOK, preview)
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

// writeNotFoundPayload emits the structured OFF 404 body. Beyond the legacy
// error/message pair it carries vlm_fallback_required=true and a
// barcode_not_found sanity issue so the UI can prompt a label scan. No VLM
// call happens automatically here: no product image is available.
func writeNotFoundPayload(w http.ResponseWriter, barcode string) {
	writeJSON(w, http.StatusNotFound, map[string]any{
		"error":   "product_not_found",
		"message": fmt.Sprintf("No product found for barcode %s", barcode),
		"vlm_fallback_required": true,
		"sanity_issues": []OFFSanityIssue{{
			Code:   SanityCodeBarcodeNotFound,
			Detail: fmt.Sprintf("No Open Food Facts product exists for barcode %s; scan the label to add it.", barcode),
		}},
	})
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{
		"error":   code,
		"message": message,
	})
}
