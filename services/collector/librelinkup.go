package main

// LibreLinkUp glucose provider (provider/pump plan step 3.3).
//
// Logs into the Abbott LibreLinkUp cloud API, discovers the first shared
// patient connection, and polls its graph endpoint, adapting the returned
// glucose series to glucose.Reading values tagged Provider "librelinkup"
// and Source "cgm".
//
// CAVEAT — cadence (the reason SensorMetadata.CadenceMin is wired here):
// the Libre sensor hardware measures glucose every 1 minute, but that
// "live" 1-minute series is exclusive to the official mobile app. The
// LibreLinkUp graph endpoint only exposes the retrospective 15-minute
// series to third-party clients. Metadata() therefore reports
// CadenceMin = 15: it reflects what this provider actually ingests per
// poll, NOT the hardware sampling cadence. Consumers honoring CadenceMin
// (plan step 3.5) must treat it as the ingest cadence.
//
// Graph points carry no provider-native identifier, so readings leave
// ExternalID empty and rely on the (provider, timestamp) half of the
// step-3.1 upsert key.
//
// Configuration is environment-driven and the provider is disabled
// gracefully when absent:
//
//	LIBRELINKUP_EMAIL     LibreLinkUp account email
//	LIBRELINKUP_PASSWORD  LibreLinkUp account password
//	LIBRELINKUP_REGION    Regional API endpoint: us (default), eu, de, fr,
//	                      jp, au, ae — or a full API base URL override for
//	                      self-hosted/proxied gateways.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"betadaemon/pkg/glucose"
)

const (
	libreLinkUpEmailEnv    = "LIBRELINKUP_EMAIL"
	libreLinkUpPasswordEnv = "LIBRELINKUP_PASSWORD"
	libreLinkUpRegionEnv   = "LIBRELINKUP_REGION"

	// libreLinkUpGraphCadenceMin is the graph-endpoint sampling interval
	// (see the cadence caveat above).
	libreLinkUpGraphCadenceMin = 15.0

	// librelinkupMmolLToMGDL converts mmol/L to mg/dL, the diabetes-standard
	// factor used across Nightscout and the Loop ecosystem.
	librelinkupMmolLToMGDL = 18.0182
)

// libreLinkUpRegions maps LibreLinkUp region codes to their API endpoints.
// Region matters: accounts are pinned to the regional cloud that
// provisioned them and cross-region logins fail.
var libreLinkUpRegions = map[string]string{
	"us": "https://api.librelinkup.com",
	"eu": "https://api-eu.librelinkup.com",
	"de": "https://api-de.librelinkup.com",
	"fr": "https://api-fr.librelinkup.com",
	"jp": "https://api-jp.librelinkup.com",
	"au": "https://api-au.librelinkup.com",
	"ae": "https://api-ae.librelinkup.com",
}

// librelinkupProvider implements glucose.Provider against LibreLinkUp.
type librelinkupProvider struct {
	baseURL  string
	email    string
	password string
	client   *http.Client
	// token is the bearer credential from login (JSON body, or the
	// abdess_account cookie on older deployments).
	token string
	// connectionID is the first shared patient connection, resolved once
	// per session via /lluConnections and cached.
	connectionID string
	// glucoseUnit ("mg/dL" or "mmol/L") of the resolved connection.
	glucoseUnit string
}

// newLibreLinkUpProviderFromEnv builds the provider from environment
// configuration, returning nil (disabled) when LIBRELINKUP_EMAIL or
// LIBRELINKUP_PASSWORD is unset, or when the region is unrecognized. A
// misconfigured region is logged and skipped, never fatal.
func newLibreLinkUpProviderFromEnv() *librelinkupProvider {
	email := os.Getenv(libreLinkUpEmailEnv)
	password := os.Getenv(libreLinkUpPasswordEnv)
	if email == "" || password == "" {
		return nil
	}

	region := strings.ToLower(strings.TrimSpace(os.Getenv(libreLinkUpRegionEnv)))
	if region == "" {
		region = "us"
	}
	baseURL, ok := libreLinkUpRegions[region]
	if !ok {
		if strings.Contains(region, "://") {
			// Full API base URL override.
			baseURL = strings.TrimRight(region, "/")
		} else {
			log.Printf("[LibreLinkUp] unknown %s %q; LibreLinkUp polling disabled",
				libreLinkUpRegionEnv, region)
			return nil
		}
	}

	return &librelinkupProvider{
		baseURL:  baseURL,
		email:    email,
		password: password,
		client:   &http.Client{Timeout: 15 * time.Second},
	}
}

