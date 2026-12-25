package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // Keep IANA DST rules available in minimal collector images.

	"github.com/joho/godotenv"
)

const glookoBaseURL = "https://my.glooko.com"

// dotenvOnce makes the root .env load idempotent: the first caller (collector
// startup, before any feature flags are read) performs the load; later calls
// (e.g. Authenticate) are harmless no-ops. godotenv never overrides variables
// that are already set in the real environment.
var dotenvOnce sync.Once

// dotenvPath preserves the existing service-relative root .env convention;
// never hardcode machine-specific absolute paths here.
const dotenvPath = "../../.env"

// loadDotenv loads the repository root .env exactly once per process. It is
// called at collector startup so feature flags such as GLOOKO_BASAL_TELEMETRY
// are honored when set only via dotenv (not exported in the environment).
func loadDotenv() {
	dotenvOnce.Do(func() {
		loadDotenvFrom(dotenvPath)
	})
}

// loadDotenvFrom loads a specific dotenv file. Split out so tests can verify
// the load-order contract with synthetic temp files instead of the real .env.
func loadDotenvFrom(path string) {
	_ = godotenv.Load(path)
}

// Cache the location's rules, not a fixed offset: the event date determines CST/CDT.
var glookoPumpLocation, glookoPumpLocationErr = time.LoadLocation("America/Chicago")

type GlookoClient struct {
	Client          *http.Client
	PatientID       string
	APIBase         string
	DashboardOrigin string
}

func NewGlookoClient() *GlookoClient {
	jar, _ := cookiejar.New(nil)
	return &GlookoClient{
		Client: &http.Client{
			Jar:     jar,
			Timeout: 30 * time.Second,
		},
	}
}

func (c *GlookoClient) Authenticate() error {
	// Harmless no-op after the startup load; kept so direct library use
	// (tests, diagnostics) still picks up credentials from the root .env.
	loadDotenv()
	username := os.Getenv("GLOOKO_USERNAME")
	password := os.Getenv("GLOOKO_PASSWORD")

	if username == "" || password == "" {
		return fmt.Errorf("GLOOKO_USERNAME and GLOOKO_PASSWORD not set in .env")
	}

	// Step 1: GET login page
	loginURL := fmt.Sprintf("%s/users/sign_in?id=login_form&locale=en-GB", glookoBaseURL)

	req, _ := http.NewRequest("GET", loginURL, nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:148.0) Gecko/20100101 Firefox/148.0")

	resp, err := c.Client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to reach Glooko login page: %v", err)
	}
	defer resp.Body.Close()

	regionalURL := resp.Request.URL.String()
	body, _ := io.ReadAll(resp.Body)

	// Step 2: Extract CSRF token
	csrfRegex := regexp.MustCompile(`name="csrf-token" content="([^"]+)"`)
	matches := csrfRegex.FindSubmatch(body)
	if len(matches) < 2 {
		return fmt.Errorf("could not extract CSRF token from login page")
	}
	csrfToken := string(matches[1])

	// Step 3: POST login form
	form := url.Values{}
	form.Add("authenticity_token", csrfToken)
	form.Add("user[email]", username)
	form.Add("user[password]", password)
	form.Add("commit", "Log In")

	postReq, _ := http.NewRequest("POST", regionalURL, strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.Header.Set("Referer", regionalURL)
	postReq.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:148.0) Gecko/20100101 Firefox/148.0")

	postResp, err := c.Client.Do(postReq)
	if err != nil {
		return fmt.Errorf("login request failed: %v", err)
	}
	defer postResp.Body.Close()

	dashboardHTML, _ := io.ReadAll(postResp.Body)

	// Step 4: Extract patient ID and API base
	patientRegex := regexp.MustCompile(`window\.patient\s*=\s*"([^"]+)"`)
	pMatches := patientRegex.FindSubmatch(dashboardHTML)
	if len(pMatches) < 2 {
		return fmt.Errorf("could not extract patient ID - credentials may be invalid")
	}
	c.PatientID = string(pMatches[1])

	apiRegex := regexp.MustCompile(`apiUrl:\s*'([^']+)'`)
	apiMatches := apiRegex.FindSubmatch(dashboardHTML)
	if len(apiMatches) >= 2 {
		c.APIBase = string(apiMatches[1])
	} else {
		parsed, _ := url.Parse(postResp.Request.URL.String())
		apiHost := strings.Replace(parsed.Hostname(), "my.glooko", "api.glooko", 1)
		c.APIBase = fmt.Sprintf("%s://%s", parsed.Scheme, apiHost)
	}

	parsed, _ := url.Parse(postResp.Request.URL.String())
	c.DashboardOrigin = fmt.Sprintf("%s://%s", parsed.Scheme, parsed.Hostname())

	return nil
}

