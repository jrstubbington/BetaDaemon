package foodlib

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultOFFBaseURL      = "https://world.openfoodfacts.org"
	defaultOFFUserAgent    = "BetaDaemon/1.0 (local-nutrition-lookup)"
	defaultOFFCacheTTL     = 30 * 24 * time.Hour
	defaultOFFTimeout      = 10 * time.Second
	defaultOFFMaxReqPerMin = 12
)

var (
	// ErrInvalidBarcode is returned when an empty or invalid barcode is passed.
	ErrInvalidBarcode = errors.New("invalid barcode")
	// ErrProductNotFound is returned when Open Food Facts reports 404 or product not found.
	ErrProductNotFound = errors.New("product not found")
	// ErrRateLimited is returned when the polite in-process OFF rate limiter rejects a burst.
	ErrRateLimited = errors.New("open food facts rate limit reached; please try again shortly")
)

// OFFConfig configures the read-only Open Food Facts v3 client.
type OFFConfig struct {
	BaseURL      string
	UserAgent    string
	CacheTTL     time.Duration
	Timeout      time.Duration
	MaxReqPerMin int
}

// OFFProduct holds normalized nutrition and metadata extracted from an OFF v3 payload.
type OFFProduct struct {
	Barcode            string   `json:"barcode"`
	Name               string   `json:"name"`
	Brand              string   `json:"brand"`
	ServingDescription string   `json:"serving_description"`
	ServingWeightG     *float64 `json:"serving_weight_g,omitempty"`
	IngredientsText    string   `json:"ingredients_text"`
	CarbsG             float64  `json:"carbs_g"`
	SugarG             float64  `json:"sugar_g"`
	FatG               float64  `json:"fat_g"`
	ProteinG           float64  `json:"protein_g"`
	FiberG             float64  `json:"fiber_g"`
	Kcal               *float64 `json:"kcal,omitempty"`
	NovaGroup          *int     `json:"nova_group,omitempty"`
	NutriscoreGrade    string   `json:"nutriscore_grade,omitempty"`
	SaturatedFatG      *float64 `json:"saturated_fat_g,omitempty"`
	SodiumMg           *float64 `json:"sodium_mg,omitempty"`
	AdditivesCount     *int     `json:"additives_count,omitempty"`
}

// OFFClient queries the Open Food Facts v3 read API with caching and rate limiting.
type OFFClient struct {
	cfg        OFFConfig
	httpClient *http.Client
	store      *Store
	limiter    *slidingRateLimiter
}

// NewOFFClientFromEnv constructs an OFFClient using FOODLIB_OFF_* environment variables.
func NewOFFClientFromEnv(store *Store) *OFFClient {
	baseURL := strings.TrimSpace(os.Getenv("FOODLIB_OFF_BASE_URL"))
	if baseURL == "" {
		baseURL = defaultOFFBaseURL
	}
	ua := strings.TrimSpace(os.Getenv("FOODLIB_OFF_USER_AGENT"))
	if ua == "" {
		ua = defaultOFFUserAgent
	}
	return NewOFFClient(OFFConfig{
		BaseURL:      baseURL,
		UserAgent:    ua,
		CacheTTL:     defaultOFFCacheTTL,
		Timeout:      defaultOFFTimeout,
		MaxReqPerMin: defaultOFFMaxReqPerMin,
	}, store)
}

// NewOFFClient constructs an OFFClient with explicit configuration.
func NewOFFClient(cfg OFFConfig, store *Store) *OFFClient {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		cfg.BaseURL = defaultOFFBaseURL
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	if strings.TrimSpace(cfg.UserAgent) == "" {
		cfg.UserAgent = defaultOFFUserAgent
	}
	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = defaultOFFCacheTTL
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultOFFTimeout
	}
	if cfg.MaxReqPerMin <= 0 {
		cfg.MaxReqPerMin = defaultOFFMaxReqPerMin
	}
	return &OFFClient{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: cfg.Timeout},
		store:      store,
		limiter:    newSlidingRateLimiter(cfg.MaxReqPerMin, time.Minute),
	}
}

