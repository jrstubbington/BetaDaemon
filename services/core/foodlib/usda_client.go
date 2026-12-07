package foodlib

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	defaultUSDABaseURL      = "https://api.nal.usda.gov/fdc/v1"
	defaultUSDAAPIKey       = "DEMO_KEY"
	defaultUSDACacheTTL     = 30 * 24 * time.Hour
	defaultUSDATimeout      = 10 * time.Second
	defaultUSDAMaxReqPerMin = 10
	defaultUSDASearchLimit  = 15
	maxUSDASearchLimit      = 25
)

var (
	// ErrUSDADisabled is returned when the USDA FoodData Central client is explicitly disabled.
	ErrUSDADisabled = errors.New("usda fooddata central client is disabled")
	// ErrUSDARateLimited is returned when USDA FDC or the local rate limiter rejects a request.
	ErrUSDARateLimited = errors.New("usda fooddata central rate limit reached; please try again shortly")
	// ErrUSDAAuthFailed is returned when USDA FDC rejects the configured API key.
	ErrUSDAAuthFailed = errors.New("usda fooddata central authentication failed; check FOODLIB_USDA_API_KEY")
)

// USDAConfig configures the USDA FoodData Central client.
type USDAConfig struct {
	BaseURL      string
	APIKey       string
	Disabled     bool
	CacheTTL     time.Duration
	Timeout      time.Duration
	MaxReqPerMin int
}

// USDAStatus summarizes the runtime configuration state of the USDA FDC client.
type USDAStatus struct {
	Enabled      bool   `json:"enabled"`
	Status       string `json:"status"`
	UsingDemoKey bool   `json:"using_demo_key"`
}

// USDAFoodRecord holds a normalized USDA FoodData Central search result.
type USDAFoodRecord struct {
	FdcID    int        `json:"fdc_id"`
	DataType string     `json:"data_type"`
	Category string     `json:"category"`
	Product  OFFProduct `json:"product"`
}

// USDAClient queries the USDA FoodData Central REST API with caching and rate limiting.
type USDAClient struct {
	cfg        USDAConfig
	httpClient *http.Client
	store      *Store
	limiter    *slidingRateLimiter
}

// NewUSDAClientFromEnv constructs a USDAClient using FOODLIB_USDA_* environment variables.
// When FOODLIB_USDA_API_KEY is unset/empty, it defaults gracefully to DEMO_KEY.
// Setting FOODLIB_USDA_API_KEY to "disabled", "none", "off", or "false" disables the client cleanly.
func NewUSDAClientFromEnv(store *Store) *USDAClient {
	baseURL := strings.TrimSpace(os.Getenv("FOODLIB_USDA_BASE_URL"))
	if baseURL == "" {
		baseURL = defaultUSDABaseURL
	}
	apiKey := strings.TrimSpace(os.Getenv("FOODLIB_USDA_API_KEY"))

	timeout := defaultUSDATimeout
	if rawTimeout := strings.TrimSpace(os.Getenv("FOODLIB_USDA_TIMEOUT_SEC")); rawTimeout != "" {
		if parsed, err := strconv.Atoi(rawTimeout); err == nil && parsed > 0 {
			timeout = time.Duration(parsed) * time.Second
		}
	}

	return NewUSDAClient(USDAConfig{
		BaseURL:      baseURL,
		APIKey:       apiKey,
		CacheTTL:     defaultUSDACacheTTL,
		Timeout:      timeout,
		MaxReqPerMin: defaultUSDAMaxReqPerMin,
	}, store)
}