func (c *GlookoClient) FetchInsulinData(db *sql.DB) error {
	if c.PatientID == "" {
		return fmt.Errorf("not authenticated with Glooko")
	}

	now := time.Now().UTC()
	yesterday := now.Add(-24 * time.Hour)

	// Build query for the past 24 hours of pump data (defect fix): the query is
	// built with proper query encoding exactly once — patient/start/end/locale
	// flags plus the series[] parameters. The previous opaque-path construction
	// appended an already-encoded query to the path, producing series values
	// like "scheduledBasal?patient=p" and duplicated start/end parameters on
	// the wire.
	query := url.Values{}
	query.Set("patient", c.PatientID)
	query.Set("startDate", yesterday.Format("2006-01-02T15:04:05.000Z"))
	query.Set("endDate", now.Format("2006-01-02T15:04:05.000Z"))
	query.Set("locale", "en-GB")
	query.Set("insulinTooltips", "true")
	query.Set("filterBgReadings", "true")
	query.Set("splitByDay", "false")

	// Request series that Glooko actually has for Omnipod 5 (discovered via probes).
	// NOTE: Auto-correction/auto-bolus data is NOT available through Glooko — Insulet
	// doesn't share it. The phantom basal parameter (p_autobasal) compensates for this.
	for _, s := range []string{
		"cgmHigh", "cgmLow", "cgmNormal",
		"deliveredBolus", // User-triggered boluses (meal, manual correction)
		"scheduledBasal", // Programmed basal schedule from Omnipod 5
	} {
		query.Add("series[]", s)
	}

	reqURL := c.APIBase + "/api/v3/graph/data?" + query.Encode()

	req, _ := http.NewRequest("GET", reqURL, nil)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Origin", c.DashboardOrigin)
	req.Header.Set("Referer", c.DashboardOrigin+"/")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:148.0) Gecko/20100101 Firefox/148.0")

	resp, err := c.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		errorBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("glooko fetch failed with status: %d, body: %s", resp.StatusCode, string(errorBody))
	}

	var data map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return fmt.Errorf("failed to decode glooko data: %v", err)
	}

	seriesMap, ok := data["series"].(map[string]interface{})
	if !ok {
		return fmt.Errorf("no series data found in response")
	}

	// ---- Parse Delivered Boluses (user-triggered) ----
	diag := bolusDiagnostics{}
	if boluses, ok := seriesMap["deliveredBolus"].([]interface{}); ok {
		diag.SeriesPresent = 1
		for _, bRaw := range boluses {
			diag.PointsSeen++
			bMap, ok := bRaw.(map[string]interface{})
			if !ok {
				diag.InvalidUnits++ // non-object graph point: contract failure
				continue
			}

			// Glooko aggregates boluses that occur close together into a single graph point,
			// hiding the individual boluses inside 'tooltipData'. We must unfold them.
			if tooltipData, ok := bMap["tooltipData"].([]interface{}); ok && len(tooltipData) > 0 {
				diag.TooltipChildren += len(tooltipData)
				anyChildParsed := false
				for _, tooltipRaw := range tooltipData {
					res := c.parseAndInsertBolus(db, tooltipRaw, "deliveredBolus", &diag)
					if res.Parsed {
						anyChildParsed = true
					}
				}
				// Fall back to the parent graph point ONLY when no child parsed
				// at all. If any child parsed (even if deduped), the parent is
				// the same aggregate and must not be double-counted.
				if !anyChildParsed {
					c.parseAndInsertBolus(db, bRaw, "deliveredBolus", &diag)
				}
			} else {
				c.parseAndInsertBolus(db, bRaw, "deliveredBolus", &diag)
			}
		}
	}

	// ---- Parse Scheduled Basal (programmed basal schedule from Omnipod 5) ----
	// NOTE: This is the PROGRAMMED rate, not the actual delivered rate.
	// The Omnipod 5 auto-mode adjusts delivery above this, but Insulet doesn't
	// share that data with Glooko. The p_autobasal parameter compensates.
	insertedBasal := 0
	if scheduledBasal, ok := seriesMap["scheduledBasal"].([]interface{}); ok {
		for _, bRaw := range scheduledBasal {
			b, ok := bRaw.(map[string]interface{})
			if !ok {
				continue
			}

			timestampStr, _ := b["timestamp"].(string)
			if timestampStr == "" {
				continue
			}

			parsedTime := c.parseGlookoTimestamp(timestampStr)
			if parsedTime.IsZero() {
				continue
			}

			// Try different field names for the rate value.
			// A rate of exactly 0.0 U/hr is a real pump suspension and must be
			// stored; only negative (corrupt) rates are rejected.
			rate := 0.0
			rateFound := false
			for _, field := range []string{"basalRate", "rate", "value", "y", "scheduledBasalRate"} {
				if v, ok := b[field].(float64); ok && v >= 0 {
					rate = v
					rateFound = true
					break
				}
			}
			if !rateFound || rate < 0 {
				continue
			}

			// Insert into basal_rates table (dedup by timestamp proximity — 2.5 min window)
			var exists int
			err := db.QueryRow(`
				SELECT 1 FROM basal_rates 
				WHERE abs(CAST(strftime('%s', timestamp) AS INTEGER) - ?) <= 150
				LIMIT 1
			`, parsedTime.Unix()).Scan(&exists)

			if err != nil { // No match found — insert
				_, insertErr := db.Exec(
					"INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)",
					parsedTime, rate,
				)
				if insertErr == nil {
					insertedBasal++
				}
			}
		}
	}

	log.Printf("[Glooko] Synced: %d boluses, %d basal rate entries", diag.Inserted, insertedBasal)
	log.Printf("[Glooko] bolus diagnostics: series_present=%d points_seen=%d tooltip_children=%d parsed=%d invalid_timestamp=%d invalid_units=%d duplicates=%d inserted=%d db_errors=%d",
		diag.SeriesPresent, diag.PointsSeen, diag.TooltipChildren, diag.Parsed,
		diag.InvalidTimestamp, diag.InvalidUnits, diag.Duplicates, diag.Inserted, diag.DBErrors)
	return nil
}

