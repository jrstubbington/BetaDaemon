package main

// Nightscout glucose provider (provider/pump plan step 3.2).
//
// Polls a Nightscout site's /api/v1/entries.json feed and adapts the "sgv"
// (sensor glucose value) entries to glucose.Reading values tagged
// Provider "nightscout", Source "cgm", with ExternalID from the Nightscout
// entry _id so the step-3.1 (provider, external_id) upsert key deduplicates
// re-polls.
//
// Configuration is environment-driven and the provider is disabled
// gracefully when absent — collection must never block on an optional
// provider:
//
//	NIGHTSCOUT_URL         base URL of the Nightscout site
//	                       (e.g. https://nightscout.example.com)
//	NIGHTSCOUT_TOKEN       canonical access token ("name-hash"), sent as
//	                       the ?token= query parameter
//	NIGHTSCOUT_API_SECRET  site API secret, sent in the api-secret header
//
// Exactly one of NIGHTSCOUT_TOKEN / NIGHTSCOUT_API_SECRET is sufficient.

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"betadaemon/pkg/glucose"
)

const (
	nightscoutURLEnv      = "NIGHTSCOUT_URL"
	nightscoutTokenEnv    = "NIGHTSCOUT_TOKEN"
	nightscoutSecretEnv   = "NIGHTSCOUT_API_SECRET"
	nightscoutEntriesPath = "/api/v1/entries.json"
)

// nightscoutProvider implements glucose.Provider against a Nightscout site.
type nightscoutProvider struct {
	baseURL   string
	token     string
	apiSecret string
	client    *http.Client
	// firstFetch widens the poll to 24 hours of 5-minute entries once;
	// afterwards polls pull the most recent 3 hours so retroactive entry
	// edits still land, mirroring the Dexcom fetch windows.
	firstFetch bool
}

// newNightscoutProviderFromEnv builds the provider from environment
// configuration, returning nil (disabled) when NIGHTSCOUT_URL is unset, or
// when neither a token nor an API secret is configured. A half-configured
// site is logged and skipped, never fatal.
func newNightscoutProviderFromEnv() *nightscoutProvider {
	baseURL := os.Getenv(nightscoutURLEnv)
	if baseURL == "" {
		return nil
	}
	token := os.Getenv(nightscoutTokenEnv)
	apiSecret := os.Getenv(nightscoutSecretEnv)
	if token == "" && apiSecret == "" {
		log.Printf("[Nightscout] %s is set but neither %s nor %s is; Nightscout polling disabled",
			nightscoutURLEnv, nightscoutTokenEnv, nightscoutSecretEnv)
		return nil
	}
	return &nightscoutProvider{
		baseURL:    strings.TrimRight(baseURL, "/"),
		token:      token,
		apiSecret:  apiSecret,
		client:     &http.Client{Timeout: 15 * time.Second},
		firstFetch: true,
	}
}

// Name returns the stable, lowercase provider identifier ("nightscout").
func (p *nightscoutProvider) Name() string { return "nightscout" }

// nightscoutEntry is one entry document from /api/v1/entries.json. Only
// "sgv" (sensor glucose) entries are mapped; "mbg" (meter), calibration and
// other document types are ignored.
type nightscoutEntry struct {
	ID         string `json:"_id"`
	Type       string `json:"type"`
	SGV        int    `json:"sgv"`       // sensor glucose in mg/dL
	Date       int64  `json:"date"`      // epoch milliseconds
	DateString string `json:"dateString"` // ISO-8601 fallback
	Direction  string `json:"direction"`  // "Flat", "SingleUp", "FortyFiveDown", ...
}

// Fetch returns the latest Nightscout sgv entries as glucose.Reading values.
func (p *nightscoutProvider) Fetch() ([]glucose.Reading, error) {
	count := 36 // last 3 hours at the typical 5-minute CGM cadence
	if p.firstFetch {
		count = 288 // 24 hours
	}

	entries, err := p.fetchEntries(count)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		// Keep the wide first-fetch window until real data arrives,
		// mirroring the Dexcom provider.
		return nil, nil
	}
	p.firstFetch = false

	out := make([]glucose.Reading, 0, len(entries))
	for _, e := range entries {
		if e.Type != "sgv" {
			continue
		}
		ts, ok := nightscoutEntryTime(e)
		if !ok {
			// Unlike parseDexcomDate (whose time.Now() fallback is a known,
			// flagged gotcha), a timestamp-less Nightscout entry is skipped
			// rather than fabricating an observation time: a fabricated
			// timestamp would never match the (provider, timestamp) upsert
			// key and would insert a duplicate row on every poll.
			continue
		}
		out = append(out, glucose.Reading{
			Timestamp:  ts,
			ValueMGDL:  float64(e.SGV),
			Source:     glucose.SourceCGM,
			Provider:   p.Name(),
			ExternalID: e.ID,
			Trend:      e.Direction,
		})
	}
	return out, nil
}

// fetchEntries retrieves the newest count entries from the Nightscout feed.
func (p *nightscoutProvider) fetchEntries(count int) ([]nightscoutEntry, error) {
	u := fmt.Sprintf("%s%s?count=%d", p.baseURL, nightscoutEntriesPath, count)
	if p.token != "" {
		u += "&token=" + url.QueryEscape(p.token)
	}
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if p.apiSecret != "" {
		// Nightscout accepts the raw API_SECRET in the api-secret header
		// and hashes it server-side; canonical tokens go via ?token=.
		req.Header.Set("API-SECRET", p.apiSecret)
	}

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("nightscout entries fetch failed with status %d: %s", resp.StatusCode, string(body))
	}

	var entries []nightscoutEntry
	if err := json.NewDecoder(resp.Body).Decode(&entries); err != nil {
		return nil, err
	}
	return entries, nil
}

// nightscoutEntryTime extracts a reading timestamp from an entry, preferring
// the numeric date field (epoch ms) over the dateString fallback. Entries
// with no usable timestamp report ok=false and are skipped by Fetch.
func nightscoutEntryTime(e nightscoutEntry) (time.Time, bool) {
	if e.Date > 0 {
		return time.Unix(0, e.Date*int64(time.Millisecond)).UTC(), true
	}
	layouts := []string{
		time.RFC3339Nano,                    // "2026-12-01T07:55:00.000Z"
		"2006-01-02 15:04:05.999999999-07:00", // "2026-12-01 07:55:00.000+00:00"
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if ts, err := time.Parse(layout, e.DateString); err == nil {
			return ts.UTC(), true
		}
	}
	return time.Time{}, false
}