// NewUSDAClient constructs a USDAClient with explicit configuration.
func NewUSDAClient(cfg USDAConfig, store *Store) *USDAClient {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		cfg.BaseURL = defaultUSDABaseURL
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")

	key := strings.TrimSpace(cfg.APIKey)
	switch strings.ToLower(key) {
	case "disabled", "none", "off", "false":
		cfg.Disabled = true
		cfg.APIKey = ""
	case "":
		if !cfg.Disabled {
			cfg.APIKey = defaultUSDAAPIKey
		}
	default:
		cfg.APIKey = key
	}

	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = defaultUSDACacheTTL
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultUSDATimeout
	}
	if cfg.MaxReqPerMin <= 0 {
		cfg.MaxReqPerMin = defaultUSDAMaxReqPerMin
	}

	return &USDAClient{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: cfg.Timeout},
		store:      store,
		limiter:    newSlidingRateLimiter(cfg.MaxReqPerMin, time.Minute),
	}
}

// Enabled reports whether the USDA FDC client is active.
func (c *USDAClient) Enabled() bool {
	return c != nil && !c.cfg.Disabled && strings.TrimSpace(c.cfg.APIKey) != ""
}

// Status returns the client's configuration state for health endpoints and UI hints.
func (c *USDAClient) Status() USDAStatus {
	if !c.Enabled() {
		return USDAStatus{
			Enabled:      false,
			Status:       "disabled",
			UsingDemoKey: false,
		}
	}
	if strings.EqualFold(c.cfg.APIKey, defaultUSDAAPIKey) {
		return USDAStatus{
			Enabled:      true,
			Status:       "demo_key",
			UsingDemoKey: true,
		}
	}
	return USDAStatus{
		Enabled:      true,
		Status:       "configured",
		UsingDemoKey: false,
	}
}

// LookupBarcode searches USDA FoodData Central Branded foods for an exact gtinUpc
// match, checking the 30-day SQLite cache before hitting the upstream API.
func (c *USDAClient) LookupBarcode(ctx context.Context, rawBarcode string) (*USDAFoodRecord, bool, error) {
	if !c.Enabled() {
		return nil, false, ErrUSDADisabled
	}
	barcode := NormalizeBarcode(rawBarcode)
	if barcode == "" {
		return nil, false, ErrInvalidBarcode
	}

	if c.store != nil {
		if cachedJSON, hit, err := c.store.GetUSDACache(barcode, c.cfg.CacheTTL); err == nil && hit {
			var cachedFood usdaSearchFood
			if parseErr := json.Unmarshal([]byte(cachedJSON), &cachedFood); parseErr == nil && cachedFood.FdcID > 0 {
				rec := normalizeUSDAFood(cachedFood, barcode)
				return &rec, true, nil
			}
		}
	}

	resp, err := c.searchRaw(ctx, barcode, []string{"Branded"}, 10)
	if err != nil {
		return nil, false, err
	}

	matchedFood, ok := selectBarcodeMatch(resp.Foods, barcode)
	if !ok && len(barcode) == 13 && strings.HasPrefix(barcode, "0") {
		// UPC-A codes are often stored as 12 digits in USDA FDC while scanners emit 13-digit EAN-13 with a leading 0.
		if retryResp, retryErr := c.searchRaw(ctx, barcode[1:], []string{"Branded"}, 10); retryErr == nil {
			matchedFood, ok = selectBarcodeMatch(retryResp.Foods, barcode)
		}
	}
	if !ok {
		return nil, false, ErrProductNotFound
	}

	if c.store != nil {
		if rawFood, marshalErr := json.Marshal(matchedFood); marshalErr == nil {
			_ = c.store.PutUSDACache(barcode, string(rawFood), time.Now().UTC())
		}
	}

	rec := normalizeUSDAFood(matchedFood, barcode)
	return &rec, false, nil
}

// SearchFoods queries USDA FoodData Central across the requested dataTypes
// (defaulting to Foundation, SR Legacy, and Branded) and normalizes each hit.
func (c *USDAClient) SearchFoods(ctx context.Context, query string, dataTypes []string, limit int) ([]USDAFoodRecord, int, error) {
	if !c.Enabled() {
		return nil, 0, ErrUSDADisabled
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, 0, fmt.Errorf("search query is required")
	}

	if len(dataTypes) == 0 {
		dataTypes = []string{"Foundation", "SR Legacy", "Branded"}
	}
	if limit <= 0 {
		limit = defaultUSDASearchLimit
	} else if limit > maxUSDASearchLimit {
		limit = maxUSDASearchLimit
	}

	resp, err := c.searchRaw(ctx, q, dataTypes, limit)
	if err != nil {
		return nil, 0, err
	}

	records := make([]USDAFoodRecord, 0, len(resp.Foods))
	for _, f := range resp.Foods {
		records = append(records, normalizeUSDAFood(f, ""))
	}
	return records, resp.TotalHits, nil
}

