package main

// Provider-abstraction unit tests (provider/pump plan steps 1.8-1.12).
//
// All fixtures are synthetic: a scripted glucose.Provider, a local
// httptest server standing in for the Dexcom Share endpoint, and
// disposable SQLite databases (t.TempDir()/in-memory). No test ever
// reaches the real Dexcom API, and no production data file is opened.

import (
	"bytes"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"betadaemon/pkg/glucose"
)

// scriptedProvider is a synthetic glucose.Provider fixture. It never
// performs IO.
type scriptedProvider struct {
	name     string
	readings []glucose.Reading
	err      error
	calls    int
}

func (p *scriptedProvider) Name() string {
	if p.name == "" {
		return "scripted"
	}
	return p.name
}

func (p *scriptedProvider) Fetch() ([]glucose.Reading, error) {
	p.calls++
	return p.readings, p.err
}

// newCollectorTestDB opens a disposable collector schema on a temp file,
// never the configured production path.
func newCollectorTestDB(t *testing.T) *sql.DB {
	t.Helper()
	conn := InitDB(filepath.Join(t.TempDir(), "collector_glucose.db"))
	t.Cleanup(func() { conn.Close() })
	return conn
}

// withGlobalDB swaps the package-global db for a test connection and
// restores it afterwards, mirroring the save/restore in
// google_auth_test.go.
func withGlobalDB(t *testing.T, conn *sql.DB) {
	t.Helper()
	old := db
	db = conn
	t.Cleanup(func() { db = old })
}

func assertBGRowCount(t *testing.T, conn *sql.DB, want int) {
	t.Helper()
	var count int
	if err := conn.QueryRow("SELECT COUNT(*) FROM bg_readings").Scan(&count); err != nil {
		t.Fatalf("count bg_readings: %v", err)
	}
	if count != want {
		t.Errorf("bg_readings count = %d, want %d", count, want)
	}
}

func TestUpsertReadingsInsertsNewRows(t *testing.T) {
	conn := newCollectorTestDB(t)
	ts := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	UpsertReadings(conn, []glucose.Reading{{
		Timestamp: ts,
		ValueMGDL: 150,
		Source:    glucose.SourceCGM,
		Provider:  "dexcom",
		Trend:     "Flat",
	}})

	var value float64
	var trend, source, provider string
	if err := conn.QueryRow(
		`SELECT value_mgdl, trend, source, provider FROM bg_readings WHERE timestamp = ?`, ts).
		Scan(&value, &trend, &source, &provider); err != nil {
		t.Fatalf("query upserted row: %v", err)
	}
	if value != 150 || trend != "Flat" || source != "cgm" || provider != "dexcom" {
		t.Errorf("row = (%v, %q, %q, %q), want (150, Flat, cgm, dexcom)", value, trend, source, provider)
	}
	assertBGRowCount(t, conn, 1)
}

func TestUpsertReadingsRetroactiveUpdate(t *testing.T) {
	conn := newCollectorTestDB(t)
	ts := time.Date(2026, 12, 1, 8, 5, 0, 0, time.UTC)
	UpsertReadings(conn, []glucose.Reading{{
		Timestamp: ts, ValueMGDL: 150, Source: glucose.SourceCGM, Provider: "dexcom", Trend: "Flat",
	}})

	// Dexcom retroactive algorithmic smoothing: same timestamp, new value.
	UpsertReadings(conn, []glucose.Reading{{
		Timestamp: ts, ValueMGDL: 168, Source: glucose.SourceCGM, Provider: "dexcom", Trend: "SingleUp",
	}})

	var value float64
	var trend string
	if err := conn.QueryRow(
		`SELECT value_mgdl, trend FROM bg_readings WHERE timestamp = ?`, ts).
		Scan(&value, &trend); err != nil {
		t.Fatalf("query retroactively updated row: %v", err)
	}
	if value != 168 || trend != "SingleUp" {
		t.Errorf("row = (%v, %q), want (168, SingleUp)", value, trend)
	}
	assertBGRowCount(t, conn, 1)
}

