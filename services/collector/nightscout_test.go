package main

// Nightscout provider unit tests (provider/pump plan step 3.2).
//
// All fixtures are synthetic: a local httptest server stands in for the
// Nightscout site. No test ever reaches a real Nightscout server, and no
// production credentials are used.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"betadaemon/pkg/glucose"
)

func TestNightscoutProviderDisabledWithoutEnv(t *testing.T) {
	t.Setenv(nightscoutURLEnv, "")
	t.Setenv(nightscoutTokenEnv, "")
	t.Setenv(nightscoutSecretEnv, "")
	if p := newNightscoutProviderFromEnv(); p != nil {
		t.Fatal("newNightscoutProviderFromEnv with no env configuration = non-nil, want disabled nil")
	}
}

func TestNightscoutProviderDisabledWithoutCredentials(t *testing.T) {
	t.Setenv(nightscoutURLEnv, "http://127.0.0.1:1")
	t.Setenv(nightscoutTokenEnv, "")
	t.Setenv(nightscoutSecretEnv, "")
	if p := newNightscoutProviderFromEnv(); p != nil {
		t.Fatal("newNightscoutProviderFromEnv with URL but no token/secret = non-nil, want disabled nil")
	}
}

// nightscoutCapture records what the fixture observed per request.
type nightscoutCapture struct {
	counts    []string // count query parameter per fetch
	token     string   // ?token= parameter
	apiSecret string   // api-secret header
}

func newNightscoutFixtureServer(t *testing.T, entries string, status int, captured *nightscoutCapture) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != nightscoutEntriesPath {
			http.NotFound(w, r)
			return
		}
		captured.counts = append(captured.counts, r.URL.Query().Get("count"))
		captured.token = r.URL.Query().Get("token")
		captured.apiSecret = r.Header.Get("API-SECRET")
		if status != http.StatusOK {
			http.Error(w, "boom", status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(entries))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestNightscoutProviderFetchMapping(t *testing.T) {
	epochMS := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC).UnixMilli()
	entries := fmt.Sprintf(`[
		{"_id":"ns-1","type":"sgv","sgv":142,"date":%d,"direction":"Flat"},
		{"_id":"ns-2","type":"sgv","sgv":118,"dateString":"2026-12-01T07:55:00.000Z","direction":"FortyFiveDown"},
		{"_id":"ns-3","type":"mbg","mbg":120,"dateString":"2026-12-01T07:50:00.000Z"},
		{"_id":"ns-4","type":"sgv","sgv":99},
		{"_id":"ns-5","type":"sgv","sgv":101,"date":%d,"direction":"SingleUp"}
	]`, epochMS, epochMS-10*60*1000)

	var captured nightscoutCapture
	srv := newNightscoutFixtureServer(t, entries, http.StatusOK, &captured)

	t.Setenv(nightscoutURLEnv, srv.URL)
	t.Setenv(nightscoutTokenEnv, "tok-abc")
	t.Setenv(nightscoutSecretEnv, "")

	p := newNightscoutProviderFromEnv()
	if p == nil {
		t.Fatal("newNightscoutProviderFromEnv = nil despite full env configuration")
	}
	if p.Name() != "nightscout" {
		t.Fatalf("Name() = %q, want nightscout", p.Name())
	}

	first, err := p.Fetch()
	if err != nil {
		t.Fatalf("first Fetch: %v", err)
	}
	if len(captured.counts) != 1 || captured.counts[0] != "288" {
		t.Errorf("first-fetch count = %v, want [288] (24h window)", captured.counts)
	}
	if captured.token != "tok-abc" {
		t.Errorf("token query param = %q, want tok-abc", captured.token)
	}
	if captured.apiSecret != "" {
		t.Errorf("api-secret header = %q, want empty when only a token is configured", captured.apiSecret)
	}

	// ns-3 is a meter entry and ns-4 has no usable timestamp: both must be
	// dropped, never fabricated.
	want := []glucose.Reading{
		{
			Timestamp:  time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC),
			ValueMGDL:  142,
			Source:     glucose.SourceCGM,
			Provider:   "nightscout",
			ExternalID: "ns-1",
			Trend:      "Flat",
		},
		{
			Timestamp:  time.Date(2026, 12, 1, 7, 55, 0, 0, time.UTC),
			ValueMGDL:  118,
			Source:     glucose.SourceCGM,
			Provider:   "nightscout",
			ExternalID: "ns-2",
			Trend:      "FortyFiveDown",
		},
		{
			Timestamp:  time.Date(2026, 12, 1, 7, 50, 0, 0, time.UTC),
			ValueMGDL:  101,
			Source:     glucose.SourceCGM,
			Provider:   "nightscout",
			ExternalID: "ns-5",
			Trend:      "SingleUp",
		},
	}
	if len(first) != len(want) {
		t.Fatalf("first Fetch readings = %d, want %d (%+v)", len(first), len(want), first)
	}
	for i := range want {
		if first[i] != want[i] {
			t.Errorf("reading[%d] = %+v, want %+v", i, first[i], want[i])
		}
	}

	// Subsequent fetch narrows to the 3-hour window (36 entries).
	if _, err := p.Fetch(); err != nil {
		t.Fatalf("second Fetch: %v", err)
	}
	if len(captured.counts) != 2 || captured.counts[1] != "36" {
		t.Errorf("subsequent count = %v, want [288 36]", captured.counts)
	}
}