// parseGlookoTimestamp handles pump wall-clock timestamps from /api/v3/graph/data.
// This endpoint returns deliveredBolus (including tooltipData) and scheduledBasal
// local times with a misleading 'Z', e.g. 2026-12-03T10:38:20.000Z means 10:38 CST,
// not 10:38 UTC. Interpret those and naive timestamps in America/Chicago using
// the event date's DST rules. Explicit numeric offsets are authoritative instead.
// Do not use this endpoint-specific workaround for genuine UTC timestamps.
func (c *GlookoClient) parseGlookoTimestamp(timestampStr string) time.Time {
	timestampStr = strings.TrimSpace(timestampStr)
	if !strings.HasSuffix(timestampStr, "Z") {
		if parsedTime, err := time.Parse(time.RFC3339Nano, timestampStr); err == nil {
			return parsedTime.UTC()
		}
	}

	if glookoPumpLocationErr != nil {
		// Never silently fall back to a guessed offset for insulin timestamps.
		log.Printf("[Glooko] Cannot parse pump-local timestamp: %v", glookoPumpLocationErr)
		return time.Time{}
	}
	wallTime := strings.TrimSuffix(timestampStr, "Z")
	// Go accepts optional fractional seconds with this layout, including nanos.
	parsedTime, err := time.ParseInLocation("2006-01-02T15:04:05", wallTime, glookoPumpLocation)
	if err != nil {
		log.Printf("[Glooko] Skipping invalid pump timestamp %q: %v", timestampStr, err)
		return time.Time{}
	}
	return parsedTime.UTC()
}