func TestUpsertReadingsNoOpWhenUnchanged(t *testing.T) {
	conn := newCollectorTestDB(t)
	ts := time.Date(2026, 12, 1, 8, 10, 0, 0, time.UTC)
	UpsertReadings(conn, []glucose.Reading{{
		Timestamp: ts, ValueMGDL: 150, Source: glucose.SourceCGM, Provider: "dexcom", Trend: "Flat",
	}})

	// Same value: the loop must not touch the row, not even the trend.
	UpsertReadings(conn, []glucose.Reading{{
		Timestamp: ts, ValueMGDL: 150, Source: glucose.SourceCGM, Provider: "dexcom", Trend: "DoubleUp",
	}})

	var value float64
	var trend string
	if err := conn.QueryRow(
		`SELECT value_mgdl, trend FROM bg_readings WHERE timestamp = ?`, ts).
		Scan(&value, &trend); err != nil {
		t.Fatalf("query unchanged row: %v", err)
	}
	if value != 150 || trend != "Flat" {
		t.Errorf("row = (%v, %q), want unchanged (150, Flat)", value, trend)
	}
	assertBGRowCount(t, conn, 1)
}

// newDexcomTestServer stands in for the Dexcom Share endpoint on a local
// httptest server so dexcomProvider.Fetch can be exercised without any
// network access.
func newDexcomTestServer(t *testing.T, fetchStatus int, calls *int, window *dexcomFetchWindow) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/General/AuthenticatePublisherAccount":
			_, _ = w.Write([]byte(`"account"`))
			return
		case "/General/LoginPublisherAccountById":
			_, _ = w.Write([]byte(`"session"`))
			return
		case "/Publisher/ReadPublisherLatestGlucoseValues":
			*calls++
			window.minutes = intOrZero(r.URL.Query().Get("minutes"))
			window.maxCount = intOrZero(r.URL.Query().Get("maxCount"))
			if fetchStatus != http.StatusOK {
				http.Error(w, "expired", fetchStatus)
				return
			}
			epochMS := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC).UnixMilli()
			_, _ = fmt.Fprintf(w, `[{"WT":"Date(%d)","ST":"Date(%d)","DT":"Date(%d)","Value":142,"Trend":"Flat"}]`,
				epochMS, epochMS, epochMS)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

type dexcomFetchWindow struct {
	minutes  int
	maxCount int
}

func TestDexcomProviderFetchWindowsAndMapping(t *testing.T) {
	// Dummy credentials: Authenticate() gates on DEXCOM_USERNAME/PASSWORD being
	// set, but all requests stay on the local httptest stub below — no network.
	t.Setenv("DEXCOM_USERNAME", "test-user")
	t.Setenv("DEXCOM_PASSWORD", "test-password")

	oldBase := dexcomBaseURL
	defer func() { dexcomBaseURL = oldBase }()

	var calls int
	var window dexcomFetchWindow
	srv := newDexcomTestServer(t, http.StatusOK, &calls, &window)
	dexcomBaseURL = srv.URL

	p := newDexcomProvider()
	if p.Name() != "dexcom" {
		t.Fatalf("Name() = %q, want dexcom", p.Name())
	}

	// First fetch: 24h window (288 readings / 1440 minutes).
	first, err := p.Fetch()
	if err != nil {
		t.Fatalf("first Fetch: %v", err)
	}
	if window.minutes != 1440 || window.maxCount != 288 {
		t.Errorf("first window = (minutes %d, maxCount %d), want (1440, 288)", window.minutes, window.maxCount)
	}
	if len(first) != 1 {
		t.Fatalf("first Fetch readings = %d, want 1", len(first))
	}
	want := glucose.Reading{
		Timestamp: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC),
		ValueMGDL: 142,
		Source:    glucose.SourceCGM,
		Provider:  "dexcom",
		Trend:     "Flat",
	}
	if got := first[0]; got != want {
		t.Errorf("reading = %+v, want %+v", got, want)
	}

	// Subsequent fetch: 3h window (36 readings / 180 minutes).
	if _, err := p.Fetch(); err != nil {
		t.Fatalf("second Fetch: %v", err)
	}
	if window.minutes != 180 || window.maxCount != 36 {
		t.Errorf("subsequent window = (minutes %d, maxCount %d), want (180, 36)", window.minutes, window.maxCount)
	}
	if calls != 2 {
		t.Errorf("read calls = %d, want 2", calls)
	}
}

func TestDexcomProviderFetchErrorClearsSession(t *testing.T) {
	// Same dummy-credential setup as above; auth runs against the local stub.
	t.Setenv("DEXCOM_USERNAME", "test-user")
	t.Setenv("DEXCOM_PASSWORD", "test-password")

	oldBase := dexcomBaseURL
	defer func() { dexcomBaseURL = oldBase }()

	var calls int
	var window dexcomFetchWindow
	srv := newDexcomTestServer(t, http.StatusUnauthorized, &calls, &window)
	dexcomBaseURL = srv.URL

	p := newDexcomProvider()
	if _, err := p.Fetch(); err == nil {
		t.Fatal("Fetch with 401 = nil error, want session-expired error")
	}
	if p.client.SessionID != "" {
		t.Errorf("SessionID = %q after fetch error, want cleared for reauth", p.client.SessionID)
	}
}

