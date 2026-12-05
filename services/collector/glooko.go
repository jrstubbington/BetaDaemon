package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata" // Keep IANA DST rules available in minimal collector images.

	"github.com/joho/godotenv"
)

const glookoBaseURL = "https://my.glooko.com"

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
	_ = godotenv.Load("../../.env")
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
	insertedBoluses := 0
	if boluses, ok := seriesMap["deliveredBolus"].([]interface{}); ok {
		for _, bRaw := range boluses {
			bMap, ok := bRaw.(map[string]interface{})
			if !ok {
				continue
			}

			// Glooko aggregates boluses that occur close together into a single graph point,
			// hiding the individual boluses inside 'tooltipData'. We must unfold them.
			if tooltipData, ok := bMap["tooltipData"].([]interface{}); ok && len(tooltipData) > 0 {
				for _, tooltipRaw := range tooltipData {
					if c.parseAndInsertBolus(db, tooltipRaw, "deliveredBolus") {
						insertedBoluses++
					}
				}
			} else {
				if c.parseAndInsertBolus(db, bRaw, "deliveredBolus") {
					insertedBoluses++
				}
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

	log.Printf("[Glooko] Synced: %d boluses, %d basal rate entries", insertedBoluses, insertedBasal)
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

// parseAndInsertBolus parses a single bolus entry from Glooko and inserts it into the DB.
func (c *GlookoClient) parseAndInsertBolus(db *sql.DB, bRaw interface{}, defaultType string) bool {
	b, ok := bRaw.(map[string]interface{})
	if !ok {
		return false
	}

	timestampStr, _ := b["timestamp"].(string)
	if timestampStr == "" {
		return false
	}

	parsedTime := c.parseGlookoTimestamp(timestampStr)
	if parsedTime.IsZero() {
		return false
	}

	units, _ := b["insulinDelivered"].(float64)
	if units <= 0 {
		return false
	}

	bolusType := defaultType
	if isManual, ok := b["isManual"].(bool); ok && isManual {
		bolusType = "manual"
	}

	// Deduplication check: Is there a dose within 5 minutes (300s) and 0.2U?
	var exists int
	err := db.QueryRow(`
		SELECT 1 FROM insulin_doses 
		WHERE abs(CAST(strftime('%s', timestamp) AS INTEGER) - ?) <= 300
		AND abs(units - ?) <= 0.2
		LIMIT 1
	`, parsedTime.Unix(), units).Scan(&exists)

	if err == nil {
		// Found a matching dose — skip
		return false
	}

	_, err = db.Exec(
		"INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?) ON CONFLICT DO NOTHING",
		parsedTime, units, bolusType,
	)
	return err == nil
}