// LookupBarcode fetches product metadata for rawBarcode, checking the local 30-day
// SQLite cache before hitting Open Food Facts v3.
func (c *OFFClient) LookupBarcode(ctx context.Context, rawBarcode string) (*OFFProduct, bool, error) {
	barcode := NormalizeBarcode(rawBarcode)
	if barcode == "" {
		return nil, false, ErrInvalidBarcode
	}

	if c.store != nil {
		if cachedJSON, hit, err := c.store.GetOFFCache(barcode, c.cfg.CacheTTL); err == nil && hit {
			if prod, parseErr := parseOFFv3Payload(barcode, []byte(cachedJSON)); parseErr == nil {
				return prod, true, nil
			}
		}
	}

	if err := c.limiter.acquire(ctx, 2*time.Second); err != nil {
		return nil, false, err
	}

	endpoint := fmt.Sprintf("%s/api/v3/product/%s.json", c.cfg.BaseURL, url.PathEscape(barcode))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, false, fmt.Errorf("build OFF request: %w", err)
	}
	req.Header.Set("User-Agent", c.cfg.UserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("query open food facts: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, false, fmt.Errorf("read OFF response: %w", err)
	}

	if resp.StatusCode == http.StatusNotFound {
		return nil, false, ErrProductNotFound
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, false, ErrRateLimited
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false, fmt.Errorf("open food facts returned HTTP %d", resp.StatusCode)
	}

	prod, err := parseOFFv3Payload(barcode, body)
	if err != nil {
		return nil, false, err
	}

	if c.store != nil {
		_ = c.store.PutOFFCache(barcode, string(body), time.Now().UTC())
	}

	return prod, false, nil
}

type offV3Response struct {
	Status  any           `json:"status"`
	Product *offV3Product `json:"product"`
}

type offV3Product struct {
	Code              string         `json:"code"`
	ProductName       string         `json:"product_name"`
	ProductNameEN     string         `json:"product_name_en"`
	GenericName       string         `json:"generic_name"`
	GenericNameEN     string         `json:"generic_name_en"`
	Brands            string         `json:"brands"`
	ServingSize       string         `json:"serving_size"`
	ServingQuantity   flexFloat      `json:"serving_quantity"`
	IngredientsText   string         `json:"ingredients_text"`
	IngredientsTextEN string         `json:"ingredients_text_en"`
	Nutriments        map[string]any `json:"nutriments"`
	NovaGroup         flexFloat      `json:"nova_group"`
	NutriscoreGrade   string         `json:"nutriscore_grade"`
	NutritionGrades   string         `json:"nutrition_grades"`
	AdditivesN        flexFloat      `json:"additives_n"`
}

type offSearchResponse struct {
	Products []offV3Product `json:"products"`
}

// SearchProducts queries Open Food Facts text search and returns normalized products.
func (c *OFFClient) SearchProducts(ctx context.Context, query string, limit int) ([]OFFProduct, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, fmt.Errorf("search query is required")
	}
	if limit <= 0 {
		limit = 6
	} else if limit > 20 {
		limit = 20
	}

	if err := c.limiter.acquire(ctx, 2*time.Second); err != nil {
		return nil, err
	}

	params := url.Values{}
	params.Set("search_terms", q)
	params.Set("search_simple", "1")
	params.Set("action", "process")
	params.Set("json", "1")
	params.Set("page_size", strconv.Itoa(limit))
	params.Set("fields", "code,product_name,product_name_en,generic_name,generic_name_en,brands,serving_size,serving_quantity,nutriments,ingredients_text,ingredients_text_en")

	endpoint := fmt.Sprintf("%s/cgi/search.pl?%s", c.cfg.BaseURL, params.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build OFF search request: %w", err)
	}
	req.Header.Set("User-Agent", c.cfg.UserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("query open food facts search: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read OFF search response: %w", err)
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, ErrRateLimited
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("open food facts search returned HTTP %d", resp.StatusCode)
	}

	var parsed offSearchResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("parse OFF search JSON: %w", err)
	}

	results := make([]OFFProduct, 0, len(parsed.Products))
	for i := range parsed.Products {
		p := &parsed.Products[i]
		name := firstNonEmpty(p.ProductNameEN, p.ProductName, p.GenericNameEN, p.GenericName)
		if name == "" {
			continue
		}
		if !hasNutrimentServing(p.Nutriments) && !hasNutriment100g(p.Nutriments) {
			continue
		}
		prod := parseOFFProduct(NormalizeBarcode(p.Code), p)
		if prod != nil {
			results = append(results, *prod)
		}
	}
	return results, nil
}

type flexFloat struct {
	Value float64
	Valid bool
}

func (f *flexFloat) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var num float64
	if err := json.Unmarshal(data, &num); err == nil {
		if !math.IsNaN(num) && !math.IsInf(num, 0) {
			f.Value = num
			f.Valid = true
		}
		return nil
	}
	var str string
	if err := json.Unmarshal(data, &str); err == nil {
		str = strings.TrimSpace(str)
		if parsed, parseErr := strconv.ParseFloat(str, 64); parseErr == nil {
			if !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
				f.Value = parsed
				f.Valid = true
			}
		}
	}
	return nil
}