func TestStartGlucosePollingUpsertsSyntheticProvider(t *testing.T) {
	conn := newCollectorTestDB(t)
	withGlobalDB(t, conn)

	ts := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	p := &scriptedProvider{name: "dexcom", readings: []glucose.Reading{{
		Timestamp: ts, ValueMGDL: 155, Source: glucose.SourceCGM, Provider: "dexcom", Trend: "Flat",
	}}}
	StartGlucosePolling(p)

	// The loop fetches immediately; poll briefly for the row.
	deadline := time.Now().Add(2 * time.Second)
	for {
		var count int
		if err := conn.QueryRow(`SELECT COUNT(*) FROM bg_readings WHERE timestamp = ?`, ts).Scan(&count); err != nil {
			t.Fatalf("poll row: %v", err)
		}
		if count == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("polled 2s without the synthetic reading being upserted")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if p.calls != 1 {
		t.Errorf("provider calls = %d, want 1 (first fetch is immediate)", p.calls)
	}

	// Nil provider must not panic.
	StartGlucosePolling(nil)
}

func TestHandleIngestBGOptionalSourceProvider(t *testing.T) {
	conn := newCollectorTestDB(t)
	withGlobalDB(t, conn)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/ingest/bg", handleIngestBG)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	post := func(t *testing.T, body string) *http.Response {
		t.Helper()
		resp, err := http.Post(srv.URL+"/api/ingest/bg", "application/json", bytes.NewBufferString(body))
		if err != nil {
			t.Fatalf("POST %s: %v", body, err)
		}
		return resp
	}

	// Omitted source/provider: byte-identical legacy row ('cgm', '').
	tsLegacy := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	resp := post(t, fmt.Sprintf(`{"timestamp":%q,"value_mgdl":150,"trend":"Flat"}`, tsLegacy.Format(time.RFC3339Nano)))
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("legacy POST status = %d, want %d", resp.StatusCode, http.StatusCreated)
	}
	var value float64
	var source, provider string
	if err := conn.QueryRow(`SELECT value_mgdl, source, provider FROM bg_readings WHERE timestamp = ?`, tsLegacy).
		Scan(&value, &source, &provider); err != nil {
		t.Fatalf("query legacy ingest row: %v", err)
	}
	if value != 150 || source != "cgm" || provider != "" {
		t.Errorf("legacy row = (%v, %q, %q), want (150, cgm, '')", value, source, provider)
	}

	// Explicit source/provider round-trip.
	tsExplicit := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	resp = post(t, fmt.Sprintf(`{"timestamp":%q,"value_mgdl":401,"trend":"","source":"fingerstick_hi","provider":"manual"}`,
		tsExplicit.Format(time.RFC3339Nano)))
	resp.Body.Close()
	var rowSource, rowProvider string
	if err := conn.QueryRow(`SELECT source, provider FROM bg_readings WHERE timestamp = ?`, tsExplicit).
		Scan(&rowSource, &rowProvider); err != nil {
		t.Fatalf("query explicit ingest row: %v", err)
	}
	if rowSource != "fingerstick_hi" || rowProvider != "manual" {
		t.Errorf("explicit row = (%q, %q), want (fingerstick_hi, manual)", rowSource, rowProvider)
	}

	// Explicit fingerstick source (uncensored BGM).
	tsFS := time.Date(2026, 12, 1, 10, 10, 0, 0, time.UTC)
	resp = post(t, fmt.Sprintf(`{"timestamp":%q,"value_mgdl":122,"source":"fingerstick"}`, tsFS.Format(time.RFC3339Nano)))
	resp.Body.Close()
	if err := conn.QueryRow(`SELECT source FROM bg_readings WHERE timestamp = ?`, tsFS).Scan(&rowSource); err != nil {
		t.Fatalf("query fingerstick ingest row: %v", err)
	}
	if rowSource != "fingerstick" {
		t.Errorf("fingerstick source = %q, want fingerstick", rowSource)
	}

	// Unknown source normalizes to CGM (the legacy DB default).
	tsUnknown := time.Date(2026, 12, 1, 10, 15, 0, 0, time.UTC)
	resp = post(t, fmt.Sprintf(`{"timestamp":%q,"value_mgdl":130,"source":"nightscout"}`, tsUnknown.Format(time.RFC3339Nano)))
	resp.Body.Close()
	if err := conn.QueryRow(`SELECT source FROM bg_readings WHERE timestamp = ?`, tsUnknown).Scan(&rowSource); err != nil {
		t.Fatalf("query unknown-source ingest row: %v", err)
	}
	if rowSource != "cgm" {
		t.Errorf("unknown source = %q, want normalized cgm", rowSource)
	}

	// Wrong method is rejected.
	getResp, err := http.Get(srv.URL + "/api/ingest/bg")
	if err != nil {
		t.Fatalf("GET ingest/bg: %v", err)
	}
	getResp.Body.Close()
	if getResp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET ingest/bg status = %d, want %d", getResp.StatusCode, http.StatusMethodNotAllowed)
	}

	// Malformed JSON is rejected.
	bad := post(t, `{`)
	bad.Body.Close()
	if bad.StatusCode != http.StatusBadRequest {
		t.Errorf("POST malformed status = %d, want %d", bad.StatusCode, http.StatusBadRequest)
	}
}