// Name returns the stable, lowercase provider identifier ("librelinkup").
func (p *librelinkupProvider) Name() string { return "librelinkup" }

// Metadata returns the sensor metadata for the LibreLinkUp ingest path.
//
// CadenceMin is 15 because the cloud graph endpoint only exposes the
// 15-minute series, even though the Libre sensor samples every 1 minute
// live (see the cadence caveat at the top of this file). Noise follows the
// default CGM curve until per-sensor presets land (plan step 3.6 will add
// LifeHours/WarmupMin; they stay unknown/0 here so defaults do not change
// biofouling constants).
func (p *librelinkupProvider) Metadata() glucose.SensorMetadata {
	m := glucose.DefaultCGM()
	m.Provider = p.Name()
	m.CadenceMin = libreLinkUpGraphCadenceMin
	return m
}

// libreLinkUpLoginResponse is the login reply carrying the bearer token.
type libreLinkUpLoginResponse struct {
	Data struct {
		Auth struct {
			Token string `json:"token"`
		} `json:"auth"`
	} `json:"data"`
}

// login authenticates against {base}/auth/login. Newer deployments return
// the token in the JSON body; older ones only set the abdess_account
// cookie. Either is accepted.
func (p *librelinkupProvider) login() error {
	body, _ := json.Marshal(map[string]string{"email": p.email, "password": p.password})
	req, err := http.NewRequest(http.MethodPost, p.baseURL+"/auth/login", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("librelinkup login failed with status %d: %s", resp.StatusCode, string(body))
	}

	var login libreLinkUpLoginResponse
	if err := json.NewDecoder(resp.Body).Decode(&login); err != nil {
		return fmt.Errorf("librelinkup login decode: %w", err)
	}
	token := login.Data.Auth.Token
	if token == "" {
		for _, c := range resp.Cookies() {
			if c.Name == "abdess_account" && c.Value != "" {
				token = c.Value
				break
			}
		}
	}
	if token == "" {
		return fmt.Errorf("librelinkup login returned no token")
	}

	p.token = token
	// New session: re-resolve the patient connection.
	p.connectionID = ""
	return nil
}

// libreLinkUpConnection is one shared patient connection from /lluConnections.
type libreLinkUpConnection struct {
	ID          string `json:"id"`
	PatientID   int    `json:"patientId"`
	FirstName   string `json:"firstName"`
	GlucoseUnit string `json:"glucoseUnit"`
}

type libreLinkUpConnectionsResponse struct {
	Data []libreLinkUpConnection `json:"data"`
}

// fetchConnections lists the shared patient connections. Only the first is
// consumed today (single-patient research prototype).
func (p *librelinkupProvider) fetchConnections() ([]libreLinkUpConnection, error) {
	req, err := http.NewRequest(http.MethodGet, p.baseURL+"/lluConnections", nil)
	if err != nil {
		return nil, err
	}
	p.authorize(req)

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, &libreLinkUpHTTPError{status: resp.StatusCode, msg: string(body)}
	}

	var out libreLinkUpConnectionsResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out.Data, nil
}

// libreLinkUpGraphPoint is one glucose point from the graph endpoint.
type libreLinkUpGraphPoint struct {
	Timestamp string  `json:"Timestamp"`
	Value     float64 `json:"Value"`
}

type libreLinkUpGraphResponse struct {
	Data struct {
		Connection struct {
			ID          string `json:"id"`
			GlucoseUnit string `json:"glucoseUnit"`
		} `json:"connection"`
		GraphData []libreLinkUpGraphPoint `json:"graphData"`
	} `json:"data"`
}