// bolusParseResult distinguishes "parsed but suppressed (deduped)" from
// "failed the payload contract" so the caller can decide whether falling back
// to the parent graph point is safe (never double-count a parsed child).
type bolusParseResult struct {
	Parsed   bool // payload satisfied the bolus contract (timestamp + units)
	Inserted bool // a new insulin_doses row was actually written
}

// bolusDiagnostics aggregates per-poll bolus counters. Counts only — never
// patient IDs, timestamps, units, or raw payloads.
type bolusDiagnostics struct {
	SeriesPresent    int // 1 when the deliveredBolus series was present
	PointsSeen       int // graph points observed in the series
	TooltipChildren  int // tooltipData entries observed
	Parsed           int // entries that satisfied the bolus contract
	InvalidTimestamp int // entries rejected for a missing/invalid timestamp
	InvalidUnits     int // entries rejected for missing/invalid/non-positive units
	Duplicates       int // parsed entries suppressed by dedupe or unique conflict
	Inserted         int // new insulin_doses rows actually written
	DBErrors         int // database read/write failures
}

// parseBolusUnits extracts a positive, finite insulin dose from the
// insulinDelivered field, which Glooko encodes inconsistently: JSON numbers,
// json.Number, integer types, or numeric strings (e.g. "1.25"). NaN, Inf,
// non-numeric, and <= 0 values are rejected.
func parseBolusUnits(raw interface{}) (float64, bool) {
	var units float64
	switch v := raw.(type) {
	case float64:
		units = v
	case json.Number:
		parsed, err := v.Float64()
		if err != nil {
			return 0, false
		}
		units = parsed
	case int:
		units = float64(v)
	case int64:
		units = float64(v)
	case int32:
		units = float64(v)
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0, false
		}
		units = parsed
	default:
		return 0, false
	}
	if math.IsNaN(units) || math.IsInf(units, 0) || units <= 0 {
		return 0, false
	}
	return units, true
}

// markGlookoBolusObserved records — without any PII — that Glooko observed at
// least one delivered bolus that the ±300s/±0.2U dedupe suppressed. It reuses
// the existing sync_stream_state table (always created by the Track A schema
// migration) with a constant, patient-independent key so the core/UI layer can
// surface "bolus seen recently" from last_success_utc_ns. Idempotent: repeated
// calls only advance last_success_utc_ns.
func markGlookoBolusObserved(db *sql.DB, now time.Time) error {
	if db == nil {
		return fmt.Errorf("bolus observed marker: nil db")
	}
	_, err := db.Exec(`
		INSERT INTO sync_stream_state
			(source, subject_key, device_key, stream, mode,
			 range_floor_utc_ns, committed_until_utc_ns, last_success_utc_ns,
			 last_error_code, last_error_message, version)
		VALUES ('glooko', 'legacy-poll', 'legacy-poll', 'deliveredBolus', 'live', 0, 0, ?, '', '', 0)
		ON CONFLICT (source, subject_key, device_key, stream, mode) DO UPDATE SET
			last_success_utc_ns = excluded.last_success_utc_ns,
			last_error_code = '',
			last_error_message = '',
			version = sync_stream_state.version + 1
	`, now.UTC().UnixNano())
	return err
}