type usdaSearchRequest struct {
	Query    string   `json:"query"`
	DataType []string `json:"dataType,omitempty"`
	PageSize int      `json:"pageSize"`
}

type usdaSearchResponse struct {
	TotalHits int              `json:"totalHits"`
	Foods     []usdaSearchFood `json:"foods"`
}

type usdaSearchFood struct {
	FdcID                    int                `json:"fdcId"`
	Description              string             `json:"description"`
	DataType                 string             `json:"dataType"`
	GtinUpc                  string             `json:"gtinUpc"`
	BrandOwner               string             `json:"brandOwner"`
	BrandName                string             `json:"brandName"`
	SubbrandName             string             `json:"subbrandName"`
	Ingredients              string             `json:"ingredients"`
	FoodCategory             string             `json:"foodCategory"`
	ServingSize              flexFloat          `json:"servingSize"`
	ServingSizeUnit          string             `json:"servingSizeUnit"`
	HouseholdServingFullText string             `json:"householdServingFullText"`
	FoodMeasures             []usdaFoodMeasure  `json:"foodMeasures"`
	FoodNutrients            []usdaFoodNutrient `json:"foodNutrients"`
}

type usdaFoodMeasure struct {
	DisseminationText string    `json:"disseminationText"`
	Modifier          string    `json:"modifier"`
	MeasureUnitName   string    `json:"measureUnitName"`
	GramWeight        flexFloat `json:"gramWeight"`
	Rank              int       `json:"rank"`
}

type usdaFoodNutrient struct {
	NutrientID     int       `json:"nutrientId"`
	NutrientNumber string    `json:"nutrientNumber"`
	NutrientName   string    `json:"nutrientName"`
	UnitName       string    `json:"unitName"`
	Value          flexFloat `json:"value"`
	Amount         flexFloat `json:"amount"`
}

func (c *USDAClient) searchRaw(ctx context.Context, query string, dataTypes []string, pageSize int) (*usdaSearchResponse, error) {
	if err := c.limiter.acquire(ctx, 2*time.Second); err != nil {
		if errors.Is(err, ErrRateLimited) {
			return nil, ErrUSDARateLimited
		}
		return nil, err
	}

	reqBody, err := json.Marshal(usdaSearchRequest{
		Query:    query,
		DataType: dataTypes,
		PageSize: pageSize,
	})
	if err != nil {
		return nil, fmt.Errorf("encode USDA search request: %w", err)
	}

	endpoint := c.cfg.BaseURL + "/foods/search"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return nil, fmt.Errorf("build USDA request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", defaultOFFUserAgent)
	req.Header.Set("X-Api-Key", c.cfg.APIKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("query usda fooddata central: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read USDA response: %w", err)
	}

	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		return nil, ErrUSDARateLimited
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, ErrUSDAAuthFailed
	case http.StatusNotFound:
		return nil, ErrProductNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("usda fooddata central returned HTTP %d", resp.StatusCode)
	}

	var parsed usdaSearchResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("parse USDA JSON: %w", err)
	}
	return &parsed, nil
}

func selectBarcodeMatch(foods []usdaSearchFood, barcode string) (usdaSearchFood, bool) {
	var firstMatch *usdaSearchFood
	for i := range foods {
		f := foods[i]
		if !barcodesMatch(f.GtinUpc, barcode) {
			continue
		}
		if firstMatch == nil {
			copyFood := f
			firstMatch = &copyFood
		}
		rec := normalizeUSDAFood(f, barcode)
		if len(SanityCheckOFFProduct(rec.Product)) == 0 {
			return f, true
		}
	}
	if firstMatch != nil {
		return *firstMatch, true
	}
	return usdaSearchFood{}, false
}

