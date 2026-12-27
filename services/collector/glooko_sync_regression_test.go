package main

// Track A regression tests for the independent-verification defect fixes:
//   D1  reconcile initialization uses the CONFIGURED reconciliation horizon,
//       while live bootstrap keeps the committed-cursor/bootstrap lookback;
//   D2  a reconciliation sweep is complete only after the full horizon is swept
//       (per-range success is not sweep completion) and a completed sweep resets
//       so the trailing horizon is revisited;
//   D3  the production graph request carries exactly one series[]=scheduledBasal
//       and one each of start/end (proper query encoding, no opaque-path
//       duplication), in both the new adapter and the legacy fetcher;
//   D4  a failed range still persists raw/parsed/invalid row + page + HTTP
//       diagnostics observed before the failure;
//   D8  derivation/persistence honor the CONFIGURED carry bound (cfg.MaxCarry)
//       instead of the hard-coded 15-minute constant.
//
// Deterministic injected clocks; temp-file SQLite; synthetic HTTP servers only
// — no live network, no credentials, no production data.

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"betadaemon/pkg/dbschema"
)

// --- D1: reconcile horizon vs bootstrap lookback -------------------------------

// TestTrackAReconcileInitUsesConfiguredHorizon asserts the reconcile mode's
// bootstrap floor comes from ReconcileHorizon (e.g. 10d), NOT the bootstrap
// lookback, while the live mode's bootstrap floor still uses BootstrapLookback.
// Defect evidence: a configured 30-day horizon actually started at ~9 days.
func TestTrackAReconcileInitUsesConfiguredHorizon(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	cfg := DefaultBasalSyncConfig()
	cfg.BootstrapLookback = 24 * time.Hour
	cfg.ReconcileHorizon = 10 * 24 * time.Hour
	t0 := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)

	// Live bootstrap: floor from BootstrapLookback (24h).
	empty := staticFetcher(nil, nil, 1)
	RunBasalTelemetryCycle(context.Background(), db, &GlookoClient{}, empty, cfg, func() time.Time { return t0 }, sk, "acct")
	live := loadState(t, db, sk, "live")
	wantLiveFloor := t0.Add(-cfg.BootstrapLookback).UTC().Truncate(5 * time.Minute).UnixNano()
	if live == nil || live.RangeFloorNs != wantLiveFloor {
		t.Fatalf("live floor = %v, want %v (bootstrap lookback)", live, wantLiveFloor)
	}

	// Reconcile bootstrap + sweep: floor MUST come from ReconcileHorizon (10d).
	sweepRes := RunBasalReconcileSweep(context.Background(), db, &GlookoClient{}, empty, cfg, func() time.Time { return t0 }, sk, "acct", 1)
	rec := loadState(t, db, sk, "reconcile")
	if rec == nil {
		t.Fatal("reconcile state row missing after sweep")
	}
	wantRecFloor := t0.Add(-cfg.ReconcileHorizon).UTC().Truncate(5 * time.Minute).UnixNano()
	if rec.RangeFloorNs != wantRecFloor {
		t.Fatalf("reconcile floor = %d, want %d (configured %s horizon, not the %s bootstrap lookback)",
			rec.RangeFloorNs, wantRecFloor, cfg.ReconcileHorizon, cfg.BootstrapLookback)
	}
	if len(sweepRes) == 0 || sweepRes[0].Err != nil {
		t.Fatalf("reconcile sweep produced no successful range: %+v", sweepRes)
	}
	// The sweep must START at the horizon floor (never at the bootstrap floor).
	if got := sweepRes[0].Start.UnixNano(); got != wantRecFloor {
		t.Fatalf("reconcile sweep started at %d, want horizon floor %d (bootstrap lookback would start at %d)",
			got, wantRecFloor, t0.Add(-cfg.BootstrapLookback).UTC().Truncate(5*time.Minute).UnixNano())
	}
	// The committed cursor progressed INTO the horizon from that floor.
	if rec.CommittedNs <= wantRecFloor || rec.CommittedNs > min64(live.CommittedNs, t0.UTC().UnixNano()) {
		t.Fatalf("reconcile committed = %d, want within (floor %d, sweep end %d]",
			rec.CommittedNs, wantRecFloor, min64(live.CommittedNs, t0.UTC().UnixNano()))
	}
}