// fetchGraph retrieves the current glucose series for a connection.
func (p *librelinkupProvider) fetchGraph(connectionID string) (libreLinkUpGraphResponse, error) {
	var out libreLinkUpGraphResponse
	req, err := http.NewRequest(http.MethodGet, p.baseURL+"/graph/connections/"+connectionID, nil)
	if err != nil {
		return out, err
	}
	p.authorize(req)

	resp, err := p.client.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return out, &libreLinkUpHTTPError{status: resp.StatusCode, msg: string(body)}
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return out, err
	}
	return out, nil
}

// authorize stamps the shared auth headers on an authenticated request.
func (p *librelinkupProvider) authorize(req *http.Request) {
	req.Header.Set("Accept", "application/json")
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
}

// libreLinkUpHTTPError distinguishes auth failures (401/403) so Fetch can
// clear the session and re-login on the next poll.
type libreLinkUpHTTPError struct {
	status int
	msg    string
}

func (e *libreLinkUpHTTPError) Error() string {
	return fmt.Sprintf("librelinkup request failed with status %d: %s", e.status, e.msg)
}

func (e *libreLinkUpHTTPError) unauthorized() bool {
	return e.status == http.StatusUnauthorized || e.status == http.StatusForbidden
}

// Fetch returns the LibreLinkUp graph series as glucose.Reading values.
func (p *librelinkupProvider) Fetch() ([]glucose.Reading, error) {
	if p.token == "" {
		if err := p.login(); err != nil {
			return nil, err
		}
	}
	if p.connectionID == "" {
		connections, err := p.fetchConnections()
		if err != nil {
			if httpErr, ok := err.(*libreLinkUpHTTPError); ok && httpErr.unauthorized() {
				p.token = "" // re-login on the next poll
			}
			return nil, err
		}
		if len(connections) == 0 {
			return nil, fmt.Errorf("librelinkup account shares no patient connections")
		}
		p.connectionID = connections[0].ID
		p.glucoseUnit = connections[0].GlucoseUnit
	}

	graph, err := p.fetchGraph(p.connectionID)
	if err != nil {
		if httpErr, ok := err.(*libreLinkUpHTTPError); ok && httpErr.unauthorized() {
			p.token = "" // re-login on the next poll
		}
		return nil, err
	}
	// The graph payload may refresh the connection's glucose unit.
	if graph.Data.Connection.GlucoseUnit != "" {
		p.glucoseUnit = graph.Data.Connection.GlucoseUnit
	}
	if len(graph.Data.GraphData) == 0 {
		return nil, nil
	}

	out := make([]glucose.Reading, 0, len(graph.Data.GraphData))
	for _, pt := range graph.Data.GraphData {
		ts, ok := parseLibreLinkUpTimestamp(pt.Timestamp)
		if !ok {
			// Skip timestamp-less points rather than fabricating an
			// observation time (see the Nightscout equivalent).
			continue
		}
		out = append(out, glucose.Reading{
			Timestamp: ts,
			ValueMGDL: librelinkupValueToMGDL(pt.Value, p.glucoseUnit),
			Source:    glucose.SourceCGM,
			Provider:  p.Name(),
		})
	}
	return out, nil
}

// parseLibreLinkUpTimestamp parses a graph point timestamp. Points with no
// usable timestamp report ok=false and are skipped by Fetch.
func parseLibreLinkUpTimestamp(s string) (time.Time, bool) {
	layouts := []string{
		time.RFC3339Nano,                      // "2026-12-01T08:00:00.000Z"
		"2006-01-02 15:04:05.999999999-07:00", // "2026-12-01 08:00:00+00:00"
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts.UTC(), true
		}
	}
	return time.Time{}, false
}

// librelinkupValueToMGDL converts a graph value using the connection's
// reported glucose unit. Unknown units are treated as mg/dL.
func librelinkupValueToMGDL(value float64, unit string) float64 {
	if strings.EqualFold(strings.TrimSpace(unit), "mmol/l") {
		return value * librelinkupMmolLToMGDL
	}
	return value
}