func TestCanonicalBGSourceMatchesNormalizeSource(t *testing.T) {
	cases := map[string]string{
		"":               "cgm",
		"cgm":            "cgm",
		"fingerstick":    "fingerstick",
		"fingerstick_hi": "fingerstick_hi",
		"CGM":            "cgm", // unknown (case-sensitive) -> CGM
		"nightscout":     "cgm", // unknown provider -> CGM
		"fingerstick_lo": "cgm", // not a stored value
	}
	for in, want := range cases {
		if got := canonicalBGSource(in); got != want {
			t.Errorf("canonicalBGSource(%q) = %q, want %q", in, got, want)
		}
	}
}

// ─── Provider/pump plan step 3.1: multi-provider upsert keying ───

// bgReadingValueByProvider fetches the stored value of a provider's row at a
// timestamp, failing when the row is missing.
func bgReadingValueByProvider(t *testing.T, conn *sql.DB, ts time.Time, provider string) float64 {
	t.Helper()
	var value float64
	if err := conn.QueryRow(
		`SELECT value_mgdl FROM bg_readings WHERE timestamp = ? AND provider = ?`, ts, provider).
		Scan(&value); err != nil {
		t.Fatalf("query %q row at %v: %v", provider, ts, err)
	}
	return value
}

func TestUpsertReadingsProvidersDoNotCollide(t *testing.T) {
	conn := newCollectorTestDB(t)
	ts := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

	// Two providers reporting at the identical UTC instant must coexist.
	UpsertReadings(conn, []glucose.Reading{
		{Timestamp: ts, ValueMGDL: 150, Source: glucose.SourceCGM, Provider: "dexcom", Trend: "Flat"},
		{Timestamp: ts, ValueMGDL: 122, Source: glucose.SourceCGM, Provider: "nightscout", Trend: "Flat", ExternalID: "ns-1"},
	})
	assertBGRowCount(t, conn, 2)

	// Dexcom retroactive smoothing must not touch the nightscout row.
	UpsertReadings(conn, []glucose.Reading{
		{Timestamp: ts, ValueMGDL: 165, Source: glucose.SourceCGM, Provider: "dexcom", Trend: "SingleUp"},
	})
	if got := bgReadingValueByProvider(t, conn, ts, "dexcom"); got != 165 {
		t.Errorf("dexcom row = %v, want 165 after retroactive update", got)
	}
	if got := bgReadingValueByProvider(t, conn, ts, "nightscout"); got != 122 {
		t.Errorf("nightscout row = %v, want untouched 122 after dexcom update", got)
	}
	assertBGRowCount(t, conn, 2)

	// And vice versa: a nightscout re-poll updates only its own row.
	UpsertReadings(conn, []glucose.Reading{
		{Timestamp: ts, ValueMGDL: 130, Source: glucose.SourceCGM, Provider: "nightscout", Trend: "SingleDown", ExternalID: "ns-1"},
	})
	if got := bgReadingValueByProvider(t, conn, ts, "dexcom"); got != 165 {
		t.Errorf("dexcom row = %v, want untouched 165 after nightscout update", got)
	}
	if got := bgReadingValueByProvider(t, conn, ts, "nightscout"); got != 130 {
		t.Errorf("nightscout row = %v, want 130 after retroactive update", got)
	}
	assertBGRowCount(t, conn, 2)
}