// --- D2: sweep completion + completed-sweep reset --------------------------------

// TestTrackAReconcileSweepCompletionAndReset asserts:
//  1. after per-range successes that do NOT reach the sweep target, the sweep
//     is incomplete and ShouldRunBasalReconcile stays true (a per-range success
//     previously masqueraded as a completed sweep and stopped the sweep for 24h);
//  2. once the committed cursor reaches the recorded target, the sweep is
//     complete and not due again within 24h;
//  3. after 24h, the next sweep RESETS floor/committed/target so the full
//     trailing horizon is revisited (never resumed from the old sweep edge).
func TestTrackAReconcileSweepCompletionAndReset(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	cfg := DefaultBasalSyncConfig()
	cfg.BootstrapLookback = 1 * time.Hour
	cfg.ReconcileHorizon = 12 * time.Hour
	t0 := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	empty := staticFetcher(nil, nil, 1)

	// Live catches up so the sweep has a real target.
	RunBasalTelemetryCycle(context.Background(), db, &GlookoClient{}, empty, cfg, func() time.Time { return t0 }, sk, "acct")
	live := loadState(t, db, sk, "live")
	sweepTarget := live.CommittedNs

	// Sweep one 6h range at a time.
	RunBasalReconcileSweep(context.Background(), db, &GlookoClient{}, empty, cfg, func() time.Time { return t0 }, sk, "acct", 1)
	rec := loadState(t, db, sk, "reconcile")
	if rec == nil || rec.TargetNs != sweepTarget {
		t.Fatalf("reconcile target = %v, want live committed %d", rec, sweepTarget)
	}
	if rec.CommittedNs <= rec.RangeFloorNs || rec.CommittedNs >= rec.TargetNs {
		t.Fatalf("first sweep range did not make partial progress: %+v", rec)
	}
	// (1) Partial progress with successful ranges is INCOMPLETE: due now, not in 24h.
	if !ShouldRunBasalReconcile(db, sk, cfg, t0) {
		t.Fatal("incomplete sweep (committed < target) reported not-due; per-range success must not complete a sweep")
	}

	// Continue until the cursor reaches the target.
	for i := 0; i < 8 && ShouldRunBasalReconcile(db, sk, cfg, t0); i++ {
		RunBasalReconcileSweep(context.Background(), db, &GlookoClient{}, empty, cfg, func() time.Time { return t0 }, sk, "acct", 1)
	}
	rec = loadState(t, db, sk, "reconcile")
	if rec.CommittedNs < rec.TargetNs {
		t.Fatalf("sweep never completed: committed=%d target=%d", rec.CommittedNs, rec.TargetNs)
	}
	// (2) Completed sweep: not due again within 24h.
	if ShouldRunBasalReconcile(db, sk, cfg, t0) {
		t.Fatal("completed sweep reported due within 24h of last success")
	}

	// (3) After 24h a NEW sweep resets floor/committed/target for the full
	// trailing horizon at the new clock.
	t1 := t0.Add(25 * time.Hour)
	RunBasalTelemetryCycle(context.Background(), db, &GlookoClient{}, empty, cfg, func() time.Time { return t1 }, sk, "acct")
	if !ShouldRunBasalReconcile(db, sk, cfg, t1) {
		t.Fatal("new sweep not due 25h after the last completed sweep")
	}
	resetRes := RunBasalReconcileSweep(context.Background(), db, &GlookoClient{}, empty, cfg, func() time.Time { return t1 }, sk, "acct", 1)
	rec = loadState(t, db, sk, "reconcile")
	wantFloor := t1.Add(-cfg.ReconcileHorizon).UTC().Truncate(5 * time.Minute).UnixNano()
	if rec.RangeFloorNs != wantFloor {
		t.Fatalf("completed-sweep reset floor = %d, want %d (full trailing horizon revisited)", rec.RangeFloorNs, wantFloor)
	}
	live1 := loadState(t, db, sk, "live")
	wantTarget := min64(live1.CommittedNs, t1.UTC().UnixNano())
	if rec.TargetNs != wantTarget {
		t.Fatalf("reset target = %d, want min(live committed, now) = %d", rec.TargetNs, wantTarget)
	}
	// The new sweep must START from the reset floor: the trailing horizon is
	// revisited, never resumed from the previous sweep's edge.
	if len(resetRes) == 0 || resetRes[0].Err != nil {
		t.Fatalf("reset sweep produced no successful range: %+v", resetRes)
	}
	if got := resetRes[0].Start.UnixNano(); got != wantFloor {
		t.Fatalf("reset sweep started at %d, want the new horizon floor %d (previous sweep edge would be %d)",
			got, wantFloor, loadState(t, db, sk, "reconcile").CommittedNs)
	}
	if rec.CommittedNs <= wantFloor || rec.CommittedNs > wantTarget {
		t.Fatalf("reset sweep committed = %d, want within (floor %d, target %d]", rec.CommittedNs, wantFloor, wantTarget)
	}
}

