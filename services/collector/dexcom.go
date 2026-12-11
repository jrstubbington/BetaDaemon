package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"time"

	"betadaemon/pkg/glucose"
	"github.com/joho/godotenv"
)

// dexcomBaseURL is a var so unit tests can point the DexcomClient at a
// local httptest server instead of the real Dexcom Share endpoint; the
// production value is unchanged.
var dexcomBaseURL = "https://share2.dexcom.com/ShareWebServices/Services"

const applicationID = "d8665ade-9673-4e27-9ff6-92db4ce13d13"

type DexcomClient struct {
	SessionID string
}

func NewDexcomClient() *DexcomClient {
	return &DexcomClient{}
}

func (c *DexcomClient) Authenticate() error {
	_ = godotenv.Load("../../.env")
	username := os.Getenv("DEXCOM_USERNAME")
	password := os.Getenv("DEXCOM_PASSWORD")

	if username == "" || password == "" {
		return fmt.Errorf("DEXCOM_USERNAME and DEXCOM_PASSWORD not set in .env")
	}

	authPayload := map[string]string{
		"accountName":   username,
		"password":      password,
		"applicationId": applicationID,
	}

	body, _ := json.Marshal(authPayload)
	req, _ := http.NewRequest("POST", dexcomBaseURL+"/General/AuthenticatePublisherAccount", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		errorBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("auth failed with status: %d, body: %s", resp.StatusCode, string(errorBody))
	}

	respBody, _ := io.ReadAll(resp.Body)
	accountID := string(respBody)
	// Trim quotes
	if len(accountID) > 2 && accountID[0] == '"' {
		accountID = accountID[1 : len(accountID)-1]
	}

	loginPayload := map[string]string{
		"accountId":     accountID,
		"password":      password,
		"applicationId": applicationID,
	}

	loginBody, _ := json.Marshal(loginPayload)
	req2, _ := http.NewRequest("POST", dexcomBaseURL+"/General/LoginPublisherAccountById", bytes.NewBuffer(loginBody))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Accept", "application/json")

	resp2, err := client.Do(req2)
	if err != nil {
		return err
	}
	defer resp2.Body.Close()

	if resp2.StatusCode != 200 {
		errorBody, _ := io.ReadAll(resp2.Body)
		return fmt.Errorf("login failed with status: %d, body: %s", resp2.StatusCode, string(errorBody))
	}

	respBody2, _ := io.ReadAll(resp2.Body)
	sessionID := string(respBody2)
	// Trim quotes
	if len(sessionID) > 2 && sessionID[0] == '"' {
		sessionID = sessionID[1 : len(sessionID)-1]
	}

	c.SessionID = sessionID
	return nil
}

type DexcomReading struct {
	WT    string `json:"WT"` // Date(1234567890000)
	ST    string `json:"ST"`
	DT    string `json:"DT"`
	Value int    `json:"Value"` // BG in mg/dL
	Trend any    `json:"Trend"` // 1-9 arrow direction or string like "Flat"
}

func (c *DexcomClient) FetchLatest(minutes int, maxCount int) ([]DexcomReading, error) {
	if c.SessionID == "" {
		if err := c.Authenticate(); err != nil {
			return nil, err
		}
	}

	url := fmt.Sprintf("%s/Publisher/ReadPublisherLatestGlucoseValues?sessionId=%s&minutes=%d&maxCount=%d", dexcomBaseURL, c.SessionID, minutes, maxCount)
	req, _ := http.NewRequest("POST", url, nil) // Dexcom uses POST with query params for this
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Length", "0")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == 401 || resp.StatusCode == 500 {
		errorBody, _ := io.ReadAll(resp.Body)
		// Session probably expired
		c.SessionID = ""
		return nil, fmt.Errorf("session expired or fetch failed with status: %d, body: %s", resp.StatusCode, string(errorBody))
	}

	var readings []DexcomReading
	if err := json.NewDecoder(resp.Body).Decode(&readings); err != nil {
		return nil, err
	}

	return readings, nil
}

func parseDexcomDate(dt string) time.Time {
	// Extracts the epoch ms from "Date(1234567890000)"
	re := regexp.MustCompile(`\d+`)
	match := re.FindString(dt)
	if match == "" {
		// TODO(provider/pump plan, "Hidden gotchas"): this silent time.Now()
		// fallback fabricates a timestamp for malformed provider input.
		// Preserved verbatim through Phase 1 (zero behavior change) and the
		// step 3.1 multi-provider upsert key: a malformed WT now fabricates a
		// fresh timestamp on every poll that never matches a stored row, so
		// it inserts a duplicate each cycle. Still flagged, not fixed.
		return time.Now()
	}

	var epochMS int64
	fmt.Sscanf(match, "%d", &epochMS)
	return time.Unix(0, epochMS*int64(time.Millisecond)).UTC()
}

// dexcomProvider adapts DexcomClient to the shared glucose.Provider
// interface (provider/pump plan step 1.8). The fetch-window state and the
// reauth-on-error handling moved here from the former StartDexcomPolling
// loop; runtime behavior is unchanged.
type dexcomProvider struct {
	client *DexcomClient
	// firstFetch widens the window to 24 hours once; afterwards polls pull
	// 3 hours so retroactive Dexcom algorithmic smoothing still lands.
	firstFetch bool
}

func newDexcomProvider() *dexcomProvider {
	return &dexcomProvider{
		client:     NewDexcomClient(),
		firstFetch: true,
	}
}

// Name returns the stable, lowercase provider identifier ("dexcom").
func (p *dexcomProvider) Name() string { return "dexcom" }

// Fetch returns the latest Dexcom readings as glucose.Reading values
// tagged Source "cgm" (the bg_readings default) and Provider "dexcom".
func (p *dexcomProvider) Fetch() ([]glucose.Reading, error) {
	count := 36    // Fetch last 3 hours of readings (36 * 5 = 180 mins)
	minutes := 180 // to capture any retroactive algorithmic smoothing by Dexcom
	if p.firstFetch {
		count = 288 // 24 hours of 5-min readings
		minutes = 1440
	}

	readings, err := p.client.FetchLatest(minutes, count)
	if err != nil {
		// Force reauth next loop
		p.client.SessionID = ""
		return nil, err
	}
	if len(readings) == 0 {
		// Keep the wide first-fetch window until real data arrives,
		// matching the former loop (firstFetch only cleared on data).
		return nil, nil
	}
	p.firstFetch = false

	out := make([]glucose.Reading, 0, len(readings))
	for _, r := range readings {
		out = append(out, glucose.Reading{
			Timestamp: parseDexcomDate(r.WT),
			ValueMGDL: float64(r.Value),
			Source:    glucose.SourceCGM,
			Provider:  p.Name(),
			Trend:     fmt.Sprintf("%v", r.Trend),
		})
	}
	return out, nil
}