func TestUpsertReadingsExternalIDDedup(t *testing.T) {
	conn := newCollectorTestDB(t)
	ts := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	reading := func(id string, value float64, trend string) glucose.Reading {
		return glucose.Reading{
			Timestamp: ts, ValueMGDL: value, Source: glucose.SourceCGM,
			Provider: "nightscout", ExternalID: id, Trend: trend,
		}
	}

	UpsertReadings(conn, []glucose.Reading{reading("ns-abc", 140, "Flat")})
	assertBGRowCount(t, conn, 1)

	// Re-poll with the same external id and a changed value: retroactive
	// update via the (provider, external_id) key, never a second row.
	UpsertReadings(conn, []glucose.Reading{reading("ns-abc", 155, "SingleUp")})
	assertBGRowCount(t, conn, 1)
	if got := bgReadingValueByProvider(t, conn, ts, "nightscout"); got != 155 {
		t.Errorf("row = %v, want 155 after external_id re-poll", got)
	}

	// No-change no-op: value equal, the stored trend must not be rewritten.
	UpsertReadings(conn, []glucose.Reading{reading("ns-abc", 155, "DoubleUp")})
	assertBGRowCount(t, conn, 1)
	var trend string
	if err := conn.QueryRow(`SELECT trend FROM bg_readings WHERE provider = 'nightscout'`).Scan(&trend); err != nil {
		t.Fatalf("query trend: %v", err)
	}
	if trend != "SingleUp" {
		t.Errorf("trend = %q, want unchanged SingleUp on no-change no-op", trend)
	}

	// A replacement entry document (same timestamp, new _id) must update the
	// existing row via the (provider, timestamp) fallback instead of
	// duplicating the observation.
	UpsertReadings(conn, []glucose.Reading{reading("ns-xyz", 158, "SingleUp")})
	assertBGRowCount(t, conn, 1)
	if got := bgReadingValueByProvider(t, conn, ts, "nightscout"); got != 158 {
		t.Errorf("row = %v, want 158 after _id replacement", got)
	}

	// Distinct external ids at distinct timestamps stay distinct rows.
	UpsertReadings(conn, []glucose.Reading{{
		Timestamp: ts.Add(5 * time.Minute), ValueMGDL: 160,
		Source: glucose.SourceCGM, Provider: "nightscout", ExternalID: "ns-def",
	}})
	assertBGRowCount(t, conn, 2)
}

func TestUpsertReadingsStoresNULLExternalIDWhenEmpty(t *testing.T) {
	conn := newCollectorTestDB(t)
	ts := time.Date(2026, 12, 1, 9, 5, 0, 0, time.UTC)

	// Dexcom readings carry no external id: every row must store SQL NULL so
	// the partial unique index on (provider, external_id) — which only
	// covers rows WHERE external_id IS NOT NULL — never fires.
	UpsertReadings(conn, []glucose.Reading{
		{Timestamp: ts, ValueMGDL: 150, Source: glucose.SourceCGM, Provider: "dexcom"},
		{Timestamp: ts.Add(5 * time.Minute), ValueMGDL: 151, Source: glucose.SourceCGM, Provider: "dexcom"},
	})
	assertBGRowCount(t, conn, 2)

	var nullCount int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM bg_readings WHERE external_id IS NULL`).Scan(&nullCount); err != nil {
		t.Fatalf("count NULL external_id: %v", err)
	}
	if nullCount != 2 {
		t.Errorf("NULL external_id rows = %d, want 2", nullCount)
	}
}

func TestUpsertReadingsMatchLegacyUnattributedRows(t *testing.T) {
	conn := newCollectorTestDB(t)
	ts := time.Date(2026, 12, 1, 9, 10, 0, 0, time.UTC)

	// A legacy row written before the provider column existed (column
	// default ''). A Dexcom re-poll at the same instant must keep matching
	// it — pre-3.1 single-provider behavior across the schema upgrade —
	// instead of inserting a duplicate row.
	if _, err := conn.Exec(
		`INSERT INTO bg_readings (timestamp, value_mgdl, trend, source, provider) VALUES (?, ?, ?, 'cgm', '')`,
		ts, 150.0, "Flat"); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}

	// Same value: no-op, still one row.
	UpsertReadings(conn, []glucose.Reading{
		{Timestamp: ts, ValueMGDL: 150, Source: glucose.SourceCGM, Provider: "dexcom", Trend: "Flat"},
	})
	assertBGRowCount(t, conn, 1)

	// Retroactive smoothing lands on the legacy row.
	UpsertReadings(conn, []glucose.Reading{
		{Timestamp: ts, ValueMGDL: 168, Source: glucose.SourceCGM, Provider: "dexcom", Trend: "SingleUp"},
	})
	assertBGRowCount(t, conn, 1)
	if got := bgReadingValueByProvider(t, conn, ts, ""); got != 168 {
		t.Errorf("legacy row = %v, want retroactively updated 168", got)
	}
}

func intOrZero(s string) int {
	var n int
	_, _ = fmt.Sscanf(s, "%d", &n)
	return n
}