// parseAndInsertBolus parses a single bolus entry from Glooko and inserts it
// into the DB. The returned result distinguishes a deduped-but-valid entry
// (Parsed=true, Inserted=false) from a contract failure (Parsed=false), and
// diag (when non-nil) accumulates PII-free counters for the poll summary.
func (c *GlookoClient) parseAndInsertBolus(db *sql.DB, bRaw interface{}, defaultType string, diag *bolusDiagnostics) bolusParseResult {
	b, ok := bRaw.(map[string]interface{})
	if !ok {
		if diag != nil {
			diag.InvalidUnits++
		}
		return bolusParseResult{}
	}

	timestampStr, _ := b["timestamp"].(string)
	if timestampStr == "" {
		if diag != nil {
			diag.InvalidTimestamp++
		}
		return bolusParseResult{}
	}

	parsedTime := c.parseGlookoTimestamp(timestampStr)
	if parsedTime.IsZero() {
		if diag != nil {
			diag.InvalidTimestamp++
		}
		return bolusParseResult{}
	}

	units, ok := parseBolusUnits(b["insulinDelivered"])
	if !ok {
		if diag != nil {
			diag.InvalidUnits++
		}
		return bolusParseResult{}
	}
	if diag != nil {
		diag.Parsed++
	}

	bolusType := defaultType
	if isManual, ok := b["isManual"].(bool); ok && isManual {
		bolusType = "manual"
	}

	// Deduplication check:
	//   1) Any non-MDI dose within 5 minutes (300s) and 0.2U; OR
	//   2) A clock-skewed non-Glooko app dose within 15 minutes (900s) and 0.05U.
	// MDI pen injections (delivery_mode = 'mdi', written by core) are not pump
	// deliveries and must never suppress a Glooko pump bolus. Legacy rows have
	// delivery_mode = '' and keep deduping exactly as before. The UNIQUE
	// (timestamp, type) constraint is intentionally untouched.
	var exists int
	dedupeSQL := `
		SELECT 1 FROM insulin_doses
		WHERE COALESCE(delivery_mode, '') != 'mdi'
		AND (
			(abs(CAST(strftime('%s', timestamp) AS INTEGER) - ?) <= 300 AND abs(units - ?) <= 0.2)
			OR (
				abs(CAST(strftime('%s', timestamp) AS INTEGER) - ?) <= 900
				AND abs(units - ?) <= 0.05
				AND LOWER(COALESCE(type, '')) NOT IN ('manual', 'deliveredbolus', 'basal', 'extended')
			)
		)
		LIMIT 1
	`
	err := db.QueryRow(dedupeSQL, parsedTime.Unix(), units, parsedTime.Unix(), units).Scan(&exists)
	if err != nil && !errors.Is(err, sql.ErrNoRows) && strings.Contains(err.Error(), "no such column") {
		// Database predates the additive delivery_mode column.
		err = db.QueryRow(`
			SELECT 1 FROM insulin_doses
			WHERE (abs(CAST(strftime('%s', timestamp) AS INTEGER) - ?) <= 300 AND abs(units - ?) <= 0.2)
			OR (
				abs(CAST(strftime('%s', timestamp) AS INTEGER) - ?) <= 900
				AND abs(units - ?) <= 0.05
				AND LOWER(COALESCE(type, '')) NOT IN ('manual', 'deliveredbolus', 'basal', 'extended')
			)
			LIMIT 1
		`, parsedTime.Unix(), units, parsedTime.Unix(), units).Scan(&exists)
	}

	if err == nil {
		// Found a matching dose — skip, but record that Glooko observed a
		// delivered bolus (idempotent marker, no PII).
		if diag != nil {
			diag.Duplicates++
		}
		if markerErr := markGlookoBolusObserved(db, time.Now().UTC()); markerErr != nil && diag != nil {
			diag.DBErrors++
		}
		return bolusParseResult{Parsed: true}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		if diag != nil {
			diag.DBErrors++
		}
		return bolusParseResult{Parsed: true}
	}

	if (bolusType == "manual" || bolusType == "deliveredBolus") && matchesActiveExtendedBolus(db, parsedTime, units) {
		if diag != nil {
			diag.Duplicates++
		}
		if markerErr := markGlookoBolusObserved(db, time.Now().UTC()); markerErr != nil && diag != nil {
			diag.DBErrors++
		}
		return bolusParseResult{Parsed: true}
	}

	result, err := db.Exec(
		"INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?) ON CONFLICT DO NOTHING",
		parsedTime, units, bolusType,
	)
	if err != nil {
		if diag != nil {
			diag.DBErrors++
		}
		return bolusParseResult{Parsed: true}
	}
	affected, err := result.RowsAffected()
	if err != nil {
		if diag != nil {
			diag.DBErrors++
		}
		return bolusParseResult{Parsed: true}
	}
	if affected == 0 {
		// Unique conflict: a concurrent writer already stored this dose.
		if diag != nil {
			diag.Duplicates++
		}
		if markerErr := markGlookoBolusObserved(db, time.Now().UTC()); markerErr != nil && diag != nil {
			diag.DBErrors++
		}
		return bolusParseResult{Parsed: true}
	}
	if diag != nil {
		diag.Inserted++
	}
	return bolusParseResult{Parsed: true, Inserted: true}
}