// --- D3: production request query encoding --------------------------------------

// TestTrackAFetchURLHasSingleSeriesAndSingleRangeParams asserts the outgoing
// graph request from the NEW adapter carries exactly one series[] parameter
// whose value is "scheduledBasal" (no query string embedded in the series
// value) and exactly one each of patient/startDate/endDate. Defect evidence:
// the opaque-path construction produced series values like
// "scheduledBasal?patient=p" plus duplicated start/end parameters.
func TestTrackAFetchURLHasSingleSeriesAndSingleRangeParams(t *testing.T) {
	var gotURL *url.URL
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURL = r.URL
		gotQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"series":{"scheduledBasal":[]}}`)
	}))
	defer srv.Close()
	c := &GlookoClient{PatientID: "p1", APIBase: srv.URL, DashboardOrigin: srv.URL, Client: srv.Client()}
	sk := trackATestStream()
	start := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	end := start.Add(30 * time.Minute)

	if _, _, err := c.FetchBasalTelemetryRange(context.Background(), sk, start, end); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if gotURL == nil {
		t.Fatal("no request captured")
	}
	if gotURL.Path != "/api/v3/graph/data" {
		t.Errorf("request path = %q, want /api/v3/graph/data", gotURL.Path)
	}
	series := gotQuery["series[]"]
	if len(series) != 1 || series[0] != "scheduledBasal" {
		t.Errorf("series[] = %v, want exactly one entry scheduledBasal (no query embedded in the series value)", series)
	}
	if raw := gotURL.RawQuery; len(raw) == 0 || strings.Contains(raw, "scheduledBasal%3F") || strings.Contains(raw, "scheduledBasal?") {
		t.Errorf("raw query %q embeds a query string in the series value", raw)
	}
	for _, p := range []string{"patient", "startDate", "endDate", "locale"} {
		if len(gotQuery[p]) != 1 {
			t.Errorf("%s = %v, want exactly one value", p, gotQuery[p])
		}
	}
	if got := gotQuery.Get("patient"); got != "p1" {
		t.Errorf("patient = %q, want p1", got)
	}
	if got := gotQuery.Get("startDate"); got != "2026-12-03T12:00:00.000Z" {
		t.Errorf("startDate = %q, want 2026-12-03T12:00:00.000Z (18:00 UTC in CST wall clock)", got)
	}
	if got := gotQuery.Get("endDate"); got != "2026-12-03T12:30:00.000Z" {
		t.Errorf("endDate = %q, want 2026-12-03T12:30:00.000Z (18:30 UTC in CST wall clock)", got)
	}
}

// TestTrackALegacyFetchURLHasNoDuplicatedParams asserts the LEGACY
// FetchInsulinData poll also builds its URL with proper query encoding: the
// five series[] values appear exactly once each, and patient/start/end appear
// exactly once each — no duplicated range parameters.
func TestTrackALegacyFetchURLHasNoDuplicatedParams(t *testing.T) {
	db := newGlookoTestDB(t)
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"series":{"deliveredBolus":[],"scheduledBasal":[]}}`)
	}))
	defer srv.Close()
	c := &GlookoClient{Client: srv.Client(), PatientID: "test-patient", APIBase: srv.URL, DashboardOrigin: srv.URL}

	if err := c.FetchInsulinData(db); err != nil {
		t.Fatalf("legacy fetch: %v", err)
	}
	wantSeries := []string{"cgmHigh", "cgmLow", "cgmNormal", "deliveredBolus", "scheduledBasal"}
	gotSeries := gotQuery["series[]"]
	if len(gotSeries) != len(wantSeries) {
		t.Fatalf("series[] = %v, want exactly %v (one each)", gotSeries, wantSeries)
	}
	seen := map[string]int{}
	for _, s := range gotSeries {
		seen[s]++
	}
	for _, s := range wantSeries {
		if seen[s] != 1 {
			t.Errorf("series %s appears %d times, want exactly once", s, seen[s])
		}
	}
	for _, p := range []string{"patient", "startDate", "endDate"} {
		if len(gotQuery[p]) != 1 {
			t.Errorf("%s = %v, want exactly one value (no duplicated range params)", p, gotQuery[p])
		}
	}
}