func barcodesMatch(a, b string) bool {
	na := NormalizeBarcode(a)
	nb := NormalizeBarcode(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	if isAllDigits(na) && isAllDigits(nb) {
		sa := strings.TrimLeft(na, "0")
		sb := strings.TrimLeft(nb, "0")
		return sa != "" && sa == sb
	}
	return false
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func normalizeUSDAFood(f usdaSearchFood, requestedBarcode string) USDAFoodRecord {
	name := strings.TrimSpace(f.Description)
	if name == "" {
		if f.FdcID > 0 {
			name = fmt.Sprintf("USDA Food %d", f.FdcID)
		} else {
			name = "USDA Food Item"
		}
	}

	brand := firstNonEmpty(f.BrandName, f.BrandOwner, f.SubbrandName)
	ingredients := strings.TrimSpace(f.Ingredients)
	category := firstNonEmpty(f.FoodCategory, "Uncategorized")
	barcode := firstNonEmpty(NormalizeBarcode(f.GtinUpc), requestedBarcode)

	servingWeightG, servingDesc := resolveUSDAServing(f)
	scale := 1.0
	if servingWeightG != nil && *servingWeightG > 0 {
		scale = *servingWeightG / 100.0
	}

	carbs := round1(extractUSDANutrient(f.FoodNutrients, usdaNutrientMatch{numbers: []string{"205"}, ids: []int{1005}}) * scale)
	sugarsVal, hasSugars := extractOptionalUSDANutrient(f.FoodNutrients, usdaNutrientMatch{numbers: []string{"269"}, ids: []int{2000}})
	if !hasSugars {
		sugarsVal, _ = extractOptionalUSDANutrient(f.FoodNutrients, usdaNutrientMatch{numbers: []string{"269.3"}, ids: []int{1063}})
	}
	sugars := round1(sugarsVal * scale)
	fiber := round1(extractUSDANutrient(f.FoodNutrients, usdaNutrientMatch{numbers: []string{"291"}, ids: []int{1079}}) * scale)
	fat := round1(extractUSDANutrient(f.FoodNutrients, usdaNutrientMatch{numbers: []string{"204"}, ids: []int{1004}}) * scale)
	protein := round1(extractUSDANutrient(f.FoodNutrients, usdaNutrientMatch{numbers: []string{"203"}, ids: []int{1003}}) * scale)

	// Preserve raw scaled saturated fat, sugars, and fiber without silent clamping so
	// SanityCheckOFFProduct can catch and reject inconsistent USDA payloads.
	var saturatedFatG *float64
	if satVal, hasSat := extractOptionalUSDANutrient(f.FoodNutrients, usdaNutrientMatch{numbers: []string{"606"}, ids: []int{1258}}); hasSat {
		sf := round1(satVal * scale)
		saturatedFatG = &sf
	}

	var sodiumMg *float64
	if sodVal, sodUnit, hasSod := extractUSDANutrientWithUnit(f.FoodNutrients, usdaNutrientMatch{numbers: []string{"307"}, ids: []int{1093}}); hasSod {
		if strings.EqualFold(sodUnit, "g") {
			sodVal *= 1000.0
		}
		so := round1(sodVal * scale)
		sodiumMg = &so
	}

	kcal := extractUSDAEnergyKcal(f.FoodNutrients, scale)

	return USDAFoodRecord{
		FdcID:    f.FdcID,
		DataType: strings.TrimSpace(f.DataType),
		Category: category,
		Product: OFFProduct{
			Barcode:            barcode,
			Name:               name,
			Brand:              brand,
			ServingDescription: servingDesc,
			ServingWeightG:     servingWeightG,
			IngredientsText:    ingredients,
			CarbsG:             carbs,
			SugarG:             sugars,
			FatG:               fat,
			ProteinG:           protein,
			FiberG:             fiber,
			Kcal:               kcal,
			SaturatedFatG:      saturatedFatG,
			SodiumMg:           sodiumMg,
		},
	}
}

var genericMetricMeasureRe = regexp.MustCompile(`(?i)^\s*(?:1|100)(?:\.0+)?\s*(?:g|grm|gram|grams|ml|mlt|milliliter|milliliters)\s*$`)

func isGenericMetricMeasure(text string) bool {
	return genericMetricMeasureRe.MatchString(strings.TrimSpace(text))
}

func isUnusableMeasureText(text string) bool {
	t := strings.TrimSpace(text)
	return t == "" || strings.EqualFold(t, "Quantity not specified") || strings.EqualFold(t, "Undetermined")
}

func measureLabel(m usdaFoodMeasure) string {
	if !isUnusableMeasureText(m.DisseminationText) {
		return strings.TrimSpace(m.DisseminationText)
	}
	if !isUnusableMeasureText(m.Modifier) {
		return strings.TrimSpace(m.Modifier)
	}
	return ""
}

func selectHouseholdMeasure(measures []usdaFoodMeasure) (*usdaFoodMeasure, string) {
	var bestMeasure *usdaFoodMeasure
	var bestLabel string
	for i := range measures {
		m := &measures[i]
		if !m.GramWeight.Valid || m.GramWeight.Value <= 0 {
			continue
		}
		label := measureLabel(*m)
		if label == "" || isGenericMetricMeasure(label) {
			continue
		}
		if bestMeasure == nil {
			bestMeasure = m
			bestLabel = label
			continue
		}
		if m.Rank > 0 && (bestMeasure.Rank <= 0 || m.Rank < bestMeasure.Rank) {
			bestMeasure = m
			bestLabel = label
		}
	}
	return bestMeasure, bestLabel
}

func resolveUSDABrandedServing(f usdaSearchFood) (*float64, string, bool) {
	hh := strings.TrimSpace(f.HouseholdServingFullText)
	if !f.ServingSize.Valid || f.ServingSize.Value <= 0 {
		return nil, "", false
	}
	unit := strings.ToLower(strings.TrimSpace(f.ServingSizeUnit))
	weight := f.ServingSize.Value
	suffix := ""
	switch unit {
	case "", "g", "grm", "gram", "grams":
		suffix = "g"
	case "ml", "mlt", "milliliter", "milliliters":
		suffix = "ml"
	case "oz", "oza", "ounce", "ounces":
		weight *= 28.3495
		suffix = "g"
	case "fl oz", "fl_oz", "floz":
		weight *= 29.5735
		suffix = "ml"
	}
	if suffix != "" && !math.IsNaN(weight) && !math.IsInf(weight, 0) && weight > 0 {
		w := round1(weight)
		desc := formatServingWithHousehold(hh, w, suffix)
		return &w, desc, true
	}
	return nil, "", false
}

func resolveUSDAServing(f usdaSearchFood) (*float64, string) {
	hh := strings.TrimSpace(f.HouseholdServingFullText)
	isBranded := strings.EqualFold(strings.TrimSpace(f.DataType), "Branded")

	if isBranded {
		if w, desc, ok := resolveUSDABrandedServing(f); ok {
			return w, desc
		}
		if bestMeasure, label := selectHouseholdMeasure(f.FoodMeasures); bestMeasure != nil {
			w := round1(bestMeasure.GramWeight.Value)
			return &w, formatServingWithHousehold(label, w, "g")
		}
	} else {
		// SR Legacy / Foundation foods: prefer a real household foodMeasures entry
		// over generic "100 g" / servingSize defaults.
		if bestMeasure, label := selectHouseholdMeasure(f.FoodMeasures); bestMeasure != nil {
			w := round1(bestMeasure.GramWeight.Value)
			return &w, formatServingWithHousehold(label, w, "g")
		}
		if w, desc, ok := resolveUSDABrandedServing(f); ok {
			return w, desc
		}
	}

	// Foundation / SR Legacy records without an explicit household portion report per 100g.
	w := 100.0
	if hh != "" {
		return &w, formatServingWithHousehold(hh, w, "g")
	}
	return &w, "100g"
}

func formatServingWithHousehold(household string, weight float64, unitSuffix string) string {
	if household == "" {
		return fmt.Sprintf("%.0f%s", weight, unitSuffix)
	}
	if servingGramsPattern.MatchString(household) {
		return household
	}
	return fmt.Sprintf("%s (%.0f%s)", household, weight, unitSuffix)
}

type usdaNutrientMatch struct {
	numbers []string
	ids     []int
}

func (m usdaNutrientMatch) matches(n usdaFoodNutrient) bool {
	num := strings.TrimSpace(n.NutrientNumber)
	for _, wantNum := range m.numbers {
		if num != "" && num == wantNum {
			return true
		}
	}
	for _, wantID := range m.ids {
		if n.NutrientID != 0 && n.NutrientID == wantID {
			return true
		}
	}
	return false
}

func extractUSDANutrient(nutrients []usdaFoodNutrient, m usdaNutrientMatch) float64 {
	v, _ := extractOptionalUSDANutrient(nutrients, m)
	return v
}

func extractOptionalUSDANutrient(nutrients []usdaFoodNutrient, m usdaNutrientMatch) (float64, bool) {
	v, _, ok := extractUSDANutrientWithUnit(nutrients, m)
	return v, ok
}

func extractUSDANutrientWithUnit(nutrients []usdaFoodNutrient, m usdaNutrientMatch) (float64, string, bool) {
	for _, n := range nutrients {
		if !m.matches(n) {
			continue
		}
		if val, ok := readUSDAFoodNutrientValue(n); ok {
			return sanitizeNonNeg(val), strings.TrimSpace(n.UnitName), true
		}
	}
	return 0, "", false
}

func extractUSDAEnergyKcal(nutrients []usdaFoodNutrient, scale float64) *float64 {
	// 1. Prefer standard Energy (kcal): 208 / 1008.
	for _, n := range nutrients {
		num := strings.TrimSpace(n.NutrientNumber)
		unit := strings.ToLower(strings.TrimSpace(n.UnitName))
		if (num == "208" || n.NutrientID == 1008) && (unit == "" || unit == "kcal") {
			if val, ok := readUSDAFoodNutrientValue(n); ok {
				k := round1(sanitizeNonNeg(val * scale))
				return &k
			}
		}
	}
	// 2. Foundation foods frequently report Atwater General (957/2047) or Specific (958/2048) kcal.
	for _, n := range nutrients {
		num := strings.TrimSpace(n.NutrientNumber)
		unit := strings.ToLower(strings.TrimSpace(n.UnitName))
		if (num == "957" || n.NutrientID == 2047 || num == "958" || n.NutrientID == 2048) && (unit == "" || unit == "kcal") {
			if val, ok := readUSDAFoodNutrientValue(n); ok {
				k := round1(sanitizeNonNeg(val * scale))
				return &k
			}
		}
	}
	// 3. Fallback to Energy in kJ (208/1008 with kJ unit, or 268/1062).
	for _, n := range nutrients {
		num := strings.TrimSpace(n.NutrientNumber)
		unit := strings.ToLower(strings.TrimSpace(n.UnitName))
		if ((num == "208" || n.NutrientID == 1008) && unit == "kj") || num == "268" || n.NutrientID == 1062 {
			if val, ok := readUSDAFoodNutrientValue(n); ok {
				k := round1(sanitizeNonNeg((val * scale) / 4.184))
				return &k
			}
		}
	}
	return nil
}

func readUSDAFoodNutrientValue(n usdaFoodNutrient) (float64, bool) {
	if n.Value.Valid && !math.IsNaN(n.Value.Value) && !math.IsInf(n.Value.Value, 0) {
		return n.Value.Value, true
	}
	if n.Amount.Valid && !math.IsNaN(n.Amount.Value) && !math.IsInf(n.Amount.Value, 0) {
		return n.Amount.Value, true
	}
	return 0, false
}