// matchesActiveExtendedBolus reports whether an incoming Glooko manual/delivered
// bolus (duration_min = 0) falls inside an active non-MDI extended bolus window
// [ext.ts - 2m, ext.ts + duration_min + 10m] and fits within the extended wave's
// remaining unduplicated unit budget (units <= ext.units + 0.15 and
// existingMatchedSum + units <= ext.units + 0.20).
func matchesActiveExtendedBolus(db *sql.DB, parsedTime time.Time, units float64) bool {
	if db == nil || units <= 0 {
		return false
	}
	tUnix := parsedTime.Unix()
	extRows, err := db.Query(`
		SELECT CAST(strftime('%s', timestamp) AS INTEGER), units, COALESCE(duration_min, 0)
		FROM insulin_doses
		WHERE COALESCE(duration_min, 0) > 0
			AND COALESCE(delivery_mode, '') != 'mdi'
			AND LOWER(COALESCE(type, '')) != 'basal'
			AND CAST(strftime('%s', timestamp) AS INTEGER) <= ?
			AND CAST(strftime('%s', timestamp) AS INTEGER) + COALESCE(duration_min, 0) * 60 + 600 >= ?
	`, tUnix+120, tUnix)
	if err != nil {
		if strings.Contains(err.Error(), "no such column") {
			// Legacy schema without duration_min/delivery_mode cannot have extended waves.
			return false
		}
		return false
	}
	defer extRows.Close()

	type extWin struct {
		startUnix int64
		units     float64
		durMin    int64
	}
	var matches []extWin
	for extRows.Next() {
		var w extWin
		if scanErr := extRows.Scan(&w.startUnix, &w.units, &w.durMin); scanErr != nil {
			continue
		}
		if w.durMin <= 0 || w.units <= 0 {
			continue
		}
		if tUnix >= w.startUnix-120 && tUnix <= w.startUnix+w.durMin*60+600 && units <= w.units+0.15 {
			matches = append(matches, w)
		}
	}
	for _, w := range matches {
		var existingSum float64
		_ = db.QueryRow(`
			SELECT COALESCE(SUM(units), 0)
			FROM insulin_doses
			WHERE COALESCE(duration_min, 0) = 0
				AND COALESCE(delivery_mode, '') != 'mdi'
				AND LOWER(COALESCE(type, '')) IN ('manual', 'deliveredbolus')
				AND units <= ?
				AND CAST(strftime('%s', timestamp) AS INTEGER) >= ?
				AND CAST(strftime('%s', timestamp) AS INTEGER) <= ?
		`, w.units+0.15, w.startUnix-120, w.startUnix+w.durMin*60+600).Scan(&existingSum)
		if existingSum+units <= w.units+0.20 {
			return true
		}
	}
	return false
}