// --- D4: failed-range diagnostics retained ---------------------------------------

// TestTrackAFailedRangeRetainsDiagnostics: a 2-row HTTP-200 response with one
// valid and one invalid row fails the range, but the observed diagnostics
// (raw=2, parsed=1, invalid=1, pages=1, http=200) survive into the failed
// attempt record — never zeros. Defect evidence: raw=0, parsed=0, invalid=0,
// pages=0, http=0 was recorded for such a response.
func TestTrackAFailedRangeRetainsDiagnostics(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	cfg := DefaultBasalSyncConfig()
	cfg.BootstrapLookback = 1 * time.Hour
	t0 := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)

	// One valid row + one invalid row (negative alias => conflict => invalid).
	payload := `{"series":{"scheduledBasal":[
		{"timestamp":"2026-12-03T17:30:00.000Z","rate":1.05},
		{"timestamp":"2026-12-03T17:35:00.000Z","basalRate":-0.5}
	]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, payload)
	}))
	defer srv.Close()
	c := &GlookoClient{PatientID: "p1", APIBase: srv.URL, DashboardOrigin: srv.URL, Client: srv.Client()}

	// Parser level: diagnostics returned alongside the parse error.
	_, pi, err := c.FetchBasalTelemetryRange(context.Background(), sk, t0.Add(-30*time.Minute), t0)
	if err == nil {
		t.Fatal("expected the invalid row to fail the range")
	}
	if pi == nil {
		t.Fatal("no FetchPageInfo returned with the parse error")
	}
	if pi.RawRows != 2 {
		t.Errorf("RawRows = %d, want 2 (rows on the wire)", pi.RawRows)
	}
	if pi.ParsedRows != 1 {
		t.Errorf("ParsedRows = %d, want 1 (valid row parsed before the failure)", pi.ParsedRows)
	}
	if pi.InvalidRows != 1 {
		t.Errorf("InvalidRows = %d, want 1", pi.InvalidRows)
	}
	if pi.HTTPStatus != http.StatusOK {
		t.Errorf("HTTPStatus = %d, want 200", pi.HTTPStatus)
	}
	if pi.PageCount != 1 {
		t.Errorf("PageCount = %d, want 1", pi.PageCount)
	}

	// Coordinator level: the failed attempt row persists those diagnostics.
	fetcher := BasalRangeFetcher(c.FetchBasalTelemetryRange)
	RunBasalTelemetryCycle(context.Background(), db, c, fetcher, cfg, func() time.Time { return t0 }, sk, "acct")

	var status string
	var httpStatus, pages, rawRows, parsedRows, invalidRows int
	if err := db.QueryRow(`SELECT status, http_status, page_count, raw_rows, parsed_rows, invalid_rows
		FROM sync_range_attempts ORDER BY started_at_utc_ns DESC LIMIT 1`).
		Scan(&status, &httpStatus, &pages, &rawRows, &parsedRows, &invalidRows); err != nil {
		t.Fatalf("attempt read: %v", err)
	}
	if status != "failed" {
		t.Errorf("attempt status = %s, want failed", status)
	}
	if httpStatus != http.StatusOK {
		t.Errorf("http_status = %d, want 200 (retained on failure)", httpStatus)
	}
	if pages != 1 {
		t.Errorf("page_count = %d, want 1 (retained on failure)", pages)
	}
	if rawRows != 2 {
		t.Errorf("raw_rows = %d, want 2 (retained on failure)", rawRows)
	}
	if parsedRows != 1 {
		t.Errorf("parsed_rows = %d, want 1 (retained on failure)", parsedRows)
	}
	if invalidRows != 1 {
		t.Errorf("invalid_rows = %d, want 1 (retained on failure)", invalidRows)
	}
}

// --- D8: configured carry bound honored -----------------------------------------

// TestTrackAConfiguredCarryBoundsDerivation: with a 5-minute configured carry
// (cfg.MaxCarry), a lone schedule point supports only 5 minutes forward — the
// derived bucket starting +10 minutes after the event is NOT known. The
// hard-coded 15-minute default must not override the configuration.
func TestTrackAConfiguredCarryBoundsDerivation(t *testing.T) {
	db := newTrackATestFileDB(t)
	if err := dbschema.ApplyBasalTelemetrySchema(db); err != nil {
		t.Fatal(err)
	}
	sk := trackATestStream()
	cfg := DefaultBasalSyncConfig()
	cfg.BootstrapLookback = 1 * time.Hour
	cfg.MaxCarry = 5 * time.Minute // CONFIGURED carry, not the 15m default
	t0 := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)

	r := 1.2
	ev := BasalTelemetryEvent{Source: sk.Source, SubjectKey: sk.SubjectKey, DeviceKey: sk.DeviceKey,
		Stream: sk.Stream, EventType: "basal_rate_change",
		Timestamp: t0.Add(-30 * time.Minute), RawTimestamp: "raw", TimezoneName: "UTC", RateUHr: &r}
	fetcher := staticFetcher([]BasalTelemetryEvent{ev}, nil, 1)

	RunBasalTelemetryCycle(context.Background(), db, &GlookoClient{}, fetcher, cfg, func() time.Time { return t0 }, sk, "acct")

	bucketAt := func(off time.Duration) (sql.NullFloat64, string) {
		var rate sql.NullFloat64
		var q string
		if err := db.QueryRow(`SELECT rate_u_hr, quality FROM basal_telemetry
			WHERE record_type='bucket' AND data_kind='derived_schedule' AND ts_utc_ns = ?`,
			t0.Add(-30*time.Minute).Add(off).UnixNano()).Scan(&rate, &q); err != nil {
			t.Fatalf("bucket at %v: %v", off, err)
		}
		return rate, q
	}
	// The event's own bucket is fully covered: known.
	if rate, q := bucketAt(0); !rate.Valid || rate.Float64 != 1.2 || q != "known" {
		t.Errorf("event bucket = %v/%s, want known 1.2", rate.Float64, q)
	}
	// +5m bucket start: carry ends exactly at the event+5m boundary: unsupported.
	if rate, q := bucketAt(5 * time.Minute); rate.Valid || q != "missing" {
		t.Errorf("bucket@+5m = %v/%s, want NULL/missing (carry bounded to 5m)", rate.Float64, q)
	}
	// +10m bucket start: would be KNOWN under the hard-coded 15m default —
	// with the configured 5m carry it must NOT be known.
	if rate, q := bucketAt(10 * time.Minute); rate.Valid || q != "missing" {
		t.Errorf("bucket@+10m = %v/%s, want NULL/missing (configured 5m carry, not the 15m default)", rate.Float64, q)
	}
}