func TestNightscoutProviderAPISecretAuth(t *testing.T) {
	epochMS := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC).UnixMilli()
	entries := fmt.Sprintf(`[{"_id":"ns-1","type":"sgv","sgv":142,"date":%d,"direction":"Flat"}]`, epochMS)

	var captured nightscoutCapture
	srv := newNightscoutFixtureServer(t, entries, http.StatusOK, &captured)

	t.Setenv(nightscoutURLEnv, srv.URL)
	t.Setenv(nightscoutTokenEnv, "")
	t.Setenv(nightscoutSecretEnv, "s3cret")

	p := newNightscoutProviderFromEnv()
	if p == nil {
		t.Fatal("newNightscoutProviderFromEnv = nil despite secret configuration")
	}
	if _, err := p.Fetch(); err != nil {
		t.Fatalf("Fetch with api-secret: %v", err)
	}
	if captured.apiSecret != "s3cret" {
		t.Errorf("api-secret header = %q, want s3cret", captured.apiSecret)
	}
	if captured.token != "" {
		t.Errorf("token query param = %q, want empty when only a secret is configured", captured.token)
	}
}

func TestNightscoutProviderEmptyFeedKeepsWideWindow(t *testing.T) {
	var captured nightscoutCapture
	srv := newNightscoutFixtureServer(t, `[]`, http.StatusOK, &captured)

	t.Setenv(nightscoutURLEnv, srv.URL)
	t.Setenv(nightscoutTokenEnv, "tok-abc")

	p := newNightscoutProviderFromEnv()
	readings, err := p.Fetch()
	if err != nil {
		t.Fatalf("Fetch on empty feed: %v", err)
	}
	if readings != nil {
		t.Errorf("Fetch on empty feed = %v, want nil", readings)
	}

	// No data arrived: the wide first-fetch window must be retained.
	if _, err := p.Fetch(); err != nil {
		t.Fatalf("second Fetch: %v", err)
	}
	if len(captured.counts) != 2 || captured.counts[1] != "288" {
		t.Errorf("counts = %v, want [288 288] (wide window kept until data)", captured.counts)
	}
}

func TestNightscoutProviderFetchError(t *testing.T) {
	var captured nightscoutCapture
	srv := newNightscoutFixtureServer(t, `[]`, http.StatusInternalServerError, &captured)

	t.Setenv(nightscoutURLEnv, srv.URL)
	t.Setenv(nightscoutTokenEnv, "tok-abc")

	p := newNightscoutProviderFromEnv()
	if _, err := p.Fetch(); err == nil {
		t.Fatal("Fetch with HTTP 500 = nil error, want error")
	}
}
