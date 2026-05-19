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

	"github.com/joho/godotenv"
)

const glookoBaseURL = "https://my.glooko.com"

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

	// Build query for the past 24 hours of pump data
	query := fmt.Sprintf("patient=%s&startDate=%s&endDate=%s&locale=en-GB&insulinTooltips=true&filterBgReadings=true&splitByDay=false",
		c.PatientID, yesterday.Format("2006-01-02T15:04:05.000Z"), now.Format("2006-01-02T15:04:05.000Z"))
	
	// Use literal brackets
	series := "&series[]=cgmHigh&series[]=cgmLow&series[]=cgmNormal&series[]=deliveredBolus"
	
	reqURL := fmt.Sprintf("%s/api/v3/graph/data?%s%s", c.APIBase, query, series)

	req, _ := http.NewRequest("GET", reqURL, nil)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Origin", c.DashboardOrigin)
	req.Header.Set("Referer", c.DashboardOrigin+"/")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:148.0) Gecko/20100101 Firefox/148.0")

	// We must prevent Go from URL-encoding the [] in series[]=
	req.URL.Opaque = strings.Replace(req.URL.Path, req.URL.Path, req.URL.Path+"?"+query+series, 1)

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

	boluses, ok := seriesMap["deliveredBolus"].([]interface{})
	if !ok {
		log.Printf("[Glooko] No delivered boluses found in this period")
		return nil
	}

	insertedBoluses := 0
	for _, bRaw := range boluses {
		b, ok := bRaw.(map[string]interface{})
		if !ok {
			continue
		}

		timestampStr, _ := b["timestamp"].(string)
		if timestampStr == "" {
			continue
		}

		// Glooko often returns local time but incorrectly appends a 'Z' to it.
		// Strip the Z and parse it as the machine's local time, then convert to UTC.
		if strings.HasSuffix(timestampStr, "Z") {
			timestampStr = strings.TrimSuffix(timestampStr, "Z")
		}

		loc := time.FixedZone("America/Chicago", -5*60*60)
		parsedTime, err := time.ParseInLocation("2006-01-02T15:04:05.000", timestampStr, loc)
		if err != nil {
			parsedTime, err = time.ParseInLocation("2006-01-02T15:04:05", timestampStr, loc)
			if err != nil {
				continue
			}
		}
		
		parsedTime = parsedTime.UTC()

		units, _ := b["insulinDelivered"].(float64)
		if units <= 0 {
			continue
		}
		
		bolusType := "micro_bolus"
		if isManual, ok := b["isManual"].(bool); ok && isManual {
			bolusType = "manual"
		}

		// Deduplication check: Is there a dose within 5 minutes (300s) and 0.2U?
		var exists int
		err = db.QueryRow(`
			SELECT 1 FROM insulin_doses 
			WHERE abs(CAST(strftime('%s', timestamp) AS INTEGER) - ?) <= 300
			AND abs(units - ?) <= 0.2
			LIMIT 1
		`, parsedTime.Unix(), units).Scan(&exists)

		if err == nil {
			// Found a matching dose! Skip inserting this duplicate.
			continue
		}

		_, err = db.Exec(
			"INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?) ON CONFLICT DO NOTHING",
			parsedTime, units, bolusType,
		)
		if err == nil {
			insertedBoluses++
		}
	}

	log.Printf("[Glooko] Successfully synced %d bolus events", insertedBoluses)
	return nil
}