var servingGramsPattern = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(?:g|ml)\b`)

func parseOFFv3Payload(barcode string, body []byte) (*OFFProduct, error) {
	var env offV3Response
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("parse OFF JSON: %w", err)
	}

	if env.Product == nil || isOFFFailureStatus(env.Status) {
		return nil, ErrProductNotFound
	}

	return parseOFFProduct(barcode, env.Product), nil
}

func parseOFFProduct(barcode string, p *offV3Product) *OFFProduct {
	name := firstNonEmpty(p.ProductNameEN, p.ProductName, p.GenericNameEN, p.GenericName)
	if name == "" {
		name = fmt.Sprintf("Product %s", barcode)
	}

	brand := strings.TrimSpace(p.Brands)
	ingredients := firstNonEmpty(p.IngredientsTextEN, p.IngredientsText)
	servingDesc := strings.TrimSpace(p.ServingSize)

	var servingWeightG *float64
	if p.ServingQuantity.Valid && p.ServingQuantity.Value > 0 {
		w := round1(p.ServingQuantity.Value)
		servingWeightG = &w
	} else if servingDesc != "" {
		if m := servingGramsPattern.FindStringSubmatch(servingDesc); len(m) == 2 {
			if parsed, err := strconv.ParseFloat(m[1], 64); err == nil && parsed > 0 && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
				w := round1(parsed)
				servingWeightG = &w
			}
		}
	}

	nutr := p.Nutriments
	hasAnyServing := hasNutrimentServing(nutr)
	hasAny100g := hasNutriment100g(nutr)

	effectiveScaleWeight := 0.0
	if servingWeightG != nil && *servingWeightG > 0 {
		effectiveScaleWeight = *servingWeightG
	} else if !hasAnyServing && hasAny100g {
		// Fall back cleanly to a 100g reference serving when OFF omits serving_quantity.
		effectiveScaleWeight = 100.0
		w := 100.0
		servingWeightG = &w
		if servingDesc == "" {
			servingDesc = "100g"
		}
	}

	carbs := extractNutriment(nutr, "carbohydrates", effectiveScaleWeight)
	sugars := extractNutriment(nutr, "sugars", effectiveScaleWeight)
	fat := extractNutriment(nutr, "fat", effectiveScaleWeight)
	protein := extractNutriment(nutr, "proteins", effectiveScaleWeight)
	fiber := extractNutriment(nutr, "fiber", effectiveScaleWeight)

	// Energy (kcal per serving) uses the same serving basis as the macros:
	// prefer explicit kcal fields, then fall back to kJ (1 kcal = 4.184 kJ).
	var kcal *float64
	if energyVal, hasEnergy := extractOptionalNutriment(nutr, "energy-kcal", effectiveScaleWeight); hasEnergy {
		k := round1(sanitizeNonNeg(energyVal))
		if !math.IsNaN(k) && !math.IsInf(k, 0) {
			kcal = &k
		}
	} else if energyKJ, hasKJ := extractOptionalNutriment(nutr, "energy", effectiveScaleWeight); hasKJ {
		k := round1(sanitizeNonNeg(energyKJ / 4.184))
		if !math.IsNaN(k) && !math.IsInf(k, 0) {
			kcal = &k
		}
	}

	var saturatedFatG *float64
	if satVal, hasSat := extractOptionalNutriment(nutr, "saturated-fat", effectiveScaleWeight); hasSat {
		if fat > 0 && satVal > fat {
			satVal = fat
		}
		sf := round1(satVal)
		saturatedFatG = &sf
	}

	// Sodium (mg per serving) is required for Nutri-Score. OFF reports salt in
	// grams, so sodium_mg = salt_g * 400 (salt = sodium * 2.5). The raw
	// "sodium" nutriment is in grams on OFF, so values below 10 (impossibly
	// high for grams of sodium per serving) are scaled to milligrams while
	// larger values are treated as milligrams already.
	var sodiumMg *float64
	if saltVal, hasSalt := extractOptionalNutriment(nutr, "salt", effectiveScaleWeight); hasSalt {
		so := round1(saltVal * 400)
		sodiumMg = &so
	} else if sodVal, hasSod := extractOptionalNutriment(nutr, "sodium", effectiveScaleWeight); hasSod {
		if sodVal < 10 {
			sodVal *= 1000
		}
		so := round1(sodVal)
		sodiumMg = &so
	}

	var novaGroup *int
	if p.NovaGroup.Valid {
		novaGroup = NormalizeNovaGroup(int(math.Round(p.NovaGroup.Value)))
	} else if ngVal, ok := readNutrimentFloat(nutr, "nova-group"); ok {
		novaGroup = NormalizeNovaGroup(int(math.Round(ngVal)))
	}

	nutriscoreGrade := NormalizeNutriscoreGrade(p.NutriscoreGrade)
	if nutriscoreGrade == "" {
		nutriscoreGrade = NormalizeNutriscoreGrade(p.NutritionGrades)
	}

	var additivesCount *int
	if p.AdditivesN.Valid && p.AdditivesN.Value >= 0 {
		ac := int(math.Round(p.AdditivesN.Value))
		additivesCount = &ac
	}

	if sugars > carbs && carbs > 0 {
		sugars = carbs
	}
	if fiber > carbs && carbs > 0 {
		fiber = carbs
	}

	if servingDesc == "" {
		if servingWeightG != nil && *servingWeightG > 0 {
			servingDesc = fmt.Sprintf("%.0fg", *servingWeightG)
		} else {
			servingDesc = "1 serving"
		}
	}

	return &OFFProduct{
		Barcode:            barcode,
		Name:               name,
		Brand:              brand,
		ServingDescription: servingDesc,
		ServingWeightG:     servingWeightG,
		IngredientsText:    ingredients,
		CarbsG:             round1(carbs),
		SugarG:             round1(sugars),
		FatG:               round1(fat),
		ProteinG:           round1(protein),
		FiberG:              round1(fiber),
		Kcal:               kcal,
		NovaGroup:          novaGroup,
		NutriscoreGrade:    nutriscoreGrade,
		SaturatedFatG:      saturatedFatG,
		SodiumMg:           sodiumMg,
		AdditivesCount:     additivesCount,
	}
}

func isOFFFailureStatus(status any) bool {
	switch v := status.(type) {
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "failure")
	case float64:
		return v == 0
	case int:
		return v == 0
	default:
		return false
	}
}

func hasNutrimentServing(nutr map[string]any) bool {
	if len(nutr) == 0 {
		return false
	}
	for _, key := range []string{"carbohydrates_serving", "sugars_serving", "fat_serving", "saturated-fat_serving", "proteins_serving", "fiber_serving"} {
		if _, ok := readNutrimentFloat(nutr, key); ok {
			return true
		}
	}
	return false
}

func hasNutriment100g(nutr map[string]any) bool {
	if len(nutr) == 0 {
		return false
	}
	for _, key := range []string{"carbohydrates_100g", "sugars_100g", "fat_100g", "saturated-fat_100g", "proteins_100g", "fiber_100g"} {
		if _, ok := readNutrimentFloat(nutr, key); ok {
			return true
		}
	}
	return false
}

func extractNutriment(nutr map[string]any, base string, servingWeightG float64) float64 {
	val, _ := extractOptionalNutriment(nutr, base, servingWeightG)
	return val
}

func extractOptionalNutriment(nutr map[string]any, base string, servingWeightG float64) (float64, bool) {
	if len(nutr) == 0 {
		return 0, false
	}
	if val, ok := readNutrimentFloat(nutr, base+"_serving"); ok {
		return sanitizeNonNeg(val), true
	}
	if val100g, ok := readNutrimentFloat(nutr, base+"_100g"); ok && servingWeightG > 0 {
		return sanitizeNonNeg(val100g * (servingWeightG / 100.0)), true
	}
	return 0, false
}

func readNutrimentFloat(nutr map[string]any, key string) (float64, bool) {
	raw, exists := nutr[key]
	if !exists || raw == nil {
		return 0, false
	}
	switch v := raw.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return v, true
	case int:
		return float64(v), true
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

func sanitizeNonNeg(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return v
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// slidingRateLimiter enforces a polite maximum number of requests per window.
type slidingRateLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	stamps []time.Time
}

func newSlidingRateLimiter(limit int, window time.Duration) *slidingRateLimiter {
	return &slidingRateLimiter{
		limit:  limit,
		window: window,
	}
}

func (l *slidingRateLimiter) acquire(ctx context.Context, maxWait time.Duration) error {
	for {
		l.mu.Lock()
		now := time.Now()
		cutoff := now.Add(-l.window)
		kept := l.stamps[:0]
		for _, ts := range l.stamps {
			if ts.After(cutoff) {
				kept = append(kept, ts)
			}
		}
		l.stamps = kept

		if len(l.stamps) < l.limit {
			l.stamps = append(l.stamps, now)
			l.mu.Unlock()
			return nil
		}

		wait := l.stamps[0].Add(l.window).Sub(now)
		l.mu.Unlock()

		if wait <= 0 {
			continue
		}
		if wait > maxWait {
			return ErrRateLimited
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
