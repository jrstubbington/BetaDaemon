package main

// LibreLinkUp provider unit tests (provider/pump plan step 3.3).
//
// All fixtures are synthetic: a local httptest server stands in for the
// LibreLinkUp cloud. No test ever reaches a real Abbott endpoint, and no
// production credentials are used.

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"betadaemon/pkg/glucose"
)

// libreLinkUpFixture is a scripted LibreLinkUp cloud. It records the
// Authorization headers it saw and how many logins ran, and can simulate
// token-only-in-cookie logins and auth-expired graphs.
type libreLinkUpFixture struct {
	mu          sync.Mutex
	logins      int
	authorized  []string // Authorization header per authenticated request
	loginBody   map[string]string
	cookieLogin bool
	graphStatus int // 0 = OK (default); injected per test

	connectionUnit string // glucoseUnit served by /lluConnections
	graph          string
}

const lluLoginToken = "llu-tok-1"

func (f *libreLinkUpFixture) newServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/auth/login":
			f.logins++
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.loginBody = body
			w.Header().Set("Content-Type", "application/json")
			if f.cookieLogin {
				http.SetCookie(w, &http.Cookie{Name: "abdess_account", Value: lluLoginToken})
				_, _ = w.Write([]byte(`{"data":{"auth":{}}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":{"auth":{"token":"` + lluLoginToken + `"}}}`))
		case "/lluConnections":
			f.authorized = append(f.authorized, r.Header.Get("Authorization"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"c-1","patientId":7,"firstName":"Test","glucoseUnit":` + jsonUnit(f.connectionUnit) + `}]}`))
		case "/graph/connections/c-1":
			f.authorized = append(f.authorized, r.Header.Get("Authorization"))
			if f.graphStatus != 0 {
				http.Error(w, "expired", f.graphStatus)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(f.graph))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func jsonUnit(unit string) string {
	if unit == "" {
		return `"mg/dL"`
	}
	b, _ := json.Marshal(unit)
	return string(b)
}

func configureLibreLinkUpEnv(t *testing.T, srvURL string) {
	t.Helper()
	t.Setenv(libreLinkUpEmailEnv, "test@example.com")
	t.Setenv(libreLinkUpPasswordEnv, "test-password")
	// Full API base URL override exercises the non-default region path.
	t.Setenv(libreLinkUpRegionEnv, srvURL)
}

const lluGraphFixture = `{"data":{"connection":{"id":"c-1","glucoseUnit":"mg/dL"},"graphData":[
	{"Timestamp":"2026-12-01T08:00:00.000Z","Value":142},
	{"Timestamp":"2026-12-01 07:45:00","Value":131},
	{"Timestamp":"","Value":999}
]}}`

func TestLibreLinkUpProviderDisabledWithoutEnv(t *testing.T) {
	t.Setenv(libreLinkUpEmailEnv, "")
	t.Setenv(libreLinkUpPasswordEnv, "")
	if p := newLibreLinkUpProviderFromEnv(); p != nil {
		t.Fatal("newLibreLinkUpProviderFromEnv with no credentials = non-nil, want disabled nil")
	}
}

func TestLibreLinkUpProviderDisabledOnUnknownRegion(t *testing.T) {
	t.Setenv(libreLinkUpEmailEnv, "test@example.com")
	t.Setenv(libreLinkUpPasswordEnv, "test-password")
	t.Setenv(libreLinkUpRegionEnv, "moon")
	if p := newLibreLinkUpProviderFromEnv(); p != nil {
		t.Fatal("newLibreLinkUpProviderFromEnv with unknown region = non-nil, want disabled nil")
	}
}

func TestLibreLinkUpRegionResolution(t *testing.T) {
	t.Setenv(libreLinkUpEmailEnv, "test@example.com")
	t.Setenv(libreLinkUpPasswordEnv, "test-password")
	t.Setenv(libreLinkUpRegionEnv, "EU")
	p := newLibreLinkUpProviderFromEnv()
	if p == nil {
		t.Fatal("newLibreLinkUpProviderFromEnv = nil for region eu")
	}
	if p.baseURL != libreLinkUpRegions["eu"] {
		t.Errorf("baseURL = %q, want %q", p.baseURL, libreLinkUpRegions["eu"])
	}
}

func TestLibreLinkUpProviderFetchMapping(t *testing.T) {
	fixture := &libreLinkUpFixture{graph: lluGraphFixture}
	srv := fixture.newServer(t)
	configureLibreLinkUpEnv(t, srv.URL)

	p := newLibreLinkUpProviderFromEnv()
	if p == nil {
		t.Fatal("newLibreLinkUpProviderFromEnv = nil despite env configuration")
	}
	if p.Name() != "librelinkup" {
		t.Fatalf("Name() = %q, want librelinkup", p.Name())
	}

	readings, err := p.Fetch()
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	// Login credentials round-tripped.
	if fixture.loginBody["email"] != "test@example.com" || fixture.loginBody["password"] != "test-password" {
		t.Errorf("login body = %v, want configured email/password", fixture.loginBody)
	}
	if p.connectionID != "c-1" {
		t.Errorf("connectionID = %q, want c-1", p.connectionID)
	}
	// Both authenticated requests carried the login token.
	for i, auth := range fixture.authorized {
		if auth != "Bearer "+lluLoginToken {
			t.Errorf("Authorization[%d] = %q, want Bearer %s", i, auth, lluLoginToken)
		}
	}

	// The timestamp-less third point must be dropped, never fabricated.
	want := []glucose.Reading{
		{
			Timestamp: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC),
			ValueMGDL: 142,
			Source:    glucose.SourceCGM,
			Provider:  "librelinkup",
		},
		{
			Timestamp: time.Date(2026, 12, 1, 7, 45, 0, 0, time.UTC),
			ValueMGDL: 131,
			Source:    glucose.SourceCGM,
			Provider:  "librelinkup",
		},
	}
	if len(readings) != len(want) {
		t.Fatalf("Fetch readings = %d, want %d (%+v)", len(readings), len(want), readings)
	}
	for i := range want {
		if readings[i] != want[i] {
			t.Errorf("reading[%d] = %+v, want %+v", i, readings[i], want[i])
		}
	}

	// Second fetch reuses the session: no new login.
	if _, err := p.Fetch(); err != nil {
		t.Fatalf("second Fetch: %v", err)
	}
	if fixture.logins != 1 {
		t.Errorf("logins after second fetch = %d, want 1 (session reuse)", fixture.logins)
	}
}

func TestLibreLinkUpProviderCookieLoginFallback(t *testing.T) {
	fixture := &libreLinkUpFixture{graph: lluGraphFixture, cookieLogin: true}
	srv := fixture.newServer(t)
	configureLibreLinkUpEnv(t, srv.URL)

	p := newLibreLinkUpProviderFromEnv()
	if _, err := p.Fetch(); err != nil {
		t.Fatalf("Fetch with cookie-only login: %v", err)
	}
	if p.token != lluLoginToken {
		t.Errorf("token = %q, want abdess_account cookie value %q", p.token, lluLoginToken)
	}
	for i, auth := range fixture.authorized {
		if auth != "Bearer "+lluLoginToken {
			t.Errorf("Authorization[%d] = %q, want Bearer %s", i, auth, lluLoginToken)
		}
	}
}

func TestLibreLinkUpProviderMmolLConversion(t *testing.T) {
	graph := `{"data":{"connection":{"id":"c-1","glucoseUnit":"mmol/L"},"graphData":[
		{"Timestamp":"2026-12-01T08:00:00.000Z","Value":5.0},
		{"Timestamp":"2026-12-01T07:45:00.000Z","Value":12.2}
	]}}`
	fixture := &libreLinkUpFixture{graph: graph}
	srv := fixture.newServer(t)
	configureLibreLinkUpEnv(t, srv.URL)

	p := newLibreLinkUpProviderFromEnv()
	readings, err := p.Fetch()
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(readings) != 2 {
		t.Fatalf("Fetch readings = %d, want 2", len(readings))
	}
	// 5.0 mmol/L -> 90.091 mg/dL under the standard 18.0182 factor.
	want := []float64{5.0 * librelinkupMmolLToMGDL, 12.2 * librelinkupMmolLToMGDL}
	for i := range want {
		if math.Abs(readings[i].ValueMGDL-want[i]) > 1e-9 {
			t.Errorf("reading[%d].ValueMGDL = %v, want %.4f (mmol/L converted)", i, readings[i].ValueMGDL, want[i])
		}
	}
}

func TestLibreLinkUpProviderReauthOnGraphExpiry(t *testing.T) {
	fixture := &libreLinkUpFixture{graph: lluGraphFixture, graphStatus: http.StatusUnauthorized}
	srv := fixture.newServer(t)
	configureLibreLinkUpEnv(t, srv.URL)

	p := newLibreLinkUpProviderFromEnv()
	if _, err := p.Fetch(); err == nil {
		t.Fatal("Fetch with expired graph session = nil error, want re-auth error")
	}
	if p.token != "" {
		t.Errorf("token = %q after 401, want cleared for re-login", p.token)
	}

	// Session recovers on the next poll: re-login then a clean graph fetch.
	fixture.mu.Lock()
	fixture.graphStatus = 0
	fixture.mu.Unlock()
	if _, err := p.Fetch(); err != nil {
		t.Fatalf("Fetch after session recovery: %v", err)
	}
	fixture.mu.Lock()
	logins := fixture.logins
	fixture.mu.Unlock()
	if logins != 2 {
		t.Errorf("logins = %d, want 2 (re-login after expiry)", logins)
	}
}

func TestLibreLinkUpProviderMetadataCadenceCaveat(t *testing.T) {
	t.Setenv(libreLinkUpEmailEnv, "test@example.com")
	t.Setenv(libreLinkUpPasswordEnv, "test-password")
	t.Setenv(libreLinkUpRegionEnv, "us")
	p := newLibreLinkUpProviderFromEnv()
	if p == nil {
		t.Fatal("newLibreLinkUpProviderFromEnv = nil despite env configuration")
	}

	meta := p.Metadata()
	if meta.Kind != glucose.KindCGM {
		t.Errorf("Metadata().Kind = %q, want cgm", meta.Kind)
	}
	if meta.Provider != "librelinkup" {
		t.Errorf("Metadata().Provider = %q, want librelinkup", meta.Provider)
	}
	// The graph endpoint only exposes the 15-minute series, even though the
	// sensor samples every 1 minute live (see the caveat in librelinkup.go).
	if meta.CadenceMin != 15.0 {
		t.Errorf("Metadata().CadenceMin = %v, want 15 (graph ingest cadence)", meta.CadenceMin)
	}
	// Noise stays on the default CGM curve until per-sensor presets land
	// (plan step 3.6).
	for _, y := range []float64{50, 110, 200, 400} {
		if want := math.Max(10.0, 0.09*y); meta.NoiseSigma(y) != want {
			t.Errorf("Metadata().NoiseSigma(%.0f) = %v, want default CGM %.6f", y, meta.NoiseSigma(y), want)
		}
	}
}
